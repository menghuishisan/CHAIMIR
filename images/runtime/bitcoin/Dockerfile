# 本文件定义 Bitcoin regtest 教学运行时镜像。
FROM bitcoin/bitcoin:32.1@sha256:d2454aaf2ff4ce1ebbc49f4aa05ed044c907b849a80a3f4c0ad23e488e50bbe0 AS bitcoin
FROM cgr.dev/chainguard/wolfi-base@sha256:bfabb3bc945076de490603cd5bd0592c5cc1ae32b5f98450816754a08bd0ab3b

LABEL org.opencontainers.image.title="runtime/bitcoin"
LABEL org.opencontainers.image.description="Chaimir Bitcoin regtest runtime"

USER root

# 只从上游复制 Core 可执行文件;最终层使用独立的 Wolfi/glibc 运行环境。
COPY --from=bitcoin /opt/bitcoin-32.1/bin/bitcoind /usr/local/bin/bitcoind
COPY --from=bitcoin /opt/bitcoin-32.1/bin/bitcoin-cli /usr/local/bin/bitcoin-cli

# POSIX 命令由 Wolfi 自带 BusyBox 提供;只额外安装证书与 JSON 工具。
RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    apk add --cache-dir /var/cache/apk --no-cache \
        ca-certificates=20261118-r0 \
        jq=1.8.2-r5 \
    && mkdir -p /workspace /runtime-state/bitcoin \
    && chown -R 1000:1000 /workspace /runtime-state

COPY entrypoint.sh /usr/local/bin/chaimir-bitcoin-entrypoint
COPY chaimir-bitcoin-adapter /usr/local/bin/chaimir-bitcoin-adapter
RUN chmod +x /usr/local/bin/chaimir-bitcoin-entrypoint /usr/local/bin/chaimir-bitcoin-adapter

ENV HOME=/workspace
USER 1000:1000
WORKDIR /workspace
EXPOSE 18443
ENTRYPOINT ["/usr/local/bin/chaimir-bitcoin-entrypoint"]
