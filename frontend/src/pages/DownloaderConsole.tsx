import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useNavigate, useParams } from "react-router-dom"
import {
  Activity,
  AlertCircle,
  ArrowDown,
  ArrowDownUp,
  ArrowLeft,
  ArrowUp,
  BarChart3,
  CheckCircle2,
  CheckSquare,
  ChevronRight,
  FolderInput,
  Gauge,
  HardDrive,
  Loader2,
  Pause,
  Play,
  Plus,
  Radio,
  RefreshCw,
  Replace,
  Search,
  Settings2,
  ShieldCheck,
  SlidersHorizontal,
  Square,
  Tag,
  Trash2,
  Turtle,
  X,
} from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card } from "@/components/ui/card"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { Pagination } from "@/components/ui/pagination"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import type {
  DownloaderLimits,
  DownloaderStatus,
  DownloaderTask,
  DownloaderTaskEntry,
  LandingCheckResult,
  PluginInstance,
  PTPollReport,
} from "@/pages/subscriptions/types"
import AddTorrentDialog from "@/pages/downloaders/AddTorrentDialog"
import GlobalLimitsDialog from "@/pages/downloaders/GlobalLimitsDialog"
import TorrentDetailDrawer from "@/pages/downloaders/TorrentDetailDrawer"
import AnalyticsPanel, { type SpeedPoint } from "@/pages/downloaders/AnalyticsPanel"
import {
  BatchStrategyDialog,
  DeleteTasksDialog,
  MoveLocationDialog,
  OrganizeTasksDialog,
  ReplaceTrackerDialog,
} from "@/pages/downloaders/ActionDialogs"
import {
  extractTrackerHost,
  formatBytes,
  formatDuration,
  formatETA,
  formatSpeed,
  getTaskStateMeta,
  isTaskActiveTransfer,
  isTaskPaused,
} from "@/pages/downloaders/utils"

type StatusFilter = "all" | "downloading" | "seeding" | "active" | "paused" | "queue" | "error"
type SortField = "added" | "queue" | "name" | "size" | "progress" | "dlspeed" | "upspeed" | "ratio" | "seeding_time" | "state"

const ALL_VALUE = "__all__"
const EMPTY_VALUE = "__empty__"

