# 本文件定义 Sui Move 单节点教学网络运行时镜像。
FROM mysten/sui-tools:086c222823a48f5136eedf969e9d489dc265e714@sha256:d1e192fbe98813eeed37ac3ac994497e3b3efd173c814ea67ff81096097ec035 AS sui-tools

FROM debian:13.5-slim@sha256:28de0877c2189802884ccd20f15ee41c203573bd87bb6b883f5f46362d24c5c2 AS runtime-libs
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 || { echo "runtime/move-sui requires linux/amd64" >&2; exit 1; }
RUN apt-get -o Acquire::Retries=10 update \
    && apt-get -o Acquire::Retries=10 -y install --no-install-recommends ca-certificates curl jq libstdc++6 \
    && rm -rf /var/lib/apt/lists/*

FROM alpine:3.23@sha256:fd791d74b68913cbb027c6546007b3f0d3bc45125f797758156952bc2d6daf40 AS runtime-dirs
RUN mkdir -p /workspace /runtime-state/sui \
    && chown -R 1000:1000 /workspace /runtime-state

FROM scratch

LABEL org.opencontainers.image.title="runtime/move-sui"
LABEL org.opencontainers.image.description="Chaimir Sui Move localnet runtime"

COPY --from=runtime-libs /lib/x86_64-linux-gnu/ /lib/x86_64-linux-gnu/
COPY --from=runtime-libs /lib64/ /lib64/
COPY --from=runtime-libs /usr/lib/x86_64-linux-gnu/ /usr/lib/x86_64-linux-gnu/
COPY --from=runtime-libs /bin/sh /bin/sh
COPY --from=runtime-libs /bin/dash /bin/dash
COPY --from=runtime-libs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=runtime-libs /usr/bin/curl /usr/bin/curl
COPY --from=runtime-libs /usr/bin/jq /usr/bin/jq
COPY --from=runtime-dirs --chown=1000:1000 /workspace /workspace
COPY --from=runtime-dirs --chown=1000:1000 /runtime-state /runtime-state
COPY --from=sui-tools /usr/local/bin/sui /usr/local/bin/sui
COPY --from=sui-tools /usr/local/bin/sui-faucet /usr/local/bin/sui-faucet
COPY --from=sui-tools /usr/local/bin/sui-tool /usr/local/bin/sui-tool
COPY --chown=1000:1000 entrypoint.sh /usr/local/bin/chaimir-sui-entrypoint

USER 1000:1000
WORKDIR /workspace
EXPOSE 9000 9123
ENTRYPOINT ["/bin/sh", "/usr/local/bin/chaimir-sui-entrypoint"]
