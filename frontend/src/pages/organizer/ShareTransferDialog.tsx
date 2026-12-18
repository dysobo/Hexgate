/**
 * 「分享转存」弹窗（接口开关、保存目录、接口地址复制、手动转存）。
 *
 * 拆分自 `Organizer.tsx`：接管 transferLink / apiPathCopied / manualTransferring 三个 state，
 * 以及 copyShareTransferAPIPath / manualShareTransfer 两个处理函数；请求 URL、method、payload、
 * 复制图标回弹的 1600ms 与全部文案保持原样。
 *
 * 与页面的交互：share_transfer 草稿仍留在页面（useAutoSave 依赖它），这里通过 props 拿到
 * 合并默认值后的草稿与 updateShareTransfer 回调；apiPath / folderBrowseDisabledReason 也由页面算好传入。
 * 手动转存的 payload 里原来读 `shareTransferDraft.save_path`，改用合并后的 `shareTransfer.save_path`
 * 值相等（草稿写入时总是 `{ ...defaultShareTransfer, ...prev }`）。
 */
import { useState } from "react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Separator } from "@/components/ui/separator"
import { Switch } from "@/components/ui/switch"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Check, Copy, Loader2, Play, Share2 } from "lucide-react"
import { apiFetch, copyText } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import RemoteFolderPicker from "@/components/RemoteFolderPicker"
import type { ShareTransferConfig } from "./types"

type ShareTransferDialogProps = {
  /** 合并默认值后的 share_transfer 草稿（原页面里的 const shareTransfer） */
  shareTransfer: ShareTransferConfig
  /** 原 updateShareTransfer */
  onUpdateShareTransfer: <K extends keyof ShareTransferConfig>(field: K, value: ShareTransferConfig[K]) => void
  /** 原页面里的 const apiPath */
  apiPath: string
  /** 原页面里的 const folderBrowseDisabledReason */
  folderBrowseDisabledReason: string
  /** 原页面里的 showMsg */
  showMsg: (type: "success" | "error", text: string) => void
}

export default function ShareTransferDialog({
  shareTransfer,
  onUpdateShareTransfer,
  apiPath,
  folderBrowseDisabledReason,
  showMsg,
}: ShareTransferDialogProps) {
  const [transferLink, setTransferLink] = useState("")
  const [apiPathCopied, setAPIPathCopied] = useState(false)
  const [manualTransferring, setManualTransferring] = useState(false)

  const copyShareTransferAPIPath = async () => {
    try {
      await copyText(apiPath)
      setAPIPathCopied(true)
      setTimeout(() => setAPIPathCopied(false), 1600)
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err, "复制失败"))
    }
  }

  const manualShareTransfer = async () => {
    setManualTransferring(true)
    try {
      const res = await apiFetch("/api/organizer/share-transfer", {
        method: "POST",
        body: JSON.stringify({
          link: transferLink,
          save_path: shareTransfer.save_path,
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error)
      showMsg("success", data.message || "分享转存流程已完成")
      setTransferLink("")
    } catch (err: unknown) {
      showMsg("error", getErrorMessage(err))
    } finally {
      setManualTransferring(false)
    }
  }

  return (
    <Dialog>
      <DialogTrigger asChild>
        <Button size="xs" variant="outline" className="bg-card hover:bg-[var(--color-surface-hover)]"><Share2 className="mr-2 h-3.5 w-3.5" />分享转存</Button>
      </DialogTrigger>
      <DialogContent className="bg-card">
        <DialogHeader>
          <DialogTitle>分享转存</DialogTitle>
          <DialogDescription>接收网盘分享链接到指定来源目录（由具备分享转存能力的插件执行），随后自动识别整理并生成 STRM。</DialogDescription>
        </DialogHeader>
        <div className="grid grid-cols-1 gap-4 [&>*]:min-w-0">
          <label className="flex items-center gap-2 text-sm"><Switch checked={shareTransfer.enabled} onCheckedChange={v => onUpdateShareTransfer("enabled", v)} />启用分享转存接口</label>
          <div className="space-y-2">
            <Label>保存到来源目录</Label>
            <RemoteFolderPicker
              value={shareTransfer.save_path}
              placeholder="从 115 根目录选择"
              browseDisabledReason={folderBrowseDisabledReason}
              onChange={path => onUpdateShareTransfer("save_path", path)}
            />
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="flex items-center gap-2 text-sm"><Switch checked={shareTransfer.auto_organize} onCheckedChange={v => onUpdateShareTransfer("auto_organize", v)} />转存后识别整理</label>
            <label className="flex items-center gap-2 text-sm"><Switch checked={shareTransfer.auto_generate_strm} onCheckedChange={v => onUpdateShareTransfer("auto_generate_strm", v)} />整理后生成 STRM</label>
          </div>
          <Separator />
          <div className="space-y-2">
            <div className="flex flex-col gap-1 sm:flex-row sm:items-end sm:justify-between">
              <Label>接口地址</Label>
              <span className="text-xs text-muted-foreground">GET 直接拼接参数；POST 可提交 JSON：{"{ link, key }"}</span>
            </div>
            <div className="flex items-center gap-2">
              <Input readOnly value={apiPath} className="min-w-0 flex-1" />
              <Button type="button" variant="outline" size="icon" onClick={copyShareTransferAPIPath} title="复制接口地址" className="shrink-0 bg-card hover:bg-[var(--color-surface-hover)]">
                {apiPathCopied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
              </Button>
            </div>
          </div>
          <div className="space-y-2">
            <Label>手动转存链接</Label>
            <Input value={transferLink} onChange={e => setTransferLink(e.target.value)} placeholder="https://115.com/s/xxxx?password=yyyy" />
          </div>
        </div>
        <DialogFooter>
          <Button onClick={manualShareTransfer} disabled={manualTransferring || !transferLink || !shareTransfer.enabled}>
            {manualTransferring ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
            手动转存
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
