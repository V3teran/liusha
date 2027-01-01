import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render as rtlRender, screen, waitFor, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import userEvent from '@testing-library/user-event'
import { Composer } from './Composer'
import { followUp, listAssistantModels, postDiscussion, setAssistantModel, startConversation } from '@/api/conversations'
import { uploadAttachment } from '@/api/attachments'
import { useConversationStore } from '@/stores/conversation'
import { getTaskGraph } from '@/api/explorationgraph'
import { getTaskDetail } from '@/api/tasks'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { WorkgroupContext } from '@/features/workgroup/useWorkgroup'
import * as workgroupApi from '@/api/workgroup'
import { conversationKeys } from './useConversationQueries'
import { assistantChoiceOf } from './useAssistantModels'
import { ApiError } from '@/api/client'
import { toast } from '@/components/ui/toast'
import type { AssistantChoice, AssistantModelOptions, Conversation } from '@/api/types'

vi.mock('@/api/conversations', () => ({
  followUp: vi.fn(),
  postDiscussion: vi.fn(),
  startConversation: vi.fn(),
  listAssistantModels: vi.fn(),
  setAssistantModel: vi.fn(),
}))

vi.mock('@/api/attachments', () => ({
  uploadAttachment: vi.fn(),
}))

vi.mock('@/api/explorationgraph', () => ({
  getTaskGraph: vi.fn(),
}))

vi.mock('@/api/tasks', () => ({
  getTaskDetail: vi.fn(),
}))

// 场景列表：一个缺省场景加一个可选的，够核对「输入框里的场景是哪一份会话选的」。
vi.mock('@/features/scenarios/useScenarioQueries', () => ({
  useScenarioOptions: () => ({
    isSuccess: true,
    data: [
      { code: 'pentest', name: '渗透测试', description: '', body: '', enabled: true, is_builtin: true, is_default: true, customized: [], shadows_builtin: false },
      { code: 'ctf', name: 'CTF', description: '', body: '', enabled: true, is_builtin: true, is_default: false, customized: [], shadows_builtin: false },
    ],
  }),
}))

// 输入框底部的模型选择器与「给助手换模型」走 react-query：每次渲染给一份自己的缓存（用例之间不串），
// 重新渲染沿用同一个。
function render(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const wrap = (el: ReactElement) => <QueryClientProvider client={client}>{el}</QueryClientProvider>
  const rendered = rtlRender(wrap(ui))
  return { ...rendered, client, rerender: (el: ReactElement) => rendered.rerender(wrap(el)) }
}

// 能给助手选的模型：两个用得了的行；缺省时由顺位最小的那一档来答（这里是一个）。
const MODELS: AssistantModelOptions = {
  models: [
    { code: 'glm', name: 'GLM 5.3 Flash', model: 'glm-5.3-flash', reasoning_effort: 'low' },
    { code: 'ds', name: 'DeepSeek V4', model: 'deepseek-v4', reasoning_effort: '' },
  ],
  defaults: [{ code: 'glm', name: 'GLM 5.3 Flash', model: 'glm-5.3-flash', reasoning_effort: 'low' }],
}
const NO_MODELS: AssistantModelOptions = { models: [], defaults: [] }

beforeEach(() => {
  vi.mocked(listAssistantModels).mockResolvedValue(NO_MODELS)
})

describe('Composer', () => {
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.mocked(followUp).mockReset()
    vi.mocked(startConversation).mockReset()
  })

  it('无 convId 发送时调用 startConversation 并触发 onStarted', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: 't-new' })
    const onStarted = vi.fn()
    render(<Composer onStarted={onStarted} onAppended={vi.fn()}  />)

    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '扫一下 example.com')
    const sendBtn = screen.getByRole('button', { name: '发送' })
    await userEvent.click(sendBtn)
    fireEvent.click(screen.getByText('立即发送'))

    await waitFor(() => {
      expect(startConversation).toHaveBeenCalledWith('扫一下 example.com', [], undefined, true, undefined)
      expect(onStarted).toHaveBeenCalledWith('new-conv')
    })
  })

  it('输入法组字中的 Enter 是选词，不发送', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: 't-new' })
    render(<Composer onStarted={vi.fn()} onAppended={vi.fn()} />)
    const textarea = screen.getByLabelText('消息输入')
    fireEvent.change(textarea, { target: { value: 'sao' } })
    fireEvent.keyDown(textarea, { key: 'Enter', isComposing: true })
    fireEvent.keyDown(textarea, { key: 'Enter', keyCode: 229 })
    expect(startConversation).not.toHaveBeenCalled()
    fireEvent.keyDown(textarea, { key: 'Enter' })
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(startConversation).toHaveBeenCalledWith('sao', [], undefined, true, undefined))
  })

  it('有 convId 发送时调用 followUp 并触发 onAppended（携带发送前的 seq 快照）', async () => {
    useConversationStore.getState().ingest({
      seq: 7,
      conversation_id: 'c1',
      role: 'assistant',
      kind: 'message',
      content: 'x',
      metadata: null,
      created_at: '',
    })
    vi.mocked(followUp).mockResolvedValue({ intent: 'action' })
    const onAppended = vi.fn()
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={onAppended}  />)

    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '继续扫')
    const sendBtn = screen.getByRole('button', { name: '发送' })
    await userEvent.click(sendBtn)
    fireEvent.click(screen.getByText('立即发送'))

    await waitFor(() => {
      expect(followUp).toHaveBeenCalledWith('c1', '继续扫', [], undefined, true, [], [])
      expect(onAppended).toHaveBeenCalledWith(7)
    })
  })

  it('followUp 前快照的 seq 不受发送过程中 store lastSeq 增长影响（竞态修复）', async () => {
    useConversationStore.getState().ingest({
      seq: 3,
      conversation_id: 'c1',
      role: 'assistant',
      kind: 'message',
      content: 'x',
      metadata: null,
      created_at: '',
    })
    let resolveFollowUp!: (v: { intent: string }) => void
    vi.mocked(followUp).mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveFollowUp = resolve
        }),
    )
    const onAppended = vi.fn()
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={onAppended}  />)

    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '继续扫')
    await userEvent.click(screen.getByRole('button', { name: '发送' }))
    fireEvent.click(screen.getByText('立即发送'))

    // 发送过程中，SSE 把 lastSeq 推高（模拟并发到达的新事件）。
    useConversationStore.getState().ingest({
      seq: 9,
      conversation_id: 'c1',
      role: 'assistant',
      kind: 'event',
      content: '',
      metadata: null,
      created_at: '',
    })

    resolveFollowUp({ intent: 'scan' })
    await waitFor(() => {
      expect(onAppended).toHaveBeenCalledWith(3) // 快照值，不是 9
    })
  })

  it('followUp 失败时显示发送失败提示（busy 判定已异步化，无同步特例）', async () => {
    vi.mocked(followUp).mockRejectedValue(new Error('network'))
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()}  />)

    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '继续扫')
    await userEvent.click(screen.getByRole('button', { name: '发送' }))
    fireEvent.click(screen.getByText('立即发送'))

    await waitFor(() => {
      expect(screen.getByText('发送失败')).toBeTruthy()
    })
  })

  it('附件上传中按 Enter 不发送（与发送按钮同一闸门），上传完成后才可发送', async () => {
    let finish!: (v: { name: string; size: number; path: string }) => void
    vi.mocked(uploadAttachment).mockReturnValue(new Promise((r) => (finish = r)))
    vi.mocked(followUp).mockResolvedValue({ intent: 'ask' })
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)

    fireEvent.change(screen.getByLabelText('选择附件文件'), { target: { files: [new File(['x'], 'a.txt')] } })
    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '看看这个{Enter}')
    expect(followUp).not.toHaveBeenCalled()

    finish({ name: 'a.txt', size: 1, path: '.staging/c/a.txt' })
    await waitFor(() => expect(screen.getByText('a.txt')).toBeTruthy())
    await userEvent.type(textarea, '{Enter}')
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() =>
      expect(followUp).toHaveBeenCalledWith('c1', '看看这个', [{ name: 'a.txt', size: 1, path: '.staging/c/a.txt' }], undefined, true, [], []),
    )
  })

  it('Enter 触发发送', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: 't-new' })
    const onStarted = vi.fn()
    render(<Composer onStarted={onStarted} onAppended={vi.fn()}  />)

    const textarea = screen.getByLabelText('消息输入')
    await userEvent.type(textarea, '扫一下 example.com')
    await userEvent.keyboard('{Enter}')
    fireEvent.click(screen.getByText('立即发送'))

    await waitFor(() => {
      expect(startConversation).toHaveBeenCalled()
      expect(onStarted).toHaveBeenCalledWith('new-conv')
    })
  })

  it('Shift+Enter 换行，不触发发送', async () => {
    const onStarted = vi.fn()
    render(<Composer onStarted={onStarted} onAppended={vi.fn()}  />)

    const textarea = screen.getByLabelText('消息输入') as HTMLTextAreaElement
    await userEvent.type(textarea, '第一行')
    await userEvent.keyboard('{Shift>}{Enter}{/Shift}')
    await userEvent.type(textarea, '第二行')

    expect(startConversation).not.toHaveBeenCalled()
    expect(textarea.value).toBe('第一行\n第二行')
  })

  it('空 brief 不发送', async () => {
    render(<Composer onStarted={vi.fn()} onAppended={vi.fn()}  />)
    const sendBtn = screen.getByRole('button', { name: '发送' })
    expect(sendBtn).toBeDisabled()
    await userEvent.click(sendBtn)
    expect(screen.queryByText('立即发送')).toBeNull()
    expect(startConversation).not.toHaveBeenCalled()
  })
})

