package subscription

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
	"gorm.io/gorm"
)

type ConfigProvider func() *gcfg.Config

// PathMappingPersister persists an automatically learned downloader->Hexgate path mapping.
type PathMappingPersister func(downloaderID, remotePrefix, localPrefix string) error

// Service orchestrates media convergence, gap reconciliation, rule sets, smart memory,
// candidate ingestion, active/passive scheduling, and Cloud-First delivery.
type Service struct {
	store                *database.Store
	meta                 MetadataProvider
	cfgGetter            ConfigProvider
	sources              SourceCatalog
	downloaders          DownloaderCatalog
	delivery             DeliveryBackend
	nowFn                func() time.Time
	pathMappingPersister PathMappingPersister
	mountRootsProvider   func() []string
	learnedMappingsMu    sync.RWMutex
	learnedPathMappings  []gcfg.DownloaderPathMapping
}

func NewService(store *database.Store, meta MetadataProvider, cfgGetter ConfigProvider) *Service {
	return &Service{
		store:     store,
		meta:      meta,
		cfgGetter: cfgGetter,
		nowFn:     func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) SetSourceCatalog(catalog SourceCatalog) {
	s.sources = catalog
}

func (s *Service) SetDeliveryBackend(backend DeliveryBackend) {
	s.delivery = backend
}

func (s *Service) SetDownloaderCatalog(catalog DownloaderCatalog) {
	s.downloaders = catalog
}

func (s *Service) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

func (s *Service) SetPathMappingPersister(fn PathMappingPersister) {
	s.pathMappingPersister = fn
}

func (s *Service) SetMountRootsProvider(fn func() []string) {
	s.mountRootsProvider = fn
}

func (s *Service) now() time.Time {
	return s.nowFn().UTC()
}

func (s *Service) currentConfig() *gcfg.Config {
	if s.cfgGetter != nil {
		return s.cfgGetter()
	}
	return nil
}

func (s *Service) movieGraceDays() int {
	if cfg := s.currentConfig(); cfg != nil && cfg.Subscription.MovieReleaseGraceDays > 0 {
		return cfg.Subscription.MovieReleaseGraceDays
	}
	return defaultMovieGraceDays
}

// ResolveDefaultStorageID resolves the canonical default cloud storage identifier
// (either an enabled storage plugin instance or a logical main 115 account).
func ResolveDefaultStorageID(cfg *gcfg.Config) string {
	if cfg == nil {
		return ""
	}
	if id := strings.TrimSpace(cfg.Subscription.DefaultStorageID); id != "" {
		for _, inst := range cfg.Plugins.Instances {
			if !inst.Enabled || inst.NormalizedCategory() != "storage" {
				continue
			}
			instID := strings.TrimSpace(inst.ID)
			instName := strings.TrimSpace(inst.Name)
			if strings.EqualFold(instID, id) || strings.EqualFold(instName, id) {
				if instID != "" {
					return instID
				}
				return instName
			}
		}
		if acc := cfg.FindLogicalMain115Account(id); acc != nil && strings.TrimSpace(acc.Name) != "" {
			return strings.TrimSpace(acc.Name)
		}
		return id
	}
	for _, inst := range cfg.Plugins.Instances {
		if !inst.Enabled || inst.NormalizedCategory() != "storage" {
			continue
		}
		if id := strings.TrimSpace(inst.ID); id != "" {
			return id
		}
		if name := strings.TrimSpace(inst.Name); name != "" {
			return name
		}
	}
	if accounts := cfg.LogicalMain115Accounts(); len(accounts) > 0 {
		if name := strings.TrimSpace(accounts[0].Name); name != "" {
			return name
		}
	}
	for _, mc := range cfg.Cookies.MainCookies {
		if mc.Enabled && strings.TrimSpace(mc.Name) != "" {
			return strings.TrimSpace(mc.Name)
		}
	}
	return ""
}

func (s *Service) defaultStorageID() string {
	return ResolveDefaultStorageID(s.currentConfig())
}

// AvailableSubscriptionSources returns all enabled subscription source options
// (external source plugins plus HexPool rapid pool when configured and enabled).
func (s *Service) AvailableSubscriptionSources() []PrepareSourceOption {
	out := make([]PrepareSourceOption, 0)
	seen := make(map[string]struct{})
	if s.sources != nil {
		for _, src := range s.sources.ListActiveSources() {
			id := strings.TrimSpace(src.ID)
			if id == "" {
				continue
			}
			key := strings.ToLower(id)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			name := strings.TrimSpace(src.Name)
			if name == "" {
				name = id
			}
			caps := make([]string, 0, len(src.Capabilities))
			for _, cap := range src.Capabilities {
				if c := strings.TrimSpace(string(cap)); c != "" {
					caps = append(caps, c)
				}
			}
			out = append(out, PrepareSourceOption{
				ID:           id,
				Name:         name,
				PluginType:   strings.ToLower(strings.TrimSpace(src.PluginType)),
				Capabilities: caps,
			})
		}
	}
	if cfg := s.currentConfig(); cfg != nil && cfg.HexPool.Enabled &&
		strings.TrimSpace(cfg.HexPool.PoolURL) != "" &&
		strings.TrimSpace(cfg.HexPool.NodeToken) != "" {
		if _, dup := seen["hexpool"]; !dup {
			out = append(out, PrepareSourceOption{
				ID:           "hexpool",
				Name:         "HexPool 协作池",
				PluginType:   "hexpool",
				Capabilities: []string{"source_rapid_pool"},
			})
		}
	}
	return out
}

func normalizeSourceIDs(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, id := range raw {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func (s *Service) defaultDeliveryOrder() []string {
	if cfg := s.currentConfig(); cfg != nil && len(cfg.Subscription.DefaultDeliveryOrder) > 0 {
		return append([]string{}, cfg.Subscription.DefaultDeliveryOrder...)
	}
	return append([]string{}, DefaultDeliveryOrder...)
}

// EnsureDefaultRuleSets seeds a sensible out-of-the-box default rule set if none exists.
func (s *Service) EnsureDefaultRuleSets() error {
	rules, err := s.store.Subscriptions.ListRuleSets(s.store.DB)
	if err != nil {
		return err
	}
	if len(rules) > 0 {
		return nil
	}
	spec := matcher.RuleSetSpec{
		Resolutions:   []string{"2160p", "1080p"},
		SourceTiers:   []string{"web-dl", "blu-ray", "remux", "rip"},
		HDRAllowed:    []string{"HDR10", "DV", "HDR10+", "SDR"},
		ExcludeDVP5:   true,
		ExcludeHR:     true,
		DeliveryOrder: append([]string{}, DefaultDeliveryOrder...),
	}
	rule := &database.SubscriptionRuleSet{
		Name:              "默认均衡策略（4K/1080p）",
		IsDefault:         true,
		Priority:          10,
		MatchRulesJSON:    "{}",
		SpecJSON:          mustMarshalJSON(spec, "{}"),
		UpgradeEnabled:    true,
		UpgradeLadderJSON: `["resolution","source"]`,
		CutoffJSON:        "{}",
	}
	return s.store.Subscriptions.SaveRuleSet(s.store.DB, rule)
}

// ---- Smart Memory ----

func (s *Service) GetSmartMemory() (*SmartMemoryView, error) {
	defPolicy := matcher.DefaultSmartPolicy()
	row, err := s.store.Subscriptions.GetOrInitSmartMemory(
		s.store.DB,
		mustMarshalJSON(defPolicy.WatchableLanguages, `["zh"]`),
		mustMarshalJSON(defPolicy, "{}"),
		"[]",
	)
	if err != nil {
		return nil, err
	}
	return decodeSmartMemory(row), nil
}

func (s *Service) UpdateSmartMemory(view SmartMemoryView) (*SmartMemoryView, error) {
	if view.Revision <= 0 {
		return nil, fmt.Errorf("缺少有效的 revision 版本号")
	}
	if len(view.WatchableLanguages) == 0 {
		view.WatchableLanguages = []string{"zh"}
	}
	view.Defaults.WatchableLanguages = append([]string{}, view.WatchableLanguages...)
	if view.Defaults.TargetResolution == "" {
		view.Defaults.TargetResolution = "2160p"
	}
	if view.Defaults.TargetSource == "" {
		view.Defaults.TargetSource = "web-dl"
	}
	if view.Defaults.MovieWaitHours < 0 {
		view.Defaults.MovieWaitHours = 0
	}
	if view.Defaults.EpisodeWaitHours < 0 {
		view.Defaults.EpisodeWaitHours = 0
	}
	updated, err := s.store.Subscriptions.UpdateSmartMemory(
		s.store.DB,
		view.Revision,
		mustMarshalJSON(view.WatchableLanguages, `["zh"]`),
		mustMarshalJSON(view.Defaults, "{}"),
		mustMarshalJSON(view.Habits, "[]"),
	)
	if err != nil {
		return nil, err
	}
	return decodeSmartMemory(updated), nil
}

// ---- Rule Sets ----

func (s *Service) ListRuleSets() ([]RuleSetView, error) {
	if err := s.EnsureDefaultRuleSets(); err != nil {
		return nil, err
	}
	rows, err := s.store.Subscriptions.ListRuleSets(s.store.DB)
	if err != nil {
		return nil, err
	}
	out := make([]RuleSetView, 0, len(rows))
	for _, r := range rows {
		out = append(out, decodeRuleSet(r))
	}
	return out, nil
}

func (s *Service) SaveRuleSet(v RuleSetView) (*RuleSetView, error) {
	v.Name = strings.TrimSpace(v.Name)
	if v.Name == "" {
		return nil, fmt.Errorf("规则组名称不能为空")
	}
	if len(v.UpgradeLadder) == 0 {
		v.UpgradeLadder = []string{"resolution", "source"}
	}
	row := &database.SubscriptionRuleSet{
		ID:                v.ID,
		Name:              v.Name,
		IsDefault:         v.IsDefault,
		Priority:          v.Priority,
		MatchRulesJSON:    mustMarshalJSON(v.Scope, "{}"),
		SpecJSON:          mustMarshalJSON(v.Spec, "{}"),
		UpgradeEnabled:    v.UpgradeEnabled,
		UpgradeLadderJSON: mustMarshalJSON(v.UpgradeLadder, `["resolution","source"]`),
		CutoffJSON:        "{}",
	}
	if err := s.store.Subscriptions.SaveRuleSet(s.store.DB, row); err != nil {
		return nil, err
	}
	res := decodeRuleSet(*row)
	return &res, nil
}

func (s *Service) DeleteRuleSet(id uint) error {
	return s.store.Subscriptions.DeleteRuleSet(s.store.DB, id)
}

func (s *Service) matchRuleSetForMedia(media *database.MediaItem) (*RuleSetView, error) {
	rules, err := s.ListRuleSets()
	if err != nil || len(rules) == 0 {
		return nil, err
	}
	cands := make([]matcher.RuleSetCandidate, 0, len(rules))
	for _, r := range rules {
		cands = append(cands, matcher.RuleSetCandidate{
			ID:            r.ID,
			Name:          r.Name,
			IsDefault:     r.IsDefault,
			Priority:      r.Priority,
			Scope:         r.Scope,
			Spec:          r.Spec,
			UpgradeLadder: r.UpgradeLadder,
		})
	}
	picked, _ := matcher.PickRuleSet(mediaIdentityFromDB(media, nil), cands)
	if picked == nil {
		return nil, nil
	}
	for i := range rules {
		if rules[i].ID == picked.ID {
			return &rules[i], nil
		}
	}
	return nil, nil
}

// ---- Prepare & Subscription CRUD ----

func (s *Service) PrepareSubscription(ctx context.Context, kind string, tmdbID int) (*PrepareSubscriptionResult, error) {
	media, seasons, err := s.EnsureMediaByTMDB(ctx, kind, tmdbID, false)
	if err != nil {
		return nil, err
	}
	mem, err := s.GetSmartMemory()
	if err != nil {
		return nil, err
	}
	matchedRule, _ := s.matchRuleSetForMedia(media)

	seasonSummaries, embyTotal := s.buildSeasonSummaries(media, seasons)

	policy := deriveSmartPolicyForMedia(media, mem)
	explain := buildSmartExplanation(media, policy)

	var existingSubID uint
	if sub, err := s.store.Subscriptions.GetSubscriptionByMediaItemID(s.store.DB, media.ID); err == nil && sub != nil {
		existingSubID = sub.ID
	}

	res := &PrepareSubscriptionResult{
		Kind:                 media.Kind,
		TMDBID:               media.TMDBID,
		Title:                media.Title,
		OriginalTitle:        media.OriginalTitle,
		Year:                 media.Year,
		OriginalLanguage:     media.OriginalLanguage,
		OriginCountries:      unmarshalStringSlice(media.OriginCountriesJSON),
		GenreIDs:             unmarshalIntSlice(media.GenreIDsJSON),
		Status:               media.Status,
		ReleaseDate:          media.ReleaseDate,
		PosterPath:           media.PosterPath,
		ExistingSubscription: existingSubID,
		Seasons:              seasonSummaries,
		EmbyOwnedTotal:       embyTotal,
		SmartPolicy:          policy,
		SmartExplanation:     explain,
		DefaultStorageID:     s.defaultStorageID(),
		DefaultDeliveryOrder: s.defaultDeliveryOrder(),
		AvailableSources:     s.AvailableSubscriptionSources(),
	}
	if matchedRule != nil {
		res.MatchedRuleSetID = matchedRule.ID
		res.MatchedRuleSetName = matchedRule.Name
	}
	return res, nil
}

// CreateSubscription creates (or idempotently returns existing) subscription for a TMDB-anchored media item.
func (s *Service) CreateSubscription(ctx context.Context, req CreateSubscriptionRequest) (*SubscriptionDetail, bool, error) {
	media, seasons, err := s.EnsureMediaByTMDB(ctx, req.Kind, req.TMDBID, false)
	if err != nil {
		return nil, false, err
	}
	if req.DoubanID != "" && media.DoubanID == "" {
		media.DoubanID = strings.TrimSpace(req.DoubanID)
		_, _ = s.store.Subscriptions.UpsertMediaItem(s.store.DB, media)
	}

	if existing, err := s.store.Subscriptions.GetSubscriptionByMediaItemID(s.store.DB, media.ID); err == nil && existing != nil {
		detail, dErr := s.GetSubscriptionDetail(existing.ID)
		return detail, true, dErr
	} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.SelectionMode))
	if mode != database.SelectionModeRule {
		mode = database.SelectionModeSmart
	}

	var ruleSetID *uint
	var smartPolicyJSON string
	if mode == database.SelectionModeRule {
		if req.RuleSetID != nil && *req.RuleSetID > 0 {
			id := *req.RuleSetID
			ruleSetID = &id
		} else if matched, _ := s.matchRuleSetForMedia(media); matched != nil {
			id := matched.ID
			ruleSetID = &id
		}
	} else {
		mem, _ := s.GetSmartMemory()
		pol := deriveSmartPolicyForMedia(media, mem)
		if req.SmartPolicy != nil {
			pol = normalizeSmartPolicy(*req.SmartPolicy, mem)
		}
		pol.AllowUpgrade = req.UpgradeEnabled
		smartPolicyJSON = mustMarshalJSON(pol, "{}")
	}

	selectedSeasons := req.Seasons
	if media.Kind == "tv" && len(selectedSeasons) == 0 && (req.FollowFuture == nil || !*req.FollowFuture) {
		for _, sc := range seasons {
			if sc.SeasonNumber > 0 {
				selectedSeasons = append(selectedSeasons, sc.SeasonNumber)
			}
		}
	}
	followFuture := true
	if req.FollowFuture != nil {
		followFuture = *req.FollowFuture
	}
	if media.Kind == "movie" {
		followFuture = false
	}

	targetStorage := strings.TrimSpace(req.TargetStorageID)
	if targetStorage == "" {
		targetStorage = s.defaultStorageID()
	}
	deliveryOrder := req.DeliveryOrder
	if len(deliveryOrder) == 0 {
		deliveryOrder = s.defaultDeliveryOrder()
	}

	sub := &database.Subscription{
		MediaItemID:         media.ID,
		Status:              database.SubscriptionStatusActive,
		SelectionMode:       mode,
		RuleSetID:           ruleSetID,
		SmartPolicyJSON:     smartPolicyJSON,
		SeasonsJSON:         mustMarshalJSON(selectedSeasons, "[]"),
		FollowFuture:        followFuture,
		EpisodeCapsJSON:     mustMarshalJSON(req.EpisodeCaps, "{}"),
		EpisodeFloorsJSON:   "{}",
		EpisodeEvidenceJSON: "{}",
		TargetStorageID:     targetStorage,
		PlaybackStorageID:   strings.TrimSpace(req.PlaybackStorageID),
		OrganizerTaskIndex:  req.OrganizerTaskIndex,
		StrmTaskIndexesJSON: mustMarshalJSON(req.StrmTaskIndexes, "[]"),
		DeliveryOrderJSON:   mustMarshalJSON(deliveryOrder, "[]"),
		UpgradeEnabled:      req.UpgradeEnabled,
		PinnedSharesJSON:    mustMarshalJSON(req.PinnedShares, "[]"),
		SourceIDsJSON:       mustMarshalJSON(normalizeSourceIDs(req.SourceIDs), "[]"),
		DownloaderID:        strings.TrimSpace(req.DownloaderID),
		LastActivityAt:      s.now(),
		CreatedBy:           strings.TrimSpace(req.CreatedBy),
		Origin:              strings.TrimSpace(req.Origin),
	}
	if err := s.store.Subscriptions.CreateSubscription(s.store.DB, sub); err != nil {
		return nil, false, err
	}

	wanted, err := s.ReconcileSubscription(sub, media, seasons)
	if err != nil {
		return nil, false, err
	}

	embyFulfilled := 0
	for _, w := range wanted {
		if w.InScope && w.EmbySynced && w.Status == database.WantedStatusFulfilled {
			embyFulfilled++
		}
	}
	summary := fmt.Sprintf("创建订阅《%s》，已生成 %d 个追踪单元", media.Title, len(wanted))
	if embyFulfilled > 0 {
		summary += fmt.Sprintf("（Emby 影子库已自动对齐 %d 集）", embyFulfilled)
	}
	_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
		SubscriptionID: sub.ID,
		EventType:      "created",
		Summary:        summary,
	})

	detail, err := s.GetSubscriptionDetail(sub.ID)
	return detail, false, err
}

