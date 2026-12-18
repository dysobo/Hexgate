package main

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type guestFileRecord struct {
	DriverName string `json:"driver_name"`
	ParentPath string `json:"parent_path"`
	Path       string `json:"path"`
	FileID     string `json:"file_id"`
	ParentID   string `json:"parent_id,omitempty"`
	Name       string `json:"name"`
	IsDir      bool   `json:"is_dir,omitempty"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modified_at"`
	PickCode   string `json:"pick_code,omitempty"`
	SHA1       string `json:"sha1,omitempty"`
	UpdatedAt  int64  `json:"updated_at"`
}

type openTokenRecord struct {
	RefreshToken    string `json:"refresh_token"`
	AccessToken     string `json:"access_token"`
	ExpiresIn       int64  `json:"expires_in,omitempty"`
	TokenObtainedAt int64  `json:"token_obtained_at,omitempty"`
}

type bindingGenerationRecord struct {
	Generation int64 `json:"generation"`
	UpdatedAt  int64 `json:"updated_at"`
}

// stateStore maintains fast in-memory caches for path->pickcode mappings,
// transferred guest files, and refreshed open115 tokens, persisting snapshots atomically inside stateDir.
type stateStore struct {
	mu                sync.RWMutex
	stateDir          string
	bindingGeneration int64
	pathPickCodes     map[string]string
	guestFiles        map[string]guestFileRecord
	openTokens        map[string]openTokenRecord
	dirtyBinding      bool
	dirtyPickCode     bool
	dirtyGuest        bool
	dirtyOpenTok      bool
}

func newStateStore(stateDir string) *stateStore {
	s := &stateStore{
		pathPickCodes: make(map[string]string),
		guestFiles:    make(map[string]guestFileRecord),
		openTokens:    make(map[string]openTokenRecord),
	}
	s.SetStateDir(stateDir)
	return s
}

func (s *stateStore) SetStateDir(dir string) {
	dir = strings.TrimSpace(dir)
	s.mu.Lock()
	s.stateDir = dir
	s.mu.Unlock()
	if dir != "" {
		s.loadFromDisk()
	}
}

func (s *stateStore) loadFromDisk() {
	s.mu.RLock()
	dir := s.stateDir
	s.mu.RUnlock()
	if dir == "" {
		return
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "binding_generation.json")); err == nil {
		var rec bindingGenerationRecord
		if json.Unmarshal(raw, &rec) == nil && rec.Generation > 0 {
			s.mu.Lock()
			if rec.Generation > s.bindingGeneration {
				s.bindingGeneration = rec.Generation
			}
			s.mu.Unlock()
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "path_pickcode.json")); err == nil {
		var m map[string]string
		if json.Unmarshal(raw, &m) == nil && len(m) > 0 {
			s.mu.Lock()
			for k, v := range m {
				if k != "" && v != "" {
					s.pathPickCodes[k] = v
				}
			}
			s.mu.Unlock()
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "guest_files.json")); err == nil {
		var m map[string]guestFileRecord
		if json.Unmarshal(raw, &m) == nil && len(m) > 0 {
			s.mu.Lock()
			for k, v := range m {
				if k != "" && v.FileID != "" {
					s.guestFiles[k] = v
				}
			}
			s.mu.Unlock()
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "open_tokens.json")); err == nil {
		var m map[string]openTokenRecord
		if json.Unmarshal(raw, &m) == nil && len(m) > 0 {
			s.mu.Lock()
			for k, v := range m {
				if k != "" && v.RefreshToken != "" {
					s.openTokens[k] = v
				}
			}
			s.mu.Unlock()
		}
	}
}

