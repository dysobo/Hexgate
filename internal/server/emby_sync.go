package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/emby"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/httpx"
	"github.com/Qoo-330ml/Hexgate/internal/notification"
)

type strmDeleteWatcher struct {
	configPath string
	fw         *fsnotify.Watcher
	stopCh     chan struct{}
}

var embyStrmWatcher *strmDeleteWatcher
var embyNextPreheatCache sync.Map
var embyPlaybackEventDedupe = newEmbyPlaybackEventDedupe()

type embyNextPreheatEntry struct {
	expiresAt time.Time
}

type embyPlaybackDedupeEntry struct {
	behavior  string
	expiresAt time.Time
}

type embyPlaybackDedupe struct {
	mu      sync.Mutex
	entries map[string]embyPlaybackDedupeEntry
}

func newEmbyPlaybackEventDedupe() *embyPlaybackDedupe {
	return &embyPlaybackDedupe{entries: map[string]embyPlaybackDedupeEntry{}}
}

func startEmbyStrmWatcher() {
	if embyStrmWatcher != nil {
		embyStrmWatcher.stop()
	}
	w, err := newStrmDeleteWatcher(configPath)
	if err != nil {
		logger.Warnf("STRM 删除监听启动失败: %v", err)
		return
	}
	embyStrmWatcher = w
	go w.loop()
	if err := w.reload(); err != nil {
		logger.Warnf("STRM 删除监听加载目录失败: %v", err)
	}
}

func reloadEmbyStrmWatcher() {
	if embyStrmWatcher != nil {
		if err := embyStrmWatcher.reload(); err != nil {
			logger.Warnf("STRM 删除监听重载失败: %v", err)
		}
	}
}

func newStrmDeleteWatcher(configPath string) (*strmDeleteWatcher, error) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &strmDeleteWatcher{configPath: configPath, fw: fw, stopCh: make(chan struct{})}, nil
}

func (w *strmDeleteWatcher) stop() {
	close(w.stopCh)
	_ = w.fw.Close()
}

func (w *strmDeleteWatcher) reload() error {
	cfg, err := gcfg.Load(w.configPath)
	if err != nil {
		return err
	}
	desired := map[string]bool{}
	for _, dir := range strmOutputDirs(cfg) {
		_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err == nil && info != nil && info.IsDir() {
				desired[path] = true
			}
			return nil
		})
	}
	existing := map[string]bool{}
	for _, path := range w.fw.WatchList() {
		existing[path] = true
	}
	for path := range existing {
		if !desired[path] {
			_ = w.fw.Remove(path)
		}
	}
	for path := range desired {
		if !existing[path] {
			_ = w.fw.Add(path)
		}
	}
	return nil
}

func (w *strmDeleteWatcher) loop() {
	for {
		select {
		case <-w.stopCh:
			return
		case event, ok := <-w.fw.Events:
			if !ok {
				return
			}
			if event.Has(fsnotify.Create) {
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					_ = filepath.WalkDir(event.Name, func(p string, d os.DirEntry, walkErr error) error {
						if walkErr == nil && d != nil && d.IsDir() {
							_ = w.fw.Add(p)
						}
						return nil
					})
				}
			}
			if event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				if strings.EqualFold(filepath.Ext(event.Name), ".strm") {
					go notifyEmbyPathRemoved(event.Name)
				}
			}
		case err, ok := <-w.fw.Errors:
			if ok {
				logger.Warnf("STRM 删除监听错误: %v", err)
			}
		}
	}
}

func strmOutputDirs(cfg *gcfg.Config) []string {
	seen := map[string]bool{}
	var dirs []string
	for _, task := range cfg.Strm.Tasks {
		dir := task.OutputDir
		if dir == "" {
			dir = cfg.Strm.OutputDir
		}
		if dir != "" && !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	if cfg.Strm.OutputDir != "" && !seen[cfg.Strm.OutputDir] {
		dirs = append(dirs, cfg.Strm.OutputDir)
	}
	return dirs
}

func notifyEmbyStrmGenerated(cfg *gcfg.Config, outputDir string) {
	embyPath := hexgatePathToEmby(cfg, outputDir)
	if err := notifyEmbyMediaUpdated(cfg, embyPath, "Created"); err != nil {
		hexlog.New("warn", "emby", "emby.refresh_failed").
			Narrative("通知 Emby 刷新媒体库目录「%s」失败", hexlog.PathLeaf(firstNonEmpty(embyPath, outputDir))).
			Group("路径", hexlog.Mono("Emby 路径", firstNonEmpty(embyPath, outputDir))).
			Error(err).
			Emit(store)
	}
}

func notifyEmbyPathRemoved(hexgatePath string) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		return
	}
	embyPath := hexgatePathToEmby(cfg, hexgatePath)
	if err := notifyEmbyMediaUpdated(cfg, embyPath, "Deleted"); err != nil {
		hexlog.New("warn", "emby", "emby.delete_notify_failed").
			Narrative("通知 Emby 移除媒体「%s」失败", hexlog.PathLeaf(firstNonEmpty(embyPath, hexgatePath))).
			Group("路径", hexlog.Mono("Emby 路径", firstNonEmpty(embyPath, hexgatePath))).
			Error(err).
			Emit(store)
	}
}

func notifyEmbyMediaUpdated(cfg *gcfg.Config, embyPath, updateType string) error {
	client := emby.NewClient(cfg.Emby.URL, cfg.Emby.APIKey)
	if !client.Configured() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if strings.TrimSpace(embyPath) != "" {
		folders, err := client.MediaFolders(ctx)
		if err != nil {
			return fmt.Errorf("查询 Emby 媒体库目录失败: %w", err)
		}
		if !embyPathMatchesLibrary(embyPath, folders) {
			return fmt.Errorf("路径 %s 不在任何已配置的 Emby 媒体库内", embyPath)
		}
		return client.MediaUpdated(ctx, embyPath, updateType)
	}
	return client.RefreshLibrary(ctx)
}

func embyPathMatchesLibrary(path string, folders []emby.MediaFolder) bool {
	cleanPath := filepath.Clean(path)
	for _, folder := range folders {
		for _, root := range folder.Paths {
			cleanRoot := filepath.Clean(root)
			if cleanRoot == cleanPath ||
				isFilesystemPathWithin(cleanPath, cleanRoot) ||
				isFilesystemPathWithin(cleanRoot, cleanPath) {
				return true
			}
		}
	}
	return false
}

