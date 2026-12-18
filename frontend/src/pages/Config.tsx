import { useEffect, useState, useCallback } from "react"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { useToast } from "@/lib/toast"
import { apiFetch, copyText } from "@/lib/utils"
import { Loader2, Send, Plus, Trash2, Check, Copy, DatabaseZap, Pencil } from "lucide-react"
import { AdvancedSection } from "@/components/ui/advanced-section"
import { type AdditionalEmbyServerConfig, type BarkNotification, type ConfigData, type ConfigValue, type EmailNotification, type ServerChanNotification, type WeChatWorkAppNotification, type WebhookNotification, defaultBarkNotification, defaultConfig, defaultEmailNotification, defaultServerChanNotification, defaultWeChatWorkAppNotification, defaultWebhookNotification, getErrorMessage, mergeDefaults, updateConfigByPath } from "@/lib/config"
import { useAutoSave } from "@/lib/autoSave"
import { AutoSaveStatus } from "@/components/AutoSaveStatus"

type NotificationCard =
  | { kind: "bark"; index: number; data: BarkNotification }
  | { kind: "webhook"; index: number; data: WebhookNotification }
  | { kind: "serverchan"; index: number; data: ServerChanNotification }
  | { kind: "wechat_work_app"; index: number; data: WeChatWorkAppNotification }

type NotificationKind = NotificationCard["kind"]

type ProxyTestResult = {
  proxy: string
  target: string
  latency: number
  status_code?: number
  error?: string
}

const notificationEventOptions = [
  { key: "playback", label: "播放通知" },
  { key: "strm", label: "生成通知" },
  { key: "organizer", label: "整理通知" },
  { key: "upload", label: "上传通知" },
  { key: "account", label: "账号通知" },
  { key: "emby", label: "媒体通知" },
  { key: "system", label: "系统通知" },
]

const defaultAdditionalEmbyServer: AdditionalEmbyServerConfig = {
  name: "",
  enabled: true,
  url: "",
  api_key: "",
  port: 0,
}

type ConfigTab = "system" | "emby" | "tmdb" | "notification"

const configTabs: Array<{ value: ConfigTab; label: string }> = [
  { value: "system", label: "系统" },
  { value: "emby", label: "Emby" },
  { value: "tmdb", label: "TMDB" },
  { value: "notification", label: "通知" },
]

function generateWebhookAPIKey() {
  const chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
  const bytes = new Uint8Array(20)
  crypto.getRandomValues(bytes)
  return `hexgate-${Array.from(bytes, byte => chars[byte % chars.length]).join("")}`
}

