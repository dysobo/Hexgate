package organizer

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

// DirectTargetInput holds the inputs required to compute final canonical cloud paths
// for locally downloaded media files before uploading (Scheme B: rename on hardlink,
// upload directly to the final cloud directory, skip cloud staging & cloud move/rename).
type DirectTargetInput struct {
	Task        gcfg.OrganizerTask
	MoviePolicy gcfg.CategoryPolicy
	TVPolicy    gcfg.CategoryPolicy
	TMDBAPIKey  string
	Language    string
	Region      string
	MediaType   string // "movie" | "tv"
	TMDBID      int
	Title       string
	Year        int
	SeasonHint  *int
	Files       []string
	// Optional pre-resolved TMDBMatch (primarily for testing or callers with cached TMDB info).
	Match *TMDBMatch
}

// DirectTargetFile describes the computed canonical rename & final cloud path for one local file.
type DirectTargetFile struct {
	SourcePath       string
	StageRelPath     string
	RemoteDir        string
	RemoteFileName   string
	RemoteTargetPath string
	Skip             bool
	SkipReason       string
	MediaType        string
	TMDBID           int
	TMDBTitle        string
	TMDBYear         int
	Season           int
	Episode          int
	Quality          string
	Source           string
	VideoCodec       string
	Confidence       string
}

// DirectTargetPlan is the full direct-upload rename plan for a batch of local PT files.
type DirectTargetPlan struct {
	RemoteRoot string
	Files      []DirectTargetFile
}

// PlanDirectTargets computes canonical directory/file names using the exact same rules
// as the cloud organizer (category policy, movieBaseName, seasonDirName, naming fields,
// and episode sequence normalization). Any ambiguity returns an error so callers can
// safely fall back to the traditional cloud-staging + cloud-organizer flow.
func PlanDirectTargets(ctx context.Context, input DirectTargetInput) (*DirectTargetPlan, error) {
	mediaType := normalizedMediaType(input.MediaType)
	if mediaType != "movie" && mediaType != "tv" {
		return nil, fmt.Errorf("不支持的媒体类型: %s", input.MediaType)
	}
	if len(input.Files) == 0 {
		return nil, fmt.Errorf("待规划文件列表为空")
	}

	var destRoot string
	var policy gcfg.CategoryPolicy
	if mediaType == "movie" {
		destRoot = cleanRemotePath(input.Task.MovieDestPath)
		policy = input.MoviePolicy
	} else {
		destRoot = cleanRemotePath(input.Task.TVDestPath)
		policy = input.TVPolicy
	}
	if destRoot == "" {
		return nil, fmt.Errorf("整理任务未配置 %s 目标目录", mediaType)
	}

	match, err := resolveDirectTMDBMatch(ctx, input, mediaType, policy)
	if err != nil {
		return nil, err
	}

	baseName := movieBaseName(match)
	if strings.TrimSpace(baseName) == "" {
		return nil, fmt.Errorf("无法生成有效的媒体目录名")
	}
	categoryPath := cleanRemotePath(categoryDestPath(destRoot, match, policy))
	seenTargets := make(map[string]struct{}, len(input.Files))
	plan := &DirectTargetPlan{
		RemoteRoot: destRoot,
		Files:      make([]DirectTargetFile, 0, len(input.Files)),
	}

	if mediaType == "movie" {
		activeCount := 0
		for _, src := range input.Files {
			fileName := filepath.Base(src)
			parsed := ParseMediaName(fileName)
			newName := FormatMovieFileNameWithFields(match, parsed, filepath.Ext(fileName), input.Task.MovieNamingFields)
			remoteDir := cleanRemotePath(sourcePath(categoryPath, baseName))
			remoteTarget := cleanRemotePath(sourcePath(remoteDir, newName))
			if _, dup := seenTargets[strings.ToLower(remoteTarget)]; dup {
				return nil, fmt.Errorf("多文件目标路径冲突: %s", remoteTarget)
			}
			seenTargets[strings.ToLower(remoteTarget)] = struct{}{}
			plan.Files = append(plan.Files, DirectTargetFile{
				SourcePath:       src,
				StageRelPath:     relativeUnderRoot(destRoot, remoteTarget),
				RemoteDir:        remoteDir,
				RemoteFileName:   newName,
				RemoteTargetPath: remoteTarget,
				MediaType:        mediaType,
				TMDBID:           match.ID,
				TMDBTitle:        match.Title,
				TMDBYear:         match.Year,
				Quality:          parsed.Quality,
				Source:           parsed.Source,
				VideoCodec:       parsed.VideoCodec,
				Confidence:       match.Confidence,
			})
			activeCount++
		}
		if activeCount == 0 {
			return nil, fmt.Errorf("没有可上传的电影正片文件")
		}
		return plan, nil
	}

	// TV show planning: parse all episodes together so NormalizeEpisodeSequenceForMatch
	// sees the full batch (matching planTVDirectoryResource behavior).
	parsedList := make([]ParsedName, len(input.Files))
	for i, src := range input.Files {
		fileName := filepath.Base(src)
		ep := ParseMediaName(fileName)
		if !ep.SeasonExplicit && !hasExplicitSeasonMarker(fileName) {
			if dirSeason := parseSeasonFromPathDirs(strings.ReplaceAll(src, "\\", "/")); dirSeason > 0 {
				ep.Season = dirSeason
				ep.SeasonExplicit = true
			} else if input.SeasonHint != nil && *input.SeasonHint > 0 && ep.Season <= 1 {
				ep.Season = *input.SeasonHint
			}
		}
		parsedList[i] = ep
	}
	episodes := NormalizeEpisodeSequenceForMatch(parsedList, match)

	activeCount := 0
	for i, src := range input.Files {
		fileName := filepath.Base(src)
		ep := episodes[i]
		if ShouldSkipEpisode(ep) {
			plan.Files = append(plan.Files, DirectTargetFile{
				SourcePath: src,
				Skip:       true,
				SkipReason: "非正片附加内容",
				MediaType:  mediaType,
				TMDBID:     match.ID,
				TMDBTitle:  match.Title,
				TMDBYear:   match.Year,
				Season:     ep.Season,
				Episode:    ep.Episode,
				Confidence: match.Confidence,
			})
			continue
		}
		if !isParsedEpisode(ep, fileName) {
			plan.Files = append(plan.Files, DirectTargetFile{
				SourcePath: src,
				Skip:       true,
				SkipReason: "无法识别集数",
				MediaType:  mediaType,
				TMDBID:     match.ID,
				TMDBTitle:  match.Title,
				TMDBYear:   match.Year,
				Confidence: match.Confidence,
			})
			continue
		}
		newName := FormatEpisodeFileNameWithFields(match, ep, filepath.Ext(fileName), input.Task.TVNamingFields)
		seasonPath := cleanRemotePath(sourcePath(sourcePath(categoryPath, baseName), seasonDirName(ep.Season)))
		remoteTarget := cleanRemotePath(sourcePath(seasonPath, newName))
		if _, dup := seenTargets[strings.ToLower(remoteTarget)]; dup {
			return nil, fmt.Errorf("剧集目标路径冲突: %s", remoteTarget)
		}
		seenTargets[strings.ToLower(remoteTarget)] = struct{}{}
		plan.Files = append(plan.Files, DirectTargetFile{
			SourcePath:       src,
			StageRelPath:     relativeUnderRoot(destRoot, remoteTarget),
			RemoteDir:        seasonPath,
			RemoteFileName:   newName,
			RemoteTargetPath: remoteTarget,
			MediaType:        mediaType,
			TMDBID:           match.ID,
			TMDBTitle:        match.Title,
			TMDBYear:         match.Year,
			Season:           ep.Season,
			Episode:          ep.Episode,
			Quality:          ep.Quality,
			Source:           ep.Source,
			VideoCodec:       ep.VideoCodec,
			Confidence:       match.Confidence,
		})
		activeCount++
	}
	if activeCount == 0 {
		return nil, fmt.Errorf("没有可上传的剧集正片文件")
	}
	return plan, nil
}

