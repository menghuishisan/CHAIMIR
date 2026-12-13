# 本文件定义 Go 构建基座镜像,供 Chaimir 后端和 Go 工具镜像多阶段构建复用。
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280

LABEL org.opencontainers.image.title="base/go-builder"
LABEL org.opencontainers.image.description="Chaimir Go builder base image"

# 官方固定 digest 已经包含 Go;项目构建链要求的 make、git 和 curl 在同一固定 Alpine 仓库内显式锁定安装。
RUN apk add --no-cache \
        busybox=1.37.0-r32 \
        busybox-binsh=1.37.0-r32 \
        ssl_client=1.37.0-r32 \
        ca-certificates=20261020-r0 \
        curl=8.23.0-r0 \
        git=2.54.1-r0 \
        make=4.4.1-r4 \
        openssl=3.5.10-r0 \
    && addgroup -g 1000 -S chaimir \
    && adduser -u 1000 -G chaimir -h /src -s /sbin/nologin -S chaimir \
    && mkdir -p /src /out /tmp/go-cache \
    && chown -R 1000:1000 /go /src /out /tmp/go-cache

# 统一构建工作目录,减少各服务镜像重复创建目录逻辑。
ENV GOROOT=/usr/local/go
ENV GOPATH=/go
ENV GOCACHE=/tmp/go-cache
ENV PATH=/usr/local/go/bin:/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
WORKDIR /src
USER 1000:1000

# 构建镜像不运行平台进程,默认输出 Go 版本用于自检和排障。
CMD ["go", "version"]