func (s *Service) UpdateSubscription(id uint, req UpdateSubscriptionRequest) (*SubscriptionDetail, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, id)
	if err != nil {
		return nil, err
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return nil, err
	}
	seasons, err := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
	if err != nil {
		return nil, err
	}

	prevMode := sub.SelectionMode
	prevSmartJSON := sub.SmartPolicyJSON
	prevTargetStorageID := strings.TrimSpace(sub.TargetStorageID)
	var prevRuleID uint
	if sub.RuleSetID != nil {
		prevRuleID = *sub.RuleSetID
	}

	if req.UpgradeEnabled != nil {
		sub.UpgradeEnabled = *req.UpgradeEnabled
	}
	if req.SelectionMode != nil {
		m := strings.ToLower(strings.TrimSpace(*req.SelectionMode))
		if m == database.SelectionModeSmart || m == database.SelectionModeRule {
			sub.SelectionMode = m
		}
	}
	if sub.SelectionMode == database.SelectionModeRule {
		if req.RuleSetID != nil {
			sub.RuleSetID = req.RuleSetID
		} else if sub.RuleSetID == nil {
			if matched, _ := s.matchRuleSetForMedia(media); matched != nil {
				id := matched.ID
				sub.RuleSetID = &id
			}
		}
		sub.SmartPolicyJSON = ""
	} else {
		sub.RuleSetID = nil
		if req.SmartPolicy != nil {
			mem, _ := s.GetSmartMemory()
			pol := normalizeSmartPolicy(*req.SmartPolicy, mem)
			if req.UpgradeEnabled != nil {
				pol.AllowUpgrade = *req.UpgradeEnabled
			} else {
				sub.UpgradeEnabled = pol.AllowUpgrade
			}
			sub.SmartPolicyJSON = mustMarshalJSON(pol, "{}")
		} else if sub.SmartPolicyJSON == "" {
			mem, _ := s.GetSmartMemory()
			pol := deriveSmartPolicyForMedia(media, mem)
			pol.AllowUpgrade = sub.UpgradeEnabled
			sub.SmartPolicyJSON = mustMarshalJSON(pol, "{}")
		} else if req.UpgradeEnabled != nil {
			var pol matcher.SmartPolicy
			if err := json.Unmarshal([]byte(sub.SmartPolicyJSON), &pol); err == nil {
				pol.AllowUpgrade = *req.UpgradeEnabled
				sub.SmartPolicyJSON = mustMarshalJSON(pol, "{}")
			}
		}
	}
	if req.HasSeasons {
		sub.SeasonsJSON = mustMarshalJSON(req.Seasons, "[]")
	}
	if req.FollowFuture != nil && media.Kind == "tv" {
		sub.FollowFuture = *req.FollowFuture
	}
	if req.HasEpisodeCaps {
		sub.EpisodeCapsJSON = mustMarshalJSON(req.EpisodeCaps, "{}")
	}
	if req.TargetStorageID != nil {
		sub.TargetStorageID = strings.TrimSpace(*req.TargetStorageID)
	}
	if req.PlaybackStorageID != nil {
		sub.PlaybackStorageID = strings.TrimSpace(*req.PlaybackStorageID)
	}
	if req.OrganizerTaskIndex != nil {
		sub.OrganizerTaskIndex = req.OrganizerTaskIndex
	}
	if len(req.StrmTaskIndexes) > 0 {
		sub.StrmTaskIndexesJSON = mustMarshalJSON(req.StrmTaskIndexes, "[]")
	}
	if len(req.DeliveryOrder) > 0 {
		sub.DeliveryOrderJSON = mustMarshalJSON(req.DeliveryOrder, "[]")
	}
	if req.HasPinnedShares {
		sub.PinnedSharesJSON = mustMarshalJSON(req.PinnedShares, "[]")
	}
	if req.HasSourceIDs || req.SourceIDs != nil {
		sub.SourceIDsJSON = mustMarshalJSON(normalizeSourceIDs(req.SourceIDs), "[]")
	}
	if req.DownloaderID != nil {
		sub.DownloaderID = strings.TrimSpace(*req.DownloaderID)
	}

	if err := s.store.Subscriptions.SaveSubscription(s.store.DB, sub); err != nil {
		return nil, err
	}

	if nextStorageID := strings.TrimSpace(sub.TargetStorageID); nextStorageID != "" && nextStorageID != prevTargetStorageID {
		_ = s.store.DB.Model(&database.SubscriptionAttempt{}).
			Where("subscription_id = ? AND delivery_method = ? AND status IN ?",
				sub.ID,
				"pt_upload",
				[]string{
					database.AttemptStatusSubmitting,
					database.AttemptStatusActive,
					database.AttemptStatusTrial,
					database.AttemptStatusReplacementPending,
				},
			).
			Updates(map[string]any{
				"target_storage_id": nextStorageID,
				"updated_at":        s.now(),
			}).Error
	}

	var nextRuleID uint
	if sub.RuleSetID != nil {
		nextRuleID = *sub.RuleSetID
	}
	if sub.SelectionMode != prevMode || sub.SmartPolicyJSON != prevSmartJSON || nextRuleID != prevRuleID {
		s.refreshWaitingUnitsOnPolicyChange(sub, media, prevMode, prevSmartJSON)
	}

	if _, err := s.ReconcileSubscription(sub, media, seasons); err != nil {
		return nil, err
	}
	_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
		SubscriptionID: sub.ID,
		EventType:      "updated",
		Summary:        "更新订阅策略与追踪范围，已按 diff 重新对账",
	})
	return s.GetSubscriptionDetail(sub.ID)
}

