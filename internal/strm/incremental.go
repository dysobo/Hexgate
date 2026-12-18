package strm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

const DefaultFullSyncFallbackInterval = 24 * time.Hour

// ChangePoller is an optional capability for backends that expose incremental event polling (e.g., 115 /behavior/detail).
type ChangePoller interface {
	ListChanges(ctx context.Context, cursor string) (*vfs.ChangePage, error)
}

// LifeEventPersistence persists 115 life-event cursors and idempotent event_id deduplication across restarts.
type LifeEventPersistence interface {
	FilterUnprocessedEvents(accountKey string, eventIDs []string) (map[string]bool, error)
	MarkEventsProcessed(accountKey string, changes []vfs.Change) error
	SaveCursorState(accountKey string, bindingGeneration int64, cursor string, processedDelta int64) error
}

type incrementalTaskState struct {
	driverName        string
	bindingGeneration int64
	cursor            string
	lastFullSyncAt    time.Time
	rootCID           string
	cleanRoot         string
	dirMap            map[string]string // dirID -> cleanRemotePath
	fileMap           map[string]string // fileID -> cleanRemotePath
}

// IncrementalTracker maintains per-task 115 /behavior/detail cursors and subtree snapshots
// so scheduled STRM runs poll 1 request when unchanged and apply incremental deltas on small changes.
type IncrementalTracker struct {
	mu               sync.Mutex
	states           map[string]*incrementalTaskState
	fallbackInterval time.Duration
	nowFunc          func() time.Time
	persistence      LifeEventPersistence
}

func NewIncrementalTracker(fallbackInterval time.Duration) *IncrementalTracker {
	if fallbackInterval <= 0 {
		fallbackInterval = DefaultFullSyncFallbackInterval
	}
	return &IncrementalTracker{
		states:           make(map[string]*incrementalTaskState),
		fallbackInterval: fallbackInterval,
		nowFunc:          time.Now,
	}
}

// SetPersistence attaches a durable cursor & event_id deduplication store.
func (t *IncrementalTracker) SetPersistence(p LifeEventPersistence) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.persistence = p
	t.mu.Unlock()
}

func (t *IncrementalTracker) now() time.Time {
	if t != nil && t.nowFunc != nil {
		return t.nowFunc()
	}
	return time.Now()
}

func incrementalTaskKey(driverName, rootPath, outputDir string) string {
	return strings.TrimSpace(driverName) + "\x00" + cleanRemotePath(rootPath) + "\x00" + filepath.Clean(strings.TrimSpace(outputDir))
}

// CaptureStartCursor fetches the latest behavior cursor BEFORE a full scan starts,
// ensuring mutations occurring while the full scan runs are replayed on the next incremental tick.
func CaptureStartCursor(ctx context.Context, drv StrmDriver) string {
	poller, ok := drv.(ChangePoller)
	if !ok {
		return ""
	}
	page, err := poller.ListChanges(vfs.WithBackgroundPriority(ctx), "")
	if err != nil || page == nil {
		return ""
	}
	return strings.TrimSpace(page.Cursor)
}

// RecordFullSyncBaseline stores the directory/file snapshot and pre-scan cursor after a successful full scan.
func (t *IncrementalTracker) RecordFullSyncBaseline(driverName, rootPath, outputDir, cursor string, stats *GenerateStats) {
	t.RecordFullSyncBaselineWithGeneration(driverName, rootPath, outputDir, cursor, 0, stats)
}

