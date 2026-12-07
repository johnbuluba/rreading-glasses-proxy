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

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/rreading-glasses-proxy /usr/local/bin/rreading-glasses-proxy
EXPOSE 8788 9090
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/rreading-glasses-proxy"]
