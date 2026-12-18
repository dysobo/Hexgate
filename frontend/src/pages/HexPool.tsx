import { useCallback, useEffect, useRef, useState } from "react"
import { SegmentedControl } from "@/components/ui/segmented-control"
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  CloudDownload,
  Folder,
  History,
  KeyRound,
  Loader2,
  Lock,
  RefreshCw,
  Search,
  Settings,
  Share2,
  SlidersHorizontal,
  UserPlus,
  Wifi,
  WifiOff,
  X,
} from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { useToast } from "@/lib/toast"

type HexPoolTab = "search" | "shares" | "logs" | "config"

type HexPoolConfig = {
  enabled: boolean
  pool_url: string
  node_name: string
  node_id: string
  node_token: string
  approval_status: string
  callback_url: string
  callback_secret: string
  auto_sync_interval_min: number
  assist_enabled: boolean
  assist_max_qps: number
  assist_max_per_hour: number
  assist_max_per_day: number
  assist_max_concurrency: number
  receive_driver: string
  receive_dir: string
  auto_pipeline: boolean
}

type ShareScope = {
  task_index: number
  task_name: string
  task_enabled: boolean
  driver_name: string
  path: string
}

type HexPoolStatus = {
  enabled: boolean
  pool_url: string
  node_id: string
  node_name: string
  approval_status: string
  ws_connected: boolean
  ws_last_error?: string
  ws_connected_at?: string
  published_count: number
  pool_total_resources?: number
  pool_online_resources?: number
  today_assists: number
  assist_enabled: boolean
  assist_quota: {
    in_flight: number
    max_concurrency: number
    hourly_used: number
    hourly_limit: number
    hourly_remaining: number
    daily_used: number
    daily_limit: number
    daily_remaining: number
  }
  auto_sync_interval_min?: number
  share_scopes?: ShareScope[]
  sync_running?: boolean
  last_sync_at?: string
  last_sync_error?: string
  last_sync_summary?: {
    scanned: number
    local_enabled: number
    upserted: number
    skipped: number
    pruned: number
    removed_from_gateway: number
    truncated?: boolean
  }
}

type PoolResource = {
  sha1: string
  file_size: number
  file_name: string
  media_type?: string
  tmdb_id?: number
  tmdb_title?: string
  tmdb_year?: number
  season?: number
  episode?: number
  quality?: string
  source?: string
  video_codec?: string
  online_holders_count: number
  total_holders_count: number
  updated_at: number
}

type PublishedFile = {
  id: number
  driver_name: string
  sha1: string
  file_size: number
  file_name: string
  file_path: string
  media_type?: string
  tmdb_id?: number
  tmdb_title?: string
  season?: number
  episode?: number
  publish_origin?: string
  enabled: boolean
  published_at: string
}

type TransferLog = {
  id: number
  direction: "assist" | "receive"
  sha1: string
  file_name: string
  peer_node_id?: string
  status: string
  fallback_used?: string
  latency_ms: number
  error_message?: string
  created_at: string
}

type Account115 = {
  id: string
  name: string
  role: string
  uid?: string
  cookie_count?: number
  aliases?: string[]
}

function resolveAccount115Value(accounts: Account115[], rawValue: string | undefined): string {
  const trimmed = (rawValue || "").trim()
  if (!trimmed) return ""
  const lower = trimmed.toLowerCase()
  const exact = accounts.find(a => a.name.toLowerCase() === lower || a.id.toLowerCase() === lower)
  if (exact) return exact.name
  const aliased = accounts.find(a => a.aliases?.some(alias => alias.toLowerCase() === lower))
  if (aliased) return aliased.name
  return trimmed
}

const defaultConfig: HexPoolConfig = {
  enabled: false,
  pool_url: "",
  node_name: "",
  node_id: "",
  node_token: "",
  approval_status: "",
  callback_url: "",
  callback_secret: "",
  auto_sync_interval_min: 360,
  assist_enabled: true,
  assist_max_qps: 0.2,
  assist_max_per_hour: 60,
  assist_max_per_day: 300,
  assist_max_concurrency: 2,
  receive_driver: "",
  receive_dir: "/HexPool收件箱",
  auto_pipeline: false,
}

