# syntax=docker/dockerfile:1

# The build stage runs natively and cross-compiles (pure Go, no cgo), so
# multi-arch builds need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT
ARG VERSION=dev COMMIT=none DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w \
      -X github.com/johnbuluba/rreading-glasses-proxy/internal/version.Version=${VERSION} \
      -X github.com/johnbuluba/rreading-glasses-proxy/internal/version.Commit=${COMMIT} \
      -X github.com/johnbuluba/rreading-glasses-proxy/internal/version.Date=${DATE}" \
      -o /out/rreading-glasses-proxy ./cmd/rreading-glasses-proxy
# Default location of the sqlite cache; owned by the runtime user so a fresh
# Docker volume mounted here is writable.
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/rreading-glasses-proxy /usr/local/bin/rreading-glasses-proxy
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8788 9090
# Numeric so Kubernetes runAsNonRoot can verify it without runAsUser.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/rreading-glasses-proxy"]
