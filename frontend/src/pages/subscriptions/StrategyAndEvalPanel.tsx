import { useEffect, useState } from "react"
import { Brain, ChevronDown, FlaskConical, Plus, Save, SlidersHorizontal, Trash2 } from "lucide-react"
import { apiFetch, cn } from "@/lib/utils"
import { getErrorMessage } from "@/lib/config"
import { useToast } from "@/lib/toast"
import { AdvancedSection } from "@/components/ui/advanced-section"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import {
  COUNTRY_PRESETS,
  GENRE_PRESETS,
  HDR_PRESETS,
  LANGUAGE_PRESETS,
  RESOLUTION_PRESETS,
  parseWaitHoursInput,
} from "./constants"
import { ChipToggleGroup } from "./SharedControls"
import type { CandidateEvalMatch, RuleSetView, SmartMemoryView } from "./types"

export type EvalPrefill = {
  title: string
  subtitle?: string
  source_kind?: string
  seq: number
}

type Props = {
  rules: RuleSetView[]
  memory: SmartMemoryView | null
  onMemoryLoaded: (mem: SmartMemoryView) => void
  onRulesChanged: () => Promise<void>
  evalPrefill?: EvalPrefill | null
}

type RuleDraft = {
  id: number
  is_default: boolean
  name: string
  priority: number
  kind: string
  countries: string[]
  extraCountries: string
  genres: number[]
  extraGenres: string
  resolutions: string[]
  hdrAllowed: string[]
  excludeDVP5: boolean
  freeOnly: boolean
  excludeHR: boolean
  upgradeEnabled: boolean
}

function buildRuleDraft(r: RuleSetView): RuleDraft {
  const presetCountrySet = new Set(COUNTRY_PRESETS.map(c => c.value))
  const presetGenreSet = new Set(GENRE_PRESETS.map(g => g.value))
  const allCountries = r.scope.origin_countries || []
  const allGenres = r.scope.genre_ids || []
  return {
    id: r.id,
    is_default: r.is_default,
    name: r.name,
    priority: r.priority || 20,
    kind: r.scope.kinds?.[0] || "",
    countries: allCountries.filter(c => presetCountrySet.has(c)),
    extraCountries: allCountries.filter(c => !presetCountrySet.has(c)).join(","),
    genres: allGenres.filter(g => presetGenreSet.has(g)),
    extraGenres: allGenres.filter(g => !presetGenreSet.has(g)).join(","),
    resolutions: r.spec.resolutions || [],
    hdrAllowed: r.spec.hdr_allowed || [],
    excludeDVP5: Boolean(r.spec.exclude_dv_p5 ?? true),
    freeOnly: Boolean(r.spec.free_only ?? false),
    excludeHR: Boolean(r.spec.exclude_hr ?? true),
    upgradeEnabled: Boolean(r.upgrade_enabled ?? true),
  }
}

function emptyNewRuleDraft(): RuleDraft {
  return {
    id: 0,
    is_default: false,
    name: "",
    priority: 20,
    kind: "",
    countries: [],
    extraCountries: "",
    genres: [],
    extraGenres: "",
    resolutions: ["2160p", "1080p"],
    hdrAllowed: ["HDR10", "DV", "SDR"],
    excludeDVP5: true,
    freeOnly: false,
    excludeHR: true,
    upgradeEnabled: true,
  }
}

