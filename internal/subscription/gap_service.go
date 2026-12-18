package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
)

const (
	maxEpisodeFloor         = 2000
	defaultMovieGraceDays   = 7
	defaultFutureGraceHours = 6
)

// ExpectedUnit is one atomic unit produced by expanding expected set E.
type ExpectedUnit struct {
	SeasonNumber  int
	EpisodeNumber int
	AirDate       string
	IsPlaceholder bool
}

type unitKey struct {
	Season  int
	Episode int
}

// ComputeExpectedUnits expands E = (selected seasons ∩ EpisodeCap[s] ∪ EpisodeFloor[s]) for TV,
// or a single (0, 0) unit for movies.
func ComputeExpectedUnits(
	media *database.MediaItem,
	seasons []database.MediaSeason,
	selectedSeasons []int,
	followFuture bool,
	caps map[int]EpisodeCap,
	floors map[int]int,
	today time.Time,
) []ExpectedUnit {
	if media.Kind == "movie" {
		return []ExpectedUnit{{SeasonNumber: 0, EpisodeNumber: 0, AirDate: media.ReleaseDate}}
	}

	seasonMap := make(map[int]database.MediaSeason, len(seasons))
	for _, sc := range seasons {
		if sc.SeasonNumber > 0 {
			seasonMap[sc.SeasonNumber] = sc
		}
	}

	targetSeasons := make(map[int]bool)
	for _, sn := range selectedSeasons {
		if sn > 0 {
			targetSeasons[sn] = true
		}
	}
	// If followFuture is enabled and no explicit seasons selected, include any season with future/unaired episodes
	// or the latest airing season.
	if followFuture {
		todayStr := today.Format("2006-01-02")
		for _, sc := range seasons {
			if sc.SeasonNumber <= 0 {
				continue
			}
			if sc.AirDate != "" && sc.AirDate >= todayStr {
				targetSeasons[sc.SeasonNumber] = true
				continue
			}
			for _, ep := range parseSeasonEpisodes(sc.EpisodesJSON) {
				if ep.AirDate == "" || ep.AirDate >= todayStr {
					targetSeasons[sc.SeasonNumber] = true
					break
				}
			}
		}
	}
	// Always include seasons explicitly given a floor.
	for sn, fl := range floors {
		if sn > 0 && fl > 0 {
			targetSeasons[sn] = true
		}
	}
	// If still empty for a TV show, default to all known seasons > 0.
	if len(targetSeasons) == 0 && len(selectedSeasons) == 0 && !followFuture {
		for _, sc := range seasons {
			if sc.SeasonNumber > 0 {
				targetSeasons[sc.SeasonNumber] = true
			}
		}
	}

	sortedSeasons := make([]int, 0, len(targetSeasons))
	for sn := range targetSeasons {
		sortedSeasons = append(sortedSeasons, sn)
	}
	sort.Ints(sortedSeasons)

	var units []ExpectedUnit
	for _, sn := range sortedSeasons {
		sc, hasSeason := seasonMap[sn]
		epMap := map[int]EpisodeSchedule{}
		maxKnown := 0
		if hasSeason {
			for _, ep := range parseSeasonEpisodes(sc.EpisodesJSON) {
				epMap[ep.Number] = ep
				if ep.Number > maxKnown {
					maxKnown = ep.Number
				}
			}
			if sc.EpisodeCount > maxKnown {
				maxKnown = sc.EpisodeCount
			}
		}
		if fl := floors[sn]; fl > maxKnown {
			if fl > maxEpisodeFloor {
				fl = maxEpisodeFloor
			}
			maxKnown = fl
		}
		if maxKnown == 0 {
			continue
		}
		capWin, hasCap := caps[sn]
		for epNum := 1; epNum <= maxKnown; epNum++ {
			if hasCap && !capWin.Covers(epNum) {
				continue
			}
			epSched, known := epMap[epNum]
			units = append(units, ExpectedUnit{
				SeasonNumber:  sn,
				EpisodeNumber: epNum,
				AirDate:       epSched.AirDate,
				IsPlaceholder: !known,
			})
		}
	}
	return units
}

