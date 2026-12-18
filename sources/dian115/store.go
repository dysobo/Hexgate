package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// UnlockedShareRecord caches a resolved share link locally so the same share_id
// is never charged points twice across restarts or repeated searches.
type UnlockedShareRecord struct {
	ShareID     int64  `json:"share_id"`
	ResourceID  int64  `json:"resource_id,omitempty"`
	ShareKind   string `json:"share_kind,omitempty"`   // "115" | "offline"
	OfflineType string `json:"offline_type,omitempty"` // "magnet" | "ed2k"
	URL         string `json:"url"`
	ReceiveCode string `json:"receive_code,omitempty"`
	CostPoints  int    `json:"cost_points,omitempty"`
	UnlockedAt  int64  `json:"unlocked_at"`
}

type persistedState struct {
	Unlocked          map[string]UnlockedShareRecord `json:"unlocked,omitempty"`
	DailySpent        map[string]int                 `json:"daily_spent,omitempty"`
	LastCheckinDate   string                         `json:"last_checkin_date,omitempty"`
	LastCheckinResult string                         `json:"last_checkin_result,omitempty"`
	AuthEmail         string                         `json:"auth_email,omitempty"`
	AuthToken         string                         `json:"auth_token,omitempty"`
}

type stateStore struct {
	mu   sync.Mutex
	path string
	data persistedState
}

func newStateStore(stateDir, instanceID string) *stateStore {
	s := &stateStore{
		data: persistedState{
			Unlocked:   make(map[string]UnlockedShareRecord),
			DailySpent: make(map[string]int),
		},
	}
	cleanDir := strings.TrimSpace(stateDir)
	if cleanDir != "" {
		safeID := sanitizeFileComponent(instanceID)
		if safeID == "" {
			safeID = "default"
		}
		s.path = filepath.Join(cleanDir, "dian115", safeID+".json")
		s.loadLocked()
	}
	return s
}

func sanitizeFileComponent(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (s *stateStore) loadLocked() {
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil || len(raw) == 0 {
		return
	}
	var parsed persistedState
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return
	}
	if parsed.Unlocked == nil {
		parsed.Unlocked = make(map[string]UnlockedShareRecord)
	}
	if parsed.DailySpent == nil {
		parsed.DailySpent = make(map[string]int)
	}
	s.data = parsed
}

func (s *stateStore) saveLocked() {
	if s.path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

func shanghaiDateKey(now time.Time) string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return now.In(loc).Format("2006-01-02")
}

func (s *stateStore) GetUnlocked(shareID int64) (UnlockedShareRecord, bool) {
	if shareID <= 0 {
		return UnlockedShareRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.data.Unlocked[strconv.FormatInt(shareID, 10)]
	if !ok || strings.TrimSpace(rec.URL) == "" {
		return UnlockedShareRecord{}, false
	}
	return rec, true
}

func (s *stateStore) SaveUnlocked(rec UnlockedShareRecord, now time.Time) {
	if rec.ShareID <= 0 || strings.TrimSpace(rec.URL) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Unlocked == nil {
		s.data.Unlocked = make(map[string]UnlockedShareRecord)
	}
	if rec.UnlockedAt == 0 {
		rec.UnlockedAt = now.Unix()
	}
	s.data.Unlocked[strconv.FormatInt(rec.ShareID, 10)] = rec
	if rec.CostPoints > 0 {
		if s.data.DailySpent == nil {
			s.data.DailySpent = make(map[string]int)
		}
		today := shanghaiDateKey(now)
		s.data.DailySpent[today] += rec.CostPoints
		s.pruneDailySpentLocked(now)
	}
	s.saveLocked()
}

func (s *stateStore) pruneDailySpentLocked(now time.Time) {
	cutoff := shanghaiDateKey(now.AddDate(0, 0, -30))
	for k := range s.data.DailySpent {
		if k < cutoff {
			delete(s.data.DailySpent, k)
		}
	}
}

func (s *stateStore) TodaySpent(now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.DailySpent[shanghaiDateKey(now)]
}

func (s *stateStore) UnlockedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data.Unlocked)
}

func (s *stateStore) ClearUnlocked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.data.Unlocked)
	s.data.Unlocked = make(map[string]UnlockedShareRecord)
	s.saveLocked()
	return n
}

func (s *stateStore) GetCheckinState() (lastDate, lastResult string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.LastCheckinDate, s.data.LastCheckinResult
}

func (s *stateStore) SaveCheckinResult(dateKey, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.LastCheckinDate = dateKey
	s.data.LastCheckinResult = result
	s.saveLocked()
}

func (s *stateStore) GetSavedAuthToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(s.data.AuthToken)
}

func (s *stateStore) GetSavedAuthTokenFor(email string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok := strings.TrimSpace(s.data.AuthToken)
	if tok == "" {
		return ""
	}
	want := strings.ToLower(strings.TrimSpace(email))
	saved := strings.ToLower(strings.TrimSpace(s.data.AuthEmail))
	if want != "" && saved != "" && saved != want {
		return ""
	}
	return tok
}

func (s *stateStore) SaveAuthToken(tok string) {
	s.SaveAuthTokenFor("", tok)
}

func (s *stateStore) SaveAuthTokenFor(email, tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok = strings.TrimSpace(tok)
	normEmail := strings.ToLower(strings.TrimSpace(email))
	if tok == "" {
		return
	}
	if tok == s.data.AuthToken && (normEmail == "" || normEmail == s.data.AuthEmail) {
		return
	}
	s.data.AuthToken = tok
	if normEmail != "" {
		s.data.AuthEmail = normEmail
	}
	s.saveLocked()
}

func (s *stateStore) ClearAuthToken() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.AuthToken == "" && s.data.AuthEmail == "" {
		return
	}
	s.data.AuthToken = ""
	s.data.AuthEmail = ""
	s.saveLocked()
}
