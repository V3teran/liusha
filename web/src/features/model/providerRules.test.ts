import { describe, expect, it } from 'vitest'
import type { ProviderConfig } from '@/api/types'
import { DEFAULT_CONCURRENCY } from '@/api/types'
import {
  DEFAULT_CONTEXT_WINDOW,
  DEFAULT_MAX_TOKENS,
  REASONING_EFFORT_OPTIONS,
  baseUrlError,
  blankProvider,
  chatEndpointUrl,
  connectionKey,
  defaultAuthScheme,
  normalizeBaseUrl,
  probeTarget,
  probeTargetMissing,
  providerInvalid,
} from './providerRules'

function prov(over: Partial<ProviderConfig> = {}): ProviderConfig {
  return {
    code: 'p1',
    display_name: '主力',
    type: 'openai_chat_completions',
    base_url: 'https://api.example.com',
    default_model: 'm1',
    api_key: 'sk-test',
    key_present: false,
    auth_scheme: 'bearer',
    output_limit_param: 'max_tokens',
    max_tokens: DEFAULT_MAX_TOKENS,
    reasoning_effort: '',
    supports_tools: true,
    supports_vision: false,
    context_window: DEFAULT_CONTEXT_WINDOW,
    concurrency: DEFAULT_CONCURRENCY,
    description: '',
    sort_order: 0,
    enabled: true,
    ...over,
  }
}

describe('normalizeBaseUrl 归一 Base URL', () => {
  it('去首尾空白与末尾斜杠', () => {
    expect(normalizeBaseUrl('openai_chat_completions', '  https://api.example.com/  ')).toBe(
      'https://api.example.com',
    )
  })

  it('去掉误粘的操作路径', () => {
    expect(normalizeBaseUrl('openai_chat_completions', 'https://api.example.com/v1/chat/completions')).toBe(
      'https://api.example.com/v1',
    )
    expect(normalizeBaseUrl('openai_responses', 'https://api.example.com/responses')).toBe(
      'https://api.example.com',
    )
  })

  it('Anthropic 协议再去掉末尾的 /v1', () => {
    expect(normalizeBaseUrl('anthropic_messages', 'https://api.anthropic.com/v1')).toBe(
      'https://api.anthropic.com',
    )
    // 其它协议保留 /v1
    expect(normalizeBaseUrl('openai_chat_completions', 'https://api.example.com/v1')).toBe(
      'https://api.example.com/v1',
    )
  })

  it('查询串保留，无法解析的地址原样返回', () => {
    expect(normalizeBaseUrl('openai_chat_completions', 'https://api.example.com/?api=x')).toBe(
      'https://api.example.com?api=x',
    )
    expect(normalizeBaseUrl('openai_chat_completions', 'not a url')).toBe('not a url')
  })
})

describe('chatEndpointUrl 协议的实际请求地址', () => {
  it('三种协议各拼各的操作路径，末尾斜杠先去掉', () => {
    expect(chatEndpointUrl('openai_chat_completions', 'https://a.com/')).toBe('https://a.com/chat/completions')
    expect(chatEndpointUrl('openai_responses', 'https://a.com')).toBe('https://a.com/responses')
    expect(chatEndpointUrl('anthropic_messages', 'https://a.com')).toBe('https://a.com/v1/messages')
  })
})

describe('baseUrlError 地址校验', () => {
  it('空值不报（必填另有兜底）', () => {
    expect(baseUrlError('')).toBeUndefined()
    expect(baseUrlError('   ')).toBeUndefined()
  })

  it('http 与 https 都合法', () => {
    expect(baseUrlError('http://intra.lan:8580')).toBeUndefined()
    expect(baseUrlError('https://api.example.com')).toBeUndefined()
  })

  it('缺协议或缺主机不合法', () => {
    expect(baseUrlError('api.example.com')).toContain('http://')
    expect(baseUrlError('ftp://x')).toContain('http://')
    expect(baseUrlError('https://')).toContain('http://')
  })
})

