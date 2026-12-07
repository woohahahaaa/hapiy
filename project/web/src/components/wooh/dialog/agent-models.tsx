import { useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { AppIcon } from '@/components/wooh/AppIcon'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { JsonTokens, YamlTokens } from '@/components/wooh/JsonHighlight'
import { Textarea } from '@/components/ui/textarea'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogScrollBody,
  DialogTitle,
} from '@/components/wooh/dialog'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { toast } from '@/components/ui/toast'
import { i18n } from '@/i18n/i18n'
import { dashboardApi } from '@/lib/dashboard-api'
import type {
  AgentConfigFile,
  AgentModelConfigSources,
  AgentModelEntry,
  AgentModelProvider,
  AgentModelSummary,
  AgentProtocol,
  AgentRecommendation,
  ManagedGroupView,
  ManagedProviderView,
} from '@/lib/dashboard-api'
import { AgentModelInfoMatchDialog } from '@/components/wooh/dialog/agent-model-info-match'
import { ManagedProviderDialog } from '@/components/wooh/dialog/agent-managed-dialog'
import { ConfirmDeleteDialog } from '@/pages/AgentConfigPage'
import { modelInfoChangesFor } from '@/lib/agent-model-info'
import { configFormatForPath, stringifyConfigValue, type AgentConfigFormat } from '@/lib/agent-config-format'
import { collectManagedBlockNames } from '@/lib/managed-block-names'
import { loadModelsDevModels, resolveModelsDevReference } from '@/lib/models-dev'
import { diffLines, type Change } from 'diff'

type DiffStatus = 'ok' | 'missing' | 'mismatch'

interface DiffMarker {
  readonly path: string
  readonly status: DiffStatus
  readonly recommended: unknown
  readonly actual: unknown
}

interface AgentModelsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  record: AgentConfigFile | null
  fetchModels: (id: string) => Promise<AgentModelSummary>
}