// RecordFullSyncBaselineWithGeneration stores the directory/file snapshot, pre-scan cursor, and binding generation.
func (t *IncrementalTracker) RecordFullSyncBaselineWithGeneration(driverName, rootPath, outputDir, cursor string, bindingGeneration int64, stats *GenerateStats) {
	if t == nil || stats == nil || strings.TrimSpace(cursor) == "" || strings.TrimSpace(stats.RootCID) == "" {
		return
	}
	dirCopy := make(map[string]string, len(stats.DirMap))
	for k, v := range stats.DirMap {
		dirCopy[k] = v
	}
	fileCopy := make(map[string]string, len(stats.FileMap))
	for k, v := range stats.FileMap {
		fileCopy[k] = v
	}
	key := incrementalTaskKey(driverName, rootPath, outputDir)
	cleanCursor := strings.TrimSpace(cursor)
	t.mu.Lock()
	t.states[key] = &incrementalTaskState{
		driverName:        strings.TrimSpace(driverName),
		bindingGeneration: bindingGeneration,
		cursor:            cleanCursor,
		lastFullSyncAt:    t.now(),
		rootCID:           stats.RootCID,
		cleanRoot:         cleanRemotePath(rootPath),
		dirMap:            dirCopy,
		fileMap:           fileCopy,
	}
	persistence := t.persistence
	t.mu.Unlock()
	if persistence != nil && strings.TrimSpace(driverName) != "" {
		_ = persistence.SaveCursorState(strings.TrimSpace(driverName), bindingGeneration, cleanCursor, 0)
	}
}

// InvalidateTask clears cached incremental state for a task (forcing the next scheduled run to do a full scan).
func (t *IncrementalTracker) InvalidateTask(driverName, rootPath, outputDir string) {
	if t == nil {
		return
	}
	key := incrementalTaskKey(driverName, rootPath, outputDir)
	t.mu.Lock()
	delete(t.states, key)
	t.mu.Unlock()
}

// InvalidateDriver clears cached incremental states associated with the given driver name (e.g. after 115 rebind).
func (t *IncrementalTracker) InvalidateDriver(driverName string) int {
	if t == nil {
		return 0
	}
	target := strings.TrimSpace(driverName)
	t.mu.Lock()
	defer t.mu.Unlock()
	removed := 0
	for k, st := range t.states {
		if target == "" || (st != nil && strings.EqualFold(st.driverName, target)) {
			delete(t.states, k)
			removed++
		}
	}
	return removed
}

// HasBaseline reports whether a valid baseline exists for the task under the given generation.
func (t *IncrementalTracker) HasBaseline(driverName, rootPath, outputDir string, bindingGeneration int64) bool {
	if t == nil {
		return false
	}
	key := incrementalTaskKey(driverName, rootPath, outputDir)
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.states[key]
	if st == nil || st.cursor == "" || st.rootCID == "" {
		return false
	}
	if bindingGeneration > 0 && st.bindingGeneration > 0 && st.bindingGeneration != bindingGeneration {
		return false
	}
	return t.now().Sub(st.lastFullSyncAt) < t.fallbackInterval
}

// TryIncrementalSync attempts to synchronize a scheduled STRM task via 115 /behavior/detail.
// It returns (stats, true, err) when handled incrementally (including the 0-change 1-request fast path),
// or (nil, false, nil) when the caller should fall back to a full GenerateForPath scan.
func (t *IncrementalTracker) TryIncrementalSync(
	ctx context.Context,
	drv StrmDriver,
	driverName string,
	rootPath string,
	outputDir string,
	allowDeleteOrphans bool,
	task TaskConfig,
	cfg GenConfig,
	log LogFunc,
) (*GenerateStats, bool, error) {
	return t.TryIncrementalSyncWithGeneration(ctx, drv, driverName, rootPath, outputDir, allowDeleteOrphans, 0, task, cfg, log)
}

