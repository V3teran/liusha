<div align="center">

![流沙](docs/logo.png)

# liusha

[![Release](https://img.shields.io/github/v/release/V3teran/liusha?label=Release)](https://github.com/V3teran/liusha/releases/latest) [![License: AGPL-3.0-only](https://img.shields.io/badge/License-AGPL--3.0--only-blue)](LICENSE) [![CI: main](https://img.shields.io/github/actions/workflow/status/V3teran/liusha/ci.yml?branch=main&label=CI)](https://github.com/V3teran/liusha/actions/workflows/ci.yml?query=branch%3Amain) [![Go 最低版本](https://img.shields.io/github/go-mod/go-version/V3teran/liusha?label=Go)](go.mod) [![React 依赖版本](https://img.shields.io/github/package-json/dependency-version/V3teran/liusha/react?filename=web%2Fpackage.json&label=React&color=087ea4)](web/package.json) [![Linux、macOS、Windows](https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey)](#部署)

[设计思路](#设计思路) · [部署](#部署) · [升级](#升级) · [许可证](#许可证)

</div>

> 仅用于授权的安全研究与学习。使用者须遵守所在地法律并自行承担责任，作者不对滥用负责。

## 设计思路

liusha 的核心是一套**领域中立的探索引擎**。四个智能体围绕同一张探索图协作，共用一套自研智能体开发框架（ADK）。引擎负责组织工作、记录证据和修订计划。具体用什么工具、按什么标准检验假设，由任务所属的领域决定。

<p align="center"><img src="docs/architecture.svg" alt="四个智能体在探索图上共享任务状态，通过事件通知彼此。运行协调器管理整轮运行，自研 ADK 支持单个智能体的推理和工具调用。人通过工作群、约束和审批参与任务。" width="720"></p>

**目标 → 假设 → 验证 → 结果**

同一个现象可能有几种解释。liusha 借鉴了科学研究中检验假设的思路，把观察到的事实和对事实的解释分开记录。执行者提出假设时，要说明如何检验、凭什么判断它成立。评估者负责验证，只有确认成立的假设才成为结果。

如果证据推翻了假设，评估者将它记为「已证伪」。如果验证请求被驳回，检验没能进行，则记为「无定论」。两者的区别在于，后一种情况下，原来的解释仍有可能成立。

**四个智能体如何协作**

规划者把下一步要做的事写入探索图，通知执行者领取。评估者完成验证后，也会通知规划者重新审视计划。事件通知让相关角色及时响应，任务进展以探索图为准。即使错过通知，智能体也能在下次检查时从图上找到待办的工作。

几条线索可以并行推进。评估者还在检验一个假设时，执行者可以跟进另一条线索。监察者关注整个任务，发现工作重复或偏离目标时可以要求重新规划，也参与收尾复核。

运行协调器负责启动和停止四个智能体、监视任务状态，并判断本轮工作何时结束。即使规划者暂时没有新安排，只要图上还有动作、假设或线索待处理，就不能据此判定任务完成。如果只剩审批，任务会停下来等人决定。

**单个智能体如何工作**

整项任务围绕探索图推进，单个智能体则通过 ADK 的推理循环（ReAct）完成手头的工作。模型可以多次调用工具，根据返回的信息决定下一步。对有输出格式要求的任务，ADK 会按角色提供的规则检查最终答复。

ADK 负责模型路由、工具调用和上下文管理，并将推理步骤和模型用量交给上层记录。四个角色还共用 ADK 提供的图存储和消息校验机制。

以人工审批为例，执行者遇到需要批准的操作时，ADK 生成检查点，探索图将它和审批请求一起保存。批准后，执行者可以从断点继续。

**工作群与探索图**

工作群按时间记录讨论和进展，探索图把相关的目标、动作、观察和结果连起来。几条线索交替推进时，沿着一项结果往回看，就能找到最初的假设和验证依据。

群里可以直接引用图上的记录，请负责的成员解释当时的判断。公开讨论不会改变任务。要调整计划，可以另行补充要求或请求复核。约束说明工作范围，审批规则指定哪些操作必须先征得人的同意。

**当前状态与历史记录**

制定计划要看最新证据，回顾一次决策则要看当时掌握了什么。更正事实时，liusha 保留原文，另行标注更正理由和依据。任务每次结束时，系统都会单独记录结束原因、未完成的工作和异议。日后续接任务，上次的结束记录保持不变。

跨任务复用的经验保存在知识库里。每条经验可以追溯到来源，后续哪些动作采用了它、有没有取得进展，也有记录。过去的经验可以帮助选择方向，不能代替本次任务的验证。

**在渗透测试中的应用**

场景和技能提供渗透测试的专业知识，具体工具、验证方法和结果交付方式通过扩展接入。例如，探索图记录一项结果来自哪个假设，产品层负责把确认的发现写入漏洞台账。调整台账的分类和处置规则，不需要修改四个智能体、探索图或 ADK。

## 部署

三种部署方式的主要区别是工具在哪个环境中运行，以及它能接触哪些数据。需要将工具与平台数据隔离时，建议选择多镜像部署。

| 部署方式 | PostgreSQL 与 Redis | 工具运行环境 |
| --- | --- | --- |
| 二进制 | 自备 | 直接在本机运行，权限与运行账户相同 |
| 单镜像 | 容器内置 | 与平台和数据库共用一个容器，可访问平台数据目录 |
| 多镜像 | 分别运行在独立容器中 | 沙盒使用独立容器，不挂载数据库目录 |

三种方式共用一套配置模板。`config.yaml` 保存程序配置，`.env` 保存密钥和部署参数。请限制 `.env` 的读取权限，不要将它提交到仓库。配置项和数据目录见[部署手册](deployments/README.md#配置文件与-env)。

### 二进制

需要 PostgreSQL 17 或更高版本（含 pgvector）和 Redis。建议使用独立的低权限账户运行 liusha。

Linux：

```bash
VERSION=0.23.1  # x-release-please-version
curl -fLO https://github.com/V3teran/liusha/releases/download/v${VERSION}/liusha_${VERSION}_linux_amd64.tar.gz
tar -xzf liusha_${VERSION}_linux_amd64.tar.gz && cd liusha_${VERSION}_linux_amd64
cp .env.example .env && chmod 600 .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
./liusha serve -env-file .env            # 启动时自动迁移数据库
```

macOS 下载 `darwin_arm64`（Intel 机型 `darwin_amd64`），步骤一样。

Windows 需要先装 Git for Windows（智能体的命令按 sh 执行）：

```powershell
$VERSION = "0.23.1"  # x-release-please-version
Invoke-WebRequest -OutFile liusha.zip "https://github.com/V3teran/liusha/releases/download/v$VERSION/liusha_${VERSION}_windows_amd64.zip"
Expand-Archive liusha.zip .; cd "liusha_${VERSION}_windows_amd64"
Copy-Item .env.example .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
.\liusha.exe serve -env-file .env
```

打开 `http://<主机>:8580`，用户名 admin，密码是 `.env` 里的 `LIUSHA_ADMIN_INITIAL_PASSWORD`。想开机自启、在后台运行，见[这里](deployments/README.md#二进制)。

### 单镜像

```bash
git clone --branch v0.23.1 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
make single-build
cp .env.example .env    # 填密钥
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
make single-run
```

### 多镜像

```bash
git clone --branch v0.23.1 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
cp .env.example .env    # 填密钥
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
docker compose up -d --build
```

两种镜像方式第一次都要在本地构建沙盒镜像（Kali 加一套工具），比较慢。控制台在 `http://<主机>:50080`。

## 升级

升级前先阅读[版本说明](https://github.com/V3teran/liusha/releases)和[部署手册](deployments/README.md)中对应的升级说明，核对新版配置项，并备份数据库、`config.yaml` 和 `.env`。含密钥的备份应加密保存。

**换回旧版程序不会撤销数据库迁移。** 升级时会自动执行迁移，回退前请确认旧版本与当前数据结构兼容。

- 二进制：换成新版本的 `liusha`（Windows 是 `liusha.exe`），重启。
- 单镜像：检出新版本，重新 `make single-build`，删掉旧容器，用同一个数据目录重新运行。
- 多镜像：`git fetch --tags && git checkout vX.Y.Z && docker compose pull && docker compose up -d --build`。

## 许可证

除另有声明外，liusha 自有的代码、文档和资源均采用 [GNU Affero General Public License 第 3 版](LICENSE)（`AGPL-3.0-only`）。

AGPL 允许商业使用。若修改 liusha 并通过网络提供服务，须向所有与修改版远程交互的用户提供显著的入口，供其免费获取该版本的对应源码。详见许可证第 13 条。

历史版本沿用发布时的许可：v0.6.2 及更早版本为 MIT，v0.7.0 至 v0.23.1 为 Apache License 2.0。第三方组件按各自的许可证分发，详见发布包中的 `THIRD_PARTY_NOTICES`。

Copyright 2026 V3teran
