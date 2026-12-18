import { useNavigate, useSearchParams } from "react-router-dom"
import { SlidersHorizontal } from "lucide-react"
import { Button } from "@/components/ui/button"
import { SegmentedControl } from "@/components/ui/segmented-control"
import PlaybackMonitorPage from "@/pages/PlaybackMonitor"
import DirectCachePanel from "@/pages/playback-monitor/DirectCachePanel"
import MediaSegmentsPanel from "@/pages/emby/MediaSegmentsPanel"
import UserListPage from "@/pages/UserList"

type EmbyTab = "realtime" | "users" | "cache" | "segments"

export default function EmbyHub() {
  const [searchParams, setSearchParams] = useSearchParams()
  const navigate = useNavigate()
  const rawTab = searchParams.get("tab")
  const tab: EmbyTab =
    rawTab === "users"
      ? "users"
      : rawTab === "cache"
        ? "cache"
        : rawTab === "segments"
          ? "segments"
          : "realtime"

  const setTab = (next: EmbyTab) => {
    setSearchParams({ tab: next }, { replace: true })
  }

  return (
    <div className="space-y-5">
      <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
        <div className="flex items-center justify-between gap-3 md:min-w-0 md:justify-start">
          <h1 className="shrink-0 text-[21px] sm:text-[24px] font-bold tracking-[-0.03em] text-foreground">Emby</h1>
          <Button variant="outline" size="sm" className="shrink-0 rounded-full md:hidden" onClick={() => navigate("/settings/emby")}>
            <SlidersHorizontal className="h-3.5 w-3.5" />
            风控与接入
          </Button>
          <div className="hidden md:block min-w-0">
            <SegmentedControl<EmbyTab>
              value={tab}
              onChange={setTab}
              options={[
                { value: "realtime", label: "活跃与审计" },
                { value: "cache", label: "直链缓存" },
                { value: "segments", label: "片头片尾" },
                { value: "users", label: "用户管理" },
              ]}
            />
          </div>
        </div>
        <div className="min-w-0 md:hidden">
          <SegmentedControl<EmbyTab>
            value={tab}
            onChange={setTab}
            className="w-full"
            options={[
              { value: "realtime", label: "活跃与审计" },
              { value: "cache", label: "直链缓存" },
              { value: "segments", label: "片头片尾" },
              { value: "users", label: "用户管理" },
            ]}
          />
        </div>
        <Button variant="outline" size="sm" className="hidden shrink-0 rounded-full md:inline-flex" onClick={() => navigate("/settings/emby")}>
          <SlidersHorizontal className="h-3.5 w-3.5" />
          风控与接入
        </Button>
      </div>

      {tab === "realtime" ? (
        <PlaybackMonitorPage mode="activity" />
      ) : tab === "cache" ? (
        <DirectCachePanel />
      ) : tab === "segments" ? (
        <MediaSegmentsPanel />
      ) : (
        <UserListPage embedded />
      )}
    </div>
  )
}
