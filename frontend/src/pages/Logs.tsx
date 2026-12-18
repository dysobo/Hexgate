import { useEffect, useState, useRef, useCallback, useMemo } from "react"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { Pagination } from "@/components/ui/pagination"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { useToast } from "@/lib/toast"
import { apiFetch, cn, copyText } from "@/lib/utils"
import {
  Activity,
  ArrowDown,
  ArrowRight,
  ArrowUp,
  Bug,
  Check,
  ChevronRight,
  Copy,
  FileJson,
  Maximize2,
  Minimize2,
  Pause,
  Play,
  RotateCcw,
  ScrollText,
  Search,
  SlidersHorizontal,
  Sparkles,
  Trash2,
  X,
} from "lucide-react"
import {
  DEFAULT_LOG_SEARCH_DAYS,
  LOG_DOMAIN_CHANNELS,
  LOG_PAGE_SIZE,
  LOG_SEARCH_WINDOWS,
  buildLogViewModel,
  formatClockTime,
  formatEntryForCopy,
  formatFullTimestamp,
  formatRelativeTime,
  formatShortPathFlow,
  getCategoryStyle,
  groupEntriesByDay,
  logFilterKey,
  normalizeCategory,
  normalizeLogLevel,
  orderEntriesForDisplay,
  resolveChannelCategoryQuery,
  sameLogEntries,
  type LogDensity,
  type LogDomainChannelId,
  type LogEntry,
  type LogResponse,
  type LogSortOrder,
} from "./logsView"
import {
  EvidenceInspectorBody,
  HighlightText,
} from "./logs/LogEvidenceInspector"
import { levelVisuals, pillToneClass } from "./logs/logVisuals"

const SORT_STORAGE_KEY = "hexgate.logs.sortOrder"
const DENSITY_STORAGE_KEY = "hexgate.logs.density"

type LevelScope = "" | "warn,error" | "success" | "info"

function readStoredSort(): LogSortOrder {
  try {
    return localStorage.getItem(SORT_STORAGE_KEY) === "oldest" ? "oldest" : "newest"
  } catch {
    return "newest"
  }
}

function readStoredDensity(): LogDensity {
  try {
    return localStorage.getItem(DENSITY_STORAGE_KEY) === "comfortable" ? "comfortable" : "compact"
  } catch {
    return "compact"
  }
}

function entryRowKey(entry: LogEntry): string {
  return typeof entry.id === "number"
    ? `log-${entry.id}`
    : `${entry.time}-${entry.level}-${entry.category}-${entry.message}`
}

