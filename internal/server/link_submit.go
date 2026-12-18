package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/subscription"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
	"github.com/gin-gonic/gin"
)

var (
	linkShare115Re     = regexp.MustCompile(`(?i)https?://(?:[\w.-]+\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/[A-Za-z0-9]+[^\s]*`)
	linkReceiveCodeRe  = regexp.MustCompile(`(?i)(?:访问码|提取码|密码|password|code)[：:\s=]+([A-Za-z0-9]{4,8})`)
	linkED2KRe         = regexp.MustCompile(`(?i)^ed2k://\|file\|([^|]+)\|(\d+)\|([0-9a-fA-F]{32})\|`)
	linkTorrentHTTPFn  = fetchLinkTorrentBytes
	linkTMDBDiscoverFn = searchLinkTMDBMatches
)

type linkInspectRequest struct {
	Input       string `json:"input"`
	ReceiveCode string `json:"receive_code,omitempty"`
	StorageID   string `json:"storage_id,omitempty"`
}

type linkInspectFile struct {
	Index    int    `json:"index"`
	FileID   string `json:"file_id,omitempty"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir,omitempty"`
	Selected bool   `json:"selected"`
}

type linkTMDBCandidate struct {
	Kind          string   `json:"kind"`
	TMDBID        int      `json:"tmdb_id"`
	Title         string   `json:"title"`
	OriginalTitle string   `json:"original_title,omitempty"`
	Year          int      `json:"year"`
	ReleaseDate   string   `json:"release_date,omitempty"`
	PosterPath    string   `json:"poster_path,omitempty"`
	VoteAverage   float64  `json:"vote_average,omitempty"`
	Overview      string   `json:"overview,omitempty"`
	OriginCountry []string `json:"origin_countries,omitempty"`
}

type linkInspectTargetOption struct {
	Target      string `json:"target"` // "downloader" | "cloud_offline" | "share_transfer"
	Label       string `json:"label"`
	Available   bool   `json:"available"`
	Recommended bool   `json:"recommended"`
	Reason      string `json:"reason,omitempty"`
}

type linkInspectResponse struct {
	Kind                 string                            `json:"kind"` // "magnet" | "ed2k" | "torrent_url" | "cloud_share"
	NormalizedURL        string                            `json:"normalized_url"`
	ReceiveCode          string                            `json:"receive_code,omitempty"`
	Title                string                            `json:"title"`
	InfoHash             string                            `json:"info_hash,omitempty"`
	TotalSize            int64                             `json:"total_size"`
	TrackerCount         int                               `json:"tracker_count,omitempty"`
	ParsedTitle          string                            `json:"parsed_title,omitempty"`
	ParsedYear           int                               `json:"parsed_year,omitempty"`
	ParsedSeason         int                               `json:"parsed_season,omitempty"`
	ParsedEpisode        int                               `json:"parsed_episode,omitempty"`
	ParsedMediaType      string                            `json:"parsed_media_type"`
	ParsedQuality        string                            `json:"parsed_quality,omitempty"`
	Files                []linkInspectFile                 `json:"files"`
	TMDBCandidates       []linkTMDBCandidate               `json:"tmdb_candidates"`
	EpisodePlan          *organizer.EpisodePlanBuildResult `json:"episode_plan,omitempty"`
	Targets              []linkInspectTargetOption         `json:"targets"`
	RecommendedTarget    string                            `json:"recommended_target"`
	DefaultDownloader    string                            `json:"default_downloader_id,omitempty"`
	DefaultStorageID     string                            `json:"default_storage_id,omitempty"`
	DefaultSavePath      string                            `json:"default_save_path,omitempty"`
	AvailableDownloaders []map[string]string               `json:"available_downloaders"`
	AvailableStorages    []map[string]any                  `json:"available_storages"`
	Warnings             []string                          `json:"warnings,omitempty"`
}

type linkSubmitMediaHint struct {
	TMDBID        int    `json:"tmdb_id"`
	MediaType     string `json:"media_type"`
	Title         string `json:"title"`
	OriginalTitle string `json:"original_title,omitempty"`
	Year          int    `json:"year,omitempty"`
	SeasonNumber  int    `json:"season_number,omitempty"`
}

