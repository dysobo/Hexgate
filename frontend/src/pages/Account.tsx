import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import { ChevronDown, Loader2, LogIn, PlugZap, Plus, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { TooltipProvider } from "@/components/ui/tooltip"
import { useToast } from "@/lib/toast"
import { apiFetch } from "@/lib/utils"
import {
  formatSize,
  type ConfigData,
  type ConfigValue,
  type CookieEntry,
  type PluginInstance,
  getErrorMessage,
  isStoragePluginInstance,
  mergeDefaults,
  updateConfigByPath,
} from "@/lib/config"
import { SegmentedControl } from "@/components/ui/segmented-control"
import type { AccountInfoData } from "@/features/account/types"
import { useAutoSave } from "@/lib/autoSave"
import { AutoSaveStatus } from "@/components/AutoSaveStatus"
import {
  defaultConfigLocal,
  defaultCookieEntry,
  loadAccountInfoCache,
  sanitizeConfig,
  saveAccountInfoCache,
} from "@/features/account/accountUtils"
import type { CookieTarget, CookieType, EmbyUserAccount, SignInResult } from "./account/types"
import {
  extract115UserID,
  formatScannedCookieName,
  getBoundEmbyUsers,
  getCookieInfoKey,
  getCookieLabel,
  getCookieStableInfoKey,
  groupGuestCookieEntries,
  inferCookieAppLabel,
  isSlotActive,
  normalizeCookieBindings,
  removeCookieIndexedState,
  resolveAccountInfoForIndices,
  resolveEmbyUserName,
  summarize115PoolCapacity,
  type GuestAccountGroup,
} from "./account/cookieUtils"
import { formatSignInText } from "./account/format"
import MainAccountCard from "./account/MainAccountCard"
import GuestAccountCard from "./account/GuestAccountCard"
import QrScanModal, { type QrScanModalHandle } from "./account/QrScanModal"
import CredentialsDialog, { type CredentialsDialogHandle } from "./account/CredentialsDialog"
import StoragePoolSection, { type StoragePoolMeta, type StoragePoolSectionHandle } from "./account/StoragePoolSection"

type GuestFilter = "all" | "pool" | "personal" | "issue"

export default function AccountPage({ embedded = false }: { embedded?: boolean } = {}) {
  const [config, setConfig] = useState<ConfigData>(defaultConfigLocal)
  const { toast } = useToast()
  const [loaded, setLoaded] = useState(false)
  const qrScanRef = useRef<QrScanModalHandle>(null)
  const credentialsRef = useRef<CredentialsDialogHandle>(null)
  const storagePoolRef = useRef<StoragePoolSectionHandle>(null)
  const addPluginMenuRef = useRef<HTMLDivElement>(null)

  const [cookieAccountInfos, setCookieAccountInfos] = useState<Record<string, AccountInfoData>>(loadAccountInfoCache)
  const [loadingCookieInfo, setLoadingCookieInfo] = useState<Record<string, boolean>>({})
  const [refreshingAll, setRefreshingAll] = useState(false)
  const [signingInAll, setSigningInAll] = useState(false)
  const [signInResult, setSignInResult] = useState<SignInResult | null>(null)
  const [embyUsers, setEmbyUsers] = useState<EmbyUserAccount[]>([])
  const [activePoolTab, setActivePoolTab] = useState<"115" | "storages">("115")
  const [guestFilter, setGuestFilter] = useState<GuestFilter>("all")
  const [addPluginMenuOpen, setAddPluginMenuOpen] = useState(false)
  const [storageMeta, setStorageMeta] = useState<StoragePoolMeta>({
    availablePlugins: [],
    runningDrivers: 0,
    totalDrivers: 0,
    connectedCount: 0,
    loadingPlugins: true,
    testingAll: false,
  })

  const showMsg = useCallback((type: "success" | "error", text: string) => {
    toast({ text, variant: type })
  }, [toast])

  const loadEmbyUsers = useCallback(() => {
    apiFetch("/api/users/emby").then(r => r.json()).then(data => {
      setEmbyUsers(data.data || [])
    }).catch(() => undefined)
  }, [])

  useEffect(() => {
    let active = true
    apiFetch("/api/config")
      .then(async r => {
        const data = await r.json().catch(() => ({}))
        if (!r.ok || !data?.data) throw new Error(data?.error || "加载存储池配置失败")
        return data
      })
      .then(data => {
        if (!active) return
        const merged = mergeDefaults(data.data)
        setConfig(merged)
        const cached = loadAccountInfoCache()
        const visible: Record<string, AccountInfoData> = {}
        ;(["main_cookies", "guest_cookies"] as CookieType[]).forEach(type => {
          merged.cookies[type].forEach((entry, index) => {
            if (!entry.cookie?.trim()) return
            const stableKey = getCookieStableInfoKey(entry.cookie, type, index)
            const legacyKey = getCookieInfoKey(type, index)
            const info = cached[stableKey] || cached[legacyKey]
            if (stableKey && info) {
              visible[stableKey] = info
            }
          })
        })
        saveAccountInfoCache(visible)
        setCookieAccountInfos(visible)
        setLoaded(true)
      })
      .catch(err => {
        if (active) showMsg("error", getErrorMessage(err, "加载存储池配置失败"))
      })
    loadEmbyUsers()
    return () => { active = false }
  }, [loadEmbyUsers, showMsg])

  useEffect(() => {
    if (!addPluginMenuOpen) return
    const handleOutside = (e: MouseEvent) => {
      if (addPluginMenuRef.current && !addPluginMenuRef.current.contains(e.target as Node)) {
        setAddPluginMenuOpen(false)
      }
    }
    document.addEventListener("mousedown", handleOutside)
    return () => document.removeEventListener("mousedown", handleOutside)
  }, [addPluginMenuOpen])

  const persistConfig = async (nextConfig: ConfigData) => {
    const res = await apiFetch("/api/config", {
      method: "PUT",
      body: JSON.stringify({ data: sanitizeConfig(nextConfig) }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error)
    if (data.reload_error) showMsg("error", `配置已保存，但热加载失败: ${data.reload_error}`)
  }

  const autoSaveStatus = useAutoSave(config, persistConfig, {
    enabled: loaded,
    onError: err => showMsg("error", getErrorMessage(err)),
  })

  const fetchCookieAccountInfo = useCallback(async (
    type: CookieType,
    index: number,
    force = false,
    overrideCookie?: string,
    overrideEntry?: CookieEntry,
  ): Promise<AccountInfoData | null> => {
    const entry = overrideEntry || config.cookies[type][index]
    const cookie = overrideCookie || entry?.cookie || ""
    const loadingKey = getCookieInfoKey(type, index)
    const stableKey = getCookieStableInfoKey(cookie, type, index)
    if (!entry || !entry.enabled || !cookie) return null
    if (!force && stableKey && cookieAccountInfos[stableKey]) return cookieAccountInfos[stableKey]

    setLoadingCookieInfo(prev => ({ ...prev, [loadingKey]: true }))
    try {
      const res = await apiFetch("/api/115/cookie/account/info", {
        method: "POST",
        body: JSON.stringify({
          account_name: getCookieLabel(type, index, entry),
          cookie,
        }),
      })
      const data = await res.json()
      if (res.ok && !data.error) {
        const authoritativeUID = data.user_id !== undefined && data.user_id !== null && String(data.user_id).trim() !== ""
          ? String(data.user_id).trim()
          : ""
        const targetKey = authoritativeUID ? `uid:${authoritativeUID}` : stableKey
        setCookieAccountInfos(prev => {
          const next = { ...prev }
          if (targetKey) next[targetKey] = data
          if (stableKey && stableKey !== targetKey) next[stableKey] = data
          delete next[loadingKey]
          saveAccountInfoCache(next)
          return next
        })
        return data
      } else {
        showMsg("error", `获取 ${getCookieLabel(type, index, entry)} 账号信息失败: ${data.error || "未知错误"}`)
      }
    } catch (err: unknown) {
      showMsg("error", `获取账号信息失败: ${getErrorMessage(err, "网络错误")}`)
    } finally {
      setLoadingCookieInfo(prev => ({ ...prev, [loadingKey]: false }))
    }
    return null
  }, [config.cookies, cookieAccountInfos, showMsg])

  const guestGroups = useMemo(
    () => groupGuestCookieEntries(config.cookies.guest_cookies),
    [config.cookies.guest_cookies],
  )

  const poolSummary = useMemo(
    () => summarize115PoolCapacity(config.cookies.main_cookies, guestGroups, cookieAccountInfos),
    [config.cookies.main_cookies, guestGroups, cookieAccountInfos],
  )

  const refreshAll115Accounts = useCallback(async () => {
    const targets: Array<{ type: CookieType; index: number }> = []
    const seenMainUIDs = new Set<string>()
    config.cookies.main_cookies.forEach((entry, idx) => {
      if (!isSlotActive(entry)) return
      const uid = extract115UserID(entry.cookie) || `slot:${idx}`
      if (seenMainUIDs.has(uid)) return
      seenMainUIDs.add(uid)
      targets.push({ type: "main_cookies", index: idx })
    })
    for (const group of guestGroups) {
      const activeSlot = group.slots.find(s => isSlotActive(s.entry))
      if (activeSlot) targets.push({ type: "guest_cookies", index: activeSlot.index })
    }
    if (targets.length === 0) {
      showMsg("error", "暂无已启用的 115 Cookie 可刷新")
      return
    }
    setRefreshingAll(true)
    try {
      await Promise.all(targets.map(t => fetchCookieAccountInfo(t.type, t.index, true)))
      showMsg("success", `已刷新 ${targets.length} 个独立 115 账号容量`)
    } finally {
      setRefreshingAll(false)
    }
  }, [config.cookies.main_cookies, guestGroups, fetchCookieAccountInfo, showMsg])

  const handleSignInAll = useCallback(async () => {
    setSigningInAll(true)
    try {
      const res = await apiFetch("/api/115/signin", {
        method: "POST",
        body: JSON.stringify({}),
      })
      const data = await res.json()
      const nextResult: SignInResult = {
        success: Boolean(data.success),
        points: data.total_points ?? data.points ?? 0,
        msg: data.msg || data.error || "签到失败",
        results: data.results,
      }
      setSignInResult(nextResult)
      showMsg(nextResult.success ? "success" : "error", formatSignInText(nextResult.msg, nextResult.points))
    } catch {
      const failResult: SignInResult = { success: false, points: 0, msg: "签到请求失败" }
      setSignInResult(failResult)
      showMsg("error", "签到请求失败")
    } finally {
      setSigningInAll(false)
    }
  }, [showMsg])

  const openQrReplace = useCallback((type: CookieType, index: number, usedApps?: string[], title?: string) => {
    qrScanRef.current?.open({ type, index, usedApps, title })
  }, [])

  const openQrAppend = useCallback((type: CookieType, usedApps?: string[], title?: string, templateEntry?: CookieEntry) => {
    qrScanRef.current?.open({ type, index: null, usedApps, title, templateEntry })
  }, [])

  const openCredentials = useCallback((type: CookieType, index: number, expandedIndex?: number) => {
    credentialsRef.current?.open({ type, index, expandedIndex })
    const list = config.cookies[type]
    const activeIdx = type === "main_cookies"
      ? list.findIndex(isSlotActive)
      : index
    if (activeIdx >= 0) {
      void fetchCookieAccountInfo(type, activeIdx, false)
    }
  }, [config.cookies, fetchCookieAccountInfo])

  const handleCookieReady = async (target: CookieTarget, cookie: string, appName: string, accountName?: string) => {
    const { type, templateEntry } = target
    const isAppend = target.index === null
    const targetIndex = isAppend ? config.cookies[type].length : target.index!
    const baseEntry: CookieEntry = isAppend
      ? {
          ...defaultCookieEntry,
          ...(templateEntry
            ? {
                load_balance_enabled: templateEntry.load_balance_enabled,
                owner_emby_user_id: templateEntry.owner_emby_user_id,
                owner_emby_user_name: templateEntry.owner_emby_user_name,
                personal_transfer_enabled: templateEntry.personal_transfer_enabled,
                bound_emby_users: structuredClone(templateEntry.bound_emby_users ?? []),
                guest_cleanup_enabled: templateEntry.guest_cleanup_enabled,
                guest_cleanup_low: templateEntry.guest_cleanup_low,
                guest_cleanup_high: templateEntry.guest_cleanup_high,
              }
            : {}),
        }
      : (config.cookies[type][targetIndex] || defaultCookieEntry)

    const provisionalEntry: CookieEntry = {
      ...baseEntry,
      enabled: true,
      cookie,
      name: formatScannedCookieName(accountName, appName) || appName,
    }

    const oldStableKey = getCookieStableInfoKey(config.cookies[type][targetIndex]?.cookie, type, targetIndex)
    const newStableKey = getCookieStableInfoKey(cookie, type, targetIndex)
    const legacyKey = getCookieInfoKey(type, targetIndex)
    setCookieAccountInfos(prev => {
      const next = { ...prev }
      if (oldStableKey && oldStableKey !== newStableKey) delete next[oldStableKey]
      if (newStableKey) delete next[newStableKey]
      delete next[legacyKey]
      saveAccountInfoCache(next)
      return next
    })

    const info = await fetchCookieAccountInfo(type, targetIndex, true, cookie, provisionalEntry)
    const scannedName = formatScannedCookieName(info?.user_name || accountName, appName) || provisionalEntry.name

    setConfig(prev => {
      const next = structuredClone(prev)
      if (isAppend) {
        next.cookies[type].push({
          ...provisionalEntry,
          name: scannedName,
        })
      } else {
        if (targetIndex < 0 || targetIndex >= next.cookies[type].length) return prev
        next.cookies[type][targetIndex].cookie = cookie
        next.cookies[type][targetIndex].enabled = true
        next.cookies[type][targetIndex].name = scannedName
      }
      return next
    })
    showMsg("success", isAppend ? `已新增「${appName}」Cookie，已加入自动保存队列` : "Cookie 扫码登录成功，已加入自动保存队列")
  }

  const updateConfig = useCallback((path: string[], value: ConfigValue) => {
    setConfig(prev => updateConfigByPath(prev, path, value))
  }, [])

  const addCookie = useCallback((type: CookieType, templateEntry?: CookieEntry): number => {
    const newIndex = config.cookies[type].length
    setConfig(prev => {
      const next = structuredClone(prev)
      const created: CookieEntry = {
        ...defaultCookieEntry,
        ...(templateEntry
          ? {
              load_balance_enabled: templateEntry.load_balance_enabled,
              owner_emby_user_id: templateEntry.owner_emby_user_id,
              owner_emby_user_name: templateEntry.owner_emby_user_name,
              personal_transfer_enabled: templateEntry.personal_transfer_enabled,
              bound_emby_users: structuredClone(templateEntry.bound_emby_users ?? []),
              guest_cleanup_enabled: templateEntry.guest_cleanup_enabled,
              guest_cleanup_low: templateEntry.guest_cleanup_low,
              guest_cleanup_high: templateEntry.guest_cleanup_high,
            }
          : {}),
      }
      next.cookies[type] = [...next.cookies[type], created]
      return next
    })
    return newIndex
  }, [config.cookies])

  const clearCookieInfo = useCallback((type: CookieType, index?: number) => {
    setCookieAccountInfos(prev => {
      const next = { ...prev }
      if (index === undefined) {
        config.cookies[type].forEach((entry, idx) => {
          const sk = getCookieStableInfoKey(entry.cookie, type, idx)
          if (sk) delete next[sk]
          delete next[getCookieInfoKey(type, idx)]
        })
      } else {
        const targetEntry = config.cookies[type][index]
        const sk = getCookieStableInfoKey(targetEntry?.cookie, type, index)
        const sharedByOthers = Boolean(sk) && (["main_cookies", "guest_cookies"] as CookieType[]).some(t =>
          config.cookies[t].some((e, i) => !(t === type && i === index) && getCookieStableInfoKey(e.cookie, t, i) === sk),
        )
        if (sk && !sharedByOthers) delete next[sk]
        delete next[getCookieInfoKey(type, index)]
      }
      saveAccountInfoCache(next)
      return next
    })
  }, [config.cookies])

  const removeCookie = useCallback((type: CookieType, index: number) => {
    const removedEntry = config.cookies[type][index]
    const removedStableKey = getCookieStableInfoKey(removedEntry?.cookie, type, index)
    const stillReferenced = Boolean(removedStableKey) && (["main_cookies", "guest_cookies"] as CookieType[]).some(t =>
      config.cookies[t].some((e, i) => !(t === type && i === index) && getCookieStableInfoKey(e.cookie, t, i) === removedStableKey),
    )
    setConfig(prev => {
      const next = structuredClone(prev)
      next.cookies[type] = next.cookies[type].filter((_, i) => i !== index)
      return next
    })
    setCookieAccountInfos(prev => {
      const next = removeCookieIndexedState(prev, type, index)
      if (removedStableKey && !stillReferenced) {
        delete next[removedStableKey]
      }
      saveAccountInfoCache(next)
      return next
    })
    setLoadingCookieInfo(prev => removeCookieIndexedState(prev, type, index))
    credentialsRef.current?.onCookieRemoved(type, index)
  }, [config.cookies])

  const removeGuestGroup = useCallback((indices: number[]) => {
    const sortedDesc = [...indices].sort((a, b) => b - a)
    const removedSet = new Set(indices)
    const candidateKeys = new Set(
      indices.map(idx => getCookieStableInfoKey(config.cookies.guest_cookies[idx]?.cookie, "guest_cookies", idx)).filter(Boolean),
    )
    const remainingKeys = new Set<string>()
    config.cookies.main_cookies.forEach((e, i) => {
      const k = getCookieStableInfoKey(e.cookie, "main_cookies", i)
      if (k) remainingKeys.add(k)
    })
    config.cookies.guest_cookies.forEach((e, i) => {
      if (removedSet.has(i)) return
      const k = getCookieStableInfoKey(e.cookie, "guest_cookies", i)
      if (k) remainingKeys.add(k)
    })
    setConfig(prev => {
      const next = structuredClone(prev)
      next.cookies.guest_cookies = next.cookies.guest_cookies.filter((_, i) => !removedSet.has(i))
      return next
    })
    setCookieAccountInfos(prev => {
      let next = prev
      for (const idx of sortedDesc) {
        next = removeCookieIndexedState(next, "guest_cookies", idx)
      }
      candidateKeys.forEach(k => {
        if (!remainingKeys.has(k)) delete next[k]
      })
      saveAccountInfoCache(next)
      return next
    })
    setLoadingCookieInfo(prev => {
      let next = prev
      for (const idx of sortedDesc) {
        next = removeCookieIndexedState(next, "guest_cookies", idx)
      }
      return next
    })
    for (const idx of sortedDesc) {
      credentialsRef.current?.onCookieRemoved("guest_cookies", idx)
    }
  }, [config.cookies])

  const updateCookie = useCallback(<K extends keyof CookieEntry,>(type: CookieType, index: number, field: K, value: CookieEntry[K]) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      if (!next.cookies[type][index]) return prev
      next.cookies[type][index][field] = value
      return next
    })
    if (field === "cookie") clearCookieInfo(type, index)
  }, [clearCookieInfo])

  const renameGuestGroup = useCallback((indices: number[], name: string) => {
    const primaryIdx = indices[0]
    if (primaryIdx === undefined) return
    updateCookie("guest_cookies", primaryIdx, "name", name)
  }, [updateCookie])

  const toggleGuestGroupPool = useCallback((indices: number[], enabled: boolean) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      indices.forEach(idx => {
        if (next.cookies.guest_cookies[idx]) {
          next.cookies.guest_cookies[idx].load_balance_enabled = enabled
        }
      })
      return next
    })
  }, [])

  const toggleGuestGroupCleanup = useCallback((indices: number[], enabled: boolean) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      indices.forEach(idx => {
        if (next.cookies.guest_cookies[idx]) {
          next.cookies.guest_cookies[idx].guest_cleanup_enabled = enabled
        }
      })
      return next
    })
  }, [])

  const updateGuestGroupCleanupLow = useCallback((indices: number[], value: number) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      const primary = next.cookies.guest_cookies[indices[0]]
      const high = primary?.guest_cleanup_high ?? 90
      const clamped = Math.min(value, high - 5)
      indices.forEach(idx => {
        if (next.cookies.guest_cookies[idx]) {
          next.cookies.guest_cookies[idx].guest_cleanup_low = clamped
        }
      })
      return next
    })
  }, [])

  const updateGuestGroupCleanupHigh = useCallback((indices: number[], value: number) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      const primary = next.cookies.guest_cookies[indices[0]]
      const low = primary?.guest_cleanup_low ?? 70
      const clamped = Math.max(value, low + 5)
      indices.forEach(idx => {
        if (next.cookies.guest_cookies[idx]) {
          next.cookies.guest_cookies[idx].guest_cleanup_high = clamped
        }
      })
      return next
    })
  }, [])

  const addEmbyUserBinding = useCallback((indices: number[], embyUserID: string) => {
    const user = embyUsers.find(item => item.emby_user_id === embyUserID)
    if (!user) return
    const targetSet = new Set(indices)
    setConfig(prev => {
      const next = structuredClone(prev)
      next.cookies.guest_cookies.forEach((entry, index) => {
        entry.bound_emby_users = getBoundEmbyUsers(entry).filter(bound => bound.id !== embyUserID)
        normalizeCookieBindings(entry)
        if (targetSet.has(index)) {
          entry.bound_emby_users = [
            ...getBoundEmbyUsers(entry),
            { id: user.emby_user_id, name: resolveEmbyUserName(embyUsers, user.emby_user_id, user.display_name, user.emby_user_name) },
          ]
          normalizeCookieBindings(entry)
        }
      })
      return next
    })
  }, [embyUsers])

  const removeEmbyUserBinding = useCallback((indices: number[], embyUserID: string) => {
    setConfig(prev => {
      const next = structuredClone(prev)
      indices.forEach(idx => {
        const entry = next.cookies.guest_cookies[idx]
        if (!entry) return
        entry.bound_emby_users = getBoundEmbyUsers(entry).filter(user => user.id !== embyUserID)
        normalizeCookieBindings(entry)
      })
      return next
    })
  }, [])

  const updatePluginInstances = useCallback((nextStorageInstances: PluginInstance[]) => {
    setConfig(prev => {
      const preservedOther = (prev.plugins?.instances ?? []).filter(inst => !isStoragePluginInstance(inst))
      const merged = [...preservedOther, ...nextStorageInstances]
      return {
        ...prev,
        plugins: {
          ...prev.plugins,
          instances: merged,
        },
      }
    })
  }, [])

  const storagePluginInstances = useMemo(
    () => (config.plugins?.instances ?? []).filter(isStoragePluginInstance),
    [config.plugins?.instances],
  )

  const pluginCount = useMemo(() => {
    return storagePluginInstances.filter(inst => {
      if (!inst.enabled || !inst.name.trim()) return false
      if (inst.type === "webdav" || inst.type === "openlist") return Boolean(inst.base_url?.trim())
      return true
    }).length
  }, [storagePluginInstances])

  const mainUsedApps = useMemo(
    () => config.cookies.main_cookies.map(c => inferCookieAppLabel(c.name, c.cookie)).filter(Boolean),
    [config.cookies.main_cookies],
  )

  const mainInfo = useMemo(
    () => resolveAccountInfoForIndices(
      "main_cookies",
      config.cookies.main_cookies.map((_, i) => i),
      cookieAccountInfos,
      config.cookies.main_cookies,
    ),
    [config.cookies.main_cookies, cookieAccountInfos],
  )

  const mainLoading = useMemo(
    () => config.cookies.main_cookies.some((_, i) => Boolean(loadingCookieInfo[getCookieInfoKey("main_cookies", i)])),
    [config.cookies.main_cookies, loadingCookieInfo],
  )

  const isGuestGroupIssue = useCallback((group: GuestAccountGroup) => {
    const active = group.slots.some(s => isSlotActive(s.entry))
    if (!active) return true
    if (group.slots.some(s => !s.entry.enabled || !s.entry.cookie?.trim())) return true
    const info = resolveAccountInfoForIndices("guest_cookies", group.indices, cookieAccountInfos, config.cookies.guest_cookies)
    if (info && info.total_size > 0 && (info.used_size / info.total_size) * 100 >= 85) return true
    return false
  }, [config.cookies.guest_cookies, cookieAccountInfos])

  const guestIssueCount = useMemo(
    () => guestGroups.filter(isGuestGroupIssue).length,
    [guestGroups, isGuestGroupIssue],
  )

  const filteredGuestGroups = useMemo(() => {
    return guestGroups
      .map((group, idx) => ({ group, displayOrder: idx + 1 }))
      .filter(({ group }) => {
        if (guestFilter === "pool") return group.slots.some(s => Boolean(s.entry.load_balance_enabled))
        if (guestFilter === "personal") return getBoundEmbyUsers(group.slots[0].entry).length > 0
        if (guestFilter === "issue") return isGuestGroupIssue(group)
        return true
      })
  }, [guestGroups, guestFilter, isGuestGroupIssue])

  if (!loaded) {
    return (
      <div className="animate-pulse space-y-4">
        <div className="h-7 w-44 rounded-lg bg-muted" />
        <div className="h-[360px] rounded-2xl border border-border bg-card" />
      </div>
    )
  }

  const mainOnlineCount = config.cookies.main_cookies.filter(isSlotActive).length
  const barTone = poolSummary.percent >= 88
    ? "bg-destructive"
    : poolSummary.percent >= 72
      ? "bg-warning"
      : "bg-gradient-to-r from-primary to-teal-500"

  const handleMainAddAndScan = () => {
    const emptyIdx = config.cookies.main_cookies.findIndex(c => !c.cookie?.trim())
    if (emptyIdx >= 0) {
      openQrReplace("main_cookies", emptyIdx, mainUsedApps, "为管理员主账号扫码添加 Cookie")
    } else {
      openQrAppend("main_cookies", mainUsedApps, "为管理员主账号新增终端 Cookie")
    }
  }

  const handleGuestAppendScan = (group: GuestAccountGroup) => {
    const primary = group.slots[0]?.entry
    const usedApps = group.slots.map(s => inferCookieAppLabel(s.entry.name, s.entry.cookie)).filter(Boolean)
    const label = primary?.name?.trim() || "访客小号"
    openQrAppend("guest_cookies", usedApps, `为「${label}」新增终端 Cookie`, primary)
  }

  return (
    <TooltipProvider>
      <div className="space-y-4">
        {/* Page Header (Standalone only) */}
        {!embedded && (
          <div className="flex flex-wrap items-end justify-between gap-3">
            <div className="flex flex-wrap items-baseline gap-2.5">
              <h1 className="text-xl font-bold tracking-[-0.02em] text-foreground">存储池管理</h1>
              <p className="text-[12.5px] text-muted-foreground">
                统一管理 115 主驱/多端号池与通用网盘插件（WebDAV / OpenList / 动态驱动）
              </p>
            </div>
            <AutoSaveStatus status={autoSaveStatus} />
          </div>
        )}

        {/* Unified Single Compact Toolbar */}
        <section className="flex flex-wrap items-center justify-between gap-2.5 rounded-2xl border border-border/80 bg-card px-3 py-2 shadow-xs">
          <div className="flex flex-wrap items-center gap-2.5">
            <SegmentedControl
              value={activePoolTab}
              options={[
                { value: "115", label: `115 网盘号池 (${poolSummary.activeAccountCount})` },
                { value: "storages", label: `网盘插件中心 (${pluginCount})` },
              ]}
              onChange={v => {
                setActivePoolTab(v as "115" | "storages")
                setAddPluginMenuOpen(false)
              }}
            />

            <div className="hidden items-center gap-1.5 pl-1 text-xs text-muted-foreground tabular-nums sm:flex">
              {activePoolTab === "115" ? (
                <>
                  <span>主号 <strong className="font-semibold text-foreground">{mainOnlineCount}/{config.cookies.main_cookies.length}</strong> Cookie</span>
                  <span>·</span>
                  <span>独立小号 <strong className="font-semibold text-foreground">{guestGroups.length}</strong></span>
                  <span>·</span>
                  <span>轮询槽位 <strong className="font-semibold text-foreground">{poolSummary.onlineSlotCount}/{poolSummary.totalSlotCount}</strong></span>
                </>
              ) : (
                <>
                  <span>在线驱动 <strong className="font-semibold text-foreground">{storageMeta.runningDrivers}/{storageMeta.totalDrivers}</strong></span>
                  <span>·</span>
                  <span>启用实例 <strong className="font-semibold text-foreground">{pluginCount}</strong></span>
                  <span>·</span>
                  <span>已测通 <strong className="font-semibold text-foreground">{storageMeta.connectedCount}</strong></span>
                </>
              )}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            {embedded && <AutoSaveStatus status={autoSaveStatus} />}
            {activePoolTab === "115" ? (
              <>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={refreshingAll}
                  onClick={() => void refreshAll115Accounts()}
                  className="h-7 bg-background/60 px-2.5 text-[11.5px]"
                >
                  {refreshingAll ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <RefreshCw className="h-3.5 w-3.5" />}
                  刷新容量
                </Button>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={signingInAll}
                  onClick={() => void handleSignInAll()}
                  className="h-7 bg-background/60 px-2.5 text-[11.5px]"
                >
                  {signingInAll ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <LogIn className="h-3.5 w-3.5" />}
                  一键全签到
                </Button>
                <Button
                  size="xs"
                  onClick={() => {
                    addCookie("guest_cookies")
                    setGuestFilter("all")
                    showMsg("success", "已添加新访客小号，可直接扫码或粘贴 Cookie")
                  }}
                  className="h-7 px-2.5 text-[11.5px]"
                >
                  <Plus className="h-3.5 w-3.5" />
                  添加小号
                </Button>
              </>
            ) : (
              <>
                <Button
                  variant="outline"
                  size="xs"
                  disabled={storageMeta.testingAll || storagePluginInstances.length === 0}
                  onClick={() => void storagePoolRef.current?.testAll()}
                  className="h-7 bg-background/60 px-2.5 text-[11.5px]"
                >
                  {storageMeta.testingAll ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <PlugZap className="h-3.5 w-3.5" />}
                  全部测试连接
                </Button>
                <div ref={addPluginMenuRef} className="relative">
                  <Button
                    size="xs"
                    disabled={storageMeta.availablePlugins.length === 0}
                    onClick={() => setAddPluginMenuOpen(prev => !prev)}
                    className="h-7 px-2.5 text-[11.5px]"
                  >
                    <Plus className="h-3.5 w-3.5" />
                    添加存储实例
                    <ChevronDown className="h-3 w-3 opacity-80" />
                  </Button>
                  {addPluginMenuOpen && (
                    <div className="absolute left-0 sm:left-auto sm:right-0 top-8 z-30 w-56 max-w-[calc(100vw-2rem)] rounded-xl border border-border bg-card p-1.5 shadow-xl">
                      <div className="px-2 py-1 text-[10.5px] font-semibold text-muted-foreground">选择已加载网盘驱动</div>
                      {storageMeta.availablePlugins.map(plug => (
                        <button
                          key={plug.id}
                          type="button"
                          onClick={() => {
                            storagePoolRef.current?.addInstance(plug.id)
                            setAddPluginMenuOpen(false)
                          }}
                          className="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-primary/10"
                        >
                          <div className="min-w-0">
                            <div className="truncate text-xs font-semibold text-foreground">{plug.display_name || plug.id}</div>
                            <div className="text-[10px] text-muted-foreground">v{plug.version}</div>
                          </div>
                          <span className="shrink-0 text-[11px] font-semibold text-primary">＋ 添加</span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              </>
            )}
          </div>
        </section>

        {/* Tab Workspaces */}
        {activePoolTab === "115" ? (
          <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-[minmax(0,1fr)_292px]">
            {/* Left Main Pool Column */}
            <div className="min-w-0 space-y-5">
              {/* Main Account Unified Card */}
              <section className="space-y-2">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="text-[13.5px] font-bold text-foreground">管理员主账号</h3>
                  <span className="text-[11.5px] text-muted-foreground">
                    单主号支持绑定多终端 Cookie 轮询，提升 QPS 并发并自动容灾
                  </span>
                </div>
                {config.cookies.main_cookies.length > 0 ? (
                  <MainAccountCard
                    mainCookies={config.cookies.main_cookies}
                    info={mainInfo}
                    loading={mainLoading}
                    onRenamePrimary={name => updateCookie("main_cookies", 0, "name", name)}
                    onRefreshInfo={() => {
                      const idx = config.cookies.main_cookies.findIndex(isSlotActive)
                      void fetchCookieAccountInfo("main_cookies", idx >= 0 ? idx : 0, true)
                    }}
                    onAddAndScan={handleMainAddAndScan}
                    onOpenCredentials={slotIdx => openCredentials("main_cookies", 0, slotIdx ?? 0)}
                  />
                ) : (
                  <div className="space-y-2 rounded-2xl border border-dashed border-border bg-card/60 p-6 text-center">
                    <p className="text-xs text-muted-foreground">尚未配置管理员 115 Cookie</p>
                    <Button variant="outline" size="xs" onClick={() => addCookie("main_cookies")}>
                      <Plus className="h-3.5 w-3.5" />
                      添加主账号 Cookie
                    </Button>
                  </div>
                )}
              </section>

              {/* Guest Pool 2-Column Grid */}
              <section className="space-y-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <h3 className="text-[13.5px] font-bold text-foreground">访客转存号池</h3>
                    <div className="flex flex-wrap items-center gap-1">
                      <button
                        type="button"
                        onClick={() => setGuestFilter("all")}
                        className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                          guestFilter === "all"
                            ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                            : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                        }`}
                      >
                        全部 ({guestGroups.length})
                      </button>
                      <button
                        type="button"
                        onClick={() => setGuestFilter("pool")}
                        className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                          guestFilter === "pool"
                            ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                            : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                        }`}
                      >
                        公共池 ({guestGroups.filter(g => g.slots.some(s => Boolean(s.entry.load_balance_enabled))).length})
                      </button>
                      <button
                        type="button"
                        onClick={() => setGuestFilter("personal")}
                        className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                          guestFilter === "personal"
                            ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                            : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                        }`}
                      >
                        个人专属 ({guestGroups.filter(g => getBoundEmbyUsers(g.slots[0].entry).length > 0).length})
                      </button>
                      {guestIssueCount > 0 && (
                        <button
                          type="button"
                          onClick={() => setGuestFilter("issue")}
                          className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                            guestFilter === "issue"
                              ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                              : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                          }`}
                        >
                          待处理 ({guestIssueCount})
                        </button>
                      )}
                    </div>
                  </div>
                </div>

                {guestGroups.length === 0 ? (
                  <div className="space-y-2 rounded-2xl border border-dashed border-border bg-card/60 px-4 py-8 text-center">
                    <p className="text-xs text-muted-foreground">暂未配置访客转存小号</p>
                    <Button variant="outline" size="xs" onClick={() => addCookie("guest_cookies")}>
                      <Plus className="h-3.5 w-3.5" />
                      添加首个访客小号
                    </Button>
                  </div>
                ) : filteredGuestGroups.length === 0 ? (
                  <div className="rounded-2xl border border-border/80 bg-card px-4 py-8 text-center text-xs text-muted-foreground">
                    当前筛选下没有访客账号
                  </div>
                ) : (
                  <div className="grid grid-cols-1 gap-2.5 md:grid-cols-2">
                    {filteredGuestGroups.map(({ group, displayOrder }) => {
                      const info = resolveAccountInfoForIndices("guest_cookies", group.indices, cookieAccountInfos, config.cookies.guest_cookies)
                      const loading = group.indices.some(idx => Boolean(loadingCookieInfo[getCookieInfoKey("guest_cookies", idx)]))
                      return (
                        <GuestAccountCard
                          key={group.key}
                          group={group}
                          displayOrder={displayOrder}
                          guestCookies={config.cookies.guest_cookies}
                          embyUsers={embyUsers}
                          info={info}
                          loading={loading}
                          onRenameGroup={renameGuestGroup}
                          onTogglePool={toggleGuestGroupPool}
                          onRefreshInfo={idx => void fetchCookieAccountInfo("guest_cookies", idx, true)}
                          onQrScanReplace={idx => openQrReplace("guest_cookies", idx, [], "扫码添加访客小号 Cookie")}
                          onQrScanAppend={handleGuestAppendScan}
                          onOpenCredentials={(primaryIdx, expandedIdx) => openCredentials("guest_cookies", primaryIdx, expandedIdx)}
                          onRemoveGroup={removeGuestGroup}
                          onAddBinding={addEmbyUserBinding}
                          onRemoveBinding={removeEmbyUserBinding}
                        />
                      )
                    })}
                  </div>
                )}
              </section>
            </div>

            {/* Right Sticky Rail: Pool Capacity Overview + Global 115 Policy */}
            <aside className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:sticky xl:top-4 xl:grid-cols-1">
              <div className="rounded-2xl border border-border/80 bg-card p-3.5 shadow-xs">
                <div className="mb-2.5 flex items-center justify-between gap-2">
                  <span className="text-[12.5px] font-bold text-foreground">号池容量总览</span>
                  <span className={`inline-flex h-[18px] items-center rounded-full px-2 text-[10.5px] font-semibold ${
                    poolSummary.warningCount > 0
                      ? "bg-warning/12 text-warning"
                      : "bg-success/12 text-success"
                  }`}>
                    {poolSummary.warningCount > 0 ? `${poolSummary.warningCount} 个偏满` : "空间充裕"}
                  </span>
                </div>

                {poolSummary.totalBytes > 0 ? (
                  <div className="space-y-1.5">
                    <div className="flex items-baseline justify-between gap-2 text-[11.5px] tabular-nums">
                      <span className="font-semibold text-foreground">余 {formatSize(poolSummary.freeBytes)}</span>
                      <span className="text-[11px] text-muted-foreground">
                        {formatSize(poolSummary.usedBytes)} / {formatSize(poolSummary.totalBytes)}
                      </span>
                    </div>
                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                      <div className={`h-full rounded-full transition-all duration-300 ${barTone}`} style={{ width: `${poolSummary.percent}%` }} />
                    </div>
                  </div>
                ) : (
                  <div className="rounded-lg bg-muted/40 px-2.5 py-2 text-[11px] text-muted-foreground">
                    点击上方「刷新容量」后汇总各账号可用空间
                  </div>
                )}

                <p className="mt-1.5 text-[10.5px] text-muted-foreground">
                  按独立 115 账号去重统计（同号多 Cookie 不重复计容）
                </p>

                <div className="mt-2.5 grid grid-cols-2 gap-1.5 tabular-nums">
                  <div className="rounded-xl bg-muted/50 px-2.5 py-2">
                    <div className="text-[10.5px] text-muted-foreground">在线 Cookie 槽位</div>
                    <div className="mt-0.5 text-[15px] font-bold text-foreground">
                      {poolSummary.onlineSlotCount}
                      <span className="text-[11px] font-medium text-muted-foreground"> / {poolSummary.totalSlotCount}</span>
                    </div>
                  </div>
                  <div className="rounded-xl bg-muted/50 px-2.5 py-2">
                    <div className="text-[10.5px] text-muted-foreground">公共转存池</div>
                    <div className="mt-0.5 text-[15px] font-bold text-foreground">
                      {poolSummary.publicPoolCount} <span className="text-[11px] font-medium text-muted-foreground">账号</span>
                    </div>
                  </div>
                </div>
              </div>

              {/* Global 115 Pool Policies (Surfaced from deep modal) */}
              <div className="rounded-2xl border border-border/80 bg-card p-3.5 shadow-xs">
                <div className="mb-2 flex items-center justify-between gap-2">
                  <span className="text-[12.5px] font-bold text-foreground">全局号池策略</span>
                  <span className="text-[11px] text-muted-foreground">即时保存</span>
                </div>

                <div className="divide-y divide-border/70">
                  <label className="flex cursor-pointer items-center justify-between gap-3 py-2">
                    <div>
                      <div className="text-[12.5px] font-semibold text-foreground">同播复制</div>
                      <div className="text-[11px] text-muted-foreground">多用户同看时自动分流转存</div>
                    </div>
                    <Switch
                      checked={Boolean(config.cookies.coplay_copy_enabled)}
                      onCheckedChange={v => updateConfig(["cookies", "coplay_copy_enabled"], v)}
                    />
                  </label>
                  <label className="flex cursor-pointer items-center justify-between gap-3 py-2">
                    <div>
                      <div className="text-[12.5px] font-semibold text-foreground">自动每日签到</div>
                      <div className="text-[11px] text-muted-foreground">按 UID 自动去重，同号只签一次</div>
                    </div>
                    <Switch
                      checked={Boolean(config.cookies.sign_in_enabled)}
                      onCheckedChange={v => updateConfig(["cookies", "sign_in_enabled"], v)}
                    />
                  </label>
                </div>

                <div className="mt-2.5 space-y-1.5 border-t border-border/70 pt-2.5 text-[11px]">
                  <div className="flex items-center justify-between text-muted-foreground">
                    <span className="font-semibold">最近签到动态</span>
                    <button
                      type="button"
                      disabled={signingInAll}
                      onClick={() => void handleSignInAll()}
                      className="font-medium text-primary hover:underline disabled:opacity-50"
                    >
                      {signingInAll ? "签到中..." : "立即签到"}
                    </button>
                  </div>
                  {signInResult ? (
                    <div className="space-y-1">
                      <div className={`rounded-lg bg-muted/45 px-2.5 py-1.5 font-medium ${signInResult.success ? "text-success" : "text-warning"}`}>
                        {formatSignInText(signInResult.msg, signInResult.points)}
                      </div>
                      {signInResult.results && signInResult.results.length > 0 && signInResult.results.map(item => (
                        <div key={item.name} className="flex items-center justify-between gap-2 rounded-lg bg-muted/40 px-2.5 py-1">
                          <span className="truncate text-foreground">{item.name}</span>
                          <span className={`shrink-0 font-semibold ${item.success ? "text-success" : "text-warning"}`}>
                            {formatSignInText(item.msg || item.error || "签到失败", item.points)}
                          </span>
                        </div>
                      ))}
                    </div>
                  ) : (
                    <div className="rounded-lg bg-muted/35 px-2.5 py-1.5 text-muted-foreground">
                      点击「立即签到」可对全部独立 115 账号执行一次签到
                    </div>
                  )}
                </div>
              </div>
            </aside>
          </div>
        ) : (
          <StoragePoolSection
            ref={storagePoolRef}
            instances={storagePluginInstances}
            embyUsers={embyUsers}
            onChange={updatePluginInstances}
            onNotify={showMsg}
            onMetaChange={setStorageMeta}
          />
        )}

        <QrScanModal ref={qrScanRef} onCookieReady={handleCookieReady} />
        <CredentialsDialog
          ref={credentialsRef}
          cookies={config.cookies}
          cookieAccountInfos={cookieAccountInfos}
          loadingCookieInfo={loadingCookieInfo}
          onFetchInfo={fetchCookieAccountInfo}
          onUpdateCookie={updateCookie}
          onAddCookie={addCookie}
          onRemoveCookie={removeCookie}
          onScanReplace={openQrReplace}
          onScanAppend={openQrAppend}
          onGuestCleanupToggle={toggleGuestGroupCleanup}
          onGuestCleanupLowChange={updateGuestGroupCleanupLow}
          onGuestCleanupHighChange={updateGuestGroupCleanupHigh}
        />
      </div>
    </TooltipProvider>
  )
}
