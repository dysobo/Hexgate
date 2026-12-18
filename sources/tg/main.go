package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"net/http"
	neturl "net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	pluginID            = "tg"
	defaultConcurrency  = 4
	maxConcurrency      = 10
	maxDiagnoseChannels = 8
	defaultSearchPages  = 2
	maxSearchPages      = 5
)

var presetChannelGroups = map[string]string{
	"115_focus":       "Lsp115,guaguale115,vip115hot,Channel_Shares_115,tgsearchers7",
	"multi_4k":        "Lsp115,vip115hot,Quark_Movies,Aliyun_4K_Movies,alyp_4K_Movies,PanjClub,tgsearchers7",
	"all_recommended": "Lsp115,guaguale115,vip115hot,Channel_Shares_115,Quark_Movies,Aliyun_4K_Movies,alyp_4K_Movies,Q66Share,tgsearchers7,PanjClub,yunpanpan,tianyirigeng",
}

var (
	msgWrapSplitRE = regexp.MustCompile(`<div class="tgme_widget_message_wrap[^"]*"`)
	dataPostRE     = regexp.MustCompile(`data-post="([^"]+)"`)
	msgTextRE      = regexp.MustCompile(`(?s)<div class="tgme_widget_message_text[^"]*"[^>]*>(.*?)</div>`)
	timeAttrRE     = regexp.MustCompile(`<time[^>]*datetime="([^"]+)"`)
	hrefRE         = regexp.MustCompile(`href="([^"]+)"`)
	htmlTagRE      = regexp.MustCompile(`<[^>]+>`)
	brTagRE        = regexp.MustCompile(`(?i)<br\s*/?>`)
	plainURLRE     = regexp.MustCompile(`(?i)(?:https?://[^\s"'<>]+|magnet:\?xt=urn:btih:[a-z0-9]+[^\s"'<>]*|ed2k://\|file\|[^\s"'<>]+)`)
	pwdParamRE     = regexp.MustCompile(`(?i)(?:password|pwd|code|receive_code)=([a-z0-9]{4,8})`)
	pwdFragmentRE  = regexp.MustCompile(`(?i)#([a-z0-9]{4,8})(?:\s|$)`)
	pwdLabelRE     = regexp.MustCompile(`(?i)(?:提取码|密码|访问码|pwd)\s*[:：]?\s*([a-z0-9]{4,8})`)
	imdbRE         = regexp.MustCompile(`(?i)\b(tt\d{7,9})\b`)
	tmdbRE         = regexp.MustCompile(`(?i)(?:tmdb(?:\s*id)?\s*[:：#]?\s*|themoviedb\.org/(?:movie|tv)/)(\d{2,9})`)
	doubanRE       = regexp.MustCompile(`(?i)(?:(?:douban|豆瓣)(?:\s*id)?\s*[:：#]?\s*|movie\.douban\.com/subject/)(\d{5,10})`)
	archivePwdRE   = regexp.MustCompile(`(?i)(?:解压密码|解压码|压缩密码|unzip\s*(?:pwd|pass|password)?)\s*[:：]?\s*[a-z0-9]{4,8}`)
	dataBeforeRE   = regexp.MustCompile(`data-before="(\d+)"`)
	beforeParamRE  = regexp.MustCompile(`[?&]before=(\d+)`)
)

type TGSourcePlugin struct {
	authMu       sync.Mutex
	authSessions map[string]*qrAuthSession

	stateMu      sync.Mutex
	stateDir     string
	historyStore *historyIndexStore
}

func (p *TGSourcePlugin) SetStateDir(dir string) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	clean := strings.TrimSpace(dir)
	if clean == p.stateDir {
		return
	}
	if p.historyStore != nil {
		_ = p.historyStore.Close()
		p.historyStore = nil
	}
	p.stateDir = clean
}

func (p *TGSourcePlugin) getHistoryStore() (*historyIndexStore, error) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	if p.historyStore != nil {
		return p.historyStore, nil
	}
	if p.stateDir == "" {
		return nil, nil
	}
	st, err := openHistoryIndex(p.stateDir)
	if err != nil {
		return nil, err
	}
	p.historyStore = st
	return st, nil
}

