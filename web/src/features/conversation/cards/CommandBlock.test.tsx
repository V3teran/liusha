import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { withdrawDiscussion } from '@/api/conversations'
import type { Message } from '@/api/types'

vi.mock('@/api/conversations', () => ({ withdrawDiscussion: vi.fn() }))
vi.mock('@/components/ui/toast', () => ({ toast: { success: vi.fn(), error: vi.fn() } }))
vi.mock('@/features/workgroup/WorkItemRefs', () => ({ WorkItemRefChips: () => null }))
vi.mock('@/api/attachments', () => ({ attachmentDownloadUrl: (p: string) => `/api/attachments?path=${p}` }))

import { CommandBlock, OriginalLink, ReplyButton } from './CommandBlock'
import { useConversationStore } from '@/stores/conversation'
import { toast } from '@/components/ui/toast'

const msg = (over: Record<string, unknown> = {}, content = '先测登录页，再覆盖找回密码'): Message =>
  ({
    seq: 4, role: 'user', kind: 'message', conversation_id: 'c', created_at: '2026-12-27T08:00:00Z',
    content, metadata: { actor: 'admin', ...over },
  }) as Message

// 公开讨论：event + metadata.kind=discussion（撤回只对发布的讨论）
const discussion = (over: Record<string, unknown> = {}, content = '要说的话'): Message =>
  ({
    seq: 4, role: 'user', kind: 'event', conversation_id: 'c', created_at: '2026-12-27T08:00:00Z',
    content, metadata: { kind: 'discussion', actor: 'admin', ...over },
  }) as Message

const names = new Map([['executor', '执行者']])
const base = { username: 'admin', owner: 'admin', names, onJump: vi.fn(), copied: false, onCopy: vi.fn() }

const renderBlock = (m: Message, over: Partial<typeof base & { original?: Message }> = {}) => {
  const props = { ...base, ...over }
  render(<CommandBlock msg={m} {...props} />)
  return props
}

describe('CommandBlock 人的消息卡', () => {
  beforeEach(() => {
    vi.mocked(withdrawDiscussion).mockReset()
  })

  it('自己的消息靠右、署名「你」并带群主徽标；点名显示 @芯片', () => {
    renderBlock(msg({ mentions: ['executor'] }))
    expect(screen.getByText('你')).toBeInTheDocument()
    expect(screen.getByText('群主')).toBeInTheDocument()
    expect(screen.getByText('@执行者')).toBeInTheDocument()
  })

  it.each([
    ['ask', '提问'],
    ['undetermined', '未处理'],
    [undefined, '指令'],
  ])('自动识别的消息照实际怎么处理的标：%s 标「%s」', (intent, label) => {
    renderBlock(msg(intent ? { intent } : {}))
    expect(screen.getByText(label)).toBeInTheDocument()
  })

  it('问助手（ask_only）的消息不是指令类，不标用途', () => {
    renderBlock(msg({ ask_only: true }))
    expect(screen.queryByText('指令')).not.toBeInTheDocument()
    expect(screen.queryByText('提问')).not.toBeInTheDocument()
  })

  it('别人的消息靠左，没有群主徽标', () => {
    renderBlock(msg({ actor: 'someone-else' }))
    expect(screen.queryByText('群主')).not.toBeInTheDocument()
    expect(screen.getByText('someone-else')).toBeInTheDocument()
  })

  it('引用回复带「跳到原消息」，写明原消息的作者与正文预览', async () => {
    const user = userEvent.setup()
    const original = msg({ actor: 'someone-else' }, '原文的正文')
    original.seq = 2
    const props = renderBlock(msg({ reply_to: 2 }), { original })
    const quote = screen.getByRole('button', { name: /跳到原消息/ })
    await user.click(quote)
    expect(props.onJump).toHaveBeenCalledWith(2)
    expect(quote.textContent).toContain('原文的正文')
  })

  it('原消息不可用时如实交代', () => {
    renderBlock(msg({ reply_to: 2 }))
    expect(screen.getByText('原消息不可用')).toBeInTheDocument()
  })

  it('已撤回的讨论：正文换成「消息已撤回」，复制/回复钮不再出现', () => {
    renderBlock(discussion({ withdrawn: true }))
    expect(screen.getByText('消息已撤回')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '回复' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '复制' })).not.toBeInTheDocument()
    expect(screen.queryByText('要说的话')).not.toBeInTheDocument()
  })

  it('自己发的讨论有撤回钮：撤回成功后把事件并进当前会话', async () => {
    const user = userEvent.setup()
    const event = { seq: 4, conversation_id: 'c', kind: 'event', metadata: { withdrawn: true } } as unknown as Message
    vi.mocked(withdrawDiscussion).mockResolvedValue(event)
    const ingest = vi.fn()
    useConversationStore.setState({ messages: [{ conversation_id: 'c' } as Message], ingest })
    renderBlock(discussion())
    await user.click(screen.getByRole('button', { name: '撤回' }))
    await waitFor(() => expect(vi.mocked(withdrawDiscussion)).toHaveBeenCalledWith('c', 4))
    expect(ingest).toHaveBeenCalledWith(event)
    useConversationStore.setState({ messages: [], ingest: undefined as never })
  })

  it('撤回失败给错误提示', async () => {
    const user = userEvent.setup()
    vi.mocked(withdrawDiscussion).mockRejectedValue(new Error('已被回复'))
    renderBlock(discussion())
    await user.click(screen.getByRole('button', { name: '撤回' }))
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('已被回复'))
  })
})

describe('ReplyButton / OriginalLink 回到原消息的入口', () => {
  it('回复按钮发一个带会话与序号的回帖事件', async () => {
    const user = userEvent.setup()
    const listener = vi.fn()
    window.addEventListener('workgroup:reply', listener)
    render(<ReplyButton msg={msg()} />)
    await user.click(screen.getByRole('button', { name: '回复' }))
    expect(listener).toHaveBeenCalledOnce()
    const detail = (listener.mock.calls[0][0] as CustomEvent).detail
    expect(detail).toEqual({ conversationId: 'c', seq: 4 })
    window.removeEventListener('workgroup:reply', listener)
  })

  it('OriginalLink 写明回应的是谁的消息；没有原消息就不出', async () => {
    const user = userEvent.setup()
    const onJump = vi.fn()
    render(<OriginalLink original={msg({ actor: 'admin' })} username="admin" names={names} onJump={onJump} />)
    await user.click(screen.getByRole('button', { name: /回到原消息/ }))
    expect(onJump).toHaveBeenCalledWith(4)

    const { container } = render(<OriginalLink original={undefined} username="admin" names={names} onJump={onJump} />)
    expect(container).toBeEmptyDOMElement()
  })
})