export function AgentModelsDialog({
  open,
  onOpenChange,
  record,
  fetchModels,
}: AgentModelsDialogProps) {
  const { t } = useTranslation('agentConfig')
  // 右侧片段面板的格式跟着接管规则的文件后缀走：.yml/.yaml（dsh 的
  // cordis.patch.yml 等）显示 YAML，其余显示 JSON。YAML 接管文件的结构编辑
  // （改名/删除/片段手改）目前只有 JSON 实现，YAML 侧由服务端托管同步负责
  // 写回；界面上这些入口对 YAML 只读，避免把重建出来的 JSON 覆盖回 YAML 文件。
  const format: AgentConfigFormat = configFormatForPath(record?.path)
  const yamlFile = format === 'yaml'
  const [summary, setSummary] = useState<AgentModelSummary | null>(null)
  const [loading, setLoading] = useState(false)
const [error, setError] = useState<string | null>(null)
  const [selectedProviderId, setSelectedProviderId] = useState<string | null>(null)
  const [selectedModelId, setSelectedModelId] = useState<string | null>(null)
  const [applying, setApplying] = useState(false)
  const [syncingFromInfo, setSyncingFromInfo] = useState(false)
  // liveContent is the working copy the user is editing / staging
  // changes against. null means "no staged changes — render the actual
  // content pulled from summary". After the user clicks any "使用推荐值"
  // (row or header), bulk-apply, or directly edits the JSON, we set it.
  const [liveContent, setLiveContent] = useState<string | null>(null)
  const [confirmingCancel, setConfirmingCancel] = useState(false)
  const [saving, setSaving] = useState(false)

  // rawContent is the true file content fetched alongside the summary so
  // local provider/model rename/delete mutations operate on the real
  // document shape (opencode's "provider" or openclaw's
  // "models.providers"), not a re-synthesized {provider} root.
  const [rawContent, setRawContent] = useState<string | null>(null)
  // templateTally: after "使用推荐模板", per-provider and per-model
  // change counts for the green "N 处修改" preview labels.
  const [templateTally, setTemplateTally] = useState<
    Readonly<Map<string, { count: number; models: Readonly<Record<string, number>> }>>
  >(new Map())
  const [templateApplied, setTemplateApplied] = useState(0)
  const [confirmingTemplate, setConfirmingTemplate] = useState(false)
  const [renamingModel, setRenamingModel] = useState<{ providerId: string; modelId: string } | null>(null)
  const [confirmingDeleteModel, setConfirmingDeleteModel] = useState<{ providerId: string; modelId: string } | null>(null)

  // Managed (托管) providers bound to this file + their selection state.
  const [managed, setManaged] = useState<readonly ManagedProviderView[]>([])
  // 托管列表与模型列表分开加载：托管侧要读托管行 + 生成块，后端可能因为
  // models.dev 变慢，不能让它把整个弹窗卡在「加载中」。
  const [managedLoading, setManagedLoading] = useState(false)
  const [managedError, setManagedError] = useState<string | null>(null)
  // selectedManaged: { mid, endpoint } when viewing a managed group's
  // generated block (read-only), null otherwise.
  const [selectedManaged, setSelectedManaged] = useState<{ mid: string; endpoint: string } | null>(null)
  const [selectedManagedModelId, setSelectedManagedModelId] = useState<string | null>(null)
  const [expandedManaged, setExpandedManaged] = useState<Set<string>>(new Set())
  // managedActionsRow: 点击托管供应商父级后，该行右侧动作按钮保持常显
  // （模拟 hover），直到点击该行以外任何地方才消失。
  const [managedActionsRow, setManagedActionsRow] = useState<string | null>(null)
  const [renamingProvider, setRenamingProvider] = useState<string | null>(null)
  const [confirmingDeleteProvider, setConfirmingDeleteProvider] = useState<string | null>(null)
  const [confirmingDeleteManaged, setConfirmingDeleteManaged] = useState<ManagedProviderView | null>(null)
  // Top-level panel: 非托管供应商 / 托管供应商。
  const [activePanel, setActivePanel] = useState<'normal' | 'managed'>('normal')
  const [confirmSyncManaged, setConfirmSyncManaged] = useState(false)
  // 保存/同步成功后的按钮状态：弹窗保持打开，按钮显示「保存成功/同步成功」，
  // 有新修改、切换 tab 或重新打开弹窗时恢复。
  const [savedOk, setSavedOk] = useState(false)
  const [syncOk, setSyncOk] = useState(false)
  const [managedDialogOpen, setManagedDialogOpen] = useState(false)
  const [managedEditing, setManagedEditing] = useState<ManagedProviderView | null>(null)
  const [syncingAllManaged, setSyncingAllManaged] = useState(false)
  // 预览差异：点「预览差异」进入；显示"全部套用推荐模板 + 参考供应商4基础
  // 字段"后的内容与当前内容的差异。切换供应商/模型保持；编辑则取消。
  const [diffPreviewing, setDiffPreviewing] = useState(false)
  // 预览差异得到的「新版全文」：点底部「应用差异」直接保存它。
  const [diffApplyContent, setDiffApplyContent] = useState<string | null>(null)
  const [diffBefore, setDiffBefore] = useState<string | null>(null)
  const [diffAfter, setDiffAfter] = useState<string | null>(null)
  const [diffLoading, setDiffLoading] = useState(false)
  // 预览差异中"未设置或已失效参考厂商"的模型：{ provider, models } 列表，
  // 供右侧 diff 顶部灰色备注。文案取表格列头「从 models.dev 同步模型配置」。
  const [diffUnsetModels, setDiffUnsetModels] = useState<readonly { provider: string; model: string; stale: boolean }[]>([])
  // diff 中点击某一行动作后退出预览，把 JsonEditor 定位到该行（0-based）。
  const [diffJumpLine, setDiffJumpLine] = useState<number | null>(null)

  // 托管列表异步后到：用户在加载途中切到托管页签时，数据到达后自动选中
  // 第一组，别让中间/右侧停在「未选择」。每次加载只抢一次，用户手动折叠
  // 清空选择后不再抢回。
  const managedAutoSelectedRef = useRef(false)
  const reloadSeq = useRef(0)
  const reload = () => {
    if (!record) return
    // 记录序号：切记录后旧请求回落不能覆盖新记录的状态（托管侧可能很慢）。
    const seq = ++reloadSeq.current
    const stale = () => seq !== reloadSeq.current
    managedAutoSelectedRef.current = false
    setLoading(true)
    setManagedLoading(true)
    setError(null)
    setManagedError(null)
    fetchModels(record.id)
      .then((res) => {
        if (!stale()) setSummary(res)
      })
      .catch((err) => {
        if (!stale()) setError(err instanceof Error ? err.message : t('errors.loadFailed'))
      })
      .finally(() => {
        if (!stale()) setLoading(false)
      })
    dashboardApi
      .listManagedProviders(record.id)
      .then((res) => {
        if (!stale()) setManaged(res)
      })
      .catch((err) => {
        if (!stale()) setManagedError(err instanceof Error ? err.message : t('errors.loadFailed'))
      })
      .finally(() => {
        if (!stale()) setManagedLoading(false)
      })
    dashboardApi
      .getAgentConfigFileContent(record.id)
      .then((raw) => {
        if (!stale()) setRawContent(raw)
      })
      .catch(() => {
        if (!stale()) setRawContent(null)
      })
  }

  useEffect(() => {
    if (!open || !record) return
    setSummary(null)
    setError(null)
    setSelectedProviderId(null)
    setSelectedModelId(null)
    setSelectedManaged(null)
    setManaged([])
    setManagedError(null)
    setManagedLoading(false)
    setExpandedManaged(new Set())
    setRawContent(null)
    setTemplateTally(new Map()); setTemplateApplied(0)
    setLiveContent(null)
    setConfirmingCancel(false)
    setSavedOk(false)
    setSyncOk(false)
    // 预览差异是进入弹窗后手动点击才激活的临时状态；换记录/重开弹窗必须
    // 复位，否则上一次的「预览差异」会被默认带上（按钮误显示选中 + 残留 diff）。
    setDiffPreviewing(false)
    setDiffBefore(null)
    setDiffAfter(null)
    setDiffUnsetModels([])
    setDiffLoading(false)
    setDiffJumpLine(null)
    reload()
  }, [open, record]) // eslint-disable-line react-hooks/exhaustive-deps

  // workingProviders: the provider list currently shown. Reflects staged
  // deletes/renames in liveContent when present; otherwise the summary.
  const workingProviders = useMemo<readonly AgentModelProvider[]>(() => {
    if (liveContent === null) return summary?.providers ?? []
    const parsed = parseWorkingProviderList(liveContent, summary)
    return parsed ?? summary?.providers ?? []
  }, [liveContent, summary])

  // 托管供应商识别：配置文件里的 provider 块名与托管模板生成的块名
  // （根名，或根名+后缀）相同 → 该块归托管，不再显示在普通供应商列表。
  // 隐藏分组的块、以及根名形态的历史残块（改名/回滚/删行重建留下的旧
  // 名字）也算托管——后端下一次同步会把残块删掉，在那之前不能让界面先
  // 把它们当成普通供应商。
  const managedBlockNames = useMemo(
    () => collectManagedBlockNames(managed, workingProviders.map((p) => p.provider_id)),
    [managed, workingProviders],
  )

  // 普通供应商 = 名字不命中任何托管块名。
  const normalProviders = useMemo(
    () => workingProviders.filter((p) => !managedBlockNames.has(p.provider_id)),
    [workingProviders, managedBlockNames],
  )

  // 平铺模型结构（WorkBuddy 等）：接管规则的 provider 路径留空——文件里没有
  // 供应商层。这种文件只管理「模型列表」：左栏（供应商 / 托管）整体不渲染，
  // 模型直接列在中栏、右侧单模型片段。
  const flatFile = summary?.flat === true

  // workingFlatModels: 平铺结构当前展示的模型列表。有暂存修改时以 liveContent
  // 工作副本为准（改名 / 删除 / 编辑先落在这里），否则用后端返回的 summary。
  const workingFlatModels = useMemo<readonly AgentModelEntry[]>(() => {
    if (!flatFile) return []
    if (liveContent === null) return summary?.models ?? []
    const parsed = flatModelsFromContent(liveContent, summary?.json_paths.model ?? '')
    return parsed ?? summary?.models ?? []
  }, [flatFile, liveContent, summary])

  // Re-select the first provider/model whenever the working provider set
  // changes (deletions/renames staged in liveContent reflect here). The
  // Managed selection is entirely separate and never auto-selected; while the
  // managed panel is showing we must not pull a normal provider back into
  // the right pane either (its data may still be loading).
  useEffect(() => {
    if (selectedManaged) return
    if (activePanel === 'managed') return
    if (flatFile) {
      // 平铺结构：没有供应商可选，只维持模型选中。
      if (selectedModelId && workingFlatModels.some((m) => m.id === selectedModelId)) return
      if (selectedProviderId !== null) setSelectedProviderId(null)
      setSelectedModelId(workingFlatModels[0]?.id ?? null)
      return
    }
    const working = normalProviders
    if (
      selectedProviderId &&
      working.some((p) => p.provider_id === selectedProviderId)
    ) {
      const provider = working.find((p) => p.provider_id === selectedProviderId)!
      if (selectedModelId && provider.models.some((m) => m.id === selectedModelId)) return
      setSelectedModelId(provider.models[0]?.id ?? null)
      return
    }
    const first = working[0]
    setSelectedProviderId(first?.provider_id ?? null)
    setSelectedModelId(first?.models[0]?.id ?? null)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [flatFile, workingFlatModels, normalProviders, selectedProviderId, selectedModelId, selectedManaged, activePanel])

  // The managed view backing the current selection: { view, group }.
  const selectedManagedGroup = useMemo<{ view: ManagedProviderView; group: ManagedGroupView } | null>(() => {
    if (!selectedManaged) return null
    const view = managed.find((m) => m.id === selectedManaged.mid) ?? null
    if (!view) return null
    const group = view.groups.find((g) => g.endpoint === selectedManaged.endpoint) ?? view.groups[0]
    if (!group) return null
    return { view, group }
  }, [selectedManaged, managed])

  const selectedProvider = useMemo<AgentModelProvider | null>(() => {
    if (!summary) return null
    return workingProviders.find((p) => p.provider_id === selectedProviderId) ?? null
  }, [workingProviders, selectedProviderId, summary])

  const selectedModel = useMemo(() => {
    if (!selectedProvider) return null
    if (!selectedModelId) return null
    return selectedProvider.models.find((m) => m.id === selectedModelId) ?? null
  }, [selectedProvider, selectedModelId])

  // 平铺结构选中的模型（供应商模式下恒为 null）。
  const selectedFlatModel = useMemo(
    () => (flatFile ? workingFlatModels.find((m) => m.id === selectedModelId) ?? null : null),
    [flatFile, workingFlatModels, selectedModelId],
  )

  const providerRecs = useMemo(
    () => (summary?.recommendations ?? []).filter((r) => r.scope === 'provider'),
    [summary],
  )
  const modelRecs = useMemo(
    () => (summary?.recommendations ?? []).filter((r) => r.scope === 'model'),
    [summary],
  )

  // Provider-level effective recommendations = common + protocols whose
  // conditions match the selected provider's actual config fields.
  const effectiveProviderRecs = useMemo(() => {
    const base = providerRecs
    if (!selectedProvider || !summary) return base
    const matched = (summary.protocols ?? []).filter((p) =>
      protocolMatchesConditions(selectedProvider.other_fields, p),
    )
    const extra: AgentRecommendation[] = []
    for (const p of matched) {
      for (const r of p.recommendations) {
        if (r.scope === 'provider') extra.push(r)
      }
    }
    return [...base, ...extra]
  }, [providerRecs, selectedProvider, summary])

  const effectiveModelRecs = useMemo(() => {
    const base = modelRecs
    if (!selectedProvider || !summary) return base
    const matched = (summary.protocols ?? []).filter((p) =>
      protocolMatchesConditions(selectedProvider.other_fields, p),
    )
    const extra: AgentRecommendation[] = []
    for (const p of matched) {
      for (const r of p.recommendations) {
        if (r.scope === 'model') extra.push(r)
      }
    }
    return [...base, ...extra]
  }, [modelRecs, selectedProvider, summary])

  // providerConflictCounts: 每个普通供应商与推荐模板不一致的字段数
  // （供应商级 + 模型级之和），列表行内展示。
  const providerConflictCounts = useMemo(() => {
    const map = new Map<string, number>()
    const recsOf = (p: AgentModelProvider) => {
      const matched = (summary?.protocols ?? []).filter((pp) =>
        protocolMatchesConditions(p.other_fields, pp),
      )
      const extra: AgentRecommendation[] = []
      for (const pp of matched) {
        for (const r of pp.recommendations) extra.push(r)
      }
      return [...providerRecs, ...modelRecs, ...extra]
    }
for (const p of summary?.providers ?? []) {
      const recs = recsOf(p)
      const pRecs = recs.filter((r) => r.scope === 'provider')
      const mRecs = recs.filter((r) => r.scope === 'model')
      const conflicts = (markers: readonly DiffMarker[]) =>
        markers.filter((d) => d.status !== 'ok').length
      let n = conflicts(computeDiff(p.other_fields ?? {}, pRecs))
      for (const m of p.models) {
        n += conflicts(computeDiff(m.config ?? {}, mRecs))
      }
      map.set(p.provider_id, n)
    }
    return map
  }, [summary, providerRecs, modelRecs])

  // activeProviderValue / activeModelValue are what the JSON view shows
  // right now. They are the actual file content until the user clicks
  // "使用推荐值" (row or header) or edits the JSON, at which point we
  // hand them a working copy stored in liveContent.
  const activeProviderValue = useMemo(() => {
    if (flatFile) return undefined
    if (liveContent === null) return selectedProvider?.other_fields
    const extracted = extractFromLiveContent(
      liveContent,
      summary?.providers,
      selectedProviderId,
      selectedModelId,
      'provider',
    )
    return extracted ?? selectedProvider?.other_fields
  }, [flatFile, liveContent, selectedProvider, selectedProviderId, selectedModelId, summary])
  const activeModelValue = useMemo(() => {
    if (flatFile) return selectedFlatModel?.config
    if (liveContent === null) return selectedModel?.config
    const extracted = extractFromLiveContent(
      liveContent,
      summary?.providers,
      selectedProviderId,
      selectedModelId,
      'model',
    )
    return extracted ?? selectedModel?.config
  }, [flatFile, selectedFlatModel, liveContent, selectedModel, selectedProviderId, selectedModelId, summary])

  // activeValueForModel reads the active value for the given model id — used
  // to render the merged provider + all models preview on the right side.
  function activeValueForModel(mid: string): unknown {
    if (!selectedProvider) return {}
    const m = selectedProvider.models.find((x) => x.id === mid)
    if (liveContent === null) return m?.config
    const extracted = extractFromLiveContent(
      liveContent,
      summary?.providers,
      selectedProviderId,
      mid,
      'model',
    )
    return extracted ?? m?.config
  }

  // rawProviderBaseline: 原始文件里选定 provider 的完整块（含 models），
  // 作为 diff 对比基准。YAML 文件无法用 JSON.parse 读原文，退回 summary
  // 拼出的块；models 子树形状跟着规则的 models_container 走（array = 数组
  // 每项带 id，dsh / openclaw 的真实文件形状），避免右侧片段与文件形状不符。
  const rawProviderBaseline = useMemo(() => {
    if (!selectedProvider || !summary) return null
    try {
      const parsed = JSON.parse(rawContent ?? '') as Record<string, unknown>
      const provPath = summary?.json_paths?.provider ?? 'provider'
      const root = (parsed as Record<string, unknown>)[provPath]
      if (root && typeof root === 'object') {
        return (root as Record<string, unknown>)[selectedProvider.provider_id] ?? null
      }
    } catch {
      // fall through to summary
    }
    if (!selectedProvider.other_fields) return null
    const useArray = summary.json_paths?.models_container === 'array'
    const models = useArray
      ? selectedProvider.models.map((m) => ({
          id: m.id,
          name: m.id,
          ...(isRecord(m.config) ? m.config : {}),
        }))
      : Object.fromEntries(selectedProvider.models.map((m) => [m.id, m.config ?? {}]))
    return { ...selectedProvider.other_fields, models }
  }, [selectedProvider, rawContent, summary])

  // currentEditBaseline: liveContent 里该 provider 的当前块；无 liveContent
  // 时等于原始基线（此时无差异）。
  const currentEditBaseline = useMemo(() => {
    if (!selectedProvider) return null
    if (liveContent === null) return rawProviderBaseline
    const extracted = extractFromLiveContent(
      liveContent,
      summary?.providers,
      selectedProviderId,
      null,
      'provider',
    ) as Record<string, unknown> | null
    if (extracted) {
      return {
        ...extracted,
        models: Object.fromEntries(
          selectedProvider.models.map((m) => [m.id, activeValueForModel(m.id)]),
        ),
      }
    }
    return rawProviderBaseline
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedProvider, liveContent, rawProviderBaseline, summary, selectedProviderId])

  // currentEditableProviderValue: JsonEditor 显示的文本（provider 块 + models），
  // 按接管文件后缀选用 YAML / JSON 呈现。
  const currentEditableProviderValue = useMemo(() => {
    const v = currentEditBaseline ?? {}
    return stringifyConfigValue(v, format)
  }, [currentEditBaseline, format])

  // focusLineForSelectedModel: 选中的模型 key 在右侧文本中的起始行
  // （0-based）；未选模型返回 null。用于右侧编辑框滚动到该行并高亮。
  const focusLineForSelectedModel = useMemo(() => {
    if (!selectedModelId) return null
    return focusLineForKey(currentEditableProviderValue, selectedModelId, format)
  }, [selectedModelId, currentEditableProviderValue, format])

  // flatModelText: 平铺结构右侧编辑框显示的选中模型片段。
  const flatModelText = useMemo(
    () => (selectedFlatModel ? stringifyConfigValue(selectedFlatModel.config, format) : ''),
    [selectedFlatModel, format],
  )

  // 托管供应商：与普通供应商一致的滚动/高亮联动，仅只读。
  const managedPreviewText = useMemo(
    () => (selectedManagedGroup ? stringifyConfigValue(selectedManagedGroup.group.generated, format) : ''),
    [selectedManagedGroup, format],
  )
  const focusLineForManagedModel = useMemo(() => {
    if (!selectedManagedModelId || !selectedManagedGroup) return null
    return focusLineForKey(managedPreviewText, selectedManagedModelId, format)
  }, [selectedManagedModelId, selectedManagedGroup, managedPreviewText, format])

  const providerDiff = useMemo(
    () => (flatFile ? [] : computeDiff(activeProviderValue, effectiveProviderRecs)),
    [flatFile, activeProviderValue, effectiveProviderRecs],
  )
  const modelDiff = useMemo(
    () => computeDiff(activeModelValue, effectiveModelRecs),
    [activeModelValue, effectiveModelRecs],
  )

  const liveDiffCount = useMemo(() => {
    if (liveContent === null) return 0
    return providerDiff.filter((d) => d.status === 'missing' || d.status === 'mismatch').length +
      modelDiff.filter((d) => d.status === 'missing' || d.status === 'mismatch').length
  }, [liveContent, providerDiff, modelDiff])

  // pendingChangeCount: 当前未提交预览的实际差异数（推荐模板已应用或
  // JSON 编辑后）。hasPendingPreview 只在「确有差异」时为真 —— 0 差异时
  // 不显示差异横幅、不提示退出编辑、也不提示「已修改 N 项」。
  const pendingChangeCount = useMemo(
    () => (templateTally.size > 0 ? templateApplied : liveDiffCount),
    [templateTally, templateApplied, liveDiffCount],
  )
  const hasPendingPreview = liveContent !== null && pendingChangeCount > 0

  // 新一轮编辑（liveContent 从 null 变非 null）→ 「保存成功」恢复为「保存」。
  const prevLiveContentRef = useRef<unknown>(null)
  useEffect(() => {
    if (prevLiveContentRef.current === liveContent) return
    prevLiveContentRef.current = liveContent
    if (liveContent !== null) setSavedOk(false)
  }, [liveContent])

  const handleSavePending = async () => {
    if (!record || liveContent === null) return
    setSaving(true)
    try {
      // 每次保存都把 JSON 重新格式化（2 空格缩进），避免编辑/合并后出现
      // 排版混乱；解析失败则原样提交。
      let pretty = liveContent
      try {
        pretty = JSON.stringify(JSON.parse(liveContent), null, 2)
      } catch {
        // keep as-is
      }
      await dashboardApi.saveAgentConfigFileContent(record.id, pretty)
      toast(t('toast.savedPreviewChanges'))
      setLiveContent(null)
      setTemplateTally(new Map()); setTemplateApplied(0)
      setSavedOk(true)
      reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.saveFailed'))
    } finally {
      setSaving(false)
    }
  }

  // 预览差异下的「应用差异」：把 diffApplyContent（新版全文）直接保存上盘。
  const handleApplyDiff = async () => {
    if (!record || diffApplyContent === null) return
    setSaving(true)
    try {
      await persistContent(diffApplyContent)
      toast(t('toast.appliedDiffAndSaved'))
      setSavedOk(true)
      setDiffPreviewing(false)
      setDiffBefore(null)
      setDiffAfter(null)
      setDiffApplyContent(null)
      setDiffUnsetModels([])
      setDiffJumpLine(null)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.saveFailed'))
    } finally {
      setSaving(false)
    }
  }

  const handleCancelPending = () => {
    setLiveContent(null)
    setTemplateTally(new Map()); setTemplateApplied(0)
    setConfirmingCancel(false)
  }

  // 所有关闭路径（右上角 X、取消/关闭按钮、ESC、遮罩点击）统一走这里：
  // 有未保存差异时先弹二次确认，否则直接关闭。
  const tryClose = () => {
    if (hasPendingPreview) {
      setConfirmingCancel(true)
      return
    }
    onOpenChange(false)
  }

  const handleOpenChange = (next: boolean) => {
    if (next) {
      onOpenChange(true)
      return
    }
    tryClose()
  }

  const handleSelectProvider = (id: string) => {
    setSelectedManaged(null)
    setSelectedProviderId(id)
    const provider = summary?.providers.find((p) => p.provider_id === id)
    setSelectedModelId(provider?.models[0]?.id ?? null)
  }

  // Rename/delete of a regular (file-driven) provider stage changes into
  // liveContent so the top 保存 bar saves them together.
  const handleRenameProvider = (oldId: string, newId: string) => {
    const target = newId.trim()
    if (!target || target === oldId) return
    const base = liveContent ?? rawContent ?? JSON.stringify(currentActualContent(summary, rawContent), null, 2)
    try {
      exitDiffPreview()
      setLiveContent(renameProviderInContent(base, oldId, target, summary))
      toast(t('toast.renamePreviewProvider'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.renameFailed'))
    }
  }

  const handleDeleteProvider = (id: string) => {
    const base = liveContent ?? rawContent ?? JSON.stringify(currentActualContent(summary, rawContent), null, 2)
    try {
      exitDiffPreview()
      setLiveContent(deleteProviderFromContent(base, id, summary))
      toast(t('toast.deletePreviewProvider'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.deleteFailed'))
    }
  }

  const toggleManagedExpand = (id: string) => {
    setExpandedManaged((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  // 点击行外任意位置 → 取消父级行的常显动作按钮（等价于移走 hover）。
  useEffect(() => {
    if (!managedActionsRow) return
    const onDocClick = (e: MouseEvent) => {
      const el = e.target as HTMLElement | null
      if (!el || !el.closest(`[data-managed-row="${managedActionsRow}"]`)) {
        setManagedActionsRow(null)
      }
    }
    document.addEventListener('click', onDocClick)
    return () => document.removeEventListener('click', onDocClick)
  }, [managedActionsRow])

  const handleSelectManaged = (mid: string, endpoint: string) => {
    setSelectedProviderId(null)
    setSelectedModelId(null)
    setSelectedManagedModelId(null)
    setSelectedManaged({ mid, endpoint })
  }

  // 切换顶部分栏：非托管与托管互斥，切过去时自动选中该面板第一项。
  const switchPanel = (target: 'normal' | 'managed') => {
    if (target === activePanel) return
    setActivePanel(target)
    setSavedOk(false)
    setSyncOk(false)
    if (target === 'managed') {
      setSelectedProviderId(null)
      setSelectedModelId(null)
      const first = managed[0]
      if (first && first.groups.length > 0) {
        handleSelectManaged(first.id, first.groups[0].endpoint)
      }
    } else {
      setSelectedManaged(null)
      setSelectedManagedModelId(null)
      const first = normalProviders[0]
      if (first) {
        setSelectedProviderId(first.provider_id)
        setSelectedModelId(first.models[0]?.id ?? null)
      }
    }
  }

  // 托管数据晚到时补一次自动选中（见 managedAutoSelectedRef 的说明）。
  /* eslint-disable react-hooks/set-state-in-effect -- 数据到达后补选中是一次性的
     选择同步；只在 managedAutoSelectedRef 为假时执行，不会反复触发渲染。 */
  useEffect(() => {
    if (activePanel !== 'managed' || managedLoading || managedAutoSelectedRef.current) return
    const first = managed[0]
    if (!first || first.groups.length === 0) return
    managedAutoSelectedRef.current = true
    setSelectedProviderId(null)
    setSelectedModelId(null)
    setSelectedManagedModelId(null)
    setSelectedManaged({ mid: first.id, endpoint: first.groups[0].endpoint })
  }, [activePanel, managed, managedLoading])
  /* eslint-enable react-hooks/set-state-in-effect */

  // 同步所有待同步的托管供应商（顺序执行，失败即中断提示）。
  const handleSyncAllManaged = async () => {
    if (!record) return
    const pending = managed.filter((m) => m.pending_sync)
    if (pending.length === 0) {
      toast(t('toast.noManagedToSync'))
      return
    }
    setSyncingAllManaged(true)
    try {
      let total = 0
      for (const view of pending) {
        const res = await dashboardApi.syncManagedProvider(record.id, view.id)
        total += res.synced
      }
      toast(t('toast.syncedAll', { count: pending.length, fields: total }))
      setSyncOk(true)
      reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.syncFailed'))
    } finally {
      setSyncingAllManaged(false)
    }
  }

  const handleDeleteManaged = async (view: ManagedProviderView) => {
    if (!record) return
    try {
      await dashboardApi.deleteManagedProvider(record.id, view.id)
      toast(t('toast.deletedManaged'))
      setConfirmingDeleteManaged(null)
      setManagedDialogOpen(false)
      setSelectedManaged(null)
      reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.deleteFailed'))
    }
  }

  // 使用推荐模板：对页面上所有非托管供应商 + 其模型批量生成预览，
  // 记录每供应商 / 每模型改动数（绿色提示），右上角出现保存。
  const handleApplyTemplate = async () => {
    if (!record) return
    setConfirmingTemplate(false)
    setApplying(true)
    try {
      const res = await dashboardApi.applyRecommendationTemplate(record.id)
      // 0 差异：不进入预览/写盘，避免残留「已修改 0 项」的提示。
      if (res.applied === 0) {
        setTemplateTally(new Map()); setTemplateApplied(0); setLiveContent(null)
        toast(t('toast.noChangesToApply'))
        onOpenChange(false)
        return
      }
      const tally = new Map<string, { count: number; models: Readonly<Record<string, number>> }>()
      for (const p of res.providers) {
        tally.set(p.provider_id, { count: p.count, models: p.models ?? {} })
      }
      setTemplateTally(tally)
      setTemplateApplied(res.applied)
      setLiveContent(res.content)
      // 二次确认后立即生效：直接写盘并关闭。
      await persistContent(res.content)
      toast(t('toast.appliedTemplate', { count: res.applied }))
      onOpenChange(false)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.applyFailed'))
    } finally {
      setApplying(false)
    }
  }

  // 预览差异：对所有非托管供应商 + 模型套用一次"推荐配置"（推荐模板 +
  // 每模型按统一规则 当前供应商 → 官方 → 已保存 → 候选 选出的参考供应商
  // 拉取 4 基础字段），返回的 content 与当前内容（liveContent ?? 文件原文）
  // 并排 diff 显示。切换供应商/模型保持状态，再次点击或任何编辑取消。
  const handlePreviewDiff = async () => {
    if (!record || !summary) return
    if (diffPreviewing) {
      setDiffPreviewing(false)
      setDiffBefore(null)
      setDiffAfter(null)
      setDiffApplyContent(null)
      setDiffUnsetModels([])
      return
    }
    setDiffLoading(true)
    try {
      const models = await loadModelsDevModels().catch(() => null)
      if (models === null) {
        toast.error(t('errors.modelsDevUnavailable'))
        return
      }
      const sources = await dashboardApi
        .getAgentModelConfigSources(record.id)
        .catch(() => ({}) as AgentModelConfigSources)
      const modelInfoFields = summary.model_info_fields ?? {
        max_context: '',
        max_output_token: '',
        input_types: '',
        thinking_levels: '',
        reasoning_effort: '',
      }
      // 全部普通供应商（含其全部模型）套用。
      const checked: Record<string, readonly string[]> = {}
      const modelFields: Record<string, Record<string, Record<string, unknown>>> = {}
      const unset: { provider: string; model: string; stale: boolean }[] = []
      for (const p of summary.providers ?? []) {
        if (managedBlockNames.has(p.provider_id)) continue
        checked[p.provider_id] = []
        let perModel: Record<string, Record<string, unknown>> | null = null
        for (const m of p.models) {
          // 参考供应商：统一按 当前供应商 → 官方 → 已保存 → 候选 选择。
          const persisted = sources[p.provider_id]?.[m.id]
          const persistedSupplier = persisted?.mode === 'self' ? persisted.self_supplier : undefined
          const picked = resolveModelsDevReference(models ?? [], m.id, {
            ownProviderNames: [p.provider_id],
            storedSupplier: persistedSupplier,
          })
          const supplier = picked?.supplier ?? ''
          if (!supplier) {
            unset.push({ provider: p.provider_id, model: m.id, stale: false })
            continue
          }
          const changes = modelInfoChangesFor(m.config, m.id, supplier, models ?? [], modelInfoFields)
          if (changes.length === 0) continue
          perModel ??= {}
          const fields: Record<string, unknown> = {}
          for (const ch of changes) fields[ch.path] = ch.newValue
          perModel[m.id] = fields
        }
        if (perModel) modelFields[p.provider_id] = perModel
      }
      if (Object.keys(checked).length === 0) {
        toast(t('toast.noPreviewProviders'))
        return
      }
      const res = await dashboardApi.applyRecommendationConfig(record.id, checked, modelFields)
      // diff 按当前选中 provider 片段对比，保证点击行号与右侧 JsonEditor 对齐。
      // YAML 文件的片段无法在本地解析成 JSON 块，直接整文件对比（依然能保存）。
      const base = yamlFile ? (rawContent ?? currentEditableProviderValue) : currentEditableProviderValue
      const afterBlock = yamlFile
        ? res.content
        : selectedProviderId
          ? extractProviderBlockFromContent(res.content, selectedProviderId)
          : res.content
      setDiffBefore(base)
      setDiffAfter(afterBlock)
      setDiffApplyContent(res.content)
      setDiffUnsetModels(unset)
      setDiffPreviewing(true)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.previewFailed'))
    } finally {
      setDiffLoading(false)
    }
  }

  // 任何编辑操作（JSON 编辑、改名、删除、套用推荐）取消预览差异状态。
  const exitDiffPreview = () => {
    if (diffPreviewing) {
      setDiffPreviewing(false)
      setDiffBefore(null)
      setDiffAfter(null)
      setDiffApplyContent(null)
      setDiffUnsetModels([])
      setDiffJumpLine(null)
    }
  }

  // persistContent writes content to disk directly (shared by the
  // 使用推荐模板 / 同步模型基本信息 confirm flows).
  const persistContent = async (content: string) => {
    if (!record) return
    let pretty = content
    try {
      pretty = JSON.stringify(JSON.parse(content), null, 2)
    } catch {
      // keep as-is
    }
    await dashboardApi.saveAgentConfigFileContent(record.id, pretty)
    setLiveContent(null)
    setTemplateTally(new Map()); setTemplateApplied(0)
    reload()
  }

  // Model rename / delete (both route through liveContent for the
  // preview-save flow).
  const handleRenameModel = (providerId: string, oldId: string, newId: string) => {
    const target = newId.trim()
    if (!target || target === oldId) return
    const base = liveContent ?? rawContent ?? JSON.stringify(currentActualContent(summary, rawContent), null, 2)
    try {
      exitDiffPreview()
      setLiveContent(renameModelInContent(base, providerId, oldId, target))
      toast(t('toast.renamePreviewModel'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.renameFailed'))
    }
  }

  const handleDeleteModel = (providerId: string, modelId: string) => {
    const base = liveContent ?? rawContent ?? JSON.stringify(currentActualContent(summary, rawContent), null, 2)
    try {
      exitDiffPreview()
      setLiveContent(deleteModelFromContent(base, providerId, modelId))
      toast(t('toast.deletePreviewModel'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.deleteFailed'))
    }
  }

  // 平铺结构（provider 路径留空）的模型改名 / 删除 / 编辑：和供应商模式
  // 一样先落进 liveContent 工作副本，点底部「保存」才写盘。
  const handleRenameFlatModel = (oldId: string, newId: string) => {
    const target = newId.trim()
    if (!target || target === oldId || !summary) return
    const base = liveContent ?? rawContent ?? JSON.stringify(
      setFlatContainer({}, summary.json_paths.model ?? '', workingFlatModels.map((m) => m.config)),
      null,
      2,
    )
    try {
      exitDiffPreview()
      setLiveContent(renameFlatModelInContent(base, summary.json_paths.model ?? '', oldId, target))
      toast(t('toast.renamePreviewModel'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.renameFailed'))
    }
  }

  const handleDeleteFlatModel = (modelId: string) => {
    if (!summary) return
    const base = liveContent ?? rawContent ?? JSON.stringify(
      setFlatContainer({}, summary.json_paths.model ?? '', workingFlatModels.map((m) => m.config)),
      null,
      2,
    )
    try {
      exitDiffPreview()
      setLiveContent(deleteFlatModelFromContent(base, summary.json_paths.model ?? '', modelId))
      toast(t('toast.deletePreviewModel'))
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.deleteFailed'))
    }
  }

  const handleEditFlatModel = (text: string) => {
    if (!summary || !selectedModelId) return
    if (text === flatModelText) return
    exitDiffPreview()
    setDiffJumpLine(null)
    setLiveContent(wrapFlatModel(selectedModelId, text, summary, liveContent ?? rawContent))
  }

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        width="xl"
        height="auto"
        showCloseButton={false}
        className="flex !h-[90vh] flex-col !gap-0 overflow-hidden p-0"
      >
        <DialogHeader className="flex-row items-center justify-between border-b border-border px-4 py-3">
          <div className="flex min-w-0 flex-col gap-0.5">
            <DialogTitle className="truncate">{t('modelsDialog.title', { name: record?.record_name ?? '' })}</DialogTitle>
            <p className="truncate text-xs text-muted-foreground" title={record?.path ?? ''}>
              {record?.agent_type ?? ''} · {record?.path ?? ''}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <Button variant="ghost" size="icon-sm" onClick={tryClose}>
              <AppIcon name="close" size={16} />
            </Button>
          </div>
        </DialogHeader>

        {/* 顶部分栏：非托管供应商 / 托管供应商。平铺模型结构没有供应商层，
            两个分栏都不适用，整条隐藏（见 flatFile）。 */}
        {!flatFile && (
        <div className="flex shrink-0 items-center gap-1 border-b border-border bg-muted/20 px-4">
          {(['normal', 'managed'] as const).map((key) => (
            <button
              key={key}
              type="button"
              onClick={() => switchPanel(key)}
              className={
                'relative -mb-px border-b-2 px-3 py-2 text-xs transition-colors ' +
                (key === 'managed'
                  ? activePanel === key
                    ? 'border-primary font-medium text-primary'
                    : 'border-transparent text-primary hover:text-primary/75'
                  : activePanel === key
                    ? 'border-primary font-medium text-foreground'
                    : 'border-transparent text-muted-foreground hover:text-foreground')
              }
            >
              {key === 'normal' ? t('tabs.normal') : t('tabs.managed')}
            </button>
          ))}
        </div>
        )}

        {hasPendingPreview && (
          <PreviewBanner applied={pendingChangeCount} />
        )}

        <div
          className={
            'grid min-h-0 flex-1 divide-x divide-border ' +
            (flatFile ? 'grid-cols-[35%_minmax(0,1fr)]' : 'grid-cols-[22%_25%_minmax(0,1fr)]')
          }
        >
{/* Left: 非托管供应商 (normal panel) / 托管供应商 (managed panel)。
    平铺模型结构没有供应商层，整栏不渲染。 */}
        {!flatFile && (
        <div className="flex min-h-0 flex-col">
          {activePanel === 'normal' ? (
            <>
              <ColumnHeader>{t('columns.providers')}</ColumnHeader>
              {/* 非托管面板工具行：与托管面板样式一致 */}
              <div className="flex flex-wrap items-center gap-2 border-b border-border bg-muted/30 px-2 py-1.5">
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  title={t('toolbar.applyRecommendedTitle')}
                  disabled={!summary || !record}
                  onClick={() => setSyncingFromInfo(true)}
                >
                 {t('actions.applyRecommended')}
                </Button>
                <Button
                  type="button"
                  variant={diffPreviewing ? 'default' : 'outline'}
                  size="xs"
                  title={
                    diffPreviewing
                      ? t('toolbar.exitDiffTitle')
                      : t('toolbar.previewDiffTitle')
                  }
                  disabled={!summary || !record || diffLoading}
                  onClick={() => void handlePreviewDiff()}
                >
                  {diffLoading ? (
                    <AppIcon name="progress_activity" size={12} className="animate-spin" data-icon="inline-start" />
                  ) : (
                    <AppIcon name={diffPreviewing ? 'close' : 'call_split'} size={12} data-icon="inline-start" />
                  )}
                  {diffLoading ? t('toolbar.calculating') : diffPreviewing ? t('toolbar.cancelPreview') : t('toolbar.previewDiff')}
                </Button>
              </div>
              {/* 非托管供应商区域：高度至少 3 行，超出内部滚动 */}
              <div className="max-h-[40%] flex-1 overflow-y-auto p-0">
                {loading && <Placeholder>{t('common:state.loading')}</Placeholder>}
                {error && <Placeholder tone="error">{error}</Placeholder>}
                {!loading && !error && summary && summary.providers.length === 0 && (
                  <Placeholder>{t('placeholder.noProviders')}</Placeholder>
                )}
                {(normalProviders.map((p) => {
                  const tally = templateTally.get(p.provider_id)
                  const conflicts = providerConflictCounts.get(p.provider_id) ?? 0
                  return (
                    <ProviderRow
                      key={p.provider_id}
                      name={p.provider_id}
                      info={
                        tally && tally.count > 0
                          ? { text: t('row.changesCount', { count: tally.count }), green: true }
                          : conflicts > 0
                            ? { text: t('row.conflictCount', { count: conflicts }), green: false }
                            : { text: t('row.modelCount', { count: p.models.length }), green: false }
                      }
                      selected={selectedProviderId === p.provider_id}
                      onClick={() => handleSelectProvider(p.provider_id)}
                      actions={
                        yamlFile ? null : (
                          <RowMenu
                            items={[
                              { key: 'rename', label: t('menu.rename'), icon: 'edit' },
                              { key: 'delete', label: t('common:action.delete'), icon: 'delete', destructive: true },
                            ]}
                            onSelect={(k) => {
                              if (k === 'rename') setRenamingProvider(p.provider_id)
                              else setConfirmingDeleteProvider(p.provider_id)
                            }}
                          />
                        )
                      }
                    />
                  )
                }))}
              </div>
            </>
          ) : (
            <>
              <ColumnHeader>
                <span className="font-medium text-primary">{t('tabs.managed')}</span>
              </ColumnHeader>
              <div className="flex items-center border-b border-border bg-muted/30 px-2 py-1.5">
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  title={t('toolbar.addManagedTitle')}
                  onClick={() => {
                    setManagedEditing(null)
                    setManagedDialogOpen(true)
                    setSyncOk(false)
                  }}
                >
                  <AppIcon name="add" size={12} data-icon="inline-start" />
                  {t('actions.addManaged')}
                </Button>
              </div>
              <div className="flex-1 overflow-y-auto p-0">
                {managedLoading && <Placeholder>{t('common:state.loading')}</Placeholder>}
                {managedError && <Placeholder tone="error">{managedError}</Placeholder>}
                {!managedLoading && !managedError && managed.length === 0 && (
                  <Placeholder>{t('placeholder.noManagedProviders')}</Placeholder>
                )}
                {managed.map((mv) => {
                  const expandable = mv.groups.length > 1
                  const expanded = expandedManaged.has(mv.id)
                  return (
                    <div key={mv.id}>
                      {expandable ? (
                        <>
                          <ProviderRow
                            name={<span className="truncate font-medium">{mv.name}</span>}
                            info={mv.pending_sync
                              ? { text: t('row.fieldsPendingSync', { count: mv.pending_fields }), green: false }
                              : { text: t('row.groupCount', { count: mv.groups.length }), green: false }}
                            badge={mv.pending_sync ? (
                              <span className="shrink-0 font-mono font-medium text-warning">{t('row.pendingBadge')}</span>
                            ) : null}
                            selected={false}
                            onClick={() => {
                              const willExpand = !expandedManaged.has(mv.id)
                              // 父级行本身永远不选中：展开时选第一个分组，折叠时清空选择。
                              toggleManagedExpand(mv.id)
                              if (willExpand && mv.groups.length > 0) {
                                handleSelectManaged(mv.id, mv.groups[0].endpoint)
                              } else if (selectedManaged?.mid === mv.id) {
                                setSelectedManaged(null)
                                setSelectedManagedModelId(null)
                                setSelectedProviderId(null)
                                setSelectedModelId(null)
                              }
                            }}
                            actions={
                              <>
                                <IconHoverButton
                                  title={t('toolbar.settings')}
                                  icon="settings"
                                  tone="default"
                                  disabled={false}
                                  onClick={() => {
                                    setManagedEditing(mv)
                                    setManagedDialogOpen(true)
                                    setSyncOk(false)
                                  }}
                                />
                              </>
                            }
                            leading={
                              <AppIcon
                                name="chevron_right"
                                size={12}
                                className={'shrink-0 text-muted-foreground transition-transform ' + (expanded ? 'rotate-90' : '')}
                              />
                            }
                          />
                          {expanded && (
                            <div className="space-y-0.5 rounded-none bg-muted/60">
                              {mv.groups.map((g) => (
                                <ProviderRow
                                  key={g.endpoint}
                                  indent
                                  name={mv.name + g.suffix}
                                  info={g.pending
                                  ? { text: managedRowInfo(g.rule_tag, t('row.fieldsPendingSync', { count: g.pending_fields })), green: false }
                                  : { text: managedRowInfo(g.rule_tag, t('row.modelCount', { count: g.model_count })), green: false }}
                                  selected={
                                    selectedManaged?.mid === mv.id && selectedManaged?.endpoint === g.endpoint
                                  }
                                  onClick={() => handleSelectManaged(mv.id, g.endpoint)}
                                  actions={null}
                                />
                              ))}
                            </div>
                          )}
                        </>
                      ) : (
                        // Single group: rendered as a direct row.
                        mv.groups.map((g) => (
                          <ProviderRow
                            key={g.endpoint}
                            name={<span className="truncate font-medium">{mv.name + g.suffix}</span>}
                            info={g.pending
                              ? { text: managedRowInfo(g.rule_tag, t('row.fieldsPendingSync', { count: g.pending_fields })), green: false }
                              : { text: managedRowInfo(g.rule_tag, t('row.modelCount', { count: g.model_count })), green: false }}
                            badge={mv.pending_sync ? (
                              <span className="shrink-0 font-mono font-medium text-warning">{t('row.pendingBadge')}</span>
                            ) : null}
                            selected={
                              selectedManaged?.mid === mv.id && selectedManaged?.endpoint === g.endpoint
                            }
                            onClick={() => handleSelectManaged(mv.id, g.endpoint)}
                            actions={
                              <>
                                <IconHoverButton
                                  title={t('toolbar.settings')}
                                  icon="settings"
                                  tone="default"
                                  disabled={false}
                                  onClick={() => {
                                    setManagedEditing(mv)
                                    setManagedDialogOpen(true)
                                    setSyncOk(false)
                                  }}
                                />
                              </>
                            }
                          />
                        ))
                      )}
                    </div>
                  )
                })}
              </div>
            </>
          )}
        </div>
        )}

          {/* Middle: models list only。平铺结构（flatFile）时它就是左栏：
              列出全部模型，选中即看右侧片段。 */}
          <div className="flex min-h-0 flex-col">
            <ColumnHeader>{t('columns.models')}</ColumnHeader>
            <div className="flex-1 overflow-y-auto p-0">
              {flatFile ? (
                workingFlatModels.length === 0 ? (
                  <Placeholder>{t('placeholder.noFlatModels')}</Placeholder>
                ) : (
                  workingFlatModels.map((m) => (
                    <ModelRow
                      key={m.id}
                      name={m.id}
                      info={null}
                      selected={selectedModelId === m.id}
                      onClick={() => setSelectedModelId(m.id)}
                      actions={
                        yamlFile ? null : (
                          <RowMenu
                            items={[
                              { key: 'rename', label: t('menu.rename'), icon: 'edit' },
                              { key: 'delete', label: t('common:action.delete'), icon: 'delete', destructive: true },
                            ]}
                            onSelect={(k) => {
                              if (k === 'rename') setRenamingModel({ providerId: '', modelId: m.id })
                              else setConfirmingDeleteModel({ providerId: '', modelId: m.id })
                            }}
                          />
                        )
                      }
                    />
                  ))
                )
              ) : activePanel === 'managed' && !selectedManagedGroup ? (
                <Placeholder>
                  {managedLoading ? t('common:state.loading') : t('placeholder.noManagedSelected')}
                </Placeholder>
              ) : selectedManagedGroup ? (
                <>
                  {selectedManagedGroup.group.model_names.length === 0 && (
                    <Placeholder>{t('placeholder.noSyncableModels')}</Placeholder>
                  )}
                  {selectedManagedGroup.group.model_names.map((mid) => (
                    <ModelRow
                      key={mid}
                      name={mid}
                      info={null}
                      selected={selectedManagedModelId === mid}
                      onClick={() => setSelectedManagedModelId(mid)}
                      actions={null}
                    />
                  ))}
                </>
              ) : selectedProvider && selectedProvider.models.length === 0 ? (
                <Placeholder>{t('placeholder.noModelsInProvider')}</Placeholder>
              ) : (
                selectedProvider?.models.map((m) => {
                  const tally = templateTally.get(selectedProviderId ?? '')
                  const modelCount = tally?.models?.[m.id] ?? 0
                  return (
                    <ModelRow
                      key={m.id}
                      name={m.id}
                      info={modelCount > 0 ? { text: t('row.changesCount', { count: modelCount }), green: true } : null}
                      selected={selectedModelId === m.id}
                      onClick={() => setSelectedModelId(m.id)}
                      actions={
                        yamlFile ? null : (
                          <RowMenu
                            items={[
                              { key: 'rename', label: t('menu.rename'), icon: 'edit' },
                              { key: 'delete', label: t('common:action.delete'), icon: 'delete', destructive: true },
                            ]}
                            onSelect={(k) => {
                              if (!selectedProviderId) return
                              if (k === 'rename') setRenamingModel({ providerId: selectedProviderId, modelId: m.id })
                              else setConfirmingDeleteModel({ providerId: selectedProviderId, modelId: m.id })
                            }}
                          />
                        )
                      }
                    />
                  )
                })
              )}
            </div>
          </div>

          {/* Right: single syntax-highlighted JSON / YAML editor */}
        <div className="flex min-h-0 flex-1 flex-col">
            <ColumnHeader>
              <span>
                {diffPreviewing
                  ? t('toolbar.previewDiff')
                  : flatFile
                    ? t(yamlFile ? 'columns.modelYaml' : 'columns.modelJson')
                    : t(yamlFile ? 'columns.providerYaml' : 'columns.providerJson')}
              </span>
            </ColumnHeader>
            <div className="min-h-0 flex-1 overflow-hidden p-0">
              {diffPreviewing && diffBefore !== null && diffAfter !== null ? (
                <DiffView
                  before={diffBefore}
                  after={diffAfter}
                  unsetModels={diffUnsetModels}
                  onInteract={(oldNo) => {
                    // 点击右侧 Json 区域任意处（尝试编辑）：退出预览，回到
                    // JsonEditor，并把光标跳到点击的那一行（old → 0-based）。
                    setDiffJumpLine(oldNo === null ? null : Math.max(0, oldNo - 1))
                    setDiffPreviewing(false)
                  }}
                />
              ) : flatFile ? (
                // 平铺结构：右侧就是选中模型自己的配置片段（url / apiKey /
                // 能力位都在这一层），没有供应商块可显示。
                selectedFlatModel ? (
                  yamlFile ? (
                    <JsonEditor
                      value={flatModelText}
                      format={format}
                      focusLine={diffJumpLine}
                      readonly
                    />
                  ) : (
                    <JsonEditor
                      value={flatModelText}
                      format={format}
                      focusLine={diffJumpLine}
                      onChange={handleEditFlatModel}
                    />
                  )
                ) : (
                  <Placeholder>{t('placeholder.noModelSelected')}</Placeholder>
                )
              ) : selectedManagedGroup ? (
                selectedManagedGroup.group.pending && selectedManagedGroup.group.file_provider != null ? (
                  // 托管分组未同步：默认显示「生成（新） vs 文件实际（旧）」差异，
                  // 与顶部待同步计数一致，一眼看到将应用的变化。
                  <DiffView
                    before={stringifyConfigValue(selectedManagedGroup.group.file_provider, format)}
                    after={managedPreviewText}
                    unsetModels={[]}
                    onInteract={() => {}}
                  />
                ) : (
                  <JsonEditor
                    value={selectedManagedGroup.group.generated}
                    format={format}
                    focusLine={focusLineForManagedModel}
                    readonly
                  />
                )
              ) : selectedProvider ? (
                yamlFile ? (
                  <JsonEditor
                    value={currentEditableProviderValue}
                    format={format}
                    focusLine={diffJumpLine !== null ? diffJumpLine : focusLineForSelectedModel}
                    readonly
                  />
                ) : (
                  <JsonEditor
                    value={currentEditableProviderValue}
                    format={format}
                    focusLine={diffJumpLine !== null ? diffJumpLine : focusLineForSelectedModel}
                    onChange={(text) => {
                      if (text === currentEditableProviderValue) return
                      exitDiffPreview()
                      setDiffJumpLine(null)
                      setLiveContent(wrapRootScope('provider', text, summary, selectedProviderId, selectedModelId, rawContent))
                    }}
                  />
                )
              ) : (
                <Placeholder>{t('placeholder.noProviderSelected')}</Placeholder>
              )}
            </div>
          </div>
        </div>

        <DialogFooter className="border-t border-border px-4 py-3">
          {activePanel === 'normal' ? (
            <>
              <div className="flex flex-1 items-center">
                {hasPendingPreview && (
                  <span className="text-xs text-warning">
                    {t('footer.pendingChanges', { count: pendingChangeCount })}
                  </span>
                )}
              </div>
              <Button
                variant="default"
                disabled={saving || savedOk || (diffPreviewing ? diffApplyContent === null : liveContent === null)}
                onClick={() => void (diffPreviewing ? handleApplyDiff() : handleSavePending())}
              >
                {saving ? (
                  <AppIcon name="progress_activity" size={14} className="animate-spin" />
                ) : savedOk ? (
                  <AppIcon name="check" size={14} data-icon="inline-start" />
                ) : null}
                {savedOk ? t('footer.saveSuccess') : diffPreviewing ? t('footer.applyDiff') : t('common:action.save')}
              </Button>
            </>
          ) : (
            <>
              <div className="flex flex-1 items-center">
                {managed.some((m) => m.pending_sync) && (
                  <span className="text-xs text-warning">
                    {t('row.providersPendingSync', { count: managed.filter((m) => m.pending_sync).length })}
                  </span>
                )}
              </div>
              <Button
                variant="default"
                disabled={syncingAllManaged || syncOk || !managed.some((m) => m.pending_sync)}
                onClick={() => setConfirmSyncManaged(true)}
              >
                {syncingAllManaged ? (
                  <AppIcon name="progress_activity" size={14} className="animate-spin" />
                ) : syncOk ? (
                  <AppIcon name="check" size={14} data-icon="inline-start" />
                ) : (
                  <AppIcon name="auto_fix_high" size={14} data-icon="inline-start" />
                )}
                {syncOk ? t('footer.syncSuccess') : t('footer.syncToConfig')}
              </Button>
            </>
          )}
        </DialogFooter>

        <AgentModelInfoMatchDialog
          open={syncingFromInfo}
          onOpenChange={setSyncingFromInfo}
          record={record}
          providers={summary?.providers ?? []}
          modelInfoFields={summary?.model_info_fields ?? {
            max_context: '',
            max_output_token: '',
            input_types: '',
            thinking_levels: '',
            reasoning_effort: '',
          }}
          recommendations={summary?.recommendations ?? []}
          protocols={summary?.protocols ?? []}
          onPreview={({ content, applied }) => {
            exitDiffPreview()
            setLiveContent(content)
            toast(t('toast.appliedRecommendation', { count: applied }))
          }}
        />

        <ConfirmDiscardDialog
          open={confirmingCancel}
          saving={saving}
          onCancel={() => setConfirmingCancel(false)}
          onDiscard={() => {
            handleCancelPending()
            onOpenChange(false)
          }}
        />

        <ConfirmSyncManagedDialog
          open={confirmSyncManaged}
          pendingCount={managed.filter((m) => m.pending_sync).length}
          syncing={syncingAllManaged}
          onCancel={() => setConfirmSyncManaged(false)}
          onConfirm={() => {
            setConfirmSyncManaged(false)
            void handleSyncAllManaged()
          }}
        />
      {/* Managed provider add/edit dialog (also carries the delete action) */}
        <ManagedProviderDialog
          open={managedDialogOpen}
          onOpenChange={setManagedDialogOpen}
          record={record}
          editing={managedEditing}
          onSaved={() => reload()}
        />

        {/* Rename provider dialog (regular providers) */}
        <RenameProviderDialog
          open={renamingProvider !== null}
          currentName={renamingProvider ?? ''}
          onOpenChange={(open) => {
            if (!open) setRenamingProvider(null)
          }}
          onConfirm={(newName) => {
            if (renamingProvider) handleRenameProvider(renamingProvider, newName)
            setRenamingProvider(null)
          }}
        />

        {/* Delete regular provider confirm */}
        <ConfirmDeleteDialog
          open={confirmingDeleteProvider !== null}
          onOpenChange={(open) => {
            if (!open) setConfirmingDeleteProvider(null)
          }}
          title={t('confirm.deleteProviderTitle')}
          description={t('confirm.deleteProviderDescription', { name: confirmingDeleteProvider ?? '' })}
          onConfirm={() => {
            if (confirmingDeleteProvider) handleDeleteProvider(confirmingDeleteProvider)
            setConfirmingDeleteProvider(null)
          }}
        />

                {/* Delete managed provider confirm */}
        <ConfirmDeleteDialog
          open={confirmingDeleteManaged !== null}
          onOpenChange={(open) => {
            if (!open) setConfirmingDeleteManaged(null)
          }}
          title={t('confirm.deleteManagedTitle')}
          description={t('confirm.deleteManagedDescription', { name: confirmingDeleteManaged?.name ?? '' })}
          onConfirm={() => confirmingDeleteManaged && void handleDeleteManaged(confirmingDeleteManaged)}
        />

        {/* 使用推荐模板 confirm */}
        <Dialog open={confirmingTemplate} onOpenChange={setConfirmingTemplate}>
          <DialogContent width="sm" scrollFooter>
            <DialogHeader>
              <DialogTitle>{t('confirm.applyTemplateTitle')}</DialogTitle>
            </DialogHeader>
            <DialogScrollBody footer={
              <>
                <Button onClick={() => void handleApplyTemplate()} disabled={applying}>
                  {applying ? t('confirm.applyTemplateApplying') : t('confirm.applyTemplateConfirm')}
                </Button>
              </>
            }>
              <p className="text-xs text-muted-foreground">
                {t('confirm.applyTemplateBody')}
              </p>
            </DialogScrollBody>
          </DialogContent>
        </Dialog>

        {/* Rename model dialog */}
        <RenameProviderDialog
          open={renamingModel !== null}
          currentName={renamingModel?.modelId ?? ''}
          onOpenChange={(open) => {
            if (!open) setRenamingModel(null)
          }}
          title={t('confirm.renameModelTitle')}
          onConfirm={(newName) => {
            if (renamingModel) {
              if (flatFile) handleRenameFlatModel(renamingModel.modelId, newName)
              else handleRenameModel(renamingModel.providerId, renamingModel.modelId, newName)
            }
            setRenamingModel(null)
          }}
        />

        {/* Delete model confirm */}
        <ConfirmDeleteDialog
          open={confirmingDeleteModel !== null}
          onOpenChange={(open) => {
            if (!open) setConfirmingDeleteModel(null)
          }}
          title={t('confirm.deleteModelTitle')}
          description={t('confirm.deleteModelDescription', { name: confirmingDeleteModel?.modelId ?? '' })}
          onConfirm={() => {
            if (confirmingDeleteModel) {
              if (flatFile) handleDeleteFlatModel(confirmingDeleteModel.modelId)
              else handleDeleteModel(confirmingDeleteModel.providerId, confirmingDeleteModel.modelId)
            }
            setConfirmingDeleteModel(null)
          }}
        />
      </DialogContent>
    </Dialog>
  )
}

function RenameProviderDialog({
  open,
  currentName,
  onOpenChange,
  onConfirm,
  title,
}: {
  open: boolean
  currentName: string
  onOpenChange: (open: boolean) => void
  onConfirm: (newName: string) => void
  title?: string
}) {
  const { t } = useTranslation('agentConfig')
  const [value, setValue] = useState(currentName)
  useEffect(() => {
    if (open) setValue(currentName)
  }, [open, currentName])
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent width="sm" scrollFooter>
        <DialogHeader>
          <DialogTitle>{title ?? t('rename.titleDefault')}</DialogTitle>
        </DialogHeader>
        <DialogScrollBody footer={
          <>
            <Button
              disabled={!value.trim() || value.trim() === currentName}
              onClick={() => onConfirm(value.trim())}
            >
              {t('common:action.confirm')}
            </Button>
          </>
        }>
          <div className="pb-4">
            <Input
              value={value}
              onChange={(e) => setValue(e.target.value)}
              autoFocus
              onKeyDown={(e) => {
                if (e.key === 'Enter' && value.trim() && value.trim() !== currentName) {
                  onConfirm(value.trim())
                }
              }}
            />
            <p className="mt-2 text-xs text-muted-foreground">
              {t('rename.hint')}
            </p>
          </div>
        </DialogScrollBody>
      </DialogContent>
    </Dialog>
  )
}

// ProviderRow is a single sidebar row with a leading slot, label and a
// trailing actions slot rendered on hover.
type RowInfo = string | { text: string; green: boolean } | null

// managedRowInfo 把分组的 Endpoint 规则标签（如 "*completion*"）缀在行信息
// 前：折叠上线前存下的老分组（endpoint 还是 /v1/... 那种）和新建分组因此
// 显示同一种归类，而不是看起来"没按规则分组"。
function managedRowInfo(ruleTag: string, text: string): string {
  return ruleTag ? `${ruleTag} · ${text}` : text
}

function ProviderRow({
  name,
  info,
  badge,
  indent,
  selected,
  onClick,
  actions,
  leading,
}: {
  name: React.ReactNode
  info: RowInfo
  badge?: React.ReactNode
  /** 子级行：缩进加在内容上而非行本身，保证选中背景整行拉通。 */
  indent?: boolean
  selected: boolean
  onClick: () => void
  actions: React.ReactNode | null
  leading?: React.ReactNode
}) {
  return (
    <div
      onClick={onClick}
      className={
        'group relative flex h-[52px] w-full cursor-pointer items-center gap-1 rounded-none border-l-2 py-1 pr-2 pl-4 text-left transition-colors ' +
        (selected ? 'border-primary bg-foreground/[0.06]' : 'border-transparent hover:bg-foreground/[0.04]')
      }
    >
      {/* 箭头类 leading：绝对叠加在文字左前方，不参与流布局，
          保证有/无箭头时文字起点完全一致（都从 pl-4 开始） */}
      {leading ? (
        <div className="pointer-events-none absolute top-1/2 left-[2px] -translate-y-1/2">
          {leading}
        </div>
      ) : null}
      <div className={'flex min-w-0 flex-1 flex-col gap-0.5 text-left ' + (indent ? 'pl-3' : '')}>
        <span className="flex min-w-0 items-center truncate text-sm font-medium">{name}</span>
        {(info || badge) && (
          <span
            className={
              'flex min-w-0 items-center gap-1 text-[11px] ' +
              (info !== null && typeof info === 'object' && info.green
                ? 'text-success'
                : 'text-muted-foreground')
            }
          >
            {badge}
            <span className="truncate">
              {info !== null && typeof info === 'object' ? info.text : info}
            </span>
          </span>
        )}
      </div>
      {actions && (
        <div
          onClick={(e) => e.stopPropagation()}
          className={
            'flex shrink-0 items-center gap-0.5 transition-opacity ' +
            (selected ? 'opacity-100' : 'opacity-0 group-hover:opacity-100')
          }
        >
          {actions}
        </div>
      )}
    </div>
  )
}

// ModelRow mirrors ProviderRow's two-line height + vertical centering so
// model rows look identical to provider rows.
function ModelRow({
  name,
  info,
  selected,
  onClick,
  actions,
}: {
  name: React.ReactNode
  info: RowInfo
  selected: boolean
  onClick: () => void
  actions: React.ReactNode | null
}) {
  return (
    <div
      className={
        'group flex h-[52px] w-full items-center gap-1 rounded-none border-l-2 py-1 pr-2 pl-4 text-left transition-colors ' +
        (selected ? 'border-primary bg-foreground/[0.06]' : 'border-transparent hover:bg-foreground/[0.04]')
      }
    >
      <button
        type="button"
        onClick={onClick}
        className="flex min-w-0 flex-1 text-left"
      >
        {info ? (
          <span className="flex min-w-0 flex-col gap-0.5">
            <span className="flex min-w-0 items-center gap-2 truncate text-sm font-medium">
              <AppIcon name="layers" size={12} className="shrink-0 text-muted-foreground" />
              {name}
            </span>
            <span
              className={
                'truncate text-[11px] ' +
                (typeof info === 'object' && info.green
                  ? 'text-success'
                  : 'text-muted-foreground')
              }
            >
              {typeof info === 'object' ? info.text : info}
            </span>
          </span>
        ) : (
          <span className="flex min-h-8 min-w-0 items-center gap-2 truncate text-sm">
            <AppIcon name="layers" size={12} className="shrink-0 text-muted-foreground" />
            <span className="font-medium">{name}</span>
          </span>
        )}
      </button>
      {actions && (
        <div
          className={
            'flex shrink-0 items-center gap-0.5 transition-opacity ' +
            (selected ? 'opacity-100' : 'opacity-0 group-hover:opacity-100')
          }
        >
          {actions}
        </div>
      )}
    </div>
  )
}

// RowMenu renders the single three-dot trigger with a small dropdown
// (修改名字 / 删除 …). Visible on hover or when the row is selected
// (the parent row handles opacity; trigger itself is always rendered).
function RowMenu({
  items,
  onSelect,
}: {
  items: readonly { key: string; label: string; icon: string; destructive?: boolean }[]
  onSelect: (key: string) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          className="h-5 w-5 rounded-none text-muted-foreground hover:text-primary"
          onClick={(e) => e.stopPropagation()}
        >
          <AppIcon name="more_horiz" size={14} />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onClick={(e) => e.stopPropagation()}>
        {items.map((it) => (
          <DropdownMenuItem
            key={it.key}
            variant={it.destructive ? 'destructive' : 'default'}
            onSelect={() => onSelect(it.key)}
          >
            <AppIcon name={it.icon} size={12} />
            {it.label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function IconHoverButton({
  title,
  icon,
  tone,
  disabled,
  onClick,
}: {
  title: string
  icon: string
  tone: 'default' | 'destructive' | 'success'
  disabled: boolean
  onClick: () => void
}) {
  const toneClass =
    tone === 'destructive'
      ? 'text-muted-foreground hover:text-destructive'
      : tone === 'success'
        ? 'text-muted-foreground hover:text-success'
        : 'text-muted-foreground hover:text-primary'
  return (
    <Button
      type="button"
      variant="ghost"
      size="icon-sm"
      title={title}
      disabled={disabled}
      className={"h-5 w-5 rounded-none " + toneClass}
      onClick={(e) => {
        e.stopPropagation()
        onClick()
      }}
    >
      <AppIcon name={icon} size={11} />
    </Button>
  )
}

function computeDiff(
  value: unknown,
  recs: readonly AgentRecommendation[],
): readonly DiffMarker[] {
  const out: DiffMarker[] = []
  const recByKey = new Map(recs.map((r) => [r.key, r]))
  const visited = new Set<string>()

  if (value && typeof value === 'object' && !Array.isArray(value)) {
    for (const key of Object.keys(value)) {
      const rec = recByKey.get(key)
      if (rec) {
        visited.add(key)
        out.push(evaluateMarker(key, (value as Record<string, unknown>)[key], rec))
      }
    }
  }

  // Recommendations for keys that aren't present. 不干预推荐（skip / 无值
  // set）不产生 missing：缺失即无需处理；仅“set 且有推荐值”才算冲突。
  for (const rec of recs) {
    if (visited.has(rec.key)) continue
    if (recActionOf(rec) !== 'set' || rec.recommended === null || rec.recommended === undefined) {
      continue
    }
    out.push({
      path: rec.key,
      status: 'missing',
      recommended: rec.recommended,
      actual: undefined,
    })
  }
  return out
}

// recActionOf 解析推荐操作（缺省 "set"），与后端 RecommendAction 一致。
function recActionOf(rec: AgentRecommendation): 'set' | 'skip' | 'delete' {
  if (rec.action === 'skip' || rec.action === 'delete') return rec.action
  return 'set'
}

function evaluateMarker(key: string, actual: unknown, rec: AgentRecommendation): DiffMarker {
  switch (recActionOf(rec)) {
    case 'skip':
      // 推荐不填、明确不动：无论文件里有没有该字段都是「不干预」。
      return { path: key, status: 'ok', recommended: rec.recommended, actual }
    case 'delete':
      // 仅显式 delete 才视为“应删除”：字段存在即冲突，缺失即无事。
      return actual === undefined
        ? { path: key, status: 'ok', recommended: undefined, actual }
        : { path: key, status: 'mismatch', recommended: undefined, actual }
    default:
      if (rec.recommended === null || rec.recommended === undefined) {
        // recommended 无值 = 不干预，保留用户字段，不算冲突。
        return { path: key, status: 'ok', recommended: null, actual }
      }
      if (deepEqual(rec.recommended, actual)) {
        return { path: key, status: 'ok', recommended: rec.recommended, actual }
      }
      return { path: key, status: 'mismatch', recommended: rec.recommended, actual }
  }
}

function deepEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true
  if (a === null || b === null || a === undefined || b === undefined) return false
  if (typeof a !== typeof b) return false
  if (typeof a === 'object') {
    const aKeys = Object.keys(a as object)
    const bKeys = Object.keys(b as object)
    if (aKeys.length !== bKeys.length) return false
    for (const k of aKeys) {
      if (!deepEqual((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k])) return false
    }
    return true
  }
  return false
}

// extractFromLiveContent pulls the provider's other_fields or the
// model's config out of the liveContent JSON string. It mirrors the
// backend's path walk so the diff view stays in sync with the working
// copy. For the provider scope we strip the `models` subtree so the
// diff display only shows the actual recommendation fields.
function extractFromLiveContent(
  content: string,
  _providers: readonly AgentModelProvider[] | undefined,
  providerId: string | null,
  modelId: string | null,
  scope: 'provider' | 'model',
): unknown {
  if (!providerId) return null
  let parsed: Record<string, unknown>
  try {
    parsed = JSON.parse(content) as Record<string, unknown>
  } catch {
    return null
  }
  const providerObj = readPath(parsed, ['models', 'providers', providerId])
    ?? readPath(parsed, ['provider', providerId])
    ?? readPath(parsed, ['providers', providerId])
  if (!providerObj || typeof providerObj !== 'object') return null
  if (scope === 'model') {
    if (!modelId) return null
    const models = readPath(providerObj as Record<string, unknown>, ['models'])
    if (!models || typeof models !== 'object') return null
    return (models as Record<string, unknown>)[modelId] ?? null
  }
  const copy: Record<string, unknown> = { ...(providerObj as Record<string, unknown>) }
  delete copy.models
  return copy
}

function readPath(obj: Record<string, unknown>, segments: readonly string[]): unknown {
  let cur: unknown = obj
  for (const seg of segments) {
    if (!cur || typeof cur !== 'object') return null
    cur = (cur as Record<string, unknown>)[seg]
  }
  return cur
}

// protocolMatchesConditions reports whether any OR-branch of a protocol
// matches the provider's config fields (provider-level gjson paths).
function protocolMatchesConditions(
  providerFields: unknown,
  protocol: AgentProtocol,
): boolean {
  if (!protocol.conditions || protocol.conditions.length === 0) return false
  if (!providerFields || typeof providerFields !== 'object') return false
  for (const cond of protocol.conditions) {
    const field = cond.field.trim()
    if (!field) continue
    const val = readPath(providerFields as Record<string, unknown>, field.split('.'))
    const actual = val === null || val === undefined ? '' : String(val)
    const want = cond.value.trim()
    switch (cond.op) {
      case 'equals':
        if (actual === want) return true
        break
      case 'not_equals':
        if (actual !== want) return true
        break
      case 'contains':
        if (actual.includes(want)) return true
        break
      case 'not_contains':
        if (!actual.includes(want)) return true
        break
    }
  }
  return false
}

// providerRootOfContent detects whether the config file keeps providers
// under "provider" (opencode) or "models.providers" (openclaw) and
// returns the segments to the provider map plus the leaf path to write.
function providerRootOfContent(parsed: Record<string, unknown>): readonly string[] | null {
  if (parsed.provider && typeof parsed.provider === 'object') return ['provider']
  if (parsed.providers && typeof parsed.providers === 'object') return ['providers']
  if (parsed.models && typeof parsed.models === 'object') {
    const models = parsed.models as Record<string, unknown>
    if (models.providers && typeof models.providers === 'object') return ['models', 'providers']
  }
  return null
}

// extractProviderBlockFromContent 取出整文件 content 中某个 provider 的完整
// 块（provider 字段 + models），供预览差异按 provider 片段与 JsonEditor 对齐。
function extractProviderBlockFromContent(content: string, providerId: string): string {
  try {
    const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
    const root = providerRootOfContent(parsed)
    if (root) {
      let cur: Record<string, unknown> = parsed
      for (const seg of root) {
        const next = cur[seg]
        if (!next || typeof next !== 'object' || Array.isArray(next)) return content
        cur = next as Record<string, unknown>
      }
      const block = (cur as Record<string, unknown>)[providerId]
      if (block && typeof block === 'object') return JSON.stringify(block, null, 2)
    }
  } catch {
    // fall back to the raw content
  }
  return content
}

// renameProviderInContent re-keys a provider within the live content,
// preserving the provider object verbatim under the new id.
function renameProviderInContent(
  content: string,
  oldId: string,
  newId: string,
  summary: AgentModelSummary | null,
): string {
  void summary
  const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
  const root = providerRootOfContent(parsed)
  if (!root) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootUnrecognized'))
  let cur: Record<string, unknown> = parsed
  for (const seg of root) {
    const next = cur[seg]
    if (!next || typeof next !== 'object' || Array.isArray(next)) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootInvalid', { segment: seg }))
    cur = next as Record<string, unknown>
  }
  const map = cur as Record<string, unknown>
  if (!(oldId in map)) throw new Error(i18n.t('agentConfig:jsonErrors.providerMissing', { id: oldId }))
  if (newId in map) throw new Error(i18n.t('agentConfig:jsonErrors.providerExists', { id: newId }))
  map[newId] = map[oldId]
  delete map[oldId]
  return JSON.stringify(parsed)
}

// deleteProviderFromContent removes a provider key from the live content.
function deleteProviderFromContent(
  content: string,
  id: string,
  summary: AgentModelSummary | null,
): string {
  void summary
  const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
  const root = providerRootOfContent(parsed)
  if (!root) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootUnrecognized'))
  let cur: Record<string, unknown> = parsed
  for (const seg of root) {
    const next = cur[seg]
    if (!next || typeof next !== 'object' || Array.isArray(next)) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootInvalid', { segment: seg }))
    cur = next as Record<string, unknown>
  }
  const map = cur as Record<string, unknown>
  if (!(id in map)) throw new Error(i18n.t('agentConfig:jsonErrors.providerMissing', { id }))
  delete map[id]
  return JSON.stringify(parsed)
}

// findModelsContainer returns the provider's models container, supporting
// both the object-map shape ({modelId: cfg}) and the array shape
// ([{id, ...}]). Returns the provider object (for mutation) + how to
// interpret it.
function modelsContainerOf(
  parsed: Record<string, unknown>,
  providerId: string,
): { container: unknown; provider: Record<string, unknown> } {
  const root = providerRootOfContent(parsed)
  if (!root) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootUnrecognized'))
  let cur: Record<string, unknown> = parsed
  for (const seg of root) {
    const next = cur[seg]
    if (!next || typeof next !== 'object' || Array.isArray(next)) throw new Error(i18n.t('agentConfig:jsonErrors.providerRootInvalid', { segment: seg }))
    cur = next as Record<string, unknown>
  }
  const provider = cur[providerId] as Record<string, unknown> | undefined
  if (!provider || typeof provider !== 'object' || Array.isArray(provider)) {
    throw new Error(i18n.t('agentConfig:jsonErrors.providerMissing', { id: providerId }))
  }
  const models = provider.models
  if (models === undefined || models === null) throw new Error(i18n.t('agentConfig:jsonErrors.providerNoModels', { id: providerId }))
  return { container: models, provider }
}

// renameModelInContent re-keys a model inside its provider's models. For
// the object-map shape the key is renamed; for the array shape the id / 
// name field is updated in place.
function renameModelInContent(content: string, providerId: string, oldId: string, newId: string): string {
  const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
  const { container } = modelsContainerOf(parsed, providerId)
  if (Array.isArray(container)) {
    const target = container.find((m) => {
      const mr = m as Record<string, unknown>
      return mr.id === oldId || mr.name === oldId
    }) as Record<string, unknown> | undefined
    if (!target) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: oldId }))
    if (target.id === oldId) target.id = newId
    else if (target.name === oldId) target.name = newId
    return JSON.stringify(parsed)
  }
  const map = container as Record<string, unknown>
  if (!(oldId in map)) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: oldId }))
  if (newId in map) throw new Error(i18n.t('agentConfig:jsonErrors.modelExists', { id: newId }))
  map[newId] = map[oldId]
  delete map[oldId]
  return JSON.stringify(parsed)
}

// deleteModelFromContent removes a model from its provider's models
// (object key or array element).
function deleteModelFromContent(content: string, providerId: string, modelId: string): string {
  const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
  const { container } = modelsContainerOf(parsed, providerId)
  if (Array.isArray(container)) {
    const idx = container.findIndex((m) => {
      const mr = m as Record<string, unknown>
      return mr.id === modelId || mr.name === modelId
    })
    if (idx < 0) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: modelId }))
    container.splice(idx, 1)
    return JSON.stringify(parsed)
  }
  const map = container as Record<string, unknown>
  if (!(modelId in map)) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: modelId }))
  delete map[modelId]
  return JSON.stringify(parsed)
}

// ── 平铺模型结构（接管规则 provider 路径留空）的读写辅助 ──
// 规则里的 model 路径把模型容器指到文件里的位置；路径未命中而文件根是数组
// （WorkBuddy 当前版本直接写顶层数组）时，容器就是根数组。

function flatContainerSegments(modelPath: string): readonly string[] {
  const trimmed = (modelPath ?? '').trim()
  if (trimmed === '' || trimmed === '@this') return []
  return trimmed.split('.').filter((s) => s !== '')
}

function flatModelsContainer(parsed: unknown, modelPath: string): unknown {
  let cur: unknown = parsed
  for (const seg of flatContainerSegments(modelPath)) {
    if (!cur || typeof cur !== 'object' || Array.isArray(cur)) {
      cur = undefined
      break
    }
    cur = (cur as Record<string, unknown>)[seg]
  }
  // 裸数组文件：路径未命中但根是数组 → 容器就是根数组。
  if ((cur === undefined || cur === null) && Array.isArray(parsed)) return parsed
  return cur
}

// setFlatContainer 把容器写回 model 路径；路径为空（容器就是文件根）
// 时直接返回容器本身。
function setFlatContainer(root: unknown, modelPath: string, container: unknown): unknown {
  const segs = flatContainerSegments(modelPath)
  if (segs.length === 0) return container
  const base: Record<string, unknown> = isRecord(root) ? root : {}
  let cur = base
  for (let i = 0; i < segs.length - 1; i++) {
    const next = cur[segs[i]]
    if (!isRecord(next)) cur[segs[i]] = {}
    cur = cur[segs[i]] as Record<string, unknown>
  }
  cur[segs[segs.length - 1]] = container
  return base
}

function flatModelId(item: unknown, index: number): string {
  if (isRecord(item)) {
    if (typeof item.id === 'string' && item.id !== '') return item.id
    if (typeof item.name === 'string' && item.name !== '') return item.name
  }
  return String(index)
}

// flatModelsFromContent 从整份文件内容解出平铺模型列表；容器形状不可识别
// 时返回 null（调用方退回后端 summary）。
function flatModelsFromContent(content: string, modelPath: string): readonly AgentModelEntry[] | null {
  try {
    const parsed = JSON.parse(stripJsoncComments(content)) as unknown
    const container = flatModelsContainer(parsed, modelPath)
    if (Array.isArray(container)) {
      return container.map((item, i) => ({ id: flatModelId(item, i), config: item }))
    }
    if (isRecord(container)) {
      return Object.entries(container).map(([id, cfg]) => ({ id, config: cfg }))
    }
    return null
  } catch {
    return null
  }
}

function renameFlatModelInContent(content: string, modelPath: string, oldId: string, newId: string): string {
  const parsed = JSON.parse(stripJsoncComments(content)) as unknown
  const container = flatModelsContainer(parsed, modelPath)
  if (Array.isArray(container)) {
    const idx = container.findIndex((m, i) => flatModelId(m, i) === oldId)
    if (idx < 0) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: oldId }))
    let target = container[idx]
    if (!isRecord(target)) {
      target = {}
      container[idx] = target
    }
    const rec = target as Record<string, unknown>
    if (rec.id === oldId || typeof rec.id !== 'string' || rec.id === '') rec.id = newId
    else rec.name = newId
    return JSON.stringify(parsed)
  }
  if (isRecord(container)) {
    if (!(oldId in container)) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: oldId }))
    if (newId in container) throw new Error(i18n.t('agentConfig:jsonErrors.modelExists', { id: newId }))
    container[newId] = container[oldId]
    delete container[oldId]
    return JSON.stringify(parsed)
  }
  throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: oldId }))
}