func (s *Service) SetSubscriptionPaused(id uint, paused bool) (*SubscriptionDetail, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, id)
	if err != nil {
		return nil, err
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return nil, err
	}
	seasons, err := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
	if err != nil {
		return nil, err
	}
	if paused {
		sub.Status = database.SubscriptionStatusPaused
		if err := s.store.Subscriptions.SaveSubscription(s.store.DB, sub); err != nil {
			return nil, err
		}
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "paused",
			Summary:        "用户已暂停订阅",
		})
	} else {
		sub.Status = database.SubscriptionStatusActive
		if err := s.store.Subscriptions.SaveSubscription(s.store.DB, sub); err != nil {
			return nil, err
		}
		wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
		if err != nil {
			return nil, err
		}
		if err := s.RecomputeSubscriptionStatus(sub, media, seasons, wanted); err != nil {
			return nil, err
		}
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "resumed",
			Summary:        "用户已恢复订阅",
		})
	}
	return s.GetSubscriptionDetail(sub.ID)
}

func (s *Service) DeleteSubscription(id uint) error {
	if cleanup, ok := s.delivery.(SubscriptionCleanupBackend); ok && cleanup != nil {
		cleanup.CancelSubscriptionInflight(context.Background(), id)
	}
	if s.store.EpisodeClaims != nil {
		_ = s.store.EpisodeClaims.ReleaseBySubscription(s.store.DB, id)
	}
	if s.store.ScheduleObligations != nil {
		_ = s.store.ScheduleObligations.DeleteBySubscription(s.store.DB, id)
	}
	if s.store.EpisodePlans != nil {
		_ = s.store.EpisodePlans.DeleteBySubscription(s.store.DB, id)
	}
	return s.store.Subscriptions.DeleteSubscription(s.store.DB, id)
}

