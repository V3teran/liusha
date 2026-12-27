import { describe, expect, it } from 'vitest'
import { actionLabel, changesText, inlineDetail, targetDisplay, targetLabel } from './auditColumns'

const TASK_ID = '11111111-1111-4111-8111-111111111111'
const BATCH_ID = '22222222-2222-4222-8222-222222222222'

describe('auditColumns 动作与目标的中文', () => {
  it('登记过的动作译成中文', () => {
    expect(actionLabel('task.create')).toBe('创建任务')
    expect(actionLabel('approval_rule.restore')).toBe('恢复内置规则')
  })

  it('没登记的动作原样显示不丢信息', () => {
    expect(actionLabel('future.thing')).toBe('future.thing')
  })

  it('目标类型译成中文，没登记的原样显示', () => {
    expect(targetLabel('approval_rule')).toBe('审批规则')
    expect(targetLabel('mystery')).toBe('mystery')
  })
})

describe('auditColumns 目标列的行内写法', () => {
  it('对一组资源整体做的操作显示「全部」', () => {
    expect(targetDisplay('corpus', 'all')).toBe('全部')
  })

  it('审批规则与通用约束显示永久编号（取详情里的 code）', () => {
    expect(targetDisplay('approval_rule', '9-abc', { code: 'H1' })).toBe('H1')
    expect(targetDisplay('constraint', '9-abc', { code: 'C12' })).toBe('C12')
    // 没记编号的旧事件落回原编号
    expect(targetDisplay('approval_rule', '9-abc', null)).toBe('9-abc')
    // 编号写法不对的不认
    expect(targetDisplay('approval_rule', '9-abc', { code: 'h1' })).toBe('9-abc')
    // 别的目标类型不吃 code
    expect(targetDisplay('task', '9-abc', { code: 'H1' })).toBe('9-abc')
  })

  it('工作空间路径在任务目录下的只显示任务目录下的部分（批次与任务编号都省去）', () => {
    const path = `${BATCH_ID}/${TASK_ID}/out/report.txt`
    expect(targetDisplay('workspace_file', path)).toBe('…/out/report.txt')
    expect(targetDisplay('workspace_dir', `${BATCH_ID}/${TASK_ID}/out/`)).toBe('…/out/')
  })

  it('其余工作空间路径原样显示', () => {
    expect(targetDisplay('workspace_file', 'inbox/a.txt')).toBe('inbox/a.txt')
  })

  it('放不下的路径从结尾保留（省略号占头）', () => {
    const tail = '很长的名字'.repeat(10)
    const shown = targetDisplay('workspace_file', `${BATCH_ID}/${TASK_ID}/out/${tail}`)
    expect(shown.startsWith('…')).toBe(true)
    expect(shown.endsWith('字')).toBe(true)
    expect(shown.length).toBeLessThanOrEqual(26)
  })

  it('别的目标编号原样显示', () => {
    expect(targetDisplay('task', 'task-uuid-1')).toBe('task-uuid-1')
  })
})

describe('auditColumns 行内详情', () => {
  it('「改了哪些字段」写成一句话', () => {
    expect(changesText({ max_iterations: { from: 50, to: 200 }, name: { from: 'a', to: 'b' } })).toBe(
      'max_iterations: 50 → 200; name: a → b',
    )
  })

  it('changesText 的空字符串写 ""', () => {
    expect(changesText({ name: { from: 'a', to: '' } })).toBe('name: a → ""')
  })

  it('人写的文字排在最前，其余键跟在后面', () => {
    // 后端按字母序给键：title 应被排到最前
    const text = inlineDetail({ enabled: true, title: '模板标题', schedule: '每天' })
    const order = ['title', 'enabled', 'schedule'].map((k) => text.indexOf(`"${k}"`))
    expect(order[0]).toBeLessThan(order[1])
    expect(order[1]).toBeLessThan(order[2])
  })

  it('值是 UUID 的项行内去掉，嵌套对象同样处理', () => {
    const text = inlineDetail({ task: TASK_ID, batch: BATCH_ID, reason: '偏离目标', pool: { provider: '33333333-3333-4333-8333-333333333333', name: '主池' } })
    expect(text).not.toContain(TASK_ID)
    expect(text).not.toContain(BATCH_ID)
    expect(text).toContain('偏离目标')
    expect(text).not.toContain('33333333')
    expect(text).toContain('主池')
  })

  it('omit 的键不进行内（目标的永久编号已在目标列）', () => {
    const text = inlineDetail({ code: 'H1', name: '禁rm' }, ['code'])
    expect(text).not.toContain('H1')
    expect(text).toContain('禁rm')
  })

  it('搜索服务的新顺序写成协议序列', () => {
    const text = inlineDetail({
      order: [
        { protocol: 'tavily', endpoint: 'https://x' },
        { protocol: 'serper', endpoint: 'https://y' },
      ],
    })
    expect(text).toContain('tavily → serper')
    expect(text).not.toContain('https://x')
  })

  it('去掉编号后什么都不剩就写 —（空对象）', () => {
    expect(inlineDetail({ action_id: TASK_ID })).toBe('{}')
  })
})
