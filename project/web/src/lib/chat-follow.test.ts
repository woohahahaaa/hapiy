import { describe, expect, it } from 'vitest'
import { parseChatSteps, upsertChatStep } from '@/lib/dashboard-api'
import { parseChatStepEvent, parseChatUIActionEvent } from './chat-follow'

describe('parseChatUIActionEvent', () => {
  it('reads the thread, action type and payload', () => {
    const event = parseChatUIActionEvent(JSON.stringify({
      thread_id: 't1',
      action: { id: 'a1', type: 'provider_changed', payload: { provider_id: 'p1', created: true } },
    }))
    expect(event).not.toBeNull()
    expect(event?.threadId).toBe('t1')
    expect(event?.action.type).toBe('provider_changed')
    expect(event?.action.payload.provider_id).toBe('p1')
    expect(event?.action.id).toBe('a1')
  })

  it('drops frames that are not a chat action', () => {
    expect(parseChatUIActionEvent('not json')).toBeNull()
    expect(parseChatUIActionEvent(JSON.stringify({ thread_id: 't1' }))).toBeNull()
    expect(parseChatUIActionEvent(JSON.stringify({ action: { type: 'x' } }))).toBeNull()
    expect(parseChatUIActionEvent(JSON.stringify({ thread_id: 't1', action: { payload: {} } }))).toBeNull()
  })
})

const stored = JSON.stringify([
  { id: 's1', name: 'list_providers', title: '列出供应商', detail: 'include_disabled=true', status: 'ok', duration_ms: 412 },
])

describe('parseChatSteps', () => {
  it('reads the trace stored on a message', () => {
    const steps = parseChatSteps(stored)
    expect(steps).toHaveLength(1)
    expect(steps[0]).toMatchObject({
      id: 's1',
      name: 'list_providers',
      title: '列出供应商',
      detail: 'include_disabled=true',
      status: 'ok',
      durationMs: 412,
    })
  })

  it('treats an empty or unreadable trace as no steps', () => {
    expect(parseChatSteps('')).toEqual([])
    expect(parseChatSteps('not json')).toEqual([])
    expect(parseChatSteps('{"name":"list_providers"}')).toEqual([])
  })

  it('drops entries that are not steps instead of failing the message', () => {
    const steps = parseChatSteps('[{"id":"s1","name":"list_models"},"junk",{"title":"no name"}]')
    expect(steps.map((step) => step.name)).toEqual(['list_models'])
  })

  it('defaults an unknown status to ok', () => {
    expect(parseChatSteps('[{"name":"list_models","status":"weird"}]')[0].status).toBe('ok')
  })
})

describe('upsertChatStep', () => {
  it('appends a step the turn has not reported yet', () => {
    const started = parseChatSteps(stored)
    const running = { ...started[0], id: 's2', status: 'running' as const, durationMs: 0 }
    expect(upsertChatStep(started, running).map((step) => step.id)).toEqual(['s1', 's2'])
  })

  it('replaces the same call with its outcome, keeping the order', () => {
    const started = parseChatSteps(stored)
    const done = { ...started[0], status: 'error' as const, durationMs: 1840 }
    const next = upsertChatStep(started, done)
    expect(next).toHaveLength(1)
    expect(next[0]).toMatchObject({ status: 'error', durationMs: 1840 })
  })
})

describe('parseChatStepEvent', () => {
  it('reads a frame the backend published while the turn runs', () => {
    const frame = parseChatStepEvent(
      JSON.stringify({ thread_id: 't1', user: 'alice', step: JSON.parse(stored)[0] }),
    )
    expect(frame?.threadId).toBe('t1')
    expect(frame?.step.name).toBe('list_providers')
  })

  it('ignores frames without a step or a thread', () => {
    expect(parseChatStepEvent('nope')).toBeNull()
    expect(parseChatStepEvent(JSON.stringify({ thread_id: 't1' }))).toBeNull()
    expect(parseChatStepEvent(JSON.stringify({ step: JSON.parse(stored)[0] }))).toBeNull()
  })
})
