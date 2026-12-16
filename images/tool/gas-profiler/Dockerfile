# 本文件构建 gas 消耗分析工具镜像。
FROM python:3.15.2-alpine3.24@sha256:0f9552bb28711333da16915ec146f5e6bb44a7fdac9ced15dc17c2e0206346dd

LABEL org.opencontainers.image.title="tool/gas-profiler"
LABEL org.opencontainers.image.description="Chaimir gas profiler command line tool"

# 基础镜像的系统库必须显式锁定到 Trivy 修复版本，避免已知漏洞进入工具运行时。
RUN apk add --no-cache --timeout 300 busybox=1.37.0-r32 \
    busybox-binsh=1.37.0-r32 \
    ssl_client=1.37.0-r32 \
    sqlite-libs=3.54.1-r0 \
    libuuid=2.42.3-r1 \
    libcrypto3=3.5.10-r0 \
    libssl3=3.5.10-r0 \
    && python -m pip uninstall -y pip \
    && rm -rf /usr/local/lib/python3.15/ensurepip

RUN addgroup -S -g 1000 chaimir \
    && adduser -S -u 1000 -G chaimir -h /workspace chaimir

WORKDIR /workspace
COPY gas_profiler.py /usr/local/bin/gas-profiler
RUN chmod +x /usr/local/bin/gas-profiler

USER 1000:1000
ENTRYPOINT ["gas-profiler"]
