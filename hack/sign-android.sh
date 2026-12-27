#!/usr/bin/env bash
# Sign an unsigned Android release AAB locally on Jumbotron and build its
# signed universal APK using bundletool.
set -euo pipefail

cd "$(dirname "$0")/.."
VERSION="${1:?usage: sign-android.sh VERSION [UNSIGNED_AAB]}"
UNSIGNED_AAB="${2:-bin/streamplace-${VERSION}-android-release-unsigned.aab}"
OUT_AAB="bin/streamplace-${VERSION}-android-release.aab"
OUT_APKS="bin/streamplace-${VERSION}-android-release.apks"
OUT_APK="bin/streamplace-${VERSION}-android-release.apk"

: "${ANDROID_KEYSTORE_BASE64:?set ANDROID_KEYSTORE_BASE64}"
: "${ANDROID_KEYSTORE_PASSWORD:?set ANDROID_KEYSTORE_PASSWORD}"
ALIAS="${ANDROID_KEYSTORE_ALIAS:-alias_name}"

if [ ! -f "$UNSIGNED_AAB" ]; then
  echo "unsigned AAB not found: $UNSIGNED_AAB" >&2
  exit 1
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/streamplace-android-sign.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

KEYSTORE="$WORK/release.keystore"
printf '%s' "$ANDROID_KEYSTORE_BASE64" | base64 -d >"$KEYSTORE"
chmod 600 "$KEYSTORE"

# Ensure bundletool is available.
if [ ! -f .build/bundletool.jar ]; then
  make .build/bundletool.jar
fi

cp "$UNSIGNED_AAB" "$WORK/release.aab"
jarsigner -verbose \
  -sigalg SHA256withRSA \
  -digestalg SHA-256 \
  -keystore "$KEYSTORE" \
  -storepass:env ANDROID_KEYSTORE_PASSWORD \
  -keypass:env ANDROID_KEYSTORE_PASSWORD \
  "$WORK/release.aab" "$ALIAS"

mv "$WORK/release.aab" "$OUT_AAB"
java -jar .build/bundletool.jar build-apks \
  --overwrite \
  --ks "$KEYSTORE" \
  --ks-key-alias "$ALIAS" \
  --ks-pass "env:ANDROID_KEYSTORE_PASSWORD" \
  --bundle="$OUT_AAB" \
  --output="$OUT_APKS" \
  --mode=universal

unzip -oq "$OUT_APKS" universal.apk -d "$WORK"
mv "$WORK/universal.apk" "$OUT_APK"
rm -f "$OUT_APKS"
echo "signed Android release artifacts: $OUT_AAB, $OUT_APK"
