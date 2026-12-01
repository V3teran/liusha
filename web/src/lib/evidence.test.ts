import { describe, expect, it } from 'vitest'
import {
  buildFindingEvidenceView,
  buildVerificationEvidenceView,
  hasEvidenceContent,
  tierLabel,
} from './evidence'
import type { Verification } from '@/api/explorationgraph'

// 真库形态的样本（finding 的 evaluation / repro 结构）
const realEvaluation = {
  node_id: 'af96e33e',
  verification_id: '5d01f219',
  verification_tier: 'full_gate',
  judge_reasoning: '验证请求带 cmd=id 返回 uid=33(www-data)，基线无该特征，主张成立',
  duration_ms: 75,
  evidence: {
    url: 'http://t:8080/shell.php?cmd=id',
    method: 'GET',
    assert_passed: true,
    assert_reasons: ['status_code=200 ✓', 'body 含 "uid=33(www-data)" ✓'],
    status_code: 200,
    baseline_status_code: 200,
    response_body_snippet: 'uid=33(www-data) gid=33(www-data)\n',
  },
}
const realRepro = {
  kind: 'http',
  recipe: {
    request: {
      method: 'GET',
      url: 'http://t:8080/shell.php?cmd=id',
      headers: { Cookie: 'session=abc' },
      body: '',
    },
    baseline: { url: 'http://t:8080/shell.php', method: 'GET' },
  },
  assert: { status_code: 200, body_contains: ['uid=33(www-data)'] },
}

describe('buildFindingEvidenceView', () => {
  it('http 配方渲染为可复制 curl（含 header/body），标记为 command', () => {
    const v = buildFindingEvidenceView(realEvaluation, realRepro)
    expect(v.reproKind).toBe('command')
    expect(v.reproText).toContain("curl -X GET 'http://t:8080/shell.php?cmd=id'")
    expect(v.reproText).toContain("-H 'Cookie: session=abc'")
    expect(hasEvidenceContent(v)).toBe(true)
  })

  it('断言明细、验证请求与对照请求齐备', () => {
    const v = buildFindingEvidenceView(realEvaluation, realRepro)
    expect(v.assertReasons).toHaveLength(2)
    expect(v.assertReasons[0]).toContain('status_code=200')
    expect(v.request?.status).toBe(200)
    expect(v.request?.bodySnippet).toContain('uid=33')
    expect(v.baseline?.url).toBe('http://t:8080/shell.php')
  })

  it('评估理由与档位提为第一层', () => {
    const v = buildFindingEvidenceView(realEvaluation, realRepro)
    expect(v.judgeReasoning).toContain('主张成立')
    expect(v.tier).toBe('full_gate')
    expect(tierLabel(v.tier!)).toBe('机器复放 + 终判')
    expect(tierLabel('judge_only')).toBe('仅终判')
  })

  it('steps 配方标记为 steps 并提取步骤与判据', () => {
    const v = buildFindingEvidenceView(undefined, {
      kind: 'steps',
      recipe: { steps: '1. 利用路径穿越读配置\n2. 登录后台取 flag' },
      assert: { description: '流量 GET /admin/flag 中出现 flag{demo} 且非诱饵' },
    })
    expect(v.reproKind).toBe('steps')
    expect(v.reproText).toBe('1. 利用路径穿越读配置\n2. 登录后台取 flag')
    expect(v.assertDescription).toBe('流量 GET /admin/flag 中出现 flag{demo} 且非诱饵')
  })

  it('空输入退化为空视图（区块按需不渲染）', () => {
    const v = buildFindingEvidenceView(undefined, undefined)
    expect(v.reproKind).toBeNull()
    expect(v.reproText).toBeNull()
    expect(v.assertReasons).toHaveLength(0)
    expect(v.request).toBeNull()
    expect(hasEvidenceContent(v)).toBe(false)
  })
})

describe('buildVerificationEvidenceView（探索图验证审计记录）', () => {
  it('从扁平的 verification.evidence 与 verification.repro 提取步骤、判据与评估理由', () => {
    const ver: Verification = {
      id: 'v-1',
      task_id: 't-1',
      node_id: 'obs-1',
      repro: {
        kind: 'steps',
        recipe: { steps: '1. 访问 /download?file=../../app/config.py 拿到口令\n2. 登录后台访问 /admin/flag' },
        assert: { description: '在流量 GET /admin/flag 响应中出现 flag{demo}' },
      },
      outcome: 'confirmed',
      evidence: {
        verification_tier: 'judge_only',
        reasoning: '已核对流量 GET /admin/flag 响应，包含 flag{demo} 且无诱饵特征',
        verdict: 'confirmed',
      },
      duration_ms: 1200,
      created_at: '2026-12-01T00:00:00Z',
    }
    const v = buildVerificationEvidenceView(ver)
    expect(v.reproKind).toBe('steps')
    expect(v.reproText).toContain('/download?file=../../app/config.py')
    expect(v.assertDescription).toContain('flag{demo}')
    expect(v.judgeReasoning).toContain('已核对流量')
    expect(v.tier).toBe('judge_only')
  })

  it('verification.repro 为空对象时兜底读取来源假设的 repro', () => {
    const ver: Verification = {
      id: 'v-2',
      task_id: 't-1',
      node_id: 'obs-2',
      repro: {},
      outcome: 'refuted',
      evidence: { reason: '复现目标不可达' },
      duration_ms: 0,
      created_at: '2026-12-01T00:00:00Z',
    }
    const v = buildVerificationEvidenceView(ver, {
      kind: 'steps',
      recipe: { steps: '1. 请求目标接口' },
      assert: { description: '返回特定特征' },
    })
    expect(v.reproKind).toBe('steps')
    expect(v.reproText).toBe('1. 请求目标接口')
    expect(v.judgeReasoning).toBe('复现目标不可达')
  })
})

describe('复现命令的 shell 安全', () => {
  it('参数含单引号时按 POSIX 规则转义，复制执行不破坏命令', () => {
    const v = buildFindingEvidenceView({}, {
      recipe: {
        request: {
          method: 'POST',
          url: "http://t/q?id=1' OR '1'='1",
          headers: { 'X-A': "it's" },
          body: "name=O'Brien",
        },
      },
    })
    expect(v.reproText).toContain(`'http://t/q?id=1'\\'' OR '\\''1'\\''='\\''1'`)
    expect(v.reproText).toContain(`-H 'X-A: it'\\''s'`)
    expect(v.reproText).toContain(`-d 'name=O'\\''Brien'`)
  })

  it('非法 HTTP 方法不进入命令（防止借 method 字段注入）', () => {
    const v = buildFindingEvidenceView({}, { recipe: { request: { method: 'GET; rm -rf ~', url: 'http://t/' } } })
    expect(v.reproText).not.toContain('rm -rf')
    expect(v.reproText).toContain('curl -X GET')
  })
})