function deleteFlatModelFromContent(content: string, modelPath: string, modelId: string): string {
  const parsed = JSON.parse(stripJsoncComments(content)) as unknown
  const container = flatModelsContainer(parsed, modelPath)
  if (Array.isArray(container)) {
    const idx = container.findIndex((m, i) => flatModelId(m, i) === modelId)
    if (idx < 0) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: modelId }))
    container.splice(idx, 1)
    return JSON.stringify(parsed)
  }
  if (isRecord(container)) {
    if (!(modelId in container)) throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: modelId }))
    delete container[modelId]
    return JSON.stringify(parsed)
  }
  throw new Error(i18n.t('agentConfig:jsonErrors.modelMissing', { id: modelId }))
}

// wrapFlatModel 把右侧编辑器里的单模型片段写回整份文件（liveContent）：
// 按 id 在容器里替换或追加，容器形状（根数组 / 路径下的数组或对象 map）
// 保持不变。
function wrapFlatModel(modelId: string, edited: string, summary: AgentModelSummary, base: string | null): string {
  const modelPath = summary.json_paths?.model ?? ''
  let root: unknown = null
  if (base && base.trim() !== '') {
    try {
      root = JSON.parse(stripJsoncComments(base)) as unknown
    } catch {
      root = null
    }
  }
  if (!isRecord(root) && !Array.isArray(root)) {
    root = setFlatContainer({}, modelPath, summary.models.map((m) => m.config))
  }
  let editedValue: unknown
  try {
    editedValue = JSON.parse(edited)
  } catch {
    editedValue = edited
  }
  const existing = flatModelsContainer(root, modelPath)
  let next: unknown
  if (Array.isArray(existing)) {
    const list = existing.slice()
    const idx = list.findIndex((m, i) => flatModelId(m, i) === modelId)
    const entry: Record<string, unknown> = isRecord(editedValue) ? { ...editedValue } : { value: editedValue }
    if (typeof entry.id !== 'string' || entry.id === '') entry.id = modelId
    if (idx >= 0) list[idx] = entry
    else list.push(entry)
    next = list
  } else {
    const map: Record<string, unknown> = isRecord(existing) ? { ...existing } : {}
    const newId = isRecord(editedValue) && typeof editedValue.id === 'string' && editedValue.id !== ''
      ? editedValue.id
      : modelId
    delete map[modelId]
    map[newId] = editedValue
    next = map
  }
  // 容器就是文件根（裸数组 / 裸对象）时直接写回根，保持文件形状。
  if (Array.isArray(root) || flatContainerSegments(modelPath).length === 0) {
    return JSON.stringify(next)
  }
  return JSON.stringify(setFlatContainer(root, modelPath, next))
}

