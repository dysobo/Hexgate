package main

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	guangyaclient "github.com/BugGeeker/guangyaclient-go"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

// Config configures a GuangYaPan driver backed by github.com/BugGeeker/guangyaclient-go.
type Config struct {
	ID           string
	Name         string
	RootPath     string
	RootFolderID string
	AccessToken  string
	RefreshToken string
	DeviceID     string
	StreamMode   string
	InsecureTLS  bool
	StateDir     string
	HTTPClient   *http.Client // optional override for testing
}

type guangyaTokenState struct {
	AccessToken    string    `json:"access_token"`
	RefreshToken   string    `json:"refresh_token"`
	DeviceID       string    `json:"device_id"`
	TokenExpiresAt time.Time `json:"token_expires_at"`
}

// Driver implements vfsplugin.Instance and optional capabilities for GuangYaPan.
type Driver struct {
	id           string
	name         string
	client       *guangyaclient.Client
	rootPath     string
	rootFolderID string
	streamMode   vfsplugin.StreamMode
	insecureTLS  bool
	statePath    string

	mu            sync.RWMutex
	pathIDCache   map[string]string
	idNameCache   map[string]string
	resolvedRoot  bool
	effectiveRoot string
	lastSavedPair string
}

// NewDriver constructs a GuangYaPan plugin instance.
func NewDriver(cfg Config) (*Driver, error) {
	accessTok := strings.TrimSpace(cfg.AccessToken)
	refreshTok := strings.TrimSpace(cfg.RefreshToken)
	if accessTok == "" && refreshTok == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "光鸭云盘需提供 Refresh Token 或 Access Token（可通过扫码授权获取）")
	}

	deviceID := strings.TrimSpace(cfg.DeviceID)
	if deviceID == "" {
		deviceID = guangyaclient.GenerateDID()
	}

	cli := guangyaclient.NewClient(accessTok, refreshTok, deviceID)
	if cfg.HTTPClient != nil {
		cli.HTTP = cfg.HTTPClient
	} else {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if cfg.InsecureTLS {
			if transport.TLSClientConfig == nil {
				transport.TLSClientConfig = &tls.Config{}
			} else {
				transport.TLSClientConfig = transport.TLSClientConfig.Clone()
			}
			transport.TLSClientConfig.InsecureSkipVerify = true
		}
		cli.HTTP = &http.Client{Timeout: 60 * time.Second, Transport: transport}
	}

	mode := vfsplugin.StreamModeRedirect
	if strings.EqualFold(strings.TrimSpace(cfg.StreamMode), string(vfsplugin.StreamModeProxy)) {
		mode = vfsplugin.StreamModeProxy
	}

	stateDir := strings.TrimSpace(cfg.StateDir)
	if stateDir == "" {
		stateDir = strings.TrimSpace(os.Getenv("HEXGATE_PLUGIN_STATE_DIR"))
	}
	statePath := ""
	if stateDir != "" {
		key := strings.TrimSpace(cfg.ID)
		if key == "" {
			key = strings.TrimSpace(cfg.Name)
		}
		if key == "" {
			key = deviceID
		}
		statePath = filepath.Join(stateDir, "guangyapan", hashKey(key)+".json")
	}

	d := &Driver{
		id:           strings.TrimSpace(cfg.ID),
		name:         strings.TrimSpace(cfg.Name),
		client:       cli,
		rootPath:     vfsplugin.CleanPath(cfg.RootPath),
		rootFolderID: strings.TrimSpace(cfg.RootFolderID),
		streamMode:   mode,
		insecureTLS:  cfg.InsecureTLS,
		statePath:    statePath,
		pathIDCache:  make(map[string]string),
		idNameCache:  make(map[string]string),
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
	var st guangyaTokenState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	if st.AccessToken != "" && d.client.Token == "" {
		d.client.Token = st.AccessToken
	}
	if st.RefreshToken != "" && d.client.RefreshTokenValue == "" {
		d.client.RefreshTokenValue = st.RefreshToken
	}
	if st.AccessToken != "" && !st.TokenExpiresAt.IsZero() && time.Now().Before(st.TokenExpiresAt) {
		d.client.Token = st.AccessToken
		d.client.TokenExpiresAt = st.TokenExpiresAt
		if st.RefreshToken != "" {
			d.client.RefreshTokenValue = st.RefreshToken
		}
	}
	if st.DeviceID != "" && d.client.DeviceID == "" {
		d.client.DeviceID = st.DeviceID
	}
	d.lastSavedPair = d.client.Token + "|" + d.client.RefreshTokenValue
}

