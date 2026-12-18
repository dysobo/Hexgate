import { useCallback, useEffect, useState } from "react"
import {
  AlertTriangle,
  ArrowRight,
  Layers,
  Loader2,
  RefreshCw,
  Save,
  Trash2,
} from "lucide-react"
import SlidePanel from "@/components/SlidePanel"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { apiQuery } from "@/lib/query"
import { getErrorMessage } from "@/lib/config"
import { useServerEvent } from "@/lib/sse"
import { useToast } from "@/lib/toast"

interface EpisodePlanSummary {
  plan_key: string
  subscription_id?: number
  tmdb_id: number
  media_type: string
  media_title: string
  total_files: number
  selected_files: number
  completed_files: number
  split_package_detected: boolean
  split_package_reason?: string
  updated_at: string
}

interface EpisodePlanRow {
  id: number
  plan_key: string
  file_index: number
  file_path: string
  file_size: number
  source_season: number
  source_episode: number
  library_season: number
  library_episode: number
  canonical_season: number
  canonical_episode: number
  selected: boolean
  organize_status: string
  split_package_detected: boolean
  split_package_reason?: string
  note?: string
}

interface EpisodePlanDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialPlanKey?: string
}

function fmtSE(s: number, e: number): string {
  if (s <= 0 && e <= 0) return "-"
  return `S${String(Math.max(0, s)).padStart(2, "0")}E${String(Math.max(0, e)).padStart(2, "0")}`
}

