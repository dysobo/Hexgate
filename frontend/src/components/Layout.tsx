import { useCallback, useEffect, useMemo, useState } from "react"
import { NavLink, Outlet, useLocation, useNavigate } from "react-router-dom"
import {
  FolderOpen,
  LayoutDashboard,
  Moon,
  ScrollText,
  Search,
  Settings,
  Sparkles,
  Sun,
  Tv,
  Workflow,
} from "lucide-react"
import { apiFetch, applyTheme, applyUiTheme, cn } from "@/lib/utils"
import { normalizeTheme, type ProfileData } from "@/lib/config"
import { useTheme } from "@/lib/theme"
import { useUiModulePrefs } from "@/lib/uiModules"
import { HexgateLogo } from "@/components/HexgateLogo"
import AccountMenu from "@/components/AccountMenu"
import CommandPalette from "@/components/CommandPalette"
import MobileBottomDock, { type DockNavItem } from "@/components/MobileBottomDock"

const defaultProfile: ProfileData = {
  display_name: "admin",
  email: "",
  avatar_url: "/avater.jpg",
  theme: "system",
  ui_theme: "default",
}

function isNavActive(pathname: string, item: DockNavItem) {
  if (item.end) return pathname === item.to
  return pathname === item.to || pathname.startsWith(`${item.to}/`)
}

