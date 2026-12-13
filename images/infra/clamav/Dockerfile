# 本文件定义 ClamAV clamd 的安全薄封装,签名数据由 FreshClam 写入声明的数据卷。
FROM docker.io/clamav/clamav@sha256:548d1393f9623108e24867107d0efe13ff29b9bff6a2a52efe7d9541f8d10a2b

# 官方固定 Alpine 运行层已包含匹配的加密依赖，不在构建期升级系统包或烘焙重复签名库。

LABEL org.opencontainers.image.title="infra/clamav"
LABEL org.opencontainers.image.description="Chaimir ClamAV middleware on the official ClamAV Alpine runtime"

COPY entrypoint.sh /usr/local/bin/chaimir-clamav-entrypoint
RUN mkdir -p /var/lib/clamav /run/clamav /tmp/clamav \
    && chown -R 100:101 /var/lib/clamav /run/clamav /tmp/clamav /usr/local/bin/chaimir-clamav-entrypoint \
    && chmod 0755 /usr/local/bin/chaimir-clamav-entrypoint

USER 100:101
EXPOSE 3310 7357
ENTRYPOINT ["/usr/local/bin/chaimir-clamav-entrypoint"]
