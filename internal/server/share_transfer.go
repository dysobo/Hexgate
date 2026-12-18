package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/playbackstate"
	"github.com/Qoo-330ml/Hexgate/internal/strm"
)

type shareTransferResult struct {
	ShareCode       string   `json:"share_code"`
	ReceiveCode     string   `json:"receive_code"`
	SavePath        string   `json:"save_path"`
	ReceivedFileIDs []string `json:"received_file_ids"`
	AlreadyReceived bool     `json:"already_received"`
	OrganizerTask   int      `json:"organizer_task"`
	StrmTasks       []int    `json:"strm_tasks"`
	PipelineJobID   uint     `json:"pipeline_job_id"`
}

var (
	shareTransferShareCodeRE        = regexp.MustCompile(`(?i)(?:115(?:cdn)?\.com/)?s/([a-z0-9]+)`)
	shareTransferQueryCodeRE        = regexp.MustCompile(`(?i)(?:password|pwd|receive_code)=([a-z0-9]+)`)
	shareTransferFragmentCodeRE     = regexp.MustCompile(`(?i)#([a-z0-9]{4,})(?:\s|$)`)
	shareTransferLabeledCodeRE      = regexp.MustCompile(`(?i)(?:访问(?:码|密码)|提取码|密码)\s*[:：]?\s*([a-z0-9]+)`)
	shareTransferReceiveCodeValueRE = regexp.MustCompile(`(?i)^[a-z0-9]+$`)
)

type postShareTransferJob struct {
	PipelineJobID    uint
	TaskIndex        int
	Task             gcfg.OrganizerTask
	StrmTasks        []int
	AutoOrganize     bool
	AutoGenerateStrm bool
	TMDBID           int
	MediaType        string
	SeasonNumber     *int
	SnapshotID       uint
}

type postShareTransferQueue struct {
	mu       sync.Mutex
	cond     *sync.Cond
	buckets  map[string]*postShareTransferBucket
	ready    []string
	started  bool
	active   bool
	debounce time.Duration
	maxWait  time.Duration
	runner   func(postShareTransferJob)
}

type postShareTransferBucket struct {
	job      postShareTransferJob
	key      string
	ready    bool
	timer    *time.Timer
	maxTimer *time.Timer
}

func newPostShareTransferQueue(runner func(postShareTransferJob)) *postShareTransferQueue {
	q := &postShareTransferQueue{
		buckets:  make(map[string]*postShareTransferBucket),
		debounce: 15 * time.Second,
		maxWait:  60 * time.Second,
		runner:   runner,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *postShareTransferQueue) Enqueue(job postShareTransferJob) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := postShareTransferJobKey(job)
	if bucket := q.buckets[key]; bucket != nil {
		bucket.job = mergePostShareTransferJobs(bucket.job, job)
		if bucket.timer != nil {
			bucket.timer.Reset(q.debounce)
		}
		return q.queuePositionLocked(key)
	}
	bucket := &postShareTransferBucket{job: job, key: key}
	q.buckets[key] = bucket
	bucket.timer = time.AfterFunc(q.debounce, func() { q.markReady(key) })
	bucket.maxTimer = time.AfterFunc(q.maxWait, func() { q.markReady(key) })
	position := q.queuePositionLocked(key)
	if q.active {
		position++
	}
	if !q.started {
		q.started = true
		go q.run()
	}
	q.cond.Signal()
	return position
}

func (q *postShareTransferQueue) run() {
	for {
		q.mu.Lock()
		for len(q.ready) == 0 {
			q.cond.Wait()
		}
		key := q.ready[0]
		copy(q.ready, q.ready[1:])
		q.ready = q.ready[:len(q.ready)-1]
		bucket := q.buckets[key]
		if bucket == nil {
			q.mu.Unlock()
			continue
		}
		delete(q.buckets, key)
		if bucket.timer != nil {
			bucket.timer.Stop()
		}
		if bucket.maxTimer != nil {
			bucket.maxTimer.Stop()
		}
		job := bucket.job
		q.active = true
		q.mu.Unlock()

		q.runJobSafely(job)

		q.mu.Lock()
		q.active = false
		q.mu.Unlock()
	}
}

func (q *postShareTransferQueue) runJobSafely(job postShareTransferJob) {
	defer func() {
		if r := recover(); r != nil && logger != nil {
			logger.Errorf("分享转存后置队列任务 panic 已捕获: %v", r)
		}
	}()
	q.runner(job)
}

