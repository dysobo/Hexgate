package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
)

const pickCodeRefPrefix = "pickcode:"

type Cloud115Adapter interface {
	GetFileInfo(ctx context.Context, accountName, path string) (*models.File, error)
	EnsureDir(ctx context.Context, accountName, dirPath string) (*models.File, error)
	InstantTransferToAccount(ctx context.Context, opts InstantTransferOptions) (*models.File, error)
	GetDownloadInfo(ctx context.Context, accountName, pathOrPickCode, userAgent string) (*models.DownloadInfo, error)
}

type cloud115AccountLookup interface {
	GetAccountFileInfo(ctx context.Context, accountName, path string) (*models.File, error)
}

type InstantTransferOptions struct {
	SourceAccount     string
	TargetAccount     string
	SourcePath        string
	SourcePickCode    string
	TargetDir         string
	TargetDirID       string
	Filename          string
	Size              int64
	Sha1              string
	RangeSignKey      string
	RangeSignValue    string
	SkipExistingCheck bool
	ReusePolicy       string
}

type instantRedirectCacheEntry struct {
	downloadURL   string
	header        http.Header
	expireAt      time.Time
	targetPath    string
	targetAccount string
	pickCode      string
	fileName      string
}

type instantSourceCacheEntry struct {
	file     *models.File
	expireAt time.Time
}

type instantSourceDownloadCacheEntry struct {
	info     *models.DownloadInfo
	expireAt time.Time
}

type instantTransferResult struct {
	entry       *poolDriverEntry
	targetURL   string
	header      http.Header
	trace       string
	fileName    string
	accountName string
	cacheHit    bool
}

type plugin115Adapter struct {
	plugin  *Plugin115
	drivers map[string]*poolDriverEntry
	guests  map[string]*poolGuestEntry
}

func (p *Plugin115) newCloudAdapter() *plugin115Adapter {
	p.poolMu.RLock()
	defer p.poolMu.RUnlock()

	a := &plugin115Adapter{
		plugin:  p,
		drivers: make(map[string]*poolDriverEntry, len(p.driverEntries)),
		guests:  make(map[string]*poolGuestEntry, len(p.guestEntries)+len(p.personalGuests)),
	}
	for _, e := range p.driverEntries {
		if e != nil && e.name != "" {
			a.drivers[e.name] = e
		}
	}
	for _, g := range p.guestEntries {
		if g != nil && g.name != "" {
			a.guests[g.name] = g
		}
	}
	for _, group := range p.personalGuests {
		for _, g := range group {
			if g != nil && g.name != "" {
				a.guests[g.name] = g
			}
		}
	}
	return a
}

func cutPickCodeRef(ref string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(ref), pickCodeRefPrefix)
	if !ok {
		return "", false
	}
	pc := strings.TrimSpace(rest)
	return pc, pc != ""
}

func (a *plugin115Adapter) GetFileInfo(ctx context.Context, accountName, path string) (*models.File, error) {
	var (
		file *models.File
		err  error
	)
	if entry := a.drivers[accountName]; entry != nil && entry.driver != nil {
		if pc, ok := cutPickCodeRef(path); ok {
			file, err = entry.driver.GetFileByPickCode(ctx, pc)
		} else {
			file, err = entry.driver.GetFileByPath(ctx, path)
		}
	} else if guest := a.guests[accountName]; guest != nil && guest.driver != nil {
		if pc, ok := cutPickCodeRef(path); ok {
			file, err = guest.driver.GetFileByPickCode(ctx, pc)
		} else {
			file, err = guest.driver.GetFileByPathFresh(ctx, path)
		}
	} else {
		return nil, fmt.Errorf("source account not found: %s", accountName)
	}
	if err != nil {
		return nil, err
	}
	if file != nil {
		file.Path = clean115Path(path)
	}
	return file, nil
}

func (a *plugin115Adapter) GetAccountFileInfo(ctx context.Context, accountName, path string) (*models.File, error) {
	return a.GetFileInfo(ctx, accountName, path)
}

