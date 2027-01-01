import { test as base } from '@playwright/test'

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
