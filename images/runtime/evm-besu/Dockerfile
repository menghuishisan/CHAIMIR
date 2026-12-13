# 本文件定义 Besu 企业 EVM 运行时镜像,复用官方稳定 Besu 应用与精简 Wolfi Java 运行层。
FROM hyperledger/besu:26.11.3@sha256:7d09df61d7d00e32084af11906125cfc5735a0c8925d503064c54141006a6152 AS upstream

FROM cgr.dev/chainguard/wolfi-base@sha256:bfabb3bc945076de490603cd5bd0592c5cc1ae32b5f98450816754a08bd0ab3b

LABEL org.opencontainers.image.title="runtime/evm-besu"
LABEL org.opencontainers.image.description="Chaimir Hyperledger Besu enterprise EVM runtime"

RUN --mount=type=cache,target=/var/cache/apk,sharing=locked \
    apk add --cache-dir /var/cache/apk --no-cache \
        ca-certificates=20261118-r0 \
        curl=8.24.0-r0 \
        jq=1.8.2-r5 \
        openjdk-25-jre-headless=25.0.5.1-r3 \
        libstdc++=16.2.0-r5 \
    && addgroup -g 1000 besu \
    && adduser -D -u 1000 -G besu -h /workspace -s /sbin/nologin besu \
    && mkdir -p /workspace /runtime-state/besu/tmp \
    && chown -R 1000:1000 /workspace /runtime-state

COPY --from=upstream /opt/besu /opt/besu
COPY --chown=1000:1000 qbft-config.json /opt/besu/chaimir-qbft-config.json
COPY entrypoint.sh /usr/local/bin/chaimir-besu-entrypoint

ENV HOME=/workspace
ENV JAVA_HOME=/usr/lib/jvm/java-25-openjdk
ENV JAVA_TOOL_OPTIONS="-Djava.io.tmpdir=/runtime-state/besu/tmp -Djna.tmpdir=/runtime-state/besu/tmp -Dio.netty.native.workdir=/runtime-state/besu/tmp"
ENV PATH="/opt/besu/bin:/usr/lib/jvm/java-25-openjdk/bin:${PATH}"
USER 1000:1000
WORKDIR /workspace
EXPOSE 8545
ENTRYPOINT ["/usr/local/bin/chaimir-besu-entrypoint"]
