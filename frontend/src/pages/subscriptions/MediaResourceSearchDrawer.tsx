import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { useNavigate } from "react-router-dom"
import {
  AlertCircle,
  Check,
  CloudDownload,
  Copy,
  Download,
  ExternalLink,
  Film,
  FolderOpen,
  HardDrive,
  ListChecks,
  Loader2,
  Lock,
  RefreshCw,
  Search,
  Settings,
  SlidersHorizontal,
  Tv,
  Zap,
} from "lucide-react"
import { apiFetch, cn, copyText } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import SlidePanel from "@/components/SlidePanel"
import RemoteFolderPicker from "@/components/RemoteFolderPicker"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { TMDB_IMAGE_BASE } from "./constants"
import type {
  ActiveSearchResultItem,
  ActiveSearchSourceStat,
  DiscoverCard,
  SharePreviewFile,
  SourceSearchMeta,
} from "./types"

type Props = {
  media: DiscoverCard | null
  open: boolean
  onClose: () => void
}

type KindFilter = "all" | "115" | "torrent" | "magnet" | "hexpool" | "other_cloud"
type SortBy = "recommended" | "size" | "seeders" | "newest"

const PREF_STORAGE_KEY = "hexgate:active-search:storage_id"
const PREF_SAVE_PATH_KEY = "hexgate:active-search:save_path"
const PREF_DOWNLOADER_KEY = "hexgate:active-search:downloader_id"

const VIDEO_EXT_RE = /\.(mkv|mp4|avi|mov|wmv|flv|ts|m2ts|rmvb|webm|iso)$/i

