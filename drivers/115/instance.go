package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	sdkdriver "github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/sdk"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115open"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type instance115 struct {
	cfg     vfsplugin.InstanceConfig
	driver  *p115.Driver115
	plugin  *Plugin115
	role    string
	isGuest bool
}

func newInstance115(plugin *Plugin115, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	if strings.EqualFold(extraString(cfg.Extra, "auth_mode"), "open115") ||
		(extractCookie(cfg) == "" && extraString(cfg.Extra, "refresh_token") != "") {
		return newInstance115Open(plugin, cfg)
	}
	cookie := extractCookie(cfg)
	if cookie == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "115 instance %q missing cookie credential", cfg.Name)
	}
	drv := &p115.Driver115{}
	drv.SetAccountName(strings.TrimSpace(cfg.Name))
	if proxy := strings.TrimSpace(extraString(cfg.Extra, "proxy")); proxy != "" {
		drv.SetProxy(proxy)
	}
	if budget := extraInt(cfg.Extra, "daily_budget"); budget > 0 {
		p115.SetAccountDailyBudget(p115.QuotaKeyForCookie(cookie, cfg.Name), budget)
	}
	raw, _ := json.Marshal(map[string]string{"cookie": cookie})
	if err := drv.FromJSON(raw); err != nil {
		return nil, map115Error("parse 115 cookie", err)
	}
	// Always initialize the underlying SDK client so List/Stat/Upload/ResolveStream work
	// immediately after lazy UpsertInstance without requiring an explicit LoginCheck first.
	drv.InitClients(cookie)
	inst := &instance115{
		cfg:    cfg,
		driver: drv,
		plugin: plugin,
		role:   extractRole(cfg),
	}
	return instance115Uploader{instance115: inst}, nil
}

func extractCookie(cfg vfsplugin.InstanceConfig) string {
	if tok := strings.TrimSpace(cfg.Token); tok != "" {
		return tok
	}
	if c := strings.TrimSpace(extraString(cfg.Extra, "cookie")); c != "" {
		return c
	}
	return ""
}

func extractRole(cfg vfsplugin.InstanceConfig) string {
	role := strings.ToLower(strings.TrimSpace(extraString(cfg.Extra, "role")))
	if role == "" {
		role = "main"
	}
	return role
}

func extraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	v, ok := extra[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func extraBool(extra map[string]any, key string) bool {
	if extra == nil {
		return false
	}
	switch v := extra[key].(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(v))
		return b
	case int:
		return v != 0
	case float64:
		return v != 0
	default:
		return false
	}
}

func extraInt(extra map[string]any, key string) int {
	if extra == nil {
		return 0
	}
	switch v := extra[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return int(n)
	default:
		return 0
	}
}

func extraFloat(extra map[string]any, key string) float64 {
	if extra == nil {
		return 0
	}
	switch v := extra[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		f, _ := v.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f
	default:
		return 0
	}
}

func (i *instance115) Kind() vfsplugin.Kind { return vfsplugin.Kind115 }
func (i *instance115) AccountName() string  { return strings.TrimSpace(i.cfg.Name) }
func (i *instance115) Close() error {
	if i == nil || i.driver == nil {
		return nil
	}
	return i.driver.Close()
}

func (i *instance115) LoginCheck(_ context.Context) error {
	if i.driver == nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "115 driver uninitialized")
	}
	if err := i.driver.LoginCheck(); err != nil {
		return map115Error("115 login check", err)
	}
	return nil
}

func (i *instance115) List(ctx context.Context, dirRef string) ([]vfsplugin.Entry, error) {
	dirID := strings.TrimSpace(dirRef)
	if dirID == "" || dirID == "/" {
		dirID = "0"
	}
	if strings.HasPrefix(dirID, "/") {
		f, err := i.driver.GetFileByPath(ctx, dirID)
		if err != nil {
			return nil, map115Error("stat dir for list", err)
		}
		dirID = f.ID
	}
	files, err := i.driver.ListFiles(ctx, dirID)
	if err != nil {
		return nil, map115Error("list files", err)
	}
	return toPluginEntries(files), nil
}