type linkSubmitRequest struct {
	URL                 string                         `json:"url"`
	ReceiveCode         string                         `json:"receive_code,omitempty"`
	Title               string                         `json:"title,omitempty"`
	Target              string                         `json:"target"` // "downloader" | "cloud_offline" | "share_transfer"
	DownloaderID        string                         `json:"downloader_id,omitempty"`
	StorageID           string                         `json:"storage_id,omitempty"`
	SavePath            string                         `json:"save_path,omitempty"`
	Paused              bool                           `json:"paused,omitempty"`
	SelectedFileIDs     []string                       `json:"selected_file_ids,omitempty"`
	SelectedFileIndices []int                          `json:"selected_file_indices,omitempty"`
	MediaHint           *linkSubmitMediaHint           `json:"media_hint,omitempty"`
	CreateSubscription  bool                           `json:"create_subscription,omitempty"`
	EpisodePlans        []database.DownloadEpisodePlan `json:"episode_plans,omitempty"`
}

func inspectLinkHandler(c *gin.Context) {
	var req linkInspectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
		return
	}
	rawInput := strings.TrimSpace(req.Input)
	if rawInput == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请输入磁力链接、ED2K、种子 URL 或 115 分享链接"})
		return
	}

	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	kind, normURL, extractedCode, err := classifyAndExtractLink(rawInput, strings.TrimSpace(req.ReceiveCode))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	resp := &linkInspectResponse{
		Kind:                 kind,
		NormalizedURL:        normURL,
		ReceiveCode:          extractedCode,
		Files:                []linkInspectFile{},
		TMDBCandidates:       []linkTMDBCandidate{},
		AvailableDownloaders: []map[string]string{},
		AvailableStorages:    []map[string]any{},
	}

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 25*time.Second)
	defer cancel()

	switch kind {
	case "magnet":
		parseMagnetIntoInspect(normURL, resp)
	case "ed2k":
		parseED2KIntoInspect(normURL, resp)
	case "torrent_url":
		rawBytes, fetchErr := linkTorrentHTTPFn(callCtx, normURL)
		if fetchErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "拉取种子文件失败: " + fetchErr.Error()})
			return
		}
		meta, parseErr := vfsplugin.ParseTorrentMeta(rawBytes)
		if parseErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "解析种子元数据失败: " + parseErr.Error()})
			return
		}
		resp.Title = strings.TrimSpace(meta.Name)
		resp.InfoHash = strings.ToLower(strings.TrimSpace(meta.InfoHash))
		resp.TotalSize = meta.TotalSize
		for _, f := range meta.Files {
			resp.Files = append(resp.Files, linkInspectFile{
				Index:    f.Index,
				Path:     f.Path,
				Name:     pathLeaf(f.Path),
				Size:     f.Size,
				Selected: true,
			})
		}
	case "cloud_share":
		storageID := resolveEffective115StorageID(deps, req.StorageID)
		if storageID != "" && deps.delivery != nil {
			entries, shareTitle, listErr := deps.delivery.ListShareFiles(callCtx, storageID, normURL, extractedCode)
			if listErr != nil {
				resp.Warnings = append(resp.Warnings, "在线预览分享文件失败: "+listErr.Error())
			} else {
				resp.Title = strings.TrimSpace(shareTitle)
				for idx, e := range entries {
					if e.IsDir {
						continue
					}
					p := strings.TrimSpace(e.Path)
					if p == "" {
						p = strings.TrimSpace(e.Name)
					}
					resp.Files = append(resp.Files, linkInspectFile{
						Index:    idx,
						FileID:   strings.TrimSpace(e.ID),
						Path:     p,
						Name:     strings.TrimSpace(e.Name),
						Size:     e.Size,
						Selected: true,
					})
					resp.TotalSize += e.Size
				}
			}
		} else {
			resp.Warnings = append(resp.Warnings, "尚未配置支持分享转存的 115 存储，暂无法在线预览文件列表")
		}
	}

	// Derive parsed title/season/episode/quality from title or first video file.
	sampleName := strings.TrimSpace(resp.Title)
	if sampleName == "" && len(resp.Files) > 0 {
		sampleName = resp.Files[0].Name
	}
	parsedOrg := organizer.ParseMediaName(sampleName)
	parsedCand := matcher.ParseCandidate(matcher.CandidateInput{Title: sampleName})
	resp.ParsedTitle = firstNonEmpty(parsedOrg.Title, resp.Title)
	resp.ParsedYear = parsedOrg.Year
	resp.ParsedSeason = parsedOrg.Season
	if resp.ParsedSeason == 0 {
		resp.ParsedSeason = parsedCand.Season
	}
	resp.ParsedEpisode = parsedOrg.Episode
	resp.ParsedQuality = firstNonEmpty(parsedOrg.Quality, parsedCand.Resolution)
	hasEpisodeFiles := false
	for _, f := range resp.Files {
		fp := organizer.ParseMediaName(f.Name)
		if fp.Season > 0 || fp.Episode > 0 {
			hasEpisodeFiles = true
			if resp.ParsedSeason == 0 && fp.Season > 0 {
				resp.ParsedSeason = fp.Season
			}
			if resp.ParsedQuality == "" && fp.Quality != "" {
				resp.ParsedQuality = fp.Quality
			}
			break
		}
	}
	if resp.ParsedSeason > 0 || resp.ParsedEpisode > 0 || hasEpisodeFiles || parsedCand.IsSeasonPack || len(resp.Files) > 2 {
		resp.ParsedMediaType = "tv"
	} else {
		resp.ParsedMediaType = "movie"
	}

	// Best-effort TMDB recognition preview
	if resp.ParsedTitle != "" {
		cands, tmdbErr := linkTMDBDiscoverFn(callCtx, deps, resp.ParsedMediaType, resp.ParsedTitle, resp.ParsedYear)
		if tmdbErr != nil {
			resp.Warnings = append(resp.Warnings, "TMDB 识别预览暂不可用: "+tmdbErr.Error())
		} else {
			resp.TMDBCandidates = cands
			if len(cands) > 0 && cands[0].Kind != "" {
				resp.ParsedMediaType = cands[0].Kind
			}
		}
	}

	// Build 3-coordinate episode plan preview when files are available
	if len(resp.Files) > 0 {
		planFiles := make([]organizer.EpisodePlanFileInput, 0, len(resp.Files))
		for _, f := range resp.Files {
			planFiles = append(planFiles, organizer.EpisodePlanFileInput{
				Index: f.Index,
				Path:  firstNonEmpty(f.Path, f.Name),
				Size:  f.Size,
			})
		}
		var topTMDB int
		var topTitle string
		if len(resp.TMDBCandidates) > 0 {
			topTMDB = resp.TMDBCandidates[0].TMDBID
			topTitle = resp.TMDBCandidates[0].Title
		}
		if plan, pErr := organizer.BuildDownloadEpisodePlan(organizer.EpisodePlanBuildInput{
			PlanKey:    "link-preview:" + firstNonEmpty(resp.InfoHash, strconv.FormatInt(time.Now().UnixMilli(), 10)),
			TMDBID:     topTMDB,
			MediaType:  resp.ParsedMediaType,
			MediaTitle: firstNonEmpty(topTitle, resp.ParsedTitle),
			SeasonHint: resp.ParsedSeason,
			Files:      planFiles,
		}); pErr == nil {
			resp.EpisodePlan = plan
			for i := range resp.Files {
				if i < len(plan.Items) {
					resp.Files[i].Selected = plan.Items[i].Selected
				}
			}
		}
	}

	populateInspectTargets(deps, resp)
	c.JSON(http.StatusOK, resp)
}