func (s *Service) ListSubscriptions(status string) ([]SubscriptionSummary, error) {
	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, status)
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return []SubscriptionSummary{}, nil
	}

	mediaIDs := make([]uint, 0, len(subs))
	subIDs := make([]uint, 0, len(subs))
	for _, sub := range subs {
		mediaIDs = append(mediaIDs, sub.MediaItemID)
		subIDs = append(subIDs, sub.ID)
	}
	mediaMap, err := s.store.Subscriptions.ListMediaItemsByIDs(s.store.DB, mediaIDs)
	if err != nil {
		return nil, err
	}
	seasonsByMedia, err := s.store.Subscriptions.ListMediaSeasonsByMediaIDs(s.store.DB, mediaIDs)
	if err != nil {
		return nil, err
	}
	wantedAll, err := s.store.Subscriptions.ListWantedBySubscriptions(s.store.DB, subIDs, true)
	if err != nil {
		return nil, err
	}
	wantedBySub := make(map[uint][]database.SubscriptionWantedItem, len(subs))
	for _, w := range wantedAll {
		wantedBySub[w.SubscriptionID] = append(wantedBySub[w.SubscriptionID], w)
	}

	ruleRows, _ := s.store.Subscriptions.ListRuleSets(s.store.DB)
	ruleNames := make(map[uint]string, len(ruleRows))
	for _, r := range ruleRows {
		ruleNames[r.ID] = r.Name
	}

	todayStr := s.now().Format("2006-01-02")
	out := make([]SubscriptionSummary, 0, len(subs))
	for _, sub := range subs {
		media := mediaMap[sub.MediaItemID]
		out = append(out, buildSubscriptionSummary(sub, media, seasonsByMedia[media.ID], wantedBySub[sub.ID], ruleNames, todayStr))
	}
	return out, nil
}

// ListSchedule returns all in-scope scheduled units across subscriptions that have a known air/release date,
// sorted chronologically by air date so users can see which day updates which episode.
func (s *Service) ListSchedule(statusFilter string) ([]ScheduleEntry, error) {
	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, statusFilter)
	if err != nil {
		return nil, err
	}
	if len(subs) == 0 {
		return []ScheduleEntry{}, nil
	}

	mediaIDs := make([]uint, 0, len(subs))
	subIDs := make([]uint, 0, len(subs))
	subMap := make(map[uint]database.Subscription, len(subs))
	for _, sub := range subs {
		mediaIDs = append(mediaIDs, sub.MediaItemID)
		subIDs = append(subIDs, sub.ID)
		subMap[sub.ID] = sub
	}
	mediaMap, err := s.store.Subscriptions.ListMediaItemsByIDs(s.store.DB, mediaIDs)
	if err != nil {
		return nil, err
	}
	seasonsByMedia, err := s.store.Subscriptions.ListMediaSeasonsByMediaIDs(s.store.DB, mediaIDs)
	if err != nil {
		return nil, err
	}
	wantedAll, err := s.store.Subscriptions.ListWantedBySubscriptions(s.store.DB, subIDs, true)
	if err != nil {
		return nil, err
	}

	epNamesByMedia := make(map[uint]map[unitKey]string, len(mediaMap))
	for mediaID, seasons := range seasonsByMedia {
		epNamesByMedia[mediaID] = buildEpisodeNameMap(seasons)
	}

	type obKey struct {
		subID uint
		s     int
		e     int
	}
	obMap := make(map[obKey]database.SubscriptionScheduleObligation)
	moviePhaseBySub := make(map[uint]database.MovieSearchSchedule)
	if s.store.ScheduleObligations != nil {
		if obs, oErr := s.store.ScheduleObligations.ListBySubscriptions(s.store.DB, subIDs); oErr == nil {
			for _, ob := range obs {
				obMap[obKey{subID: ob.SubscriptionID, s: ob.SeasonNumber, e: ob.EpisodeNumber}] = ob
			}
		}
		if msList, mErr := s.store.ScheduleObligations.ListMovieSchedules(s.store.DB, subIDs); mErr == nil {
			for _, ms := range msList {
				moviePhaseBySub[ms.SubscriptionID] = ms
			}
		}
	}

	entries := make([]ScheduleEntry, 0, len(wantedAll))
	for _, w := range wantedAll {
		airDate := strings.TrimSpace(w.AirDate)
		if airDate == "" {
			continue
		}
		sub, ok := subMap[w.SubscriptionID]
		if !ok {
			continue
		}
		media, ok := mediaMap[sub.MediaItemID]
		if !ok {
			continue
		}
		epName := epNamesByMedia[media.ID][unitKey{Season: w.SeasonNumber, Episode: w.EpisodeNumber}]
		entry := ScheduleEntry{
			SubscriptionID:     sub.ID,
			MediaItemID:        media.ID,
			Kind:               media.Kind,
			TMDBID:             media.TMDBID,
			Title:              media.Title,
			PosterPath:         media.PosterPath,
			SubscriptionStatus: sub.Status,
			WantedID:           w.ID,
			SeasonNumber:       w.SeasonNumber,
			EpisodeNumber:      w.EpisodeNumber,
			EpisodeName:        epName,
			AirDate:            airDate,
			Status:             w.Status,
			InScope:            w.InScope,
			EmbySynced:         w.EmbySynced,
			SelectionState:     decodeSelectionState(w.SelectionStateJSON),
		}
		if ob, hasOb := obMap[obKey{subID: sub.ID, s: w.SeasonNumber, e: w.EpisodeNumber}]; hasOb {
			entry.Platform = ob.Platform
			entry.Confidence = ob.Confidence
			entry.RescheduledCount = ob.RescheduledCount
			entry.PreviousAirDate = ob.PreviousAirDate
			entry.LastRescheduledAt = ob.LastRescheduledAt
			entry.RescheduleHistory = decodeRescheduleHistory(ob.RescheduleHistoryJSON)
		}
		if ms, hasMS := moviePhaseBySub[sub.ID]; hasMS && media.Kind == "movie" {
			entry.MoviePhase = ms.Phase
			if ms.RescheduledCount > 0 {
				entry.RescheduledCount = ms.RescheduledCount
				entry.PreviousAirDate = ms.PreviousReleaseDate
				entry.LastRescheduledAt = ms.LastRescheduledAt
			}
		}
		entries = append(entries, entry)
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].AirDate != entries[j].AirDate {
			return entries[i].AirDate < entries[j].AirDate
		}
		if entries[i].SubscriptionID != entries[j].SubscriptionID {
			return entries[i].SubscriptionID < entries[j].SubscriptionID
		}
		if entries[i].SeasonNumber != entries[j].SeasonNumber {
			return entries[i].SeasonNumber < entries[j].SeasonNumber
		}
		return entries[i].EpisodeNumber < entries[j].EpisodeNumber
	})
	return entries, nil
}

// RefreshDueMetadata syncs TMDB metadata (including newly announced episode air dates) for active
// subscriptions whose cache has expired, or all active/completed subscriptions when forceAll is true.
func (s *Service) RefreshDueMetadata(ctx context.Context, forceAll bool) (int, error) {
	statusFilter := database.SubscriptionStatusActive
	if forceAll {
		statusFilter = "all"
	}
	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, statusFilter)
	if err != nil {
		return 0, err
	}
	if len(subs) == 0 {
		return 0, nil
	}

	mediaIDs := make([]uint, 0, len(subs))
	for _, sub := range subs {
		mediaIDs = append(mediaIDs, sub.MediaItemID)
	}
	mediaMap, err := s.store.Subscriptions.ListMediaItemsByIDs(s.store.DB, mediaIDs)
	if err != nil {
		return 0, err
	}

	now := s.now()
	refreshed := 0
	var firstErr error
	for i := range subs {
		sub := subs[i]
		if sub.Status == database.SubscriptionStatusPaused {
			continue
		}
		media, ok := mediaMap[sub.MediaItemID]
		if !ok {
			continue
		}
		if !forceAll && media.NextRefreshAt != nil && media.NextRefreshAt.After(now) {
			continue
		}
		updatedMedia, updatedSeasons, mErr := s.EnsureMediaByTMDB(ctx, media.Kind, media.TMDBID, forceAll)
		if mErr != nil {
			if firstErr == nil {
				firstErr = mErr
			}
			continue
		}
		if _, rErr := s.ReconcileSubscription(&sub, updatedMedia, updatedSeasons); rErr != nil && firstErr == nil {
			firstErr = rErr
			continue
		}
		refreshed++
	}
	return refreshed, firstErr
}

