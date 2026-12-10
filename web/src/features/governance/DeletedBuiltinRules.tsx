import { errorText } from '@/api/client'
import type { ApprovalRule } from '@/api/governance'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { FIELD_LABEL_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { useRestoreApprovalRule } from './useGovernanceQueries'

/** 已删除的内置规则：不生效，可逐条恢复（恢复成删除前的样子）。 */
export function DeletedBuiltinRules({ rules }: { rules: ApprovalRule[] }) {
  const restore = useRestoreApprovalRule()
  return (
    <section aria-label="已删除的内置规则" className="mt-4 flex flex-col gap-2">
      <h2 className={FIELD_LABEL_CLASS}>已删除的内置规则</h2>
      {rules.map((r) => (
        <article
          key={r.id}
          aria-label={`已删除的审批规则 ${r.code}`}
          className="flex items-start gap-3 rounded-lg border border-dashed border-border px-4 py-3"
        >
          <Badge variant="outline" size="sm" className="mt-0.5 font-mono text-text-tertiary">
            {r.code}
          </Badge>
          <div className="min-w-0 flex-1">
            <p className="text-sm text-text-secondary">{r.name}</p>
            <p className="mt-0.5 whitespace-pre-wrap text-xs text-text-tertiary">{r.description}</p>
          </div>
          <Button
            size="xs"
            variant="secondary"
            disabled={restore.isPending}
            onClick={() =>
              restore.mutate(r.id, {
                onSuccess: () => toast.success(`${r.code} 已恢复`),
                onError: (e) => toast.error(errorText(e, '恢复失败')),
              })
            }
          >
            恢复
          </Button>
        </article>
      ))}
    </section>
  )
}
