package organizer

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

type MediaIdentityMode string

const (
	MediaIdentityInfer  MediaIdentityMode = "infer"
	MediaIdentityLocked MediaIdentityMode = "locked"
)

type MediaOrigin string

const (
	MediaOriginSubscription MediaOrigin = "subscription"
	MediaOriginMediaRequest MediaOrigin = "media_request"
	MediaOriginExternalAPI  MediaOrigin = "external_api"
	MediaOriginManual       MediaOrigin = "manual"
)

const (
	MediaErrorContextInvalid = "MEDIA_CONTEXT_INVALID"
	MediaErrorTypeConflict   = "MEDIA_TYPE_CONFLICT"
	MediaErrorTMDBConflict   = "TMDB_TYPE_CONFLICT"
	MediaErrorEpisodeParse   = "EPISODE_PARSE_FAILED"
	MediaErrorIdentity       = "SNAPSHOT_IDENTITY_MISMATCH"
)

// MediaContext is the authoritative identity carried by a media pipeline.
// Locked contexts may be validated, but must never be re-identified from names.
type MediaContext struct {
	Version            int
	Mode               MediaIdentityMode
	Origin             MediaOrigin
	CorrelationID      string
	SubscriptionID     uint
	MediaRequestID     uint
	MediaType          string
	TMDBID             int
	CanonicalTitle     string
	OriginalTitle      string
	Year               int
	SeasonNumber       *int
	StartEpisodeNumber int
	TotalEpisodeCount  int
}

func (context MediaContext) IsLocked() bool {
	return context.Mode == MediaIdentityLocked
}

func (context MediaContext) Validate() error {
	if context.Mode == "" {
		return nil
	}
	if context.Mode != MediaIdentityLocked && context.Mode != MediaIdentityInfer {
		return newMediaContextError(MediaErrorContextInvalid, "不支持的媒体身份模式: %s", context.Mode)
	}
	if context.Mode == MediaIdentityInfer {
		return nil
	}
	if context.MediaType != "movie" && context.MediaType != "tv" {
		return newMediaContextError(MediaErrorContextInvalid, "锁定媒体身份缺少有效类型: %s", context.MediaType)
	}
	if context.TMDBID <= 0 {
		return newMediaContextError(MediaErrorContextInvalid, "锁定媒体身份缺少有效 TMDB ID")
	}
	return nil
}

type MediaContextError struct {
	Code    string
	Message string
}

func (err *MediaContextError) Error() string {
	if err == nil {
		return ""
	}
	return err.Message
}