func (a *plugin115Adapter) EnsureDir(ctx context.Context, accountName, dirPath string) (*models.File, error) {
	guest := a.guests[accountName]
	if guest == nil || guest.driver == nil {
		return nil, fmt.Errorf("target account not found: %s", accountName)
	}
	dirID, err := a.plugin.getOrCreateGuestDir(ctx, guest, dirPath, true)
	if err != nil {
		return nil, err
	}
	if dirID == "" || dirID == "0" {
		return nil, fmt.Errorf("instant transfer target directory must not be root")
	}
	return &models.File{
		ID:        dirID,
		Name:      filepath.Base(clean115Path(dirPath)),
		Path:      clean115Path(dirPath),
		IsDirFlag: 1,
	}, nil
}

func (a *plugin115Adapter) InstantTransferToAccount(ctx context.Context, opts InstantTransferOptions) (*models.File, error) {
	guest := a.guests[opts.TargetAccount]
	if guest == nil || guest.driver == nil {
		return nil, fmt.Errorf("target account not found: %s", opts.TargetAccount)
	}
	targetDirID := opts.TargetDirID
	if targetDirID == "" {
		targetDir, err := a.EnsureDir(ctx, opts.TargetAccount, opts.TargetDir)
		if err != nil {
			return nil, err
		}
		targetDirID = targetDir.ID
	}
	targetPath := clean115Path(filepath.Join(opts.TargetDir, opts.Filename))
	if !opts.SkipExistingCheck {
		if existing, err := guest.driver.GetFileByPathFresh(ctx, targetPath); err == nil && existing != nil && fileMatchesInstant(existing, opts.Filename, opts.Size, opts.Sha1) {
			return existing, nil
		}
	}
	created, err := guest.driver.RapidUploadBySHA1(ctx, targetDirID, opts.Filename, opts.Size, opts.Sha1, opts.RangeSignKey, opts.RangeSignValue)
	if err != nil {
		var rangeErr *sdkdriver.RapidUploadRangeRequiredError
		if errors.As(err, &rangeErr) && rangeErr.SignKey != "" && rangeErr.SignCheck != "" {
			signVal, signErr := a.sourceRangeSHA1(ctx, opts.SourceAccount, opts.SourcePath, opts.SourcePickCode, rangeErr.SignCheck)
			if signErr != nil {
				return nil, fmt.Errorf("calculate range signature failed: %w", signErr)
			}
			created, err = guest.driver.RapidUploadBySHA1(ctx, targetDirID, opts.Filename, opts.Size, opts.Sha1, rangeErr.SignKey, signVal)
		}
		if err != nil {
			if opts.SkipExistingCheck {
				if existing, lookupErr := guest.driver.GetFileByPathFresh(ctx, targetPath); lookupErr == nil && existing != nil && fileMatchesInstant(existing, opts.Filename, opts.Size, opts.Sha1) {
					return existing, nil
				}
			}
			return nil, err
		}
	}
	if created == nil {
		return nil, fmt.Errorf("instant transfer returned empty file")
	}
	if created.PickCode == "" {
		if refreshed, err := guest.driver.GetFileByPathFresh(ctx, targetPath); err == nil && refreshed != nil {
			created = refreshed
		}
	}
	created.Path = targetPath
	return created, nil
}