func (p *TGSourcePlugin) Manifest() vfsplugin.Manifest {
	return vfsplugin.Manifest{
		ID:          pluginID,
		Category:    vfsplugin.CategorySource,
		DisplayName: "Telegram 频道网盘源（公开 + 登录态 + 实时/历史索引）",
		Version:     "0.5.0",
		APIVersion:  vfsplugin.APIVersion,
		Capabilities: []vfsplugin.Capability{
			vfsplugin.CapSourceSearch,
			vfsplugin.CapSourceFeed,
			vfsplugin.CapSourceDiagnose,
			vfsplugin.CapSourceCloudShare,
		},
		DefaultPolicy: &vfsplugin.HostPolicyDefaults{
			APIQPS:         0.5,
			MinIntervalSec: 2.0,
			JitterRatio:    0.25,
			MaxConcurrent:  2,
		},
		AuthFlows: []vfsplugin.AuthFlowSpec{
			{
				ID:    "qr_login",
				Title: "Telegram 扫码登录（私密/需登录频道）",
				Kind:  "qrcode",
			},
		},
		Actions: []vfsplugin.ActionSpec{
			{
				ID:          "list_channels",
				Title:       "读取已加入频道",
				Description: "使用当前 Telegram 登录会话拉取账号已加入的公开/私密频道与群组",
			},
			{
				ID:          "history_status",
				Title:       "查看历史索引状态",
				Description: "查看本地 SQLite 历史索引库条目统计、各频道回溯游标与实时回溯进度",
			},
			{
				ID:          "start_backfill",
				Title:       "回溯历史消息建库",
				Description: "后台限速翻页抓取所配频道的历史消息，建立本地历史资源索引库（支持断点续抓）",
			},
			{
				ID:          "stop_backfill",
				Title:       "停止历史回溯",
				Description: "取消正在运行中的频道历史回溯任务",
			},
			{
				ID:          "clear_history",
				Title:       "清空本地历史索引",
				Description: "清空本地历史索引记录与回溯游标（下次可重新回溯）",
			},
			{
				ID:          "realtime_status",
				Title:       "查看实时监听状态",
				Description: "查看已登录 MTProto 秒级实时监听的连接状态、追踪频道数与最近捕获的资源",
			},
		},
		ConfigSchema: vfsplugin.SchemaForm{
			Fields: []vfsplugin.SchemaField{
				{
					Key:         "channels",
					Label:       "频道列表（支持公开与私密频道）",
					Type:        "textarea",
					Required:    true,
					Default:     presetChannelGroups["115_focus"],
					Placeholder: "Lsp115, https://t.me/+私密邀请码, -1001234567890, https://t.me/c/1234567890/1",
					Presets: []vfsplugin.SchemaPreset{
						{
							Label:       "115 主力推荐 (5)",
							Value:       presetChannelGroups["115_focus"],
							Description: "侧重 115 网盘影视剧集与原盘资源",
						},
						{
							Label:       "115+夸克+阿里 4K (7)",
							Value:       presetChannelGroups["multi_4k"],
							Description: "兼顾 115 / 夸克 / 阿里高画质 4K 片源",
						},
						{
							Label:       "全网盘综合推荐 (12)",
							Value:       presetChannelGroups["all_recommended"],
							Description: "覆盖 115 / 夸克 / 阿里 / 天翼等常用公开源",
						},
					},
					Help: "逗号或换行分隔。公开频道填用户名或 t.me/s/链接；私密/需登录频道支持邀请链接 (t.me/+xxx)、频道 ID (-100...) 或私有消息链接 (t.me/c/...)，扫码登录后也可点击「读取已加入频道」直接勾选",
				},
				{
					Key:     "fetch_mode",
					Label:   "抓取模式",
					Type:    "select",
					Default: "auto",
					Options: []string{"auto", "web", "mtproto"},
					Help:    "auto：公开频道优先免登录网页预览，私密频道或网页搜索 0 命中时自动回退 MTProto；web：仅网页预览；mtproto：全部走登录态（历史检索与翻页更全）",
				},
				{Key: "cloud_types", Label: "仅保留网盘类型（可选）", Type: "text", Placeholder: "115,quark,123,aliyun,magnet", Help: "逗号分隔；留空保留全部可识别网盘，仅用 115 时建议填 115"},
				{Key: "enable_history_index", Label: "启用本地历史索引库", Type: "boolean", Default: true, Help: "开启后自动将巡检与搜索结果沉淀到本机 SQLite，并支持一键回溯历史消息，搜旧资源毫秒级命中"},
				{Key: "search_pages", Label: "在线搜索翻页深度", Type: "number", Default: defaultSearchPages, Placeholder: "2", Help: "搜旧资源时单频道最多翻页数（范围 1–5，建议 2–3；越大越深但耗时略增）"},
				{Key: "enable_global_search", Label: "已登录时启用全账号跨频道搜索", Type: "boolean", Default: true, Help: "扫码登录后自动调用 MTProto 全局搜索（messages.searchGlobal），可搜遍账号已加入的所有频道与群组"},
				{Key: "enable_realtime_monitor", Label: "已登录时开启 MTProto 秒级实时监听", Type: "boolean", Default: true, Help: "扫码登录后保持 MTProto 长连接，监听频道新消息与编辑补链，秒级写入本地索引库并优先返回给订阅 Feed"},
				{
					Key:     "realtime_scope",
					Label:   "实时监听范围",
					Type:    "select",
					Default: realtimeScopeConfigured,
					Options: []string{realtimeScopeConfigured, realtimeScopeAllJoined},
					Help:    "configured：仅实时捕获当前配置的频道列表；all_joined：实时捕获账号已加入的所有频道与群组",
				},
				{Key: "history_backfill_pages", Label: "单次回溯每频道翻页数", Type: "number", Default: defaultBackfillPages, Placeholder: "20", Help: "点击「历史索引 → 开始回溯」时每个频道向历史翻取的页数（1–200；网页约 20 条/页，MTProto 约 60 条/页）"},
				{Key: "concurrency", Label: "并发抓取数", Type: "number", Default: defaultConcurrency, Placeholder: "4", Help: "同时抓取的频道数量（范围 1–10，建议 4–6，过高可能触发限流）"},
				{Key: "api_id", Label: "Telegram API ID（私密频道必填）", Type: "number", Placeholder: "例如 12345678", Help: "如需抓取私密或关闭网页预览的频道，请在 https://my.telegram.org/apps 申请"},
				{Key: "api_hash", Label: "Telegram API Hash（私密频道必填）", Type: "text", Placeholder: "32 位十六进制 API Hash"},
				{Key: "token", Label: "Telegram 登录会话（Session，可选）", Type: "password", Placeholder: "点击下方「Telegram 扫码登录」自动填入；编辑时留空保留原会话", Help: "扫码登录后自动生成并保存在本机配置；仅抓取公开频道时可留空"},
				{Key: "base_url", Label: "Telegram 预览基址（可选）", Type: "url", Default: "https://t.me/s", Placeholder: "https://t.me/s", Help: "网页预览模式可填自建反代地址"},
				{Key: "proxy_url", Label: "独立代理地址（可选，留空跟随系统代理）", Type: "text", Placeholder: "留空自动继承系统全局代理；填 direct 强制直连；或填 http://IP:端口 / socks5://IP:端口", Help: "留空时自动继承 Hexgate「系统设置 → 代理」；填写完整代理地址可单独覆盖；填 direct 可强制直连。同时作用于网页预览抓取与 MTProto 登录连接"},
				{Key: "timeout_sec", Label: "单频道请求超时（秒）", Type: "number", Default: 20},
			},
		},
	}
}

