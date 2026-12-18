package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

const (
	candidateParseVersion = 3
	// defaultPassiveFeedAirLeadDays wakes sleeping subscriptions this many calendar days
	// ahead of the next episode/movie air date to absorb timezone offsets and early leaks.
	defaultPassiveFeedAirLeadDays = 1
	// Bounded cross-source concurrency and per-source timeout guardrails so one slow site
	// never blocks other sources while each individual source remains serialized by its own rate limiter.
	defaultSourceQueryConcurrency = 5
	defaultSourceFeedTimeout      = 45 * time.Second
	defaultSourceSearchTimeout    = 60 * time.Second
	defaultSourceGrabTimeout      = 45 * time.Second
)

// runSourceFanOut runs fn concurrently across different sources (bounded by maxConcurrent)
// and returns results in exact input order without shared mutable state during concurrent I/O.
func runSourceFanOut[T any, R any](ctx context.Context, items []T, maxConcurrent int, fn func(context.Context, T) R) []R {
	n := len(items)
	if n == 0 {
		return nil
	}
	results := make([]R, n)
	if n == 1 || maxConcurrent <= 1 {
		for i, it := range items {
			results[i] = fn(ctx, it)
		}
		return results
	}
	if maxConcurrent > n {
		maxConcurrent = n
	}
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	for i, it := range items {
		sem <- struct{}{}
		wg.Add(1)
		go func(idx int, item T) {
			defer wg.Done()
			defer func() { <-sem }()
			results[idx] = fn(ctx, item)
		}(i, it)
	}
	wg.Wait()
	return results
}

var videoFileExts = map[string]struct{}{
	".mkv": {}, ".mp4": {}, ".ts": {}, ".m2ts": {}, ".avi": {}, ".mov": {}, ".wmv": {}, ".flv": {}, ".webm": {}, ".iso": {}, ".rmvb": {},
}

// IngestSummary reports the outcome of ingesting SourceItems into resource_candidates.
type IngestSummary struct {
	Received         int      `json:"received"`
	Upserted         int      `json:"upserted"`
	Dispatched       int      `json:"dispatched"`
	PolledSources    int      `json:"polled_sources,omitempty"`
	SkippedSources   int      `json:"skipped_sources,omitempty"`
	SkippedSourceIDs []string `json:"skipped_source_ids,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// FeedPollOptions controls demand-driven filtering when polling passive source feeds.
type FeedPollOptions struct {
	// ForceAll bypasses demand/sleep filtering and polls every enabled feed-capable source.
	ForceAll bool
}

// SourceFeedDemand describes whether a feed-capable source should be polled in the current cycle
// and explains why it is active or sleeping.
type SourceFeedDemand struct {
	SourceID             string `json:"source_id"`
	SourceName           string `json:"source_name"`
	PluginType           string `json:"plugin_type"`
	ShouldPoll           bool   `json:"should_poll"`
	Reason               string `json:"reason"` // "active_demand" | "unreferenced" | "all_subscriptions_sleeping" | "no_active_subscriptions"
	ReasonText           string `json:"reason_text"`
	ReferencedSubCount   int    `json:"referenced_sub_count"`
	ActiveDemandSubCount int    `json:"active_demand_sub_count"`
	NextWakeDate         string `json:"next_wake_date,omitempty"`
}

// SearchDispatchReport summarizes a single subscription search & dispatch run.
type SearchDispatchReport struct {
	SubscriptionID  uint     `json:"subscription_id"`
	Title           string   `json:"title"`
	QueriedSources  int      `json:"queried_sources"`
	FetchedItems    int      `json:"fetched_items"`
	MatchedItems    int      `json:"matched_items"`
	DispatchedUnits int      `json:"dispatched_units"`
	DeliveryMethods []string `json:"delivery_methods,omitempty"`
	DryRun          bool     `json:"dry_run,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// ShareWatchReport summarizes a pinned-share incremental watch run.
type ShareWatchReport struct {
	CheckedSubscriptions int      `json:"checked_subscriptions"`
	CheckedShares        int      `json:"checked_shares"`
	TransferredUnits     int      `json:"transferred_units"`
	RelinkedShares       int      `json:"relinked_shares"`
	Warnings             []string `json:"warnings,omitempty"`
}

// ComputeCandidateFingerprint builds a deterministic deduplication key across sources.
func ComputeCandidateFingerprint(item vfsplugin.SourceItem) string {
	kind := strings.ToLower(strings.TrimSpace(item.SourceKind))
	if kind == "" {
		kind = "cloud_share"
	}
	prov := strings.ToLower(strings.TrimSpace(item.Provider))
	anchor := ""
	switch {
	case strings.TrimSpace(item.SHA1) != "":
		anchor = "sha1:" + strings.ToUpper(strings.TrimSpace(item.SHA1))
	case strings.TrimSpace(item.InfoHash) != "":
		anchor = "ih:" + strings.ToLower(strings.TrimSpace(item.InfoHash))
	case kind == "torrent" && strings.TrimSpace(item.ExternalID) != "":
		// PT sites like HDSky rotate download.php timestamps/signatures on every search;
		// key by stable site torrent ExternalID so upserts and blacklists remain deterministic.
		anchor = "ext:" + strings.TrimSpace(item.ExternalID)
	case strings.TrimSpace(item.DownloadURL) != "":
		rawURL := strings.TrimSpace(item.DownloadURL)
		if kind == "torrent" {
			rawURL = normalizeTorrentDownloadURLForFingerprint(rawURL)
		}
		anchor = "url:" + rawURL
	default:
		anchor = "ext:" + strings.TrimSpace(item.ExternalID) + "|" + strings.TrimSpace(item.Title)
	}
	sum := sha256.Sum256([]byte(kind + "\x00" + prov + "\x00" + anchor))
	return hex.EncodeToString(sum[:])[:32]
}

var volatileTorrentQueryKeys = map[string]struct{}{
	"t": {}, "ts": {}, "sign": {}, "downhash": {}, "passkey": {}, "timestamp": {}, "expires": {}, "token": {}, "authkey": {},
}

func normalizeTorrentDownloadURLForFingerprint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") {
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		if _, volatile := volatileTorrentQueryKeys[strings.ToLower(strings.TrimSpace(k))]; volatile {
			q.Del(k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// IngestSourceItems normalizes, parses, deduplicates, and stores candidate items,
// optionally triggering the passive matching hook against active subscriptions.
func (s *Service) IngestSourceItems(ctx context.Context, sourceInstanceID string, items []vfsplugin.SourceItem, triggerPassiveMatch bool) (*IngestSummary, error) {
	summary, stored, err := s.ingestSourceItemsBatch(sourceInstanceID, items)
	if err != nil {
		return summary, err
	}
	if triggerPassiveMatch && len(stored) > 0 {
		dispatched, warns := s.runPassiveMatchForCandidates(ctx, stored)
		summary.Dispatched += dispatched
		summary.Warnings = append(summary.Warnings, warns...)
	}
	return summary, nil
}

func (s *Service) ingestSourceItemsBatch(sourceInstanceID string, items []vfsplugin.SourceItem) (*IngestSummary, []database.ResourceCandidate, error) {
	summary := &IngestSummary{Received: len(items)}
	if len(items) == 0 {
		return summary, nil, nil
	}
	now := s.now()
	stored := make([]database.ResourceCandidate, 0, len(items))

	for _, it := range items {
		if strings.TrimSpace(it.Title) == "" && strings.TrimSpace(it.DownloadURL) == "" {
			continue
		}
		if strings.TrimSpace(it.Title) == "" {
			it.Title = strings.TrimSpace(it.DownloadURL)
		}
		kind := strings.ToLower(strings.TrimSpace(it.SourceKind))
		if kind == "" {
			if strings.HasPrefix(strings.ToLower(it.DownloadURL), "magnet:?") || strings.HasPrefix(strings.ToLower(it.DownloadURL), "ed2k://") {
				kind = "magnet"
			} else {
				kind = "cloud_share"
			}
		}
		prov := strings.ToLower(strings.TrimSpace(it.Provider))
		if prov == "" {
			prov = inferProviderFromURL(it.DownloadURL)
		}
		it.SourceKind = kind
		it.Provider = prov

		parsed := matcher.ParseCandidate(matcher.CandidateInput{
			SourceKind:     kind,
			Provider:       prov,
			Category:       it.Category,
			Title:          it.Title,
			Subtitle:       it.Subtitle,
			IMDbID:         it.IMDbID,
			DoubanID:       it.DoubanID,
			TMDBID:         it.TMDBID,
			SeasonHint:     it.Season,
			EpisodeHint:    it.Episode,
			SizeBytes:      it.SizeBytes,
			Seeders:        it.Seeders,
			DownloadFactor: it.DownloadFactor,
			HitAndRun:      it.HitAndRun,
			FilesHint:      it.FilesHint,
		})

		var pubAt *time.Time
		if it.PublishedAt > 0 {
			t := time.Unix(it.PublishedAt, 0).UTC()
			pubAt = &t
		}
		exp := now.Add(14 * 24 * time.Hour)
		requiresUnlock := it.RequiresUnlock && strings.TrimSpace(it.DownloadURL) == ""
		unlockCost := it.UnlockCost
		if !requiresUnlock || it.Unlocked {
			unlockCost = 0
		}
		cand := &database.ResourceCandidate{
			Fingerprint:      ComputeCandidateFingerprint(it),
			SourceInstanceID: strings.TrimSpace(sourceInstanceID),
			SourceKind:       kind,
			Provider:         prov,
			Category:         strings.TrimSpace(it.Category),
			ExternalID:       strings.TrimSpace(it.ExternalID),
			Title:            strings.TrimSpace(it.Title),
			Subtitle:         strings.TrimSpace(it.Subtitle),
			DetailURL:        strings.TrimSpace(it.DetailURL),
			DownloadURL:      strings.TrimSpace(it.DownloadURL),
			ReceiveCode:      strings.TrimSpace(it.ReceiveCode),
			SHA1:             strings.ToUpper(strings.TrimSpace(it.SHA1)),
			ED2K:             strings.TrimSpace(it.ED2K),
			InfoHash:         strings.ToLower(strings.TrimSpace(it.InfoHash)),
			IMDbID:           strings.TrimSpace(it.IMDbID),
			DoubanID:         strings.TrimSpace(it.DoubanID),
			TMDBID:           it.TMDBID,
			SizeBytes:        it.SizeBytes,
			Seeders:          it.Seeders,
			Leechers:         it.Leechers,
			DownloadFactor:   it.DownloadFactor,
			HitAndRun:        it.HitAndRun,
			RequiresUnlock:   requiresUnlock,
			UnlockCost:       unlockCost,
			PublishedAt:      pubAt,
			ObservedAt:       now,
			ParsedJSON:       mustMarshalJSON(parsed, "{}"),
			ParseVersion:     candidateParseVersion,
			LastSeenAt:       now,
			ExpiresAt:        &exp,
		}
		saved, err := s.store.Subscriptions.UpsertCandidate(s.store.DB, cand)
		if err != nil {
			summary.Warnings = append(summary.Warnings, fmt.Sprintf("候选入池失败(%s): %v", it.Title, err))
			continue
		}
		summary.Upserted++
		stored = append(stored, *saved)
	}
	return summary, stored, nil
}

// PollAllSourceFeeds polls passive feeds from enabled source plugin instances that are
// referenced by at least one subscription with active/upcoming/upgrade demand.
func (s *Service) PollAllSourceFeeds(ctx context.Context) (*IngestSummary, error) {
	return s.PollAllSourceFeedsWithOptions(ctx, FeedPollOptions{})
}

// PollAllSourceFeedsWithOptions polls passive feeds concurrently across sources (bounded concurrency +
// per-source timeout), then ingests all returned items sequentially into SQLite and runs one unified
// cross-source passive match pass so the highest-ranked release across all sites wins.
func (s *Service) PollAllSourceFeedsWithOptions(ctx context.Context, opts FeedPollOptions) (*IngestSummary, error) {
	if s.sources == nil {
		return &IngestSummary{}, nil
	}
	activeSources := s.sources.ListActiveSources()
	demands := s.EvaluateSourceFeedDemand()
	demandByID := make(map[string]SourceFeedDemand, len(demands))
	for _, d := range demands {
		demandByID[d.SourceID] = d
	}

	total := &IngestSummary{}
	toPoll := make([]SourceInstanceDescriptor, 0, len(activeSources))
	for _, src := range activeSources {
		if !hasSourceCap(src.Capabilities, vfsplugin.CapSourceFeed) {
			continue
		}
		if !opts.ForceAll {
			if d, ok := demandByID[src.ID]; ok && !d.ShouldPoll {
				total.SkippedSources++
				total.SkippedSourceIDs = append(total.SkippedSourceIDs, src.ID)
				continue
			}
		}
		toPoll = append(toPoll, src)
	}
	total.PolledSources = len(toPoll)
	if len(toPoll) == 0 {
		return total, nil
	}

	type feedFetchResult struct {
		src SourceInstanceDescriptor
		res *vfsplugin.SourceItemsResponse
		err error
	}
	fetched := runSourceFanOut(ctx, toPoll, defaultSourceQueryConcurrency, func(pCtx context.Context, src SourceInstanceDescriptor) feedFetchResult {
		callCtx, cancel := context.WithTimeout(pCtx, defaultSourceFeedTimeout)
		defer cancel()
		res, err := s.sources.FetchSourceFeed(callCtx, src.ID, vfsplugin.SourceFeedRequest{Limit: 60})
		return feedFetchResult{src: src, res: res, err: err}
	})

	allStored := make([]database.ResourceCandidate, 0, 64)
	for _, f := range fetched {
		if f.err != nil {
			total.Warnings = append(total.Warnings, fmt.Sprintf("源 %s Feed 拉取失败: %v", f.src.Name, f.err))
			continue
		}
		if f.res == nil || len(f.res.Items) == 0 {
			continue
		}
		total.Warnings = append(total.Warnings, f.res.Warnings...)
		sub, stored, err := s.ingestSourceItemsBatch(f.src.ID, f.res.Items)
		if err != nil {
			total.Warnings = append(total.Warnings, fmt.Sprintf("源 %s 入池异常: %v", f.src.Name, err))
			continue
		}
		total.Received += sub.Received
		total.Upserted += sub.Upserted
		total.Warnings = append(total.Warnings, sub.Warnings...)
		allStored = append(allStored, stored...)
	}

	if len(allStored) > 0 {
		dispatched, warns := s.runPassiveMatchForCandidates(ctx, allStored)
		total.Dispatched += dispatched
		total.Warnings = append(total.Warnings, warns...)
	}
	return total, nil
}

// EvaluateSourceFeedDemand inspects all active and upgrade-enabled subscriptions to determine
// which feed-capable sources actually need passive RSS polling right now and which can safely sleep.
func (s *Service) EvaluateSourceFeedDemand() []SourceFeedDemand {
	if s.sources == nil {
		return nil
	}
	activeSources := s.sources.ListActiveSources()
	feedSources := make([]SourceInstanceDescriptor, 0, len(activeSources))
	for _, src := range activeSources {
		if hasSourceCap(src.Capabilities, vfsplugin.CapSourceFeed) {
			feedSources = append(feedSources, src)
		}
	}
	if len(feedSources) == 0 {
		return nil
	}

	// Fail-open when store is unavailable.
	if s.store == nil || s.store.Subscriptions == nil {
		out := make([]SourceFeedDemand, 0, len(feedSources))
		for _, src := range feedSources {
			out = append(out, SourceFeedDemand{
				SourceID:   src.ID,
				SourceName: src.Name,
				PluginType: src.PluginType,
				ShouldPoll: true,
				Reason:     "active_demand",
				ReasonText: "被动轮询运行中",
			})
		}
		return out
	}

	// Collect all non-paused subscriptions that participate in passive matching:
	// active subscriptions + completed subscriptions with upgrade_enabled=true.
	activeSubs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, database.SubscriptionStatusActive)
	if err != nil {
		out := make([]SourceFeedDemand, 0, len(feedSources))
		for _, src := range feedSources {
			out = append(out, SourceFeedDemand{
				SourceID:   src.ID,
				SourceName: src.Name,
				PluginType: src.PluginType,
				ShouldPoll: true,
				Reason:     "active_demand",
				ReasonText: "被动轮询运行中",
			})
		}
		return out
	}
	seenSub := make(map[uint]struct{}, len(activeSubs))
	subs := make([]database.Subscription, 0, len(activeSubs))
	for _, sub := range activeSubs {
		seenSub[sub.ID] = struct{}{}
		subs = append(subs, sub)
	}
	if upSubs, uErr := s.store.Subscriptions.ListUpgradeEnabledSubscriptions(s.store.DB); uErr == nil {
		for _, sub := range upSubs {
			if _, dup := seenSub[sub.ID]; dup {
				continue
			}
			seenSub[sub.ID] = struct{}{}
			subs = append(subs, sub)
		}
	}

	if len(subs) == 0 {
		out := make([]SourceFeedDemand, 0, len(feedSources))
		for _, src := range feedSources {
			out = append(out, SourceFeedDemand{
				SourceID:   src.ID,
				SourceName: src.Name,
				PluginType: src.PluginType,
				ShouldPoll: false,
				Reason:     "no_active_subscriptions",
				ReasonText: "当前无活跃或洗版订阅，已自动休眠",
			})
		}
		return out
	}

	type demandAcc struct {
		referenced   int
		activeDemand int
		nextWakeDate string
	}
	accByID := make(map[string]*demandAcc, len(feedSources))
	for _, src := range feedSources {
		accByID[src.ID] = &demandAcc{}
	}

	now := s.now()
	for i := range subs {
		sub := &subs[i]
		referenced := s.feedSourcesForSubscription(sub, feedSources)
		if len(referenced) == 0 {
			continue
		}
		needsFeed, wakeDate := s.subscriptionNeedsPassiveFeed(sub, now)
		for _, src := range referenced {
			acc := accByID[src.ID]
			acc.referenced++
			if needsFeed {
				acc.activeDemand++
			} else if wakeDate != "" && (acc.nextWakeDate == "" || wakeDate < acc.nextWakeDate) {
				acc.nextWakeDate = wakeDate
			}
		}
	}

	out := make([]SourceFeedDemand, 0, len(feedSources))
	for _, src := range feedSources {
		acc := accByID[src.ID]
		d := SourceFeedDemand{
			SourceID:             src.ID,
			SourceName:           src.Name,
			PluginType:           src.PluginType,
			ReferencedSubCount:   acc.referenced,
			ActiveDemandSubCount: acc.activeDemand,
		}
		switch {
		case acc.activeDemand > 0:
			d.ShouldPoll = true
			d.Reason = "active_demand"
			d.ReasonText = fmt.Sprintf("%d 个订阅需要被动巡检", acc.activeDemand)
		case acc.referenced == 0:
			d.ShouldPoll = false
			d.Reason = "unreferenced"
			d.ReasonText = "无订阅选用此源，已自动休眠"
		default:
			d.ShouldPoll = false
			d.Reason = "all_subscriptions_sleeping"
			d.NextWakeDate = acc.nextWakeDate
			if acc.nextWakeDate != "" {
				d.ReasonText = fmt.Sprintf("关联的 %d 个订阅均已追平/未到播出窗，预计 %s 唤醒", acc.referenced, acc.nextWakeDate)
			} else {
				d.ReasonText = fmt.Sprintf("关联的 %d 个订阅当前无待抓或洗版需求，已自动休眠", acc.referenced)
			}
		}
		out = append(out, d)
	}
	return out
}

func (s *Service) feedSourcesForSubscription(sub *database.Subscription, feedSources []SourceInstanceDescriptor) []SourceInstanceDescriptor {
	if sub == nil || len(feedSources) == 0 {
		return nil
	}
	bound := unmarshalStringSlice(sub.SourceIDsJSON)
	if len(bound) == 0 {
		return feedSources
	}
	out := make([]SourceInstanceDescriptor, 0, len(bound))
	for _, src := range feedSources {
		if sliceContainsFold(bound, src.ID) || sliceContainsFold(bound, src.Name) || sliceContainsFold(bound, src.PluginType) {
			out = append(out, src)
		}
	}
	return out
}

// subscriptionNeedsPassiveFeed determines whether a non-paused subscription needs passive RSS
// polling right now. It only sleeps when ALL of the following hold:
//  1. No in-flight / waiting / awaiting_subtitles / failed units exist (in-flight PT tasks keep RSS
//     warm so stalled/failed torrents can seamlessly fall back to fresh releases).
//  2. Every remaining "wanted" unit has a valid AirDate strictly after today + defaultPassiveFeedAirLeadDays.
//  3. Upgrade polling is either disabled or every fulfilled unit has already reached target/cutoff quality.
//
// When sleeping with upcoming future episodes/movies, it returns the earliest wake date (YYYY-MM-DD).
func (s *Service) subscriptionNeedsPassiveFeed(sub *database.Subscription, now time.Time) (bool, string) {
	if sub == nil {
		return false, ""
	}
	wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, true)
	if err != nil {
		// Fail-open on DB read error.
		return true, ""
	}

	cutoffDateStr := now.AddDate(0, 0, defaultPassiveFeedAirLeadDays).Format("2006-01-02")
	earliestWake := ""
	fulfilledUnits := make([]database.SubscriptionWantedItem, 0, len(wanted))

	for _, w := range wanted {
		switch w.Status {
		case database.WantedStatusFulfilled:
			fulfilledUnits = append(fulfilledUnits, w)
		case database.WantedStatusGrabbed,
			database.WantedStatusDownloading,
			database.WantedStatusUploading,
			database.WantedStatusOrganizing,
			database.WantedStatusWaiting,
			database.WantedStatusAwaitingSubtitles,
			database.WantedStatusFailed:
			// In-flight, smart-waiting, subtitle-waiting, or failed units always need live RSS.
			return true, ""
		default: // WantedStatusWanted (or any unknown open status)
			airStr := strings.TrimSpace(w.AirDate)
			if airStr == "" {
				// Unknown air date (e.g. placeholder episode or undated release): stay conservative.
				return true, ""
			}
			airTime, pErr := time.Parse("2006-01-02", airStr)
			if pErr != nil {
				return true, ""
			}
			if airStr <= cutoffDateStr {
				// Already aired or within the conservative pre-air lookahead buffer.
				return true, ""
			}
			wakeStr := airTime.AddDate(0, 0, -defaultPassiveFeedAirLeadDays).Format("2006-01-02")
			if earliestWake == "" || wakeStr < earliestWake {
				earliestWake = wakeStr
			}
		}
	}

	if sub.UpgradeEnabled && len(fulfilledUnits) > 0 && s.subscriptionHasPendingUpgrade(sub, fulfilledUnits) {
		return true, ""
	}
	return false, earliestWake
}

func (s *Service) subscriptionHasPendingUpgrade(sub *database.Subscription, fulfilledUnits []database.SubscriptionWantedItem) bool {
	// Extract fulfilled units that actually carry a recognizable quality snapshot
	// (matching evaluateUpgradeCandidatesWithOrder eligibility).
	snaps := make([]matcher.QualitySnapshot, 0, len(fulfilledUnits))
	for _, w := range fulfilledUnits {
		if w.CurrentQualityJSON == nil || *w.CurrentQualityJSON == "" || *w.CurrentQualityJSON == "{}" {
			continue
		}
		var snap matcher.QualitySnapshot
		if err := json.Unmarshal([]byte(*w.CurrentQualityJSON), &snap); err != nil || snap.Version <= 0 {
			continue
		}
		snaps = append(snaps, snap)
	}
	if len(snaps) == 0 {
		return false
	}

	if sub.SelectionMode == database.SelectionModeRule {
		if sub.RuleSetID == nil || *sub.RuleSetID == 0 {
			return false
		}
		rs, err := s.store.Subscriptions.GetRuleSetByID(s.store.DB, *sub.RuleSetID)
		if err != nil || rs == nil {
			return false
		}
		view, err := decodeRuleSetStrict(*rs)
		if err != nil || !view.UpgradeEnabled {
			return false
		}
		for _, snap := range snaps {
			if !matcher.RuleUpgradeCutoffReached(snap, view.Spec, view.UpgradeLadder) {
				return true
			}
		}
		return false
	}

	smartPolicy := matcher.DefaultSmartPolicy()
	if mem, err := s.GetSmartMemory(); err == nil {
		smartPolicy = mem.Defaults
	}
	if strings.TrimSpace(sub.SmartPolicyJSON) != "" && sub.SmartPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(sub.SmartPolicyJSON), &smartPolicy)
	}
	for _, snap := range snaps {
		if !matcher.TargetMet(snap.Resolution, snap.SourceTier, smartPolicy) {
			return true
		}
	}
	return false
}

