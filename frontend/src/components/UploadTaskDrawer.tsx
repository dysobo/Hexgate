import { useEffect, useState } from "react"
import { Loader2 } from "lucide-react"
import SlidePanel from "@/components/SlidePanel"
import RemoteFolderPicker from "@/components/RemoteFolderPicker"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { AdvancedSection } from "@/components/ui/advanced-section"
import { useToast } from "@/lib/toast"
import { apiFetch } from "@/lib/utils"
import {
  type ConfigData,
  defaultConfig,
  getErrorMessage,
  hasActiveCloudStorage,
  isStoragePluginInstance,
  listCloudDriverOptions,
  mergeDefaults,
  resolveCloudDriverOptionValue,
} from "@/lib/config"

type UploadTaskConfig = ConfigData["upload"]["tasks"][number]

const emptyTask = (nextNumber: number): UploadTaskConfig => ({
  name: `上传任务 ${nextNumber}`,
  enabled: true,
  local_path: "",
  remote_path: "",
  conflict_mode: "skip",
  driver_name: "",
  watch: true,
  rapid_upload: true,
  generate_strm: false,
  strm_task_index: -1,
})

type UploadTaskDrawerProps = {
  open: boolean
  taskIndex: number | null // null = create new
  onClose: () => void
  onSaved: () => void
}

