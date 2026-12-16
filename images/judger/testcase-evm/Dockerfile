# 本文件定义 EVM 测试用例判题镜像,基于已验证 digest 保留离线 Hardhat/solc 工具链。
ARG EVM_HARDHAT_IMAGE=invalid.invalid/runtime/evm-hardhat:required
ARG JUDGE_MIN_IMAGE=invalid.invalid/base/judge-min:required
FROM ${JUDGE_MIN_IMAGE} AS judge-base
FROM ${EVM_HARDHAT_IMAGE}
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 || { echo "judger/testcase-evm requires linux/amd64" >&2; exit 1; }

USER root
COPY --chmod=0755 run_evm_tests.sh /usr/local/bin/run-evm-tests
COPY hardhat-offline-wrapper.mjs /opt/chaimir/testcase-evm/hardhat-offline-wrapper.mjs
COPY --from=judge-base /usr/local/bin/normalize-result /usr/local/bin/normalize-result
RUN mkdir -p /judge /tmp && chown 1000:1000 /judge

USER 1000:1000
ENV HOME=/judge/home
ENV FOUNDRY_OFFLINE=true
WORKDIR /judge
ENTRYPOINT ["run-evm-tests"]