func (q *postShareTransferQueue) markReady(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	bucket := q.buckets[key]
	if bucket == nil || bucket.ready {
		return
	}
	bucket.ready = true
	q.ready = append(q.ready, key)
	q.cond.Signal()
}

func (q *postShareTransferQueue) queuePositionLocked(key string) int {
	position := len(q.ready) + 1
	for existingKey, bucket := range q.buckets {
		if existingKey == key {
			return position
		}
		if !bucket.ready {
			position++
		}
	}
	return position
}

func postShareTransferJobKey(job postShareTransferJob) string {
	if job.PipelineJobID != 0 {
		return fmt.Sprintf("pipeline:%d", job.PipelineJobID)
	}
	return strings.Join([]string{
		strings.TrimSpace(job.Task.DriverName),
		fmt.Sprint(job.TaskIndex),
		clean115Path(job.Task.SourcePath),
		fmt.Sprint(job.SnapshotID),
	}, "|")
}

func mergePostShareTransferJobs(existing, next postShareTransferJob) postShareTransferJob {
	existing.AutoOrganize = existing.AutoOrganize || next.AutoOrganize
	existing.AutoGenerateStrm = existing.AutoGenerateStrm || next.AutoGenerateStrm
	existing.StrmTasks = mergeIntSets(existing.StrmTasks, next.StrmTasks)
	existing.TMDBID, existing.MediaType, existing.SeasonNumber = mergeMediaHint(
		existing.TMDBID, existing.MediaType, existing.SeasonNumber,
		next.TMDBID, next.MediaType, next.SeasonNumber,
	)
	return existing
}

func mergeIntSets(a, b []int) []int {
	seen := make(map[int]bool, len(a)+len(b))
	merged := make([]int, 0, len(a)+len(b))
	for _, value := range append(a, b...) {
		if seen[value] {
			continue
		}
		seen[value] = true
		merged = append(merged, value)
	}
	sort.Ints(merged)
	return merged
}

func mergeMediaHint(aID int, aType string, aSeason *int, bID int, bType string, bSeason *int) (int, string, *int) {
	if aID == 0 && strings.TrimSpace(aType) == "" && aSeason == nil {
		return bID, bType, bSeason
	}
	if bID == 0 && strings.TrimSpace(bType) == "" && bSeason == nil {
		return aID, aType, aSeason
	}
	if aID == bID && strings.TrimSpace(aType) == strings.TrimSpace(bType) && sameOptionalInt(aSeason, bSeason) {
		return aID, aType, aSeason
	}
	return 0, "", nil
}

func sameOptionalInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

var (
	shareTransferPostQueueMu sync.Mutex
	shareTransferPostQueue   *postShareTransferQueue
)

func getShareTransferPostQueue() *postShareTransferQueue {
	shareTransferPostQueueMu.Lock()
	defer shareTransferPostQueueMu.Unlock()
	if shareTransferPostQueue == nil {
		shareTransferPostQueue = newPostShareTransferQueue(runPostShareTransferJob)
	}
	return shareTransferPostQueue
}

func receiveShareTransferPublic(c *gin.Context) {
	handleShareTransfer(c, true)
}

func receiveShareTransferAuthed(c *gin.Context) {
	handleShareTransfer(c, false)
}

func handleShareTransfer(c *gin.Context, requireAPIKey bool) {
	req, err := readShareTransferRequest(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	result, err := runShareTransfer(ctx, req, requireAPIKey)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "API Key") || strings.Contains(err.Error(), "未启用") {
			status = http.StatusUnauthorized
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "分享转存已接收，后续识别整理/STRM 将在后台执行",
		"data":    result,
	})
}

