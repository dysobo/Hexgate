import { useCallback, useEffect, useMemo, useState } from "react"
import {
  Calendar as CalendarIcon,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  Clock,
  Film,
  ListFilter,
  RefreshCw,
  Search,
  Tv,
  X,
} from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { TMDB_IMAGE_BASE, wantedStatusMeta } from "./constants"
import {
  addDaysToISODate,
  buildMonthCalendarCells,
  buildWeekDates,
  formatEpisodeLabel,
  formatEpisodeRangeLabel,
  formatScheduleDayParts,
  getLocalTodayString,
  getShowAccentColor,
  groupDayEntriesByShow,
  groupScheduleEntriesByDate,
  pad2,
  parseISODateParts,
} from "./scheduleUtils"
import type { ScheduleEntry } from "./types"
import ScheduleReschedulesCard from "./ScheduleReschedulesCard"

type ScheduleViewMode = "agenda" | "week" | "month"

type Props = {
  onOpenSubscription: (subscriptionId: number) => void
  onMetadataRefreshed?: () => void
  refreshSignal?: number
}

const WEEKDAY_HEADERS = ["周一", "周二", "周三", "周四", "周五", "周六", "周日"]
const WEEKDAY_SHORT = ["一", "二", "三", "四", "五", "六", "日"]

type SemanticTone = "fulfilled" | "active" | "waiting" | "failed" | "missing"

function entryTone(status: string): SemanticTone {
  switch (status) {
    case "fulfilled":
      return "fulfilled"
    case "grabbed":
    case "downloading":
    case "uploading":
    case "organizing":
      return "active"
    case "waiting":
    case "awaiting_subtitles":
      return "waiting"
    case "failed":
      return "failed"
    default:
      return "missing"
  }
}

function toneTextClass(tone: SemanticTone): string {
  switch (tone) {
    case "fulfilled":
      return "text-emerald-600 dark:text-emerald-400"
    case "active":
      return "text-sky-600 dark:text-sky-400"
    case "waiting":
      return "text-amber-600 dark:text-amber-400"
    case "failed":
      return "text-rose-600 dark:text-rose-400"
    default:
      return "text-muted-foreground"
  }
}

function toneDotClass(tone: SemanticTone): string {
  switch (tone) {
    case "fulfilled":
      return "bg-emerald-500"
    case "active":
      return "bg-sky-500"
    case "waiting":
      return "bg-amber-500"
    case "failed":
      return "bg-rose-500"
    default:
      return "bg-muted-foreground/45"
  }
}

function summarizeGroupStatus(entries: ScheduleEntry[]): { tone: SemanticTone; label: string } {
  if (entries.length === 1) {
    const single = entries[0]
    const meta = wantedStatusMeta(single.status, single.in_scope)
    return { tone: entryTone(single.status), label: meta.label }
  }
  const total = entries.length
  const done = entries.filter(e => e.status === "fulfilled").length
  const active = entries.filter(e => entryTone(e.status) === "active").length
  const waiting = entries.filter(e => entryTone(e.status) === "waiting").length
  const failed = entries.filter(e => e.status === "failed").length

  if (done === total) return { tone: "fulfilled", label: "已入库" }
  if (failed > 0) return { tone: "failed", label: `失败 ${failed}/${total}` }
  if (active > 0) return { tone: "active", label: `处理中 ${done}/${total}` }
  if (done > 0) return { tone: "active", label: `已入库 ${done}/${total}` }
  if (waiting > 0) return { tone: "waiting", label: "等待画质" }
  return { tone: "missing", label: `待抓 ${total} 集` }
}

