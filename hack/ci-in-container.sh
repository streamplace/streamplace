#!/usr/bin/env bash
# Run a CI build command inside the pinned builder container using Docker.
# Pulls ghcr.io/streamplace/streamplace:builder-<DOCKERFILE_HASH> directly when
# available, falling back to building docker/build.Dockerfile only when the
# pinned hash is not yet published (e.g. a fork PR modifying docker/).
#
# Preserves host runner file ownership on /app and /ci-cache so post-step
# artifact uploads and actions/cache saves never hit root permission errors.
set -euo pipefail

cd "$(dirname "$0")/.."

if [ $# -eq 0 ]; then
  echo "usage: hack/ci-in-container.sh <command>" >&2
  exit 2
fi

CMD="$*"
HASH="$(sed -n 's/^[[:space:]]*DOCKERFILE_HASH:[[:space:]]*//p' .ci/dockerfile-hash.yaml | head -1)"
if [ -z "$HASH" ]; then
  echo "ci-in-container: missing DOCKERFILE_HASH in .ci/dockerfile-hash.yaml" >&2
  exit 1
fi

PINNED_IMAGE="ghcr.io/streamplace/streamplace:builder-$HASH"
BUILDER_TARGET="${BUILDER_TARGET:-builder-no-darwin}"
IMAGE="$PINNED_IMAGE"

if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  echo "Pulling builder image $IMAGE..."
  if ! docker pull -q "$IMAGE"; then
    echo "Pinned image $IMAGE not found in registry; building $BUILDER_TARGET locally..."
    IMAGE="local/streamplace:$BUILDER_TARGET"
    DOCKER_BUILDKIT=1 docker build \
      --target="$BUILDER_TARGET" \
      --build-arg "TARGETARCH=amd64" \
      --build-arg "DOCKERFILE_HASH=$HASH" \
      --cache-from "ghcr.io/streamplace/streamplace:builder-buildcache" \
      -f docker/build.Dockerfile \
      -t "$IMAGE" .
  fi
fi

HOST_CACHE_DIR="${CI_HOST_CACHE_DIR:-$HOME/.cache/sp-ci}"
HOST_PNPM_STORE="${CI_HOST_PNPM_STORE:-$HOME/.local/share/pnpm/store}"
HOST_GRADLE_HOME="${CI_HOST_GRADLE_HOME:-$HOME/.gradle}"
HOST_ANDROID_CACHE="${CI_HOST_ANDROID_CACHE:-$HOME/.cache/sp-android-sdk}"
mkdir -p "$HOST_CACHE_DIR" "$HOST_PNPM_STORE" "$HOST_GRADLE_HOME" \
  "$HOST_ANDROID_CACHE/ndk" "$HOST_ANDROID_CACHE/platforms" \
  "$HOST_ANDROID_CACHE/build-tools" "$HOST_ANDROID_CACHE/platform-tools"

HOST_UID="$(id -u)"
HOST_GID="$(id -g)"

docker run --rm \
  -e STREAMPLACE_IGNORE_LEAKS="${STREAMPLACE_IGNORE_LEAKS:-true}" \
  -e STREAMPLACE_TEST_COUNT="${STREAMPLACE_TEST_COUNT:-1}" \
  -e CI=true \
  -e GITHUB_ACTION="${GITHUB_ACTION:-true}" \
  -e HOST_UID="$HOST_UID" \
  -e HOST_GID="$HOST_GID" \
  -e CI_CACHE_ROOT=/ci-cache \
  -e GRADLE_USER_HOME=/ci-gradle \
  -v "$PWD:/app" \
  -v "$HOST_CACHE_DIR:/ci-cache" \
  -v "$HOST_PNPM_STORE:/ci-pnpm-store" \
  -v "$HOST_GRADLE_HOME:/ci-gradle" \
  -v "$HOST_ANDROID_CACHE/ndk:/opt/android-sdk/ndk" \
  -v "$HOST_ANDROID_CACHE/platforms:/opt/android-sdk/platforms" \
  -v "$HOST_ANDROID_CACHE/build-tools:/opt/android-sdk/build-tools" \
  -v "$HOST_ANDROID_CACHE/platform-tools:/opt/android-sdk/platform-tools" \
  -w /app \
  "$IMAGE" \
  bash -euo pipefail -c '
    fix_perms() {
      chown -R "$HOST_UID:$HOST_GID" /app /ci-cache /ci-pnpm-store /ci-gradle /opt/android-sdk/ndk /opt/android-sdk/platforms /opt/android-sdk/build-tools /opt/android-sdk/platform-tools 2>/dev/null || true
    }
    trap "sp_ci_print_cache_stats 2>/dev/null || true; fix_perms" EXIT
    git config --global --add safe.directory "*"
    corepack enable >/dev/null 2>&1 || true
    pnpm config set store-dir /ci-pnpm-store --global >/dev/null 2>&1 || true
    . hack/ci-cache-env.sh
    eval "$1"
  ' _ "$CMD"
