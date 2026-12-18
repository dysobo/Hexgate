package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	"go.uber.org/zap"
)

type guestCleanupTarget struct {
	primary    *poolGuestEntry
	accountKey string
	stateKeys  []string
	slotNames  []string
	low        int
	high       int
}

func (p *Plugin115) collectGuestCleanupTargets() []*guestCleanupTarget {
	p.poolMu.RLock()
	allGuests := make([]*poolGuestEntry, 0, len(p.guestEntries)+len(p.personalGuests))
	allGuests = append(allGuests, p.guestEntries...)
	seenEntries := make(map[*poolGuestEntry]struct{}, len(p.guestEntries))
	for _, g := range p.guestEntries {
		if g != nil {
			seenEntries[g] = struct{}{}
		}
	}
	for _, group := range p.personalGuests {
		for _, g := range group {
			if g == nil {
				continue
			}
			if _, dup := seenEntries[g]; dup {
				continue
			}
			seenEntries[g] = struct{}{}
			allGuests = append(allGuests, g)
		}
	}
	p.poolMu.RUnlock()

	byAccount := make(map[string]*guestCleanupTarget, len(allGuests))
	ordered := make([]*guestCleanupTarget, 0, len(allGuests))

	appendUnique := func(list []string, v string) []string {
		if v == "" {
			return list
		}
		for _, item := range list {
			if item == v {
				return list
			}
		}
		return append(list, v)
	}

	for _, guest := range allGuests {
		if guest == nil || guest.driver == nil {
			continue
		}
		accountKey := guest.accountKey()
		if accountKey == "" {
			continue
		}
		target := byAccount[accountKey]
		if target == nil {
			target = &guestCleanupTarget{
				accountKey: accountKey,
				stateKeys:  []string{accountKey},
			}
			byAccount[accountKey] = target
			ordered = append(ordered, target)
		}
		target.stateKeys = appendUnique(target.stateKeys, guest.name)
		target.slotNames = appendUnique(target.slotNames, guest.name)

		if !guest.cleanupEnabled {
			continue
		}
		if guest.cleanupLow <= 0 || guest.cleanupHigh <= guest.cleanupLow || guest.cleanupHigh > 100 {
			continue
		}
		if target.primary == nil {
			target.primary = guest
			target.low = guest.cleanupLow
			target.high = guest.cleanupHigh
			continue
		}
		// If multiple sibling cookies of the same 115 UID configure cleanup,
		// use the stricter (lower) high watermark and matching low watermark.
		if guest.cleanupHigh < target.high || (guest.cleanupHigh == target.high && guest.cleanupLow < target.low) {
			target.low = guest.cleanupLow
			target.high = guest.cleanupHigh
		}
	}

	active := make([]*guestCleanupTarget, 0, len(ordered))
	for _, target := range ordered {
		if target.primary != nil {
			active = append(active, target)
		}
	}
	return active
}

func (p *Plugin115) cleanGuestPoolBySpace(parent context.Context) {
	if !p.guestCleanupMu.TryLock() {
		return
	}
	defer p.guestCleanupMu.Unlock()

	p.poolMu.RLock()
	targetDir := clean115Path(p.instantTransferDir)
	p.poolMu.RUnlock()

	targets := p.collectGuestCleanupTargets()
	for _, target := range targets {
		ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
		err := p.cleanGuestTargetBySpace(ctx, target, targetDir)
		cancel()
		if err != nil && p.logger != nil {
			p.logger.Warn("清理访客/小号 115 临时空间失败",
				zap.String("account", target.primary.name),
				zap.String("account_key", target.accountKey),
				zap.Error(err))
		}
	}
}

func (p *Plugin115) cleanGuestAccountBySpace(ctx context.Context, guest *poolGuestEntry, targetDir string, low, high int) error {
	if guest == nil {
		return nil
	}
	accountKey := guest.accountKey()
	stateKeys := []string{accountKey}
	if guest.name != "" && guest.name != accountKey {
		stateKeys = append(stateKeys, guest.name)
	}
	return p.cleanGuestTargetBySpace(ctx, &guestCleanupTarget{
		primary:    guest,
		accountKey: accountKey,
		stateKeys:  stateKeys,
		slotNames:  []string{guest.name},
		low:        low,
		high:       high,
	}, targetDir)
}

func (p *Plugin115) cleanGuestTargetBySpace(ctx context.Context, target *guestCleanupTarget, targetDir string) error {
	if target == nil || target.primary == nil || target.primary.driver == nil {
		return nil
	}
	guest := target.primary
	space, err := guest.driver.GetSpaceInfo(ctx)
	if err != nil || space.TotalSize <= 0 {
		return err
	}
	if float64(space.UsedSize) < float64(space.TotalSize)*float64(target.high)/100.0 {
		return nil
	}
	if p.state == nil {
		return fmt.Errorf("guest cleanup state store unavailable")
	}
	records := p.state.ListGuestFilesUnderPathByKeys(target.stateKeys, targetDir)
	targetUsed := int64(float64(space.TotalSize) * float64(target.low) / 100.0)
	selected := guestCleanupCachedFiles(records, space.UsedSize, targetUsed)
	fileIDs := make([]string, 0, len(selected))
	for _, file := range selected {
		fileIDs = append(fileIDs, file.ID)
	}
	if len(fileIDs) == 0 {
		return nil
	}
	purgeCaches := func() {
		p.purgeDownloadCachesForAccount(target.accountKey)
		for _, slot := range target.slotNames {
			if slot != "" && slot != target.accountKey {
				p.purgeDownloadCachesForAccount(slot)
			}
		}
	}
	const batchSize = 100
	for start := 0; start < len(fileIDs); start += batchSize {
		end := start + batchSize
		if end > len(fileIDs) {
			end = len(fileIDs)
		}
		batch := fileIDs[start:end]
		if err := guest.driver.Delete(ctx, batch...); err != nil {
			purgeCaches()
			return err
		}
		p.state.DeleteGuestFilesByIDsForKeys(target.stateKeys, batch)
	}
	purgeCaches()
	return nil
}

func guestCleanupCachedFiles(files []guestFileRecord, used, targetUsed int64) []models.File {
	candidates := make([]models.File, 0, len(files))
	for _, file := range files {
		modifiedAt := file.ModifiedAt
		if modifiedAt <= 0 {
			modifiedAt = file.UpdatedAt
		}
		candidates = append(candidates, models.File{ID: file.FileID, Size: file.Size, ModTime: modifiedAt})
	}
	return guestCleanupFiles(candidates, used, targetUsed)
}

func guestCleanupFiles(files []models.File, used, targetUsed int64) []models.File {
	candidates := make([]models.File, 0, len(files))
	for _, file := range files {
		if file.ID != "" && !file.IsDir() {
			candidates = append(candidates, file)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := guestFileTime(candidates[i]), guestFileTime(candidates[j])
		if left == right {
			return candidates[i].ID < candidates[j].ID
		}
		return left < right
	})
	selected := make([]models.File, 0, len(candidates))
	for _, file := range candidates {
		if used <= targetUsed {
			break
		}
		selected = append(selected, file)
		used -= file.Size
	}
	return selected
}

func guestFileTime(file models.File) int64 {
	if file.CreateTime > 0 {
		return file.CreateTime
	}
	return file.ModTime
}
