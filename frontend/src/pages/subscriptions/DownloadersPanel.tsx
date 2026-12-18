import { type ReactNode, useCallback, useEffect, useState } from "react"
import { useNavigate } from "react-router-dom"
import {
  Activity,
  AppWindow,
  CheckCircle2,
  ChevronRight,
  FolderSearch,
  HardDrive,
  ListChecks,
  Pencil,
  Plus,
  RefreshCw,
  Trash2,
  XCircle,
} from "lucide-react"
import { apiFetch } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import PluginSandboxFrame from "@/components/PluginSandboxFrame"
import PluginSchemaForm from "@/components/PluginSchemaForm"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { EmptyState } from "@/components/ui/empty-state"
import type {
  DownloaderPathDetectResult,
  DownloaderStatus,
  LandingCheckResult,
  PluginDescriptor,
  PluginInstance,
  PluginSchemaField,
  PTPollReport,
} from "./types"

type Props = {
  tabBar?: ReactNode
  onChanged?: () => void
  onCountChange?: (count: number) => void
}

type FormState = {
  id: string
  name: string
  type: string
  enabled: boolean
  base_url: string
  username: string
  password: string
  insecure_tls: boolean
  extra: Record<string, unknown>
}

const TOP_LEVEL_KEYS = new Set(["base_url", "username", "password", "token", "root_path", "insecure_tls"])

