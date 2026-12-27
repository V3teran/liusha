import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { CardHeader } from './CardHeader'

describe('CardHeader 智能体卡的身份行', () => {
  it('谁在做什么：成员名带身份色（displayName 优先），activity 弱化在名字之后', () => {
    render(<CardHeader agentName="executor" displayName="执行者" activity="第 3 轮" />)
    expect(screen.getByText('执行者')).toBeInTheDocument()
    expect(screen.getByText('第 3 轮')).toBeInTheDocument()
  })

  it('名单没给显示名时落回身份档案的叫法', () => {
    render(<CardHeader agentName="planner" activity="规划一次" />)
    expect(screen.getByText('规划')).toBeInTheDocument()
  })

  it('extras（元信息小标签、模型芯片）跟在身份行后面', () => {
    render(<CardHeader agentName="assistant" activity="回答" extras={<span data-testid="chip">GLM 5.3 Flash</span>} />)
    expect(screen.getByTestId('chip')).toBeInTheDocument()
  })

  it('不认识的成员没有身份名，只显示 activity（自定义 agent 走 fallback）', () => {
    render(<CardHeader agentName="who-knows" activity="工作中" />)
    expect(screen.queryByText(/执行|规划|评估|监察/)).not.toBeInTheDocument()
    expect(screen.getByText('工作中')).toBeInTheDocument()
  })
})
