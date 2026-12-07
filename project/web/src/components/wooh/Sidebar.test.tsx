import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

// ThemeProvider reads localStorage during render, which the node test
// environment does not have; the sidebar only consumes useTheme via ModeToggle.
vi.mock('./theme-provider', () => ({
  ThemeProvider: ({ children }: { children: ReactNode }) => children,
  useTheme: () => ({ theme: 'dark', setTheme: () => {} }),
}))

import { AgentDockProvider } from './AgentDock'
import { AppSidebar } from './Sidebar'
import { SidebarProvider } from '@/components/ui/sidebar'

// SSR markup runs no effects, so this renders the sidebar exactly as it does
// before settings load. The Agent entry must already be there — it is no
// longer gated behind the 开启接管Agent switch.
function markup() {
  return renderToStaticMarkup(
    <MemoryRouter>
      <SidebarProvider>
        <AgentDockProvider>
          <AppSidebar />
        </AgentDockProvider>
      </SidebarProvider>
    </MemoryRouter>,
  )
}

describe('AppSidebar', () => {
  it('shows the 接管Agent entry without waiting for any setting', () => {
    const html = markup()
    expect(html).toContain('接管Agent')
    expect(html).toContain('接管配置文件')
  })
})