func (d *Driver) persistStateIfChanged() {
	if d.statePath == "" {
		return
	}
	pair := d.client.Token + "|" + d.client.RefreshTokenValue
	if pair == "|" {
		return
	}
	d.mu.Lock()
	if pair == d.lastSavedPair {
		d.mu.Unlock()
		return
	}
	d.lastSavedPair = pair
	d.mu.Unlock()

	st := guangyaTokenState{
		AccessToken:    d.client.Token,
		RefreshToken:   d.client.RefreshTokenValue,
		DeviceID:       d.client.DeviceID,
		TokenExpiresAt: d.client.TokenExpiresAt,
	}
	raw, err := json.MarshalIndent(st, "", "  ")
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

func (d *Driver) ensureToken() error {
	if strings.TrimSpace(d.client.Token) != "" {
		return nil
	}
	if strings.TrimSpace(d.client.RefreshTokenValue) == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "光鸭云盘未配置有效令牌")
	}
	if _, err := d.client.RefreshToken(""); err != nil {
		return wrapGuangyaErr("刷新光鸭访问令牌失败", err)
	}
	d.persistStateIfChanged()
	return nil
}

func (d *Driver) Kind() vfsplugin.Kind { return vfsplugin.Kind("guangyapan") }
func (d *Driver) AccountName() string  { return d.name }

func (d *Driver) LoginCheck(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return wrapGuangyaErr("请求已取消", err)
	}
	if err := d.ensureToken(); err != nil {
		return err
	}
	_, err := d.client.UserInfo()
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("光鸭云盘登录校验失败", err)
	}
	return nil
}