// RunActiveSearchTick executes one scheduled active search cycle grouped by media_item
// (bounded by subscription.search_groups_per_tick).
func (s *Service) RunActiveSearchTick(ctx context.Context) ([]SearchDispatchReport, error) {
	limit := 3
	if cfg := s.currentConfig(); cfg != nil && cfg.Subscription.SearchGroupsPerTick > 0 {
		limit = cfg.Subscription.SearchGroupsPerTick
	}
	dueIDs, err := s.store.Subscriptions.ListDueSubscriptionIDs(s.store.DB, s.now(), limit)
	if err != nil {
		return nil, err
	}
	reports := make([]SearchDispatchReport, 0, len(dueIDs))
	for _, subID := range dueIDs {
		rep, err := s.SearchAndDispatchSubscription(ctx, subID, false)
		if err != nil {
			reports = append(reports, SearchDispatchReport{
				SubscriptionID: subID,
				Warnings:       []string{err.Error()},
			})
			continue
		}
		if rep != nil {
			reports = append(reports, *rep)
		}
	}
	return reports, nil
}

// SearchAndDispatchSubscription runs L1 pinned-share check, active source search,
// candidate matching/ranking, and Cloud-First L2/L3 delivery for a single subscription.
func (s *Service) SearchAndDispatchSubscription(ctx context.Context, subscriptionID uint, force bool) (*SearchDispatchReport, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
	if err != nil {
		return nil, err
	}
	if !force && sub.Status != database.SubscriptionStatusActive {
		return &SearchDispatchReport{SubscriptionID: sub.ID}, nil
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return nil, err
	}
	seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)

	// Refresh Emby shadow reconciliation first so already-owned episodes are never redownloaded.
	_, _ = s.ReconcileSubscription(sub, media, seasons)

	report := &SearchDispatchReport{
		SubscriptionID: sub.ID,
		Title:          media.Title,
		DryRun:         s.isDryRun(),
	}

	// Step 1: For cloud providers whose share links dynamically reflect newly added episodes
	// (e.g. Quark/Alipan/Baidu, excluding static-snapshot providers like 115), automatically
	// re-check previously grabbed share links first before searching external sources.
	deliveryOrder := s.effectiveDeliveryOrder(sub)
	if len(unmarshalPinnedShares(sub.PinnedSharesJSON)) > 0 {
		targetStorageID := s.resolveTargetStorageID(sub)
		targetProvider := ""
		if s.delivery != nil && targetStorageID != "" {
			targetProvider = s.delivery.StorageProvider(targetStorageID)
		}
		if providerSupportsMutableShareLink(targetProvider) {
			sw, swErr := s.watchPinnedSharesForSubscription(ctx, sub, media, seasons, false)
			if swErr != nil {
				report.Warnings = append(report.Warnings, fmt.Sprintf("历史分享自动复查异常: %v", swErr))
			} else if sw != nil {
				report.DispatchedUnits += sw.TransferredUnits
				if sw.TransferredUnits > 0 {
					report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, "cloud_share")
				}
				report.Warnings = append(report.Warnings, sw.Warnings...)
			}
		}
	}

	// Reload pending wanted items after L1.
	pending, err := s.pendingWantedItems(sub.ID)
	if err != nil {
		return report, err
	}
	if len(pending) == 0 && !sub.UpgradeEnabled {
		s.recomputeStatusNow(sub, media, seasons)
		return report, nil
	}

	// Step 2: Active search across enabled public/external source plugins bound to this subscription.
	// PT sources obey subscription.pt_search_mode (default "initial_then_rss": search once on initial
	// subscription/release, rely on passive RSS thereafter, with optional 24h fallback and manual force search).
	nowSearch := s.now()
	allowPTSearch, ptSearchReason := s.shouldQueryPTSources(force, pending, nowSearch)
	hasNonPTSources := false
	queriedPT := false
	queriedNonPT := false
	if s.sources != nil && (len(pending) > 0 || (force && sub.UpgradeEnabled)) {
		sourcesToQuery := s.selectSourcesForSubscription(sub)
		queries := buildSearchQueries(media, pending)
		eligibleSources := make([]SourceInstanceDescriptor, 0, len(sourcesToQuery))
		for _, src := range sourcesToQuery {
			if !hasSourceCap(src.Capabilities, vfsplugin.CapSourceSearch) {
				continue
			}
			if isPTSourceDescriptor(src) {
				if !allowPTSearch {
					continue
				}
				queriedPT = true
			} else {
				hasNonPTSources = true
				queriedNonPT = true
			}
			eligibleSources = append(eligibleSources, src)
		}
		if len(eligibleSources) > 0 {
			fetched := runSourceFanOut(ctx, eligibleSources, defaultSourceQueryConcurrency, func(sCtx context.Context, src SourceInstanceDescriptor) sourceSearchBatchResult {
				callCtx, cancel := context.WithTimeout(sCtx, defaultSourceSearchTimeout)
				defer cancel()
				return s.fetchSourceWithDedup(callCtx, src, media, pending, queries)
			})
			for _, batch := range fetched {
				report.QueriedSources++
				report.Warnings = append(report.Warnings, batch.warnings...)
				if len(batch.items) > 0 {
					report.FetchedItems += len(batch.items)
					ing, _ := s.IngestSourceItems(ctx, batch.src.ID, batch.items, false)
					if ing != nil {
						report.Warnings = append(report.Warnings, ing.Warnings...)
					}
				}
			}
		}
	}
	_ = ptSearchReason

	// Step 3: Evaluate candidates respecting explicit source_ids order (when customized)
	// or default delivery order, querying private HexPool lazily only when higher-priority
	// sources/channels did not satisfy all gaps.
	hpRank := deliveryOrderIndex(deliveryOrder, "hexpool_rapid")
	_, supportsHexPool := s.delivery.(HexPoolDeliveryBackend)
	hasHexPool := hpRank >= 0 && supportsHexPool && s.hexpoolAllowedForSubscription(sub)
	_, customHexPoolRank, customSourceOrder := s.subscriptionSourcePriorityMap(sub)
	preHexPoolOrder := preHexPoolPublicOrder(deliveryOrder, hpRank)
	usePreHexPoolPhase := false
	prePhaseOrder := preHexPoolOrder
	prePhaseAllowPaid := false
	prePhaseMaxSourceRank := -1
	if hasHexPool {
		if customSourceOrder {
			if customHexPoolRank > 0 {
				usePreHexPoolPhase = true
				prePhaseOrder = deliveryOrder
				prePhaseAllowPaid = true
				prePhaseMaxSourceRank = customHexPoolRank - 1
			}
		} else if len(preHexPoolOrder) > 0 {
			usePreHexPoolPhase = true
		}
	}

	if usePreHexPoolPhase {
		// Phase 3a: Try higher-priority sources/channels ahead of HexPool without touching HexPool gateway.
		candidates, err := s.listCandidatesForMedia(media, seasons, 1000)
		if err != nil {
			return report, err
		}
		publicMatched := 0
		if len(pending) > 0 {
			matched, dispatched, methods, warns := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, pending, candidates, false, prePhaseOrder, prePhaseAllowPaid, prePhaseMaxSourceRank)
			publicMatched = matched
			report.MatchedItems += matched
			report.DispatchedUnits += dispatched
			for _, m := range methods {
				report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
			}
			report.Warnings = append(report.Warnings, warns...)
		}
		publicUpgradeDispatched := 0
		if sub.UpgradeEnabled {
			upDispatched, upMethods, upWarns := s.evaluateUpgradeCandidatesWithOrder(ctx, sub, media, seasons, candidates, prePhaseOrder, prePhaseAllowPaid, prePhaseMaxSourceRank)
			publicUpgradeDispatched = upDispatched
			report.DispatchedUnits += upDispatched
			for _, m := range upMethods {
				report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
			}
			report.Warnings = append(report.Warnings, upWarns...)
		}

		// Reload pending after pre-HexPool phase; query HexPool only if gaps remain (or upgrade still needed).
		pending, err = s.pendingWantedItems(sub.ID)
		if err != nil {
			return report, err
		}
		needHexPoolForPending := len(pending) > 0 && !(s.isDryRun() && publicMatched >= len(pending))
		needHexPoolForUpgrade := sub.UpgradeEnabled && publicUpgradeDispatched == 0 && (force || len(pending) == 0)
		if needHexPoolForPending || needHexPoolForUpgrade {
			s.searchHexPoolIntoPool(ctx, media, report)
			candidates, err = s.listCandidatesForMedia(media, seasons, 1000)
			if err != nil {
				return report, err
			}
			if needHexPoolForPending {
				matched, dispatched, methods, warns := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, pending, candidates, false, deliveryOrder, true, -1)
				report.MatchedItems += matched
				report.DispatchedUnits += dispatched
				for _, m := range methods {
					report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
				}
				report.Warnings = append(report.Warnings, warns...)
			}
			if needHexPoolForUpgrade {
				upDispatched, upMethods, upWarns := s.evaluateUpgradeCandidatesWithOrder(ctx, sub, media, seasons, candidates, deliveryOrder, true, -1)
				report.DispatchedUnits += upDispatched
				for _, m := range upMethods {
					report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
				}
				report.Warnings = append(report.Warnings, upWarns...)
			}
		}
	} else {
		// Either HexPool is explicitly prioritized first, or HexPool is disabled.
		if hasHexPool && (len(pending) > 0 || (force && sub.UpgradeEnabled)) {
			s.searchHexPoolIntoPool(ctx, media, report)
		}
		candidates, err := s.listCandidatesForMedia(media, seasons, 1000)
		if err != nil {
			return report, err
		}
		if len(pending) > 0 {
			matched, dispatched, methods, warns := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, pending, candidates, false, deliveryOrder, true, -1)
			report.MatchedItems = matched
			report.DispatchedUnits += dispatched
			for _, m := range methods {
				report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
			}
			report.Warnings = append(report.Warnings, warns...)
		}
		if sub.UpgradeEnabled {
			upDispatched, upMethods, upWarns := s.evaluateUpgradeCandidatesWithOrder(ctx, sub, media, seasons, candidates, deliveryOrder, true, -1)
			report.DispatchedUnits += upDispatched
			for _, m := range upMethods {
				report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
			}
			report.Warnings = append(report.Warnings, upWarns...)
		}
	}

	// Step 4: Back off remaining still-wanted items (respecting shorter smart-waiting deadlines) and log folded search summary.
	stillPending, _ := s.pendingWantedItems(sub.ID)
	if len(stillPending) > 0 {
		now := s.now()
		didActiveSearch := queriedPT || queriedNonPT
		ptRSSControlled := !hasNonPTSources && s.ptSearchMode() != "always_active"
		for i := range stillPending {
			unitDue := force || stillPending[i].NextSearchAt == nil || !stillPending[i].NextSearchAt.After(now)
			if didActiveSearch && unitDue {
				stillPending[i].SearchAttempts++
			}
			// Preserve an existing future next_search_at when this run did not actively search
			// (e.g. a manual/smart-waiting re-evaluation before the 24h fallback deadline).
			if !didActiveSearch && !unitDue && stillPending[i].NextSearchAt != nil && stillPending[i].NextSearchAt.After(now) {
				if sel := decodeSelectionState(stillPending[i].SelectionStateJSON); sel != nil && sel.WaitUntil != nil && sel.WaitUntil.After(now) && sel.WaitUntil.Before(*stillPending[i].NextSearchAt) {
					w := sel.WaitUntil.UTC()
					stillPending[i].NextSearchAt = &w
				}
				continue
			}
			var next time.Time
			if ptRSSControlled {
				// PT-only subscriptions rely on passive RSS after initial search; schedule a 24h cadence
				// (which triggers 1 low-frequency fallback search when pt_fallback_24h_enabled=true, or a
				// lightweight local/Emby reconciliation with zero PT site requests when disabled).
				next = now.Add(24 * time.Hour)
			} else {
				attempts := stillPending[i].SearchAttempts
				if attempts <= 0 {
					attempts = 1
				}
				backoff := time.Duration(min(attempts, 6)*30) * time.Minute
				next = now.Add(backoff)
			}
			if sched := ScheduleNextSearchAt(now, media.Kind, ExpectedUnit{
				SeasonNumber:  stillPending[i].SeasonNumber,
				EpisodeNumber: stillPending[i].EpisodeNumber,
				AirDate:       stillPending[i].AirDate,
			}, s.movieGraceDays()); sched != nil && sched.After(next) {
				next = *sched
			}
			// If unit is smart-waiting with a nearer wait_until deadline, wake right at wait_until.
			if sel := decodeSelectionState(stillPending[i].SelectionStateJSON); sel != nil && sel.WaitUntil != nil && sel.WaitUntil.After(now) && sel.WaitUntil.Before(next) {
				next = sel.WaitUntil.UTC()
			}
			stillPending[i].NextSearchAt = &next
		}
		_ = s.store.Subscriptions.SaveWantedItems(s.store.DB, stillPending)
		if report.DispatchedUnits == 0 && (didActiveSearch || force) {
			missSummary := fmt.Sprintf("本轮检索 %d 个源（%d 条结果，命中 %d 条候选），尚有 %d 个缺口待下次补搜", report.QueriedSources, report.FetchedItems, report.MatchedItems, len(stillPending))
			if ptRSSControlled && !s.ptFallback24hEnabled() {
				missSummary = fmt.Sprintf("本轮检索 %d 个 PT 源（%d 条结果，命中 %d 条候选），尚有 %d 个缺口已转入 RSS 被动追更", report.QueriedSources, report.FetchedItems, report.MatchedItems, len(stillPending))
			} else if ptRSSControlled && s.ptFallback24hEnabled() {
				missSummary = fmt.Sprintf("本轮检索 %d 个 PT 源（%d 条结果，命中 %d 条候选），尚有 %d 个缺口已转入 RSS 追更（24h 低频兜底已开启）", report.QueriedSources, report.FetchedItems, report.MatchedItems, len(stillPending))
			}
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "search_miss",
				DedupeKey:      fmt.Sprintf("search_miss:%d", sub.ID),
				Summary:        missSummary,
			})
		}
	}
	s.recomputeStatusNow(sub, media, seasons)
	return report, nil
}

