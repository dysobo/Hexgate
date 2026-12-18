import { useCallback, useEffect, useRef, useState } from "react"
import { createPortal } from "react-dom"
import QRCode from "qrcode"
import { Copy, ExternalLink, Lock, QrCode, X } from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import type { PluginAuthFlowSpec } from "@/lib/config"
import { apiFetch, copyText } from "@/lib/utils"

interface PluginAuthModalProps {
  open: boolean
  pluginId: string
  flow: PluginAuthFlowSpec | null
  startParams?: Record<string, unknown>
  onClose: () => void
  onCompleted: (result: Record<string, unknown>) => void
}

type AuthStatus = "loading" | "waiting" | "scanned" | "success" | "expired" | "error"

export default function PluginAuthModal({
  open,
  pluginId,
  flow,
  startParams,
  onClose,
  onCompleted,
}: PluginAuthModalProps) {
  const [status, setStatus] = useState<AuthStatus>("loading")
  const [qrcodeUrl, setQrcodeUrl] = useState("")
  const [authUrl, setAuthUrl] = useState("")
  const [message, setMessage] = useState("")
  const [errorMsg, setErrorMsg] = useState("")
  const [needPassword, setNeedPassword] = useState(false)
  const [twoFactorPassword, setTwoFactorPassword] = useState("")
  const [submitting2FA, setSubmitting2FA] = useState(false)
  const activeRef = useRef(false)
  const abortRef = useRef<AbortController | null>(null)
  const sessionIdRef = useRef("")
  const lastQrRawRef = useRef("")

  const stop = useCallback(() => {
    activeRef.current = false
    abortRef.current?.abort()
    abortRef.current = null
  }, [])

  const renderQRImage = async (raw: string) => {
    if (!raw) return ""
    if (raw.startsWith("data:")) return raw
    if (raw.startsWith("https://qrcodeapi.115.com/")) return raw
    try {
      return await QRCode.toDataURL(raw, { width: 280, margin: 2 })
    } catch {
      return raw
    }
  }

  const onCloseRef = useRef(onClose)
  const onCompletedRef = useRef(onCompleted)
  const startParamsRef = useRef(startParams)
  useEffect(() => {
    onCloseRef.current = onClose
    onCompletedRef.current = onCompleted
    startParamsRef.current = startParams
  }, [onClose, onCompleted, startParams])
  const flowId = flow?.id ?? ""

  const startFlow = useCallback(async () => {
    if (!flowId || !activeRef.current) return
    setStatus("loading")
    setErrorMsg("")
    setMessage("")
    setQrcodeUrl("")
    setAuthUrl("")
    setNeedPassword(false)
    setTwoFactorPassword("")
    sessionIdRef.current = ""
    lastQrRawRef.current = ""

    try {
      const ac = new AbortController()
      abortRef.current = ac

      const res = await apiFetch(`/api/plugins/${encodeURIComponent(pluginId)}/auth/${encodeURIComponent(flowId)}/start`, {
        method: "POST",
        body: JSON.stringify({ params: startParamsRef.current ?? {} }),
        signal: ac.signal,
      })
      const json = await res.json()
      if (!res.ok) {
        throw new Error(json.error || "启动认证流程失败")
      }

      if (json.status === "completed") {
        setStatus("success")
        onCompletedRef.current((json.result as Record<string, unknown>) || {})
        onCloseRef.current()
        return
      }

      const rawQR = String(json.qrcode_png || json.qrcode_url || json.result?.qrcode || "")
      if (rawQR) {
        lastQrRawRef.current = rawQR
        const img = await renderQRImage(rawQR)
        if (!activeRef.current) return
        setQrcodeUrl(img)
      }
      if (json.auth_url) {
        setAuthUrl(String(json.auth_url))
      }
      if (json.message) {
        setMessage(String(json.message))
      }
      setStatus("waiting")

      const sessionId = String(json.session_id || "")
      sessionIdRef.current = sessionId
      if (!sessionId) {
        return
      }

      while (activeRef.current) {
        await new Promise(r => setTimeout(r, 2000))
        if (!activeRef.current) return

        try {
          const pollAc = new AbortController()
          abortRef.current = pollAc
          const pollRes = await apiFetch(
            `/api/plugins/${encodeURIComponent(pluginId)}/auth/${encodeURIComponent(flowId)}/status?session_id=${encodeURIComponent(sessionId)}`,
            { signal: pollAc.signal }
          )
          const pollJson = await pollRes.json()
          if (!pollRes.ok) {
            throw new Error(pollJson.error || "轮询认证状态失败")
          }
          if (pollJson.message) {
            setMessage(String(pollJson.message))
          }
          const refreshedQR = String(pollJson.result?.qrcode || "")
          if (refreshedQR && refreshedQR !== lastQrRawRef.current) {
            lastQrRawRef.current = refreshedQR
            const img = await renderQRImage(refreshedQR)
            if (!activeRef.current) return
            setQrcodeUrl(img)
          }
          if (pollJson.result?.need_password) {
            setNeedPassword(true)
          }
          if (pollJson.status === "completed") {
            setNeedPassword(false)
            setStatus("success")
            onCompletedRef.current((pollJson.result as Record<string, unknown>) || {})
            onCloseRef.current()
            return
          }
          if (pollJson.status === "scanned") {
            setStatus("scanned")
          } else if (pollJson.status === "expired") {
            setNeedPassword(false)
            setStatus("expired")
            setErrorMsg(String(pollJson.message || "认证会话已过期"))
            return
          } else if (pollJson.status === "failed") {
            setNeedPassword(false)
            setStatus("error")
            setErrorMsg(String(pollJson.message || "认证失败"))
            return
          } else {
            setStatus("waiting")
          }
        } catch (err: unknown) {
          if (err instanceof DOMException && err.name === "AbortError") return
          setStatus("error")
          setErrorMsg(err instanceof Error ? err.message : "轮询认证状态失败")
          return
        }
      }
    } catch (err: unknown) {
      if (err instanceof DOMException && err.name === "AbortError") return
      setStatus("error")
      setErrorMsg(err instanceof Error ? err.message : "启动认证失败")
    }
  }, [flowId, pluginId])

  useEffect(() => {
    if (!open || !flowId) {
      stop()
      return
    }
    activeRef.current = true
    void startFlow()
    return () => stop()
  }, [flowId, open, startFlow, stop])

  const submit2FA = async () => {
    const pwd = twoFactorPassword.trim()
    if (!pwd || !sessionIdRef.current) return
    setSubmitting2FA(true)
    setErrorMsg("")
    try {
      const res = await apiFetch(`/api/plugins/${encodeURIComponent(pluginId)}/actions/submit_2fa`, {
        method: "POST",
        body: JSON.stringify({
          params: {
            session_id: sessionIdRef.current,
            password: pwd,
          },
        }),
      })
      const json = await res.json().catch(() => ({}))
      if (!res.ok) {
        throw new Error(json.error || "提交两步验证密码失败")
      }
      setTwoFactorPassword("")
      setNeedPassword(false)
      setMessage(String(json.message || "已提交两步验证密码，正在校验..."))
    } catch (err: unknown) {
      setErrorMsg(err instanceof Error ? err.message : "提交两步验证密码失败")
    } finally {
      setSubmitting2FA(false)
    }
  }

  useEffect(() => {
    if (!open || !flow) return
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation()
        onCloseRef.current()
      }
    }
    document.addEventListener("keydown", handleKeyDown)
    return () => document.removeEventListener("keydown", handleKeyDown)
  }, [flow, open])

  if (!open || !flow) return null

  const statusConfig: Record<AuthStatus, { text: string; className: string }> = {
    loading: { text: "正在初始化认证会话...", className: "bg-muted text-muted-foreground" },
    waiting: { text: message || "等待确认", className: "bg-warning/10 text-warning border border-warning/30" },
    scanned: { text: "已扫码，请在客户端确认", className: "bg-info/10 text-info border border-info/25" },
    success: { text: "认证成功", className: "bg-success/10 text-success border border-success/30" },
    expired: { text: errorMsg || "认证会话已过期", className: "bg-destructive/10 text-destructive border border-destructive/30" },
    error: { text: errorMsg || "认证出错", className: "bg-destructive/10 text-destructive border border-destructive/30" },
  }
  const badge = statusConfig[status]

  return createPortal(
    <div className="fixed inset-0 z-[1040] flex items-center justify-center">
      <div data-ui-slot="dialog-overlay" className="absolute inset-0 bg-slate-950/42" onClick={onClose} />
      <div data-ui-slot="dialog" className="relative mx-3 w-full max-w-md max-h-[90dvh] overflow-y-auto rounded-xl border border-border/70 bg-card shadow-xl">
        <div className="flex items-center justify-between p-4 border-b">
          <div className="flex items-center gap-2">
            <QrCode className="h-4 w-4 text-primary" />
            <h3 className="text-base font-semibold">{flow.title || "插件认证向导"}</h3>
          </div>
          <Button variant="ghost" size="icon-sm" onClick={onClose} aria-label="关闭">
            <X className="h-4 w-4 text-muted-foreground" />
          </Button>
        </div>

        <div className="p-4 sm:p-6 space-y-4 sm:space-y-5">
          <div className="text-center">
            <Badge className={badge.className}>{badge.text}</Badge>
          </div>

          {flow.kind === "qrcode" && !needPassword && (
            <div className="flex justify-center">
              {qrcodeUrl ? (
                <img src={qrcodeUrl} alt="Auth QR" className="w-[min(240px,100%)] aspect-square h-auto rounded-xl shadow-md bg-white p-2" />
              ) : (
                <div className="w-[min(240px,100%)] aspect-square rounded-xl bg-muted animate-pulse flex items-center justify-center text-xs text-muted-foreground">
                  生成中...
                </div>
              )}
            </div>
          )}

          {needPassword && (
            <div className="space-y-3 rounded-lg border border-border bg-muted/30 p-3.5">
              <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                <Lock className="h-3.5 w-3.5 text-primary" />
                <span>请输入账号两步验证（2FA）密码</span>
              </div>
              <Input
                type="password"
                placeholder="输入 Telegram 云端密码"
                value={twoFactorPassword}
                onChange={e => setTwoFactorPassword(e.target.value)}
                onKeyDown={e => {
                  if (e.key === "Enter") {
                    e.preventDefault()
                    void submit2FA()
                  }
                }}
              />
              {errorMsg && <p className="text-xs text-destructive">{errorMsg}</p>}
              <div className="flex justify-end">
                <Button size="sm" onClick={() => void submit2FA()} disabled={submitting2FA || !twoFactorPassword.trim()}>
                  {submitting2FA ? "提交中..." : "确认密码"}
                </Button>
              </div>
            </div>
          )}

          {authUrl && (
            <div className="space-y-2 rounded-lg border border-border bg-muted/30 p-3">
              <div className="text-xs text-muted-foreground break-all">{authUrl}</div>
              <div className="flex items-center justify-end gap-2">
                <Button variant="outline" size="xs" onClick={() => void copyText(authUrl)}>
                  <Copy className="h-3.5 w-3.5" />
                  复制链接
                </Button>
                <Button size="xs" onClick={() => window.open(authUrl, "_blank", "noopener,noreferrer")}>
                  <ExternalLink className="h-3.5 w-3.5" />
                  前往授权
                </Button>
              </div>
            </div>
          )}

          {(status === "expired" || status === "error") && (
            <div className="flex justify-center">
              <Button size="sm" onClick={() => { activeRef.current = true; void startFlow() }}>
                重试
              </Button>
            </div>
          )}
        </div>
      </div>
    </div>,
    document.body
  )
}
