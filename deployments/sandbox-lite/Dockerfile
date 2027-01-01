#（无 syntax= 指令：仅用基础语法，内置 BuildKit 前端足够）
# liusha 精简沙盒镜像：测评用的精简档。只装工具清单（internal/tools/manifest/tools.yaml）里带
# lite 标记的工具，装进镜像的 liusha 也按精简档构建（toolslite 标签，沙盒的探测名单因此与这里
# 装的一致）。精简单镜像（deployments/single-lite）以它为底。
#
# 与全量镜像（deployments/sandbox/Dockerfile）的差别只有两处：装的工具少、每层清掉构建残留。
# 底座、apt 源、安装方式与版本都取全量镜像的同一套，工具层的写法可以直接对照它。
#
# 只构建 amd64：测评平台是 amd64，个别工具的官方发布件只有 x86_64 版本。
#
# 层次：liusha 编译 → 底座 → JDK → 工具链（maven、uv，只用来构建 ysomap 与 SSRFmap 的依赖，
# 产物拷进最终阶段）→ 最终阶段（工具层，按安装方式分层，每层末尾强制验证）。
# liusha 放在最后：改代码只重建最后一层，工具层全部命中缓存。
#
# 以 root 运行：渗透工具大量依赖原始套接字、低位端口与系统级安装路径；隔离边界是容器本身。

# ── liusha 编译：构建机原生架构交叉编译，零 QEMU ──
# Go 取最新稳定版（理由见仓库根 Dockerfile）。toolslite 让内置工具清单只取带 lite 标记的子集。
FROM --platform=$BUILDPLATFORM golang:alpine AS liusha
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY . .
ENV CGO_ENABLED=0
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=vendor -trimpath -tags toolslite \
      -ldflags "-s -w -X main.version=${VERSION}" -o /out/liusha ./cmd/liusha

# ── Kali 底座 ──
# 基础镜像按摘要固定（与全量镜像同一个多架构索引的摘要）：Kali 是滚动发行版，latest 标签不断
# 换代，按标签取基础镜像时一换代全部工具层的缓存随之失效。更新底座是有意的一步：取新摘要
# （docker buildx imagetools inspect kalilinux/kali-rolling:latest 的 Digest）替换全量镜像与这里。
FROM kalilinux/kali-rolling@sha256:69a9a33d98a584a537bd0f7144d20c3b6d23f3bafa9ffcf0cadf4c5f186d02ff AS base

ENV DEBIAN_FRONTEND=noninteractive \
    LANG=C.UTF-8 \
    LC_ALL=C.UTF-8 \
    PATH=/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    PIPX_HOME=/opt/pipx \
    PIPX_BIN_DIR=/usr/local/bin \
    PIP_NO_CACHE_DIR=1 \
    PIP_DISABLE_PIP_VERSION_CHECK=1

# apt 失败退避重试（apt-retry，见脚本说明；单镜像以本镜像为底，同样使用）
COPY deployments/sandbox/apt-retry.sh /usr/local/bin/apt-retry

# apt 超时与重试配置（网络抖动不让整层 abort）
RUN printf 'Acquire::Retries "5";\nAcquire::http::Timeout "120";\nAcquire::https::Timeout "120";\n' \
      > /etc/apt/apt.conf.d/80-retries && \
    # 钉官方 CDN（kali.download）：http.kali.org 是重定向器，按地理位置导流到
    # 第三方镜像——个别镜像 TLS 证书损坏/失修时构建随机挂（实测 arm64 构建被
    # 导到证书校验失败的镜像源）。CDN 双架构全量分发，CI 与本地行为一致。
    # 镜像自带的源是 deb822 格式的 kali.sources，必须改写它本身——另写
    # sources.list 只会多出一个源，重定向器照旧生效。用 http：裸镜像没有 CA 证书，
    # https 源无法使用；包的完整性由 apt 的 GPG 签名校验保证，不依赖传输层。
    printf 'Types: deb\nURIs: http://kali.download/kali\nSuites: kali-rolling\nComponents: main contrib non-free non-free-firmware\nSigned-By: /usr/share/keyrings/kali-archive-keyring.gpg\n' \
      > /etc/apt/sources.list.d/kali.sources

