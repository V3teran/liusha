import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { ApprovalMark } from './ApprovalMark'

describe('ApprovalMark 审批标记', () => {
  it.each([
    ['pending', '审批（等人批准）'],
    ['approved', '审批（人已批准）'],
    ['rejected', '审批（人已驳回）'],
  ] as const)('%s 态给读屏一句话', (state, label) => {
    render(<ApprovalMark state={state} title="动作 A12" />)
    expect(screen.getByText(label)).toBeInTheDocument()
    expect(document.querySelector(`[data-approval="${state}"]`)).toBeInTheDocument()
    expect(screen.getByTitle('动作 A12')).toBeInTheDocument()
  })

  it('等人批准的标记带唤起注意的样式（图上唯一请人处理的事）', () => {
    render(<ApprovalMark state="pending" />)
    const mark = document.querySelector('[data-approval="pending"]')!
    expect(mark.className).toContain('exp-card-mark-awaiting')
  })

  it('人决定之后是留痕：已批准与已驳回不带唤起样式', () => {
    render(
      <>
        <ApprovalMark state="approved" />
        <ApprovalMark state="rejected" />
      </>,
    )
    expect(document.querySelector('[data-approval="approved"]')!.className).not.toContain('exp-card-mark-awaiting')
    expect(document.querySelector('[data-approval="rejected"]')!.className).not.toContain('exp-card-mark-awaiting')
  })
})