// parseWorkingProviderList derives the current provider list from a
// staged liveContent document (after delete/rename previews), preserving
// model ids/config from liveContent where present and filling gaps from
// the summary. Returns null when the live content can't be parsed.
function parseWorkingProviderList(
  content: string,
  summary: AgentModelSummary | null,
): readonly AgentModelProvider[] | null {
  try {
  const parsed = JSON.parse(stripJsoncComments(content)) as Record<string, unknown>
    const root = providerRootOfContent(parsed)
    if (!root) return null
    let container: Record<string, unknown> = parsed
    for (const seg of root) {
      const next = container[seg]
      if (!next || typeof next !== 'object' || Array.isArray(next)) return null
      container = next as Record<string, unknown>
    }
    const byId = new Map((summary?.providers ?? []).map((p) => [p.provider_id, p]))
    const modelLeaf = lastPathSegment((summary?.json_paths?.model ?? 'models') || 'models')
    const out: AgentModelProvider[] = []
    for (const id of Object.keys(container)) {
      const prov = container[id] as Record<string, unknown>
      const modelsRaw = prov?.[modelLeaf]
      const models: { id: string; config: unknown }[] = []
      if (Array.isArray(modelsRaw)) {
        modelsRaw.forEach((m, i) => {
          const mr = m as Record<string, unknown>
          const mid = typeof mr.id === 'string' ? mr.id : typeof mr.name === 'string' ? String(mr.name) : String(i)
          models.push({ id: mid, config: m })
        })
      } else if (modelsRaw && typeof modelsRaw === 'object') {
        for (const mid of Object.keys(modelsRaw as Record<string, unknown>)) {
          models.push({ id: mid, config: (modelsRaw as Record<string, unknown>)[mid] })
        }
      }
      const prev = byId.get(id)
      const merged: AgentModelProvider = {
        provider_id: id,
        other_fields: prev?.other_fields ?? null,
        models: models.length > 0 ? models : (prev?.models ?? []),
      }
      out.push(merged)
    }
    return out
  } catch {
    return null
  }
}

