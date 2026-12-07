import { describe, expect, it } from 'vitest'
import type { AgentModelSummary } from '@/lib/dashboard-api'
import {
  deleteFlatModelFromContent,
  flatModelVendor,
  flatModelsFromContent,
  renameFlatModelInContent,
  wrapFlatModel,
} from '@/lib/agent-flat-models'

// 平铺模型结构（WorkBuddy：provider 路径留空）的内容读写辅助。文件有两种
// 真实形状：官方文档形状 {"models":[...]} 与 WorkBuddy 当前直接写出的顶层
// 裸数组 —— 两种都必须能被读出、改名、删除、编辑。

function summaryOf(models: { id: string; config: unknown }[] = []): AgentModelSummary {
  return {
    agent_type: 'WorkBuddy',
    flat: true,
    providers: [],
    models,
    recommendations: [],
    protocols: [],
    model_info_fields: {
      max_context: '',
      max_output_token: '',
      input_types: '',
      thinking_levels: '',
      reasoning_effort: '',
    },
    json_paths: { provider: '', model: 'models', models_container: 'array' },
  }
}

const bareArray = '[{"id":"a","url":"https://one.example.com"},{"id":"b"}]'
const wrapped = '{"models":[{"id":"a"},{"id":"b"}],"availableModels":["a"]}'

describe('flat model helpers', () => {
  it('reads both the wrapped models key and a bare top-level array', () => {
    expect(flatModelsFromContent(bareArray, 'models')?.map((m) => m.id)).toEqual(['a', 'b'])
    expect(flatModelsFromContent(wrapped, 'models')?.map((m) => m.id)).toEqual(['a', 'b'])
  })

  it('falls back to id / name / index for entries without an id', () => {
    expect(flatModelsFromContent('[{"name":"n"},{}]', 'models')?.map((m) => m.id)).toEqual(['n', '1'])
  })

  it('returns null when the path misses and the root is not an array', () => {
    expect(flatModelsFromContent('{"availableModels":["a"]}', 'models')).toBeNull()
  })

  it('renames a model in a bare-array file without touching its siblings', () => {
    const out = JSON.parse(renameFlatModelInContent(bareArray, 'models', 'a', 'a2'))
    expect(Array.isArray(out)).toBe(true)
    expect(out[0].id).toBe('a2')
    expect(out[0].url).toBe('https://one.example.com')
    expect(out[1].id).toBe('b')
  })

  it('renames inside the wrapped models key and keeps the other top-level keys', () => {
    const out = JSON.parse(renameFlatModelInContent(wrapped, 'models', 'b', 'b2'))
    expect(out.models.map((m: { id: string }) => m.id)).toEqual(['a', 'b2'])
    expect(out.availableModels).toEqual(['a'])
  })

  it('throws when the model does not exist', () => {
    expect(() => renameFlatModelInContent(bareArray, 'models', 'zz', 'zz2')).toThrow()
    expect(() => deleteFlatModelFromContent(bareArray, 'models', 'zz')).toThrow()
  })

  it('deletes only the target model', () => {
    const out = JSON.parse(deleteFlatModelFromContent(bareArray, 'models', 'a'))
    expect(out.map((m: { id: string }) => m.id)).toEqual(['b'])
  })

  it('writes an edited model back into the bare array by id', () => {
    const edited = JSON.stringify({ id: 'a', url: 'https://two.example.com', supportsToolCall: true })
    const out = JSON.parse(wrapFlatModel('a', edited, summaryOf(), bareArray))
    expect(Array.isArray(out)).toBe(true)
    expect(out[0]).toEqual({ id: 'a', url: 'https://two.example.com', supportsToolCall: true })
    expect(out[1].id).toBe('b')
  })

  it('writes an edited model back under the wrapped models key', () => {
    const edited = JSON.stringify({ id: 'b', maxInputTokens: 200000 })
    const out = JSON.parse(wrapFlatModel('b', edited, summaryOf(), wrapped))
    expect(out.models[1]).toEqual({ id: 'b', maxInputTokens: 200000 })
    expect(out.models[0].id).toBe('a')
    expect(out.availableModels).toEqual(['a'])
  })

  it('appends a model when the edited id is new', () => {
    const edited = JSON.stringify({ id: 'c' })
    const out = JSON.parse(wrapFlatModel('c', edited, summaryOf(), bareArray))
    expect(out.map((m: { id: string }) => m.id)).toEqual(['a', 'b', 'c'])
  })

  it('reads the ownership marker from the vendor field', () => {
    expect(flatModelVendor({ vendor: 'hapiying-C' })).toBe('hapiying-C')
    expect(flatModelVendor({ vendor: '  ' })).toBe('')
    expect(flatModelVendor({ vendor: 7 })).toBe('')
    expect(flatModelVendor(null)).toBe('')
  })
})
