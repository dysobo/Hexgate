import { useEffect, useMemo, useState } from "react"
import {
  Check,
  Cloud,
  Code2,
  Copy,
  FlaskConical,
  KeyRound,
  Plus,
  Puzzle,
  RefreshCw,
  Rss,
  Search,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
} from "lucide-react"
import { apiFetch } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import SlidePanel from "@/components/SlidePanel"
import type { PTManagementState } from "./usePTManagement"
import type {
  PTCookieSyncConfigView,
  PTCookieSyncReport,
  PTSiteCatalogItem,
} from "./types"

function ptSearchModeLabel(mode?: string): string {
  switch (mode) {
    case "rss_only":
      return "仅被动 RSS"
    case "always_active":
      return "持续主动补搜"
    default:
      return "首搜后转纯 RSS"
  }
}

function formatRelativeSyncTime(iso?: string): string {
  if (!iso) return ""
  const ts = Date.parse(iso)
  if (!Number.isFinite(ts)) return ""
  const diffMin = Math.max(0, Math.round((Date.now() - ts) / 60000))
  if (diffMin < 1) return "刚刚同步"
  if (diffMin < 60) return `${diffMin} 分钟前同步`
  const diffHour = Math.round(diffMin / 60)
  if (diffHour < 24) return `${diffHour} 小时前同步`
  return new Date(ts).toLocaleDateString()
}

export function PTPolicySummaryStrip({
  syncConfig,
  syncLoading,
  lastReport,
  onOpenDrawer,
  onOpenCustomAdapters,
}: {
  syncConfig: PTCookieSyncConfigView | null
  syncLoading: boolean
  lastReport: PTCookieSyncReport | null
  onOpenDrawer: () => void
  onOpenCustomAdapters?: () => void
}) {
  const ccEnabled = Boolean(syncConfig?.cookiecloud_enabled)
  const verifyRSS = syncConfig?.pt_verify_rss_metadata !== false
  const pollMin = syncConfig?.feed_poll_interval_minutes || 20
  const lastSyncRel = formatRelativeSyncTime(lastReport?.synced_at)

  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-border bg-card px-4 py-2.5 text-xs shadow-xs">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-muted-foreground">
        <span className="inline-flex items-center gap-1.5">
          <span className="h-2 w-2 rounded-full bg-emerald-500" />
          <span>
            策略：<strong className="font-medium text-foreground">{syncLoading ? "加载中..." : ptSearchModeLabel(syncConfig?.pt_search_mode)}</strong>
            {!syncLoading && `（${pollMin} 分钟轮询）`}
          </span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className={`h-2 w-2 rounded-full ${ccEnabled ? "bg-emerald-500" : "bg-muted-foreground/40"}`} />
          <span>
            CookieCloud：<strong className="font-medium text-foreground">{ccEnabled ? "已启用" : "未启用"}</strong>
            {ccEnabled && lastSyncRel ? `（${lastSyncRel}）` : ""}
          </span>
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span>
            详情核验：<strong className="font-medium text-foreground">{verifyRSS ? "自动校验 Free / H&R" : "已关闭"}</strong>
          </span>
        </span>
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {onOpenCustomAdapters && (
          <Button type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs" onClick={onOpenCustomAdapters}>
            <Code2 className="mr-1.5 h-3.5 w-3.5" />
            自定义脚本适配
          </Button>
        )}
        <Button type="button" variant="outline" size="sm" className="h-7 px-2.5 text-xs" onClick={onOpenDrawer}>
          <SlidersHorizontal className="mr-1.5 h-3.5 w-3.5" />
          配置策略与同步
        </Button>
      </div>
    </div>
  )
}