func runShareTransfer(ctx context.Context, req shareTransferRequest, requireAPIKey bool) (out shareTransferResult, retErr error) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return shareTransferResult{}, fmt.Errorf("加载配置失败: %w", err)
	}
	st := cfg.Organizer.ShareTransfer
	if !st.Enabled {
		return shareTransferResult{}, fmt.Errorf("分享转存未启用")
	}
	if requireAPIKey {
		expectedKey := strings.TrimSpace(cfg.System.WebhookAPIKey)
		if expectedKey == "" {
			return shareTransferResult{}, fmt.Errorf("外部分享转存 API Key 未配置")
		}
		if subtle.ConstantTimeCompare([]byte(req.Key), []byte(expectedKey)) != 1 {
			return shareTransferResult{}, fmt.Errorf("分享转存 API Key 无效")
		}
	}

	savePath := strings.TrimSpace(req.SavePath)
	if savePath == "" {
		savePath = strings.TrimSpace(st.SavePath)
	}
	taskIndex, task, err := findOrganizerTaskBySourcePath(cfg, savePath)
	if err != nil {
		return shareTransferResult{}, err
	}
	if !task.Enabled {
		return shareTransferResult{}, fmt.Errorf("保存路径匹配的识别整理任务未启用: %s", savePath)
	}
	var strmTasks []int
	if st.AutoGenerateStrm {
		strmTasks = matchingStrmTaskIndexes(cfg, task)
	}
	pipelineJob, err := buildMediaPipelineJob(req, taskIndex, strmTasks, st.AutoOrganize, st.AutoGenerateStrm)
	if err != nil {
		return shareTransferResult{}, err
	}
	if store == nil {
		return shareTransferResult{}, fmt.Errorf("媒体流水线数据库未初始化")
	}
	if err := store.CreateMediaPipelineJob(pipelineJob); err != nil {
		return shareTransferResult{}, fmt.Errorf("创建媒体流水线任务失败: %w", err)
	}
	defer func() {
		if retErr == nil {
			return
		}
		_ = store.UpdateMediaPipelineJob(pipelineJob.ID, map[string]any{
			"status":        database.MediaPipelineStatusFailed,
			"error_code":    "TRANSFER_FAILED",
			"error_message": retErr.Error(),
		})
	}()

	shareCode, receiveCode, err := parse115ShareLink(req.Link)
	if err != nil {
		return shareTransferResult{}, err
	}

	drv, err := buildShareTransferDriver(cfg, task.DriverName)
	if err != nil {
		return shareTransferResult{}, err
	}

	actionResp, err := drv.ExecuteAction(ctx, "share_transfer", map[string]any{
		"link":         req.Link,
		"save_path":    savePath,
		"share_code":   shareCode,
		"receive_code": receiveCode,
	})
	if err != nil {
		return shareTransferResult{}, fmt.Errorf("分享转存失败: %w", err)
	}

	if parsedShare, _ := actionResp.Data["share_code"].(string); parsedShare != "" {
		shareCode = parsedShare
	}
	if parsedCode, _ := actionResp.Data["receive_code"].(string); parsedCode != "" {
		receiveCode = parsedCode
	}
	alreadyReceived, _ := actionResp.Data["already_received"].(bool)
	if alreadyReceived {
		hexlog.New("info", "organizer", "share.already_received").
			Narrative("分享链接（%s）此前已接收过，将继续推进后续整理与入库流程", shareCode).
			Group("转存", hexlog.Mono("分享码", shareCode), hexlog.Mono("保存目录", savePath)).
			Emit(store)
	}
	receivedIDs := stringSliceFromMap(actionResp.Data, "received_file_ids")
	topLevel := stringSliceFromMap(actionResp.Data, "top_level")
	requestedFiles := intFromAnyValue(actionResp.Data["requested_files"])

	result := shareTransferResult{
		ShareCode:       shareCode,
		ReceiveCode:     receiveCode,
		SavePath:        savePath,
		ReceivedFileIDs: receivedIDs,
		AlreadyReceived: alreadyReceived,
		OrganizerTask:   taskIndex,
		PipelineJobID:   pipelineJob.ID,
	}
	result.StrmTasks = strmTasks

	emitShareTransferCompletionLog(result, task.Name, requestedFiles, st.AutoOrganize, st.AutoGenerateStrm)
	snapshotID := recordPendingShareTransferTopLevel(taskIndex, savePath, shareCode, receiveCode, pipelineJob.ID, topLevel)
	autoOrganize := st.AutoOrganize && snapshotID != 0
	if st.AutoOrganize && !autoOrganize {
		hexlog.New("error", "organizer", "share.snapshot_missing").
			Narrative("分享转存（%s）未能记录目录快照，为防误处理已阻止自动整理", shareCode).
			Group("转存", hexlog.Mono("分享码", shareCode), hexlog.Mono("保存目录", savePath), hexlog.Mono("流水线", fmt.Sprintf("#%d", pipelineJob.ID))).
			Emit(store)
	}
	if err := markMediaPipelineTransferred(pipelineJob.ID, snapshotID, st.AutoOrganize, st.AutoGenerateStrm); err != nil {
		return shareTransferResult{}, err
	}

	if (autoOrganize || st.AutoGenerateStrm) && !(st.AutoOrganize && snapshotID == 0) {
		enqueuePostShareTransferFlow(postShareTransferJob{
			TaskIndex:        taskIndex,
			Task:             task,
			StrmTasks:        result.StrmTasks,
			AutoOrganize:     autoOrganize,
			AutoGenerateStrm: st.AutoGenerateStrm,
			SnapshotID:       snapshotID,
			PipelineJobID:    pipelineJob.ID,
		})
	}

	return result, nil
}

