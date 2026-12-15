// LLM 调用时延分档：把延迟/TTFT 判成 good/warn/bad 三档，供审计表配色。
//
// 分档原则：
//   - 总时长优先按**吞吐**判（输出快就不算慢，长输出本该耗时久）；输出太少时吞吐没有统计意义，
//     退化为按纯耗时判。
//   - TTFT 按纯耗时判（首 token 与输出量无关）。
import type { ModelCallSummary } from '@/api/types'

export type TimingLevel = 'good' | 'warn' | 'bad'

/** 吞吐分档（输出 token/秒）：>=30 好，>=15 一般，更低差。 */
export function throughputLevel(tokensPerSecond: number): TimingLevel {
  if (tokensPerSecond >= 30) return 'good'
  if (tokensPerSecond >= 15) return 'warn'
  return 'bad'
}

/** 纯耗时分档（秒）：<5s 好，<10s 一般，更久差。 */
export function durationLevel(seconds: number): TimingLevel {
  if (seconds < 5) return 'good'
  if (seconds < 10) return 'warn'
  return 'bad'
}

/** 输出 token 少于此值时吞吐无统计意义，改按纯耗时判档。 */
const MIN_TOKENS_FOR_THROUGHPUT = 100

/**
 * 总时长分档：输出足够多时按吞吐判（长输出耗时久是正常的），否则按纯耗时判。
 */
export function latencyLevel(latencyMs: number, outTokens: number): TimingLevel {
  const seconds = latencyMs / 1000
  if (outTokens < MIN_TOKENS_FOR_THROUGHPUT || seconds <= 0) return durationLevel(seconds)
  return throughputLevel(outTokens / seconds)
}

/**
 * 输出速率文案（Token/秒）；无法计算时返回空串。失败的调用由调用方不展示速率（分母不是一次完整的
 * 生成）。不拿看门狗配置推断超时：被看门狗打断的调用一律以失败落库（带错误正文），没有错误的
 * 行就是成功返回了结果；拿此刻的配置去比历史耗时，配置调低之后成功的调用会被判成超时。
 */
export function throughputLabel(v: Pick<ModelCallSummary, 'latency_ms' | 'out_tokens'>): string {
  if (v.latency_ms <= 0 || v.out_tokens <= 0) return ''
  return `${(v.out_tokens / (v.latency_ms / 1000)).toFixed(1)} Token/秒`
}
