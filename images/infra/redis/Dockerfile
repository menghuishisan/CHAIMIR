# 本文件定义 Redis 官方镜像的安全薄封装,只升级系统包并固定非 root 运行。
FROM redis:8.12.0-alpine@sha256:5af80107c1eeecb484a2269b80a26d12bfa6521787da4663bd9f19f60a163483

LABEL org.opencontainers.image.title="infra/redis"
LABEL org.opencontainers.image.description="Chaimir Redis middleware thin wrapper"

USER root
RUN apk add --no-cache --upgrade \
        openssl=3.5.10-r0 \
        setpriv=2.41.6-r1 \
    && chown -R redis:redis /data

COPY redis-entrypoint.sh /usr/local/bin/chaimir-redis-entrypoint
COPY redis-probe.sh /usr/local/bin/chaimir-redis-probe
RUN chmod 0555 /usr/local/bin/chaimir-redis-entrypoint /usr/local/bin/chaimir-redis-probe

USER redis
WORKDIR /data
EXPOSE 6379
ENTRYPOINT ["/usr/local/bin/chaimir-redis-entrypoint"]
