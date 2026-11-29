# shellcheck shell=bash
# iOS-specific provisioning for hack/e2e-local.sh. Always use a throwaway
# Simulator so test accounts and trusted CAs never alter a developer's device.
e2e_ios_prepare() {
  [ "$(uname)" = Darwin ] || { echo "iOS e2e requires macOS and Xcode"; exit 1; }
  command -v applesimutils >/dev/null || { echo "install notification tooling: brew install wix/brew/applesimutils"; exit 1; }
  IOS_APP="${IOS_APP:-$(ls -dt "$REPO"/bin/streamplace-*-ios-e2e.app 2>/dev/null | head -1 || true)}"
  [ -d "$IOS_APP" ] || { echo "no Simulator app in bin/ — run 'make ios-e2e'"; exit 1; }
  APP_ID="$(/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$IOS_APP/Info.plist")"
  # Must match the build-time EXPO_PUBLIC_PLC_URL set by make ios-e2e.
  E2E_HTTPS_PLC_HOSTNAME="${E2E_HTTPS_PLC_HOSTNAME:-plc.localhost-pds.streamplace.network}"
}

e2e_ios_stop() {
  [ -n "${E2E_IOS_DEVICE:-}" ] || return 0
  xcrun simctl shutdown "$E2E_IOS_DEVICE" >/dev/null 2>&1 || true
  xcrun simctl delete "$E2E_IOS_DEVICE" >/dev/null 2>&1 || true
  E2E_IOS_DEVICE=
  [ -z "${E2E_IOS_OFFSET_DIR:-}" ] || rm -rf "$E2E_IOS_OFFSET_DIR"
}

e2e_ios_wait_for_fixture() {
  local feed="$SERVER_HTTPS_URL/xrpc/place.stream.live.getLiveUsers?limit=50"
  local deadline=$((SECONDS + 60)) body last="HTTPS request failed"
  while :; do
    if body="$(curl -fsS --max-time 5 --noproxy '*' --cacert "$E2E_TLS_CA" "$feed")"; then
      if node -e '
        const { streams } = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
        process.exit(streams?.some(({ author, record }) =>
          author.did === process.argv[1] && record.title === "e2e test stream") ? 0 : 1);
      ' "$ACCOUNT_DID" <<< "$body"; then
        echo "iOS live fixture ready through $feed"
        return 0
      fi
      last="HTTPS feed did not contain the fixture"
    else
      last="HTTPS request failed"
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      echo "iOS live fixture not ready at $feed (${SP_E2E_INGEST:-whip}): $last" >&2
      return 1
    fi
    sleep 2
  done
}

e2e_ios_boot() {
  # Prefer a booted iPhone, otherwise the newest runtime supported by the
  # selected Xcode SDK. IOS_SIMULATOR_UDID explicitly selects any available
  # template, never a device to erase or install into.
  local template
  template="$(node - "${IOS_SIMULATOR_UDID:-}" <<'JS'
const { execFileSync } = require('node:child_process');
const devices = JSON.parse(execFileSync('xcrun', ['simctl', 'list', 'devices', 'available', '--json'])).devices;
const requested = process.argv[2];
const sdkMajor = parseInt(execFileSync('xcrun', ['--sdk', 'iphonesimulator', '--show-sdk-version']).toString(), 10);
const phones = Object.entries(devices)
  .filter(([runtime]) => runtime.includes('.iOS-') && (requested || parseInt(runtime.split('.iOS-')[1], 10) <= sdkMajor))
  .sort(([a], [b]) => b.localeCompare(a, undefined, { numeric: true }))
  .flatMap(([runtime, list]) => list.filter(d => d.isAvailable && d.deviceTypeIdentifier.includes('.iPhone-')).map(d => ({ ...d, runtime })));
const phone = requested ? phones.find(d => d.udid === requested) : phones.find(d => d.state === 'Booted') || phones[0];
if (!phone) { console.error('No compatible iPhone Simulator; install a runtime supported by the selected Xcode or check IOS_SIMULATOR_UDID'); process.exit(1); }
console.log(`${phone.deviceTypeIdentifier} ${phone.runtime}`);
JS
)"
  E2E_IOS_DEVICE="$(xcrun simctl create "Streamplace e2e $$" ${template})"
  xcrun simctl boot "$E2E_IOS_DEVICE"
  xcrun simctl bootstatus "$E2E_IOS_DEVICE" -b
}

e2e_ios_install() {
  trap 'e2e_ios_stop; e2e_harness_stop' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  e2e_ios_boot
  DEVICE="$E2E_IOS_DEVICE"
  echo "Simulator $DEVICE, app $APP_ID from $(basename "$IOS_APP")"
  xcrun simctl keychain "$DEVICE" add-root-cert "$E2E_TLS_CA"
  xcrun simctl install "$DEVICE" "$IOS_APP"
  applesimutils --byId "$DEVICE" --bundle "$APP_ID" --setPermissions notifications=YES
  # Maestro cannot reliably type into secure fields while Password AutoFill
  # intercepts input. Change only this disposable Simulator's restrictions.
  local data_dir policy
  data_dir="$(xcrun simctl getenv "$DEVICE" SIMULATOR_SHARED_RESOURCES_DIRECTORY)"
  for policy in \
    "$data_dir/Library/UserConfigurationProfiles/EffectiveUserSettings.plist" \
    "$data_dir/Containers/Shared/SystemGroup/systemgroup.com.apple.configurationprofiles/Library/ConfigurationProfiles/UserSettings.plist"; do
    plutil -replace restrictedBool.allowPasswordAutoFill.value -bool NO "$policy"
  done
  # Query Foundation inside the selected Simulator, not the host's time zone.
  # iOS runtimes do not ship a `date` executable.
  local offset_tool
  offset_tool="$(mktemp -d)/timezone"
  E2E_IOS_OFFSET_DIR="${offset_tool%/*}"
  xcrun --sdk iphonesimulator clang -x objective-c -arch "$(uname -m)" \
    -isysroot "$(xcrun --sdk iphonesimulator --show-sdk-path)" \
    -mios-simulator-version-min=15.1 -framework Foundation -o "$offset_tool" - <<'OBJC'
#import <Foundation/Foundation.h>
int main(void) {
  @autoreleasepool {
    NSInteger seconds = NSTimeZone.localTimeZone.secondsFromGMT;
    printf("%c%02ld%02ld\n", seconds < 0 ? '-' : '+', labs(seconds) / 3600, labs(seconds) / 60 % 60);
  }
}
OBJC
  device_offset="$(xcrun simctl spawn "$DEVICE" "$offset_tool")"
  rm -rf "$E2E_IOS_OFFSET_DIR"
  E2E_IOS_OFFSET_DIR=
  if [ "${E2E_UPSTREAM_STATION:-false}" != true ]; then
    if [ "${SP_E2E_INGEST:-whip}" = none ]; then
      # No live feed probe in this mode; check portless HTTPS before OAuth.
      local origin
      for origin in "$SERVER_HTTPS_URL" "$PDS_HTTPS_URL"; do
        echo "Checking iOS fixture HTTPS from host: $origin"
        if ! curl --noproxy '*' --cacert "$E2E_TLS_CA" -fsS --max-time 10 \
          -o /dev/null "$origin/.well-known/oauth-authorization-server"; then
          echo "iOS fixture HTTPS failed at $origin; check loopback DNS and the port 443 relay target (${E2E_HTTPS_PORT:-443})" >&2
          return 1
        fi
      done
    else
      # Check after the cold boot: the harness can be up without publishing live media.
      e2e_ios_wait_for_fixture
    fi
  fi
}
