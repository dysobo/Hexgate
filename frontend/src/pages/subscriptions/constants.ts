import type { PrepareSourceOption, QualitySnapshot, SmartPolicy, StorageOption } from "./types"

export const DEFAULT_SMART_POLICY: SmartPolicy = {
  target_resolution: "2160p",
  target_source: "web-dl",
  strict_resolution: false,
  allow_upgrade: true,
  watchable_languages: ["zh"],
  movie_wait_hours: 12,
  episode_wait_hours: 4,
  exclude_dv_p5: true,
}

export const DELIVERY_LABELS: Record<string, string> = {
  pinned_share: "L1 分享追更",
  cloud_share: "L2 云分享直存",
  hexpool_rapid: "L3 HexPool 秒传",
  cloud_offline: "L4 云离线",
  pt_upload: "L5 PT 暂存入云",
}

export const TMDB_IMAGE_BASE = "https://image.tmdb.org/t/p/w342"

export const COUNTRY_PRESETS = [
  { value: "CN", label: "中国大陆 (CN)" },
  { value: "HK", label: "中国香港 (HK)" },
  { value: "TW", label: "中国台湾 (TW)" },
  { value: "JP", label: "日本 (JP)" },
  { value: "KR", label: "韩国 (KR)" },
  { value: "US", label: "美国 (US)" },
  { value: "GB", label: "英国 (GB)" },
]

export const GENRE_PRESETS = [
  { value: 16, label: "动画" },
  { value: 18, label: "剧情" },
  { value: 10765, label: "科幻奇幻" },
  { value: 878, label: "科幻(影)" },
  { value: 9648, label: "悬疑" },
  { value: 35, label: "喜剧" },
  { value: 28, label: "动作" },
  { value: 99, label: "纪录片" },
]

export const RESOLUTION_PRESETS = ["2160p", "1080p", "720p"]
export const HDR_PRESETS = ["HDR10", "DV", "HDR10+", "HLG", "SDR"]
export const LANGUAGE_PRESETS = [
  { value: "zh", label: "中文 (zh)" },
  { value: "en", label: "英文 (en)" },
  { value: "ja", label: "日语 (ja)" },
  { value: "ko", label: "韩语 (ko)" },
]

export function parseWaitHoursInput(raw: string): number {
  if (raw.trim() === "") return 0
  const n = Math.floor(Number(raw))
  return Number.isFinite(n) && n >= 0 ? n : 0
}

export function formatCountdown(iso?: string): string {
  if (!iso) return ""
  const target = new Date(iso).getTime()
  if (Number.isNaN(target)) return ""
  const diffMin = Math.round((target - Date.now()) / 60000)
  const clock = new Date(target).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
  if (diffMin <= 0) return `即将触发 (${clock})`
  if (diffMin < 60) return `约 ${diffMin} 分钟后 (${clock})`
  const h = Math.floor(diffMin / 60)
  const m = diffMin % 60
  return `约 ${h}h${m > 0 ? `${m}m` : ""} 后 (${clock})`
}

export function formatQualitySummary(q?: QualitySnapshot): string {
  if (!q) return ""
  const parts = [
    q.resolution,
    q.source_tier?.toUpperCase(),
    q.hdr && q.hdr.length > 0 ? q.hdr.join("/") : undefined,
    q.video_codec,
    q.release_group ? `-${q.release_group}` : undefined,
  ].filter(Boolean)
  return parts.join(" · ")
}

export function subscriptionStatusMeta(status: string): { label: string; dotClass: string; ambientClass: string } {
  switch (status) {
    case "active":
      return {
        label: "追更中",
        dotClass: "bg-emerald-400",
        ambientClass: "from-emerald-500/[0.06] via-transparent to-transparent",
      }
    case "paused":
      return {
        label: "已暂停",
        dotClass: "bg-zinc-400",
        ambientClass: "from-zinc-500/[0.06] via-transparent to-transparent",
      }
    case "completed":
      return {
        label: "已收齐",
        dotClass: "bg-sky-400",
        ambientClass: "from-sky-500/[0.07] via-transparent to-transparent",
      }
    default:
      return {
        label: status,
        dotClass: "bg-primary",
        ambientClass: "from-primary/[0.06] via-transparent to-transparent",
      }
  }
}

