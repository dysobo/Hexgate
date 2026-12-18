package database

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

type Store struct {
	DB                   *gorm.DB
	Files                *FileStore
	RemoteFolders        *RemoteFolderCacheStore
	RemoteFiles          *RemoteFileCacheStore
	PathPickCodes        *PathPickCodeStore
	EmbyPathCaches       *EmbyPathCacheStore
	EmbyShadowEpisodes   *EmbyShadowEpisodeStore
	TransferLogs         *TransferLogStore
	ShareTransfers       *ShareTransferSnapshotStore
	OrganizerRecords     *OrganizerRecordStore
	MediaPipelineJobs    *MediaPipelineJobStore
	UploadRecords        *UploadRecordStore
	SystemLogs           *SystemLogStore
	StrmTaskRecords      *StrmTaskRecordStore
	ApiRequestLogs       *ApiRequestLogStore
	IPLocationCaches     *IPLocationCacheStore
	EmbyUserAccounts     *EmbyUserAccountStore
	EmbyUserGroups       *EmbyUserGroupStore
	EmbyInvites          *EmbyInviteStore
	PendingDeletions     *PendingDeletionStore
	OrganizerCorrections *OrganizerCorrectionStore
	Subscriptions        *SubscriptionStore
	HexPool              *HexPoolStore
	UserPreferences      *UserPreferenceStore
	LogAnomalyThrottles  *LogAnomalyThrottleStore
	CustomPTAdapters     *CustomPTSiteAdapterStore
	BindingGenerations   *BindingGenerationStore
	StrmLifeEvents       *StrmLifeEventStore
	MediaSegments        *MediaSegmentStore
	ScheduleObligations  *ScheduleObligationStore
	EpisodeClaims        *DownloadEpisodeClaimStore
	EpisodePlans         *DownloadEpisodePlanStore
	logger               *zap.SugaredLogger
	debug115Mode         atomic.Bool
	systemLogHook        func(level, category, message string, metadata any)
	systemLogDedupeMu    sync.Mutex
	systemLogLastSeen    map[string]time.Time
}

func (s *Store) SetDebug115Mode(enabled bool) {
	s.debug115Mode.Store(enabled)
}

func (s *Store) IsDebug115Mode() bool {
	return s.debug115Mode.Load()
}

func (s *Store) SetSystemLogHook(hook func(level, category, message string, metadata any)) {
	s.systemLogHook = hook
}

var globalStore *Store

func InitStore(cfg Config, logger *zap.SugaredLogger) (*Store, error) {
	db, err := Init(cfg)
	if err != nil {
		return nil, fmt.Errorf("init database failed: %w", err)
	}

	if err := RunMigrations(db, logger); err != nil {
		return nil, fmt.Errorf("run migrations failed: %w", err)
	}

	s := &Store{
		DB:                   db,
		Files:                NewFileStore(),
		RemoteFolders:        NewRemoteFolderCacheStore(),
		RemoteFiles:          NewRemoteFileCacheStore(),
		PathPickCodes:        NewPathPickCodeStore(),
		EmbyPathCaches:       NewEmbyPathCacheStore(),
		EmbyShadowEpisodes:   NewEmbyShadowEpisodeStore(),
		TransferLogs:         NewTransferLogStore(),
		ShareTransfers:       NewShareTransferSnapshotStore(),
		OrganizerRecords:     NewOrganizerRecordStore(),
		MediaPipelineJobs:    NewMediaPipelineJobStore(),
		UploadRecords:        NewUploadRecordStore(),
		SystemLogs:           NewSystemLogStore(),
		StrmTaskRecords:      NewStrmTaskRecordStore(),
		ApiRequestLogs:       NewApiRequestLogStore(),
		IPLocationCaches:     NewIPLocationCacheStore(),
		EmbyUserAccounts:     NewEmbyUserAccountStore(),
		EmbyUserGroups:       NewEmbyUserGroupStore(),
		EmbyInvites:          NewEmbyInviteStore(),
		PendingDeletions:     NewPendingDeletionStore(),
		OrganizerCorrections: NewOrganizerCorrectionStore(),
		Subscriptions:        NewSubscriptionStore(),
		HexPool:              NewHexPoolStore(),
		UserPreferences:      NewUserPreferenceStore(),
		LogAnomalyThrottles:  NewLogAnomalyThrottleStore(),
		CustomPTAdapters:     NewCustomPTSiteAdapterStore(),
		BindingGenerations:   NewBindingGenerationStore(),
		StrmLifeEvents:       NewStrmLifeEventStore(),
		MediaSegments:        NewMediaSegmentStore(),
		ScheduleObligations:  NewScheduleObligationStore(),
		EpisodeClaims:        NewDownloadEpisodeClaimStore(),
		EpisodePlans:         NewDownloadEpisodePlanStore(),
		logger:               logger,
	}

	globalStore = s
	return s, nil
}

