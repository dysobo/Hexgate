import { useEffect, useMemo, useState } from "react"
import {
  Calendar,
  Clock,
  Pause,
  Play,
  RefreshCw,
  RotateCcw,
  Save,
  Trash2,
  Zap,
} from "lucide-react"
import { cn } from "@/lib/utils"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Switch } from "@/components/ui/switch"
import SlidePanel from "@/components/SlidePanel"
import {
  DEFAULT_SMART_POLICY,
  DELIVERY_LABELS,
  LANGUAGE_PRESETS,
  buildSourceIdsPayload,
  formatCountdown,
  formatDefaultStorageOptionText,
  formatQualitySummary,
  formatStorageCompactLabel,
  formatStorageOptionLabel,
  parseWaitHoursInput,
  resolveDefaultStorageOption,
  resolveSelectedSourceIds,
  resolveStorageOption,
  wantedCellClass,
  wantedStatusMeta,
} from "./constants"
import {
  SeasonChipsPicker,
  SourceChipsPicker,
  SubscriptionStatusBadge,
} from "./SharedControls"
import { formatScheduleDayLabel, formatShortAirDate, getLocalTodayString } from "./scheduleUtils"
import type {
  PrepareSeasonSummary,
  PrepareSourceOption,
  RuleSetView,
  SmartMemoryView,
  SmartPolicy,
  StorageOption,
  SubscriptionActivity,
  SubscriptionAttempt,
  SubscriptionDetail,
  WantedItemView,
} from "./types"

type DrawerTab = "episodes" | "timeline" | "policy"

type Props = {
  open: boolean
  onClose: () => void
  loading: boolean
  detail: SubscriptionDetail | null
  activities: SubscriptionActivity[]
  attempts: SubscriptionAttempt[]
  rules: RuleSetView[]
  storages: StorageOption[]
  defaultStorageId?: string
  availableSources?: PrepareSourceOption[]
  memory: SmartMemoryView | null
  searchingSub: boolean
  grabbingWantedId: number
  reselectingWantedId: number
  restoringDeletionId: number
  savingPolicy: boolean
  onSearchNow: (subId: number) => Promise<void>
  onTogglePause: (sub: SubscriptionDetail) => Promise<void>
  onRequestDelete: (sub: SubscriptionDetail) => void
  onEpisodeFloor: (subId: number, seasonNumber: number, floor: number, dismiss: boolean) => Promise<void>
  onGrabWanted: (subId: number, wantedId: number) => Promise<void>
  onReselectWanted: (subId: number, wantedId: number) => Promise<void>
  onRestoreDeletion: (deletionId: number) => Promise<void>
  onSavePolicy: (subId: number, payload: Record<string, unknown>) => Promise<void>
}

type UnifiedTimelineItem =
  | {
      key: string
      kind: "attempt"
      ts: number
      timeText: string
      attempt: SubscriptionAttempt
    }
  | {
      key: string
      kind: "activity"
      ts: number
      timeText: string
      activity: SubscriptionActivity
    }

function formatAttemptUnits(unitsJson: string): string {
  if (!unitsJson) return ""
  try {
    const parsed: unknown = JSON.parse(unitsJson)
    if (Array.isArray(parsed)) {
      return parsed
        .map(u => {
          if (typeof u === "string") return u
          if (u && typeof u === "object") {
            const obj = u as Record<string, unknown>
            const s = Number(obj.season_number ?? obj.season ?? 0)
            const e = Number(obj.episode_number ?? obj.episode ?? 0)
            if (s > 0 && e > 0) return `S${String(s).padStart(2, "0")}E${String(e).padStart(2, "0")}`
            if (e > 0) return `E${String(e).padStart(2, "0")}`
          }
          return ""
        })
        .filter(Boolean)
        .join(", ")
    }
  } catch {
    // ignore malformed json
  }
  return ""
}

function attemptStatusMeta(status: string, blacklisted: boolean): { label: string; variant: "success" | "warning" | "blue" | "destructive" | "default" } {
  if (blacklisted) return { label: "已拉黑", variant: "destructive" }
  switch (status) {
    case "succeeded":
    case "completed":
    case "fulfilled":
      return { label: "已成功", variant: "success" }
    case "failed":
    case "error":
    case "stalled":
      return { label: status === "stalled" ? "卡死" : "失败", variant: "destructive" }
    case "downloading":
    case "uploading":
    case "organizing":
    case "trial":
      return { label: status === "trial" ? "试用测速" : status, variant: "blue" }
    default:
      return { label: status || "处理中", variant: "default" }
  }
}

