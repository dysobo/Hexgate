package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115open"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	defaultOpen115QRClientID   = "100195135"
	authSessionRetentionWindow = 15 * time.Minute
)

var (
	shareTransferShareCodeRE        = regexp.MustCompile(`(?i)(?:115(?:cdn)?\.com/)?s/([a-z0-9]+)`)
	shareTransferQueryCodeRE        = regexp.MustCompile(`(?i)(?:password|pwd|receive_code)=([a-z0-9]+)`)
	shareTransferFragmentCodeRE     = regexp.MustCompile(`(?i)#([a-z0-9]{4,})(?:\s|$)`)
	shareTransferLabeledCodeRE      = regexp.MustCompile(`(?i)(?:访问(?:码|密码)|提取码|密码)\s*[:：]?\s*([a-z0-9]+)`)
	shareTransferReceiveCodeValueRE = regexp.MustCompile(`(?i)^[a-z0-9]+$`)

	debugMode115 atomic.Bool
)

type authFlowSession struct {
	flowID           string
	createdAt        time.Time
	autoComplete     bool
	app              sdkdriver.LoginApp
	qrSession        *sdkdriver.QRCodeSession
	openClientID     string
	openUID          string
	openCodeVerifier string
	oauthURL         string
}

func (p *Plugin115) saveAuthSession(sessionID string, sess *authFlowSession) {
	p.authMu.Lock()
	defer p.authMu.Unlock()
	if p.authSessions == nil {
		p.authSessions = make(map[string]*authFlowSession)
	}
	now := time.Now()
	for k, existing := range p.authSessions {
		if existing == nil || now.Sub(existing.createdAt) > authSessionRetentionWindow {
			delete(p.authSessions, k)
		}
	}
	p.authSessions[sessionID] = sess
}

func (p *Plugin115) loadAuthSession(sessionID string) *authFlowSession {
	p.authMu.Lock()
	defer p.authMu.Unlock()
	if p.authSessions == nil {
		return nil
	}
	sess := p.authSessions[sessionID]
	if sess == nil {
		return nil
	}
	if time.Since(sess.createdAt) > authSessionRetentionWindow {
		delete(p.authSessions, sessionID)
		return nil
	}
	return sess
}

func (p *Plugin115) StartAuthFlow(ctx context.Context, flowID string, params map[string]any) (*vfsplugin.AuthStartResponse, error) {
	flowID = strings.TrimSpace(flowID)
	switch flowID {
	case "cookie_qrcode":
		session, err := sdkdriver.Default().QRCodeStart()
		if err != nil {
			return nil, map115Error("qrcode start", err)
		}
		autoComplete := true
		if raw, exists := params["auto_complete"]; exists {
			if b, ok := raw.(bool); ok {
				autoComplete = b
			}
		}
		app := sdkdriver.LoginApp(paramString(params, "app"))
		if app == "" {
			app = sdkdriver.LoginAppWeb
		}
		p.saveAuthSession(session.UID, &authFlowSession{
			flowID:       flowID,
			createdAt:    time.Now(),
			autoComplete: autoComplete,
			app:          app,
			qrSession:    session,
		})
		qrURL := fmt.Sprintf("https://qrcodeapi.115.com/api/1.0/mac/1.0/qrcode?uid=%s", neturl.QueryEscape(session.UID))
		return &vfsplugin.AuthStartResponse{
			SessionID: session.UID,
			Status:    "pending",
			QRCodeURL: qrURL,
			Message:   "请使用 115 手机 App 扫描二维码",
			Result: map[string]any{
				"sign":   session.Sign,
				"time":   session.Time,
				"uid":    session.UID,
				"qrcode": session.QRCodeContent,
			},
		}, nil

	case "open_qrcode":
		clientID := paramString(params, "client_id")
		if clientID == "" {
			clientID = defaultOpen115QRClientID
		}
		d := p115open.NewDriver115Open(clientID, "", "")
		resp, err := d.AuthDeviceCode(ctx)
		if err != nil {
			return nil, map115Error("open115 qrcode start", err)
		}
		p.saveAuthSession(resp.Data.UID, &authFlowSession{
			flowID:           flowID,
			createdAt:        time.Now(),
			openClientID:     clientID,
			openUID:          resp.Data.UID,
			openCodeVerifier: resp.CodeVerifier,
		})
		return &vfsplugin.AuthStartResponse{
			SessionID: resp.Data.UID,
			Status:    "pending",
			QRCodeURL: resp.Data.QRCode,
			Message:   "请使用 115 手机 App 扫描二维码进行开放平台授权",
			Result: map[string]any{
				"uid":           resp.Data.UID,
				"time":          resp.Data.Time,
				"qrcode":        resp.Data.QRCode,
				"sign":          resp.Data.Sign,
				"code_verifier": resp.CodeVerifier,
			},
		}, nil

	case "open_oauth":
		clientID := paramString(params, "client_id")
		redirectURI := paramString(params, "redirect_uri")
		if clientID == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "未配置 client_id")
		}
		if code := paramString(params, "code"); code != "" {
			clientSecret := paramString(params, "client_secret")
			if clientSecret == "" {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "未配置 client_secret")
			}
			d := p115open.NewDriver115Open(clientID, "", "")
			tokenResp, err := d.AuthCodeToToken(ctx, clientID, clientSecret, code, redirectURI)
			if err != nil {
				return nil, map115Error("open115 oauth code to token", err)
			}
			return &vfsplugin.AuthStartResponse{
				SessionID: fmt.Sprintf("oauth-%d", time.Now().UnixNano()),
				Status:    "completed",
				Message:   "115 开放平台 OAuth 授权成功",
				Result: map[string]any{
					"access_token":  tokenResp.Data.AccessToken,
					"refresh_token": tokenResp.Data.RefreshToken,
				},
			}, nil
		}
		state := paramString(params, "state")
		if state == "" {
			state = fmt.Sprintf("%d", time.Now().UnixNano())
		}
		d := p115open.NewDriver115Open(clientID, "", "")
		authURL := d.GetAuthorizeURL(clientID, redirectURI, state)
		p.saveAuthSession(state, &authFlowSession{
			flowID:       flowID,
			createdAt:    time.Now(),
			openClientID: clientID,
			oauthURL:     authURL,
		})
		return &vfsplugin.AuthStartResponse{
			SessionID: state,
			Status:    "pending",
			AuthURL:   authURL,
			Message:   "请在浏览器打开授权链接完成授权",
			Result: map[string]any{
				"authorize_url": authURL,
				"redirect_uri":  redirectURI,
				"state_param":   state,
			},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "unsupported auth flow: %s", flowID)
	}
}

