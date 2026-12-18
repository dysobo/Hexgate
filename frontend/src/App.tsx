import { Suspense, lazy, useEffect } from "react"
import { BrowserRouter, Routes, Route, Navigate } from "react-router-dom"
import { getToken } from "@/lib/utils"
import Layout from "@/components/Layout"
import { ToastProvider } from "@/components/ui/toast"

const CHUNK_RELOAD_KEY = "hexgate:chunk-reload"

function isChunkLoadError(error: unknown) {
  const message = error instanceof Error ? error.message : String(error)
  return /chunk|dynamically imported module|module script/i.test(message)
}

function lazyWithReload<T extends React.ComponentType<unknown>>(loader: () => Promise<{ default: T }>) {
  return lazy(() =>
    loader()
      .then(mod => {
        sessionStorage.removeItem(CHUNK_RELOAD_KEY)
        return mod
      })
      .catch(error => {
        if (isChunkLoadError(error) && sessionStorage.getItem(CHUNK_RELOAD_KEY) !== "1") {
          sessionStorage.setItem(CHUNK_RELOAD_KEY, "1")
          window.location.reload()
          return new Promise<{ default: T }>(() => undefined)
        }
        throw error
      })
  )
}

const loadLoginPage = () => import("@/pages/Login")
const loadEmbyInviteRegisterPage = () => import("@/pages/EmbyInviteRegister")
const loadDashboardPage = () => import("@/pages/Dashboard")
const loadEmbyHub = () => import("@/pages/EmbyHub")
const loadDiscoverHub = () => import("@/pages/DiscoverHub")
const loadPipelineHub = () => import("@/pages/PipelineHub")
const loadFileManagerPage = () => import("@/pages/FileManager")
const loadDownloaderConsolePage = () => import("@/pages/DownloaderConsole")
const loadLogsPage = () => import("@/pages/Logs")
const loadSettingsCenter = () => import("@/pages/SettingsCenter")

const LoginPage = lazyWithReload(loadLoginPage)
const EmbyInviteRegisterPage = lazyWithReload(loadEmbyInviteRegisterPage)
const DashboardPage = lazyWithReload(loadDashboardPage)
const EmbyHub = lazyWithReload(loadEmbyHub)
const DiscoverHub = lazyWithReload(loadDiscoverHub)
const PipelineHub = lazyWithReload(loadPipelineHub)
const FileManagerPage = lazyWithReload(loadFileManagerPage)
const DownloaderConsolePage = lazyWithReload(loadDownloaderConsolePage)
const LogsPage = lazyWithReload(loadLogsPage)
const SettingsCenter = lazyWithReload(loadSettingsCenter)

const routePreloaders = [
  loadDashboardPage,
  loadEmbyHub,
  loadDiscoverHub,
  loadPipelineHub,
  loadFileManagerPage,
  loadDownloaderConsolePage,
  loadLogsPage,
  loadSettingsCenter,
]

function preloadRouteModules() {
  let index = 0
  let timer = 0
  const preloadNext = () => {
    if (!getToken()) {
      timer = window.setTimeout(preloadNext, 1500)
      return
    }
    const loader = routePreloaders[index++]
    if (!loader) return
    loader().catch(() => undefined).finally(() => {
      timer = window.setTimeout(preloadNext, 350)
    })
  }
  timer = window.setTimeout(preloadNext, 1500)
  return () => window.clearTimeout(timer)
}

function ProtectedRoute({ children }: { children: React.ReactNode }) {
  if (!getToken()) return <Navigate to="/login" replace />
  return <>{children}</>
}

function PageLoading() {
  return (
    <div className="animate-pulse space-y-5">
      <div className="h-8 w-44 rounded-xl bg-muted" />
      <div className="h-4 w-72 rounded-lg bg-muted" />
      <div className="h-[280px] rounded-[18px] border border-border bg-card" />
    </div>
  )
}

export default function App() {
  useEffect(() => preloadRouteModules(), [])

  return (
    <ToastProvider>
      <BrowserRouter>
        <Suspense fallback={<PageLoading />}>
          <Routes>
            <Route path="/login" element={<LoginPage />} />
            <Route path="/invite/:token" element={<EmbyInviteRegisterPage />} />
            <Route path="/" element={<ProtectedRoute><Layout /></ProtectedRoute>}>
              {/* Unified macOS Sequoia Workspaces */}
              <Route index element={<DashboardPage />} />
              <Route path="emby" element={<EmbyHub />} />
              <Route path="discover" element={<DiscoverHub />} />
              <Route path="pipeline" element={<PipelineHub />} />
              <Route path="downloaders" element={<DownloaderConsolePage />} />
              <Route path="downloaders/:instanceId" element={<DownloaderConsolePage />} />
              <Route path="files" element={<FileManagerPage />} />
              <Route path="logs" element={<LogsPage />} />
              <Route path="settings" element={<SettingsCenter />} />
              <Route path="settings/:section" element={<SettingsCenter />} />

              {/* Legacy Route Redirects (100% Backwards Compatible) */}
              <Route path="monitor" element={<Navigate to="/emby?tab=realtime" replace />} />
              <Route path="users" element={<Navigate to="/emby?tab=users" replace />} />
              <Route path="subscriptions" element={<Navigate to="/discover?tab=subs" replace />} />
              <Route path="hexpool" element={<Navigate to="/settings/hexpool" replace />} />
              <Route path="playback/strm" element={<Navigate to="/pipeline?tab=strm" replace />} />
              <Route path="files/organizer" element={<Navigate to="/pipeline?tab=organizer" replace />} />
              <Route path="upload" element={<Navigate to="/pipeline?tab=upload" replace />} />
              <Route path="account" element={<Navigate to="/settings/storage" replace />} />
              <Route path="config" element={<Navigate to="/settings/general" replace />} />
              <Route path="about" element={<Navigate to="/settings/account" replace />} />
            </Route>
            <Route path="*" element={<Navigate to="/" replace />} />
          </Routes>
        </Suspense>
      </BrowserRouter>
    </ToastProvider>
  )
}