func (s *Service) GetSubscriptionDetail(id uint) (*SubscriptionDetail, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, id)
	if err != nil {
		return nil, err
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return nil, err
	}
	seasons, err := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
	if err != nil {
		return nil, err
	}
	wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
	if err != nil {
		return nil, err
	}
	ruleNames := map[uint]string{}
	if sub.RuleSetID != nil {
		if r, err := s.store.Subscriptions.GetRuleSetByID(s.store.DB, *sub.RuleSetID); err == nil {
			ruleNames[r.ID] = r.Name
		}
	}

	epNames := buildEpisodeNameMap(seasons)
	inScopeWanted := make([]database.SubscriptionWantedItem, 0, len(wanted))
	wantedViews := make([]WantedItemView, 0, len(wanted))
	for _, w := range wanted {
		if w.InScope {
			inScopeWanted = append(inScopeWanted, w)
		}
		v := WantedItemView{
			ID:               w.ID,
			SeasonNumber:     w.SeasonNumber,
			EpisodeNumber:    w.EpisodeNumber,
			EpisodeName:      epNames[unitKey{Season: w.SeasonNumber, Episode: w.EpisodeNumber}],
			InScope:          w.InScope,
			AirDate:          w.AirDate,
			Status:           w.Status,
			SelectionState:   decodeSelectionState(w.SelectionStateJSON),
			NextSearchAt:     w.NextSearchAt,
			SearchAttempts:   w.SearchAttempts,
			CurrentFilePath:  w.CurrentFilePath,
			CurrentStorageID: w.CurrentStorageID,
			LockedSeriesKey:  w.LockedSeriesKey,
			EmbySynced:       w.EmbySynced,
			GrabbedAt:        w.GrabbedAt,
			FulfilledAt:      w.FulfilledAt,
		}
		if w.CurrentQualityJSON != nil && *w.CurrentQualityJSON != "" && *w.CurrentQualityJSON != "{}" {
			var snap matcher.QualitySnapshot
			if err := json.Unmarshal([]byte(*w.CurrentQualityJSON), &snap); err == nil && snap.Version > 0 {
				v.CurrentQuality = &snap
			}
		}
		wantedViews = append(wantedViews, v)
	}

	var smartPol *matcher.SmartPolicy
	if sub.SmartPolicyJSON != "" {
		var p matcher.SmartPolicy
		if err := json.Unmarshal([]byte(sub.SmartPolicyJSON), &p); err == nil {
			smartPol = &p
		}
	}
	if smartPol == nil && sub.SelectionMode == database.SelectionModeSmart {
		mem, _ := s.GetSmartMemory()
		p := deriveSmartPolicyForMedia(media, mem)
		p.AllowUpgrade = sub.UpgradeEnabled
		smartPol = &p
	}

	availableSeasons, _ := s.buildSeasonSummaries(media, seasons)
	todayStr := s.now().Format("2006-01-02")

	return &SubscriptionDetail{
		SubscriptionSummary: buildSubscriptionSummary(*sub, *media, seasons, inScopeWanted, ruleNames, todayStr),
		OriginalLanguage:    media.OriginalLanguage,
		OriginCountries:     unmarshalStringSlice(media.OriginCountriesJSON),
		GenreIDs:            unmarshalIntSlice(media.GenreIDsJSON),
		Seasons:             unmarshalIntSlice(sub.SeasonsJSON),
		AvailableSeasons:    availableSeasons,
		EpisodeCaps:         unmarshalEpisodeCaps(sub.EpisodeCapsJSON),
		EpisodeFloors:       unmarshalEpisodeFloors(sub.EpisodeFloorsJSON),
		SmartPolicy:         smartPol,
		PinnedShares:        unmarshalPinnedShares(sub.PinnedSharesJSON),
		SourceIDs:           unmarshalStringSlice(sub.SourceIDsJSON),
		DownloaderID:        sub.DownloaderID,
		WantedItems:         wantedViews,
	}, nil
}

func (s *Service) ListActivities(subscriptionID uint, limit, offset int) ([]database.SubscriptionActivity, int64, error) {
	return s.store.Subscriptions.ListActivities(s.store.DB, subscriptionID, limit, offset)
}

// IngestAndEvaluateCandidate persists a candidate into resource_candidates and runs pure-function
// matching against all active subscriptions (dry evaluation for Phase 1 debugging + Phase 2 passive hook).
func (s *Service) IngestAndEvaluateCandidate(cand matcher.CandidateInput) (*database.ResourceCandidate, []CandidateEvaluationResult, error) {
	if strings.TrimSpace(cand.Title) == "" {
		return nil, nil, fmt.Errorf("候选标题不能为空")
	}
	parsed := matcher.ParseCandidate(cand)
	fp := strings.TrimSpace(cand.Fingerprint)
	if fp == "" {
		sum := sha256.Sum256([]byte(strings.ToLower(cand.SourceKind + "|" + cand.Provider + "|" + cand.Title + "|" + cand.Subtitle)))
		fp = hex.EncodeToString(sum[:])
	}
	now := s.now()
	row := &database.ResourceCandidate{
		Fingerprint:    fp,
		SourceKind:     cand.SourceKind,
		Provider:       cand.Provider,
		Category:       cand.Category,
		Title:          cand.Title,
		Subtitle:       cand.Subtitle,
		IMDbID:         cand.IMDbID,
		DoubanID:       cand.DoubanID,
		TMDBID:         cand.TMDBID,
		SizeBytes:      cand.SizeBytes,
		Seeders:        cand.Seeders,
		DownloadFactor: cand.DownloadFactor,
		HitAndRun:      cand.HitAndRun,
		PublishedAt:    cand.PublishedAt,
		ObservedAt:     now,
		ParsedJSON:     mustMarshalJSON(parsed, "{}"),
		ParseVersion:   candidateParseVersion,
		LastSeenAt:     now,
	}
	saved, err := s.store.Subscriptions.UpsertCandidate(s.store.DB, row)
	if err != nil {
		return nil, nil, err
	}

	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, database.SubscriptionStatusActive)
	if err != nil {
		return saved, nil, err
	}
	mem, _ := s.GetSmartMemory()

	var results []CandidateEvaluationResult
	for _, sub := range subs {
		media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
		if err != nil {
			continue
		}
		seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
		identity := mediaIdentityFromDB(media, seasons)
		idMatch := matcher.MatchIdentity(identity, cand, parsed)
		if !idMatch.Matched || idMatch.IDConflict {
			continue
		}

		// Record episode evidence when a matched TV release shows an episode beyond TMDB known max.
		if media.Kind == "tv" && parsed.MaxEpisodeHint > 0 {
			seasonNum := idMatch.Season
			if seasonNum <= 0 {
				seasonNum = 1
			}
			knownMax := seasonKnownMax(seasons)[seasonNum]
			if parsed.MaxEpisodeHint > knownMax {
				_ = s.RecordEpisodeEvidence(sub.ID, seasonNum, parsed.MaxEpisodeHint, cand.Title, 0)
			}
		}

		eval := CandidateEvaluationResult{
			SubscriptionID: sub.ID,
			MediaTitle:     media.Title,
			Identity:       idMatch,
			Parsed:         parsed,
		}
		if sub.SelectionMode == database.SelectionModeRule && sub.RuleSetID != nil {
			if ruleRow, err := s.store.Subscriptions.GetRuleSetByID(s.store.DB, *sub.RuleSetID); err == nil {
				rv := decodeRuleSet(*ruleRow)
				v := matcher.EvaluateRuleSet(cand, parsed, rv.Spec)
				eval.Verdict = &v
			}
		} else {
			pol := deriveSmartPolicyForMedia(media, mem)
			if sub.SmartPolicyJSON != "" {
				_ = json.Unmarshal([]byte(sub.SmartPolicyJSON), &pol)
			}
			eval.Watchable = matcher.Watchable(identity, parsed, pol.WatchableLanguages)
			eval.SmartEligible, eval.SmartReason = matcher.SmartEligible(cand, parsed, pol)
		}
		results = append(results, eval)
	}
	return saved, results, nil
}

