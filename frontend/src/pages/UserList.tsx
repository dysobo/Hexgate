import { useCallback, useEffect, useMemo, useRef, useState } from "react"
import {
  CalendarDays,
  CalendarPlus,
  Infinity as InfinityIcon,
  Link2,
  Loader2,
  Lock,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  Unlock,
  Users,
  X,
} from "lucide-react"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { EmptyState } from "@/components/ui/empty-state"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { SegmentedControl } from "@/components/ui/segmented-control"
import { Switch } from "@/components/ui/switch"
import { AdvancedSection } from "@/components/ui/advanced-section"
import SlidePanel from "@/components/SlidePanel"
import EmbyInvitesDialog from "@/pages/emby/EmbyInvitesDialog"
import { useToast } from "@/lib/toast"
import { apiQuery, queryKeys, useApiMutation, useApiQuery } from "@/lib/query"
import { getErrorMessage } from "@/lib/config"
import {
  buildEmbyUserDeleteURL,
  buildPlaybackClientInfo,
  buildUserPlaybackURL,
  filterAdminUsers,
  getAdminUserDisplayName,
  isCurrentEmbyUser,
  normalizeAdminUsers,
  sortAdminUsers,
  type AdminUser,
  type EmbyUser,
} from "./userListData"

type Tab = "users" | "groups"
type UserStatusFilter = "all" | "disabled" | "expired" | "never"
type DetailTab = "overview" | "playback"
type UserGroup = { id: string; name: string; members?: string[] }
type Playback = {
  id: number
  media: string
  source?: string
  client?: string
  device?: string
  ip?: string
  network?: string
  location?: string
  started_at: string
  duration_seconds?: number
  last_progress_percent?: number
}

const USER_DATA_KEYS = [queryKeys.users.emby()] as const
const USER_GROUP_KEYS = [queryKeys.users.root] as const

const displayName = getAdminUserDisplayName
const dateText = (value?: string) => (value ? new Date(value).toLocaleString("zh-CN", { hour12: false }) : "—")
const shortDateText = (value?: string) => (value ? value.slice(0, 10) : "未设置")
const dateValue = (value?: string) => value?.slice(0, 10) || ""
const durationText = (seconds = 0) => `${Math.floor(seconds / 3600) ? `${Math.floor(seconds / 3600)}小时` : ""}${Math.floor((seconds % 3600) / 60)}分钟`

function avatarLabel(user: AdminUser) {
  return Array.from(displayName(user).trim()).find(ch => /[\p{L}\p{N}]/u.test(ch))?.toUpperCase() || "?"
}

function UserAvatar({ user }: { user: AdminUser }) {
  const [failed, setFailed] = useState(false)
  useEffect(() => setFailed(false), [user.avatar_url])
  if (user.avatar_url && !failed) {
    return (
      <img
        src={user.avatar_url}
        alt=""
        className="h-7 w-7 shrink-0 rounded border border-border object-cover"
        loading="lazy"
        decoding="async"
        onError={() => setFailed(true)}
      />
    )
  }
  return (
    <span
      aria-hidden="true"
      className="flex h-7 w-7 shrink-0 items-center justify-center rounded border border-border bg-muted font-mono text-[11px] font-semibold text-foreground"
    >
      {avatarLabel(user)}
    </span>
  )
}

