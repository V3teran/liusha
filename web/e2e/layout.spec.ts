import type { Page } from '@playwright/test'
import { NAV_GROUPS } from '../src/layout/navigation'
import { expect, test } from './fixtures'

const sizes = [
  [320, 568], [375, 812], [390, 844], [568, 320],
  [768, 1024], [1024, 768], [1440, 920], [1920, 1080],
] as const

async function checkLayout(page: Page, theme: 'light' | 'dark') {
  for (const [width, height] of sizes) {
    await test.step(`${width} × ${height}`, async () => {
      await page.setViewportSize({ width, height })
      // 视口改变后，导航和筛选栏会根据断点和 ResizeObserver 重新布局。
      const measure = () => page.evaluate(() => {
        const root = document.documentElement
        const heading = document.querySelector('h1')
        const bars = [...document.querySelectorAll<HTMLElement>('[role="search"]')]
        return {
          width: innerWidth,
          theme: root.classList.contains('dark') ? 'dark' : 'light',
          overflow: root.scrollWidth > root.clientWidth + 1,
          headingFits: !!heading && heading.clientWidth > 0 && heading.scrollWidth <= heading.clientWidth + 1,
          keyboard: bars.every((bar) => bar.scrollHeight <= bar.clientHeight || bar.tabIndex === 0),
        }
      })
      await expect.poll(measure).toEqual({ width, theme, overflow: false, headingFits: true, keyboard: true })
    })
  }
}

for (const theme of ['light', 'dark'] as const) {
  test.describe(`登录页布局 · ${theme}`, () => {
    test.use({ anonymous: true, colorScheme: theme })
    test('表单与标题适应横竖屏', async ({ page }) => {
      await page.goto('/login')
      await expect(page.getByLabel('用户名')).toBeVisible()
      await page.evaluate(async () => { await document.fonts.ready })
      await checkLayout(page, theme)
    })
  })

  test(`导航布局 · ${theme}：全部入口的短屏、手机、平板与桌面`, async ({ page }) => {
    const routes = [
      ...NAV_GROUPS.flatMap((group) => group.items),
      { to: '/conversations/proxy', label: '工作群' },
      { to: '/missing-ui-route', label: '页面不存在' },
    ]
    await page.emulateMedia({ colorScheme: theme })
    const errors: string[] = []
    page.on('pageerror', (err) => errors.push(err.message))
    for (const { to, label } of routes) {
      await test.step(to, async () => {
        await page.goto(to)
        await expect(page.getByRole('heading', { level: 1, name: label, exact: true })).toBeVisible()
        await page.evaluate(async () => { await document.fonts.ready })
        await checkLayout(page, theme)
      })
    }
    expect(errors).toEqual([])
  })
}
