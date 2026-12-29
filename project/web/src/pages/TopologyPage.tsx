import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type MouseEvent as ReactMouseEvent, type TouchEvent as ReactTouchEvent } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import {
  ReactFlow,
  Background,
  Panel,
  useNodesState,
  useEdgesState,
  type Node,
  type Edge,
  type Connection,
  type HandleType,
  type FinalConnectionState,
  type ReactFlowInstance,
} from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { AppIcon } from '@/components/wooh/AppIcon'
import { i18n } from '@/i18n/i18n'
import { toast } from '@/components/ui/toast'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogScrollBody,
  DialogTitle,
} from '@/components/wooh/dialog'
import { PageHeader } from '@/components/wooh/PageHeader'
import { NodeModel } from '@/components/wooh/node/model'
import { NodeSlot } from '@/components/wooh/node/slot'
import { NodeExecutor } from '@/components/wooh/node/executor'
import { FlatCanvasMenu } from '@/components/wooh/topology/FlatCanvasMenu'
import { FlowColorsPanel } from '@/components/wooh/topology/FlowColorsPanel'
import { TopologyVersionsModal } from '@/components/wooh/TopologyVersionsModal'
import { ExecutorDebug } from '@/components/wooh/node/executor-debug'
import { ActiveRequestsSection } from '@/components/wooh/ActiveRequestsSection'
import { DEBUG_FLOW_LIGHTS_KEY, DEBUG_NODE_INFO_KEY } from '@/components/wooh/DebugSettings'
import { dashboardApi, type ActiveRequest, type FlatNode, type FlatTopology, type FlatWire, type LayoutSnapshot, type Provider, type ProviderDisableStatus, type ProviderStrategy } from '@/lib/dashboard-api'
import { NodeEdge } from '@/components/wooh/node/edge'
import { NodeSwitch } from '@/components/wooh/node/switch'
import { getFlowHub, buildFlowSteps, type FlowHub, type FlowLayerOverlay, type FlowStep } from '@/modules/flow-hub'
import { requestStartedAfterBoundary } from '@/modules/flow-animation-isolation'
// import { flowDebug } from '@/modules/flow-debug' // FLOW-DEBUG: disabled — re-enable by uncommenting this import and the flowDebug.* call sites below
import { topologyConfig } from '@/config/topology-config'
import { useReactFlowNodeSizes } from '@/lib/use-reactflow-node-sizes'
import { layoutFlatCanvas } from '@/lib/topology-auto-layout'
import { SLOT_LABELS, type SlotEntry, type SlotType } from '@/components/wooh/node/slot/items'
import { useSlotRules } from '@/components/wooh/node/executor/use-slot-rules'
import {
  buildCopySnapshot,
  pasteTopologySnapshot,
  sameFlatTopology,
  type TopologyClipboardSnapshot,
} from '@/lib/topology-clipboard'
import {
  canvasFromFlat,
  canvasWireHandles,
  flatWiresFromCanvas,
  findDuplicateActivations,
  isEmergencyEntry,
  isProviderSlot,
  isRequestEntry,
  isProvider,
  PROVIDER_SLOT_TYPE,
  ALL_SLOT_TYPES,
  rerouteWiresAroundRemoved,
  type RewriteSlotType,
  type FlatCanvas,
} from '@/lib/flat-topology'
import { buildCanvasNodes } from '@/lib/canvas-nodes'
import { withPreservedSelection } from '@/lib/flow-selection'
import { attachProviderToTopology, type AttachProviderResult } from '@/lib/topology-attach'

const nodeTypes = {
  modelHub: NodeModel,
  slot: NodeSlot,
  requestEntry: NodeExecutor,
  switch: NodeSwitch,
}

/** 供应商保存后自动建出来的那条新工作流（attach 的 workflowCreated 分支）。 */
type WorkflowCreated = Extract<AttachProviderResult, { kind: 'workflowCreated' }>

const edgeTypes = {
  flowLight: NodeEdge,
}

// Flow-light animation timing (ms). Each run advances one step per
// FLOW_STEP_MS; a fresh run starts per poll for every active request and runs
// independently until its final step. FLOW_SYNC_INTERVAL_MS mirrors the
// activity page poll.
const FLOW_SYNC_INTERVAL_MS = 2000
const PROVIDER_REFRESH_MS = 15000
const FLOW_COLORS_SETTING_KEY = 'flow_light_colors'
// Palette used before anything is stored. Assigning colours keeps model nodes
// distinguishable out of the box; clearing every colour stores an empty list
// and falls back to the theme colour.
export const DEFAULT_FLOW_COLORS: readonly string[] = [
  '#00D2D3',
  '#FF9F1A',
  '#1DD1A1',
  '#EE5A24',
  '#0984E3',
  '#6C5CE7',
  '#FD79A8',
  '#FDCB6E',
  '#00B894',
  '#E17055',
  '#74B9FF',
]

export function parseFlowColors(raw: string | undefined): readonly string[] {
  if (raw === undefined) return DEFAULT_FLOW_COLORS
  try {
    const parsed = JSON.parse(raw)
    if (Array.isArray(parsed) && parsed.every((c) => typeof c === 'string')) return parsed
  } catch {
    // malformed stored palette: fall back to the default palette
  }
  return DEFAULT_FLOW_COLORS
}
// Unified wire opacity: active wires render at 0.6, disabled wires at 0.2,
// regardless of wire kind (model→entry or entry/slot↔slot).
const WIRE_OPACITY_ACTIVE = 0.6
const WIRE_OPACITY_INACTIVE = 0.2

const defaultEdgeOptions = {
  animated: topologyConfig.edge.animated,
  style: { strokeWidth: topologyConfig.edge.strokeWidth },
}

function canvasWiresFromEdges(edges: readonly Edge[]): FlatWire[] {
  return edges
    .filter((e) => !e.source.startsWith('model-'))
    .map((e) => {
      const branch = e.sourceHandle === 'yes' || e.sourceHandle === 'no' ? e.sourceHandle : undefined
      return branch ? { source: e.source, target: e.target, branch } : { source: e.source, target: e.target }
    })
}

function wiringEdgeId(source: string, target: string): string {
  return `${source}→${target}`
}

/**
 * Ordered node-id chain a request for `model` travels, starting at the
 * `model-{model}` hub node and ending at the workflow's last node. Every chain
 * the hub fans out to is collected by DFS (a model hub may wire to several
 * entries; other nodes have at most one outgoing edge). When `providerId` is
 * given, prefer the chain whose provider slot hosts that provider, matched by
 * the stable provider record ID only — never by name (names are mutable and
 * can repeat). Returns null when the model node is not wired into the current
 * canvas.
 */
function computeLightChain(
  model: string,
  providerId: string | null,
  edges: readonly Edge[],
  canvas: FlatCanvas | null,
): string[] | null {
  const modelId = `model-${model}`
  const outgoing = new Map<string, Set<string>>()
  for (const edge of edges) {
    const targets = outgoing.get(edge.source) ?? new Set<string>()
    targets.add(edge.target)
    outgoing.set(edge.source, targets)
  }
  if (!outgoing.has(modelId)) return null

  const chains: string[][] = []
  const path: string[] = [modelId]
  const visit = (node: string) => {
    const nexts = outgoing.get(node)
    if (!nexts || nexts.size === 0) {
      chains.push([...path])
      return
    }
    for (const next of nexts) {
      if (path.includes(next)) continue
      path.push(next)
      visit(next)
      path.pop()
    }
  }
  visit(modelId)

  if (providerId && canvas) {
    const provider = canvas.providers.find((p) => p.providerId === providerId)
    if (!provider) return null
    const slotId = canvas.providerSlotOf.get(provider.id)
    if (!slotId) return null
    const matched = chains.find((chain) => chain.includes(provider.id)) ?? chains.find((chain) => chain.includes(slotId))
    return matched ?? null
  }
  return chains[0] ?? null
}

function wouldCreateCycle(wires: readonly FlatWire[], source: string, target: string): boolean {
  if (source === target) return true
  // 条件开关节点有两条出边（是/否），环检测按多分支图做 DFS。
  const out = new Map<string, string[]>()
  for (const w of wires) {
    const list = out.get(w.source) ?? []
    list.push(w.target)
    out.set(w.source, list)
  }
  const seen = new Set<string>([target])
  const stack = [target]
  while (stack.length > 0) {
    const cur = stack.pop()!
    for (const next of out.get(cur) ?? []) {
      if (next === source) return true
      if (seen.has(next)) continue
      seen.add(next)
      stack.push(next)
    }
  }
  return false
}

function slotLabel(slotType: string): string {
  if (slotType in SLOT_LABELS) return i18n.t(`topology:slot.${slotType}`)
  return slotType || i18n.t('topology:node.slotFallback')
}

// Entry nodes are system nodes whose name is not user-editable, but older
// topologies persisted the translated default at creation time (a topology
// built in Chinese kept "请求入口" in the English UI). Rendering normalises
// them in `buildCanvasNodes`.

/**
 * Walk the chain that the prospective new wire (source→target) would join,
 * merging the new edge into the graph first so `target` is included. Starting at
 * the chain head (a node with no incoming wire) and following all outgoing
 * wires (条件开关有是/否两条分支), collect every slot node reachable in the
 * chain. Reject the connection when any slot type appears more than once on the
 * SAME branch path — a workflow cannot contain two nodes of the same stage.
 * 条件开关的「是」「否」是互斥的两条分支，运行时只会走其中一条，等同两个
 * 工作流，因此分属两条分支的同阶段节点不算冲突（各自路径上重复仍拒绝）。
 */
function slotDuplicateReason(
  nodes: readonly FlatNode[],
  wires: readonly FlatWire[],
  source: string,
  target: string,
): string | null {
  const withNew = [...wires, { source, target }]
  const out = new Map<string, string[]>()
  for (const w of withNew) {
    const list = out.get(w.source) ?? []
    list.push(w.target)
    out.set(w.source, list)
  }
  const hasIncoming = new Set(withNew.map((w) => w.target))

  let head = source
  const seenUp = new Set<string>()
  while (hasIncoming.has(head) && !seenUp.has(head)) {
    seenUp.add(head)
    const prev = withNew.find((w) => w.target === head)?.source
    if (prev === undefined) break
    head = prev
  }

  const slotTypeOf = new Map<string, string>()
  for (const n of nodes) if (n.kind === 'slot') slotTypeOf.set(n.id, n.slotType ?? '')

  // 每条分支路径携带自己的 slot 类型账本；环已被 wouldCreateCycle 拒掉，
  // 图是 DAG，逐路径 DFS 必然终止。
  const stack: { cur: string; seen: Map<string, string> }[] = [{ cur: head, seen: new Map() }]
  while (stack.length > 0) {
    const { cur, seen } = stack.pop()!
    const st = slotTypeOf.get(cur)
    if (st) {
      const prior = seen.get(st)
      if (prior !== undefined && prior !== cur) {
        return i18n.t('topology:validation.duplicateSlot', { slot: slotLabel(st) })
      }
      seen.set(st, cur)
    }
    for (const next of out.get(cur) ?? []) stack.push({ cur: next, seen: new Map(seen) })
  }
  return null
}

function invalidConnectionReason(
  nodes: readonly FlatNode[],
  wires: readonly FlatWire[],
  source: string,
  target: string,
): string | null {
  const sourceNode = nodes.find((n) => n.id === source)
  const outgoingFromSource = wires.filter((w) => w.source === source)
  if (sourceNode?.kind === 'switch') {
    // 条件开关：是/否两条出边，且两个分支不能连向同一个节点。
    if (outgoingFromSource.length >= 2) return i18n.t('topology:validation.switchMaxOutgoing')
    if (outgoingFromSource.some((w) => w.target === target)) return i18n.t('topology:validation.switchSameTarget')
  } else if (outgoingFromSource.length >= 1) {
    return i18n.t('topology:validation.maxOneOutgoing')
  }
  if (wouldCreateCycle(wires, source, target)) return i18n.t('topology:validation.cycle')
  return slotDuplicateReason(nodes, wires, source, target)
}

function reaches(wires: readonly FlatWire[], from: string, to: string): boolean {
  // 多分支可达性：条件开关节点有两条出边，按 BFS 遍历。
  if (from === to) return true
  const out = new Map<string, string[]>()
  for (const w of wires) {
    const list = out.get(w.source) ?? []
    list.push(w.target)
    out.set(w.source, list)
  }
  const seen = new Set<string>([from])
  const queue = [from]
  while (queue.length > 0) {
    const cur = queue.shift()!
    for (const next of out.get(cur) ?? []) {
      if (next === to) return true
      if (seen.has(next)) continue
      seen.add(next)
      queue.push(next)
    }
  }
  return false
}

function externallyDisabledSlotIds(topology: FlatTopology): Set<string> {
  const disabled = new Set<string>()
  const enabledEntries = topology.nodes.filter((n) => isRequestEntry(n) && n.enabled === true)
  for (const node of topology.nodes) {
    if (node.kind !== 'slot') continue
    // logOutput slots own their start/stop switch and stay interactive
    // regardless of whether they are reachable from an enabled entry.
    if (node.slotType === 'logOutput') continue
    const reachable = enabledEntries.some((entry) => reaches(topology.wires, entry.id, node.id))
    if (!reachable) disabled.add(node.id)
  }
  return disabled
}

// 首页下方「活动请求」卡片高度（px）跟主题、表格列宽一样存后端 settings：
// 换浏览器 / 换设备打开仍是用户拖过的位置。
const ACTIVE_REQUESTS_HEIGHT_SETTING_KEY = 'topology_active_requests_height'
const ACTIVE_REQUESTS_DEFAULT_HEIGHT = 300
const ACTIVE_REQUESTS_MIN_HEIGHT = 140
const TOPOLOGY_MIN_HEIGHT = 200
const SPLITTER_HEIGHT_PX = 8 // h-2
const SPLIT_CHROME_PX = SPLITTER_HEIGHT_PX
// 画布宽度稳定后重新居中的等待时间（ms）：要盖过面板收起/展开的 200ms 过渡。
const VIEW_RECENTER_DEBOUNCE_MS = 300
// 自动接入的新工作流要等画布量出已有节点的高度再落地（一两帧的事）；等不到就
// 用兜底高度，别把人卡住。
const NODE_SIZE_WAIT_MS = 1500

