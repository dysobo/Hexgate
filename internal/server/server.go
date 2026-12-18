package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"

	"github.com/Qoo-330ml/Hexgate/internal/database"
	"github.com/Qoo-330ml/Hexgate/internal/embymonitor"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
	"github.com/Qoo-330ml/Hexgate/internal/iplocation"
	"github.com/Qoo-330ml/Hexgate/internal/organizer"
	"github.com/Qoo-330ml/Hexgate/internal/pluginhost"
	"github.com/Qoo-330ml/Hexgate/internal/upload"
)

type Options struct {
	Version    string
	BuildTime  string
	CommitHash string
}

var (
	configPathDefault  = "/data/config.yaml"
	configPath         = configPathDefault
	serverPort         = 2084
	jwtSecret          = generateRandomJWTSecret()
	logger             *zap.SugaredLogger
	store              *database.Store
	uploader           *upload.Uploader
	watcher            *upload.Watcher
	orgService         *organizer.Service
	locationService    *iplocation.Service
	embySessionMonitor *embymonitor.Monitor
	config             *gcfg.Config

	strmMu      sync.Mutex
	strmRunning bool
	strmTaskIdx int
	strmCancel  context.CancelFunc

	cronScheduler       *cron.Cron
	cronSchedulerMetaMu sync.Mutex
	cronSchedulerMeta   map[cron.EntryID]scheduledTaskMeta
)

