# liusha

几个 AI 智能体分工协作的自动化渗透测试平台：给它一个授权的目标，它自己规划要做什么、动手执行、复现验证，把坐实的漏洞记进台账。整个过程在控制台里看得到，要先问人的操作会停下来等你批准。

> 仅用于授权的安全研究与学习。使用者须遵守所在地法律并自行承担责任，作者不对滥用负责。

## 部署

三种方式选一种。都需要两份文件：`config.yaml`（配置）和 `.env`（密钥，从 `.env.example` 复制）。细节见 [deployments/README.md](deployments/README.md)。

### 二进制

需要自己准备 PostgreSQL 17+（带 pgvector 扩展）和 Redis，渗透工具装在本机。Linux：

```bash
VERSION=0.19.0  # x-release-please-version
curl -fLO https://github.com/V3teran/liusha/releases/download/v${VERSION}/liusha_${VERSION}_linux_amd64.tar.gz
tar -xzf liusha_${VERSION}_linux_amd64.tar.gz && cd liusha_${VERSION}_linux_amd64
cp .env.example .env && chmod 600 .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
./liusha serve -env-file .env            # 启动时自动迁移数据库
```

macOS 下载 `darwin_arm64`（Intel 机型 `darwin_amd64`），步骤一样。

Windows 需要先装 Git for Windows（智能体的命令按 sh 执行）：

```powershell
$VERSION = "0.19.0"  # x-release-please-version
Invoke-WebRequest -OutFile liusha.zip "https://github.com/V3teran/liusha/releases/download/v$VERSION/liusha_${VERSION}_windows_amd64.zip"
Expand-Archive liusha.zip .; cd "liusha_${VERSION}_windows_amd64"
Copy-Item .env.example .env   # 填密钥和 LIUSHA_POSTGRES_URL、LIUSHA_REDIS_URL
.\liusha.exe serve -env-file .env
```

打开 `http://<主机>:8580`，用户名 admin，密码是 `.env` 里的 `LIUSHA_ADMIN_INITIAL_PASSWORD`。想开机自启、在后台运行，见[这里](deployments/README.md#二进制)。

### 单镜像

```bash
git clone --branch v0.19.0 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
make single-build
cp .env.example .env    # 填密钥
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
make single-run
```

### 多镜像

```bash
git clone --branch v0.19.0 https://github.com/V3teran/liusha.git && cd liusha  # x-release-please-version
cp .env.example .env    # 填密钥
mkdir -p ~/data/liusha && cp internal/config/config.yaml ~/data/liusha/
docker compose up -d --build
```

两种镜像方式第一次都要在本地构建沙盒镜像（Kali 加一套工具），比较慢。控制台在 `http://<主机>:50080`。

## 升级

先备份数据库：数据库迁移在启动时自动执行，只能往前不能回退。

- 二进制：换成新版本的 `liusha`（Windows 是 `liusha.exe`），重启。
- 单镜像：检出新版本，重新 `make single-build`，删掉旧容器，用同一个数据目录重新运行。
- 多镜像：`git fetch --tags && git checkout vX.Y.Z && docker compose pull && docker compose up -d --build`。

每个版本要手动处理的事见 [deployments/README.md](deployments/README.md) 里的「从 x 升级」各节；各版本的改动见 [Releases](https://github.com/V3teran/liusha/releases)。

## 许可证

[Apache License 2.0](LICENSE)：可以自由使用、修改、分发和商用，再分发时附上许可证并说明改了什么。v0.6.2 及更早的版本仍按 MIT 许可证。发布包里的 THIRD_PARTY_NOTICES 列出了第三方组件的声明。

Copyright 2026 V3teran
