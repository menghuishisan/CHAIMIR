# 本文件定义 Blockscout 区块链浏览器工具镜像,从固定官方源码重建 Web 与索引器。
ARG NODE_BUILDER_IMAGE=invalid.invalid/base/node-builder:required
ARG BLOCKSCOUT_BUILD_IMAGE=invalid.invalid/base/blockscout-build:required
ARG BLOCKSCOUT_RUNTIME_IMAGE=invalid.invalid/base/blockscout-runtime:required
ARG BLOCKSCOUT_SOURCE_URL=https://github.com/blockscout/blockscout/archive/refs/tags/v12.1.0.tar.gz
ARG BLOCKSCOUT_SOURCE_SHA256=15c2b24fd2e9ca1d5e97909a7f22b60e48f55d2568b3acae06e9f810c30a798b

FROM ${BLOCKSCOUT_BUILD_IMAGE} AS blockscout-deps
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 || { echo "tool/blockscout requires linux/amd64" >&2; exit 1; }

ARG BLOCKSCOUT_SOURCE_URL
ARG BLOCKSCOUT_SOURCE_SHA256
ENV MIX_ENV=prod
ENV MIX_HOME=/opt/mix
ENV DISABLE_WEBAPP=false
ENV ADMIN_PANEL_ENABLED=false
ENV ERL_FLAGS="+S 4:4"
ENV MIX_OS_DEPS_COMPILE_PARTITION_COUNT=4

USER root
WORKDIR /app
COPY database-url.patch /tmp/chaimir-database-url.patch
ADD ${BLOCKSCOUT_SOURCE_URL} /tmp/blockscout-source.tar.gz
RUN echo "${BLOCKSCOUT_SOURCE_SHA256}  /tmp/blockscout-source.tar.gz" | sha256sum -c - \
    && apk --no-cache --update add alpine-sdk gmp-dev automake libtool inotify-tools autoconf python3 file gcompat libstdc++ curl ca-certificates git make bash ffmpeg-dev pkgconfig \
    && tar -xzf /tmp/blockscout-source.tar.gz -C /app --strip-components=1 \
    && rm -f /tmp/blockscout-source.tar.gz \
    && git apply --check /tmp/chaimir-database-url.patch \
    && git apply /tmp/chaimir-database-url.patch \
    && rm -f /tmp/chaimir-database-url.patch \
    && sed -i \
        -e '/{BlocksIndexedCounter, name: BlocksIndexedCounter},/d' \
        -e '/{InternalTransactionsIndexedCounter, name: InternalTransactionsIndexedCounter},/d' \
        -e 's/{Absinthe.Subscription, Endpoint}/{Absinthe.Subscription, Endpoint},/' \
        -e '/{Absinthe.Subscription, Endpoint}/a\\          {BlocksIndexedCounter, name: BlocksIndexedCounter},' \
        -e '/{Absinthe.Subscription, Endpoint}/a\\          {InternalTransactionsIndexedCounter, name: InternalTransactionsIndexedCounter},' \
        apps/block_scout_web/lib/block_scout_web/application.ex
COPY security-deps.patch /tmp/chaimir-security-deps.patch
RUN git apply --check /tmp/chaimir-security-deps.patch \
    && git apply /tmp/chaimir-security-deps.patch \
    && rm /tmp/chaimir-security-deps.patch
RUN mix local.hex 2.7.0 --force \
    && mix local.rebar --force \
    && mix deps.get \
    && rm deps/cloak/lib/cloak/ciphers/aes_ctr.ex \
        deps/cloak/lib/cloak/ciphers/deprecated/aes_ctr.ex \
        deps/cloak_ecto/lib/cloak_ecto/types/pbkdf2.ex \
    && mix deps.compile --skip-umbrella-children
COPY assets.patch /tmp/chaimir-assets.patch
RUN git apply --check /tmp/chaimir-assets.patch \
    && git apply /tmp/chaimir-assets.patch \
    && rm /tmp/chaimir-assets.patch

FROM ${NODE_BUILDER_IMAGE} AS blockscout-assets
ENV NODE_OPTIONS=--max-old-space-size=3072
ENV GOMAXPROCS=2