func (p *TGSourcePlugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	rawChannels := extraString(cfg.Extra, "channels")
	if presetKey := strings.ToLower(extraString(cfg.Extra, "channel_preset")); presetKey != "" {
		if presetVal, ok := presetChannelGroups[presetKey]; ok {
			if rawChannels == "" {
				rawChannels = presetVal
			} else {
				rawChannels = rawChannels + "," + presetVal
			}
		}
	}
	targets := parseChannelTargets(rawChannels)
	if len(targets) == 0 {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "请至少配置一个 Telegram 频道名称、邀请链接或频道 ID")
	}

	fetchMode := normalizeFetchMode(extraString(cfg.Extra, "fetch_mode"))
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://t.me/s"
	}
	timeout := 20 * time.Second
	if raw := extraInt(cfg.Extra, "timeout_sec"); raw > 0 {
		timeout = time.Duration(raw) * time.Second
	}
	concurrency := clampConcurrency(extraInt(cfg.Extra, "concurrency"))
	proxyRaw := extraString(cfg.Extra, "proxy_url")
	proxySource := extraString(cfg.Extra, "_proxy_source")
	resolvedProxyCfg, pErr := parseProxyConfig(proxyRaw, proxySource)
	if pErr != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", pErr)
	}
	effectiveProxy := ""
	if !resolvedProxyCfg.directOnly && resolvedProxyCfg.url != nil {
		effectiveProxy = resolvedProxyCfg.raw
	}

	apiID := extraInt(cfg.Extra, "api_id")
	apiHash := extraString(cfg.Extra, "api_hash")
	sessionToken := strings.TrimSpace(cfg.Token)

	var mtMgr *mtprotoManager
	if sessionToken != "" {
		if apiID <= 0 || apiHash == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "已填写 Telegram 登录会话，请同时填写 API ID 和 API Hash")
		}
		var mErr error
		mtMgr, mErr = newMTProtoManager(apiID, apiHash, sessionToken, effectiveProxy, timeout)
		if mErr != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", mErr)
		}
	}

	var privateTargets []string
	for _, t := range targets {
		if t.RequiresLogin() {
			privateTargets = append(privateTargets, t.Display)
		}
	}
	if fetchMode == "mtproto" && mtMgr == nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "mtproto 抓取模式需要填写 API ID、API Hash 并完成 Telegram 扫码登录")
	}
	if fetchMode == "web" && len(privateTargets) == len(targets) {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "当前仅配置了私密频道（%s），请将抓取模式切换为 auto 或 mtproto 并完成登录", strings.Join(privateTargets, ", "))
	}
	if len(privateTargets) > 0 && mtMgr == nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "配置了私密/需登录频道（%s），请先填写 API ID、API Hash 并完成 Telegram 扫码登录", strings.Join(privateTargets, ", "))
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = max(32, concurrency*4)
	tr.MaxIdleConnsPerHost = max(16, concurrency*2)
	tr.IdleConnTimeout = 90 * time.Second
	if cfg.InsecureTLS {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true
	}
	if err := applyProxyToTransport(tr, resolvedProxyCfg); err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", err)
	}

	channels := make([]string, len(targets))
	for idx, t := range targets {
		channels[idx] = t.Display
	}
	enableHistory := extraBool(cfg.Extra, "enable_history_index", true)
	var histStore *historyIndexStore
	if enableHistory {
		if st, sErr := p.getHistoryStore(); sErr == nil {
			histStore = st
		}
	}
	searchPages := clampSearchPages(extraInt(cfg.Extra, "search_pages"))
	enableGlobalSearch := extraBool(cfg.Extra, "enable_global_search", true)
	enableRealtime := extraBool(cfg.Extra, "enable_realtime_monitor", true)
	realtimeScope := normalizeRealtimeScope(extraString(cfg.Extra, "realtime_scope"))
	backfillPages := clampBackfillPages(extraInt(cfg.Extra, "history_backfill_pages"), defaultBackfillPages)

	rtMon := newRealtimeMonitor(mtMgr != nil && enableRealtime, realtimeScope, targets, histStore)
	if mtMgr != nil && rtMon.enabled {
		mtMgr.AttachRealtime(rtMon, targets)
		rtMon.StartSupervisor(mtMgr)
	}

	return &tgInstance{
		BaseNonStorageInstance: vfsplugin.BaseNonStorageInstance{
			PluginKind: vfsplugin.Kind(pluginID),
			Name:       strings.TrimSpace(cfg.Name),
		},
		baseURL:              baseURL,
		channels:             channels,
		targets:              targets,
		fetchMode:            fetchMode,
		cloudTypes:           splitCSV(extraString(cfg.Extra, "cloud_types")),
		concurrency:          concurrency,
		searchPages:          searchPages,
		enableGlobalSearch:   enableGlobalSearch,
		historyBackfillPages: backfillPages,
		backfillDelay:        defaultBackfillDelay,
		proxyLabel:           resolvedProxyCfg.Summary(),
		client:               &http.Client{Transport: tr, Timeout: timeout},
		mtproto:              mtMgr,
		history:              histStore,
		realtime:             rtMon,
	}, nil
}

type tgInstance struct {
	vfsplugin.BaseNonStorageInstance
	baseURL              string
	channels             []string
	targets              []channelTarget
	fetchMode            string
	cloudTypes           []string
	concurrency          int
	searchPages          int
	enableGlobalSearch   bool
	historyBackfillPages int
	backfillDelay        time.Duration
	proxyLabel           string
	client               *http.Client
	mtproto              *mtprotoManager
	history              *historyIndexStore
	realtime             *realtimeMonitor
	backfill             backfillRunner
}

type channelFetchResult struct {
	channelKey    string
	channel       string
	via           string // "web" | "mtproto"
	items         []vfsplugin.SourceItem
	messageBlocks int
	err           error
}

func (i *tgInstance) channelKeys() []string {
	out := make([]string, 0, len(i.targets))
	for _, t := range i.targets {
		if t.CanonKey != "" {
			out = append(out, t.CanonKey)
		}
	}
	return out
}

func (i *tgInstance) Close() error {
	i.backfill.StopAndWait(3 * time.Second)
	if i.realtime != nil {
		i.realtime.StopSupervisor(2 * time.Second)
	}
	if i.mtproto != nil {
		i.mtproto.Close()
	}
	if i.client != nil {
		if tr, ok := i.client.Transport.(*http.Transport); ok && tr != nil {
			tr.CloseIdleConnections()
		}
	}
	return nil
}

func (i *tgInstance) LoginCheck(ctx context.Context) error {
	diag, err := i.DiagnoseSource(ctx)
	if err != nil {
		return err
	}
	if !diag.OK {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s", diag.Message)
	}
	return nil
}

