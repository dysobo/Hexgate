package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/hexpool"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type actionStorageDriver interface {
	ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error)
}

// serverSourceCatalog bridges internal/subscription to host-managed external UDS source plugins.
type serverSourceCatalog struct {
	cfg *gcfg.Config
}

func (c *serverSourceCatalog) ListActiveSources() []subscription.SourceInstanceDescriptor {
	if c.cfg == nil {
		return nil
	}
	active := c.cfg.ActivePluginInstancesByCategory("source")
	if len(active) == 0 {
		return nil
	}
	manifests := map[string]vfsplugin.Manifest{}
	for _, m := range pluginhost.Default().ListLoadedManifests() {
		manifests[pluginhost.NormalizePluginType(m.ID)] = m
	}
	out := make([]subscription.SourceInstanceDescriptor, 0, len(active))
	for _, inst := range active {
		normType := pluginhost.NormalizePluginType(inst.Type)
		var caps []vfsplugin.Capability
		if m, ok := manifests[normType]; ok {
			caps = m.Capabilities
		}
		out = append(out, subscription.SourceInstanceDescriptor{
			ID:           inst.ID,
			Name:         inst.Name,
			PluginType:   normType,
			Capabilities: caps,
		})
	}
	return out
}

func (c *serverSourceCatalog) acquireSource(instanceID string) (*pluginhost.RemoteSourceClient, error) {
	if c.cfg == nil {
		return nil, fmt.Errorf("配置未加载")
	}
	inst := c.cfg.FindPluginInstanceAny(instanceID)
	if inst == nil || !inst.Enabled || inst.NormalizedCategory() != "source" {
		return nil, fmt.Errorf("未找到启用的资源源插件实例: %s", instanceID)
	}
	pol := pluginhost.HostPolicy{
		APIQPS:         inst.HostPolicy.QPS,
		DownloadQPS:    inst.HostPolicy.DownloadQPS,
		MinIntervalSec: inst.HostPolicy.MinIntervalSec,
		JitterRatio:    inst.HostPolicy.JitterRatio,
		MaxConcurrent:  inst.HostPolicy.MaxConcurrent,
	}
	if pol.MinIntervalSec == 0 && pol.APIQPS == 0 {
		pol.MinIntervalSec = 1.5
		pol.JitterRatio = 0.2
	}
	return pluginhost.Default().AcquireSourceClient(toPluginRPCConfigWithSystem(*inst, c.cfg.System.Proxy), pol)
}

func (c *serverSourceCatalog) SearchSource(ctx context.Context, instanceID string, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	cli, err := c.acquireSource(instanceID)
	if err != nil {
		return nil, err
	}
	return cli.SearchSources(ctx, req)
}

func (c *serverSourceCatalog) FetchSourceFeed(ctx context.Context, instanceID string, req vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error) {
	cli, err := c.acquireSource(instanceID)
	if err != nil {
		return nil, err
	}
	return cli.FetchFeed(ctx, req)
}

func (c *serverSourceCatalog) FetchSourcePayload(ctx context.Context, instanceID string, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
	cli, err := c.acquireSource(instanceID)
	if err != nil {
		return nil, err
	}
	return cli.FetchSourcePayload(ctx, req)
}

func (c *serverSourceCatalog) GetSourceDetail(ctx context.Context, instanceID string, req vfsplugin.SourceDetailRequest) (*vfsplugin.SourceItem, error) {
	cli, err := c.acquireSource(instanceID)
	if err != nil {
		return nil, err
	}
	return cli.GetSourceDetail(ctx, req)
}

// serverDownloaderCatalog bridges internal/subscription to host-managed external UDS downloader plugins.
type serverDownloaderCatalog struct {
	cfg *gcfg.Config
}

func (d *serverDownloaderCatalog) ListActiveDownloaders() []subscription.DownloaderInstanceDescriptor {
	if d.cfg == nil {
		return nil
	}
	active := d.cfg.ActivePluginInstancesByCategory("downloader")
	if len(active) == 0 {
		return nil
	}
	manifests := map[string]vfsplugin.Manifest{}
	for _, m := range pluginhost.Default().ListLoadedManifests() {
		manifests[pluginhost.NormalizePluginType(m.ID)] = m
	}
	out := make([]subscription.DownloaderInstanceDescriptor, 0, len(active))
	for _, inst := range active {
		normType := pluginhost.NormalizePluginType(inst.Type)
		var caps []vfsplugin.Capability
		if m, ok := manifests[normType]; ok {
			caps = m.Capabilities
		}
		out = append(out, subscription.DownloaderInstanceDescriptor{
			ID:           inst.ID,
			Name:         inst.Name,
			PluginType:   normType,
			Capabilities: caps,
		})
	}
	return out
}

func (d *serverDownloaderCatalog) acquireDownloader(downloaderID string) (*pluginhost.RemoteDownloaderClient, error) {
	if d.cfg == nil {
		return nil, fmt.Errorf("配置未加载")
	}
	inst := d.cfg.FindPluginInstanceAny(downloaderID)
	if inst == nil || !inst.Enabled || inst.NormalizedCategory() != "downloader" {
		return nil, fmt.Errorf("未找到启用的下载器插件实例: %s", downloaderID)
	}
	pol := pluginhost.HostPolicy{
		APIQPS:        inst.HostPolicy.QPS,
		MaxConcurrent: inst.HostPolicy.MaxConcurrent,
	}
	if pol.APIQPS == 0 {
		pol.APIQPS = 5
	}
	if pol.MaxConcurrent == 0 {
		pol.MaxConcurrent = 4
	}
	return pluginhost.Default().AcquireDownloaderClient(toPluginRPCConfig(*inst), pol)
}

func (d *serverDownloaderCatalog) GetStatus(ctx context.Context, downloaderID string) (*vfsplugin.DownloaderStatusResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.GetStatus(ctx)
}

func (d *serverDownloaderCatalog) Submit(ctx context.Context, downloaderID string, req vfsplugin.DownloaderSubmitRequest) (*vfsplugin.DownloaderSubmitResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.Submit(ctx, req)
}

func (d *serverDownloaderCatalog) GetTorrent(ctx context.Context, downloaderID string, req vfsplugin.DownloaderGetRequest) (*vfsplugin.DownloaderTask, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.GetTorrent(ctx, req)
}

func (d *serverDownloaderCatalog) ListTasks(ctx context.Context, downloaderID string, req vfsplugin.DownloaderListRequest) (*vfsplugin.DownloaderListResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.ListTasks(ctx, req)
}

func (d *serverDownloaderCatalog) SetFileSelection(ctx context.Context, downloaderID string, req vfsplugin.DownloaderSelectFilesRequest) (*vfsplugin.DownloaderSelectFilesResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.SetFileSelection(ctx, req)
}

func (d *serverDownloaderCatalog) Resume(ctx context.Context, downloaderID, infoHash string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.Resume(ctx, infoHash)
}

func (d *serverDownloaderCatalog) Recheck(ctx context.Context, downloaderID, infoHash string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.Recheck(ctx, infoHash)
}

func (d *serverDownloaderCatalog) SetLocation(ctx context.Context, downloaderID, infoHash, savePath string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetLocation(ctx, infoHash, savePath)
}

func (d *serverDownloaderCatalog) DeleteTasks(ctx context.Context, downloaderID string, req vfsplugin.DownloaderDeleteRequest) (*vfsplugin.DownloaderDeleteResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.DeleteTasks(ctx, req)
}

func (d *serverDownloaderCatalog) GetLimits(ctx context.Context, downloaderID string) (*vfsplugin.DownloaderLimits, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.GetLimits(ctx)
}

func (d *serverDownloaderCatalog) SetLimits(ctx context.Context, downloaderID string, req vfsplugin.DownloaderLimits) (*vfsplugin.DownloaderLimits, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.SetLimits(ctx, req)
}

func (d *serverDownloaderCatalog) PauseTasks(ctx context.Context, downloaderID string, hashes []string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.PauseTasks(ctx, hashes)
}

func (d *serverDownloaderCatalog) ResumeTasks(ctx context.Context, downloaderID string, hashes []string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.ResumeTasks(ctx, hashes)
}

func (d *serverDownloaderCatalog) ReannounceTasks(ctx context.Context, downloaderID string, hashes []string) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.ReannounceTasks(ctx, hashes)
}

func (d *serverDownloaderCatalog) SetCategory(ctx context.Context, downloaderID string, req vfsplugin.DownloaderSetCategoryRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetCategory(ctx, req)
}

func (d *serverDownloaderCatalog) UpdateTags(ctx context.Context, downloaderID string, req vfsplugin.DownloaderTagsRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.UpdateTags(ctx, req)
}

func (d *serverDownloaderCatalog) SetTaskLimits(ctx context.Context, downloaderID string, req vfsplugin.DownloaderTaskLimitsRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetTaskLimits(ctx, req)
}

func (d *serverDownloaderCatalog) SetTaskOptions(ctx context.Context, downloaderID string, req vfsplugin.DownloaderTaskOptionsRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetTaskOptions(ctx, req)
}

func (d *serverDownloaderCatalog) SetQueuePosition(ctx context.Context, downloaderID string, req vfsplugin.DownloaderQueueRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetQueuePosition(ctx, req)
}

func (d *serverDownloaderCatalog) SetShareLimits(ctx context.Context, downloaderID string, req vfsplugin.DownloaderShareLimitsRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.SetShareLimits(ctx, req)
}

func (d *serverDownloaderCatalog) ManageTrackers(ctx context.Context, downloaderID string, req vfsplugin.DownloaderTrackersRequest) error {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return err
	}
	return cli.ManageTrackers(ctx, req)
}

func (d *serverDownloaderCatalog) ReplaceTrackers(ctx context.Context, downloaderID string, req vfsplugin.DownloaderReplaceTrackerRequest) (*vfsplugin.DownloaderReplaceTrackerResponse, error) {
	cli, err := d.acquireDownloader(downloaderID)
	if err != nil {
		return nil, err
	}
	return cli.ReplaceTrackers(ctx, req)
}

// serverDeliveryBackend bridges L1/L2/L3 subscription delivery to Hexgate's VFS storage plugins
// and locked-identity MediaPipelineJob -> Organizer -> Cloud STRM workflow.
type serverDeliveryBackend struct {
	cfg *gcfg.Config
}

