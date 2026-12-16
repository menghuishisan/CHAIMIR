# 本文件定义 Foundry/Anvil 运行时镜像,复用成熟官方 Foundry 镜像能力。
FROM ghcr.io/foundry-rs/foundry:v1.7.1@sha256:bdc584033cefab8be282c7f57c263cda42f04700cd1ec88d64bebe2f645aba72

LABEL org.opencontainers.image.title="runtime/evm-foundry"
LABEL org.opencontainers.image.description="Chaimir Foundry and Anvil EVM runtime"

USER root
ADD --chmod=0755 --checksum=sha256:5189155ce322d57fb75e8518d9b39139627edea4fb25b5f0ebed0391c52e74cc https://github.com/ethereum/solidity/releases/download/v0.8.15/solc-static-linux /usr/local/bin/solc-0.8.15
ADD --chmod=0755 --checksum=sha256:7a5c1d3dc9a8eba62bb2ec37192c9178ae5fe8a54a56e5573fd3c9c17cd9eb48 https://github.com/ethereum/solidity/releases/download/v0.8.19/solc-static-linux /usr/local/bin/solc-0.8.19
ADD --chmod=0755 --checksum=sha256:0479d44fdf9c501c25337fdc540419f1593b884a87b47f023da4f1c700fda782 https://github.com/ethereum/solidity/releases/download/v0.8.20/solc-static-linux /usr/local/bin/solc-0.8.20
ADD --chmod=0755 --checksum=sha256:fb03a29a517452b9f12bcf459ef37d0a543765bb3bbc911e70a87d6a37c30d5f https://github.com/ethereum/solidity/releases/download/v0.8.24/solc-static-linux /usr/local/bin/solc-0.8.24
ADD --chmod=0755 --checksum=sha256:c42aada7a52057ddbed93ec011235e256c564c440b68dbaac5ae482babbb3d6d https://github.com/ethereum/solidity/releases/download/v0.8.25/solc-static-linux /usr/local/bin/solc-0.8.25
ADD --chmod=0755 --checksum=sha256:d5f23436f443edb85d8e76906d12f0a86ce0490e7663a9e608efeb7a93f149ef https://github.com/ethereum/solidity/releases/download/v0.8.26/solc-static-linux /usr/local/bin/solc-0.8.26

# 复用上游 foundry:1000:1000,缓存写入 runtime-state 而不是学生 workspace。
# 内置多个经校验的 Solidity 编译器,实验按精确版本路径选择且不允许运行时联网下载。
RUN apt-get -o Acquire::Retries=3 -o APT::Update::Error-Mode=any update \
    && apt-get -o Acquire::Retries=3 install -y --no-install-recommends \
        apt=2.4.15ubuntu0.1 libapt-pkg6.0=2.4.15ubuntu0.1 \
        libc-bin=2.35-0ubuntu3.19 libc6=2.35-0ubuntu3.19 libbrotli1=1.0.9-2ubuntu0.1 \
        jq=1.6-2.1ubuntu3.4 ca-certificates=20261130ubuntu0.22.04.1 \
        openssl=3.0.2-0ubuntu1.31 libssl3=3.0.2-0ubuntu1.31 \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /workspace /runtime-state/foundry-home \
    && chown -R 1000:1000 /workspace /runtime-state

COPY evm-foundry/genesis-state.json /usr/local/share/chaimir/foundry/genesis-state.json
# 平台部署账户地址是公开链材料,将受控初始余额写入镜像内自检状态;私钥仍只由 Secret/KMS 注入。
RUN jq '.accounts["0xfdaf0ea969c98d0a8410d76bac4ac8838d13c9d4"] = {"nonce":0,"balance":"0x21e19e0c9bab2400000","code":"0x","storage":{}}' /usr/local/share/chaimir/foundry/genesis-state.json > /tmp/genesis-state.json \
    && mv /tmp/genesis-state.json /usr/local/share/chaimir/foundry/genesis-state.json

ENV HOME=/runtime-state/foundry-home
COPY --chmod=0644 anvil-actions.sh /usr/local/lib/anvil-actions.sh
COPY --chmod=0755 anvil-entrypoint.sh /usr/local/bin/chaimir-anvil
COPY --chmod=0755 anvil-init-svm.sh /usr/local/bin/chaimir-init-svm
COPY --chmod=0755 evm-foundry/chaimir-foundry-adapter /usr/local/bin/chaimir-foundry-adapter

USER 1000:1000
WORKDIR /workspace
EXPOSE 8545
ENTRYPOINT ["/usr/local/bin/chaimir-anvil", "/usr/local/share/chaimir/foundry/genesis-state.json"]
