package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	downloadCompletePollCron     = "@every 1m"
	downloadCompleteRecentWindow = 15 * time.Minute
	downloadCompletePollTimeout  = 45 * time.Second
	downloadCompleteHexgateTag   = "Hexgate"
)

type downloadTorrentWatchState struct {
	incomplete bool
	handled    bool
}

type downloadCompleteOrganizerMonitor struct {
	mu         sync.Mutex
	states     map[string]downloadTorrentWatchState // key: downloaderID:hash
	hintsByKey map[string]subscription.MediaPipelineHint
}

var downloadCompleteOrganizer = &downloadCompleteOrganizerMonitor{
	states:     make(map[string]downloadTorrentWatchState),
	hintsByKey: make(map[string]subscription.MediaPipelineHint),
}

type manualCloudOfflineEntry struct {
	StorageID    string
	TaskID       string
	RawURL       string
	SavePath     string
	PipelineHint subscription.MediaPipelineHint
	CreatedAt    time.Time
}

type manualCloudOfflineMonitor struct {
	mu      sync.Mutex
	entries map[string]manualCloudOfflineEntry
}

var manualOfflineTracker = &manualCloudOfflineMonitor{
	entries: make(map[string]manualCloudOfflineEntry),
}

func (m *manualCloudOfflineMonitor) Track(entry manualCloudOfflineEntry) {
	if m == nil {
		return
	}
	key := strings.TrimSpace(entry.StorageID) + "::" + strings.TrimSpace(firstNonEmpty(entry.TaskID, entry.RawURL))
	if key == "::" {
		return
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now()
	}
	m.mu.Lock()
	m.entries[key] = entry
	m.mu.Unlock()
}

func (m *manualCloudOfflineMonitor) snapshot() map[string]manualCloudOfflineEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]manualCloudOfflineEntry, len(m.entries))
	for k, v := range m.entries {
		out[k] = v
	}
	return out
}

func (m *manualCloudOfflineMonitor) remove(key string) {
	m.mu.Lock()
	delete(m.entries, key)
	m.mu.Unlock()
}

func (m *downloadCompleteOrganizerMonitor) RegisterHint(downloaderID, infoHash string, hint subscription.MediaPipelineHint) {
	if m == nil {
		return
	}
	hash := strings.ToLower(strings.TrimSpace(infoHash))
	dlID := strings.ToLower(strings.TrimSpace(downloaderID))
	if hash == "" || dlID == "" {
		return
	}
	key := dlID + ":" + hash
	m.mu.Lock()
	if m.hintsByKey == nil {
		m.hintsByKey = make(map[string]subscription.MediaPipelineHint)
	}
	m.hintsByKey[key] = hint
	// Mark as incomplete so completion triggers immediately even if observed first time as completed.
	if st, ok := m.states[key]; !ok || !st.handled {
		m.states[key] = downloadTorrentWatchState{incomplete: true, handled: false}
	}
	m.mu.Unlock()
}

func (m *downloadCompleteOrganizerMonitor) popHint(key string) (subscription.MediaPipelineHint, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h, ok := m.hintsByKey[key]
	if ok {
		delete(m.hintsByKey, key)
	}
	return h, ok
}

func registerDownloadCompleteOrganizerScheduler() {
	if cronScheduler == nil {
		return
	}
	id, err := cronScheduler.AddFunc(downloadCompletePollCron, func() {
		pollDownloaderCompletionsForOrganize()
	})
	if err != nil {
		hexlog.New("error", "organizer", "organizer.cron_register_failed").
			Narrative("注册下载完成自动整理定时任务失败（计划：%s）", downloadCompletePollCron).
			Group("调度", hexlog.Mono("Cron", downloadCompletePollCron)).
			Error(err).
			Emit(store)
		return
	}
	logger.Infof("已注册下载完成自动整理定时任务，计划 %s（调度 #%d）", downloadCompletePollCron, id)
	rememberScheduledTask(id, "下载完成自动整理")
}