export default function StrategyAndEvalPanel({
  rules,
  memory,
  onMemoryLoaded,
  onRulesChanged,
  evalPrefill,
}: Props) {
  const { toast } = useToast()

  // Accordion rule editing state
  const [expandedRuleId, setExpandedRuleId] = useState<number | "new" | null>(null)
  const [ruleDraft, setRuleDraft] = useState<RuleDraft>(emptyNewRuleDraft)
  const [ruleSaving, setRuleSaving] = useState(false)
  const [confirmDeleteId, setConfirmDeleteId] = useState<number>(0)

  // Smart Memory local draft
  const [memDraft, setMemDraft] = useState<SmartMemoryView | null>(memory)
  const [langInput, setLangInput] = useState("zh")
  const [memSaving, setMemSaving] = useState(false)

  // Matcher playground
  const [evalOpen, setEvalOpen] = useState(false)
  const [evalTitle, setEvalTitle] = useState("")
  const [evalSubtitle, setEvalSubtitle] = useState("")
  const [evalSourceKind, setEvalSourceKind] = useState("cloud_share")
  const [evalMatches, setEvalMatches] = useState<CandidateEvalMatch[] | null>(null)
  const [evalLoading, setEvalLoading] = useState(false)

  useEffect(() => {
    if (memory) {
      setMemDraft(memory)
      setLangInput((memory.watchable_languages || ["zh"]).join(","))
      return
    }
    void (async () => {
      try {
        const res = await apiFetch("/api/subscriptions/smart-memory")
        if (!res.ok) return
        const data = (await res.json()) as SmartMemoryView
        setMemDraft(data)
        setLangInput((data.watchable_languages || ["zh"]).join(","))
        onMemoryLoaded(data)
      } catch {
        // silent initial load failure; user can retry on save
      }
    })()
  }, [memory, onMemoryLoaded])

  const runEvaluation = async (title: string, subtitle: string, sourceKind: string) => {
    if (!title.trim()) return
    setEvalLoading(true)
    try {
      const res = await apiFetch("/api/subscriptions/candidates/evaluate", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          source_kind: sourceKind,
          provider: sourceKind === "torrent" ? "pt-demo" : "115",
          title: title.trim(),
          subtitle: subtitle.trim(),
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "匹配演练失败")
      setEvalMatches(Array.isArray(data.matches) ? data.matches : [])
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "匹配演练失败") })
    } finally {
      setEvalLoading(false)
    }
  }

  useEffect(() => {
    if (!evalPrefill || !evalPrefill.title) return
    const nextKind =
      evalPrefill.source_kind === "torrent" || evalPrefill.source_kind === "hexpool"
        ? evalPrefill.source_kind
        : "cloud_share"
    setEvalOpen(true)
    setEvalTitle(evalPrefill.title)
    setEvalSubtitle(evalPrefill.subtitle || "")
    setEvalSourceKind(nextKind)
    void runEvaluation(evalPrefill.title, evalPrefill.subtitle || "", nextKind)
  }, [evalPrefill])

  const toggleExpandRule = (rule: RuleSetView) => {
    setConfirmDeleteId(0)
    if (expandedRuleId === rule.id) {
      setExpandedRuleId(null)
      return
    }
    setExpandedRuleId(rule.id)
    setRuleDraft(buildRuleDraft(rule))
  }

  const openNewRule = () => {
    setConfirmDeleteId(0)
    setExpandedRuleId("new")
    setRuleDraft(emptyNewRuleDraft())
  }

  const saveRuleDraft = async () => {
    if (!ruleDraft.name.trim()) {
      toast({ variant: "error", text: "请填写规则组名称" })
      return
    }
    setRuleSaving(true)
    try {
      const extraC = ruleDraft.extraCountries.split(",").map(s => s.trim().toUpperCase()).filter(Boolean)
      const countries = Array.from(new Set([...ruleDraft.countries, ...extraC]))
      const extraG = ruleDraft.extraGenres
        .split(",")
        .map(s => Number(s.trim()))
        .filter(n => Number.isFinite(n) && n > 0)
      const genres = Array.from(new Set([...ruleDraft.genres, ...extraG]))

      const scope: RuleSetView["scope"] = {}
      if (ruleDraft.kind) scope.kinds = [ruleDraft.kind]
      if (countries.length > 0) scope.origin_countries = countries
      if (genres.length > 0) scope.genre_ids = genres

      const isEdit = ruleDraft.id > 0
      const url = isEdit ? `/api/subscription-rules/${ruleDraft.id}` : "/api/subscription-rules"
      const method = isEdit ? "PUT" : "POST"

      const res = await apiFetch(url, {
        method,
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: isEdit ? ruleDraft.id : undefined,
          name: ruleDraft.name.trim(),
          is_default: ruleDraft.is_default,
          priority: ruleDraft.priority,
          scope,
          spec: {
            resolutions: ruleDraft.resolutions,
            hdr_allowed: ruleDraft.hdrAllowed,
            exclude_dv_p5: ruleDraft.excludeDVP5,
            free_only: ruleDraft.freeOnly,
            exclude_hr: ruleDraft.excludeHR,
          },
          upgrade_enabled: ruleDraft.upgradeEnabled,
          upgrade_ladder: ["resolution", "source"],
        }),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存规则组失败")
      toast({ variant: "success", text: isEdit ? `已更新规则组「${ruleDraft.name.trim()}」` : `已新建规则组「${ruleDraft.name.trim()}」` })
      setExpandedRuleId(null)
      await onRulesChanged()
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "保存规则组失败") })
    } finally {
      setRuleSaving(false)
    }
  }

  const deleteRule = async (id: number) => {
    try {
      const res = await apiFetch(`/api/subscription-rules/${id}`, { method: "DELETE" })
      if (!res.ok) throw new Error("删除规则组失败")
      toast({ variant: "success", text: "规则组已删除" })
      setConfirmDeleteId(0)
      if (expandedRuleId === id) setExpandedRuleId(null)
      await onRulesChanged()
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "删除规则组失败") })
    }
  }

  const saveSmartMemory = async () => {
    if (!memDraft) return
    setMemSaving(true)
    try {
      const langs = langInput.split(",").map(s => s.trim()).filter(Boolean)
      const payload: SmartMemoryView = {
        ...memDraft,
        watchable_languages: langs.length > 0 ? langs : ["zh"],
      }
      const res = await apiFetch("/api/subscriptions/smart-memory", {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      })
      const data = await res.json()
      if (!res.ok) throw new Error(data.error || "保存失败")
      setMemDraft(data)
      onMemoryLoaded(data)
      toast({ variant: "success", text: `智能记忆已保存（修订 v${data.revision}）` })
    } catch (err: unknown) {
      toast({ variant: "error", text: getErrorMessage(err, "保存智能记忆失败") })
    } finally {
      setMemSaving(false)
    }
  }

  const memLangs = langInput.split(",").map(s => s.trim()).filter(Boolean)
  const toggleMemLang = (val: string) => {
    const next = memLangs.includes(val) ? memLangs.filter(x => x !== val) : [...memLangs, val]
    setLangInput(next.length > 0 ? next.join(",") : "zh")
  }

  const renderRuleForm = () => (
    <div className="mt-3 space-y-3 border-t border-border/70 pt-3 text-xs">
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="space-y-1">
          <Label className="text-xs">规则组名称</Label>
          <Input
            placeholder="如：日漫 1080p 专用"
            value={ruleDraft.name}
            onChange={e => setRuleDraft(prev => ({ ...prev, name: e.target.value }))}
          />
        </div>
        <div className="space-y-1">
          <Label className="text-xs">适用类型</Label>
          <select
            className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
            value={ruleDraft.kind}
            onChange={e => setRuleDraft(prev => ({ ...prev, kind: e.target.value }))}
          >
            <option value="">不限类型</option>
            <option value="tv">仅剧集 (tv)</option>
            <option value="movie">仅电影 (movie)</option>
          </select>
        </div>
      </div>

      <div className="space-y-1.5">
        <Label className="text-xs">国家 / 地区</Label>
        <ChipToggleGroup
          options={COUNTRY_PRESETS}
          selected={ruleDraft.countries}
          onToggle={c =>
            setRuleDraft(prev => ({
              ...prev,
              countries: prev.countries.includes(c) ? prev.countries.filter(x => x !== c) : [...prev.countries, c],
            }))
          }
        />
      </div>

      <div className="space-y-1.5">
        <Label className="text-xs">TMDB 题材</Label>
        <ChipToggleGroup
          options={GENRE_PRESETS}
          selected={ruleDraft.genres}
          onToggle={g =>
            setRuleDraft(prev => ({
              ...prev,
              genres: prev.genres.includes(g) ? prev.genres.filter(x => x !== g) : [...prev.genres, g],
            }))
          }
        />
      </div>

      <div className="space-y-1.5">
        <Label className="text-xs">允许分辨率</Label>
        <ChipToggleGroup
          options={RESOLUTION_PRESETS.map(v => ({ value: v, label: v }))}
          selected={ruleDraft.resolutions}
          onToggle={r =>
            setRuleDraft(prev => ({
              ...prev,
              resolutions: prev.resolutions.includes(r)
                ? prev.resolutions.filter(x => x !== r)
                : [...prev.resolutions, r],
            }))
          }
        />
      </div>

      <AdvancedSection
        title="高级筛选与 PT 约束"
        summary={`优先级 ${ruleDraft.priority}${ruleDraft.freeOnly ? " · 仅 Free" : ""}${ruleDraft.excludeHR ? " · 排 H&R" : ""}`}
      >
        <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-3">
            <div className="space-y-1">
              <Label className="text-xs">匹配优先级</Label>
              <Input
                type="number"
                value={ruleDraft.priority}
                onChange={e => setRuleDraft(prev => ({ ...prev, priority: Number(e.target.value) || 20 }))}
              />
            </div>
            <div className="space-y-1">
              <Label className="text-xs">附加地区代码</Label>
              <Input
                placeholder="如 FR,DE"
                value={ruleDraft.extraCountries}
                onChange={e => setRuleDraft(prev => ({ ...prev, extraCountries: e.target.value }))}
              />
            </div>
            <div className="space-y-1">
              <Label className="text-xs">附加题材 ID</Label>
              <Input
                placeholder="如 10765"
                value={ruleDraft.extraGenres}
                onChange={e => setRuleDraft(prev => ({ ...prev, extraGenres: e.target.value }))}
              />
            </div>
          </div>
          <div className="space-y-1.5">
            <Label className="text-xs">HDR 白名单</Label>
            <ChipToggleGroup
              options={HDR_PRESETS.map(v => ({ value: v, label: v }))}
              selected={ruleDraft.hdrAllowed}
              onToggle={h =>
                setRuleDraft(prev => ({
                  ...prev,
                  hdrAllowed: prev.hdrAllowed.includes(h)
                    ? prev.hdrAllowed.filter(x => x !== h)
                    : [...prev.hdrAllowed, h],
                }))
              }
            />
          </div>
          <div className="flex flex-wrap items-center gap-5 pt-0.5">
            <label className="flex items-center gap-1.5">
              <Switch checked={ruleDraft.excludeDVP5} onCheckedChange={v => setRuleDraft(prev => ({ ...prev, excludeDVP5: v }))} />
              <span>排除 DV P5</span>
            </label>
            <label className="flex items-center gap-1.5">
              <Switch checked={ruleDraft.freeOnly} onCheckedChange={v => setRuleDraft(prev => ({ ...prev, freeOnly: v }))} />
              <span>PT 仅 Free</span>
            </label>
            <label className="flex items-center gap-1.5">
              <Switch checked={ruleDraft.excludeHR} onCheckedChange={v => setRuleDraft(prev => ({ ...prev, excludeHR: v }))} />
              <span>排除 H&amp;R</span>
            </label>
          </div>
        </div>
      </AdvancedSection>

      <div className="flex justify-end gap-2 pt-1">
        <Button type="button" size="xs" variant="outline" onClick={() => setExpandedRuleId(null)}>
          取消
        </Button>
        <Button type="button" size="xs" onClick={() => void saveRuleDraft()} disabled={ruleSaving}>
          <Save className="h-3.5 w-3.5" />
          {ruleSaving ? "保存中..." : "保存规则组"}
        </Button>
      </div>
    </div>
  )

  return (
    <div className="grid gap-4 lg:grid-cols-12">
      {/* Left: Accordion Rule Sets */}
      <Card className="lg:col-span-7">
        <CardHeader className="pb-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <CardTitle className="flex items-center gap-1.5 text-sm font-semibold">
                <SlidersHorizontal className="h-4 w-4 text-primary" />
                适用范围规则组（{rules.length}）
              </CardTitle>
              <CardDescription className="text-xs">
                点击任意规则组即可原地展开编辑，支持标签点选国家与 TMDB 题材
              </CardDescription>
            </div>
            <Button size="xs" onClick={openNewRule}>
              <Plus className="h-3.5 w-3.5" />
              新建规则组
            </Button>
          </div>
        </CardHeader>
        <CardContent className="space-y-2.5 text-xs">
          {expandedRuleId === "new" && (
            <div className="rounded-xl border border-primary/50 bg-primary/[0.04] p-3">
              <div className="font-semibold text-foreground">新建规则组</div>
              {renderRuleForm()}
            </div>
          )}

          {rules.map(r => {
            const isOpen = expandedRuleId === r.id
            const genreLabels = (r.scope.genre_ids || []).map(id => {
              const found = GENRE_PRESETS.find(g => g.value === id)
              return found ? found.label : `#${id}`
            })
            return (
              <div
                key={r.id}
                className={cn(
                  "rounded-xl border p-3 transition-colors",
                  isOpen ? "border-primary/50 bg-primary/[0.03]" : "border-border bg-card/60"
                )}
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <button
                    type="button"
                    onClick={() => toggleExpandRule(r)}
                    className="min-w-0 flex-1 text-left cursor-pointer"
                  >
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="font-semibold text-foreground break-words">{r.name}</span>
                      {r.is_default && <Badge variant="teal" className="text-[10px]">默认兜底</Badge>}
                      <Badge variant="outline" className="text-[10px]">优先级 {r.priority}</Badge>
                    </div>
                    {!isOpen && (
                      <div className="mt-1 text-[11px] text-muted-foreground">
                        {r.scope.kinds?.join("/") || "不限类型"} · {r.scope.origin_countries?.join("/") || "不限地区"} ·{" "}
                        {genreLabels.join("/") || "不限题材"} · {r.spec.resolutions?.join("/") || "不限分辨率"}
                      </div>
                    )}
                  </button>

                  <div className="ml-auto flex items-center gap-1 shrink-0">
                    {!r.is_default && (
                      confirmDeleteId === r.id ? (
                        <div className="flex items-center gap-1">
                          <Button size="xs" variant="destructive" onClick={() => void deleteRule(r.id)}>
                            确认删除
                          </Button>
                          <Button size="xs" variant="ghost" onClick={() => setConfirmDeleteId(0)}>
                            取消
                          </Button>
                        </div>
                      ) : (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          className="h-7 w-7 text-rose-500"
                          title="删除规则组"
                          onClick={() => setConfirmDeleteId(r.id)}
                        >
                          <Trash2 className="h-3.5 w-3.5" />
                        </Button>
                      )
                    )}
                    <Button variant="ghost" size="xs" onClick={() => toggleExpandRule(r)}>
                      {isOpen ? "收起" : "编辑"}
                      <ChevronDown className={cn("h-3.5 w-3.5 transition-transform", isOpen && "rotate-180")} />
                    </Button>
                  </div>
                </div>
                {isOpen && renderRuleForm()}
              </div>
            )
          })}
        </CardContent>
      </Card>

      {/* Right: Smart Memory & Matcher Playground */}
      <div className="space-y-4 lg:col-span-5">
        <Card>
          <CardHeader className="pb-3">
            <CardTitle className="flex items-center gap-1.5 text-sm font-semibold">
              <Brain className="h-4 w-4 text-primary" />
              智能选择全局记忆 {memDraft ? `(v${memDraft.revision})` : ""}
            </CardTitle>
            <CardDescription className="text-xs">
              防生肉语言、默认画质目标与新剧/新片等待预算
            </CardDescription>
          </CardHeader>
          <CardContent className="space-y-3 text-xs">
            {!memDraft ? (
              <div className="py-4 text-center text-muted-foreground">正在读取智能记忆...</div>
            ) : (
              <>
                <div className="space-y-1.5">
                  <Label className="text-xs">看得懂的语言（防生肉判定）</Label>
                  <ChipToggleGroup
                    options={LANGUAGE_PRESETS}
                    selected={memLangs}
                    onToggle={toggleMemLang}
                  />
                </div>
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="space-y-1">
                    <Label className="text-xs">默认目标分辨率</Label>
                    <select
                      className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                      value={memDraft.defaults.target_resolution}
                      onChange={e =>
                        setMemDraft({ ...memDraft, defaults: { ...memDraft.defaults, target_resolution: e.target.value } })
                      }
                    >
                      <option value="2160p">2160p (4K)</option>
                      <option value="1080p">1080p</option>
                    </select>
                  </div>
                  <div className="space-y-1">
                    <Label className="text-xs">默认目标片源</Label>
                    <select
                      className="h-9 w-full rounded-xl border border-input bg-background px-2.5 text-xs"
                      value={memDraft.defaults.target_source}
                      onChange={e =>
                        setMemDraft({ ...memDraft, defaults: { ...memDraft.defaults, target_source: e.target.value } })
                      }
                    >
                      <option value="web-dl">WEB-DL</option>
                      <option value="blu-ray">Blu-Ray</option>
                      <option value="remux">REMUX</option>
                    </select>
                  </div>
                </div>
                <div className="flex flex-wrap items-center gap-5 pt-0.5">
                  <label className="flex items-center gap-2">
                    <Switch
                      checked={memDraft.defaults.exclude_dv_p5}
                      onCheckedChange={v =>
                        setMemDraft({ ...memDraft, defaults: { ...memDraft.defaults, exclude_dv_p5: v } })
                      }
                    />
                    <span>排除 DV P5</span>
                  </label>
                  <label className="flex items-center gap-2">
                    <Switch
                      checked={memDraft.defaults.allow_upgrade}
                      onCheckedChange={v =>
                        setMemDraft({ ...memDraft, defaults: { ...memDraft.defaults, allow_upgrade: v } })
                      }
                    />
                    <span>默认允许洗版</span>
                  </label>
                </div>
                <AdvancedSection
                  title="语言代码与等待预算"
                  summary={`剧集 ${memDraft.defaults.episode_wait_hours}h · 电影 ${memDraft.defaults.movie_wait_hours}h`}
                >
                  <div className="space-y-3">
                    <div className="space-y-1">
                      <Label className="text-xs">自定义语言代码（BCP-47）</Label>
                      <Input
                        className="h-8 text-xs"
                        value={langInput}
                        onChange={e => setLangInput(e.target.value)}
                        placeholder="逗号分隔，如 zh,en"
                      />
                    </div>
                    <div className="grid gap-3 sm:grid-cols-2">
                      <div className="space-y-1">
                        <Label className="text-xs">剧集等待预算（小时）</Label>
                        <Input
                          type="number"
                          min={0}
                          value={memDraft.defaults.episode_wait_hours}
                          onChange={e =>
                            setMemDraft({
                              ...memDraft,
                              defaults: { ...memDraft.defaults, episode_wait_hours: parseWaitHoursInput(e.target.value) },
                            })
                          }
                        />
                      </div>
                      <div className="space-y-1">
                        <Label className="text-xs">电影等待预算（小时）</Label>
                        <Input
                          type="number"
                          min={0}
                          value={memDraft.defaults.movie_wait_hours}
                          onChange={e =>
                            setMemDraft({
                              ...memDraft,
                              defaults: { ...memDraft.defaults, movie_wait_hours: parseWaitHoursInput(e.target.value) },
                            })
                          }
                        />
                      </div>
                    </div>
                  </div>
                </AdvancedSection>
                <div className="flex justify-end pt-1">
                  <Button size="xs" onClick={() => void saveSmartMemory()} disabled={memSaving}>
                    <Save className="h-3.5 w-3.5" />
                    {memSaving ? "保存中..." : "保存智能记忆"}
                  </Button>
                </div>
              </>
            )}
          </CardContent>
        </Card>

        <Card>
          <button
            type="button"
            onClick={() => setEvalOpen(v => !v)}
            className="flex w-full items-center justify-between px-4 py-3 text-left cursor-pointer"
          >
            <div className="flex items-center gap-2 min-w-0">
              <FlaskConical className="h-4 w-4 text-primary shrink-0" />
              <div className="min-w-0">
                <div className="text-sm font-semibold text-foreground">匹配内核在线演练</div>
                <div className="text-[11px] text-muted-foreground">测试任意资源标题的解析、HDR 与命中判定</div>
              </div>
            </div>
            <ChevronDown className={cn("h-4 w-4 text-muted-foreground transition-transform shrink-0", evalOpen && "rotate-180")} />
          </button>
          {evalOpen && (
            <CardContent className="space-y-2.5 border-t border-border/70 pt-3 text-xs">
              <div className="flex flex-col gap-2 sm:flex-row">
                <select
                  className="h-9 w-full sm:w-auto shrink-0 rounded-xl border border-input bg-background px-2.5 text-xs"
                  value={evalSourceKind}
                  onChange={e => setEvalSourceKind(e.target.value)}
                >
                  <option value="cloud_share">网盘分享</option>
                  <option value="hexpool">HexPool 秒传</option>
                  <option value="torrent">PT 种子</option>
                </select>
                <Input
                  className="min-w-0 flex-1"
                  placeholder="主标题，如 Dune.Part.Two.2024.2160p.WEB-DL.DV.HEVC"
                  value={evalTitle}
                  onChange={e => setEvalTitle(e.target.value)}
                />
              </div>
              <Input
                placeholder="副标题（可选），如 沙丘2 官方中英双字"
                value={evalSubtitle}
                onChange={e => setEvalSubtitle(e.target.value)}
              />
              <Button
                size="xs"
                onClick={() => void runEvaluation(evalTitle, evalSubtitle, evalSourceKind)}
                disabled={evalLoading || !evalTitle.trim()}
              >
                {evalLoading ? "演练中..." : "执行匹配评估"}
              </Button>

              {evalMatches !== null && (
                <div className="space-y-2 border-t border-border pt-2.5">
                  {evalMatches.length === 0 ? (
                    <p className="text-muted-foreground">未命中任何当前活跃订阅（已按保守策略拦截或无对应订阅）。</p>
                  ) : (
                    evalMatches.map(m => (
                      <div key={m.subscription_id} className="space-y-1 rounded-xl border border-border bg-background/70 p-2.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="min-w-0 break-words font-medium text-foreground">命中：《{m.media_title}》</span>
                          <Badge variant="outline" className="shrink-0 text-[10px]">
                            {m.identity.matched_by} · 覆盖率 {Math.round((m.identity.coverage || 0) * 100)}%
                          </Badge>
                        </div>
                        <p className="text-[11px] text-muted-foreground">
                          解析：{m.parsed.resolution || "-"} / {m.parsed.source_tier || "-"} / {m.parsed.video_codec || "-"} / HDR:
                          {m.parsed.hdr_formats?.join("+") || "SDR"} / 字幕:{m.parsed.subtitle_languages?.join(",") || "无"}
                        </p>
                        <p className="text-[11px]">
                          {m.verdict
                            ? m.verdict.accepted
                              ? `规则组通过（总分 ${m.verdict.score.toFixed(1)}）`
                              : `规则组拒绝：${m.verdict.reject_reason}`
                            : `智能模式：${m.smart_eligible ? "品质合格" : `拒绝(${m.smart_reason})`} · ${m.watchable ? "满足看得懂语言" : "外语生肉(将等字幕)"}`}
                        </p>
                      </div>
                    ))
                  )}
                </div>
              )}
            </CardContent>
          )}
        </Card>
      </div>
    </div>
  )
}