// GrabWantedItemNow manually triggers immediate dispatch for a specific wanted item
// (optionally forcing a specific candidate_id from the candidate pool).
func (s *Service) GrabWantedItemNow(ctx context.Context, subscriptionID, wantedID, candidateID uint) (*SearchDispatchReport, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
	if err != nil {
		return nil, err
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return nil, err
	}
	seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
	wanted, err := s.store.Subscriptions.GetWantedByID(s.store.DB, wantedID)
	if err != nil {
		return nil, err
	}
	if wanted.SubscriptionID != sub.ID {
		return nil, fmt.Errorf("工单不属于该订阅")
	}

	report := &SearchDispatchReport{
		SubscriptionID: sub.ID,
		Title:          media.Title,
		DryRun:         s.isDryRun(),
	}

	if candidateID > 0 {
		cand, cErr := s.store.Subscriptions.GetCandidateByID(s.store.DB, candidateID)
		if cErr != nil {
			return nil, fmt.Errorf("未找到指定候选: %w", cErr)
		}
		matched, dispatched, methods, warns := s.evaluateAndDispatchCandidates(ctx, sub, media, seasons, []database.SubscriptionWantedItem{*wanted}, []database.ResourceCandidate{*cand}, true)
		report.MatchedItems = matched
		report.DispatchedUnits = dispatched
		report.DeliveryMethods = methods
		report.Warnings = warns
		s.recomputeStatusNow(sub, media, seasons)
		return report, nil
	}

	// Trigger a live search concurrently across bound search-capable sources, then ingest sequentially.
	if s.sources != nil {
		allBound := s.selectSourcesForSubscription(sub)
		eligibleSources := make([]SourceInstanceDescriptor, 0, len(allBound))
		for _, src := range allBound {
			if hasSourceCap(src.Capabilities, vfsplugin.CapSourceSearch) {
				eligibleSources = append(eligibleSources, src)
			}
		}
		if len(eligibleSources) > 0 {
			q := media.Title
			if media.Kind == "tv" && wanted.SeasonNumber > 0 && wanted.EpisodeNumber > 0 {
				q = fmt.Sprintf("%s S%02dE%02d", media.Title, wanted.SeasonNumber, wanted.EpisodeNumber)
			}
			req := vfsplugin.SourceSearchRequest{
				Query:   q,
				TMDBID:  media.TMDBID,
				IMDbID:  media.IMDbID,
				Kind:    media.Kind,
				Year:    media.Year,
				Season:  wanted.SeasonNumber,
				Episode: wanted.EpisodeNumber,
				Limit:   30,
			}
			type grabSearchResult struct {
				src SourceInstanceDescriptor
				res *vfsplugin.SourceItemsResponse
				err error
			}
			fetched := runSourceFanOut(ctx, eligibleSources, defaultSourceQueryConcurrency, func(gCtx context.Context, src SourceInstanceDescriptor) grabSearchResult {
				callCtx, cancel := context.WithTimeout(gCtx, defaultSourceGrabTimeout)
				defer cancel()
				res, sErr := s.sources.SearchSource(callCtx, src.ID, req)
				return grabSearchResult{src: src, res: res, err: sErr}
			})
			for _, f := range fetched {
				report.QueriedSources++
				if f.err == nil && f.res != nil && len(f.res.Items) > 0 {
					report.FetchedItems += len(f.res.Items)
					_, _ = s.IngestSourceItems(ctx, f.src.ID, f.res.Items, false)
				}
			}
		}
	}

	deliveryOrder := s.effectiveDeliveryOrder(sub)
	hpRank := deliveryOrderIndex(deliveryOrder, "hexpool_rapid")
	_, supportsHexPool := s.delivery.(HexPoolDeliveryBackend)
	hasHexPool := hpRank >= 0 && supportsHexPool && s.hexpoolAllowedForSubscription(sub)
	_, customHexPoolRank, customSourceOrder := s.subscriptionSourcePriorityMap(sub)
	preHexPoolOrder := preHexPoolPublicOrder(deliveryOrder, hpRank)
	usePreHexPoolPhase := false
	prePhaseOrder := preHexPoolOrder
	prePhaseAllowPaid := false
	prePhaseMaxSourceRank := -1
	if hasHexPool {
		if customSourceOrder {
			if customHexPoolRank > 0 {
				usePreHexPoolPhase = true
				prePhaseOrder = deliveryOrder
				prePhaseAllowPaid = true
				prePhaseMaxSourceRank = customHexPoolRank - 1
			}
		} else if len(preHexPoolOrder) > 0 {
			usePreHexPoolPhase = true
		}
	}

	if usePreHexPoolPhase {
		candidates, _ := s.listCandidatesForMedia(media, seasons, 1000)
		matched, dispatched, methods, warns := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, []database.SubscriptionWantedItem{*wanted}, candidates, true, prePhaseOrder, prePhaseAllowPaid, prePhaseMaxSourceRank)
		report.MatchedItems += matched
		report.DispatchedUnits += dispatched
		for _, m := range methods {
			report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
		}
		report.Warnings = append(report.Warnings, warns...)
		if dispatched == 0 && !(s.isDryRun() && matched > 0) {
			s.searchHexPoolIntoPool(ctx, media, report)
			candidates, _ = s.listCandidatesForMedia(media, seasons, 1000)
			matched2, dispatched2, methods2, warns2 := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, []database.SubscriptionWantedItem{*wanted}, candidates, true, deliveryOrder, true, -1)
			report.MatchedItems += matched2
			report.DispatchedUnits += dispatched2
			for _, m := range methods2 {
				report.DeliveryMethods = appendUniqueString(report.DeliveryMethods, m)
			}
			report.Warnings = append(report.Warnings, warns2...)
		}
	} else {
		if hasHexPool {
			s.searchHexPoolIntoPool(ctx, media, report)
		}
		candidates, _ := s.listCandidatesForMedia(media, seasons, 1000)
		matched, dispatched, methods, warns := s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, []database.SubscriptionWantedItem{*wanted}, candidates, true, deliveryOrder, true, -1)
		report.MatchedItems = matched
		report.DispatchedUnits = dispatched
		report.DeliveryMethods = methods
		report.Warnings = append(report.Warnings, warns...)
	}

	s.recomputeStatusNow(sub, media, seasons)
	return report, nil
}

// RunPinnedShareWatch inspects L1 pinned share links for one subscription (subscriptionID > 0)
// or all active subscriptions (subscriptionID == 0), transferring only missing episodes.
func (s *Service) RunPinnedShareWatch(ctx context.Context, subscriptionID uint) (*ShareWatchReport, error) {
	report := &ShareWatchReport{}
	var subs []database.Subscription
	if subscriptionID > 0 {
		sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
		if err != nil {
			return nil, err
		}
		subs = []database.Subscription{*sub}
	} else {
		var err error
		subs, err = s.store.Subscriptions.ListSubscriptions(s.store.DB, database.SubscriptionStatusActive)
		if err != nil {
			return nil, err
		}
	}

	for i := range subs {
		sub := &subs[i]
		shares := unmarshalPinnedShares(sub.PinnedSharesJSON)
		if len(shares) == 0 {
			continue
		}
		media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
		if err != nil {
			continue
		}
		seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
		subRep, err := s.watchPinnedSharesForSubscription(ctx, sub, media, seasons, true)
		if err != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("%s: %v", media.Title, err))
			continue
		}
		if subRep != nil {
			report.CheckedSubscriptions++
			report.CheckedShares += subRep.CheckedShares
			report.TransferredUnits += subRep.TransferredUnits
			report.RelinkedShares += subRep.RelinkedShares
			report.Warnings = append(report.Warnings, subRep.Warnings...)
		}
	}
	return report, nil
}

func (s *Service) watchPinnedSharesForSubscription(ctx context.Context, sub *database.Subscription, media *database.MediaItem, seasons []database.MediaSeason, allowRelink bool) (*ShareWatchReport, error) {
	rep := &ShareWatchReport{}
	if s.delivery == nil {
		return rep, nil
	}
	shares := unmarshalPinnedShares(sub.PinnedSharesJSON)
	if len(shares) == 0 {
		return rep, nil
	}
	storageID := s.resolveTargetStorageID(sub)
	if storageID == "" || !s.delivery.SupportsShareTransfer(storageID) {
		return rep, nil
	}
	storageProvider := s.delivery.StorageProvider(storageID)

	pending, err := s.pendingWantedItems(sub.ID)
	if err != nil || len(pending) == 0 {
		return rep, err
	}

	sharesChanged := false
	allDead := true
	nowStr := s.now().Format(time.RFC3339)

	for idx := range shares {
		sh := &shares[idx]
		if sh.Status == "expired" || sh.Status == "banned" {
			continue
		}
		shProvider := strings.ToLower(strings.TrimSpace(sh.Provider))
		if shProvider == "" {
			shProvider = inferProviderFromURL(sh.URL)
			sh.Provider = shProvider
		}
		if storageProvider != "" && shProvider != "" && shProvider != storageProvider {
			continue
		}

		allDead = false
		rep.CheckedShares++
		entries, shareTitle, listErr := s.delivery.ListShareFiles(ctx, storageID, sh.URL, sh.ReceiveCode)
		sh.LastCheckedAt = nowStr
		sharesChanged = true
		if listErr != nil {
			if errors.Is(listErr, ErrShareExpired) || errors.Is(listErr, ErrShareBanned) {
				if errors.Is(listErr, ErrShareBanned) {
					sh.Status = "banned"
				} else {
					sh.Status = "expired"
				}
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "pinned_share_invalid",
					DedupeKey:      fmt.Sprintf("pinned_dead:%d:%s", sub.ID, sh.URL),
					Summary:        fmt.Sprintf("固定分享链失效（%s），自动尝试备用链/换链: %s", sh.Status, sh.URL),
				})
				continue
			}
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("固定分享列举失败(%s): %v", sh.URL, listErr))
			continue
		}

		sh.Status = "active"
		sh.LastFileCount = len(entries)

		// Collect domestic drama episode evidence from share files.
		s.collectEpisodeEvidenceFromFiles(sub, seasons, entries, shareTitle)

		selectedFileIDs, matchedUnits := matchShareFilesToWanted(media, entries, pending)
		if len(selectedFileIDs) == 0 || len(matchedUnits) == 0 {
			continue
		}

		claimedIDs, claimErr := s.store.Subscriptions.ClaimWantedItems(
			s.store.DB,
			wantedIDs(matchedUnits),
			[]string{database.WantedStatusWanted, database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles},
			database.WantedStatusGrabbed,
		)
		if claimErr != nil || len(claimedIDs) == 0 {
			continue
		}

		if s.isDryRun() {
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "dry_run_pinned_share",
				Summary:        fmt.Sprintf("[演练] 固定分享发现 %d 个缺集文件，跳过真实转存", len(selectedFileIDs)),
			})
			continue
		}

		attempt := &database.SubscriptionAttempt{
			SubscriptionID:       sub.ID,
			CandidateFingerprint: "pinned:" + hashShort(sh.URL),
			UnitsJSON:            mustMarshalJSON(claimedIDs, "[]"),
			DeliveryMethod:       "pinned_share",
			OwnedByHexgate:       true,
			TargetStorageID:      storageID,
			SelectedFilesJSON:    mustMarshalJSON(selectedFileIDs, "[]"),
			Status:               database.AttemptStatusSubmitting,
		}
		_ = s.store.Subscriptions.CreateAttempt(s.store.DB, attempt)

		outcome, tErr := s.delivery.TransferShare(ctx, ShareTransferRequest{
			StorageID:    storageID,
			ShareURL:     sh.URL,
			ReceiveCode:  sh.ReceiveCode,
			Provider:     shProvider,
			FileIDs:      selectedFileIDs,
			FileNames:    shareFileNamesByIDs(entries, selectedFileIDs),
			PipelineHint: s.buildPipelineHint(sub, media, matchedUnits),
		})
		if tErr != nil {
			attempt.Status = database.AttemptStatusFailed
			attempt.FailureReason = tErr.Error()
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			if errors.Is(tErr, ErrShareExpired) || errors.Is(tErr, ErrShareBanned) {
				sh.Status = "expired"
			}
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "pinned_share_failed",
				Summary:        fmt.Sprintf("固定分享增量转存失败: %v", tErr),
			})
			continue
		}

		s.markTransferSucceeded(sub, attempt, claimedIDs, outcome, matcher.QualitySnapshot{Version: matcher.SnapshotVersion})
		rep.TransferredUnits += len(claimedIDs)
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "pinned_share_transferred",
			Summary:        fmt.Sprintf("固定分享增量秒存 %d 集（精准选集 %d 个文件）并推进云整理流水线", len(claimedIDs), len(selectedFileIDs)),
		})
		// Refresh remaining pending list.
		pending, _ = s.pendingWantedItems(sub.ID)
		if len(pending) == 0 {
			break
		}
	}

	// Check if every share for this provider is now dead -> attempt auto-relink if enabled.
	if allowRelink && s.shareAutoRelinkEnabled() && len(pending) > 0 {
		hasAlive := false
		for _, sh := range shares {
			if sh.Status != "expired" && sh.Status != "banned" {
				hasAlive = true
				break
			}
		}
		if !hasAlive || allDead {
			if newShare, ok := s.tryAutoRelinkShare(ctx, sub, media, seasons, storageProvider); ok {
				shares = append(shares, newShare)
				sharesChanged = true
				rep.RelinkedShares++
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "pinned_share_relinked",
					Summary:        fmt.Sprintf("原分享链已失效，已自动换链并挂载新分享: %s", newShare.URL),
				})
				sub.PinnedSharesJSON = mustMarshalJSON(shares, "[]")
				_ = s.store.Subscriptions.SaveSubscription(s.store.DB, sub)
				// Run one immediate follow-up watch on the newly linked share.
				followUp, _ := s.watchPinnedSharesForSubscription(ctx, sub, media, seasons, false)
				if followUp != nil {
					rep.TransferredUnits += followUp.TransferredUnits
				}
				return rep, nil
			}
		}
	}

	if sharesChanged {
		sub.PinnedSharesJSON = mustMarshalJSON(shares, "[]")
		_ = s.store.Subscriptions.SaveSubscription(s.store.DB, sub)
	}
	s.recomputeStatusNow(sub, media, seasons)
	return rep, nil
}

