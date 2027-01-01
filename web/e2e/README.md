# 控制台端到端测试

用系统 Chrome、真实控制台和后端、回环假模型。测试会写入数据并替换模型池，**只用可丢弃的独立测试栈，不要连开发库或生产环境**。各用例共用测试栈，保持单 worker、串行运行；模型配置用例要求初始缺省池为空、没有已存检索密钥，成员说明用例要求没有自定义。

- `core.spec.ts` 和 `completed.ts`：登录退出、逐页巡检、会话选择与审计、模型调用详情、知识与 Markdown、约束、日志、时间线、历史、公告冲突、工作区编辑与下载。
- `conversations`、`content`、`settings`：分页与失败重试、跟进提问和附件、自建内容、系统设置恢复、移动导航与主题持久化。
- `records`、`services`、`boundaries`：模板与规则、配置读回、回环服务诊断、非法输入和离线恢复。未实际等待定时模板触发。拒绝路径只证明输入错误时的行为，不等同成功写入。
- `details` 用合成记录验证详情交互，不算数据库验证。其余用例在模拟错误后回到真实接口验证重试。`fixtures.ts` 在 worker 执行时读取本轮会话，单个用例使用独立的浏览器上下文。

## 准备

- 使用仓库锁定的前端依赖，安装系统 Chrome。首次构建在仓库根执行 `make web-install`，再执行 `make build`。
- 使用隔离的 PostgreSQL（含 pgvector）和 Redis。通过环境提供 `LIUSHA_POSTGRES_URL`、`LIUSHA_REDIS_URL`、`LIUSHA_SANDBOX_TOKEN`、`LIUSHA_LLM_ENCRYPTION_KEY` 和 `LIUSHA_ADMIN_INITIAL_PASSWORD`。不要把密钥写进 `config.yaml` 或提交到仓库。
- 默认测试配置只在回环地址监听。确认所用端口空闲，避免复用其他进程。首启由 API 创建管理员，测试直接登录，不调用建号接口。

## 运行

在 `web/` 目录中执行：

```bash
pnpm exec playwright test --list
LIUSHA_E2E_BIN=../liusha pnpm exec playwright test
```

`--list` 只收集用例，不需要预存的登录会话。实际运行时，全局装配把登录信息传给本轮测试进程，测试结束后停止它启动的服务。测试目录 `.playwright/` 和报告不入库。

- `LIUSHA_E2E_BIN` 指定待测程序。设置后测试会启动程序和假模型。`LIUSHA_E2E_CONFIG` 默认 `e2e/config.yaml`；`LIUSHA_E2E_ENV_FILE` 只用于显式指定隔离测试环境文件，不自动读取开发环境的 `.env`。相对路径按启动测试的目录解析。
- 连接已启动的独立测试栈时，不设 `LIUSHA_E2E_BIN`，设置 `LIUSHA_E2E_BASE_URL`（默认 `http://127.0.0.1:8680`），并确保回环假模型可用。已有账号可通过 `LIUSHA_E2E_LOGIN_USER` 和 `LIUSHA_E2E_LOGIN_PASSWORD` 指定。登录密码需提供给测试进程，不能仅写在后端读取的环境文件里。
- `LIUSHA_E2E_REPO_ROOT` 与 `LIUSHA_E2E_SERVE_CWD` 分别指定构建假模型和启动程序的工作目录，通常不需要改。

夜间工作流运行 Chrome 用例。`layout.spec.ts` 按主导航、另一会话来源、登录页和 404 检查两种主题与八种视口（含短横屏）的标题、整页溢出和筛选栏键盘可达性。它不替代弹层交互检查，也不代表每个视口都执行了无障碍扫描。改密会吊销全部会话，不在共用测试栈运行，只用单独新建、用完即销毁的测试库验证。
