import { useMemo, useState } from 'react'
import { AlertTriangle, ArrowDown, ArrowDownToLine, ArrowUp, Loader2, X } from 'lucide-react'
import { errorText } from '@/api/client'
import type { ProviderConfig, ModelPool, PoolMemberConfig } from '@/api/types'
import { ROLE_DEFAULT } from '@/api/types'
import { useProviders, usePools, useSavePool } from './useModelQueries'
import { Select } from '@/components/ui/Select'
import { ErrorState } from '@/components/ui/ErrorState'
import { LoadingState } from '@/components/ui/LoadingState'

// 模型池分区：每个调用者角色一张有序成员表。「顺位」是同一角色内的次序——小的先用，同一顺位
// 之间并行分担负载，下一顺位只在前一顺位整体不可用时才启用（停用、缺密钥、已熔断、账号在
// 额度窗口里）；「忙」不算不可用，忙就排队。
//
// 一次整份替换一个角色的池（PUT /models/pools/:role）：顺位表达的是一份完整次序，逐行增删会
// 让「谁在前」在两次写之间出现空洞。乐观更新在 useModelQueries 的 mutation 层。
//
// 缺省池那一行是「角色没配自己的池时用它」——只配它一份，所有角色都能用。

const ROLE_LABEL: Record<string, string> = {
  planner: '规划者',
  executor: '执行者',
  evaluator: '评估者',
  monitor: '监察者',
  compaction: '上下文压缩',
  distill: '经验沉淀',
  chat: '对话',
  [ROLE_DEFAULT]: '缺省（未单独配置的角色用它）',
}

// 池的顺序：七个角色在前，缺省池最后（它是兜底，不是第八个角色）。
const ROLE_ORDER = ['planner', 'executor', 'evaluator', 'monitor', 'compaction', 'distill', 'chat', ROLE_DEFAULT]

