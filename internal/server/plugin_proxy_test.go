package server

import (
	"testing"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

func TestToPluginRPCConfigWithSystemProxyInheritance(t *testing.T) {
	const sysProxy = "http://192.168.1.2:7890"

	t.Run("TG source inherits system proxy without mutating original Extra", func(t *testing.T) {
		origExtra := map[string]any{"channels": "Lsp115"}
		inst := gcfg.PluginInstance{
			ID:       "tg-1",
			Type:     "tg",
			Category: "source",
			Extra:    origExtra,
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != sysProxy {
			t.Fatalf("expected inherited proxy_url=%q, got %q", sysProxy, got)
		}
		if got := extraStringValue(rpcCfg.Extra, "_proxy_source"); got != "system" {
			t.Fatalf("expected _proxy_source=system, got %q", got)
		}
		if _, leaked := origExtra["proxy_url"]; leaked {
			t.Fatalf("original inst.Extra must not be mutated")
		}
	})

	t.Run("TG source explicit instance proxy overrides system proxy", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:       "tg-2",
			Type:     "tg",
			Category: "source",
			Extra:    map[string]any{"proxy_url": "socks5://10.0.0.2:7891"},
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != "socks5://10.0.0.2:7891" {
			t.Fatalf("expected instance proxy preserved, got %q", got)
		}
		if got := extraStringValue(rpcCfg.Extra, "_proxy_source"); got != "instance" {
			t.Fatalf("expected _proxy_source=instance, got %q", got)
		}
	})

	t.Run("TG source direct override suppresses system proxy", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:       "tg-3",
			Type:     "tg",
			Category: "source",
			Extra:    map[string]any{"proxy_url": "direct"},
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != "direct" {
			t.Fatalf("expected direct preserved, got %q", got)
		}
		if got := extraStringValue(rpcCfg.Extra, "_proxy_source"); got != "direct" {
			t.Fatalf("expected _proxy_source=direct, got %q", got)
		}
	})

	t.Run("Local or private source BaseURL skips system proxy", func(t *testing.T) {
		for _, baseURL := range []string{
			"http://127.0.0.1:8888",
			"http://localhost:8888",
			"http://192.168.1.50:8888",
			"http://10.0.0.5:9117",
			"http://172.17.0.1:9117",
			"http://nas.local:8888",
		} {
			inst := gcfg.PluginInstance{
				ID:       "pansou-local",
				Type:     "pansou",
				Category: "source",
				BaseURL:  baseURL,
			}
			rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
			if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != "" {
				t.Fatalf("expected private base_url %q to skip system proxy, got %q", baseURL, got)
			}
		}
	})

	t.Run("Public source BaseURL inherits system proxy", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:       "pansou-pub",
			Type:     "pansou",
			Category: "source",
			BaseURL:  "https://pansou.example.com",
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != sysProxy {
			t.Fatalf("expected public pansou to inherit system proxy, got %q", got)
		}
	})

	t.Run("Anime public BT source inherits system proxy when BaseURL is empty or public", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:       "anime-mikan",
			Type:     "anime",
			Category: "source",
			Extra:    map[string]any{"site": "mikan"},
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != sysProxy {
			t.Fatalf("expected anime source to inherit system proxy, got %q", got)
		}
		if got := extraStringValue(rpcCfg.Extra, "_proxy_source"); got != "system" {
			t.Fatalf("expected _proxy_source=system, got %q", got)
		}
	})

	t.Run("Dian115 source inherits system proxy by default", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:      "dian115-main",
			Type:    "dian115",
			BaseURL: "https://m.dian115.com",
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != sysProxy {
			t.Fatalf("expected dian115 source to inherit system proxy, got %q", got)
		}
		if got := extraStringValue(rpcCfg.Extra, "_proxy_source"); got != "system" {
			t.Fatalf("expected _proxy_source=system, got %q", got)
		}
	})

	t.Run("Storage driver does not inherit system proxy", func(t *testing.T) {
		inst := gcfg.PluginInstance{
			ID:       "115-main",
			Type:     "115",
			Category: "storage",
		}
		rpcCfg := toPluginRPCConfigWithSystem(inst, sysProxy)
		if got := extraStringValue(rpcCfg.Extra, "proxy_url"); got != "" {
			t.Fatalf("expected storage driver not to inherit system proxy, got %q", got)
		}
	})
}

func TestInjectSystemProxyIntoParams(t *testing.T) {
	const sysProxy = "http://192.168.1.2:7890"

	orig := map[string]any{"api_id": 12345, "api_hash": "abcd"}
	out := injectSystemProxyIntoParams("tg", orig, sysProxy)
	if got := extraStringValue(out, "proxy_url"); got != sysProxy {
		t.Fatalf("expected injected proxy_url=%q, got %q", sysProxy, got)
	}
	if _, leaked := orig["proxy_url"]; leaked {
		t.Fatalf("expected original params map not mutated")
	}

	explicit := map[string]any{"api_id": 12345, "proxy_url": "direct"}
	outDirect := injectSystemProxyIntoParams("tg", explicit, sysProxy)
	if got := extraStringValue(outDirect, "proxy_url"); got != "direct" {
		t.Fatalf("expected direct preserved, got %q", got)
	}

	storageParams := map[string]any{"client_id": "abc"}
	outStorage := injectSystemProxyIntoParams("115", storageParams, sysProxy)
	if got := extraStringValue(outStorage, "proxy_url"); got != "" {
		t.Fatalf("expected 115 auth params not to receive system proxy, got %q", got)
	}
}
