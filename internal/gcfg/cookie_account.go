package gcfg

import (
	"fmt"
	"strconv"
	"strings"
)

// known115AppSuffixes lists QR-scanned terminal/app labels in longest-first order
// so stripping "115 Android" happens before "Android", "115 iOS" before "iOS", etc.
var known115AppSuffixes = []string{
	"115 Android",
	"115 iOS",
	"115 iPad",
	"115 客户端",
	"115 桌面端",
	"微信小程序",
	"支付宝小程序",
	"QAndroid",
	"Android",
	"网页版",
	"iOS",
	"TV",
}

// Logical115Account represents one unique 115 account aggregated across multiple
// terminal/endpoint cookies sharing the same 115 UID.
type Logical115Account struct {
	ID          string
	Name        string
	PrimaryName string
	UID         string
	Role        string // "admin" | "guest"
	Entry       CookieEntry
	Entries     []CookieEntry
	Aliases     []string
	CookieCount int
}

// Extract115CookieUID extracts the user ID prefix from a 115 Cookie header
// (e.g. "UID=89231102_R1_1760012; CID=..." -> "89231102").
func Extract115CookieUID(cookie string) string {
	for _, part := range strings.Split(cookie, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "UID") {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if idx := strings.IndexByte(v, '_'); idx > 0 {
			v = strings.TrimSpace(v[:idx])
		}
		if v != "" {
			return v
		}
	}
	return ""
}

// Strip115CookieAppSuffix strips a trailing scanned client label (such as
// "微信小程序", "网页版", "115 iOS", "QAndroid", "TV") when separated by
// whitespace from a non-empty account name prefix.
func Strip115CookieAppSuffix(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	for _, suffix := range known115AppSuffixes {
		lowerSuffix := strings.ToLower(suffix)
		if !strings.HasSuffix(lower, lowerSuffix) {
			continue
		}
		prefixLen := len(trimmed) - len(suffix)
		if prefixLen <= 0 {
			continue
		}
		before := trimmed[:prefixLen]
		last := before[len(before)-1]
		if last != ' ' && last != '\t' {
			continue
		}
		cleaned := strings.TrimSpace(before)
		if cleaned != "" {
			return cleaned
		}
	}
	return trimmed
}

type indexedCookieSlot struct {
	entry   CookieEntry
	role    string
	allIdx  int
	mainIdx int // >=0 for main_cookies raw index, -1 for guest
}

// LogicalMain115Accounts deduplicates active main 115 cookies by 115 UID so
// multi-device cookies of the same 115 account appear as a single selectable account.
func (c *Config) LogicalMain115Accounts() []Logical115Account {
	if c == nil {
		return nil
	}
	slots := make([]indexedCookieSlot, 0, len(c.Cookies.MainCookies))
	activeIdx := 0
	for i := range c.Cookies.MainCookies {
		entry := c.Cookies.MainCookies[i]
		if !isActiveCookieEntry(&entry) {
			continue
		}
		slots = append(slots, indexedCookieSlot{
			entry:   entry,
			role:    "admin",
			allIdx:  activeIdx,
			mainIdx: i,
		})
		activeIdx++
	}
	return buildLogical115Accounts(slots, c.Cookies.MainCookies, nil)
}

// LogicalAll115Accounts deduplicates active main + guest 115 cookies by 115 UID.
// If the same UID appears in both main and guest cookies, it is represented once
// under the admin role.
func (c *Config) LogicalAll115Accounts() []Logical115Account {
	if c == nil {
		return nil
	}
	slots := make([]indexedCookieSlot, 0, len(c.Cookies.MainCookies)+len(c.Cookies.GuestCookies))
	activeIdx := 0
	for i := range c.Cookies.MainCookies {
		entry := c.Cookies.MainCookies[i]
		if !isActiveCookieEntry(&entry) {
			continue
		}
		slots = append(slots, indexedCookieSlot{
			entry:   entry,
			role:    "admin",
			allIdx:  activeIdx,
			mainIdx: i,
		})
		activeIdx++
	}
	for i := range c.Cookies.GuestCookies {
		entry := c.Cookies.GuestCookies[i]
		if !isActiveCookieEntry(&entry) {
			continue
		}
		slots = append(slots, indexedCookieSlot{
			entry:   entry,
			role:    "guest",
			allIdx:  activeIdx,
			mainIdx: -1,
		})
		activeIdx++
	}
	return buildLogical115Accounts(slots, c.Cookies.MainCookies, c.Cookies.GuestCookies)
}