func GetStore() *Store {
	return globalStore
}

func (s *Store) Close() error {
	return Close()
}

func (s *Store) currentBindingGenerationHighWater() int64 {
	if s == nil || s.DB == nil || s.BindingGenerations == nil {
		return 0
	}
	gen, err := s.BindingGenerations.HighWater(s.DB)
	if err != nil {
		return 0
	}
	return gen
}

func (s *Store) GetPickCodeByPath(path string) (string, error) {
	if s.DB == nil {
		return "", fmt.Errorf("database not initialized")
	}

	minGen := s.currentBindingGenerationHighWater()
	pickCode, err := s.PathPickCodes.GetForGeneration(s.DB, path, minGen)
	if err == nil && pickCode != "" {
		return pickCode, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}

	file, err := s.Files.GetByPath(s.DB, path)
	if err == nil && file.PickCode != "" {
		_ = s.PathPickCodes.SetWithGeneration(s.DB, path, file.PickCode, minGen)
		return file.PickCode, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}

	return "", gorm.ErrRecordNotFound
}

func (s *Store) SetPathPickCode(path, pickCode string) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.PathPickCodes.SetWithGeneration(s.DB, path, pickCode, s.currentBindingGenerationHighWater())
}

func (s *Store) GetEmbyPath(itemID string) (string, error) {
	if s.DB == nil {
		return "", fmt.Errorf("database not initialized")
	}
	return s.EmbyPathCaches.Get(s.DB, itemID)
}

func (s *Store) SetEmbyPath(itemID, path115 string) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.EmbyPathCaches.Set(s.DB, itemID, path115)
}

func (s *Store) SaveFile(f *File) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.Files.Create(s.DB, f)
}

func (s *Store) SaveFiles(files []File) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.Files.BatchCreate(s.DB, files)
}

const systemLogDedupeWindow = 2 * time.Second

func normalizeSystemLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "warning", "warn":
		return "warn"
	case "error", "err":
		return "error"
	case "success", "ok":
		return "success"
	case "debug":
		return "debug"
	default:
		return "info"
	}
}

func normalizeSystemLogMessage(message string) string {
	message = strings.ReplaceAll(message, "\r\n", "\n")
	message = strings.ReplaceAll(message, "\r", "\n")
	return strings.TrimSpace(message)
}

func (s *Store) shouldSkipDuplicateSystemLog(level, category, message string, hasMeta bool) bool {
	if hasMeta {
		return false
	}
	now := time.Now()
	key := level + "\x00" + category + "\x00" + message

	s.systemLogDedupeMu.Lock()
	defer s.systemLogDedupeMu.Unlock()

	if s.systemLogLastSeen == nil {
		s.systemLogLastSeen = make(map[string]time.Time, 32)
	}
	if prev, ok := s.systemLogLastSeen[key]; ok && now.Sub(prev) < systemLogDedupeWindow {
		return true
	}
	s.systemLogLastSeen[key] = now
	if len(s.systemLogLastSeen) > 256 {
		cutoff := now.Add(-systemLogDedupeWindow * 2)
		for k, ts := range s.systemLogLastSeen {
			if ts.Before(cutoff) {
				delete(s.systemLogLastSeen, k)
			}
		}
	}
	return false
}

