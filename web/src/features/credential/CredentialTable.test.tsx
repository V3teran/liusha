import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { CredentialEntry } from '@/api/types'
import type { CredentialTableMeta } from './credentialColumns'
import { CredentialTable } from './CredentialTable'
import type { CredentialRow } from './useCredentialQueries'

const ENTRY: CredentialEntry = { type: 'headers', key: 'Cookie', value: 'sid=1' }

function row(over: Partial<CredentialRow> = {}): CredentialRow {
  return {
    rowId: 'a.local/root',
    host: 'a.local',
    identity: { username: 'root', role: 'admin', credentials: [ENTRY] },
    ...over,
  }
}

function makeMeta(over: Partial<CredentialTableMeta> = {}): CredentialTableMeta {
  return {
    startIndex: 0,
    onBeginEdit: vi.fn(),
    editDraft: null,
    onCommitEdit: vi.fn(),
    onCancelEdit: vi.fn(),
    onDeleteIdentity: vi.fn(),
    onDeleteCred: vi.fn(),
    ...over,
  }
}

describe('CredentialTable 凭证表', () => {
  it('八列固定：页内序号、主机、用户名、角色、凭证、创建与修改时间、操作', () => {
    render(<CredentialTable rows={[row()]} loading={false} hasFilter={false} meta={makeMeta()} />)
    const headers = screen.getAllByRole('columnheader').map((h) => h.textContent)
    expect(headers).toEqual(['#', '主机', '用户名', '角色', '凭证', '创建时间', '修改时间', '操作'])
    const body = screen.getAllByRole('row')[1]
    expect(within(body).getByText('a.local')).toBeInTheDocument()
    expect(within(body).getByText('root')).toBeInTheDocument()
    expect(within(body).getByText('Cookie: sid=1')).toBeInTheDocument()
    // 页内序号 = 当前页首行下标 + 行号 + 1
    expect(within(body).getByText('1')).toBeInTheDocument()
    // 没有时间的行两处都给占位
    expect(within(body).getAllByText('—').length).toBeGreaterThanOrEqual(2)
  })

  it('加载中给骨架行，不出空态', () => {
    const { container } = render(<CredentialTable rows={[]} loading hasFilter={false} meta={makeMeta()} />)
    expect(container.querySelectorAll('tbody tr')).toHaveLength(8)
    expect(screen.queryByText('暂无凭证')).toBeNull()
  })

  it('空表按有没有筛选给不同的空态：没筛选引导录入，有筛选提示放宽', () => {
    const first = render(<CredentialTable rows={[]} loading={false} hasFilter={false} meta={makeMeta()} />)
    expect(within(first.container).getByText('暂无凭证')).toBeInTheDocument()
    expect(within(first.container).getByText('点击「录入」手动添加，或由任务运行时自动写入。')).toBeInTheDocument()

    const second = render(<CredentialTable rows={[]} loading={false} hasFilter meta={makeMeta()} />)
    expect(within(second.container).getByText('没有匹配的凭证')).toBeInTheDocument()
  })

  it('点角色即进入行内编辑：Enter 提交、Esc 取消', async () => {
    const user = userEvent.setup()
    const meta = makeMeta()
    const { rerender } = render(<CredentialTable rows={[row()]} loading={false} hasFilter={false} meta={meta} />)

    await user.click(screen.getByTitle('点击编辑角色'))
    expect(meta.onBeginEdit).toHaveBeenCalledWith('a.local/root', 'role')

    // 草稿由页面层持有，落进来才进编辑态
    rerender(
      <CredentialTable
        rows={[row()]}
        loading={false}
        hasFilter={false}
        meta={makeMeta({ ...meta, editDraft: { rowId: 'a.local/root', field: 'role', value: 'ops' } })}
      />,
    )
    const input = screen.getByRole('textbox') as HTMLInputElement
    expect(input.value).toBe('ops')

    await user.clear(input)
    await user.type(input, 'ops2')
    await user.keyboard('{Enter}')
    expect(meta.onCommitEdit).toHaveBeenCalledWith('ops2')

    await user.keyboard('{Escape}')
    expect(meta.onCancelEdit).toHaveBeenCalledTimes(1)
  })

  it('凭证列每条是点击编辑的原始行，尾部还有「添加」', async () => {
    const user = userEvent.setup()
    const meta = makeMeta()
    render(<CredentialTable rows={[row()]} loading={false} hasFilter={false} meta={meta} />)
    await user.click(screen.getByTitle('点击编辑此凭证（原始 HTTP 行）'))
    expect(meta.onBeginEdit).toHaveBeenCalledWith('a.local/root', 'cred', 0)
    await user.click(screen.getByRole('button', { name: '添加凭证' }))
    expect(meta.onBeginEdit).toHaveBeenCalledWith('a.local/root', 'cred-add')
  })

  it('操作列删掉一个身份的全部凭证，单条凭证可单独删', async () => {
    const user = userEvent.setup()
    const meta = makeMeta()
    const target = row()
    render(<CredentialTable rows={[target]} loading={false} hasFilter={false} meta={meta} />)
    await user.click(screen.getByRole('button', { name: '删除用户名 root 的凭证' }))
    expect(meta.onDeleteIdentity).toHaveBeenCalledWith('a.local', 'root')
    await user.click(screen.getByRole('button', { name: '删除凭证 Cookie' }))
    expect(meta.onDeleteCred).toHaveBeenCalledWith(target, 0)
  })

  it('会话身份只读：显示友好标签与任务状态，不给角色编辑、凭证增删', () => {
    const meta = makeMeta()
    render(
      <CredentialTable
        rows={[row({ rowId: 'a.local/task:x:session', identity: { username: 'task:abcdefgh-1234:session', role: '', credentials: [ENTRY], kind: 'session', task_status: 'completed' } })]}
        loading={false}
        hasFilter={false}
        meta={meta}
      />,
    )
    expect(screen.getByText('会话快照 · abcdefgh')).toBeInTheDocument()
    expect(screen.getByText(/任务 · 已完成/)).toBeInTheDocument()
    expect(screen.queryByTitle('点击编辑角色')).toBeNull()
    expect(screen.queryByRole('button', { name: '添加凭证' })).toBeNull()
    expect(screen.queryByTitle('点击编辑此凭证（原始 HTTP 行）')).toBeNull()
    expect(screen.queryByRole('button', { name: '删除凭证 Cookie' })).toBeNull()
    // 删整个身份的入口仍在（清理靠它）
    expect(screen.getByRole('button', { name: /删除用户名 task:abcdefgh-1234:session 的凭证/ })).toBeInTheDocument()
  })

  it('草稿指向哪一格就只在那格出输入框', () => {
    const meta = makeMeta({ editDraft: { rowId: 'a.local/root', field: 'cred', credIndex: 0, value: 'Cookie: new=1' } })
    render(
      <CredentialTable
        rows={[row({ identity: { username: 'root', role: 'admin', credentials: [ENTRY, { type: 'query', key: 'token', value: 'x' }] } })]}
        loading={false}
        hasFilter={false}
        meta={meta}
      />,
    )
    const input = screen.getByRole('textbox') as HTMLInputElement
    expect(input.value).toBe('Cookie: new=1')
    // 其余条目保持只读原始行
    expect(screen.getByText('[query] token: x')).toBeInTheDocument()
  })
})
