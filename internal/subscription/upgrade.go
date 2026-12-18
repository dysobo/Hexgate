package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/subscription/matcher"
)

// OrganizingPollReport summarizes one pass verifying organizing MediaPipelineJobs
// and finalizing safe upgrade deletions into PendingDeletion.
type OrganizingPollReport struct {
	Checked          int      `json:"checked"`
	Fulfilled        int      `json:"fulfilled"`
	UpgradesRecycled int      `json:"upgrades_recycled"`
	Reverted         int      `json:"reverted"`
	Warnings         []string `json:"warnings,omitempty"`
}

// PollOrganizingWanted checks all wanted items currently waiting on a MediaPipelineJob
// (status="organizing"). Once Cloud Organizer + STRM succeed, the item becomes fulfilled and
// any superseded cloud file from an upgrade is safely queued into PendingDeletion.
// If the pipeline fails during an upgrade, the unit cleanly reverts to its previous fulfilled baseline.
func (s *Service) PollOrganizingWanted(ctx context.Context) (*OrganizingPollReport, error) {
	rep := &OrganizingPollReport{}
	upgrader, ok := s.delivery.(UpgradeDeliveryBackend)
	if !ok || upgrader == nil {
		return rep, nil
	}
	items, err := s.store.Subscriptions.ListWantedByStatus(s.store.DB, database.WantedStatusOrganizing, 200)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return rep, nil
	}

	touchedSubs := map[uint]bool{}
	now := s.now()

	subStatusCache := make(map[uint]string)
	for i := range items {
		w := items[i]
		if w.PipelineJobID == nil || *w.PipelineJobID == 0 {
			continue
		}
		subStatus, cached := subStatusCache[w.SubscriptionID]
		if !cached {
			if sub, sErr := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, w.SubscriptionID); sErr == nil && sub != nil {
				subStatus = sub.Status
			} else {
				subStatus = "deleted"
			}
			subStatusCache[w.SubscriptionID] = subStatus
		}
		if subStatus == database.SubscriptionStatusPaused || subStatus == "deleted" {
			continue
		}
		rep.Checked++
		state, cErr := upgrader.CheckMediaPipelineJob(ctx, *w.PipelineJobID)
		if cErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("查询整理流水线 #%d 失败: %v", *w.PipelineJobID, cErr))
			continue
		}

		sel := decodeSelectionState(w.SelectionStateJSON)
		rollbackUnit := func(reason string, blacklistAttempt bool) {
			if blacklistAttempt && w.ActiveAttemptID != nil && *w.ActiveAttemptID > 0 {
				failMsg := strings.TrimSpace(reason)
				if failMsg == "" {
					failMsg = "媒体流水线整理/STRM 失败"
				}
				_ = s.store.DB.Model(&database.SubscriptionAttempt{}).
					Where("id = ?", *w.ActiveAttemptID).
					Updates(map[string]any{
						"status":         database.AttemptStatusFailed,
						"blacklisted":    true,
						"failure_reason": failMsg,
						"updated_at":     now,
					}).Error
			}
			if sel != nil && sel.UpgradePending && sel.UpgradeFromQuality != nil {
				// Safe zero-loss rollback: restore previous fulfilled baseline, old cloud file untouched.
				oldQualJSON, _ := sel.UpgradeFromQuality.MarshalFullJSON()
				updates := map[string]any{
					"status":               database.WantedStatusFulfilled,
					"current_storage_id":   sel.UpgradeFromStorageID,
					"current_file_path":    sel.UpgradeFromFilePath,
					"current_quality_json": oldQualJSON,
					"selection_state_json": "",
					"active_attempt_id":    nil,
					"pipeline_job_id":      nil,
					"updated_at":           now,
				}
				_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(updates).Error
				rep.Reverted++
				touchedSubs[w.SubscriptionID] = true
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: w.SubscriptionID,
					WantedItemID:   &w.ID,
					EventType:      "upgrade_failed_reverted",
					Summary:        fmt.Sprintf("洗版整理/STRM 失败（%s），已无损回退保留原云端版本，旧文件未受影响", reason),
				})
			} else {
				_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
					"status":            database.WantedStatusWanted,
					"active_attempt_id": nil,
					"pipeline_job_id":   nil,
					"next_search_at":    &now,
					"updated_at":        now,
				}).Error
				rep.Reverted++
				touchedSubs[w.SubscriptionID] = true
			}
		}

		switch strings.ToLower(strings.TrimSpace(state.Status)) {
		case database.MediaPipelineStatusSucceeded:
			// Safety guard for upgrades: if the pipeline ran the organizer but produced zero
			// organized target files, NEVER treat the staging directory as the new file and
			// NEVER enqueue the existing healthy file for deletion.
			pickedPath := ""
			if len(state.OrganizedPaths) > 0 {
				pickedPath = pickOrganizedPathForUnit(w, state.OrganizedPaths)
			}
			if sel != nil && sel.UpgradePending && state.UsedOrganizer && pickedPath == "" {
				warnMsg := fmt.Sprintf("洗版流水线 #%d 未产生新的已整理文件，已中止旧文件回收并回退保留原版本", *w.PipelineJobID)
				rep.Warnings = append(rep.Warnings, warnMsg)
				rollbackUnit(warnMsg, true)
				continue
			}

			newPath := w.CurrentFilePath
			if pickedPath != "" {
				newPath = pickedPath
			}

			var deletionID uint
			if sel != nil && sel.UpgradePending && strings.TrimSpace(sel.UpgradeFromFilePath) != "" &&
				pickedPath != "" && !sameNormalizedCloudPath(sel.UpgradeFromFilePath, pickedPath) {
				storageID := strings.TrimSpace(sel.UpgradeFromStorageID)
				if storageID == "" {
					storageID = w.CurrentStorageID
				}
				reason := formatUpgradeDeletionReason(sel)
				delID, dErr := upgrader.EnqueueUpgradeDeletion(ctx, UpgradeDeletionRequest{
					StorageID:     storageID,
					RemotePath:    sel.UpgradeFromFilePath,
					NewRemotePath: pickedPath,
					Reason:        reason,
				})
				if dErr != nil {
					rep.Warnings = append(rep.Warnings, fmt.Sprintf("洗版旧文件入延迟回收站失败(%s): %v", sel.UpgradeFromFilePath, dErr))
				} else {
					deletionID = delID
					rep.UpgradesRecycled++
				}
			}

			var nextSelJSON string
			if sel != nil && sel.UpgradePending {
				nextSelJSON = encodeSelectionState(&WantedSelectionState{
					Phase:             "ready",
					Reason:            formatUpgradeCompletedReason(sel, deletionID),
					PendingDeletionID: deletionID,
				})
			}

			updates := map[string]any{
				"status":               database.WantedStatusFulfilled,
				"current_file_path":    newPath,
				"fulfilled_at":         &now,
				"selection_state_json": nextSelJSON,
				"updated_at":           now,
			}
			_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(updates).Error
			rep.Fulfilled++
			touchedSubs[w.SubscriptionID] = true

			if sel != nil && sel.UpgradePending {
				summary := fmt.Sprintf("洗版验证通过（Cloud STRM 就绪）：%s", formatUpgradeCompletedReason(sel, deletionID))
				_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
					SubscriptionID: w.SubscriptionID,
					WantedItemID:   &w.ID,
					EventType:      "upgrade_completed",
					Summary:        summary,
				})
			}

		case database.MediaPipelineStatusFailed, database.MediaPipelineStatusNeedsReview:
			rollbackUnit(state.ErrorMessage, true)

		case database.MediaPipelineStatusCancelled:
			rollbackUnit("流水线已被人工释放或取消", false)
		}
	}

	for subID := range touchedSubs {
		if sub, sErr := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subID); sErr == nil {
			if media, mErr := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID); mErr == nil {
				seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
				s.recomputeStatusNow(sub, media, seasons)
			}
		}
	}
	return rep, nil
}