func (s *stateStore) Flush() {
	if s == nil {
		return
	}
	s.mu.Lock()
	dir := s.stateDir
	if dir == "" {
		s.mu.Unlock()
		return
	}
	var bindingSnap *bindingGenerationRecord
	if s.dirtyBinding {
		bindingSnap = &bindingGenerationRecord{
			Generation: s.bindingGeneration,
			UpdatedAt:  time.Now().Unix(),
		}
		s.dirtyBinding = false
	}
	var pcSnap map[string]string
	if s.dirtyPickCode {
		pcSnap = make(map[string]string, len(s.pathPickCodes))
		for k, v := range s.pathPickCodes {
			pcSnap[k] = v
		}
		s.dirtyPickCode = false
	}
	var guestSnap map[string]guestFileRecord
	if s.dirtyGuest {
		guestSnap = make(map[string]guestFileRecord, len(s.guestFiles))
		for k, v := range s.guestFiles {
			guestSnap[k] = v
		}
		s.dirtyGuest = false
	}
	var tokSnap map[string]openTokenRecord
	if s.dirtyOpenTok {
		tokSnap = make(map[string]openTokenRecord, len(s.openTokens))
		for k, v := range s.openTokens {
			tokSnap[k] = v
		}
		s.dirtyOpenTok = false
	}
	s.mu.Unlock()

	if bindingSnap != nil {
		if err := writeAtomicJSON(filepath.Join(dir, "binding_generation.json"), bindingSnap); err != nil {
			log.Printf("[hexgate·115] 写入 binding_generation.json 失败：%v", err)
			s.mu.Lock()
			s.dirtyBinding = true
			s.mu.Unlock()
		}
	}
	if pcSnap != nil {
		if err := writeAtomicJSON(filepath.Join(dir, "path_pickcode.json"), pcSnap); err != nil {
			log.Printf("[hexgate·115] 写入 path_pickcode.json 失败：%v", err)
			s.mu.Lock()
			s.dirtyPickCode = true
			s.mu.Unlock()
		}
	}
	if guestSnap != nil {
		if err := writeAtomicJSON(filepath.Join(dir, "guest_files.json"), guestSnap); err != nil {
			log.Printf("[hexgate·115] 写入 guest_files.json 失败：%v", err)
			s.mu.Lock()
			s.dirtyGuest = true
			s.mu.Unlock()
		}
	}
	if tokSnap != nil {
		if err := writeAtomicJSON(filepath.Join(dir, "open_tokens.json"), tokSnap); err != nil {
			log.Printf("[hexgate·115] 写入 open_tokens.json 失败（可能导致 OAuth 刷新令牌丢失）：%v", err)
			s.mu.Lock()
			s.dirtyOpenTok = true
			s.mu.Unlock()
		}
	}
}

func writeAtomicJSON(path string, payload any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *stateStore) GetPickCode(path string) (string, bool) {
	if s == nil || path == "" {
		return "", false
	}
	s.mu.RLock()
	pc, ok := s.pathPickCodes[path]
	s.mu.RUnlock()
	return pc, ok && pc != ""
}

func (s *stateStore) SetPickCode(path, pickCode string) {
	if s == nil || path == "" || pickCode == "" {
		return
	}
	s.mu.Lock()
	if s.pathPickCodes[path] != pickCode {
		s.pathPickCodes[path] = pickCode
		s.dirtyPickCode = true
	}
	s.mu.Unlock()
}

func (s *stateStore) DeletePickCode(path string) {
	if s == nil || path == "" {
		return
	}
	s.mu.Lock()
	if _, ok := s.pathPickCodes[path]; ok {
		delete(s.pathPickCodes, path)
		s.dirtyPickCode = true
	}
	s.mu.Unlock()
}

func (s *stateStore) GetOpenToken(key string) (openTokenRecord, bool) {
	if s == nil || strings.TrimSpace(key) == "" {
		return openTokenRecord{}, false
	}
	s.mu.RLock()
	rec, ok := s.openTokens[strings.TrimSpace(key)]
	s.mu.RUnlock()
	return rec, ok && rec.RefreshToken != ""
}

func (s *stateStore) SaveOpenToken(key string, rec openTokenRecord) {
	key = strings.TrimSpace(key)
	if s == nil || key == "" || strings.TrimSpace(rec.RefreshToken) == "" {
		return
	}
	s.mu.Lock()
	s.openTokens[key] = rec
	s.dirtyOpenTok = true
	s.mu.Unlock()
	s.Flush()
}