func enqueuePostShareTransferFlow(job postShareTransferJob) {
	position := getShareTransferPostQueue().Enqueue(job)
	if position > 1 && store != nil {
		hexlog.New("info", "organizer", "share.post_queued").
			Narrative("分享转存后续流程已进入队列等待（整理任务 %s，当前排第 %d 位）", formatLogTaskLabel(job.TaskIndex, job.Task.Name), position).
			Metric("队列位置", fmt.Sprintf("第 %d 位", position)).
			Group("任务", hexlog.F("整理任务", formatLogTaskLabel(job.TaskIndex, job.Task.Name)), hexlog.Mono("流水线", fmt.Sprintf("#%d", job.PipelineJobID))).
			Emit(store)
	}
}

func emitShareTransferCompletionLog(result shareTransferResult, taskName string, requestedFiles int, autoOrganize, autoGenerateStrm bool) {
	status := "完成"
	narrative := fmt.Sprintf("分享转存已入库至「%s」：接收 %d / %d 项", hexlog.PathLeaf(result.SavePath), len(result.ReceivedFileIDs), requestedFiles)
	if result.AlreadyReceived {
		status = "已存在"
		narrative = fmt.Sprintf("分享资源已存在于「%s」，本次跳过重复转存（%d 项）", hexlog.PathLeaf(result.SavePath), requestedFiles)
	}
	strmText := formatLogTaskIndexes(result.StrmTasks)
	hexlog.New("success", "organizer", "share.transfer").
		Narrative("%s", narrative).
		FlowLabeled("保存路径", "115 分享/"+result.ShareCode, result.SavePath).
		Metric("接收", fmt.Sprintf("%d / %d", len(result.ReceivedFileIDs), requestedFiles), "good").
		Group("转存",
			hexlog.Mono("分享码", result.ShareCode),
			hexlog.Mono("保存目录", result.SavePath),
			hexlog.F("结果状态", status),
		).
		Group("后续联动",
			hexlog.F("整理任务", formatLogTaskLabel(result.OrganizerTask, taskName)),
			hexlog.F("自动整理", formatLogAutoCN(autoOrganize)),
			hexlog.F("STRM 任务", strmText),
			hexlog.F("自动 STRM", formatLogAutoCN(autoGenerateStrm)),
			hexlog.Mono("流水线", fmt.Sprintf("#%d", result.PipelineJobID)),
		).
		Data("status", status).
		Data("share_code", result.ShareCode).
		Data("save_path", result.SavePath).
		Data("requested", requestedFiles).
		Data("received", len(result.ReceivedFileIDs)).
		Data("organize_task", fmt.Sprintf("#%d", result.OrganizerTask)).
		Data("auto_organize", formatLogAutoCN(autoOrganize)).
		Data("strm_tasks", strmText).
		Data("auto_strm", formatLogAutoCN(autoGenerateStrm)).
		Emit(store)
}

