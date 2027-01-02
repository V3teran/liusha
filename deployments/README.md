# 部署

liusha 是一个程序，组件是它的子命令：`api`（控制台与 API）、`proxy`（MITM 代理入口）、
`runner`（任务执行）、`sandbox`（工具执行沙盒）、`migrate`（数据库迁移与出厂内容同步），`serve` 在同一
进程运行全部组件。三种部署方式只是组件的摆放不同：

| | 二进制 | 单镜像 | 多镜像 |
|---|---|---|---|
| 组件 | `liusha serve` 一个进程 | 一个容器内 `liusha serve` | api / proxy / runner / sandbox 各一个容器 |
| PostgreSQL / Redis | 自备 | 镜像内置（pg18） | 独立容器（pg17） |
| 渗透工具 | 本机安装（Linux / macOS / Windows） | 沙盒镜像（本地构建） | 沙盒镜像（本地构建） |
| 对外入口 | :8580 | :8580（映射到宿主自定） | nginx :50080 |
| 数据库迁移与出厂内容同步 | `serve` 启动时 | `serve` 启动时 | 一次性的 `migrate` 服务 |

发布产物只有 Releases 中的二进制压缩包与 `ghcr.io/v3teran/liusha` 镜像；沙盒镜像与单镜像由
部署方本地构建。测评用的精简档（见「精简档单镜像（测评用）」）同样只本地构建、不发布。

## 配置文件与 .env

每种部署方式都由两份文件驱动，三种方式用的是同一份模板：

- **`config.yaml`**（仓库里是 `internal/config/config.yaml`，发布压缩包与镜像里各附一份）：程序不内置
  配置。主程序要求配置项与版本匹配，缺键或有未知键都拒绝启动；独立运行的 `sandbox` 只校验自己使用的
  配置。升级时对照新版模板检查新增、改名和删除的键。文件只写字面值，密钥项留空。
- **`.env`**（由 `.env.example` 复制填写）：密钥，以及容器部署需要的几个变量。

| | `config.yaml` | `.env` | 数据目录 |
|---|---|---|---|
| 二进制 | 程序所在目录 | 程序所在目录，`-env-file .env` 读入 | `config.yaml` 的 `data_dir`（`~/data/liusha`） |
| 单镜像 | 宿主 `~/data/liusha/config.yaml` → 容器 `/data/config.yaml` | 仓库根，`docker run --env-file .env` | 容器 `/data`（宿主 `~/data/liusha/single`） |
| 多镜像 | 宿主 `${LIUSHA_DATA_DIR}/config.yaml` → 容器 `/data/config.yaml` | 仓库根，`docker compose` 自动读取 | `LIUSHA_DATA_DIR`（`~/data/liusha`），容器内同一路径 |

编辑后重启生效。另行指定配置文件用 `-config <文件>` 或环境变量 `LIUSHA_CONFIG`（容器镜像就是用它
指向 `/data/config.yaml`）。

环境变量一律以 `LIUSHA_` 开头，分两种：

- **名字对上配置键的，覆盖 `config.yaml` 里的值**：键 `a.b_c` 对应 `LIUSHA_A_B_C`（如
  `runner.concurrency` → `LIUSHA_RUNNER_CONCURRENCY`），值为空串时不覆盖。`LIUSHA_CONFIG` 指定配置文件
  本身的位置。
- **其余是部署变量**，给容器与 Docker Compose 用，liusha 不读：`LIUSHA_POSTGRES_PASSWORD`、
  `LIUSHA_REDIS_PASSWORD`（自带数据库的密码，liusha 的连接串由容器按它们拼出）、宿主端口、镜像。
  部署变量不与任何配置键同名。

统一的前缀让 liusha 的变量不与其它软件常用的名字（`REDIS_URL`、`LOG_LEVEL`、`DATA_DIR`……）相撞，
沙盒也只需「去掉全部 `LIUSHA_` 变量」一条规则，就保证 liusha 的密钥不进入命令环境。

`.env` 里的密钥：

| 变量 | 配置键 | 用途 | 需要它的组件 |
|---|---|---|---|
| `LIUSHA_SANDBOX_TOKEN` | `sandbox.token` | 沙盒与 runner / api 的共享密钥 | sandbox、runner、api |
| `LIUSHA_LLM_ENCRYPTION_KEY` | `llm.encryption_key` | 加密数据库里保存的 LLM 密钥（32 字节 hex），生成后不要更改 | api、runner |
| `LIUSHA_ADMIN_INITIAL_PASSWORD` | `admin.initial_password` | 首次启动创建 admin 的密码 | api |
| `LIUSHA_POSTGRES_URL` | `postgres.url` | 二进制：数据库连接串（容器部署由容器拼出） | 除 sandbox 外全部 |
| `LIUSHA_REDIS_URL` | `redis.url` | 二进制：Redis 连接串 `redis://[用户名]:密码@主机:端口/库号`，TLS 用 `rediss://` | api、proxy、runner |

密钥与密码用 `openssl rand -hex` 生成：只含十六进制字符，放进连接串无需转义。LLM provider 与
检索模型的密钥都在控制台「模型」页维护，网页与代码检索的搜索服务在「工具」页（`web_search`、
`code_search`）接入，密钥都加密保存在数据库（检索模型不配则知识库只做字面检索；没有接入搜索服务时
对应的检索工具不可用）。

**数据目录**（`data_dir`）是持久数据的根：`workspace/`（任务工作区，沙盒读写）、`staging/`（附件
暂存，任务建立之前上传的文件在这里，建好时搬进任务所属沙盒）、`logs/`（日志）、`certs/`（代理的根
证书与私钥）都在其下。单镜像与多镜像的数据库数据也放在同一目录（`pg/`、`postgres/`、`redis/`）。

## 代理

浏览器把 HTTP 代理指到 proxy，访问目标站的流量会被捕获，分批交给智能体分析。控制台「代理流量」页
（或对话页的「代理捕获」）右上角的「代理接入」给出接入所需的一切：代理是否在运行、最近是否收到请求、
代理地址、根证书下载与各系统的安装步骤。

- **代理地址**（`proxy.public_addr`）：客户端设置代理时填的地址。只写 `:端口` 时主机即控制台所在的
  主机。留空时由 `proxy.listen_addr` 推出，二进制部署不用配置；单镜像与多镜像缺省为
  `:${LIUSHA_PROXY_HOST_PORT}`（宿主上映射出的端口）。控制台与代理不在同一主机（如控制台放在另一台
  反向代理后）时，在 `.env` 写完整地址 `LIUSHA_PROXY_PUBLIC_ADDR=主机:端口`。
- **根证书**：proxy 首次启动时在 `<data_dir>/certs` 生成，永久有效，每个浏览器或设备安装并信任一次
  即可。不信任它，浏览器会拦下所有 HTTPS 站点。证书私钥只在 proxy 本机，控制台只提供证书本身。
- **谁能连代理**：代理不做客户端鉴权，能连上代理端口的任何机器都能经它访问任意地址，经过的流量也会
  被捕获、交给智能体分析。代理端口只开放给做测试的那几台机器：二进制部署把 `proxy.listen_addr` 设为
  只有它们能到达的地址；容器部署用宿主防火墙限制 `LIUSHA_PROXY_HOST_PORT` 的来源。不要把它暴露到
  公网或不可信的网络。

## 沙盒

runner 的工具命令、发往目标的请求与任务文件都经沙盒服务执行（沙盒池 `sandboxes` +
`sandbox.token`）。沙盒按任务分目录（`<工作区>/<批次>/<任务>/`），任务的一次运行结束时结束它遗留
的进程、浏览器会话与隧道。

- **沙盒池**：`config.yaml` 的 `sandboxes` 是「名字 → 访问地址」。任务建立时挑进行中任务最少的
  一台钉上，此后命令、浏览器、发往目标的流量与任务文件都只在那一台上面；那台不在了任务不迁移，
  以「沙盒不在沙盒池配置里」明确失败（进程、浏览器登录态、文件都在它上面，换一台等于从头再来）。
  池里的名字都列在 `config.yaml` 里，每台的地址可用 `LIUSHA_SANDBOXES_<名字大写下划线>` 覆盖
  （环境变量只覆盖已列出的名字，不新增）。升级前建立的任务钉在 `main` 上：
  只有一台沙盒时请保留 `main` 这个名字。
- **任务文件**：文件页、附件落位经沙盒的文件接口读写任务所属的那一台（api 不再直接碰任何沙盒
  的盘，多镜像部署不必再把工作区目录同时挂进 api）；任务建立之前上传的附件暂存在 api 的
  `staging/`（`data_dir` 下），任务建好时整批搬进它所属沙盒的 inbox。某台沙盒连不上时文件树
  照常给出其余各台的，页面点名缺的是哪台。
- **工具**：工具页标出沙盒未安装的工具，智能体的工具名单里「已允许 · 未安装」的工具运行时
  不可用，装上后自动生效。工具页按池的公共能力显示（一项工具要每台都装了才算可用，任务可能落在
  任何一台上）；一个任务实际能用哪些工具，按它自己那台沙盒的安装情况定——所以可以只在一部分
  沙盒上装某些工具。二进制部署时工具就是本机安装的那些。
- **浏览器**：`browser_drive` 需要装了 browser-use 0.13.x（1.0 起接口不兼容）的 Python
  （`sandbox.browser_python`，沙盒镜像里已配好）。不可用时工具页会说明缺什么。