func Run(opts Options) {
	rawLogger, cleanupLogger, err := newServerLogger(serverLoggerOptionsFromEnv())
	if err != nil {
		// 日志文件不可写时退回纯标准输出，不阻塞服务启动
		fallbackOpts := serverLoggerOptionsFromEnv()
		fallbackOpts.FilePath = ""
		rawLogger, cleanupLogger, _ = newServerLogger(fallbackOpts)
		if rawLogger != nil {
			rawLogger.Sugar().Warnf("初始化日志文件失败，已退回标准输出: %v", err)
		}
	}
	if rawLogger == nil {
		rawLogger = zap.NewExample()
		cleanupLogger = func() { _ = rawLogger.Sync() }
	}
	logger = rawLogger.Sugar()
	defer cleanupLogger()

	logger.Infof("Hexgate v%s (build: %s, commit: %s)", opts.Version, opts.BuildTime, opts.CommitHash)

	if p := firstNonEmptyEnv("CONFIG_PATH", "HEXGATE_CONFIG", "CADDY_CONFIG"); p != "" {
		configPath = p
	}
	if p := os.Getenv("SERVER_PORT"); p != "" {
		if v, err := strconv.Atoi(p); err == nil {
			serverPort = v
		}
	}
	jwtSecret = loadOrCreateJWTSecret(configPath, logger)

	config, err = gcfg.Load(configPath)
	if err != nil {
		logger.Fatalf("加载配置失败: %v", err)
	}

	store, err = database.InitStore(database.Config{
		DBPath: filepath.Join(filepath.Dir(configPath), "hexgate.db"),
	}, logger)
	if err != nil {
		logger.Fatalf("初始化数据库失败: %v", err)
	}
	defer store.Close()
	initNotificationHook()
	reconcile115BindingGenerations(config)
	syncAllCustomAdaptersToDisk()
	locationService = iplocation.NewService(config.IPLocation, store)

	cfgDir := filepath.Dir(configPath)
	pluginhost.Default().Configure(pluginhost.Options{
		RunDir:      filepath.Join(cfgDir, "run", "plugins"),
		StateDir:    filepath.Join(cfgDir, "plugins", "state"),
		SocketsFile: filepath.Join(cfgDir, "run", "plugin_sockets.json"),
		Logger:      logger.Infof,
	})
	if err := pluginhost.Default().StartAll(context.Background()); err != nil {
		logger.Warnf("启动外部网盘插件告警: %v", err)
	}
	defer pluginhost.Default().StopAll()

	if err := EnsureCaddyfile(CaddyfileOptions{
		ConfigPath: configPath,
	}); err != nil {
		logger.Warnf("启动时创建 Caddyfile 失败: %v", err)
	}

	uploader = upload.NewUploader(configPath, logger)
	uploader.SetStore(store)
	uploader.SetPostUploadHooks(
		func(ctx context.Context, taskIndex int, remotePaths []string) error {
			if len(remotePaths) > 0 {
				return runQueuedStrmTaskForPaths(ctx, taskIndex, remotePaths)
			}
			return runQueuedStrmTask(ctx, taskIndex)
		},
		func(ctx context.Context, driverName, remoteDir string) {
			cfg, err := gcfg.Load(configPath)
			if err != nil || orgService == nil {
				return
			}
			idx, task, fErr := findOrganizerTaskBySourcePathForDriver(cfg, remoteDir, driverName)
			if fErr != nil || idx < 0 || !task.Enabled {
				return
			}
			result, rErr := runQueuedOrganizerTask(ctx, idx, nil)
			if rErr == nil && task.AutoGenerateStrm && !task.DryRun && (len(result.StrmEntries) > 0 || len(result.StrmPaths) > 0) {
				runOrganizerAutoStrm(idx, result)
			}
		},
	)

	watcher = upload.NewWatcher(configPath, logger, uploader)
	if err := watcher.Start(); err != nil {
		logger.Warnf("文件监控启动失败: %v", err)
	}
	startEmbyStrmWatcher()
	go runEmbyShadowSync("启动", false)
	orgService = organizer.NewService(configPath, logger, store)
	orgService.SetAfterRunHook(runOrganizerAutoStrm)
	recoverMediaPipelineJobs()

	initCronScheduler()
	initStrmLifeEventSupport()
	startMediaSegmentBackfillWorker()
	reloadEmbySessionMonitor()
	startSubscriptionWorker()
	startHexPoolManager()
	go func() {
		time.Sleep(5 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		autoFillPTRSSForInstances(ctx, nil, false)
	}()

	go func() {
		for {
			time.Sleep(24 * time.Hour)
			if err := store.RunCleanup(); err != nil {
				logger.Warnf("清理过期数据失败: %v", err)
			}
		}
	}()

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	registerMiddleware(r)
	registerRoutes(r)

	addr := fmt.Sprintf(":%d", serverPort)
	hexlog.New("success", "system", "server.started").
		Narrative("Hexgate 管理服务已就绪并监听于 %s", addr).
		Group("服务", hexlog.Mono("监听地址", addr)).
		Emit(store)
	logger.Infof("管理服务器启动在 %s", addr)
	// 不设 WriteTimeout / ReadTimeout：存在流式下载、302 代理和大文件上传，整体超时会截断它们。
	// 只限制读请求头与空闲连接，防止慢速连接长期占用资源。
	srv := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	sigCtx, stopSig := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSig()
	go func() {
		<-sigCtx.Done()
		// Stop background workers before shutting down HTTP, plugin subprocesses, and SQLite.
		if watcher != nil {
			watcher.Stop()
		}
		if cronScheduler != nil {
			cronScheduler.Stop()
		}
		if embyStrmWatcher != nil {
			embyStrmWatcher.stop()
		}
		if embySessionMonitor != nil {
			embySessionMonitor.Stop()
		}
		stopSubscriptionWorker()
		stopHexPoolManager()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatalf("服务器启动失败: %v", err)
	}
}

func firstNonEmptyEnv(keys ...string) string {
	for _, key := range keys {
		if val := strings.TrimSpace(os.Getenv(key)); val != "" {
			return val
		}
	}
	return ""
}

func generateRandomJWTSecret() []byte {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Errorf("crypto/rand failed while generating JWT secret: %w", err))
	}
	return []byte(hex.EncodeToString(buf))
}

func loadOrCreateJWTSecret(cfgPath string, log *zap.SugaredLogger) []byte {
	if s := strings.TrimSpace(os.Getenv("JWT_SECRET")); s != "" {
		return []byte(s)
	}
	secretPath := filepath.Join(filepath.Dir(cfgPath), ".jwt_secret")
	if raw, err := os.ReadFile(secretPath); err == nil {
		if trimmed := strings.TrimSpace(string(raw)); len(trimmed) >= 32 {
			return []byte(trimmed)
		}
	}
	secret := generateRandomJWTSecret()
	if err := os.MkdirAll(filepath.Dir(secretPath), 0755); err == nil {
		if writeErr := os.WriteFile(secretPath, append(append([]byte{}, secret...), '\n'), 0600); writeErr != nil && log != nil {
			log.Warnf("持久化随机 JWT 密钥失败，将仅使用本次运行内存密钥: %v", writeErr)
		}
	}
	return secret
}
