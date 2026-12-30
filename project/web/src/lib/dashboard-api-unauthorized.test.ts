import { afterEach, describe, expect, it, vi } from 'vitest'
import { dashboardApi, UNAUTHORIZED_EVENT } from './dashboard-api'

function stubUnauthorizedResponse(body: string, contentType: string): void {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(body, {
    status: 401,
    headers: { 'Content-Type': contentType },
  })))
}

describe('dashboardApi unauthorized signal', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('dispatches the unauthorized event on a JSON 401', async () => {
    const target = new EventTarget()
    const listener = vi.fn()
    target.addEventListener(UNAUTHORIZED_EVENT, listener)
    vi.stubGlobal('window', target)
    stubUnauthorizedResponse(JSON.stringify({ error: 'session expired' }), 'application/json')

    await expect(dashboardApi.currentUser()).rejects.toThrow()
    expect(listener).toHaveBeenCalledTimes(1)
  })

  it('dispatches the unauthorized event even when a proxy answers 401 with HTML', async () => {
    const target = new EventTarget()
    const listener = vi.fn()
    target.addEventListener(UNAUTHORIZED_EVENT, listener)
    vi.stubGlobal('window', target)
    stubUnauthorizedResponse('<html>Unauthorized</html>', 'text/html')

    await expect(dashboardApi.currentUser()).rejects.toThrow()
    expect(listener).toHaveBeenCalledTimes(1)
  })

  it('does not dispatch the unauthorized event for non-401 failures', async () => {
    const target = new EventTarget()
    const listener = vi.fn()
    target.addEventListener(UNAUTHORIZED_EVENT, listener)
    vi.stubGlobal('window', target)
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: 'boom' }), {
      status: 500,
      headers: { 'Content-Type': 'application/json' },
    })))

    await expect(dashboardApi.currentUser()).rejects.toThrow()
    expect(listener).not.toHaveBeenCalled()
  })
})
