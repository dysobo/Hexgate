package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	pan123 "github.com/okatu-loli/go-123pan"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

// Config configures a 123pan OpenAPI driver backed by github.com/okatu-loli/go-123pan.
type Config struct {
	ID            string
	Name          string
	BaseURL       string
	RootPath      string
	RootFolderID  string
	ClientID      string
	ClientSecret  string
	Token         string
	UseDirectLink bool
	StreamMode    string
	InsecureTLS   bool
	StateDir      string
}

type tokenState struct {
	ClientIDHash string    `json:"client_id_hash"`
	AccessToken  string    `json:"access_token"`
	ExpiredAt    time.Time `json:"expired_at"`
}

// Driver implements vfsplugin.Instance and optional capabilities for 123pan OpenAPI.
type Driver struct {
	id            string
	name          string
	client        *pan123.Client
	clientID      string
	staticToken   bool
	rootPath      string
	rootFolderID  int64
	hasRootID     bool
	useDirectLink bool
	streamMode    vfsplugin.StreamMode
	insecureTLS   bool
	statePath     string

	mu            sync.RWMutex
	pathIDCache   map[string]int64
	idNameCache   map[int64]string
	resolvedRoot  bool
	effectiveRoot int64
	lastSavedTok  string
}

// NewDriver validates config and constructs a 123pan plugin instance.
func NewDriver(cfg Config) (*Driver, error) {
	token := strings.TrimSpace(cfg.Token)
	clientID := strings.TrimSpace(cfg.ClientID)
	clientSecret := strings.TrimSpace(cfg.ClientSecret)

	if token == "" && (clientID == "" || clientSecret == "") {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "123云盘需填写 Client ID + Client Secret 或 Access Token")
	}

	var rootID int64
	var hasRootID bool
	if rawID := strings.TrimSpace(cfg.RootFolderID); rawID != "" {
		parsedID, err := strconv.ParseInt(rawID, 10, 64)
		if err != nil || parsedID < 0 {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "根目录 ID 无效: %s", rawID)
		}
		rootID = parsedID
		hasRootID = true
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
	httpCli := &http.Client{Timeout: 60 * time.Second, Transport: transport}

	opts := []pan123.Option{
		pan123.WithHTTPClient(httpCli),
		pan123.WithUserAgent("Hexgate-123pan/0.1"),
	}
	if baseURL := strings.TrimSpace(cfg.BaseURL); baseURL != "" {
		opts = append(opts, pan123.WithBaseURL(baseURL))
	}

	var cli *pan123.Client
	staticToken := false
	if token != "" {
		cli = pan123.NewWithToken(token, opts...)
		staticToken = true
	} else {
		cli = pan123.New(clientID, clientSecret, opts...)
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
	if stateDir != "" && !staticToken {
		key := strings.TrimSpace(cfg.ID)
		if key == "" {
			key = strings.TrimSpace(cfg.Name)
		}
		if key == "" {
			key = clientID
		}
		statePath = filepath.Join(stateDir, "123pan", hashKey(key)+".json")
	}

	d := &Driver{
		id:            strings.TrimSpace(cfg.ID),
		name:          strings.TrimSpace(cfg.Name),
		client:        cli,
		clientID:      clientID,
		staticToken:   staticToken,
		rootPath:      vfsplugin.CleanPath(cfg.RootPath),
		rootFolderID:  rootID,
		hasRootID:     hasRootID,
		useDirectLink: cfg.UseDirectLink,
		streamMode:    mode,
		insecureTLS:   cfg.InsecureTLS,
		statePath:     statePath,
		pathIDCache:   make(map[string]int64),
		idNameCache:   make(map[int64]string),
	}
	d.loadCachedToken()
	return d, nil
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func (d *Driver) loadCachedToken() {
	if d.statePath == "" || d.staticToken {
		return
	}
	raw, err := os.ReadFile(d.statePath)
	if err != nil {
		return
	}
	var st tokenState
	if err := json.Unmarshal(raw, &st); err != nil {
		return
	}
	if st.ClientIDHash != hashKey(d.clientID) || strings.TrimSpace(st.AccessToken) == "" {
		return
	}
	if !st.ExpiredAt.IsZero() && time.Until(st.ExpiredAt) <= 15*time.Minute {
		return
	}
	d.client.SetToken(st.AccessToken, st.ExpiredAt)
	d.lastSavedTok = st.AccessToken
}

func (d *Driver) persistTokenIfChanged() {
	if d.statePath == "" || d.staticToken {
		return
	}
	tok, exp := d.client.TokenInfo()
	if tok == "" {
		return
	}
	d.mu.Lock()
	if tok == d.lastSavedTok {
		d.mu.Unlock()
		return
	}
	d.lastSavedTok = tok
	d.mu.Unlock()

	st := tokenState{
		ClientIDHash: hashKey(d.clientID),
		AccessToken:  tok,
		ExpiredAt:    exp,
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

func (d *Driver) Kind() vfsplugin.Kind { return vfsplugin.Kind("123pan") }
func (d *Driver) AccountName() string  { return d.name }

func (d *Driver) LoginCheck(ctx context.Context) error {
	_, err := d.client.User.Info(ctx)
	d.persistTokenIfChanged()
	if err != nil {
		return wrapAPIError("123云盘登录校验失败", err)
	}
	return nil
}

func (d *Driver) GetSpaceInfo(ctx context.Context) (*vfsplugin.SpaceInfo, error) {
	info, err := d.client.User.Info(ctx)
	d.persistTokenIfChanged()
	if err != nil {
		return nil, wrapAPIError("获取 123云盘空间信息失败", err)
	}
	return &vfsplugin.SpaceInfo{
		TotalSize: info.SpacePermanent + info.SpaceTemp,
		UsedSize:  info.SpaceUsed,
	}, nil
}

func (d *Driver) resolveEffectiveRoot(ctx context.Context) (int64, error) {
	d.mu.RLock()
	if d.resolvedRoot {
		id := d.effectiveRoot
		d.mu.RUnlock()
		return id, nil
	}
	d.mu.RUnlock()

	if d.hasRootID {
		d.mu.Lock()
		d.effectiveRoot = d.rootFolderID
		d.resolvedRoot = true
		d.pathIDCache["/"] = d.rootFolderID
		d.mu.Unlock()
		return d.rootFolderID, nil
	}

	if d.rootPath == "/" || d.rootPath == "" {
		d.mu.Lock()
		d.effectiveRoot = 0
		d.resolvedRoot = true
		d.pathIDCache["/"] = 0
		d.mu.Unlock()
		return 0, nil
	}

	entry, err := d.walkPathFrom(ctx, 0, "/", d.rootPath)
	if err != nil {
		return 0, err
	}
	if !entry.IsDir {
		return 0, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "配置的根路径不是目录: %s", d.rootPath)
	}
	id, err := parseFileID(entry.ID)
	if err != nil {
		return 0, err
	}
	d.mu.Lock()
	d.effectiveRoot = id
	d.resolvedRoot = true
	d.pathIDCache["/"] = id
	d.mu.Unlock()
	return id, nil
}

func (d *Driver) resolveDirRef(ctx context.Context, ref string) (int64, string, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" || trimmed == "/" {
		rootID, err := d.resolveEffectiveRoot(ctx)
		return rootID, "/", err
	}
	if id, ok := parseExplicitID(trimmed); ok {
		return id, "", nil
	}
	clean := vfsplugin.CleanPath(trimmed)
	d.mu.RLock()
	cachedID, ok := d.pathIDCache[clean]
	d.mu.RUnlock()
	if ok {
		return cachedID, clean, nil
	}
	entry, err := d.StatByPath(ctx, clean)
	if err != nil {
		return 0, "", err
	}
	id, err := parseFileID(entry.ID)
	if err != nil {
		return 0, "", err
	}
	return id, clean, nil
}

func (d *Driver) resolveAnyRef(ctx context.Context, ref string) (int64, error) {
	id, _, err := d.resolveDirRef(ctx, ref)
	return id, err
}

func (d *Driver) List(ctx context.Context, dirRef string) ([]vfsplugin.Entry, error) {
	dirID, basePath, err := d.resolveDirRef(ctx, dirRef)
	if err != nil {
		return nil, err
	}
	files, err := d.client.File.ListAll(ctx, dirID)
	d.persistTokenIfChanged()
	if err != nil {
		return nil, wrapAPIError("列目录失败", err)
	}

	entries := make([]vfsplugin.Entry, 0, len(files))
	d.mu.Lock()
	for _, f := range files {
		entry := fileInfoToEntry(f, basePath)
		entries = append(entries, entry)
		if basePath != "" && entry.Path != "" {
			d.pathIDCache[entry.Path] = f.FileID
		}
		if f.Filename != "" {
			d.idNameCache[f.FileID] = f.Filename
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
			ID:    strconv.FormatInt(rootID, 10),
			Name:  "/",
			Path:  "/",
			IsDir: true,
			Ref:   strconv.FormatInt(rootID, 10),
		}, nil
	}
	return d.walkPathFrom(ctx, rootID, "/", clean)
}

func (d *Driver) walkPathFrom(ctx context.Context, startID int64, startPath, targetClean string) (*vfsplugin.Entry, error) {
	parts := strings.Split(strings.TrimPrefix(vfsplugin.CleanPath(targetClean), "/"), "/")
	curID := startID
	curPath := vfsplugin.CleanPath(startPath)

	var current *vfsplugin.Entry
	for idx, seg := range parts {
		if seg == "" {
			continue
		}
		nextPath := vfsplugin.CleanPath(path.Join(curPath, seg))

		// Fast path: check cached intermediate directory IDs except for the final segment
		// (we still need full metadata for the final target).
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

		items, err := d.client.File.ListAll(ctx, curID)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("路径解析失败", err)
		}

		var matched *pan123.FileInfo
		d.mu.Lock()
		for i := range items {
			item := &items[i]
			itemPath := vfsplugin.CleanPath(path.Join(curPath, item.Filename))
			d.pathIDCache[itemPath] = item.FileID
			if item.Filename != "" {
				d.idNameCache[item.FileID] = item.Filename
			}
			if item.Filename == seg {
				matched = item
			}
		}
		d.mu.Unlock()

		if matched == nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", targetClean)
		}
		e := fileInfoToEntry(*matched, curPath)
		current = &e
		curID = matched.FileID
		curPath = nextPath
		if idx < len(parts)-1 && !matchedIsDir(matched.Type) {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "路径中间节点不是目录: %s", nextPath)
		}
	}
	if current == nil {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件或目录不存在: %s", targetClean)
	}
	return current, nil
}

