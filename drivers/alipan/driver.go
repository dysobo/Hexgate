package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	defaultAlipanBaseURL   = "https://openapi.alipan.com"
	defaultAlipanOnlineAPI = "https://api.oplist.org/alicloud/renewapi"
)

// Config configures an Aliyundrive OpenAPI driver adapted from OpenList drivers/aliyundrive_open.
type Config struct {
	ID            string
	Name          string
	BaseURL       string
	RootPath      string
	RootFolderID  string
	AccessToken   string
	RefreshToken  string
	UseOnlineAPI  bool
	APIURLAddress string
	AlipanType    string
	ClientID      string
	ClientSecret  string
	DriveType     string // resource | backup | default
	RemoveWay     string // trash | delete
	RapidUpload   bool
	StreamMode    string
	InsecureTLS   bool
	StateDir      string
}

type alipanTokenState struct {
	RefreshToken string `json:"refresh_token"`
	AccessToken  string `json:"access_token"`
}

type alipanErrResp struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type alipanFile struct {
	DriveID      string    `json:"drive_id"`
	FileID       string    `json:"file_id"`
	ParentFileID string    `json:"parent_file_id"`
	Name         string    `json:"name"`
	FileName     string    `json:"file_name"`
	Size         int64     `json:"size"`
	ContentHash  string    `json:"content_hash"`
	Type         string    `json:"type"`
	Thumbnail    string    `json:"thumbnail"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type alipanPartInfo struct {
	PartNumber int    `json:"part_number"`
	UploadURL  string `json:"upload_url"`
}

type alipanCreateResp struct {
	FileID       string           `json:"file_id"`
	UploadID     string           `json:"upload_id"`
	RapidUpload  bool             `json:"rapid_upload"`
	PartInfoList []alipanPartInfo `json:"part_info_list"`
}

// Driver implements vfsplugin.Instance and optional capabilities for Aliyundrive OpenAPI.
type Driver struct {
	id            string
	name          string
	baseURL       string
	rootPath      string
	rootFolderID  string
	useOnlineAPI  bool
	apiURLAddress string
	alipanType    string
	clientID      string
	clientSecret  string
	driveType     string
	removeWay     string
	rapidUpload   bool
	streamMode    vfsplugin.StreamMode
	insecureTLS   bool
	statePath     string
	httpClient    *http.Client

	authMu       sync.Mutex
	accessToken  string
	refreshToken string

	mu            sync.RWMutex
	driveID       string
	userID        string
	nickName      string
	pathIDCache   map[string]string
	idNameCache   map[string]string
	resolvedRoot  bool
	effectiveRoot string
}

// NewDriver validates configuration and constructs an Aliyundrive OpenAPI plugin instance.
func NewDriver(cfg Config) (*Driver, error) {
	accessTok := strings.TrimSpace(cfg.AccessToken)
	refreshTok := strings.TrimSpace(cfg.RefreshToken)
	if accessTok == "" && refreshTok == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "阿里云盘需填写 Refresh Token 或 Access Token")
	}

	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultAlipanBaseURL
	}
	onlineAPI := strings.TrimSpace(cfg.APIURLAddress)
	if onlineAPI == "" {
		onlineAPI = defaultAlipanOnlineAPI
	}
	driveType := strings.ToLower(strings.TrimSpace(cfg.DriveType))
	if driveType != "backup" && driveType != "default" {
		driveType = "resource"
	}
	removeWay := strings.ToLower(strings.TrimSpace(cfg.RemoveWay))
	if removeWay != "delete" {
		removeWay = "trash"
	}
	mode := vfsplugin.StreamModeRedirect
	if strings.EqualFold(strings.TrimSpace(cfg.StreamMode), string(vfsplugin.StreamModeProxy)) {
		mode = vfsplugin.StreamModeProxy
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureTLS {
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{}
		} else {
			transport.TLSClientConfig = transport.TLSClientConfig.Clone()
		}
		transport.TLSClientConfig.InsecureSkipVerify = true
	}

	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" {
		stateDir = strings.TrimSpace(os.Getenv("HEXGATE_PLUGIN_STATE_DIR"))
	}
	statePath := ""
	if stateDir != "" && refreshTok != "" {
		key := strings.TrimSpace(cfg.ID)
		if key == "" {
			key = strings.TrimSpace(cfg.Name)
		}
		if key == "" {
			key = refreshTok
		}
		statePath = filepath.Join(stateDir, "alipan", hashKey(key)+".json")
	}

	d := &Driver{
		id:            strings.TrimSpace(cfg.ID),
		name:          strings.TrimSpace(cfg.Name),
		baseURL:       baseURL,
		rootPath:      vfsplugin.CleanPath(cfg.RootPath),
		rootFolderID:  strings.TrimSpace(cfg.RootFolderID),
		useOnlineAPI:  cfg.UseOnlineAPI,
		apiURLAddress: onlineAPI,
		alipanType:    strings.TrimSpace(cfg.AlipanType),
		clientID:      strings.TrimSpace(cfg.ClientID),
		clientSecret:  strings.TrimSpace(cfg.ClientSecret),
		driveType:     driveType,
		removeWay:     removeWay,
		rapidUpload:   cfg.RapidUpload,
		streamMode:    mode,
		insecureTLS:   cfg.InsecureTLS,
		statePath:     statePath,
		httpClient:    &http.Client{Timeout: 60 * time.Second, Transport: transport},
		accessToken:   accessTok,
		refreshToken:  refreshTok,
		pathIDCache:   make(map[string]string),
		idNameCache:   make(map[string]string),
	}
	d.loadCachedState()
	return d, nil
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func (d *Driver) loadCachedState() {
	if d.statePath == "" {
		return
	}
	raw, err := os.ReadFile(d.statePath)
	if err != nil {
		return
	}
	var st alipanTokenState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	// Only reuse persisted state if JWT subject matches configured refresh_token (or neither is JWT).
	curSub, err1 := getJWTSub(d.refreshToken)
	savedSub, err2 := getJWTSub(st.RefreshToken)
	if err1 == nil && err2 == nil && curSub != "" && curSub != savedSub {
		return
	}
	if st.RefreshToken != "" {
		d.refreshToken = st.RefreshToken
	}
	if st.AccessToken != "" && d.accessToken == "" {
		d.accessToken = st.AccessToken
	}
}

func (d *Driver) persistStateLocked() {
	if d.statePath == "" {
		return
	}
	raw, err := json.MarshalIndent(alipanTokenState{
		RefreshToken: d.refreshToken,
		AccessToken:  d.accessToken,
	}, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(d.statePath), 0o700); err != nil {
		return
	}
	tmp := d.statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, d.statePath)
	}
}

func getJWTSub(token string) (string, error) {
	segments := strings.Split(strings.TrimSpace(token), ".")
	if len(segments) != 3 {
		return "", errors.New("not a jwt token")
	}
	bs, err := base64.RawURLEncoding.DecodeString(segments[1])
	if err != nil {
		bs, err = base64.RawStdEncoding.DecodeString(segments[1])
		if err != nil {
			return "", err
		}
	}
	var payload struct {
		Sub string `json:"sub"`
	}
	if err := json.Unmarshal(bs, &payload); err != nil {
		return "", err
	}
	return payload.Sub, nil
}

func (d *Driver) getAccessToken() string {
	d.authMu.Lock()
	defer d.authMu.Unlock()
	return d.accessToken
}

func (d *Driver) refreshTokenNow(ctx context.Context) error {
	d.authMu.Lock()
	defer d.authMu.Unlock()

	if strings.TrimSpace(d.refreshToken) == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "阿里云盘未配置 refresh_token，无法刷新访问令牌")
	}

	var newRefresh, newAccess string
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		newRefresh, newAccess, err = d.doRefreshTokenLocked(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return wrapAlipanErr("刷新阿里云盘令牌已取消", ctx.Err())
		}
	}
	if err != nil {
		return err
	}
	if newRefresh != "" {
		d.refreshToken = newRefresh
	}
	d.accessToken = newAccess
	d.persistStateLocked()
	return nil
}

func (d *Driver) doRefreshTokenLocked(ctx context.Context) (string, string, error) {
	if d.useOnlineAPI && d.apiURLAddress != "" && (d.clientID == "" || d.clientSecret == "") {
		u, err := url.Parse(d.apiURLAddress)
		if err != nil {
			return "", "", vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "在线刷新 API 地址无效: %v", err)
		}
		q := u.Query()
		q.Set("refresh_ui", d.refreshToken)
		q.Set("server_use", "true")
		driverTxt := "alicloud_qr"
		if strings.EqualFold(d.alipanType, "alipanTV") {
			driverTxt = "alicloud_tv"
		}
		q.Set("driver_txt", driverTxt)
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return "", "", err
		}
		resp, err := d.httpClient.Do(req)
		if err != nil {
			return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "调用在线刷新 API 失败: %v", err)
		}
		defer resp.Body.Close()
		var out struct {
			RefreshToken string `json:"refresh_token"`
			AccessToken  string `json:"access_token"`
			ErrorMessage string `json:"text"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "解析在线刷新响应失败: %v", err)
		}
		if out.AccessToken == "" {
			msg := strings.TrimSpace(out.ErrorMessage)
			if msg == "" {
				msg = "在线刷新未返回 access_token，请检查 refresh_token 是否有效"
			}
			return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "%s", msg)
		}
		return out.RefreshToken, out.AccessToken, nil
	}

	if d.clientID == "" || d.clientSecret == "" {
		return "", "", vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "本地刷新需填写 Client ID 与 Client Secret，或开启在线刷新 API")
	}
	payload, _ := json.Marshal(map[string]string{
		"client_id":     d.clientID,
		"client_secret": d.clientSecret,
		"grant_type":    "refresh_token",
		"refresh_token": d.refreshToken,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+"/oauth/access_token", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "刷新阿里云盘令牌失败: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", err
	}
	var e alipanErrResp
	_ = json.Unmarshal(raw, &e)
	if e.Code != "" {
		return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "刷新阿里云盘令牌失败: %s (%s)", e.Message, e.Code)
	}
	var out struct {
		RefreshToken string `json:"refresh_token"`
		AccessToken  string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", err
	}
	if out.AccessToken == "" {
		return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "阿里云盘刷新返回空 access_token")
	}
	// Verify JWT subject matches (ported from OpenList aliyundrive_open).
	if curSub, err1 := getJWTSub(d.refreshToken); err1 == nil && curSub != "" {
		if newSub, err2 := getJWTSub(out.RefreshToken); err2 == nil && newSub != "" && curSub != newSub {
			return "", "", vfsplugin.NewError(vfsplugin.ErrCodeAuth, "refresh_token 账号 sub 不一致")
		}
	}
	return out.RefreshToken, out.AccessToken, nil
}