func submitLinkHandler(c *gin.Context) {
	var req linkSubmitRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效: " + err.Error()})
		return
	}
	rawURL := strings.TrimSpace(req.URL)
	if rawURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "链接不能为空"})
		return
	}
	deps, err := sourceSearchDepsFactory()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	kind, normURL, extractedCode, err := classifyAndExtractLink(rawURL, strings.TrimSpace(req.ReceiveCode))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	target := strings.ToLower(strings.TrimSpace(req.Target))
	if target == "" {
		switch kind {
		case "cloud_share":
			target = "share_transfer"
		case "ed2k":
			target = "cloud_offline"
		default:
			if deps.downloaders != nil && len(deps.downloaders.ListActiveDownloaders()) > 0 {
				target = "downloader"
			} else {
				target = "cloud_offline"
			}
		}
	}

	var hint *sourceDispatchMediaHint
	if req.MediaHint != nil {
		var seasonPtr *int
		if req.MediaHint.SeasonNumber > 0 {
			sn := req.MediaHint.SeasonNumber
			seasonPtr = &sn
		}
		hint = &sourceDispatchMediaHint{
			TMDBID:         req.MediaHint.TMDBID,
			MediaType:      req.MediaHint.MediaType,
			CanonicalTitle: req.MediaHint.Title,
			OriginalTitle:  req.MediaHint.OriginalTitle,
			Year:           req.MediaHint.Year,
			SeasonNumber:   seasonPtr,
		}
	}

	callCtx, cancel := context.WithTimeout(c.Request.Context(), 45*time.Second)
	defer cancel()

	var (
		dispatchMsg   string
		taskRef       string
		pipelineJobID uint
		infoHash      string
		savePath      = strings.TrimSpace(req.SavePath)
	)

	switch target {
	case "share_transfer":
		if kind != "cloud_share" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "仅 115 分享链接支持分享转存通道"})
			return
		}
		storageID := resolveEffective115StorageID(deps, req.StorageID)
		if storageID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "未找到支持分享转存的 115 存储账号"})
			return
		}
		if savePath == "" && deps.cfg != nil {
			savePath = strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath)
		}
		if savePath == "" {
			savePath = activeSearchDefaultSavePath
		}
		outcome, tErr := deps.delivery.TransferShare(callCtx, subscription.ShareTransferRequest{
			StorageID:    storageID,
			ShareURL:     normURL,
			ReceiveCode:  extractedCode,
			Provider:     string(vfsplugin.Kind115),
			SavePath:     savePath,
			FileIDs:      req.SelectedFileIDs,
			PipelineHint: buildPipelineHintFromDispatch(hint),
		})
		if tErr != nil {
			status := http.StatusBadGateway
			if errors.Is(tErr, subscription.ErrShareExpired) || errors.Is(tErr, subscription.ErrShareBanned) || errors.Is(tErr, subscription.ErrQuotaExceeded) {
				status = http.StatusBadRequest
			}
			c.JSON(status, gin.H{"error": tErr.Error()})
			return
		}
		savePath = outcome.SavePath
		pipelineJobID = outcome.PipelineJobID
		taskRef = fmt.Sprintf("share:%d", outcome.PipelineJobID)
		dispatchMsg = fmt.Sprintf("已转存 115 分享至 %s", outcome.SavePath)

	case "cloud_offline":
		if kind != "magnet" && kind != "ed2k" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "云端离线仅支持磁力链与 ED2K 链接"})
			return
		}
		storageID := resolveEffectiveOfflineStorageID(deps, req.StorageID)
		if storageID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "未找到支持云端离线的 115 存储账号"})
			return
		}
		if savePath == "" && deps.cfg != nil {
			savePath = strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath)
		}
		pipeHint := buildPipelineHintFromDispatch(hint)
		taskID, oErr := deps.delivery.SubmitCloudOffline(callCtx, subscription.CloudOfflineRequest{
			StorageID:    storageID,
			URL:          normURL,
			SavePath:     savePath,
			PipelineHint: pipeHint,
		})
		if oErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": oErr.Error()})
			return
		}
		manualOfflineTracker.Track(manualCloudOfflineEntry{
			StorageID:    storageID,
			TaskID:       taskID,
			RawURL:       normURL,
			SavePath:     savePath,
			PipelineHint: pipeHint,
		})
		taskRef = "offline:" + taskID
		dispatchMsg = fmt.Sprintf("已提交至 %s 云端离线下载", storageID)

	case "downloader":
		if kind != "magnet" && kind != "torrent_url" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "BT 下载器仅支持磁力链与 .torrent 种子链接"})
			return
		}
		if deps.downloaders == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "下载器服务未初始化"})
			return
		}
		dlID := strings.TrimSpace(req.DownloaderID)
		if dlID == "" && deps.cfg != nil {
			dlID = strings.TrimSpace(deps.cfg.Subscription.DefaultDownloaderID)
		}
		if dlID == "" {
			if active := deps.downloaders.ListActiveDownloaders(); len(active) > 0 {
				dlID = active[0].ID
			}
		}
		if dlID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "尚未配置并启用任何下载器插件"})
			return
		}
		submitReq := vfsplugin.DownloaderSubmitRequest{
			SavePath: savePath,
			Tags:     []string{activeSearchDefaultDispatchTag, "link-submit"},
			Paused:   req.Paused || len(req.SelectedFileIndices) > 0,
		}
		if kind == "magnet" {
			submitReq.Kind = "magnet"
			submitReq.Magnet = normURL
			submitReq.InfoHash = vfsplugin.ExtractMagnetInfoHash(normURL)
		} else {
			rawBytes, fetchErr := linkTorrentHTTPFn(callCtx, normURL)
			if fetchErr != nil {
				c.JSON(http.StatusBadGateway, gin.H{"error": "下载种子文件失败: " + fetchErr.Error()})
				return
			}
			meta, parseErr := vfsplugin.ParseTorrentMeta(rawBytes)
			if parseErr != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "种子文件校验失败: " + parseErr.Error()})
				return
			}
			submitReq.Kind = "torrent"
			submitReq.PayloadB64 = base64.StdEncoding.EncodeToString(rawBytes)
			submitReq.InfoHash = strings.ToLower(strings.TrimSpace(meta.InfoHash))
		}
		resp, dErr := deps.downloaders.Submit(callCtx, dlID, submitReq)
		if dErr != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "推送下载器失败: " + dErr.Error()})
			return
		}
		infoHash = strings.ToLower(strings.TrimSpace(firstNonEmpty(resp.InfoHash, submitReq.InfoHash)))
		if hint != nil && infoHash != "" {
			downloadCompleteOrganizer.RegisterHint(dlID, infoHash, buildPipelineHintFromDispatch(hint))
		}
		if len(req.SelectedFileIndices) > 0 && infoHash != "" {
			_, _ = deps.downloaders.SetFileSelection(callCtx, dlID, vfsplugin.DownloaderSelectFilesRequest{
				InfoHash:        infoHash,
				SelectedIndices: req.SelectedFileIndices,
			})
			if !req.Paused {
				_ = deps.downloaders.Resume(callCtx, dlID, infoHash)
			}
		}
		taskRef = "dl:" + firstNonEmpty(infoHash, dlID)
		dispatchMsg = fmt.Sprintf("已推送至下载器 %s", dlID)

	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "不支持的投递目标: " + req.Target})
		return
	}

	// Optional: create/reuse subscription if requested
	var subscriptionID uint
	var subWarning string
	if req.CreateSubscription && req.MediaHint != nil && req.MediaHint.TMDBID > 0 {
		if svc, sErr := newSubscriptionServiceForRequest(); sErr == nil {
			var seasons []int
			if req.MediaHint.SeasonNumber > 0 {
				seasons = []int{req.MediaHint.SeasonNumber}
			}
			detail, _, cErr := svc.CreateSubscription(callCtx, subscription.CreateSubscriptionRequest{
				Kind:            firstNonEmpty(strings.ToLower(req.MediaHint.MediaType), "tv"),
				TMDBID:          req.MediaHint.TMDBID,
				Seasons:         seasons,
				TargetStorageID: strings.TrimSpace(req.StorageID),
				DownloaderID:    strings.TrimSpace(req.DownloaderID),
				Origin:          "link_submit",
			})
			if cErr != nil {
				subWarning = "自动创建订阅失败: " + cErr.Error()
			} else if detail != nil {
				subscriptionID = detail.ID
			}
		}
	}

	// Optional: persist 3-coordinate episode plan
	var planKey string
	if len(req.EpisodePlans) > 0 && store != nil && store.DB != nil && store.EpisodePlans != nil {
		planKey = firstNonEmpty(taskRef, fmt.Sprintf("link:%d", time.Now().UnixMilli()))
		for i := range req.EpisodePlans {
			req.EpisodePlans[i].PlanKey = planKey
			if subscriptionID > 0 {
				sid := subscriptionID
				req.EpisodePlans[i].SubscriptionID = &sid
			}
			if pipelineJobID > 0 {
				pid := pipelineJobID
				req.EpisodePlans[i].PipelineJobID = &pid
			}
			if req.MediaHint != nil && req.EpisodePlans[i].TMDBID == 0 {
				req.EpisodePlans[i].TMDBID = req.MediaHint.TMDBID
				req.EpisodePlans[i].MediaType = firstNonEmpty(req.MediaHint.MediaType, req.EpisodePlans[i].MediaType)
				req.EpisodePlans[i].MediaTitle = firstNonEmpty(req.MediaHint.Title, req.EpisodePlans[i].MediaTitle)
			}
		}
		_ = store.EpisodePlans.ReplaceForPlanKey(store.DB, planKey, req.EpisodePlans)
	}

	if store != nil {
		hexlog.New("info", "subscription", "link_submit.dispatched").
			Narrative("智能链接一键提交完成（%s）：%s", target, firstNonEmpty(req.Title, normURL)).
			Group("投递",
				hexlog.F("链接类型", kind),
				hexlog.F("目标通道", target),
				hexlog.Mono("任务标识", firstNonEmpty(taskRef, "-")),
			).
			Emit(store)
	}
	PublishServerEvent("downloads", map[string]any{"action": "link_submitted", "target": target, "plan_key": planKey})
	if subscriptionID > 0 {
		PublishServerEvent("subscriptions", map[string]any{"action": "created", "subscription_id": subscriptionID})
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"kind":            kind,
		"target":          target,
		"message":         dispatchMsg,
		"task_ref":        taskRef,
		"info_hash":       infoHash,
		"save_path":       savePath,
		"pipeline_job_id": pipelineJobID,
		"subscription_id": subscriptionID,
		"plan_key":        planKey,
		"warning":         subWarning,
	})
}

