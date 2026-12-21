import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { Dropdown } from './index'

// SSR 只渲染关闭态的触发器；下拉列表交互在打开态下另行覆盖。
describe('Dropdown', () => {
  const options = [
    { value: 'a', label: '选项A' },
    { value: 'b', label: '选项B' },
  ]

  it('无值且无选项命中时显示占位文案', () => {
    const markup = renderToStaticMarkup(
      <Dropdown value="" placeholder="请选择" options={options} />,
    )
    expect(markup).toContain('data-slot="dropdown-trigger"')
    expect(markup).toContain('aria-haspopup="listbox"')
    expect(markup).toContain('请选择')
    expect(markup).not.toContain('aria-expanded="true"')
  })

  it('单选时显示选中项文案', () => {
    const markup = renderToStaticMarkup(
      <Dropdown value="b" placeholder="请选择" options={options} />,
    )
    expect(markup).toContain('选项B')
    expect(markup).not.toContain('请选择')
  })

  it('空字符串值是合法选中项，不被当成未选择', () => {
    const markup = renderToStaticMarkup(
      <Dropdown
        value=""
        placeholder="请选择"
        options={[{ value: '', label: '不自动同步' }, ...options]}
      />,
    )
    expect(markup).toContain('不自动同步')
  })

  it('多选时拼接选中项文案', () => {
    const markup = renderToStaticMarkup(
      <Dropdown multiple value={['a', 'b']} options={options} placeholder="请选择" />,
    )
    expect(markup).toContain('选项A')
    expect(markup).toContain('选项B')
  })

  it('禁用与非法状态反映在触发器属性与样式上', () => {
    const markup = renderToStaticMarkup(
      <Dropdown value="a" options={options} disabled invalid />,
    )
    expect(markup).toContain('disabled=""')
    expect(markup).toContain('border-destructive')
  })

  it('自定义 trigger 与 renderValue 可替换触发器内容', () => {
    const markup = renderToStaticMarkup(
      <Dropdown
        value="a"
        options={options}
        trigger={<button type="button">自定义触发器</button>}
        renderValue={({ selectedOptions }) => `当前:${selectedOptions[0]?.label ?? ''}`}
      />,
    )
    expect(markup).toContain('自定义触发器')
  })

  it('renderValue 覆盖默认选中文案', () => {
    const markup = renderToStaticMarkup(
      <Dropdown
        value="a"
        options={options}
        renderValue={({ selectedOptions }) => `当前:${selectedOptions[0]?.label ?? ''}`}
      />,
    )
    expect(markup).toContain('当前:选项A')
  })
})
