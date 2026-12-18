import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react"
import { useNavigate } from "react-router-dom"
import {
  AlertTriangle,
  ArrowUpCircle,
  Calendar,
  CheckCircle2,
  CheckSquare,
  Clock,
  Film,
  LayoutGrid,
  Link2,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Rows3,
  Search,
  ShieldAlert,
  Sparkles,
  Trash2,
  Tv,
  X,
  Zap,
} from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { usePolling } from "@/lib/usePolling"
import { useServerEvent } from "@/lib/sse"
import { useSyncedPreference } from "@/lib/preferences"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Switch } from "@/components/ui/switch"
import SmartLinkSubmitDialog from "@/components/SmartLinkSubmitDialog"
import CandidatesPanel from "./subscriptions/CandidatesPanel"
import MediaResourceSearchDrawer from "./subscriptions/MediaResourceSearchDrawer"
import PrepareSubscriptionDialog from "./subscriptions/PrepareSubscriptionDialog"
import SchedulePanel from "./subscriptions/SchedulePanel"
import StrategyAndEvalPanel, { type EvalPrefill } from "./subscriptions/StrategyAndEvalPanel"
import SubscriptionDetailDrawer from "./subscriptions/SubscriptionDetailDrawer"
import {
  TMDB_IMAGE_BASE,
  formatCountdown,
  formatStorageCompactLabel,
  subscriptionStatusMeta,
} from "./subscriptions/constants"
import { formatEpisodeLabel, formatShortAirDate, getLocalTodayString } from "./subscriptions/scheduleUtils"
import type {
  DiscoverCard,
  HealthReport,
  PrepareSourceOption,
  PrepareSubscriptionResult,
  ResourceCandidate,
  RuleSetView,
  SmartMemoryView,
  SmartPolicy,
  StorageOption,
  SubscriptionActivity,
  SubscriptionAttempt,
  SubscriptionDetail,
  SubscriptionSummary,
} from "./subscriptions/types"

type SubscriptionsPageProps = {
  settingsAction?: ReactNode
}

type WorkspaceTab = "subs" | "schedule" | "candidates" | "strategy"
type TriageFilter = "all" | "active" | "waiting" | "attention" | "completed"
type SortMode = "updated" | "missing" | "progress"
type SubsViewMode = "poster" | "card"

const SUBS_VIEW_STORAGE_KEY = "hexgate.subs.viewMode"

function parseSubsViewMode(raw: unknown): SubsViewMode | null {
  if (raw === "card" || raw === "poster") return raw
  return null
}