export function wantedCellClass(status: string, inScope: boolean): string {
  if (!inScope) return "bg-muted/40 text-muted-foreground/60 border-border/50"
  switch (status) {
    case "fulfilled":
      return "bg-emerald-500/20 text-emerald-700 dark:text-emerald-300 border-emerald-500/40"
    case "waiting":
    case "awaiting_subtitles":
      return "bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/40"
    case "grabbed":
    case "downloading":
    case "uploading":
    case "organizing":
      return "bg-sky-500/20 text-sky-700 dark:text-sky-300 border-sky-500/40"
    case "failed":
      return "bg-rose-500/20 text-rose-700 dark:text-rose-300 border-rose-500/40"
    default:
      return "bg-secondary/60 text-foreground border-border"
  }
}

export function wantedStatusMeta(status: string, inScope: boolean): {
  label: string
  variant: "success" | "warning" | "blue" | "destructive" | "default" | "outline"
} {
  if (!inScope) return { label: "未追踪范围", variant: "outline" }
  switch (status) {
    case "fulfilled":
      return { label: "已入库", variant: "success" }
    case "waiting":
      return { label: "等待最优源", variant: "warning" }
    case "awaiting_subtitles":
      return { label: "防生肉等字幕", variant: "warning" }
    case "grabbed":
      return { label: "已命中待调度", variant: "blue" }
    case "downloading":
      return { label: "下载中", variant: "blue" }
    case "uploading":
      return { label: "上传入云中", variant: "blue" }
    case "organizing":
      return { label: "整理生成 STRM", variant: "blue" }
    case "failed":
      return { label: "抓取失败", variant: "destructive" }
    case "wanted":
      return { label: "缺集待抓", variant: "default" }
    default:
      return { label: status, variant: "outline" }
  }
}

export function formatStorageTypeLabel(rawType?: string): string {
  const norm = (rawType || "").trim().toLowerCase()
  switch (norm) {
    case "115":
      return "115网盘"
    case "openlist":
      return "OpenList"
    case "webdav":
      return "WebDAV"
    case "123pan":
      return "123云盘"
    case "cloud189":
      return "天翼云盘"
    case "alipan":
    case "aliyundrive":
      return "阿里云盘"
    case "guangyapan":
      return "光鸭云盘"
    case "quark":
      return "夸克网盘"
    case "baidu":
      return "百度网盘"
    default:
      return norm ? norm.toUpperCase() : "云盘"
  }
}

export function resolveStorageOption(storages: StorageOption[], rawId?: string): StorageOption | undefined {
  const target = (rawId || "").trim().toLowerCase()
  if (!target) return undefined
  return storages.find(
    st =>
      st.id.trim().toLowerCase() === target ||
      st.name.trim().toLowerCase() === target ||
      st.aliases?.some(alias => alias.trim().toLowerCase() === target)
  )
}

export function resolveDefaultStorageOption(storages: StorageOption[], rawDefaultId?: string): StorageOption | undefined {
  return (
    resolveStorageOption(storages, rawDefaultId) ||
    storages.find(st => st.is_default) ||
    storages[0]
  )
}

export function formatStorageIdentity(st: StorageOption): string {
  const typeLabel = formatStorageTypeLabel(st.type)
  const name = (st.name || st.id || "").trim()
  const base = name ? `${typeLabel} · ${name}` : typeLabel
  const detail = (st.account_label || "").trim() ||
    (st.uid?.trim() ? `UID ${st.uid.trim()}` : "") ||
    (st.username?.trim() || "")
  if (detail && !name.toLowerCase().includes(detail.toLowerCase()) && !(st.uid?.trim() && name.includes(st.uid.trim()))) {
    return `${base}（${detail}）`
  }
  return base
}

export function formatStorageOptionLabel(st: StorageOption, isDefault = false): string {
  const label = formatStorageIdentity(st)
  return isDefault ? `${label} · 默认` : label
}

export function formatDefaultStorageOptionText(storages: StorageOption[], rawDefaultId?: string): string {
  const def = resolveDefaultStorageOption(storages, rawDefaultId)
  if (def) {
    return `默认云盘（${formatStorageIdentity(def)}）`
  }
  const fallback = (rawDefaultId || "").trim()
  if (fallback) {
    return `默认云盘（${fallback}）`
  }
  return "默认云盘（暂未配置可用云盘）"
}

export function formatStorageCompactLabel(
  storages: StorageOption[],
  rawId?: string,
  rawDefaultId?: string
): string {
  const target = (rawId || "").trim()
  if (target) {
    const matched = resolveStorageOption(storages, target)
    if (matched) {
      return formatStorageIdentity(matched)
    }
    return target
  }
  const def = resolveDefaultStorageOption(storages, rawDefaultId)
  if (def) {
    return `${formatStorageIdentity(def)}（默认）`
  }
  return "默认云盘"
}