func (s *Store) LogSystem(level, category, message string, metadata ...any) {
	if s.DB == nil {
		return
	}
	level = normalizeSystemLogLevel(level)
	category = strings.ToLower(strings.TrimSpace(category))
	if category == "" {
		category = "system"
	}
	message = normalizeSystemLogMessage(message)
	if message == "" {
		return
	}
	var meta any
	hasMeta := false
	if len(metadata) > 0 && metadata[0] != nil {
		meta = metadata[0]
		hasMeta = true
	}
	if s.shouldSkipDuplicateSystemLog(level, category, message, hasMeta) {
		return
	}
	if err := s.SystemLogs.Create(s.DB, level, category, message, meta); err != nil {
		if s.logger != nil {
			s.logger.Warnf("写入系统日志失败: %v", err)
		}
	}
	if s.systemLogHook != nil {
		s.systemLogHook(level, category, message, meta)
	}
}

func (s *Store) LogTransfer(path, src, dst, status string, size int64) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.TransferLogs.Create(s.DB, &TransferLog{
		Path:   path,
		Src:    src,
		Dst:    dst,
		Status: status,
		Size:   size,
	})
}

func (s *Store) CreateShareTransferSnapshot(snapshot *ShareTransferSnapshot) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.Create(s.DB, snapshot)
}

func (s *Store) GetShareTransferSnapshot(id uint) (*ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.Get(s.DB, id)
}

func (s *Store) LatestPendingShareTransferSnapshot(savePath string, taskIndex int) (*ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.LatestPending(s.DB, savePath, taskIndex)
}

func (s *Store) ListPendingShareTransferSnapshots(savePath string, taskIndex int) ([]ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.ListPending(s.DB, savePath, taskIndex)
}

func (s *Store) ListProtectedPipelineSnapshots(savePath string, taskIndex int) ([]ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	if s.ShareTransfers == nil {
		return nil, nil
	}
	return s.ShareTransfers.ListProtectedPipeline(s.DB, savePath, taskIndex)
}

func (s *Store) FindPendingShareTransferSnapshot(id uint, savePath string, taskIndex int) (*ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.FindPending(s.DB, id, savePath, taskIndex)
}

func (s *Store) LatestCompletedShareTransferSnapshot(shareCode, savePath string, beforeID uint) (*ShareTransferSnapshot, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.LatestCompletedBefore(s.DB, shareCode, savePath, beforeID)
}

func (s *Store) CompleteShareTransferSnapshot(id uint, filesJSON string, skippedCount, pendingCount int) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.Complete(s.DB, id, filesJSON, skippedCount, pendingCount)
}

func (s *Store) FailShareTransferSnapshot(id uint) error {
	if s.DB == nil || s.ShareTransfers == nil {
		return nil
	}
	return s.ShareTransfers.Fail(s.DB, id)
}

func (s *Store) FailShareTransferSnapshotsByPipelineJob(jobID uint) error {
	if s.DB == nil || s.ShareTransfers == nil {
		return nil
	}
	return s.ShareTransfers.FailByPipelineJobID(s.DB, jobID)
}

func (s *Store) ResetShareTransferSnapshotForRetry(id uint) error {
	if s.DB == nil || s.ShareTransfers == nil {
		return nil
	}
	return s.ShareTransfers.ResetForRetry(s.DB, id)
}

func (s *Store) ExpireStaleShareTransferSnapshots(olderThan time.Duration) (int64, error) {
	if s.DB == nil || s.ShareTransfers == nil {
		return 0, nil
	}
	return s.ShareTransfers.ExpireStale(s.DB, olderThan)
}