func (p *Plugin115) PollAuthFlow(ctx context.Context, flowID, sessionID string) (*vfsplugin.AuthStatusResponse, error) {
	flowID = strings.TrimSpace(flowID)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "session_id is required")
	}
	sess := p.loadAuthSession(sessionID)

	switch flowID {
	case "cookie_qrcode":
		if sess == nil || sess.qrSession == nil {
			return &vfsplugin.AuthStatusResponse{SessionID: sessionID, Status: "expired", Message: "二维码会话不存在或已过期"}, nil
		}
		st, err := sdkdriver.Default().QRCodeStatus(sess.qrSession)
		if err != nil {
			return nil, map115Error("qrcode status", err)
		}
		switch {
		case st.IsWaiting():
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "pending",
				Message:   "等待扫码",
				Result:    map[string]any{"raw_status": st.Status},
			}, nil
		case st.IsScanned():
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "scanned",
				Message:   "已扫码，请在手机确认登录",
				Result:    map[string]any{"raw_status": st.Status},
			}, nil
		case st.IsExpired() || st.IsCanceled():
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "expired",
				Message:   "二维码已失效或取消",
				Result:    map[string]any{"raw_status": st.Status},
			}, nil
		case st.IsAllowed():
			if !sess.autoComplete {
				return &vfsplugin.AuthStatusResponse{
					SessionID: sessionID,
					Status:    "completed",
					Message:   "已确认授权",
					Result:    map[string]any{"raw_status": st.Status},
				}, nil
			}
			app := sess.app
			if app == "" {
				app = sdkdriver.LoginAppWeb
			}
			cred, err := sdkdriver.Default().QRCodeLoginWithApp(sess.qrSession, app)
			if err != nil {
				return nil, map115Error("qrcode login", err)
			}
			cookieStr := fmt.Sprintf("UID=%s; CID=%s; SEID=%s; KID=%s", cred.UID, cred.CID, cred.SEID, cred.KID)
			accountName := resolveCookieAccountName(cookieStr, "")
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "completed",
				Message:   "扫码登录成功",
				Result: map[string]any{
					"raw_status":   st.Status,
					"cookie":       cookieStr,
					"token":        cookieStr,
					"cookie_parts": map[string]string{"UID": cred.UID, "CID": cred.CID, "SEID": cred.SEID, "KID": cred.KID},
					"user_name":    accountName,
					"account_name": accountName,
				},
			}, nil
		default:
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "pending",
				Result:    map[string]any{"raw_status": st.Status},
			}, nil
		}

	case "open_qrcode":
		if sess == nil || sess.openUID == "" || sess.openCodeVerifier == "" {
			return &vfsplugin.AuthStatusResponse{SessionID: sessionID, Status: "expired", Message: "扫码会话不存在或已过期"}, nil
		}
		d := p115open.NewDriver115Open(sess.openClientID, "", "")
		res, err := d.CodeToToken(ctx, sess.openUID, sess.openCodeVerifier)
		if err != nil {
			return nil, map115Error("open115 code to token", err)
		}
		if res.Data.AccessToken != "" {
			p.authMu.Lock()
			delete(p.authSessions, sessionID)
			p.authMu.Unlock()
			return &vfsplugin.AuthStatusResponse{
				SessionID: sessionID,
				Status:    "completed",
				Message:   "115 开放平台授权成功",
				Result: map[string]any{
					"access_token":  res.Data.AccessToken,
					"refresh_token": res.Data.RefreshToken,
					"expires_in":    res.Data.ExpiresIn,
					"open_id":       res.Data.OpenID,
				},
			}, nil
		}
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "pending",
			Message:   res.GetMsg(),
		}, nil

	case "open_oauth":
		return &vfsplugin.AuthStatusResponse{
			SessionID: sessionID,
			Status:    "pending",
			Message:   "等待 OAuth 回调提交授权码",
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "unsupported auth flow: %s", flowID)
	}
}