func isFilesystemPathWithin(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func hexgatePathToEmby(cfg *gcfg.Config, path string) string {
	return mapPath(path, cfg.Emby.HexgateStrmPath, cfg.Emby.EmbyStrmPath)
}

func embyPathToHexgate(cfg *gcfg.Config, path string) string {
	return mapPath(path, cfg.Emby.EmbyStrmPath, cfg.Emby.HexgateStrmPath)
}

func mapPath(path, fromRoot, toRoot string) string {
	path = filepath.Clean(path)
	fromRoot = filepath.Clean(strings.TrimSpace(fromRoot))
	toRoot = filepath.Clean(strings.TrimSpace(toRoot))
	if fromRoot == "" || fromRoot == "." || toRoot == "" || toRoot == "." {
		return path
	}
	rel, err := filepath.Rel(fromRoot, path)
	if err != nil {
		// Handle mixed relative/absolute paths (e.g. "./strm/..." vs "/app/strm").
		absPath, pErr := filepath.Abs(path)
		absFrom, fErr := filepath.Abs(fromRoot)
		if pErr == nil && fErr == nil {
			rel, err = filepath.Rel(absFrom, absPath)
		}
	}
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return filepath.Join(toRoot, rel)
}

func receiveEmbyEvent(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}
	if !cfg.Emby.DeleteSyncEnabled && !cfg.Emby.EventNotifyEnabled && !cfg.Emby.IsPlaybackPreheatEnabled() {
		c.JSON(http.StatusForbidden, gin.H{"error": "Emby 事件接收未启用"})
		return
	}
	key := strings.TrimSpace(c.Query("key"))
	if key == "" {
		key = strings.TrimSpace(c.GetHeader("X-Hexgate-Emby-Key"))
	}
	if !validEmbyEventKey(cfg, key) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "API Key 无效"})
		return
	}
	var payload map[string]any
	_ = c.ShouldBindJSON(&payload)
	eventName := normalizeEmbyEventName(firstPayloadString(payload, "Event", "EventName", "event", "eventName", "NotificationType", "Type"))
	if eventName == "" {
		eventName = normalizeEmbyEventName(c.Query("event"))
	}
	eventName = normalizeEmbyPlaybackProgressEventName(eventName, payload)
	maybePrewarmNextEpisodeFromEvent(cfg, payload)
	maybeEnqueueMediaSegmentFromEvent(cfg, eventName, payload)
	// 播放刚起就停，多半是 302 直链在客户端侧 403（UA 不匹配 / 链接过期），
	// 这里按节流要求 Caddy 侧失效该源的直链缓存，下一次请求重新取链。
	maybeSelfHealCDNCacheOnPlaybackStop(cfg, eventName, payload)
	now := time.Now()
	notified := false
	if cfg.Emby.EventNotifyEnabled && embyEventAllowed(cfg.Emby.EventNotifyEvents, eventName) {
		if shouldNotifyEmbyPlaybackEvent(eventName, payload, now) {
			if msg, ok := buildEmbyEventNotification(c.Request.Context(), cfg, eventName, payload); ok {
				go sendNotificationForEvent(notificationEventForEmbyEvent(eventName), msg)
				notified = true
			}
		}
	} else {
		rememberEmbyPlaybackEvent(eventName, payload, now)
	}

	embyPath := firstEventPath(payload)
	if embyPath == "" {
		embyPath = c.Query("path")
	}
	if eventName == "library.new" || eventName == "library.scan" || eventName == "item.added" {
		go runEmbyShadowSync("Webhook", false)
	}
	if cfg.Emby.DeleteSyncEnabled && embyPath != "" && isEmbyDeleteEvent(eventName) {
		hexgatePath := embyPathToHexgate(cfg, embyPath)
		result, err := handleEmbyDeletedPath(c.Request.Context(), cfg, hexgatePath)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": err.Error(), "data": result})
			return
		}
		if store != nil && store.DB != nil {
			_ = store.DB.Where("path IN ?", []string{embyPath, hexgatePath}).Delete(&database.EmbyShadowEpisode{}).Error
		}
		go reconcileActiveSubscriptionsFromEmby()
		c.JSON(http.StatusOK, gin.H{"message": "Emby 事件已处理", "data": result, "notified": notified, "event": eventName})
		return
	}
	if cfg.Emby.DeleteSyncEnabled && !cfg.Emby.EventNotifyEnabled && embyPath == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "缺少 Emby 文件路径"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Emby 事件已接收", "notified": notified, "event": eventName})
}

func maybePrewarmNextEpisodeFromEvent(cfg *gcfg.Config, payload map[string]any) {
	if cfg == nil || !cfg.Emby.IsPlaybackPreheatEnabled() || !embyConfigured(cfg) {
		return
	}
	progress, ok := embyPlaybackProgressFromPayload(payload)
	if !ok || progress.runtimeTicks <= 0 || float64(progress.positionTicks)/float64(progress.runtimeTicks) < 0.9 {
		return
	}
	itemID := firstNestedString(payload,
		"Item.Id", "Item.ID", "ItemId", "ItemID",
		"NowPlayingItem.Id", "NowPlayingItem.ID",
		"Session.NowPlayingItem.Id", "Session.NowPlayingItem.ID",
	)
	if itemID == "" {
		return
	}
	userID := firstNestedString(payload,
		"User.Id", "User.ID", "UserId", "UserID",
		"Session.UserId", "Session.UserID",
	)
	cacheKey := strings.Join([]string{"next", userID, itemID}, "|")
	if !claimEmbyNextPreheat(cacheKey, 10*time.Minute) {
		return
	}
	go prewarmNextEpisodeByEmbyAPI(context.Background(), cfg, itemID, userID)
}

func shouldNotifyEmbyPlaybackEvent(eventName string, payload map[string]any, now time.Time) bool {
	if !isPlaybackEvent(eventName) {
		return true
	}
	return embyPlaybackEventDedupe.record(eventName, payload, now, true)
}

func rememberEmbyPlaybackEvent(eventName string, payload map[string]any, now time.Time) {
	if !isPlaybackEvent(eventName) {
		return
	}
	embyPlaybackEventDedupe.record(eventName, payload, now, false)
}

func (d *embyPlaybackDedupe) record(eventName string, payload map[string]any, now time.Time, notify bool) bool {
	behavior := embyPlaybackBehavior(eventName)
	if behavior == "" {
		return true
	}
	key := embyPlaybackEventKey(payload)
	if key == "" {
		return true
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	const ttl = 2 * time.Hour
	if existing, ok := d.entries[key]; ok && now.Before(existing.expiresAt) && existing.behavior == behavior {
		existing.expiresAt = now.Add(ttl)
		d.entries[key] = existing
		if notify {
			return false
		}
	}
	d.entries[key] = embyPlaybackDedupeEntry{
		behavior:  behavior,
		expiresAt: now.Add(ttl),
	}
	for k, entry := range d.entries {
		if now.After(entry.expiresAt) {
			delete(d.entries, k)
		}
	}
	return true
}

func embyPlaybackEventKey(payload map[string]any) string {
	user := firstNonEmptyString(
		firstNestedString(payload, "User.Id", "User.ID", "UserId", "UserID", "Session.UserId", "Session.UserID"),
		firstNestedString(payload, "User.Name", "UserName", "Username", "Session.UserName", "Session.Username"),
	)
	item := firstNonEmptyString(
		firstNestedString(payload, "Item.Id", "Item.ID", "ItemId", "ItemID", "NowPlayingItem.Id", "NowPlayingItem.ID", "Session.NowPlayingItem.Id", "Session.NowPlayingItem.ID"),
		firstNestedString(payload, "Item.Name", "ItemName", "ItemTitle", "Name", "Title", "Session.NowPlayingItem.Name"),
		firstEventPath(payload),
	)
	session := firstNestedString(payload,
		"PlaySessionId", "PlaySessionID",
		"Session.PlaySessionId", "Session.PlaySessionID",
		"Session.Id", "Session.ID", "SessionId", "SessionID",
	)
	device := firstNonEmptyString(
		firstNestedString(payload, "DeviceId", "DeviceID", "Session.DeviceId", "Session.DeviceID"),
		firstNestedString(payload, "DeviceName", "Session.DeviceName"),
	)
	parts := nonEmptyPlaybackStrings(user, item, session, device)
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "|")
}

func claimEmbyNextPreheat(key string, ttl time.Duration) bool {
	now := time.Now()
	if cached, ok := embyNextPreheatCache.Load(key); ok {
		entry, _ := cached.(*embyNextPreheatEntry)
		if entry != nil && now.Before(entry.expiresAt) {
			return false
		}
	}
	embyNextPreheatCache.Store(key, &embyNextPreheatEntry{expiresAt: now.Add(ttl)})
	embyNextPreheatCache.Range(func(k, v any) bool {
		entry, _ := v.(*embyNextPreheatEntry)
		if entry == nil || now.After(entry.expiresAt.Add(time.Minute)) {
			embyNextPreheatCache.Delete(k)
		}
		return true
	})
	return true
}

