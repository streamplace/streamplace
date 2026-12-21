#!/usr/bin/env bash
# Run inside the Linux builder as root so tar can restore archive owners.
set -euo pipefail

if [[ $(id -u) != 0 ]]; then
  echo 'Run this test as root inside the builder.' >&2
  exit 1
fi

repo="$(cd "$(dirname "$0")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf -- "$work"' EXIT
cd "$work"

ln -s "$repo/hack" hack
ln -s "$repo/Makefile" Makefile
mkdir -p lexicons js/{app,web}/dist vendor/fixture subprojects/packagecache
touch js/{app,web}/dist/index.html
whisper="js/app/assets/whisper/$(sed -n 's/^REV=//p' hack/whisper-wasm/build.sh)"
mkdir -p "$whisper" && touch "$whisper/caption-whisper.wasm"
printf "project('ownership-test')\nsubproject('fixture')\n" >meson.build
printf "project('fixture')\ninstall_data('payload', install_dir: 'share')\n" >vendor/fixture/meson.build
printf 'test payload\n' >vendor/fixture/payload
tar --owner=1000 --group=1000 -czf subprojects/packagecache/fixture.tar.gz -C vendor fixture
hash="$(sha256sum subprojects/packagecache/fixture.tar.gz | cut -d ' ' -f 1)"
cat >subprojects/fixture.wrap <<EOF
[wrap-file]
directory = fixture
source_url = https://example.invalid/fixture.tar.gz
source_filename = fixture.tar.gz
source_hash = $hash
EOF

make dev-setup BUILDDIR=build SHARED_OPTS="--prefix=$work/install"
cmp vendor/fixture/payload install/share/payload
foreign="$(find subprojects/fixture ! -uid "$(id -u)" -o ! -gid "$(id -g)")"
if [[ -n "$foreign" ]]; then
  printf 'Meson restored ownership from the archive:\n%s\n' "$foreign" >&2
  exit 1
fi