// ScheduleNextSearchAt returns schedule-aware initial next_search_at so unreleased items do not burn source QPS.
func ScheduleNextSearchAt(now time.Time, kind string, unit ExpectedUnit, movieGraceDays int) *time.Time {
	if movieGraceDays <= 0 {
		movieGraceDays = defaultMovieGraceDays
	}
	airStr := strings.TrimSpace(unit.AirDate)
	if airStr == "" {
		if kind == "movie" {
			// Unscheduled movie -> nil (wait for metadata refresh).
			return nil
		}
		// Placeholder episode from episode_floor or unknown air date on active season -> searchable immediately.
		t := now
		return &t
	}
	airTime, err := time.Parse("2006-01-02", airStr)
	if err != nil {
		t := now
		return &t
	}
	if kind == "movie" {
		target := airTime.Add(time.Duration(movieGraceDays) * 24 * time.Hour)
		if target.Before(now) {
			t := now
			return &t
		}
		return &target
	}
	target := airTime.Add(defaultFutureGraceHours * time.Hour)
	if target.Before(now) {
		t := now
		return &t
	}
	return &target
}

// ReconcileSubscription materializes E into subscription_wanted_items via non-destructive diff,
// reconciles against EmbyShadowEpisode, and recomputes derived subscription status.
func (s *Service) ReconcileSubscription(sub *database.Subscription, media *database.MediaItem, seasons []database.MediaSeason) ([]database.SubscriptionWantedItem, error) {
	now := s.now()
	selectedSeasons := unmarshalIntSlice(sub.SeasonsJSON)
	caps := unmarshalEpisodeCaps(sub.EpisodeCapsJSON)
	floors := unmarshalEpisodeFloors(sub.EpisodeFloorsJSON)

	expected := ComputeExpectedUnits(media, seasons, selectedSeasons, sub.FollowFuture, caps, floors, now)
	expectedMap := make(map[unitKey]ExpectedUnit, len(expected))
	for _, u := range expected {
		expectedMap[unitKey{Season: u.SeasonNumber, Episode: u.EpisodeNumber}] = u
	}

	existingRows, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
	if err != nil {
		return nil, err
	}
	existingMap := make(map[unitKey]database.SubscriptionWantedItem, len(existingRows))
	for _, row := range existingRows {
		existingMap[unitKey{Season: row.SeasonNumber, Episode: row.EpisodeNumber}] = row
	}

	// Load Emby shadow episodes for TV shows and Emby library lookup for movies,
	// plus successful OrganizerRecords so already-organized media are never re-downloaded.
	embyOwned := map[unitKey]database.EmbyShadowEpisode{}
	if media.Kind == "tv" && s.store.EmbyShadowEpisodes != nil {
		if shadowEps, err := s.store.EmbyShadowEpisodes.ListEpisodes(s.store.DB, media.TMDBID, 0); err == nil {
			for _, ep := range shadowEps {
				embyOwned[unitKey{Season: ep.SeasonNumber, Episode: ep.EpisodeNumber}] = ep
			}
		}
	} else if media.Kind == "movie" && media.TMDBID > 0 {
		if lookup, ok := s.delivery.(LibraryLookupBackend); ok && lookup != nil {
			lookupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			exists, lErr := lookup.MovieInEmbyLibrary(lookupCtx, media.TMDBID)
			cancel()
			if lErr == nil && exists {
				embyOwned[unitKey{Season: 0, Episode: 0}] = database.EmbyShadowEpisode{
					TMDBID: media.TMDBID,
				}
			}
		}
	}

	orgOwned := map[unitKey]string{}
	if media.TMDBID > 0 && s.store.DB != nil && s.store.DB.Migrator().HasTable(&database.OrganizerRecord{}) {
		var orgRows []database.OrganizerRecord
		if err := s.store.DB.Where("tmdb_id = ? AND media_type = ? AND status = ?", media.TMDBID, media.Kind, "success").
			Order("updated_at DESC, id DESC").Limit(500).Find(&orgRows).Error; err == nil {
			for _, rec := range orgRows {
				p := strings.TrimSpace(rec.CurrentPath)
				if p == "" {
					p = strings.TrimSpace(rec.TargetPath)
				}
				if media.Kind == "movie" {
					k := unitKey{Season: 0, Episode: 0}
					if _, exists := orgOwned[k]; !exists {
						orgOwned[k] = p
					}
				} else if rec.Season >= 0 && rec.Episode > 0 {
					k := unitKey{Season: rec.Season, Episode: rec.Episode}
					if _, exists := orgOwned[k]; !exists {
						orgOwned[k] = p
					}
				}
			}
		}
	}

	graceDays := s.movieGraceDays()
	var toSave []database.SubscriptionWantedItem

	// 1. Update existing items (toggle in_scope without rolling back state/history).
	for key, row := range existingMap {
		u, inExpected := expectedMap[key]
		changed := false
		if row.InScope != inExpected {
			row.InScope = inExpected
			changed = true
		}
		if inExpected && u.AirDate != "" && row.AirDate != u.AirDate {
			row.AirDate = u.AirDate
			if row.Status == database.WantedStatusWanted {
				row.NextSearchAt = ScheduleNextSearchAt(now, media.Kind, u, graceDays)
			}
			changed = true
		}
		if inExpected && row.Status == database.WantedStatusWanted {
			if sh, owned := embyOwned[key]; owned {
				row.Status = database.WantedStatusFulfilled
				row.EmbySynced = true
				if sh.Path != "" {
					row.CurrentFilePath = sh.Path
				}
				row.FulfilledAt = &now
				changed = true
			} else if orgPath, owned := orgOwned[key]; owned {
				row.Status = database.WantedStatusFulfilled
				if orgPath != "" {
					row.CurrentFilePath = orgPath
				}
				row.FulfilledAt = &now
				changed = true
			}
		} else if inExpected && row.Status == database.WantedStatusFulfilled && !row.EmbySynced {
			if sh, owned := embyOwned[key]; owned {
				row.EmbySynced = true
				if row.CurrentFilePath == "" && sh.Path != "" {
					row.CurrentFilePath = sh.Path
				}
				changed = true
			}
		}
		if changed {
			toSave = append(toSave, row)
		}
	}

	// 2. Create missing expected items.
	for _, u := range expected {
		key := unitKey{Season: u.SeasonNumber, Episode: u.EpisodeNumber}
		if _, exists := existingMap[key]; exists {
			continue
		}
		row := database.SubscriptionWantedItem{
			SubscriptionID: sub.ID,
			MediaItemID:    media.ID,
			Kind:           media.Kind,
			SeasonNumber:   u.SeasonNumber,
			EpisodeNumber:  u.EpisodeNumber,
			InScope:        true,
			AirDate:        u.AirDate,
			Status:         database.WantedStatusWanted,
			NextSearchAt:   ScheduleNextSearchAt(now, media.Kind, u, graceDays),
		}
		if sh, owned := embyOwned[key]; owned {
			row.Status = database.WantedStatusFulfilled
			row.EmbySynced = true
			row.CurrentFilePath = sh.Path
			row.FulfilledAt = &now
		} else if orgPath, owned := orgOwned[key]; owned {
			row.Status = database.WantedStatusFulfilled
			row.CurrentFilePath = orgPath
			row.FulfilledAt = &now
		}
		toSave = append(toSave, row)
	}

	if len(toSave) > 0 {
		if err := s.store.Subscriptions.SaveWantedItems(s.store.DB, toSave); err != nil {
			return nil, err
		}
	}

	allWanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
	if err != nil {
		return nil, err
	}

	// 3. Recompute derived subscription status (never touches paused).
	if err := s.RecomputeSubscriptionStatus(sub, media, seasons, allWanted); err != nil {
		return nil, err
	}
	// 4. Sync episode schedule obligations (with reschedule tracking) & movie phased schedule.
	s.SyncScheduleObligations(sub, media, seasons, allWanted)
	return allWanted, nil
}