// lastPathSegment returns the trailing key of a dotted path so the
// caller can locate the models container leaf ("provider.{id}.models").
function lastPathSegment(path: string): string {
  if (!path) return 'models'
  const i = path.lastIndexOf('.')
  return i >= 0 ? path.slice(i + 1) : path
}

// wrapRootScope rebuilds a full file content string from summary +
// the edited scope value, so we always have a complete document in
// liveContent (the save endpoint writes the whole file in one go).
// Falls back to the previously-staged liveContent when scope/ids are
// not yet resolved.
function wrapRootScope(
  scope: 'provider' | 'model',
  edited: string,
  summary: AgentModelSummary | null,
  providerId: string | null,
  modelId: string | null,
  rawContent?: string | null,
): string {
  if (!summary || !providerId) return edited
  // Base the edit on the real file when we have it, so unrelated top-level
  // keys ($schema, mcp, plugin, …) survive the round-trip and are never
  // dropped on save. Only fall back to a root rebuilt from the summary when
  // the raw content is missing or its provider root can't be located.
  let root: Record<string, unknown> | null = null
  if (rawContent && rawContent.trim() !== '') {
    try {
      const parsed = JSON.parse(stripJsoncComments(rawContent)) as Record<string, unknown>
      if (providerRootOfContent(parsed)) root = parsed
    } catch {
      root = null
    }
  }
  if (!root) root = currentActualContent(summary, rawContent) as Record<string, unknown>
  const providerMapContainer =
    root.providers && typeof root.providers === 'object'
      ? (root.providers as Record<string, unknown>)
      : root.models && typeof root.models === 'object'
        ? ((root.models as Record<string, unknown>).providers ?? {}) as Record<string, unknown>
        : (root.provider ?? {}) as Record<string, unknown>
  const provider = (providerMapContainer[providerId] ?? {}) as Record<string, unknown>
  let parsed: unknown
  try {
    parsed = JSON.parse(edited)
  } catch {
    parsed = edited
  }
  // openclaw 模板声明 models_container="array"：保存时把 models 子树改写成
  // [{id, ...cfg}] 数组，而不是默认的对象 map，否则 openclaw 启动会因
  // schema 校验失败而崩溃。
  const useArray = summary.json_paths?.models_container === 'array'
  if (scope === 'provider') {
    const next = { ...(parsed as Record<string, unknown>) }
    next.models = modelsForShape(provider.models, useArray)
    providerMapContainer[providerId] = next
  } else if (scope === 'model' && modelId) {
    const next = { ...(parsed as Record<string, unknown>) }
    next.models = upsertModelById(provider.models, modelId, parsed, useArray)
    providerMapContainer[providerId] = next
  }
  return JSON.stringify(root)
}