// TryIncrementalSyncWithGeneration enforces binding_generation fencing and persists cursor/event_id deduplication.
func (t *IncrementalTracker) TryIncrementalSyncWithGeneration(
	ctx context.Context,
	drv StrmDriver,
	driverName string,
	rootPath string,
	outputDir string,
	allowDeleteOrphans bool,
	bindingGeneration int64,
	task TaskConfig,
	cfg GenConfig,
	log LogFunc,
) (*GenerateStats, bool, error) {
	if t == nil {
		return nil, false, nil
	}
	if log == nil {
		log = func(string, ...interface{}) {}
	}
	isCustomStorage := strings.TrimSpace(task.StorageType) != "" && !strings.EqualFold(strings.TrimSpace(task.StorageType), "115")
	if isCustomStorage {
		return nil, false, nil
	}
	poller, ok := drv.(ChangePoller)
	if !ok {
		return nil, false, nil
	}

	key := incrementalTaskKey(driverName, rootPath, outputDir)
	t.mu.Lock()
	state := t.states[key]
	if state == nil || state.cursor == "" || state.rootCID == "" || t.now().Sub(state.lastFullSyncAt) >= t.fallbackInterval {
		t.mu.Unlock()
		return nil, false, nil
	}
	if bindingGeneration > 0 && state.bindingGeneration > 0 && state.bindingGeneration != bindingGeneration {
		delete(t.states, key)
		t.mu.Unlock()
		if log != nil {
			log("检测到 115 绑定代际号变化（旧=%d, 新=%d），已作废旧增量基线并回退全量同步", state.bindingGeneration, bindingGeneration)
		}
		return nil, false, nil
	}
	// Snapshot state maps outside lock so polling and I/O never block other tasks.
	cursor := state.cursor
	cleanRoot := state.cleanRoot
	effectiveGen := bindingGeneration
	if effectiveGen <= 0 {
		effectiveGen = state.bindingGeneration
	}
	persistence := t.persistence
	nextDirs := make(map[string]string, len(state.dirMap))
	for k, v := range state.dirMap {
		nextDirs[k] = v
	}
	nextFiles := make(map[string]string, len(state.fileMap))
	for k, v := range state.fileMap {
		nextFiles[k] = v
	}
	t.mu.Unlock()

	startTime := time.Now()
	page, err := poller.ListChanges(vfs.WithBackgroundPriority(ctx), cursor)
	if err != nil || page == nil || page.Truncated {
		if err != nil && log != nil {
			log("增量事件拉取失败，回退全量同步: %v", err)
		} else if page != nil && page.Truncated && log != nil {
			log("增量事件游标已截断，回退全量同步")
		}
		return nil, false, nil
	}

	// Idempotent event_id deduplication when persistence is attached.
	// Only events actually matched within this task's subtree are marked processed
	// so sibling STRM tasks on the same account never lose their own subtree events.
	activeChanges := page.Changes
	if persistence != nil && strings.TrimSpace(driverName) != "" && len(page.Changes) > 0 {
		eventIDs := make([]string, 0, len(page.Changes))
		for _, ch := range page.Changes {
			if ch.EventID > 0 {
				eventIDs = append(eventIDs, strconv.FormatInt(ch.EventID, 10))
			}
		}
		if len(eventIDs) > 0 {
			if unseen, uErr := persistence.FilterUnprocessedEvents(strings.TrimSpace(driverName), eventIDs); uErr == nil {
				filtered := make([]vfs.Change, 0, len(page.Changes))
				for _, ch := range page.Changes {
					if ch.EventID <= 0 || unseen[strconv.FormatInt(ch.EventID, 10)] {
						filtered = append(filtered, ch)
					}
				}
				activeChanges = filtered
			}
		}
	}

	addedMediaByPath := make(map[string]MediaEntry)
	addedMetaByPath := make(map[string]MediaEntry)
	removedMediaPaths := make(map[string]struct{})
	consumedChanges := make([]vfs.Change, 0, len(activeChanges))

	for _, ch := range activeChanges {
		if ch.IsDir {
			parentPath, parentInScope := nextDirs[ch.ParentID]
			_, selfInScope := nextDirs[ch.RemoteID]
			switch ch.Kind {
			case vfs.ChangeDirCreated:
				if parentInScope && ch.RemoteID != "" && strings.TrimSpace(ch.Name) != "" {
					nextDirs[ch.RemoteID] = joinRemotePath(parentPath, ch.Name)
					consumedChanges = append(consumedChanges, ch)
				}
			case vfs.ChangeMoved, vfs.ChangeRenamed, vfs.ChangeRemoved:
				if selfInScope || parentInScope {
					if log != nil {
						log("检测到目录级变更（%s: %s），改用全量同步以确保 STRM 与孤儿清理一致", humanChangeKind(ch.Kind), ch.Name)
					}
					return nil, false, nil
				}
			}
			continue
		}

		oldPath, hadOld := nextFiles[ch.RemoteID]
		parentPath, parentInScope := nextDirs[ch.ParentID]
		if hadOld || parentInScope {
			consumedChanges = append(consumedChanges, ch)
		}

		switch ch.Kind {
		case vfs.ChangeRemoved:
			if hadOld {
				delete(nextFiles, ch.RemoteID)
				if IsMediaFile(filepath.Base(oldPath), cfg.MediaExtMap) {
					removedMediaPaths[oldPath] = struct{}{}
					delete(addedMediaByPath, oldPath)
				}
			} else if parentInScope {
				if log != nil {
					log("检测到未索引文件删除 (%s)，回退全量同步", ch.Name)
				}
				return nil, false, nil
			}
		case vfs.ChangeAdded, vfs.ChangeMoved, vfs.ChangeRenamed:
			if hadOld {
				newCandidate := ""
				if parentInScope {
					newCandidate = joinRemotePath(parentPath, ch.Name)
				}
				if newCandidate != oldPath {
					delete(nextFiles, ch.RemoteID)
					if IsMediaFile(filepath.Base(oldPath), cfg.MediaExtMap) {
						removedMediaPaths[oldPath] = struct{}{}
						delete(addedMediaByPath, oldPath)
					}
				}
			}
			if parentInScope && strings.TrimSpace(ch.Name) != "" {
				newPath := joinRemotePath(parentPath, ch.Name)
				if ch.RemoteID != "" {
					nextFiles[ch.RemoteID] = newPath
				}
				if IsMediaFile(ch.Name, cfg.MediaExtMap) {
					addedMediaByPath[newPath] = MediaEntry{
						Path:     newPath,
						PickCode: strings.TrimSpace(ch.PickCode),
					}
					delete(removedMediaPaths, newPath)
				} else if task.DownloadMetadata && IsMediaFile(ch.Name, cfg.MetadataExtMap) {
					addedMetaByPath[newPath] = MediaEntry{
						Path:     newPath,
						PickCode: strings.TrimSpace(ch.PickCode),
					}
				}
			}
		}
	}

	commitState := func() {
		nextCursor := strings.TrimSpace(page.Cursor)
		if nextCursor == "" {
			nextCursor = cursor
		}
		t.mu.Lock()
		if cur, ok := t.states[key]; ok && cur != nil {
			cur.cursor = nextCursor
			cur.dirMap = nextDirs
			cur.fileMap = nextFiles
			if effectiveGen > 0 {
				cur.bindingGeneration = effectiveGen
			}
		}
		t.mu.Unlock()
		if persistence != nil && strings.TrimSpace(driverName) != "" {
			if len(consumedChanges) > 0 {
				_ = persistence.MarkEventsProcessed(strings.TrimSpace(driverName), consumedChanges)
			}
			_ = persistence.SaveCursorState(strings.TrimSpace(driverName), effectiveGen, nextCursor, int64(len(consumedChanges)))
		}
	}

	// Fast path: 0 relevant changes in this STRM task's subtree (total: 1 API call).
	if len(addedMediaByPath) == 0 && len(addedMetaByPath) == 0 && len(removedMediaPaths) == 0 {
		commitState()
		if log != nil {
			log("增量事件检查完成：无目标目录变更（仅 1 次请求，跳过全量扫描）")
		}
		return &GenerateStats{
			Incremental: true,
			Duration:    time.Since(startTime).Round(time.Millisecond),
		}, true, nil
	}

	stats := &GenerateStats{Incremental: true}

	if len(addedMediaByPath) > 0 {
		entries := make([]MediaEntry, 0, len(addedMediaByPath))
		for _, e := range addedMediaByPath {
			entries = append(entries, e)
		}
		genStats, genErr := GenerateForEntries(ctx, drv, cleanRoot, outputDir, entries, task, cfg, log)
		if genStats != nil {
			stats.MediaTotal = genStats.MediaTotal
			stats.Created = genStats.Created
			stats.Skipped = genStats.Skipped
			stats.Overwritten = genStats.Overwritten
			stats.Failed = genStats.Failed
			stats.Written = genStats.Written
		}
		if genErr != nil {
			return stats, true, genErr
		}
	}

	if task.DownloadMetadata && len(addedMetaByPath) > 0 {
		metaEntries := make([]MediaEntry, 0, len(addedMetaByPath))
		for _, e := range addedMetaByPath {
			metaEntries = append(metaEntries, e)
		}
		stats.MetadataTotal = len(metaEntries)
		dl, sk, ov, fl := DownloadMetadataFiles(ctx, drv, task.StripPrefix, metaEntries, outputDir, cleanRoot, log)
		stats.MetadataDownloaded = dl
		stats.MetadataSkipped = sk
		stats.MetadataOverwritten = ov
		stats.MetadataFailed = fl
	}

	// Targeted incremental removal deletes only exact paths removed in the cloud subtree,
	// so it is safe even when multiple STRM tasks share a common outputDir.
	if len(removedMediaPaths) > 0 {
		for remPath := range removedMediaPaths {
			relPath := RelativeOutputPath(remPath, cleanRoot, task.StripPrefix)
			if relPath == "" || filepath.Ext(relPath) == "" {
				continue
			}
			_, strmFullPath, err := resolveStrmOutputPath(relPath, outputDir)
			if err != nil {
				continue
			}
			if err := os.Remove(strmFullPath); err == nil {
				stats.RemovedStrm++
				if log != nil {
					log("增量清理已删除源对应的 STRM: %s", relPath)
				}
			}
		}
	}

	commitState()
	stats.Duration = time.Since(startTime).Round(time.Millisecond)
	return stats, true, nil
}

