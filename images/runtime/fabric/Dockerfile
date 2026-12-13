# 本文件定义 Fabric 工具运行时镜像,从官方 tools 镜像提取必要二进制并放入干净运行层。
ARG FABRIC_TOOLS_IMAGE=invalid.invalid/base/fabric-tools:required
FROM ${FABRIC_TOOLS_IMAGE} AS fabric-tools

FROM ubuntu:22.04@sha256:0e0a0fc6d18feda9db1590da249ac93e8d5abfea8f4c3c0c849ce512b5ef8982

LABEL org.opencontainers.image.title="runtime/fabric"
LABEL org.opencontainers.image.description="Chaimir Hyperledger Fabric runtime tools image"

USER root

# 安装最小运行依赖并创建平台工作区用户;默认 MSP 私钥不进入最终镜像层。
RUN apt-get -o Acquire::Retries=3 update \
    && DEBIAN_FRONTEND=noninteractive apt-get -o Acquire::Retries=3 -y upgrade --no-install-recommends \
    && apt-get -o Acquire::Retries=3 -y install --no-install-recommends ca-certificates bash \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1000 chaimir \
    && useradd --uid 1000 --gid 1000 --home-dir /workspace --create-home --shell /usr/sbin/nologin chaimir \
    && mkdir -p /runtime-state \
    && chown -R 1000:1000 /workspace /runtime-state

COPY --from=fabric-tools /usr/local/bin/peer /usr/local/bin/peer
COPY --from=fabric-tools /usr/local/bin/orderer /usr/local/bin/orderer
COPY --from=fabric-tools /usr/local/bin/configtxgen /usr/local/bin/configtxgen
COPY --from=fabric-tools /usr/local/bin/configtxlator /usr/local/bin/configtxlator
COPY --from=fabric-tools /usr/local/bin/cryptogen /usr/local/bin/cryptogen
COPY --from=fabric-tools /usr/local/bin/discover /usr/local/bin/discover
COPY --from=fabric-tools /usr/local/bin/ledgerutil /usr/local/bin/ledgerutil
COPY --from=fabric-tools /usr/local/bin/osnadmin /usr/local/bin/osnadmin
COPY --from=fabric-tools /etc/hyperledger/fabric/core.yaml /etc/hyperledger/fabric/core.yaml
COPY --from=fabric-tools /etc/hyperledger/fabric/configtx.yaml /etc/hyperledger/fabric/configtx.yaml
COPY --from=fabric-tools /etc/hyperledger/fabric/orderer.yaml /etc/hyperledger/fabric/orderer.yaml
COPY entrypoint.sh /usr/local/bin/chaimir-fabric-entrypoint
RUN chmod 0755 /usr/local/bin/peer /usr/local/bin/orderer /usr/local/bin/configtxgen /usr/local/bin/configtxlator /usr/local/bin/cryptogen /usr/local/bin/discover /usr/local/bin/ledgerutil /usr/local/bin/osnadmin /usr/local/bin/chaimir-fabric-entrypoint

ENV FABRIC_CFG_PATH=/etc/hyperledger/fabric
USER 1000:1000
WORKDIR /workspace
ENTRYPOINT ["/usr/local/bin/chaimir-fabric-entrypoint"]