func (a *plugin115Adapter) sourceRangeSHA1(ctx context.Context, accountName, sourcePath, sourcePickCode, rangeSpec string) (string, error) {
	pickCode := strings.TrimSpace(sourcePickCode)
	if pickCode == "" {
		sourceFile, err := a.GetFileInfo(ctx, accountName, sourcePath)
		if err != nil {
			return "", err
		}
		if sourceFile != nil {
			pickCode = sourceFile.PickCode
		}
	}
	if pickCode == "" {
		return "", fmt.Errorf("source file pickCode empty")
	}
	var (
		dlInfo *models.DownloadInfo
		client *http.Client
		err    error
	)
	if entry := a.drivers[accountName]; entry != nil && entry.driver != nil {
		dlInfo, err = a.plugin.getInstantSourceDownloadInfo(ctx, entry, pickCode)
		client = entry.cdnClient
	} else if guest := a.guests[accountName]; guest != nil && guest.driver != nil {
		dlInfo, err = guest.driver.DownloadInfoWithUA(ctx, pickCode, sdkdriver.UA115Disk)
		client = guest.cdnClient
	} else {
		return "", fmt.Errorf("source account not found: %s", accountName)
	}
	if err != nil {
		return "", err
	}
	if dlInfo == nil || dlInfo.URL == "" {
		return "", fmt.Errorf("source download url empty")
	}
	return sha1RangeFromDownloadURL(ctx, client, dlInfo.URL, dlInfo.Header, rangeSpec)
}

func sha1RangeFromDownloadURL(ctx context.Context, client *http.Client, downloadURL string, dlHeader http.Header, rangeSpec string) (string, error) {
	var start, end int64
	if _, err := fmt.Sscanf(rangeSpec, "%d-%d", &start, &end); err != nil {
		return "", fmt.Errorf("invalid range spec: %w", err)
	}
	if start < 0 || end < start {
		return "", fmt.Errorf("invalid range spec")
	}
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return "", err
	}
	if dlHeader != nil {
		if ua := dlHeader.Get("User-Agent"); ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if cookieVal := dlHeader.Get("Cookie"); cookieVal != "" {
			req.Header.Set("Cookie", cookieVal)
		}
		if referer := dlHeader.Get("Referer"); referer != "" {
			req.Header.Set("Referer", referer)
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", sdkdriver.UA115Disk)
	}
	if req.Header.Get("Referer") == "" {
		req.Header.Set("Referer", "https://115.com/")
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return "", fmt.Errorf("range request status %d", resp.StatusCode)
	}
	h := sha1.New()
	if _, err = io.CopyN(h, resp.Body, end-start+1); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), nil
}

func (a *plugin115Adapter) GetDownloadInfo(ctx context.Context, accountName, pathOrPickCode, userAgent string) (*models.DownloadInfo, error) {
	guest := a.guests[accountName]
	if guest == nil || guest.driver == nil {
		return nil, fmt.Errorf("target account not found: %s", accountName)
	}
	pickCode := pathOrPickCode
	if !looksLikePickCode(pathOrPickCode) {
		file, err := guest.driver.GetFileByPathFresh(ctx, pathOrPickCode)
		if err != nil {
			return nil, err
		}
		pickCode = file.PickCode
	}
	if pickCode == "" {
		return nil, fmt.Errorf("target file pickCode empty")
	}
	return guest.driver.DownloadInfoWithUA(ctx, pickCode, userAgent)
}

func (p *Plugin115) shouldUseInstantTransfer() bool {
	p.poolMu.RLock()
	mode := p.transferMode
	p.poolMu.RUnlock()
	return strings.EqualFold(strings.TrimSpace(mode), "on")
}

func (p *Plugin115) instantTransferTargetGuests(preferred ...*poolGuestEntry) []*poolGuestEntry {
	out := make([]*poolGuestEntry, 0, len(preferred))
	for _, g := range preferred {
		if g != nil {
			out = append(out, g)
		}
	}
	if len(out) > 0 {
		return out
	}
	return p.pickGuestsOrderedByLRU()
}

func (p *Plugin115) getRedirectUrlByInstantTransfer(ctx context.Context, sourceAccount string, targetAccounts []*poolGuestEntry, sourcePath, filename, userAgent string, forceRefresh ...bool) (*instantTransferResult, error) {
	return p.getRedirectUrlByInstantTransferWithAdapter(ctx, p.newCloudAdapter(), sourceAccount, targetAccounts, sourcePath, filename, userAgent, forceRefresh...)
}