func (s *Store) PrepareShareTransferSnapshot(id uint, filesJSON string, skippedCount, pendingCount int) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.Prepare(s.DB, id, filesJSON, skippedCount, pendingCount)
}

func (s *Store) ExistingShareTransferOriginalNames(names []string) (map[string]bool, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.ExistingOriginalNames(s.DB, names)
}

func (s *Store) BatchRecordShareTransferOriginalNames(records []ShareTransferOriginalName) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.ShareTransfers.BatchRecordOriginalNames(s.DB, records)
}

func (s *Store) CreateOrganizerRecord(record *OrganizerRecord) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.Create(s.DB, record)
}

func (s *Store) CreateMediaPipelineJob(job *MediaPipelineJob) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.Create(s.DB, job)
}

func (s *Store) GetMediaPipelineJob(id uint) (*MediaPipelineJob, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.Get(s.DB, id)
}

func (s *Store) UpdateMediaPipelineJob(id uint, values map[string]any) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.Update(s.DB, id, values)
}

func (s *Store) ListRecoverableMediaPipelineJobs() ([]MediaPipelineJob, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.ListRecoverable(s.DB)
}

func (s *Store) ListMediaPipelineJobs(status string, subscriptionID uint, limit, offset int) ([]MediaPipelineJob, int64, error) {
	if s.DB == nil {
		return nil, 0, fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.List(s.DB, status, subscriptionID, limit, offset)
}

func (s *Store) ListActiveMediaPipelineJobsBySubscription(subscriptionID uint) ([]MediaPipelineJob, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.ListActiveBySubscription(s.DB, subscriptionID)
}

func (s *Store) MarkInterruptedMediaPipelineTransfersNeedsReview() error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.MediaPipelineJobs.MarkInterruptedTransfersNeedsReview(s.DB)
}

func (s *Store) GetOrganizerRecord(id uint) (*OrganizerRecord, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.Get(s.DB, id)
}

func (s *Store) LatestSuccessOrganizerRecordByOriginalPaths(taskIndex int, originalPaths []string) (*OrganizerRecord, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.LatestSuccessByOriginalPaths(s.DB, taskIndex, originalPaths)
}

func (s *Store) ListSuccessfulOrganizerRecordsByTask(taskIndex int) ([]OrganizerRecord, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.ListSuccessfulByTask(s.DB, taskIndex)
}

func (s *Store) ListSuccessfulOrganizerRecordsByPipeline(pipelineJobID uint) ([]OrganizerRecord, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.ListSuccessfulByPipeline(s.DB, pipelineJobID)
}

func (s *Store) ListOrganizerRecords(q OrganizerRecordQuery) ([]OrganizerRecord, int64, error) {
	if s.DB == nil {
		return nil, 0, fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.List(s.DB, q)
}

func (s *Store) UpdateOrganizerRecord(id uint, values map[string]any) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.OrganizerRecords.Update(s.DB, id, values)
}

func (s *Store) RecordUpload(taskName, fileName, filePath, remotePath string, fileSize int64, sha1, status, uploadType, message string) error {
	return s.RecordUploadWithED2K(taskName, fileName, filePath, remotePath, fileSize, sha1, "", status, uploadType, message)
}

func (s *Store) RecordUploadWithED2K(taskName, fileName, filePath, remotePath string, fileSize int64, sha1, ed2kLink, status, uploadType, message string) error {
	return s.RecordUploadWithMeta(taskName, "", fileName, filePath, remotePath, fileSize, sha1, ed2kLink, status, uploadType, message)
}

func (s *Store) RecordUploadWithMeta(taskName, driverName, fileName, filePath, remotePath string, fileSize int64, sha1, ed2kLink, status, uploadType, message string) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.UploadRecords.Create(s.DB, &UploadRecord{
		TaskName:   taskName,
		DriverName: strings.TrimSpace(driverName),
		FileName:   fileName,
		FilePath:   filePath,
		RemotePath: remotePath,
		FileSize:   fileSize,
		Sha1:       sha1,
		ED2K:       ed2kLink,
		Status:     status,
		UploadType: uploadType,
		Message:    message,
	})
}