// evaluateUpgradeCandidates scans already-fulfilled items of an upgrade-enabled subscription
// and dispatches strictly better candidates without touching existing cloud files until verified.
func (s *Service) evaluateUpgradeCandidates(
	ctx context.Context,
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	candidates []database.ResourceCandidate,
) (dispatched int, usedMethods []string, warnings []string) {
	return s.evaluateUpgradeCandidatesWithOrder(ctx, sub, media, seasons, candidates, s.effectiveDeliveryOrder(sub), true, -1)
}

func (s *Service) evaluateUpgradeCandidatesWithOrder(
	ctx context.Context,
	sub *database.Subscription,
	media *database.MediaItem,
	seasons []database.MediaSeason,
	candidates []database.ResourceCandidate,
	deliveryOrder []string,
	allowPaidLazyUnlock bool,
	maxSourceRank int,
) (dispatched int, usedMethods []string, warnings []string) {
	candidates = s.filterCandidatesForSubscription(sub, candidates)
	if !sub.UpgradeEnabled || len(candidates) == 0 || len(deliveryOrder) == 0 {
		return 0, nil, nil
	}
	sourceRankMap, _, customSourceOrder := s.subscriptionSourcePriorityMap(sub)

	allWanted, err := s.store.Subscriptions.ListWantedBySubscription(s.store.DB, sub.ID, true)
	if err != nil || len(allWanted) == 0 {
		return 0, nil, nil
	}

	var eligibleUnits []database.SubscriptionWantedItem
	curSnapByUnit := map[uint]matcher.QualitySnapshot{}
	for _, w := range allWanted {
		if w.Status != database.WantedStatusFulfilled {
			continue
		}
		if w.CurrentQualityJSON == nil || *w.CurrentQualityJSON == "" || *w.CurrentQualityJSON == "{}" {
			continue
		}
		var snap matcher.QualitySnapshot
		if err := json.Unmarshal([]byte(*w.CurrentQualityJSON), &snap); err != nil || snap.Version <= 0 {
			continue
		}
		eligibleUnits = append(eligibleUnits, w)
		curSnapByUnit[w.ID] = snap
	}
	if len(eligibleUnits) == 0 {
		return 0, nil, nil
	}

	ident := mediaIdentityFromDB(media, seasons)
	storageID := s.resolveTargetStorageID(sub)
	storageProvider := ""
	if s.delivery != nil && storageID != "" {
		storageProvider = s.delivery.StorageProvider(storageID)
	}

	var ruleView *RuleSetView
	if sub.SelectionMode == database.SelectionModeRule {
		if sub.RuleSetID == nil || *sub.RuleSetID == 0 {
			return 0, nil, []string{"订阅为规则模式但未绑定规则组，跳过洗版以避免降级为智能模式"}
		}
		rs, rErr := s.store.Subscriptions.GetRuleSetByID(s.store.DB, *sub.RuleSetID)
		if rErr != nil || rs == nil {
			return 0, nil, []string{fmt.Sprintf("加载绑定规则组 #%d 失败，跳过洗版以避免降级为智能模式: %v", *sub.RuleSetID, rErr)}
		}
		v, dErr := decodeRuleSetStrict(*rs)
		if dErr != nil {
			return 0, nil, []string{fmt.Sprintf("规则组 #%d 配置 JSON 损坏，跳过洗版: %v", rs.ID, dErr)}
		}
		ruleView = &v
	}
	smartPolicy := matcher.DefaultSmartPolicy()
	if mem, mErr := s.GetSmartMemory(); mErr == nil {
		smartPolicy = mem.Defaults
	}
	if strings.TrimSpace(sub.SmartPolicyJSON) != "" && sub.SmartPolicyJSON != "{}" {
		_ = json.Unmarshal([]byte(sub.SmartPolicyJSON), &smartPolicy)
	}
	smartPolicy.AllowUpgrade = true

	scored := make([]scoredCandidate, 0, 8)
	detailHydrations := 0
	const maxUpgradeDetailHydrations = 3
	for idx := range candidates {
		cand := candidates[idx]
		if bl, _ := s.store.Subscriptions.IsCandidateBlacklisted(s.store.DB, sub.ID, cand.Fingerprint); bl {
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
		matchedAll := matchCandidateToPendingUnits(media.Kind, cand, parsed, idMatch, seasons, eligibleUnits)
		if len(matchedAll) == 0 {
			continue
		}

		incSnap := matcher.SnapshotFromParsed(parsed)
		var verdict matcher.RuleVerdict
		if ruleView != nil {
			if !ruleView.UpgradeEnabled {
				continue
			}
			verdict = matcher.EvaluateRuleSet(candIn, parsed, ruleView.Spec)
			if needsRuleDetailHydration(cand, ruleView.Spec, verdict) && detailHydrations < maxUpgradeDetailHydrations && s.ptVerifyRSSMetadata() {
				detailHydrations++
				if hydrated, hErr := s.hydrateTorrentCandidateMetadata(ctx, &cand); hErr == nil && hydrated {
					candidates[idx] = cand
					candIn.DownloadFactor = cand.DownloadFactor
					candIn.HitAndRun = cand.HitAndRun
					candIn.Seeders = cand.Seeders
					candIn.IMDbID = cand.IMDbID
					candIn.DoubanID = cand.DoubanID
					verdict = matcher.EvaluateRuleSet(candIn, parsed, ruleView.Spec)
				}
			}
			if !verdict.Accepted {
				continue
			}
		} else {
			ok, _ := matcher.SmartEligible(candIn, parsed, smartPolicy)
			if !ok || !matcher.Watchable(ident, parsed, smartPolicy.WatchableLanguages) {
				continue
			}
			if cand.SourceKind == "torrent" && (cand.Seeders == nil || cand.HitAndRun == nil) && detailHydrations < maxUpgradeDetailHydrations && s.ptVerifyRSSMetadata() {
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
			r, sRank, _ := matcher.QualityVector(parsed.Resolution, parsed.SourceTier)
			verdict = matcher.RuleVerdict{Accepted: true, Score: float64(r*100 + sRank*10)}
		}

		// Filter to units for which this candidate is a strict upgrade.
		upgradeUnits := make([]database.SubscriptionWantedItem, 0, len(matchedAll))
		for _, u := range matchedAll {
			cur := curSnapByUnit[u.ID]
			isUp := false
			if ruleView != nil {
				isUp = matcher.IsRuleUpgrade(incSnap, cur, ruleView.Spec, ruleView.UpgradeLadder)
			} else {
				isUp = matcher.IsSmartUpgrade(ident, incSnap, cur, smartPolicy)
			}
			if isUp {
				upgradeUnits = append(upgradeUnits, u)
			}
		}
		if len(upgradeUnits) == 0 {
			continue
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
		scored = append(scored, scoredCandidate{
			cand:         cand,
			parsed:       parsed,
			identity:     idMatch,
			verdict:      verdict,
			matchedUnits: upgradeUnits,
			method:       method,
			tierRank:     tierRank,
			sourceRank:   srcRank,
		})
	}

	if len(scored) == 0 {
		return 0, nil, nil
	}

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

	remaining := map[uint]database.SubscriptionWantedItem{}
	for _, u := range eligibleUnits {
		remaining[u.ID] = u
	}

	for _, sc := range scored {
		if len(remaining) == 0 {
			break
		}
		activeUnits := make([]database.SubscriptionWantedItem, 0, len(sc.matchedUnits))
		for _, u := range sc.matchedUnits {
			if cur, ok := remaining[u.ID]; ok {
				activeUnits = append(activeUnits, cur)
			}
		}
		if len(activeUnits) == 0 {
			continue
		}

		incSnap := matcher.SnapshotFromParsed(sc.parsed)
		// Stash old file baseline in SelectionStateJSON BEFORE switching status to wanted for delivery,
		// so old cloud files stay untouched until the new file & Cloud STRM verify healthy.
		stagedIDs := make([]uint, 0, len(activeUnits))
		prevStates := make(map[uint]string, len(activeUnits))
		now := s.now()
		for i := range activeUnits {
			u := activeUnits[i]
			prevStates[u.ID] = u.SelectionStateJSON
			curSnap := curSnapByUnit[u.ID]
			st := &WantedSelectionState{
				Phase:                "upgrading",
				Reason:               fmt.Sprintf("无痛洗版中：%s %s -> %s %s（旧文件待新 STRM 验证后再进延迟回收站）", curSnap.Resolution, strings.ToUpper(curSnap.SourceTier), incSnap.Resolution, strings.ToUpper(incSnap.SourceTier)),
				UpgradePending:       true,
				UpgradeFromStorageID: u.CurrentStorageID,
				UpgradeFromFilePath:  u.CurrentFilePath,
				UpgradeFromQuality:   &curSnap,
				UpgradeTargetQuality: &incSnap,
			}
			res := s.store.DB.Model(&database.SubscriptionWantedItem{}).
				Where("id = ? AND status = ?", u.ID, database.WantedStatusFulfilled).
				Updates(map[string]any{
					"status":               database.WantedStatusWanted,
					"selection_state_json": encodeSelectionState(st),
					"updated_at":           now,
				})
			if res.Error == nil && res.RowsAffected == 1 {
				u.Status = database.WantedStatusWanted
				u.SelectionStateJSON = encodeSelectionState(st)
				activeUnits[i] = u
				stagedIDs = append(stagedIDs, u.ID)
			}
		}
		if len(stagedIDs) == 0 {
			continue
		}

		nDispatched, err := s.executeCloudDelivery(ctx, sub, media, seasons, storageID, sc, activeUnits)
		if err != nil || nDispatched == 0 {
			// Roll back cleanly to fulfilled with original baseline untouched.
			for _, id := range stagedIDs {
				_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", id).Updates(map[string]any{
					"status":               database.WantedStatusFulfilled,
					"selection_state_json": prevStates[id],
					"updated_at":           s.now(),
				}).Error
			}
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("洗版投递失败(%s): %v", sc.cand.Title, err))
			}
			continue
		}

		// Partial dispatch safety: any staged unit still left in 'wanted' (e.g. share_list narrowed to a subset)
		// MUST be rolled back to 'fulfilled' so normal non-upgrade search never downgrades it and deletes the old file.
		if nDispatched < len(stagedIDs) {
			var stillWanted []database.SubscriptionWantedItem
			if qErr := s.store.DB.Where("id IN ? AND status = ?", stagedIDs, database.WantedStatusWanted).Find(&stillWanted).Error; qErr == nil {
				for _, sw := range stillWanted {
					_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ? AND status = ?", sw.ID, database.WantedStatusWanted).Updates(map[string]any{
						"status":               database.WantedStatusFulfilled,
						"selection_state_json": prevStates[sw.ID],
						"updated_at":           s.now(),
					}).Error
				}
			}
		}

		dispatched += nDispatched
		usedMethods = appendUniqueString(usedMethods, sc.method)
		for _, id := range stagedIDs {
			delete(remaining, id)
		}
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: sub.ID,
			EventType:      "upgrade_dispatched",
			Summary:        fmt.Sprintf("发现更高画质候选，已启动无痛洗版（%s，%d 单元，目标 %s %s）: %s", sc.method, nDispatched, incSnap.Resolution, strings.ToUpper(incSnap.SourceTier), sc.cand.Title),
		})
	}
	return dispatched, usedMethods, warnings
}

