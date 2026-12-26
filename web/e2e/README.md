# 端到端（Playwright）

走系统 Chrome（`channel: 'chrome'`，不下载 Playwright 内核）。用例是「真实后端 + 真实 UI +
假模型」：`global-setup.ts` 起 `cmd/fakemodel` 与 `liusha serve`（连测试库），完成首装引导并
按角色配好模型池，再跑用例——与 `internal/systest` 同一套装配口径，只是驱动换成了浏览器。

## 前置

1. 依赖：`pnpm add -D @playwright/test @axe-core/playwright`（本目录首次运行前）。
2. 数据库与队列：本地 `make dev-up` 后导出宿主侧连接串（`scripts/dev/env.sh` 拼好）；
   CI 由 services 起 postgres。
3. 二进制：`make build` 后设 `E2E_LIUSHA_BIN=../liusha`。未设时用例连已运行的
   `E2E_BASE_URL` 栈（反复调试单个用例用）。

## 运行

```bash
export E2E_LIUSHA_BIN=../liusha E2E_PG_URL='postgres://…'
npx playwright test            # 全部用例
npx playwright test core.spec.ts -g '登录'   # 单条
```

CI 只跑 Chrome 子集（登录巡检、每页健康、下发到时间线）；视口 × 主题 × 浏览器的完整矩阵
与弹层逐个验证留给发版前的手动巡检（手册「测试」节）。

## 已知边界

- 本目录不进任何 tsconfig 编译范围（`pnpm build` 不查它），vitest 也排除它——
  两套运行器互不干扰。
- e2e 的 config.yaml（serve 用）首次提交前需要人工过目：数据库连的是测试库，
  密钥全部走 `.env`，端口固定 8680（与开发栈错开）。
