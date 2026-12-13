# 本文件复用 PostgreSQL 安全基座，按沙箱身份和私有状态域运行索引数据库。
ARG POSTGRES_IMAGE=invalid.invalid/infra/postgres:required
FROM ${POSTGRES_IMAGE}

LABEL org.opencontainers.image.title="infra/postgres-graph"
LABEL org.opencontainers.image.description="Chaimir PostgreSQL instance for sandbox indexing"

USER root
RUN sed -i 's/^postgres:x:70:70:/postgres:x:1000:1000:/' /etc/passwd \
    && sed -i 's/^postgres:x:70:/postgres:x:1000:/' /etc/group \
    && test "$(id -u postgres):$(id -g postgres)" = 1000:1000 \
    && mkdir -p /var/run/postgresql /runtime-state/postgres /workspace \
    && chown -R 1000:1000 /var/lib/postgresql /var/run/postgresql /workspace \
    && chown -R 1000:1000 /runtime-state/postgres

USER 1000:1000
COPY --chmod=0755 entrypoint.sh /usr/local/bin/chaimir-postgres-graph-entrypoint
EXPOSE 5432
ENTRYPOINT ["/usr/local/bin/chaimir-postgres-graph-entrypoint"]
