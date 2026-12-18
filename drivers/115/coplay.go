package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	"go.uber.org/zap"
)

type coPlaySession struct {
	Path      string
	ClientIP  string
	EntryName string
	Slot      int
	ClonePath string
	PickCode  string
	FileName  string
	ExpiresAt time.Time
	readyCh   chan struct{}
	initErr   error
}

type coPlayCopyExpiry struct {
	EntryName string
	FileID    string
	Path      string
	ExpiresAt time.Time
}

type coPlayFileOperator interface {
	ListFiles(ctx context.Context, dirID string) ([]models.File, error)
	GetFileByPath(ctx context.Context, path string) (*models.File, error)
	MakeDir(ctx context.Context, parentID, dirName string) (*models.File, error)
	Copy(ctx context.Context, dstDirID string, fileIDs ...string) error
	Rename(ctx context.Context, fileID, newName string) error
	Delete(ctx context.Context, fileIDs ...string) error
}

type coPlayDriver struct {
	entry *poolDriverEntry
}

func (d coPlayDriver) ListFiles(ctx context.Context, dirID string) ([]models.File, error) {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.ListFiles(ctx, dirID)
	}
	return nil, fmt.Errorf("no available coplay list driver")
}

func (d coPlayDriver) GetFileByPath(ctx context.Context, path string) (*models.File, error) {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.GetFileByPath(ctx, path)
	}
	return nil, fmt.Errorf("no available coplay get file driver")
}

func (d coPlayDriver) MakeDir(ctx context.Context, parentID, dirName string) (*models.File, error) {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.MakeDir(ctx, parentID, dirName)
	}
	return nil, fmt.Errorf("no available coplay mkdir driver")
}

func (d coPlayDriver) Copy(ctx context.Context, dstDirID string, fileIDs ...string) error {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.Copy(ctx, dstDirID, fileIDs...)
	}
	return fmt.Errorf("no available coplay copy driver")
}

func (d coPlayDriver) Rename(ctx context.Context, fileID, newName string) error {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.Rename(ctx, fileID, newName)
	}
	return fmt.Errorf("no available coplay rename driver")
}

func (d coPlayDriver) Delete(ctx context.Context, fileIDs ...string) error {
	if d.entry != nil && d.entry.driver != nil {
		return d.entry.driver.Delete(ctx, fileIDs...)
	}
	return fmt.Errorf("no available coplay delete driver")
}

func (p *Plugin115) cleanExpiredCoPlayCopies(parentCtx context.Context) {
	now := time.Now()
	var expired []*coPlayCopyExpiry
	p.coPlayMu.Lock()
	for key, item := range p.coPlayCopies {
		if now.After(item.ExpiresAt) {
			expired = append(expired, item)
			delete(p.coPlayCopies, key)
		}
	}
	p.coPlayMu.Unlock()
	if len(expired) == 0 {
		return
	}

	for _, item := range expired {
		entry := p.findDriverEntry(item.EntryName)
		if entry == nil {
			// Account was removed from the pool; drop stale cleanup record instead of leaking forever.
			continue
		}
		ctx, cancel := context.WithTimeout(parentCtx, 30*time.Second)
		err := (coPlayDriver{entry: entry}).Delete(ctx, item.FileID)
		cancel()
		if err != nil {
			p.logger.Warn("清理同播临时副本失败，将于 1 小时后重试", zap.String("path", item.Path), zap.String("file_id", item.FileID), zap.Error(err))
			p.scheduleCoPlayCopyCleanup(entry, item.FileID, item.Path, time.Hour)
			continue
		}
		p.removeCoPlaySessionsForCopy(item.Path)
	}
}

