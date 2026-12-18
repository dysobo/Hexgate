import { useMemo, useState } from "react"
import {
  AlertTriangle,
  CheckCircle2,
  CloudDownload,
  Download,
  FileVideo,
  Film,
  Link2,
  Loader2,
  Search,
  Send,
  Share2,
  Sparkles,
  Tv,
} from "lucide-react"
import SlidePanel from "@/components/SlidePanel"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { apiQuery } from "@/lib/query"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"

export interface LinkInspectFile {
  index: number
  file_id?: string
  path: string
  name: string
  size: number
  selected: boolean
}

export interface LinkTMDBCandidate {
  kind: "movie" | "tv" | string
  tmdb_id: number
  title: string
  original_title?: string
  year: number
  release_date?: string
  poster_path?: string
  vote_average?: number
}

export interface EpisodePlanItem {
  id?: number
  plan_key?: string
  tmdb_id?: number
  media_type?: string
  media_title?: string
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
  organize_status?: string
  split_package_detected?: boolean
  split_package_reason?: string
  note?: string
}

interface LinkInspectTargetOption {
  target: "downloader" | "cloud_offline" | "share_transfer" | string
  label: string
  available: boolean
  recommended: boolean
  reason?: string
}

interface LinkInspectResponse {
  kind: "magnet" | "ed2k" | "torrent_url" | "cloud_share" | string
  normalized_url: string
  receive_code?: string
  title: string
  info_hash?: string
  total_size: number
  tracker_count?: number
  parsed_title?: string
  parsed_year?: number
  parsed_season?: number
  parsed_episode?: number
  parsed_media_type: string
  parsed_quality?: string
  files: LinkInspectFile[]
  tmdb_candidates: LinkTMDBCandidate[]
  episode_plan?: {
    plan_key: string
    split_package_detected: boolean
    split_package_reasons?: string[]
    selected_count: number
    total_count: number
    items: EpisodePlanItem[]
  }
  targets: LinkInspectTargetOption[]
  recommended_target: string
  default_downloader_id?: string
  default_storage_id?: string
  default_save_path?: string
  available_downloaders: Array<{ id: string; name: string }>
  available_storages: Array<{ id: string; name?: string; supports_share: boolean; supports_offline: boolean }>
  warnings?: string[]
}

interface SmartLinkSubmitDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  initialInput?: string
  onSubmitted?: (result: { target: string; plan_key?: string; subscription_id?: number }) => void
}