// ReconcileAllActiveSubscriptions reconciles every non-paused subscription against Emby
// shadow/library state and OrganizerRecords (called after Emby shadow sync or webhooks).
func (s *Service) ReconcileAllActiveSubscriptions(ctx context.Context) (int, error) {
	if s == nil || s.store == nil || s.store.DB == nil {
		return 0, nil
	}
	subs, err := s.store.Subscriptions.ListSubscriptions(s.store.DB, "")
	if err != nil {
		return 0, err
	}
	reconciled := 0
	for i := range subs {
		if ctx != nil && ctx.Err() != nil {
			return reconciled, ctx.Err()
		}
		sub := &subs[i]
		if sub.Status == database.SubscriptionStatusPaused {
			continue
		}
		media, mErr := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
		if mErr != nil || media == nil {
			continue
		}
		seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
		if _, rErr := s.ReconcileSubscription(sub, media, seasons); rErr == nil {
			reconciled++
		}
	}
	return reconciled, nil
}

// RecomputeSubscriptionStatus enforces Invariant #4:
// status between active/completed is strictly derived from in_scope wanted items + pending episode hints; paused is untouched.
func (s *Service) RecomputeSubscriptionStatus(
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	wanted []database.SubscriptionWantedItem,
) error {
	if sub.Status == database.SubscriptionStatusPaused {
		return nil
	}
	hasOpen := false
	inScopeCount := 0
	for _, w := range wanted {
		if !w.InScope {
			continue
		}
		inScopeCount++
		if w.Status != database.WantedStatusFulfilled {
			hasOpen = true
			break
		}
	}
	hints := PendingEpisodeHints(sub, seasons)
	isOngoingTV := media.Kind == "tv" && sub.FollowFuture && isOngoingMediaStatus(media.Status)

	nextStatus := database.SubscriptionStatusCompleted
	if hasOpen || len(hints) > 0 || isOngoingTV || inScopeCount == 0 {
		nextStatus = database.SubscriptionStatusActive
	}
	if sub.Status != nextStatus {
		sub.Status = nextStatus
		return s.store.Subscriptions.SaveSubscription(s.store.DB, sub)
	}
	return nil
}

func isOngoingMediaStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "returning series", "in production", "planned":
		return true
	default:
		return false
	}
}

// PendingEpisodeHints returns un-dismissed hints where site/douban evidence exceeds TMDB known episode count.
func PendingEpisodeHints(sub *database.Subscription, seasons []database.MediaSeason) []EpisodeHint {
	evidence := unmarshalEpisodeEvidence(sub.EpisodeEvidenceJSON)
	if len(evidence) == 0 {
		return nil
	}
	knownMax := seasonKnownMax(seasons)
	floors := unmarshalEpisodeFloors(sub.EpisodeFloorsJSON)
	var hints []EpisodeHint
	for sn, ev := range evidence {
		suggested := ev.SiteEpisode
		if ev.DoubanCount > suggested {
			suggested = ev.DoubanCount
		}
		if suggested <= 0 {
			continue
		}
		currentCap := knownMax[sn]
		if fl := floors[sn]; fl > currentCap {
			currentCap = fl
		}
		if suggested <= currentCap {
			continue
		}
		if ev.DismissedMax >= suggested {
			continue
		}
		hints = append(hints, EpisodeHint{
			SeasonNumber: sn,
			KnownCount:   knownMax[sn],
			Floor:        floors[sn],
			Suggested:    suggested,
			SiteEpisode:  ev.SiteEpisode,
			SiteTitle:    ev.SiteTitle,
			DoubanCount:  ev.DoubanCount,
		})
	}
	sort.Slice(hints, func(i, j int) bool { return hints[i].SeasonNumber < hints[j].SeasonNumber })
	return hints
}

