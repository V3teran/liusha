import { useState } from 'react'
import { Plus } from 'lucide-react'
import { errorText } from '@/api/client'
import { PageHeader } from '@/components/PageHeader'
import { Button } from '@/components/ui/Button'
import { EmptyState } from '@/components/ui/EmptyState'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'
import { ApprovalRuleBatchBar } from '@/features/governance/ApprovalRuleBatchBar'
import { ApprovalRuleEditor } from '@/features/governance/ApprovalRuleEditor'
import { ApprovalRuleRow } from '@/features/governance/ApprovalRuleRow'
import { DeletedBuiltinRules } from '@/features/governance/DeletedBuiltinRules'
import { useEditingSlot } from '@/features/governance/useEditingSlot'
import { useApprovalRules } from '@/features/governance/useGovernanceQueries'

// 「审批规则」页（/approval-rules）：哪些操作做之前要先经人批准，逐条管理。每条有永久编号
// （H1…）、说明（为什么要先问人）、触发条件（哪个工具、参数满足什么条件）与适用场景。执行者、
// 评估者每次调用工具之前，系统拿规则逐条比，比中了就停下来问人——不调模型，只认规则里写明的。
// 内置（出厂）规则写入时停用、由部署方按需启用；标「内置」（改过的再标「已自定义」，与技能、场景
// 同一套词），删除后列在「已删除的内置规则」里、可恢复。勾选几条（或全选）后可一次启用、停用、删除。改了从下一次调用起生效。

export function ApprovalRulesPage() {
  const q = useApprovalRules()
  const { editing, switchTo, finish, setDirty } = useEditingSlot()
  const [checked, setChecked] = useState<ReadonlySet<string>>(new Set())
  const all = q.data ?? []
  const rules = all.filter((r) => !r.deleted)
  const deleted = all.filter((r) => r.deleted)
  // 勾选只认列表里还在的规则（别处删掉的不留在选择里）
  const selected = rules.filter((r) => checked.has(r.id))
  const toggleOne = (id: string, on: boolean) =>
    setChecked((cur) => {
      const next = new Set(cur)
      if (on) next.add(id)
      else next.delete(id)
      return next
    })

  return (
    <div className="flex h-full min-h-0 flex-col">
      <PageHeader title="审批规则">
        {editing !== 'new' && (
          <Button size="sm" onClick={() => void switchTo('new')}>
            <Plus />
            新建
          </Button>
        )}
      </PageHeader>
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-4xl flex-col gap-3 px-6 py-6">
          {editing === 'new' && <ApprovalRuleEditor rule={null} onCancel={() => void switchTo(null)} onSaved={finish} onDirtyChange={setDirty} />}
          {q.isLoading ? (
            <LoadingState className="py-12" />
          ) : q.isError ? (
            <ErrorState message={errorText(q.error, '读取审批规则失败')} onRetry={() => void q.refetch()} />
          ) : rules.length === 0 && editing !== 'new' ? (
            <EmptyState
              kind="empty"
              noun="审批规则"
              hint="执行者、评估者调用工具前逐条比对，比中即暂停、等你批准；同一任务里同样的操作只问一次。点「新建」添加。"
            />
          ) : (
            <>
              {rules.length > 0 && (
                <ApprovalRuleBatchBar
                  rules={rules}
                  selected={selected}
                  onSelectAll={(on) => setChecked(new Set(on ? rules.map((r) => r.id) : []))}
                  onDone={() => setChecked(new Set())}
                />
              )}
              {rules.map((r) =>
                editing === r.id ? (
                  <ApprovalRuleEditor key={r.id} rule={r} onCancel={() => void switchTo(null)} onSaved={finish} onDirtyChange={setDirty} />
                ) : (
                  <ApprovalRuleRow
                    key={r.id}
                    rule={r}
                    checked={checked.has(r.id)}
                    onCheck={(on) => toggleOne(r.id, on)}
                    onEdit={() => void switchTo(r.id)}
                  />
                ),
              )}
            </>
          )}
          {deleted.length > 0 && <DeletedBuiltinRules rules={deleted} />}
        </div>
      </div>
    </div>
  )
}
