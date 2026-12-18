package server

import (
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
	pscpu "github.com/shirou/gopsutil/v3/cpu"
	psdisk "github.com/shirou/gopsutil/v3/disk"
	psmem "github.com/shirou/gopsutil/v3/mem"
	psnet "github.com/shirou/gopsutil/v3/net"

	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
)

type configuredAccountInfo struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Type    string `json:"type"`
}

func buildConfiguredAccounts(cfg *gcfg.Config) []configuredAccountInfo {
	if cfg == nil {
		return nil
	}
	var accounts []configuredAccountInfo
	for _, acc := range cfg.LogicalMain115Accounts() {
		accounts = append(accounts, configuredAccountInfo{
			Name:    acc.Name,
			Enabled: true,
			Type:    "cookie",
		})
	}
	for _, s := range cfg.ActiveStoragePlugins() {
		storageType := strings.ToLower(strings.TrimSpace(s.Type))
		if storageType == "" {
			storageType = "storage"
		}
		accounts = append(accounts, configuredAccountInfo{
			Name:    s.Name,
			Enabled: s.Enabled,
			Type:    storageType,
		})
	}
	return accounts
}

func getAccounts(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"accounts": buildConfiguredAccounts(cfg)})
}

func getStatus(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	strmMu.Lock()
	isStrmRunning := strmRunning
	strmMu.Unlock()

	c.JSON(http.StatusOK, gin.H{
		"caddy":           detectCaddyStatus(),
		"configured":      cfg.IsConfigured(),
		"warnings":        cfg.CollectWarnings(),
		"strm_running":    isStrmRunning,
		"host_configured": cfg.System.Host != "" && !strings.Contains(cfg.System.Host, "请填写"),
		"emby_configured": cfg.Emby.URL != "" && !strings.Contains(cfg.Emby.URL, "请填写") &&
			cfg.Emby.APIKey != "" && !strings.Contains(cfg.Emby.APIKey, "请填写"),
	})
}

func getScheduledTasks(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"tasks": listScheduledTasks()})
}

func runScheduledTask(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的任务 ID"})
		return
	}
	if !runScheduledTaskNow(cron.EntryID(id)) {
		c.JSON(http.StatusNotFound, gin.H{"error": "计划任务不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func detectCaddyStatus() string {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:2083", 800*time.Millisecond)
	if err != nil {
		return "stopped"
	}
	_ = conn.Close()
	return "running"
}

func getSystemHost(c *gin.Context) {
	requestHost := candidateRequestHost(c.Request)
	detectedHost := detectLocalHost()
	host := requestHost
	if host == "" {
		host = detectedHost
	}
	c.JSON(http.StatusOK, gin.H{
		"host":          host,
		"request_host":  requestHost,
		"detected_host": detectedHost,
	})
}

func candidateRequestHost(req *http.Request) string {
	if req == nil {
		return ""
	}
	host := strings.TrimSpace(req.Host)
	if host == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if isUsableHost(host) {
		return host
	}
	return ""
}

func detectLocalHost() string {
	if ip := firstInterfaceIPv4(); ip != "" {
		return ip
	}
	if ip := outboundIPv4(); ip != "" {
		return ip
	}
	return ""
}

func outboundIPv4() string {
	conn, err := net.DialTimeout("udp", "8.8.8.8:80", 800*time.Millisecond)
	if err != nil {
		return ""
	}
	defer conn.Close()
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || addr == nil {
		return ""
	}
	ip := addr.IP.To4()
	if ip == nil || !isUsableIP(ip) {
		return ""
	}
	return ip.String()
}

func firstInterfaceIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var fallbackIP string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip = ip.To4()
			if ip == nil || !isUsableIP(ip) {
				continue
			}
			if ip.IsPrivate() {
				return ip.String()
			}
			if fallbackIP == "" {
				fallbackIP = ip.String()
			}
		}
	}
	return fallbackIP
}

func isVirtualInterface(name string) bool {
	name = strings.ToLower(name)
	return name == "docker0" ||
		strings.HasPrefix(name, "bridge") ||
		strings.HasPrefix(name, "br-") ||
		strings.HasPrefix(name, "veth") ||
		strings.HasPrefix(name, "docker") ||
		strings.HasPrefix(name, "vbox") ||
		strings.HasPrefix(name, "vmnet") ||
		strings.HasPrefix(name, "tun") ||
		strings.HasPrefix(name, "tap") ||
		strings.HasPrefix(name, "utun") ||
		strings.HasPrefix(name, "llw") ||
		strings.HasPrefix(name, "awdl") ||
		strings.HasPrefix(name, "anpi")
}

func isUsableHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	if strings.Contains(host, ":") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return isUsableIP(ip)
	}
	return strings.Contains(host, ".")
}

func isUsableIP(ip net.IP) bool {
	return ip != nil &&
		!ip.IsLoopback() &&
		!ip.IsUnspecified() &&
		!ip.IsLinkLocalUnicast() &&
		!ip.IsMulticast()
}

func strmBasePath(cfg *gcfg.Config) string {
	var dirs []string
	for _, t := range cfg.Strm.Tasks {
		if t.Enabled && t.OutputDir != "" {
			dirs = append(dirs, t.OutputDir)
		}
	}
	if len(dirs) == 0 {
		return "/"
	}
	base := dirs[0]
	for _, d := range dirs[1:] {
		for len(base) > 0 && !strings.HasPrefix(d, base) {
			idx := strings.LastIndex(base, "/")
			if idx < 0 {
				return "/"
			}
			base = base[:idx]
		}
	}
	if base == "" {
		return "/"
	}
	return base
}