describe('providerInvalid 保存前置', () => {
  it('全齐的草稿有效', () => {
    expect(providerInvalid(prov(), false)).toBe(false)
  })

  it('协议、显示名、地址、默认模型缺一不可', () => {
    expect(providerInvalid(prov({ type: '' }), false)).toBe(true)
    expect(providerInvalid(prov({ display_name: '  ' }), false)).toBe(true)
    expect(providerInvalid(prov({ base_url: 'no-host' }), false)).toBe(true)
    expect(providerInvalid(prov({ default_model: '' }), false)).toBe(true)
  })

  it('新建必须带密钥，编辑留空 = 沿用已存密钥', () => {
    const noKey = prov({ api_key: '' })
    expect(providerInvalid(noKey, true)).toBe(true)
    expect(providerInvalid(noKey, false)).toBe(false)
  })

  it('上下文窗口必须是正数（编辑期空串草稿拦在保存前）', () => {
    expect(providerInvalid(prov({ context_window: '' }), false)).toBe(true)
    expect(providerInvalid(prov({ context_window: 0 }), false)).toBe(true)
    expect(providerInvalid(prov({ context_window: -1 }), false)).toBe(true)
  })

  it('没有草稿无效', () => {
    expect(providerInvalid(null, false)).toBe(true)
  })
})

describe('blankProvider 新建空白初值', () => {
  it('协议不预设、能力取保守值、窗口与输出取缺省', () => {
    const b = blankProvider()
    expect(b.type).toBe('')
    expect(b.supports_tools).toBe(true)
    expect(b.supports_vision).toBe(false)
    expect(b.context_window).toBe(DEFAULT_CONTEXT_WINDOW)
    expect(b.max_tokens).toBe(DEFAULT_MAX_TOKENS)
    expect(b.enabled).toBe(true)
    // 新建草稿连保存校验都过不了（逼用户先选协议、填密钥）
    expect(providerInvalid(b, true)).toBe(true)
  })
})

describe('defaultAuthScheme 协议的标准鉴权方式', () => {
  it('Anthropic 用 x-api-key，其余 bearer', () => {
    expect(defaultAuthScheme('anthropic_messages')).toBe('x-api-key')
    expect(defaultAuthScheme('openai_chat_completions')).toBe('bearer')
    expect(defaultAuthScheme('openai_responses')).toBe('bearer')
  })
})

describe('probeTargetMissing 实测前置', () => {
  it('缺协议、缺地址、缺密钥各给出就地原因', () => {
    expect(probeTargetMissing(prov({ type: '' }))).toContain('协议')
    expect(probeTargetMissing(prov({ base_url: 'bad' }))).toContain('Base URL')
    expect(probeTargetMissing(prov({ api_key: '', key_present: false }))).toContain('API Key')
  })

  it('齐了就不拦（api_key 留空但已存密钥也算有）', () => {
    expect(probeTargetMissing(prov({ api_key: '', key_present: true }))).toBeUndefined()
    expect(probeTargetMissing(prov())).toBeUndefined()
  })
})

describe('probeTarget 表单 → 实测目标', () => {
  it('api_key 留空 = 用已存密钥；新草稿不带 code', () => {
    expect(probeTarget(prov({ api_key: '' }))).toEqual({
      code: 'p1',
      type: 'openai_chat_completions',
      base_url: 'https://api.example.com',
      api_key: undefined,
      auth_scheme: 'bearer',
    })
    expect(probeTarget(prov({ code: '' })).code).toBeUndefined()
  })
})

describe('connectionKey 连接标识', () => {
  it('协议、归一地址、code 或密钥任一变了标识就变', () => {
    const base = connectionKey(prov())
    expect(connectionKey(prov({ type: 'openai_responses' }))).not.toBe(base)
    expect(connectionKey(prov({ base_url: 'https://api.example.com/' }))).toBe(base) // 归一后同址不算变
    expect(connectionKey(prov({ base_url: 'https://other.example.com' }))).not.toBe(base)
    expect(connectionKey(prov({ code: 'p2' }))).not.toBe(base)
    expect(connectionKey(prov({ api_key: 'sk-other' }))).not.toBe(base)
  })

  it('鉴权方式不在标识里（连到的还是同一个服务）', () => {
    expect(connectionKey(prov({ auth_scheme: 'x-api-key' }))).toBe(connectionKey(prov()))
  })
})

describe('REASONING_EFFORT_OPTIONS 思考深度档位', () => {
  it('由低到高四档，空串不是一档', () => {
    expect(REASONING_EFFORT_OPTIONS.map((o) => o.value)).toEqual(['low', 'medium', 'high', 'max'])
    expect(REASONING_EFFORT_OPTIONS.every((o) => o.label.length > 0)).toBe(true)
  })
})