func (p *Plugin115) getRedirectUrlByInstantTransferWithAdapter(ctx context.Context, adapter Cloud115Adapter, sourceAccount string, targetAccounts []*poolGuestEntry, sourcePath, filename, userAgent string, forceRefresh ...bool) (*instantTransferResult, error) {
	if adapter == nil {
		return nil, fmt.Errorf("instant transfer adapter is nil")
	}
	if sourceAccount == "" {
		return nil, fmt.Errorf("source account is empty")
	}
	if len(targetAccounts) == 0 {
		return nil, fmt.Errorf("no target guest account configured")
	}

	sourceFile, err := p.getInstantSourceFileInfo(ctx, adapter, sourceAccount, sourcePath)
	if err != nil {
		return nil, fmt.Errorf("get source file info failed: %w", err)
	}
	if sourceFile == nil || sourceFile.Size <= 0 || strings.TrimSpace(sourceFile.Sha1) == "" {
		return nil, fmt.Errorf("source file metadata incomplete")
	}
	if filename == "" {
		filename = sourceFile.Name
	}
	if filename == "" {
		return nil, fmt.Errorf("source file filename empty")
	}

	ordered := orderedGuestEntries(targetAccounts)
	force := len(forceRefresh) > 0 && forceRefresh[0]

	var failures []string
	for i, guest := range ordered {
		if guest == nil || guest.name == "" {
			continue
		}
		targetStateKey := guest.accountKey()
		cacheKey := instantRedirectCacheKey(sourcePath, sourceFile.Size, sourceFile.Sha1, targetStateKey, userAgent)
		if cached, ok := p.getInstantRedirectCache(cacheKey); ok {
			if !force && time.Now().Before(cached.expireAt) && cached.downloadURL != "" {
				return &instantTransferResult{
					targetURL:   cached.downloadURL,
					header:      cached.header,
					trace:       "instant cache hit",
					fileName:    cached.fileName,
					accountName: guest.name,
					cacheHit:    true,
				}, nil
			}
			if cached.pickCode != "" || cached.targetPath != "" {
				dlInfo, err := adapter.GetDownloadInfo(ctx, guest.name, firstNonEmptyString(cached.pickCode, cached.targetPath), userAgent)
				if err == nil && dlInfo != nil && dlInfo.URL != "" {
					unchanged := force && cached.downloadURL != "" && dlInfo.URL == cached.downloadURL
					if unchanged && i < len(ordered)-1 {
						continue
					}
					p.storeInstantRedirectCache(cacheKey, sourcePath, sourceFile, targetStateKey, cached.targetPath, cached.pickCode, dlInfo)
					trace := "instant file cache hit"
					if force {
						trace = "instant refresh ok"
						if unchanged {
							trace = "instant refresh unchanged"
						}
					}
					return &instantTransferResult{
						targetURL:   dlInfo.URL,
						header:      dlInfo.Header,
						trace:       trace,
						fileName:    firstNonEmptyString(dlInfo.FileName, filename),
						accountName: guest.name,
					}, nil
				}
				failures = append(failures, fmt.Sprintf("%s cached download: %v", guest.name, err))
			}
		}

		targetDir, targetPath := p.instantTransferTargetPath(sourcePath, filename)
		lookup, canLookupAccounts := adapter.(cloud115AccountLookup)
		if canLookupAccounts {
			if existing, lookupErr := lookup.GetAccountFileInfo(ctx, guest.name, targetPath); lookupErr == nil && fileMatchesInstant(existing, filename, sourceFile.Size, sourceFile.Sha1) {
				dlInfo, dlErr := adapter.GetDownloadInfo(ctx, guest.name, existing.PickCode, userAgent)
				if dlErr == nil && dlInfo != nil && dlInfo.URL != "" {
					p.saveGuestFileState(targetStateKey, targetDir, targetPath, existing)
					p.storeInstantRedirectCache(cacheKey, sourcePath, sourceFile, targetStateKey, targetPath, existing.PickCode, dlInfo)
					return &instantTransferResult{
						targetURL:   dlInfo.URL,
						header:      dlInfo.Header,
						trace:       "target file hit",
						fileName:    firstNonEmptyString(dlInfo.FileName, filename),
						accountName: guest.name,
					}, nil
				}
			}
		}

		effectiveSourceAccount := sourceAccount
		effectiveSourcePath := sourcePath
		effectiveSourceFile := sourceFile
		if canLookupAccounts {
			if poolSource, poolFile := p.findPublicPoolSource(ctx, lookup, guest.name, targetStateKey, targetPath, sourceFile); poolSource != "" {
				effectiveSourceAccount = poolSource
				effectiveSourcePath = targetPath
				effectiveSourceFile = poolFile
			}
		}

		result, err, _ := p.instantTransferGroup.Do(cacheKey, func() (any, error) {
			sfCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redirectResolveTimeout)
			defer cancel()
			return p.instantTransferOnce(sfCtx, adapter, effectiveSourceAccount, guest.name, targetStateKey, effectiveSourcePath, sourcePath, filename, effectiveSourceFile, userAgent)
		})
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", guest.name, err))
			continue
		}
		if res, _ := result.(*instantTransferResult); res != nil && res.targetURL != "" {
			return res, nil
		}
		failures = append(failures, guest.name+": empty result")
	}

	return nil, fmt.Errorf("all target accounts failed: %s", strings.Join(failures, "; "))
}