// modelsForShape re-emits an existing models subtree in the shape the
// rule declares (array or object map). Unknown / undefined input
// becomes an empty container of the right shape.
function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function modelsForShape(
  existing: unknown,
  asArray: boolean,
): Record<string, unknown> | unknown[] {
  if (asArray) {
    if (Array.isArray(existing)) {
      return existing.map((item) => (isRecord(item) ? item : {}))
    }
    if (isRecord(existing)) {
      return Object.entries(existing).map(([id, cfg]) => {
        const base: Record<string, unknown> = { id, name: id }
        if (isRecord(cfg)) Object.assign(base, cfg)
        if (!('id' in base)) base.id = id
        return base
      })
    }
    return []
  }
  if (isRecord(existing)) {
    const out: Record<string, unknown> = {}
    if (Array.isArray(existing)) {
      for (const item of existing) {
        if (!isRecord(item)) continue
        const id = typeof item.id === 'string' ? item.id : ''
        if (id === '') continue
        out[id] = stripIdLikeKeys(item, id)
      }
      return out
    }
    return existing
  }
  return {}
}

// upsertModelById replaces (or inserts) a model entry in either shape,
// keeping the rest of the list intact.
function upsertModelById(
  existing: unknown,
  modelId: string,
  parsed: unknown,
  asArray: boolean,
): Record<string, unknown> | unknown[] {
  const edited = isRecord(parsed) ? parsed : {}
  if (asArray) {
    const list = Array.isArray(existing) ? existing.slice() : []
    const idx = list.findIndex((item) => isRecord(item) && item.id === modelId)
    const base: Record<string, unknown> = { id: modelId, name: modelId, ...edited }
    if (!('id' in base)) base.id = modelId
    if (idx >= 0) {
      list[idx] = base
    } else {
      list.push(base)
    }
    return list
  }
  const map: Record<string, unknown> = {}
  if (Array.isArray(existing)) {
    for (const item of existing) {
      if (!isRecord(item)) continue
      const id = typeof item.id === 'string' ? item.id : ''
      if (id === '') continue
      map[id] = stripIdLikeKeys(item, id)
    }
  } else if (isRecord(existing)) {
    Object.assign(map, existing)
  }
  map[modelId] = edited
  return map
}