func resolveDirectTMDBMatch(ctx context.Context, input DirectTargetInput, mediaType string, policy gcfg.CategoryPolicy) (*TMDBMatch, error) {
	if input.Match != nil {
		m := *input.Match
		if m.Type == "" {
			m.Type = mediaType
		}
		if strings.TrimSpace(input.Title) != "" && strings.TrimSpace(m.Title) == "" {
			m.Title = strings.TrimSpace(input.Title)
		}
		if m.Year == 0 && input.Year > 0 {
			m.Year = input.Year
		}
		if m.Confidence == "" {
			m.Confidence = ConfidenceLocked
		}
		return &m, nil
	}

	if input.TMDBID > 0 && strings.TrimSpace(input.TMDBAPIKey) != "" {
		tmdb := NewTMDBClient(input.TMDBAPIKey, input.Language, input.Region)
		match, err := tmdb.GetByID(ctx, mediaType, input.TMDBID)
		if err == nil && match != nil {
			if strings.TrimSpace(input.Title) != "" {
				match.Title = strings.TrimSpace(input.Title)
			}
			if input.Year > 0 {
				match.Year = input.Year
			}
			match.Confidence = ConfidenceLocked
			return match, nil
		}
		// If category rules need TMDB genre/country/language metadata, do not guess
		// offline — return error so caller falls back to cloud staging safely.
		if categoryPolicyNeedsTMDBMetadata(policy) {
			return nil, fmt.Errorf("获取 TMDB 分类元数据失败: %w", err)
		}
	} else if categoryPolicyNeedsTMDBMetadata(policy) {
		return nil, fmt.Errorf("缺少 TMDB ID 或 API Key，无法按分类策略直传")
	}

	if strings.TrimSpace(input.Title) == "" {
		return nil, fmt.Errorf("缺少规范媒体标题")
	}
	return &TMDBMatch{
		ID:         input.TMDBID,
		Type:       mediaType,
		Title:      strings.TrimSpace(input.Title),
		Year:       input.Year,
		Confidence: ConfidenceLocked,
	}, nil
}

func categoryPolicyNeedsTMDBMetadata(policy gcfg.CategoryPolicy) bool {
	for _, rule := range policy {
		if strings.TrimSpace(rule.Name) == "" {
			continue
		}
		if strings.TrimSpace(rule.GenreIDs) != "" ||
			strings.TrimSpace(rule.OriginalLanguage) != "" ||
			strings.TrimSpace(rule.OriginCountry) != "" {
			return true
		}
	}
	return false
}

func relativeUnderRoot(root, full string) string {
	root = strings.Trim(cleanRemotePath(root), "/")
	full = strings.Trim(cleanRemotePath(full), "/")
	if root != "" && strings.HasPrefix(full, root+"/") {
		return strings.TrimPrefix(full, root+"/")
	}
	return full
}