func (d *Driver) request(ctx context.Context, uri string, body any, out any) (*alipanErrResp, error) {
	return d.requestWithRetry(ctx, uri, body, out, false)
}

func (d *Driver) requestWithRetry(ctx context.Context, uri string, body any, out any, retried bool) (*alipanErrResp, error) {
	if d.getAccessToken() == "" {
		if err := d.refreshTokenNow(ctx); err != nil {
			return nil, err
		}
	}
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.baseURL+uri, reqBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+d.getAccessToken())
	req.Header.Set("Content-Type", "application/json")

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, wrapAlipanErr("请求阿里云盘 API 失败", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, wrapAlipanErr("读取阿里云盘响应失败", err)
	}

	var apiErr alipanErrResp
	_ = json.Unmarshal(raw, &apiErr)
	if apiErr.Code != "" || resp.StatusCode >= 400 {
		if !retried && (apiErr.Code == "AccessTokenInvalid" || apiErr.Code == "AccessTokenExpired" || apiErr.Code == "I400JD" || resp.StatusCode == http.StatusUnauthorized) {
			if rErr := d.refreshTokenNow(ctx); rErr != nil {
				return &apiErr, rErr
			}
			return d.requestWithRetry(ctx, uri, body, out, true)
		}
		return &apiErr, mapAlipanAPIError(resp.StatusCode, apiErr)
	}

	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "解析阿里云盘响应失败: %v", err)
		}
	}
	return nil, nil
}

