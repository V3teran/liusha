import { Plus } from 'lucide-react'
import { errorText } from '@/api/client'
import type { StandingConstraint } from '@/api/governance'
import { PageHeader } from '@/components/PageHeader'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { Switch } from '@/components/ui/Switch'
import { toast } from '@/components/ui/toast'
import { ConstraintEditor } from '@/features/governance/ConstraintEditor'
import { useEditingSlot } from '@/features/governance/useEditingSlot'
import { useConstraints, useDeleteConstraint, useSaveConstraint } from '@/features/governance/useGovernanceQueries'

// 「约束」页（/constraints）：通用约束——全部任务都要守住的边界，逐条管理。每条有永久编号
// （C1…）：四个智能体每次推理都看得到它、自己守，监察者否决违反约束的动作时引用它。这一批
// 任务另有的约束在新建任务时填写（批次约束）。改了从下一次推理起生效。

export function ConstraintsPage() {
  const q = useConstraints()
  const save = useSaveConstraint()
  const remove = useDeleteConstraint()
  const { editing, switchTo, finish, setDirty } = useEditingSlot()
  const list = q.data ?? []

  const toggle = (c: StandingConstraint, enabled: boolean) =>
    save.mutate({ id: c.id, body: c.body, enabled }, { onError: (e) => toast.error(errorText(e, enabled ? '启用失败' : '停用失败')) })

  const onDelete = async (c: StandingConstraint) => {
    const ok = await confirmAction({
      title: `删除通用约束 ${c.code}？`,
      message: '删除后智能体从下一次推理起不再遵守它；编号不会被以后的约束复用。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    remove.mutate(c.id, { onError: (e) => toast.error(errorText(e, '删除失败')) })
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="约束">
        {editing !== 'new' && (
          <Button size="sm" onClick={() => void switchTo('new')}>
            <Plus />
            新建
          </Button>
        )}
      </PageHeader>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-4xl flex-col gap-3 px-6 py-6">
          {editing === 'new' && (
            <ConstraintEditor constraint={null} onCancel={() => void switchTo(null)} onSaved={finish} onDirtyChange={setDirty} />
          )}
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取约束失败')} onRetry={() => void q.refetch()} />
          ) : list.length === 0 && editing !== 'new' ? (
            <EmptyState kind="empty" noun="通用约束" hint="点「新建」添加一条，全部任务都会遵守它。" />
          ) : (
            list.map((c) =>
              editing === c.id ? (
                <ConstraintEditor key={c.id} constraint={c} onCancel={() => void switchTo(null)} onSaved={finish} onDirtyChange={setDirty} />
              ) : (
                <article
                  key={c.id}
                  aria-label={`通用约束 ${c.code}`}
                  className="flex items-start gap-3 rounded-lg border border-border bg-surface px-4 py-3"
                >
                  <Badge variant="outline" size="sm" className="mt-0.5 font-mono">
                    {c.code}
                  </Badge>
                  <div className="min-w-0 flex-1">
                    <p className="whitespace-pre-wrap text-sm text-text">{c.body}</p>
                    {!c.enabled && (
                      <Badge variant="outline" size="sm" className="mt-1">
                        已停用
                      </Badge>
                    )}
                  </div>
                  <div className="flex flex-shrink-0 items-center gap-1">
                    <Switch
                      checked={c.enabled}
                      disabled={save.isPending}
                      aria-label={`${c.enabled ? '停用' : '启用'} ${c.code}`}
                      onCheckedChange={(v) => toggle(c, v)}
                    />
                    <Button size="xs" variant="ghost" onClick={() => void switchTo(c.id)}>
                      编辑
                    </Button>
                    <Button size="xs" variant="ghost" disabled={remove.isPending} onClick={() => void onDelete(c)}>
                      删除
                    </Button>
                  </div>
                </article>
              ),
            )
          )}
        </div>
      </div>
    </div>
  )
}
