package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const qrLoginTimeout = 3 * time.Minute

type qrAuthSession struct {
	id         string
	cancel     context.CancelFunc
	passwordCh chan string

	mu           sync.RWMutex
	status       string // pending | scanned | completed | expired | failed
	message      string
	qrcode       string
	needPassword bool
	token        string
	account      string
	expiresAt    time.Time
}

func (s *qrAuthSession) snapshot() (status, message, qrcode string, needPassword bool, token, account string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status, s.message, s.qrcode, s.needPassword, s.token, s.account
}

func (p *TGSourcePlugin) cleanupExpiredAuthSessionsLocked(now time.Time) {
	for id, sess := range p.authSessions {
		sess.mu.RLock()
		exp := sess.expiresAt
		st := sess.status
		sess.mu.RUnlock()
		if now.After(exp) && st != "completed" {
			if sess.cancel != nil {
				sess.cancel()
			}
			delete(p.authSessions, id)
		} else if now.After(exp.Add(5 * time.Minute)) {
			delete(p.authSessions, id)
		}
	}
}

func (p *TGSourcePlugin) StartAuthFlow(ctx context.Context, flowID string, params map[string]any) (*vfsplugin.AuthStartResponse, error) {
	if strings.TrimSpace(flowID) != "qr_login" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "不支持的认证流程: %s", flowID)
	}
	apiID := extraInt(params, "api_id")
	apiHash := extraString(params, "api_hash")
	proxyURL := extraString(params, "proxy_url")
	initial2FA := extraString(params, "two_factor_password")

	if apiID <= 0 || apiHash == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "请先填写 Telegram API ID 和 API Hash（在 https://my.telegram.org/apps 申请）")
	}

	store := &session.StorageMemory{}
	dispatcher := tg.NewUpdateDispatcher()
	loggedIn := qrlogin.OnLoginToken(dispatcher)

	client, err := newGotdClient(apiID, apiHash, store, proxyURL, &dispatcher)
	if err != nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", err)
	}

	sessID := newRandomHex(12)
	runCtx, cancel := context.WithTimeout(context.Background(), qrLoginTimeout)
	sess := &qrAuthSession{
		id:         sessID,
		cancel:     cancel,
		passwordCh: make(chan string, 1),
		status:     "pending",
		message:    "正在连接 Telegram 服务器生成登录二维码...",
		expiresAt:  time.Now().Add(qrLoginTimeout),
	}

	p.authMu.Lock()
	if p.authSessions == nil {
		p.authSessions = make(map[string]*qrAuthSession)
	}
	p.cleanupExpiredAuthSessionsLocked(time.Now())
	p.authSessions[sessID] = sess
	p.authMu.Unlock()

	firstQRCh := make(chan string, 1)
	firstErrCh := make(chan error, 1)
	var firstSent sync.Once

	go func() {
		defer cancel()
		runErr := client.Run(runCtx, func(cctx context.Context) error {
			qr := qrlogin.NewQR(client.API(), apiID, apiHash, qrlogin.Options{
				Migrate: client.MigrateTo,
				Password: func(pctx context.Context) (string, error) {
					if initial2FA != "" {
						return initial2FA, nil
					}
					sess.mu.Lock()
					sess.status = "scanned"
					sess.needPassword = true
					sess.message = "已扫码，该账号已开启两步验证（2FA），请输入云端密码"
					sess.mu.Unlock()
					select {
					case pwd := <-sess.passwordCh:
						sess.mu.Lock()
						sess.needPassword = false
						sess.message = "正在验证两步验证密码..."
						sess.mu.Unlock()
						return pwd, nil
					case <-pctx.Done():
						return "", pctx.Err()
					}
				},
			})

			_, authErr := qr.Auth(cctx, loggedIn, func(_ context.Context, token qrlogin.Token) error {
				qrURL := token.URL()
				sess.mu.Lock()
				sess.qrcode = qrURL
				if !sess.needPassword {
					sess.status = "pending"
					sess.message = "请打开手机 Telegram → 设置 → 设备 → 关联桌面设备 扫描二维码"
				}
				sess.mu.Unlock()
				firstSent.Do(func() {
					firstQRCh <- qrURL
				})
				return nil
			})
			if authErr != nil {
				return authErr
			}

			accountName := ""
			if self, selfErr := client.Self(cctx); selfErr == nil && self != nil {
				if self.Username != "" {
					accountName = "@" + self.Username
				} else {
					accountName = strings.TrimSpace(self.FirstName + " " + self.LastName)
				}
			}

			rawBytes, dumpErr := store.Bytes(nil)
			if dumpErr != nil || len(rawBytes) == 0 {
				return fmt.Errorf("导出 Telegram 会话失败: %v", dumpErr)
			}

			sess.mu.Lock()
			sess.status = "completed"
			sess.needPassword = false
			sess.token = encodeSessionToken(rawBytes)
			sess.account = accountName
			if accountName != "" {
				sess.message = fmt.Sprintf("Telegram 登录成功（%s）", accountName)
			} else {
				sess.message = "Telegram 登录成功"
			}
			sess.mu.Unlock()
			return nil
		})

		if runErr != nil {
			firstSent.Do(func() {
				firstErrCh <- runErr
			})
			sess.mu.Lock()
			if sess.status != "completed" {
				sess.needPassword = false
				switch {
				case errors.Is(runErr, context.DeadlineExceeded):
					sess.status = "expired"
					sess.message = "二维码登录已超时，请点击重试"
				case tgerr.Is(runErr, "PASSWORD_HASH_INVALID"):
					sess.status = "failed"
					sess.message = "两步验证（2FA）密码错误，请重试"
				default:
					sess.status = "failed"
					sess.message = fmt.Sprintf("Telegram 登录失败: %v", runErr)
				}
			}
			sess.mu.Unlock()
		}
	}()

	initTimer := time.NewTimer(25 * time.Second)
	defer initTimer.Stop()

	select {
	case qrURL := <-firstQRCh:
		return &vfsplugin.AuthStartResponse{
			SessionID: sessID,
			Status:    "pending",
			QRCodeURL: qrURL,
			Message:   "请打开手机 Telegram → 设置 → 设备 → 关联桌面设备 扫描二维码",
			Result: map[string]any{
				"qrcode": qrURL,
			},
		}, nil
	case initErr := <-firstErrCh:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "初始化 Telegram 登录失败: %v", initErr)
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-initTimer.C:
		cancel()
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "连接 Telegram 超时（25s），请检查 HTTP/SOCKS5 代理是否可用")
	}
}

