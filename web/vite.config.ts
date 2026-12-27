// 用 vitest/config 的 defineConfig，使其识别 `test` 字段（vitest 4 不再通过
// `/// <reference types="vitest" />` 增强 vite 的 defineConfig）。
import path from 'node:path'
import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'

// dev：/api/* 与 SSE 代理到 Go API，浏览器视角同源 → cookie 走 SameSite=Lax、无需 CORS。
// 缺省 :8580 与配置模板 api.listen_addr 一致（:8080 易被 Burp Suite 占）。
// api 换端口时启动传 VITE_API_TARGET=http://localhost:PORT pnpm dev 覆盖。
const apiTarget = process.env.VITE_API_TARGET ?? 'http://localhost:8580'

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
    },
  },
  server: {
    proxy: {
      '/api': {
        target: apiTarget,
        changeOrigin: true,
        // 后端路由统一挂在 /api 组下，转发保留 /api 前缀原样透传
      },
    },
  },
  test: {
    // 端到端（e2e/*.spec.ts）归 Playwright，不进 vitest 的收集范围。
    exclude: ['**/node_modules/**', '**/e2e/**'],
    environment: 'jsdom',
    environmentOptions: {
      jsdom: {
        // 显式 http(s) origin 才能启用 Web Storage（jsdom 默认 about:blank 下 localStorage 不可用）。
        url: 'http://localhost/',
      },
    },
    globals: true,
    // 文件级串行：重组件（ProvidersView/ConversationDetail 等）并行抢 CPU 时
    // 会随机超时假失败——全量绿/红必须可信，用确定性换时长。
    fileParallelism: false,
    setupFiles: ['./src/test-setup.ts'],
    coverage: {
      // vitest 4：设置 include 后默认即统计全部匹配文件（`all` 字段已移除，语义由 include 隐式接管）。
      // v8 provider 的缺省 reporters 不含 json-summary，前端覆盖率棘轮（webratchet）读不到。
      reporter: ['text', 'html', 'json-summary'],
      include: ['src/**/*.{ts,tsx}'],
      exclude: [
        'src/**/*.test.{ts,tsx}',
        'src/main.tsx',
        'src/router.tsx',
        'src/test-setup.ts',
        'src/components/ui/**',
      ],
    },
  },
})
