package hexpool

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

// ShareScope represents a read-only 115 sharing scope automatically derived from a configured STRM task.
type ShareScope struct {
	TaskIndex     int    `json:"task_index"`
	TaskName      string `json:"task_name"`
	TaskEnabled   bool   `json:"task_enabled"`
	DriverName    string `json:"driver_name"`
	Path          string `json:"path"`
	requestDriver string
}

// ResolveStrmShareScopes derives all 115 sharing scopes from configured STRM tasks.
// Both enabled and disabled STRM tasks with a non-empty path on 115 storage are included;
// non-115 storage plugins (WebDAV / OpenList / Quark / etc.) are automatically skipped.
func ResolveStrmShareScopes(cfg *gcfg.Config) []ShareScope {
	if cfg == nil || len(cfg.Strm.Tasks) == 0 {
		return nil
	}
	scopes := make([]ShareScope, 0, len(cfg.Strm.Tasks))
	for idx, task := range cfg.Strm.Tasks {
		normPath := normalizeDirPath(task.Path)
		if normPath == "" {
			continue
		}
		reqDriver, displayDriver, ok := resolve115DriverForStrmTask(cfg, task.DriverName)
		if !ok {
			continue
		}
		taskName := strings.TrimSpace(task.Name)
		if taskName == "" {
			taskName = fmt.Sprintf("STRM 任务 #%d", idx+1)
		}
		scopes = append(scopes, ShareScope{
			TaskIndex:     idx,
			TaskName:      taskName,
			TaskEnabled:   task.Enabled,
			DriverName:    displayDriver,
			Path:          normPath,
			requestDriver: reqDriver,
		})
	}
	return scopes
}

// resolve115DriverForStrmTask determines whether a STRM task targets 115 storage and returns
// (driverProviderKey, displayDriverName, is115).
func resolve115DriverForStrmTask(cfg *gcfg.Config, rawDriver string) (string, string, bool) {
	raw := strings.TrimSpace(rawDriver)

	// Explicit non-115 plugin prefix.
	if strings.HasPrefix(raw, "storage:") || strings.HasPrefix(raw, "plugin:") {
		return "", "", false
	}

	// Explicit 115 cookie prefix (e.g. "cookie:0" or "cookie:主号").
	if strings.HasPrefix(raw, "cookie:") {
		key := strings.TrimSpace(strings.TrimPrefix(raw, "cookie:"))
		display := resolveCookieDisplayName(cfg, key)
		if _, err := strconv.Atoi(key); err == nil {
			if display == "" {
				display = raw
			}
			return raw, display, true
		}
		if display != "" {
			return display, display, true
		}
		return key, key, true
	}

	// Explicit unprefixed driver name: exclude if it matches any non-115 plugin instance.
	if raw != "" {
		if cfg != nil {
			if inst := cfg.FindPluginInstanceAny(raw); inst != nil && gcfg.NormalizePluginStorageType(inst.Type) != "115" {
				return "", "", false
			}
			if acc := cfg.FindLogicalAll115Account(raw); acc != nil {
				return raw, acc.Name, true
			}
		}
		return raw, gcfg.Strip115CookieAppSuffix(raw), true
	}

	// Empty DriverName uses the system default storage: 115 takes precedence when an active 115 cookie exists.
	if cfg != nil {
		if accounts := cfg.LogicalMain115Accounts(); len(accounts) > 0 {
			name := strings.TrimSpace(accounts[0].Name)
			if name == "" {
				name = "默认主 115 账号"
			}
			return "", name, true
		}
		// No active 115 cookie, and a non-115 storage plugin is active -> default resolves to non-115.
		if cfg.FirstActiveStoragePlugin() != nil {
			return "", "", false
		}
	}

	// Neither cookies nor non-115 plugins configured (e.g. unit tests or unconfigured default): keep as default 115.
	return "", "", true
}

func resolveCookieDisplayName(cfg *gcfg.Config, key string) string {
	if cfg == nil {
		return ""
	}
	if acc := cfg.FindLogicalAll115Account("cookie:" + key); acc != nil && strings.TrimSpace(acc.Name) != "" {
		return acc.Name
	}
	if idx, err := strconv.Atoi(key); err == nil && idx >= 0 {
		all := cfg.ActiveAllCookies()
		if idx < len(all) {
			if name := gcfg.Strip115CookieAppSuffix(all[idx].Name); name != "" {
				return name
			}
			return fmt.Sprintf("115 账号 #%d", idx+1)
		}
		if idx < len(cfg.Cookies.MainCookies) {
			if name := gcfg.Strip115CookieAppSuffix(cfg.Cookies.MainCookies[idx].Name); name != "" {
				return name
			}
			return fmt.Sprintf("主账号 #%d", idx+1)
		}
	}
	for _, entry := range cfg.ActiveAllCookies() {
		if strings.EqualFold(strings.TrimSpace(entry.Name), key) {
			return gcfg.Strip115CookieAppSuffix(entry.Name)
		}
	}
	return gcfg.Strip115CookieAppSuffix(key)
}

// collapseNestedPaths normalizes, deduplicates, and removes child paths already covered by a parent path.
func collapseNestedPaths(paths []string) []string {
	unique := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		np := normalizeDirPath(p)
		if np == "" {
			continue
		}
		if _, dup := seen[np]; dup {
			continue
		}
		seen[np] = struct{}{}
		unique = append(unique, np)
	}
	sort.Slice(unique, func(i, j int) bool {
		if len(unique[i]) != len(unique[j]) {
			return len(unique[i]) < len(unique[j])
		}
		return unique[i] < unique[j]
	})
	collapsed := make([]string, 0, len(unique))
	for _, cand := range unique {
		covered := false
		for _, anc := range collapsed {
			if anc == "/" || cand == anc || strings.HasPrefix(cand, anc+"/") {
				covered = true
				break
			}
		}
		if !covered {
			collapsed = append(collapsed, cand)
		}
	}
	sort.Strings(collapsed)
	return collapsed
}

// ShareScopesKey returns a deterministic fingerprint of all 115 STRM sharing scopes.
func ShareScopesKey(cfg *gcfg.Config) string {
	scopes := ResolveStrmShareScopes(cfg)
	if len(scopes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(scopes))
	for _, sc := range scopes {
		parts = append(parts, sc.requestDriver+"\x00"+sc.Path)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}
