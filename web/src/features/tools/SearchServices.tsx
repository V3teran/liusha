import { useState } from 'react'
import { ArrowDown, ArrowUp, Plus } from 'lucide-react'
import { ApiError, errorText } from '@/api/client'
import type {
  SearchDiagnosis,
  SearchProtocol,
  SearchService,
  SearchServiceDraft,
  SearchTarget,
} from '@/api/searchServices'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { ErrorState } from '@/components/ui/ErrorState'
import { InlineError } from '@/components/ui/InlineError'
import { LoadingState } from '@/components/ui/LoadingState'
import { Select } from '@/components/ui/Select'
import { Switch } from '@/components/ui/Switch'
import { toast } from '@/components/ui/toast'
import {
  useCreateSearchService,
  useDeleteSearchService,
  useDiagnoseSearchService,
  useReorderSearchServices,
  useSearchServices,
  useUpdateSearchService,
} from './useSearchServiceQueries'

const INPUT_CLS =
  'w-full rounded-md border border-border bg-surface-2 px-3 py-2 font-mono text-sm text-text placeholder:text-text-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent'

// 各协议的接入提示（协议清单与缺省地址由后端给出，这里只补一句部署方容易漏的事）。
const PROTOCOL_HINT: Record<string, string> = {
  searxng_search: '实例要开放 JSON 输出：在 settings.yml 的 search.formats 里加上 json。',
  duckduckgo_html_search: '国内直连不上，填代理。',
  github_code_search: '令牌在 GitHub 的 Settings → Developer settings → Personal access tokens 生成，不需要勾选任何权限。',
}

// 没有接入时的说明（按检索对象）。
const EMPTY_HINT: Record<SearchTarget, string> = {
  web: '还没有接入：web_search 不可用。',
  code: '还没有接入：code_search 不可用。添加「GitHub 代码」并填写令牌。',
}

/** 协议在选择框里的写法：不要密钥的注明。 */
function protocolOption(p: SearchProtocol): string {
  if (p.key_required) return p.label
  return p.scraped ? `${p.label}（不要密钥）` : `${p.label}（自建）`
}