func stringSliceFromMap(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	switch v := m[key].(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func intFromAnyValue(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

func recordPendingShareTransferTopLevel(taskIndex int, savePath, shareCode, receiveCode string, pipelineJobID uint, topLevel []string) uint {
	if store == nil {
		return 0
	}
	if len(topLevel) == 0 {
		return 0
	}
	payload, err := json.Marshal(topLevel)
	if err != nil {
		hexlog.New("warn", "organizer", "share.snapshot_encode_failed").
			Narrative("序列化分享转存目录快照失败（分享码 %s）", shareCode).
			Group("转存", hexlog.Mono("分享码", shareCode), hexlog.Mono("保存目录", savePath)).
			Error(err).
			Emit(store)
		return 0
	}
	snapshot := &database.ShareTransferSnapshot{
		PipelineJobID: pipelineJobID,
		ShareCode:     shareCode,
		ReceiveCode:   receiveCode,
		SavePath:      clean115Path(savePath),
		TaskIndex:     taskIndex,
		TopLevelJSON:  string(payload),
		Status:        "pending",
	}
	if err := store.CreateShareTransferSnapshot(snapshot); err != nil {
		hexlog.New("warn", "organizer", "share.snapshot_save_failed").
			Narrative("保存分享转存目录快照失败（分享码 %s）", shareCode).
			Group("转存", hexlog.Mono("分享码", shareCode), hexlog.Mono("保存目录", savePath)).
			Error(err).
			Emit(store)
		return 0
	}
	return snapshot.ID
}

func runQueuedOrganizerTask(ctx context.Context, taskIndex int, hint *organizer.MediaHint) (organizer.RunResult, error) {
	if orgService == nil {
		return organizer.RunResult{}, fmt.Errorf("识别整理服务未初始化")
	}
	loggedWait := false
	for {
		result, err := orgService.RunTaskBlockingWithResultAndHint(ctx, taskIndex, hint)
		if !isTaskAlreadyRunningError(err) {
			return result, err
		}
		if !loggedWait {
			hexlog.New("info", "organizer", "share.post_wait").
				Narrative("已有识别整理任务正在运行，分享转存后置整理（任务 #%d）正在排队等待", taskIndex).
				Group("排队", hexlog.Mono("整理任务", fmt.Sprintf("#%d", taskIndex))).
				Emit(store)
			loggedWait = true
		}
		if err := sleepOrDone(ctx, 5*time.Second); err != nil {
			return organizer.RunResult{}, err
		}
	}
}

func runQueuedStrmTaskForPaths(ctx context.Context, taskIndex int, paths []string) error {
	return runQueuedStrmTaskForEntries(ctx, taskIndex, strmEntriesFromPaths(paths))
}

func runQueuedStrmTaskForEntries(ctx context.Context, taskIndex int, entries []strm.MediaEntry) error {
	loggedWait := false
	for {
		err := runStrmTaskForEntriesBlocking(ctx, taskIndex, entries)
		if !isTaskAlreadyRunningError(err) {
			return err
		}
		if !loggedWait {
			hexlog.New("info", "strm", "share.post_strm_wait").
				Narrative("已有 STRM 任务正在运行，分享转存后的增量 STRM（任务 #%d，%d 个文件）正在排队等待", taskIndex, len(entries)).
				Metric("待处理文件", fmt.Sprintf("%d 个", len(entries))).
				Group("排队", hexlog.Mono("STRM 任务", fmt.Sprintf("#%d", taskIndex))).
				Emit(store)
			loggedWait = true
		}
		if err := sleepOrDone(ctx, 5*time.Second); err != nil {
			return err
		}
	}
}

func runQueuedStrmTask(ctx context.Context, taskIndex int) error {
	loggedWait := false
	for {
		err := runStrmTaskBlocking(ctx, taskIndex)
		if !isTaskAlreadyRunningError(err) {
			return err
		}
		if !loggedWait {
			hexlog.New("info", "strm", "share.post_strm_wait").
				Narrative("已有 STRM 任务正在运行，分享转存后的全量 STRM（任务 #%d）正在排队等待", taskIndex).
				Group("排队", hexlog.Mono("STRM 任务", fmt.Sprintf("#%d", taskIndex))).
				Emit(store)
			loggedWait = true
		}
		if err := sleepOrDone(ctx, 5*time.Second); err != nil {
			return err
		}
	}
}

func isTaskAlreadyRunningError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "正在运行")
}

func sleepOrDone(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func buildShareTransferDriver(cfg *gcfg.Config, driverName string) (*dualdriver.DualDriver, error) {
	res, err := dualdriver.ResolveConfiguredDriver(cfg, driverName, dualdriver.ResolveOptions{
		AllowDefault:         true,
		SkipPluginLoginCheck: true,
		IsBusyAccount:        playbackstate.HasActiveAccount,
	})
	if err != nil {
		return nil, err
	}
	return res.Driver, nil
}

func findOrganizerTaskBySourcePath(cfg *gcfg.Config, savePath string) (int, gcfg.OrganizerTask, error) {
	return findOrganizerTaskBySourcePathForDriver(cfg, savePath, "")
}

func findOrganizerTaskBySourcePathForDriver(cfg *gcfg.Config, savePath, driverName string) (int, gcfg.OrganizerTask, error) {
	normalized := clean115Path(savePath)
	if normalized == "" {
		return -1, gcfg.OrganizerTask{}, fmt.Errorf("保存路径不能为空")
	}
	wantDriver := strings.TrimSpace(driverName)
	fallbackIdx := -1
	var fallbackTask gcfg.OrganizerTask
	for i, task := range cfg.Organizer.Tasks {
		if clean115Path(task.SourcePath) != normalized {
			continue
		}
		taskDriver := strings.TrimSpace(task.DriverName)
		if wantDriver != "" {
			if strings.EqualFold(taskDriver, wantDriver) {
				return i, task, nil
			}
			if taskDriver == "" && fallbackIdx < 0 {
				fallbackIdx = i
				fallbackTask = task
			}
			continue
		}
		return i, task, nil
	}
	if fallbackIdx >= 0 {
		return fallbackIdx, fallbackTask, nil
	}
	return -1, gcfg.OrganizerTask{}, fmt.Errorf("保存路径必须是识别整理任务的来源目录: %s", savePath)
}

func parse115ShareLink(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("缺少分享链接")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}

	u, err := url.Parse(raw)
	if err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i, part := range parts {
			if part == "s" && i+1 < len(parts) {
				shareCode := strings.TrimSpace(parts[i+1])
				receiveCode := parse115ReceiveCode(raw, u)
				if shareCode != "" && receiveCode != "" {
					return shareCode, receiveCode, nil
				}
			}
		}
	}

	if shareMatch := shareTransferShareCodeRE.FindStringSubmatch(raw); len(shareMatch) == 2 {
		if receiveCode := parse115ReceiveCode(raw, nil); receiveCode != "" {
			return shareMatch[1], receiveCode, nil
		}
	}
	return "", "", fmt.Errorf("无法解析 115 分享链接，请确认链接包含分享码和提取码")
}

