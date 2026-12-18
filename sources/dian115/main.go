package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"math/rand"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	pluginID      = "dian115"
	pluginVersion = "0.1.0"
)

type Dian115Plugin struct {
	mu       sync.RWMutex
	stateDir string
}

func (p *Dian115Plugin) SetStateDir(dir string) {
	p.mu.Lock()
	p.stateDir = strings.TrimSpace(dir)
	p.mu.Unlock()
}

func (p *Dian115Plugin) getStateDir() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.stateDir
}

func (p *Dian115Plugin) Manifest() vfsplugin.Manifest {
	minInterval := 1.0
	maxInterval := 30.0
	stepHalf := 0.5
	minZero := 0.0
	return vfsplugin.Manifest{
		ID:          pluginID,
		Category:    vfsplugin.CategorySource,
		DisplayName: "颠影（MADREEL）115 影视库",
		Version:     pluginVersion,
		APIVersion:  vfsplugin.APIVersion,
		Capabilities: []vfsplugin.Capability{
			vfsplugin.CapSourceSearch,
			vfsplugin.CapSourcePayload,
			vfsplugin.CapSourceDiagnose,
			vfsplugin.CapSourceCloudShare,
		},
		DefaultPolicy: &vfsplugin.HostPolicyDefaults{
			APIQPS:         0.8,
			MinIntervalSec: 1.0,
			JitterRatio:    0.2,
			MaxConcurrent:  2,
		},
		ConfigSchema: vfsplugin.SchemaForm{
			Fields: []vfsplugin.SchemaField{
				{
					Key:         "base_url",
					Label:       "站点地址",
					Type:        "url",
					Default:     defaultBaseURL,
					Placeholder: defaultBaseURL,
					Help:        "默认 https://m.dian115.com，国内网络需通过海外节点代理访问",
				},
				{
					Key:         "username",
					Label:       "登录邮箱",
					Type:        "text",
					Placeholder: "颠影账号注册邮箱",
					Help:        "使用邮箱与密码自动登录并缓存 30 天登录态，过期自动重登",
				},
				{
					Key:         "password",
					Label:       "登录密码",
					Type:        "password",
					Placeholder: "颠影账号登录密码",
					Help:        "与登录邮箱配合使用；若未来站点开启 Turnstile 人机验证，可改在高级设置填写 Cookie 兜底",
				},
				{
					Key:         "token",
					Label:       "portal_token Cookie（可选，Turnstile 兜底）",
					Type:        "password",
					Placeholder: "留空即使用邮箱密码登录；仅在开启 Turnstile 时粘贴",
					Help:        "在浏览器登录颠影后复制 portal_token 值或完整 Cookie；若填写则优先使用该 Cookie",
				},
				{
					Key:         "proxy_url",
					Label:       "独立代理地址（可选，留空跟随系统代理）",
					Type:        "text",
					Placeholder: "如 http://127.0.0.1:7890；填 direct 强制直连",
					Help:        "留空自动继承系统代理，确保走海外节点以通过 Cloudflare",
				},
				{
					Key:     "auto_unlock_paid",
					Label:   "订阅自动消耗积分解锁",
					Type:    "boolean",
					Default: false,
					Help:    "默认关闭以保护积分：关闭时订阅仅自动使用免费/已解锁资源；手动搜源仍可按需点击解锁",
				},
				{
					Key:     "max_unlock_cost_per_item",
					Label:   "单资源自动解锁积分上限",
					Type:    "number",
					Default: 10,
					Min:     &minZero,
					Help:    "超过该积分的资源不会由自动订阅解锁（0 表示不限）",
				},
				{
					Key:     "daily_point_budget",
					Label:   "每日自动解锁积分预算",
					Type:    "number",
					Default: 30,
					Min:     &minZero,
					Help:    "当日累计自动消耗达到上限后停止付费解锁（0 表示不限）",
				},
				{
					Key:     "min_points_reserve",
					Label:   "保底保留积分",
					Type:    "number",
					Default: 50,
					Min:     &minZero,
					Help:    "自动解锁后剩余积分低于该阈值时拒绝解锁",
				},
				{
					Key:     "include_offline",
					Label:   "返回磁力 / ED2K 离线资源",
					Type:    "boolean",
					Default: true,
					Help:    "开启后同时返回颠影站内的 115 分享与离线（磁力/ED2K）资源",
				},
				{
					Key:     "signin_mode",
					Label:   "签到模式",
					Type:    "select",
					Default: "normal",
					Options: []string{"normal", "lucky"},
					Help:    "normal 普通签到（稳定） / lucky 幸运签到（随机波动）",
				},
				{
					Key:     "auto_signin",
					Label:   "每日自动签到",
					Type:    "boolean",
					Default: false,
					Help:    "开启后在插件运行期间每日 08:00 后自动执行一次签到（错峰防风控）",
				},
				{
					Key:     "min_interval_sec",
					Label:   "最小请求间隔（秒）",
					Type:    "number",
					Default: defaultMinIntervalSec,
					Min:     &minInterval,
					Max:     &maxInterval,
					Step:    &stepHalf,
					Help:    "单实例两次请求间的最小冷却间隔（建议 >= 2.0 秒以防封号）",
				},
				{
					Key:     "timeout_sec",
					Label:   "请求超时（秒）",
					Type:    "number",
					Default: 20,
				},
			},
		},
		Actions: []vfsplugin.ActionSpec{
			{
				ID:          "checkin",
				Title:       "立即签到",
				Description: "调用颠影每日签到接口获取积分",
			},
			{
				ID:          "account_info",
				Title:       "查询账号与积分",
				Description: "查询当前颠影账号积分、VIP 状态与本地解锁缓存统计",
			},
			{
				ID:          "relogin",
				Title:       "刷新账号登录态",
				Description: "使用已保存的邮箱与密码重新登录颠影并刷新本地缓存的 portal_token",
			},
			{
				ID:          "clear_unlock_cache",
				Title:       "清理本地解锁缓存",
				Description: "清空本地已解锁链接缓存（已解锁资源再次取链仍为 0 积分）",
			},
		},
	}
}