// PipelineHealth inspects joint pipeline constraints using real Hexgate configuration & database state.
func (s *Service) PipelineHealth() HealthReport {
	cfg := s.currentConfig()
	checks := make([]HealthCheckItem, 0, 5)

	// 0. Background scheduler switch check.
	if cfg != nil && !cfg.Subscription.EffectiveSchedulerEnabled() {
		checks = append(checks, HealthCheckItem{
			Key:    "scheduler",
			Label:  "后台自动巡检",
			Status: "warn",
			Detail: "订阅后台自动巡检已手动暂停，已下载完成的 PT 任务、RSS/TG 轮询与定时补搜不会自动执行（可在页面顶部重新开启）",
		})
	} else {
		feedMin := 20
		if cfg != nil {
			feedMin = cfg.Subscription.EffectiveFeedPollIntervalMinutes()
		}
		checks = append(checks, HealthCheckItem{
			Key:    "scheduler",
			Label:  "后台自动巡检",
			Status: "ok",
			Detail: fmt.Sprintf("后台调度运行中（每分钟巡检 PT 完成入云与整理状态，每 %d 分钟轮询被动源）", feedMin),
		})
	}

	// 1. TMDB API key check.
	if cfg != nil && strings.TrimSpace(cfg.Organizer.TMDBAPIKey) != "" {
		checks = append(checks, HealthCheckItem{
			Key:    "tmdb",
			Label:  "TMDB 元数据",
			Status: "ok",
			Detail: "TMDB API Key 已配置，可正常检索、拉取季集与按需孪生消歧",
		})
	} else {
		checks = append(checks, HealthCheckItem{
			Key:        "tmdb",
			Label:      "TMDB 元数据",
			Status:     "error",
			Detail:     "尚未配置 TMDB API Key，无法搜索与创建订阅",
			FixSection: "config",
		})
	}

	// 2. Target Cloud Storage check.
	storageID := s.defaultStorageID()
	if storageID != "" {
		checks = append(checks, HealthCheckItem{
			Key:    "storage",
			Label:  "目标云盘落点",
			Status: "ok",
			Detail: fmt.Sprintf("已就绪默认云盘实例：%s（所有资源入云后生成 Cloud STRM）", storageID),
		})
	} else {
		checks = append(checks, HealthCheckItem{
			Key:        "storage",
			Label:      "目标云盘落点",
			Status:     "error",
			Detail:     "尚未启用任何云盘存储插件实例（115 / OpenList / WebDAV）",
			FixSection: "account",
		})
	}

	// 3. Emby Shadow Library check.
	if cfg != nil && strings.TrimSpace(cfg.Emby.URL) != "" && strings.TrimSpace(cfg.Emby.APIKey) != "" {
		checks = append(checks, HealthCheckItem{
			Key:    "emby_shadow",
			Label:  "Emby 影子库对账",
			Status: "ok",
			Detail: "已接入 Emby，创建与调度订阅将自动跳过库内已有集数",
		})
	} else {
		checks = append(checks, HealthCheckItem{
			Key:        "emby_shadow",
			Label:      "Emby 影子库对账",
			Status:     "warn",
			Detail:     "未配置 Emby 连接，订阅可正常工作但无法自动对齐库内已有剧集",
			FixSection: "config",
		})
	}

	// 4. Sources & Downloaders (Phase 2/3 readiness).
	sourceCount := 0
	downloaderCount := 0
	if s.sources != nil {
		sourceCount = len(s.sources.ListActiveSources())
	} else if cfg != nil {
		for _, inst := range cfg.Plugins.Instances {
			if !inst.Enabled {
				continue
			}
			switch inst.NormalizedCategory() {
			case "source":
				sourceCount++
			case "downloader":
				downloaderCount++
			}
		}
	}
	if cfg != nil && downloaderCount == 0 {
		for _, inst := range cfg.Plugins.Instances {
			if inst.Enabled && inst.NormalizedCategory() == "downloader" {
				downloaderCount++
			}
		}
	}
	if sourceCount > 0 {
		detail := fmt.Sprintf("已启用 %d 个外部资源源插件（支持主动搜源与被动 Feed 入池）", sourceCount)
		if s.sources != nil {
			if demands := s.EvaluateSourceFeedDemand(); len(demands) > 0 {
				activeFeed, sleepingFeed := 0, 0
				for _, d := range demands {
					if d.ShouldPoll {
						activeFeed++
					} else {
						sleepingFeed++
					}
				}
				detail = fmt.Sprintf("已启用 %d 个外部资源源（被动巡检：%d 个活跃，%d 个自动休眠）", sourceCount, activeFeed, sleepingFeed)
			}
		}
		checks = append(checks, HealthCheckItem{
			Key:    "sources",
			Label:  "资源获取通道",
			Status: "ok",
			Detail: detail,
		})
	} else {
		checks = append(checks, HealthCheckItem{
			Key:        "sources",
			Label:      "资源获取通道",
			Status:     "warn",
			Detail:     "尚未启用外部资源源插件（可在「资源源插件」标签页快速配置 PanSou / TG 公开频道 / HTTP 模板，或直接为订阅绑定固定分享链）",
			FixSection: "sources",
		})
	}

	// 5. Downloader, path mappings, st_dev hardlink & active landing brake notices check.
	if s.downloaders != nil {
		downloaderCount = len(s.downloaders.ListActiveDownloaders())
	}
	if notices, err := s.store.Subscriptions.ListActiveNotices(s.store.DB, "downloader.landing"); err == nil && len(notices) > 0 {
		checks = append(checks, HealthCheckItem{
			Key:        "landing_brake",
			Label:      "下载落点刹车",
			Status:     "error",
			Detail:     fmt.Sprintf("存在 %d 条活跃的目录级落点异常，自动换源已刹车保护（修复挂载后自动消警）", len(notices)),
			FixSection: "downloaders",
		})
	} else if downloaderCount > 0 {
		landingChecks := s.CheckDownloaderLandingHealth()
		unreadable := 0
		crossDev := 0
		for _, lc := range landingChecks {
			if !lc.Readable {
				unreadable++
			} else if !lc.SameDevice {
				crossDev++
			}
		}
		switch {
		case unreadable > 0:
			checks = append(checks, HealthCheckItem{
				Key:        "downloader",
				Label:      "PT 下载器与硬链落点",
				Status:     "error",
				Detail:     fmt.Sprintf("已启用 %d 个下载器，但存在 %d 条宿主机路径映射不可读，将触发落点刹车", downloaderCount, unreadable),
				FixSection: "downloaders",
			})
		case crossDev > 0:
			checks = append(checks, HealthCheckItem{
				Key:        "downloader",
				Label:      "PT 下载器与硬链落点",
				Status:     "warn",
				Detail:     fmt.Sprintf("已启用 %d 个下载器，但 %d 条映射与自定义暂存区跨盘（清空 staging_dir 可自动使用同盘硬链暂存）", downloaderCount, crossDev),
				FixSection: "downloaders",
			})
		case len(landingChecks) == 0:
			checks = append(checks, HealthCheckItem{
				Key:    "downloader",
				Label:  "PT 下载器与硬链落点",
				Status: "ok",
				Detail: fmt.Sprintf("已启用 %d 个下载器，将自动按同盘硬链暂存入云（跨容器路径不同时可在下载器设置填写本机对应路径）", downloaderCount),
			})
		default:
			checks = append(checks, HealthCheckItem{
				Key:    "downloader",
				Label:  "PT 下载器与硬链落点",
				Status: "ok",
				Detail: fmt.Sprintf("已启用 %d 个下载器，%d 条落点目录可读且已就绪同盘零拷贝硬链保种", downloaderCount, len(landingChecks)),
			})
		}
	}

	worst := "ok"
	for _, c := range checks {
		if c.Status == "error" {
			worst = "error"
			break
		}
		if c.Status == "warn" {
			worst = "warn"
		}
	}
	narrative := "订阅基础链路正常：发现检索 → TMDB 锚点收敛 → Emby 影子库缺口对账 → 云盘落点就绪。"
	if worst == "error" {
		narrative = "存在阻断性配置项（红色），请先补齐 TMDB 或云盘存储实例后再创建订阅。"
	} else if worst == "warn" {
		narrative = "订阅底座已可正常建单与对账，部分增强项（黄色）按需补齐即可开启全自动取源。"
	}
	return HealthReport{Status: worst, Narrative: narrative, Checks: checks}
}

// ---- Helpers ----