func diskPathOptions(cfg *gcfg.Config) []gin.H {
	if cfg == nil {
		return nil
	}
	seen := map[string]bool{}
	options := make([]gin.H, 0)
	add := func(kind, label, path string) {
		path = strings.TrimSpace(path)
		if path == "" || strings.Contains(path, "请填写") {
			return
		}
		clean := filepath.Clean(path)
		if seen[clean] {
			return
		}
		seen[clean] = true
		options = append(options, gin.H{
			"kind":  kind,
			"label": label,
			"path":  clean,
		})
	}
	for i, task := range cfg.Strm.Tasks {
		label := task.Name
		if label == "" {
			label = fmt.Sprintf("STRM 任务 #%d", i+1)
		}
		add("strm", label, task.OutputDir)
	}
	for i, task := range cfg.Upload.Tasks {
		label := task.Name
		if label == "" {
			label = fmt.Sprintf("文件监控 #%d", i+1)
		}
		add("upload", label, task.LocalPath)
	}
	return options
}

func getSystemStats(c *gin.Context) {
	cpuPercents, _ := pscpu.Percent(0, false)
	cpuUsage := 0.0
	if len(cpuPercents) > 0 {
		cpuUsage = cpuPercents[0]
	}
	cpuCores, _ := pscpu.Counts(true)

	memInfo, _ := psmem.VirtualMemory()
	var memTotal, memUsed, memAvailable uint64
	var memUsedPercent float64
	if memInfo != nil {
		memTotal = memInfo.Total
		memUsed = memInfo.Used
		memAvailable = memInfo.Available
		memUsedPercent = memInfo.UsedPercent
	}

	cfg, _ := gcfg.Load(configPath)
	diskPath := "/"
	if cfg != nil {
		diskPath = strmBasePath(cfg)
	}
	if requestedDiskPath := strings.TrimSpace(c.Query("disk_path")); requestedDiskPath != "" {
		diskPath = filepath.Clean(requestedDiskPath)
	}
	pathOptions := diskPathOptions(cfg)
	diskInfo, _ := psdisk.Usage(diskPath)
	var diskTotal, diskUsed, diskFree uint64
	var diskUsedPercent float64
	mountPoint := diskPath
	if diskInfo != nil {
		diskTotal = diskInfo.Total
		diskUsed = diskInfo.Used
		diskFree = diskInfo.Free
		diskUsedPercent = diskInfo.UsedPercent
		mountPoint = diskInfo.Path
	}

	netCounters, _ := psnet.IOCounters(false)
	var netBytesSent, netBytesRecv uint64
	if len(netCounters) > 0 {
		netBytesSent = netCounters[0].BytesSent
		netBytesRecv = netCounters[0].BytesRecv
	}
	netInterfaceCounters, _ := psnet.IOCounters(true)
	netInterfaces := make([]gin.H, 0, len(netInterfaceCounters))
	for _, counter := range netInterfaceCounters {
		if counter.Name == "" {
			continue
		}
		netInterfaces = append(netInterfaces, gin.H{
			"name":       counter.Name,
			"bytes_sent": counter.BytesSent,
			"bytes_recv": counter.BytesRecv,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"cpu": gin.H{
			"usage": cpuUsage,
			"cores": cpuCores,
		},
		"mem": gin.H{
			"total":        memTotal,
			"used":         memUsed,
			"used_percent": memUsedPercent,
			"available":    memAvailable,
		},
		"disk": gin.H{
			"total":        diskTotal,
			"used":         diskUsed,
			"used_percent": diskUsedPercent,
			"free":         diskFree,
			"mount_point":  mountPoint,
			"paths":        pathOptions,
		},
		"network": gin.H{
			"bytes_sent": netBytesSent,
			"bytes_recv": netBytesRecv,
			"interfaces": netInterfaces,
		},
	})
}

func getEmbyStats(c *gin.Context) {
	cfg, err := gcfg.Load(configPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if strings.TrimSpace(cfg.Emby.URL) == "" || strings.TrimSpace(cfg.Emby.APIKey) == "" {
		c.JSON(http.StatusOK, gin.H{
			"available":        false,
			"movies":           0,
			"series":           0,
			"users":            0,
			"seven_days_added": 0,
		})
		return
	}

	// 远端统计（movies/series/users/available）走 45 秒的进程内缓存，Emby 慢或不可达时
	// 不会每次都阻塞总览接口；seven_days_added 依赖本地库，仍然实时计算。
	remote := loadEmbyStatsRemote(strings.TrimRight(cfg.Emby.URL, "/"), cfg.Emby.APIKey)

	var sevenDaysAdded int64
	if store != nil && store.DB != nil && store.EmbyShadowEpisodes != nil {
		now := time.Now()
		if count, err := store.EmbyShadowEpisodes.CountCreatedBetween(store.DB, now.Add(-7*24*time.Hour), now); err == nil {
			sevenDaysAdded = count
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"available":        remote.available,
		"movies":           remote.movies,
		"series":           remote.series,
		"users":            remote.users,
		"seven_days_added": sevenDaysAdded,
	})
}