export default function SubscriptionsPage({ settingsAction }: SubscriptionsPageProps = {}) {
  const { toast } = useToast()
  const navigate = useNavigate()

  const [activeTab, setActiveTab] = useState<WorkspaceTab>("subs")
  const [scheduleRefreshSignal, setScheduleRefreshSignal] = useState(0)
  const [health, setHealth] = useState<HealthReport | null>(null)
  const [healthExpanded, setHealthExpanded] = useState(false)
  const [subscriptions, setSubscriptions] = useState<SubscriptionSummary[]>([])
  const [statusFilter, setStatusFilter] = useState<TriageFilter>("all")
  const [localQuery, setLocalQuery] = useState("")
  const [sortMode, setSortMode] = useState<SortMode>("updated")
  const [viewMode, handleViewModeChange] = useSyncedPreference<SubsViewMode>(
    "subs.viewMode",
    SUBS_VIEW_STORAGE_KEY,
    "poster",
    parseSubsViewMode,
  )
  const [loading, setLoading] = useState(true)
  const [storages, setStorages] = useState<StorageOption[]>([])
  const [defaultStorageId, setDefaultStorageId] = useState("")
  const [availableSources, setAvailableSources] = useState<PrepareSourceOption[]>([])
  const [rules, setRules] = useState<RuleSetView[]>([])
  const [memory, setMemory] = useState<SmartMemoryView | null>(null)
  const [schedulerEnabled, setSchedulerEnabled] = useState(true)
  const [schedulerSaving, setSchedulerSaving] = useState(false)

  // Batch & card-level quick actions
  const [batchMode, setBatchMode] = useState(false)
  const [selectedIds, setSelectedIds] = useState<Set<number>>(new Set())
  const [batchWorking, setBatchWorking] = useState(false)
  const [cardSearchingId, setCardSearchingId] = useState<number>(0)

  // Discover state
  const [searchQuery, setSearchQuery] = useState("")
  const [searchKind, setSearchKind] = useState<string>("multi")
  const [searching, setSearching] = useState(false)
  const [discoverResults, setDiscoverResults] = useState<DiscoverCard[]>([])
  const [showAllDiscover, setShowAllDiscover] = useState(false)

  // Prepare / Create modal
  const [prepareOpen, setPrepareOpen] = useState(false)
  const [preparing, setPreparing] = useState(false)
  const [prepareData, setPrepareData] = useState<PrepareSubscriptionResult | null>(null)
  const [createSubmitting, setCreateSubmitting] = useState(false)

  // Active Resource Search SlidePanel
  const [searchDrawerMedia, setSearchDrawerMedia] = useState<DiscoverCard | null>(null)

  // Detail slide panel
  const [detailOpen, setDetailOpen] = useState(false)
  const [detailLoading, setDetailLoading] = useState(false)
  const [detail, setDetail] = useState<SubscriptionDetail | null>(null)
  const [activities, setActivities] = useState<SubscriptionActivity[]>([])
  const [attempts, setAttempts] = useState<SubscriptionAttempt[]>([])
  const [searchingSub, setSearchingSub] = useState(false)
  const [grabbingWantedId, setGrabbingWantedId] = useState<number>(0)
  const [reselectingWantedId, setReselectingWantedId] = useState<number>(0)
  const [restoringDeletionId, setRestoringDeletionId] = useState<number>(0)
  const [savingPolicy, setSavingPolicy] = useState(false)

  // Safe delete confirmation
  const [deleteTarget, setDeleteTarget] = useState<{ id: number; title: string } | null>(null)
  const [deleting, setDeleting] = useState(false)

  // Candidate -> Matcher prefill
  const [evalPrefill, setEvalPrefill] = useState<EvalPrefill | null>(null)
  const [linkSubmitOpen, setLinkSubmitOpen] = useState(false)

  const notify = useCallback((variant: "success" | "error", text: string) => {
    toast({ variant, text })
  }, [toast])

  const loadBase = useCallback(async (silent = false) => {
    if (!silent) setLoading(true)
    try {
      const [subRes, healthRes, ruleRes, storageRes, settingsRes] = await Promise.all([
        apiFetch("/api/subscriptions?status=all"),
        apiFetch("/api/subscriptions/health"),
        apiFetch("/api/subscription-rules"),
        apiFetch("/api/storages"),
        apiFetch("/api/subscriptions/settings"),
      ])
      if (subRes.ok) {
        const d = await subRes.json()
        setSubscriptions(Array.isArray(d.subscriptions) ? d.subscriptions : [])
        setScheduleRefreshSignal(n => n + 1)
      }
      if (healthRes.ok) {
        setHealth(await healthRes.json())
      }
      if (ruleRes.ok) {
        const d = await ruleRes.json()
        setRules(Array.isArray(d.rules) ? d.rules : [])
      }
      if (settingsRes.ok) {
        const d = await settingsRes.json()
        if (typeof d?.data?.scheduler_enabled === "boolean") {
          setSchedulerEnabled(d.data.scheduler_enabled)
        }
        const resolvedDef = String(d?.data?.resolved_default_storage_id || d?.data?.default_storage_id || "").trim()
        setDefaultStorageId(resolvedDef)
        if (Array.isArray(d?.data?.available_sources)) {
          setAvailableSources(d.data.available_sources as PrepareSourceOption[])
        }
      }
      if (storageRes.ok) {
        const d = await storageRes.json()
        const raw = Array.isArray(d.storages) ? d.storages : Array.isArray(d.data) ? d.data : []
        setStorages(
          raw.map((s: Record<string, unknown>) => ({
            id: String(s.id || s.name || ""),
            name: String(s.name || s.id || ""),
            type: String(s.type || "storage"),
            enabled: Boolean(s.enabled ?? true),
            base_url: typeof s.base_url === "string" ? s.base_url : undefined,
            root_path: typeof s.root_path === "string" ? s.root_path : undefined,
            username: typeof s.username === "string" ? s.username : undefined,
            uid: typeof s.uid === "string" ? s.uid : undefined,
            cookie_count: typeof s.cookie_count === "number" ? s.cookie_count : undefined,
            account_label: typeof s.account_label === "string" ? s.account_label : undefined,
            is_default: Boolean(s.is_default),
            aliases: Array.isArray(s.aliases)
              ? s.aliases.map(item => String(item || "").trim()).filter(Boolean)
              : undefined,
          })).filter((s: StorageOption) => s.id && s.enabled)
        )
      }
    } catch (err: unknown) {
      if (!silent) notify("error", getErrorMessage(err))
    } finally {
      if (!silent) setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void loadBase()
  }, [loadBase])

  // Fallback silent poll every 30s + immediate SSE invalidation
  usePolling(
    async () => {
      await loadBase(true)
    },
    30_000,
    { enabled: activeTab === "subs", immediate: false }
  )
  useServerEvent(
    ["subscriptions", "downloads"],
    () => {
      void loadBase(true)
    },
    activeTab === "subs"
  )

  const fetchDiscover = async (qRaw: string) => {
    const q = qRaw.trim()
    if (!q) return
    setSearching(true)
    setShowAllDiscover(false)
    try {
      const res = await apiFetch(`/api/discover/search?q=${encodeURIComponent(q)}&kind=${encodeURIComponent(searchKind)}`)
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "检索失败")
      setDiscoverResults(Array.isArray(data.results) ? data.results : [])
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setSearching(false)
    }
  }

  const handleDiscover = (e?: React.FormEvent) => {
    e?.preventDefault()
    void fetchDiscover(searchQuery)
  }

  const openPrepare = async (kind: "movie" | "tv", tmdbID: number) => {
    setPrepareOpen(true)
    setPreparing(true)
    setPrepareData(null)
    try {
      const res = await apiFetch("/api/subscriptions/prepare", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ kind, tmdb_id: tmdbID }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "预检失败")
      setPrepareData(data as PrepareSubscriptionResult)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
      setPrepareOpen(false)
    } finally {
      setPreparing(false)
    }
  }

  const openDetail = useCallback(async (id: number) => {
    setDetailOpen(true)
    setDetailLoading(true)
    try {
      const [detRes, actRes, attRes] = await Promise.all([
        apiFetch(`/api/subscriptions/${id}`),
        apiFetch(`/api/subscriptions/${id}/activities?limit=30`),
        apiFetch(`/api/subscriptions/${id}/attempts`),
      ])
      if (!detRes.ok) {
        const errData = await detRes.json().catch(() => ({}))
        setDetailOpen(false)
        throw new Error(errData.error || `加载订阅详情失败 (HTTP ${detRes.status})`)
      }
      const d = await detRes.json()
      setDetail(d.subscription || null)
      if (actRes.ok) {
        const a = await actRes.json()
        setActivities(Array.isArray(a.activities) ? a.activities : [])
      }
      if (attRes.ok) {
        const t = await attRes.json()
        setAttempts(Array.isArray(t.attempts) ? t.attempts : [])
      } else {
        setAttempts([])
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setDetailLoading(false)
    }
  }, [notify])

  const submitCreateSubscription = async (formPayload: {
    selection_mode: "smart" | "rule"
    rule_set_id?: number
    smart_policy?: SmartPolicy
    seasons?: number[]
    follow_future: boolean
    target_storage_id: string
    source_ids: string[]
    upgrade_enabled: boolean
    searchImmediately: boolean
  }) => {
    if (!prepareData) return
    setCreateSubmitting(true)
    try {
      const res = await apiFetch("/api/subscriptions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          kind: prepareData.kind,
          tmdb_id: prepareData.tmdb_id,
          selection_mode: formPayload.selection_mode,
          rule_set_id: formPayload.rule_set_id,
          smart_policy: formPayload.smart_policy,
          seasons: formPayload.seasons,
          follow_future: formPayload.follow_future,
          target_storage_id: formPayload.target_storage_id,
          source_ids: formPayload.source_ids,
          upgrade_enabled: formPayload.upgrade_enabled,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "创建订阅失败")

      const subId: number | undefined = data.subscription?.id
      if (formPayload.searchImmediately && subId) {
        const searchRes = await apiFetch(`/api/subscriptions/${subId}/search-now`, { method: "POST" })
        const searchData = await searchRes.json().catch(() => ({}))
        if (searchRes.ok) {
          notify(
            "success",
            `已创建《${prepareData.title}》并立即搜源：命中 ${searchData.matched_items || 0} 条，投递 ${searchData.dispatched_units || 0} 单元`
          )
        } else {
          notify("success", `已创建《${prepareData.title}》（立即搜源提示：${searchData.error || "稍后自动重试"}）`)
        }
      } else {
        notify("success", data.reused ? `已复用现有订阅《${prepareData.title}》` : `已创建订阅《${prepareData.title}》`)
      }

      setPrepareOpen(false)
      setDiscoverResults([])
      await loadBase()
      if (subId) {
        void openDetail(subId)
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setCreateSubmitting(false)
    }
  }

  const togglePause = async (sub: SubscriptionSummary) => {
    const action = sub.status === "paused" ? "resume" : "pause"
    try {
      const res = await apiFetch(`/api/subscriptions/${sub.id}/${action}`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "操作失败")
      notify("success", action === "pause" ? `已暂停《${sub.title}》` : `已恢复《${sub.title}》`)
      await loadBase(true)
      if (detail?.id === sub.id) {
        void openDetail(sub.id)
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    }
  }

  const confirmDeleteSub = async () => {
    if (!deleteTarget) return
    setDeleting(true)
    try {
      const res = await apiFetch(`/api/subscriptions/${deleteTarget.id}`, { method: "DELETE" })
      if (!res.ok) {
        const data = await res.json().catch(() => ({}))
        throw new Error(data.error || "删除失败")
      }
      notify("success", `已删除订阅《${deleteTarget.title}》`)
      if (detail?.id === deleteTarget.id) {
        setDetailOpen(false)
        setDetail(null)
      }
      setDeleteTarget(null)
      await loadBase(true)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setDeleting(false)
    }
  }

  const handleCardSearchNow = async (sub: SubscriptionSummary) => {
    setCardSearchingId(sub.id)
    try {
      const res = await apiFetch(`/api/subscriptions/${sub.id}/search-now`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "立即搜源失败")
      notify(
        "success",
        `《${sub.title}》已检索 ${data.queried_sources || 0} 个源，命中 ${data.matched_items || 0} 条，投递 ${data.dispatched_units || 0} 单元`
      )
      await loadBase(true)
      if (detail?.id === sub.id) {
        void openDetail(sub.id)
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setCardSearchingId(0)
    }
  }

  const handleBatchAction = async (action: "search" | "pause" | "resume") => {
    const ids = Array.from(selectedIds)
    if (ids.length === 0) return
    setBatchWorking(true)
    let okCount = 0
    try {
      for (const id of ids) {
        const endpoint =
          action === "search"
            ? `/api/subscriptions/${id}/search-now`
            : `/api/subscriptions/${id}/${action}`
        const res = await apiFetch(endpoint, { method: "POST" })
        if (res.ok) okCount++
      }
      notify(
        "success",
        action === "search"
          ? `已完成 ${okCount}/${ids.length} 部订阅的批量搜源`
          : action === "pause"
            ? `已批量暂停 ${okCount}/${ids.length} 部订阅`
            : `已批量恢复 ${okCount}/${ids.length} 部订阅`
      )
      await loadBase(true)
    } finally {
      setBatchWorking(false)
    }
  }

  const handleSearchSubscriptionNow = async (subId: number) => {
    setSearchingSub(true)
    try {
      const res = await apiFetch(`/api/subscriptions/${subId}/search-now`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "立即搜源失败")
      notify(
        "success",
        `已检索 ${data.queried_sources || 0} 个源（${data.fetched_items || 0} 条结果，命中 ${data.matched_items || 0} 条），投递 ${data.dispatched_units || 0} 单元`
      )
      await Promise.all([openDetail(subId), loadBase(true)])
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setSearchingSub(false)
    }
  }

  const handleEpisodeFloor = async (subId: number, seasonNumber: number, floor: number, dismiss: boolean) => {
    try {
      const res = await apiFetch(`/api/subscriptions/${subId}/episode-floor`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ season_number: seasonNumber, floor, dismiss }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "操作失败")
      notify("success", dismiss ? "已忽略提示" : `已将第 ${seasonNumber} 季扩展至至少 ${floor} 集`)
      setDetail(data.subscription)
      await loadBase(true)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    }
  }

  const handleGrabWantedNow = async (subId: number, wantedId: number) => {
    setGrabbingWantedId(wantedId)
    try {
      const res = await apiFetch(`/api/subscriptions/${subId}/wanted/${wantedId}/grab-now`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "单集抓取失败")
      notify("success", `单集抓取完成：命中 ${data.matched_items || 0} 条，投递 ${data.dispatched_units || 0} 单元`)
      await Promise.all([openDetail(subId), loadBase(true)])
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setGrabbingWantedId(0)
    }
  }

  const handleReselectWanted = async (subId: number, wantedId: number) => {
    setReselectingWantedId(wantedId)
    try {
      const res = await apiFetch(`/api/subscriptions/${subId}/wanted/${wantedId}/reselect`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "重选失败")
      notify("success", "已拉黑旧候选并重置工单为待选状态")
      if (data.subscription) setDetail(data.subscription)
      await loadBase(true)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setReselectingWantedId(0)
    }
  }

  const handleRestoreUpgradeDeletion = async (deletionId: number) => {
    setRestoringDeletionId(deletionId)
    try {
      const res = await apiFetch(`/api/deletions/pending/${deletionId}/restore`, { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "恢复失败")
      notify("success", `已从延迟回收站恢复旧云端文件 (#${deletionId})，取消自动清理`)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setRestoringDeletionId(0)
    }
  }

  const handleSaveInlinePolicy = async (subId: number, payload: Record<string, unknown>) => {
    setSavingPolicy(true)
    try {
      const res = await apiFetch(`/api/subscriptions/${subId}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "更新订阅失败")
      notify("success", "订阅策略已更新并重新对账")
      if (data.subscription) setDetail(data.subscription)
      await Promise.all([openDetail(subId), loadBase(true)])
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setSavingPolicy(false)
    }
  }

  const handleToggleScheduler = async (nextEnabled: boolean) => {
    setSchedulerSaving(true)
    try {
      const res = await apiFetch("/api/subscriptions/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ scheduler_enabled: nextEnabled }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || "更新后台巡检状态失败")
      setSchedulerEnabled(Boolean(data?.data?.scheduler_enabled ?? nextEnabled))
      notify(
        "success",
        nextEnabled
          ? "已开启后台自动巡检（PT 完成入云、RSS 轮询与定时补搜将在 1 分钟内生效）"
          : "已暂停后台自动巡检（仅保留手动触发）"
      )
      const healthRes = await apiFetch("/api/subscriptions/health")
      if (healthRes.ok) {
        setHealth(await healthRes.json())
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setSchedulerSaving(false)
    }
  }

  const triageStats = useMemo(() => {
    let active = 0
    let completed = 0
    let waitingSubs = 0
    let attentionSubs = 0
    let fulfilled = 0
    let total = 0
    let waitingUnits = 0
    let upgradingUnits = 0
    let missingUnits = 0
    let earliestEta = ""
    let earliestTs = Number.POSITIVE_INFINITY

    for (const sub of subscriptions) {
      if (sub.status === "active") active++
      else if (sub.status === "completed") completed++
      if (sub.waiting_units > 0 || (sub.upgrading_units || 0) > 0) waitingSubs++
      if (sub.missing_units > 0 || (sub.pending_hints && sub.pending_hints.length > 0)) attentionSubs++

      fulfilled += sub.fulfilled_units || 0
      total += sub.total_units || 0
      waitingUnits += sub.waiting_units || 0
      upgradingUnits += sub.upgrading_units || 0
      missingUnits += sub.missing_units || 0
      if (sub.waiting_units > 0 && sub.next_expected_import_at) {
        const ts = new Date(sub.next_expected_import_at).getTime()
        if (!Number.isNaN(ts) && ts < earliestTs) {
          earliestTs = ts
          earliestEta = sub.next_expected_import_at
        }
      }
    }

    const rate = total > 0 ? Math.round((fulfilled / total) * 100) : 0
    return {
      allCount: subscriptions.length,
      active,
      completed,
      waitingSubs,
      attentionSubs,
      fulfilled,
      total,
      rate,
      waitingTotal: waitingUnits + upgradingUnits,
      missingUnits,
      earliestEta,
    }
  }, [subscriptions])

  const filteredSubscriptions = useMemo(() => {
    const q = localQuery.trim().toLowerCase()
    return subscriptions
      .filter(sub => {
        if (statusFilter === "active" && sub.status !== "active") return false
        if (statusFilter === "completed" && sub.status !== "completed") return false
        if (statusFilter === "waiting" && !(sub.waiting_units > 0 || (sub.upgrading_units || 0) > 0)) return false
        if (
          statusFilter === "attention" &&
          !(sub.missing_units > 0 || (sub.pending_hints && sub.pending_hints.length > 0))
        ) {
          return false
        }
        if (q && !sub.title.toLowerCase().includes(q) && !String(sub.tmdb_id).includes(q)) return false
        return true
      })
      .sort((a, b) => {
        if (sortMode === "missing") {
          return (b.missing_units || 0) - (a.missing_units || 0)
        }
        if (sortMode === "progress") {
          const pa = a.total_units ? a.fulfilled_units / a.total_units : 0
          const pb = b.total_units ? b.fulfilled_units / b.total_units : 0
          return pb - pa
        }
        return new Date(b.last_activity_at).getTime() - new Date(a.last_activity_at).getTime()
      })
  }, [subscriptions, statusFilter, localQuery, sortMode])

  const healthOkCount = useMemo(() => {
    if (!health) return 0
    return health.checks.filter(c => c.status === "ok").length
  }, [health])

  const visibleDiscoverResults = showAllDiscover ? discoverResults : discoverResults.slice(0, 9)

  return (
    <div className="space-y-3.5">
      {/* Compact Hero Header */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2.5 sm:gap-3 min-w-0">
          <h1 className="text-[22px] sm:text-[26px] font-bold tracking-[-0.03em] text-foreground">
            资源订阅
          </h1>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {health && (
            <button
              type="button"
              onClick={() => setHealthExpanded(true)}
              className={cn(
                "inline-flex h-8 items-center gap-1.5 rounded-full border px-2.5 text-xs font-medium shadow-xs transition-all cursor-pointer",
                health.status === "error"
                  ? "border-destructive/35 bg-destructive/10 text-destructive hover:bg-destructive/15"
                  : health.status === "warn"
                    ? "border-warning/35 bg-warning/10 text-amber-700 dark:text-amber-300 hover:bg-warning/15"
                    : "border-emerald-500/30 bg-card text-foreground hover:border-emerald-500/50 hover:bg-emerald-500/[0.06]"
              )}
              title="查看全链路联合体检明细"
            >
              {health.status === "ok" ? (
                <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500 shrink-0" />
              ) : health.status === "warn" ? (
                <AlertTriangle className="h-3.5 w-3.5 text-amber-500 shrink-0" />
              ) : (
                <ShieldAlert className="h-3.5 w-3.5 text-rose-500 shrink-0" />
              )}
              <span>{health.status === "ok" ? "链路正常" : health.status === "warn" ? "链路预警" : "链路异常"}</span>
              <span className="font-mono text-[11px] font-semibold tabular-nums">
                {healthOkCount}/{health.checks.length}
              </span>
            </button>
          )}

          <div
            className={cn(
              "inline-flex h-8 items-center gap-2 rounded-full border pl-2.5 pr-1.5 text-xs transition-colors",
              schedulerEnabled
                ? "border-emerald-500/30 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                : "border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300"
            )}
            title="控制订阅后台巡检：PT 完成自动整理、RSS/TG 轮询与定时补搜"
          >
            <span className="relative flex h-2 w-2 shrink-0">
              {schedulerEnabled && (
                <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-400 opacity-60" />
              )}
              <span
                className={cn(
                  "relative inline-flex h-2 w-2 rounded-full",
                  schedulerEnabled ? "bg-emerald-500" : "bg-amber-500"
                )}
              />
            </span>
            <span className="font-medium whitespace-nowrap">
              {schedulerEnabled ? "巡检中" : "已暂停"}
            </span>
            <Switch
              checked={schedulerEnabled}
              disabled={schedulerSaving}
              onCheckedChange={checked => void handleToggleScheduler(checked)}
            />
          </div>

          <Button
            variant="outline"
            size="xs"
            className="h-8 gap-1.5 rounded-full px-3 text-xs"
            onClick={() => setLinkSubmitOpen(true)}
            title="智能解析磁力、ED2K、种子或 115 分享链接并一键派发"
          >
            <Link2 className="h-3.5 w-3.5" />
            链接提交
          </Button>

          {settingsAction}
        </div>
      </div>

      {/* Compact Health Alert Strip only when degraded */}
      {health && health.status !== "ok" && (
        <div
          className={cn(
            "flex items-center justify-between gap-2 rounded-xl border px-3 py-1.5 text-xs",
            health.status === "error"
              ? "border-destructive/30 bg-destructive/8"
              : "border-warning/30 bg-warning/10"
          )}
        >
          <div className="flex items-center gap-2 min-w-0">
            {health.status === "error" ? (
              <ShieldAlert className="h-3.5 w-3.5 text-rose-500 shrink-0" />
            ) : (
              <AlertTriangle className="h-3.5 w-3.5 text-amber-500 shrink-0" />
            )}
            <span className="truncate text-foreground/90">{health.narrative}</span>
          </div>
          <Button variant="ghost" size="xs" className="shrink-0 h-6 px-2" onClick={() => setHealthExpanded(true)}>
            查看体检
          </Button>
        </div>
      )}

      {/* Sub-view Switcher */}
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <SegmentedControl<WorkspaceTab>
          value={activeTab}
          onChange={setActiveTab}
          options={[
            {
              value: "subs",
              label: (
                <span className="inline-flex items-center gap-1.5">
                  追更列表
                  <span className="rounded-full bg-primary/12 px-1.5 py-0.2 text-[10.5px] font-semibold text-primary tabular-nums">
                    {subscriptions.length}
                  </span>
                </span>
              ),
            },
            {
              value: "schedule",
              label: (
                <span className="inline-flex items-center gap-1">
                  <Calendar className="h-3.5 w-3.5" />
                  更新日历
                </span>
              ),
            },
            { value: "candidates", label: "候选池" },
            {
              value: "strategy",
              label: (
                <span className="inline-flex items-center gap-1.5">
                  策略规则
                  <span className="rounded-full bg-secondary px-1.5 text-[10px] text-muted-foreground tabular-nums">
                    {rules.length}
                  </span>
                </span>
              ),
            },
          ]}
        />

        {activeTab === "subs" && (
          <div className="flex items-center gap-1.5">
            <span className="hidden sm:inline-flex items-center text-[11.5px] text-muted-foreground tabular-nums mr-1">
              入库 {triageStats.fulfilled}/{triageStats.total} ({triageStats.rate}%)
            </span>
            <Button
              variant={batchMode ? "default" : "outline"}
              size="xs"
              className="h-8"
              onClick={() => {
                setBatchMode(v => !v)
                setSelectedIds(new Set())
              }}
            >
              <CheckSquare className="h-3.5 w-3.5" />
              批量
            </Button>
            <Button variant="ghost" size="icon-sm" className="h-8 w-8" onClick={() => void loadBase()} disabled={loading} title="刷新订阅状态">
              <RefreshCw className={cn("h-3.5 w-3.5", loading && "animate-spin")} />
            </Button>
          </div>
        )}
      </div>

      {activeTab === "schedule" && (
        <SchedulePanel
          onOpenSubscription={id => void openDetail(id)}
          onMetadataRefreshed={() => void loadBase(true)}
          refreshSignal={scheduleRefreshSignal}
        />
      )}

      {activeTab === "candidates" && (
        <CandidatesPanel
          onDispatched={() => void loadBase(true)}
          onEvaluateCandidate={(cand: ResourceCandidate) => {
            setEvalPrefill({
              title: cand.title,
              subtitle: cand.subtitle,
              source_kind: cand.source_kind,
              seq: Date.now(),
            })
            setActiveTab("strategy")
          }}
        />
      )}

      {activeTab === "strategy" && (
        <StrategyAndEvalPanel
          rules={rules}
          memory={memory}
          onMemoryLoaded={setMemory}
          onRulesChanged={() => loadBase(true)}
          evalPrefill={evalPrefill}
        />
      )}

      {activeTab === "subs" && (
        <div className="space-y-3">
          {/* Spotlight Discover Bar (Inline quick-search chips, no duplicate hint paragraph) */}
          <form
            onSubmit={handleDiscover}
            className="flex flex-col gap-2 rounded-2xl border border-[var(--hg-hairline-strong)] bg-card p-1.5 pl-3 shadow-[var(--hg-shadow-card)] transition-all focus-within:border-primary/60 focus-within:ring-4 focus-within:ring-primary/12 sm:flex-row sm:items-center"
          >
            <div className="flex min-w-0 flex-1 items-center gap-2">
              <Search className="h-4 w-4 shrink-0 text-primary" />
              <input
                type="text"
                className="h-8 w-full min-w-0 bg-transparent text-[13px] text-foreground placeholder:text-muted-foreground focus:outline-none"
                placeholder="输入片名、TMDB ID（如 tv:1399）或豆瓣链接检索影视，可订阅或直接搜资源..."
                value={searchQuery}
                onChange={e => setSearchQuery(e.target.value)}
              />
              {(searchQuery || discoverResults.length > 0) && (
                <button
                  type="button"
                  onClick={() => {
                    setSearchQuery("")
                    setDiscoverResults([])
                  }}
                  className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-secondary hover:text-foreground cursor-pointer"
                  title="清空搜索"
                  aria-label="清空搜索"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>

            <div className="flex flex-wrap items-center justify-between gap-1.5 sm:justify-end">
              <div className="inline-flex items-center rounded-[10px] bg-secondary p-0.5">
                {[
                  { key: "multi", label: "全部" },
                  { key: "tv", label: "剧集" },
                  { key: "movie", label: "电影" },
                ].map(opt => (
                  <button
                    key={opt.key}
                    type="button"
                    onClick={() => setSearchKind(opt.key)}
                    className={cn(
                      "rounded-lg px-2.5 py-1 text-[11.5px] font-medium transition-all cursor-pointer",
                      searchKind === opt.key
                        ? "bg-card text-foreground shadow-xs"
                        : "text-muted-foreground hover:text-foreground"
                    )}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
              <Button
                type="submit"
                size="sm"
                className="h-8 rounded-xl px-3.5 text-xs"
                disabled={searching || !searchQuery.trim()}
              >
                <Search className="h-3.5 w-3.5" />
                {searching ? "检索中..." : "检索"}
              </Button>
            </div>
          </form>

          {discoverResults.length > 0 && (
            <div className="rounded-[20px] border border-border bg-card p-4 shadow-[var(--hg-shadow-elevated)] space-y-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <span className="font-semibold text-foreground">
                  检索到 {discoverResults.length} 条影视结果 · 已与 Emby 影子库对账
                </span>
                <div className="flex items-center gap-2">
                  {discoverResults.length > 9 && (
                    <Button variant="outline" size="xs" className="rounded-full" onClick={() => setShowAllDiscover(v => !v)}>
                      {showAllDiscover ? "仅看前 9 条" : `展开全部 ${discoverResults.length} 条`}
                    </Button>
                  )}
                  <Button variant="ghost" size="xs" className="rounded-full" onClick={() => setDiscoverResults([])}>
                    收起结果
                  </Button>
                </div>
              </div>
              <div className="grid grid-cols-2 gap-3.5 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-6">
                {visibleDiscoverResults.map(item => (
                  <div
                    key={`${item.kind}-${item.tmdb_id}`}
                    className="group flex flex-col"
                  >
                    <div className="relative aspect-[2/3] w-full overflow-hidden rounded-[14px] border border-border bg-muted shadow-[0_8px_20px_rgba(0,0,0,0.16)] transition-transform duration-200 group-hover:-translate-y-1">
                      {item.poster_path ? (
                        <img
                          src={`${TMDB_IMAGE_BASE}${item.poster_path}`}
                          alt={item.title}
                          loading="lazy"
                          className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.04]"
                        />
                      ) : (
                        <div className="flex h-full w-full items-center justify-center bg-gradient-to-br from-[var(--mdy-accent)]/20 to-[#6d5dfc]/20 text-muted-foreground">
                          {item.kind === "movie" ? <Film className="h-7 w-7" /> : <Tv className="h-7 w-7" />}
                        </div>
                      )}
                      <div className="pointer-events-none absolute inset-x-0 bottom-0 h-20 bg-gradient-to-t from-black/85 via-black/40 to-transparent" />

                      <span className="absolute left-1.5 top-1.5 sm:left-2 sm:top-2 rounded-full border border-white/15 bg-black/55 px-1.5 sm:px-2 py-0.5 text-[9.5px] sm:text-[10px] font-semibold text-white backdrop-blur-md">
                        {item.kind === "movie" ? "电影" : "剧集"}
                      </span>

                      {item.emby_episode_count ? (
                        <span className="absolute right-1.5 top-1.5 sm:right-2 sm:top-2 rounded-full bg-emerald-500/85 px-1.5 sm:px-2 py-0.5 text-[9.5px] sm:text-[10px] font-semibold text-white backdrop-blur-md">
                          Emby {item.emby_episode_count}集
                        </span>
                      ) : null}

                      <div className="absolute inset-x-2 bottom-2 flex items-center gap-1.5">
                        {item.subscribed && item.subscription_id ? (
                          <Button
                            size="xs"
                            variant="secondary"
                            className="h-7 flex-1 rounded-lg bg-white/90 text-[11px] font-semibold text-slate-900 hover:bg-white"
                            onClick={() => void openDetail(item.subscription_id!)}
                          >
                            已订阅
                          </Button>
                        ) : (
                          <Button
                            size="xs"
                            className="h-7 flex-1 rounded-lg text-[11px] font-semibold"
                            onClick={() => void openPrepare(item.kind, item.tmdb_id)}
                          >
                            <Plus className="h-3 w-3" />
                            订阅
                          </Button>
                        )}
                        <Button
                          size="icon-sm"
                          variant="secondary"
                          className="h-7 w-7 shrink-0 rounded-lg border border-white/15 bg-black/60 text-white backdrop-blur-md hover:bg-black/80"
                          title="多源搜资源"
                          onClick={() => setSearchDrawerMedia(item)}
                        >
                          <Search className="h-3.5 w-3.5" />
                        </Button>
                      </div>
                    </div>

                    <div className="mt-2 min-w-0 px-0.5">
                      <h4 className="truncate text-[13px] font-semibold text-foreground" title={item.title}>
                        {item.title}
                      </h4>
                      <div className="mt-0.5 flex items-center gap-1.5 text-[11px] text-muted-foreground tabular-nums">
                        {item.year > 0 && <span>{item.year}</span>}
                        {item.original_language && (
                          <span className="uppercase opacity-80">{item.original_language}</span>
                        )}
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            </div>
          )}

          {/* Compact Single-Row Status Pills + Local Filter & View Controls */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {[
                { key: "all" as const, label: "全部", count: triageStats.allCount },
                { key: "active" as const, label: "追更中", count: triageStats.active, dot: "bg-emerald-500" },
                {
                  key: "waiting" as const,
                  label: "等待/洗版",
                  count: triageStats.waitingSubs,
                  dot: "bg-sky-500",
                  hint: triageStats.earliestEta ? formatCountdown(triageStats.earliestEta) : undefined,
                },
                {
                  key: "attention" as const,
                  label: "有缺口",
                  count: triageStats.attentionSubs,
                  dot: "bg-amber-500",
                  hint: triageStats.missingUnits > 0 ? `缺 ${triageStats.missingUnits}` : undefined,
                },
                { key: "completed" as const, label: "已收齐", count: triageStats.completed },
              ].map(item => {
                const active = statusFilter === item.key
                return (
                  <button
                    key={item.key}
                    type="button"
                    onClick={() => setStatusFilter(item.key)}
                    title={item.hint}
                    className={cn(
                      "inline-flex h-8 items-center gap-1.5 rounded-full border px-3 text-xs font-medium transition-all cursor-pointer tabular-nums",
                      active
                        ? "border-primary bg-primary/10 text-primary"
                        : "border-border bg-card text-muted-foreground hover:border-[var(--hg-hairline-strong)] hover:text-foreground"
                    )}
                  >
                    {item.dot && <span className={cn("h-1.5 w-1.5 rounded-full", item.dot)} />}
                    <span>{item.label}</span>
                    <span className={cn("text-[11px] font-semibold", active ? "text-primary" : "text-foreground/80")}>
                      {item.count}
                    </span>
                  </button>
                )
              })}
            </div>

            <div className="flex w-full flex-wrap items-center gap-1.5 sm:w-auto">
              <Input
                className="h-8 min-w-0 flex-1 sm:w-44 sm:flex-none text-xs"
                placeholder="筛选已订阅..."
                value={localQuery}
                onChange={e => setLocalQuery(e.target.value)}
              />
              <select
                className="h-8 rounded-xl border border-input bg-[hsl(var(--bg-input))] px-2.5 text-xs text-foreground outline-none transition-colors hover:border-[var(--hg-hairline-strong)] focus:border-primary"
                value={sortMode}
                onChange={e => setSortMode(e.target.value as SortMode)}
              >
                <option value="updated">最近活跃</option>
                <option value="missing">缺口优先</option>
                <option value="progress">完成度</option>
              </select>
              <div
                className="inline-flex h-8 items-center rounded-xl border border-border bg-card p-0.5"
                role="group"
                aria-label="视图切换"
              >
                <button
                  type="button"
                  onClick={() => handleViewModeChange("poster")}
                  className={cn(
                    "inline-flex h-6.5 items-center gap-1 rounded-[9px] px-2 text-[11.5px] font-medium transition-all cursor-pointer",
                    viewMode === "poster"
                      ? "bg-[hsl(var(--bg-card-elevated))] text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground"
                  )}
                  title="海报墙视图"
                >
                  <LayoutGrid className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  onClick={() => handleViewModeChange("card")}
                  className={cn(
                    "inline-flex h-6.5 items-center gap-1 rounded-[9px] px-2 text-[11.5px] font-medium transition-all cursor-pointer",
                    viewMode === "card"
                      ? "bg-[hsl(var(--bg-card-elevated))] text-foreground shadow-xs"
                      : "text-muted-foreground hover:text-foreground"
                  )}
                  title="详情卡视图"
                >
                  <Rows3 className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>
          </div>

          {/* Batch Selection Bar (Mediary Liquid Glass Bar) */}
          {batchMode && (
            <div className="hg-glass flex flex-wrap items-center justify-between gap-2 rounded-[16px] border border-primary/35 px-4 py-2.5 text-xs text-foreground shadow-[var(--hg-shadow-elevated)]">
              <div className="flex items-center gap-3">
                <span className="font-semibold text-primary">已选择 {selectedIds.size} 部订阅</span>
                <button
                  type="button"
                  className="font-medium text-muted-foreground underline underline-offset-2 hover:text-foreground cursor-pointer"
                  onClick={() => {
                    if (selectedIds.size === filteredSubscriptions.length) {
                      setSelectedIds(new Set())
                    } else {
                      setSelectedIds(new Set(filteredSubscriptions.map(s => s.id)))
                    }
                  }}
                >
                  {selectedIds.size === filteredSubscriptions.length ? "取消全选" : "全选当前列表"}
                </button>
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                <Button
                  size="xs"
                  variant="default"
                  disabled={batchWorking || selectedIds.size === 0}
                  onClick={() => void handleBatchAction("search")}
                >
                  <Zap className="h-3 w-3" />
                  批量搜源
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  disabled={batchWorking || selectedIds.size === 0}
                  onClick={() => void handleBatchAction("pause")}
                >
                  <Pause className="h-3 w-3" />
                  批量暂停
                </Button>
                <Button
                  size="xs"
                  variant="outline"
                  disabled={batchWorking || selectedIds.size === 0}
                  onClick={() => void handleBatchAction("resume")}
                >
                  <Play className="h-3 w-3" />
                  批量恢复
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setBatchMode(false)
                    setSelectedIds(new Set())
                  }}
                >
                  完成
                </Button>
              </div>
            </div>
          )}

          {/* Subscriptions Poster Wall (Mediary Signature) or Detailed Cards */}
          {filteredSubscriptions.length === 0 && !loading ? (
            <EmptyState
              icon={<Sparkles className="h-6 w-6" />}
              title={subscriptions.length === 0 ? "暂无资源订阅" : "当前筛选下暂无订阅"}
              description={
                subscriptions.length === 0
                  ? "在上方搜索任意电影或剧集（支持片名 / TMDB ID / 豆瓣链接）即可创建 Cloud-First 自动追更订阅。"
                  : "尝试切换到「全部订阅」或清空片名筛选词查看完整列表。"
              }
            />
          ) : viewMode === "poster" ? (
            <div className="grid grid-cols-2 gap-4 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6">
              {filteredSubscriptions.map(sub => {
                const total = sub.total_units || 0
                const donePct = total > 0 ? Math.min(100, Math.round((sub.fulfilled_units / total) * 100)) : 0
                const waitPct = total > 0 ? Math.min(100 - donePct, Math.round((sub.waiting_units / total) * 100)) : 0
                const stMeta = subscriptionStatusMeta(sub.status)
                const isWaitingLive = sub.waiting_units > 0 && Boolean(sub.next_expected_import_at)
                const isSelected = selectedIds.has(sub.id)

                const todayStr = getLocalTodayString()
                let liveHint = ""
                if (isWaitingLive) {
                  liveHint = `预计 ${formatCountdown(sub.next_expected_import_at)}`
                } else if (sub.upgrading_units) {
                  liveHint = `洗版 ${sub.upgrading_units} 集`
                } else if (sub.pending_hints && sub.pending_hints.length > 0) {
                  liveHint = `站点已出 ${sub.pending_hints[0].suggested} 集`
                } else if (sub.next_episode) {
                  const isTodayAir = sub.next_episode.air_date === todayStr
                  const dateLabel = formatShortAirDate(sub.next_episode.air_date, todayStr)
                  const epLabel = formatEpisodeLabel(sub.kind, sub.next_episode.season_number, sub.next_episode.episode_number)
                  liveHint = isTodayAir ? `今日 ${epLabel}` : `${dateLabel} ${epLabel}`
                } else if (sub.missing_units > 0) {
                  liveHint = `缺口 ${sub.missing_units} 单元`
                }

                return (
                  <article
                    key={sub.id}
                    onClick={() => {
                      if (batchMode) {
                        setSelectedIds(prev => {
                          const next = new Set(prev)
                          if (next.has(sub.id)) next.delete(sub.id)
                          else next.add(sub.id)
                          return next
                        })
                        return
                      }
                      void openDetail(sub.id)
                    }}
                    className="group flex flex-col cursor-pointer"
                  >
                    {/* 2:3 Cinematic Poster Container */}
                    <div
                      className={cn(
                        "relative aspect-[2/3] w-full overflow-hidden rounded-[15px] border bg-muted shadow-[0_8px_22px_rgba(0,0,0,0.18)] transition-all duration-200 group-hover:-translate-y-1 group-hover:shadow-[0_14px_30px_rgba(0,0,0,0.28)]",
                        isSelected ? "border-primary ring-2 ring-primary/40" : "border-border group-hover:border-[var(--hg-hairline-strong)]"
                      )}
                    >
                      {sub.poster_path ? (
                        <img
                          src={`${TMDB_IMAGE_BASE}${sub.poster_path}`}
                          alt={sub.title}
                          loading="lazy"
                          className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.04]"
                        />
                      ) : (
                        <div className="flex h-full w-full flex-col items-center justify-center gap-2 bg-gradient-to-br from-[var(--mdy-accent)]/25 to-[#6d5dfc]/25 p-4 text-center text-muted-foreground">
                          {sub.kind === "movie" ? <Film className="h-7 w-7 opacity-75" /> : <Tv className="h-7 w-7 opacity-75" />}
                          <span className="line-clamp-2 text-xs font-semibold text-foreground/85">{sub.title}</span>
                        </div>
                      )}

                      {/* Top Frosted Badges */}
                      <span className="absolute left-2 top-2 inline-flex items-center gap-1 rounded-full border border-white/15 bg-black/55 px-2 py-0.5 text-[10px] font-semibold text-white backdrop-blur-md">
                        <span className={cn("h-1.5 w-1.5 rounded-full", stMeta.dotClass)} />
                        {stMeta.label}
                      </span>

                      {batchMode ? (
                        <input
                          type="checkbox"
                          checked={isSelected}
                          readOnly
                          className="pointer-events-none absolute right-2 top-2 h-4.5 w-4.5 accent-primary"
                        />
                      ) : (
                        <span className="absolute right-2 top-2 rounded-full border border-white/15 bg-black/55 px-2 py-0.5 font-mono text-[10px] font-semibold text-white/95 tabular-nums backdrop-blur-md">
                          {sub.fulfilled_units}/{sub.total_units}
                        </span>
                      )}

                      {/* Hover Quick Actions Pill (Desktop) */}
                      {!batchMode && (
                        <div
                          className="absolute inset-x-2 top-1/2 flex -translate-y-1/2 items-center justify-center gap-1.5 opacity-0 transition-opacity duration-150 group-hover:opacity-100"
                          onClick={e => e.stopPropagation()}
                        >
                          <button
                            type="button"
                            title="立即搜源"
                            disabled={cardSearchingId === sub.id}
                            onClick={() => void handleCardSearchNow(sub)}
                            className="flex h-8 w-8 items-center justify-center rounded-full border border-white/20 bg-black/65 text-white backdrop-blur-md transition-transform hover:scale-105 hover:bg-[var(--mdy-btn-primary)] cursor-pointer"
                          >
                            <Zap className={cn("h-3.5 w-3.5", cardSearchingId === sub.id && "animate-pulse")} />
                          </button>
                          <button
                            type="button"
                            title={sub.status === "paused" ? "恢复订阅" : "暂停订阅"}
                            onClick={() => void togglePause(sub)}
                            className="flex h-8 w-8 items-center justify-center rounded-full border border-white/20 bg-black/65 text-white backdrop-blur-md transition-transform hover:scale-105 hover:bg-black/85 cursor-pointer"
                          >
                            {sub.status === "paused" ? <Play className="h-3.5 w-3.5" /> : <Pause className="h-3.5 w-3.5" />}
                          </button>
                          <button
                            type="button"
                            title="删除订阅"
                            onClick={() => setDeleteTarget({ id: sub.id, title: sub.title })}
                            className="flex h-8 w-8 items-center justify-center rounded-full border border-white/20 bg-black/65 text-white backdrop-blur-md transition-transform hover:scale-105 hover:bg-destructive cursor-pointer"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      )}

                      {/* Bottom Scrim + Live Hint + Progress Bar */}
                      <div className="pointer-events-none absolute inset-x-0 bottom-0 bg-gradient-to-t from-black/85 via-black/45 to-transparent px-2.5 pb-2.5 pt-8">
                        {liveHint && (
                          <div className="mb-1.5 truncate text-[10.5px] font-medium text-white/95 drop-shadow-xs">
                            {liveHint}
                          </div>
                        )}
                        <div className="flex h-1 w-full gap-[1px] overflow-hidden rounded-full bg-white/25">
                          {donePct > 0 && (
                            <div
                              className="h-full rounded-full bg-gradient-to-r from-[var(--mdy-accent)] to-emerald-400 transition-all duration-300"
                              style={{ width: `${donePct}%` }}
                            />
                          )}
                          {waitPct > 0 && (
                            <div
                              className="hg-stripe-waiting h-full rounded-full transition-all duration-300"
                              style={{ width: `${waitPct}%` }}
                            />
                          )}
                        </div>
                      </div>
                    </div>

                    {/* Poster Caption */}
                    <div className="mt-2 min-w-0 px-0.5">
                      <h3 className="truncate text-[13.5px] font-semibold tracking-[-0.015em] text-foreground" title={sub.title}>
                        {sub.title}
                      </h3>
                      <div className="mt-0.5 flex items-center justify-between gap-1.5 text-[11px] text-muted-foreground tabular-nums">
                        <span className="truncate" title={formatStorageCompactLabel(storages, sub.target_storage_id, defaultStorageId)}>
                          {sub.year > 0 ? `${sub.year} · ` : ""}
                          {formatStorageCompactLabel(storages, sub.target_storage_id, defaultStorageId)}
                        </span>
                        <span className="shrink-0 font-medium">{donePct}%</span>
                      </div>
                    </div>
                  </article>
                )
              })}
            </div>
          ) : (
            <div className="grid gap-3.5 md:grid-cols-2 xl:grid-cols-3">
              {filteredSubscriptions.map(sub => {
                const total = sub.total_units || 0
                const donePct = total > 0 ? Math.min(100, Math.round((sub.fulfilled_units / total) * 100)) : 0
                const waitPct = total > 0 ? Math.min(100 - donePct, Math.round((sub.waiting_units / total) * 100)) : 0
                const stMeta = subscriptionStatusMeta(sub.status)
                const isWaitingLive = sub.waiting_units > 0 && Boolean(sub.next_expected_import_at)
                const isSelected = selectedIds.has(sub.id)
                const ambientTint = isWaitingLive
                  ? "from-sky-500/[0.08] via-transparent to-transparent"
                  : sub.upgrading_units
                    ? "from-violet-500/[0.08] via-transparent to-transparent"
                    : stMeta.ambientClass

                return (
                  <article
                    key={sub.id}
                    onClick={() => {
                      if (batchMode) {
                        setSelectedIds(prev => {
                          const next = new Set(prev)
                          if (next.has(sub.id)) next.delete(sub.id)
                          else next.add(sub.id)
                          return next
                        })
                        return
                      }
                      void openDetail(sub.id)
                    }}
                    className={cn(
                      "group relative flex gap-2.5 sm:gap-3.5 overflow-hidden rounded-[18px] border bg-card p-2.5 sm:p-3.5 shadow-[var(--hg-shadow-card)] transition-all duration-200 cursor-pointer hover:-translate-y-0.5 hover:border-primary/35 hover:shadow-[0_10px_28px_rgba(0,0,0,0.08),0_2px_6px_rgba(0,0,0,0.04)] dark:hover:shadow-[0_14px_36px_rgba(0,0,0,0.55),0_0_0_1px_rgba(255,255,255,0.12)]",
                      isSelected ? "border-primary ring-2 ring-primary/25" : "border-border"
                    )}
                  >
                    <div
                      className={cn(
                        "pointer-events-none absolute inset-0 bg-gradient-to-br opacity-90",
                        ambientTint
                      )}
                    />

                    {/* Poster with Frosted Status Pill */}
                    <div className="relative h-[98px] w-[66px] sm:h-[118px] sm:w-[80px] shrink-0 overflow-hidden rounded-xl bg-muted shadow-[0_6px_16px_rgba(0,0,0,0.14)]">
                      {sub.poster_path ? (
                        <img
                          src={`${TMDB_IMAGE_BASE}${sub.poster_path}`}
                          alt={sub.title}
                          className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.04]"
                        />
                      ) : (
                        <div className="flex h-full w-full items-center justify-center text-muted-foreground">
                          {sub.kind === "movie" ? <Film className="h-6 w-6" /> : <Tv className="h-6 w-6" />}
                        </div>
                      )}
                      <span className="absolute left-1.5 top-1.5 inline-flex items-center gap-1 rounded-md border border-white/20 bg-slate-900/65 px-1.5 py-0.5 text-[9.5px] font-semibold text-white backdrop-blur-md">
                        <span className={cn("h-1.5 w-1.5 rounded-full", stMeta.dotClass)} />
                        {stMeta.label}
                      </span>
                      {batchMode && (
                        <input
                          type="checkbox"
                          checked={isSelected}
                          readOnly
                          className="pointer-events-none absolute right-1.5 top-1.5 h-4 w-4 accent-primary"
                        />
                      )}
                    </div>

                    {/* Right Metadata + Progress Column */}
                    <div className="relative z-10 flex min-w-0 flex-1 flex-col justify-between">
                      <div className="min-w-0">
                        <div className="flex items-center justify-between gap-2">
                          <div className="flex min-w-0 items-center gap-1.5 overflow-hidden">
                            <span
                              className={cn(
                                "inline-flex max-w-[92px] sm:max-w-[116px] shrink-0 items-center truncate rounded-full border px-2 py-0.5 text-[10.5px] font-medium",
                                sub.selection_mode === "rule"
                                  ? "border-violet-500/25 bg-violet-500/10 text-violet-600 dark:text-violet-400"
                                  : "border-border bg-background/80 text-muted-foreground"
                              )}
                            >
                              {sub.selection_mode === "smart" ? "智能模式" : sub.rule_set_name || "规则组"}
                            </span>
                            <span
                              className="inline-flex min-w-0 items-center truncate rounded-full border border-border bg-background/80 px-2 py-0.5 text-[10.5px] font-medium text-muted-foreground"
                              title={`目标云盘：${formatStorageCompactLabel(storages, sub.target_storage_id, defaultStorageId)}`}
                            >
                              {formatStorageCompactLabel(storages, sub.target_storage_id, defaultStorageId)}
                            </span>
                          </div>
                          {sub.year > 0 && (
                            <span className="shrink-0 text-[11px] font-medium text-muted-foreground tabular-nums">
                              {sub.year}
                            </span>
                          )}
                        </div>

                        <h3
                          className="mt-1.5 truncate text-[14.5px] font-semibold tracking-[-0.015em] text-foreground"
                          title={sub.title}
                        >
                          {sub.title}
                        </h3>

                        {/* Actionable live hint (non-repetitive against poster badge) */}
                        <div className="mt-1.5 min-h-[22px] flex items-center">
                          {isWaitingLive ? (
                            <span className="inline-flex max-w-full items-center gap-1 rounded-lg bg-sky-500/12 px-2 py-0.5 text-[11px] font-semibold text-sky-600 dark:text-sky-400">
                              <Clock className="h-3 w-3 shrink-0" />
                              <span className="truncate">预计入库：{formatCountdown(sub.next_expected_import_at)}</span>
                            </span>
                          ) : sub.upgrading_units ? (
                            <span className="inline-flex max-w-full items-center gap-1 rounded-lg bg-violet-500/12 px-2 py-0.5 text-[11px] font-semibold text-violet-600 dark:text-violet-400">
                              <ArrowUpCircle className="h-3 w-3 shrink-0" />
                              <span className="truncate">正在无痛洗版 {sub.upgrading_units} 单元</span>
                            </span>
                          ) : sub.pending_hints && sub.pending_hints.length > 0 ? (
                            <span className="inline-flex max-w-full items-center gap-1 rounded-lg bg-amber-500/12 px-2 py-0.5 text-[11px] font-semibold text-amber-600 dark:text-amber-400">
                              <span className="truncate">站点已出 {sub.pending_hints[0].suggested} 集 · 点此扩展</span>
                            </span>
                          ) : sub.next_episode ? (
                            (() => {
                              const todayStr = getLocalTodayString()
                              const isTodayAir = sub.next_episode.air_date === todayStr
                              const dateLabel = formatShortAirDate(sub.next_episode.air_date, todayStr)
                              const epLabel = formatEpisodeLabel(sub.kind, sub.next_episode.season_number, sub.next_episode.episode_number)
                              return (
                                <span
                                  className={cn(
                                    "inline-flex max-w-full items-center gap-1 rounded-lg px-2 py-0.5 text-[11px] font-semibold",
                                    isTodayAir
                                      ? "bg-emerald-500/14 text-emerald-700 dark:text-emerald-300"
                                      : "bg-secondary text-foreground"
                                  )}
                                  title={sub.next_episode.name ? `${sub.next_episode.air_date} ${epLabel} · ${sub.next_episode.name}` : `${sub.next_episode.air_date} ${epLabel}`}
                                >
                                  <Calendar className="h-3 w-3 shrink-0" />
                                  <span className="truncate tabular-nums">
                                    {isTodayAir ? `今日更新 ${epLabel}` : `${dateLabel} 更新 ${epLabel}`}
                                  </span>
                                </span>
                              )
                            })()
                          ) : sub.missing_units > 0 ? (
                            <span className="truncate text-[11.5px] text-muted-foreground">
                              自动补搜中 · 缺 {sub.missing_units} 单元
                            </span>
                          ) : (
                            <span className="truncate text-[11.5px] text-muted-foreground">
                              Cloud STRM 与 Emby 影子库就绪
                            </span>
                          )}
                        </div>
                      </div>

                      <div className="mt-2 space-y-1.5">
                        <div className="flex items-baseline justify-between text-[11.5px] tabular-nums">
                          <span className="font-semibold text-foreground">
                            {sub.fulfilled_units}/{sub.total_units}
                            <span className="ml-1 font-normal text-muted-foreground">已入库</span>
                          </span>
                          <span className="text-[11px] font-medium text-muted-foreground">{donePct}%</span>
                        </div>

                        <div
                          className="flex h-1.5 w-full gap-[1.5px] overflow-hidden rounded-full bg-muted"
                          title={`已入库 ${sub.fulfilled_units} · 等待 ${sub.waiting_units} · 缺口 ${sub.missing_units}`}
                        >
                          {donePct > 0 && (
                            <div
                              className="h-full rounded-full bg-gradient-to-r from-emerald-500 to-green-500 transition-all duration-300"
                              style={{ width: `${donePct}%` }}
                            />
                          )}
                          {waitPct > 0 && (
                            <div
                              className="hg-stripe-waiting h-full rounded-full transition-all duration-300"
                              style={{ width: `${waitPct}%` }}
                            />
                          )}
                        </div>

                        <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 pt-0.5 text-[11px] text-muted-foreground">
                          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 tabular-nums">
                            {sub.missing_units > 0 && (
                              <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
                                <span className="h-1.5 w-1.5 rounded-full bg-amber-500" />
                                缺口 {sub.missing_units}
                              </span>
                            )}
                            {sub.waiting_units > 0 && (
                              <span className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap">
                                <span className="h-1.5 w-1.5 rounded-full bg-sky-500" />
                                等待 {sub.waiting_units}
                              </span>
                            )}
                            {sub.missing_units === 0 && sub.waiting_units === 0 && (
                              <span className="whitespace-nowrap">目标已达标</span>
                            )}
                          </div>

                          <div
                            className="ml-auto flex shrink-0 items-center gap-0.5 opacity-85 transition-opacity sm:opacity-50 sm:group-hover:opacity-100"
                            onClick={e => e.stopPropagation()}
                          >
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              className="h-7 w-7 sm:h-6.5 sm:w-6.5"
                              title="立即搜源"
                              disabled={cardSearchingId === sub.id}
                              onClick={() => void handleCardSearchNow(sub)}
                            >
                              <Zap className={cn("h-3.5 w-3.5 sm:h-3 sm:w-3", cardSearchingId === sub.id && "animate-pulse text-primary")} />
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              className="h-7 w-7 sm:h-6.5 sm:w-6.5"
                              title={sub.status === "paused" ? "恢复订阅" : "暂停订阅"}
                              onClick={() => void togglePause(sub)}
                            >
                              {sub.status === "paused" ? (
                                <Play className="h-3.5 w-3.5 sm:h-3 sm:w-3" />
                              ) : (
                                <Pause className="h-3.5 w-3.5 sm:h-3 sm:w-3" />
                              )}
                            </Button>
                            <Button
                              variant="ghost"
                              size="icon-sm"
                              className="h-7 w-7 sm:h-6.5 sm:w-6.5 text-muted-foreground hover:bg-destructive/12 hover:text-destructive"
                              title="删除订阅"
                              onClick={() => setDeleteTarget({ id: sub.id, title: sub.title })}
                            >
                              <Trash2 className="h-3.5 w-3.5 sm:h-3 sm:w-3" />
                            </Button>
                          </div>
                        </div>
                      </div>
                    </div>
                  </article>
                )
              })}
            </div>
          )}
        </div>
      )}

      {/* Pre-flight Prepare & Create Dialog */}
      <PrepareSubscriptionDialog
        open={prepareOpen}
        onOpenChange={setPrepareOpen}
        preparing={preparing}
        prepareData={prepareData}
        rules={rules}
        storages={storages}
        availableSources={availableSources}
        submitting={createSubmitting}
        onSubmit={submitCreateSubscription}
      />

      {/* Unified Detail SlidePanel (Zero Nested Edit Modal) */}
      <SubscriptionDetailDrawer
        open={detailOpen}
        onClose={() => setDetailOpen(false)}
        loading={detailLoading}
        detail={detail}
        activities={activities}
        attempts={attempts}
        rules={rules}
        storages={storages}
        defaultStorageId={defaultStorageId}
        availableSources={availableSources}
        memory={memory}
        searchingSub={searchingSub}
        grabbingWantedId={grabbingWantedId}
        reselectingWantedId={reselectingWantedId}
        restoringDeletionId={restoringDeletionId}
        savingPolicy={savingPolicy}
        onSearchNow={handleSearchSubscriptionNow}
        onTogglePause={togglePause}
        onRequestDelete={sub => setDeleteTarget({ id: sub.id, title: sub.title })}
        onEpisodeFloor={handleEpisodeFloor}
        onGrabWanted={handleGrabWantedNow}
        onReselectWanted={handleReselectWanted}
        onRestoreDeletion={handleRestoreUpgradeDeletion}
        onSavePolicy={handleSaveInlinePolicy}
      />

      {/* Active Multi-Source Resource Search SlidePanel */}
      <MediaResourceSearchDrawer
        media={searchDrawerMedia}
        open={Boolean(searchDrawerMedia)}
        onClose={() => setSearchDrawerMedia(null)}
      />

      {/* Health Check Detail Modal (Zero Layout Shift) */}
      <Dialog open={Boolean(health && healthExpanded)} onOpenChange={setHealthExpanded}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              全链路联合体检
              {health && (
                <span className="font-mono text-xs font-medium text-muted-foreground">
                  {healthOkCount}/{health.checks.length}
                </span>
              )}
            </DialogTitle>
            <DialogDescription>{health?.narrative}</DialogDescription>
          </DialogHeader>
          {health && (
            <div className="max-h-[60vh] divide-y divide-border overflow-y-auto rounded-xl border border-border">
              {health.checks.map(chk => (
                <div key={chk.key} className="flex items-start justify-between gap-3 px-3.5 py-2.5 text-xs">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 font-medium text-foreground">
                      <span
                        className={cn(
                          "h-2 w-2 rounded-full shrink-0",
                          chk.status === "ok"
                            ? "bg-emerald-500"
                            : chk.status === "warn"
                              ? "bg-amber-500"
                              : "bg-rose-500"
                        )}
                      />
                      <span>{chk.label}</span>
                    </div>
                    <p className="mt-0.5 pl-4 text-[11px] leading-relaxed text-muted-foreground">{chk.detail}</p>
                  </div>
                  {chk.fix_section && (
                    <Button
                      variant="outline"
                      size="xs"
                      className="h-6 px-2 text-[11px] shrink-0"
                      onClick={() => {
                        setHealthExpanded(false)
                        if (chk.fix_section === "sources" || chk.fix_section === "downloaders") {
                          navigate("/settings/extensions")
                        } else if (chk.fix_section === "account") {
                          navigate("/settings/storage")
                        } else {
                          navigate("/settings/general")
                        }
                      }}
                    >
                      去配置
                    </Button>
                  )}
                </div>
              ))}
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" size="sm" onClick={() => setHealthExpanded(false)}>关闭</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Safe Delete Confirmation Dialog */}
      <Dialog open={Boolean(deleteTarget)} onOpenChange={open => !open && setDeleteTarget(null)}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>确认删除订阅？</DialogTitle>
            <DialogDescription>
              确认移除《{deleteTarget?.title}》？删除后将停止该作品的自动追更与补搜，但不会删除云盘或 Emby 中已入库的媒体文件。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setDeleteTarget(null)} disabled={deleting}>
              取消
            </Button>
            <Button variant="destructive" onClick={() => void confirmDeleteSub()} disabled={deleting}>
              {deleting ? "删除中..." : "确认删除"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      {/* Smart Link Inspect & Submit SlidePanel */}
      <SmartLinkSubmitDialog
        open={linkSubmitOpen}
        onOpenChange={setLinkSubmitOpen}
        onSubmitted={() => {
          void loadBase(true)
        }}
      />
    </div>
  )
}
