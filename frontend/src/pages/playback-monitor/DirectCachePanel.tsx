import { useCallback, useEffect, useMemo, useState } from "react"
import { Clock, Flame, HardDrive, RefreshCw, Search, Server, Trash2, Zap } from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { apiFetch } from "@/lib/utils"
import { useToast } from "@/lib/toast"
import { useServerEvent } from "@/lib/sse"
import { getErrorMessage } from "@/lib/config"

interface DirectCacheItem {
  key: string
  file_name: string
  source: string
  pick_code?: string
  user_agent?: string
  driver_name: string
  driver_type: string
  account_name: string
  cdn_host?: string
  created_at: string
  expires_at: string
  ttl_remaining_sec: number
  endpoint?: string
}

interface DirectCacheResponse {
  available: boolean
  reachable_endpoints: number
  total_endpoints: number
  count: number
  items: DirectCacheItem[]
  cache_ttl: number
  playback_preheat: boolean
  detail_preheat_enabled: boolean
  detail_preheat_delay_ms: number
}

function formatTTL(sec: number): string {
  if (sec <= 0) return "已过期"
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  if (h > 0) return `${h}h ${m}m`
  if (m > 0) return `${m}m ${s}s`
  return `${s}s`
}

function formatClock(iso?: string): string {
  if (!iso) return "-"
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return "-"
  return d.toLocaleTimeString("zh-CN", { hour12: false })
}

