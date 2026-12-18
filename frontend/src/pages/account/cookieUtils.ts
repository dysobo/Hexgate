/**
 * 账号页 cookie 相关的纯函数与工具（Emby 用户显示名、绑定归一化、缓存 key、
 * 115 UID 提取、单账号多端 Cookie 聚合与去重容量汇总）。
 */
import type { CookieEntry } from "@/lib/config"
import type { AccountInfoData } from "@/features/account/types"
import { humanUserName } from "../../lib/userDisplay.ts"
import type { CookieType, EmbyUserAccount } from "./types"

export const QR_APP_LABELS = [
  "QAndroid",
  "网页版",
  "115 iOS",
  "115 Android",
  "115 iPad",
  "TV",
  "微信小程序",
  "支付宝小程序",
  "iOS",
  "Android",
] as const

export interface IndexedCookieSlot {
  index: number
  entry: CookieEntry
}

export interface GuestAccountGroup {
  key: string
  uid: string
  primaryIndex: number
  indices: number[]
  slots: IndexedCookieSlot[]
}

export interface PoolCapacitySummary {
  totalBytes: number
  usedBytes: number
  freeBytes: number
  percent: number
  warningCount: number
  activeAccountCount: number
  onlineSlotCount: number
  totalSlotCount: number
  publicPoolCount: number
  boundEmbyUserCount: number
}

export function resolveEmbyUserName(users: EmbyUserAccount[], userID: string | undefined, ...values: Array<string | undefined>) {
  const user = users.find(item => item.emby_user_id === userID)
  return humanUserName(userID, ...values, user?.display_name, user?.emby_user_name)
}

export function getBoundEmbyUsers(entry: CookieEntry) {
  return (entry.bound_emby_users ?? []).filter(user => Boolean(user.id))
}

export function getCookieOwner(entry: CookieEntry) {
  const id = entry.owner_emby_user_id || ""
  if (!id) return null
  return {
    id,
    name: humanUserName(id, entry.owner_emby_user_name),
  }
}

export function normalizeCookieBindings(entry: CookieEntry) {
  const seen = new Set<string>()
  const users = getBoundEmbyUsers(entry).filter(user => {
    if (!user.id || seen.has(user.id)) return false
    seen.add(user.id)
    return true
  })
  entry.bound_emby_users = users
  if (users.length === 0) {
    entry.personal_transfer_enabled = false
  }
}

export function getCookieInfoKey(type: CookieType, index: number) {
  return `${type}:${index}`
}

function fnv1aHex(input: string): string {
  let hash = 0x811c9dc5
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i)
    hash = Math.imul(hash, 0x01000193)
  }
  return (hash >>> 0).toString(16).padStart(8, "0")
}

/**
 * 返回不随数组下标漂移的稳定缓存键：
 * - 优先使用 115 纯数字 UID（`uid:<id>`），同账号多端共享同一份空间/资料缓存；
 * - 无 UID 时按 Cookie 内容计算短指纹（`fp:<hash>`）；
 * - 空 Cookie 时回退旧格式 `${type}:${index}`。
 */
export function getCookieStableInfoKey(
  cookie: string | undefined,
  fallbackType?: CookieType,
  fallbackIndex?: number,
): string {
  const uid = extract115UserID(cookie)
  if (uid) return `uid:${uid}`
  const trimmed = (cookie || "").trim()
  if (trimmed) return `fp:${fnv1aHex(trimmed)}`
  if (fallbackType !== undefined && fallbackIndex !== undefined) {
    return getCookieInfoKey(fallbackType, fallbackIndex)
  }
  return ""
}

export function getCookieLabel(type: CookieType, index: number, entry: CookieEntry) {
  if (entry.name) return entry.name
  return type === "guest_cookies" ? `访客 #${index + 1}` : `Cookie #${index + 1}`
}

export function formatScannedCookieName(accountName: string | undefined, appName: string) {
  const cleanAccountName = accountName?.trim()
  const cleanAppName = appName.trim()
  if (cleanAccountName && cleanAppName) return `${cleanAccountName} ${cleanAppName}`
  return cleanAccountName || cleanAppName
}

export function extract115UserID(cookie: string | undefined): string {
  if (!cookie) return ""
  const match = cookie.match(/(?:^|[;\s])UID=([0-9]+)(?:_|;|\s|$)/i)
  return match?.[1] ?? ""
}

export function extract115SSOEnt(cookie: string | undefined): string {
  if (!cookie) return ""
  const match = cookie.match(/(?:^|[;\s])UID=[0-9]+_([A-Za-z0-9]+)(?:_|;|\s|$)/i)
  return match?.[1]?.toUpperCase() ?? ""
}

