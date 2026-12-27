import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useMemo, useState } from 'react'
import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import type { ToolPairs } from './threadRows'
import { StepTools } from './StepTools'
import type { Expansion } from './useExpansion'

const base = { conversation_id: 'c', created_at: '', content: '' }

function tool(seq: number, kind: 'tool_call' | 'tool_result', name: string, extra: Record<string, unknown> = {}): Message {
  return { seq, role: 'assistant', kind: 'event', ...base, metadata: { kind, agent_name: 'executor', tool_name: name, ...extra } } as Message
}

// 与 useExpansion 同一份状态逻辑（测试里预置初始展开），展开状态本身的行为已由 useExpansion.test 守住
function useStubExpansion(initial: { folds?: string[]; calls?: number[] } = {}): Expansion {
  const [folds, setFolds] = useState(() => new Set(initial.folds ?? []))
  const [calls, setCalls] = useState(() => new Set(initial.calls ?? []))
  return useMemo(
    () => ({
      isFoldOpen: (k: string) => folds.has(k),
      toggleFold: (k: string) => setFolds((p) => { const n = new Set(p); if (!n.delete(k)) n.add(k); return n }),
      isCallOpen: (s: number) => calls.has(s),
      toggleCall: (s: number) => setCalls((p) => { const n = new Set(p); if (!n.delete(s)) n.add(s); return n }),
    }),
    [folds, calls],
  )
}

function Harness(props: Omit<Parameters<typeof StepTools>[0], 'expansion'> & { initialOpen?: boolean }) {
  const { initialOpen, ...rest } = props
  const expansion = useStubExpansion(initialOpen ? { folds: [rest.foldKey] } : {})
  return <StepTools {...rest} expansion={expansion} />
}

const pairsOf = (calls: Message[], results: Message[]): Pick<ToolPairs, 'matched' | 'matchedResultSeqs'> => {
  const matched = new Map<number, Message>()
  const matchedResultSeqs = new Set<number>()
  results.forEach((r, i) => {
    if (calls[i]) {
      matched.set(calls[i].seq, r)
      matchedResultSeqs.add(r.seq)
    }
  })
  return { matched, matchedResultSeqs }
}

describe('StepTools 组头', () => {
  it('收起时显示次数与工具名预览，同名调用合并计数', () => {
    render(
      <Harness
        foldKey="step-a"
        tools={[
          tool(1, 'tool_call', 'command_run'),
          tool(2, 'tool_result', 'command_run', { result: 'ok' }),
          tool(3, 'tool_call', 'command_run'),
          tool(4, 'tool_call', 'http_request'),
        ]}
      />,
    )
    expect(screen.getByText('3 次工具调用')).toBeInTheDocument()
    expect(screen.getByText('· command_run ×2、http_request')).toBeInTheDocument()
    // 收起时不渲染调用卡
    expect(screen.queryByTestId('tool-call-card')).not.toBeInTheDocument()
    expect(document.querySelectorAll('[data-card="tool-call"]')).toHaveLength(0)
  })

  it('四种以上工具截到前四种，余下用「等」交代', () => {
    render(
      <Harness
        foldKey="step-a"
        tools={[
          tool(1, 'tool_call', 'a_tool'),
          tool(2, 'tool_call', 'b_tool'),
          tool(3, 'tool_call', 'c_tool'),
          tool(4, 'tool_call', 'd_tool'),
          tool(5, 'tool_call', 'e_tool'),
        ]}
      />,
    )
    expect(screen.getByText('· a_tool、b_tool、c_tool、d_tool 等')).toBeInTheDocument()
  })

  it('有未配对的调用时组头写明执行中', () => {
    render(
      <Harness
        foldKey="step-a"
        tools={[tool(1, 'tool_call', 'command_run')]}
        runningSeqs={new Set([1])}
      />,
    )
    expect(screen.getByText('执行中…')).toBeInTheDocument()
  })
})

describe('StepTools 展开', () => {
  it('展开后一次调用一张卡，配对的结果在同一张卡里', async () => {
    const user = userEvent.setup()
    const calls = [tool(1, 'tool_call', 'command_run', { args: '{"command":"ls"}' })]
    const results = [tool(2, 'tool_result', 'command_run', { result: 'file.txt', duration_ms: 120 })]
    render(
      <Harness
        foldKey="step-a"
        initialOpen
        tools={[...calls, ...results]}
        pairs={pairsOf(calls, results)}
      />,
    )
    const cards = document.querySelectorAll('[data-card="tool-call"]')
    expect(cards).toHaveLength(1)
    expect(screen.getByText('command_run')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /command_run/ }))
    // 参数与结果在卡内可见
    expect(screen.getByText(/"command": "ls"/)).toBeInTheDocument()
    expect(screen.getByText('file.txt')).toBeInTheDocument()
  })

  it('配不上调用的结果也渲染成卡；别的组的孤儿不进本组', () => {
    // 本组只有一个孤儿结果（调用事件没落库）
    render(
      <Harness
        foldKey="step-a"
        initialOpen
        tools={[tool(9, 'tool_result', 'web_fetch', { result: '页面内容' })]}
        pairs={{ matched: new Map(), matchedResultSeqs: new Set<number>() }}
      />,
    )
    expect(document.querySelectorAll('[data-card="tool-call"]')).toHaveLength(1)
    expect(screen.getByText('页面内容')).toBeInTheDocument()
  })

  it('执行中的调用展开后无结果、带执行中标记', () => {
    render(
      <Harness
        foldKey="step-a"
        initialOpen
        tools={[tool(1, 'tool_call', 'command_run')]}
        runningSeqs={new Set([1])}
      />,
    )
    const card = document.querySelector('[data-card="tool-call"]')
    expect(card?.getAttribute('data-running')).toBe('true')
    expect(screen.getByLabelText('执行中')).toBeInTheDocument()
  })
})

describe('StepTools 展开状态经 expansion 持有', () => {
  it('点组头开合（重挂后状态不丢的口径由时间线持有保证）', async () => {
    const user = userEvent.setup()
    render(<Harness foldKey="step-a" tools={[tool(1, 'tool_call', 'command_run')]} />)
    const toggle = screen.getByRole('button', { name: /1 次工具调用/ })
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    await user.click(toggle)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(document.querySelectorAll('[data-card="tool-call"]')).toHaveLength(1)
  })
})