func classifyAndExtractLink(rawInput, explicitCode string) (kind, normalizedURL, receiveCode string, err error) {
	receiveCode = strings.TrimSpace(explicitCode)
	trimmed := strings.TrimSpace(rawInput)
	lower := strings.ToLower(trimmed)

	// 1. Magnet URI (may be pasted inside surrounding text)
	if idx := strings.Index(lower, "magnet:?"); idx >= 0 {
		frag := trimmed[idx:]
		if sp := strings.IndexAny(frag, " \r\n\t"); sp > 0 {
			frag = frag[:sp]
		}
		return "magnet", frag, receiveCode, nil
	}

	// 2. ED2K URI
	if idx := strings.Index(lower, "ed2k://"); idx >= 0 {
		frag := trimmed[idx:]
		if sp := strings.IndexAny(frag, " \r\n\t"); sp > 0 {
			frag = frag[:sp]
		}
		return "ed2k", frag, receiveCode, nil
	}

	// 3. 115 Share link (supports pasted share text containing access code)
	if m := linkShare115Re.FindString(trimmed); m != "" {
		if receiveCode == "" {
			if cm := linkReceiveCodeRe.FindStringSubmatch(trimmed); len(cm) == 2 {
				receiveCode = cm[1]
			} else if parsed, pErr := url.Parse(m); pErr == nil {
				if p := strings.TrimSpace(parsed.Query().Get("password")); p != "" {
					receiveCode = p
				}
			}
		}
		return "cloud_share", m, receiveCode, nil
	}

	// 4. Direct HTTP(S) torrent URL
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		frag := trimmed
		if sp := strings.IndexAny(frag, " \r\n\t"); sp > 0 {
			frag = frag[:sp]
		}
		if _, pErr := url.ParseRequestURI(frag); pErr != nil {
			return "", "", "", fmt.Errorf("链接 URL 格式无效")
		}
		return "torrent_url", frag, receiveCode, nil
	}

	return "", "", "", errors.New("无法识别的链接格式，目前支持 magnet、ed2k、.torrent HTTP 链接与 115 分享链接")
}