// maybeFinalizeDirectUpgrade handles synchronous deliveries (no PipelineJobID) where the unit
// transitions straight to fulfilled; if an upgrade was pending and old != new path, queues old file into PendingDeletion.
func (s *Service) maybeFinalizeDirectUpgrade(ctx context.Context, ids []uint, newPath string) {
	upgrader, ok := s.delivery.(UpgradeDeliveryBackend)
	if !ok || upgrader == nil || len(ids) == 0 {
		return
	}
	var items []database.SubscriptionWantedItem
	if err := s.store.DB.Where("id IN ?", ids).Find(&items).Error; err != nil {
		return
	}
	now := s.now()
	for _, w := range items {
		sel := decodeSelectionState(w.SelectionStateJSON)
		if sel == nil || !sel.UpgradePending {
			continue
		}
		var delID uint
		if strings.TrimSpace(sel.UpgradeFromFilePath) != "" && strings.TrimSpace(newPath) != "" &&
			!sameNormalizedCloudPath(sel.UpgradeFromFilePath, newPath) {
			storageID := strings.TrimSpace(sel.UpgradeFromStorageID)
			if storageID == "" {
				storageID = w.CurrentStorageID
			}
			if id, err := upgrader.EnqueueUpgradeDeletion(ctx, UpgradeDeletionRequest{
				StorageID:     storageID,
				RemotePath:    sel.UpgradeFromFilePath,
				NewRemotePath: newPath,
				Reason:        formatUpgradeDeletionReason(sel),
			}); err == nil {
				delID = id
			}
		}
		doneState := encodeSelectionState(&WantedSelectionState{
			Phase:             "ready",
			Reason:            formatUpgradeCompletedReason(sel, delID),
			PendingDeletionID: delID,
		})
		_ = s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
			"selection_state_json": doneState,
			"updated_at":           now,
		}).Error
		_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
			SubscriptionID: w.SubscriptionID,
			WantedItemID:   &w.ID,
			EventType:      "upgrade_completed",
			Summary:        fmt.Sprintf("洗版入库完成：%s", formatUpgradeCompletedReason(sel, delID)),
		})
	}
}