func (b *serverDeliveryBackend) StorageProvider(storageID string) string {
	if b.cfg == nil {
		return ""
	}
	target := strings.TrimSpace(storageID)
	if target == "" {
		return ""
	}
	if inst := b.cfg.FindPluginInstance(target); inst != nil {
		return pluginhost.NormalizePluginType(inst.Type)
	}
	for _, mc := range b.cfg.Cookies.MainCookies {
		if strings.EqualFold(strings.TrimSpace(mc.Name), target) {
			return string(vfsplugin.Kind115)
		}
	}
	if b.cfg.FindLogicalMain115Account(target) != nil {
		return string(vfsplugin.Kind115)
	}
	return ""
}

func (b *serverDeliveryBackend) manifestForStorage(storageID string) (vfsplugin.Manifest, bool) {
	prov := b.StorageProvider(storageID)
	if prov == "" {
		return vfsplugin.Manifest{}, false
	}
	for _, m := range pluginhost.Default().ListLoadedManifests() {
		if pluginhost.NormalizePluginType(m.ID) == prov {
			return m, true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if cli, err := pluginhost.Default().EnsureClient(ctx, prov); err == nil {
		if m, err := cli.Manifest(ctx); err == nil && m != nil {
			return *m, true
		}
	}
	return vfsplugin.Manifest{}, false
}

func (b *serverDeliveryBackend) isOpen115Storage(storageID string) bool {
	if b.cfg == nil {
		return false
	}
	target := strings.TrimSpace(storageID)
	if target == "" {
		return false
	}
	if inst := b.cfg.FindPluginInstance(target); inst != nil {
		if pluginhost.NormalizePluginType(inst.Type) == string(vfsplugin.Kind115) {
			if inst.Extra != nil {
				if mode, ok := inst.Extra["auth_mode"].(string); ok {
					lower := strings.ToLower(strings.TrimSpace(mode))
					if lower == "open" || lower == "115open" || lower == "openapi" {
						return true
					}
				}
				hasOpenToken := strings.TrimSpace(fmt.Sprint(inst.Extra["access_token"])) != "" && strings.TrimSpace(fmt.Sprint(inst.Extra["access_token"])) != "<nil>"
				hasCookie := strings.TrimSpace(fmt.Sprint(inst.Extra["cookie"])) != "" && strings.TrimSpace(fmt.Sprint(inst.Extra["cookie"])) != "<nil>"
				if hasOpenToken && !hasCookie && strings.TrimSpace(inst.Token) == "" {
					return true
				}
			}
		}
	}
	return false
}

func (b *serverDeliveryBackend) SupportsShareTransfer(storageID string) bool {
	if b.isOpen115Storage(storageID) {
		return false
	}
	m, ok := b.manifestForStorage(storageID)
	return ok && m.HasCapability(vfsplugin.CapShareTransfer)
}

func (b *serverDeliveryBackend) SupportsOfflineDownload(storageID string) bool {
	if b.isOpen115Storage(storageID) {
		return false
	}
	m, ok := b.manifestForStorage(storageID)
	return ok && m.HasCapability(vfsplugin.CapOfflineDownload)
}

func (b *serverDeliveryBackend) resolveStorageDriver(storageID string) (actionStorageDriver, string, error) {
	if b.cfg == nil {
		return nil, "", fmt.Errorf("配置未加载")
	}
	target := strings.TrimSpace(storageID)
	if inst := b.cfg.FindPluginInstance(target); inst != nil {
		pol := pluginhost.HostPolicy{
			APIQPS:         inst.HostPolicy.QPS,
			DownloadQPS:    inst.HostPolicy.DownloadQPS,
			MinIntervalSec: inst.HostPolicy.MinIntervalSec,
			JitterRatio:    inst.HostPolicy.JitterRatio,
			MaxConcurrent:  inst.HostPolicy.MaxConcurrent,
		}
		drv, err := pluginhost.Default().AcquireDriver(toPluginRPCConfig(*inst), pol)
		return drv, inst.Name, err
	}
	// Fallback to 115 cookie pool via existing buildShareTransferDriver helper.
	// Unwrap DualDriver.VFS() so callers receive the underlying RemoteVFSDriver
	// implementing vfs.Driver (StatByPath/MakeDir) and ExecuteActionLong (upload_local).
	drv, err := buildShareTransferDriver(b.cfg, target)
	if err != nil {
		return nil, target, err
	}
	return unwrapActionStorageDriver(drv), target, nil
}

func unwrapActionStorageDriver(drv actionStorageDriver) actionStorageDriver {
	if drv == nil {
		return nil
	}
	if holder, ok := drv.(interface{ VFS() vfs.Driver }); ok {
		if inner := holder.VFS(); inner != nil {
			if act, ok := inner.(actionStorageDriver); ok {
				return act
			}
		}
	}
	return drv
}

func mapSharePluginError(err error) error {
	if err == nil {
		return nil
	}
	var pe *vfsplugin.PluginError
	if errors.As(err, &pe) && pe != nil {
		if pe.Details != nil {
			switch fmt.Sprint(pe.Details["share_error"]) {
			case "share_expired":
				return fmt.Errorf("%w: %s", subscription.ErrShareExpired, pe.Message)
			case "share_banned":
				return fmt.Errorf("%w: %s", subscription.ErrShareBanned, pe.Message)
			case "quota_exceeded":
				return fmt.Errorf("%w: %s", subscription.ErrQuotaExceeded, pe.Message)
			}
		}
		if pe.Code == vfsplugin.ErrCodeNotFound {
			return fmt.Errorf("%w: %s", subscription.ErrShareExpired, pe.Message)
		}
		if pe.Code == vfsplugin.ErrCodeRiskBlocked {
			return fmt.Errorf("%w: %s", subscription.ErrShareBanned, pe.Message)
		}
	}
	return err
}

func (b *serverDeliveryBackend) ListShareFiles(ctx context.Context, storageID, shareURL, receiveCode string) ([]subscription.ShareFileEntry, string, error) {
	drv, _, err := b.resolveStorageDriver(storageID)
	if err != nil {
		return nil, "", err
	}
	params := map[string]any{"link": shareURL}
	if strings.TrimSpace(receiveCode) != "" {
		params["receive_code"] = strings.TrimSpace(receiveCode)
	}
	resp, err := drv.ExecuteAction(ctx, "share_list", params)
	if err != nil {
		return nil, "", mapSharePluginError(err)
	}
	shareTitle, _ := resp.Data["share_title"].(string)
	if resp.Data["files"] == nil {
		return nil, shareTitle, nil
	}
	rawFiles, err := json.Marshal(resp.Data["files"])
	if err != nil {
		return nil, shareTitle, fmt.Errorf("序列化分享文件列表失败: %w", err)
	}
	var entries []subscription.ShareFileEntry
	if err := json.Unmarshal(rawFiles, &entries); err != nil {
		return nil, shareTitle, fmt.Errorf("解析分享文件列表失败: %w", err)
	}
	return entries, shareTitle, nil
}

func (b *serverDeliveryBackend) TransferShare(ctx context.Context, req subscription.ShareTransferRequest) (*subscription.ShareTransferOutcome, error) {
	if b.cfg == nil {
		return nil, fmt.Errorf("配置未加载")
	}
	drv, driverName, err := b.resolveStorageDriver(req.StorageID)
	if err != nil {
		return nil, err
	}

	savePath := strings.TrimSpace(req.SavePath)
	taskIndex := -1
	var task gcfg.OrganizerTask
	if req.PipelineHint.OrganizerTaskIndex != nil && *req.PipelineHint.OrganizerTaskIndex >= 0 && *req.PipelineHint.OrganizerTaskIndex < len(b.cfg.Organizer.Tasks) {
		taskIndex = *req.PipelineHint.OrganizerTaskIndex
		task = b.cfg.Organizer.Tasks[taskIndex]
		if savePath == "" {
			savePath = strings.TrimSpace(task.SourcePath)
		}
	}
	if savePath == "" {
		savePath = strings.TrimSpace(b.cfg.Organizer.ShareTransfer.SavePath)
	}
	if taskIndex < 0 && savePath != "" {
		if idx, matched, findErr := findOrganizerTaskBySourcePathForDriver(b.cfg, savePath, driverName); findErr == nil {
			taskIndex = idx
			task = matched
		}
	}
	if savePath == "" {
		savePath = "/待整理"
	}

	params := map[string]any{
		"link":      req.ShareURL,
		"save_path": savePath,
	}
	if strings.TrimSpace(req.ReceiveCode) != "" {
		params["receive_code"] = strings.TrimSpace(req.ReceiveCode)
	}
	if len(req.FileIDs) > 0 {
		params["file_ids"] = req.FileIDs
	}
	if len(req.FileNames) > 0 {
		params["file_names"] = req.FileNames
	}

	resp, err := drv.ExecuteAction(ctx, "share_transfer", params)
	if err != nil {
		return nil, mapSharePluginError(err)
	}

	receivedIDs := stringSliceFromMap(resp.Data, "received_file_ids")
	alreadyReceived, _ := resp.Data["already_received"].(bool)
	topLevel := stringSliceFromMap(resp.Data, "top_level")
	if len(topLevel) == 0 && len(req.FileNames) > 0 {
		topLevel = req.FileNames
	}
	shareCode, _ := resp.Data["share_code"].(string)
	receiveCode, _ := resp.Data["receive_code"].(string)

	outcome := &subscription.ShareTransferOutcome{
		SavePath:        savePath,
		ReceivedFileIDs: receivedIDs,
		AlreadyReceived: alreadyReceived,
		RemotePath:      savePath,
	}

	// Wire into MediaPipelineJob -> Organizer -> Cloud STRM when an organizer task is matched.
	if store != nil && taskIndex >= 0 && task.Enabled {
		strmTasks := req.PipelineHint.StrmTaskIndexes
		if len(strmTasks) == 0 {
			strmTasks = b.resolvePlaybackStrmTasks(task, req.PipelineHint.PlaybackStorageID, driverName)
		}
		autoOrganize := b.cfg.Organizer.ShareTransfer.AutoOrganize
		autoSTRM := (b.cfg.Organizer.ShareTransfer.AutoGenerateStrm || len(strmTasks) > 0) && autoOrganize
		seasonNum := req.PipelineHint.SeasonNumber
		if strings.EqualFold(strings.TrimSpace(req.PipelineHint.MediaType), "movie") {
			seasonNum = nil
		}
		pipeReq := shareTransferRequest{
			Link:              req.ShareURL,
			SavePath:          savePath,
			SubscriptionID:    req.PipelineHint.SubscriptionID,
			TMDBID:            req.PipelineHint.TMDBID,
			MediaType:         req.PipelineHint.MediaType,
			CanonicalTitle:    req.PipelineHint.CanonicalTitle,
			OriginalTitle:     req.PipelineHint.OriginalTitle,
			Year:              req.PipelineHint.Year,
			SeasonNumber:      seasonNum,
			Origin:            req.PipelineHint.Origin,
			OverwriteExisting: req.PipelineHint.OverwriteExisting,
		}
		pipeJob, pErr := buildMediaPipelineJob(pipeReq, taskIndex, strmTasks, autoOrganize, autoSTRM)
		if pErr != nil {
			hexlog.New("error", "subscription", "sub.share_pipeline_build_failed").
				Narrative("分享转存完成后构建媒体流水线失败，已阻止跳过整理直接入库").
				Group("路径", hexlog.Mono("转存目录", savePath)).
				Error(pErr).
				Emit(store)
			return outcome, fmt.Errorf("构建媒体整理流水线失败: %w", pErr)
		}
		if cErr := store.CreateMediaPipelineJob(pipeJob); cErr != nil {
			hexlog.New("error", "subscription", "sub.share_pipeline_save_failed").
				Narrative("分享转存完成后保存媒体流水线失败").
				Group("路径", hexlog.Mono("转存目录", savePath)).
				Error(cErr).
				Emit(store)
			return outcome, fmt.Errorf("保存媒体整理流水线失败: %w", cErr)
		}
		outcome.PipelineJobID = pipeJob.ID
		var snapID uint
		if autoOrganize {
			snapID = recordPendingShareTransferTopLevel(taskIndex, savePath, shareCode, receiveCode, pipeJob.ID, topLevel)
		}
		if mErr := markMediaPipelineTransferred(pipeJob.ID, snapID, autoOrganize, autoSTRM); mErr != nil {
			hexlog.New("error", "subscription", "sub.share_pipeline_ready_failed").
				Narrative("分享转存后更新媒体流水线 #%d 状态失败", pipeJob.ID).
				Error(mErr).
				Emit(store)
			return outcome, mErr
		}
		if (autoOrganize && snapID > 0) || autoSTRM {
			enqueuePostShareTransferFlow(postShareTransferJob{
				PipelineJobID:    pipeJob.ID,
				TaskIndex:        taskIndex,
				Task:             task,
				StrmTasks:        strmTasks,
				AutoOrganize:     autoOrganize && snapID > 0,
				AutoGenerateStrm: autoSTRM,
				TMDBID:           req.PipelineHint.TMDBID,
				MediaType:        req.PipelineHint.MediaType,
				SeasonNumber:     seasonNum,
				SnapshotID:       snapID,
			})
		}
	}
	return outcome, nil
}

// resolvePlaybackStrmTasks supports transfer_storage_id + playback_storage_id separation:
// when a subscription targets OpenList/WebDAV for STRM playback, prefer STRM tasks bound to that playback storage.
func (b *serverDeliveryBackend) resolvePlaybackStrmTasks(task gcfg.OrganizerTask, playbackStorageID, transferDriverName string) []int {
	if b.cfg == nil {
		return nil
	}
	if pb := strings.TrimSpace(playbackStorageID); pb != "" && !strings.EqualFold(pb, transferDriverName) {
		var matched []int
		pbName := pb
		if inst := b.cfg.FindPluginInstance(pb); inst != nil && inst.Name != "" {
			pbName = inst.Name
		}
		for idx, st := range b.cfg.Strm.Tasks {
			if !st.Enabled {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(st.DriverName), pb) || strings.EqualFold(strings.TrimSpace(st.DriverName), pbName) {
				matched = append(matched, idx)
			}
		}
		if len(matched) > 0 {
			return matched
		}
	}
	return matchingStrmTaskIndexes(b.cfg, task)
}

func (b *serverDeliveryBackend) resolveCloudOfflineTarget(storageID, reqSavePath string, hint subscription.MediaPipelineHint) (int, gcfg.OrganizerTask, string) {
	savePath := strings.TrimSpace(reqSavePath)
	taskIndex := -1
	var task gcfg.OrganizerTask
	if b.cfg == nil {
		return taskIndex, task, savePath
	}
	if hint.OrganizerTaskIndex != nil && *hint.OrganizerTaskIndex >= 0 && *hint.OrganizerTaskIndex < len(b.cfg.Organizer.Tasks) {
		taskIndex = *hint.OrganizerTaskIndex
		task = b.cfg.Organizer.Tasks[taskIndex]
		if savePath == "" {
			savePath = strings.TrimSpace(task.SourcePath)
		}
	}
	if savePath == "" {
		savePath = strings.TrimSpace(b.cfg.Organizer.ShareTransfer.SavePath)
	}
	if taskIndex < 0 && savePath != "" {
		_, driverName, _ := b.resolveStorageDriver(storageID)
		if idx, matched, findErr := findOrganizerTaskBySourcePathForDriver(b.cfg, savePath, driverName); findErr == nil {
			taskIndex = idx
			task = matched
		}
	}
	return taskIndex, task, savePath
}

func (b *serverDeliveryBackend) SubmitCloudOffline(ctx context.Context, req subscription.CloudOfflineRequest) (string, error) {
	drv, _, err := b.resolveStorageDriver(req.StorageID)
	if err != nil {
		return "", err
	}
	dirID := "0"
	_, _, savePath := b.resolveCloudOfflineTarget(req.StorageID, req.SavePath, req.PipelineHint)
	if savePath != "" && savePath != "/" {
		if vfsDrv, ok := drv.(vfs.Driver); ok {
			entry, statErr := ensureRemoteDirPath(ctx, vfsDrv, savePath)
			if statErr != nil || entry == nil || strings.TrimSpace(entry.ID) == "" {
				return "", fmt.Errorf("创建或解析离线保存目录 %s 失败: %w", savePath, statErr)
			}
			dirID = entry.ID
		} else if statter, ok := drv.(interface {
			StatByPath(ctx context.Context, cleanPath string) (*vfs.Entry, error)
		}); ok {
			entry, statErr := statter.StatByPath(ctx, savePath)
			if statErr != nil || entry == nil || strings.TrimSpace(entry.ID) == "" {
				return "", fmt.Errorf("解析离线保存目录 %s 失败: %w", savePath, statErr)
			}
			dirID = entry.ID
		} else {
			return "", fmt.Errorf("存储驱动不支持查询离线保存目录: %s", savePath)
		}
	}
	prov := b.StorageProvider(req.StorageID)
	var resp *vfsplugin.ActionResponse
	switch prov {
	case "123pan":
		resp, err = drv.ExecuteAction(ctx, "offline_download", map[string]any{
			"url":    req.URL,
			"dir_id": dirID,
		})
	case "guangyapan":
		params := map[string]any{"url": req.URL}
		if dirID != "" && dirID != "0" {
			params["parent_id"] = dirID
		}
		resp, err = drv.ExecuteAction(ctx, "offline_download", params)
	default:
		resp, err = drv.ExecuteAction(ctx, "offline_add", map[string]any{
			"urls":   []string{req.URL},
			"dir_id": dirID,
		})
	}
	if err != nil {
		return "", err
	}
	if resp != nil {
		if tid := strings.TrimSpace(resp.TaskID); tid != "" {
			return tid, nil
		}
		if resp.Data != nil {
			if rawID, ok := resp.Data["task_id"]; ok && fmt.Sprint(rawID) != "" && fmt.Sprint(rawID) != "0" {
				return strings.TrimSpace(fmt.Sprint(rawID)), nil
			}
		}
	}
	return fmt.Sprintf("offline-%d", time.Now().UnixNano()), nil
}

// CompleteCloudOfflinePipeline creates a locked MediaPipelineJob + ShareTransferSnapshot once a
// cloud offline download finishes, so the landed files are organized with the subscription's TMDB ID.
func (b *serverDeliveryBackend) CompleteCloudOfflinePipeline(ctx context.Context, req subscription.CloudOfflineCompleteRequest) (uint, error) {
	if b.cfg == nil || store == nil {
		return 0, nil
	}
	taskIndex, task, savePath := b.resolveCloudOfflineTarget(req.StorageID, req.SavePath, req.PipelineHint)
	if taskIndex < 0 || !task.Enabled {
		return 0, nil
	}
	itemName := strings.TrimSpace(req.ItemName)
	if itemName == "" {
		return 0, fmt.Errorf("云端离线完成但驱动未返回落地文件名，无法安全构建锁定快照")
	}
	_, driverName, _ := b.resolveStorageDriver(req.StorageID)
	strmTasks := req.PipelineHint.StrmTaskIndexes
	if len(strmTasks) == 0 {
		strmTasks = b.resolvePlaybackStrmTasks(task, req.PipelineHint.PlaybackStorageID, driverName)
	}
	autoOrganize := b.cfg.Organizer.ShareTransfer.AutoOrganize
	autoSTRM := (b.cfg.Organizer.ShareTransfer.AutoGenerateStrm || len(strmTasks) > 0) && autoOrganize
	if !autoOrganize && !autoSTRM {
		return 0, nil
	}
	origin := strings.TrimSpace(req.PipelineHint.Origin)
	if origin == "" {
		origin = "subscription"
	}
	seasonNum := req.PipelineHint.SeasonNumber
	if strings.EqualFold(strings.TrimSpace(req.PipelineHint.MediaType), "movie") {
		seasonNum = nil
	}
	pipeReq := shareTransferRequest{
		SavePath:          savePath,
		SubscriptionID:    req.PipelineHint.SubscriptionID,
		TMDBID:            req.PipelineHint.TMDBID,
		MediaType:         req.PipelineHint.MediaType,
		CanonicalTitle:    req.PipelineHint.CanonicalTitle,
		OriginalTitle:     req.PipelineHint.OriginalTitle,
		Year:              req.PipelineHint.Year,
		SeasonNumber:      seasonNum,
		Origin:            origin,
		OverwriteExisting: req.PipelineHint.OverwriteExisting,
	}
	pipeJob, err := buildMediaPipelineJob(pipeReq, taskIndex, strmTasks, autoOrganize, autoSTRM)
	if err != nil {
		return 0, err
	}
	if err := store.CreateMediaPipelineJob(pipeJob); err != nil {
		return 0, err
	}
	shareCode := "offline"
	if tid := strings.TrimSpace(req.TaskID); tid != "" {
		shareCode = "offline:" + tid
	}
	var snapID uint
	if autoOrganize {
		snapID = recordPendingShareTransferTopLevel(taskIndex, savePath, shareCode, "", pipeJob.ID, []string{itemName})
	}
	if err := markMediaPipelineTransferred(pipeJob.ID, snapID, autoOrganize, autoSTRM); err != nil {
		return pipeJob.ID, err
	}
	if (autoOrganize && snapID > 0) || autoSTRM {
		enqueuePostShareTransferFlow(postShareTransferJob{
			PipelineJobID:    pipeJob.ID,
			TaskIndex:        taskIndex,
			Task:             task,
			StrmTasks:        strmTasks,
			AutoOrganize:     autoOrganize && snapID > 0,
			AutoGenerateStrm: autoSTRM,
			TMDBID:           req.PipelineHint.TMDBID,
			MediaType:        req.PipelineHint.MediaType,
			SeasonNumber:     seasonNum,
			SnapshotID:       snapID,
		})
	}
	return pipeJob.ID, nil
}

func extractMagnetInfoHash(rawURL string) string {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	idx := strings.Index(lower, "xt=urn:btih:")
	if idx < 0 {
		return ""
	}
	rest := lower[idx+len("xt=urn:btih:"):]
	if amp := strings.IndexByte(rest, '&'); amp >= 0 {
		rest = rest[:amp]
	}
	return strings.TrimSpace(rest)
}

func (b *serverDeliveryBackend) CheckCloudOffline(ctx context.Context, storageID, taskID, rawURL string) (subscription.CloudOfflineStatus, error) {
	drv, _, err := b.resolveStorageDriver(storageID)
	if err != nil {
		return subscription.CloudOfflineStatus{}, err
	}
	prov := b.StorageProvider(storageID)
	switch prov {
	case "123pan":
		resp, err := drv.ExecuteAction(ctx, "offline_status", map[string]any{"task_id": strings.TrimSpace(taskID)})
		if err != nil {
			return subscription.CloudOfflineStatus{}, err
		}
		var stCode int
		var pct float64
		if resp != nil && resp.Data != nil {
			if v, ok := resp.Data["status"]; ok {
				fmt.Sscan(fmt.Sprint(v), &stCode)
			}
			if v, ok := resp.Data["progress_pct"]; ok {
				fmt.Sscan(fmt.Sprint(v), &pct)
			}
		}
		switch stCode {
		case 2:
			return subscription.CloudOfflineStatus{State: "completed", Percent: 100, Message: strings.TrimSpace(resp.Message)}, nil
		case -1, 1:
			return subscription.CloudOfflineStatus{State: "failed", Percent: pct, Message: firstNonEmpty(strings.TrimSpace(resp.Message), "123网盘离线失败")}, nil
		default:
			return subscription.CloudOfflineStatus{State: "running", Percent: pct, Message: strings.TrimSpace(resp.Message)}, nil
		}

	case "guangyapan":
		params := map[string]any{"limit": "20"}
		if tid := strings.TrimSpace(taskID); tid != "" && !strings.HasPrefix(tid, "offline-") {
			params["task_id"] = tid
		}
		resp, err := drv.ExecuteAction(ctx, "offline_tasks", params)
		if err != nil {
			return subscription.CloudOfflineStatus{}, err
		}
		if resp == nil || resp.Data["tasks"] == nil {
			return subscription.CloudOfflineStatus{State: "pending"}, nil
		}
		rawTasks, err := json.Marshal(resp.Data["tasks"])
		if err != nil {
			return subscription.CloudOfflineStatus{}, err
		}
		var tasks []struct {
			TaskID   string `json:"task_id"`
			FileName string `json:"file_name"`
			Status   int    `json:"status"`
			ErrMsg   string `json:"err_msg"`
		}
		if err := json.Unmarshal(rawTasks, &tasks); err != nil {
			return subscription.CloudOfflineStatus{}, err
		}
		for _, t := range tasks {
			if taskID != "" && !strings.HasPrefix(taskID, "offline-") && !strings.EqualFold(strings.TrimSpace(t.TaskID), strings.TrimSpace(taskID)) {
				continue
			}
			switch t.Status {
			case 2, 3, 100:
				return subscription.CloudOfflineStatus{State: "completed", Percent: 100, Message: strings.TrimSpace(t.FileName)}, nil
			case -1, 4, 5:
				return subscription.CloudOfflineStatus{State: "failed", Percent: 0, Message: firstNonEmpty(strings.TrimSpace(t.ErrMsg), "光鸭离线失败")}, nil
			default:
				return subscription.CloudOfflineStatus{State: "running", Percent: 0, Message: strings.TrimSpace(t.FileName)}, nil
			}
		}
		return subscription.CloudOfflineStatus{State: "pending"}, nil
	}

	// Default 115 offline_list polling across up to 5 pages so queues > 1 page are never missed.
	needle := strings.ToLower(strings.TrimSpace(rawURL))
	needleHash := extractMagnetInfoHash(rawURL)
	cleanTaskID := strings.TrimSpace(taskID)
	for page := 1; page <= 5; page++ {
		resp, err := drv.ExecuteAction(ctx, "offline_list", map[string]any{"page": page})
		if err != nil {
			return subscription.CloudOfflineStatus{}, err
		}
		if resp == nil || resp.Data["tasks"] == nil {
			break
		}
		rawTasks, err := json.Marshal(resp.Data["tasks"])
		if err != nil {
			return subscription.CloudOfflineStatus{}, fmt.Errorf("序列化云端离线任务列表失败: %w", err)
		}
		var tasks []struct {
			InfoHash string  `json:"info_hash"`
			URL      string  `json:"url"`
			Status   int     `json:"status"`
			Percent  float64 `json:"percentDone"`
			Name     string  `json:"name"`
		}
		if err := json.Unmarshal(rawTasks, &tasks); err != nil {
			return subscription.CloudOfflineStatus{}, fmt.Errorf("解析云端离线任务列表失败: %w", err)
		}
		if len(tasks) == 0 {
			break
		}
		for _, t := range tasks {
			tURL := strings.ToLower(strings.TrimSpace(t.URL))
			matched := false
			if cleanTaskID != "" && !strings.HasPrefix(cleanTaskID, "offline-") && strings.EqualFold(strings.TrimSpace(t.InfoHash), cleanTaskID) {
				matched = true
			} else if needle == "" || tURL == needle {
				matched = true
			} else if needleHash != "" && (strings.EqualFold(strings.TrimSpace(t.InfoHash), needleHash) || extractMagnetInfoHash(t.URL) == needleHash) {
				matched = true
			}
			if !matched {
				continue
			}
			switch t.Status {
			case 2:
				return subscription.CloudOfflineStatus{State: "completed", Percent: 100, Message: t.Name}, nil
			case -1:
				return subscription.CloudOfflineStatus{State: "failed", Percent: t.Percent, Message: "云端离线失败"}, nil
			default:
				return subscription.CloudOfflineStatus{State: "running", Percent: t.Percent, Message: t.Name}, nil
			}
		}
		if len(tasks) < 20 {
			break
		}
	}
	return subscription.CloudOfflineStatus{State: "pending"}, nil
}

func (b *serverDeliveryBackend) resolveCloudOrganizerTaskForUpload(req subscription.StageUploadRequest) (int, gcfg.OrganizerTask, string) {
	remoteDir := strings.TrimSpace(req.RemoteDir)
	taskIndex := -1
	var task gcfg.OrganizerTask
	if req.DirectUpload && req.DirectTaskIndex >= 0 && req.DirectTaskIndex < len(b.cfg.Organizer.Tasks) {
		taskIndex = req.DirectTaskIndex
		task = b.cfg.Organizer.Tasks[taskIndex]
		if remoteDir == "" {
			remoteDir = strings.TrimSpace(task.SourcePath)
		}
		return taskIndex, task, remoteDir
	}
	if req.PipelineHint.OrganizerTaskIndex != nil && *req.PipelineHint.OrganizerTaskIndex >= 0 && *req.PipelineHint.OrganizerTaskIndex < len(b.cfg.Organizer.Tasks) {
		taskIndex = *req.PipelineHint.OrganizerTaskIndex
		task = b.cfg.Organizer.Tasks[taskIndex]
		if remoteDir == "" {
			remoteDir = strings.TrimSpace(task.SourcePath)
		}
	}
	if remoteDir == "" {
		remoteDir = strings.TrimSpace(b.cfg.Organizer.ShareTransfer.SavePath)
	}
	if taskIndex < 0 && remoteDir != "" {
		_, driverName, _ := b.resolveStorageDriver(req.StorageID)
		if idx, matched, findErr := findOrganizerTaskBySourcePathForDriver(b.cfg, remoteDir, driverName); findErr == nil {
			taskIndex = idx
			task = matched
		}
	}
	return taskIndex, task, remoteDir
}

// PlanStagedRename computes canonical organizer target paths before local PT hardlink staging
// so files can be renamed during hardlinking and uploaded straight to their final cloud folder.
func (b *serverDeliveryBackend) PlanStagedRename(ctx context.Context, req subscription.StageUploadRequest) (*subscription.StageRenamePlan, error) {
	if b.cfg == nil || !b.cfg.Organizer.ShareTransfer.AutoOrganize {
		return &subscription.StageRenamePlan{DirectUpload: false}, nil
	}
	taskIndex, task, _ := b.resolveCloudOrganizerTaskForUpload(req)
	if taskIndex < 0 || !task.Enabled || task.DryRun || strings.EqualFold(strings.TrimSpace(task.TaskType), "local") {
		return &subscription.StageRenamePlan{DirectUpload: false}, nil
	}
	if len(req.Files) == 0 || req.PipelineHint.TMDBID <= 0 || strings.TrimSpace(req.PipelineHint.MediaType) == "" {
		return &subscription.StageRenamePlan{DirectUpload: false}, nil
	}

	plan, err := organizer.PlanDirectTargets(ctx, organizer.DirectTargetInput{
		Task:        task,
		MoviePolicy: b.cfg.Movie,
		TVPolicy:    b.cfg.TV,
		TMDBAPIKey:  b.cfg.Organizer.TMDBAPIKey,
		Language:    b.cfg.Organizer.Language,
		Region:      b.cfg.Organizer.Region,
		MediaType:   req.PipelineHint.MediaType,
		TMDBID:      req.PipelineHint.TMDBID,
		Title:       req.PipelineHint.CanonicalTitle,
		Year:        req.PipelineHint.Year,
		SeasonHint:  req.PipelineHint.SeasonNumber,
		Files:       req.Files,
	})
	if err != nil || plan == nil || len(plan.Files) == 0 {
		if err != nil && store != nil {
			hexlog.New("info", "subscription", "sub.pt_direct_fallback").
				Narrative("PT 硬链直传规划未能命中，已自动回退至云端整理流程（TMDB #%d）", req.PipelineHint.TMDBID).
				Group("媒体", hexlog.Mono("TMDB", fmt.Sprintf("#%d", req.PipelineHint.TMDBID))).
				Error(err).
				Emit(store)
		}
		return &subscription.StageRenamePlan{DirectUpload: false}, err
	}

	out := &subscription.StageRenamePlan{
		DirectUpload: true,
		TaskIndex:    taskIndex,
		RemoteRoot:   plan.RemoteRoot,
		Files:        make([]subscription.StagedFilePlan, 0, len(plan.Files)),
	}
	for _, f := range plan.Files {
		out.Files = append(out.Files, subscription.StagedFilePlan{
			SourcePath:       f.SourcePath,
			StageRelPath:     f.StageRelPath,
			RemoteDir:        f.RemoteDir,
			RemoteFileName:   f.RemoteFileName,
			RemoteTargetPath: f.RemoteTargetPath,
			Skip:             f.Skip,
			SkipReason:       f.SkipReason,
			MediaType:        f.MediaType,
			TMDBID:           f.TMDBID,
			TMDBTitle:        f.TMDBTitle,
			TMDBYear:         f.TMDBYear,
			Season:           f.Season,
			Episode:          f.Episode,
			Quality:          f.Quality,
			Source:           f.Source,
			VideoCodec:       f.VideoCodec,
			Confidence:       f.Confidence,
		})
	}
	return out, nil
}

func uploadLocalFileToCloudDir(ctx context.Context, drv actionStorageDriver, storageID, targetDirRef, localFile, fileName string, fileSize int64) error {
	// Prefer plugin rapid/local upload action when supported (e.g. 115 rapid upload).
	if longExec, ok := drv.(interface {
		ExecuteActionLong(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error)
	}); ok {
		actResp, actErr := longExec.ExecuteActionLong(ctx, "upload_local", map[string]any{
			"dir_id":     targetDirRef,
			"local_path": localFile,
			"file_name":  fileName,
		})
		if actErr == nil {
			if actResp != nil && !actResp.OK {
				return fmt.Errorf("云盘本地上传失败(%s): %s", fileName, firstNonEmpty(strings.TrimSpace(actResp.Message), "云盘返回上传失败"))
			}
			return nil
		}
		var pluginErr *vfsplugin.PluginError
		isUnsupported := errors.As(actErr, &pluginErr) && pluginErr.Code == vfsplugin.ErrCodeUnsupported
		if !isUnsupported {
			errLower := strings.ToLower(actErr.Error())
			isUnsupported = strings.Contains(errLower, "unsupported") ||
				strings.Contains(errLower, "not supported") ||
				strings.Contains(errLower, "unknown action") ||
				strings.Contains(errLower, "not implemented") ||
				strings.Contains(actErr.Error(), "不支持")
		}
		if !isUnsupported {
			return fmt.Errorf("云盘本地上传失败(%s): %w", fileName, actErr)
		}
	}

	// Standard streaming upload via VFS Uploader (OpenList / WebDAV / generic storage plugins).
	uploader, ok := drv.(vfs.Uploader)
	if !ok {
		return fmt.Errorf("目标存储 %s 不支持文件上传", storageID)
	}
	f, openErr := os.Open(localFile)
	if openErr != nil {
		return fmt.Errorf("打开暂存文件失败(%s): %w", localFile, openErr)
	}
	upErr := uploader.UploadReader(ctx, targetDirRef, fileName, fileSize, f)
	_ = f.Close()
	if upErr != nil {
		return fmt.Errorf("上传文件到云盘失败(%s): %w", fileName, upErr)
	}
	return nil
}

// UploadStagedDir uploads hardlinked local PT media files to any configured cloud storage plugin
// (115 rapid/direct upload, OpenList, or WebDAV) and triggers locked-identity Cloud STRM pipeline.
func (b *serverDeliveryBackend) UploadStagedDir(ctx context.Context, req subscription.StageUploadRequest) (*subscription.StageUploadOutcome, error) {
	if b.cfg == nil {
		return nil, fmt.Errorf("配置未加载")
	}
	drv, driverName, err := b.resolveStorageDriver(req.StorageID)
	if err != nil {
		return nil, err
	}

	taskIndex, task, remoteDir := b.resolveCloudOrganizerTaskForUpload(req)

	// Scheme B: files are already hardlink-renamed under their canonical paths — upload
	// directly to each file's final cloud destination folder and skip cloud move/rename.
	if req.DirectUpload && len(req.PlannedFiles) > 0 {
		return b.uploadStagedDirDirectly(ctx, drv, driverName, req, taskIndex, task)
	}

	if remoteDir == "" {
		return nil, fmt.Errorf("未配置暂存上传目标目录（请指定远程目录或配置整理任务/转存默认路径）")
	}

	targetDirRef := remoteDir
	if vfsDrv, ok := drv.(vfs.Driver); ok {
		entry, statErr := ensureRemoteDirPath(ctx, vfsDrv, remoteDir)
		if statErr != nil || entry == nil {
			return nil, fmt.Errorf("创建或定位目标云盘目录 %s 失败: %w", remoteDir, statErr)
		}
		if entry.ID != "" {
			targetDirRef = entry.ID
		} else if entry.Path != "" {
			targetDirRef = entry.Path
		}
	}

	uploaded := 0
	var topLevel []string
	topLevelSeen := make(map[string]bool)
	subDirRefCache := map[string]string{"": targetDirRef}
	stageRoot := filepath.Clean(strings.TrimSpace(req.LocalStageDir))
	vfsDrv, hasVFS := drv.(vfs.Driver)
	for _, localFile := range req.Files {
		info, statErr := os.Stat(localFile)
		if statErr != nil || info.IsDir() {
			continue
		}
		fileName := filepath.Base(localFile)
		destRef := targetDirRef
		topEntry := fileName
		if stageRoot != "" && stageRoot != "." {
			if rel, relErr := filepath.Rel(stageRoot, localFile); relErr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
				relSlash := filepath.ToSlash(rel)
				if slashIdx := strings.IndexByte(relSlash, '/'); slashIdx > 0 {
					topEntry = relSlash[:slashIdx]
					relDir := filepath.ToSlash(filepath.Dir(rel))
					if cachedRef, ok := subDirRefCache[relDir]; ok {
						destRef = cachedRef
					} else if hasVFS {
						subRemote := strings.TrimRight(remoteDir, "/") + "/" + strings.TrimLeft(relDir, "/")
						if subEntry, mkErr := ensureRemoteDirPath(ctx, vfsDrv, subRemote); mkErr == nil && subEntry != nil {
							if subEntry.ID != "" {
								destRef = subEntry.ID
							} else if subEntry.Path != "" {
								destRef = subEntry.Path
							}
							subDirRefCache[relDir] = destRef
						}
					}
				}
			}
		}
		if upErr := uploadLocalFileToCloudDir(ctx, drv, req.StorageID, destRef, localFile, fileName, info.Size()); upErr != nil {
			return nil, upErr
		}
		uploaded++
		if topEntry != "" && !topLevelSeen[topEntry] {
			topLevelSeen[topEntry] = true
			topLevel = append(topLevel, topEntry)
		}
	}
	if uploaded == 0 {
		return nil, fmt.Errorf("未上传任何暂存媒体文件")
	}

	outcome := &subscription.StageUploadOutcome{
		UploadedFiles: uploaded,
		RemotePath:    remoteDir,
	}

	// Chain locked-identity MediaPipelineJob -> Organizer -> Cloud STRM.
	if store != nil && taskIndex >= 0 && task.Enabled {
		strmTasks := req.PipelineHint.StrmTaskIndexes
		if len(strmTasks) == 0 {
			strmTasks = b.resolvePlaybackStrmTasks(task, req.PipelineHint.PlaybackStorageID, driverName)
		}
		autoOrganize := b.cfg.Organizer.ShareTransfer.AutoOrganize
		autoSTRM := (b.cfg.Organizer.ShareTransfer.AutoGenerateStrm || len(strmTasks) > 0) && autoOrganize
		origin := firstNonEmpty(strings.TrimSpace(req.PipelineHint.Origin), "subscription_pt")
		seasonNum := req.PipelineHint.SeasonNumber
		if strings.EqualFold(strings.TrimSpace(req.PipelineHint.MediaType), "movie") {
			seasonNum = nil
		}
		pipeReq := shareTransferRequest{
			SavePath:          remoteDir,
			SubscriptionID:    req.PipelineHint.SubscriptionID,
			TMDBID:            req.PipelineHint.TMDBID,
			MediaType:         req.PipelineHint.MediaType,
			CanonicalTitle:    req.PipelineHint.CanonicalTitle,
			OriginalTitle:     req.PipelineHint.OriginalTitle,
			Year:              req.PipelineHint.Year,
			SeasonNumber:      seasonNum,
			Origin:            origin,
			OverwriteExisting: req.PipelineHint.OverwriteExisting,
		}
		pipeJob, pErr := buildMediaPipelineJob(pipeReq, taskIndex, strmTasks, autoOrganize, autoSTRM)
		if pErr != nil {
			hexlog.New("error", "subscription", "sub.pt_pipeline_build_failed").
				Narrative("PT 暂存上传完成后未能构建整理流水线").
				Group("路径", hexlog.Mono("远程目录", remoteDir)).
				Error(pErr).
				Emit(store)
		} else if cErr := store.CreateMediaPipelineJob(pipeJob); cErr != nil {
			hexlog.New("error", "subscription", "sub.pt_pipeline_save_failed").
				Narrative("PT 暂存上传完成后未能保存整理流水线").
				Group("路径", hexlog.Mono("远程目录", remoteDir)).
				Error(cErr).
				Emit(store)
		} else {
			outcome.PipelineJobID = pipeJob.ID
			var snapID uint
			if autoOrganize {
				snapID = recordPendingShareTransferTopLevel(taskIndex, remoteDir, "pt-upload", "", pipeJob.ID, topLevel)
			}
			if mErr := markMediaPipelineTransferred(pipeJob.ID, snapID, autoOrganize, autoSTRM); mErr != nil {
				hexlog.New("error", "subscription", "sub.pt_pipeline_ready_failed").
					Narrative("PT 暂存上传后更新流水线 #%d 状态失败", pipeJob.ID).
					Group("流水线", hexlog.Mono("流水线 ID", fmt.Sprintf("#%d", pipeJob.ID))).
					Error(mErr).
					Emit(store)
			} else if (autoOrganize && snapID > 0) || autoSTRM {
				enqueuePostShareTransferFlow(postShareTransferJob{
					PipelineJobID:    pipeJob.ID,
					TaskIndex:        taskIndex,
					Task:             task,
					StrmTasks:        strmTasks,
					AutoOrganize:     autoOrganize && snapID > 0,
					AutoGenerateStrm: autoSTRM,
					TMDBID:           req.PipelineHint.TMDBID,
					MediaType:        req.PipelineHint.MediaType,
					SeasonNumber:     seasonNum,
					SnapshotID:       snapID,
				})
			}
		}
	}

	return outcome, nil
}

func (b *serverDeliveryBackend) uploadStagedDirDirectly(
	ctx context.Context,
	drv actionStorageDriver,
	driverName string,
	req subscription.StageUploadRequest,
	taskIndex int,
	task gcfg.OrganizerTask,
) (*subscription.StageUploadOutcome, error) {
	vfsDrv, hasVFS := drv.(vfs.Driver)
	dirRefCache := make(map[string]string)

	type uploadedDirectEntry struct {
		plan     subscription.StagedFilePlan
		fileSize int64
	}
	uploadedEntries := make([]uploadedDirectEntry, 0, len(req.PlannedFiles))
	firstRemoteDir := ""

	for _, pf := range req.PlannedFiles {
		if pf.Skip {
			continue
		}
		localFile := strings.TrimSpace(pf.StagedLocalPath)
		if localFile == "" {
			continue
		}
		info, statErr := os.Stat(localFile)
		if statErr != nil || info.IsDir() {
			continue
		}
		remoteDir := strings.Trim(strings.TrimSpace(pf.RemoteDir), "/")
		if remoteDir == "" {
			return nil, fmt.Errorf("直传目标目录为空(%s)", pf.RemoteFileName)
		}
		targetDirRef, cached := dirRefCache[remoteDir]
		if !cached {
			targetDirRef = remoteDir
			if hasVFS {
				entry, ensureErr := ensureRemoteDirPath(ctx, vfsDrv, remoteDir)
				if ensureErr != nil || entry == nil {
					return nil, fmt.Errorf("创建或定位最终云盘目录 %s 失败: %w", remoteDir, ensureErr)
				}
				if entry.ID != "" {
					targetDirRef = entry.ID
				} else if entry.Path != "" {
					targetDirRef = entry.Path
				}
			}
			dirRefCache[remoteDir] = targetDirRef
		}
		fileName := strings.TrimSpace(pf.RemoteFileName)
		if fileName == "" {
			fileName = filepath.Base(localFile)
		}
		if upErr := uploadLocalFileToCloudDir(ctx, drv, req.StorageID, targetDirRef, localFile, fileName, info.Size()); upErr != nil {
			return nil, upErr
		}
		if firstRemoteDir == "" {
			firstRemoteDir = remoteDir
		}
		uploadedEntries = append(uploadedEntries, uploadedDirectEntry{plan: pf, fileSize: info.Size()})
	}
	if len(uploadedEntries) == 0 {
		return nil, fmt.Errorf("未上传任何暂存媒体文件")
	}

	outcome := &subscription.StageUploadOutcome{
		UploadedFiles: len(uploadedEntries),
		RemotePath:    firstRemoteDir,
	}

	if store != nil && taskIndex >= 0 && task.Enabled {
		strmTasks := req.PipelineHint.StrmTaskIndexes
		if len(strmTasks) == 0 {
			strmTasks = b.resolvePlaybackStrmTasks(task, req.PipelineHint.PlaybackStorageID, driverName)
		}
		autoSTRM := b.cfg.Organizer.ShareTransfer.AutoGenerateStrm || len(strmTasks) > 0
		origin := firstNonEmpty(strings.TrimSpace(req.PipelineHint.Origin), "subscription_pt")
		seasonNum := req.PipelineHint.SeasonNumber
		if strings.EqualFold(strings.TrimSpace(req.PipelineHint.MediaType), "movie") {
			seasonNum = nil
		}
		pipeReq := shareTransferRequest{
			SavePath:          firstRemoteDir,
			SubscriptionID:    req.PipelineHint.SubscriptionID,
			TMDBID:            req.PipelineHint.TMDBID,
			MediaType:         req.PipelineHint.MediaType,
			CanonicalTitle:    req.PipelineHint.CanonicalTitle,
			OriginalTitle:     req.PipelineHint.OriginalTitle,
			Year:              req.PipelineHint.Year,
			SeasonNumber:      seasonNum,
			Origin:            origin,
			OverwriteExisting: req.PipelineHint.OverwriteExisting,
		}
		// Keep AutoOrganize=true on the job metadata so runPostShareTransferFlow loads our
		// pre-recorded OrganizerRecords for incremental STRM generation, while advancing the
		// stage straight to STRM (or completed) so cloud organizer is skipped completely.
		pipeJob, pErr := buildMediaPipelineJob(pipeReq, taskIndex, strmTasks, true, autoSTRM)
		if pErr != nil {
			hexlog.New("warn", "subscription", "sub.pt_direct_pipeline_failed").
				Narrative("PT 硬链直传完成后构建后续流水线失败").
				Group("路径", hexlog.Mono("远程目录", firstRemoteDir)).
				Error(pErr).
				Emit(store)
		} else if cErr := store.CreateMediaPipelineJob(pipeJob); cErr != nil {
			hexlog.New("warn", "subscription", "sub.pt_direct_pipeline_failed").
				Narrative("PT 硬链直传完成后保存后续流水线失败").
				Group("路径", hexlog.Mono("远程目录", firstRemoteDir)).
				Error(cErr).
				Emit(store)
		} else {
			outcome.PipelineJobID = pipeJob.ID
			for _, item := range uploadedEntries {
				pf := item.plan
				targetPath := strings.Trim(strings.TrimSpace(pf.RemoteTargetPath), "/")
				rec := &database.OrganizerRecord{
					TaskIndex:          taskIndex,
					TaskName:           task.Name,
					PipelineJobID:      pipeJob.ID,
					MediaType:          pf.MediaType,
					Status:             "success",
					OriginalName:       filepath.Base(pf.SourcePath),
					OriginalPath:       pf.SourcePath,
					CurrentPath:        targetPath,
					TargetName:         pf.RemoteFileName,
					TargetPath:         targetPath,
					TMDBID:             pf.TMDBID,
					TMDBTitle:          pf.TMDBTitle,
					TMDBYear:           pf.TMDBYear,
					Season:             pf.Season,
					Episode:            pf.Episode,
					Quality:            pf.Quality,
					Source:             pf.Source,
					VideoCodec:         pf.VideoCodec,
					IdentityConfidence: pf.Confidence,
					FileSize:           item.fileSize,
					Message:            "PT 硬链直传已规范命名",
				}
				if rErr := store.CreateOrganizerRecord(rec); rErr != nil {
					hexlog.New("warn", "subscription", "sub.pt_direct_record_failed").
						Narrative("写入 PT 硬链直传整理记录失败：「%s」", pf.RemoteFileName).
						Group("文件", hexlog.Mono("文件名", pf.RemoteFileName)).
						Error(rErr).
						Emit(store)
				}
			}
			if mErr := markMediaPipelineTransferred(pipeJob.ID, 0, false, autoSTRM); mErr != nil {
				hexlog.New("warn", "subscription", "sub.pt_direct_pipeline_failed").
					Narrative("PT 硬链直传后推进流水线 #%d 状态失败", pipeJob.ID).
					Group("流水线", hexlog.Mono("流水线 ID", fmt.Sprintf("#%d", pipeJob.ID))).
					Error(mErr).
					Emit(store)
			} else if autoSTRM {
				enqueuePostShareTransferFlow(postShareTransferJob{
					PipelineJobID:    pipeJob.ID,
					TaskIndex:        taskIndex,
					Task:             task,
					StrmTasks:        strmTasks,
					AutoOrganize:     false,
					AutoGenerateStrm: true,
					TMDBID:           req.PipelineHint.TMDBID,
					MediaType:        req.PipelineHint.MediaType,
					SeasonNumber:     req.PipelineHint.SeasonNumber,
				})
			}
			hexlog.New("info", "subscription", "sub.pt_direct_uploaded").
				Narrative("PT 硬链直传已按规范命名将 %d 个文件直接落库至 %s（免去云端二次整理）", len(uploadedEntries), hexlog.PathLeaf(firstRemoteDir)).
				FlowLabeled("直传目标", "", firstRemoteDir).
				Metric("入库文件", fmt.Sprintf("%d 个", len(uploadedEntries)), "good").
				Group("流水线", hexlog.Mono("流水线 ID", fmt.Sprintf("#%d", pipeJob.ID)), hexlog.Mono("目标目录", firstRemoteDir)).
				Emit(store)
		}
	}

	return outcome, nil
}

// CheckMediaPipelineJob verifies the durable MediaPipelineJob state and collects organized cloud paths.
func (b *serverDeliveryBackend) CheckMediaPipelineJob(_ context.Context, jobID uint) (subscription.PipelineJobState, error) {
	if store == nil {
		return subscription.PipelineJobState{}, fmt.Errorf("数据库未初始化")
	}
	job, err := store.GetMediaPipelineJob(jobID)
	if err != nil {
		return subscription.PipelineJobState{}, err
	}
	st := subscription.PipelineJobState{
		Status:        job.Status,
		Stage:         job.Stage,
		ErrorMessage:  job.ErrorMessage,
		UsedOrganizer: job.AutoOrganize,
	}
	if records, rErr := store.ListSuccessfulOrganizerRecordsByPipeline(jobID); rErr == nil {
		for _, rec := range records {
			p := strings.TrimSpace(rec.CurrentPath)
			if p == "" {
				p = strings.TrimSpace(rec.TargetPath)
			}
			if p != "" {
				st.OrganizedPaths = append(st.OrganizedPaths, p)
			}
		}
	}
	return st, nil
}

// EnqueueUpgradeDeletion safely places a superseded cloud file into Hexgate's PendingDeletion
// delayed recycle bin instead of immediately deleting it from cloud storage.
func (b *serverDeliveryBackend) EnqueueUpgradeDeletion(ctx context.Context, req subscription.UpgradeDeletionRequest) (uint, error) {
	if store == nil {
		return 0, fmt.Errorf("数据库未初始化")
	}
	remotePath := strings.TrimSpace(req.RemotePath)
	if remotePath == "" {
		return 0, fmt.Errorf("旧云端文件路径为空")
	}
	driverName := strings.TrimSpace(req.StorageID)
	var fileID string
	var sizeBytes int64

	drv, resolvedName, err := b.resolveStorageDriver(req.StorageID)
	if err != nil {
		return 0, fmt.Errorf("解析洗版回收存储驱动失败: %w", err)
	}
	if resolvedName != "" {
		driverName = resolvedName
	}
	statter, ok := drv.(interface {
		StatByPath(ctx context.Context, cleanPath string) (*vfs.Entry, error)
	})
	if !ok {
		return 0, fmt.Errorf("存储驱动不支持查询待回收文件信息: %s", remotePath)
	}
	entry, sErr := statter.StatByPath(vfs.WithBackgroundPriority(ctx), remotePath)
	if sErr != nil || entry == nil || strings.TrimSpace(entry.ID) == "" {
		return 0, fmt.Errorf("定位待回收旧云端文件 %s 失败: %w", remotePath, sErr)
	}
	fileID = strings.TrimSpace(entry.ID)
	sizeBytes = entry.Size
	// Guard against recycling the exact same physical file (same FileID) when paths only differ by formatting/alias.
	if newPath := strings.TrimSpace(req.NewRemotePath); newPath != "" {
		if newEntry, nErr := statter.StatByPath(vfs.WithBackgroundPriority(ctx), newPath); nErr == nil && newEntry != nil {
			if strings.TrimSpace(newEntry.ID) != "" && strings.TrimSpace(newEntry.ID) == fileID {
				return 0, fmt.Errorf("新旧文件为同一物理对象(id=%s)，跳过回收以保护唯一正本", fileID)
			}
		}
	}

	localStrmPaths := strings.Join(resolveLocalStrmPathsForRemotePath(b.cfg, driverName, remotePath), "|")
	item, err := enqueuePendingRemoteDeletion(
		ctx,
		b.cfg,
		"subscription_upgrade",
		driverName,
		fileID,
		remotePath,
		localStrmPaths,
		sizeBytes,
		strings.TrimSpace(req.Reason),
	)
	if err != nil {
		return 0, err
	}
	reason := firstNonEmpty(strings.TrimSpace(req.Reason), "画质洗版")
	hexlog.New("info", "subscription", "sub.upgrade_recycled").
		Narrative("已将旧版本文件「%s」移入延迟回收站（原因：%s）", hexlog.PathLeaf(remotePath), reason).
		Group("回收", hexlog.Mono("记录 ID", fmt.Sprintf("#%d", item.ID)), hexlog.Mono("路径", remotePath), hexlog.F("原因", reason)).
		Emit(store)
	return item.ID, nil
}

// CancelSubscriptionInflight cancels active MediaPipelineJobs, releases their snapshots,
// and removes Hexgate-owned in-flight PT downloader tasks when a subscription is deleted.
func (b *serverDeliveryBackend) CancelSubscriptionInflight(ctx context.Context, subscriptionID uint) {
	if store == nil || subscriptionID == 0 {
		return
	}
	if jobs, err := store.ListActiveMediaPipelineJobsBySubscription(subscriptionID); err == nil {
		for _, job := range jobs {
			_ = store.UpdateMediaPipelineJob(job.ID, map[string]any{
				"status":        database.MediaPipelineStatusCancelled,
				"error_code":    "SUBSCRIPTION_DELETED",
				"error_message": "所属订阅已被删除，已取消在途媒体流水线",
			})
			_ = store.FailShareTransferSnapshotsByPipelineJob(job.ID)
		}
	}
	// Also release any active snapshots bound via wanted items whose pipeline job had SubscriptionID=0 (legacy).
	if store.DB != nil {
		var wanted []database.SubscriptionWantedItem
		if err := store.DB.Where("subscription_id = ? AND pipeline_job_id IS NOT NULL AND pipeline_job_id > 0", subscriptionID).Find(&wanted).Error; err == nil {
			for _, w := range wanted {
				if w.PipelineJobID != nil && *w.PipelineJobID > 0 {
					_ = store.UpdateMediaPipelineJob(*w.PipelineJobID, map[string]any{
						"status":        database.MediaPipelineStatusCancelled,
						"error_code":    "SUBSCRIPTION_DELETED",
						"error_message": "所属订阅已被删除，已取消在途媒体流水线",
					})
					_ = store.FailShareTransferSnapshotsByPipelineJob(*w.PipelineJobID)
				}
			}
		}
		var attempts []database.SubscriptionAttempt
		if err := store.DB.Where("subscription_id = ? AND method = ? AND owned_by_hexgate = ? AND info_hash != '' AND status IN ?",
			subscriptionID, "pt_upload", true,
			[]string{database.AttemptStatusSubmitting, database.AttemptStatusActive, database.AttemptStatusTrial, database.AttemptStatusReplacementPending}).
			Find(&attempts).Error; err == nil && len(attempts) > 0 {
			dlBackend := &serverDownloaderCatalog{cfg: b.cfg}
			for _, att := range attempts {
				if strings.TrimSpace(att.DownloaderID) != "" && strings.TrimSpace(att.InfoHash) != "" {
					_, _ = dlBackend.DeleteTasks(ctx, att.DownloaderID, vfsplugin.DownloaderDeleteRequest{
						Hashes:      []string{att.InfoHash},
						DeleteFiles: true,
					})
				}
			}
		}
	}
}

func (b *serverDeliveryBackend) MovieInEmbyLibrary(ctx context.Context, tmdbID int) (bool, error) {
	return movieInEmbyLibrary(ctx, tmdbID)
}

func ensureRemoteDirPath(ctx context.Context, drv vfs.Driver, cleanPath string) (*vfs.Entry, error) {
	cleanPath = "/" + strings.Trim(strings.TrimSpace(cleanPath), "/")
	if entry, err := drv.StatByPath(ctx, cleanPath); err == nil && entry != nil {
		return entry, nil
	}
	parts := strings.Split(strings.Trim(cleanPath, "/"), "/")
	curRef := "/"
	if root, err := drv.StatByPath(ctx, "/"); err == nil && root != nil && root.ID != "" {
		curRef = root.ID
	}
	var last *vfs.Entry
	curPath := ""
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		curPath += "/" + seg
		if existing, err := drv.StatByPath(ctx, curPath); err == nil && existing != nil {
			last = existing
			if existing.ID != "" {
				curRef = existing.ID
			} else {
				curRef = curPath
			}
			continue
		}
		created, err := drv.MakeDir(ctx, curRef, seg)
		if err != nil {
			return nil, err
		}
		last = created
		if created != nil && created.ID != "" {
			curRef = created.ID
		} else {
			curRef = curPath
		}
	}
	return last, nil
}