const SSOENT_APP_LABELS: Record<string, string> = {
  A1: "网页版",
  B1: "115 客户端",
  D1: "115 iOS",
  D2: "115 iOS",
  D3: "115 iOS",
  F1: "115 Android",
  F2: "115 Android",
  F3: "115 Android",
  M1: "115 Android",
  I1: "115 iPad",
  H1: "TV",
  T1: "TV",
  R1: "微信小程序",
  R2: "支付宝小程序",
  Q1: "QAndroid",
  Q2: "QAndroid",
  Q3: "QAndroid",
  P1: "115 桌面端",
  P2: "115 桌面端",
}

export function inferAppLabelFromSSOEnt(ssoent: string | undefined): string {
  const code = (ssoent || "").trim().toUpperCase()
  if (!code) return ""
  if (SSOENT_APP_LABELS[code]) return SSOENT_APP_LABELS[code]
  if (code.startsWith("A")) return "网页版"
  if (code.startsWith("D")) return "115 iOS"
  if (code.startsWith("F") || code.startsWith("M")) return "115 Android"
  if (code.startsWith("I")) return "115 iPad"
  if (code.startsWith("H") || code.startsWith("T")) return "TV"
  if (code.startsWith("R1")) return "微信小程序"
  if (code.startsWith("R2")) return "支付宝小程序"
  return ""
}

export function inferCookieAppLabel(name: string | undefined, cookie?: string): string {
  const cleanName = (name || "").trim()
  if (cleanName) {
    const lower = cleanName.toLowerCase()
    for (const label of QR_APP_LABELS) {
      if (lower.includes(label.toLowerCase())) return label
    }
    if (lower.includes("web")) return "网页版"
    if (lower.includes("wechat")) return "微信小程序"
    if (lower.includes("alipay")) return "支付宝小程序"
    if (lower.includes("ipad")) return "115 iPad"
  }
  return inferAppLabelFromSSOEnt(extract115SSOEnt(cookie))
}

export interface DuplicateSSOEntConflict {
  uid: string
  ssoent: string
  appLabel: string
  indices: number[]
}

/** 返回条目列表中全部非空去重 115 UID（保持首次出现顺序） */
export function detectDistinctCookieUIDs(entries: CookieEntry[]): string[] {
  const seen = new Set<string>()
  const uids: string[] = []
  for (const entry of entries) {
    const uid = extract115UserID(entry?.cookie)
    if (uid && !seen.has(uid)) {
      seen.add(uid)
      uids.push(uid)
    }
  }
  return uids
}

/** 检测已启用的 Cookie 中是否存在同 115 UID + 同终端标识（ssoent）冲突（115 服务端会互踢下线） */
export function detectDuplicateSSOEntConflicts(entries: CookieEntry[]): DuplicateSSOEntConflict[] {
  const buckets = new Map<string, DuplicateSSOEntConflict>()
  entries.forEach((entry, index) => {
    if (!isSlotActive(entry)) return
    const uid = extract115UserID(entry.cookie)
    const ssoent = extract115SSOEnt(entry.cookie)
    if (!uid || !ssoent) return
    const key = `${uid}:${ssoent}`
    const existing = buckets.get(key)
    if (existing) {
      existing.indices.push(index)
      return
    }
    buckets.set(key, {
      uid,
      ssoent,
      appLabel: inferAppLabelFromSSOEnt(ssoent) || ssoent,
      indices: [index],
    })
  })
  return Array.from(buckets.values()).filter(item => item.indices.length > 1)
}

export function maskCookiePreview(cookie: string | undefined): string {
  const trimmed = (cookie || "").trim()
  if (!trimmed) return "未填写 Cookie"
  const uidMatch = trimmed.match(/(?:^|[;\s])(UID=[^;\s]+)/i)
  if (uidMatch?.[1]) return `${uidMatch[1]} ···`
  return trimmed.length > 24 ? `${trimmed.slice(0, 24)}···` : trimmed
}

export function isSlotActive(entry: CookieEntry | undefined): boolean {
  return Boolean(entry && entry.enabled && entry.cookie?.trim())
}

/**
 * 将访客 Cookie 按 115 UID 聚合成「单账号多端 Cookie」分组。
 * - 拥有相同有效 115 UID 的条目合并为同一张小号卡（支持多端轮询）；
 * - 未填 Cookie 或无法解析 UID 的条目保留为独立卡片，避免误合并。
 */
export function groupGuestCookieEntries(entries: CookieEntry[]): GuestAccountGroup[] {
  const groups: GuestAccountGroup[] = []
  const byUID = new Map<string, GuestAccountGroup>()

  entries.forEach((entry, index) => {
    const uid = extract115UserID(entry.cookie)
    if (uid) {
      const existing = byUID.get(uid)
      if (existing) {
        existing.indices.push(index)
        existing.slots.push({ index, entry })
        return
      }
      const group: GuestAccountGroup = {
        key: `uid:${uid}`,
        uid,
        primaryIndex: index,
        indices: [index],
        slots: [{ index, entry }],
      }
      byUID.set(uid, group)
      groups.push(group)
      return
    }

    groups.push({
      key: `idx:${index}`,
      uid: "",
      primaryIndex: index,
      indices: [index],
      slots: [{ index, entry }],
    })
  })

  return groups
}