function normalizePublicHost(host: string) {
  const trimmed = host.trim()
  if (!trimmed) return ""
  if (/^https?:\/\//i.test(trimmed)) return trimmed.replace(/\/+$/, "")
  return `http://${trimmed.replace(/\/+$/, "")}`
}

function EventSelector({ label, options, value, onChange }: { label: string; options: Array<{ key: string; label: string }>; value: string[]; onChange: (events: string[]) => void }) {
  const selected = value ?? []
  const toggleEvent = (key: string) => {
    if (selected.includes(key)) {
      onChange(selected.filter(item => item !== key))
    } else {
      onChange([...selected, key])
    }
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2">
        <Label>{label}</Label>
        <span className="text-[11.5px] text-muted-foreground tabular-nums">
          已选 {selected.length} / {options.length}
        </span>
      </div>
      <div className="flex flex-wrap gap-2">
        {options.map(event => {
          const active = selected.includes(event.key)
          return (
            <button
              key={event.key}
              type="button"
              onClick={() => toggleEvent(event.key)}
              className={`inline-flex h-8 items-center gap-1.5 rounded-full border px-3 text-xs font-medium transition-colors cursor-pointer ${
                active
                  ? "border-primary/40 bg-primary/12 text-primary"
                  : "border-border bg-background/60 text-muted-foreground hover:border-[var(--hg-hairline-strong)] hover:text-foreground"
              }`}
            >
              {active && <Check className="h-3 w-3" />}
              {event.label}
            </button>
          )
        })}
      </div>
    </div>
  )
}

function EditableAdditionalEmbyName({ value, fallback, onSave }: { value: string; fallback: string; onSave: (name: string) => void }) {
  const [editing, setEditing] = useState(false)
  const [tempValue, setTempValue] = useState(value)

  if (!editing) {
    return (
      <div className="flex items-center gap-1">
        <span className="text-sm text-foreground">{value || fallback}</span>
        <button
          type="button"
          onClick={() => { setTempValue(value); setEditing(true) }}
          className="text-muted-foreground transition-colors hover:text-foreground"
          title="编辑名称"
        >
          <Pencil className="h-3 w-3" />
        </button>
      </div>
    )
  }

  return (
    <div className="flex items-center gap-1">
      <Input
        value={tempValue}
        onChange={e => setTempValue(e.target.value)}
        className="h-8 w-36 text-xs focus-visible:ring-0 focus-visible:ring-offset-0"
        autoFocus
      />
      <Button size="xs" onClick={() => { onSave(tempValue || value || fallback); setEditing(false) }}>
        确定
      </Button>
    </div>
  )
}

function NotificationKindSelect({ value, onChange }: { value: NotificationKind; onChange: (kind: NotificationKind) => void }) {
  return (
    <Select value={value} onValueChange={v => onChange(v as NotificationKind)}>
      <SelectTrigger>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value="bark">Bark</SelectItem>
        <SelectItem value="webhook">Webhook</SelectItem>
        <SelectItem value="serverchan">Server 酱³</SelectItem>
        <SelectItem value="wechat_work_app">企业微信应用</SelectItem>
      </SelectContent>
    </Select>
  )
}

export default function ConfigPage({ section }: { section?: ConfigTab } = {}) {
  return <ConfigContent forcedSection={section} />
}

function ConfigContent({ forcedSection }: { forcedSection?: ConfigTab }) {
  const [config, setConfig] = useState<ConfigData>(defaultConfig)
  const { toast } = useToast()
  const [loaded, setLoaded] = useState(false)
  const [testingNotification, setTestingNotification] = useState(false)
  const [notificationTest, setNotificationTest] = useState({
    title: "Hexgate 测试通知",
    content: "通知通道配置成功",
  })
  const [detectingHost, setDetectingHost] = useState(false)
  const [testingProxy, setTestingProxy] = useState(false)
  const [proxyTestResult, setProxyTestResult] = useState<ProxyTestResult | null>(null)
  const [embyWebhookCopied, setEmbyWebhookCopied] = useState(false)
  const [syncingEmbyShadow, setSyncingEmbyShadow] = useState(false)
  const [activeTab, setActiveTab] = useState<ConfigTab>(forcedSection ?? "system")
  const currentTab = forcedSection ?? activeTab

  const showMsg = useCallback((type: "success" | "error", text: string) => {
    toast({ text, variant: type })
  }, [toast])

  useEffect(() => {
    let active = true
    apiFetch("/api/config")
      .then(async r => {
        const data = await r.json().catch(() => ({}))
        if (!r.ok || !data?.data) throw new Error(data?.error || "加载系统配置失败")
        return data
      })
      .then(data => {
        if (!active) return
        setConfig(mergeDefaults(data.data))
        setLoaded(true)
      })
      .catch(err => {
        if (active) showMsg("error", getErrorMessage(err, "加载系统配置失败"))
      })
    return () => { active = false }
  }, [showMsg])

  const persistConfig = async (nextConfig: ConfigData) => {
    const res = await apiFetch("/api/config", {
      method: "PUT",
      body: JSON.stringify({ data: nextConfig }),
    })
    const data = await res.json()
    if (!res.ok) throw new Error(data.error)
    if (data.reload_error) showMsg("error", `配置已保存，但热加载失败: ${data.reload_error}`)
  }

  const autoSaveStatus = useAutoSave(config, persistConfig, {
    enabled: loaded,
    onError: err => showMsg("error", getErrorMessage(err)),
  })

  const updateConfig = (path: string[], value: ConfigValue) => {
    setConfig(prev => updateConfigByPath(prev, path, value))
  }

  const addAdditionalEmbyServer = () => {
    setConfig(prev => ({
      ...prev,
      emby: {
        ...prev.emby,
        additional_servers: [
          ...(prev.emby.additional_servers ?? []),
          {
            ...defaultAdditionalEmbyServer,
            name: `附加 Emby ${(prev.emby.additional_servers?.length ?? 0) + 1}`,
          },
        ],
      },
    }))
  }

  const updateAdditionalEmbyServer = <K extends keyof AdditionalEmbyServerConfig>(index: number, field: K, value: AdditionalEmbyServerConfig[K]) => {
    setConfig(prev => {
      const additionalServers = [...(prev.emby.additional_servers ?? [])]
      additionalServers[index] = { ...additionalServers[index], [field]: value }
      return { ...prev, emby: { ...prev.emby, additional_servers: additionalServers } }
    })
  }

  const removeAdditionalEmbyServer = (index: number) => {
    setConfig(prev => ({
      ...prev,
      emby: {
        ...prev.emby,
        additional_servers: (prev.emby.additional_servers ?? []).filter((_, i) => i !== index),
      },
    }))
  }

  const publicHost = normalizePublicHost(config.system.public_host)
  const encodedWebhookKey = config.system.webhook_api_key ? encodeURIComponent(config.system.webhook_api_key) : "<外部接口 API Key>"
  const embyWebhookPath = `${publicHost || "http://你的Hexgate地址:2084"}/api/emby/event?key=${encodedWebhookKey}`
  const wechatWorkCallbackPath = (index: number) => `${publicHost || "http://你的Hexgate地址:2084"}/api/wechatwork/callback/${index}?key=${encodedWebhookKey}`

  const copyEmbyWebhookPath = async () => {
    try {
      await copyText(embyWebhookPath)
      setEmbyWebhookCopied(true)
      setTimeout(() => setEmbyWebhookCopied(false), 1600)
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "复制失败"))
    }
  }

  const copyWeChatWorkCallbackPath = async (index: number) => {
    try {
      await copyText(wechatWorkCallbackPath(index))
      showMsg("success", "企业微信回调地址已复制")
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "复制失败"))
    }
  }

  const syncEmbyShadow = async () => {
    setSyncingEmbyShadow(true)
    try {
      const res = await apiFetch("/api/emby/shadow/sync", { method: "POST" })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "Emby 影子库同步失败")
      const result = data.result || {}
      showMsg("success", `Emby 影子库全量同步完成：读取 ${result.total ?? 0} 集，入库 ${result.saved ?? 0} 集`)
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "Emby 影子库同步失败"))
    } finally {
      setSyncingEmbyShadow(false)
    }
  }

  const detectHost = async () => {
    setDetectingHost(true)
    try {
      const res = await apiFetch("/api/system/host")
      const data = await res.json()
      if (!res.ok) {
        showMsg("error", data.error ?? "未能探测到本机 IP，请手动填写")
        return
      }
      if (data.request_host) {
        setConfig(prev => updateConfigByPath(prev, ["system", "host"], data.request_host))
        showMsg("success", `已获取本机地址: ${data.request_host}`)
      } else if (data.detected_host) {
        setConfig(prev => updateConfigByPath(prev, ["system", "host"], data.detected_host))
        showMsg("success", `已自动探测到本机 IP: ${data.detected_host}`)
      } else if (data.host) {
        setConfig(prev => updateConfigByPath(prev, ["system", "host"], data.host))
        showMsg("success", `已获取本机地址: ${data.host}`)
      } else {
        showMsg("error", "未能探测到本机 IP，请手动填写")
      }
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "探测失败，请手动填写"))
    } finally {
      setDetectingHost(false)
    }
  }

  const testProxyLatency = async () => {
    const proxy = config.system.proxy.trim()
    if (!proxy) {
      setProxyTestResult(null)
      showMsg("error", "请先填写代理地址")
      return
    }
    setTestingProxy(true)
    setProxyTestResult(null)
    try {
      const res = await apiFetch("/api/config/proxy/test", {
        method: "POST",
        body: JSON.stringify({ proxy }),
      })
      const data = await res.json()
      setProxyTestResult(data)
      if (!res.ok) throw new Error(data.error || "代理检测失败")
      showMsg("success", `代理延迟 ${data.latency} ms`)
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "代理检测失败"))
    } finally {
      setTestingProxy(false)
    }
  }

  const nextNotificationName = (cfg: ConfigData) => `通知 #${cfg.notification.barks.length + cfg.notification.webhooks.length + cfg.notification.serverchans.length + cfg.notification.wechat_work_apps.length + 1}`

  const updateBark = <K extends keyof BarkNotification>(index: number, field: K, value: BarkNotification[K]) => {
    setConfig(prev => {
      const barks = [...prev.notification.barks]
      barks[index] = { ...barks[index], [field]: value }
      return { ...prev, notification: { ...prev.notification, barks } }
    })
  }

  const updateWebhook = <K extends keyof WebhookNotification>(index: number, field: K, value: WebhookNotification[K]) => {
    setConfig(prev => {
      const webhooks = [...prev.notification.webhooks]
      webhooks[index] = { ...webhooks[index], [field]: value }
      return { ...prev, notification: { ...prev.notification, webhooks } }
    })
  }

  const updateServerChan = <K extends keyof ServerChanNotification>(index: number, field: K, value: ServerChanNotification[K]) => {
    setConfig(prev => {
      const serverchans = [...prev.notification.serverchans]
      serverchans[index] = { ...serverchans[index], [field]: value }
      return { ...prev, notification: { ...prev.notification, serverchans } }
    })
  }

  const updateWeChatWorkApp = <K extends keyof WeChatWorkAppNotification>(index: number, field: K, value: WeChatWorkAppNotification[K]) => {
    setConfig(prev => {
      const wechatWorkApps = [...prev.notification.wechat_work_apps]
      wechatWorkApps[index] = { ...wechatWorkApps[index], [field]: value }
      return { ...prev, notification: { ...prev.notification, wechat_work_apps: wechatWorkApps } }
    })
  }

  const updateEmailNotification = <K extends keyof EmailNotification>(field: K, value: EmailNotification[K]) => {
    setConfig(prev => ({
      ...prev,
      notification: {
        ...prev.notification,
        email: { ...defaultEmailNotification, ...prev.notification.email, [field]: value },
      },
    }))
  }

  const addNotification = () => {
    setConfig(prev => ({
      ...prev,
      notification: {
        ...prev.notification,
        barks: [...prev.notification.barks, { ...defaultBarkNotification, name: nextNotificationName(prev) }],
      },
    }))
  }

  const removeNotification = (card: NotificationCard) => {
    setConfig(prev => {
      if (card.kind === "bark") {
        return { ...prev, notification: { ...prev.notification, barks: prev.notification.barks.filter((_, i) => i !== card.index) } }
      }
      if (card.kind === "webhook") {
        return { ...prev, notification: { ...prev.notification, webhooks: prev.notification.webhooks.filter((_, i) => i !== card.index) } }
      }
      if (card.kind === "serverchan") {
        return { ...prev, notification: { ...prev.notification, serverchans: prev.notification.serverchans.filter((_, i) => i !== card.index) } }
      }
      return { ...prev, notification: { ...prev.notification, wechat_work_apps: prev.notification.wechat_work_apps.filter((_, i) => i !== card.index) } }
    })
  }

  const changeNotificationKind = (card: NotificationCard, kind: NotificationKind) => {
    if (card.kind === kind) return
    setConfig(prev => {
      const barks = card.kind === "bark" ? prev.notification.barks.filter((_, i) => i !== card.index) : prev.notification.barks
      const webhooks = card.kind === "webhook" ? prev.notification.webhooks.filter((_, i) => i !== card.index) : prev.notification.webhooks
      const serverchans = card.kind === "serverchan" ? prev.notification.serverchans.filter((_, i) => i !== card.index) : prev.notification.serverchans
      const wechatWorkApps = card.kind === "wechat_work_app" ? prev.notification.wechat_work_apps.filter((_, i) => i !== card.index) : prev.notification.wechat_work_apps
      if (kind === "webhook") {
        return { ...prev, notification: { ...prev.notification, barks, serverchans, wechat_work_apps: wechatWorkApps, webhooks: [...webhooks, {
          ...defaultWebhookNotification,
          enabled: card.data.enabled,
          name: card.data.name || nextNotificationName(prev),
        }] } }
      }
      if (kind === "serverchan") {
        return { ...prev, notification: { ...prev.notification, barks, webhooks, wechat_work_apps: wechatWorkApps, serverchans: [...serverchans, {
          ...defaultServerChanNotification,
          enabled: card.data.enabled,
          name: card.data.name || nextNotificationName(prev),
        }] } }
      }
      if (kind === "wechat_work_app") {
        return { ...prev, notification: { ...prev.notification, barks, webhooks, serverchans, wechat_work_apps: [...wechatWorkApps, {
          ...defaultWeChatWorkAppNotification,
          enabled: card.data.enabled,
          name: card.data.name || nextNotificationName(prev),
        }] } }
      }
      return { ...prev, notification: { ...prev.notification, webhooks, serverchans, wechat_work_apps: wechatWorkApps, barks: [...barks, {
        ...defaultBarkNotification,
        enabled: card.data.enabled,
        name: card.data.name || nextNotificationName(prev),
      }] } }
    })
  }

  const testNotification = async () => {
    setTestingNotification(true)
    try {
      const res = await apiFetch("/api/notification/test", {
        method: "POST",
        body: JSON.stringify(notificationTest),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error)
      showMsg("success", data.message)
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err))
    } finally {
      setTestingNotification(false)
    }
  }

  if (!loaded) {
    return (
      <div className="space-y-6">
        <div className="animate-pulse space-y-4">
          <div className="h-8 w-48 bg-muted rounded" />
          <div className="h-4 w-64 bg-muted rounded" />
          <div className="h-[500px] bg-muted rounded-lg" />
        </div>
      </div>
    )
  }

  const notificationCards: NotificationCard[] = [
    ...config.notification.barks.map((data, index) => ({ kind: "bark" as const, index, data })),
    ...config.notification.webhooks.map((data, index) => ({ kind: "webhook" as const, index, data })),
    ...config.notification.serverchans.map((data, index) => ({ kind: "serverchan" as const, index, data })),
    ...config.notification.wechat_work_apps.map((data, index) => ({ kind: "wechat_work_app" as const, index, data })),
  ]

  return (
    <div className="flex h-full min-h-0 flex-col gap-4">
      {!forcedSection ? (
        <>
          <div className="flex shrink-0 items-center justify-between gap-3">
            <h1 className="text-xl font-semibold tracking-[-0.02em] text-foreground">系统设置</h1>
            <AutoSaveStatus status={autoSaveStatus} />
          </div>
          <div className="min-w-0 shrink-0 overflow-x-auto pb-1">
            <SegmentedControl<ConfigTab>
              value={activeTab}
              onChange={setActiveTab}
              options={configTabs}
              className="min-w-max"
            />
          </div>
        </>
      ) : (
        <div className="flex items-center justify-end">
          <AutoSaveStatus status={autoSaveStatus} />
        </div>
      )}

      <div className="min-h-0 flex-1 space-y-4">
      {currentTab === "system" && (
      <Card>
          <CardHeader>
            <CardTitle>网络与刮削接入</CardTitle>
            <CardDescription>配置本机 302 跳转地址、外网访问域名、代理与 TMDB API Key</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-4">
              <div className="space-y-1.5">
                <Label htmlFor="system_host">本机 IP 地址</Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="system_host"
                    value={config.system.host}
                    onChange={e => updateConfig(["system", "host"], e.target.value)}
                    placeholder="用于生成 302 跳转地址，如 192.168.1.50"
                    className="min-w-0 flex-1"
                  />
                  <Button type="button" variant="outline" size="sm" className="h-9 shrink-0" onClick={detectHost} disabled={detectingHost}>
                    {detectingHost ? <Loader2 className="mr-1 h-3.5 w-3.5 animate-spin" /> : null}
                    自动探测
                  </Button>
                </div>
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="system_public_host">外网访问地址</Label>
                <Input
                  id="system_public_host"
                  value={config.system.public_host}
                  onChange={e => updateConfig(["system", "public_host"], e.target.value)}
                  placeholder="可选，如 https://example.com:2084"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="tmdb_api_key_inline">TMDB API Key</Label>
                <Input
                  id="tmdb_api_key_inline"
                  value={config.organizer?.tmdb_api_key ?? ""}
                  onChange={e => updateConfig(["organizer", "tmdb_api_key"], e.target.value)}
                  placeholder="用于识别整理与订阅海报抓取"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="system_proxy">出站 HTTP 代理</Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="system_proxy"
                    value={config.system.proxy}
                    onChange={e => {
                      updateConfig(["system", "proxy"], e.target.value)
                      setProxyTestResult(null)
                    }}
                    placeholder="留空直连，如 http://127.0.0.1:7890"
                    className="min-w-0 flex-1"
                  />
                  <Button type="button" variant="outline" size="sm" onClick={testProxyLatency} disabled={testingProxy} className="h-9 shrink-0">
                    {testingProxy ? <Loader2 className="mr-1 h-3.5 w-3.5 animate-spin" /> : null}
                    测速
                  </Button>
                </div>
                {proxyTestResult && (
                  <div className={`break-all rounded-xl border px-3 py-2 text-xs ${proxyTestResult.error ? "border-destructive/30 bg-destructive/10 text-destructive" : "border-success/30 bg-success/10 text-success"}`}>
                    {proxyTestResult.error ? `检测失败：${proxyTestResult.error}` : `代理可用，延迟 ${proxyTestResult.latency} ms`}
                    {proxyTestResult.status_code ? ` (HTTP ${proxyTestResult.status_code})` : ""}
                  </div>
                )}
              </div>
            </div>

            <AdvancedSection
              title="高级参数"
              summary={`外部接口密钥${config.system.webhook_api_key ? "已配置" : "未配置"} · TMDB ${config.organizer?.language || "zh-CN"} / ${config.organizer?.region || "CN"}`}
            >
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
                <div className="space-y-1.5 sm:col-span-2">
                  <Label htmlFor="system_webhook_key">外部接口 API Key</Label>
                  <div className="flex items-center gap-2">
                    <Input
                      id="system_webhook_key"
                      value={config.system.webhook_api_key}
                      onChange={e => updateConfig(["system", "webhook_api_key"], e.target.value)}
                      placeholder="Emby Webhook 与分享转存公开接口共用"
                      className="min-w-0 flex-1"
                    />
                    <Button type="button" variant="outline" size="sm" className="h-9 shrink-0" onClick={() => updateConfig(["system", "webhook_api_key"], generateWebhookAPIKey())}>生成</Button>
                  </div>
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="tmdb_language_inline">TMDB 语言</Label>
                  <Input
                    id="tmdb_language_inline"
                    value={config.organizer?.language ?? "zh-CN"}
                    onChange={e => updateConfig(["organizer", "language"], e.target.value)}
                    placeholder="zh-CN"
                  />
                </div>
                <div className="space-y-1.5">
                  <Label htmlFor="tmdb_region_inline">TMDB 地区</Label>
                  <Input
                    id="tmdb_region_inline"
                    value={config.organizer?.region ?? "CN"}
                    onChange={e => updateConfig(["organizer", "region"], e.target.value)}
                    placeholder="CN"
                  />
                </div>
              </div>
            </AdvancedSection>
          </CardContent>
      </Card>
      )}

      {currentTab === "emby" && (
      <div className="space-y-4">
      <Card>
          <CardHeader>
            <CardTitle>主 Emby 服务器</CardTitle>
            <CardDescription>连接主 Emby 实例以启用 302 直连播放与媒体库同步</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
              <div className="space-y-1.5">
                <Label htmlFor="emby_url">Emby 地址</Label>
                <Input
                  id="emby_url"
                  value={config.emby.url}
                  onChange={e => updateConfig(["emby", "url"], e.target.value)}
                  placeholder="http://192.168.1.50:8096"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="emby_api_key">API 密钥</Label>
                <Input
                  id="emby_api_key"
                  value={config.emby.api_key}
                  onChange={e => updateConfig(["emby", "api_key"], e.target.value)}
                  placeholder="Emby 控制台 → 高级 → API 密钥"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="emby_hexgate_strm_path">Hexgate STRM 路径</Label>
                <Input
                  id="emby_hexgate_strm_path"
                  value={config.emby.hexgate_strm_path}
                  onChange={e => updateConfig(["emby", "hexgate_strm_path"], e.target.value)}
                  placeholder="/strm"
                />
              </div>
              <div className="space-y-1.5">
                <Label htmlFor="emby_emby_strm_path">Emby STRM 路径</Label>
                <Input
                  id="emby_emby_strm_path"
                  value={config.emby.emby_strm_path}
                  onChange={e => updateConfig(["emby", "emby_strm_path"], e.target.value)}
                  placeholder="/mnt/strm"
                />
              </div>
            </div>

            <div className="divide-y divide-border/70 overflow-hidden rounded-xl border border-border/75 bg-secondary/30">
              <label className="flex cursor-pointer items-center justify-between gap-4 px-4 py-3">
                <div>
                  <div className="text-[13.5px] font-medium text-foreground">播放预热</div>
                  <div className="text-xs text-muted-foreground">提前解析直链与下一集，缩短起播等待</div>
                </div>
                <Switch checked={config.emby.playback_preheat_enabled} onCheckedChange={v => updateConfig(["emby", "playback_preheat_enabled"], v)} />
              </label>
              {config.emby.playback_preheat_enabled && (
                <>
                  <label className="flex cursor-pointer items-center justify-between gap-4 px-4 py-3">
                    <div>
                      <div className="text-[13px] font-medium text-foreground">详情页防抖预热</div>
                      <div className="text-xs text-muted-foreground">打开 Emby 影片详情页时经 SingleFlight 防抖异步预取直链</div>
                    </div>
                    <Switch
                      checked={config.emby.detail_preheat_enabled}
                      onCheckedChange={v => updateConfig(["emby", "detail_preheat_enabled"], v)}
                    />
                  </label>
                  {config.emby.detail_preheat_enabled && (
                    <div className="flex flex-wrap items-center justify-between gap-4 px-4 py-3">
                      <div>
                        <div className="text-[13px] font-medium text-foreground">详情页预热延迟（毫秒）</div>
                        <div className="text-xs text-muted-foreground">防抖等待时间（100–30000ms），过滤快速划过详情页</div>
                      </div>
                      <Input
                        type="number"
                        min={100}
                        max={30000}
                        step={100}
                        className="h-8 w-28 text-right font-mono text-xs"
                        value={config.emby.detail_preheat_delay_ms}
                        onChange={e => {
                          const raw = Number(e.target.value)
                          const clamped = Number.isFinite(raw) ? Math.min(30000, Math.max(100, Math.round(raw))) : 800
                          updateConfig(["emby", "detail_preheat_delay_ms"], clamped)
                        }}
                      />
                    </div>
                  )}
                </>
              )}
            </div>

            <AdvancedSection
              title="联动、Webhook 与附加 Emby"
              summary={`附加 Emby ${config.emby.additional_servers?.length ?? 0} 个 · 删除同步${config.emby.delete_sync_enabled ? "已开" : "关闭"}`}
              contentClassName="space-y-4"
            >
              <div className="divide-y divide-border/70 overflow-hidden rounded-xl border border-border/75 bg-secondary/25">
                <label className="flex cursor-pointer items-center justify-between gap-3 px-3 py-3 sm:gap-4 sm:px-4">
                  <div className="min-w-0 flex-1">
                    <div className="text-[13px] font-medium text-foreground">Emby 删除同步到 STRM</div>
                    <div className="text-xs text-muted-foreground">删除 Emby 媒体条目时自动清理本地对应 .strm 文件</div>
                  </div>
                  <Switch checked={config.emby.delete_sync_enabled} onCheckedChange={v => updateConfig(["emby", "delete_sync_enabled"], v)} />
                </label>
                <label className="flex cursor-pointer items-center justify-between gap-3 px-3 py-3 sm:gap-4 sm:px-4">
                  <div className="min-w-0 flex-1">
                    <div className="text-[13px] font-medium text-foreground">同步删除远端网盘源文件</div>
                    <div className="text-xs text-muted-foreground">触发删除同步时一并清理 115 云端源文件（请谨慎开启）</div>
                  </div>
                  <Switch checked={config.emby.delete_remote_115_enabled} onCheckedChange={v => updateConfig(["emby", "delete_remote_115_enabled"], v)} />
                </label>
                <label className="flex cursor-pointer items-center justify-between gap-3 px-3 py-3 sm:gap-4 sm:px-4">
                  <div className="min-w-0 flex-1">
                    <div className="text-[13px] font-medium text-foreground">Emby 播放事件通知</div>
                    <div className="text-xs text-muted-foreground">通过已启用的通知通道推送播放开始与结束事件</div>
                  </div>
                  <Switch checked={config.emby.event_notify_enabled} onCheckedChange={v => updateConfig(["emby", "event_notify_enabled"], v)} />
                </label>
                <div className="flex flex-wrap items-center justify-between gap-2.5 px-3 py-3 sm:flex-nowrap sm:gap-3 sm:px-4">
                  <div className="min-w-0 flex-1">
                    <div className="text-[13px] font-medium text-foreground">Emby 影子库全量同步</div>
                    <div className="text-xs text-muted-foreground">手动同步已入库剧集索引供订阅去重</div>
                  </div>
                  <Button type="button" variant="outline" size="xs" onClick={syncEmbyShadow} disabled={syncingEmbyShadow} className="shrink-0">
                    {syncingEmbyShadow ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <DatabaseZap className="h-3.5 w-3.5" />}
                    {syncingEmbyShadow ? "同步中" : "全量同步"}
                  </Button>
                </div>
              </div>

              <div className="space-y-1.5">
                <Label>Emby Webhook 回调地址</Label>
                <div className="flex items-center gap-2">
                  <Input readOnly value={embyWebhookPath} className="min-w-0 flex-1 font-mono text-xs" />
                  <Button type="button" variant="outline" size="icon" className="shrink-0" onClick={copyEmbyWebhookPath} title="复制 Webhook 地址">
                    {embyWebhookCopied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                  </Button>
                </div>
              </div>

              <div className="space-y-3 pt-1">
                <div className="flex items-center justify-between gap-2">
                  <div>
                    <div className="text-[13px] font-medium text-foreground">附加 Emby 实例</div>
                    <div className="text-xs text-muted-foreground">为副 Emby 分配 2077–2082 独立 302 反代端口</div>
                  </div>
                  <Button type="button" variant="outline" size="xs" onClick={addAdditionalEmbyServer} className="shrink-0">
                    <Plus className="h-3.5 w-3.5" />添加
                  </Button>
                </div>
                {(config.emby.additional_servers ?? []).length > 0 && (
                  <div className="grid grid-cols-1 gap-3 xl:grid-cols-2">
                    {(config.emby.additional_servers ?? []).map((server, index) => (
                      <div key={index} className="space-y-3 rounded-xl border border-border/75 bg-secondary/30 p-3.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2">
                            <EditableAdditionalEmbyName
                              value={server.name}
                              fallback={`附加 Emby ${index + 1}`}
                              onSave={name => updateAdditionalEmbyServer(index, "name", name)}
                            />
                            <label className="flex cursor-pointer items-center gap-1.5">
                              <Switch checked={server.enabled} onCheckedChange={v => updateAdditionalEmbyServer(index, "enabled", v)} />
                              <span className="whitespace-nowrap text-xs text-muted-foreground">启用</span>
                            </label>
                          </div>
                          <Button type="button" variant="ghost" size="icon-sm" className="shrink-0" onClick={() => removeAdditionalEmbyServer(index)} title="删除附加 Emby">
                            <Trash2 className="h-3.5 w-3.5 text-destructive" />
                          </Button>
                        </div>
                        <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-[minmax(0,1fr)_104px]">
                          <Input
                            value={server.url}
                            onChange={e => updateAdditionalEmbyServer(index, "url", e.target.value)}
                            placeholder="http://192.168.1.50:8096"
                          />
                          <Input
                            type="number"
                            min={2077}
                            max={2082}
                            value={server.port || ""}
                            onChange={e => updateAdditionalEmbyServer(index, "port", Number(e.target.value) || 0)}
                            placeholder={String(2077 + index)}
                          />
                        </div>
                        <Input
                          value={server.api_key}
                          onChange={e => updateAdditionalEmbyServer(index, "api_key", e.target.value)}
                          placeholder="Emby API 密钥"
                        />
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </AdvancedSection>
          </CardContent>
      </Card>
      </div>
      )}

      {currentTab === "tmdb" && (
      <Card>
          <CardHeader>
            <CardTitle>TMDB 刮削配置</CardTitle>
            <CardDescription>用于识别整理与资源订阅时的影视剧元数据匹配与海报抓取</CardDescription>
          </CardHeader>
          <CardContent className="space-y-4">
            <div className="grid grid-cols-1 sm:grid-cols-[2fr_1fr_1fr] gap-4">
              <div className="space-y-2">
                <Label htmlFor="tmdb_api_key">API Key</Label>
                <Input
                  id="tmdb_api_key"
                  value={config.organizer?.tmdb_api_key ?? ""}
                  onChange={e => updateConfig(["organizer", "tmdb_api_key"], e.target.value)}
                  placeholder="TMDB API Key"
                />
                <p className="text-xs text-muted-foreground">从 TMDB 官网申请的 API Key，用于识别整理时识别媒体信息</p>
              </div>
              <div className="space-y-2">
                <Label htmlFor="tmdb_language">语言</Label>
                <Input
                  id="tmdb_language"
                  value={config.organizer?.language ?? "zh-CN"}
                  onChange={e => updateConfig(["organizer", "language"], e.target.value)}
                  placeholder="zh-CN"
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="tmdb_region">地区</Label>
                <Input
                  id="tmdb_region"
                  value={config.organizer?.region ?? "CN"}
                  onChange={e => updateConfig(["organizer", "region"], e.target.value)}
                  placeholder="CN"
                />
              </div>
            </div>
          </CardContent>
      </Card>
      )}

      {currentTab === "notification" && (
      <Card>
          <CardHeader className="flex flex-col gap-3 space-y-0 sm:flex-row sm:items-center sm:justify-between">
            <div className="min-w-0 space-y-1">
              <CardTitle>全局通知与推送通道</CardTitle>
              <CardDescription>统一管理 Bark、Webhook、Server酱、企业微信应用及 SMTP 邀请邮件</CardDescription>
            </div>
            <div className="flex shrink-0 flex-wrap items-center gap-3">
              <label className="flex cursor-pointer items-center gap-2 whitespace-nowrap text-[13px] font-medium">
                <Switch checked={config.notification.enabled} onCheckedChange={v => updateConfig(["notification", "enabled"], v)} />
                启用通知
              </label>
              <Button type="button" size="xs" variant="outline" onClick={addNotification}>
                <Plus className="h-3.5 w-3.5" />
                新增通道
              </Button>
            </div>
          </CardHeader>
          <CardContent className="space-y-4">
            <EventSelector
              label="通知事件"
              options={notificationEventOptions}
              value={config.notification.events ?? []}
              onChange={events => updateConfig(["notification", "events"], events)}
            />

            <div className="rounded-xl border border-border/75 bg-secondary/30 p-3.5 sm:p-4">
              <div className="flex items-start justify-between gap-3">
                <div className="min-w-0 flex-1">
                  <h4 className="text-sm font-medium">邀请邮件 SMTP</h4>
                  <p className="mt-0.5 text-xs text-muted-foreground">仅用于向新用户发送 Emby 邀请链接，未启用时自动收起</p>
                </div>
                <label className="flex shrink-0 cursor-pointer items-center gap-2 whitespace-nowrap text-sm">
                  <Switch checked={config.notification.email?.enabled ?? false} onCheckedChange={v => updateEmailNotification("enabled", v)} />
                  启用
                </label>
              </div>
              {config.notification.email?.enabled && (
                <div className="mt-3.5 grid grid-cols-1 gap-3 border-t border-border/70 pt-3.5 md:grid-cols-2 xl:grid-cols-3">
                  <div className="space-y-1.5">
                    <Label>SMTP 主机</Label>
                    <Input value={config.notification.email?.host ?? ""} onChange={e => updateEmailNotification("host", e.target.value)} placeholder="smtp.example.com" />
                  </div>
                  <div className="space-y-1.5">
                    <Label>端口</Label>
                    <Input value={config.notification.email?.port ?? "587"} onChange={e => updateEmailNotification("port", e.target.value)} placeholder="587" />
                  </div>
                  <div className="space-y-1.5">
                    <Label>发件人</Label>
                    <Input value={config.notification.email?.from ?? ""} onChange={e => updateEmailNotification("from", e.target.value)} placeholder="Hexgate <noreply@example.com>" />
                  </div>
                  <div className="space-y-1.5">
                    <Label>账号</Label>
                    <Input value={config.notification.email?.username ?? ""} onChange={e => updateEmailNotification("username", e.target.value)} placeholder="SMTP 用户名" />
                  </div>
                  <div className="space-y-1.5 md:col-span-2">
                    <Label>密码 / 授权码</Label>
                    <Input type="password" value={config.notification.email?.password ?? ""} onChange={e => updateEmailNotification("password", e.target.value)} placeholder="SMTP 密码或授权码" />
                  </div>
                </div>
              )}
            </div>

            {notificationCards.length === 0 && (
              <div className="rounded-xl border border-dashed border-border px-4 py-6 text-center text-xs text-muted-foreground">还没有通知通道，点击右上角「新增通道」添加</div>
            )}
            <div className="space-y-3">
              {notificationCards.map(card => (
                <div key={`${card.kind}-${card.index}`} className="rounded-xl border border-border/75 bg-secondary/30 p-4">
                  {card.kind === "bark" ? (
                    <div className="grid gap-3 lg:grid-cols-[104px_minmax(0,140px)_minmax(0,1fr)_auto] lg:items-start">
                      <div className="space-y-2">
                        <Label>通知方式</Label>
                        <NotificationKindSelect value={card.kind} onChange={kind => changeNotificationKind(card, kind)} />
                      </div>
                      <div className="space-y-2">
                        <Label>名称</Label>
                        <Input
                          value={card.data.name}
                          onChange={e => updateBark(card.index, "name", e.target.value)}
                          placeholder={`通知 #${notificationCards.findIndex(item => item.kind === card.kind && item.index === card.index) + 1}`}
                        />
                      </div>
                      <div className="space-y-2">
                        <Label>完整推送地址</Label>
                        <Input value={card.data.url} onChange={e => updateBark(card.index, "url", e.target.value)} placeholder="https://api.day.app/你的Key" />
                      </div>
                      <div className="flex items-center justify-between gap-2 lg:justify-end lg:pt-7">
                        <label className="flex items-center gap-2 text-sm">
                          <Switch checked={card.data.enabled} onCheckedChange={v => updateBark(card.index, "enabled", v)} />
                          启用
                        </label>
                        <Button type="button" size="icon-sm" variant="ghost" onClick={() => removeNotification(card)} title="删除通知">
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      </div>
                    </div>
                  ) : card.kind === "webhook" ? (
                    <div className="grid gap-3 lg:grid-cols-[104px_minmax(0,140px)_minmax(0,1fr)_auto] lg:items-start">
                      <div className="space-y-2">
                        <Label>通知方式</Label>
                        <NotificationKindSelect value={card.kind} onChange={kind => changeNotificationKind(card, kind)} />
                      </div>
                      <div className="space-y-2">
                        <Label>名称</Label>
                        <Input
                          value={card.data.name}
                          onChange={e => updateWebhook(card.index, "name", e.target.value)}
                          placeholder={`通知 #${notificationCards.findIndex(item => item.kind === card.kind && item.index === card.index) + 1}`}
                        />
                      </div>
                      <div className="space-y-2 lg:row-span-2 lg:flex lg:h-full lg:flex-col lg:self-stretch">
                        <Label>Body 模板</Label>
                        <Textarea
                          value={card.data.body}
                          onChange={e => updateWebhook(card.index, "body", e.target.value)}
                          placeholder={`{
  "source": "hexgate",
  "title": "{{title}}",
  "content": "{{content}}",
  "image": "{{image}}",
  "icon": "{{icon}}",
  "timestamp": "{{timestamp}}"
}`}
                          className="min-h-[104px] resize-y overflow-y-auto font-mono lg:flex-1"
                        />
                      </div>
                      <div className="flex items-center justify-between gap-2 lg:justify-end lg:pt-7">
                        <label className="flex items-center gap-2 text-sm">
                          <Switch checked={card.data.enabled} onCheckedChange={v => updateWebhook(card.index, "enabled", v)} />
                          启用
                        </label>
                        <Button type="button" size="icon-sm" variant="ghost" onClick={() => removeNotification(card)} title="删除通知">
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      </div>
                      <div className="space-y-2 lg:col-span-2">
                        <Label>Webhook URL</Label>
                        <Input value={card.data.url} onChange={e => updateWebhook(card.index, "url", e.target.value)} placeholder="https://example.com/webhook" />
                      </div>
                    </div>
                  ) : card.kind === "serverchan" ? (
                    <div className="grid gap-3 lg:grid-cols-[104px_minmax(0,140px)_minmax(0,1fr)_minmax(0,1fr)_auto] lg:items-start">
                      <div className="space-y-2">
                        <Label>通知方式</Label>
                        <NotificationKindSelect value={card.kind} onChange={kind => changeNotificationKind(card, kind)} />
                      </div>
                      <div className="space-y-2">
                        <Label>名称</Label>
                        <Input
                          value={card.data.name}
                          onChange={e => updateServerChan(card.index, "name", e.target.value)}
                          placeholder={`通知 #${notificationCards.findIndex(item => item.kind === card.kind && item.index === card.index) + 1}`}
                        />
                      </div>
                      <div className="space-y-2">
                        <Label>UID</Label>
                        <Input value={card.data.uid} onChange={e => updateServerChan(card.index, "uid", e.target.value)} placeholder="你的 UID" />
                      </div>
                      <div className="space-y-2">
                        <Label>SendKey</Label>
                        <Input value={card.data.sendkey} onChange={e => updateServerChan(card.index, "sendkey", e.target.value)} placeholder="你的 SendKey" />
                      </div>
                      <div className="flex items-center justify-between gap-2 lg:justify-end lg:pt-7">
                        <label className="flex items-center gap-2 text-sm">
                          <Switch checked={card.data.enabled} onCheckedChange={v => updateServerChan(card.index, "enabled", v)} />
                          启用
                        </label>
                        <Button type="button" size="icon-sm" variant="ghost" onClick={() => removeNotification(card)} title="删除通知">
                          <Trash2 className="h-4 w-4" />
                        </Button>
                      </div>
                      <div className="space-y-2 lg:col-start-3">
                        <Label>标签</Label>
                        <Input value={card.data.tags} onChange={e => updateServerChan(card.index, "tags", e.target.value)} placeholder="Hexgate" />
                      </div>
                      <div className="space-y-2">
                        <Label>摘要</Label>
                        <Input value={card.data.short} onChange={e => updateServerChan(card.index, "short", e.target.value)} placeholder="留空自动使用正文" />
                      </div>
                    </div>
                  ) : (
                    <div className="space-y-3">
                      <div className="grid gap-3 lg:grid-cols-[104px_minmax(0,180px)_minmax(0,1fr)_auto] lg:items-start">
                        <div className="space-y-2">
                          <Label>通知方式</Label>
                          <NotificationKindSelect value={card.kind} onChange={kind => changeNotificationKind(card, kind)} />
                        </div>
                        <div className="space-y-2">
                          <Label>名称</Label>
                          <Input
                            value={card.data.name}
                            onChange={e => updateWeChatWorkApp(card.index, "name", e.target.value)}
                            placeholder={`通知 #${notificationCards.findIndex(item => item.kind === card.kind && item.index === card.index) + 1}`}
                          />
                        </div>
                        <div className="space-y-2">
                          <Label>管理员白名单</Label>
                          <Input value={card.data.admin_users} onChange={e => updateWeChatWorkApp(card.index, "admin_users", e.target.value)} placeholder="默认 @all，多个 UserID 用逗号或换行分隔" />
                        </div>
                        <div className="flex items-center justify-between gap-2 lg:justify-end lg:pt-7">
                          <label className="flex items-center gap-2 text-sm">
                            <Switch checked={card.data.enabled} onCheckedChange={v => updateWeChatWorkApp(card.index, "enabled", v)} />
                            启用
                          </label>
                          <Button type="button" size="icon-sm" variant="ghost" onClick={() => removeNotification(card)} title="删除通知">
                            <Trash2 className="h-4 w-4" />
                          </Button>
                        </div>
                      </div>
                      <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-4">
                        <div className="space-y-2">
                          <Label>企业ID</Label>
                          <Input value={card.data.corp_id} onChange={e => updateWeChatWorkApp(card.index, "corp_id", e.target.value)} placeholder="wwxxxxxxxxxxxxxxxx" />
                        </div>
                        <div className="space-y-2">
                          <Label>应用 AgentId</Label>
                          <Input value={card.data.agent_id} onChange={e => updateWeChatWorkApp(card.index, "agent_id", e.target.value)} placeholder="1000005" />
                        </div>
                        <div className="space-y-2">
                          <Label>应用 Secret</Label>
                          <Input value={card.data.secret} onChange={e => updateWeChatWorkApp(card.index, "secret", e.target.value)} placeholder="企业微信自建应用的 Secret" />
                        </div>
                        <div className="space-y-2">
                          <Label>代理地址</Label>
                          <Input value={card.data.proxy_url} onChange={e => updateWeChatWorkApp(card.index, "proxy_url", e.target.value)} placeholder="留空使用企业微信官方接口" />
                        </div>
                        <div className="space-y-2">
                          <Label>Token</Label>
                          <Input value={card.data.token} onChange={e => updateWeChatWorkApp(card.index, "token", e.target.value)} placeholder="API 接收消息配置中的 Token" />
                        </div>
                        <div className="space-y-2">
                          <Label>EncodingAESKey</Label>
                          <Input value={card.data.encoding_aes_key} onChange={e => updateWeChatWorkApp(card.index, "encoding_aes_key", e.target.value)} placeholder="API 接收消息配置中的 EncodingAESKey" />
                        </div>
                        <div className="space-y-2 md:col-span-2 xl:col-span-2">
                          <Label>接收消息服务器 URL</Label>
                          <div className="flex items-center gap-2">
                            <Input readOnly value={wechatWorkCallbackPath(card.index)} className="min-w-0 flex-1" />
                            <Button type="button" variant="outline" size="icon" className="shrink-0" onClick={() => copyWeChatWorkCallbackPath(card.index)} title="复制企业微信回调地址">
                              <Copy className="h-3.5 w-3.5" />
                            </Button>
                          </div>
                        </div>
                      </div>
                    </div>
                  )}
                  {card.kind === "webhook" && (
                    <p className="mt-2 text-xs text-muted-foreground">留空使用默认 JSON；支持 {"{{title}}"}、{"{{content}}"}、{"{{image}}"}、{"{{icon}}"}</p>
                  )}
                </div>
              ))}
            </div>

            <Dialog>
              <DialogTrigger asChild>
                <Button size="xs" variant="outline" disabled={!config.notification.enabled}>
                  <Send className="mr-2 h-3.5 w-3.5" />
                  测试通知
                </Button>
              </DialogTrigger>
              <DialogContent className="max-w-lg">
                <DialogHeader>
                  <DialogTitle>测试通知</DialogTitle>
                  <DialogDescription>发送一条测试消息到已启用的通知通道。</DialogDescription>
                </DialogHeader>
                <div className="grid gap-4">
                  <div className="space-y-2">
                    <Label>测试标题</Label>
                    <Input value={notificationTest.title} onChange={e => setNotificationTest(prev => ({ ...prev, title: e.target.value }))} />
                  </div>
                  <div className="space-y-2">
                    <Label>测试内容</Label>
                    <Textarea value={notificationTest.content} onChange={e => setNotificationTest(prev => ({ ...prev, content: e.target.value }))} className="min-h-[88px]" />
                  </div>
                </div>
                <DialogFooter>
                  <Button size="xs" onClick={testNotification} disabled={testingNotification || !config.notification.enabled}>
                    {testingNotification ? <Loader2 className="mr-2 h-3.5 w-3.5 animate-spin" /> : <Send className="mr-2 h-3.5 w-3.5" />}
                    发送测试通知
                  </Button>
                </DialogFooter>
              </DialogContent>
            </Dialog>
          </CardContent>
      </Card>
      )}

      </div>
    </div>
  )
}
