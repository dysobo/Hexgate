package hexpool

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

const (
	maxScanDepth      = 12
	maxScanVideoFiles = 2000
)

var (
	videoExtensions = map[string]struct{}{
		".mkv":  {},
		".mp4":  {},
		".ts":   {},
		".m2ts": {},
		".avi":  {},
		".mov":  {},
		".iso":  {},
		".rmvb": {},
		".flv":  {},
		".wmv":  {},
		".webm": {},
		".m4v":  {},
		".mpg":  {},
		".mpeg": {},
	}
	shareableVideoExtensions = []string{
		".avi", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov",
		".mp4", ".mpeg", ".mpg", ".rmvb", ".ts", ".webm", ".wmv",
	}
	reSeasonEpisode = regexp.MustCompile(`(?i)\bS(\d{1,2})\s*[.\-_ ]?E(\d{1,4})\b`)
	reEpisodeOnly   = regexp.MustCompile(`(?i)(?:\bEP?(\d{1,3})\b|第\s*(\d{1,3})\s*[集话話])`)
	reSeasonDir     = regexp.MustCompile(`(?i)(?:\bSeason\s*(\d{1,2})\b|\bS(\d{1,2})\b|第\s*(\d{1,2})\s*季)`)
	reYear          = regexp.MustCompile(`(?:^|[\s.(\[_-])((?:19|20)\d{2})(?:$|[\s.)\]_-])`)
	reQuality       = regexp.MustCompile(`(?i)\b(2160p|4k|uhd|1080p|1080i|720p|480p)\b`)
	reSource        = regexp.MustCompile(`(?i)\b(remux|blu-?ray|bdrip|web-?dl|webrip|hdtv|dvdrip)\b`)
	reCodec         = regexp.MustCompile(`(?i)\b(hevc|h\.?265|x265|h\.?264|avc|x264|av1)\b`)
	reCleanSuffix   = regexp.MustCompile(`(?i)(?:\bS\d{1,2}E\d{1,4}\b|\bEP?\d{1,3}\b|\b(?:2160p|4k|uhd|1080p|720p|remux|blu-?ray|web-?dl|webrip|hevc|x265|h\.?265|x264|h\.?264|avc|hdr\d*|dv|ddp[\d.]*|aac|dts|atmos)\b).*$`)
)

func normalizeDirPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = path.Clean(s)
	return s
}

func isShareableVideoFile(name string) bool {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(name)))
	_, ok := videoExtensions[ext]
	return ok
}

type inferredVideoMeta struct {
	MediaType  string
	Title      string
	Year       int
	Season     int
	Episode    int
	Quality    string
	Source     string
	VideoCodec string
}

func inferVideoMetaFromPath(filePath, fileName string) inferredVideoMeta {
	base := strings.TrimSuffix(strings.TrimSpace(fileName), filepath.Ext(fileName))
	meta := inferredVideoMeta{
		MediaType: "movie",
	}

	episodeOnly := false
	if m := reSeasonEpisode.FindStringSubmatch(base); len(m) == 3 {
		meta.MediaType = "tv"
		meta.Season, _ = strconv.Atoi(m[1])
		meta.Episode, _ = strconv.Atoi(m[2])
	} else if m := reEpisodeOnly.FindStringSubmatch(base); len(m) == 3 {
		meta.MediaType = "tv"
		epStr := firstNonEmpty(m[1], m[2])
		meta.Episode, _ = strconv.Atoi(epStr)
		episodeOnly = true
	}

	// Infer season from parent folder before falling back to Season 1 for EPxx-only names.
	cleanDir := path.Dir(normalizeDirPath(filePath))
	parentName := path.Base(cleanDir)
	grandParentName := path.Base(path.Dir(cleanDir))
	if m := reSeasonDir.FindStringSubmatch(parentName); len(m) == 4 {
		meta.MediaType = "tv"
		if meta.Season == 0 {
			sStr := firstNonEmpty(m[1], m[2], m[3])
			meta.Season, _ = strconv.Atoi(sStr)
		}
	}
	if episodeOnly && meta.Season == 0 {
		meta.Season = 1
	}

	if m := reQuality.FindStringSubmatch(base); len(m) == 2 {
		q := strings.ToUpper(m[1])
		if q == "UHD" {
			q = "4K"
		}
		meta.Quality = q
	}
	if m := reSource.FindStringSubmatch(base); len(m) == 2 {
		meta.Source = strings.ToUpper(m[1])
	}
	if m := reCodec.FindStringSubmatch(base); len(m) == 2 {
		c := strings.ToUpper(strings.ReplaceAll(m[1], ".", ""))
		switch c {
		case "H265", "X265":
			c = "HEVC"
		case "H264", "X264", "AVC":
			c = "H264"
		}
		meta.VideoCodec = c
	}

	// Pick year from filename, fallback to parent/grandparent directory
	for _, cand := range []string{base, parentName, grandParentName} {
		if m := reYear.FindStringSubmatch(cand); len(m) == 2 {
			y, _ := strconv.Atoi(m[1])
			if y >= 1900 && y <= 2099 {
				meta.Year = y
				break
			}
		}
	}

	// Clean title from filename; fallback to parent/grandparent dir when filename is e.g. "S01E01"
	titleCand := cleanTitleToken(base)
	if len([]rune(titleCand)) < 2 {
		if reSeasonDir.MatchString(parentName) && grandParentName != "" && grandParentName != "." && grandParentName != "/" {
			titleCand = cleanTitleToken(grandParentName)
		} else if parentName != "" && parentName != "." && parentName != "/" {
			titleCand = cleanTitleToken(parentName)
		}
	}
	if titleCand == "" {
		titleCand = base
	}
	meta.Title = titleCand
	return meta
}

func cleanTitleToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = reCleanSuffix.ReplaceAllString(s, "")
	if idx := reYear.FindStringIndex(s); idx != nil && idx[0] > 0 {
		s = s[:idx[0]]
	}
	s = strings.NewReplacer(".", " ", "_", " ", "[", " ", "]", " ", "(", " ", ")", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.Trim(s, "- ")
}

// FlatDirScanner is an optional low-request capability implemented by 115 drivers
// (show_dir=0 flat listing + downfolders path reconstruction).
type FlatDirScanner interface {
	ListFlatFilesWithPaths(ctx context.Context, dirID, rootPath string, maxFiles int, extensions []string) ([]vfs.File, bool, error)
}

// FlatDirTypedScanner extends FlatDirScanner with 115 server-side file type filtering (e.g., 4 = video)
// to skip NFO/poster/subtitle files before pagination.
type FlatDirTypedScanner interface {
	ListFlatFilesWithPathsWithType(ctx context.Context, dirID, rootPath string, maxFiles int, fileType int, extensions []string) ([]vfs.File, bool, error)
}

const fileType115Video = 4

type scanQueueItem struct {
	cid   string
	path  string
	depth int
}

// scan115PathRecursive scans a single 115 file or directory (recursively up to maxScanDepth)
// using BackgroundPriority and upserts discovered video files into local HexPoolPublishedFile allowlist.
// It returns truncated=true if scanning stopped early due to maxScanVideoFiles.
func (m *Manager) scan115PathRecursive(
	ctx context.Context,
	drv RapidDriver,
	resolvedDriverName string,
	targetPath string,
	publishOrigin string,
	now time.Time,
	summary *PublishSyncSummary,
	seenSHA1s map[string]struct{},
	knownDirs map[string]string,
) (bool, error) {
	cleanPath := normalizeDirPath(targetPath)
	if cleanPath == "" {
		return false, fmt.Errorf("共享路径不能为空")
	}
	bgCtx := vfs.WithBackgroundPriority(ctx)

	var entry *vfs.File
	var err error
	if dirResolver, ok := drv.(dirOnlyResolver); ok {
		entry, err = dirResolver.GetDirByPath(bgCtx, cleanPath)
	}
	if entry == nil {
		entry, err = drv.GetFileByPathFresh(bgCtx, cleanPath)
		if err != nil {
			// Retry without leading slash in case driver expects relative path
			trimmed := strings.TrimPrefix(cleanPath, "/")
			if trimmed != "" && trimmed != cleanPath {
				if e2, err2 := drv.GetFileByPathFresh(bgCtx, trimmed); err2 == nil {
					entry = e2
					err = nil
				}
			}
		}
	}
	if err != nil {
		return false, fmt.Errorf("定位 115 路径 %s 失败: %w", cleanPath, err)
	}
	if entry == nil {
		return false, fmt.Errorf("115 路径 %s 不存在", cleanPath)
	}

	upsertFile := func(f vfs.File, fullPath string) {
		if f.IsDir() || !isShareableVideoFile(f.Name) {
			summary.Skipped++
			return
		}
		if f.Size <= 0 || strings.TrimSpace(f.PickCode) == "" {
			summary.Skipped++
			return
		}
		shaNorm, serr := hexpoolproto.ValidateSHA1(f.Sha1)
		if serr != nil {
			summary.Skipped++
			return
		}
		meta := inferVideoMetaFromPath(fullPath, f.Name)
		item := &database.HexPoolPublishedFile{
			DriverName:    resolvedDriverName,
			SHA1:          shaNorm,
			FileSize:      f.Size,
			FileName:      f.Name,
			FilePath:      fullPath,
			PickCode:      strings.TrimSpace(f.PickCode),
			MediaType:     meta.MediaType,
			TMDBTitle:     meta.Title,
			TMDBYear:      meta.Year,
			Season:        meta.Season,
			Episode:       meta.Episode,
			Quality:       meta.Quality,
			Source:        meta.Source,
			VideoCodec:    meta.VideoCodec,
			PublishOrigin: publishOrigin,
			PublishedAt:   now,
			Enabled:       true,
		}
		if uerr := m.store.HexPool.UpsertPublished(m.store.DB, item); uerr == nil {
			summary.Scanned++
			if seenSHA1s != nil {
				seenSHA1s[shaNorm] = struct{}{}
			}
		} else {
			summary.Skipped++
		}
	}

	if !entry.IsDir() {
		upsertFile(*entry, cleanPath)
		return false, nil
	}

	rootCID := strings.TrimSpace(entry.ID)
	if rootCID == "" {
		rootCID = strings.TrimSpace(entry.CID)
	}
	if rootCID == "" {
		return false, fmt.Errorf("目录 %s 缺少有效目录 ID", cleanPath)
	}
	if knownDirs != nil {
		knownDirs[rootCID] = cleanPath
	}

	if summary.Scanned >= maxScanVideoFiles {
		return true, nil
	}

	recordChildDir := func(child vfs.File, fullPath string) {
		if knownDirs == nil {
			return
		}
		if cid := strings.TrimSpace(child.CID); cid != "" {
			if parentDir := normalizeDirPath(path.Dir(fullPath)); parentDir != "" {
				knownDirs[cid] = parentDir
			}
		}
	}

	// Prefer low-request flat scanning (115 show_dir=0 + downfolders path map).
	// When supported, pass type=4 (video) so 115 skips NFO/posters/subtitles server-side.
	// Do not fall back to per-directory BFS when flat scanning fails, as that amplifies API/rate-limit pressure.
	if typedScanner, ok := drv.(FlatDirTypedScanner); ok {
		remaining := maxScanVideoFiles - summary.Scanned
		flatFiles, flatTruncated, flatErr := typedScanner.ListFlatFilesWithPathsWithType(
			bgCtx,
			rootCID,
			cleanPath,
			remaining,
			fileType115Video,
			shareableVideoExtensions,
		)
		if flatErr != nil {
			return false, fmt.Errorf("扁平扫描目录 %s 失败: %w", cleanPath, flatErr)
		}
		truncated := flatTruncated
		for _, child := range flatFiles {
			if summary.Scanned >= maxScanVideoFiles {
				truncated = true
				break
			}
			fullPath := normalizeDirPath(child.Path)
			if fullPath == "" || fullPath == "/" {
				fullPath = path.Join(cleanPath, child.Name)
			}
			recordChildDir(child, fullPath)
			upsertFile(child, fullPath)
		}
		return truncated, nil
	}
	if flatScanner, ok := drv.(FlatDirScanner); ok {
		remaining := maxScanVideoFiles - summary.Scanned
		flatFiles, flatTruncated, flatErr := flatScanner.ListFlatFilesWithPaths(
			bgCtx,
			rootCID,
			cleanPath,
			remaining,
			shareableVideoExtensions,
		)
		if flatErr != nil {
			return false, fmt.Errorf("扁平扫描目录 %s 失败: %w", cleanPath, flatErr)
		}
		truncated := flatTruncated
		for _, child := range flatFiles {
			if summary.Scanned >= maxScanVideoFiles {
				truncated = true
				break
			}
			fullPath := normalizeDirPath(child.Path)
			if fullPath == "" || fullPath == "/" {
				fullPath = path.Join(cleanPath, child.Name)
			}
			recordChildDir(child, fullPath)
			upsertFile(child, fullPath)
		}
		return truncated, nil
	}

	visited := map[string]struct{}{rootCID: {}}
	queue := []scanQueueItem{{cid: rootCID, path: cleanPath, depth: 0}}
	truncated := false

	for len(queue) > 0 {
		if summary.Scanned >= maxScanVideoFiles {
			truncated = true
			break
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		default:
		}
		cur := queue[0]
		queue = queue[1:]

		list, lerr := drv.ListFiles(bgCtx, cur.cid)
		if lerr != nil {
			return false, fmt.Errorf("列举 115 目录 %s 失败: %w", cur.path, lerr)
		}
		for _, child := range list {
			childPath := path.Join(cur.path, child.Name)
			if child.IsDir() {
				if cur.depth < maxScanDepth {
					childCID := strings.TrimSpace(child.ID)
					if childCID != "" {
						if knownDirs != nil {
							knownDirs[childCID] = normalizeDirPath(childPath)
						}
						if _, seen := visited[childCID]; !seen {
							visited[childCID] = struct{}{}
							queue = append(queue, scanQueueItem{
								cid:   childCID,
								path:  childPath,
								depth: cur.depth + 1,
							})
						}
					}
				}
				continue
			}
			upsertFile(child, childPath)
			if summary.Scanned >= maxScanVideoFiles {
				truncated = true
				break
			}
		}
	}
	return truncated, nil
}