func (p *Plugin115) assignCoPlaySession(ctx context.Context, entry *poolDriverEntry, path115, clientIP string, source *models.File) (*coPlaySession, error) {
	if source == nil || source.ID == "" {
		return nil, fmt.Errorf("source file is empty")
	}

	now := time.Now()
	p.poolMu.RLock()
	ttl := p.coPlaySessionTTL
	if ttl <= 0 {
		ttl = p.stickyTTL
	}
	p.poolMu.RUnlock()
	if ttl <= 0 {
		ttl = 14400
	}
	entryName := ""
	if entry != nil {
		entryName = entry.name
	}
	sessionKey := coPlaySessionKey(path115, clientIP)

	p.coPlayMu.Lock()
	if existing, ok := p.coPlaySessions[sessionKey]; ok && now.Before(existing.ExpiresAt) &&
		(entryName == "" || existing.EntryName == "" || existing.EntryName == entryName) {
		if existing.readyCh != nil {
			readyCh := existing.readyCh
			p.coPlayMu.Unlock()
			select {
			case <-readyCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			p.coPlayMu.Lock()
			if existing.initErr != nil {
				err := existing.initErr
				p.coPlayMu.Unlock()
				return nil, err
			}
			existing.ExpiresAt = time.Now().Add(time.Duration(ttl) * time.Second)
			cp := *existing
			cp.readyCh = nil
			p.coPlayMu.Unlock()
			return &cp, nil
		}
		existing.ExpiresAt = now.Add(time.Duration(ttl) * time.Second)
		cp := *existing
		p.coPlayMu.Unlock()
		return &cp, nil
	}

	usedSlots := map[int]bool{}
	for key, session := range p.coPlaySessions {
		if now.After(session.ExpiresAt) {
			delete(p.coPlaySessions, key)
			continue
		}
		if session.Path == path115 {
			usedSlots[session.Slot] = true
		}
	}
	slot := 0
	for usedSlots[slot] {
		slot++
	}

	if slot == 0 {
		session := &coPlaySession{
			Path:      path115,
			ClientIP:  clientIP,
			EntryName: entryName,
			Slot:      0,
			PickCode:  source.PickCode,
			FileName:  source.Name,
			ExpiresAt: now.Add(time.Duration(ttl) * time.Second),
		}
		p.coPlaySessions[sessionKey] = session
		cp := *session
		p.coPlayMu.Unlock()
		return &cp, nil
	}

	// Reserve the slot before unlocking so concurrent clients for the same path receive distinct slots.
	reserved := &coPlaySession{
		Path:      path115,
		ClientIP:  clientIP,
		EntryName: entryName,
		Slot:      slot,
		ExpiresAt: now.Add(time.Duration(ttl) * time.Second),
		readyCh:   make(chan struct{}),
	}
	p.coPlaySessions[sessionKey] = reserved
	p.coPlayMu.Unlock()

	clonePath, cloneFile, err := p.ensureCoPlayCopy(ctx, entry, path115, slot, source)
	if err != nil {
		p.coPlayMu.Lock()
		reserved.initErr = err
		if p.coPlaySessions[sessionKey] == reserved {
			delete(p.coPlaySessions, sessionKey)
		}
		close(reserved.readyCh)
		p.coPlayMu.Unlock()
		return nil, err
	}

	p.coPlayMu.Lock()
	reserved.ClonePath = clonePath
	reserved.PickCode = cloneFile.PickCode
	reserved.FileName = cloneFile.Name
	reserved.ExpiresAt = time.Now().Add(time.Duration(ttl) * time.Second)
	ch := reserved.readyCh
	reserved.readyCh = nil
	close(ch)
	cp := *reserved
	p.coPlayMu.Unlock()
	return &cp, nil
}

func (p *Plugin115) ensureCoPlayCopy(ctx context.Context, entry *poolDriverEntry, sourcePath string, slot int, source *models.File) (string, *models.File, error) {
	return p.ensureCoPlayCopyWithDriver(ctx, entry, coPlayDriver{entry: entry}, sourcePath, slot, source)
}

func (p *Plugin115) ensureCoPlayCopyWithDriver(ctx context.Context, entry *poolDriverEntry, drv coPlayFileOperator, sourcePath string, slot int, source *models.File) (string, *models.File, error) {
	parentPath := strings.Trim(filepath.Dir(strings.Trim(filepath.Clean(sourcePath), "/")), "/")
	p.poolMu.RLock()
	copyDir := strings.TrimSpace(p.coPlayCopyDir)
	p.poolMu.RUnlock()
	if copyDir == "" {
		copyDir = defaultCoPlayCopyDir
	}
	targetDirPath := strings.Trim(filepath.Join(copyDir, parentPath), "/")
	targetDirID, err := p.getOrCreateCoPlayDir(ctx, drv, targetDirPath)
	if err != nil {
		return "", nil, err
	}
	existingFiles, err := drv.ListFiles(ctx, targetDirID)
	if err != nil {
		return "", nil, err
	}
	existingIDs := collectFileIDs(existingFiles)

	cloneName := coPlayCloneName(source.Name, slot)
	clonePath := strings.Trim(filepath.Join(targetDirPath, cloneName), "/")
	if existing, err := p.findCoPlayCopy(ctx, drv, targetDirID, cloneName, source); err == nil && existing != nil && existing.PickCode != "" {
		p.scheduleCoPlayCopyCleanup(entry, existing.ID, clonePath, coPlayCopyTTL)
		return clonePath, existing, nil
	}

	if err := drv.Copy(ctx, targetDirID, source.ID); err != nil {
		return "", nil, fmt.Errorf("copy source file failed: %w", err)
	}

	copied, err := p.findNewCopiedSource(ctx, drv, targetDirID, source, existingIDs)
	if err != nil {
		return "", nil, err
	}
	if copied.Name != cloneName {
		if err := drv.Rename(ctx, copied.ID, cloneName); err != nil {
			return "", nil, fmt.Errorf("rename copied file failed: %w", err)
		}
		copied.Name = cloneName
	}
	if copied.PickCode == "" {
		if refreshed, err := drv.GetFileByPath(ctx, clonePath); err == nil && refreshed != nil {
			copied = refreshed
		}
	}
	if copied.PickCode == "" {
		return "", nil, fmt.Errorf("coplay copy has empty pickCode: %s", clonePath)
	}
	p.scheduleCoPlayCopyCleanup(entry, copied.ID, clonePath, coPlayCopyTTL)
	return clonePath, copied, nil
}

func collectFileIDs(files []models.File) map[string]struct{} {
	ids := make(map[string]struct{}, len(files))
	for i := range files {
		if files[i].ID != "" {
			ids[files[i].ID] = struct{}{}
		}
	}
	return ids
}

func (p *Plugin115) scheduleCoPlayCopyCleanup(entry *poolDriverEntry, fileID, path string, ttl time.Duration) {
	if entry == nil || fileID == "" {
		return
	}
	if ttl <= 0 {
		ttl = coPlayCopyTTL
	}
	item := &coPlayCopyExpiry{
		EntryName: entry.name,
		FileID:    fileID,
		Path:      path,
		ExpiresAt: time.Now().Add(ttl),
	}
	p.coPlayMu.Lock()
	if p.coPlayCopies == nil {
		p.coPlayCopies = make(map[string]*coPlayCopyExpiry)
	}
	p.coPlayCopies[coPlayCopyKey(entry.name, fileID)] = item
	p.coPlayMu.Unlock()
}

func (p *Plugin115) removeCoPlaySessionsForCopy(path string) {
	if path == "" {
		return
	}
	p.coPlayMu.Lock()
	for key, session := range p.coPlaySessions {
		if session.ClonePath == path {
			delete(p.coPlaySessions, key)
		}
	}
	p.coPlayMu.Unlock()
}

func (p *Plugin115) findCoPlayCopy(ctx context.Context, drv coPlayFileOperator, targetDirID, cloneName string, source *models.File) (*models.File, error) {
	files, err := drv.ListFiles(ctx, targetDirID)
	if err != nil {
		return nil, err
	}
	for i := range files {
		f := &files[i]
		if f.Name == cloneName && fileMatchesSource(*f, source) {
			return f, nil
		}
	}
	return nil, fmt.Errorf("coplay copy not found: %s", cloneName)
}

func (p *Plugin115) findNewCopiedSource(ctx context.Context, drv coPlayFileOperator, targetDirID string, source *models.File, existingIDs map[string]struct{}) (*models.File, error) {
	var lastErr error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		files, err := drv.ListFiles(ctx, targetDirID)
		if err != nil {
			lastErr = err
			continue
		}
		for i := range files {
			f := &files[i]
			if f.ID == source.ID {
				continue
			}
			if _, ok := existingIDs[f.ID]; ok {
				continue
			}
			if fileMatchesSource(*f, source) {
				return f, nil
			}
		}
	}
	if lastErr != nil {
		return nil, fmt.Errorf("find copied source failed: %w", lastErr)
	}
	return nil, fmt.Errorf("copied source not found")
}

