package server

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/notification"
	strmpkg "github.com/Qoo-330ml/Hexgate/internal/strm"
)

var notificationSender = notification.NewSender()

var arrivalCoalescer = notification.NewArrivalCoalescer(5*time.Second, 15*time.Second, func(msg notification.Message) {
	go sendNotificationForEvent("organizer", msg)
})

func enqueueCoalescedArrivalNotification(items ...notification.ArrivalItem) {
	if len(items) == 0 {
		return
	}
	arrivalCoalescer.Add(items...)
}

const errorNotificationAnomalyCooldown = 10 * time.Minute

func initNotificationHook() {
	if store == nil {
		return
	}
	store.SetSystemLogHook(func(level, category, message string, metadata any) {
		for _, topic := range eventTopicsForSystemLogCategory(category) {
			PublishServerEvent(topic, map[string]any{"category": category, "level": level})
		}
		if !shouldNotifySystemLogWithMetadata(level, category, message, metadata) {
			return
		}
		msg := formatSystemLogNotificationWithMetadata(level, category, message, metadata)
		if level == "error" && store != nil && store.DB != nil && store.LogAnomalyThrottles != nil {
			action := ""
			if payload, ok := hexlog.ParsePayload(metadata); ok {
				action = payload.Action
			}
			fp := database.BuildLogAnomalyFingerprint(category, action, message)
			allow, suppressedBefore, err := store.LogAnomalyThrottles.Evaluate(
				store.DB, fp, category, msg.Title, time.Now(), errorNotificationAnomalyCooldown,
			)
			if err == nil && !allow {
				return
			}
			if suppressedBefore > 0 {
				msg.Content = strings.TrimSpace(msg.Content) + fmt.Sprintf("\n（冷却期内已自动折叠 %d 条同类异常告警）", suppressedBefore)
			}
		}
		go sendNotificationForEvent(notificationEventForSystemLog(category, message), msg)
	})
}

func shouldNotifySystemLog(level, category, message string) bool {
	return shouldNotifySystemLogWithMetadata(level, category, message, nil)
}

func shouldNotifySystemLogWithMetadata(level, category, message string, metadata any) bool {
	if level != "success" && level != "error" {
		return false
	}
	if payload, ok := hexlog.ParsePayload(metadata); ok {
		switch payload.Action {
		case "config.saved", "server.started", "organizer.download_triggered", "license.verified":
			return false
		case "emby.shadow_sync":
			if payload.DataInt("saved") == 0 && payload.DataInt("stale") == 0 {
				return false
			}
		}
	}
	msg := strings.TrimSpace(message)
	// 排除配置保存
	if (category == "config" || category == "system") && strings.HasPrefix(msg, "配置已保存") {
		return false
	}
	if category == "organizer" && strings.HasPrefix(msg, "下载完成，已触发本地整理") {
		return false
	}
	// 排除服务启动
	if (category == "server" || category == "system") && strings.HasPrefix(msg, "管理服务器启动") {
		return false
	}
	// 排除许可证验证
	if category == "license" && strings.HasPrefix(msg, "云端激活码验证通过") {
		return false
	}
	if category == "emby" {
		matches := embyShadowScanRe.FindStringSubmatch(msg)
		if len(matches) >= 3 {
			saved, _ := strconv.Atoi(matches[2])
			stale := 0
			if len(matches) > 3 {
				stale, _ = strconv.Atoi(matches[3])
			}
			if saved == 0 && stale == 0 {
				return false
			}
		}
	}
	return true
}

func formatSystemLogNotification(level, category, message string) notification.Message {
	return formatSystemLogNotificationWithMetadata(level, category, message, nil)
}

func formatSystemLogNotificationWithMetadata(level, category, message string, metadata any) notification.Message {
	content := strings.TrimSpace(message)
	if payload, ok := hexlog.ParsePayload(metadata); ok {
		if msg, handled := formatHexlogNotification(level, category, content, payload); handled {
			return msg
		}
	}
	if msg, ok := formatPostShareFailureNotification(level, category, content); ok {
		return msg
	}
	if msg, ok := formatTaskCompletionNotification(level, category, content, metadata); ok {
		return msg
	}
	if msg, ok := formatCustomNotification(category, content, metadata); ok {
		return msg
	}

	title := fmt.Sprintf("%s %s", levelEmoji(level), notificationCategoryTitle(category))
	return notification.Message{Title: title, Content: content}
}