// ---- Background Subscription Scheduler ----

type subscriptionWorker struct {
	mu      sync.Mutex
	cancel  context.CancelFunc
	stopped chan struct{}
}

var (
	subWorker          *subscriptionWorker
	subscriptionTickMu sync.Mutex
)

func startSubscriptionWorker() {
	if subWorker != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &subscriptionWorker{
		cancel:  cancel,
		stopped: make(chan struct{}),
	}
	subWorker = w
	go w.loop(ctx)
}

func stopSubscriptionWorker() {
	if subWorker == nil {
		return
	}
	subWorker.mu.Lock()
	cancel := subWorker.cancel
	stopped := subWorker.stopped
	subWorker.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if stopped != nil {
		select {
		case <-stopped:
		case <-time.After(3 * time.Second):
		}
	}
	subWorker = nil
}

func (w *subscriptionWorker) loop(ctx context.Context) {
	defer close(w.stopped)
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	var (
		lastFeedPoll    time.Time
		lastShareWatch  time.Time
		lastActiveTick  time.Time
		lastOfflineChk  time.Time
		lastMetaRefresh time.Time
	)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cfg, err := gcfg.Load(configPath)
			if err != nil || store == nil {
				continue
			}
			svc, err := newSubscriptionServiceForRequest()
			if err != nil {
				continue
			}
			// Even when the background subscription scheduler is disabled, still finalize
			// already in-flight organizing pipeline units so they never stay stuck forever.
			if !cfg.Subscription.EffectiveSchedulerEnabled() {
				if subscriptionTickMu.TryLock() {
					func() {
						defer subscriptionTickMu.Unlock()
						_, _ = svc.PollOrganizingWanted(ctx)
					}()
				}
				continue
			}
			now := time.Now()
			feedEvery := time.Duration(cfg.Subscription.EffectiveFeedPollIntervalMinutes()) * time.Minute
			shareEvery := time.Duration(maxInt(cfg.Subscription.ShareWatchIntervalMinutes, 10)) * time.Minute
			searchEvery := time.Duration(maxInt(cfg.Subscription.ActiveSearchIntervalMin, 5)) * time.Minute

			if !subscriptionTickMu.TryLock() {
				continue
			}
			func() {
				defer subscriptionTickMu.Unlock()
				_ = svc.RecoverStuckDeliveries(ctx)
				if now.Sub(lastOfflineChk) >= 2*time.Minute {
					lastOfflineChk = now
					if _, timedOut, _ := svc.PollCloudOfflineAttempts(ctx); timedOut > 0 {
						hexlog.New("error", "subscription", "sub.cloud_offline_failed").
							Narrative("有 %d 个订阅云端离线任务失败或超时，已拉黑并释放工单回退后续通道", timedOut).
							Metric("失败/超时", fmt.Sprintf("%d 项", timedOut), "bad").
							Emit(store)
					}
				}
				if orgRep, oErr := svc.PollOrganizingWanted(ctx); oErr == nil && orgRep != nil {
					if orgRep.Fulfilled > 0 || orgRep.UpgradesRecycled > 0 {
						hexlog.New("success", "subscription", "sub.verify_done").
							Narrative("订阅入库验证完成：新满足 %d 个订阅单元，并将 %d 个洗版旧文件转入延迟回收站", orgRep.Fulfilled, orgRep.UpgradesRecycled).
							Metric("新入库", fmt.Sprintf("%d 单元", orgRep.Fulfilled), "good").
							Metric("洗版回收", fmt.Sprintf("%d 个", orgRep.UpgradesRecycled)).
							Emit(store)
					}
					if orgRep.Reverted > 0 {
						hexlog.New("error", "subscription", "sub.upgrade_reverted").
							Narrative("检测到 %d 个订阅单元整理/洗版失败，已自动回退并无损保留原版本", orgRep.Reverted).
							Metric("回退单元", fmt.Sprintf("%d 个", orgRep.Reverted), "bad").
							Emit(store)
					} else if len(orgRep.Warnings) > 0 {
						hexlog.New("error", "subscription", "sub.verify_warning").
							Narrative("订阅入库/洗版验证出现异常：%s", strings.Join(orgRep.Warnings, "；")).
							Emit(store)
					}
				}
				if ptRep, ptErr := svc.PollPTAttempts(ctx); ptErr == nil && ptRep != nil && (ptRep.StagedUploaded > 0 || ptRep.TrialPromoted > 0 || ptRep.LandingBraked > 0) {
					if ptRep.LandingBraked > 0 {
						hexlog.New("error", "subscription", "sub.pt_landing_brake").
							Narrative("PT 下载落点安全刹车已触发（发现 %d 处异常挂载），已暂停自动换源以保护流量", ptRep.LandingBraked).
							Metric("异常挂载", fmt.Sprintf("%d 处", ptRep.LandingBraked), "bad").
							Emit(store)
					} else {
						hexlog.New("info", "subscription", "sub.pt_poll").
							Narrative("PT 下载队列巡检完成：入云 %d 项、试用晋升 %d 项、保种清理 %d 项", ptRep.StagedUploaded, ptRep.TrialPromoted, ptRep.SeedCleaned).
							Metric("入云", fmt.Sprintf("%d", ptRep.StagedUploaded), "good").
							Metric("晋升", fmt.Sprintf("%d", ptRep.TrialPromoted)).
							Metric("清理", fmt.Sprintf("%d", ptRep.SeedCleaned)).
							Emit(store)
					}
				}
				if subscriptionDue(now, lastMetaRefresh, 1*time.Hour) {
					lastMetaRefresh = now
					_, _ = svc.RefreshDueMetadata(ctx, false)
				}
				if subscriptionDue(now, lastFeedPoll, feedEvery) {
					lastFeedPoll = now
					if sum, fErr := svc.PollAllSourceFeeds(ctx); fErr == nil && sum != nil && sum.Dispatched > 0 {
						hexlog.New("info", "subscription", "sub.feed_hit").
							Narrative("被动订阅源巡检命中：本次拉取 %d 条资源并自动投递 %d 个订阅单元", sum.Upserted, sum.Dispatched).
							Metric("自动投递", fmt.Sprintf("%d 单元", sum.Dispatched), "good").
							Metric("拉取入池", fmt.Sprintf("%d 条", sum.Upserted)).
							Emit(store)
					}
				}
				if subscriptionDue(now, lastShareWatch, shareEvery) {
					lastShareWatch = now
					if rep, sErr := svc.RunPinnedShareWatch(ctx, 0); sErr == nil && rep != nil && rep.TransferredUnits > 0 {
						hexlog.New("info", "subscription", "sub.share_watch").
							Narrative("固定分享增量追更命中：自动转存 %d 个新单元，更换失效链接 %d 条", rep.TransferredUnits, rep.RelinkedShares).
							Metric("自动转存", fmt.Sprintf("%d 单元", rep.TransferredUnits), "good").
							Metric("自动换链", fmt.Sprintf("%d 条", rep.RelinkedShares)).
							Emit(store)
					}
				}
				if subscriptionDue(now, lastActiveTick, searchEvery) {
					lastActiveTick = now
					if reps, aErr := svc.RunActiveSearchTick(ctx); aErr == nil && len(reps) > 0 {
						total := 0
						for _, r := range reps {
							total += r.DispatchedUnits
						}
						if total > 0 {
							hexlog.New("info", "subscription", "sub.backfill_hit").
								Narrative("订阅主动补漏搜索命中：共检索 %d 部作品，成功投递 %d 个缺失单元", len(reps), total).
								Metric("成功投递", fmt.Sprintf("%d 单元", total), "good").
								Metric("检索作品", fmt.Sprintf("%d 部", len(reps))).
								Emit(store)
						}
					}
				}
			}()
		}
	}
}