export default function EpisodePlanDrawer({ open, onOpenChange, initialPlanKey }: EpisodePlanDrawerProps) {
  const { toast } = useToast()
  const [summaries, setSummaries] = useState<EpisodePlanSummary[]>([])
  const [activeKey, setActiveKey] = useState<string>(initialPlanKey || "")
  const [rows, setRows] = useState<EpisodePlanRow[]>([])
  const [splitDetected, setSplitDetected] = useState(false)
  const [splitReason, setSplitReason] = useState("")
  const [loadingList, setLoadingList] = useState(false)
  const [loadingDetail, setLoadingDetail] = useState(false)
  const [saving, setSaving] = useState(false)
  const [dirtyMap, setDirtyMap] = useState<Record<number, Partial<EpisodePlanRow>>>({})

  const loadSummaries = useCallback(async () => {
    setLoadingList(true)
    try {
      const data = await apiQuery<{ plans: EpisodePlanSummary[] }>("/api/organizer/plans")
      const list = data.plans || []
      setSummaries(list)
      setActiveKey((prev) => prev || initialPlanKey || list[0]?.plan_key || "")
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "加载整理计划失败") })
    } finally {
      setLoadingList(false)
    }
  }, [initialPlanKey, toast])

  const loadPlanDetail = useCallback(
    async (planKey: string) => {
      if (!planKey) {
        setRows([])
        return
      }
      setLoadingDetail(true)
      try {
        const data = await apiQuery<{
          items: EpisodePlanRow[]
          split_package_detected: boolean
          split_package_reason?: string
        }>(`/api/organizer/plans?plan_key=${encodeURIComponent(planKey)}`)
        setRows(data.items || [])
        setSplitDetected(Boolean(data.split_package_detected))
        setSplitReason(data.split_package_reason || "")
        setDirtyMap({})
      } catch (err) {
        toast({ variant: "error", text: getErrorMessage(err, "加载计划明细失败") })
      } finally {
        setLoadingDetail(false)
      }
    },
    [toast],
  )

  useEffect(() => {
    if (open) {
      if (initialPlanKey) setActiveKey(initialPlanKey)
      void loadSummaries()
    }
  }, [open, initialPlanKey, loadSummaries])

  useEffect(() => {
    if (open && activeKey) {
      void loadPlanDetail(activeKey)
    }
  }, [open, activeKey, loadPlanDetail])

  useServerEvent(
    ["downloads"],
    () => {
      if (open) {
        void loadSummaries()
        if (activeKey) void loadPlanDetail(activeKey)
      }
    },
    open,
  )

  const patchRowLocal = (id: number, patch: Partial<EpisodePlanRow>) => {
    setRows((prev) => prev.map((r) => (r.id === id ? { ...r, ...patch } : r)))
    setDirtyMap((prev) => ({ ...prev, [id]: { ...(prev[id] || {}), ...patch } }))
  }

  const handleSave = async () => {
    if (!activeKey) return
    const entries = Object.entries(dirtyMap)
    if (entries.length === 0) return
    setSaving(true)
    try {
      const patches = entries.map(([idStr, p]) => ({
        id: Number(idStr),
        selected: p.selected,
        library_season: p.library_season,
        library_episode: p.library_episode,
      }))
      const data = await apiQuery<{ items: EpisodePlanRow[] }>(
        `/api/organizer/plans/${encodeURIComponent(activeKey)}`,
        { method: "PATCH", body: JSON.stringify({ patches }) },
      )
      setRows(data.items || [])
      setDirtyMap({})
      toast({ variant: "success", text: `三坐标计划已保存，共更新 ${patches.length} 条文件映射` })
      void loadSummaries()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "保存失败") })
    } finally {
      setSaving(false)
    }
  }

  const handleDeletePlan = async (planKey: string) => {
    try {
      await apiQuery(`/api/organizer/plans/${encodeURIComponent(planKey)}`, { method: "DELETE" })
      toast({ variant: "success", text: `已移除整理计划 ${planKey}` })
      if (activeKey === planKey) {
        setActiveKey("")
        setRows([])
      }
      void loadSummaries()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "删除失败") })
    }
  }

  const dirtyCount = Object.keys(dirtyMap).length

  return (
    <SlidePanel
      open={open}
      onClose={() => onOpenChange(false)}
      title="三坐标逐文件整理计划"
      description="查看并调整每个文件的 源季集 → 入库季集 → TMDB 规范季集 映射，支持拆分合集逐集勾选"
      width="896px"
    >
      <div className="space-y-4">
        <div className="flex items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-1.5">
            {summaries.map((s) => (
              <button
                key={s.plan_key}
                type="button"
                onClick={() => setActiveKey(s.plan_key)}
                className={`rounded-full px-3 py-1 text-xs border transition-all flex items-center gap-1.5 ${
                  activeKey === s.plan_key
                    ? "border-primary bg-primary/15 text-primary font-medium"
                    : "border-border/70 bg-card/50 text-muted-foreground hover:text-foreground"
                }`}
              >
                <span className="truncate max-w-[160px]">{s.media_title || s.plan_key}</span>
                <span className="text-[10px] opacity-80">
                  {s.selected_files}/{s.total_files}
                </span>
                {s.split_package_detected && <AlertTriangle className="h-3 w-3 text-amber-500" />}
              </button>
            ))}
          </div>
          <Button variant="ghost" size="sm" onClick={() => void loadSummaries()} disabled={loadingList}>
            <RefreshCw className={`h-3.5 w-3.5 ${loadingList ? "animate-spin" : ""}`} />
          </Button>
        </div>

        {summaries.length === 0 && !loadingList ? (
          <EmptyState
            icon={<Layers className="h-8 w-8 text-muted-foreground/60" />}
            title="暂无三坐标整理计划"
            description="通过「智能链接提交」或拆季任务生成计划后，可在此逐文件勾选与覆写入库季集。"
          />
        ) : (
          <div className="space-y-3">
            {splitDetected && (
              <div className="rounded-xl border border-amber-500/35 bg-amber-500/10 px-3.5 py-2.5 text-xs text-amber-700 dark:text-amber-300 flex items-start gap-2">
                <AlertTriangle className="h-4 w-4 shrink-0 mt-0.5" />
                <div>
                  <div className="font-semibold">检测到拆分合集 / 跨季重映射</div>
                  {splitReason && <div className="mt-0.5 opacity-90">{splitReason}</div>}
                </div>
              </div>
            )}

            {loadingDetail ? (
              <div className="py-12 flex items-center justify-center text-xs text-muted-foreground gap-2">
                <Loader2 className="h-4 w-4 animate-spin" />
                加载文件三坐标...
              </div>
            ) : (
              <div className="rounded-2xl border border-border/70 overflow-hidden bg-card/50">
                {/* 移动端堆叠卡片视图 */}
                <div className="max-h-[460px] overflow-y-auto divide-y divide-border/50 md:hidden">
                  {rows.map((r) => (
                    <div
                      key={r.id}
                      className={`space-y-2 p-3 text-xs ${r.selected ? "" : "opacity-55"}`}
                    >
                      <div className="flex items-start gap-2">
                        <input
                          type="checkbox"
                          checked={r.selected}
                          onChange={(e) => patchRowLocal(r.id, { selected: e.target.checked })}
                          className="mt-0.5 shrink-0 rounded border-input accent-primary"
                        />
                        <div className="min-w-0 flex-1">
                          <div className="break-all font-mono text-[11.5px] leading-snug text-foreground" title={r.file_path}>
                            {r.file_path}
                          </div>
                          {r.note && <div className="mt-0.5 break-words text-[10.5px] text-amber-600 dark:text-amber-400">{r.note}</div>}
                        </div>
                        <Badge
                          variant={
                            r.organize_status === "completed"
                              ? "success"
                              : r.organize_status === "failed"
                                ? "destructive"
                                : r.selected
                                  ? "blue"
                                  : "outline"
                          }
                          className="shrink-0 text-[10px]"
                        >
                          {r.organize_status === "completed"
                            ? "已整理"
                            : r.organize_status === "failed"
                              ? "失败"
                              : r.selected
                                ? "待整理"
                                : "跳过"}
                        </Badge>
                      </div>
                      <div className="flex flex-wrap items-center justify-between gap-2 pl-5">
                        <div className="flex items-center gap-1.5 font-mono text-[11px] text-muted-foreground">
                          <span>源 {fmtSE(r.source_season, r.source_episode)}</span>
                          <ArrowRight className="h-3 w-3 opacity-60" />
                          <span className="text-primary">TMDB {fmtSE(r.canonical_season, r.canonical_episode)}</span>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <span className="text-[11px] text-muted-foreground">S</span>
                          <Input
                            type="number"
                            min={0}
                            value={r.library_season}
                            onChange={(e) => patchRowLocal(r.id, { library_season: Number(e.target.value) || 0 })}
                            className="h-8 w-14 px-2 py-1 text-center text-xs font-mono [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                          />
                          <span className="text-[11px] text-muted-foreground">E</span>
                          <Input
                            type="number"
                            min={0}
                            value={r.library_episode}
                            onChange={(e) => patchRowLocal(r.id, { library_episode: Number(e.target.value) || 0 })}
                            className="h-8 w-14 px-2 py-1 text-center text-xs font-mono [appearance:textfield] [&::-webkit-inner-spin-button]:appearance-none [&::-webkit-outer-spin-button]:appearance-none"
                          />
                        </div>
                      </div>
                    </div>
                  ))}
                </div>

                {/* 桌面端六列表格视图 */}
                <div className="hidden md:block overflow-x-auto">
                  <div className="min-w-[680px]">
                    <div className="grid grid-cols-[28px_1fr_92px_138px_92px_72px] gap-2 px-3 py-2 text-[11px] font-medium text-muted-foreground border-b border-border/60 bg-muted/30">
                      <span>选</span>
                      <span>文件路径</span>
                      <span>源坐标</span>
                      <span>入库坐标（可改）</span>
                      <span>TMDB 规范</span>
                      <span>状态</span>
                    </div>
                    <div className="max-h-[420px] overflow-y-auto divide-y divide-border/50">
                      {rows.map((r) => (
                        <div
                          key={r.id}
                          className={`grid grid-cols-[28px_1fr_92px_138px_92px_72px] gap-2 items-center px-3 py-2 text-xs ${
                            r.selected ? "" : "opacity-55"
                          }`}
                        >
                          <input
                            type="checkbox"
                            checked={r.selected}
                            onChange={(e) => patchRowLocal(r.id, { selected: e.target.checked })}
                            className="rounded border-input accent-primary"
                          />
                          <div className="min-w-0">
                            <div className="truncate font-mono text-[11px]" title={r.file_path}>
                              {r.file_path}
                            </div>
                            {r.note && <div className="text-[10px] text-amber-600 dark:text-amber-400 truncate">{r.note}</div>}
                          </div>
                          <div className="font-mono text-[11px] text-muted-foreground">
                            {fmtSE(r.source_season, r.source_episode)}
                          </div>
                          <div className="flex items-center gap-1">
                            <span className="text-[10px] text-muted-foreground">S</span>
                            <Input
                              type="number"
                              min={0}
                              value={r.library_season}
                              onChange={(e) => patchRowLocal(r.id, { library_season: Number(e.target.value) || 0 })}
                              className="h-7 w-12 px-1.5 py-0.5 text-[11px] font-mono"
                            />
                            <span className="text-[10px] text-muted-foreground">E</span>
                            <Input
                              type="number"
                              min={0}
                              value={r.library_episode}
                              onChange={(e) => patchRowLocal(r.id, { library_episode: Number(e.target.value) || 0 })}
                              className="h-7 w-12 px-1.5 py-0.5 text-[11px] font-mono"
                            />
                          </div>
                          <div className="font-mono text-[11px] text-primary flex items-center gap-1">
                            <ArrowRight className="h-3 w-3 opacity-60" />
                            {fmtSE(r.canonical_season, r.canonical_episode)}
                          </div>
                          <div>
                            <Badge
                              variant={
                                r.organize_status === "completed"
                                  ? "success"
                                  : r.organize_status === "failed"
                                    ? "destructive"
                                    : r.selected
                                      ? "blue"
                                      : "outline"
                              }
                              className="text-[10px]"
                            >
                              {r.organize_status === "completed"
                                ? "已整理"
                                : r.organize_status === "failed"
                                  ? "失败"
                                  : r.selected
                                    ? "待整理"
                                    : "跳过"}
                            </Badge>
                          </div>
                        </div>
                      ))}
                    </div>
                  </div>
                </div>
              </div>
            )}

            <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
              {activeKey ? (
                <Button
                  variant="ghost"
                  size="sm"
                  className="text-destructive hover:text-destructive gap-1.5"
                  onClick={() => void handleDeletePlan(activeKey)}
                >
                  <Trash2 className="h-3.5 w-3.5" />
                  删除该计划
                </Button>
              ) : (
                <div />
              )}
              <div className="ml-auto flex items-center gap-2">
                <Button variant="outline" size="sm" onClick={() => onOpenChange(false)}>
                  关闭
                </Button>
                <Button size="sm" onClick={handleSave} disabled={saving || dirtyCount === 0} className="gap-1.5">
                  {saving ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
                  保存改动{dirtyCount > 0 ? ` (${dirtyCount})` : ""}
                </Button>
              </div>
            </div>
          </div>
        )}
      </div>
    </SlidePanel>
  )
}
