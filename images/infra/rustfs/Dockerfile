# 本文件在固定 RustFS 官方镜像上更新 Alpine OpenSSL 安全包，保持 S3 服务行为不变。
FROM rustfs/rustfs:1.0.7@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c

USER root
RUN apk add --no-cache \
        busybox=1.37.0-r32 \
        busybox-binsh=1.37.0-r32 \
        ssl_client=1.37.0-r32 \
        openssl=3.5.10-r0 \
        libssl3=3.5.10-r0 \
        libcrypto3=3.5.10-r0

USER 10001:10001
