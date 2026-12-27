import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// 记录传给 CodeMirror 的 props（extensions 里是语言扩展对象），渲染成透传 textarea 驱动 onChange。
const cm = vi.hoisted(() => ({ props: [] as Array<Record<string, unknown>> }))
vi.mock('@uiw/react-codemirror', () => ({
  default: (props: Record<string, unknown>) => {
    cm.props.push(props)
    return (
      <textarea
        aria-label="文件内容编辑器"
        value={(props.value as string) ?? ''}
        onChange={(e) => (props.onChange as (v: string) => void)(e.target.value)}
      />
    )
  },
}))

// 语言包打桩成可识别的标记对象，断言 extensions 就能分辨加载了哪个语言。
const py = vi.hoisted(() => ({ make: () => ({ lang: 'python' }) }))
vi.mock('@codemirror/lang-python', () => ({ python: (...a: unknown[]) => py.make(...(a as [])) }))
vi.mock('@codemirror/lang-javascript', () => ({ javascript: () => ({ lang: 'javascript' }) }))
vi.mock('@codemirror/lang-json', () => ({ json: () => ({ lang: 'json' }) }))
vi.mock('@codemirror/lang-markdown', () => ({ markdown: () => ({ lang: 'markdown' }) }))
vi.mock('@codemirror/language', () => ({ StreamLanguage: { define: () => ({ lang: 'shell' }) } }))
vi.mock('@codemirror/legacy-modes/mode/shell', () => ({ shell: {} }))

import { FileEditor } from './FileEditor'

const lastProps = () => cm.props.at(-1) as { value?: string; extensions: unknown[]; onChange: (v: string) => void }

beforeEach(() => {
  cm.props = []
  py.make = () => ({ lang: 'python' })
})

describe('FileEditor 工作区文件编辑器', () => {
  it('渲染传入的内容，编辑经 onChange 回传', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<FileEditor path="t/a.md" value="旧内容" onChange={onChange} />)
    const box = screen.getByLabelText('文件内容编辑器')
    expect(box).toHaveValue('旧内容')
    await user.type(box, '!')
    expect(onChange).toHaveBeenCalledWith('旧内容!')
  })

  it('按扩展名加载语言：.py 装上 python 语法', async () => {
    render(<FileEditor path="t/poc.py" value="print(1)" onChange={vi.fn()} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([{ lang: 'python' }]))
  })

  it('.sh 加载 shell 模式', async () => {
    render(<FileEditor path="t/run.sh" value="ls" onChange={vi.fn()} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([{ lang: 'shell' }]))
  })

  it('切换文件后语言跟随新文件，不沿用旧语言', async () => {
    const { rerender } = render(<FileEditor path="t/poc.py" value="print(1)" onChange={vi.fn()} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([{ lang: 'python' }]))
    rerender(<FileEditor path="t/notes.md" value="# 标题" onChange={vi.fn()} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([{ lang: 'markdown' }]))
  })

  it('无匹配扩展名（.txt）按纯文本编辑，不装语言扩展', async () => {
    render(<FileEditor path="t/notes.txt" value="文本" onChange={vi.fn()} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([]))
    expect(lastProps().value).toBe('文本')
  })

  it('语言包加载失败只影响高亮：退化成纯文本，内容照常可编辑', async () => {
    py.make = () => {
      throw new Error('chunk 加载失败')
    }
    const onChange = vi.fn()
    render(<FileEditor path="t/poc.py" value="print(1)" onChange={onChange} />)
    await waitFor(() => expect(lastProps().extensions).toEqual([]))
    fireEvent.change(screen.getByLabelText('文件内容编辑器'), { target: { value: 'print(2)' } })
    expect(onChange).toHaveBeenCalledWith('print(2)')
  })
})