func buildLogical115Accounts(slots []indexedCookieSlot, allMain []CookieEntry, allGuest []CookieEntry) []Logical115Account {
	if len(slots) == 0 {
		return nil
	}
	type groupBuilder struct {
		acc          Logical115Account
		rawNames     []string
		aliasSet     map[string]struct{}
		firstMainIdx int
		firstAllIdx  int
	}

	addAlias := func(gb *groupBuilder, value string) {
		v := strings.TrimSpace(value)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if _, exists := gb.aliasSet[key]; exists {
			return
		}
		gb.aliasSet[key] = struct{}{}
		gb.acc.Aliases = append(gb.acc.Aliases, v)
	}

	groups := make([]*groupBuilder, 0, len(slots))
	byUID := make(map[string]*groupBuilder)

	for _, slot := range slots {
		uid := Extract115CookieUID(slot.entry.Cookie)
		if uid != "" {
			if existing, ok := byUID[uid]; ok {
				existing.acc.Entries = append(existing.acc.Entries, slot.entry)
				existing.acc.CookieCount++
				if raw := strings.TrimSpace(slot.entry.Name); raw != "" {
					existing.rawNames = append(existing.rawNames, raw)
					addAlias(existing, raw)
				}
				addAlias(existing, "cookie:"+strconv.Itoa(slot.allIdx))
				if slot.mainIdx >= 0 {
					addAlias(existing, "cookie:"+strconv.Itoa(slot.mainIdx))
					addAlias(existing, fmt.Sprintf("cookie#%d", slot.mainIdx+1))
				}
				continue
			}
		}

		id := "cookie:" + strconv.Itoa(slot.allIdx)
		if uid != "" {
			id = "cookie:uid:" + uid
		}
		gb := &groupBuilder{
			acc: Logical115Account{
				ID:          id,
				UID:         uid,
				Role:        slot.role,
				Entry:       slot.entry,
				Entries:     []CookieEntry{slot.entry},
				CookieCount: 1,
			},
			aliasSet:     make(map[string]struct{}),
			firstMainIdx: slot.mainIdx,
			firstAllIdx:  slot.allIdx,
		}
		if raw := strings.TrimSpace(slot.entry.Name); raw != "" {
			gb.rawNames = append(gb.rawNames, raw)
			addAlias(gb, raw)
		}
		addAlias(gb, id)
		addAlias(gb, "cookie:"+strconv.Itoa(slot.allIdx))
		if slot.mainIdx >= 0 {
			addAlias(gb, "cookie:"+strconv.Itoa(slot.mainIdx))
			addAlias(gb, fmt.Sprintf("cookie#%d", slot.mainIdx+1))
			addAlias(gb, fmt.Sprintf("admin#%d", slot.allIdx+1))
		}
		if uid != "" {
			addAlias(gb, "uid:"+uid)
			addAlias(gb, "cookie:uid:"+uid)
			byUID[uid] = gb
		}
		groups = append(groups, gb)
	}

	// Include disabled sibling cookie names sharing the same UID as aliases
	// so previously saved driver names keep resolving when one terminal cookie is disabled.
	collectDisabledAliases := func(entries []CookieEntry) {
		for _, entry := range entries {
			if isActiveCookieEntry(&entry) {
				continue
			}
			uid := Extract115CookieUID(entry.Cookie)
			if uid == "" {
				continue
			}
			if gb, ok := byUID[uid]; ok {
				if raw := strings.TrimSpace(entry.Name); raw != "" {
					addAlias(gb, raw)
					if stripped := Strip115CookieAppSuffix(raw); stripped != "" {
						addAlias(gb, stripped)
					}
				}
			}
		}
	}
	collectDisabledAliases(allMain)
	collectDisabledAliases(allGuest)

	// Derive clean display name for each logical account.
	roleCounts := map[string]int{}
	nameRoleCounts := map[string]int{}
	strippedNames := make([]string, len(groups))
	rawPrimaryNames := make([]string, len(groups))

	for i, gb := range groups {
		roleCounts[gb.acc.Role]++
		roleIndex := roleCounts[gb.acc.Role]

		rawPrimary := ""
		if len(gb.rawNames) > 0 {
			rawPrimary = gb.rawNames[0]
		}
		rawPrimaryNames[i] = rawPrimary

		candidate := Strip115CookieAppSuffix(rawPrimary)
		if candidate == "" {
			if gb.acc.Role == "guest" {
				candidate = fmt.Sprintf("访客账号 #%d", roleIndex)
			} else {
				candidate = fmt.Sprintf("管理员账号 #%d", roleIndex)
			}
		}
		strippedNames[i] = candidate
		nameRoleCounts[gb.acc.Role+":"+strings.ToLower(candidate)]++
	}

	out := make([]Logical115Account, 0, len(groups))
	for i, gb := range groups {
		displayName := strippedNames[i]
		// If two distinct accounts in the same role collapse to the same stripped name,
		// prefer their original distinct name or append UID to keep them distinguishable.
		if nameRoleCounts[gb.acc.Role+":"+strings.ToLower(displayName)] > 1 {
			if rawPrimaryNames[i] != "" && !strings.EqualFold(rawPrimaryNames[i], displayName) {
				displayName = rawPrimaryNames[i]
			} else if gb.acc.UID != "" {
				displayName = fmt.Sprintf("%s (UID %s)", displayName, gb.acc.UID)
			}
		}
		primaryName := rawPrimaryNames[i]
		if primaryName == "" {
			primaryName = displayName
		}
		gb.acc.Name = displayName
		gb.acc.PrimaryName = primaryName
		addAlias(gb, displayName)
		addAlias(gb, primaryName)
		out = append(out, gb.acc)
	}
	return out
}