describe('Composer 附件流', () => {
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.mocked(followUp).mockReset()
    vi.mocked(startConversation).mockReset()
    vi.mocked(uploadAttachment).mockReset()
  })

  it('选择即上传落芯片，随消息发送；纯附件（无文本）也可发送', async () => {
    vi.mocked(uploadAttachment).mockResolvedValue({
      name: 'targets.txt', size: 12, path: '.staging/pending/u1/targets.txt',
    })
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: 't-new' })
    const onStarted = vi.fn()
    render(<Composer onStarted={onStarted} onAppended={vi.fn()} />)

    const input = screen.getByLabelText('选择附件文件') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['192.168.1.1'], 'targets.txt')] } })

    // 芯片出现（名称+尺寸），上传请求带文件
    await waitFor(() => {
      expect(uploadAttachment).toHaveBeenCalledTimes(1)
      expect(screen.getByText('targets.txt')).toBeTruthy()
    })

    // 空文本 + 有附件：发送按钮可用，引用随 startConversation 提交后清空
    const sendBtn = screen.getByRole('button', { name: '发送' })
    expect(sendBtn).not.toBeDisabled()
    await userEvent.click(sendBtn)
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => {
      expect(startConversation).toHaveBeenCalledWith(
        '',
        [{ name: 'targets.txt', size: 12, path: '.staging/pending/u1/targets.txt' }],
        undefined, true, undefined,
      )
      expect(onStarted).toHaveBeenCalledWith('new-conv')
    })
    expect(screen.queryByText('targets.txt')).toBeNull()
  })

  it('上传失败就近提示，不中断输入', async () => {
    vi.mocked(uploadAttachment).mockRejectedValue(new Error('上传失败 413: 附件超过上限 100 MiB'))
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)

    const input = screen.getByLabelText('选择附件文件') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['x'], 'big.bin')] } })

    await waitFor(() => {
      expect(screen.getByText(/附件超过上限/)).toBeTruthy()
    })
    // 失败后输入与发送不受影响
    expect(screen.getByRole('button', { name: '发送' })).toBeDisabled() // 无文本无附件
  })

  it('芯片可移除，移除后不随消息发送', async () => {
    vi.mocked(uploadAttachment).mockResolvedValue({
      name: 'a.txt', size: 1, path: '.staging/conv/c1/a.txt',
    })
    render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)

    const input = screen.getByLabelText('选择附件文件') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['x'], 'a.txt')] } })
    await waitFor(() => expect(screen.getByText('a.txt')).toBeTruthy())

    await userEvent.click(screen.getByRole('button', { name: '移除附件 a.txt' }))
    expect(screen.queryByText('a.txt')).toBeNull()
  })
})
describe('Composer 跨会话', () => {
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.mocked(followUp).mockReset()
    vi.mocked(startConversation).mockReset()
    vi.mocked(uploadAttachment).mockReset()
  })

  it('切换会话清空附件芯片（引用是会话域资源，不跨会话提交）', async () => {
    vi.mocked(uploadAttachment).mockResolvedValue({
      name: 'a.txt', size: 1, path: '.staging/conv/c1/a.txt',
    })
    const { rerender } = render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    const input = screen.getByLabelText('选择附件文件') as HTMLInputElement
    fireEvent.change(input, { target: { files: [new File(['x'], 'a.txt')] } })
    await waitFor(() => expect(screen.getByText('a.txt')).toBeTruthy())

    rerender(<Composer convId="c2" onStarted={vi.fn()} onAppended={vi.fn()} />)
    expect(screen.queryByText('a.txt')).toBeNull()
  })

  // 发送在途时切到别的会话：回执属于发出它的那个对话。曾在回执到达后按旧对话补拉、写进
  // 正在看的新建会话的时间线，还把新建会话标成「正在思考」、清掉在新建会话里刚输入的内容。
  it('发送在途时切了会话：不补拉、不置思考、不清新输入', async () => {
    let resolve!: (v: { intent: 'action' }) => void
    vi.mocked(followUp).mockImplementation(() => new Promise((r) => (resolve = r)))
    useConversationStore.setState({ awaitingReply: false }) // reset() 刻意保留思考态，前面的用例会留下它
    const onAppended = vi.fn()
    const { rerender } = render(<Composer convId="a" onStarted={vi.fn()} onAppended={onAppended} />)
    await userEvent.type(screen.getByLabelText('消息输入'), '在 A 里问')
    await userEvent.click(screen.getByRole('button', { name: '发送' }))
    fireEvent.click(screen.getByText('立即发送'))

    rerender(<Composer convId="b" onStarted={vi.fn()} onAppended={onAppended} />)
    const box = screen.getByLabelText('消息输入')
    fireEvent.change(box, { target: { value: '在 B 里问' } })
    resolve({ intent: 'action' })

    await waitFor(() => expect(screen.getByRole('button', { name: '发送' })).toBeEnabled())
    expect(onAppended).not.toHaveBeenCalled()
    expect(useConversationStore.getState().awaitingReply).toBe(false)
    expect(box).toHaveValue('在 B 里问')
  })
})