func (p *Dian115Plugin) BuildInstance(_ context.Context, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	parsed, err := neturl.Parse(baseURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "颠影站点地址无效: %s", baseURL)
	}

	token := strings.TrimSpace(cfg.Token)
	email := strings.TrimSpace(cfg.Username)
	password := strings.TrimSpace(cfg.Password)
	if token == "" && (email == "" || password == "") {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "请填写登录邮箱与密码（或在高级设置中提供 portal_token Cookie）")
	}

	timeout := 20 * time.Second
	if rawTimeout := extraInt(cfg.Extra, "timeout_sec"); rawTimeout > 0 {
		timeout = time.Duration(rawTimeout) * time.Second
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureTLS {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true
	}
	if proxyRaw := extraString(cfg.Extra, "proxy_url"); proxyRaw != "" {
		switch strings.ToLower(proxyRaw) {
		case "direct", "none", "off":
			tr.Proxy = nil
		default:
			pu, pErr := neturl.Parse(proxyRaw)
			if pErr != nil || pu.Scheme == "" || pu.Host == "" {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "代理地址格式无效（%q），请填写完整地址如 http://127.0.0.1:7890 或填 direct 强制直连", proxyRaw)
			}
			tr.Proxy = http.ProxyURL(pu)
		}
	}

	minIntervalSec := extraFloatDefault(cfg.Extra, "min_interval_sec", defaultMinIntervalSec)
	if minIntervalSec < 1.0 {
		minIntervalSec = 1.0
	}
	maxUnlocksPerMin := extraIntDefault(cfg.Extra, "max_unlocks_per_min", defaultMaxUnlocksPerMin)

	instanceID := firstNonEmpty(cfg.ID, cfg.Name, "default")
	store := newStateStore(p.getStateDir(), instanceID)
	httpClient := &http.Client{Transport: tr, Timeout: timeout}
	cli := newDian115Client(
		baseURL,
		token,
		email,
		password,
		httpClient,
		store,
		time.Duration(minIntervalSec*float64(time.Second)),
		maxUnlocksPerMin,
	)

	signinMode := strings.ToLower(strings.TrimSpace(extraString(cfg.Extra, "signin_mode")))
	if signinMode != "lucky" {
		signinMode = "normal"
	}

	inst := &dian115Instance{
		BaseNonStorageInstance: vfsplugin.BaseNonStorageInstance{
			PluginKind: vfsplugin.Kind(pluginID),
			Name:       strings.TrimSpace(cfg.Name),
		},
		client:               cli,
		store:                store,
		autoUnlockPaid:       extraBoolDefault(cfg.Extra, "auto_unlock_paid", false),
		maxUnlockCostPerItem: extraIntDefault(cfg.Extra, "max_unlock_cost_per_item", 10),
		dailyPointBudget:     extraIntDefault(cfg.Extra, "daily_point_budget", 30),
		minPointsReserve:     extraIntDefault(cfg.Extra, "min_points_reserve", 50),
		includeOffline:       extraBoolDefault(cfg.Extra, "include_offline", true),
		signinMode:           signinMode,
		autoSignin:           extraBoolDefault(cfg.Extra, "auto_signin", false),
		knownShares:          make(map[int64]knownShareMeta),
		stopCh:               make(chan struct{}),
	}
	if inst.autoSignin {
		inst.startAutoSigninLoop()
	}
	return inst, nil
}