// ReselectWantedItem resets a wanted unit back to wanted, blacklisting its last attempt
// and clearing any smart-waiting anchor or locked release group so fresh candidates can be chosen.
func (s *Service) ReselectWantedItem(subscriptionID, wantedID uint) (*SubscriptionDetail, error) {
	sub, err := s.store.Subscriptions.GetSubscriptionByID(s.store.DB, subscriptionID)
	if err != nil {
		return nil, err
	}
	w, err := s.store.Subscriptions.GetWantedByID(s.store.DB, wantedID)
	if err != nil {
		return nil, err
	}
	if w.SubscriptionID != sub.ID {
		return nil, fmt.Errorf("工单不属于该订阅")
	}

	if w.ActiveAttemptID != nil && *w.ActiveAttemptID > 0 {
		if att, aErr := s.store.Subscriptions.GetAttempt(s.store.DB, *w.ActiveAttemptID); aErr == nil && att != nil {
			att.Blacklisted = true
			if att.Status == database.AttemptStatusActive || att.Status == database.AttemptStatusTrial || att.Status == database.AttemptStatusSubmitting {
				att.Status = database.AttemptStatusCancelled
			}
			att.FailureReason = "用户手动触发重选并拉黑此候选"
			_ = s.store.Subscriptions.SaveAttempt(s.store.DB, att)
		}
	}

	now := s.now()
	if err := s.store.DB.Model(&database.SubscriptionWantedItem{}).Where("id = ?", w.ID).Updates(map[string]any{
		"status":               database.WantedStatusWanted,
		"selection_state_json": "",
		"active_attempt_id":    nil,
		"active_info_hash":     "",
		"pipeline_job_id":      nil,
		"locked_series_key":    "",
		"next_search_at":       &now,
		"search_attempts":      0,
		"updated_at":           now,
	}).Error; err != nil {
		return nil, err
	}

	_ = s.store.Subscriptions.RecordActivity(s.store.DB, &database.SubscriptionActivity{
		SubscriptionID: sub.ID,
		WantedItemID:   &w.ID,
		EventType:      "wanted_reselect",
		Summary:        fmt.Sprintf("已重置 %s 为待选状态（清除等待锚点与制作组锁定），准备重新挑选资源", formatUnitLabel(w)),
	})

	if media, mErr := s.store.Subscriptions.GetMediaItemByID(s.store.DB, sub.MediaItemID); mErr == nil {
		seasons, _ := s.store.Subscriptions.ListMediaSeasons(s.store.DB, media.ID)
		s.recomputeStatusNow(sub, media, seasons)
	}
	return s.GetSubscriptionDetail(sub.ID)
}