describe('公开讨论与发送窗口', () => {
  beforeEach(() => { vi.clearAllMocks(); useConversationStore.getState().reset() })

  it.each(['Enter', '点击发送'])('%s 后焦点留在只读草稿，Esc 撤销后可继续输入', async (method) => {
    const user = userEvent.setup()
    render(<Composer convId="one" onStarted={vi.fn()} onAppended={vi.fn()} />)
    const box = screen.getByRole('textbox', { name: '消息输入' })
    await user.type(box, '草稿')
    if (method === 'Enter') await user.keyboard('{Enter}')
    else await user.click(screen.getByRole('button', { name: '发送' }))
    expect(screen.getByRole('button', { name: '撤销发送' })).toBeEnabled()
    expect(box).toHaveFocus()
    expect(box).toBeEnabled()
    await user.keyboard('误输入{Escape}')
    expect(screen.queryByRole('button', { name: '立即发送' })).toBeNull()
    await user.keyboard('补充')
    expect(box).toHaveValue('草稿补充')
    expect(followUp).not.toHaveBeenCalled()
  })

  it('点击撤销后回到输入框', async () => {
    const user = userEvent.setup()
    render(<Composer convId="one" onStarted={vi.fn()} onAppended={vi.fn()} />)
    const box = screen.getByRole('textbox', { name: '消息输入' })
    await user.type(box, '草稿{Enter}')
    await user.click(screen.getByRole('button', { name: '撤销发送' }))
    expect(box).toHaveFocus()
    expect(box).toHaveValue('草稿')
  })

  it('撤销不发布，切换会话也不会把草稿发给别的会话', () => {
    vi.useFakeTimers()
    try {
      const props = { onStarted: vi.fn(), onAppended: vi.fn() }
      const { rerender } = render(<Composer convId="one" {...props} />)
      fireEvent.change(screen.getByLabelText('消息输入'), {target:{value:'旧消息'}})
      fireEvent.click(screen.getByText('发送'))
      fireEvent.click(screen.getByText('撤销发送'))
      vi.advanceTimersByTime(6000)
      expect(followUp).not.toHaveBeenCalled()
      expect(screen.getByLabelText('消息输入')).toHaveValue('旧消息')
      fireEvent.click(screen.getByText('发送'))
      rerender(<Composer convId="two" {...props} />)
      vi.advanceTimersByTime(6000)
      expect(followUp).not.toHaveBeenCalled()
      expect(screen.getByLabelText('消息输入')).toHaveValue('')
    } finally { vi.useRealTimers() }
  })

  it('公开讨论只发到讨论接口，不触发意图判断', async () => {
    vi.mocked(postDiscussion).mockResolvedValue({seq:3,role:'user',kind:'event',content:'讨论',metadata:null,conversation_id:'one',created_at:''})
    render(<Composer convId="one" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), {target:{value:'discussion'}})
    fireEvent.change(screen.getByLabelText('消息输入'), {target:{value:'@'}})
    fireEvent.click(screen.getByText('@助手'))
    fireEvent.change(screen.getByLabelText('消息输入'), {target:{value:'讨论'}})
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(postDiscussion).toHaveBeenCalledWith('one','讨论',['assistant'],undefined,[]))
    expect(await screen.findByText('讨论已发布')).toBeTruthy()
    expect(followUp).not.toHaveBeenCalled()
  })
})


it('离开后重新进入原会话，迟到的发布回执不清除新草稿', async () => {
  let resolve!: (v: { intent: string }) => void
  vi.mocked(followUp).mockImplementationOnce(() => new Promise(done => { resolve = done }))
  const props = { onStarted: vi.fn(), onAppended: vi.fn() }
  const { rerender } = render(<Composer convId="a" {...props} />)
  fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '第一份' } })
  fireEvent.click(screen.getByText('发送'))
  fireEvent.click(screen.getByText('立即发送'))
  rerender(<Composer convId="b" {...props} />)
  rerender(<Composer convId="a" {...props} />)
  fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '新草稿' } })
  resolve({ intent: 'accepted' })
  await waitFor(() => expect(screen.getByLabelText('消息输入')).toHaveValue('新草稿'))
  expect(props.onAppended).not.toHaveBeenCalled()
  expect(screen.queryByText('消息已保存')).toBeNull()
})

