import { beforeEach, describe, expect, it, vi } from 'vitest'
import { openConversationStream } from './eventStream'
import { useConversationStore } from '@/stores/conversation'

// Mock EventSource，模拟浏览器 API（含 addEventListener / onopen / onerror）。
class MockES {
  static last: MockES
  url: string
  withCredentials: boolean
  onmessage: ((e: { data: string; lastEventId: string }) => void) | null = null
  onopen: (() => void) | null = null
  onerror: (() => void) | null = null
  listeners: Record<string, (e: { data: string }) => void> = {}
  closed = false
  constructor(url: string, init?: { withCredentials?: boolean }) {
    this.url = url
    this.withCredentials = !!init?.withCredentials
    MockES.last = this
  }
  addEventListener(name: string, fn: (e: { data: string }) => void) {
    this.listeners[name] = fn
  }
  close() {
    this.closed = true
  }
}

// connectEventStream 同步开 EventSource（鉴权由浏览器同源自动带会话 Cookie），
// flush 等一个宏任务轮，保险起见让断言落在渲染之后。
const flush = () => new Promise((r) => setTimeout(r, 0))

describe('openConversationStream', () => {
  beforeEach(() => {
    useConversationStore.getState().reset()
    vi.stubGlobal('EventSource', MockES as unknown as typeof EventSource)
  })

  it('用 withCredentials 订阅正确 URL，帧灌进 store', async () => {
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-1', store)
    await flush()

    expect(MockES.last.url).toContain('/api/conversations/conv-1/stream')
    expect(MockES.last.withCredentials).toBe(true)

    MockES.last.onmessage!({
      data: JSON.stringify({
        seq: 1,
        conversation_id: 'conv-1',
        role: 'assistant',
        kind: 'event',
        content: 'x',
        metadata: null,
        created_at: '',
      }),
      lastEventId: '1',
    })

    const messages = useConversationStore.getState().messages
    expect(messages).toHaveLength(1)
    expect(messages[0].seq).toBe(1)
    expect(messages[0].seq).toBe(1)

    handle.close()
    expect(MockES.last.closed).toBe(true)
  })

  it('坏帧（无效 JSON）应该被忽略', async () => {
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-2', store)
    await flush()

    MockES.last.onmessage!({ data: 'not json', lastEventId: '1' })

    expect(useConversationStore.getState().messages).toHaveLength(0)
    handle.close()
  })

  it('多帧应该按 seq 有序插入 store', async () => {
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-3', store)
    await flush()

    const frame = (seq: number) => ({
      data: JSON.stringify({
        seq: seq,
        conversation_id: 'conv-3',
        role: 'assistant',
        kind: 'message',
        content: 'msg' + seq,
        metadata: null,
        created_at: '',
      }),
      lastEventId: String(seq),
    })

    MockES.last.onmessage!(frame(3))
    MockES.last.onmessage!(frame(1))
    MockES.last.onmessage!(frame(2))

    const messages = useConversationStore.getState().messages
    expect(messages).toHaveLength(3)
    expect(messages[0].seq).toBe(1)
    expect(messages[1].seq).toBe(2)
    expect(messages[2].seq).toBe(3)

    handle.close()
  })

  it('onopen 触发时状态回调为 open', async () => {
    const store = useConversationStore.getState()
    const onStatusChange = vi.fn()
    const handle = openConversationStream('conv-4', store, onStatusChange)
    await flush()

    expect(onStatusChange).toHaveBeenCalledWith('connecting')
    MockES.last.onopen!()
    expect(onStatusChange).toHaveBeenCalledWith('open')

    handle.close()
  })

  it('event:delta 帧按 agent 分道累积进 store.liveStreams', async () => {
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-5', store)
    await flush()

    MockES.last.listeners['delta']({
      data: JSON.stringify({ delta: true, text: '正在分析', agent_name: 'executor' }),
    })
    MockES.last.listeners['delta']({
      data: JSON.stringify({ delta: true, text: '中…', agent_name: 'executor' }),
    })

    const state = useConversationStore.getState()
    expect(state.liveStreams).toEqual({ executor: { thinking: '', text: '正在分析中…' } })
    expect(state.liveOrder).toEqual(['executor'])

    handle.close()
  })

  it('delta 坏帧（无效 JSON）被忽略，不影响 liveReasoning', async () => {
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-5b', store)
    await flush()

    MockES.last.listeners['delta']({ data: 'not json' })

    expect(useConversationStore.getState().liveStreams).toEqual({})
    handle.close()
  })

  it('onerror 触发后自管重连：关闭旧连接、状态变 reconnecting，退避后开新连接', async () => {
    vi.useFakeTimers()
    const store = useConversationStore.getState()
    const onStatusChange = vi.fn()
    const handle = openConversationStream('conv-6', store, onStatusChange)
    await vi.advanceTimersByTimeAsync(0)

    const firstES = MockES.last
    firstES.onerror!()
    expect(firstES.closed).toBe(true)
    expect(onStatusChange).toHaveBeenCalledWith('reconnecting')

    // 首次重连退避 1000ms（2^0 * 1000）
    await vi.advanceTimersByTimeAsync(1000)
    expect(MockES.last).not.toBe(firstES) // 新开了一个连接
    expect(MockES.last.url).toContain('/api/conversations/conv-6/stream')

    handle.close()
    vi.useRealTimers()
  })

  it('close() 后阻止后续重连（closed 标记生效）', async () => {
    vi.useFakeTimers()
    const store = useConversationStore.getState()
    const handle = openConversationStream('conv-8', store)
    await vi.advanceTimersByTimeAsync(0)

    const es = MockES.last
    handle.close()
    expect(es.closed).toBe(true)

    // close 之后即使触发 onerror，也不应该再开新连接。
    es.onerror?.()
    await vi.advanceTimersByTimeAsync(20000)
    expect(MockES.last).toBe(es) // 没有新连接产生

    vi.useRealTimers()
  })
})


it('断线丢弃临时增量，只从确认的历史端点续读，旧连接迟到帧无效', () => {
  vi.useFakeTimers()
  vi.stubGlobal('EventSource', MockES)
  const store = useConversationStore.getState()
  store.reset()
  const handle = openConversationStream('c', store)
  try {
    const first = MockES.last
    first.listeners.checkpoint({ data: '18' })
    first.onmessage!({ data: JSON.stringify({ conversation_id:'c',seq:22,kind:'message',role:'user' }), lastEventId:'22' })
    first.listeners.delta({data:JSON.stringify({text:'临时文本'})})
    first.onerror!()
    vi.advanceTimersByTime(1000)
    expect(MockES.last.url).toContain('after_seq=18')
    first.listeners.delta({data:JSON.stringify({text:'迟到'})})
    expect(useConversationStore.getState().liveOrder).toEqual([])
  } finally { handle.close(); vi.useRealTimers(); vi.unstubAllGlobals() }
})
