import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { Phrases } from './Phrases'

describe('Phrases 短语组', () => {
  it('每个短语自成一段，短语之间给读屏一个停顿', () => {
    const { container } = render(<Phrases parts={['执行 2 个任务', '并发上限 4']} />)
    expect(screen.getByText('执行 2 个任务')).toBeInTheDocument()
    expect(screen.getByText('并发上限 4')).toBeInTheDocument()
    // 停顿是给读屏的「，」：整组念出来是两个短语，而不是连成一句话
    expect(container.textContent).toBe('执行 2 个任务，并发上限 4')
  })

  it('只有一个短语时后面不停顿', () => {
    const { container } = render(<Phrases parts={['在线']} />)
    expect(container.textContent).toBe('在线')
  })

  it('没有短语就什么都不渲染', () => {
    const { container } = render(<Phrases parts={[]} />)
    expect(container.textContent).toBe('')
  })
})
