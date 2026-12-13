# 本文件构建混合实验数据采集 sidecar 镜像。
FROM python:3.15.2-alpine3.24@sha256:0f9552bb28711333da16915ec146f5e6bb44a7fdac9ced15dc17c2e0206346dd

LABEL org.opencontainers.image.title="sidecar/collector"
LABEL org.opencontainers.image.description="Chaimir sandbox telemetry collector sidecar"

# 运行基座按 manifest 显式锁定安全包版本，避免旧 Alpine 包进入 sidecar。
RUN apk add --no-cache --timeout 300 busybox=1.37.0-r32 \
    busybox-binsh=1.37.0-r32 \
    ssl_client=1.37.0-r32 \
    libuuid=2.42.3-r1 \
    libcrypto3=3.5.10-r0 \
    libssl3=3.5.10-r0 \
    && python -m pip uninstall -y pip \
    && rm -rf /usr/local/lib/python3.15/ensurepip \
    && addgroup -S chaimir \
    && adduser -S -G chaimir -h /collector chaimir

WORKDIR /collector
COPY collector.py /collector/collector.py

USER chaimir
ENTRYPOINT ["python", "/collector/collector.py"]
