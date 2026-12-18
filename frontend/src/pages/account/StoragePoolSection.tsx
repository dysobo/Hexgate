import { useCallback, useEffect, useImperativeHandle, useMemo, useRef, useState, type Ref } from "react"
import { createPortal } from "react-dom"
import {
  AppWindow,
  CheckCircle2,
  Cloud,
  Copy,
  KeyRound,
  Loader2,
  Play,
  PlugZap,
  Plus,
  Settings,
  Trash2,
  X,
} from "lucide-react"
import PluginActionModal from "@/components/PluginActionModal"
import PluginAuthModal from "@/components/PluginAuthModal"
import PluginSandboxFrame from "@/components/PluginSandboxFrame"
import PluginSchemaForm from "@/components/PluginSchemaForm"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import {
  defaultPluginHostPolicy,
  getErrorMessage,
  normalizePluginType,
  type PluginActionSpec,
  type PluginAuthFlowSpec,
  type PluginDescriptor,
  type PluginHostPolicy,
  type PluginInstance,
  type PluginManifest,
  type PluginSchemaField,
} from "@/lib/config"
import { apiFetch, copyText } from "@/lib/utils"
import type { EmbyUserAccount } from "./types"

export interface StoragePoolMeta {
  availablePlugins: PluginManifest[]
  runningDrivers: number
  totalDrivers: number
  connectedCount: number
  loadingPlugins: boolean
  testingAll: boolean
}

export interface StoragePoolSectionHandle {
  addInstance: (pluginID: string) => void
  testAll: () => Promise<void>
}

interface StoragePoolSectionProps {
  instances: PluginInstance[]
  embyUsers: EmbyUserAccount[]
  onChange: (next: PluginInstance[]) => void
  onNotify: (type: "success" | "error", text: string) => void
  onMetaChange?: (meta: StoragePoolMeta) => void
  ref?: Ref<StoragePoolSectionHandle>
}

const STANDARD_INSTANCE_KEYS = new Set([
  "base_url",
  "root_path",
  "username",
  "password",
  "token",
  "stream_mode",
  "insecure_tls",
])

const STREAM_MODE_LABELS: Record<string, string> = {
  auto: "自动判断",
  redirect: "302 直连",
  proxy: "服务端代理",
}

const STREAM_MODE_FULL_LABELS: Record<string, string> = {
  auto: "自动判断（推荐）",
  redirect: "302 重定向直连",
  proxy: "Hexgate 服务端代理",
}

const DRIVER_BADGE_COLORS: Record<string, string> = {
  openlist: "bg-primary",
  webdav: "bg-teal-600",
  "123pan": "bg-blue-600",
  cloud189: "bg-indigo-600",
  guangyapan: "bg-emerald-600",
  alipan: "bg-amber-600",
  aliyundrive: "bg-amber-600",
  quark: "bg-violet-600",
  baidu: "bg-sky-600",
}

function getDriverBadgeColor(id: string) {
  return DRIVER_BADGE_COLORS[id] || "bg-slate-600"
}

function getDriverShort(id: string, displayName?: string) {
  if (id === "openlist") return "OL"
  if (id === "webdav") return "WD"
  if (id === "123pan") return "123"
  if (id === "cloud189") return "189"
  if (id === "guangyapan") return "GY"
  if (id === "alipan" || id === "aliyundrive") return "AL"
  if (id === "quark") return "QK"
  const src = (displayName || id).trim()
  return src.slice(0, 2).toUpperCase()
}

function getSchemaFieldValue(inst: PluginInstance, field: PluginSchemaField): unknown {
  if (STANDARD_INSTANCE_KEYS.has(field.key)) {
    const val = inst[field.key as keyof PluginInstance]
    if (val !== undefined && val !== "") return val
    return field.default ?? (field.type === "boolean" ? false : "")
  }
  const extraVal = inst.extra?.[field.key]
  if (extraVal !== undefined) return extraVal
  return field.default ?? (field.type === "boolean" ? false : "")
}

function collectManifestDefaultFields(manifest?: PluginManifest | null): PluginSchemaField[] {
  if (!manifest) return []
  const fields: PluginSchemaField[] = []
  const seen = new Set<string>()
  for (const section of manifest.settings_schema?.sections ?? []) {
    for (const field of section.fields ?? []) {
      if (field?.key && !seen.has(field.key)) {
        seen.add(field.key)
        fields.push(field)
      }
    }
  }
  for (const field of manifest.config_schema?.fields ?? []) {
    if (field?.key && !seen.has(field.key)) {
      seen.add(field.key)
      fields.push(field)
    }
  }
  return fields
}

function hasInstanceCredentials(inst: PluginInstance, pType: string): boolean {
  const token = (inst.token ?? "").trim()
  const extra = inst.extra ?? {}
  const str = (key: string) => (typeof extra[key] === "string" ? extra[key].trim() : "")
  if (token) return true
  if (str("cookie") || str("refresh_token") || str("access_token")) return true
  if (pType === "123pan" && str("client_id") && str("client_secret")) return true
  if ((pType === "webdav" || pType === "openlist") && ((inst.username ?? "").trim() || (inst.password ?? "").trim())) return true
  return false
}

function isInstanceUnconfigured(inst: PluginInstance, pType: string): boolean {
  if (pType === "webdav" || pType === "openlist") {
    return !(inst.base_url ?? "").trim()
  }
  if (pType === "123pan" || pType === "guangyapan" || pType === "alipan" || pType === "cloud189") {
    return !hasInstanceCredentials(inst, pType)
  }
  return false
}

function buildAuthStartParams(inst?: PluginInstance | null): Record<string, unknown> {
  if (!inst) return {}
  const params: Record<string, unknown> = {}
  if (inst.base_url?.trim()) params.base_url = inst.base_url.trim()
  if (inst.insecure_tls) params.insecure_tls = true
  const extra = inst.extra ?? {}
  for (const key of ["device_id", "client_id", "client_secret", "api_url_address", "alipan_type"]) {
    const val = extra[key]
    if (typeof val === "string" && val.trim()) {
      params[key] = val.trim()
    }
  }
  return params
}

function formatActionValue(key: string, val: unknown): string {
  if (val === null || val === undefined || val === "") return "-"
  if (typeof val === "boolean") return val ? "是" : "否"
  if (typeof val === "number") {
    if (/(size|space|traffic)/i.test(key) && val >= 1024) {
      const units = ["B", "KB", "MB", "GB", "TB", "PB"]
      let n = val
      let idx = 0
      while (n >= 1024 && idx < units.length - 1) {
        n /= 1024
        idx += 1
      }
      return `${n.toFixed(n >= 100 ? 1 : 2)} ${units[idx]} (${val})`
    }
    return String(val)
  }
  if (typeof val === "string") return val
  try {
    return JSON.stringify(val, null, 2)
  } catch {
    return String(val)
  }
}