func (s *Service) tryAutoRelinkShare(ctx context.Context, sub *database.Subscription, media *database.MediaItem, seasons []database.MediaSeason, targetProvider string) (PinnedShare, bool) {
	if s.sources == nil {
		return PinnedShare{}, false
	}
	existing := map[string]struct{}{}
	for _, sh := range unmarshalPinnedShares(sub.PinnedSharesJSON) {
		existing[strings.TrimSpace(sh.URL)] = struct{}{}
	}
	ident := mediaIdentityFromDB(media, seasons)
	for _, src := range s.selectSourcesForSubscription(sub) {
		if !hasSourceCap(src.Capabilities, vfsplugin.CapSourceSearch) {
			continue
		}
		res, err := s.sources.SearchSource(ctx, src.ID, vfsplugin.SourceSearchRequest{
			Query:     media.Title,
			TMDBID:    media.TMDBID,
			IMDbID:    media.IMDbID,
			Kind:      media.Kind,
			Year:      media.Year,
			Providers: nonEmptySlice(targetProvider),
			Limit:     20,
		})
		if err != nil || res == nil {
			continue
		}
		for _, it := range res.Items {
			if it.SourceKind != "cloud_share" || strings.TrimSpace(it.DownloadURL) == "" {
				continue
			}
			if targetProvider != "" && !strings.EqualFold(it.Provider, targetProvider) {
				continue
			}
			if _, dup := existing[strings.TrimSpace(it.DownloadURL)]; dup {
				continue
			}
			candIn := matcher.CandidateInput{
				SourceKind: it.SourceKind,
				Provider:   it.Provider,
				Title:      it.Title,
				Subtitle:   it.Subtitle,
				TMDBID:     it.TMDBID,
				IMDbID:     it.IMDbID,
				DoubanID:   it.DoubanID,
			}
			parsed := matcher.ParseCandidate(candIn)
			idMatch := matcher.MatchIdentity(ident, candIn, parsed)
			if !idMatch.Matched || idMatch.IDConflict {
				continue
			}
			return PinnedShare{
				URL:         strings.TrimSpace(it.DownloadURL),
				ReceiveCode: strings.TrimSpace(it.ReceiveCode),
				Provider:    strings.ToLower(strings.TrimSpace(it.Provider)),
				Status:      "active",
			}, true
		}
	}
	return PinnedShare{}, false
}

// PollCloudOfflineAttempts checks in-flight L3 cloud offline tasks for completion or timeout.
// Timed-out attempts are marked failed+blacklisted and their wanted units released for fallback.
func (s *Service) PollCloudOfflineAttempts(ctx context.Context) (completed int, timedOut int, err error) {
	if s.delivery == nil {
		return 0, 0, nil
	}
	attempts, err := s.store.Subscriptions.ListActiveAttemptsByMethod(s.store.DB, "cloud_offline")
	if err != nil {
		return 0, 0, err
	}
	timeoutMins := 45
	if cfg := s.currentConfig(); cfg != nil && cfg.Subscription.CloudOfflineTimeoutMinutes > 0 {
		timeoutMins = cfg.Subscription.CloudOfflineTimeoutMinutes
	}
	timeoutDur := time.Duration(timeoutMins) * time.Minute
	now := s.now()

	for i := range attempts {
		att := &attempts[i]
		sub, sErr := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, att.SubscriptionID)
		if sErr != nil || sub == nil || sub.Status == database.SubscriptionStatusPaused {
			continue
		}
		var unitIDs []uint
		_ = json.Unmarshal([]byte(att.UnitsJSON), &unitIDs)

		st, cErr := s.delivery.CheckCloudOffline(ctx, att.TargetStorageID, att.OfflineTaskID, att.RemotePath)
		if cErr == nil && st.State == "completed" {
			var media *database.MediaItem
			media, _ = s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
			var pipeErr error
			if media != nil && att.PipelineJobID == nil {
				if offlinePipe, ok := s.delivery.(CloudOfflinePipelineBackend); ok {
					var units []database.SubscriptionWantedItem
					if len(unitIDs) > 0 {
						_ = s.store.DB.Where("id IN ?", unitIDs).Find(&units).Error
					}
					pipeJobID, pErr := offlinePipe.CompleteCloudOfflinePipeline(ctx, CloudOfflineCompleteRequest{
						StorageID:    att.TargetStorageID,
						TaskID:       att.OfflineTaskID,
						ItemName:     strings.TrimSpace(st.Message),
						PipelineHint: s.buildPipelineHint(sub, media, units),
					})
					if pErr != nil {
						pipeErr = pErr
					} else if pipeJobID > 0 {
						att.PipelineJobID = &pipeJobID
					}
				}
			}
			if pipeErr != nil {
				att.Status = database.AttemptStatusFailed
				att.Blacklisted = true
				att.FailureReason = fmt.Sprintf("云端离线完成后触发整理流水线失败: %v", pipeErr)
				_ = s.store.Subscriptions.SaveAttempt(s.store.DB, att)
				s.releaseWantedForImmediateFallback(unitIDs)
				timedOut++
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: att.SubscriptionID,
					EventType:      "cloud_offline_pipeline_failed",
					Summary:        att.FailureReason,
				})
				continue
			}
			att.Status = database.AttemptStatusImported
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, att)
			snap := matcher.QualitySnapshot{Version: matcher.SnapshotVersion}
			if strings.TrimSpace(att.QualityJSON) != "" {
				var parsedSnap matcher.QualitySnapshot
				if json.Unmarshal([]byte(att.QualityJSON), &parsedSnap) == nil && parsedSnap.Version > 0 {
					snap = parsedSnap
				}
			}
			resolvedPath := strings.TrimSpace(att.RemotePath)
			lowerPath := strings.ToLower(resolvedPath)
			if strings.HasPrefix(lowerPath, "magnet:") || strings.HasPrefix(lowerPath, "ed2k://") {
				resolvedPath = ""
			}
			s.markUnitsFulfilledOrOrganizing(unitIDs, att.TargetStorageID, resolvedPath, att.PipelineJobID, snap)
			s.releaseEpisodeClaimsByAttempt(att.ID)
			completed++
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: att.SubscriptionID,
				EventType:      "cloud_offline_completed",
				Summary:        fmt.Sprintf("云端离线任务完成（%d 单元），已进入整理/STRM 环节", len(unitIDs)),
			})
			if sub != nil && media != nil {
				seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, sub.MediaItemID)
				s.recomputeStatusNow(sub, media, seasons)
			}
			continue
		}

		expired := now.Sub(att.CreatedAt) >= timeoutDur
		failed := cErr == nil && st.State == "failed"
		if failed || expired {
			att.Status = database.AttemptStatusFailed
			att.Blacklisted = true
			if failed && st.Message != "" {
				att.FailureReason = st.Message
			} else {
				att.FailureReason = fmt.Sprintf("云端离线超过 %d 分钟未完成，释放工单回落后续通道", timeoutMins)
			}
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, att)
			s.releaseWantedForImmediateFallback(unitIDs)
			timedOut++
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: att.SubscriptionID,
				EventType:      "cloud_offline_timeout",
				Summary:        att.FailureReason,
			})
		}
	}
	return completed, timedOut, nil
}

// ---- Passive Match Hook & Candidate Ranking/Delivery ----

func (s *Service) runPassiveMatchForCandidates(ctx context.Context, candidates []database.ResourceCandidate) (int, []string) {
	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, database.SubscriptionStatusActive)
	if err != nil {
		return 0, nil
	}
	seenSub := make(map[uint]bool, len(subs))
	totalDispatched := 0
	var warnings []string
	for i := range subs {
		sub := &subs[i]
		filtered := s.filterCandidatesForSubscription(sub, candidates)
		if len(filtered) == 0 {
			continue
		}
		seenSub[sub.ID] = true
		media, mErr := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
		if mErr != nil {
			continue
		}
		seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
		dispatched := 0
		if pending, pErr := s.pendingWantedItems(sub.ID); pErr == nil && len(pending) > 0 {
			_, d, _, warns := s.evaluateAndDispatchCandidates(ctx, sub, media, seasons, pending, filtered, false)
			dispatched += d
			warnings = append(warnings, warns...)
		}
		if sub.UpgradeEnabled {
			d, _, warns := s.evaluateUpgradeCandidates(ctx, sub, media, seasons, filtered)
			dispatched += d
			warnings = append(warnings, warns...)
		}
		totalDispatched += dispatched
		if dispatched > 0 {
			s.recomputeStatusNow(sub, media, seasons)
		}
	}
	// Also inspect completed subscriptions that have upgrade_enabled=true so high-spec releases upgrade seamlessly.
	if upSubs, uErr := s.store.Subscriptions.ListUpgradeEnabledSubscriptions(s.store.DB); uErr == nil {
		for i := range upSubs {
			sub := &upSubs[i]
			if seenSub[sub.ID] {
				continue
			}
			filtered := s.filterCandidatesForSubscription(sub, candidates)
			if len(filtered) == 0 {
				continue
			}
			media, mErr := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
			if mErr != nil {
				continue
			}
			seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
			d, _, warns := s.evaluateUpgradeCandidates(ctx, sub, media, seasons, filtered)
			totalDispatched += d
			warnings = append(warnings, warns...)
			if d > 0 {
				s.recomputeStatusNow(sub, media, seasons)
			}
		}
	}
	return totalDispatched, warnings
}

type scoredCandidate struct {
	cand         database.ResourceCandidate
	parsed       matcher.ParsedCandidate
	identity     matcher.IdentityMatch
	verdict      matcher.RuleVerdict
	matchedUnits []database.SubscriptionWantedItem
	method       string
	tierRank     int
	sourceRank   int
}

func (s *Service) evaluateAndDispatchCandidates(
	ctx context.Context,
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	pending []database.SubscriptionWantedItem,
	candidates []database.ResourceCandidate,
	forceImmediate bool,
) (matchedCount int, dispatchedUnits int, usedMethods []string, warnings []string) {
	return s.evaluateAndDispatchCandidatesWithOrder(ctx, sub, media, seasons, pending, candidates, forceImmediate, s.effectiveDeliveryOrder(sub), true, -1)
}

