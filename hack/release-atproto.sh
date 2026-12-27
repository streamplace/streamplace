#!/usr/bin/env bash
# Build/publish artifacts to ATProto (release.software + site.standard.document + Knotless).
set -euo pipefail
cd "$(dirname "$0")/.."
REPO="$PWD"
MODE="${1:-publish}"
case "$MODE" in build|publish) ;; *) echo "unknown release mode: $MODE" >&2; exit 1 ;; esac

if [ "${RELEASE_DRY_RUN:-0}" != "1" ]; then
  : "${SP_RELEASE_PDS:?set SP_RELEASE_PDS to the publishing PDS URL}"
  : "${SP_RELEASE_PASSWORD:?set SP_RELEASE_PASSWORD to the publishing app password}"
fi

HEAD_COMMIT="$(git rev-parse HEAD)"
COMMIT="${RELEASE_COMMIT:-$HEAD_COMMIT}"
if [[ ! "$COMMIT" =~ ^[0-9a-f]{40}$ ]] || [ "$(git rev-parse --verify "$COMMIT^{commit}")" != "$COMMIT" ]; then
  echo "RELEASE_COMMIT must be a full commit ID available in this checkout" >&2
  exit 1
fi
if [ "$MODE" = build ] && [ "$COMMIT" != "$HEAD_COMMIT" ]; then
  echo "build release commit must equal the checkout HEAD" >&2
  exit 1
fi
if [ "$MODE" = build ] && [ -n "$(git status --porcelain --untracked-files=normal)" ]; then
  echo "release-atproto requires a clean source tree; commit source changes before building a pinned release" >&2
  exit 1
fi

if [ "$MODE" = publish ]; then
  # Prebuilt publication runs directly on the host (e.g. Jumbotron) with Node.
  CONTAINER=""
  run() { "$@"; }
else
  . hack/lib/container.sh >&2
fi

PASS_ENV=(STREAMPLACE_VERSION_OVERRIDE CI_COMMIT_TAG)
VERSION="${RELEASE_VERSION:-${VERSION:-${STREAMPLACE_VERSION_OVERRIDE:-}}}"
if [ -z "$VERSION" ]; then
  if [ "$COMMIT" != "$HEAD_COMMIT" ]; then
    echo "publishing a historical commit requires an explicit VERSION or RELEASE_VERSION" >&2
    exit 1
  fi
  VERSION="$(run go run ./pkg/config/git/git.go -v)"
fi
if [[ "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  if [ "$(git rev-parse --verify "refs/tags/$VERSION^{commit}")" != "$COMMIT" ]; then
    echo "stable release version must have a real tag at the release commit" >&2
    exit 1
  fi
  CHANNEL="${RELEASE_CHANNEL:-latest}"
  if [ "$MODE" = build ]; then
    export SP_PRODUCTION_RELEASE=true
  fi
elif [[ "$VERSION" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+)-([0-9a-f]{8,40})$ ]]; then
  BASE="${BASH_REMATCH[1]}"
  HASH="${BASH_REMATCH[2]}"
  if [[ "$COMMIT" != "$HASH"* ]] || ! git merge-base --is-ancestor "refs/tags/$BASE" "$COMMIT"; then
    echo "development version must use the release commit hash and an ancestor version tag" >&2
    exit 1
  fi
  CHANNEL="${RELEASE_CHANNEL:-next}"
else
  echo "release version must be vX.Y.Z or vX.Y.Z-HASH" >&2
  exit 1
fi
export STREAMPLACE_VERSION_OVERRIDE="$VERSION"
export VERSION

ARTIFACTS="$(realpath "${RELEASE_ARTIFACTS:-bin}")"
if [ "$MODE" = build ] && [ "$ARTIFACTS" != "$REPO/bin" ]; then
  echo "release-atproto builds into bin; use publish-atproto for an existing artifact directory" >&2
  exit 1
fi

if [ "$MODE" = build ]; then
  make all VERSION="$VERSION"
fi

PASS_ENV=(SP_RELEASE_PDS SP_RELEASE_DID SP_RELEASE_IDENTIFIER SP_RELEASE_PASSWORD)
run node hack/release-atproto.mjs "$MODE" "$ARTIFACTS" "$VERSION" "$COMMIT" \
  "$CHANNEL" "${RELEASE_CHANGELOG:-}" "${RELEASE_DRY_RUN:-0}" "${MAC_HOST:-}" "${RELEASE_NOTES_FILE:-}"