func (d *Driver) GetSpaceInfo(ctx context.Context) (*vfsplugin.SpaceInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, wrapGuangyaErr("请求已取消", err)
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	assets, err := d.client.GetAssets()
	d.persistStateIfChanged()
	if err != nil {
		return nil, wrapGuangyaErr("获取光鸭空间信息失败", err)
	}
	if err := checkRespCode(assets.Code, assets.Msg, "获取光鸭空间信息失败"); err != nil {
		return nil, err
	}
	return &vfsplugin.SpaceInfo{
		TotalSize: assets.Data.TotalSpaceSize,
		UsedSize:  assets.Data.UsedSpaceSize,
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
		d.effectiveRoot = ""
		d.resolvedRoot = true
		d.pathIDCache["/"] = ""
		d.mu.Unlock()
		return "", nil
	}

	entry, err := d.walkPathFrom(ctx, "", "/", d.rootPath)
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

func (d *Driver) listAllInDir(ctx context.Context, parentID string) ([]guangyaclient.FileItem, error) {
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	const pageSize = 100
	var all []guangyaclient.FileItem
	for page := 0; page < 500; page++ {
		if err := ctx.Err(); err != nil {
			return nil, wrapGuangyaErr("列目录已取消", err)
		}
		resp, err := d.client.FSFiles(parentID, page, pageSize, 3, 1, nil, nil, nil, false)
		d.persistStateIfChanged()
		if err != nil {
			return nil, wrapGuangyaErr("获取光鸭文件列表失败", err)
		}
		if err := checkRespCode(resp.Code, resp.Msg, "获取光鸭文件列表失败"); err != nil {
			return nil, err
		}
		all = append(all, resp.Data.List...)
		if len(resp.Data.List) < pageSize {
			break
		}
		if resp.Data.Total > 0 && len(all) >= resp.Data.Total {
			break
		}
	}
	return all, nil
}

func (d *Driver) List(ctx context.Context, dirRef string) ([]vfsplugin.Entry, error) {
	dirID, basePath, err := d.resolveRef(ctx, dirRef)
	if err != nil {
		return nil, err
	}
	items, err := d.listAllInDir(ctx, dirID)
	if err != nil {
		return nil, err
	}

	entries := make([]vfsplugin.Entry, 0, len(items))
	d.mu.Lock()
	for _, it := range items {
		e := fileItemToEntry(it, basePath)
		entries = append(entries, e)
		if basePath != "" && e.Path != "" {
			d.pathIDCache[e.Path] = it.FileID
		}
		if it.FileName != "" {
			d.idNameCache[it.FileID] = it.FileName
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

		items, err := d.listAllInDir(ctx, curID)
		if err != nil {
			return nil, err
		}
		var matched *guangyaclient.FileItem
		d.mu.Lock()
		for i := range items {
			it := &items[i]
			p := vfsplugin.CleanPath(path.Join(curPath, it.FileName))
			d.pathIDCache[p] = it.FileID
			if it.FileName != "" {
				d.idNameCache[it.FileID] = it.FileName
			}
			if it.FileName == seg {
				matched = it
			}
		}
		d.mu.Unlock()

		if matched == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", targetClean)
		}
		e := fileItemToEntry(*matched, curPath)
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
	if err := ctx.Err(); err != nil {
		return nil, wrapGuangyaErr("请求已取消", err)
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	cleanID := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(id), "id:"))
	if cleanID == "" {
		return d.StatByPath(ctx, "/")
	}
	resp, err := d.client.FSDetail(cleanID)
	d.persistStateIfChanged()
	if err != nil {
		return nil, wrapGuangyaErr("查询光鸭文件详情失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "查询光鸭文件详情失败"); err != nil {
		return nil, err
	}
	fi := resp.Data.FileInfo
	return &vfsplugin.Entry{
		ID:         fi.FileID,
		ParentID:   fi.ParentID,
		Name:       fi.FileName,
		Size:       fi.FileSize,
		IsDir:      fi.ResType == 2,
		ModTime:    normalizeUnixSec(fi.UTime),
		CreateTime: normalizeUnixSec(fi.CTime),
		Hash:       firstNonEmpty(fi.MD5, fi.GCID),
		Ref:        fi.FileID,
		ThumbURL:   fi.Thumbnail,
	}, nil
}

func (d *Driver) MakeDir(ctx context.Context, parentRef, dirName string) (*vfsplugin.Entry, error) {
	cleanName := strings.TrimSpace(dirName)
	if cleanName == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "目录名不能为空")
	}
	parentID, parentPath, err := d.resolveRef(ctx, parentRef)
	if err != nil {
		return nil, err
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	resp, err := d.client.FSCreateDir(cleanName, parentID, false)
	d.persistStateIfChanged()
	if err != nil {
		return nil, wrapGuangyaErr("创建目录失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "创建目录失败"); err != nil {
		return nil, err
	}
	fullPath := ""
	if parentPath != "" {
		fullPath = vfsplugin.CleanPath(path.Join(parentPath, cleanName))
		d.mu.Lock()
		d.pathIDCache[fullPath] = resp.Data.FileID
		d.mu.Unlock()
	}
	return &vfsplugin.Entry{
		ID:         resp.Data.FileID,
		ParentID:   resp.Data.ParentID,
		Name:       firstNonEmpty(resp.Data.FileName, cleanName),
		Path:       fullPath,
		IsDir:      true,
		ModTime:    normalizeUnixSec(resp.Data.UTime),
		CreateTime: normalizeUnixSec(resp.Data.CTime),
		Ref:        resp.Data.FileID,
	}, nil
}

func (d *Driver) Move(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	dstID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	ids, err := d.resolveIDAnys(ctx, refs)
	if err != nil {
		return err
	}
	if err := d.ensureToken(); err != nil {
		return err
	}
	resp, err := d.client.FSMove(ids, dstID)
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("移动文件失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "移动文件失败"); err != nil {
		return err
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Copy(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	dstID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	ids, err := d.resolveIDAnys(ctx, refs)
	if err != nil {
		return err
	}
	if err := d.ensureToken(); err != nil {
		return err
	}
	resp, err := d.client.FSCopy(ids, dstID)
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("复制文件失败", err)
	}
	return checkRespCode(resp.Code, resp.Msg, "复制文件失败")
}

func (d *Driver) Rename(ctx context.Context, ref, newName string) error {
	cleanName := strings.TrimSpace(newName)
	if cleanName == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "新名称不能为空")
	}
	id, _, err := d.resolveRef(ctx, ref)
	if err != nil {
		return err
	}
	if err := d.ensureToken(); err != nil {
		return err
	}
	resp, err := d.client.FSRename(id, cleanName)
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("重命名失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "重命名失败"); err != nil {
		return err
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Delete(ctx context.Context, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	ids, err := d.resolveIDAnys(ctx, refs)
	if err != nil {
		return err
	}
	if err := d.ensureToken(); err != nil {
		return err
	}
	resp, err := d.client.FSRecycle(ids)
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("删除文件失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "删除文件失败"); err != nil {
		return err
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Search(ctx context.Context, keyword, dirRef string) ([]vfsplugin.Entry, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	parentID := ""
	if strings.TrimSpace(dirRef) != "" {
		if id, _, err := d.resolveRef(ctx, dirRef); err == nil {
			parentID = id
		}
	}
	resp, err := d.client.SearchFiles(kw, 0, 100, parentID)
	d.persistStateIfChanged()
	if err != nil {
		return nil, wrapGuangyaErr("搜索文件失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "搜索文件失败"); err != nil {
		return nil, err
	}
	out := make([]vfsplugin.Entry, 0, len(resp.Data.List))
	for _, it := range resp.Data.List {
		out = append(out, fileItemToEntry(it, ""))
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
		items, err := d.listAllInDir(ctx, cur.id)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			e := fileItemToEntry(it, cur.path)
			out = append(out, e)
			if e.IsDir {
				queue = append(queue, qItem{id: it.FileID, path: e.Path})
			}
		}
	}
	return out, nil
}

func (d *Driver) UploadStream(ctx context.Context, dstDirRef, fileName string, fileSize int64, reader io.Reader) error {
	cleanName := strings.TrimSpace(fileName)
	if cleanName == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "文件名不能为空")
	}
	parentID, _, err := d.resolveRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	if err := d.ensureToken(); err != nil {
		return err
	}

	tmp, err := os.CreateTemp("", "hexgate-guangya-upload-*")
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "创建上传临时文件失败: %v", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	h := md5.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), reader)
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "读取上传流失败: %v", err)
	}
	_ = tmp.Close()
	if fileSize <= 0 {
		fileSize = written
	}
	md5Hex := ""
	if fileSize < 1024*1024 {
		md5Hex = hex.EncodeToString(h.Sum(nil))
	}

	tokResp, err := d.client.UploadToken(cleanName, fileSize, parentID, md5Hex)
	d.persistStateIfChanged()
	if err != nil {
		return wrapGuangyaErr("获取光鸭上传令牌失败", err)
	}
	if err := checkRespCode(tokResp.Code, tokResp.Msg, "获取光鸭上传令牌失败"); err != nil {
		return err
	}
	taskID := strings.TrimSpace(tokResp.Data.TaskID)
	if taskID == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "光鸭上传令牌缺少 taskId")
	}

	flashResp, err := d.client.CheckCanFlashUpload(taskID, tmpPath)
	if err != nil {
		return wrapGuangyaErr("检查光鸭秒传失败", err)
	}
	if err := checkRespCode(flashResp.Code, flashResp.Msg, "检查光鸭秒传失败"); err != nil {
		return err
	}

	if !flashResp.Data.CanFlashUpload {
		ct := mime.TypeByExtension(filepath.Ext(cleanName))
		if ct == "" {
			ct = "application/octet-stream"
		}
		if _, err := d.client.CDNUpload(tmpPath, tokResp.Data, ct, 5*1024*1024); err != nil {
			return wrapGuangyaErr("上传文件分片到光鸭 OSS 失败", err)
		}
	}

	for attempt := 0; attempt < 8; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return wrapGuangyaErr("等待上传合并超时", ctx.Err())
			case <-time.After(2 * time.Second):
			}
		}
		infoResp, err := d.client.UploadInfo(taskID)
		if err != nil {
			return wrapGuangyaErr("查询光鸭上传状态失败", err)
		}
		if infoResp.Code == 147 || infoResp.Msg == "文件上传中" {
			continue
		}
		if err := checkRespCode(infoResp.Code, infoResp.Msg, "查询光鸭上传状态失败"); err != nil {
			return err
		}
		d.clearPathCache()
		return nil
	}
	return vfsplugin.NewError(vfsplugin.ErrCodeTimeout, "光鸭上传合并超时 (taskId=%s)", taskID)
}

