# Build stage runs on the build host's native platform and cross-compiles for
# the target, so multi-arch builds (buildx) don't need QEMU-emulated Go builds.
FROM --platform=$BUILDPLATFORM golang:1.27.3-alpine3.24 AS builder

ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
# Version string reported by `glance --version` and the UI. CI passes the git tag.
ARG VERSION=dev

WORKDIR /app
COPY . /app
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -ldflags "-s -w -X github.com/glanceapp/glance/internal/glance.buildVersion=${VERSION}" .

FROM alpine:3.24.3

WORKDIR /app
COPY --from=builder /app/glance .

EXPOSE 8080/tcp
ENTRYPOINT ["/app/glance", "--config", "/app/config/glance.yml"]