export default function DownloaderConsole() {
  const { instanceId } = useParams<{ instanceId?: string }>()
  const navigate = useNavigate()
  const { toast } = useToast()

  const [instances, setInstances] = useState<PluginInstance[]>([])
  const [loadingInstances, setLoadingInstances] = useState(true)
  const [selectedId, setSelectedId] = useState<string>(instanceId || "")

  const [status, setStatus] = useState<DownloaderStatus | null>(null)
  const [limits, setLimits] = useState<DownloaderLimits | null>(null)
  const [landingChecks, setLandingChecks] = useState<LandingCheckResult[]>([])
  const [tasks, setTasks] = useState<DownloaderTask[]>([])
  const [warnings, setWarnings] = useState<string[]>([])
  const [loadingTasks, setLoadingTasks] = useState(false)
  const [refreshing, setRefreshing] = useState(false)
  const [loadError, setLoadError] = useState<string | null>(null)

  // Filters, search, sort & pagination
  const [statusFilter, setStatusFilter] = useState<StatusFilter>("all")
  const [searchQuery, setSearchQuery] = useState("")
  const [categoryFilter, setCategoryFilter] = useState(ALL_VALUE)
  const [tagFilter, setTagFilter] = useState(ALL_VALUE)
  const [trackerFilter, setTrackerFilter] = useState(ALL_VALUE)
  const [sortField, setSortField] = useState<SortField>("added")
  const [sortDir, setSortDir] = useState<"asc" | "desc">("desc")
  const [page, setPage] = useState(1)
  const [pageSize, setPageSize] = useState(50)
  const [refreshIntervalSec, setRefreshIntervalSec] = useState<number>(0)

  // Selection & modals
  const [selectedHashes, setSelectedHashes] = useState<Set<string>>(new Set())
  const [inspectedHash, setInspectedHash] = useState<string | null>(null)
  const [addOpen, setAddOpen] = useState(false)
  const [limitsOpen, setLimitsOpen] = useState(false)
  const [moveTargets, setMoveTargets] = useState<DownloaderTask[] | null>(null)
  const [organizeOpen, setOrganizeOpen] = useState(false)
  const [deleteTargets, setDeleteTargets] = useState<DownloaderTask[] | null>(null)
  const [replaceTrackerOpen, setReplaceTrackerOpen] = useState(false)
  const [strategyOpen, setStrategyOpen] = useState(false)
  const [showAnalytics, setShowAnalytics] = useState(false)
  const [speedHistory, setSpeedHistory] = useState<SpeedPoint[]>([])
  const [busyAction, setBusyAction] = useState<string | null>(null)
  const [pollingPT, setPollingPT] = useState(false)
  const [togglingAlt, setTogglingAlt] = useState(false)

  const loadedOnceRef = useRef(false)

  // Load configured downloader instances
  const loadInstances = useCallback(async () => {
    setLoadingInstances(true)
    try {
      const [plugRes, landRes] = await Promise.all([
        apiFetch("/api/plugins?category=downloader"),
        apiFetch("/api/downloaders/landing-health"),
      ])
      if (plugRes.ok) {
        const d = await plugRes.json()
        const list = (Array.isArray(d.instances) ? d.instances : []) as PluginInstance[]
        setInstances(list)
        if (list.length > 0) {
          setSelectedId(prev => {
            const target = instanceId || prev
            if (target && list.some(i => i.id === target)) return target
            const firstEnabled = list.find(i => i.enabled) || list[0]
            return firstEnabled.id
          })
        }
      }
      if (landRes.ok) {
        const d = await landRes.json()
        setLandingChecks(Array.isArray(d.checks) ? d.checks : [])
      }
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setLoadingInstances(false)
    }
  }, [instanceId, toast])

  useEffect(() => {
    void loadInstances()
  }, [loadInstances])

  useEffect(() => {
    if (instanceId && instanceId !== selectedId) {
      setSelectedId(instanceId)
    }
  }, [instanceId, selectedId])

  const activeInstance = useMemo(
    () => instances.find(i => i.id === selectedId) || null,
    [instances, selectedId],
  )

  const activeLanding = useMemo(
    () => landingChecks.find(lc => lc.downloader_id === selectedId) || null,
    [landingChecks, selectedId],
  )

  const isQB = activeInstance?.type === "qbittorrent"

  const loadDownloaderData = useCallback(
    async (targetId: string, silent = false) => {
      if (!targetId) return
      if (silent) setRefreshing(true)
      else setLoadingTasks(true)
      setLoadError(null)
      try {
        const [tasksRes, statusRes, limitsRes] = await Promise.all([
          apiFetch(`/api/downloaders/tasks?downloader_id=${encodeURIComponent(targetId)}`),
          apiFetch(`/api/downloaders/${encodeURIComponent(targetId)}/status`),
          apiFetch(`/api/downloaders/${encodeURIComponent(targetId)}/limits`),
        ])

        if (tasksRes.ok) {
          const d = await tasksRes.json()
          const entries = (Array.isArray(d.tasks) ? d.tasks : []) as DownloaderTaskEntry[]
          const nextTasks = entries.map(e => e.task)
          setTasks(nextTasks)
          setWarnings(Array.isArray(d.warnings) ? d.warnings : [])
          let dlSum = 0
          let ulSum = 0
          for (const t of nextTasks) {
            dlSum += t.download_speed || 0
            ulSum += t.upload_speed || 0
          }
          setSpeedHistory(prev => [...prev.slice(-29), { ts: Date.now(), dl: dlSum, ul: ulSum }])
        } else {
          const d = await tasksRes.json().catch(() => ({}))
          throw new Error(d.error || "获取下载器任务失败")
        }

        if (statusRes.ok) {
          setStatus((await statusRes.json()) as DownloaderStatus)
        } else {
          setStatus(null)
        }

        if (limitsRes.ok) {
          setLimits((await limitsRes.json()) as DownloaderLimits)
        } else {
          setLimits(null)
        }
        loadedOnceRef.current = true
      } catch (err: unknown) {
        const msg = getErrorMessage(err)
        setLoadError(msg)
        if (!silent) toast({ variant: "error", text: msg })
      } finally {
        setLoadingTasks(false)
        setRefreshing(false)
      }
    },
    [toast],
  )

  // Reset filters & selection when switching instance
  useEffect(() => {
    if (!selectedId) return
    setSelectedHashes(new Set())
    setInspectedHash(null)
    setSpeedHistory([])
    setPage(1)
    setStatusFilter("all")
    setCategoryFilter(ALL_VALUE)
    setTagFilter(ALL_VALUE)
    setTrackerFilter(ALL_VALUE)
    setSearchQuery("")
    void loadDownloaderData(selectedId, false)
  }, [selectedId, loadDownloaderData])

  // Auto-refresh polling
  useEffect(() => {
    if (!selectedId || refreshIntervalSec <= 0) return
    const timer = window.setInterval(() => {
      if (document.hidden) return
      if (addOpen || limitsOpen || organizeOpen || replaceTrackerOpen || strategyOpen || moveTargets || deleteTargets) return
      void loadDownloaderData(selectedId, true)
    }, refreshIntervalSec * 1000)
    return () => window.clearInterval(timer)
  }, [selectedId, refreshIntervalSec, addOpen, limitsOpen, organizeOpen, replaceTrackerOpen, strategyOpen, moveTargets, deleteTargets, loadDownloaderData])

  // Aggregate stats & facet options
  const summary = useMemo(() => {
    let totalDL = 0
    let totalUL = 0
    let totalSize = 0
    let downloading = 0
    let seeding = 0
    let active = 0
    let paused = 0
    let queue = 0
    let errored = 0
    const categories = new Set<string>()
    const tags = new Set<string>()
    const trackers = new Set<string>()

    for (const t of tasks) {
      totalDL += t.download_speed || 0
      totalUL += t.upload_speed || 0
      totalSize += t.total_size || 0
      if (t.state === "downloading" || t.state === "stalled") downloading++
      if (t.state === "seeding") seeding++
      if (isTaskActiveTransfer(t)) active++
      if (isTaskPaused(t)) paused++
      if (t.state === "checking" || t.state === "queued") queue++
      if (t.state === "error") errored++
      if (t.category) categories.add(t.category)
      for (const tg of t.tags || []) {
        if (tg) tags.add(tg)
      }
      const host = extractTrackerHost(t.tracker)
      if (host) trackers.add(host)
    }

    return {
      totalDL,
      totalUL,
      totalSize,
      counts: {
        all: tasks.length,
        downloading,
        seeding,
        active,
        paused,
        queue,
        error: errored,
      },
      categories: Array.from(categories).sort((a, b) => a.localeCompare(b)),
      tags: Array.from(tags).sort((a, b) => a.localeCompare(b)),
      trackers: Array.from(trackers).sort((a, b) => a.localeCompare(b)),
    }
  }, [tasks])

  const filteredTasks = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    const list = tasks.filter(t => {
      if (statusFilter === "downloading" && t.state !== "downloading" && t.state !== "stalled") return false
      if (statusFilter === "seeding" && t.state !== "seeding") return false
      if (statusFilter === "active" && !isTaskActiveTransfer(t)) return false
      if (statusFilter === "paused" && !isTaskPaused(t)) return false
      if (statusFilter === "queue" && t.state !== "checking" && t.state !== "queued") return false
      if (statusFilter === "error" && t.state !== "error") return false

      if (categoryFilter === EMPTY_VALUE && (t.category || "") !== "") return false
      if (categoryFilter !== ALL_VALUE && categoryFilter !== EMPTY_VALUE && t.category !== categoryFilter) return false

      if (tagFilter === EMPTY_VALUE && (t.tags?.length || 0) > 0) return false
      if (tagFilter !== ALL_VALUE && tagFilter !== EMPTY_VALUE && !(t.tags || []).includes(tagFilter)) return false

      if (trackerFilter !== ALL_VALUE && extractTrackerHost(t.tracker) !== trackerFilter) return false

      if (q) {
        const hay = [
          t.name,
          t.info_hash,
          t.save_path,
          t.category || "",
          ...(t.tags || []),
          extractTrackerHost(t.tracker),
        ]
          .join(" ")
          .toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })

    const dir = sortDir === "asc" ? 1 : -1
    list.sort((a, b) => {
      let cmp = 0
      switch (sortField) {
        case "added":
          cmp = (a.added_at || 0) - (b.added_at || 0)
          break
        case "queue": {
          const qa = a.queue_position && a.queue_position > 0 ? a.queue_position : Number.MAX_SAFE_INTEGER
          const qb = b.queue_position && b.queue_position > 0 ? b.queue_position : Number.MAX_SAFE_INTEGER
          cmp = qa - qb
          break
        }
        case "name":
          cmp = a.name.localeCompare(b.name)
          break
        case "size":
          cmp = (a.total_size || 0) - (b.total_size || 0)
          break
        case "progress":
          cmp = (a.progress || 0) - (b.progress || 0)
          break
        case "dlspeed":
          cmp = (a.download_speed || 0) - (b.download_speed || 0)
          break
        case "upspeed":
          cmp = (a.upload_speed || 0) - (b.upload_speed || 0)
          break
        case "ratio":
          cmp = (a.ratio || 0) - (b.ratio || 0)
          break
        case "seeding_time":
          cmp = (a.seeding_time_sec || 0) - (b.seeding_time_sec || 0)
          break
        case "state":
          cmp = a.state.localeCompare(b.state)
          break
      }
      if (cmp === 0) return a.name.localeCompare(b.name)
      return cmp * dir
    })

    return list
  }, [tasks, statusFilter, categoryFilter, tagFilter, trackerFilter, searchQuery, sortField, sortDir])

  const totalPages = Math.max(1, Math.ceil(filteredTasks.length / pageSize))
  const safePage = Math.min(page, totalPages)
  const pageTasks = useMemo(() => {
    const start = (safePage - 1) * pageSize
    return filteredTasks.slice(start, start + pageSize)
  }, [filteredTasks, safePage, pageSize])

  useEffect(() => {
    setPage(1)
  }, [statusFilter, categoryFilter, tagFilter, trackerFilter, searchQuery, sortField, sortDir, pageSize])

  const inspectedTask = useMemo(
    () => (inspectedHash ? tasks.find(t => t.info_hash === inspectedHash) || null : null),
    [inspectedHash, tasks],
  )

  const selectedTaskList = useMemo(
    () => tasks.filter(t => selectedHashes.has(t.info_hash)),
    [tasks, selectedHashes],
  )

  const allPageSelected = pageTasks.length > 0 && pageTasks.every(t => selectedHashes.has(t.info_hash))

  const toggleSelectOne = (hash: string) => {
    setSelectedHashes(prev => {
      const next = new Set(prev)
      if (next.has(hash)) next.delete(hash)
      else next.add(hash)
      return next
    })
  }

  const toggleSelectPage = () => {
    setSelectedHashes(prev => {
      const next = new Set(prev)
      if (allPageSelected) {
        for (const t of pageTasks) next.delete(t.info_hash)
      } else {
        for (const t of pageTasks) next.add(t.info_hash)
      }
      return next
    })
  }

  const selectAllFiltered = () => {
    setSelectedHashes(new Set(filteredTasks.map(t => t.info_hash)))
  }

  const handleInstanceChange = (nextId: string) => {
    setSelectedId(nextId)
    navigate(`/downloaders/${encodeURIComponent(nextId)}`, { replace: true })
  }

  const runBatchAction = async (kind: "pause" | "resume" | "recheck" | "reannounce", hashes: string[]) => {
    if (!selectedId || hashes.length === 0) return
    setBusyAction(kind)
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/${kind}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "操作失败")
      const label =
        kind === "pause"
          ? `已暂停 ${hashes.length} 个任务`
          : kind === "resume"
            ? `已恢复 ${hashes.length} 个任务`
            : kind === "recheck"
              ? `已触发校验 ${hashes.length} 个任务`
              : `已向 Tracker 汇报 ${hashes.length} 个任务`
      toast({ variant: "success", text: label })
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleConfirmMove = async (savePath: string) => {
    if (!selectedId || !moveTargets || moveTargets.length === 0) return
    setBusyAction("move")
    try {
      const hashes = moveTargets.map(t => t.info_hash)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/move`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, save_path: savePath }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "迁移目录失败")
      toast({ variant: "success", text: `已将 ${hashes.length} 个任务迁移至 ${savePath}` })
      setMoveTargets(null)
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleApplyBatchCategory = async (category: string) => {
    if (!selectedId || selectedHashes.size === 0) return
    setBusyAction("organize")
    try {
      const hashes = Array.from(selectedHashes)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/category`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, category }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "更新分类失败")
      toast({ variant: "success", text: `已更新 ${hashes.length} 个任务的分类` })
      setOrganizeOpen(false)
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleApplyBatchTags = async (tags: string[], mode: "add" | "remove" | "set") => {
    if (!selectedId || selectedHashes.size === 0) return
    setBusyAction("organize")
    try {
      const hashes = Array.from(selectedHashes)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/tags`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, tags, mode }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "更新标签失败")
      toast({ variant: "success", text: `已更新 ${hashes.length} 个任务的标签` })
      setOrganizeOpen(false)
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleApplyBatchOption = async (patch: {
    force_start?: boolean
    sequential_download?: boolean
    first_last_piece_prio?: boolean
    super_seeding?: boolean
    auto_tmm?: boolean
  }) => {
    if (!selectedId || selectedHashes.size === 0) return
    setBusyAction("strategy")
    try {
      const hashes = Array.from(selectedHashes)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/options`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, ...patch }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "批量更新下载策略失败")
      toast({ variant: "success", text: `已更新 ${hashes.length} 个任务的下载策略` })
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleBatchQueueAction = async (action: "top" | "up" | "down" | "bottom") => {
    if (!selectedId || selectedHashes.size === 0) return
    setBusyAction("strategy")
    try {
      const hashes = Array.from(selectedHashes)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/queue`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, action }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "批量调整队列顺序失败")
      const label = action === "top" ? "置顶" : action === "up" ? "上移" : action === "down" ? "下移" : "置底"
      toast({ variant: "success", text: `已将 ${hashes.length} 个任务队列${label}` })
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleApplyBatchShareLimits = async (ratioLimit: number, seedingTimeMin: number) => {
    if (!selectedId || selectedHashes.size === 0) return
    setBusyAction("strategy")
    try {
      const hashes = Array.from(selectedHashes)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/share-limits`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          hashes,
          ratio_limit: ratioLimit,
          seeding_time_limit_min: seedingTimeMin,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "批量设置保种上限失败")
      toast({ variant: "success", text: `已更新 ${hashes.length} 个任务的分享率与保种上限` })
      setStrategyOpen(false)
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleReplaceTrackers = async (params: { hashes: string[]; find: string; replace: string }) => {
    if (!selectedId) return
    setBusyAction("replace-tracker")
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/trackers/replace`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(params),
      })
      const data = (await res.json()) as {
        matched_tasks?: number
        updated_tracks?: number
        skipped_tasks?: number
        error?: string
      }
      if (!res.ok) throw new Error(data.error || "批量替换 Tracker 失败")
      toast({
        variant: "success",
        text: `Tracker 替换完成：命中 ${data.matched_tasks ?? 0} 个任务 · 更新 ${data.updated_tracks ?? 0} 条地址`,
      })
      setReplaceTrackerOpen(false)
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleConfirmDelete = async (deleteFiles: boolean) => {
    if (!selectedId || !deleteTargets || deleteTargets.length === 0) return
    setBusyAction("delete")
    try {
      const hashes = deleteTargets.map(t => t.info_hash)
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/tasks/delete`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ hashes, delete_files: deleteFiles }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "删除任务失败")
      toast({
        variant: "success",
        text: deleteFiles ? `已删除 ${hashes.length} 个任务及本地文件` : `已移除 ${hashes.length} 个任务`,
      })
      setDeleteTargets(null)
      setSelectedHashes(prev => {
        const next = new Set(prev)
        for (const h of hashes) next.delete(h)
        return next
      })
      if (inspectedHash && hashes.includes(inspectedHash)) {
        setInspectedHash(null)
      }
      void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setBusyAction(null)
    }
  }

  const handleToggleAltSpeed = async () => {
    if (!selectedId) return
    setTogglingAlt(true)
    try {
      const nextAlt = !limits?.alt_speed
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(selectedId)}/limits`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ alt_speed: nextAlt }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "切换备用限速失败")
      setLimits(data as DownloaderLimits)
      toast({ variant: "success", text: nextAlt ? "已开启备用限速（龟速模式）" : "已关闭备用限速" })
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setTogglingAlt(false)
    }
  }

  const handlePollPT = async () => {
    setPollingPT(true)
    try {
      const res = await apiFetch("/api/subscriptions/poll-pt", { method: "POST" })
      const data = (await res.json()) as PTPollReport & { error?: string }
      if (!res.ok) throw new Error(data.error || "PT 巡检失败")
      toast({
        variant: "success",
        text: `PT 巡检完成：检查 ${data.checked_attempts} 条 · 入云 ${data.staged_uploaded} · 落点刹车 ${data.landing_braked}`,
      })
      if (selectedId) void loadDownloaderData(selectedId, true)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setPollingPT(false)
    }
  }

  if (loadingInstances) {
    return (
      <div className="animate-pulse space-y-5">
        <div className="h-9 w-56 rounded-xl bg-muted" />
        <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
          {[0, 1, 2, 3].map(i => (
            <div key={i} className="h-24 rounded-2xl border border-border bg-card" />
          ))}
        </div>
        <div className="h-96 rounded-2xl border border-border bg-card" />
      </div>
    )
  }

  if (instances.length === 0) {
    return (
      <div className="space-y-4">
        <Button
          variant="ghost"
          size="sm"
          className="h-8 rounded-full px-3 text-xs text-muted-foreground"
          onClick={() => navigate("/settings/extensions?tab=downloaders")}
        >
          <ArrowLeft className="mr-1.5 h-3.5 w-3.5" />
          返回下载器配置
        </Button>
        <Card className="p-8">
          <EmptyState
            title="尚未配置下载器"
            description="先在设置中添加 qBittorrent 或 Transmission 实例，即可在 Hexgate 内直接管理所有种子任务"
          >
            <Button size="sm" onClick={() => navigate("/settings/extensions?tab=downloaders")}>
              <Settings2 className="mr-1.5 h-3.5 w-3.5" />
              前往添加下载器
            </Button>
          </EmptyState>
        </Card>
      </div>
    )
  }

  const statusTabs: Array<{ id: StatusFilter; label: string; count: number; danger?: boolean }> = [
    { id: "all", label: "全部", count: summary.counts.all },
    { id: "downloading", label: "下载中", count: summary.counts.downloading },
    { id: "seeding", label: "做种中", count: summary.counts.seeding },
    { id: "active", label: "活跃传输", count: summary.counts.active },
    { id: "paused", label: "已暂停", count: summary.counts.paused },
    { id: "queue", label: "校验/队列", count: summary.counts.queue },
    { id: "error", label: "异常", count: summary.counts.error, danger: summary.counts.error > 0 },
  ]

  const hasActiveFilters =
    statusFilter !== "all" ||
    searchQuery.trim() !== "" ||
    categoryFilter !== ALL_VALUE ||
    tagFilter !== ALL_VALUE ||
    trackerFilter !== ALL_VALUE

  return (
    <div className="space-y-5">
      {/* Header & Instance Switcher */}
      <div className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
        <div className="flex flex-wrap items-center gap-2.5 min-w-0">
          <Button
            variant="outline"
            size="sm"
            className="h-8 rounded-full px-3 text-xs"
            onClick={() => navigate("/settings/extensions?tab=downloaders")}
          >
            <ArrowLeft className="mr-1 h-3.5 w-3.5" />
            返回配置
          </Button>

          <div className="flex items-center gap-2.5 min-w-0">
            <div
              className={cn(
                "flex h-9 w-9 shrink-0 items-center justify-center rounded-xl text-xs font-bold",
                isQB
                  ? "bg-emerald-500/14 text-emerald-600 dark:text-emerald-400"
                  : "bg-amber-500/14 text-amber-600 dark:text-amber-400",
              )}
            >
              {isQB ? "qB" : "TR"}
            </div>
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                {instances.length > 1 ? (
                  <Select value={selectedId} onValueChange={handleInstanceChange}>
                    <SelectTrigger className="h-8 w-auto min-w-[168px] border-transparent bg-transparent px-1.5 text-[18px] font-bold tracking-[-0.025em] hover:border-border hover:bg-card">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {instances.map(inst => (
                        <SelectItem key={inst.id} value={inst.id}>
                          {inst.name} ({inst.type === "qbittorrent" ? "qB" : "TR"})
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                ) : (
                  <h1 className="truncate text-[20px] sm:text-[22px] font-bold tracking-[-0.03em] text-foreground">
                    {activeInstance?.name || "下载器控制台"}
                  </h1>
                )}

                {status?.ok ? (
                  <Badge variant="success" className="text-[11px]">
                    {status.version || "在线"}
                  </Badge>
                ) : (
                  <Badge variant={activeInstance?.enabled ? "warning" : "default"} className="text-[11px]">
                    {activeInstance?.enabled ? "连接检查中" : "已停用"}
                  </Badge>
                )}

                {activeLanding?.readable && activeLanding?.same_device && (
                  <Badge variant="outline" className="hidden sm:inline-flex border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-[10.5px]">
                    <CheckCircle2 className="mr-1 h-3 w-3" />
                    同盘硬链就绪
                  </Badge>
                )}
              </div>
              <p className="truncate text-[11.5px] text-muted-foreground">
                {activeInstance?.base_url || "—"}
                {status?.default_save_path ? ` · 默认目录 ${status.default_save_path}` : ""}
              </p>
            </div>
          </div>
        </div>

        {/* Right Global Action Bar */}
        <div className="flex flex-wrap items-center gap-1.5">
          <Button
            size="sm"
            className="h-8 rounded-full px-3.5 text-xs"
            disabled={!activeInstance?.enabled}
            onClick={() => setAddOpen(true)}
          >
            <Plus className="mr-1 h-3.5 w-3.5" />
            添加任务
          </Button>

          <Button
            size="sm"
            variant={limits?.alt_speed ? "secondary" : "outline"}
            className={cn(
              "h-8 rounded-full px-3 text-xs",
              limits?.alt_speed && "border-amber-500/40 bg-amber-500/15 text-amber-700 dark:text-amber-300",
            )}
            disabled={togglingAlt || !activeInstance?.enabled}
            onClick={() => void handleToggleAltSpeed()}
            title="快速切换下载器备用限速（龟速模式）"
          >
            {togglingAlt ? <Loader2 className="mr-1 h-3.5 w-3.5 animate-spin" /> : <Turtle className="mr-1 h-3.5 w-3.5" />}
            {limits?.alt_speed ? "龟速已开" : "龟速"}
          </Button>

          <Button
            size="sm"
            variant="outline"
            className="h-8 rounded-full px-3 text-xs"
            disabled={!activeInstance?.enabled}
            onClick={() => setLimitsOpen(true)}
          >
            <Gauge className="mr-1 h-3.5 w-3.5" />
            限速设置
          </Button>

          <Button
            size="sm"
            variant="outline"
            className="h-8 rounded-full px-3 text-xs"
            disabled={!activeInstance?.enabled || tasks.length === 0}
            onClick={() => setReplaceTrackerOpen(true)}
            title="跨任务批量替换 Tracker 域名或 Passkey"
          >
            <Replace className="mr-1 h-3.5 w-3.5" />
            替换 Tracker
          </Button>

          <Button
            size="sm"
            variant={showAnalytics ? "secondary" : "outline"}
            className={cn(
              "h-8 rounded-full px-3 text-xs",
              showAnalytics && "border-primary/40 bg-primary/12 text-primary",
            )}
            onClick={() => setShowAnalytics(v => !v)}
            title="展开或收起实时速率走势与站点占用统计"
          >
            <BarChart3 className="mr-1 h-3.5 w-3.5" />
            速率统计
          </Button>

          <Button
            size="sm"
            variant="outline"
            className="h-8 rounded-full px-3 text-xs"
            disabled={pollingPT}
            onClick={() => void handlePollPT()}
            title="立即触发 Hexgate PT/BT 队列巡检与入云"
          >
            <Activity className={cn("mr-1 h-3.5 w-3.5", pollingPT && "animate-pulse")} />
            {pollingPT ? "巡检中" : "PT 巡检"}
          </Button>

          <Select value={String(refreshIntervalSec)} onValueChange={v => setRefreshIntervalSec(Number(v))}>
            <SelectTrigger className="h-8 w-[104px] rounded-full text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="0">手动刷新</SelectItem>
              <SelectItem value="5">每 5 秒</SelectItem>
              <SelectItem value="10">每 10 秒</SelectItem>
              <SelectItem value="30">每 30 秒</SelectItem>
            </SelectContent>
          </Select>

          <Button
            size="icon-sm"
            variant="outline"
            className="h-8 w-8 rounded-full"
            disabled={loadingTasks || refreshing}
            onClick={() => void loadDownloaderData(selectedId, loadedOnceRef.current)}
            title="立即刷新"
          >
            <RefreshCw className={cn("h-3.5 w-3.5", (loadingTasks || refreshing) && "animate-spin")} />
          </Button>
        </div>
      </div>

      {/* Warning / Error Banner */}
      {(loadError || warnings.length > 0) && (
        <div className="flex items-start gap-2.5 rounded-2xl border border-amber-500/35 bg-amber-500/10 px-4 py-3 text-xs text-amber-800 dark:text-amber-300">
          <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
          <div className="min-w-0 space-y-0.5">
            {loadError && <div className="font-medium">{loadError}</div>}
            {warnings.map((w, idx) => (
              <div key={idx}>{w}</div>
            ))}
          </div>
        </div>
      )}

      {/* 4 Compact Live Summary Metric Cards */}
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <div className="min-w-0 rounded-[18px] border border-border bg-card px-3 py-3 sm:px-4 sm:py-3.5 shadow-[var(--hg-shadow-card)]">
          <div className="flex items-center justify-between text-[11.5px] font-medium text-muted-foreground">
            <span>实时下载</span>
            <ArrowDown className="h-3.5 w-3.5 shrink-0 text-primary" />
          </div>
          <div className="mt-1.5 truncate font-mono text-[17px] sm:text-[20px] font-bold tracking-[-0.02em] text-foreground tabular-nums">
            {formatSpeed(summary.totalDL)}
          </div>
          <div className="mt-1 flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
            <span className="whitespace-nowrap">下载中 {summary.counts.downloading}</span>
            <span className="whitespace-nowrap">{limits?.download_bps ? `限 ${formatSpeed(limits.download_bps)}` : "不限速"}</span>
          </div>
        </div>

        <div className="min-w-0 rounded-[18px] border border-border bg-card px-3 py-3 sm:px-4 sm:py-3.5 shadow-[var(--hg-shadow-card)]">
          <div className="flex items-center justify-between text-[11.5px] font-medium text-muted-foreground">
            <span>实时上传</span>
            <ArrowUp className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
          </div>
          <div className="mt-1.5 truncate font-mono text-[17px] sm:text-[20px] font-bold tracking-[-0.02em] text-foreground tabular-nums">
            {formatSpeed(summary.totalUL)}
          </div>
          <div className="mt-1 flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
            <span className="whitespace-nowrap">做种中 {summary.counts.seeding}</span>
            <span className="whitespace-nowrap">{limits?.upload_bps ? `限 ${formatSpeed(limits.upload_bps)}` : "不限速"}</span>
          </div>
        </div>

        <div className="min-w-0 rounded-[18px] border border-border bg-card px-3 py-3 sm:px-4 sm:py-3.5 shadow-[var(--hg-shadow-card)]">
          <div className="flex items-center justify-between text-[11.5px] font-medium text-muted-foreground">
            <span>任务总览</span>
            <Activity className="h-3.5 w-3.5 shrink-0 text-indigo-500" />
          </div>
          <div className="mt-1.5 flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
            <span className="font-mono text-[17px] sm:text-[20px] font-bold tracking-[-0.02em] text-foreground tabular-nums">
              {summary.counts.all}
            </span>
            <span className="truncate text-xs text-muted-foreground tabular-nums">{formatBytes(summary.totalSize)}</span>
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
            <span className="whitespace-nowrap">暂停 {summary.counts.paused}</span>
            <span>·</span>
            <span className={cn("whitespace-nowrap", summary.counts.error > 0 && "font-medium text-destructive")}>
              异常 {summary.counts.error}
            </span>
          </div>
        </div>

        <div className="min-w-0 rounded-[18px] border border-border bg-card px-3 py-3 sm:px-4 sm:py-3.5 shadow-[var(--hg-shadow-card)]">
          <div className="flex items-center justify-between text-[11.5px] font-medium text-muted-foreground">
            <span>磁盘可用空间</span>
            <HardDrive className="h-3.5 w-3.5 shrink-0 text-sky-500" />
          </div>
          <div className="mt-1.5 truncate font-mono text-[17px] sm:text-[20px] font-bold tracking-[-0.02em] text-foreground tabular-nums">
            {status?.free_space_bytes ? formatBytes(status.free_space_bytes) : "—"}
          </div>
          <div className="mt-1 truncate text-[11px] text-muted-foreground">
            {activeLanding
              ? activeLanding.readable && activeLanding.same_device
                ? "同盘硬链暂存已就绪"
                : activeLanding.readable
                  ? "跨盘复制模式"
                  : "宿主机路径不可见"
              : status?.default_save_path || "—"}
          </div>
        </div>
      </div>

      {/* Collapsible Live Speed Chart & Site/Category Breakdown */}
      {showAnalytics && (
        <AnalyticsPanel
          tasks={tasks}
          history={speedHistory}
          isQB={isQB}
          onSelectTracker={host => {
            setTrackerFilter(host)
            setPage(1)
          }}
          onSelectCategory={cat => {
            setCategoryFilter(cat)
            setPage(1)
          }}
        />
      )}

      {/* Filter Pills + Search + Facets + Sort */}
      <Card className="p-3.5 space-y-3">
        <div className="flex flex-wrap items-center gap-1.5">
          {statusTabs.map(st => {
            const active = statusFilter === st.id
            return (
              <button
                key={st.id}
                type="button"
                onClick={() => setStatusFilter(st.id)}
                className={cn(
                  "inline-flex items-center gap-1.5 rounded-full px-3 py-1 text-xs font-medium transition-all cursor-pointer",
                  active
                    ? "bg-primary text-primary-foreground shadow-xs"
                    : st.danger
                      ? "bg-destructive/10 text-destructive hover:bg-destructive/18"
                      : "bg-secondary/80 text-muted-foreground hover:bg-secondary hover:text-foreground",
                )}
              >
                <span>{st.label}</span>
                <span
                  className={cn(
                    "font-mono text-[10.5px] tabular-nums",
                    active ? "opacity-90" : "opacity-75",
                  )}
                >
                  {st.count}
                </span>
              </button>
            )
          })}
          {hasActiveFilters && (
            <button
              type="button"
              onClick={() => {
                setStatusFilter("all")
                setSearchQuery("")
                setCategoryFilter(ALL_VALUE)
                setTagFilter(ALL_VALUE)
                setTrackerFilter(ALL_VALUE)
              }}
              className="ml-auto inline-flex items-center gap-1 rounded-full px-2.5 py-1 text-[11.5px] text-muted-foreground hover:text-foreground cursor-pointer"
            >
              <X className="h-3 w-3" />
              重置筛选
            </button>
          )}
        </div>

        <div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center">
          <div className="relative w-full min-w-0 sm:min-w-[200px] sm:flex-1">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
            <Input
              value={searchQuery}
              onChange={e => setSearchQuery(e.target.value)}
              placeholder="搜索种子名称、Hash、保存路径、标签或 Tracker..."
              className="h-9 pl-8.5 pr-8 text-xs"
            />
            {searchQuery && (
              <button
                type="button"
                onClick={() => setSearchQuery("")}
                className="absolute right-2.5 top-1/2 -translate-y-1/2 text-muted-foreground hover:text-foreground cursor-pointer"
                aria-label="清空搜索"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            )}
          </div>

          <div className="grid grid-cols-2 gap-2 sm:flex sm:flex-wrap sm:items-center">
            {isQB && (
              <Select value={categoryFilter} onValueChange={setCategoryFilter}>
                <SelectTrigger className="h-9 w-full sm:w-[136px] text-xs">
                  <SelectValue placeholder="全部分类" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={ALL_VALUE}>全部分类</SelectItem>
                  <SelectItem value={EMPTY_VALUE}>未分类</SelectItem>
                  {summary.categories.map(cat => (
                    <SelectItem key={cat} value={cat}>{cat}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}

            {summary.tags.length > 0 && (
              <Select value={tagFilter} onValueChange={setTagFilter}>
                <SelectTrigger className="h-9 w-full sm:w-[132px] text-xs">
                  <SelectValue placeholder="全部标签" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={ALL_VALUE}>全部标签</SelectItem>
                  <SelectItem value={EMPTY_VALUE}>无标签</SelectItem>
                  {summary.tags.map(tg => (
                    <SelectItem key={tg} value={tg}>{tg}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}

            {summary.trackers.length > 0 && (
              <Select value={trackerFilter} onValueChange={setTrackerFilter}>
                <SelectTrigger className="h-9 w-full sm:w-[156px] text-xs">
                  <SelectValue placeholder="全部站点" />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={ALL_VALUE}>全部 Tracker</SelectItem>
                  {summary.trackers.map(host => (
                    <SelectItem key={host} value={host}>{host}</SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}

            <div className="flex min-w-0 items-center gap-1">
              <Select value={sortField} onValueChange={v => setSortField(v as SortField)}>
                <SelectTrigger className="h-9 min-w-0 flex-1 sm:w-[122px] sm:flex-none text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="added">添加时间</SelectItem>
                  <SelectItem value="queue">队列顺序</SelectItem>
                  <SelectItem value="dlspeed">下载速度</SelectItem>
                  <SelectItem value="upspeed">上传速度</SelectItem>
                  <SelectItem value="progress">完成进度</SelectItem>
                  <SelectItem value="size">文件体积</SelectItem>
                  <SelectItem value="ratio">分享率</SelectItem>
                  <SelectItem value="seeding_time">做种时长</SelectItem>
                  <SelectItem value="name">种子名称</SelectItem>
                  <SelectItem value="state">任务状态</SelectItem>
                </SelectContent>
              </Select>
              <Button
                size="icon-sm"
                variant="outline"
                className="h-9 w-9 shrink-0"
                onClick={() => setSortDir(d => (d === "desc" ? "asc" : "desc"))}
                title={sortDir === "desc" ? "当前降序，点击切换升序" : "当前升序，点击切换降序"}
              >
                <ArrowDownUp className="h-3.5 w-3.5" />
              </Button>
            </div>
          </div>
        </div>
      </Card>

      {/* Batch Action Bar (Visible when items selected) */}
      {selectedHashes.size > 0 && (
        <div className="hg-glass sticky top-2 z-20 flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-primary/35 px-3.5 py-2.5 shadow-[var(--hg-shadow-elevated)]">
          <div className="flex flex-wrap items-center gap-2 text-xs">
            <Badge variant="primary" className="font-mono">
              已选 {selectedHashes.size} 项
            </Badge>
            {selectedHashes.size < filteredTasks.length && (
              <button
                type="button"
                onClick={selectAllFiltered}
                className="text-primary hover:underline cursor-pointer"
              >
                全选筛选结果 ({filteredTasks.length})
              </button>
            )}
            <button
              type="button"
              onClick={() => setSelectedHashes(new Set())}
              className="text-muted-foreground hover:text-foreground cursor-pointer"
            >
              清空选择
            </button>
          </div>

          <div className="flex w-full items-center gap-1.5 overflow-x-auto no-scrollbar pb-0.5 sm:w-auto sm:flex-wrap sm:overflow-visible sm:pb-0">
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => void runBatchAction("resume", Array.from(selectedHashes))}
            >
              <Play className="mr-1 h-3 w-3" />
              开始
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => void runBatchAction("pause", Array.from(selectedHashes))}
            >
              <Pause className="mr-1 h-3 w-3" />
              暂停
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => void runBatchAction("recheck", Array.from(selectedHashes))}
            >
              <ShieldCheck className="mr-1 h-3 w-3" />
              校验
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => void runBatchAction("reannounce", Array.from(selectedHashes))}
            >
              <Radio className="mr-1 h-3 w-3" />
              汇报
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => setMoveTargets(selectedTaskList)}
            >
              <FolderInput className="mr-1 h-3 w-3" />
              移动
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => setOrganizeOpen(true)}
            >
              <Tag className="mr-1 h-3 w-3" />
              {isQB ? "分类/标签" : "标签"}
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => setStrategyOpen(true)}
            >
              <SlidersHorizontal className="mr-1 h-3 w-3" />
              策略/队列
            </Button>
            <Button
              size="xs"
              variant="outline"
              disabled={busyAction !== null}
              onClick={() => setReplaceTrackerOpen(true)}
            >
              <Replace className="mr-1 h-3 w-3" />
              替换 Tracker
            </Button>
            <Button
              size="xs"
              variant="destructive"
              disabled={busyAction !== null}
              onClick={() => setDeleteTargets(selectedTaskList)}
            >
              <Trash2 className="mr-1 h-3 w-3" />
              删除
            </Button>
          </div>
        </div>
      )}

      {/* Main Torrent List */}
      <Card className="overflow-hidden">
        {/* Desktop Table Header */}
        <div className="hidden md:grid md:grid-cols-[36px_minmax(0,2.4fr)_150px_115px_135px_125px_112px] items-center gap-3 border-b border-border bg-secondary/45 px-4 py-2.5 text-[11.5px] font-medium text-muted-foreground">
          <button
            type="button"
            onClick={toggleSelectPage}
            className="flex h-5 w-5 items-center justify-center text-muted-foreground hover:text-primary cursor-pointer"
            title={allPageSelected ? "取消全选当前页" : "全选当前页"}
          >
            {allPageSelected ? <CheckSquare className="h-4 w-4 text-primary" /> : <Square className="h-4 w-4" />}
          </button>
          <div>种子任务（筛选 {filteredTasks.length} / 总计 {tasks.length}）</div>
          <div>状态 / 进度</div>
          <div className="text-right">大小</div>
          <div className="text-right">下载 / 上传速率</div>
          <div className="text-right">分享率 / 做种</div>
          <div className="text-right">操作</div>
        </div>

        {loadingTasks && tasks.length === 0 ? (
          <div className="flex flex-col items-center justify-center gap-2 py-16 text-xs text-muted-foreground">
            <Loader2 className="h-5 w-5 animate-spin text-primary" />
            <span>正在从「{activeInstance?.name}」拉取任务列表...</span>
          </div>
        ) : pageTasks.length === 0 ? (
          <div className="p-10">
            <EmptyState
              title={tasks.length === 0 ? "当前下载器没有任务" : "没有匹配当前筛选条件的种子"}
              description={
                tasks.length === 0
                  ? "点击右上角「添加任务」投递磁力链接或 .torrent 文件"
                  : "尝试切换状态分组、清空搜索关键字或重置筛选条件"
              }
            >
              {tasks.length === 0 ? (
                <Button size="sm" onClick={() => setAddOpen(true)}>
                  <Plus className="mr-1.5 h-3.5 w-3.5" />
                  添加任务
                </Button>
              ) : (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    setStatusFilter("all")
                    setSearchQuery("")
                    setCategoryFilter(ALL_VALUE)
                    setTagFilter(ALL_VALUE)
                    setTrackerFilter(ALL_VALUE)
                  }}
                >
                  重置筛选
                </Button>
              )}
            </EmptyState>
          </div>
        ) : (
          <div className="divide-y divide-border">
            {pageTasks.map(task => {
              const checked = selectedHashes.has(task.info_hash)
              const meta = getTaskStateMeta(task.state)
              const paused = isTaskPaused(task)
              const pct = Math.min(100, Math.max(0, (task.progress || 0) * 100))
              const trackerHost = extractTrackerHost(task.tracker)

              return (
                <div
                  key={task.info_hash}
                  onClick={() => setInspectedHash(task.info_hash)}
                  className={cn(
                    "group cursor-pointer px-4 py-3 transition-colors hover:bg-[var(--color-surface-hover)]",
                    checked && "bg-[var(--color-surface-active)]/55",
                  )}
                >
                  {/* Desktop Row */}
                  <div className="hidden md:grid md:grid-cols-[36px_minmax(0,2.4fr)_150px_115px_135px_125px_112px] items-center gap-3">
                    <button
                      type="button"
                      onClick={e => {
                        e.stopPropagation()
                        toggleSelectOne(task.info_hash)
                      }}
                      className="flex h-5 w-5 items-center justify-center text-muted-foreground hover:text-primary cursor-pointer"
                    >
                      {checked ? <CheckSquare className="h-4 w-4 text-primary" /> : <Square className="h-4 w-4 opacity-70" />}
                    </button>

                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center gap-1.5">
                        <span className={cn("h-2 w-2 shrink-0 rounded-full", meta.dotClass)} />
                        <span className="truncate text-[13px] font-medium text-foreground group-hover:text-primary transition-colors">
                          {task.name}
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
                        {typeof task.queue_position === "number" && task.queue_position > 0 && (
                          <span className="rounded-md bg-secondary/70 px-1.5 py-0.2 font-mono text-[10px]">
                            #{task.queue_position}
                          </span>
                        )}
                        {task.force_start && (
                          <span className="rounded-md bg-amber-500/15 px-1.5 py-0.2 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                            强开
                          </span>
                        )}
                        {task.sequential_download && (
                          <span className="rounded-md bg-sky-500/15 px-1.5 py-0.2 text-[10px] font-medium text-sky-600 dark:text-sky-400">
                            顺序
                          </span>
                        )}
                        {task.category && (
                          <span className="rounded-md bg-secondary px-1.5 py-0.2 text-[10.5px] font-medium text-foreground/80">
                            {task.category}
                          </span>
                        )}
                        {(task.tags || []).slice(0, 3).map(tg => (
                          <span
                            key={tg}
                            className="rounded-md border border-border bg-background/60 px-1.5 py-0.2 text-[10.5px]"
                          >
                            #{tg}
                          </span>
                        ))}
                        {(task.tags?.length || 0) > 3 && (
                          <span className="text-[10.5px]">+{(task.tags?.length || 0) - 3}</span>
                        )}
                        {trackerHost && <span className="truncate max-w-[160px] opacity-80">{trackerHost}</span>}
                        <span className="truncate max-w-[220px] font-mono opacity-65">{task.save_path}</span>
                      </div>
                      {task.error_message && (
                        <div className="truncate text-[11px] text-destructive">{task.error_message}</div>
                      )}
                    </div>

                    <div className="space-y-1.5">
                      <div className="flex items-center justify-between gap-1.5">
                        <Badge variant={meta.badgeVariant} className="px-1.5 py-0 text-[10px]">
                          {meta.label}
                        </Badge>
                        <span className="font-mono text-[11.5px] font-medium tabular-nums">{pct.toFixed(1)}%</span>
                      </div>
                      <div className="h-1.5 w-full overflow-hidden rounded-full bg-secondary">
                        <div className={cn("h-full rounded-full transition-all", meta.barClass)} style={{ width: `${pct}%` }} />
                      </div>
                      {task.eta && task.eta > 0 && task.eta < 8640000 ? (
                        <div className="text-[10.5px] text-muted-foreground tabular-nums">剩余 {formatETA(task.eta)}</div>
                      ) : null}
                    </div>

                    <div className="text-right font-mono text-xs tabular-nums">
                      <div className="font-medium text-foreground">{formatBytes(task.total_size)}</div>
                      <div className="text-[10.5px] text-muted-foreground">已下 {formatBytes(task.downloaded_bytes)}</div>
                    </div>

                    <div className="text-right font-mono text-xs tabular-nums">
                      <div className={task.download_speed > 0 ? "font-medium text-primary" : "text-muted-foreground/70"}>
                        ↓ {formatSpeed(task.download_speed)}
                      </div>
                      <div className={task.upload_speed > 0 ? "text-[11px] font-medium text-emerald-600 dark:text-emerald-400" : "text-[11px] text-muted-foreground/70"}>
                        ↑ {formatSpeed(task.upload_speed)}
                      </div>
                    </div>

                    <div className="text-right font-mono text-xs tabular-nums">
                      <div className="font-medium text-foreground">{(task.ratio || 0).toFixed(2)}</div>
                      <div className="text-[10.5px] text-muted-foreground">{formatDuration(task.seeding_time_sec)}</div>
                    </div>

                    <div
                      className="flex items-center justify-end gap-1"
                      onClick={e => e.stopPropagation()}
                    >
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="h-7.5 w-7.5"
                        disabled={busyAction !== null}
                        onClick={() => void runBatchAction(paused ? "resume" : "pause", [task.info_hash])}
                        title={paused ? "开始/恢复" : "暂停"}
                      >
                        {paused ? <Play className="h-3.5 w-3.5 text-primary" /> : <Pause className="h-3.5 w-3.5" />}
                      </Button>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="h-7.5 w-7.5 text-muted-foreground hover:text-destructive"
                        disabled={busyAction !== null}
                        onClick={() => setDeleteTargets([task])}
                        title="删除任务"
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="h-7.5 w-7.5 text-muted-foreground group-hover:text-foreground"
                        onClick={() => setInspectedHash(task.info_hash)}
                        title="查看详情与文件"
                      >
                        <ChevronRight className="h-4 w-4" />
                      </Button>
                    </div>
                  </div>

                  {/* Mobile Card Row */}
                  <div className="space-y-2 md:hidden">
                    <div className="flex items-start gap-2.5">
                      <button
                        type="button"
                        onClick={e => {
                          e.stopPropagation()
                          toggleSelectOne(task.info_hash)
                        }}
                        className="mt-0.5 shrink-0 text-muted-foreground"
                      >
                        {checked ? <CheckSquare className="h-4 w-4 text-primary" /> : <Square className="h-4 w-4" />}
                      </button>
                      <div className="min-w-0 flex-1 space-y-1">
                        <div className="line-clamp-2 break-all text-[13px] font-medium text-foreground">
                          {task.name}
                        </div>
                        <div className="flex w-full items-center gap-1.5 overflow-x-auto no-scrollbar pb-0.5 sm:w-auto sm:flex-wrap sm:overflow-visible sm:pb-0">
                          <Badge variant={meta.badgeVariant} className="px-1.5 py-0 text-[10px]">
                            {meta.label}
                          </Badge>
                          <span className="font-mono text-[11px] font-medium tabular-nums">{pct.toFixed(1)}%</span>
                          {task.category && (
                            <span className="rounded bg-secondary px-1.5 py-0.2 text-[10px]">{task.category}</span>
                          )}
                          {trackerHost && (
                            <span className="truncate max-w-[140px] text-[10.5px] text-muted-foreground">{trackerHost}</span>
                          )}
                        </div>
                      </div>
                      <div className="flex shrink-0 items-center gap-0.5" onClick={e => e.stopPropagation()}>
                        <Button
                          size="icon-sm"
                          variant="ghost"
                          className="h-7 w-7"
                          onClick={() => void runBatchAction(paused ? "resume" : "pause", [task.info_hash])}
                        >
                          {paused ? <Play className="h-3.5 w-3.5 text-primary" /> : <Pause className="h-3.5 w-3.5" />}
                        </Button>
                        <Button
                          size="icon-sm"
                          variant="ghost"
                          className="h-7 w-7 text-muted-foreground hover:text-destructive"
                          onClick={() => setDeleteTargets([task])}
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </Button>
                      </div>
                    </div>

                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-secondary">
                      <div className={cn("h-full rounded-full", meta.barClass)} style={{ width: `${pct}%` }} />
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[11px] text-muted-foreground tabular-nums">
                      <span>
                        {formatBytes(task.downloaded_bytes)} / {formatBytes(task.total_size)} · 率 {(task.ratio || 0).toFixed(2)}
                      </span>
                      <span>
                        ↓ {formatSpeed(task.download_speed)} · ↑ {formatSpeed(task.upload_speed)}
                      </span>
                    </div>
                  </div>
                </div>
              )
            })}
          </div>
        )}

        {/* Pagination */}
        {filteredTasks.length > 0 && (
          <div className="border-t border-border px-4 pb-3.5">
            <Pagination
              page={safePage}
              totalPages={totalPages}
              totalItems={filteredTasks.length}
              pageSize={pageSize}
              pageSizeOptions={[25, 50, 100]}
              onPageChange={setPage}
              onPageSizeChange={size => {
                setPageSize(size)
                setPage(1)
              }}
            />
          </div>
        )}
      </Card>

      {/* Modals & Detail Drawer */}
      {activeInstance && (
        <>
          <AddTorrentDialog
            open={addOpen}
            onOpenChange={setAddOpen}
            downloaderId={activeInstance.id}
            downloaderName={activeInstance.name}
            downloaderType={activeInstance.type}
            defaultSavePath={status?.default_save_path || String(activeInstance.extra?.default_save_path || "")}
            existingCategories={summary.categories}
            onSubmitted={() => void loadDownloaderData(activeInstance.id, true)}
          />

          <GlobalLimitsDialog
            open={limitsOpen}
            onOpenChange={setLimitsOpen}
            downloaderId={activeInstance.id}
            downloaderName={activeInstance.name}
            downloaderType={activeInstance.type}
            initialLimits={limits}
            onSaved={next => setLimits(next)}
          />

          <TorrentDetailDrawer
            open={Boolean(inspectedTask)}
            onClose={() => setInspectedHash(null)}
            downloaderId={activeInstance.id}
            downloaderType={activeInstance.type}
            task={inspectedTask}
            existingCategories={summary.categories}
            onActionDone={() => void loadDownloaderData(activeInstance.id, true)}
            onRequestMove={t => setMoveTargets([t])}
            onRequestDelete={t => setDeleteTargets([t])}
          />
        </>
      )}

      <MoveLocationDialog
        open={Boolean(moveTargets && moveTargets.length > 0)}
        onOpenChange={open => {
          if (!open) setMoveTargets(null)
        }}
        count={moveTargets?.length || 0}
        initialPath={moveTargets?.[0]?.save_path || status?.default_save_path || ""}
        busy={busyAction === "move"}
        onConfirm={handleConfirmMove}
      />

      <OrganizeTasksDialog
        open={organizeOpen}
        onOpenChange={setOrganizeOpen}
        count={selectedHashes.size}
        isQB={isQB}
        existingCategories={summary.categories}
        existingTags={summary.tags}
        busy={busyAction === "organize"}
        onApplyCategory={handleApplyBatchCategory}
        onApplyTags={handleApplyBatchTags}
      />

      <DeleteTasksDialog
        open={Boolean(deleteTargets && deleteTargets.length > 0)}
        onOpenChange={open => {
          if (!open) setDeleteTargets(null)
        }}
        names={(deleteTargets || []).map(t => t.name)}
        busy={busyAction === "delete"}
        onConfirm={handleConfirmDelete}
      />

      <ReplaceTrackerDialog
        open={replaceTrackerOpen}
        onOpenChange={setReplaceTrackerOpen}
        allTasks={tasks}
        selectedHashes={Array.from(selectedHashes)}
        busy={busyAction === "replace-tracker"}
        onConfirm={handleReplaceTrackers}
      />

      <BatchStrategyDialog
        open={strategyOpen}
        onOpenChange={setStrategyOpen}
        count={selectedHashes.size}
        isQB={isQB}
        busy={busyAction === "strategy"}
        onApplyOption={handleApplyBatchOption}
        onQueueAction={handleBatchQueueAction}
        onApplyShareLimits={handleApplyBatchShareLimits}
      />
    </div>
  )
}
