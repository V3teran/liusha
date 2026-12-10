import { useState } from 'react'
import { ArrowDown, ArrowUp, ExternalLink, Pencil, Plus, Trash2 } from 'lucide-react'
import { ApiError, errorText } from '@/api/client'
import type {
  SearchDiagnosis,
  SearchProtocol,
  SearchService,
  SearchServiceDraft,
  SearchTarget,
} from '@/api/searchServices'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { confirmAction } from '@/components/ui/confirm'
import { ErrorState } from '@/components/ui/ErrorState'
import { InlineError } from '@/components/ui/InlineError'
import { LoadingState } from '@/components/ui/LoadingState'
import { Select } from '@/components/ui/Select'
import { Switch } from '@/components/ui/Switch'
import { FIELD_LABEL_CLASS, INPUT_CLASS } from '@/components/ui/control'
import { toast } from '@/components/ui/toast'
import { cn } from '@/lib/utils'
import {
  useCreateSearchService,
  useDeleteSearchService,
  useDiagnoseSearchService,
  useReorderSearchServices,
  useSearchServices,
  useUpdateSearchService,
} from './useSearchServiceQueries'

// 搜索服务（「工具」页检索工具详情里的一张卡）：检索 target 的服务按顺序接入，一次检索从第一个开始，
// 暂时不可用或接入有误就换下一个。列表行与模型页同一套样式：一行一个服务，点「编辑」在行内展开表单。
// 每个服务可测试、启停、调整顺序；保存后下一轮运行即生效。

// 各协议的接入提示（协议清单与缺省地址由后端给出，这里只补一句部署方容易漏的事）。
const PROTOCOL_HINT: Record<string, string> = {
  searxng_search: '实例要开放 JSON 输出：在 settings.yml 的 search.formats 里加上 json。',
  duckduckgo_html_search: '国内直连不上，填代理。',
}

// GitHub 令牌的生成页（细粒度令牌）。
const GITHUB_TOKEN_URL = 'https://github.com/settings/personal-access-tokens/new'

// 没有接入时的说明（按检索对象）。
const EMPTY_HINT: Record<SearchTarget, string> = {
  web: '还没有接入：web_search 不可用。',
  code: '还没有接入：code_search 不可用。点「添加」，填入 GitHub 令牌。',
}

/** 协议的接入方式：页面上的徽章与选择框里的注明。 */
function protocolKind(p: Pick<SearchProtocol, 'key_required' | 'scraped' | 'target'>): string {
  if (p.key_required) return p.target === 'code' ? '需令牌' : '需密钥'
  return p.scraped ? '免密钥' : '自建'
}