func (p *Plugin115) ExecutePluginAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	switch strings.TrimSpace(actionID) {
	case "cookie_qrcode_status":
		uid := paramString(params, "uid")
		sign := paramString(params, "sign")
		timeVal := paramInt64(params, "time")
		if uid == "" || sign == "" || timeVal <= 0 {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少参数")
		}
		st, err := sdkdriver.Default().QRCodeStatus(&sdkdriver.QRCodeSession{UID: uid, Sign: sign, Time: timeVal})
		if err != nil {
			return nil, map115Error("qrcode status", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"status": st.Status},
		}, nil

	case "cookie_qrcode_result":
		uid := paramString(params, "uid")
		if uid == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少 uid")
		}
		app := sdkdriver.LoginApp(paramString(params, "app"))
		if app == "" {
			app = sdkdriver.LoginAppWeb
		}
		cred, err := sdkdriver.Default().QRCodeLoginWithApp(&sdkdriver.QRCodeSession{UID: uid}, app)
		if err != nil {
			return nil, map115Error("qrcode login", err)
		}
		cookieStr := fmt.Sprintf("UID=%s; CID=%s; SEID=%s; KID=%s", cred.UID, cred.CID, cred.SEID, cred.KID)
		accountName := resolveCookieAccountName(cookieStr, paramString(params, "display_name"))
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("扫码登录成功 (app=%s)", app),
			Data: map[string]any{
				"cookie_str":   cookieStr,
				"cookie":       map[string]string{"UID": cred.UID, "CID": cred.CID, "SEID": cred.SEID, "KID": cred.KID},
				"user_name":    accountName,
				"account_name": accountName,
			},
		}, nil

	case "cookie_account_info":
		cookieStr := paramString(params, "cookie")
		if cookieStr == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少 Cookie")
		}
		accountName := paramString(params, "account_name")
		d := &p115.Driver115{}
		d.SetAccountName(accountName)
		d.InitClients(cookieStr)
		defer d.Close()
		info, err := d.GetAccountInfo(ctx)
		if err != nil {
			return nil, map115Error("get account info", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: "获取账号信息成功",
			Data:    nativeAccountInfoData(info),
		}, nil

	case "open_qrcode_status":
		uid := paramString(params, "uid")
		codeVerifier := paramString(params, "code_verifier")
		if uid == "" || codeVerifier == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少参数 uid/code_verifier")
		}
		clientID := paramString(params, "client_id")
		if clientID == "" {
			clientID = defaultOpen115QRClientID
		}
		d := p115open.NewDriver115Open(clientID, "", "")
		result, err := d.CodeToToken(ctx, uid, codeVerifier)
		if err != nil {
			return nil, map115Error("open115 code to token", err)
		}
		if result.Data.AccessToken != "" {
			return &vfsplugin.ActionResponse{
				OK:      true,
				Message: "success",
				Data: map[string]any{
					"status":        "success",
					"access_token":  result.Data.AccessToken,
					"refresh_token": result.Data.RefreshToken,
					"expires_in":    result.Data.ExpiresIn,
					"open_id":       result.Data.OpenID,
				},
			}, nil
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: result.GetMsg(),
			Data: map[string]any{
				"status":  "pending",
				"message": result.GetMsg(),
			},
		}, nil

	case "open_account_info":
		refreshToken := paramString(params, "refresh_token")
		if refreshToken == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少 refresh_token")
		}
		clientID := paramString(params, "client_id")
		if clientID == "" {
			clientID = defaultOpen115QRClientID
		}
		d := p115open.NewDriver115OpenWithExpiry(
			clientID,
			refreshToken,
			paramString(params, "access_token"),
			paramInt64(params, "expires_in"),
			paramInt64(params, "token_obtained_at"),
		)
		d.SetAccountName(paramString(params, "account_name"))
		info, err := d.GetAccountInfo(ctx)
		if err != nil {
			return nil, map115Error("open115 account info", err)
		}
		data := openAccountInfoData(d, info)
		return &vfsplugin.ActionResponse{OK: true, Message: "获取 115 开放平台账号信息成功", Data: data}, nil

	case "open_authorize_url":
		clientID := paramString(params, "client_id")
		if clientID == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "未配置 client_id")
		}
		redirectURI := paramString(params, "redirect_uri")
		state := paramString(params, "state")
		if state == "" {
			state = fmt.Sprintf("%d", time.Now().UnixNano())
		}
		d := p115open.NewDriver115Open(clientID, "", "")
		authURL := d.GetAuthorizeURL(clientID, redirectURI, state)
		return &vfsplugin.ActionResponse{
			OK: true,
			Data: map[string]any{
				"authorize_url": authURL,
				"redirect_uri":  redirectURI,
				"state_param":   state,
			},
		}, nil

	case "open_callback":
		clientID := paramString(params, "client_id")
		clientSecret := paramString(params, "client_secret")
		code := paramString(params, "code")
		redirectURI := paramString(params, "redirect_uri")
		if clientID == "" || clientSecret == "" || code == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "缺少 client_id / client_secret / code")
		}
		d := p115open.NewDriver115Open(clientID, "", "")
		tokenResp, err := d.AuthCodeToToken(ctx, clientID, clientSecret, code, redirectURI)
		if err != nil {
			return nil, map115Error("open115 oauth token exchange", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: "授权成功",
			Data: map[string]any{
				"access_token":  tokenResp.Data.AccessToken,
				"refresh_token": tokenResp.Data.RefreshToken,
			},
		}, nil

	case "budget_snapshots":
		filter := paramString(params, "account_name")
		snapshots := p115.ListAccountBudgetSnapshots()
		if filter != "" {
			resolvedFilter := p115.ResolveAccountQuotaKey(filter)
			filtered := make([]p115.BudgetSnapshot, 0, len(snapshots))
			for _, s := range snapshots {
				if strings.EqualFold(s.AccountName, filter) ||
					strings.EqualFold(s.AccountName, resolvedFilter) ||
					(s.UID != "" && strings.EqualFold(s.UID, filter)) {
					filtered = append(filtered, s)
				}
			}
			snapshots = filtered
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"accounts": snapshots},
		}, nil

	case "set_daily_budget":
		budget := paramInt(params, "daily_budget")
		for _, name := range paramStringSlice(params, "account_names") {
			p115.SetAccountDailyBudget(name, budget)
		}
		if single := paramString(params, "account_name"); single != "" {
			p115.SetAccountDailyBudget(single, budget)
		}
		return &vfsplugin.ActionResponse{OK: true, Message: "updated"}, nil

	case "debug_mode":
		if raw, exists := params["enabled"]; exists {
			if enabled, ok := raw.(bool); ok {
				debugMode115.Store(enabled)
			}
		}
		enabled := debugMode115.Load()
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"enabled": enabled},
		}, nil

	case "sync_binding_generation":
		return p.handleSyncBindingGenerationAction(params)

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "unsupported plugin action: %s", actionID)
	}
}

