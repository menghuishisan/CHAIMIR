# 本文件定义 code-server 工具镜像,复用官方维护的 Web IDE 应用并收紧运行层。
FROM ghcr.io/coder/code-server:4.126.0@sha256:e1f03b5faaefd63ba6c7173a5290c6ec0526ac907f23acfe6bc949dd965279e4 AS upstream

FROM node:22-trixie-slim@sha256:4228fca437e45714a3ebd1d4ecd1dcc583cf79f5a940aa025e286b472d93b67c AS patched
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 || { echo "tool/code-server requires linux/amd64" >&2; exit 1; }
ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY
ARG NPM_CONFIG_REGISTRY=https://registry.npmjs.org
COPY --from=upstream /usr/lib/code-server /usr/lib/code-server
COPY --from=upstream /usr/bin/code-server /usr/bin/code-server
RUN export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && npm --prefix /usr/lib/code-server --registry "${NPM_CONFIG_REGISTRY}" install --omit=dev --ignore-scripts --package-lock=false --no-audit --no-fund \
    basic-ftp@5.3.1 \
        adm-zip@0.6.0 \
        minimatch@3.1.4 \
        path-to-regexp@8.4.0 \
        tar@7.5.21 \
        ws@8.21.0 \
    && npm --prefix /usr/lib/code-server/lib/vscode --registry "${NPM_CONFIG_REGISTRY}" install --omit=dev --ignore-scripts --package-lock=false --no-audit --no-fund \
        picomatch@4.0.4 \
        tar-fs@2.1.4 \
        undici@7.29.0 \
    && npm --prefix /usr/lib/code-server/lib/vscode/node_modules/@github/copilot-linux-x64/foundry-local-sdk/node_modules/foundry-local-sdk --registry "${NPM_CONFIG_REGISTRY}" \
        install --omit=dev --ignore-scripts --package-lock=false --no-audit --no-fund adm-zip@0.6.0 \
    && test -x /usr/lib/code-server/bin/code-server

# 固定来源与校验和的纯语言扩展提供离线 .sol 识别,不启动外部语言服务或下载编译器。
ADD --checksum=sha256:cd932cfeb93d4deee1415b77f35b35c4ec402f82e516c230f95b7e6a96ef56c8 https://open-vsx.org/api/tintinweb/vscode-solidity-language/0.0.7/file/tintinweb.vscode-solidity-language-0.0.7.vsix /tmp/solidity-language.vsix
RUN node -e 'const fs = require("fs"); const Zip = require("/usr/lib/code-server/node_modules/adm-zip"); new Zip("/tmp/solidity-language.vsix").extractAllTo("/tmp/solidity-language"); fs.renameSync("/tmp/solidity-language/extension", "/usr/lib/code-server/lib/vscode/extensions/solidity-language"); fs.rmSync("/tmp/solidity-language", {recursive:true}); fs.unlinkSync("/tmp/solidity-language.vsix");'

FROM cgr.dev/chainguard/wolfi-base@sha256:6677ae802613d558c16d8bbb2ef2ec89e2e33089bbf78c8f3090ac159bf02d4c

ARG HTTP_PROXY
ARG HTTPS_PROXY
ARG NO_PROXY

LABEL org.opencontainers.image.title="tool/code-server"
LABEL org.opencontainers.image.description="Chaimir code-server web IDE image"

RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    export http_proxy="${HTTP_PROXY}" https_proxy="${HTTPS_PROXY}" no_proxy="${NO_PROXY}" \
    && packages='bash=5.3-r12 ca-certificates=20260413-r0 git=2.55.0-r3 git-lfs=3.7.1-r19 openssh-client=10.4_p1-r1 nodejs-24=24.18.0-r2 npm=12.0.2-r0' \
    && for package in ${packages}; do \
        installed=0; \
        for attempt in 1 2 3 4 5 6 7 8; do \
            if apk add --cache-dir /var/cache/apk --update-cache "${package}"; then installed=1; break; fi; \
            sleep $((attempt * 3)); \
        done; \
        if [ "${installed}" -ne 1 ]; then echo "failed to install ${package}" >&2; exit 1; fi; \
    done \
    && addgroup -g 1000 coder \
    && adduser -D -u 1000 -G coder -h /home/coder -s /bin/bash coder \
    && mkdir -p /workspace /home/coder/.config /home/coder/.local/share/code-server /home/coder/.cache \
    && chown -R 1000:1000 /workspace /home/coder

COPY --from=patched /usr/lib/code-server /usr/lib/code-server
COPY --from=patched /usr/bin/code-server /usr/bin/code-server
RUN rm -f /usr/lib/code-server/lib/node \
    && ln -s /usr/bin/node /usr/lib/code-server/lib/node

ENV HOME=/home/coder
USER 1000:1000
WORKDIR /workspace
EXPOSE 8080

# code-server 只监听容器内端口,外部访问由平台代理鉴权。
CMD ["code-server", "--bind-addr", "0.0.0.0:8080", "--auth", "none", "--disable-telemetry", "--disable-update-check", "/workspace"]