type dian115Instance struct {
	vfsplugin.BaseNonStorageInstance
	client               *dian115Client
	store                *stateStore
	autoUnlockPaid       bool
	maxUnlockCostPerItem int
	dailyPointBudget     int
	minPointsReserve     int
	includeOffline       bool
	signinMode           string
	autoSignin           bool

	knownMu     sync.RWMutex
	knownShares map[int64]knownShareMeta

	stopOnce sync.Once
	stopCh   chan struct{}
}

func (i *dian115Instance) Close() error {
	i.stopOnce.Do(func() {
		if i.stopCh != nil {
			close(i.stopCh)
		}
	})
	if i.client != nil && i.client.httpClient != nil {
		if tr, ok := i.client.httpClient.Transport.(*http.Transport); ok && tr != nil {
			tr.CloseIdleConnections()
		}
	}
	return nil
}

func (i *dian115Instance) startAutoSigninLoop() {
	go func() {
		// Stagger initial check by 15..75 seconds after startup.
		initDelay := time.Duration(15+rand.Intn(60)) * time.Second
		timer := time.NewTimer(initDelay)
		defer timer.Stop()
		for {
			select {
			case <-i.stopCh:
				return
			case <-timer.C:
				i.maybeAutoSignin()
				timer.Reset(30 * time.Minute)
			}
		}
	}()
}