func (i *instance115) ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	if i.driver == nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "115 driver uninitialized")
	}
	switch strings.TrimSpace(actionID) {
	case "signin":
		res, err := i.driver.SignIn(ctx)
		if err != nil {
			return nil, map115Error("115 signin", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      res.Success,
			Message: res.Msg,
			Data: map[string]any{
				"name":    i.AccountName(),
				"success": res.Success,
				"points":  res.Points,
				"msg":     res.Msg,
			},
		}, nil

	case "account_info":
		info, err := i.driver.GetAccountInfo(ctx)
		if err != nil {
			return nil, map115Error("get account info", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: "获取账号信息成功",
			Data:    nativeAccountInfoData(info),
		}, nil

	case "share_list":
		link := paramString(params, "link")
		shareCode := paramString(params, "share_code")
		receiveCode := paramString(params, "receive_code")
		if shareCode == "" || receiveCode == "" {
			parsedShare, parsedRecv, err := parse115ShareLinkWithFallback(link, shareCode, receiveCode)
			if err != nil {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%s", err.Error())
			}
			shareCode, receiveCode = parsedShare, parsedRecv
		}
		maxDepth := paramInt(params, "max_depth")
		if maxDepth <= 0 {
			maxDepth = 4
		}
		if maxDepth > 8 {
			maxDepth = 8
		}
		files, title, err := list115ShareFilesRecursive(ctx, i.driver, shareCode, receiveCode, maxDepth)
		if err != nil {
			return nil, map115ShareError("share list", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("读取到 %d 个分享条目", len(files)),
			Data: map[string]any{
				"share_code":   shareCode,
				"receive_code": receiveCode,
				"share_title":  title,
				"files":        files,
			},
		}, nil

	case "share_transfer":
		link := paramString(params, "link")
		shareCode := paramString(params, "share_code")
		receiveCode := paramString(params, "receive_code")
		if shareCode == "" || receiveCode == "" {
			parsedShare, parsedRecv, err := parse115ShareLinkWithFallback(link, shareCode, receiveCode)
			if err != nil {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "%s", err.Error())
			}
			shareCode, receiveCode = parsedShare, parsedRecv
		}
		savePath := clean115Path(paramString(params, "save_path"))
		dstDir, err := ensure115Dir(ctx, i.driver, savePath)
		if err != nil {
			return nil, map115Error("prepare save dir", err)
		}
		requestedIDs := paramStringSlice(params, "file_ids")
		requestedNames := paramStringSlice(params, "file_names")
		var (
			snap    *sdkdriver.ShareSnapResp
			fileIDs []string
		)
		if len(requestedIDs) > 0 {
			fileIDs = requestedIDs
			if len(requestedNames) == 0 {
				snap, _ = getRootShareSnap(i.driver, shareCode, receiveCode)
			}
		} else {
			snap, fileIDs, err = getRootShareSnapWithRetry(ctx, i.driver, shareCode, receiveCode)
			if err != nil {
				return nil, map115ShareError("get share snap", err)
			}
			if len(fileIDs) == 0 {
				snapCount := 0
				if snap != nil {
					snapCount = len(snap.Data.List)
				}
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "分享链接中没有可转存的文件（快照条目 %d 个，但没有解析到文件 ID）", snapCount)
			}
		}
		receiveResp, err := i.driver.ShareReceive(ctx, shareCode, receiveCode, dstDir.ID, fileIDs...)
		alreadyReceived := false
		var receivedIDs []string
		if err != nil && isShareAlreadyReceived(err) {
			alreadyReceived = true
		} else if err != nil {
			return nil, map115ShareError("share receive", err)
		}
		if receiveResp != nil {
			receivedIDs = receiveResp.Data.FileIDs
			if len(receivedIDs) == 0 && receiveResp.Data.FileID != "" {
				receivedIDs = []string{receiveResp.Data.FileID}
			}
		}
		topLevel := resolveShareTransferTopLevel(ctx, i.driver, shareCode, receiveCode, snap, requestedIDs, requestedNames)
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: "分享转存完成",
			Data: map[string]any{
				"share_code":        shareCode,
				"receive_code":      receiveCode,
				"save_path":         savePath,
				"dst_dir_id":        dstDir.ID,
				"received_file_ids": receivedIDs,
				"already_received":  alreadyReceived,
				"requested_files":   len(fileIDs),
				"top_level":         topLevel,
			},
		}, nil

	case "rapid_upload":
		dirID := paramString(params, "dir_id")
		if dirID == "" {
			dirID = "0"
		}
		if localPath := paramString(params, "local_path"); localPath != "" {
			res, ok, err := i.driver.TryRapidUpload(ctx, dirID, localPath)
			if err != nil {
				return nil, map115Error("rapid upload local", err)
			}
			data := map[string]any{"rapid": ok}
			if res != nil {
				data["file_id"] = res.FileID
				data["file_name"] = res.FileName
				data["file_size"] = res.FileSize
				data["pick_code"] = res.PickCode
				data["sha1"] = res.Sha1
			}
			return &vfsplugin.ActionResponse{OK: ok, Data: data}, nil
		}
		fileName := paramString(params, "file_name")
		fileSize := paramInt64(params, "file_size")
		sha1Val := strings.ToUpper(paramString(params, "sha1"))
		signKey := paramString(params, "sign_key")
		signVal := paramString(params, "sign_val")
		if fileName == "" || fileSize <= 0 || sha1Val == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "rapid_upload requires file_name, file_size, and sha1")
		}
		file, err := i.driver.RapidUploadBySHA1(ctx, dirID, fileName, fileSize, sha1Val, signKey, signVal)
		if err != nil {
			var rangeErr *sdkdriver.RapidUploadRangeRequiredError
			if errors.As(err, &rangeErr) && rangeErr != nil {
				return &vfsplugin.ActionResponse{
					OK:      false,
					Message: rangeErr.Error(),
					Data: map[string]any{
						"range_required": true,
						"sign_key":       rangeErr.SignKey,
						"sign_check":     rangeErr.SignCheck,
					},
				}, nil
			}
			return nil, map115Error("rapid upload sha1", err)
		}
		return &vfsplugin.ActionResponse{
			OK: true,
			Data: map[string]any{
				"rapid": true,
				"file":  toPluginEntry(file),
			},
		}, nil

	case "upload_local":
		dirID, dirErr := i.resolveUploadDirID(ctx, paramString(params, "dir_id"))
		if dirErr != nil {
			return nil, dirErr
		}
		localPath := paramString(params, "local_path")
		if localPath == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "local_path is required")
		}
		resolvePickCode := true
		if raw, exists := params["resolve_pickcode"]; exists {
			if b, ok := raw.(bool); ok {
				resolvePickCode = b
			}
		}
		var (
			res *models.UploadResult
			err error
		)
		if resolvePickCode {
			res, err = i.driver.UploadFile(ctx, dirID, localPath)
		} else {
			res, err = i.driver.UploadFileWithoutPickCode(ctx, dirID, localPath)
		}
		if err != nil {
			return nil, map115Error("upload local file", err)
		}
		if res == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "upload local file returned empty result")
		}
		return &vfsplugin.ActionResponse{
			OK:      res.Success,
			Message: res.Msg,
			Data: map[string]any{
				"success":   res.Success,
				"msg":       res.Msg,
				"file_id":   res.FileID,
				"file_name": res.FileName,
				"file_size": res.FileSize,
				"pick_code": res.PickCode,
				"sha1":      res.Sha1,
				"is_rapid":  res.IsRapid,
			},
		}, nil

	case "walk_download_dir":
		dirPickCode := paramString(params, "dir_pick_code")
		rootID := paramString(params, "root_id")
		rootPath := paramString(params, "root_path")
		if dirPickCode == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "dir_pick_code is required")
		}
		entries := make([]vfsplugin.Entry, 0, 64)
		err := i.driver.WalkDownloadDirEntries(ctx, dirPickCode, rootID, rootPath, func(f models.File) error {
			entries = append(entries, *toPluginEntry(&f))
			return nil
		})
		if err != nil {
			return nil, map115Error("walk download dir", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"entries": entries},
		}, nil

	case "export_strm_dir_tree":
		dirID := paramString(params, "dir_id")
		rootPath := paramString(params, "root_path")
		fileType := paramInt(params, "file_type")
		if dirID == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "dir_id is required")
		}
		timeout := 5 * time.Minute
		if secs := paramInt(params, "timeout_seconds"); secs > 0 {
			timeout = time.Duration(secs) * time.Second
		}
		callCtx := ctx
		if raw, exists := params["background"]; exists {
			if bg, ok := raw.(bool); ok && bg {
				callCtx = p115.WithBackgroundPriority(ctx)
			}
		}
		files, err := i.driver.ExportStrmDirTreeEntriesWithType(callCtx, dirID, rootPath, timeout, fileType)
		if err != nil {
			return nil, map115Error("export strm dir tree", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"entries": toPluginEntries(files)},
		}, nil

	case "list_flat_files":
		dirID := paramString(params, "dir_id")
		rootPath := paramString(params, "root_path")
		maxFiles := paramInt(params, "max_files")
		fileType := paramInt(params, "file_type")
		exts := paramStringSlice(params, "extensions")
		if dirID == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "dir_id is required")
		}
		callCtx := ctx
		if raw, exists := params["background"]; exists {
			if bg, ok := raw.(bool); ok && bg {
				callCtx = p115.WithBackgroundPriority(ctx)
			}
		}
		var extFilter func(models.File) bool
		if len(exts) > 0 {
			extSet := make(map[string]struct{}, len(exts))
			for _, e := range exts {
				if norm := strings.ToLower(strings.TrimSpace(e)); norm != "" {
					extSet[norm] = struct{}{}
				}
			}
			if len(extSet) > 0 {
				extFilter = func(f models.File) bool {
					_, ok := extSet[strings.ToLower(filepath.Ext(f.Name))]
					return ok
				}
			}
		}
		files, truncated, err := i.driver.ListFlatFilesWithPathsWithType(callCtx, dirID, rootPath, maxFiles, fileType, extFilter)
		if err != nil {
			return nil, map115Error("list flat files", err)
		}
		return &vfsplugin.ActionResponse{
			OK: true,
			Data: map[string]any{
				"entries":   toPluginEntries(files),
				"truncated": truncated,
			},
		}, nil

	case "list_changes":
		cursor := paramString(params, "cursor")
		callCtx := ctx
		if raw, exists := params["background"]; exists {
			if bg, ok := raw.(bool); ok && bg {
				callCtx = p115.WithBackgroundPriority(ctx)
			}
		}
		page, err := i.driver.Changes(callCtx, cursor)
		if err != nil {
			return nil, map115Error("list changes", err)
		}
		if page == nil {
			return &vfsplugin.ActionResponse{
				OK:   true,
				Data: map[string]any{"cursor": cursor, "changes": []any{}, "truncated": false},
			}, nil
		}
		return &vfsplugin.ActionResponse{
			OK: true,
			Data: map[string]any{
				"cursor":    page.Cursor,
				"changes":   page.Changes,
				"truncated": page.Truncated,
			},
		}, nil

	case "get_dir_by_path":
		targetPath := paramString(params, "path")
		fresh, _ := params["fresh"].(bool)
		callCtx := ctx
		if raw, exists := params["background"]; exists {
			if bg, ok := raw.(bool); ok && bg {
				callCtx = p115.WithBackgroundPriority(ctx)
			}
		}
		dir, err := i.driver.GetDirByPath(callCtx, targetPath, !fresh)
		if err != nil {
			return nil, map115Error("get dir by path", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"entry": toPluginEntry(dir)},
		}, nil

	case "get_file_by_pickcode":
		pc := paramString(params, "pick_code")
		if pc == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "pick_code is required")
		}
		f, err := i.driver.GetFileByPickCode(ctx, pc)
		if err != nil {
			return nil, map115Error("get file by pickcode", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"entry": toPluginEntry(f)},
		}, nil

	case "download_info":
		pc := paramString(params, "pick_code")
		ua := paramString(params, "user_agent")
		if pc == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "pick_code is required")
		}
		callCtx := ctx
		if raw, exists := params["background"]; exists {
			if bg, ok := raw.(bool); ok && bg {
				callCtx = p115.WithBackgroundPriority(ctx)
			}
		}
		info, err := i.driver.DownloadInfoWithUA(callCtx, pc, ua)
		if err != nil {
			return nil, map115Error("download info", err)
		}
		return &vfsplugin.ActionResponse{
			OK: true,
			Data: map[string]any{
				"url":       info.URL,
				"file_name": info.FileName,
				"file_size": info.FileSize,
				"pick_code": info.PickCode,
				"header":    info.Header,
			},
		}, nil

	case "offline_add":
		urls := paramStringSlice(params, "urls")
		if len(urls) == 0 {
			if raw := paramString(params, "urls"); raw != "" {
				for _, line := range strings.Split(raw, "\n") {
					if trimmed := strings.TrimSpace(line); trimmed != "" {
						urls = append(urls, trimmed)
					}
				}
			}
		}
		if len(urls) == 0 {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "urls is required")
		}
		dirID := paramString(params, "dir_id")
		if dirID == "" {
			dirID = "0"
		}
		if err := i.driver.OfflineDownloadURLs(ctx, urls, dirID); err != nil {
			return nil, map115Error("offline download add", err)
		}
		return &vfsplugin.ActionResponse{OK: true, Message: fmt.Sprintf("已提交 %d 个离线下载任务", len(urls))}, nil

	case "offline_list":
		page := paramInt64(params, "page")
		resp, err := i.driver.ListOfflineTasks(ctx, page)
		if err != nil {
			return nil, map115Error("offline list", err)
		}
		return &vfsplugin.ActionResponse{
			OK:   true,
			Data: map[string]any{"tasks": resp.Tasks, "count": resp.Count, "page": resp.Page},
		}, nil

	case "offline_delete":
		hashes := paramStringSlice(params, "hashes")
		deleteFiles, _ := params["delete_files"].(bool)
		if err := i.driver.DeleteOfflineTasks(ctx, hashes, deleteFiles); err != nil {
			return nil, map115Error("offline delete", err)
		}
		return &vfsplugin.ActionResponse{OK: true, Message: "离线任务已删除"}, nil

	case "offline_clear":
		clearFlag := paramInt64(params, "clear_flag")
		if err := i.driver.ClearOfflineTasks(ctx, clearFlag); err != nil {
			return nil, map115Error("offline clear", err)
		}
		return &vfsplugin.ActionResponse{OK: true, Message: "离线任务已清理"}, nil

	case "chat_batch_copy":
		targetCookie := paramString(params, "target_cookie")
		targetName := paramString(params, "target_name")
		targetDirID := paramString(params, "target_dir_id")
		if targetCookie == "" || targetDirID == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "target_cookie and target_dir_id are required")
		}
		targetDrv := &p115.Driver115{}
		targetDrv.SetAccountName(targetName)
		raw, _ := json.Marshal(map[string]string{"cookie": targetCookie})
		if err := targetDrv.FromJSON(raw); err != nil {
			return nil, map115Error("parse target cookie", err)
		}
		if err := targetDrv.LoginCheck(); err != nil {
			return nil, map115Error("target login check", err)
		}
		rawFiles, _ := json.Marshal(params["files"])
		var entries []vfsplugin.Entry
		if err := json.Unmarshal(rawFiles, &entries); err != nil || len(entries) == 0 {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "files list is required")
		}
		modelFiles := make([]models.File, 0, len(entries))
		for _, e := range entries {
			isDirFlag := 0
			if e.IsDir {
				isDirFlag = 1
			}
			modelFiles = append(modelFiles, models.File{
				ID:        e.ID,
				CID:       e.ParentID,
				Name:      e.Name,
				Path:      e.Path,
				Size:      e.Size,
				Sha1:      e.Hash,
				PickCode:  e.Ref,
				IsDirFlag: isDirFlag,
			})
		}
		transferred, existed, err := executeChatBatchCopy(ctx, i.driver, targetDrv, modelFiles, targetDirID)
		if err != nil {
			return nil, map115Error("chat batch copy", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: "chat batch copy complete",
			Data: map[string]any{
				"transferred": transferred,
				"existed":     existed,
			},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "unsupported instance action: %s", actionID)
	}
}