// 工作项都在任务的探索图上：绑定了任务的会话才有「引用工作项」，选中的编号随消息发出（标题由服务端取定）。
describe('引用工作项', () => {
  const action = '11111111-1111-4111-8111-111111111111'
  const result = '22222222-2222-4222-8222-222222222222'
  const node = (id: string, kind: string, content: Record<string, string>, created_at: string) => ({
    id, task_id: 't1', kind, content, source_type: 'planner', created_at, updated_at: created_at,
  }) as never
  function renderInClient(ui: ReactElement) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
  }
  function graphOf(...nodes: ReturnType<typeof node>[]) {
    vi.mocked(getTaskGraph).mockResolvedValue({ nodes, edges: [] } as never)
    vi.mocked(getTaskDetail).mockResolvedValue({ id: 't1', status: 'completed' } as never)
  }
  beforeEach(() => {
    vi.clearAllMocks()
    useConversationStore.getState().reset()
  })

  it('键盘打开引用选择后直接搜索，按 Esc 回到打开它的按钮', async () => {
    graphOf()
    const user = userEvent.setup()
    renderInClient(<Composer convId="one" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    const trigger = screen.getByRole('button', { name: '引用工作项' })
    trigger.focus()
    await user.keyboard('{Enter}')
    expect(screen.getByLabelText('搜索工作项')).toHaveFocus()
    await user.keyboard('{Escape}')
    expect(screen.queryByLabelText('搜索工作项')).toBeNull()
    expect(trigger).toHaveFocus()
  })

  it('普通会话没有可引用的工作项，不出现引用按钮', () => {
    render(<Composer convId="one" onStarted={vi.fn()} onAppended={vi.fn()} />)
    expect(screen.queryByRole('button', { name: '引用工作项' })).toBeNull()
  })

  it('选中探索图上的节点后随消息发出，发完清空；列表最新的在前', async () => {
    graphOf(node(action, 'action', { instruction: '导出订单' }, '2026-12-20T01:00:00Z'), node(result, 'result', { statement: '导出接口未校验权限' }, '2026-12-20T02:00:00Z'))
    vi.mocked(followUp).mockResolvedValue({ intent: 'accepted' })
    renderInClient(<Composer convId="one" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)

    await userEvent.type(screen.getByLabelText('消息输入'), '这一步的结论是怎么得到的')
    expect(screen.queryByRole('group', { name: '选择引用的工作项' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: '引用工作项' }))
    const picker = within(await screen.findByRole('group', { name: '选择引用的工作项' }))
    const rows = await picker.findAllByRole('listitem')
    expect(rows.map((row) => row.textContent)).toEqual([
      '导出接口未校验权限结果',
      '导出订单动作',
    ])

    await userEvent.click(picker.getByRole('button', { name: /导出订单/ }))
    expect(picker.getByText('已选 1/10')).toBeTruthy()
    await userEvent.click(picker.getByRole('button', { name: '完成' }))
    expect(screen.queryByRole('group', { name: '选择引用的工作项' })).toBeNull()
    expect(screen.getByRole('button', { name: '移除引用 导出订单' })).toBeTruthy()

    await userEvent.click(screen.getByRole('button', { name: '发送' }))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(followUp).toHaveBeenCalledWith('one', '这一步的结论是怎么得到的', [], undefined, true, [action], []))
    await waitFor(() => expect(screen.queryByRole('button', { name: '移除引用 导出订单' })).toBeNull())
  })

  it('摘除芯片不再引用；公开讨论同样带着引用发出', async () => {
    graphOf(node(action, 'action', { instruction: '导出订单' }, '2026-12-20T01:00:00Z'), node(result, 'result', { statement: '导出接口未校验权限' }, '2026-12-20T02:00:00Z'))
    vi.mocked(postDiscussion).mockResolvedValue({ seq: 3, role: 'user', kind: 'event', content: '讨论', metadata: null, conversation_id: 'one', created_at: '' })
    renderInClient(<Composer convId="one" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)

    await userEvent.click(screen.getByRole('button', { name: '引用工作项' }))
    const picker = within(await screen.findByRole('group', { name: '选择引用的工作项' }))
    await userEvent.click(await picker.findByRole('button', { name: /导出订单/ }))
    await userEvent.click(picker.getByRole('button', { name: /导出接口未校验权限/ }))
    await userEvent.click(picker.getByRole('button', { name: '完成' }))
    await userEvent.click(screen.getByRole('button', { name: '移除引用 导出接口未校验权限' }))

    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'discussion' } })
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '讨论' } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(postDiscussion).toHaveBeenCalledWith('one', '讨论', [], undefined, [action]))
  })

  it('一条消息至多引用 10 个工作项：选满之后其余的置灰', async () => {
    graphOf(...Array.from({ length: 11 }, (_, i) => node(`00000000-0000-4000-8000-${String(i).padStart(12, '0')}`, 'action', { instruction: `动作 ${i}` }, '2026-12-20T01:00:00Z')))
    renderInClient(<Composer convId="one" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: '引用工作项' }))
    const picker = within(await screen.findByRole('group', { name: '选择引用的工作项' }))
    const list = within(await picker.findByRole('list'))
    for (const row of await list.findAllByRole('button')) await userEvent.click(row)
    expect(picker.getByText('已选 10/10')).toBeTruthy()
    expect(list.getAllByRole('button', { name: /动作/ }).filter((b) => (b as HTMLButtonElement).disabled)).toHaveLength(1)
  })
})

