FROM nats:2.15.3-alpine@sha256:558394a23dd3c36f2d3a64b51865fd09908010e80a542cea5e75c2af543ed62a

LABEL org.opencontainers.image.title="infra/nats"
LABEL org.opencontainers.image.description="Chaimir NATS middleware"

USER root
RUN apk add --no-cache \
        busybox=1.37.0-r21 \
        busybox-binsh=1.37.0-r21 \
        ssl_client=1.37.0-r21 \
        libcrypto3=3.5.10-r0 \
        libssl3=3.5.10-r0 \
    && mkdir -p /data && chown 1000:1000 /data
COPY --chmod=0555 nats-entrypoint.sh /usr/local/bin/chaimir-nats-entrypoint

USER 1000:1000
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/chaimir-nats-entrypoint"]
CMD []