func resolveCookieAccountName(cookieStr, fallback string) string {
	accountName := strings.TrimSpace(fallback)
	d := &p115.Driver115{}
	payload, _ := json.Marshal(map[string]string{"cookie": cookieStr})
	if err := d.FromJSON(payload); err == nil {
		if err := d.LoginCheck(); err == nil && strings.TrimSpace(d.GetUserName()) != "" {
			accountName = d.GetUserName()
		}
	}
	return accountName
}

func parse115ShareLinkWithFallback(raw, fallbackShareCode, fallbackReceiveCode string) (string, string, error) {
	shareCode := strings.TrimSpace(fallbackShareCode)
	receiveCode := strings.TrimSpace(fallbackReceiveCode)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if shareCode != "" && receiveCode != "" {
			return shareCode, receiveCode, nil
		}
		return "", "", fmt.Errorf("缺少分享链接")
	}
	normalized := raw
	if !strings.Contains(normalized, "://") {
		normalized = "https://" + normalized
	}
	u, err := neturl.Parse(normalized)
	if err == nil {
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i, part := range parts {
			if part == "s" && i+1 < len(parts) {
				if parsedShare := strings.TrimSpace(parts[i+1]); parsedShare != "" && shareCode == "" {
					shareCode = parsedShare
				}
				if parsedRecv := parse115ReceiveCode(normalized, u); parsedRecv != "" && receiveCode == "" {
					receiveCode = parsedRecv
				}
				break
			}
		}
	}
	if shareCode == "" {
		if shareMatch := shareTransferShareCodeRE.FindStringSubmatch(normalized); len(shareMatch) == 2 {
			shareCode = strings.TrimSpace(shareMatch[1])
		}
	}
	if receiveCode == "" {
		receiveCode = parse115ReceiveCode(normalized, u)
	}
	if shareCode != "" && receiveCode != "" {
		return shareCode, receiveCode, nil
	}
	return "", "", fmt.Errorf("无法解析 115 分享链接，请确认链接包含分享码和提取码")
}