func (d *Driver) ensureDriveID(ctx context.Context) (string, error) {
	d.mu.RLock()
	if d.driveID != "" {
		id := d.driveID
		d.mu.RUnlock()
		return id, nil
	}
	d.mu.RUnlock()

	var info struct {
		UserID          string `json:"user_id"`
		NickName        string `json:"nick_name"`
		Name            string `json:"name"`
		DefaultDriveID  string `json:"default_drive_id"`
		ResourceDriveID string `json:"resource_drive_id"`
		BackupDriveID   string `json:"backup_drive_id"`
	}
	if _, err := d.request(ctx, "/adrive/v1.0/user/getDriveInfo", map[string]any{}, &info); err != nil {
		return "", err
	}

	var picked string
	switch d.driveType {
	case "resource":
		picked = firstNonEmpty(info.ResourceDriveID, info.DefaultDriveID, info.BackupDriveID)
	case "backup":
		picked = firstNonEmpty(info.BackupDriveID, info.DefaultDriveID, info.ResourceDriveID)
	default:
		picked = firstNonEmpty(info.DefaultDriveID, info.ResourceDriveID, info.BackupDriveID)
	}
	if picked == "" {
		return "", vfsplugin.NewError(vfsplugin.ErrCodeInternal, "未能获取阿里云盘 drive_id")
	}

	d.mu.Lock()
	d.driveID = picked
	d.userID = info.UserID
	d.nickName = firstNonEmpty(info.NickName, info.Name)
	d.mu.Unlock()
	return picked, nil
}