// 搜索服务（「工具」页检索工具详情里）：检索 target 的服务按顺序接入，一次检索从第一个开始，暂时
// 不可用或接入有误就换下一个。每个服务可测试、启停、调整顺序；保存后下一轮运行即生效。
export function SearchServices({ target }: { target: SearchTarget }) {
  const { data, isLoading, isError, error, refetch } = useSearchServices()
  const reorder = useReorderSearchServices()
  const remove = useDeleteSearchService()
  const update = useUpdateSearchService()
  const [editing, setEditing] = useState<string | 'new' | null>(null)

  const all = data?.services ?? []
  const services = all.filter((s) => s.target === target)
  const protocols = (data?.protocols ?? []).filter((p) => p.target === target)

  // 只调整这一组的先后：别的检索对象的服务留在原位，整体顺序一并交给后端
  const move = (index: number, delta: number) => {
    const target = index + delta
    if (target < 0 || target >= services.length) return
    const group = services.map((s) => s.id)
    ;[group[index], group[target]] = [group[target], group[index]]
    const mine = new Set(group)
    let next = 0
    const ids = all.map((s) => (mine.has(s.id) ? group[next++] : s.id))
    reorder.mutate(ids, {
      onError: (e) =>
        toast.error(e instanceof ApiError && e.status === 409 ? '列表已在别处变化，已刷新，请重新调整' : errorText(e, '调整顺序失败')),
    })
  }

  const toggle = (s: SearchService, enabled: boolean) => {
    update.mutate(
      { id: s.id, draft: { protocol: s.protocol, endpoint: s.endpoint, proxy: s.proxy, enabled } },
      { onError: (e) => toast.error(errorText(e, enabled ? '启用失败' : '停用失败')) },
    )
  }

  const onDelete = async (s: SearchService) => {
    const ok = await confirmAction({
      title: `删除搜索服务「${s.label}」？`,
      message: '密钥一并删除。',
      confirmLabel: '确认删除',
      danger: true,
    })
    if (!ok) return
    remove.mutate(s.id, { onError: (e) => toast.error(errorText(e, '删除失败')) })
  }

  return (
    <section aria-label="搜索服务">
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <p className="text-xs font-medium text-text-secondary">搜索服务</p>
        {editing !== 'new' && protocols.length > 0 && (
          <Button size="xs" variant="ghost" onClick={() => setEditing('new')}>
            <Plus />
            添加
          </Button>
        )}
      </div>
      <p className="mb-2 text-xs text-text-tertiary">按顺序尝试，前一个不可用时自动换下一个。保存后下一轮运行生效。</p>
      {isLoading ? (
        <LoadingState className="py-6" />
      ) : isError ? (
        <ErrorState message={errorText(error, '读取搜索服务失败')} onRetry={() => void refetch()} />
      ) : (
        <div className="flex flex-col gap-2">
          {services.length === 0 && editing !== 'new' && (
            <p className="rounded-md border border-dashed border-border px-3 py-3 text-xs text-text-secondary">{EMPTY_HINT[target]}</p>
          )}
          {services.map((s, i) =>
            editing === s.id ? (
              <ServiceEditor key={s.id} protocols={protocols} service={s} onDone={() => setEditing(null)} />
            ) : (
              <ServiceRow
                key={s.id}
                service={s}
                index={i}
                last={i === services.length - 1}
                busy={reorder.isPending || remove.isPending || update.isPending}
                onMove={(d) => move(i, d)}
                onToggle={(v) => toggle(s, v)}
                onEdit={() => setEditing(s.id)}
                onDelete={() => void onDelete(s)}
              />
            ),
          )}
          {editing === 'new' && <ServiceEditor protocols={protocols} service={null} onDone={() => setEditing(null)} />}
        </div>
      )}
    </section>
  )
}

function ServiceRow({
  service: s,
  index,
  last,
  busy,
  onMove,
  onToggle,
  onEdit,
  onDelete,
}: {
  service: SearchService
  index: number
  last: boolean
  busy: boolean
  onMove: (delta: number) => void
  onToggle: (enabled: boolean) => void
  onEdit: () => void
  onDelete: () => void
}) {
  const diagnose = useDiagnoseSearchService()
  const [result, setResult] = useState<SearchDiagnosis | null>(null)
  const onTest = () => {
    setResult(null)
    diagnose.mutate(
      { id: s.id, protocol: s.protocol, endpoint: s.endpoint, proxy: s.proxy },
      { onSuccess: setResult, onError: (e) => toast.error(errorText(e, '测试失败')) },
    )
  }
  return (
    <div
      aria-label={`搜索服务 ${index + 1}：${s.label}`}
      className={'rounded-md border border-border px-3 py-2 ' + (s.enabled ? '' : 'opacity-60')}
    >
      <div className="flex items-center gap-2">
        <span className="w-5 flex-shrink-0 text-xs tabular-nums text-text-tertiary">{index + 1}</span>
        <div className="min-w-0 flex-1">
          <p className="text-sm font-medium text-text">{s.label}</p>
          <p className="truncate font-mono text-xs text-text-secondary" title={s.endpoint}>
            {s.endpoint}
          </p>
          <p className="text-xs text-text-tertiary">
            {s.key_present ? `密钥 ····${s.key_last4}` : '未设密钥'}
            {s.proxy && <span className="ml-2 font-mono">{`代理 ${s.proxy}`}</span>}
          </p>
        </div>
        <Switch
          checked={s.enabled}
          disabled={busy}
          onCheckedChange={onToggle}
          aria-label={`${s.enabled ? '停用' : '启用'} ${s.label}`}
        />
      </div>
      <div className="mt-2 flex flex-wrap items-center justify-end gap-1">
        <Button size="xs" variant="ghost" disabled={busy || index === 0} onClick={() => onMove(-1)} aria-label="上移">
          <ArrowUp />
        </Button>
        <Button size="xs" variant="ghost" disabled={busy || last} onClick={() => onMove(1)} aria-label="下移">
          <ArrowDown />
        </Button>
        <Button size="xs" variant="ghost" disabled={diagnose.isPending} onClick={onTest}>
          {diagnose.isPending ? '测试中…' : '测试'}
        </Button>
        <Button size="xs" variant="ghost" disabled={busy} onClick={onEdit}>
          编辑
        </Button>
        <Button size="xs" variant="ghost" disabled={busy} onClick={onDelete}>
          删除
        </Button>
      </div>
      {result && <DiagnosisLine result={result} />}
    </div>
  )
}