export default function DirectCachePanel() {
  const { toast } = useToast()
  const [data, setData] = useState<DirectCacheResponse | null>(null)
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [query, setQuery] = useState("")
  const [deletingKey, setDeletingKey] = useState<string | null>(null)
  const [clearingAll, setClearingAll] = useState(false)
  const [nowMs, setNowMs] = useState(() => Date.now())

  const loadCache = useCallback(async (silent = false) => {
    if (!silent) setRefreshing(true)
    try {
      const res = await apiFetch("/api/playback/direct-cache")
      const body = await res.json().catch(() => null)
      if (!res.ok || !body) {
        throw new Error(body?.error || "获取活跃直链缓存失败")
      }
      setData(body as DirectCacheResponse)
      setNowMs(Date.now())
    } catch (err) {
      if (!silent) {
        toast({ text: getErrorMessage(err, "获取活跃直链缓存失败"), variant: "error" })
      }
    } finally {
      setLoading(false)
      setRefreshing(false)
    }
  }, [toast])

  useEffect(() => {
    loadCache(true)
  }, [loadCache])

  useServerEvent(["playback"], () => {
    loadCache(true)
  })

  // 本地 1s 刷新剩余 TTL 倒计时，无需请求后端
  useEffect(() => {
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])

  const filteredItems = useMemo(() => {
    const list = data?.items ?? []
    const q = query.trim().toLowerCase()
    if (!q) return list
    return list.filter(item =>
      (item.file_name || "").toLowerCase().includes(q) ||
      (item.pick_code || "").toLowerCase().includes(q) ||
      (item.source || "").toLowerCase().includes(q) ||
      (item.account_name || "").toLowerCase().includes(q) ||
      (item.driver_name || "").toLowerCase().includes(q) ||
      (item.cdn_host || "").toLowerCase().includes(q) ||
      (item.user_agent || "").toLowerCase().includes(q),
    )
  }, [data, query])

  const liveItems = useMemo(() => {
    return filteredItems.map(item => {
      const expMs = new Date(item.expires_at).getTime()
      const remaining = Number.isNaN(expMs)
        ? item.ttl_remaining_sec
        : Math.max(0, Math.floor((expMs - nowMs) / 1000))
      return { ...item, liveRemainingSec: remaining }
    })
  }, [filteredItems, nowMs])

  const expiringSoonCount = useMemo(
    () => liveItems.filter(it => it.liveRemainingSec > 0 && it.liveRemainingSec <= 60).length,
    [liveItems],
  )

  const handleDeleteOne = async (key: string) => {
    setDeletingKey(key)
    try {
      const res = await apiFetch(`/api/playback/direct-cache?key=${encodeURIComponent(key)}`, {
        method: "DELETE",
      })
      const body = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(body?.error || "删除直链缓存失败")
      toast({ text: "已失效该条直链缓存", variant: "success" })
      await loadCache(true)
    } catch (err) {
      toast({ text: getErrorMessage(err, "删除直链缓存失败"), variant: "error" })
    } finally {
      setDeletingKey(null)
    }
  }

  const handleClearAll = async () => {
    setClearingAll(true)
    try {
      const res = await apiFetch("/api/playback/direct-cache", { method: "DELETE" })
      const body = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(body?.error || "清空直链缓存失败")
      toast({ text: `已清空全部活跃直链缓存（移除 ${body?.removed ?? 0} 条）`, variant: "success" })
      await loadCache(true)
    } catch (err) {
      toast({ text: getErrorMessage(err, "清空直链缓存失败"), variant: "error" })
    } finally {
      setClearingAll(false)
    }
  }

  return (
    <div className="space-y-4">
      {/* 紧凑单行网关与缓存状态条 */}
      <div className="flex flex-wrap items-center gap-2">
        <span className="inline-flex items-center gap-1.5 rounded-full border border-border/70 bg-card px-3 py-1.5 text-xs text-muted-foreground">
          <Zap className="h-3.5 w-3.5 text-primary" />
          活跃缓存
          <strong className="font-semibold text-foreground tabular-nums">{data?.count ?? 0}</strong>
          {expiringSoonCount > 0 && (
            <span className="text-[11px] text-warning">· {expiringSoonCount} 即将过期</span>
          )}
        </span>
        <span className="inline-flex items-center gap-1.5 rounded-full border border-border/70 bg-card px-3 py-1.5 text-xs text-muted-foreground">
          <Server className="h-3.5 w-3.5 text-emerald-500" />
          302 网关
          <strong className="font-semibold text-foreground tabular-nums">
            {data?.reachable_endpoints ?? 0}/{data?.total_endpoints ?? 1}
          </strong>
          <span className={`h-1.5 w-1.5 rounded-full ${data?.available ? "bg-success" : "bg-muted-foreground/50"}`} />
        </span>
        <span className="inline-flex items-center gap-1.5 rounded-full border border-border/70 bg-card px-3 py-1.5 text-xs text-muted-foreground">
          <Flame className="h-3.5 w-3.5 text-amber-500" />
          详情页预热
          <strong className="font-medium text-foreground">
            {data?.detail_preheat_enabled ? `开 (${data.detail_preheat_delay_ms}ms)` : "关"}
          </strong>
        </span>
        <span className="inline-flex items-center gap-1.5 rounded-full border border-border/70 bg-card px-3 py-1.5 text-xs text-muted-foreground">
          <Clock className="h-3.5 w-3.5 text-sky-500" />
          默认 TTL
          <strong className="font-semibold text-foreground tabular-nums">{data?.cache_ttl ?? 300}s</strong>
        </span>
      </div>

      {/* 检索与操作栏 + 列表统一容器 */}
      <div className="overflow-hidden rounded-[18px] border border-border bg-card shadow-[var(--hg-shadow-card)]">
        <div className="flex flex-wrap items-center justify-between gap-2.5 border-b border-border/70 px-3.5 py-3 sm:px-4">
          <div className="relative min-w-[200px] flex-1 max-w-md">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={query}
              onChange={e => setQuery(e.target.value)}
              placeholder="搜索片名、PickCode、账号、CDN 或客户端..."
              className="h-9 pl-8 text-xs"
            />
          </div>
          <div className="flex items-center gap-2">
            <Button
              variant="outline"
              size="sm"
              onClick={() => loadCache(false)}
              disabled={refreshing}
            >
              <RefreshCw className={`h-3.5 w-3.5 ${refreshing ? "animate-spin" : ""}`} />
              刷新
            </Button>
            <Button
              variant="outline"
              size="sm"
              className="border-destructive/30 text-destructive hover:bg-destructive/10"
              onClick={handleClearAll}
              disabled={clearingAll || (data?.count ?? 0) === 0}
            >
              <Trash2 className="h-3.5 w-3.5" />
              清空全部
            </Button>
          </div>
        </div>

        {/* 活跃缓存列表 */}
        {loading ? (
          <div className="h-44 animate-pulse bg-muted/30" />
        ) : !data?.available ? (
          <EmptyState
            icon={<Server className="h-5 w-5" />}
            title="302 播放网关暂不可达"
            description="请确认 Caddy redir302 服务已启动（默认监听 127.0.0.1:2083）。"
            className="border-0"
          />
        ) : liveItems.length === 0 ? (
          <EmptyState
            icon={<HardDrive className="h-5 w-5" />}
            title={query.trim() ? "未找到匹配的直链缓存" : "当前暂无活跃 302 直链缓存"}
            description={query.trim() ? "尝试更换搜索关键字。" : "浏览 Emby 详情页预热或起播 115 影片时，直链会实时显示于此。"}
            className="border-0"
          />
        ) : (
          <div className="divide-y divide-border/70">
            {liveItems.map(item => {
              const expiringSoon = item.liveRemainingSec <= 60
              return (
                <div
                  key={item.key}
                  className="flex flex-col gap-2.5 px-4 py-3 transition-colors hover:bg-[var(--color-surface-hover)] sm:flex-row sm:items-center sm:justify-between"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="max-w-full break-all line-clamp-2 sm:truncate text-[13.5px] font-medium text-foreground">
                        {item.file_name || item.source || item.key}
                      </span>
                      <Badge variant={expiringSoon ? "warning" : "success"} className="tabular-nums text-[11px]">
                        TTL {formatTTL(item.liveRemainingSec)}
                      </Badge>
                      {item.account_name && (
                        <Badge variant="default" className="text-[11px]">
                          {item.account_name}
                        </Badge>
                      )}
                      {item.driver_type && (
                        <Badge variant="outline" className="text-[11px]">
                          {item.driver_type}
                        </Badge>
                      )}
                    </div>
                    <div className="flex flex-wrap items-center gap-x-3.5 gap-y-0.5 font-mono text-[11px] text-muted-foreground">
                      {item.pick_code ? (
                        <span className="max-w-full truncate">pickcode: {item.pick_code}</span>
                      ) : (
                        <span className="max-w-full sm:max-w-md truncate">{item.source}</span>
                      )}
                      {item.cdn_host && <span className="max-w-full truncate">CDN: {item.cdn_host}</span>}
                      {item.user_agent && <span className="max-w-full sm:max-w-[200px] truncate">UA: {item.user_agent}</span>}
                      <span>生成 {formatClock(item.created_at)}</span>
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center justify-end">
                    <Button
                      variant="ghost"
                      size="xs"
                      className="text-muted-foreground hover:text-destructive"
                      onClick={() => handleDeleteOne(item.key)}
                      disabled={deletingKey === item.key}
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                      失效
                    </Button>
                  </div>
                </div>
              )
            })}
          </div>
        )}
      </div>
    </div>
  )
}