func (d *Driver) Kind() vfsplugin.Kind { return vfsplugin.Kind("alipan") }
func (d *Driver) AccountName() string  { return d.name }

func (d *Driver) LoginCheck(ctx context.Context) error {
	_, err := d.ensureDriveID(ctx)
	return err
}

func (d *Driver) GetSpaceInfo(ctx context.Context) (*vfsplugin.SpaceInfo, error) {
	var resp struct {
		PersonalSpaceInfo struct {
			TotalSize int64 `json:"total_size"`
			UsedSize  int64 `json:"used_size"`
		} `json:"personal_space_info"`
	}
	if _, err := d.request(ctx, "/adrive/v1.0/user/getSpaceInfo", map[string]any{}, &resp); err != nil {
		return nil, err
	}
	return &vfsplugin.SpaceInfo{
		TotalSize: resp.PersonalSpaceInfo.TotalSize,
		UsedSize:  resp.PersonalSpaceInfo.UsedSize,
	}, nil
}

func (d *Driver) resolveEffectiveRoot(ctx context.Context) (string, error) {
	d.mu.RLock()
	if d.resolvedRoot {
		id := d.effectiveRoot
		d.mu.RUnlock()
		return id, nil
	}
	d.mu.RUnlock()

	if _, err := d.ensureDriveID(ctx); err != nil {
		return "", err
	}

	if d.rootFolderID != "" {
		d.mu.Lock()
		d.effectiveRoot = d.rootFolderID
		d.resolvedRoot = true
		d.pathIDCache["/"] = d.rootFolderID
		d.mu.Unlock()
		return d.rootFolderID, nil
	}

	if d.rootPath == "" || d.rootPath == "/" {
		d.mu.Lock()
		d.effectiveRoot = "root"
		d.resolvedRoot = true
		d.pathIDCache["/"] = "root"
		d.mu.Unlock()
		return "root", nil
	}

	entry, err := d.walkPathFrom(ctx, "root", "/", d.rootPath)
	if err != nil {
		return "", err
	}
	if !entry.IsDir {
		return "", vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "配置的根路径不是目录: %s", d.rootPath)
	}
	d.mu.Lock()
	d.effectiveRoot = entry.ID
	d.resolvedRoot = true
	d.pathIDCache["/"] = entry.ID
	d.mu.Unlock()
	return entry.ID, nil
}

func (d *Driver) resolveRef(ctx context.Context, ref string) (string, string, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || trimmed == "/" {
		rootID, err := d.resolveEffectiveRoot(ctx)
		return rootID, "/", err
	}
	if strings.HasPrefix(trimmed, "id:") {
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "id:")), "", nil
	}
	if !strings.HasPrefix(trimmed, "/") && !strings.Contains(trimmed, "/") {
		return trimmed, "", nil
	}
	clean := vfsplugin.CleanPath(trimmed)
	d.mu.RLock()
	cached, ok := d.pathIDCache[clean]
	d.mu.RUnlock()
	if ok {
		return cached, clean, nil
	}
	entry, err := d.StatByPath(ctx, clean)
	if err != nil {
		return "", "", err
	}
	return entry.ID, clean, nil
}

func (d *Driver) listFilesByParent(ctx context.Context, parentID string) ([]alipanFile, error) {
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	marker := "first"
	var out []alipanFile
	for marker != "" {
		if marker == "first" {
			marker = ""
		}
		var resp struct {
			Items      []alipanFile `json:"items"`
			NextMarker string       `json:"next_marker"`
		}
		_, err := d.request(ctx, "/adrive/v1.0/openFile/list", map[string]any{
			"drive_id":        driveID,
			"limit":           200,
			"marker":          marker,
			"order_by":        "name",
			"order_direction": "ASC",
			"parent_file_id":  parentID,
		}, &resp)
		if err != nil {
			return nil, err
		}
		out = append(out, resp.Items...)
		marker = resp.NextMarker
	}
	return out, nil
}