func newMediaContextError(code, format string, args ...any) *MediaContextError {
	return &MediaContextError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func normalizedMediaType(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "movie" || value == "tv" {
		return value
	}
	return ""
}

var extraOrSampleVideoRE = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(（【])(?:sample|trailer|teaser|preview|featurette|behind[\s._-]*the[\s._-]*scenes|making[\s._-]*of|ncop\d*|nced\d*|pv\d*|cm\d*)(?:$|[\s._\-\]\)）】])|(?:预告片?|宣传片|花絮|样片|特典|先导片)`)

func isExtraOrSampleVideo(name string) bool {
	stem := strings.TrimSpace(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	if stem == "" {
		return false
	}
	return extraOrSampleVideoRE.MatchString(stem)
}

func filterPrimaryMovieVideos(videos []*treeNode) []*treeNode {
	if len(videos) <= 1 {
		return videos
	}
	primary := make([]*treeNode, 0, len(videos))
	for _, v := range videos {
		if v != nil && !isExtraOrSampleVideo(v.Name) {
			primary = append(primary, v)
		}
	}
	if len(primary) == 0 {
		return videos
	}
	return primary
}

func filterPrimaryTVVideos(videos []*treeNode) []*treeNode {
	if len(videos) == 0 {
		return videos
	}
	primary := make([]*treeNode, 0, len(videos))
	for _, v := range videos {
		if v == nil {
			continue
		}
		if ShouldSkipEpisode(ParseMediaName(v.Name)) || isExtraOrSampleVideo(v.Name) {
			continue
		}
		primary = append(primary, v)
	}
	return primary
}

func ancestorSeasonDirNumber(node *treeNode) (int, bool) {
	if node == nil {
		return 0, false
	}
	for cur := node.Parent; cur != nil; cur = cur.Parent {
		if n, ok := seasonDirectoryNumber(cur.Name); ok && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

// applySeasonFallback fills Season when the filename has no explicit season marker,
// preferring an explicit ancestor season directory (e.g. "Season 2") and otherwise
// falling back to the locked MediaContext.SeasonNumber.
func applySeasonFallback(node *treeNode, parsed ParsedName, mediaContext MediaContext) ParsedName {
	if parsed.SeasonExplicit || hasExplicitSeasonMarker(nodeNameOrEmpty(node)) {
		return parsed
	}
	if dirSeason, ok := ancestorSeasonDirNumber(node); ok && dirSeason > 0 {
		parsed.Season = dirSeason
		parsed.SeasonExplicit = true
		return parsed
	}
	if mediaContext.SeasonNumber != nil && *mediaContext.SeasonNumber > 0 && parsed.Season <= 1 {
		parsed.Season = *mediaContext.SeasonNumber
		return parsed
	}
	return parsed
}

func nodeNameOrEmpty(node *treeNode) string {
	if node == nil {
		return ""
	}
	return node.Name
}

func validateLockedPlanTree(root *treeNode, mediaExts map[string]bool, mediaContext MediaContext) error {
	if !mediaContext.IsLocked() {
		return nil
	}
	if err := mediaContext.Validate(); err != nil {
		return err
	}

	videos := collectVideoNodes(root, mediaExts)
	if len(videos) == 0 {
		return nil
	}
	if mediaContext.MediaType == "movie" {
		primaryVideos := filterPrimaryMovieVideos(videos)
		if len(primaryVideos) != 1 {
			return newMediaContextError(MediaErrorTypeConflict, "电影订阅快照包含 %d 个视频文件，已阻止整批整理", len(primaryVideos))
		}
		parsed := ParseMediaName(primaryVideos[0].Name)
		if parsed.Season > 0 || parsed.Episode > 0 {
			return newMediaContextError(MediaErrorTypeConflict, "电影订阅资源包含剧集编号: %s", primaryVideos[0].Name)
		}
		return nil
	}

	validEpisodes := 0
	var firstUnparsed string
	for _, video := range videos {
		parsed := ParseMediaName(video.Name)
		if ShouldSkipEpisode(parsed) || isExtraOrSampleVideo(video.Name) {
			continue
		}
		if !isEpisodeName(video.Name) {
			if firstUnparsed == "" {
				firstUnparsed = video.Name
			}
			return newMediaContextError(MediaErrorEpisodeParse, "剧集订阅资源无法解析季集编号: %s", video.Name)
		}
		validEpisodes++
		// 季 0（S00）与集 0（E00）是特典/先导，不属于订阅的正片季与集数范围，
		// 只校验身份，不参与季号与起始集比对，避免整批被拒。
		// 仅当文件名或直系季目录包含显式季标时才做季号冲突校验，
		// 避免无季标文件（如 EP01.mkv 默认 Season=1, SeasonExplicit=false）在订阅第 2 季+时被误拒。
		effectiveSeason := 0
		if parsed.SeasonExplicit && parsed.Season > 0 {
			effectiveSeason = parsed.Season
		} else if dirSeason, ok := ancestorSeasonDirNumber(video); ok && dirSeason > 0 {
			effectiveSeason = dirSeason
		}
		if effectiveSeason > 0 && mediaContext.SeasonNumber != nil && *mediaContext.SeasonNumber > 0 && effectiveSeason != *mediaContext.SeasonNumber {
			return newMediaContextError(MediaErrorIdentity, "文件 %s 的季号 S%02d 与订阅季号 S%02d 不一致", video.Name, effectiveSeason, *mediaContext.SeasonNumber)
		}
		if parsed.Episode > 0 && mediaContext.StartEpisodeNumber > 0 && parsed.Episode < mediaContext.StartEpisodeNumber {
			return newMediaContextError(MediaErrorIdentity, "文件 %s 的集号 E%02d 早于订阅起始集 E%02d", video.Name, parsed.Episode, mediaContext.StartEpisodeNumber)
		}
		if parsed.Episode > 0 && mediaContext.StartEpisodeNumber > 0 && mediaContext.TotalEpisodeCount > 0 {
			lastEpisode := mediaContext.StartEpisodeNumber + mediaContext.TotalEpisodeCount - 1
			if parsed.Episode > lastEpisode {
				return newMediaContextError(MediaErrorIdentity, "文件 %s 的集号 E%02d 超出订阅范围 E%02d-E%02d", video.Name, parsed.Episode, mediaContext.StartEpisodeNumber, lastEpisode)
			}
		}
	}
	if validEpisodes == 0 {
		name := firstUnparsed
		if name == "" && len(videos) > 0 {
			name = videos[0].Name
		}
		return newMediaContextError(MediaErrorEpisodeParse, "剧集订阅资源未包含可解析的正片剧集: %s", name)
	}
	return nil
}
