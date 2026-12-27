import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { OperationSpec, RuleTrigger } from '@/api/governance'
import { TriggersEditor, toDrafts, type TriggerDraft } from './TriggersEditor'

// 纯函数（conditionValues / toDrafts / fromDrafts / triggersProblem）在 TriggersEditor.logic.test.ts；
// 这里只测组件的渲染与交互。
const catalog: OperationSpec[] = [
  { tool: 'command_run', fields: [{ name: 'command', label: '命令' }] },
  { tool: 'http_request', fields: [{ name: 'url', label: 'URL' }, { name: 'method', label: '方法' }] },
] as never

// 受控组件：包一层让 onChange 真正落回 value，多步交互照常走
function Harness({ initial }: { initial: TriggerDraft[] }) {
  const [value, setValue] = useState(initial)
  return <TriggersEditor catalog={catalog} value={value} onChange={setValue} />
}

const renderEditor = (triggers: RuleTrigger[]) => render(<Harness initial={toDrafts(triggers)} />)

const toolOf = (n: number) => screen.getByLabelText(`触发条件 ${n} 的工具`) as HTMLSelectElement
const fieldOf = (n: number) => within(screen.getByRole('group', { name: `触发条件 ${n}` })).getByLabelText('参数') as HTMLSelectElement

describe('TriggersEditor 触发条件编辑器', () => {
  it('每条触发条件一个分组，多条之间用「或」分隔，各组的第一个参数条件都写「当」', () => {
    renderEditor([
      { tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf'] }] },
      { conditions: [{ match: 'is', values: ['https://t'] }] },
    ])
    expect(screen.getByRole('group', { name: '触发条件 1' })).toBeInTheDocument()
    expect(screen.getByRole('group', { name: '触发条件 2' })).toBeInTheDocument()
    expect(screen.getByText('或')).toBeInTheDocument()
    expect(within(screen.getByRole('group', { name: '触发条件 1' })).getByText('当')).toBeInTheDocument()
    expect(within(screen.getByRole('group', { name: '触发条件 2' })).getByText('当')).toBeInTheDocument()
  })

  it('加触发条件：缺省落在 command_run 的 command 上', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['x'] }] }])
    await user.click(screen.getByRole('button', { name: /加触发条件/ }))
    expect(toolOf(2).value).toBe('command_run')
    expect(fieldOf(2).value).toBe('command')
  })

  it('触发条件到 10 条上限后不能再加', () => {
    renderEditor(Array.from({ length: 10 }, () => ({ tool: 'command_run', conditions: [{ field: 'command', match: 'is', values: ['x'] }] })))
    expect(screen.queryByRole('button', { name: /加触发条件/ })).toBeNull()
  })

  it('多于一条时才能删：删掉的从列表里消失，剩一条时没有删除按钮', async () => {
    const user = userEvent.setup()
    renderEditor([
      { tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['x'] }] },
      { tool: 'http_request', conditions: [] },
    ])
    await user.click(screen.getByRole('button', { name: '删掉触发条件 1' }))
    expect(screen.queryByRole('group', { name: '触发条件 2' })).toBeNull()
    expect(toolOf(1).value).toBe('http_request')
    expect(screen.queryByRole('button', { name: '删掉触发条件 1' })).toBeNull()
  })

  it('换工具：新工具没有的参数退回它的唯一参数，有多个参数则退回任意参数', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['x'] }] }])
    // http_request 有两个参数，command 不在其中 → 任意参数
    await user.selectOptions(toolOf(1), 'http_request')
    expect(fieldOf(1).value).toBe('')
    // 换回只有一个参数的工具 → 直接选那个参数
    await user.selectOptions(toolOf(1), 'command_run')
    expect(fieldOf(1).value).toBe('command')
  })

  it('任意工具时参数下拉只能选任意参数：没有参数值就禁用，旧规则带了参数值仍可改', () => {
    renderEditor([{ tool: '', conditions: [{ match: 'is', values: ['x'] }] }])
    expect(fieldOf(1)).toBeDisabled()
    cleanup()

    renderEditor([{ tool: '', conditions: [{ field: 'legacy_field', match: 'is', values: ['x'] }] }])
    expect(fieldOf(1)).toBeEnabled()
  })

  it('旧规则里的工具不在目录里：补在下拉末尾让改掉它的人看得见', () => {
    renderEditor([{ tool: 'legacy_tool', conditions: [] }])
    expect(within(toolOf(1).closest('.flex') as HTMLElement).getByRole('option', { name: 'legacy_tool' })).toBeInTheDocument()
    // 目录还没取到（空目录）时不查工具名：旧值照常显示
    expect((screen.getByRole('option', { name: 'legacy_tool' }) as HTMLOptionElement).selected).toBe(true)
  })

  it('参数条件没有条件（无条件）时提示这个工具的每次操作都会被拦', () => {
    renderEditor([{ tool: 'command_run', conditions: [] }])
    expect(screen.getByText('command_run 的每次操作都会被拦')).toBeInTheDocument()
  })

  it('加参数条件：默认选当前工具唯一的参数；两行写作「当」「且」', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'http_request', conditions: [{ field: 'url', match: 'is', values: ['https://t'] }] }])
    await user.click(within(screen.getByRole('group', { name: '触发条件 1' })).getByRole('button', { name: '加参数条件' }))
    expect(within(screen.getByRole('group', { name: '触发条件 1 的参数条件 2' })).getByLabelText('参数')).toHaveValue('')
    expect(screen.getByText('且')).toBeInTheDocument()
  })

  it('删掉参数条件后回落到「每次操作都会被拦」', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['x'] }] }])
    await user.click(screen.getByRole('button', { name: '删掉触发条件 1 的参数条件 1' }))
    expect(screen.getByText('command_run 的每次操作都会被拦')).toBeInTheDocument()
    expect(screen.queryByLabelText('值')).toBeNull()
  })

  it('值的写法跟着匹配方式走：正则的提示说区分大小写，占位换成正则示例', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['DROP TABLE'] }] }])
    expect(screen.getByText(/含任一段即可/)).toBeInTheDocument()
    await user.selectOptions(screen.getByLabelText('匹配方式'), 'regex')
    expect(screen.getByText(/区分大小写/)).toBeInTheDocument()
    expect(screen.getByPlaceholderText(/\\brm\\s\+-rf/)).toBeInTheDocument()
  })

  it('编辑值文本原样回显（一行一个）', async () => {
    const user = userEvent.setup()
    renderEditor([{ tool: 'command_run', conditions: [{ field: 'command', match: 'contains', values: ['rm -rf', 'mkfs'] }] }])
    const values = screen.getByLabelText('值')
    expect(values).toHaveValue('rm -rf\nmkfs')
    await user.type(values, '\nshred')
    expect(values).toHaveValue('rm -rf\nmkfs\nshred')
  })
})