const subscriptionTickJitter = 2 * time.Second

func subscriptionDue(now, last time.Time, every time.Duration) bool {
	if last.IsZero() {
		return true
	}
	return now.Sub(last)+subscriptionTickJitter >= every
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// SearchHexPool implements subscription.HexPoolDeliveryBackend (private collaborative rapid-transfer index).
func (b *serverDeliveryBackend) SearchHexPool(ctx context.Context, tmdbID int, mediaType, title string) ([]vfsplugin.SourceItem, error) {
	if b.cfg == nil || !b.cfg.HexPool.Enabled || strings.TrimSpace(b.cfg.HexPool.PoolURL) == "" || strings.TrimSpace(b.cfg.HexPool.NodeToken) == "" {
		return nil, nil
	}
	gw := hexpool.NewGatewayClient(b.cfg.HexPool.PoolURL, b.cfg.HexPool.NodeToken, nil)
	return searchHexPoolWithClient(ctx, gw, tmdbID, mediaType, title)
}

func searchHexPoolWithClient(ctx context.Context, gw *hexpool.GatewayClient, tmdbID int, mediaType, title string) ([]vfsplugin.SourceItem, error) {
	if gw == nil {
		return nil, nil
	}
	cleanTitle := strings.TrimSpace(title)
	query := hexpool.BrowseQuery{
		MediaType:  mediaType,
		OnlineOnly: true,
		Page:       1,
		PageSize:   100,
	}
	if tmdbID > 0 {
		// Query by exact TMDB ID without AND-filtering on localized title,
		// so English filenames with matching tmdb_id are not excluded by Chinese titles.
		query.TMDBID = tmdbID
	} else {
		query.Q = cleanTitle
	}
	resp, err := gw.BrowseResources(ctx, query)
	if err != nil {
		return nil, err
	}
	// Fallback to title search when TMDB ID lookup yields no hits (e.g. legacy unscraped pool items).
	if (resp == nil || len(resp.Items) == 0) && tmdbID > 0 && cleanTitle != "" {
		fallbackResp, fbErr := gw.BrowseResources(ctx, hexpool.BrowseQuery{
			Q:          cleanTitle,
			MediaType:  mediaType,
			OnlineOnly: true,
			Page:       1,
			PageSize:   100,
		})
		if fbErr == nil && fallbackResp != nil {
			resp = fallbackResp
		}
	}
	if resp == nil || len(resp.Items) == 0 {
		return nil, nil
	}
	items := make([]vfsplugin.SourceItem, 0, len(resp.Items))
	for _, r := range resp.Items {
		if r.OnlineHoldersCount <= 0 {
			continue
		}
		items = append(items, vfsplugin.SourceItem{
			SourceKind:  "hexpool_rapid",
			Provider:    string(vfsplugin.Kind115),
			ExternalID:  r.SHA1,
			Title:       r.FileName,
			Subtitle:    r.TMDBTitle,
			SHA1:        r.SHA1,
			TMDBID:      r.TMDBID,
			SizeBytes:   r.FileSize,
			PublishedAt: r.UpdatedAt,
		})
	}
	return items, nil
}

// ReceiveHexPool implements subscription.HexPoolDeliveryBackend (collaborative status=7 rapid-transfer).
func (b *serverDeliveryBackend) ReceiveHexPool(ctx context.Context, req subscription.HexPoolRapidRequest) (*subscription.ShareTransferOutcome, error) {
	if b.cfg == nil || !b.cfg.HexPool.Enabled {
		return nil, subscription.ErrDeliveryUnsup
	}
	savePath := strings.TrimSpace(req.SavePath)
	if savePath == "" && req.PipelineHint.OrganizerTaskIndex != nil && *req.PipelineHint.OrganizerTaskIndex >= 0 && *req.PipelineHint.OrganizerTaskIndex < len(b.cfg.Organizer.Tasks) {
		savePath = strings.TrimSpace(b.cfg.Organizer.Tasks[*req.PipelineHint.OrganizerTaskIndex].SourcePath)
	}
	if savePath == "" {
		savePath = b.cfg.HexPool.EffectiveReceiveDir()
	}
	rxReq := hexpool.ReceiveItemRequest{
		SHA1:               req.SHA1,
		FileName:           req.FileName,
		FileSize:           req.FileSize,
		ReceiveDriver:      req.StorageID,
		ReceiveDir:         savePath,
		SubscriptionID:     req.PipelineHint.SubscriptionID,
		MediaType:          req.PipelineHint.MediaType,
		TMDBID:             req.PipelineHint.TMDBID,
		TMDBTitle:          req.PipelineHint.CanonicalTitle,
		OriginalTitle:      req.PipelineHint.OriginalTitle,
		TMDBYear:           req.PipelineHint.Year,
		Origin:             req.PipelineHint.Origin,
		OrganizerTaskIndex: req.PipelineHint.OrganizerTaskIndex,
		StrmTaskIndexes:    req.PipelineHint.StrmTaskIndexes,
		PlaybackStorageID:  req.PipelineHint.PlaybackStorageID,
		OverwriteExisting:  req.PipelineHint.OverwriteExisting,
		SkipAutoPipeline:   true,
	}
	if req.PipelineHint.SeasonNumber != nil && *req.PipelineHint.SeasonNumber > 0 {
		rxReq.Season = *req.PipelineHint.SeasonNumber
	}
	res := getHexPoolManager().ReceiveFile(ctx, rxReq)
	if !res.OK {
		return nil, fmt.Errorf("hexpool receive failed (%s): %s", res.ErrorCode, res.ErrorMessage)
	}
	outcome := &subscription.ShareTransferOutcome{
		SavePath:        res.RemoteDir,
		AlreadyReceived: res.Existed,
		RemotePath:      strings.TrimRight(res.RemoteDir, "/") + "/" + res.FileName,
	}
	if b.cfg.Organizer.ShareTransfer.AutoOrganize || b.cfg.HexPool.AutoPipeline {
		if pipeJobID, ok := enqueueHexPoolPipelineJob(b.cfg, req.StorageID, res.RemoteDir, res.FileName, rxReq); ok && pipeJobID > 0 {
			outcome.PipelineJobID = pipeJobID
		}
	}
	return outcome, nil
}
