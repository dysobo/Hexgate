package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type knownShareMeta struct {
	ShareID     int64
	ResourceID  int64
	ShareKind   string
	OfflineType string
	UnlockCost  int
	IsUnlocked  bool
}

func formatExternalID(shareID, resourceID int64) string {
	if resourceID > 0 {
		return fmt.Sprintf("dian115:%d:%d", shareID, resourceID)
	}
	return fmt.Sprintf("dian115:%d", shareID)
}

func parseExternalID(raw string) (shareID int64, resourceID int64, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, false
	}
	s = strings.TrimPrefix(s, "dian115:")
	parts := strings.Split(s, ":")
	sid, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || sid <= 0 {
		return 0, 0, false
	}
	var rid int64
	if len(parts) >= 2 {
		if v, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil && v > 0 {
			rid = v
		}
	}
	return sid, rid, true
}

func (i *dian115Instance) rememberShare(sh portalShare, fallbackResourceID int64) {
	rid := int64(sh.ResourceID)
	if rid <= 0 {
		rid = fallbackResourceID
	}
	i.knownMu.Lock()
	if i.knownShares == nil {
		i.knownShares = make(map[int64]knownShareMeta)
	}
	// Keep memory bounded.
	if len(i.knownShares) > 4096 {
		i.knownShares = make(map[int64]knownShareMeta)
	}
	i.knownShares[int64(sh.ID)] = knownShareMeta{
		ShareID:     int64(sh.ID),
		ResourceID:  rid,
		ShareKind:   strings.ToLower(strings.TrimSpace(string(sh.ShareKind))),
		OfflineType: strings.ToLower(strings.TrimSpace(string(sh.OfflineType))),
		UnlockCost:  int(sh.UnlockCost),
		IsUnlocked:  bool(sh.IsUnlocked),
	}
	i.knownMu.Unlock()
}

func (i *dian115Instance) lookupKnownShare(shareID int64) (knownShareMeta, bool) {
	i.knownMu.RLock()
	defer i.knownMu.RUnlock()
	m, ok := i.knownShares[shareID]
	return m, ok
}