export default function UploadTaskDrawer({ open, taskIndex, onClose, onSaved }: UploadTaskDrawerProps) {
  const { toast } = useToast()
  const [config, setConfig] = useState<ConfigData>(defaultConfig)
  const [draft, setDraft] = useState<UploadTaskConfig>(() => emptyTask(1))
  const [loading, setLoading] = useState(false)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    if (!open) return
    let active = true
    setLoading(true)
    apiFetch("/api/config")
      .then(async r => {
        const data = await r.json().catch(() => ({}))
        if (!r.ok || !data?.data) throw new Error(data?.error || "加载配置失败")
        return mergeDefaults(data.data)
      })
      .then(merged => {
        if (!active) return
        setConfig(merged)
        if (taskIndex !== null && merged.upload.tasks[taskIndex]) {
          setDraft({ ...merged.upload.tasks[taskIndex] })
        } else {
          setDraft(emptyTask(merged.upload.tasks.length + 1))
        }
      })
      .catch(err => {
        if (active) toast({ text: getErrorMessage(err, "加载上传任务配置失败"), variant: "error" })
      })
      .finally(() => {
        if (active) setLoading(false)
      })
    return () => { active = false }
  }, [open, taskIndex, toast])

  const driverOptions = listCloudDriverOptions(config)
  const customStorageNames = new Set(
    (config.plugins?.instances ?? [])
      .filter(inst => isStoragePluginInstance(inst) && inst.type !== "115")
      .map(inst => inst.name?.trim())
      .filter((name): name is string => Boolean(name))
  )
  const selectedDriver = resolveCloudDriverOptionValue(driverOptions, draft.driver_name)
  const hasMatchedDriver = selectedDriver !== "" && driverOptions.some(opt => opt.value === selectedDriver)
  const isCustomStorage = selectedDriver !== "" && customStorageNames.has(selectedDriver)
  const folderBrowseDisabledReason = hasActiveCloudStorage(config)
    ? ""
    : "未配置可用的 115 Cookie 或 WebDAV / OpenList 存储，仍可手动输入路径。"

  const patch = (next: Partial<UploadTaskConfig>) => setDraft(prev => ({ ...prev, ...next }))

  const handleSave = async () => {
    if (!draft.local_path.trim() || !draft.remote_path.trim()) {
      toast({ text: "请填写本地监控路径和云端目标目录", variant: "error" })
      return
    }
    setSaving(true)
    try {
      const nextTasks = [...config.upload.tasks]
      if (taskIndex !== null && nextTasks[taskIndex]) {
        nextTasks[taskIndex] = { ...draft, name: draft.name.trim() || `上传任务 ${taskIndex + 1}` }
      } else {
        nextTasks.push({ ...draft, name: draft.name.trim() || `上传任务 ${nextTasks.length + 1}` })
      }
      const nextConfig: ConfigData = {
        ...config,
        upload: { ...config.upload, tasks: nextTasks },
      }
      const res = await apiFetch("/api/config", {
        method: "PUT",
        body: JSON.stringify({ data: nextConfig }),
      })
      const data = await res.json().catch(() => ({}))
      if (!res.ok) throw new Error(data.error || "保存上传任务失败")
      toast({ text: taskIndex !== null ? "上传任务已更新" : "上传任务已创建", variant: "success" })
      onSaved()
      onClose()
    } catch (err) {
      toast({ text: getErrorMessage(err, "保存上传任务失败"), variant: "error" })
    } finally {
      setSaving(false)
    }
  }

  return (
    <SlidePanel
      open={open}
      onClose={onClose}
      title={taskIndex !== null ? `编辑 · ${draft.name || `上传任务 #${taskIndex + 1}`}` : "新建上传监控任务"}
      description="监控本地目录并自动上传到云端网盘"
      width="500px"
    >
      {loading ? (
        <div className="flex items-center justify-center py-12 text-xs text-muted-foreground">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          加载配置中...
        </div>
      ) : (
        <div className="space-y-4">
          <div className="space-y-1.5">
            <Label>任务名称</Label>
            <Input
              value={draft.name}
              onChange={e => patch({ name: e.target.value })}
              placeholder="例如：qB 完成目录秒传"
            />
          </div>

          <div className="space-y-1.5">
            <Label>本地监控路径</Label>
            <Input
              value={draft.local_path}
              onChange={e => patch({ local_path: e.target.value })}
              placeholder="/downloads/completed"
              className="font-mono"
            />
          </div>

          <div className="space-y-1.5">
            <Label>目标云存储</Label>
            <Select
              value={selectedDriver || "__auto__"}
              onValueChange={v => patch({ driver_name: v === "__auto__" ? "" : v })}
            >
              <SelectTrigger><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="__auto__">默认存储（优先 115）</SelectItem>
                {driverOptions.map(opt => (
                  <SelectItem key={opt.value} value={opt.value}>{opt.label}</SelectItem>
                ))}
                {selectedDriver && !hasMatchedDriver && (
                  <SelectItem value={selectedDriver}>{selectedDriver}（未匹配到已启用配置）</SelectItem>
                )}
              </SelectContent>
            </Select>
          </div>

          <div className="space-y-1.5">
            <Label>云端目标目录</Label>
            <RemoteFolderPicker
              value={draft.remote_path}
              driverName={selectedDriver}
              placeholder="/待整理"
              browseDisabledReason={folderBrowseDisabledReason}
              onChange={path => patch({ remote_path: path })}
            />
          </div>

          <div className="divide-y divide-border overflow-hidden rounded-xl border border-border bg-secondary/25">
            <label className="flex cursor-pointer items-center justify-between gap-3 px-4 py-3 text-sm">
              <span>启用任务</span>
              <Switch checked={draft.enabled} onCheckedChange={v => patch({ enabled: v })} />
            </label>
            <label className="flex cursor-pointer items-center justify-between gap-3 px-4 py-3 text-sm">
              <span>实时监控目录变更</span>
              <Switch checked={draft.watch} onCheckedChange={v => patch({ watch: v })} />
            </label>
            {!isCustomStorage && (
              <label className="flex cursor-pointer items-center justify-between gap-3 px-4 py-3 text-sm">
                <span>115 秒传优先</span>
                <Switch checked={draft.rapid_upload} onCheckedChange={v => patch({ rapid_upload: v })} />
              </label>
            )}
            <label className="flex cursor-pointer items-center justify-between gap-3 px-4 py-3 text-sm">
              <span>上传后自动生成 STRM</span>
              <Switch checked={draft.generate_strm} onCheckedChange={v => patch({ generate_strm: v })} />
            </label>
          </div>

          <AdvancedSection
            title="高级选项"
            summary={`冲突策略：${draft.conflict_mode === "overwrite" ? "覆盖" : "跳过已存在"}`}
          >
            <div className="space-y-1.5">
              <Label>远端同名文件冲突处理</Label>
              <Select
                value={draft.conflict_mode || "skip"}
                onValueChange={v => patch({ conflict_mode: v })}
              >
                <SelectTrigger><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="skip">跳过已存在文件</SelectItem>
                  <SelectItem value="overwrite">覆盖已存在文件</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </AdvancedSection>

          <div className="flex items-center justify-end gap-2 border-t border-border pt-4">
            <Button type="button" variant="outline" size="sm" onClick={onClose}>
              取消
            </Button>
            <Button type="button" size="sm" onClick={handleSave} disabled={saving}>
              {saving && <Loader2 className="mr-1.5 h-3.5 w-3.5 animate-spin" />}
              保存任务
            </Button>
          </div>
        </div>
      )}
    </SlidePanel>
  )
}
