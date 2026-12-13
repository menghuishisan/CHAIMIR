# 本文件定义最小运行时基座镜像,用于纯静态二进制服务的最终阶段。
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.title="base/runtime-min"
LABEL org.opencontainers.image.description="Chaimir minimal non-root runtime base image"

# distroless nonroot 镜像已内置非 root 用户,这里不再额外创建用户。
USER nonroot:nonroot