func (d *Driver) StatByID(ctx context.Context, id string) (*vfsplugin.Entry, error) {
	fileID, err := parseFileID(id)
	if err != nil {
		return nil, err
	}
	detail, err := d.client.File.Detail(ctx, fileID)
	d.persistTokenIfChanged()
	if err != nil {
		return nil, wrapAPIError("查询文件详情失败", err)
	}
	if detail.Trashed != 0 {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "文件已在回收站: %s", id)
	}
	idStr := strconv.FormatInt(detail.FileID, 10)
	return &vfsplugin.Entry{
		ID:         idStr,
		ParentID:   strconv.FormatInt(detail.ParentFileID, 10),
		Name:       detail.Filename,
		Size:       detail.Size,
		IsDir:      matchedIsDir(detail.Type),
		CreateTime: parse123Time(detail.CreateAt),
		ModTime:    parse123Time(detail.CreateAt),
		Hash:       detail.Etag,
		Ref:        idStr,
	}, nil
}

func (d *Driver) MakeDir(ctx context.Context, parentRef, dirName string) (*vfsplugin.Entry, error) {
	cleanName := strings.TrimSpace(dirName)
	if cleanName == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "目录名不能为空")
	}
	parentID, parentPath, err := d.resolveDirRef(ctx, parentRef)
	if err != nil {
		return nil, err
	}
	dirID, err := d.client.File.Mkdir(ctx, parentID, cleanName)
	d.persistTokenIfChanged()
	if err != nil {
		return nil, wrapAPIError("创建目录失败", err)
	}
	idStr := strconv.FormatInt(dirID, 10)
	fullPath := ""
	if parentPath != "" {
		fullPath = vfsplugin.CleanPath(path.Join(parentPath, cleanName))
		d.mu.Lock()
		d.pathIDCache[fullPath] = dirID
		d.mu.Unlock()
	}
	return &vfsplugin.Entry{
		ID:       idStr,
		ParentID: strconv.FormatInt(parentID, 10),
		Name:     cleanName,
		Path:     fullPath,
		IsDir:    true,
		Ref:      idStr,
	}, nil
}

