import { useCallback, useEffect, useMemo, useState } from "react"
import { useNavigate, useParams, useSearchParams } from "react-router-dom"
import {
  Bell,
  ChevronLeft,
  ChevronRight,
  Cloud,
  Film,
  Globe,
  Puzzle,
  Search,
  type LucideIcon,
} from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Switch } from "@/components/ui/switch"
import { cn } from "@/lib/utils"
import { useUiModulePrefs } from "@/lib/uiModules"
import ConfigPage from "@/pages/Config"
import AccountPage from "@/pages/Account"
import PlaybackMonitorPage from "@/pages/PlaybackMonitor"
import HexPoolPage from "@/pages/HexPool"
import SourcePluginsPanel from "@/pages/subscriptions/SourcePluginsPanel"
import DownloadersPanel from "@/pages/subscriptions/DownloadersPanel"
import AccountAndAboutPanel from "@/pages/settings/AccountAndAboutPanel"

export type SettingsSectionId =
  | "general"
  | "storage"
  | "emby"
  | "extensions"
  | "notify"

type SettingsCategory = {
  id: SettingsSectionId
  label: string
  subtitle: string
  icon: LucideIcon
  color: string
  keywords: string
}

const CATEGORIES: SettingsCategory[] = [
  {
    id: "general",
    label: "基础与偏好",
    subtitle: "网络接入、TMDB 密钥、外观主题、管理员凭据与版本",
    icon: Globe,
    color: "#1d62f0",
    keywords: "ip host domain proxy webhook api key tmdb admin profile password avatar theme dark light about version 网络 代理 域名 管理员 密码 头像 主题 关于",
  },
  {
    id: "storage",
    label: "存储池",
    subtitle: "115 主副号池扫码、流控策略与 WebDAV / OpenList 插件",
    icon: Cloud,
    color: "#0ea5e9",
    keywords: "115 cookie 扫码 开放平台 openlist webdav qps 签到 秒传 同播 访客清理 存储池",
  },
  {
    id: "emby",
    label: "Emby 与风控",
    subtitle: "Emby 302 接入、预热、多 IP 并发与客户端风控规则",
    icon: Film,
    color: "#24a159",
    keywords: "emby 302 预热 删除联动 webhook 影子库 风控 ip 并发 客户端 白名单 monitor",
  },
  {
    id: "extensions",
    label: "扩展与协作",
    subtitle: "功能模块显隐、资源源插件、PT 站点、下载器与 HexPool",
    icon: Puzzle,
    color: "#6d5dfc",
    keywords: "source plugin downloader pansou tg pt anime mikan nyaa dmhy 动漫 qbittorrent transmission hexpool 协作 插件 下载器 订阅源 模块",
  },
  {
    id: "notify",
    label: "通知通道",
    subtitle: "事件点选、Bark、企业微信应用、Server 酱、Webhook 与 SMTP",
    icon: Bell,
    color: "#ef4444",
    keywords: "notify notification smtp 邮件 bark serverchan 企微 webhook 推送 测试通知",
  },
]

function resolveSectionId(raw?: string): { id: SettingsSectionId; explicit: boolean; defaultExtTab?: "hexpool" } {
  if (!raw) return { id: "general", explicit: false }
  if (raw === "account" || raw === "pipeline") return { id: "general", explicit: true }
  if (raw === "hexpool") return { id: "extensions", explicit: true, defaultExtTab: "hexpool" }
  const found = CATEGORIES.find(c => c.id === raw)
  return found ? { id: found.id, explicit: true } : { id: "general", explicit: false }
}

function GeneralSettingsCombined() {
  return (
    <div className="space-y-6">
      <ConfigPage section="system" />
      <AccountAndAboutPanel />
    </div>
  )
}

function EmbySettingsCombined() {
  return (
    <div className="space-y-5">
      <ConfigPage section="emby" />
      <PlaybackMonitorPage mode="rules" />
    </div>
  )
}

type ExtensionsTab = "general" | "pt" | "downloaders" | "hexpool"

function parseExtensionsTab(raw: string | null | undefined, fallback: ExtensionsTab = "general"): ExtensionsTab {
  if (raw === "pt" || raw === "downloaders" || raw === "hexpool" || raw === "general") return raw
  return fallback
}