// RecordEpisodeEvidence records observed episode numbers higher than TMDB without mutating E automatically.
func (s *Service) RecordEpisodeEvidence(subscriptionID uint, seasonNumber, siteEp int, siteTitle string, doubanCount int) error {
	if seasonNumber <= 0 || (siteEp <= 0 && doubanCount <= 0) {
		return nil
	}
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
	if err != nil {
		return err
	}
	media, err := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID)
	if err != nil {
		return err
	}
	seasons, err := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
	if err != nil {
		return err
	}
	evidence := unmarshalEpisodeEvidence(sub.EpisodeEvidenceJSON)
	if evidence == nil {
		evidence = map[int]EpisodeEvidence{}
	}
	ev := evidence[seasonNumber]
	if siteEp > ev.SiteEpisode {
		ev.SiteEpisode = siteEp
		ev.SiteTitle = siteTitle
	}
	if doubanCount > ev.DoubanCount {
		ev.DoubanCount = doubanCount
	}
	evidence[seasonNumber] = ev
	sub.EpisodeEvidenceJSON = mustMarshalJSON(evidence, "{}")
	if err := s.store.Subscriptions.SaveSubscription(s.store.DB, sub); err != nil {
		return err
	}
	wanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, false)
	if err != nil {
		return err
	}
	return s.RecomputeSubscriptionStatus(sub, media, seasons, wanted)
}

// ApplyEpisodeFloor either confirms a user-approved floor (expanding placeholder wanted items) or dismisses the hint.
func (s *Service) ApplyEpisodeFloor(subscriptionID uint, seasonNumber, floor int, dismiss bool) (*SubscriptionDetail, error) {
	if seasonNumber <= 0 {
		return nil, fmt.Errorf("无效季号")
	}
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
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

	if dismiss {
		evidence := unmarshalEpisodeEvidence(sub.EpisodeEvidenceJSON)
		if evidence != nil {
			if ev, ok := evidence[seasonNumber]; ok {
				maxSug := ev.SiteEpisode
				if ev.DoubanCount > maxSug {
					maxSug = ev.DoubanCount
				}
				ev.DismissedMax = maxSug
				ev.DismissedAt = s.now().Format(time.RFC3339)
				evidence[seasonNumber] = ev
				sub.EpisodeEvidenceJSON = mustMarshalJSON(evidence, "{}")
			}
		}
	} else {
		if floor <= 0 || floor > maxEpisodeFloor {
			return nil, fmt.Errorf("集数下限需在 1-%d 之间", maxEpisodeFloor)
		}
		floors := unmarshalEpisodeFloors(sub.EpisodeFloorsJSON)
		if floors == nil {
			floors = map[int]int{}
		}
		floors[seasonNumber] = floor
		sub.EpisodeFloorsJSON = mustMarshalJSON(floors, "{}")
	}

	if err := s.store.Subscriptions.SaveSubscription(s.store.DB, sub); err != nil {
		return nil, err
	}
	if _, err := s.ReconcileSubscription(sub, media, seasons); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("忽略第 %d 季超集提示", seasonNumber)
	if !dismiss {
		summary = fmt.Sprintf("确认第 %d 季至少 %d 集，已展开占位追踪工单", seasonNumber, floor)
	}
	_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
		SubscriptionID: sub.ID,
		EventType:      "episode_floor",
		Summary:        summary,
	})
	return s.GetSubscriptionDetail(sub.ID)
}

func seasonKnownMax(seasons []database.MediaSeason) map[int]int {
	out := make(map[int]int, len(seasons))
	for _, sc := range seasons {
		m := sc.EpisodeCount
		for _, ep := range parseSeasonEpisodes(sc.EpisodesJSON) {
			if ep.Number > m {
				m = ep.Number
			}
		}
		if sc.SeasonNumber > 0 {
			out[sc.SeasonNumber] = m
		}
	}
	return out
}

func parseSeasonEpisodes(raw string) []EpisodeSchedule {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var eps []EpisodeSchedule
	_ = json.Unmarshal([]byte(raw), &eps)
	return eps
}
