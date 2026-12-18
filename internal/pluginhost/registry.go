package pluginhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/Qoo-330ml/Hexgate/pkg/vfsplugin"
)

type registeredDriver struct {
	pluginType string
	instanceID string
	cfgHash    string
	driver     *RemoteVFSDriver
}

func driverRegistryKey(pluginType, instanceID string) string {
	return NormalizePluginType(pluginType) + "\x00" + strings.TrimSpace(instanceID)
}

func hashInstanceConfig(cfg vfsplugin.InstanceConfig) string {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// AcquireDriver returns a shared, host-managed RemoteVFSDriver for the given instance config and policy.
// Repeated calls with the same (pluginType, instanceID, config) reuse the same RemoteVFSDriver so that
// host QPS/concurrency limiters, CDN client pools, and plugin BootID sync state are genuinely shared across requests.
func (m *Manager) AcquireDriver(cfg vfsplugin.InstanceConfig, policy HostPolicy) (*RemoteVFSDriver, error) {
	if m == nil {
		m = Default()
	}
	pluginType := NormalizePluginType(cfg.Type)
	cfg.Type = pluginType
	if strings.TrimSpace(cfg.ID) == "" {
		cfg.ID = buildInstanceID(pluginType, cfg)
	}
	key := driverRegistryKey(pluginType, cfg.ID)
	cfgHash := hashInstanceConfig(cfg)

	m.mu.Lock()
	if m.drivers == nil {
		m.drivers = make(map[string]*registeredDriver)
	}
	if existing := m.drivers[key]; existing != nil && existing.driver != nil && existing.cfgHash == cfgHash {
		drv := existing.driver
		m.mu.Unlock()
		drv.SetHostPolicy(policy)
		return drv, nil
	}
	m.mu.Unlock()

	drv, err := NewRemoteVFSDriverWithPolicy(m, cfg, policy)
	if err != nil {
		return nil, err
	}

	var replaced *RemoteVFSDriver
	m.mu.Lock()
	if existing := m.drivers[key]; existing != nil && existing.driver != nil {
		if existing.cfgHash == cfgHash {
			// Another goroutine won the race with the exact same config.
			winner := existing.driver
			m.mu.Unlock()
			drv.Close()
			winner.SetHostPolicy(policy)
			return winner, nil
		}
		replaced = existing.driver
	}
	m.drivers[key] = &registeredDriver{
		pluginType: pluginType,
		instanceID: cfg.ID,
		cfgHash:    cfgHash,
		driver:     drv,
	}
	m.mu.Unlock()

	if replaced != nil {
		replaced.Close()
	}
	return drv, nil
}

// DeleteManagedInstance removes an instance from the host driver registry and asks the running plugin to delete it.
func (m *Manager) DeleteManagedInstance(ctx context.Context, pluginType, instanceID string) error {
	if m == nil {
		return nil
	}
	normType := NormalizePluginType(pluginType)
	id := strings.TrimSpace(instanceID)
	if normType == "" || id == "" {
		return nil
	}
	key := driverRegistryKey(normType, id)

	m.mu.Lock()
	var prev *registeredDriver
	if m.drivers != nil {
		prev = m.drivers[key]
		delete(m.drivers, key)
	}
	if m.sources != nil {
		delete(m.sources, key)
	}
	if m.downloaders != nil {
		delete(m.downloaders, key)
	}
	client := m.runningClientLocked(normType)
	m.mu.Unlock()

	if prev != nil && prev.driver != nil {
		prev.driver.Close()
	}
	if client != nil {
		delCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return client.DeleteInstance(delCtx, id)
	}
	return nil
}

// ReconcileInstances synchronizes the host driver registry and already-running plugins with the latest config snapshot.
// Disabled or removed instances are closed locally and deleted from running plugin processes; enabled instances have
// their host policy updated and, if their plugin is already running, pushed via UpsertInstance.
func (m *Manager) ReconcileInstances(ctx context.Context, instances []vfsplugin.InstanceConfig, policies map[string]HostPolicy) {
	if m == nil {
		return
	}
	desiredEnabled := make(map[string]vfsplugin.InstanceConfig, len(instances))
	desiredAll := make(map[string]vfsplugin.InstanceConfig, len(instances))
	for _, raw := range instances {
		normType := NormalizePluginType(raw.Type)
		id := strings.TrimSpace(raw.ID)
		if normType == "" || id == "" {
			continue
		}
		raw.Type = normType
		raw.ID = id
		key := driverRegistryKey(normType, id)
		desiredAll[key] = raw
		if raw.Enabled {
			desiredEnabled[key] = raw
		}
	}

	// Find registered instances that were removed or disabled.
	type removal struct {
		pluginType string
		instanceID string
		driver     *RemoteVFSDriver
	}
	var toRemove []removal
	m.mu.Lock()
	for key, reg := range m.drivers {
		if _, keep := desiredEnabled[key]; !keep {
			toRemove = append(toRemove, removal{
				pluginType: reg.pluginType,
				instanceID: reg.instanceID,
				driver:     reg.driver,
			})
			delete(m.drivers, key)
		}
	}
	for key, reg := range m.sources {
		if _, keep := desiredEnabled[key]; !keep {
			toRemove = append(toRemove, removal{
				pluginType: reg.pluginType,
				instanceID: reg.instanceID,
			})
			delete(m.sources, key)
		}
	}
	for key, reg := range m.downloaders {
		if _, keep := desiredEnabled[key]; !keep {
			toRemove = append(toRemove, removal{
				pluginType: reg.pluginType,
				instanceID: reg.instanceID,
			})
			delete(m.downloaders, key)
		}
	}
	m.mu.Unlock()

	for _, rem := range toRemove {
		if rem.driver != nil {
			rem.driver.Close()
		}
		if cli := m.runningClient(rem.pluginType); cli != nil {
			delCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = cli.DeleteInstance(delCtx, rem.instanceID)
			cancel()
		}
	}

	// Also delete explicitly disabled instances from running plugins even if never acquired in registry.
	for _, inst := range desiredAll {
		if inst.Enabled {
			continue
		}
		if cli := m.runningClient(inst.Type); cli != nil {
			delCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = cli.DeleteInstance(delCtx, inst.ID)
			cancel()
		}
	}

	// Refresh enabled instances in registry and push config to already-running plugins.
	for _, inst := range desiredEnabled {
		var pol HostPolicy
		if policies != nil {
			pol = policies[inst.ID]
		}
		if isSourcePluginType(inst.Type) {
			src, err := m.AcquireSourceClient(inst, pol)
			if err != nil {
				continue
			}
			if cli := m.runningClient(inst.Type); cli != nil {
				upCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := cli.UpsertInstance(upCtx, inst); err == nil {
					if h, hErr := cli.Health(upCtx); hErr == nil && h != nil {
						src.markSynced(h.BootID, cli.SocketPath())
					}
				}
				cancel()
			}
			continue
		}
		if isDownloaderPluginType(inst.Type) {
			dl, err := m.AcquireDownloaderClient(inst, pol)
			if err != nil {
				continue
			}
			if cli := m.runningClient(inst.Type); cli != nil {
				upCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := cli.UpsertInstance(upCtx, inst); err == nil {
					if h, hErr := cli.Health(upCtx); hErr == nil && h != nil {
						dl.markSynced(h.BootID, cli.SocketPath())
					}
				}
				cancel()
			}
			continue
		}
		drv, err := m.AcquireDriver(inst, pol)
		if err != nil {
			continue
		}
		if cli := m.runningClient(inst.Type); cli != nil {
			upCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := cli.UpsertInstance(upCtx, inst); err == nil {
				if h, hErr := cli.Health(upCtx); hErr == nil && h != nil {
					drv.markSynced(h.BootID, cli.SocketPath())
				}
			}
			cancel()
		}
	}
}

// CloseAllDrivers clears the host driver registry and releases all cached CDN HTTP transports.
func (m *Manager) CloseAllDrivers() {
	if m == nil {
		return
	}
	m.mu.Lock()
	drivers := make([]*RemoteVFSDriver, 0, len(m.drivers))
	for _, reg := range m.drivers {
		if reg != nil && reg.driver != nil {
			drivers = append(drivers, reg.driver)
		}
	}
	m.drivers = make(map[string]*registeredDriver)
	m.sources = make(map[string]*registeredSource)
	m.downloaders = make(map[string]*registeredDownloader)
	m.mu.Unlock()

	for _, drv := range drivers {
		drv.Close()
	}
}

func isSourcePluginType(pluginType string) bool {
	switch NormalizePluginType(pluginType) {
	case "pansou", "tg", "anime", "pt", "dian115":
		return true
	default:
		return false
	}
}

func isDownloaderPluginType(pluginType string) bool {
	switch NormalizePluginType(pluginType) {
	case "qbittorrent", "transmission":
		return true
	default:
		return false
	}
}

func (m *Manager) runningClient(pluginType string) *vfsplugin.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runningClientLocked(pluginType)
}

func (m *Manager) runningClientLocked(pluginType string) *vfsplugin.Client {
	id := NormalizePluginType(pluginType)
	if proc := m.procs[id]; proc != nil && proc.client != nil && (proc.adopted || isProcessAlive(proc.doneCh)) {
		return proc.client
	}
	if ext := m.extClients[id]; ext != nil && ext.client != nil {
		return ext.client
	}
	return nil
}