func (d *Driver) Move(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	dstID, _, err := d.resolveDirRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	ids, err := d.resolveIDs(ctx, refs)
	if err != nil {
		return err
	}
	for start := 0; start < len(ids); start += 100 {
		end := min(start+100, len(ids))
		if err := d.client.File.Move(ctx, ids[start:end], dstID); err != nil {
			d.persistTokenIfChanged()
			return wrapAPIError("移动文件失败", err)
		}
	}
	d.persistTokenIfChanged()
	d.clearPathCache()
	return nil
}

func (d *Driver) Copy(ctx context.Context, dstDirRef string, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	dstID, _, err := d.resolveDirRef(ctx, dstDirRef)
	if err != nil {
		return err
	}
	ids, err := d.resolveIDs(ctx, refs)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := d.client.File.Copy(ctx, id, dstID); err != nil {
			d.persistTokenIfChanged()
			return wrapAPIError("复制文件失败", err)
		}
	}
	d.persistTokenIfChanged()
	return nil
}

func (d *Driver) Rename(ctx context.Context, ref, newName string) error {
	cleanName := strings.TrimSpace(newName)
	if cleanName == "" {
		return vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "新名称不能为空")
	}
	fileID, err := d.resolveAnyRef(ctx, ref)
	if err != nil {
		return err
	}
	err = d.client.File.Rename(ctx, fileID, cleanName)
	d.persistTokenIfChanged()
	if err != nil {
		return wrapAPIError("重命名失败", err)
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) Delete(ctx context.Context, refs ...string) error {
	if len(refs) == 0 {
		return nil
	}
	ids, err := d.resolveIDs(ctx, refs)
	if err != nil {
		return err
	}
	for start := 0; start < len(ids); start += 100 {
		end := min(start+100, len(ids))
		if err := d.client.File.Trash(ctx, ids[start:end]); err != nil {
			d.persistTokenIfChanged()
			return wrapAPIError("删除文件失败", err)
		}
	}
	d.persistTokenIfChanged()
	d.clearPathCache()
	return nil
}