func (s *stateStore) SeedPickCodes(entries map[string]string) int {
	if s == nil || len(entries) == 0 {
		return 0
	}
	s.mu.Lock()
	added := 0
	for k, v := range entries {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		if s.pathPickCodes[k] != v {
			s.pathPickCodes[k] = v
			s.dirtyPickCode = true
			added++
		}
	}
	s.mu.Unlock()
	return added
}

func (s *stateStore) DumpPickCodes() map[string]string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.pathPickCodes))
	for k, v := range s.pathPickCodes {
		out[k] = v
	}
	return out
}

func guestFileKey(driverName, path string) string {
	return driverName + "|" + clean115Path(path)
}

func (s *stateStore) UpsertGuestFile(rec guestFileRecord) {
	if s == nil || rec.DriverName == "" || rec.Path == "" || rec.FileID == "" {
		return
	}
	if rec.UpdatedAt <= 0 {
		rec.UpdatedAt = time.Now().Unix()
	}
	rec.ParentPath = clean115Path(rec.ParentPath)
	rec.Path = clean115Path(rec.Path)
	rec.SHA1 = strings.ToUpper(strings.TrimSpace(rec.SHA1))

	s.mu.Lock()
	s.guestFiles[guestFileKey(rec.DriverName, rec.Path)] = rec
	s.dirtyGuest = true
	s.mu.Unlock()
}

func (s *stateStore) ListGuestFilesUnderPath(driverName, targetDir string) []guestFileRecord {
	return s.ListGuestFilesUnderPathByKeys([]string{driverName}, targetDir)
}

func (s *stateStore) ListGuestFilesUnderPathByKeys(driverNames []string, targetDir string) []guestFileRecord {
	if s == nil || len(driverNames) == 0 {
		return nil
	}
	keySet := make(map[string]struct{}, len(driverNames))
	for _, name := range driverNames {
		if name = strings.TrimSpace(name); name != "" {
			keySet[name] = struct{}{}
		}
	}
	if len(keySet) == 0 {
		return nil
	}
	cleanDir := clean115Path(targetDir)
	prefix := ""
	if cleanDir != "" && cleanDir != "." {
		prefix = cleanDir + "/"
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []guestFileRecord
	seenFileIDs := make(map[string]struct{})
	for _, rec := range s.guestFiles {
		if _, ok := keySet[rec.DriverName]; !ok || rec.IsDir {
			continue
		}
		if prefix == "" || strings.HasPrefix(rec.Path, prefix) || rec.ParentPath == cleanDir {
			if rec.FileID != "" {
				if _, dup := seenFileIDs[rec.FileID]; dup {
					continue
				}
				seenFileIDs[rec.FileID] = struct{}{}
			}
			out = append(out, rec)
		}
	}
	return out
}

func (s *stateStore) DeleteGuestFilesByIDs(driverName string, fileIDs []string) {
	s.DeleteGuestFilesByIDsForKeys([]string{driverName}, fileIDs)
}

func (s *stateStore) DeleteGuestFilesByIDsForKeys(driverNames []string, fileIDs []string) {
	if s == nil || len(driverNames) == 0 || len(fileIDs) == 0 {
		return
	}
	keySet := make(map[string]struct{}, len(driverNames))
	for _, name := range driverNames {
		if name = strings.TrimSpace(name); name != "" {
			keySet[name] = struct{}{}
		}
	}
	if len(keySet) == 0 {
		return
	}
	idSet := make(map[string]struct{}, len(fileIDs))
	for _, id := range fileIDs {
		idSet[id] = struct{}{}
	}
	s.mu.Lock()
	for k, rec := range s.guestFiles {
		if _, ok := keySet[rec.DriverName]; !ok {
			continue
		}
		if _, ok := idSet[rec.FileID]; ok {
			delete(s.guestFiles, k)
			s.dirtyGuest = true
		}
	}
	s.mu.Unlock()
}
