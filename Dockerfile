# syntax=docker/dockerfile:1

# Build always runs on the native host platform and cross-compiles (no QEMU needed for compiling).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
RUN apk add --no-cache ca-certificates
ARG TARGETOS TARGETARCH TARGETVARIANT
ARG VERSION=dev
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
# GOARM is derived from the buildx variant (linux/arm/v5 -> 5); empty for non-arm targets.
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/mikroarm5-dashboards ./cmd/mikroarm5-dashboards

# Dev-only fake RouterOS server, used by scripts/docker-smoke.sh (--target fakerouteros).
FROM build AS fakerouteros-build
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fakerouteros ./cmd/fakerouteros

FROM scratch AS fakerouteros
COPY --from=fakerouteros-build /out/fakerouteros /fakerouteros
ENTRYPOINT ["/fakerouteros"]

# Final image (last stage = default target).
# Runs as root: RouterOS container mounts are typically root-owned. To drop privileges,
# use `--user` with a volume writable by that uid.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/mikroarm5-dashboards /mikroarm5-dashboards
ENV DATA_DIR=/data LISTEN_ADDR=:8080
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/mikroarm5-dashboards"]
