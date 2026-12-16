#!/bin/bash
# Packages a built plugin in the layout OBS loads plugins from:
#   Linux:   extract into ~/.config/obs-studio/plugins/
#   Windows: extract into C:\ProgramData\obs-studio\plugins\
#   macOS:   extract into ~/Library/Application Support/obs-studio/plugins/
# Usage: package.sh <target> <version> <out-dir>

set -euo pipefail

TARGET="$1"
VERSION="$2"
OUT="$(realpath "$3")"
NAME=obs-streamplace
PLUGIN_DIR="$(dirname "$0")"
BUILD="$PLUGIN_DIR/build-$TARGET"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
# Streamplace Desktop reads this to tell whether an installed copy differs from
# the bundled one. Both fields track obs-plugin/ only, so releases that don't
# touch the plugin won't prompt users to reinstall it.
PLUGIN_DIR="$(cd "$(dirname "$0")" && pwd)"
if git -C "$PLUGIN_DIR" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  if [ -n "$(git -C "$PLUGIN_DIR" status --porcelain -- .)" ]; then
    BUILD_TIME="$(date +%s)"
    SOURCE_HASH="$({ git -C "$PLUGIN_DIR" status --porcelain -- .; git -C "$PLUGIN_DIR" diff HEAD -- .; } | git hash-object --stdin)"
  else
    BUILD_TIME="$(git -C "$PLUGIN_DIR" log -1 --format=%ct -- .)"
    SOURCE_HASH="$(git -C "$PLUGIN_DIR" rev-parse HEAD:obs-plugin)"
  fi
else
  BUILD_TIME="$(date +%s)"
  SOURCE_HASH=""
fi
MANIFEST="{\"id\":\"place.stream.$NAME\",\"name\":\"$NAME\",\"version\":\"$VERSION\",\"build_time\":$BUILD_TIME,\"source_hash\":\"$SOURCE_HASH\"}"

case "$TARGET" in
linux-*)
  mkdir -p "$STAGE/$NAME/bin/64bit" "$STAGE/$NAME/data"
  cp "$BUILD/$NAME.so" "$STAGE/$NAME/bin/64bit/"
  echo "$MANIFEST" >"$STAGE/$NAME/data/manifest.json"
  tar -czf "$OUT/$NAME-$VERSION-$TARGET.tar.gz" -C "$STAGE" "$NAME"
  ;;
windows-*)
  mkdir -p "$STAGE/$NAME/bin/64bit" "$STAGE/$NAME/data"
  DLL="$STAGE/$NAME/bin/64bit/$NAME.dll"
  cp "$BUILD/$NAME.dll" "$DLL"
  if [ "${SP_WINDOWS_SIGN:-0}" = 1 ]; then
    bash "$PLUGIN_DIR/../hack/sign-windows.sh" "$DLL"
  fi
  echo "$MANIFEST" >"$STAGE/$NAME/data/manifest.json"
  rm -f "$OUT/$NAME-$VERSION-$TARGET.zip"
  (cd "$STAGE" && zip -qr "$OUT/$NAME-$VERSION-$TARGET.zip" "$NAME")
  ;;
darwin-*)
  BUNDLE="$STAGE/$NAME.plugin/Contents"
  mkdir -p "$BUNDLE/MacOS" "$BUNDLE/Resources"
  cp "$BUILD/$NAME.dylib" "$BUNDLE/MacOS/$NAME"
  echo "$MANIFEST" >"$BUNDLE/Resources/manifest.json"
  cat >"$BUNDLE/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key>
	<string>$NAME</string>
	<key>CFBundleIdentifier</key>
	<string>place.stream.$NAME</string>
	<key>CFBundleExecutable</key>
	<string>$NAME</string>
	<key>CFBundlePackageType</key>
	<string>BNDL</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleShortVersionString</key>
	<string>$VERSION</string>
	<key>LSMinimumSystemVersion</key>
	<string>11.0</string>
</dict>
</plist>
EOF
  tar -czf "$OUT/$NAME-$VERSION-$TARGET.tar.gz" -C "$STAGE" "$NAME.plugin"
  cd "$OUT"
  tar -xzf "$NAME-$VERSION-$TARGET.tar.gz"
  ;;
*)
  echo "unknown target $TARGET" >&2
  exit 1
  ;;
esac
