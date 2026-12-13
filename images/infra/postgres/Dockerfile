# 本文件定义 PostgreSQL 官方镜像的安全薄封装,移除不再需要的 gosu 并固定非 root 运行。
FROM postgres:19.0-alpine@sha256:cac45fb483caee3668946088a1c0532db89d5285c28dbfeac889b4068296e06f

LABEL org.opencontainers.image.title="infra/postgres"
LABEL org.opencontainers.image.description="Chaimir PostgreSQL middleware thin wrapper"

USER root
RUN apk add --no-cache \
        busybox=1.37.0-r32 \
        busybox-binsh=1.37.0-r32 \
        ssl_client=1.37.0-r32 \
        libxml2=2.13.9-r5 \
        c-ares=1.34.9-r0 \
        libuuid=2.42.3-r1 \
        openssl=3.5.10-r0 \
    && rm -f /usr/local/bin/gosu

COPY postgres-probe.sh /usr/local/bin/chaimir-postgres-probe
RUN chmod 0555 /usr/local/bin/chaimir-postgres-probe

USER postgres
WORKDIR /var/lib/postgresql
EXPOSE 5432