var preheatBackoffDurations = []time.Duration{
	1 * time.Hour,
	6 * time.Hour,
	24 * time.Hour,
	72 * time.Hour,
}

type preheatBackoffEntry struct {
	failures  int
	retryAt   time.Time
	lastError string
}

var preheatBackoff = struct {
	mu      sync.Mutex
	entries map[string]preheatBackoffEntry
	now     func() time.Time
}{
	entries: make(map[string]preheatBackoffEntry),
	now:     time.Now,
}

func shouldSkipPreheatForBackoff(source string) bool {
	source = strings.TrimSpace(source)
	if source == "" {
		return false
	}
	preheatBackoff.mu.Lock()
	defer preheatBackoff.mu.Unlock()
	entry, ok := preheatBackoff.entries[source]
	if !ok {
		return false
	}
	return preheatBackoff.now().Before(entry.retryAt)
}

func recordPreheatResult(source string, err error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return
	}
	preheatBackoff.mu.Lock()
	defer preheatBackoff.mu.Unlock()
	if err == nil {
		delete(preheatBackoff.entries, source)
		return
	}
	entry := preheatBackoff.entries[source]
	idx := entry.failures
	if idx >= len(preheatBackoffDurations) {
		idx = len(preheatBackoffDurations) - 1
	}
	entry.failures++
	entry.retryAt = preheatBackoff.now().Add(preheatBackoffDurations[idx])
	entry.lastError = err.Error()
	preheatBackoff.entries[source] = entry
}

func prewarmNextEpisodeByEmbyAPI(parentCtx context.Context, cfg *gcfg.Config, itemID, userID string) {
	ctx, cancel := context.WithTimeout(parentCtx, 25*time.Second)
	defer cancel()
	current, err := fetchEmbyPreheatItem(ctx, cfg, itemID, userID)
	if err != nil || !strings.EqualFold(current.Type, "Episode") || (current.SeriesID == "" && current.ParentID == "") {
		return
	}
	episodes, err := fetchEmbyPreheatEpisodes(ctx, cfg, firstNonEmpty(current.SeriesID, current.ParentID), userID)
	if err != nil {
		return
	}
	prewarmed := 0
	for _, ep := range episodes {
		if !episodeAfter(current, ep) {
			continue
		}
		source := extractEmbyPreheatSource(cfg, ep)
		if source == "" || shouldSkipPreheatForBackoff(source) {
			continue
		}
		prepErr := requestCaddyPreheat(ctx, cfg, source, userID)
		recordPreheatResult(source, prepErr)
		if prepErr == nil && store != nil {
			hexlog.New("info", "playback", "playback.preheat_next").
				Narrative("已为下一集「%s」触发直链预热", hexlog.PathLeaf(source)).
				Group("预热", hexlog.Mono("路径", source), hexlog.Mono("Emby 媒体 ID", ep.ID)).
				Emit(store)
		}
		prewarmed++
		if prewarmed >= 2 {
			return
		}
	}
}

type embyPreheatAPIItem struct {
	ID                string `json:"Id"`
	Type              string `json:"Type"`
	SeriesID          string `json:"SeriesId"`
	ParentID          string `json:"ParentId"`
	ParentIndexNumber int    `json:"ParentIndexNumber"`
	IndexNumber       int    `json:"IndexNumber"`
	MediaSources      []struct {
		Path string `json:"Path"`
	} `json:"MediaSources"`
}

func fetchEmbyPreheatItem(ctx context.Context, cfg *gcfg.Config, itemID, userID string) (embyPreheatAPIItem, error) {
	var item embyPreheatAPIItem
	uid := strings.TrimSpace(userID)
	if uid == "" {
		uid = embyAdminUserID(ctx, cfg)
	}
	if uid == "" {
		return item, fmt.Errorf("Emby user id is empty")
	}
	body, err := embyAPIGet(ctx, cfg, "/emby/Users/"+url.PathEscape(uid)+"/Items/"+url.PathEscape(itemID), map[string]string{
		"Fields": "MediaSources,UserData",
	})
	if err != nil {
		return item, err
	}
	err = json.Unmarshal(body, &item)
	return item, err
}

