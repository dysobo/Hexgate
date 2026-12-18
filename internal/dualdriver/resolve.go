package dualdriver

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/vfs"
)

// ResolveOptions configures how ResolveConfiguredDriver selects and validates a storage driver.
type ResolveOptions struct {
	// AllowDefault permits resolving a default driver when requestedName is empty.
	AllowDefault bool
	// SkipLoginCheck skips dd.LoginCheck() on non-115 plugin drivers (used by callers that check lazily).
	SkipPluginLoginCheck bool
	// PreferIdle prefers non-busy 115 accounts using IsBusyAccount when selecting a 115 Cookie driver.
	IsBusyAccount func(string) bool
	// Fallback115Name is used when a matched CookieEntry has an empty Name.
	Fallback115Name string
}

// ResolvedDriver is the single canonical result of resolving a configured cloud storage driver.
type ResolvedDriver struct {
	Driver      *DualDriver
	Name        string
	StorageType string
	CacheKey    string
}

// ResolveConfiguredDriver resolves a storage driver from unified Plugins.Instances (non-115) or 115 MainCookies.
// Supported requestedName formats:
//   - "storage:<id|name>" or "plugin:<id|name>": strictly resolves a non-115 storage plugin instance.
//   - "cookie:<index|name>": strictly resolves a 115 Cookie account.
//   - "<id|name>": checks non-115 storage plugin instance first, then 115 Cookie account.
//   - "": when AllowDefault is true, picks an active 115 Cookie account or else the first enabled storage plugin.
func ResolveConfiguredDriver(cfg *gcfg.Config, requestedName string, opts ResolveOptions) (*ResolvedDriver, error) {
	if cfg == nil {
		return nil, fmt.Errorf("配置不能为空")
	}
	raw := strings.TrimSpace(requestedName)

	buildPlugin := func(inst gcfg.PluginInstance) (*ResolvedDriver, error) {
		dd, err := NewPluginInstanceDualDriver(inst)
		if err != nil {
			return nil, fmt.Errorf("初始化存储驱动失败 [%s]: %w", inst.Name, err)
		}
		if !opts.SkipPluginLoginCheck {
			if err := dd.LoginCheck(); err != nil {
				return nil, fmt.Errorf("网盘连接检查失败 [%s]: %w", inst.Name, err)
			}
		}
		displayName := strings.TrimSpace(inst.Name)
		if displayName == "" {
			displayName = strings.TrimSpace(inst.ID)
		}
		return &ResolvedDriver{
			Driver:      dd,
			Name:        displayName,
			StorageType: gcfg.NormalizePluginStorageType(inst.Type),
			CacheKey:    "storage:" + displayName,
		}, nil
	}

	buildCookie := func(rawName, rawCookie string, index int) (*ResolvedDriver, error) {
		if strings.TrimSpace(rawCookie) == "" {
			return nil, fmt.Errorf("没有可用的 115 Cookie 账号")
		}
		name := strings.TrimSpace(rawName)
		if name == "" {
			if opts.Fallback115Name != "" {
				name = opts.Fallback115Name
			} else if index >= 0 {
				name = fmt.Sprintf("主账号 #%d", index+1)
			} else {
				name = "115"
			}
		}
		dd, err := NewCookie115DualDriver(name, rawCookie, cfg.Cookies.QPS, "")
		if err != nil {
			return nil, err
		}
		if err := dd.LoginCheck(); err != nil {
			return nil, fmt.Errorf("115 Cookie 登录失败 [%s]: %w", name, err)
		}
		cacheKey := fmt.Sprintf("cookie:%d", index)
		if index < 0 {
			cacheKey = "cookie:" + name
		}
		return &ResolvedDriver{
			Driver:      dd,
			Name:        name,
			StorageType: string(vfs.Kind115),
			CacheKey:    cacheKey,
		}, nil
	}

	findCookieByIndexOrName := func(key string) (string, string, int, bool) {
		k := strings.TrimSpace(key)
		if idx, err := strconv.Atoi(k); err == nil && idx >= 0 && idx < len(cfg.Cookies.MainCookies) {
			entry := cfg.Cookies.MainCookies[idx]
			if entry.Enabled && strings.TrimSpace(entry.Cookie) != "" && !strings.Contains(entry.Cookie, "请填写") {
				return entry.Name, entry.Cookie, idx, true
			}
			// If the indexed cookie was disabled, try falling back to an active sibling of the same UID.
			if uid := gcfg.Extract115CookieUID(entry.Cookie); uid != "" {
				if acc := cfg.FindLogicalMain115Account("uid:" + uid); acc != nil {
					for i := range cfg.Cookies.MainCookies {
						if cfg.Cookies.MainCookies[i].Cookie == acc.Entry.Cookie {
							return acc.Entry.Name, acc.Entry.Cookie, i, true
						}
					}
					return acc.Entry.Name, acc.Entry.Cookie, -1, true
				}
			}
			return "", "", -1, false
		}
		for i := range cfg.Cookies.MainCookies {
			entry := cfg.Cookies.MainCookies[i]
			if !entry.Enabled || strings.TrimSpace(entry.Cookie) == "" || strings.Contains(entry.Cookie, "请填写") {
				continue
			}
			if k != "" && strings.EqualFold(strings.TrimSpace(entry.Name), k) {
				return entry.Name, entry.Cookie, i, true
			}
		}
		if k != "" {
			if acc := cfg.FindLogicalMain115Account(k); acc != nil {
				for i := range cfg.Cookies.MainCookies {
					if cfg.Cookies.MainCookies[i].Cookie == acc.Entry.Cookie {
						return acc.Entry.Name, acc.Entry.Cookie, i, true
					}
				}
				return acc.Entry.Name, acc.Entry.Cookie, -1, true
			}
		}
		return "", "", -1, false
	}

	findCookieRef := func(name string) (string, string, int, bool) {
		var ref *gcfg.DualDriverRef
		if opts.IsBusyAccount != nil {
			ref = cfg.FindIdleDualDriverByName(name, opts.IsBusyAccount)
		} else {
			ref = cfg.FindDualDriverByName(name)
		}
		if ref == nil || ref.Cookie == nil || strings.TrimSpace(ref.Cookie.Cookie) == "" {
			return "", "", -1, false
		}
		idx := -1
		for i := range cfg.Cookies.MainCookies {
			if cfg.Cookies.MainCookies[i].Cookie == ref.Cookie.Cookie &&
				strings.EqualFold(strings.TrimSpace(cfg.Cookies.MainCookies[i].Name), strings.TrimSpace(ref.Cookie.Name)) {
				idx = i
				break
			}
		}
		return ref.Cookie.Name, ref.Cookie.Cookie, idx, true
	}

	// 1. Explicit plugin/storage prefix
	if strings.HasPrefix(raw, "storage:") || strings.HasPrefix(raw, "plugin:") {
		key := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "storage:"), "plugin:"))
		if inst := cfg.FindPluginInstance(key); inst != nil && gcfg.NormalizePluginStorageType(inst.Type) != string(vfs.Kind115) {
			return buildPlugin(*inst)
		}
		return nil, fmt.Errorf("指定的网盘存储不可用: %s", key)
	}

	// 2. Explicit cookie prefix
	if strings.HasPrefix(raw, "cookie:") {
		key := strings.TrimSpace(strings.TrimPrefix(raw, "cookie:"))
		if cName, cVal, idx, ok := findCookieByIndexOrName(key); ok {
			return buildCookie(cName, cVal, idx)
		}
		return nil, fmt.Errorf("没有可用的 115 Cookie 账号: %s", raw)
	}

	// 3. Explicit unprefixed name/ID
	if raw != "" {
		if inst := cfg.FindPluginInstance(raw); inst != nil && gcfg.NormalizePluginStorageType(inst.Type) != string(vfs.Kind115) {
			return buildPlugin(*inst)
		}
		if cName, cVal, idx, ok := findCookieRef(raw); ok {
			return buildCookie(cName, cVal, idx)
		}
		return nil, fmt.Errorf("指定的网盘存储不可用: %s", raw)
	}

	// 4. Empty name: only resolve default when explicitly allowed
	if !opts.AllowDefault {
		return nil, fmt.Errorf("未指定网盘存储驱动")
	}
	if cName, cVal, idx, ok := findCookieRef(""); ok {
		return buildCookie(cName, cVal, idx)
	}
	if inst := cfg.FirstActiveStoragePlugin(); inst != nil {
		return buildPlugin(*inst)
	}
	return nil, fmt.Errorf("没有可用的 115 Cookie 账号或 WebDAV/OpenList 网盘存储")
}