func (i *tgInstance) DiagnoseSource(ctx context.Context) (*vfsplugin.SourceDiagnoseResponse, error) {
	start := time.Now()
	probeCount := min(len(i.targets), maxDiagnoseChannels)
	results := i.fetchTargetsConcurrent(ctx, i.targets[:probeCount], "", 25, 1)

	checks := make([]vfsplugin.DiagnoseCheck, 0, len(results))
	totalSamples := 0
	okCount := 0
	for _, r := range results {
		viaLabel := "网页"
		if r.via == "mtproto" {
			viaLabel = "MTProto"
		}
		if r.err != nil {
			checks = append(checks, vfsplugin.DiagnoseCheck{Name: r.channel, OK: false, Message: r.err.Error()})
			continue
		}
		if r.messageBlocks == 0 {
			hint := "未检测到公开预览消息（频道可能不存在、已私密或未开启 t.me/s 预览；若需登录访问请配置 API ID/Hash 并扫码登录）"
			if r.via == "mtproto" {
				hint = "MTProto 连通成功，但该频道暂无历史消息"
			}
			checks = append(checks, vfsplugin.DiagnoseCheck{
				Name:    r.channel,
				OK:      false,
				Message: hint,
			})
			continue
		}
		okCount++
		totalSamples += len(r.items)
		checks = append(checks, vfsplugin.DiagnoseCheck{
			Name:    r.channel,
			OK:      true,
			Message: fmt.Sprintf("[%s] 解析到 %d 条网盘资源（%d 条消息）", viaLabel, len(r.items), r.messageBlocks),
		})
	}
	latency := time.Since(start).Milliseconds()
	proxyTag := i.proxyLabel
	if proxyTag == "" {
		proxyTag = "直连"
	}
	if okCount == 0 {
		return &vfsplugin.SourceDiagnoseResponse{
			OK:        false,
			LatencyMs: latency,
			Message:   fmt.Sprintf("所有探测频道均访问失败或无可见消息（当前网络：%s），请检查代理连通性、频道名或登录会话", proxyTag),
			Checks:    checks,
		}, nil
	}
	loginTag := "免登录"
	if i.mtproto != nil {
		loginTag = "已启用 MTProto 登录态"
		if i.enableGlobalSearch {
			loginTag += "+全局搜"
		}
		if i.realtime != nil && i.realtime.enabled {
			snap := i.realtime.Snapshot()
			loginTag += fmt.Sprintf("+实时监听(%s·已捕%d条)", snap.State, snap.CapturedItems)
		}
	}
	histTag := ""
	if i.history != nil {
		if st, err := i.history.Stats(ctx, nil); err == nil && st != nil {
			histTag = fmt.Sprintf(" · 本地历史库 %d 条", st.TotalItems)
		}
	}
	return &vfsplugin.SourceDiagnoseResponse{
		OK:          true,
		LatencyMs:   latency,
		SampleCount: totalSamples,
		Message:     fmt.Sprintf("%d/%d 个探测频道连通正常（并发 %d · %s · %s%s），解析 %d 条资源", okCount, len(checks), min(i.concurrency, probeCount), proxyTag, loginTag, histTag, totalSamples),
		Checks:      checks,
	}, nil
}

func (i *tgInstance) FetchFeed(ctx context.Context, req vfsplugin.SourceFeedRequest) (*vfsplugin.SourceItemsResponse, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 60
	}
	rtItems := i.realtime.BufferedItems(i.cloudTypes, req.SinceUnix, limit)
	res, err := i.collectChannels(ctx, "", i.cloudTypes, req.SinceUnix, limit, 1)
	if err != nil {
		if len(rtItems) > 0 {
			return &vfsplugin.SourceItemsResponse{
				Items:    rtItems,
				Warnings: []string{fmt.Sprintf("常规频道拉取失败（已返回 %d 条实时监听缓存）: %v", len(rtItems), err)},
			}, nil
		}
		return nil, err
	}
	if len(rtItems) == 0 {
		return res, nil
	}
	seen := make(map[string]struct{}, len(rtItems)+len(res.Items))
	merged := make([]vfsplugin.SourceItem, 0, len(rtItems)+len(res.Items))
	for _, it := range rtItems {
		if _, dup := seen[it.ExternalID]; dup {
			continue
		}
		seen[it.ExternalID] = struct{}{}
		merged = append(merged, it)
	}
	for _, it := range res.Items {
		if _, dup := seen[it.ExternalID]; dup {
			continue
		}
		seen[it.ExternalID] = struct{}{}
		merged = append(merged, it)
	}
	sort.SliceStable(merged, func(a, b int) bool {
		return merged[a].PublishedAt > merged[b].PublishedAt
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	res.Items = merged
	return res, nil
}

func (i *tgInstance) SearchSources(ctx context.Context, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 40
	}
	providers := req.Providers
	if len(providers) == 0 {
		providers = i.cloudTypes
	}
	allowed := make(map[string]struct{}, len(providers))
	for _, p := range providers {
		if norm := normalizeProvider(p); norm != "" {
			allowed[norm] = struct{}{}
		}
	}

	rawQuery := strings.TrimSpace(req.Query)
	variants := buildQueryVariants(rawQuery)
	primaryQuery := rawQuery
	if len(variants) > 0 {
		primaryQuery = variants[0]
	}

	type mergedEntry struct {
		item  vfsplugin.SourceItem
		score int
	}
	mergedByID := make(map[string]mergedEntry)
	seenShare := make(map[string]string) // provider+"\x00"+url -> externalID

	addCandidate := func(it vfsplugin.SourceItem, boost int, relevant bool) bool {
		if !relevant {
			return false
		}
		if len(allowed) > 0 {
			if _, ok := allowed[normalizeProvider(it.Provider)]; !ok {
				return false
			}
		}
		if it.ExternalID == "" {
			return false
		}
		shareKey := normalizeProvider(it.Provider) + "\x00" + strings.TrimSpace(it.DownloadURL)
		if existingID, dupShare := seenShare[shareKey]; dupShare && existingID != it.ExternalID {
			if prev, ok := mergedByID[existingID]; ok && boost <= prev.score {
				return true
			}
		}
		if prev, ok := mergedByID[it.ExternalID]; !ok || boost > prev.score {
			mergedByID[it.ExternalID] = mergedEntry{item: it, score: boost}
			if shareKey != "\x00" {
				seenShare[shareKey] = it.ExternalID
			}
		}
		return true
	}

	// 1. Query local historical SQLite index first (millisecond latency, resilient to TG tokenization).
	localHits := 0
	if i.history != nil {
		histItems, hErr := i.history.Search(ctx, historySearchOptions{
			Query:              rawQuery,
			TMDBID:             req.TMDBID,
			IMDbID:             req.IMDbID,
			DoubanID:           req.DoubanID,
			Providers:          providers,
			ChannelKeys:        i.channelKeys(),
			IncludeAllChannels: i.enableGlobalSearch,
			Limit:              limit * 2,
		})
		if hErr == nil {
			for _, it := range histItems {
				score, ok := scoreSearchItem(it, req, variants, 10)
				if addCandidate(it, score, ok) {
					localHits++
				}
			}
		}
	}

	// 2. Online deep channel search (paginated + auto MTProto fallback on 0 web hits) + optional MTProto global search.
	var warnings []string
	onlineFailedAll := false
	onlineMatchedCount := 0

	var globalWg sync.WaitGroup
	var globalHits []globalSearchHit
	var globalErr error
	if i.enableGlobalSearch && i.mtproto != nil && primaryQuery != "" {
		globalWg.Add(1)
		go func() {
			defer globalWg.Done()
			gPages := min(2, max(1, i.searchPages))
			globalHits, globalErr = i.mtproto.SearchGlobal(ctx, primaryQuery, gPages, 40)
		}()
	}

	// Run online per-channel paginated search with primary query; if 0 matched hits and a shorter cleaned title exists, retry once.
	onlineRes, onlineErr := i.collectChannels(ctx, primaryQuery, providers, 0, limit*2, i.searchPages)
	if onlineErr != nil {
		onlineFailedAll = true
		warnings = append(warnings, onlineErr.Error())
	} else if onlineRes != nil {
		warnings = append(warnings, onlineRes.Warnings...)
		for _, it := range onlineRes.Items {
			score, ok := scoreSearchItem(it, req, variants, 20)
			if addCandidate(it, score, ok) {
				onlineMatchedCount++
			}
		}
	}

	if onlineMatchedCount == 0 && len(variants) > 1 && ctx.Err() == nil {
		fallbackQuery := variants[len(variants)-1]
		if fallbackQuery != primaryQuery {
			fbRes, fbErr := i.collectChannels(ctx, fallbackQuery, providers, 0, limit*2, min(2, i.searchPages))
			if fbErr == nil && fbRes != nil {
				onlineFailedAll = false
				warnings = append(warnings, fbRes.Warnings...)
				for _, it := range fbRes.Items {
					score, ok := scoreSearchItem(it, req, variants, 12)
					if addCandidate(it, score, ok) {
						onlineMatchedCount++
					}
				}
			}
		}
	}

	globalWg.Wait()
	if globalErr != nil {
		warnings = append(warnings, fmt.Sprintf("全局跨频道搜索提示: %v", globalErr))
	} else if len(globalHits) > 0 {
		for _, gh := range globalHits {
			if i.history != nil && len(gh.items) > 0 {
				_, _ = i.history.UpsertItems(ctx, gh.channelKey, gh.channelLabel, gh.items)
			}
			for _, it := range gh.items {
				score, ok := scoreSearchItem(it, req, variants, 16)
				addCandidate(it, score, ok)
			}
		}
	}

	// If local history already produced hits, don't fail the entire search just because online channels had a transient error.
	if len(mergedByID) == 0 && onlineFailedAll && localHits == 0 {
		return nil, onlineErr
	}

	ranked := make([]mergedEntry, 0, len(mergedByID))
	for _, e := range mergedByID {
		ranked = append(ranked, e)
	}
	sort.SliceStable(ranked, func(a, b int) bool {
		if ranked[a].score != ranked[b].score {
			return ranked[a].score > ranked[b].score
		}
		return ranked[a].item.PublishedAt > ranked[b].item.PublishedAt
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]vfsplugin.SourceItem, len(ranked))
	for idx, r := range ranked {
		out[idx] = r.item
	}
	return &vfsplugin.SourceItemsResponse{
		Items:    out,
		Warnings: warnings,
	}, nil
}

