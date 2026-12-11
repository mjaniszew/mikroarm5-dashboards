#!/usr/bin/env bash
# Builds the linux/arm/v5 image and a RouterOS-importable archive (dist/, git-ignored via .gitignore/.dockerignore).
#
# Archive format: MikroTik's docs build with `buildx --output type=docker` and upload that archive,
# so we do the same (needs a docker-container builder; the default docker driver rejects it and
# Docker Desktop's `docker save` emits a larger containerd-store hybrid layout).
# Modern Docker emits a hybrid archive (manifest.json + OCI index.json/blobs/). Reports say
# RouterOS 7.x accepts it for simple single-arch images, but arm32 is less tested. If import fails:
#   skopeo copy docker-archive:in.tar docker-archive:out.tar   (or the oci2mtk converter)
# See https://help.mikrotik.com/docs/spaces/ROS/pages/84901929/Container
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION=$(git describe --always --dirty 2>/dev/null || echo dev)
TAG=mikroarm5-dashboards:latest
OUT=dist/mikroarm5-dashboards-armv5.tar
mkdir -p dist

docker buildx build --platform linux/arm/v5 --build-arg "VERSION=$VERSION" -t "$TAG" --load .
# type=docker needs a docker-container builder (the default docker driver rejects it).
BUILDER=mikroarm5-builder
docker buildx inspect "$BUILDER" >/dev/null 2>&1 || docker buildx create --name "$BUILDER" --driver docker-container >/dev/null
rm -f "$OUT"
docker buildx build --builder "$BUILDER" --platform linux/arm/v5 --build-arg "VERSION=$VERSION" -t "$TAG" \
  --output "type=docker,dest=$OUT" .

echo "version: $VERSION"
echo "archive: $OUT ($(du -h "$OUT" | cut -f1), $(wc -c < "$OUT" | tr -d ' ') bytes)"