export default function StoragePoolSection({
  instances,
  embyUsers,
  onChange,
  onNotify,
  onMetaChange,
  ref,
}: StoragePoolSectionProps) {
  const [descriptors, setDescriptors] = useState<PluginDescriptor[]>([])
  const [loadingPlugins, setLoadingPlugins] = useState(true)
  const [testingIndex, setTestingIndex] = useState<number | null>(null)
  const [testingAll, setTestingAll] = useState(false)
  const [runningActionKey, setRunningActionKey] = useState<string | null>(null)
  const [testResults, setTestResults] = useState<Record<number, { ok: boolean; message: string }>>({})
  const [filterType, setFilterType] = useState<string>("all")
  const [bindMenuIndex, setBindMenuIndex] = useState<number | null>(null)
  const [drawerState, setDrawerState] = useState<{ index: number; subTab: "config" | "policy" } | null>(null)
  const [pendingAction, setPendingAction] = useState<{ inst: PluginInstance; action: PluginActionSpec } | null>(null)
  const [actionResultModal, setActionResultModal] = useState<{
    title: string
    instanceName: string
    message: string
    data: Record<string, unknown>
  } | null>(null)
  const [pendingAuth, setPendingAuth] = useState<{ index: number; pluginId: string; flow: PluginAuthFlowSpec } | null>(null)
  const [sandboxTarget, setSandboxTarget] = useState<{ pluginId: string; instanceId: string; manifest: PluginManifest; title: string } | null>(null)
  const popoverContainerRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    let active = true
    ;(async () => {
      try {
        const res = await apiFetch("/api/plugins?category=storage")
        const data = await res.json().catch(() => ({}))
        if (!res.ok) {
          throw new Error(data.error || `加载存储插件列表失败 (HTTP ${res.status})`)
        }
        if (active && Array.isArray(data.plugins)) {
          setDescriptors(data.plugins)
        }
      } catch (err: unknown) {
        if (active) {
          onNotify("error", getErrorMessage(err, "加载存储插件列表失败"))
        }
      } finally {
        if (active) setLoadingPlugins(false)
      }
    })()
    return () => {
      active = false
    }
  }, [onNotify])

  useEffect(() => {
    if (bindMenuIndex === null) return
    const handleOutside = (e: MouseEvent) => {
      if (popoverContainerRef.current && !popoverContainerRef.current.contains(e.target as Node)) {
        setBindMenuIndex(null)
      }
    }
    document.addEventListener("mousedown", handleOutside)
    return () => document.removeEventListener("mousedown", handleOutside)
  }, [bindMenuIndex])

  useEffect(() => {
    if (!drawerState) return
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setDrawerState(null)
    }
    window.addEventListener("keydown", handleKey)
    return () => window.removeEventListener("keydown", handleKey)
  }, [drawerState])

  const manifestMap = useMemo(() => {
    const map: Record<string, PluginManifest> = {}
    for (const d of descriptors) {
      if (d?.id && d.manifest) {
        map[normalizePluginType(d.id)] = d.manifest
      }
    }
    return map
  }, [descriptors])

  const descriptorMap = useMemo(() => {
    const map: Record<string, PluginDescriptor> = {}
    for (const d of descriptors) {
      if (d?.id) map[normalizePluginType(d.id)] = d
    }
    return map
  }, [descriptors])

  const availablePlugins = useMemo(() => {
    const ordered: PluginManifest[] = []
    const seen = new Set<string>()
    for (const d of descriptors) {
      const id = normalizePluginType(d.id)
      if (!id || id === "115" || seen.has(id) || !d.manifest) continue
      seen.add(id)
      ordered.push(d.manifest)
    }
    return ordered
  }, [descriptors])

  const runningDrivers = useMemo(() => {
    return availablePlugins.filter(plug => descriptorMap[plug.id]?.running).length
  }, [availablePlugins, descriptorMap])

  const connectedCount = useMemo(() => {
    return instances.filter((inst, idx) => inst.enabled && testResults[idx]?.ok).length
  }, [instances, testResults])

  useEffect(() => {
    onMetaChange?.({
      availablePlugins,
      runningDrivers,
      totalDrivers: availablePlugins.length,
      connectedCount,
      loadingPlugins,
      testingAll,
    })
  }, [availablePlugins, runningDrivers, connectedCount, loadingPlugins, testingAll, onMetaChange])

  const addInstance = useCallback((pluginID: string) => {
    const normType = normalizePluginType(pluginID) || "webdav"
    const manifest = manifestMap[normType]
    const sameTypeCount = instances.filter(item => normalizePluginType(item.type) === normType).length + 1
    const baseName = `${normType}-${sameTypeCount}`

    const extra: Record<string, unknown> = {}
    const next: PluginInstance = {
      id: `${normType}-${baseName}-${Date.now().toString(36).slice(-4)}`,
      name: baseName,
      category: "storage",
      type: normType,
      enabled: true,
      base_url: "",
      root_path: "/",
      username: "",
      password: "",
      token: "",
      stream_mode: "auto",
      insecure_tls: false,
      extra,
      host_policy: {
        ...defaultPluginHostPolicy,
        qps: manifest?.default_policy?.api_qps ?? 0,
        download_qps: manifest?.default_policy?.download_qps ?? 0,
        max_concurrent: manifest?.default_policy?.max_concurrent ?? 0,
      },
    }

    for (const field of collectManifestDefaultFields(manifest)) {
      if (field.default === undefined) continue
      if (STANDARD_INSTANCE_KEYS.has(field.key)) {
        ;(next as unknown as Record<string, unknown>)[field.key] = field.default
      } else {
        extra[field.key] = field.default
      }
    }

    const nextIndex = instances.length
    onChange([...instances, next])
    setFilterType("all")
    setDrawerState({ index: nextIndex, subTab: "config" })
  }, [instances, manifestMap, onChange])

  const updateInstance = useCallback((index: number, updater: (cur: PluginInstance) => PluginInstance) => {
    onChange(instances.map((item, idx) => (idx === index ? updater(item) : item)))
    setTestResults(prev => {
      if (!(index in prev)) return prev
      const copy = { ...prev }
      delete copy[index]
      return copy
    })
  }, [instances, onChange])

  const updateField = (index: number, key: string, value: unknown) => {
    updateInstance(index, cur => {
      if (key === "name" || key === "enabled" || key === "id" || key === "type") {
        return { ...cur, [key]: value }
      }
      if (STANDARD_INSTANCE_KEYS.has(key)) {
        return { ...cur, [key]: value }
      }
      return {
        ...cur,
        extra: { ...(cur.extra ?? {}), [key]: value },
      }
    })
  }

  const updatePolicy = <K extends keyof PluginHostPolicy>(index: number, key: K, value: PluginHostPolicy[K]) => {
    updateInstance(index, cur => ({
      ...cur,
      host_policy: {
        ...defaultPluginHostPolicy,
        ...(cur.host_policy ?? {}),
        [key]: value,
      },
    }))
  }

  const addEmbyBinding = (index: number, userID: string) => {
    const user = embyUsers.find(u => u.emby_user_id === userID)
    if (!user) return
    updateInstance(index, cur => {
      const existing = cur.host_policy?.bound_emby_users ?? []
      if (existing.some(u => u.id === user.emby_user_id)) return cur
      return {
        ...cur,
        host_policy: {
          ...defaultPluginHostPolicy,
          ...(cur.host_policy ?? {}),
          bound_emby_users: [
            ...existing,
            { id: user.emby_user_id, name: user.display_name || user.emby_user_name || user.emby_user_id },
          ],
        },
      }
    })
  }

  const removeEmbyBinding = (index: number, userID: string) => {
    updateInstance(index, cur => ({
      ...cur,
      host_policy: {
        ...defaultPluginHostPolicy,
        ...(cur.host_policy ?? {}),
        bound_emby_users: (cur.host_policy?.bound_emby_users ?? []).filter(u => u.id !== userID),
      },
    }))
  }

  const removeInstance = (index: number) => {
    onChange(instances.filter((_, idx) => idx !== index))
    setTestResults({})
    setDrawerState(prev => {
      if (!prev) return null
      if (prev.index === index) return null
      if (prev.index > index) return { ...prev, index: prev.index - 1 }
      return prev
    })
  }

  const testInstance = useCallback(async (index: number, silent = false): Promise<boolean> => {
    const inst = instances[index]
    if (!inst) return false
    const pType = normalizePluginType(inst.type) || "webdav"
    if ((pType === "webdav" || pType === "openlist") && !(inst.base_url ?? "").trim()) {
      const msg = "请先填写服务地址 Base URL"
      setTestResults(prev => ({ ...prev, [index]: { ok: false, message: msg } }))
      if (!silent) onNotify("error", msg)
      return false
    }
    setTestingIndex(index)
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(pType)}/instances/test`, {
        method: "POST",
        body: JSON.stringify(inst),
      })
      const data = await res.json()
      if (!res.ok) {
        throw new Error(data.error || "连接测试失败")
      }
      const msg = `连接成功 · 根目录共 ${data.root_entries ?? 0} 项`
      setTestResults(prev => ({ ...prev, [index]: { ok: true, message: msg } }))
      if (!silent) onNotify("success", `${inst.name || pType} ${msg}`)
      return true
    } catch (err: unknown) {
      const msg = getErrorMessage(err, "连接测试失败")
      setTestResults(prev => ({ ...prev, [index]: { ok: false, message: msg } }))
      if (!silent) onNotify("error", msg)
      return false
    } finally {
      setTestingIndex(null)
    }
  }, [instances, onNotify])

  const testAll = useCallback(async () => {
    const enabledIndices = instances
      .map((inst, idx) => ({ inst, idx }))
      .filter(({ inst }) => inst.enabled)
      .map(({ idx }) => idx)

    if (enabledIndices.length === 0) {
      onNotify("error", "暂无已启用的网盘插件实例可测试")
      return
    }

    setTestingAll(true)
    let okCount = 0
    try {
      for (const idx of enabledIndices) {
        const ok = await testInstance(idx, true)
        if (ok) okCount += 1
      }
      onNotify(
        okCount === enabledIndices.length ? "success" : "error",
        `批量测试完成：${okCount}/${enabledIndices.length} 个启用实例连通`,
      )
    } finally {
      setTestingAll(false)
    }
  }, [instances, onNotify, testInstance])

  useImperativeHandle(ref, () => ({
    addInstance,
    testAll,
  }), [addInstance, testAll])

  const executeActionRequest = async (inst: PluginInstance, action: PluginActionSpec, params: Record<string, unknown>) => {
    const pType = normalizePluginType(inst.type)
    const key = `${inst.id}:${action.id}`
    setRunningActionKey(key)
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(pType)}/instances/${encodeURIComponent(inst.id || inst.name)}/actions/${encodeURIComponent(action.id)}`, {
        method: "POST",
        body: JSON.stringify({ params }),
      })
      const data = await res.json()
      if (!res.ok) {
        throw new Error(data.error || `${action.title} 执行失败`)
      }
      const msg = data.message || `${action.title} 执行完成`
      onNotify("success", msg)
      setPendingAction(null)
      if (data.data && typeof data.data === "object" && !Array.isArray(data.data) && Object.keys(data.data as Record<string, unknown>).length > 0) {
        setActionResultModal({
          title: action.title,
          instanceName: inst.name || pType,
          message: msg,
          data: data.data as Record<string, unknown>,
        })
      }
    } catch (err: unknown) {
      onNotify("error", getErrorMessage(err, `${action.title} 执行失败`))
    } finally {
      setRunningActionKey(null)
    }
  }

  const runAction = async (inst: PluginInstance, action: PluginActionSpec) => {
    if ((action.input_schema?.fields?.length ?? 0) > 0) {
      setPendingAction({ inst, action })
      return
    }
    await executeActionRequest(inst, action, {})
  }

  const applyAuthResultToInstance = (index: number, result: Record<string, unknown>) => {
    updateInstance(index, cur => {
      const nextExtra = { ...(cur.extra ?? {}) }
      let nextToken = cur.token ?? ""
      if (typeof result.cookie === "string" && result.cookie) {
        nextToken = result.cookie
        nextExtra.cookie = result.cookie
      } else if (typeof result.token === "string" && result.token) {
        nextToken = result.token
      }
      if (typeof result.access_token === "string" && result.access_token) {
        nextExtra.access_token = result.access_token
      }
      if (typeof result.refresh_token === "string" && result.refresh_token) {
        nextExtra.refresh_token = result.refresh_token
      }
      if (typeof result.device_id === "string" && result.device_id) {
        nextExtra.device_id = result.device_id
      }
      if (typeof result.use_online_api === "boolean") {
        nextExtra.use_online_api = result.use_online_api
      }
      const nextName = (cur.name || "").trim() || String(result.account_name || result.user_name || "")
      return {
        ...cur,
        name: nextName,
        token: nextToken,
        extra: nextExtra,
      }
    })
    onNotify("success", "插件认证凭证已自动回填，已加入自动保存队列")
  }

  // Distinct present types for filter pills
  const presentTypes = useMemo(() => {
    const seen = new Map<string, { id: string; label: string; count: number }>()
    for (const inst of instances) {
      const pType = normalizePluginType(inst.type) || "webdav"
      const cur = seen.get(pType)
      if (cur) {
        cur.count += 1
      } else {
        seen.set(pType, {
          id: pType,
          label: manifestMap[pType]?.display_name || pType.toUpperCase(),
          count: 1,
        })
      }
    }
    return Array.from(seen.values())
  }, [instances, manifestMap])

  const filteredInstances = useMemo(() => {
    return instances
      .map((inst, index) => ({ inst, index }))
      .filter(({ inst, index }) => {
        if (filterType === "all") return true
        if (filterType === "issue") {
          const pType = normalizePluginType(inst.type) || "webdav"
          const unconfigured = isInstanceUnconfigured(inst, pType)
          return !inst.enabled || unconfigured || Boolean(testResults[index] && !testResults[index].ok)
        }
        return (normalizePluginType(inst.type) || "webdav") === filterType
      })
  }, [instances, filterType, testResults])

  // Right rail summary metrics
  const enabledInstances = instances.filter(i => i.enabled)
  const lbCount = enabledInstances.filter(i => Boolean(i.host_policy?.load_balance_enabled)).length
  const rateLimitedCount = enabledInstances.filter(i => (i.host_policy?.qps ?? 0) > 0 || (i.host_policy?.max_concurrent ?? 0) > 0).length
  const boundEmbyTotal = instances.reduce((s, i) => s + (i.host_policy?.bound_emby_users?.length ?? 0), 0)
  const healthPct = enabledInstances.length > 0 ? Math.min((connectedCount / enabledInstances.length) * 100, 100) : 0

  // Active drawer instance
  const drawerInst = drawerState ? instances[drawerState.index] : null
  const drawerType = drawerInst ? (normalizePluginType(drawerInst.type) || "webdav") : "webdav"
  const drawerManifest: PluginManifest | null = drawerInst
    ? (manifestMap[drawerType] || {
        id: drawerType,
        display_name: drawerType.toUpperCase(),
        version: "unknown",
        api_version: "vfs.v1",
        capabilities: [],
        config_schema: { fields: [] },
      })
    : null
  const drawerDesc = drawerInst ? descriptorMap[drawerType] : undefined
  const drawerPolicy = drawerInst?.host_policy ?? defaultPluginHostPolicy
  const drawerBoundUsers = drawerPolicy.bound_emby_users ?? []
  const drawerAvailableUsers = embyUsers.filter(u => !drawerBoundUsers.some(b => b.id === u.emby_user_id))

  return (
    <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-[minmax(0,1fr)_292px]">
      {/* Left Main Column: Instance Cards */}
      <div className="min-w-0 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-[13.5px] font-bold text-foreground">已配置网盘插件实例</h3>
            <div className="flex flex-wrap items-center gap-1">
              <button
                type="button"
                onClick={() => setFilterType("all")}
                className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                  filterType === "all"
                    ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                    : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                }`}
              >
                全部 ({instances.length})
              </button>
              {presentTypes.map(item => (
                <button
                  key={item.id}
                  type="button"
                  onClick={() => setFilterType(item.id)}
                  className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                    filterType === item.id
                      ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                      : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                  }`}
                >
                  {item.label} ({item.count})
                </button>
              ))}
              <button
                type="button"
                onClick={() => setFilterType("issue")}
                className={`h-6 rounded-full border px-2.5 text-[11.5px] font-medium transition-colors ${
                  filterType === "issue"
                    ? "border-primary/30 bg-primary/10 font-semibold text-primary"
                    : "border-transparent text-muted-foreground hover:bg-muted/60 hover:text-foreground"
                }`}
              >
                待处理 / 禁用
              </button>
            </div>
          </div>
          <span className="text-[11px] text-muted-foreground">点击卡片「⚙」打开右侧抽屉编辑参数与宿主限流</span>
        </div>

        {instances.length === 0 ? (
          <div className="space-y-2.5 rounded-2xl border border-dashed border-border bg-card/50 px-6 py-10 text-center">
            <Cloud className="mx-auto h-7 w-7 text-muted-foreground/70" />
            <div className="space-y-1">
              <p className="text-sm font-medium text-foreground">暂未配置外部网盘插件实例</p>
              <p className="text-xs text-muted-foreground">
                从右上角「添加存储实例」或右侧「已加载存储驱动」一键创建，支持动态 Schema 与统一流控 / Emby 绑定
              </p>
            </div>
          </div>
        ) : filteredInstances.length === 0 ? (
          <div className="rounded-2xl border border-border/80 bg-card px-4 py-8 text-center text-xs text-muted-foreground">
            当前筛选下没有网盘插件实例
          </div>
        ) : (
          <div className="grid grid-cols-1 gap-2.5 md:grid-cols-2">
            {filteredInstances.map(({ inst, index }) => {
              const pType = normalizePluginType(inst.type) || "webdav"
              const manifest = manifestMap[pType] || {
                id: pType,
                display_name: pType.toUpperCase(),
                version: "unknown",
                api_version: "vfs.v1",
                capabilities: [],
                config_schema: { fields: [] },
              }
              const desc = descriptorMap[pType]
              const testResult = testResults[index]
              const isTesting = testingIndex === index
              const policy = inst.host_policy ?? defaultPluginHostPolicy
              const boundUsers = policy.bound_emby_users ?? []
              const availableUsers = embyUsers.filter(u => !boundUsers.some(b => b.id === u.emby_user_id))
              const needsUrl = pType === "webdav" || pType === "openlist"
              const hasSecret = hasInstanceCredentials(inst, pType)
              const isUnconfigured = isInstanceUnconfigured(inst, pType)

              const policyTags: string[] = []
              if ((policy.qps ?? 0) > 0) policyTags.push(`API ${policy.qps} QPS`)
              if ((policy.download_qps ?? 0) > 0) policyTags.push(`取链 ${policy.download_qps} QPS`)
              if ((policy.max_concurrent ?? 0) > 0) policyTags.push(`并发 ${policy.max_concurrent}`)
              if ((policy.priority ?? 0) !== 0) policyTags.push(`优先级 ${(policy.priority ?? 0) > 0 ? "+" : ""}${policy.priority}`)

              const streamMode = inst.stream_mode || "auto"
              const streamChipClass = streamMode === "redirect"
                ? "bg-teal-500/12 text-teal-600 dark:text-teal-400"
                : streamMode === "proxy"
                  ? "bg-warning/12 text-warning"
                  : "bg-primary/10 text-primary"

              return (
                <div
                  key={inst.id || index}
                  className={`relative flex flex-col gap-2.5 rounded-2xl border p-3 transition-all ${
                    !inst.enabled
                      ? "border-destructive/35 bg-destructive/5"
                      : isUnconfigured
                        ? "border-dashed border-border bg-muted/20"
                        : "border-border/80 bg-card shadow-xs hover:border-border hover:shadow-sm"
                  }`}
                >
                  {/* Row 1: Identity + Status + Quick Actions */}
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex min-w-0 flex-1 items-center gap-2.5">
                      <div className={`grid h-8 w-8 shrink-0 place-items-center rounded-lg text-[11px] font-bold text-white ${getDriverBadgeColor(pType)}`}>
                        {getDriverShort(pType, manifest.display_name)}
                      </div>
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <button
                            type="button"
                            onClick={() => setDrawerState({ index, subTab: "config" })}
                            className="-ml-1 max-w-[165px] truncate rounded px-1 text-left text-[13.5px] font-semibold text-foreground transition-colors hover:bg-muted/70"
                            title="点击打开配置抽屉"
                          >
                            {inst.name || `插件实例 #${index + 1}`}
                          </button>
                          <span className="inline-flex h-[17px] items-center rounded-full bg-muted px-1.5 font-mono text-[10px] font-medium text-muted-foreground">
                            {manifest.display_name || pType}
                          </span>
                          {!inst.enabled ? (
                            <span className="inline-flex h-[17px] items-center rounded-full bg-destructive/12 px-1.5 text-[10px] font-semibold text-destructive">
                              已禁用
                            </span>
                          ) : isUnconfigured ? (
                            <span className="inline-flex h-[17px] items-center rounded-full bg-warning/12 px-1.5 text-[10px] font-semibold text-warning">
                              待配置
                            </span>
                          ) : testResult?.ok ? (
                            <span className="inline-flex h-[17px] items-center gap-1 rounded-full bg-success/12 px-1.5 text-[10px] font-semibold text-success">
                              <CheckCircle2 className="h-2.5 w-2.5" />
                              已连通
                            </span>
                          ) : testResult && !testResult.ok ? (
                            <span className="inline-flex h-[17px] items-center rounded-full bg-destructive/12 px-1.5 text-[10px] font-semibold text-destructive">
                              异常
                            </span>
                          ) : desc && !desc.running ? (
                            <span className="inline-flex h-[17px] items-center rounded-full bg-warning/12 px-1.5 text-[10px] font-semibold text-warning">
                              驱动离线
                            </span>
                          ) : null}
                        </div>
                        <div className="mt-0.5 truncate text-[11px] text-muted-foreground">
                          {testResult
                            ? testResult.message
                            : `${desc?.running ? `驱动在线 v${manifest.version}` : (desc ? "驱动未运行" : `v${manifest.version}`)} · ${STREAM_MODE_LABELS[streamMode] || streamMode}`}
                        </div>
                      </div>
                    </div>

                    <div className="flex shrink-0 items-center gap-1 sm:gap-0.5">
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="h-7 w-7 sm:h-6 sm:w-6"
                        disabled={isTesting}
                        title="测试连接"
                        onClick={() => void testInstance(index)}
                      >
                        {isTesting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <PlugZap className="h-3.5 w-3.5" />}
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="h-7 w-7 sm:h-6 sm:w-6"
                        title="配置参数与宿主策略"
                        onClick={() => setDrawerState({ index, subTab: "config" })}
                      >
                        <Settings className="h-3.5 w-3.5" />
                      </Button>
                      <Switch
                        checked={inst.enabled}
                        onCheckedChange={v => updateField(index, "enabled", v)}
                        className="mx-0.5 scale-75"
                      />
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="hidden sm:inline-flex h-6 w-6 text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
                        title="删除该实例"
                        onClick={() => removeInstance(index)}
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </div>

                  {/* Row 2: Clean Endpoint / Credential Summary Strip */}
                  <div className="flex min-w-0 items-center justify-between gap-2 rounded-lg bg-muted/45 px-2.5 py-1.5 text-[11px] text-muted-foreground">
                    <span className="min-w-0 truncate font-mono">
                      {needsUrl
                        ? (inst.base_url?.trim() ? `${inst.base_url.trim()} · ${inst.root_path || "/"}` : "尚未填写服务地址 Base URL")
                        : (hasSecret ? `凭据已配置 · ${inst.root_path || "/"}` : `路径 ${inst.root_path || "/"} · 点击配置填写凭据`)}
                    </span>
                    <span className={`shrink-0 rounded-full px-2 py-0.5 text-[10px] font-semibold ${streamChipClass}`}>
                      {STREAM_MODE_LABELS[streamMode] || streamMode}
                    </span>
                  </div>

                  {/* Row 3: Host Policy Summary Tags + Quick Plugin Actions */}
                  <div className="flex flex-wrap items-center justify-between gap-1.5">
                    <div className="flex flex-wrap items-center gap-1">
                      {policyTags.length > 0 ? (
                        policyTags.map(tag => (
                          <span key={tag} className="inline-flex h-[19px] items-center rounded-md bg-muted/60 px-1.5 text-[10.5px] text-muted-foreground tabular-nums">
                            {tag}
                          </span>
                        ))
                      ) : (
                        <button
                          type="button"
                          onClick={() => setDrawerState({ index, subTab: "policy" })}
                          className="inline-flex h-[19px] items-center rounded-md bg-muted/50 px-1.5 text-[10.5px] text-muted-foreground transition-colors hover:text-foreground"
                        >
                          默认不限流
                        </button>
                      )}
                      {inst.insecure_tls && (
                        <span className="inline-flex h-[19px] items-center rounded-md bg-warning/10 px-1.5 text-[10.5px] text-warning">
                          忽略 TLS
                        </span>
                      )}
                    </div>

                    <div className="flex flex-wrap items-center gap-1">
                      {manifest.ui_entry?.entry_path && (
                        <Button
                          variant="ghost"
                          size="xs"
                          className="h-6 px-1.5 text-[11px]"
                          onClick={() =>
                            setSandboxTarget({
                              pluginId: pType,
                              instanceId: inst.id,
                              manifest,
                              title: `${inst.name || manifest.display_name} · ${manifest.ui_entry?.title || "插件界面"}`,
                            })
                          }
                        >
                          <AppWindow className="h-3 w-3" />
                          {manifest.ui_entry.title || "界面"}
                        </Button>
                      )}
                      {(manifest.auth_flows ?? []).map(flow => (
                        <Button
                          key={flow.id}
                          variant="outline"
                          size="xs"
                          className="h-6 border-primary/30 bg-primary/10 px-2 text-[11px] text-primary hover:bg-primary/15"
                          onClick={() => setPendingAuth({ index, pluginId: pType, flow })}
                        >
                          <KeyRound className="h-3 w-3" />
                          {flow.title}
                        </Button>
                      ))}
                      {(manifest.actions ?? []).map(act => {
                        const actKey = `${inst.id}:${act.id}`
                        const busy = runningActionKey === actKey
                        return (
                          <Button
                            key={act.id}
                            variant="outline"
                            size="xs"
                            disabled={busy}
                            className="h-6 bg-background/60 px-2 text-[11px]"
                            onClick={() => void runAction(inst, act)}
                          >
                            {busy ? <Loader2 className="h-3 w-3 animate-spin" /> : <Play className="h-3 w-3" />}
                            {act.title}
                          </Button>
                        )
                      })}
                    </div>
                  </div>

                  {/* Row 4: Footer — Load Balance Switch + Compact Emby User Bindings */}
                  <div className="mt-auto flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-2">
                    <label className="flex cursor-pointer items-center gap-1.5 select-none">
                      <Switch
                        checked={Boolean(policy.load_balance_enabled)}
                        onCheckedChange={v => updatePolicy(index, "load_balance_enabled", v)}
                        className="scale-90"
                      />
                      <span className="text-[11.5px] text-muted-foreground">负载均衡</span>
                    </label>

                    <div
                      ref={bindMenuIndex === index ? popoverContainerRef : undefined}
                      className="relative flex flex-wrap items-center justify-end gap-1"
                    >
                      {boundUsers.map(user => (
                        <span
                          key={user.id}
                          className="inline-flex h-[21px] items-center gap-1 rounded-full bg-sky-500/12 px-2 text-[11px] font-semibold text-sky-600 dark:text-sky-400"
                        >
                          <span>{user.name || user.id}</span>
                          <button
                            type="button"
                            onClick={() => removeEmbyBinding(index, user.id)}
                            aria-label={`解除 ${user.name || user.id} 的绑定`}
                            className="opacity-70 transition-opacity hover:text-destructive hover:opacity-100"
                          >
                            <X className="h-3 w-3" />
                          </button>
                        </span>
                      ))}
                      <button
                        type="button"
                        onClick={() => setBindMenuIndex(prev => (prev === index ? null : index))}
                        className="inline-flex h-[21px] items-center gap-0.5 rounded-full border border-dashed border-border px-2 text-[11px] text-muted-foreground transition-colors hover:border-primary/40 hover:bg-primary/10 hover:text-primary"
                      >
                        <Plus className="h-3 w-3" />
                        绑定 Emby
                      </button>

                      {bindMenuIndex === index && (
                        <div className="absolute left-0 sm:left-auto sm:right-0 bottom-full mb-1.5 z-30 w-44 max-w-[calc(100vw-3rem)] rounded-xl border border-border bg-card p-1.5 shadow-xl">
                          {availableUsers.length > 0 ? (
                            <div className="flex max-h-48 flex-col gap-0.5 overflow-y-auto">
                              {availableUsers.map(u => {
                                const label = u.display_name || u.emby_user_name || u.emby_user_id
                                return (
                                  <button
                                    key={u.emby_user_id}
                                    type="button"
                                    onClick={() => {
                                      addEmbyBinding(index, u.emby_user_id)
                                      setBindMenuIndex(null)
                                    }}
                                    className="flex items-center justify-between rounded-lg px-2 py-1.5 text-left text-xs text-foreground transition-colors hover:bg-primary/10 hover:text-primary"
                                  >
                                    <span className="truncate">{label}</span>
                                    <span className="shrink-0 text-[10px] text-muted-foreground">绑定</span>
                                  </button>
                                )
                              })}
                            </div>
                          ) : (
                            <div className="px-2 py-1.5 text-[11px] text-muted-foreground">
                              {embyUsers.length === 0 ? "未加载到 Emby 用户" : "所有 Emby 用户均已绑定"}
                            </div>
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

      {/* Right Sticky Rail: Instance Health + Loaded Storage Drivers Catalog */}
      <aside className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:sticky xl:top-4 xl:grid-cols-1">
        <div className="rounded-2xl border border-border/80 bg-card p-3.5 shadow-xs">
          <div className="mb-2.5 flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-foreground">插件实例健康度</span>
            <span className={`inline-flex h-[18px] items-center rounded-full px-2 text-[10.5px] font-semibold tabular-nums ${
              enabledInstances.length > 0 && connectedCount === enabledInstances.length
                ? "bg-success/12 text-success"
                : "bg-muted text-muted-foreground"
            }`}>
              {connectedCount}/{enabledInstances.length} 已测通
            </span>
          </div>
          <div className="space-y-1.5">
            <div className="flex items-baseline justify-between text-[11.5px] tabular-nums">
              <span className="font-semibold text-foreground">启用实例 {enabledInstances.length} 个</span>
              <span className="text-[11px] font-semibold text-teal-600 dark:text-teal-400">{healthPct.toFixed(0)}%</span>
            </div>
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
              <div
                className="h-full rounded-full bg-gradient-to-r from-primary to-teal-500 transition-all duration-300"
                style={{ width: `${healthPct}%` }}
              />
            </div>
          </div>
          <div className="mt-2.5 grid grid-cols-2 gap-1.5 tabular-nums">
            <div className="rounded-xl bg-muted/50 px-2.5 py-2">
              <div className="text-[10.5px] text-muted-foreground">负载均衡池</div>
              <div className="mt-0.5 text-[15px] font-bold text-foreground">
                {lbCount} <span className="text-[11px] font-medium text-muted-foreground">实例</span>
              </div>
            </div>
            <div className="rounded-xl bg-muted/50 px-2.5 py-2">
              <div className="text-[10.5px] text-muted-foreground">宿主 QPS 受控</div>
              <div className="mt-0.5 text-[15px] font-bold text-foreground">
                {rateLimitedCount} <span className="text-[11px] font-medium text-muted-foreground">实例</span>
              </div>
            </div>
            <div className="rounded-xl bg-muted/50 px-2.5 py-2">
              <div className="text-[10.5px] text-muted-foreground">Emby 绑定</div>
              <div className="mt-0.5 text-[15px] font-bold text-foreground">
                {boundEmbyTotal} <span className="text-[11px] font-medium text-muted-foreground">用户</span>
              </div>
            </div>
            <div className="rounded-xl bg-muted/50 px-2.5 py-2">
              <div className="text-[10.5px] text-muted-foreground">UDS 驱动在线</div>
              <div className="mt-0.5 text-[15px] font-bold text-foreground">
                {runningDrivers}
                <span className="text-[11px] font-medium text-muted-foreground"> / {availablePlugins.length}</span>
              </div>
            </div>
          </div>
        </div>

        <div className="rounded-2xl border border-border/80 bg-card p-3.5 shadow-xs">
          <div className="mb-2.5 flex items-center justify-between gap-2">
            <span className="text-[12.5px] font-bold text-foreground">已加载存储驱动</span>
            {loadingPlugins ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin text-muted-foreground" />
            ) : (
              <span className="text-[11px] text-muted-foreground">UDS 动态</span>
            )}
          </div>
          {availablePlugins.length === 0 ? (
            <p className="py-3 text-center text-xs text-muted-foreground">
              {loadingPlugins ? "正在扫描存储插件..." : "暂无可用外部存储插件"}
            </p>
          ) : (
            <div className="space-y-1.5">
              {availablePlugins.map(plug => {
                const desc = descriptorMap[plug.id]
                const count = instances.filter(i => (normalizePluginType(i.type) || "webdav") === plug.id).length
                return (
                  <div
                    key={plug.id}
                    className="flex items-center justify-between gap-2 rounded-xl border border-transparent bg-muted/45 px-2.5 py-2 transition-colors hover:border-border"
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      <span className={`grid h-6 w-6 shrink-0 place-items-center rounded-md text-[10px] font-bold text-white ${getDriverBadgeColor(plug.id)}`}>
                        {getDriverShort(plug.id, plug.display_name)}
                      </span>
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5 text-xs font-semibold text-foreground">
                          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${desc?.running ? "bg-success" : "bg-warning"}`} />
                          <span className="truncate">{plug.display_name || plug.id}</span>
                          <span className="shrink-0 font-mono text-[10px] font-normal text-muted-foreground">v{plug.version}</span>
                        </div>
                        <div className="truncate text-[10.5px] text-muted-foreground">
                          {plug.capabilities.slice(0, 3).join(" · ") || "VFS 存储"}
                          {count > 0 ? ` · ${count} 实例` : ""}
                        </div>
                      </div>
                    </div>
                    <Button
                      variant="outline"
                      size="xs"
                      onClick={() => addInstance(plug.id)}
                      className="h-6 shrink-0 border-primary/30 bg-primary/10 px-2 text-[11px] text-primary hover:bg-primary/15"
                    >
                      <Plus className="h-3 w-3" />
                      添加
                    </Button>
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </aside>

      {/* Slide-over Storage Instance Configuration Drawer */}
      {drawerState && drawerInst && drawerManifest && createPortal(
        <div className="fixed inset-0 z-[998]">
          <div
            className="absolute inset-0 bg-slate-950/35 backdrop-blur-[2px]"
            onClick={() => setDrawerState(null)}
          />
          <aside
            role="dialog"
            aria-label="网盘插件实例配置"
            className="fixed inset-0 sm:inset-y-3 sm:right-3 sm:left-auto z-10 flex w-full sm:w-[min(540px,calc(100vw-24px))] flex-col overflow-hidden sm:rounded-2xl border-l sm:border border-border bg-card shadow-2xl"
          >
            {/* Drawer Header */}
            <div className="pt-safe flex items-center justify-between gap-3 border-b border-border/80 px-4 py-3.5">
              <div className="flex min-w-0 items-center gap-2.5">
                <div className={`grid h-8 w-8 shrink-0 place-items-center rounded-lg text-[11px] font-bold text-white ${getDriverBadgeColor(drawerType)}`}>
                  {getDriverShort(drawerType, drawerManifest.display_name)}
                </div>
                <div className="min-w-0">
                  <div className="truncate text-[14.5px] font-semibold text-foreground">
                    {drawerInst.name || `插件实例 #${drawerState.index + 1}`}
                  </div>
                  <div className="text-[11px] text-muted-foreground">
                    {drawerManifest.display_name || drawerType} v{drawerManifest.version} · {drawerDesc?.running ? "UDS 驱动在线" : "驱动状态未知"}
                  </div>
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <Switch
                  checked={drawerInst.enabled}
                  onCheckedChange={v => updateField(drawerState.index, "enabled", v)}
                  className="scale-90"
                />
                <Button variant="ghost" size="icon-sm" onClick={() => setDrawerState(null)} aria-label="关闭抽屉">
                  <X className="h-4 w-4" />
                </Button>
              </div>
            </div>

            {/* Sub-tab bar */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 px-4 py-2.5">
              <SegmentedControl
                value={drawerState.subTab}
                options={[
                  {
                    value: "config",
                    label: (
                      <>
                        <span className="sm:hidden">连接参数</span>
                        <span className="hidden sm:inline">连接与插件参数</span>
                      </>
                    ),
                  },
                  {
                    value: "policy",
                    label: (
                      <>
                        <span className="sm:hidden">限流与绑定</span>
                        <span className="hidden sm:inline">宿主限流与绑定</span>
                      </>
                    ),
                  },
                ]}
                onChange={v => setDrawerState(prev => (prev ? { ...prev, subTab: v as "config" | "policy" } : null))}
              />
              {testResults[drawerState.index] && (
                <span className={`inline-flex shrink-0 whitespace-nowrap items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${
                  testResults[drawerState.index].ok
                    ? "bg-success/12 text-success"
                    : "bg-destructive/12 text-destructive"
                }`}>
                  {testResults[drawerState.index].ok && <CheckCircle2 className="h-3 w-3" />}
                  {testResults[drawerState.index].ok ? "已连通" : "测试失败"}
                </span>
              )}
            </div>

            {/* Drawer Body */}
            <div className="flex-1 space-y-4 overflow-y-auto px-4 py-4">
              {drawerState.subTab === "config" ? (
                <>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div className="space-y-1.5">
                      <Label className="text-xs">实例名称（唯一标识）</Label>
                      <Input
                        value={drawerInst.name}
                        onChange={e => updateField(drawerState.index, "name", e.target.value)}
                        placeholder={`例如：${drawerType}-main`}
                      />
                    </div>
                    <div className="space-y-1.5">
                      <Label className="text-xs">插件类型</Label>
                      <Select
                        value={drawerType}
                        onValueChange={v => {
                          const nextType = normalizePluginType(v) || v
                          const targetPlugin = availablePlugins.find(plug => plug.id === nextType)
                          const nextExtra: Record<string, unknown> = {}
                          for (const f of targetPlugin?.config_schema?.fields ?? []) {
                            if (f.default !== undefined && !STANDARD_INSTANCE_KEYS.has(f.key)) {
                              nextExtra[f.key] = f.default
                            }
                          }
                          updateInstance(drawerState.index, cur => ({
                            ...cur,
                            type: nextType,
                            id: `${nextType}-${Date.now().toString(36)}`,
                            extra: nextExtra,
                          }))
                        }}
                      >
                        <SelectTrigger><SelectValue /></SelectTrigger>
                        <SelectContent>
                          {availablePlugins.map(plug => (
                            <SelectItem key={plug.id} value={plug.id}>
                              {plug.display_name || plug.id}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>

                    {!(drawerManifest.settings_schema && drawerManifest.settings_schema.sections.length > 0) &&
                      (drawerManifest.config_schema?.fields ?? []).map(field => {
                        const rawVal = getSchemaFieldValue(drawerInst, field)
                        if (field.type === "boolean") {
                          return (
                            <div key={field.key} className="sm:col-span-2">
                              <label className="flex cursor-pointer items-center justify-between rounded-xl bg-muted/40 px-3 py-2 text-xs">
                                <span>{field.label}</span>
                                <Switch
                                  checked={Boolean(rawVal)}
                                  onCheckedChange={v => updateField(drawerState.index, field.key, v)}
                                />
                              </label>
                            </div>
                          )
                        }
                        if (field.type === "select" && Array.isArray(field.options)) {
                          const validOptions = field.options.filter(opt => opt !== "")
                          const strVal = String(rawVal ?? field.default ?? validOptions[0] ?? "")
                          return (
                            <div key={field.key} className="space-y-1.5">
                              <Label className="text-xs">{field.label}</Label>
                              <Select value={strVal} onValueChange={v => updateField(drawerState.index, field.key, v)}>
                                <SelectTrigger><SelectValue /></SelectTrigger>
                                <SelectContent>
                                  {validOptions.map(opt => (
                                    <SelectItem key={opt} value={opt}>
                                      {field.key === "stream_mode" ? (STREAM_MODE_FULL_LABELS[opt] || opt) : opt}
                                    </SelectItem>
                                  ))}
                                </SelectContent>
                              </Select>
                            </div>
                          )
                        }
                        const inputType = field.type === "password" ? "password" : field.type === "number" ? "number" : "text"
                        const spanClass = field.key === "base_url" ? "sm:col-span-2" : ""
                        return (
                          <div key={field.key} className={`space-y-1.5 ${spanClass}`}>
                            <Label className="text-xs">
                              {field.label}
                              {field.required && <span className="ml-0.5 text-destructive">*</span>}
                            </Label>
                            <Input
                              type={inputType}
                              value={String(rawVal ?? "")}
                              onChange={e => updateField(
                                drawerState.index,
                                field.key,
                                field.type === "number" ? Number(e.target.value || 0) : e.target.value,
                              )}
                              placeholder={field.placeholder || ""}
                              autoComplete={field.type === "password" ? "new-password" : "off"}
                            />
                            {field.help && <p className="text-[11px] text-muted-foreground">{field.help}</p>}
                          </div>
                        )
                      })}
                  </div>

                  {drawerManifest.settings_schema && drawerManifest.settings_schema.sections.length > 0 && (() => {
                    const schemaValues: Record<string, unknown> = {}
                    const savedSecretKeys: string[] = []
                    for (const sec of drawerManifest.settings_schema.sections) {
                      for (const f of sec.fields) {
                        const v = getSchemaFieldValue(drawerInst, f)
                        schemaValues[f.key] = v
                        if ((f.secret || f.type === "password") && v !== undefined && String(v) !== "") {
                          savedSecretKeys.push(f.key)
                        }
                      }
                    }
                    return (
                      <PluginSchemaForm
                        pluginId={drawerType}
                        instanceId={drawerInst.id}
                        schema={drawerManifest.settings_schema}
                        values={schemaValues}
                        savedSecretKeys={savedSecretKeys}
                        onChange={nextVals => {
                          updateInstance(drawerState.index, cur => {
                            const updated: PluginInstance = { ...cur, extra: { ...(cur.extra ?? {}) } }
                            for (const [k, v] of Object.entries(nextVals)) {
                              if (STANDARD_INSTANCE_KEYS.has(k)) {
                                ;(updated as unknown as Record<string, unknown>)[k] = v
                              } else {
                                updated.extra = { ...(updated.extra ?? {}), [k]: v }
                              }
                            }
                            return updated
                          })
                        }}
                      />
                    )
                  })()}

                  {((drawerManifest.auth_flows?.length ?? 0) > 0 || (drawerManifest.actions?.length ?? 0) > 0 || drawerManifest.ui_entry?.entry_path) && (
                    <div className="space-y-2 border-t border-border/70 pt-3.5">
                      <h4 className="text-xs font-semibold text-foreground">插件认证与扩展操作</h4>
                      <div className="flex flex-wrap gap-1.5">
                        {drawerManifest.ui_entry?.entry_path && (
                          <Button
                            variant="outline"
                            size="xs"
                            onClick={() =>
                              setSandboxTarget({
                                pluginId: drawerType,
                                instanceId: drawerInst.id,
                                manifest: drawerManifest,
                                title: `${drawerInst.name || drawerManifest.display_name} · ${drawerManifest.ui_entry?.title || "插件界面"}`,
                              })
                            }
                          >
                            <AppWindow className="h-3.5 w-3.5" />
                            {drawerManifest.ui_entry.title || "插件界面"}
                          </Button>
                        )}
                        {(drawerManifest.auth_flows ?? []).map(flow => (
                          <Button
                            key={flow.id}
                            variant="outline"
                            size="xs"
                            className="border-primary/30 bg-primary/10 text-primary hover:bg-primary/15"
                            onClick={() => setPendingAuth({ index: drawerState.index, pluginId: drawerType, flow })}
                          >
                            <KeyRound className="h-3.5 w-3.5" />
                            {flow.title}
                          </Button>
                        ))}
                        {(drawerManifest.actions ?? []).map(act => {
                          const actKey = `${drawerInst.id}:${act.id}`
                          const busy = runningActionKey === actKey
                          return (
                            <Button
                              key={act.id}
                              variant="outline"
                              size="xs"
                              disabled={busy}
                              onClick={() => void runAction(drawerInst, act)}
                            >
                              {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
                              {act.title}
                            </Button>
                          )
                        })}
                      </div>
                    </div>
                  )}
                </>
              ) : (
                <>
                  <div className="space-y-3">
                    <div>
                      <h4 className="text-[13px] font-semibold text-foreground">宿主统一流控（Hexgate 核心执行）</h4>
                      <p className="text-[11px] text-muted-foreground">与具体网盘插件解耦，统一约束 API 频率、取链并发与路由权重</p>
                    </div>
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <div className="space-y-1">
                        <Label className="text-xs">元数据 API QPS（0=不限）</Label>
                        <Input
                          type="number"
                          step="0.1"
                          min="0"
                          value={drawerPolicy.qps ?? 0}
                          onChange={e => updatePolicy(drawerState.index, "qps", Math.max(0, Number(e.target.value) || 0))}
                        />
                      </div>
                      <div className="space-y-1">
                        <Label className="text-xs">取链 Download QPS（0=跟随全局）</Label>
                        <Input
                          type="number"
                          step="0.1"
                          min="0"
                          value={drawerPolicy.download_qps ?? 0}
                          onChange={e => updatePolicy(drawerState.index, "download_qps", Math.max(0, Number(e.target.value) || 0))}
                        />
                      </div>
                      <div className="space-y-1">
                        <Label className="text-xs">最大并发数（0=不限）</Label>
                        <Input
                          type="number"
                          min="0"
                          value={drawerPolicy.max_concurrent ?? 0}
                          onChange={e => updatePolicy(drawerState.index, "max_concurrent", Math.max(0, Math.floor(Number(e.target.value) || 0)))}
                        />
                      </div>
                      <div className="space-y-1">
                        <Label className="text-xs">调度优先级（越大越优先）</Label>
                        <Input
                          type="number"
                          value={drawerPolicy.priority ?? 0}
                          onChange={e => updatePolicy(drawerState.index, "priority", Math.floor(Number(e.target.value) || 0))}
                        />
                      </div>
                    </div>

                    <label className="flex cursor-pointer items-center justify-between rounded-xl bg-muted/40 px-3 py-2.5">
                      <div>
                        <div className="text-xs font-semibold text-foreground">加入多实例负载均衡</div>
                        <div className="text-[11px] text-muted-foreground">同库多存储源时按优先级与并发自动分流</div>
                      </div>
                      <Switch
                        checked={Boolean(drawerPolicy.load_balance_enabled)}
                        onCheckedChange={v => updatePolicy(drawerState.index, "load_balance_enabled", v)}
                      />
                    </label>
                  </div>

                  <div className="space-y-2 border-t border-border/70 pt-4">
                    <div>
                      <h4 className="text-[13px] font-semibold text-foreground">专属 Emby 用户路由绑定</h4>
                      <p className="text-[11px] text-muted-foreground">未绑定特定用户时按存储名或默认优先级路由</p>
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {drawerBoundUsers.map(user => (
                        <span
                          key={user.id}
                          className="inline-flex h-6 items-center gap-1 rounded-full bg-sky-500/12 px-2.5 text-xs font-semibold text-sky-600 dark:text-sky-400"
                        >
                          <span>{user.name || user.id}</span>
                          <button
                            type="button"
                            onClick={() => removeEmbyBinding(drawerState.index, user.id)}
                            className="opacity-70 hover:text-destructive hover:opacity-100"
                            title="解除绑定"
                          >
                            <X className="h-3 w-3" />
                          </button>
                        </span>
                      ))}
                      {drawerAvailableUsers.map(user => (
                        <button
                          key={user.emby_user_id}
                          type="button"
                          onClick={() => addEmbyBinding(drawerState.index, user.emby_user_id)}
                          className="inline-flex h-6 items-center gap-1 rounded-full border border-dashed border-border px-2.5 text-xs text-muted-foreground transition-colors hover:border-primary/40 hover:bg-primary/10 hover:text-primary"
                        >
                          <Plus className="h-3 w-3" />
                          {user.display_name || user.emby_user_name || user.emby_user_id}
                        </button>
                      ))}
                      {drawerBoundUsers.length === 0 && drawerAvailableUsers.length === 0 && (
                        <span className="text-xs text-muted-foreground">未加载到 Emby 用户</span>
                      )}
                    </div>
                  </div>
                </>
              )}

              {testResults[drawerState.index] && (
                <div className={`rounded-xl border px-3 py-2 text-xs ${
                  testResults[drawerState.index].ok
                    ? "border-success/30 bg-success/10 text-success"
                    : "border-destructive/30 bg-destructive/10 text-destructive"
                }`}>
                  {testResults[drawerState.index].message}
                </div>
              )}
            </div>

            {/* Drawer Footer */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/80 bg-muted/30 px-4 py-2.5 pb-[calc(0.625rem+env(safe-area-inset-bottom,0px))]">
              <Button
                variant="ghost"
                size="xs"
                onClick={() => removeInstance(drawerState.index)}
                className="text-destructive hover:bg-destructive/10 hover:text-destructive"
              >
                <Trash2 className="h-3.5 w-3.5" />
                删除实例
              </Button>
              <div className="ml-auto flex items-center gap-1.5">
                <Button
                  variant="outline"
                  size="xs"
                  disabled={testingIndex === drawerState.index}
                  onClick={() => void testInstance(drawerState.index)}
                  className="border-primary/30 bg-primary/10 text-primary hover:bg-primary/15"
                >
                  {testingIndex === drawerState.index ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <PlugZap className="h-3.5 w-3.5" />}
                  立即测试连接
                </Button>
                <Button size="xs" onClick={() => setDrawerState(null)}>
                  完成
                </Button>
              </div>
            </div>
          </aside>
        </div>,
        document.body
      )}

      <PluginActionModal
        open={Boolean(pendingAction)}
        pluginId={pendingAction ? (normalizePluginType(pendingAction.inst.type) || pendingAction.inst.type) : ""}
        instanceName={pendingAction?.inst.name || ""}
        action={pendingAction?.action || null}
        running={Boolean(pendingAction && runningActionKey === `${pendingAction.inst.id}:${pendingAction.action.id}`)}
        onClose={() => setPendingAction(null)}
        onSubmit={params => {
          if (pendingAction) {
            void executeActionRequest(pendingAction.inst, pendingAction.action, params)
          }
        }}
      />

      <PluginAuthModal
        open={Boolean(pendingAuth)}
        pluginId={pendingAuth?.pluginId || ""}
        flow={pendingAuth?.flow || null}
        startParams={pendingAuth ? buildAuthStartParams(instances[pendingAuth.index]) : undefined}
        onClose={() => setPendingAuth(null)}
        onCompleted={result => {
          if (pendingAuth) {
            applyAuthResultToInstance(pendingAuth.index, result)
          }
        }}
      />

      <Dialog open={Boolean(actionResultModal)} onOpenChange={open => { if (!open) setActionResultModal(null) }}>
        <DialogContent className="bg-card sm:max-w-lg max-h-[85dvh] overflow-y-auto">
          {actionResultModal && (
            <>
              <DialogHeader>
                <DialogTitle>{actionResultModal.title}</DialogTitle>
                <DialogDescription>
                  {actionResultModal.instanceName} · {actionResultModal.message}
                </DialogDescription>
              </DialogHeader>
              <div className="space-y-2 py-2">
                {Object.entries(actionResultModal.data).map(([key, val]) => {
                  const formatted = formatActionValue(key, val)
                  const isComplex = typeof val === "object" && val !== null
                  return (
                    <div key={key} className="rounded-lg border border-border/70 bg-muted/35 px-3 py-2">
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono text-[11px] font-medium text-muted-foreground">{key}</span>
                        <Button
                          variant="ghost"
                          size="xs"
                          className="h-6 px-1.5 text-[11px]"
                          onClick={() => {
                            void copyText(typeof val === "string" || typeof val === "number" ? String(val) : formatted)
                            onNotify("success", `已复制 ${key}`)
                          }}
                        >
                          <Copy className="h-3 w-3" />
                          复制
                        </Button>
                      </div>
                      {isComplex ? (
                        <pre className="mt-1.5 max-h-48 overflow-auto rounded bg-background/80 p-2 font-mono text-[11px] text-foreground">
                          {formatted}
                        </pre>
                      ) : (
                        <div className="mt-1 break-all font-mono text-xs text-foreground">{formatted}</div>
                      )}
                    </div>
                  )
                })}
              </div>
              <DialogFooter>
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    void copyText(JSON.stringify(actionResultModal.data, null, 2))
                    onNotify("success", "已复制完整结果 JSON")
                  }}
                >
                  <Copy className="h-3.5 w-3.5" />
                  复制全部 JSON
                </Button>
                <Button size="sm" onClick={() => setActionResultModal(null)}>
                  关闭
                </Button>
              </DialogFooter>
            </>
          )}
        </DialogContent>
      </Dialog>

      <Dialog open={Boolean(sandboxTarget)} onOpenChange={open => { if (!open) setSandboxTarget(null) }}>
        <DialogContent className="max-w-4xl border-0 bg-transparent p-0 shadow-none">
          {sandboxTarget && (
            <PluginSandboxFrame
              pluginId={sandboxTarget.pluginId}
              instanceId={sandboxTarget.instanceId}
              manifest={sandboxTarget.manifest}
              title={sandboxTarget.title}
              onClose={() => setSandboxTarget(null)}
            />
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}
