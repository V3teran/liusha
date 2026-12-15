import { PageHeader } from '@/components/PageHeader'
import { useCallback, useMemo, useState } from 'react'
import { useSelectedParam, type HistoryOptions } from '@/hooks/useSelectedParam'
import { useListKeyboardNav } from '@/hooks/useListKeyboardNav'
import { useMediaQuery } from '@/hooks/useMediaQuery'
import { CalendarClock, Plus } from 'lucide-react'
import { TaskFilterBar } from '@/features/tasks/TaskFilterBar'
import { TaskTable } from '@/features/tasks/TaskTable'
import { TaskDetailPane } from '@/features/tasks/TaskDetailPane'
import { NewTaskDialog } from '@/features/tasks/NewTaskDialog'
import { SchedulesDrawer } from '@/features/tasks/SchedulesDrawer'
import { hasTaskFilter, useTaskFilters } from '@/features/tasks/useTaskFilters'
import { useTaskDetail, useTaskList } from '@/features/tasks/useTaskQueries'
import type { TaskSummary } from '@/api/types'
import { PaginationToolbar } from '@/components/ui/PaginationToolbar'
import { Button } from '@/components/ui/Button'
import { ErrorState } from '@/components/ui/ErrorState'
import * as Dialog from '@radix-ui/react-dialog'
import { useReturnFocus } from '@/hooks/useReturnFocus'
import { errorText } from '@/api/client'