describe('点名是投递地址', () => {
  const group = {
    version: 0, owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: true, announcement: null,
    members: [
      { code: 'planner', name: '规划者', description: '' },
      { code: 'executor', name: '执行者', description: '' },
      { code: 'monitor', name: '监察者', description: '' },
    ],
  } as workgroupApi.Workgroup
  function renderInGroup(ui: ReactElement) {
    return render(<WorkgroupContext.Provider value={{ id: 'c1', group }}>{ui}</WorkgroupContext.Provider>)
  }
  const pick = async (user: ReturnType<typeof userEvent.setup>, name: string) => {
    await user.click(screen.getByRole('button', { name: '提及成员' }))
    await user.click(within(await screen.findByRole('listbox', { name: '选择提及成员' })).getByRole('option', { name: `@${name}` }))
  }
  beforeEach(() => {
    vi.clearAllMocks()
    useConversationStore.getState().reset()
  })

  it('问助手时点到工作成员：不改用途，点名随消息发出，提示它会公开回应', async () => {
    vi.mocked(followUp).mockResolvedValue({ intent: 'accepted' })
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    await pick(user, '规划者')
    expect(screen.getByLabelText('消息用途')).toHaveValue('assistant')
    expect(screen.getByText('向规划者提问，它会公开回应；只看图面与记录，不执行操作。')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '为什么先测登录页' } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(followUp).toHaveBeenCalledWith('c1', '为什么先测登录页', [], undefined, true, [], ['planner']))
  })

  it('任务 / 自动识别下点到执行者：提示会直接指派给它', async () => {
    vi.mocked(followUp).mockResolvedValue({ intent: 'accepted' })
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'auto' } })
    await pick(user, '执行者')
    expect(screen.getByLabelText('消息用途')).toHaveValue('auto')
    expect(screen.getByText('点到执行者：要执行的消息作为指令直接指派给它，提问的由它回应。')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '去看一下登录页' } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(followUp).toHaveBeenCalledWith('c1', '去看一下登录页', [], undefined, false, [], ['executor']))
  })

  it('只点到监察者、再点到规划者：各说清会走到哪', async () => {
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'auto' } })
    await pick(user, '监察者')
    expect(screen.getByText('只点到监察者：要执行的消息是请它复核当前的工作，提问的由它回应。')).toBeTruthy()
    await pick(user, '规划者')
    expect(screen.getByText('系统识别意图：要执行的按点名进入正式入口（监察者、规划者），提问的由被点到的成员回应。')).toBeTruthy()
  })

  it('@所有人替换之前点到的成员；没有点名时回到原来的提示', async () => {
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    expect(screen.queryByText(/向助手提问，不会改变任务/)).toBeNull()
    await pick(user, '规划者')
    await pick(user, '所有人')
    expect(screen.queryByText('@规划者')).toBeNull()
    expect(screen.getByText('向全体提问：由助手汇总回答，不逐个打扰工作成员。')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '@所有人' }))
    expect(screen.queryByText(/向全体提问/)).toBeNull()
  })

  it('问助手与自动识别下点助手就是问助手：不挂芯片；公开讨论里要挂', async () => {
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'auto' } })
    await pick(user, '助手')
    expect(screen.getByLabelText('消息用途')).toHaveValue('assistant')
    expect(screen.queryByRole('button', { name: '@助手' })).toBeNull()
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'discussion' } })
    await pick(user, '助手')
    expect(screen.getByRole('button', { name: '@助手' })).toBeTruthy()
    expect(screen.getByText('公开记录，不改变任务。@ 到的成员会公开回应。')).toBeTruthy()
  })

  it('公开讨论里点到工作成员：芯片随讨论发出', async () => {
    vi.mocked(postDiscussion).mockResolvedValue({ seq: 3, role: 'user', kind: 'event', content: '讨论', metadata: null, conversation_id: 'c1', created_at: '' })
    const user = userEvent.setup()
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'discussion' } })
    await pick(user, '执行者')
    expect(screen.getByText('公开记录，不改变任务。@ 到的成员会公开回应。')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '那条假设验到哪了' } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(postDiscussion).toHaveBeenCalledWith('c1', '那条假设验到哪了', ['executor'], undefined, []))
  })

  // 提示要与实际的处理一致：公开讨论里没人被点到时是助手回答，不是「只是发言」。
  it('公开讨论里不点名：提示写明由助手回答', () => {
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('消息用途'), { target: { value: 'discussion' } })
    expect(screen.getByText('公开记录，不改变任务。@ 成员即请它回应；不 @ 就由助手回答。')).toBeTruthy()
  })

  it('回复一条还在等回应的求答：写明是在作答', () => {
    useConversationStore.getState().ingest({
      seq: 5, conversation_id: 'c1', role: 'assistant', kind: 'event', content: '换不换入口？', created_at: '',
      metadata: { kind: 'discussion', agent_name: 'executor', ask: { state: 'waiting' } },
    } as never)
    renderInGroup(<Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    fireEvent(window, new CustomEvent('workgroup:reply', { detail: { conversationId: 'c1', seq: 5 } }))
    expect(screen.getByLabelText('消息用途')).toHaveValue('discussion')
    expect(screen.getByText('回答求答：换不换入口？')).toBeTruthy()
    expect(screen.getByText('发出去，等回应的成员就会读到')).toBeTruthy()
  })
})

// 输入 @ 出现成员选择器：「@」之后打的字是筛选，选中后「@」和已输入的字不留在正文里。什么算点名与
// 服务端识别手敲点名的是同一条规则，所以手敲得出的点名，输入的时候就有选择器。
describe('输入 @ 带出成员选择器', () => {
  const group = {
    version: 0, owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: true, announcement: null,
    members: [
      { code: 'planner', name: '规划者', description: '' },
      { code: 'executor', name: '执行者', description: '' },
      { code: 'monitor', name: '监察者', description: '' },
    ],
  } as workgroupApi.Workgroup
  const input = () => screen.getByLabelText('消息输入') as HTMLTextAreaElement
  const listbox = () => screen.findByRole('listbox', { name: '选择提及成员' })
  const listed = async () => within(await listbox()).getAllByRole('option').map((option) => option.getAttribute('aria-label'))
  beforeEach(() => {
    vi.clearAllMocks()
    useConversationStore.getState().reset()
  })
  function renderInGroup() {
    return render(<WorkgroupContext.Provider value={{ id: 'c1', group }}><Composer convId="c1" taskId="t1" onStarted={vi.fn()} onAppended={vi.fn()} /></WorkgroupContext.Provider>)
  }

  it('切换到没有对应候选人的会话时不再引用旧选项', async () => {
    const { rerender } = renderInGroup()
    await userEvent.type(input(), '@执')
    expect(await listed()).toEqual(['@执行者'])
    rerender(<WorkgroupContext.Provider value={{ id: 'c2', group: { ...group, members: [] } }}>
      <Composer convId="c2" onStarted={vi.fn()} onAppended={vi.fn()} />
    </WorkgroupContext.Provider>)
    expect(input()).not.toHaveAttribute('aria-activedescendant')
    expect(input()).toHaveValue('')
  })

  it('汉字后面打的「@」也带出选择器，边打边筛，选中后正文里不留「@」和已输入的字', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '请@')
    expect(await listed()).toEqual(['@所有人', '@助手', '@规划者', '@执行者', '@监察者'])
    await user.type(input(), '执')
    expect(await listed()).toEqual(['@执行者'])
    await user.click(within(await listbox()).getByRole('option', { name: '@执行者' }))
    expect(input()).toHaveValue('请')
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(screen.getByRole('button', { name: '@执行者' })).toBeTruthy()
  })

  it('点名后面的正文照旧，光标回到「@」原来在的地方', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '看一下')
    input().setSelectionRange(0, 0)
    await user.keyboard('@规')
    expect(input()).toHaveValue('@规看一下')
    await user.click(within(await listbox()).getByRole('option', { name: '@规划者' }))
    expect(input()).toHaveValue('看一下')
    expect([input().selectionStart, input().selectionEnd]).toEqual([0, 0])
    await user.keyboard('请')
    expect(input()).toHaveValue('请看一下')
  })

  it('对不上任何成员时收起，删回去又出来；邮箱里的「@」不算点名', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), 'a@b.com')
    expect(screen.queryByRole('listbox')).toBeNull()
    await user.clear(input())
    await user.type(input(), '请@zz')
    expect(screen.queryByRole('listbox')).toBeNull()
    await user.keyboard('{Backspace}{Backspace}')
    expect(await listed()).toEqual(['@所有人', '@助手', '@规划者', '@执行者', '@监察者'])
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(input()).toHaveValue('请@')
  })

  // 点名选到一半按 Enter，多半是想选中那个人，不是把消息发出去。
  it('上下键换人、Enter 选中高亮的那个，不发送', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '请@')
    const picker = await listbox()
    expect(input()).toHaveAttribute('aria-activedescendant', within(picker).getByRole('option', { name: '@所有人' }).id)
    await user.keyboard('{ArrowDown}{ArrowDown}')
    expect(input()).toHaveAttribute('aria-activedescendant', within(picker).getByRole('option', { name: '@规划者' }).id)
    await user.keyboard('{ArrowUp}')
    expect(input()).toHaveAttribute('aria-activedescendant', within(picker).getByRole('option', { name: '@助手' }).id)
    await user.keyboard('{ArrowDown}{Enter}')
    expect(input()).toHaveValue('请')
    expect(screen.getByRole('button', { name: '@规划者' })).toBeTruthy()
    expect(screen.queryByRole('status')).toBeNull()
    expect(followUp).not.toHaveBeenCalled()
  })

  it('底部的「@」按钮在光标处插入「@」并带出选择器，之后的筛选、选中与手敲一样', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '请 看一下')
    input().setSelectionRange(2, 2)
    await user.click(screen.getByRole('button', { name: '提及成员' }))
    expect(input()).toHaveValue('请 @看一下')
    // 焦点交回输入框，光标在插入的「@」后面：接着打字就是筛选
    expect(document.activeElement).toBe(input())
    await user.keyboard('监')
    expect(await listed()).toEqual(['@监察者'])
    await user.keyboard('{Enter}')
    expect(input()).toHaveValue('请 看一下')
    expect([input().selectionStart, input().selectionEnd]).toEqual([2, 2])
    expect(screen.getByRole('button', { name: '@监察者' })).toBeTruthy()
  })

  it('选择器开着时再点「@」按钮只是收起，正文不动', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '请@')
    await listbox()
    await user.click(screen.getByRole('button', { name: '提及成员' }))
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(input()).toHaveValue('请@')
    // 光标前已经在一处点名上：再点开对着它，不再插一个「@」
    await user.click(screen.getByRole('button', { name: '提及成员' }))
    expect(input()).toHaveValue('请@')
    await user.click(within(await listbox()).getByRole('option', { name: '@执行者' }))
    expect(input()).toHaveValue('请')
  })

  it('从成员抽屉直接提及：选择器没开，替换的是光标前正在输入的点名；没有就不动正文', async () => {
    const user = userEvent.setup()
    renderInGroup()
    await user.type(input(), '请@规')
    await user.keyboard('{Escape}')
    fireEvent(window, new CustomEvent('workgroup:mention', { detail: { code: 'executor', conversationId: 'c1' } }))
    expect(input()).toHaveValue('请')
    expect(screen.getByRole('button', { name: '@执行者' })).toBeTruthy()
    await user.type(input(), '为什么')
    fireEvent(window, new CustomEvent('workgroup:mention', { detail: { code: 'planner', conversationId: 'c1' } }))
    expect(input()).toHaveValue('请为什么')
    expect(screen.getByRole('button', { name: '@规划者' })).toBeTruthy()
  })
})

