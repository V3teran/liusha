import { describe, expect, it } from 'vitest'
import { ApiError, retryable } from './client'

// 只重试可能一时失败的：网络故障、5xx、超时、限流；其余 4xx 再发一次还是同样的结果
describe('retryable', () => {
  it('按错误类别判定', () => {
    expect(retryable(new TypeError('Failed to fetch'))).toBe(true)
    expect(retryable(new ApiError('GET', 502))).toBe(true)
    expect(retryable(new ApiError('GET', 429))).toBe(true)
    expect(retryable(new ApiError('GET', 408))).toBe(true)
    expect(retryable(new ApiError('GET', 404))).toBe(false)
    expect(retryable(new ApiError('GET', 403))).toBe(false)
    expect(retryable(new ApiError('GET', 400))).toBe(false)
  })
})