func (s *Store) CreateStrmTask(taskName string, totalFiles int) (*StrmTaskRecord, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	now := time.Now()
	r := &StrmTaskRecord{
		TaskName:       taskName,
		Status:         "running",
		TotalFiles:     totalFiles,
		ProcessedFiles: 0,
		StartedAt:      &now,
	}
	if err := s.StrmTaskRecords.Create(s.DB, r); err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) UpdateStrmTask(id uint, status string, processed int, errMsg string) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.StrmTaskRecords.UpdateStatus(s.DB, id, status, processed, errMsg)
}

func (s *Store) LoadPathPickCodeCache() (map[string]string, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	entries, err := s.PathPickCodes.ListAll(s.DB)
	if err != nil {
		return nil, err
	}
	minGen := s.currentBindingGenerationHighWater()
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		if minGen > 0 && e.BindingGeneration > 0 && e.BindingGeneration < minGen {
			continue
		}
		m[e.Path] = e.PickCode
	}
	return m, nil
}

func (s *Store) BatchLoadPathPickCodes(entries []PathPickCode) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	gen := s.currentBindingGenerationHighWater()
	if gen > 0 {
		for i := range entries {
			if entries[i].BindingGeneration == 0 {
				entries[i].BindingGeneration = gen
			}
		}
	}
	return s.PathPickCodes.BatchSet(s.DB, entries)
}