export default function LogsPage() {
  const { toast } = useToast()

  const [entries, setEntries] = useState<LogEntry[]>([])
  const [pendingEntries, setPendingEntries] = useState<LogEntry[]>([])
  const [paused, setPaused] = useState(false)
  const [levelScope, setLevelScope] = useState<LevelScope>("")
  const [channelId, setChannelId] = useState<LogDomainChannelId>("all")
  const [subCategory, setSubCategory] = useState("")
  const [search, setSearch] = useState("")
  const [searchInput, setSearchInput] = useState("")
  const [searchDays, setSearchDays] = useState(DEFAULT_LOG_SEARCH_DAYS)
  const [sortOrder, setSortOrder] = useState<LogSortOrder>(readStoredSort)
  const [density, setDensity] = useState<LogDensity>(readStoredDensity)
  const [fullscreen, setFullscreen] = useState(false)
  const [toolsDialogOpen, setToolsDialogOpen] = useState(false)
  const [clearDialogOpen, setClearDialogOpen] = useState(false)
  const [clearing, setClearing] = useState(false)
  const [exporting, setExporting] = useState(false)

  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [isDesktop, setIsDesktop] = useState<boolean>(() =>
    typeof window !== "undefined" ? window.innerWidth >= 1024 : true,
  )
  const [rawJsonOpenKey, setRawJsonOpenKey] = useState<string | null>(null)
  const [copiedKey, setCopiedKey] = useState<string | null>(null)
  const [categories, setCategories] = useState<string[]>([])
  const [levelCounts, setLevelCounts] = useState<Record<string, number>>({})
  const [debug115Enabled, setDebug115Enabled] = useState(false)
  const [page, setPage] = useState(1)
  const [totalPages, setTotalPages] = useState(1)
  const [total, setTotal] = useState(0)

  const containerRef = useRef<HTMLDivElement>(null)
  const searchTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const atLiveEdgeRef = useRef(true)
  const sortOrderRef = useRef<LogSortOrder>(sortOrder)
  const logsFetchInFlightRef = useRef(false)
  const pendingRefetchRef = useRef(false)
  const fetchLogsRef = useRef<() => Promise<void>>(() => Promise.resolve())
  const totalsSeqRef = useRef(0)
  const navSeqRef = useRef(0)
  const latestLogIdRef = useRef(0)
  const needsFullFetchRef = useRef(true)
  const requestSeqRef = useRef(0)
  const currentFilterKeyRef = useRef(logFilterKey("", "", "", 1, false, DEFAULT_LOG_SEARCH_DAYS))
  const entriesRef = useRef<LogEntry[]>([])
  const pendingRef = useRef<LogEntry[]>([])

  const categoryQuery = useMemo(
    () => resolveChannelCategoryQuery(channelId, subCategory),
    [channelId, subCategory],
  )

  useEffect(() => {
    entriesRef.current = entries
  }, [entries])

  useEffect(() => {
    pendingRef.current = pendingEntries
  }, [pendingEntries])

  useEffect(() => {
    sortOrderRef.current = sortOrder
    try {
      localStorage.setItem(SORT_STORAGE_KEY, sortOrder)
    } catch {
      // ignore
    }
  }, [sortOrder])

  useEffect(() => {
    try {
      localStorage.setItem(DENSITY_STORAGE_KEY, density)
    } catch {
      // ignore
    }
  }, [density])

  const scrollToLiveEdge = useCallback((order: LogSortOrder = sortOrderRef.current) => {
    const el = containerRef.current
    if (!el) return
    if (order === "newest") {
      el.scrollTop = 0
    } else {
      el.scrollTop = el.scrollHeight
    }
    atLiveEdgeRef.current = true
  }, [])

  const fetchDebug115Status = useCallback(async () => {
    try {
      const res = await apiFetch("/api/debug/115")
      if (!res.ok) return
      const data = await res.json()
      setDebug115Enabled(Boolean(data.enabled))
    } catch {
      // ignore
    }
  }, [])

  const setDebug115 = useCallback(
    async (next: boolean) => {
      try {
        const res = await apiFetch("/api/debug/115", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ enabled: next }),
        })
        if (!res.ok) {
          const data = await res.json().catch(() => ({}))
          throw new Error(data.error || `HTTP ${res.status}`)
        }
        setDebug115Enabled(next)
        toast({ text: next ? "已开启 115 接口详细调试" : "已关闭 115 接口详细调试", variant: "info" })
      } catch {
        toast({ text: "切换 115 调试状态失败", variant: "error" })
      }
    },
    [toast],
  )

  const fetchCategories = useCallback(async () => {
    try {
      const res = await apiFetch("/api/logs/categories")
      if (!res.ok) return
      const data = await res.json()
      setCategories(data.categories || [])
    } catch {
      // ignore
    }
  }, [])

  const buildLogParams = useCallback(
    (includeTotal: boolean) => {
      const params = new URLSearchParams()
      if (levelScope) params.set("level", levelScope)
      if (categoryQuery) params.set("category", categoryQuery)
      if (search) {
        params.set("search", search)
        params.set("days", searchDays)
      }
      params.set("limit", String(LOG_PAGE_SIZE))
      if (!includeTotal) params.set("include_total", "false")
      return params
    },
    [levelScope, categoryQuery, search, searchDays],
  )

  const fetchLogTotals = useCallback(async () => {
    const seq = ++totalsSeqRef.current
    const params = buildLogParams(true)
    try {
      const res = await apiFetch(`/api/logs?${params}`)
      const data: LogResponse = await res.json()
      if (seq !== totalsSeqRef.current) return
      setTotal(data.total || 0)
      setTotalPages(data.total_pages || 1)
      if (data.level_counts) {
        setLevelCounts(data.level_counts)
      }
    } catch {
      // ignore
    }
  }, [buildLogParams])

  const loadLogs = useCallback(async (params: URLSearchParams): Promise<LogResponse> => {
    const res = await apiFetch(`/api/logs?${params}`)
    return (await res.json()) as LogResponse
  }, [])

  const isCurrentLogRequest = useCallback((requestKey: string, seq: number) => {
    return seq === requestSeqRef.current && requestKey === currentFilterKeyRef.current
  }, [])

  const applyFullEntries = useCallback((nextEntries: LogEntry[]) => {
    setPendingEntries([])
    setEntries(prev => (sameLogEntries(prev, nextEntries) ? prev : nextEntries))
  }, [])

  const applyIncrementalEntries = useCallback((nextEntries: LogEntry[]) => {
    const knownIds = new Set<number>()
    for (const e of entriesRef.current) {
      if (typeof e.id === "number") knownIds.add(e.id)
    }
    for (const e of pendingRef.current) {
      if (typeof e.id === "number") knownIds.add(e.id)
    }
    const fresh = nextEntries.filter(e => typeof e.id !== "number" || !knownIds.has(e.id))
    if (fresh.length === 0) return

    setTotal(prev => prev + fresh.length)
    setLevelCounts(prev => {
      const next = { ...prev }
      for (const item of fresh) {
        const lvl = normalizeLogLevel(item.level)
        next[lvl] = (next[lvl] || 0) + 1
      }
      return next
    })

    if (atLiveEdgeRef.current) {
      setEntries(prev => [...fresh, ...prev].slice(0, LOG_PAGE_SIZE))
      if (sortOrderRef.current === "oldest") {
        requestAnimationFrame(() => {
          if (containerRef.current && atLiveEdgeRef.current) {
            containerRef.current.scrollTop = containerRef.current.scrollHeight
          }
        })
      }
    } else {
      setPendingEntries(prev => [...fresh, ...prev].slice(0, LOG_PAGE_SIZE))
    }
  }, [])

  const flushPendingEntries = useCallback(() => {
    if (pendingRef.current.length > 0) {
      const incoming = pendingRef.current
      setPendingEntries([])
      setEntries(prev => [...incoming, ...prev].slice(0, LOG_PAGE_SIZE))
    }
    requestAnimationFrame(() => scrollToLiveEdge(sortOrderRef.current))
  }, [scrollToLiveEdge])

  const fetchLogs = useCallback(async () => {
    if (paused) return
    if (page > 1) return
    if (typeof document !== "undefined" && document.hidden) return
    if (logsFetchInFlightRef.current) {
      pendingRefetchRef.current = true
      return
    }
    logsFetchInFlightRef.current = true
    pendingRefetchRef.current = false

    const requestKey = logFilterKey(levelScope, categoryQuery, search, page, paused, searchDays)
    const seq = ++requestSeqRef.current

    try {
      const incremental = !needsFullFetchRef.current && latestLogIdRef.current > 0 && !search
      const params = buildLogParams(false)
      if (incremental) params.set("after_id", String(latestLogIdRef.current))

      let data = await loadLogs(params)
      if (!isCurrentLogRequest(requestKey, seq)) return

      if (incremental && data.truncated) {
        needsFullFetchRef.current = true
        latestLogIdRef.current = 0
        const fullParams = buildLogParams(false)
        data = await loadLogs(fullParams)
        if (!isCurrentLogRequest(requestKey, seq)) return
        if (typeof data.latest_id === "number" && data.latest_id > 0) {
          latestLogIdRef.current = data.latest_id
        }
        needsFullFetchRef.current = false
        applyFullEntries(data.entries || [])
        setPage(1)
        return
      }

      if (typeof data.latest_id === "number" && data.latest_id > 0) {
        latestLogIdRef.current = data.latest_id
      }
      needsFullFetchRef.current = false

      const nextEntries = data.entries || []
      if (incremental) {
        applyIncrementalEntries(nextEntries)
        return
      }

      applyFullEntries(nextEntries)
      setPage(1)
    } catch {
      // ignore transient polling errors
    } finally {
      logsFetchInFlightRef.current = false
      if (pendingRefetchRef.current) {
        pendingRefetchRef.current = false
        setTimeout(() => {
          void fetchLogsRef.current()
        }, 0)
      }
    }
  }, [
    buildLogParams,
    paused,
    page,
    levelScope,
    categoryQuery,
    search,
    searchDays,
    loadLogs,
    isCurrentLogRequest,
    applyFullEntries,
    applyIncrementalEntries,
  ])

  useEffect(() => {
    fetchLogsRef.current = fetchLogs
  }, [fetchLogs])

  const navigateToPage = useCallback(
    async (newPage: number) => {
      if (newPage < 1) return
      const seq = ++navSeqRef.current
      setPage(newPage)
      setSelectedKey(null)
      setPendingEntries([])

      if (newPage === 1) {
        setPaused(false)
        requestAnimationFrame(() => scrollToLiveEdge(sortOrderRef.current))
        return
      }

      setPaused(true)
      const params = buildLogParams(true)
      params.set("page", String(newPage))

      try {
        const res = await apiFetch(`/api/logs?${params}`)
        const data: LogResponse = await res.json()
        if (seq !== navSeqRef.current) return
        const nextEntries = data.entries || []
        setEntries(prev => (sameLogEntries(prev, nextEntries) ? prev : nextEntries))
        setTotal(data.total || 0)
        setTotalPages(data.total_pages || 1)
        if (data.level_counts) {
          setLevelCounts(data.level_counts)
        }
        if (containerRef.current) {
          containerRef.current.scrollTop = 0
        }
      } catch {
        // ignore
      }
    },
    [buildLogParams, scrollToLiveEdge],
  )

  useEffect(() => {
    needsFullFetchRef.current = true
    latestLogIdRef.current = 0
    currentFilterKeyRef.current = logFilterKey(levelScope, categoryQuery, search, page, paused, searchDays)
    requestSeqRef.current++
  }, [levelScope, categoryQuery, search, page, paused, searchDays])

  useEffect(() => {
    const start = setTimeout(fetchLogs, 0)
    const t = setInterval(fetchLogs, 2000)
    return () => {
      clearTimeout(start)
      clearInterval(t)
    }
  }, [fetchLogs])

  useEffect(() => {
    const handleVisibilityChange = () => {
      if (document.hidden) return
      needsFullFetchRef.current = true
      latestLogIdRef.current = 0
      void fetchLogs()
    }
    document.addEventListener("visibilitychange", handleVisibilityChange)
    return () => document.removeEventListener("visibilitychange", handleVisibilityChange)
  }, [fetchLogs])

  useEffect(() => {
    const start = setTimeout(fetchLogTotals, 0)
    const t = setInterval(fetchLogTotals, 15000)
    return () => {
      clearTimeout(start)
      clearInterval(t)
    }
  }, [fetchLogTotals])

  useEffect(() => {
    navSeqRef.current += 1
    setPage(1)
    setPaused(false)
  }, [levelScope, categoryQuery, search, searchDays])

  useEffect(() => {
    const start = setTimeout(fetchCategories, 0)
    const t = setInterval(fetchCategories, 15000)
    return () => {
      clearTimeout(start)
      clearInterval(t)
    }
  }, [fetchCategories])

  useEffect(() => {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") return
    const mq = window.matchMedia("(min-width: 1024px)")
    const onChange = () => setIsDesktop(mq.matches)
    onChange()
    mq.addEventListener("change", onChange)
    return () => mq.removeEventListener("change", onChange)
  }, [])

  useEffect(() => {
    const start = setTimeout(fetchDebug115Status, 0)
    return () => clearTimeout(start)
  }, [fetchDebug115Status])

  const renderedEntries = useMemo(
    () => orderEntriesForDisplay(entries, sortOrder),
    [entries, sortOrder],
  )

  const dayGroups = useMemo(() => groupEntriesByDay(renderedEntries), [renderedEntries])

  const selectedIndex = useMemo(() => {
    if (!selectedKey) return -1
    return renderedEntries.findIndex(e => entryRowKey(e) === selectedKey)
  }, [renderedEntries, selectedKey])

  const selectedEntry = selectedIndex >= 0 ? renderedEntries[selectedIndex] : null
  const selectedVm = useMemo(
    () => (selectedEntry ? buildLogViewModel(selectedEntry) : null),
    [selectedEntry],
  )

  // 键盘导航：↑ / ↓ 切换检视条目，Esc 关闭检视台或退出全屏
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null
      const inEditable =
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "SELECT" ||
          target.isContentEditable)

      if (e.key === "Escape") {
        if (selectedKey) {
          setSelectedKey(null)
        } else if (fullscreen) {
          setFullscreen(false)
        }
        return
      }
      if (inEditable || !selectedKey || renderedEntries.length === 0) return
      if (e.key === "ArrowDown" && selectedIndex >= 0 && selectedIndex < renderedEntries.length - 1) {
        e.preventDefault()
        setSelectedKey(entryRowKey(renderedEntries[selectedIndex + 1]))
      } else if (e.key === "ArrowUp" && selectedIndex > 0) {
        e.preventDefault()
        setSelectedKey(entryRowKey(renderedEntries[selectedIndex - 1]))
      }
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [fullscreen, selectedKey, selectedIndex, renderedEntries])

  const handleScroll = () => {
    const el = containerRef.current
    if (!el) return
    if (sortOrder === "newest") {
      const atTop = el.scrollTop < 24
      atLiveEdgeRef.current = atTop
      if (atTop && pendingRef.current.length > 0) {
        flushPendingEntries()
      }
    } else {
      const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40
      atLiveEdgeRef.current = atBottom
      if (atBottom && pendingRef.current.length > 0) {
        flushPendingEntries()
      }
    }
  }

  const handleSearchInput = (value: string) => {
    setSearchInput(value)
    if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
    searchTimerRef.current = setTimeout(() => setSearch(value.trim()), 250)
  }

  const applyInstantSearch = (value: string) => {
    if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
    setSearchInput(value)
    setSearch(value.trim())
  }

  const handleCopy = async (key: string, text: string) => {
    try {
      await copyText(text)
      setCopiedKey(key)
      setTimeout(() => setCopiedKey(prev => (prev === key ? null : prev)), 1800)
      toast({ text: "已复制到剪贴板", variant: "success" })
    } catch {
      toast({ text: "复制失败", variant: "error" })
    }
  }

  const handleClearConfirm = async () => {
    setClearing(true)
    try {
      const res = await apiFetch("/api/logs/clear", { method: "POST" })
      if (!res.ok) {
        const data = await res.json().catch(() => ({}))
        throw new Error(data.error || `HTTP ${res.status}`)
      }
      setEntries([])
      setPendingEntries([])
      setTotal(0)
      setTotalPages(1)
      setPage(1)
      setLevelCounts({})
      setSelectedKey(null)
      setClearDialogOpen(false)
      setToolsDialogOpen(false)
      needsFullFetchRef.current = true
      latestLogIdRef.current = 0
      toast({ text: "活动日志已清空", variant: "success" })
    } catch {
      toast({ text: "清空日志失败", variant: "error" })
    } finally {
      setClearing(false)
    }
  }

  const handleExport = async (format: "text" | "json" = "text") => {
    setExporting(true)
    try {
      const params = new URLSearchParams()
      if (levelScope) params.set("level", levelScope)
      if (categoryQuery) params.set("category", categoryQuery)
      if (search) {
        params.set("search", search)
        params.set("days", searchDays)
      }
      params.set("format", format)
      const res = await apiFetch(`/api/logs/export?${params}`)
      if (!res.ok) throw new Error("export failed")
      const blob = await res.blob()
      const url = URL.createObjectURL(blob)
      const a = document.createElement("a")
      const stamp = new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19)
      a.href = url
      a.download = `hexgate-logs-${stamp}.${format === "json" ? "json" : "log"}`
      document.body.appendChild(a)
      a.click()
      a.remove()
      URL.revokeObjectURL(url)
      toast({ text: format === "json" ? "JSON 日志快照已导出" : "叙事日志已导出", variant: "success" })
    } catch {
      toast({ text: "导出日志失败", variant: "error" })
    } finally {
      setExporting(false)
    }
  }

  const activeChannel = useMemo(
    () => LOG_DOMAIN_CHANNELS.find(c => c.id === channelId) || LOG_DOMAIN_CHANNELS[0],
    [channelId],
  )

  const knownCategories = useMemo(
    () =>
      new Set(
        (categories.length > 0 ? categories : entries.map(e => e.category))
          .filter(Boolean)
          .map(normalizeCategory),
      ),
    [categories, entries],
  )

  const channelSubCategories = useMemo(() => {
    if (activeChannel.categories.length <= 1) return []
    const present = activeChannel.categories.filter(c => knownCategories.has(c))
    return present.length > 0 ? present : activeChannel.categories
  }, [activeChannel, knownCategories])

  const hasActiveFilters = Boolean(levelScope || channelId !== "all" || subCategory || search)

  const resetAllFilters = () => {
    if (searchTimerRef.current) clearTimeout(searchTimerRef.current)
    setLevelScope("")
    setChannelId("all")
    setSubCategory("")
    setSearchInput("")
    setSearch("")
    setSearchDays(DEFAULT_LOG_SEARCH_DAYS)
  }

  const problemCount = (levelCounts.error || 0) + (levelCounts.warn || 0)
  const rangeStart = total === 0 ? 0 : (page - 1) * LOG_PAGE_SIZE + 1
  const rangeEnd = total === 0 ? 0 : Math.min(page * LOG_PAGE_SIZE, total)

  const handleSelectChannel = (nextChannel: LogDomainChannelId) => {
    setChannelId(nextChannel)
    setSubCategory("")
  }

  return (
    <div
      className={cn(
        "flex flex-col gap-3",
        fullscreen && "fixed inset-0 z-[1010] bg-background p-4 sm:p-5",
      )}
    >
      {/* 顶栏：Mediary 极简标题与克制操作栏 */}
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <h1 className="text-[22px] sm:text-[26px] font-bold tracking-[-0.03em] text-foreground">
            系统日志
          </h1>

          {page > 1 ? (
            <button
              type="button"
              onClick={() => void navigateToPage(1)}
              className="inline-flex items-center gap-1.5 rounded-full border border-border bg-card px-2.5 py-0.5 text-[11px] font-medium text-muted-foreground hover:text-foreground transition-colors"
              title="返回第 1 页并恢复实时追踪"
            >
              <span className="h-1.5 w-1.5 rounded-full bg-muted-foreground" />
              历史第 {page} 页 · 回实时
            </button>
          ) : paused ? (
            <button
              type="button"
              onClick={() => setPaused(false)}
              className="inline-flex items-center gap-1.5 rounded-full border border-warning/30 bg-warning/10 px-2.5 py-0.5 text-[11px] font-medium text-warning hover:bg-warning/15 transition-colors"
              title="点击恢复实时更新"
            >
              <span className="h-1.5 w-1.5 rounded-full bg-warning" />
              已暂停
            </button>
          ) : (
            <span className="inline-flex items-center gap-1.5 rounded-full border border-success/30 bg-success/10 px-2.5 py-0.5 text-[11px] font-medium text-success">
              <span className="h-1.5 w-1.5 rounded-full bg-success animate-pulse" />
              实时流
            </span>
          )}

          {debug115Enabled && (
            <button
              type="button"
              onClick={() => setToolsDialogOpen(true)}
              className="inline-flex items-center gap-1 rounded-full border border-warning/35 bg-warning/12 px-2 py-0.5 text-[11px] font-medium text-warning hover:bg-warning/18 transition-colors"
              title="115 详细调试已开启，点击管理"
            >
              <Bug className="h-3 w-3" />
              115 调试中
            </button>
          )}

          <span className="hidden sm:inline text-xs text-muted-foreground tabular-nums">
            共 {total.toLocaleString()} 条
          </span>
        </div>

        <div className="flex items-center gap-1.5">
          <Button
            variant={paused ? "secondary" : "outline"}
            size="xs"
            className={cn("rounded-full", paused && "bg-primary/14 text-primary hover:bg-primary/20")}
            onClick={() => {
              if (paused && page > 1) {
                void navigateToPage(1)
              } else {
                setPaused(!paused)
              }
            }}
          >
            {paused ? (
              <>
                <Play className="mr-1.5 h-3.5 w-3.5" />
                继续
              </>
            ) : (
              <>
                <Pause className="mr-1.5 h-3.5 w-3.5" />
                暂停
              </>
            )}
          </Button>

          <Button
            variant="outline"
            size="xs"
            className="rounded-full"
            onClick={() => setFullscreen(prev => !prev)}
            title={fullscreen ? "退出全屏 (Esc)" : "全屏专注"}
            aria-label={fullscreen ? "退出全屏" : "全屏专注"}
          >
            {fullscreen ? <Minimize2 className="h-3.5 w-3.5" /> : <Maximize2 className="h-3.5 w-3.5" />}
          </Button>

          <Button
            variant={debug115Enabled ? "secondary" : "outline"}
            size="xs"
            className="rounded-full"
            onClick={() => setToolsDialogOpen(true)}
            title="导出日志、视图偏好、115 调试与清理"
          >
            <SlidersHorizontal className="mr-1.5 h-3.5 w-3.5" />
            <span className="hidden sm:inline">工具与导出</span>
          </Button>
        </div>
      </div>

      {/* 聚焦控制面：状态分段 + 搜索 + 领域频道 */}
      <div className="rounded-[18px] border border-border bg-card p-3 sm:p-3.5 shadow-[var(--hg-shadow-card)] space-y-2.5">
        <div className="flex flex-wrap items-center gap-2">
          <SegmentedControl<LevelScope>
            value={levelScope}
            onChange={setLevelScope}
            className="w-fit"
            options={[
              { value: "", label: "全部" },
              {
                value: "warn,error",
                label: (
                  <span className="inline-flex items-center gap-1.5">
                    <span>异常</span>
                    {problemCount > 0 && (
                      <span className="rounded-full bg-destructive/15 px-1.5 py-0 font-mono text-[10px] font-semibold tabular-nums text-destructive">
                        {problemCount > 999 ? "999+" : problemCount}
                      </span>
                    )}
                  </span>
                ),
              },
              { value: "success", label: "完成" },
              { value: "info", label: "动态" },
            ]}
          />

          <div className="flex w-full min-w-0 items-center gap-2 sm:w-auto sm:flex-1">
            <div className="relative min-w-0 flex-1">
              <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                placeholder="搜索叙事内容、文件名、路径、用户、IP..."
                value={searchInput}
                onChange={e => handleSearchInput(e.target.value)}
                className="h-9 sm:h-8 pl-8 pr-8 text-xs"
              />
              {searchInput && (
                <button
                  type="button"
                  onClick={() => applyInstantSearch("")}
                  className="absolute right-2 top-1/2 -translate-y-1/2 rounded p-0.5 text-muted-foreground hover:text-foreground"
                  aria-label="清除搜索"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>

            {Boolean(searchInput.trim() || search) && (
              <Select value={searchDays} onValueChange={setSearchDays}>
                <SelectTrigger
                  className="h-9 sm:h-8 w-[96px] shrink-0 text-xs"
                  title="搜索时间范围"
                  aria-label="搜索时间范围"
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {LOG_SEARCH_WINDOWS.map(opt => (
                    <SelectItem key={opt.value} value={opt.value}>
                      {opt.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </div>

          {hasActiveFilters && (
            <Button
              variant="ghost"
              size="xs"
              onClick={resetAllFilters}
              className="text-xs text-muted-foreground"
            >
              <RotateCcw className="mr-1 h-3 w-3" />
              重置
            </Button>
          )}
        </div>

        {/* 领域频道切换 + 子分类微钻取 */}
        <div className="flex flex-wrap items-center gap-1.5">
          <div className="no-scrollbar flex max-w-full items-center gap-1 overflow-x-auto">
            {LOG_DOMAIN_CHANNELS.map(ch => {
              const active = channelId === ch.id && !subCategory
              const inChannel = channelId === ch.id
              return (
                <button
                  key={ch.id}
                  type="button"
                  onClick={() => handleSelectChannel(ch.id)}
                  className={cn(
                    "inline-flex h-7 shrink-0 items-center rounded-full px-3 text-[12px] font-medium transition-all cursor-pointer",
                    active
                      ? "bg-[var(--mdy-btn-primary)] text-[var(--mdy-btn-on-primary)] shadow-[0_2px_10px_color-mix(in_srgb,var(--mdy-btn-primary)_28%,transparent)]"
                      : inChannel
                        ? "bg-primary/14 text-primary border border-primary/25"
                        : "bg-secondary/75 text-muted-foreground hover:bg-secondary hover:text-foreground",
                  )}
                >
                  {ch.label}
                </button>
              )
            })}
          </div>

          {channelSubCategories.length > 0 && (
            <>
              <div className="hidden sm:block h-4 w-px bg-border mx-1" />
              <div className="no-scrollbar flex min-w-0 max-w-full items-center gap-1 overflow-x-auto">
                {channelSubCategories.map(cat => {
                  const style = getCategoryStyle(cat)
                  const active = subCategory === cat
                  return (
                    <button
                      key={cat}
                      type="button"
                      onClick={() => setSubCategory(active ? "" : cat)}
                      className={cn(
                        "inline-flex h-6 shrink-0 items-center rounded-md border px-2 text-[11px] font-medium transition-colors cursor-pointer",
                        active
                          ? style.color
                          : "border-transparent bg-muted/50 text-muted-foreground hover:bg-muted hover:text-foreground",
                      )}
                    >
                      {style.label}
                    </button>
                  )
                })}
              </div>
            </>
          )}
        </div>
      </div>

      {/* 主工作区：按天分组的活动时间线 + 桌面端右侧证据检视台 */}
      <div
        className={cn(
          "grid min-h-0 flex-1 grid-cols-1 gap-3",
          selectedEntry && "lg:grid-cols-[minmax(0,1fr)_390px] xl:grid-cols-[minmax(0,1fr)_440px]",
        )}
      >
        {/* 左侧：事件时间线流 */}
        <div className="relative flex min-h-0 flex-col overflow-hidden rounded-[18px] border border-border bg-card shadow-[var(--hg-shadow-card)]">
          {/* 未读提醒条 */}
          {pendingEntries.length > 0 && (
            <div className="pointer-events-none absolute inset-x-0 top-3 z-20 flex justify-center">
              <button
                type="button"
                onClick={flushPendingEntries}
                className="hg-glass pointer-events-auto inline-flex items-center gap-1.5 rounded-full border border-primary/35 px-3.5 py-1.5 text-xs font-medium text-primary shadow-[var(--hg-shadow-elevated)] transition-transform hover:scale-[1.02] cursor-pointer"
              >
                {sortOrder === "newest" ? (
                  <ArrowUp className="h-3 w-3" />
                ) : (
                  <ArrowDown className="h-3 w-3" />
                )}
                有 {pendingEntries.length} 条新动态 · 回到最新
              </button>
            </div>
          )}

          <div
            ref={containerRef}
            onScroll={handleScroll}
            className={cn(
              "overflow-y-auto [-webkit-overflow-scrolling:touch]",
              fullscreen
                ? "flex-1"
                : "h-[calc(100dvh-370px)] min-h-[320px] sm:h-[calc(100vh-328px)] sm:min-h-[380px]",
            )}
          >
            {entries.length === 0 ? (
              <EmptyState
                className="m-4 py-16"
                icon={<Activity />}
                title={hasActiveFilters ? "当前筛选下没有活动记录" : "暂无活动记录"}
                description={
                  hasActiveFilters
                    ? "可以切换频道、放宽搜索天数，或点击「重置」查看全部动态"
                    : "系统开始运行后，媒体整理、STRM、播放与订阅事件将按时间线实时呈现"
                }
              />
            ) : (
              <div>
                {dayGroups.map(group => (
                  <section key={group.key}>
                    {/* 吸顶日期分组头 */}
                    <div className="hg-glass sticky top-0 z-10 flex items-center justify-between border-y border-border/70 px-4 py-1.5 text-[11px] font-semibold text-muted-foreground first:border-t-0">
                      <span>{group.label}</span>
                      <span className="rounded-full bg-secondary/80 px-2 py-0.5 font-mono text-[10px] font-medium tabular-nums">
                        {group.entries.length} 条
                      </span>
                    </div>

                    {/* 该日事件时间线 */}
                    <div className="divide-y divide-border/45">
                      {group.entries.map(entry => {
                        const rowKey = entryRowKey(entry)
                        const levelKey = normalizeLogLevel(entry.level)
                        const lv = levelVisuals[levelKey]
                        const cc = getCategoryStyle(entry.category)
                        const vm = buildLogViewModel(entry)
                        const isSelected = selectedKey === rowKey
                        const shortFlow = formatShortPathFlow(vm.flow)
                        const visiblePills = shortFlow ? vm.inlinePills.slice(0, 1) : vm.inlinePills.slice(0, 2)

                        return (
                          <div
                            key={rowKey}
                            role="button"
                            tabIndex={0}
                            onClick={() => setSelectedKey(prev => (prev === rowKey ? null : rowKey))}
                            onKeyDown={e => {
                              if (e.key === "Enter" || e.key === " ") {
                                e.preventDefault()
                                setSelectedKey(prev => (prev === rowKey ? null : rowKey))
                              }
                            }}
                            className={cn(
                              "group relative flex cursor-pointer items-start gap-3 px-4 transition-colors select-text",
                              density === "compact" ? "py-2.5" : "py-3.5",
                              isSelected
                                ? "bg-primary/[0.08] ring-1 ring-inset ring-primary/25"
                                : lv.rowTint,
                            )}
                          >
                            {/* 左侧时间线状态节点 */}
                            <div className="relative flex flex-col items-center pt-1.5">
                              <span
                                className={cn(
                                  "h-2.5 w-2.5 shrink-0 rounded-full ring-4",
                                  lv.dot,
                                  lv.dotRing,
                                )}
                              />
                            </div>

                            {/* 事件正文与语义摘要 */}
                            <div className="min-w-0 flex-1 space-y-1.5">
                              <div className="flex items-start justify-between gap-2.5">
                                <div
                                  className={cn(
                                    "min-w-0 flex-1 break-words leading-snug",
                                    density === "compact" ? "text-[13px]" : "text-[13.5px]",
                                    vm.evidenceCount > 0 ? "font-medium" : "font-normal",
                                    lv.headline,
                                  )}
                                >
                                  <HighlightText text={vm.summary} query={search} />
                                </div>

                                <div className="flex shrink-0 items-center gap-1.5 pt-0.5">
                                  <span
                                    className="font-mono text-[11px] tabular-nums text-muted-foreground"
                                    title={`${formatFullTimestamp(entry.time)} (${formatRelativeTime(entry.time)})`}
                                  >
                                    {formatClockTime(entry.time)}
                                  </span>
                                  <button
                                    type="button"
                                    onClick={e => {
                                      e.stopPropagation()
                                      void handleCopy(rowKey, formatEntryForCopy(entry))
                                    }}
                                    className="hidden sm:inline-flex rounded-md p-1 text-muted-foreground opacity-0 transition-opacity hover:bg-muted hover:text-foreground group-hover:opacity-100 focus:opacity-100"
                                    title="复制叙事日志"
                                    aria-label="复制叙事日志"
                                  >
                                    {copiedKey === rowKey ? (
                                      <Check className="h-3.5 w-3.5 text-success" />
                                    ) : (
                                      <Copy className="h-3.5 w-3.5" />
                                    )}
                                  </button>
                                  <ChevronRight
                                    className={cn(
                                      "h-3.5 w-3.5 text-muted-foreground/50 transition-transform",
                                      isSelected && "text-primary translate-x-0.5",
                                    )}
                                  />
                                </div>
                              </div>

                              {/* 次行元信息：分类微标 + 路径流向 + 语义指标 */}
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span
                                  className={cn(
                                    "inline-flex items-center rounded-md border px-1.5 py-0 text-[10.5px] font-medium leading-4",
                                    cc.color,
                                  )}
                                  title={entry.category}
                                >
                                  {cc.label}
                                </span>

                                {shortFlow && (
                                  <span
                                    className="inline-flex max-w-full sm:max-w-[260px] items-center gap-1 truncate rounded-md bg-secondary/75 px-1.5 py-0 font-mono text-[10.5px] leading-4 text-muted-foreground"
                                    title={`${vm.flow?.from || ""} ➔ ${vm.flow?.to || ""}`}
                                  >
                                    <ArrowRight className="h-2.5 w-2.5 shrink-0 opacity-70" />
                                    <span className="truncate">
                                      <HighlightText text={shortFlow} query={search} />
                                    </span>
                                  </span>
                                )}

                                {visiblePills.map((pill, pi) => (
                                  <span
                                    key={`${pill.label}-${pi}`}
                                    className={cn(
                                      "inline-flex max-w-full sm:max-w-[200px] items-baseline gap-1 truncate rounded-md px-1.5 py-0 text-[10.5px] leading-4",
                                      pillToneClass(pill.tone),
                                    )}
                                    title={`${pill.label}: ${pill.value}`}
                                  >
                                    <span className="shrink-0 opacity-75">{pill.label}</span>
                                    <span className={cn("truncate", pill.mono && "font-mono")}>
                                      <HighlightText text={pill.value} query={search} />
                                    </span>
                                  </span>
                                ))}
                              </div>
                            </div>
                          </div>
                        )
                      })}
                    </div>
                  </section>
                ))}
              </div>
            )}
          </div>
        </div>

        {/* 桌面端右侧常驻证据检视台 */}
        {selectedEntry && selectedVm && selectedKey && (
          <aside
            className={cn(
              "hidden lg:flex min-h-0 flex-col overflow-hidden rounded-[18px] border border-border bg-card shadow-[var(--hg-shadow-card)]",
              fullscreen
                ? "h-full"
                : "h-[calc(100vh-328px)] min-h-[380px]",
            )}
          >
            <EvidenceInspectorBody
              entry={selectedEntry}
              vm={selectedVm}
              rowKey={selectedKey}
              search={search}
              rawJsonOpen={rawJsonOpenKey === selectedKey}
              copiedKey={copiedKey}
              hasPrev={selectedIndex > 0}
              hasNext={selectedIndex >= 0 && selectedIndex < renderedEntries.length - 1}
              onPrev={() => setSelectedKey(entryRowKey(renderedEntries[selectedIndex - 1]))}
              onNext={() => setSelectedKey(entryRowKey(renderedEntries[selectedIndex + 1]))}
              onClose={() => setSelectedKey(null)}
              onToggleRawJson={() =>
                setRawJsonOpenKey(prev => (prev === selectedKey ? null : selectedKey))
              }
              onSearchValue={val => applyInstantSearch(val)}
              onCopy={(k, v) => void handleCopy(k, v)}
            />
          </aside>
        )}
      </div>

      {/* 移动端证据检视弹窗 */}
      <Dialog
        open={Boolean(selectedEntry && !isDesktop)}
        onOpenChange={open => {
          if (!open) setSelectedKey(null)
        }}
      >
        <DialogContent hideClose className="lg:hidden max-w-lg p-0 overflow-hidden max-h-[85dvh] flex flex-col">
          {selectedEntry && selectedVm && selectedKey && (
            <EvidenceInspectorBody
              entry={selectedEntry}
              vm={selectedVm}
              rowKey={selectedKey}
              search={search}
              rawJsonOpen={rawJsonOpenKey === selectedKey}
              copiedKey={copiedKey}
              hasPrev={selectedIndex > 0}
              hasNext={selectedIndex >= 0 && selectedIndex < renderedEntries.length - 1}
              onPrev={() => setSelectedKey(entryRowKey(renderedEntries[selectedIndex - 1]))}
              onNext={() => setSelectedKey(entryRowKey(renderedEntries[selectedIndex + 1]))}
              onClose={() => setSelectedKey(null)}
              onToggleRawJson={() =>
                setRawJsonOpenKey(prev => (prev === selectedKey ? null : selectedKey))
              }
              onSearchValue={val => {
                applyInstantSearch(val)
                setSelectedKey(null)
              }}
              onCopy={(k, v) => void handleCopy(k, v)}
            />
          )}
        </DialogContent>
      </Dialog>

      {/* 底栏：条数范围与分页 */}
      <div className="flex flex-wrap items-center justify-between gap-3 text-xs text-muted-foreground">
        <div className="flex flex-wrap items-center gap-x-2 tabular-nums">
          {total > 0 ? (
            <span>
              第 {rangeStart.toLocaleString()} - {rangeEnd.toLocaleString()} 条，共 {total.toLocaleString()} 条
            </span>
          ) : (
            <span>共 0 条记录</span>
          )}
          {search && <span className="opacity-75">· 搜索范围近 {searchDays} 天</span>}
          {selectedEntry && (
            <span className="hidden lg:inline opacity-65">· 键盘 ↑ / ↓ 切换条目，Esc 关闭检视台</span>
          )}
        </div>

        {totalPages > 1 && (
          <Pagination
            page={page}
            totalPages={totalPages}
            totalItems={total}
            onPageChange={navigateToPage}
            showFirst
          />
        )}
      </div>

      {/* 工具与诊断设置弹窗（收纳排序、密度、JSON 导出、115 Debug 与清空操作） */}
      <Dialog open={toolsDialogOpen} onOpenChange={setToolsDialogOpen}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2">
              <Sparkles className="h-4 w-4 text-primary" />
              日志视图与诊断工具
            </DialogTitle>
            <DialogDescription>
              调整活动时间线展示方式、导出快照或切换底层诊断开关。
            </DialogDescription>
          </DialogHeader>

          <div className="space-y-4 py-1">
            {/* 展示偏好 */}
            <div className="space-y-2.5 rounded-2xl border border-border/75 bg-secondary/30 p-3">
              <div className="text-[11px] font-semibold text-muted-foreground">时间线显示</div>
              <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
                <div className="min-w-0 flex-1">
                  <div className="text-xs font-medium text-foreground">排序方向</div>
                  <div className="text-[11px] text-muted-foreground">选择最新动态置顶或终端流式追加</div>
                </div>
                <SegmentedControl<LogSortOrder>
                  value={sortOrder}
                  onChange={next => {
                    setSortOrder(next)
                    requestAnimationFrame(() => scrollToLiveEdge(next))
                  }}
                  className="w-fit shrink-0"
                  options={[
                    { value: "newest", label: "最新在上" },
                    { value: "oldest", label: "终端流" },
                  ]}
                />
              </div>

              <div className="flex flex-col gap-2 border-t border-border/50 pt-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
                <div className="min-w-0 flex-1">
                  <div className="text-xs font-medium text-foreground">行高密度</div>
                  <div className="text-[11px] text-muted-foreground">紧凑便于快速扫读，舒适留白更充足</div>
                </div>
                <SegmentedControl<LogDensity>
                  value={density}
                  onChange={setDensity}
                  className="w-fit shrink-0"
                  options={[
                    { value: "compact", label: "紧凑" },
                    { value: "comfortable", label: "舒适" },
                  ]}
                />
              </div>
            </div>

            {/* 底层诊断 */}
            <div className="space-y-2.5 rounded-2xl border border-border/75 bg-secondary/30 p-3">
              <div className="text-[11px] font-semibold text-muted-foreground">诊断追踪</div>
              <div className="flex items-center justify-between gap-3">
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                    <Bug className="h-3.5 w-3.5 text-muted-foreground" />
                    115 接口详细调试
                  </div>
                  <div className="text-[11px] text-muted-foreground">
                    排查网盘接口异常时临时开启，平时建议保持关闭
                  </div>
                </div>
                <Switch checked={debug115Enabled} onCheckedChange={next => void setDebug115(next)} />
              </div>
            </div>

            {/* 导出与维护 */}
            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              <div className="flex items-center gap-1.5">
                <Button
                  variant="outline"
                  size="xs"
                  onClick={() => void handleExport("text")}
                  disabled={exporting}
                >
                  <ScrollText className="mr-1.5 h-3.5 w-3.5" />
                  导出 .log
                </Button>
                <Button
                  variant="outline"
                  size="xs"
                  onClick={() => void handleExport("json")}
                  disabled={exporting}
                >
                  <FileJson className="mr-1.5 h-3.5 w-3.5" />
                  导出 .json
                </Button>
              </div>

              <Button
                variant="outline"
                size="xs"
                className="text-destructive border-destructive/30 hover:bg-destructive/10"
                onClick={() => {
                  setToolsDialogOpen(false)
                  setClearDialogOpen(true)
                }}
              >
                <Trash2 className="mr-1.5 h-3.5 w-3.5" />
                清空历史日志
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {/* 清空日志二次确认弹窗 */}
      <Dialog open={clearDialogOpen} onOpenChange={setClearDialogOpen}>
        <DialogContent className="max-w-sm">
          <DialogHeader>
            <DialogTitle>确认清空全部活动日志？</DialogTitle>
            <DialogDescription>
              将永久删除数据库中全部 {total.toLocaleString()} 条活动日志记录，此操作不可撤销。如需留存建议先导出快照。
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              variant="outline"
              size="xs"
              onClick={() => setClearDialogOpen(false)}
              disabled={clearing}
            >
              取消
            </Button>
            <Button
              variant="destructive"
              size="xs"
              onClick={handleClearConfirm}
              disabled={clearing}
            >
              {clearing ? "清空中..." : "确认清空"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