func (d *Driver) ResolveStream(ctx context.Context, ref, _ string) (*vfsplugin.StreamResolution, error) {
	if err := ctx.Err(); err != nil {
		return nil, wrapGuangyaErr("请求已取消", err)
	}
	fileID, resolvedPath, err := d.resolveRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if fileID == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "无效的光鸭文件标识")
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}

	resp, err := d.client.DownloadURL(fileID)
	d.persistStateIfChanged()
	if err != nil {
		return nil, wrapGuangyaErr("获取光鸭下载直链失败", err)
	}
	if err := checkRespCode(resp.Code, resp.Msg, "获取光鸭下载直链失败"); err != nil {
		return nil, err
	}
	u := strings.TrimSpace(resp.Data.SignedURL)
	if u == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "光鸭云盘返回空下载链接")
	}
	ttl := resp.Data.URLDuration
	if ttl <= 0 {
		ttl = 600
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
		CacheTTLSec: ttl,
		Account:     d.name,
		DriverType:  "guangyapan",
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

func (d *Driver) ExecuteAction(ctx context.Context, actionID string, params map[string]any) (*vfsplugin.ActionResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, wrapGuangyaErr("请求已取消", err)
	}
	if err := d.ensureToken(); err != nil {
		return nil, err
	}
	switch strings.TrimSpace(actionID) {
	case "account_info":
		user, err := d.client.UserInfo()
		d.persistStateIfChanged()
		if err != nil {
			return nil, wrapGuangyaErr("获取光鸭用户信息失败", err)
		}
		assets, aErr := d.client.GetAssets()
		data := map[string]any{
			"sub":          user.Subject,
			"name":         user.Name,
			"phone_number": user.PhoneNumber,
		}
		if aErr == nil && assets.Code == 0 {
			data["total_space"] = assets.Data.TotalSpaceSize
			data["used_space"] = assets.Data.UsedSpaceSize
			data["vip_status"] = assets.Data.VIPStatus
			data["svip_status"] = assets.Data.SVIPStatus
			data["free_direct_traffic"] = assets.Data.FreeDirectLinkTraffic
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("光鸭账号: %s", firstNonEmpty(user.Name, user.PhoneNumber, user.Subject)),
			Data:    data,
		}, nil

	case "offline_download":
		rawURL := extraString(params, "url")
		if rawURL == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "资源链接不能为空")
		}
		parentID := extraString(params, "parent_id")
		if parentID == "" {
			rootID, err := d.resolveEffectiveRoot(ctx)
			if err == nil {
				parentID = rootID
			}
		}
		newName := extraString(params, "new_name")
		resp, err := d.client.CloudCreateTask(nil, rawURL, parentID, newName)
		d.persistStateIfChanged()
		if err != nil {
			return nil, wrapGuangyaErr("提交光鸭云添加任务失败", err)
		}
		if err := checkRespCode(resp.Code, resp.Msg, "提交光鸭云添加任务失败"); err != nil {
			return nil, err
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("光鸭离线任务已提交 (TaskID: %s)", resp.Data.TaskID),
			TaskID:  resp.Data.TaskID,
			Data:    map[string]any{"task_id": resp.Data.TaskID},
		}, nil

	case "offline_tasks":
		var taskIDs []string
		if rawID := extraString(params, "task_id"); rawID != "" {
			taskIDs = []string{rawID}
		}
		limit := 20
		if rawLimit := extraString(params, "limit"); rawLimit != "" {
			if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 && n <= 100 {
				limit = n
			}
		}
		resp, err := d.client.CloudTaskList(1, limit, nil, taskIDs)
		d.persistStateIfChanged()
		if err != nil {
			return nil, wrapGuangyaErr("查询光鸭离线任务失败", err)
		}
		if err := checkRespCode(resp.Code, resp.Msg, "查询光鸭离线任务失败"); err != nil {
			return nil, err
		}
		tasks := make([]map[string]any, 0, len(resp.Data.List))
		for _, item := range resp.Data.List {
			tasks = append(tasks, map[string]any{
				"task_id":    item.TaskID,
				"file_name":  item.FileName,
				"status":     item.Status,
				"total_size": item.TotalSize,
				"err_msg":    item.ErrMsg,
			})
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("共查询到 %d 条光鸭离线任务（总计 %d 条）", len(tasks), resp.Data.Total),
			Data: map[string]any{
				"total": resp.Data.Total,
				"tasks": tasks,
			},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的操作: %s", actionID)
	}
}

