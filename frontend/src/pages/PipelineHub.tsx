import { useState } from "react"
import { useSearchParams } from "react-router-dom"
import { SlidersHorizontal } from "lucide-react"
import { Button } from "@/components/ui/button"
import { SegmentedControl } from "@/components/ui/segmented-control"
import PipelineDefaultsDrawer from "@/components/PipelineDefaultsDrawer"
import StrmTaskPage from "@/pages/StrmTask"
import OrganizerPage from "@/pages/Organizer"
import UploadPage from "@/pages/Upload"

type PipelineTab = "strm" | "organizer" | "upload"

function parseTab(raw: string | null): PipelineTab {
  if (raw === "organizer" || raw === "upload") return raw
  return "strm"
}

export default function PipelineHub() {
  const [searchParams, setSearchParams] = useSearchParams()
  const [defaultsOpen, setDefaultsOpen] = useState(false)
  const tab = parseTab(searchParams.get("tab"))

  const setTab = (next: PipelineTab) => {
    setSearchParams({ tab: next }, { replace: true })
  }

  return (
    <div className="space-y-5">
      <div className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between">
        <div className="flex items-center justify-between gap-3 md:min-w-0 md:justify-start">
          <h1 className="shrink-0 text-[21px] sm:text-[24px] font-bold tracking-[-0.03em] text-foreground">媒体管线</h1>
          <Button variant="outline" size="sm" className="shrink-0 rounded-full md:hidden" onClick={() => setDefaultsOpen(true)}>
            <SlidersHorizontal className="h-3.5 w-3.5" />
            全局规则
          </Button>
          <div className="hidden md:block min-w-0">
            <SegmentedControl<PipelineTab>
              value={tab}
              onChange={setTab}
              options={[
                { value: "strm", label: "STRM 生成" },
                { value: "organizer", label: "识别整理" },
                { value: "upload", label: "上传监控" },
              ]}
            />
          </div>
        </div>
        <div className="min-w-0 md:hidden">
          <SegmentedControl<PipelineTab>
            value={tab}
            onChange={setTab}
            className="w-full grid grid-cols-3"
            options={[
              { value: "strm", label: "STRM 生成" },
              { value: "organizer", label: "识别整理" },
              { value: "upload", label: "上传监控" },
            ]}
          />
        </div>
        <Button variant="outline" size="sm" className="hidden shrink-0 rounded-full md:inline-flex" onClick={() => setDefaultsOpen(true)}>
          <SlidersHorizontal className="h-3.5 w-3.5" />
          全局规则
        </Button>
      </div>

      {tab === "strm" && <StrmTaskPage embedded />}
      {tab === "organizer" && <OrganizerPage embedded />}
      {tab === "upload" && <UploadPage embedded />}

      <PipelineDefaultsDrawer open={defaultsOpen} onClose={() => setDefaultsOpen(false)} />
    </div>
  )
}