// FindLogicalMain115Account resolves a key (empty, clean name, raw sibling cookie name,
// "cookie:<index>", "cookie:uid:<uid>", "uid:<uid>", or disabled sibling cookie name)
// to its logical active main 115 account.
func (c *Config) FindLogicalMain115Account(key string) *Logical115Account {
	if c == nil {
		return nil
	}
	accounts := c.LogicalMain115Accounts()
	return matchLogical115Account(accounts, key, false)
}

// FindLogicalAll115Account resolves a key across all active main + guest 115 accounts.
// When key is empty, it defaults strictly to the first active admin account (never guest).
func (c *Config) FindLogicalAll115Account(key string) *Logical115Account {
	if c == nil {
		return nil
	}
	accounts := c.LogicalAll115Accounts()
	return matchLogical115Account(accounts, key, true)
}

func matchLogical115Account(accounts []Logical115Account, rawKey string, adminOnlyDefault bool) *Logical115Account {
	if len(accounts) == 0 {
		return nil
	}
	key := strings.TrimSpace(rawKey)
	if key == "" {
		if adminOnlyDefault {
			for i := range accounts {
				if accounts[i].Role == "admin" {
					cp := accounts[i]
					return &cp
				}
			}
			return nil
		}
		cp := accounts[0]
		return &cp
	}

	candidates := []string{key}
	if strings.HasPrefix(strings.ToLower(key), "cookie:") {
		trimmed := strings.TrimSpace(key[len("cookie:"):])
		if trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}

	// Pass 1: exact ID match (case-sensitive then case-insensitive)
	for i := range accounts {
		if accounts[i].ID == key {
			cp := accounts[i]
			return &cp
		}
	}
	for i := range accounts {
		if strings.EqualFold(accounts[i].ID, key) {
			cp := accounts[i]
			return &cp
		}
	}

	// Pass 2: exact raw Entry.Name match across active entries
	for _, cand := range candidates {
		for i := range accounts {
			for _, entry := range accounts[i].Entries {
				if strings.EqualFold(strings.TrimSpace(entry.Name), cand) {
					cp := accounts[i]
					cp.Entry = entry
					return &cp
				}
			}
		}
	}

	// Pass 3: clean account Name match
	for _, cand := range candidates {
		for i := range accounts {
			if strings.EqualFold(strings.TrimSpace(accounts[i].Name), cand) {
				cp := accounts[i]
				return &cp
			}
		}
	}

	// Pass 4: any alias match (cookie:<idx>, uid:<uid>, disabled sibling name, etc.)
	for _, cand := range candidates {
		for i := range accounts {
			for _, alias := range accounts[i].Aliases {
				if strings.EqualFold(alias, cand) {
					cp := accounts[i]
					return &cp
				}
			}
		}
	}

	return nil
}

// SameLogical115Account reports whether two non-empty driver/account keys resolve
// to the same logical 115 account (e.g. two cookies sharing the same 115 UID).
func (c *Config) SameLogical115Account(keyA, keyB string) bool {
	if c == nil {
		return false
	}
	a := strings.TrimSpace(keyA)
	b := strings.TrimSpace(keyB)
	if a == "" || b == "" {
		return false
	}
	if strings.EqualFold(a, b) {
		return true
	}
	accA := c.FindLogicalAll115Account(a)
	accB := c.FindLogicalAll115Account(b)
	if accA == nil || accB == nil {
		return false
	}
	return accA.ID == accB.ID
}