func parseMagnetIntoInspect(magnetURL string, resp *linkInspectResponse) {
	resp.InfoHash = strings.ToLower(strings.TrimSpace(vfsplugin.ExtractMagnetInfoHash(magnetURL)))
	u, err := url.Parse(magnetURL)
	if err != nil {
		return
	}
	q := u.Query()
	resp.Title = strings.TrimSpace(q.Get("dn"))
	if xl := strings.TrimSpace(q.Get("xl")); xl != "" {
		if sz, pErr := strconv.ParseInt(xl, 10, 64); pErr == nil && sz > 0 {
			resp.TotalSize = sz
		}
	}
	resp.TrackerCount = len(q["tr"])
}

func parseED2KIntoInspect(ed2kURL string, resp *linkInspectResponse) {
	m := linkED2KRe.FindStringSubmatch(ed2kURL)
	if len(m) != 4 {
		return
	}
	name, err := url.QueryUnescape(m[1])
	if err != nil || strings.TrimSpace(name) == "" {
		name = m[1]
	}
	size, _ := strconv.ParseInt(m[2], 10, 64)
	resp.Title = strings.TrimSpace(name)
	resp.InfoHash = strings.ToLower(strings.TrimSpace(m[3]))
	resp.TotalSize = size
	resp.Files = append(resp.Files, linkInspectFile{
		Index:    0,
		Path:     resp.Title,
		Name:     resp.Title,
		Size:     size,
		Selected: true,
	})
}

