import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it } from 'vitest'

import { i18n } from '@/i18n/i18n'
import type { ProviderModel } from '@/lib/dashboard-api'
import { applyPriceModeToAll, mergeSelectedModels, providerDraftFromAgentCreate, providerDraftFromUIAction, ProviderValueList } from './ProviderPage'

// 被自动禁用的条目：只在该条下面追加一行「当前 X 已禁用」备注 + 「直接恢复」文字按钮，
// 未禁用的条目不受影响（两个 key 禁用就是两行备注）。
function renderList(values: readonly string[], disabledValues?: Readonly<Record<string, boolean>>): string {
  return renderToStaticMarkup(
    <ProviderValueList
      label="Base URLs"
      placeholder="https://api.openai.com/v1"
      values={values}
      onChange={() => {}}
      disabledValues={disabledValues}
      disabledNote={i18n.t('provider:failoverStatus.disabledNote', { label: 'Base URL' })}
      onRestore={() => {}}
    />,
  )
}

// 行右侧的手动禁用按钮：传入 onDisable 时每行渲染「禁用」，已禁用的行变「恢复」。
function renderListWithDisable(values: readonly string[], disabledValues?: Readonly<Record<string, boolean>>): string {
  return renderToStaticMarkup(
    <ProviderValueList
      label="Base URLs"
      placeholder="https://api.openai.com/v1"
      values={values}
      onChange={() => {}}
      disabledValues={disabledValues}
      disabledNote={i18n.t('provider:failoverStatus.disabledNote', { label: 'Base URL' })}
      onRestore={() => {}}
      onDisable={() => {}}
    />,
  )
}

function occurrences(html: string, needle: string): number {
  return html.split(needle).length - 1
}

describe('ProviderValueList 自动禁用备注', () => {
  afterEach(async () => {
    await i18n.changeLanguage('zh')
  })

  it('只给被禁用的那一条加备注，两侧条目都不受影响', () => {
    const html = renderList(
      ['https://a.example.com', 'https://b.example.com', 'https://c.example.com'],
      { 'https://b.example.com': true },
    )
    expect(occurrences(html, '已禁用')).toBe(1)
    // 备注行只是提示，不带操作按钮（恢复由行右侧按钮完成）。
    expect(html).not.toContain('直接恢复')
    // 备注排在对应条目之后：b 的输入框先出现，然后是备注。
    expect(html.indexOf('https://b.example.com')).toBeLessThan(html.indexOf('已禁用'))
    expect(html.indexOf('已禁用')).toBeLessThan(html.indexOf('https://c.example.com'))
  })

  it('两个 key 禁用就出两行备注', () => {
    const html = renderList(
      ['sk-1', 'sk-2', 'sk-3'],
      { 'sk-1': true, 'sk-3': true },
    )
    expect(occurrences(html, '已禁用')).toBe(2)
    expect(html).not.toContain('直接恢复')
  })

  it('没有禁用条目时不出现备注', () => {
    expect(renderList(['https://a.example.com'])).not.toContain('已禁用')
    expect(renderList(['https://a.example.com'], { 'https://a.example.com': false })).not.toContain('已禁用')
    // 禁用的是别的条目（例如已从列表中删掉）时不误报。
    expect(renderList(['https://a.example.com'], { 'https://gone.example.com': true })).not.toContain('已禁用')
  })

  it('英文界面跟着翻译', async () => {
    await i18n.changeLanguage('en')
    const html = renderList(['sk-1'], { 'sk-1': true })
    expect(html).toContain('This Base URL is disabled')
    expect(html).not.toContain('Restore directly')
  })
})

describe('ProviderValueList 手动禁用按钮', () => {
  afterEach(async () => {
    await i18n.changeLanguage('zh')
  })

  it('传入 onDisable 时每个非空行的右侧都有「禁用」按钮', () => {
    const html = renderListWithDisable(['https://a.example.com', 'https://b.example.com'])
    expect(occurrences(html, '>禁用</button>')).toBe(2)
  })

  it('已禁用的行按钮变成橙色「恢复」，未禁用的仍是「禁用」', () => {
    const html = renderListWithDisable(
      ['https://a.example.com', 'https://b.example.com'],
      { 'https://a.example.com': true },
    )
    // 恢复按钮必须出现在禁用行（a）之后、下一行（b）之前。
    expect(html.indexOf('https://a.example.com')).toBeLessThan(html.indexOf('>恢复</button>'))
    expect(html.indexOf('>恢复</button>')).toBeLessThan(html.indexOf('https://b.example.com'))
    expect(occurrences(html, '>禁用</button>')).toBe(1)
    // 恢复按钮带 warning 色类，与「禁用」区分。
    expect(html).toContain('border-warning/50')
  })

  it('不传 onDisable 就不渲染禁用按钮（新建供应商场景）', () => {
    expect(renderList(['https://a.example.com'])).not.toContain('>禁用</button>')
    expect(renderList(['https://a.example.com'])).not.toContain('>恢复</button>')
  })

  it('英文界面跟着翻译', async () => {
    await i18n.changeLanguage('en')
    const html = renderListWithDisable(['https://a.example.com', 'https://b.example.com'], { 'https://b.example.com': true })
    expect(occurrences(html, '>Disable</button>')).toBe(1)
    expect(occurrences(html, '>Restore</button>')).toBe(1)
  })
})