describe('场景跟着会话走', () => {
  const select = () => screen.getByLabelText('任务场景') as HTMLSelectElement
  // 发送之后直接等断言：中间多一次 await，回执的更新就落在 act 之外
  const send = (text: string) => {
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: text } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
  }

  // 场景是这份会话的事，不是某一次请求的事：会话上一次选的场景就是输入框里的值，助手按它带着场景背景。
  it('会话上一次选的场景就是输入框里的值，随消息发出的也是它', async () => {
    vi.mocked(followUp).mockResolvedValue({ intent: 'ask' })
    const props = { scenarioControl: { mode: 'pick' as const }, onStarted: vi.fn(), onAppended: vi.fn() }
    const { rerender } = render(<Composer convId="c1" scenarioChoice="ctf" {...props} />)
    expect(select().value).toBe('ctf')
    send('这里怎么拿旗')
    await waitFor(() => expect(followUp).toHaveBeenCalledWith('c1', '这里怎么拿旗', [], 'ctf', true, [], []))

    // 切到别的会话：换成那一份会话上一次选的；明确选了无场景显示的就是无场景
    rerender(<Composer convId="c2" scenarioChoice="" {...props} />)
    expect(select().value).toBe('')
    rerender(<Composer convId="c3" scenarioChoice={null} {...props} />)
    expect(select().value).toBe('pentest')
  })

  it('同一会话的模型变化不抹掉随下一条消息发送的场景', async () => {
    const props = { convId: 'c1', scenarioControl: { mode: 'pick' as const }, onStarted: vi.fn(), onAppended: vi.fn() }
    const { rerender } = render(<Composer {...props} />)
    fireEvent.change(select(), { target: { value: 'ctf' } })
    rerender(<Composer {...props} assistantChoice={{ assistant_model: 'ds', assistant_reasoning_effort: '' }} />)
    expect(select().value).toBe('ctf')
  })

  it('没选过的会话显示缺省场景，发出的不带场景', async () => {
    vi.mocked(followUp).mockResolvedValue({ intent: 'ask' })
    render(<Composer convId="c1" scenarioControl={{ mode: 'pick' }} scenarioChoice={null} onStarted={vi.fn()} onAppended={vi.fn()} />)
    expect(select().value).toBe('pentest')
    send('先聊聊')
    await waitFor(() => expect(followUp).toHaveBeenCalledWith('c1', '先聊聊', [], undefined, true, [], []))
  })

  it('本输入框刚发起的对话沿用用户刚选的场景：会话详情晚一步到达也不改它', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: '' })
    const props = { scenarioControl: { mode: 'pick' as const }, onStarted: vi.fn(), onAppended: vi.fn() }
    const { rerender } = render(<Composer {...props} />)
    fireEvent.change(select(), { target: { value: 'ctf' } })
    send('这里怎么拿旗')
    await waitFor(() => expect(startConversation).toHaveBeenCalledWith('这里怎么拿旗', [], 'ctf', true, undefined))

    rerender(<Composer convId="new-conv" {...props} />)
    expect(select().value).toBe('ctf')
    rerender(<Composer convId="new-conv" scenarioChoice="ctf" {...props} />)
    expect(select().value).toBe('ctf')
  })
})