func (p *TGSourcePlugin) PollAuthFlow(_ context.Context, flowID, sessionID string) (*vfsplugin.AuthStatusResponse, error) {
	if strings.TrimSpace(flowID) != "qr_login" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "不支持的认证流程: %s", flowID)
	}
	p.authMu.Lock()
	sess := p.authSessions[strings.TrimSpace(sessionID)]
	p.authMu.Unlock()
	if sess == nil {
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "expired",
			Message:   "认证会话不存在或已过期，请重新扫码",
		}, nil
	}

	status, message, qrURL, needPassword, token, account := sess.snapshot()
	res := map[string]any{}
	if qrURL != "" && status == "pending" {
		res["qrcode"] = qrURL
	}
	if needPassword {
		res["need_password"] = true
	}
	if status == "completed" {
		res["token"] = token
		if account != "" {
			res["account"] = account
		}
	}
	return &vfsplugin.AuthStatusResponse{
		SessionID: sessionID,
		Status:    status,
		Message:   message,
		Result:    res,
	}, nil
}

func (p *TGSourcePlugin) ExecutePluginAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	switch strings.TrimSpace(actionID) {
	case "submit_2fa":
		sessID := extraString(params, "session_id")
		pwd := extraString(params, "password")
		if sessID == "" || pwd == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "session_id 与两步验证密码均不能为空")
		}
		p.authMu.Lock()
		sess := p.authSessions[sessID]
		p.authMu.Unlock()
		if sess == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "登录会话不存在或已过期")
		}
		select {
		case sess.passwordCh <- pwd:
			return &vfsplugin.ActionResponse{OK: true, Message: "已提交两步验证密码，等待确认"}, nil
		default:
			return &vfsplugin.ActionResponse{OK: true, Message: "两步验证密码已提交"}, nil
		}

	case "list_channels":
		apiID := extraInt(params, "api_id")
		apiHash := extraString(params, "api_hash")
		token := extraString(params, "token")
		proxyURL := extraString(params, "proxy_url")
		if apiID <= 0 || apiHash == "" || token == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "请先填写 API ID、API Hash 并完成 Telegram 扫码登录")
		}
		mgr, err := newMTProtoManager(apiID, apiHash, token, proxyURL, 30*time.Second)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", err)
		}
		defer mgr.Close()
		channels, err := mgr.ListJoinedChannels(ctx)
		if err != nil {
			return nil, formatListChannelsError(err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("共发现 %d 个已加入的频道/群组", len(channels)),
			Data:    map[string]any{"channels": channels},
		}, nil

	case "history_status":
		st, err := p.getHistoryStore()
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "打开历史索引库失败: %v", err)
		}
		if st == nil {
			return &vfsplugin.ActionResponse{
				OK:      true,
				Message: "插件未配置持久化目录，本地历史索引库未开启",
				Data:    map[string]any{"enabled": false},
			}, nil
		}
		stats, err := st.Stats(ctx, nil)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "读取历史索引状态失败: %v", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("本地历史库共收录 %d 条网盘资源（覆盖 %d 个频道）", stats.TotalItems, stats.TotalChannels),
			Data: map[string]any{
				"enabled": true,
				"stats":   stats,
			},
		}, nil

	case "clear_history":
		st, err := p.getHistoryStore()
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "打开历史索引库失败: %v", err)
		}
		if st == nil {
			return &vfsplugin.ActionResponse{OK: true, Message: "本地历史索引库未开启"}, nil
		}
		removed, err := st.Clear(ctx, nil)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "清空历史索引失败: %v", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("已清空 %d 条本地历史索引记录", removed),
			Data:    map[string]any{"removed": removed},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "未知插件动作: %s", actionID)
	}
}

