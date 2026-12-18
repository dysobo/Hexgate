package server

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Qoo-330ml/Hexgate/internal/dualdriver"
	"github.com/Qoo-330ml/Hexgate/internal/gcfg"
	"github.com/Qoo-330ml/Hexgate/internal/hexlog"
)

type scheduledTaskMeta struct {
	Name  string
	Order int
}

type scheduledTaskView struct {
	ID     int       `json:"id"`
	Name   string    `json:"name"`
	NextAt time.Time `json:"next_at"`
	Order  int       `json:"-"`
}

func initCronScheduler() {
	cronScheduler = cron.New(cron.WithSeconds())
	cronScheduler.Start()
	reloadCronScheduler()
}

func resetScheduledTaskMeta() {
	cronSchedulerMetaMu.Lock()
	cronSchedulerMeta = make(map[cron.EntryID]scheduledTaskMeta)
	cronSchedulerMetaMu.Unlock()
}

func rememberScheduledTask(id cron.EntryID, name string) {
	cronSchedulerMetaMu.Lock()
	defer cronSchedulerMetaMu.Unlock()
	if cronSchedulerMeta == nil {
		cronSchedulerMeta = make(map[cron.EntryID]scheduledTaskMeta)
	}
	cronSchedulerMeta[id] = scheduledTaskMeta{Name: name, Order: len(cronSchedulerMeta)}
}

func listScheduledTasks() []scheduledTaskView {
	if cronScheduler == nil {
		return nil
	}
	entries := cronScheduler.Entries()

	cronSchedulerMetaMu.Lock()
	metas := make(map[cron.EntryID]scheduledTaskMeta, len(cronSchedulerMeta))
	for id, meta := range cronSchedulerMeta {
		metas[id] = meta
	}
	cronSchedulerMetaMu.Unlock()

	tasks := make([]scheduledTaskView, 0, len(entries))
	for _, entry := range entries {
		meta, ok := metas[entry.ID]
		if !ok || entry.Next.IsZero() {
			continue
		}
		tasks = append(tasks, scheduledTaskView{
			ID:     int(entry.ID),
			Name:   meta.Name,
			NextAt: entry.Next,
			Order:  meta.Order,
		})
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		if tasks[i].NextAt.Equal(tasks[j].NextAt) {
			return tasks[i].Order < tasks[j].Order
		}
		return tasks[i].NextAt.Before(tasks[j].NextAt)
	})
	return tasks
}

func runScheduledTaskNow(id cron.EntryID) bool {
	if cronScheduler == nil {
		return false
	}
	entry := cronScheduler.Entry(id)
	if !entry.Valid() || entry.WrappedJob == nil {
		return false
	}
	go entry.WrappedJob.Run()
	return true
}

var cronSchedulerReloadMu sync.Mutex

