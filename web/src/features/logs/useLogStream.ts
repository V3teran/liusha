import { useEffect, useRef, useState } from 'react'
import { readLogs } from '@/api/logs'
import type { LogCursor, LogEntry, LogFilters } from '@/api/types'
import { errorText } from '@/api/client'

// 日志流取数 hook：冷读尾窗口 + live 时 3s 游标增量轮询，按日志文件分桶累积、
// 上限 MAX_ENTRIES（超出丢最旧）。
//
// 分桶的单位是日志文件而不是组件：同一个组件起多份时各写一个文件，游标也按文件走；按组件
// 聚在一起就只剩一个游标，另一份文件的增量必然漏读。
//
// 不走 React Query：这是「有状态累积」（游标推进、按文件分桶、轮转重取）而非
// 「无状态快照」，塞进 RQ 的缓存模型反而拧巴。页面隐藏时跳过轮询（回前台下轮
// 立即补上），live=false 时完全停拉（静态快照，重开立即补一轮增量）。
export const MAX_ENTRIES = 1000

// 首屏每进程只取最新 300 条：打开即用（Live Tail 工具的通用首屏量级），
// 冷读延迟 ∝ 解析行数，300 条把打开路径压到几十毫秒；增量轮询仍按
// MAX_ENTRIES 给突发余量，已加载的更早日志不因首屏限量丢失语义
// （truncated 提示窗口外还有）。
const INITIAL_LIMIT = 300

const POLL_MS = 3000

export interface LogStream {
  /** 按日志文件分桶的已加载日志（桶内 = 文件序 = 时间序） */
  byFile: Map<string, LogEntry[]>
  /** 本轮累积以来追加进来的条数（筛选变化、整段重取时归零）。新增信号看它，不看条数差：
   *  桶满之后每进一条就丢一条最旧的，条数不变。 */
  appended: number
  /** 冷读只扫到尾窗口/超限丢旧行的文件（「窗口外更早未加载」提示用） */
  truncated: Set<string>
  /** 增量续读时日志文件已轮转（或被截断）的文件：已加载的旧日志换成了新文件开头起的内容，
   *  轮转前文件末尾没来得及读的几行不在这里。保留到刷新或筛选变化，页面据此提示。 */
  rotated: Set<string>
  error: string | null
  /** 仅冷读进行中（增量轮询静默，避免 3s 一次的 loading 闪跳） */
  loading: boolean
  /** 整段重取（错误重试/手动刷新）：清游标与累积回到冷读 */
  refresh: () => void
}

export function useLogStream(filters: LogFilters, live: boolean): LogStream {
  const [byFile, setByFile] = useState<Map<string, LogEntry[]>>(() => new Map())
  const [appended, setAppended] = useState(0)
  const [truncated, setTruncated] = useState<Set<string>>(() => new Set())
  const [rotated, setRotated] = useState<Set<string>>(() => new Set())
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [tick, setTick] = useState(0)

  const cursorsRef = useRef<Record<string, LogCursor> | null>(null)
  const previous = useRef({ filters, live, tick })

  // 筛选变化：清空累积回到冷读（filters 身份随 URL params 稳定，只在提交时变化）
  useEffect(() => {
    cursorsRef.current = null
    setByFile(new Map())
    setAppended(0)
    setTruncated(new Set())
    setRotated(new Set())
    setError(null)
    setLoading(true)
  }, [filters])

  useEffect(() => {
    // 仅切换到暂停时保留快照；首次进入、切换筛选和手动刷新仍各读一次。
    const prev = previous.current
    previous.current = { filters, live, tick }
    if (!live && prev.live && prev.filters === filters && prev.tick === tick) {
      setLoading(false)
      return
    }
    if (!cursorsRef.current) setLoading(true)
    let cancelled = false

    const poll = async () => {
      try {
        // 冷读（游标空）用首屏限量；增量轮询给满额余量抗突发
        const prevCursors = cursorsRef.current
        const limit = prevCursors ? MAX_ENTRIES : INITIAL_LIMIT
        const res = await readLogs(filters, prevCursors, limit)
        if (cancelled) return
        cursorsRef.current = res.cursors
        // 空增量也要推进游标，但不重建桶、触发整表排序；轮转后的空文件仍需清桶。
        if (res.entries.length || res.reset.length) {
          setByFile((prev) => mergeEntries(prev, res.reset, res.entries))
          setAppended((n) => n + res.entries.length)
        }
        setTruncated((prev) => prev.size === res.truncated.length && res.truncated.every((file) => prev.has(file))
          ? prev : new Set(res.truncated))
        // 只有带着游标续读时的 reset 才是「读到一半文件换了」；冷读本来就从头取
        const rotatedNow = prevCursors ? res.reset.filter((name) => name in prevCursors) : []
        if (rotatedNow.length > 0) setRotated((prev) => new Set([...prev, ...rotatedNow]))
        setError(null)
      } catch (err) {
        if (!cancelled) {
          setError(errorText(err, '加载失败'))
        }
      } finally {
        if (!cancelled) setLoading(false)
      }
    }

    // 串行轮询：上一次请求落定后才调度下一次。固定间隔 setInterval 在请求慢于周期时会
    // 让两个请求携带同一游标并发，返回后重复追加日志、乱序响应还会让游标倒退。
    // 首拍无条件拉取（冷读）；后续页面隐藏时跳过本拍、保持调度。
    let timer: ReturnType<typeof setTimeout> | undefined
    const loop = async (first: boolean) => {
      if (first || !document.hidden) await poll()
      if (!cancelled && live) timer = setTimeout(() => void loop(false), POLL_MS)
    }
    void loop(true)
    return () => {
      cancelled = true
      if (timer !== undefined) clearTimeout(timer)
    }
  }, [filters, live, tick])

  const refresh = () => {
    cursorsRef.current = null
    setByFile(new Map())
    setAppended(0)
    setTruncated(new Set())
    setRotated(new Set())
    setLoading(true)
    setTick((t) => t + 1)
  }

  return { byFile, appended, truncated, rotated, error, loading, refresh }
}

// mergeEntries 把一批增量并入按日志文件分桶的累积（纯函数：不改 prev 及其数组——React 可能对同一
// prev 重放更新函数，原地 push 会把同一批日志追加两次）。reset 中的文件先整段丢弃（日志轮转后
// 从新文件开头重取，偏移从头编，与旧文件的条目混在一起会撞 key）；每桶超 MAX_ENTRIES 丢最旧。
function mergeEntries(
  prev: ReadonlyMap<string, LogEntry[]>,
  reset: readonly string[],
  entries: readonly LogEntry[],
): Map<string, LogEntry[]> {
  const next = new Map(prev)
  for (const name of reset) next.delete(name)
  const incoming = new Map<string, LogEntry[]>()
  for (const e of entries) {
    const bucket = incoming.get(e.file) // 本函数新建的局部数组，可就地追加
    if (bucket) bucket.push(e)
    else incoming.set(e.file, [e])
  }
  for (const [file, added] of incoming) {
    const merged = [...(next.get(file) ?? []), ...added]
    next.set(file, merged.length > MAX_ENTRIES ? merged.slice(merged.length - MAX_ENTRIES) : merged)
  }
  return next
}
