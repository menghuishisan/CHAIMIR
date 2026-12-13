# 本文件构建后端图布局仿真镜像。
FROM python:3.15.2-alpine3.24@sha256:0f9552bb28711333da16915ec146f5e6bb44a7fdac9ced15dc17c2e0206346dd

LABEL org.opencontainers.image.title="sim/graph-layout"
LABEL org.opencontainers.image.description="Chaimir backend graph layout simulation image"

# 基础镜像的系统库必须显式锁定到 Trivy 修复版本，避免已知漏洞进入仿真运行时。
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
    && adduser -S -G chaimir -h /sim chaimir

WORKDIR /sim
COPY graph_layout.py /sim/graph_layout.py

USER chaimir
ENTRYPOINT ["python", "/sim/graph_layout.py"]