export function PTSiteCatalogModal({
  open,
  onOpenChange,
  sites,
  siteConfigDir,
  loading,
  onRefresh,
  onSelectSitePreset,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  sites: PTSiteCatalogItem[]
  siteConfigDir: string
  loading: boolean
  onRefresh: () => void
  onSelectSitePreset: (site: PTSiteCatalogItem) => void
}) {
  const [search, setSearch] = useState("")
  const [filterMode, setFilterMode] = useState<"all" | "unconfigured" | "configured">("all")

  useEffect(() => {
    if (!open) {
      setSearch("")
      setFilterMode("all")
    }
  }, [open])

  const configuredCount = useMemo(() => sites.filter(s => s.configured).length, [sites])

  const filteredSites = useMemo(() => {
    const q = search.trim().toLowerCase()
    return sites.filter(s => {
      if (filterMode === "configured" && !s.configured) return false
      if (filterMode === "unconfigured" && s.configured) return false
      if (!q) return true
      const hay = [s.id, s.name, s.base_url || "", ...(s.domains || [])].join(" ").toLowerCase()
      return hay.includes(q)
    })
  }, [sites, search, filterMode])

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-2xl">
        <DialogHeader>
          <DialogTitle>接入 PT 站点（内置站点库 · {configuredCount}/{sites.length} 已接入）</DialogTitle>
          <DialogDescription>
            内置主流中文 PT 站点域名、驱动与默认限流，点选即可快速接入；自定义站可放 YAML 至{" "}
            <code className="rounded bg-muted px-1">{siteConfigDir}</code>
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            <div className="relative min-w-[200px] flex-1">
              <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
              <Input
                className="h-8 pl-8 text-xs"
                placeholder="搜索站点名称、ID 或域名（如 hdsky / mteam / audiences）..."
                value={search}
                onChange={e => setSearch(e.target.value)}
              />
            </div>
            <div className="flex items-center gap-1">
              {(["all", "unconfigured", "configured"] as const).map(mode => (
                <Button
                  key={mode}
                  type="button"
                  size="sm"
                  variant={filterMode === mode ? "default" : "outline"}
                  className="h-8 px-2.5 text-xs"
                  onClick={() => setFilterMode(mode)}
                >
                  {mode === "all" ? "全部" : mode === "configured" ? `已接入 (${configuredCount})` : "未接入"}
                </Button>
              ))}
              <Button
                type="button"
                variant="ghost"
                size="icon-sm"
                className="h-8 w-8"
                disabled={loading}
                onClick={onRefresh}
                title="刷新站点库"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
              </Button>
            </div>
          </div>

          <div className="max-h-[54vh] overflow-y-auto pr-1">
            {filteredSites.length === 0 ? (
              <p className="py-10 text-center text-muted-foreground">未找到匹配的 PT 站点预设</p>
            ) : (
              <div className="grid gap-2 sm:grid-cols-2">
                {filteredSites.map(site => {
                  const isApiKey = site.auth_type === "apikey" || site.driver === "mteam_api"
                  return (
                    <div
                      key={site.id}
                      className={`flex items-center justify-between gap-2.5 rounded-xl border px-3 py-2.5 transition-colors ${
                        site.configured
                          ? "border-emerald-500/30 bg-emerald-500/5"
                          : "border-border bg-card hover:border-primary/40 hover:bg-muted/30"
                      }`}
                    >
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-1.5">
                          <span className="truncate font-semibold text-foreground" title={site.name}>
                            {site.name}
                          </span>
                          <Badge variant={isApiKey ? "warning" : "outline"} className="shrink-0 px-1.5 py-0 text-[10px]">
                            {isApiKey ? "API Key" : "Cookie"}
                          </Badge>
                          {site.hr_seed_hours ? (
                            <Badge variant="outline" className="shrink-0 px-1.5 py-0 text-[10px]">
                              H&amp;R {site.hr_seed_hours}h
                            </Badge>
                          ) : null}
                          {site.source === "custom" && (
                            <Badge variant="blue" className="shrink-0 px-1.5 py-0 text-[10px]">YAML</Badge>
                          )}
                        </div>
                        <p className="mt-0.5 truncate text-[11px] text-muted-foreground" title={site.base_url}>
                          {site.base_url || site.id}
                        </p>
                      </div>
                      <Button
                        type="button"
                        size="sm"
                        variant={site.configured ? "outline" : "default"}
                        className="h-7 shrink-0 px-2.5 text-xs"
                        onClick={() => {
                          onOpenChange(false)
                          onSelectSitePreset(site)
                        }}
                      >
                        {site.configured ? (
                          "编辑"
                        ) : (
                          <>
                            <Plus className="mr-1 h-3 w-3" />
                            接入
                          </>
                        )}
                      </Button>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>

        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>关闭</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function PTPolicyDrawer({
  open,
  onClose,
  ptState,
  onSynced,
}: {
  open: boolean
  onClose: () => void
  ptState: PTManagementState
  onSynced?: () => void
}) {
  const { toast } = useToast()
  const { syncConfig, syncLoading, lastReport, setLastReport, loadCatalog, loadSyncConfig } = ptState

  const [syncTab, setSyncTab] = useState<"policy" | "cookiecloud" | "extension">("policy")
  const [ccEnabled, setCcEnabled] = useState(false)
  const [ccURL, setCcURL] = useState("")
  const [ccUUID, setCcUUID] = useState("")
  const [ccPassword, setCcPassword] = useState("")
  const [ccInterval, setCcInterval] = useState("60")
  const [ccAutoCreate, setCcAutoCreate] = useState(true)
  const [ccUserAgent, setCcUserAgent] = useState("")
  const [extAutoCreate, setExtAutoCreate] = useState(true)
  const [ptSearchMode, setPtSearchMode] = useState<"initial_then_rss" | "rss_only" | "always_active">("initial_then_rss")
  const [ptFallback24h, setPtFallback24h] = useState(false)
  const [ptVerifyRSS, setPtVerifyRSS] = useState(true)
  const [feedPollInterval, setFeedPollInterval] = useState("20")

  const [savingSync, setSavingSync] = useState(false)
  const [runningSync, setRunningSync] = useState(false)
  const [rotatingToken, setRotatingToken] = useState(false)
  const [freshExtToken, setFreshExtToken] = useState("")
  const [copiedKey, setCopiedKey] = useState("")

  useEffect(() => {
    if (!syncConfig) return
    setCcEnabled(Boolean(syncConfig.cookiecloud_enabled))
    setCcURL(syncConfig.cookiecloud_url || "")
    setCcUUID(syncConfig.cookiecloud_uuid || "")
    setCcPassword("")
    setCcInterval(String(syncConfig.cookiecloud_interval_min || 60))
    setCcAutoCreate(Boolean(syncConfig.cookiecloud_auto_create))
    setCcUserAgent(syncConfig.cookiecloud_user_agent || "")
    setExtAutoCreate(Boolean(syncConfig.extension_auto_create))
    const mode = syncConfig.pt_search_mode
    if (mode === "rss_only" || mode === "always_active" || mode === "initial_then_rss") {
      setPtSearchMode(mode)
    } else {
      setPtSearchMode("initial_then_rss")
    }
    setPtFallback24h(Boolean(syncConfig.pt_fallback_24h_enabled))
    setPtVerifyRSS(syncConfig.pt_verify_rss_metadata !== false)
    setFeedPollInterval(String(syncConfig.feed_poll_interval_minutes || 20))
  }, [syncConfig])

  const saveSyncSettings = async () => {
    setSavingSync(true)
    try {
      const res = await apiFetch("/api/pt/cookie-sync/config", {
        method: "PUT",
        body: JSON.stringify({
          cookiecloud_enabled: ccEnabled,
          cookiecloud_url: ccURL.trim(),
          cookiecloud_uuid: ccUUID.trim(),
          cookiecloud_password: ccPassword.trim(),
          cookiecloud_interval_min: Number(ccInterval) || 60,
          cookiecloud_auto_create: ccAutoCreate,
          cookiecloud_user_agent: ccUserAgent.trim(),
          extension_auto_create: extAutoCreate,
          pt_search_mode: ptSearchMode,
          pt_fallback_24h_enabled: ptFallback24h,
          pt_verify_rss_metadata: ptVerifyRSS,
          feed_poll_interval_minutes: Math.max(1, Number(feedPollInterval) || 20),
        }),
      })
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "保存 PT 策略配置失败")
      }
      toast({ variant: "success", text: json.message || "PT 策略与同步配置已保存" })
      setCcPassword("")
      await loadSyncConfig()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "保存失败") })
    } finally {
      setSavingSync(false)
    }
  }

  const runCookieCloudNow = async (dryRun: boolean) => {
    setRunningSync(true)
    try {
      const res = await apiFetch("/api/pt/cookie-sync/run", {
        method: "POST",
        body: JSON.stringify({
          dry_run: dryRun,
          auto_create: ccAutoCreate,
          cookiecloud_url: ccURL.trim(),
          cookiecloud_uuid: ccUUID.trim(),
          cookiecloud_password: ccPassword.trim(),
          cookiecloud_user_agent: ccUserAgent.trim(),
        }),
      })
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "CookieCloud 同步失败")
      }
      const rep = json.data as PTCookieSyncReport
      setLastReport(rep)
      toast({
        variant: "success",
        text: `${dryRun ? "试运行完成" : "CookieCloud 同步完成"}：${rep.summary}`,
      })
      if (!dryRun && (rep.updated > 0 || rep.created > 0)) {
        await loadCatalog()
        onSynced?.()
      }
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "CookieCloud 同步失败") })
    } finally {
      setRunningSync(false)
    }
  }

  const rotateExtensionToken = async () => {
    setRotatingToken(true)
    try {
      const res = await apiFetch("/api/pt/cookie-sync/extension-token/rotate", { method: "POST" })
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "生成扩展同步令牌失败")
      }
      setFreshExtToken(String(json.token || ""))
      toast({ variant: "success", text: "已生成新的浏览器扩展同步令牌，请立即复制保存" })
      await loadSyncConfig()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "生成令牌失败") })
    } finally {
      setRotatingToken(false)
    }
  }

  const revokeExtensionToken = async () => {
    if (!window.confirm("确定吊销浏览器扩展同步令牌吗？已连接的浏览器扩展将无法继续推送 Cookie。")) return
    setRotatingToken(true)
    try {
      const res = await apiFetch("/api/pt/cookie-sync/extension-token", { method: "DELETE" })
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "吊销令牌失败")
      }
      setFreshExtToken("")
      toast({ variant: "success", text: json.message || "扩展同步令牌已吊销" })
      await loadSyncConfig()
    } catch (err) {
      toast({ variant: "error", text: getErrorMessage(err, "吊销令牌失败") })
    } finally {
      setRotatingToken(false)
    }
  }

  const copyText = async (key: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text)
      setCopiedKey(key)
      setTimeout(() => setCopiedKey(prev => (prev === key ? "" : prev)), 1500)
      toast({ variant: "success", text: "已复制到剪贴板" })
    } catch {
      toast({ variant: "error", text: "复制失败，请手动复制" })
    }
  }

  const origin = typeof window !== "undefined" ? window.location.origin : "http://your-hexgate"
  const pushCurlExample = `curl -X POST "${origin}/api/pt/extension/cookies" \\
  -H "X-Sync-Token: ${freshExtToken || "<你的扩展同步令牌>"}" \\
  -H "Content-Type: application/json" \\
  -d '{"url":"https://hdsky.me","cookie":"c_secure_uid=...; c_secure_pass=...","auto_create":true}'`

  return (
    <SlidePanel
      open={open}
      onClose={onClose}
      title="PT 找种策略 & Cookie 自动同步"
      description="全局应用于所有已启用的 PT 站点，动漫/公开 BT 源不受 PT 搜站限制"
      width="560px"
    >
      <div className="space-y-4 text-xs">
        <SegmentedControl
          value={syncTab}
          onChange={setSyncTab}
          options={[
            {
              value: "policy",
              label: (
                <span className="inline-flex items-center gap-1.5">
                  <Rss className="hidden sm:inline h-3.5 w-3.5" />
                  <span className="sm:hidden">RSS 策略</span>
                  <span className="hidden sm:inline">RSS 与找种策略</span>
                </span>
              ),
            },
            {
              value: "cookiecloud",
              label: (
                <span className="inline-flex items-center gap-1.5">
                  <Cloud className="hidden sm:inline h-3.5 w-3.5" />
                  CookieCloud
                </span>
              ),
            },
            {
              value: "extension",
              label: (
                <span className="inline-flex items-center gap-1.5">
                  <Puzzle className="hidden sm:inline h-3.5 w-3.5" />
                  <span className="sm:hidden">扩展同步</span>
                  <span className="hidden sm:inline">浏览器扩展</span>
                </span>
              ),
            },
          ]}
          className="w-full"
        />

        {syncLoading ? (
          <p className="py-8 text-center text-muted-foreground">正在加载 PT 策略与同步配置...</p>
        ) : syncTab === "policy" ? (
          <div className="space-y-3.5">
            <div className="space-y-2">
              <Label className="text-xs font-medium">PT 站点日常找种模式（手动点击「立即搜索」始终可用）</Label>
              <div className="space-y-2">
                {[
                  {
                    value: "initial_then_rss" as const,
                    title: "首搜后转纯 RSS（推荐）",
                    desc: "新订阅 / 新集播出时主动搜站 1 次拉齐存量，日常只走 RSS 零刷站",
                  },
                  {
                    value: "rss_only" as const,
                    title: "仅走 RSS 被动追更",
                    desc: "定时任务永不主动搜 PT 站，仅靠 RSS 匹配，老资源靠手动点搜",
                  },
                  {
                    value: "always_active" as const,
                    title: "持续定时主动补搜",
                    desc: "保留传统退避定时搜站（30~180 分钟递增），适合无 RSS 站点",
                  },
                ].map(opt => {
                  const active = ptSearchMode === opt.value
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      onClick={() => setPtSearchMode(opt.value)}
                      className={`w-full rounded-xl border p-3 text-left transition-colors cursor-pointer ${
                        active
                          ? "border-primary bg-primary/8"
                          : "border-border bg-card hover:bg-muted/40"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-semibold text-foreground">{opt.title}</span>
                        {active && <Badge variant="success" className="text-[10px]">当前</Badge>}
                      </div>
                      <p className="mt-1 text-[11px] text-muted-foreground">{opt.desc}</p>
                    </button>
                  )
                })}
              </div>
            </div>

            <div className="divide-y divide-border rounded-xl border border-border bg-card">
              <div className="flex items-start justify-between gap-3 p-3.5">
                <div className="space-y-0.5">
                  <div className="font-medium text-foreground">RSS 命中按需核验 Free / H&amp;R / 做种数</div>
                  <p className="text-[11px] text-muted-foreground">
                    仅对通过标题与画质筛选的 1~3 条 RSS 命中候选查一次详情页补齐促销与 H&amp;R 并缓存 14 天
                  </p>
                </div>
                <Switch checked={ptVerifyRSS} onCheckedChange={setPtVerifyRSS} />
              </div>

              <div className="flex items-start justify-between gap-3 p-3.5">
                <div className="space-y-0.5">
                  <div className="font-medium text-foreground">24 小时缺集低频兜底搜索</div>
                  <p className="text-[11px] text-muted-foreground">
                    首搜后转纯 RSS 模式下，若已播缺口超过 24 小时仍未被 RSS 捕获，允许低频补搜 1 次 PT 站
                  </p>
                </div>
                <Switch
                  checked={ptFallback24h}
                  disabled={ptSearchMode !== "initial_then_rss"}
                  onCheckedChange={setPtFallback24h}
                />
              </div>

              <div className="space-y-1.5 p-3.5">
                <Label className="text-xs">被动 RSS / Feed 轮询间隔（分钟）</Label>
                <div className="flex flex-col gap-1.5 sm:flex-row sm:items-center sm:gap-2.5">
                  <Input
                    type="number"
                    min={1}
                    max={1440}
                    className="h-9 sm:h-8 w-28 shrink-0 text-xs"
                    value={feedPollInterval}
                    onChange={e => setFeedPollInterval(e.target.value)}
                  />
                  <span className="min-w-0 text-[11px] text-muted-foreground">
                    默认 20 分钟；未被引用的站点及追平空窗期自动休眠，支持 ETag / 304 缓存
                  </span>
                </div>
              </div>
            </div>

            <div className="flex justify-end">
              <Button type="button" size="sm" disabled={savingSync} onClick={() => void saveSyncSettings()}>
                {savingSync ? "保存中..." : "保存策略配置"}
              </Button>
            </div>
          </div>
        ) : syncTab === "cookiecloud" ? (
          <div className="space-y-3.5">
            <div className="divide-y divide-border rounded-xl border border-border bg-card">
              <label className="flex items-center justify-between gap-3 p-3.5 cursor-pointer">
                <div>
                  <div className="font-medium text-foreground">开启 CookieCloud 定时自动同步</div>
                  <p className="text-[11px] text-muted-foreground">自动保活已接入 PT 站点 Cookie 并补全缺失 Passkey</p>
                </div>
                <Switch checked={ccEnabled} onCheckedChange={setCcEnabled} />
              </label>
              <label className="flex items-center justify-between gap-3 p-3.5 cursor-pointer">
                <div>
                  <div className="font-medium text-foreground">命中内置 PT 站时自动创建源实例</div>
                  <p className="text-[11px] text-muted-foreground">首次同步发现已登录的新站点时自动加入「我的 PT 站点」</p>
                </div>
                <Switch checked={ccAutoCreate} onCheckedChange={setCcAutoCreate} />
              </label>
            </div>

            <div className="space-y-3 rounded-xl border border-border bg-card p-3.5">
              <div className="space-y-1">
                <Label className="text-xs">CookieCloud 服务器地址</Label>
                <Input
                  className="h-8 text-xs"
                  placeholder="https://cookiecloud.example.com 或 http://127.0.0.1:8088"
                  value={ccURL}
                  onChange={e => setCcURL(e.target.value)}
                />
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <Label className="text-xs">用户 Key (UUID)</Label>
                  <Input
                    className="h-8 text-xs"
                    placeholder="CookieCloud 插件中的用户 KEY"
                    value={ccUUID}
                    onChange={e => setCcUUID(e.target.value)}
                  />
                </div>
                <div className="space-y-1">
                  <Label className="text-xs">定时同步间隔（分钟）</Label>
                  <Input
                    type="number"
                    min={15}
                    max={1440}
                    className="h-8 text-xs"
                    value={ccInterval}
                    onChange={e => setCcInterval(e.target.value)}
                  />
                </div>
              </div>
              <div className="space-y-1">
                <div className="flex items-center justify-between">
                  <Label className="text-xs">端到端加密密码</Label>
                  {syncConfig?.cookiecloud_has_password && ccPassword === "" && (
                    <span className="text-[11px] text-emerald-600 dark:text-emerald-400">已保存（留空不变）</span>
                  )}
                </div>
                <Input
                  type="password"
                  className="h-8 text-xs"
                  placeholder="CookieCloud 端到端加密密码"
                  value={ccPassword}
                  onChange={e => setCcPassword(e.target.value)}
                />
              </div>
              <div className="space-y-1">
                <Label className="text-xs">默认 User-Agent（可选）</Label>
                <Input
                  className="h-8 text-xs"
                  placeholder="留空使用默认 UA"
                  value={ccUserAgent}
                  onChange={e => setCcUserAgent(e.target.value)}
                />
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <Button type="button" size="sm" disabled={savingSync} onClick={() => void saveSyncSettings()}>
                {savingSync ? "保存中..." : "保存配置"}
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={runningSync}
                onClick={() => void runCookieCloudNow(true)}
              >
                <FlaskConical className="mr-1.5 h-3.5 w-3.5" />
                {runningSync ? "拉取中..." : "试运行预览"}
              </Button>
              <Button
                type="button"
                size="sm"
                variant="outline"
                disabled={runningSync}
                onClick={() => void runCookieCloudNow(false)}
              >
                <RefreshCw className={`mr-1.5 h-3.5 w-3.5 ${runningSync ? "animate-spin" : ""}`} />
                立即同步一次
              </Button>
            </div>
          </div>
        ) : (
          <div className="space-y-3.5">
            <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-border bg-card p-3.5">
              <div className="flex min-w-0 flex-1 items-start gap-2.5">
                <KeyRound className="mt-0.5 h-4 w-4 shrink-0 text-primary" />
                <div className="min-w-0">
                  <p className="font-medium text-foreground">
                    浏览器扩展同步令牌{" "}
                    {syncConfig?.extension_has_token ? (
                      <Badge variant="success" className="ml-1 text-[10px]">已启用 ({syncConfig.extension_token_preview})</Badge>
                    ) : (
                      <Badge variant="outline" className="ml-1 text-[10px]">未生成</Badge>
                    )}
                  </p>
                  <p className="text-[11px] text-muted-foreground">
                    仅限调用 /api/pt/extension/* 同步 Cookie，不支持管理操作
                  </p>
                </div>
              </div>
              <div className="flex items-center gap-1.5">
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 text-xs"
                  disabled={rotatingToken}
                  onClick={() => void rotateExtensionToken()}
                >
                  {syncConfig?.extension_has_token ? "轮换令牌" : "生成同步令牌"}
                </Button>
                {syncConfig?.extension_has_token && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    className="h-7 px-2 text-rose-500"
                    disabled={rotatingToken}
                    onClick={() => void revokeExtensionToken()}
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </Button>
                )}
              </div>
            </div>

            {freshExtToken && (
              <div className="flex items-center justify-between gap-2 rounded-xl border border-emerald-500/40 bg-emerald-500/10 p-3">
                <div className="min-w-0">
                  <p className="text-[11px] font-medium text-emerald-700 dark:text-emerald-300">
                    新令牌仅显示一次，请立即复制到扩展中：
                  </p>
                  <code className="block truncate font-mono text-xs text-foreground">{freshExtToken}</code>
                </div>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  className="h-7 shrink-0 text-xs"
                  onClick={() => void copyText("token", freshExtToken)}
                >
                  {copiedKey === "token" ? <Check className="mr-1 h-3 w-3" /> : <Copy className="mr-1 h-3 w-3" />}
                  复制
                </Button>
              </div>
            )}

            <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-border bg-card p-3">
              <label className="flex min-w-0 flex-1 items-center gap-2 cursor-pointer">
                <Switch checked={extAutoCreate} onCheckedChange={setExtAutoCreate} />
                <span>允许扩展推送命中内置 PT 站时自动创建源实例</span>
              </label>
              <Button type="button" size="sm" variant="outline" className="h-7 shrink-0 text-xs" disabled={savingSync} onClick={() => void saveSyncSettings()}>
                保存开关
              </Button>
            </div>

            <div className="space-y-2 rounded-xl border border-border bg-card p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-foreground">扩展推送接口示例（已开启 CORS）</span>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  className="h-6 shrink-0 px-2 text-[11px]"
                  onClick={() => void copyText("curl", pushCurlExample)}
                >
                  {copiedKey === "curl" ? <Check className="mr-1 h-3 w-3" /> : <Copy className="mr-1 h-3 w-3" />}
                  复制示例
                </Button>
              </div>
              <p className="break-words text-[11px] text-muted-foreground">
                探活：<code className="break-all rounded bg-muted px-1">GET {origin}/api/pt/extension/ping</code> · 支持站：
                <code className="break-all rounded bg-muted px-1">GET {origin}/api/pt/extension/sites</code>
              </p>
              <pre className="max-w-full overflow-x-auto rounded-lg bg-muted/60 p-2.5 font-mono text-[11px] text-foreground">
                {pushCurlExample}
              </pre>
            </div>
          </div>
        )}

        {lastReport && (
          <div className="space-y-2 rounded-xl border border-border bg-muted/30 p-3.5">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <ShieldCheck className="h-3.5 w-3.5 text-emerald-500" />
                <span className="font-medium text-foreground">
                  {lastReport.dry_run ? "试运行预览结果" : "最近一次同步结果"}（{lastReport.source === "cookiecloud" ? "CookieCloud" : "浏览器扩展"}）
                </span>
              </div>
              <span className="text-[11px] text-muted-foreground">
                {new Date(lastReport.synced_at).toLocaleString()}
              </span>
            </div>
            <p className="text-[11px] text-foreground">{lastReport.summary}</p>
            {lastReport.items && lastReport.items.length > 0 && (
              <div className="max-h-44 space-y-1 overflow-y-auto pr-1">
                {lastReport.items.map((it, idx) => (
                  <div
                    key={`${it.site_id}-${it.instance_id || idx}`}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border/70 bg-background/80 px-2.5 py-1.5 text-[11px]"
                  >
                    <div className="flex items-center gap-1.5">
                      <span className="font-medium text-foreground">{it.site_name || it.site_id}</span>
                      {it.matched_domain && <span className="text-muted-foreground">({it.matched_domain})</span>}
                    </div>
                    <div className="flex items-center gap-1.5">
                      <Badge
                        variant={
                          it.action === "updated" || it.action === "created"
                            ? "success"
                            : it.action === "unchanged"
                              ? "outline"
                              : "default"
                        }
                        className="text-[10px]"
                      >
                        {it.action === "updated"
                          ? "已更新"
                          : it.action === "created"
                            ? "已新建"
                            : it.action === "unchanged"
                              ? "无变化"
                              : "跳过"}
                      </Badge>
                      {it.message && <span className="text-muted-foreground">{it.message}</span>}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </div>
    </SlidePanel>
  )
}