func (i *instance115) StatByPath(ctx context.Context, cleanPath string) (*vfsplugin.Entry, error) {
	trimmed := strings.TrimSpace(cleanPath)
	if pc, ok := strings.CutPrefix(trimmed, "pickcode:"); ok {
		f, err := i.driver.GetFileByPickCode(ctx, strings.TrimSpace(pc))
		if err != nil {
			return nil, map115Error("stat by pickcode", err)
		}
		return toPluginEntry(f), nil
	}
	f, err := i.driver.GetFileByPath(ctx, cleanPath)
	if err != nil {
		return nil, map115Error("stat by path", err)
	}
	return toPluginEntry(f), nil
}

func (i *instance115) StatByID(ctx context.Context, id string) (*vfsplugin.Entry, error) {
	f, err := i.driver.GetFileInfo(ctx, id)
	if err != nil {
		return nil, map115Error("stat by id", err)
	}
	return toPluginEntry(f), nil
}

func (i *instance115) MakeDir(ctx context.Context, parentRef, dirName string) (*vfsplugin.Entry, error) {
	parentID := strings.TrimSpace(parentRef)
	if parentID == "" || parentID == "/" {
		parentID = "0"
	}
	f, err := i.driver.MakeDir(ctx, parentID, dirName)
	if err != nil {
		return nil, map115Error("mkdir", err)
	}
	return toPluginEntry(f), nil
}

func (i *instance115) Move(ctx context.Context, dstDirRef string, refs ...string) error {
	if err := i.driver.Move(ctx, dstDirRef, refs...); err != nil {
		return map115Error("move", err)
	}
	return nil
}

func (i *instance115) Copy(ctx context.Context, dstDirRef string, refs ...string) error {
	if err := i.driver.Copy(ctx, dstDirRef, refs...); err != nil {
		return map115Error("copy", err)
	}
	return nil
}

func (i *instance115) Rename(ctx context.Context, ref, newName string) error {
	if err := i.driver.Rename(ctx, ref, newName); err != nil {
		return map115Error("rename", err)
	}
	return nil
}

func (i *instance115) Delete(ctx context.Context, refs ...string) error {
	if err := i.driver.Delete(ctx, refs...); err != nil {
		return map115Error("delete", err)
	}
	return nil
}

func (i *instance115) ExportTreeEntries(ctx context.Context, dirRef, rootPath string, timeout time.Duration) ([]vfsplugin.Entry, error) {
	dirID := strings.TrimSpace(dirRef)
	if dirID == "" || dirID == "/" {
		dirID = "0"
	}
	files, err := i.driver.ExportDirTreeEntries(ctx, dirID, rootPath, timeout)
	if err != nil {
		return nil, map115Error("export tree", err)
	}
	return toPluginEntries(files), nil
}

func (i *instance115) Search(ctx context.Context, keyword, dirRef string) ([]vfsplugin.Entry, error) {
	files, err := i.driver.Search(ctx, keyword, dirRef)
	if err != nil {
		return nil, map115Error("search", err)
	}
	return toPluginEntries(files), nil
}

func (i *instance115) GetSpaceInfo(ctx context.Context) (*vfsplugin.SpaceInfo, error) {
	info, err := i.driver.GetSpaceInfo(ctx)
	if err != nil {
		return nil, map115Error("space info", err)
	}
	return &vfsplugin.SpaceInfo{
		TotalSize: info.TotalSize,
		UsedSize:  info.UsedSize,
	}, nil
}

func (i *instance115) UploadStream(ctx context.Context, dstDirRef, fileName string, fileSize int64, reader io.ReadSeeker) error {
	return i.uploadFromReader(ctx, dstDirRef, fileName, fileSize, reader)
}

func (i *instance115) uploadStreamIO(ctx context.Context, dstDirRef, fileName string, fileSize int64, reader io.Reader) error {
	if rs, ok := reader.(io.ReadSeeker); ok {
		return i.uploadFromReader(ctx, dstDirRef, fileName, fileSize, rs)
	}
	tmp, err := os.CreateTemp("", "hg115-upload-*")
	if err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "create upload temp file: %v", err)
	}
	defer func() {
		name := tmp.Name()
		_ = tmp.Close()
		_ = os.Remove(name)
	}()
	written, err := copyWithContext(ctx, tmp, reader)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "buffer upload stream: %v", err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "rewind upload stream: %v", err)
	}
	if fileSize <= 0 {
		fileSize = written
	}
	return i.uploadFromReader(ctx, dstDirRef, fileName, fileSize, tmp)
}

