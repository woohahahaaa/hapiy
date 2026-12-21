import { renderToStaticMarkup } from 'react-dom/server'
import type { ReactElement } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { SettingsGroup, SettingsPage } from './SettingsPage'

vi.mock('@/components/wooh/PageHeader', () => ({
  PageHeader: ({ title }: { title?: string }) => (title ? <h1>{title}</h1> : null),
}))

function render(el: ReactElement): string {
  return renderToStaticMarkup(el)
}

describe('SettingsPage', () => {
  it('drops the card and group title when the page has one group', () => {
    const html = render(
      <SettingsPage title="Page">
        <SettingsGroup title="Page" description="Group intro">
          <span>content</span>
        </SettingsGroup>
      </SettingsPage>,
    )
    expect(html).toContain('Group intro')
    expect(html).toContain('content')
    expect(html).not.toContain('data-slot="card"')
    expect(html.match(/Page/g)).toHaveLength(1)
  })

  it('ignores empty conditional children when deciding the sole group', () => {
    const html = render(
      <SettingsPage title="Page">
        {false}
        {null}
        <SettingsGroup title="Page"><span>content</span></SettingsGroup>
      </SettingsPage>,
    )
    expect(html).not.toContain('data-slot="card"')
    expect(html).toContain('content')
  })

  it('keeps cards and titles when the page has several groups', () => {
    const html = render(
      <SettingsPage title="Page">
        <SettingsGroup title="First"><span>one</span></SettingsGroup>
        <SettingsGroup title="Second"><span>two</span></SettingsGroup>
      </SettingsPage>,
    )
    expect(html.match(/data-slot="card"/g)).toHaveLength(2)
    expect(html).toContain('First')
    expect(html).toContain('Second')
  })
})
