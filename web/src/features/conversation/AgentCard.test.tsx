import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { AgentCard } from './AgentCard'

describe('AgentCard 智能体的卡', () => {
  it('正文在气泡里；没有时间与复制操作时不渲染元信息行', () => {
    const { container } = render(
      <AgentCard agentName="执行者">
        <p>卡的正文</p>
      </AgentCard>,
    )
    expect(screen.getByText('卡的正文')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '复制' })).not.toBeInTheDocument()
    expect(container.querySelectorAll('time')).toHaveLength(0)
  })

  it('有时间时渲染时间戳（dateTime 带原值）；给复制时出现复制按钮并接回调', async () => {
    const user = userEvent.setup()
    const onCopy = vi.fn()
    render(
      <AgentCard agentName="评估者" createdAt="2026-12-27T08:00:00Z" onCopy={onCopy}>
        <p>正文</p>
      </AgentCard>,
    )
    expect(document.querySelector('time')?.getAttribute('datetime')).toBe('2026-12-27T08:00:00Z')
    await user.click(screen.getByRole('button', { name: '复制' }))
    expect(onCopy).toHaveBeenCalledOnce()
  })
})
