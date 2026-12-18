package matcher

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/organizer"
)

var (
	// HDR aliases & implication table (directly aligned with MovieClaw models.py):
	// Generic "HDR" normalizes to "HDR10".
	hdrAliases = map[string]string{
		"HDR":         "HDR10",
		"DOVI":        "DV",
		"DOLBYVISION": "DV",
	}
	// DV Profile 8 carries an HDR10 base layer; HDR10+ extends HDR10.
	// Used ONLY for ranking/upgrade comparisons, NEVER for whitelist filtering.
	hdrImplies = map[string][]string{
		"DV":     {"HDR10"},
		"HDR10+": {"HDR10"},
	}

	dvP5RE       = regexp.MustCompile(`(?i)(?:\bdv[\s._-]*p5\b|\bdovi[\s._-]*p5\b|profile[\s._-]*5\b|\bp5\b.*(?:dv|dovi|dolby))`)
	zhSubRE      = regexp.MustCompile(`(?i)(?:中字|简繁|繁简|简中|繁中|双语|雙語|特效字幕|内封中|內封中|内嵌中|內嵌中|中英|chs|cht|zh[\-_]?(?:cn|tw|hk|hans|hant)\b|chinese[\s._-]*sub)`)
	enSubRE      = regexp.MustCompile(`(?i)(?:英字|中英|双语|雙語|\beng[\s._-]*sub|\benglish[\s._-]*sub)`)
	jaSubRE      = regexp.MustCompile(`(?i)(?:日字|日中|\bjpn[\s._-]*sub|\bjapanese[\s._-]*sub)`)
	zhAudioRE    = regexp.MustCompile(`(?i)(?:国语|國語|国配|國配|国粤|國粵|粤语|粵語|普通话|台配|中配|mandarin|cantonese)`)
	enAudioRE    = regexp.MustCompile(`(?i)(?:英语|英語|英配|english[\s._-]*audio)`)
	jaAudioRE    = regexp.MustCompile(`(?i)(?:日语|日語|日配|japanese[\s._-]*audio)`)
	platformPATs = []struct {
		id string
		re *regexp.Regexp
	}{
		{"nf", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:nf|netflix)(?:$|[\s._\-\]\)])`)},
		{"amzn", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:amzn|amazon)(?:$|[\s._\-\]\)])`)},
		{"atvp", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:atvp|appletv\+?)(?:$|[\s._\-\]\)])`)},
		{"dsnp", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:dsnp|disney\+?)(?:$|[\s._\-\]\)])`)},
		{"hmax", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:hmax|max)(?:$|[\s._\-\]\)])`)},
		{"bglobal", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:bglobal|bilibili|baha)(?:$|[\s._\-\]\)])`)},
		{"kktv", regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:kktv|friDay|myvideo|iqiyi|iq|wetv|youku|mgtv)(?:$|[\s._\-\]\)])`)},
	}

	ResolutionRank = map[string]int{
		"480p":  1,
		"720p":  2,
		"1080p": 3,
		"2160p": 4,
	}
	SourceTierRank = map[string]int{
		"tv":      1,
		"rip":     2,
		"web-dl":  3,
		"blu-ray": 4,
		"remux":   5,
	}
)

// ParseCandidate extracts normalized identity and quality attributes from CandidateInput.
func ParseCandidate(cand CandidateInput) ParsedCandidate {
	p := organizer.ParseMediaName(cand.Title)
	combined := strings.TrimSpace(cand.Title + " " + cand.Subtitle)
	lowerCombined := strings.ToLower(combined)

	season, episodes, isPack, maxEp := extractEpisodesFromText(cand.Title, cand.Subtitle, cand.SeasonHint, cand.EpisodeHint)
	year := p.Year
	if year == 0 && cand.Subtitle != "" {
		year = organizer.ParseMediaName(cand.Subtitle).Year
	}

	hdrs := canonicalHDRList(p.HDRFormats)
	if len(hdrs) == 0 {
		hdrs = detectHDRFallback(lowerCombined)
	}
	isDVP5 := dvP5RE.MatchString(combined)
	if isDVP5 && !containsStr(hdrs, "DV") {
		hdrs = append(hdrs, "DV")
	}

	subLangs := extractSubtitleLangs(p.Subtitles, combined)
	audioLangs := extractAudioLangs(p.AudioLanguages, combined)
	platforms := extractPlatforms(combined)

	releaseGroup := strings.TrimSpace(p.ReleaseGroup)
	if releaseGroup == "" {
		releaseGroup = extractReleaseGroupFallback(cand.Title)
	}

	return ParsedCandidate{
		TitleSegments:     extractTitleSegments(cand.Title, cand.Subtitle),
		Year:              year,
		YearRange:         hasMovieYearRange(cand.Title),
		Season:            season,
		Episodes:          episodes,
		IsSeasonPack:      isPack,
		MaxEpisodeHint:    maxEp,
		Resolution:        normalizeResolution(p.Quality, lowerCombined),
		SourceTier:        normalizeSourceTier(p.Source, p.ReleaseType, lowerCombined),
		VideoCodec:        normalizeVideoCodec(p.VideoCodec, lowerCombined),
		HDRFormats:        hdrs,
		IsDVP5:            isDVP5,
		SubtitleLanguages: subLangs,
		AudioLanguages:    audioLangs,
		Platforms:         platforms,
		ReleaseGroup:      releaseGroup,
	}
}

func CanonicalHDR(v string) string {
	u := strings.ToUpper(strings.TrimSpace(v))
	u = strings.ReplaceAll(u, " ", "")
	if mapped, ok := hdrAliases[u]; ok {
		return mapped
	}
	return u
}

// HDRValues returns declared HDR set for strict whitelist filtering ("SDR" when empty).
func HDRValues(tags []string) map[string]bool {
	if len(tags) == 0 {
		return map[string]bool{"SDR": true}
	}
	out := make(map[string]bool, len(tags))
	for _, t := range tags {
		if c := CanonicalHDR(t); c != "" {
			out[c] = true
		}
	}
	if len(out) == 0 {
		out["SDR"] = true
	}
	return out
}

// HDREffectiveValues expands implied base-layer HDR formats ONLY for accepted formats during ranking/upgrade.
func HDREffectiveValues(tags []string, allowed []string) map[string]bool {
	vals := HDRValues(tags)
	accepted := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		accepted[CanonicalHDR(a)] = true
	}
	// If allowed is empty, every declared tag is accepted.
	acceptAll := len(accepted) == 0
	for tag := range vals {
		if acceptAll || accepted[tag] {
			for _, implied := range hdrImplies[tag] {
				vals[implied] = true
			}
		}
	}
	return vals
}

// PickRuleSet selects the most specific matching RuleSet (multi-condition AND, any_of inside each).
func PickRuleSet(media MediaIdentity, rules []RuleSetCandidate) (*RuleSetCandidate, int) {
	var best *RuleSetCandidate
	bestSpec := -1
	bestPrio := -1 << 30
	var fallback *RuleSetCandidate

	for i := range rules {
		r := &rules[i]
		if r.IsDefault && fallback == nil {
			fallback = r
		}
		matched, specificity := scopeMatches(media, r.Scope)
		if !matched {
			continue
		}
		if specificity > bestSpec || (specificity == bestSpec && r.Priority > bestPrio) {
			best = r
			bestSpec = specificity
			bestPrio = r.Priority
		}
	}
	if best != nil {
		return best, bestSpec
	}
	if fallback != nil {
		return fallback, 0
	}
	return nil, 0
}

func scopeMatches(media MediaIdentity, scope RuleScope) (bool, int) {
	spec := 0
	if len(scope.Kinds) > 0 {
		if !containsFold(scope.Kinds, media.Kind) {
			return false, 0
		}
		spec++
	}
	if len(scope.OriginCountries) > 0 {
		if !intersectsFold(scope.OriginCountries, media.OriginCountries) {
			return false, 0
		}
		spec++
	}
	if len(scope.GenreIDs) > 0 {
		if !intersectsInt(scope.GenreIDs, media.GenreIDs) {
			return false, 0
		}
		spec++
	}
	return true, spec
}

// EvaluateRuleSet runs Level 2 hard-filter checks and preference scoring.
func EvaluateRuleSet(cand CandidateInput, parsed ParsedCandidate, spec RuleSetSpec) RuleVerdict {
	// 1. Exclude DV P5 if configured.
	if spec.ExcludeDVP5 && parsed.IsDVP5 {
		return RuleVerdict{RejectReason: "excluded:dv_p5"}
	}
	// 2. Resolution whitelist.
	if len(spec.Resolutions) > 0 {
		if parsed.Resolution == "" || !containsFold(spec.Resolutions, parsed.Resolution) {
			return RuleVerdict{RejectReason: fmt.Sprintf("resolution_not_allowed:%s", parsed.Resolution)}
		}
	}
	// 3. Source tier whitelist.
	if len(spec.SourceTiers) > 0 {
		if parsed.SourceTier == "" || !containsFold(spec.SourceTiers, parsed.SourceTier) {
			return RuleVerdict{RejectReason: fmt.Sprintf("source_tier_not_allowed:%s", parsed.SourceTier)}
		}
	}
	// 4. Video codec whitelist.
	if len(spec.VideoCodecs) > 0 {
		if parsed.VideoCodec == "" || !containsFold(spec.VideoCodecs, parsed.VideoCodec) {
			return RuleVerdict{RejectReason: fmt.Sprintf("codec_not_allowed:%s", parsed.VideoCodec)}
		}
	}
	// 5. HDR strict whitelist filtering: ALL declared tags must be inside HDRAllowed.
	if len(spec.HDRAllowed) > 0 {
		allowed := make(map[string]bool, len(spec.HDRAllowed))
		for _, h := range spec.HDRAllowed {
			allowed[CanonicalHDR(h)] = true
		}
		for tag := range HDRValues(parsed.HDRFormats) {
			if !allowed[tag] {
				return RuleVerdict{RejectReason: fmt.Sprintf("hdr_not_allowed:%s", tag)}
			}
		}
	}
	// 6. Subtitle / Audio language requirements.
	if len(spec.SubtitleLanguages) > 0 && !intersectsFold(spec.SubtitleLanguages, parsed.SubtitleLanguages) {
		return RuleVerdict{RejectReason: "subtitle_language_missing"}
	}
	if len(spec.AudioLanguages) > 0 && !intersectsFold(spec.AudioLanguages, parsed.AudioLanguages) {
		return RuleVerdict{RejectReason: "audio_language_missing"}
	}
	// 7. Release group include/exclude.
	if len(spec.IncludeGroups) > 0 && !containsFold(spec.IncludeGroups, parsed.ReleaseGroup) {
		return RuleVerdict{RejectReason: "release_group_not_included"}
	}
	if len(spec.ExcludeGroups) > 0 && parsed.ReleaseGroup != "" && containsFold(spec.ExcludeGroups, parsed.ReleaseGroup) {
		return RuleVerdict{RejectReason: "release_group_excluded"}
	}
	// 8. Exclude keywords.
	combined := strings.ToLower(cand.Title + " " + cand.Subtitle)
	for _, kw := range spec.ExcludeKeywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw != "" && strings.Contains(combined, kw) {
			return RuleVerdict{RejectReason: "keyword_excluded:" + kw}
		}
	}
	// 9. PT-specific constraints (seeders, free, H&R, size).
	if spec.MinSeeders > 0 && cand.SourceKind == "torrent" {
		if cand.Seeders == nil || *cand.Seeders < spec.MinSeeders {
			return RuleVerdict{RejectReason: "seeders_below_min"}
		}
	}
	if spec.FreeOnly && cand.SourceKind == "torrent" {
		if cand.DownloadFactor == nil || *cand.DownloadFactor > 0 {
			return RuleVerdict{RejectReason: "not_free_promo"}
		}
	}
	if spec.ExcludeHR && cand.SourceKind == "torrent" {
		if cand.HitAndRun != nil && *cand.HitAndRun {
			return RuleVerdict{RejectReason: "excluded:hit_and_run"}
		}
	}
	if cand.SizeBytes > 0 {
		gb := float64(cand.SizeBytes) / (1024 * 1024 * 1024)
		if spec.MinSizeGB > 0 && gb < spec.MinSizeGB {
			return RuleVerdict{RejectReason: "size_below_min"}
		}
		if spec.MaxSizeGB > 0 && gb > spec.MaxSizeGB {
			return RuleVerdict{RejectReason: "size_above_max"}
		}
	}

	// Scoring: resolution + source + HDR (with implication expansion!) + codec + delivery priority.
	qScore := 0.0
	qScore += prefScore(parsed.Resolution, spec.Resolutions, ResolutionRank[parsed.Resolution], 40)
	qScore += prefScore(parsed.SourceTier, spec.SourceTiers, SourceTierRank[parsed.SourceTier], 30)
	qScore += hdrRankScore(parsed.HDRFormats, spec.HDRAllowed)
	qScore += prefScore(parsed.VideoCodec, spec.VideoCodecs, codecRank(parsed.VideoCodec), 8)
	if containsFold(parsed.SubtitleLanguages, "zh") {
		qScore += 6
	}

	srcBonus := deliveryBonus(cand.SourceKind, spec.DeliveryOrder)
	return RuleVerdict{
		Accepted:     true,
		Score:        qScore + srcBonus,
		QualityScore: qScore,
		SourceBonus:  srcBonus,
	}
}

// IsRuleUpgrade checks whether incoming strictly upgrades current along the configured upgrade ladder
// (default ["resolution", "source"], optionally "hdr", "video_codec"), using HDR implication expansion
// so DV/HDR10+ never causes pointless churn against HDR10.
func IsRuleUpgrade(incoming, current QualitySnapshot, spec RuleSetSpec, ladder []string) bool {
	if current.Version <= 0 {
		return false
	}
	if len(ladder) == 0 {
		ladder = []string{"resolution", "source"}
	}
	for _, rawDim := range ladder {
		dim := strings.ToLower(strings.TrimSpace(rawDim))
		switch dim {
		case "resolution":
			inc := dimRank(incoming.Resolution, spec.Resolutions, ResolutionRank[strings.ToLower(incoming.Resolution)])
			cur := dimRank(current.Resolution, spec.Resolutions, ResolutionRank[strings.ToLower(current.Resolution)])
			if inc != cur {
				return inc > cur
			}
		case "source", "source_tier":
			inc := dimRank(incoming.SourceTier, spec.SourceTiers, SourceTierRank[strings.ToLower(incoming.SourceTier)])
			cur := dimRank(current.SourceTier, spec.SourceTiers, SourceTierRank[strings.ToLower(current.SourceTier)])
			if inc != cur {
				return inc > cur
			}
		case "hdr":
			inc := hdrRankScore(incoming.HDR, spec.HDRAllowed)
			cur := hdrRankScore(current.HDR, spec.HDRAllowed)
			if inc != cur {
				return inc > cur
			}
		case "video_codec", "codec":
			inc := dimRank(incoming.VideoCodec, spec.VideoCodecs, codecRank(strings.ToLower(incoming.VideoCodec)))
			cur := dimRank(current.VideoCodec, spec.VideoCodecs, codecRank(strings.ToLower(current.VideoCodec)))
			if inc != cur {
				return inc > cur
			}
		}
	}
	return false
}

// RuleUpgradeCutoffReached reports whether current has already reached the maximum
// achievable rank across every dimension in ladder so no incoming release can strictly upgrade it.
func RuleUpgradeCutoffReached(current QualitySnapshot, spec RuleSetSpec, ladder []string) bool {
	if current.Version <= 0 {
		return false
	}
	if len(ladder) == 0 {
		ladder = []string{"resolution", "source"}
	}
	for _, rawDim := range ladder {
		dim := strings.ToLower(strings.TrimSpace(rawDim))
		switch dim {
		case "resolution":
			cur := dimRank(current.Resolution, spec.Resolutions, ResolutionRank[strings.ToLower(current.Resolution)])
			maxRank := 4 // 2160p
			if len(spec.Resolutions) > 0 {
				top := spec.Resolutions[0]
				maxRank = dimRank(top, spec.Resolutions, ResolutionRank[strings.ToLower(top)])
			}
			if cur < maxRank {
				return false
			}
		case "source", "source_tier":
			cur := dimRank(current.SourceTier, spec.SourceTiers, SourceTierRank[strings.ToLower(current.SourceTier)])
			maxRank := 5 // remux
			if len(spec.SourceTiers) > 0 {
				top := spec.SourceTiers[0]
				maxRank = dimRank(top, spec.SourceTiers, SourceTierRank[strings.ToLower(top)])
			}
			if cur < maxRank {
				return false
			}
		case "hdr":
			cur := hdrRankScore(current.HDR, spec.HDRAllowed)
			order := spec.HDRAllowed
			if len(order) == 0 {
				order = []string{"DV", "HDR10+", "HDR10", "HLG", "SDR"}
			}
			maxScore := float64(len(order)) * 4.0
			if cur < maxScore {
				return false
			}
		case "video_codec", "codec":
			cur := dimRank(current.VideoCodec, spec.VideoCodecs, codecRank(strings.ToLower(current.VideoCodec)))
			maxRank := 3 // hevc / av1
			if len(spec.VideoCodecs) > 0 {
				top := spec.VideoCodecs[0]
				maxRank = dimRank(top, spec.VideoCodecs, codecRank(strings.ToLower(top)))
			}
			if cur < maxRank {
				return false
			}
		}
	}
	return true
}

func dimRank(val string, preferred []string, fallback int) int {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if len(preferred) > 0 {
		for i, p := range preferred {
			if strings.EqualFold(strings.TrimSpace(p), val) {
				return (len(preferred) - i) * 10
			}
		}
	}
	return fallback
}

func hdrRankScore(tags []string, allowed []string) float64 {
	eff := HDREffectiveValues(tags, allowed)
	order := allowed
	if len(order) == 0 {
		order = []string{"DV", "HDR10+", "HDR10", "HLG", "SDR"}
	}
	for i, pref := range order {
		if eff[CanonicalHDR(pref)] {
			return float64(len(order)-i) * 4.0
		}
	}
	return 0
}

func prefScore(val string, order []string, fallbackRank int, weight float64) float64 {
	if val == "" {
		return 0
	}
	if len(order) > 0 {
		for i, item := range order {
			if strings.EqualFold(item, val) {
				return weight * float64(len(order)-i) / float64(len(order))
			}
		}
	}
	return float64(fallbackRank) * (weight / 5.0)
}

func deliveryBonus(sourceKind string, order []string) float64 {
	method := sourceKindToDelivery(sourceKind)
	if len(order) == 0 {
		order = []string{"cloud_share", "hexpool_rapid", "cloud_offline", "pt_upload"}
	}
	for i, m := range order {
		if strings.EqualFold(m, method) {
			return float64(len(order)-i) * 15.0
		}
	}
	return 0
}

func sourceKindToDelivery(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "hexpool", "hexpool_rapid":
		return "hexpool_rapid"
	case "pinned_share":
		return "pinned_share"
	case "cloud_share":
		return "cloud_share"
	case "magnet":
		return "cloud_offline"
	default:
		return "pt_upload"
	}
}

func codecRank(c string) int {
	switch c {
	case "av1":
		return 3
	case "hevc":
		return 3
	case "avc":
		return 2
	default:
		return 1
	}
}

func SnapshotFromParsed(p ParsedCandidate) QualitySnapshot {
	return QualitySnapshot{
		Version:           SnapshotVersion,
		Resolution:        p.Resolution,
		SourceTier:        p.SourceTier,
		HDR:               append([]string{}, p.HDRFormats...),
		VideoCodec:        p.VideoCodec,
		ReleaseGroup:      p.ReleaseGroup,
		Platforms:         append([]string{}, p.Platforms...),
		SubtitleLanguages: append([]string{}, p.SubtitleLanguages...),
		AudioLanguages:    append([]string{}, p.AudioLanguages...),
	}
}

func normalizeResolution(q, lower string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	switch {
	case strings.Contains(q, "2160") || strings.Contains(q, "4k"):
		return "2160p"
	case strings.Contains(q, "1080"):
		return "1080p"
	case strings.Contains(q, "720"):
		return "720p"
	case strings.Contains(q, "480"):
		return "480p"
	case strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd"):
		return "2160p"
	case strings.Contains(lower, "1080p") || strings.Contains(lower, "1080i"):
		return "1080p"
	case strings.Contains(lower, "720p"):
		return "720p"
	default:
		return ""
	}
}

func normalizeSourceTier(src, relType, lower string) string {
	s := strings.ToLower(strings.TrimSpace(src + " " + relType))
	switch {
	case strings.Contains(s, "remux") || strings.Contains(lower, "remux"):
		return "remux"
	case strings.Contains(s, "blu-ray") || strings.Contains(s, "bluray") || strings.Contains(lower, "bluray") || strings.Contains(lower, "blu-ray"):
		if strings.Contains(lower, "bdrip") || strings.Contains(lower, "encode") || strings.Contains(lower, "x265") || strings.Contains(lower, "x264") {
			return "rip"
		}
		return "blu-ray"
	case strings.Contains(s, "web-dl") || strings.Contains(s, "webdl") || strings.Contains(lower, "web-dl") || strings.Contains(lower, "webdl"):
		return "web-dl"
	case strings.Contains(s, "webrip") || strings.Contains(s, "bdrip") || strings.Contains(lower, "webrip") || strings.Contains(lower, "bdrip"):
		return "rip"
	case strings.Contains(s, "hdtv") || strings.Contains(lower, "hdtv"):
		return "tv"
	default:
		return ""
	}
}

func normalizeVideoCodec(vc, lower string) string {
	c := strings.ToLower(strings.TrimSpace(vc))
	switch {
	case strings.Contains(c, "265") || strings.Contains(c, "hevc") || strings.Contains(lower, "x265") || strings.Contains(lower, "h265") || strings.Contains(lower, "h.265") || strings.Contains(lower, "hevc"):
		return "hevc"
	case strings.Contains(c, "264") || strings.Contains(c, "avc") || strings.Contains(lower, "x264") || strings.Contains(lower, "h264") || strings.Contains(lower, "h.264") || strings.Contains(lower, "avc"):
		return "avc"
	case strings.Contains(c, "av1") || strings.Contains(lower, "av1"):
		return "av1"
	default:
		return ""
	}
}

func canonicalHDRList(tags []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range tags {
		c := CanonicalHDR(t)
		if c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

func detectHDRFallback(lower string) []string {
	var out []string
	if strings.Contains(lower, "hdr10+") {
		out = append(out, "HDR10+")
	} else if strings.Contains(lower, "hdr10") || regexp.MustCompile(`(?:^|[\s._\-\[\(])hdr(?:$|[\s._\-\]\)])`).MatchString(lower) {
		out = append(out, "HDR10")
	}
	if regexp.MustCompile(`(?:^|[\s._\-\[\(])(?:dv|dovi|dolby[\s._-]*vision)(?:$|[\s._\-\]\)])`).MatchString(lower) {
		out = append(out, "DV")
	}
	if regexp.MustCompile(`(?:^|[\s._\-\[\(])hlg(?:$|[\s._\-\]\)])`).MatchString(lower) {
		out = append(out, "HLG")
	}
	sort.Strings(out)
	return out
}

func extractSubtitleLangs(parsedSubs []string, combined string) []string {
	seen := map[string]bool{}
	add := func(code string) {
		if code != "" {
			seen[code] = true
		}
	}
	for _, s := range parsedSubs {
		ls := strings.ToLower(s)
		switch {
		case strings.Contains(ls, "中") || strings.Contains(ls, "zh") || strings.Contains(ls, "chs") || strings.Contains(ls, "cht") || strings.Contains(ls, "简") || strings.Contains(ls, "繁"):
			add("zh")
		case strings.Contains(ls, "英") || strings.Contains(ls, "en"):
			add("en")
		case strings.Contains(ls, "日") || strings.Contains(ls, "ja") || strings.Contains(ls, "jp"):
			add("ja")
		}
	}
	if zhSubRE.MatchString(combined) {
		add("zh")
	}
	if enSubRE.MatchString(combined) {
		add("en")
	}
	if jaSubRE.MatchString(combined) {
		add("ja")
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func extractAudioLangs(parsedAudio []string, combined string) []string {
	seen := map[string]bool{}
	add := func(code string) {
		if code != "" {
			seen[code] = true
		}
	}
	for _, a := range parsedAudio {
		la := strings.ToLower(a)
		switch {
		case strings.Contains(la, "国") || strings.Contains(la, "國") || strings.Contains(la, "粤") || strings.Contains(la, "粵") || strings.Contains(la, "zh") || strings.Contains(la, "mandarin") || strings.Contains(la, "cantonese"):
			add("zh")
		case strings.Contains(la, "英") || strings.Contains(la, "en"):
			add("en")
		case strings.Contains(la, "日") || strings.Contains(la, "ja") || strings.Contains(la, "jp"):
			add("ja")
		}
	}
	if zhAudioRE.MatchString(combined) {
		add("zh")
	}
	if enAudioRE.MatchString(combined) {
		add("en")
	}
	if jaAudioRE.MatchString(combined) {
		add("ja")
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func extractPlatforms(combined string) []string {
	var out []string
	for _, p := range platformPATs {
		if p.re.MatchString(combined) {
			out = append(out, p.id)
		}
	}
	sort.Strings(out)
	return out
}

var (
	trailingGroupRE = regexp.MustCompile(`-([A-Za-z][A-Za-z0-9@._]{1,24})$`)
	leadingFansubRE = regexp.MustCompile(`^\[([^\[\]]{2,24})\]`)
	nonGroupTokens  = map[string]bool{
		"dl": true, "ray": true, "hd": true, "ma": true, "rip": true,
		"264": true, "265": true, "hevc": true, "avc": true, "hdr": true,
		"hdr10": true, "dv": true, "dovi": true, "sdr": true, "remux": true,
		"web": true, "hdtv": true, "aac": true, "ddp": true, "atmos": true,
		"dts": true, "flac": true, "10bit": true, "8bit": true, "chs": true, "cht": true,
	}
)

func extractReleaseGroupFallback(title string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return ""
	}
	// Strip common video file extension if present.
	lower := strings.ToLower(t)
	for _, ext := range []string{".mkv", ".mp4", ".ts", ".m2ts", ".avi", ".mov", ".iso"} {
		if strings.HasSuffix(lower, ext) {
			t = strings.TrimSpace(t[:len(t)-len(ext)])
			break
		}
	}
	if m := trailingGroupRE.FindStringSubmatch(t); len(m) == 2 {
		g := strings.TrimSpace(m[1])
		if !nonGroupTokens[strings.ToLower(g)] {
			return g
		}
	}
	if m := leadingFansubRE.FindStringSubmatch(t); len(m) == 2 {
		g := strings.TrimSpace(m[1])
		if g != "" && !nonGroupTokens[strings.ToLower(g)] {
			return g
		}
	}
	return ""
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

func containsFold(slice []string, target string) bool {
	if target == "" {
		return false
	}
	for _, s := range slice {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func intersectsFold(a, b []string) bool {
	for _, x := range a {
		if containsFold(b, x) {
			return true
		}
	}
	return false
}

func intersectsInt(a, b []int) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
