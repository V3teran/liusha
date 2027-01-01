import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
// CodeMirror 真实例在 jsdom 无法键盘驱动——mock 为透传 textarea（value/onChange 契约同产品）
vi.mock('@uiw/react-codemirror', () => ({
  default: (props: { value?: string; onChange?: (v: string) => void; 'aria-label'?: string }) => (
    <textarea
      aria-label={props['aria-label'] ?? '文件内容编辑器'}
      value={props.value ?? ''}
      onChange={(e) => props.onChange?.(e.target.value)}
    />
  ),
}))
import { act, fireEvent } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { WorkspacePage } from './WorkspacePage'
import {
  createWorkspaceFile,
  deleteWorkspacePath,
  getWorkspaceFile,
  getWorkspaceTree,
  putWorkspaceFile,
} from '@/api/workspaces'
import { ConfirmHost } from '@/components/ui/confirm'
import { Toaster } from '@/components/ui/toast'
import { ApiError } from '@/api/client'


vi.mock('@/api/workspaces', () => ({
  getWorkspaceTree: vi.fn(),
  getWorkspaceFile: vi.fn(),
  putWorkspaceFile: vi.fn(),
  createWorkspaceFile: vi.fn(),
  mkdirWorkspace: vi.fn(),
  deleteWorkspacePath: vi.fn(),
  downloadWorkspacePath: vi.fn(),
}))

const mockedTree = getWorkspaceTree as unknown as ReturnType<typeof vi.fn>
const mockedFile = getWorkspaceFile as unknown as ReturnType<typeof vi.fn>
const mockedPut = putWorkspaceFile as unknown as ReturnType<typeof vi.fn>
const mockedCreate = createWorkspaceFile as unknown as ReturnType<typeof vi.fn>

function makeEntry(path: string, isDir = false) {
  return { path, depth: path.split('/').length - (isDir ? 1 : 0), size: 8, is_dir: isDir, mod_time: '2026-11-01T10:00:00Z' }
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const router = createMemoryRouter([
    { path: '/', element: <WorkspacePage /> },
    { path: '/other', element: <div>其他页面</div> },
  ])
  render(
    <QueryClientProvider client={qc}>
      <RouterProvider router={router} />
      <ConfirmHost />
      <Toaster />
    </QueryClientProvider>,
  )
  return router
}

