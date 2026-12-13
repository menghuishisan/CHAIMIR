# 本文件构建沙箱初始化容器镜像。
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

LABEL org.opencontainers.image.title="init/sandbox-seed"
LABEL org.opencontainers.image.description="Chaimir sandbox workspace seeding init image"

RUN addgroup -S chaimir \
    && adduser -S -G chaimir -h /seed chaimir

WORKDIR /seed
COPY seed.sh /usr/local/bin/chaimir-sandbox-seed
RUN chmod +x /usr/local/bin/chaimir-sandbox-seed

USER chaimir
ENTRYPOINT ["/usr/local/bin/chaimir-sandbox-seed"]
