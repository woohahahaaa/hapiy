import { useDeferredValue, useEffect, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { AppIcon } from '@/components/wooh/AppIcon'
import { Checkbox } from '@/components/wooh/checkbox'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogScrollBody,
  DialogTitle,
} from '@/components/wooh/dialog'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { toast } from '@/components/ui/toast'
import { RemovableTag } from '@/components/wooh/tag'
import { dashboardApi, type AgentConfigFile, type EndpointRuleMap, type ManagedAgentGroup, type ManagedProviderOption, type ManagedProviderView, type Token } from '@/lib/dashboard-api'
import { isModelsDevLab, loadModelsDevModels, providersForModel, resolveModelsDevReference, type ModelsDevModel } from '@/lib/models-dev'
import { deriveManagedEndpointGroups, type ManagedEndpointGroup } from '@/lib/managed-endpoint-groups'

interface ManagedProviderDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  record: AgentConfigFile | null
  editing: ManagedProviderView | null
  onSaved: () => void
}

// lookupEndpoints lists every endpoint a group's stored suffix / model sources
// may sit under: what it used to be (stored) plus what it declares now. The
// endpoint a group generates with can change when a provider's endpoint list
// changes, and the persisted suffix/sources must follow it, not be dropped.
function lookupEndpoints(g: ManagedEndpointGroup): readonly string[] {
  const out: string[] = []
  for (const ep of [...g.storedEndpoints, ...g.declaredEndpoints, ...g.hits, g.endpoint]) {
    if (ep && !out.includes(ep)) out.push(ep)
  }
  return out
}

// 命名后缀默认值：endpoint 原样把斜杠换成下划线（/v1/chat/completions → _v1_chat_completions）。
const defaultSuffixOf = (endpoint: string): string =>
  endpoint === '__none__' ? '' : endpoint.replaceAll('/', '_')

// 令牌下拉空状态的哨兵值：选中它即新建一个名为 hapiy 的令牌并选用。
export const CREATE_TOKEN_SENTINEL = '__create__'

// isCreateTokenValue 判断下拉选中项是否为「点击创建」哨兵。
export function isCreateTokenValue(value: string): boolean {
  return value === CREATE_TOKEN_SENTINEL
}

// createHapiyToken 新建一个名为 hapiy 的接入令牌（下拉「点击创建」使用）。
export function createHapiyToken(): Promise<Token> {
  return dashboardApi.createToken({ name: 'hapiy', quota: null, status: true })
}