func formatUnitLabel(w *database.SubscriptionWantedItem) string {
	if w.Kind == "movie" || (w.SeasonNumber == 0 && w.EpisodeNumber == 0) {
		return "电影正片"
	}
	return fmt.Sprintf("S%02dE%02d", w.SeasonNumber, w.EpisodeNumber)
}

func formatUpgradeDeletionReason(sel *WantedSelectionState) string {
	from := "旧版本"
	to := "高规版本"
	if sel != nil && sel.UpgradeFromQuality != nil {
		from = strings.TrimSpace(sel.UpgradeFromQuality.Resolution + " " + strings.ToUpper(sel.UpgradeFromQuality.SourceTier))
	}
	if sel != nil && sel.UpgradeTargetQuality != nil {
		to = strings.TrimSpace(sel.UpgradeTargetQuality.Resolution + " " + strings.ToUpper(sel.UpgradeTargetQuality.SourceTier))
	}
	return fmt.Sprintf("订阅无痛洗版替换：%s -> %s", from, to)
}

func formatUpgradeCompletedReason(sel *WantedSelectionState, deletionID uint) string {
	base := formatUpgradeDeletionReason(sel)
	if deletionID > 0 {
		return fmt.Sprintf("%s（旧文件已入延迟回收站 #%d，可随时恢复）", base, deletionID)
	}
	return base + "（新版本已就绪）"
}

func sameNormalizedCloudPath(a, b string) bool {
	na := strings.Trim(strings.ReplaceAll(strings.TrimSpace(a), "\\", "/"), "/")
	nb := strings.Trim(strings.ReplaceAll(strings.TrimSpace(b), "\\", "/"), "/")
	return na != "" && strings.EqualFold(na, nb)
}

func pickOrganizedPathForUnit(w database.SubscriptionWantedItem, paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	if w.Kind == "movie" {
		return paths[0]
	}
	for _, p := range paths {
		parsed := matcher.ParseCandidate(matcher.CandidateInput{Title: p})
		sn := parsed.Season
		if sn <= 0 {
			sn = w.SeasonNumber
		}
		if sn == w.SeasonNumber && sliceContainsInt(parsed.Episodes, w.EpisodeNumber) {
			return p
		}
	}
	return ""
}