export function resolveAccountInfoForIndices(
  type: CookieType,
  indices: number[],
  cookieAccountInfos: Record<string, AccountInfoData>,
  entries?: CookieEntry[],
): AccountInfoData | null {
  if (entries) {
    // 优先按稳定键（uid:<id> 或 fp:<hash>）查询，避免删改重排顺序造成错位
    const activeFirst = [
      ...indices.filter(idx => isSlotActive(entries[idx])),
      ...indices.filter(idx => !isSlotActive(entries[idx])),
    ]
    for (const idx of activeFirst) {
      const stableKey = getCookieStableInfoKey(entries[idx]?.cookie)
      if (stableKey && cookieAccountInfos[stableKey]) {
        return cookieAccountInfos[stableKey]
      }
    }
  }
  for (const idx of indices) {
    const info = cookieAccountInfos[getCookieInfoKey(type, idx)]
    if (info) return info
  }
  return null
}

/**
 * 按独立 115 账号去重汇总号池容量，避免同账号多条 Cookie 重复计算 TB。
 */
export function summarize115PoolCapacity(
  mainCookies: CookieEntry[],
  guestGroups: GuestAccountGroup[],
  cookieAccountInfos: Record<string, AccountInfoData>,
): PoolCapacitySummary {
  let totalBytes = 0
  let usedBytes = 0
  let warningCount = 0
  let activeAccountCount = 0

  const mainOnline = mainCookies.filter(isSlotActive).length
  const mainIndices = mainCookies.map((_, i) => i)
  const mainInfo = resolveAccountInfoForIndices("main_cookies", mainIndices, cookieAccountInfos, mainCookies)
  if (mainOnline > 0) {
    activeAccountCount += 1
    if (mainInfo && mainInfo.total_size > 0) {
      totalBytes += mainInfo.total_size
      usedBytes += mainInfo.used_size
      if ((mainInfo.used_size / mainInfo.total_size) * 100 >= 85) warningCount += 1
    }
  }

  let guestOnlineSlots = 0
  let guestTotalSlots = 0
  let publicPoolCount = 0
  const boundUserIDs = new Set<string>()
  const guestEntriesByIndex: CookieEntry[] = []
  for (const group of guestGroups) {
    for (const slot of group.slots) {
      guestEntriesByIndex[slot.index] = slot.entry
    }
  }

  for (const group of guestGroups) {
    guestTotalSlots += group.slots.length
    const online = group.slots.filter(s => isSlotActive(s.entry)).length
    guestOnlineSlots += online

    const primary = group.slots[0]?.entry
    if (primary) {
      getBoundEmbyUsers(primary).forEach(u => boundUserIDs.add(u.id))
    }

    if (online > 0) {
      activeAccountCount += 1
      if (group.slots.some(s => Boolean(s.entry.load_balance_enabled))) {
        publicPoolCount += 1
      }
      const info = resolveAccountInfoForIndices("guest_cookies", group.indices, cookieAccountInfos, guestEntriesByIndex)
      if (info && info.total_size > 0) {
        totalBytes += info.total_size
        usedBytes += info.used_size
        if ((info.used_size / info.total_size) * 100 >= 85) warningCount += 1
      }
    }
  }

  const freeBytes = Math.max(totalBytes - usedBytes, 0)
  const percent = totalBytes > 0 ? Math.min((usedBytes / totalBytes) * 100, 100) : 0

  return {
    totalBytes,
    usedBytes,
    freeBytes,
    percent,
    warningCount,
    activeAccountCount,
    onlineSlotCount: mainOnline + guestOnlineSlots,
    totalSlotCount: mainCookies.length + guestTotalSlots,
    publicPoolCount,
    boundEmbyUserCount: boundUserIDs.size,
  }
}

export function removeCookieIndexedState<T>(state: Record<string, T>, type: CookieType, removedIndex: number): Record<string, T> {
  const next: Record<string, T> = {}
  const prefix = `${type}:`

  Object.entries(state).forEach(([key, value]) => {
    if (!key.startsWith(prefix)) {
      next[key] = value
      return
    }

    const index = Number(key.slice(prefix.length))
    if (!Number.isInteger(index)) {
      next[key] = value
      return
    }
    if (index < removedIndex) {
      next[key] = value
    } else if (index > removedIndex) {
      next[getCookieInfoKey(type, index - 1)] = value
    }
  })

  return next
}

/** 该 Emby 用户是否已绑定在其它访客账号（排除同账号的多条 Cookie）上 */
export function isEmbyUserBoundElsewhere(
  guestCookies: CookieEntry[],
  embyUserID: string,
  excludedIndices: number | number[],
) {
  const excluded = new Set(Array.isArray(excludedIndices) ? excludedIndices : [excludedIndices])
  return guestCookies.some((entry, index) => (
    !excluded.has(index) && getBoundEmbyUsers(entry).some(user => user.id === embyUserID)
  ))
}
