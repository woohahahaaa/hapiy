import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { AgentModeToggle } from './AgentModeToggle'

function markup(mode: 'chat' | 'execute') {
  return renderToStaticMarkup(<AgentModeToggle mode={mode} onChange={() => {}} />)
}

describe('AgentModeToggle', () => {
  it('offers exactly the two modes 问答 and 任务', () => {
    const html = markup('chat')
    expect(html.match(/<button/g)?.length).toBe(2)
    expect(html).toContain('>问答<')
    expect(html).toContain('>任务<')
  })

  it('marks the active mode as pressed', () => {
    expect(markup('chat')).toMatch(/aria-pressed="true"[^>]*>问答</)
    expect(markup('chat')).toMatch(/aria-pressed="false"[^>]*>任务</)
    expect(markup('execute')).toMatch(/aria-pressed="true"[^>]*>任务</)
    expect(markup('execute')).toMatch(/aria-pressed="false"[^>]*>问答</)
  })
})