// 任务模块：assignment（批次）→ task（执行实体）的列表视图。人工下发 1 assignment → N task，
// 代理捕获 1 assignment → 1 task；每 task 绑一个对话（详情板跳转）。
//
// 布局：左列表（筛选 + 10 列表 + 分页）+ 右详情板（点行选中，Esc/✕ 关闭）。
// 筛选/分页态与打开的任务都进 URL（useTaskFilters / useSelectedParam），列表含 active 任务时
// 15s 轮询推进状态/进度。
export function TasksPage() {
  const { filters, page, size, setFilters, setPage, setSize, resetFilters } = useTaskFilters()
  const listQuery = useTaskList(filters, page, size)

  const rows = useMemo(() => listQuery.data?.items ?? [], [listQuery.data])
  const total = listQuery.data?.total ?? 0
  const totalPages = Math.max(1, Math.ceil(total / size))

  const [selected, select] = useSelectedParam()
  const selectedId = selected || null
  const isWide = useMediaQuery('(min-width: 768px)', true)
  // ≥1280 列表与 440px 详情并排（列表区 ≥ 584px，放得下紧凑列）；768–1279 详情是模态抽屉
  const isDocked = useMediaQuery('(min-width: 1280px)', true)
  const layout = !isWide ? 'full' : isDocked ? 'docked' : 'drawer'
  const returnFocus = useReturnFocus(layout === 'drawer' && selectedId !== null)
  const detailQuery = useTaskDetail(selectedId)
  // 列表行已带全量派生列，详情请求返回前先用行数据撑住详情板（零闪跳）。
  const rowTask = useMemo(() => rows.find((r) => r.id === selectedId) ?? null, [rows, selectedId])
  const detail = detailQuery.data ?? rowTask

  const [dialogOpen, setDialogOpen] = useState(false)
  // 定时模板抽屉：页头入口打开全部模板；任务详情「定时」标记打开并定位到来源模板。
  const [schedulesOpen, setSchedulesOpen] = useState(false)
  const [scheduleFocus, setScheduleFocus] = useState<string | null>(null)
  const openSchedules = useCallback((focus: string | null) => {
    setScheduleFocus(focus)
    setSchedulesOpen(true)
  }, [])

  const selectRow = useCallback((row: TaskSummary) => select(row.id), [select])
  const closeDetail = useCallback(() => select(''), [select])
  const selectById = useCallback((id: string | null, opts?: HistoryOptions) => select(id ?? '', opts), [select])

  // 键盘导航（↑/↓ 移动选中、Esc 清除）——两页同构，抽 useListKeyboardNav
  const { onListKeyDown } = useListKeyboardNav(rows, selectedId, selectById)

  const listError = listQuery.isError ? (errorText(listQuery.error, '加载失败')) : ''

  const detailPane = (
    <TaskDetailPane
      task={detail}
      loading={detailQuery.isPending && !rowTask}
      error={detailQuery.isError ? (errorText(detailQuery.error, '加载详情失败')) : ''}
      onRetry={() => void detailQuery.refetch()}
      onClose={closeDetail}
      onOperated={() => {
        void detailQuery.refetch()
        void listQuery.refetch()
      }}
      onOpenSchedule={openSchedules}
    />
  )

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="任务">
        <Button variant="secondary" onClick={() => openSchedules(null)}>
          <CalendarClock />
          定时模板
        </Button>
        <Button onClick={() => setDialogOpen(true)}>
          <Plus />
          新建任务
        </Button>
      </PageHeader>

      {/* 列表与详情三档（任务表是宽数据表，详情固定 440px）：
          - < 768：选中时详情独占，关闭回到列表；
          - 768–1279：详情是右侧模态抽屉，列表保持全宽与全部列；
          - ≥ 1280：左右并排（扫列表、右钻详情保持行上下文），列表只留主列——来源、批次、
            用量、时间与控制都在旁边的详情里。
          原先 768 起就并排：1024 宽度下列表区只剩约 300px，筛选栏与表格都挤坏了。 */}
      <div className="flex min-h-0 flex-1">
        {(isWide || !selectedId) && (
          <div className="flex min-h-0 min-w-0 flex-1 flex-col">
            <TaskFilterBar
              filters={filters}
              onChange={setFilters}
              onReset={resetFilters}
              onRefresh={() => void listQuery.refetch()}
              trailing={
                <PaginationToolbar
                  page={page}
                  pageSize={size}
                  total={total}
                  totalPages={totalPages}
                  onPageChange={setPage}
                  onPageSizeChange={setSize}
                  loading={listQuery.isFetching}
                />
              }
            />
            {/* 方向键导航挂在滚动容器上：从聚焦行冒泡而来（grid 语义在表格本身）。 */}
            <div
              onKeyDown={onListKeyDown}
              className="min-h-0 flex-1 overflow-y-auto px-6 py-4 outline-none"
            >
              {listError ? (
                <ErrorState message={listError} onRetry={() => void listQuery.refetch()} />
              ) : (
                <TaskTable
                  rows={rows}
                  loading={listQuery.isPending}
                  hasFilter={hasTaskFilter(filters)}
                  offset={(page - 1) * size}
                  selectedId={selectedId}
                  onRowClick={selectRow}
                  onOperated={() => void listQuery.refetch()}
                  compact={isDocked && selectedId !== null}
                />
              )}
            </div>
          </div>
        )}

        {selectedId && layout !== 'drawer' && (
          <aside aria-label="任务详情" className={layout === 'docked' ? 'w-[440px] shrink-0' : 'w-full'}>
            {detailPane}
          </aside>
        )}
      </div>

      {/* 768–1279：详情是右侧模态抽屉（与发现页同一模式）。背景不可交互：非模态的浮层会盖住
          筛选栏右端的分页器与表格右侧的操作钮，它们却仍能被 Tab 聚焦（WCAG 2.4.11）。 */}
      <Dialog.Root open={layout === 'drawer' && selectedId !== null} onOpenChange={(open) => !open && closeDetail()}>
        <Dialog.Portal>
          <Dialog.Overlay className="app-overlay" />
          <Dialog.Content
            aria-describedby={undefined}
            onCloseAutoFocus={returnFocus}
            className="tac-modal fixed inset-y-0 right-0 flex h-full w-full flex-col bg-surface shadow-2xl outline-none sm:max-w-[440px]"
          >
            <Dialog.Title className="sr-only">任务详情</Dialog.Title>
            {detailPane}
          </Dialog.Content>
        </Dialog.Portal>
      </Dialog.Root>

      <NewTaskDialog open={dialogOpen} onOpenChange={setDialogOpen} />
      <SchedulesDrawer open={schedulesOpen} onOpenChange={setSchedulesOpen} focusId={scheduleFocus} />
    </div>
  )
}
