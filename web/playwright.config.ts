import { defineConfig } from '@playwright/test'

// 端到端：走系统 Chrome（channel: chrome，不下载 Playwright 内核）。global-setup 起
// cmd/fakemodel 与 liusha serve（测试库 + 队列），数据库与队列的供给见 e2e/README。
// 数据库与队列由 CI services 或本地 make dev-up 提供（见 e2e/global-setup.ts 顶注）。
export default defineConfig({
  testDir: './e2e',
  globalSetup: './e2e/global-setup.ts',
  timeout: 120_000,
  use: {
    baseURL: process.env.E2E_BASE_URL ?? 'http://127.0.0.1:8680',
    channel: 'chrome',
    headless: true,
    screenshot: 'only-on-failure',
  },
  expect: { timeout: 15_000 },
  // 每次全量重跑：测试各自经 API 造数据，不依赖执行顺序
  fullyParallel: false,
  workers: 1,
})