var tgSubtitleNoiseMarkers = []string{
	"简介", "剧情", "评分", "主演", "演员", "导演", "编剧", "语言", "地区", "制片国家", "类型", "首播", "上映", "又名", "豆瓣", "imdb", "tmdb",
}

func extractTGSubtitleHeader(subtitle string) string {
	s := strings.TrimSpace(subtitle)
	if s == "" {
		return ""
	}
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	lower := strings.ToLower(s)
	cut := len(s)
	for _, marker := range tgSubtitleNoiseMarkers {
		if pos := strings.Index(lower, marker); pos >= 0 && pos < cut {
			cut = pos
		}
	}
	s = strings.TrimSpace(s[:cut])
	if len([]rune(s)) > 80 {
		return ""
	}
	return s
}

func compactSearchText(raw string) string {
	return strings.ReplaceAll(normalizeSearchText(raw), " ", "")
}

func textMatchesTGVariant(text, variant string) bool {
	nv := normalizeSearchText(variant)
	if nv == "" {
		return false
	}
	nt := normalizeSearchText(text)
	if nt == "" {
		return false
	}
	if strings.Contains(nt, nv) {
		return true
	}
	cv := strings.ReplaceAll(nv, " ", "")
	if len([]rune(cv)) >= 2 {
		ct := strings.ReplaceAll(nt, " ", "")
		if strings.Contains(ct, cv) {
			return true
		}
	}
	return false
}

func scoreSearchItem(it vfsplugin.SourceItem, req vfsplugin.SourceSearchRequest, variants []string, base int) (int, bool) {
	score := base
	hasConstraint := len(variants) > 0 || req.TMDBID > 0 || strings.TrimSpace(req.IMDbID) != "" || strings.TrimSpace(req.DoubanID) != ""
	if !hasConstraint {
		return score, true
	}
	matched := false
	if req.TMDBID > 0 && it.TMDBID == req.TMDBID {
		score += 100
		matched = true
	}
	if req.IMDbID != "" && strings.EqualFold(it.IMDbID, req.IMDbID) {
		score += 100
		matched = true
	}
	if req.DoubanID != "" && strings.TrimSpace(it.DoubanID) == strings.TrimSpace(req.DoubanID) {
		score += 100
		matched = true
	}
	for idx, v := range variants {
		if textMatchesTGVariant(it.Title, v) {
			score += max(15, 45-idx*12)
			matched = true
			break
		}
	}
	if !matched {
		subHeader := extractTGSubtitleHeader(it.Subtitle)
		if subHeader != "" {
			for idx, v := range variants {
				if textMatchesTGVariant(subHeader, v) {
					score += max(10, 26-idx*8)
					matched = true
					break
				}
			}
		}
	}
	return score, matched
}