func parse115ShareLink(raw string) (string, string, error) {
	return parse115ShareLinkWithFallback(raw, "", "")
}

func parse115ReceiveCode(raw string, parsed *neturl.URL) string {
	if parsed != nil {
		for _, key := range []string{"password", "pwd", "receive_code"} {
			if value := strings.TrimSpace(parsed.Query().Get(key)); value != "" {
				return value
			}
		}
		if value := strings.TrimSpace(parsed.Fragment); len(value) >= 4 && shareTransferReceiveCodeValueRE.MatchString(value) {
			return value
		}
	}
	for _, re := range []*regexp.Regexp{shareTransferQueryCodeRE, shareTransferFragmentCodeRE, shareTransferLabeledCodeRE} {
		if match := re.FindStringSubmatch(raw); len(match) == 2 {
			return match[1]
		}
	}
	return ""
}

func ensure115Dir(ctx context.Context, drv *p115.Driver115, path string) (*models.File, error) {
	path = clean115Path(path)
	if path == "" {
		return &models.File{ID: "0", Name: "/", IsDirFlag: 1}, nil
	}
	if existing, err := drv.GetFileByPath(ctx, path); err == nil {
		if !existing.IsDir() {
			return nil, fmt.Errorf("路径已存在但不是目录: %s", path)
		}
		return existing, nil
	}
	parentID := "0"
	currentPath := ""
	var current *models.File
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." {
			continue
		}
		if currentPath == "" {
			currentPath = part
		} else {
			currentPath = currentPath + "/" + part
		}
		existing, err := drv.GetFileByPath(ctx, currentPath)
		if err == nil {
			if !existing.IsDir() {
				return nil, fmt.Errorf("路径已存在但不是目录: %s", currentPath)
			}
			parentID = existing.ID
			current = existing
			continue
		}
		created, err := drv.MakeDir(ctx, parentID, part)
		if err != nil {
			return nil, err
		}
		parentID = created.ID
		current = created
	}
	return current, nil
}