func (p *Plugin115) instantTransferOnce(ctx context.Context, adapter Cloud115Adapter, sourceAccount, targetAccount, targetStateKey, sourcePath, originalSourcePath, filename string, sourceFile *models.File, userAgent string) (*instantTransferResult, error) {
	if targetStateKey == "" {
		targetStateKey = targetAccount
	}
	targetDir, targetPath := p.instantTransferTargetPath(originalSourcePath, filename)
	dir, err := adapter.EnsureDir(ctx, targetAccount, targetDir)
	if err != nil {
		return nil, fmt.Errorf("ensure target dir failed: %w", err)
	}

	targetFile, err := adapter.InstantTransferToAccount(ctx, InstantTransferOptions{
		SourceAccount:     sourceAccount,
		TargetAccount:     targetAccount,
		SourcePath:        sourcePath,
		SourcePickCode:    sourceFile.PickCode,
		TargetDir:         targetDir,
		TargetDirID:       dir.ID,
		Filename:          filename,
		Size:              sourceFile.Size,
		Sha1:              sourceFile.Sha1,
		SkipExistingCheck: true,
		ReusePolicy:       "same_name_size_sha1",
	})
	if err != nil {
		return nil, fmt.Errorf("instant transfer failed: %w", err)
	}
	if targetFile == nil || targetFile.PickCode == "" {
		return nil, fmt.Errorf("instant transfer target pickCode empty")
	}
	p.saveGuestFileState(targetStateKey, targetDir, targetPath, targetFile)

	dlInfo, err := adapter.GetDownloadInfo(ctx, targetAccount, targetFile.PickCode, userAgent)
	if err != nil {
		return nil, fmt.Errorf("get target download url failed: %w", err)
	}
	if dlInfo == nil || dlInfo.URL == "" {
		return nil, fmt.Errorf("target download url empty")
	}
	cacheKey := instantRedirectCacheKey(originalSourcePath, sourceFile.Size, sourceFile.Sha1, targetStateKey, userAgent)
	p.storeInstantRedirectCache(cacheKey, originalSourcePath, sourceFile, targetStateKey, targetPath, targetFile.PickCode, dlInfo)
	return &instantTransferResult{
		targetURL:   dlInfo.URL,
		header:      dlInfo.Header,
		trace:       "ok instant transfer",
		fileName:    firstNonEmptyString(dlInfo.FileName, filename),
		accountName: targetAccount,
	}, nil
}

