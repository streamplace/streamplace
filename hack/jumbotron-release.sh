#!/usr/bin/env bash
# Single-command local release on Jumbotron:
#   make jumbotron-release VERSION=v0.13.13
#
# 1. Downloads and CID-verifies unsigned staged artifacts from the CI ATProto repo.
# 2. Signs macOS (rcodesign + notarization + DMG) and Android locally.
# 3. Tags the verified commit vX.Y.Z and pushes the tag to Knotless (and origin).
# 4. Publishes to release.software + site.standard.document + Knotless release.
# 5. Publishes Debian APT repo (R2), Homebrew tap, and npm packages.
set -euo pipefail

cd "$(dirname "$0")/.."
VERSION="${VERSION:-${1:-}}"
if [ -z "$VERSION" ]; then
  VERSION="$(node -e 'console.log("v" + JSON.parse(require("fs").readFileSync("lerna.json","utf8")).version)')"
fi
if [[ ! "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "VERSION must be vX.Y.Z, got: $VERSION" >&2
  exit 1
fi

DRY_RUN="${RELEASE_DRY_RUN:-0}"
SKIP_PUBLISH_EXTRAS="${SKIP_PUBLISH_EXTRAS:-0}"

if [ -n "$(git status --porcelain --untracked-files=normal)" ]; then
  echo "jumbotron-release requires a clean checkout" >&2
  exit 1
fi

STAGED_DIR="$(mktemp -d "${TMPDIR:-/tmp}/streamplace-jumbotron.XXXXXX")"
trap 'rm -rf "$STAGED_DIR"' EXIT

echo "==> downloading staged artifacts for $VERSION from CI ATProto repo"
META_JSON="$(node js/streamplace/scripts/ci-artifacts.mjs download \
  --version "$VERSION" \
  --out "$STAGED_DIR")"
COMMIT="$(printf '%s' "$META_JSON" | node -e 'console.log(JSON.parse(require("fs").readFileSync(0,"utf8")).commit)')"

HEAD_COMMIT="$(git rev-parse HEAD)"
if [ "$COMMIT" != "$HEAD_COMMIT" ]; then
  echo "checkout HEAD ($HEAD_COMMIT) does not match staged commit ($COMMIT)" >&2
  echo "run: git checkout $COMMIT" >&2
  exit 1
fi

mkdir -p bin
shopt -s nullglob
for f in "$STAGED_DIR"/*; do
  base="${f##*/}"
  case "$base" in
    "streamplace-${VERSION}-sign-input.tar.gz") continue ;;
    "streamplace-${VERSION}-android-release-unsigned.aab") continue ;;
    *) cp -f "$f" "bin/$base" ;;
  esac
done

echo "==> signing macOS artifacts locally"
SIGN_INPUT="$STAGED_DIR/streamplace-${VERSION}-sign-input.tar.gz"
if [ ! -f "$SIGN_INPUT" ]; then
  echo "missing staged macOS sign-input tarball: $SIGN_INPUT" >&2
  exit 1
fi
bash hack/sign-release.sh "$SIGN_INPUT"

echo "==> signing Android release artifacts locally"
UNSIGNED_AAB="$STAGED_DIR/streamplace-${VERSION}-android-release-unsigned.aab"
if [ ! -f "$UNSIGNED_AAB" ]; then
  echo "missing staged unsigned Android AAB: $UNSIGNED_AAB" >&2
  exit 1
fi
bash hack/sign-android.sh "$VERSION" "$UNSIGNED_AAB"

echo "==> verifying/creating git tag $VERSION at $COMMIT"
if git rev-parse -q --verify "refs/tags/$VERSION^{commit}" >/dev/null; then
  TAG_COMMIT="$(git rev-parse --verify "refs/tags/$VERSION^{commit}")"
  if [ "$TAG_COMMIT" != "$COMMIT" ]; then
    echo "tag $VERSION already exists at $TAG_COMMIT (expected $COMMIT)" >&2
    exit 1
  fi
else
  git tag -a "$VERSION" -m "Release $VERSION" "$COMMIT"
fi

if [ "$DRY_RUN" != "1" ]; then
  if git remote get-url knotless >/dev/null 2>&1; then
    git push knotless "refs/tags/$VERSION"
  fi
  if git remote get-url origin >/dev/null 2>&1; then
    git push origin "refs/tags/$VERSION"
  fi
fi

echo "==> extracting terse changelog notes for $VERSION"
NOTES_FILE="$STAGED_DIR/notes.md"
node js/streamplace/scripts/changelog.mjs --extract "$VERSION" >"$NOTES_FILE"

echo "==> publishing to ATProto (release.software + site.standard.document + dev.knotless.release)"
RELEASE_VERSION="$VERSION" \
  RELEASE_COMMIT="$COMMIT" \
  RELEASE_CHANNEL="${RELEASE_CHANNEL:-latest}" \
  RELEASE_NOTES_FILE="$NOTES_FILE" \
  RELEASE_DRY_RUN="$DRY_RUN" \
  bash hack/release-atproto.sh publish >"$STAGED_DIR/atproto-publish.json"
cat "$STAGED_DIR/atproto-publish.json"

if [ "$DRY_RUN" = "1" ] || [ "$SKIP_PUBLISH_EXTRAS" = "1" ]; then
  echo "==> skipping downstream registries (DRY_RUN=$DRY_RUN, SKIP_PUBLISH_EXTRAS=$SKIP_PUBLISH_EXTRAS)"
  exit 0
fi

echo "==> publishing Debian APT repository to R2"
VERSION="$VERSION" make ci-deb-release

echo "==> publishing Homebrew formula"
VERSION="$VERSION" make ci-homebrew

echo "==> publishing npm packages"
VERSION="$VERSION" make ci-npm-release

echo "==> release $VERSION complete"
