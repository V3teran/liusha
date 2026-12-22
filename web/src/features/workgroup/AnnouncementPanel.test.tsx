import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ApiError } from '@/api/client'
import * as api from '@/api/workgroup'
import { ConfirmHost } from '@/components/ui/confirm'
import { AnnouncementPanel } from './AnnouncementPanel'
import { useWorkgroupQuery } from './useWorkgroupQueries'
import { WorkgroupContext, useWorkgroupOwner, useWorkgroupRoster } from './useWorkgroup'

vi.mock('@/api/workgroup', () => ({
  getWorkgroup: vi.fn(), putAnnouncement: vi.fn(), deleteAnnouncement: vi.fn(), getAnnouncementHistory: vi.fn(),
}))

const group = (version: number, content: string | null): api.Workgroup => ({
  version, owner: 'alice', owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: true,
  members: [{ code: 'monitor', name: '小赵', description: '关注进度' }],
  announcement: content === null ? null : { version, content, actor: 'alice', created_at: '2026-12-01T00:00:00Z', deleted: false },
})

function Panel() {
  const { context } = useWorkgroupQuery('c1', [])
  return context && <AnnouncementPanel id="c1" group={context.group} />
}

function setup(initial: api.Workgroup) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.mocked(api.getWorkgroup).mockResolvedValue(initial)
  render(<QueryClientProvider client={client}><Panel /><ConfirmHost /></QueryClientProvider>)
  return userEvent.setup()
}

beforeEach(() => vi.resetAllMocks())

