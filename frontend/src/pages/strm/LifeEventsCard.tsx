import { useCallback, useEffect, useState } from "react"
import { Activity, RefreshCw, RotateCcw, ShieldCheck } from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { apiFetch } from "@/lib/utils"
import { useToast } from "@/lib/toast"
import { useServerEvent } from "@/lib/sse"
import { type ConfigData, getErrorMessage } from "@/lib/config"

interface LifeEventAccountState {
  account_key: string
  binding_generation: number
  cursor: string
  init_mode: string
  last_poll_at?: string
  last_event_at?: string
  last_error?: string
  consecutive_failures: number
  events_processed_total: number
}

interface LifeEventsStatusResponse {
  enabled: boolean
  running: boolean
  poll_interval_seconds: number
  error_backoff_seconds: number
  init_mode: string
  binding_generation_high_water: number
  accounts: LifeEventAccountState[]
}

function formatTime(iso?: string): string {
  if (!iso) return "尚未轮询"
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return "-"
  return d.toLocaleString("zh-CN", { hour12: false })
}

export default function LifeEventsCard({
  config,
  onUpdateLifeEvents,
}: {
  config: ConfigData
  onUpdateLifeEvents: (patch: Partial<ConfigData["strm"]["life_events"]>) => void
}) {
  const { toast } = useToast()
  const [status, setStatus] = useState<LifeEventsStatusResponse | null>(null)
  const [pollingNow, setPollingNow] = useState(false)
  const [resettingAccount, setResettingAccount] = useState<string | null>(null)

  const loadStatus = useCallback(async () => {
    try {
      const res = await apiFetch("/api/strm/life-events/status")
      if (!res.ok) return
      const body = await res.json().catch(() => null)
      if (body) setStatus(body as LifeEventsStatusResponse)
    } catch {
      // 忽略静默刷新失败
    }
  }, [])

  useEffect(() => {
    loadStatus()
  }, [loadStatus, config.strm.life_events.enabled])

  useServerEvent(["strm"], () => {
    loadStatus()
  })

  const handlePollNow = async () => {
    setPollingNow(true)
    try {
      const res = await apiFetch("/api/strm/life-events/poll", { method: "POST" })
      const body = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(body?.error || "执行生活事件轮询失败")
      toast({ text: body?.message || "生活事件轮询完成", variant: "success" })
      await loadStatus()
    } catch (err) {
      toast({ text: getErrorMessage(err, "执行生活事件轮询失败"), variant: "error" })
    } finally {
      setPollingNow(false)
    }
  }

  const handleResetCursor = async (accountKey = "") => {
    setResettingAccount(accountKey || "__all__")
    try {
      const res = await apiFetch("/api/strm/life-events/reset", {
        method: "POST",
        body: JSON.stringify({ account_key: accountKey }),
      })
      const body = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(body?.error || "重置游标失败")
      toast({ text: body?.message || "已重置生活事件游标", variant: "success" })
      await loadStatus()
    } catch (err) {
      toast({ text: getErrorMessage(err, "重置游标失败"), variant: "error" })
    } finally {
      setResettingAccount(null)
    }
  }

  const lifeCfg = config.strm.life_events
  const accounts = status?.accounts ?? []

  return (
    <div className="glass-surface space-y-4 rounded-2xl border border-border/65 p-4">
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1 space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <Activity className="h-4 w-4 shrink-0 text-primary" />
            <h2 className="text-[14.5px] font-semibold text-foreground">115 生活事件增量同步与代际防串号</h2>
            <Badge variant={status?.running ? "success" : "default"} className="text-[11px]">
              {status?.running ? "轮询运行中" : lifeCfg.enabled ? "已开启" : "未开启"}
            </Badge>
            <Badge variant="outline" className="gap-1 font-mono text-[11px]">
              <ShieldCheck className="h-3 w-3 text-emerald-500" />
              Gen #{status?.binding_generation_high_water ?? 1}
            </Badge>
          </div>
          <p className="text-xs text-muted-foreground">
            监听 115 文件新增/移动/重命名/删除游标并幂等去重，大幅降低全树扫描 QPS；换绑 115 账号或变更根目录时自动推进代际号并隔离旧缓存。
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-2 pt-0.5">
          <Switch
            checked={lifeCfg.enabled}
            onCheckedChange={v => onUpdateLifeEvents({ enabled: v })}
          />
        </div>
      </div>

      <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
        <div className="flex items-center justify-between gap-2 rounded-xl border border-border/60 bg-secondary/25 px-3 py-2">
          <div className="min-w-0 flex-1">
            <div className="text-xs font-medium text-foreground">空闲轮询间隔（秒）</div>
            <div className="text-[11px] text-muted-foreground">最低 5 秒，默认 15 秒</div>
          </div>
          <Input
            type="number"
            min={5}
            max={3600}
            className="h-9 w-24 shrink-0 px-2 py-1 text-right font-mono text-xs"
            value={lifeCfg.poll_interval_seconds}
            onChange={e => {
              const raw = Number(e.target.value)
              const clamped = Number.isFinite(raw) ? Math.min(3600, Math.max(5, Math.round(raw))) : 15
              onUpdateLifeEvents({ poll_interval_seconds: clamped })
            }}
          />
        </div>

        <div className="flex items-center justify-between gap-2 rounded-xl border border-border/60 bg-secondary/25 px-3 py-2">
          <div className="min-w-0 flex-1">
            <div className="text-xs font-medium text-foreground">异常退避（秒）</div>
            <div className="text-[11px] text-muted-foreground">接口异常后退避时长</div>
          </div>
          <Input
            type="number"
            min={10}
            max={3600}
            className="h-9 w-24 shrink-0 px-2 py-1 text-right font-mono text-xs"
            value={lifeCfg.error_backoff_seconds}
            onChange={e => {
              const raw = Number(e.target.value)
              const clamped = Number.isFinite(raw) ? Math.min(3600, Math.max(10, Math.round(raw))) : 30
              onUpdateLifeEvents({ error_backoff_seconds: clamped })
            }}
          />
        </div>

        <div className="flex flex-wrap items-center justify-end gap-2 rounded-xl border border-border/60 bg-secondary/25 px-3 py-2">
          <Button variant="outline" size="xs" onClick={handlePollNow} disabled={pollingNow}>
            <RefreshCw className={`h-3.5 w-3.5 ${pollingNow ? "animate-spin" : ""}`} />
            立即轮询
          </Button>
          <Button
            variant="ghost"
            size="xs"
            onClick={() => handleResetCursor("")}
            disabled={resettingAccount !== null || accounts.length === 0}
          >
            <RotateCcw className="h-3.5 w-3.5" />
            重置游标
          </Button>
        </div>
      </div>

      {accounts.length > 0 && (
        <div className="divide-y divide-border/50 overflow-hidden rounded-xl border border-border/60 bg-background/40">
          {accounts.map(acc => (
            <div key={acc.account_key} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5 text-xs">
              <div className="min-w-0 flex-1 space-y-0.5">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium text-foreground break-all">{acc.account_key}</span>
                  <Badge variant="outline" className="font-mono text-[10.5px]">
                    Gen #{acc.binding_generation}
                  </Badge>
                  <Badge variant="default" className="max-w-full truncate font-mono text-[10.5px]">
                    游标 {acc.cursor || "待初始化"}
                  </Badge>
                  <span className="text-[11px] text-muted-foreground">
                    累计消费 {acc.events_processed_total} 条
                  </span>
                </div>
                <div className="text-[11px] text-muted-foreground">
                  <span>上次轮询：{formatTime(acc.last_poll_at)}</span>
                  {acc.last_error ? (
                    <div className="mt-0.5 break-all text-destructive">异常（连续 {acc.consecutive_failures} 次）：{acc.last_error}</div>
                  ) : null}
                </div>
              </div>
              <Button
                variant="ghost"
                size="xs"
                className="shrink-0"
                onClick={() => handleResetCursor(acc.account_key)}
                disabled={resettingAccount === acc.account_key}
              >
                <RotateCcw className="h-3 w-3" />
                重置
              </Button>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}
