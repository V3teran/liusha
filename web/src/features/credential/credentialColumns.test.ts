import { describe, expect, it } from 'vitest'
import { credentialRawLine } from './credentialColumns'
import type { CredentialEntry } from '@/api/types'

function entry(type: CredentialEntry['type'], key: string, value: string): CredentialEntry {
  return { type, key, value } as CredentialEntry
}

describe('credentialRawLine 凭证原始行', () => {
  it('headers 型是请求头原文（Cookie: value）', () => {
    expect(credentialRawLine(entry('headers', 'Cookie', 'sid=1'))).toBe('Cookie: sid=1')
  })

  it('query / body 型带位置前缀标注', () => {
    expect(credentialRawLine(entry('query', 'token', 'abc'))).toBe('[query] token: abc')
    expect(credentialRawLine(entry('body', 'user', 'ops'))).toBe('[body] user: ops')
  })
})