// stripIdLikeKeys drops the `id` and `name` keys that the array form
// carries as siblings of the cfg, so the object-map form does not
// duplicate them inside the cfg body.
function stripIdLikeKeys(item: Record<string, unknown>, fallback: string): Record<string, unknown> {
  const out: Record<string, unknown> = { ...item }
  if (out.id === fallback) delete out.id
  if (out.name === fallback) delete out.name
  return out
}

// JsonEditor renders a syntax-highlighted (colored) JSON editor built
// from a transparent textarea layered over a highlighted <pre>, with a
// plain line-number gutter. Errors parsing typed text surface as a red
// border without dropping the user's keystrokes.
// `focusLine` (0-based) is the first line of a value block (e.g. the
// selected model's `"id": {` line): the editor scrolls it to the top
// and highlights the whole brace block; any editing dims the highlight
// until focusLine changes again.
const LINE_HEIGHT = 18 // text-xs (12px) * leading-[1.5]

// focusLineForKey returns the 0-based line that starts the block for `key`
// inside a serialized snippet: `"<key>":` for JSON, the matching mapping key
// or `- id: <key>` list item for YAML. null when the key isn't present.
function focusLineForKey(text: string, key: string, format: AgentConfigFormat = 'json'): number | null {
  if (!text) return null
  if (format === 'yaml') return focusLineForKeyYaml(text, key)
  const idx = text.indexOf(`"${key}":`)
  if (idx === -1) return null
  return Math.max(0, text.slice(0, idx).split('\n').length - 1)
}

// focusLineForKeyYaml looks for the model item (`- id: <key>`) first, then a
// plain mapping key. Model ids may carry dots / dashes, so the search is a
// literal match against the scalar.
function focusLineForKeyYaml(text: string, key: string): number | null {
  const escaped = key.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const itemRe = new RegExp(`^\\s*-\\s+(?:id|name)\\s*:\\s*["']?${escaped}["']?\\s*$`)
  const keyRe = new RegExp(`^\\s*["']?${escaped}["']?\\s*:`)
  const lines = text.split('\n')
  for (let i = 0; i < lines.length; i++) {
    if (itemRe.test(lines[i])) return i
  }
  for (let i = 0; i < lines.length; i++) {
    if (keyRe.test(lines[i])) return i
  }
  return null
}

// braceEndLine returns the last line index of the brace block that
// starts at startLine (the line of `"key": {`), skipping braces inside
// string literals so values like "a{}b" don't break the scan.
function braceEndLine(text: string, startLine: number): number {
  const lines = text.split('\n')
  let depth = 0
  let inString = false
  let escaped = false
  for (let i = startLine; i < lines.length; i++) {
    const line = lines[i]
    for (let ci = 0; ci < line.length; ci++) {
      const ch = line[ci]
      if (inString) {
        if (escaped) escaped = false
        else if (ch === '\\') escaped = true
        else if (ch === '"') inString = false
        continue
      }
      if (ch === '"') {
        inString = true
        continue
      }
      if (ch === '{') depth++
      else if (ch === '}') {
        depth--
        if (depth === 0) return i
      }
    }
  }
  return lines.length - 1
}

// yamlBlockEndLine returns the last line index of the YAML block that starts
// at startLine: everything indented deeper than the starting line, plus the
// remaining keys of a `- key:` list item. Dedent to the starting column ends
// the block.
function yamlBlockEndLine(text: string, startLine: number): number {
  const lines = text.split('\n')
  const start = lines[startLine] ?? ''
  const indent = start.length - start.trimStart().length
  const isItem = /^\s*-\s/.test(start)
  let end = startLine
  for (let i = startLine + 1; i < lines.length; i++) {
    const line = lines[i]
    if (line.trim() === '') {
      end = i
      continue
    }
    const lineIndent = line.length - line.trimStart().length
    if (lineIndent < indent) break
    if (lineIndent === indent) {
      // Sibling mapping key ends the block; another `- ` item does too.
      if (!isItem || /^\s*-\s/.test(line)) break
    }
    end = i
  }
  return end
}

