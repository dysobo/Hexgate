import { useCallback, useEffect, useMemo, useState } from "react"
import {
  AlertCircle,
  ArrowDown,
  ArrowDownToLine,
  ArrowUp,
  ArrowUpToLine,
  Check,
  CheckSquare,
  Copy,
  FileVideo,
  FolderInput,
  Gauge,
  HardDrive,
  Loader2,
  Pause,
  Pencil,
  Play,
  Plus,
  Radio,
  RefreshCw,
  Save,
  Scale,
  Search,
  ShieldCheck,
  SlidersHorizontal,
  Square,
  Tag,
  Trash2,
  Users,
  X,
} from "lucide-react"
import { apiFetch } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import SlidePanel from "@/components/SlidePanel"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { SegmentedControl } from "@/components/ui/segmented-control"
import type { DownloaderFile, DownloaderPeer, DownloaderTask, DownloaderTracker } from "@/pages/subscriptions/types"
import {
  extractTrackerHost,
  formatBytes,
  formatDuration,
  formatETA,
  formatSpeed,
  formatUnixTime,
  getTaskStateMeta,
  isTaskPaused,
  isVideoFilename,
  parseTagInput,
} from "./utils"

type Props = {
  open: boolean
  onClose: () => void
  downloaderId: string
  downloaderType: string
  task: DownloaderTask | null
  existingCategories: string[]
  onActionDone: () => void
  onRequestMove: (task: DownloaderTask) => void
  onRequestDelete: (task: DownloaderTask) => void
}

type DetailTab = "overview" | "files" | "trackers" | "peers"
type ShareLimitMode = "global" | "unlimited" | "custom"

function parseShareMode(val?: number): { mode: ShareLimitMode; value: string } {
  if (val === undefined || val === null || val <= -1.5) return { mode: "global", value: "" }
  if (val < 0) return { mode: "unlimited", value: "" }
  return { mode: "custom", value: String(val) }
}

function trackerStatusBadge(status?: string) {
  switch (status) {
    case "working":
      return <Badge variant="success" className="text-[10px]">正常</Badge>
    case "updating":
      return <Badge variant="blue" className="text-[10px]">汇报中</Badge>
    case "error":
      return <Badge variant="destructive" className="text-[10px]">异常</Badge>
    case "disabled":
      return <Badge variant="outline" className="text-[10px]">未启用</Badge>
    default:
      return <Badge variant="default" className="text-[10px]">待连接</Badge>
  }
}