// RecordAddedEntries keeps the in-memory incremental baseline aware of newly organized
// entries written via GenerateForEntries so subsequent life-event deletions/moves resolve cleanly.
func (t *IncrementalTracker) RecordAddedEntries(driverName, rootPath, outputDir string, drv StrmDriver, entries []MediaEntry) {
	if t == nil || len(entries) == 0 {
		return
	}
	cleanRoot := cleanRemotePath(rootPath)
	key := incrementalTaskKey(driverName, rootPath, outputDir)
	t.mu.Lock()
	state := t.states[key]
	t.mu.Unlock()
	if state == nil {
		return
	}
	// Best-effort resolve remote file/dir IDs so incremental removal events can locate them.
	if drv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resolvedDirs := make(map[string]string)
	resolvedFiles := make(map[string]string)
	for _, entry := range entries {
		p := cleanRemotePath(entry.Path)
		if mapped, ok := remapEntryPathToRoot(p, cleanRoot); ok {
			p = mapped
		} else {
			continue
		}
		if f, err := drv.GetFileByPath(ctx, p); err == nil && f != nil && f.ID != "" && !f.IsDir() {
			resolvedFiles[f.ID] = p
		}
		parent := cleanRemotePath(filepath.Dir(p))
		if parent != "" && parent != "." {
			if d, err := drv.GetFileByPath(ctx, parent); err == nil && d != nil && d.ID != "" && d.IsDir() {
				resolvedDirs[d.ID] = parent
			}
		}
	}
	if len(resolvedDirs) == 0 && len(resolvedFiles) == 0 {
		return
	}
	t.mu.Lock()
	if cur := t.states[key]; cur != nil {
		if cur.dirMap == nil {
			cur.dirMap = make(map[string]string)
		}
		if cur.fileMap == nil {
			cur.fileMap = make(map[string]string)
		}
		for id, p := range resolvedDirs {
			cur.dirMap[id] = p
		}
		for id, p := range resolvedFiles {
			cur.fileMap[id] = p
		}
	}
	t.mu.Unlock()
}

func humanChangeKind(kind vfs.ChangeKind) string {
	switch kind {
	case vfs.ChangeAdded:
		return "新增"
	case vfs.ChangeRemoved:
		return "删除"
	case vfs.ChangeMoved:
		return "移动"
	case vfs.ChangeRenamed:
		return "重命名"
	case vfs.ChangeDirCreated:
		return "新建目录"
	default:
		return string(kind)
	}
}