USER root
WORKDIR /src/blockscout
COPY --from=blockscout-deps /app/apps/block_scout_web/assets /src/blockscout/apps/block_scout_web/assets
COPY --from=blockscout-deps /app/deps/phoenix /src/blockscout/deps/phoenix
COPY --from=blockscout-deps /app/deps/phoenix_html /src/blockscout/deps/phoenix_html
COPY pnpm-workspace.yaml /src/blockscout/apps/block_scout_web/assets/pnpm-workspace.yaml
COPY pnpm-lock.yaml /src/blockscout/apps/block_scout_web/assets/pnpm-lock.yaml
RUN chown -R node:node /src/blockscout

USER node
WORKDIR /src/blockscout/apps/block_scout_web/assets
RUN rm package-lock.json \
    && pnpm install --frozen-lockfile --ignore-scripts
RUN pnpm run deploy --progress

FROM blockscout-deps AS blockscout-build

COPY --from=blockscout-assets /src/blockscout/apps/block_scout_web/priv/static /app/apps/block_scout_web/priv/static
COPY runtime-config.patch /tmp/runtime-config.patch
RUN patch -p1 --forward < /tmp/runtime-config.patch \
    && mix compile \
    && mix do --app block_scout_web phx.digest \
    && mkdir -p /opt/release \
    && mix release blockscout \
    && mv _build/${MIX_ENV}/rel/blockscout /opt/release/blockscout

FROM ${BLOCKSCOUT_RUNTIME_IMAGE}

LABEL org.opencontainers.image.title="tool/blockscout"
LABEL org.opencontainers.image.description="Chaimir Blockscout EVM explorer source-rebuild image"

ARG BLOCKSCOUT_USER=blockscout
ARG BLOCKSCOUT_GROUP=blockscout
ARG BLOCKSCOUT_UID=1000
ARG BLOCKSCOUT_GID=1000
ENV DISABLE_WEBAPP=false
ENV ADMIN_PANEL_ENABLED=false
ENV RELEASE_VERSION=12.1.0
ENV BLOCKSCOUT_VERSION=v12.1.0.+commit.066e39b5
ENV MIX_ENV=prod
ENV LANG=C.UTF-8
ENV RELEASE_TMP=/tmp

USER root
RUN apk --no-cache --update add \
    ca-certificates jq curl ffmpeg=8.1.4-r0 \
    gmp libgcc libstdc++ ncurses-libs \
    busybox=1.37.0-r32 \
    busybox-binsh=1.37.0-r32 \
    libcrypto3=3.5.10-r0 \
    libssl3=3.5.10-r0 \
    openssl=3.5.10-r0 \
    musl=1.2.6-r3 \
    musl-utils=1.2.6-r3 \
    zlib=1.4-r0 \
    && addgroup --system --gid ${BLOCKSCOUT_GID} ${BLOCKSCOUT_GROUP} \
    && adduser --system --uid ${BLOCKSCOUT_UID} --ingroup ${BLOCKSCOUT_GROUP} --disabled-password ${BLOCKSCOUT_USER}
COPY --from=blockscout-build --chown=${BLOCKSCOUT_USER}:${BLOCKSCOUT_GROUP} /opt/release/blockscout /app
COPY --from=blockscout-build --chown=${BLOCKSCOUT_USER}:${BLOCKSCOUT_GROUP} /app/config/config_helper.exs /app/config/config_helper.exs
COPY --from=blockscout-build --chown=${BLOCKSCOUT_USER}:${BLOCKSCOUT_GROUP} /app/config/config_helper.exs /app/releases/${RELEASE_VERSION}/config_helper.exs
COPY --from=blockscout-build --chown=${BLOCKSCOUT_USER}:${BLOCKSCOUT_GROUP} /app/config/assets/precompiles-arbitrum.json /app/config/assets/precompiles-arbitrum.json
RUN mkdir -p /app/dets /app/temp /app/logs /workspace \
    && chown -R ${BLOCKSCOUT_USER}:${BLOCKSCOUT_GROUP} /app /workspace

COPY entrypoint.sh /usr/local/bin/chaimir-blockscout-entrypoint
RUN chmod +x /usr/local/bin/chaimir-blockscout-entrypoint

USER ${BLOCKSCOUT_UID}:${BLOCKSCOUT_GID}
WORKDIR /app
EXPOSE 4000
