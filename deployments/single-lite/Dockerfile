#（无 syntax= 指令：仅用基础语法，内置 BuildKit 前端足够）
# liusha 精简单镜像（测评用）：一个容器运行全部——PostgreSQL 19（pgvector）+ Redis + liusha serve
# （含沙盒）+ TSecBench 跑分适配器。以精简沙盒镜像为底（工具都在其中），先构建它：
#
#   docker build --platform linux/amd64 -t liusha-sandbox:lite -f deployments/sandbox-lite/Dockerfile .
#   docker build --platform linux/amd64 -t liusha-single:lite -f deployments/single-lite/Dockerfile .
#
# 两种用法（入口脚本按环境变量区分）：
#   - 托管评测：平台注入 BENCHMARK_TOKEN、BENCHMARK_BASE_URL 与模型配置（LIUSHA_TSB_LLM_*），
#     容器启动后自举配置与密钥、接好模型、自动开始解题。
#   - 普通部署：与现有单镜像（deployments/single）一致——配置文件由部署方只读挂载为
#     /data/config.yaml，密钥由 .env 传入，缺了不启动。
#
# 沙盒镜像里的 liusha 只跑 sandbox 子命令、不编入前端；这里另行构建编入前端的 liusha 覆盖它。
# 进程托管见 entrypoint.sh；数据（库、队列、工作区、日志、证书）都在 /data。
ARG SANDBOX_IMAGE=liusha-sandbox:lite

# ── 前端：web/ → web/dist ──
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
RUN corepack enable
# CI=true：无 TTY 时 pnpm 不再尝试交互确认。
ENV CI=true
WORKDIR /web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml web/.npmrc ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build
COPY scripts/release/web-notices.mjs /tmp/web-notices.mjs
RUN node /tmp/web-notices.mjs /web > /web/THIRD_PARTY_WEB

# ── liusha：带 webdist toolslite 标签编入前端；另编 TSecBench 适配器 ──
# toolslite 让内置工具清单只取精简档子集，与底座镜像实际装的一致。
# Go 取最新稳定版（理由见仓库根 Dockerfile）。
FROM --platform=$BUILDPLATFORM golang:alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY . .
COPY --from=web /web/dist ./web/dist
COPY --from=web /web/THIRD_PARTY_WEB /tmp/THIRD_PARTY_WEB
ENV CGO_ENABLED=0
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=vendor -trimpath -tags "webdist toolslite" \
      -ldflags "-s -w -X main.version=${VERSION}" -o /out/liusha ./cmd/liusha \
 && GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=vendor -trimpath -ldflags "-s -w" -o /out/tsecbench ./cmd/tsecbench \
 && go run -mod=vendor ./scripts/release/notices -binary /out/liusha -web /tmp/THIRD_PARTY_WEB > /out/THIRD_PARTY_NOTICES

FROM ${SANDBOX_IMAGE}

# PostgreSQL 主版本显式钉住：数据目录跨主版本不兼容，发行版升级主版本时宁可构建失败也不
# 静默换版本（Kali 滚动发行版里 pgvector 只跟着最新的主版本走：2027-01 起只有
# postgresql-19-pgvector，没有 postgresql-18-pgvector，所以这一档钉 19；现有单镜像钉的是 18）。
# 新装的包照底座的规矩清文档与翻译。
RUN apt-retry update \
 && apt-retry install -y --no-install-recommends postgresql-19 postgresql-19-pgvector redis-server tini \
 && find /usr/share/doc -type f ! -name copyright -delete \
 && rm -rf /var/lib/apt/lists/* /var/cache/apt/archives/* /usr/share/locale/*

COPY --from=build /out/liusha /usr/local/bin/liusha
COPY --from=build /out/tsecbench /usr/local/bin/tsecbench
LABEL org.opencontainers.image.licenses="AGPL-3.0-only"
COPY LICENSE /usr/share/doc/liusha/
COPY internal/config/config.yaml /usr/share/doc/liusha/
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/liusha/
COPY deployments/single-lite/entrypoint.sh /usr/local/bin/liusha-single-lite
RUN chmod +x /usr/local/bin/liusha-single-lite

# 数据目录即 /data；沙盒只供同容器的 runner 调用：收回到回环（沙盒镜像默认监听全部网卡）。
ENV LIUSHA_CONFIG=/data/config.yaml \
    LIUSHA_DATA_DIR=/data \
    LIUSHA_SANDBOX_LISTEN_ADDR=127.0.0.1:8591

VOLUME ["/data"]
# 8580 控制台与 API；8588 MITM 代理；对外监听段（.env 的 LIUSHA_SANDBOX_LISTENER_PORTS）按同号 -p 发布
EXPOSE 8580 8588
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/liusha-single-lite"]
CMD []