func (d *Driver) Search(ctx context.Context, keyword, dirRef string) ([]vfsplugin.Entry, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	var parentID int64
	if strings.TrimSpace(dirRef) != "" {
		id, _, err := d.resolveDirRef(ctx, dirRef)
		if err == nil {
			parentID = id
		}
	}
	var entries []vfsplugin.Entry
	req := &pan123.FileListRequest{
		ParentFileID: parentID,
		Limit:        100,
		SearchData:   kw,
		SearchMode:   0,
	}
	for pages := 0; pages < 10; pages++ {
		page, err := d.client.File.List(ctx, req)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("搜索文件失败", err)
		}
		for _, f := range page.FileList {
			if f.Trashed != 0 {
				continue
			}
			entries = append(entries, fileInfoToEntry(f, ""))
		}
		if page.LastFileID == -1 || len(page.FileList) == 0 {
			break
		}
		req.LastFileID = page.LastFileID
	}
	return entries, nil
}

func (d *Driver) ExportTreeEntries(ctx context.Context, dirRef, rootPath string, timeout time.Duration) ([]vfsplugin.Entry, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	startID, resolvedPath, err := d.resolveDirRef(ctx, dirRef)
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

	type queueItem struct {
		id   int64
		path string
	}
	queue := []queueItem{{id: startID, path: basePath}}
	var out []vfsplugin.Entry

	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeTimeout, "导出目录树超时: %v", err)
		}
		cur := queue[0]
		queue = queue[1:]

		items, err := d.client.File.ListAll(ctx, cur.id)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("导出目录树失败", err)
		}
		for _, f := range items {
			e := fileInfoToEntry(f, cur.path)
			out = append(out, e)
			if e.IsDir {
				queue = append(queue, queueItem{id: f.FileID, path: e.Path})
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
	parentID, _, err := d.resolveDirRef(ctx, dstDirRef)
	if err != nil {
		return err
	}

	// If caller already provides io.ReaderAt + valid size, upload directly without temp spooling.
	if ra, ok := reader.(io.ReaderAt); ok && fileSize >= 0 {
		_, err := d.client.Upload.UploadFile(ctx, parentID, cleanName, ra, fileSize)
		d.persistTokenIfChanged()
		if err != nil {
			return wrapAPIError("上传文件到 123云盘失败", err)
		}
		d.clearPathCache()
		return nil
	}

	tmp, err := os.CreateTemp("", "hexgate-123pan-upload-*")
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "创建上传临时文件失败: %v", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmp, reader)
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "缓冲上传流失败: %v", err)
	}
	if fileSize <= 0 {
		fileSize = written
	}
	_, err = d.client.Upload.UploadFile(ctx, parentID, cleanName, tmp, fileSize)
	d.persistTokenIfChanged()
	if err != nil {
		return wrapAPIError("上传文件到 123云盘失败", err)
	}
	d.clearPathCache()
	return nil
}