func (d *Driver) List(ctx context.Context, dirRef string) ([]vfsplugin.Entry, error) {
	dirID, basePath, err := d.resolveRef(ctx, dirRef)
	if err != nil {
		return nil, err
	}
	items, err := d.listFilesByParent(ctx, dirID)
	if err != nil {
		return nil, err
	}

	entries := make([]vfsplugin.Entry, 0, len(items))
	d.mu.Lock()
	for _, f := range items {
		e := alipanFileToEntry(f, basePath)
		entries = append(entries, e)
		if basePath != "" && e.Path != "" {
			d.pathIDCache[e.Path] = f.FileID
		}
		if e.Name != "" {
			d.idNameCache[f.FileID] = e.Name
		}
	}
	d.mu.Unlock()
	sortEntries(entries)
	return entries, nil
}

func (d *Driver) StatByPath(ctx context.Context, cleanPath string) (*vfsplugin.Entry, error) {
	clean := vfsplugin.CleanPath(cleanPath)
	rootID, err := d.resolveEffectiveRoot(ctx)
	if err != nil {
		return nil, err
	}
	if clean == "/" {
		return &vfsplugin.Entry{
			ID:    rootID,
			Name:  "/",
			Path:  "/",
			IsDir: true,
			Ref:   rootID,
		}, nil
	}
	return d.walkPathFrom(ctx, rootID, "/", clean)
}

func (d *Driver) walkPathFrom(ctx context.Context, startID, startPath, targetClean string) (*vfsplugin.Entry, error) {
	parts := strings.Split(strings.TrimPrefix(vfsplugin.CleanPath(targetClean), "/"), "/")
	curID := startID
	curPath := vfsplugin.CleanPath(startPath)

	var current *vfsplugin.Entry
	for idx, seg := range parts {
		if seg == "" {
			continue
		}
		nextPath := vfsplugin.CleanPath(path.Join(curPath, seg))
		if idx < len(parts)-1 {
			d.mu.RLock()
			cachedID, ok := d.pathIDCache[nextPath]
			d.mu.RUnlock()
			if ok {
				curID = cachedID
				curPath = nextPath
				continue
			}
		}

		items, err := d.listFilesByParent(ctx, curID)
		if err != nil {
			return nil, err
		}
		var matched *alipanFile
		d.mu.Lock()
		for i := range items {
			it := &items[i]
			name := firstNonEmpty(it.Name, it.FileName)
			d.pathIDCache[vfsplugin.CleanPath(path.Join(curPath, name))] = it.FileID
			if name != "" {
				d.idNameCache[it.FileID] = name
			}
			if name == seg {
				matched = it
			}
		}
		d.mu.Unlock()

		if matched == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", targetClean)
		}
		e := alipanFileToEntry(*matched, curPath)
		current = &e
		curID = matched.FileID
		curPath = nextPath
		if idx < len(parts)-1 && !e.IsDir {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "路径中间节点不是目录: %s", nextPath)
		}
	}
	if current == nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", targetClean)
	}
	return current, nil
}

func (d *Driver) StatByID(ctx context.Context, id string) (*vfsplugin.Entry, error) {
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	cleanID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(id), "id:"))
	if cleanID == "" || cleanID == "root" {
		return d.StatByPath(ctx, "/")
	}
	var f alipanFile
	if _, err := d.request(ctx, "/adrive/v1.0/openFile/get", map[string]any{
		"drive_id": driveID,
		"file_id":  cleanID,
	}, &f); err != nil {
		return nil, err
	}
	e := alipanFileToEntry(f, "")
	return &e, nil
}

func (d *Driver) MakeDir(ctx context.Context, parentRef, dirName string) (*vfsplugin.Entry, error) {
	cleanName := strings.TrimSpace(dirName)
	if cleanName == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "目录名不能为空")
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	parentID, parentPath, err := d.resolveRef(ctx, parentRef)
	if err != nil {
		return nil, err
	}
	var f alipanFile
	if _, err := d.request(ctx, "/adrive/v1.0/openFile/create", map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  parentID,
		"name":            cleanName,
		"type":            "folder",
		"check_name_mode": "refuse",
	}, &f); err != nil {
		return nil, err
	}
	if f.Type == "" {
		f.Type = "folder"
	}
	if f.Name == "" && f.FileName == "" {
		f.Name = cleanName
	}
	e := alipanFileToEntry(f, parentPath)
	if e.Path != "" {
		d.mu.Lock()
		d.pathIDCache[e.Path] = e.ID
		d.mu.Unlock()
	}
	return &e, nil
}