export default function TorrentDetailDrawer({
  open,
  onClose,
  downloaderId,
  downloaderType,
  task,
  existingCategories,
  onActionDone,
  onRequestMove,
  onRequestDelete,
}: Props) {
  const { toast } = useToast()
  const isQB = downloaderType === "qbittorrent"

  const [tab, setTab] = useState<DetailTab>("overview")
  const [detail, setDetail] = useState<DownloaderTask | null>(null)
  const [loadingDetail, setLoadingDetail] = useState(false)
  const [actionBusy, setActionBusy] = useState<string | null>(null)
  const [copiedHash, setCopiedHash] = useState(false)

  // Metadata editing state
  const [catInput, setCatInput] = useState("")
  const [tagsInput, setTagsInput] = useState("")
  const [dlLimitKB, setDlLimitKB] = useState("0")
  const [upLimitKB, setUpLimitKB] = useState("0")

  // Share limits state
  const [ratioMode, setRatioMode] = useState<ShareLimitMode>("global")
  const [ratioInput, setRatioInput] = useState("2.0")
  const [seedTimeMode, setSeedTimeMode] = useState<ShareLimitMode>("global")
  const [seedTimeInput, setSeedTimeInput] = useState("10080")

  // Tracker editing state
  const [addingTrackers, setAddingTrackers] = useState(false)
  const [newTrackerURLs, setNewTrackerURLs] = useState("")
  const [editingTrackerURL, setEditingTrackerURL] = useState<string | null>(null)
  const [editTrackerDraft, setEditTrackerDraft] = useState("")

  // Peer search state
  const [peerQuery, setPeerQuery] = useState("")

  // File selection state
  const [fileQuery, setFileQuery] = useState("")
  const [fileFilter, setFileFilter] = useState<"all" | "video" | "selected">("all")
  const [selectedSet, setSelectedSet] = useState<Set<number>>(new Set())
  const [filesDirty, setFilesDirty] = useState(false)

  const currentTask = detail && task && detail.info_hash === task.info_hash ? detail : task

  const fetchDetail = useCallback(async (hash: string) => {
    setLoadingDetail(true)
    try {
      const res = await apiFetch(
        `/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/${encodeURIComponent(hash)}?include_files=1&include_trackers=1&include_peers=1`,
      )
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "加载种子详情失败")
      const t = data.task as DownloaderTask
      setDetail(t)
      const sel = new Set<number>()
      for (const f of t.files || []) {
        if (f.selected) sel.add(f.index)
      }
      setSelectedSet(sel)
      setFilesDirty(false)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setLoadingDetail(false)
    }
  }, [downloaderId, toast])

  const taskHash = task?.info_hash || ""

  useEffect(() => {
    if (!open || !taskHash) {
      setDetail(null)
      setFilesDirty(false)
      return
    }
    setTab("overview")
    setFileQuery("")
    setFileFilter("all")
    setPeerQuery("")
    setAddingTrackers(false)
    setNewTrackerURLs("")
    setEditingTrackerURL(null)
    void fetchDetail(taskHash)
  }, [open, taskHash, fetchDetail])

  useEffect(() => {
    if (!detail) return
    setCatInput(detail.category || "")
    setTagsInput((detail.tags || []).join(", "))
    setDlLimitKB(String(Math.round((detail.download_limit || 0) / 1024)))
    setUpLimitKB(String(Math.round((detail.upload_limit || 0) / 1024)))
    const r = parseShareMode(detail.ratio_limit)
    setRatioMode(r.mode)
    setRatioInput(r.value || "2.0")
    const s = parseShareMode(detail.seeding_time_limit_min)
    setSeedTimeMode(s.mode)
    setSeedTimeInput(s.value || "10080")
  }, [detail])

  const runQuickAction = async (kind: "pause" | "resume" | "recheck" | "reannounce") => {
    if (!currentTask) return
    setActionBusy(kind)
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/${kind}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "操作失败")
      const label =
        kind === "pause"
          ? "已暂停任务"
          : kind === "resume"
            ? "已恢复任务"
            : kind === "recheck"
              ? "已触发强制校验"
              : "已向 Tracker 重新汇报"
      toast({ variant: "success", text: label })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleSaveOrg = async () => {
    if (!currentTask) return
    setActionBusy("org")
    try {
      if (isQB) {
        const resCat = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/category`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            info_hash: currentTask.info_hash,
            category: catInput.trim(),
          }),
        })
        const dCat = await resCat.json()
        if (!resCat.ok) throw new Error(dCat.error || "更新分类失败")
      }
      const resTags = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/tags`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          info_hash: currentTask.info_hash,
          tags: parseTagInput(tagsInput),
          mode: "set",
        }),
      })
      const dTags = await resTags.json()
      if (!resTags.ok) throw new Error(dTags.error || "更新标签失败")
      toast({ variant: "success", text: "已保存分类与标签" })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleSaveTaskLimits = async () => {
    if (!currentTask) return
    setActionBusy("limits")
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/limits`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          info_hash: currentTask.info_hash,
          download_bps: Math.max(0, Math.round((Number(dlLimitKB) || 0) * 1024)),
          upload_bps: Math.max(0, Math.round((Number(upLimitKB) || 0) * 1024)),
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存单任务限速失败")
      toast({ variant: "success", text: "已更新单任务限速" })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleSaveFileSelection = async () => {
    if (!currentTask) return
    setActionBusy("files")
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/files`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          info_hash: currentTask.info_hash,
          selected_indices: Array.from(selectedSet),
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "更新文件勾选失败")
      toast({ variant: "success", text: `已保存文件勾选（选中 ${selectedSet.size} 个文件）` })
      setFilesDirty(false)
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleToggleOption = async (
    key: "force_start" | "sequential_download" | "first_last_piece_prio" | "super_seeding" | "auto_tmm",
    nextVal: boolean,
  ) => {
    if (!currentTask) return
    setActionBusy(`opt:${key}`)
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/options`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash, [key]: nextVal }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "更新下载策略失败")
      toast({ variant: "success", text: "已更新任务下载策略" })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleQueueAction = async (action: "top" | "up" | "down" | "bottom") => {
    if (!currentTask) return
    setActionBusy(`queue:${action}`)
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/queue`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash, action }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "调整队列顺序失败")
      const label = action === "top" ? "置顶" : action === "up" ? "上移" : action === "down" ? "下移" : "置底"
      toast({ variant: "success", text: `已将任务队列${label}` })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleSaveShareLimits = async () => {
    if (!currentTask) return
    setActionBusy("share")
    try {
      const ratio_limit =
        ratioMode === "global" ? -2 : ratioMode === "unlimited" ? -1 : Math.max(0, Number(ratioInput) || 0)
      const seeding_time_limit_min =
        seedTimeMode === "global"
          ? -2
          : seedTimeMode === "unlimited"
            ? -1
            : Math.max(0, Math.round(Number(seedTimeInput) || 0))
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/share-limits`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          info_hash: currentTask.info_hash,
          ratio_limit,
          seeding_time_limit_min,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存分享率与保种上限失败")
      toast({ variant: "success", text: "已保存单任务保种上限" })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleAddTrackers = async () => {
    if (!currentTask) return
    const urls = newTrackerURLs
      .split(/\r?\n/)
      .map(s => s.trim())
      .filter(Boolean)
    if (urls.length === 0) return
    setActionBusy("trk:add")
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/trackers`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash, action: "add", urls }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "添加 Tracker 失败")
      toast({ variant: "success", text: `已添加 ${urls.length} 条 Tracker` })
      setNewTrackerURLs("")
      setAddingTrackers(false)
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleEditTracker = async (oldURL: string) => {
    if (!currentTask) return
    const nextURL = editTrackerDraft.trim()
    if (!nextURL || nextURL === oldURL) {
      setEditingTrackerURL(null)
      return
    }
    setActionBusy("trk:edit")
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/trackers`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash, action: "edit", old_url: oldURL, new_url: nextURL }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "修改 Tracker 失败")
      toast({ variant: "success", text: "已修改 Tracker 地址" })
      setEditingTrackerURL(null)
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const handleRemoveTracker = async (url: string) => {
    if (!currentTask) return
    setActionBusy(`trk:rm:${url}`)
    try {
      const res = await apiFetch(`/api/downloaders/${encodeURIComponent(downloaderId)}/tasks/trackers`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ info_hash: currentTask.info_hash, action: "remove", urls: [url] }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "删除 Tracker 失败")
      toast({ variant: "success", text: "已删除 Tracker" })
      onActionDone()
      void fetchDetail(currentTask.info_hash)
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err) })
    } finally {
      setActionBusy(null)
    }
  }

  const files: DownloaderFile[] = useMemo(() => currentTask?.files || [], [currentTask?.files])
  const trackers: DownloaderTracker[] = useMemo(() => currentTask?.trackers || [], [currentTask?.trackers])
  const peers: DownloaderPeer[] = useMemo(() => currentTask?.peers || [], [currentTask?.peers])

  const filteredPeers = useMemo(() => {
    const q = peerQuery.trim().toLowerCase()
    if (!q) return peers
    return peers.filter(
      p =>
        p.ip.toLowerCase().includes(q) ||
        (p.client || "").toLowerCase().includes(q) ||
        (p.country || "").toLowerCase().includes(q) ||
        (p.country_code || "").toLowerCase().includes(q),
    )
  }, [peers, peerQuery])

  const filteredFiles = useMemo(() => {
    const q = fileQuery.trim().toLowerCase()
    return files.filter(f => {
      if (fileFilter === "video" && !isVideoFilename(f.name)) return false
      if (fileFilter === "selected" && !selectedSet.has(f.index)) return false
      if (q && !f.name.toLowerCase().includes(q)) return false
      return true
    })
  }, [files, fileQuery, fileFilter, selectedSet])

  const selectedBytes = useMemo(() => {
    let total = 0
    for (const f of files) {
      if (selectedSet.has(f.index)) total += f.size
    }
    return total
  }, [files, selectedSet])

  const toggleFile = (idx: number) => {
    setSelectedSet(prev => {
      const next = new Set(prev)
      if (next.has(idx)) next.delete(idx)
      else next.add(idx)
      return next
    })
    setFilesDirty(true)
  }

  const applyBatchFileSelect = (mode: "all" | "none" | "video") => {
    const next = new Set<number>()
    if (mode === "all") {
      for (const f of files) next.add(f.index)
    } else if (mode === "video") {
      for (const f of files) {
        if (isVideoFilename(f.name)) next.add(f.index)
      }
    }
    setSelectedSet(next)
    setFilesDirty(true)
  }

  const copyHash = () => {
    if (!currentTask) return
    void navigator.clipboard?.writeText(currentTask.info_hash)
    setCopiedHash(true)
    setTimeout(() => setCopiedHash(false), 1500)
  }

  const stateMeta = getTaskStateMeta(currentTask?.state || "")
  const paused = currentTask ? isTaskPaused(currentTask) : false
  const pct = currentTask ? Math.min(100, Math.max(0, currentTask.progress * 100)) : 0

  return (
    <SlidePanel
      open={open}
      onClose={onClose}
      title={currentTask?.name || "种子详情"}
      description={currentTask ? `${stateMeta.label} · ${pct.toFixed(1)}% · ${formatBytes(currentTask.total_size)}` : undefined}
      width="700px"
    >
      {!currentTask ? null : (
        <div className="space-y-4">
          {/* Quick Actions Bar */}
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {paused ? (
                <Button
                  size="sm"
                  className="h-8 text-xs"
                  disabled={actionBusy !== null}
                  onClick={() => void runQuickAction("resume")}
                >
                  {actionBusy === "resume" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Play className="mr-1.5 h-3.5 w-3.5" />}
                  开始
                </Button>
              ) : (
                <Button
                  size="sm"
                  variant="outline"
                  className="h-8 text-xs"
                  disabled={actionBusy !== null}
                  onClick={() => void runQuickAction("pause")}
                >
                  {actionBusy === "pause" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Pause className="mr-1.5 h-3.5 w-3.5" />}
                  暂停
                </Button>
              )}
              <Button
                size="sm"
                variant="outline"
                className="h-8 text-xs"
                disabled={actionBusy !== null}
                onClick={() => void runQuickAction("recheck")}
              >
                {actionBusy === "recheck" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <ShieldCheck className="mr-1.5 h-3.5 w-3.5" />}
                校验
              </Button>
              <Button
                size="sm"
                variant="outline"
                className="h-8 text-xs"
                disabled={actionBusy !== null}
                onClick={() => void runQuickAction("reannounce")}
              >
                {actionBusy === "reannounce" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Radio className="mr-1.5 h-3.5 w-3.5" />}
                汇报
              </Button>
              <Button
                size="sm"
                variant="outline"
                className="h-8 text-xs"
                disabled={actionBusy !== null}
                onClick={() => onRequestMove(currentTask)}
              >
                <FolderInput className="mr-1.5 h-3.5 w-3.5" />
                移动目录
              </Button>
            </div>
            <div className="flex items-center gap-1.5">
              <Button
                size="icon-sm"
                variant="ghost"
                className="h-8 w-8"
                onClick={() => void fetchDetail(currentTask.info_hash)}
                disabled={loadingDetail}
                title="刷新详情"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${loadingDetail ? "animate-spin" : ""}`} />
              </Button>
              <Button
                size="sm"
                variant="ghost"
                className="h-8 px-2.5 text-xs text-destructive hover:bg-destructive/10 hover:text-destructive"
                onClick={() => onRequestDelete(currentTask)}
              >
                <Trash2 className="mr-1 h-3.5 w-3.5" />
                删除
              </Button>
            </div>
          </div>

          {/* Error Callout */}
          {currentTask.error_message && (
            <div className="flex items-start gap-2.5 rounded-xl border border-destructive/30 bg-destructive/8 p-3 text-xs text-destructive">
              <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
              <div className="min-w-0 break-all">{currentTask.error_message}</div>
            </div>
          )}

          {/* Segmented Tabs */}
          <SegmentedControl<DetailTab>
            value={tab}
            onChange={setTab}
            options={[
              {
                value: "overview",
                label: (
                  <>
                    <span className="sm:hidden">概览</span>
                    <span className="hidden sm:inline">概览与设置</span>
                  </>
                ),
              },
              { value: "files", label: `文件 (${files.length})` },
              { value: "trackers", label: `Tracker (${trackers.length})` },
              { value: "peers", label: `节点 (${peers.length})` },
            ]}
            className="w-fit max-w-full"
          />

          {tab === "overview" && (
            <div className="space-y-4">
              {/* Progress & Speed Card */}
              <div className="rounded-2xl border border-border bg-card p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Badge variant={stateMeta.badgeVariant}>{stateMeta.label}</Badge>
                    {currentTask.category && <Badge variant="outline">分类：{currentTask.category}</Badge>}
                  </div>
                  <span className="font-mono text-sm font-semibold tabular-nums">{pct.toFixed(2)}%</span>
                </div>
                <div className="h-2 w-full overflow-hidden rounded-full bg-secondary">
                  <div className={`h-full rounded-full transition-all ${stateMeta.barClass}`} style={{ width: `${pct}%` }} />
                </div>
                <div className="grid grid-cols-2 gap-3 pt-1 sm:grid-cols-4">
                  <div>
                    <div className="text-[11px] text-muted-foreground">下载速度</div>
                    <div className="mt-0.5 font-mono text-xs font-semibold text-primary tabular-nums">
                      {formatSpeed(currentTask.download_speed)}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px] text-muted-foreground">上传速度</div>
                    <div className="mt-0.5 font-mono text-xs font-semibold text-emerald-600 dark:text-emerald-400 tabular-nums">
                      {formatSpeed(currentTask.upload_speed)}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px] text-muted-foreground">分享率</div>
                    <div className="mt-0.5 font-mono text-xs font-semibold tabular-nums">
                      {(currentTask.ratio || 0).toFixed(2)}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px] text-muted-foreground">预计剩余</div>
                    <div className="mt-0.5 font-mono text-xs font-semibold tabular-nums">
                      {formatETA(currentTask.eta)}
                    </div>
                  </div>
                </div>
              </div>

              {/* Structured Info Table */}
              <div className="hg-inset-group divide-y divide-border text-xs">
                <div className="flex items-center justify-between gap-3 px-3.5 py-2.5">
                  <span className="text-muted-foreground shrink-0">Info Hash</span>
                  <button
                    type="button"
                    onClick={copyHash}
                    className="inline-flex min-w-0 items-center gap-1.5 font-mono text-[11px] text-foreground hover:text-primary cursor-pointer"
                    title="点击复制 Info Hash"
                  >
                    <span className="truncate">{currentTask.info_hash}</span>
                    {copiedHash ? <Check className="h-3.5 w-3.5 shrink-0 text-emerald-500" /> : <Copy className="h-3.5 w-3.5 shrink-0 opacity-65" />}
                  </button>
                </div>
                <div className="flex items-center justify-between gap-3 px-3.5 py-2.5">
                  <span className="text-muted-foreground shrink-0">已下载 / 总大小</span>
                  <span className="font-mono tabular-nums">
                    {formatBytes(currentTask.downloaded_bytes)} / {formatBytes(currentTask.total_size)}
                  </span>
                </div>
                <div className="flex items-center justify-between gap-3 px-3.5 py-2.5">
                  <span className="text-muted-foreground shrink-0">累计上传 / 做种时长</span>
                  <span className="font-mono tabular-nums">
                    {formatBytes(currentTask.uploaded_bytes)} · {formatDuration(currentTask.seeding_time_sec)}
                  </span>
                </div>
                <div className="flex items-center justify-between gap-3 px-3.5 py-2.5">
                  <span className="text-muted-foreground shrink-0">连接节点 (做种 / 下载)</span>
                  <span className="font-mono tabular-nums">
                    {currentTask.num_seeds ?? 0} / {currentTask.num_leechs ?? 0}
                  </span>
                </div>
                <div className="flex flex-col gap-0.5 px-3.5 py-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
                  <span className="text-muted-foreground shrink-0">添加时间 / 完成时间</span>
                  <span className="font-mono text-[11px] tabular-nums sm:text-right">
                    {formatUnixTime(currentTask.added_at)} · {formatUnixTime(currentTask.completed_at)}
                  </span>
                </div>
                <div className="flex items-start justify-between gap-3 px-3.5 py-2.5">
                  <span className="text-muted-foreground shrink-0">保存目录</span>
                  <span className="break-all text-right font-mono text-[11px]">{currentTask.save_path || "—"}</span>
                </div>
                {currentTask.content_path && currentTask.content_path !== currentTask.save_path && (
                  <div className="flex items-start justify-between gap-3 px-3.5 py-2.5">
                    <span className="text-muted-foreground shrink-0">内容路径</span>
                    <span className="break-all text-right font-mono text-[11px]">{currentTask.content_path}</span>
                  </div>
                )}
                {currentTask.tracker && (
                  <div className="flex items-start justify-between gap-3 px-3.5 py-2.5">
                    <span className="text-muted-foreground shrink-0">主 Tracker</span>
                    <span className="break-all text-right font-mono text-[11px]">{extractTrackerHost(currentTask.tracker)}</span>
                  </div>
                )}
              </div>

              {/* Inline Category & Tags Editor */}
              <div className="rounded-2xl border border-border bg-card p-4 space-y-3">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                  <Tag className="h-3.5 w-3.5 text-primary" />
                  分类与标签
                </div>
                <div className={`grid gap-3 ${isQB ? "sm:grid-cols-2" : "grid-cols-1"}`}>
                  {isQB && (
                    <div className="space-y-1">
                      <Label className="text-[11px] text-muted-foreground">分类</Label>
                      <Input
                        list="hexgate-detail-categories"
                        value={catInput}
                        onChange={e => setCatInput(e.target.value)}
                        placeholder="留空清除分类"
                        className="h-8 text-xs"
                      />
                      {existingCategories.length > 0 && (
                        <datalist id="hexgate-detail-categories">
                          {existingCategories.map(c => (
                            <option key={c} value={c} />
                          ))}
                        </datalist>
                      )}
                    </div>
                  )}
                  <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">标签（逗号分隔）</Label>
                    <Input
                      value={tagsInput}
                      onChange={e => setTagsInput(e.target.value)}
                      placeholder="例如 hexgate, keep"
                      className="h-8 text-xs"
                    />
                  </div>
                </div>
                <div className="flex justify-end">
                  <Button size="sm" variant="outline" className="h-7.5 text-xs" disabled={actionBusy !== null} onClick={() => void handleSaveOrg()}>
                    {actionBusy === "org" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Save className="mr-1.5 h-3.5 w-3.5" />}
                    保存分类/标签
                  </Button>
                </div>
              </div>

              {/* Per-torrent Speed Limits */}
              <div className="rounded-2xl border border-border bg-card p-4 space-y-3">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                  <Gauge className="h-3.5 w-3.5 text-primary" />
                  单任务限速（0 表示不限）
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">下载限速 (KB/s)</Label>
                    <Input
                      type="number"
                      min={0}
                      value={dlLimitKB}
                      onChange={e => setDlLimitKB(e.target.value)}
                      className="h-8 text-xs tabular-nums"
                    />
                  </div>
                  <div className="space-y-1">
                    <Label className="text-[11px] text-muted-foreground">上传限速 (KB/s)</Label>
                    <Input
                      type="number"
                      min={0}
                      value={upLimitKB}
                      onChange={e => setUpLimitKB(e.target.value)}
                      className="h-8 text-xs tabular-nums"
                    />
                  </div>
                </div>
                <div className="flex justify-end">
                  <Button size="sm" variant="outline" className="h-7.5 text-xs" disabled={actionBusy !== null} onClick={() => void handleSaveTaskLimits()}>
                    {actionBusy === "limits" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Save className="mr-1.5 h-3.5 w-3.5" />}
                    应用限速
                  </Button>
                </div>
              </div>

              {/* Advanced Download Strategies & Queue Control */}
              <div className="rounded-2xl border border-border bg-card p-4 space-y-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                    <SlidersHorizontal className="h-3.5 w-3.5 text-primary" />
                    下载策略与队列顺序
                    {typeof currentTask.queue_position === "number" && currentTask.queue_position > 0 && (
                      <Badge variant="outline" className="ml-1 font-mono text-[10px]">
                        队列 #{currentTask.queue_position}
                      </Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-1">
                    <Button size="icon-sm" className="h-6.5 w-6.5" variant="outline" title="队列置顶" disabled={actionBusy !== null} onClick={() => void handleQueueAction("top")}>
                      <ArrowUpToLine className="h-3 w-3" />
                    </Button>
                    <Button size="icon-sm" className="h-6.5 w-6.5" variant="outline" title="队列上移" disabled={actionBusy !== null} onClick={() => void handleQueueAction("up")}>
                      <ArrowUp className="h-3 w-3" />
                    </Button>
                    <Button size="icon-sm" className="h-6.5 w-6.5" variant="outline" title="队列下移" disabled={actionBusy !== null} onClick={() => void handleQueueAction("down")}>
                      <ArrowDown className="h-3 w-3" />
                    </Button>
                    <Button size="icon-sm" className="h-6.5 w-6.5" variant="outline" title="队列置底" disabled={actionBusy !== null} onClick={() => void handleQueueAction("bottom")}>
                      <ArrowDownToLine className="h-3 w-3" />
                    </Button>
                  </div>
                </div>

                <div className="divide-y divide-border rounded-xl border border-border bg-background/60 text-xs">
                  {(
                    [
                      { key: "force_start", label: "强制开始 (Force Start)", desc: "忽略队列上限立即传输", checked: Boolean(currentTask.force_start), qbOnly: false },
                      { key: "sequential_download", label: "顺序下载", desc: "按顺序下载分片，适合边下边看", checked: Boolean(currentTask.sequential_download), qbOnly: false },
                      { key: "first_last_piece_prio", label: "首尾块优先", desc: "优先下载媒体头尾索引块", checked: Boolean(currentTask.first_last_piece_prio), qbOnly: true },
                      { key: "super_seeding", label: "超级做种", desc: "仅向节点分发稀缺分片", checked: Boolean(currentTask.super_seeding), qbOnly: true },
                      { key: "auto_tmm", label: "自动种子管理 (AutoTMM)", desc: "跟随分类路径自动整理目录", checked: Boolean(currentTask.auto_tmm), qbOnly: true },
                    ] as const
                  )
                    .filter(item => isQB || !item.qbOnly)
                    .map(item => (
                      <div key={item.key} className="flex items-center justify-between gap-3 px-3 py-2">
                        <div className="min-w-0">
                          <div className="font-medium text-foreground">{item.label}</div>
                          <div className="text-[10.5px] text-muted-foreground">{item.desc}</div>
                        </div>
                        <Switch
                          checked={item.checked}
                          disabled={actionBusy !== null}
                          onCheckedChange={next => void handleToggleOption(item.key, next)}
                        />
                      </div>
                    ))}
                </div>
              </div>

              {/* Per-torrent Share Ratio & Seeding Time Limits */}
              <div className="rounded-2xl border border-border bg-card p-4 space-y-3">
                <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                  <Scale className="h-3.5 w-3.5 text-primary" />
                  单任务分享率与保种上限
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="space-y-1.5">
                    <Label className="text-[11px] text-muted-foreground">分享率上限</Label>
                    <SegmentedControl<ShareLimitMode>
                      value={ratioMode}
                      onChange={setRatioMode}
                      options={[
                        { value: "global", label: "全局" },
                        { value: "unlimited", label: "不限" },
                        { value: "custom", label: "自定义" },
                      ]}
                      className="w-full grid grid-cols-3"
                    />
                    {ratioMode === "custom" && (
                      <Input
                        type="number"
                        min={0}
                        step={0.1}
                        value={ratioInput}
                        onChange={e => setRatioInput(e.target.value)}
                        className="h-8 text-xs font-mono tabular-nums"
                        placeholder="如 2.0"
                      />
                    )}
                  </div>
                  <div className="space-y-1.5">
                    <Label className="text-[11px] text-muted-foreground">保种时长上限（分钟）</Label>
                    <SegmentedControl<ShareLimitMode>
                      value={seedTimeMode}
                      onChange={setSeedTimeMode}
                      options={[
                        { value: "global", label: "全局" },
                        { value: "unlimited", label: "不限" },
                        { value: "custom", label: "自定义" },
                      ]}
                      className="w-full grid grid-cols-3"
                    />
                    {seedTimeMode === "custom" && (
                      <div className="space-y-1.5">
                        <Input
                          type="number"
                          min={0}
                          value={seedTimeInput}
                          onChange={e => setSeedTimeInput(e.target.value)}
                          className="h-8 text-xs font-mono tabular-nums"
                          placeholder="如 1440 = 24 小时"
                        />
                        <div className="flex flex-wrap gap-1">
                          {[
                            { label: "24h", val: "1440" },
                            { label: "7天", val: "10080" },
                            { label: "30天", val: "43200" },
                          ].map(p => (
                            <button
                              key={p.val}
                              type="button"
                              onClick={() => setSeedTimeInput(p.val)}
                              className="rounded-full border border-border bg-background px-2 py-0.5 text-[10px] text-muted-foreground hover:border-primary/40 hover:text-foreground cursor-pointer"
                            >
                              {p.label}
                            </button>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>
                </div>
                <div className="flex justify-end">
                  <Button size="sm" variant="outline" className="h-7.5 text-xs" disabled={actionBusy !== null} onClick={() => void handleSaveShareLimits()}>
                    {actionBusy === "share" ? <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" /> : <Save className="mr-1.5 h-3.5 w-3.5" />}
                    保存保种上限
                  </Button>
                </div>
              </div>
            </div>
          )}

          {tab === "files" && (
            <div className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="relative min-w-[180px] flex-1">
                  <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    value={fileQuery}
                    onChange={e => setFileQuery(e.target.value)}
                    placeholder="过滤文件名..."
                    className="h-8 pl-8 text-xs"
                  />
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Button size="xs" variant={fileFilter === "all" ? "secondary" : "ghost"} onClick={() => setFileFilter("all")}>
                    全部
                  </Button>
                  <Button size="xs" variant={fileFilter === "video" ? "secondary" : "ghost"} onClick={() => setFileFilter("video")}>
                    <FileVideo className="mr-1 h-3 w-3" />
                    视频
                  </Button>
                  <Button size="xs" variant={fileFilter === "selected" ? "secondary" : "ghost"} onClick={() => setFileFilter("selected")}>
                    已选 ({selectedSet.size})
                  </Button>
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border bg-card/70 px-3 py-2 text-xs">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Button size="xs" variant="outline" onClick={() => applyBatchFileSelect("all")}>全选</Button>
                  <Button size="xs" variant="outline" onClick={() => applyBatchFileSelect("video")}>仅选视频</Button>
                  <Button size="xs" variant="outline" onClick={() => applyBatchFileSelect("none")}>全不选</Button>
                  <span className="ml-1 text-[11px] text-muted-foreground tabular-nums">
                    已选 {selectedSet.size}/{files.length} · {formatBytes(selectedBytes)}
                  </span>
                </div>
                <Button
                  size="xs"
                  disabled={!filesDirty || actionBusy !== null}
                  onClick={() => void handleSaveFileSelection()}
                >
                  {actionBusy === "files" ? <Loader2 className="mr-1 h-3 w-3 animate-spin" /> : <Save className="mr-1 h-3 w-3" />}
                  保存勾选
                </Button>
              </div>

              {loadingDetail && files.length === 0 ? (
                <div className="flex items-center justify-center py-12 text-xs text-muted-foreground">
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  正在加载文件列表...
                </div>
              ) : filteredFiles.length === 0 ? (
                <div className="rounded-xl border border-border bg-card p-8 text-center text-xs text-muted-foreground">
                  {files.length === 0 ? "磁力元数据尚未就绪或无文件信息" : "没有匹配当前筛选条件的文件"}
                </div>
              ) : (
                <div className="hg-inset-group divide-y divide-border max-h-[54vh] overflow-y-auto">
                  {filteredFiles.map(f => {
                    const checked = selectedSet.has(f.index)
                    const filePct = Math.min(100, Math.max(0, (f.progress || 0) * 100))
                    return (
                      <button
                        key={f.index}
                        type="button"
                        onClick={() => toggleFile(f.index)}
                        className="flex w-full items-start gap-2.5 px-3 py-2.5 text-left transition-colors hover:bg-[var(--color-surface-hover)] cursor-pointer"
                      >
                        <span className="mt-0.5 shrink-0 text-primary">
                          {checked ? <CheckSquare className="h-4 w-4" /> : <Square className="h-4 w-4 text-muted-foreground/60" />}
                        </span>
                        <div className="min-w-0 flex-1 space-y-1">
                          <div className="flex items-center justify-between gap-2">
                            <span className={`break-all text-xs ${checked ? "font-medium text-foreground" : "text-muted-foreground line-through/60"}`}>
                              {f.name}
                            </span>
                            <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular-nums">
                              {formatBytes(f.size)} · {filePct.toFixed(0)}%
                            </span>
                          </div>
                          <div className="h-1 w-full overflow-hidden rounded-full bg-secondary">
                            <div
                              className={`h-full rounded-full ${checked ? "bg-primary" : "bg-muted-foreground/30"}`}
                              style={{ width: `${filePct}%` }}
                            />
                          </div>
                        </div>
                      </button>
                    )
                  })}
                </div>
              )}
            </div>
          )}

          {tab === "trackers" && (
            <div className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="text-xs text-muted-foreground">
                  共 {trackers.length} 条 Tracker 记录
                </div>
                <div className="flex items-center gap-1.5">
                  <Button
                    size="xs"
                    variant={addingTrackers ? "secondary" : "outline"}
                    onClick={() => setAddingTrackers(v => !v)}
                  >
                    <Plus className="mr-1 h-3 w-3" />
                    添加 Tracker
                  </Button>
                  <Button
                    size="xs"
                    variant="outline"
                    disabled={actionBusy !== null}
                    onClick={() => void runQuickAction("reannounce")}
                  >
                    {actionBusy === "reannounce" ? <Loader2 className="mr-1 h-3 w-3 animate-spin" /> : <Radio className="mr-1 h-3 w-3" />}
                    强制重新汇报
                  </Button>
                </div>
              </div>

              {addingTrackers && (
                <div className="rounded-xl border border-primary/30 bg-card p-3 space-y-2">
                  <Label className="text-[11px] font-semibold">新增 Tracker 地址（每行一条）</Label>
                  <textarea
                    rows={3}
                    value={newTrackerURLs}
                    onChange={e => setNewTrackerURLs(e.target.value)}
                    placeholder="https://tracker.example.org/announce?passkey=..."
                    className="w-full rounded-xl border border-input bg-background px-3 py-2 font-mono text-xs outline-none focus:border-primary"
                  />
                  <div className="flex justify-end gap-1.5">
                    <Button size="xs" variant="ghost" onClick={() => setAddingTrackers(false)}>
                      取消
                    </Button>
                    <Button
                      size="xs"
                      disabled={actionBusy !== null || !newTrackerURLs.trim()}
                      onClick={() => void handleAddTrackers()}
                    >
                      {actionBusy === "trk:add" && <Loader2 className="mr-1 h-3 w-3 animate-spin" />}
                      确认添加
                    </Button>
                  </div>
                </div>
              )}

              {loadingDetail && trackers.length === 0 ? (
                <div className="flex items-center justify-center py-12 text-xs text-muted-foreground">
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  正在加载 Tracker 状态...
                </div>
              ) : trackers.length === 0 ? (
                <div className="rounded-xl border border-border bg-card p-8 text-center text-xs text-muted-foreground">
                  暂无 Tracker 信息
                </div>
              ) : (
                <div className="space-y-2">
                  {trackers.map((tr, i) => {
                    const isPseudo = tr.url.startsWith("**[")
                    const isEditing = editingTrackerURL === tr.url
                    return (
                      <div key={`${tr.url}-${i}`} className="rounded-xl border border-border bg-card p-3 text-xs space-y-1.5">
                        {isEditing ? (
                          <div className="space-y-2">
                            <Input
                              value={editTrackerDraft}
                              onChange={e => setEditTrackerDraft(e.target.value)}
                              className="h-8 font-mono text-xs"
                            />
                            <div className="flex justify-end gap-1.5">
                              <Button size="xs" variant="ghost" onClick={() => setEditingTrackerURL(null)}>
                                <X className="mr-1 h-3 w-3" />
                                取消
                              </Button>
                              <Button size="xs" disabled={actionBusy !== null} onClick={() => void handleEditTracker(tr.url)}>
                                {actionBusy === "trk:edit" ? <Loader2 className="mr-1 h-3 w-3 animate-spin" /> : <Save className="mr-1 h-3 w-3" />}
                                保存
                              </Button>
                            </div>
                          </div>
                        ) : (
                          <div className="flex items-start justify-between gap-2">
                            <span className="break-all font-mono text-[11.5px] font-medium text-foreground">
                              {tr.url}
                            </span>
                            <div className="flex shrink-0 items-center gap-1">
                              {trackerStatusBadge(tr.status)}
                              {!isPseudo && (
                                <>
                                  <Button
                                    size="icon-sm" className="h-6.5 w-6.5"
                                    variant="ghost"
                                    title="编辑 Tracker URL"
                                    disabled={actionBusy !== null}
                                    onClick={() => {
                                      setEditingTrackerURL(tr.url)
                                      setEditTrackerDraft(tr.url)
                                    }}
                                  >
                                    <Pencil className="h-3 w-3" />
                                  </Button>
                                  <Button
                                    size="icon-sm"
                                    variant="ghost"
                                    className="h-6.5 w-6.5 text-muted-foreground hover:text-destructive"
                                    title="删除 Tracker"
                                    disabled={actionBusy !== null}
                                    onClick={() => void handleRemoveTracker(tr.url)}
                                  >
                                    <Trash2 className="h-3 w-3" />
                                  </Button>
                                </>
                              )}
                            </div>
                          </div>
                        )}
                        <div className="flex flex-wrap items-center gap-3 text-[11px] text-muted-foreground tabular-nums">
                          <span>做种 {tr.num_seeds ?? 0}</span>
                          <span>下载 {tr.num_leeches ?? 0}</span>
                          <span>节点 {tr.num_peers ?? 0}</span>
                        </div>
                        {tr.message && (
                          <div className={`rounded-lg px-2 py-1 text-[11px] ${tr.status === "error" ? "bg-destructive/10 text-destructive" : "bg-secondary/70 text-muted-foreground"}`}>
                            {tr.message}
                          </div>
                        )}
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}

          {tab === "peers" && (
            <div className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="relative min-w-[180px] flex-1">
                  <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
                  <Input
                    value={peerQuery}
                    onChange={e => setPeerQuery(e.target.value)}
                    placeholder="搜索 IP、客户端或国家..."
                    className="h-8 pl-8 text-xs"
                  />
                </div>
                <Button
                  size="xs"
                  variant="outline"
                  disabled={loadingDetail}
                  onClick={() => void fetchDetail(currentTask.info_hash)}
                >
                  <RefreshCw className={`mr-1 h-3 w-3 ${loadingDetail ? "animate-spin" : ""}`} />
                  刷新节点 ({peers.length})
                </Button>
              </div>

              {loadingDetail && peers.length === 0 ? (
                <div className="flex items-center justify-center py-12 text-xs text-muted-foreground">
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  正在获取实时 Peer 节点...
                </div>
              ) : filteredPeers.length === 0 ? (
                <div className="rounded-xl border border-border bg-card p-8 text-center text-xs text-muted-foreground space-y-1">
                  <Users className="mx-auto h-5 w-5 opacity-50" />
                  <div>{peers.length === 0 ? "当前没有活跃连接的 Peer 节点" : "没有匹配的 Peer 节点"}</div>
                </div>
              ) : (
                <div className="hg-inset-group divide-y divide-border max-h-[56vh] overflow-y-auto">
                  {filteredPeers.map((p, idx) => {
                    const pPct = Math.min(100, Math.max(0, (p.progress || 0) * 100))
                    return (
                      <div key={`${p.ip}-${p.port ?? idx}`} className="px-3.5 py-2.5 text-xs space-y-1.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                            <span className="break-all font-mono font-semibold text-foreground">
                              {p.ip}{p.port ? `:${p.port}` : ""}
                            </span>
                            {(p.country_code || p.country) && (
                              <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                                {p.country_code || p.country}
                              </Badge>
                            )}
                            {p.connection && (
                              <Badge variant="default" className="px-1.5 py-0 text-[10px]">
                                {p.connection}
                              </Badge>
                            )}
                            {p.flags && (
                              <span className="font-mono text-[10px] text-muted-foreground">{p.flags}</span>
                            )}
                          </div>
                          <div className="flex items-center gap-2.5 font-mono text-[11px] tabular-nums">
                            <span className={p.download_speed > 0 ? "font-semibold text-primary" : "text-muted-foreground/70"}>
                              ↓ {formatSpeed(p.download_speed)}
                            </span>
                            <span className={p.upload_speed > 0 ? "font-semibold text-emerald-600 dark:text-emerald-400" : "text-muted-foreground/70"}>
                              ↑ {formatSpeed(p.upload_speed)}
                            </span>
                          </div>
                        </div>
                        <div className="flex flex-wrap items-center justify-between gap-2 text-[11px] text-muted-foreground">
                          <span className="truncate">{p.client || "未知客户端"}</span>
                          <span className="font-mono tabular-nums">
                            进度 {pPct.toFixed(1)}%
                            {(p.downloaded || p.uploaded) ? ` · 已下 ${formatBytes(p.downloaded)} / 已传 ${formatBytes(p.uploaded)}` : ""}
                          </span>
                        </div>
                        <div className="h-1 w-full overflow-hidden rounded-full bg-secondary">
                          <div className="h-full rounded-full bg-primary/75" style={{ width: `${pPct}%` }} />
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </div>
          )}

          {/* Footer Path Hint */}
          <div className="flex items-center gap-1.5 pt-2 text-[11px] text-muted-foreground">
            <HardDrive className="h-3.5 w-3.5 shrink-0" />
            <span>所有操作通过 Hexgate 宿主连接池直达下载器，不会离开当前工作台</span>
          </div>
        </div>
      )}
    </SlidePanel>
  )
}
