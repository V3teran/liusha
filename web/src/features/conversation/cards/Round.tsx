import { Brain, Braces, Clock } from 'lucide-react'
import { agentProfile } from '@/lib/agentColor'
import { humanTokens, shortDuration, shortTokens } from '@/lib/format'
import { cn } from '@/lib/utils'
import { CardHeader } from './CardHeader'
import { Markdown } from './Markdown'
import { Fold } from '../Fold'
import type { Expansion } from '../useExpansion'

const chipClass = 'rounded-md bg-surface-2 px-1.5 py-0.5 text-xs tabular-nums text-text-secondary'

/** 一轮走到哪了：live 还在推理（在途或流式），unconcluded 没等到结论就结束了，concluded 已出结论。 */
export type RoundPhase = 'live' | 'unconcluded' | 'concluded'

const PHASE_LABEL: Record<RoundPhase, string> = { live: '推理中', unconcluded: '未产出结论', concluded: '推理' }

/**
 * 一轮的身份行：谁、第几轮、这一轮用了多少。它是卡的骨架里最先读到的部分——先知道这是谁的卡，
 * 再一步一步看它想了什么、为此调了哪些工具，最后得出什么（结论），那些由时间线排在它之后。
 */
export function RoundHeader({
  agentName,
  displayName,
  action,
  round,
  inTokens,
  outTokens,
  latencyMs,
  phase = 'concluded',
  activity,
}: {
  agentName?: string
  displayName?: string
  action?: React.ReactNode
  round?: number
  /** 这一轮在做什么的说法（缺省按它走到哪了：推理 / 推理中 / 未产出结论）；被点名之后的回应轮写「回应」 */
  inTokens?: number
  outTokens?: number
  latencyMs?: number
  /** 这一轮走到哪了：还在推理（在途或流式）、没等到结论就结束了、已出结论 */
  phase?: RoundPhase
  activity?: string
}) {
  return (
    <CardHeader
      agentName={agentName}
      displayName={displayName}
      activity={activity ?? PHASE_LABEL[phase]}
      extras={
        <>
          {!!round && (
            <span
              className={`${chipClass} font-semibold`}
              title="本次指令以来的第几轮，各智能体合在一起数：一轮是一个智能体为一件事（一次规划、一个动作、一条假设……）交出的一份结论，里面一步一步"
            >
              第 {round} 轮
            </span>
          )}
          {!!inTokens && inTokens > 0 && (
            <span className={chipClass} title={`输入 ${humanTokens(inTokens)} Token`}>
              ↑ {shortTokens(inTokens)}
            </span>
          )}
          {!!outTokens && outTokens > 0 && (
            <span className={chipClass} title={`输出 ${humanTokens(outTokens)} Token`}>
              ↓ {shortTokens(outTokens)}
            </span>
          )}
          {!!latencyMs && latencyMs > 0 && (
            <span className={cn(chipClass, 'inline-flex items-center gap-1')} title="耗时">
              <Clock aria-hidden className="h-3 w-3" />
              {shortDuration(latencyMs)}
            </span>
          )}
          {action}
        </>
      }
    />
  )
}

function looksLikeJson(text: string): boolean {
  const t = text.trim()
  return (t.startsWith('{') && t.endsWith('}')) || (t.startsWith('[') && t.endsWith(']'))
}

function prettyJson(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2)
  } catch {
    return text
  }
}

const hasText = (s: unknown): s is string => typeof s === 'string' && s.trim() !== ''

/**
 * 一轮里的一步：模型这一步想了什么——内部思考（折叠）与它写下的正文。它为此调起的工具由时间线
 * 排在它之后；正文比结论轻一档，读的人一眼分得清哪段是过程、哪段是结论。
 */
export function StepThought({
  text,
  thinking,
  foldKey,
  expansion,
}: {
  text: string
  thinking?: string
  /** 这一步在时间线里的标识（它的折叠按它记展开状态） */
  foldKey: string
  expansion: Expansion
}) {
  return (
    <div data-card="step" className="flex flex-col gap-1.5">
      {hasText(thinking) && (
        <Fold icon={Brain} label="内部思考" text={thinking} foldKey={`${foldKey}:thinking`} expansion={expansion} />
      )}
      {text.trim() !== '' && <Markdown content={text} className="text-text-secondary" />}
    </div>
  )
}

/** 一轮的结论：最后一步的内部思考（折叠）与正文。身份行与前面各步由时间线排在它之前。 */
export function RoundConclusion({
  text,
  thinking,
  foldKey,
  expansion,
}: {
  text: string
  /** 后端给的类型可能不对（空对象之类），只认非空字符串 */
  thinking?: unknown
  /** 这条结论在时间线里的标识（它的折叠按它记展开状态） */
  foldKey: string
  expansion: Expansion
}) {
  return (
    <div data-card="reasoning" className="flex flex-col gap-1.5">
      {hasText(thinking) && (
        <Fold icon={Brain} label="内部思考" text={thinking} foldKey={`${foldKey}:thinking`} expansion={expansion} />
      )}
      {looksLikeJson(text) ? (
        <Fold icon={Braces} label="结构化输出" text={prettyJson(text)} foldKey={`${foldKey}:output`} expansion={expansion} />
      ) : text.trim() === '' ? (
        <div className="text-sm text-text-tertiary">（本轮未产出正文，仅有内部思考）</div>
      ) : (
        <Markdown content={text} className="text-text" />
      )}
    </div>
  )
}

/** 正在流式写的正文：与结论同一种字号颜色，末尾一个身份色的光标。 */
export function LiveText({ text, agentName }: { text: string; agentName?: string }) {
  return (
    <div data-card="reasoning" className="text-sm leading-relaxed text-text">
      <Markdown content={text} className="inline" />
      <span
        className="ml-0.5 inline-block h-3.5 w-1.5 animate-pulse rounded-sm align-text-bottom"
        style={{ background: agentProfile(agentName).accent }}
        aria-hidden
      />
    </div>
  )
}