describe('WorkspacePage', () => {
  it('直接展示整棵文件结构（目录弱化行 + 文件行），默认最新任务在前', async () => {
    mockedTree.mockImplementation(() =>
      Promise.resolve({
        entries: [makeEntry('task-abc/', true), makeEntry('task-abc/work/', true), makeEntry('task-abc/work/poc.py')],
        unreachable: [],
      }),
    )
    renderPage()

    // 树行按组序渲染（React Query 二次渲染存在一帧数据空窗，断言一律重试式）
    await waitFor(() => {
      const rows = screen.getAllByRole('listitem')
      expect(rows.length).toBe(3)
      expect(rows[0].textContent).toContain('task-abc')
      expect(rows[1].textContent).toContain('work')
      expect(rows[2].textContent).toContain('poc.py')
    })
    expect(screen.getByText(/个批次工作区/)).toBeTruthy()
  })

  it('点击文件打开编辑，保存直传字节（根相对路径）', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    mockedFile.mockResolvedValue({
      path: 'task-abc/work/poc.py', binary: false, content: 'old', size: 3,
      truncated: false, mod_time: '2026-11-01T10:00:01Z',
    })
    mockedPut.mockResolvedValue(undefined)
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'poc.py' }))
    const box = await screen.findByDisplayValue('old')
    // 编辑器内容注入用 fireEvent.change（确定性单事件），点击类交互仍走 userEvent
    fireEvent.change(box, { target: { value: 'new' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    await waitFor(() => expect(mockedPut).toHaveBeenCalledTimes(1))
    const args = mockedPut.mock.calls[0]
    expect(args[0]).toBe('task-abc/work/poc.py')
    expect(new TextDecoder().decode(args[1] as Uint8Array)).toBe('new')
  })

  it('保存失败：提示失败原因并保留草稿供重试', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    mockedFile.mockResolvedValue({
      path: 'task-abc/work/poc.py', binary: false, content: 'old', size: 3,
      truncated: false, mod_time: '2026-11-01T10:00:01Z',
    })
    mockedPut.mockRejectedValue(new Error('403 forbidden'))
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'poc.py' }))
    fireEvent.change(await screen.findByDisplayValue('old'), { target: { value: 'edited' } })
    fireEvent.click(screen.getByRole('button', { name: '保存' }))
    expect(await screen.findByText(/保存失败.*403 forbidden/)).toBeInTheDocument()
    expect(screen.getByDisplayValue('edited')).toBeInTheDocument()
  })

  // 读取失败不得落进可编辑的空白编辑器：在空白里输入并保存，会用一份用户从没见过的内容覆盖原文
  it('文件读取失败：显示可重试的错误，不给编辑器与保存', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    mockedFile.mockReset()
    mockedFile.mockRejectedValueOnce(new Error('502 bad gateway'))
    mockedFile.mockResolvedValue({
      path: 'task-abc/work/poc.py', binary: false, content: 'old', size: 3,
      truncated: false, mod_time: '2026-11-01T10:00:01Z',
    })
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'poc.py' }))
    expect(await screen.findByText(/502 bad gateway/)).toBeInTheDocument()
    expect(screen.queryByLabelText('文件内容编辑器')).toBeNull()
    expect(screen.queryByRole('button', { name: '保存' })).toBeNull()

    await user.click(screen.getByRole('button', { name: /重试/ }))
    expect(await screen.findByDisplayValue('old')).toBeInTheDocument()
  })

  it('超大文件只读预览：无保存入口，不能编辑（避免用前段覆盖全文）', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/out/big.log')], unreachable: [] })
    mockedFile.mockResolvedValue({
      path: 'task-abc/out/big.log', binary: false, content: 'head-part', size: 9_000_000,
      truncated: true, mod_time: '2026-11-01T10:00:01Z',
    })
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: 'big.log' }))
    const box = await screen.findByLabelText('文件内容预览（只读）')
    expect(box).toHaveAttribute('readonly')
    expect(screen.queryByRole('button', { name: '保存' })).toBeNull()
  })

  it('搜索过滤树（命中 + 祖先链），无匹配显示占位', async () => {
    mockedTree.mockResolvedValue({ entries: [
      makeEntry('task-abc/', true),
      makeEntry('task-abc/work/', true),
      makeEntry('task-abc/work/poc.py'),
      makeEntry('task-xyz/', true),
    ], unreachable: [] })
    const user = userEvent.setup()
    renderPage()

    await screen.findByRole('button', { name: 'poc.py' })
    await user.type(screen.getByLabelText('搜索工作区'), 'xyz')
    expect(screen.getByRole('button', { name: 'task-xyz' })).toBeTruthy()
    // 命中 + 祖先链之外整体滤掉（无匹配占位仅在结果为空时出现，此处有结果）
    await waitFor(() => expect(screen.queryByRole('button', { name: 'poc.py' })).toBeNull())
  })

  it('批次 / 任务目录显示接口给的名字，搜索也能按名字命中（看到该任务的文件）', async () => {
    mockedTree.mockResolvedValue({ entries: [
      { ...makeEntry('a1/', true), label: '夜间复扫' },
      { ...makeEntry('a1/t1/', true), label: '测试商城 shop.local' },
      makeEntry('a1/t1/report.md'),
      { ...makeEntry('a1/t2/', true), label: '测试博客 blog.local' },
      makeEntry('a1/t2/notes.txt'),
    ], unreachable: [] })
    const user = userEvent.setup()
    renderPage()

    expect(await screen.findByRole('button', { name: '测试商城 shop.local' })).toBeTruthy()
    await user.type(screen.getByLabelText('搜索工作区'), '商城')
    expect(screen.getByRole('button', { name: 'report.md' })).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole('button', { name: 'notes.txt' })).toBeNull())
  })

  it('新建文件走独占创建、根相对路径（点按钮展开输入，确认提交）', async () => {
    mockedTree.mockResolvedValue({ entries: [], unreachable: [] })
    mockedPut.mockReset()
    mockedCreate.mockReset()
    mockedCreate.mockResolvedValue(undefined)
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: '新建文件' }))
    const input = await screen.findByLabelText('新建路径')
    await user.type(input, 'task-new/work/poc.py')
    await user.click(screen.getByRole('button', { name: '确认新建' }))
    await waitFor(() => {
      expect(mockedCreate).toHaveBeenCalledWith('task-new/work/poc.py', expect.any(Uint8Array))
    })
    expect(mockedPut).not.toHaveBeenCalled()
  })

  it('新建请求期间编辑了当前文件，取消丢弃后仍能继续编辑', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('work/a.txt')], unreachable: [] })
    mockedFile.mockResolvedValue({ content: '原文' })
    let finish!: () => void
    mockedCreate.mockImplementationOnce(() => new Promise<void>((resolve) => { finish = resolve }))
    const user = userEvent.setup()
    renderPage()
    await user.click(await screen.findByRole('button', { name: 'a.txt' }))
    const box = await screen.findByDisplayValue('原文')
    await user.click(screen.getByRole('button', { name: '新建文件' }))
    fireEvent.change(screen.getByLabelText('新建路径'), { target: { value: 'work/b.txt' } })
    await user.click(screen.getByRole('button', { name: '确认新建' }))
    fireEvent.change(box, { target: { value: '新草稿' } })
    await act(async () => finish())
    expect(screen.getByRole('alertdialog')).toHaveTextContent('丢弃未保存的修改')
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(screen.getByDisplayValue('新草稿')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'a.txt' })).toHaveAttribute('aria-current', 'true')
  })

  it('只有未保存时刷新才会受阻，恢复原文即解除', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('work/a.txt')], unreachable: [] })
    mockedFile.mockResolvedValue({ content: '原文' })
    renderPage()
    fireEvent.click(await screen.findByRole('button', { name: 'a.txt' }))
    const box = await screen.findByDisplayValue('原文')
    const canLeave = () => window.dispatchEvent(new Event('beforeunload', { cancelable: true }))
    expect(canLeave()).toBe(true)
    fireEvent.change(box, { target: { value: '新草稿' } })
    expect(canLeave()).toBe(false)
    fireEvent.change(box, { target: { value: '原文' } })
    expect(canLeave()).toBe(true)
  })

  it('站内离页可取消以保留草稿，确认丢弃才跳转', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('work/a.txt')], unreachable: [] })
    mockedFile.mockResolvedValue({ content: '原文' })
    const user = userEvent.setup()
    const router = renderPage()
    await user.click(await screen.findByRole('button', { name: 'a.txt' }))
    fireEvent.change(await screen.findByDisplayValue('原文'), { target: { value: '新草稿' } })
    await act(async () => router.navigate('/other'))
    await user.click(screen.getByRole('button', { name: '取消' }))
    expect(screen.getByDisplayValue('新草稿')).toBeInTheDocument()
    await act(async () => router.navigate('/other'))
    await user.click(screen.getByRole('button', { name: '丢弃修改' }))
    expect(await screen.findByText('其他页面')).toBeInTheDocument()
  })

  // 「新建」重名不得清空已有文件：不发覆盖写，就地提示重名，输入保留供改名
  it('新建文件重名：就地提示、不发覆盖写，原文件内容不变', async () => {
    const files: Record<string, string> = { 'task-abc/work/poc.py': 'original' }
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    mockedPut.mockReset()
    mockedPut.mockImplementation((p: string, data: Uint8Array) => {
      files[p] = new TextDecoder().decode(data)
      return Promise.resolve()
    })
    mockedCreate.mockReset()
    mockedCreate.mockImplementation((p: string, data: Uint8Array) => {
      if (p in files) return Promise.reject(new ApiError('POST', 409, `${p} 已存在，换一个名字或直接打开它编辑`))
      files[p] = new TextDecoder().decode(data)
      return Promise.resolve()
    })
    const user = userEvent.setup()
    renderPage()

    await user.click(await screen.findByRole('button', { name: '新建文件' }))
    await user.type(await screen.findByLabelText('新建路径'), 'task-abc/work/poc.py')
    await user.click(screen.getByRole('button', { name: '确认新建' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('task-abc/work/poc.py 已存在')
    expect(mockedPut).not.toHaveBeenCalled()
    expect(files['task-abc/work/poc.py']).toBe('original')
    expect(screen.getByLabelText('新建路径')).toHaveValue('task-abc/work/poc.py')

    // 改名后错误消失
    await user.type(screen.getByLabelText('新建路径'), '2')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  // 展开目录、打开文件是树的主操作：键盘用户要能聚焦并激活它们，目录报告展开状态
  it('键盘：目录按钮带展开状态、Enter 折叠，文件按钮 Enter 打开', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/', true), makeEntry('task-abc/poc.py')], unreachable: [] })
    mockedFile.mockResolvedValue({
      path: 'task-abc/poc.py', binary: false, content: 'body', size: 4,
      truncated: false, mod_time: '2026-11-01T10:00:01Z',
    })
    const user = userEvent.setup()
    renderPage()

    const dir = await screen.findByRole('button', { name: 'task-abc' })
    expect(dir).toHaveAttribute('aria-expanded', 'true')
    const file = screen.getByRole('button', { name: 'poc.py' })
    file.focus()
    await user.keyboard('{Enter}')
    expect(await screen.findByDisplayValue('body')).toBeInTheDocument()

    dir.focus()
    await user.keyboard('{Enter}')
    expect(dir).toHaveAttribute('aria-expanded', 'false')
    await waitFor(() => expect(screen.queryByRole('button', { name: 'poc.py' })).toBeNull())
  })

  it('点击目录折叠/展开子节点，折叠全部收起所有组', async () => {
    mockedTree.mockResolvedValue({ entries: [
      makeEntry('task-abc/', true),
      makeEntry('task-abc/work/', true),
      makeEntry('task-abc/work/poc.py'),
      makeEntry('task-xyz/', true),
    ], unreachable: [] })
    const user = userEvent.setup()
    renderPage()

    await screen.findByRole('button', { name: 'poc.py' })
    // 点目录 → 折叠（子节点消失），再点 → 展开（子节点回来）
    await user.click(screen.getByRole('button', { name: 'task-abc' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'poc.py' })).toBeNull())
    await user.click(screen.getByRole('button', { name: 'task-abc' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'poc.py' })).toBeTruthy())
    // 折叠全部 → 两组子节点都消失，目录行保留
    await user.click(screen.getByRole('button', { name: '折叠全部' }))
    await waitFor(() => {
      expect(screen.queryByRole('button', { name: 'poc.py' })).toBeNull()
      expect(screen.queryByRole('button', { name: 'work' })).toBeNull()
      expect(screen.getByRole('button', { name: 'task-abc' })).toBeTruthy()
      expect(screen.getByRole('button', { name: 'task-xyz' })).toBeTruthy()
    })
  })

  // 搜索从全部展开开始（浏览时折起的目录不藏搜到的条目），搜索里折叠照常生效（箭头与下级一致）但只对
  // 当前搜索词成立，清掉搜索词回到浏览时的样子
  it('折叠分浏览与搜索两份：搜索不继承浏览时的折叠，换搜索词即作废，不带到浏览里', async () => {
    mockedTree.mockResolvedValue({ entries: [
      makeEntry('batch-a/', true),
      makeEntry('batch-a/task-1/', true),
      makeEntry('batch-a/task-1/report.md'),
      makeEntry('batch-b/', true),
      makeEntry('batch-b/task-2/', true),
      makeEntry('batch-b/task-2/notes.txt'),
    ], unreachable: [] })
    const user = userEvent.setup()
    renderPage()

    await screen.findByRole('button', { name: 'report.md' })
    // 浏览时折起一个批次
    await user.click(screen.getByRole('button', { name: 'batch-a' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'report.md' })).toBeNull())
    // 搜到它的文件时不会被浏览时折起的目录藏住
    await user.type(screen.getByLabelText('搜索工作区'), 'report')
    expect(await screen.findByRole('button', { name: 'report.md' })).toBeTruthy()
    const batch = screen.getByRole('button', { name: 'batch-a' })
    expect(batch).toHaveAttribute('aria-expanded', 'true')
    // 搜索里折叠照常生效：箭头朝右时下级跟着藏起
    await user.click(screen.getByRole('button', { name: 'batch-a' }))
    expect(batch).toHaveAttribute('aria-expanded', 'false')
    await waitFor(() => expect(screen.queryByRole('button', { name: 'report.md' })).toBeNull())
    // 换一个搜索词：上一次搜索里折起的作废，从全部展开开始
    await user.clear(screen.getByLabelText('搜索工作区'))
    await user.type(screen.getByLabelText('搜索工作区'), 'notes')
    expect(await screen.findByRole('button', { name: 'notes.txt' })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'batch-b' })).toHaveAttribute('aria-expanded', 'true')
    // 清掉搜索词：浏览时的折叠原样还在，搜索里折起的不带过来
    await user.clear(screen.getByLabelText('搜索工作区'))
    await waitFor(() => expect(screen.getByRole('button', { name: 'notes.txt' })).toBeTruthy())
    expect(screen.queryByRole('button', { name: 'report.md' })).toBeNull()
    expect(screen.getByRole('button', { name: 'batch-b' })).toHaveAttribute('aria-expanded', 'true')
    await user.click(screen.getByRole('button', { name: 'batch-a' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'report.md' })).toBeTruthy())
  })

  it('删除走确认 + 根相对路径', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    ;(deleteWorkspacePath as unknown as ReturnType<typeof vi.fn>).mockResolvedValue(undefined)
    const user = userEvent.setup()
    renderPage()

    await screen.findByRole('button', { name: 'poc.py' })
    await user.click(screen.getByRole('button', { name: '删除 task-abc/work/poc.py' }))
    expect(deleteWorkspacePath).not.toHaveBeenCalled()
    await user.click(await screen.findByRole('button', { name: '确认删除' }))
    await waitFor(() => {
      expect(deleteWorkspacePath).toHaveBeenCalledWith('task-abc/work/poc.py')
    })
  })

  it('删掉正打开着的文件：不再重取它的内容（文件已经没了，重取只会换回 404）', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    mockedFile.mockResolvedValue({
      path: 'task-abc/work/poc.py', binary: false, content: 'old', size: 3,
      truncated: false, mod_time: '2026-11-01T10:00:01Z',
    })
    ;(deleteWorkspacePath as unknown as ReturnType<typeof vi.fn>).mockResolvedValue(undefined)
    const user = userEvent.setup()
    renderPage()
    const reads = mockedFile.mock.calls.length // 本文件的调用计数跨用例累计，只比这一次里的增量

    await user.click(await screen.findByRole('button', { name: 'poc.py' }))
    await screen.findByDisplayValue('old')
    await waitFor(() => expect(mockedFile.mock.calls.length).toBe(reads + 1))
    await user.click(screen.getByRole('button', { name: '删除' }))
    await user.click(await screen.findByRole('button', { name: '确认删除' }))
    await waitFor(() => expect(deleteWorkspacePath).toHaveBeenCalledWith('task-abc/work/poc.py'))
    await waitFor(() => expect(screen.queryByDisplayValue('old')).toBeNull())
    expect(mockedFile.mock.calls.length).toBe(reads + 1)
  })

  // 任务的文件在它所属的沙盒上，树是各台合并的：某台连不上时树照常给出其余各台的，页面点名
  // 是哪台——不然看起来就像那台沙盒上的文件全没了。
  it('连不上的沙盒点名提示，其余各台的文件照常列出', async () => {
    mockedTree.mockResolvedValue({
      entries: [makeEntry('task-abc/work/poc.py')],
      unreachable: ['edge-2'],
    })
    renderPage()

    expect(await screen.findByRole('button', { name: 'poc.py' })).toBeTruthy()
    const note = screen.getByRole('note')
    expect(note.textContent).toContain('edge-2')
    expect(note.textContent).toContain('暂缺')
  })

  it('沙盒都连得上时没有提示', async () => {
    mockedTree.mockResolvedValue({ entries: [makeEntry('task-abc/work/poc.py')], unreachable: [] })
    renderPage()

    await screen.findByRole('button', { name: 'poc.py' })
    expect(screen.queryByRole('note')).toBeNull()
  })
})