export default function SchedulePanel({
  onOpenSubscription,
  onMetadataRefreshed,
  refreshSignal = 0,
}: Props) {
  const { toast } = useToast()
  const [items, setItems] = useState<ScheduleEntry[]>([])
  const [todayStr, setTodayStr] = useState<string>(() => getLocalTodayString())
  const [loading, setLoading] = useState(true)
  const [syncing, setSyncing] = useState(false)

  const [viewMode, setViewMode] = useState<ScheduleViewMode>("agenda")
  const [onlyPending, setOnlyPending] = useState(false)
  const [onlyActiveSubs, setOnlyActiveSubs] = useState(false)
  const [searchQuery, setSearchQuery] = useState("")
  const [showPast, setShowPast] = useState(false)
  const [focusedDate, setFocusedDate] = useState<string>("")
  const [weekOffset, setWeekOffset] = useState(0)

  const initialParts = parseISODateParts(todayStr) || {
    year: new Date().getFullYear(),
    month: new Date().getMonth() + 1,
    day: new Date().getDate(),
  }
  const [calYear, setCalYear] = useState(initialParts.year)
  const [calMonth, setCalMonth] = useState(initialParts.month)
  const [selectedDate, setSelectedDate] = useState<string>(todayStr)

  const loadSchedule = useCallback(
    async (silent = false) => {
      if (!silent) setLoading(true)
      try {
        const res = await apiFetch("/api/subscriptions/schedule?status=all")
        const data = await res.json()
        if (!res.ok) throw new Error(data.error || "加载更新排期失败")
        const nextItems = Array.isArray(data.items) ? (data.items as ScheduleEntry[]) : []
        setItems(nextItems)
        const localToday = getLocalTodayString()
        const effectiveToday =
          typeof data.today === "string" && parseISODateParts(data.today) ? data.today : localToday
        setTodayStr(effectiveToday)
        setSelectedDate(prev => prev || effectiveToday)
      } catch (err) {
        if (!silent) toast({ variant: "error", text: getErrorMessage(err, "加载更新排期失败") })
      } finally {
        if (!silent) setLoading(false)
      }
    },
    [toast],
  )

  useEffect(() => {
    void loadSchedule()
  }, [loadSchedule, refreshSignal])

  const handleSyncMetadata = async () => {
    setSyncing(true)
    try {
      const res = await apiFetch("/api/subscriptions/refresh-metadata", { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "同步 TMDB 排期失败")
      toast({
        variant: "success",
        text: data.warning
          ? `已同步 ${data.refreshed || 0} 部订阅排期（部分提示：${data.warning}）`
          : `已同步 ${data.refreshed || 0} 部订阅的最新 TMDB 播出排期`,
      })
      await loadSchedule(true)
      onMetadataRefreshed?.()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "同步 TMDB 排期失败") })
    } finally {
      setSyncing(false)
    }
  }

  const filteredItems = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    return items.filter(it => {
      if (onlyPending && it.status === "fulfilled") return false
      if (onlyActiveSubs && it.subscription_status !== "active") return false
      if (q) {
        const ep = formatEpisodeLabel(it.kind, it.season_number, it.episode_number)
        const hay = `${it.title} ${ep} ${it.episode_name || ""}`.toLowerCase()
        if (!hay.includes(q)) return false
      }
      return true
    })
  }, [items, onlyPending, onlyActiveSubs, searchQuery])

  const stats = useMemo(() => {
    const weekEnd = addDaysToISODate(todayStr, 6)
    let todayCount = 0
    let weekCount = 0
    let upcomingCount = 0
    for (const it of items) {
      if (it.air_date === todayStr) todayCount++
      if (it.air_date >= todayStr) {
        upcomingCount++
        if (weekEnd && it.air_date <= weekEnd) weekCount++
      }
    }
    return { todayCount, weekCount, upcomingCount }
  }, [items, todayStr])

  const agendaSource = useMemo(() => {
    if (!focusedDate) return filteredItems
    return filteredItems.filter(it => it.air_date === focusedDate)
  }, [filteredItems, focusedDate])

  const { todayGroups, upcomingGroups, pastGroups } = useMemo(() => {
    const todayList: ScheduleEntry[] = []
    const upcomingList: ScheduleEntry[] = []
    const pastList: ScheduleEntry[] = []
    const pastCutoff = addDaysToISODate(todayStr, -30)

    for (const it of agendaSource) {
      if (it.air_date === todayStr) {
        todayList.push(it)
      } else if (it.air_date > todayStr) {
        upcomingList.push(it)
      } else if (focusedDate || !pastCutoff || it.air_date >= pastCutoff) {
        pastList.push(it)
      }
    }

    return {
      todayGroups: groupScheduleEntriesByDate(todayList),
      upcomingGroups: groupScheduleEntriesByDate(upcomingList),
      pastGroups: groupScheduleEntriesByDate(pastList).reverse(),
    }
  }, [agendaSource, todayStr, focusedDate])

  const itemsByDate = useMemo(() => {
    const map = new Map<string, ScheduleEntry[]>()
    for (const it of filteredItems) {
      const list = map.get(it.air_date) || []
      list.push(it)
      map.set(it.air_date, list)
    }
    return map
  }, [filteredItems])

  const calendarCells = useMemo(
    () => buildMonthCalendarCells(calYear, calMonth),
    [calYear, calMonth],
  )

  const weekDates = useMemo(() => buildWeekDates(todayStr, weekOffset), [todayStr, weekOffset])

  const monthTotalCount = useMemo(() => {
    const prefix = `${calYear}-${pad2(calMonth)}-`
    let count = 0
    for (const it of filteredItems) {
      if (it.air_date.startsWith(prefix)) count++
    }
    return count
  }, [filteredItems, calYear, calMonth])

  const selectedDayItems = useMemo(
    () => itemsByDate.get(selectedDate) || [],
    [itemsByDate, selectedDate],
  )

  const shiftMonth = (delta: number) => {
    let nextMonth = calMonth + delta
    let nextYear = calYear
    if (nextMonth < 1) {
      nextMonth = 12
      nextYear -= 1
    } else if (nextMonth > 12) {
      nextMonth = 1
      nextYear += 1
    }
    setCalYear(nextYear)
    setCalMonth(nextMonth)
  }

  const jumpToToday = (focusInAgenda = false) => {
    const parts = parseISODateParts(todayStr)
    if (parts) {
      setCalYear(parts.year)
      setCalMonth(parts.month)
    }
    setSelectedDate(todayStr)
    if (focusInAgenda) {
      setFocusedDate(prev => (prev === todayStr ? "" : todayStr))
    }
  }

  const renderShowCard = (entries: ScheduleEntry[], highlightToday = false) => {
    const head = entries[0]
    const multi = entries.length > 1
    const rangeCode = formatEpisodeRangeLabel(entries)
    const statusSummary = summarizeGroupStatus(entries)
    const allEmby = entries.every(e => e.emby_synced)
    const hasQualityWait = entries.some(
      e => e.selection_state?.expected_import_at && e.status !== "fulfilled",
    )

    return (
      <button
        key={`${head.subscription_id}-${head.air_date}`}
        type="button"
        onClick={() => onOpenSubscription(head.subscription_id)}
        className={cn(
          "group flex w-full items-center gap-2.5 rounded-[13px] border p-2.5 pr-3 text-left transition-all duration-150 cursor-pointer",
          highlightToday
            ? "border-primary/30 bg-gradient-to-br from-primary/[0.07] via-card to-card shadow-[var(--hg-shadow-card)] hover:border-primary/55 hover:-translate-y-[1px]"
            : "border-border/85 bg-card/90 shadow-[var(--hg-shadow-card)] hover:border-primary/35 hover:bg-card hover:-translate-y-[1px]",
        )}
      >
        {/* Compact Poster */}
        <div className="h-[58px] w-[40px] shrink-0 overflow-hidden rounded-[7px] bg-muted shadow-xs">
          {head.poster_path ? (
            <img
              src={`${TMDB_IMAGE_BASE}${head.poster_path}`}
              alt={head.title}
              loading="lazy"
              className="h-full w-full object-cover"
            />
          ) : (
            <div className="flex h-full w-full items-center justify-center text-muted-foreground">
              {head.kind === "movie" ? <Film className="h-4 w-4" /> : <Tv className="h-4 w-4" />}
            </div>
          )}
        </div>

        {/* Title + Episode(s) */}
        <div className="min-w-0 flex-1 space-y-1">
          <div className="flex items-center gap-1.5 min-w-0">
            <span className="truncate text-[13.5px] font-semibold text-foreground group-hover:text-primary transition-colors">
              {head.title}
            </span>
            <span className="shrink-0 rounded-[5px] bg-primary/10 px-1.5 py-0.5 font-mono text-[10.5px] font-semibold text-primary tabular-nums">
              {rangeCode}
            </span>
            {head.subscription_status === "paused" && (
              <span className="shrink-0 rounded border border-border px-1 text-[10px] text-muted-foreground">
                暂停
              </span>
            )}
          </div>

          {multi ? (
            <div className="flex flex-wrap items-center gap-1">
              {entries.map(ep => {
                const t = entryTone(ep.status)
                const epMeta = wantedStatusMeta(ep.status, ep.in_scope)
                const label =
                  ep.kind === "movie"
                    ? "正片"
                    : ep.episode_number > 0
                      ? `E${pad2(ep.episode_number)}`
                      : formatEpisodeLabel(ep.kind, ep.season_number, ep.episode_number)
                return (
                  <span
                    key={ep.wanted_id}
                    title={`${formatEpisodeLabel(ep.kind, ep.season_number, ep.episode_number)}${ep.episode_name ? ` · ${ep.episode_name}` : ""} · ${epMeta.label}`}
                    className="inline-flex h-5 items-center gap-1 rounded-[5px] bg-secondary/85 px-1.5 font-mono text-[10.5px] font-medium text-muted-foreground tabular-nums group-hover:bg-secondary"
                  >
                    <span className={cn("h-1.5 w-1.5 rounded-full", toneDotClass(t))} />
                    {label}
                  </span>
                )
              })}
            </div>
          ) : (
            <div className="flex items-center gap-1.5 text-[11.5px] text-muted-foreground min-w-0">
              <span className="truncate" title={head.episode_name || undefined}>
                {head.episode_name
                  ? head.episode_name
                  : head.kind === "movie"
                    ? "电影上映 / 发行日"
                    : `第 ${head.season_number} 季 · 第 ${head.episode_number} 集`}
              </span>
              {hasQualityWait && (
                <span className="inline-flex shrink-0 items-center gap-0.5 text-[10.5px] text-sky-600 dark:text-sky-400">
                  <Clock className="h-3 w-3" />
                  等画质
                </span>
              )}
            </div>
          )}
        </div>

        {/* Restrained Status Column */}
        <div className="flex shrink-0 flex-col items-end gap-0.5">
          <span
            className={cn(
              "inline-flex items-center gap-1.5 text-[11px] font-medium whitespace-nowrap tabular-nums",
              toneTextClass(statusSummary.tone),
            )}
          >
            <span className={cn("h-1.5 w-1.5 rounded-full", toneDotClass(statusSummary.tone))} />
            {statusSummary.label}
          </span>
          {allEmby && (
            <span className="text-[10px] font-medium text-emerald-600/85 dark:text-emerald-400/85">
              Emby
            </span>
          )}
        </div>
      </button>
    )
  }

  const renderDaySection = (
    dateStr: string,
    dayItems: ScheduleEntry[],
    options?: { isToday?: boolean; muted?: boolean },
  ) => {
    const heading = formatScheduleDayParts(dateStr, todayStr)
    const showGroups = groupDayEntriesByShow(dayItems)
    const isToday = Boolean(options?.isToday)

    return (
      <section key={dateStr} className="space-y-2">
        <div className="flex items-center gap-2.5 px-0.5">
          <div className="flex items-baseline gap-1.5 shrink-0">
            <span
              className={cn(
                "text-[13.5px] font-bold tracking-tight",
                isToday
                  ? "text-primary"
                  : options?.muted
                    ? "text-muted-foreground"
                    : "text-foreground",
              )}
            >
              {heading.title}
            </span>
            {heading.subtitle && (
              <span className="text-[11.5px] text-muted-foreground">{heading.subtitle}</span>
            )}
          </div>
          <div className="h-px flex-1 bg-border/80" />
          <span className="shrink-0 text-[11px] text-muted-foreground tabular-nums">
            {dayItems.length} 集{isToday ? "更新" : ""}
          </span>
        </div>

        <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
          {showGroups.map(g => renderShowCard(g.items, isToday))}
        </div>
      </section>
    )
  }

  const focusedHeading = focusedDate ? formatScheduleDayParts(focusedDate, todayStr) : null
  const selectedHeading = formatScheduleDayParts(selectedDate, todayStr)
  const weekRangeLabel = useMemo(() => {
    if (weekDates.length < 7) return ""
    const first = parseISODateParts(weekDates[0])
    const last = parseISODateParts(weekDates[6])
    if (!first || !last) return ""
    const prefix = first.year !== last.year ? `${first.year}年` : ""
    const suffix = first.year !== last.year ? `${last.year}年` : ""
    return `${prefix}${first.month}月${first.day}日 – ${suffix}${last.month}月${last.day}日`
  }, [weekDates])

  return (
    <div className="space-y-4">
      {/* Single Compact Toolbar */}
      <div className="flex flex-wrap items-center justify-between gap-2.5 rounded-2xl border border-border bg-card/90 px-3 py-2 shadow-[var(--hg-shadow-card)]">
        <div className="flex flex-wrap items-center gap-2.5">
          <SegmentedControl<ScheduleViewMode>
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: "agenda", label: "排期列表" },
              { value: "week", label: "周历" },
              { value: "month", label: "月历" },
            ]}
          />

          <div className="hidden sm:flex items-center gap-2 pl-1 text-[12px] text-muted-foreground tabular-nums">
            <span>
              今日 <strong className="font-semibold text-foreground">{stats.todayCount}</strong> 集
            </span>
            <span className="opacity-40">·</span>
            <span>
              未来 7 天 <strong className="font-semibold text-foreground">{stats.weekCount}</strong> 集
            </span>
            <span className="opacity-40">·</span>
            <span>待播 {stats.upcomingCount} 集</span>
          </div>
        </div>

        <div className="flex w-full flex-wrap items-center gap-1.5 sm:w-auto">
          <div className="relative flex w-full items-center sm:w-auto">
            <Search className="pointer-events-none absolute left-2.5 h-3 w-3 text-muted-foreground" />
            <input
              type="text"
              value={searchQuery}
              onChange={e => setSearchQuery(e.target.value)}
              placeholder="筛选剧名..."
              className="h-8 w-full sm:h-7 sm:w-36 sm:focus:w-48 rounded-lg border border-border bg-background/80 pl-7 pr-6 text-[11.5px] text-foreground placeholder:text-muted-foreground/80 outline-none transition-all focus:border-primary/40 focus:bg-background"
            />
            {searchQuery && (
              <button
                type="button"
                onClick={() => setSearchQuery("")}
                aria-label="清除搜索"
                className="absolute right-1.5 inline-flex h-4 w-4 items-center justify-center rounded text-muted-foreground hover:text-foreground cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            )}
          </div>

          <Button
            size="xs"
            variant={onlyPending ? "default" : "outline"}
            onClick={() => setOnlyPending(v => !v)}
          >
            <ListFilter className="h-3 w-3" />
            仅未入库
          </Button>
          <Button
            size="xs"
            variant={onlyActiveSubs ? "default" : "outline"}
            onClick={() => setOnlyActiveSubs(v => !v)}
          >
            仅追更中
          </Button>
          <Button
            size="xs"
            variant="outline"
            disabled={syncing}
            onClick={() => void handleSyncMetadata()}
            title="从 TMDB 拉取最新分集播出日期"
          >
            <RefreshCw className={cn("h-3 w-3", syncing && "animate-spin")} />
            {syncing ? "同步中..." : "同步 TMDB"}
          </Button>
        </div>
      </div>

      {loading ? (
        <div className="rounded-2xl border border-border bg-card p-10 text-center text-xs text-muted-foreground">
          正在加载订阅更新排期...
        </div>
      ) : viewMode === "agenda" ? (
        /* =========================================================
           VIEW 1: SPLIT AGENDA WORKSPACE (Left Feed + Right Sticky Rail)
           ========================================================= */
        <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_296px] gap-4 items-start">
          {/* Left Feed */}
          <div className="space-y-4.5 min-w-0">
            {focusedDate && focusedHeading && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-primary/30 bg-primary/[0.08] px-3 py-2 text-xs text-primary">
                <span className="min-w-0">
                  正在查看{" "}
                  <strong>
                    {focusedHeading.title} {focusedHeading.subtitle}
                  </strong>
                  （{agendaSource.length} 集）
                </span>
                <Button
                  size="xs"
                  variant="outline"
                  className="h-6 shrink-0 bg-background/80"
                  onClick={() => setFocusedDate("")}
                >
                  查看全部排期
                </Button>
              </div>
            )}

            {filteredItems.length === 0 ? (
              <EmptyState
                icon={<CalendarIcon className="h-6 w-6" />}
                title="暂无可展示的更新排期"
                description={
                  items.length === 0
                    ? "当前订阅的分集暂未包含 TMDB 播出日期。可先新建剧集订阅，或点击右上角「同步 TMDB」更新分集日期。"
                    : "当前筛选条件下没有匹配的分集，可清空搜索或调整筛选条件查看完整排期。"
                }
              />
            ) : agendaSource.length === 0 ? (
              <div className="rounded-2xl border border-border bg-card/80 px-4 py-10 text-center text-xs text-muted-foreground">
                所选日期暂无更新排期
              </div>
            ) : (
              <>
                {/* Today */}
                {todayGroups.length > 0 &&
                  renderDaySection(todayGroups[0].date, todayGroups[0].items, { isToday: true })}

                {/* Upcoming */}
                {upcomingGroups.map(group => renderDaySection(group.date, group.items))}

                {/* If focused on a past date, show it directly */}
                {focusedDate &&
                  pastGroups.map(group =>
                    renderDaySection(group.date, group.items, { muted: true }),
                  )}

                {/* Notice when no upcoming entries */}
                {!focusedDate && todayGroups.length === 0 && upcomingGroups.length === 0 && (
                  <div className="rounded-2xl border border-border bg-card/85 p-6 text-center text-xs text-muted-foreground">
                    近期暂无待播新集（可在下方展开最近 30 天已播记录）
                  </div>
                )}

                {/* Past 30 Days Collapsible */}
                {!focusedDate && pastGroups.length > 0 && (
                  <div className="space-y-3">
                    <button
                      type="button"
                      onClick={() => setShowPast(v => !v)}
                      className="flex w-full items-center justify-between gap-2 rounded-xl border border-dashed border-border px-3 py-2 text-xs text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground cursor-pointer"
                    >
                      <span>
                        近期已播（近 30 天 ·{" "}
                        {pastGroups.reduce((acc, g) => acc + g.items.length, 0)} 集）
                      </span>
                      <span className="inline-flex items-center gap-1">
                        {showPast ? "收起" : "展开查看"}
                        {showPast ? (
                          <ChevronUp className="h-3.5 w-3.5" />
                        ) : (
                          <ChevronDown className="h-3.5 w-3.5" />
                        )}
                      </span>
                    </button>

                    {showPast && (
                      <div className="space-y-4">
                        {pastGroups.map(group =>
                          renderDaySection(group.date, group.items, { muted: true }),
                        )}
                      </div>
                    )}
                  </div>
                )}
              </>
            )}
          </div>

          {/* Right Sticky Rail: Mini Calendar + Compact Schedule Ops */}
          <aside className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-1 gap-3 xl:sticky xl:top-4">
            {/* Mini Month Calendar */}
            <div className="rounded-2xl border border-border bg-card/90 p-3.5 shadow-[var(--hg-shadow-card)]">
              <div className="mb-2.5 flex items-center justify-between gap-2">
                <span className="text-[13px] font-bold text-foreground tabular-nums">
                  {calYear} 年 {calMonth} 月
                </span>
                <div className="flex items-center gap-0.5">
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    className="h-6 w-6"
                    onClick={() => shiftMonth(-1)}
                    aria-label="上一月"
                  >
                    <ChevronLeft className="h-3.5 w-3.5" />
                  </Button>
                  <Button
                    size="xs"
                    variant="ghost"
                    className="h-6 px-1.5 text-[11px]"
                    onClick={() => jumpToToday(true)}
                  >
                    今
                  </Button>
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    className="h-6 w-6"
                    onClick={() => shiftMonth(1)}
                    aria-label="下一月"
                  >
                    <ChevronRight className="h-3.5 w-3.5" />
                  </Button>
                </div>
              </div>

              <div className="mb-1 grid grid-cols-7 text-center text-[10px] font-medium text-muted-foreground">
                {WEEKDAY_SHORT.map(w => (
                  <div key={w} className="py-0.5">
                    {w}
                  </div>
                ))}
              </div>

              <div className="grid grid-cols-7 gap-0.5">
                {calendarCells.map(cell => {
                  const dayItems = itemsByDate.get(cell.dateStr) || []
                  const dayShows = groupDayEntriesByShow(dayItems)
                  const isToday = cell.dateStr === todayStr
                  const isFocused = cell.dateStr === focusedDate

                  return (
                    <button
                      key={cell.dateStr}
                      type="button"
                      onClick={() =>
                        setFocusedDate(prev => (prev === cell.dateStr ? "" : cell.dateStr))
                      }
                      title={
                        dayItems.length > 0
                          ? `${cell.dateStr} · ${dayShows.length} 部剧 ${dayItems.length} 集`
                          : cell.dateStr
                      }
                      className={cn(
                        "flex h-8.5 flex-col items-center justify-center gap-0.5 rounded-lg text-[11.5px] font-medium transition-colors cursor-pointer",
                        !cell.inCurrentMonth && "opacity-35",
                        isFocused
                          ? "bg-[var(--mdy-btn-primary)] text-[var(--mdy-btn-on-primary)] font-bold"
                          : isToday
                            ? "bg-primary/12 text-primary font-bold"
                            : "text-foreground hover:bg-secondary/80",
                      )}
                    >
                      <span className="leading-none tabular-nums">{cell.day}</span>
                      <span className="flex h-1 items-center gap-0.5">
                        {dayShows.slice(0, 3).map(g => (
                          <span
                            key={g.subscriptionId}
                            className="h-1 w-1 rounded-full"
                            style={{
                              backgroundColor: isFocused
                                ? "currentColor"
                                : getShowAccentColor(g.subscriptionId),
                            }}
                          />
                        ))}
                      </span>
                    </button>
                  )
                })}
              </div>

              <div className="mt-2.5 flex items-center justify-between border-t border-border/70 pt-2 text-[11px] text-muted-foreground">
                <span>点击日期筛选当天</span>
                {focusedDate ? (
                  <button
                    type="button"
                    onClick={() => setFocusedDate("")}
                    className="font-medium text-primary hover:underline cursor-pointer"
                  >
                    清除
                  </button>
                ) : (
                  <span className="tabular-nums">本月 {monthTotalCount} 集</span>
                )}
              </div>
            </div>

            {/* Compact Schedule Reschedules & Claims Monitor */}
            <ScheduleReschedulesCard variant="compact" onOpenSubscription={onOpenSubscription} />
          </aside>
        </div>
      ) : viewMode === "week" ? (
        /* =========================================================
           VIEW 2: FULL-WIDTH COMPACT WEEKLY BOARD
           ========================================================= */
        <div className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              <Button
                size="icon-sm"
                variant="outline"
                onClick={() => setWeekOffset(v => v - 1)}
                aria-label="上一周"
              >
                <ChevronLeft className="h-4 w-4" />
              </Button>
              <span className="min-w-[152px] text-center text-[13.5px] font-semibold text-foreground tabular-nums">
                {weekRangeLabel}
              </span>
              <Button
                size="icon-sm"
                variant="outline"
                onClick={() => setWeekOffset(v => v + 1)}
                aria-label="下一周"
              >
                <ChevronRight className="h-4 w-4" />
              </Button>
            </div>
            {weekOffset !== 0 ? (
              <Button size="xs" variant="outline" onClick={() => setWeekOffset(0)}>
                回到本周
              </Button>
            ) : (
              <span className="text-[11.5px] text-muted-foreground">本周追剧看板</span>
            )}
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-7 overflow-hidden rounded-2xl border border-border bg-card shadow-[var(--hg-shadow-card)]">
            {weekDates.map((dStr, idx) => {
              const parts = parseISODateParts(dStr)
              const isToday = dStr === todayStr
              const dayItems = itemsByDate.get(dStr) || []
              const showGroups = groupDayEntriesByShow(dayItems)

              return (
                <div
                  key={dStr}
                  className={cn(
                    "flex min-h-[240px] lg:min-h-[380px] flex-col gap-2 border-b lg:border-b-0 lg:border-r border-border/75 p-2.5 last:border-b-0 lg:last:border-r-0",
                    isToday && "bg-primary/[0.055]",
                  )}
                >
                  <div className="flex items-center justify-between border-b border-border/70 pb-2">
                    <span
                      className={cn(
                        "text-xs font-semibold",
                        isToday ? "text-primary" : "text-muted-foreground",
                      )}
                    >
                      {WEEKDAY_HEADERS[idx]}
                    </span>
                    <span
                      className={cn(
                        "inline-flex h-5.5 min-w-5.5 items-center justify-center rounded-full px-1.5 text-[11.5px] font-semibold tabular-nums",
                        isToday
                          ? "bg-[var(--mdy-btn-primary)] text-[var(--mdy-btn-on-primary)]"
                          : "text-foreground",
                      )}
                    >
                      {parts?.day}
                    </span>
                  </div>

                  {showGroups.length > 0 ? (
                    <div className="flex flex-col gap-1.5">
                      {showGroups.map(g => {
                        const head = g.items[0]
                        const rangeCode = formatEpisodeRangeLabel(g.items)
                        const summary = summarizeGroupStatus(g.items)
                        return (
                          <button
                            key={g.subscriptionId}
                            type="button"
                            onClick={() => onOpenSubscription(g.subscriptionId)}
                            className="group flex w-full items-center gap-2 rounded-xl border border-border/80 bg-background/90 p-1.5 text-left transition-all hover:border-primary/40 hover:bg-background hover:shadow-xs cursor-pointer"
                          >
                            <div className="h-[42px] w-[30px] shrink-0 overflow-hidden rounded-[6px] bg-muted">
                              {head.poster_path ? (
                                <img
                                  src={`${TMDB_IMAGE_BASE}${head.poster_path}`}
                                  alt={head.title}
                                  loading="lazy"
                                  className="h-full w-full object-cover"
                                />
                              ) : (
                                <div className="flex h-full w-full items-center justify-center text-muted-foreground">
                                  {head.kind === "movie" ? (
                                    <Film className="h-3 w-3" />
                                  ) : (
                                    <Tv className="h-3 w-3" />
                                  )}
                                </div>
                              )}
                            </div>
                            <div className="min-w-0 flex-1">
                              <div className="truncate text-[12px] font-semibold text-foreground group-hover:text-primary transition-colors">
                                {head.title}
                              </div>
                              <div className="font-mono text-[10.5px] font-semibold text-primary tabular-nums">
                                {rangeCode}
                              </div>
                              <div
                                className={cn(
                                  "mt-0.5 inline-flex items-center gap-1 text-[10px] font-medium",
                                  toneTextClass(summary.tone),
                                )}
                              >
                                <span
                                  className={cn(
                                    "h-1.5 w-1.5 rounded-full",
                                    toneDotClass(summary.tone),
                                  )}
                                />
                                {summary.label}
                              </div>
                            </div>
                          </button>
                        )
                      })}
                    </div>
                  ) : (
                    <div className="my-auto py-6 text-center text-[11px] text-muted-foreground/50">
                      无更新
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </div>
      ) : (
        /* =========================================================
           VIEW 3: SPLIT MONTHLY CALENDAR (Grid + Right Sticky Detail)
           ========================================================= */
        <div className="grid grid-cols-1 xl:grid-cols-[minmax(0,1fr)_324px] gap-4 items-start">
          <div className="overflow-hidden rounded-2xl border border-border bg-card shadow-[var(--hg-shadow-card)]">
            {/* Month Header */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/80 px-3.5 py-2.5">
              <div className="flex items-center gap-1.5">
                <Button
                  size="icon-sm"
                  variant="outline"
                  onClick={() => shiftMonth(-1)}
                  aria-label="上一月"
                >
                  <ChevronLeft className="h-4 w-4" />
                </Button>
                <span className="min-w-[100px] text-center text-[13.5px] font-semibold text-foreground tabular-nums">
                  {calYear} 年 {calMonth} 月
                </span>
                <Button
                  size="icon-sm"
                  variant="outline"
                  onClick={() => shiftMonth(1)}
                  aria-label="下一月"
                >
                  <ChevronRight className="h-4 w-4" />
                </Button>
              </div>
              <Button size="xs" variant="outline" onClick={() => jumpToToday(false)}>
                回到今天
              </Button>
            </div>

            {/* Weekday Header */}
            <div className="grid grid-cols-7 border-b border-border/75 text-center text-[11px] font-medium text-muted-foreground">
              {WEEKDAY_HEADERS.map(w => (
                <div key={w} className="py-1.5">
                  {w}
                </div>
              ))}
            </div>

            {/* Hairline Day Grid */}
            <div className="grid grid-cols-7">
              {calendarCells.map((cell, idx) => {
                const dayItems = itemsByDate.get(cell.dateStr) || []
                const dayShows = groupDayEntriesByShow(dayItems)
                const isToday = cell.dateStr === todayStr
                const isSelected = cell.dateStr === selectedDate
                const isRightEdge = (idx + 1) % 7 === 0

                return (
                  <button
                    key={cell.dateStr}
                    type="button"
                    onClick={() => setSelectedDate(cell.dateStr)}
                    className={cn(
                      "flex min-h-[68px] sm:min-h-[90px] flex-col gap-1 border-b border-border/70 p-1 sm:p-1.5 text-left transition-colors cursor-pointer",
                      !isRightEdge && "border-r border-border/70",
                      !cell.inCurrentMonth && "bg-muted/20 opacity-40",
                      isSelected
                        ? "bg-primary/[0.08]"
                        : "hover:bg-secondary/45",
                    )}
                  >
                    <div className="flex flex-col items-center gap-0.5 sm:flex-row sm:items-center sm:justify-between sm:gap-1">
                      <span
                        className={cn(
                          "inline-flex h-5.5 min-w-5.5 items-center justify-center rounded-full px-1 text-[11px] font-semibold tabular-nums",
                          isToday
                            ? "bg-[var(--mdy-btn-primary)] text-[var(--mdy-btn-on-primary)]"
                            : "text-foreground",
                        )}
                      >
                        {cell.day}
                      </span>
                      {dayItems.length > 0 && (
                        <span className="text-[9.5px] leading-none text-muted-foreground tabular-nums sm:hidden">
                          {dayItems.length}集
                        </span>
                      )}
                    </div>

                    {/* Desktop: aggregated show pills with accent stripe */}
                    <div className="hidden sm:flex flex-col gap-1 overflow-hidden">
                      {dayShows.slice(0, 2).map(g => {
                        const head = g.items[0]
                        const suffix =
                          g.items.length > 1
                            ? `${g.items.length}集`
                            : head.kind === "movie"
                              ? "影"
                              : `E${pad2(head.episode_number)}`
                        return (
                          <div
                            key={g.subscriptionId}
                            className="flex items-center gap-1 rounded-[5px] bg-secondary/75 px-1.5 py-0.5 text-[10.5px] text-foreground overflow-hidden"
                            title={`${head.title} ${formatEpisodeRangeLabel(g.items)}`}
                          >
                            <span
                              className="h-2.5 w-[3px] shrink-0 rounded-full"
                              style={{ backgroundColor: getShowAccentColor(g.subscriptionId) }}
                            />
                            <span className="min-w-0 flex-1 truncate font-medium">
                              {head.title}
                            </span>
                            <span className="shrink-0 font-mono text-[10px] text-muted-foreground tabular-nums">
                              {suffix}
                            </span>
                          </div>
                        )
                      })}
                      {dayShows.length > 2 && (
                        <span className="pl-1 text-[10px] text-muted-foreground">
                          +{dayShows.length - 2} 部
                        </span>
                      )}
                    </div>

                    {/* Mobile: compact show dots */}
                    {dayShows.length > 0 && (
                      <div className="mt-auto flex flex-wrap gap-1 pt-1 sm:hidden">
                        {dayShows.slice(0, 4).map(g => (
                          <span
                            key={g.subscriptionId}
                            className="h-1.5 w-1.5 rounded-full"
                            style={{ backgroundColor: getShowAccentColor(g.subscriptionId) }}
                          />
                        ))}
                      </div>
                    )}
                  </button>
                )
              })}
            </div>
          </div>

          {/* Right Sticky Inspector */}
          <aside className="space-y-3 xl:sticky xl:top-4">
            <div className="rounded-2xl border border-border bg-card/90 p-3.5 shadow-[var(--hg-shadow-card)] space-y-2.5">
              <div className="flex items-baseline justify-between gap-2 border-b border-border/70 pb-2">
                <div className="flex items-baseline gap-1.5">
                  <span className="text-[14px] font-bold text-foreground">
                    {selectedHeading.title}
                  </span>
                  {selectedHeading.subtitle && (
                    <span className="text-[11.5px] text-muted-foreground">
                      {selectedHeading.subtitle}
                    </span>
                  )}
                </div>
                <span className="text-[11px] text-muted-foreground tabular-nums">
                  {selectedDayItems.length > 0 ? `${selectedDayItems.length} 集` : "无更新"}
                </span>
              </div>

              {selectedDayItems.length > 0 ? (
                <div className="space-y-2">
                  {groupDayEntriesByShow(selectedDayItems).map(g =>
                    renderShowCard(g.items, selectedDate === todayStr),
                  )}
                </div>
              ) : (
                <p className="py-6 text-center text-xs text-muted-foreground">
                  点击左侧带标记的日期查看当日更新
                </p>
              )}
            </div>

            <ScheduleReschedulesCard variant="compact" onOpenSubscription={onOpenSubscription} />
          </aside>
        </div>
      )}
    </div>
  )
}