func (d *Driver) Move(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return err
	}
	dstID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		srcID, _, err := d.resolveRef(ctx, ref)
		if err != nil {
			return err
		}
		if _, err := d.request(ctx, "/adrive/v1.0/openFile/move", map[string]any{
			"drive_id":          driveID,
			"file_id":           srcID,
			"to_parent_file_id": dstID,
			"check_name_mode":   "ignore",
		}, nil); err != nil {
			return err
		}
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Copy(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return err
	}
	dstID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		srcID, _, err := d.resolveRef(ctx, ref)
		if err != nil {
			return err
		}
		if _, err := d.request(ctx, "/adrive/v1.0/openFile/copy", map[string]any{
			"drive_id":          driveID,
			"file_id":           srcID,
			"to_parent_file_id": dstID,
			"auto_rename":       false,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (d *Driver) Rename(ctx context.Context, ref, newName string) error {
	cleanName := strings.TrimSpace(newName)
	if cleanName == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "新名称不能为空")
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return err
	}
	fileID, _, err := d.resolveRef(ctx, ref)
	if err != nil {
		return err
	}
	if _, err := d.request(ctx, "/adrive/v1.0/openFile/update", map[string]any{
		"drive_id": driveID,
		"file_id":  fileID,
		"name":     cleanName,
	}, nil); err != nil {
		return err
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Delete(ctx context.Context, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return err
	}
	uri := "/adrive/v1.0/openFile/recyclebin/trash"
	if d.removeWay == "delete" {
		uri = "/adrive/v1.0/openFile/delete"
	}
	for _, ref := range refs {
		fileID, _, err := d.resolveRef(ctx, ref)
		if err != nil {
			return err
		}
		if _, err := d.request(ctx, uri, map[string]any{
			"drive_id": driveID,
			"file_id":  fileID,
		}, nil); err != nil {
			return err
		}
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Search(ctx context.Context, keyword, _ string) ([]vfsplugin.Entry, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	escaped := strings.ReplaceAll(kw, `'`, `\'`)
	var resp struct {
		Items []alipanFile `json:"items"`
	}
	if _, err := d.request(ctx, "/adrive/v1.0/openFile/search", map[string]any{
		"drive_id": driveID,
		"limit":    100,
		"query":    fmt.Sprintf(`name match '%s'`, escaped),
	}, &resp); err != nil {
		return nil, err
	}
	out := make([]vfsplugin.Entry, 0, len(resp.Items))
	for _, f := range resp.Items {
		out = append(out, alipanFileToEntry(f, ""))
	}
	return out, nil
}

func (d *Driver) ExportTreeEntries(ctx context.Context, dirRef, rootPath string, timeout time.Duration) ([]vfsplugin.Entry, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	startID, resolvedPath, err := d.resolveRef(ctx, dirRef)
	if err != nil {
		return nil, err
	}
	basePath := strings.TrimSpace(rootPath)
	if basePath == "" {
		basePath = resolvedPath
	}
	if basePath == "" {
		basePath = "/"
	}
	basePath = vfsplugin.CleanPath(basePath)

	type qItem struct {
		id   string
		path string
	}
	queue := []qItem{{id: startID, path: basePath}}
	var out []vfsplugin.Entry
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeTimeout, "导出目录树超时: %v", err)
		}
		cur := queue[0]
		queue = queue[1:]
		items, err := d.listFilesByParent(ctx, cur.id)
		if err != nil {
			return nil, err
		}
		for _, f := range items {
			e := alipanFileToEntry(f, cur.path)
			out = append(out, e)
			if e.IsDir {
				queue = append(queue, qItem{id: f.FileID, path: e.Path})
			}
		}
	}
	return out, nil
}

func calAlipanPartSize(fileSize int64) int64 {
	const (
		mb = 1024 * 1024
		gb = 1024 * mb
		tb = 1024 * gb
	)
	var partSize int64 = 20 * mb
	switch {
	case fileSize > tb:
		partSize = 5 * gb
	case fileSize > 768*gb:
		partSize = 109951163
	case fileSize > 512*gb:
		partSize = 82463373
	case fileSize > 384*gb:
		partSize = 54975582
	case fileSize > 256*gb:
		partSize = 41231687
	case fileSize > 128*gb:
		partSize = 27487791
	}
	return partSize
}

func makeAlipanPartInfos(count int) []map[string]int {
	if count < 1 {
		count = 1
	}
	list := make([]map[string]int, count)
	for i := range count {
		list[i] = map[string]int{"part_number": i + 1}
	}
	return list
}