func parse115ReceiveCode(raw string, parsed *url.URL) string {
	if parsed != nil {
		for _, key := range []string{"password", "pwd", "receive_code"} {
			if value := strings.TrimSpace(parsed.Query().Get(key)); value != "" {
				return value
			}
		}
		if value := strings.TrimSpace(parsed.Fragment); is115ReceiveCode(value) {
			return value
		}
	}

	if match := shareTransferQueryCodeRE.FindStringSubmatch(raw); len(match) == 2 {
		return match[1]
	}
	if match := shareTransferFragmentCodeRE.FindStringSubmatch(raw); len(match) == 2 {
		return match[1]
	}
	if match := shareTransferLabeledCodeRE.FindStringSubmatch(raw); len(match) == 2 {
		return match[1]
	}
	return ""
}

func is115ReceiveCode(value string) bool {
	if len(value) < 4 {
		return false
	}
	return shareTransferReceiveCodeValueRE.MatchString(value)
}

func matchingStrmTaskIndexes(cfg *gcfg.Config, task gcfg.OrganizerTask) []int {
	targets := []string{task.MovieDestPath, task.TVDestPath}
	seen := make(map[int]bool)
	var indexes []int
	addIdx := func(idx int) {
		if idx < 0 || idx >= len(cfg.Strm.Tasks) || seen[idx] {
			return
		}
		if !cfg.Strm.Tasks[idx].Enabled {
			return
		}
		seen[idx] = true
		indexes = append(indexes, idx)
	}
	if task.StrmTaskIndex >= 0 && task.StrmTaskIndex < len(cfg.Strm.Tasks) {
		addIdx(task.StrmTaskIndex)
	}
	wantDriver := strings.TrimSpace(task.DriverName)
	for i, st := range cfg.Strm.Tasks {
		if !st.Enabled || st.Path == "" {
			continue
		}
		stDriver := strings.TrimSpace(st.DriverName)
		if wantDriver != "" && stDriver != "" && !strings.EqualFold(wantDriver, stDriver) {
			continue
		}
		strmPath := clean115Path(st.Path)
		for _, target := range targets {
			targetPath := clean115Path(target)
			if strmPath == targetPath || isPathWithin(strmPath, targetPath) || isPathWithin(targetPath, strmPath) {
				addIdx(i)
				break
			}
		}
	}
	sort.Ints(indexes)
	return indexes
}

func clean115Path(path string) string {
	path = strings.TrimSpace(path)
	if path == "" || path == "/" {
		return ""
	}
	cleaned := filepath.ToSlash(filepath.Clean(path))
	cleaned = strings.TrimPrefix(cleaned, "./")
	if cleaned == "." {
		return ""
	}
	return strings.Trim(cleaned, "/")
}

func sourcePath(base, name string) string {
	base = clean115Path(base)
	name = strings.Trim(name, "/")
	if base == "" {
		return name
	}
	if name == "" {
		return base
	}
	return base + "/" + name
}

func isPathWithin(path, parent string) bool {
	path = clean115Path(path)
	parent = clean115Path(parent)
	return parent != "" && strings.HasPrefix(path+"/", parent+"/")
}
