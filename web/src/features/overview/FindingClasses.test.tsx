import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { MemoryRouter } from 'react-router-dom'
import { FindingClasses } from './FindingClasses'

interface ClassCount {
  class: string
  name: string
  total: number
  open: number
}

const cls = (klass: string, name: string, total: number, open: number): ClassCount => ({ class: klass, name, total, open })

const renderPanel = (classes: ClassCount[]) =>
  render(
    <MemoryRouter>
      <FindingClasses classes={classes} />
    </MemoryRouter>,
  )

describe('FindingClasses 发现类型分布', () => {
  it('还没有发现时只给空态，不带量也不带行', () => {
    renderPanel([])
    expect(screen.getByText('坐实的发现会按类型汇总在这里。')).toBeInTheDocument()
    // 右上角的「发现台账」常在；类目行（可访问名带精确数的那些）没有
    expect(screen.queryByRole('link', { name: /共 \d+ 条/ })).toBeNull()
    expect(screen.queryByText(/类 ·/)).toBeNull()
  })

  it('标题旁的量是类数与总条数，每类链到按它筛好的台账', () => {
    renderPanel([cls('sqli', 'SQL 注入', 3, 1), cls('xss', '跨站脚本', 2, 2)])
    const panel = screen.getByRole('region', { name: '发现类型' })
    expect(panel.textContent).toContain('2 类 · 5 条')
    expect(screen.getByRole('link', { name: /SQL 注入/ })).toHaveAttribute('href', '/findings?class=sqli')
    expect(screen.getByRole('link', { name: /SQL 注入/ }).getAttribute('title')).toBe('共 3 条，待处理 1 条')
    expect(screen.getByRole('link', { name: /跨站脚本/ })).toHaveAttribute('href', '/findings?class=xss')
    // 可访问名里带精确数（隐藏文本）：读屏读得到条形表达不了的总数与待处理数
    expect(screen.getByRole('link', { name: /共 2 条，待处理 2 条/ })).toBeInTheDocument()
  })

  it('超过八类时多出的合成一行「其余 N 类」，不再逐类列出', () => {
    // 9 类：前 7 类逐行列出，第 8、9 类合成一行
    const classes = Array.from({ length: 9 }, (_, i) => cls(`c${i + 1}`, `类型${i + 1}`, i + 3, i + 1))
    renderPanel(classes)
    expect(screen.getByRole('region', { name: '发现类型' }).textContent).toContain('9 类 · 63 条')
    for (let i = 1; i <= 7; i++) {
      expect(screen.getByRole('link', { name: new RegExp(`类型${i}`) })).toBeInTheDocument()
    }
    // 合成行带两类合计的量（共 10+11=21 条，待处理 8+9=17 条）
    expect(screen.getByLabelText('其余 2 类：共 21 条，待处理 17 条')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /类型8/ })).toBeNull()
    expect(screen.queryByRole('link', { name: /类型9/ })).toBeNull()
  })
})
