package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115"
	"github.com/Qoo-330ml/Hexgate/drivers/115/internal/p115/models"
	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type stubLookupAdapter struct {
	files        map[string]*models.File
	lookupCounts map[string]int
	failTargets  map[string]error
	dlURLs       map[string]string
}

func (s *stubLookupAdapter) GetFileInfo(_ context.Context, accountName, path string) (*models.File, error) {
	if s.lookupCounts != nil {
		s.lookupCounts[accountName]++
	}
	if f, ok := s.files[accountName+"|"+clean115Path(path)]; ok {
		cp := *f
		return &cp, nil
	}
	return nil, errors.New("not found")
}

func (s *stubLookupAdapter) GetAccountFileInfo(ctx context.Context, accountName, path string) (*models.File, error) {
	return s.GetFileInfo(ctx, accountName, path)
}

func (s *stubLookupAdapter) EnsureDir(_ context.Context, accountName, dirPath string) (*models.File, error) {
	if err := s.failTargets[accountName]; err != nil {
		return nil, err
	}
	return &models.File{ID: "dir-1", Name: "Hexgate", Path: clean115Path(dirPath), IsDirFlag: 1}, nil
}

func (s *stubLookupAdapter) InstantTransferToAccount(_ context.Context, opts InstantTransferOptions) (*models.File, error) {
	if err := s.failTargets[opts.TargetAccount]; err != nil {
		return nil, err
	}
	return &models.File{
		ID:       "fid-" + opts.TargetAccount,
		Name:     opts.Filename,
		Size:     opts.Size,
		Sha1:     opts.Sha1,
		PickCode: "pc-" + opts.TargetAccount,
	}, nil
}

func (s *stubLookupAdapter) GetDownloadInfo(_ context.Context, accountName, _, _ string) (*models.DownloadInfo, error) {
	if err := s.failTargets[accountName]; err != nil {
		return nil, err
	}
	return &models.DownloadInfo{
		URL:      s.dlURLs[accountName],
		FileName: "movie.mkv",
	}, nil
}

func TestPersonalGuestMultiSlotRotationAndFailover(t *testing.T) {
	plug := NewPlugin115(t.TempDir(), nil)
	defer plug.Close()

	cfg := vfsplugin.StreamPoolConfig{
		Instances: []vfsplugin.InstanceConfig{
			{
				ID:      "p-web",
				Name:    "user42-web",
				Type:    "115",
				Enabled: true,
				Token:   "UID=420001_A1_1700000001;CID=c1;SEID=s1;KID=k1",
				Extra: map[string]any{
					"role":                  "personal",
					"skip_login_check":      true,
					"guest_cleanup_enabled": true,
					"guest_cleanup_low":     60,
					"guest_cleanup_high":    85,
				},
			},
			{
				ID:      "p-tv",
				Name:    "user42-tv",
				Type:    "115",
				Enabled: true,
				Token:   "UID=420001_I1_1700000002;CID=c2;SEID=s2;KID=k2",
				Extra: map[string]any{
					"role":                  "personal",
					"skip_login_check":      true,
					"guest_cleanup_enabled": true,
					"guest_cleanup_low":     55,
					"guest_cleanup_high":    80,
				},
			},
		},
		UserKeyMap: map[string]string{
			"uk-42": "p-web",
		},
		UserKeyGroups: map[string][]string{
			"uk-42": {"p-web", "p-tv"},
		},
	}

	if err := plug.SyncStreamPool(context.Background(), cfg); err != nil {
		t.Fatalf("SyncStreamPool failed: %v", err)
	}

	// Verify both sibling slots are registered under the same UserKey.
	group := plug.pickGuestsForUserKey("uk-42")
	if len(group) != 2 {
		t.Fatalf("expected 2 sibling personal guest slots, got %d", len(group))
	}
	// Mark first slot busy; next pick should prefer the idle sibling slot.
	plug.markPlaybackLease(group[0].name, "src", "127.0.0.1", "ua", 30*time.Second)
	group2 := plug.pickGuestsForUserKey("uk-42")
	if group2[0].name == group[0].name {
		t.Fatalf("expected idle sibling slot to be preferred over busy slot %s", group[0].name)
	}

	// Verify failover when first candidate slot fails instant transfer.
	adapter := &stubLookupAdapter{
		files: map[string]*models.File{
			"main|Movies/movie.mkv": {ID: "src-1", Name: "movie.mkv", Size: 1024, Sha1: "ABCDEF", PickCode: "srcpc"},
		},
		failTargets: map[string]error{
			group2[0].name: errors.New("slot 1 risk blocked"),
		},
		dlURLs: map[string]string{
			group2[1].name: "https://cdn.115.com/fallback-ok.mkv",
		},
	}
	res, err := plug.getRedirectUrlByInstantTransferWithAdapter(
		context.Background(),
		adapter,
		"main",
		plug.instantTransferTargetGuests(group2...),
		"/Movies/movie.mkv",
		"movie.mkv",
		"TestUA",
	)
	if err != nil {
		t.Fatalf("expected failover to second sibling slot, got err: %v", err)
	}
	if res.accountName != group2[1].name || res.targetURL != "https://cdn.115.com/fallback-ok.mkv" {
		t.Fatalf("unexpected failover result: %+v", res)
	}

	// Verify disabling one slot keeps the sibling slot active under the same UserKey.
	plug.disableRuntimeCookieByAccount(group2[0].name, "HTTP 401")
	remaining := plug.pickGuestsForUserKey("uk-42")
	if len(remaining) != 1 || remaining[0].name != group2[1].name {
		t.Fatalf("expected 1 remaining sibling slot %s, got %+v", group2[1].name, remaining)
	}
}