func (p *Plugin115) getOrCreateCoPlayDir(ctx context.Context, drv coPlayFileOperator, dirPath string) (string, error) {
	cleanPath := clean115Path(dirPath)
	if cleanPath == "" {
		return "0", nil
	}
	cacheKey := coPlayOperatorCachePrefix(drv) + "|" + cleanPath
	if cached, ok := p.coPlayDirCache.Load(cacheKey); ok {
		return cached.(string), nil
	}

	currentDirID := "0"
	currentPath := ""
	for _, part := range strings.Split(cleanPath, "/") {
		if part == "" {
			continue
		}
		if currentPath == "" {
			currentPath = part
		} else {
			currentPath += "/" + part
		}
		partCacheKey := coPlayOperatorCachePrefix(drv) + "|" + currentPath
		if cached, ok := p.coPlayDirCache.Load(partCacheKey); ok {
			currentDirID = cached.(string)
			continue
		}
		files, err := drv.ListFiles(ctx, currentDirID)
		if err != nil {
			return "", err
		}

		nextDirID := ""
		for _, f := range files {
			if f.Name == part && f.IsDirFlag == 1 {
				nextDirID = f.ID
				break
			}
		}
		if nextDirID == "" {
			dir, err := drv.MakeDir(ctx, currentDirID, part)
			if err != nil {
				return "", err
			}
			nextDirID = dir.ID
		}
		currentDirID = nextDirID
		p.coPlayDirCache.Store(partCacheKey, currentDirID)
	}
	return currentDirID, nil
}