func (d *Driver) ResolveStream(ctx context.Context, ref, _ string) (*vfsplugin.StreamResolution, error) {
	fileID, resolvedPath, err := d.resolveDirRef(ctx, ref)
	if err != nil {
		return nil, err
	}

	var downloadURL string
	if d.useDirectLink {
		if u, uErr := d.client.Link.URL(ctx, fileID); uErr == nil && strings.TrimSpace(u) != "" {
			downloadURL = strings.TrimSpace(u)
		}
	}
	if downloadURL == "" {
		u, err := d.client.File.DownloadInfo(ctx, fileID)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("获取 123云盘下载链接失败", err)
		}
		downloadURL = strings.TrimSpace(u)
	} else {
		d.persistTokenIfChanged()
	}

	if downloadURL == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeInternal, "123云盘返回空下载链接")
	}
	fileName := baseNameFromPath(resolvedPath)
	if fileName == "" {
		d.mu.RLock()
		fileName = d.idNameCache[fileID]
		d.mu.RUnlock()
	}
	return &vfsplugin.StreamResolution{
		URL:         downloadURL,
		FileName:    fileName,
		Ref:         strconv.FormatInt(fileID, 10),
		Mode:        d.streamMode,
		InsecureTLS: d.insecureTLS,
		CacheTTLSec: 600,
		Account:     d.name,
		DriverType:  "123pan",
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
	switch strings.TrimSpace(actionID) {
	case "account_info":
		info, err := d.client.User.Info(ctx)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("获取账号信息失败", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("123云盘账号: %s (UID: %d)", info.Nickname, info.UID),
			Data: map[string]any{
				"uid":            info.UID,
				"nickname":       info.Nickname,
				"head_image":     info.HeadImage,
				"vip":            info.Vip,
				"space_used":     info.SpaceUsed,
				"space_total":    info.SpacePermanent + info.SpaceTemp,
				"direct_traffic": info.DirectTraffic,
			},
		}, nil

	case "offline_download":
		rawURL := extraString(params, "url")
		if rawURL == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "下载链接不能为空")
		}
		req := &pan123.OfflineDownloadRequest{
			URL:      rawURL,
			FileName: extraString(params, "file_name"),
		}
		if rawDir := extraString(params, "dir_id"); rawDir != "" {
			dirID, err := strconv.ParseInt(rawDir, 10, 64)
			if err != nil || dirID < 0 {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "目标目录 ID 无效: %s", rawDir)
			}
			req.DirID = dirID
		}
		taskID, err := d.client.Offline.Download(ctx, req)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("创建离线下载任务失败", err)
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("离线下载任务已提交 (TaskID: %d)", taskID),
			TaskID:  strconv.FormatInt(taskID, 10),
			Data:    map[string]any{"task_id": taskID},
		}, nil

	case "offline_status":
		rawTaskID := extraString(params, "task_id")
		taskID, err := strconv.ParseInt(rawTaskID, 10, 64)
		if err != nil || taskID <= 0 {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "请提供有效的数字离线任务 ID")
		}
		proc, err := d.client.Offline.Process(ctx, taskID)
		d.persistTokenIfChanged()
		if err != nil {
			return nil, wrapAPIError("查询离线下载进度失败", err)
		}
		statusLabel := "进行中"
		switch proc.Status {
		case pan123.OfflineSuccess:
			statusLabel = "已完成"
		case pan123.OfflineFailed:
			statusLabel = "失败"
		case pan123.OfflineRetrying:
			statusLabel = "重试中"
		}
		return &vfsplugin.ActionResponse{
			OK:      true,
			Message: fmt.Sprintf("任务 %d：%s (%.1f%%)", taskID, statusLabel, proc.Process),
			TaskID:  strconv.FormatInt(taskID, 10),
			Data: map[string]any{
				"task_id":      taskID,
				"status":       int(proc.Status),
				"status_label": statusLabel,
				"progress_pct": proc.Process,
			},
		}, nil

	default:
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "不支持的操作: %s", actionID)
	}
}