func TestPublicPoolSourceDeduplicatesByUID(t *testing.T) {
	plug := NewPlugin115(t.TempDir(), nil)
	defer plug.Close()

	plug.poolMu.Lock()
	plug.guestEntries = []*poolGuestEntry{
		{name: "guestA-web", uid: "1001"},
		{name: "guestA-tv", uid: "1001"},
		{name: "guestB-web", uid: "2002"},
		{name: "guestB-ios", uid: "2002"},
	}
	plug.poolMu.Unlock()

	expected := &models.File{Name: "demo.mkv", Size: 2048, Sha1: "SHA1DEMO"}
	adapter := &stubLookupAdapter{
		lookupCounts: make(map[string]int),
		files: map[string]*models.File{
			"guestA-tv|Hexgate/demo.mkv":  {ID: "f1", Name: "demo.mkv", Size: 2048, Sha1: "SHA1DEMO", PickCode: "pc1"},
			"guestB-web|Hexgate/demo.mkv": {ID: "f2", Name: "demo.mkv", Size: 2048, Sha1: "SHA1DEMO", PickCode: "pc2"},
			"guestB-ios|Hexgate/demo.mkv": {ID: "f2", Name: "demo.mkv", Size: 2048, Sha1: "SHA1DEMO", PickCode: "pc2"},
		},
	}

	srcName, srcFile := plug.findPublicPoolSource(context.Background(), adapter, "guestA-web", "uid:1001", "Hexgate/demo.mkv", expected)
	if srcName != "guestB-web" || srcFile == nil {
		t.Fatalf("expected external UID source guestB-web, got %q (%v)", srcName, srcFile)
	}
	if adapter.lookupCounts["guestA-tv"] != 0 {
		t.Fatalf("must not probe sibling cookie of same target UID 1001, got %d lookups", adapter.lookupCounts["guestA-tv"])
	}
	if adapter.lookupCounts["guestB-web"]+adapter.lookupCounts["guestB-ios"] != 1 {
		t.Fatalf("expected UID 2002 to be probed only once across sibling slots, got counts=%v", adapter.lookupCounts)
	}
}

func TestGuestCleanupIncludesPersonalAndDeduplicatesByUID(t *testing.T) {
	plug := NewPlugin115(t.TempDir(), nil)
	defer plug.Close()

	drv1 := &p115.Driver115{}
	drv2 := &p115.Driver115{}
	drv3 := &p115.Driver115{}

	plug.poolMu.Lock()
	plug.guestEntries = []*poolGuestEntry{
		{name: "pub-web", uid: "3001", driver: drv1, cleanupEnabled: true, cleanupLow: 60, cleanupHigh: 90},
		{name: "pub-tv", uid: "3001", driver: drv2, cleanupEnabled: true, cleanupLow: 50, cleanupHigh: 85},
	}
	plug.personalGuests = map[string][]*poolGuestEntry{
		"uk-99": {
			{name: "personal:u99-web", uid: "9001", driver: drv3, cleanupEnabled: true, cleanupLow: 55, cleanupHigh: 80},
		},
	}
	plug.poolMu.Unlock()

	targets := plug.collectGuestCleanupTargets()
	if len(targets) != 2 {
		t.Fatalf("expected 2 deduplicated UID cleanup targets (1 public + 1 personal), got %d", len(targets))
	}
	var pubTarget, personalTarget *guestCleanupTarget
	for _, tgt := range targets {
		switch tgt.accountKey {
		case "uid:3001":
			pubTarget = tgt
		case "uid:9001":
			personalTarget = tgt
		}
	}
	if pubTarget == nil || pubTarget.high != 85 || pubTarget.low != 50 {
		t.Fatalf("expected stricter watermark 50/85 for uid:3001, got %+v", pubTarget)
	}
	if len(pubTarget.stateKeys) != 3 {
		t.Fatalf("expected uid key + 2 legacy slot keys for uid:3001, got %v", pubTarget.stateKeys)
	}
	if personalTarget == nil || personalTarget.high != 80 || personalTarget.low != 55 {
		t.Fatalf("expected personal guest cleanup target uid:9001 (55/80), got %+v", personalTarget)
	}
}

func TestDisableRuntimeCookieProtectsSoleMainOnRiskBlock(t *testing.T) {
	plug := NewPlugin115("", nil)
	sole := &poolDriverEntry{
		instanceID: "legacy-main-0-admin#1",
		name:       "admin#1",
		configName: "",
		cookie:     "UID=1001_A1_1; CID=c1; SEID=s1",
		uid:        "1001",
	}
	plug.driverEntries = []*poolDriverEntry{sole}

	// 1. 唯一主 Cookie 遇到 405 阿里云阻断页：应保留不移除，不入 pendingDisabled
	plug.disableRuntimeCookieByAccount("admin#1", "HTTP 405 阿里云阻断页")
	if len(plug.driverEntries) != 1 {
		t.Fatalf("sole main cookie should remain active on 405 risk block, got %d", len(plug.driverEntries))
	}
	if disabled := plug.drainDisabledInstances(); len(disabled) != 0 {
		t.Fatalf("sole main cookie should not be recorded disabled on 405, got %v", disabled)
	}

	// 2. 唯一主 Cookie 遇到明确的 115 登录失效 (errno=990001)：允许摘除并上报
	plug.disableRuntimeCookieByAccount("admin#1", "115 登录失效 (errno=990001)")
	if len(plug.driverEntries) != 0 {
		t.Fatalf("sole main cookie should be removed on explicit kickout, got %d", len(plug.driverEntries))
	}
	disabled := plug.drainDisabledInstances()
	if len(disabled) != 1 || disabled[0] != "legacy-main-0-admin#1" {
		t.Fatalf("expected legacy-main-0-admin#1 disabled, got %v", disabled)
	}
}