func formatHexlogNotification(level, category, message string, payload *hexlog.Payload) (notification.Message, bool) {
	if payload == nil {
		return notification.Message{}, false
	}
	switch payload.Action {
	case "organizer.post_share_failed":
		if level != "error" {
			return notification.Message{}, false
		}
		errText := firstNonEmpty(payload.DataString("error"), message)
		return notification.Message{
			Title:   "❌ 分享后整理失败",
			Content: "⚠️ 错误：" + errText,
		}, true
	case "strm.post_share_failed":
		if level != "error" {
			return notification.Message{}, false
		}
		errText := firstNonEmpty(payload.DataString("error"), message)
		return notification.Message{
			Title:   "❌ 分享后媒体链接失败",
			Content: "⚠️ 错误：" + errText,
		}, true
	case "upload.complete":
		name := firstNonEmpty(payload.DataString("task_name"), "上传任务")
		titleStatus := "完成"
		if level == "error" || payload.DataInt("failed") > 0 {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📁 本地：%s", payload.DataString("local")),
			fmt.Sprintf("☁️ 远程：%s", payload.DataString("remote")),
			fmt.Sprintf("📊 文件：总计 %d · 上传 %d · 跳过 %d", payload.DataInt("total"), payload.DataInt("uploaded"), payload.DataInt("skipped")),
			fmt.Sprintf("⚠️ 结果：失败 %d", payload.DataInt("failed")),
			fmt.Sprintf("⏱️ 耗时：%s", firstNonEmpty(payload.Duration, payload.DataString("duration"))),
			fmt.Sprintf("❌ 失败文件：%s", payload.DataString("failed_files")),
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 上传%s · %s", taskStatusEmoji(level, titleStatus), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "share.transfer":
		status := firstNonEmpty(payload.DataString("status"), "完成")
		titleEmoji := "✅"
		if status == "已存在" {
			titleEmoji = "♻️"
		}
		lines := []string{
			fmt.Sprintf("🔗 分享码：%s", payload.DataString("share_code")),
			fmt.Sprintf("📁 保存目录：%s", payload.DataString("save_path")),
			fmt.Sprintf("📥 接收：请求 %d · 实际 %d", payload.DataInt("requested"), payload.DataInt("received")),
			fmt.Sprintf("⚙️ 后续：整理任务 %s（%s） · STRM %s（%s）",
				firstNonEmpty(payload.DataString("organize_task"), "-"),
				autoText(payload.DataString("auto_organize")),
				firstNonEmpty(payload.DataString("strm_tasks"), "无"),
				autoText(payload.DataString("auto_strm")),
			),
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 分享转存%s", titleEmoji, status),
			Content: compactLines(lines),
		}, true
	case "organizer.local_complete":
		name := firstNonEmpty(payload.DataString("task_name"), "本地整理")
		titleStatus := "完成"
		if level == "error" || payload.DataInt("failed") > 0 {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📂 来源：%s", payload.DataString("source")),
			fmt.Sprintf("🔧 方式：%s", payload.DataString("mode")),
			fmt.Sprintf("🎬 媒体：电影 %d · 剧集 %d", payload.DataInt("movies"), payload.DataInt("tvs")),
			fmt.Sprintf("⚠️ 结果：成功 %d · 跳过 %d · 失败 %d", payload.DataInt("succeeded"), payload.DataInt("skipped"), payload.DataInt("failed")),
			fmt.Sprintf("⏱️ 耗时：%s", firstNonEmpty(payload.Duration, payload.DataString("duration"))),
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 本地整理%s · %s", taskStatusEmoji(level, titleStatus), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "organizer.complete":
		name := firstNonEmpty(payload.DataString("task_name"), "识别整理")
		dryRun := payload.DataBool("dry_run")
		titleStatus := "完成"
		if dryRun {
			titleStatus = "预演完成"
		} else if level == "error" || payload.DataInt("failed") > 0 {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📂 来源：%s", payload.DataString("source")),
			fmt.Sprintf("🎯 目标：电影 %s / 剧集 %s", firstNonEmpty(payload.DataString("movie_dest"), "-"), firstNonEmpty(payload.DataString("tv_dest"), "-")),
			fmt.Sprintf("📊 处理：%d 个 · 重命名 %d · 移动 %d", payload.DataInt("processed"), payload.DataInt("renamed"), payload.DataInt("moved")),
			fmt.Sprintf("⚠️ 结果：未处理 %d · 跳过 %d · 失败 %d", payload.DataInt("unprocessed"), payload.DataInt("skipped"), payload.DataInt("failed")),
			fmt.Sprintf("⏱️ 耗时：%s", firstNonEmpty(payload.Duration, payload.DataString("duration"))),
		}
		if dryRun {
			lines[2] = fmt.Sprintf("📋 计划：%d 项 · 重命名 %d · 移动 %d", payload.DataInt("planned_actions"), payload.DataInt("renamed"), payload.DataInt("moved"))
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 识别整理%s · %s", taskStatusEmoji(level, titleStatus), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "strm.complete":
		name := firstNonEmpty(payload.DataString("task_name"), "STRM")
		titleStatus := "完成"
		if level == "error" || payload.DataInt("failed") > 0 {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📂 来源：%s", payload.DataString("source")),
			fmt.Sprintf("📦 输出：%s", payload.DataString("output")),
			fmt.Sprintf("🎬 媒体：%d 个 · 新增 %d · 覆盖 %d", payload.DataInt("media"), payload.DataInt("created"), payload.DataInt("overwritten")),
			fmt.Sprintf("⚠️ 结果：跳过 %d · 失败 %d", payload.DataInt("skipped"), payload.DataInt("failed")),
			fmt.Sprintf("⏱️ 耗时：%s", firstNonEmpty(payload.Duration, payload.DataString("duration"))),
		}
		if tree := formatStrmWrittenTree(strmWrittenFromMetadata(payload), strmMediaTypeFromMetadata(payload)); tree != "" {
			lines = append(lines, "", tree)
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 媒体链接%s · %s", taskStatusEmoji(level, titleStatus), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "emby.shadow_sync":
		total := payload.DataInt("total")
		saved := payload.DataInt("saved")
		stale := payload.DataInt("stale")
		return notification.Message{
			Title:   "📺 影子媒体库",
			Content: fmt.Sprintf("扫描%s集、新增%s集、清理%s集", formatInt(total), formatInt(saved), formatInt(stale)),
		}, true
	case "ban.block":
		if category == "ban" && payload.DataBool("banned") {
			return notification.Message{Title: "🚫 已封禁用户", Content: message}, true
		}
	}
	return notification.Message{}, false
}

// Pre-compiled patterns for custom notification parsing.
var (
	embyShadowScanRe = regexp.MustCompile(`读取\s*(\d+)\s*集[，,]\s*入库\s*(\d+)\s*集(?:[，,]\s*清理\s*(\d+)\s*集)?`)
)

// formatCustomNotification handles specific notification types with structured
// icon and category titles.
func formatCustomNotification(category, message string, metadata any) (notification.Message, bool) {
	switch category {
	case "ban":
		if strings.Contains(message, "结果：封禁成功") {
			return notification.Message{Title: "🚫 已封禁用户", Content: message}, true
		}
	case "emby":
		return formatEmbyShadowNotification(message)
	}
	return notification.Message{}, false
}

func formatEmbyShadowNotification(message string) (notification.Message, bool) {
	matches := embyShadowScanRe.FindStringSubmatch(message)
	if len(matches) < 3 {
		return notification.Message{}, false
	}
	total, _ := strconv.Atoi(matches[1])
	saved, _ := strconv.Atoi(matches[2])
	stale := 0
	if len(matches) > 3 && matches[3] != "" {
		stale, _ = strconv.Atoi(matches[3])
	}
	content := fmt.Sprintf("扫描%s集、新增%s集、清理%s集",
		formatInt(total), formatInt(saved), formatInt(stale))
	return notification.Message{
		Title:   "📺 影子媒体库",
		Content: content,
	}, true
}

func formatInt(n int) string {
	s := strconv.Itoa(n)
	var parts []string
	for i := len(s); i > 0; i -= 3 {
		start := i - 3
		if start < 0 {
			start = 0
		}
		parts = append([]string{s[start:i]}, parts...)
	}
	return strings.Join(parts, ",")
}

func levelEmoji(level string) string {
	switch level {
	case "success":
		return "✅"
	case "error":
		return "❌"
	case "warn":
		return "⚠️"
	default:
		return "ℹ️"
	}
}

func notificationCategoryTitle(category string) string {
	switch strings.TrimSpace(category) {
	case "115", "115open":
		return "网盘签到"
	case "auth", "user", "profile":
		return "账号"
	case "ban":
		return "账号封禁"
	case "config":
		return "配置"
	case "emby":
		return "媒体库"
	case "file":
		return "文件"
	case "organizer":
		return "整理"
	case "playback":
		return "播放"
	case "server":
		return "系统"
	case "strm":
		return "媒体链接"
	case "subscription":
		return "资源订阅"
	case "upload":
		return "上传"
	case "wechatwork":
		return "企业微信"
	default:
		return "系统通知"
	}
}

func formatTaskCompletionNotification(level, category, message string, metadata any) (notification.Message, bool) {
	head, fields, ok := parseStructuredLogMessage(message)
	if !ok {
		return notification.Message{}, false
	}

	switch category {
	case "upload":
		name, status, ok := parseTaskHeader(head, "上传任务")
		if !ok {
			return notification.Message{}, false
		}
		titleStatus := "完成"
		if level == "error" || strings.Contains(status, "失败") {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📁 本地：%s", fields["本地"]),
			fmt.Sprintf("☁️ 远程：%s", fields["远程"]),
			fmt.Sprintf("📊 文件：总计 %s · 上传 %s · 跳过 %s", fields["总计"], fields["上传"], fields["跳过"]),
			fmt.Sprintf("⚠️ 结果：失败 %s", fields["失败"]),
			fmt.Sprintf("⏱️ 耗时：%s", fields["耗时"]),
			fmt.Sprintf("❌ 失败文件：%s", fields["失败文件"]),
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 上传%s · %s", taskStatusEmoji(level, status), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "organizer":
		if strings.HasPrefix(head, "分享转存") {
			status := strings.TrimPrefix(head, "分享转存")
			titleEmoji := "✅"
			if status == "已存在" {
				titleEmoji = "♻️"
			}
			lines := []string{
				fmt.Sprintf("🔗 分享码：%s", fields["分享码"]),
				fmt.Sprintf("📁 保存目录：%s", fields["保存目录"]),
				fmt.Sprintf("📥 接收：请求 %s · 实际 %s", fields["请求接收"], fields["实际接收"]),
				fmt.Sprintf("⚙️ 后续：整理任务 #%s（%s） · STRM %s（%s）", fields["识别整理任务"], autoText(fields["自动整理"]), fields["STRM任务"], autoText(fields["自动STRM"])),
			}
			return notification.Message{
				Title:   fmt.Sprintf("%s 分享转存%s", titleEmoji, status),
				Content: compactLines(lines),
			}, true
		}
		localTaskPrefix := "本地整理任务"
		if strings.HasPrefix(head, "手动本地整理任务 #") {
			localTaskPrefix = "手动本地整理任务"
		}
		if strings.HasPrefix(head, localTaskPrefix+" #") {
			name, status, ok := parseTaskHeader(head, localTaskPrefix)
			if !ok {
				return notification.Message{}, false
			}
			titleStatus := "完成"
			if level == "error" || strings.Contains(status, "失败") || (fields["失败"] != "" && fields["失败"] != "0") {
				titleStatus = "有失败"
			}
			lines := []string{
				fmt.Sprintf("📂 来源：%s", fields["来源"]),
				fmt.Sprintf("🔧 方式：%s", fields["方式"]),
				fmt.Sprintf("🎬 媒体：电影 %s · 剧集 %s", fields["电影"], fields["剧集"]),
				fmt.Sprintf("⚠️ 结果：成功 %s · 跳过 %s · 失败 %s", fields["成功"], fields["跳过"], fields["失败"]),
				fmt.Sprintf("⏱️ 耗时：%s", fields["耗时"]),
			}
			return notification.Message{
				Title:   fmt.Sprintf("%s 本地整理%s · %s", taskStatusEmoji(level, status), titleStatus, name),
				Content: compactLines(lines),
			}, true
		}

		name, status, ok := parseTaskHeader(head, "识别整理任务")
		if !ok {
			return notification.Message{}, false
		}
		titleStatus := "完成"
		if strings.Contains(status, "dry-run") || strings.Contains(status, "演练") {
			titleStatus = "预演完成"
		} else if level == "error" || strings.Contains(status, "失败") {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📂 来源：%s", fields["来源"]),
			fmt.Sprintf("🎯 目标：电影 %s / 剧集 %s", fields["电影目标"], fields["剧集目标"]),
			fmt.Sprintf("📊 处理：%s 个 · 重命名 %s · 移动 %s", fields["共处理"], firstNonEmpty(fields["重命名"], fields["计划重命名"]), firstNonEmpty(fields["移动"], fields["计划移动"])),
			fmt.Sprintf("⚠️ 结果：未处理 %s · 跳过 %s · 失败 %s", fields["未处理"], fields["跳过"], fields["失败"]),
			fmt.Sprintf("⏱️ 耗时：%s", fields["耗时"]),
		}
		if planned := fields["计划动作"]; planned != "" {
			lines[2] = fmt.Sprintf("📋 计划：%s 项 · 重命名 %s · 移动 %s", planned, fields["计划重命名"], fields["计划移动"])
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 识别整理%s · %s", taskStatusEmoji(level, status), titleStatus, name),
			Content: compactLines(lines),
		}, true
	case "strm":
		name, status, ok := parseTaskHeader(head, "STRM 生成任务")
		if !ok {
			return notification.Message{}, false
		}
		titleStatus := "完成"
		if level == "error" || strings.Contains(status, "失败") {
			titleStatus = "有失败"
		}
		lines := []string{
			fmt.Sprintf("📂 来源：%s", fields["来源"]),
			fmt.Sprintf("📦 输出：%s", fields["输出"]),
			fmt.Sprintf("🎬 媒体：%s 个 · 新增 %s · 覆盖 %s", fields["媒体"], fields["新增"], fields["覆盖"]),
			fmt.Sprintf("⚠️ 结果：跳过 %s · 失败 %s", fields["跳过"], fields["失败"]),
			fmt.Sprintf("⏱️ 耗时：%s", fields["耗时"]),
		}
		if tree := formatStrmWrittenTree(strmWrittenFromMetadata(metadata), strmMediaTypeFromMetadata(metadata)); tree != "" {
			lines = append(lines, "", tree)
		}
		return notification.Message{
			Title:   fmt.Sprintf("%s 媒体链接%s · %s", taskStatusEmoji(level, status), titleStatus, name),
			Content: compactLines(lines),
		}, true
	default:
		return notification.Message{}, false
	}
}

func strmWrittenFromMetadata(metadata any) []strmpkg.WrittenStrm {
	switch v := metadata.(type) {
	case strmCompletionMetadata:
		return v.Written
	case *strmCompletionMetadata:
		if v != nil {
			return v.Written
		}
	case *hexlog.Payload:
		if v != nil {
			if written, ok := v.Written.([]strmpkg.WrittenStrm); ok {
				return written
			}
		}
	case hexlog.Payload:
		if written, ok := v.Written.([]strmpkg.WrittenStrm); ok {
			return written
		}
	}
	return nil
}

func strmMediaTypeFromMetadata(metadata any) string {
	switch v := metadata.(type) {
	case strmCompletionMetadata:
		return normalizeStrmMediaType(v.MediaType)
	case *strmCompletionMetadata:
		if v != nil {
			return normalizeStrmMediaType(v.MediaType)
		}
	case *hexlog.Payload:
		if v != nil {
			return normalizeStrmMediaType(v.MediaType)
		}
	case hexlog.Payload:
		return normalizeStrmMediaType(v.MediaType)
	}
	return ""
}

func normalizeStrmMediaType(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "movie":
		return "movie"
	case "tv":
		return "tv"
	default:
		return ""
	}
}

func formatStrmWrittenTree(written []strmpkg.WrittenStrm, mediaType string) string {
	if len(written) == 0 {
		return ""
	}

	var movies, tvs, others []strmpkg.WrittenStrm
	for _, entry := range written {
		switch mediaType {
		case "movie":
			movies = append(movies, entry)
		case "tv":
			tvs = append(tvs, entry)
		default:
			others = append(others, entry)
		}
	}

	var sections []string
	if len(movies) > 0 {
		if len(uniqueMovieTitles(movies)) > 3 {
			sections = append(sections, formatMovieTitleSummary(movies))
		} else {
			sections = append(sections, formatDetailedStrmTree(movies, true))
		}
	}
	if len(tvs) > 0 {
		sections = append(sections, formatTVStrmTree(tvs))
	}
	if len(others) > 0 {
		sections = append(sections, formatDetailedStrmTree(others, true))
	}
	return strings.Join(nonEmptyStrings(sections), "\n")
}

func uniqueMovieTitles(entries []strmpkg.WrittenStrm) []string {
	seen := map[string]bool{}
	var titles []string
	for _, entry := range entries {
		title := movieTitle(entry.StrmRelPath)
		if title == "" || seen[title] {
			continue
		}
		seen[title] = true
		titles = append(titles, title)
	}
	sort.Strings(titles)
	return titles
}

func movieTitle(path string) string {
	parts := splitPath(path)
	if len(parts) == 0 {
		return ""
	}
	fileTitle := strings.TrimSuffix(parts[len(parts)-1], filepath.Ext(parts[len(parts)-1]))
	if len(parts) < 3 {
		return fileTitle
	}
	parent := parts[len(parts)-2]
	if isYearPart(parent) || strings.HasPrefix(strings.ToLower(parent), "season ") {
		return fileTitle
	}
	return parent
}

func formatMovieTitleSummary(entries []strmpkg.WrittenStrm) string {
	titles := uniqueMovieTitles(entries)
	lines := []string{"📁 电影"}
	for i, title := range titles {
		connector := "├── "
		if i == len(titles)-1 {
			connector = "└── "
		}
		lines = append(lines, connector+title)
	}
	return strings.Join(lines, "\n")
}

func formatDetailedStrmTree(entries []strmpkg.WrittenStrm, includeSource bool) string {
	root := newTreeNode("")
	sourceByPath := map[string]string{}
	for _, entry := range entries {
		parts := splitPath(entry.StrmRelPath)
		if len(parts) == 0 {
			continue
		}
		root.add(parts)
		sourceByPath[strings.Join(parts, "/")] = displayNotifyPath(entry.SourcePath)
	}
	var lines []string
	children := root.sortedChildren()
	for i, child := range children {
		lines = appendStrmTopTreeLines(lines, child, i == len(children)-1, sourceByPath, includeSource)
	}
	return strings.Join(lines, "\n")
}

func formatTVStrmTree(entries []strmpkg.WrittenStrm) string {
	type seasonGroup struct {
		strmDir   string
		sourceDir string
		files     []string
	}
	groupsByDir := map[string]*seasonGroup{}
	for _, entry := range entries {
		dir := pathDir(entry.StrmRelPath)
		if dir == "" {
			dir = "剧集"
		}
		group := groupsByDir[dir]
		if group == nil {
			group = &seasonGroup{strmDir: dir, sourceDir: sourcePathDir(entry.SourcePath)}
			groupsByDir[dir] = group
		}
		group.files = append(group.files, filepath.Base(entry.StrmRelPath))
		if group.sourceDir == "" {
			group.sourceDir = sourcePathDir(entry.SourcePath)
		}
	}

	root := newTVTreeNode("")
	for _, group := range groupsByDir {
		sort.Strings(group.files)
		root.addSeason(splitPath(group.strmDir), group.files, displayNotifyPath(group.sourceDir))
	}
	var lines []string
	children := root.sortedChildren()
	for i, child := range children {
		lines = appendTVTopTreeLines(lines, child, i == len(children)-1)
	}
	return strings.Join(lines, "\n")
}

type strmTreeNode struct {
	name     string
	fullPath string
	children map[string]*strmTreeNode
	file     bool
}

func newTreeNode(name string) *strmTreeNode {
	return &strmTreeNode{name: name, children: map[string]*strmTreeNode{}}
}

func (n *strmTreeNode) add(parts []string) {
	n.addWithPrefix(parts, "")
}

func (n *strmTreeNode) sortedChildren() []*strmTreeNode {
	names := make([]string, 0, len(n.children))
	for name := range n.children {
		names = append(names, name)
	}
	sort.Strings(names)
	children := make([]*strmTreeNode, 0, len(names))
	for _, name := range names {
		children = append(children, n.children[name])
	}
	return children
}

func (n *strmTreeNode) addWithPrefix(parts []string, prefix string) {
	if len(parts) == 0 {
		return
	}
	fullPath := parts[0]
	if prefix != "" {
		fullPath = prefix + "/" + parts[0]
	}
	child := n.children[parts[0]]
	if child == nil {
		child = newTreeNode(parts[0])
		n.children[parts[0]] = child
	}
	child.fullPath = fullPath
	if len(parts) == 1 {
		child.file = strings.EqualFold(filepath.Ext(parts[0]), ".strm")
		return
	}
	child.addWithPrefix(parts[1:], fullPath)
}

func (n *tvTreeNode) sortedChildren() []*tvTreeNode {
	names := make([]string, 0, len(n.children))
	for name := range n.children {
		names = append(names, name)
	}
	sort.Strings(names)
	children := make([]*tvTreeNode, 0, len(names))
	for _, name := range names {
		children = append(children, n.children[name])
	}
	return children
}

func appendStrmTopTreeLines(lines []string, node *strmTreeNode, _ bool, sourceByPath map[string]string, includeSource bool) []string {
	lines = append(lines, strmTreeLabel(node))
	if node.file && includeSource {
		if source := sourceByPath[node.fullPath]; source != "" {
			lines = append(lines, "    网盘路径："+source)
		}
	}
	children := node.sortedChildren()
	for i, child := range children {
		lines = appendStrmTreeLines(lines, child, "", i == len(children)-1, sourceByPath, includeSource)
	}
	return lines
}

func appendStrmTreeLines(lines []string, node *strmTreeNode, prefix string, last bool, sourceByPath map[string]string, includeSource bool) []string {
	connector := "├── "
	nextPrefix := prefix + "│   "
	if last {
		connector = "└── "
		nextPrefix = prefix + "    "
	}
	lines = append(lines, prefix+connector+strmTreeLabel(node))
	if node.file && includeSource {
		if source := sourceByPath[node.fullPath]; source != "" {
			lines = append(lines, nextPrefix+"网盘路径："+source)
		}
	}
	children := node.sortedChildren()
	for i, child := range children {
		lines = appendStrmTreeLines(lines, child, nextPrefix, i == len(children)-1, sourceByPath, includeSource)
	}
	return lines
}

func strmTreeLabel(node *strmTreeNode) string {
	if node.file {
		return "📄 " + node.name
	}
	return "📁 " + node.name
}

type tvTreeNode struct {
	name      string
	children  map[string]*tvTreeNode
	files     []string
	sourceDir string
}

func newTVTreeNode(name string) *tvTreeNode {
	return &tvTreeNode{name: name, children: map[string]*tvTreeNode{}}
}

func (n *tvTreeNode) addSeason(parts []string, files []string, sourceDir string) {
	if len(parts) == 0 {
		n.files = append(n.files, files...)
		n.sourceDir = sourceDir
		return
	}
	child := n.children[parts[0]]
	if child == nil {
		child = newTVTreeNode(parts[0])
		n.children[parts[0]] = child
	}
	child.addSeason(parts[1:], files, sourceDir)
}

func appendTVTopTreeLines(lines []string, node *tvTreeNode, _ bool) []string {
	lines = append(lines, "📁 "+node.name)
	children := node.sortedChildren()
	for i, child := range children {
		lines = appendTVTreeLines(lines, child, "", i == len(children)-1)
	}
	sort.Strings(node.files)
	files := compactTVEpisodeFiles(node.files)
	for i, file := range files {
		fileConnector := "├── "
		if i == len(files)-1 {
			fileConnector = "└── "
		}
		lines = append(lines, fileConnector+tvEpisodeLabel(file))
	}
	if len(node.files) > 0 && node.sourceDir != "" {
		lines = append(lines, "网盘路径："+node.sourceDir)
	}
	return lines
}

func appendTVTreeLines(lines []string, node *tvTreeNode, prefix string, last bool) []string {
	connector := "├── "
	nextPrefix := prefix + "│   "
	if last {
		connector = "└── "
		nextPrefix = prefix + "    "
	}
	lines = append(lines, prefix+connector+"📁 "+node.name)
	children := node.sortedChildren()
	for i, child := range children {
		lines = appendTVTreeLines(lines, child, nextPrefix, i == len(children)-1)
	}
	sort.Strings(node.files)
	files := compactTVEpisodeFiles(node.files)
	for i, file := range files {
		fileLast := i == len(files)-1
		fileConnector := "├── "
		if fileLast {
			fileConnector = "└── "
		}
		lines = append(lines, nextPrefix+fileConnector+tvEpisodeLabel(file))
	}
	if len(node.files) > 0 && node.sourceDir != "" {
		lines = append(lines, nextPrefix+"网盘路径："+node.sourceDir)
	}
	return lines
}

func compactTVEpisodeFiles(files []string) []string {
	if len(files) <= 8 {
		return files
	}
	out := append([]string{}, files[:3]...)
	out = append(out, "...")
	out = append(out, files[len(files)-1])
	return out
}

func tvEpisodeLabel(file string) string {
	if file == "..." {
		return "..."
	}
	return "📄 " + file
}

func splitPath(path string) []string {
	path = cleanNotifyPath(path)
	if path == "" {
		return nil
	}
	raw := strings.Split(path, "/")
	parts := make([]string, 0, len(raw))
	for _, part := range raw {
		if part = strings.TrimSpace(part); part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts
}

func cleanNotifyPath(path string) string {
	path = strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	path = strings.Trim(path, "/")
	if path == "." {
		return ""
	}
	return path
}

func displayNotifyPath(path string) string {
	path = strings.ReplaceAll(strings.TrimSpace(path), "\\", "/")
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}
	if path == "." {
		return ""
	}
	return path
}

func pathDir(path string) string {
	path = cleanNotifyPath(path)
	if path == "" {
		return ""
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	if dir == "." {
		return ""
	}
	return cleanNotifyPath(dir)
}

func sourcePathDir(path string) string {
	path = displayNotifyPath(path)
	if path == "" {
		return ""
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	if dir == "." {
		return ""
	}
	return displayNotifyPath(dir)
}

func isYearPart(part string) bool {
	if len(part) != 4 {
		return false
	}
	for _, r := range part {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func nonEmptyStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	return out
}

func formatPostShareFailureNotification(level, category, message string) (notification.Message, bool) {
	if level != "error" {
		return notification.Message{}, false
	}
	extractErr := func(msg, prefix string) string {
		if _, fields, ok := parseStructuredLogMessage(msg); ok {
			if errText := strings.TrimSpace(fields["错误"]); errText != "" {
				return errText
			}
		}
		return strings.TrimSpace(strings.TrimPrefix(msg, prefix))
	}
	switch {
	case category == "organizer" && strings.HasPrefix(message, "分享转存后识别整理失败"):
		return notification.Message{
			Title:   "❌ 分享后整理失败",
			Content: "⚠️ 错误：" + extractErr(message, "分享转存后识别整理失败:"),
		}, true
	case category == "strm" && strings.HasPrefix(message, "分享转存后 STRM 生成失败"):
		return notification.Message{
			Title:   "❌ 分享后媒体链接失败",
			Content: "⚠️ 错误：" + extractErr(message, "分享转存后 STRM 生成失败:"),
		}, true
	default:
		return notification.Message{}, false
	}
}

func taskStatusEmoji(level, status string) string {
	if level == "error" || strings.Contains(status, "失败") {
		return "❌"
	}
	return "✅"
}

func parseStructuredLogMessage(message string) (string, map[string]string, bool) {
	parts := strings.Split(message, "|")
	if len(parts) < 2 {
		return "", nil, false
	}
	fields := make(map[string]string, len(parts)-1)
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return strings.TrimSpace(parts[0]), fields, len(fields) > 0
}

func parseTaskHeader(head, prefix string) (string, string, bool) {
	if !strings.HasPrefix(head, prefix+" #") {
		return "", "", false
	}
	open := strings.Index(head, "(")
	close := strings.LastIndex(head, ")")
	if open < 0 || close <= open || close+1 >= len(head) {
		return "", "", false
	}
	name := strings.TrimSpace(head[open+1 : close])
	status := strings.TrimSpace(head[close+1:])
	return name, status, name != "" && status != ""
}

func compactLines(lines []string) string {
	compact := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, "： ·") || strings.HasSuffix(line, "：") {
			continue
		}
		compact = append(compact, line)
	}
	return strings.Join(compact, "\n")
}

func boolText(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true":
		return "是"
	case "false":
		return "否"
	default:
		return firstNonEmpty(value, "-")
	}
}

func autoText(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "是", "自动":
		return "自动"
	case "false", "否", "不自动":
		return "不自动"
	default:
		return firstNonEmpty(value, "-")
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return "-"
}

func sendNotification(msg notification.Message) {
	sendNotificationForEvent("", msg)
}

func sendNotificationForEvent(event string, msg notification.Message) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		if logger != nil {
			logger.Warnf("加载通知配置失败: %v", err)
		}
		return
	}
	if !cfg.Notification.Enabled {
		return
	}
	if event != "" && !notificationEventAllowed(cfg.Notification.Events, event) {
		return
	}
	applyDefaultNotificationImage(cfg, &msg)
	msg.Icon = projectIconURL(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := notificationSender.Send(ctx, cfg.Notification, msg); err != nil && logger != nil {
		logger.Warnf("发送通知失败: %v", err)
	}
}

func notificationEventForSystemLog(category, message string) string {
	switch category {
	case "strm":
		return "strm"
	case "organizer":
		return "organizer"
	case "upload":
		return "upload"
	case "subscription", "resource_subscriber":
		return "resource_subscriber"
	case "115", "115open", "user", "profile":
		return "account"
	case "emby":
		return "emby"
	default:
		if strings.Contains(message, "登录") || strings.Contains(message, "账号") {
			return "account"
		}
		return "system"
	}
}

func notificationEventAllowed(allowed []string, event string) bool {
	event = normalizeNotificationEvent(strings.TrimSpace(event))
	if event == "" {
		return true
	}
	if allowed == nil {
		return true
	}
	for _, item := range allowed {
		item = normalizeNotificationEvent(strings.TrimSpace(item))
		if item == "*" || item == "all" || item == event {
			return true
		}
	}
	return false
}

func normalizeNotificationEvent(event string) string {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "subscription":
		return "resource_subscriber"
	default:
		return strings.TrimSpace(event)
	}
}

func testNotification(c *gin.Context) {
	var req struct {
		Title   string `json:"title"`
		Content string `json:"content"`
		Image   string `json:"image"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载配置失败"})
		return
	}
	if !cfg.Notification.Enabled {
		c.JSON(http.StatusBadRequest, gin.H{"error": "通知未启用"})
		return
	}
	msg := notification.Message{
		Title:   req.Title,
		Content: req.Content,
		Image:   req.Image,
	}
	if msg.Title == "" {
		msg.Title = "测试通知"
	}
	if msg.Content == "" {
		msg.Content = "这是一条来自 Hexgate 的测试通知"
	}
	applyDefaultNotificationImage(cfg, &msg)
	msg.Icon = projectIconURL(cfg)
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	if err := notificationSender.Send(ctx, cfg.Notification, msg); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "测试通知已发送"})
}

func projectIconURL(cfg *gcfg.Config) string {
	base := notificationPublicBaseURL(cfg)
	if base == "" {
		return ""
	}
	return base + "/icons.png"
}

func defaultNotificationImageURL(cfg *gcfg.Config) string {
	base := notificationPublicBaseURL(cfg)
	if base == "" {
		return ""
	}
	return base + "/notification-default.png"
}

func applyDefaultNotificationImage(cfg *gcfg.Config, msg *notification.Message) {
	if msg == nil || strings.TrimSpace(msg.Image) != "" {
		return
	}
	msg.Image = defaultNotificationImageURL(cfg)
}

func notificationPublicBaseURL(cfg *gcfg.Config) string {
	if cfg == nil {
		return ""
	}
	base := strings.TrimSpace(cfg.System.PublicHost)
	if base == "" {
		base = strings.TrimSpace(cfg.System.Host)
		if base != "" && !strings.Contains(base, "://") && !strings.Contains(base, ":") && !strings.HasPrefix(base, "[") {
			base = fmt.Sprintf("%s:%d", base, serverPort)
		}
	}
	if base == "" {
		return ""
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	return strings.TrimRight(base, "/")
}