export function TopologyPage() {
  const { t } = useTranslation('topology')
  const location = useLocation()
  const reactNavigate = useNavigate()
  // 供应商页保存后「添加到拓扑」：跳转时把待接入的供应商放进 location.state，
  // 数据加载完成后由 applyPendingProvider 落到拓扑文档里。
  const pendingProviderRef = useRef<{ id: string; name: string } | null>(null)
  // A-group wiring: 绑定下拉框按类型读取 加载中/加载失败 状态并支持打开时刷新
  const { rules: slotRules, status: slotRuleStatus, refreshRuleType } = useSlotRules()
  const [providers, setProviders] = useState<readonly Provider[] | null>(null)
  const [disableStatuses, setDisableStatuses] = useState<ReadonlyMap<string, ProviderDisableStatus>>(new Map())
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  // 拓扑卡片 + 活动请求卡片的上下分割：只记住下面卡片的像素高度，上面占用剩余空间。
  const [activeRequestsHeight, setActiveRequestsHeight] = useState(ACTIVE_REQUESTS_DEFAULT_HEIGHT)
  const [splitInnerHeight, setSplitInnerHeight] = useState(0)
  const splitContainerRef = useRef<HTMLDivElement | null>(null)
  const splitDragRef = useRef<{ startY: number; startHeight: number; lastHeight: number } | null>(null)
  const maxActiveRequestsHeight = splitInnerHeight > 0
    ? Math.max(ACTIVE_REQUESTS_MIN_HEIGHT, splitInnerHeight - SPLIT_CHROME_PX - TOPOLOGY_MIN_HEIGHT)
    : Number.POSITIVE_INFINITY
  const effectiveActiveRequestsHeight = Math.max(
    ACTIVE_REQUESTS_MIN_HEIGHT,
    Math.min(activeRequestsHeight, maxActiveRequestsHeight),
  )
  const clampActiveRequestsHeight = useCallback(
    (height: number) => Math.max(ACTIVE_REQUESTS_MIN_HEIGHT, Math.min(height, maxActiveRequestsHeight)),
    [maxActiveRequestsHeight],
  )

  useEffect(() => {
    const el = splitContainerRef.current
    if (!el) return
    const observer = new ResizeObserver(() => {
      const styles = getComputedStyle(el)
      const paddingY = parseFloat(styles.paddingTop) + parseFloat(styles.paddingBottom)
      setSplitInnerHeight(el.clientHeight - paddingY)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [loading, error])

  const handleSplitterPointerDown = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.currentTarget.setPointerCapture(e.pointerId)
    splitDragRef.current = { startY: e.clientY, startHeight: effectiveActiveRequestsHeight, lastHeight: effectiveActiveRequestsHeight }
  }, [effectiveActiveRequestsHeight])

  const handleSplitterPointerMove = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    const drag = splitDragRef.current
    if (!drag) return
    const next = clampActiveRequestsHeight(drag.startHeight - (e.clientY - drag.startY))
    drag.lastHeight = next
    setActiveRequestsHeight(next)
  }, [clampActiveRequestsHeight])

  const handleSplitterPointerUp = useCallback((e: React.PointerEvent<HTMLDivElement>) => {
    const drag = splitDragRef.current
    if (!drag) return
    splitDragRef.current = null
    void dashboardApi.updateSetting(ACTIVE_REQUESTS_HEIGHT_SETTING_KEY, String(Math.round(drag.lastHeight))).catch(() => {})
    if (e.currentTarget.hasPointerCapture(e.pointerId)) {
      e.currentTarget.releasePointerCapture(e.pointerId)
    }
  }, [])

  const handleSplitterKeyDown = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return
    e.preventDefault()
    const delta = e.key === 'ArrowUp' ? 24 : -24
    const next = clampActiveRequestsHeight(effectiveActiveRequestsHeight + delta)
    setActiveRequestsHeight(next)
    void dashboardApi.updateSetting(ACTIVE_REQUESTS_HEIGHT_SETTING_KEY, String(Math.round(next))).catch(() => {})
  }, [clampActiveRequestsHeight, effectiveActiveRequestsHeight])

  const [tp, setTp] = useState<FlatTopology | null>(null)
  const tpRef = useRef<FlatTopology | null>(null)
  const beginFlowIsolationRef = useRef<() => void>(() => {})
  const setTopology = useCallback((next: FlatTopology) => {
    tpRef.current = next
    setTp(next)
  }, [])
  const [flowColors, setFlowColors] = useState<readonly string[]>(DEFAULT_FLOW_COLORS)
  const flowColorsRef = useRef<readonly string[]>(DEFAULT_FLOW_COLORS)
  const modelColorRef = useRef<Map<string, string>>(new Map())
  const applyFlowColors = useCallback((next: readonly string[]) => {
    flowColorsRef.current = next
    setFlowColors(next)
  }, [])
  const handleFlowColorsChange = useCallback((next: string[]) => {
    applyFlowColors(next)
    void dashboardApi.updateSetting(FLOW_COLORS_SETTING_KEY, JSON.stringify(next)).catch(() => {
      // palette is kept in memory even if persistence fails
    })
  }, [applyFlowColors])
  const [dirty, setDirty] = useState(false)
  const dirtyRef = useRef(false)
  const persistRetryRef = useRef<number | null>(null)
  const markDirty = useCallback(() => {
    dirtyRef.current = true
    setDirty(true)
  }, [])
  const [versionsOpen, setVersionsOpen] = useState(false)
  const lastKnownVersionRef = useRef<number | null>(null)
  const lastKnownLayoutVersionRef = useRef<number | null>(null)

  const MAX_HISTORY = 100
  const historyRef = useRef<FlatTopology[]>([])
  const redoRef = useRef<FlatTopology[]>([])
  const clipboardRef = useRef<TopologyClipboardSnapshot | null>(null)
  const [historyState, setHistoryState] = useState({ undo: 0, redo: 0 })
  const syncHistory = useCallback(() => {
    setHistoryState({ undo: historyRef.current.length, redo: redoRef.current.length })
  }, [])
  const commitHistory = useCallback(
    (before: FlatTopology) => {
      historyRef.current.push(before)
      if (historyRef.current.length > MAX_HISTORY) historyRef.current.shift()
      redoRef.current = []
      syncHistory()
    },
    [syncHistory],
  )

  const [menuState, setMenuState] = useState<{ x: number; y: number; open: boolean; mode: 'corner' | 'cursor' }>({
    x: 0,
    y: 0,
    open: false,
    mode: 'cursor',
  })
  const addButtonRef = useRef<HTMLButtonElement>(null)

  // ── Selection mode toggle ──
  // Click the button in the bottom-right panel to enter selection mode. In this
  // mode every drag (mouse or touch) draws a selection box. After one selection
  // completes the mode auto-exits so normal panning resumes.
  const [selMode, setSelMode] = useState(false)
  const [selBox, setSelBox] = useState<{
    startX: number; startY: number; currentX: number; currentY: number
  } | null>(null)
  const selModeRef = useRef(false)
  selModeRef.current = selMode

  const handleSelStart = useCallback((clientX: number, clientY: number) => {
    if (!selModeRef.current) return
    setSelBox({ startX: clientX, startY: clientY, currentX: clientX, currentY: clientY })
  }, [])
  const handleSelMove = useCallback((clientX: number, clientY: number) => {
    setSelBox((prev) => (prev ? { ...prev, currentX: clientX, currentY: clientY } : prev))
  }, [])
  const handleSelEnd = useCallback(() => {
    if (!selBox) return
    const x1 = Math.min(selBox.startX, selBox.currentX)
    const y1 = Math.min(selBox.startY, selBox.currentY)
    const x2 = Math.max(selBox.startX, selBox.currentX)
    const y2 = Math.max(selBox.startY, selBox.currentY)
    const nodeEls = document.querySelectorAll('.react-flow__node')
    const selectedIds = new Set<string>()
    nodeEls.forEach((el) => {
      const rect = el.getBoundingClientRect()
      const intersects = rect.left < x2 && rect.right > x1 && rect.top < y2 && rect.bottom > y1
      const nodeId = el.getAttribute('data-id')
      if (nodeId && intersects) selectedIds.add(nodeId)
    })
    setNodesRef.current((nds) => nds.map((n) => ({ ...n, selected: selectedIds.has(n.id) })))
    setSelBox(null)
    setSelMode(false)
  }, [selBox])

  const selPointerDown = useCallback((e: React.PointerEvent) => {
    handleSelStart(e.clientX, e.clientY)
  }, [handleSelStart])
  const selPointerMove = useCallback((e: React.PointerEvent) => {
    handleSelMove(e.clientX, e.clientY)
  }, [handleSelMove])
  const selPointerUp = useCallback(() => {
    handleSelEnd()
  }, [handleSelEnd])

  const handleTouchStart = useCallback((e: ReactTouchEvent) => {
    const t = e.touches[0]
    handleSelStart(t.clientX, t.clientY)
  }, [handleSelStart])
  const handleTouchMove = useCallback((e: ReactTouchEvent) => {
    const t = e.touches[0]
    handleSelMove(t.clientX, t.clientY)
  }, [handleSelMove])
  const handleTouchEnd = useCallback(() => {
    handleSelEnd()
  }, [handleSelEnd])

  const selectionRef = useRef<{ nodes: Node[]; edges: Edge[] }>({ nodes: [], edges: [] })
  // 重建节点/边时用来把选中态重新贴回去：React Flow 的选中只存在节点对象
  // 的 selected 上，每次状态轮询重建数组都会丢。
  const selectedNodeIdsRef = useRef<ReadonlySet<string>>(new Set())
  const selectedEdgeIdsRef = useRef<ReadonlySet<string>>(new Set())
  const [layoutSnapshot, setLayoutSnapshot] = useState<LayoutSnapshot>({})
  const layoutSnapshotRef = useRef(layoutSnapshot)
  layoutSnapshotRef.current = layoutSnapshot
  const [setContainerEl, sizesRef] = useReactFlowNodeSizes()
  // ReactFlow 容器元素同时交给尺寸测量 hook 和宽度变化观察器使用。
  const canvasContainerRef = useRef<HTMLDivElement | null>(null)
  const setCanvasContainer = useCallback(
    (el: HTMLDivElement | null) => {
      canvasContainerRef.current = el
      setContainerEl(el)
    },
    [setContainerEl],
  )

  const canvas: FlatCanvas | null = useMemo(() => (tp ? canvasFromFlat(tp.nodes, tp.wires) : null), [tp])

  const externallyDisabledSet = useMemo(() => (tp ? externallyDisabledSlotIds(tp) : new Set<string>()), [tp])

  // 应急链路节点集合：应急请求入口本身 + 其下游所有节点，用于注入关键色。
  const emergencyNodeIds = useMemo(() => {
    const ids = new Set<string>()
    if (!tp) return ids
    const entries = tp.nodes.filter(isEmergencyEntry)
    if (entries.length === 0) return ids
    for (const node of tp.nodes) {
      if (entries.some((entry) => node.id === entry.id || reaches(tp.wires, entry.id, node.id))) {
        ids.add(node.id)
      }
    }
    return ids
  }, [tp])

  const accentStyleOf = (nodeId: string): CSSProperties | undefined => {
    if (!emergencyNodeIds.has(nodeId)) return undefined
    return { '--node-accent': 'var(--warning)' } as CSSProperties
  }

  const providerByName = useMemo(() => {
    const map = new Map<string, Provider>()
    for (const p of providers ?? []) map.set(p.name, p)
    return map
  }, [providers])

  const providerById = useMemo(() => {
    const map = new Map<string, Provider>()
    for (const p of providers ?? []) map.set(p.id, p)
    return map
  }, [providers])

  const updateTopologyNodes = useCallback(
    (updater: (nodes: readonly FlatNode[]) => readonly FlatNode[]) => {
      const cur = tpRef.current
      if (!cur) return
      const nodes = updater(cur.nodes)
      // Rebuild wires from the persisted topology instead of the live ReactFlow
      // edges: edgesRef can lag behind state updates (or miss model edges),
      // which made every node-only change (adding an entry, adding a slot item,
      // reordering) drop wires. canvasFromFlat collapses the current wires, and
      // flatWiresFromCanvas re-expands them, so the round-trip is stable while
      // still picking up provider primary changes.
      const collapsed = canvasFromFlat(nodes, cur.wires)
      const wires = flatWiresFromCanvas({
        topLevel: collapsed.topLevel,
        providers: collapsed.providers,
        providerSlotOf: collapsed.providerSlotOf,
        canvasWires: collapsed.canvasWires,
      })
      const next: FlatTopology = { nodes, wires }
      if (sameFlatTopology(cur, next)) return
      commitHistory(cur)
      beginFlowIsolationRef.current()
      setTopology(next)
      markDirty()
    },
    [setTopology, markDirty, commitHistory],
  )

  const commitCanvasWires = useCallback(
    (nextWires: readonly FlatWire[]) => {
      const cur = tpRef.current
      if (!cur) return
      const collapsed = canvasFromFlat(cur.nodes, cur.wires)
      const wires = flatWiresFromCanvas({
        topLevel: collapsed.topLevel,
        providers: collapsed.providers,
        providerSlotOf: collapsed.providerSlotOf,
        canvasWires: nextWires,
      })
      const next: FlatTopology = { nodes: cur.nodes, wires }
      if (sameFlatTopology(cur, next)) return
      commitHistory(cur)
      beginFlowIsolationRef.current()
      setTopology(next)
      markDirty()
    },
    [setTopology, markDirty, commitHistory],
  )

  const handleChangeSlotEntry = useCallback(
    (slotId: string, slotType: SlotType, next: SlotEntry) => {
      const cur = tpRef.current
      if (!cur) return
      const node = cur.nodes.find((n) => n.id === slotId && n.kind === 'slot')
      if (!node) return
      const current = node.entries ?? []
      const idx = current.findIndex((e) => e.index === next.index)
      const raw = idx >= 0 ? current.map((e) => (e.index === next.index ? next : e)) : [...current, next]
      const entries = raw.map((e, i) => reindexSlotItem(e, i + 1, slotType))
      updateTopologyNodes((list) =>
        list.map((n) => (n.id === slotId && n.kind === 'slot' ? { ...n, entries } : n)),
      )
    },
    [updateTopologyNodes],
  )

  const handleToggleSlotEnabled = useCallback(
    (slotId: string, enabled: boolean) => {
      updateTopologyNodes((list) =>
        list.map((n) =>
          n.id === slotId && n.kind === 'slot'
            ? { ...n, enabled, ...(enabled ? {} : { deadlineAt: null }) }
            : n,
        ),
      )
    },
    [updateTopologyNodes],
  )

  const handleStartSlotCapture = useCallback(
    (slotId: string, deadlineAt: number) => {
      updateTopologyNodes((list) =>
        list.map((n) =>
          n.id === slotId && n.kind === 'slot'
            ? { ...n, enabled: true, deadlineAt: deadlineAt }
            : n,
        ),
      )
    },
    [updateTopologyNodes],
  )

  const handleSetSlotDeadline = useCallback(
    (slotId: string, deadlineAt: number | null) => {
      updateTopologyNodes((list) =>
        list.map((n) => (n.id === slotId && n.kind === 'slot' ? { ...n, deadlineAt: deadlineAt } : n)),
      )
    },
    [updateTopologyNodes],
  )

  const handleDeleteSlotEntry = useCallback(
    (slotId: string, slotType: SlotType, index: number) => {
      const cur = tpRef.current
      if (!cur) return
      const node = cur.nodes.find((n) => n.id === slotId && n.kind === 'slot')
      if (!node) return
      const current = node.entries ?? []
      const surviving = current.filter((e) => e.index !== index)
      if (surviving.length === current.length) return
      const entries = surviving.map((e, i) => reindexSlotItem(e, i + 1, slotType))
      updateTopologyNodes((list) =>
        list.map((n) => (n.id === slotId && n.kind === 'slot' ? { ...n, entries } : n)),
      )
    },
    [updateTopologyNodes],
  )

  const handleReorderSlotEntries = useCallback(
    (slotId: string, slotType: SlotType, fromIndex: number, toIndex: number) => {
      const cur = tpRef.current
      if (!cur) return
      const node = cur.nodes.find((n) => n.id === slotId && n.kind === 'slot')
      if (!node) return
      const sorted = [...(node.entries ?? [])].sort((a, b) => a.index - b.index)
      const from = sorted.findIndex((e) => e.index === fromIndex)
      const to = sorted.findIndex((e) => e.index === toIndex)
      if (from < 0 || to < 0 || from === to) return
      const [moved] = sorted.splice(from, 1)
      sorted.splice(to, 0, moved)
      const entries = sorted.map((e, i) => reindexSlotItem(e, i + 1, slotType))
      updateTopologyNodes((list) =>
        list.map((n) => (n.id === slotId && n.kind === 'slot' ? { ...n, entries } : n)),
      )
    },
    [updateTopologyNodes],
  )

  const duplicateProviderKeys = useMemo(() => {
    if (!tp) return new Set<string>()
    return new Set(findDuplicateActivations(tp.nodes, tp.wires))
  }, [tp])

  const reachableProvidersForEntry = useCallback(
    (entryId: string): Array<{ provider: Provider; active: boolean }> => {
      if (!canvas) return []
      const entryEnabled = canvas.topLevel.find((n) => n.id === entryId && isRequestEntry(n))?.enabled ?? false
      const out = new Map<string, string>()
      for (const w of canvas.canvasWires) out.set(w.source, w.target)
      const result: Array<{ provider: Provider; active: boolean }> = []
      const seen = new Set<string>([entryId])
      let cur = out.get(entryId)
      while (cur && !seen.has(cur)) {
        seen.add(cur)
        const node = canvas.topLevel.find((n) => n.id === cur)
        if (node && isProviderSlot(node)) {
          for (const p of canvas.providers) {
            if (canvas.providerSlotOf.get(p.id) !== cur) continue
            // ID 优先：先按真实供应商 ID 解析记录，旧数据缺 providerId 时按名称兜底
            const provider = p.providerId ? providerById.get(p.providerId) : p.name ? providerByName.get(p.name) : undefined
            if (!provider) continue
            const dupKey = p.providerId ?? p.name ?? ''
            if (!result.some((r) => r.provider.id === provider.id)) {
              result.push({
                provider,
                active:
                  entryEnabled &&
                  p.enabled &&
                  provider.status &&
                  !provider.autoDisabled &&
                  provider.workflowEnabled &&
                  !duplicateProviderKeys.has(dupKey),
              })
            }
          }
        }
        cur = out.get(cur)
      }
      return result
    },
    [canvas, providerById, providerByName, duplicateProviderKeys],
  )

  // Per-run overlay layers: nodeId -> stacked layers, edgeId -> stacked layers.
  // The FlowHub fires onStep per run; the page records each run's current
  // overlay and rebuilds these maps, so overlapping runs stack naturally
  // instead of restarting keyframe animations. Declared before topLevelNodes
  // because it feeds node data.
  const [selectedDebugIds, setSelectedDebugIds] = useState<string[]>([])
  const [selectedExecutor, setSelectedExecutor] = useState<{ slotId: string; token: string } | null>(null)
  const [flowLightDebug, setFlowLightDebug] = useState(false)
  const flowLightDebugRef = useRef(false)
  flowLightDebugRef.current = flowLightDebug
  const [nodeInfoDebug, setNodeInfoDebug] = useState(false)
  const nodeInfoDebugRef = useRef(false)
  nodeInfoDebugRef.current = nodeInfoDebug

  const handleSelectExecutor = useCallback((slotId: string, token: string | null) => {
    rfInstanceRef.current?.setNodes((nds) => nds.map((n) => (n.selected ? { ...n, selected: false } : n)))
    setSelectedExecutor(token ? { slotId, token } : null)
  }, [])
  const [litNodeLayers, setLitNodeLayers] = useState<ReadonlyMap<string, readonly FlowLayerOverlay[]>>(new Map())
  const [litEdgeLayers, setLitEdgeLayers] = useState<ReadonlyMap<string, readonly FlowLayerOverlay[]>>(new Map())
  const litNodeRef = useRef(new Map<string, FlowLayerOverlay[]>())
  const litEdgeRef = useRef(new Map<string, FlowLayerOverlay[]>())
  const runStepsRef = useRef(
    new Map<number, { color: string; step: FlowStep; requestId: string; loop: number; stepIndex: number; stepTotal: number }>(),
  )
  // requestId -> 渠道亲和性是否生效（后端 affinity_reuse 非空）
  const channelAffinityByRequestRef = useRef(new Map<string, boolean>())

  const rebuildLayers = useCallback(() => {
    setLitNodeLayers(new Map(litNodeRef.current))
    setLitEdgeLayers(new Map(litEdgeRef.current))
  }, [])

  const applyStepToLayers = useCallback(
    (runId: number, step: FlowStep, color: string, meta: { requestId: string; loop: number; stepIndex: number; stepTotal: number }) => {
      runStepsRef.current.set(runId, { color, step, requestId: meta.requestId, loop: meta.loop, stepIndex: meta.stepIndex, stepTotal: meta.stepTotal })
      // Clear this run's layers from every previously lit element so the run
      // lights exactly one element at a time — the chain relays step by step
      // instead of accumulating lit nodes/edges behind it.
      for (const [nodeId, layers] of [...litNodeRef.current]) {
        const kept = layers.filter((layer) => layer.runId !== runId)
        if (kept.length === 0) litNodeRef.current.delete(nodeId)
        else litNodeRef.current.set(nodeId, kept)
      }
      for (const [edgeId, layers] of [...litEdgeRef.current]) {
        const kept = layers.filter((layer) => layer.runId !== runId)
        if (kept.length === 0) litEdgeRef.current.delete(edgeId)
        else litEdgeRef.current.set(edgeId, kept)
      }
      if (step.kind === 'node') {
        const existing = litNodeRef.current.get(step.nodeId) ?? []
        existing.push({ runId, color, loop: meta.loop, channelAffinity: channelAffinityByRequestRef.current.get(meta.requestId) ?? false })
        litNodeRef.current.set(step.nodeId, existing)
      } else {
        const existing = litEdgeRef.current.get(step.edgeId) ?? []
        existing.push({ runId, color, loop: meta.loop, channelAffinity: channelAffinityByRequestRef.current.get(meta.requestId) ?? false })
        litEdgeRef.current.set(step.edgeId, existing)
      }
      rebuildLayers()
    },
    [rebuildLayers],
  )

  const removeRunLayers = useCallback((runId: number) => {
    const meta = runStepsRef.current.get(runId)
    if (meta && meta.requestId) {
      // FLOW-DEBUG: disabled
      // const rm = requestMetaRef.current.get(meta.requestId)
      // flowDebug.emit({
      //   requestId: meta.requestId,
      //   model: rm?.model ?? meta.requestId,
      //   provider: rm?.provider ?? null,
      //   runId,
      //   loop: meta.loop,
      //   stepIndex: meta.stepIndex,
      //   stepTotal: meta.stepTotal,
      //   action: 'end',
      // })
    }
    runStepsRef.current.delete(runId)
    for (const [nodeId, layers] of [...litNodeRef.current]) {
      const kept = layers.filter((layer) => layer.runId !== runId)
      if (kept.length === 0) litNodeRef.current.delete(nodeId)
      else litNodeRef.current.set(nodeId, kept)
    }
    for (const [edgeId, layers] of [...litEdgeRef.current]) {
      const kept = layers.filter((layer) => layer.runId !== runId)
      if (kept.length === 0) litEdgeRef.current.delete(edgeId)
      else litEdgeRef.current.set(edgeId, kept)
    }
    rebuildLayers()
  }, [rebuildLayers])

  const modelNodes = useMemo(() => {
    const empty = {
      nodes: [] as Node[],
      entryModels: new Map<string, Array<{ id: string; label: string; active: boolean }>>(),
      modelLinks: [] as Array<{ nodeId: string; entryId: string; modelName: string; active: boolean }>,
    }
    if (!canvas) return empty

    // 全局去重：每个模型名只生成一个节点，所有入口共享。
    // 同时记录每个入口的可达模型列表（用于 handlebar 和连线）。
    const globalModelActive = new Map<string, boolean>()
    const entryModelInfo = new Map<string, Map<string, boolean>>()
    for (const entry of canvas.topLevel) {
      if (!isRequestEntry(entry)) continue
      const reachable = reachableProvidersForEntry(entry.id)
      const perEntry = new Map<string, boolean>()
      for (const { provider, active } of reachable) {
        for (const m of provider.models) {
          const prev = perEntry.get(m.model)
          if (prev === undefined) perEntry.set(m.model, active)
          else if (active) perEntry.set(m.model, true)
          const gPrev = globalModelActive.get(m.model)
          if (gPrev === undefined) globalModelActive.set(m.model, active)
          else if (active) globalModelActive.set(m.model, true)
        }
      }
      entryModelInfo.set(entry.id, perEntry)
    }

    const nodes: Node[] = []
    const modelLinks: Array<{ nodeId: string; entryId: string; modelName: string; active: boolean }> = []
    const entryModels = new Map<string, Array<{ id: string; label: string; active: boolean }>>()

    const sortedModelNames = Array.from(globalModelActive.keys()).sort((a, b) => a.localeCompare(b))
    const palette = flowColors.length > 0 ? flowColors : null
    const colorMap = new Map<string, string>()
    for (const [i, m] of sortedModelNames.entries()) {
      const nodeId = `model-${m}`
      const active = globalModelActive.get(m) ?? false
      const color = palette ? palette[i % palette.length] : 'var(--primary)'
      colorMap.set(m, color)
      nodes.push({
        id: nodeId,
        type: 'modelHub',
        position: layoutSnapshot[nodeId] ?? { x: 20, y: 20 },
        data: { models: [{ id: m, label: m, color, disabled: !active }], simplified: true },
      })
    }
    modelColorRef.current = colorMap

    for (const entry of canvas.topLevel) {
      if (!isRequestEntry(entry)) continue
      const perEntry = entryModelInfo.get(entry.id) ?? new Map()
      const modelNames = Array.from(perEntry.keys()).sort((a, b) => a.localeCompare(b))
      entryModels.set(
        entry.id,
        modelNames.map((m) => ({ id: m, label: m, active: perEntry.get(m) ?? false })),
      )
      for (const m of modelNames) {
        const nodeId = `model-${m}`
        const active = perEntry.get(m) ?? false
        modelLinks.push({ nodeId, entryId: entry.id, modelName: m, active })
      }
    }

    return { nodes, entryModels, modelLinks }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canvas, reachableProvidersForEntry, layoutSnapshot, flowColors])

  const topLevelNodes = useMemo(() => {
    if (!canvas) return [] as Node[]
    return buildCanvasNodes(canvas, {
      providers: providers ?? [],
      positionOf: (id) => layoutSnapshot[id],
      accentStyleOf,
      entryModels: modelNodes.entryModels,
      externallyDisabledIds: externallyDisabledSet,
      disableStatuses,
      slotRules,
      slotRuleStatus,
      refreshRuleType,
      litNodeLayers,
      handlers: {
        onEntryChangeEnabled: (id, enabled) => {
          updateTopologyNodes((list) => {
            const next = list.map((n) => (n.id === id ? { ...n, enabled } : n))
            if (!enabled) return next
            const nextCollapsed = canvasFromFlat(next, tpRef.current?.wires ?? [])
            const entryReaches = new Set<string>()
            let cur = nextCollapsed.canvasWires.find((w) => w.source === id)?.target
            const guard = new Set<string>([id])
            while (cur && !guard.has(cur)) {
              guard.add(cur)
              entryReaches.add(cur)
              cur = nextCollapsed.canvasWires.find((w) => w.source === cur)?.target
            }
            const dup = new Set(findDuplicateActivations(next, tpRef.current?.wires ?? []))
            return next.map((n) => {
              if (n.kind === 'provider' && entryReaches.has(n.id) && dup.has(n.providerId ?? n.name ?? '')) {
                return { ...n, enabled: false }
              }
              return n
            })
          })
        },
        onEntryChangeWeight: (id, weight) => {
          updateTopologyNodes((list) => list.map((n) => (n.id === id ? { ...n, weight } : n)))
        },
        onAddProvider: (id) => handleAddProvider(id),
        onSelectProvider: (id, providerId) => handleSelectProvider(id, providerId),
        onToggleProvider: (providerId, enabled) => {
          updateTopologyNodes((list) => list.map((n) => (n.id === providerId ? { ...n, enabled } : n)))
        },
        onDeleteProvider: (id) => handleDeleteNode(id),
        onReorderProvider: (id, from, to) => handleReorderProvider(id, from, to),
        onCycleStrategy: (id, strategy) => handleCycleProviderStrategy(id, strategy as ProviderStrategy),
        onToggleSlotEnabled: (id, enabled) => handleToggleSlotEnabled(id, enabled),
        onSelectExecutor: (id, token) => handleSelectExecutor(id, token),
        onSaveSwitchConfig: (id, name, config) => {
          updateTopologyNodes((list) =>
            list.map((n) => (n.id === id ? { ...n, name: name !== '' ? name : undefined, config } : n)),
          )
        },
        onChangeSlotEntry: (id, slotType, next) => handleChangeSlotEntry(id, slotType as SlotType, next),
        onDeleteSlotEntry: (id, slotType, index) => handleDeleteSlotEntry(id, slotType as SlotType, index),
        onReorderSlotEntries: (id, slotType, from, to) => handleReorderSlotEntries(id, slotType as SlotType, from, to),
        onSetSlotDeadline: (id, deadlineAt) => handleSetSlotDeadline(id, deadlineAt),
        onStartSlotCapture: (id, deadlineAt) => handleStartSlotCapture(id, deadlineAt),
        onAutoCloseEntry: () => {
          void persistTopology()
        },
      },
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canvas, layoutSnapshot, slotRules, slotRuleStatus, refreshRuleType, modelNodes, externallyDisabledSet, disableStatuses, i18n.language])

  const baseNodes = useMemo(() => [...modelNodes.nodes, ...topLevelNodes], [modelNodes, topLevelNodes])

  const [nodes, setNodes, onNodesChange] = useNodesState(baseNodes)
  const setNodesRef = useRef(setNodes)
  setNodesRef.current = setNodes

  useEffect(() => {
    // 状态轮询会重建 baseNodes；React Flow 的选中态存在节点对象的 selected
    // 上，直接替换会清空用户的选择（按 Delete 也就没东西可删了）。
    setNodes(withPreservedSelection(baseNodes, selectedNodeIdsRef.current))
  }, [baseNodes, setNodes])

  useEffect(() => {
    setNodes((current) =>
      current.map((node) => {
        if (node.type === 'modelHub' || node.type === 'requestEntry' || node.type === 'slot' || node.type === 'switch') {
          const data = node.data as Record<string, unknown>
          const nextData = node.type === 'slot' && data.isProviderSlot
            ? { ...data, providerFlashLayers: litNodeLayers }
            : { ...data, flashLayers: litNodeLayers.get(node.id) }
          return { ...node, data: nextData }
        }
        return node
      }),
    )
  }, [litNodeLayers, setNodes])

  useEffect(() => {
    setNodes((current) =>
      current.map((node) => {
        if (node.type !== 'slot') return node
        const data = node.data as Record<string, unknown>
        return {
          ...node,
          data: {
            ...data,
            selectedExecutorToken: selectedExecutor?.slotId === node.id ? selectedExecutor.token : null,
          },
        }
      }),
    )
  }, [selectedExecutor, setNodes])

  const baseEdges = useMemo<Edge[]>(() => {
    if (!canvas) return []
    const edges: Edge[] = []
    // slot 入线按 canvasWires 顺序分配 targetHandle（= HandlesRail 匿名段的
    // `seg-i` id）：无 targetHandle 的 edge 会被 React Flow 锚到第一个 handle，
    // 导致多线入同一个 slot 时全部挤在第一个点上。
    // 与版本预览共用 canvasWireHandles，避免两处再次跑偏（条件开关分支、
    // slot 多入线曾因此在预览里断线）。
    const handles = canvasWireHandles(canvas.canvasWires, canvas.topLevel)
    for (let i = 0; i < canvas.canvasWires.length; i++) {
      const w = canvas.canvasWires[i]
      edges.push({
        id: wiringEdgeId(w.source, w.target),
        source: w.source,
        target: w.target,
        type: 'flowLight',
        sourceHandle: handles[i].sourceHandle,
        targetHandle: handles[i].targetHandle,
        animated: topologyConfig.edge.animated,
        style: { strokeWidth: topologyConfig.edge.strokeWidth, opacity: WIRE_OPACITY_ACTIVE },
      })
    }
    for (const link of modelNodes.modelLinks) {
      edges.push({
        id: wiringEdgeId(link.nodeId, link.entryId),
        source: link.nodeId,
        target: link.entryId,
        type: 'flowLight',
        sourceHandle: link.modelName,
        targetHandle: link.modelName,
        animated: topologyConfig.edge.animated,
        style: {
          strokeWidth: topologyConfig.edge.strokeWidth,
          opacity: link.active ? WIRE_OPACITY_ACTIVE : WIRE_OPACITY_INACTIVE,
        },
      })
    }
    return edges
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canvas, modelNodes])

  // Merge live edge layers into the base edges so NodeEdge can render the
  // stacked flow dots without touching the persisted edge document.
  const displayEdges = useMemo<Edge[]>(
    () =>
      baseEdges.map((edge) => {
        const layers = litEdgeLayers.get(edge.id)
        if (!layers || layers.length === 0) return edge
        return { ...edge, data: { ...edge.data, layers } }
      }),
    [baseEdges, litEdgeLayers],
  )

  const [edges, setEdges, onEdgesChange] = useEdgesState(displayEdges)
  const edgesRef = useRef(edges)
  edgesRef.current = edges

  useEffect(() => {
    setEdges(withPreservedSelection(displayEdges, selectedEdgeIdsRef.current))
  }, [displayEdges, setEdges])

  // ── Flow light (request_started SSE) ──
  // The backend emits `request_started` when a queued request begins executing
  // and `request_finished` when it ends. While at least one request for a model
  // is active, the primary-color beam loops down its workflow chain; when the
  // last request finishes the beam is removed.
  const canvasRef = useRef<FlatCanvas | null>(null)
  canvasRef.current = canvas
  const flowHubRef = useRef<FlowHub | null>(null)
  const rfInstanceRef = useRef<ReactFlowInstance | null>(null)
  const requestMetaRef = useRef(new Map<string, { model: string; provider: string | null }>())
  const runInfoRef = useRef(new Map<number, { requestId: string; loop: number }>())
  const flowPollingPausedRef = useRef(false)
  const flowEditBoundaryMsRef = useRef<number | null>(null)
  const flowIsolationTimerRef = useRef<number | null>(null)
  const flowSyncGenerationRef = useRef(0)
  // FLOW-DEBUG: mount/unmount the animation tracer. Disabled — re-enable by
  // uncommenting this block and the flowDebug import + call sites.
  // useEffect(() => {
  //   flowDebug.mount()
  //   return () => flowDebug.unmount()
  // }, [])
  useEffect(() => {
    // Use the shared FlowHub singleton so StrictMode double-mounts / route
    // re-entries reuse one run pool and runId counter instead of scheduling
    // duplicate runs for the same active request.
    const hub = getFlowHub()
    flowHubRef.current = hub
    hub.setHandlers({
      onStep: (runId, step, color, meta) => {
        applyStepToLayers(runId, step, color, meta)
        runInfoRef.current.set(runId, { requestId: meta.requestId, loop: meta.loop })
        if (flowLightDebugRef.current) {
          console.log(
            '[流光Debug] run#', runId,
            'step ', meta.stepIndex + 1, '/', meta.stepTotal,
            'loop#', meta.loop,
            step.kind === 'node' ? '激活节点 ' + step.nodeId : '激活连线 ' + step.edgeId,
          )
        }
        // FLOW-DEBUG: disabled
        // const rm = requestMetaRef.current.get(meta.requestId)
        // flowDebug.emit({
        //   requestId: meta.requestId,
        //   model: rm?.model ?? meta.requestId,
        //   provider: rm?.provider ?? null,
        //   runId,
        //   loop: meta.loop,
        //   stepIndex: meta.stepIndex,
        //   stepTotal: meta.stepTotal,
        //   step: step.kind === 'node' ? { kind: 'node', id: step.nodeId } : { kind: 'edge', id: step.edgeId },
        //   action: 'step',
        // })
      },
      onRunEnd: (runId) => removeRunLayers(runId),
    })
    return () => {
      hub.stopAll()
      hub.setHandlers({ onStep: () => {}, onRunEnd: () => {} })
      if (flowIsolationTimerRef.current !== null) window.clearTimeout(flowIsolationTimerRef.current)
      if (flowHubRef.current === hub) flowHubRef.current = null
    }
    // applyStepToLayers / removeRunLayers only capture stable setters and
    // state-update helpers, so binding them once on mount is safe.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Build the ordered node path a request traverses. Prefer the backend's
  // dispatch-time fact (request.pathNodeIds); fall back to the current
  // topology derivation when the fact is missing (affinity/standalone path).
  const resolveLayerPath = useCallback(
    (request: ActiveRequest): readonly string[] | null => {
      if (request.pathNodeIds.length > 0) {
        const modelId = `model-${request.model}`
        return [modelId, ...request.pathNodeIds]
      }
      const chain = computeLightChain(request.model, request.providerId || null, edgesRef.current, canvasRef.current)
      if (!chain || chain.length < 2) return null
      return chain
    },
    [],
  )

  // Poll the active-requests API and spawn one serial run per active request.
  // Each run starts at the model node and plays its steps in order; a fresh
  // run is started every poll cycle, so a request that stays active overlaps
  // its own runs naturally instead of waiting for the previous one to finish.
  const syncFlowLights = useCallback(async () => {
    if (flowPollingPausedRef.current) return
    if (providers === null) return
    const generation = flowSyncGenerationRef.current
    let requests: readonly ActiveRequest[]
    try {
      requests = await dashboardApi.getActiveRequests()
    } catch {
      // The poll failed (expired session, backend down): kill every run and
      // clear its layers immediately instead of leaving stale flow lights
      // looping on data we can no longer confirm is active.
      flowHubRef.current?.stopAll()
      litNodeRef.current.clear()
      litEdgeRef.current.clear()
      runStepsRef.current.clear()
      runInfoRef.current.clear()
      requestMetaRef.current.clear()
      channelAffinityByRequestRef.current.clear()
      rebuildLayers()
      return
    }
    if (flowPollingPausedRef.current || generation !== flowSyncGenerationRef.current) return
    const activeRequestIds = new Set<string>()
    for (const request of requests) {
      if (request.endTime !== null) continue
      if (!requestStartedAfterBoundary(request.startTime, flowEditBoundaryMsRef.current)) continue
      activeRequestIds.add(request.requestId)
      channelAffinityByRequestRef.current.set(request.requestId, request.affinityReuse !== '')
      if ((flowHubRef.current?.activeRunCount(request.requestId) ?? 0) > 0) continue
      const path = resolveLayerPath(request)
      if (!path) continue
      const steps = buildFlowSteps(
        path,
        canvasRef.current,
        {
          providersById: providerById,
          providersByName: providerByName,
          externallyDisabledSlotIds: externallyDisabledSet,
        },
        flowLightDebugRef.current ? (message) => console.log('[流光Debug]', message) : undefined,
      )
      if (steps.length === 0) continue
      const color = modelColorRef.current.get(request.model) ?? 'var(--primary)'
      requestMetaRef.current.set(request.requestId, { model: request.model, provider: request.provider ?? null })
      if (flowLightDebugRef.current) {
        console.log(
          '[流光Debug] 请求', request.requestId,
          'model=', request.model,
          'provider=', request.provider ?? '-',
          '路径来源=', request.pathNodeIds.length > 0 ? '请求事实' : '前端推导',
          'path=', path.join('→'),
        )
      }
      flowHubRef.current?.startRun({ requestId: request.requestId, color, steps })
      // FLOW-DEBUG: disabled
      // if (runId > 0) {
      //   flowDebug.emit({
      //     requestId: request.requestId,
      //     model: request.model,
      //     provider: request.provider ?? null,
      //     runId,
      //     loop: 0,
      //     stepIndex: 0,
      //     stepTotal: steps.length,
      //     action: 'start',
      //   })
      // }
    }
    // Requests that disappeared finish their current pass before being removed.
    const flagged = flowHubRef.current?.stopFinishedRequests(activeRequestIds) ?? []
    for (const runId of flagged) {
      const meta = runStepsRef.current.get(runId)
      if (!meta) continue
      // FLOW-DEBUG: disabled
      // const rm = requestMetaRef.current.get(meta.requestId)
      // flowDebug.emit({
      //   requestId: meta.requestId,
      //   model: rm?.model ?? meta.requestId,
      //   provider: rm?.provider ?? null,
      //   runId,
      //   loop: meta.loop,
      //   stepIndex: meta.stepIndex,
      //   stepTotal: meta.stepTotal,
      //   action: 'graceful',
      // })
    }
  }, [resolveLayerPath, providerById, providerByName, externallyDisabledSet, rebuildLayers])

  const syncFlowLightsRef = useRef(syncFlowLights)
  useEffect(() => {
    syncFlowLightsRef.current = syncFlowLights
  }, [syncFlowLights])

  const beginFlowIsolation = useCallback(() => {
    flowSyncGenerationRef.current += 1
    flowEditBoundaryMsRef.current = Date.now()
    flowPollingPausedRef.current = true
    if (flowIsolationTimerRef.current !== null) window.clearTimeout(flowIsolationTimerRef.current)
    flowHubRef.current?.stopAll()
    runStepsRef.current.clear()
    runInfoRef.current.clear()
    requestMetaRef.current.clear()
    channelAffinityByRequestRef.current.clear()
    litNodeRef.current.clear()
    litEdgeRef.current.clear()
    rebuildLayers()
    flowIsolationTimerRef.current = window.setTimeout(() => {
      flowIsolationTimerRef.current = null
      flowPollingPausedRef.current = false
      void syncFlowLightsRef.current()
    }, 2000)
  }, [rebuildLayers])

  beginFlowIsolationRef.current = beginFlowIsolation

  // baseEdges 重建后重放：清空 overlay 层，立即为仍活跃的请求启动新 run，
  // 让拓扑变化后（如 logOutput 开关）生效节点立即亮起。
  useEffect(() => {
    setEdges(baseEdges)
  }, [baseEdges, setEdges])

  useEffect(() => {
    void syncFlowLights()
    const timer = window.setInterval(() => void syncFlowLights(), FLOW_SYNC_INTERVAL_MS)
    return () => window.clearInterval(timer)
  }, [syncFlowLights])
  const loadLayoutBestEffort = useCallback(async () => {
    try {
      const layout = await dashboardApi.getLayout()
      setLayoutSnapshot(layout.layout)
      lastKnownLayoutVersionRef.current = layout.version
    } catch {
      setLayoutSnapshot({})
      lastKnownLayoutVersionRef.current = null
    }
  }, [])

  const loadData = useCallback(async () => {
    setLoading(true)
    setError(null)
    try {
      const [providers, flat, settings, disableStatuses] = await Promise.all([
        dashboardApi.listProviders({ limit: 1000, offset: 0 }),
        dashboardApi.getFlatTopology(),
        dashboardApi.getSettings(),
        dashboardApi.listProviderDisableStatuses(),
      ])
      setProviders(providers.providers)
      setDisableStatuses(new Map(disableStatuses.map((s) => [s.providerId, s])))
      historyRef.current = []
      redoRef.current = []
      syncHistory()
      setTopology(flat)
      lastKnownVersionRef.current = flat.version ?? null
      dirtyRef.current = false
      setDirty(false)
      setFlowLightDebug(settings.find((s) => s.key === DEBUG_FLOW_LIGHTS_KEY)?.value === 'true')
      setNodeInfoDebug(settings.find((s) => s.key === DEBUG_NODE_INFO_KEY)?.value === 'true')
      const storedActiveHeight = Number(settings.find((s) => s.key === ACTIVE_REQUESTS_HEIGHT_SETTING_KEY)?.value)
      if (Number.isFinite(storedActiveHeight) && storedActiveHeight > 0) {
        setActiveRequestsHeight(storedActiveHeight)
      }
      applyFlowColors(parseFlowColors(settings.find((s) => s.key === FLOW_COLORS_SETTING_KEY)?.value))
      await loadLayoutBestEffort()
    } catch (err) {
      setError(err instanceof Error ? err.message : t('error.loadData'))
    } finally {
      setLoading(false)
    }
  }, [setTopology, syncHistory, loadLayoutBestEffort, applyFlowColors, t])

  useEffect(() => {
    loadData()
  }, [loadData])

  useEffect(() => {
    const timer = window.setInterval(() => {
      void Promise.all([
        dashboardApi.listProviders({ limit: 1000, offset: 0 }),
        dashboardApi.listProviderDisableStatuses(),
      ])
        .then(([{ providers }, disableStatuses]) => {
          setProviders(providers)
          setDisableStatuses(new Map(disableStatuses.map((s) => [s.providerId, s])))
        })
        .catch(() => {})
    }, PROVIDER_REFRESH_MS)
    return () => window.clearInterval(timer)
  }, [])

  const persistTopology = useCallback(async () => {
    const cur = tpRef.current
    if (!cur) return
    try {
      const saved = await dashboardApi.saveFlatTopology(cur)
      lastKnownVersionRef.current = saved.version ?? null
      if (tpRef.current !== cur) {
        // 保存期间又有改动：保持 dirty 并立即再存一次最新拓扑，避免把
        // 新改动误清掉。
        void persistTopology()
        return
      }
      dirtyRef.current = false
      setDirty(false)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t('toast.saveRetry'))
      // 失败后 1 秒自动重试，直到成功，避免改动静默丢失。
      if (persistRetryRef.current !== null) window.clearTimeout(persistRetryRef.current)
      persistRetryRef.current = window.setTimeout(() => {
        persistRetryRef.current = null
        void persistTopology()
      }, 1000)
    }
  }, [t])

  const persistLayoutSnapshot = useCallback((snapshot: LayoutSnapshot) => {
    setLayoutSnapshot(snapshot)
    void dashboardApi.saveLayout(snapshot)
      .then(({ version }) => {
        lastKnownLayoutVersionRef.current = version
      })
      .catch((err: unknown) => {
        toast.error(err instanceof Error ? err.message : t('toast.layoutSaveFailed'))
      })
  }, [t])

  useEffect(() => {
    if (!dirty) return
    const timer = setTimeout(() => {
      void persistTopology()
    }, 400)
    return () => clearTimeout(timer)
  }, [dirty, persistTopology])

  useEffect(() => {
    return () => {
      if (persistRetryRef.current !== null) window.clearTimeout(persistRetryRef.current)
    }
  }, [])

  useEffect(() => {
    if (!dirty) return
    const handler = (event: BeforeUnloadEvent) => {
      event.preventDefault()
      event.returnValue = ''
    }
    window.addEventListener('beforeunload', handler)
    return () => window.removeEventListener('beforeunload', handler)
  }, [dirty])

  // Poll the backend topology version every 5s. If another tab saved, the
  // backend version diverges from the version we loaded/saved last — surface a
  // refresh prompt. Polling never overwrites the local topology.
  useEffect(() => {
    const check = async () => {
      const cur = tpRef.current
      if (!cur) return
      try {
        const flat = await dashboardApi.getFlatTopology()
        const known = lastKnownVersionRef.current
        if (known === null || flat.version === undefined) return
        if (flat.version === known) return
        toast.error(t('toast.topologyChangedElsewhere'))
        lastKnownVersionRef.current = flat.version
      } catch {
        // transient network error — the next tick retries silently
      }
    }
    const timer = window.setInterval(() => {
      void check()
    }, 5000)
    return () => window.clearInterval(timer)
  }, [t])

  // Poll the backend layout version every 5s. If another tab saved a layout,
  // the backend version diverges from the version we loaded/saved last —
  // surface a refresh prompt. Polling never overwrites the local layout.
  useEffect(() => {
    const timer = window.setInterval(async () => {
      const known = lastKnownLayoutVersionRef.current
      if (known === null) return
      try {
        const { version } = await dashboardApi.getLayout()
        if (version > known) {
          toast.error(t('toast.layoutChangedElsewhere'))
          lastKnownLayoutVersionRef.current = version
        }
      } catch {
        // transient error, next tick retries
      }
    }, 5000)
    return () => window.clearInterval(timer)
  }, [t])

  // One-shot retry after 5s if the initial layout GET failed — give the
  // backend one more chance before settling on default positions. If it still
  // fails, toast once and leave the ref null; the poll above then skips.
  useEffect(() => {
    const timer = window.setTimeout(async () => {
      if (lastKnownLayoutVersionRef.current !== null) return
      try {
        const { layout, version } = await dashboardApi.getLayout()
        setLayoutSnapshot(layout)
        lastKnownLayoutVersionRef.current = version
      } catch (err) {
        toast.error(err instanceof Error ? err.message : t('toast.layoutLoadFailed'))
      }
    }, 5000)
    return () => window.clearTimeout(timer)
  }, [t])

  const handlePaneClick = useCallback(() => {
    setSelectedExecutor(null)
  }, [])

  const handlePaneContextMenu = useCallback((event: ReactMouseEvent) => {
    event.preventDefault()
    if (!(event.target instanceof Element)) return
    if (event.target.closest('.react-flow__node')) return
    setMenuState({ x: event.clientX, y: event.clientY, open: true, mode: 'cursor' })
  }, [])

  const handleNodeClick = useCallback((_event: ReactMouseEvent) => {
  }, [])

  const handleNodeContextMenu = useCallback((event: ReactMouseEvent, _node: Node) => {
    event.preventDefault()
  }, [])

  const handleConnect = useCallback(
    (connection: Connection) => {
      const { source, target, sourceHandle } = connection
      if (!source || !target) return
      const nodes = tpRef.current?.nodes ?? []
      const isSwitchSource = nodes.find((n) => n.id === source)?.kind === 'switch'
      const wiring = canvasWiresFromEdges(edgesRef.current)
      const reason = invalidConnectionReason(nodes, wiring, source, target)
      if (reason) {
        toast.error(reason)
        return
      }
      const newEdge: Edge = {
        id: wiringEdgeId(source, target),
        source,
        target,
        type: 'flowLight',
        sourceHandle,
        targetHandle: connection.targetHandle,
        animated: topologyConfig.edge.animated,
        style: { strokeWidth: topologyConfig.edge.strokeWidth, opacity: WIRE_OPACITY_ACTIVE },
      }
      // 单出边节点：新连线替换同源旧线。条件开关：是/否各输出一条，按分支
      // （sourceHandle）替换——重拖同分支换目标，另一分支的线不受影响。
      const next = isSwitchSource
        ? [...edgesRef.current.filter((e) => e.source !== source || e.sourceHandle !== sourceHandle), newEdge]
        : [...edgesRef.current.filter((e) => e.source !== source), newEdge]
      setEdges(next)
      commitCanvasWires(canvasWiresFromEdges(next))
    },
    [setEdges, commitCanvasWires],
  )

  const handleReconnect = useCallback(
    (oldEdge: Edge, newConnection: Connection) => {
      const { source, target } = newConnection
      if (!source || !target) return
      const rest = edgesRef.current.filter((e) => e.id !== oldEdge.id)
      const reason = invalidConnectionReason(tpRef.current?.nodes ?? [], canvasWiresFromEdges(rest), source, target)
      if (reason) {
        toast.error(reason)
        return
      }
      const reconnected: Edge = {
        ...oldEdge,
        id: wiringEdgeId(source, target),
        source,
        target,
        type: 'flowLight',
        sourceHandle: newConnection.sourceHandle,
        targetHandle: newConnection.targetHandle,
      }
      const next = [...rest, reconnected]
      setEdges(next)
      commitCanvasWires(canvasWiresFromEdges(next))
    },
    [setEdges, commitCanvasWires],
  )

  // 拖任一端子松开在空白处：onReconnect 只处理落到有效 handle 的重连，
  // 这里把无效落点当作「断开该线」处理（isValid=false 即没落在 handle 上）。
  const handleReconnectEnd = useCallback(
    (_event: MouseEvent | TouchEvent, edge: Edge, _handleType: HandleType, connectionState: FinalConnectionState) => {
      if (connectionState.isValid) return
      if (!edgesRef.current.some((e) => e.id === edge.id)) return
      const next = edgesRef.current.filter((e) => e.id !== edge.id)
      setEdges(next)
      commitCanvasWires(canvasWiresFromEdges(next))
    },
    [setEdges, commitCanvasWires],
  )

const handleSelectionChange = useCallback((params: { nodes: Node[]; edges: Edge[] }) => {
    selectionRef.current = { nodes: params.nodes, edges: params.edges }
    selectedNodeIdsRef.current = new Set(params.nodes.map((n) => n.id))
    selectedEdgeIdsRef.current = new Set(params.edges.map((e) => e.id))
    setSelectedDebugIds(params.nodes.map((n) => n.id))
    if (params.nodes.length > 0) setSelectedExecutor(null)
  }, [])

  const handleDeleteSelectedEdges = useCallback(() => {
    const wiringIds = new Set(selectionRef.current.edges.filter((e) => !e.source.startsWith('model-')).map((e) => e.id))
    if (wiringIds.size === 0) return
    const next = edgesRef.current.filter((e) => !wiringIds.has(e.id))
    setEdges(next)
    commitCanvasWires(canvasWiresFromEdges(next))
  }, [setEdges, commitCanvasWires])

  const handleDeleteNode = useCallback(
    (nodeId: string) => {
      const cur = tpRef.current
      if (!cur) return
      const collapsed = canvasFromFlat(cur.nodes, cur.wires)
      const removedIds = [nodeId]
      for (const p of collapsed.providers) {
        if (collapsed.providerSlotOf.get(p.id) === nodeId) removedIds.push(p.id)
      }
      const removed = new Set(removedIds)
      const nodes = cur.nodes.filter((n) => !removed.has(n.id))
      const nextEdges = edgesRef.current.filter((e) => !removed.has(e.source) && !removed.has(e.target))
      const wires = rerouteWiresAroundRemoved(cur.wires, removedIds)
      commitHistory(cur)
      beginFlowIsolation()
      setTopology({ nodes, wires })
      setEdges(nextEdges)
      markDirty()
    },
    [setTopology, setEdges, markDirty, commitHistory, beginFlowIsolation],
  )

  const handleDeleteNodes = useCallback(
    (nodeIds: readonly string[]) => {
      const cur = tpRef.current
      if (!cur) return
      const collapsed = canvasFromFlat(cur.nodes, cur.wires)
      const idSet = new Set(nodeIds)
      const removedIds = [...nodeIds]
      for (const p of collapsed.providers) {
        const parent = collapsed.providerSlotOf.get(p.id)
        if (parent && idSet.has(parent)) removedIds.push(p.id)
      }
      const removed = new Set(removedIds)
      const nodes = cur.nodes.filter((n) => !removed.has(n.id))
      const nextEdges = edgesRef.current.filter((e) => !removed.has(e.source) && !removed.has(e.target))
      const wires = rerouteWiresAroundRemoved(cur.wires, removedIds)
      commitHistory(cur)
      beginFlowIsolation()
      setTopology({ nodes, wires })
      setEdges(nextEdges)
      markDirty()
    },
    [setTopology, setEdges, markDirty, commitHistory, beginFlowIsolation],
  )

  const [confirmDelete, setConfirmDelete] = useState<{ nodeCount: number; edgeCount: number; executorToken?: string } | null>(null)

  // 把当前拾取中的 executor 解析成可删除的目标：可能是 provider 子节点
  // （按节点 id 删除），也可能是普通插槽的 entry（按 entry.id 找到 index
  // 后走 handleDeleteSlotEntry）。
  const resolveExecutorTarget = useCallback((): { slotId: string; token: string } | null => {
    if (!selectedExecutor || !canvas) return null
    const slotNode = canvas.topLevel.find((n) => n.id === selectedExecutor.slotId && n.kind === 'slot')
    if (!slotNode) return null
    return selectedExecutor
  }, [selectedExecutor, canvas])

  const executeDeleteSelected = useCallback(() => {
    const topLevelIds = selectionRef.current.nodes
      .filter((n) => n.type === 'requestEntry' || n.type === 'slot' || n.type === 'switch')
      .map((n) => n.id)
    if (topLevelIds.length > 0) {
      handleDeleteNodes(topLevelIds)
    } else if (confirmDelete?.executorToken && canvas) {
      // executor 拾取态：先看是不是 provider 子节点，否则按 slot entry 删除。
      const isProvider = canvas.providers.some((p) => p.id === confirmDelete.executorToken)
      if (isProvider) {
        handleDeleteNode(confirmDelete.executorToken)
      } else {
        const slotNode = canvas.topLevel.find(
          (n) => n.id === selectedExecutor?.slotId && n.kind === 'slot',
        )
        const slotType = slotNode?.slotType as SlotType | undefined
        if (slotNode && slotType) {
          const entry = (slotNode.entries ?? []).find((e) => e.id === confirmDelete.executorToken)
          if (entry) handleDeleteSlotEntry(slotNode.id, slotType, entry.index)
        }
      }
      setSelectedExecutor(null)
    } else if (selectionRef.current.edges.some((e) => !e.source.startsWith('model-'))) {
      handleDeleteSelectedEdges()
    }
  }, [confirmDelete, canvas, selectedExecutor, handleDeleteNodes, handleDeleteNode, handleDeleteSlotEntry, handleDeleteSelectedEdges])

  const requestDeleteSelected = useCallback(() => {
    const topLevelIds = selectionRef.current.nodes.filter(
      (n) => n.type === 'requestEntry' || n.type === 'slot' || n.type === 'switch',
    )
    const edgeCount = selectionRef.current.edges.filter((e) => !e.source.startsWith('model-')).length
    if (topLevelIds.length > 0 || edgeCount > 0) {
      // 只选中了连线：直接断开，不弹确认框；涉及节点删除才需要确认。
      if (topLevelIds.length === 0) {
        handleDeleteSelectedEdges()
        return
      }
      setConfirmDelete({ nodeCount: topLevelIds.length, edgeCount })
      return
    }
    // executor 拾取态：可能是 provider 子节点，也可能是某个普通插槽里的 entry。
    if (resolveExecutorTarget() && selectedExecutor && canvas) {
      const isProvider = canvas.providers.some((p) => p.id === selectedExecutor.token)
      if (isProvider) {
        setConfirmDelete({ nodeCount: 1, edgeCount: 0, executorToken: selectedExecutor.token })
      } else {
        const slotNode = canvas.topLevel.find((n) => n.id === selectedExecutor.slotId && n.kind === 'slot')
        const slotType = slotNode?.slotType as SlotType | undefined
        const entry = slotNode ? (slotNode.entries ?? []).find((e) => e.id === selectedExecutor.token) : undefined
        if (slotNode && slotType && entry) {
          setConfirmDelete({ nodeCount: 1, edgeCount: 0, executorToken: selectedExecutor.token })
        }
      }
    }
  }, [selectedExecutor, canvas, resolveExecutorTarget, handleDeleteSelectedEdges])

  const handleUndo = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const before = historyRef.current.pop()
    if (!before) return
    redoRef.current.push(cur)
    beginFlowIsolation()
    setTopology(before)
    syncHistory()
  }, [setTopology, syncHistory, beginFlowIsolation])

  const handleRedo = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const next = redoRef.current.pop()
    if (!next) return
    historyRef.current.push(cur)
    beginFlowIsolation()
    setTopology(next)
    syncHistory()
  }, [setTopology, syncHistory, beginFlowIsolation])

  const handleCopy = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const selectedIds = new Set(selectionRef.current.nodes.map((n) => n.id))
    const snapshot = buildCopySnapshot(cur.nodes, cur.wires, selectedIds)
    if (!snapshot) {
      toast.info(t('toast.nothingToCopy'))
      return
    }
    clipboardRef.current = snapshot
  }, [t])

  const handlePaste = useCallback(() => {
    const snapshot = clipboardRef.current
    const cur = tpRef.current
    if (!snapshot || !cur) return
    const result = pasteTopologySnapshot(snapshot, new Set(cur.nodes.map((n) => n.id)))
    if (!result) return
    commitHistory(cur)
    const layout = { ...layoutSnapshotRef.current }
    const fallbackPos = { x: topologyConfig.initialPositions.slot.x, y: topologyConfig.initialPositions.slot.y }
    for (const original of snapshot.nodes) {
      const fresh = result.idMap.get(original.id)
      if (!fresh) continue
      const pos = layout[original.id] ?? fallbackPos
      layout[fresh] = { x: pos.x + 40, y: pos.y + 40 }
    }
    persistLayoutSnapshot(layout)
    beginFlowIsolation()
    setTopology({ nodes: [...cur.nodes, ...result.nodes], wires: [...cur.wires, ...result.wires] })
    markDirty()
  }, [commitHistory, setTopology, persistLayoutSnapshot, markDirty, beginFlowIsolation])

  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      const el = event.target as HTMLElement | null
      const inEditable = !!el && !!el.closest('input, textarea, select, [contenteditable="true"]')
      // A real text selection (for example in the agent panel next to the
      // canvas) owns the clipboard: let the browser copy it instead of
      // treating Cmd/Ctrl+C as "copy nodes".
      const text = window.getSelection()?.toString() ?? ''
      const selectingText = text.trim().length > 0
      const ownsKeyboard = inEditable || selectingText
      const mod = event.ctrlKey || event.metaKey
      const key = event.key.toLowerCase()

      if (mod && key === 'z') {
        if (ownsKeyboard) return
        event.preventDefault()
        if (event.shiftKey) handleRedo()
        else handleUndo()
        return
      }
      if (mod && key === 'y') {
        if (ownsKeyboard) return
        event.preventDefault()
        handleRedo()
        return
      }
      if (mod && key === 'c') {
        if (ownsKeyboard) return
        event.preventDefault()
        handleCopy()
        return
      }
      if (mod && key === 'v') {
        if (ownsKeyboard) return
        event.preventDefault()
        handlePaste()
        return
      }

      if (event.key !== 'Delete' && event.key !== 'Backspace') return
      if (ownsKeyboard) return
      const topLevelIds = selectionRef.current.nodes.filter(
        (n) => n.type === 'requestEntry' || n.type === 'slot' || n.type === 'switch',
      )
      const hasEdges = selectionRef.current.edges.some((e) => !e.source.startsWith('model-'))
      if (topLevelIds.length === 0 && !hasEdges && !selectedExecutor) return
      event.preventDefault()
      requestDeleteSelected()
    }
    window.addEventListener('keydown', handler)
    return () => window.removeEventListener('keydown', handler)
  }, [requestDeleteSelected, selectedExecutor, handleUndo, handleRedo, handleCopy, handlePaste])

  const handleNodesChange = useCallback(
    (changes: Parameters<typeof onNodesChange>[0]) => {
      onNodesChange(changes)
      let snapshot: LayoutSnapshot | null = null
      for (const change of changes) {
        if (change.type === 'position' && change.position && !change.dragging) {
          if (snapshot === null) snapshot = { ...layoutSnapshotRef.current }
          snapshot[change.id] = change.position
        }
      }
      if (snapshot !== null) persistLayoutSnapshot(snapshot)
    },
    [onNodesChange, persistLayoutSnapshot],
  )

  const handleAutoLayout = useCallback(() => {
    if (!canvas) return
    const positions = layoutFlatCanvas(canvas, baseNodes, {
      nodeGap: topologyConfig.layout.nodeGap,
      rowGap: topologyConfig.layout.rowGap,
      modelHubGap: topologyConfig.layout.modelHubGap,
      groupGap: topologyConfig.layout.groupGap,
      marginX: topologyConfig.layout.marginX,
      marginY: topologyConfig.layout.marginY,
      freeSlotRowWidthFactor: ALL_SLOT_TYPES.length + 2,
      slotBaseWidth: topologyConfig.render.slot.shellMinWidth,
    }, sizesRef.current)
    const next: LayoutSnapshot = {}
    for (const [id, pos] of Object.entries(positions)) {
      const node = baseNodes.find((n) => n.id === id)
      if (node) next[id] = pos
    }
    persistLayoutSnapshot(next)
    setNodes(baseNodes.map((n) => (next[n.id] ? { ...n, position: next[n.id] } : n)))
  }, [canvas, sizesRef, baseNodes, setNodes, persistLayoutSnapshot])

  // Fit every node into the visible canvas as large as possible without
  // overflowing: fitView scales the node bounding box to the viewport, so
  // padding 0 + an effectively unbounded maxZoom yields the largest layout
  // that still fits entirely inside the page.
  const handleFitAll = useCallback(() => {
    rfInstanceRef.current?.fitView({ padding: 0.05, minZoom: 0.01, maxZoom: 64, duration: 300 })
  }, [])

  // 左侧 agent 面板展开/收起、右侧管理面板拖动/收起或窗口宽度变化后，画布宽度会变。
  // 等宽度稳定再重新适配视口：节点全部可见并缩放到新的画布大小（fitView 同时居中）；
  // 只响应宽度变化，上下分割条改变高度时不触发。
  const refitViewOnResize = useCallback(() => {
    handleFitAll()
  }, [handleFitAll])

  useEffect(() => {
    const el = canvasContainerRef.current
    if (!el) return
    let lastWidth = Math.round(el.clientWidth)
    let timer: number | null = null
    const observer = new ResizeObserver((entries) => {
      const width = Math.round(entries[0]?.contentRect.width ?? el.clientWidth)
      if (width === lastWidth) return
      lastWidth = width
      if (timer !== null) window.clearTimeout(timer)
      timer = window.setTimeout(() => {
        timer = null
        refitViewOnResize()
      }, VIEW_RECENTER_DEBOUNCE_MS)
    })
    observer.observe(el)
    return () => {
      observer.disconnect()
      if (timer !== null) window.clearTimeout(timer)
    }
  }, [loading, error, refitViewOnResize])

  // 已有节点的下边界：高度优先取画布 DOM 的实测值——页面刚挂载时尺寸表
  // （sizesRef）还是空的，兜底高度会把带供应商卡的高插槽算矮，新内容就会压上去。
  // 读 offsetHeight 会同步触发布局计算，这里只读一遍。
  const canvasBottomOfExisting = useCallback(
    (skip?: ReadonlySet<string>): number | null => {
      const domHeights = new Map<string, number>()
      canvasContainerRef.current
        ?.querySelectorAll<HTMLElement>('.react-flow__node[data-id]')
        .forEach((el) => {
          const id = el.dataset.id
          if (id) domHeights.set(id, el.offsetHeight)
        })
      const layout = layoutSnapshotRef.current
      let maxBottom: number | null = null
      for (const [id, pos] of Object.entries(layout)) {
        if (skip?.has(id)) continue
        // 实测高度包含插槽里的供应商卡，下一行不会被高插槽压住。
        const height =
          domHeights.get(id) ?? sizesRef.current.get(id)?.height ?? topologyConfig.fallbackNodeSize.height
        const bottom = pos.y + height
        maxBottom = maxBottom === null ? bottom : Math.max(maxBottom, bottom)
      }
      return maxBottom
    },
    [sizesRef],
  )

  // New nodes have no layout-snapshot record, so without an explicit position
  // they all fall back to the same hardcoded default and stack on top of each
  // other. Place each fresh node in a new row below every existing node, so the
  // addition is immediately visible. alignTo 'leftmostEntry' lines the new row
  // up with the leftmost request entry instead of the generic left edge.
  const placeNewNodes = useCallback(
    (
      placements: ReadonlyArray<{ id: string; width: number }>,
      options?: { readonly alignTo?: 'leftmostEntry' },
    ) => {
      const layout = layoutSnapshotRef.current
      const maxBottom = canvasBottomOfExisting()
      const baseY =
        maxBottom === null ? topologyConfig.initialPositions.slot.y : maxBottom + topologyConfig.layout.rowGap

      let startX = topologyConfig.initialPositions.provider.x
      if (options?.alignTo === 'leftmostEntry') {
        const entryXs = (tpRef.current?.nodes ?? [])
          .filter(isRequestEntry)
          .map((node) => layout[node.id]?.x)
          .filter((x): x is number => typeof x === 'number')
        if (entryXs.length > 0) startX = Math.min(...entryXs)
      } else {
        for (const [id, pos] of Object.entries(layout)) {
          if (!id.startsWith('model-') && pos.x < startX) startX = pos.x
        }
      }

      const next = { ...layout }
      let cursorX = startX
      for (const p of placements) {
        if (next[p.id]) continue
        next[p.id] = { x: cursorX, y: baseY }
        cursorX += p.width + topologyConfig.layout.nodeGap
      }
      persistLayoutSnapshot(next)
    },
    [canvasBottomOfExisting, persistLayoutSnapshot, sizesRef],
  )

  // 等画布量出节点尺寸：页面刚挂载时尺寸表还是空的，兜底高度会把带供应商卡的
  // 插槽算矮，新块就会压到已有工作流上。测量 hook 挂载后会用 rAF 重试一秒，通常
  // 一两帧就有值；隐藏标签页 rAF 不跑，用超时兜底。
  const waitForNodeSizes = useCallback(async (): Promise<void> => {
    if (sizesRef.current.size > 0) return
    const deadline = performance.now() + NODE_SIZE_WAIT_MS
    await new Promise<void>((resolve) => {
      let done = false
      const finish = () => {
        if (done) return
        done = true
        window.clearTimeout(timer)
        resolve()
      }
      const timer = window.setTimeout(finish, NODE_SIZE_WAIT_MS)
      const step = () => {
        if (done) return
        if (sizesRef.current.size > 0 || performance.now() > deadline) {
          finish()
          return
        }
        requestAnimationFrame(step)
      }
      requestAnimationFrame(step)
    })
  }, [sizesRef])

  // 自动接入的新工作流（供应商保存后自动建的那条）：单独按自动布局摆一次，整块
  // 落到已有内容下方两倍行距处——和现有工作流之间留一条明显的空档；已有节点一个
  // 都不动。新节点还没量过尺寸，按插槽最小宽度/兜底尺寸参与布局。
  const placeNewWorkflowBlock = useCallback(
    (result: WorkflowCreated) => {
      const ids = new Set<string>([result.entryId, result.slotId, result.cardId, ...result.slotIds])
      const sizes = new Map<string, { width: number; height: number }>(sizesRef.current)
      for (const id of ids) {
        if (sizes.has(id)) continue
        sizes.set(
          id,
          id === result.entryId
            ? { width: topologyConfig.fallbackNodeSize.width, height: topologyConfig.fallbackNodeSize.height }
            : { width: topologyConfig.render.slot.shellMinWidth, height: topologyConfig.fallbackNodeSize.height },
        )
      }
      const local = layoutFlatCanvas(
        canvasFromFlat(
          result.topology.nodes.filter((n) => ids.has(n.id)),
          result.topology.wires.filter((w) => ids.has(w.source) && ids.has(w.target)),
        ),
        [],
        {
          nodeGap: topologyConfig.layout.nodeGap,
          rowGap: topologyConfig.layout.rowGap,
          modelHubGap: topologyConfig.layout.modelHubGap,
          groupGap: topologyConfig.layout.groupGap,
          marginX: 0,
          marginY: 0,
          freeSlotRowWidthFactor: ALL_SLOT_TYPES.length + 2,
          slotBaseWidth: topologyConfig.render.slot.shellMinWidth,
        },
        sizes,
      )
      const xs = Object.values(local).map((pos) => pos.x)
      const ys = Object.values(local).map((pos) => pos.y)
      if (xs.length === 0) return
      const layout = layoutSnapshotRef.current
      const bottom = canvasBottomOfExisting(ids)
      const top =
        bottom === null ? topologyConfig.initialPositions.slot.y : bottom + topologyConfig.layout.rowGap * 2
      const entryXs = (tpRef.current?.nodes ?? [])
        .filter((n) => isRequestEntry(n) && !ids.has(n.id))
        .map((n) => layout[n.id]?.x)
        .filter((x): x is number => typeof x === 'number')
      const left = entryXs.length > 0 ? Math.min(...entryXs) : topologyConfig.initialPositions.provider.x
      const minX = Math.min(...xs)
      const minY = Math.min(...ys)
      const next: LayoutSnapshot = { ...layout }
      for (const [id, pos] of Object.entries(local)) {
        next[id] = { x: left + (pos.x - minX), y: top + (pos.y - minY) }
      }
      persistLayoutSnapshot(next)
    },
    [canvasBottomOfExisting, persistLayoutSnapshot, sizesRef],
  )

  const handleAddEntry = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const id = `entry-${crypto.randomUUID().slice(0, 8)}`
    const node: FlatNode = { id, kind: 'requestEntry', name: t('node.entry'), enabled: true, weight: 1 }
    const next: FlatTopology = { nodes: [...cur.nodes, node], wires: cur.wires }
    if (sameFlatTopology(cur, next)) return
    commitHistory(cur)
    beginFlowIsolation()
    setTopology(next)
    markDirty()
    placeNewNodes([{ id, width: topologyConfig.fallbackNodeSize.width }])
  }, [setTopology, markDirty, commitHistory, placeNewNodes, beginFlowIsolation, t])

  const handleAddProviderSlot = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const id = `pslot-${crypto.randomUUID().slice(0, 8)}`
    const node: FlatNode = { id, kind: 'slot', slotType: PROVIDER_SLOT_TYPE, enabled: true }
    updateTopologyNodes(() => [...cur.nodes, node])
    placeNewNodes([{ id, width: topologyConfig.render.slot.shellMinWidth }])
  }, [updateTopologyNodes, placeNewNodes])

  const handleAddSlot = useCallback(
    (slotType: RewriteSlotType) => {
      const cur = tpRef.current
      if (!cur) return
      const id = `${slotType}-${crypto.randomUUID().slice(0, 8)}`
      const node: FlatNode = {
        id,
        kind: 'slot',
        slotType,
        enabled: slotType !== 'logOutput',
      }
      updateTopologyNodes(() => [...cur.nodes, node])
      placeNewNodes([{ id, width: topologyConfig.render.slot.shellMinWidth }])
    },
    [updateTopologyNodes, placeNewNodes],
  )

  const handleAddSwitch = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const id = `switch-${crypto.randomUUID().slice(0, 8)}`
    const node: FlatNode = { id, kind: 'switch', enabled: true, config: { providers: [], conditions: [] } }
    updateTopologyNodes(() => [...cur.nodes, node])
    placeNewNodes([{ id, width: topologyConfig.fallbackNodeSize.width }])
  }, [updateTopologyNodes, placeNewNodes])

  const handleAddProvider = useCallback(
    (slotId: string) => {
      const cur = tpRef.current
      if (!cur) return
      const id = `prov-${crypto.randomUUID().slice(0, 8)}`
      // 添加一个"空" provider 卡片，name 留空；由用户在下拉框中自行选择具体供应商。
      const providerNode: FlatNode = { id, kind: 'provider', name: undefined, enabled: true }
      const slotIndex = cur.nodes.findIndex((n) => n.id === slotId)
      if (slotIndex < 0) {
        updateTopologyNodes(() => [...cur.nodes, providerNode])
        return
      }
      // 找到该 slot 的最后一个 provider 子节点，插入其后
      let insertAt = slotIndex + 1
      while (insertAt < cur.nodes.length && cur.nodes[insertAt].kind === 'provider') insertAt++
      const nextNodes = [...cur.nodes.slice(0, insertAt), providerNode, ...cur.nodes.slice(insertAt)]
      updateTopologyNodes(() => nextNodes)
    },
    [updateTopologyNodes],
  )

  const handleSelectProvider = useCallback(
    (nodeId: string, providerId: string) => {
      const cur = tpRef.current
      if (!cur) return
      const provider = providerById.get(providerId)
      if (!provider) return
      const name = provider.name
      const collapsed = canvasFromFlat(cur.nodes, cur.wires)
      const slotId = collapsed.providerSlotOf.get(nodeId)
      let defaultEnabled = true
      if (slotId) {
        const slotInEnabledEntry = cur.nodes.some(
          (n) => n.kind === 'requestEntry' && n.enabled && reaches(cur.wires, n.id, slotId),
        )
        const dup = findDuplicateActivations(cur.nodes, cur.wires)
        // 去重按真实 ID；旧数据（无 providerId）仍按名称参与去重
        const alreadyActive = dup.includes(providerId) || dup.includes(name)
        defaultEnabled = !(slotInEnabledEntry && alreadyActive)
        if (!defaultEnabled) {
          toast.error(t('toast.duplicateProvider', { name }))
        }
      }
      updateTopologyNodes((list) =>
        list.map((n) =>
          n.id === nodeId ? { ...n, name, providerId, enabled: n.enabled && defaultEnabled } : n,
        ),
      )
    },
    [updateTopologyNodes, providerById, t],
  )

  const handleReorderProvider = useCallback(
    (slotId: string, fromIndex: number, toIndex: number) => {
      if (fromIndex === toIndex) return
      updateTopologyNodes((list) => {
        const groupStart = list.findIndex((n) => n.id === slotId)
        if (groupStart < 0) return list
        let groupEnd = groupStart
        while (groupEnd + 1 < list.length && isProvider(list[groupEnd + 1])) groupEnd++
        const children = [...list.slice(groupStart + 1, groupEnd + 1)]
        if (fromIndex < 0 || fromIndex >= children.length || toIndex < 0 || toIndex >= children.length) return list
        const [moved] = children.splice(fromIndex, 1)
        children.splice(toIndex, 0, moved)
        return [...list.slice(0, groupStart + 1), ...children, ...list.slice(groupEnd + 1)]
      })
    },
    [updateTopologyNodes],
  )

  const handleCycleProviderStrategy = useCallback(
    (slotId: string, current: ProviderStrategy) => {
      const next: ProviderStrategy = current === 'sequential' ? 'balanced' : 'sequential'
      updateTopologyNodes((list) => list.map((n) => (n.id === slotId ? { ...n, strategy: next } : n)))
    },
    [updateTopologyNodes],
  )

  const handleAddFullWorkflow = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const suffix = crypto.randomUUID().slice(0, 8)
    const entryId = `entry-${suffix}`
    const pslotId = `pslot-${suffix}`
    const slotIds: RewriteSlotType[] = ['autoSwitch', 'requestModify', 'responseModify', 'concurrency', 'logOutput']
    const nodeIds = new Map<RewriteSlotType, string>()
    for (const st of slotIds) nodeIds.set(st, `${st}-${suffix}`)

    const newNodes: FlatNode[] = [
      ...cur.nodes,
      { id: entryId, kind: 'requestEntry', name: t('node.entry'), enabled: true, weight: 1 },
      { id: pslotId, kind: 'slot', slotType: PROVIDER_SLOT_TYPE, enabled: true },
      ...slotIds.map((st) => ({
        id: nodeIds.get(st)!,
        kind: 'slot' as const,
        slotType: st,
        enabled: st !== 'logOutput',
      })),
    ]
    const chain: FlatWire[] = [
      { source: entryId, target: pslotId },
      { source: pslotId, target: nodeIds.get(slotIds[0])! },
    ]
    for (let i = 0; i < slotIds.length - 1; i++) {
      chain.push({ source: nodeIds.get(slotIds[i])!, target: nodeIds.get(slotIds[i + 1])! })
    }
    commitHistory(cur)
    beginFlowIsolation()
    setTopology({ nodes: newNodes, wires: [...cur.wires, ...chain] })
    markDirty()
    placeNewNodes([
      { id: entryId, width: topologyConfig.fallbackNodeSize.width },
      { id: pslotId, width: topologyConfig.render.slot.shellMinWidth },
      ...slotIds.map((st) => ({ id: nodeIds.get(st)!, width: topologyConfig.render.slot.shellMinWidth })),
    ])
  }, [setTopology, markDirty, commitHistory, placeNewNodes, beginFlowIsolation, t])

  const handleAddEmergencyWorkflow = useCallback(() => {
    const cur = tpRef.current
    if (!cur) return
    const suffix = crypto.randomUUID().slice(0, 8)
    const entryId = `entry-${suffix}`
    const pslotId = `pslot-${suffix}`
    const slotIds: RewriteSlotType[] = ['autoSwitch', 'requestModify', 'responseModify', 'concurrency', 'logOutput']
    const nodeIds = new Map<RewriteSlotType, string>()
    for (const st of slotIds) nodeIds.set(st, `${st}-${suffix}`)

    const newNodes: FlatNode[] = [
      ...cur.nodes,
      { id: entryId, kind: 'requestEntry', name: t('node.emergencyEntry'), enabled: true, weight: 1, emergency: true },
      { id: pslotId, kind: 'slot', slotType: PROVIDER_SLOT_TYPE, enabled: true },
      ...slotIds.map((st) => ({
        id: nodeIds.get(st)!,
        kind: 'slot' as const,
        slotType: st,
        enabled: st !== 'logOutput',
      })),
    ]
    const chain: FlatWire[] = [
      { source: entryId, target: pslotId },
      { source: pslotId, target: nodeIds.get(slotIds[0])! },
    ]
    for (let i = 0; i < slotIds.length - 1; i++) {
      chain.push({ source: nodeIds.get(slotIds[i])!, target: nodeIds.get(slotIds[i + 1])! })
    }
    commitHistory(cur)
    beginFlowIsolation()
    setTopology({ nodes: newNodes, wires: [...cur.wires, ...chain] })
    markDirty()
    placeNewNodes([
      { id: entryId, width: topologyConfig.fallbackNodeSize.width },
      { id: pslotId, width: topologyConfig.render.slot.shellMinWidth },
      ...slotIds.map((st) => ({ id: nodeIds.get(st)!, width: topologyConfig.render.slot.shellMinWidth })),
    ])
  }, [setTopology, markDirty, commitHistory, placeNewNodes, beginFlowIsolation, t])

  // 供应商页「添加到拓扑」在数据加载完成后执行一次。
  const applyPendingProvider = useCallback(async (pending: { id: string; name: string }) => {
    // 已有内容时先等画布量出尺寸：新块的位置要用实测高度算，否则会压住别人。
    if (Object.keys(layoutSnapshotRef.current).length > 0) await waitForNodeSizes()
    const cur = tpRef.current
    if (!cur) return
    const result = attachProviderToTopology(cur, pending, t('node.entry'))
    if (result.kind === 'exists') {
      toast(t('toast.providerAlreadyAdded', { name: pending.name }))
      return
    }
    commitHistory(cur)
    beginFlowIsolationRef.current()
    setTopology(result.topology)
    markDirty()
    // 新工作流单独自动布局，整块放在已有内容下方一段空档里；已有节点位置不动。
    placeNewWorkflowBlock(result)
    toast(t('toast.providerAdded', { name: pending.name }))
  }, [t, commitHistory, setTopology, markDirty, placeNewWorkflowBlock, waitForNodeSizes])

  const handleAddButtonClick = useCallback(() => {
    const btn = addButtonRef.current
    if (!btn) {
      setMenuState({
        x: Math.round(window.innerWidth / 2 + 128),
        y: Math.round(window.innerHeight / 2 + 120),
        open: true,
        mode: 'corner',
      })
      return
    }
    const rect = btn.getBoundingClientRect()
    const gap = 12
    const right = window.innerWidth - rect.left + gap
    const bottom = window.innerHeight - rect.bottom
    setMenuState({ x: right, y: bottom, open: true, mode: 'corner' })
  }, [])

  const activeEntries = useMemo(() => {
    if (!tp) return 0
    return tp.nodes.filter((n) => isRequestEntry(n) && n.enabled && (n.weight ?? 1) > 0).length
  }, [tp])
  const totalEntries = useMemo(() => (tp ? tp.nodes.filter((n) => isRequestEntry(n)).length : 0), [tp])
  // 一个供应商、一条工作流都没有时，画布中间给一个引导按钮，点进首次引导页。
  const showFirstProviderCta =
    !loading && !error && providers !== null && providers.length === 0 && totalEntries === 0
  const canUndo = historyState.undo > 0
  const canRedo = historyState.redo > 0

  // 记录 location.state 里的待接入供应商，并立刻清掉 state，避免返回/刷新时重复执行。
  useEffect(() => {
    const state = location.state as { addProviderId?: unknown; addProviderName?: unknown } | null
    if (!state || typeof state.addProviderId !== 'string' || typeof state.addProviderName !== 'string') return
    pendingProviderRef.current = { id: state.addProviderId, name: state.addProviderName }
    reactNavigate(location.pathname, { replace: true, state: null })
  }, [location.state, location.pathname, reactNavigate])

  useEffect(() => {
    const pending = pendingProviderRef.current
    if (!pending || loading || !tp || providers === null) return
    pendingProviderRef.current = null
    void applyPendingProvider(pending)
  }, [loading, tp, providers, applyPendingProvider])

  if (loading) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <PageHeader description={t('page.description')} />
        <div className="flex flex-1 items-center justify-center gap-3">
          <AppIcon name="progress_activity" size={20} className="animate-spin" />
          <span className="text-sm">{t('state.loadingTopology')}</span>
        </div>
      </div>
    )
  }

  if (error) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <PageHeader description={t('page.description')} />
        <div className="flex flex-1 items-center justify-center">
          <div className="flex flex-col items-center gap-4 text-center">
            <AppIcon name="warning" size={40} className="text-destructive" />
            <p className="max-w-md text-sm">{error}</p>
            <Button variant="outline" onClick={loadData}>
              <AppIcon name="refresh" data-icon="inline-start" />
              {t('common:action.retry')}
            </Button>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader
        description={t('page.description')}
        status={t('page.status', { active: activeEntries, total: totalEntries, nodes: nodes.filter((n) => n.type !== 'modelHub').length })}
        actions={
          <div className="flex items-center gap-2">
            <Button
              variant="outline"
              size="icon"
              onClick={handleUndo}
              disabled={!canUndo}
              title={t('toolbar.undoTitle')}
              aria-label={t('toolbar.undo')}
              className="disabled:opacity-60"
            >
              <AppIcon name="undo" />
            </Button>
            <Button
              variant="outline"
              size="icon"
              onClick={handleRedo}
              disabled={!canRedo}
              title={t('toolbar.redoTitle')}
              aria-label={t('toolbar.redo')}
              className="disabled:opacity-60"
            >
              <AppIcon name="redo" />
            </Button>
            <Button variant="outline" size="default" onClick={() => setVersionsOpen(true)}>
              <AppIcon name="history" data-icon="inline-start" />
              {t('toolbar.versions')}
            </Button>
          </div>
        }
      />
      <div
        ref={splitContainerRef}
        className="flex min-h-0 flex-1 flex-col overflow-hidden p-3 md:p-4"
      >
      <div
        ref={setCanvasContainer}
        className="relative min-h-0 flex-1 overflow-hidden rounded-xl border border-border bg-card"
        onContextMenu={(e) => {
          if ('ontouchstart' in window) e.preventDefault()
        }}
      >
        <ReactFlow
          nodes={nodes}
          edges={edges}
          onNodesChange={handleNodesChange}
          onEdgesChange={onEdgesChange}
          onPaneClick={handlePaneClick}
          onContextMenu={handlePaneContextMenu}
          onNodeClick={handleNodeClick}
          onNodeContextMenu={handleNodeContextMenu}
          onConnect={handleConnect}
          onReconnect={handleReconnect}
          onReconnectEnd={handleReconnectEnd}
          onSelectionChange={handleSelectionChange}
          onInit={(instance) => {
            rfInstanceRef.current = instance
          }}
          nodeTypes={nodeTypes}
          edgeTypes={edgeTypes}
          defaultEdgeOptions={defaultEdgeOptions}
          nodesConnectable
          edgesReconnectable
          deleteKeyCode={null}
          proOptions={{ hideAttribution: true }}
          fitView
          minZoom={0.01}
          maxZoom={64}
          zoomOnDoubleClick={false}
          panOnDrag={true}
          selectionOnDrag={false}
          onTouchStart={handleTouchStart}
          onTouchMove={handleTouchMove}
          onTouchEnd={handleTouchEnd}
        >
          <Background color={topologyConfig.grid.color} gap={topologyConfig.grid.gap} size={topologyConfig.grid.size} />
          {/* 空状态引导时画布上只留引导本身：其他工具按钮全部隐藏 */}
          {!showFirstProviderCta && (
            <Panel className="topology-actions-left" position="bottom-left">
              <Button
                variant="outline"
                size="icon"
                onClick={requestDeleteSelected}
                title={t('toolbar.deleteSelectedTitle')}
                aria-label={t('toolbar.deleteSelected')}
              >
                <AppIcon name="delete" />
              </Button>
            </Panel>
          )}
          {!showFirstProviderCta && (
            <Panel className="topology-actions" position="bottom-right">
              <Button
                variant={selMode ? 'default' : 'outline'}
                size="icon"
                onClick={() => setSelMode((v) => !v)}
                title={selMode ? t('toolbar.boxSelectOn') : t('toolbar.boxSelect')}
                aria-label={t('toolbar.boxSelect')}
              >
                <AppIcon name="rect_select" />
              </Button>
              <Button
                variant="outline"
                size="icon"
                onClick={handleAddButtonClick}
                title={t('toolbar.addNode')}
                aria-label={t('toolbar.addNode')}
                ref={addButtonRef}
              >
                <AppIcon name="add" />
              </Button>
              <Button variant="outline" size="icon" onClick={handleAutoLayout} title={t('toolbar.autoLayout')}>
                <AppIcon name="auto_fix_high" />
              </Button>
              <Button variant="outline" size="icon" onClick={handleFitAll} title={t('toolbar.fitAll')}>
                <AppIcon name="fullscreen" />
              </Button>
              <FlowColorsPanel colors={flowColors} onChange={handleFlowColorsChange} />
            </Panel>
          )}
        </ReactFlow>
        {selMode && (
          <div
            className="absolute inset-0 z-20"
            style={{ background: 'transparent', pointerEvents: 'auto', touchAction: 'none' }}
            onPointerDown={(e) => {
              e.stopPropagation()
              ;(e.currentTarget as HTMLElement).setPointerCapture(e.pointerId)
              selPointerDown(e)
            }}
            onPointerMove={(e) => {
              e.stopPropagation()
              selPointerMove(e)
            }}
            onPointerUp={(e) => {
              e.stopPropagation()
              selPointerUp()
            }}
          />
        )}
        {selBox && (
          <div
            className="pointer-events-none fixed z-50 rounded-none border-2 border-primary/60 bg-primary/10"
            style={{
              left: Math.min(selBox.startX, selBox.currentX),
              top: Math.min(selBox.startY, selBox.currentY),
              width: Math.abs(selBox.currentX - selBox.startX),
              height: Math.abs(selBox.currentY - selBox.startY),
            }}
          />
        )}
        {menuState.open && (
          <FlatCanvasMenu
            x={menuState.x}
            y={menuState.y}
            mode={menuState.mode}
    onAddFullWorkflow={handleAddFullWorkflow}
    onAddEmergencyWorkflow={handleAddEmergencyWorkflow}
    onAddEntry={handleAddEntry}
            onAddProviderSlot={handleAddProviderSlot}
            onAddSlot={handleAddSlot}
            onAddSwitch={handleAddSwitch}
            onClose={() => setMenuState((s) => ({ ...s, open: false }))}
          />
        )}
        {showFirstProviderCta && (
          <div className="pointer-events-none absolute inset-0 z-30 flex items-center justify-center p-6">
            {/* 空状态只用文字 + 按钮引导：不加外框，说明文字优先单行，窗口窄了才换行 */}
            <div className="pointer-events-auto flex flex-col items-center gap-2 text-center">
              <div className="text-sm font-medium">{t('empty.title')}</div>
              <p className="text-xs leading-5 text-muted-foreground">{t('empty.description')}</p>
              <Button size="sm" className="mt-1" onClick={() => reactNavigate('/onboarding?force=1')}>
                {t('empty.cta')}
              </Button>
            </div>
          </div>
        )}
        {nodeInfoDebug && (
        <ExecutorDebug
          topology={tp}
          providers={providers}
          canvas={canvas}
          externallyDisabledSlotIds={externallyDisabledSet}
          target={
            selectedExecutor
              ? { kind: 'executor', slotId: selectedExecutor.slotId, token: selectedExecutor.token }
              : selectedDebugIds[0]
                ? { kind: 'node', nodeId: selectedDebugIds[0] }
                : null
          }
        />
        )}
        <TopologyVersionsModal
          open={versionsOpen}
          onClose={() => setVersionsOpen(false)}
          providers={providers ?? []}
          currentTopology={tp}
          onBeforeRestore={async () => {
            const cur = tpRef.current
            if (cur) await dashboardApi.saveFlatTopology(cur)
          }}
          onRestored={() => {
            setVersionsOpen(false)
            void loadData()
          }}
        />
        <Dialog
          open={confirmDelete !== null}
          onOpenChange={(open) => {
            if (!open) setConfirmDelete(null)
          }}
        >
          <DialogContent width="sm" scrollFooter>
            <DialogHeader>
              <DialogTitle>{t('delete.title')}</DialogTitle>
              <DialogDescription>
                {confirmDelete?.nodeCount && confirmDelete.nodeCount > 0
                  ? confirmDelete.edgeCount > 0
                    ? t('delete.descriptionWithNodesAndEdges', { nodeCount: confirmDelete.nodeCount, edgeCount: confirmDelete.edgeCount })
                    : t('delete.descriptionWithNodes', { nodeCount: confirmDelete.nodeCount })
                  : t('delete.descriptionEdges', { edgeCount: confirmDelete?.edgeCount ?? 0 })}
              </DialogDescription>
            </DialogHeader>
            <DialogScrollBody footer={
              <>
                <Button
                  variant="destructive"
                  onClick={() => {
                    executeDeleteSelected()
                    setConfirmDelete(null)
                  }}
                >
                  {t('delete.confirm')}
                </Button>
              </>
            }>
            </DialogScrollBody>
          </DialogContent>
        </Dialog>
      </div>
      {/* 上下拖动：下面卡片高度即用户拖出来的像素值，松开后写入后端 settings。 */}
      <div
        role="separator"
        aria-orientation="horizontal"
        aria-label={t('toolbar.resizeActiveRequests')}
        aria-valuemin={ACTIVE_REQUESTS_MIN_HEIGHT}
        aria-valuemax={Number.isFinite(maxActiveRequestsHeight) ? Math.round(maxActiveRequestsHeight) : undefined}
        aria-valuenow={Math.round(effectiveActiveRequestsHeight)}
        tabIndex={0}
        onPointerDown={handleSplitterPointerDown}
        onPointerMove={handleSplitterPointerMove}
        onPointerUp={handleSplitterPointerUp}
        onPointerCancel={handleSplitterPointerUp}
        onKeyDown={handleSplitterKeyDown}
        className="group flex h-2 shrink-0 cursor-row-resize touch-none select-none items-center justify-center rounded-full outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      >
        <span className="h-1 w-10 rounded-full bg-border transition-colors group-hover:bg-muted-foreground/50 group-active:bg-muted-foreground/70" />
      </div>
      <div
        className="shrink-0 overflow-hidden rounded-xl border border-border bg-card"
        style={{ height: effectiveActiveRequestsHeight }}
      >
        <div className="h-full overflow-auto p-4">
          <ActiveRequestsSection />
        </div>
      </div>
      </div>
    </div>
  )
}

// When the order of items changes (insert/delete), every surviving entry
// must be renumbered to keep the slot's badges contiguous.
function reindexSlotItem(entry: SlotEntry, newIndex: number, slotType: SlotType): SlotEntry {
  if (entry.slotType !== slotType) return entry
  return { ...entry, index: newIndex } as SlotEntry
}
