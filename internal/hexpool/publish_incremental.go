package hexpool

import (
	"context"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
	"github.com/Qoo-330ml/Hexgate/pkg/hexpoolproto"
)

const (
	defaultHexPoolFullReconcileInterval = 24 * time.Hour
	maxIncrementalFileInfoLookups       = 10
)

// ChangePoller is an optional capability for backends supporting incremental mutation polling (e.g., 115 /behavior/detail).
type ChangePoller interface {
	ListChanges(ctx context.Context, cursor string) (*vfs.ChangePage, error)
}

// FileInfoFetcher is an optional capability for fetching full metadata (including FileSize) of a single changed file.
type FileInfoFetcher interface {
	GetFileInfo(ctx context.Context, fileID string) (*vfs.File, error)
}

type hexpoolDirSyncState struct {
	driverName     string
	dirsKey        string
	cursor         string
	lastFullSyncAt time.Time
	knownDirs      map[string]string // dirID -> normalized path
}

func buildPublishDirsKey(dirs []string) string {
	norm := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if p := normalizeDirPath(d); p != "" {
			norm = append(norm, p)
		}
	}
	sort.Strings(norm)
	return strings.Join(norm, "\x00")
}

func (m *Manager) resetDirSyncState() {
	m.dirSync = nil
}

func (m *Manager) getDirSyncState(driverName string) *hexpoolDirSyncState {
	if m.dirSync == nil {
		return nil
	}
	return m.dirSync[driverName]
}

func (m *Manager) setDirSyncState(driverName string, state *hexpoolDirSyncState) {
	if m.dirSync == nil {
		m.dirSync = make(map[string]*hexpoolDirSyncState)
	}
	m.dirSync[driverName] = state
}

func (m *Manager) deleteDirSyncState(driverName string) {
	if m.dirSync != nil {
		delete(m.dirSync, driverName)
	}
}