func deriveSmartPolicyForMedia(media *database.MediaItem, mem *SmartMemoryView) matcher.SmartPolicy {
	pol := matcher.DefaultSmartPolicy()
	if mem != nil {
		pol = mem.Defaults
		if len(mem.WatchableLanguages) > 0 {
			pol.WatchableLanguages = append([]string{}, mem.WatchableLanguages...)
		}
		countries := unmarshalStringSlice(media.OriginCountriesJSON)
		genres := unmarshalIntSlice(media.GenreIDsJSON)
		for _, h := range mem.Habits {
			if h.Kind != "" && !strings.EqualFold(h.Kind, media.Kind) {
				continue
			}
			if h.Country != "" && !sliceContainsFold(countries, h.Country) {
				continue
			}
			if h.GenreID > 0 && !sliceContainsInt(genres, h.GenreID) {
				continue
			}
			if h.Resolution != "" {
				pol.TargetResolution = h.Resolution
			}
			if h.SourceTier != "" {
				pol.TargetSource = h.SourceTier
			}
		}
	}
	return pol
}

func (s *Service) buildSeasonSummaries(media *database.MediaItem, seasons []database.MediaSeason) ([]PrepareSeasonSummary, int) {
	embyBySeason := map[int]int{}
	embyTotal := 0
	if media.Kind == "tv" && s.store.EmbyShadowEpisodes != nil {
		if eps, err := s.store.EmbyShadowEpisodes.ListEpisodes(s.store.DB, media.TMDBID, 0); err == nil {
			for _, ep := range eps {
				embyBySeason[ep.SeasonNumber]++
				embyTotal++
			}
		}
	}

	todayStr := s.now().Format("2006-01-02")
	seasonSummaries := make([]PrepareSeasonSummary, 0, len(seasons))
	for _, sc := range seasons {
		if sc.SeasonNumber <= 0 {
			continue
		}
		aired := 0
		for _, ep := range parseSeasonEpisodes(sc.EpisodesJSON) {
			if ep.AirDate != "" && ep.AirDate <= todayStr {
				aired++
			}
		}
		seasonSummaries = append(seasonSummaries, PrepareSeasonSummary{
			SeasonNumber: sc.SeasonNumber,
			Name:         sc.Name,
			AirDate:      sc.AirDate,
			EpisodeCount: sc.EpisodeCount,
			AiredCount:   aired,
			EmbyOwned:    embyBySeason[sc.SeasonNumber],
		})
	}
	return seasonSummaries, embyTotal
}

func normalizeSmartPolicy(pol matcher.SmartPolicy, mem *SmartMemoryView) matcher.SmartPolicy {
	if strings.TrimSpace(pol.TargetResolution) == "" {
		pol.TargetResolution = "2160p"
	}
	if strings.TrimSpace(pol.TargetSource) == "" {
		pol.TargetSource = "web-dl"
	}
	if pol.MovieWaitHours < 0 {
		pol.MovieWaitHours = 0
	}
	if pol.EpisodeWaitHours < 0 {
		pol.EpisodeWaitHours = 0
	}
	if len(pol.WatchableLanguages) == 0 {
		if mem != nil && len(mem.WatchableLanguages) > 0 {
			pol.WatchableLanguages = append([]string{}, mem.WatchableLanguages...)
		} else {
			pol.WatchableLanguages = []string{"zh"}
		}
	}
	return pol
}

func smartPolicyCriteriaChanged(prev, next matcher.SmartPolicy) bool {
	if !strings.EqualFold(prev.TargetResolution, next.TargetResolution) ||
		!strings.EqualFold(prev.TargetSource, next.TargetSource) ||
		prev.StrictResolution != next.StrictResolution ||
		prev.ExcludeDVP5 != next.ExcludeDVP5 {
		return true
	}
	if len(prev.WatchableLanguages) != len(next.WatchableLanguages) {
		return true
	}
	for i := range prev.WatchableLanguages {
		if !strings.EqualFold(strings.TrimSpace(prev.WatchableLanguages[i]), strings.TrimSpace(next.WatchableLanguages[i])) {
			return true
		}
	}
	return false
}

// refreshWaitingUnitsOnPolicyChange recalculates or resets waiting/awaiting_subtitles units
// immediately when the user edits a subscription's selection mode or smart policy.
func (s *Service) refreshWaitingUnitsOnPolicyChange(sub *database.Subscription, media *database.MediaItem, prevMode, prevSmartJSON string) {
	wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
	if err != nil || len(wanted) == 0 {
		return
	}
	now := s.now()
	importLead := estimateImportLeadTime(wanted)

	var prevPol, nextPol matcher.SmartPolicy
	if prevSmartJSON != "" {
		_ = json.Unmarshal([]byte(prevSmartJSON), &prevPol)
	}
	if sub.SmartPolicyJSON != "" {
		_ = json.Unmarshal([]byte(sub.SmartPolicyJSON), &nextPol)
	}

	fullReset := sub.SelectionMode != database.SelectionModeSmart ||
		prevMode != database.SelectionModeSmart ||
		smartPolicyCriteriaChanged(prevPol, nextPol)

	waitHrs := nextPol.EpisodeWaitHours
	if media.Kind == "movie" {
		waitHrs = nextPol.MovieWaitHours
	}

	for _, w := range wanted {
		if w.Status != database.WantedStatusWaiting && w.Status != database.WantedStatusAwaitingSubtitles {
			continue
		}
		if fullReset || (w.Status == database.WantedStatusWaiting && (waitHrs <= 0 || isBackfillRelease(media.Kind, w.AirDate, now))) {
			_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
				"status":               database.WantedStatusWanted,
				"selection_state_json": "",
				"next_search_at":       &now,
				"updated_at":           now,
			}).Error
			continue
		}
		if w.Status != database.WantedStatusWaiting {
			continue
		}
		sel := decodeSelectionState(w.SelectionStateJSON)
		if sel == nil || sel.AnchorAt == nil || sel.AnchorAt.IsZero() {
			_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
				"status":               database.WantedStatusWanted,
				"selection_state_json": "",
				"next_search_at":       &now,
				"updated_at":           now,
			}).Error
			continue
		}
		deadline := sel.AnchorAt.UTC().Add(time.Duration(waitHrs) * time.Hour)
		if sel.Prediction != nil && !sel.Prediction.End.IsZero() && sel.Prediction.End.Before(deadline) {
			deadline = sel.Prediction.End.UTC()
		}
		if !now.Before(deadline) {
			_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
				"status":               database.WantedStatusWanted,
				"selection_state_json": "",
				"next_search_at":       &now,
				"updated_at":           now,
			}).Error
			continue
		}
		expImport := deadline.Add(importLead)
		sel.WaitUntil = &deadline
		sel.ExpectedImportAt = &expImport
		if sel.Prediction == nil {
			sel.Reason = fmt.Sprintf("当前最优可看源为 %s，等待目标 %s %s（默认预算至 %s）",
				sel.BestCandidateQuality, nextPol.TargetResolution, strings.ToUpper(nextPol.TargetSource), deadline.Local().Format("01-02 15:04"))
		}
		nextCheck := now.Add(30 * time.Minute)
		if deadline.Before(nextCheck) {
			nextCheck = deadline
		}
		_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
			"selection_state_json": encodeSelectionState(sel),
			"next_search_at":       &nextCheck,
			"updated_at":           now,
		}).Error
	}
}

func buildSmartExplanation(media *database.MediaItem, pol matcher.SmartPolicy) string {
	waitHours := pol.EpisodeWaitHours
	if media.Kind == "movie" {
		waitHours = pol.MovieWaitHours
	}
	langNote := "原声可直接观看，无需额外等字幕"
	if media.OriginalLanguage != "" && !matcher.Watchable(matcher.MediaIdentity{OriginalLanguage: media.OriginalLanguage}, matcher.ParsedCandidate{}, pol.WatchableLanguages) {
		langNote = fmt.Sprintf("外语片（%s），自动开启防生肉保护，必须等待 %s 字幕/配音", strings.ToUpper(media.OriginalLanguage), strings.Join(pol.WatchableLanguages, "/"))
	}
	if waitHours <= 0 {
		return fmt.Sprintf("%s；目标偏好 %s %s，已关闭等待预算（发现可看源立即入云，后续按洗版策略自动升级）。", langNote, pol.TargetResolution, strings.ToUpper(pol.TargetSource))
	}
	return fmt.Sprintf("%s；目标偏好 %s %s，新片未达目标前最多等待 %d 小时（已播老片直接入云）。", langNote, pol.TargetResolution, strings.ToUpper(pol.TargetSource), waitHours)
}

func buildEpisodeNameMap(seasons []database.MediaSeason) map[unitKey]string {
	out := make(map[unitKey]string)
	for _, sc := range seasons {
		if sc.SeasonNumber <= 0 {
			continue
		}
		for _, ep := range parseSeasonEpisodes(sc.EpisodesJSON) {
			if ep.Number > 0 && strings.TrimSpace(ep.Name) != "" {
				out[unitKey{Season: sc.SeasonNumber, Episode: ep.Number}] = strings.TrimSpace(ep.Name)
			}
		}
	}
	return out
}

