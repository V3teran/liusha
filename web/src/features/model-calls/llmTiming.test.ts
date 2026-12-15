import { describe, it, expect } from 'vitest'
import {
  durationLevel,
  latencyLevel,
  throughputLabel,
  throughputLevel,
} from './llmTiming'

describe('throughputLevel', () => {
  it('按输出速率分三档', () => {
    expect(throughputLevel(45)).toBe('good')
    expect(throughputLevel(30)).toBe('good') // 边界含等号
    expect(throughputLevel(20)).toBe('warn')
    expect(throughputLevel(15)).toBe('warn')
    expect(throughputLevel(14.9)).toBe('bad')
  })
})

describe('durationLevel', () => {
  it('按纯耗时秒数分三档', () => {
    expect(durationLevel(1)).toBe('good')
    expect(durationLevel(4.9)).toBe('good')
    expect(durationLevel(5)).toBe('warn') // 边界不含
    expect(durationLevel(9.9)).toBe('warn')
    expect(durationLevel(10)).toBe('bad')
  })
})

describe('latencyLevel', () => {
  // 长输出耗时久是正常的，不该判成慢——这是"按吞吐而非纯耗时"的意义所在。
  it('输出足够多时按吞吐判，长输出不误判为慢', () => {
    // 20 秒输出 1000 token = 50 t/s，虽然耗时 20s（纯耗时会判 bad）但吞吐很好
    expect(latencyLevel(20_000, 1000)).toBe('good')
    // 20 秒只输出 200 token = 10 t/s，吞吐差
    expect(latencyLevel(20_000, 200)).toBe('bad')
  })

  it('输出太少时吞吐无意义，退化为按纯耗时判', () => {
    // 3 秒 / 10 token：按吞吐是 3.3 t/s（bad），但输出太少不该这么判 → 按耗时 3s = good
    expect(latencyLevel(3_000, 10)).toBe('good')
    // 12 秒 / 10 token：耗时确实久
    expect(latencyLevel(12_000, 10)).toBe('bad')
  })

  it('零耗时退化为纯耗时判，不做除零', () => {
    expect(latencyLevel(0, 500)).toBe('good')
  })
})


describe('throughputLabel', () => {
  it('正常调用给出 Token/秒', () => {
    expect(throughputLabel({ latency_ms: 2_000, out_tokens: 100 })).toBe('50.0 Token/秒')
  })

  it('无输出或无耗时不给速率', () => {
    expect(throughputLabel({ latency_ms: 2_000, out_tokens: 0 })).toBe('')
    expect(throughputLabel({ latency_ms: 0, out_tokens: 100 })).toBe('')
  })

  // 耗时长的成功调用照样给速率：速率是这次调用自己的事实，与此刻的看门狗配置无关
  it('长耗时的成功调用照样给速率', () => {
    expect(throughputLabel({ latency_ms: 300_000, out_tokens: 6_000 })).toBe('20.0 Token/秒')
  })
})