func (i *dian115Instance) SearchSources(ctx context.Context, req vfsplugin.SourceSearchRequest) (*vfsplugin.SourceItemsResponse, error) {
	if req.TMDBID <= 0 {
		return &vfsplugin.SourceItemsResponse{
			Items:    []vfsplugin.SourceItem{},
			Warnings: []string{"颠影按 TMDB ID 精确检索，请从发现/订阅或带 TMDB ID 的搜索发起"},
		}, nil
	}

	mediaType := normalizeMediaType(req.Kind)
	season := req.Season
	if mediaType == "tv" && season <= 0 {
		season = 1
	}
	if mediaType != "tv" {
		season = 0
	}

	detail, err := i.client.GetResourceDetail(ctx, mediaType, req.TMDBID, season)
	if err != nil {
		return nil, err
	}
	if detail == nil || len(detail.Shares) == 0 {
		return &vfsplugin.SourceItemsResponse{Items: []vfsplugin.SourceItem{}}, nil
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}

	providerFilter := make(map[string]struct{}, len(req.Providers))
	for _, p := range req.Providers {
		if norm := strings.ToLower(strings.TrimSpace(p)); norm != "" {
			providerFilter[norm] = struct{}{}
		}
	}

	items := make([]vfsplugin.SourceItem, 0, len(detail.Shares))
	for _, sh := range detail.Shares {
		shareID := int64(sh.ID)
		if shareID <= 0 {
			continue
		}
		if isInactiveShareStatus(string(sh.Status)) {
			continue
		}
		i.rememberShare(sh, int64(detail.Resource.ID))

		sourceKind, provider := classifyPortalShare(sh)
		if sourceKind == "" {
			continue
		}
		if sourceKind != "cloud_share" && !i.includeOffline {
			continue
		}
		if len(providerFilter) > 0 {
			if _, ok := providerFilter[provider]; !ok {
				continue
			}
		}

		resID := int64(sh.ResourceID)
		if resID <= 0 {
			resID = int64(detail.Resource.ID)
		}
		extID := formatExternalID(shareID, resID)

		// Resolve already-cached link (0 API calls, 0 points).
		downloadURL := ""
		receiveCode := ""
		ed2k := ""
		unlocked := bool(sh.IsUnlocked)
		requiresUnlock := true
		unlockCost := int(sh.UnlockCost)
		if unlockCost < 0 {
			unlockCost = 0
		}
		if unlocked {
			unlockCost = 0
		}

		if cached, ok := i.store.GetUnlocked(shareID); ok {
			downloadURL = cached.URL
			receiveCode = cached.ReceiveCode
			unlocked = true
			requiresUnlock = false
			unlockCost = 0
		} else if inlineURL, inlineRC := normalizeUnlockedLink(firstNonEmpty(string(sh.URL115), string(sh.URL)), string(sh.ShareCode), string(sh.ReceiveCode)); inlineURL != "" {
			downloadURL = inlineURL
			receiveCode = inlineRC
			unlocked = true
			requiresUnlock = false
			unlockCost = 0
		}

		if sourceKind == "ed2k" && strings.HasPrefix(strings.ToLower(downloadURL), "ed2k://") {
			ed2k = downloadURL
		}

		title, subtitle := buildShareTitleAndSubtitle(detail.Resource, sh, mediaType, season)
		itemSeason := resolveShareSeason(sh, mediaType, season)
		itemEpisode := 0
		if len(sh.Episodes) == 1 && sh.Episodes[0] > 0 {
			itemEpisode = sh.Episodes[0]
		}
		filesHint := []string(sh.FileList)
		if len(filesHint) > 50 {
			filesHint = filesHint[:50]
		}

		items = append(items, vfsplugin.SourceItem{
			ExternalID:     extID,
			SourceKind:     sourceKind,
			Provider:       provider,
			Category:       mediaType,
			Title:          title,
			Subtitle:       subtitle,
			DetailURL:      i.client.baseURL + sharePagePath(shareID),
			DownloadURL:    downloadURL,
			ReceiveCode:    receiveCode,
			ED2K:           ed2k,
			IMDbID:         strings.TrimSpace(string(detail.Resource.IMDbID)),
			TMDBID:         req.TMDBID,
			Season:         itemSeason,
			Episode:        itemEpisode,
			SizeBytes:      int64(sh.TotalSizeBytes),
			PublishedAt:    parsePortalTimestamp(string(sh.CreatedAt)),
			FilesHint:      filesHint,
			RequiresUnlock: requiresUnlock,
			UnlockCost:     unlockCost,
			Unlocked:       unlocked,
		})
		if len(items) >= limit {
			break
		}
	}

	return &vfsplugin.SourceItemsResponse{Items: items}, nil
}

func (i *dian115Instance) FetchSourcePayload(ctx context.Context, req vfsplugin.SourcePayloadRequest) (*vfsplugin.SourcePayloadResponse, error) {
	shareID, resourceID, ok := parseExternalID(req.ExternalID)
	if !ok {
		return nil, vfsplugin.NewError(vfsplugin.ErrCodeBadRequest, "无效的颠影资源标识: %q", req.ExternalID)
	}

	// 1. Local cache hit -> zero network call, zero points spent.
	if cached, found := i.store.GetUnlocked(shareID); found {
		return buildPayloadResponse(cached.URL, cached.ReceiveCode, 0, true), nil
	}

	// 2. Enforce point budget guardrails for automatic subscription unlocks.
	known, hasKnown := i.lookupKnownShare(shareID)
	if resourceID <= 0 && hasKnown && known.ResourceID > 0 {
		resourceID = known.ResourceID
	}

	if !req.AllowPaidUnlock {
		cost := 0
		alreadyKnownUnlocked := false
		if hasKnown {
			cost = known.UnlockCost
			alreadyKnownUnlocked = known.IsUnlocked
		}
		if !alreadyKnownUnlocked && cost > 0 {
			if !i.autoUnlockPaid {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "该颠影资源需消耗 %d 积分，自动解锁已关闭（可在插件设置中开启或在主动搜索中手动解锁）", cost)
			}
			if i.maxUnlockCostPerItem > 0 && cost > i.maxUnlockCostPerItem {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "该颠影资源需消耗 %d 积分，超出单次自动解锁上限 %d", cost, i.maxUnlockCostPerItem)
			}
			todaySpent := i.store.TodaySpent(i.client.now())
			if i.dailyPointBudget > 0 && todaySpent+cost > i.dailyPointBudget {
				return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "颠影今日已消耗 %d 积分，本次需 %d 积分，超出每日预算 %d", todaySpent, cost, i.dailyPointBudget)
			}
			if i.minPointsReserve > 0 {
				if pts, okPts := i.client.getLastKnownPoints(); okPts && pts-cost < i.minPointsReserve {
					return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "颠影当前剩余约 %d 积分，解锁将低于保底保留积分 %d", pts, i.minPointsReserve)
				}
			}
		} else if !hasKnown && !i.autoUnlockPaid {
			// Unknown cost (e.g. after server restart before a fresh search) -> refuse paid auto-unlock conservatively.
			return nil, vfsplugin.NewError(vfsplugin.ErrCodeRiskBlocked, "颠影自动积分解锁已关闭且未知该资源积分消耗，请重新搜索或手动解锁")
		}
	}

	// 3. Call /api/portal/unlock (protected by unlock rate limiter & risk cooldown).
	res, err := i.client.UnlockShare(ctx, shareID, resourceID)
	if err != nil {
		return nil, err
	}

	// 4. Persist locally so the same share_id is never charged again.
	i.store.SaveUnlocked(UnlockedShareRecord{
		ShareID:     shareID,
		ResourceID:  resourceID,
		ShareKind:   firstNonEmpty(res.ShareKind, known.ShareKind),
		OfflineType: firstNonEmpty(res.OfflineType, known.OfflineType),
		URL:         res.URL,
		ReceiveCode: res.ReceiveCode,
		CostPoints:  res.CostPoints,
		UnlockedAt:  i.client.now().Unix(),
	}, i.client.now())

	return buildPayloadResponse(res.URL, res.ReceiveCode, res.CostPoints, res.Already), nil
}

