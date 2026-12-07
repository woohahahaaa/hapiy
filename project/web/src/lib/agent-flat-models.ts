// 平铺模型结构（接管规则 provider 路径留空）的内容读写辅助。
// 规则里的 model 路径把模型容器指到文件里的位置；路径未命中而文件根是数组
// （WorkBuddy 当前版本直接写顶层数组）时，容器就是根数组。
//
// 这些函数在「管理模型」弹窗里驱动右侧片段编辑器与行内改名 / 删除，操作
// 的是整份文件内容字符串（暂存到 liveContent，保存时整份写回）。

import type { AgentModelEntry, AgentModelSummary } from '@/lib/dashboard-api'
import { i18n } from '@/i18n/i18n'

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

// flatManagedMarkerField 是后端写入的归属标记字段（与
// internal/handler/agent_managed_flat.go 的 flatManagedMarkerField 保持一致）：
// 托管同步把分组块名写进条目的这个字段，界面据此把托管条目从普通模型列表
// 里摘出去（托管分栏里单独显示）。
export const flatManagedMarkerField = 'vendor'

// flatModelVendor 读出一条平铺模型条目的归属标记（空串 = 用户自己的条目）。
export function flatModelVendor(config: unknown): string {
  if (!isRecord(config)) return ''
  const v = config[flatManagedMarkerField]
  return typeof v === 'string' ? v.trim() : ''
}

// stripJsoncComments removes // and /* */ comments so JSON.parse can read
// JSONC / JSON5 config files; string contents are untouched. Kept in sync
// with the copies in agent-models.tsx / AgentRulesPage.tsx.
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

export function flatContainerSegments(modelPath: string): readonly string[] {
  const trimmed = (modelPath ?? '').trim()
  if (trimmed === '' || trimmed === '@this') return []
  return trimmed.split('.').filter((s) => s !== '')
}

export function flatModelsContainer(parsed: unknown, modelPath: string): unknown {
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
export function setFlatContainer(root: unknown, modelPath: string, container: unknown): unknown {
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

export function flatModelId(item: unknown, index: number): string {
  if (isRecord(item)) {
    if (typeof item.id === 'string' && item.id !== '') return item.id
    if (typeof item.name === 'string' && item.name !== '') return item.name
  }
  return String(index)
}

// flatModelsFromContent 从整份文件内容解出平铺模型列表；容器形状不可识别
// 时返回 null（调用方退回后端 summary）。
export function flatModelsFromContent(content: string, modelPath: string): readonly AgentModelEntry[] | null {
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

export function renameFlatModelInContent(content: string, modelPath: string, oldId: string, newId: string): string {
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

export function deleteFlatModelFromContent(content: string, modelPath: string, modelId: string): string {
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
export function wrapFlatModel(modelId: string, edited: string, summary: AgentModelSummary, base: string | null): string {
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
