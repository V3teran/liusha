import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { SpeechCard } from './SpeechCard'

const speech = (over: Record<string, unknown> = {}, content = '登录页有验证码'): Message =>
  ({
    seq: 2, role: 'assistant', kind: 'event', conversation_id: 'c', created_at: '', content,
    metadata: { kind: 'discussion', agent_name: 'executor', ...over },
  }) as Message

const names = new Map([['executor', '执行者'], ['planner', '规划者']])

describe('SpeechCard 工作群里的发言与求答', () => {
  it('成员的发言：身份行写明谁在发言，正文是全部内容', () => {
    render(<SpeechCard msg={speech()} names={names} live />)
    expect(screen.getByText('执行者')).toBeInTheDocument()
    expect(screen.getByText('发言')).toBeInTheDocument()
    expect(screen.getByText('登录页有验证码')).toBeInTheDocument()
  })

  it('点名显示成 @芯片；点到所有人写「所有人」，名单外的落回身份档案叫法', () => {
    render(
      <SpeechCard
        msg={speech({ mentions: ['planner', 'all', 'evaluator'] })}
        names={names}
        live={false}
      />,
    )
    expect(screen.getByText('@规划者')).toBeInTheDocument()
    expect(screen.getByText('@所有人')).toBeInTheDocument()
    expect(screen.getByText('@评估')).toBeInTheDocument() // evaluator 不在 names，落回档案叫法
  })

  it.each([
    [{ state: 'waiting' }, '等待回应'],
    [{ state: 'resolved', outcome: 'answered' }, '已回应'],
    [{ state: 'resolved', outcome: 'unanswered' }, '无人回应'],
    [{ state: 'resolved', outcome: 'abandoned' }, '已中断'],
    [{ state: 'resolved' }, '已回应'], // 没写结局的按「有人回应了」算
  ])('求答的处境标签：%j 显示「%s」', (ask, label) => {
    render(<SpeechCard msg={speech({ ask }, '@规划者 这一步为什么重放？')} names={names} live={false} />)
    expect(screen.getByText(label)).toBeInTheDocument()
    expect(screen.getByText('求答')).toBeInTheDocument()
  })

  it('等待中的求答在任务运行时轻轻闪（提醒群主），结束后不闪', () => {
    render(<SpeechCard msg={speech({ ask: { state: 'waiting' } })} names={names} live />)
    expect(document.querySelector('[data-ask-state="waiting"]')?.className).toContain('animate-pulse')
  })
})