func (d *Driver) resolveIDAnys(ctx context.Context, refs []string) ([]any, error) {
	ids := make([]any, 0, len(refs))
	for _, r := range refs {
		id, _, err := d.resolveRef(ctx, r)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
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

func fileItemToEntry(it guangyaclient.FileItem, parentPath string) vfsplugin.Entry {
	fullPath := ""
	if parentPath != "" {
		fullPath = vfsplugin.CleanPath(path.Join(parentPath, it.FileName))
	}
	mod := normalizeUnixSec(it.UTime)
	ctime := normalizeUnixSec(it.CTime)
	if mod == 0 {
		mod = ctime
	}
	return vfsplugin.Entry{
		ID:         it.FileID,
		ParentID:   it.ParentID,
		Name:       it.FileName,
		Path:       fullPath,
		Size:       it.FileSize,
		IsDir:      it.ResType == 2,
		ModTime:    mod,
		CreateTime: ctime,
		Hash:       firstNonEmpty(it.MD5, it.GCID),
		Ref:        it.FileID,
		ThumbURL:   it.Thumbnail,
	}
}

func normalizeUnixSec(v int64) int64 {
	if v > 1_000_000_000_000 {
		return v / 1000
	}
	return v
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

func checkRespCode(code int, msg, prefix string) error {
	if code == 0 {
		return nil
	}
	lower := strings.ToLower(msg)
	switch {
	case code == 401 || strings.Contains(lower, "token") || strings.Contains(lower, "unauthorized"):
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "%s: %s (code=%d)", prefix, msg, code)
	case code == 404 || strings.Contains(lower, "not found") || strings.Contains(msg, "不存在"):
		return vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "%s: %s (code=%d)", prefix, msg, code)
	case code == 429 || strings.Contains(msg, "频繁"):
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "%s: %s (code=%d)", prefix, msg, code)
	default:
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %s (code=%d)", prefix, msg, code)
	}
}

func wrapGuangyaErr(prefix string, err error) error {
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
	msg := err.Error()
	if strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403") {
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "%s: %v", prefix, err)
	}
	if strings.Contains(msg, "HTTP 429") {
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "%s: %v", prefix, err)
	}
	if strings.Contains(msg, "HTTP 404") {
		return vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "%s: %v", prefix, err)
	}
	return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %v", prefix, err)
}