func (d *Driver) resolveIDs(ctx context.Context, refs []string) ([]int64, error) {
	ids := make([]int64, 0, len(refs))
	for _, r := range refs {
		id, err := d.resolveAnyRef(ctx, r)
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
	d.pathIDCache = make(map[string]int64)
	d.idNameCache = make(map[int64]string)
	if resolved {
		d.pathIDCache["/"] = rootID
	}
	d.mu.Unlock()
}

func parseExplicitID(ref string) (int64, bool) {
	trimmed := strings.TrimSpace(ref)
	if strings.HasPrefix(trimmed, "id:") {
		id, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(trimmed, "id:")), 10, 64)
		return id, err == nil && id >= 0
	}
	if strings.HasPrefix(trimmed, "/") {
		return 0, false
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	return id, err == nil && id >= 0
}

func parseFileID(raw string) (int64, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "id:"))
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id < 0 {
		return 0, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "无效的 123 文件 ID: %s", raw)
	}
	return id, nil
}

func matchedIsDir(typ int) bool { return typ == 1 }

func parse123Time(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func fileInfoToEntry(f pan123.FileInfo, parentPath string) vfsplugin.Entry {
	idStr := strconv.FormatInt(f.FileID, 10)
	fullPath := ""
	if parentPath != "" {
		fullPath = vfsplugin.CleanPath(path.Join(parentPath, f.Filename))
	}
	modTime := parse123Time(f.UpdateAt)
	createTime := parse123Time(f.CreateAt)
	if modTime == 0 {
		modTime = createTime
	}
	return vfsplugin.Entry{
		ID:         idStr,
		ParentID:   strconv.FormatInt(f.ParentFileID, 10),
		Name:       f.Filename,
		Path:       fullPath,
		Size:       f.Size,
		IsDir:      matchedIsDir(f.Type),
		ModTime:    modTime,
		CreateTime: createTime,
		Hash:       f.Etag,
		Ref:        idStr,
	}
}

func sortEntries(entries []vfsplugin.Entry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
}

func wrapAPIError(prefix string, err error) error {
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
	var apiErr *pan123.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 401:
			return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "%s: %s (code=%d)", prefix, apiErr.Message, apiErr.Code)
		case 429:
			return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "%s: %s (code=%d)", prefix, apiErr.Message, apiErr.Code)
		case 5066, 404:
			return vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "%s: %s (code=%d)", prefix, apiErr.Message, apiErr.Code)
		case 5113:
			return vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "%s: %s (code=%d)", prefix, apiErr.Message, apiErr.Code)
		default:
			return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %s (code=%d)", prefix, apiErr.Message, apiErr.Code)
		}
	}
	return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %v", prefix, err)
}