function ServiceEditor({
  protocols,
  service,
  onDone,
}: {
  protocols: SearchProtocol[]
  service: SearchService | null
  onDone: () => void
}) {
  const create = useCreateSearchService()
  const update = useUpdateSearchService()
  const diagnose = useDiagnoseSearchService()
  const [protocol, setProtocol] = useState(service?.protocol ?? protocols[0]?.protocol ?? '')
  const [endpoint, setEndpoint] = useState(service?.endpoint ?? '')
  const [proxy, setProxy] = useState(service?.proxy ?? '')
  const [key, setKey] = useState('')
  const [rotating, setRotating] = useState(!service?.key_present)
  const [clearKey, setClearKey] = useState(false)
  const [actionError, setActionError] = useState('')
  const [result, setResult] = useState<SearchDiagnosis | null>(null)

  const spec = protocols.find((p) => p.protocol === protocol)
  const busy = create.isPending || update.isPending || diagnose.isPending
  // 已存的密钥属于原来那家服务：换了协议就不再沿用（后端同样不会把它带去新的服务）
  const storedKeyUsable = !!service?.key_present && service.protocol === protocol && !clearKey
  const showKeyInput = rotating || !storedKeyUsable
  // 换了协议，原来协议的缺省地址不再适用：地址框回到新协议的缺省（空 = 用缺省）
  const onProtocol = (next: string) => {
    if (spec && endpoint === spec.default_endpoint) setEndpoint('')
    setProtocol(next)
    setResult(null)
  }

  const draft = (): SearchServiceDraft => ({
    protocol,
    endpoint: endpoint.trim(),
    proxy: proxy.trim(),
    api_key: showKeyInput && key.trim() ? key.trim() : undefined,
    clear_api_key: clearKey || undefined,
    enabled: service?.enabled ?? true,
  })

  const onSave = () => {
    setActionError('')
    const done = {
      onSuccess: () => {
        toast.success(service ? '搜索服务已保存' : '搜索服务已添加')
        onDone()
      },
      onError: (e: unknown) => setActionError(errorText(e, '保存失败')),
    }
    if (service) update.mutate({ id: service.id, draft: draft() }, done)
    else create.mutate(draft(), done)
  }

  const onTest = () => {
    setActionError('')
    setResult(null)
    diagnose.mutate(
      { ...draft(), id: service?.id },
      { onSuccess: setResult, onError: (e) => setActionError(errorText(e, '测试失败')) },
    )
  }

  return (
    <div className="flex flex-col gap-3 rounded-md border border-accent/40 px-3 py-3" aria-label={service ? '编辑搜索服务' : '添加搜索服务'}>
      <label className="flex flex-col gap-1.5 text-sm">
        <span className="text-text-secondary">协议</span>
        <Select value={protocol} onChange={(e) => onProtocol(e.target.value)} aria-label="搜索服务协议" className="w-full">
          {protocols.map((p) => (
            <option key={p.protocol} value={p.protocol}>
              {protocolOption(p)}
            </option>
          ))}
        </Select>
      </label>
      <label className="flex flex-col gap-1.5 text-sm">
        <span className="text-text-secondary">服务地址</span>
        <input
          value={endpoint}
          onChange={(e) => setEndpoint(e.target.value)}
          placeholder={spec?.default_endpoint ? `${spec.default_endpoint}（留空 = 官方地址）` : '自建实例的搜索地址，如 http://127.0.0.1:8888/search'}
          aria-label="搜索服务地址"
          autoComplete="off"
          spellCheck={false}
          className={INPUT_CLS}
        />
      </label>
      <label className="flex flex-col gap-1.5 text-sm">
        <span className="text-text-secondary">代理（可选）</span>
        <input
          value={proxy}
          onChange={(e) => setProxy(e.target.value)}
          placeholder="如 http://127.0.0.1:7890、socks5://127.0.0.1:1080；留空 = 直连"
          aria-label="搜索服务代理"
          autoComplete="off"
          spellCheck={false}
          className={INPUT_CLS}
        />
      </label>
      <div className="flex flex-col gap-1.5 text-sm">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-text-secondary">
            {spec?.target === 'code' ? '令牌' : '密钥'}
            {spec?.key_required ? '' : '（可选）'}
            {storedKeyUsable && !rotating && (
              <span className="ml-3 font-mono text-xs text-text">{`已配置 ····${service!.key_last4}`}</span>
            )}
            {clearKey && <span className="ml-3 text-xs text-status-warning">保存后清除</span>}
            {service?.key_present && service.protocol !== protocol && (
              <span className="ml-3 text-xs text-status-warning">换了协议，原来的密钥不再使用</span>
            )}
          </span>
          {storedKeyUsable && !rotating && (
            <span className="flex gap-1">
              <Button size="xs" variant="ghost" onClick={() => setRotating(true)}>
                更换
              </Button>
              {!spec?.key_required && (
                <Button size="xs" variant="ghost" onClick={() => setClearKey(true)}>
                  清除
                </Button>
              )}
            </span>
          )}
        </div>
        {showKeyInput && (
          <input
            type="password"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            placeholder={spec?.target === 'code' ? '粘贴令牌' : '粘贴 API Key'}
            aria-label="搜索服务 API Key"
            autoComplete="new-password"
            spellCheck={false}
            className={INPUT_CLS}
          />
        )}
      </div>
      {PROTOCOL_HINT[protocol] && <p className="text-xs text-text-tertiary">{PROTOCOL_HINT[protocol]}</p>}
      {result && <DiagnosisLine result={result} />}
      {actionError && <InlineError>{actionError}</InlineError>}
      <div className="flex justify-end gap-2">
        <Button size="sm" variant="ghost" disabled={busy} onClick={onTest}>
          {diagnose.isPending ? '测试中…' : '测试'}
        </Button>
        <Button size="sm" variant="ghost" disabled={busy} onClick={onDone}>
          取消
        </Button>
        <Button size="sm" disabled={busy || !protocol} onClick={onSave}>
          {create.isPending || update.isPending ? '保存中…' : '保存'}
        </Button>
      </div>
    </div>
  )
}

// 测试失败的性质说法。
const FAILURE_LABEL: Record<NonNullable<SearchDiagnosis['failure']>, string> = {
  unavailable: '暂时不可用',
  misconfigured: '接入有误',
  query_refused: '查询没被接受',
}

// 测试结果：成功给条数与耗时，失败说明性质与原因。
function DiagnosisLine({ result }: { result: SearchDiagnosis }) {
  if (result.ok) {
    return (
      <p role="status" className="mt-2 text-xs text-status-success">
        {`通过 · 取回 ${result.result_count ?? 0} 条 · ${result.duration_ms}ms`}
      </p>
    )
  }
  const kind = FAILURE_LABEL[result.failure ?? 'unavailable']
  return (
    <p role="status" className="mt-2 text-xs text-status-error">
      {`${kind}：${result.reason ?? ''}`}
    </p>
  )
}