func (m *Manager) tryIncrementalDirsSync(
	ctx context.Context,
	cfg gcfg.HexPoolConfig,
	drv RapidDriver,
	resolvedName string,
	validDirs []string,
	now time.Time,
	summary *PublishSyncSummary,
) (bool, error) {
	poller, ok := drv.(ChangePoller)
	if !ok {
		return false, nil
	}
	state := m.getDirSyncState(resolvedName)
	dirsKey := buildPublishDirsKey(validDirs)
	reconcileInterval := m.fullReconcileInterval
	if reconcileInterval <= 0 {
		reconcileInterval = defaultHexPoolFullReconcileInterval
	}
	if state == nil ||
		state.cursor == "" ||
		state.driverName != resolvedName ||
		state.dirsKey != dirsKey ||
		len(state.knownDirs) == 0 ||
		now.Sub(state.lastFullSyncAt) >= reconcileInterval {
		return false, nil
	}

	bgCtx := vfs.WithBackgroundPriority(ctx)
	page, err := poller.ListChanges(bgCtx, state.cursor)
	if err != nil || page == nil || page.Truncated {
		return false, nil
	}

	// Work on a copy of knownDirs so we only commit updates if incremental handling succeeds.
	nextDirs := make(map[string]string, len(state.knownDirs))
	for k, v := range state.knownDirs {
		nextDirs[k] = v
	}

	type pendingUpsert struct {
		change   vfs.Change
		fullPath string
	}
	var toUpsert []pendingUpsert
	toRemoveSHA1s := make(map[string]uint) // sha1 -> published.ID

	findPublishedForDriver := func(rawSHA1 string) *database.HexPoolPublishedFile {
		shaNorm, serr := hexpoolproto.ValidateSHA1(rawSHA1)
		if serr != nil {
			return nil
		}
		pub, perr := m.store.HexPool.FindEnabledBySHA1(m.store.DB, shaNorm)
		if perr != nil || pub == nil {
			return nil
		}
		if strings.TrimSpace(pub.DriverName) != resolvedName {
			return nil
		}
		return pub
	}

	for _, ch := range page.Changes {
		if ch.IsDir {
			parentPath, parentInScope := nextDirs[ch.ParentID]
			_, selfInScope := nextDirs[ch.RemoteID]
			switch ch.Kind {
			case vfs.ChangeDirCreated:
				if parentInScope && ch.RemoteID != "" && strings.TrimSpace(ch.Name) != "" {
					nextDirs[ch.RemoteID] = normalizeDirPath(path.Join(parentPath, ch.Name))
				}
			case vfs.ChangeMoved, vfs.ChangeRenamed, vfs.ChangeRemoved:
				if selfInScope || parentInScope {
					// Directory subtree moved/renamed/deleted: fall back to full flat scan for exact reconciliation.
					return false, nil
				}
			}
			continue
		}

		parentPath, parentInScope := nextDirs[ch.ParentID]
		switch ch.Kind {
		case vfs.ChangeRemoved:
			if pub := findPublishedForDriver(ch.Sha1); pub != nil {
				toRemoveSHA1s[pub.SHA1] = pub.ID
			} else if parentInScope && strings.TrimSpace(ch.Sha1) == "" {
				// Deleted inside shared tree without SHA1 info; trigger full reconcile.
				return false, nil
			}
		case vfs.ChangeAdded, vfs.ChangeMoved, vfs.ChangeRenamed:
			if parentInScope {
				if isShareableVideoFile(ch.Name) {
					fullPath := normalizeDirPath(path.Join(parentPath, ch.Name))
					toUpsert = append(toUpsert, pendingUpsert{change: ch, fullPath: fullPath})
					if shaNorm, serr := hexpoolproto.ValidateSHA1(ch.Sha1); serr == nil {
						delete(toRemoveSHA1s, shaNorm)
					}
				} else if ch.Kind == vfs.ChangeRenamed {
					if pub := findPublishedForDriver(ch.Sha1); pub != nil {
						toRemoveSHA1s[pub.SHA1] = pub.ID
					}
				}
			} else if ch.Kind == vfs.ChangeMoved {
				// File moved out of shared tree.
				if pub := findPublishedForDriver(ch.Sha1); pub != nil {
					toRemoveSHA1s[pub.SHA1] = pub.ID
				}
			}
		}
	}

	if len(toUpsert) > maxIncrementalFileInfoLookups {
		// Too many individual GetFileInfo calls; a flat scan page (1150 items/req) is cheaper.
		return false, nil
	}

	var changedItems []database.HexPoolPublishedFile
	if len(toUpsert) > 0 {
		fetcher, hasFetcher := drv.(FileInfoFetcher)
		if !hasFetcher {
			return false, nil
		}
		for _, pending := range toUpsert {
			info, ferr := fetcher.GetFileInfo(bgCtx, pending.change.RemoteID)
			if ferr != nil || info == nil || info.IsDir() || info.Size <= 0 {
				return false, nil
			}
			pickCode := strings.TrimSpace(firstNonEmpty(info.PickCode, pending.change.PickCode))
			rawSHA1 := firstNonEmpty(info.Sha1, pending.change.Sha1)
			shaNorm, serr := hexpoolproto.ValidateSHA1(rawSHA1)
			if serr != nil || pickCode == "" {
				summary.Skipped++
				continue
			}
			fileName := firstNonEmpty(info.Name, pending.change.Name)
			fullPath := normalizeDirPath(path.Join(path.Dir(pending.fullPath), fileName))
			meta := inferVideoMetaFromPath(fullPath, fileName)
			item := &database.HexPoolPublishedFile{
				DriverName:    resolvedName,
				SHA1:          shaNorm,
				FileSize:      info.Size,
				FileName:      fileName,
				FilePath:      fullPath,
				PickCode:      pickCode,
				MediaType:     meta.MediaType,
				TMDBTitle:     meta.Title,
				TMDBYear:      meta.Year,
				Season:        meta.Season,
				Episode:       meta.Episode,
				Quality:       meta.Quality,
				Source:        meta.Source,
				VideoCodec:    meta.VideoCodec,
				PublishOrigin: "strm",
				PublishedAt:   now,
				Enabled:       true,
			}
			if uerr := m.store.HexPool.UpsertPublished(m.store.DB, item); uerr != nil {
				summary.Skipped++
				continue
			}
			summary.Scanned++
			changedItems = append(changedItems, *item)
		}
	}

	if len(toRemoveSHA1s) > 0 {
		prunedSHA1s := make([]string, 0, len(toRemoveSHA1s))
		for sha, id := range toRemoveSHA1s {
			if _, uerr := m.store.HexPool.SetPublishedEnabled(m.store.DB, id, false); uerr == nil {
				summary.Pruned++
				prunedSHA1s = append(prunedSHA1s, sha)
			}
		}
		if len(prunedSHA1s) > 0 && cfg.Enabled && strings.TrimSpace(cfg.PoolURL) != "" && strings.TrimSpace(cfg.NodeToken) != "" {
			gw := m.GatewayClient()
			for i := 0; i < len(prunedSHA1s); i += hexpoolproto.MaxBatchSize {
				end := i + hexpoolproto.MaxBatchSize
				if end > len(prunedSHA1s) {
					end = len(prunedSHA1s)
				}
				remRes, rerr := gw.BatchDelete(ctx, prunedSHA1s[i:end])
				if rerr != nil {
					return true, rerr
				}
				if remRes != nil {
					summary.RemovedFromGateway += remRes.Deleted
				}
			}
		}
	}

	if len(changedItems) > 0 && cfg.Enabled && strings.TrimSpace(cfg.PoolURL) != "" && strings.TrimSpace(cfg.NodeToken) != "" {
		gw := m.GatewayClient()
		for i := 0; i < len(changedItems); i += hexpoolproto.MaxBatchSize {
			end := i + hexpoolproto.MaxBatchSize
			if end > len(changedItems) {
				end = len(changedItems)
			}
			batch := make([]hexpoolproto.ResourceMetadata, 0, end-i)
			for _, p := range changedItems[i:end] {
				batch = append(batch, hexpoolproto.ResourceMetadata{
					SHA1:       p.SHA1,
					FileSize:   p.FileSize,
					FileName:   p.FileName,
					MediaType:  p.MediaType,
					TMDBID:     p.TMDBID,
					TMDBTitle:  p.TMDBTitle,
					TMDBYear:   p.TMDBYear,
					Season:     p.Season,
					Episode:    p.Episode,
					Quality:    p.Quality,
					Source:     p.Source,
					VideoCodec: p.VideoCodec,
				})
			}
			res, perr := gw.BatchUpsert(ctx, batch)
			if perr != nil {
				return true, perr
			}
			if res != nil {
				summary.Upserted += res.Upserted
				summary.Skipped += res.Skipped
			}
		}
	}

	if strings.TrimSpace(page.Cursor) != "" {
		state.cursor = strings.TrimSpace(page.Cursor)
	}
	state.knownDirs = nextDirs
	return true, nil
}
