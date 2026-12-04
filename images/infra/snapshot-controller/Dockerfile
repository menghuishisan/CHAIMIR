FROM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS builder
ARG TARGETARCH
ARG GO_MODULE_PROXY=
ENV GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}"
WORKDIR /src
RUN curl --fail --location --retry 5 --retry-all-errors --connect-timeout 20 --max-time 300 \
      -o /tmp/snapshotter.tar.gz https://codeload.github.com/kubernetes-csi/external-snapshotter/tar.gz/5aab051d1af135e2c852f6fb7fc27fa709d877bf \
    && echo 'a1d341aebe9af93e01b55e5720ae042906f17dafa85e9ec63071b3d28cf0798d  /tmp/snapshotter.tar.gz' | sha256sum -c - \
    && tar -xzf /tmp/snapshotter.tar.gz --strip-components=1 \
    && rm /tmp/snapshotter.tar.gz
# Override vulnerable dependencies in the fixed upstream release without modifying controller code.
RUN export GOPROXY="${GO_MODULE_PROXY:-https://proxy.golang.org,direct}" \
    && GOFLAGS=-mod=mod go get ./cmd/snapshot-controller \
      github.com/google/cel-go@v0.30.0 \
      go.etcd.io/etcd/client/pkg/v3@v3.6.14 \
      go.opentelemetry.io/otel/sdk@v1.47.0 \
      go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc@v1.47.0 \
      golang.org/x/crypto@v0.59.0 \
      golang.org/x/net@v0.62.0 \
      google.golang.org/grpc@v1.83.2 \
    && go build -mod=readonly -trimpath -buildvcs=false \
      -ldflags='-s -w -X main.version=v8.5.0' -o /out/snapshot-controller ./cmd/snapshot-controller

FROM gcr.io/distroless/static-debian12:nonroot@sha256:b7bb25d9f7c31d2bdd1982feb4dafcaf137703c7075dbe2febb41c24212b946f
COPY --from=builder /out/snapshot-controller /snapshot-controller
COPY --from=builder /src/LICENSE /licenses/external-snapshotter.LICENSE
USER 65532:65532
ENTRYPOINT ["/snapshot-controller"]
