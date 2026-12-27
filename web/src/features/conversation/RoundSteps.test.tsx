import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useMemo, useState } from 'react'
import { describe, expect, it } from 'vitest'
import type { Message } from '@/api/types'
import { RoundSteps } from './RoundSteps'
import type { Expansion } from './useExpansion'

const base = { conversation_id: 'c', created_at: '', content: '' }

const step = (seq: number, stepId: string, text: string): Message =>
  ({ seq, role: 'assistant', kind: 'event', ...base, content: text, metadata: { kind: 'step', agent_name: 'executor', round_id: 'r', step_id: stepId } }) as Message
const call = (seq: number, stepId: string, name: string): Message =>
  ({ seq, role: 'assistant', kind: 'event', ...base, metadata: { kind: 'tool_call', agent_name: 'executor', round_id: 'r', step_id: stepId, tool_name: name } }) as Message

function useStubExpansion(initial: string[] = []): Expansion {
  const [folds, setFolds] = useState(() => new Set(initial))
  return useMemo(
    () => ({
      isFoldOpen: (k: string) => folds.has(k),
      toggleFold: (k: string) => setFolds((p) => { const n = new Set(p); if (!n.delete(k)) n.add(k); return n }),
      isCallOpen: () => false,
      toggleCall: () => {},
    }),
    [folds],
  )
}

describe('RoundSteps 一轮的正文', () => {
  it('非紧凑：每步直接显示（思考与它的工具），结论排在最后一步之后', () => {
    function Harness() {
      const expansion = useStubExpansion()
      return (
        <RoundSteps
          process={[step(1, 'a', '先看登录页'), call(2, 'a', 'http_request'), step(3, 'b', '再试弱口令')]}
          expansion={expansion}
          conclusion={<p>登录页存在爆破面</p>}
        />
      )
    }
    const { container } = render(<Harness />)
    expect(document.querySelectorAll('[data-step]')).toHaveLength(2)
    expect(screen.getByText('先看登录页')).toBeInTheDocument()
    expect(screen.getByText('1 次工具调用')).toBeInTheDocument()
    // 结论排在最后：它出现在最后一步（「再试弱口令」）之后
    const body = container.firstElementChild!
    const children = [...body.children].filter((el) => !el.hasAttribute('data-step'))
    expect(children.at(-1)?.textContent).toBe('登录页存在爆破面')
    // 结论由调用方经 conclusion 属性排进来（这里传的是文本节点）
    function Harness2() {
      const expansion = useStubExpansion()
      return <RoundSteps process={[]} expansion={expansion} conclusion={<p>结论文本</p>} />
    }
    const { container: second } = render(<Harness2 />)
    expect(second.textContent).toContain('结论文本')
  })

  it('紧凑（工作视图）：只有「工作过程 · N 步」组头，点开才见步骤', async () => {
    const user = userEvent.setup()
    function Harness() {
      const expansion = useStubExpansion()
      return <RoundSteps process={[step(1, 'a', '先看登录页'), call(2, 'a', 'http_request')]} expansion={expansion} compact />
    }
    render(<Harness />)
    expect(screen.getByText('工作过程 · 1 步')).toBeInTheDocument()
    expect(screen.queryByText('先看登录页')).not.toBeInTheDocument()
    expect(document.querySelectorAll('[data-step]')).toHaveLength(0)

    await user.click(screen.getByRole('button', { name: /工作过程/ }))
    expect(screen.getByText('先看登录页')).toBeInTheDocument()
    expect(document.querySelectorAll('[data-step]')).toHaveLength(1)
  })

  it('紧凑但没有过程（没有步）时不显示组头', () => {
    function Harness() {
      const expansion = useStubExpansion()
      return <RoundSteps process={[]} expansion={expansion} compact conclusion={<p>只有结论</p>} />
    }
    const { container } = render(<Harness />)
    expect(screen.queryByText(/工作过程/)).not.toBeInTheDocument()
    expect(container.textContent).toContain('只有结论')
  })
})