func reloadCronScheduler() {
	cronSchedulerReloadMu.Lock()
	defer cronSchedulerReloadMu.Unlock()

	if cronScheduler == nil {
		return
	}

	for _, entry := range cronScheduler.Entries() {
		cronScheduler.Remove(entry.ID)
	}
	resetScheduledTaskMeta()

	cfg, err := gcfg.Load(configPath)
	if err != nil {
		logger.Warnf("加载配置失败，无法设置定时任务: %v", err)
		return
	}

	for i, task := range cfg.Strm.Tasks {
		if !task.Enabled || !task.Schedule || task.CronExpr == "" {
			continue
		}

		taskIndex := i
		taskName := task.Name
		taskLabel := formatLogTaskLabel(taskIndex, taskName)
		cronExpr := task.CronExpr

		if len(strings.Fields(cronExpr)) == 5 {
			cronExpr = "0 " + cronExpr
		}

		id, err := cronScheduler.AddFunc(cronExpr, func() {
			cronCfg, cronErr := gcfg.Load(configPath)
			if cronErr != nil {
				hexlog.New("error", "strm", "cron.strm_config_failed").
					Narrative("定时触发 STRM 任务 %s 时加载配置失败", taskLabel).
					Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
					Error(cronErr).
					Emit(store)
				return
			}
			if missing := cronCfg.CheckStrmReady(); len(missing) > 0 {
				hexlog.New("warn", "strm", "cron.strm_skipped").
					Narrative("已跳过定时 STRM 任务 %s（系统设置尚未完成：%s）", taskLabel, strings.Join(missing, "；")).
					Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
					Emit(store)
				return
			}

			strmMu.Lock()
			if strmRunning {
				strmMu.Unlock()
				hexlog.New("warn", "strm", "cron.strm_skipped").
					Narrative("已跳过定时 STRM 任务 %s（当前已有其他 STRM 任务正在执行）", taskLabel).
					Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
					Emit(store)
				return
			}
			ctx, cancel := context.WithCancel(context.Background())
			strmRunning = true
			strmTaskIdx = taskIndex
			strmCancel = cancel
			strmMu.Unlock()

			hexlog.New("info", "strm", "cron.strm_triggered").
				Narrative("已按计划自动触发 STRM 任务 %s", taskLabel).
				Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
				Emit(store)
			go runScheduledStrmGeneration(ctx, taskIndex)
		})

		if err != nil {
			hexlog.New("error", "strm", "cron.register_failed").
				Narrative("注册 STRM 定时任务 %s 失败（计划表达式：%s）", taskLabel, task.CronExpr).
				Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", task.CronExpr)).
				Error(err).
				Emit(store)
			continue
		}

		logger.Infof("已注册 STRM 定时任务 %s，计划 %s（调度 #%d）", taskLabel, cronExpr, id)
		name := strings.TrimSpace(task.Name)
		if name == "" {
			name = fmt.Sprintf("任务 #%d", i+1)
		}
		rememberScheduledTask(id, "STRM: "+name)
	}

	for i, task := range cfg.Organizer.Tasks {
		if !task.Enabled || !task.Schedule || task.CronExpr == "" {
			continue
		}

		taskIndex := i
		taskLabel := formatLogTaskLabel(taskIndex, task.Name)
		cronExpr := task.CronExpr
		if len(strings.Fields(cronExpr)) == 5 {
			cronExpr = "0 " + cronExpr
		}

		id, err := cronScheduler.AddFunc(cronExpr, func() {
			if orgService == nil {
				hexlog.New("error", "organizer", "cron.organizer_skipped").
					Narrative("已跳过定时识别整理任务 %s（整理服务尚未初始化）", taskLabel).
					Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
					Emit(store)
				return
			}
			hexlog.New("info", "organizer", "cron.organizer_triggered").
				Narrative("已按计划自动触发识别整理任务 %s", taskLabel).
				Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
				Emit(store)
			if err := orgService.RunTaskAsync(taskIndex); err != nil {
				hexlog.New("warn", "organizer", "cron.organizer_skipped").
					Narrative("定时识别整理任务 %s 未能启动：%v", taskLabel, err).
					Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", cronExpr)).
					Error(err).
					Emit(store)
			}
		})
		if err != nil {
			hexlog.New("error", "organizer", "cron.register_failed").
				Narrative("注册识别整理定时任务 %s 失败（计划表达式：%s）", taskLabel, task.CronExpr).
				Group("调度", hexlog.F("任务", taskLabel), hexlog.Mono("Cron", task.CronExpr)).
				Error(err).
				Emit(store)
			continue
		}
		logger.Infof("已注册识别整理定时任务 %s，计划 %s（调度 #%d）", taskLabel, cronExpr, id)
		name := strings.TrimSpace(task.Name)
		if name == "" {
			name = fmt.Sprintf("任务 #%d", i+1)
		}
		rememberScheduledTask(id, "识别整理: "+name)
	}

	if cfg.Cookies.SignInEnabled {
		signInCronExpr := "0 0 8 * * *"
		signInEntryID, signInErr := cronScheduler.AddFunc(signInCronExpr, func() {
			signInCfg, signInCfgErr := gcfg.Load(configPath)
			if signInCfgErr != nil {
				hexlog.New("error", "115", "115.signin_config_failed").
					Narrative("执行 115 定时自动签到时加载配置失败").
					Error(signInCfgErr).
					Emit(store)
				return
			}
			if !signInCfg.Cookies.SignInEnabled {
				return
			}
			activeCookies := signInCfg.ActiveAllCookies()
			activeCookies = unique115SignInCookiesByUserID(activeCookies)
			if len(activeCookies) == 0 {
				hexlog.New("warn", "115", "115.signin_skipped").
					Narrative("已跳过 115 自动签到（当前没有可用的 Cookie 账号）").
					Emit(store)
				return
			}
			for _, cookieEntry := range activeCookies {
				d, err := dualdriver.NewCookie115DualDriver(cookieEntry.Name, cookieEntry.Cookie, signInCfg.Cookies.QPS, "")
				if err != nil {
					hexlog.New("warn", "115", "115.signin_failed").
						Narrative("115 账号「%s」自动签到失败（初始化驱动出错）", cookieEntry.Name).
						Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("阶段", "初始化驱动")).
						Error(err).
						Emit(store)
					continue
				}
				result, err := d.SignIn(context.Background())
				if err != nil {
					hexlog.New("warn", "115", "115.signin_failed").
						Narrative("115 账号「%s」自动签到失败（签到接口请求异常）", cookieEntry.Name).
						Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("阶段", "请求签到接口")).
						Error(err).
						Emit(store)
					continue
				}
				if !result.Success {
					hexlog.New("warn", "115", "115.signin_failed").
						Narrative("115 账号「%s」自动签到未成功：%s", cookieEntry.Name, result.Msg).
						Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("返回信息", result.Msg)).
						Emit(store)
					continue
				}
				hexlog.New("success", "115", "115.signin_ok").
					Narrative("115 账号「%s」自动签到成功：%s", cookieEntry.Name, result.Msg).
					Group("账号", hexlog.F("名称", cookieEntry.Name), hexlog.F("签到回执", result.Msg)).
					Emit(store)
			}
		})
		if signInErr != nil {
			hexlog.New("error", "115", "cron.register_failed").
				Narrative("注册 115 自动签到定时任务失败").
				Group("调度", hexlog.Mono("Cron", signInCronExpr)).
				Error(signInErr).
				Emit(store)
		} else {
			logger.Infof("已注册 115 自动签到定时任务，计划 %s（调度 #%d）", signInCronExpr, signInEntryID)
			rememberScheduledTask(signInEntryID, "115 自动签到")
		}
	}

	registerEmbyShadowSyncScheduler()
	registerDownloadCompleteOrganizerScheduler()
	registerPendingDeletionScheduler()
	registerPTCookieSyncScheduler(cfg)
}

