import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Brain } from 'lucide-react'
import { useMemo, useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { Fold, FoldToggle, OpenFold } from './Fold'
import type { Expansion } from './useExpansion'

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

describe('FoldToggle 折叠组头', () => {
  it('aria-expanded 跟随状态，点击交回回调', async () => {
    const user = userEvent.setup()
    const onToggle = vi.fn()
    const { rerender } = render(<FoldToggle open={false} onToggle={onToggle}>内部思考</FoldToggle>)
    const btn = screen.getByRole('button', { name: /内部思考/ })
    expect(btn.getAttribute('aria-expanded')).toBe('false')
    await user.click(btn)
    expect(onToggle).toHaveBeenCalledOnce()
    rerender(<FoldToggle open onToggle={onToggle}>内部思考</FoldToggle>)
    expect(btn.getAttribute('aria-expanded')).toBe('true')
  })
})

describe('Fold 折叠的过程文字', () => {
  it('收起只有组头；展开后内容框带着正文，再点收起', async () => {
    const user = userEvent.setup()
    function Harness() {
      const expansion = useStubExpansion()
      return <Fold icon={Brain} label="内部思考" text='模型在想的那些' foldKey="round-r:thinking" expansion={expansion} />
    }
    render(<Harness />)
    expect(screen.queryByRole('region', { name: '内部思考' })).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: /内部思考/ }))
    const region = screen.getByRole('region', { name: '内部思考' })
    expect(region.textContent).toBe('模型在想的那些')

    await user.click(screen.getByRole('button', { name: /内部思考/ }))
    expect(screen.queryByRole('region', { name: '内部思考' })).not.toBeInTheDocument()
  })

  it('展开状态按 foldKey 记在 expansion 上（预置展开的组直接开着）', () => {
    function Harness() {
      const expansion = useStubExpansion(['round-r:thinking'])
      return <Fold icon={Brain} label="内部思考" text="内容" foldKey="round-r:thinking" expansion={expansion} />
    }
    render(<Harness />)
    expect(screen.getByRole('region', { name: '内部思考' })).toBeInTheDocument()
  })
})

describe('OpenFold 还在流式写的段落', () => {
  it('常开：内容直接可见、组头是状态说明不是按钮（不能收起）', () => {
    render(<OpenFold icon={Brain} label="内部思考" status="思考中…" text="写到一半的思考" />)
    expect(screen.getByRole('region', { name: '内部思考' }).textContent).toContain('写到一半的思考')
    expect(screen.getByText('思考中…')).toBeInTheDocument()
    // 没有 button：它开着、不能收起
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })

  it('文字更新后内容跟着长', () => {
    const { rerender } = render(<OpenFold icon={Brain} label="内部思考" status="思考中…" text="第一段" />)
    expect(screen.getByRole('region', { name: '内部思考' }).textContent).toContain('第一段')
    rerender(<OpenFold icon={Brain} label="内部思考" status="思考中…" text="第一段 第二段" />)
    expect(screen.getByRole('region', { name: '内部思考' }).textContent).toContain('第二段')
  })
})