export function ManagedProviderDialog({
  open,
  onOpenChange,
  record,
  editing,
  onSaved,
}: ManagedProviderDialogProps) {
  const { t } = useTranslation('agentConfig')
  const [options, setOptions] = useState<readonly ManagedProviderOption[]>([])
  const [endpointRules, setEndpointRules] = useState<EndpointRuleMap>({})
  const [snapshot, setSnapshot] = useState<readonly ModelsDevModel[] | null>(null)
  // models.dev 拉取失败：和「加载中」区分开，避免把已存的参考供应商误标成已失效。
  const [snapshotFailed, setSnapshotFailed] = useState(false)
  const [tokens, setTokens] = useState<readonly Token[]>([])
  const [loading, setLoading] = useState(false)
  const [name, setName] = useState('')
  const [checked, setChecked] = useState<Set<string>>(new Set())
  // 接入 Key（令牌）、BaseURL（留空跟随系统）与来源标记选项。
  const [apiKey, setApiKey] = useState('')
  const [baseUrl, setBaseUrl] = useState('')
  const [autoBaseUrl, setAutoBaseUrl] = useState('')
  const [sourceName, setSourceName] = useState('')
  // 批量套用来源：按所选模式一次性作用到全部 endpoint 分组。
  // suffixByEndpoint / sourceByEndpoint persist user input per endpoint
  // so re-derivation (e.g. after toggling a supplier) keeps their edits.
  const [suffixByEndpoint, setSuffixByEndpoint] = useState<Record<string, string>>({})
  const [sourceByEndpoint, setSourceByEndpoint] = useState<Record<string, Record<string, string>>>({})
  // endpointByEndpoint lets the 未配置 endpoint group accept a manual
  // endpoint that replaces the sentinel on submit.
  const [manualEndpoint, setManualEndpoint] = useState<Record<string, string>>({})
  // endpointByEndpoint：分组声明了多个 endpoint 时下拉切换的选择（键 = 分组
  // 声明端点的第一个）。默认取自动联动的那个（存的那个不在声明里就跟随声明
  // 的第一个），用户切换优先。
  const [endpointByEndpoint, setEndpointByEndpoint] = useState<Record<string, string>>({})
  // 二次确认：是否显示「删除该托管 provider」确认框。
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [deleting, setDeleting] = useState(false)
  // 「点击创建」令牌的进行中标记：创建期间禁用该下拉项，避免重复提交。
  const [creatingToken, setCreatingToken] = useState(false)

  useEffect(() => {
    if (!open || !record) return
    setLoading(true)
    setName('')
    setChecked(new Set())
    setSuffixByEndpoint({})
    setSourceByEndpoint({})
    setManualEndpoint({})
    setEndpointByEndpoint({})
    setApiKey('')
    setBaseUrl('')
    setEndpointRules({})
    setSnapshot(null)
    setSnapshotFailed(false)
    Promise.all([
      dashboardApi.listManagedProviderOptions(record.id),
      // models.dev 只影响「参考供应商」候选；拉不到时按失败态继续（snapshot 保持
      // null），不能让整个托管供应商弹窗因此打不开，也不能当成空快照把已存值
      // 全标成「已失效」。
      loadModelsDevModels().catch(() => null),
      dashboardApi.listTokens({ limit: 1000, offset: 0 }).catch(() => ({ tokens: [] as readonly Token[], total: 0 })),
      dashboardApi.getSettings().catch(() => [] as ReadonlyArray<{ key: string; value: string }>),
    ])
      .then(([{ options, systemBaseUrl: systemBaseUrlFromBackend, endpointRules: rulesFromBackend }, models, tokensRes, settings]) => {
        setOptions(options)
        setEndpointRules(rulesFromBackend)
        setSnapshot(models)
        setSnapshotFailed(models === null)
        setTokens(tokensRes.tokens)
        // 系统 BaseURL：优先取后端暴露的 system_base_url —— 与生成 JSON 用的是
        // 同一个值（systemBaseURLPrefix），隧道/反代改掉请求 Host 也不偏差；
        // 未配置时才退回当前前端域名 + base_url_suffix 设置。
        const suffix = settings.find((s) => s.key === 'base_url_suffix')?.value ?? ''
        const auto = (systemBaseUrlFromBackend.trim() || `${window.location.origin}/${(suffix.trim() || 'proxy')}`).replace(/\/+$/, '')
        setAutoBaseUrl(auto)
        if (editing) {
          setName(editing.name)
          setChecked(new Set(editing.provider_ids))
          setApiKey(editing.api_key)
          // 存量为空（跟随系统）时直接把自动值填进正文，用户可编辑
          setBaseUrl(editing.base_url || auto)
          setSourceName(editing.source_name)
          const suffix: Record<string, string> = {}
          const sources: Record<string, Record<string, string>> = {}
          for (const g of editing.groups) {
            suffix[g.endpoint] = g.suffix
            sources[g.endpoint] = { ...g.model_sources }
          }
          for (const hg of editing.hidden_groups ?? []) {
            suffix[hg.endpoint] = hg.suffix
            sources[hg.endpoint] = { ...hg.model_sources }
          }
          // 手填 endpoint 组恢复：endpoint 无法从当前勾选的供应商派生出来的
          // 分组必然是手动填写的，回填到手动输入框 —— 否则保存过的 endpoint
          // 在重新打开后看起来像丢了（数据其实还在）。
          const checkedIds = new Set(editing.provider_ids)
          const derivable = new Set<string>()
          for (const o of options) {
            if (!checkedIds.has(o.id) || !o.status) continue
            for (const ep of o.endpoints) derivable.add(ep)
          }
          const manualGroup = [...editing.groups, ...(editing.hidden_groups ?? [])]
            .find((g) => g.endpoint && g.endpoint !== '__none__' && !derivable.has(g.endpoint))
          if (manualGroup) {
            setManualEndpoint({ __none__: manualGroup.endpoint })
            suffix['__none__'] = manualGroup.suffix
            sources['__none__'] = { ...manualGroup.model_sources }
          } else {
            // 合并态恢复：手填 endpoint 在保存时并入了某个已有分组（该
            // 分组的 endpoint 可从勾选供应商派生），把它的 endpoint 回填进
            // 手动输入框 —— 否则重开后输入框是空的，看起来像没保存。
            const noEpIds = options
              .filter((o) => checkedIds.has(o.id) && o.status && o.endpoints.length === 0)
              .map((o) => o.id)
            const mergedGroup = noEpIds.length
              ? editing.groups.find((g) => (g.provider_ids ?? []).some((pid) => noEpIds.includes(pid)))
              : undefined
            if (mergedGroup) {
              setManualEndpoint({ __none__: mergedGroup.endpoint })
            }
          }
          setSuffixByEndpoint(suffix)
          setSourceByEndpoint(sources)
        } else {
          // 新建：直接把系统自动值填进正文，用户可编辑
          setBaseUrl(auto)
        }
      })
      .catch((err) => toast.error(err instanceof Error ? err.message : t('errors.loadFailed')))
      .finally(() => setLoading(false))
  }, [open, record, editing])

  // 已保存的分组（含隐藏的）：分组按后端的规则归类聚合，但存量分组保留
  // 自己的 endpoint 与后缀，重存不会改块名。
  const storedGroups = useMemo<readonly ManagedAgentGroup[]>(
    () => [...(editing?.groups ?? []), ...(editing?.hidden_groups ?? [])],
    [editing],
  )

  // Derived groups：同一规则的 endpoint 折成一组（canonical 由后端给），
  // 没命中规则的按 endpoint 独立成组；未配置 endpoint 的供应商成为
  // `__none__` 组，模型设了明确 endpoint 才进对应组。
  const deriveGroups = (checkedValue: ReadonlySet<string>): readonly ManagedEndpointGroup[] =>
    deriveManagedEndpointGroups({ options, checked: checkedValue, storedGroups, rules: endpointRules })

  // groups (from `checked`) is authoritative for submit; deferredGroups is for
  // rendering only, so toggling suppliers updates tags immediately and the
  // heavier endpoint/模型 sub-tables below catch up without blocking the clicks.
  const groups = useMemo(() => deriveGroups(checked), [options, checked, storedGroups, endpointRules])
  const deferredChecked = useDeferredValue(checked)
  const deferredGroups = useMemo(
    () => deriveGroups(deferredChecked),
    [options, deferredChecked, storedGroups, endpointRules],
  )
  // 手填 endpoint 也走延迟值：输入框实时绑定原始值，分组名/合并提示等
  // 派生结果等空闲再算，避免每次按键都带动整窗重渲染。
  const deferredManualEndpoint = useDeferredValue(manualEndpoint)

  // 分组的「身份键」= 声明端点的第一个（与用户是否切换无关，切换后仍是同一
  // 分组）；生效 endpoint = 用户切换值，否则自动联动的那个。
  const endpointKeyOf = (g: ManagedEndpointGroup): string => g.declaredEndpoints[0] ?? g.endpoint
  const endpointOf = (g: ManagedEndpointGroup): string => endpointByEndpoint[endpointKeyOf(g)] ?? g.endpoint

  // 存量后缀：按现存/声明过的 endpoint 依次找，找不到才用默认值。
  const storedSuffixOf = (g: ManagedEndpointGroup): string | undefined => {
    for (const ep of lookupEndpoints(g)) {
      const v = suffixByEndpoint[ep]
      if (v !== undefined) return v
    }
    return undefined
  }
  // 每个模型行的候选来源一次性算好并缓存（键：快照 + 分组），行渲染只查
  // 表；否则每次输入都会对每个模型行重扫一遍 models.dev 快照。
  const providersByModel = useMemo(() => {
    const map = new Map<string, ReturnType<typeof providersForModel>>()
    if (snapshot === null) return map
    for (const g of deferredGroups) {
      for (const m of g.modelNames) {
        if (m === '' || map.has(m)) continue
        map.set(m, providersForModel(snapshot, m))
      }
    }
    return map
  }, [snapshot, deferredGroups])
  // 未配置 endpoint 组手动填写的 endpoint 命中已有分组时，把命中分组的
  // 后缀作为占位提示（留空保存即自动合并进该分组）。
  const manualNoneEndpoint = (deferredManualEndpoint['__none__'] ?? '').trim()
  const noneMergeTarget = manualNoneEndpoint
    ? deferredGroups.find((g) => g.endpoint !== '__none__' && endpointOf(g) === manualNoneEndpoint)
    : undefined
  // 命中已有分组时，显示在命名后缀输入框下方的合并提示。
  const noneMergeHint = noneMergeTarget
    ? t('managedDialog.noneMergeHint', {
        endpoint: endpointOf(noneMergeTarget),
        suffixHint: (storedSuffixOf(noneMergeTarget) ?? '').trim()
          ? t('managedDialog.noneMergeSuffixPart', { suffix: (storedSuffixOf(noneMergeTarget) ?? '').trim() })
          : '',
      })
    : undefined

  // 命中已有分组时，后缀输入框的占位符直接显示命中分组的后缀
  // （留空保存即继承该后缀并合并进该分组）。
  const noneSuffixPlaceholder = noneMergeTarget
    ? (storedSuffixOf(noneMergeTarget) ?? defaultSuffixOf(endpointOf(noneMergeTarget))).trim()
    : undefined

  // groupHits 折进多个 endpoint 后，模型来源可能仍存在任一命中 endpoint
  // 名下：先按命中顺序找已存值，找不到才算空。
  const storedSourceOf = (
    sources: Record<string, Record<string, string>>,
    g: ManagedEndpointGroup,
    model: string,
  ): string | undefined => {
    for (const hit of lookupEndpoints(g)) {
      const v = sources[hit]?.[model]
      if (v !== undefined) return v
    }
    return undefined
  }

  // 每个分组的模型来源为空时预填首个候选（models.dev 智能匹配）。
  useEffect(() => {
    for (const g of deferredGroups) ensurePrefill(g)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deferredGroups])

  // Prefill once a group's model sources are empty: keep the persisted
  // source when present, otherwise use the shared reference rule
  // (current provider → official → saved → candidate).
  const ensurePrefill = (g: ManagedEndpointGroup) => {
    setSourceByEndpoint((prev) => {
      const next = { ...(prev[g.endpoint] ?? {}) }
      let changed = false
      for (const m of g.modelNames) {
        if (next[m] !== undefined) continue
        const stored = storedSourceOf(prev, g, m)
        if (stored !== undefined) {
          next[m] = stored
          changed = true
          continue
        }
        const picked = resolveModelsDevReference(snapshot ?? [], m, {
          ownProviderNames: g.providerNames,
        })
        if (picked) {
          next[m] = picked.supplier
          changed = true
        }
      }
      return changed ? { ...prev, [endpointOf(g)]: next } : prev
    })
  }

  // sourcesFor 汇总一个分组名下所有模型的来源（跨命中 endpoint 合并，
  // 分组自身 endpoint 优先），作为保存进 DB 的 model_sources。
  const sourcesFor = (g: ManagedEndpointGroup): Record<string, string> => {
    const out: Record<string, string> = {}
    for (const hit of lookupEndpoints(g)) {
      for (const [m, s] of Object.entries(sourceByEndpoint[hit] ?? {})) {
        if (out[m] === undefined) out[m] = s
      }
    }
    return out
  }

  // 一键设置参考供应商：统一按当前供应商 → 官方（lab）→ 已保存 → 候选
  // 的顺序选择；候选本身按官方优先、再按 provider 名称字母序。
  const applyOfficialToAll = () => {
    if (snapshot === null) {
      toast(t('toast.modelsDevUnavailable'))
      return
    }
    const next = { ...sourceByEndpoint }
    let changed = false
    let pickedAny = false
    for (const g of groups) {
      const cur: Record<string, string> = {}
      for (const m of g.modelNames) {
        const picked = resolveModelsDevReference(snapshot, m, {
          ownProviderNames: g.providerNames,
          storedSupplier: sourceByEndpoint[endpointOf(g)]?.[m],
        })
        if (!picked) continue
        cur[m] = picked.supplier
        pickedAny = true
        if ((sourceByEndpoint[endpointOf(g)] ?? {})[m] !== cur[m]) changed = true
      }
      next[endpointOf(g)] = cur
    }
    if (changed) setSourceByEndpoint(next)
    toast(pickedAny ? t('toast.officialAll') : t('toast.noReferenceCandidates'))
  }

  const toggleProvider = (id: string) => {
    setChecked((prev) => {
      const next = new Set(prev)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  // 令牌下拉「点击创建」：建一个 hapiy 令牌，刷新列表并直接选中新 key，
  // 绝不把 Select 停在哨兵值上。
  const handleCreateToken = async () => {
    if (creatingToken) return
    setCreatingToken(true)
    try {
      const created = await createHapiyToken()
      const list = await dashboardApi.listTokens({ limit: 1000, offset: 0 })
      setTokens(list.tokens)
      setApiKey(created.key)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.saveFailed'))
    } finally {
      setCreatingToken(false)
    }
  }

  const handleApiKeyChange = (value: string) => {
    if (isCreateTokenValue(value)) {
      void handleCreateToken()
      return
    }
    setApiKey(value)
  }

  const submit = async () => {
    if (!record) return
    const trimmed = name.trim()
    if (!trimmed) {
      toast.error(t('toast.nameRequired'))
      return
    }
    if (groups.length === 0) {
      toast.error(t('toast.noEndpointProvider'))
      return
    }
    if (apiKey.trim() === '') {
      toast.error(t('toast.apiKeyRequired'))
      return
    }
    // 未配置 endpoint 组：手填 endpoint 的提交语义 ——
    // · 留空：提示并中止（否则会产生空 endpoint 的坏分组，保存必然失败）；
    // · 命中已有分组且未另填后缀：并入该分组，后缀/来源继承命中分组；
    // · 未命中：后缀自动取 endpoint 派生默认值（与普通分组一致），无需手填。
    const manualNoneRaw = (manualEndpoint['__none__'] ?? '').trim()
    // A hand-typed endpoint must lead with "/": otherwise the generated URL
    // (baseURL + endpoint) is malformed and never matches a declared path.
    const manualNoneEp =
      manualNoneRaw !== '' && !manualNoneRaw.startsWith('/') ? '/' + manualNoneRaw : manualNoneRaw
    const noneTarget = manualNoneEp
      ? groups.find((g) => g.endpoint !== '__none__' && endpointOf(g) === manualNoneEp)
      : undefined
    const noneSuffix = (
      suffixByEndpoint['__none__'] ?? (noneTarget ? '' : defaultSuffixOf(manualNoneEp))
    ).trim()
    const payload: ManagedAgentGroup[] = []
    const mergeInto = (existing: ManagedAgentGroup, entry: ManagedAgentGroup) => {
      const mergedSources: Record<string, string> = { ...existing.model_sources }
      for (const [m, s] of Object.entries(entry.model_sources)) {
        if (mergedSources[m] === undefined) mergedSources[m] = s
      }
      const idx = payload.indexOf(existing)
      payload[idx] = {
        ...existing,
        provider_ids: [...new Set([...(existing.provider_ids ?? []), ...(entry.provider_ids ?? [])])],
        model_sources: mergedSources,
      }
    }
    for (const g of groups) {
      if (g.endpoint === '__none__') {
        if (!manualNoneEp) {
          toast.error(t('toast.manualEndpointRequired'))
          return
        }
        const entry: ManagedAgentGroup = {
          endpoint: manualNoneEp,
          suffix: noneSuffix,
          model_sources: sourcesFor(g),
          ...(g.noEndpointProviderIds ? { provider_ids: [...g.noEndpointProviderIds] } : {}),
        }
        const existing = payload.find((p) => p.endpoint === manualNoneEp)
        if (existing && noneSuffix === '') {
          mergeInto(existing, entry)
          toast(t('toast.mergedIntoGroup', { endpoint: existing.endpoint }))
          continue
        }
        payload.push(entry)
        continue
      }
      const ep = endpointOf(g)
      const entry: ManagedAgentGroup = {
        endpoint: ep,
        suffix: (storedSuffixOf(g) ?? defaultSuffixOf(ep)).trim(),
        model_sources: sourcesFor(g),
        // 记下本组挂的供应商 id：成员判定从此有据可查，供应商端点再改也不会
        // 让分组「认不回来」。
        ...(g.providerIds.length > 0 ? { provider_ids: [...g.providerIds] } : {}),
      }
      const existing = payload.find((p) => p.endpoint === ep)
      if (existing) {
        mergeInto(existing, entry)
        continue
      }
      payload.push(entry)
    }
    if (payload.length > 1) {
      for (const p of payload) {
        if (!p.suffix) {
          toast.error(t('toast.suffixRequired', { endpoint: p.endpoint }))
          return
        }
      }
    }

    // 供应商字段保留逻辑：比较「本次可用的供应商集合」与「编辑前可用的
    // 供应商集合」。两者相等（例如用户把 D 改成了不可用，但只是重新保存）
    // 时保持 DB 里的原始 provider_ids 不动，这样被删除供应商的记录依然
    // 保留 —— 万一同一个 ID 日后复用能自动带回来。集合不同（增/减）才
    // 全量重写，旧的已删记录随之消失。
    let providerIds: readonly string[] = [...checked]
    if (editing) {
      const usableOf = (ids: readonly string[]): string[] =>
        ids
          .filter((id) => options.some((o) => o.id === id && o.status))
          .sort()
      const before = usableOf(editing.provider_ids)
      const now = [...checked].sort()
      const same = before.length === now.length && before.every((id, i) => id === now[i])
      if (same) {
        providerIds = editing.provider_ids
      }
    }

    try {
      // 与系统自动值一致 → 存空（跟随系统：系统 BaseURL 改这里自动跟）；
      // 不一致 → 存用户设置的值，生成 JSON 强制用弹窗里这个值。
      const normalized = baseUrl.trim().replace(/\/+$/, '')
      const auto = autoBaseUrl.trim().replace(/\/+$/, '')
      const storedBaseUrl = normalized === '' || normalized === auto ? '' : normalized
      const authFields = {
        api_key: apiKey,
        base_url: storedBaseUrl,
        source_name: sourceName.trim(),
      }
      if (editing) {
        await dashboardApi.updateManagedProvider(record.id, editing.id, {
          name: trimmed,
          provider_ids: [...providerIds],
          groups: payload,
          ...authFields,
        })
        toast(t('toast.savedProvider'))
      } else {
        await dashboardApi.createManagedProvider(record.id, {
          name: trimmed,
          provider_ids: [...checked],
          groups: payload,
          ...authFields,
        })
        toast(t('toast.createdProvider'))
      }
      onSaved()
      onOpenChange(false)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.saveFailed'))
    }
  }

  // 删除当前编辑的托管 provider（二次确认后再执行）。
  const handleDelete = async () => {
    if (!record || !editing) return
    setDeleting(true)
    try {
      await dashboardApi.deleteManagedProvider(record.id, editing.id)
      toast(t('toast.deletedProvider'))
      setConfirmDelete(false)
      onSaved()
      onOpenChange(false)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('errors.deleteFailed'))
    } finally {
      setDeleting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        width="lg"
        height="auto"
        minHeight={840}
        scrollFooter
      >
        <DialogHeader>
          <DialogTitle>{editing ? t('managedDialog.titleEdit') : t('managedDialog.titleCreate')}</DialogTitle>
        </DialogHeader>

        <DialogScrollBody className="space-y-4" footer={
          <>
            {editing && (
              <Button
                variant="destructive"
                className="mr-auto"
                onClick={() => setConfirmDelete(true)}
                disabled={deleting}
              >
                <AppIcon name="delete" size={14} data-icon="inline-start" />
                {t('common:action.delete')}
              </Button>
            )}
            <Button onClick={() => void submit()}>{t('managedDialog.saveAndSync')}</Button>
          </>
        }>
          {loading ? (
            <p className="text-xs text-muted-foreground">{t('managedDialog.loadingProviders')}</p>
          ) : (
            <>
              <div className="grid grid-cols-2 items-start gap-4">
                <Field>
                  <FieldLabel>{t('managedDialog.ruleNameLabel')}</FieldLabel>
                  <Input
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                    placeholder={t('managedDialog.ruleNamePlaceholder')}
                  />
                  <p className="text-xs text-muted-foreground">
                    {t('managedDialog.ruleNameHint')}
                  </p>
                </Field>

                <Field>
                  <FieldLabel>
                    {t('managedDialog.apiKeyLabel')}
                    <span className="ml-1 font-normal text-muted-foreground">{t('managedDialog.apiKeyRequiredSuffix')}</span>
                  </FieldLabel>
                  <Select value={apiKey} onValueChange={handleApiKeyChange}>
                    <SelectTrigger className="h-9 w-full text-xs">
                      <SelectValue placeholder={t('managedDialog.apiKeyPlaceholder')} />
                    </SelectTrigger>
                    <SelectContent>
                      {tokens.length === 0 ? (
                        <>
                          <SelectItem value="__none__" disabled>{t('managedDialog.noKey')}</SelectItem>
                          <SelectItem value={CREATE_TOKEN_SENTINEL} disabled={creatingToken}>
                            {creatingToken ? t('managedDialog.creatingToken') : t('managedDialog.createToken')}
                          </SelectItem>
                        </>
                      ) : (
                        tokens.map((token) => (
                          <SelectItem key={token.id} value={token.key}>
                            {token.name}
                            {!token.status && t('managedDialog.tokenDisabled')}
                          </SelectItem>
                        ))
                      )}
                    </SelectContent>
                  </Select>
                  <p className="text-xs text-muted-foreground">
                    {t('managedDialog.apiKeyHint')}
                  </p>
                </Field>
              </div>

              <div className="grid grid-cols-2 items-start gap-4">
                <Field>
                  <FieldLabel>Base URL</FieldLabel>
                  <Input
                    value={baseUrl}
                    onChange={(e) => setBaseUrl(e.target.value)}
                    placeholder="http://host:port/proxy"
                    className="font-mono"
                  />
                  <p className="text-xs text-muted-foreground">
                    {t('managedDialog.baseUrlHint')}
                  </p>
                </Field>

                <Field>
                  <FieldLabel>{t('managedDialog.sourceLabel')}</FieldLabel>
                  <Input
                    value={sourceName}
                    onChange={(e) => setSourceName(e.target.value)}
                    placeholder={t('managedDialog.sourcePlaceholder')}
                  />
                  <p className="text-xs text-muted-foreground">
                    {t('managedDialog.sourceHint')}
                  </p>
                </Field>
              </div>

              <Field>
                <FieldLabel>
                  {t('managedDialog.selectProvidersLabel')}
                  <span className="ml-1 font-normal text-muted-foreground">{t('managedDialog.selectProvidersSuffix')}</span>
                </FieldLabel>
                <ProviderMultiSelect
                  loading={loading}
                  options={options}
                  checked={checked}
                  onToggle={toggleProvider}
                />
              </Field>

              {deferredGroups.length > 0 && (
                <Field>
                  <FieldLabel>
                    {t('managedDialog.groupsLabel')}
                    <span className="ml-1 font-normal text-muted-foreground">
                      {t('managedDialog.groupsSuffix')}
                    </span>
                  </FieldLabel>
                  <div className="space-y-2">
                    <div className="overflow-hidden rounded-xl border border-border">
                      <div className="flex items-center border-b border-border bg-muted/40 px-2 py-2 text-xs font-medium text-muted-foreground">
                        <div className="w-[24%]">Endpoint</div>
                        <div className="w-[14%] border-l border-border pl-2">{t('managedDialog.suffixColumn')}</div>
                        <div className="w-[26%] border-l border-border pl-2">{t('managedDialog.modelsColumn')}</div>
                        <div className="flex w-[36%] items-center justify-between gap-1 border-l border-border pl-2">
                          <span>{t('columns.syncFromModelsDev')}</span>
                          <Button
                            type="button"
                            variant="ghost"
                            size="xs"
                            title={t('managedDialog.bulkSetTitle')}
                            onClick={applyOfficialToAll}
                            disabled={snapshot === null}
                          >
                            <AppIcon name="auto_fix_high" data-icon="inline-start" />
                            {t('managedDialog.bulkSet')}
                          </Button>
                        </div>
                      </div>
                      <div className="divide-y divide-border">
                        {deferredGroups.map((g) => {
                          const isNone = g.endpoint === '__none__'
                          const rows = g.modelNames.length > 0 ? g.modelNames : ['']
                          return (
                            <table key={g.endpoint} className="w-full table-fixed text-xs">
                              <tbody>
                                {rows.map((m, idx) => (
                                  <tr key={m || '__empty__'} className={idx > 0 ? 'border-t border-border' : undefined}>
                                    {idx === 0 && (
                                      <td rowSpan={rows.length} className="w-[24%] border-r border-border px-2 py-2 align-middle">
                                        {isNone ? (
                                          <Input
                                            value={manualEndpoint[g.endpoint] ?? ''}
                                            onChange={(e) =>
                                              setManualEndpoint((prev) => ({ ...prev, [g.endpoint]: e.target.value }))
                                            }
                                            onBlur={() =>
                                              setManualEndpoint((prev) => {
                                                const value = (prev[g.endpoint] ?? '').trim()
                                                if (value === '' || value.startsWith('/')) return prev
                                                return { ...prev, [g.endpoint]: '/' + value }
                                              })
                                            }
                                            placeholder={t('managedDialog.manualEndpointPlaceholder')}
                                            className="h-7 w-full text-xs font-mono"
                                          />
                                        ) : (
                                          <div className="min-w-0 space-y-1">
                                            {g.declaredEndpoints.length > 0 ? (
                                              <Select
                                                value={endpointOf(g)}
                                                onValueChange={(v) =>
                                                  setEndpointByEndpoint((prev) => ({ ...prev, [endpointKeyOf(g)]: v }))
                                                }
                                              >
                                                <SelectTrigger className="h-7 w-full font-mono text-xs">
                                                  <SelectValue />
                                                </SelectTrigger>
                                                <SelectContent>
                                                  {g.declaredEndpoints.map((ep) => (
                                                    <SelectItem key={ep} value={ep} className="font-mono text-xs">
                                                      {ep}
                                                    </SelectItem>
                                                  ))}
                                                </SelectContent>
                                              </Select>
                                            ) : (
                                              <span className="block truncate font-mono" title={endpointOf(g)}>{endpointOf(g)}</span>
                                            )}
                                            {g.ruleTag && (
                                              <span className="block truncate text-[10px] text-muted-foreground" title={g.ruleTag}>
                                                {g.ruleTag}
                                              </span>
                                            )}
                                          </div>
                                        )}
                                      </td>
                                    )}
                                    {idx === 0 && (
                                      <td rowSpan={rows.length} className="w-[14%] border-r border-border px-2 py-2 align-middle">
                                        <Input
                                          value={
                                            isNone
                                              ? (suffixByEndpoint[g.endpoint] ?? (noneMergeTarget ? '' : defaultSuffixOf(manualNoneEndpoint)))
                                              : (storedSuffixOf(g) ?? defaultSuffixOf(endpointOf(g)))
                                          }
                                          onChange={(e) =>
                                            setSuffixByEndpoint((prev) => ({ ...prev, [isNone ? g.endpoint : endpointOf(g)]: e.target.value }))
                                          }
                                          placeholder={isNone && noneSuffixPlaceholder ? noneSuffixPlaceholder : t('managedDialog.suffixPlaceholder')}
                                          className="h-7 w-full text-xs font-mono"
                                        />
                                        {isNone && noneMergeHint && (
                                          <p className="mt-1 text-[11px] leading-tight break-all text-warning">{noneMergeHint}</p>
                                        )}
                                      </td>
                                    )}
                                    {m ? (
                                      <>
                                        <td className="w-[26%] border-r border-border px-2 py-1.5">
                                          <span className="block truncate font-mono" title={m}>{m}</span>
                                        </td>
                                        <td className="w-[36%] px-2 py-1.5">
                                          <Select
                                            value={storedSourceOf(sourceByEndpoint, g, m) ?? ''}
                                            onValueChange={(v) =>
                                              setSourceByEndpoint((prev) => ({
                                                ...prev,
                                                [endpointOf(g)]: { ...(prev[endpointOf(g)] ?? {}), [m]: v },
                                              }))
                                            }
                                            disabled={snapshot === null}
                                          >
                                            <SelectTrigger className="h-7 w-full text-xs">
                                              <SelectValue placeholder={snapshot === null ? (snapshotFailed ? t('managedDialog.modelsDevUnavailable') : t('common:state.loading')) : t('managedDialog.referencePlaceholder')} />
                                            </SelectTrigger>
                                            <SelectContent>
                                              {snapshot !== null && (
                                                <>
                                                  <SelectItem value="">{t('managedDialog.noSync')}</SelectItem>
                                                  {(() => {
                                                    const stored = storedSourceOf(sourceByEndpoint, g, m) ?? ''
                                                    const candidates = providersByModel.get(m) ?? []
                                                    if (stored === '' || candidates.some((p) => p.providerName === stored)) return null
                                                    // 存值可能是历史 models.dev providerId：能解析出名称就显示名称。
                                                    const resolved = snapshot.find((r) => r.providerId === stored)?.providerName
                                                    const raw = resolved ?? stored
                                                    return (
                                                      <SelectItem value={stored}>
                                                        {raw.length > 14 ? `${raw.slice(0, 8)}…${t('managedDialog.staleSuffix')}` : `${raw}${t('managedDialog.staleSuffix')}`}
                                                      </SelectItem>
                                                    )
                                                  })()}
                                                  {(providersByModel.get(m) ?? []).map((p) => (
                                                    <SelectItem key={p.providerId} value={p.providerName}>
                                                      {p.providerName}{isModelsDevLab(m, p.providerId) ? t('managedDialog.officialSuffix') : ''}
                                                    </SelectItem>
                                                  ))}
                                                </>
                                              )}
                                            </SelectContent>
                                          </Select>
                                        </td>
                                      </>
                                    ) : (
                                      <td colSpan={2} className="px-2 py-1.5 text-muted-foreground">{t('managedDialog.noModelsCell')}</td>
                                    )}
                                  </tr>
                                ))}
                              </tbody>
                            </table>
                          )
                        })}
                      </div>
                    </div>
                  </div>
                </Field>
              )}
            </>
          )}
        </DialogScrollBody>
      </DialogContent>

      <Dialog open={confirmDelete} onOpenChange={(o) => !o && setConfirmDelete(false)}>
        <DialogContent width="sm" scrollFooter>
          <DialogHeader>
            <DialogTitle>{t('managedDialog.confirmDeleteTitle')}</DialogTitle>
          </DialogHeader>
          <DialogScrollBody footer={
            <>
              <Button variant="destructive" onClick={() => void handleDelete()} disabled={deleting}>
                {deleting ? t('managedDialog.confirmDeleteBusy') : t('confirmDelete.confirm')}
              </Button>
            </>
          }>
            <p className="text-xs text-muted-foreground">
              {t('managedDialog.confirmDeleteDescription', { name: editing?.name ?? '' })}
            </p>
          </DialogScrollBody>
        </DialogContent>
      </Dialog>
    </Dialog>
  )
}

function ProviderMultiSelect({
  loading,
  options,
  checked,
  onToggle,
}: {
  loading: boolean
  options: readonly ManagedProviderOption[]
  checked: ReadonlySet<string>
  onToggle: (id: string) => void
}) {
  const { t } = useTranslation('agentConfig')
  const checkedOptions = options.filter((o) => checked.has(o.id))

  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          className="flex min-h-8 w-full items-center gap-1.5 rounded-lg border border-border bg-transparent px-2.5 py-2 text-xs outline-none select-none transition-colors focus-visible:border-ring focus-visible:ring-1 focus-visible:ring-ring/50 hover:bg-muted/40"
        >
          <span className="flex min-w-0 flex-1 flex-wrap items-center gap-1">
            {checkedOptions.length === 0 ? (
              <span className="text-muted-foreground">{t('managedDialog.emptyMultiSelect')}</span>
            ) : (
              <>
                {checkedOptions.map((o) => (
                  <RemovableTag
                    key={o.id}
                    label={<span className="font-medium">{o.name}</span>}
                    onRemove={() => onToggle(o.id)}
                    removeTitle={t('managedDialog.removeTitle', { name: o.name })}
                  />
                ))}
              </>
            )}
          </span>
          <AppIcon
            name="expand_more"
            size={16}
            className="shrink-0 text-muted-foreground"
          />
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        className="max-h-[55vh] w-[--radix-popover-trigger-width] overflow-auto p-0"
      >
        {loading ? (
          <p className="px-2.5 py-2 text-xs text-muted-foreground">{t('managedDialog.loadingProviders')}</p>
        ) : (
          <ul role="listbox" aria-multiselectable="true">
            {options.map((opt) => {
              const selected = checked.has(opt.id)
              const disabled = !opt.status
              return (
                <li key={opt.id}>
                  <button
                    type="button"
                    disabled={disabled}
                    onClick={() => onToggle(opt.id)}
                    role="option"
                    aria-selected={selected}
                    className={
                      'flex w-full items-center gap-2.5 px-2.5 py-2 text-left text-xs select-none ' +
                      (disabled
                        ? 'cursor-not-allowed opacity-40'
                        : selected
                          ? 'bg-muted/60'
                          : 'hover:bg-muted/40')
                    }
                  >
                    <Checkbox
                      checked={selected}
                      aria-hidden
                      tabIndex={-1}
                      className="pointer-events-none"
                    />
                    <span className="min-w-0 flex-1">
                      <span className={'truncate ' + (selected ? 'font-medium' : '')}>{opt.name}</span>
                      {disabled && <span className="ml-1 text-muted-foreground">{t('managedDialog.providerDisabled')}</span>}
                    </span>
                    <span className="shrink-0 text-muted-foreground">
                      {t('managedDialog.providerMeta', { models: opt.modelCount, endpoints: opt.endpointCount })}
                    </span>
                  </button>
                </li>
              )
            })}
          </ul>
        )}
      </PopoverContent>
    </Popover>
  )
}