export default function UserListPage({ embedded = false }: { embedded?: boolean } = {}) {
  const [tab, setTab] = useState<Tab>("users")
  const [statusFilter, setStatusFilter] = useState<UserStatusFilter>("all")
  const [searchQuery, setSearchQuery] = useState("")
  const embyUsersQuery = useApiQuery<{ data?: EmbyUser[] }>("/api/users/emby", {
    key: queryKeys.users.emby(),
    staleTime: 0,
    refetchOnMount: "always",
  })
  const groupsQuery = useApiQuery<{ data?: UserGroup[] }>("/api/users/emby/groups", {
    key: queryKeys.users.groups(),
    staleTime: 0,
    refetchOnMount: "always",
  })

  const embyUsers = useMemo(
    () => (embyUsersQuery.data?.data || []).filter(user => user.emby_user_id?.trim()),
    [embyUsersQuery.data]
  )
  const groups = useMemo(() => groupsQuery.data?.data || [], [groupsQuery.data])
  const loading = embyUsersQuery.isPending

  const [busy, setBusy] = useState("")
  const [invitesOpen, setInvitesOpen] = useState(false)
  const [detailUser, setDetailUser] = useState<AdminUser | null>(null)
  const [detailTab, setDetailTab] = useState<DetailTab>("overview")
  const [detailExpiry, setDetailExpiry] = useState("")
  const [detailNeverExpires, setDetailNeverExpires] = useState(false)
  const [detailIP, setDetailIP] = useState("")
  const [detailGroups, setDetailGroups] = useState<Record<string, boolean>>({})
  const detailExpiryInput = useRef<HTMLInputElement>(null)

  const [newGroupName, setNewGroupName] = useState("")
  const [groupMember, setGroupMember] = useState<Record<string, string>>({})
  const [groupDays, setGroupDays] = useState<Record<string, string>>({})
  const [groupDates, setGroupDates] = useState<Record<string, string>>({})
  const [groupIPs, setGroupIPs] = useState<Record<string, string>>({})

  const playbackQuery = useApiQuery<{ data?: Playback[] }>(
    detailUser ? buildUserPlaybackURL(detailUser.emby_user_id) : "",
    {
      key: queryKeys.playback.byUser(detailUser?.emby_user_id || "none"),
      enabled: Boolean(detailUser),
      staleTime: 0,
      refetchOnMount: "always",
    }
  )
  const playback = useMemo(() => playbackQuery.data?.data || [], [playbackQuery.data])
  const playbackLoading = Boolean(detailUser) && playbackQuery.isPending
  const playbackError = Boolean(detailUser) && playbackQuery.isError

  const { toast } = useToast()
  const show = useCallback((variant: "success" | "error", text: string) => toast({ variant, text }), [toast])

  const allUsers = useMemo(() => normalizeAdminUsers(embyUsers), [embyUsers])
  const sortedUsers = useMemo(() => sortAdminUsers(allUsers), [allUsers])
  const users = useMemo(() => {
    const searched = filterAdminUsers(sortedUsers, searchQuery)
    if (statusFilter === "disabled") return searched.filter(u => u.is_disabled)
    if (statusFilter === "expired") return searched.filter(u => u.is_expired && !u.never_expires)
    if (statusFilter === "never") return searched.filter(u => u.never_expires)
    return searched
  }, [sortedUsers, searchQuery, statusFilter])

  const stats = useMemo(
    () => ({
      total: allUsers.length,
      disabled: allUsers.filter(u => u.is_disabled).length,
      expired: allUsers.filter(u => u.is_expired && !u.never_expires).length,
      never: allUsers.filter(u => u.never_expires).length,
    }),
    [allUsers]
  )

  const mutate = async (key: string, action: () => Promise<void>, success: string) => {
    setBusy(key)
    try {
      await action()
      show("success", success)
    } catch (error) {
      show("error", getErrorMessage(error))
    } finally {
      setBusy("")
    }
  }

  const userDataMutation = useApiMutation(
    (variables: { url: string; method: string; body?: string }) =>
      apiQuery(variables.url, { method: variables.method, body: variables.body }),
    { invalidate: USER_DATA_KEYS }
  )

  const userGroupMutation = useApiMutation(
    (variables: { url: string; method: string; body?: string }) =>
      apiQuery(variables.url, { method: variables.method, body: variables.body }),
    { invalidate: USER_GROUP_KEYS }
  )

  const saveDetailGroupsMutation = useApiMutation(
    async (variables: { userId: string; add: string[]; remove: string[] }) => {
      await Promise.all([
        ...variables.add.map(groupId =>
          apiQuery(`/api/users/emby/groups/${encodeURIComponent(groupId)}/members`, {
            method: "POST",
            body: JSON.stringify({ user_id: variables.userId }),
          })
        ),
        ...variables.remove.map(groupId =>
          apiQuery(`/api/users/emby/groups/${encodeURIComponent(groupId)}/members/${encodeURIComponent(variables.userId)}`, {
            method: "DELETE",
          })
        ),
      ])
    },
    { invalidate: USER_GROUP_KEYS }
  )

  const applyGroupMutation = useApiMutation(
    async (variables: { action: "add" | "date" | "clear" | "never" | "ip"; ids: string[]; days?: number; date?: string; threshold?: number }) => {
      const { action, ids } = variables
      if (action === "add") {
        await apiQuery("/api/users/emby/batch-expiry", { method: "POST", body: JSON.stringify({ user_ids: ids, days: variables.days }) })
      } else if (action === "date") {
        await Promise.all(
          ids.map(id =>
            apiQuery(`/api/users/emby/${encodeURIComponent(id)}/expiry`, {
              method: "PUT",
              body: JSON.stringify({ expires_at: variables.date, never_expires: false }),
            })
          )
        )
      } else if (action === "ip") {
        await Promise.all(
          ids.map(id =>
            apiQuery(`/api/users/emby/${encodeURIComponent(id)}/ip-threshold`, {
              method: "PUT",
              body: JSON.stringify({ ip_threshold: variables.threshold }),
            })
          )
        )
      } else {
        await apiQuery(
          action === "never" ? "/api/users/emby/batch-never-expire" : "/api/users/emby/batch-clear-expiry",
          { method: "POST", body: JSON.stringify({ user_ids: ids }) }
        )
      }
    },
    { invalidate: USER_DATA_KEYS }
  )

  const toggleDisabled = (user: AdminUser) =>
    mutate(
      `status:${user.emby_user_id}`,
      async () => {
        if (!isCurrentEmbyUser(user)) throw new Error("当前 Emby 中不存在该用户，仅可删除 Hexgate 本地记录")
        await userDataMutation.mutateAsync({
          url: `/api/users/emby/${encodeURIComponent(user.emby_user_id)}/disabled`,
          method: "PUT",
          body: JSON.stringify({ disabled: !user.is_disabled }),
        })
        setDetailUser(cur => (cur?.emby_user_id === user.emby_user_id ? { ...cur, is_disabled: !user.is_disabled } : cur))
      },
      user.is_disabled ? "用户已解封" : "用户已封号"
    )

  const deleteLocalUser = (user: AdminUser) => {
    if (!confirm(`确定从 Hexgate 删除「${displayName(user)}」的本地记录吗？不会删除 Emby 用户。`)) return
    void mutate(
      `delete:${user.emby_user_id}`,
      async () => {
        await userGroupMutation.mutateAsync({ url: buildEmbyUserDeleteURL(user.emby_user_id), method: "DELETE" })
        if (detailUser?.emby_user_id === user.emby_user_id) setDetailUser(null)
      },
      "Hexgate 本地用户记录已删除"
    )
  }

  const openUserDetail = (user: AdminUser) => {
    setDetailUser(user)
    setDetailTab("overview")
    setDetailExpiry(dateValue(user.expires_at))
    setDetailNeverExpires(Boolean(user.never_expires))
    setDetailIP(user.ip_threshold ? String(user.ip_threshold) : "")
    setDetailGroups(Object.fromEntries(groups.map(g => [g.id, Boolean(g.members?.includes(user.emby_user_id))])))
  }

  const saveDetailExpiry = (clear = false) =>
    detailUser &&
    mutate(
      `detail-expiry:${detailUser.emby_user_id}`,
      async () => {
        const payload = clear
          ? { expires_at: "", never_expires: false }
          : { expires_at: detailNeverExpires ? "" : detailExpiry, never_expires: detailNeverExpires }
        if (!clear && !detailNeverExpires && !detailExpiry) throw new Error("请选择到期日期")
        await userDataMutation.mutateAsync({
          url: `/api/users/emby/${encodeURIComponent(detailUser.emby_user_id)}/expiry`,
          method: "PUT",
          body: JSON.stringify(payload),
        })
        const computedExpired = !payload.never_expires && Boolean(payload.expires_at) && new Date(payload.expires_at).getTime() < Date.now()
        setDetailUser(cur =>
          cur ? { ...cur, expires_at: payload.expires_at || undefined, never_expires: payload.never_expires, is_expired: computedExpired } : cur
        )
        if (clear) {
          setDetailExpiry("")
          setDetailNeverExpires(false)
        }
      },
      clear ? "到期设置已清除" : "到期设置已更新"
    )

  const saveDetailIP = () =>
    detailUser &&
    mutate(
      `detail-ip:${detailUser.emby_user_id}`,
      async () => {
        const threshold = detailIP.trim() === "" ? 0 : Number(detailIP)
        if (!Number.isInteger(threshold) || threshold < 0 || threshold === 1) throw new Error("IP 阈值至少为 2；留空表示默认")
        await userDataMutation.mutateAsync({
          url: `/api/users/emby/${encodeURIComponent(detailUser.emby_user_id)}/ip-threshold`,
          method: "PUT",
          body: JSON.stringify({ ip_threshold: threshold }),
        })
        setDetailUser(cur => (cur ? { ...cur, ip_threshold: threshold } : cur))
      },
      "IP 阈值已更新"
    )

  const saveDetailGroups = () =>
    detailUser &&
    mutate(
      `detail-groups:${detailUser.emby_user_id}`,
      async () => {
        const currentIDs = new Set(groups.filter(g => g.members?.includes(detailUser.emby_user_id)).map(g => g.id))
        const selectedIDs = new Set(groups.filter(g => detailGroups[g.id]).map(g => g.id))
        await saveDetailGroupsMutation.mutateAsync({
          userId: detailUser.emby_user_id,
          add: groups.filter(g => selectedIDs.has(g.id) && !currentIDs.has(g.id)).map(g => g.id),
          remove: groups.filter(g => !selectedIDs.has(g.id) && currentIDs.has(g.id)).map(g => g.id),
        })
        setDetailUser(cur => (cur ? { ...cur, groups: groups.filter(g => selectedIDs.has(g.id)).map(g => g.name) } : cur))
      },
      "用户组已更新"
    )

  const groupRequest = (key: string, url: string, options: RequestInit, success: string) =>
    mutate(
      key,
      async () => {
        await userGroupMutation.mutateAsync({
          url,
          method: options.method || "GET",
          body: typeof options.body === "string" ? options.body : undefined,
        })
      },
      success
    )

  const applyGroup = (group: UserGroup, action: "add" | "date" | "clear" | "never" | "ip") =>
    mutate(
      `group:${group.id}`,
      async () => {
        const ids = group.members || []
        if (!ids.length) throw new Error("用户组暂无成员")
        if (action === "add") {
          const days = Number(groupDays[group.id])
          if (!days) throw new Error("请填写增加天数")
          await applyGroupMutation.mutateAsync({ action, ids, days })
        } else if (action === "date") {
          const date = groupDates[group.id]
          if (!date) throw new Error("请选择到期日期")
          await applyGroupMutation.mutateAsync({ action, ids, date })
        } else if (action === "ip") {
          const raw = (groupIPs[group.id] || "").trim()
          const threshold = raw === "" ? 0 : Number(raw)
          if (!Number.isInteger(threshold) || threshold < 0 || threshold === 1) throw new Error("IP 阈值至少为 2；留空表示默认")
          await applyGroupMutation.mutateAsync({ action, ids, threshold })
        } else {
          await applyGroupMutation.mutateAsync({ action, ids })
        }
      },
      "用户组批量操作已完成"
    )

  return (
    <div className="space-y-4">
      {embedded ? (
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <div className="inline-flex items-center gap-1 rounded-full border border-border/70 bg-muted/40 p-0.5 text-xs">
            <button
              type="button"
              onClick={() => setTab("users")}
              className={`rounded-full px-3 py-1 font-medium transition-colors ${
                tab === "users" ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"
              }`}
            >
              用户列表
              <span className="ml-1 text-[11px] opacity-75 tabular-nums">{stats.total}</span>
            </button>
            <button
              type="button"
              onClick={() => setTab("groups")}
              className={`rounded-full px-3 py-1 font-medium transition-colors ${
                tab === "groups" ? "bg-card text-foreground shadow-xs" : "text-muted-foreground hover:text-foreground"
              }`}
            >
              用户组
              <span className="ml-1 text-[11px] opacity-75 tabular-nums">{groups.length}</span>
            </button>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button size="xs" variant="outline" onClick={() => setInvitesOpen(true)}>
              <Link2 className="h-3.5 w-3.5" />
              邀请链接
            </Button>
            <Button
              size="xs"
              variant="outline"
              onClick={() => {
                void embyUsersQuery.refetch()
                void groupsQuery.refetch()
              }}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
          </div>
        </div>
      ) : (
        <div className="flex flex-wrap items-end justify-between gap-4 border-b border-border pb-4">
          <div>
            <h1 className="text-lg font-semibold tracking-tight text-foreground">Emby 用户管理</h1>
            <p className="mt-0.5 text-xs text-muted-foreground">
              统一管理 Emby 用户的到期时间、并发 IP 阈值、用户组、启停封禁与播放历史
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl<Tab>
              value={tab}
              options={[
                { value: "users", label: "用户列表" },
                { value: "groups", label: "用户组" },
              ]}
              onChange={setTab}
            />
            <Button size="xs" variant="outline" onClick={() => setInvitesOpen(true)}>
              <Link2 className="h-3.5 w-3.5" />
              邀请链接
            </Button>
            <Button
              size="xs"
              variant="outline"
              onClick={() => {
                void embyUsersQuery.refetch()
                void groupsQuery.refetch()
              }}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              刷新
            </Button>
          </div>
        </div>
      )}

      {tab === "users" && (
        <div className="space-y-3.5">
          {/* 可点击状态筛选胶囊条 */}
          <div className="flex flex-wrap items-center gap-2">
            {(
              [
                { key: "all" as const, label: "全部", value: stats.total, icon: Users, tone: "text-foreground" },
                { key: "disabled" as const, label: "已封号", value: stats.disabled, icon: Lock, tone: stats.disabled ? "text-destructive" : "text-foreground" },
                { key: "expired" as const, label: "已到期", value: stats.expired, icon: CalendarDays, tone: stats.expired ? "text-warning" : "text-foreground" },
                { key: "never" as const, label: "永不过期", value: stats.never, icon: InfinityIcon, tone: "text-foreground" },
              ]
            ).map(item => {
              const Icon = item.icon
              const active = statusFilter === item.key
              return (
                <button
                  key={item.key}
                  type="button"
                  onClick={() => setStatusFilter(item.key)}
                  className={`inline-flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-xs transition-colors ${
                    active
                      ? "border-primary/40 bg-primary/10 text-foreground"
                      : "border-border/70 bg-card text-muted-foreground hover:border-border hover:text-foreground"
                  }`}
                >
                  <Icon className="h-3.5 w-3.5 opacity-75" />
                  <span>{item.label}</span>
                  <strong className={`font-semibold tabular-nums ${active ? "text-primary" : item.tone}`}>
                    {item.value}
                  </strong>
                </button>
              )
            })}
          </div>

          {/* Filter & Table / Mobile Cards */}
          <div className="overflow-hidden rounded-[18px] border border-border bg-card shadow-[var(--hg-shadow-card)]">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 px-3.5 sm:px-4 py-3">
              <div className="relative w-full sm:max-w-xs">
                <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-muted-foreground" />
                <Input
                  value={searchQuery}
                  onChange={e => setSearchQuery(e.target.value)}
                  placeholder="搜索用户名或 Emby ID..."
                  className="pl-8"
                />
              </div>
              <span className="text-xs text-muted-foreground tabular-nums">
                显示 {users.length} / {allUsers.length} 位用户
              </span>
            </div>

            {loading ? (
              <div className="h-44 animate-pulse bg-muted/30" />
            ) : users.length === 0 ? (
              <EmptyState title="未找到匹配的 Emby 用户" className="border-0" />
            ) : (
              <>
                {/* 移动端用户卡片列表 */}
                <div className="divide-y divide-border md:hidden">
                  {users.map(user => (
                    <div
                      key={user.emby_user_id}
                      className="space-y-2 px-3.5 py-3 text-xs active:bg-[var(--color-surface-hover)]"
                      onClick={() => openUserDetail(user)}
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="flex min-w-0 items-center gap-2.5">
                          <UserAvatar user={user} />
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5 font-medium text-foreground">
                              <span className="max-w-full truncate text-[13.5px]">{displayName(user)}</span>
                              {user.is_disabled ? (
                                <Badge variant="destructive">已封号</Badge>
                              ) : user.is_expired && !user.never_expires ? (
                                <Badge variant="warning">已到期</Badge>
                              ) : (
                                <span className="inline-flex items-center gap-1 text-[11px] text-muted-foreground">
                                  <span className="h-1.5 w-1.5 rounded-full bg-success" />
                                  正常
                                </span>
                              )}
                            </div>
                            <div className="mt-0.5 truncate font-mono text-[10.5px] text-muted-foreground">
                              {user.emby_user_id}
                            </div>
                          </div>
                        </div>
                        <div className="inline-flex shrink-0 items-center gap-1" onClick={e => e.stopPropagation()}>
                          <Button
                            size="icon-sm"
                            variant={user.is_disabled ? "outline" : "destructive"}
                            disabled={busy === `status:${user.emby_user_id}` || !isCurrentEmbyUser(user)}
                            title={user.is_disabled ? "解封" : "封号"}
                            onClick={() => toggleDisabled(user)}
                          >
                            {user.is_disabled ? <Unlock className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
                          </Button>
                          <Button
                            size="icon-sm"
                            variant="ghost"
                            className="text-destructive hover:text-destructive"
                            disabled={busy === `delete:${user.emby_user_id}`}
                            title="删除 Hexgate 本地记录"
                            onClick={() => deleteLocalUser(user)}
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </Button>
                        </div>
                      </div>
                      {(Boolean(user.groups?.length) || !isCurrentEmbyUser(user)) && (
                        <div className="flex flex-wrap items-center gap-1">
                          {!isCurrentEmbyUser(user) && <Badge variant="outline">历史记录</Badge>}
                          {user.groups?.map(g => (
                            <Badge key={g} variant="default">{g}</Badge>
                          ))}
                        </div>
                      )}
                      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
                        <span>到期：{user.never_expires ? "永不过期" : shortDateText(user.expires_at)}</span>
                        <span>IP 阈值：{user.ip_threshold || `默认 ${user.effective_ip_threshold || 2}`}</span>
                      </div>
                    </div>
                  ))}
                </div>

                {/* 桌面端用户表格 */}
                <div className="hidden overflow-x-auto md:block">
                  <table className="w-full text-left text-xs">
                    <thead>
                      <tr className="border-b border-border/70 bg-secondary/40 text-[11px] text-muted-foreground">
                        <th className="px-4 py-2 font-medium">用户</th>
                        <th className="whitespace-nowrap px-3 py-2 font-medium">到期时间</th>
                        <th className="whitespace-nowrap px-3 py-2 font-medium">IP 阈值</th>
                        <th className="whitespace-nowrap px-3 py-2 font-medium">状态</th>
                        <th className="whitespace-nowrap px-4 py-2 text-right font-medium">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {users.map(user => (
                        <tr
                          key={user.emby_user_id}
                          className="cursor-pointer transition-colors hover:bg-[var(--color-surface-hover)]"
                          onClick={() => openUserDetail(user)}
                        >
                          <td className="px-4 py-2.5">
                            <div className="flex items-center gap-2.5">
                              <UserAvatar user={user} />
                              <div className="min-w-0">
                                <div className="flex flex-wrap items-center gap-1.5 font-medium text-foreground">
                                  <span className="truncate">{displayName(user)}</span>
                                  {!isCurrentEmbyUser(user) && <Badge variant="outline">历史记录</Badge>}
                                  {user.groups?.map(g => (
                                    <Badge key={g} variant="default">{g}</Badge>
                                  ))}
                                </div>
                                <div className="max-w-[220px] truncate font-mono text-[10.5px] text-muted-foreground">{user.emby_user_id}</div>
                              </div>
                            </div>
                          </td>
                          <td className="whitespace-nowrap px-3 py-2.5 font-mono text-xs text-muted-foreground tabular-nums">
                            {user.never_expires ? "永不过期" : shortDateText(user.expires_at)}
                          </td>
                          <td className="whitespace-nowrap px-3 py-2.5 font-mono text-xs text-muted-foreground tabular-nums">
                            {user.ip_threshold || `默认 ${user.effective_ip_threshold || 2}`}
                          </td>
                          <td className="whitespace-nowrap px-3 py-2.5">
                            {user.is_disabled ? (
                              <Badge variant="destructive">已封号</Badge>
                            ) : user.is_expired && !user.never_expires ? (
                              <Badge variant="warning">已到期</Badge>
                            ) : (
                              <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                                <span className="h-1.5 w-1.5 rounded-full bg-success" />
                                正常
                              </span>
                            )}
                          </td>
                          <td className="whitespace-nowrap px-4 py-2.5 text-right" onClick={e => e.stopPropagation()}>
                            <div className="inline-flex items-center gap-1">
                              <Button
                                size="icon-sm"
                                variant={user.is_disabled ? "outline" : "destructive"}
                                disabled={busy === `status:${user.emby_user_id}` || !isCurrentEmbyUser(user)}
                                title={user.is_disabled ? "解封" : "封号"}
                                onClick={() => toggleDisabled(user)}
                              >
                                {user.is_disabled ? <Unlock className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />}
                              </Button>
                              <Button
                                size="icon-sm"
                                variant="ghost"
                                className="text-destructive hover:text-destructive"
                                disabled={busy === `delete:${user.emby_user_id}`}
                                title="删除 Hexgate 本地记录"
                                onClick={() => deleteLocalUser(user)}
                              >
                                <Trash2 className="h-3.5 w-3.5" />
                              </Button>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </>
            )}
          </div>
        </div>
      )}

      {tab === "groups" && (
        <div className="space-y-4">
          <div className="flex max-w-md gap-2">
            <Input
              value={newGroupName}
              onChange={e => setNewGroupName(e.target.value)}
              placeholder="输入新用户组名称..."
            />
            <Button
              onClick={() => {
                const name = newGroupName.trim()
                if (name) {
                  void groupRequest(
                    "group:create",
                    "/api/users/emby/groups",
                    { method: "POST", body: JSON.stringify({ name }) },
                    "用户组已创建"
                  ).then(() => setNewGroupName(""))
                }
              }}
            >
              <Plus className="h-3.5 w-3.5" />
              创建
            </Button>
          </div>

          {groups.length === 0 ? (
            <EmptyState title="暂无用户组" description="可按分组批量调整到期时间、IP 阈值或启停状态。" />
          ) : (
            <div className="grid gap-4 xl:grid-cols-2">
              {groups.map(group => {
                const members = allUsers.filter(u => group.members?.includes(u.emby_user_id))
                const available = allUsers.filter(u => !group.members?.includes(u.emby_user_id))
                return (
                  <section key={group.id} className="space-y-3 rounded-[18px] border border-border bg-card p-4 sm:p-5 shadow-[var(--hg-shadow-card)]">
                    <div className="flex items-center justify-between gap-2 border-b border-border pb-3">
                      <div className="min-w-0">
                        <h2 className="truncate text-sm font-semibold text-foreground">{group.name}</h2>
                        <p className="font-mono text-[11px] text-muted-foreground">{members.length} 名成员</p>
                      </div>
                      <Button
                        size="xs"
                        variant="destructive"
                        className="shrink-0"
                        onClick={() =>
                          groupRequest(`group:${group.id}`, `/api/users/emby/groups/${encodeURIComponent(group.id)}`, { method: "DELETE" }, "用户组已删除")
                        }
                      >
                        <Trash2 className="h-3.5 w-3.5" />
                        删除
                      </Button>
                    </div>

                    <div className="flex gap-2">
                      <Select value={groupMember[group.id] || ""} onValueChange={v => setGroupMember(p => ({ ...p, [group.id]: v }))}>
                        <SelectTrigger className="min-w-0 flex-1"><SelectValue placeholder="选择成员加入..." /></SelectTrigger>
                        <SelectContent>
                          {available.map(u => (
                            <SelectItem key={u.emby_user_id} value={u.emby_user_id}>{displayName(u)}</SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <Button
                        size="sm"
                        variant="secondary"
                        className="shrink-0"
                        onClick={() => {
                          const userID = groupMember[group.id]
                          if (userID) {
                            void groupRequest(
                              `group:${group.id}`,
                              `/api/users/emby/groups/${encodeURIComponent(group.id)}/members`,
                              { method: "POST", body: JSON.stringify({ user_id: userID }) },
                              "成员已添加"
                            ).then(() => {
                              setGroupMember(p => ({ ...p, [group.id]: "" }))
                            })
                          }
                        }}
                      >
                        添加
                      </Button>
                    </div>

                    <div className="flex flex-wrap gap-1.5">
                      {members.map(u => (
                        <button
                          key={u.emby_user_id}
                          type="button"
                          className="inline-flex items-center gap-1 rounded border border-border bg-background px-2 py-0.5 text-xs text-foreground hover:border-destructive/40 hover:text-destructive"
                          onClick={() =>
                            groupRequest(
                              `group:${group.id}`,
                              `/api/users/emby/groups/${encodeURIComponent(group.id)}/members/${encodeURIComponent(u.emby_user_id)}`,
                              { method: "DELETE" },
                              "成员已移除"
                            )
                          }
                        >
                          <span>{displayName(u)}</span>
                          <X className="h-3 w-3" />
                        </button>
                      ))}
                    </div>

                    <AdvancedSection title="批量管控操作" summary="封号 / 到期 / IP 阈值" contentClassName="space-y-2.5">
                      <div className="flex flex-wrap gap-1.5">
                        <Button size="xs" variant="destructive" onClick={() => groupRequest(`group:${group.id}`, `/api/users/emby/groups/${encodeURIComponent(group.id)}/disabled`, { method: "PUT", body: JSON.stringify({ disabled: true }) }, "成员已封号")}>批量封号</Button>
                        <Button size="xs" variant="outline" onClick={() => groupRequest(`group:${group.id}`, `/api/users/emby/groups/${encodeURIComponent(group.id)}/disabled`, { method: "PUT", body: JSON.stringify({ disabled: false }) }, "成员已解封")}>批量解封</Button>
                        <Button size="xs" variant="outline" onClick={() => applyGroup(group, "never")}>永不过期</Button>
                        <Button size="xs" variant="outline" onClick={() => applyGroup(group, "clear")}>清除到期</Button>
                      </div>
                      <div className="grid grid-cols-1 gap-2 md:grid-cols-3">
                        <div className="flex items-center gap-1.5">
                          <Input className="h-8 min-w-0 flex-1" type="number" value={groupDays[group.id] || ""} onChange={e => setGroupDays(p => ({ ...p, [group.id]: e.target.value }))} placeholder="加天数" />
                          <Button size="xs" variant="outline" className="h-8 shrink-0" onClick={() => applyGroup(group, "add")}>增加</Button>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <Input className="h-8 min-w-0 flex-1" type="date" value={groupDates[group.id] || ""} onChange={e => setGroupDates(p => ({ ...p, [group.id]: e.target.value }))} />
                          <Button size="xs" variant="outline" className="h-8 shrink-0" onClick={() => applyGroup(group, "date")}>设到期</Button>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <Input className="h-8 min-w-0 flex-1" type="number" value={groupIPs[group.id] || ""} onChange={e => setGroupIPs(p => ({ ...p, [group.id]: e.target.value }))} placeholder="IP 阈值" />
                          <Button size="xs" variant="outline" className="h-8 shrink-0" onClick={() => applyGroup(group, "ip")}>存 IP</Button>
                        </div>
                      </div>
                    </AdvancedSection>
                  </section>
                )
              })}
            </div>
          )}
        </div>
      )}

      {/* Right Slide-Over Inspector Drawer */}
      <SlidePanel
        open={Boolean(detailUser)}
        onClose={() => setDetailUser(null)}
        title={detailUser ? displayName(detailUser) : "用户详情"}
        description={detailUser?.emby_user_id}
        width="480px"
      >
        {detailUser && (
          <div className="space-y-5">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border pb-3">
              <div className="flex flex-wrap items-center gap-2">
                <Button size="xs" variant={detailTab === "overview" ? "default" : "ghost"} onClick={() => setDetailTab("overview")}>
                  概览与设置
                </Button>
                <Button size="xs" variant={detailTab === "playback" ? "default" : "ghost"} onClick={() => setDetailTab("playback")}>
                  播放记录
                </Button>
              </div>
              <Badge variant={detailUser.is_disabled ? "destructive" : detailUser.is_expired && !detailUser.never_expires ? "warning" : "success"}>
                {detailUser.is_disabled ? "已封号" : detailUser.is_expired && !detailUser.never_expires ? "已到期" : "正常"}
              </Badge>
            </div>

            {detailTab === "overview" ? (
              <div className="space-y-5">
                <div className="divide-y divide-border/70 rounded-xl border border-border bg-card">
                  <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 text-xs">
                    <span className="text-muted-foreground">Emby 启用状态</span>
                    <div className="flex flex-wrap items-center gap-2">
                      <Switch
                        checked={!detailUser.is_disabled}
                        disabled={busy === `status:${detailUser.emby_user_id}` || !isCurrentEmbyUser(detailUser)}
                        onCheckedChange={() => toggleDisabled(detailUser)}
                      />
                      <span className="text-foreground">{detailUser.is_disabled ? "已封禁" : "正常"}</span>
                    </div>
                  </div>
                  <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 text-xs">
                    <span className="text-muted-foreground">到期时间</span>
                    <span className="text-right font-mono text-foreground">{detailUser.never_expires ? "永不过期" : dateText(detailUser.expires_at)}</span>
                  </div>
                  <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 text-xs">
                    <span className="text-muted-foreground">IP 阈值</span>
                    <span className="text-right font-mono text-foreground">{detailUser.ip_threshold || `默认 ${detailUser.effective_ip_threshold || 2}`}</span>
                  </div>
                </div>

                {/* Expiry Editor */}
                <div className="space-y-2.5 rounded-xl border border-border bg-secondary/25 p-4">
                  <Label className="text-xs font-semibold">修改到期时间</Label>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      ref={detailExpiryInput}
                      type="date"
                      className="w-full sm:w-40"
                      value={detailExpiry}
                      disabled={detailNeverExpires}
                      onChange={e => setDetailExpiry(e.target.value)}
                    />
                    <Button
                      size="xs"
                      variant="outline"
                      className="hidden sm:inline-flex"
                      disabled={detailNeverExpires}
                      onClick={() => {
                        try {
                          detailExpiryInput.current?.showPicker?.()
                        } catch {
                          detailExpiryInput.current?.focus()
                        }
                      }}
                    >
                      <CalendarPlus className="h-3.5 w-3.5" />
                      选日期
                    </Button>
                    <label className="flex items-center gap-1.5 text-xs text-muted-foreground">
                      <Switch checked={detailNeverExpires} onCheckedChange={setDetailNeverExpires} />
                      永不过期
                    </label>
                  </div>
                  <div className="flex gap-2">
                    <Button size="xs" disabled={busy === `detail-expiry:${detailUser.emby_user_id}`} onClick={() => saveDetailExpiry()}>保存到期</Button>
                    <Button size="xs" variant="outline" disabled={busy === `detail-expiry:${detailUser.emby_user_id}`} onClick={() => saveDetailExpiry(true)}>清除</Button>
                  </div>
                </div>

                {/* IP Threshold Editor */}
                <div className="space-y-2 rounded-xl border border-border bg-secondary/25 p-4">
                  <Label htmlFor="detail-ip" className="text-xs font-semibold">并发 IP 阈值</Label>
                  <div className="flex flex-wrap items-center gap-2">
                    <Input
                      id="detail-ip"
                      type="number"
                      min={2}
                      value={detailIP}
                      onChange={e => setDetailIP(e.target.value)}
                      placeholder={`默认 ${detailUser.effective_ip_threshold || 2}`}
                    />
                    <Button size="sm" variant="outline" className="shrink-0" disabled={busy === `detail-ip:${detailUser.emby_user_id}`} onClick={saveDetailIP}>
                      保存
                    </Button>
                  </div>
                </div>

                {/* Groups Editor */}
                <div className="space-y-2 rounded-xl border border-border bg-secondary/25 p-4">
                  <Label className="text-xs font-semibold">所属用户组</Label>
                  <div className="flex flex-wrap gap-3">
                    {groups.map(g => (
                      <label key={g.id} className="flex items-center gap-1.5 text-xs text-foreground">
                        <input
                          type="checkbox"
                          checked={Boolean(detailGroups[g.id])}
                          onChange={e => setDetailGroups(cur => ({ ...cur, [g.id]: e.target.checked }))}
                        />
                        {g.name}
                      </label>
                    ))}
                    {!groups.length && <span className="text-xs text-muted-foreground">暂无用户组</span>}
                  </div>
                  {groups.length > 0 && (
                    <Button size="xs" variant="outline" disabled={busy === `detail-groups:${detailUser.emby_user_id}`} onClick={saveDetailGroups}>
                      保存分组
                    </Button>
                  )}
                </div>
              </div>
            ) : (
              <div className="space-y-2">
                {playbackLoading ? (
                  <div className="flex items-center justify-center py-10 text-xs text-muted-foreground">
                    <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                    加载播放记录...
                  </div>
                ) : playbackError ? (
                  <div className="py-8 text-center text-xs text-destructive">播放记录加载失败</div>
                ) : playback.length ? (
                  <div className="divide-y divide-border/70 rounded-xl border border-border bg-card">
                    {playback.map(rec => (
                      <div key={rec.id} className="space-y-1 p-3 text-xs">
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate font-medium text-foreground">{rec.media || "未知媒体"}</span>
                          <span className="shrink-0 font-mono text-[11px] text-muted-foreground">
                            {Math.round(rec.last_progress_percent || 0)}%
                          </span>
                        </div>
                        <div className="break-words text-[11px] text-muted-foreground">
                          {buildPlaybackClientInfo([rec.client, rec.device, rec.ip, rec.network, rec.location]) || "无客户端信息"}
                        </div>
                        <div className="font-mono text-[10.5px] text-muted-foreground">
                          {dateText(rec.started_at)} · {durationText(rec.duration_seconds)}
                        </div>
                      </div>
                    ))}
                  </div>
                ) : (
                  <EmptyState title="暂无播放记录" />
                )}
              </div>
            )}
          </div>
        )}
      </SlidePanel>

      <EmbyInvitesDialog
        open={invitesOpen}
        onClose={() => setInvitesOpen(false)}
        groups={groups}
      />
    </div>
  )
}