func fetchLinkTorrentBytes(ctx context.Context, targetURL string) ([]byte, error) {
	u, err := url.Parse(targetURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("仅支持 http/https 协议的种子链接")
	}
	if err := validatePublicLinkHost(u.Hostname()); err != nil {
		return nil, err
	}

	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			return validatePublicLinkHost(req.URL.Hostname())
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Hexgate/1.0")
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	limited := io.LimitReader(res.Body, vfsplugin.MaxTorrentBytes+1)
	raw, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if len(raw) > vfsplugin.MaxTorrentBytes {
		return nil, fmt.Errorf("种子文件超过 %d MiB 上限", vfsplugin.MaxTorrentBytes/(1024*1024))
	}
	return raw, nil
}

func validatePublicLinkHost(host string) error {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return errors.New("目标主机名为空")
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return errors.New("禁止访问本机或内网保留域名")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return errors.New("禁止访问私网或回环 IP 地址")
		}
	}
	return nil
}

func searchLinkTMDBMatches(ctx context.Context, deps *sourceSearchDeps, mediaType, query string, year int) ([]linkTMDBCandidate, error) {
	if deps == nil || deps.cfg == nil || strings.TrimSpace(deps.cfg.Organizer.TMDBAPIKey) == "" {
		return []linkTMDBCandidate{}, nil
	}
	tmdb := organizer.NewTMDBClient(deps.cfg.Organizer.TMDBAPIKey, deps.cfg.Organizer.Language, deps.cfg.Organizer.Region)
	_ = tmdb.SetProxy(deps.cfg.System.Proxy)
	items, err := tmdb.DiscoverSearch(ctx, "", query, year)
	if err != nil && year > 0 {
		items, err = tmdb.DiscoverSearch(ctx, "", query, 0)
	}
	if err != nil {
		return nil, err
	}
	out := make([]linkTMDBCandidate, 0, 5)
	for _, it := range items {
		if len(out) >= 5 {
			break
		}
		out = append(out, linkTMDBCandidate{
			Kind:          it.Kind,
			TMDBID:        it.TMDBID,
			Title:         it.Title,
			OriginalTitle: it.OriginalTitle,
			Year:          it.Year,
			ReleaseDate:   it.ReleaseDate,
			PosterPath:    it.PosterPath,
			VoteAverage:   it.VoteAverage,
			Overview:      it.Overview,
			OriginCountry: it.OriginCountries,
		})
	}
	_ = mediaType
	return out, nil
}