export default function Layout() {
  const location = useLocation()
  const navigate = useNavigate()
  const { colorMode, setColorMode } = useTheme()
  const [modulePrefs] = useUiModulePrefs()
  const [cmdkOpen, setCmdkOpen] = useState(false)
  const [profile, setProfile] = useState<ProfileData>(defaultProfile)

  const isDark =
    colorMode === "dark" ||
    (colorMode === "system" &&
      typeof window !== "undefined" &&
      window.matchMedia("(prefers-color-scheme: dark)").matches)

  const navItems = useMemo<DockNavItem[]>(() => {
    return [
      { to: "/", label: "总览", shortLabel: "总览", icon: LayoutDashboard, end: true, mobilePrimary: true },
      { to: "/pipeline", label: "媒体管线", shortLabel: "管线", icon: Workflow, mobilePrimary: true },
      ...(modulePrefs.subscriptions
        ? [{ to: "/discover", label: "订阅", shortLabel: "订阅", icon: Sparkles, mobilePrimary: true }]
        : []),
      { to: "/emby", label: "Emby", shortLabel: "Emby", icon: Tv, mobilePrimary: true },
      { to: "/settings", label: "设置", shortLabel: "设置", icon: Settings, mobilePrimary: true },
    ]
  }, [modulePrefs.subscriptions])

  const loadProfile = useCallback(() => {
    apiFetch("/api/profile")
      .then(r => r.json())
      .then(data => {
        const nextProfile: ProfileData = {
          display_name: data?.data?.display_name || defaultProfile.display_name,
          email: data?.data?.email ?? "",
          avatar_url: data?.data?.avatar_url || defaultProfile.avatar_url,
          theme: normalizeTheme(data?.data?.theme),
          ui_theme: "default",
        }
        setProfile(nextProfile)
        applyTheme(nextProfile.theme)
        applyUiTheme("default")
      })
      .catch(() => {
        setProfile(defaultProfile)
      })
  }, [])

  useEffect(() => {
    loadProfile()
    window.addEventListener("hexgate:profile-updated", loadProfile)
    return () => window.removeEventListener("hexgate:profile-updated", loadProfile)
  }, [loadProfile])

  return (
    <div className="relative flex h-dvh flex-col overflow-hidden bg-background text-foreground">
      {/* Minimal Unified Top Navigation Bar */}
      <header className="hg-glass pt-safe sticky top-0 z-30 shrink-0 border-b border-border/80">
        <div className="mx-auto flex h-14 w-full max-w-[1240px] items-center justify-between gap-3 px-4 sm:px-6">
          {/* Left: Brand */}
          <NavLink to="/" className="flex shrink-0 items-center gap-2.5 text-foreground group">
            <span className="flex h-7.5 w-7.5 shrink-0 items-center justify-center rounded-[9px] bg-gradient-to-br from-[var(--mdy-accent)] to-[#6d5dfc] text-white shadow-[0_4px_14px_color-mix(in_srgb,var(--mdy-accent)_30%,transparent)] transition-transform duration-200 group-hover:scale-[1.04]">
              <HexgateLogo className="h-[16px] w-[16px] text-white" />
            </span>
            <span className="text-[15px] font-bold tracking-[-0.025em]">Hexgate</span>
          </NavLink>

          {/* Center: Desktop Labeled Pill Navigation */}
          <nav
            aria-label="主导航"
            className="hidden md:flex items-center gap-0.5 rounded-full border border-border bg-secondary/75 p-1"
          >
            {navItems.map(item => {
              const Icon = item.icon
              const active = isNavActive(location.pathname, item)
              return (
                <NavLink
                  key={item.to}
                  to={item.to}
                  end={item.end}
                  aria-current={active ? "page" : undefined}
                  className={cn(
                    "inline-flex h-8 items-center gap-1.5 rounded-full px-3.5 text-[13px] transition-all",
                    active
                      ? "bg-card font-semibold text-foreground shadow-xs"
                      : "font-medium text-muted-foreground hover:text-foreground"
                  )}
                >
                  <Icon className={cn("h-[14.5px] w-[14.5px]", active ? "text-primary" : "opacity-75")} strokeWidth={active ? 2.15 : 1.9} />
                  <span>{item.label}</span>
                </NavLink>
              )
            })}
          </nav>

          {/* Right: Quick Search + Utility Icons (Files / Logs / Theme) + Account */}
          <div className="flex shrink-0 items-center gap-1.5">
            <button
              type="button"
              onClick={() => setCmdkOpen(true)}
              className="flex h-8 w-8 items-center justify-center rounded-full border border-border bg-card text-[12.5px] text-muted-foreground transition-all hover:border-[var(--hg-hairline-strong)] hover:bg-[hsl(var(--bg-card-hover))] hover:text-foreground lg:w-auto lg:gap-2.5 lg:px-3 cursor-pointer"
              aria-label="搜索页面或设置 (⌘K)"
              title="搜索页面或设置 (⌘K)"
            >
              <Search className="h-3.5 w-3.5" />
              <span className="hidden lg:inline">搜索</span>
              <kbd className="hidden rounded border border-border bg-secondary px-1.5 py-0.2 font-mono text-[10px] text-muted-foreground lg:inline-block">
                ⌘K
              </kbd>
            </button>

            <NavLink
              to="/files"
              className={({ isActive }) =>
                cn(
                  "flex h-8 w-8 items-center justify-center rounded-full border border-border bg-card text-muted-foreground transition-colors hover:border-[var(--hg-hairline-strong)] hover:text-foreground",
                  isActive && "border-primary/40 bg-[var(--color-surface-active)] text-primary"
                )
              }
              title="文件管理"
              aria-label="文件管理"
            >
              <FolderOpen className="h-3.5 w-3.5" />
            </NavLink>

            <NavLink
              to="/logs"
              className={({ isActive }) =>
                cn(
                  "flex h-8 w-8 items-center justify-center rounded-full border border-border bg-card text-muted-foreground transition-colors hover:border-[var(--hg-hairline-strong)] hover:text-foreground",
                  isActive && "border-primary/40 bg-[var(--color-surface-active)] text-primary"
                )
              }
              title="系统日志"
              aria-label="系统日志"
            >
              <ScrollText className="h-3.5 w-3.5" />
            </NavLink>

            <button
              type="button"
              onClick={() => setColorMode(isDark ? "light" : "dark")}
              className="flex h-8 w-8 items-center justify-center rounded-full border border-border bg-card text-muted-foreground transition-colors hover:border-[var(--hg-hairline-strong)] hover:bg-[hsl(var(--bg-card-hover))] hover:text-foreground cursor-pointer"
              title={isDark ? "切换为浅色模式" : "切换为深色模式"}
              aria-label={isDark ? "切换为浅色模式" : "切换为深色模式"}
            >
              {isDark ? <Sun className="h-3.5 w-3.5" /> : <Moon className="h-3.5 w-3.5" />}
            </button>

            <AccountMenu
              profile={profile}
              placement="bottom"
              onOpenAccountSettings={() => navigate("/settings/general")}
            />
          </div>
        </div>
      </header>

      {/* Main Scrollable Stage — Clean Viewport Without Desktop Bottom Dock Obstruction */}
      <main className="min-w-0 flex-1 overflow-y-auto overflow-x-hidden [-webkit-overflow-scrolling:touch]">
        <div
          key={location.pathname.split("/")[1] || "home"}
          className="mdy-page-enter mx-auto w-full max-w-[1240px] px-4 pt-5 pb-[calc(var(--mobile-dock-clearance)+env(safe-area-inset-bottom,0px)+12px)] sm:px-6 md:pt-6 md:pb-12"
        >
          <Outlet />
        </div>
      </main>

      {/* Mobile Bottom Dock Only */}
      <MobileBottomDock items={navItems} />

      <CommandPalette open={cmdkOpen} onOpenChange={setCmdkOpen} />
    </div>
  )
}
