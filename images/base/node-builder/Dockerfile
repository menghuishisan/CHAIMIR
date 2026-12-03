# 本文件定义 Node 构建基座镜像,供前端和 Node 工具链镜像多阶段构建复用。
FROM node:26.14.0-alpine3.24@sha256:0b8e30cad39525bc7475b098af04fae90f37a981945a51bc129288087ec9129f

LABEL org.opencontainers.image.title="base/node-builder"
LABEL org.opencontainers.image.description="Chaimir Node builder base image"

# 新版 npm 已包含更新后的内部依赖；Node 26 不再内置 Corepack。
RUN npm install -g --no-audit --no-fund --fetch-timeout=60000 --fetch-retries=3 npm@12.2.3 corepack@0.36.0 \
    && corepack enable pnpm \
    && npm cache clean --force

# 创建非 root 构建用户,后续镜像需要写缓存时应显式使用 BuildKit cache mount。
RUN addgroup -S chaimir \
    && adduser -S -G chaimir -h /src chaimir \
    && chown -R chaimir:chaimir /src

# 统一构建目录,后续镜像在此目录内执行 npm/pnpm 构建。
WORKDIR /src
USER chaimir

# 构建镜像默认输出 Node 版本,用于镜像自检。
CMD ["node", "--version"]