func (i *tgInstance) fetchTargetsConcurrent(ctx context.Context, targets []channelTarget, query string, perChannelLimit, maxPages int) []channelFetchResult {
	results := make([]channelFetchResult, len(targets))
	if len(targets) == 0 {
		return results
	}
	workers := i.concurrency
	if workers <= 0 {
		workers = defaultConcurrency
	}
	if workers > len(targets) {
		workers = len(targets)
	}

	jobs := make(chan int, len(targets))
	for idx := range targets {
		jobs <- idx
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				target := targets[idx]
				if err := ctx.Err(); err != nil {
					results[idx] = channelFetchResult{channelKey: target.CanonKey, channel: target.Display, err: err}
					continue
				}
				items, blocks, via, err := i.fetchTarget(ctx, target, query, perChannelLimit, maxPages)
				results[idx] = channelFetchResult{
					channelKey:    target.CanonKey,
					channel:       target.Display,
					via:           via,
					items:         items,
					messageBlocks: blocks,
					err:           err,
				}
			}
		}()
	}
	wg.Wait()
	return results
}

func (i *tgInstance) fetchTarget(ctx context.Context, target channelTarget, query string, perChannelLimit, maxPages int) ([]vfsplugin.SourceItem, int, string, error) {
	if maxPages <= 0 {
		maxPages = 1
	}
	useMTProtoOnly := i.fetchMode == "mtproto" || target.RequiresLogin()
	if useMTProtoOnly {
		if i.mtproto == nil {
			return nil, 0, "mtproto", vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "频道 %s 需要 Telegram 登录会话", target.Display)
		}
		items, blocks, err := i.mtproto.FetchChannelPages(ctx, target, query, maxPages, perChannelLimit)
		return items, blocks, "mtproto", err
	}

	items, blocks, webErr := i.fetchChannelWebPages(ctx, target.Username, query, maxPages)
	// In auto mode with MTProto login, fall back to MTProto when web fails, when feed preview is empty,
	// OR when web search returns 0 share items (Telegram web ?q= tokenization often misses CJK queries).
	shouldFallback := i.fetchMode == "auto" && i.mtproto != nil && (webErr != nil || (query == "" && blocks == 0) || (query != "" && len(items) == 0))
	if shouldFallback {
		mtItems, mtBlocks, mtErr := i.mtproto.FetchChannelPages(ctx, target, query, maxPages, perChannelLimit)
		if mtErr == nil {
			return mtItems, mtBlocks, "mtproto", nil
		}
		if webErr == nil {
			return items, blocks, "web", nil
		}
		return nil, 0, "mtproto", fmt.Errorf("网页预览失败(%v)，MTProto 回退也失败(%v)", webErr, mtErr)
	}
	return items, blocks, "web", webErr
}

func (i *tgInstance) fetchChannelHistoryPage(ctx context.Context, target channelTarget, beforeID int) (channelPageResult, error) {
	useMTProtoOnly := i.fetchMode == "mtproto" || target.RequiresLogin()
	if useMTProtoOnly {
		if i.mtproto == nil {
			return channelPageResult{}, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "频道 %s 需要 Telegram 登录会话", target.Display)
		}
		return i.mtproto.FetchChannelPage(ctx, target, "", beforeID, 60)
	}

	page, webErr := i.fetchChannelWebPage(ctx, target.Username, "", beforeID)
	if i.fetchMode == "auto" && i.mtproto != nil && (webErr != nil || (beforeID == 0 && page.messageBlocks == 0)) {
		mtPage, mtErr := i.mtproto.FetchChannelPage(ctx, target, "", beforeID, 60)
		if mtErr == nil {
			return mtPage, nil
		}
		if webErr == nil {
			return page, nil
		}
		return channelPageResult{}, fmt.Errorf("网页翻页失败(%v)，MTProto 回退也失败(%v)", webErr, mtErr)
	}
	return page, webErr
}

func (i *tgInstance) collectChannels(ctx context.Context, query string, allowProviders []string, sinceUnix int64, limit, maxPages int) (*vfsplugin.SourceItemsResponse, error) {
	allowed := make(map[string]struct{}, len(allowProviders))
	for _, p := range allowProviders {
		if norm := normalizeProvider(p); norm != "" {
			allowed[norm] = struct{}{}
		}
	}

	perChannelLimit := min(max(limit, 20), 40)
	results := i.fetchTargetsConcurrent(ctx, i.targets, query, perChannelLimit, maxPages)
	seen := make(map[string]struct{})
	out := make([]vfsplugin.SourceItem, 0, limit)
	var warnings []string
	failedCount := 0

	for _, r := range results {
		if r.err != nil {
			failedCount++
			warnings = append(warnings, fmt.Sprintf("频道 %s 拉取失败: %v", r.channel, r.err))
			continue
		}
		// Incrementally persist every fetched channel's items into the local SQLite history index.
		if i.history != nil && len(r.items) > 0 {
			_, _ = i.history.UpsertItems(ctx, r.channelKey, r.channel, r.items)
		}
		for _, item := range r.items {
			if sinceUnix > 0 && item.PublishedAt > 0 && item.PublishedAt < sinceUnix {
				continue
			}
			if len(allowed) > 0 {
				if _, ok := allowed[item.Provider]; !ok {
					continue
				}
			}
			if _, dup := seen[item.ExternalID]; dup {
				continue
			}
			seen[item.ExternalID] = struct{}{}
			out = append(out, item)
		}
	}
	if len(out) == 0 && failedCount == len(i.targets) {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "所有 Telegram 频道拉取均失败: %s", strings.Join(warnings, "; "))
	}
	sort.SliceStable(out, func(a, b int) bool {
		return out[a].PublishedAt > out[b].PublishedAt
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return &vfsplugin.SourceItemsResponse{Items: out, Warnings: warnings}, nil
}

func (i *tgInstance) fetchChannelWeb(ctx context.Context, channel, query string) ([]vfsplugin.SourceItem, int, error) {
	page, err := i.fetchChannelWebPage(ctx, channel, query, 0)
	if err != nil {
		return nil, 0, err
	}
	return page.items, page.messageBlocks, nil
}

func (i *tgInstance) fetchChannelWebPages(ctx context.Context, channel, query string, maxPages int) ([]vfsplugin.SourceItem, int, error) {
	if maxPages <= 1 {
		return i.fetchChannelWeb(ctx, channel, query)
	}
	seen := make(map[string]struct{})
	var all []vfsplugin.SourceItem
	totalBlocks := 0
	beforeID := 0

	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			if len(all) > 0 {
				return all, totalBlocks, nil
			}
			return nil, totalBlocks, err
		}
		res, err := i.fetchChannelWebPage(ctx, channel, query, beforeID)
		if err != nil {
			if page > 0 && len(all) > 0 {
				return all, totalBlocks, nil
			}
			return nil, totalBlocks, err
		}
		totalBlocks += res.messageBlocks
		for _, it := range res.items {
			if _, dup := seen[it.ExternalID]; dup {
				continue
			}
			seen[it.ExternalID] = struct{}{}
			all = append(all, it)
		}
		if res.messageBlocks == 0 || res.nextBeforeID <= 0 || (beforeID > 0 && res.nextBeforeID >= beforeID) {
			break
		}
		beforeID = res.nextBeforeID
	}
	return all, totalBlocks, nil
}