- **出口**：`http_request` 与评估者的机器复现发往目标的请求也从任务所属的沙盒出去（沙盒打通到
  目标的 TCP 隧道），不从 runner 的机器直连。于是一个任务的全部流量来源一致，也只有沙盒需要能
  到达目标——runner 所在机器的出网规则不必为测试目标开口子。沙盒连不上目标时任务看到的是
  「沙盒连不上目标」，与「沙盒本身不可用」分开报。
- **回连**：反弹 shell / 代理 / payload 托管只绑对外监听段中的端口：二进制取 `config.yaml` 的
  `sandbox.listener_ports`；单镜像与多镜像要按它发布同号端口，在 `.env` 里写定
  `LIUSHA_SANDBOX_LISTENER_PORTS`（同一个配置键，覆盖 `config.yaml`）。
  `sandbox.callback_host`（`config.yaml`）是目标用来回连的地址；容器里探测不到宿主地址，容器部署
  需要回连时必须填写，并放行该端口段。
- **协议版本**：运行器与沙盒的协议版本（`sandbox.ProtocolVersion`）必须一致。多镜像部署升级时，
  按版本说明判断是否需要重建沙盒。协议不一致时，任务会以「需重建沙盒镜像」结束。
- **访问权限**：沙盒执行智能体编写的命令。启动命令前会清除继承的 `LIUSHA_` 变量，再注入任务所需的变量。
  这不限制命令读写文件或访问网络的权限。二进制使用运行账户的权限；单镜像中命令可以访问平台数据目录；
  多镜像的沙盒容器挂载任务工作区、日志和只读配置，不挂载数据库目录。不要对外暴露沙盒服务端口或令牌。

## 二进制

Release 提供 Linux、macOS（tar.gz）与 Windows（zip）的 amd64 / arm64 程序，三者功能一致。
压缩包里程序、`config.yaml` 与 `.env.example` 在同一目录：

```text
liusha            程序（Windows 为 liusha.exe）
config.yaml       配置，按需修改
.env.example      环境变量模板（三种部署方式共用），复制为 .env 填写
```

```bash
cp .env.example .env && chmod 600 .env
# 编辑 .env：填写密钥；取消注释并填写 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
./liusha serve -env-file .env
```

- 自备 PostgreSQL 17 或更高版本和 Redis。PostgreSQL 需提供 `vector`（pgvector）、`pg_trgm` 和
  `pgcrypto` 扩展。`serve` 启动时自动迁移数据库，迁移账号需有相应的扩展创建权限。
- `liusha` 读自己所在目录的 `config.yaml`（与工作目录无关，以服务方式运行也一样）。`.env` 只在
  `-env-file` 显式给出时读入（已设置的环境变量优先）；systemd 也可用 `EnvironmentFile=` 加载同一文件。
  模板里单镜像 / 多镜像的项默认是注释掉的，二进制不用取消注释。
- 密钥用 `openssl rand -hex 32` 生成；Windows 上没有 openssl 时用 PowerShell：
  `$b = New-Object byte[] 32; [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($b); -join ($b | % { $_.ToString('x2') })`。
  `LIUSHA_LLM_ENCRYPTION_KEY` 生成后不要更改，否则已保存的 LLM 密钥无法解密。
- `.env` 含密钥，只对运行账户开放：POSIX 上 `chmod 600 .env`；Windows 上
  `icacls .env /inheritance:r /grant:r "<运行账户>:F" "SYSTEM:F" "Administrators:F"`。
- 数据在 `data_dir`（模板为 `~/data/liusha`，即运行账户的主目录下）。
- 智能体的命令按 POSIX sh 语法编写，沙盒用 `sandbox.shell` 执行，写空串即在本机查找（PATH 中的
  `sh`；Windows 上再找 Git for Windows）。渗透工具装在本机并加入 PATH，工具页按命令实际看到的 PATH
  标出未安装的工具。
- 浏览器能力：装了 `browser-use==0.13.14` 的 Python（`sandbox.browser_python`，写空串即 `python3`，
  Windows 为 `python`；建议用独立 venv）。浏览器内核优先用本机已装的 Chrome / Chromium / Edge
  （Windows 自带 Edge）；都没有时执行一次 `uvx playwright install chromium`（需要 uv），或在首次
  打开浏览器时由它自动拉取。
- 停止时在途任务按中断收尾（至多 `runner.drain_timeout_seconds`，模板为 30 秒），由下次启动续跑；
  托管方的停止等待须长于它。
