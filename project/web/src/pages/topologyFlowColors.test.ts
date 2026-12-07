import { describe, expect, it } from 'vitest'
import { DEFAULT_FLOW_COLORS, parseFlowColors } from './TopologyPage'

// The model-node palette: no stored setting means the built-in palette (so
// nodes are distinguishable out of the box), a stored empty list means the
// user cleared it and the theme colour applies again, malformed storage falls
// back to the built-in palette instead of painting nodes with garbage.
describe('parseFlowColors', () => {
  it('uses the built-in palette when nothing is stored', () => {
    expect(parseFlowColors(undefined)).toEqual(DEFAULT_FLOW_COLORS)
  })

  it('keeps a stored palette', () => {
    expect(parseFlowColors('["#4ade80","#38bdf8"]')).toEqual(['#4ade80', '#38bdf8'])
  })

  it('keeps an explicitly cleared palette empty', () => {
    expect(parseFlowColors('[]')).toEqual([])
  })

  it('falls back to the built-in palette when the stored value is malformed', () => {
    expect(parseFlowColors('{')).toEqual(DEFAULT_FLOW_COLORS)
    expect(parseFlowColors('[1,2]')).toEqual(DEFAULT_FLOW_COLORS)
  })
})
