# 本文件定义 Node 构建基座镜像,供前端和 Node 工具链镜像多阶段构建复用。
FROM node:26.14.0-alpine3.25@sha256:454d0b047f8c94058fee4e5c4c05c6ff84eb61989321c334cbb6f343f295a9eb

LABEL org.opencontainers.image.title="base/node-builder"
LABEL org.opencontainers.image.description="Chaimir Node builder base image"

# Corepack 按项目声明安装唯一包管理器；上游 npm 仅用于引导，不能进入构建基座。
ENV COREPACK_HOME=/opt/corepack COREPACK_ENABLE_AUTO_PIN=0
COPY frontend/package.json /tmp/chaimir-package.json
RUN npm install -g --no-audit --no-fund --fetch-timeout=60000 --fetch-retries=3 corepack@0.37.0 \
    && corepack enable pnpm \
    && corepack install --global "$(node -p "require('/tmp/chaimir-package.json').packageManager")" \
    && pnpm --version \
    && rm -rf /opt/corepack/v1/pnpm/*/dist \
    && rm -rf /usr/local/lib/node_modules/npm /usr/local/bin/npm /usr/local/bin/npx \
        /opt/yarn-* /usr/local/bin/yarn /usr/local/bin/yarnpkg /root/.npm \
    && rm /tmp/chaimir-package.json

RUN mkdir -p /src && chown node:node /src

WORKDIR /src
USER node

# 构建镜像默认输出 Node 版本,用于镜像自检。
CMD ["node", "--version"]
