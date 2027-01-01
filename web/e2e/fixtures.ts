import { AxeBuilder } from '@axe-core/playwright'
import { test as base, type Page } from '@playwright/test'

export { expect } from '@playwright/test'

type Session = { base: string; user: string; password: string; cookie: string }

// 一个 worker 可连续执行多份 spec。只在开始执行时取一次，收集用例不依赖登录状态。
export const test = base.extend<{ anonymous: boolean }, { session: Session }>({
  session: [async ({}, use) => {
    const value = process.env.LIUSHA_E2E_SESSION
    delete process.env.LIUSHA_E2E_SESSION
    if (!value) throw new Error('端到端测试未取得本轮登录会话')
    await use(JSON.parse(value))
  }, { scope: 'worker' }],
  anonymous: [false, { option: true }],
  page: async ({ page, anonymous, session }, use) => {
    if (!anonymous) {
      await page.context().addCookies([{
        name: 'liusha_session', value: session.cookie.replace(/^liusha_session=/, ''), url: session.base,
      }])
    }
    await use(page)
  },
})

const SETTLE_TIMEOUT_MS = 10_000
const SETTLE_INTERVAL_MS = 100
const SETTLE_QUIET_POLLS = 3
const WATCH_INTERVAL_MS = 50
const MAX_A11Y_ATTEMPTS = 3
const WATCH_KEY = '__liushaE2eWatch'

type Transients = { running: string[]; loading: number }

type ProbeArgs = {
  mode: 'settle' | 'watch-start' | 'watch-stop'
  key: string
  interval: number
  timeout: number
  quietPolls: number
}

/**
 * 在页面里执行的三件事：等落定、在分析期间看着过渡态、读出并撤掉这个观察。
 * 过渡态的判定写在函数内部——evaluate 只序列化传进去的这一个函数，闭包里的其它函数带不进页面。
 */
async function probe({ mode, key, interval, timeout, quietPolls }: ProbeArgs): Promise<Transients | null | boolean> {
  // 此刻页面上的过渡态：在跑的有限时长动画与过渡（无限时长的转圈、脉冲不算）、还在淡入的加载态。
  const transients = (): Transients => {
    const running = document
      .getAnimations()
      .filter((a) => a.playState === 'running' && Number.isFinite(a.effect?.getComputedTiming().endTime ?? Infinity))
      .map((a) => {
        const target = a.effect instanceof KeyframeEffect ? a.effect.target : null
        const name = a instanceof CSSTransition ? a.transitionProperty : a instanceof CSSAnimation ? a.animationName : '动画'
        return `${name}${target instanceof Element ? ` @ ${target.tagName.toLowerCase()}` : ''}`
      })
    return { running, loading: document.querySelectorAll('.loading-reveal').length }
  }
  const store = window as unknown as Record<string, { seen: boolean; timer: number } | undefined>

  if (mode === 'watch-start') {
    const state = { seen: false, timer: 0 }
    store[key] = state
    state.timer = window.setInterval(() => {
      const now = transients()
      if (now.running.length > 0 || now.loading > 0) state.seen = true
    }, interval)
    return null
  }
  if (mode === 'watch-stop') {
    const state = store[key]
    delete store[key]
    if (!state) return false
    window.clearInterval(state.timer)
    return state.seen
  }

  const deadline = performance.now() + timeout
  let quiet = 0
  for (;;) {
    await new Promise<void>((resolve) => { setTimeout(resolve, interval) })
    const now = transients()
    quiet = now.running.length === 0 && now.loading === 0 ? quiet + 1 : 0
    if (quiet >= quietPolls) return null
    if (performance.now() >= deadline) return now
  }
}

const describeTransients = (now: Transients) =>
  [now.running.join('、'), now.loading > 0 ? `加载态 ${now.loading} 处` : ''].filter(Boolean).join('；')

const probePage = (page: Page, args: ProbeArgs) => page.evaluate(probe, args)

/**
 * 等页面落定：没有在跑的有限时长动画与过渡，也没有还在淡入的加载态。
 *
 * 文字淡入途中不透明度不到 1，axe 会按此刻的颜色算对比度：把加载态的「加载中…」停在淡入一半时扫到，
 * 它算出 2.27:1 并报一处 color-contrast（前景 #a8a8a8、背景 #fafafa）——这一条可确定性复现。main 上
 * 12-31 那次夜间失败是同一规则、同样一处；那次作业没留截图，具体是哪个元素无从核对，但页面刚加载完
 * 就扫、扫没扫到这一百多毫秒随机器快慢而变，时序上与它吻合。入场动画（滑入、缩放）同理。
 *
 * 无障碍检查针对的是落定后的页面，所以先等落定再扫，所有有限时长的过渡一并等；一直不落定的页面直接
 * 报错并说明卡在哪，不带着过渡态去扫。
 */
export async function settle(page: Page): Promise<void> {
  const pending = (await probePage(page, {
    mode: 'settle', key: WATCH_KEY, interval: SETTLE_INTERVAL_MS, timeout: SETTLE_TIMEOUT_MS, quietPolls: SETTLE_QUIET_POLLS,
  })) as Transients | null
  if (pending) {
    throw new Error(`${page.url()} 在 ${SETTLE_TIMEOUT_MS / 1000} 秒内没有落定：${describeTransients(pending)}`)
  }
}

// 分析期间在页面里看着过渡态：出现过加载态、或有有限时长的动画在跑，就记一笔。
const watchStart = (page: Page) =>
  probePage(page, { mode: 'watch-start', key: WATCH_KEY, interval: WATCH_INTERVAL_MS, timeout: 0, quietPolls: 0 })

const watchStop = async (page: Page) =>
  (await probePage(page, { mode: 'watch-stop', key: WATCH_KEY, interval: 0, timeout: 0, quietPolls: 0 })) as boolean

/**
 * 页面落定后跑 WCAG 2 A/AA，返回能直接写进断言消息的违规描述（规则、元素、前后景色与对比度）。
 *
 * 分析途中又冒出过渡态（慢机器上后到的面板）时结果不作数：等它落定后重扫，最多三次。
 */
export async function a11yViolations(page: Page): Promise<string[]> {
  await settle(page)
  for (let attempt = 1; ; attempt++) {
    await watchStart(page)
    const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa']).analyze()
    const unsettled = await watchStop(page)
    if (!unsettled) {
      return violations.flatMap((v) =>
        v.nodes.map((node) => {
          const data = node.any.find((check) => check.data && 'contrastRatio' in check.data)?.data as
            | { fgColor?: string; bgColor?: string; contrastRatio?: number }
            | undefined
          const ratio = data?.contrastRatio === undefined ? '' : `（前景 ${data.fgColor}、背景 ${data.bgColor}，对比度 ${data.contrastRatio}:1）`
          return `${v.id}(${v.impact ?? '未知'})：${node.target.map(String).join(' ')}${ratio} —— ${node.html}`
        }),
      )
    }
    if (attempt === MAX_A11Y_ATTEMPTS) {
      throw new Error(`${page.url()}：落定后分析期间又出现过渡态，连续 ${attempt} 次，得不到稳定的无障碍结果`)
    }
    await settle(page)
  }
}