func (i *tgInstance) fetchChannelWebPage(ctx context.Context, channel, query string, beforeID int) (channelPageResult, error) {
	endpoint := i.baseURL + "/" + neturl.PathEscape(channel)
	params := neturl.Values{}
	if strings.TrimSpace(query) != "" {
		params.Set("q", strings.TrimSpace(query))
	}
	if beforeID > 0 {
		params.Set("before", strconv.Itoa(beforeID))
	}
	if encoded := params.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return channelPageResult{}, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Hexgate-Source-TG/0.4)")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	resp, err := i.client.Do(req)
	if err != nil {
		return channelPageResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return channelPageResult{}, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return channelPageResult{}, err
	}
	return parseTelegramChannelHTMLPage(channel, string(raw)), nil
}

func parseTelegramChannelHTML(channel, doc string) []vfsplugin.SourceItem {
	items, _ := parseTelegramChannelHTMLWithStats(channel, doc)
	return items
}

func parseTelegramChannelHTMLWithStats(channel, doc string) ([]vfsplugin.SourceItem, int) {
	page := parseTelegramChannelHTMLPage(channel, doc)
	return page.items, page.messageBlocks
}

func parseTelegramChannelHTMLPage(channel, doc string) channelPageResult {
	chunks := msgWrapSplitRE.Split(doc, -1)
	if len(chunks) <= 1 {
		return channelPageResult{via: "web"}
	}
	messageBlocks := len(chunks) - 1
	var out []vfsplugin.SourceItem
	var minMsgID, maxMsgID int
	for _, chunk := range chunks[1:] {
		postID := ""
		if m := dataPostRE.FindStringSubmatch(chunk); len(m) == 2 {
			postID = strings.TrimSpace(m[1])
			if msgID := extractMsgIDFromDetailURL("/" + postID); msgID > 0 {
				if minMsgID == 0 || msgID < minMsgID {
					minMsgID = msgID
				}
				if msgID > maxMsgID {
					maxMsgID = msgID
				}
			}
		}
		var publishedAt int64
		if m := timeAttrRE.FindStringSubmatch(chunk); len(m) == 2 {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(m[1])); err == nil {
				publishedAt = t.Unix()
			}
		}
		textHTML := ""
		if m := msgTextRE.FindStringSubmatch(chunk); len(m) == 2 {
			textHTML = m[1]
		}
		if strings.TrimSpace(textHTML) == "" {
			continue
		}

		// Collect candidate URLs from href attributes and plain text.
		urlSet := make(map[string]struct{})
		var rawURLs []string
		addURL := func(u string) {
			u = strings.TrimSpace(html.UnescapeString(u))
			u = strings.TrimRight(u, ".,;)>]】）")
			if u == "" {
				return
			}
			if _, ok := urlSet[u]; ok {
				return
			}
			urlSet[u] = struct{}{}
			rawURLs = append(rawURLs, u)
		}
		for _, m := range hrefRE.FindAllStringSubmatch(textHTML, -1) {
			addURL(m[1])
		}
		plainText := htmlToPlainLines(textHTML)
		for _, u := range plainURLRE.FindAllString(plainText, -1) {
			addURL(u)
		}
		if len(rawURLs) == 0 {
			continue
		}

		title, subtitle := extractTitleAndSubtitle(plainText)
		if title == "" {
			continue
		}
		imdbID := firstSubmatch(imdbRE, plainText)
		doubanID := firstSubmatch(doubanRE, plainText)
		tmdbID, _ := strconv.Atoi(firstSubmatch(tmdbRE, plainText))
		detailURL := ""
		if postID != "" {
			detailURL = "https://t.me/" + postID
		}

		for _, u := range rawURLs {
			provider, kind := classifyLink(u)
			if provider == "" {
				continue
			}
			code := extractReceiveCode(u, plainText)
			extID := hashKey(channel, postID, provider, u)
			item := vfsplugin.SourceItem{
				ExternalID:  extID,
				SourceKind:  kind,
				Provider:    provider,
				Title:       title,
				Subtitle:    appendChannelSubtitle(subtitle, channel),
				DetailURL:   detailURL,
				DownloadURL: u,
				ReceiveCode: code,
				IMDbID:      imdbID,
				DoubanID:    doubanID,
				TMDBID:      tmdbID,
				PublishedAt: publishedAt,
			}
			if strings.HasPrefix(strings.ToLower(u), "ed2k://") {
				item.ED2K = u
			}
			if hash := vfsplugin.ExtractMagnetInfoHash(u); hash != "" {
				item.InfoHash = hash
			}
			out = append(out, item)
		}
	}
	nextBefore := extractWebNextBeforeID(doc, minMsgID)
	return channelPageResult{
		items:         out,
		messageBlocks: messageBlocks,
		minMsgID:      minMsgID,
		maxMsgID:      maxMsgID,
		nextBeforeID:  nextBefore,
		via:           "web",
	}
}

func extractWebNextBeforeID(doc string, minMsgID int) int {
	best := 0
	consider := func(raw string) {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n <= 0 {
			return
		}
		if best == 0 || n < best {
			best = n
		}
	}
	for _, m := range dataBeforeRE.FindAllStringSubmatch(doc, -1) {
		if len(m) == 2 {
			consider(m[1])
		}
	}
	for _, m := range beforeParamRE.FindAllStringSubmatch(doc, -1) {
		if len(m) == 2 {
			consider(m[1])
		}
	}
	if best > 0 {
		return best
	}
	// Only fall back when explicit pagination link is missing? No: Telegram omits data-before on the last page,
	// so returning 0 prevents redundant extra fetches at the beginning of a channel or end of search results.
	_ = minMsgID
	return 0
}