func (s *Service) evaluateAndDispatchCandidatesWithOrder(
	ctx context.Context,
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	pending []database.SubscriptionWantedItem,
	candidates []database.ResourceCandidate,
	forceImmediate bool,
	deliveryOrder []string,
	allowPaidLazyUnlock bool,
	maxSourceRank int,
) (matchedCount int, dispatchedUnits int, usedMethods []string, warnings []string) {
	candidates = s.filterCandidatesForSubscription(sub, candidates)
	if len(pending) == 0 || len(candidates) == 0 || len(deliveryOrder) == 0 {
		return 0, 0, nil, nil
	}
	sourceRankMap, _, customSourceOrder := s.subscriptionSourcePriorityMap(sub)

	ident := mediaIdentityFromDB(media, seasons)
	storageID := s.resolveTargetStorageID(sub)
	storageProvider := ""
	if s.delivery != nil && storageID != "" {
		storageProvider = s.delivery.StorageProvider(storageID)
	}

	allWanted, _ := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, true)
	importLead := estimateImportLeadTime(allWanted)
	lockedBySeason := map[int]string{}
	historyBySeason := map[int][]matcher.ReleaseFact{}
	if media.Kind == "tv" {
		for _, w := range pending {
			if _, ok := lockedBySeason[w.SeasonNumber]; !ok {
				lockedBySeason[w.SeasonNumber] = seasonLockedSeriesKey(allWanted, w.SeasonNumber)
			}
		}
	}

	var spec *matcher.RuleSetSpec
	if sub.SelectionMode == database.SelectionModeRule {
		if sub.RuleSetID == nil || *sub.RuleSetID == 0 {
			return 0, 0, nil, []string{"订阅已设为规则模式但未绑定规则组，已中止派发以防绕过规则护栏"}
		}
		rs, rErr := s.store.Subscriptions.GetRuleSetByID(s.store.DB, *sub.RuleSetID)
		if rErr != nil || rs == nil {
			return 0, 0, nil, []string{fmt.Sprintf("加载绑定规则组 #%d 失败，已中止派发以防降级为智能模式: %v", *sub.RuleSetID, rErr)}
		}
		view, dErr := decodeRuleSetStrict(*rs)
		if dErr != nil {
			return 0, 0, nil, []string{fmt.Sprintf("规则组 #%d (%s) 配置 JSON 损坏，已中止派发: %v", rs.ID, rs.Name, dErr)}
		}
		spec = &view.Spec
	}
	smartPolicy := matcher.DefaultSmartPolicy()
	if mem, err := s.GetSmartMemory(); err == nil {
		smartPolicy = mem.Defaults
	}
	if strings.TrimSpace(sub.SmartPolicyJSON) != "" && sub.SmartPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(sub.SmartPolicyJSON), &smartPolicy)
	}

	scored := make([]scoredCandidate, 0, 16)
	rawTitleByUnit := map[uint]string{}
	detailHydrations := 0
	const maxDetailHydrationsPerEval = 3
	for idx := range candidates {
		cand := candidates[idx]
		blacklisted, _ := s.store.Subscriptions.IsCandidateBlacklisted(s.store.DB, sub.ID, cand.Fingerprint)
		if blacklisted {
			continue
		}
		candIn := matcher.CandidateInput{
			SourceKind:     cand.SourceKind,
			Provider:       cand.Provider,
			Title:          cand.Title,
			Subtitle:       cand.Subtitle,
			IMDbID:         cand.IMDbID,
			DoubanID:       cand.DoubanID,
			TMDBID:         cand.TMDBID,
			SizeBytes:      cand.SizeBytes,
			Seeders:        cand.Seeders,
			DownloadFactor: cand.DownloadFactor,
			HitAndRun:      cand.HitAndRun,
		}
		parsed := decodeOrParseCandidate(cand, candIn)
		idMatch := matcher.MatchIdentity(ident, candIn, parsed)
		if !idMatch.Matched || idMatch.IDConflict {
			continue
		}

		// Collect domestic drama episode evidence whenever a candidate announces higher episode numbers.
		s.collectEpisodeEvidenceFromParsed(sub, seasons, parsed, cand.Title)

		units := matchCandidateToPendingUnits(media.Kind, cand, parsed, idMatch, seasons, pending)
		if len(units) == 0 {
			continue
		}

		// Quality / smart eligibility gate (with lazy single-item PT detail verification for RSS candidates
		// missing Free/H&R/seeders metadata).
		var verdict matcher.RuleVerdict
		if spec != nil {
			verdict = matcher.EvaluateRuleSet(candIn, parsed, *spec)
			needsHydration := needsRuleDetailHydration(cand, *spec, verdict)
			if needsHydration && detailHydrations < maxDetailHydrationsPerEval && s.ptVerifyRSSMetadata() {
				detailHydrations++
				if hydrated, hErr := s.hydrateTorrentCandidateMetadata(ctx, &cand); hErr == nil && hydrated {
					candidates[idx] = cand
					candIn.DownloadFactor = cand.DownloadFactor
					candIn.HitAndRun = cand.HitAndRun
					candIn.Seeders = cand.Seeders
					candIn.IMDbID = cand.IMDbID
					candIn.DoubanID = cand.DoubanID
					verdict = matcher.EvaluateRuleSet(candIn, parsed, *spec)
				}
			}
			if !verdict.Accepted {
				continue
			}
		} else {
			ok, _ := matcher.SmartEligible(candIn, parsed, smartPolicy)
			if !ok {
				continue
			}
			if !matcher.Watchable(ident, parsed, smartPolicy.WatchableLanguages) {
				// Avoid grabbing raw foreign releases prematurely; remember raw sighting to enter awaiting_subtitles.
				for _, u := range units {
					if rawTitleByUnit[u.ID] == "" {
						rawTitleByUnit[u.ID] = cand.Title
					}
				}
				continue
			}
			if cand.SourceKind == "torrent" && (cand.Seeders == nil || cand.HitAndRun == nil) && detailHydrations < maxDetailHydrationsPerEval && s.ptVerifyRSSMetadata() {
				detailHydrations++
				if hydrated, hErr := s.hydrateTorrentCandidateMetadata(ctx, &cand); hErr == nil && hydrated {
					candidates[idx] = cand
					candIn.DownloadFactor = cand.DownloadFactor
					candIn.HitAndRun = cand.HitAndRun
					candIn.Seeders = cand.Seeders
					if ok2, _ := matcher.SmartEligible(candIn, parsed, smartPolicy); !ok2 {
						continue
					}
				}
			}
			resRank, srcRank, _ := matcher.QualityVector(parsed.Resolution, parsed.SourceTier)
			score := float64(resRank*100 + srcRank*10)
			if media.Kind == "tv" && len(units) > 0 {
				if locked := lockedBySeason[units[0].SeasonNumber]; locked != "" && matcher.SeriesKey(parsed) == locked {
					score += 12 // Stick to the same release group within a season.
				}
			}
			verdict = matcher.RuleVerdict{
				Accepted: true,
				Score:    score,
			}
		}

		srcRank := 0
		if customSourceOrder {
			var matchedSrc bool
			srcRank, matchedSrc = resolveCandidateSourceRank(cand, sourceRankMap)
			if !matchedSrc {
				continue
			}
			if maxSourceRank >= 0 && srcRank > maxSourceRank {
				continue
			}
		}
		method, tierRank := resolveDeliveryMethodForCandidate(cand, deliveryOrder, storageProvider, s.delivery, storageID, s.downloaders != nil && s.resolveDownloaderID(sub) != "", allowPaidLazyUnlock)
		if method == "" {
			continue
		}

		matchedCount++
		scored = append(scored, scoredCandidate{
			cand:         cand,
			parsed:       parsed,
			identity:     idMatch,
			verdict:      verdict,
			matchedUnits: units,
			method:       method,
			tierRank:     tierRank,
			sourceRank:   srcRank,
		})
	}

	// Sort by explicit custom source priority first (when sub.SourceIDsJSON is ordered),
	// then Cloud-First tier priority, then higher quality score (with series-group bonus),
	// then more units covered, then lower unlock point cost (prefer free/unlocked candidates).
	sort.Slice(scored, func(i, j int) bool {
		if customSourceOrder && scored[i].sourceRank != scored[j].sourceRank {
			return scored[i].sourceRank < scored[j].sourceRank
		}
		if scored[i].tierRank != scored[j].tierRank {
			return scored[i].tierRank < scored[j].tierRank
		}
		if scored[i].verdict.Score != scored[j].verdict.Score {
			return scored[i].verdict.Score > scored[j].verdict.Score
		}
		if len(scored[i].matchedUnits) != len(scored[j].matchedUnits) {
			return len(scored[i].matchedUnits) > len(scored[j].matchedUnits)
		}
		ci, cj := candidateEffectiveUnlockCost(scored[i].cand), candidateEffectiveUnlockCost(scored[j].cand)
		if ci != cj {
			return ci < cj
		}
		return scored[i].cand.ID > scored[j].cand.ID
	})

	// Smart-mode per-unit waiting & anti-raw subtitle decision (MovieClaw smart_waiting + PredictRelease).
	remainingByID := make(map[uint]database.SubscriptionWantedItem, len(pending))
	now := s.now()
	if spec == nil {
		// Pre-index best watchable candidate per unit.
		bestByUnit := map[uint]*scoredCandidate{}
		for i := range scored {
			for _, u := range scored[i].matchedUnits {
				if _, exists := bestByUnit[u.ID]; !exists {
					bestByUnit[u.ID] = &scored[i]
				}
			}
		}
		// Load broader historical candidate pool lazily if TV smart waiting needs PredictRelease.
		var historyPool []database.ResourceCandidate
		historyLoaded := false
		for _, w := range pending {
			best := bestByUnit[w.ID]
			rawTitle := rawTitleByUnit[w.ID]
			if best == nil && rawTitle == "" {
				continue
			}
			var facts []matcher.ReleaseFact
			if media.Kind == "tv" && best != nil && !forceImmediate {
				if cached, ok := historyBySeason[w.SeasonNumber]; ok {
					facts = cached
				} else {
					if !historyLoaded {
						historyPool, _ = s.listCandidatesForMedia(media, seasons, 1000)
						historyLoaded = true
					}
					facts = collectReleaseFacts(ident, w.SeasonNumber, historyPool)
					historyBySeason[w.SeasonNumber] = facts
				}
			}
			decision := evaluateSmartWaitDecision(
				media.Kind,
				w,
				best,
				rawTitle,
				smartPolicy,
				facts,
				lockedBySeason[w.SeasonNumber],
				importLead,
				now,
				forceImmediate,
			)
			if decision.Action == database.WantedStatusWaiting || decision.Action == database.WantedStatusAwaitingSubtitles {
				nextCheck := now.Add(30 * time.Minute)
				if decision.State != nil && decision.State.WaitUntil != nil && decision.State.WaitUntil.Before(nextCheck) {
					nextCheck = decision.State.WaitUntil.UTC()
				}
				_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
					"status":               decision.Action,
					"selection_state_json": encodeSelectionState(decision.State),
					"next_search_at":       &nextCheck,
					"updated_at":           now,
				}).Error
				eventType := "smart_waiting"
				if decision.Action == database.WantedStatusAwaitingSubtitles {
					eventType = "awaiting_subtitles"
				}
				if decision.State != nil && decision.State.Reason != "" {
					_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
						SubscriptionID: sub.ID,
						WantedItemID:   &w.ID,
						EventType:      eventType,
						DedupeKey:      fmt.Sprintf("%s:%d:%d", eventType, sub.ID, w.ID),
						Summary:        fmt.Sprintf("%s %s", formatUnitLabel(&w), decision.State.Reason),
					})
				}
				continue
			}
			if best != nil {
				remainingByID[w.ID] = w
			}
		}
	} else {
		for _, w := range pending {
			remainingByID[w.ID] = w
		}
	}

	if len(scored) == 0 || len(remainingByID) == 0 {
		return matchedCount, 0, nil, warnings
	}

	// Twin movie guard: if movie has no external ID match, check on-demand identity twins before auto-dispatch.
	twinChecked := false
	hasTwins := false

	for _, sc := range scored {
		if len(remainingByID) == 0 {
			break
		}
		// Narrow matched units to those still remaining in this round.
		activeUnits := make([]database.SubscriptionWantedItem, 0, len(sc.matchedUnits))
		for _, u := range sc.matchedUnits {
			if cur, ok := remainingByID[u.ID]; ok {
				activeUnits = append(activeUnits, cur)
			}
		}
		if len(activeUnits) == 0 {
			continue
		}

		if media.Kind == "movie" && !sc.identity.ByExternalID {
			if !twinChecked {
				twins, twinErr := s.EnsureTwins(ctx, media)
				if twinErr != nil {
					hasTwins = true
					warnings = append(warnings, fmt.Sprintf("查询同名同年孪生电影失败，已保守拦截无外部 ID 自动投递: %v", twinErr))
				} else {
					hasTwins = len(twins) > 0
				}
				twinChecked = true
			}
			if hasTwins {
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "twin_guard_blocked",
					DedupeKey:      fmt.Sprintf("twin:%d:%s", sub.ID, sc.cand.Fingerprint),
					Summary:        fmt.Sprintf("同名同年孪生电影守卫拦截自动投递（缺少外部 ID）: %s", sc.cand.Title),
				})
				continue
			}
		}

		nDispatched, err := s.executeCloudDelivery(ctx, sub, media, seasons, storageID, sc, activeUnits)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("投递失败(%s / %s): %v", sc.method, sc.cand.Title, err))
			continue
		}
		if nDispatched > 0 {
			dispatchedUnits += nDispatched
			usedMethods = appendUniqueString(usedMethods, sc.method)
			if nDispatched >= len(activeUnits) {
				for _, u := range activeUnits {
					delete(remainingByID, u.ID)
				}
			} else {
				// Partial dispatch (e.g. pack only contained a subset of activeUnits): only remove units actually claimed.
				var refreshed []database.SubscriptionWantedItem
				if err := s.store.DB.Where("id IN ?", wantedIDs(activeUnits)).Find(&refreshed).Error; err == nil {
					for _, ru := range refreshed {
						if ru.Status != database.WantedStatusWanted && ru.Status != database.WantedStatusWaiting && ru.Status != database.WantedStatusAwaitingSubtitles {
							delete(remainingByID, ru.ID)
						}
					}
				}
			}
		}
	}

	return matchedCount, dispatchedUnits, usedMethods, warnings
}

func (s *Service) executeCloudDelivery(
	ctx context.Context,
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	storageID string,
	sc scoredCandidate,
	units []database.SubscriptionWantedItem,
) (int, error) {
	if s.delivery == nil {
		return 0, ErrDeliveryUnsup
	}

	switch sc.method {
	case "hexpool_rapid":
		hp, ok := s.delivery.(HexPoolDeliveryBackend)
		if !ok {
			return 0, ErrDeliveryUnsup
		}
		lockedUnits, epClaimIDs, _, epClaimErr := s.acquireEpisodeClaimsForUnits(sub, units, "hexpool_rapid", defaultCloudClaimTTL)
		if epClaimErr != nil || len(lockedUnits) == 0 {
			return 0, epClaimErr
		}
		units = lockedUnits
		claimedIDs, err := s.store.Subscriptions.ClaimWantedItems(
			s.store.DB,
			wantedIDs(units),
			[]string{database.WantedStatusWanted, database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles},
			database.WantedStatusGrabbed,
		)
		if err != nil || len(claimedIDs) == 0 {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			return 0, err
		}
		if s.isDryRun() {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "dry_run_hexpool_rapid",
				Summary:        fmt.Sprintf("[演练] 命中 HexPool 协作秒传候选（%d 单元）: %s", len(claimedIDs), sc.cand.Title),
			})
			return 0, nil
		}
		qualSnap := matcher.SnapshotFromParsed(sc.parsed)
		qualJSON, _ := qualSnap.MarshalFullJSON()
		attempt := &database.SubscriptionAttempt{
			SubscriptionID:       sub.ID,
			CandidateID:          &sc.cand.ID,
			CandidateFingerprint: sc.cand.Fingerprint,
			UnitsJSON:            mustMarshalJSON(claimedIDs, "[]"),
			DeliveryMethod:       "hexpool_rapid",
			OwnedByHexgate:       true,
			TargetStorageID:      storageID,
			QualityJSON:          qualJSON,
			Status:               database.AttemptStatusSubmitting,
		}
		_ = s.store.Subscriptions.CreateAttempt(s.store.DB, attempt)
		s.bindEpisodeClaims(epClaimIDs, attempt.ID, sc.cand.SHA1)

		outcome, hpErr := hp.ReceiveHexPool(ctx, HexPoolRapidRequest{
			StorageID:    storageID,
			SHA1:         sc.cand.SHA1,
			FileName:     sc.cand.Title,
			FileSize:     sc.cand.SizeBytes,
			PipelineHint: s.buildPipelineHint(sub, media, units),
		})
		if hpErr != nil {
			attempt.Status = database.AttemptStatusFailed
			attempt.FailureReason = hpErr.Error()
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "hexpool_rapid_failed",
				Summary:        fmt.Sprintf("HexPool 协作秒传失败（%s），将自动回落后续通道: %v", sc.cand.Title, hpErr),
			})
			return 0, hpErr
		}
		s.markTransferSucceeded(sub, attempt, claimedIDs, outcome, qualSnap)
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "hexpool_rapid_succeeded",
			Summary:        fmt.Sprintf("HexPool 协作秒传成功（%d 单元）并入云: %s", len(claimedIDs), sc.cand.Title),
		})
		return len(claimedIDs), nil

	case "cloud_share":
		// Two-stage lazy unlock: only resolve locked share links after ranking selects this candidate,
		// and never unlock during dry-run.
		if strings.TrimSpace(sc.cand.DownloadURL) == "" && candidateCanLazyUnlock(sc.cand) {
			if s.isDryRun() {
				costNote := ""
				if sc.cand.UnlockCost > 0 {
					costNote = fmt.Sprintf("，预计解锁消耗 %d 积分", sc.cand.UnlockCost)
				}
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "dry_run_cloud_share",
					Summary:        fmt.Sprintf("[演练] 命中待解锁网盘分享候选（%s，覆盖 %d 单元%s）: %s", sc.cand.Provider, len(units), costNote, sc.cand.Title),
				})
				return 0, nil
			}
			if uErr := s.resolveLazyCandidatePayload(ctx, sub, &sc.cand); uErr != nil {
				return 0, uErr
			}
		}
		var selectedFileIDs []string
		// Pre-inspect share files when supported to allow selective episode transfer & detect expired links early.
		entries, shareTitle, listErr := s.delivery.ListShareFiles(ctx, storageID, sc.cand.DownloadURL, sc.cand.ReceiveCode)
		if listErr != nil {
			if errors.Is(listErr, ErrShareExpired) || errors.Is(listErr, ErrShareBanned) {
				_ = s.store.Subscriptions.CreateAttempt(s.store.DB, &database.SubscriptionAttempt{
					SubscriptionID:       sub.ID,
					CandidateID:          &sc.cand.ID,
					CandidateFingerprint: sc.cand.Fingerprint,
					UnitsJSON:            mustMarshalJSON(wantedIDs(units), "[]"),
					DeliveryMethod:       "cloud_share",
					TargetStorageID:      storageID,
					Status:               database.AttemptStatusFailed,
					FailureReason:        listErr.Error(),
					Blacklisted:          true,
				})
				return 0, listErr
			}
			if !isShareListUnsupportedError(listErr) {
				return 0, fmt.Errorf("列举网盘分享文件失败，已中止以避免全量转存: %w", listErr)
			}
			// Driver explicitly does not support share_list; fall back to full share_transfer.
		} else if len(entries) > 0 {
			s.collectEpisodeEvidenceFromFiles(sub, seasons, entries, shareTitle)
			ids, narrowed := matchShareFilesToWanted(media, entries, units)
			if len(ids) > 0 && len(narrowed) > 0 {
				selectedFileIDs = ids
				units = narrowed
			} else if shareHasVideoEntries(entries) {
				// Share contains video files, but none matched any pending wanted episode: skip instead of full-transferring unrelated files.
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "cloud_share_no_wanted_match",
					Summary:        fmt.Sprintf("分享链接内未匹配到当前缺失剧集，已跳过避免全量转存: %s", sc.cand.Title),
				})
				return 0, nil
			}
		}

		lockedUnits, epClaimIDs, _, epClaimErr := s.acquireEpisodeClaimsForUnits(sub, units, "cloud_share", defaultCloudClaimTTL)
		if epClaimErr != nil || len(lockedUnits) == 0 {
			return 0, epClaimErr
		}
		units = lockedUnits

		claimedIDs, err := s.store.Subscriptions.ClaimWantedItems(
			s.store.DB,
			wantedIDs(units),
			[]string{database.WantedStatusWanted, database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles},
			database.WantedStatusGrabbed,
		)
		if err != nil || len(claimedIDs) == 0 {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			return 0, err
		}

		if s.isDryRun() {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "dry_run_cloud_share",
				Summary:        fmt.Sprintf("[演练] 命中网盘分享候选（%s，覆盖 %d 单元）: %s", sc.cand.Provider, len(claimedIDs), sc.cand.Title),
			})
			return 0, nil
		}

		qualSnap := matcher.SnapshotFromParsed(sc.parsed)
		qualJSON, _ := qualSnap.MarshalFullJSON()
		attempt := &database.SubscriptionAttempt{
			SubscriptionID:       sub.ID,
			CandidateID:          &sc.cand.ID,
			CandidateFingerprint: sc.cand.Fingerprint,
			UnitsJSON:            mustMarshalJSON(claimedIDs, "[]"),
			DeliveryMethod:       "cloud_share",
			OwnedByHexgate:       true,
			TargetStorageID:      storageID,
			SelectedFilesJSON:    mustMarshalJSON(selectedFileIDs, "[]"),
			QualityJSON:          qualJSON,
			Status:               database.AttemptStatusSubmitting,
		}
		_ = s.store.Subscriptions.CreateAttempt(s.store.DB, attempt)
		s.bindEpisodeClaims(epClaimIDs, attempt.ID, sc.cand.DownloadURL)

		var selectedFileNames []string
		if len(selectedFileIDs) > 0 {
			selectedFileNames = shareFileNamesByIDs(entries, selectedFileIDs)
		}
		outcome, tErr := s.delivery.TransferShare(ctx, ShareTransferRequest{
			StorageID:    storageID,
			ShareURL:     sc.cand.DownloadURL,
			ReceiveCode:  sc.cand.ReceiveCode,
			Provider:     sc.cand.Provider,
			FileIDs:      selectedFileIDs,
			FileNames:    selectedFileNames,
			PipelineHint: s.buildPipelineHint(sub, media, units),
		})
		if tErr != nil {
			attempt.Status = database.AttemptStatusFailed
			attempt.FailureReason = tErr.Error()
			attempt.Blacklisted = errors.Is(tErr, ErrShareExpired) || errors.Is(tErr, ErrShareBanned)
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "cloud_share_failed",
				Summary:        fmt.Sprintf("网盘秒存失败（%s）: %v", sc.cand.Title, tErr),
			})
			return 0, tErr
		}

		s.markTransferSucceeded(sub, attempt, claimedIDs, outcome, qualSnap)
		s.rememberGrabbedMutableShare(sub, media, sc.cand.Provider, sc.cand.DownloadURL, sc.cand.ReceiveCode)
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "cloud_share_transferred",
			Summary:        fmt.Sprintf("网盘秒存成功（%s，%d 单元）并触发云整理/STRM: %s", sc.cand.Provider, len(claimedIDs), sc.cand.Title),
		})
		return len(claimedIDs), nil

	case "cloud_offline":
		rawURL := sc.cand.DownloadURL
		if rawURL == "" {
			rawURL = sc.cand.ED2K
		}
		if rawURL == "" && candidateCanLazyUnlock(sc.cand) {
			if s.isDryRun() {
				costNote := ""
				if sc.cand.UnlockCost > 0 {
					costNote = fmt.Sprintf("，预计解锁消耗 %d 积分", sc.cand.UnlockCost)
				}
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: sub.ID,
					EventType:      "dry_run_cloud_offline",
					Summary:        fmt.Sprintf("[演练] 命中待解锁云离线候选（%d 单元%s）: %s", len(units), costNote, sc.cand.Title),
				})
				return 0, nil
			}
			if uErr := s.resolveLazyCandidatePayload(ctx, sub, &sc.cand); uErr != nil {
				return 0, uErr
			}
			rawURL = sc.cand.DownloadURL
			if rawURL == "" {
				rawURL = sc.cand.ED2K
			}
		}
		if rawURL == "" {
			return 0, fmt.Errorf("离线候选缺少链接")
		}
		lockedUnits, epClaimIDs, _, epClaimErr := s.acquireEpisodeClaimsForUnits(sub, units, "cloud_offline", defaultCloudClaimTTL)
		if epClaimErr != nil || len(lockedUnits) == 0 {
			return 0, epClaimErr
		}
		units = lockedUnits
		claimedIDs, err := s.store.Subscriptions.ClaimWantedItems(
			s.store.DB,
			wantedIDs(units),
			[]string{database.WantedStatusWanted, database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles},
			database.WantedStatusDownloading,
		)
		if err != nil || len(claimedIDs) == 0 {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			return 0, err
		}

		if s.isDryRun() {
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "dry_run_cloud_offline",
				Summary:        fmt.Sprintf("[演练] 命中云离线候选（%d 单元）: %s", len(claimedIDs), sc.cand.Title),
			})
			return 0, nil
		}

		qualSnap := matcher.SnapshotFromParsed(sc.parsed)
		qualJSON, _ := qualSnap.MarshalFullJSON()
		attempt := &database.SubscriptionAttempt{
			SubscriptionID:       sub.ID,
			CandidateID:          &sc.cand.ID,
			CandidateFingerprint: sc.cand.Fingerprint,
			UnitsJSON:            mustMarshalJSON(claimedIDs, "[]"),
			DeliveryMethod:       "cloud_offline",
			OwnedByHexgate:       true,
			TargetStorageID:      storageID,
			RemotePath:           rawURL,
			QualityJSON:          qualJSON,
			Status:               database.AttemptStatusSubmitting,
			CreatedAt:            s.now(),
		}
		_ = s.store.Subscriptions.CreateAttempt(s.store.DB, attempt)
		s.bindEpisodeClaims(epClaimIDs, attempt.ID, rawURL)

		taskID, oErr := s.delivery.SubmitCloudOffline(ctx, CloudOfflineRequest{
			StorageID:    storageID,
			URL:          rawURL,
			PipelineHint: s.buildPipelineHint(sub, media, units),
		})
		if oErr != nil {
			attempt.Status = database.AttemptStatusFailed
			attempt.FailureReason = oErr.Error()
			attempt.Blacklisted = true
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
			s.releaseEpisodeClaimsByIDs(epClaimIDs)
			s.restoreClaimedWanted(claimedIDs, database.WantedStatusWanted)
			return 0, oErr
		}
		attempt.OfflineTaskID = taskID
		attempt.Status = database.AttemptStatusActive
		_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
		s.bindEpisodeClaims(epClaimIDs, attempt.ID, taskID)

		now := s.now()
		for _, id := range claimedIDs {
			_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", id).Updates(map[string]any{
				"active_attempt_id": attempt.ID,
				"grabbed_at":        &now,
				"updated_at":        now,
			}).Error
		}
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "cloud_offline_submitted",
			Summary:        fmt.Sprintf("已提交云端离线任务（%d 单元）: %s", len(claimedIDs), sc.cand.Title),
		})
		return len(claimedIDs), nil

	case "pt_upload":
		n, _, ptErr := s.executePTDelivery(ctx, sub, media, storageID, sc, units, false, nil)
		return n, ptErr

	default:
		return 0, ErrDeliveryUnsup
	}
}

