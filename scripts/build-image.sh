#!/usr/bin/env bash
# Builds the linux/arm/v5 image and a RouterOS-importable archive (dist/, git-ignored via .gitignore/.dockerignore).
#
# Archive format: MikroTik's docs build with `buildx --output type=docker` and upload that archive,
# so we do the same (needs a docker-container builder; the default docker driver rejects it and
# Docker Desktop's `docker save` emits a larger containerd-store hybrid layout).
# Modern Docker emits a hybrid archive (manifest.json + OCI index.json/blobs/, gzip layers), which
# RouterOS handles inconsistently for arm32. So the buildx output is converted with
# scripts/to-classic-archive.py into the classic `docker save` layout (uncompressed
# <id>/layer.tar + manifest.json + repositories) that RouterOS was built around.
# dist/mikroarm5-dashboards-armv5.tar      -> classic layout, upload this one to the router
# dist/mikroarm5-dashboards-armv5-oci.tar  -> raw buildx output (fallback)
# See https://help.mikrotik.com/docs/spaces/ROS/pages/84901929/Container
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION=$(git describe --always --dirty 2>/dev/null || echo dev)
TAG=mikroarm5-dashboards:latest
OUT=dist/mikroarm5-dashboards-armv5.tar
RAW=dist/mikroarm5-dashboards-armv5-oci.tar
mkdir -p dist

docker buildx build --platform linux/arm/v5 --build-arg "VERSION=$VERSION" -t "$TAG" --load .
# type=docker needs a docker-container builder (the default docker driver rejects it).
BUILDER=mikroarm5-builder
docker buildx inspect "$BUILDER" >/dev/null 2>&1 || docker buildx create --name "$BUILDER" --driver docker-container >/dev/null
rm -f "$OUT" "$RAW"
docker buildx build --builder "$BUILDER" --platform linux/arm/v5 --build-arg "VERSION=$VERSION" -t "$TAG" \
  --output "type=docker,dest=$RAW" .
python3 -I scripts/to-classic-archive.py "$RAW" "$OUT" "$TAG"

echo "version: $VERSION"
echo "archive: $OUT ($(du -h "$OUT" | cut -f1), $(wc -c < "$OUT" | tr -d ' ') bytes)"