func populateInspectTargets(deps *sourceSearchDeps, resp *linkInspectResponse) {
	hasDownloader := false
	if deps != nil && deps.downloaders != nil {
		dls := deps.downloaders.ListActiveDownloaders()
		for _, dl := range dls {
			resp.AvailableDownloaders = append(resp.AvailableDownloaders, map[string]string{
				"id":   dl.ID,
				"name": firstNonEmpty(dl.Name, dl.ID),
			})
		}
		if len(dls) > 0 {
			hasDownloader = true
			resp.DefaultDownloader = dls[0].ID
			if deps.cfg != nil && strings.TrimSpace(deps.cfg.Subscription.DefaultDownloaderID) != "" {
				resp.DefaultDownloader = strings.TrimSpace(deps.cfg.Subscription.DefaultDownloaderID)
			}
		}
	}

	shareStorageID := resolveEffective115StorageID(deps, "")
	offlineStorageID := resolveEffectiveOfflineStorageID(deps, "")
	allStorages := collectSearchMetaStorages(deps.cfg, deps.delivery)
	addedStorage := make(map[string]struct{}, len(allStorages))
	for _, st := range allStorages {
		if !st.SupportsShareTransfer && !st.SupportsOfflineDownload {
			continue
		}
		addedStorage[st.ID] = struct{}{}
		resp.AvailableStorages = append(resp.AvailableStorages, map[string]any{
			"id":               st.ID,
			"name":             st.Name,
			"supports_share":   st.SupportsShareTransfer,
			"supports_offline": st.SupportsOfflineDownload,
		})
	}
	if shareStorageID != "" {
		if _, ok := addedStorage[shareStorageID]; !ok {
			addedStorage[shareStorageID] = struct{}{}
			resp.AvailableStorages = append(resp.AvailableStorages, map[string]any{
				"id":               shareStorageID,
				"name":             shareStorageID,
				"supports_share":   true,
				"supports_offline": offlineStorageID == shareStorageID,
			})
		}
	}
	if offlineStorageID != "" {
		if _, ok := addedStorage[offlineStorageID]; !ok {
			addedStorage[offlineStorageID] = struct{}{}
			resp.AvailableStorages = append(resp.AvailableStorages, map[string]any{
				"id":               offlineStorageID,
				"name":             offlineStorageID,
				"supports_share":   false,
				"supports_offline": true,
			})
		}
	}
	resp.DefaultStorageID = firstNonEmpty(shareStorageID, offlineStorageID)
	if deps != nil && deps.cfg != nil {
		resp.DefaultSavePath = firstNonEmpty(strings.TrimSpace(deps.cfg.Organizer.ShareTransfer.SavePath), activeSearchDefaultSavePath)
	} else {
		resp.DefaultSavePath = activeSearchDefaultSavePath
	}

	switch resp.Kind {
	case "cloud_share":
		resp.RecommendedTarget = "share_transfer"
		resp.Targets = []linkInspectTargetOption{
			{
				Target:      "share_transfer",
				Label:       "115 分享秒转并整理",
				Available:   shareStorageID != "",
				Recommended: true,
				Reason:      "支持挑集转存并自动触发云整理与 STRM",
			},
		}
	case "ed2k":
		resp.RecommendedTarget = "cloud_offline"
		resp.Targets = []linkInspectTargetOption{
			{
				Target:      "cloud_offline",
				Label:       "115 云端离线",
				Available:   offlineStorageID != "",
				Recommended: true,
				Reason:      "ED2K 秒离线直达网盘",
			},
		}
	case "magnet":
		rec := "cloud_offline"
		if offlineStorageID == "" && hasDownloader {
			rec = "downloader"
		}
		resp.RecommendedTarget = rec
		resp.Targets = []linkInspectTargetOption{
			{
				Target:      "cloud_offline",
				Label:       "115 云端离线",
				Available:   offlineStorageID != "",
				Recommended: rec == "cloud_offline",
				Reason:      "免本地带宽直接入云",
			},
			{
				Target:      "downloader",
				Label:       "推送 BT 下载器",
				Available:   hasDownloader,
				Recommended: rec == "downloader",
				Reason:      "交由 qBittorrent / Transmission 下载保种",
			},
		}
	case "torrent_url":
		resp.RecommendedTarget = "downloader"
		resp.Targets = []linkInspectTargetOption{
			{
				Target:      "downloader",
				Label:       "推送 BT 下载器",
				Available:   hasDownloader,
				Recommended: true,
				Reason:      "支持按三坐标计划勾选文件后再开下",
			},
		}
	}
}

func pathLeaf(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if idx := strings.LastIndex(p, "/"); idx >= 0 && idx+1 < len(p) {
		return p[idx+1:]
	}
	return p
}
