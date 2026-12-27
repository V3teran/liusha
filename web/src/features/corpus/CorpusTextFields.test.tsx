import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { CorpusDraft } from '@/api/corpus'
import { charCount, CorpusTextFields, draftValid, MAX_CONTENT, MAX_TITLE } from './CorpusTextFields'

const draft = (over: Partial<CorpusDraft> = {}): CorpusDraft => ({
  title: '标题',
  content: '正文',
  scenario: null,
  ...over,
})

describe('CorpusTextFields 字数计数与草稿校验（纯函数）', () => {
  it('charCount 按字符（码点）计数，忽略首尾空白，与后端按 rune 校验一致', () => {
    expect(charCount('  你好  ')).toBe(2)
    expect(charCount('👍')).toBe(1)
    expect(charCount('a\nb')).toBe(3)
  })

  it('draftValid：标题、正文都非空且不超上限才算可提交', () => {
    expect(draftValid({ title: '标题', content: '正文', scenario: null })).toBe(true)
    expect(draftValid({ title: '', content: '正文', scenario: null })).toBe(false)
    expect(draftValid({ title: '标题', content: '', scenario: null })).toBe(false)
    expect(draftValid({ title: ' '.repeat(1), content: '正文', scenario: null })).toBe(false)
    expect(draftValid({ title: '标'.repeat(MAX_TITLE + 1), content: '正文', scenario: null })).toBe(false)
    expect(draftValid({ title: '标题', content: '正'.repeat(MAX_CONTENT + 1), scenario: null })).toBe(false)
  })
})

describe('CorpusTextFields 输入框', () => {
  it('标题与正文各带标签与计数，与上限一致', () => {
    render(<CorpusTextFields value={draft()} onChange={vi.fn()} />)
    expect(screen.getByLabelText('标题')).toHaveValue('标题')
    expect(screen.getByLabelText('正文')).toHaveValue('正文')
    expect(screen.getByText(`${2}/${MAX_TITLE}`)).toBeTruthy()
    expect(screen.getByText(`${2}/${MAX_CONTENT}`)).toBeTruthy()
  })

  it('输入回传合并后的草稿', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<CorpusTextFields value={draft()} onChange={onChange} />)
    await user.type(screen.getByLabelText('标题'), '!')
    const last = onChange.mock.calls.at(-1)![0] as CorpusDraft
    expect(last.title).toBe('标题!')
    expect(last.content).toBe('正文')
  })

  it('正文输入回传只改正文，标题原样保留', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<CorpusTextFields value={draft()} onChange={onChange} />)
    await user.type(screen.getByLabelText('正文'), '多')
    const last = onChange.mock.calls.at(-1)![0] as CorpusDraft
    // 受控输入在测试里值不前进：每次击键都从原值合并出新草稿
    expect(last.content).toBe('正文多')
    expect(last.title).toBe('标题')
  })

  it('超出上限时计数变红、输入框标 aria-invalid', () => {
    render(<CorpusTextFields value={draft({ title: '标'.repeat(MAX_TITLE + 1), content: '正'.repeat(MAX_CONTENT + 1) })} onChange={vi.fn()} />)
    expect(screen.getByText(`${MAX_TITLE + 1}/${MAX_TITLE}`).className).toContain('text-status-error')
    expect(screen.getByLabelText('标题')).toHaveAttribute('aria-invalid', 'true')
    expect(screen.getByLabelText('正文')).toHaveAttribute('aria-invalid', 'true')
  })

  it('没超上限时不标 aria-invalid', () => {
    render(<CorpusTextFields value={draft()} onChange={vi.fn()} />)
    expect(screen.getByLabelText('标题')).toHaveAttribute('aria-invalid', 'false')
  })
})