func calAlipanProofCode(accessToken string, r io.ReaderAt, size int64) (string, error) {
	if size <= 0 {
		return "", nil
	}
	md5Sum := md5.Sum([]byte(accessToken))
	hexPrefix := hex.EncodeToString(md5Sum[:])[:16]
	v, err := strconv.ParseUint(hexPrefix, 16, 64)
	if err != nil {
		return "", err
	}
	start := int64(v % uint64(size))
	end := min(start+8, size)
	buf := make([]byte, end-start)
	if _, err := r.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

func (d *Driver) UploadStream(ctx context.Context, dstDirRef, fileName string, fileSize int64, reader io.Reader) error {
	cleanName := strings.TrimSpace(fileName)
	if cleanName == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "文件名不能为空")
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return err
	}
	parentID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "hexgate-alipan-upload-*")
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "创建上传临时文件失败: %v", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	fullSHA1 := sha1.New()
	written, err := io.Copy(io.MultiWriter(tmp, fullSHA1), reader)
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "缓冲上传流失败: %v", err)
	}
	if fileSize <= 0 {
		fileSize = written
	}

	partSize := calAlipanPartSize(fileSize)
	count := int(math.Ceil(float64(fileSize) / float64(partSize)))
	if count < 1 {
		count = 1
	}

	createBody := map[string]any{
		"drive_id":        driveID,
		"parent_file_id":  parentID,
		"name":            cleanName,
		"type":            "file",
		"check_name_mode": "ignore",
		"part_info_list":  makeAlipanPartInfos(count),
	}

	// Pre-hash rapid upload (ported from OpenList aliyundrive_open/upload.go).
	tryRapid := d.rapidUpload && fileSize > 100*1024
	if tryRapid {
		head := make([]byte, min(int64(1024), fileSize))
		if _, rErr := tmp.ReadAt(head, 0); rErr == nil || errors.Is(rErr, io.EOF) {
			pre := sha1.Sum(head)
			createBody["size"] = fileSize
			createBody["pre_hash"] = strings.ToUpper(hex.EncodeToString(pre[:]))
		}
	}

	var createResp alipanCreateResp
	apiErr, err := d.request(ctx, "/adrive/v1.0/openFile/create", createBody, &createResp)
	if err != nil {
		if tryRapid && apiErr != nil && apiErr.Code == "PreHashMatched" {
			delete(createBody, "pre_hash")
			proof, pErr := calAlipanProofCode(d.getAccessToken(), tmp, fileSize)
			if pErr != nil {
				return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "计算秒传校验码失败: %v", pErr)
			}
			createBody["proof_version"] = "v1"
			createBody["content_hash_name"] = "sha1"
			createBody["content_hash"] = strings.ToUpper(hex.EncodeToString(fullSHA1.Sum(nil)))
			createBody["proof_code"] = proof
			if _, err = d.request(ctx, "/adrive/v1.0/openFile/create", createBody, &createResp); err != nil {
				return err
			}
		} else {
			return err
		}
	}

	if !createResp.RapidUpload {
		var offset int64
		for i, part := range createResp.PartInfoList {
			length := min(partSize, fileSize-offset)
			if length < 0 {
				length = 0
			}
			sr := io.NewSectionReader(tmp, offset, length)
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, part.UploadURL, sr)
			if err != nil {
				return err
			}
			req.ContentLength = length
			resp, err := d.httpClient.Do(req)
			if err != nil {
				return wrapAlipanErr(fmt.Sprintf("上传分片 %d 失败", i+1), err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusConflict {
				return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "上传分片 %d 返回 HTTP %d", i+1, resp.StatusCode)
			}
			offset += length
		}
		if _, err := d.request(ctx, "/adrive/v1.0/openFile/complete", map[string]any{
			"drive_id":  driveID,
			"file_id":   createResp.FileID,
			"upload_id": createResp.UploadID,
		}, nil); err != nil {
			return err
		}
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) ResolveStream(ctx context.Context, ref, _ string) (*vfsplugin.StreamResolution, error) {
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	fileID, resolvedPath, err := d.resolveRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	var resp struct {
		URL        string            `json:"url"`
		Expiration string            `json:"expiration"`
		StreamsURL map[string]string `json:"streamsUrl"`
	}
	if _, err := d.request(ctx, "/adrive/v1.0/openFile/getDownloadUrl", map[string]any{
		"drive_id":   driveID,
		"file_id":    fileID,
		"expire_sec": 14400,
	}, &resp); err != nil {
		return nil, err
	}
	u := strings.TrimSpace(resp.URL)
	if u == "" && len(resp.StreamsURL) > 0 {
		u = strings.TrimSpace(firstNonEmpty(resp.StreamsURL["mov"], resp.StreamsURL["jpeg"]))
	}
	if u == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "阿里云盘返回空下载链接")
	}
	fileName := baseNameFromPath(resolvedPath)
	if fileName == "" {
		d.mu.RLock()
		fileName = d.idNameCache[fileID]
		d.mu.RUnlock()
	}
	return &vfsplugin.StreamResolution{
		URL:         u,
		FileName:    fileName,
		Ref:         fileID,
		Mode:        d.streamMode,
		InsecureTLS: d.insecureTLS,
		CacheTTLSec: 600,
		Account:     d.name,
		DriverType:  "alipan",
	}, nil
}

