import { type ReactNode, useCallback, useEffect, useMemo, useState } from "react"
import {
  Activity,
  AppWindow,
  CalendarCheck,
  Check,
  Copy,
  Database,
  Globe,
  ListFilter,
  Plus,
  QrCode,
  RefreshCw,
  Rss,
  Search,
  Trash2,
} from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { AdvancedSection } from "@/components/ui/advanced-section"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import SlidePanel from "@/components/SlidePanel"
import PluginAuthModal from "@/components/PluginAuthModal"
import PluginSandboxFrame from "@/components/PluginSandboxFrame"
import PluginSchemaForm from "@/components/PluginSchemaForm"
import {
  PTPolicyDrawer,
  PTPolicySummaryStrip,
  PTSiteCatalogModal,
} from "./PTManagementPanel"
import CustomSiteAdapterDialog, { type CustomPTAdapterView } from "./CustomSiteAdapterDialog"
import {
  DiagnoseResultDialog,
  EngineStatusDialog,
  JoinedTGChannelsDialog,
  TGHistoryIndexDialog,
  type HistoryStatusPayload,
  type JoinedTGChannel,
} from "./SourceAuxDialogs"
import { usePTManagement } from "./usePTManagement"
import type {
  PluginAuthFlowSpec,
  PluginDescriptor,
  PluginInstance,
  PTSiteCatalogItem,
  SourceDiagnoseResponse,
  SourceFeedDemand,
} from "./types"

type PluginConfigField = NonNullable<NonNullable<PluginDescriptor["manifest"]["config_schema"]>["fields"]>[number]

type Props = {
  view?: "general" | "pt"
  tabBar?: ReactNode
  onChanged?: () => void
  onCountsChange?: (counts: { general: number; pt: number }) => void
}

const TOP_LEVEL_FIELDS = new Set(["base_url", "token", "username", "password", "root_path", "stream_mode", "insecure_tls"])

// Fields shown on the first screen of the SlidePanel drawer for each source plugin type.
// All remaining manifest fields + host rate-limit tuning are tucked inside <AdvancedSection>.
const PRIMARY_FIELD_KEYS: Record<string, Set<string>> = {
  pansou: new Set(["base_url", "token", "cloud_types"]),
  anime: new Set(["site", "subgroups", "exclude_keywords"]),
  tg: new Set(["channels", "cloud_types"]),
  dian115: new Set(["base_url", "username", "password", "auto_unlock_paid", "daily_point_budget", "signin_mode"]),
  pt: new Set(["site_id", "base_url", "token", "passkey", "rss_url"]),
}

// Telegram private channel / MTProto login fields grouped separately inside an optional collapsible section.
const TG_AUTH_FIELD_KEYS = new Set(["api_id", "api_hash", "token"])

function maskRSSURL(raw: string): string {
  const trimmed = raw.trim()
  if (!trimmed) return ""
  return trimmed.replace(/(passkey=)([^&]+)/i, (_m, prefix: string, val: string) => {
    if (val.length <= 8) return `${prefix}****`
    return `${prefix}${val.slice(0, 4)}****${val.slice(-4)}`
  })
}

function getExtraString(inst: PluginInstance, key: string): string {
  const val = inst.extra?.[key]
  return typeof val === "string" ? val.trim() : ""
}

function animeSiteLabel(site: string): string {
  switch (site.toLowerCase()) {
    case "mikan":
      return "蜜柑计划"
    case "nyaa":
      return "Nyaa"
    case "dmhy":
      return "动漫花园"
    default:
      return site || "动漫 BT"
  }
}

function sourceTypeMeta(type: string) {
  switch (type) {
    case "anime":
      return {
        short: "番",
        label: "动漫 / 公开 BT",
        desc: "内置蜜柑计划、Nyaa、动漫花园，自动免流无 H&R",
        iconClass: "bg-pink-500/12 text-pink-600 dark:text-pink-400",
      }
    case "tg":
      return {
        short: "TG",
        label: "Telegram 频道",
        desc: "公开频道抓取 + MTProto 秒级实时监听与本地历史索引",
        iconClass: "bg-blue-500/12 text-blue-600 dark:text-blue-400",
      }
    case "pansou":
      return {
        short: "盘",
        label: "PanSou 聚合",
        desc: "对接自托管 PanSou，一键聚合多网盘分享资源",
        iconClass: "bg-sky-500/12 text-sky-600 dark:text-sky-400",
      }
    case "dian115":
      return {
        short: "颠",
        label: "颠影 115 影视库",
        desc: "按 TMDB 精准检索 115 分享与离线资源，支持延迟积分解锁与签到",
        iconClass: "bg-violet-500/12 text-violet-600 dark:text-violet-400",
      }
    default:
      return {
        short: type.slice(0, 2).toUpperCase(),
        label: type,
        desc: "外置资源源插件",
        iconClass: "bg-indigo-500/12 text-indigo-600 dark:text-indigo-400",
      }
  }
}