func htmlToPlainLines(raw string) string {
	s := brTagRE.ReplaceAllString(raw, "\n")
	s = htmlTagRE.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return s
}

func extractTitleAndSubtitle(plain string) (string, string) {
	lines := strings.Split(plain, "\n")
	var clean []string
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(t), "http://") || strings.HasPrefix(strings.ToLower(t), "https://") ||
			strings.HasPrefix(strings.ToLower(t), "magnet:?") || strings.HasPrefix(strings.ToLower(t), "ed2k://") {
			continue
		}
		// Strip common Telegram channel label prefixes.
		for _, prefix := range []string{"名称：", "名称:", "片名：", "片名:", "标题：", "标题:"} {
			if strings.HasPrefix(t, prefix) {
				t = strings.TrimSpace(strings.TrimPrefix(t, prefix))
			}
		}
		if t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return "", ""
	}
	title := clean[0]
	if len(clean) == 1 {
		return title, ""
	}
	sub := strings.Join(clean[1:min(len(clean), 3)], " | ")
	if runes := []rune(sub); len(runes) > 220 {
		sub = string(runes[:220])
	}
	return title, sub
}

func appendChannelSubtitle(sub, channel string) string {
	tag := "tg:@" + channel
	if sub == "" {
		return tag
	}
	return sub + " · " + tag
}

func classifyLink(rawURL string) (provider string, sourceKind string) {
	u := strings.ToLower(strings.TrimSpace(rawURL))
	switch {
	case strings.HasPrefix(u, "magnet:?"):
		return "magnet", "magnet"
	case strings.HasPrefix(u, "ed2k://"):
		return "ed2k", "magnet"
	case strings.Contains(u, "115.com/s/") || strings.Contains(u, "115cdn.com/s/") || strings.Contains(u, "anxia.com/s/"):
		return "115", "cloud_share"
	case strings.Contains(u, "pan.quark.cn/s/"):
		return "quark", "cloud_share"
	case strings.Contains(u, "123pan.com/s/") || strings.Contains(u, "123pan.cn/s/") || strings.Contains(u, "123684.com/s/") || strings.Contains(u, "123865.com/s/") || strings.Contains(u, "123912.com/s/"):
		return "123", "cloud_share"
	case strings.Contains(u, "alipan.com/s/") || strings.Contains(u, "aliyundrive.com/s/"):
		return "aliyun", "cloud_share"
	case strings.Contains(u, "pan.baidu.com/s/"):
		return "baidu", "cloud_share"
	case strings.Contains(u, "drive.uc.cn/s/"):
		return "uc", "cloud_share"
	case strings.Contains(u, "pan.xunlei.com/s/"):
		return "xunlei", "cloud_share"
	case strings.Contains(u, "cloud.189.cn/"):
		return "189", "cloud_share"
	case strings.Contains(u, "caiyun.139.com/"):
		return "139", "cloud_share"
	case strings.Contains(u, "mypikpak.com/s/"):
		return "pikpak", "cloud_share"
	default:
		return "", ""
	}
}

func normalizeProvider(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "115", "115pan", "115cdn":
		return "115"
	case "quark", "夸克":
		return "quark"
	case "123", "123pan":
		return "123"
	case "aliyun", "alipan", "aliyundrive":
		return "aliyun"
	case "baidu":
		return "baidu"
	case "uc":
		return "uc"
	case "xunlei":
		return "xunlei"
	case "189":
		return "189"
	case "139":
		return "139"
	case "pikpak":
		return "pikpak"
	case "magnet":
		return "magnet"
	case "ed2k":
		return "ed2k"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func extractReceiveCode(rawURL, text string) string {
	if m := pwdParamRE.FindStringSubmatch(rawURL); len(m) == 2 {
		return m[1]
	}
	if m := pwdFragmentRE.FindStringSubmatch(rawURL); len(m) == 2 {
		return m[1]
	}
	// Strip archive/unzip passwords so they are never mistaken for cloud share receive codes.
	sanitized := archivePwdRE.ReplaceAllString(text, " ")
	// Prefer the local window right around rawURL so multi-link posts don't cross-contaminate codes.
	if idx := strings.Index(sanitized, rawURL); idx >= 0 {
		after := sanitized[idx+len(rawURL):]
		if nl := strings.IndexByte(after, '\n'); nl >= 0 {
			after = after[:nl]
		}
		if runes := []rune(after); len(runes) > 64 {
			after = string(runes[:64])
		}
		if m := pwdLabelRE.FindStringSubmatch(after); len(m) == 2 {
			return m[1]
		}
	}
	// Only fall back to full message when there is at most one URL in the post.
	if len(plainURLRE.FindAllString(sanitized, 2)) > 1 {
		return ""
	}
	if m := pwdLabelRE.FindStringSubmatch(sanitized); len(m) == 2 {
		return m[1]
	}
	return ""
}

func parseChannelList(raw string) []string {
	parts := splitCSV(raw)
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.TrimPrefix(p, "@")
		if strings.Contains(p, "t.me/") {
			idx := strings.Index(p, "t.me/")
			p = p[idx+len("t.me/"):]
			p = strings.TrimPrefix(p, "s/")
			p = strings.SplitN(p, "/", 2)[0]
			p = strings.SplitN(p, "?", 2)[0]
		}
		p = strings.Trim(p, "/ ")
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	return out
}

func firstSubmatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func hashKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(strings.TrimSpace(p)))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

func extraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	if s, ok := extra[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func extraInt(extra map[string]any, key string) int {
	if extra == nil {
		return 0
	}
	switch v := extra[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

func extraBool(extra map[string]any, key string, defaultVal bool) bool {
	if extra == nil {
		return defaultVal
	}
	raw, exists := extra[key]
	if !exists || raw == nil {
		return defaultVal
	}
	switch v := raw.(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		default:
			return defaultVal
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	default:
		return defaultVal
	}
}

func clampSearchPages(raw int) int {
	if raw <= 0 {
		return defaultSearchPages
	}
	if raw > maxSearchPages {
		return maxSearchPages
	}
	return raw
}

func normalizeFetchMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "web":
		return "web"
	case "mtproto":
		return "mtproto"
	default:
		return "auto"
	}
}

func clampConcurrency(raw int) int {
	if raw <= 0 {
		return defaultConcurrency
	}
	if raw > maxConcurrency {
		return maxConcurrency
	}
	return raw
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == '，'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func main() {
	vfsplugin.ServeCLI(&TGSourcePlugin{})
}