func buildPayloadResponse(resolvedURL, receiveCode string, costPoints int, already bool) *vfsplugin.SourcePayloadResponse {
	u := strings.TrimSpace(resolvedURL)
	uLower := strings.ToLower(u)
	if strings.HasPrefix(uLower, "magnet:?") {
		return &vfsplugin.SourcePayloadResponse{
			Kind:            "magnet",
			Magnet:          u,
			URL:             u,
			InfoHash:        vfsplugin.ExtractMagnetInfoHash(u),
			CostPoints:      costPoints,
			AlreadyUnlocked: already,
		}
	}
	return &vfsplugin.SourcePayloadResponse{
		Kind:            "link",
		URL:             u,
		ReceiveCode:     strings.TrimSpace(receiveCode),
		CostPoints:      costPoints,
		AlreadyUnlocked: already,
	}
}

func isInactiveShareStatus(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "expired", "deleted", "disabled", "rejected", "invalid", "removed", "banned", "hidden", "inactive":
		return true
	default:
		return false
	}
}

func classifyPortalShare(sh portalShare) (sourceKind string, provider string) {
	sk := strings.ToLower(strings.TrimSpace(string(sh.ShareKind)))
	switch sk {
	case "", "115":
		return "cloud_share", "115"
	case "offline":
		ot := strings.ToLower(strings.TrimSpace(string(sh.OfflineType)))
		if ot == "ed2k" {
			return "ed2k", "ed2k"
		}
		return "magnet", "magnet"
	default:
		return "", ""
	}
}

func resolveShareSeason(sh portalShare, mediaType string, fallbackSeason int) int {
	if mediaType != "tv" {
		return 0
	}
	if int(sh.Season) > 0 {
		return int(sh.Season)
	}
	if len(sh.Seasons) == 1 && sh.Seasons[0] > 0 {
		return sh.Seasons[0]
	}
	return fallbackSeason
}

func resolveShareEpisodeRange(sh portalShare, baseTitle string) (minEp, maxEp int) {
	if len(sh.Episodes) > 0 {
		for _, ep := range sh.Episodes {
			if ep <= 0 {
				continue
			}
			if minEp == 0 || ep < minEp {
				minEp = ep
			}
			if ep > maxEp {
				maxEp = ep
			}
		}
		if maxEp > minEp && minEp > 0 {
			return minEp, maxEp
		}
	}
	if count := int(sh.EpisodeCount); count > 1 {
		lower := strings.ToLower(baseTitle)
		if strings.Contains(lower, "e01") || strings.Contains(baseTitle, "第01集") || strings.Contains(baseTitle, "第1集") {
			return 1, count
		}
	}
	return 0, 0
}

func isLiteralBoolString(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "false":
		return true
	default:
		return false
	}
}