func (p *Plugin115) getOrCreateGuestDir(ctx context.Context, guest *poolGuestEntry, dirPath string, create bool) (string, error) {
	cleanPath := clean115Path(dirPath)
	if cleanPath == "" {
		return "0", nil
	}
	guestKey := guest.accountKey()
	cacheKey := guestKey + "|" + cleanPath
	if cached, ok := p.guestDirCache.Load(cacheKey); ok {
		return cached.(string), nil
	}

	currentDirID := "0"
	currentPath := ""
	for _, part := range strings.Split(cleanPath, "/") {
		if part == "" {
			continue
		}
		if currentPath == "" {
			currentPath = part
		} else {
			currentPath += "/" + part
		}
		partCacheKey := guestKey + "|" + currentPath
		if cached, ok := p.guestDirCache.Load(partCacheKey); ok {
			currentDirID = cached.(string)
			continue
		}
		files, err := guest.driver.ListFiles(ctx, currentDirID)
		if err != nil {
			return "", err
		}

		nextDirID := ""
		for _, f := range files {
			if f.Name == part && f.IsDirFlag == 1 {
				nextDirID = f.ID
				break
			}
		}
		if nextDirID == "" {
			if !create {
				return "", fmt.Errorf("guest directory not found: %s", dirPath)
			}
			dir, err := guest.driver.MakeDir(ctx, currentDirID, part)
			if err != nil {
				return "", err
			}
			nextDirID = dir.ID
		}
		currentDirID = nextDirID
		p.guestDirCache.Store(partCacheKey, currentDirID)
	}
	return currentDirID, nil
}

func coPlayOperatorCachePrefix(drv coPlayFileOperator) string {
	if d, ok := drv.(coPlayDriver); ok && d.entry != nil {
		return d.entry.name
	}
	if d, ok := drv.(*coPlayDriver); ok && d.entry != nil {
		return d.entry.name
	}
	return "coplay"
}

func coPlaySessionKey(path115, clientIP string) string {
	return path115 + "|" + clientIP
}

func coPlayCopyKey(entryName, fileID string) string {
	return entryName + "|" + fileID
}

func coPlayCloneName(name string, slot int) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	return fmt.Sprintf("%s 复制%d%s", base, slot, ext)
}

func fileMatchesSource(candidate models.File, source *models.File) bool {
	if source == nil {
		return false
	}
	if source.Sha1 != "" && candidate.Sha1 != "" && strings.EqualFold(source.Sha1, candidate.Sha1) {
		return true
	}
	return candidate.Name == source.Name && (source.Size <= 0 || candidate.Size == source.Size)
}