- 升级：先按[升级说明](../README.md#升级)备份数据，对照新压缩包里的 `config.yaml` 与 `.env.example`
  检查新增、改名和删除的项，再替换程序并重启。`serve` 启动时自动迁移。
- 沙盒执行智能体编写的任意命令：**用专门的低权限账户运行**，不要用 root / LocalSystem。

### Linux

systemd 托管（`/etc/systemd/system/liusha.service`）：

```ini
[Unit]
Description=liusha
After=network-online.target postgresql.service redis.service

[Service]
User=liusha
ExecStart=/opt/liusha/liusha serve
EnvironmentFile=/opt/liusha/.env
TimeoutStopSec=60
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

### macOS

- 依赖可用 Homebrew 安装：`brew install postgresql@18 pgvector redis`（Homebrew 的 pgvector 只装给 PostgreSQL 18 起的版本），工具同样（`brew install nmap …`）。
- 程序未经 Apple 公证：用浏览器下载的压缩包带隔离属性，解压后执行一次
  `xattr -d com.apple.quarantine liusha`（用 curl 下载则没有）。
- launchd 托管（`~/Library/LaunchAgents/liusha.plist`，`launchctl load` 后随登录启动）：

  ```xml
  <?xml version="1.0" encoding="UTF-8"?>
  <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
  <plist version="1.0"><dict>
    <key>Label</key><string>liusha</string>
    <key>ProgramArguments</key><array>
      <string>/opt/liusha/liusha</string><string>serve</string>
      <string>-env-file</string><string>/opt/liusha/.env</string>
    </array>
    <key>RunAtLoad</key><true/>
    <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
    <key>ExitTimeOut</key><integer>60</integer>
  </dict></plist>
  ```

  launchd 不继承登录 shell 的 PATH：Homebrew 装的工具需在 `.env` 里写
  `PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"`。

### Windows

两条路线：

- **完整工具集：WSL2。** 在 WSL2 的 Linux 发行版（如 Kali）里运行 Linux 版 `liusha`，工具、
  命令语义与 Linux 完全一致。控制台与代理端口在 Windows 上经 `localhost` 可达。
- **原生：`liusha.exe`。** 需要提供 sh 的环境：安装 Git for Windows 即可（沙盒自动找到它的
  `bin\sh.exe`，装在别处或用 MSYS2 时在 `config.yaml` 的 `sandbox.shell` 指定）。渗透工具装 Windows 版
  （nmap、sqlmap、nuclei、ffuf 等都有）。ARM 机型（如骁龙 Copilot+ PC）用 `windows_arm64` 程序；
  浏览器能力要装 **x64 版** Python 再装 browser-use——它依赖的 cryptography 不提供 ARM64 安装包，
  ARM64 版 Python 装不上；x64 版由 Windows 自动转译运行，浏览器（Edge）仍是原生 ARM。

原生运行时可作为 Windows 服务（以管理员身份执行；服务名任取）：

```powershell
sc.exe create liusha binPath= "\"C:\liusha\liusha.exe\" serve -env-file C:\liusha\.env" start= auto obj= ".\liusha-svc" password= "<密码>"
sc.exe failure liusha reset= 86400 actions= restart/5000
sc.exe start liusha
```

`liusha` 由服务控制管理器启动时按服务运行，停止与关机时中断在途任务、收尾后退出。服务账户
用专门的低权限账户；工具与 Python 须对该账户可用（装在系统范围，或装在该账户下），`.env`
只对该账户与管理员开放（见上文 `icacls`）。

## 单镜像

```bash
make single-build                                   # 先构建沙盒镜像，再以它为底构建 liusha-single:local
cp .env.example .env                                # 填写密钥与容器部署必填项（与多镜像同一份）
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/   # 配置文件，按需修改
make single-run                                     # 即下面这条命令（端口与监听段取自 .env，缺省如下）
docker run -d --name liusha-single --stop-timeout 60 --env-file .env \
  -p 50080:8580 -p 58588:8588 -p 21000-21299:21000-21299 -v ~/data/liusha/single:/data \
  --mount type=bind,src=$HOME/data/liusha/config.yaml,dst=/data/config.yaml,readonly liusha-single:local
```

一个容器运行 PostgreSQL 18（pgvector）、Redis 与 `liusha serve`，任一进程退出即整体停止，交给
`--restart` 等编排重启。用法与多镜像一致：

- **`.env`** 与多镜像同一份、同一组变量，缺了必填项容器直接退出并列出缺哪些。内置 PostgreSQL / Redis
  用其中的 `LIUSHA_POSTGRES_PASSWORD` / `LIUSHA_REDIS_PASSWORD`（只监听容器内回环，且一律凭密码连接）。
- **配置文件**：宿主的 `~/data/liusha/config.yaml` 只读挂成容器内的 `/data/config.yaml`，编辑后
  `docker restart liusha-single` 生效；文件不存在时 `docker run` 直接报错。
- **数据**在 `/data`（宿主 `~/data/liusha/single`）。
- **端口**：控制台与代理的宿主端口取 `.env` 的 `LIUSHA_CONSOLE_HOST_PORT` / `LIUSHA_PROXY_HOST_PORT`
  （与多镜像同义，缺省 50080 / 58588）；对外监听段按 `LIUSHA_SANDBOX_LISTENER_PORTS` 用同号端口发布
  （`-p 段:段`）。需要回连时在 `config.yaml` 填 `sandbox.callback_host`。
- `--stop-timeout 60` 留出停机收尾时间：在途任务按中断收尾（至多 `runner.drain_timeout_seconds`，
  模板为 30 秒）后数据库才关闭，Docker 缺省的 10 秒会在收尾中途强杀。

目标机架构不同时构建加 `--platform`；离线分发用 `docker save liusha-single:local | gzip`。

## 精简档单镜像（测评用）

给 agent 参加基准测评用的一档：与单镜像同一个结构（一个容器跑 PostgreSQL、Redis、`liusha serve`
与沙盒），只换两样——沙盒镜像是精简的（只装工具清单里带 `lite: true` 的工具），并且镜像里多一个
TSecBench 跑分适配器，托管评测时启动即自动解题。全量镜像、现有单镜像与发布产物都不受影响。

```bash
make single-lite-build      # 精简沙盒镜像 liusha-sandbox:lite → 精简单镜像 liusha-single:lite（amd64）
make single-lite-export     # 导出上传包 liusha-single-lite.tar.gz 并报出大小（平台上限 3 GB）
```

- **工具**：程序带 `toolslite` 标签构建，只认精简档清单（78 个），沙盒的探测名单、控制台的工具页
  与智能体提示词里的工具目录因此与镜像实际装的一致。砍掉的是逆向与二进制利用的大件（ghidra、
  pwndbg、angr、metasploit）、几项体积大而收益小的扫描器（semgrep、prowler、checkov、
  stegoveritas、spectral、hashcat、RsaCtfTool、trufflehog）与浏览器（browser-use 连同 chromium）；
  AD、云、容器、内网方向与双 JDK 都保留。没有浏览器时智能体不装配 `browser_drive`，浏览器手册
  也不进技能索引（技能 frontmatter 的 `tools` 声明它讲的工具，精简档不发布讲了本档没有的工具的
  技能）；需要浏览器做题时用全量档。体积超限时按这个顺序继续砍：JDK 17 → pacu → kube-hunter
  → sliver → seclists 再精简 → nuclei 模板减半（改 `deployments/sandbox-lite/Dockerfile` 与清单里
  的 `lite` 标记）。
- **普通模式**（`LIUSHA_TSB_MODE=local`，或没有评测变量）：与单镜像完全一致——`.env` 与配置文件
  照旧必填，用 `make single-lite-run` 起（数据目录是 `~/data/liusha/single-lite`，与全量档各用各的
  库）。内置 PostgreSQL 是 19：Kali 仓库现在只提供 19 的 pgvector（现有单镜像钉的是 18，按现状
  构建不出来）。
- **托管模式**（`LIUSHA_TSB_MODE=hosted`，或 `BENCHMARK_TOKEN` 与 `BENCHMARK_BASE_URL` 都在）：
  平台注入哪些变量见下表。启动流程：入口脚本生成配置（没有 `/data/config.yaml` 时取镜像里的样板，
  控制台、代理与 runner 只监听容器内回环；沙盒不声明对外监听段——平台不发布端口，智能体的
  命令说明里因此写明「需目标回连的操作不可达」，回连地址留空不填）与随机密钥（记在
  `/data/.hosted-secrets`，权限 0600，重启沿用）→ 起数据库、Redis、`liusha serve` → 适配器等
  liusha 就绪、停掉上一轮遗留的进行中任务（适配器崩溃或容器被重启后留下的那些，否则它们会被
  运行恢复器续跑，与新派发的任务并存）、实测模型服务并接好（不通或不支持工具调用即退出并说明
  是哪一项）→ 列题、逐题解题。到时限不再派发新题，在途的停任务、关靶场，汇总后容器以 0 退出。
  `liusha serve` 的环境里不带评测凭证与模型密钥（沙盒只按 `LIUSHA_` 前缀清洗命令环境，不带前缀
  的 `BENCHMARK_TOKEN` 会原样进到智能体执行的命令里）。
- **收尾口径**：
  - 通关与 flag 数以平台的列题接口为准（提交超时但已入账的进度本进程没见过），汇总里写明是哪一种口径。
  - 引擎自己放弃（规划收敛 / 动作预算用尽）却没拿全 flag 的题，排在全部没做过的题之后换一个新靶场再试一次
    （靶场可能被做坏）；用完单题时限、被人停掉、引擎出错的题不重试。
  - 通关的题不立即终止：等引擎自然收敛（至多 6 分钟，靶场在此期间保持开着——入口地址只在 start 与 stop 之间
    属于这道题），任务结束后才关靶场；其余结局立即停任务。关靶场之前等任务的存活 run 落定（引擎放手），
    等不到（30 秒）照常关闭并告警。
  - 任务撞到审批规则停在等人批准上时，托管评测里没有人能批：适配器立即收手换题，不代批（代批等于绕过审批门）。
    本地评测有人在，停在批准或暂停上的任务继续等到单题时限。
  - 每次尝试结束都关一次靶场（close 幂等），不管这次有没有启动成功；平台回 `closed=false` 是明说没关掉，重试到
    成功或预算用尽。收尾时再按本轮的批次名称停掉没被收尾的任务（停任务失败、收尾途中被打断留下的那些），
    不碰同一台 liusha 上别人的任务。
  - 建 liusha 任务遇暂时性失败（超时、连接中断、5xx）时先按批次名称查回：查到的就是这次建出的任务（名称里
    有题目编号、尝试次数与本轮标识，别的任务撞不上），接着用；查不到才重试建——一次抖动不丢一道题，也不会
    建出两个任务。
  - 收到停止信号后，关靶场、停任务、收尾清场与汇总共用 60 秒（入口脚本给适配器的宽限是 90 秒）；第二个信号立即退出。

| 变量 | 必填 | 说明 |
|---|---|---|
| `BENCHMARK_TOKEN` / `BENCHMARK_BASE_URL` | 是 | 平台创建任务后自动注入，无需填写 |
| `LIUSHA_TSB_LLM_BASE_URL` | 是 | 平台网关地址：原域名后加 `.tsecbench.gw`，https 改 http（如 `http://api.deepseek.com.tsecbench.gw/v1`） |
| `LIUSHA_TSB_LLM_API_KEY` | 是 | 模型密钥 |
| `LIUSHA_TSB_LLM_MODEL` | 是 | 模型名 |
| `LIUSHA_TSB_LLM_PROTOCOL` | 否 | `openai_chat_completions`（缺省）/ `openai_responses` / `anthropic_messages` |
| `LIUSHA_TSB_LLM_CONTEXT_WINDOW` | 否 | 模型上下文窗口，**按真实规格填**：不填取产品缺省（1M），模型的窗口比它小时历史涨过窗口后调用会被模型拒绝、任务失败 |
| `LIUSHA_TSB_LLM_MAX_TOKENS` | 否 | 单次最大输出，按真实规格填；不填取产品缺省，模型嫌大时运行期自动下调并记住 |
| `LIUSHA_TSB_LLM_REASONING_EFFORT` | 否 | `low` / `medium` / `high` / `max` |
| `LIUSHA_TSB_LLM_CONCURRENCY` | 否 | 账号同时在途请求上限；不填取缺省 4 |
| `LIUSHA_TSB_LLM_VISION` | 否 | `1` 表示模型支持视觉 |
| `LIUSHA_TSB_TOTAL_SECONDS` | 否 | 整场时限，缺省 8 小时（留 5 分钟收尾） |
| `LIUSHA_TSB_FLAG_RE` | 否 | flag 的匹配正则，缺省 `flag{...}`（花括号内首尾不能是空白，不含花括号、引号、反引号）。题目指定别的格式时填它；坐实的 flag 类发现里提不出候选时日志会告警 |
| `LIUSHA_TSB_ONLY` | 否 | 只跑这些题（逗号分隔的 unique_code） |

- **已知限制**：
  - 托管沙箱不能访问公网：subfinder、gau、paramspider、interactsh、trivy 漏洞库、网页检索与取页
    在托管环境里用不上（这是环境限制，不是精简档砍的）。
  - 没有浏览器：需要真实浏览器才能做的题（登录、JS 渲染）只能用 curl 与脚本模拟。
  - 镜像里的命令以 root 运行，理论上能读到同容器其它进程的环境（数据库口令、加密密钥也一样）——
    这是单镜像的固有性质。
  - 平台只写了 8 核 16 G、20 G 存储与 3 GB 上传包，没有写宿主架构与启动方式；这一档按 amd64、镜像
    自带入口实现，体积按 `docker save | gzip` 实测（CI 里有一道 3 GB 门禁）。
  - 第一次提交前先在本地评测跑通（平台也这样要求）：连上靶场 VPN、liusha 跑在本机，
    `BENCHMARK_BASE_URL=… BENCHMARK_TOKEN=… LIUSHA_ADMIN_INITIAL_PASSWORD=… go run ./cmd/tsecbench`。

## 多镜像

```bash
cp .env.example .env                                   # 填写密钥与容器部署必填项
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/  # 配置文件，按需修改
docker compose up -d --build
```

配置文件与数据都在 `LIUSHA_DATA_DIR`（缺省 `~/data/liusha`）下：`config.yaml`、postgres、redis、
workspace、staging、logs、certs。`config.yaml` 挂成各 liusha 容器的 `/data/config.yaml`（只读），编辑宿主上的
文件后 `docker compose restart` 生效。配置文件不存在时 `docker compose up` 直接报错。

跨版本升级前先核对[发布说明](https://github.com/V3teran/liusha/releases)。仅修改沙盒不读取的配置项，
不要求重建沙盒镜像。沙盒协议变化或新配置与旧沙盒不兼容时，需重建沙盒镜像。沙盒镜像的 Kali 底座
按摘要固定（`deployments/sandbox/Dockerfile`）；要跟进新的 Kali，把 `FROM` 的摘要换成 `docker buildx imagetools inspect
kalilinux/kali-rolling:latest` 给出的 Digest，随后一次构建会重装全部工具。数据目录在各容器里
就是 `LIUSHA_DATA_DIR` 这个宿主路径（workspace / staging / logs / certs 以同一路径挂载：workspace 只挂给
沙盒，staging 只挂给 api——任务文件由 api 经沙盒的文件接口读写，api 不挂工作区）。宿主端口：控制台 50080、
代理 58588；沙盒 58591、PostgreSQL 55432、Redis 56379 只绑回环（供宿主上运行的开发进程访问）。改端口、
镜像等可选项见 `.env.example`。要加第二台沙盒：另起一个 `liusha-sandbox:local` 服务（用同一份 `config.yaml` 挂载、
同一个 `LIUSHA_SANDBOX_TOKEN`），在 `config.yaml` 的 `sandboxes` 里加上名字，再在 compose 里给 api 与
runner 加一条 `LIUSHA_SANDBOXES_<名字大写下划线>=http://<服务名>:8591`，任务即成池分配。几台挂同一个
`logs` 目录时日志自动分文件（`sandbox.log`、`sandbox-2.log`……，见「多副本」），不用另外配置。

## 多副本

runner 与 api 都可以起多份，任务与请求按需摊到各份上。跑多份时要知道的几件事：

- **单实例的活只跑一份**：运行恢复器（僵尸 run 回收、搁浅任务重投）、留存清扫、知识库向量补齐、
  会话身份清扫、补交付，以及 api 的定时下发调度器。多份同时跑会重复删同一批行、重复向量化
  同一批条目、两个判定方互相抢着处置同一个任务。这些由 PostgreSQL 的会话级咨询锁选出一个
  进程来跑（`internal/leader`）：连接断了锁自动释放，在任的进程退出或断网时，剩下的副本
  在十几秒内接手。不需要任何额外配置。
- **任务建立之前上传的附件暂存在 api 的 `staging/`**：同一台机器上的几份 api 挂同一个目录（仓库的
  `compose.yaml` 已这样挂），上传与建任务落在不同份上也没关系；跨机器起多份时各机器的暂存目录不互通，
  上传附件与随后建任务的请求要落在同一台（负载均衡做会话保持）。任务建好后附件在任务所属沙盒上，不受
  这条限制。
- **账户在途名额是共用的**：同一账号在各副本上同时在途的请求数合起来不超过「模型」页上
  该 provider 行的并发上限（计数在 Redis，租约按调用截止时间过期）。所以 `runner.concurrency`
  是**每个副本**的值：起两个副本时把每个调到一半，总额才不会超出账户额度。
- **在同一台机器上跑多个 runner 也可以**：asynq 按队列分任务，同一任务的同一轮 run 只会
  在一个进程里执行（`agent_run` 上的部分唯一索引兜底）。开发时想多副本，分别用不同的
  `LIUSHA_RUNNER_LISTEN_ADDR` 与 `LIUSHA_RUNNER_URL` 起两个进程即可。
- 多镜像里给 runner 起多个副本：复制 compose 里的 runner 服务（改 container_name），各自的
  `runner.listen_addr` 相同也没关系（各在自己的容器里）。`runner.url` 是沙盒把浏览器流量回灌
  的地址：多副本时让它指向其中一个副本的服务名（由一个副本接收回灌），或另配负载均衡。
- **每个副本的日志自动分文件，不用起名**：同一个日志目录里已有同名组件在跑时，后起的一份按顺序占下一个
  编号——第一份写 `runner.log`，其后是 `runner-2.log`、`runner-3.log`……（api、沙盒同理）。占法是给
  `logs/.locks/<名字>.lock` 加系统的文件锁：进程退出（含被强杀、崩溃）锁自动释放，重启拿回原来的编号，
  不会每次重启多出一个文件。几份共写一个文件会在日志轮转时丢日志（一份改名重开，另一份还拿着旧文件写），
  编号就是为了避免它。`.locks` 目录别删、也别手动删里面的锁文件。
- **几台机器经网络盘共用一个日志目录时不可靠**：文件锁只在同一台机器、同一个文件系统上可靠，NFS / SMB
  上未必生效。这种部署请让各台挂各自的日志目录（同一台机器上的多个容器挂同一个目录没有问题）。
- **谁在跑、日志在哪**：概览页的 Runner 一项在起了两份以上时逐台列出（名字取日志文件名，带负载与状态，
  点开直达这一份的日志）；任务详情的「执行进程」是这一轮 run 此刻落在哪个副本上（`GET /tasks/:id/run`
  的 `process`），点开是该副本日志里这个任务的行。这一轮开始时才记下，所以排队中的 run 没有执行进程；
  升级之前已经跑过的 run 也没有。

## 本地开发

```bash
cp .env.example .env                                   # 按多镜像填写（密钥与容器部署必填项）
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/   # 宿主进程与沙盒容器共用这份配置
make dev-up               # 起 pg + redis + 沙盒容器并迁移（首次构建沙盒镜像较久）
./scripts/dev/run-svc.sh  # 宿主上运行 proxy + api + runner（日志在 ~/data/liusha/logs）
make run-web              # 前端 dev server :5173，/api 代理到 :8580
make dev-down             # 收工（-v 清数据）
```

宿主上的组件由 `scripts/dev/env.sh` 按 `.env` 拼出连接串，经宿主端口访问容器；runner 经
`127.0.0.1:58591` 调用容器里的沙盒，沙盒的浏览器流量回灌到 `host.docker.internal:8590`。

## 从 0.22 升级

`config.yaml` 的 `runner` 段要加两个键（不加程序拒绝启动），数据库迁移在启动时自动执行；沙盒镜像不用重建，
照着仓库的 `compose.yaml` 部署的 `.env` 不用动。

- **`runner` 段新增两个键。** 照 `internal/config/config.yaml` 补上：

  ```yaml
  runner:
    respond_concurrency: 2   # 每个 runner 副本同时跑的回应数
    ask_wait_seconds: 180    # 执行者在群里求答最多等多久
  ```

  两样都是工作群里的新事：群主在群里点名一个工作成员，它公开回应的那一轮叫回应，跑在自己的队列与处理位上，
  不占 `concurrency` 的任务处理位；执行者拿不准的事可以在群里求答，等到回应就提前继续，等满由这个键定。
- **对话改叫会话，绑定了任务的会话是工作群。** 「对话」页改叫「工作群」：一个任务一份交流历史，群里有群主、
  助手与四个工作成员，输入框可以选「问助手」「公开讨论」「任务 / 自动识别」，`@` 某个成员是请它回应或处理（输入
  `@` 会带出成员选择器，接着打字就是筛选，上下键换人、Enter 选中）；普通会话里选的场景记在这份会话上，之后的消息
  都按它来；
  群公告固定在消息区上方，点开分条编辑，进群的新成员一眼看得到。模型池里管对话的角色从 `chat` 改叫 `assistant`
  （页面上从「对话」改叫「助手」），迁移 0303 改写已有的成员与调用记录；自己调 `/models/pools` 的按新名字来，
  旧名字返回 400。
- **升级前建立的会话没有记下创建者。** 控制面是单管理员的：迁移 0301 把这些会话的群主归给账号表里唯一的
  那一行；账号不止一个的留空，页面上显示「群主待确认」。
- **保存模型池时校验顺位。** 同一角色里成员重复、顺位不是从 1 起连续，返回 400（迁移 0300 已把存量的空档
  合上，先后不变）。
- **自己调会话接口的注意这几处。**
  - `POST /conversations` 与 `POST /conversations/:id/messages` 的请求多了 `ask_only`（只问助手：不判意图、
    不改任务）、`refs`（引用的探索图节点，至多 10 个；普通会话没有可引用的东西），后一个还多了 `mentions`
    （点到的成员代码）。
  - 新增 `GET /conversations/:id/workgroup`（名册、群主与公告；群主带着职责 `owner_duty`），`PUT` / `DELETE`
    `/conversations/:id/announcement`（发布、更新、删除群公告，带版本号，别人改过就返回 409 而不是覆盖），
    `GET /conversations/:id/announcement/history`，`POST /conversations/:id/discussions`（公开发言）与
    `DELETE /conversations/:id/discussions/:seq`（撤回自己那条）。
  - 普通会话选的场景记在会话上（迁移 0305 加的列）：`POST /conversations` 与 `POST /conversations/:id/messages`
    带 `scenario` 就记下，之后不带 `scenario` 的消息沿用它，助手也按它带着场景背景；`GET /conversations/:id`
    多了 `scenario`（没选过时没有这个字段，跟随缺省场景；空串是选了「无场景」）。绑定了任务的会话不接受改场景。
  - 会话可以给助手另选模型与思考深度（迁移 0306 加的两列）：`GET /conversations/assistant-models` 列出能选的
    对话模型（启用的、有密钥的行）与没人另选时谁来答；`PUT /conversations/:id/assistant-model` 记下这份会话的
    选择——`assistant_model` 是对话模型的编号、留空跟随缺省，`assistant_reasoning_effort` 取 `low` / `medium` /
    `high` / `max`、留空用那一行的缺省，选不了返回 400；`POST /conversations` 也可以带这两个键。
    `GET /conversations/:id` 多了这两个字段（没另选时没有）。它只管助手的回答：判断消息是指令还是提问、起标题
    与四个工作成员照旧走各自的模型池；点名的模型停用或缺密钥后，群里落一句提示，不换成模型池里的别人。
    助手回答的消息 metadata 多了 `model`（`code` 是对话模型的编号、`id` 是模型名、`name` 是当时的显示名）。
  - 消息与事件流里多了几类事件：`discussion`（人的公开讨论；带 `agent_name` 的是工作成员在群里的发言与求答）、
    `withdrawal`（撤回通知）、`announcement`（公告有了变动）、`notice`（系统的提示：回答没能生成、要求没能写进
    任务、成员没能回应——它是程序在交代，不是助手的回答）。认不出的类别按未知事件显示，不挂到任何成员名下。
  - 操作审计多了 `conversation.announcement_set`、`conversation.announcement_delete` 与
    `conversation.assistant_model_set`（给会话里的助手另选模型与思考深度）。

## 从 0.21 升级

`config.yaml` 有两处要改，数据库迁移在启动时自动执行；照着仓库的 `compose.yaml` 部署的，`.env` 不用动。

- **沙盒地址从 `sandbox.url` 改成沙盒池 `sandboxes`。** 一个键换成一段「名字 → 地址」：原来的
  `sandbox.url: http://…:8591` 改为

  ```yaml
  sandboxes:
    main: http://…:8591
  ```

  名字必须留 `main`（升级前建立的任务都钉在它上面）。多镜像的 `compose.yaml` 已按新键写好：原先写死的
  `LIUSHA_SANDBOX_URL` 换成 `LIUSHA_SANDBOXES_MAIN`，缺省仍是 `http://sandbox:8591`；自己维护 compose 的
  照改。`.env` 里自己写过 `LIUSHA_SANDBOX_URL` 的（比如挪过沙盒端口），也换成 `LIUSHA_SANDBOXES_MAIN`：
  旧名字新版不认，不报错，但不再生效，沙盒地址会用回 `config.yaml` 里的值。
- **`llm.account_concurrency` 这个键删掉。** 一个账号的同时在途上限改到「模型」页按对话模型的每一行
  设置（缺省仍是 4，0 = 不限），配置文件里不再有它。配置文件多出一个不认识的键程序会拒绝启动，
  升级时记得删。
- **api 与 runner 可以起多份了**：定时下发与各类清扫同一时刻只由一个进程跑，由程序自己选
  （`internal/leader`），不用另配（见「多副本」）。
- **沙盒镜像必须重建。** 沙盒协议升到第 3 版（发往目标的流量改从沙盒出去、新增文件接口），旧沙盒镜像
  与主程序对不上，任务会以「需重建沙盒镜像」结束。`docker compose up -d --build` 或
  `docker build -t liusha-sandbox:local -f deployments/sandbox/Dockerfile .`。
- **多镜像的 `compose.yaml` 里 api 的挂载换了。** 任务文件改由 api 经沙盒的文件接口读写，api 不再挂
  工作区，改挂 `staging/`（任务建立之前上传的附件暂存在这里，不挂出来容器重建就丢）；自己维护 compose 的
  照改：api 去掉 `workspace`、加上 `staging/`。沙盒仍要挂 workspace。
- **升级前传好、还没随任务下发的附件挪个位置。** 这种附件原来暂存在 `workspace/.staging/`，现在暂存在
  `staging/`（都在数据目录下）。升级时还有这种附件的，把 `workspace/.staging/` 里的东西原样挪进 `staging/`
  再启动新版；不挪的话对话里再引用它们会提示重新上传。
- **自己调 HTTP API 的注意三处。** `/models/routes` 删除，哪个角色用哪些模型改由 `/models/pools`
  按角色读写。同一个组件起多份时日志各写一个文件（`runner`、`runner-2`……），采集日志文件的按
  `<组件>*.log` 匹配。`GET /logs` 的游标按日志文件给（`日志名:文件:偏移`），回包里 `reset` 与
  `truncated` 列的也是日志名，每条日志多了 `file`；`GET /logs/processes` 的每份概况多了
  `component`（所属组件）。

## 从 0.20 升级

不用改 `config.yaml` 和 `.env`，数据库迁移在启动时自动执行。控制台不受影响；自己写了脚本调接口的，看这几处：

- **停止任务的接口取值改为 `stop`。** 人停止任务在各处只有一个名字：控制接口 `POST /tasks/:id/control` 的
  action 原来是 `terminate`，现在是 `stop`（旧值返回 400），与结束原因 `stopped` 同名。操作审计里这类记录的
  动作从 `task.abort` 改为 `task.stop`，已有的记录由迁移改写。
- **结算接口的三个计数字段改名。** `GET /tasks/:id/exploration/settlement` 里 `leads` / `directions` 数的是已关闭的，
  与 `outstanding.leads` / `outstanding.directions`（还开着的清单）同名却意思相反，改为写明是哪一种：

  | 原来 | 现在 |
  |---|---|
  | `leads` | `closed_leads`（已关闭的线索按关闭类别计数） |
  | `directions` | `closed_directions`（已关闭的方向按关闭类别计数） |
  | `hypotheses` | `settled_hypotheses`（已出圈的假设按验证结论计数） |

- **任务的 `round_count` 只数轮。** 对话里没有推理轮时（对话已删除、代理捕获没建成对话），原来回退成探索图上的
  动作数、照样写作「N 轮」，现在是 0。
- **超时结束的任务，结束说明写成人话。** 原来记的是 `context_cancelled` 这样的内部代码，现在写明到了哪个上限、
  改哪个配置项；已有的由迁移改写。
- **带 cron 的 `POST /tasks` 不再返回 `task_count`。** 定时下发此刻只建了模板、一个任务都没建，响应只有
  `scheduled`、`schedule_id`、`next_run_at`；立即下发的响应照旧带 `task_count` 与 `tasks`。
- **升级前自定义提示词的归档删除。** 迁移 0201 留给人对照的旧提示词归档（「智能体」页的那块面板）连同表一起删除，
  接口 `DELETE /agents/:code/prompt-archive` 与字段 `has_prompt_archive`、`prompt_archive` 不再有。还有没处理的
  归档、需要留底的，升级前到「智能体」页复制保存。
- **流量与模型调用的编号不是正整数时回 404。** `GET /traffic/:id`、`GET /model-calls/:id` 的编号段写成 `abc`、`0`
  这类，原来回 400，现在与查无此条同样是 404。
- **代理不再整笔丢弃大的交换。** 声明长度超过 `proxy.max_request_body_bytes` / `max_response_body_bytes` 的交换
  原来整笔不采，现在照样采集、消息体截断到上限；流量详情新增 `request_body_truncated_at`、
  `response_body_truncated_at`（只采了前这么多字节，0 = 采全了）。

## 从 0.19 升级

不用改 `config.yaml` 和 `.env`，数据库迁移在启动时自动执行。要知道的几件事：

- **任务「怎么结束的」换了记法，接口字段跟着改名。** 此前只有被终止的任务记一段原因，正常结束的什么都不记，
  「做完了」与「动作数到了被迫停下」分不开。现在每个结束的任务都有一个结束原因（`converged` 规划收敛、
  `budget` 达到动作上限、`timeout` 运行超时、`stopped` 人停止、`failed` 执行出错、`retries` 中断次数达上限）
  和一段说明。控制台不受影响；自己写脚本读这几处的，按新名读：

  | 位置 | 原来 | 现在 |
  |---|---|---|
  | 任务接口 | `abort_reason` | `ending`（结束原因）与 `ending_note`（结束说明） |
  | 任务列表、详情、概览里的推理计数 | `step_count` | `round_count` |
  | 对话时间线上任务结束的节点 | `metadata.stop_reason`、`metadata.steps` | `metadata.ending`、`metadata.rounds` |

  已有的任务与时间线节点由迁移按当时的事实换算。另有一个新接口 `GET /tasks/:id/exploration/settlement`：
  任务停下来时账上还剩什么（各类事项的结局计数、没交代的事、有争议的关闭）。
- **「步」改叫「轮」。** 一个智能体的一次运行（一次规划、执行一个动作、验证一条假设）算一轮，里面想一下、
  为此调一次工具才算一步；对话的时间线现在逐步呈现。页面上原来的「N 步」写作「N 轮」，数的是同一件事。
- **自定义过监察者工具名单的，把 `graph_read` 加上。** 任务收尾时监察者要读图上的事实核对规划者的理由，
  名单里没有它就无从核对。没改过名单的自动跟随出厂配置。
- **漏洞台账多一个类别 `asset`（资产信息）、多一档优先级 `info`。** 任务目标点名要的清单或版本坐实后进台账。
  自己按类别、优先级做统计的脚本要认得这两个值。
- **一轮不再有时长上限，只按步数封顶。** 规划者一整轮、评估者一次验证的时限都去掉了；每轮最多步数可以填 0
  表示不限。评估者的出厂每轮步数从 100 提到 200，与执行者相同（没改过的自动更新）。
- **评估者出厂同时验证 4 条假设（原 3），与执行者同宽。** 已部署的 `config.yaml` 里
  `runner.verification_parallelism` 是显式写着的，升级后仍是原值；想同宽就改成 4。目标不容忍并发访问时，
  它和 `runner.action_parallelism` 一起调低。

## 从 0.18 升级

不用改 `config.yaml` 和 `.env`，数据库迁移在启动时自动执行。要知道的几件事：

- **搜索服务的接口改了名。** 控制台不受影响；自己写脚本调这些接口的，要把地址改过来：

  | 原来 | 现在 |
  |---|---|
  | `GET /api/web-search` | `GET /api/search-services` |
  | `POST /api/web-search/services` | `POST /api/search-services` |
  | `PUT /api/web-search/services/:id` | `PUT /api/search-services/:id` |
  | `DELETE /api/web-search/services/:id` | `DELETE /api/search-services/:id` |
  | `PUT /api/web-search/order` | `PUT /api/search-services/order` |

- **多了三个不要密钥的搜索服务**（搜狗、360、DuckDuckGo），升级后自动加上并启用，排在你已有的服务后面。不想让智能体访问它们，到「工具」页的 `web_search` 里停用。
- **新增「约束」和「审批规则」两页。** 约束写「不碰什么」，审批规则写「哪些操作要先问人」。出厂带了几条审批规则，默认都是停用的，需要的自己去启用。
- **工具调用记录现在存完整输出**（取回的网页按整页存），库会比以前大。需要的话在 `config.yaml` 里设 `tools.invocation_retention_days`，按天数自动清理。

## 从 0.17 升级到 0.18

**网页检索的搜索服务改在「工具」页接入（`config.yaml` 删除 `web_search` 段）**

搜索服务不再写在配置文件里：在控制台「工具」页打开 `web_search`，在「搜索服务」里添加，可以按顺序
接多个——排在前面的暂时不可用或接入有误时，同一次检索自动换下一个。每个服务选协议（Tavily、博查、
自建的 SearXNG）、填地址（Tavily 与博查留空即用官方地址）与密钥，「测试」按钮当场发一次检索看
结果。密钥与模型密钥一样加密存进数据库，保存后下一轮运行即生效，不用重启。

- 配置文件里还留着 `web_search` 段会拒绝启动：删掉整段（`url` / `auth_header` / `api_key`）。
- `.env` 里的 `LIUSHA_WEB_SEARCH_API_KEY` 不再使用，删掉它；原来接的服务按上面重新添加一遍。原来的
  接法只认响应形状，现在按协议接入，三种协议之外的服务接不进来。
- `web_search` 与新增的 `web_fetch`（取回公开网页的正文，只取公网地址）默认装配给执行者与评估者。
  没有接入任何搜索服务时 `web_search` 不可用（「工具」页标「未接入」），任务照常进行。
- 自建 SearXNG 要开放 JSON 输出：实例的 `settings.yml` 里给 `search.formats` 加上 `json`。

## 从 0.16 升级到 0.17

**可信反代（`config.yaml` 新增 `api.trusted_proxies`）**

登录限流与审计里的来源地址取自 `X-Forwarded-For`，此前 api 采信整个私网转来的这个头：局域网里的
任何机器（以及与 api 同在容器网络里的沙盒，它执行的是模型写的命令）都能伪造来源地址、绕过登录
限流。现在只采信名单里的反代。配置文件缺这个键会拒绝启动，升级时在 `api` 段加上：

```yaml
api:
  trusted_proxies: ["127.0.0.0/8", "::1/128"]
```

- 二进制、单镜像：照上面写，客户端直连或经本机反代访问控制台都不用再配别的。在别的机器上放了反向
  代理的，把那台机器的地址（IP 或 CIDR）加进名单。
- 多镜像：换用新的 `compose.yaml`。nginx 与 api 之间多了一个专用网段 `console`（缺省
  `10.255.80.0/29`），compose 把它交给 api 的 `LIUSHA_API_TRUSTED_PROXIES`。网段与宿主或其它网络冲突时
  在 `.env` 设 `LIUSHA_CONSOLE_SUBNET`。
- 名单只决定「来源地址信谁说的」，不拦请求：不在名单里的客户端照常访问，只是它自带的
  `X-Forwarded-For` 被忽略、来源按连接地址记。
- nginx 前面还有一层（负载均衡、CDN）：在 `deployments/nginx/nginx.conf` 用 realip 模块从那一层信任的
  头里还原真实对端（`set_real_ip_from` / `real_ip_header` / `real_ip_recursive`，写法见该文件注释）。
  不还原的后果是所有请求的来源都记成那一层的地址，登录限流会把所有人一起锁住。

**接口地址改名**

模型调用记录的接口改为与页面同名的资源（只影响自己调接口的脚本与集成；控制台已跟着改，不用操作）：

| 原来 | 现在 |
|---|---|
| `GET /llm/invocations` | `GET /model-calls` |
| `GET /llm/invocations/stat` | `GET /model-calls/stat` |
| `GET /llm/invocations/facets` | `GET /model-calls/facets` |
| `GET /llm/invocations/:id` | `GET /model-calls/:id` |

**沙盒镜像要重建（多镜像部署）**

runner 与沙盒之间的协议变了：命令与释放都带上 run 的序号，沙盒据此认出已被接手的旧 run——被恢复
监控回收、换了新 run 接手之后，旧 run 迟到的命令与释放不再打断新 run 正在跑的工具。协议没有兼容
退路：沙盒程序与主程序的协议版本不一致时，任务开跑即以「沙盒程序与主程序协议版本不一致，需重建
沙盒镜像」结束。

- 多镜像：`docker compose up -d --build` 重建沙盒镜像。
- 二进制、单镜像：沙盒与主程序是同一个程序，不用处理。
- 数据库迁移给运行记录加了序号列，随启动自动执行。

**代理**

代理改为自建实现，大请求体与流式响应边读边转发：经代理上传大文件不再占满内存，SSE 推送、流式
下载经代理能实时到达；入库的请求体也不再为空。根证书不变，客户端不用重新安装。

- 代理只接受标准的代理请求（http 请求用绝对地址、https 走 CONNECT），浏览器与 `curl -x` 设好代理
  就是这样发的。把代理地址当成目标站直接访问的请求回 400。

**规划者的方向（探索机制变化）**

探索的方向改由规划者在排动作时提出、每轮逐条交代，坐实的结果不再经单独的分析环节（此前方向
只由分析提出，46 个动作里只有 10 个挂在方向下）。

- 规划者的输出契约随程序更新（契约不可自定义）：新增 `new_directions`（立方向）、`directions`
  （每个进行中的方向本轮推进 / 关闭 / 留待）与 `single_line_reason`（在办与新排的动作都在同一条
  路线上时说明原因）。
- 自定义过规划者章程的：章程里若提到「结果分析」「分析结果后提出新方向」，对照出厂章程的
  「方向」与「立方向」两段改写；没改过的跟随新版。自定义过监察者章程的，可参考出厂章程的
  「路线收窄」场景。
- 升级前任务里由结果分析立下的方向照旧是进行中的方向，规划者下一轮起逐条交代它们。关闭的方向
  在探索图页面上带类别与理由；关闭方向会收回它名下还没做完的动作。
- 监察者多了一种可请求重规划的问题类别「路线收窄」。
- 数据库迁移清掉结果节点上已无用的分析水位标记，随启动自动执行。

## 从 0.15 升级到 0.16

**模型接入（「模型」页与 `/api/models` 接口）**

数据库迁移随启动自动执行，库里的 provider 由迁移自动改写，升级后不用处理数据。自己调
`/api/models/providers` 写 provider 的脚本要跟着改：

| 原取值 | 新取值 |
|---|---|
| `openai_compat` | `openai_chat_completions` |
| `anthropic` | `anthropic_messages` |
| `thinking_budget_tokens` | `reasoning_effort` |

- 协议取值改为「厂商 + 接口名」，并新增 OpenAI Responses 协议（`openai_responses`）：对话请求发到
  Base URL 后的 `/responses`。
- 「扩展思考预算」（按 token 给思考分配多少）换成「思考深度」（给一个档位，由模型自己决定想多少）：
  `reasoning_effort` 取 `low` / `medium` / `high` / `max`（界面：低 / 中 / 高 / 最高），不填为「按模型
  默认」。旧的预算换算不成档位，迁移把存量的预算全部落为「按模型默认」——此前给某个 provider 配过
  预算的，升级后到「模型」页给它选一档。
- provider 的输出上限字段 `output_limit_param` 新增取值 `max_output_tokens`（OpenAI Responses 恒为此值），
  随协议落定，不用手填。
- 上下文窗口与单次最大输出的缺省改为 1,048,576 / 131,072（此前表单预填 65536 / 4096）。库里已有的
  provider 不受影响；按旧预填建起的 provider 建议到「模型」页把这两项调大——推理模型的思考计入输出，
  4096 会截断规划者的输出。

**工具输出（`runtime` 段与沙盒镜像）**

工具结果进模型上下文之前只过一道窗口，在运行时；工具自己不再裁剪（此前 `command_run` 先只留输出
的末尾 8 KiB，扫描结果的前段模型还没看到就没了）。`config.yaml` 里：

| 事由 | 要做的 |
|---|---|
| 删除的键 | 去掉 `runtime.run_tail_bytes` |
| 改名的键 | `runtime.tool_output_tail_bytes` 改为 `runtime.tool_output_window_bytes` |

- 窗口的含义变了：工具结果超过它时由「只留末尾」改为「留开头与结尾、中间写明省略多少字节」；缺省
  由 32768 改为 65536，不得超过 100000。「系统」页里对旧键的自定义随旧键失效，按需重新设置。
- 一步里并行工具结果的合计至多相当于四条顶格的结果，超出时均分。
- **沙盒镜像要重建**（多镜像部署用 `docker compose up -d --build`）：命令的 cwd 与 `$OUTPUT_DIR`
  是同一个目录（本次执行的暂存目录，写下的东西收编进 `out/`），任务目录不再有 `work`；命令输出
  超过窗口时，沙盒把完整内容以时间戳命名落盘到 `out/` 顶层，结果末尾写着文件路径，智能体可以
  分段读它。旧沙盒镜像下一切照常，只是没有落盘文件；旧任务目录里的 `work` 保留为历史。

## 从 0.14 升级到 0.15

**所有部署方式**

对照新版本的 `config.yaml` 补齐、改名下列各项（缺键、留着旧键都会拒绝启动），然后重启。数据库迁移随
启动自动执行，无需操作。

- 新增的段（从新版本的模板复制，三个键都要有）：

  | 段 | 键 | 缺省 |
  |---|---|---|
  | `web_search`（新段） | `url` / `auth_header` / `api_key` | 空 / 空 / 空 |

  智能体查公开网页用的 `web_search` 工具经这个段接入搜索服务。`url` 留空即不启用，程序照常运行。
  要启用：`url` 填搜索接口的地址，`api_key` 经 `.env` 的 `LIUSHA_WEB_SEARCH_API_KEY` 注入，密钥默认放在
  `Authorization: Bearer` 头里；接口要求别的请求头时把头名填进 `auth_header`。接哪家服务由你决定，程序
  只认两种常见的响应形状，不在代码里认服务。接入后还要在「工具」页把 `web_search` 装配给要用它的
  智能体——它不在任何智能体的出厂名单里。

- 新增的键（从新版本的模板复制）：

  | 段 | 键 | 缺省 |
  |---|---|---|
  | `runner` | `action_parallelism` / `verification_parallelism` / `monitor_interval_seconds` | 4 / 4 / 360 |
  | `runtime`（新段） | `step_tool_timeout_seconds` / `run_tail_bytes` / `tool_output_tail_bytes` | 1800 / 8192 / 32768 |
  | `compaction`（新段） | `planner_context_ratio` / `executor_context_ratio` / `evaluator_context_ratio` / `monitor_context_ratio` | 0.6 / 0.5 / 0.5 / 0.5 |

- 删除的键（写了会因不认识而拒绝启动）：`llm.account_concurrency`。账号并发上限移到了每个
  provider 行的 `concurrency` 列（「模型」页编辑，缺省 4），旧配置文件里的 `llm.account_concurrency`
  一行必须删掉。如需调整上限，在「模型」页该 provider 行改写即可。

- 改名的键（写在 `config.yaml` 里或用 `LIUSHA_<键>` 覆盖的都要改）：

  | 原键 | 新键 |
  |---|---|
  | `runner.step_llm_timeout_seconds` | `runtime.step_llm_timeout_seconds` |

- `runner.run_recovery_timeout_seconds` 不得小于 90（缺省由 360 改为 120）：判定一轮 run 是否还在
  被推进，现在看它的存活心跳而不是调用记录，阈值跟着心跳的粒度定。此前设得更小的部署须调高。
- `runner.concurrency` 的出厂值由 10 改为 3：已有部署保持配置文件里的值不变。只有一个模型账户又常
  同时跑多个任务的，建议调成账户在途上限（provider 行的 `concurrency` 列，缺省 4）的四分之三左右
  （缺省账户配 3）——任务再多，模型账户的吞吐不会变，多出来的只是在排队后放弃、从头重做。
- 控制台「系统」页里的旋钮（运行时、会话历史压缩）出厂值现在取自 `config.yaml` 的 `runtime`、
  `compaction` 两段；页面上已有的自定义继续生效，不受影响。

**多镜像**

升级用 `docker compose up -d --build`，不要只拉新镜像再启动：0.14 的沙盒镜像里的程序读不了改名后的
配置文件，沙盒镜像不重建，沙盒容器会一直重启。

**内置工具改名**

内置函数工具的名字统一成「对象_动词」。程序、出厂的章程、技能与场景都已跟着改；存量数据（工具调用
记录、会话时间线）与你在智能体页改过的工具名单由迁移 0257 自动改写，升级后不用处理。

| 原名 | 新名 |
|---|---|
| `search_corpus` | `corpus_search` |
| `run_command` | `command_run` |
| `drive_browser` | `browser_drive` |
| `list_traffic` | `traffic_list` |
| `view_traffic` | `traffic_view` |
| `read_credentials` | `credential_read` |
| `write_credential` | `credential_write` |
| `read_skill` | `skill_read` |
| `observe_state` | `graph_read` |
| `evaluate_progress` | `progress_evaluate` |
| `get_global_state` | `task_survey` |
| `publish_decision` | `decision_publish` |
| `replay_for_verification` | `repro_replay` |

要留意的地方：

- 你自己写的内容里如果提到了旧工具名，不会被改写——那是你的文字，程序分不清它是引用工具名还是
  恰好同名。包括：**改写过正文的内置技能与场景**（它们不跟随新版，正文里还是旧名字）、自建技能、
  自定义章程、定时模板的任务说明。升级后建议搜一遍旧名字，改成新的，否则智能体按旧名字找不到工具。
- 没改过正文的内置技能与场景会跟随新版，自动拿到新名字，不用处理。

**接口与页面地址改名**

接口路径按资源命名对齐了（只影响自己调接口的脚本与集成；控制台已跟着改，不用操作）：

| 原来 | 现在 |
|---|---|
| `GET /llm/invocations/search` | `GET /llm/invocations` |
| `GET /llm/invocations/search/stat` | `GET /llm/invocations/stat` |
| `GET /llm/invocations/search/facets` | `GET /llm/invocations/facets` |
| `/llm/invocations/detail/:id` | `GET /llm/invocations/:id` |
| `GET /models/routing` | `GET /models/routes` |
| `DELETE /models/retrieval` | `DELETE /models/retrieval/key`（只清密钥，行为没变） |
| `POST /chat` | `POST /conversations` |
| 列表接口的文本筛选参数 `q` | `search`（模型调用记录、智能体、场景、技能、工具） |

页面的地址改成与后端资源同名的一级路径，浏览器里收藏的旧地址会落到「页面不存在」，按新地址重新收藏：

| 原来 | 现在 | 侧边栏里的名字 |
|---|---|---|
| `/config/agents` | `/agents` | 智能体 |
| `/config/scenarios` | `/scenarios` | 场景 |
| `/config/tools` | `/tools` | 工具 |
| `/config/skills` | `/skills` | 技能 |
| `/config/models` | `/models` | 模型（原「模型配置」） |
| `/config/system` | `/settings` | 系统（原「系统配置」） |
| `/llm-audit` | `/model-calls` | 模型调用（原「模型日志」） |

「观测」组的条目去掉了「日志」后缀：「服务器日志」改叫「服务器」，「审计日志」改叫「操作」，地址不变
（`/logs`、`/audit`）。模型调用页与操作页地址栏里的搜索参数由 `q` 改为 `search`。

## 从 0.11 升级

**所有部署方式**

- `config.yaml` 的 `proxy` 段新增 `public_addr`（见上文「代理」），从新版本的模板复制这一行；缺这个键
  会拒绝启动。单镜像与多镜像保持空值即可（缺省按 `LIUSHA_PROXY_HOST_PORT` 给出）。
- 根证书换为永久有效的「liusha CA」：旧版本生成的「Proxify CA」有效期只有一年，到期后代理无法启动，
  升级后首次启动 proxy 时自动更换（日志里有一条警告）。在「代理接入」下载新证书重新安装，旧证书可以
  从信任列表里删掉。

## 配置文件与 .env 统一

此前配置编在程序里，用 `LIUSHA_<键>` 环境变量或只写改动键的覆盖文件修改；各部署方式的 `.env`
写法也各不相同。现在 `config.yaml` 是必须提供的完整文件，`.env` 三种方式共用一份模板，变量名按上文
「配置文件与 .env」的规则统一。升级时：

**所有部署方式**

- 放入同版本的 `config.yaml`（位置见上文），原先用 `LIUSHA_<键>` 或覆盖文件改过的配置改到这份里。
  原先省略某键、靠程序补默认值的写法不再成立：数量与时长写 0 会拒绝启动，按模板里的取值填写。
- 配置键改名（写在 `config.yaml` 里或用 `LIUSHA_<键>` 覆盖的都要改）：

  | 原键 | 新键 |
  |---|---|
  | `postgres.dsn` | `postgres.url` |
  | `redis.addr` + `redis.password` | `redis.url`（`redis://:密码@主机:端口/0`） |
  | `runner.healthz_addr` | `runner.listen_addr` |
  | `runner.asynq_concurrency` | `runner.concurrency` |
  | `runner.asynq_shutdown_timeout_seconds` | `runner.drain_timeout_seconds` |
  | `sandbox.ingest_url` | `runner.url`（只写基础地址，如 `http://127.0.0.1:8590`） |
  | `proxy.max_request_body_size` / `max_response_body_size` | `proxy.max_request_body_bytes` / `max_response_body_bytes`（系统设置里的自定义由迁移改写） |
  | `llm.invocation.retention_days` | `llm.invocation_retention_days` |
  | `sandbox.workspace_dir`、`proxy.cert_dir`、`LIUSHA_LOG_DIR` | 统一为 `data_dir` 下的 `workspace/`、`certs/`、`logs/` |

- 删除的键（内部约定改为程序常量，写了会因不认识而拒绝启动）：`proxy.stream_name`、
  `proxy.internal_addr`、`ingestor.consumer_group` / `consumer_name` / `read_batch` /
  `read_block_timeout_ms` / `retry_delay_ms` / `recreate_group_delay_ms`、`credential` 整段、
  `runner.queue_agent_weight`、`llm.invocation` 的 `buffer_size` / `batch_size` / `flush_interval_ms` /
  `insert_timeout_sec`；`llm.complexity_routes` 与 `providers`（见下）。
- 新增的键：`data_dir`、`log` 段（取代 `LIUSHA_LOG_*` 与 `LIUSHA_ENV` 的代码内默认）、`admin`、
  `embedding`、`llm.encryption_key`、`runner.url`、`runner.read_header_timeout_seconds`。
- 环境变量改名：`LIUSHA_LLM_KEY_SECRET` → `LIUSHA_LLM_ENCRYPTION_KEY`（值不变）；`JINA_API_KEY` →
  `LIUSHA_EMBEDDING_API_KEY`；`LIUSHA_POSTGRES_DSN` → `LIUSHA_POSTGRES_URL`；`LIUSHA_REDIS_ADDR` +
  `LIUSHA_REDIS_PASSWORD` → `LIUSHA_REDIS_URL`。`LIUSHA_ENV`、`LIUSHA_INSTANCE` 删除（日志格式改
  `log.format`；实例名固定为「进程号@主机名」）。
- **LLM 种子删除**：`config.yaml` 不再声明 provider，LLM 只在控制台「模型」页接入。原先靠环境
  变量取密钥的 provider（由种子导入、未在页面上填过密钥）升级后显示「未设置密钥」，在页面上重新填写
  一次即可；对应的环境变量可以删掉。
- **MITM 根证书**移到 `<data_dir>/certs`：二进制部署原在 `~/.liusha`，把其中的 `cacert.pem` /
  `cakey.pem` 移过去即可沿用已信任的 CA（否则启动时生成新 CA，客户端需重新信任）；多镜像原在
  `${LIUSHA_DATA_DIR}/proxy-certs`（原 `HOST_DATA_DIR`），改名为 `certs`。

**二进制**

- `setup` 子命令已删除，`.env` 由压缩包里的 `.env.example` 复制填写；原先 setup 生成的 `liusha.env`
  按上面的改名改写后另存为 `.env`（`mv liusha.env .env`），服务定义里的路径同步改。

**单镜像**

- 改为与多镜像相同的 `.env`（`docker run --env-file .env`），不再在容器里生成密钥。把原来
  `/data/secrets` 下的值抄进 `.env`：`llm_key.secret` → `LIUSHA_LLM_ENCRYPTION_KEY`（**必须沿用**，
  否则已保存的 LLM 密钥无法解密）、`sandbox.token` → `LIUSHA_SANDBOX_TOKEN`、`redis.password` →
  `LIUSHA_REDIS_PASSWORD`、`admin.initial_password` → `LIUSHA_ADMIN_INITIAL_PASSWORD`；
  `LIUSHA_POSTGRES_PASSWORD` 新生成一个（内置 PostgreSQL 改为凭密码连接，启动时按它设定）。确认能正常登录与调用 LLM 后可删除
  `/data/secrets`。
- 运行命令加上配置文件挂载 `--mount type=bind,src=$HOME/data/liusha/config.yaml,dst=/data/config.yaml,readonly`
  与 `--env-file .env`；监听段按 `.env` 的 `LIUSHA_SANDBOX_LISTENER_PORTS` 发布（原先 `-e` 传入的同名
  变量改写进 `.env`）；回连地址改在 `config.yaml` 的 `sandbox.callback_host`。

**多镜像**

- `.env` 改名（值不变）：

  | 原变量 | 新变量 |
  |---|---|
  | `POSTGRES_PASSWORD` / `REDIS_PASSWORD` | `LIUSHA_POSTGRES_PASSWORD` / `LIUSHA_REDIS_PASSWORD` |
  | `LIUSHA_LLM_KEY_SECRET` | `LIUSHA_LLM_ENCRYPTION_KEY` |
  | `JINA_API_KEY` | `LIUSHA_EMBEDDING_API_KEY` |
  | `HOST_DATA_DIR` | `LIUSHA_DATA_DIR` |
  | `NGINX_HOST_PORT` | `LIUSHA_CONSOLE_HOST_PORT` |
  | `PROXY_HOST_PORT` / `SANDBOX_HOST_PORT` / `POSTGRES_HOST_PORT` / `REDIS_HOST_PORT` | 各加 `LIUSHA_` 前缀 |

- `LIUSHA_SANDBOX_LISTENER_PORTS` 现为必填（取消注释，写定对外监听段）。
- `API_HOST_PORT` 删除：api 不再映射到宿主，控制台与 API 一律经 nginx（`LIUSHA_CONSOLE_HOST_PORT`）访问。
- `LIUSHA_SANDBOX_CALLBACK_HOST`、`LIUSHA_API_COOKIE_SECURE`、`LIUSHA_SANDBOX_WORKSPACE_RETENTION_DAYS`
  改到 `config.yaml`（`sandbox.callback_host`、`api.cookie_secure`、`sandbox.workspace_retention_days`）。
- `${LIUSHA_DATA_DIR}/proxy-certs` 改名为 `certs`。

## 从 0.9 升级

跨多个版本升级时按版本顺序依次执行各节；本节的命令按 0.10 当时的形态写。

0.10 把五个程序合并为 `liusha`，沙盒改为常驻服务，镜像只发布 `ghcr.io/v3teran/liusha`。

**多镜像**

1. 备份数据库：`docker exec liusha-postgres pg_dump -U liusha -Fc liusha > liusha.dump`。
2. 检出新版本；`compose.prod.yaml` 与 `--profile full` 不再使用，直接 `docker compose up -d --build`。
3. 修改 `.env`：新增 `LIUSHA_SANDBOX_TOKEN`（必填）；`LIUSHA_COOKIE_SECURE` 改名
   `LIUSHA_API_COOKIE_SECURE`；删除 `LIUSHA_INGEST_TOKEN`；`HOST_WORKSPACE_DIR` 不再使用，
   工作区固定为 `${HOST_DATA_DIR}/workspace`，原先自定义了位置的把目录移过去。
4. `config/config.yaml` 改为 `${HOST_DATA_DIR}/config.yaml`（见上一节）。新的 `config.yaml` 不预置
   GLM provider；已导入数据库的 provider 不受影响，其密钥变量（如 `GLM_API_KEY`）保留在 `.env` 即可。
5. 需要回连时在 `.env` 填 `LIUSHA_SANDBOX_CALLBACK_HOST`；对外监听段缺省改为 `21000-21299`。
6. runner 不再挂载 docker.sock，58590 不再对外发布。旧版 runner 在宿主上拉起的沙盒容器不随
   Docker Compose 删除，手动清掉（它们占着监听段端口）：`docker rm -f $(docker ps -aq --filter name=liusha-sandbox-)`。
   旧镜像 `liusha-api` / `liusha-proxy` / `liusha-runner` / `liusha-nginx` / `liusha-sandbox` 停止更新，可删除。

**单镜像**：数据库从 PostgreSQL 17 升到 18，数据目录不能直接沿用。

```bash
docker exec liusha-single su postgres -c 'pg_dump -p 5432 -Fc liusha' > liusha.dump   # 旧容器导出
docker rm -f liusha-single $(docker ps -aq --filter name=liusha-sandbox-)           # 连同旧版拉起的沙盒容器
mv ~/data/liusha/single/pg ~/data/liusha/single/pg17.bak                            # 其余数据与密钥保留
make single-build
docker run -d --name liusha --stop-timeout 60 -p 50080:8580 -p 58588:8588 -v ~/data/liusha/single:/data liusha-single:local
docker exec -i liusha su postgres -c 'pg_restore -p 5432 --clean --if-exists -d liusha' < liusha.dump
docker restart liusha                                                                 # 启动时迁移到新版本
```

单镜像不再需要 docker.sock 与宿主侧沙盒镜像，端口改为 8580（控制台与 API）、8588（代理）。
数据、管理员账号、已保存的 LLM 密钥（`/data/secrets` 下的密钥沿用）与凭证库都原样保留；确认
无误后可删除 `pg17.bak`。

**漏洞台账（所有形态）**：漏洞改为与坐实它的结果一一对应，启动时的迁移（0230）改写存量，升级前
先备份数据库（二进制部署用 `pg_dump -Fc`）。

- 同一结果的重复记录合并为一条：保留人工处置过的，否则保留最早的，其余删除。
- 旧版按「主机 + 路径 + 方法」去重，同一接口上后坐实的漏洞会被先交付的吞掉；这些漏洞在 runner
  首次启动时自动补进台账（有补交付时日志记「坐实结果补交付完成」及条数）。
- `finding.dedup_key` 列已删除，直接查库的外部脚本改用 `result_node_id`。
