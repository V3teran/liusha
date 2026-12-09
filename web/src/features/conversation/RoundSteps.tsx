import type { ReactNode } from 'react'
import type { Message } from '@/api/types'
import { StepThought } from './cards/ReasoningCard'
import { StepTools } from './StepTools'
import { groupSteps } from './threadRows'
import type { Expansion } from './useExpansion'

interface RoundStepsProps {
  /** 这一轮的过程事件：每一步的思考与它调起的工具（调用与结果） */
  process: Message[]
  expansion: Expansion
  /** 执行中的调用：已发 tool_call 未见配对 tool_result（任务活跃时才有） */
  runningSeqs?: Set<number>
  pairs?: { matched: Map<number, Message>; matchedResultSeqs: Set<number> }
  /** 任务已终态：悬挂 call（有 call 无 result）按「已中断」呈现而非脉冲点 */
  ended?: boolean
  /** 这一轮的结论（终稿）：排在最后一步之后；还没出终稿的轮没有 */
  conclusion?: ReactNode
}

/**
 * 一轮的正文，一步一步往下：每一步先是它想了什么（内部思考折叠、正文较轻），再是它为此调起的
 * 工具（折叠成一行组头）；结论是最后一步，排在末尾。
 *
 * 间距只由这里给（里面的组件不带外边距）：一步之内（思考、正文、工具）6px，读得出是一回事；步与步
 * 之间、最后一步与结论之间 12px，读得出这是下一步；与上方的身份行 10px，不贴着它。
 */
export function RoundSteps({ process, expansion, runningSeqs, pairs, ended, conclusion }: RoundStepsProps) {
  const steps = groupSteps(process)
  return (
    <div className="mt-2.5 flex flex-col gap-3">
      {steps.map((s) => (
        <div key={s.key} data-step className="flex flex-col gap-1.5">
          {s.thought && (
            <StepThought
              text={s.thought.content}
              thinking={s.thought.metadata?.thinking}
              foldKey={s.key}
              expansion={expansion}
            />
          )}
          {s.tools.length > 0 && (
            <StepTools
              tools={s.tools}
              foldKey={s.key}
              expansion={expansion}
              runningSeqs={runningSeqs}
              pairs={pairs}
              ended={ended}
            />
          )}
        </div>
      ))}
      {conclusion}
    </div>
  )
}