func (i *instance115) resolveUploadDirID(ctx context.Context, dstDirRef string) (string, error) {
	dirID := strings.TrimSpace(dstDirRef)
	if dirID == "" || dirID == "/" {
		return "0", nil
	}
	if strings.HasPrefix(dirID, "/") || strings.Contains(dirID, "/") {
		cleanPath := "/" + strings.TrimPrefix(dirID, "/")
		f, err := i.driver.GetFileByPath(ctx, cleanPath)
		if err != nil {
			return "", map115Error("stat upload dir", err)
		}
		if f == nil || strings.TrimSpace(f.ID) == "" {
			return "", vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "upload dir not found: %s", cleanPath)
		}
		return strings.TrimSpace(f.ID), nil
	}
	return dirID, nil
}

func (i *instance115) uploadFromReader(ctx context.Context, dstDirRef, fileName string, fileSize int64, rs io.ReadSeeker) error {
	dirID, err := i.resolveUploadDirID(ctx, dstDirRef)
	if err != nil {
		return err
	}
	if err := i.driver.UploadReader(ctx, dirID, fileName, fileSize, rs); err != nil {
		return map115Error("upload stream", err)
	}
	return nil
}

func (i *instance115) ResolveStream(ctx context.Context, ref, userAgent string) (*vfsplugin.StreamResolution, error) {
	return i.ResolveStreamWithContext(ctx, vfsplugin.StreamRequest{
		InstanceID: i.cfg.ID,
		Ref:        ref,
		UserAgent:  userAgent,
	})
}

func (i *instance115) ResolveStreamWithContext(ctx context.Context, req vfsplugin.StreamRequest) (*vfsplugin.StreamResolution, error) {
	pickCode := strings.TrimSpace(req.PickCode)
	ref := strings.TrimSpace(req.Ref)
	if pickCode == "" {
		if pc, ok := strings.CutPrefix(ref, "pickcode:"); ok {
			pickCode = strings.TrimSpace(pc)
		} else if looksLikePickCode(ref) {
			pickCode = ref
		}
	}
	if pickCode == "" {
		f, err := i.driver.GetFileByPath(ctx, clean115Path(ref))
		if err != nil {
			return nil, map115Error("stat file for stream", err)
		}
		if f == nil || f.PickCode == "" {
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "file pickcode empty for %s", ref)
		}
		pickCode = f.PickCode
		if i.plugin != nil && i.plugin.state != nil {
			i.plugin.state.SetPickCode(clean115Path(ref), pickCode)
		}
	}
	info, err := i.driver.DownloadInfoWithUA(ctx, pickCode, normalizeUserAgent(req.UserAgent))
	if err != nil {
		return nil, map115Error("download info", err)
	}
	if info == nil || strings.TrimSpace(info.URL) == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "empty download url")
	}
	return &vfsplugin.StreamResolution{
		URL:        info.URL,
		FileName:   info.FileName,
		FileSize:   info.FileSize,
		Ref:        pickCode,
		Header:     info.Header,
		Mode:       vfsplugin.StreamModeRedirect,
		Account:    i.AccountName(),
		DriverType: "cookie",
	}, nil
}

// Compile check wrapper adapter matching vfsplugin.Uploader (io.Reader) while internal uses io.ReadSeeker.
type instance115Uploader struct {
	*instance115
}

func (u instance115Uploader) UploadStream(ctx context.Context, dstDirRef, fileName string, fileSize int64, reader io.Reader) error {
	return u.uploadStreamIO(ctx, dstDirRef, fileName, fileSize, reader)
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buf := make([]byte, 128<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, rErr := src.Read(buf)
		if n > 0 {
			wn, wErr := dst.Write(buf[:n])
			total += int64(wn)
			if wErr != nil {
				return total, wErr
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return total, nil
			}
			return total, rErr
		}
	}
}

type instance115Open struct {
	cfg    vfsplugin.InstanceConfig
	driver *p115open.Driver115Open
	plugin *Plugin115
}

func openTokenStateKey(cfg vfsplugin.InstanceConfig) string {
	return firstNonEmptyString(strings.TrimSpace(cfg.ID), strings.TrimSpace(cfg.Name), extraString(cfg.Extra, "client_id"))
}

