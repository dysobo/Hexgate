import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  ArrowDownUp,
  ChevronRight,
  Cloud,
  Copy,
  File,
  Folder,
  FolderPlus,
  HardDrive,
  Home,
  Eye,
  Loader2,
  Move,
  Pencil,
  ClipboardPaste,
  RefreshCw,
  Search,
  Settings,
  Sparkles,
  Trash2,
  X,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { Card, CardContent } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableCell, TableHead, TableHeaderCell, TableRow, TableWrap } from "@/components/ui/table"
import SlidePanel from "@/components/SlidePanel"
import LocalRootsDrawer from "@/components/LocalRootsDrawer"
import { getErrorMessage } from "@/lib/config"
import { apiFetch } from "@/lib/utils"
import { usePolling } from "@/lib/usePolling"

const UploadContent = lazy(() => import("@/pages/Upload").then(mod => ({ default: mod.UploadContent })))

type Source = "local" | "cloud"

type StorageKind = "115" | "webdav" | "openlist"

type CloudStorageRoot = {
  id: string
  name: string
  driver_name?: string
  type: StorageKind
  role?: "admin" | "guest"
  base_url?: string
}

type ManagedFile = {
  id?: string
  name: string
  path: string
  is_dir: boolean
  size: number
  modified_at: number
}

type ClipboardState =
  | {
      source: "cloud"
      driverName: string
      storageType: StorageKind
      accountName: string
      sourcePath: string
      files: { id: string; name: string; path: string; is_dir: boolean }[]
    }
  | {
      source: "local"
      root: string
      rootName: string
      sourcePath: string
      files: { name: string; path: string; is_dir: boolean }[]
    }

type RootResponse = {
  local_roots: { name: string }[]
  accounts_115: { id: string; name: string; role: "admin" | "guest" }[]
  cloud_storages?: CloudStorageRoot[]
}

type OrganizerTask = {
  name?: string
  enabled?: boolean
  task_type?: "cloud" | "local"
  source_path?: string
  movie_dest_path?: string
  tv_dest_path?: string
  dry_run?: boolean
}

type RapidTransferStatus = {
  running: boolean
  source_name?: string
  target_name?: string
  total: number
  processed: number
  transferred: number
  existed: number
  failed: number
  message?: string
}

type FileOperationStatus = {
  id: number
  title: string
  detail: string
  state: "running" | "success" | "error"
  startedAt: number
}

function formatSize(size: number) {
  if (!size) return "-"
  const units = ["B", "KB", "MB", "GB", "TB"]
  let value = size
  let index = 0
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  return `${value.toFixed(index === 0 ? 0 : 1)} ${units[index]}`
}

function parentPath(path: string) {
  const parts = path.split("/").filter(Boolean)
  return parts.slice(0, -1).join("/")
}