func (i *tgInstance) ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	switch strings.TrimSpace(actionID) {
	case "list_channels":
		if i.mtproto == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "当前实例未配置 Telegram 登录会话（需填写 API ID / API Hash 并扫码登录）")
		}
		channels, err := i.mtproto.ListJoinedChannels(ctx)
		if err != nil {
			return nil, formatListChannelsError(err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("共发现 %d 个已加入的频道/群组", len(channels)),
			Data:    map[string]any{"channels": channels},
		}, nil

	case "history_status":
		rtSnap := i.realtime.Snapshot()
		if i.history == nil {
			return &vfsplugin.ActionResponse{
				OK:      true,
				Message: "当前实例未启用本地历史索引库（可在实例配置中打开「启用本地历史索引库」）",
				Data: map[string]any{
					"enabled":  false,
					"backfill": i.backfill.Snapshot(),
					"realtime": rtSnap,
				},
			}, nil
		}
		stats, err := i.history.Stats(ctx, nil)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "读取历史索引状态失败: %v", err)
		}
		prog := i.backfill.Snapshot()
		msg := fmt.Sprintf("本地历史库共 %d 条资源（%d 个频道）", stats.TotalItems, stats.TotalChannels)
		if prog.Running {
			msg = fmt.Sprintf("回溯进行中（%d/%d 频道 · 已翻 %d 页 · 新增 %d 条）· 历史库总计 %d 条",
				prog.CompletedChannels, prog.TotalChannels, prog.PagesFetched, prog.ItemsIndexed, stats.TotalItems)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: msg,
			Data: map[string]any{
				"enabled":                true,
				"default_backfill_pages": i.historyBackfillPages,
				"configured_channels":    len(i.targets),
				"stats":                  stats,
				"backfill":               prog,
				"realtime":               rtSnap,
			},
		}, nil

	case "realtime_status":
		snap := i.realtime.Snapshot()
		msg := "实时监听未开启（需配置 Telegram 登录会话并开启「MTProto 秒级实时监听」）"
		if snap.Enabled {
			msg = fmt.Sprintf("实时监听状态：%s · 追踪 %d 个频道 · 已捕获 %d 条资源（%d 条消息）",
				snap.State, snap.TrackedChannels, snap.CapturedItems, snap.CapturedMessages)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: msg,
			Data: map[string]any{
				"realtime": snap,
			},
		}, nil

	case "start_backfill", "backfill_history":
		if i.history == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "当前实例未启用本地历史索引库，请先开启「启用本地历史索引库」并保存")
		}
		maxPages := extraInt(params, "max_pages")
		reset := extraBool(params, "reset", false)
		prog, started, err := i.startHistoryBackfill(maxPages, reset)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%v", err)
		}
		msg := fmt.Sprintf("已启动后台历史回溯（共 %d 个频道，每频道最多 %d 页）", prog.TotalChannels, prog.MaxPagesPerChannel)
		if !started {
			msg = fmt.Sprintf("已有回溯任务正在运行（当前进度 %d/%d 频道，已新增 %d 条）", prog.CompletedChannels, prog.TotalChannels, prog.ItemsIndexed)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: msg,
			Data: map[string]any{
				"started":  started,
				"backfill": prog,
			},
		}, nil

	case "stop_backfill":
		wasRunning := i.backfill.Stop()
		msg := "当前没有正在运行的回溯任务"
		if wasRunning {
			msg = "已发送停止信号，历史回溯将在当前页完成后终止"
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: msg,
			Data: map[string]any{
				"stopped":  wasRunning,
				"backfill": i.backfill.Snapshot(),
			},
		}, nil

	case "clear_history":
		if i.history == nil {
			return &vfsplugin.ActionResponse{OK: true, Message: "当前实例未启用本地历史索引库"}, nil
		}
		i.backfill.StopAndWait(2 * time.Second)
		scopeAll := extraBool(params, "all", false)
		var keys []string
		if !scopeAll {
			keys = i.channelKeys()
		}
		removed, err := i.history.Clear(ctx, keys)
		if err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "清空本地历史索引失败: %v", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("已清空 %d 条本地历史索引记录并重置回溯游标", removed),
			Data: map[string]any{
				"removed": removed,
			},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "未知实例动作: %s", actionID)
	}
}

func formatListChannelsError(err error) error {
	if isMTProtoServer5xx(err) {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "拉取已加入频道失败（Telegram 服务端 500 瞬时故障，已自动重试并降级分页仍未恢复，请稍后重试）: %v", err)
	}
	return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "拉取已加入频道失败: %v", err)
}

func newRandomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