function formatBytes(n?: number) {
  if (!n || n <= 0) return "-"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let val = n
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${val.toFixed(idx >= 2 ? 2 : 0)} ${units[idx]}`
}

function defaultFormForPlugin(desc: PluginDescriptor): FormState {
  const extra: Record<string, unknown> = {}
  for (const f of desc.manifest.config_schema?.fields || []) {
    if (!TOP_LEVEL_KEYS.has(f.key) && f.default !== undefined) {
      extra[f.key] = f.default
    }
  }
  return {
    id: "",
    name: desc.manifest.display_name || desc.id,
    type: desc.id,
    enabled: true,
    base_url: "",
    username: "",
    password: "",
    insecure_tls: false,
    extra,
  }
}

export default function DownloadersPanel({ tabBar, onChanged, onCountChange }: Props) {
  const navigate = useNavigate()
  const { toast } = useToast()
  const notify = useCallback(
    (variant: "success" | "error" | "info", text: string) => {
      toast({ variant, text })
    },
    [toast],
  )
  const [plugins, setPlugins] = useState<PluginDescriptor[]>([])
  const [instances, setInstances] = useState<PluginInstance[]>([])
  const [statuses, setStatuses] = useState<Record<string, DownloaderStatus | null>>({})
  const [landingChecks, setLandingChecks] = useState<LandingCheckResult[]>([])
  const [loading, setLoading] = useState(true)
  const [polling, setPolling] = useState(false)
  const [addPickerOpen, setAddPickerOpen] = useState(false)

  useEffect(() => {
    onCountChange?.(instances.length)
  }, [instances.length, onCountChange])

  const [editOpen, setEditOpen] = useState(false)
  const [editingIsNew, setEditingIsNew] = useState(true)
  const [form, setForm] = useState<FormState | null>(null)
  const [saving, setSaving] = useState(false)
  const [testing, setTesting] = useState(false)
  const [detecting, setDetecting] = useState(false)
  const [detectingInstanceID, setDetectingInstanceID] = useState<string | null>(null)
  const [detectResult, setDetectResult] = useState<DownloaderPathDetectResult | null>(null)
  const [sandboxTarget, setSandboxTarget] = useState<{ pluginId: string; instanceId: string; manifest: PluginDescriptor["manifest"]; title: string } | null>(null)

  const loadAll = useCallback(async () => {
    setLoading(true)
    try {
      const [plugRes, landRes] = await Promise.all([
        apiFetch("/api/plugins?category=downloader"),
        apiFetch("/api/downloaders/landing-health"),
      ])
      let loadedInstances: PluginInstance[] = []
      if (plugRes.ok) {
        const d = await plugRes.json()
        setPlugins(Array.isArray(d.plugins) ? d.plugins : [])
        loadedInstances = Array.isArray(d.instances) ? d.instances : []
        setInstances(loadedInstances)
      }
      if (landRes.ok) {
        const d = await landRes.json()
        setLandingChecks(Array.isArray(d.checks) ? d.checks : [])
      }
      // Best-effort query live version & free disk space for enabled downloaders.
      const nextStatuses: Record<string, DownloaderStatus | null> = {}
      await Promise.all(
        loadedInstances
          .filter(i => i.enabled)
          .map(async inst => {
            try {
              const r = await apiFetch(`/api/downloaders/${encodeURIComponent(inst.id)}/status`)
              if (r.ok) {
                nextStatuses[inst.id] = (await r.json()) as DownloaderStatus
              }
            } catch {
              nextStatuses[inst.id] = null
            }
          }),
      )
      setStatuses(nextStatuses)
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setLoading(false)
    }
  }, [notify])

  useEffect(() => {
    void loadAll()
  }, [loadAll])

  const openCreate = (desc: PluginDescriptor) => {
    setEditingIsNew(true)
    setForm(defaultFormForPlugin(desc))
    setDetectResult(null)
    setEditOpen(true)
  }

  const openEdit = (inst: PluginInstance, initialDetect?: DownloaderPathDetectResult | null) => {
    setEditingIsNew(false)
    setForm({
      id: inst.id,
      name: inst.name,
      type: inst.type,
      enabled: inst.enabled,
      base_url: inst.base_url || "",
      username: inst.username || "",
      password: inst.password || "",
      insecure_tls: Boolean(inst.insecure_tls),
      extra: { ...(inst.extra || {}) },
    })
    setDetectResult(initialDetect ?? null)
    setEditOpen(true)
  }

  const buildPayload = (f: FormState) => ({
    id: f.id || undefined,
    name: f.name.trim(),
    category: "downloader",
    type: f.type,
    enabled: f.enabled,
    base_url: f.base_url.trim(),
    username: f.username.trim(),
    password: f.password,
    insecure_tls: f.insecure_tls,
    extra: f.extra,
  })

  const handleTestDraft = async () => {
    if (!form) return
    setTesting(true)
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(form.type)}/instances/test`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(buildPayload(form)),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "连接测试失败")
      notify("success", data.message || "下载器连接正常")
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setTesting(false)
    }
  }

  const handleDetectDraftPath = async () => {
    if (!form) return
    if (!form.base_url.trim()) {
      notify("error", "请先填写下载器连接地址")
      return
    }
    setDetecting(true)
    setDetectResult(null)
    try {
      const res = await apiFetch("/api/downloaders/detect-path", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(buildPayload(form)),
      })
      const data = (await res.json()) as { result?: DownloaderPathDetectResult; error?: string }
      if (!res.ok || !data.result) throw new Error(data.error || "路径自动检测失败")
      const r = data.result
      setDetectResult(r)
      setForm(prev => {
        if (!prev) return prev
        const nextExtra: Record<string, unknown> = { ...prev.extra }
        if (r.remote_save_path && !String(nextExtra.default_save_path || "").trim()) {
          nextExtra.default_save_path = r.remote_save_path
        }
        if (r.detected) {
          nextExtra.local_save_path = r.same_path ? "" : (r.suggested_local_field ?? r.local_save_path ?? "")
        }
        return { ...prev, extra: nextExtra }
      })
      if (r.detected) {
        notify("success", r.message)
      } else {
        notify("info", r.message)
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setDetecting(false)
    }
  }

  const handleQuickDetectInstance = async (inst: PluginInstance) => {
    setDetectingInstanceID(inst.id)
    try {
      const res = await apiFetch("/api/downloaders/detect-path", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instance_id: inst.id, auto_save: true }),
      })
      const data = (await res.json()) as { result?: DownloaderPathDetectResult; saved?: boolean; error?: string }
      if (!res.ok || !data.result) throw new Error(data.error || "路径自动检测失败")
      const r = data.result
      if (r.detected) {
        notify("success", data.saved ? `${r.message}（已自动保存配置）` : r.message)
        await loadAll()
        onChanged?.()
      } else {
        notify("info", r.message)
        openEdit(inst, r)
      }
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setDetectingInstanceID(null)
    }
  }

  const handleSave = async () => {
    if (!form) return
    if (!form.name.trim()) {
      notify("error", "请填写下载器实例名称")
      return
    }
    setSaving(true)
    try {
      const url = editingIsNew
        ? `/api/plugins/${encodeURIComponent(form.type)}/instances`
        : `/api/plugins/${encodeURIComponent(form.type)}/instances/${encodeURIComponent(form.id)}`
      const res = await apiFetch(url, {
        method: editingIsNew ? "POST" : "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(buildPayload(form)),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存失败")
      notify("success", editingIsNew ? "已新增下载器实例" : "已更新下载器实例")
      setEditOpen(false)
      await loadAll()
      onChanged?.()
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setSaving(false)
    }
  }

  const handleDelete = async (inst: PluginInstance) => {
    if (!window.confirm(`确定删除下载器实例「${inst.name}」吗？`)) return
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(inst.type)}/instances/${encodeURIComponent(inst.id)}`, {
        method: "DELETE",
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "删除失败")
      notify("success", "已删除下载器实例")
      await loadAll()
      onChanged?.()
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    }
  }

  const handlePollPT = async () => {
    setPolling(true)
    try {
      const res = await apiFetch("/api/subscriptions/poll-pt", { method: "POST" })
      const data = (await res.json()) as PTPollReport & { error?: string }
      if (!res.ok) throw new Error(data.error || "PT 轮询失败")
      notify(
        "success",
        `PT 巡检完成：检查 ${data.checked_attempts} 条 · 入云 ${data.staged_uploaded} · 试用换源 ${data.trial_started}/${data.trial_promoted} · 落点刹车 ${data.landing_braked}`,
      )
      await loadAll()
      onChanged?.()
    } catch (err: unknown) {
      notify("error", getErrorMessage(err))
    } finally {
      setPolling(false)
    }
  }

  const activeDesc = form ? plugins.find(p => p.id === form.type) : undefined

  const renderSchemaField = (field: PluginSchemaField) => {
    if (!form) return null
    const isTop = TOP_LEVEL_KEYS.has(field.key)
    const rawVal = isTop ? (form as Record<string, unknown>)[field.key] : form.extra[field.key]
    const setVal = (v: unknown) => {
      if (isTop) {
        setForm(prev => (prev ? { ...prev, [field.key]: v } : prev))
      } else {
        setForm(prev => (prev ? { ...prev, extra: { ...prev.extra, [field.key]: v } } : prev))
      }
    }
    return (
      <div key={field.key} className="space-y-1">
        <Label className="text-xs">
          {field.label}
          {field.required && <span className="ml-0.5 text-rose-500">*</span>}
        </Label>
        <Input
          type={field.type === "password" ? "password" : field.type === "number" ? "number" : "text"}
          placeholder={field.placeholder}
          value={rawVal === undefined || rawVal === null ? "" : String(rawVal)}
          onChange={e => setVal(field.type === "number" ? Number(e.target.value) : e.target.value)}
        />
        {field.help && <p className="text-[11px] text-muted-foreground">{field.help}</p>}
      </div>
    )
  }

  const handleAddDownloaderClick = () => {
    if (plugins.length === 1) {
      openCreate(plugins[0])
      return
    }
    setAddPickerOpen(true)
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <div className="min-w-0">
          {tabBar || (
            <div>
              <h2 className="text-sm font-semibold">下载器与硬链暂存</h2>
              <p className="text-xs text-muted-foreground">
                qBittorrent / Transmission 仅作兜底与洗版缓冲，完成后通过硬链暂存上传至云盘并生成 Cloud STRM
              </p>
            </div>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" className="h-8 text-xs" onClick={handlePollPT} disabled={polling}>
            <Activity className={`mr-1.5 h-3.5 w-3.5 ${polling ? "animate-pulse" : ""}`} />
            {polling ? "巡检中..." : "立即轮询队列"}
          </Button>
          <Button variant="ghost" size="icon-sm" className="h-8 w-8" onClick={() => void loadAll()} disabled={loading} title="刷新">
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </Button>
          <Button size="sm" className="h-8 text-xs" onClick={handleAddDownloaderClick} disabled={plugins.length === 0}>
            <Plus className="mr-1 h-3.5 w-3.5" />
            添加下载器
          </Button>
        </div>
      </div>

      {/* Configured Downloader Instances */}
      <Card className="overflow-hidden">
        <CardHeader className="border-b border-border pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="text-sm font-semibold">已配置下载器（{instances.length}）</CardTitle>
              <CardDescription className="text-xs">
                点击下载器进入 Hexgate 独立控制台管理种子、文件选集、限速与 Tracker；完成后通过同盘硬链暂存上传至云盘
              </CardDescription>
            </div>
          </div>
        </CardHeader>
        <CardContent className="p-0">
          {instances.length === 0 ? (
            <div className="p-5">
              {plugins.length === 0 ? (
                <EmptyState title="未检测到下载器插件" description="请先运行 make build-downloaders 构建 qBittorrent / Transmission 下载器插件" />
              ) : (
                <div className="grid gap-3 sm:grid-cols-2">
                  {plugins.map(desc => (
                    <button
                      key={desc.id}
                      type="button"
                      onClick={() => openCreate(desc)}
                      className="flex items-start gap-3 rounded-xl border border-border bg-card p-3.5 text-left transition-colors hover:border-primary/50 hover:bg-muted/30 cursor-pointer"
                    >
                      <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-emerald-500/12 text-xs font-bold text-emerald-600 dark:text-emerald-400">
                        {desc.id === "qbittorrent" ? "qB" : desc.id === "transmission" ? "TR" : "DL"}
                      </div>
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5">
                          <span className="text-xs font-semibold text-foreground">{desc.manifest.display_name || desc.id}</span>
                          <Badge variant={desc.running ? "success" : "outline"} className="px-1.5 py-0 text-[10px]">
                            {desc.running ? `v${desc.manifest.version}` : "待启动"}
                          </Badge>
                        </div>
                        <p className="mt-1 text-[11px] text-muted-foreground">
                          支持整季包暂停挑集、已有整包扩选、并行换源与限速查询
                        </p>
                      </div>
                    </button>
                  ))}
                </div>
              )}
            </div>
          ) : (
            <div className="divide-y divide-border">
              {instances.map(inst => {
                const st = statuses[inst.id]
                const isQB = inst.type === "qbittorrent"
                const openConsole = () => navigate(`/downloaders/${encodeURIComponent(inst.id)}`)
                return (
                  <div
                    key={inst.id}
                    onClick={openConsole}
                    className="group flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-xs transition-colors hover:bg-muted/35 cursor-pointer"
                  >
                    <div className="flex min-w-0 flex-1 items-center gap-3">
                      <div
                        className={`flex h-9 w-9 shrink-0 items-center justify-center rounded-xl text-xs font-bold ${
                          isQB
                            ? "bg-emerald-500/12 text-emerald-600 dark:text-emerald-400"
                            : "bg-amber-500/12 text-amber-600 dark:text-amber-400"
                        }`}
                      >
                        {isQB ? "qB" : "TR"}
                      </div>
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="truncate text-[13px] font-semibold text-foreground group-hover:text-primary transition-colors">{inst.name}</span>
                          <Badge variant="outline" className="px-1.5 py-0 text-[10px]">{inst.type}</Badge>
                          {st?.ok ? (
                            <Badge variant="success" className="px-1.5 py-0 text-[10px]">
                              {st.version || "在线"} · 余 {formatBytes(st.free_space_bytes)}
                            </Badge>
                          ) : (
                            <Badge variant={inst.enabled ? "warning" : "default"} className="px-1.5 py-0 text-[10px]">
                              {inst.enabled ? "未连通/检查中" : "已停用"}
                            </Badge>
                          )}
                        </div>
                        <p className="mt-0.5 truncate text-[11px] text-muted-foreground">
                          {inst.base_url} · ID: {inst.id}
                        </p>
                      </div>
                    </div>
                    <div className="flex w-full flex-wrap items-center justify-end gap-1.5 sm:w-auto" onClick={e => e.stopPropagation()}>
                      <Button
                        size="sm"
                        variant="secondary"
                        className="h-7 px-2.5 text-xs font-medium text-primary hover:bg-primary/14"
                        onClick={openConsole}
                      >
                        <ListChecks className="mr-1 h-3.5 w-3.5" />
                        管理任务
                        <ChevronRight className="ml-0.5 h-3.5 w-3.5" />
                      </Button>
                      {(() => {
                        const desc = plugins.find(p => p.id === inst.type)
                        if (!desc?.manifest.ui_entry?.entry_path) return null
                        return (
                          <Button
                            size="sm"
                            variant="ghost"
                            className="h-7 px-2.5 text-xs"
                            onClick={() =>
                              setSandboxTarget({
                                pluginId: desc.id,
                                instanceId: inst.id,
                                manifest: desc.manifest,
                                title: `${inst.name} · ${desc.manifest.ui_entry?.title || "插件界面"}`,
                              })
                            }
                          >
                            <AppWindow className="mr-1 h-3.5 w-3.5" />
                            {desc.manifest.ui_entry.title || "插件界面"}
                          </Button>
                        )
                      })()}
                      <Button
                        size="sm"
                        variant="ghost"
                        className="h-7 px-2.5 text-xs"
                        disabled={detectingInstanceID === inst.id}
                        onClick={() => void handleQuickDetectInstance(inst)}
                        title="自动匹配下载器路径在 Hexgate 内的容器对应路径"
                      >
                        <FolderSearch className={`mr-1 h-3.5 w-3.5 ${detectingInstanceID === inst.id ? "animate-pulse" : ""}`} />
                        {detectingInstanceID === inst.id ? "匹配中..." : "匹配路径"}
                      </Button>
                      <Button size="sm" variant="outline" className="h-7 px-2.5 text-xs" onClick={() => openEdit(inst)}>
                        <Pencil className="mr-1 h-3 w-3" />
                        编辑
                      </Button>
                      <Button size="sm" variant="ghost" className="h-7 px-1.5 text-muted-foreground hover:text-rose-500" onClick={() => void handleDelete(inst)}>
                        <Trash2 className="h-3.5 w-3.5" />
                      </Button>
                    </div>
                  </div>
                )
              })}
            </div>
          )}
        </CardContent>
      </Card>

      {/* Add Downloader Picker Dialog */}
      <Dialog open={addPickerOpen} onOpenChange={setAddPickerOpen}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>添加下载器</DialogTitle>
            <DialogDescription>选择下载器类型并填写连接信息</DialogDescription>
          </DialogHeader>
          <div className="grid gap-3 sm:grid-cols-2">
            {plugins.map(desc => {
              const isQB = desc.id === "qbittorrent"
              return (
                <button
                  key={desc.id}
                  type="button"
                  onClick={() => {
                    setAddPickerOpen(false)
                    openCreate(desc)
                  }}
                  className="flex flex-col items-start rounded-xl border border-border bg-card p-3.5 text-left transition-all hover:border-primary hover:bg-primary/5 cursor-pointer"
                >
                  <div
                    className={`flex h-9 w-9 items-center justify-center rounded-xl text-xs font-bold ${
                      isQB
                        ? "bg-emerald-500/12 text-emerald-600 dark:text-emerald-400"
                        : "bg-amber-500/12 text-amber-600 dark:text-amber-400"
                    }`}
                  >
                    {isQB ? "qB" : "TR"}
                  </div>
                  <div className="mt-2.5 flex items-center gap-1.5">
                    <span className="text-xs font-semibold text-foreground">{desc.manifest.display_name || desc.id}</span>
                    <Badge variant={desc.running ? "success" : "outline"} className="px-1.5 py-0 text-[10px]">
                      {desc.running ? `v${desc.manifest.version}` : "待启动"}
                    </Badge>
                  </div>
                  <p className="mt-1 text-[11px] text-muted-foreground">
                    支持挑集下载、整包扩选、换源与同盘硬链
                  </p>
                </button>
              )
            })}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setAddPickerOpen(false)}>取消</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Landing Path Mapping & st_dev Hardlink Health */}
      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm flex items-center gap-1.5">
            <HardDrive className="h-4 w-4 text-primary" />
            宿主机路径映射与同盘硬链（st_dev）体检
          </CardTitle>
          <CardDescription className="text-xs">
            支持通过已完成文件指纹或反向哈希探针（空 qB 也适用）一键自动识别容器路径，并在下载目录内自动建立同盘硬链暂存（<code className="rounded bg-muted px-1">.hexgate-staging</code>）；未配置时也会在首个任务下载完成后自动学习
          </CardDescription>
        </CardHeader>
        <CardContent>
          {landingChecks.length === 0 ? (
            <p className="text-xs text-muted-foreground">暂无已配置的下载目录可体检（添加下载器并填写默认下载目录后将自动检测同盘硬链状态）</p>
          ) : (
            <div className="space-y-2">
              {landingChecks.map((lc, i) => (
                <div key={`${lc.downloader_id}-${i}`} className="flex flex-col gap-2 rounded-md border border-border p-2.5 text-xs sm:flex-row sm:items-center sm:justify-between">
                  <div className="min-w-0">
                    <div className="break-all font-medium">
                      {lc.downloader_id || "通用"}：{lc.remote_prefix} → {lc.local_prefix}
                    </div>
                    <p className="text-[11px] text-muted-foreground">{lc.message}</p>
                  </div>
                  {lc.readable && lc.same_device ? (
                    <Badge className="self-start sm:self-center bg-emerald-500/15 text-emerald-600 border-emerald-500/30 shrink-0">
                      <CheckCircle2 className="mr-1 h-3 w-3" />同盘硬链就绪
                    </Badge>
                  ) : lc.readable ? (
                    <Badge variant="warning" className="self-start sm:self-center shrink-0">跨盘复制模式</Badge>
                  ) : (
                    <Badge variant="destructive" className="self-start sm:self-center shrink-0">
                      <XCircle className="mr-1 h-3 w-3" />目录不可见
                    </Badge>
                  )}
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      {/* Create / Edit Dialog */}
      <Dialog open={editOpen} onOpenChange={setEditOpen}>
        <DialogContent className="max-w-lg max-h-[85vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle className="text-base">
              {editingIsNew ? `新增 ${activeDesc?.manifest.display_name || form?.type || ""}` : `编辑下载器：${form?.name}`}
            </DialogTitle>
            <DialogDescription className="text-xs">
              所有下载器凭证保存在本机配置中，Hexgate 通过宿主连接池统一调度
            </DialogDescription>
          </DialogHeader>
          {form && (
            <div className="space-y-3 py-1">
              <div className="flex items-center justify-between rounded-md border border-border px-3 py-2">
                <Label className="text-xs">启用此下载器实例</Label>
                <Switch checked={form.enabled} onCheckedChange={v => setForm(prev => (prev ? { ...prev, enabled: v } : prev))} />
              </div>
              <div className="space-y-1">
                <Label className="text-xs">实例名称 *</Label>
                <Input value={form.name} onChange={e => setForm(prev => (prev ? { ...prev, name: e.target.value } : prev))} />
              </div>
              {activeDesc?.manifest.settings_schema && activeDesc.manifest.settings_schema.sections.length > 0 ? (
                <PluginSchemaForm
                  pluginId={form.type}
                  instanceId={form.id || undefined}
                  schema={activeDesc.manifest.settings_schema}
                  values={{
                    ...form.extra,
                    base_url: form.base_url,
                    username: form.username,
                    password: form.password,
                    insecure_tls: form.insecure_tls,
                  }}
                  savedSecretKeys={!editingIsNew && form.password ? ["password"] : []}
                  onChange={nextVals => {
                    setForm(prev => {
                      if (!prev) return prev
                      const nextExtra: Record<string, unknown> = { ...prev.extra }
                      let nextBaseURL = prev.base_url
                      let nextUsername = prev.username
                      let nextPassword = prev.password
                      let nextInsecure = prev.insecure_tls
                      for (const [k, v] of Object.entries(nextVals)) {
                        if (k === "base_url") nextBaseURL = String(v ?? "")
                        else if (k === "username") nextUsername = String(v ?? "")
                        else if (k === "password") nextPassword = String(v ?? "")
                        else if (k === "insecure_tls") nextInsecure = Boolean(v)
                        else nextExtra[k] = v
                      }
                      return {
                        ...prev,
                        base_url: nextBaseURL,
                        username: nextUsername,
                        password: nextPassword,
                        insecure_tls: nextInsecure,
                        extra: nextExtra,
                      }
                    })
                  }}
                />
              ) : (
                (activeDesc?.manifest.config_schema?.fields || []).map(renderSchemaField)
              )}
              {detectResult && (
                <div
                  className={`rounded-md border p-2.5 text-xs space-y-1.5 ${
                    detectResult.detected
                      ? "border-emerald-500/40 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300"
                      : "border-amber-500/40 bg-amber-500/10 text-amber-800 dark:text-amber-300"
                  }`}
                >
                  <div className="flex flex-wrap items-center justify-between gap-1.5 font-medium">
                    <span>{detectResult.detected ? "路径自动匹配成功" : "未自动命中容器目录"}</span>
                    <Badge variant="outline" className="text-[10px]">
                      {detectResult.method === "hash_probe"
                        ? "反向哈希探针"
                        : detectResult.method === "fingerprint"
                          ? "已完成文件指纹"
                          : "候选目录推荐"}
                    </Badge>
                  </div>
                  <p className="text-[11px] leading-relaxed">{detectResult.message}</p>
                  {detectResult.detected && detectResult.remote_save_path && (
                    <p className="text-[11px] font-mono break-all">
                      {detectResult.remote_save_path} → {detectResult.local_save_path || detectResult.remote_save_path}
                      {detectResult.same_path ? "（同路径已自动留空）" : "（已自动回填）"}
                    </p>
                  )}
                  {!detectResult.detected && detectResult.candidates && detectResult.candidates.length > 0 && (
                    <div className="space-y-1 pt-1">
                      <p className="text-[11px] font-medium">点击以下已挂载目录可直接填入「本机对应路径」：</p>
                      <div className="flex flex-wrap gap-1.5">
                        {detectResult.candidates.map(cand => (
                          <button
                            key={cand.local_path}
                            type="button"
                            className="rounded border border-border bg-background px-2 py-0.5 text-[11px] font-mono hover:border-primary hover:text-primary transition-colors"
                            title={cand.reason || cand.local_path}
                            onClick={() => {
                              setForm(prev => {
                                if (!prev) return prev
                                const remote = String(prev.extra.default_save_path || detectResult.remote_save_path || "").trim().replace(/\/+$/, "")
                                const same = remote !== "" && remote === cand.local_path.replace(/\/+$/, "")
                                return {
                                  ...prev,
                                  extra: {
                                    ...prev.extra,
                                    default_save_path: remote || detectResult.remote_save_path || "",
                                    local_save_path: same ? "" : cand.local_path,
                                  },
                                }
                              })
                              notify("info", `已填入本机对应路径：${cand.local_path}`)
                            }}
                          >
                            {cand.local_path}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}
            </div>
          )}
          <DialogFooter className="gap-2">
            <Button variant="outline" size="sm" onClick={() => void handleTestDraft()} disabled={testing || detecting || saving}>
              {testing ? "测试中..." : "测试连接"}
            </Button>
            <Button variant="outline" size="sm" onClick={() => void handleDetectDraftPath()} disabled={detecting || testing || saving}>
              <FolderSearch className={`mr-1 h-3.5 w-3.5 ${detecting ? "animate-pulse" : ""}`} />
              {detecting ? "匹配中..." : "自动匹配路径"}
            </Button>
            <Button size="sm" onClick={() => void handleSave()} disabled={saving || detecting}>
              {saving ? "保存中..." : "保存配置"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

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
                void loadAll()
                onChanged?.()
              }}
            />
          )}
        </DialogContent>
      </Dialog>
    </div>
  )
}
