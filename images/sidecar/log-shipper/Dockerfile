# 本文件构建沙箱日志采集 sidecar 镜像。
FROM python:3.15.2-alpine3.24@sha256:0f9552bb28711333da16915ec146f5e6bb44a7fdac9ced15dc17c2e0206346dd

LABEL org.opencontainers.image.title="sidecar/log-shipper"
LABEL org.opencontainers.image.description="Chaimir sandbox log shipper sidecar image"

# 基础镜像的系统库必须显式锁定到 Trivy 修复版本，避免把已知漏洞带入运行时层。
RUN apk add --no-cache --timeout 300 busybox=1.37.0-r32 \
    busybox-binsh=1.37.0-r32 \
    ssl_client=1.37.0-r32 \
    \
    libuuid=2.42.3-r1 \
    libcrypto3=3.5.10-r0 \
    libssl3=3.5.10-r0 \
    && python -m pip uninstall -y pip \
    && rm -rf /usr/local/lib/python3.15/ensurepip

RUN addgroup -S chaimir \
    && adduser -S -G chaimir -h /app chaimir

WORKDIR /app
COPY log_shipper.py /app/log_shipper.py

USER chaimir
CMD ["python", "/app/log_shipper.py"]
