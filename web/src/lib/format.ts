// 时间与度量格式化：会话卡片时间戳 + 会话总计（token / 耗时）。

const pad = (n: number): string => String(n).padStart(2, '0')

/** 卡片角标：时:分:秒。无效输入返回空串。 */
export function clockTime(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

/**
 * 紧凑日期时间 MM-DD HH:MM：在同名对象之间作区分（如目标相同的任务）。省年份不省日期——
 * 跨天是常态，只显时分会误读；年份由悬停 fullTime 补足。无效输入返回空串。
 */
export function shortDateTime(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

/** 完整日期 YYYY-MM-DD（审计表时刻列首行用，年份不再藏进悬停）。 */
export function dateOnly(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** 悬停 title：完整日期时间 YYYY-MM-DD HH:MM:SS。 */
export function fullTime(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

/** 干活耗时（ms → 人类可读）：>=1h 用 X时Y分；>=1min 用 X分Y秒；否则 X.X秒。 */
export function humanDuration(ms: number): string {
  if (!ms || ms < 0) return '0秒'
  const totalSec = Math.round(ms / 1000)
  if (totalSec < 60) return `${(ms / 1000).toFixed(1)}秒`
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  const s = totalSec % 60
  if (h > 0) return m ? `${h}时${m}分` : `${h}时`
  return s ? `${m}分${s}秒` : `${m}分`
}

/**
 * 任务墙钟耗时的写法（ms → 人类可读），对话顶栏与任务详情共用：秒位恒两位（9秒、1分05秒、2时03分07秒），
 * 不带小数、整分也照样显示秒。逐秒走动时每秒变一次数字而宽度不跳；同一个耗时在两处也是同一个样子。
 */
export function clockDuration(ms: number): string {
  const totalSec = Math.max(0, Math.floor(ms / 1000))
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  const s = totalSec % 60
  if (h > 0) return `${h}时${pad(m)}分${pad(s)}秒`
  if (m > 0) return `${m}分${pad(s)}秒`
  return `${s}秒`
}

/**
 * 一次运行或一次调用的耗时（卡片上的小标签）：850ms、16.4s、2m05s、1h03m。比对话顶栏的墙钟短，
 * 一轮推理与一次工具调用的耗时同一种写法。
 */
export function shortDuration(ms: number): string {
  if (!ms || ms < 0) return '0ms'
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  const totalSec = Math.round(ms / 1000)
  const h = Math.floor(totalSec / 3600)
  const m = Math.floor((totalSec % 3600) / 60)
  if (h > 0) return `${h}h${pad(m)}m`
  return `${m}m${pad(totalSec % 60)}s`
}

/** token 数的紧凑写法（小标签）：850、1.5k、2.3M；精确值放悬停（humanTokens）。 */
export function shortTokens(n: number): string {
  if (!n || n < 0) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

/** 响应体字节数（1024 进制）：0 → "0 B"、1536 → "1.5 KB"、5242880 → "5 MB"。 */
export function humanBytes(n: number): string {
  if (!n || n < 0) return '0 B'
  if (n < 1024) return `${n} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let val = n / 1024
  let i = 0
  while (val >= 1024 && i < units.length - 1) {
    val /= 1024
    i++
  }
  // <10 保留一位小数（1.5 KB），≥10 取整（128 KB）——紧凑且不失精度
  return `${val < 10 ? val.toFixed(1) : Math.round(val)} ${units[i]}`
}

/** token 总数（千分位分隔，精确值——用于 tooltip）。 */
export function humanTokens(n: number): string {
  if (!n || n < 0) return '0'
  return n.toLocaleString('en-US')
}

/** 紧凑数字（chip 展示）：5249357 → "5.25M"、12345 → "12.3K"。 */
export function compactNumber(n: number): string {
  if (!n || n < 0) return '0'
  return new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 2 }).format(n)
}

/**
 * 缓存命中率（百分比数值，保留 1 位由调用方 toFixed）：cached / (in + cached)。
 * 分母含缓存：GLM/Anthropic 口径 in_tokens 不含缓存读（存在 cached > in 的行，
 * cached/in 会算出 >100%）；OpenAI 口径缓存 ⊆ in 时该式只会低估、不会溢出。
 * 审计页统计 chip 与详情抽屉共用本函数，两处口径不再各算各的。
 */
export function cacheRatePct(inTokens: number, cachedTokens: number): number {
  const denom = inTokens + cachedTokens
  if (denom <= 0 || cachedTokens <= 0) return 0
  return (cachedTokens / denom) * 100
}

/** 本地日期键 YYYY-MM-DD（按天分组用，无效输入返回空串）。 */
export function dayKey(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** 相对时间：刚刚 / N分钟前 / N小时前 / 昨天 / YYYY-MM-DD。 */
export function relativeTime(iso: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const diffMs = Date.now() - d.getTime()
  const min = Math.floor(diffMs / 60000)
  if (min < 1) return '刚刚'
  if (min < 60) return `${min}分钟前`
  const hr = Math.floor(min / 60)
  if (hr < 24 && dayKey(iso) === dayKey(new Date().toISOString())) return `${hr}小时前`
  return dayLabel(iso) // 跨天 → 昨天 / 日期
}

/** 按天分隔条标签：今天 / 昨天 / YYYY-MM-DD（绝对日期统一 ISO，不用中文年月日）。 */
export function dayLabel(iso: string): string {
  const key = dayKey(iso)
  if (!key) return ''
  const today = dayKey(new Date().toISOString())
  const yest = dayKey(new Date(Date.now() - 86400000).toISOString())
  if (key === today) return '今天'
  if (key === yest) return '昨天'
  return key // YYYY-MM-DD（dayKey 已是本地 ISO 日期）
}