export function SearchServices({ target }: { target: SearchTarget }) {
  const { data, isLoading, isError, error, refetch } = useSearchServices()
  const reorder = useReorderSearchServices()
  const remove = useDeleteSearchService()
  const update = useUpdateSearchService()
  const [editing, setEditing] = useState<string | 'new' | null>(null)

  const all = data?.services ?? []
  const services = all.filter((s) => s.target === target)
  const protocols = (data?.protocols ?? []).filter((p) => p.target === target)
  const busy = reorder.isPending || remove.isPending || update.isPending

  // 只调整这一组的先后：别的检索对象的服务留在原位，整体顺序一并交给后端
  const move = (index: number, delta: number) => {
    const to = index + delta
    if (to < 0 || to >= services.length) return
    const group = services.map((s) => s.id)
    ;[group[index], group[to]] = [group[to], group[index]]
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
    // shrink-0：详情面板是纵向弹性布局、内容超出时自己滚动；带 overflow-hidden 的子元素会被压扁
    // （裁掉下半截、面板也滚不到底），卡片要按内容的高度排开
    <section aria-label="搜索服务" className="shrink-0 overflow-hidden rounded-xl border border-border bg-surface">
      <div className="flex items-center justify-between gap-3 border-b border-border px-4 py-3">
        <div className="min-w-0">
          <h3 className="text-sm font-semibold text-text">搜索服务</h3>
          <p className="mt-0.5 text-xs text-text-tertiary">按顺序尝试，前一个不可用时自动换下一个；保存后下一轮运行生效。</p>
        </div>
        {protocols.length > 0 && (
          <Button size="sm" variant="secondary" disabled={editing === 'new'} onClick={() => setEditing('new')}>
            <Plus />
            添加
          </Button>
        )}
      </div>
      {isLoading ? (
        <LoadingState className="py-8" />
      ) : isError ? (
        <ErrorState message={errorText(error, '读取搜索服务失败')} onRetry={() => void refetch()} />
      ) : (
        <ul className="divide-y divide-border">
          {services.length === 0 && editing !== 'new' && (
            <li className="px-4 py-6 text-center text-xs text-text-secondary">{EMPTY_HINT[target]}</li>
          )}
          {services.map((s, i) =>
            editing === s.id ? (
              <li key={s.id}>
                <ServiceEditor protocols={protocols} service={s} onDone={() => setEditing(null)} />
              </li>
            ) : (
              <ServiceRow
                key={s.id}
                service={s}
                index={i}
                last={i === services.length - 1}
                busy={busy}
                onMove={(d) => move(i, d)}
                onToggle={(v) => toggle(s, v)}
                onEdit={() => setEditing(s.id)}
                onDelete={() => void onDelete(s)}
              />
            ),
          )}
          {editing === 'new' && (
            <li>
              <ServiceEditor protocols={protocols} service={null} onDone={() => setEditing(null)} />
            </li>
          )}
        </ul>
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
  const { data } = useSearchServices()
  const spec = data?.protocols.find((p) => p.protocol === s.protocol)
  const onTest = () => {
    setResult(null)
    diagnose.mutate(
      { id: s.id, protocol: s.protocol, endpoint: s.endpoint, proxy: s.proxy },
      { onSuccess: setResult, onError: (e) => toast.error(errorText(e, '测试失败')) },
    )
  }
  return (
    <li aria-label={`搜索服务 ${index + 1}：${s.label}`} className="group px-4 py-3">
      <div className="flex items-start gap-3">
        <span className="mt-0.5 flex h-5 w-5 flex-shrink-0 items-center justify-center rounded-full bg-surface-2 text-2xs tabular-nums text-text-secondary">
          {index + 1}
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-sm font-medium text-text">{s.label}</span>
            {spec && (
              <Badge variant="outline" size="sm">
                {protocolKind(spec)}
              </Badge>
            )}
            {!s.enabled && (
              <Badge variant="outline" size="sm">
                已停用
              </Badge>
            )}
          </div>
          <p className="mt-0.5 truncate font-mono text-xs text-text-tertiary" title={s.endpoint}>
            {s.endpoint}
          </p>
          {(s.key_present || s.proxy) && (
            <p className="mt-1 flex flex-wrap gap-x-3 font-mono text-xs text-text-secondary">
              {s.key_present && <span>{`密钥 ····${s.key_last4}`}</span>}
              {s.proxy && <span>{`代理 ${s.proxy}`}</span>}
            </p>
          )}
        </div>
        <div className="flex flex-shrink-0 items-center gap-0.5">
          <Button size="xs" variant="ghost" disabled={busy || index === 0} onClick={() => onMove(-1)} aria-label="上移">
            <ArrowUp />
          </Button>
          <Button size="xs" variant="ghost" disabled={busy || last} onClick={() => onMove(1)} aria-label="下移">
            <ArrowDown />
          </Button>
          <Button size="xs" variant="ghost" disabled={diagnose.isPending} onClick={onTest} aria-label="测试">
            {diagnose.isPending ? '测试中…' : '测试'}
          </Button>
          <Button size="xs" variant="ghost" disabled={busy} onClick={onEdit} aria-label="编辑">
            <Pencil />
          </Button>
          <Button size="xs" variant="ghost" disabled={busy} onClick={onDelete} aria-label="删除">
            <Trash2 />
          </Button>
          <Switch
            className="ml-1.5"
            checked={s.enabled}
            disabled={busy}
            onCheckedChange={onToggle}
            aria-label={`${s.enabled ? '停用' : '启用'} ${s.label}`}
          />
        </div>
      </div>
      {result && <DiagnosisLine result={result} className="ml-8" />}
    </li>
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
  const isCode = spec?.target === 'code'
  const keyWord = isCode ? '令牌' : '密钥'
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
    <div className="flex flex-col gap-4 bg-surface-2/40 px-4 py-4" aria-label={service ? '编辑搜索服务' : '添加搜索服务'}>
      <div className="grid gap-3 sm:grid-cols-2">
        <label className={cn('flex flex-col gap-1.5', FIELD_LABEL_CLASS)}>
          协议
          <Select value={protocol} onChange={(e) => onProtocol(e.target.value)} aria-label="搜索服务协议" className="w-full">
            {protocols.map((p) => (
              <option key={p.protocol} value={p.protocol}>
                {`${p.label}（${protocolKind(p)}）`}
              </option>
            ))}
          </Select>
        </label>
        <label className={cn('flex flex-col gap-1.5', FIELD_LABEL_CLASS)}>
          服务地址
          <input
            value={endpoint}
            onChange={(e) => setEndpoint(e.target.value)}
            placeholder={spec?.default_endpoint ? '留空 = 官方地址' : '如 http://127.0.0.1:8888/search'}
            title={spec?.default_endpoint || undefined}
            aria-label="搜索服务地址"
            autoComplete="off"
            spellCheck={false}
            className={cn(INPUT_CLASS, 'font-mono')}
          />
        </label>
        <label className={cn('flex flex-col gap-1.5', FIELD_LABEL_CLASS)}>
          代理（可选）
          <input
            value={proxy}
            onChange={(e) => setProxy(e.target.value)}
            placeholder="留空 = 直连"
            title="http、https 或 socks5，如 http://127.0.0.1:7890"
            aria-label="搜索服务代理"
            autoComplete="off"
            spellCheck={false}
            className={cn(INPUT_CLASS, 'font-mono')}
          />
        </label>
        <div className={cn('flex flex-col gap-1.5', FIELD_LABEL_CLASS)}>
          <span className="flex items-center justify-between gap-2">
            <span>
              {keyWord}
              {spec?.key_required ? '' : '（可选）'}
              {clearKey && <span className="ml-2 text-status-warning">保存后清除</span>}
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
          </span>
          {showKeyInput ? (
            <input
              type="password"
              value={key}
              onChange={(e) => setKey(e.target.value)}
              placeholder={`粘贴${keyWord}`}
              aria-label="搜索服务 API Key"
              autoComplete="new-password"
              spellCheck={false}
              className={cn(INPUT_CLASS, 'font-mono')}
            />
          ) : (
            <p className="flex h-9 items-center font-mono text-sm text-text">{`已配置 ····${service!.key_last4}`}</p>
          )}
          {service?.key_present && service.protocol !== protocol && (
            <span className="text-xs text-status-warning">换了协议，原来的{keyWord}不再使用</span>
          )}
        </div>
      </div>
      {isCode && <GitHubTokenGuide />}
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

/** GitHub 令牌怎么生成：三步，只检索公开仓库，不用勾任何权限。 */
function GitHubTokenGuide() {
  return (
    <div className="rounded-lg border border-border bg-surface px-3 py-2.5 text-xs text-text-secondary">
      <p className="mb-1 font-medium text-text">令牌怎么生成</p>
      <ol className="list-decimal space-y-0.5 pl-4">
        <li>
          打开{' '}
          <a className="inline-flex items-center gap-0.5 text-accent underline-offset-2 hover:underline" href={GITHUB_TOKEN_URL} target="_blank" rel="noreferrer">
            GitHub 新建令牌
            <ExternalLink className="h-3 w-3" />
          </a>
          （Settings → Developer settings → Fine-grained tokens）。
        </li>
        <li>Repository access 选「Public repositories」，权限一项都不用勾；有效期按需。</li>
        <li>生成后复制，粘贴到上面的「令牌」，点「测试」确认能用再保存。</li>
      </ol>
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
function DiagnosisLine({ result, className }: { result: SearchDiagnosis; className?: string }) {
  if (result.ok) {
    return (
      <p role="status" className={cn('mt-2 text-xs text-status-success', className)}>
        {`通过 · 取回 ${result.result_count ?? 0} 条 · ${result.duration_ms}ms`}
      </p>
    )
  }
  const kind = FAILURE_LABEL[result.failure ?? 'unavailable']
  return (
    <p role="status" className={cn('mt-2 text-xs text-status-error', className)}>
      {`${kind}：${result.reason ?? ''}`}
    </p>
  )
}