function ExtensionsSettingsCombined({ initialTab = "general" }: { initialTab?: ExtensionsTab }) {
  const [searchParams, setSearchParams] = useSearchParams()
  const [modulePrefs, updateModulePrefs] = useUiModulePrefs()
  const [extTab, setExtTab] = useState<ExtensionsTab>(() => parseExtensionsTab(searchParams.get("tab"), initialTab))
  const [sourceCounts, setSourceCounts] = useState<{ general: number; pt: number } | null>(null)
  const [downloaderCount, setDownloaderCount] = useState<number | null>(null)

  useEffect(() => {
    const paramTab = searchParams.get("tab")
    if (paramTab) {
      setExtTab(parseExtensionsTab(paramTab, initialTab))
    } else {
      setExtTab(initialTab)
    }
  }, [searchParams, initialTab])

  const handleTabChange = (next: ExtensionsTab) => {
    setExtTab(next)
    setSearchParams({ tab: next }, { replace: true })
  }

  const handleSourceCounts = useCallback((counts: { general: number; pt: number }) => {
    setSourceCounts(counts)
  }, [])

  const handleDownloaderCount = useCallback((count: number) => {
    setDownloaderCount(count)
  }, [])

  const tabBar = (
    <SegmentedControl
      value={extTab}
      onChange={handleTabChange}
      options={[
        {
          value: "general",
          label: (
            <>
              <span className="sm:hidden">网盘源{sourceCounts ? ` (${sourceCounts.general})` : ""}</span>
              <span className="hidden sm:inline">{sourceCounts ? `网盘与动漫源 (${sourceCounts.general})` : "网盘与动漫源"}</span>
            </>
          ),
        },
        {
          value: "pt",
          label: (
            <>
              <span className="sm:hidden">PT{sourceCounts ? ` (${sourceCounts.pt})` : ""}</span>
              <span className="hidden sm:inline">{sourceCounts ? `PT 站点 (${sourceCounts.pt})` : "PT 站点"}</span>
            </>
          ),
        },
        {
          value: "downloaders",
          label: (
            <>
              <span className="sm:hidden">下载器{downloaderCount !== null ? ` (${downloaderCount})` : ""}</span>
              <span className="hidden sm:inline">{downloaderCount !== null ? `下载器与硬链 (${downloaderCount})` : "下载器与硬链"}</span>
            </>
          ),
        },
        {
          value: "hexpool",
          label: (
            <>
              <span className="sm:hidden">HexPool</span>
              <span className="hidden sm:inline">HexPool 协作</span>
            </>
          ),
        },
      ]}
      className="w-fit max-w-full overflow-x-auto"
    />
  )

  return (
    <div className="space-y-5">
      {/* Lightweight Module Visibility Toggles */}
      <section className="space-y-2">
        <div className="px-1 text-xs font-semibold text-muted-foreground">主导航扩展模块显隐</div>
        <div className="hg-inset-group divide-y divide-border">
          <label className="flex cursor-pointer items-center justify-between gap-4 px-4 py-3">
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <span className="text-[13.5px] font-medium text-foreground">资源订阅与追更</span>
                <Badge variant={modulePrefs.subscriptions ? "success" : "outline"}>
                  {modulePrefs.subscriptions ? "已显示" : "已隐藏"}
                </Badge>
              </div>
              <div className="mt-0.5 text-xs text-muted-foreground">关闭后从主导航隐藏订阅入口，不影响已有底层配置</div>
            </div>
            <Switch
              checked={modulePrefs.subscriptions}
              onCheckedChange={v => updateModulePrefs({ subscriptions: v })}
            />
          </label>
        </div>
      </section>

      <div className="space-y-4">
        {extTab === "hexpool" ? (
          <>
            {tabBar}
            <HexPoolPage />
          </>
        ) : extTab === "downloaders" ? (
          <DownloadersPanel tabBar={tabBar} onCountChange={handleDownloaderCount} />
        ) : (
          <SourcePluginsPanel view={extTab} tabBar={tabBar} onCountsChange={handleSourceCounts} />
        )}
      </div>
    </div>
  )
}