func getRootShareSnapWithRetry(ctx context.Context, drv *p115.Driver115, shareCode, receiveCode string) (*sdkdriver.ShareSnapResp, []string, error) {
	var lastSnap *sdkdriver.ShareSnapResp
	var lastErr error
	for attempt := 1; attempt <= 5; attempt++ {
		snap, err := getRootShareSnap(drv, shareCode, receiveCode)
		if err == nil {
			fileIDs := extractShareFileIDs(snap)
			if len(fileIDs) > 0 {
				return snap, fileIDs, nil
			}
			lastSnap = snap
			lastErr = fmt.Errorf("快照条目 %d 个，但没有解析到文件 ID", len(snap.Data.List))
		} else {
			lastErr = err
			if errors.Is(err, sdkdriver.ErrRiskBlocked) || is115SecurityBlockFailure(err) {
				return lastSnap, nil, err
			}
		}
		if attempt < 5 {
			timer := time.NewTimer(time.Duration(attempt) * 1500 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return lastSnap, nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	if lastSnap != nil {
		return lastSnap, nil, nil
	}
	return nil, nil, lastErr
}

func getShareSnapAllPages(drv *p115.Driver115, shareCode, receiveCode, dirID string) (*sdkdriver.ShareSnapResp, error) {
	const pageLimit = 1000
	const maxTotalEntries = 10000
	snap, err := drv.GetShareSnap(shareCode, receiveCode, dirID, sdkdriver.QueryLimit(pageLimit), sdkdriver.QueryOffset(0))
	if err != nil {
		return nil, err
	}
	if snap == nil || snap.Data.Count <= len(snap.Data.List) || len(snap.Data.List) == 0 {
		return snap, nil
	}
	for offset := len(snap.Data.List); offset < snap.Data.Count && len(snap.Data.List) < maxTotalEntries; {
		nextSnap, nextErr := drv.GetShareSnap(shareCode, receiveCode, dirID, sdkdriver.QueryLimit(pageLimit), sdkdriver.QueryOffset(offset))
		if nextErr != nil || nextSnap == nil || len(nextSnap.Data.List) == 0 {
			break
		}
		snap.Data.List = append(snap.Data.List, nextSnap.Data.List...)
		offset += len(nextSnap.Data.List)
	}
	return snap, nil
}

func getRootShareSnap(drv *p115.Driver115, shareCode, receiveCode string) (*sdkdriver.ShareSnapResp, error) {
	snap, err := getShareSnapAllPages(drv, shareCode, receiveCode, "0")
	if err != nil {
		return nil, err
	}
	if len(extractShareFileIDs(snap)) > 0 || len(snap.Data.List) > 0 {
		return snap, nil
	}
	emptyCIDSnap, emptyCIDErr := getShareSnapAllPages(drv, shareCode, receiveCode, "")
	if emptyCIDErr != nil {
		return snap, nil
	}
	if len(extractShareFileIDs(emptyCIDSnap)) > 0 || len(emptyCIDSnap.Data.List) > len(snap.Data.List) {
		return emptyCIDSnap, nil
	}
	return snap, nil
}

func extractShareFileIDs(snap *sdkdriver.ShareSnapResp) []string {
	if snap == nil {
		return nil
	}
	fileIDs := make([]string, 0, len(snap.Data.List))
	seen := map[string]bool{}
	for _, file := range snap.Data.List {
		var fileID string
		for _, id := range []string{file.FileID, file.FileIDAlt, string(file.ID), string(file.CategoryID)} {
			id = strings.TrimSpace(id)
			if id != "" && id != "0" {
				fileID = id
				break
			}
		}
		if fileID != "" && !seen[fileID] {
			seen[fileID] = true
			fileIDs = append(fileIDs, fileID)
		}
	}
	if len(fileIDs) == 0 && snap.Data.Shareinfo.SnapID != "" {
		fileIDs = append(fileIDs, snap.Data.Shareinfo.SnapID)
	}
	return fileIDs
}

func extractShareTopLevelNames(snap *sdkdriver.ShareSnapResp) []string {
	if snap == nil {
		return nil
	}
	names := make([]string, 0, len(snap.Data.List))
	seen := map[string]bool{}
	for _, file := range snap.Data.List {
		name := strings.TrimSpace(file.FileName)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func cleanDistinctNames(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	names := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func extractShareNamesByIDsFromSnap(snap *sdkdriver.ShareSnapResp, requestedIDs []string) ([]string, bool) {
	if snap == nil || len(requestedIDs) == 0 {
		return nil, false
	}
	want := make(map[string]bool, len(requestedIDs))
	for _, id := range requestedIDs {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil, false
	}
	matchedIDs := make(map[string]bool, len(want))
	names := make([]string, 0, len(want))
	for _, item := range snap.Data.List {
		name := strings.TrimSpace(item.FileName)
		if name == "" {
			continue
		}
		candidates := []string{
			strings.TrimSpace(item.FileID),
			strings.TrimSpace(item.FileIDAlt),
			strings.TrimSpace(string(item.ID)),
			strings.TrimSpace(string(item.CategoryID)),
		}
		for _, cid := range candidates {
			if cid != "" && want[cid] {
				matchedIDs[cid] = true
				names = append(names, name)
				break
			}
		}
	}
	return cleanDistinctNames(names), len(matchedIDs) == len(want)
}

// resolveShareTransferTopLevel computes the exact top-level file/folder names that will land
// directly inside save_path after ShareReceive. When selective child file_ids are transferred,
// 115 places those selected items directly in save_path rather than wrapping them in the share root folder.
func resolveShareTransferTopLevel(ctx context.Context, drv *p115.Driver115, shareCode, receiveCode string, rootSnap *sdkdriver.ShareSnapResp, requestedIDs, requestedNames []string) []string {
	if len(requestedIDs) == 0 {
		return extractShareTopLevelNames(rootSnap)
	}
	if cleaned := cleanDistinctNames(requestedNames); len(cleaned) > 0 {
		return cleaned
	}
	rootMatched, allInRoot := extractShareNamesByIDsFromSnap(rootSnap, requestedIDs)
	if allInRoot && len(rootMatched) > 0 {
		return rootMatched
	}
	if drv != nil {
		if entries, _, err := list115ShareFilesRecursive(ctx, drv, shareCode, receiveCode, 4); err == nil && len(entries) > 0 {
			want := make(map[string]bool, len(requestedIDs))
			for _, id := range requestedIDs {
				if id = strings.TrimSpace(id); id != "" {
					want[id] = true
				}
			}
			var found []string
			for _, entry := range entries {
				if want[strings.TrimSpace(entry.ID)] {
					found = append(found, entry.Name)
				}
			}
			if cleaned := cleanDistinctNames(found); len(cleaned) > 0 {
				return cleaned
			}
		}
	}
	if len(rootMatched) > 0 {
		return rootMatched
	}
	return extractShareTopLevelNames(rootSnap)
}

type shareListEntry struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	SHA1     string `json:"sha1,omitempty"`
}

func map115ShareError(op string, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "已过期") || strings.Contains(msg, "已取消") || strings.Contains(msg, "不存在") || strings.Contains(lower, "expired") || strings.Contains(lower, "4100010") || strings.Contains(lower, "4100012"):
		pe := vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "%s: %s", op, msg)
		pe.Details = map[string]any{"share_error": "share_expired"}
		return pe
	case strings.Contains(msg, "违规") || strings.Contains(msg, "封禁") || strings.Contains(msg, "禁止") || strings.Contains(lower, "forbid") || strings.Contains(lower, "banned"):
		pe := vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "%s: %s", op, msg)
		pe.Details = map[string]any{"share_error": "share_banned"}
		return pe
	case strings.Contains(msg, "空间不足") || strings.Contains(lower, "quota") || strings.Contains(lower, "space"):
		pe := vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "%s: %s", op, msg)
		pe.Details = map[string]any{"share_error": "quota_exceeded"}
		return pe
	default:
		return map115Error(op, err)
	}
}

func list115ShareFilesRecursive(ctx context.Context, drv *p115.Driver115, shareCode, receiveCode string, maxDepth int) ([]shareListEntry, string, error) {
	type queueItem struct {
		cid    string
		prefix string
		depth  int
	}
	rootSnap, err := getRootShareSnap(drv, shareCode, receiveCode)
	if err != nil {
		return nil, "", err
	}
	shareTitle := strings.TrimSpace(rootSnap.Data.Shareinfo.ShareTitle)
	if strings.TrimSpace(rootSnap.Data.Shareinfo.ForbidReason) != "" || rootSnap.Data.Shareinfo.HaveVioFile > 0 {
		return nil, shareTitle, fmt.Errorf("分享内容违规或已被禁止访问: %s", rootSnap.Data.Shareinfo.ForbidReason)
	}

	var out []shareListEntry
	seen := make(map[string]struct{})
	queue := make([]queueItem, 0, 16)

	appendFromSnap := func(snap *sdkdriver.ShareSnapResp, prefix string, depth int) {
		if snap == nil {
			return
		}
		for _, item := range snap.Data.List {
			name := strings.TrimSpace(item.FileName)
			if name == "" {
				continue
			}
			isDir := item.IsFile == 0 && strings.TrimSpace(string(item.CategoryID)) != "" && strings.TrimSpace(item.FileID) == ""
			id := strings.TrimSpace(item.FileID)
			if id == "" {
				id = strings.TrimSpace(item.FileIDAlt)
			}
			if id == "" {
				id = strings.TrimSpace(string(item.ID))
			}
			if id == "" || isDir {
				if cid := strings.TrimSpace(string(item.CategoryID)); cid != "" && cid != "0" {
					id = cid
				}
			}
			if id == "" {
				continue
			}
			fullPath := "/" + name
			if prefix != "" {
				fullPath = prefix + "/" + name
			}
			key := id + ":" + fullPath
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, shareListEntry{
				ID:       id,
				ParentID: strings.TrimSpace(item.ParentID),
				Name:     name,
				Path:     fullPath,
				Size:     int64(item.Size),
				IsDir:    isDir,
				SHA1:     strings.TrimSpace(item.Sha1),
			})
			if isDir && depth < maxDepth {
				queue = append(queue, queueItem{cid: id, prefix: fullPath, depth: depth + 1})
			}
		}
	}

	appendFromSnap(rootSnap, "", 0)

	const maxDirsVisited = 40
	visitedDirs := 0
	for len(queue) > 0 && visitedDirs < maxDirsVisited {
		select {
		case <-ctx.Done():
			return out, shareTitle, ctx.Err()
		default:
		}
		cur := queue[0]
		queue = queue[1:]
		visitedDirs++
		snap, subErr := getShareSnapAllPages(drv, shareCode, receiveCode, cur.cid)
		if subErr != nil {
			continue
		}
		appendFromSnap(snap, cur.prefix, cur.depth)
	}
	return out, shareTitle, nil
}