func newInstance115Open(plugin *Plugin115, cfg vfsplugin.InstanceConfig) (vfsplugin.Instance, error) {
	refreshToken := firstNonEmptyString(cfg.Token, extraString(cfg.Extra, "refresh_token"))
	accessToken := extraString(cfg.Extra, "access_token")
	expiresIn := int64(extraInt(cfg.Extra, "expires_in"))
	obtainedAt := int64(extraInt(cfg.Extra, "token_obtained_at"))

	stateKey := openTokenStateKey(cfg)
	if plugin != nil && plugin.state != nil && stateKey != "" {
		if saved, ok := plugin.state.GetOpenToken(stateKey); ok && saved.RefreshToken != "" &&
			((obtainedAt > 0 && saved.TokenObtainedAt >= obtainedAt) ||
				(obtainedAt == 0 && (refreshToken == "" || saved.RefreshToken == refreshToken))) {
			refreshToken = saved.RefreshToken
			if saved.AccessToken != "" {
				accessToken = saved.AccessToken
			}
			if saved.ExpiresIn > 0 {
				expiresIn = saved.ExpiresIn
			}
			obtainedAt = saved.TokenObtainedAt
		}
	}
	if refreshToken == "" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "115 open instance %q missing refresh_token", cfg.Name)
	}
	clientID := extraString(cfg.Extra, "client_id")
	if clientID == "" {
		clientID = defaultOpen115QRClientID
	}
	d := p115open.NewDriver115OpenWithExpiry(
		clientID,
		refreshToken,
		accessToken,
		expiresIn,
		obtainedAt,
	)
	d.SetAccountName(strings.TrimSpace(cfg.Name))
	if plugin != nil && plugin.state != nil && stateKey != "" {
		d.SetOnTokenRefresh(func(newAT, newRT string) {
			plugin.state.SaveOpenToken(stateKey, openTokenRecord{
				RefreshToken:    newRT,
				AccessToken:     newAT,
				ExpiresIn:       d.GetExpiresIn(),
				TokenObtainedAt: d.GetTokenObtainedAt(),
			})
		})
	}
	return &instance115Open{cfg: cfg, driver: d, plugin: plugin}, nil
}

func (o *instance115Open) Close() error {
	if o == nil || o.driver == nil {
		return nil
	}
	return o.driver.Close()
}

func (o *instance115Open) Kind() vfsplugin.Kind { return vfsplugin.Kind115 }
func (o *instance115Open) AccountName() string  { return strings.TrimSpace(o.cfg.Name) }
func (o *instance115Open) LoginCheck(_ context.Context) error {
	if err := o.driver.LoginCheck(); err != nil {
		return map115Error("115 open login check", err)
	}
	return nil
}
func (o *instance115Open) List(context.Context, string) ([]vfsplugin.Entry, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持目录浏览")
}
func (o *instance115Open) StatByPath(context.Context, string) (*vfsplugin.Entry, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持路径查询")
}
func (o *instance115Open) StatByID(context.Context, string) (*vfsplugin.Entry, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持文件查询")
}
func (o *instance115Open) MakeDir(context.Context, string, string) (*vfsplugin.Entry, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持创建目录")
}
func (o *instance115Open) Move(context.Context, string, ...string) error {
	return vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持移动")
}
func (o *instance115Open) Copy(context.Context, string, ...string) error {
	return vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持复制")
}
func (o *instance115Open) Rename(context.Context, string, string) error {
	return vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持重命名")
}
func (o *instance115Open) Delete(context.Context, ...string) error {
	return vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持删除")
}
func (o *instance115Open) ResolveStream(context.Context, string, string) (*vfsplugin.StreamResolution, error) {
	return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "115 开放平台实例暂不支持取链")
}
func (o *instance115Open) GetSpaceInfo(ctx context.Context) (*vfsplugin.SpaceInfo, error) {
	info, err := o.driver.GetAccountInfo(ctx)
	if err != nil {
		return nil, map115Error("115 open space info", err)
	}
	return &vfsplugin.SpaceInfo{TotalSize: info.TotalSize, UsedSize: info.UsedSize}, nil
}
func (o *instance115Open) ExecuteAction(ctx context.Context, actionID string, _ map[string]any) (*vfsplugin.ActionResponse, error) {
	if strings.TrimSpace(actionID) != "account_info" {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeUnsupported, "unsupported action for open115 instance: %s", actionID)
	}
	info, err := o.driver.GetAccountInfo(ctx)
	if err != nil {
		return nil, map115Error("open115 account info", err)
	}
	return &vfsplugin.ActionResponse{OK: true, Message: "获取 115 开放平台账号信息成功", Data: openAccountInfoData(o.driver, info)}, nil
}

