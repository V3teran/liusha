import { describe, expect, it } from 'vitest'
import { modelCallStatus } from './modelCallStatus'

describe('modelCallStatus', () => {
  it('error_message 存在 → critical/失败', () => {
    const s = modelCallStatus({ latency_ms: 100, error_message: '连接超时', error_kind: '', finish_reason: '' })
    expect(s).toEqual({ level: 'critical', label: '失败', detail: '连接超时' })
  })

  // 调用方主动取消不是故障：标「已取消」（warn），不标失败
  it('error_kind=canceled → warn/已取消', () => {
    const s = modelCallStatus({ latency_ms: 100, error_message: 'stream abandoned: context canceled', error_kind: 'canceled', finish_reason: '' })
    expect(s?.level).toBe('warn')
    expect(s?.label).toBe('已取消')
  })

  // 看门狗超时的调用在后端一律以失败落库（带错误正文）：没有错误的行就是成功返回了结果。
  // 曾拿「当前」看门狗配置与历史耗时比，配置调低之后，成功拿到结果的历史调用被标成「超时、未获得响应」。
  it('没有错误的行不按耗时推断超时，无论耗时多长', () => {
    const row = { latency_ms: 300_000, error_message: '', error_kind: '', finish_reason: 'stop' }
    expect(modelCallStatus(row)).toBeNull()
  })

  it('finish_reason=length → warn/截断', () => {
    const s = modelCallStatus({ latency_ms: 100, error_message: '', error_kind: '', finish_reason: 'length' })
    expect(s).toEqual({ level: 'warn', label: '截断', detail: '输出达到 max_tokens 上限，内容可能不完整' })
  })

  it('finish_reason=content_filter → warn/内容过滤', () => {
    const s = modelCallStatus({ latency_ms: 100, error_message: '', error_kind: '', finish_reason: 'content_filter' })
    expect(s?.label).toBe('内容过滤')
  })

  it('正常完成（stop）→ null，不渲染徽章', () => {
    expect(modelCallStatus({ latency_ms: 100, error_message: '', error_kind: '', finish_reason: 'stop' })).toBeNull()
  })

  it('finish_reason 为空（非流式常见）且无错误 → null', () => {
    expect(modelCallStatus({ latency_ms: 100, error_message: '', error_kind: '', finish_reason: '' })).toBeNull()
  })
})