func (p *Plugin115) instantTransferTargetPath(sourcePath, filename string) (string, string) {
	p.poolMu.RLock()
	rawDir := p.instantTransferDir
	p.poolMu.RUnlock()
	targetRoot := clean115Path(rawDir)
	if targetRoot == "" || targetRoot == "." {
		targetRoot = "Hexgate"
	}
	cleanSource := clean115Path(sourcePath)
	if _, ok := cutPickCodeRef(sourcePath); ok || cleanSource == "" {
		targetDir := targetRoot
		return targetDir, clean115Path(filepath.Join(targetDir, filename))
	}
	targetPath := clean115Path(filepath.Join(targetRoot, cleanSource))
	if filename != "" && filepath.Base(targetPath) != filename {
		targetPath = clean115Path(filepath.Join(filepath.Dir(targetPath), filename))
	}
	return clean115Path(filepath.Dir(targetPath)), targetPath
}

func (p *Plugin115) findPublicPoolSource(ctx context.Context, lookup cloud115AccountLookup, targetAccount, targetAccountKey, targetPath string, expected *models.File) (string, *models.File) {
	var selected *poolGuestEntry
	var selectedFile *models.File
	var selectedAt time.Time

	p.poolMu.RLock()
	guests := append([]*poolGuestEntry(nil), p.guestEntries...)
	p.poolMu.RUnlock()

	seenAccountKeys := make(map[string]struct{}, len(guests))
	if targetAccountKey != "" {
		seenAccountKeys[targetAccountKey] = struct{}{}
	}

	for _, guest := range guests {
		if guest == nil || guest.name == "" || guest.name == targetAccount {
			continue
		}
		accountKey := guest.accountKey()
		if accountKey != "" {
			if _, dup := seenAccountKeys[accountKey]; dup {
				continue
			}
			seenAccountKeys[accountKey] = struct{}{}
		}
		file, err := lookup.GetAccountFileInfo(ctx, guest.name, targetPath)
		if err == nil && fileMatchesInstant(file, expected.Name, expected.Size, expected.Sha1) {
			p.guestUseMu.Lock()
			usedAt := p.guestLastUsed[guest.name]
			p.guestUseMu.Unlock()
			if selected == nil || usedAt.Before(selectedAt) {
				selected = guest
				selectedFile = file
				selectedAt = usedAt
			}
		}
	}
	if selected == nil {
		return "", nil
	}
	return selected.name, selectedFile
}

func (p *Plugin115) saveGuestFileState(accountName, parentPath, targetPath string, file *models.File) {
	if p.state == nil || file == nil {
		return
	}
	p.state.UpsertGuestFile(guestFileRecord{
		DriverName: accountName,
		ParentPath: parentPath,
		Path:       targetPath,
		FileID:     file.ID,
		ParentID:   file.CID,
		Name:       file.Name,
		IsDir:      file.IsDirFlag == 1,
		Size:       file.Size,
		ModifiedAt: file.ModTime,
		PickCode:   file.PickCode,
		SHA1:       strings.ToUpper(strings.TrimSpace(file.Sha1)),
		UpdatedAt:  time.Now().Unix(),
	})
}

func (p *Plugin115) getInstantRedirectCache(cacheKey string) (*instantRedirectCacheEntry, bool) {
	if cached, ok := p.instantRedirectCache.Load(cacheKey); ok {
		entry, _ := cached.(*instantRedirectCacheEntry)
		if entry != nil {
			return entry, true
		}
	}
	return nil, false
}

func (p *Plugin115) getInstantSourceFileInfo(ctx context.Context, adapter Cloud115Adapter, sourceAccount, sourcePath string) (*models.File, error) {
	cacheKey := instantSourceCacheKey(sourceAccount, sourcePath)
	if cached, ok := p.instantSourceCache.Load(cacheKey); ok {
		entry, _ := cached.(*instantSourceCacheEntry)
		if entry != nil && entry.file != nil && time.Now().Before(entry.expireAt) {
			cp := *entry.file
			return &cp, nil
		}
	}
	file, err := adapter.GetFileInfo(ctx, sourceAccount, sourcePath)
	if err != nil {
		return nil, err
	}
	if file != nil {
		cp := *file
		p.instantSourceCache.Store(cacheKey, &instantSourceCacheEntry{
			file:     &cp,
			expireAt: time.Now().Add(time.Duration(p.instantCacheTTLSeconds()) * time.Second),
		})
	}
	return file, nil
}