func pollDownloaderCompletionsForOrganize() {
	cfg, err := gcfg.Load(configPath)
	if err != nil || cfg == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), downloadCompletePollTimeout)
	defer cancel()

	// 1. Poll manual cloud_offline submissions (from Source Search / Link Submit) and wire completed
	//    tasks into locked MediaPipelineJob -> Organizer -> STRM.
	pollManualCloudOfflineTasks(ctx, cfg)

	// 2. Poll active downloaders for newly completed Hexgate-tagged or hint-tracked torrents and
	//    trigger matching local organizer tasks with their preserved MediaHint.
	if orgService == nil {
		return
	}
	dlCat := &serverDownloaderCatalog{cfg: cfg}
	activeDownloaders := dlCat.ListActiveDownloaders()
	if len(activeDownloaders) == 0 {
		return
	}
	now := time.Now()
	for _, dl := range activeDownloaders {
		if ctx.Err() != nil {
			return
		}
		listResp, lErr := dlCat.ListTasks(ctx, dl.ID, vfsplugin.DownloaderListRequest{
			Tags: []string{downloadCompleteHexgateTag},
		})
		if lErr != nil || listResp == nil || len(listResp.Tasks) == 0 {
			continue
		}
		for _, t := range listResp.Tasks {
			hash := strings.ToLower(strings.TrimSpace(t.InfoHash))
			if hash == "" {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(dl.ID)) + ":" + hash
			isComplete := strings.EqualFold(t.State, "completed") || strings.EqualFold(t.State, "seeding") || t.Progress >= 0.999
			shouldTrigger, _ := downloadCompleteOrganizer.observe(key, isComplete, now)
			if !shouldTrigger {
				continue
			}
			taskIdx := matchLocalOrganizerTaskForSavePath(cfg, t.SavePath, t.ContentPath)
			if taskIdx < 0 {
				continue
			}
			var orgHint *organizer.MediaHint
			if h, ok := downloadCompleteOrganizer.popHint(key); ok && h.TMDBID > 0 && (h.MediaType == "movie" || h.MediaType == "tv") {
				orgHint = &organizer.MediaHint{
					TMDBID:       h.TMDBID,
					MediaType:    h.MediaType,
					SeasonNumber: h.SeasonNumber,
					Context: organizer.MediaContext{
						Version:        1,
						Mode:           organizer.MediaIdentityLocked,
						Origin:         organizer.MediaOriginManual,
						MediaType:      h.MediaType,
						TMDBID:         h.TMDBID,
						CanonicalTitle: h.CanonicalTitle,
						OriginalTitle:  h.OriginalTitle,
						Year:           h.Year,
						SeasonNumber:   h.SeasonNumber,
					},
				}
			}
			downloadCompleteOrganizer.markHandled(key)
			go func(idx int, hint *organizer.MediaHint, torrentName string) {
				result, rErr := runQueuedOrganizerTask(context.Background(), idx, hint)
				if rErr != nil {
					hexlog.New("error", "organizer", "organizer.download_complete_failed").
						Narrative("下载完成自动整理「%s」失败", firstNonEmpty(torrentName, fmt.Sprintf("任务 #%d", idx))).
						Error(rErr).
						Emit(store)
					return
				}
				if idx >= 0 && idx < len(cfg.Organizer.Tasks) {
					task := cfg.Organizer.Tasks[idx]
					if task.AutoGenerateStrm && !task.DryRun && (len(result.StrmEntries) > 0 || len(result.StrmPaths) > 0) {
						runOrganizerAutoStrm(idx, result)
					} else if task.TaskType == "local" && len(result.StrmPaths) > 0 {
						for _, p := range result.StrmPaths {
							notifyEmbyStrmGenerated(cfg, filepath.Dir(p))
						}
					}
				}
			}(taskIdx, orgHint, t.Name)
		}
	}
}

func pollManualCloudOfflineTasks(ctx context.Context, cfg *gcfg.Config) {
	entries := manualOfflineTracker.snapshot()
	if len(entries) == 0 {
		return
	}
	backend := &serverDeliveryBackend{cfg: cfg}
	timeout := 6 * time.Hour
	for key, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if time.Since(entry.CreatedAt) > timeout {
			manualOfflineTracker.remove(key)
			continue
		}
		st, err := backend.CheckCloudOffline(ctx, entry.StorageID, entry.TaskID, entry.RawURL)
		if err != nil {
			continue
		}
		switch st.State {
		case "completed":
			manualOfflineTracker.remove(key)
			if strings.TrimSpace(st.Message) != "" {
				if jobID, pErr := backend.CompleteCloudOfflinePipeline(ctx, subscription.CloudOfflineCompleteRequest{
					StorageID:    entry.StorageID,
					TaskID:       entry.TaskID,
					SavePath:     entry.SavePath,
					ItemName:     strings.TrimSpace(st.Message),
					PipelineHint: entry.PipelineHint,
				}); pErr != nil {
					hexlog.New("error", "organizer", "pipeline.manual_offline_failed").
						Narrative("手动云端离线「%s」完成后启动整理流水线失败", st.Message).
						Error(pErr).
						Emit(store)
				} else if jobID > 0 {
					hexlog.New("info", "organizer", "pipeline.manual_offline_started").
						Narrative("手动云端离线「%s」已完成，已进入锁定整理流水线 #%d", st.Message, jobID).
						Emit(store)
				}
			}
		case "failed":
			manualOfflineTracker.remove(key)
			hexlog.New("error", "organizer", "pipeline.manual_offline_failed").
				Narrative("手动云端离线任务失败：%s", firstNonEmpty(st.Message, entry.RawURL)).
				Emit(store)
		}
	}
}

func matchLocalOrganizerTaskForSavePath(cfg *gcfg.Config, savePath, contentPath string) int {
	if cfg == nil {
		return -1
	}
	candidates := []string{strings.TrimSpace(contentPath), strings.TrimSpace(savePath)}
	for i, task := range cfg.Organizer.Tasks {
		if !task.Enabled || task.TaskType != "local" || strings.TrimSpace(task.SourcePath) == "" {
			continue
		}
		src := filepath.Clean(task.SourcePath)
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			cleanCand := filepath.Clean(cand)
			if cleanCand == src || isFilesystemPathWithin(cleanCand, src) {
				return i
			}
		}
	}
	return -1
}

func (m *downloadCompleteOrganizerMonitor) observe(key string, complete bool, now time.Time) (shouldTrigger bool, handledBaseline bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state, seen := m.states[key]
	if state.handled {
		return false, true
	}
	if !complete {
		m.states[key] = downloadTorrentWatchState{incomplete: true, handled: false}
		return false, false
	}
	// Completed torrent.
	if !seen {
		// First observation: only treat as "just finished" when completion is recent,
		// so historical completed torrents don't all fire after restart.
		m.states[key] = downloadTorrentWatchState{incomplete: false, handled: true}
		return false, true
	}
	if state.incomplete {
		return true, false
	}
	// Seen before as complete but not handled (e.g. organizer was busy).
	return true, false
}

func (m *downloadCompleteOrganizerMonitor) markHandled(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.states[key]
	state.incomplete = false
	state.handled = true
	m.states[key] = state
}

func downloadWatchKey(downloaderID uint, hash string) string {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if hash == "" {
		return ""
	}
	return fmt.Sprintf("%d:%s", downloaderID, hash)
}