function formatBytes(bytes: number) {
  if (!bytes || bytes <= 0) return "0 B"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let i = 0
  let v = bytes
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(i === 0 ? 0 : 2)} ${units[i]}`
}

function formatTime(v?: string) {
  if (!v) return "-"
  const d = new Date(v)
  if (Number.isNaN(d.getTime())) return v
  return d.toLocaleString("zh-CN", { hour12: false })
}

export default function HexPoolPage({ defaultTab = "config" }: { defaultTab?: HexPoolTab } = {}) {
  const { toast } = useToast()
  const showToast = useCallback(
    (title: string, description?: string, variant: "info" | "success" | "error" = "info") => {
      toast({ text: description ? `${title}：${description}` : title, variant })
    },
    [toast]
  )

  const [tab, setTab] = useState<HexPoolTab>(defaultTab)
  const activeTab: HexPoolTab = tab
  const [status, setStatus] = useState<HexPoolStatus | null>(null)
  const [cfg, setCfg] = useState<HexPoolConfig>(defaultConfig)
  const [accounts115, setAccounts115] = useState<Account115[]>([])
  const [saving, setSaving] = useState(false)

  // Onboarding / settings UI states
  const [joinMethod, setJoinMethod] = useState<"invite" | "apply">("invite")
  const [showRejoin, setShowRejoin] = useState(false)
  const [showAdvanced, setShowAdvanced] = useState(false)
  const [applyNote, setApplyNote] = useState("")
  const [inviteCode, setInviteCode] = useState("")
  const [joining, setJoining] = useState(false)

  // On-demand search tab (never auto-lists the full pool)
  const [searchInput, setSearchInput] = useState("")
  const [lastSearchedQuery, setLastSearchedQuery] = useState("")
  const [onlineOnly, setOnlineOnly] = useState(true)
  const [hasSearched, setHasSearched] = useState(false)
  const [poolItems, setPoolItems] = useState<PoolResource[]>([])
  const [poolTotal, setPoolTotal] = useState(0)
  const [poolLoading, setPoolLoading] = useState(false)
  const [receivingSha, setReceivingSha] = useState<string | null>(null)
  const searchSeqRef = useRef(0)

  // Shares tab (file list collapsed by default, scope locked to 115 STRM tasks)
  const [showSharesList, setShowSharesList] = useState(false)
  const [sharesFilter, setSharesFilter] = useState("")
  const [shares, setShares] = useState<PublishedFile[]>([])
  const [sharesLoading, setSharesLoading] = useState(false)
  const [syncing, setSyncing] = useState(false)

  // Logs tab
  const [logs, setLogs] = useState<TransferLog[]>([])
  const [logFilter, setLogFilter] = useState<"" | "assist" | "receive">("")
  const [logsLoading, setLogsLoading] = useState(false)

  const isJoined = Boolean(status?.ws_connected || status?.approval_status === "approved" || (cfg.node_id && cfg.node_token))
  const shareScopes = Array.isArray(status?.share_scopes) ? status.share_scopes : []

  const loadStatus = useCallback(async (syncConfig = true) => {
    try {
      const res = await apiFetch("/api/hexpool/status")
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "加载状态失败")
      setStatus(data.status)
      if (syncConfig) {
        const merged: HexPoolConfig = {
          ...defaultConfig,
          ...(data.config || {}),
          auto_sync_interval_min: Number(data.config?.auto_sync_interval_min) > 0
            ? Number(data.config.auto_sync_interval_min)
            : Number(data.status?.auto_sync_interval_min) || 360,
        }
        setCfg(merged)
      }
    } catch (e) {
      showToast("加载 HexPool 状态失败", String(e), "error")
    }
  }, [showToast])

  const loadAccounts = useCallback(async () => {
    try {
      const res = await apiFetch("/api/files/roots")
      const data = await res.json()
      if (res.ok && Array.isArray(data.accounts_115)) {
        setAccounts115(data.accounts_115)
      }
    } catch {
      // ignore
    }
  }, [])

  const runSearch = useCallback(async (rawQuery?: string, nextOnlineOnly?: boolean) => {
    const keyword = (rawQuery ?? searchInput).trim()
    if (!keyword) {
      showToast("请输入搜索关键词", "支持片名、TMDB ID（如 tmdb:550）或 SHA1", "info")
      return
    }
    const useOnlineOnly = nextOnlineOnly ?? onlineOnly
    const seq = ++searchSeqRef.current
    setPoolLoading(true)
    setHasSearched(true)
    setLastSearchedQuery(keyword)
    try {
      const params = new URLSearchParams()
      const tmdbMatch = keyword.match(/^tmdb[:\s#]+(\d+)$/i)
      if (tmdbMatch) {
        params.set("tmdb_id", tmdbMatch[1])
      } else {
        params.set("q", keyword)
      }
      if (useOnlineOnly) params.set("online_only", "true")
      params.set("page_size", "40")
      const res = await apiFetch(`/api/hexpool/browse?${params.toString()}`)
      const data = await res.json()
      if (seq !== searchSeqRef.current) return
      if (!res.ok) throw new Error(data.error || "检索失败")
      setPoolItems(Array.isArray(data.items) ? data.items : [])
      setPoolTotal(Number(data.total || 0))
    } catch (e) {
      if (seq !== searchSeqRef.current) return
      showToast("搜索失败", String(e), "error")
    } finally {
      if (seq === searchSeqRef.current) setPoolLoading(false)
    }
  }, [onlineOnly, searchInput, showToast])

  const clearSearch = () => {
    searchSeqRef.current++
    setSearchInput("")
    setLastSearchedQuery("")
    setHasSearched(false)
    setPoolItems([])
    setPoolTotal(0)
    setPoolLoading(false)
  }

  const loadShares = useCallback(async (q = sharesFilter) => {
    setSharesLoading(true)
    try {
      const params = new URLSearchParams({ page_size: "100" })
      if (q.trim()) params.set("q", q.trim())
      const res = await apiFetch(`/api/hexpool/published?${params.toString()}`)
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "加载共享列表失败")
      setShares(Array.isArray(data.items) ? data.items : [])
    } catch (e) {
      showToast("加载共享列表失败", String(e), "error")
    } finally {
      setSharesLoading(false)
    }
  }, [sharesFilter, showToast])

  const loadLogs = useCallback(async () => {
    setLogsLoading(true)
    try {
      const q = logFilter ? `?direction=${logFilter}&limit=100` : "?limit=100"
      const res = await apiFetch(`/api/hexpool/logs${q}`)
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "加载记录失败")
      setLogs(Array.isArray(data.items) ? data.items : [])
    } catch (e) {
      showToast("加载传输记录失败", String(e), "error")
    } finally {
      setLogsLoading(false)
    }
  }, [logFilter, showToast])

  useEffect(() => {
    void loadStatus()
    void loadAccounts()
  }, [loadStatus, loadAccounts])

  useEffect(() => {
    if (tab === "logs") void loadLogs()
  }, [tab, loadLogs])

  useEffect(() => {
    if (tab === "shares" && showSharesList) {
      void loadShares()
    }
  }, [tab, showSharesList, loadShares])

  const handleSaveConfig = async (overrideCfg?: HexPoolConfig) => {
    setSaving(true)
    try {
      const payload = overrideCfg ?? cfg
      const res = await apiFetch("/api/hexpool/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存失败")
      setStatus(prev => ({
        ...data.status,
        pool_total_resources: data.status?.pool_total_resources ?? prev?.pool_total_resources,
        pool_online_resources: data.status?.pool_online_resources ?? prev?.pool_online_resources,
      }))
      showToast("设置已保存", undefined, "success")
    } catch (e) {
      showToast("保存设置失败", String(e), "error")
    } finally {
      setSaving(false)
    }
  }

  const handleApplyJoin = async () => {
    setJoining(true)
    try {
      const res = await apiFetch("/api/hexpool/apply", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          pool_url: cfg.pool_url,
          node_name: cfg.node_name,
          note: applyNote,
          callback_url: cfg.callback_url,
          callback_secret: cfg.callback_secret,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "提交申请失败")
      showToast("接入申请已提交", data.message || "等待管理员审批", "success")
      await loadStatus()
    } catch (e) {
      showToast("提交申请失败", String(e), "error")
    } finally {
      setJoining(false)
    }
  }

  const handleCheckApproval = async () => {
    setJoining(true)
    try {
      const res = await apiFetch("/api/hexpool/apply/status", { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "查询审批失败")
      showToast(
        data.activated ? "审批通过并已自动上线" : `当前状态：${data.status}`,
        data.message,
        data.activated ? "success" : "info"
      )
      if (data.activated) setShowRejoin(false)
      await loadStatus()
    } catch (e) {
      showToast("查询审批失败", String(e), "error")
    } finally {
      setJoining(false)
    }
  }

  const handleInviteRegister = async () => {
    setJoining(true)
    try {
      const res = await apiFetch("/api/hexpool/register", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          pool_url: cfg.pool_url,
          invite_code: inviteCode,
          node_name: cfg.node_name,
          callback_url: cfg.callback_url,
          callback_secret: cfg.callback_secret,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "注册失败")
      setInviteCode("")
      setShowRejoin(false)
      showToast("已加入 HexPool 网关", undefined, "success")
      await loadStatus()
    } catch (e) {
      showToast("加入网关失败", String(e), "error")
    } finally {
      setJoining(false)
    }
  }

  const handleSyncPublish = async () => {
    setSyncing(true)
    try {
      const saveRes = await apiFetch("/api/hexpool/config", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(cfg),
      })
      const saveData = await saveRes.json()
      if (!saveRes.ok) throw new Error(saveData.error || "保存同步设置失败")

      const res = await apiFetch("/api/hexpool/publish/sync", { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "同步失败")
      const pruned = Number(data.summary?.pruned ?? 0)
      showToast(
        "共享同步完成",
        `扫描 ${data.summary?.scanned ?? 0}，上报 ${data.summary?.upserted ?? 0}${pruned > 0 ? `，下架 ${pruned}` : ""}`,
        "success"
      )
      await loadStatus(false)
      if (showSharesList) await loadShares()
    } catch (e) {
      showToast("同步失败", String(e), "error")
    } finally {
      setSyncing(false)
    }
  }

  const handleReceiveOne = async (item: PoolResource) => {
    setReceivingSha(item.sha1)
    try {
      const res = await apiFetch("/api/hexpool/receive", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          sha1: item.sha1,
          file_name: item.file_name,
          file_size: item.file_size,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "秒传提交失败")
      showToast("已提交秒传", `${item.file_name}，可在「传输记录」查看结果`, "success")
    } catch (e) {
      showToast("秒传失败", String(e), "error")
    } finally {
      setReceivingSha(null)
    }
  }

  const tabs: { id: HexPoolTab; label: string; icon: typeof Search }[] = [
    { id: "config", label: "接入与设置", icon: Settings },
    { id: "search", label: "资源搜索", icon: Search },
    { id: "shares", label: "我的共享", icon: Share2 },
    { id: "logs", label: "传输记录", icon: History },
  ]

  const statusBadgeText = status?.ws_connected
    ? "已连接"
    : status?.approval_status === "pending"
      ? "待审批"
      : status?.enabled
        ? "未连接"
        : "未启用"

  const resolvedReceiveDriver = resolveAccount115Value(accounts115, cfg.receive_driver)
  const hasUnmatchedReceiveDriver =
    resolvedReceiveDriver !== "" && !accounts115.some(a => a.name === resolvedReceiveDriver)
  const showAccountPicker = accounts115.length > 1 || Boolean(cfg.receive_driver)

  return (
    <div className="space-y-4">
      {/* Compact Status & Refresh Strip */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <Badge variant={status?.ws_connected ? "success" : "default"} className="gap-1">
            {status?.ws_connected ? <Wifi className="h-3 w-3" /> : <WifiOff className="h-3 w-3" />}
            {statusBadgeText}
          </Badge>
          <span className="text-xs text-muted-foreground">
            圈内 115 互助秒传，支持在订阅聚合搜索中按需使用，或在公开渠道未命中时自动兜底
          </span>
        </div>
        <Button variant="outline" size="xs" onClick={() => void loadStatus(true)}>
          <RefreshCw className="h-3.5 w-3.5" />
          刷新状态
        </Button>
      </div>

      {/* Compact Overview Cards */}
      <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2">
        <Card>
          <CardContent className="p-5">
            <div className="text-xs font-medium text-muted-foreground">HexPool 总资源数</div>
            <div className="mt-1.5 text-2xl font-bold tracking-[-0.03em] tabular-nums">
              {typeof status?.pool_total_resources === "number"
                ? status.pool_total_resources.toLocaleString("zh-CN")
                : "-"}
            </div>
            <div className="mt-1 text-xs text-muted-foreground">
              {status?.enabled ? (
                <>
                  {typeof status?.pool_online_resources === "number"
                    ? `在线可秒传 ${status.pool_online_resources.toLocaleString("zh-CN")} · `
                    : ""}
                  本机已共享 {(status?.published_count ?? 0).toLocaleString("zh-CN")}
                </>
              ) : (
                "接入并启用网关后显示"
              )}
            </div>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="p-5">
            <div className="text-xs font-medium text-muted-foreground">今日协助 / 日配额</div>
            <div className="mt-1.5 text-2xl font-bold tracking-[-0.03em] tabular-nums">
              {status?.today_assists ?? 0} / {status?.assist_quota?.daily_limit ?? cfg.assist_max_per_day}
            </div>
            <div className="mt-1 text-xs text-muted-foreground">
              小时剩余 {status?.assist_quota?.hourly_remaining ?? cfg.assist_max_per_hour} · {status?.assist_enabled ? "协助已开启" : "协助已关闭"}
            </div>
          </CardContent>
        </Card>
      </div>

      {status?.ws_last_error && (
        <div className="rounded-xl border border-destructive/30 bg-destructive/8 px-4 py-3 text-[13px] text-destructive">
          网关连接异常：{status.ws_last_error}
        </div>
      )}

      {/* Tab Bar */}
      <SegmentedControl<HexPoolTab>
        value={activeTab}
        onChange={setTab}
        options={tabs.map(t => ({ value: t.id, label: t.label }))}
        className="w-fit max-w-full overflow-x-auto"
      />

      {/* Tab 1: On-Demand Resource Search */}
      {activeTab === "search" && (
        <Card>
          <CardContent className="p-4 space-y-4">
            <div className="flex flex-wrap items-center gap-2">
              <div className="relative w-full sm:flex-1 sm:min-w-[220px] sm:max-w-md">
                <Input
                  value={searchInput}
                  onChange={e => setSearchInput(e.target.value)}
                  onKeyDown={e => {
                    if (e.key === "Enter") void runSearch()
                  }}
                  placeholder="输入片名、TMDB ID 或 SHA1 搜索..."
                  className="pr-8"
                />
                {searchInput && (
                  <button
                    type="button"
                    onClick={clearSearch}
                    className="absolute right-2.5 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground"
                    title="清空搜索"
                  >
                    <X className="h-3.5 w-3.5" />
                  </button>
                )}
              </div>
              <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
                <Switch
                  checked={onlineOnly}
                  onCheckedChange={checked => {
                    setOnlineOnly(checked)
                    if (hasSearched && lastSearchedQuery) {
                      void runSearch(lastSearchedQuery, checked)
                    }
                  }}
                />
                仅在线
              </label>
              <Button size="sm" onClick={() => void runSearch()} disabled={poolLoading || !searchInput.trim() || !status?.enabled}>
                {poolLoading ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Search className="mr-1.5 h-3.5 w-3.5" />}
                搜索
              </Button>
              {hasSearched && (
                <span className="ml-auto text-xs text-muted-foreground">匹配 {poolTotal} 条</span>
              )}
            </div>

            {!status?.enabled ? (
              <div className="flex flex-col items-center justify-center gap-2 rounded-md border border-dashed border-border py-10 text-center text-xs text-muted-foreground">
                <WifiOff className="h-5 w-5 opacity-60" />
                <p>尚未接入 HexPool 网关</p>
                <Button size="sm" variant="outline" onClick={() => setTab("config")}>
                  前往设置接入
                </Button>
              </div>
            ) : !hasSearched ? (
              <div className="flex flex-col items-center justify-center gap-1.5 rounded-md border border-dashed border-border py-10 text-center text-xs text-muted-foreground">
                <Search className="h-5 w-5 opacity-50" />
                <p>默认不展示资源池列表，输入关键词后按需检索</p>
              </div>
            ) : poolLoading ? (
              <div className="flex items-center justify-center py-10 text-xs text-muted-foreground">
                <Loader2 className="mr-2 h-4 w-4 animate-spin" /> 搜索中...
              </div>
            ) : poolItems.length === 0 ? (
              <div className="rounded-md border border-dashed border-border py-10 text-center text-xs text-muted-foreground">
                未找到「{lastSearchedQuery}」相关资源{onlineOnly ? "，可尝试关闭「仅在线」后重试" : ""}
              </div>
            ) : (
              <>
                {/* 移动端搜索结果卡片 */}
                <div className="space-y-2.5 md:hidden">
                  {poolItems.map(item => (
                    <div key={item.sha1} className="space-y-2 rounded-xl border border-border bg-card/70 p-3 text-xs">
                      <div>
                        <div className="break-words text-[13.5px] font-medium text-foreground">
                          {item.tmdb_title || item.file_name}
                        </div>
                        {item.tmdb_title && item.tmdb_title !== item.file_name && (
                          <div className="mt-0.5 break-all font-mono text-[11px] text-muted-foreground">
                            {item.file_name}
                          </div>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        {item.season ? (
                          <Badge variant="default">
                            S{String(item.season).padStart(2, "0")}E{String(item.episode || 0).padStart(2, "0")}
                          </Badge>
                        ) : null}
                        {item.quality ? <Badge variant="outline">{item.quality}</Badge> : null}
                        <Badge variant={item.online_holders_count > 0 ? "success" : "default"}>
                          在线 {item.online_holders_count}
                        </Badge>
                        <span className="ml-auto font-mono text-[11px] text-muted-foreground">
                          {formatBytes(item.file_size)}
                        </span>
                      </div>
                      <Button
                        size="sm"
                        className="w-full"
                        disabled={receivingSha === item.sha1}
                        onClick={() => handleReceiveOne(item)}
                      >
                        <CloudDownload className="mr-1.5 h-3.5 w-3.5" />
                        {receivingSha === item.sha1 ? "提交中..." : "秒传到 115"}
                      </Button>
                    </div>
                  ))}
                </div>

                {/* 桌面端搜索结果表格 */}
                <div className="hidden overflow-x-auto rounded-md border border-border md:block">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-border bg-muted/40 text-muted-foreground">
                      <tr>
                        <th className="px-3 py-2">资源</th>
                        <th className="px-3 py-2">规格 / 状态</th>
                        <th className="px-3 py-2">大小</th>
                        <th className="px-3 py-2 text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {poolItems.map(item => (
                        <tr key={item.sha1} className="hover:bg-muted/20">
                          <td className="px-3 py-2.5">
                            <div className="font-medium text-foreground">{item.tmdb_title || item.file_name}</div>
                            {item.tmdb_title && item.tmdb_title !== item.file_name && (
                              <div className="mt-0.5 break-all font-mono text-[11px] text-muted-foreground">{item.file_name}</div>
                            )}
                          </td>
                          <td className="px-3 py-2.5">
                            <div className="flex flex-wrap items-center gap-1">
                              {item.season ? (
                                <Badge variant="default">
                                  S{String(item.season).padStart(2, "0")}E{String(item.episode || 0).padStart(2, "0")}
                                </Badge>
                              ) : null}
                              {item.quality ? <Badge variant="outline">{item.quality}</Badge> : null}
                              <Badge variant={item.online_holders_count > 0 ? "success" : "default"}>
                                在线 {item.online_holders_count}
                              </Badge>
                            </div>
                          </td>
                          <td className="px-3 py-2.5 font-mono whitespace-nowrap">{formatBytes(item.file_size)}</td>
                          <td className="px-3 py-2.5 text-right whitespace-nowrap">
                            <Button
                              size="sm"
                              disabled={receivingSha === item.sha1}
                              onClick={() => handleReceiveOne(item)}
                            >
                              <CloudDownload className="mr-1.5 h-3.5 w-3.5" />
                              {receivingSha === item.sha1 ? "提交中..." : "秒传到 115"}
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </CardContent>
        </Card>
      )}

      {/* Tab 2: My Shares (Locked to configured 115 STRM task paths) */}
      {activeTab === "shares" && (
        <Card>
          <CardHeader className="pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <CardTitle className="text-sm">共享范围与同步</CardTitle>
                <CardDescription className="text-xs">
                  共享范围自动锁定为已配置的全部 115 STRM 任务路径（含已暂停任务），不可手动选择或排除；PickCode 始终留在本地。
                </CardDescription>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" onClick={handleSyncPublish} disabled={syncing}>
                  <RefreshCw className={cn("mr-1.5 h-3.5 w-3.5", syncing && "animate-spin")} />
                  {syncing ? "同步中..." : "保存并立即同步"}
                </Button>
              </div>
            </div>
          </CardHeader>
          <CardContent className="space-y-4 text-xs">
            <div className="grid gap-3 md:grid-cols-2">
              <div className="space-y-1">
                <label className="text-muted-foreground">共享范围策略</label>
                <div className="flex h-9 items-center gap-2 rounded-md border border-border bg-muted/30 px-2.5 text-xs text-foreground">
                  <Lock className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
                  <span className="truncate">自动锁定全部 115 STRM 任务路径（只读）</span>
                </div>
              </div>
              <div className="space-y-1">
                <label className="text-muted-foreground">定时自动对账</label>
                <select
                  value={cfg.auto_sync_interval_min || 360}
                  onChange={e => setCfg(prev => ({ ...prev, auto_sync_interval_min: Number(e.target.value) }))}
                  className="h-9 w-full rounded-md border border-input bg-background px-2.5 text-xs"
                >
                  <option value={60}>每 1 小时</option>
                  <option value={360}>每 6 小时（默认）</option>
                  <option value={720}>每 12 小时</option>
                  <option value={1440}>每 24 小时</option>
                </select>
              </div>
            </div>

            <div className="space-y-2 rounded-md border border-border bg-muted/20 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-foreground">
                  当前生效的 115 STRM 共享路径（{shareScopes.length}）
                </span>
                <Badge variant="outline" className="gap-1 text-[11px]">
                  <Lock className="h-3 w-3" />
                  跟随 STRM 任务 · 不可自选
                </Badge>
              </div>
              {shareScopes.length === 0 ? (
                <p className="text-muted-foreground">
                  暂未检测到已配置路径的 115 STRM 任务。前往 STRM 任务配置 115 目录后，将自动纳入 HexPool 共享范围。
                </p>
              ) : (
                <div className="space-y-1.5">
                  {shareScopes.map(scope => (
                    <div
                      key={`${scope.task_index}:${scope.driver_name}:${scope.path}`}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-background px-2.5 py-2"
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <Folder className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                        <span className="min-w-0 break-all font-mono text-xs text-foreground">{scope.path}</span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge variant="outline">{scope.task_name}</Badge>
                        <Badge variant="default">{scope.driver_name || "默认主 115 账号"}</Badge>
                        {!scope.task_enabled && (
                          <Badge variant="outline">STRM 已暂停（仍共享）</Badge>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>

            {status?.last_sync_at && (
              <div className="flex flex-wrap items-center gap-2 text-[11px] text-muted-foreground">
                <span>上次同步：{formatTime(status.last_sync_at)}</span>
                {status.last_sync_summary && (
                  <span>（扫描 {status.last_sync_summary.scanned} · 上报 {status.last_sync_summary.upserted}）</span>
                )}
                {status.last_sync_error && <span className="text-destructive">异常：{status.last_sync_error}</span>}
              </div>
            )}

            {/* Collapsible Read-Only Published File List */}
            <div className="border-t border-border pt-3">
              <button
                type="button"
                onClick={() => setShowSharesList(prev => !prev)}
                className="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs font-medium text-muted-foreground hover:bg-muted/50 hover:text-foreground"
              >
                <span className="inline-flex min-w-0 items-center gap-1.5 truncate">
                  {showSharesList ? <ChevronDown className="h-3.5 w-3.5 shrink-0" /> : <ChevronRight className="h-3.5 w-3.5 shrink-0" />}
                  <span className="truncate">查看已共享文件（{status?.published_count ?? shares.length}）</span>
                </span>
                <span className="shrink-0 text-[11px] font-normal">
                  {showSharesList ? "收起" : "展开查看（只读）"}
                </span>
              </button>

              {showSharesList && (
                <div className="mt-3 space-y-2.5">
                  <div className="flex items-center gap-2">
                    <Input
                      value={sharesFilter}
                      onChange={e => setSharesFilter(e.target.value)}
                      onKeyDown={e => e.key === "Enter" && void loadShares()}
                      placeholder="按文件名筛选已共享项..."
                      className="min-w-0 flex-1 sm:max-w-xs"
                    />
                    <Button size="sm" variant="outline" className="shrink-0" onClick={() => void loadShares()} disabled={sharesLoading}>
                      筛选
                    </Button>
                  </div>
                  {/* 移动端已共享文件卡片（只读） */}
                  <div className="divide-y divide-border overflow-hidden rounded-lg border border-border md:hidden">
                    {sharesLoading ? (
                      <div className="px-3 py-6 text-center text-muted-foreground">加载中...</div>
                    ) : shares.length === 0 ? (
                      <div className="px-3 py-6 text-center text-muted-foreground">暂无共享文件</div>
                    ) : (
                      shares.map(item => (
                        <div key={item.id} className="space-y-1.5 p-3 text-xs">
                          <div className="break-all font-medium text-foreground">{item.file_name}</div>
                          <div className="break-all font-mono text-[11px] text-muted-foreground">
                            {item.file_path || item.sha1}
                          </div>
                          <div className="flex items-center justify-between gap-2 pt-0.5 text-[11px] text-muted-foreground">
                            <span>{item.driver_name || "默认主 115 账号"}</span>
                            <span className="font-mono">{formatBytes(item.file_size)}</span>
                          </div>
                        </div>
                      ))
                    )}
                  </div>
                  {/* 桌面端已共享文件表格（只读） */}
                  <div className="hidden overflow-x-auto rounded-md border border-border md:block">
                    <table className="w-full text-left text-xs">
                      <thead className="border-b border-border bg-muted/40 text-muted-foreground">
                        <tr>
                          <th className="px-3 py-2">文件</th>
                          <th className="px-3 py-2">115 账号</th>
                          <th className="px-3 py-2 text-right">大小</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-border">
                        {sharesLoading ? (
                          <tr><td colSpan={3} className="px-3 py-6 text-center text-muted-foreground">加载中...</td></tr>
                        ) : shares.length === 0 ? (
                          <tr><td colSpan={3} className="px-3 py-6 text-center text-muted-foreground">暂无共享文件</td></tr>
                        ) : (
                          shares.map(item => (
                            <tr key={item.id} className="hover:bg-muted/20">
                              <td className="px-3 py-2">
                                <div className="font-medium">{item.file_name}</div>
                                <div className="break-all font-mono text-[11px] text-muted-foreground">{item.file_path || item.sha1}</div>
                              </td>
                              <td className="px-3 py-2 whitespace-nowrap text-muted-foreground">
                                {item.driver_name || "默认主 115 账号"}
                              </td>
                              <td className="px-3 py-2 text-right font-mono whitespace-nowrap">{formatBytes(item.file_size)}</td>
                            </tr>
                          ))
                        )}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}
            </div>
          </CardContent>
        </Card>
      )}

      {/* Tab 3: Logs */}
      {activeTab === "logs" && (
        <Card>
          <CardHeader className="pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <CardTitle className="text-sm">传输与协助记录</CardTitle>
              <div className="flex items-center gap-2">
                <select
                  value={logFilter}
                  onChange={e => setLogFilter(e.target.value as "" | "assist" | "receive")}
                  className="h-8 rounded-md border border-input bg-background px-2 text-xs"
                >
                  <option value="">全部</option>
                  <option value="receive">接收秒传</option>
                  <option value="assist">协助算签</option>
                </select>
                <Button variant="outline" size="sm" onClick={loadLogs} disabled={logsLoading}>
                  <RefreshCw className={cn("mr-1.5 h-3.5 w-3.5", logsLoading && "animate-spin")} />
                  刷新
                </Button>
              </div>
            </div>
          </CardHeader>
          <CardContent>
            {/* 移动端传输记录卡片 */}
            <div className="divide-y divide-border overflow-hidden rounded-lg border border-border md:hidden">
              {logs.length === 0 ? (
                <div className="px-3 py-8 text-center text-xs text-muted-foreground">暂无记录</div>
              ) : (
                logs.map(log => (
                  <div key={log.id} className="space-y-1.5 p-3 text-xs">
                    <div className="flex flex-wrap items-center justify-between gap-1.5">
                      <div className="flex flex-wrap items-center gap-1">
                        <Badge variant={log.direction === "receive" ? "primary" : "default"}>
                          {log.direction === "receive" ? "接收" : "协助"}
                        </Badge>
                        {log.fallback_used && <Badge variant="outline">{log.fallback_used}</Badge>}
                        <Badge variant={log.status === "success" ? "success" : log.status === "skipped" ? "default" : "destructive"}>
                          {log.status}
                        </Badge>
                      </div>
                      <span className="font-mono text-[10.5px] text-muted-foreground">
                        {log.latency_ms} ms · {formatTime(log.created_at)}
                      </span>
                    </div>
                    <div className="break-all font-medium text-foreground">{log.file_name || log.sha1}</div>
                    {log.error_message && (
                      <div className="break-words text-[11px] text-destructive">{log.error_message}</div>
                    )}
                  </div>
                ))
              )}
            </div>

            {/* 桌面端传输记录表格 */}
            <div className="hidden overflow-x-auto rounded-md border border-border md:block">
              <table className="w-full text-left text-xs">
                <thead className="border-b border-border bg-muted/40 text-muted-foreground">
                  <tr>
                    <th className="px-3 py-2">时间</th>
                    <th className="px-3 py-2">方向</th>
                    <th className="px-3 py-2">文件</th>
                    <th className="px-3 py-2">状态</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-border">
                  {logs.length === 0 ? (
                    <tr><td colSpan={4} className="px-3 py-8 text-center text-muted-foreground">暂无记录</td></tr>
                  ) : (
                    logs.map(log => (
                      <tr key={log.id} className="hover:bg-muted/20">
                        <td className="px-3 py-2 text-muted-foreground whitespace-nowrap">{formatTime(log.created_at)}</td>
                        <td className="px-3 py-2 whitespace-nowrap">
                          <div className="flex items-center gap-1">
                            <Badge variant={log.direction === "receive" ? "primary" : "default"}>
                              {log.direction === "receive" ? "接收" : "协助"}
                            </Badge>
                            {log.fallback_used && <Badge variant="outline">{log.fallback_used}</Badge>}
                          </div>
                        </td>
                        <td className="px-3 py-2">
                          <div className="break-all font-medium">{log.file_name || log.sha1}</div>
                          {log.error_message && <div className="break-words text-[11px] text-destructive">{log.error_message}</div>}
                        </td>
                        <td className="px-3 py-2 whitespace-nowrap">
                          <Badge variant={log.status === "success" ? "success" : log.status === "skipped" ? "default" : "destructive"}>
                            {log.status}
                          </Badge>
                          <span className="ml-1.5 font-mono text-[11px] text-muted-foreground">{log.latency_ms} ms</span>
                        </td>
                      </tr>
                    ))
                  )}
                </tbody>
              </table>
            </div>
          </CardContent>
        </Card>
      )}

      {/* Tab 4: Simplified Settings */}
      {activeTab === "config" && (
        <Card className="max-w-2xl">
          <CardHeader className="pb-3">
            <CardTitle className="text-sm">HexPool 设置</CardTitle>
            <CardDescription className="text-xs">
              默认走 WebSocket 反向连接，家宽无需公网 IP；限流与风控已内置安全默认值。
            </CardDescription>
          </CardHeader>
          <CardContent className="space-y-4 text-xs">
            {/* Master Enable */}
            <div className="flex items-center justify-between gap-3 rounded-md border border-border px-3 py-2.5">
              <div className="min-w-0 flex-1">
                <div className="font-medium">启用 HexPool</div>
                <div className="text-[11px] text-muted-foreground break-words">
                  {isJoined ? `当前节点：${cfg.node_name || cfg.node_id}` : "接入网关后即可启用"}
                </div>
              </div>
              <Switch checked={cfg.enabled} onCheckedChange={v => setCfg(prev => ({ ...prev, enabled: v }))} />
            </div>

            {/* Gateway Connection & Onboarding */}
            <div className="space-y-3 rounded-md border border-border p-3.5">
              <div className="flex items-center justify-between">
                <span className="font-medium">网关接入</span>
                {isJoined && (
                  <button
                    type="button"
                    className="text-[11px] text-primary hover:underline"
                    onClick={() => setShowRejoin(prev => !prev)}
                  >
                    {showRejoin ? "收起重新加入" : "更换网关 / 重新加入"}
                  </button>
                )}
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <label className="text-muted-foreground">网关地址</label>
                  <Input
                    value={cfg.pool_url}
                    onChange={e => setCfg(prev => ({ ...prev, pool_url: e.target.value }))}
                    placeholder="https://pool.example.com"
                  />
                </div>
                <div className="space-y-1">
                  <label className="text-muted-foreground">节点昵称</label>
                  <Input
                    value={cfg.node_name}
                    onChange={e => setCfg(prev => ({ ...prev, node_name: e.target.value }))}
                    placeholder="例如：MyNAS"
                  />
                </div>
              </div>

              {(!isJoined || showRejoin) && (
                <div className="space-y-2.5 rounded-md bg-muted/30 p-3">
                  <div className="flex items-center gap-1.5">
                    <button
                      type="button"
                      onClick={() => setJoinMethod("invite")}
                      className={cn(
                        "inline-flex items-center gap-1 rounded px-2.5 py-1 text-xs font-medium transition-colors",
                        joinMethod === "invite" ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"
                      )}
                    >
                      <KeyRound className="h-3 w-3" /> 邀请码加入
                    </button>
                    <button
                      type="button"
                      onClick={() => setJoinMethod("apply")}
                      className={cn(
                        "inline-flex items-center gap-1 rounded px-2.5 py-1 text-xs font-medium transition-colors",
                        joinMethod === "apply" ? "bg-background text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"
                      )}
                    >
                      <UserPlus className="h-3 w-3" /> 申请审批
                    </button>
                  </div>

                  {joinMethod === "invite" ? (
                    <div className="flex gap-2">
                      <Input
                        value={inviteCode}
                        onChange={e => setInviteCode(e.target.value)}
                        placeholder="输入邀请码 HP-XXXXXXXXXXXX"
                      />
                      <Button size="sm" onClick={handleInviteRegister} disabled={joining || !cfg.pool_url || !inviteCode.trim()}>
                        加入
                      </Button>
                    </div>
                  ) : (
                    <div className="space-y-2">
                      <Input
                        value={applyNote}
                        onChange={e => setApplyNote(e.target.value)}
                        placeholder="备注（可选，例如：我的家庭 NAS）"
                      />
                      <div className="flex flex-wrap gap-2">
                        <Button size="sm" variant="secondary" onClick={handleApplyJoin} disabled={joining || !cfg.pool_url}>
                          提交申请
                        </Button>
                        {cfg.node_id && (
                          <Button size="sm" variant="outline" onClick={handleCheckApproval} disabled={joining}>
                            <CheckCircle2 className="mr-1.5 h-3.5 w-3.5" />
                            检查审批状态
                          </Button>
                        )}
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>

            {/* Receive Directory & Core Behavior */}
            <div className={cn("grid gap-3", showAccountPicker ? "sm:grid-cols-2" : "grid-cols-1")}>
              <div className="space-y-1">
                <label className="text-muted-foreground">接收保存目录</label>
                <Input
                  value={cfg.receive_dir}
                  onChange={e => setCfg(prev => ({ ...prev, receive_dir: e.target.value }))}
                  placeholder="/HexPool收件箱"
                />
              </div>
              {showAccountPicker && (
                <div className="space-y-1">
                  <label className="text-muted-foreground">接收 115 账号</label>
                  <select
                    value={resolvedReceiveDriver}
                    onChange={e => setCfg(prev => ({ ...prev, receive_driver: e.target.value }))}
                    className="h-9 w-full rounded-md border border-input bg-background px-2.5 text-xs"
                  >
                    <option value="">默认主 115 账号</option>
                    {accounts115.map(a => (
                      <option key={a.id} value={a.name}>
                        {a.name}（{a.role === "admin" ? "管理员" : a.role === "guest" ? "访客" : a.role}）
                      </option>
                    ))}
                    {hasUnmatchedReceiveDriver && (
                      <option value={resolvedReceiveDriver}>{resolvedReceiveDriver}（未匹配到已启用账号）</option>
                    )}
                  </select>
                </div>
              )}
            </div>

            <div className="space-y-2">
              <div className="flex items-center justify-between gap-3 rounded-md border border-border px-3 py-2">
                <div className="min-w-0 flex-1">
                  <div className="font-medium">允许协助圈内算签</div>
                  <div className="text-[11px] text-muted-foreground">低优先级后台执行，关闭后仅接收不协助</div>
                </div>
                <Switch checked={cfg.assist_enabled} onCheckedChange={v => setCfg(prev => ({ ...prev, assist_enabled: v }))} />
              </div>

              <div className="flex items-center justify-between gap-3 rounded-md border border-border px-3 py-2">
                <div className="min-w-0 flex-1">
                  <div className="font-medium">入盘后自动整理 / 生成 STRM</div>
                  <div className="text-[11px] text-muted-foreground">接收目录命中整理任务时自动触发整理</div>
                </div>
                <Switch checked={cfg.auto_pipeline} onCheckedChange={v => setCfg(prev => ({ ...prev, auto_pipeline: v }))} />
              </div>
            </div>

            {/* Collapsible Advanced Settings */}
            <div className="border-t border-border pt-3">
              <button
                type="button"
                onClick={() => setShowAdvanced(prev => !prev)}
                className="flex w-full items-center justify-between rounded-md px-2 py-1.5 text-xs font-medium text-muted-foreground hover:bg-muted/50 hover:text-foreground"
              >
                <span className="inline-flex items-center gap-1.5">
                  <SlidersHorizontal className="h-3.5 w-3.5" />
                  高级设置（限流 / Webhook）
                </span>
                {showAdvanced ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
              </button>

              {showAdvanced && (
                <div className="mt-3 space-y-3 rounded-md border border-border bg-muted/20 p-3">
                  <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                    <div className="space-y-1">
                      <label className="text-muted-foreground">最大 QPS</label>
                      <Input
                        type="number"
                        step="0.1"
                        value={cfg.assist_max_qps}
                        onChange={e => setCfg(prev => ({ ...prev, assist_max_qps: Number(e.target.value) }))}
                      />
                    </div>
                    <div className="space-y-1">
                      <label className="text-muted-foreground">每小时上限</label>
                      <Input
                        type="number"
                        value={cfg.assist_max_per_hour}
                        onChange={e => setCfg(prev => ({ ...prev, assist_max_per_hour: Number(e.target.value) }))}
                      />
                    </div>
                    <div className="space-y-1">
                      <label className="text-muted-foreground">每日上限</label>
                      <Input
                        type="number"
                        value={cfg.assist_max_per_day}
                        onChange={e => setCfg(prev => ({ ...prev, assist_max_per_day: Number(e.target.value) }))}
                      />
                    </div>
                    <div className="space-y-1">
                      <label className="text-muted-foreground">并发上限</label>
                      <Input
                        type="number"
                        value={cfg.assist_max_concurrency}
                        onChange={e => setCfg(prev => ({ ...prev, assist_max_concurrency: Number(e.target.value) }))}
                      />
                    </div>
                  </div>

                  <div className="grid gap-2 sm:grid-cols-2">
                    <div className="space-y-1">
                      <label className="text-muted-foreground">公网回调 URL（可选）</label>
                      <Input
                        value={cfg.callback_url}
                        onChange={e => setCfg(prev => ({ ...prev, callback_url: e.target.value }))}
                        placeholder="留空使用纯 WS 连接"
                      />
                    </div>
                    <div className="space-y-1">
                      <label className="text-muted-foreground">Webhook Secret</label>
                      <Input
                        type="password"
                        value={cfg.callback_secret}
                        onChange={e => setCfg(prev => ({ ...prev, callback_secret: e.target.value }))}
                        placeholder="留空禁用"
                      />
                    </div>
                  </div>
                </div>
              )}
            </div>

            <div className="flex justify-end pt-1">
              <Button onClick={() => void handleSaveConfig()} disabled={saving}>
                {saving ? "保存中..." : "保存设置"}
              </Button>
            </div>
          </CardContent>
        </Card>
      )}
    </div>
  )
}