func (i *dian115Instance) maybeAutoSignin() {
	now := i.client.now()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	localNow := now.In(loc)
	if localNow.Hour() < 8 {
		return
	}
	today := localNow.Format("2006-01-02")
	lastDate, _ := i.store.GetCheckinState()
	if lastDate == today {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	res, err := i.client.Signin(ctx, i.signinMode)
	if err != nil {
		return
	}
	i.store.SaveCheckinResult(today, res.Message)
}

func (i *dian115Instance) LoginCheck(ctx context.Context) error {
	_, err := i.client.GetMe(ctx)
	return err
}

func (i *dian115Instance) DiagnoseSource(ctx context.Context) (*vfsplugin.SourceDiagnoseResponse, error) {
	start := time.Now()
	var checks []vfsplugin.DiagnoseCheck

	pol, pErr := i.client.GetPolicy(ctx)
	if pErr != nil {
		checks = append(checks, vfsplugin.DiagnoseCheck{Name: "policy", OK: false, Message: pErr.Error()})
		return &vfsplugin.SourceDiagnoseResponse{
			OK:        false,
			LatencyMs: time.Since(start).Milliseconds(),
			Message:   fmt.Sprintf("颠影连通失败: %v", pErr),
			Checks:    checks,
		}, nil
	}
	turnstileDesc := "关闭"
	if pol.TurnstileEnabled {
		turnstileDesc = "已开启（需使用 Cookie 登录）"
	}
	checks = append(checks, vfsplugin.DiagnoseCheck{
		Name:    "policy",
		OK:      true,
		Message: "站点可达，Turnstile " + turnstileDesc,
	})

	me, mErr := i.client.GetMe(ctx)
	latency := time.Since(start).Milliseconds()
	if mErr != nil {
		checks = append(checks, vfsplugin.DiagnoseCheck{Name: "account", OK: false, Message: mErr.Error()})
		return &vfsplugin.SourceDiagnoseResponse{
			OK:        false,
			LatencyMs: latency,
			Message:   fmt.Sprintf("颠影账号验证失败: %v", mErr),
			Checks:    checks,
		}, nil
	}

	userLabel := firstNonEmpty(me.User.Nickname, me.User.Username, fmt.Sprintf("UID %d", me.User.ID))
	vipLabel := "普通用户"
	if me.User.VIP {
		vipLabel = "VIP"
	}
	checks = append(checks, vfsplugin.DiagnoseCheck{
		Name:    "account",
		OK:      true,
		Message: fmt.Sprintf("%s（%s · %s）· 积分 %d · 连续签到 %d 天 · 已解锁 %d 条", userLabel, vipLabel, i.client.authModeLabel(), me.User.Points, me.User.ConsecutiveSignin, me.UnlockCount),
	})

	todaySpent := i.store.TodaySpent(i.client.now())
	autoDesc := "自动积分解锁：关闭"
	if i.autoUnlockPaid {
		autoDesc = fmt.Sprintf("自动积分解锁：开启（单次上限 %d / 每日预算 %d / 保底 %d）", i.maxUnlockCostPerItem, i.dailyPointBudget, i.minPointsReserve)
	}
	checks = append(checks, vfsplugin.DiagnoseCheck{
		Name:    "budget",
		OK:      true,
		Message: fmt.Sprintf("%s · 今日已消耗 %d 积分 · 本地缓存 %d 条", autoDesc, todaySpent, i.store.UnlockedCount()),
	})

	return &vfsplugin.SourceDiagnoseResponse{
		OK:        true,
		LatencyMs: latency,
		Message:   fmt.Sprintf("颠影连接正常：%s，当前积分 %d", userLabel, me.User.Points),
		Checks:    checks,
	}, nil
}

func (i *dian115Instance) ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	switch strings.ToLower(strings.TrimSpace(actionID)) {
	case "checkin", "signin":
		mode := extraString(params, "mode")
		if mode == "" {
			mode = i.signinMode
		}
		res, err := i.client.Signin(ctx, mode)
		if err != nil {
			return nil, err
		}
		today := shanghaiDateKey(i.client.now())
		i.store.SaveCheckinResult(today, res.Message)

		pointsBalance := res.PointsBalance
		streak := res.ConsecutiveSignin
		if pointsBalance == 0 {
			if me, mErr := i.client.GetMe(ctx); mErr == nil && me != nil {
				pointsBalance = me.User.Points
				if streak == 0 {
					streak = me.User.ConsecutiveSignin
				}
			}
		}
		msg := res.Message
		if pointsBalance > 0 && !strings.Contains(msg, "当前积分") {
			msg = fmt.Sprintf("%s，当前积分 %d", msg, pointsBalance)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: msg,
			Data: map[string]any{
				"already_signed":     res.AlreadySigned,
				"points_delta":       res.PointsDelta,
				"points_balance":     pointsBalance,
				"consecutive_signin": streak,
				"mode":               mode,
				"date":               today,
			},
		}, nil

	case "account_info":
		me, err := i.client.GetMe(ctx)
		if err != nil {
			return nil, err
		}
		lastDate, lastRes := i.store.GetCheckinState()
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("当前积分 %d（连续签到 %d 天）", me.User.Points, me.User.ConsecutiveSignin),
			Data: map[string]any{
				"user_id":               me.User.ID,
				"username":              me.User.Username,
				"nickname":              me.User.Nickname,
				"points":                me.User.Points,
				"vip":                   me.User.VIP,
				"vip_until":             me.User.VIPUntil,
				"consecutive_signin":    me.User.ConsecutiveSignin,
				"unlock_count":          me.UnlockCount,
				"cached_unlocked_count": i.store.UnlockedCount(),
				"today_spent_points":    i.store.TodaySpent(i.client.now()),
				"daily_point_budget":    i.dailyPointBudget,
				"auto_unlock_paid":      i.autoUnlockPaid,
				"last_checkin_date":     lastDate,
				"last_checkin_result":   lastRes,
			},
		}, nil

	case "relogin":
		if err := i.client.relogin(ctx); err != nil {
			return nil, err
		}
		me, err := i.client.GetMe(ctx)
		if err != nil {
			return nil, err
		}
		userLabel := firstNonEmpty(me.User.Nickname, me.User.Username, fmt.Sprintf("UID %d", me.User.ID))
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("已重新登录颠影：%s（当前积分 %d）", userLabel, me.User.Points),
			Data: map[string]any{
				"user_id":   me.User.ID,
				"username":  me.User.Username,
				"nickname":  me.User.Nickname,
				"points":    me.User.Points,
				"auth_mode": i.client.authModeLabel(),
			},
		}, nil

	case "clear_unlock_cache":
		cleared := i.store.ClearUnlocked()
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("已清理 %d 条本地解锁缓存", cleared),
			Data:    map[string]any{"cleared": cleared},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的颠影动作: %s", actionID)
	}
}

func extraString(m map[string]any, key string) string {
	if len(m) == 0 {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func extraInt(m map[string]any, key string) int {
	return extraIntDefault(m, key, 0)
}

func extraIntDefault(m map[string]any, key string, def int) int {
	if len(m) == 0 {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		if parsed, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v))); err == nil {
			return parsed
		}
		return def
	}
}

func extraFloatDefault(m map[string]any, key string, def float64) float64 {
	if len(m) == 0 {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64); err == nil {
			return parsed
		}
		return def
	}
}

func extraBoolDefault(m map[string]any, key string, def bool) bool {
	if len(m) == 0 {
		return def
	}
	v, ok := m[key]
	if !ok || v == nil {
		return def
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		default:
			return def
		}
	case int:
		return b != 0
	case float64:
		return b != 0
	default:
		return def
	}
}

func main() {
	vfsplugin.ServeCLI(&Dian115Plugin{})
}