func baseNameFromPath(p string) string {
	clean := strings.TrimSpace(p)
	if clean == "" || clean == "/" {
		return ""
	}
	base := path.Base(clean)
	if base == "." || base == "/" {
		return ""
	}
	return base
}

func (d *Driver) ExecuteAction(ctx context.Context, actionID string, _ map[string]any) (*vfsplugin.ActionResponse, error) {
	if strings.TrimSpace(actionID) != "account_info" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的操作: %s", actionID)
	}
	driveID, err := d.ensureDriveID(ctx)
	if err != nil {
		return nil, err
	}
	space, sErr := d.GetSpaceInfo(ctx)
	d.mu.RLock()
	uid := d.userID
	nick := d.nickName
	d.mu.RUnlock()

	data := map[string]any{
		"user_id":    uid,
		"nick_name":  nick,
		"drive_id":   driveID,
		"drive_type": d.driveType,
	}
	if sErr == nil && space != nil {
		data["total_size"] = space.TotalSize
		data["used_size"] = space.UsedSize
	}
	return &vfsplugin.ActionResponse{
		OK:      true,
		Message: fmt.Sprintf("阿里云盘账号: %s (Drive: %s)", firstNonEmpty(nick, uid), driveID),
		Data:    data,
	}, nil
}

func (d *Driver) clearPathCache() {
	d.mu.Lock()
	rootID := d.effectiveRoot
	resolved := d.resolvedRoot
	d.pathIDCache = make(map[string]string)
	d.idNameCache = make(map[string]string)
	if resolved {
		d.pathIDCache["/"] = rootID
	}
	d.mu.Unlock()
}

func alipanFileToEntry(f alipanFile, parentPath string) vfsplugin.Entry {
	name := firstNonEmpty(f.Name, f.FileName)
	fullPath := ""
	if parentPath != "" && name != "" {
		fullPath = vfsplugin.CleanPath(path.Join(parentPath, name))
	}
	mod := f.UpdatedAt.Unix()
	if f.UpdatedAt.IsZero() {
		mod = 0
	}
	ctime := f.CreatedAt.Unix()
	if f.CreatedAt.IsZero() {
		ctime = 0
	}
	return vfsplugin.Entry{
		ID:         f.FileID,
		ParentID:   f.ParentFileID,
		Name:       name,
		Path:       fullPath,
		Size:       f.Size,
		IsDir:      strings.EqualFold(f.Type, "folder"),
		ModTime:    mod,
		CreateTime: ctime,
		Hash:       f.ContentHash,
		Ref:        f.FileID,
		ThumbURL:   f.Thumbnail,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func sortEntries(entries []vfsplugin.Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

func mapAlipanAPIError(status int, apiErr alipanErrResp) error {
	code := strings.TrimSpace(apiErr.Code)
	msg := firstNonEmpty(apiErr.Message, code, fmt.Sprintf("HTTP %d", status))
	switch {
	case status == http.StatusUnauthorized || code == "AccessTokenInvalid" || code == "AccessTokenExpired" || code == "RefreshTokenInvalid":
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "阿里云盘鉴权失败: %s", msg)
	case status == http.StatusTooManyRequests || code == "TooManyRequests":
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "阿里云盘接口限流: %s", msg)
	case status == http.StatusNotFound || code == "NotFound.File" || code == "NotFound.FileId":
		return vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", msg)
	case status == http.StatusForbidden:
		return vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "阿里云盘拒绝访问: %s", msg)
	default:
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "阿里云盘接口错误: %s", msg)
	}
}

func wrapAlipanErr(prefix string, err error) error {
	if err == nil {
		return nil
	}
	var pe *vfsplugin.PluginError
	if errors.As(err, &pe) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return vfsplugin.NewError(vfsplugin.ErrCodeTimeout, "%s: %v", prefix, err)
	}
	if errors.Is(err, context.Canceled) {
		return vfsplugin.NewError(vfsplugin.ErrCodeCanceled, "%s: %v", prefix, err)
	}
	return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %v", prefix, err)
}