export type SubscriptionSourceTypeMeta = {
  short: string
  groupLabel: string
  order: number
  badgeClass: string
}

export function subscriptionSourceTypeMeta(pluginType?: string): SubscriptionSourceTypeMeta {
  const norm = (pluginType || "").trim().toLowerCase()
  switch (norm) {
    case "tg":
      return {
        short: "TG",
        groupLabel: "TG 频道",
        order: 1,
        badgeClass: "bg-sky-500/12 text-sky-600 dark:text-sky-400 border-sky-500/25",
      }
    case "pansou":
      return {
        short: "盘搜",
        groupLabel: "PanSou",
        order: 2,
        badgeClass: "bg-blue-500/12 text-blue-600 dark:text-blue-400 border-blue-500/25",
      }
    case "hexpool":
      return {
        short: "HexPool",
        groupLabel: "HexPool 池",
        order: 3,
        badgeClass: "bg-emerald-500/12 text-emerald-600 dark:text-emerald-400 border-emerald-500/25",
      }
    case "dian115":
      return {
        short: "颠影",
        groupLabel: "颠影插件",
        order: 4,
        badgeClass: "bg-violet-500/12 text-violet-600 dark:text-violet-400 border-violet-500/25",
      }
    case "anime":
      return {
        short: "动漫",
        groupLabel: "动漫 BT",
        order: 6,
        badgeClass: "bg-pink-500/12 text-pink-600 dark:text-pink-400 border-pink-500/25",
      }
    case "pt":
      return {
        short: "PT",
        groupLabel: "PT 站点",
        order: 7,
        badgeClass: "bg-amber-500/12 text-amber-600 dark:text-amber-400 border-amber-500/25",
      }
    default:
      return {
        short: norm ? norm.toUpperCase() : "插件",
        groupLabel: norm || "其他插件",
        order: 5,
        badgeClass: "bg-muted text-muted-foreground border-border",
      }
  }
}

export function sortSubscriptionSources(sources: PrepareSourceOption[]): PrepareSourceOption[] {
  return [...sources].sort((a, b) => {
    const ma = subscriptionSourceTypeMeta(a.plugin_type)
    const mb = subscriptionSourceTypeMeta(b.plugin_type)
    if (ma.order !== mb.order) return ma.order - mb.order
    return (a.name || a.id).localeCompare(b.name || b.id, "zh-CN")
  })
}

export function isDefaultSourceOrder(
  availableSources: PrepareSourceOption[],
  selectedIds: string[]
): boolean {
  const defaultIds = sortSubscriptionSources(availableSources).map(s => s.id)
  if (defaultIds.length === 0) return selectedIds.length === 0
  if (selectedIds.length !== defaultIds.length) return false
  return defaultIds.every((id, idx) => selectedIds[idx] === id)
}

export function resolveSelectedSourceIds(
  availableSources: PrepareSourceOption[],
  boundSourceIds?: string[]
): string[] {
  if (availableSources.length === 0) return []
  const defaultOrdered = sortSubscriptionSources(availableSources)
  const bound = (boundSourceIds || []).map(s => s.trim().toLowerCase()).filter(Boolean)
  if (bound.length === 0) {
    return defaultOrdered.map(s => s.id)
  }
  const result: string[] = []
  const seen = new Set<string>()
  for (const token of bound) {
    for (const src of defaultOrdered) {
      if (seen.has(src.id)) continue
      const id = src.id.trim().toLowerCase()
      const name = src.name.trim().toLowerCase()
      const ptype = src.plugin_type.trim().toLowerCase()
      const matched =
        token === id ||
        token === name ||
        token === ptype ||
        (id === "hexpool" && token === "hexpool_rapid")
      if (matched) {
        seen.add(src.id)
        result.push(src.id)
      }
    }
  }
  return result
}

export function buildSourceIdsPayload(
  availableSources: PrepareSourceOption[],
  selectedIds: string[]
): string[] {
  if (availableSources.length === 0) return []
  const byId = new Map(availableSources.map(s => [s.id, s]))
  const validOrdered: string[] = []
  const seen = new Set<string>()
  for (const rawId of selectedIds) {
    const id = rawId.trim()
    if (!id || seen.has(id) || !byId.has(id)) continue
    seen.add(id)
    validOrdered.push(id)
  }
  if (isDefaultSourceOrder(availableSources, validOrdered)) {
    return []
  }
  return validOrdered
}