func isShareAlreadyReceived(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "文件已接收") ||
		strings.Contains(msg, "已接收") ||
		strings.Contains(msg, "已经转存过") ||
		strings.Contains(msg, "4200045") ||
		strings.Contains(msg, "4100024")
}

func executeChatBatchCopy(ctx context.Context, source, target *p115.Driver115, entries []models.File, targetDirID string) (int, int, error) {
	children, err := target.ListFiles(ctx, targetDirID)
	if err != nil {
		return 0, 0, fmt.Errorf("检查目标目录失败: %w", err)
	}
	existingNames := make(map[string]models.File, len(children))
	for _, child := range children {
		existingNames[child.Name] = child
	}
	pending := make([]models.File, 0, len(entries))
	existed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			pending = append(pending, entry)
			continue
		}
		if child, ok := existingNames[entry.Name]; ok {
			if !child.IsDir() && entry.Sha1 != "" && strings.EqualFold(child.Sha1, entry.Sha1) {
				existed++
				continue
			}
			return 0, 0, fmt.Errorf("目标目录已存在同名项目: %s", entry.Name)
		}
		pending = append(pending, entry)
	}
	if len(pending) == 0 {
		return 0, existed, nil
	}
	transferred := 0
	for _, batch := range splitChatBatchEntries(pending) {
		if err := chatCopySingleBatch(ctx, source, target, batch, targetDirID); err != nil {
			return transferred, existed, err
		}
		transferred += len(batch)
	}
	return transferred, existed, nil
}

func splitChatBatchEntries(entries []models.File) [][]models.File {
	const maxNodes = 115
	const maxFolders = 50
	var result [][]models.File
	var batch []models.File
	folders := 0
	flush := func() {
		if len(batch) > 0 {
			result = append(result, batch)
			batch = nil
			folders = 0
		}
	}
	for _, entry := range entries {
		isDir := entry.IsDir()
		if len(batch) > 0 && (len(batch) >= maxNodes || (isDir && folders >= maxFolders)) {
			flush()
		}
		batch = append(batch, entry)
		if isDir {
			folders++
		}
	}
	flush()
	return result
}

func chatCopySingleBatch(ctx context.Context, source, target *p115.Driver115, files []models.File, targetDirID string) error {
	targetID := strings.TrimSpace(target.GetUserID())
	if targetID == "" {
		return fmt.Errorf("目标账号缺少用户 ID")
	}
	sourceID := strings.TrimSpace(source.GetUserID())
	sendResult, err := source.SendChatFiles(ctx, targetID, files)
	if err != nil {
		return err
	}
	snapIDs := sendResult.SnapIDs
	if len(snapIDs) == 0 {
		historySnapIDs, historyErr := target.ChatFileSnapIDs(ctx, sourceID, sendResult.MID)
		if historyErr != nil {
			return historyErr
		}
		if len(historySnapIDs) == 0 {
			return fmt.Errorf("聊天消息缺少 snap_ids")
		}
		snapIDs = historySnapIDs
	}
	return target.ReceiveChatFiles(ctx, sourceID, sendResult.MID, snapIDs, targetDirID)
}

// ComputeLocalFileSHA1 hashes a local file cleanly (used if computing file hashes directly).
func ComputeLocalFileSHA1(localPath string) (string, int64, error) {
	f, err := os.Open(filepath.Clean(localPath))
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	h := sha1.New()
	buf := make([]byte, 32*1024)
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if readErr != nil {
			break
		}
	}
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil))), info.Size(), nil
}

func paramString(params map[string]any, key string) string {
	if params == nil {
		return ""
	}
	v, ok := params[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func paramInt(params map[string]any, key string) int {
	return int(paramInt64(params, key))
}

func paramInt64(params map[string]any, key string) int64 {
	if params == nil {
		return 0
	}
	switch v := params[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	default:
		return 0
	}
}

func paramStringSlice(params map[string]any, key string) []string {
	if params == nil {
		return nil
	}
	raw, ok := params[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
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

func nativeAccountInfoData(info *p115.AccountInfoResponse) map[string]any {
	if info == nil {
		return map[string]any{}
	}
	data := map[string]any{
		"user_id":    info.UserID,
		"user_name":  info.UserName,
		"face":       info.Face,
		"level_name": info.LevelName,
		"expire":     info.Expire,
		"total_size": info.TotalSize,
		"used_size":  info.UsedSize,
	}
	if info.SSOEnt != "" {
		data["ssoent"] = info.SSOEnt
	}
	if len(info.LoginDevices) > 0 {
		data["login_devices"] = info.LoginDevices
	}
	return data
}

func openAccountInfoData(d *p115open.Driver115Open, info *p115open.AccountInfoResponse) map[string]any {
	data := map[string]any{
		"user_id":         info.UserID,
		"user_name":       info.UserName,
		"face":            info.Face,
		"level_name":      info.LevelName,
		"expire":          info.Expire,
		"total_size":      info.TotalSize,
		"used_size":       info.UsedSize,
		"token_refreshed": d.TokenRefreshed(),
	}
	if at := d.GetAccessToken(); at != "" {
		data["access_token"] = at
	}
	if rt := d.GetRefreshToken(); rt != "" {
		data["refresh_token"] = rt
	}
	if ei := d.GetExpiresIn(); ei > 0 {
		data["expires_in"] = ei
		if obtained := d.GetTokenObtainedAt(); obtained > 0 {
			data["token_obtained_at"] = obtained
		}
	}
	return data
}