func buildShareTitleAndSubtitle(res portalResource, sh portalShare, mediaType string, querySeason int) (string, string) {
	resTitle := string(res.Title)
	baseTitle := firstNonEmpty(string(sh.TitleOverride), string(sh.OfflineTitle), string(sh.FileName), string(sh.ResourceTitle), resTitle)
	if baseTitle == "" {
		baseTitle = fmt.Sprintf("颠影资源 #%d", int64(sh.ID))
	}

	// Append decoded technical specs missing from the raw title so Hexgate's matcher scores accurately.
	baseLower := strings.ToLower(baseTitle)
	var specs []string
	addSpec := func(val string) {
		v := strings.TrimSpace(val)
		if v == "" || isLiteralBoolString(v) {
			return
		}
		if !strings.Contains(baseLower, strings.ToLower(v)) {
			specs = append(specs, v)
		}
	}

	minEp, maxEp := 0, 0
	if mediaType == "tv" {
		sNum := resolveShareSeason(sh, mediaType, querySeason)
		minEp, maxEp = resolveShareEpisodeRange(sh, baseTitle)
		if sNum > 0 && maxEp > minEp {
			rangeTag := fmt.Sprintf("S%02dE%02d-E%02d", sNum, minEp, maxEp)
			if !strings.Contains(baseLower, strings.ToLower(rangeTag)) {
				specs = append(specs, rangeTag)
			}
		} else if sNum > 0 {
			sTag := fmt.Sprintf("S%02d", sNum)
			if !strings.Contains(baseLower, strings.ToLower(sTag)) && !strings.Contains(baseTitle, fmt.Sprintf("第%d季", sNum)) {
				specs = append(specs, sTag)
			}
		}
	}
	addSpec(sh.TagDecoded.Resolution)
	addSpec(sh.TagDecoded.Source)
	addSpec(sh.TagDecoded.HDR)
	addSpec(sh.TagDecoded.VideoCodec)
	addSpec(sh.TagDecoded.AudioCodec)
	addSpec(sh.TagDecoded.FrameRate)

	subtitleLabel := strings.TrimSpace(string(sh.SubtitleLabel))
	chnSubRaw := strings.TrimSpace(sh.TagDecoded.ChnSub)
	chnSubBool := strings.EqualFold(chnSubRaw, "true") || chnSubRaw == "1"
	if bool(sh.HasChineseSubtitle) || chnSubBool || (chnSubRaw != "" && !strings.EqualFold(chnSubRaw, "false") && chnSubRaw != "0") || strings.Contains(subtitleLabel, "中") {
		subTag := ""
		if chnSubRaw != "" && !isLiteralBoolString(chnSubRaw) && chnSubRaw != "1" && chnSubRaw != "0" {
			subTag = chnSubRaw
		} else if strings.Contains(subtitleLabel, "中") {
			subTag = subtitleLabel
		} else {
			subTag = "中字"
		}
		if !strings.Contains(baseLower, "中字") && !strings.Contains(baseLower, "中英") && !strings.Contains(baseLower, strings.ToLower(subTag)) {
			specs = append(specs, subTag)
		}
	}

	title := baseTitle
	if len(specs) > 0 {
		title = baseTitle + " [" + strings.Join(specs, " ") + "]"
	}

	var subParts []string
	if totalSizeHuman := strings.TrimSpace(string(sh.TotalSizeHuman)); totalSizeHuman != "" {
		subParts = append(subParts, totalSizeHuman)
	}
	if maxEp > minEp {
		subParts = append(subParts, fmt.Sprintf("第%d-%d集", minEp, maxEp))
	} else if int(sh.EpisodeCount) > 0 {
		subParts = append(subParts, fmt.Sprintf("%d 集", int(sh.EpisodeCount)))
	} else if len(sh.FileList) > 0 {
		subParts = append(subParts, fmt.Sprintf("%d 个文件", len(sh.FileList)))
	}
	if subtitleLabel != "" {
		subParts = append(subParts, subtitleLabel)
	}
	if resTitle != "" && !strings.Contains(baseLower, strings.ToLower(resTitle)) {
		subParts = append(subParts, resTitle)
	}

	return title, strings.Join(subParts, " · ")
}

func parsePortalTimestamp(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix()
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
		if n > 1e12 {
			return n / 1000
		}
		return n
	}
	return 0
}