func fetchEmbyPreheatEpisodes(ctx context.Context, cfg *gcfg.Config, parentID, userID string) ([]embyPreheatAPIItem, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		uid = embyAdminUserID(ctx, cfg)
	}
	if uid == "" {
		return nil, fmt.Errorf("Emby user id is empty")
	}
	body, err := embyAPIGet(ctx, cfg, "/emby/Users/"+url.PathEscape(uid)+"/Items", map[string]string{
		"ParentId":         parentID,
		"Recursive":        "true",
		"IncludeItemTypes": "Episode",
		"Fields":           "MediaSources,UserData",
		"SortBy":           "ParentIndexNumber,IndexNumber",
		"SortOrder":        "Ascending",
	})
	if err != nil {
		return nil, err
	}
	var result struct {
		Items []embyPreheatAPIItem `json:"Items"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}
	return result.Items, nil
}

func embyAPIGet(ctx context.Context, cfg *gcfg.Config, path string, params map[string]string) ([]byte, error) {
	u, err := url.Parse(strings.TrimRight(cfg.Emby.URL, "/") + path)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("api_key", cfg.Emby.APIKey)
	for key, value := range params {
		q.Set(key, value)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Emby-Token", cfg.Emby.APIKey)
	resp, err := httpx.Default().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, readErr := httpx.ReadAllLimited(resp.Body, httpx.MaxResponseBytes)
	if readErr != nil {
		return nil, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Emby HTTP %d", resp.StatusCode)
	}
	return body, nil
}

func embyAdminUserID(ctx context.Context, cfg *gcfg.Config) string {
	body, err := embyAPIGet(ctx, cfg, "/emby/Users", nil)
	if err != nil {
		return ""
	}
	var users []struct {
		ID     string `json:"Id"`
		Policy struct {
			IsAdministrator bool `json:"IsAdministrator"`
		} `json:"Policy"`
	}
	if err := json.Unmarshal(body, &users); err != nil {
		return ""
	}
	for _, user := range users {
		if user.Policy.IsAdministrator {
			return user.ID
		}
	}
	if len(users) > 0 {
		return users[0].ID
	}
	return ""
}

func episodeAfter(current, candidate embyPreheatAPIItem) bool {
	if candidate.ID == "" || candidate.ID == current.ID {
		return false
	}
	if candidate.ParentIndexNumber != current.ParentIndexNumber {
		return candidate.ParentIndexNumber > current.ParentIndexNumber
	}
	return candidate.IndexNumber > current.IndexNumber
}

func extractEmbyPreheatSource(cfg *gcfg.Config, item embyPreheatAPIItem) string {
	standardHost := standardSTRMHostForServer(cfg.System.Host)
	for _, source := range item.MediaSources {
		if value := extractServer115SourceFromString(source.Path, standardHost); value != "" {
			return value
		}
	}
	return ""
}

func extractServer115SourceFromString(raw, standardHost string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "/strm/api/302" {
		return ""
	}
	if standardHost == "" || !strings.EqualFold(u.Host, standardHost) {
		return ""
	}
	q := u.Query()
	if storage := strings.TrimSpace(q.Get("storage")); storage != "" {
		if path := strings.TrimSpace(q.Get("path")); path != "" {
			return embyServerStorageCacheValue(storage, path)
		}
	}
	if path := q.Get("path"); path != "" {
		return path
	}
	if pickCode := strings.TrimSpace(q.Get("pickcode")); pickCode != "" {
		return "pickcode:" + pickCode
	}
	return ""
}

const embyServerStorageCachePrefix = "storage:"

func embyServerStorageCacheValue(storageName, storagePath string) string {
	name := strings.TrimSpace(storageName)
	path := strings.TrimSpace(storagePath)
	if name == "" || path == "" {
		return ""
	}
	return embyServerStorageCachePrefix + url.QueryEscape(name) + "\x00" + path
}

func embyServerStorageFromCacheValue(value string) (storageName, storagePath string, ok bool) {
	rest, matched := strings.CutPrefix(value, embyServerStorageCachePrefix)
	if !matched {
		return "", "", false
	}
	encodedName, path, found := strings.Cut(rest, "\x00")
	if !found || encodedName == "" || path == "" {
		return "", "", false
	}
	name, err := url.QueryUnescape(encodedName)
	if err != nil || strings.TrimSpace(name) == "" {
		return "", "", false
	}
	return name, path, true
}

func buildCaddyPreheatURL(cfg *gcfg.Config, source, userID string) (url.URL, string, bool, error) {
	host := standardSTRMHostForServer(cfg.System.Host)
	if host == "" {
		return url.URL{}, "", false, fmt.Errorf("system.host is empty")
	}
	u := url.URL{Scheme: "http", Host: "127.0.0.1:2083", Path: "/strm/api/302"}
	q := u.Query()
	isStorage := false
	if storageName, storagePath, ok := embyServerStorageFromCacheValue(source); ok {
		q.Set("storage", storageName)
		q.Set("path", storagePath)
		isStorage = true
	} else if strings.HasPrefix(source, "pickcode:") {
		q.Set("pickcode", strings.TrimPrefix(source, "pickcode:"))
	} else {
		q.Set("path", source)
	}
	if userID != "" {
		q.Set("UserId", userID)
	}
	u.RawQuery = q.Encode()
	return u, host, isStorage, nil
}

func requestCaddyPreheat(ctx context.Context, cfg *gcfg.Config, source, userID string) error {
	u, host, isStorage, err := buildCaddyPreheatURL(cfg, source, userID)
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Host = host
	if isStorage {
		req.Header.Set("Range", "bytes=0-0")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if isStorage {
		if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			return fmt.Errorf("Caddy preheat HTTP %d", resp.StatusCode)
		}
		return nil
	}
	if resp.StatusCode != http.StatusFound {
		return fmt.Errorf("Caddy preheat HTTP %d", resp.StatusCode)
	}
	return nil
}

func standardSTRMHostForServer(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	host = strings.TrimRight(host, "/")
	if !strings.Contains(host, ":") {
		host += ":2083"
	}
	return host
}

func serveEmbyFanart(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}
	filePath, ok := validEmbyFanartPath(cfg, c.Query("path"))
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "public, max-age=86400")
	c.File(filePath)
}

func validEmbyFanartPath(cfg *gcfg.Config, rawPath string) (string, bool) {
	if cfg == nil || !strings.EqualFold(filepath.Base(rawPath), "fanart.jpg") {
		return "", false
	}
	absPath, err := filepath.Abs(filepath.Clean(rawPath))
	if err != nil {
		return "", false
	}
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() {
		return "", false
	}
	for _, root := range strmOutputDirs(cfg) {
		if root == "" {
			continue
		}
		absRoot, err := filepath.Abs(filepath.Clean(root))
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(absRoot, absPath)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return absPath, true
		}
	}
	return "", false
}

func validEmbyEventKey(cfg *gcfg.Config, key string) bool {
	expectedKey := strings.TrimSpace(cfg.System.WebhookAPIKey)
	return expectedKey != "" && subtle.ConstantTimeCompare([]byte(key), []byte(expectedKey)) == 1
}

func firstEventPath(payload map[string]any) string {
	for _, key := range []string{"Path", "path", "ItemPath", "item_path", "FilePath", "file_path"} {
		if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if item, ok := payload["Item"].(map[string]any); ok {
		return firstEventPath(item)
	}
	return ""
}

func firstPayloadString(payload map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := payload[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func nestedPayloadString(payload map[string]any, objectKey string, keys ...string) string {
	if obj, ok := payload[objectKey].(map[string]any); ok {
		return firstPayloadString(obj, keys...)
	}
	return ""
}

func nestedPayloadMap(payload map[string]any, objectKey string) map[string]any {
	if obj, ok := payload[objectKey].(map[string]any); ok {
		return obj
	}
	return nil
}

func normalizeEmbyEventName(event string) string {
	raw := strings.ToLower(strings.TrimSpace(event))
	raw = strings.TrimPrefix(raw, "system.notification.")
	raw = strings.NewReplacer("_", ".", "-", ".", " ", ".", ":", ".").Replace(raw)
	raw = strings.Trim(raw, ".")
	compact := strings.ReplaceAll(raw, ".", "")
	switch {
	case raw == "":
		return ""
	case strings.Contains(compact, "playbackstart") || strings.Contains(compact, "playbackstarted"):
		return "playback.start"
	case strings.Contains(compact, "playbackpause") || strings.Contains(compact, "playbackpaused"):
		return "playback.pause"
	case strings.Contains(compact, "playbackresume") || strings.Contains(compact, "playbackunpause") || strings.Contains(compact, "playbackunpaused"):
		return "playback.resume"
	case strings.Contains(compact, "playbackprogress"):
		return "playback.progress"
	case strings.Contains(compact, "playbackstop") || strings.Contains(compact, "playbackstopped"):
		return "playback.stop"
	case strings.Contains(compact, "itemadded") || strings.Contains(compact, "mediaitemadded") || strings.Contains(compact, "itemcreated"):
		return "library.new"
	case strings.Contains(compact, "itemdeleted") || strings.Contains(compact, "itemremoved") || strings.Contains(compact, "mediaitemremoved"):
		return "library.deleted"
	case strings.Contains(compact, "libraryscan"):
		return "library.scan"
	default:
		return raw
	}
}

func embyEventAllowed(allowed []string, eventName string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, event := range allowed {
		normalized := normalizeEmbyEventName(event)
		if normalized == "*" || normalized == "all" {
			return true
		}
		if normalized == "playback.progress" && (eventName == "playback.pause" || eventName == "playback.resume") {
			return true
		}
		if eventName != "" && normalized == eventName {
			return true
		}
	}
	return false
}

func notificationEventForEmbyEvent(eventName string) string {
	if isPlaybackEvent(eventName) {
		return "playback"
	}
	return "emby"
}

func isEmbyDeleteEvent(eventName string) bool {
	return eventName == "library.deleted" || eventName == "item.deleted" || eventName == "item.removed"
}

func buildEmbyEventNotification(ctx context.Context, cfg *gcfg.Config, eventName string, payload map[string]any) (notification.Message, bool) {
	if eventName == "" {
		eventName = "unknown"
	}
	item := nestedPayloadMap(payload, "Item")
	itemName := ""
	if item != nil {
		itemName = firstPayloadString(item, "Name", "Title", "SeriesName")
	}
	if itemName == "" {
		itemName = firstPayloadString(payload, "ItemName", "ItemTitle", "Name", "Title")
	}
	if itemName == "" {
		itemName = firstEventPath(payload)
	}
	userName := firstPayloadString(payload, "UserName", "Username")
	if userName == "" {
		userName = nestedPayloadString(payload, "User", "Name", "Username")
	}
	if userName == "" {
		userName = nestedPayloadString(payload, "Session", "UserName", "Username")
	}
	deviceName := firstPayloadString(payload, "DeviceName", "Client", "AppName")
	if deviceName == "" {
		deviceName = nestedPayloadString(payload, "Session", "DeviceName", "Client", "ApplicationVersion")
	}
	path := firstEventPath(payload)
	if path != "" {
		path = embyPathToHexgate(cfg, path)
	}

	title := "媒体库事件"
	switch eventName {
	case "playback.start":
		title = "媒体库开始播放"
	case "playback.pause":
		title = "媒体库暂停播放"
	case "playback.resume":
		title = "媒体库恢复播放"
	case "playback.stop":
		title = "媒体库停止播放"
	case "library.new":
		title = "媒体库新资源入库"
	case "library.deleted":
		title = "媒体库资源删除"
	case "library.scan":
		title = "媒体库扫描"
	}

	if isPlaybackEvent(eventName) {
		title = embyPlaybackTitle(eventName)
	}

	var parts []string
	var playbackSession *emby.Session
	if isPlaybackEvent(eventName) {
		playbackSession = embyLiveSessionFromPayload(ctx, cfg, payload)
		title, parts = formatPlaybackEventNotification(eventName, payload, playbackSession, userName, itemName, deviceName, path)
	} else {
		if userName != "" {
			parts = append(parts, "用户: "+userName)
		}
		if itemName != "" {
			parts = append(parts, "资源: "+itemName)
		}
		if deviceName != "" {
			parts = append(parts, "客户端: "+deviceName)
		}
		if path != "" {
			parts = append(parts, "路径: "+path)
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "事件: "+eventName)
	}
	return notification.Message{
		Title:   title,
		Content: strings.Join(parts, "\n"),
		Image:   embyEventImageURL(cfg, payload, playbackSession, path),
	}, true
}

func embyEventImageURL(cfg *gcfg.Config, payload map[string]any, session *emby.Session, mediaPath string) string {
	if imageURL := firstEmbyPayloadImageURL(payload); imageURL != "" {
		if proxyURL := embyImageProxyPublicURL(cfg, imageURL); proxyURL != "" {
			return proxyURL
		}
		return imageURL
	}
	if fanartURL := embyEventFanartURL(cfg, mediaPath); fanartURL != "" {
		return fanartURL
	}
	if cfg == nil || strings.TrimSpace(cfg.Emby.URL) == "" || strings.TrimSpace(cfg.Emby.APIKey) == "" {
		return ""
	}
	client := emby.NewClient(cfg.Emby.URL, cfg.Emby.APIKey)
	posterItemID := embyPosterItemIDFromPayload(payload)
	if session != nil && session.NowPlayingItem != nil {
		posterItemID = embyPosterItemIDFromSessionItem(session.NowPlayingItem)
	}
	if posterItemID == "" {
		return ""
	}
	if proxyURL := embyPosterProxyPublicURL(cfg, posterItemID); proxyURL != "" {
		return proxyURL
	}
	return client.BackdropImageURL(posterItemID)
}

func embyImageProxyPublicURL(cfg *gcfg.Config, imageURL string) string {
	if cfg == nil || strings.TrimSpace(cfg.Emby.URL) == "" {
		return ""
	}
	embyBase, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.Emby.URL), "/"))
	if err != nil {
		return ""
	}
	itemID := embyImageItemIDFromImageURL(embyBase, imageURL)
	if itemID == "" {
		return ""
	}
	return embyPosterProxyPublicURL(cfg, itemID)
}

func embyPosterProxyPublicURL(cfg *gcfg.Config, itemID string) string {
	baseURL := hexgatePublicBaseURL(cfg)
	itemID = strings.TrimSpace(itemID)
	if baseURL == "" || itemID == "" {
		return ""
	}
	return strings.TrimRight(baseURL, "/") + "/api/emby/monitor/poster/" + url.PathEscape(itemID)
}

func embyEventFanartURL(cfg *gcfg.Config, mediaPath string) string {
	baseURL := hexgatePublicBaseURL(cfg)
	if baseURL == "" || strings.TrimSpace(mediaPath) == "" {
		return ""
	}
	fanartPath := findNearestFanart(cfg, mediaPath)
	if fanartPath == "" {
		return ""
	}
	u, err := url.Parse(baseURL + "/api/emby/fanart")
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set("path", fanartPath)
	u.RawQuery = q.Encode()
	return u.String()
}

func findNearestFanart(cfg *gcfg.Config, mediaPath string) string {
	if cfg == nil {
		return ""
	}
	current := filepath.Clean(mediaPath)
	info, err := os.Stat(current)
	if err == nil && !info.IsDir() {
		current = filepath.Dir(current)
	} else if strings.EqualFold(filepath.Ext(current), ".strm") {
		current = filepath.Dir(current)
	}
	for {
		candidate := filepath.Join(current, "fanart.jpg")
		if _, ok := validEmbyFanartPath(cfg, candidate); ok {
			return candidate
		}
		if isStrmOutputRoot(cfg, current) {
			return ""
		}
		parent := filepath.Dir(current)
		if parent == current || parent == "." {
			return ""
		}
		current = parent
	}
}

func isStrmOutputRoot(cfg *gcfg.Config, path string) bool {
	absPath, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	for _, root := range strmOutputDirs(cfg) {
		absRoot, err := filepath.Abs(filepath.Clean(root))
		if err == nil && absPath == absRoot {
			return true
		}
	}
	return false
}

func hexgatePublicBaseURL(cfg *gcfg.Config) string {
	if cfg == nil {
		return ""
	}
	raw := firstNonEmptyString(cfg.System.PublicHost, cfg.System.Host)
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	return fmt.Sprintf("http://%s:%d", raw, serverPort)
}

func firstEmbyPayloadImageURL(payload map[string]any) string {
	for _, path := range []string{
		"BackdropImageUrl",
		"PrimaryImageUrl",
		"ImageUrl",
		"Item.BackdropImageUrl",
		"Item.PrimaryImageUrl",
		"Item.ImageUrl",
	} {
		if imageURL := firstNestedString(payload, path); isHTTPURL(imageURL) {
			return imageURL
		}
	}
	return ""
}

func embyPosterItemIDFromPayload(payload map[string]any) string {
	for _, prefix := range []string{"Item", "NowPlayingItem", "Session.NowPlayingItem"} {
		typ := firstNestedString(payload, prefix+".Type")
		id := firstNestedString(payload, prefix+".Id", prefix+".ID")
		seriesID := firstNestedString(payload, prefix+".SeriesId", prefix+".SeriesID")
		parentThumbID := firstNestedString(payload, prefix+".ParentThumbItemId", prefix+".ParentThumbItemID")
		parentID := firstNestedString(payload, prefix+".ParentId", prefix+".ParentID")
		if strings.EqualFold(typ, "Episode") {
			if posterItemID := firstNonEmptyString(seriesID, parentThumbID, parentID, id); posterItemID != "" {
				return posterItemID
			}
		}
		if posterItemID := firstNonEmptyString(id, seriesID, parentThumbID, parentID); posterItemID != "" {
			return posterItemID
		}
	}
	return firstNestedString(payload, "ItemId", "ItemID", "Id", "ID")
}

func embyPosterItemIDFromSessionItem(item *emby.SessionItem) string {
	if item == nil {
		return ""
	}
	if strings.EqualFold(item.Type, "Episode") {
		return firstNonEmptyString(item.SeriesID, item.ParentThumbItemID, item.ParentID, item.ID)
	}
	return firstNonEmptyString(item.ID, item.SeriesID, item.ParentThumbItemID, item.ParentID)
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.IsAbs() && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isPlaybackEvent(eventName string) bool {
	return eventName == "playback.start" ||
		eventName == "playback.pause" ||
		eventName == "playback.resume" ||
		eventName == "playback.stop"
}

func normalizeEmbyPlaybackProgressEventName(eventName string, payload map[string]any) string {
	if eventName != "playback.progress" {
		return eventName
	}
	if firstNestedBool(payload, "PlayState.IsPaused", "Session.PlayState.IsPaused", "IsPaused") {
		return "playback.pause"
	}
	return "playback.resume"
}

func embyPlaybackBehavior(eventName string) string {
	switch eventName {
	case "playback.start", "playback.resume":
		return "play"
	case "playback.pause":
		return "pause"
	case "playback.stop":
		return "stop"
	default:
		return ""
	}
}

func embyPlaybackTitle(eventName string) string {
	switch eventName {
	case "playback.start":
		return "▶️ 媒体库 · 开始播放"
	case "playback.pause":
		return "⏸️ 媒体库 · 暂停播放"
	case "playback.resume":
		return "▶️ 媒体库 · 恢复播放"
	case "playback.stop":
		return "⏹️ 媒体库 · 停止播放"
	default:
		return "🎬 媒体库 · 播放事件"
	}
}

func formatPlaybackEventNotification(eventName string, payload map[string]any, session *emby.Session, userName, itemName, deviceName, path string) (string, []string) {
	progress, ok := embyPlaybackProgressFromSession(session)
	if !ok {
		progress, ok = embyPlaybackProgressFromPayload(payload)
	}

	titleItem := playbackItemTitle(payload, session, itemName)
	title := strings.TrimSpace(strings.Join(nonEmptyPlaybackStrings(userName+playbackActionLabel(eventName), titleItem), " "))
	if title == "" {
		title = embyPlaybackTitle(eventName)
	}

	var parts []string
	if ok {
		parts = append(parts, progress.percentLabel())
	}
	if formatLine := playbackFormatLine(payload, session, path); formatLine != "" {
		parts = append(parts, formatLine)
	}
	if sizeLine := playbackSizeLine(payload, session); sizeLine != "" {
		parts = append(parts, sizeLine)
	}
	if device := playbackDeviceLabel(payload, session, deviceName); device != "" {
		parts = append(parts, "设备："+device)
	}
	if remoteIP := playbackRemoteIP(payload, session); remoteIP != "" {
		parts = append(parts, "IP："+remoteIP)
	}
	if overview := playbackOverview(payload, session); overview != "" {
		parts = append(parts, "简介："+overview)
	}
	if len(parts) == 0 && path != "" {
		parts = append(parts, "路径："+path)
	}
	return title, parts
}

func playbackActionLabel(eventName string) string {
	switch eventName {
	case "playback.start":
		return "开始播放"
	case "playback.pause":
		return "暂停播放"
	case "playback.resume":
		return "恢复播放"
	case "playback.stop":
		return "停止播放"
	default:
		return "播放"
	}
}

func playbackItemTitle(payload map[string]any, session *emby.Session, fallback string) string {
	seriesName := firstNestedString(payload, "Item.SeriesName", "SeriesName")
	season := firstNestedInt64(payload, "Item.ParentIndexNumber", "ParentIndexNumber")
	episode := firstNestedInt64(payload, "Item.IndexNumber", "IndexNumber")
	year := firstNestedInt64(payload, "Item.ProductionYear", "ProductionYear", "Year")
	if session != nil && session.NowPlayingItem != nil {
		if strings.TrimSpace(session.NowPlayingItem.SeriesName) != "" {
			seriesName = session.NowPlayingItem.SeriesName
		}
		if session.NowPlayingItem.ParentIndexNumber > 0 {
			season = int64(session.NowPlayingItem.ParentIndexNumber)
		}
		if session.NowPlayingItem.IndexNumber > 0 {
			episode = int64(session.NowPlayingItem.IndexNumber)
		}
		if session.NowPlayingItem.ProductionYear > 0 {
			year = int64(session.NowPlayingItem.ProductionYear)
		}
		if fallback == "" {
			fallback = session.NowPlayingItem.Name
		}
	}
	title := strings.TrimSpace(seriesName)
	if title != "" && season > 0 && episode > 0 {
		title = fmt.Sprintf("%s S%02dE%02d", title, season, episode)
	} else if title == "" {
		title = strings.TrimSpace(fallback)
	}
	if year > 0 && !strings.Contains(title, fmt.Sprintf("(%d)", year)) {
		title = fmt.Sprintf("%s (%d)", title, year)
	}
	return title
}

type embyPlaybackProgress struct {
	positionTicks int64
	runtimeTicks  int64
}

func (p embyPlaybackProgress) label() string {
	position := formatEmbyTicks(p.positionTicks)
	if p.runtimeTicks <= 0 {
		return position
	}
	runtime := formatEmbyTicks(p.runtimeTicks)
	percent := int(float64(p.positionTicks) / float64(p.runtimeTicks) * 100)
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	return fmt.Sprintf("%s%s / %s (%d%%)", progressBar(percent), position, runtime, percent)
}

func (p embyPlaybackProgress) percentLabel() string {
	if p.runtimeTicks <= 0 {
		return progressBar(0) + "0.00%"
	}
	percent := float64(p.positionTicks) / float64(p.runtimeTicks) * 100
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	return fmt.Sprintf("%s%.2f%%", progressBar(int(percent)), percent)
}

func embyPlaybackProgressFromPayload(payload map[string]any) (embyPlaybackProgress, bool) {
	position := firstNestedInt64(payload,
		"PlaybackPositionTicks",
		"PositionTicks",
		"CurrentPositionTicks",
		"CurrentPlaybackPositionTicks",
		"MediaPositionTicks",
		"PlayState.PositionTicks",
		"Session.PlayState.PositionTicks",
		"Session.NowPlayingPositionTicks",
	)
	runtime := firstNestedInt64(payload,
		"RunTimeTicks",
		"RuntimeTicks",
		"DurationTicks",
		"Item.RunTimeTicks",
		"Item.RuntimeTicks",
		"Item.DurationTicks",
		"MediaSource.RunTimeTicks",
		"MediaSource.RuntimeTicks",
		"NowPlayingItem.RunTimeTicks",
		"Session.NowPlayingItem.RunTimeTicks",
	)
	if runtime == 0 {
		runtime = firstMediaSourceRunTimeTicks(payload)
	}
	if position <= 0 && runtime <= 0 {
		return embyPlaybackProgress{}, false
	}
	return embyPlaybackProgress{positionTicks: position, runtimeTicks: runtime}, true
}

func embyPlaybackProgressFromSession(session *emby.Session) (embyPlaybackProgress, bool) {
	if session == nil || session.NowPlayingItem == nil {
		return embyPlaybackProgress{}, false
	}
	position := session.PlayState.PositionTicks
	runtime := session.NowPlayingItem.RunTimeTicks
	if position <= 0 && runtime <= 0 {
		return embyPlaybackProgress{}, false
	}
	return embyPlaybackProgress{positionTicks: position, runtimeTicks: runtime}, true
}

func embyPlaybackProgressFromLiveSession(ctx context.Context, cfg *gcfg.Config, payload map[string]any) (embyPlaybackProgress, bool) {
	session := embyLiveSessionFromPayload(ctx, cfg, payload)
	return embyPlaybackProgressFromSession(session)
}

func embyLiveSessionFromPayload(ctx context.Context, cfg *gcfg.Config, payload map[string]any) *emby.Session {
	if cfg == nil || strings.TrimSpace(cfg.Emby.URL) == "" || strings.TrimSpace(cfg.Emby.APIKey) == "" {
		return nil
	}
	queryCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sessions, err := emby.NewClient(cfg.Emby.URL, cfg.Emby.APIKey).Sessions(queryCtx)
	if err != nil {
		return nil
	}
	return bestMatchingEmbySession(payload, sessions)
}

func playbackContainer(payload map[string]any, session *emby.Session, mediaPath string) string {
	if session != nil && session.NowPlayingItem != nil && strings.TrimSpace(session.NowPlayingItem.Container) != "" {
		return strings.TrimSpace(session.NowPlayingItem.Container)
	}
	if container := firstNestedString(payload, "Item.Container", "Container", "MediaSource.Container"); container != "" {
		return container
	}
	if container := firstMediaSourceString(payload, "Container"); container != "" {
		return container
	}
	ext := strings.TrimPrefix(pathpkg.Ext(mediaPath), ".")
	if ext == "" {
		ext = strings.TrimPrefix(pathpkg.Ext(firstEventPath(payload)), ".")
	}
	return ext
}

func playbackFormatLine(payload map[string]any, session *emby.Session, mediaPath string) string {
	container := strings.ToUpper(playbackContainer(payload, session, mediaPath))
	method := playbackMethodLabel(playbackMethod(payload, session))
	switch {
	case container != "" && method != "":
		return container + " · " + method
	case container != "":
		return container + " ·"
	default:
		return method
	}
}

func playbackMethodLine(payload map[string]any, session *emby.Session) string {
	method := playbackMethod(payload, session)
	bitrate := playbackBitrate(payload, session)
	label := playbackMethodLabel(method)
	if label == "" && bitrate <= 0 {
		return ""
	}
	if label == "" {
		label = "播放"
	}
	if bitrate > 0 {
		return strings.TrimSpace(label + " " + formatBitrate(bitrate))
	}
	return label
}

func playbackMethod(payload map[string]any, session *emby.Session) string {
	method := firstNestedString(payload, "PlayState.PlayMethod", "Session.PlayState.PlayMethod", "PlayMethod")
	if session != nil && strings.TrimSpace(session.PlayState.PlayMethod) != "" {
		method = session.PlayState.PlayMethod
	}
	return method
}

func playbackBitrate(payload map[string]any, session *emby.Session) int64 {
	var bitrate int64
	if session != nil {
		if session.NowPlayingItem != nil {
			bitrate = firstPositiveInt64(session.NowPlayingItem.Bitrate, session.NowPlayingItem.BitRate)
		}
	}
	if bitrate <= 0 {
		bitrate = firstNestedInt64(payload, "Item.Bitrate", "Item.BitRate", "Bitrate", "BitRate", "MediaSource.Bitrate", "MediaSource.BitRate")
	}
	if bitrate <= 0 {
		bitrate = firstMediaSourceInt64(payload, "Bitrate", "BitRate")
	}
	return bitrate
}

func playbackMethodLabel(method string) string {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "directplay":
		return "直接播放"
	case "directstream":
		return "直接串流"
	case "transcode":
		return "转码"
	default:
		return strings.TrimSpace(method)
	}
}

func playbackSourceName(cfg *gcfg.Config) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Profile.DisplayName)
}

func playbackSize(payload map[string]any, session *emby.Session) int64 {
	if session != nil && session.NowPlayingItem != nil && session.NowPlayingItem.Size > 0 {
		return session.NowPlayingItem.Size
	}
	if size := firstNestedInt64(payload, "Item.Size", "Size", "MediaSource.Size"); size > 0 {
		return size
	}
	return firstMediaSourceInt64(payload, "Size")
}

func playbackSizeLine(payload map[string]any, session *emby.Session) string {
	size := playbackSize(payload, session)
	bitrate := playbackBitrate(payload, session)
	var details []string
	if size > 0 {
		details = append(details, formatBytes(size))
	}
	if bitrate > 0 {
		details = append(details, formatBitrate(bitrate))
	}
	if len(details) == 0 {
		return ""
	}
	return "大小：" + strings.Join(details, " · ")
}

func playbackDeviceLabel(payload map[string]any, session *emby.Session, fallback string) string {
	client := firstNestedString(payload, "Session.Client", "Client", "AppName")
	device := firstNestedString(payload, "Session.DeviceName", "DeviceName")
	if session != nil {
		if strings.TrimSpace(session.Client) != "" {
			client = session.Client
		}
		if strings.TrimSpace(session.DeviceName) != "" {
			device = session.DeviceName
		}
	}
	if device == "" {
		device = fallback
	}
	if client != "" && device != "" && !sameString(client, device) {
		return client + " · " + device
	}
	if client != "" {
		return client
	}
	return device
}

func playbackRemoteIP(payload map[string]any, session *emby.Session) string {
	remote := firstNestedString(payload, "Session.RemoteEndPoint", "RemoteEndPoint", "RemoteIp", "RemoteIP")
	if session != nil && strings.TrimSpace(session.RemoteEndPoint) != "" {
		remote = session.RemoteEndPoint
	}
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return ""
	}
	if idx := strings.LastIndex(remote, ":"); idx > -1 && strings.Count(remote, ":") == 1 {
		return remote[:idx]
	}
	return remote
}

func playbackOverview(payload map[string]any, session *emby.Session) string {
	if session != nil && session.NowPlayingItem != nil && strings.TrimSpace(session.NowPlayingItem.Overview) != "" {
		return strings.TrimSpace(session.NowPlayingItem.Overview)
	}
	return firstNestedString(payload, "Item.Overview", "Overview", "NowPlayingItem.Overview")
}

func bestMatchingEmbySession(payload map[string]any, sessions []emby.Session) *emby.Session {
	sessionID := firstNestedString(payload, "Session.Id", "SessionId", "SessionID")
	if sessionID != "" {
		for i := range sessions {
			session := &sessions[i]
			if session.NowPlayingItem != nil && sameString(session.ID, sessionID) {
				return session
			}
		}
		return nil
	}
	userName := firstNestedString(payload, "User.Name", "UserName", "Username", "Session.UserName", "Session.Username")
	if userName == "" {
		return nil
	}
	for i := range sessions {
		session := &sessions[i]
		if session.NowPlayingItem != nil && sameString(session.UserName, userName) {
			return session
		}
	}
	return nil
}

func firstNestedInt64(payload map[string]any, paths ...string) int64 {
	for _, path := range paths {
		if value, ok := nestedValue(payload, strings.Split(path, ".")); ok {
			if n, ok := anyInt64(value); ok && n > 0 {
				return n
			}
		}
	}
	return 0
}

func firstNestedString(payload map[string]any, paths ...string) string {
	for _, path := range paths {
		if value, ok := nestedValue(payload, strings.Split(path, ".")); ok {
			if s, ok := value.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstNestedBool(payload map[string]any, paths ...string) bool {
	for _, path := range paths {
		if value, ok := nestedValue(payload, strings.Split(path, ".")); ok {
			if b, ok := value.(bool); ok {
				return b
			}
		}
	}
	return false
}

func firstPositiveInt64(values ...int64) int64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func firstMediaSourceString(payload map[string]any, keys ...string) string {
	for _, source := range mediaSourcePayloads(payload) {
		for _, key := range keys {
			if value, ok := source[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

func firstMediaSourceInt64(payload map[string]any, keys ...string) int64 {
	for _, source := range mediaSourcePayloads(payload) {
		for _, key := range keys {
			if value, ok := source[key]; ok {
				if n, ok := anyInt64(value); ok && n > 0 {
					return n
				}
			}
		}
	}
	return 0
}

func mediaSourcePayloads(payload map[string]any) []map[string]any {
	var sources []map[string]any
	for _, path := range [][]string{{"Item", "MediaSources"}, {"MediaSources"}} {
		value, ok := nestedValue(payload, path)
		if !ok {
			continue
		}
		items, ok := value.([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			if source, ok := item.(map[string]any); ok {
				sources = append(sources, source)
			}
		}
	}
	return sources
}

func nestedValue(current any, path []string) (any, bool) {
	if len(path) == 0 {
		return current, true
	}
	obj, ok := current.(map[string]any)
	if !ok {
		return nil, false
	}
	value, ok := obj[path[0]]
	if !ok {
		return nil, false
	}
	return nestedValue(value, path[1:])
}

func anyInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case int32:
		return int64(v), true
	case float64:
		return int64(v), true
	case float32:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func sameString(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func firstMediaSourceRunTimeTicks(payload map[string]any) int64 {
	for _, source := range mediaSourcePayloads(payload) {
		if n := firstNestedInt64(map[string]any{"MediaSource": source}, "MediaSource.RunTimeTicks", "MediaSource.RuntimeTicks"); n > 0 {
			return n
		}
	}
	return 0
}

func formatEmbyTicks(ticks int64) string {
	if ticks <= 0 {
		return "00:00"
	}
	totalSeconds := ticks / 10000000
	hours := totalSeconds / 3600
	minutes := (totalSeconds % 3600) / 60
	seconds := totalSeconds % 60
	if hours > 0 {
		return fmt.Sprintf("%d:%02d:%02d", hours, minutes, seconds)
	}
	return fmt.Sprintf("%02d:%02d", minutes, seconds)
}

func progressBar(percent int) string {
	const width = 20
	filled := percent * width / 100
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("●", filled) + strings.Repeat("○", width-filled)
}

func formatBitrate(bitrate int64) string {
	if bitrate <= 0 {
		return ""
	}
	mbps := float64(bitrate) / 1000000
	if mbps >= 10 {
		return fmt.Sprintf("%.0fMbps", mbps)
	}
	return fmt.Sprintf("%.2fMbps", mbps)
}

func formatBytes(size int64) string {
	if size <= 0 {
		return ""
	}
	const unit = 1024
	value := float64(size)
	units := []string{"B", "KB", "MB", "GB", "TB"}
	idx := 0
	for value >= unit && idx < len(units)-1 {
		value /= unit
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d%s", size, units[idx])
	}
	return fmt.Sprintf("%.2f%s", value, units[idx])
}

func nonEmptyPlaybackStrings(values ...string) []string {
	var result []string
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			result = append(result, strings.TrimSpace(value))
		}
	}
	return result
}

type embyDeleteResult struct {
	HexgatePath   string `json:"hexgate_path"`
	Remote115Path string `json:"remote_115_path"`
	LocalDeleted  bool   `json:"local_deleted"`
	RemoteDeleted bool   `json:"remote_deleted"`
	RemoteQueued  bool   `json:"remote_queued,omitempty"`
}

func handleEmbyDeletedPath(ctx context.Context, cfg *gcfg.Config, hexgatePath string) (embyDeleteResult, error) {
	result := embyDeleteResult{HexgatePath: hexgatePath}
	if strings.EqualFold(filepath.Ext(hexgatePath), ".strm") {
		allowedRoots := strmOutputDirs(cfg)
		if len(allowedRoots) == 0 || !cleanupPathAllowed(hexgatePath, allowedRoots) {
			return result, fmt.Errorf("拒绝删除 STRM 输出目录之外的文件: %s", hexgatePath)
		}
		storageName, remotePath, strmErr := remoteSourceFromStrmFile(hexgatePath)
		if strmErr != nil && cfg.Emby.DeleteRemote115Enabled {
			return result, fmt.Errorf("解析 STRM 远端来源失败，中止删除以避免残留云端孤儿文件: %w", strmErr)
		}
		result.Remote115Path = remotePath
		if err := os.Remove(hexgatePath); err == nil || os.IsNotExist(err) {
			result.LocalDeleted = true
		} else {
			return result, fmt.Errorf("删除本地 STRM 失败: %w", err)
		}
		if cfg.Emby.DeleteRemote115Enabled && remotePath != "" {
			driverName := storageName
			if driverName == "" {
				if task := findStrmTaskForLocalPath(cfg, hexgatePath); task != nil {
					driverName = task.DriverName
				}
			}
			if cfg.Emby.DelayedDeleteEnabled {
				drv, err := buildDeleteDualDriver(cfg, driverName)
				if err != nil {
					return result, err
				}
				file, err := drv.GetFileByPath(ctx, remotePath)
				if err != nil {
					return result, fmt.Errorf("定位远端文件失败: %w", err)
				}
				if _, err := enqueuePendingRemoteDeletion(ctx, cfg, "emby_sync", driverName, file.ID, remotePath, hexgatePath, file.Size, "Emby 删除联动（延迟回收保护）"); err != nil {
					return result, err
				}
				result.RemoteQueued = true
				if store != nil {
					hexlog.New("info", "emby", "emby.delete_queued").
						Narrative("Emby 删除的「%s」已转入延迟回收池（驱动：%s），等待冷静期后彻底清理", hexlog.PathLeaf(remotePath), firstNonEmpty(driverName, "默认")).
						FlowLabeled("回收关联", hexgatePath, remotePath).
						Group("凭据", hexlog.F("存储驱动", firstNonEmpty(driverName, "默认")), hexlog.Mono("FileID", file.ID)).
						Emit(store)
				}
				return result, nil
			}
			if err := deleteRemote115Path(ctx, cfg, driverName, remotePath); err != nil {
				return result, err
			}
			result.RemoteDeleted = true
		}
		if store != nil {
			remoteStatus := "仅删本地 STRM"
			if result.RemoteDeleted {
				remoteStatus = "已同步删除云端"
			}
			hexlog.New("success", "emby", "emby.delete_synced").
				Narrative("已同步执行 Emby 删除：「%s」（%s）", hexlog.PathLeaf(firstNonEmpty(remotePath, hexgatePath)), remoteStatus).
				FlowLabeled("同步删除", hexgatePath, remotePath).
				Group("结果", hexlog.F("云端状态", remoteStatus)).
				Emit(store)
		}
	}
	return result, nil
}

func remoteSourceFromStrmFile(path string) (string, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	raw := strings.TrimSpace(string(data))
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", err
	}
	q := u.Query()
	return strings.TrimSpace(q.Get("storage")), strings.TrimLeft(q.Get("path"), "/"), nil
}

func remotePathFromStrmFile(path string) (string, error) {
	_, remotePath, err := remoteSourceFromStrmFile(path)
	return remotePath, err
}

func deleteRemote115Path(ctx context.Context, cfg *gcfg.Config, driverName, remotePath string) error {
	drv, err := buildDeleteDualDriver(cfg, driverName)
	if err != nil {
		return err
	}
	file, err := drv.GetFileByPath(ctx, remotePath)
	if err != nil {
		return fmt.Errorf("定位远端文件失败: %w", err)
	}
	return drv.Delete(ctx, file.ID)
}

func findStrmTaskForLocalPath(cfg *gcfg.Config, localPath string) *gcfg.StrmTask {
	for i := range cfg.Strm.Tasks {
		dir := cfg.Strm.Tasks[i].OutputDir
		if dir == "" {
			dir = cfg.Strm.OutputDir
		}
		if isPathWithin(localPath, dir) || filepath.Clean(localPath) == filepath.Clean(dir) {
			return &cfg.Strm.Tasks[i]
		}
	}
	return nil
}

func buildDeleteDualDriver(cfg *gcfg.Config, driverName string) (*dualdriver.DualDriver, error) {
	res, err := dualdriver.ResolveConfiguredDriver(cfg, driverName, dualdriver.ResolveOptions{
		AllowDefault:         true,
		SkipPluginLoginCheck: true,
	})
	if err != nil {
		return nil, err
	}
	return res.Driver, nil
}
