# 控制台端到端测试

用系统 Chrome、真实控制台和后端、回环假模型，验证登录、模型改名后的会话选项、页面健康和一条任务的时间线。测试会写入数据并替换模型池，**只用独立测试栈，不要连开发库或生产环境**。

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

夜间工作流运行 Chrome 子集。全路由、深浅主题、视口矩阵、键盘和弹层交互仍需单独验证。