function JsonEditor({
  value,
  onChange,
  readonly = false,
  focusLine = null,
  format = 'json',
}: {
  value: unknown
  onChange?: (text: string) => void
  readonly?: boolean
  focusLine?: number | null
  /** 片段格式：接管文件是 YAML 时按 YAML 呈现 / 高亮，且不做 JSON 校验。 */
  format?: AgentConfigFormat
}) {
  const { t } = useTranslation('agentConfig')
  const yaml = format === 'yaml'
  const initial = useMemo(() => stringifyConfigValue(value, format), [value, format])
  const [text, setText] = useState(initial)
  const [error, setError] = useState<string | null>(null)
  const [dimmed, setDimmed] = useState(false)
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const gutterRef = useRef<HTMLDivElement>(null)
  const preRef = useRef<HTMLPreElement>(null)

  // When the upstream value changes (provider switch, recommendations
  // apply), reset the editor to the new current state.
  useEffect(() => {
    setText(initial)
    setError(null)
  }, [initial])

  // 左侧切换模型 → 重新聚焦：恢复高亮并滚动该块到顶。
  useEffect(() => {
    setDimmed(false)
  }, [focusLine])

  // 聚焦块滚动：将首行放在编辑区顶部，滚动条与 gutter/pre 联动。
  useEffect(() => {
    if (focusLine === null || focusLine === undefined) return
    const ta = textareaRef.current
    if (!ta) return
    ta.scrollTop = Math.max(0, focusLine * LINE_HEIGHT)
    if (gutterRef.current) gutterRef.current.scrollTop = ta.scrollTop
    if (preRef.current) {
      preRef.current.scrollTop = ta.scrollTop
      preRef.current.scrollLeft = ta.scrollLeft
    }
  }, [focusLine])

  const lines = useMemo(() => text.split('\n'), [text])

  // 高亮范围 = [首行, 块末行]（JSON 按花括号、YAML 按缩进）；编辑后熄灭。
  const focusExtent = useMemo(() => {
    if (focusLine === null || focusLine === undefined || dimmed) return null
    const end = yaml ? yamlBlockEndLine(text, focusLine) : braceEndLine(text, focusLine)
    return [focusLine, end] as const
  }, [focusLine, text, dimmed, yaml])

  return (
    <div className="flex h-full min-h-0 flex-col gap-1">
      <div className="relative min-h-0 flex-1 overflow-hidden">
        {/* 行号 gutter：与 textarea 同字体同 leading，滚动联动 */}
        <div
          ref={gutterRef}
          aria-hidden
          className="absolute top-0 left-0 z-20 h-full w-8 overflow-hidden border-r border-border bg-muted/30 font-mono text-[10px] leading-[1.5] select-none"
        >
          {Array.from({ length: lines.length }, (_, i) => (
            <div
              key={i}
              className="flex h-[18px] items-center justify-center text-muted-foreground"
            >
              {i + 1}
            </div>
          ))}
        </div>
        {/* 语法着色层：逐行渲染（高亮整个被聚焦的块），与 textarea 完全对齐 */}
        <pre
          ref={preRef}
          aria-hidden
          className={
            'pointer-events-none absolute inset-0 z-0 m-0 overflow-hidden bg-transparent px-0 py-0 pl-9 font-mono text-xs leading-[1.5] whitespace-pre break-words ' +
            (yaml ? 'text-foreground' : 'text-transparent')
          }
        >
          {lines.map((line, i) => (
            <div
              key={i}
              className={focusExtent && i >= focusExtent[0] && i <= focusExtent[1] ? 'bg-muted-foreground/10' : undefined}
            >
              {line === '' ? '\u00A0' : yaml ? <YamlTokens text={line} /> : <JsonTokens text={line} />}
            </div>
          ))}
        </pre>
        <Textarea
          ref={textareaRef}
          value={text}
          readOnly={readonly}
          onChange={(e) => {
            const v = e.target.value
            setText(v)
            setDimmed(true)
            // YAML 片段不做 JSON 校验（拦截会阻止把合法 YAML 写回）。
            if (yaml) {
              setError(null)
              onChange?.(v)
              return
            }
            try {
              JSON.parse(v)
              setError(null)
              onChange?.(v)
            } catch (err) {
              setError(err instanceof Error ? err.message : t('errors.parseJson'))
            }
          }}
          onFocus={() => { if (!readonly) setDimmed(true) }}
          onScroll={(e) => {
            const el = e.currentTarget
            if (gutterRef.current) gutterRef.current.scrollTop = el.scrollTop
            if (preRef.current) {
              preRef.current.scrollTop = el.scrollTop
              preRef.current.scrollLeft = el.scrollLeft
            }
          }}
          className={
            'relative z-10 h-full min-h-[120px] resize-none overflow-auto px-0 py-0 pl-9 font-mono text-xs leading-[1.5] whitespace-pre break-words bg-transparent text-transparent caret-foreground selection:bg-primary/30 ' +
            (error ? 'border-destructive focus-visible:ring-destructive' : '')
          }
          spellCheck={false}
        />
      </div>
      {error && (
        <p className="text-[11px] text-destructive">{error}</p>
      )}
    </div>
  )
}

// DiffView renders a single-column, VSCode-style unified diff of two JSON
// texts: the current file vs. the "after applying everything" result
// produced by 预览差异. Removed lines are marked red with a "-", added
// lines green with a "+"; old/new line numbers sit in the gutter so the
// reading feel matches an editor diff view. unsetModels lists the
// provider/models whose reference supplier is missing or stale — shown as
// a grey note (matching the "从 models.dev 同步模型配置" column header
// wording) so the user knows those model fields were not applied.
function DiffView({
  before,
  after,
  unsetModels,
  onInteract,
}: {
  before: string
  after: string
  unsetModels?: readonly { provider: string; model: string; stale: boolean }[]
  /** 用户在 diff 中点击任一行（尝试编辑）时回调；oldNo 是 before 侧行号（1-based，可为 null）。 */
  onInteract?: (oldNo: number | null) => void
}) {
  const { t } = useTranslation('agentConfig')
  const pretty = (text: string): string => {
    try {
      return JSON.stringify(JSON.parse(text), null, 2)
    } catch {
      return text
    }
  }
  const groups = useMemo(() => diffLines(pretty(before), pretty(after)), [before, after])

  // 逐行构造：unified diff，保留旧/新行号供 gutter 显示。
  interface Row {
    kind: 'same' | 'del' | 'add'
    oldNo: number | null
    newNo: number | null
    text: string | null
  }
  const rows = useMemo<Row[]>(() => {
    let bi = 0
    let ai = 0
    const out: Row[] = []
    const valueLines = (v: string) => v.split('\n').slice(0, -1) // drop trailing "" from diffLines
    for (const part of groups as Change[]) {
      const lines = valueLines(part.value)
      if (part.removed) {
        for (const l of lines) {
          out.push({ kind: 'del', oldNo: bi + 1, newNo: null, text: l })
          bi++
        }
      } else if (part.added) {
        for (const l of lines) {
          out.push({ kind: 'add', oldNo: null, newNo: ai + 1, text: l })
          ai++
        }
      } else {
        for (let i = 0; i < lines.length; i++) {
          out.push({ kind: 'same', oldNo: bi + 1, newNo: ai + 1, text: lines[i] })
          bi++
          ai++
        }
      }
    }
    return out
  }, [groups])

  const gutter = (no: number | null) => (
    <div className={'w-10 shrink-0 px-1 text-right font-mono text-[10px] leading-[1.5] select-none ' + (no === null ? 'text-transparent' : 'text-muted-foreground/70')}>
      {no ?? '\u00A0'}
    </div>
  )

  const lineClass = (kind: Row['kind']) =>
    kind === 'del'
      ? 'bg-destructive/10'
      : kind === 'add'
        ? 'bg-emerald-500/10'
        : undefined

  const marker = (kind: Row['kind']) => (kind === 'del' ? '−' : kind === 'add' ? '+' : ' ')

  return (
    <div className="flex h-full min-h-0 flex-col">
      {unsetModels && unsetModels.length > 0 && (
        <div className="max-h-[30%] overflow-auto border-b border-border bg-muted/30 px-2 py-1.5 text-[10px] text-muted-foreground">
          <div className="mb-1 font-medium text-foreground/70">{t('columns.syncFromModelsDev')}</div>
          <ul className="space-y-0.5">
            {unsetModels.slice(0, 20).map((u, i) => (
              <li key={i}>
                <span className="font-mono">{u.provider}/{u.model}</span>
                <span className="mx-1">·</span>
                <span>{u.stale ? t('diffView.staleSupplier') : t('diffView.unsetSupplier')}</span>
              </li>
            ))}
            {unsetModels.length > 20 && (
              <li className="text-muted-foreground/70">{t('diffView.andMoreModels', { count: unsetModels.length })}</li>
            )}
          </ul>
        </div>
      )}
      <div className="flex items-center border-b border-border bg-muted/40 px-2 py-1 text-[10px] text-muted-foreground">
        <span>{t('diffView.beforeAfter', { count: rows.filter((r) => r.kind !== 'same').length })}</span>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {rows.map((r, i) => (
          <div
            key={i}
            onClick={() => onInteract?.(r.oldNo)}
            className={
              'flex items-stretch font-mono text-[11px] leading-[1.5] whitespace-pre break-words cursor-pointer ' +
              (lineClass(r.kind) ?? 'hover:bg-muted/40')
            }
          >
            {gutter(r.oldNo)}
            {gutter(r.newNo)}
            <div className={'w-5 shrink-0 text-center select-none ' + (r.kind === 'del' ? 'text-destructive' : r.kind === 'add' ? 'text-emerald-500' : 'text-muted-foreground/50')}>
              {marker(r.kind)}
            </div>
            <div className="min-w-0 flex-1 px-2 py-0">
              {(r.text ?? '').trimEnd() || '\u00A0'}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}

// currentActualContent rebuilds the live JSON from the loaded
// summary — used when the user has no liveContent yet but triggers a
// single-field apply, so we have a fresh base to mutate.
function currentActualContent(
  summary: AgentModelSummary | null,
  rawContent?: string | null,
): Record<string, unknown> {
  const out: Record<string, unknown> = {}

  // Detect the real root shape from the raw file when available: opencode
  // v1 uses "provider", opencode v2 uses "providers", openclaw uses
  // "models.providers". Building from the wrong shape corrupts the file on save.
  let rootKey: string = 'provider'
  if (rawContent && rawContent.trim() !== '') {
    try {
      const parsed = JSON.parse(rawContent) as Record<string, unknown>
      if (parsed.providers && typeof parsed.providers === 'object') {
        rootKey = 'providers'
      } else if (parsed.models && typeof parsed.models === 'object') {
        const models = parsed.models as Record<string, unknown>
        if (models.providers && typeof models.providers === 'object') {
          rootKey = 'models'
        }
      }
    } catch {
      // fall through to the default provider shape
    }
  }

  // openclaw 模板声明 models_container="array"：rebuild 出来的 providers
  // 块里 models 子树必须是数组形式（每项带 id / name），不能默认写成对象
  // map，否则 openclaw 启动会因 schema 校验失败崩溃。
  const useArray = summary?.json_paths?.models_container === 'array'

  const providers: Record<string, unknown> = {}
  const summaryProviders = summary?.providers ?? []
  for (const p of summaryProviders) {
    const other = (p.other_fields ?? {}) as Record<string, unknown>
    const cfgById: Record<string, unknown> = {}
    for (const m of p.models) {
      cfgById[m.id] = (m.config ?? {}) as unknown
    }
    let models: unknown
    if (useArray) {
      models = p.models.map((m) => ({
        id: m.id,
        name: m.id,
        ...((m.config ?? {}) as Record<string, unknown>),
      }))
    } else {
      models = cfgById
    }
    providers[p.provider_id] = { ...other, models }
  }

  if (rootKey === 'provider') {
    out.provider = providers
    return out
  }
  if (rootKey === 'providers') {
    out.providers = providers
    return out
  }
  const modelsObj: Record<string, unknown> = {}
  modelsObj.providers = providers
  out.models = modelsObj
  return out
}

// stripJsoncComments removes // and /* */ comments so JSON.parse can
// read JSONC / JSON5 config files; string contents are untouched.
function stripJsoncComments(s: string): string {
  const out: string[] = []
  let inString = false
  let escape = false
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (inString) {
      out.push(c)
      if (escape) {
        escape = false
        continue
      }
      if (c === '\\') {
        escape = true
        continue
      }
      if (c === '"') inString = false
      continue
    }
    if (c === '"') {
      inString = true
      out.push(c)
      continue
    }
    if (c === '/' && s[i + 1] === '/') {
      const end = s.indexOf('\n', i)
      if (end < 0) return out.join('')
      i = end
      continue
    }
    if (c === '/' && s[i + 1] === '*') {
      const end = s.indexOf('*/', i + 2)
      if (end < 0) return out.join('')
      i = end + 1
      continue
    }
    out.push(c)
  }
  return out.join('')
}

function ColumnHeader({
  children,
  action,
}: {
  children: React.ReactNode
  action?: React.ReactNode
}) {
  return (
    <div className="flex items-center justify-between border-b border-border bg-muted/40 px-2 py-1.5 text-xs font-medium text-muted-foreground">
      <span>{children}</span>
      {action ? <span className="flex items-center gap-1">{action}</span> : null}
    </div>
  )
}

function PreviewBanner({ applied }: { applied: number }) {
  const { t } = useTranslation('agentConfig')
  return (
    <div className="flex items-center justify-between gap-2 border-b border-warning/30 bg-warning/10 px-4 py-2 text-xs">
      <div className="flex items-center gap-2 text-warning">
        <AppIcon name="auto_fix_high" size={14} />
        <span>
          {t('previewBanner.changesPrefix')}<strong className="font-semibold">{applied}</strong>{t('previewBanner.changesSuffix', { count: applied })}
        </span>
      </div>
    </div>
  )
}

// ConfirmDiscardDialog pops when the user tries to close the dialog
// while preview changes are still pending. It forces the user to pick
// either to discard the preview or save it before the dialog closes.
function ConfirmDiscardDialog({
  open,
  saving,
  onCancel,
  onDiscard,
}: {
  open: boolean
  saving: boolean
  onCancel: () => void
  onDiscard: () => void
}) {
  const { t } = useTranslation('agentConfig')
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) onCancel() }}>
      <DialogContent width="xs" scrollFooter>
        <DialogHeader>
          <DialogTitle>{t('discard.title')}</DialogTitle>
          <DialogDescription>{t('discard.description')}</DialogDescription>
        </DialogHeader>
        <DialogScrollBody footer={
          <>
            <Button variant="outline" size="sm" onClick={onCancel} disabled={saving}>
              {t('discard.continueEditing')}
            </Button>
            <Button variant="destructive" size="sm" onClick={onDiscard} disabled={saving}>
              {t('discard.confirmExit')}
            </Button>
          </>
        } />
      </DialogContent>
    </Dialog>
  )
}

// ConfirmSyncManagedDialog: 执行「同步到配置文件」前的二次确认。
function ConfirmSyncManagedDialog({
  open,
  pendingCount,
  syncing,
  onCancel,
  onConfirm,
}: {
  open: boolean
  pendingCount: number
  syncing: boolean
  onCancel: () => void
  onConfirm: () => void
}) {
  const { t } = useTranslation('agentConfig')
  return (
    <Dialog open={open} onOpenChange={(next) => { if (!next) onCancel() }}>
      <DialogContent width="xs" scrollFooter>
        <DialogHeader>
          <DialogTitle>{t('syncManaged.title')}</DialogTitle>
          <DialogDescription>
            {t('syncManaged.description')}
            {pendingCount > 0 && t('syncManaged.descriptionCount', { count: pendingCount })}
            {t('syncManaged.descriptionSuffix')}
          </DialogDescription>
        </DialogHeader>
        <DialogScrollBody footer={
          <>
            <Button variant="default" size="sm" onClick={onConfirm} disabled={syncing}>
              {syncing ? <AppIcon name="progress_activity" size={12} className="animate-spin" /> : t('syncManaged.confirm')}
            </Button>
          </>
        } />
      </DialogContent>
    </Dialog>
  )
}

function Placeholder({
  children,
  tone = 'muted',
}: {
  children: React.ReactNode
  tone?: 'muted' | 'error'
}) {
  return (
    <div
      className={
        'p-3 text-xs ' +
        (tone === 'error' ? 'text-destructive' : 'text-muted-foreground')
      }
    >
      {children}
    </div>
  )
}