function formatBytes(bytes: number): string {
  if (!bytes || bytes <= 0) return "-"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val.toFixed(idx >= 2 ? 2 : 0)} ${units[idx]}`
}

function formatSE(s: number, e: number): string {
  if (s <= 0 && e <= 0) return "-"
  return `S${String(Math.max(0, s)).padStart(2, "0")}E${String(Math.max(0, e)).padStart(2, "0")}`
}

const KIND_LABELS: Record<string, string> = {
  magnet: "磁力链接",
  ed2k: "ED2K 电驴",
  torrent_url: "种子直链",
  cloud_share: "115 分享",
}

export default function SmartLinkSubmitDialog({
  open,
  onOpenChange,
  initialInput = "",
  onSubmitted,
}: SmartLinkSubmitDialogProps) {
  const { toast } = useToast()
  const [rawInput, setRawInput] = useState(initialInput)
  const [receiveCode, setReceiveCode] = useState("")
  const [inspecting, setInspecting] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [inspected, setInspected] = useState<LinkInspectResponse | null>(null)
  const [selectedTMDBIdx, setSelectedTMDBIdx] = useState<number>(0)
  const [target, setTarget] = useState<string>("")
  const [downloaderID, setDownloaderID] = useState<string>("")
  const [storageID, setStorageID] = useState<string>("")
  const [savePath, setSavePath] = useState<string>("")
  const [createSub, setCreateSub] = useState<boolean>(false)
  const [paused, setPaused] = useState<boolean>(false)
  const [planItems, setPlanItems] = useState<EpisodePlanItem[]>([])

  const selectedTMDB = useMemo(() => {
    if (!inspected || inspected.tmdb_candidates.length === 0) return null
    return inspected.tmdb_candidates[selectedTMDBIdx] ?? inspected.tmdb_candidates[0]
  }, [inspected, selectedTMDBIdx])

  const selectedCount = useMemo(() => planItems.filter((it) => it.selected).length, [planItems])

  const handleInspect = async () => {
    const trimmed = rawInput.trim()
    if (!trimmed) {
      toast({ variant: "error", text: "请输入磁力链、ED2K、.torrent URL 或 115 分享链接" })
      return
    }
    setInspecting(true)
    try {
      const data = await apiQuery<LinkInspectResponse>("/api/link/inspect", {
        method: "POST",
        body: JSON.stringify({
          input: trimmed,
          receive_code: receiveCode.trim() || undefined,
        }),
      })
      setInspected(data)
      if (data.receive_code && !receiveCode.trim()) {
        setReceiveCode(data.receive_code)
      }
      setSelectedTMDBIdx(0)
      setTarget(data.recommended_target || data.targets.find((t) => t.available)?.target || "downloader")
      setDownloaderID(data.default_downloader_id || data.available_downloaders[0]?.id || "")
      setStorageID(data.default_storage_id || data.available_storages[0]?.id || "")
      setSavePath(data.default_save_path || "")
      if (data.episode_plan?.items) {
        setPlanItems(data.episode_plan.items)
      } else {
        setPlanItems(
          data.files.map((f) => ({
            file_index: f.index,
            file_path: f.path || f.name,
            file_size: f.size,
            source_season: data.parsed_season || 0,
            source_episode: data.parsed_episode || 0,
            library_season: data.parsed_season || 0,
            library_episode: data.parsed_episode || 0,
            canonical_season: data.parsed_season || 0,
            canonical_episode: data.parsed_episode || 0,
            selected: f.selected,
          })),
        )
      }
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "链接探测失败，请检查链接格式") })
    } finally {
      setInspecting(false)
    }
  }

  const toggleItem = (idx: number) => {
    setPlanItems((prev) =>
      prev.map((it, i) => (i === idx ? { ...it, selected: !it.selected } : it)),
    )
  }

  const handleSubmit = async () => {
    if (!inspected) return
    setSubmitting(true)
    try {
      const selectedFileIndices: number[] = []
      const selectedFileIDs: string[] = []
      planItems.forEach((it, idx) => {
        if (!it.selected) return
        selectedFileIndices.push(it.file_index)
        const f = inspected.files[idx]
        if (f?.file_id) {
          selectedFileIDs.push(f.file_id)
        }
      })

      const data = await apiQuery<{
        ok: boolean
        message: string
        target: string
        plan_key?: string
        subscription_id?: number
        warning?: string
      }>("/api/link/submit", {
        method: "POST",
        body: JSON.stringify({
          url: inspected.normalized_url,
          receive_code: receiveCode.trim() || inspected.receive_code || undefined,
          title: selectedTMDB?.title || inspected.title || inspected.parsed_title,
          target,
          downloader_id: target === "downloader" ? downloaderID : undefined,
          storage_id: target !== "downloader" ? storageID : undefined,
          save_path: savePath.trim() || undefined,
          paused,
          selected_file_ids: selectedFileIDs.length > 0 ? selectedFileIDs : undefined,
          selected_file_indices: selectedFileIndices.length > 0 ? selectedFileIndices : undefined,
          media_hint: selectedTMDB
            ? {
                tmdb_id: selectedTMDB.tmdb_id,
                media_type: selectedTMDB.kind,
                title: selectedTMDB.title,
                original_title: selectedTMDB.original_title,
                year: selectedTMDB.year,
                season_number: inspected.parsed_season || undefined,
              }
            : undefined,
          create_subscription: createSub,
          episode_plans: planItems.length > 0 ? planItems : undefined,
        }),
      })

      toast({
        variant: "success",
        text: data.warning ? `${data.message}（${data.warning}）` : data.message,
      })
      onSubmitted?.({ target: data.target, plan_key: data.plan_key, subscription_id: data.subscription_id })
      onOpenChange(false)
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "提交失败，请检查目标配置") })
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <SlidePanel
      open={open}
      onClose={() => onOpenChange(false)}
      title="智能链接探测与提交"
      description="支持磁力链、ED2K、.torrent 直链与 115 分享文案，自动识别 TMDB 并预览三坐标选集"
      width="672px"
    >
      <div className="space-y-5">
        {/* Input bar */}
        <div className="rounded-2xl border border-border/70 bg-card/60 p-4 space-y-3">
          <div className="space-y-1.5">
            <Label htmlFor="smart-link-input" className="text-xs font-medium text-muted-foreground">
              粘贴任意资源链接或 115 分享文案
            </Label>
            <textarea
              id="smart-link-input"
              rows={3}
              value={rawInput}
              onChange={(e) => setRawInput(e.target.value)}
              placeholder="magnet:?xt=urn:btih:... / ed2k://|file|... / https://.../xxx.torrent / https://115cdn.com/s/... 访问码: abcd"
              className="w-full rounded-xl border border-input bg-background/70 px-3 py-2 text-xs font-mono leading-relaxed focus:outline-none focus:ring-2 focus:ring-primary/40"
            />
          </div>
          <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
            <Input
              value={receiveCode}
              onChange={(e) => setReceiveCode(e.target.value)}
              placeholder="提取码（可选，115 文案自动提取）"
              className="h-9 w-full sm:w-56 text-xs"
            />
            <Button size="sm" onClick={handleInspect} disabled={inspecting} className="w-full sm:w-auto shrink-0 gap-1.5">
              {inspecting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Search className="h-3.5 w-3.5" />}
              {inspecting ? "正在探测..." : "探测解析"}
            </Button>
          </div>
        </div>

        {/* Inspect Result */}
        {inspected && (
          <div className="space-y-4">
            {/* Summary strip */}
            <div className="rounded-2xl border border-border/70 bg-card/55 p-4 space-y-2.5">
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="primary" className="gap-1">
                  <Link2 className="h-3 w-3" />
                  {KIND_LABELS[inspected.kind] || inspected.kind}
                </Badge>
                <Badge variant="outline" className="gap-1">
                  {inspected.parsed_media_type === "movie" ? <Film className="h-3 w-3" /> : <Tv className="h-3 w-3" />}
                  {inspected.parsed_media_type === "movie" ? "电影" : "剧集"}
                </Badge>
                {inspected.parsed_quality && <Badge variant="teal">{inspected.parsed_quality}</Badge>}
                {inspected.total_size > 0 && <Badge variant="outline">{formatBytes(inspected.total_size)}</Badge>}
                {inspected.info_hash && (
                  <span className="text-[11px] font-mono text-muted-foreground truncate max-w-[200px]">
                    Hash: {inspected.info_hash.slice(0, 12)}…
                  </span>
                )}
              </div>
              <div className="text-sm font-medium text-foreground break-all">
                {inspected.title || inspected.parsed_title || inspected.normalized_url}
              </div>
              {inspected.warnings && inspected.warnings.length > 0 && (
                <div className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-600 dark:text-amber-300 space-y-1">
                  {inspected.warnings.map((w, idx) => (
                    <div key={idx} className="flex items-start gap-1.5">
                      <AlertTriangle className="h-3.5 w-3.5 mt-0.5 shrink-0" />
                      <span>{w}</span>
                    </div>
                  ))}
                </div>
              )}
            </div>

            {/* TMDB candidates */}
            {inspected.tmdb_candidates.length > 0 && (
              <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground flex items-center gap-1.5">
                    <Sparkles className="h-3.5 w-3.5 shrink-0 text-primary" />
                    TMDB 识别预览（点击切换匹配项）
                  </span>
                  <label className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-xs cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={createSub}
                      onChange={(e) => setCreateSub(e.target.checked)}
                      className="shrink-0 rounded border-input accent-primary"
                    />
                    同时创建追更订阅
                  </label>
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                  {inspected.tmdb_candidates.map((cand, idx) => {
                    const active = idx === selectedTMDBIdx
                    return (
                      <button
                        key={`${cand.kind}-${cand.tmdb_id}`}
                        type="button"
                        onClick={() => setSelectedTMDBIdx(idx)}
                        className={`text-left rounded-xl border p-2.5 transition-all ${
                          active
                            ? "border-primary/70 bg-primary/10 shadow-sm"
                            : "border-border/60 bg-card/40 hover:border-border"
                        }`}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-xs font-semibold truncate">{cand.title}</span>
                          <Badge variant={active ? "primary" : "outline"} className="text-[10px] shrink-0">
                            #{cand.tmdb_id}
                          </Badge>
                        </div>
                        <div className="mt-1 flex items-center gap-2 text-[11px] text-muted-foreground">
                          <span>{cand.kind === "movie" ? "电影" : "剧集"}</span>
                          {cand.year > 0 && <span>· {cand.year}</span>}
                          {cand.vote_average ? <span>· ★ {cand.vote_average.toFixed(1)}</span> : null}
                        </div>
                      </button>
                    )
                  })}
                </div>
              </div>
            )}

            {/* Split package alert + 3-coordinate file checklist */}
            {planItems.length > 0 && (
              <div className="space-y-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground flex items-center gap-1.5">
                    <FileVideo className="h-3.5 w-3.5 shrink-0" />
                    三坐标选集计划（已选 {selectedCount} / {planItems.length}）
                  </span>
                  {inspected.episode_plan?.split_package_detected && (
                    <Badge variant="warning" className="shrink-0 gap-1">
                      <AlertTriangle className="h-3 w-3" />
                      检测到拆季/混包
                    </Badge>
                  )}
                </div>
                {inspected.episode_plan?.split_package_reasons && inspected.episode_plan.split_package_reasons.length > 0 && (
                  <div className="rounded-xl border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-300">
                    {inspected.episode_plan.split_package_reasons.join("；")}
                  </div>
                )}
                <div className="max-h-56 overflow-y-auto rounded-xl border border-border/60 divide-y divide-border/50 bg-background/40">
                  {planItems.map((it, idx) => (
                    <label
                      key={`${it.file_index}-${it.file_path}`}
                      className="flex items-center gap-2.5 px-3 py-2 text-xs hover:bg-muted/30 cursor-pointer"
                    >
                      <input
                        type="checkbox"
                        checked={it.selected}
                        onChange={() => toggleItem(idx)}
                        className="rounded border-input accent-primary shrink-0"
                      />
                      <div className="min-w-0 flex-1">
                        <div className="truncate font-mono text-[11px]">{it.file_path}</div>
                        <div className="flex flex-wrap items-center gap-1.5 mt-0.5 text-[10px] text-muted-foreground">
                          <span>{formatBytes(it.file_size)}</span>
                          {inspected.parsed_media_type !== "movie" && (
                            <>
                              <span>· 源 {formatSE(it.source_season, it.source_episode)}</span>
                              <span>→ 入库 {formatSE(it.library_season, it.library_episode)}</span>
                              <span>→ TMDB {formatSE(it.canonical_season, it.canonical_episode)}</span>
                            </>
                          )}
                          {it.note && <span className="text-amber-500">· {it.note}</span>}
                        </div>
                      </div>
                    </label>
                  ))}
                </div>
              </div>
            )}

            {/* Target dispatch configuration */}
            <div className="rounded-2xl border border-border/70 bg-card/55 p-4 space-y-3">
              <div className="text-xs font-medium text-muted-foreground">投递通道</div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                {inspected.targets.map((opt) => {
                  const active = target === opt.target
                  const Icon =
                    opt.target === "share_transfer"
                      ? Share2
                      : opt.target === "cloud_offline"
                        ? CloudDownload
                        : Download
                  return (
                    <button
                      key={opt.target}
                      type="button"
                      disabled={!opt.available}
                      onClick={() => setTarget(opt.target)}
                      className={`text-left rounded-xl border p-3 transition-all ${
                        !opt.available
                          ? "opacity-45 cursor-not-allowed border-border/40"
                          : active
                            ? "border-primary bg-primary/10"
                            : "border-border/60 hover:border-border"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-xs font-semibold flex items-center gap-1.5">
                          <Icon className="h-3.5 w-3.5" />
                          {opt.label}
                        </span>
                        {opt.recommended && opt.available && (
                          <Badge variant="success" className="text-[10px]">
                            推荐
                          </Badge>
                        )}
                      </div>
                      {opt.reason && <div className="mt-1 text-[11px] text-muted-foreground">{opt.reason}</div>}
                    </button>
                  )
                })}
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 pt-1">
                {target === "downloader" ? (
                  <div className="space-y-1">
                    <Label className="text-xs">下载器实例</Label>
                    <Select value={downloaderID} onValueChange={setDownloaderID}>
                      <SelectTrigger className="h-9 text-xs">
                        <SelectValue placeholder="选择下载器" />
                      </SelectTrigger>
                      <SelectContent>
                        {inspected.available_downloaders.map((dl) => (
                          <SelectItem key={dl.id} value={dl.id}>
                            {dl.name}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                ) : (
                  <div className="space-y-1">
                    <Label className="text-xs">目标网盘账号</Label>
                    <Select value={storageID} onValueChange={setStorageID}>
                      <SelectTrigger className="h-9 text-xs">
                        <SelectValue placeholder="选择 115 存储" />
                      </SelectTrigger>
                      <SelectContent>
                        {inspected.available_storages.map((st) => (
                          <SelectItem key={st.id} value={st.id}>
                            {st.name || st.id}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </div>
                )}

                <div className="space-y-1">
                  <Label className="text-xs">保存路径（可选）</Label>
                  <Input
                    value={savePath}
                    onChange={(e) => setSavePath(e.target.value)}
                    placeholder={inspected.default_save_path || "/待整理"}
                    className="h-9 text-xs font-mono"
                  />
                </div>
              </div>

              {target === "downloader" && (
                <label className="flex items-center gap-2 text-xs text-muted-foreground cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={paused}
                    onChange={(e) => setPaused(e.target.checked)}
                    className="rounded border-input accent-primary"
                  />
                  以暂停状态添加至下载器（确认后再手动开始）
                </label>
              )}
            </div>

            {/* Footer submit */}
            <div className="flex items-center justify-end gap-2 pt-2">
              <Button variant="outline" size="sm" onClick={() => onOpenChange(false)}>
                取消
              </Button>
              <Button size="sm" onClick={handleSubmit} disabled={submitting || !target} className="gap-1.5">
                {submitting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Send className="h-3.5 w-3.5" />}
                {submitting ? "提交中..." : "确认提交"}
              </Button>
            </div>
          </div>
        )}

        {!inspected && (
          <div className="rounded-2xl border border-dashed border-border/70 p-6 text-center text-xs text-muted-foreground space-y-2">
            <CheckCircle2 className="h-6 w-6 mx-auto text-primary/60" />
            <div>支持直接粘贴一整段 115 分享文案（自动提取链接与访问码），或粘贴磁力链 / ED2K / .torrent URL。</div>
          </div>
        )}
      </div>
    </SlidePanel>
  )
}