function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return ""
  const units = ["B", "KB", "MB", "GB", "TB"]
  let v = bytes
  let idx = 0
  while (v >= 1024 && idx < units.length - 1) {
    v /= 1024
    idx++
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[idx]}`
}

function formatPublished(ts?: number): string {
  if (!ts || ts <= 0) return ""
  const ms = ts > 1e12 ? ts : ts * 1000
  const d = new Date(ms)
  if (Number.isNaN(d.getTime())) return ""
  const m = String(d.getMonth() + 1).padStart(2, "0")
  const day = String(d.getDate()).padStart(2, "0")
  return `${d.getFullYear()}-${m}-${day}`
}

function providerLabel(item: ActiveSearchResultItem): string {
  const p = (item.provider || "").toLowerCase()
  if (item.source_kind === "hexpool") return "HexPool 秒传"
  if (item.source_kind === "cloud_share") {
    switch (p) {
      case "115":
        return "115 分享"
      case "quark":
        return "夸克网盘"
      case "aliyun":
        return "阿里云盘"
      case "baidu":
        return "百度网盘"
      case "123":
        return "123 云盘"
      case "uc":
        return "UC 网盘"
      case "xunlei":
        return "迅雷云盘"
      default:
        return item.provider ? `${item.provider} 分享` : "网盘分享"
    }
  }
  if (item.source_kind === "ed2k") return "ED2K"
  if (item.source_kind === "magnet") return "磁力"
  if (item.source_kind === "torrent") {
    return item.plugin_type === "pt" ? `PT · ${item.source_name}` : item.source_name || "BT 种子"
  }
  return item.provider || item.source_kind
}

function classifyKind(item: ActiveSearchResultItem): Exclude<KindFilter, "all"> {
  if (item.source_kind === "hexpool") return "hexpool"
  if (item.source_kind === "cloud_share") {
    return item.provider?.toLowerCase() === "115" ? "115" : "other_cloud"
  }
  if (item.source_kind === "torrent") return "torrent"
  return "magnet"
}

function formatSeasonEpBadge(item: ActiveSearchResultItem): string {
  const s = item.parsed?.season || 0
  const eps = item.parsed?.episodes || []
  if (s <= 0 && eps.length === 0) return ""
  const sStr = s > 0 ? `S${String(s).padStart(2, "0")}` : ""
  if (eps.length > 1) {
    return `${sStr}E${String(eps[0]).padStart(2, "0")}-E${String(eps[eps.length - 1]).padStart(2, "0")}`
  }
  if (eps.length === 1) {
    return `${sStr}E${String(eps[0]).padStart(2, "0")}`
  }
  if (item.parsed?.is_season_pack) {
    return sStr ? `${sStr} 全季` : "全季"
  }
  return sStr
}

export default function MediaResourceSearchDrawer({ media, open, onClose }: Props) {
  const { toast } = useToast()
  const navigate = useNavigate()

  // Meta (sources, storages, downloaders, defaults)
  const [meta, setMeta] = useState<SourceSearchMeta | null>(null)
  const [metaLoading, setMetaLoading] = useState(false)

  // Search form state
  const [queryText, setQueryText] = useState("")
  const [seasonText, setSeasonText] = useState("")
  const [disabledSources, setDisabledSources] = useState<Set<string>>(new Set())
  const [includeHexPool, setIncludeHexPool] = useState(true)

  // Search results state
  const [searching, setSearching] = useState(false)
  const [searchError, setSearchError] = useState("")
  const [items, setItems] = useState<ActiveSearchResultItem[]>([])
  const [sourceStats, setSourceStats] = useState<ActiveSearchSourceStat[]>([])
  const [deduplicatedCount, setDeduplicatedCount] = useState(0)
  const [filteredOutCount, setFilteredOutCount] = useState(0)
  const [includeUnmatched, setIncludeUnmatched] = useState(false)
  const [hasSearched, setHasSearched] = useState(false)
  const searchSeqRef = useRef(0)

  // Local filters & sorting
  const [kindFilter, setKindFilter] = useState<KindFilter>("all")
  const [resFilter, setResFilter] = useState<"" | "2160p" | "1080p">("")
  const [onlyChineseSub, setOnlyChineseSub] = useState(false)
  const [onlyFree, setOnlyFree] = useState(false)
  const [excludeHR, setExcludeHR] = useState(false)
  const [localKeyword, setLocalKeyword] = useState("")
  const [sortBy, setSortBy] = useState<SortBy>("recommended")

  // Target delivery preferences (persisted in localStorage)
  const [storageID, setStorageID] = useState(() => localStorage.getItem(PREF_STORAGE_KEY) || "")
  const [savePath, setSavePath] = useState(() => localStorage.getItem(PREF_SAVE_PATH_KEY) || "")
  const [downloaderID, setDownloaderID] = useState(() => localStorage.getItem(PREF_DOWNLOADER_KEY) || "")
  const [showTargetConfig, setShowTargetConfig] = useState(false)

  // Per-item dispatch state
  const [busyKey, setBusyKey] = useState("")
  const [doneMap, setDoneMap] = useState<Record<string, string>>({})

  // Share preview (selective transfer) dialog
  const [previewItem, setPreviewItem] = useState<ActiveSearchResultItem | null>(null)
  const [previewLoading, setPreviewLoading] = useState(false)
  const [previewTitle, setPreviewTitle] = useState("")
  const [previewFiles, setPreviewFiles] = useState<SharePreviewFile[]>([])
  const [previewSelected, setPreviewSelected] = useState<Set<string>>(new Set())
  const [previewSubmitting, setPreviewSubmitting] = useState(false)
  const [unlockConfirm, setUnlockConfirm] = useState<{
    item: ActiveSearchResultItem
    action: "share_transfer" | "share_preview" | "cloud_offline" | "downloader_submit"
  } | null>(null)

  const shareCapableStorages = useMemo(
    () => (meta?.storages || []).filter(s => s.supports_share_transfer),
    [meta]
  )
  const offlineCapableStorages = useMemo(
    () => (meta?.storages || []).filter(s => s.supports_offline_download),
    [meta]
  )
  const downloaders = useMemo(() => meta?.downloaders || [], [meta])

  const effectiveStorageID = useMemo(() => {
    const matchByIDOrAlias = (raw: string | undefined) => {
      const target = (raw || "").trim().toLowerCase()
      if (!target) return ""
      const found = shareCapableStorages.find(
        s =>
          s.id.toLowerCase() === target ||
          s.name.toLowerCase() === target ||
          s.aliases?.some(alias => alias.toLowerCase() === target)
      )
      return found?.id || ""
    }
    return (
      matchByIDOrAlias(storageID) ||
      matchByIDOrAlias(meta?.defaults.storage_id) ||
      shareCapableStorages[0]?.id ||
      ""
    )
  }, [storageID, shareCapableStorages, meta])

  const effectiveSavePath = useMemo(() => {
    return savePath.trim() || meta?.defaults.save_path || "/待整理"
  }, [savePath, meta])

  const effectiveDownloaderID = useMemo(() => {
    if (downloaderID && downloaders.some(d => d.id === downloaderID)) return downloaderID
    return meta?.defaults.downloader_id || downloaders[0]?.id || ""
  }, [downloaderID, downloaders, meta])

  const savePathTriggersOrganize = useMemo(() => {
    if (!meta?.defaults.auto_organize) return false
    const clean = effectiveSavePath.replace(/\/+$/, "")
    return (meta.defaults.organizer_source_paths || []).some(p => p.replace(/\/+$/, "") === clean)
  }, [meta, effectiveSavePath])

  const persistStorageID = (val: string) => {
    setStorageID(val)
    try { localStorage.setItem(PREF_STORAGE_KEY, val) } catch { /* ignore */ }
  }
  const persistSavePath = (val: string) => {
    setSavePath(val)
    try { localStorage.setItem(PREF_SAVE_PATH_KEY, val) } catch { /* ignore */ }
  }
  const persistDownloaderID = (val: string) => {
    setDownloaderID(val)
    try { localStorage.setItem(PREF_DOWNLOADER_KEY, val) } catch { /* ignore */ }
  }

  const runSearch = useCallback(async (
    targetMedia: DiscoverCard,
    qOverride?: string,
    seasonOverride?: string,
    metaSnapshot?: SourceSearchMeta | null,
    disabledOverride?: Set<string>,
    hexPoolOverride?: boolean,
    includeUnmatchedOverride?: boolean
  ) => {
    const seq = ++searchSeqRef.current
    const q = (qOverride ?? targetMedia.title).trim()
    if (!q && !targetMedia.tmdb_id) return
    const seasonNum = Number((seasonOverride ?? "").replace(/[^0-9]/g, "")) || 0

    const activeMeta = metaSnapshot ?? meta
    const disabled = disabledOverride ?? disabledSources
    const sourceIDs = activeMeta
      ? activeMeta.sources.map(s => s.id).filter(id => !disabled.has(id))
      : undefined
    const wantHexPool = hexPoolOverride ?? includeHexPool
    const wantUnmatched = includeUnmatchedOverride ?? includeUnmatched

    setSearching(true)
    setSearchError("")
    try {
      const res = await apiFetch("/api/sources/search", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          query: q,
          original_title: targetMedia.original_title || undefined,
          source_ids: sourceIDs,
          include_hexpool: wantHexPool,
          include_unmatched: wantUnmatched || undefined,
          tmdb_id: targetMedia.tmdb_id || 0,
          douban_id: targetMedia.douban_id || undefined,
          kind: targetMedia.kind,
          year: targetMedia.year || 0,
          season: seasonNum > 0 ? seasonNum : undefined,
        }),
      })
      const data = await res.json()
      if (seq !== searchSeqRef.current) return
      if (!res.ok) throw new Error(data.error || "搜源失败")
      setItems(Array.isArray(data.items) ? data.items : [])
      setSourceStats(Array.isArray(data.source_stats) ? data.source_stats : [])
      setDeduplicatedCount(Number(data.deduplicated) || 0)
      setFilteredOutCount(Number(data.filtered_count) || 0)
      setHasSearched(true)
    } catch (err: unknown) {
      if (seq !== searchSeqRef.current) return
      setSearchError(getErrorMessage(err, "搜源失败"))
      setItems([])
      setSourceStats([])
      setFilteredOutCount(0)
      setHasSearched(true)
    } finally {
      if (seq === searchSeqRef.current) {
        setSearching(false)
      }
    }
  }, [meta, disabledSources, includeHexPool, includeUnmatched])

  // Load meta & kick off search whenever drawer opens for a media card
  useEffect(() => {
    if (!open || !media) return
    let cancelled = false

    setQueryText(media.title)
    setSeasonText("")
    setKindFilter("all")
    setResFilter("")
    setOnlyChineseSub(false)
    setOnlyFree(false)
    setExcludeHR(false)
    setLocalKeyword("")
    setSortBy("recommended")
    setItems([])
    setSourceStats([])
    setDeduplicatedCount(0)
    setFilteredOutCount(0)
    setIncludeUnmatched(false)
    setSearchError("")
    setHasSearched(false)
    setDoneMap({})
    setDisabledSources(new Set())

    const init = async () => {
      setMetaLoading(true)
      let loadedMeta: SourceSearchMeta | null = meta
      try {
        const res = await apiFetch("/api/sources/search-meta")
        const data = await res.json()
        if (!cancelled && res.ok) {
          loadedMeta = data as SourceSearchMeta
          setMeta(loadedMeta)
          setIncludeHexPool(Boolean(loadedMeta.hexpool_enabled))
        }
      } catch {
        // Non-fatal: proceed to search with defaults
      } finally {
        if (!cancelled) setMetaLoading(false)
      }
      if (!cancelled) {
        void runSearch(media, media.title, "", loadedMeta, new Set(), Boolean(loadedMeta?.hexpool_enabled), false)
      }
    }
    void init()

    return () => {
      cancelled = true
    }
  }, [open, media?.tmdb_id, media?.kind, media?.title])

  const kindCounts = useMemo(() => {
    const counts: Record<KindFilter, number> = {
      all: items.length,
      "115": 0,
      torrent: 0,
      magnet: 0,
      hexpool: 0,
      other_cloud: 0,
    }
    for (const it of items) {
      counts[classifyKind(it)]++
    }
    return counts
  }, [items])

  const hasFreeItems = useMemo(() => items.some(it => it.download_factor === 0), [items])
  const hasHRItems = useMemo(() => items.some(it => it.hit_and_run === true), [items])
  const erroredSourceStats = useMemo(
    () => sourceStats.filter(s => Boolean(s.error)),
    [sourceStats]
  )

  const filteredItems = useMemo(() => {
    const kw = localKeyword.trim().toLowerCase()
    const list = items.filter(it => {
      if (kindFilter !== "all" && classifyKind(it) !== kindFilter) return false
      if (resFilter && it.parsed?.resolution !== resFilter) return false
      if (onlyChineseSub && !(it.parsed?.subtitle_languages || []).includes("zh")) return false
      if (onlyFree && it.download_factor !== 0) return false
      if (excludeHR && it.hit_and_run === true) return false
      if (kw) {
        const hay = `${it.title} ${it.subtitle || ""} ${it.source_names.join(" ")} ${it.provider}`.toLowerCase()
        if (!hay.includes(kw)) return false
      }
      return true
    })

    if (sortBy === "recommended") return list
    return [...list].sort((a, b) => {
      if (sortBy === "size") return (b.size_bytes || 0) - (a.size_bytes || 0)
      if (sortBy === "seeders") return (b.seeders || 0) - (a.seeders || 0)
      return (b.published_at || 0) - (a.published_at || 0)
    })
  }, [items, kindFilter, resFilter, onlyChineseSub, onlyFree, excludeHR, localKeyword, sortBy])

  const buildMediaHint = () => {
    if (!media) return undefined
    const sNum = Number(seasonText.replace(/[^0-9]/g, "")) || 0
    return {
      tmdb_id: media.tmdb_id,
      media_type: media.kind,
      canonical_title: media.title,
      original_title: media.original_title || "",
      year: media.year || 0,
      season_number: media.kind === "tv" && sNum > 0 ? sNum : undefined,
    }
  }

  const applyUnlockedItemPatch = (fingerprint: string, unlockedURL?: string, receiveCode?: string) => {
    const cleanURL = (unlockedURL || "").trim()
    if (!cleanURL) return
    const cleanRC = (receiveCode || "").trim()
    const patch = (it: ActiveSearchResultItem): ActiveSearchResultItem => {
      if (it.fingerprint !== fingerprint) return it
      const nextActions = it.actions.includes("copy_link") ? it.actions : [...it.actions, "copy_link"]
      return {
        ...it,
        download_url: cleanURL,
        receive_code: cleanRC || it.receive_code,
        ed2k: cleanURL.toLowerCase().startsWith("ed2k://") ? cleanURL : it.ed2k,
        requires_unlock: false,
        unlock_cost: 0,
        unlocked: true,
        actions: nextActions,
      }
    }
    setItems(prev => prev.map(patch))
    setPreviewItem(prev => (prev && prev.fingerprint === fingerprint ? patch(prev) : prev))
  }

  const dispatchItem = async (
    item: ActiveSearchResultItem,
    action: "share_transfer" | "cloud_offline" | "downloader_submit" | "hexpool_receive",
    fileIDs?: string[]
  ) => {
    const key = `${item.fingerprint}:${action}`
    setBusyKey(key)
    try {
      const payload = {
        action,
        item: {
          source_instance_id: item.source_instance_id,
          external_id: item.external_id,
          source_kind: item.source_kind,
          provider: item.provider,
          title: item.title,
          download_url: item.download_url,
          payload_token: item.payload_token,
          receive_code: item.receive_code,
          sha1: item.sha1,
          ed2k: item.ed2k,
          info_hash: item.info_hash,
          size_bytes: item.size_bytes,
        },
        storage_id: effectiveStorageID || undefined,
        save_path: action === "hexpool_receive"
          ? (meta?.defaults.hexpool_save_path || undefined)
          : (action === "downloader_submit" ? undefined : effectiveSavePath),
        file_ids: fileIDs && fileIDs.length > 0 ? fileIDs : undefined,
        downloader_id: action === "downloader_submit" ? (effectiveDownloaderID || undefined) : undefined,
        media_hint: buildMediaHint(),
      }
      const res = await apiFetch("/api/sources/dispatch", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "执行失败")
      if (data.unlocked_url) {
        applyUnlockedItemPatch(item.fingerprint, data.unlocked_url, data.receive_code)
      }
      toast({ variant: "success", text: data.message || "已提交" })
      setDoneMap(prev => ({
        ...prev,
        [item.fingerprint]: action === "downloader_submit"
          ? "已推送"
          : action === "cloud_offline"
            ? "已离线"
            : action === "hexpool_receive"
              ? "已秒传"
              : "已转存",
      }))
      return true
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "操作失败") })
      return false
    } finally {
      setBusyKey("")
    }
  }

  const openSharePreview = async (item: ActiveSearchResultItem) => {
    if (!item.download_url && !item.requires_unlock && !item.payload_token) return
    setPreviewItem(item)
    setPreviewLoading(true)
    setPreviewTitle(item.title)
    setPreviewFiles([])
    setPreviewSelected(new Set())
    try {
      const res = await apiFetch("/api/sources/share-preview", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          storage_id: effectiveStorageID || undefined,
          share_url: item.download_url || "",
          receive_code: item.receive_code || "",
          source_instance_id: item.source_instance_id || undefined,
          external_id: item.external_id || undefined,
          payload_token: item.payload_token || undefined,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "读取分享文件列表失败")
      if (data.share_url) {
        applyUnlockedItemPatch(item.fingerprint, data.share_url, data.receive_code)
        if (Number(data.cost_points) > 0) {
          toast({ variant: "success", text: `已消耗 ${data.cost_points} 积分解锁分享链接` })
        }
      }
      const files: SharePreviewFile[] = Array.isArray(data.files) ? data.files : []
      setPreviewTitle(data.share_title || item.title)
      setPreviewFiles(files)
      // Pre-select video files by default when present, otherwise all non-dir files.
      const nonDirs = files.filter(f => !f.is_dir)
      const videos = nonDirs.filter(f => VIDEO_EXT_RE.test(f.name))
      const initial = (videos.length > 0 ? videos : nonDirs).map(f => f.id)
      setPreviewSelected(new Set(initial))
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "读取分享文件列表失败") })
      setPreviewItem(null)
    } finally {
      setPreviewLoading(false)
    }
  }

  const requestActionWithUnlockGuard = (
    item: ActiveSearchResultItem,
    action: "share_transfer" | "share_preview" | "cloud_offline" | "downloader_submit"
  ) => {
    const needsPaidUnlock = Boolean(item.requires_unlock && !item.download_url && (item.unlock_cost ?? 0) > 0)
    if (needsPaidUnlock) {
      setUnlockConfirm({ item, action })
      return
    }
    if (action === "share_preview") {
      void openSharePreview(item)
    } else {
      void dispatchItem(item, action)
    }
  }

  const handleConfirmUnlockAction = () => {
    if (!unlockConfirm) return
    const { item, action } = unlockConfirm
    setUnlockConfirm(null)
    if (action === "share_preview") {
      void openSharePreview(item)
    } else {
      void dispatchItem(item, action)
    }
  }

  const handleConfirmPreviewTransfer = async () => {
    if (!previewItem) return
    const ids = Array.from(previewSelected)
    if (ids.length === 0) {
      toast({ variant: "error", text: "请至少勾选 1 个文件" })
      return
    }
    setPreviewSubmitting(true)
    const ok = await dispatchItem(previewItem, "share_transfer", ids)
    setPreviewSubmitting(false)
    if (ok) {
      setPreviewItem(null)
    }
  }

  const handleCopyItemLink = async (item: ActiveSearchResultItem) => {
    const raw = item.download_url || item.ed2k || ""
    if (!raw) return
    const text = item.receive_code && !raw.includes(item.receive_code)
      ? `${raw} 提取码: ${item.receive_code}`
      : raw
    try {
      await copyText(text)
      toast({ variant: "success", text: "链接已复制到剪贴板" })
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "复制失败") })
    }
  }

  const toggleSourceChip = (id: string) => {
    if (id === "hexpool") {
      setIncludeHexPool(v => !v)
      return
    }
    setDisabledSources(prev => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  const noSearchableSources = !metaLoading && meta !== null && meta.sources.length === 0 && !meta.hexpool_enabled

  const drawerHeader = media ? (
    <div className="flex min-w-0 items-center gap-3">
      <div className="h-11 w-8 shrink-0 overflow-hidden rounded-md bg-muted">
        {media.poster_path ? (
          <img src={`${TMDB_IMAGE_BASE}${media.poster_path}`} alt={media.title} className="h-full w-full object-cover" />
        ) : (
          <div className="flex h-full w-full items-center justify-center text-muted-foreground">
            {media.kind === "movie" ? <Film className="h-4 w-4" /> : <Tv className="h-4 w-4" />}
          </div>
        )}
      </div>
      <div className="min-w-0">
        <div className="flex items-center gap-1.5">
          <h2 className="truncate text-[15px] font-semibold tracking-[-0.015em] text-foreground">
            搜源 · {media.title}
          </h2>
          {media.year > 0 && (
            <span className="shrink-0 text-xs text-muted-foreground tabular-nums">({media.year})</span>
          )}
        </div>
        <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
          <span>{media.kind === "movie" ? "电影" : "剧集"}</span>
          <span>·</span>
          <span className="font-mono">TMDB #{media.tmdb_id}</span>
          {media.emby_episode_count ? (
            <>
              <span>·</span>
              <span className="text-emerald-600 dark:text-emerald-400">Emby 已有 {media.emby_episode_count} 集</span>
            </>
          ) : null}
        </div>
      </div>
    </div>
  ) : undefined

  const nonDirPreviewFiles = useMemo(() => previewFiles.filter(f => !f.is_dir), [previewFiles])

  return (
    <>
      <SlidePanel
        open={open}
        onClose={onClose}
        title={media ? `搜源 · ${media.title}` : "资源搜索"}
        header={drawerHeader}
        width="860px"
      >
        <div className="space-y-4">
          {/* 1. Search Refinement & Source Selector */}
          <div className="rounded-2xl border border-border bg-card/70 p-3 space-y-2.5">
            <form
              className="flex flex-wrap items-center gap-2"
              onSubmit={e => {
                e.preventDefault()
                if (media) void runSearch(media, queryText, seasonText)
              }}
            >
              <div className="relative flex-1 min-w-[180px]">
                <Search className="pointer-events-none absolute left-2.5 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
                <Input
                  value={queryText}
                  onChange={e => setQueryText(e.target.value)}
                  placeholder="搜索关键词..."
                  className="h-8 pl-8 text-xs"
                />
              </div>
              {media?.kind === "tv" && (
                <Input
                  value={seasonText}
                  onChange={e => setSeasonText(e.target.value)}
                  placeholder="季号(如1)"
                  className="h-8 w-24 text-xs"
                  title="可选：按指定季数搜源，并在转存时附带季号"
                />
              )}
              {media?.original_title && media.original_title !== media.title && (
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  className="h-8 text-[11px]"
                  onClick={() => {
                    const nextQ = queryText === media.original_title ? media.title : media.original_title!
                    setQueryText(nextQ)
                    if (media) void runSearch(media, nextQ, seasonText)
                  }}
                >
                  {queryText === media.original_title ? "切中文名" : "用原名搜"}
                </Button>
              )}
              <Button type="submit" size="sm" className="h-8 px-3 text-xs" disabled={searching || noSearchableSources}>
                {searching ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
                {searching ? "搜源中..." : "搜索"}
              </Button>
            </form>

            {/* Source chips + live stats */}
            {meta && (meta.sources.length > 0 || meta.hexpool_enabled) && (
              <div className="flex flex-wrap items-center gap-1.5">
                {meta.sources.map(src => {
                  const enabled = !disabledSources.has(src.id)
                  const stat = sourceStats.find(s => s.source_id === src.id)
                  return (
                    <button
                      key={src.id}
                      type="button"
                      onClick={() => toggleSourceChip(src.id)}
                      title={stat?.error ? `错误：${stat.error}` : stat ? `耗时 ${stat.latency_ms}ms，命中 ${stat.count} 条` : `点击切换是否搜索 ${src.name}`}
                      className={cn(
                        "inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer",
                        enabled
                          ? stat?.error
                            ? "border-destructive/40 bg-destructive/10 text-destructive"
                            : "border-primary/35 bg-primary/10 text-primary"
                          : "border-border bg-secondary/50 text-muted-foreground opacity-60 line-through"
                      )}
                    >
                      <span>{src.name}</span>
                      {stat && !stat.error && (
                        <span className="rounded-full bg-background/80 px-1.5 text-[10px] text-foreground tabular-nums">
                          {stat.count}
                        </span>
                      )}
                      {stat?.error && <AlertCircle className="h-3 w-3" />}
                    </button>
                  )
                })}
                {meta.hexpool_enabled && (() => {
                  const stat = sourceStats.find(s => s.source_id === "hexpool")
                  return (
                    <button
                      type="button"
                      onClick={() => toggleSourceChip("hexpool")}
                      title={stat?.error ? `错误：${stat.error}` : stat ? `耗时 ${stat.latency_ms}ms，命中 ${stat.count} 条` : "切换 HexPool 协作秒传"}
                      className={cn(
                        "inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-medium transition-colors cursor-pointer",
                        includeHexPool
                          ? stat?.error
                            ? "border-destructive/40 bg-destructive/10 text-destructive"
                            : "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                          : "border-border bg-secondary/50 text-muted-foreground opacity-60 line-through"
                      )}
                    >
                      <Zap className="h-3 w-3" />
                      <span>HexPool</span>
                      {stat && !stat.error && (
                        <span className="rounded-full bg-background/80 px-1.5 text-[10px] text-foreground tabular-nums">
                          {stat.count}
                        </span>
                      )}
                      {stat?.error && <AlertCircle className="h-3 w-3" />}
                    </button>
                  )
                })()}
              </div>
            )}

            {/* Inline source error details (visible on mobile without hover) */}
            {erroredSourceStats.length > 0 && (
              <div className="space-y-1 rounded-xl border border-destructive/30 bg-destructive/5 px-2.5 py-2 text-[11.5px] text-destructive">
                {erroredSourceStats.map(stat => (
                  <div key={stat.source_id} className="flex items-start gap-1.5 leading-relaxed">
                    <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
                    <div className="min-w-0 break-words">
                      <span className="font-medium">{stat.source_name}</span>
                      <span className="mx-1 opacity-60">·</span>
                      <span>{stat.error}</span>
                      {stat.latency_ms > 0 && (
                        <span className="ml-1 text-[10.5px] opacity-70 tabular-nums">
                          ({(stat.latency_ms / 1000).toFixed(1)}s)
                        </span>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}

            {/* Filtered unrelated items notice + toggle */}
            {hasSearched && !searching && (filteredOutCount > 0 || includeUnmatched) && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border/70 bg-background/60 px-2.5 py-1.5 text-[11px] text-muted-foreground">
                <span>
                  {includeUnmatched
                    ? `已包含模糊/低相关结果（共 ${filteredOutCount} 条低相关项已置底排序）`
                    : `已自动过滤 ${filteredOutCount} 条不相关结果`}
                </span>
                <button
                  type="button"
                  onClick={() => {
                    const next = !includeUnmatched
                    setIncludeUnmatched(next)
                    if (media) {
                      void runSearch(media, queryText, seasonText, meta, disabledSources, includeHexPool, next)
                    }
                  }}
                  className="font-medium text-primary hover:underline cursor-pointer"
                >
                  {includeUnmatched ? "恢复精准过滤" : "仍查看模糊结果"}
                </button>
              </div>
            )}

            {/* Compact target bar (115 save path + downloader selector) */}
            {meta && (shareCapableStorages.length > 0 || downloaders.length > 0) && (
              <div className="border-t border-border/60 pt-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px] text-muted-foreground">
                  <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                    {shareCapableStorages.length > 0 && (
                      <span className="flex min-w-0 max-w-full flex-wrap items-center gap-1">
                        <FolderOpen className="h-3.5 w-3.5 shrink-0 text-primary" />
                        <span className="shrink-0">115 转存：</span>
                        <span className="min-w-0 break-all font-mono text-foreground">{effectiveSavePath}</span>
                        {savePathTriggersOrganize && (
                          <Badge variant="success" className="shrink-0 text-[10px] px-1.5 py-0">自动整理</Badge>
                        )}
                      </span>
                    )}
                    {downloaders.length === 1 && (
                      <span className="inline-flex min-w-0 items-center gap-1">
                        <Download className="h-3.5 w-3.5 shrink-0 text-primary" />
                        <span className="shrink-0">下载器：</span>
                        <span className="truncate text-foreground">{downloaders[0].name}</span>
                      </span>
                    )}
                    {downloaders.length > 1 && (
                      <label className="inline-flex items-center gap-1.5">
                        <Download className="h-3.5 w-3.5 shrink-0 text-primary" />
                        <span className="shrink-0">下载器：</span>
                        <select
                          className="h-8 sm:h-6 rounded-md border border-input bg-background px-2 sm:px-1.5 text-xs sm:text-[11px] text-foreground"
                          value={effectiveDownloaderID}
                          onChange={e => persistDownloaderID(e.target.value)}
                        >
                          {downloaders.map(d => (
                            <option key={d.id} value={d.id}>{d.name}</option>
                          ))}
                        </select>
                      </label>
                    )}
                  </div>
                  {shareCapableStorages.length > 0 && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      className="h-6 px-2 text-[11px]"
                      onClick={() => setShowTargetConfig(v => !v)}
                    >
                      <SlidersHorizontal className="h-3 w-3" />
                      {showTargetConfig ? "收起目录" : "修改转存目录"}
                    </Button>
                  )}
                </div>

                {showTargetConfig && shareCapableStorages.length > 0 && (
                  <div className="mt-2.5 grid gap-2.5 rounded-xl border border-border/80 bg-background/70 p-2.5 sm:grid-cols-2">
                    {shareCapableStorages.length > 1 && (
                      <div className="space-y-1">
                        <div className="text-[11px] font-medium text-muted-foreground">115 账号</div>
                        <select
                          className="h-8 w-full rounded-lg border border-input bg-card px-2.5 text-xs text-foreground"
                          value={effectiveStorageID}
                          onChange={e => persistStorageID(e.target.value)}
                        >
                          {shareCapableStorages.map(st => (
                            <option key={st.id} value={st.id}>{st.name}</option>
                          ))}
                        </select>
                      </div>
                    )}
                    <div className={cn("space-y-1", shareCapableStorages.length <= 1 && "sm:col-span-2")}>
                      <div className="text-[11px] font-medium text-muted-foreground">
                        115 转存 / 离线目录（匹配整理源目录时将自动整理与生成 STRM）
                      </div>
                      <RemoteFolderPicker
                        value={effectiveSavePath}
                        driverName={effectiveStorageID}
                        placeholder="选择 115 保存目录"
                        onChange={p => persistSavePath(p)}
                      />
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>

          {/* 2. Local Filter & Sort Bar */}
          {items.length > 0 && (
            <div className="space-y-2">
              <div className="flex flex-wrap items-center gap-1.5">
                {(
                  [
                    { key: "all", label: "全部" },
                    { key: "115", label: "115 分享" },
                    { key: "torrent", label: "PT / BT" },
                    { key: "magnet", label: "磁力 / ED2K" },
                    { key: "hexpool", label: "HexPool" },
                    { key: "other_cloud", label: "其他网盘" },
                  ] as { key: KindFilter; label: string }[]
                )
                  .filter(opt => opt.key === "all" || kindCounts[opt.key] > 0)
                  .map(opt => (
                    <button
                      key={opt.key}
                      type="button"
                      onClick={() => setKindFilter(opt.key)}
                      className={cn(
                        "inline-flex items-center gap-1 rounded-full px-2.5 py-1 text-[11.5px] font-medium transition-colors cursor-pointer",
                        kindFilter === opt.key
                          ? "bg-[var(--mdy-btn-primary)] text-[var(--mdy-btn-on-primary)] shadow-xs"
                          : "bg-secondary text-muted-foreground hover:text-foreground"
                      )}
                    >
                      <span>{opt.label}</span>
                      <span className="text-[10.5px] opacity-80 tabular-nums">{kindCounts[opt.key]}</span>
                    </button>
                  ))}

                <div className="flex w-full items-center gap-1.5 sm:ml-auto sm:w-auto">
                  <Input
                    value={localKeyword}
                    onChange={e => setLocalKeyword(e.target.value)}
                    placeholder="结果内过滤..."
                    className="h-9 sm:h-7 min-w-0 flex-1 sm:w-36 sm:flex-none text-xs sm:text-[11.5px]"
                  />
                  <select
                    className="h-9 sm:h-7 shrink-0 rounded-lg border border-input bg-card px-2 text-xs sm:text-[11.5px]"
                    value={sortBy}
                    onChange={e => setSortBy(e.target.value as SortBy)}
                  >
                    <option value="recommended">综合推荐</option>
                    <option value="size">体积最大</option>
                    <option value="seeders">做种最多</option>
                    <option value="newest">最新发布</option>
                  </select>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-1.5 text-[11px]">
                <button
                  type="button"
                  onClick={() => setResFilter(v => v === "2160p" ? "" : "2160p")}
                  className={cn(
                    "rounded-md border px-2 py-0.5 font-medium transition-colors cursor-pointer",
                    resFilter === "2160p" ? "border-primary bg-primary/12 text-primary" : "border-border text-muted-foreground hover:text-foreground"
                  )}
                >
                  4K
                </button>
                <button
                  type="button"
                  onClick={() => setResFilter(v => v === "1080p" ? "" : "1080p")}
                  className={cn(
                    "rounded-md border px-2 py-0.5 font-medium transition-colors cursor-pointer",
                    resFilter === "1080p" ? "border-primary bg-primary/12 text-primary" : "border-border text-muted-foreground hover:text-foreground"
                  )}
                >
                  1080p
                </button>
                <button
                  type="button"
                  onClick={() => setOnlyChineseSub(v => !v)}
                  className={cn(
                    "rounded-md border px-2 py-0.5 font-medium transition-colors cursor-pointer",
                    onlyChineseSub ? "border-primary bg-primary/12 text-primary" : "border-border text-muted-foreground hover:text-foreground"
                  )}
                >
                  仅中字
                </button>
                {hasFreeItems && (
                  <button
                    type="button"
                    onClick={() => setOnlyFree(v => !v)}
                    className={cn(
                      "rounded-md border px-2 py-0.5 font-medium transition-colors cursor-pointer",
                      onlyFree ? "border-emerald-500 bg-emerald-500/12 text-emerald-700 dark:text-emerald-300" : "border-border text-muted-foreground hover:text-foreground"
                    )}
                  >
                    仅 Free
                  </button>
                )}
                {hasHRItems && (
                  <button
                    type="button"
                    onClick={() => setExcludeHR(v => !v)}
                    className={cn(
                      "rounded-md border px-2 py-0.5 font-medium transition-colors cursor-pointer",
                      excludeHR ? "border-amber-500 bg-amber-500/12 text-amber-700 dark:text-amber-300" : "border-border text-muted-foreground hover:text-foreground"
                    )}
                  >
                    排除 H&amp;R
                  </button>
                )}
                <span className="ml-auto text-muted-foreground tabular-nums">
                  显示 {filteredItems.length} / {items.length} 条
                  {deduplicatedCount > 0 ? `（已去重 ${deduplicatedCount} 条）` : ""}
                </span>
              </div>
            </div>
          )}

          {/* 3. Results Body */}
          {noSearchableSources ? (
            <EmptyState
              icon={<Settings className="h-5 w-5" />}
              title="尚未配置可主动搜索的资源源"
              description="请先在设置中心启用 PanSou、TG 频道、PT 站点或动漫源插件，或接入 HexPool 协作。"
            >
              <Button size="sm" variant="outline" onClick={() => { onClose(); navigate("/settings/extensions") }}>
                前往配置源插件
              </Button>
            </EmptyState>
          ) : searching && items.length === 0 ? (
            <div className="flex flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-border py-14 text-xs text-muted-foreground">
              <Loader2 className="h-5 w-5 animate-spin text-primary" />
              <p>正在并发检索已启用资源源...</p>
            </div>
          ) : searchError ? (
            <div className="rounded-xl border border-destructive/30 bg-destructive/8 p-4 text-xs text-destructive">
              {searchError}
            </div>
          ) : hasSearched && items.length === 0 ? (
            <EmptyState
              icon={<Search className="h-5 w-5" />}
              title="未找到相关资源"
              description="可以尝试切换原名、简化关键词，或确认上方已勾选对应的源插件。"
            />
          ) : filteredItems.length === 0 && items.length > 0 ? (
            <EmptyState
              icon={<Search className="h-5 w-5" />}
              title="当前筛选条件下无匹配项"
              description="点击下方按钮清空筛选项查看全部结果。"
            >
              <Button
                size="xs"
                variant="outline"
                onClick={() => {
                  setKindFilter("all")
                  setResFilter("")
                  setOnlyChineseSub(false)
                  setOnlyFree(false)
                  setExcludeHR(false)
                  setLocalKeyword("")
                }}
              >
                重置筛选
              </Button>
            </EmptyState>
          ) : (
            <div className="space-y-2">
              {filteredItems.map(item => {
                const doneLabel = doneMap[item.fingerprint]
                const seLabel = formatSeasonEpBadge(item)
                const sizeText = formatBytes(item.size_bytes)
                const pubText = formatPublished(item.published_at)
                const isFree = item.download_factor === 0
                const isHalf = item.download_factor !== null && item.download_factor !== undefined && item.download_factor > 0 && item.download_factor < 1
                const can115Transfer = item.actions.includes("share_transfer") && shareCapableStorages.length > 0
                const can115Preview = item.actions.includes("share_preview") && shareCapableStorages.length > 0
                const canDownload = item.actions.includes("downloader_submit") && downloaders.length > 0
                const canOffline = item.actions.includes("cloud_offline") && offlineCapableStorages.length > 0
                const canHexPool = item.actions.includes("hexpool_receive")
                const canCopy = item.actions.includes("copy_link") && Boolean(item.download_url || item.ed2k)
                const isLocked = Boolean(item.requires_unlock && !item.download_url)
                const unlockCost = isLocked ? (item.unlock_cost || 0) : 0

                return (
                  <div
                    key={item.fingerprint}
                    className="rounded-xl border border-border/85 bg-card/65 p-3 transition-colors hover:border-primary/35"
                  >
                    <div className="flex flex-col gap-2.5 sm:flex-row sm:items-start sm:justify-between">
                      <div className="min-w-0 flex-1 space-y-1.5">
                        {/* Badges row */}
                        <div className="flex flex-wrap items-center gap-1">
                          <Badge
                            variant={
                              item.source_kind === "hexpool"
                                ? "success"
                                : item.source_kind === "cloud_share" && item.provider?.toLowerCase() === "115"
                                  ? "primary"
                                  : item.source_kind === "torrent"
                                    ? "blue"
                                    : "outline"
                            }
                            className="text-[10.5px]"
                          >
                            {providerLabel(item)}
                          </Badge>
                          {item.parsed?.resolution && (
                            <Badge variant="teal" className="text-[10.5px]">{item.parsed.resolution}</Badge>
                          )}
                          {item.parsed?.source_tier && (
                            <Badge variant="outline" className="text-[10.5px] uppercase">{item.parsed.source_tier}</Badge>
                          )}
                          {item.parsed?.hdr_formats?.map(h => (
                            <Badge key={h} variant="warning" className="text-[10.5px]">{h}</Badge>
                          ))}
                          {item.parsed?.video_codec && (
                            <Badge variant="default" className="text-[10.5px] uppercase">{item.parsed.video_codec}</Badge>
                          )}
                          {(item.parsed?.subtitle_languages || []).includes("zh") && (
                            <Badge variant="success" className="text-[10.5px]">中字</Badge>
                          )}
                          {seLabel && (
                            <Badge variant="outline" className="text-[10.5px]">{seLabel}</Badge>
                          )}
                          {isFree && <Badge variant="success" className="text-[10.5px]">FREE</Badge>}
                          {isHalf && <Badge variant="blue" className="text-[10.5px]">{Math.round((item.download_factor || 0) * 100)}%</Badge>}
                          {item.hit_and_run && <Badge variant="destructive" className="text-[10.5px]">H&amp;R</Badge>}
                          {isLocked && unlockCost > 0 && (
                            <Badge variant="warning" className="gap-0.5 text-[10.5px]">
                              <Lock className="h-2.5 w-2.5" />
                              需解锁 · {unlockCost} 积分
                            </Badge>
                          )}
                          {isLocked && unlockCost === 0 && (
                            <Badge variant="outline" className="text-[10.5px]">
                              {item.unlocked ? "已解锁 · 待取链" : "免费解锁"}
                            </Badge>
                          )}
                          {!isLocked && item.unlocked && (
                            <Badge variant="success" className="text-[10.5px]">已解锁</Badge>
                          )}
                        </div>

                        {/* Title & subtitle */}
                        <p className="break-words text-[13px] font-medium leading-snug text-foreground">
                          {item.title}
                        </p>
                        {item.subtitle && item.subtitle !== item.title && (
                          <p className="break-words text-[11.5px] text-muted-foreground">
                            {item.subtitle}
                          </p>
                        )}

                        {/* Meta line */}
                        <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
                          <span>来源：{item.source_names.join(" / ")}</span>
                          {sizeText && <span>体积：{sizeText}</span>}
                          {item.seeders !== null && item.seeders !== undefined && (
                            <span>
                              做种：{item.seeders}
                              {item.leechers !== null && item.leechers !== undefined ? ` / 下载 ${item.leechers}` : ""}
                            </span>
                          )}
                          {pubText && <span>{pubText}</span>}
                          {item.receive_code && <span className="font-mono">提取码：{item.receive_code}</span>}
                        </div>
                      </div>

                      {/* Direct Actions */}
                      <div className="flex shrink-0 flex-wrap items-center gap-1.5 sm:flex-col sm:items-end">
                        <div className="flex flex-wrap items-center gap-1.5">
                          {doneLabel && (
                            <Badge variant="success" className="gap-1 text-[11px]">
                              <Check className="h-3 w-3" />
                              {doneLabel}
                            </Badge>
                          )}

                          {can115Transfer && (
                            <Button
                              size="xs"
                              disabled={busyKey === `${item.fingerprint}:share_transfer`}
                              onClick={() => requestActionWithUnlockGuard(item, "share_transfer")}
                            >
                              {busyKey === `${item.fingerprint}:share_transfer` ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : isLocked && unlockCost > 0 ? (
                                <Lock className="h-3 w-3" />
                              ) : (
                                <HardDrive className="h-3 w-3" />
                              )}
                              {isLocked ? (unlockCost > 0 ? `解锁转存 (-${unlockCost}分)` : "解锁转存") : "转存"}
                            </Button>
                          )}

                          {can115Preview && (
                            <Button
                              size="xs"
                              variant="outline"
                              disabled={Boolean(busyKey)}
                              onClick={() => requestActionWithUnlockGuard(item, "share_preview")}
                              title={isLocked ? "先解锁分享链接，再展开文件列表勾选转存" : "展开分享内文件列表，勾选指定文件/单集转存"}
                            >
                              <ListChecks className="h-3 w-3" />
                              {isLocked ? "解锁挑文件" : "挑文件"}
                            </Button>
                          )}

                          {canHexPool && (
                            <Button
                              size="xs"
                              disabled={busyKey === `${item.fingerprint}:hexpool_receive`}
                              onClick={() => void dispatchItem(item, "hexpool_receive")}
                            >
                              {busyKey === `${item.fingerprint}:hexpool_receive` ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <Zap className="h-3 w-3" />
                              )}
                              秒传
                            </Button>
                          )}

                          {canDownload && (
                            <Button
                              size="xs"
                              variant={can115Transfer ? "outline" : "default"}
                              disabled={busyKey === `${item.fingerprint}:downloader_submit`}
                              onClick={() => requestActionWithUnlockGuard(item, "downloader_submit")}
                            >
                              {busyKey === `${item.fingerprint}:downloader_submit` ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <Download className="h-3 w-3" />
                              )}
                              {isLocked ? (unlockCost > 0 ? `解锁下载 (-${unlockCost}分)` : "解锁下载") : "下载"}
                            </Button>
                          )}

                          {canOffline && (
                            <Button
                              size="xs"
                              variant={canDownload ? "outline" : "default"}
                              disabled={busyKey === `${item.fingerprint}:cloud_offline`}
                              onClick={() => requestActionWithUnlockGuard(item, "cloud_offline")}
                            >
                              {busyKey === `${item.fingerprint}:cloud_offline` ? (
                                <Loader2 className="h-3 w-3 animate-spin" />
                              ) : (
                                <CloudDownload className="h-3 w-3" />
                              )}
                              {isLocked ? (unlockCost > 0 ? `解锁离线 (-${unlockCost}分)` : "解锁离线") : "115离线"}
                            </Button>
                          )}

                          {!can115Transfer && !canDownload && !canOffline && !canHexPool && item.actions.includes("downloader_submit") && (
                            <Button
                              size="xs"
                              variant="outline"
                              onClick={() => { onClose(); navigate("/settings/extensions") }}
                            >
                              未配下载器
                            </Button>
                          )}
                        </div>

                        {(canCopy || item.detail_url) && (
                          <div className="flex items-center gap-1">
                            {canCopy && (
                              <Button
                                size="xs"
                                variant="ghost"
                                className="h-6 px-1.5 text-[11px] text-muted-foreground"
                                onClick={() => void handleCopyItemLink(item)}
                                title="复制链接"
                              >
                                <Copy className="h-3 w-3" />
                                复制
                              </Button>
                            )}
                            {item.detail_url && (
                              <Button
                                size="xs"
                                variant="ghost"
                                className="h-6 px-1.5 text-[11px] text-muted-foreground"
                                asChild
                              >
                                <a href={item.detail_url} target="_blank" rel="noreferrer">
                                  <ExternalLink className="h-3 w-3" />
                                  原页
                                </a>
                              </Button>
                            )}
                          </div>
                        )}
                      </div>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </SlidePanel>

      {/* 115 Share Selective File Transfer Dialog */}
      <Dialog open={Boolean(previewItem)} onOpenChange={v => { if (!v) setPreviewItem(null) }}>
        <DialogContent className="max-w-xl bg-card">
          <DialogHeader>
            <DialogTitle className="truncate">挑选 115 分享文件</DialogTitle>
            <DialogDescription className="truncate">
              {previewTitle || previewItem?.title} · 将转存至 <span className="font-mono">{effectiveSavePath}</span>
            </DialogDescription>
          </DialogHeader>

          {previewLoading ? (
            <div className="flex items-center justify-center gap-2 py-10 text-xs text-muted-foreground">
              <Loader2 className="h-4 w-4 animate-spin text-primary" />
              正在读取分享文件列表...
            </div>
          ) : nonDirPreviewFiles.length === 0 ? (
            <div className="py-8 text-center text-xs text-muted-foreground">
              未解析到可选文件，可以直接使用「转存」保存整个分享。
            </div>
          ) : (
            <div className="space-y-2.5">
              <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                <div className="flex items-center gap-1.5">
                  <Button
                    type="button"
                    size="xs"
                    variant="outline"
                    onClick={() => setPreviewSelected(new Set(nonDirPreviewFiles.map(f => f.id)))}
                  >
                    全选 ({nonDirPreviewFiles.length})
                  </Button>
                  <Button
                    type="button"
                    size="xs"
                    variant="outline"
                    onClick={() => setPreviewSelected(new Set(nonDirPreviewFiles.filter(f => VIDEO_EXT_RE.test(f.name)).map(f => f.id)))}
                  >
                    仅选视频
                  </Button>
                  <Button
                    type="button"
                    size="xs"
                    variant="ghost"
                    onClick={() => setPreviewSelected(new Set())}
                  >
                    清空
                  </Button>
                </div>
                <span className="text-muted-foreground tabular-nums">已选 {previewSelected.size} 项</span>
              </div>

              <div className="max-h-72 space-y-1 overflow-y-auto rounded-xl border border-border bg-background/60 p-2">
                {nonDirPreviewFiles.map(f => {
                  const checked = previewSelected.has(f.id)
                  return (
                    <label
                      key={f.id}
                      className="flex items-center gap-2.5 rounded-lg px-2 py-1.5 text-xs hover:bg-secondary/60 cursor-pointer"
                    >
                      <input
                        type="checkbox"
                        className="h-3.5 w-3.5 shrink-0 rounded border-border accent-primary"
                        checked={checked}
                        onChange={e => {
                          const val = e.target.checked
                          setPreviewSelected(prev => {
                            const next = new Set(prev)
                            if (val) next.add(f.id)
                            else next.delete(f.id)
                            return next
                          })
                        }}
                      />
                      <span className="min-w-0 flex-1 break-all text-foreground" title={f.path || f.name}>
                        {f.path && f.path !== `/${f.name}` ? f.path : f.name}
                      </span>
                      <span className="shrink-0 font-mono text-[11px] text-muted-foreground tabular-nums">
                        {formatBytes(f.size)}
                      </span>
                    </label>
                  )
                })}
              </div>
            </div>
          )}

          <DialogFooter>
            <Button variant="outline" size="sm" onClick={() => setPreviewItem(null)}>
              取消
            </Button>
            <Button
              size="sm"
              disabled={previewLoading || previewSubmitting || previewSelected.size === 0}
              onClick={() => void handleConfirmPreviewTransfer()}
            >
              {previewSubmitting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <HardDrive className="h-3.5 w-3.5" />}
              转存选中 ({previewSelected.size})
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Paid Unlock Confirmation Dialog */}
      <Dialog open={Boolean(unlockConfirm)} onOpenChange={v => { if (!v) setUnlockConfirm(null) }}>
        <DialogContent className="max-w-md bg-card">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-1.5">
              <Lock className="h-4 w-4 text-amber-500" />
              确认消耗积分解锁资源
            </DialogTitle>
            <DialogDescription>
              本次解锁将向来源站消耗 <span className="font-semibold text-foreground">{unlockConfirm?.item.unlock_cost ?? 0} 积分</span>。解锁成功后链接会自动缓存在本地，后续再次操作同一资源不会重复扣分。
            </DialogDescription>
          </DialogHeader>
          {unlockConfirm && (
            <div className="rounded-lg border border-border bg-background/60 p-3 text-xs space-y-1">
              <p className="font-medium text-foreground break-words">{unlockConfirm.item.title}</p>
              <p className="text-muted-foreground">
                来源：{unlockConfirm.item.source_names.join(" / ")}
                {unlockConfirm.item.size_bytes ? ` · 体积：${formatBytes(unlockConfirm.item.size_bytes)}` : ""}
              </p>
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" size="sm" onClick={() => setUnlockConfirm(null)}>
              取消
            </Button>
            <Button size="sm" onClick={handleConfirmUnlockAction}>
              <Lock className="h-3.5 w-3.5" />
              确认解锁（-{unlockConfirm?.item.unlock_cost ?? 0} 积分）
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