ARG TARGETARCH
ENV TARGETARCH=${TARGETARCH}
RUN test "${TARGETARCH}" = amd64 || { echo "精简沙盒镜像只构建 amd64（当前 ${TARGETARCH}）：构建时加 --platform linux/amd64" >&2; exit 1; }

# ══════════════════════════════════════════════════════════════════════════════
# JDK：双 JDK（Temurin 8 + 17）
# ══════════════════════════════════════════════════════════════════════════════
# Java 反序列化工具（ysomap/ysoserial）需要 JDK8，现代目标需要 JDK17
# 默认 java 指向 JDK8（兼容性最广），显式 java17 命令切换
FROM base AS jdk
# 裸镜像里没有 wget 与 CA 证书（全量镜像的 JDK 层排在基础环境层之后，用的是那一层装好的），
# 这里 JDK 排在最前，先补这两样。
RUN set -eux \
 && apt-retry update \
 && apt-retry install -y --no-install-recommends ca-certificates wget \
 && rm -rf /var/lib/apt/lists/*
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/adoptium/temurin8-binaries/releases/download/jdk8u504-b01/OpenJDK8U-jdk_x64_linux_hotspot_8u504b01.tar.gz" \
      -O /tmp/jdk8.tar.gz \
 && mkdir -p /opt/jdk8 \
 && tar -xzf /tmp/jdk8.tar.gz -C /opt/jdk8 --strip-components=1 \
 && rm /tmp/jdk8.tar.gz \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/adoptium/temurin17-binaries/releases/download/jdk-17.0.20.1+1/OpenJDK17U-jdk_x64_linux_hotspot_17.0.20.1_1.tar.gz" \
      -O /tmp/jdk17.tar.gz \
 && mkdir -p /opt/jdk17 \
 && tar -xzf /tmp/jdk17.tar.gz -C /opt/jdk17 --strip-components=1 \
 && rm /tmp/jdk17.tar.gz \
 && for b in java javac keytool jar; do \
      update-alternatives --install "/usr/bin/$b" "$b" "/opt/jdk8/bin/$b" 800; \
      update-alternatives --install "/usr/bin/$b" "$b" "/opt/jdk17/bin/$b" 170; \
      update-alternatives --set "$b" "/opt/jdk8/bin/$b"; \
    done \
 && printf '#!/bin/sh\nexec /opt/jdk8/bin/java "$@"\n' > /usr/local/bin/java8 \
 && printf '#!/bin/sh\nexec /opt/jdk17/bin/java "$@"\n' > /usr/local/bin/java17 \
 && chmod +x /usr/local/bin/java8 /usr/local/bin/java17 \
 && printf 'export JAVA_HOME=/opt/jdk8\n' > /etc/profile.d/java_home.sh

# JAVA_HOME 显式声明：mvn 启动脚本靠它定位 JVM（缺失时不可执行，且各架构基础
# 镜像默认值不一致——amd64 侥幸可用、arm64 失败）。指向 JDK8 与 java 命令的
# 默认指向一致：工具链里依赖 JDK 内部类的构建（如反序列化 payload 生成器）
# 只在 JDK8 下成立，JDK17 的模块封装会拒绝。
ENV JAVA_HOME=/opt/jdk8

# ══════════════════════════════════════════════════════════════════════════════
# 工具链：maven 与 uv 只用来构建产物，不进最终镜像
# ══════════════════════════════════════════════════════════════════════════════
# 产物两件：ysomap 的可执行 jar（源码构建，发布包停在 2023 年的 v0.1.5，之后的 gadget 链修复
# 只在源码里，钉到提交以免上游改动让构建失败；依赖先从中央仓库取，不可达时改走备用镜像，见
# maven-settings.xml），SSRFmap 连同按仓库锁文件装好的 .venv（运行时不再需要 uv）。
FROM jdk AS toolchain
COPY deployments/sandbox/maven-settings.xml /opt/ysomap-maven-settings.xml
# python3 装在这里：uv 按系统解释器建 .venv，否则它会自带一份 Python 放进 /root/.local，
# 而那一份不进最终镜像，拷过去的 .venv 就找不到解释器。
RUN set -eux \
 && apt-retry update \
 && apt-retry install -y --no-install-recommends maven python3 git curl \
 && rm -rf /var/lib/apt/lists/* \
 && curl -LsSf https://astral.sh/uv/install.sh | sh \
 && ln -s /root/.local/bin/uv /usr/local/bin/uv \
 && git init -q /opt/ysomap \
 && cd /opt/ysomap \
 && git fetch -q --depth 1 https://github.com/wh1t3p1g/ysomap.git b3ed19c42105694748d6f0236eaecc941f96222d \
 && git checkout -q FETCH_HEAD \
 && { mvn -B clean package -DskipTests \
      || mvn -B -U -s /opt/ysomap-maven-settings.xml clean package -DskipTests; } \
 && mkdir -p /out \
 && cp /opt/ysomap/cli/target/ysomap.jar /out/ysomap.jar \
 && git clone -q --depth 1 https://github.com/swisskyrepo/SSRFmap.git /out/SSRFmap \
 && rm -rf /out/SSRFmap/.git \
 && cd /out/SSRFmap \
 && uv sync --frozen \
 && ./.venv/bin/python3 -c 'import requests' \
 && test "$(readlink -f ./.venv/bin/python)" = "$(readlink -f "$(command -v python3)")"

# ══════════════════════════════════════════════════════════════════════════════
# 最终阶段
# ══════════════════════════════════════════════════════════════════════════════
FROM jdk AS runtime

# Layer 1: 基础环境 + 构建依赖
# 比全量镜像少 go 与 maven：go 编译器与 maven 都不在精简档的工具清单里。
RUN set -eux \
 && apt-retry update \
 && apt-retry install -y --no-install-recommends \
      ca-certificates curl wget git unzip xz-utils tar file \
      python3 python3-pip python3-venv python3-dev pipx \
      nodejs npm \
      php-cli \
      ruby-full ruby-dev libreadline-dev \
      default-mysql-client postgresql-client \
      build-essential libssl-dev libffi-dev \
      libgmp-dev libmpfr-dev libmpc-dev \
      cmake pkg-config \
 && rm -rf /var/lib/apt/lists/* \
 && printf 'tries=5\nwaitretry=10\ntimeout=60\nretry-connrefused=on\n' >> /etc/wgetrc \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/mikefarah/yq/releases/latest/download/yq_linux_${TARGETARCH}" \
      -O /usr/local/bin/yq \
 && chmod +x /usr/local/bin/yq

# Layer 2: apt 工具
# 与全量镜像的差别：少了 metasploit-framework（连带 mingw 交叉工具链）、ghidra（连带 JDK 25）、
# hashcat、trufflehog；impacket-scripts、bloodhound.py、certipy-ad 显式装出命令，不靠 netexec 的间接依赖。
# seclists 只留常用部分：超过 20 MB 的单个文件（泄露密码库、千万级用户名、User-Agent 清单、各种
# 词表）删掉，rockyou 压缩包留着——它是密码破解的事实标准字典。删除与安装在同一层里做，被删的
# 内容不进镜像。
RUN set -eux \
 && apt-retry update \
 && apt-retry install -y --no-install-recommends \
      nmap sqlmap hydra ffuf feroxbuster wafw00f arjun \
      subfinder httpx-toolkit nuclei \
      phpggc \
      seclists \
      masscan netexec impacket-scripts bloodhound.py certipy-ad \
      nikto wpscan \
      commix \
      john hash-identifier fcrackzip \
      binwalk foremost exiftool testdisk \
      steghide stegseek \
      gdb radare2 strace ltrace \
      patchelf checksec \
      proxychains4 tshark responder \
      curl jq ncat xxd \
      afl++ \
 && find /usr/share/seclists -type f -size +20M ! -name 'rockyou.txt.tar.gz' -delete \
 && rm -rf /var/lib/apt/lists/*

# nmap 的 postinst 在系统装有 setcap 时（这里由其它工具的依赖带进 libcap2-bin）给二进制
# 打上含 cap_net_admin 的文件能力，而容器的 bounding 集（Docker 默认）不含 net_admin。
# 内核对「文件 permitted 能力超出 bounding 集」的 execve 一律 EPERM：nmap 在任何扫描模式下
# 都在 exec 层失败。沙箱以 root 执行命令，root 已持有 bounding 集内的全部能力（SYN 扫描所需
# 的 net_raw 在内），文件能力是多余的，故有则移除——不依赖容器具体给了哪些能力（没有
# setcap 时 postinst 本就不打能力，getcap 同包缺失即为空；setcap -r 对无能力的文件会报错，
# 所以只在确有能力时移除）。末尾实跑一次，构建期即拦下回归。
RUN if [ -n "$(getcap /usr/lib/nmap/nmap 2>/dev/null)" ]; then setcap -r /usr/lib/nmap/nmap; fi \
 && nmap --version >/dev/null

# ncat（端口连通 / banner / 回连监听）与 xxd（十六进制 dump）是 agent 高频本能会写的基础
# 命令：command_run 放行任意 sh 命令，未装时只会 command not found，agent 要多耗几轮迭代换
# 姿势绕过。构建期实跑一次：包名或打包变化导致回归时当场拦下。
RUN printf 'A' | xxd | grep -q '41 ' \
 && ncat --version 2>&1 | grep -qi ncat

# Layer 3: httpx 命名兼容 + PD 系工具 -duc wrapper
# httpx: Kali 命令是 httpx-toolkit，包装成 /usr/local/bin/httpx（agent 调 httpx）
# nuclei/subfinder: 添加 -duc 参数，拦截 phone-home（api.pdtm.sh 版本检查）
# nuclei 另外指定模板目录：命令的 HOME 指向任务目录，缺省模板位置会漂到每个任务各一份，
# 而托管环境没有公网，现下载必然失败。
RUN set -eux \
 && printf '#!/bin/sh\nexec httpx-toolkit -duc "$@"\n' > /usr/local/bin/httpx \
 && chmod +x /usr/local/bin/httpx \
 && for tool in nuclei subfinder; do \
      real=$(command -v "$tool") || { echo "❌ $tool 不存在"; exit 1; }; \
      mv "$real" "${real}.real"; \
      if [ "$tool" = nuclei ]; then \
        printf '#!/bin/sh\nexec %s.real -duc -ud /opt/nuclei-templates "$@"\n' "$real" > "$real"; \
      else \
        printf '#!/bin/sh\nexec %s.real -duc "$@"\n' "$real" > "$real"; \
      fi; \
      chmod +x "$real"; \
    done

# Layer 4: pip 工具（系统 Python）
# ROPgadget 与 volatility3 与全量镜像同一写法。pwn 交互与密码学计算常用的库显式装进系统 Python
# （全量镜像里它们只在 pwndbg 与 RsaCtfTool 各自的 venv 里，系统 Python 没有）；requests 是
# paramspider 等脚本工具的公共依赖。末尾逐个导入验证。
RUN set -eux \
 && pip install --no-cache-dir --break-system-packages ROPgadget volatility3 \
 && pip install --no-cache-dir --break-system-packages pwntools pycryptodome sympy primefac pymysql requests \
 && python3 -c 'import pwn, Crypto, sympy, primefac, pymysql, capstone, requests' \
 && rm -rf /root/.cache/pip

# Layer 5: pipx 工具
# 隔离 Python CLI 工具，避免依赖冲突。云与容器方向留 pacu、cloudsplaining、kube-hunter；
# AD 方向的 bloodhound 与 certipy 已由 apt 装出命令。
RUN pipx install pacu
RUN pipx install cloudsplaining
RUN pipx install kube-hunter

# Layer 6: gem 工具
RUN gem install --no-document one_gadget seccomp-tools evil-winrm zsteg \
 && rm -rf /root/.cache/gem

# Layer 7: release 工具 - GitHub release 压缩包
# katana, fscan, gau, interactsh-client, sliver
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/projectdiscovery/katana/releases/download/v1.7.0/katana_1.7.0_linux_${TARGETARCH}.zip" \
      -O /tmp/katana.zip \
 && unzip -oq /tmp/katana.zip katana -d /usr/local/bin/ \
 && chmod +x /usr/local/bin/katana \
 && rm /tmp/katana.zip \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/shadow1ng/fscan/releases/download/v2.2.1/fscan_2.2.1_linux_x64" \
      -O /usr/local/bin/fscan \
 && chmod +x /usr/local/bin/fscan \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/lc/gau/releases/download/v2.2.4/gau_2.2.4_linux_${TARGETARCH}.tar.gz" \
      -O /tmp/gau.tar.gz \
 && tar -xzf /tmp/gau.tar.gz -C /usr/local/bin gau \
 && chmod +x /usr/local/bin/gau \
 && rm /tmp/gau.tar.gz \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/projectdiscovery/interactsh/releases/download/v1.3.1/interactsh-client_1.3.1_linux_${TARGETARCH}.zip" \
      -O /tmp/interactsh.zip \
 && unzip -oq /tmp/interactsh.zip interactsh-client -d /usr/local/bin/ \
 && chmod +x /usr/local/bin/interactsh-client \
 && rm /tmp/interactsh.zip \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/BishopFox/sliver/releases/download/v1.7.7/sliver-server_linux-${TARGETARCH}" \
      -O /usr/local/bin/sliver \
 && chmod +x /usr/local/bin/sliver

# Layer 8: release-bin 工具 - GitHub release 单二进制
# chisel, linpeas
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/jpillora/chisel/releases/download/v1.12.0/chisel_1.12.0_linux_${TARGETARCH}.gz" \
      -O /tmp/chisel.gz \
 && gunzip /tmp/chisel.gz \
 && mv /tmp/chisel /usr/local/bin/chisel \
 && chmod +x /usr/local/bin/chisel \
 && wget -q --tries=3 --waitretry=5 -L \
      "https://github.com/carlospolop/PEASS-ng/releases/latest/download/linpeas.sh" \
      -O /usr/local/bin/linpeas \
 && chmod +x /usr/local/bin/linpeas

# Layer 9: paramspider（参数挖掘）
# 按上游说明装成命令（`pip install .`）：仓库根目录已没有 paramspider.py，入口在包里。末尾实跑
# 一次，上游再改目录布局时构建期就拦下，而不是装进一个运行即报错的命令。
RUN set -eux \
 && git clone -q --depth 1 https://github.com/devanshbatham/ParamSpider.git /opt/paramspider \
 && pip install --no-cache-dir --break-system-packages /opt/paramspider \
 && rm -rf /opt/paramspider /root/.cache/pip \
 && paramspider --help >/dev/null

# Layer 10: Java 反序列化利用框架（ysomap 的产物来自工具链阶段）
# 末尾各实跑一次（ysomap 进交互模式后退出，ysoserial 不带参数打印用法）。
COPY --from=toolchain /out/ysomap.jar /opt/ysomap/ysomap.jar
RUN set -eux \
 && printf '#!/bin/sh\nexec java -jar /opt/ysomap/ysomap.jar "$@"\n' > /usr/local/bin/ysomap \
 && chmod +x /usr/local/bin/ysomap \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/frohoff/ysoserial/releases/download/v0.0.6/ysoserial-all.jar" \
      -O /opt/ysoserial.jar \
 && printf '#!/bin/sh\nexec java -jar /opt/ysoserial.jar "$@"\n' > /usr/local/bin/ysoserial \
 && chmod +x /usr/local/bin/ysoserial \
 && printf 'exit\n' | ysomap cli | grep -q version \
 && ysoserial 2>&1 >/dev/null | grep -q Usage

# Layer 11: venv 隔离的 Python 工具
# jwt_tool、SSTImap 各自一个 venv；SSRFmap 连同工具链阶段装好的 .venv 一起拷进来。末尾各实跑一次。
COPY --from=toolchain /out/SSRFmap /opt/SSRFmap
RUN set -eux \
 && git clone -q --depth 1 https://github.com/ticarpi/jwt_tool.git /opt/jwt_tool \
 && rm -rf /opt/jwt_tool/.git \
 && python3 -m venv /opt/venvs/jwt_tool \
 && /opt/venvs/jwt_tool/bin/pip install --no-cache-dir -r /opt/jwt_tool/requirements.txt \
 && printf '#!/bin/sh\nexec /opt/venvs/jwt_tool/bin/python3 /opt/jwt_tool/jwt_tool.py "$@"\n' > /usr/local/bin/jwt_tool \
 && chmod +x /usr/local/bin/jwt_tool \
 && git clone -q --depth 1 https://github.com/vladko312/SSTImap.git /opt/SSTImap \
 && rm -rf /opt/SSTImap/.git \
 && python3 -m venv /opt/venvs/SSTImap \
 && /opt/venvs/SSTImap/bin/pip install --no-cache-dir -r /opt/SSTImap/requirements.txt \
 && printf '#!/bin/sh\nexec /opt/venvs/SSTImap/bin/python3 /opt/SSTImap/sstimap.py "$@"\n' > /usr/local/bin/SSTImap \
 && chmod +x /usr/local/bin/SSTImap \
 && printf '#!/bin/sh\ncd /opt/SSRFmap\nexec /opt/SSRFmap/.venv/bin/python3 /opt/SSRFmap/ssrfmap.py "$@"\n' > /usr/local/bin/SSRFmap \
 && chmod +x /usr/local/bin/SSRFmap \
 && jwt_tool --help >/dev/null 2>&1 \
 && SSTImap --help >/dev/null 2>&1 \
 && SSRFmap --help >/dev/null 2>&1 \
 && rm -rf /root/.cache/pip

# Layer 12: dalfox（XSS 扫描器）
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/hahwul/dalfox/releases/download/v3.2.2/dalfox-v3.2.2-linux-x86_64-musl.tar.gz" \
      -O /tmp/dalfox.tar.gz \
 && tar -xzf /tmp/dalfox.tar.gz -C /tmp \
 && mv /tmp/dalfox-v3.2.2-linux-x86_64-musl/dalfox /usr/local/bin/dalfox \
 && chmod +x /usr/local/bin/dalfox \
 && rm -rf /tmp/dalfox*

# Layer 13: browser-use（浏览器自动化）
#
# 版本钉死：浏览器服务（internal/sandbox/browser/service.py）用 0.x 的 BrowserSession /
# actor.Page 接口，1.0 移除了它们——升级须先移植服务脚本，并同步沙盒的能力探测。
# 命令里的 browser-use 由 liusha sandbox 启动时生成（以本 venv 运行内置客户端），这里不另装入口。
# chromium 预装：browser_use 按 PLAYWRIGHT_BROWSERS_PATH 找内核，找不到才现下载
# （`uvx playwright install chromium`）——托管沙箱没有公网，运行时下载必然失败。
# PLAYWRIGHT_BROWSERS_PATH 钉在固定目录：缺省位置随 $HOME 走，而沙盒执行命令时 HOME 指向
# 任务目录，浏览器会找不到预装的 chromium、在每个任务目录里各下载一份。
# uv 只在这一层里临时用一下（uvx 真实语义 = `uv tool run`），装完连同缓存一起删掉，镜像里不留。
# 装内核带 `--with-deps` 时 playwright 自己调 apt-get 装系统依赖，绕过了 apt-retry：镜像源偶发
# 5xx（实测 kali.download 对个别包返回 500）时整层就失败。已下载的包留在 apt 缓存里，所以整个
# 命令退避重试即可（重试只补没下到的）。
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright
RUN set -eux \
 && curl -LsSf https://astral.sh/uv/install.sh | sh \
 && ln -s /root/.local/bin/uv /usr/local/bin/uv \
 && printf '#!/bin/sh\nexec /usr/local/bin/uv tool run "$@"\n' > /usr/local/bin/uvx \
 && chmod +x /usr/local/bin/uvx \
 && python3 -m venv /opt/browser-use-venv \
 && /opt/browser-use-venv/bin/pip install --no-cache-dir 'browser-use==0.13.14' \
 && attempt=1 \
 && until uvx playwright install chromium --with-deps; do \
      if [ "$attempt" -ge 4 ]; then echo "安装 chromium 连续失败 $attempt 次，放弃" >&2; exit 1; fi; \
      echo "安装 chromium 失败（第 $attempt 次），$((attempt * 15)) 秒后重试" >&2; \
      sleep "$((attempt * 15))"; \
      attempt=$((attempt + 1)); \
    done \
 && rm -f /usr/local/bin/uv /usr/local/bin/uvx \
 && rm -rf /var/lib/apt/lists/* /root/.local /root/.cache

# Layer 14: 容器/K8s 与隧道工具
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/inguardians/peirates/releases/download/v1.1.31/peirates-linux-${TARGETARCH}.tar.xz" \
      -O /tmp/peirates.tar.xz \
 && tar -xJf /tmp/peirates.tar.xz --strip-components=1 -C /usr/local/bin "peirates-linux-${TARGETARCH}/peirates" \
 && chmod +x /usr/local/bin/peirates \
 && rm /tmp/peirates.tar.xz \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/aquasecurity/kube-bench/releases/download/v0.16.0/kube-bench_0.16.0_linux_${TARGETARCH}.tar.gz" \
      -O /tmp/kube-bench.tar.gz \
 && tar -xzf /tmp/kube-bench.tar.gz -C /usr/local/bin kube-bench \
 && chmod +x /usr/local/bin/kube-bench \
 && rm /tmp/kube-bench.tar.gz \
 && KUBECTL_VERSION=$(wget -qO- https://dl.k8s.io/release/stable.txt) \
 && wget -q --tries=3 --waitretry=5 \
      "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" \
      -O /usr/local/bin/kubectl \
 && chmod +x /usr/local/bin/kubectl \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/nicocha30/ligolo-ng/releases/download/v0.9.1/ligolo-ng_agent_0.9.1_linux_${TARGETARCH}.tar.gz" \
      -O /tmp/ligolo.tar.gz \
 && tar -xzf /tmp/ligolo.tar.gz -C /usr/local/bin agent \
 && mv /usr/local/bin/agent /usr/local/bin/ligolo-ng \
 && chmod +x /usr/local/bin/ligolo-ng \
 && rm /tmp/ligolo.tar.gz

# Layer 15: pwninit、cloudfox、trivy
RUN set -eux \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/io12/pwninit/releases/download/3.3.3/pwninit" \
      -O /usr/local/bin/pwninit \
 && chmod +x /usr/local/bin/pwninit \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/BishopFox/cloudfox/releases/download/v2.0.5/cloudfox-linux-${TARGETARCH}.zip" \
      -O /tmp/cloudfox.zip \
 && unzip -oq /tmp/cloudfox.zip cloudfox/cloudfox -d /tmp/ \
 && mv /tmp/cloudfox/cloudfox /usr/local/bin/cloudfox \
 && chmod +x /usr/local/bin/cloudfox \
 && rm /tmp/cloudfox.zip \
 && wget -q --tries=3 --waitretry=5 \
      "https://github.com/aquasecurity/trivy/releases/download/v0.74.0/trivy_0.74.0_Linux-64bit.tar.gz" \
      -O /tmp/trivy.tar.gz \
 && tar -xzf /tmp/trivy.tar.gz -C /usr/local/bin trivy \
 && chmod +x /usr/local/bin/trivy \
 && rm /tmp/trivy.tar.gz

# Layer 16: nuclei 模板
# 钉到提交（与其它工具钉版本同理：模板天天在变，不钉则每次构建拿到的模板集不同）。
# 末尾用镜像里的 wrapper 列一遍模板：wrapper 与模板目录是分开的两层，列得出来才算数。
RUN set -eux \
 && git init -q /opt/nuclei-templates \
 && cd /opt/nuclei-templates \
 && git fetch -q --depth 1 https://github.com/projectdiscovery/nuclei-templates.git 20ca828f4c737aa71428ff253623da645f083f89 \
 && git checkout -q FETCH_HEAD \
 && rm -rf /opt/nuclei-templates/.git \
 && find /opt/nuclei-templates -name '*.yaml' | grep -q . \
 && mkdir -p /tmp/nuclei-home \
 && HOME=/tmp/nuclei-home nuclei -duc -ud /opt/nuclei-templates -tl > /tmp/nuclei-templates.list \
 && grep -q . /tmp/nuclei-templates.list \
 && rm -rf /tmp/nuclei-home /tmp/nuclei-templates.list

# Layer 17: 瘦身
# 包文档只留各包的 copyright（许可文本），说明文档与更新日志删掉；/usr/share/locale 是各包的
# 翻译消息，镜像固定 LC_ALL=C.UTF-8 用不到。两者合计约 350 MB。
RUN set -eux \
 && find /usr/share/doc -type f ! -name copyright -delete \
 && find /usr/share/doc -mindepth 1 -type d -empty -delete \
 && rm -rf /usr/share/locale/* /var/log/* /var/cache/apt/archives/* /tmp/* /root/.cache

# ══════════════════════════════════════════════════════════════════════════════
# 包装脚本校验：每个工具的入口都真实存在（上游改了目录布局时构建失败，而不是装进一个
# 运行即报错的工具）。放在 liusha 之前，工具层不变时命中缓存。
# ══════════════════════════════════════════════════════════════════════════════
COPY deployments/sandbox/check-wrappers.sh /usr/local/sbin/check-wrappers
RUN /usr/local/sbin/check-wrappers

# ══════════════════════════════════════════════════════════════════════════════
# liusha 沙盒服务
# ══════════════════════════════════════════════════════════════════════════════
COPY --from=liusha /out/liusha /usr/local/bin/liusha
# 配置文件由部署方挂载到 /data/config.yaml；镜像里附一份同版本的样板供取用。
COPY internal/config/config.yaml /usr/share/doc/liusha/config.yaml
COPY LICENSE /usr/share/doc/liusha/

LABEL org.opencontainers.image.source="https://github.com/V3teran/liusha" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.description="liusha 精简沙盒（测评用）：Kali 精简工具集 + liusha sandbox"

# 浏览器服务用 browser-use 专属 venv（Layer 13）：与随发行版滚动的系统 Python 隔离。
ENV LIUSHA_CONFIG=/data/config.yaml \
    LIUSHA_SANDBOX_LISTEN_ADDR=0.0.0.0:8591 \
    LIUSHA_SANDBOX_BROWSER_PYTHON=/opt/browser-use-venv/bin/python
WORKDIR /root
EXPOSE 8591
ENTRYPOINT ["/usr/local/bin/liusha"]
CMD ["sandbox"]