// PurgeDriverRemoteCaches 清理指定驱动的远程目录/文件缓存，通常在 115 换绑递增 binding_generation 时调用。
func (s *Store) PurgeDriverRemoteCaches(driverName string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	driverName = strings.TrimSpace(driverName)
	var errs []error
	for _, model := range []any{
		&RemoteDirCache{},
		&RemoteFolderCache{},
		&RemoteFileDirCache{},
		&RemoteFileCache{},
	} {
		q := s.DB.Model(model)
		if driverName != "" {
			q = q.Where("driver_name = ?", driverName)
		} else {
			q = q.Where("1 = 1")
		}
		if err := q.Delete(model).Error; err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Store) LogApiRequest(eventType, category, method, reqURL, driverType, accountName string, statusCode int, duration int64, isSuccess bool, errMsg string, clientIP string, extra any) {
	if s.DB == nil {
		return
	}
	if err := s.ApiRequestLogs.Record(s.DB, eventType, category, method, reqURL, driverType, accountName, statusCode, duration, isSuccess, errMsg, clientIP, extra); err != nil {
		if s.logger != nil {
			s.logger.Warnf("写入接口请求日志失败: %v", err)
		}
	}
}

func (s *Store) GetValidIPLocationCache(ip string, now time.Time) (*IPLocationCache, error) {
	if s.DB == nil {
		return nil, gorm.ErrInvalidDB
	}
	return s.IPLocationCaches.GetValid(s.DB, ip, now)
}

func (s *Store) SaveIPLocationCache(cache *IPLocationCache) error {
	if s.DB == nil {
		return gorm.ErrInvalidDB
	}
	return s.IPLocationCaches.Upsert(s.DB, cache)
}

func (s *Store) MarkIPLocationUploaded(ip string, uploadedAt time.Time) error {
	if s.DB == nil {
		return gorm.ErrInvalidDB
	}
	return s.IPLocationCaches.MarkUploaded(s.DB, ip, uploadedAt)
}

func (s *Store) QueryApiRequestLogs(q ApiRequestLogQuery) ([]ApiRequestLog, int64, error) {
	if s.DB == nil {
		return nil, 0, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.List(s.DB, q)
}

func (s *Store) GetApiRequestStatsByEventType(startTime, endTime string) ([]ApiRequestLogStats, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.StatsByEventType(s.DB, startTime, endTime)
}

func (s *Store) GetApiRequestCountByEventType(startTime, endTime string) (map[string]int64, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.CountByEventType(s.DB, startTime, endTime)
}

func (s *Store) GetApiRequestCountByCategory(startTime, endTime string) (map[string]int64, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.CountByCategory(s.DB, startTime, endTime)
}

func (s *Store) GetApiRequestCountByAccount(startTime, endTime string) (map[string]int64, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.CountByAccount(s.DB, startTime, endTime)
}

func (s *Store) GetApiRequestHourlyCount(startTime, endTime string) ([]ApiRequestLogHourlyCount, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.ApiRequestLogs.HourlyCount(s.DB, startTime, endTime)
}

func (s *Store) RunCleanup() error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}

	days30 := 30
	days90 := 90

	var errs []error
	logOrCollect := func(name string, n int64, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			if s.logger != nil {
				s.logger.Warnf("清理过期「%s」失败：%v", name, err)
			}
			return
		}
		if s.logger != nil && n > 0 {
			s.logger.Infof("已清理过期「%s」共 %d 条", name, n)
		}
	}

	n, err := s.SystemLogs.DeleteOlderThan(s.DB, days30)
	logOrCollect("30天前系统日志", n, err)
	n, err = s.TransferLogs.DeleteOlderThan(s.DB, days90)
	logOrCollect("90天前转存日志", n, err)
	n, err = s.UploadRecords.DeleteOlderThan(s.DB, days90)
	logOrCollect("90天前上传记录", n, err)
	n, err = s.StrmTaskRecords.DeleteOlderThan(s.DB, days90)
	logOrCollect("90天前 STRM 记录", n, err)
	n, err = s.ApiRequestLogs.DeleteOlderThan(s.DB, days30)
	logOrCollect("30天前接口请求日志", n, err)
	if s.StrmLifeEvents != nil {
		n, err = s.StrmLifeEvents.DeleteProcessedOlderThan(s.DB, 14)
		logOrCollect("14天前生活事件去重记录", n, err)
	}

	for _, item := range []struct {
		name string
		sql  string
	}{
		{"30天前资源候选记录", "DELETE FROM resource_candidates WHERE created_at < datetime('now', '-30 days')"},
		{"90天前订阅动态记录", "DELETE FROM subscription_activities WHERE created_at < datetime('now', '-90 days')"},
		{"90天前 HexPool 转存记录", "DELETE FROM hexpool_transfer_logs WHERE created_at < datetime('now', '-90 days')"},
	} {
		res := s.DB.Exec(item.sql)
		logOrCollect(item.name, res.RowsAffected, res.Error)
	}

	return errors.Join(errs...)
}

func (s *Store) CreatePendingDeletion(item *PendingDeletion) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.PendingDeletions.Create(s.DB, item)
}

func (s *Store) GetPendingDeletion(id uint) (*PendingDeletion, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.PendingDeletions.Get(s.DB, id)
}

func (s *Store) ListPendingDeletions(status string, limit int) ([]PendingDeletion, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.PendingDeletions.List(s.DB, status, limit)
}

func (s *Store) ListDuePendingDeletions(now time.Time, limit int) ([]PendingDeletion, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.PendingDeletions.ListDue(s.DB, now, limit)
}

func (s *Store) UpdatePendingDeletion(id uint, values map[string]any) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.PendingDeletions.Update(s.DB, id, values)
}

func (s *Store) UpsertOrganizerCorrection(c *OrganizerCorrection) error {
	if s.DB == nil {
		return fmt.Errorf("database not initialized")
	}
	return s.OrganizerCorrections.Upsert(s.DB, c)
}

func (s *Store) FindOrganizerCorrections(normalizedTitle string, mediaYear int, mediaType string) ([]OrganizerCorrection, error) {
	if s.DB == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return s.OrganizerCorrections.Find(s.DB, normalizedTitle, mediaYear, mediaType)
}
