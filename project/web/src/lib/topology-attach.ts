import type { FlatNode, FlatTopology, FlatWire } from './dashboard-api'

export type AttachProviderResult =
  | { readonly kind: 'exists' }
  | {
      readonly kind: 'workflowCreated'
      readonly topology: FlatTopology
      readonly entryId: string
      readonly slotId: string
      /** 供应商插槽里那张卡（子节点，不参与画布自动布局）。 */
      readonly cardId: string
      /** 新建工作流里其余关键插槽的节点 id，按链路顺序排列（都为空）。 */
      readonly slotIds: readonly string[]
    }

// 关键插槽的链路顺序，和画布菜单的「添加完整工作流」保持一致。
const WORKFLOW_SLOT_CHAIN = ['autoSwitch', 'requestModify', 'responseModify', 'concurrency', 'logOutput'] as const

/**
 * 新建供应商后自动接入转发规则：为它建一条独立、完整的工作流。
 *
 * - 拓扑里已有该供应商的卡片时不做改动，返回 exists；
 * - 其余情况一律新建一条和现有工作流没有交集的链路：
 *   请求入口 → 供应商插槽（含该供应商）→ 故障转移 → 请求改写 → 响应改写
 *   → 并发控制 → 请求抓取。除供应商插槽外，其余关键插槽都建好但留空，
 *   形状与「添加完整工作流」一致，也不塞进别人的供应商插槽（那会把它变成
 *   别人工作流里的备选，位置也由别人的槽位决定）。
 */
export function attachProviderToTopology(
  tp: FlatTopology,
  provider: { readonly id: string; readonly name: string },
  entryName: string,
): AttachProviderResult {
  const hasCard = tp.nodes.some(
    (n) => n.kind === 'provider' && (n.providerId === provider.id || (!n.providerId && n.name === provider.name)),
  )
  if (hasCard) return { kind: 'exists' }

  const suffix = crypto.randomUUID().slice(0, 8)
  const entryId = `entry-${suffix}`
  const slotId = `pslot-${suffix}`
  const cardId = `prov-${suffix}`
  const slotIds = WORKFLOW_SLOT_CHAIN.map((st) => `${st}-${suffix}`)
  const card: FlatNode = {
    id: cardId,
    kind: 'provider',
    name: provider.name,
    providerId: provider.id,
    enabled: true,
  }

  // 节点顺序即平铺模型的成员关系：供应商卡必须紧跟在自己的供应商插槽后面。
  const nodes: FlatNode[] = [
    ...tp.nodes,
    { id: entryId, kind: 'requestEntry', name: entryName, enabled: true, weight: 1 },
    { id: slotId, kind: 'slot', slotType: 'provider', enabled: true },
    card,
    ...WORKFLOW_SLOT_CHAIN.map((st, index) => ({
      id: slotIds[index],
      kind: 'slot' as const,
      slotType: st,
      enabled: st !== 'logOutput',
    })),
  ]
  // 每个节点最多一条出边：入口 → 插槽 → 卡 → 各关键插槽依次串起来。
  const chain = [entryId, slotId, cardId, ...slotIds]
  const wires: FlatWire[] = [...tp.wires]
  for (let i = 0; i < chain.length - 1; i++) {
    wires.push({ source: chain[i], target: chain[i + 1] })
  }
  return { kind: 'workflowCreated', topology: { nodes, wires }, entryId, slotId, cardId, slotIds }
}
