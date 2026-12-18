package server

import (
	"fmt"
	"strings"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

func isRiskBlockCookieDisableReason(reason string) bool {
	lower := strings.ToLower(strings.TrimSpace(reason))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "405") ||
		strings.Contains(lower, "阿里云阻断") ||
		strings.Contains(lower, "风控") ||
		strings.Contains(lower, "安全威胁") ||
		strings.Contains(lower, "访问被阻断")
}

func matchesCookieSlotName(entryName, defaultPrefix string, idx int, target string) bool {
	entryName = strings.TrimSpace(entryName)
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if entryName != "" && strings.EqualFold(entryName, target) {
		return true
	}
	fallback := fmt.Sprintf("%s#%d", defaultPrefix, idx+1)
	if entryName == "" && strings.EqualFold(fallback, target) {
		return true
	}
	return strings.EqualFold(fmt.Sprintf("legacy-%s-%d-%s", defaultPrefix, idx, firstNonEmpty(entryName, fallback)), target)
}

func disable115Cookie(accountName, reason string) {
	accountName = strings.TrimSpace(accountName)
	if accountName == "" {
		return
	}
	disabled := false
	skippedLastMain := false
	isRiskBlock := isRiskBlockCookieDisableReason(reason)
	if err := gcfg.Update(configPath, func(cfg *gcfg.Config) error {
		activeMain := 0
		for _, mc := range cfg.Cookies.MainCookies {
			if mc.Enabled && strings.TrimSpace(mc.Cookie) != "" {
				activeMain++
			}
		}
		for i := range cfg.Cookies.MainCookies {
			mc := &cfg.Cookies.MainCookies[i]
			if !mc.Enabled {
				continue
			}
			if matchesCookieSlotName(mc.Name, "admin", i, accountName) ||
				strings.EqualFold(fmt.Sprintf("legacy-main-%d-%s", i, firstNonEmpty(strings.TrimSpace(mc.Name), fmt.Sprintf("admin#%d", i+1))), accountName) {
				if isRiskBlock && activeMain <= 1 {
					skippedLastMain = true
					return nil
				}
				mc.Enabled = false
				disabled = true
				return nil
			}
		}
		for i := range cfg.Cookies.GuestCookies {
			gc := &cfg.Cookies.GuestCookies[i]
			if !gc.Enabled {
				continue
			}
			if matchesCookieSlotName(gc.Name, "guest", i, accountName) ||
				matchesCookieSlotName(gc.Name, "personal", i, accountName) {
				gc.Enabled = false
				disabled = true
				return nil
			}
		}
		return nil
	}); err != nil {
		if store != nil {
			hexlog.New("warn", "115", "115.cookie_auto_disable_failed").
				Narrative("尝试自动禁用异常 115 Cookie 账号「%s」失败", accountName).
				Group("账号", hexlog.F("名称", accountName), hexlog.F("原因", reason)).
				Error(err).
				Emit(store)
		}
		return
	}
	if skippedLastMain && store != nil {
		hexlog.New("warn", "115", "115.cookie_auto_disable_skipped").
			Narrative("唯一主 115 Cookie「%s」触发风控（%s），已跳过永久禁用并依赖冷却恢复", accountName, reason).
			Group("账号", hexlog.F("名称", accountName), hexlog.F("原因", reason)).
			Emit(store)
		return
	}
	if disabled && store != nil {
		hexlog.New("warn", "115", "115.cookie_auto_disabled").
			Narrative("已自动禁用异常 115 Cookie 账号「%s」（原因：%s）", accountName, reason).
			Group("账号", hexlog.F("名称", accountName), hexlog.F("禁用原因", reason)).
			Emit(store)
	}
}
