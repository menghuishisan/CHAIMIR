# 本文件构建 M4 扩展仿真包通用运行器镜像。
#
# 它是一个**通用运行器,不是某个仿真的镜像**:镜像内只有平台自己的装配器与 stdio-json 协议实现,
# 不含任何仿真算法。新增教师扩展包不新增镜像 —— 包正文由后端按会话经 k8s exec stdin 投递
# (见 docs/总-镜像与容器设计.md §六之一)。
#
# 运行时代码来自 frontend/packages/sim-sdk:容器宿主与浏览器 Worker 宿主共用同一个 SimEngine,
# 引擎有两份实现就必然漂移,而漂移的表现是"同一个 seed 在两个宿主跑出两条过程"。
# 因此这里不复制脚本,而是从 sim-sdk 源码编译容器入口(pnpm build:container)。
ARG NODE_BUILDER_IMAGE=invalid.invalid/base/node-builder:required
FROM ${NODE_BUILDER_IMAGE} AS builder

USER root
WORKDIR /src/frontend
COPY frontend/package.json ./

# 使用仓库声明的 pnpm 版本,避免 CI 与本地工具链分叉。
RUN for attempt in 1 2 3 4 5; do \
        if corepack install; then break; fi; \
        if [ "$attempt" -eq 5 ]; then exit 1; fi; \
        sleep $((attempt * 3)); \
    done

COPY frontend/pnpm-lock.yaml frontend/pnpm-workspace.yaml ./
COPY frontend/packages/sim-sdk/package.json ./packages/sim-sdk/package.json

RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm config set fetch-retries 3 \
    && pnpm config set fetch-timeout 60000 \
    && pnpm config set network-concurrency 8 \
    && pnpm install --frozen-lockfile --filter @chaimir/sim-sdk
COPY frontend/tsconfig.base.json ./
COPY frontend/packages/sim-sdk ./packages/sim-sdk
RUN pnpm --filter @chaimir/sim-sdk build:container

FROM ${NODE_BUILDER_IMAGE}

LABEL org.opencontainers.image.title="sim/package-runner"
LABEL org.opencontainers.image.description="Chaimir M4 extension simulation package runner"

USER root
# 运行器只执行 Node 入口,不需要 npm/npx;移除包管理器及其依赖,避免把构建期漏洞带入运行层。
RUN rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack \
        /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /usr/local/bin/pnpm /usr/local/bin/pnpx \
        /usr/local/bin/yarn /usr/local/bin/yarnpkg \
    && mkdir -p /opt/sim-runner /tmp/sim-bundle \
    && chown -R chaimir:chaimir /opt/sim-runner /tmp/sim-bundle

# 产物是 CommonJS(tsconfig.container.json 用 NodeNext + .js 后缀),
# 显式声明 type 以免继承到别处的 ESM 判定。
COPY --from=builder --chown=chaimir:chaimir /src/frontend/packages/sim-sdk/dist/ /opt/sim-runner/
RUN printf '{\n  "name": "chaimir-sim-runner",\n  "private": true,\n  "type": "commonjs"\n}\n' > /opt/sim-runner/package.json \
    && chown chaimir:chaimir /opt/sim-runner/package.json

USER chaimir
WORKDIR /opt/sim-runner

# 容器由后端经 k8s exec 逐命令驱动:每次 exec 起一个短命进程读一行命令、写一行响应后退出。
# Pod 常驻进程只用于保持就绪(idle_command 由能力目录给出),故此处 ENTRYPOINT 即命令入口。
ENTRYPOINT ["node", "/opt/sim-runner/runtime/containerMain.js"]