describe('群公告', () => {
  it('删除后保留历史，重新发布使用删除版本，空白和过长内容不能提交', async () => {
    const initial = group(2, '周五例会')
    const user = setup(initial)
    vi.mocked(api.deleteAnnouncement).mockResolvedValue({ version: 3 })
    vi.mocked(api.getAnnouncementHistory).mockResolvedValue({ items: [
      { ...initial.announcement!, version: 3, deleted: true, content: '' }, initial.announcement!,
    ] })
    await user.click(await screen.findByText('删除公告'))
    expect(api.deleteAnnouncement).not.toHaveBeenCalled()
    vi.mocked(api.getWorkgroup).mockResolvedValue(group(3, null))
    await user.click(await screen.findByText('确认删除'))
    expect(await screen.findByText('暂无群公告')).toBeTruthy()
    expect(api.deleteAnnouncement).toHaveBeenCalledWith('c1', 2)
    expect(api.getAnnouncementHistory).not.toHaveBeenCalled()
    await user.click(screen.getByText('历史版本'))
    expect(await screen.findByText('已删除公告')).toBeTruthy()
    expect(screen.getByText('周五例会')).toBeTruthy()
    await user.click(screen.getByText('发布公告'))
    const first = screen.getByLabelText('第 1 条')
    await user.type(first, '  ')
    expect(screen.getByText('发布')).toBeDisabled()
    await user.paste('会'.repeat(4001))
    expect(screen.getByText('公告不能超过 4000 字')).toBeTruthy()
    expect(screen.getByText('发布')).toBeDisabled()
    await user.clear(first)
    await user.type(first, ' 新通知 ')
    vi.mocked(api.getWorkgroup).mockResolvedValue(group(4, '新通知'))
    vi.mocked(api.putAnnouncement).mockResolvedValue({ version: 4 })
    await user.click(screen.getByText('发布'))
    expect(api.putAnnouncement).toHaveBeenCalledWith('c1', '新通知', 3)
    await waitFor(() => expect(screen.queryByLabelText('第 1 条')).toBeNull())
    expect(screen.getByText('新通知')).toBeTruthy()
  })

  // 公告是分条的：一条一个输入框，加一条、删一条各改各的；合成的正文一条一行，多条排成带编号的清单。
  it('分条编辑：加一条、删一条，保存成一条一行的正文', async () => {
    const user = setup(group(1, '所有报告用中文。\n先说结论。'))
    const listed = await screen.findByRole('list', { name: '公告分条' })
    expect(within(listed).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['所有报告用中文。', '先说结论。'])

    await user.click(screen.getByText('修改公告'))
    const first = screen.getByLabelText('第 1 条')
    expect(first).toHaveValue('所有报告用中文。')
    expect(first).toHaveFocus()
    expect(screen.getByLabelText('第 2 条')).toHaveValue('先说结论。')
    expect(screen.getByText('保存修改')).toBeDisabled() // 一个字没改

    await user.click(screen.getByRole('button', { name: '添加一条' }))
    const third = screen.getByLabelText('第 3 条')
    expect(third).toHaveFocus()
    await user.type(third, ' 不确定的内容明确标注。 ')
    await user.click(screen.getByRole('button', { name: '删去第 2 条' }))
    expect(screen.queryByLabelText('第 3 条')).toBeNull()
    expect(screen.getByLabelText('第 2 条')).toHaveValue(' 不确定的内容明确标注。 ')
    expect(screen.getByLabelText('第 2 条')).toHaveFocus()

    vi.mocked(api.getWorkgroup).mockResolvedValue(group(2, '所有报告用中文。\n不确定的内容明确标注。'))
    vi.mocked(api.putAnnouncement).mockResolvedValue({ version: 2 })
    await user.click(screen.getByText('保存修改'))
    expect(api.putAnnouncement).toHaveBeenCalledWith('c1', '所有报告用中文。\n不确定的内容明确标注。', 1)
    await waitFor(() => expect(screen.queryByLabelText('第 1 条')).toBeNull())
    const saved = screen.getByRole('list', { name: '公告分条' })
    expect(within(saved).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['所有报告用中文。', '不确定的内容明确标注。'])
  })

  it('只剩一条时删不掉：公告至少留一条才保存得了', async () => {
    const user = setup(group(1, '周五例会'))
    await user.click(await screen.findByText('修改公告'))
    expect(screen.getByRole('button', { name: '删去第 1 条' })).toBeDisabled()
    await user.clear(screen.getByLabelText('第 1 条'))
    expect(screen.getByText('保存修改')).toBeDisabled()
  })

  it('409 后显示新版本且保留草稿，只有用户核对后才按新版本重试', async () => {
    const user = setup(group(1, '原文'))
    await user.click(await screen.findByText('修改公告'))
    const field = screen.getByLabelText('第 1 条')
    await user.clear(field)
    await user.type(field, '我的草稿')
    vi.mocked(api.putAnnouncement).mockRejectedValueOnce(new ApiError('PUT', 409))
    vi.mocked(api.getWorkgroup).mockResolvedValue(group(2, '其他人的修改'))
    await user.click(screen.getByText('保存修改'))
    expect(await screen.findByText('其他人的修改')).toBeTruthy()
    expect(field).toHaveValue('我的草稿')
    expect(api.putAnnouncement).toHaveBeenCalledWith('c1', '我的草稿', 1)
    expect(screen.queryByText('保存修改')).toBeNull()
    await user.click(await screen.findByText('保留草稿，基于第 2 版继续'))
    expect(api.putAnnouncement).toHaveBeenCalledTimes(1)
    vi.mocked(api.getWorkgroup).mockResolvedValue(group(3, '我的草稿'))
    vi.mocked(api.putAnnouncement).mockResolvedValue({ version: 3 })
    await user.click(screen.getByText('保存修改'))
    expect(api.putAnnouncement).toHaveBeenLastCalledWith('c1', '我的草稿', 2)
    await waitFor(() => expect(screen.queryByLabelText('第 1 条')).toBeNull())
  })

  it('非群主只读，不给发布入口', async () => {
    setup({ ...group(0, null), owner_duty: '发起工作、参与交流、管理群公告、作出正式决定', can_manage: false })
    expect(await screen.findByText('暂无群公告')).toBeTruthy()
    expect(screen.queryByRole('button')).toBeNull()
  })
})

it('只读成员和群主限定当前会话，独立渲染不需要 QueryClient', () => {
  function Reader({ id }: { id: string }) {
    return <span>{useWorkgroupOwner(id) ?? '未知'} / {useWorkgroupRoster(id).length}</span>
  }
  const { rerender } = render(<Reader id="c1" />)
  expect(screen.getByText('未知 / 0')).toBeTruthy()
  rerender(
    <WorkgroupContext.Provider value={{ id: 'c1', group: group(1, '通知') }}>
      <Reader id="c1" /><Reader id="c2" />
    </WorkgroupContext.Provider>,
  )
  expect(screen.getByText('alice / 1')).toBeTruthy()
  expect(screen.getByText('未知 / 0')).toBeTruthy()
  expect(api.getWorkgroup).not.toHaveBeenCalled()
})