func (s *Service) markTransferSucceeded(sub *database.Subscription, attempt *database.SubscriptionAttempt, claimedIDs []uint, outcome *ShareTransferOutcome, quality matcher.QualitySnapshot) {
	attempt.Status = database.AttemptStatusImported
	if outcome != nil {
		attempt.RemotePath = outcome.SavePath
		if outcome.RemotePath != "" {
			attempt.RemotePath = outcome.RemotePath
		}
		if outcome.PipelineJobID > 0 {
			attempt.PipelineJobID = &outcome.PipelineJobID
		}
	}
	_ = s.store.Subscriptions.SaveAttempt(s.store.DB, attempt)
	var pipeID *uint
	remotePath := ""
	if outcome != nil {
		if outcome.PipelineJobID > 0 {
			p := outcome.PipelineJobID
			pipeID = &p
		}
		remotePath = outcome.SavePath
		if outcome.RemotePath != "" {
			remotePath = outcome.RemotePath
		}
	}
	s.markUnitsFulfilledOrOrganizing(claimedIDs, attempt.TargetStorageID, remotePath, pipeID, quality)
	s.releaseEpisodeClaimsByAttempt(attempt.ID)
	s.releaseEpisodeClaimsByWantedIDs(claimedIDs)
	_ = sub
}

func (s *Service) markUnitsFulfilledOrOrganizing(ids []uint, storageID, remotePath string, pipelineJobID *uint, quality matcher.QualitySnapshot) {
	now := s.now()
	nextStatus := database.WantedStatusFulfilled
	if pipelineJobID != nil && *pipelineJobID > 0 {
		nextStatus = database.WantedStatusOrganizing
	}
	qualJSON, _ := quality.MarshalFullJSON()
	seriesKey := matcher.SeriesKey(matcher.ParsedCandidate{
		Resolution:   quality.Resolution,
		SourceTier:   quality.SourceTier,
		VideoCodec:   quality.VideoCodec,
		ReleaseGroup: quality.ReleaseGroup,
		Platforms:    quality.Platforms,
	})
	updates := map[string]any{
		"status":               nextStatus,
		"current_storage_id":   storageID,
		"current_file_path":    remotePath,
		"current_quality_json": qualJSON,
		"grabbed_at":           &now,
		"updated_at":           now,
	}
	if seriesKey != "" {
		updates["locked_series_key"] = seriesKey
	}
	if nextStatus == database.WantedStatusFulfilled {
		updates["fulfilled_at"] = &now
	}
	if pipelineJobID != nil {
		updates["pipeline_job_id"] = pipelineJobID
	}
	_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id IN ?", ids).Updates(updates).Error

	if nextStatus == database.WantedStatusFulfilled {
		// Direct completion (without async organizer pipeline): recycle any superseded cloud file now,
		// and clear stale waiting state for non-upgrade completions.
		s.maybeFinalizeDirectUpgrade(context.Background(), ids, remotePath)
		var items []database.SubscriptionWantedItem
		if err := s.store.DB.Where("id IN ?", ids).Find(&items).Error; err == nil {
			for _, it := range items {
				sel := decodeSelectionState(it.SelectionStateJSON)
				if sel != nil && !sel.UpgradePending && sel.PendingDeletionID == 0 {
					_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", it.ID).Update("selection_state_json", "").Error
				}
			}
		}
	}
}

func (s *Service) restoreClaimedWanted(ids []uint, status string) {
	if len(ids) == 0 {
		return
	}
	s.releaseEpisodeClaimsByWantedIDs(ids)
	_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id IN ?", ids).Updates(map[string]any{
		"status":     status,
		"updated_at": s.now(),
	}).Error
}

func (s *Service) releaseWantedForImmediateFallback(ids []uint) {
	if len(ids) == 0 {
		return
	}
	s.releaseEpisodeClaimsByWantedIDs(ids)
	now := s.now()
	var items []database.SubscriptionWantedItem
	if err := s.store.DB.Where("id IN ?", ids).Find(&items).Error; err != nil || len(items) == 0 {
		return
	}
	var normalIDs, upgradeIDs []uint
	for _, it := range items {
		sel := decodeSelectionState(it.SelectionStateJSON)
		if sel != nil && sel.UpgradePending {
			upgradeIDs = append(upgradeIDs, it.ID)
		} else {
			normalIDs = append(normalIDs, it.ID)
		}
	}
	if len(upgradeIDs) > 0 {
		_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id IN ?", upgradeIDs).Updates(map[string]any{
			"status":               database.WantedStatusFulfilled,
			"selection_state_json": "",
			"active_attempt_id":    nil,
			"updated_at":           now,
		}).Error
	}
	if len(normalIDs) > 0 {
		_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id IN ?", normalIDs).Updates(map[string]any{
			"status":            database.WantedStatusWanted,
			"active_attempt_id": nil,
			"next_search_at":    &now,
			"updated_at":        now,
		}).Error
	}
}

func isShareListUnsupportedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unsupported") || strings.Contains(msg, "not supported") || strings.Contains(msg, "不支持") || strings.Contains(msg, "unknown action")
}

func shareHasVideoEntries(entries []ShareFileEntry) bool {
	for _, e := range entries {
		if !e.IsDir && isVideoFileName(e.Name) {
			return true
		}
	}
	return false
}

// RecoverStuckDeliveries reclaims non-PT submitting attempts and orphaned grabbed units stuck past 10 minutes.
func (s *Service) RecoverStuckDeliveries(ctx context.Context) int {
	if s.store == nil || s.store.DB == nil {
		return 0
	}
	cutoff := s.now().Add(-10 * time.Minute)
	var stuckAttempts []database.SubscriptionAttempt
	_ = s.store.DB.Where("status = ? AND delivery_method <> ? AND created_at < ?", database.AttemptStatusSubmitting, "pt_upload", cutoff).Find(&stuckAttempts).Error
	recovered := 0
	for i := range stuckAttempts {
		att := &stuckAttempts[i]
		att.Status = database.AttemptStatusFailed
		att.FailureReason = "投递提交阶段超时卡死，已自动释放"
		_ = s.store.Subscriptions.SaveAttempt(s.store.DB, att)
		var uids []uint
		_ = json.Unmarshal([]byte(att.UnitsJSON), &uids)
		s.releaseWantedForImmediateFallback(uids)
		recovered++
	}
	var stuckGrabbed []database.SubscriptionWantedItem
	_ = s.store.DB.Where("status = ? AND updated_at < ?", database.WantedStatusGrabbed, cutoff).Find(&stuckGrabbed).Error
	if len(stuckGrabbed) > 0 {
		ids := make([]uint, 0, len(stuckGrabbed))
		for _, w := range stuckGrabbed {
			ids = append(ids, w.ID)
		}
		s.releaseWantedForImmediateFallback(ids)
		recovered += len(ids)
	}
	return recovered
}

func (s *Service) recomputeStatusNow(sub *database.Subscription, media *database.MediaItem, seasons []database.MediaSeason) {
	wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, true)
	if err != nil {
		return
	}
	_ = s.RecomputeSubscriptionStatus(sub, media, seasons, wanted)
}

func (s *Service) collectEpisodeEvidenceFromParsed(sub *database.Subscription, seasons []database.MediaSeason, parsed matcher.ParsedCandidate, title string) {
	seasonNum := parsed.Season
	if seasonNum <= 0 {
		seasonNum = 1
	}
	maxEp := parsed.MaxEpisodeHint
	for _, ep := range parsed.Episodes {
		if ep > maxEp {
			maxEp = ep
		}
	}
	if maxEp <= 0 {
		return
	}
	_ = s.RecordEpisodeEvidence(sub.ID, seasonNum, maxEp, title, 0)
	if refreshed, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, sub.ID); err == nil {
		sub.EpisodeEvidenceJSON = refreshed.EpisodeEvidenceJSON
	}
}

func (s *Service) collectEpisodeEvidenceFromFiles(sub *database.Subscription, seasons []database.MediaSeason, entries []ShareFileEntry, shareTitle string) {
	maxBySeason := map[int]int{}
	for _, e := range entries {
		if e.IsDir || !isVideoFileName(e.Name) {
			continue
		}
		p := matcher.ParseCandidate(matcher.CandidateInput{Title: e.Path})
		sn := p.Season
		if sn <= 0 {
			sn = 1
		}
		if p.MaxEpisodeHint > maxBySeason[sn] {
			maxBySeason[sn] = p.MaxEpisodeHint
		}
		for _, ep := range p.Episodes {
			if ep > maxBySeason[sn] {
				maxBySeason[sn] = ep
			}
		}
	}
	for sn, maxEp := range maxBySeason {
		_ = s.RecordEpisodeEvidence(sub.ID, sn, maxEp, shareTitle, 0)
	}
	if refreshed, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, sub.ID); err == nil {
		sub.EpisodeEvidenceJSON = refreshed.EpisodeEvidenceJSON
	}
}

func shareFileNamesByIDs(entries []ShareFileEntry, ids []string) []string {
	if len(entries) == 0 || len(ids) == 0 {
		return nil
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			want[id] = true
		}
	}
	seen := make(map[string]bool, len(want))
	names := make([]string, 0, len(want))
	for _, entry := range entries {
		if !want[strings.TrimSpace(entry.ID)] {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	return names
}

func (s *Service) buildPipelineHint(sub *database.Subscription, media *database.MediaItem, units []database.SubscriptionWantedItem) MediaPipelineHint {
	hint := MediaPipelineHint{
		SubscriptionID:     sub.ID,
		MediaType:          media.Kind,
		TMDBID:             media.TMDBID,
		CanonicalTitle:     media.Title,
		OriginalTitle:      media.OriginalTitle,
		Year:               media.Year,
		OrganizerTaskIndex: sub.OrganizerTaskIndex,
		StrmTaskIndexes:    unmarshalIntSlice(sub.StrmTaskIndexesJSON),
		PlaybackStorageID:  strings.TrimSpace(sub.PlaybackStorageID),
		Origin:             "subscription",
	}
	for _, u := range units {
		if sel := decodeSelectionState(u.SelectionStateJSON); sel != nil && sel.UpgradePending {
			hint.OverwriteExisting = true
			break
		}
	}
	if media.Kind == "tv" && len(units) > 0 {
		commonSeason := 0
		consistent := true
		for _, u := range units {
			if u.SeasonNumber <= 0 {
				consistent = false
				break
			}
			if commonSeason == 0 {
				commonSeason = u.SeasonNumber
			} else if u.SeasonNumber != commonSeason {
				consistent = false
				break
			}
		}
		if consistent && commonSeason > 0 {
			sn := commonSeason
			hint.SeasonNumber = &sn
		}
	}
	return hint
}

func (s *Service) pendingWantedItems(subscriptionID uint) ([]database.SubscriptionWantedItem, error) {
	all, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, subscriptionID, true)
	if err != nil {
		return nil, err
	}
	out := make([]database.SubscriptionWantedItem, 0, len(all))
	for _, w := range all {
		switch w.Status {
		case database.WantedStatusWanted, database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles:
			out = append(out, w)
		}
	}
	return out, nil
}

func (s *Service) selectSourcesForSubscription(sub *database.Subscription) []SourceInstanceDescriptor {
	if s.sources == nil {
		return nil
	}
	all := s.sources.ListActiveSources()
	bound := unmarshalStringSlice(sub.SourceIDsJSON)
	if len(bound) == 0 {
		return all
	}
	type rankedSource struct {
		src  SourceInstanceDescriptor
		rank int
		orig int
	}
	ranked := make([]rankedSource, 0, len(all))
	for origIdx, src := range all {
		best := -1
		for idx, b := range bound {
			if strings.EqualFold(b, src.ID) || strings.EqualFold(b, src.Name) || strings.EqualFold(b, src.PluginType) {
				best = idx
				break
			}
		}
		if best >= 0 {
			ranked = append(ranked, rankedSource{src: src, rank: best, orig: origIdx})
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].rank != ranked[j].rank {
			return ranked[i].rank < ranked[j].rank
		}
		return ranked[i].orig < ranked[j].orig
	})
	out := make([]SourceInstanceDescriptor, 0, len(ranked))
	for _, r := range ranked {
		out = append(out, r.src)
	}
	return out
}

