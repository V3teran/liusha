<div align="center">

![流沙](docs/logo.png)

# liusha

[![Release](https://img.shields.io/github/v/release/V3teran/liusha?label=Release)](https://github.com/V3teran/liusha/releases/latest) [![License: AGPL-3.0-only](https://img.shields.io/badge/License-AGPL--3.0--only-blue)](LICENSE) [![CI: main](https://img.shields.io/github/actions/workflow/status/V3teran/liusha/ci.yml?branch=main&label=CI)](https://github.com/V3teran/liusha/actions/workflows/ci.yml?query=branch%3Amain) [![Go 最低版本](https://img.shields.io/github/go-mod/go-version/V3teran/liusha?label=Go)](go.mod) [![React 依赖版本](https://img.shields.io/github/package-json/dependency-version/V3teran/liusha/react?filename=web%2Fpackage.json&label=React&color=087ea4)](web/package.json) [![Linux、macOS、Windows](https://img.shields.io/badge/Platform-Linux%20%7C%20macOS%20%7C%20Windows-lightgrey)](#部署)

[设计思路](#设计思路) · [部署](#部署) · [升级](#升级) · [许可证](#许可证)

</div>

> 仅用于授权的安全研究与学习。使用者须遵守所在地法律并自行承担责任，作者不对滥用负责。

## 设计思路

liusha 的核心是一套**领域中立的探索引擎**。四个智能体围绕同一张探索图协作，共用自研的智能体开发框架（ADK）。

模型会犯错。设计 liusha 时，我更关心的是：**一个错误的判断，能在系统里走多远？**

在一个会自主规划的系统里，一句未经验证的推测可能成为下一步的依据。其他智能体据此安排工作，后来的总结又把它写成经验。等到下一个任务读到这条经验时，当初那点不确定性可能已经消失了。

liusha 借鉴了科学研究中检验假设的思路：**目标 → 假设 → 验证 → 结果**。这条线描述的是一项结论如何成立。整项任务可以同时沿多个方向推进，验证的结果又会改变接下来的计划。

### 证据能支持什么结论

liusha 目前把这套引擎用于自动化渗透测试。假设在一次授权的文档权限审查中，报告里出现了这样一句话：

> 只读成员可以看到「编辑」按钮，因此可以修改文档。

我会在「因此」这里停下来。前半句描述了界面上看到的现象，后半句却在断言系统允许保存修改。即使四个智能体读完这句话都表示赞同，证据也没有多出一份。

在 liusha 里，「按钮可见」记作**事实**，「只读成员可以通过这个按钮保存修改」记作**假设**。提出假设时要说明如何检验、凭什么判断它成立。验证针对的是后一句：

- **已坐实**：有证据表明修改确实保存了，这项结论才成为正式结果。
- **已证伪**：系统按权限拒绝了保存。被推翻的是假设，按钮可见的事实仍然成立。
- **无定论**：例如，验证所需的操作没有获批。没有机会检验，不能写成检验后没有发现问题。

我把引擎和应用的边界划在这里：引擎要求一项结论有可追溯的验证依据，具体什么证据足以证明修改生效，要结合被测系统来判断。

在 liusha 中，场景和技能提供渗透测试的专业知识，[运行器](internal/runner/cognition.go)接入专用工具和验证方法，并将确认的发现交给漏洞台账。换一个领域，四个角色的协作机制可以保留，专业知识、验证标准和交付方式仍要重新设计。

### 为什么分成四个角色

步骤固定、验收条件明确时，我会优先选预先编排的工作流。它容易测试，成本也容易估算。短任务交给单个智能体，还能省去交接。即便需要并行，也可以由一个主管分派工作，再汇总各方的答复。

但如果同一个主管既制定计划，又验收所有结论，还决定何时结束，它最初对目标的误解就可能贯穿始终。liusha 把复核分成了两个层次：一项判断能不能成为正式结果？一个方向还值不值得继续？

**执行者与评估者。** 执行者领取动作，记录观察并提出假设。它不能把自己的推测直接写成正式结果。评估者要对照任务目标和证据，另行作出判定。这两个角色可以使用同一个模型。职责分开了，判断上的偏差仍可能相同。

**规划者与监察者。** 规划者根据新证据安排下一步，也决定哪些线索不再跟进。监察者检查工作是否重复、是否偏离目标，可以否决不合适的动作或要求重新规划，但不接管计划，也不能否决用户直接指派的动作。

评估者还在核验一条假设时，执行者可以跟进另一条线索。并行能减少彼此等待的时间，却省不掉额外的模型调用和协调成本。四个角色是一种职责划分，不能据此推断四个智能体一定比一个更快或更准确。

### 为什么用图来组织探索过程

几条线索同时推进时，时间线上前后相邻的两条消息，可能只是两个动作恰好在同一秒结束。只靠对话历史，接手的智能体得重新推断哪条观察来自哪个动作。给每个动作加上「待办」「完成」这样的状态，可以看出还有多少工作，却仍然看不出它们之间的关系。

我希望这些关系在工作发生时就被记录下来。**探索图**把目标、动作、观察和结果连起来。事实和假设都属于观察。从结果往回看，可以追到最初的假设和产生它的动作；从线索往后看，可以查到哪些动作跟进过它，又带回了什么。

再回到文档权限的例子。假如后来查明，当时使用的账号其实有编辑权限，这次错的就是前提。直接改掉原文，过去的计划会变得难以解释；只在群里补一句，旧记录又可能继续被用作依据。

因此，规划者[更正事实](internal/explorationgraph/fact_correction.go)时要给出理由，并引用同一任务中更晚的事实或已坐实的结果。待验证的假设不能作为更正依据。原文和更正保存在一起，后续规划用的是新证据，回看旧计划时也找得到当初的依据。

把关系写进图里，也意味着程序要负责维护它们。比如，一次验证中断后，另一轮运行接手了同一条假设。这时只检查假设是否仍在「验证中」就会出错：新旧两轮看到的状态是一样的。liusha 在[写入判定时](internal/explorationgraph/settle_hypothesis.go)还要核对认领它的是哪一轮，拒绝旧一轮迟到的判定。

### 自研 ADK 的取舍

探索图保存了整项任务的进展，却不足以恢复一个智能体刚做到一半的工作。一个动作可能包含多次模型判断和工具调用，模型每次读完工具返回的信息，再决定下一步。这是单个角色的 ReAct 循环。

如果只需要接入模型、调用工具，现成框架可以省去不少维护工作。我更在意的是一些看似很小、却会改变系统行为的决定。比如，某个操作需要等人审批，**恢复时哪些信息应该保留，哪些必须重新读取？**

从头再做，可能重复已经完成的操作。把上下文原样恢复，又可能沿用等待期间已经改变的约束。因此，ADK 在[断点](internal/framework/runtime/suspend.go)里保存这轮推理的对话和待处理的调用，特意不保存旧的系统提示词。恢复时，程序按当前约束重新组装提示词，把获批操作的执行结果或驳回理由放回原来那一步。

现成框架也可以扩展。自研的取舍在于，liusha 能直接定义并测试这套恢复规则，也就得自己长期维护模型适配、上下文管理和断点格式。至于什么操作需要审批、由谁决定，仍然留给应用处理。

### 讨论、指令和授权

如果每一步都等人确认，智能体很难连续工作。如果人只能在读报告时提出异议，纠正一次误解的代价又太高。我希望人随时能问一句「为什么」，而不必担心这一问会让系统再做一次。

你可以先和助手讨论目标。下发任务后，四个工作智能体加入原来的会话，组成**工作群**。助手仍负责问答。手动创建、定时下发和代理流量触发的任务，也各有自己的工作群。

比如，你在「公开讨论」里引用那条观察，点名问评估者：「有保存成功的证据吗？」这是请它解释判断，没有授权它再做一次修改。

要补充要求，可以选择「任务 / 自动识别」，由系统区分提问和指令。你也可以直接调整目标、指派动作、暂停或停止任务。

即使是正式指令，也不等于批准了执行过程中的每一项操作。**约束**向智能体说明工作范围，**审批规则**在执行前拦下需要人决定的操作。相关工作等待审批时，其他工作仍可继续。需要强制隔离的资源，仍要靠系统权限和网络策略保护。

### 有分歧时，任务能不能结束

开放式探索很难证明所有可能性都已穷尽。让规划者独自决定何时结束，容易忽略计划本身的盲点。要求所有角色达成一致，又可能为了消除分歧而反复讨论，手上却没有多出任何证据。

我认为，异议应该有机会改变计划，但不该拥有无限期的否决权。规划者提出收尾时，监察者对某一事项的首次异议会阻止这次收尾。规划者可以安排新的工作，也可以回应异议，说明为什么仍然建议结束。[再次复核](internal/planner/closing_review.go)后双方仍有分歧，系统允许保留异议结束任务。

是否还有工作没做完，则由[运行协调器](internal/coordinator/ruling.go)检查探索图。还有动作在执行、假设待验证或线索待跟进，就不能按「规划收敛」结束。只剩审批时，任务停下来等人决定。

**工作为什么停下，与目标实现了多少，是两个问题。** 动作预算用尽时，任务也会显示为「已完成」。因此，任务详情中的「历次结束记录」会分别保留每次的结束原因、未完成事项和异议。即使后来续接任务、补齐了证据，仍能查到上一次停下时有哪些问题没有答案。

### 哪些经验值得带到下一次任务里

一条经验被检索到十次，可能只是因为它和问题的措辞相近。我更想知道，哪些动作真正采用了它，后来有没有得到新的信息。

liusha 把知识库里的经验和采用它的动作关联起来。[统计采用结果](internal/distill/materials.go)时，动作虽然做完却没有实质产出，不算成功；因为人没有批准而没能尝试，也不算技术失败。即便动作有了产出，这条记录也只能说明工作取得了进展，不能证明进展是那条经验带来的。

回到那份权限审查报告。哪怕上一次已经证实只读成员可以修改文档，我希望下一次任务带走的经验也是「把界面展示的操作和系统实际授予的权限分开判断」。经验可以复用，结论不能照搬。换一个系统，就得重新拿出证据。

## 部署

liusha 用同一个程序提供控制台与 API、流量代理、任务运行器和沙盒。选择部署方式时，先看**工具在哪里运行、能接触哪些数据**。

- **[二进制](#二进制)**：工具使用本机运行账户的权限。PostgreSQL 和 Redis 由你提供。
- **[单镜像](#单镜像)**：工具、平台和数据库共用一个容器，工具可以访问平台数据目录。
- **[多镜像](#多镜像)**：沙盒、PostgreSQL 和 Redis 各自运行在独立容器中。沙盒不挂载数据库目录。

需要将工具与数据库分开运行时，建议选**多镜像**。多个任务仍可能共用一个沙盒，沙盒能访问挂载的工作区、日志和只读配置。请按实际需要限制文件权限和网络访问。

> **首次部署前**：只允许受信设备访问控制台和[代理](deployments/README.md#代理)。代理不验证客户端身份，不要向公网开放。沙盒服务端口和令牌只供内部组件使用。

三种方式共用两份模板。用同版本的 [`config.yaml`](internal/config/config.yaml) 配置程序，按 [`.env.example`](.env.example) 创建 `.env`，填写共用密钥和所选方式的必填项。限制 `.env` 的读取权限，不要提交到仓库。文件位置见[配置与数据目录](deployments/README.md#配置文件与-env)。

下面的示例只适用于**首次安装**。请分步执行，复制模板后先编辑 `.env`，再启动服务。已有部署请看[升级](#升级)，不要用模板覆盖现有配置。

### 二进制

[发布页](https://github.com/V3teran/liusha/releases/latest)提供 Linux、macOS、Windows 的 amd64 和 arm64 压缩包，已包含控制台。需自备 PostgreSQL 17+（含 pgvector）、Redis 和 POSIX `sh`。请使用专用的低权限账户运行。

<details>
<summary>Linux / macOS</summary>

以下以 Linux amd64 为例。其他平台请下载对应的压缩包，解压后在程序目录中完成配置。二进制不会自动读取 `.env`。

```bash
VERSION=0.23.2  # x-release-please-version
curl -fLO https://github.com/V3teran/liusha/releases/download/v${VERSION}/liusha_${VERSION}_linux_amd64.tar.gz
tar -xzf liusha_${VERSION}_linux_amd64.tar.gz && cd liusha_${VERSION}_linux_amd64
cp .env.example .env && chmod 600 .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
./liusha serve -env-file .env            # 启动时自动迁移数据库
```

macOS 的 Apple 芯片机型选 `darwin_arm64`，Intel 机型选 `darwin_amd64`。后台运行见 [Linux 服务](deployments/README.md#linux)和 [macOS 服务](deployments/README.md#macos)。

</details>

<details>
<summary>Windows</summary>

以下以 Windows amd64 为例。Git for Windows 可以提供所需的 `sh`。

```powershell
$VERSION = "0.23.2"  # x-release-please-version
Invoke-WebRequest -OutFile liusha.zip "https://github.com/V3teran/liusha/releases/download/v$VERSION/liusha_${VERSION}_windows_amd64.zip"
Expand-Archive liusha.zip .; cd "liusha_${VERSION}_windows_amd64"
Copy-Item .env.example .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
.\liusha.exe serve -env-file .env
```

后台运行见 [Windows 服务](deployments/README.md#windows)。

</details>

### 单镜像

需要 Docker 和 Make。单镜像以本地构建的沙盒镜像为基础，内置 PostgreSQL 和 Redis。持久数据保存在宿主机上，详见[单镜像的数据目录和端口](deployments/README.md#单镜像)。

<details>
<summary>构建并启动单镜像</summary>

```bash
git clone --branch v0.23.2 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
make single-build
cp .env.example .env    # 填写共用密钥和容器部署必填项
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
make single-run
```

</details>

### 多镜像

使用 Docker Compose 分开运行各组件。主程序使用已发布的镜像，沙盒镜像由本地构建。完整布局见[多镜像部署](deployments/README.md#多镜像)，需要扩展运行器时见[多副本](deployments/README.md#多副本)。

<details>
<summary>使用 Docker Compose 启动</summary>

```bash
git clone --branch v0.23.2 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
cp .env.example .env    # 填写共用密钥和容器部署必填项
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
docker compose up -d --build
```

</details>

### 首次登录

控制台默认地址：二进制为 `http://<主机>:8580`，两种容器部署为 `http://<主机>:50080`。

1. **修改初始密码。** 用 `admin` 和 `.env` 中的 `LIUSHA_ADMIN_INITIAL_PASSWORD` 登录，在账户菜单中修改密码。该变量只在创建管理员时生效，之后修改它不会重置密码。
2. **检查模型配置。** 在「配置 → 模型」中确认对话模型和模型池可用。没有单独指定模型池的角色共用缺省池，不需要为四个角色准备四个模型。
3. **核对授权范围。** 在「配置 → 约束」中写明范围，在「配置 → 审批规则」中检查并启用所需规则。**内置审批规则默认停用**，文字约束不能代替系统权限和网络隔离。

## 升级

**换回旧程序不会撤销数据库迁移。** 二进制和单镜像在启动时自动迁移，多镜像由独立的迁移服务完成。请在新版首次启动前做好恢复准备。

1. **核对变更。** 阅读[发布说明](https://github.com/V3teran/liusha/releases)和[部署手册](deployments/README.md)中对应版本的升级说明。对照新版模板检查 `config.yaml` 和 `.env` 中新增、改名或删除的项。
2. **备份并验证。** 暂停写入，备份 PostgreSQL、Redis、任务文件、附件、代理证书及私钥、配置和密钥。加密保存敏感备份并验证能否恢复。务必保留原来的 `LIUSHA_LLM_ENCRYPTION_KEY`，否则无法解密已保存的模型密钥。
3. **更新程序。** 二进制部署替换可执行文件。单镜像需要重新构建，复用数据目录前先核对 PostgreSQL 主版本。多镜像更新主程序镜像，按发布说明判断是否需要重建沙盒镜像。
4. **检查结果。** 确认迁移成功，在控制台「概览」查看组件状态。若需回退且旧程序与当前数据库不兼容，请一并恢复升级前的程序、配置和数据。

## 许可证

自 v0.23.2 起，除另有声明外，liusha 自有的代码、文档和资源均采用 [GNU Affero General Public License 第 3 版](LICENSE)（`AGPL-3.0-only`）。

**允许商业使用。** 如果你修改了 liusha，并让用户通过网络与修改版交互，须在显著位置向所有这些用户提供免费获取该版本对应源码的途径。具体义务以许可证全文为准，网络交互条款见第 13 条。

历史版本沿用发布时的许可：v0.6.2 及以前为 MIT，v0.7.0 至 v0.23.1 为 Apache License 2.0。第三方组件遵循各自的许可证，声明见发布包中的 `THIRD_PARTY_NOTICES`。

Copyright 2026 V3teran