func (p *Plugin115) getInstantSourceDownloadInfo(ctx context.Context, entry *poolDriverEntry, pickCode string) (*models.DownloadInfo, error) {
	if entry == nil || entry.driver == nil || pickCode == "" {
		return nil, fmt.Errorf("source download info unavailable")
	}
	cacheKey := entry.name + "|" + pickCode
	if cached, ok := p.instantSourceDLCache.Load(cacheKey); ok {
		item, _ := cached.(*instantSourceDownloadCacheEntry)
		if item != nil && item.info != nil && item.info.URL != "" && time.Now().Before(item.expireAt) {
			return cloneDownloadInfo(item.info), nil
		}
	}
	info, err := entry.downloadInfoWithUA(ctx, pickCode, sdkdriver.UA115Disk)
	if err != nil {
		return nil, err
	}
	if info != nil && info.URL != "" {
		now := time.Now()
		ttl := p.downloadCacheTTL(info.URL, now)
		if limit := time.Duration(minInt(p.instantCacheTTLSeconds(), 300)) * time.Second; ttl > limit {
			ttl = limit
		}
		p.instantSourceDLCache.Store(cacheKey, &instantSourceDownloadCacheEntry{
			info:     cloneDownloadInfo(info),
			expireAt: now.Add(ttl),
		})
	}
	return info, nil
}

func cloneDownloadInfo(info *models.DownloadInfo) *models.DownloadInfo {
	if info == nil {
		return nil
	}
	cp := *info
	cp.Header = cloneHeader(info.Header)
	return &cp
}

func cloneHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	cp := make(http.Header, len(h))
	for k, values := range h {
		cp[k] = append([]string(nil), values...)
	}
	return cp
}

func (p *Plugin115) instantCacheTTLSeconds() int {
	p.poolMu.RLock()
	ttl := p.cacheTTL
	p.poolMu.RUnlock()
	if ttl > 0 {
		return ttl
	}
	return 300
}

func (p *Plugin115) storeInstantRedirectCache(cacheKey, sourcePath string, sourceFile *models.File, targetAccount, targetPath, pickCode string, dlInfo *models.DownloadInfo) {
	if dlInfo == nil || dlInfo.URL == "" {
		return
	}
	now := time.Now()
	p.instantRedirectCache.Store(cacheKey, &instantRedirectCacheEntry{
		downloadURL:   dlInfo.URL,
		header:        dlInfo.Header,
		expireAt:      now.Add(p.downloadCacheTTL(dlInfo.URL, now)),
		targetPath:    targetPath,
		targetAccount: targetAccount,
		pickCode:      firstNonEmptyString(pickCode, dlInfo.PickCode),
		fileName:      firstNonEmptyString(dlInfo.FileName, sourceFile.Name),
	})
}

func instantRedirectCacheKey(sourcePath string, size int64, sha1Value string, targetAccount string, userAgent string) string {
	return strings.Join([]string{"instant", clean115Path(sourcePath), fmt.Sprintf("%d", size), strings.ToUpper(strings.TrimSpace(sha1Value)), targetAccount, normalizeUserAgent(userAgent)}, "|")
}

func instantSourceCacheKey(sourceAccount, sourcePath string) string {
	return strings.Join([]string{"source", sourceAccount, clean115Path(sourcePath)}, "|")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func orderedGuestEntries(in []*poolGuestEntry) []*poolGuestEntry {
	return append([]*poolGuestEntry(nil), in...)
}

func fileMatchesInstant(file *models.File, name string, size int64, sha1Value string) bool {
	if file == nil || file.IsDirFlag == 1 {
		return false
	}
	if sha1Value != "" && file.Sha1 != "" && strings.EqualFold(file.Sha1, sha1Value) {
		return true
	}
	return file.Name == name && (size <= 0 || file.Size == size)
}