export default function FileManagerPage() {
  const [roots, setRoots] = useState<RootResponse>({ local_roots: [], accounts_115: [] })
  const [source, setSource] = useState<Source>("local")
  const [root, setRoot] = useState("")
  const [driverName, setDriverName] = useState("")
  const [path, setPath] = useState("")
  const [query, setQuery] = useState("")
  const [files, setFiles] = useState<ManagedFile[]>([])
  const [selected, setSelected] = useState<Set<string>>(new Set())
  const [clipboard, setClipboard] = useState<ClipboardState | null>(null)
  const [pasting, setPasting] = useState(false)
  const [operationMonitorOpen, setOperationMonitorOpen] = useState(false)
  const [operations, setOperations] = useState<FileOperationStatus[]>([])
  const [organizerTasks, setOrganizerTasks] = useState<OrganizerTask[]>([])
  const [organizeDialogOpen, setOrganizeDialogOpen] = useState(false)
  const [selectedOrganizerTask, setSelectedOrganizerTask] = useState("")
  const [organizing, setOrganizing] = useState(false)
  const [loading, setLoading] = useState(true)
  const loadFilesSeqRef = useRef(0)
  const [cacheState, setCacheState] = useState<{ cached: boolean; updatedAt?: string } | null>(null)
  const [rapidStatus, setRapidStatus] = useState<RapidTransferStatus | null>(null)
  const [uploadMonitorOpen, setUploadMonitorOpen] = useState(false)
  const [localRootsOpen, setLocalRootsOpen] = useState(false)

  const loadRoots = useCallback(async () => {
    const res = await apiFetch("/api/files/roots")
    const data = await res.json()
    if (!res.ok) throw new Error(data.error)
    const cloudList: CloudStorageRoot[] = Array.isArray(data.cloud_storages)
      ? data.cloud_storages
      : (data.accounts_115 || []).map((acc: { id: string; name: string; role: "admin" | "guest" }) => ({
          id: acc.id,
          name: acc.name,
          role: acc.role,
          type: "115" as StorageKind,
        }))
    setRoots({ ...data, cloud_storages: cloudList })
    const firstLocal = data.local_roots?.[0]?.name || ""
    const firstCloud = cloudList?.[0]?.id || ""
    setRoot(current => current || firstLocal)
    setDriverName(current => {
      if (current && cloudList.some(item => item.id === current)) return current
      return firstCloud
    })
    if (!firstLocal && !firstCloud) {
      setLoading(false)
    }
  }, [])

  const cloudStorages = useMemo<CloudStorageRoot[]>(() => roots.cloud_storages || [], [roots.cloud_storages])

  const activeCloudStorage = useMemo(
    () => cloudStorages.find(item => item.id === driverName),
    [cloudStorages, driverName],
  )

  const loadOrganizerTasks = useCallback(async () => {
    const res = await apiFetch("/api/config")
    const data = await res.json()
    if (!res.ok) throw new Error(data.error)
    const tasks = Array.isArray(data.data?.organizer?.tasks) ? data.data.organizer.tasks : []
    setOrganizerTasks(tasks)
  }, [])

  const loadFiles = useCallback(async (refresh = false) => {
    if (source === "local" && !root) {
      setFiles([])
      setLoading(false)
      return
    }
    if (source === "cloud" && !driverName) {
      setFiles([])
      setLoading(false)
      return
    }
    const seq = ++loadFilesSeqRef.current
    setLoading(true)
    try {
      const params = new URLSearchParams({ path, query })
      if (source === "local") params.set("root", root)
      else {
        params.set("driver_name", driverName)
        if (refresh) params.set("refresh", "1")
      }
      const res = await apiFetch(`/api/files/${source}/list?${params}`)
      const data = await res.json()
      if (seq !== loadFilesSeqRef.current) return
      if (!res.ok) throw new Error(data.error)
      setFiles(data.files || [])
      setCacheState(source === "cloud" ? { cached: Boolean(data.cached), updatedAt: data.updated_at } : null)
      setSelected(new Set())
    } catch (err: unknown) {
      if (seq !== loadFilesSeqRef.current) return
      alert(getErrorMessage(err, "读取目录失败"))
      setFiles([])
    } finally {
      if (seq === loadFilesSeqRef.current) setLoading(false)
    }
  }, [driverName, path, query, root, source])

  useEffect(() => {
    loadRoots().catch(err => alert(getErrorMessage(err, "读取文件管理配置失败")))
    loadOrganizerTasks().catch(() => setOrganizerTasks([]))
  }, [loadOrganizerTasks, loadRoots])

  useEffect(() => {
    const timer = setTimeout(loadFiles, 150)
    return () => clearTimeout(timer)
  }, [loadFiles])

  const loadRapidStatus = useCallback(async () => {
    const res = await apiFetch("/api/files/115/rapid-transfer/status")
    const data = await res.json()
    if (res.ok) setRapidStatus(data)
  }, [])

  useEffect(() => {
    loadRapidStatus().catch(() => undefined)
  }, [loadRapidStatus])

  usePolling(loadRapidStatus, 3000, {
    enabled: Boolean(rapidStatus?.running),
    // 首次状态由上面的 loadRapidStatus effect 拉取，这里不立即执行
    immediate: false,
  })

  const selectedFiles = useMemo(() => files.filter(file => selected.has(file.path)), [files, selected])
  const crumbs = useMemo(() => {
    const parts = path.split("/").filter(Boolean)
    return [
      { name: "根目录", path: "" },
      ...parts.map((name, index) => ({ name, path: parts.slice(0, index + 1).join("/") })),
    ]
  }, [path])

  const requestBody = (extra: Record<string, unknown> = {}) => ({
    root,
    driver_name: driverName,
    path,
    paths: selectedFiles.map(file => file.path),
    ids: selectedFiles.map(file => file.id).filter(Boolean),
    ...extra,
  })

  const startOperation = (title: string, detail: string) => {
    const id = Date.now() + Math.floor(Math.random() * 1000)
    const operation: FileOperationStatus = { id, title, detail, state: "running", startedAt: Date.now() }
    setOperations(current => [operation, ...current].slice(0, 20))
    return id
  }

  const finishOperation = (id: number, state: "success" | "error", detail: string) => {
    setOperations(current => current.map(item => item.id === id ? { ...item, state, detail } : item))
  }

  const runOperation = async (endpoint: string, method: string, body: Record<string, unknown>, fallback: string) => {
    const operationID = startOperation(fallback.replace("失败", ""), `${selectedFiles.length || 1} 项执行中`)
    try {
      const res = await apiFetch(endpoint, { method, body: JSON.stringify(body) })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error)
      finishOperation(operationID, "success", data.message || "操作完成")
      await loadFiles(source === "cloud")
    } catch (err: unknown) {
      const message = getErrorMessage(err, fallback)
      finishOperation(operationID, "error", message)
      alert(message)
    }
  }

  const makeDir = () => {
    const name = prompt("请输入新目录名称")
    if (!name) return
    runOperation(`/api/files/${source}/mkdir`, "POST", requestBody({ name }), "新建目录失败")
  }

  const rename = () => {
    if (selectedFiles.length !== 1) return
    const name = prompt("请输入新名称", selectedFiles[0].name)
    if (!name || name === selectedFiles[0].name) return
    runOperation(`/api/files/${source}/rename`, "POST", requestBody({ path: selectedFiles[0].path, name }), "重命名失败")
  }

  const transfer = (operation: "move" | "copy") => {
    if (selectedFiles.length === 0) return
    if (source === "cloud" && operation === "copy") {
      if (!activeCloudStorage) {
        alert("未识别当前云端存储类型，无法复制")
        return
      }
      const storageType: StorageKind = activeCloudStorage.type
      const copyable = selectedFiles.map(file => ({
        id: file.id || (storageType !== "115" ? `/${file.path.replace(/^\/+/, "")}` : ""),
        name: file.name,
        path: file.path,
        is_dir: file.is_dir,
      }))
      if (copyable.some(file => !file.id)) {
        alert("部分项目缺少文件 ID，无法复制")
        return
      }
      setClipboard({
        source: "cloud",
        driverName,
        storageType,
        accountName: activeCloudStorage?.name || driverName,
        sourcePath: path,
        files: copyable,
      })
      setSelected(new Set())
      return
    }
    if (source === "local" && operation === "copy") {
      setClipboard({
        source: "local",
        root,
        rootName: root,
        sourcePath: path,
        files: selectedFiles.map(file => ({ name: file.name, path: file.path, is_dir: file.is_dir })),
      })
      setSelected(new Set())
      return
    }
    const destination = prompt(`请输入目标目录路径，根目录留空`, path)
    if (destination === null) return
    runOperation(`/api/files/${source}/${operation}`, "POST", requestBody({ destination }), operation === "move" ? "移动失败" : "复制失败")
  }

  const rapidPaste = async () => {
    if (!clipboard || clipboard.source !== "cloud" || clipboard.driverName === driverName) return
    const operationID = startOperation("跨账号复制", `${clipboard.files.length} 项执行中`)
    setPasting(true)
    try {
      const res = await apiFetch("/api/files/115/rapid-transfer", {
        method: "POST",
        body: JSON.stringify({
          source_driver_name: clipboard.driverName,
          target_driver_name: driverName,
          source_ids: clipboard.files.map(file => file.id),
          source_path: clipboard.sourcePath,
          source_items: clipboard.files,
          destination: path,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || data.failures?.join("\n"))
      finishOperation(operationID, "success", data.message || "跨账号复制完成")
      alert(data.message || "跨账号复制完成")
      await loadRapidStatus()
      if (!data.message?.includes("任务已启动")) await loadFiles(true)
    } catch (err: unknown) {
      const message = getErrorMessage(err, "跨账号复制失败")
      finishOperation(operationID, "error", message)
      alert(message)
    } finally {
      setPasting(false)
    }
  }

  const bridgePaste = async () => {
    if (!clipboard) return
    const target = source
    if (clipboard.source === target && !(clipboard.source === "cloud" && clipboard.driverName !== driverName)) return
    const title = clipboard.source === "cloud" && target === "local"
      ? "下载到本地"
      : clipboard.source === "local" && target === "cloud"
        ? `上传到 ${activeCloudStorage?.name || "云端"}`
        : "跨云端复制"
    const operationID = startOperation(title, `${clipboard.files.length} 项执行中`)
    setPasting(true)
    try {
      const body = clipboard.source === "cloud" && target === "local"
        ? {
            source: "cloud",
            target: "local",
            source_driver_name: clipboard.driverName,
            target_root: root,
            source_path: clipboard.sourcePath,
            source_ids: clipboard.files.map(file => file.id),
            source_items: clipboard.files,
            destination: path,
          }
        : clipboard.source === "local" && target === "cloud"
          ? {
              source: "local",
              target: "cloud",
              source_root: clipboard.root,
              target_driver_name: driverName,
              paths: clipboard.files.map(file => file.path),
              destination: path,
            }
          : {
              source: "cloud",
              target: "cloud",
              source_driver_name: clipboard.source === "cloud" ? clipboard.driverName : "",
              target_driver_name: driverName,
              source_path: clipboard.sourcePath,
              source_ids: clipboard.source === "cloud" ? clipboard.files.map(file => file.id) : [],
              source_items: clipboard.source === "cloud" ? clipboard.files : [],
              destination: path,
            }
      const res = await apiFetch("/api/files/bridge-copy", { method: "POST", body: JSON.stringify(body) })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || data.failures?.join("\n"))
      const detail = clipboard.source === "cloud" && target === "local"
        ? `已下载 ${data.downloaded || 0} 个，失败 ${data.failed || 0} 个`
        : `已上传 ${data.uploaded || 0} 个，秒传 ${data.rapid || 0} 个，普通上传 ${data.normal || 0} 个，已存在 ${data.existed || 0} 个，失败 ${data.failed || 0} 个`
      finishOperation(operationID, data.failed ? "error" : "success", detail)
      await loadFiles(source === "cloud")
    } catch (err: unknown) {
      const message = getErrorMessage(err, `${title}失败`)
      finishOperation(operationID, "error", message)
      alert(message)
    } finally {
      setPasting(false)
    }
  }

  const pasteClipboard = async () => {
    if (!clipboard) return
    if (clipboard.source !== source) {
      await bridgePaste()
      return
    }
    if (source === "cloud") {
      if (clipboard.source !== "cloud") return
      if (clipboard.driverName !== driverName) {
        const targetType = activeCloudStorage?.type
        if (!targetType) {
          alert("未识别目标云端存储类型，无法粘贴")
          return
        }
        if (clipboard.storageType === "115" && targetType === "115") {
          await rapidPaste()
        } else {
          await bridgePaste()
        }
        return
      }
      const operationID = startOperation("粘贴文件", `${clipboard.files.length} 项执行中`)
      setPasting(true)
      try {
        const res = await apiFetch("/api/files/cloud/copy", {
          method: "POST",
          body: JSON.stringify({
            driver_name: driverName,
            ids: clipboard.files.map(file => file.id),
            destination: path,
          }),
        })
        const data = await res.json()
        if (!res.ok) throw new Error(data.error)
        finishOperation(operationID, "success", data.message || "粘贴完成")
        await loadFiles(true)
      } catch (err: unknown) {
        const message = getErrorMessage(err, "粘贴失败")
        finishOperation(operationID, "error", message)
        alert(message)
      } finally {
        setPasting(false)
      }
      return
    }
    if (clipboard.source !== "local") return
    if (clipboard.root !== root) {
      alert("暂不支持跨本地根目录粘贴，请切回复制来源所在的本地目录后再粘贴。")
      return
    }
    const operationID = startOperation("粘贴文件", `${clipboard.files.length} 项执行中`)
    setPasting(true)
    try {
      const res = await apiFetch("/api/files/local/copy", {
        method: "POST",
        body: JSON.stringify({
          root,
          paths: clipboard.files.map(file => file.path),
          destination: path,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error)
      finishOperation(operationID, "success", data.message || "粘贴完成")
      await loadFiles(false)
    } catch (err: unknown) {
      const message = getErrorMessage(err, "粘贴失败")
      finishOperation(operationID, "error", message)
      alert(message)
    } finally {
      setPasting(false)
    }
  }

  const remove = () => {
    if (selectedFiles.length === 0 || !confirm(`确定删除选中的 ${selectedFiles.length} 个项目吗？此操作不可撤销。`)) return
    runOperation(`/api/files/${source}`, "DELETE", requestBody(), "删除失败")
  }

  const availableOrganizerTasks = useMemo(
    () => organizerTasks
      .map((task, index) => ({ task, index }))
      .filter(({ task }) => source === "local" ? task.task_type === "local" : task.task_type !== "local"),
    [organizerTasks, source],
  )

  const openOrganizeDialog = () => {
    if (selectedFiles.length === 0) return
    const firstEnabled = availableOrganizerTasks.find(({ task }) => task.enabled !== false) || availableOrganizerTasks[0]
    setSelectedOrganizerTask(firstEnabled ? String(firstEnabled.index) : "")
    setOrganizeDialogOpen(true)
  }

  const runManualOrganize = async () => {
    if (!selectedOrganizerTask) return
    const taskIndex = Number(selectedOrganizerTask)
    const task = organizerTasks[taskIndex]
    const operationID = startOperation("识别整理", `${selectedFiles.length} 项执行中`)
    setOrganizing(true)
    try {
      const body = source === "local"
        ? {
            source,
            task_index: taskIndex,
            root,
            paths: selectedFiles.map(file => file.path),
          }
        : {
            source,
            task_index: taskIndex,
            driver_name: driverName,
            source_driver_name: driverName,
            source_path: path,
            source_ids: selectedFiles.map(file => file.id).filter(Boolean),
            source_items: selectedFiles.map(file => ({ id: file.id, name: file.name, path: file.path, is_dir: file.is_dir, size: file.size })).filter(file => file.id),
          }
      const res = await apiFetch("/api/files/organize", { method: "POST", body: JSON.stringify(body) })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error)
      finishOperation(operationID, "success", `${task?.name || `整理任务 #${taskIndex + 1}`} 完成`)
      setOrganizeDialogOpen(false)
      setSelected(new Set())
      await loadFiles(source === "cloud")
    } catch (err: unknown) {
      const message = getErrorMessage(err, "识别整理失败")
      finishOperation(operationID, "error", message)
      alert(message)
    } finally {
      setOrganizing(false)
    }
  }

  const cancelRapidTransfer = async () => {
    const res = await apiFetch("/api/files/115/rapid-transfer/cancel", { method: "POST" })
    const data = await res.json()
    if (!res.ok) {
      alert(data.error || "取消失败")
      return
    }
    await loadRapidStatus()
  }

  const switchSource = (next: Source) => {
    setSource(next)
    setPath("")
    setQuery("")
    setFiles([])
    setCacheState(null)
    setSelected(new Set())
  }

  const toggleSelected = (file: ManagedFile) => {
    setSelected(current => {
      const next = new Set(current)
      if (next.has(file.path)) next.delete(file.path)
      else next.add(file.path)
      return next
    })
  }

  const openUploadMonitor = () => {
    setUploadMonitorOpen(true)
  }

  const canPaste = Boolean(clipboard && ((source === "local" && root) || (source === "cloud" && driverName)))
  const runningOperations = operations.filter(item => item.state === "running").length

  const allSelected = files.length > 0 && selected.size === files.length
  const toggleSelectAll = () => {
    if (allSelected) setSelected(new Set())
    else setSelected(new Set(files.map(file => file.path)))
  }

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h1 className="text-[21px] sm:text-[24px] font-bold tracking-[-0.03em] text-foreground">文件管理</h1>
        <div className="flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" className="rounded-full" onClick={() => setLocalRootsOpen(true)}>
            <Settings className="h-3.5 w-3.5" />
            本地根目录
          </Button>
          <Button variant="outline" size="sm" className="rounded-full" onClick={openUploadMonitor}>
            <Eye className="h-3.5 w-3.5" />
            文件监控
          </Button>
          {(runningOperations > 0 || operations.length > 0 || rapidStatus?.running) && (
            <Button
              variant={runningOperations > 0 || rapidStatus?.running ? "default" : "outline"}
              size="sm"
              className="rounded-full"
              onClick={() => setOperationMonitorOpen(true)}
            >
              {runningOperations > 0 || rapidStatus?.running ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <ArrowDownUp className="h-3.5 w-3.5" />
              )}
              操作记录
              {(runningOperations > 0 || operations.length > 0) && (
                <span className="ml-0.5 text-[11px] tabular-nums opacity-85">
                  {runningOperations > 0 ? runningOperations : operations.length}
                </span>
              )}
            </Button>
          )}
          <Button variant="outline" size="sm" onClick={() => loadFiles(source === "cloud")}>
            <RefreshCw className="h-3.5 w-3.5" />刷新
          </Button>
        </div>
      </div>

      <LocalRootsDrawer
        open={localRootsOpen}
        onClose={() => setLocalRootsOpen(false)}
        onSaved={() => { void loadRoots() }}
      />

      <SlidePanel
        open={uploadMonitorOpen}
        onClose={() => setUploadMonitorOpen(false)}
        title="文件监控"
        description="管理目录监控任务和上传结果"
        solid
      >
        {uploadMonitorOpen && (
          <Suspense fallback={<p className="text-sm text-muted-foreground">加载中...</p>}>
            <UploadContent embedded />
          </Suspense>
        )}
      </SlidePanel>

      {rapidStatus && (rapidStatus.running || rapidStatus.processed > 0 || rapidStatus.message) && (
        <Card>
          <CardContent className="flex flex-wrap items-center justify-between gap-3 py-3 text-xs text-muted-foreground">
            <div>
              <span className="font-medium text-foreground">跨账号复制任务</span>
              {rapidStatus.source_name && rapidStatus.target_name ? `：${rapidStatus.source_name} → ${rapidStatus.target_name}` : ""}
              <span className="ml-2">已处理 {rapidStatus.processed} 个，成功 {rapidStatus.transferred}，已存在 {rapidStatus.existed}，失败 {rapidStatus.failed}</span>
              {rapidStatus.message ? <span className="ml-2">{rapidStatus.message}</span> : null}
            </div>
            {rapidStatus.running && (
              <Button variant="outline" size="xs" onClick={cancelRapidTransfer}>
                <Loader2 className="h-3.5 w-3.5 animate-spin" />停止任务
              </Button>
            )}
          </CardContent>
        </Card>
      )}

      <div className="flex flex-col gap-2 sm:flex-row sm:flex-wrap sm:items-center sm:gap-2.5">
        <SegmentedControl<Source>
          value={source}
          onChange={switchSource}
          className="w-fit"
          options={[
            { value: "local", label: <span className="inline-flex items-center gap-1.5"><HardDrive className="h-3.5 w-3.5" />本地文件</span> },
            { value: "cloud", label: <span className="inline-flex items-center gap-1.5"><Cloud className="h-3.5 w-3.5" />云端存储</span> },
          ]}
        />
        <div className="w-full sm:w-56">
          {source === "local" ? (
            <Select value={root} onValueChange={value => { setRoot(value); setPath("") }}>
              <SelectTrigger><SelectValue placeholder="选择本地目录" /></SelectTrigger>
              <SelectContent>{roots.local_roots.map(item => <SelectItem key={item.name} value={item.name}>{item.name}</SelectItem>)}</SelectContent>
            </Select>
          ) : (
            <Select value={driverName} onValueChange={value => { setDriverName(value); setPath("") }}>
              <SelectTrigger><SelectValue placeholder="选择云端存储" /></SelectTrigger>
              <SelectContent>
                {cloudStorages.map(storage => (
                  <SelectItem key={storage.id} value={storage.id}>
                    {storage.name}（{storage.type === "115" ? `115 · ${storage.role === "admin" ? "管理员" : "访客"}` : storage.type === "openlist" ? "OpenList" : storage.type === "webdav" ? "WebDAV" : String(storage.type).toUpperCase()}）
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </div>
        <div className="relative w-full sm:min-w-52 sm:flex-1">
          <Search className="absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
          <Input value={query} onChange={event => setQuery(event.target.value)} placeholder="筛选当前目录" className="pl-8" />
        </div>
      </div>

      <Card className="bg-card">
        <CardContent className="space-y-3 pt-4 sm:pt-5">
          <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
            <div className="no-scrollbar flex w-full min-w-0 items-center gap-1 overflow-x-auto whitespace-nowrap sm:w-auto sm:flex-1">
              <Button variant="ghost" size="icon-sm" className="shrink-0" onClick={() => setPath("")} title="根目录"><Home className="h-3.5 w-3.5" /></Button>
              {crumbs.map((crumb, index) => (
                <button key={crumb.path || "root"} className="inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-1 text-xs text-muted-foreground hover:bg-accent" onClick={() => setPath(crumb.path)}>
                  {index > 0 && <ChevronRight className="h-3 w-3" />}{crumb.name}
                </button>
              ))}
            </div>
            <div className="flex flex-wrap shrink-0 items-center justify-end gap-2">
              {source === "cloud" && cacheState && (
                <span className="text-[11px] text-muted-foreground tabular-nums" title={cacheState.updatedAt ? `缓存时间 ${new Date(cacheState.updatedAt).toLocaleString()}` : undefined}>
                  {cacheState.cached ? "缓存" : "已刷新"}
                  {cacheState.updatedAt ? ` · ${new Date(cacheState.updatedAt).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}` : ""}
                </span>
              )}
              <Button variant="outline" size="xs" onClick={makeDir} className="bg-card hover:bg-[var(--color-surface-hover)]">
                <FolderPlus className="h-3.5 w-3.5" />新建目录
              </Button>
              {clipboard && (
                <div className="inline-flex items-center gap-1">
                  <Button variant="outline" size="xs" disabled={!canPaste || pasting} onClick={pasteClipboard} className="bg-card hover:bg-[var(--color-surface-hover)]">
                    {pasting ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ClipboardPaste className="h-3.5 w-3.5" />}
                    粘贴 ({clipboard.files.length})
                  </Button>
                  <Button variant="ghost" size="icon-sm" className="h-7 w-7 text-muted-foreground" onClick={() => setClipboard(null)} title="清空剪贴板">
                    <X className="h-3.5 w-3.5" />
                  </Button>
                </div>
              )}
            </div>
          </div>

          {selectedFiles.length > 0 && (
            <div className="flex flex-wrap items-center gap-2 rounded-xl border border-primary/25 bg-primary/5 px-3 py-2">
              <span className="text-xs font-medium text-foreground">已选 {selectedFiles.length} 项</span>
              <div className="flex flex-wrap items-center gap-1.5">
                {selectedFiles.length === 1 && (
                  <Button variant="outline" size="xs" onClick={rename} className="bg-card hover:bg-[var(--color-surface-hover)]">
                    <Pencil className="h-3.5 w-3.5" />重命名
                  </Button>
                )}
                <Button variant="outline" size="xs" onClick={() => transfer("move")} className="bg-card hover:bg-[var(--color-surface-hover)]">
                  <Move className="h-3.5 w-3.5" />移动
                </Button>
                <Button variant="outline" size="xs" onClick={() => transfer("copy")} className="bg-card hover:bg-[var(--color-surface-hover)]">
                  <Copy className="h-3.5 w-3.5" />复制
                </Button>
                <Button variant="outline" size="xs" onClick={openOrganizeDialog} className="bg-card hover:bg-[var(--color-surface-hover)]">
                  <Sparkles className="h-3.5 w-3.5" />识别整理
                </Button>
                <Button variant="destructive" size="xs" onClick={remove}>
                  <Trash2 className="h-3.5 w-3.5" />删除
                </Button>
              </div>
              <Button
                variant="ghost"
                size="xs"
                className="ml-auto text-muted-foreground"
                onClick={() => setSelected(new Set())}
              >
                取消选择
              </Button>
            </div>
          )}

          {loading ? (
            <div className="flex min-h-48 items-center justify-center text-sm text-muted-foreground"><Loader2 className="mr-2 h-4 w-4 animate-spin" />读取中</div>
          ) : files.length === 0 ? (
            <EmptyState icon={<Folder />} title="当前目录为空" />
          ) : (
            <>
              {/* 移动端触控列表视图 */}
              <div className="divide-y divide-border/70 overflow-hidden rounded-xl border border-border md:hidden">
                {files.map(file => (
                  <div
                    key={`${file.id || ""}:${file.path}`}
                    className="flex items-center gap-2.5 px-3 py-2.5 active:bg-[var(--color-surface-hover)]"
                  >
                    <label className="flex h-8 w-6 shrink-0 items-center justify-center">
                      <input
                        type="checkbox"
                        className="h-4 w-4"
                        checked={selected.has(file.path)}
                        onChange={() => toggleSelected(file)}
                      />
                    </label>
                    <button
                      type="button"
                      className="flex min-w-0 flex-1 items-center gap-2.5 text-left"
                      onClick={() => (file.is_dir ? setPath(file.path) : toggleSelected(file))}
                    >
                      {file.is_dir ? (
                        <Folder className="h-5 w-5 shrink-0 text-amber-500" />
                      ) : (
                        <File className="h-5 w-5 shrink-0 text-muted-foreground" />
                      )}
                      <div className="min-w-0 flex-1">
                        <div className="break-all line-clamp-2 text-[13.5px] font-medium leading-snug text-foreground">
                          {file.name}
                        </div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 text-[11px] text-muted-foreground tabular-nums">
                          <span>{file.is_dir ? "文件夹" : formatSize(file.size)}</span>
                          {file.modified_at ? (
                            <span>· {new Date(file.modified_at * 1000).toLocaleDateString()}</span>
                          ) : null}
                        </div>
                      </div>
                    </button>
                  </div>
                ))}
              </div>

              {/* 桌面端表格视图 */}
              <div className="hidden md:block">
                <TableWrap>
                  <Table>
                    <TableHead>
                      <TableRow>
                        <TableHeaderCell className="w-10">
                          <input type="checkbox" aria-label="全选" checked={allSelected} onChange={toggleSelectAll} />
                        </TableHeaderCell>
                        <TableHeaderCell className="text-left">名称</TableHeaderCell>
                        <TableHeaderCell className="text-right">大小</TableHeaderCell>
                        <TableHeaderCell className="text-right">修改时间</TableHeaderCell>
                      </TableRow>
                    </TableHead>
                    <tbody>
                      {files.map(file => (
                        <TableRow key={`${file.id || ""}:${file.path}`}>
                          <TableCell><input type="checkbox" checked={selected.has(file.path)} onChange={() => toggleSelected(file)} /></TableCell>
                          <TableCell>
                            <button className="flex max-w-full items-center gap-2 text-left hover:text-primary" onClick={() => file.is_dir ? setPath(file.path) : toggleSelected(file)}>
                              {file.is_dir ? <Folder className="h-4 w-4 shrink-0 text-amber-500" /> : <File className="h-4 w-4 shrink-0 text-muted-foreground" />}
                              <span className="truncate">{file.name}</span>
                            </button>
                          </TableCell>
                          <TableCell className="text-right text-xs text-muted-foreground">{file.is_dir ? "-" : formatSize(file.size)}</TableCell>
                          <TableCell className="text-right text-xs text-muted-foreground">{file.modified_at ? new Date(file.modified_at * 1000).toLocaleString() : "-"}</TableCell>
                        </TableRow>
                      ))}
                    </tbody>
                  </Table>
                </TableWrap>
              </div>
            </>
          )}

          {path && <Button variant="ghost" size="xs" onClick={() => setPath(parentPath(path))}>返回上级</Button>}
        </CardContent>
      </Card>

      <Dialog open={organizeDialogOpen} onOpenChange={setOrganizeDialogOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>识别整理选中文件</DialogTitle>
            <DialogDescription>
              选择一个已创建的整理任务，将使用该任务除来源目录外的配置整理当前选中的 {selectedFiles.length} 个项目。
            </DialogDescription>
          </DialogHeader>
          <div className="space-y-3">
            {availableOrganizerTasks.length === 0 ? (
              <EmptyState icon={<Sparkles />} title={source === "local" ? "暂无本地整理任务" : "暂无云端整理任务"} />
            ) : (
              <>
                <Select value={selectedOrganizerTask} onValueChange={setSelectedOrganizerTask}>
                  <SelectTrigger><SelectValue placeholder="选择整理任务" /></SelectTrigger>
                  <SelectContent>
                    {availableOrganizerTasks.map(({ task, index }) => (
                      <SelectItem key={index} value={String(index)}>
                        {task.name || `整理任务 #${index + 1}`}{task.enabled === false ? "（未启用）" : ""}{task.dry_run ? "（演练）" : ""}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                {selectedOrganizerTask && organizerTasks[Number(selectedOrganizerTask)] && (
                  <div className="rounded-md border bg-muted/30 p-3 text-xs text-muted-foreground space-y-1">
                    <div className="break-all">电影目标：{organizerTasks[Number(selectedOrganizerTask)].movie_dest_path || "未配置"}</div>
                    <div className="break-all">剧集目标：{organizerTasks[Number(selectedOrganizerTask)].tv_dest_path || "未配置"}</div>
                    <div>模式：{organizerTasks[Number(selectedOrganizerTask)].dry_run ? "演练，不实际改名移动" : "实际执行"}</div>
                  </div>
                )}
              </>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setOrganizeDialogOpen(false)} disabled={organizing} className="bg-card hover:bg-[var(--color-surface-hover)]">取消</Button>
            <Button onClick={runManualOrganize} disabled={organizing || !selectedOrganizerTask || availableOrganizerTasks.length === 0}>
              {organizing ? <Loader2 className="h-4 w-4 animate-spin" /> : <Sparkles className="h-4 w-4" />}
              开始整理
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={operationMonitorOpen} onOpenChange={setOperationMonitorOpen}>
        <DialogContent className="max-w-md">
          <DialogHeader>
            <DialogTitle>文件操作记录</DialogTitle>
            <DialogDescription>最近 20 条文件管理与跨账号复制任务状态。</DialogDescription>
          </DialogHeader>
          <div className="space-y-2.5">
            {rapidStatus?.running && (
              <div className="rounded-lg border bg-muted/40 p-2.5 text-xs">
                <div className="flex items-center gap-1 font-medium text-foreground">
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />跨账号复制
                </div>
                <div className="mt-1 text-muted-foreground">
                  {rapidStatus.processed}/{rapidStatus.total || "?"}，成功 {rapidStatus.transferred}，已存在 {rapidStatus.existed}，失败 {rapidStatus.failed}
                </div>
                {rapidStatus.message ? <div className="mt-1 break-all text-muted-foreground">{rapidStatus.message}</div> : null}
              </div>
            )}
            {operations.length === 0 && !rapidStatus?.running ? (
              <div className="py-6 text-center text-xs text-muted-foreground">暂无文件操作</div>
            ) : (
              <div className="max-h-72 space-y-2 overflow-auto">
                {operations.map(item => (
                  <div key={item.id} className="rounded-lg border p-2.5 text-xs">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-medium text-foreground">{item.title}</span>
                      <span className={item.state === "error" ? "text-destructive" : item.state === "success" ? "text-emerald-600" : "text-muted-foreground"}>
                        {item.state === "running" ? "执行中" : item.state === "success" ? "完成" : "失败"}
                      </span>
                    </div>
                    <div className="mt-1 break-all text-muted-foreground">{item.detail}</div>
                  </div>
                ))}
              </div>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" size="sm" onClick={() => setOperationMonitorOpen(false)}>关闭</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