// subscriptionSourcePriorityMap resolves explicit left-to-right source priority ranks from
// sub.SourceIDsJSON. When SourceIDsJSON is empty, customOrdered is false and default delivery
// tier priority applies.
func (s *Service) subscriptionSourcePriorityMap(sub *database.Subscription) (map[string]int, int, bool) {
	if sub == nil {
		return nil, -1, false
	}
	bound := unmarshalStringSlice(sub.SourceIDsJSON)
	if len(bound) == 0 {
		return nil, -1, false
	}
	rankMap := make(map[string]int, len(bound)*2+4)
	setMin := func(key string, rank int) {
		k := strings.ToLower(strings.TrimSpace(key))
		if k == "" {
			return
		}
		if cur, ok := rankMap[k]; !ok || rank < cur {
			rankMap[k] = rank
		}
	}
	hexpoolRank := -1
	for idx, raw := range bound {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm == "" {
			continue
		}
		setMin(norm, idx)
		if norm == "hexpool" || norm == "hexpool_rapid" {
			setMin("hexpool", idx)
			setMin("hexpool_rapid", idx)
			if hexpoolRank < 0 || idx < hexpoolRank {
				hexpoolRank = idx
			}
		}
	}
	if s.sources != nil {
		for _, src := range s.sources.ListActiveSources() {
			best := -1
			for idx, b := range bound {
				if strings.EqualFold(b, src.ID) || strings.EqualFold(b, src.Name) || strings.EqualFold(b, src.PluginType) {
					best = idx
					break
				}
			}
			if best >= 0 {
				setMin(src.ID, best)
				setMin(src.Name, best)
			}
		}
	}
	return rankMap, hexpoolRank, true
}

func resolveCandidateSourceRank(cand database.ResourceCandidate, rankMap map[string]int) (int, bool) {
	if len(rankMap) == 0 {
		return 0, true
	}
	srcID := strings.ToLower(strings.TrimSpace(cand.SourceInstanceID))
	kind := strings.ToLower(strings.TrimSpace(cand.SourceKind))
	if srcID == "hexpool" || kind == "hexpool_rapid" || kind == "hexpool" {
		if r, ok := rankMap["hexpool"]; ok {
			return r, true
		}
		if r, ok := rankMap["hexpool_rapid"]; ok {
			return r, true
		}
		return 0, false
	}
	if srcID != "" {
		if r, ok := rankMap[srcID]; ok {
			return r, true
		}
	}
	if prov := strings.ToLower(strings.TrimSpace(cand.Provider)); prov != "" {
		if r, ok := rankMap[prov]; ok {
			return r, true
		}
	}
	return 0, false
}

func (s *Service) listCandidatesForMedia(media *database.MediaItem, seasons []database.MediaSeason, limit int) ([]database.ResourceCandidate, error) {
	if s.store == nil || s.store.Subscriptions == nil {
		return nil, nil
	}
	if media == nil {
		return s.store.Subscriptions.ListRecentCandidates(s.store.DB, limit)
	}
	titles := make([]string, 0, 8+len(seasons))
	seen := map[string]struct{}{}
	addTitle := func(t string) {
		t = strings.TrimSpace(t)
		if t == "" {
			return
		}
		key := strings.ToLower(t)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		titles = append(titles, t)
	}
	addTitle(media.Title)
	addTitle(media.OriginalTitle)
	for _, a := range unmarshalStringSlice(media.AliasesJSON) {
		addTitle(a)
	}
	for _, sc := range seasons {
		addTitle(sc.Name)
	}
	return s.store.Subscriptions.ListCandidatesForMedia(s.store.DB, database.MediaCandidateFilter{
		TMDBID:   media.TMDBID,
		IMDbID:   media.IMDbID,
		DoubanID: media.DoubanID,
		Titles:   titles,
		Now:      s.now(),
	}, limit)
}

func (s *Service) hexpoolAllowedForSubscription(sub *database.Subscription) bool {
	if sub == nil {
		return true
	}
	bound := unmarshalStringSlice(sub.SourceIDsJSON)
	if len(bound) == 0 {
		return true
	}
	return sliceContainsFold(bound, "hexpool") || sliceContainsFold(bound, "hexpool_rapid")
}

// filterCandidatesForSubscription restricts candidates to sources bound in sub.SourceIDsJSON
// when explicit source bindings are configured (including HexPool when explicitly included/excluded).
func (s *Service) filterCandidatesForSubscription(sub *database.Subscription, candidates []database.ResourceCandidate) []database.ResourceCandidate {
	if sub == nil || len(candidates) == 0 {
		return candidates
	}
	bound := unmarshalStringSlice(sub.SourceIDsJSON)
	if len(bound) == 0 {
		return candidates
	}
	allowHexPool := s.hexpoolAllowedForSubscription(sub)
	allowedIDs := make(map[string]struct{}, len(bound)+4)
	for _, b := range bound {
		if norm := strings.ToLower(strings.TrimSpace(b)); norm != "" {
			allowedIDs[norm] = struct{}{}
		}
	}
	if s.sources != nil {
		for _, src := range s.selectSourcesForSubscription(sub) {
			if norm := strings.ToLower(strings.TrimSpace(src.ID)); norm != "" {
				allowedIDs[norm] = struct{}{}
			}
		}
	}
	out := make([]database.ResourceCandidate, 0, len(candidates))
	for _, cand := range candidates {
		srcID := strings.ToLower(strings.TrimSpace(cand.SourceInstanceID))
		if srcID == "hexpool" || strings.EqualFold(strings.TrimSpace(cand.SourceKind), "hexpool_rapid") {
			if allowHexPool {
				out = append(out, cand)
			}
			continue
		}
		if srcID != "" {
			if _, ok := allowedIDs[srcID]; ok {
				out = append(out, cand)
			}
			continue
		}
		if prov := strings.ToLower(strings.TrimSpace(cand.Provider)); prov != "" {
			if _, ok := allowedIDs[prov]; ok {
				out = append(out, cand)
			}
		}
	}
	return out
}

func (s *Service) effectiveDeliveryOrder(sub *database.Subscription) []string {
	order := unmarshalStringSlice(sub.DeliveryOrderJSON)
	if len(order) == 0 {
		return s.defaultDeliveryOrder()
	}
	return order
}

func deliveryOrderIndex(order []string, target string) int {
	for i, step := range order {
		if strings.EqualFold(strings.TrimSpace(step), target) {
			return i
		}
	}
	return -1
}

// preHexPoolPublicOrder returns non-pinned delivery channels that appear strictly before hexpool_rapid.
func preHexPoolPublicOrder(order []string, hpRank int) []string {
	if hpRank <= 0 || hpRank > len(order) {
		return nil
	}
	out := make([]string, 0, hpRank)
	for _, step := range order[:hpRank] {
		norm := strings.ToLower(strings.TrimSpace(step))
		if norm == "" || norm == "pinned_share" {
			continue
		}
		out = append(out, norm)
	}
	return out
}

func (s *Service) searchHexPoolIntoPool(ctx context.Context, media *database.MediaItem, report *SearchDispatchReport) bool {
	if s.delivery == nil {
		return false
	}
	hp, ok := s.delivery.(HexPoolDeliveryBackend)
	if !ok {
		return false
	}
	hpItems, hpErr := hp.SearchHexPool(ctx, media.TMDBID, media.Kind, media.Title)
	if hpErr != nil {
		if report != nil {
			report.Warnings = append(report.Warnings, fmt.Sprintf("HexPool 索引检索异常: %v", hpErr))
		}
		return true
	}
	if len(hpItems) > 0 {
		if report != nil {
			report.QueriedSources++
			report.FetchedItems += len(hpItems)
		}
		_, _ = s.IngestSourceItems(ctx, "hexpool", hpItems, false)
	}
	return true
}

func (s *Service) resolveTargetStorageID(sub *database.Subscription) string {
	if id := strings.TrimSpace(sub.TargetStorageID); id != "" {
		return id
	}
	return s.defaultStorageID()
}

func (s *Service) isDryRun() bool {
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Subscription.DryRun
	}
	return false
}

func (s *Service) shareAutoRelinkEnabled() bool {
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Subscription.ShareAutoRelink
	}
	return true
}

// providerSupportsMutableShareLink reports whether a cloud provider's share link dynamically
// reflects new files added to the shared folder without regenerating a new link.
// 115 share links are static snapshots (new episodes require a brand new share link), so 115
// returns false while providers like Quark / Alipan / Baidu / 123Pan / Cloud189 return true.
func providerSupportsMutableShareLink(provider string) bool {
	norm := strings.ToLower(strings.TrimSpace(provider))
	if norm == "" || norm == "115" {
		return false
	}
	return true
}

// rememberGrabbedMutableShare records a successfully transferred TV share link on providers
// that support dynamic folder updates, so future episode checks inspect this link first.
func (s *Service) rememberGrabbedMutableShare(sub *database.Subscription, media *database.MediaItem, provider, shareURL, receiveCode string) {
	if sub == nil || media == nil || media.Kind != "tv" {
		return
	}
	u := strings.TrimSpace(shareURL)
	if u == "" {
		return
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		prov = inferProviderFromURL(u)
	}
	if !providerSupportsMutableShareLink(prov) {
		return
	}
	rc := strings.TrimSpace(receiveCode)
	existing := unmarshalPinnedShares(sub.PinnedSharesJSON)
	nowStr := s.now().Format(time.RFC3339)
	next := make([]PinnedShare, 0, len(existing)+1)
	next = append(next, PinnedShare{
		URL:           u,
		ReceiveCode:   rc,
		Provider:      prov,
		Status:        "active",
		LastCheckedAt: nowStr,
	})
	const maxRememberedShares = 5
	for _, sh := range existing {
		if strings.EqualFold(strings.TrimSpace(sh.URL), u) {
			continue
		}
		if sh.Status == "expired" || sh.Status == "banned" {
			continue
		}
		next = append(next, sh)
		if len(next) >= maxRememberedShares {
			break
		}
	}
	sub.PinnedSharesJSON = mustMarshalJSON(next, "[]")
	if s.store != nil && s.store.Subscriptions != nil {
		_ = s.store.Subscriptions.SaveSubscription(s.store.DB, sub)
	}
}

func resolveDeliveryMethodForCandidate(
	cand database.ResourceCandidate,
	order []string,
	storageProvider string,
	delivery DeliveryBackend,
	storageID string,
	hasDownloader bool,
	allowPaidLazyUnlock bool,
) (string, int) {
	isPaidLazy := candidateRequiresPaidUnlock(cand)
	if isPaidLazy && !allowPaidLazyUnlock {
		return "", 999
	}
	hpRank := deliveryOrderIndex(order, "hexpool_rapid")
	for rank, step := range order {
		switch strings.ToLower(strings.TrimSpace(step)) {
		case "hexpool_rapid":
			if (cand.SourceKind != "hexpool_rapid" && cand.SourceKind != "hexpool") || strings.TrimSpace(cand.SHA1) == "" {
				continue
			}
			if delivery != nil {
				if _, ok := delivery.(HexPoolDeliveryBackend); !ok {
					continue
				}
			}
			if storageProvider != "" && cand.Provider != "" && !strings.EqualFold(storageProvider, cand.Provider) {
				continue
			}
			return "hexpool_rapid", rank * 2
		case "cloud_share":
			if cand.SourceKind != "cloud_share" || (strings.TrimSpace(cand.DownloadURL) == "" && !candidateCanLazyUnlock(cand)) {
				continue
			}
			if delivery != nil && storageID != "" && !delivery.SupportsShareTransfer(storageID) {
				continue
			}
			if storageProvider != "" && cand.Provider != "" && !strings.EqualFold(storageProvider, cand.Provider) {
				continue
			}
			if isPaidLazy {
				// Paid lazy-unlock shares (e.g. Dian115 points) rank behind free shares and
				// behind hexpool_rapid when HexPool follows cloud_share, staying ahead of offline/PT.
				if hpRank > rank {
					return "cloud_share", hpRank*2 + 1
				}
				return "cloud_share", rank*2 + 1
			}
			return "cloud_share", rank * 2
		case "cloud_offline":
			isOfflineKind := cand.SourceKind == "magnet" || cand.SourceKind == "ed2k" || strings.TrimSpace(cand.ED2K) != ""
			if !isOfflineKind || (strings.TrimSpace(cand.DownloadURL) == "" && strings.TrimSpace(cand.ED2K) == "" && !candidateCanLazyUnlock(cand)) {
				continue
			}
			if delivery != nil && storageID != "" && !delivery.SupportsOfflineDownload(storageID) {
				continue
			}
			if isPaidLazy {
				return "cloud_offline", rank*2 + 1
			}
			return "cloud_offline", rank * 2
		case "pt_upload":
			if !hasDownloader {
				continue
			}
			if cand.SourceKind != "torrent" && cand.SourceKind != "magnet" {
				continue
			}
			if strings.TrimSpace(cand.DownloadURL) == "" {
				continue
			}
			return "pt_upload", rank * 2
		}
	}
	return "", 999
}

func parseAirYear(airDate string) int {
	airDate = strings.TrimSpace(airDate)
	if len(airDate) < 4 {
		return 0
	}
	y, err := strconv.Atoi(airDate[:4])
	if err != nil || y < 1900 || y > 2100 {
		return 0
	}
	return y
}

func matchCandidateToPendingUnits(
	kind string,
	cand database.ResourceCandidate,
	parsed matcher.ParsedCandidate,
	idMatch matcher.IdentityMatch,
	seasons []database.MediaSeason,
	pending []database.SubscriptionWantedItem,
) []database.SubscriptionWantedItem {
	if kind == "movie" {
		return pending
	}
	candSeason := parsed.Season
	if candSeason == 0 && idMatch.MatchedBy == "alias_season_name" && idMatch.Season > 0 {
		candSeason = idMatch.Season
	}

	seasonAirYear := map[int]int{}
	for _, ms := range seasons {
		if y := parseAirYear(ms.AirDate); y > 0 && seasonAirYear[ms.SeasonNumber] == 0 {
			seasonAirYear[ms.SeasonNumber] = y
		}
	}
	for _, w := range pending {
		if y := parseAirYear(w.AirDate); y > 0 && seasonAirYear[w.SeasonNumber] == 0 {
			seasonAirYear[w.SeasonNumber] = y
		}
	}
	s1Year := seasonAirYear[1]
	isCloudShare := strings.EqualFold(strings.TrimSpace(cand.SourceKind), "cloud_share")

	var out []database.SubscriptionWantedItem
	for _, w := range pending {
		if candSeason > 0 && w.SeasonNumber != candSeason {
			continue
		}
		if candSeason == 0 {
			targetYear := seasonAirYear[w.SeasonNumber]
			// A release dated strictly before the target season aired (allowing 1-year pre-air tolerance)
			// cannot contain that later season (e.g., 2021 S01 BDRemux must never match 2026 S03).
			if parsed.Year > 0 && targetYear > 0 && parsed.Year < targetYear-1 {
				continue
			}
			// Unmarked non-cloud-share releases default to Season 1 in PT/scene naming;
			// only allow matching Season > 1 when the release year explicitly aligns with that later season
			// and is strictly newer than Season 1's air year.
			if w.SeasonNumber > 1 && !isCloudShare {
				yearDiff := parsed.Year - targetYear
				if yearDiff < 0 {
					yearDiff = -yearDiff
				}
				explicitLaterSeasonYear := parsed.Year > 0 && targetYear > 0 && yearDiff <= 1 && (s1Year == 0 || parsed.Year > s1Year)
				if !explicitLaterSeasonYear {
					continue
				}
			}
		}
		if len(parsed.Episodes) > 0 {
			if sliceContainsInt(parsed.Episodes, w.EpisodeNumber) {
				out = append(out, w)
			}
			continue
		}
		// Season pack or whole-series cloud share (no explicit episode restriction): covers pending episodes in matching season.
		if parsed.IsSeasonPack || candSeason == w.SeasonNumber || candSeason == 0 {
			out = append(out, w)
		}
	}
	return out
}

func matchShareFilesToWanted(media *database.MediaItem, entries []ShareFileEntry, pending []database.SubscriptionWantedItem) ([]string, []database.SubscriptionWantedItem) {
	if media.Kind == "movie" {
		// Pick largest video file(s) in the share for movie transfer.
		var best *ShareFileEntry
		for i := range entries {
			e := &entries[i]
			if e.IsDir || !isVideoFileName(e.Name) {
				continue
			}
			if best == nil || e.Size > best.Size {
				best = e
			}
		}
		if best != nil {
			return []string{best.ID}, pending
		}
		return nil, nil
	}

	pendingMap := make(map[[2]int]database.SubscriptionWantedItem, len(pending))
	singleSeason := 0
	seasonsSeen := map[int]struct{}{}
	for _, w := range pending {
		pendingMap[[2]int{w.SeasonNumber, w.EpisodeNumber}] = w
		seasonsSeen[w.SeasonNumber] = struct{}{}
		singleSeason = w.SeasonNumber
	}
	if len(seasonsSeen) != 1 {
		singleSeason = 0
	}

	fileIDSet := map[string]struct{}{}
	matchedUnitSet := map[uint]database.SubscriptionWantedItem{}
	var fileIDs []string

	for _, e := range entries {
		if e.IsDir || !isVideoFileName(e.Name) {
			continue
		}
		p := matcher.ParseCandidate(matcher.CandidateInput{Title: e.Path})
		sn := p.Season
		if sn <= 0 {
			if singleSeason > 0 {
				sn = singleSeason
			} else {
				sn = 1
			}
		}
		for _, ep := range p.Episodes {
			if w, ok := pendingMap[[2]int{sn, ep}]; ok {
				if _, dup := fileIDSet[e.ID]; !dup {
					fileIDSet[e.ID] = struct{}{}
					fileIDs = append(fileIDs, e.ID)
				}
				matchedUnitSet[w.ID] = w
			}
		}
	}

	units := make([]database.SubscriptionWantedItem, 0, len(matchedUnitSet))
	for _, u := range matchedUnitSet {
		units = append(units, u)
	}
	sort.Slice(units, func(i, j int) bool {
		if units[i].SeasonNumber != units[j].SeasonNumber {
			return units[i].SeasonNumber < units[j].SeasonNumber
		}
		return units[i].EpisodeNumber < units[j].EpisodeNumber
	})
	return fileIDs, units
}