export default function SubscriptionDetailDrawer({
  open,
  onClose,
  loading,
  detail,
  activities,
  attempts,
  rules,
  storages,
  defaultStorageId,
  availableSources = [],
  memory,
  searchingSub,
  grabbingWantedId,
  reselectingWantedId,
  restoringDeletionId,
  savingPolicy,
  onSearchNow,
  onTogglePause,
  onRequestDelete,
  onEpisodeFloor,
  onGrabWanted,
  onReselectWanted,
  onRestoreDeletion,
  onSavePolicy,
}: Props) {
  const [tab, setTab] = useState<DrawerTab>("episodes")
  const [episodeViewMode, setEpisodeViewMode] = useState<"grid" | "schedule">("grid")
  const [selectedWantedId, setSelectedWantedId] = useState<number>(0)

  // Inline policy editor state (eliminates nested Edit Dialog)
  const [editMode, setEditMode] = useState<"smart" | "rule">("smart")
  const [editRuleId, setEditRuleId] = useState<number>(0)
  const [editSmartPolicy, setEditSmartPolicy] = useState<SmartPolicy>(DEFAULT_SMART_POLICY)
  const [editLangInput, setEditLangInput] = useState("zh")
  const [editSeasons, setEditSeasons] = useState<number[]>([])
  const [editFollowFuture, setEditFollowFuture] = useState(true)
  const [editUpgrade, setEditUpgrade] = useState(true)
  const [editStorageId, setEditStorageId] = useState("")
  const [editSourceIds, setEditSourceIds] = useState<string[]>([])

  // Hydrate inline policy & default selected episode when subscription changes
  useEffect(() => {
    if (!detail) return
    setEditMode(detail.selection_mode === "rule" ? "rule" : "smart")
    setEditRuleId(detail.rule_set_id || (rules[0]?.id ?? 0))
    const basePol: SmartPolicy = {
      ...DEFAULT_SMART_POLICY,
      ...(memory?.defaults || {}),
      ...(detail.smart_policy || {}),
      allow_upgrade: detail.upgrade_enabled,
    }
    setEditSmartPolicy(basePol)
    const langs = basePol.watchable_languages && basePol.watchable_languages.length > 0
      ? basePol.watchable_languages
      : ["zh"]
    setEditLangInput(langs.join(","))
    setEditSeasons(Array.isArray(detail.seasons) ? [...detail.seasons].sort((a, b) => a - b) : [])
    setEditFollowFuture(Boolean(detail.follow_future))
    setEditUpgrade(Boolean(detail.upgrade_enabled))
    const rawStorageId = (detail.target_storage_id || "").trim()
    const matchedStorage = resolveStorageOption(storages, rawStorageId)
    setEditStorageId(matchedStorage?.id || rawStorageId)
    setEditSourceIds(resolveSelectedSourceIds(availableSources, detail.source_ids))

    // Keep existing selected wanted if still present; otherwise pick first actionable item
    const stillExists = detail.wanted_items.some(w => w.id === selectedWantedId)
    if (!stillExists) {
      const firstActionable =
        detail.wanted_items.find(
          w =>
            w.in_scope &&
            (w.status === "failed" ||
              w.status === "waiting" ||
              w.status === "awaiting_subtitles" ||
              w.status === "downloading" ||
              w.status === "wanted")
        ) || detail.wanted_items[0]
      setSelectedWantedId(firstActionable ? firstActionable.id : 0)
    }
  }, [detail, memory, rules, selectedWantedId, storages, availableSources])

  useEffect(() => {
    if (!open) {
      setTab("episodes")
      setSelectedWantedId(0)
    }
  }, [open])

  const groupedWanted = useMemo(() => {
    if (!detail) return []
    const map = new Map<number, WantedItemView[]>()
    for (const w of detail.wanted_items) {
      const list = map.get(w.season_number) || []
      list.push(w)
      map.set(w.season_number, list)
    }
    return Array.from(map.entries()).sort((a, b) => a[0] - b[0])
  }, [detail])

  const selectedWanted = useMemo(() => {
    if (!detail || detail.wanted_items.length === 0) return null
    return detail.wanted_items.find(w => w.id === selectedWantedId) || detail.wanted_items[0]
  }, [detail, selectedWantedId])

  const availableSeasons = useMemo<PrepareSeasonSummary[]>(() => {
    if (!detail || detail.kind !== "tv") return []
    if (detail.available_seasons && detail.available_seasons.length > 0) {
      return detail.available_seasons
    }
    const seasonSet = new Map<number, PrepareSeasonSummary>()
    for (const sn of detail.seasons || []) {
      if (sn > 0) {
        seasonSet.set(sn, { season_number: sn, name: `第 ${sn} 季`, episode_count: 0, aired_count: 0, emby_owned: 0 })
      }
    }
    for (const w of detail.wanted_items || []) {
      if (w.season_number <= 0) continue
      const existing = seasonSet.get(w.season_number) || {
        season_number: w.season_number,
        name: `第 ${w.season_number} 季`,
        episode_count: 0,
        aired_count: 0,
        emby_owned: 0,
      }
      existing.episode_count += 1
      if (w.emby_synced) existing.emby_owned += 1
      seasonSet.set(w.season_number, existing)
    }
    return Array.from(seasonSet.values()).sort((a, b) => a.season_number - b.season_number)
  }, [detail])

  const unifiedTimeline = useMemo<UnifiedTimelineItem[]>(() => {
    const items: UnifiedTimelineItem[] = []
    for (const a of attempts) {
      const ts = new Date(a.updated_at || a.created_at).getTime() || 0
      items.push({
        key: `att-${a.id}`,
        kind: "attempt",
        ts,
        timeText: new Date(a.updated_at || a.created_at).toLocaleString(),
        attempt: a,
      })
    }
    for (const act of activities) {
      const ts = new Date(act.updated_at || act.created_at).getTime() || 0
      items.push({
        key: `act-${act.id}`,
        kind: "activity",
        ts,
        timeText: new Date(act.updated_at || act.created_at).toLocaleString(),
        activity: act,
      })
    }
    return items.sort((a, b) => b.ts - a.ts)
  }, [activities, attempts])

  const defaultStorage = useMemo(
    () => resolveDefaultStorageOption(storages, defaultStorageId),
    [storages, defaultStorageId]
  )
  const unmatchedEditStorage = Boolean(editStorageId && !resolveStorageOption(storages, editStorageId))
  const noSourceSelected = availableSources.length > 0 && editSourceIds.length === 0

  const handleSaveInlinePolicy = async () => {
    if (!detail || noSourceSelected) return
    const langs = editLangInput.split(",").map(s => s.trim()).filter(Boolean)
    const payload: Record<string, unknown> = {
      selection_mode: editMode,
      target_storage_id: editStorageId,
      upgrade_enabled: editUpgrade,
    }
    if (availableSources.length > 0) {
      payload.source_ids = buildSourceIdsPayload(availableSources, editSourceIds)
    }
    if (editMode === "rule") {
      if (editRuleId > 0) payload.rule_set_id = editRuleId
    } else {
      payload.smart_policy = {
        ...editSmartPolicy,
        allow_upgrade: editUpgrade,
        watchable_languages: langs.length > 0 ? langs : ["zh"],
      }
    }
    if (detail.kind === "tv") {
      payload.seasons = editSeasons
      payload.follow_future = editFollowFuture
    }
    await onSavePolicy(detail.id, payload)
  }

  const editLangList = editLangInput.split(",").map(s => s.trim()).filter(Boolean)

  const toggleEditLang = (lang: string) => {
    const next = editLangList.includes(lang)
      ? editLangList.filter(l => l !== lang)
      : [...editLangList, lang]
    setEditLangInput(next.length > 0 ? next.join(",") : "zh")
  }

  return (
    <SlidePanel
      open={open}
      onClose={onClose}
      width="680px"
      title={detail ? `${detail.title} (${detail.year || "-"})` : "订阅详情"}
      description={
        detail
          ? `TMDB #${detail.tmdb_id} · ${detail.selection_mode === "smart" ? "智能模式" : detail.rule_set_name || "规则组"} · ${formatStorageCompactLabel(storages, detail.target_storage_id, defaultStorageId)}`
          : undefined
      }
    >
      {loading || !detail ? (
        <div className="py-12 text-center text-xs text-muted-foreground">加载中...</div>
      ) : (
        <div className="space-y-4 text-xs">
          {/* Header Action Bar + Drawer View Segmented Tabs */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 pb-3">
            <div className="flex flex-wrap items-center gap-1.5">
              <SubscriptionStatusBadge status={detail.status} />
              {detail.follow_future && <Badge variant="teal">追新开启</Badge>}
              {detail.upgrade_enabled && <Badge variant="outline">无痛洗版</Badge>}
            </div>
            <div className="flex flex-wrap items-center gap-1.5">
              <Button size="xs" onClick={() => void onSearchNow(detail.id)} disabled={searchingSub}>
                <Zap className="h-3.5 w-3.5" />
                {searchingSub ? "搜源中..." : "立即搜源"}
              </Button>
              <Button size="xs" variant="outline" onClick={() => void onTogglePause(detail)}>
                {detail.status === "paused" ? <Play className="h-3 w-3" /> : <Pause className="h-3 w-3" />}
                {detail.status === "paused" ? "恢复" : "暂停"}
              </Button>
              <Button size="xs" variant="destructive" onClick={() => onRequestDelete(detail)}>
                <Trash2 className="h-3 w-3" />
                删除
              </Button>
            </div>
          </div>

          <SegmentedControl<DrawerTab>
            value={tab}
            onChange={setTab}
            options={[
              {
                value: "episodes",
                label: (
                  <>
                    <span className="sm:hidden">分集排障</span>
                    <span className="hidden sm:inline">分集与单集排障</span>
                  </>
                ),
              },
              {
                value: "timeline",
                label: (
                  <span className="inline-flex items-center gap-1">
                    <span className="sm:hidden">流水分享</span>
                    <span className="hidden sm:inline">投放流水 &amp; 分享</span>
                    {unifiedTimeline.length > 0 && (
                      <span className="rounded-full bg-primary/12 px-1.5 text-[10px] font-semibold text-primary tabular-nums">
                        {unifiedTimeline.length}
                      </span>
                    )}
                  </span>
                ),
              },
              {
                value: "policy",
                label: (
                  <>
                    <span className="sm:hidden">策略配置</span>
                    <span className="hidden sm:inline">策略与订阅源</span>
                  </>
                ),
              },
            ]}
            className="w-full justify-start overflow-x-auto"
          />

          {/* TAB 1: EPISODES MATRIX + INLINE INSPECTOR */}
          {tab === "episodes" && (
            <div className="space-y-4">
              {detail.pending_hints && detail.pending_hints.length > 0 && (
                <div className="space-y-2 rounded-xl border border-amber-500/40 bg-amber-500/10 p-3">
                  <div className="font-semibold text-amber-700 dark:text-amber-300">TMDB 集数少录提醒（集数下限纠偏）</div>
                  {detail.pending_hints.map(hint => (
                    <div key={hint.season_number} className="flex flex-wrap items-center justify-between gap-2">
                      <span>
                        第 {hint.season_number} 季 TMDB 仅录 {hint.known_count} 集，候选资源已出现第 {hint.suggested} 集
                      </span>
                      <div className="flex items-center gap-1.5">
                        <Button size="xs" onClick={() => void onEpisodeFloor(detail.id, hint.season_number, hint.suggested, false)}>
                          扩展至 {hint.suggested} 集
                        </Button>
                        <Button size="xs" variant="ghost" onClick={() => void onEpisodeFloor(detail.id, hint.season_number, hint.suggested, true)}>
                          忽略
                        </Button>
                      </div>
                    </div>
                  ))}
                </div>
              )}

              <div className="space-y-2.5 rounded-xl border border-border bg-card p-3.5 shadow-[var(--hg-shadow-card)]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="space-y-0.5">
                    <h3 className="font-semibold text-foreground">单集缺口矩阵（点选查看版本、失败原因与重选）</h3>
                    <span className="block text-[11px] text-muted-foreground">
                      绿=已入库 · 蓝=进行中 · 黄=等待 · 红=失败
                    </span>
                  </div>
                  <div className="inline-flex items-center rounded-lg bg-secondary p-0.5 text-[11px]">
                    <button
                      type="button"
                      onClick={() => setEpisodeViewMode("grid")}
                      className={cn(
                        "rounded-md px-2 py-0.5 font-medium transition-all cursor-pointer",
                        episodeViewMode === "grid"
                          ? "bg-card text-foreground shadow-xs"
                          : "text-muted-foreground hover:text-foreground"
                      )}
                    >
                      网格视图
                    </button>
                    <button
                      type="button"
                      onClick={() => setEpisodeViewMode("schedule")}
                      className={cn(
                        "inline-flex items-center gap-1 rounded-md px-2 py-0.5 font-medium transition-all cursor-pointer",
                        episodeViewMode === "schedule"
                          ? "bg-card text-foreground shadow-xs"
                          : "text-muted-foreground hover:text-foreground"
                      )}
                    >
                      <Calendar className="h-3 w-3" />
                      更新排期
                    </button>
                  </div>
                </div>

                {episodeViewMode === "grid" ? (
                  <div className="space-y-2.5">
                    {groupedWanted.map(([seasonNum, items]) => (
                      <div key={seasonNum} className="space-y-1.5 rounded-xl border border-border/70 bg-background/60 p-2.5">
                        <div className="text-xs font-medium text-foreground">
                          {detail.kind === "movie" ? "电影本体" : `第 ${seasonNum} 季`}（
                          {items.filter(i => i.in_scope && i.status === "fulfilled").length}/
                          {items.filter(i => i.in_scope).length}）
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {items.map(w => {
                            const isSelected = selectedWanted?.id === w.id
                            const todayStr = getLocalTodayString()
                            const shortDate = w.air_date ? formatShortAirDate(w.air_date, todayStr) : ""
                            const tipParts = [
                              detail.kind === "movie"
                                ? "电影正片"
                                : `S${String(w.season_number).padStart(2, "0")}E${String(w.episode_number).padStart(2, "0")}`,
                              w.episode_name,
                              w.air_date ? `播出：${w.air_date}` : "",
                            ].filter(Boolean)
                            return (
                              <button
                                key={w.id}
                                type="button"
                                title={tipParts.join(" · ")}
                                onClick={() => setSelectedWantedId(w.id)}
                                className={cn(
                                  "flex flex-col items-center rounded-lg border px-2.5 py-1 text-[11px] font-semibold tabular-nums transition-all cursor-pointer",
                                  wantedCellClass(w.status, w.in_scope),
                                  isSelected && "ring-2 ring-primary ring-offset-1 ring-offset-background"
                                )}
                              >
                                <span>
                                  {grabbingWantedId === w.id
                                    ? "..."
                                    : detail.kind === "movie"
                                      ? "正片"
                                      : `E${String(w.episode_number).padStart(2, "0")}`}
                                  {w.status === "failed" ? "!" : ""}
                                </span>
                                {shortDate && (
                                  <span className="text-[9px] font-normal opacity-75 leading-tight">
                                    {shortDate}
                                  </span>
                                )}
                              </button>
                            )
                          })}
                        </div>
                      </div>
                    ))}
                  </div>
                ) : (
                  <div className="space-y-2.5">
                    {groupedWanted.map(([seasonNum, items]) => {
                      const todayStr = getLocalTodayString()
                      return (
                        <div key={seasonNum} className="space-y-1.5 rounded-xl border border-border/70 bg-background/60 p-2.5">
                          <div className="text-xs font-medium text-foreground">
                            {detail.kind === "movie" ? "电影本体" : `第 ${seasonNum} 季`}（
                            {items.filter(i => i.in_scope && i.status === "fulfilled").length}/
                            {items.filter(i => i.in_scope).length}）
                          </div>
                          <div className="divide-y divide-border/50 rounded-lg border border-border/60 bg-card/70">
                            {items.map(w => {
                              const isSelected = selectedWanted?.id === w.id
                              const stMeta = wantedStatusMeta(w.status, w.in_scope)
                              const epLabel = detail.kind === "movie"
                                ? "正片"
                                : `E${String(w.episode_number).padStart(2, "0")}`
                              const isTodayAir = w.air_date === todayStr
                              return (
                                <button
                                  key={w.id}
                                  type="button"
                                  onClick={() => setSelectedWantedId(w.id)}
                                  className={cn(
                                    "flex w-full flex-col gap-1 px-2.5 py-2 text-left text-[11.5px] transition-colors cursor-pointer hover:bg-primary/[0.04] sm:flex-row sm:items-center sm:justify-between sm:gap-2",
                                    isSelected && "bg-primary/[0.08]"
                                  )}
                                >
                                  <div className="flex w-full min-w-0 items-center justify-between gap-2 sm:w-auto sm:flex-1">
                                    <div className="flex min-w-0 flex-1 items-center gap-2">
                                      <span className="w-9 shrink-0 font-mono font-semibold text-foreground tabular-nums sm:w-10">
                                        {epLabel}
                                      </span>
                                      <span className="min-w-0 flex-1 truncate text-foreground/90" title={w.episode_name || undefined}>
                                        {w.episode_name || (detail.kind === "movie" ? detail.title : `第 ${w.episode_number} 集`)}
                                      </span>
                                    </div>
                                    <Badge variant={stMeta.variant} className="shrink-0 text-[10px] sm:hidden">
                                      {stMeta.label}
                                    </Badge>
                                  </div>
                                  <div className="flex shrink-0 items-center gap-2 pl-11 sm:pl-0">
                                    <span
                                      className={cn(
                                        "text-[11px] tabular-nums",
                                        isTodayAir ? "font-semibold text-emerald-600 dark:text-emerald-400" : "text-muted-foreground"
                                      )}
                                    >
                                      {w.air_date ? formatScheduleDayLabel(w.air_date, todayStr) : "日期待定"}
                                    </span>
                                    <Badge variant={stMeta.variant} className="hidden text-[10px] sm:inline-flex">
                                      {stMeta.label}
                                    </Badge>
                                  </div>
                                </button>
                              )
                            })}
                          </div>
                        </div>
                      )
                    })}
                  </div>
                )}

                {/* Inline Single-Episode Inspector */}
                {selectedWanted && (
                  <div className="space-y-2.5 rounded-xl border border-primary/30 bg-primary/[0.06] p-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="font-semibold text-foreground">
                          单集 Inspector ·{" "}
                          {detail.kind === "movie"
                            ? "电影正片"
                            : `S${String(selectedWanted.season_number).padStart(2, "0")}E${String(selectedWanted.episode_number).padStart(2, "0")}`}
                        </span>
                        {selectedWanted.episode_name && (
                          <span className="text-[11.5px] font-medium text-foreground/85">
                            {selectedWanted.episode_name}
                          </span>
                        )}
                        <Badge variant={wantedStatusMeta(selectedWanted.status, selectedWanted.in_scope).variant}>
                          {wantedStatusMeta(selectedWanted.status, selectedWanted.in_scope).label}
                        </Badge>
                        {selectedWanted.emby_synced && <Badge variant="success">Emby 已对齐</Badge>}
                      </div>
                      {selectedWanted.air_date && (
                        <span className="text-[11px] text-muted-foreground tabular-nums">
                          播出：{selectedWanted.air_date}
                        </span>
                      )}
                    </div>

                    <div className="space-y-2 rounded-xl border border-border bg-card p-3">
                      <div className="space-y-1">
                        <div className="font-medium text-foreground">
                          {formatQualitySummary(selectedWanted.current_quality) ||
                            selectedWanted.selection_state?.best_candidate_quality ||
                            (selectedWanted.status === "fulfilled" ? "已入库（未记录指纹细节）" : "暂未入库")}
                        </div>
                        <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11px] text-muted-foreground">
                          {selectedWanted.current_storage_id && <span>云盘：{selectedWanted.current_storage_id}</span>}
                          {selectedWanted.locked_series_key && <span>同季跟组：{selectedWanted.locked_series_key}</span>}
                          {selectedWanted.search_attempts > 0 && <span>已尝试搜源：{selectedWanted.search_attempts} 次</span>}
                        </div>
                        {selectedWanted.current_file_path && (
                          <div className="truncate font-mono text-[10.5px] text-muted-foreground" title={selectedWanted.current_file_path}>
                            路径：{selectedWanted.current_file_path}
                          </div>
                        )}
                      </div>

                      {selectedWanted.selection_state && (
                        <div className="space-y-1 rounded-lg border border-border/70 bg-background/80 p-2 text-[11px]">
                          {selectedWanted.selection_state.reason && (
                            <p className="text-foreground">{selectedWanted.selection_state.reason}</p>
                          )}
                          {selectedWanted.selection_state.best_candidate_title && (
                            <p className="break-all font-mono text-[10.5px] text-muted-foreground">
                              当前候选：{selectedWanted.selection_state.best_candidate_title}
                            </p>
                          )}
                          <div className="flex flex-wrap gap-3 text-[10.5px] text-muted-foreground">
                            {selectedWanted.selection_state.wait_until && (
                              <span className="inline-flex items-center gap-1">
                                <Clock className="h-3 w-3" />
                                等待截止：{formatCountdown(selectedWanted.selection_state.wait_until)}
                              </span>
                            )}
                            {selectedWanted.selection_state.expected_import_at && (
                              <span>预计入库：{formatCountdown(selectedWanted.selection_state.expected_import_at)}</span>
                            )}
                            {selectedWanted.selection_state.prediction && (
                              <span>
                                历史准时：{selectedWanted.selection_state.prediction.on_time_samples || 0}/
                                {selectedWanted.selection_state.prediction.mature_samples || 0}
                              </span>
                            )}
                          </div>
                        </div>
                      )}

                      {selectedWanted.in_scope && (
                        <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
                          {(selectedWanted.status === "wanted" ||
                            selectedWanted.status === "waiting" ||
                            selectedWanted.status === "awaiting_subtitles" ||
                            selectedWanted.status === "failed") && (
                            <Button
                              size="xs"
                              disabled={grabbingWantedId === selectedWanted.id}
                              onClick={() => void onGrabWanted(detail.id, selectedWanted.id)}
                            >
                              <Zap className="h-3 w-3" />
                              {selectedWanted.status === "waiting" || selectedWanted.status === "awaiting_subtitles"
                                ? "跳过等待立即抓"
                                : "立即补抓本集"}
                            </Button>
                          )}
                          {selectedWanted.status !== "wanted" && (
                            <Button
                              size="xs"
                              variant="outline"
                              disabled={reselectingWantedId === selectedWanted.id}
                              onClick={() => void onReselectWanted(detail.id, selectedWanted.id)}
                            >
                              <RefreshCw className="h-3 w-3" />
                              {reselectingWantedId === selectedWanted.id ? "重置中..." : "拉黑旧源并重选"}
                            </Button>
                          )}
                          {selectedWanted.selection_state?.pending_deletion_id ? (
                            <Button
                              size="xs"
                              variant="outline"
                              disabled={restoringDeletionId === selectedWanted.selection_state.pending_deletion_id}
                              onClick={() => void onRestoreDeletion(selectedWanted.selection_state!.pending_deletion_id!)}
                            >
                              <RotateCcw className="h-3 w-3" />
                              恢复旧文件 #{selectedWanted.selection_state.pending_deletion_id}
                            </Button>
                          ) : null}
                        </div>
                      )}
                    </div>
                  </div>
                )}
              </div>
            </div>
          )}

          {/* TAB 2: UNIFIED TIMELINE (ATTEMPTS + ACTIVITIES) */}
          {tab === "timeline" && (
            <div className="space-y-4">
              {/* Unified Timeline */}
              <div className="space-y-2.5 rounded-xl border border-border bg-card p-3.5 shadow-[var(--hg-shadow-card)]">
                <div className="flex flex-wrap items-center justify-between gap-1.5">
                  <h3 className="font-semibold text-foreground">统一投放与事件流水</h3>
                  <span className="text-[11px] text-muted-foreground tabular-nums">
                    投放尝试 {attempts.length} 条 · 事件 {activities.length} 条
                  </span>
                </div>
                {unifiedTimeline.length === 0 ? (
                  <p className="py-4 text-center text-muted-foreground">暂无投放尝试或活动记录</p>
                ) : (
                  <div className="space-y-2">
                    {unifiedTimeline.map(item => {
                      if (item.kind === "attempt") {
                        const a = item.attempt
                        const units = formatAttemptUnits(a.units_json)
                        const meta = attemptStatusMeta(a.status, a.blacklisted)
                        return (
                          <div key={item.key} className="space-y-1 rounded-xl border border-border/70 bg-background/70 p-2.5">
                            <div className="flex flex-wrap items-center justify-between gap-1.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                {units && <strong className="text-foreground">{units}</strong>}
                                <Badge variant="outline" className="text-[10px]">
                                  {DELIVERY_LABELS[a.delivery_method] || a.delivery_method}
                                </Badge>
                                <Badge variant={meta.variant} className="text-[10px]">{meta.label}</Badge>
                              </div>
                              <span className="text-[10px] text-muted-foreground">{item.timeText}</span>
                            </div>
                            {a.failure_reason && (
                              <p className="text-[11px] text-rose-600 dark:text-rose-400">原因：{a.failure_reason}</p>
                            )}
                            <div className="flex min-w-0 flex-wrap gap-x-3 gap-y-0.5 text-[10.5px] text-muted-foreground">
                              {a.target_storage_id && <span>目标云盘：{a.target_storage_id}</span>}
                              {a.remote_path && <span className="min-w-0 max-w-full break-all">远端：{a.remote_path}</span>}
                              {!a.remote_path && a.save_path && <span className="min-w-0 max-w-full break-all">路径：{a.save_path}</span>}
                              {a.info_hash && <span className="font-mono">Hash:{a.info_hash.slice(0, 10)}</span>}
                            </div>
                          </div>
                        )
                      }
                      const act = item.activity
                      return (
                        <div key={item.key} className="rounded-xl border border-border/70 bg-background/70 p-2.5">
                          <div className="flex flex-wrap items-center justify-between gap-1.5">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge variant="outline" className="text-[10px]">{act.event_type}</Badge>
                              {act.repeat_count > 1 && (
                                <Badge variant="default" className="text-[10px]">×{act.repeat_count}（24h 折叠）</Badge>
                              )}
                            </div>
                            <span className="text-[10px] text-muted-foreground">{item.timeText}</span>
                          </div>
                          <p className="mt-1 text-foreground">{act.summary}</p>
                        </div>
                      )
                    })}
                  </div>
                )}
              </div>
            </div>
          )}

          {/* TAB 3: INLINE POLICY EDITOR (ZERO NESTED DIALOG) */}
          {tab === "policy" && (
            <div className="space-y-4 rounded-xl border border-border bg-card p-3.5 shadow-[var(--hg-shadow-card)]">
              <div>
                <h3 className="font-semibold text-foreground">订阅策略与订阅源</h3>
                <p className="mt-0.5 text-[11px] text-muted-foreground">
                  在侧栏内直接修改后点击保存，系统将即时重新对账并刷新等待中工单
                </p>
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div className="space-y-1.5">
                  <Label className="text-xs">选片模式</Label>
                  <select
                    className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                    value={editMode}
                    onChange={e => setEditMode(e.target.value as "smart" | "rule")}
                  >
                    <option value="smart">智能选择（防生肉 + 同季跟组 + 等待预算）</option>
                    <option value="rule">适用范围规则组</option>
                  </select>
                </div>

                {editMode === "rule" ? (
                  <div className="space-y-1.5">
                    <Label className="text-xs">规则组</Label>
                    <select
                      className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                      value={editRuleId}
                      onChange={e => setEditRuleId(Number(e.target.value))}
                    >
                      {rules.map(r => (
                        <option key={r.id} value={r.id}>
                          {r.name}
                        </option>
                      ))}
                    </select>
                  </div>
                ) : (
                  <div className="space-y-1.5">
                    <Label className="text-xs">目标云盘实例</Label>
                    <select
                      className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                      value={editStorageId}
                      onChange={e => setEditStorageId(e.target.value)}
                    >
                      <option value="">{formatDefaultStorageOptionText(storages, defaultStorageId)}</option>
                      {unmatchedEditStorage && (
                        <option value={editStorageId}>{editStorageId}（已停用或未匹配）</option>
                      )}
                      {storages.map(st => (
                        <option key={st.id} value={st.id}>
                          {formatStorageOptionLabel(st, st.id === defaultStorage?.id)}
                        </option>
                      ))}
                    </select>
                  </div>
                )}
              </div>

              {editMode === "rule" && (
                <div className="space-y-1.5">
                  <Label className="text-xs">目标云盘实例</Label>
                  <select
                    className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                    value={editStorageId}
                    onChange={e => setEditStorageId(e.target.value)}
                  >
                    <option value="">{formatDefaultStorageOptionText(storages, defaultStorageId)}</option>
                    {unmatchedEditStorage && (
                      <option value={editStorageId}>{editStorageId}（已停用或未匹配）</option>
                    )}
                    {storages.map(st => (
                      <option key={st.id} value={st.id}>
                        {formatStorageOptionLabel(st, st.id === defaultStorage?.id)}
                      </option>
                    ))}
                  </select>
                </div>
              )}

              {editMode === "smart" && (
                <div className="space-y-3 rounded-xl border border-border/70 bg-muted/20 p-3">
                  <div className="grid gap-3 sm:grid-cols-2">
                    <div className="space-y-1">
                      <Label className="text-xs">目标分辨率</Label>
                      <select
                        className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                        value={editSmartPolicy.target_resolution}
                        onChange={e => setEditSmartPolicy(prev => ({ ...prev, target_resolution: e.target.value }))}
                      >
                        <option value="2160p">2160p (4K)</option>
                        <option value="1080p">1080p</option>
                      </select>
                    </div>
                    <div className="space-y-1">
                      <Label className="text-xs">目标片源</Label>
                      <select
                        className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                        value={editSmartPolicy.target_source}
                        onChange={e => setEditSmartPolicy(prev => ({ ...prev, target_source: e.target.value }))}
                      >
                        <option value="web-dl">WEB-DL</option>
                        <option value="blu-ray">Blu-Ray</option>
                        <option value="remux">REMUX</option>
                      </select>
                    </div>
                    <div className="space-y-1">
                      <Label className="text-xs">
                        {detail.kind === "movie" ? "电影等待预算（小时，0 = 不等待）" : "剧集等待预算（小时，0 = 不等待）"}
                      </Label>
                      <Input
                        type="number"
                        min={0}
                        value={detail.kind === "movie" ? editSmartPolicy.movie_wait_hours : editSmartPolicy.episode_wait_hours}
                        onChange={e => {
                          const v = parseWaitHoursInput(e.target.value)
                          setEditSmartPolicy(prev =>
                            detail.kind === "movie"
                              ? { ...prev, movie_wait_hours: v }
                              : { ...prev, episode_wait_hours: v }
                          )
                        }}
                      />
                    </div>
                    <div className="space-y-1">
                      <Label className="text-xs">看得懂的语言</Label>
                      <div className="flex flex-wrap gap-1 pt-0.5">
                        {LANGUAGE_PRESETS.map(l => {
                          const active = editLangList.includes(l.value)
                          return (
                            <button
                              key={l.value}
                              type="button"
                              onClick={() => toggleEditLang(l.value)}
                              className={cn(
                                "rounded-full border px-2 py-0.5 text-[10.5px] font-medium cursor-pointer",
                                active
                                  ? "border-primary bg-primary/12 text-primary"
                                  : "border-border bg-background text-muted-foreground"
                              )}
                            >
                              {l.label}
                            </button>
                          )
                        })}
                      </div>
                      <Input
                        className="h-7.5 text-[11px]"
                        placeholder="逗号分隔，如 zh,en"
                        value={editLangInput}
                        onChange={e => setEditLangInput(e.target.value)}
                      />
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-5 pt-0.5">
                    <label className="flex items-center gap-2">
                      <Switch
                        checked={editSmartPolicy.exclude_dv_p5}
                        onCheckedChange={v => setEditSmartPolicy(prev => ({ ...prev, exclude_dv_p5: v }))}
                      />
                      <span>排除 DV P5</span>
                    </label>
                    <label className="flex items-center gap-2">
                      <Switch
                        checked={editSmartPolicy.strict_resolution}
                        onCheckedChange={v => setEditSmartPolicy(prev => ({ ...prev, strict_resolution: v }))}
                      />
                      <span>严格匹配目标分辨率</span>
                    </label>
                  </div>
                </div>
              )}

              {detail.kind === "tv" && availableSeasons.length > 0 && (
                <SeasonChipsPicker
                  seasons={availableSeasons}
                  selected={editSeasons}
                  onChange={setEditSeasons}
                  label="追踪季数（修改后按 diff 增删范围，已入库集不会丢失）"
                />
              )}

              <div className="flex flex-wrap items-center gap-6 pt-1">
                {detail.kind === "tv" && (
                  <label className="flex items-center gap-2">
                    <Switch checked={editFollowFuture} onCheckedChange={setEditFollowFuture} />
                    <span>持续追新季 / 未来播出集</span>
                  </label>
                )}
                <label className="flex items-center gap-2">
                  <Switch checked={editUpgrade} onCheckedChange={setEditUpgrade} />
                  <span>允许无痛洗版（旧文件进延迟回收站）</span>
                </label>
              </div>

              <SourceChipsPicker
                sources={availableSources}
                selected={editSourceIds}
                onChange={setEditSourceIds}
                label="订阅源与优先级"
              />

              <div className="flex justify-end border-t border-border pt-3">
                <Button size="sm" onClick={() => void handleSaveInlinePolicy()} disabled={savingPolicy || noSourceSelected}>
                  <Save className="h-3.5 w-3.5" />
                  {savingPolicy ? "保存对账中..." : "保存配置并立即对账"}
                </Button>
              </div>
            </div>
          )}
        </div>
      )}
    </SlidePanel>
  )
}
