#!/usr/bin/env bash
# Build and push the linux/arm/v5 image to a registry. Run `docker login <registry>` first.
# Usage: IMAGE=registry/user/mikroarm5-dashboards scripts/publish.sh [--version TAG] [--no-latest]
#   Pushes $IMAGE:<version> (default: git describe, as scripts/build-image.sh) and, unless --no-latest, $IMAGE:latest.
# Refuse to be sourced (`. ./scripts/publish.sh`): `set -euo pipefail` and `exit` would leak into, or
# close, the caller's interactive shell. Works for bash and zsh; must run before `set`.
if { [ -n "${ZSH_EVAL_CONTEXT:-}" ] && case "$ZSH_EVAL_CONTEXT" in *:file*) true ;; *) false ;; esac; } \
  || { [ -n "${BASH_VERSION:-}" ] && [ "${BASH_SOURCE[0]}" != "$0" ]; }; then
  echo "scripts/publish.sh must be executed, not sourced. Run: ./scripts/publish.sh $*" >&2
  return 1
fi
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
PLATFORM="linux/arm/v5"
VERSION=""; LATEST=1
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION="${2:-}"; shift 2 ;;
    --no-latest) LATEST=0; shift ;;
    -h|--help) sed -n '2,4p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
: "${IMAGE:?IMAGE must be set, e.g. IMAGE=docker.io/<user>/mikroarm5-dashboards}"
[ -n "$VERSION" ] || VERSION="$(git -C "$ROOT_DIR" describe --always --dirty 2>/dev/null || echo dev)"
# Docker tag rules: [A-Za-z0-9_][A-Za-z0-9_.-]{0,127}
if ! printf '%s' "$VERSION" | grep -Eq '^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$'; then
  echo "invalid version tag: $VERSION" >&2; exit 2
fi
case "$VERSION" in
  *-dirty) echo "warning: uncommitted changes; publishing $VERSION (pass --version to choose a tag)" >&2 ;;
esac

tags=(--tag "$IMAGE:$VERSION")
if [ "$LATEST" = 1 ]; then tags+=(--tag "$IMAGE:latest"); fi
echo "Publishing mikroarm5-dashboards $VERSION for $PLATFORM -> ${tags[*]}"
exec docker buildx build --pull --platform "$PLATFORM" --build-arg "VERSION=$VERSION" \
  "${tags[@]}" --push "$ROOT_DIR"
