import { describe, expect, it } from 'vitest'
import { categoryLabel, KIND_LABEL, unavailable, UNAVAILABLE_HINT, UNAVAILABLE_LABEL } from './toolMeta'

describe('工具元数据展示', () => {
  it('KIND_LABEL 覆盖两种工具种类', () => {
    expect(KIND_LABEL.function).toBe('内部工具')
    expect(KIND_LABEL.cli).toBe('外部工具')
  })

  it('unavailable：非 available 的状态返回原因，available 与未知返回 null', () => {
    expect(unavailable({ availability: 'not_installed' })).toBe('not_installed')
    expect(unavailable({ availability: 'not_connected' })).toBe('not_connected')
    expect(unavailable({ availability: 'available' })).toBeNull()
    expect(unavailable({ availability: null })).toBeNull()
    expect(unavailable({})).toBeNull()
  })

  it('不可用的短标签与完整说明各有两态', () => {
    expect(UNAVAILABLE_LABEL.not_installed).toBe('未安装')
    expect(UNAVAILABLE_LABEL.not_connected).toBe('未接入')
    expect(UNAVAILABLE_HINT.not_installed).toBe('沙盒未安装')
    expect(UNAVAILABLE_HINT.not_connected).toBe('没有接入搜索服务')
  })

  it('categoryLabel：优先后端下发名，回落分类码，空值给占位', () => {
    expect(categoryLabel({ category: 'recon', category_name: '侦察' })).toBe('侦察')
    expect(categoryLabel({ category: 'recon' })).toBe('recon')
    expect(categoryLabel({ category: '', category_name: '' })).toBe('未分类')
  })
})