var (
	_ vfsplugin.Instance                  = instance115Uploader{}
	_ vfsplugin.StreamResolverWithContext = instance115Uploader{}
	_ vfsplugin.TreeExporter              = instance115Uploader{}
	_ vfsplugin.Searcher                  = instance115Uploader{}
	_ vfsplugin.Uploader                  = instance115Uploader{}
	_ vfsplugin.SpaceReporter             = instance115Uploader{}
	_ vfsplugin.ActionExecutor            = instance115Uploader{}
	_ vfsplugin.Instance                  = (*instance115Open)(nil)
	_ vfsplugin.SpaceReporter             = (*instance115Open)(nil)
	_ vfsplugin.ActionExecutor            = (*instance115Open)(nil)
)

func toPluginEntry(f *models.File) *vfsplugin.Entry {
	if f == nil {
		return nil
	}
	return &vfsplugin.Entry{
		ID:         f.ID,
		ParentID:   f.CID,
		Name:       f.Name,
		Path:       f.Path,
		Size:       f.Size,
		IsDir:      f.IsDir(),
		ModTime:    f.ModTime,
		CreateTime: f.CreateTime,
		Hash:       f.Sha1,
		Ref:        f.PickCode,
		ThumbURL:   f.ThumbURL,
	}
}

func toPluginEntries(files []models.File) []vfsplugin.Entry {
	out := make([]vfsplugin.Entry, 0, len(files))
	for i := range files {
		out = append(out, *toPluginEntry(&files[i]))
	}
	return out
}

func newCDNHTTPClient(cookieStr, proxyStr string) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	if p := strings.TrimSpace(proxyStr); p != "" {
		if parsed, err := neturl.Parse(p); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	_ = cookieStr
	return &http.Client{
		Transport: transport,
		Timeout:   60 * time.Second,
	}
}

func map115Error(action string, err error) *vfsplugin.PluginError {
	if err == nil {
		return nil
	}
	var pe *vfsplugin.PluginError
	if errors.As(err, &pe) && pe != nil {
		return pe
	}
	if errors.Is(err, context.Canceled) {
		return vfsplugin.NewError(vfsplugin.ErrCodeCanceled, "%s: %v", action, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return vfsplugin.NewError(vfsplugin.ErrCodeTimeout, "%s: %v", action, err)
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case is115SecurityBlockFailure(err):
		return vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "%s: %v", action, err)
	case errors.Is(err, p115.ErrDailyBudgetExceeded) || errors.Is(err, p115.ErrRateLimitCooldown) ||
		strings.Contains(msg, "限流") || strings.Contains(msg, "405") || strings.Contains(msg, "429") ||
		strings.Contains(lower, "rate") || strings.Contains(lower, "cooldown") || strings.Contains(lower, "budget"):
		return vfsplugin.NewError(vfsplugin.ErrCodeRateLimited, "%s: %v", action, err)
	case strings.Contains(msg, "未登录") || strings.Contains(msg, "失效") || strings.Contains(lower, "unauthorized") || strings.Contains(msg, "401"):
		return vfsplugin.NewError(vfsplugin.ErrCodeAuth, "%s: %v", action, err)
	case strings.Contains(msg, "不存在") || strings.Contains(lower, "not found"):
		return vfsplugin.NewError(vfsplugin.ErrCodeNotFound, "%s: %v", action, err)
	default:
		return vfsplugin.NewError(vfsplugin.ErrCodeInternal, "%s: %v", action, err)
	}
}

func is115SecurityBlockFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sdkdriver.ErrRiskBlocked) {
		return true
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	return strings.Contains(msg, "访问的URL可能对网站造成安全威胁") ||
		strings.Contains(msg, "访问被阻断") ||
		strings.Contains(lower, "risk blocked")
}

func looksLikePickCode(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && !strings.Contains(value, "/")
}

func clean115Path(path string) string {
	cleaned := strings.Trim(filepath.Clean(strings.TrimSpace(path)), "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func normalizeUserAgent(ua string) string {
	return strings.TrimSpace(ua)
}

func firstNonEmptyString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func maskLogValue(s string) string {
	if len(s) <= 8 {
		return s
	}
	return fmt.Sprintf("%s...%s", s[:4], s[len(s)-4:])
}
