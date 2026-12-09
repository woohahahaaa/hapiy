import { beforeEach, describe, expect, it, vi } from 'vitest'

// 覆盖「接入令牌」下拉空状态的创建入口：哨兵值只在「点击创建」项上命中，
// 创建走 createHapiyToken，固定以名称 hapiy 建令牌。下拉内容区需要打开态
// （jsdom），当前测试环境是 node/SSR，所以这里直接测其纯逻辑与创建契约。
vi.mock('@/lib/dashboard-api', () => ({
  dashboardApi: {
    createToken: vi.fn(),
    listTokens: vi.fn(),
  },
}))

import { dashboardApi, type Token } from '@/lib/dashboard-api'
import {
  CREATE_TOKEN_SENTINEL,
  createHapiyToken,
  isCreateTokenValue,
} from './agent-managed-dialog'

const token: Token = {
  id: 't1',
  name: 'hapiy',
  key: 'sk-hapiy-1',
  historyKeys: [],
  quota: null,
  usedQuota: 0,
  status: true,
}

describe('托管供应商弹窗 接入令牌下拉', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('哨兵值只在「点击创建」项上命中，真实 key 不触发创建', () => {
    expect(isCreateTokenValue(CREATE_TOKEN_SENTINEL)).toBe(true)
    expect(isCreateTokenValue('sk-hapiy-1')).toBe(false)
    expect(isCreateTokenValue('')).toBe(false)
  })

  it('createHapiyToken 以名称 hapiy 新建令牌', async () => {
    vi.mocked(dashboardApi.createToken).mockResolvedValue(token)
    await expect(createHapiyToken()).resolves.toBe(token)
    expect(dashboardApi.createToken).toHaveBeenCalledWith({
      name: 'hapiy',
      quota: null,
      status: true,
    })
  })
})