export default function SettingsCenter() {
  const { section } = useParams<{ section?: string }>()
  const navigate = useNavigate()
  const [searchQuery, setSearchQuery] = useState("")

  const resolved = useMemo(() => resolveSectionId(section), [section])
  const activeId = resolved.id
  const hasExplicitSection = resolved.explicit
  const activeCategory = CATEGORIES.find(c => c.id === activeId) ?? CATEGORIES[0]

  const matchedCategories = useMemo(() => {
    const q = searchQuery.trim().toLowerCase()
    if (!q) return []
    return CATEGORIES.filter(
      c =>
        c.label.toLowerCase().includes(q) ||
        c.subtitle.toLowerCase().includes(q) ||
        c.keywords.toLowerCase().includes(q)
    )
  }, [searchQuery])

  const selectCategory = (id: SettingsSectionId) => {
    setSearchQuery("")
    navigate(`/settings/${id}`)
  }

  const ActiveIcon = activeCategory.icon
  const isSearching = Boolean(searchQuery.trim())

  return (
    <div className="space-y-5">
      {/* Compact Heading */}
      <div className={cn("flex items-center justify-between gap-3", hasExplicitSection && "hidden lg:flex")}>
        <h1 className="text-[21px] sm:text-[24px] font-bold tracking-[-0.03em] text-foreground">
          设置
        </h1>
      </div>

      {/* Mobile Search Bar */}
      {!hasExplicitSection && (
        <div className="relative lg:hidden">
          <Search className="pointer-events-none absolute left-3.5 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
          <input
            type="text"
            value={searchQuery}
            onChange={e => setSearchQuery(e.target.value)}
            placeholder="搜索设置（如 115 / 风控 / TMDB / 通知）"
            className="h-10.5 w-full rounded-2xl border border-border bg-card pl-10 pr-4 text-[14px] text-foreground shadow-[var(--hg-shadow-card)] outline-none transition-all placeholder:text-muted-foreground focus:border-primary focus:ring-2 focus:ring-ring"
          />
        </div>
      )}

      {/* Mobile Hub List (5 Flat Clean Items) */}
      {!hasExplicitSection && !isSearching && (
        <div className="hg-inset-group divide-y divide-border/80 lg:hidden">
          {CATEGORIES.map(cat => {
            const Icon = cat.icon
            return (
              <button
                key={cat.id}
                type="button"
                onClick={() => selectCategory(cat.id)}
                className="flex w-full items-center justify-between gap-3 px-4 py-3.5 text-left transition-colors active:bg-[var(--color-surface-hover)] cursor-pointer"
              >
                <div className="flex min-w-0 items-center gap-3">
                  <span
                    className="flex h-8 w-8 shrink-0 items-center justify-center rounded-[10px] text-white shadow-xs"
                    style={{ backgroundColor: cat.color }}
                  >
                    <Icon className="h-4 w-4" />
                  </span>
                  <div className="min-w-0">
                    <div className="text-[14px] font-semibold text-foreground">{cat.label}</div>
                    <div className="truncate text-[12px] text-muted-foreground">{cat.subtitle}</div>
                  </div>
                </div>
                <ChevronRight className="h-4 w-4 shrink-0 text-muted-foreground/75" />
              </button>
            )
          })}
        </div>
      )}

      {/* Desktop 2-Column Shell */}
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-[204px_minmax(0,1fr)] lg:items-start">
        <aside className="hidden min-w-0 space-y-3 lg:sticky lg:top-6 lg:block">
          <div className="relative">
            <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
            <input
              type="text"
              value={searchQuery}
              onChange={e => setSearchQuery(e.target.value)}
              placeholder="搜索设置..."
              className="h-9 w-full rounded-xl border border-border bg-card pl-8.5 pr-3 text-[13px] text-foreground shadow-[var(--hg-shadow-card)] outline-none transition-all placeholder:text-muted-foreground focus:border-primary focus:ring-2 focus:ring-ring"
            />
          </div>

          <nav className="space-y-1">
            {CATEGORIES.map(cat => {
              const Icon = cat.icon
              const active = !isSearching && cat.id === activeId
              return (
                <button
                  key={cat.id}
                  type="button"
                  onClick={() => selectCategory(cat.id)}
                  className={cn(
                    "flex w-full items-center gap-2.5 rounded-xl px-2.5 py-2 text-left text-[13.5px] transition-all cursor-pointer",
                    active
                      ? "bg-[var(--color-surface-active)] font-semibold text-primary"
                      : "font-medium text-muted-foreground hover:bg-card hover:text-foreground"
                  )}
                >
                  <span
                    className="flex h-6.5 w-6.5 shrink-0 items-center justify-center rounded-[8px] text-white shadow-xs"
                    style={{ backgroundColor: cat.color }}
                  >
                    <Icon className="h-3.5 w-3.5" />
                  </span>
                  <span className="truncate">{cat.label}</span>
                </button>
              )
            })}
          </nav>
        </aside>

        {/* Right Settings Stage */}
        <section
          className={cn(
            "min-w-0 max-w-[980px] space-y-5",
            !hasExplicitSection && !isSearching && "hidden lg:block"
          )}
        >
          {isSearching ? (
            <div className="space-y-3">
              <div className="text-[13px] text-muted-foreground">
                搜索 “{searchQuery.trim()}” 找到 {matchedCategories.length} 个相关分区
              </div>
              <div className="hg-inset-group divide-y divide-border">
                {matchedCategories.length === 0 ? (
                  <div className="p-8 text-center text-[13px] text-muted-foreground">
                    未找到匹配的设置项，试试“115”、“Emby”、“风控”、“TMDB”或“通知”。
                  </div>
                ) : (
                  matchedCategories.map(cat => {
                    const Icon = cat.icon
                    return (
                      <button
                        key={cat.id}
                        type="button"
                        onClick={() => selectCategory(cat.id)}
                        className="flex w-full items-center justify-between gap-4 p-4 text-left transition-colors hover:bg-[var(--color-surface-hover)] cursor-pointer"
                      >
                        <div className="flex min-w-0 items-center gap-3.5">
                          <span
                            className="flex h-8.5 w-8.5 shrink-0 items-center justify-center rounded-xl text-white shadow-xs"
                            style={{ backgroundColor: cat.color }}
                          >
                            <Icon className="h-4 w-4" />
                          </span>
                          <div className="min-w-0">
                            <div className="text-[14px] font-semibold text-foreground">{cat.label}</div>
                            <div className="truncate text-xs text-muted-foreground">{cat.subtitle}</div>
                          </div>
                        </div>
                        <ChevronRight className="h-4 w-4 shrink-0 text-muted-foreground" />
                      </button>
                    )
                  })
                )}
              </div>
            </div>
          ) : (
            <>
              <button
                type="button"
                onClick={() => navigate("/settings")}
                className="inline-flex items-center gap-1 rounded-full border border-border bg-card px-3 py-1.5 text-[12.5px] font-medium text-muted-foreground transition-colors hover:text-foreground lg:hidden cursor-pointer"
              >
                <ChevronLeft className="h-3.5 w-3.5" />
                返回设置
              </button>

              <header className="flex items-center gap-3">
                <span
                  className="flex h-9 w-9 shrink-0 items-center justify-center rounded-[11px] text-white shadow-xs"
                  style={{ backgroundColor: activeCategory.color }}
                >
                  <ActiveIcon className="h-4.5 w-4.5" />
                </span>
                <div className="min-w-0">
                  <h2 className="text-[18px] sm:text-[20px] font-bold tracking-[-0.025em] text-foreground">
                    {activeCategory.label}
                  </h2>
                  <p className="text-[12.5px] text-muted-foreground">{activeCategory.subtitle}</p>
                </div>
              </header>

              {activeId === "general" && <GeneralSettingsCombined />}
              {activeId === "storage" && <AccountPage embedded />}
              {activeId === "emby" && <EmbySettingsCombined />}
              {activeId === "extensions" && <ExtensionsSettingsCombined initialTab={resolved.defaultExtTab ?? "general"} />}
              {activeId === "notify" && <ConfigPage section="notification" />}
            </>
          )}
        </section>
      </div>
    </div>
  )
}