func buildSubscriptionSummary(
	sub database.Subscription,
	media database.MediaItem,
	seasons []database.MediaSeason,
	inScopeWanted []database.SubscriptionWantedItem,
	ruleNames map[uint]string,
	todayStr string,
) SubscriptionSummary {
	total := len(inScopeWanted)
	fulfilled := 0
	waiting := 0
	missing := 0
	upgrading := 0
	var nextExpectedImport *time.Time
	var nextEpisode *NextEpisodeSummary
	epNames := buildEpisodeNameMap(seasons)
	for _, w := range inScopeWanted {
		sel := decodeSelectionState(w.SelectionStateJSON)
		if sel != nil && sel.UpgradePending {
			upgrading++
		}
		if sel != nil && sel.ExpectedImportAt != nil && !sel.ExpectedImportAt.IsZero() &&
			(w.Status == database.WantedStatusWaiting || w.Status == database.WantedStatusAwaitingSubtitles) {
			if nextExpectedImport == nil || sel.ExpectedImportAt.Before(*nextExpectedImport) {
				ts := sel.ExpectedImportAt.UTC()
				nextExpectedImport = &ts
			}
		}
		airDate := strings.TrimSpace(w.AirDate)
		if w.Status != database.WantedStatusFulfilled && airDate != "" && (todayStr == "" || airDate >= todayStr) {
			if nextEpisode == nil ||
				airDate < nextEpisode.AirDate ||
				(airDate == nextEpisode.AirDate && (w.SeasonNumber < nextEpisode.SeasonNumber ||
					(w.SeasonNumber == nextEpisode.SeasonNumber && w.EpisodeNumber < nextEpisode.EpisodeNumber))) {
				nextEpisode = &NextEpisodeSummary{
					SeasonNumber:  w.SeasonNumber,
					EpisodeNumber: w.EpisodeNumber,
					Name:          epNames[unitKey{Season: w.SeasonNumber, Episode: w.EpisodeNumber}],
					AirDate:       airDate,
				}
			}
		}
		switch w.Status {
		case database.WantedStatusFulfilled:
			fulfilled++
		case database.WantedStatusWaiting, database.WantedStatusAwaitingSubtitles:
			waiting++
		default:
			missing++
		}
	}
	ruleName := ""
	if sub.RuleSetID != nil {
		ruleName = ruleNames[*sub.RuleSetID]
	}
	order := unmarshalStringSlice(sub.DeliveryOrderJSON)
	if len(order) == 0 {
		order = append([]string{}, DefaultDeliveryOrder...)
	}
	return SubscriptionSummary{
		ID:                   sub.ID,
		MediaItemID:          sub.MediaItemID,
		Kind:                 media.Kind,
		TMDBID:               media.TMDBID,
		Title:                media.Title,
		OriginalTitle:        media.OriginalTitle,
		Year:                 media.Year,
		PosterPath:           media.PosterPath,
		MediaStatus:          media.Status,
		Status:               sub.Status,
		SelectionMode:        sub.SelectionMode,
		RuleSetID:            sub.RuleSetID,
		RuleSetName:          ruleName,
		TargetStorageID:      sub.TargetStorageID,
		PlaybackStorageID:    sub.PlaybackStorageID,
		DeliveryOrder:        order,
		UpgradeEnabled:       sub.UpgradeEnabled,
		FollowFuture:         sub.FollowFuture,
		TotalUnits:           total,
		FulfilledUnits:       fulfilled,
		WaitingUnits:         waiting,
		MissingUnits:         missing,
		UpgradingUnits:       upgrading,
		NextExpectedImportAt: nextExpectedImport,
		NextEpisode:          nextEpisode,
		PendingHints:         PendingEpisodeHints(&sub, seasons),
		LastActivityAt:       sub.LastActivityAt,
		CreatedAt:            sub.CreatedAt,
	}
}

func mediaIdentityFromDB(media *database.MediaItem, seasons []database.MediaSeason) matcher.MediaIdentity {
	sNames := make(map[int]string, len(seasons))
	for _, sc := range seasons {
		if sc.SeasonNumber > 0 && sc.Name != "" {
			sNames[sc.SeasonNumber] = sc.Name
		}
	}
	return matcher.MediaIdentity{
		Kind:             media.Kind,
		TMDBID:           media.TMDBID,
		IMDbID:           media.IMDbID,
		DoubanID:         media.DoubanID,
		Title:            media.Title,
		OriginalTitle:    media.OriginalTitle,
		Year:             media.Year,
		OriginalLanguage: media.OriginalLanguage,
		OriginCountries:  unmarshalStringSlice(media.OriginCountriesJSON),
		GenreIDs:         unmarshalIntSlice(media.GenreIDsJSON),
		Aliases:          unmarshalStringSlice(media.AliasesJSON),
		SeasonNames:      sNames,
	}
}

func decodeSmartMemory(row *database.SmartSubscriptionMemory) *SmartMemoryView {
	view := &SmartMemoryView{
		WatchableLanguages: unmarshalStringSlice(row.WatchableLanguagesJSON),
		Defaults:           matcher.DefaultSmartPolicy(),
		Habits:             []SmartHabit{},
		Revision:           row.Revision,
	}
	if len(view.WatchableLanguages) == 0 {
		view.WatchableLanguages = []string{"zh"}
	}
	if strings.TrimSpace(row.DefaultsJSON) != "" {
		_ = json.Unmarshal([]byte(row.DefaultsJSON), &view.Defaults)
	}
	view.Defaults.WatchableLanguages = append([]string{}, view.WatchableLanguages...)
	if strings.TrimSpace(row.HabitsJSON) != "" {
		_ = json.Unmarshal([]byte(row.HabitsJSON), &view.Habits)
	}
	return view
}

func decodeRuleSetStrict(row database.SubscriptionRuleSet) (RuleSetView, error) {
	var scope matcher.RuleScope
	var spec matcher.RuleSetSpec
	var ladder []string
	if s := strings.TrimSpace(row.MatchRulesJSON); s != "" && s != "{}" {
		if err := json.Unmarshal([]byte(s), &scope); err != nil {
			return RuleSetView{}, fmt.Errorf("match_rules_json: %w", err)
		}
	}
	if s := strings.TrimSpace(row.SpecJSON); s != "" && s != "{}" {
		if err := json.Unmarshal([]byte(s), &spec); err != nil {
			return RuleSetView{}, fmt.Errorf("spec_json: %w", err)
		}
	}
	if s := strings.TrimSpace(row.UpgradeLadderJSON); s != "" && s != "[]" {
		if err := json.Unmarshal([]byte(s), &ladder); err != nil {
			return RuleSetView{}, fmt.Errorf("upgrade_ladder_json: %w", err)
		}
	}
	if len(ladder) == 0 {
		ladder = []string{"resolution", "source"}
	}
	return RuleSetView{
		ID:             row.ID,
		Name:           row.Name,
		IsDefault:      row.IsDefault,
		Priority:       row.Priority,
		Scope:          scope,
		Spec:           spec,
		UpgradeEnabled: row.UpgradeEnabled,
		UpgradeLadder:  ladder,
		UpdatedAt:      row.UpdatedAt,
	}, nil
}

func decodeRuleSet(row database.SubscriptionRuleSet) RuleSetView {
	view, err := decodeRuleSetStrict(row)
	if err == nil {
		return view
	}
	return RuleSetView{
		ID:             row.ID,
		Name:           row.Name,
		IsDefault:      row.IsDefault,
		Priority:       row.Priority,
		UpgradeEnabled: row.UpgradeEnabled,
		UpgradeLadder:  []string{"resolution", "source"},
		UpdatedAt:      row.UpdatedAt,
	}
}

func mustMarshalJSON(v any, fallback string) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return fallback
	}
	return string(b)
}

func unmarshalStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func unmarshalIntSlice(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []int
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func unmarshalEpisodeCaps(raw string) map[int]EpisodeCap {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out map[int]EpisodeCap
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func unmarshalEpisodeFloors(raw string) map[int]int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out map[int]int
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func unmarshalEpisodeEvidence(raw string) map[int]EpisodeEvidence {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out map[int]EpisodeEvidence
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func unmarshalPinnedShares(raw string) []PinnedShare {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []PinnedShare
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func sliceContainsFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func sliceContainsInt(list []int, target int) bool {
	for _, n := range list {
		if n == target {
			return true
		}
	}
	return false
}
