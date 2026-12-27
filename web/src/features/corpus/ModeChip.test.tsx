import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { CorpusStatus } from '@/api/corpus'
import { ModeChip } from './ModeChip'

const base: CorpusStatus = {
  mode: 'semantic',
  embedding_model: 'jina-embeddings',
  rerank_model: 'jina-reranker',
  total: 4,
  pending: 0,
}

describe('ModeChip 检索方式标识', () => {
  it('状态未取到时不渲染', () => {
    const { container } = render(<ModeChip status={undefined} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('语义检索：标识写「语义检索」，悬停可见两个模型与待建索引数', () => {
    render(<ModeChip status={{ ...base, pending: 2 }} />)
    const chip = screen.getByText('语义检索')
    expect(chip.getAttribute('title')).toBe('向量模型 jina-embeddings · 重排模型 jina-reranker · 2 条待建索引')
    expect(chip.textContent).toContain('2 条待建索引')
  })

  it('没有待建索引时不显示待建计数', () => {
    render(<ModeChip status={base} />)
    expect(screen.getByText('语义检索').textContent).not.toContain('待建索引')
  })

  it('语义配置在但最近一次调用失败：显示已降级，悬停有原因、时间与恢复说明', () => {
    render(
      <ModeChip
        status={{ ...base, degraded: '402 上游欠费', degraded_at: '2026-01-01T08:00:00Z' }}
      />,
    )
    const chip = screen.getByText('语义检索已降级')
    // 时间按本地时区呈现：只认日期部分
    expect(chip.getAttribute('title')).toContain('2026-01-01')
    expect(chip.getAttribute('title')).toContain('402 上游欠费')
    expect(chip.getAttribute('title')).toContain('修复后自动恢复语义')
  })

  it('字面检索：模型未配置时悬停写配置指引', () => {
    render(<ModeChip status={{ ...base, mode: 'lexical' }} />)
    const chip = screen.getByText('字面检索')
    expect(chip.getAttribute('title')).toContain('检索模型未配置')
    expect(chip.getAttribute('title')).toContain('「模型」页填写密钥后启用语义检索')
  })

  it('字面检索：语义不可用有原因时如实说原因', () => {
    render(<ModeChip status={{ ...base, mode: 'lexical', unavailable: '密文解不开' }} />)
    expect(screen.getByText('字面检索').getAttribute('title')).toBe('密文解不开：只按词元做字面检索')
  })

  it('完整的说明对读屏也有一份（sr-only）', () => {
    render(<ModeChip status={base} />)
    expect(screen.getByText(/向量模型 jina-embeddings/)).toBeTruthy()
  })
})