export function PoolView() {
  const providersQuery = useProviders()
  const poolsQuery = usePools()
  const savePool = useSavePool()

  const providers = providersQuery.data ?? []
  const pools = poolsQuery.data?.pools ?? []
  const loading = providersQuery.isLoading || poolsQuery.isLoading
  const loadError = providersQuery.error ?? poolsQuery.error ?? null
  const [actionError, setActionError] = useState('')

  const poolOf = useMemo(() => new Map(pools.map((p) => [p.role, p])), [pools])
  const knownRoles = new Set(pools.map((p) => p.role))
  const extraRoles = [...knownRoles].filter((r) => !ROLE_ORDER.includes(r))
  const rows = [...ROLE_ORDER, ...extraRoles]

  const onSave = (role: string, members: PoolMemberConfig[]) => {
    setActionError('')
    savePool.mutate(
      { role, members },
      { onError: (e) => setActionError(`保存「${ROLE_LABEL[role] ?? role}」失败：${errorText(e, '操作失败')}`) },
    )
  }

  return (
    <section aria-label="模型池">
      <div className="overflow-hidden rounded-xl border border-border bg-surface">
        <div className="border-b border-border px-4 py-3">
          <h2 className="text-sm font-semibold text-text">模型池</h2>
          <p className="mt-1 text-xs text-text-tertiary">
            每类调用按「顺位」取模型：同一顺位并行分担负载，前一组整体不可用时才用下一组。没单独配置的角色用缺省池。
          </p>
        </div>
        {loading ? (
          <LoadingState className="py-10" />
        ) : loadError ? (
          <ErrorState
            message={errorText(loadError, '加载失败')}
            onRetry={() => {
              void providersQuery.refetch()
              void poolsQuery.refetch()
            }}
          />
        ) : (
          <div className="flex flex-col divide-y divide-border">
            {rows.map((role) => (
              <PoolRow
                key={role}
                role={role}
                pool={poolOf.get(role)}
                providers={providers}
                saving={savePool.isPending && savePool.variables?.role === role}
                onSave={(members) => onSave(role, members)}
              />
            ))}
          </div>
        )}
      </div>

      {actionError && (
        <div className="mt-2 flex items-start gap-2 rounded-lg border border-status-error/40 bg-status-error/5 px-4 py-2">
          <AlertTriangle className="mt-0.5 h-3.5 w-3.5 flex-shrink-0 text-status-error" />
          <p className="min-w-0 flex-1 wrap-anywhere text-xs text-status-error">{actionError}</p>
          <button
            type="button"
            onClick={() => setActionError('')}
            aria-label="关闭错误提示"
            className="flex-shrink-0 text-text-tertiary transition-colors hover:text-text"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}
    </section>
  )
}

// 单个角色行：顺位分组 + 每组的成员胶囊 + 「加成员」。
// 改动就地生效（改一处即整份提交），失败由 mutation 回滚缓存并把原因回显在分区脚注。
function PoolRow({
  role,
  pool,
  providers,
  saving,
  onSave,
}: {
  role: string
  pool?: ModelPool
  providers: ProviderConfig[]
  saving: boolean
  onSave: (members: PoolMemberConfig[]) => void
}) {
  const members = pool?.members ?? []
  const byCode = useMemo(() => new Map(providers.map((p) => [p.code, p])), [providers])

  // 顺位分组：groups[i] 是顺位 i+1 的成员。
  const groups = useMemo(() => {
    const max = members.reduce((n, m) => Math.max(n, m.tier), 0)
    const out: PoolMemberConfig[][] = Array.from({ length: max }, () => [])
    for (const m of members) out[m.tier - 1]?.push(m)
    return out
  }, [members])

  const commit = (next: PoolMemberConfig[]) => onSave(next)

  const removeMember = (code: string) => commit(members.filter((m) => m.provider_code !== code))
  const addMember = (code: string) => {
    if (!code || members.some((m) => m.provider_code === code)) return
    // 新成员落在最后一位顺位：加进来先是备份，往上挪由人决定。
    const tier = groups.length + 1
    commit([...members, { provider_code: code, tier }])
  }
  const moveUp = (code: string) => {
    const m = members.find((x) => x.provider_code === code)
    if (!m || m.tier <= 1) return
    // 与上一顺位的整组互换顺位（同组内换次序没有意义：同一顺位是并行的）。
    commit(members.map((x) => (x.tier === m.tier - 1 ? { ...x, tier: m.tier } : x)))
  }
  const moveDown = (code: string) => {
    const m = members.find((x) => x.provider_code === code)
    if (!m || m.tier >= groups.length) return
    commit(members.map((x) => (x.tier === m.tier + 1 ? { ...x, tier: m.tier } : x)))
  }
  const newTier = (code: string) => {
    const m = members.find((x) => x.provider_code === code)
    if (!m) return
    commit([...members.filter((x) => x.provider_code !== code), { provider_code: code, tier: groups.length + 1 }])
  }

  const available = providers.filter((p) => !members.some((m) => m.provider_code === p.code))

  return (
    <div data-testid={`pool-row-${role}`} className="flex flex-col gap-3 px-4 py-3 transition-colors hover:bg-surface-2">
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-sm font-medium text-text">{ROLE_LABEL[role] ?? role}</span>
        <code className="font-mono text-xs text-text-tertiary">{role}</code>
        {saving && <Loader2 className="h-3.5 w-3.5 animate-spin text-text-secondary" aria-label="保存中" />}
        {members.length === 0 && (
          <span className="text-2xs text-text-tertiary">
            {role === ROLE_DEFAULT ? '未配置' : '未配置 · 用缺省池'}
          </span>
        )}
      </div>

      {groups.length > 0 && (
        <div className="flex flex-col gap-2">
          {groups.map((group, i) => (
            <div key={i} className="flex flex-wrap items-center gap-1.5 rounded-md bg-surface-2 px-3 py-2">
              <span className="mr-1 text-2xs text-text-tertiary">顺位 {i + 1}</span>
              {group.map((m) => {
                const p = byCode.get(m.provider_code)
                return (
                  <MemberChip
                    key={m.provider_code}
                    label={p?.display_name || m.provider_code}
                    missing={!p}
                    disabled={p?.enabled === false}
                    noKey={p?.enabled === true && !p.key_present}
                    noTools={p?.enabled === true && !p.supports_tools}
                    onRemove={() => removeMember(m.provider_code)}
                    onMoveUp={i > 0 ? () => moveUp(m.provider_code) : undefined}
                    onMoveDown={i < groups.length - 1 ? () => moveDown(m.provider_code) : undefined}
                    onSendToBack={i < groups.length - 1 ? () => newTier(m.provider_code) : undefined}
                  />
                )
              })}
            </div>
          ))}
        </div>
      )}

      {available.length > 0 && (
        <div className="flex items-center gap-2">
          <Select
            aria-label={`给「${ROLE_LABEL[role] ?? role}」加一名成员`}
            className="w-56"
            value=""
            disabled={saving}
            onChange={(e) => {
              addMember(e.target.value)
              e.target.value = ''
            }}
          >
            <option value="">加成员…</option>
            {available.map((p) => (
              <option key={p.code} value={p.code}>
                {p.display_name}
                {p.enabled ? '' : '（已停用）'}
                {p.key_present ? '' : '（缺密钥）'}
              </option>
            ))}
          </Select>
        </div>
      )}
    </div>
  )
}

// 成员胶囊：名称 + 状态告警 + 四个动作（提前一档 / 放到最后 / 推后一档 / 移除）。
// 上移就是把这一组与上一组互换顺位——顺位是组，不是单个成员的名次。
const CHIP_ACTION =
  'flex h-5 w-5 items-center justify-center rounded text-text-tertiary transition-colors hover:bg-surface-2 hover:text-text'

function MemberChip({
  label,
  missing,
  disabled,
  noKey,
  noTools,
  onRemove,
  onMoveUp,
  onMoveDown,
  onSendToBack,
}: {
  label: string
  missing: boolean
  disabled: boolean
  noKey: boolean
  noTools: boolean
  onRemove: () => void
  onMoveUp?: () => void
  onMoveDown?: () => void
  onSendToBack?: () => void
}) {
  const warn = missing
    ? 'provider 已删除'
    : disabled
      ? '已停用，运行期跳过'
      : noKey
        ? '密钥未就绪，运行期跳过'
        : noTools
          ? '未声明工具调用（智能体需要它）'
          : ''
  return (
    <span
      className="inline-flex items-center gap-1 rounded-full border border-border bg-surface px-2.5 py-1 text-xs text-text"
      title={warn || label}
    >
      {warn && <AlertTriangle className="h-3 w-3 flex-shrink-0 text-status-warning" />}
      <span className="max-w-48 truncate">{label}</span>
      {onMoveUp && (
        <button type="button" onClick={onMoveUp} aria-label={`把 ${label} 提前一档`} title="提前一档" className={CHIP_ACTION}>
          <ArrowUp aria-hidden className="h-3 w-3" />
        </button>
      )}
      {onSendToBack && (
        <button type="button" onClick={onSendToBack} aria-label={`把 ${label} 放到最后一档`} title="放到最后一档" className={CHIP_ACTION}>
          <ArrowDownToLine aria-hidden className="h-3 w-3" />
        </button>
      )}
      {onMoveDown && (
        <button type="button" onClick={onMoveDown} aria-label={`把 ${label} 推后一档`} title="推后一档" className={CHIP_ACTION}>
          <ArrowDown aria-hidden className="h-3 w-3" />
        </button>
      )}
      <button type="button" onClick={onRemove} aria-label={`移除 ${label}`} className="text-text-tertiary hover:text-status-error">
        <X className="h-3 w-3" />
      </button>
    </span>
  )
}