// 给助手选的模型与思考深度是这份会话的事（模型页的模型池是所有会话的缺省）：会话上存的就是输入框里的值，
// 已有会话里改了当场记到会话上，新会话的选择随首条消息发出。
describe('给助手选模型跟着会话走', () => {
  const model = () => screen.getByLabelText('助手的模型') as HTMLSelectElement
  const effort = () => screen.getByLabelText('助手的思考深度') as HTMLSelectElement
  const send = (text: string) => {
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: text } })
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
  }
  const detail = (id: string, over: Partial<Conversation> = {}): Conversation =>
    ({ id, title: '对话', task_id: '', created_at: '', updated_at: '', ...over }) as Conversation
  // 与详情页同一个接法：输入框读到的选择取自会话详情的缓存（这里只读缓存、不发请求），改了就写回它
  function ComposerIn({ convId }: { convId: string }) {
    const conversation = useQuery({ queryKey: conversationKeys.detail(convId), queryFn: () => Promise.resolve(detail(convId)), enabled: false })
    return (
      <Composer convId={convId} assistantChoice={conversation.data ? assistantChoiceOf(conversation.data) : undefined}
        onStarted={vi.fn()} onAppended={vi.fn()} />
    )
  }
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.mocked(setAssistantModel).mockReset()
    vi.mocked(startConversation).mockReset()
    vi.mocked(followUp).mockReset()
    vi.mocked(listAssistantModels).mockResolvedValue(MODELS)
  })

  it('「跟随缺省」写明不另选时是谁来答；助手没配模型、也没有另选时两个下拉不出现', async () => {
    const first = render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    await screen.findByLabelText('助手的模型')
    within(model()).getByRole('option', { name: '跟随缺省（GLM 5.3 Flash）' })
    within(model()).getByRole('option', { name: 'DeepSeek V4' })
    expect(within(effort()).getAllByRole('option').map((o) => o.textContent)).toEqual([
      '思考深度 · 默认', '思考 · 低', '思考 · 中', '思考 · 高', '思考 · 最高',
    ])
    first.unmount()

    vi.mocked(listAssistantModels).mockResolvedValue({ models: [], defaults: [] })
    const bare = render(<Composer convId="c1" onStarted={vi.fn()} onAppended={vi.fn()} />)
    await waitFor(() => expect(bare.client.getQueryState(['conversations', 'assistant-models'])?.status).toBe('success'))
    expect(screen.queryByLabelText('助手的模型')).toBeNull()
    expect(screen.queryByLabelText('助手的思考深度')).toBeNull()
  })

  it('会话上存的选择就是输入框里的值，换了会话就是那一份的', async () => {
    const props = { onStarted: vi.fn(), onAppended: vi.fn() }
    const { rerender } = render(
      <Composer convId="c1" assistantChoice={{ assistant_model: 'ds', assistant_reasoning_effort: 'high' }} {...props} />,
    )
    await screen.findByLabelText('助手的模型')
    expect(model()).toHaveValue('ds')
    expect(effort()).toHaveValue('high')
    expect(setAssistantModel).not.toHaveBeenCalled() // 只是把会话上的选择显示出来，不算改

    rerender(<Composer convId="c2" assistantChoice={{ assistant_model: '', assistant_reasoning_effort: '' }} {...props} />)
    expect(model()).toHaveValue('')
    expect(effort()).toHaveValue('')
  })

  it('两份会话先后换模型，各自显示并锁住自己的待保存选择', async () => {
    const saves = new Map<string, () => void>()
    vi.mocked(setAssistantModel).mockImplementation((id, choice) => new Promise((resolve) => {
      saves.set(id, () => resolve(choice))
    }))
    const { client, rerender } = render(<ComposerIn convId="a" />)
    client.setQueryData(conversationKeys.detail('a'), detail('a', { assistant_reasoning_effort: 'high' }))
    client.setQueryData(conversationKeys.detail('b'), detail('b', { assistant_model: 'glm', assistant_reasoning_effort: 'low' }))
    await waitFor(() => expect(effort()).toHaveValue('high'))
    fireEvent.change(model(), { target: { value: 'ds' } })
    await waitFor(() => expect(model()).toBeDisabled())

    rerender(<ComposerIn convId="b" />)
    expect(model()).toHaveValue('glm')
    expect(effort()).toHaveValue('low')
    expect(model()).toBeEnabled()
    expect(effort()).toBeEnabled()
    fireEvent.change(effort(), { target: { value: 'max' } })
    await waitFor(() => expect(saves.size).toBe(2))
    rerender(<ComposerIn convId="a" />)
    expect(model()).toHaveValue('ds')
    expect(effort()).toHaveValue('high')
    expect(model()).toBeDisabled()
    saves.get('b')!()
    await waitFor(() => expect(client.isMutating()).toBe(1))
    expect(effort()).toBeDisabled()
    saves.get('a')!()
    await waitFor(() => expect(model()).toBeEnabled())
    rerender(<ComposerIn convId="b" />)
    expect(effort()).toHaveValue('max')
    expect(effort()).toBeEnabled()
  })

  it('旧会话的保存和消息晚返回，不锁住也不覆盖新会话的本地选择', async () => {
    let saved!: () => void
    let appended!: () => void
    vi.mocked(setAssistantModel).mockImplementation((_id, choice) => new Promise((resolve) => { saved = () => resolve(choice) }))
    vi.mocked(followUp).mockImplementationOnce(() => new Promise((resolve) => { appended = () => resolve({ intent: 'ask' }) }))
    vi.mocked(startConversation).mockResolvedValueOnce({ conversation_id: 'new', task_id: '' })
    const props = { scenarioControl: { mode: 'pick' as const }, onStarted: vi.fn(), onAppended: vi.fn() }
    const { client, rerender } = render(<Composer {...props} convId="old" scenarioChoice="ctf"
      assistantChoice={{ assistant_model: 'glm', assistant_reasoning_effort: 'low' }} />)
    await screen.findByLabelText('助手的模型')
    fireEvent.change(model(), { target: { value: 'ds' } })
    await waitFor(() => expect(setAssistantModel).toHaveBeenCalledTimes(1))
    expect(model()).toBeDisabled()
    send('旧消息')
    rerender(<Composer {...props} />)
    expect(model()).toHaveValue('')
    expect(effort()).toHaveValue('')
    expect(model()).toBeEnabled()
    expect(effort()).toBeEnabled()
    expect(screen.getByLabelText('任务场景')).toHaveValue('pentest')
    fireEvent.change(model(), { target: { value: 'glm' } })
    fireEvent.change(effort(), { target: { value: 'max' } })
    fireEvent.change(screen.getByLabelText('任务场景'), { target: { value: '' } })
    fireEvent.change(screen.getByLabelText('消息输入'), { target: { value: '新草稿' } })
    await act(async () => { appended(); saved() })
    await waitFor(() => expect(client.isMutating()).toBe(0))
    // 新建态还没有自己的详情，旧会话迟到的选择不能覆盖草稿。
    rerender(<Composer {...props} scenarioChoice="ctf" assistantChoice={{ assistant_model: 'ds', assistant_reasoning_effort: 'low' }} />)
    expect(props.onAppended).not.toHaveBeenCalled()
    expect(screen.getByLabelText('任务场景')).toHaveValue('')
    expect(screen.getByLabelText('消息输入')).toHaveValue('新草稿')
    expect(model()).toHaveValue('glm')
    expect(effort()).toHaveValue('max')
    expect(setAssistantModel).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByText('发送'))
    fireEvent.click(screen.getByText('立即发送'))
    await waitFor(() => expect(props.onStarted).toHaveBeenCalledWith('new'))
    expect(startConversation).toHaveBeenLastCalledWith('新草稿', [], '', true, { assistant_model: 'glm', assistant_reasoning_effort: 'max' })
  })

  it('离开再新建，上一份草稿迟到的首条消息不接管新草稿', async () => {
    let started!: () => void
    vi.mocked(startConversation).mockImplementationOnce(() => new Promise((resolve) => {
      started = () => resolve({ conversation_id: 'late', task_id: '' })
    }))
    const props = { onStarted: vi.fn(), onAppended: vi.fn() }
    const { rerender } = render(<Composer {...props} />)
    await screen.findByLabelText('助手的模型')
    fireEvent.change(model(), { target: { value: 'ds' } })
    send('上一份')
    rerender(<Composer {...props} convId="a" />)
    rerender(<Composer {...props} />)
    expect(model()).toHaveValue('')
    fireEvent.change(effort(), { target: { value: 'high' } })
    await act(async () => { started() })
    expect(props.onStarted).not.toHaveBeenCalled()
    expect(model()).toHaveValue('')
    expect(effort()).toHaveValue('high')
  })

  it('已有会话里改了：输入框与会话缓存当场换成新的并记到会话上，记的期间不能再改', async () => {
    let resolve!: (choice: AssistantChoice) => void
    vi.mocked(setAssistantModel).mockImplementation(() => new Promise((r) => { resolve = r }))
    const { client } = render(<ComposerIn convId="c1" />)
    client.setQueryData(conversationKeys.detail('c1'), detail('c1'))
    await screen.findByLabelText('助手的模型')

    fireEvent.change(model(), { target: { value: 'ds' } })
    await waitFor(() => expect(setAssistantModel).toHaveBeenCalledWith('c1', { assistant_model: 'ds', assistant_reasoning_effort: '' }))
    expect(model()).toHaveValue('ds')
    expect(client.getQueryData<Conversation>(conversationKeys.detail('c1'))).toMatchObject({ assistant_model: 'ds' })
    expect(model()).toBeDisabled()
    expect(effort()).toBeDisabled()

    resolve({ assistant_model: 'ds', assistant_reasoning_effort: '' })
    await waitFor(() => expect(model()).toBeEnabled())
    expect(model()).toHaveValue('ds')
    fireEvent.change(effort(), { target: { value: 'max' } })
    await waitFor(() => expect(setAssistantModel).toHaveBeenLastCalledWith('c1', { assistant_model: 'ds', assistant_reasoning_effort: 'max' }))
    resolve({ assistant_model: 'ds', assistant_reasoning_effort: 'max' })
    await waitFor(() => expect(model()).toBeEnabled())
    expect(client.getQueryData<Conversation>(conversationKeys.detail('c1'))).toMatchObject({
      assistant_model: 'ds', assistant_reasoning_effort: 'max',
    })
  })

  it('记不上：退回原来的，原因照服务端说的提示', async () => {
    const notify = vi.spyOn(toast, 'error').mockImplementation(() => {})
    vi.mocked(setAssistantModel).mockRejectedValue(new ApiError('PUT', 400, '给助手选的模型已停用或没有密钥'))
    const { client } = render(<ComposerIn convId="c1" />)
    client.setQueryData(conversationKeys.detail('c1'), detail('c1', { assistant_model: 'glm', assistant_reasoning_effort: 'low' }))
    await screen.findByLabelText('助手的模型')
    expect(model()).toHaveValue('glm')

    fireEvent.change(model(), { target: { value: 'ds' } })
    await waitFor(() => expect(model()).toBeEnabled())
    expect(model()).toHaveValue('glm')
    expect(effort()).toHaveValue('low')
    expect(client.getQueryData<Conversation>(conversationKeys.detail('c1'))).toMatchObject({ assistant_model: 'glm', assistant_reasoning_effort: 'low' })
    expect(notify).toHaveBeenCalledWith('给助手选的模型已停用或没有密钥')
  })

  it('所选的模型已经用不了：照它列出并写明，看得到要换', async () => {
    render(<Composer convId="c1" assistantChoice={{ assistant_model: 'gone', assistant_reasoning_effort: '' }} onStarted={vi.fn()} onAppended={vi.fn()} />)
    await screen.findByLabelText('助手的模型')
    expect(model()).toHaveValue('gone')
    within(model()).getByRole('option', { name: '所选的模型（已不可用）' })
  })

  it('新会话里选的随首条消息发出；对话建出来之后输入框里还是刚选的', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: '' })
    const onStarted = vi.fn()
    const props = { onStarted, onAppended: vi.fn() }
    const { rerender } = render(<Composer {...props} />)
    await screen.findByLabelText('助手的模型')
    fireEvent.change(model(), { target: { value: 'ds' } })
    fireEvent.change(effort(), { target: { value: 'high' } })
    expect(setAssistantModel).not.toHaveBeenCalled() // 会话还没建立，没什么可记的

    send('你好')
    await waitFor(() =>
      expect(startConversation).toHaveBeenCalledWith('你好', [], undefined, true, { assistant_model: 'ds', assistant_reasoning_effort: 'high' }),
    )
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith('new-conv'))
    rerender(<Composer convId="new-conv" {...props} />)
    expect(model()).toHaveValue('ds')
    rerender(<Composer convId="new-conv" assistantChoice={{ assistant_model: 'ds', assistant_reasoning_effort: 'high' }} {...props} />)
    expect(model()).toHaveValue('ds')
    expect(effort()).toHaveValue('high')
  })

  it('没另选的新会话：首条消息不带选择', async () => {
    vi.mocked(startConversation).mockResolvedValue({ conversation_id: 'new-conv', task_id: '' })
    render(<Composer onStarted={vi.fn()} onAppended={vi.fn()} />)
    await screen.findByLabelText('助手的模型')
    send('你好')
    await waitFor(() => expect(startConversation).toHaveBeenCalledWith('你好', [], undefined, true, undefined))
  })
})