func decodeOrParseCandidate(cand database.ResourceCandidate, in matcher.CandidateInput) matcher.ParsedCandidate {
	if cand.ParseVersion == candidateParseVersion && strings.TrimSpace(cand.ParsedJSON) != "" && cand.ParsedJSON != "{}" {
		var p matcher.ParsedCandidate
		if err := json.Unmarshal([]byte(cand.ParsedJSON), &p); err == nil && (p.Resolution != "" || p.Season > 0 || len(p.Episodes) > 0 || p.SourceTier != "") {
			return p
		}
	}
	return matcher.ParseCandidate(in)
}

func buildSearchQueries(media *database.MediaItem, pending []database.SubscriptionWantedItem) []string {
	queries := make([]string, 0, 3)
	add := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		for _, ex := range queries {
			if strings.EqualFold(ex, q) {
				return
			}
		}
		queries = append(queries, q)
	}
	add(media.Title)
	if media.OriginalTitle != "" && !strings.EqualFold(media.OriginalTitle, media.Title) {
		add(media.OriginalTitle)
	}
	if media.Kind == "tv" && len(pending) == 1 && pending[0].SeasonNumber > 0 && pending[0].EpisodeNumber > 0 {
		add(fmt.Sprintf("%s S%02dE%02d", media.Title, pending[0].SeasonNumber, pending[0].EpisodeNumber))
	}
	return queries
}

func isVideoFileName(name string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	_, ok := videoFileExts[ext]
	return ok
}

func inferProviderFromURL(rawURL string) string {
	u := strings.ToLower(strings.TrimSpace(rawURL))
	switch {
	case strings.HasPrefix(u, "magnet:?"):
		return "magnet"
	case strings.HasPrefix(u, "ed2k://"):
		return "ed2k"
	case strings.Contains(u, "115.com/s/") || strings.Contains(u, "115cdn.com/s/") || strings.Contains(u, "anxia.com/s/"):
		return "115"
	case strings.Contains(u, "pan.quark.cn/s/"):
		return "quark"
	case strings.Contains(u, "123pan.com/s/") || strings.Contains(u, "123pan.cn/s/") || strings.Contains(u, "123684.com/s/") || strings.Contains(u, "123865.com/s/"):
		return "123"
	case strings.Contains(u, "alipan.com/s/") || strings.Contains(u, "aliyundrive.com/s/"):
		return "aliyun"
	case strings.Contains(u, "pan.baidu.com/s/"):
		return "baidu"
	default:
		return ""
	}
}

func hasSourceCap(caps []vfsplugin.Capability, target vfsplugin.Capability) bool {
	if len(caps) == 0 {
		return true
	}
	for _, c := range caps {
		if c == target {
			return true
		}
	}
	return false
}

func wantedIDs(items []database.SubscriptionWantedItem) []uint {
	out := make([]uint, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func appendUniqueString(list []string, val string) []string {
	if val == "" {
		return list
	}
	for _, ex := range list {
		if ex == val {
			return list
		}
	}
	return append(list, val)
}

func nonEmptySlice(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []string{strings.TrimSpace(s)}
}

func hashShort(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(raw)))
	return hex.EncodeToString(sum[:])[:16]
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func isPTSourceDescriptor(src SourceInstanceDescriptor) bool {
	pt := strings.ToLower(strings.TrimSpace(src.PluginType))
	if pt == "pt" {
		return true
	}
	if pt == "anime" {
		return false
	}
	for _, c := range src.Capabilities {
		if c == vfsplugin.CapSourceTorrent {
			return true
		}
	}
	return false
}

func (s *Service) ptSearchMode() string {
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Subscription.EffectivePTSearchMode()
	}
	return "initial_then_rss"
}

func (s *Service) ptFallback24hEnabled() bool {
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Subscription.PTFallback24hEnabled
	}
	return false
}

func (s *Service) ptVerifyRSSMetadata() bool {
	if cfg := s.currentConfig(); cfg != nil {
		return cfg.Subscription.EffectivePTVerifyRSSMetadata()
	}
	return true
}

// shouldQueryPTSources governs whether active PT site searches are permitted in this tick:
//   - manual force=true -> always allowed
//   - always_active -> always allowed
//   - rss_only -> never queried automatically (relies on passive RSS + manual search)
//   - initial_then_rss (default) -> allowed once for any due unit with SearchAttempts == 0;
//     thereafter relies on passive RSS unless pt_fallback_24h_enabled is enabled and a wanted unit
//     has gone >= 24h without resolution.
func (s *Service) shouldQueryPTSources(force bool, pending []database.SubscriptionWantedItem, now time.Time) (bool, string) {
	if force {
		return true, "manual"
	}
	switch s.ptSearchMode() {
	case "always_active":
		return true, "always_active"
	case "rss_only":
		return false, "rss_only"
	default: // "initial_then_rss"
		for _, w := range pending {
			if w.NextSearchAt != nil && w.NextSearchAt.After(now) {
				continue
			}
			if w.SearchAttempts == 0 {
				return true, "initial"
			}
		}
		if s.ptFallback24hEnabled() {
			for _, w := range pending {
				if w.Status != database.WantedStatusWanted {
					// Smart-waiting units waking on wait_until should only re-evaluate the local pool.
					continue
				}
				if w.SearchAttempts > 0 && w.NextSearchAt != nil && !w.NextSearchAt.After(now) {
					return true, "fallback_24h"
				}
			}
		}
		return false, "rss_only_after_initial"
	}
}

type sourceSearchBatchResult struct {
	src      SourceInstanceDescriptor
	items    []vfsplugin.SourceItem
	warnings []string
}

// fetchSourceWithDedup executes active search against one source (serially within that source so
// per-site rate limits and IMDb->title fallback semantics are strictly preserved) without touching
// SQLite or mutating shared report state, making it safe for cross-source fan-out.
func (s *Service) fetchSourceWithDedup(
	ctx context.Context,
	src SourceInstanceDescriptor,
	media *database.MediaItem,
	pending []database.SubscriptionWantedItem,
	queries []string,
) sourceSearchBatchResult {
	out := sourceSearchBatchResult{src: src}

	season := 0
	if media.Kind == "tv" && len(pending) > 0 {
		season = pending[0].SeasonNumber
	}

	// TMDB-indexed sources (like dian115) ignore title aliases; query once per distinct pending season
	// so we never hammer the site with duplicate alias requests.
	if strings.EqualFold(strings.TrimSpace(src.PluginType), "dian115") {
		if media.TMDBID <= 0 {
			return out
		}
		targetSeasons := []int{0}
		if media.Kind == "tv" {
			seenS := make(map[int]struct{})
			targetSeasons = nil
			for _, u := range pending {
				sn := u.SeasonNumber
				if sn <= 0 {
					sn = 1
				}
				if _, dup := seenS[sn]; !dup {
					seenS[sn] = struct{}{}
					targetSeasons = append(targetSeasons, sn)
				}
			}
			if len(targetSeasons) == 0 {
				targetSeasons = []int{1}
			}
		}
		primaryQuery := media.Title
		if len(queries) > 0 && strings.TrimSpace(queries[0]) != "" {
			primaryQuery = queries[0]
		}
		for _, sn := range targetSeasons {
			req := vfsplugin.SourceSearchRequest{
				Query:    primaryQuery,
				TMDBID:   media.TMDBID,
				IMDbID:   media.IMDbID,
				DoubanID: media.DoubanID,
				Kind:     media.Kind,
				Year:     media.Year,
				Season:   sn,
				Limit:    60,
			}
			res, sErr := s.sources.SearchSource(ctx, src.ID, req)
			if sErr != nil {
				out.warnings = append(out.warnings, fmt.Sprintf("源 %s TMDB(%d) 查询失败: %v", src.Name, media.TMDBID, sErr))
				continue
			}
			if res != nil {
				out.warnings = append(out.warnings, res.Warnings...)
				out.items = append(out.items, res.Items...)
			}
		}
		return out
	}

	hasExactID := strings.TrimSpace(media.IMDbID) != "" || strings.TrimSpace(media.DoubanID) != ""
	if isPTSourceDescriptor(src) && hasExactID {
		primaryQuery := ""
		if len(queries) > 0 {
			primaryQuery = queries[0]
		}
		req := vfsplugin.SourceSearchRequest{
			Query:    primaryQuery,
			TMDBID:   media.TMDBID,
			IMDbID:   media.IMDbID,
			DoubanID: media.DoubanID,
			Kind:     media.Kind,
			Year:     media.Year,
			Season:   season,
			Limit:    40,
		}
		res, sErr := s.sources.SearchSource(ctx, src.ID, req)
		if sErr != nil {
			out.warnings = append(out.warnings, fmt.Sprintf("源 %s 精确搜索(%s)失败: %v", src.Name, firstNonEmpty(media.IMDbID, media.DoubanID), sErr))
			return out
		}
		if res != nil && len(res.Items) > 0 {
			out.items = append(out.items, res.Items...)
			return out
		}
		// Exact ID returned 0 items -> fall back to title queries (without IMDb/Douban ID).
		for _, q := range queries {
			fallbackReq := vfsplugin.SourceSearchRequest{
				Query:  q,
				TMDBID: media.TMDBID,
				Kind:   media.Kind,
				Year:   media.Year,
				Season: season,
				Limit:  40,
			}
			fRes, fErr := s.sources.SearchSource(ctx, src.ID, fallbackReq)
			if fErr != nil {
				out.warnings = append(out.warnings, fmt.Sprintf("源 %s 标题降级搜索(%s)失败: %v", src.Name, q, fErr))
				continue
			}
			if fRes == nil || len(fRes.Items) == 0 {
				continue
			}
			out.items = append(out.items, fRes.Items...)
			break
		}
		return out
	}

	for _, q := range queries {
		req := vfsplugin.SourceSearchRequest{
			Query:    q,
			TMDBID:   media.TMDBID,
			IMDbID:   media.IMDbID,
			DoubanID: media.DoubanID,
			Kind:     media.Kind,
			Year:     media.Year,
			Season:   season,
			Limit:    40,
		}
		res, sErr := s.sources.SearchSource(ctx, src.ID, req)
		if sErr != nil {
			out.warnings = append(out.warnings, fmt.Sprintf("源 %s 搜索(%s)失败: %v", src.Name, q, sErr))
			continue
		}
		if res == nil || len(res.Items) == 0 {
			continue
		}
		out.items = append(out.items, res.Items...)
	}
	return out
}

func needsRuleDetailHydration(cand database.ResourceCandidate, spec matcher.RuleSetSpec, verdict matcher.RuleVerdict) bool {
	if cand.SourceKind != "torrent" {
		return false
	}
	if !verdict.Accepted {
		if verdict.RejectReason == "not_free_promo" && cand.DownloadFactor == nil {
			return true
		}
		if verdict.RejectReason == "seeders_below_min" && cand.Seeders == nil {
			return true
		}
		return false
	}
	if spec.ExcludeHR && cand.HitAndRun == nil {
		return true
	}
	if spec.FreeOnly && cand.DownloadFactor == nil {
		return true
	}
	if spec.MinSeeders > 0 && cand.Seeders == nil {
		return true
	}
	return false
}

// hydrateTorrentCandidateMetadata calls GetSourceDetail for one matched RSS candidate
// and persists the verified Free/H&R/seeders metadata back to resource_candidates so future ticks reuse it.
func (s *Service) hydrateTorrentCandidateMetadata(ctx context.Context, cand *database.ResourceCandidate) (bool, error) {
	if cand == nil || cand.SourceKind != "torrent" || strings.TrimSpace(cand.SourceInstanceID) == "" {
		return false, nil
	}
	if strings.TrimSpace(cand.DetailURL) == "" && strings.TrimSpace(cand.ExternalID) == "" {
		return false, nil
	}
	detailCatalog, ok := s.sources.(SourceDetailCatalog)
	if !ok || detailCatalog == nil {
		return false, nil
	}
	detail, err := detailCatalog.GetSourceDetail(ctx, cand.SourceInstanceID, vfsplugin.SourceDetailRequest{
		ExternalID: cand.ExternalID,
		DetailURL:  cand.DetailURL,
	})
	if err != nil || detail == nil {
		return false, err
	}
	changed := false
	if detail.DownloadFactor != nil {
		v := *detail.DownloadFactor
		cand.DownloadFactor = &v
		changed = true
	}
	if detail.HitAndRun != nil {
		v := *detail.HitAndRun
		cand.HitAndRun = &v
		changed = true
	}
	if detail.Seeders != nil {
		v := *detail.Seeders
		cand.Seeders = &v
		changed = true
	}
	if detail.Leechers != nil {
		v := *detail.Leechers
		cand.Leechers = &v
		changed = true
	}
	if cand.IMDbID == "" && strings.TrimSpace(detail.IMDbID) != "" {
		cand.IMDbID = strings.TrimSpace(detail.IMDbID)
		changed = true
	}
	if cand.DoubanID == "" && strings.TrimSpace(detail.DoubanID) != "" {
		cand.DoubanID = strings.TrimSpace(detail.DoubanID)
		changed = true
	}
	if changed && s.store != nil && s.store.Subscriptions != nil && cand.ID > 0 {
		_, _ = s.store.Subscriptions.UpsertCandidate(s.store.DB, cand)
	}
	return changed, nil
}

func candidateCanLazyUnlock(cand database.ResourceCandidate) bool {
	return cand.RequiresUnlock &&
		strings.TrimSpace(cand.SourceInstanceID) != "" &&
		strings.TrimSpace(cand.ExternalID) != ""
}

func candidateEffectiveUnlockCost(cand database.ResourceCandidate) int {
	if !cand.RequiresUnlock || strings.TrimSpace(cand.DownloadURL) != "" {
		return 0
	}
	if cand.UnlockCost < 0 {
		return 0
	}
	return cand.UnlockCost
}

func candidateRequiresPaidUnlock(cand database.ResourceCandidate) bool {
	return candidateEffectiveUnlockCost(cand) > 0
}

// resolveLazyCandidatePayload unlocks a locked cloud share / offline candidate on demand via
// FetchSourcePayload (with AllowPaidUnlock=false so the source plugin enforces its auto-unlock
// toggle and point-budget guardrails) and persists the resolved URL back to resource_candidates.
func (s *Service) resolveLazyCandidatePayload(ctx context.Context, sub *database.Subscription, cand *database.ResourceCandidate) error {
	if cand == nil || !candidateCanLazyUnlock(*cand) {
		return nil
	}
	if s.sources == nil {
		return fmt.Errorf("资源源服务未初始化，无法按需解锁候选")
	}
	callCtx, cancel := context.WithTimeout(ctx, defaultSourceGrabTimeout)
	defer cancel()

	payload, err := s.sources.FetchSourcePayload(callCtx, cand.SourceInstanceID, vfsplugin.SourcePayloadRequest{
		ExternalID:      cand.ExternalID,
		DownloadURL:     cand.DownloadURL,
		AllowPaidUnlock: false,
	})
	if err != nil {
		if sub != nil && s.store != nil && s.store.Subscriptions != nil {
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "lazy_unlock_skipped",
				DedupeKey:      fmt.Sprintf("lazy_unlock:%d:%s", sub.ID, cand.Fingerprint),
				Summary:        fmt.Sprintf("跳过待解锁候选（%s）: %v", cand.Title, err),
			})
		}
		return err
	}
	if payload == nil {
		return fmt.Errorf("资源源返回了空的解锁结果")
	}

	resolvedURL := strings.TrimSpace(payload.URL)
	if resolvedURL == "" {
		resolvedURL = strings.TrimSpace(payload.Magnet)
	}
	if resolvedURL == "" {
		return fmt.Errorf("资源源解锁成功但未返回有效链接")
	}

	cand.DownloadURL = resolvedURL
	if rc := strings.TrimSpace(payload.ReceiveCode); rc != "" {
		cand.ReceiveCode = rc
	}
	if strings.HasPrefix(strings.ToLower(resolvedURL), "ed2k://") {
		cand.ED2K = resolvedURL
	}
	cand.RequiresUnlock = false
	cand.UnlockCost = 0

	if s.store != nil && s.store.Subscriptions != nil {
		if cand.ID > 0 {
			_, _ = s.store.Subscriptions.UpsertCandidate(s.store.DB, cand)
		}
		if sub != nil {
			costDesc := "0 积分（免费/已解锁缓存）"
			if payload.CostPoints > 0 {
				costDesc = fmt.Sprintf("消耗 %d 积分", payload.CostPoints)
			}
			_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
				SubscriptionID: sub.ID,
				EventType:      "lazy_unlock_succeeded",
				Summary:        fmt.Sprintf("已按需解锁候选（%s）: %s", costDesc, cand.Title),
			})
		}
	}
	return nil
}