describe('providerDraftFromUIAction 新建供应商预填', () => {
  it('只把名称带进空表单，其余字段留给用户', () => {
    const draft = providerDraftFromUIAction({ name: '  test  ' })
    expect(draft).not.toBeNull()
    expect(draft?.name).toBe('test')
    expect(draft?.baseUrls).toEqual([])
    expect(draft?.keys).toEqual([])
    expect(draft?.models).toEqual([])
    expect(draft?.status).toBe(true)
  })

  it('没有名称就不开弹窗', () => {
    expect(providerDraftFromUIAction({})).toBeNull()
    expect(providerDraftFromUIAction({ name: '   ' })).toBeNull()
    expect(providerDraftFromUIAction({ name: 42 })).toBeNull()
  })
})

describe('providerDraftFromAgentCreate 控制台执行载荷', () => {
  it('把 Agent 的字段映射到表单，其他项保持默认', () => {
    const draft = providerDraftFromAgentCreate({
      name: 'test',
      base_urls: ['https://api.example.com/v1'],
      keys: ['sk-1'],
      models: ['m1'],
      endpoints: ['/v1/chat/completions'],
      dedupe_v1_suffix: false,
    })
    expect(draft?.name).toBe('test')
    expect(draft?.baseUrls).toEqual(['https://api.example.com/v1'])
    expect(draft?.keys).toEqual(['sk-1'])
    expect(draft?.models.map((model) => model.model)).toEqual(['m1'])
    expect(draft?.endpoints).toEqual([{ pathSuffix: '/v1/chat/completions' }])
    expect(draft?.dedupeV1Suffix).toBe(false)
    expect(draft?.status).toBe(true)
  })

  it('没有名称就拒绝', () => {
    expect(providerDraftFromAgentCreate({})).toBeNull()
    expect(providerDraftFromAgentCreate({ name: '  ' })).toBeNull()
  })
})

// 一行模型，带全部字段（与 emptyProviderModel 同形），便于按缺省值构造。
function row(model: string, patch: Partial<ProviderModel> = {}): ProviderModel {
  return {
    model,
    endpoints: [],
    rate: '1',
    ratePriceConfigId: null,
    referenceProvider: null,
    referencePrices: null,
    referenceAt: null,
    prices: null,
    ...patch,
  }
}

describe('mergeSelectedModels 替换选择合并', () => {
  it('已选中的行整行保留（端点、倍率、价格、参考快照），未选中的行删除，新增行取空行', () => {
    const priced = row('a', {
      endpoints: ['/v1/chat'],
      rate: '2',
      prices: { input: '$1', cacheWrite: '$2', cacheRead: '$3', output: '$4' },
    })
    const referenced = row('b', {
      referenceProvider: 'openai',
      referencePrices: { input: 1, cacheWrite: 2, cacheRead: 3, output: 4 },
      referenceAt: '2024-01-01T00:00:00.000Z',
    })
    const configured = row('c', { ratePriceConfigId: 'cfg-1', rate: '3' })
    const merged = mergeSelectedModels([priced, referenced, configured], ['c', 'd', 'a'])
    expect(merged.map((model) => model.model)).toEqual(['c', 'd', 'a'])
    // 选中且已存在的行原样保留。
    expect(merged[0]).toEqual(configured)
    expect(merged[2]).toEqual(priced)
    // 新增的 id 得到空行。
    expect(merged[1].rate).toBe('1')
    expect(merged[1].endpoints).toEqual([])
    expect(merged[1].referenceProvider).toBeNull()
    expect(merged[1].prices).toBeNull()
  })

  it('只保留新选择里的 id，顺序按新选择', () => {
    const merged = mergeSelectedModels([row('a'), row('b')], ['b'])
    expect(merged.map((model) => model.model)).toEqual(['b'])
  })
})

describe('applyPriceModeToAll 价格模式应用到所有模型', () => {
  it('单独设置价格：每行都清空参考字段并给空价格', () => {
    const models = [
      row('a', { referenceProvider: 'openai', referencePrices: { input: 1, cacheWrite: 2, cacheRead: 3, output: 4 }, referenceAt: 't', ratePriceConfigId: 'cfg' }),
      row('b'),
    ]
    const next = applyPriceModeToAll(models, 'prices')
    for (const model of next) {
      expect(model.prices).toEqual({ input: '', cacheWrite: '', cacheRead: '', output: '' })
      expect(model.referenceProvider).toBeNull()
      expect(model.referencePrices).toBeNull()
      expect(model.referenceAt).toBeNull()
      expect(model.ratePriceConfigId).toBeNull()
    }
  })

  it('从models.dev同步：逐行保留各自已有的参考供应商与快照', () => {
    const snapshot = { input: 1, cacheWrite: 2, cacheRead: 3, output: 4 }
    const models = [
      row('a', { referenceProvider: 'openai', referencePrices: snapshot, referenceAt: 't' }),
      row('b'),
    ]
    const next = applyPriceModeToAll(models, 'reference')
    expect(next[0].referenceProvider).toBe('openai')
    expect(next[0].referencePrices).toEqual(snapshot)
    expect(next[0].referenceAt).toBe('t')
    expect(next[0].prices).toBeNull()
    // 空行在参考模式下取 ''（与单行 setMode('reference') 一致）。
    expect(next[1].referenceProvider).toBe('')
    expect(next[1].prices).toBeNull()
  })

  it('不设置：清空所有价格相关字段', () => {
    const next = applyPriceModeToAll([row('a', { prices: { input: '$1', cacheWrite: '$2', cacheRead: '$3', output: '$4' } })], 'unset')
    expect(next[0].prices).toBeNull()
    expect(next[0].referenceProvider).toBeNull()
    expect(next[0].referencePrices).toBeNull()
  })
})