export default function SourcePluginsPanel({ view = "general", tabBar, onChanged, onCountsChange }: Props) {
  const { toast } = useToast()
  const [plugins, setPlugins] = useState<PluginDescriptor[]>([])
  const [instances, setInstances] = useState<PluginInstance[]>([])
  const [feedDemands, setFeedDemands] = useState<SourceFeedDemand[]>([])
  const [loading, setLoading] = useState(true)
  const [togglingId, setTogglingId] = useState("")

  // Filters & search
  const [generalFilter, setGeneralFilter] = useState<"all" | "cloud" | "anime">("all")
  const [generalSearch, setGeneralSearch] = useState("")
  const [ptFilter, setPtFilter] = useState<"all" | "rss_ready" | "rss_pending">("all")
  const [ptSearch, setPtSearch] = useState("")

  // Dialogs & drawers
  const [addPickerOpen, setAddPickerOpen] = useState(false)
  const [engineModalOpen, setEngineModalOpen] = useState(false)
  const [ptCatalogOpen, setPtCatalogOpen] = useState(false)
  const [ptPolicyDrawerOpen, setPtPolicyDrawerOpen] = useState(false)
  const [customAdapterOpen, setCustomAdapterOpen] = useState(false)
  const [sandboxTarget, setSandboxTarget] = useState<{ pluginId: string; instanceId: string; manifest: PluginDescriptor["manifest"]; title: string } | null>(null)

  // Edit / Create SlidePanel state
  const [editOpen, setEditOpen] = useState(false)
  const [selectedPlugin, setSelectedPlugin] = useState<PluginDescriptor | null>(null)
  const [editingId, setEditingId] = useState("")
  const [name, setName] = useState("")
  const [enabled, setEnabled] = useState(true)
  const [minInterval, setMinInterval] = useState("1.5")
  const [jitterRatio, setJitterRatio] = useState("0.2")
  const [fieldValues, setFieldValues] = useState<Record<string, string | number | boolean>>({})
  const [editingHasToken, setEditingHasToken] = useState(false)
  const [editingHasPassword, setEditingHasPassword] = useState(false)
  const [editingHasPasskey, setEditingHasPasskey] = useState(false)
  const [editingAutoRSSURL, setEditingAutoRSSURL] = useState("")
  const [discoveringFormRSS, setDiscoveringFormRSS] = useState(false)
  const [discoveringInstanceId, setDiscoveringInstanceId] = useState("")
  const [copiedRSSKey, setCopiedRSSKey] = useState("")
  const [saving, setSaving] = useState(false)

  const [authModalFlow, setAuthModalFlow] = useState<PluginAuthFlowSpec | null>(null)
  const [channelPickerOpen, setChannelPickerOpen] = useState(false)
  const [loadingChannels, setLoadingChannels] = useState(false)
  const [joinedChannels, setJoinedChannels] = useState<JoinedTGChannel[]>([])

  const [diagTarget, setDiagTarget] = useState<string>("")
  const [diagResult, setDiagResult] = useState<{ name: string; data: SourceDiagnoseResponse } | null>(null)
  const [checkinTarget, setCheckinTarget] = useState<string>("")

  const [historyTarget, setHistoryTarget] = useState<PluginInstance | null>(null)
  const [historyLoading, setHistoryLoading] = useState(false)
  const [historyBusy, setHistoryBusy] = useState(false)
  const [historyData, setHistoryData] = useState<HistoryStatusPayload | null>(null)
  const [backfillPages, setBackfillPages] = useState("20")
  const [backfillReset, setBackfillReset] = useState(false)
  const [ptCatalogRefreshKey, setPtCatalogRefreshKey] = useState(0)

  const ptState = usePTManagement(ptCatalogRefreshKey)

  const loadSources = useCallback(async () => {
    setLoading(true)
    try {
      const [res, demandRes] = await Promise.all([
        apiFetch("/api/plugins?category=source"),
        apiFetch("/api/subscriptions/feed-demand").catch(() => null),
      ])
      const data = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(data.error || `加载资源源插件失败 (HTTP ${res.status})`)
      }
      setPlugins(data.plugins || [])
      setInstances(data.instances || [])
      if (demandRes && demandRes.ok) {
        const demandData = await demandRes.json().catch(() => ({}))
        setFeedDemands(Array.isArray(demandData.sources) ? demandData.sources : [])
      }
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "加载资源源插件失败") })
    } finally {
      setLoading(false)
    }
  }, [toast])

  const feedDemandById = useMemo(() => {
    const map = new Map<string, SourceFeedDemand>()
    for (const d of feedDemands) {
      map.set(d.source_id, d)
    }
    return map
  }, [feedDemands])

  useEffect(() => {
    void loadSources()
  }, [loadSources])

  const generalInstances = useMemo(() => instances.filter(i => i.type !== "pt"), [instances])
  const ptInstances = useMemo(() => instances.filter(i => i.type === "pt"), [instances])

  useEffect(() => {
    onCountsChange?.({ general: generalInstances.length, pt: ptInstances.length })
  }, [generalInstances.length, ptInstances.length, onCountsChange])

  const generalPlugins = useMemo(() => {
    const order = ["dian115", "anime", "tg", "pansou"]
    return plugins
      .filter(p => p.id !== "pt")
      .sort((a, b) => {
        const ia = order.indexOf(a.id)
        const ib = order.indexOf(b.id)
        return (ia === -1 ? 99 : ia) - (ib === -1 ? 99 : ib)
      })
  }, [plugins])

  const runningEngineCount = useMemo(() => plugins.filter(p => p.running).length, [plugins])

  const pluginById = useMemo(() => {
    const map = new Map<string, PluginDescriptor>()
    for (const p of plugins) {
      map.set(p.id.toLowerCase(), p)
    }
    return map
  }, [plugins])

  const catalogById = useMemo(() => {
    const map = new Map<string, PTSiteCatalogItem>()
    for (const s of ptState.sites) {
      map.set(s.id.toLowerCase(), s)
    }
    return map
  }, [ptState.sites])

  const filteredGeneralInstances = useMemo(() => {
    const q = generalSearch.trim().toLowerCase()
    return generalInstances.filter(inst => {
      if (generalFilter === "anime" && inst.type !== "anime") return false
      if (generalFilter === "cloud" && inst.type === "anime") return false
      if (!q) return true
      const hay = [
        inst.name,
        inst.id,
        inst.type,
        inst.base_url || "",
        getExtraString(inst, "site"),
        getExtraString(inst, "subgroups"),
      ]
        .join(" ")
        .toLowerCase()
      return hay.includes(q)
    })
  }, [generalInstances, generalFilter, generalSearch])

  const filteredPTInstances = useMemo(() => {
    const q = ptSearch.trim().toLowerCase()
    return ptInstances.filter(inst => {
      const siteId = getExtraString(inst, "site_id").toLowerCase()
      const cat = catalogById.get(siteId)
      const ptDriver = getExtraString(inst, "driver") || (siteId === "mteam" ? "mteam_api" : "nexusphp")
      const isApi = ptDriver === "mteam_api" || cat?.auth_type === "apikey"
      const customRSS = getExtraString(inst, "rss_url")
      const autoRSS = getExtraString(inst, "auto_rss_url")
      const hasPasskey = Boolean(getExtraString(inst, "passkey"))
      const rssReady = isApi || Boolean(customRSS || autoRSS || hasPasskey)

      if (ptFilter === "rss_ready" && !rssReady) return false
      if (ptFilter === "rss_pending" && rssReady) return false
      if (!q) return true
      const hay = [inst.name, inst.id, siteId, inst.base_url || "", cat?.base_url || "", cat?.name || ""]
        .join(" ")
        .toLowerCase()
      return hay.includes(q)
    })
  }, [ptInstances, ptFilter, ptSearch, catalogById])

  const openCreateModal = (plugin: PluginDescriptor) => {
    setAddPickerOpen(false)
    setSelectedPlugin(plugin)
    setEditingId("")
    setEditingHasToken(false)
    setEditingHasPassword(false)
    setEditingHasPasskey(false)
    setEditingAutoRSSURL("")
    setName(`${plugin.manifest.display_name}`)
    setEnabled(true)
    setMinInterval(String(plugin.manifest.default_policy?.min_interval_sec ?? 1.5))
    setJitterRatio(String(plugin.manifest.default_policy?.jitter_ratio ?? 0.2))
    const defaults: Record<string, string | number | boolean> = {}
    for (const f of plugin.manifest.config_schema?.fields || []) {
      defaults[f.key] = f.default !== undefined ? f.default : f.type === "boolean" ? false : ""
    }
    setFieldValues(defaults)
    setEditOpen(true)
  }

  const openEditModal = (inst: PluginInstance) => {
    const plug = plugins.find(p => p.id === inst.type) || null
    setSelectedPlugin(plug)
    setEditingId(inst.id)
    setEditingHasToken(Boolean(inst.token))
    setEditingHasPassword(Boolean(inst.password))
    setEditingHasPasskey(Boolean(getExtraString(inst, "passkey")))
    setEditingAutoRSSURL(getExtraString(inst, "auto_rss_url"))
    setName(inst.name)
    setEnabled(inst.enabled)
    setMinInterval(String(inst.host_policy?.min_interval_sec ?? plug?.manifest.default_policy?.min_interval_sec ?? 1.5))
    setJitterRatio(String(inst.host_policy?.jitter_ratio ?? plug?.manifest.default_policy?.jitter_ratio ?? 0.2))
    const vals: Record<string, string | number | boolean> = {}
    for (const f of plug?.manifest.config_schema?.fields || []) {
      if (f.key === "base_url") vals[f.key] = inst.base_url || ""
      else if (f.key === "token" || f.key === "password" || f.key === "passkey") vals[f.key] = ""
      else if (f.key === "username") vals[f.key] = inst.username || ""
      else if (f.key === "root_path") vals[f.key] = inst.root_path || ""
      else if (f.key === "stream_mode") vals[f.key] = inst.stream_mode || ""
      else if (f.key === "insecure_tls") vals[f.key] = Boolean(inst.insecure_tls)
      else {
        const raw = inst.extra?.[f.key]
        vals[f.key] = raw !== undefined ? (raw as string | number | boolean) : (f.default ?? "")
      }
    }
    setFieldValues(vals)
    setEditOpen(true)
  }

  const handleSelectPTSitePreset = (site: PTSiteCatalogItem) => {
    if (site.configured && site.instance_id) {
      const existing = instances.find(inst => inst.id === site.instance_id)
      if (existing) {
        openEditModal(existing)
        return
      }
    }
    const ptPlugin = plugins.find(p => p.id === "pt")
    if (!ptPlugin) {
      toast({
        variant: "error",
        text: "未检测到 hexgate-source-pt 插件，请先运行 make build-sources 构建 PT 源插件",
      })
      return
    }
    setSelectedPlugin(ptPlugin)
    setEditingId("")
    setEditingHasToken(false)
    setEditingHasPassword(false)
    setEditingHasPasskey(false)
    setEditingAutoRSSURL("")
    setName(site.name || site.id)
    setEnabled(true)
    setMinInterval(String(site.min_interval_sec ?? ptPlugin.manifest.default_policy?.min_interval_sec ?? 3))
    setJitterRatio(String(ptPlugin.manifest.default_policy?.jitter_ratio ?? 0.25))
    const defaults: Record<string, string | number | boolean> = {}
    for (const f of ptPlugin.manifest.config_schema?.fields || []) {
      defaults[f.key] = f.default !== undefined ? f.default : f.type === "boolean" ? false : ""
    }
    defaults.site_id = site.id
    defaults.driver = site.driver || "nexusphp"
    defaults.base_url = site.base_url || ""
    defaults.api_url = site.api_url || ""
    setFieldValues(defaults)
    setEditOpen(true)
  }

  const handleCreateInstanceFromAdapter = (adapter: CustomPTAdapterView) => {
    const ptPlugin = plugins.find(p => p.id === "pt")
    if (!ptPlugin) {
      toast({
        variant: "error",
        text: "未检测到 hexgate-source-pt 插件，请先运行 make build-sources 构建 PT 源插件",
      })
      return
    }
    setCustomAdapterOpen(false)
    setSelectedPlugin(ptPlugin)
    setEditingId("")
    setEditingHasToken(false)
    setEditingHasPassword(false)
    setEditingHasPasskey(false)
    setEditingAutoRSSURL("")
    setName(adapter.name || adapter.id)
    setEnabled(true)
    setMinInterval(String(ptPlugin.manifest.default_policy?.min_interval_sec ?? 3))
    setJitterRatio(String(ptPlugin.manifest.default_policy?.jitter_ratio ?? 0.25))
    const defaults: Record<string, string | number | boolean> = {}
    for (const f of ptPlugin.manifest.config_schema?.fields || []) {
      defaults[f.key] = f.default !== undefined ? f.default : f.type === "boolean" ? false : ""
    }
    defaults.site_id = adapter.id
    defaults.driver = "custom_script"
    defaults.base_url = adapter.domains?.[0] ? `https://${adapter.domains[0]}` : ""
    setFieldValues(defaults)
    setEditOpen(true)
  }

  const toggleInstanceEnabled = async (inst: PluginInstance, nextEnabled: boolean) => {
    setTogglingId(inst.id)
    try {
      const cleanExtra: Record<string, unknown> = { ...(inst.extra || {}) }
      if ("passkey" in cleanExtra) {
        cleanExtra.passkey = ""
      }
      const payload: Record<string, unknown> = {
        id: inst.id,
        name: inst.name,
        category: inst.category || "source",
        type: inst.type,
        enabled: nextEnabled,
        base_url: inst.base_url || "",
        root_path: inst.root_path || "",
        username: inst.username || "",
        stream_mode: inst.stream_mode || "",
        insecure_tls: Boolean(inst.insecure_tls),
        host_policy: inst.host_policy || {},
        extra: cleanExtra,
      }
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}`,
        { method: "PUT", body: JSON.stringify(payload) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "切换启用状态失败")
      }
      setInstances(prev => prev.map(x => (x.id === inst.id ? { ...x, enabled: nextEnabled } : x)))
      setPtCatalogRefreshKey(k => k + 1)
      toast({ variant: "success", text: `${inst.name} 已${nextEnabled ? "启用" : "停用"}` })
      onChanged?.()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "切换启用状态失败") })
    } finally {
      setTogglingId("")
    }
  }

  const saveInstance = async () => {
    if (!selectedPlugin) return
    if (!name.trim()) {
      toast({ variant: "error", text: "实例名称不能为空" })
      return
    }
    setSaving(true)
    try {
      const extra: Record<string, unknown> = {}
      const payload: Record<string, unknown> = {
        id: editingId || undefined,
        name: name.trim(),
        category: "source",
        type: selectedPlugin.id,
        enabled,
        host_policy: {
          min_interval_sec: Number(minInterval) || 1.5,
          jitter_ratio: Number(jitterRatio) || 0.2,
          max_concurrent: 2,
        },
        extra,
      }
      for (const f of selectedPlugin.manifest.config_schema?.fields || []) {
        const v = fieldValues[f.key]
        if (TOP_LEVEL_FIELDS.has(f.key)) {
          if (f.type === "password" && v === "") continue
          payload[f.key] = v
        } else {
          extra[f.key] = f.type === "number" ? Number(v) || 0 : v
        }
      }
      const endpoint = editingId
        ? `/api/plugins/${encodeURIComponent(selectedPlugin.id)}/instances/${encodeURIComponent(editingId)}`
        : `/api/plugins/${encodeURIComponent(selectedPlugin.id)}/instances`
      const res = await apiFetch(endpoint, {
        method: editingId ? "PUT" : "POST",
        body: JSON.stringify(payload),
      })
      const savedJson = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(savedJson.error || "保存资源源失败")
      }
      const savedAutoRSS =
        selectedPlugin.id === "pt" && typeof savedJson?.instance?.extra?.auto_rss_url === "string"
          ? savedJson.instance.extra.auto_rss_url.trim()
          : ""
      toast({
        variant: "success",
        text: savedAutoRSS ? "资源源实例已保存，并已自动生成 RSS 链接" : "资源源实例已保存",
      })
      setEditOpen(false)
      await loadSources()
      setPtCatalogRefreshKey(k => k + 1)
      onChanged?.()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "保存失败") })
    } finally {
      setSaving(false)
    }
  }

  const copyRSSLink = async (key: string, url: string) => {
    const trimmed = url.trim()
    if (!trimmed) return
    try {
      await navigator.clipboard.writeText(trimmed)
      setCopiedRSSKey(key)
      toast({ variant: "success", text: "已复制 RSS 链接到剪贴板" })
      window.setTimeout(() => {
        setCopiedRSSKey(prev => (prev === key ? "" : prev))
      }, 2000)
    } catch {
      toast({ variant: "error", text: "复制失败，请手动复制" })
    }
  }

  const discoverInstanceRSS = async (inst: PluginInstance) => {
    setDiscoveringInstanceId(inst.id)
    try {
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}/actions/discover_rss`,
        { method: "POST", body: JSON.stringify({ params: { force: true } }) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok || json.ok === false) {
        throw new Error(json.error || json.message || `提取 RSS 失败 (HTTP ${res.status})`)
      }
      toast({ variant: "success", text: json.message || "已提取 Passkey 并生成自动 RSS 链接" })
      await loadSources()
      setPtCatalogRefreshKey(k => k + 1)
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "提取 RSS 失败") })
    } finally {
      setDiscoveringInstanceId("")
    }
  }

  const discoverFormRSS = async () => {
    if (!selectedPlugin || selectedPlugin.id !== "pt") return
    const formToken = String(fieldValues.token ?? "").trim()
    const formPasskey = String(fieldValues.passkey ?? "").trim()
    const useSavedInstance = Boolean(editingId) && formToken === "" && formPasskey === ""
    if (!useSavedInstance && formToken === "" && formPasskey === "") {
      toast({ variant: "error", text: "请先填写 Cookie 或 Passkey，再提取自动 RSS" })
      return
    }
    setDiscoveringFormRSS(true)
    try {
      const res = useSavedInstance
        ? await apiFetch(
            `/api/plugins/pt/instances/${encodeURIComponent(editingId)}/actions/discover_rss`,
            { method: "POST", body: JSON.stringify({ params: { force: true } }) },
          )
        : await apiFetch("/api/plugins/pt/actions/discover_rss", {
            method: "POST",
            body: JSON.stringify({
              params: {
                name: name.trim(),
                site_id: String(fieldValues.site_id ?? "").trim(),
                driver: String(fieldValues.driver ?? "nexusphp").trim(),
                base_url: String(fieldValues.base_url ?? "").trim(),
                api_url: String(fieldValues.api_url ?? "").trim(),
                token: formToken,
                passkey: formPasskey,
                rss_url: String(fieldValues.rss_url ?? "").trim(),
                feed_mode: String(fieldValues.feed_mode ?? "auto").trim(),
                auto_confirm_announcement: fieldValues.auto_confirm_announcement !== false,
                user_agent: String(fieldValues.user_agent ?? "").trim(),
                site_config_yaml: String(fieldValues.site_config_yaml ?? ""),
              },
            }),
          })
      const json = await res.json().catch(() => ({}))
      if (!res.ok || json.ok === false) {
        throw new Error(json.error || json.message || `提取 RSS 失败 (HTTP ${res.status})`)
      }
      const data = (json.data || {}) as Record<string, unknown>
      const pk = typeof data.passkey === "string" ? data.passkey.trim() : ""
      const autoURL = typeof data.auto_rss_url === "string" ? data.auto_rss_url.trim() : ""
      if (pk) {
        if (!useSavedInstance) {
          setFieldValues(prev => ({ ...prev, passkey: pk }))
        }
        setEditingHasPasskey(true)
      }
      if (autoURL) {
        setEditingAutoRSSURL(autoURL)
      }
      toast({
        variant: "success",
        text: json.message || (autoURL ? "已自动提取 Passkey 并生成 RSS 链接" : "探测完成"),
      })
      if (useSavedInstance) {
        await loadSources()
        setPtCatalogRefreshKey(k => k + 1)
      }
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "自动提取 RSS 失败") })
    } finally {
      setDiscoveringFormRSS(false)
    }
  }

  const deleteInstanceById = async (type: string, id: string, label: string) => {
    if (!window.confirm(`确定删除资源源「${label}」吗？`)) return
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(type)}/instances/${encodeURIComponent(id)}`, {
        method: "DELETE",
      })
      if (!res.ok) throw new Error("删除失败")
      toast({ variant: "success", text: `已删除源实例 ${label}` })
      setEditOpen(false)
      await loadSources()
      setPtCatalogRefreshKey(k => k + 1)
      onChanged?.()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "删除失败") })
    }
  }

  const runDiagnose = async (inst: PluginInstance) => {
    setDiagTarget(inst.id)
    try {
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}/diagnose`,
        { method: "POST" },
      )
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "体检请求失败")
      setDiagResult({ name: inst.name, data })
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "源站体检失败") })
    } finally {
      setDiagTarget("")
    }
  }

  const existingChannelSet = useMemo(() => {
    const raw = String(fieldValues.channels ?? "")
    const parts = raw
      .split(/[,;\n，]+/)
      .map(s => s.trim().toLowerCase())
      .filter(Boolean)
    return new Set(parts)
  }, [fieldValues.channels])

  const openAuthWizard = (flow: PluginAuthFlowSpec) => {
    if (!selectedPlugin) return
    if (selectedPlugin.id === "tg") {
      const apiId = Number(fieldValues.api_id) || 0
      const apiHash = String(fieldValues.api_hash ?? "").trim()
      if (apiId <= 0 || !apiHash) {
        toast({ variant: "error", text: "请先填写 Telegram API ID 和 API Hash（在 my.telegram.org 申请）" })
        return
      }
    }
    setAuthModalFlow(flow)
  }

  const fetchJoinedChannels = async () => {
    if (!selectedPlugin) return
    const formToken = String(fieldValues.token ?? "").trim()
    const apiId = Number(fieldValues.api_id) || 0
    const apiHash = String(fieldValues.api_hash ?? "").trim()
    const proxyUrl = String(fieldValues.proxy_url ?? "").trim()

    let endpoint: string
    let params: Record<string, unknown>
    if (formToken) {
      if (apiId <= 0 || !apiHash) {
        toast({ variant: "error", text: "请先填写 API ID 和 API Hash" })
        return
      }
      endpoint = `/api/plugins/${encodeURIComponent(selectedPlugin.id)}/actions/list_channels`
      params = { api_id: apiId, api_hash: apiHash, token: formToken, proxy_url: proxyUrl }
    } else if (editingId && editingHasToken) {
      endpoint = `/api/plugins/${encodeURIComponent(selectedPlugin.id)}/instances/${encodeURIComponent(editingId)}/actions/list_channels`
      params = {}
    } else {
      toast({ variant: "error", text: "请先完成 Telegram 扫码登录（或填入 Session）后再读取已加入频道" })
      return
    }

    setLoadingChannels(true)
    try {
      const res = await apiFetch(endpoint, { method: "POST", body: JSON.stringify({ params }) })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(data.error || "拉取已加入频道失败")
      }
      const list = (data.data?.channels || []) as JoinedTGChannel[]
      setJoinedChannels(list)
      setChannelPickerOpen(true)
      if (list.length === 0) {
        toast({ variant: "info", text: "当前账号未发现已加入的频道或群组" })
      }
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "读取已加入频道失败") })
    } finally {
      setLoadingChannels(false)
    }
  }

  const appendPickedChannels = (pickedTargets: string[]) => {
    if (pickedTargets.length === 0) return
    const existing = String(fieldValues.channels ?? "")
      .split(/[,;\n，]+/)
      .map(s => s.trim())
      .filter(Boolean)
    const seen = new Set(existing.map(s => s.toLowerCase()))
    const merged = [...existing]
    let added = 0
    for (const target of pickedTargets) {
      const key = target.trim().toLowerCase()
      if (!key || seen.has(key)) continue
      seen.add(key)
      merged.push(target.trim())
      added++
    }
    setFieldValues(prev => ({ ...prev, channels: merged.join(",") }))
    toast({ variant: "success", text: added > 0 ? `已追加 ${added} 个频道到频道列表` : "所选频道均已在列表中" })
  }

  const pluginSupportsHistory = useCallback(
    (pluginType: string) => {
      const plug = plugins.find(p => p.id === pluginType)
      return Boolean(plug?.manifest.actions?.some(a => a.id === "history_status"))
    },
    [plugins],
  )

  const pluginSupportsCheckin = useCallback(
    (pluginType: string) => {
      const plug = plugins.find(p => p.id === pluginType)
      return Boolean(plug?.manifest.actions?.some(a => a.id === "checkin"))
    },
    [plugins],
  )

  const runCheckin = async (inst: PluginInstance) => {
    setCheckinTarget(inst.id)
    try {
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}/actions/checkin`,
        { method: "POST", body: JSON.stringify({}) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || `签到失败 (HTTP ${res.status})`)
      }
      toast({ variant: "success", text: json.message || "签到成功" })
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "签到失败") })
    } finally {
      setCheckinTarget("")
    }
  }

  const fetchHistoryStatus = useCallback(
    async (inst: PluginInstance, silent = false) => {
      if (!silent) setHistoryLoading(true)
      try {
        const res = await apiFetch(
          `/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}/actions/history_status`,
          { method: "POST", body: JSON.stringify({}) },
        )
        const json = await res.json().catch(() => ({}))
        if (!res.ok) {
          throw new Error(json.error || `读取历史索引状态失败 (HTTP ${res.status})`)
        }
        const payload = (json.data || {}) as HistoryStatusPayload
        setHistoryData(payload)
        if (!silent && payload.default_backfill_pages && payload.default_backfill_pages > 0) {
          setBackfillPages(String(payload.default_backfill_pages))
        }
      } catch (err) {
        if (!silent) {
          toast({ variant: "error", text: getErrorMessage(err, "读取历史索引状态失败") })
        }
      } finally {
        if (!silent) setHistoryLoading(false)
      }
    },
    [toast],
  )

  const openHistoryDialog = (inst: PluginInstance) => {
    setHistoryTarget(inst)
    setHistoryData(null)
    setBackfillReset(false)
    void fetchHistoryStatus(inst, false)
  }

  useEffect(() => {
    if (!historyTarget) return
    const isBackfilling = Boolean(historyData?.backfill?.running)
    const isRealtimeActive = Boolean(
      historyData?.realtime?.enabled &&
      historyData.realtime.state !== "stopped" &&
      historyData.realtime.state !== "disabled",
    )
    if (!isBackfilling && !isRealtimeActive) return
    const intervalMs = isBackfilling ? 2000 : 4000
    const timer = window.setInterval(() => {
      void fetchHistoryStatus(historyTarget, true)
    }, intervalMs)
    return () => window.clearInterval(timer)
  }, [historyTarget, historyData?.backfill?.running, historyData?.realtime?.enabled, historyData?.realtime?.state, fetchHistoryStatus])

  const startHistoryBackfill = async () => {
    if (!historyTarget) return
    setHistoryBusy(true)
    try {
      const pages = Math.max(1, Math.min(200, Number(backfillPages) || 20))
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(historyTarget.type)}/instances/${encodeURIComponent(historyTarget.id)}/actions/start_backfill`,
        { method: "POST", body: JSON.stringify({ max_pages: pages, reset: backfillReset }) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(json.error || `启动历史回溯失败 (HTTP ${res.status})`)
      toast({ variant: "success", text: json.message || "已启动后台历史回溯" })
      await fetchHistoryStatus(historyTarget, true)
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "启动历史回溯失败") })
    } finally {
      setHistoryBusy(false)
    }
  }

  const stopHistoryBackfill = async () => {
    if (!historyTarget) return
    setHistoryBusy(true)
    try {
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(historyTarget.type)}/instances/${encodeURIComponent(historyTarget.id)}/actions/stop_backfill`,
        { method: "POST", body: JSON.stringify({}) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(json.error || `停止回溯失败 (HTTP ${res.status})`)
      toast({ variant: "info", text: json.message || "已发送停止信号" })
      await fetchHistoryStatus(historyTarget, true)
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "停止回溯失败") })
    } finally {
      setHistoryBusy(false)
    }
  }

  const clearHistoryIndex = async () => {
    if (!historyTarget) return
    if (!window.confirm(`确定清空「${historyTarget.name}」的本地历史索引记录与回溯游标吗？`)) return
    setHistoryBusy(true)
    try {
      const res = await apiFetch(
        `/api/plugins/${encodeURIComponent(historyTarget.type)}/instances/${encodeURIComponent(historyTarget.id)}/actions/clear_history`,
        { method: "POST", body: JSON.stringify({ all: false }) },
      )
      const json = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(json.error || `清空历史索引失败 (HTTP ${res.status})`)
      toast({ variant: "success", text: json.message || "已清空本地历史索引" })
      await fetchHistoryStatus(historyTarget, true)
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "清空历史索引失败") })
    } finally {
      setHistoryBusy(false)
    }
  }

  // Split manifest config fields into primary vs TG auth vs advanced
  const groupedFormFields = useMemo(() => {
    const allFields = selectedPlugin?.manifest.config_schema?.fields || []
    const pluginId = selectedPlugin?.id || ""
    const primarySet = PRIMARY_FIELD_KEYS[pluginId]

    const primary: PluginConfigField[] = []
    const tgAuth: PluginConfigField[] = []
    const advanced: PluginConfigField[] = []

    allFields.forEach((f, idx) => {
      if (pluginId === "tg" && TG_AUTH_FIELD_KEYS.has(f.key)) {
        tgAuth.push(f)
      } else if (primarySet) {
        if (primarySet.has(f.key) || f.required) {
          primary.push(f)
        } else {
          advanced.push(f)
        }
      } else if (f.required || idx < 4) {
        primary.push(f)
      } else {
        advanced.push(f)
      }
    })
    return { primary, tgAuth, advanced }
  }, [selectedPlugin])

  const renderConfigField = (f: PluginConfigField) => (
    <div key={f.key} className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <Label className="text-xs">
          {f.label}
          {f.required ? <span className="ml-1 text-rose-500">*</span> : null}
        </Label>
        {f.key === "token" && editingHasToken && String(fieldValues.token ?? "") === "" && (
          <span className="text-[11px] text-emerald-600 dark:text-emerald-400">已保存（留空不变）</span>
        )}
        {f.key === "password" && editingHasPassword && String(fieldValues.password ?? "") === "" && (
          <span className="text-[11px] text-emerald-600 dark:text-emerald-400">已保存（留空不变）</span>
        )}
        {f.key === "passkey" && editingHasPasskey && String(fieldValues.passkey ?? "") === "" && (
          <span className="text-[11px] text-emerald-600 dark:text-emerald-400">已保存（留空不变）</span>
        )}
      </div>
      {f.type === "select" ? (
        <select
          className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
          value={String(fieldValues[f.key] ?? f.default ?? "")}
          onChange={e => setFieldValues(prev => ({ ...prev, [f.key]: e.target.value }))}
        >
          {(f.options || []).map(opt => (
            <option key={opt} value={opt}>{opt}</option>
          ))}
        </select>
      ) : f.type === "boolean" ? (
        <div className="pt-0.5">
          <Switch
            checked={Boolean(fieldValues[f.key])}
            onCheckedChange={checked => setFieldValues(prev => ({ ...prev, [f.key]: checked }))}
          />
        </div>
      ) : f.type === "textarea" ? (
        <Textarea
          rows={3}
          className="min-h-[72px] font-mono text-xs"
          placeholder={f.placeholder}
          value={String(fieldValues[f.key] ?? "")}
          onChange={e => setFieldValues(prev => ({ ...prev, [f.key]: e.target.value }))}
        />
      ) : (
        <Input
          type={f.type === "password" ? "password" : f.type === "number" ? "number" : "text"}
          placeholder={f.placeholder}
          value={String(fieldValues[f.key] ?? "")}
          onChange={e => setFieldValues(prev => ({ ...prev, [f.key]: e.target.value }))}
        />
      )}
      {f.presets && f.presets.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5 pt-1">
          <span className="text-[11px] text-muted-foreground">推荐：</span>
          {f.presets.map(preset => {
            const active = String(fieldValues[f.key] ?? "").trim() === preset.value.trim()
            return (
              <Button
                key={preset.label}
                type="button"
                size="sm"
                variant={active ? "default" : "outline"}
                className="h-6 px-2 text-[11px]"
                title={preset.description || preset.value}
                onClick={() => setFieldValues(prev => ({ ...prev, [f.key]: preset.value }))}
              >
                {preset.label}
              </Button>
            )
          })}
        </div>
      )}
      {f.help && <p className="text-[11px] text-muted-foreground">{f.help}</p>}
    </div>
  )

  const hasTGAuthConfigured =
    selectedPlugin?.id === "tg" &&
    (editingHasToken ||
      String(fieldValues.token ?? "").trim() !== "" ||
      Number(fieldValues.api_id) > 0)

  return (
    <div className="space-y-4">
      {/* Unified Top Bar: Tab Switcher on Left, Engine Status Pill + Single Primary CTA on Right */}
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="min-w-0">{tabBar}</div>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            onClick={() => setEngineModalOpen(true)}
            className="inline-flex h-8 items-center gap-1.5 rounded-full border border-border bg-card px-3 text-xs text-muted-foreground transition-colors hover:border-border/80 hover:bg-muted/50 hover:text-foreground cursor-pointer"
            title="查看外置源插件引擎运行状态"
          >
            <span
              className={`h-2 w-2 rounded-full ${
                plugins.length > 0 && runningEngineCount === plugins.length
                  ? "bg-emerald-500"
                  : runningEngineCount > 0
                    ? "bg-amber-500"
                    : "bg-muted-foreground/50"
              }`}
            />
            <span>
              {loading ? "检测引擎..." : `${runningEngineCount}/${plugins.length} 引擎`}
            </span>
          </button>

          {view === "pt" ? (
            <Button
              type="button"
              size="sm"
              className="h-8 text-xs"
              onClick={() => setPtCatalogOpen(true)}
            >
              <Plus className="mr-1 h-3.5 w-3.5" />
              接入 PT 站点
            </Button>
          ) : (
            <Button
              type="button"
              size="sm"
              className="h-8 text-xs"
              onClick={() => setAddPickerOpen(true)}
            >
              <Plus className="mr-1 h-3.5 w-3.5" />
              添加资源源
            </Button>
          )}
        </div>
      </div>

      {/* VIEW 1: 网盘与动漫源 */}
      {view === "general" && (
        <Card className="overflow-hidden">
          <CardHeader className="border-b border-border pb-3">
            <div className="flex flex-wrap items-center justify-between gap-2.5">
              <div>
                <CardTitle className="text-sm font-semibold">已接入资源源</CardTitle>
                <CardDescription className="text-xs">
                  启用的实例自动参与轮询、主动搜源与分享失效换链
                </CardDescription>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <div className="flex items-center gap-1">
                  {(
                    [
                      { id: "all", label: "全部" },
                      { id: "cloud", label: "网盘源" },
                      { id: "anime", label: "动漫 BT" },
                    ] as const
                  ).map(opt => (
                    <button
                      key={opt.id}
                      type="button"
                      onClick={() => setGeneralFilter(opt.id)}
                      className={`h-7 rounded-lg border px-2.5 text-xs font-medium transition-colors cursor-pointer ${
                        generalFilter === opt.id
                          ? "border-transparent bg-primary/12 text-primary"
                          : "border-border bg-transparent text-muted-foreground hover:text-foreground"
                      }`}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
                <div className="relative w-full sm:w-auto">
                  <Search className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-muted-foreground" />
                  <Input
                    className="h-8 sm:h-7 w-full sm:w-40 pl-7.5 text-xs"
                    placeholder="搜索名称或站点..."
                    value={generalSearch}
                    onChange={e => setGeneralSearch(e.target.value)}
                  />
                </div>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  className="h-7 w-7"
                  disabled={loading}
                  onClick={() => void loadSources()}
                  title="刷新"
                >
                  <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
                </Button>
              </div>
            </div>
          </CardHeader>

          <CardContent className="p-0">
            {generalInstances.length === 0 ? (
              <div className="p-5">
                <p className="mb-3 text-center text-xs text-muted-foreground">
                  尚未配置网盘或动漫公开 BT 资源源，选择一个常用源快速开始：
                </p>
                {generalPlugins.length === 0 ? (
                  <p className="py-4 text-center text-xs text-muted-foreground">
                    未发现外置源插件二进制，请先运行 <code className="rounded bg-muted px-1">make build-sources</code>。
                  </p>
                ) : (
                  <div className="grid gap-3 md:grid-cols-3">
                    {generalPlugins.map(plug => {
                      const meta = sourceTypeMeta(plug.id)
                      return (
                        <button
                          key={plug.id}
                          type="button"
                          onClick={() => openCreateModal(plug)}
                          className="flex flex-col items-start rounded-xl border border-border bg-card p-3.5 text-left transition-colors hover:border-primary/50 hover:bg-muted/30 cursor-pointer"
                        >
                          <div className={`flex h-8 w-8 items-center justify-center rounded-lg text-xs font-bold ${meta.iconClass}`}>
                            {meta.short}
                          </div>
                          <div className="mt-2.5 text-xs font-semibold text-foreground">{meta.label}</div>
                          <p className="mt-1 text-[11px] leading-relaxed text-muted-foreground">{meta.desc}</p>
                        </button>
                      )
                    })}
                  </div>
                )}
              </div>
            ) : filteredGeneralInstances.length === 0 ? (
              <p className="py-10 text-center text-xs text-muted-foreground">没有符合筛选条件的资源源</p>
            ) : (
              <div className="divide-y divide-border">
                {filteredGeneralInstances.map(inst => {
                  const meta = sourceTypeMeta(inst.type)
                  const isAnime = inst.type === "anime"
                  const animeSite = isAnime ? getExtraString(inst, "site") || "mikan" : ""
                  const subgroups = isAnime ? getExtraString(inst, "subgroups") : ""
                  const demand = feedDemandById.get(inst.id)
                  const subtitleParts = [
                    inst.base_url || (isAnime ? animeSiteLabel(animeSite) : ""),
                    subgroups ? `字幕组：${subgroups}` : "",
                    inst.enabled && demand
                      ? demand.should_poll
                        ? "巡检中"
                        : "自动休眠"
                      : "",
                  ].filter(Boolean)

                  return (
                    <div
                      key={inst.id}
                      className={cn(
                        "flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs transition-colors hover:bg-muted/25",
                        !inst.enabled && "opacity-65"
                      )}
                    >
                      <div className="flex min-w-0 flex-1 items-center gap-3">
                        <div className={`flex h-9 w-9 shrink-0 items-center justify-center rounded-xl text-xs font-bold ${meta.iconClass}`}>
                          {meta.short}
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="truncate text-[13px] font-semibold text-foreground">{inst.name}</span>
                            <Badge variant={isAnime ? "blue" : "outline"} className="px-1.5 py-0 text-[10px]">
                              {isAnime ? animeSiteLabel(animeSite) : meta.label}
                            </Badge>
                          </div>
                          <p
                            className="mt-0.5 truncate text-[11px] text-muted-foreground"
                            title={demand?.reason_text || subtitleParts.join(" · ")}
                          >
                            {subtitleParts.join(" · ")}
                          </p>
                        </div>
                      </div>

                      <div className="flex w-full flex-wrap items-center justify-end gap-1.5 sm:w-auto">
                        {pluginById.get(inst.type.toLowerCase())?.manifest.ui_entry?.entry_path && (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-7 px-2 text-xs"
                            onClick={() => {
                              const desc = pluginById.get(inst.type.toLowerCase())
                              if (!desc) return
                              setSandboxTarget({
                                pluginId: desc.id,
                                instanceId: inst.id,
                                manifest: desc.manifest,
                                title: `${inst.name} · ${desc.manifest.ui_entry?.title || "插件界面"}`,
                              })
                            }}
                          >
                            <AppWindow className="mr-1 h-3.5 w-3.5" />
                            {pluginById.get(inst.type.toLowerCase())?.manifest.ui_entry?.title || "插件界面"}
                          </Button>
                        )}
                        {pluginSupportsHistory(inst.type) && (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-7 px-2 text-xs"
                            onClick={() => openHistoryDialog(inst)}
                          >
                            <Database className="mr-1 h-3.5 w-3.5" />
                            索引
                          </Button>
                        )}
                        {pluginSupportsCheckin(inst.type) && (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-7 px-2 text-xs"
                            disabled={checkinTarget === inst.id}
                            onClick={() => void runCheckin(inst)}
                          >
                            <CalendarCheck className="mr-1 h-3.5 w-3.5" />
                            {checkinTarget === inst.id ? "签到中..." : "签到"}
                          </Button>
                        )}
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-7 px-2 text-xs"
                          disabled={diagTarget === inst.id}
                          onClick={() => void runDiagnose(inst)}
                        >
                          <Activity className="mr-1 h-3.5 w-3.5" />
                          {diagTarget === inst.id ? "体检中..." : "体检"}
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          className="h-7 px-2.5 text-xs"
                          onClick={() => openEditModal(inst)}
                        >
                          编辑
                        </Button>
                        <Switch
                          checked={inst.enabled}
                          disabled={togglingId === inst.id}
                          onCheckedChange={checked => void toggleInstanceEnabled(inst, checked)}
                          aria-label={`切换 ${inst.name} 启用状态`}
                        />
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {/* VIEW 2: PT 站点 */}
      {view === "pt" && (
        <div className="space-y-3.5">
          <PTPolicySummaryStrip
            syncConfig={ptState.syncConfig}
            syncLoading={ptState.syncLoading}
            lastReport={ptState.lastReport}
            onOpenDrawer={() => setPtPolicyDrawerOpen(true)}
            onOpenCustomAdapters={() => setCustomAdapterOpen(true)}
          />

          <Card className="overflow-hidden">
            <CardHeader className="border-b border-border pb-3">
              <div className="flex flex-wrap items-center justify-between gap-2.5">
                <div className="flex items-center gap-2">
                  <CardTitle className="text-sm font-semibold">我的 PT 站点</CardTitle>
                  <Badge variant="blue" className="text-[10px]">
                    {ptInstances.length}/{ptState.sites.length || ptInstances.length} 已接入
                  </Badge>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <div className="flex items-center gap-1">
                    {(
                      [
                        { id: "all", label: "全部" },
                        { id: "rss_ready", label: "RSS 就绪" },
                        { id: "rss_pending", label: "待提取" },
                      ] as const
                    ).map(opt => (
                      <button
                        key={opt.id}
                        type="button"
                        onClick={() => setPtFilter(opt.id)}
                        className={`h-7 rounded-lg border px-2.5 text-xs font-medium transition-colors cursor-pointer ${
                          ptFilter === opt.id
                            ? "border-transparent bg-primary/12 text-primary"
                            : "border-border bg-transparent text-muted-foreground hover:text-foreground"
                        }`}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                  <div className="relative w-full sm:w-auto">
                    <Search className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-muted-foreground" />
                    <Input
                      className="h-8 sm:h-7 w-full sm:w-40 pl-7.5 text-xs"
                      placeholder="筛选站点..."
                      value={ptSearch}
                      onChange={e => setPtSearch(e.target.value)}
                    />
                  </div>
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon-sm"
                    className="h-7 w-7"
                    disabled={loading}
                    onClick={() => {
                      void loadSources()
                      void ptState.loadCatalog()
                    }}
                    title="刷新"
                  >
                    <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
                  </Button>
                </div>
              </div>
            </CardHeader>

            <CardContent className="p-0">
              {ptInstances.length === 0 ? (
                <div className="flex flex-col items-center justify-center px-6 py-12 text-center">
                  <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-indigo-500/12 text-indigo-600 dark:text-indigo-400">
                    <Globe className="h-5 w-5" />
                  </div>
                  <p className="mt-3 text-sm font-medium text-foreground">尚未接入任何 PT 站点</p>
                  <p className="mt-1 max-w-md text-xs text-muted-foreground">
                    内置 {ptState.sites.length || 28} 个主流中文 PT 站点预设，可从内置库快速接入或通过 CookieCloud 批量同步。
                  </p>
                  <div className="mt-4 flex flex-wrap items-center gap-2">
                    <Button size="sm" onClick={() => setPtCatalogOpen(true)}>
                      <Plus className="mr-1 h-3.5 w-3.5" />
                      从内置站点库接入
                    </Button>
                    <Button size="sm" variant="outline" onClick={() => setPtPolicyDrawerOpen(true)}>
                      配置 CookieCloud 同步
                    </Button>
                  </div>
                </div>
              ) : filteredPTInstances.length === 0 ? (
                <p className="py-10 text-center text-xs text-muted-foreground">没有符合筛选条件的 PT 站点</p>
              ) : (
                <div className="divide-y divide-border">
                  {filteredPTInstances.map(inst => {
                    const siteId = getExtraString(inst, "site_id").toLowerCase()
                    const cat = catalogById.get(siteId)
                    const ptDriver = getExtraString(inst, "driver") || (siteId === "mteam" ? "mteam_api" : "nexusphp")
                    const isApiKey = ptDriver === "mteam_api" || cat?.auth_type === "apikey"
                    const customRSS = getExtraString(inst, "rss_url")
                    const autoRSS = getExtraString(inst, "auto_rss_url")
                    const hasPasskey = Boolean(getExtraString(inst, "passkey"))
                    const effectiveRSS = customRSS || autoRSS
                    const canDiscoverRSS = !isApiKey && (Boolean(inst.token) || hasPasskey)
                    const displayURL = inst.base_url || cat?.base_url || siteId || inst.id
                    const abbr = (siteId || inst.name).replace(/[^a-zA-Z0-9]/g, "").slice(0, 2).toUpperCase() || "PT"
                    const demand = feedDemandById.get(inst.id)

                    return (
                      <div
                        key={inst.id}
                        className={cn(
                          "flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs transition-colors hover:bg-muted/25",
                          !inst.enabled && "opacity-65"
                        )}
                      >
                        <div className="flex min-w-0 flex-1 items-center gap-3">
                          <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-indigo-500/12 text-xs font-bold text-indigo-600 dark:text-indigo-400">
                            {abbr}
                          </div>
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="truncate text-[13px] font-semibold text-foreground">{inst.name}</span>
                              <Badge variant={isApiKey ? "warning" : "outline"} className="px-1.5 py-0 text-[10px]">
                                {isApiKey ? "API" : "Cookie"}
                              </Badge>
                              {cat?.hr_seed_hours ? (
                                <Badge variant="outline" className="px-1.5 py-0 text-[10px]">
                                  H&amp;R {cat.hr_seed_hours}h
                                </Badge>
                              ) : null}
                            </div>
                            <p
                              className="mt-0.5 truncate text-[11px] text-muted-foreground"
                              title={demand ? `${displayURL} · ${demand.reason_text}` : displayURL}
                            >
                              {displayURL}
                              {inst.enabled && demand
                                ? ` · ${demand.should_poll ? "巡检中" : "休眠中"}`
                                : ""}
                            </p>
                          </div>
                        </div>

                        <div className="flex w-full flex-wrap items-center justify-end gap-1.5 sm:w-auto">
                          {isApiKey ? (
                            <span className="inline-flex h-7 items-center gap-1.5 rounded-lg border border-border bg-muted/30 px-2 text-[11px] text-muted-foreground">
                              <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                              API
                            </span>
                          ) : effectiveRSS ? (
                            <button
                              type="button"
                              onClick={() => void copyRSSLink(inst.id, effectiveRSS)}
                              title={`点击复制：${maskRSSURL(effectiveRSS)}`}
                              className="inline-flex h-7 items-center gap-1.5 rounded-lg border border-border bg-muted/30 px-2 text-[11px] text-foreground transition-colors hover:border-primary/40 hover:bg-muted/60 cursor-pointer"
                            >
                              <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                              <span>RSS</span>
                              {copiedRSSKey === inst.id ? (
                                <Check className="h-3 w-3 text-emerald-500" />
                              ) : (
                                <Copy className="h-3 w-3 text-muted-foreground" />
                              )}
                            </button>
                          ) : canDiscoverRSS ? (
                            <button
                              type="button"
                              disabled={discoveringInstanceId === inst.id}
                              onClick={() => void discoverInstanceRSS(inst)}
                              className="inline-flex h-7 items-center gap-1.5 rounded-lg border border-amber-500/40 bg-amber-500/10 px-2 text-[11px] text-amber-700 dark:text-amber-300 transition-colors hover:bg-amber-500/15 cursor-pointer"
                            >
                              <span className="h-1.5 w-1.5 rounded-full bg-amber-500" />
                              <span>{discoveringInstanceId === inst.id ? "提取中..." : "提取 RSS"}</span>
                            </button>
                          ) : null}

                          {pluginById.get(inst.type.toLowerCase())?.manifest.ui_entry?.entry_path && (
                            <Button
                              size="sm"
                              variant="ghost"
                              className="h-7 px-2 text-xs"
                              onClick={() => {
                                const desc = pluginById.get(inst.type.toLowerCase())
                                if (!desc) return
                                setSandboxTarget({
                                  pluginId: desc.id,
                                  instanceId: inst.id,
                                  manifest: desc.manifest,
                                  title: `${inst.name} · ${desc.manifest.ui_entry?.title || "插件界面"}`,
                                })
                              }}
                            >
                              <AppWindow className="mr-1 h-3.5 w-3.5" />
                              {pluginById.get(inst.type.toLowerCase())?.manifest.ui_entry?.title || "插件界面"}
                            </Button>
                          )}

                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-7 px-2 text-xs"
                            disabled={diagTarget === inst.id}
                            onClick={() => void runDiagnose(inst)}
                          >
                            <Activity className="mr-1 h-3.5 w-3.5" />
                            {diagTarget === inst.id ? "体检中..." : "体检"}
                          </Button>
                          <Button
                            size="sm"
                            variant="outline"
                            className="h-7 px-2.5 text-xs"
                            onClick={() => openEditModal(inst)}
                          >
                            编辑
                          </Button>
                          <Switch
                            checked={inst.enabled}
                            disabled={togglingId === inst.id}
                            onCheckedChange={checked => void toggleInstanceEnabled(inst, checked)}
                            aria-label={`切换 ${inst.name} 启用状态`}
                          />
                        </div>
                      </div>
                    )
                  })}
                </div>
              )}
            </CardContent>
          </Card>
        </div>
      )}

      {/* Add General Source Picker Modal */}
      <Dialog open={addPickerOpen} onOpenChange={setAddPickerOpen}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>添加资源源</DialogTitle>
            <DialogDescription>选择源类型进入配置，PT 站点请前往「PT 站点」标签页从内置库接入</DialogDescription>
          </DialogHeader>
          {generalPlugins.length === 0 ? (
            <p className="py-6 text-center text-xs text-muted-foreground">
              未发现外置资源源插件（请运行 <code className="rounded bg-muted px-1">make build-sources</code>）。
            </p>
          ) : (
            <div className="grid gap-3 sm:grid-cols-3">
              {generalPlugins.map(plug => {
                const meta = sourceTypeMeta(plug.id)
                return (
                  <button
                    key={plug.id}
                    type="button"
                    onClick={() => openCreateModal(plug)}
                    className="flex flex-col items-start justify-between rounded-xl border border-border bg-card p-3.5 text-left transition-all hover:border-primary hover:bg-primary/5 cursor-pointer"
                  >
                    <div>
                      <div className={`flex h-9 w-9 items-center justify-center rounded-xl text-xs font-bold ${meta.iconClass}`}>
                        {meta.short}
                      </div>
                      <div className="mt-2.5 text-xs font-semibold text-foreground">{meta.label}</div>
                      <p className="mt-1 text-[11px] leading-relaxed text-muted-foreground">{meta.desc}</p>
                    </div>
                    <div className="mt-3 flex items-center gap-1.5">
                      <span className={`h-1.5 w-1.5 rounded-full ${plug.running ? "bg-emerald-500" : "bg-amber-500"}`} />
                      <span className="text-[10px] text-muted-foreground">
                        {plug.running ? `v${plug.manifest.version || "1.0.0"}` : "待启动"}
                      </span>
                    </div>
                  </button>
                )
              })}
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setAddPickerOpen(false)}>取消</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Engine Status & Diagnose Modals */}
      <EngineStatusDialog
        open={engineModalOpen}
        onOpenChange={setEngineModalOpen}
        plugins={plugins}
        loading={loading}
        onRefresh={() => void loadSources()}
        getTypeMeta={sourceTypeMeta}
      />

      <DiagnoseResultDialog result={diagResult} onClose={() => setDiagResult(null)} />

      {/* PT Built-in Catalog Modal & Slide-over Policy Drawer */}
      <PTSiteCatalogModal
        open={ptCatalogOpen}
        onOpenChange={setPtCatalogOpen}
        sites={ptState.sites}
        siteConfigDir={ptState.siteConfigDir}
        loading={ptState.catalogLoading}
        onRefresh={() => void ptState.loadCatalog()}
        onSelectSitePreset={handleSelectPTSitePreset}
      />

      <PTPolicyDrawer
        open={ptPolicyDrawerOpen}
        onClose={() => setPtPolicyDrawerOpen(false)}
        ptState={ptState}
        onSynced={() => {
          void loadSources()
          onChanged?.()
        }}
      />

      <CustomSiteAdapterDialog
        open={customAdapterOpen}
        onOpenChange={setCustomAdapterOpen}
        onCreateInstanceFromAdapter={handleCreateInstanceFromAdapter}
      />

      {/* Phase 6: Plugin Sandbox UI Dialog */}
      <Dialog open={Boolean(sandboxTarget)} onOpenChange={open => { if (!open) setSandboxTarget(null) }}>
        <DialogContent className="max-w-4xl p-0 border-0 bg-transparent shadow-none">
          {sandboxTarget && (
            <PluginSandboxFrame
              pluginId={sandboxTarget.pluginId}
              instanceId={sandboxTarget.instanceId}
              manifest={sandboxTarget.manifest}
              title={sandboxTarget.title}
              onClose={() => setSandboxTarget(null)}
              onConfigSaved={() => {
                void loadSources()
                onChanged?.()
              }}
            />
          )}
        </DialogContent>
      </Dialog>

      {/* Create / Edit Source Instance SlidePanel (Progressive Disclosure) */}
      <SlidePanel
        open={editOpen}
        onClose={() => {
          if (authModalFlow || channelPickerOpen) return
          setEditOpen(false)
        }}
        title={editingId ? `编辑：${name || "资源源"}` : `新增 ${selectedPlugin?.manifest.display_name || "资源源"}`}
        description="所有凭据仅保存在本机配置中"
        width="576px"
      >
        <div className="flex flex-col gap-4 pb-2 text-xs">
          {/* Core Identity & Switch */}
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <Label className="text-xs">实例名称</Label>
              <Input value={name} onChange={e => setName(e.target.value)} />
            </div>
            <div className="flex items-end pb-1.5">
              <label className="flex items-center gap-2">
                <Switch checked={enabled} onCheckedChange={setEnabled} />
                <span>启用该资源源</span>
              </label>
            </div>
          </div>

          {/* Structured SettingsSchema (Phase 6) or Legacy Primary Plugin Fields */}
          {selectedPlugin?.manifest.settings_schema && selectedPlugin.manifest.settings_schema.sections.length > 0 ? (
            <PluginSchemaForm
              pluginId={selectedPlugin.id}
              instanceId={editingId || undefined}
              schema={selectedPlugin.manifest.settings_schema}
              values={fieldValues}
              savedSecretKeys={[
                ...(editingHasToken ? ["token"] : []),
                ...(editingHasPassword ? ["password"] : []),
                ...(editingHasPasskey ? ["passkey"] : []),
              ]}
              onChange={nextVals => {
                const normalized: Record<string, string | number | boolean> = {}
                for (const [k, v] of Object.entries(nextVals)) {
                  if (Array.isArray(v)) {
                    normalized[k] = v.map(String).join(",")
                  } else if (typeof v === "boolean" || typeof v === "number" || typeof v === "string") {
                    normalized[k] = v
                  } else if (v !== undefined && v !== null) {
                    normalized[k] = String(v)
                  }
                }
                setFieldValues(normalized)
              }}
            />
          ) : (
            groupedFormFields.primary.map(renderConfigField)
          )}

          {/* PT Auto RSS Helper (Inline when NexusPHP) */}
          {selectedPlugin?.id === "pt" && String(fieldValues.driver ?? "nexusphp") !== "mteam_api" && (
            <div className="space-y-2 rounded-xl border border-border/80 bg-muted/25 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="flex items-center gap-1.5 font-medium text-foreground">
                  <Rss className="h-3.5 w-3.5 text-emerald-500" />
                  自动提取 Passkey &amp; RSS
                </span>
                {String(fieldValues.rss_url ?? "").trim() !== "" ? (
                  <Badge variant="success">使用自定义 RSS</Badge>
                ) : editingAutoRSSURL ? (
                  <Badge variant="success">已生成自动 RSS</Badge>
                ) : editingHasPasskey || String(fieldValues.passkey ?? "").trim() !== "" ? (
                  <Badge variant="success">已配置 Passkey</Badge>
                ) : (
                  <Badge variant="outline">保存时自动提取</Badge>
                )}
              </div>
              {editingAutoRSSURL && (
                <div className="flex items-center justify-between gap-2 rounded-lg border border-border/70 bg-background/80 px-2.5 py-1.5 text-[11px]">
                  <span className="truncate font-mono text-foreground" title={maskRSSURL(editingAutoRSSURL)}>
                    {maskRSSURL(editingAutoRSSURL)}
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-2 text-[11px]"
                    onClick={() => void copyRSSLink("modal-auto-rss", editingAutoRSSURL)}
                  >
                    {copiedRSSKey === "modal-auto-rss" ? (
                      <>
                        <Check className="mr-1 h-3 w-3 text-emerald-500" />
                        已复制
                      </>
                    ) : (
                      <>
                        <Copy className="mr-1 h-3 w-3" />
                        复制
                      </>
                    )}
                  </Button>
                </div>
              )}
              <Button
                type="button"
                size="sm"
                variant="outline"
                className="h-7 px-2.5 text-xs"
                disabled={discoveringFormRSS}
                onClick={() => void discoverFormRSS()}
              >
                <Rss className="mr-1.5 h-3.5 w-3.5" />
                {discoveringFormRSS ? "提取中..." : "立即从 Cookie 提取 RSS"}
              </Button>
            </div>
          )}

          {/* Telegram Optional Private Channel & MTProto Login Section */}
          {selectedPlugin?.id === "tg" && (
            <AdvancedSection
              title="私密频道与 MTProto 登录（可选）"
              summary={
                editingHasToken || String(fieldValues.token ?? "").trim() !== ""
                  ? "已就绪登录会话"
                  : "仅抓取公开频道无需登录"
              }
              defaultOpen={hasTGAuthConfigured}
            >
              <div className="space-y-3">
                <p className="text-[11px] text-muted-foreground">
                  如需抓取私密邀请链接、勾选已加入频道或启用秒级实时监听，填好 API ID / API Hash 后扫码登录即可。
                </p>
                {groupedFormFields.tgAuth.map(renderConfigField)}
                <div className="flex flex-wrap items-center gap-2 pt-1">
                  {(selectedPlugin?.manifest.auth_flows || []).map(flow => (
                    <Button
                      key={flow.id}
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-7 px-2.5 text-xs"
                      onClick={() => openAuthWizard(flow)}
                    >
                      <QrCode className="mr-1.5 h-3.5 w-3.5" />
                      {flow.title}
                    </Button>
                  ))}
                  {selectedPlugin?.manifest.actions?.some(a => a.id === "list_channels") && (
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-7 px-2.5 text-xs"
                      disabled={loadingChannels}
                      onClick={() => void fetchJoinedChannels()}
                    >
                      <ListFilter className="mr-1.5 h-3.5 w-3.5" />
                      {loadingChannels ? "读取中..." : "读取已加入频道"}
                    </Button>
                  )}
                </div>
              </div>
            </AdvancedSection>
          )}

          {/* Advanced Manifest Options + Host Rate-Limit Tuning */}
          <AdvancedSection
            title="高级参数与限流策略"
            summary={`间隔 ${minInterval}s · 抖动 ${Math.round((Number(jitterRatio) || 0) * 100)}%${groupedFormFields.advanced.length > 0 ? ` · ${groupedFormFields.advanced.length} 项扩展` : ""}`}
          >
            <div className="space-y-3">
              {groupedFormFields.advanced.map(renderConfigField)}

              <div className="grid gap-3 rounded-xl border border-border/70 bg-muted/25 p-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <Label className="text-xs">最小请求间隔（秒）</Label>
                  <Input type="number" step="0.5" min="0" value={minInterval} onChange={e => setMinInterval(e.target.value)} />
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">随机抖动比例（0–1）</Label>
                  <Input type="number" step="0.05" min="0" max="1" value={jitterRatio} onChange={e => setJitterRatio(e.target.value)} />
                </div>
              </div>
            </div>
          </AdvancedSection>

          {/* Drawer Action Footer */}
          <div className="flex items-center justify-between gap-2 border-t border-border pt-3">
            {editingId && selectedPlugin ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                className="text-rose-500 hover:bg-rose-500/10 hover:text-rose-600"
                onClick={() => void deleteInstanceById(selectedPlugin.id, editingId, name || editingId)}
              >
                <Trash2 className="mr-1.5 h-3.5 w-3.5" />
                删除实例
              </Button>
            ) : (
              <span />
            )}
            <div className="flex items-center gap-2">
              <Button type="button" variant="outline" size="sm" onClick={() => setEditOpen(false)}>
                取消
              </Button>
              <Button type="button" size="sm" onClick={() => void saveInstance()} disabled={saving}>
                {saving ? "保存中..." : "保存实例"}
              </Button>
            </div>
          </div>
        </div>
      </SlidePanel>

      {/* Interactive Auth Flow Modal (e.g. Telegram QR Login + 2FA) */}
      <PluginAuthModal
        open={Boolean(authModalFlow && selectedPlugin)}
        pluginId={selectedPlugin?.id || ""}
        flow={authModalFlow}
        startParams={{
          api_id: Number(fieldValues.api_id) || 0,
          api_hash: String(fieldValues.api_hash ?? "").trim(),
          proxy_url: String(fieldValues.proxy_url ?? "").trim(),
        }}
        onClose={() => setAuthModalFlow(null)}
        onCompleted={result => {
          const token = String(result.token || "")
          const account = String(result.account || "")
          if (token) {
            setFieldValues(prev => ({ ...prev, token }))
          }
          toast({
            variant: "success",
            text: account
              ? `Telegram 登录成功（${account}），会话已自动填入，记得保存实例`
              : "登录成功，会话已自动填入，记得保存实例",
          })
        }}
      />

      {/* Joined Channels Picker Dialog */}
      <JoinedTGChannelsDialog
        open={channelPickerOpen}
        onOpenChange={setChannelPickerOpen}
        channels={joinedChannels}
        existingChannelSet={existingChannelSet}
        onConfirm={appendPickedChannels}
      />

      {/* Local History Index & Backfill Manager Dialog */}
      <TGHistoryIndexDialog
        target={historyTarget}
        loading={historyLoading}
        busy={historyBusy}
        data={historyData}
        backfillPages={backfillPages}
        backfillReset={backfillReset}
        onChangePages={setBackfillPages}
        onChangeReset={setBackfillReset}
        onStartBackfill={() => void startHistoryBackfill()}
        onStopBackfill={() => void stopHistoryBackfill()}
        onRefresh={() => historyTarget && void fetchHistoryStatus(historyTarget, false)}
        onClear={() => void clearHistoryIndex()}
        onClose={() => setHistoryTarget(null)}
      />
    </div>
  )
}