func registerPendingDeletionScheduler() {
	if _, err := cronScheduler.AddFunc("0 15 * * * *", func() {
		cfg, cfgErr := gcfg.Load(configPath)
		if cfgErr != nil {
			return
		}
		onlySource := ""
		if !cfg.Emby.DelayedDeleteEnabled {
			onlySource = "subscription_upgrade"
		}
		_, _ = runDuePendingDeletionsFiltered(context.Background(), cfg, true, onlySource)
	}); err != nil {
		hexlog.New("error", "emby", "cron.register_failed").
			Narrative("注册延迟回收定时清理任务失败").
			Error(err).
			Emit(store)
	}
}

func registerEmbyShadowSyncScheduler() {
	if cfg, err := gcfg.Load(configPath); err == nil && strings.TrimSpace(cfg.Emby.URL) != "" && strings.TrimSpace(cfg.Emby.APIKey) != "" {
		id, err := cronScheduler.AddFunc("0 */30 * * * *", func() {
			go runEmbyShadowSync("定时", false)
		})
		if err != nil {
			hexlog.New("error", "emby", "cron.register_failed").
				Narrative("注册 Emby 影子库定时同步任务失败").
				Error(err).
				Emit(store)
		} else {
			logger.Infof("已注册 Emby 影子库定时同步任务，每 30 分钟一次（调度 #%d）", id)
			rememberScheduledTask(id, "Emby 影子库同步")
		}

		// 每日凌晨 04:20 自动执行一次全量对账，避开整点/半点增量任务撞锁，
		// 兜底补齐历史漏集并清理已从 Emby 删除的过期条目。
		fullID, fullErr := cronScheduler.AddFunc("0 20 4 * * *", func() {
			go runEmbyShadowSync("定时全量", true)
		})
		if fullErr != nil {
			hexlog.New("error", "emby", "cron.register_failed").
				Narrative("注册 Emby 影子库每日全量同步任务失败").
				Error(fullErr).
				Emit(store)
		} else {
			logger.Infof("已注册 Emby 影子库每日全量同步任务，每日 04:20 执行（调度 #%d）", fullID)
			rememberScheduledTask(fullID, "Emby 影子库全量同步")
		}
	}
}
