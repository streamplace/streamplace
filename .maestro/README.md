# e2e tests (Maestro)

Cross-platform Maestro flows for the mobile app, run against a self-contained
`streamplace e2e` harness (a local PDS and PLC, a Streamplace node and a
looping test stream). `hack/e2e-local.sh android` runs them on an emulator;
`hack/e2e-local.sh ios` runs the same suite in a disposable iOS Simulator.
Android also runs in the `android-e2e` CI job. The `ios` CI job builds
`make ios-simulator` and runs the basic `js/app/maestro/home.yaml` smoke flow
through `hack/ios-smoke.sh`; the full iOS suite runs locally.
The web suite (`js/e2e-web`, `hack/e2e-web-local.sh`) mirrors these flows.

`DEV_ENV_PDS` selects the harness PDS: unset uses the stable reference PDS,
`spaces` uses the isolated reference spaces alpha (first run
`hack/fetch-spaces-pds.sh`), and `vlpds` uses the pinned
vlpds binary (Linux amd64; first run `hack/fetch-vlpds.sh` on the Docker host).
OAuth tests require HTTPS mode; direct vlpds account/session smoke runs also
work without a hostname. The runner passes `PDS_KIND=reference|spaces|vlpds`
to Maestro. The login flow expects the reference PDS's consent page, so
vlpds is covered by the web suite only.
For example, `DEV_ENV_PDS=spaces E2E_FLOWS=logged-in/private-space.yaml hack/e2e-local.sh android`
runs just private-space CRUD and its login prerequisites.

## Organization and prerequisites

Use feature/behavior names, not sequence numbers. Add a lowercase kebab-case
flow file to `logged-out/` or `logged-in/`, depending on its required session
state. For example, a new signed-in chat scenario is
`logged-in/chat-message-expiry.yaml`; its web counterpart is
`js/e2e-web/flows/chat-message-expiry.spec.ts`. Filenames must be unique across
the mobile suite; do not override the flow's `name` property.

The runner generates `.maestro/artifacts/workspace.yaml` using
`hack/maestro-config.sh`. It discovers scenario files and orders **phases**:

1. `setup/server-setup.yaml` points the app at the harness.
2. Every `logged-out/*.yaml` scenario runs.
3. `setup/oauth-login.yaml` signs in and verifies persisted chat.
4. Every `logged-in/*.yaml` scenario runs.

Maestro only accepts individual names in `executionOrder.flowsOrder`, not
phase globs, so that list is generated at runtime, never committed. Adding a
scenario does not require editing a manifest, this README, or another test.
Alphabetical order within each phase is only for reproducible reports, not a
dependency contract. Every scenario must launch/navigate to its own starting
screen and create its own test data; it must not depend on another scenario's
messages or navigation. A flow must leave its phase's session state intact.
Reusable prerequisite flows belong in `setup/`, outside scenario discovery.

Use `hack/e2e-local.sh android` or `hack/e2e-local.sh ios`, rather than running
the directory without its generated config. Subsets include prerequisites:

```bash
E2E_FLOWS=".maestro/logged-in/chat-profile.yaml" hack/e2e-local.sh android
# Inspect the selected plan without a device:
bash hack/maestro-config.sh .maestro/logged-in/chat-profile.yaml
```

Set `E2E_SPEED` to a decimal from `0` (default, conservative) to `1`
(fastest). It shortens animation-settle budgets and starts readiness polling
sooner, without shortening assertion deadlines or the observation windows
for negative tests. Pull requests run at `0.9`; pushes to `next` keep the
conservative profile.

The organization and generated config work on both platforms, including macOS's
stock Bash. No native Go Live scenario exists: native builds hide those controls,
and `logged-out/tabs.yaml` checks they stay hidden.

In CI, `hack/ci-select.mjs` splits scenarios across parallel emulator shards
(`logged-out`, balanced `logged-in` shards, and separate variant shards for
AV1, Spaces, and upstream stations) and skips unaffected topologies on pull
requests; see
[CI sharding and test selection](../js/e2e-web/README.md#ci-sharding-and-test-selection).

## VOD playback coverage

`logged-out/vod.yaml` opens the harness's test VOD (`VIDEO_URI`, the fixture
run through the VOD pipeline into the node's store) by deep link, checks its
title, and verifies playback advances. It then pauses and drags the seek bar
to a later position, which must hold until playback resumes.
The local harness also checks the rendered seek track uses the default pink.
It stops the app before opening the link so the URL is the cold-start intent;
launching first can deliver the link before the JavaScript URL listener exists.
The web counterpart is `js/e2e-web/flows/vod.spec.ts`. It also covers seeking
with pending media requests, storyboard hover previews, and the video page
painting a frame before the app bundle loads.

## Live avatar coverage

`logged-out/user-search.yaml` captures a cropped live avatar on iOS and Android.
Android compares it with `screenshots/android-live-avatar.png` (420 dpi, dark
theme) to catch square rings. The web search test checks ring/corner pixels;
the avatar unit test covers scaled and custom sizes.

## Chat submission coverage

`logged-in/chat-submit.yaml` sends with keyboard Return, then the chat Send
button, then Return again without erasing or tapping the input between messages.
Exact message rows and server history catch a sent draft being retained and
prepended to the next message. The flow is shared by iOS and Android;
`oauth-login.spec.ts` covers keyboard/button sending and empty fields on Web.

The component regression exercises stale React drafts, final native text,
single submission, the 300-grapheme limit, preservation of the next draft,
composer identity, and text-responder continuity.
On iOS both Send controls transfer focus to a permanently mounted, nonvisible
companion input and back to the composer. That ends editing to commit pending
autocorrection without explicitly dismissing the keyboard. Both inputs use the
same textarea wrapper and keyboard traits, including bottom-sheet integration.
Submission still waits for the composer's final `onEndEditing` text before
clearing. The companion is excluded from touch and accessibility navigation.
Ordinary blur does not send.

Maestro `inputText` does not drive UIKit's autocorrection UI. On a real iOS
keyboard with Auto-Correction enabled, type a sentence ending in a misspelling
with a visible correction suggestion, without adding a trailing space. Test the
keyboard Send key and the app's Send button separately. Each must send exactly
one corrected message, leave an empty input, and allow a fresh next message
without the keyboard dropping down and reopening.
Moving focus away without pressing either Send control must not send anything.

Fresh chat scenarios wait for the composer to enable Send before pressing
Return once; they don't erase the empty draft or retry a write.

## Chat timestamp coverage

`logged-in/chat-timezone.yaml` sends a unique message, verifies it survives a
relaunch, then reads the actual `place.stream.chat.message` record from the PDS.
It requires a numeric RFC 3339 offset matching the device, and checks that the
timestamp represents the send instant rather than UTC mislabeled as local time.
Both platform runners supply `ACCOUNT_DID`, `PDS_HTTP_URL` (the harness's loopback
PDS listener), and `DEVICE_UTC_OFFSET` (`+HH:MM`). Android reads the offset with
`adb shell date +%z`; iOS runs a small Foundation executable inside the selected
Simulator. Maestro's JavaScript runs on the host, so its own local time zone is
not a device offset oracle.

The Web counterpart, `js/e2e-web/flows/chat-timezone.spec.ts`, exercises both the
Expo and Vite send paths in Los Angeles, Kathmandu, and UTC.

## Profile coverage

`logged-in/chat-profile.yaml` taps the signed-in chat author's name, checks
the sheet's handle and View Profile action, drags the sheet closed, and opens
it again. It then sends another message without restarting and verifies the
message survives a relaunch from server history. Android flattens nested
username text, so opening the sheet uses a tap near the start of the matching
message row.
Playwright's `oauth-login.spec.ts` covers the same sequence on web.

Native dropdowns render through the default `@rn-primitives` portal host. That
host belongs below the app stores, i18n, branded theme and font providers so
profile content retains their context. The sheet also has its own error boundary:
unexpected content errors show a menu-local fallback with Try again and Dismiss,
rather than replacing the app. The profile flow requires actual profile content
and rejects that fallback.

`pnpm --filter @streamplace/components test` covers failures in both child
components and menu render callbacks, repeated and successful retries,
dismissal/reopening, and preservation of the surrounding screen's unsent draft.
These focused tests use native presentation adapters; the Maestro flow exercises
the actual native sheet and portal. The component tests also run in
`pnpm run check`.

`logged-out/captions.yaml` needs no app session. It selects Off through
`player-cc-menu-button`, pushes known live text with `push-caption.js`, selects
its track (which turns captions on), verifies `caption-overlay-text`, then turns
captions off with `player-cc-button`. The default low-latency player renders
websocket cues through the overlay; native HLS subtitle renditions are
rendered by expo-video with the OS caption style. The harness supplies
`SERVER_HTTP_URL`, `ACCOUNT_DID` and `STREAM_KEY`; the stream key authenticates the
caption procedure, not a PDS JWT.
The host-side `runScript` HTTP calls use `SERVER_HTTP_URL`, the harness's plain
loopback API, while the installed app continues to use HTTPS `SERVER_URL`.
The proof cue lasts four seconds and is pushed again after track selection,
so the overlay assertion exercises its actual media-timed interval. Readiness
retries wait in the open track menu for the mastered human track to appear
before selecting it; unexpected API errors still fail immediately.
The player's controls normally fade three seconds after a tap, and on an
emulator Maestro takes longer than that to find and tap a control after
revealing it, so e2e builds (`make android-e2e`) keep them up and the flow taps
them directly.
`logged-out/profile-pronouns.yaml` is shared by iOS and Android. It writes padded
pronouns to the harness account's real Bluesky profile and checks trimmed
streamer metadata before and after expanding stream info. Its completion hook
restores the original profile even after failure; an originally absent profile
becomes an empty record because the node indexes updates, not deletions.
`js/e2e-web/flows/pronouns.spec.ts` additionally covers blank/missing values and
chat profile cards in both web shells. Native chat-card pronouns use the public
AppView, which does not know the local harness account, so that boundary is
substituted only in the browser suite.

## Invalid handle coverage

`logged-out/invalid-handle.yaml` covers an account whose handle no longer
verifies, while its DID and live stream stay the same. Its `onFlowStart` hook
runs `invalid-handle.js` on the host. The script signs in to the harness PDS as
the harness account and moves it to a fresh `invalid-<base36>.test` handle.
Public resolution can't verify that handle, so when the script asks the node to
`com.atproto.identity.refreshIdentity` the account, the node must report the
`handle.invalid` sentinel.

The flow waits up to 60 seconds for the home card to name the account by its
bare DID. The node's live feed caches identities for 30 seconds, and the app
polls it every 3. The flow then checks that the screen shows no sentinel and no
`@did:` label, opens the stream from that card, and waits for the "Now streaming"
chat system message.

`onFlowComplete` runs even when the flow or its setup fails. It moves the account
back to `ACCOUNT_HANDLE` and requires the node to verify that handle again. It
then relaunches the app and waits for the card to show `@<handle>`, so later
flows see the verified handle.

The flow is shared by iOS and Android. It needs `ACCOUNT_DID`, `ACCOUNT_HANDLE`,
`ACCOUNT_PASSWORD`, `PDS_HTTP_URL`, and `SERVER_HTTP_URL`. `SERVER_HTTP_URL` is
the node's plain-HTTP loopback URL, which is the harness's own `SERVER_URL`.
Maestro's `SERVER_URL` is the HTTPS name the app uses, and the host's JavaScript
doesn't trust the harness CA. The harness must accept `.test` handles on its PDS,
as `js/dev-env` configures it to. To run the flow alone:

```bash
E2E_FLOWS=".maestro/logged-out/invalid-handle.yaml" hack/e2e-local.sh android
```

The Web counterpart, `js/e2e-web/flows/invalid-handle.spec.ts`, covers the Expo
and Vite shells with the same fixture.

## Pre-live coverage

`logged-out/prelive-hidden.yaml` opens the page of the harness's second account
(`PRELIVE_ACCOUNT_HANDLE`) by cold deep link. That account streams with no
livestream record, so no video may play for another viewer. Shared by iOS and Android.

`logged-in/prelive-elsewhere.yaml` switches the app to that account
(`setup/switch-account.yaml`: log out, then `setup/oauth-sign-in.yaml`, the
same sign-in `setup/oauth-login.yaml` runs) and opens its own pre-live stream.
Pre-live playback has one valid owner session; `prelive-elsewhere.js` evicts the
app's from the host: it gets the account's service-auth token from the PDS
(`getServiceAuth`; the node doesn't accept the PDS's access token), mints a
session with it and requests a playlist with that session. The app must show
`playback-elsewhere` and resume only after `playback-elsewhere-play-here`.
Owner sessions bind to the client IP, and the script and the emulator both
reach the node as 127.0.0.1 (the emulator through the HTTPS front on host
loopback). `onFlowComplete` signs the harness account back in, even after a
failure. The flow needs `PRELIVE_ACCOUNT_DID`, `_HANDLE`, `_PASSWORD`,
`PDS_HTTP_URL` and `SERVER_HTTP_URL`, and skips itself without the account.

## HTTPS, and logging in

The app reaches the harness over HTTPS only: release builds refuse cleartext,
and `setup/oauth-login.yaml` signs in to the harness's own PDS through the real atproto
OAuth flow (the node's OAuth proxy, then the PDS's sign-in and consent pages
in a Chrome Custom Tab on Android or an authentication session on iOS). The
harness serves public names for 127.0.0.1 with a throwaway CA
(see `pkg/cmd/e2e_https.go`). On Android, the runner configures the rooted emulator:

- a hosts file maps the harness's names, and `plc.directory` (the app
  resolves `did:plc` there itself), to the host at 10.0.2.2;
- the CA goes in the user trust store. Chrome trusts that store; the app only
  does when built with `make android-e2e` (`SP_E2E_BUILD` in
  `js/app/app.config.ts`, which also turns off OTA updates so the run tests
  the JS it was built with). Never ship that build.

On iOS, the runner creates a fresh Simulator, installs the CA in that Simulator's
trusted root store, installs the standalone Release `.app`, and pre-grants
notifications. It deletes that Simulator at exit, including its trust store and
account data. It never changes the Mac's hosts file, DNS, or keychain.

### PLC directory override

Frontend DID and OAuth resolution use `EXPO_PUBLIC_PLC_URL`, defaulting to
`https://plc.directory`. Vite also accepts `VITE_PLC_URL`. These are build-time
settings: rebuild the app after changing them.

`make ios-e2e` defaults to
`https://plc.localhost-pds.streamplace.network`; its public DNS resolves to
loopback, so the Simulator needs no hosts override. The runner sets the matching
`E2E_HTTPS_PLC_HOSTNAME`, forwarded as the harness's `--https-plc-hostname`.
For a custom hostname, set `E2E_HTTPS_PLC_HOSTNAME` for **both** the build and run;
it must resolve to 127.0.0.1.

Backend identity resolution already uses `SP_PLC_URL` (the harness supplies its
local PLC endpoint). The pinned oatproxy dependency still hardcodes
`plc.directory`; the harness's process-local CONNECT proxy routes that name to
the same local PLC. Its certificate covers both names. No system proxy or DNS
configuration is required.

## Run it locally

### iOS Simulator (macOS)

Install Xcode with an iOS Simulator runtime, the toolchains pinned in
`mise.toml` (including Node 26 and Go 1.27), CocoaPods, Maestro, and
notification-permission tooling. The iOS CI build uses Xcode 26.6.
The runner prefers Maestro on `PATH`, then falls back to
`~/.maestro/bin/maestro`; put the CI-pinned release on `PATH` for tool parity.

```bash
brew install socat wix/brew/applesimutils
sudo bash hack/e2e-https-macos.sh install   # one-time loopback HTTPS setup
mise exec -- make app
mise exec -- make dev
mise exec -- make ios-e2e # embeds JS, no Metro or signing
mise exec -- bash hack/e2e-local.sh ios
```

`ios-e2e` reuses the `ios-simulator` build used by CI, with the local PLC
directory configured and a versioned `.app` copied into `bin/`.
Use `DEVELOPER_DIR` to select a different installed Xcode if needed.

The runner creates a disposable iPhone, preferring a booted compatible iPhone
and otherwise the newest installed runtime. By default it excludes iOS majors
newer than the selected Xcode SDK. `IOS_SIMULATOR_UDID` explicitly overrides that
selection.

```bash
xcrun simctl list devices available # choose an existing iPhone template
IOS_SIMULATOR_UDID=<existing-iphone-udid> mise exec -- bash hack/e2e-local.sh ios
IOS_SIMULATOR_UDID=<existing-iphone-udid> \
  E2E_FLOWS=".maestro/logged-in/chat-timezone.yaml" mise exec -- bash hack/e2e-local.sh ios
```

`IOS_SIMULATOR_UDID` selects a template; the original device is never erased or
installed into. `IOS_APP` can select a specific e2e `.app`. Rebuild with
`make ios-e2e` after app changes; the runner installs but does not rebuild it.
The build regenerates `js/app/ios`, leaving Android untouched. Never ship e2e
builds.

### Android

```bash
make dev           # harness binary
make android-e2e   # bin/streamplace-*-android-e2e.apk (needs JDK 21 + ANDROID_HOME)
# Boot a rooted Google APIs emulator, not a Play Store image.
sdkmanager "system-images;android-37.0;google_apis;x86_64"
avdmanager create avd -n e2e-api37 -k "system-images;android-37.0;google_apis;x86_64" -d pixel_6
emulator -avd e2e-api37 -no-window -no-audio -no-snapshot-save &
E2E_HTTPS_PORT=38444 E2E_SPEED=1 bash hack/e2e-local.sh android
```

`hack/e2e-local.sh android` runs the same three passes as CI: the main suite
with fMP4 ingest (including audio stems), the AV1/H.264 fallback flow, and the
upstream-station flow. Install the [pinned `atmoq` relay](#upstream-station-native-flow)
on `PATH` for the last pass.

Each pass gets a fresh harness and app install. The command attempts all three
and exits nonzero if any fail. Screenshots, reports, and `harness.log` land
under `.maestro/artifacts/{main,av1,upstream}/`; set `E2E_ARTIFACTS` to move them.

Use `--main`, `--av1`, or `--upstream-station` for one pass. `E2E_FLOWS` alone
selects a subset of the main pass; combine it with a pass flag for another
fixture. `SP_E2E_INGEST`, `SP_E2E_VIDEO`, and `E2E_HARNESS_LOG` can override
the fixture and log defaults for an individual pass.

### Port 443

OAuth URLs stay portless, so clients must reach the harness on loopback port 443. The harness itself can listen on a high port behind a local forwarder.

#### macOS

`sudo bash hack/e2e-https-macos.sh install` installs
`/Library/LaunchDaemons/network.streamplace.e2e-https.plist`. launchd owns
`127.0.0.1:443` and launches `socat` as `nobody` per connection, forwarding to
`127.0.0.1:38443`. The service persists across reboots, stays loopback-only,
and changes neither DNS nor firewall rules. It reserves local port 443, so do
not install it alongside another service using that listener.

The shared e2e harness detects the loaded service and defaults to port 38443;
`E2E_HTTPS_PORT` still overrides that default. Inspect or remove it with:

```bash
launchctl print system/network.streamplace.e2e-https
sudo bash hack/e2e-https-macos.sh uninstall
```

Relay errors are written to `/var/log/streamplace-e2e-https.log`. If Homebrew
relocates `socat`, rerun the installer to refresh its executable path.

The macOS runner enables Go 1.27's `x509sslcertoverrideplatform` setting for its
own processes, allowing `SSL_CERT_DIR` to supply the throwaway CA instead of
changing the Mac keychain. Those Go processes trust the local harness CA only;
the self-contained suite does not need external HTTPS services.

#### Linux

The harness binds 127.0.0.1:443 by default; without permission, it reports how
to allow that until the next reboot. For a permanent development setup, redirect
loopback 443 to a high port with a systemd unit, and point the harness there:

```ini
# /etc/systemd/system/loopback-443-redirect.service
[Unit]
Description=Redirect loopback port 443 to 38444 (Streamplace e2e harness, E2E_HTTPS_PORT=38444)
After=network-pre.target

[Service]
Type=oneshot
RemainAfterExit=yes
# -C first so starting it again never stacks a duplicate rule
ExecStart=/bin/sh -c '/usr/sbin/iptables -t nat -C OUTPUT -o lo -p tcp --dport 443 -j REDIRECT --to-ports 38444 2>/dev/null || /usr/sbin/iptables -t nat -A OUTPUT -o lo -p tcp --dport 443 -j REDIRECT --to-ports 38444'
ExecStop=/usr/sbin/iptables -t nat -D OUTPUT -o lo -p tcp --dport 443 -j REDIRECT --to-ports 38444

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl enable --now loopback-443-redirect.service
E2E_HTTPS_PORT=38444 hack/e2e-local.sh android
```

The Android runner uses `adb reverse` to forward the device's port 443 to
the configured high port on the host. It removes that mapping on exit.
Keep the host redirect for fixture processes that also use the portless
HTTPS URLs. The redirect can interfere with other services on host loopback
port 443; it does not change the published OAuth URLs.

## Upstream-station native flow

The main pass excludes flows tagged `upstream-station`; the full Android run
executes them separately. Install the real `atmoq` executable built from the
pinned commit in the [web harness prerequisites](../js/e2e-web/README.md#upstream-station-topology).
To run only the upstream pass:

```bash
make android-e2e
SP_E2E_ATMOQ_BIN=/path/to/atmoq \
  hack/e2e-local.sh android --upstream-station
# Explicit subset, including server setup and real OAuth prerequisites:
SP_E2E_ATMOQ_BIN=/path/to/atmoq \
  E2E_FLOWS=.maestro/logged-in/upstream-station.yaml \
  hack/e2e-local.sh android --upstream-station
```

The runner selects the local HTTP `SERVER_URL`, not the HTTPS upstream station.
It creates an owned `adb reverse tcp:<local-port> tcp:<local-port>` mapping and
removes it at teardown. Using `10.0.2.2` as the node URL would change the
DPoP-bound issuer/callback, so the app keeps `http://127.0.0.1:<local-port>`.
The E2E-only network security plugin allows cleartext solely for `127.0.0.1`
and `localhost`; ordinary releases and all other E2E destinations remain
HTTPS-only. The station/PDS still use genuine TLS and the installed throwaway
CA. The harness prints local/station/MoQ URLs, and uses actual per-DID QUIC
subscriptions rather than a mock firehose.

`setup/oauth-login.yaml` completes the local → HTTPS station → PDS consent
chain; its stream-card and chat steps are skipped in upstream mode, which has
nothing published yet. The harness gives the account no livestream record there:
its encoder streams pre-live into the local (Desktop-mode) node, which pushes to
the station. `logged-in/upstream-station.yaml` then:

1. checks from the host that the station hides the unpublished stream from an
   anonymous viewer (`upstream-station.js`, step `hidden`);
2. opens the live dashboard and waits for `player-video`, the owner's private
   preview on the app's node;
3. starts the livestream from the dashboard's standalone form without touching
   the encoder, then checks the station lists the new account in the moderation
   feed only, the opted-out local node lists it on Home, and viewers get an HLS master
   playlist and the account's Bluesky live status pointing at the station
   (step `public`, via its plain-HTTP `STATION_HTTP_URL` and `PDS_HTTP_URL`);
4. opens the now-public stream, waits for playback, then verifies chat and
   indexed history across relaunches with the restored OAuth session.

It is platform-neutral and uses the same semantic selectors on Android and iOS.
The app is pointed at the local node, so the station's own dashboard preview is
browser-only coverage; the browser suite also adds transport audits, renewal,
the actual Go-node restart and final-user revocation checks. Native coverage is
not a claim those lower-level assertions were run on a device.

### iOS Simulator (macOS required)

Use the same disposable-Simulator runner for the upstream-station scenario:

```bash
mise exec -- make ios-e2e
SP_E2E_ATMOQ_BIN=/path/to/atmoq \
  mise exec -- bash hack/e2e-local.sh ios --upstream-station
```

The runner configures the fixture PLC hostname, trusts the run's CA only in
the disposable Simulator, and removes that Simulator afterward. No Mac
DNS/hosts override or system-keychain change is needed. The app must allow
local-network transport (`NSAllowsLocalNetworking=true`) for the local
node's loopback HTTP URL; do not enable blanket arbitrary HTTP loads.

## Notes / gotchas

- **macOS open-file limits:** Expo's native resource phase starts a Bash login
  shell even if your interactive shell is Fish. Avoid lowering its hard
  descriptor ceiling in `~/.bashrc`; use a soft-only rule such as
  `ulimit -Sn 10240` (or higher) for large Metro graphs. Check with
  `bash -l -c 'ulimit -Sn; ulimit -Hn'` if a native build reports `EMFILE`.
- **Other adb devices:** maestro lists no Android devices at all ("Device
  emulator-5554 was requested, but it is not connected") while any device
  adb knows about is `unauthorized`, such as a phone plugged in over USB that
  hasn't allowed this computer. Authorize or unplug it, or restart the adb
  server so it leaves USB devices alone:
  `adb kill-server && adb --one-device emulator-5554 start-server`.
- **Android dialogs:** the runner turns off ANR/crash dialogs ("Pixel Launcher
  isn't responding") and the stylus handwriting tutorial, both of which eat
  taps.
- **Android signing:** every build signs with its own throwaway keystore, so the
  runner uninstalls any earlier copy before installing.
- **iOS notification dialog:** the first-launch "would like to send you
  notifications" prompt dims the whole screen and blocks taps. Both iOS runners
  (`hack/e2e-local.sh ios` and `hack/ios-smoke.sh`) pre-grant it with
  `applesimutils` before Maestro starts. Avoid `clearState`, which reinstalls
  the app and re-triggers the prompt.
- **iOS deep-link confirmation:** a fresh Simulator asks "Open in <app>?" on
  the first custom-scheme launch. `server-setup.yaml` waits for and accepts that
  prompt before continuing, so standalone deep-link scenarios also work.
  A one-shot visibility check can race the delayed system dialog.
- **Simulator audio:** a stuck host CoreAudio service can cause `AURemoteIO`
  RPC-timeout aborts even outside Streamplace. Check playback in another native
  Simulator app first. `sudo killall -TERM coreaudiod` restarts the host service
  and briefly interrupts all Mac audio. `launchctl kickstart` may be blocked by
  SIP; do not disable SIP to work around it.
- **iOS accessibility:** the icon-only account link needs its logged-out
  `Log in` label. The login modal's press-intercepting container must not group
  its children, or iOS hides the handle field and buttons. Intentional compound
  controls (settings toggles and stream cards) use `testID` or substring regex.
- **Native chat profiles:** the chat list uses `keyboardShouldPersistTaps="handled"`
  so the first profile tap reaches the handle. The shared dropdown dismisses the
  keyboard on opening and leaves its content ungrouped for accessibility; only
  the draggable sheet handle is an adjustable control. The profile scenario
  exercises opening, dismissal, reopening, and sending afterward without extra
  taps or keyboard workarounds.
- **Stream-title assertions:** the compact metadata button includes its displayed
  title in its accessibility label. Otherwise iOS exposes only `Stream info`,
  and title assertions accidentally depend on the initial system chat message
  remaining on-screen.
- **iOS authentication consent:** a fresh Simulator asks whether the app may
  use the station's website to sign in. The shared OAuth flow taps `Continue`
  on iOS before waiting for the PDS password form.
- **iOS Password AutoFill:** the runner disables it only inside the disposable
  Simulator, using Maestro's documented secure-input workaround. Password fields
  stay secure. The restriction-profile paths are Simulator internals and may need
  updating for a newer iOS runtime; the Mac and existing Simulators are untouched.
  The OAuth flow also declines Safari's optional `Save Password?` prompt with
  `Not Now`.
- **iOS checkbox state:** Maestro reports the custom RN checkbox as
  `checked=false` even when its accessibility value is `checkbox, checked`.
  The VOD scenario checks that native value on iOS and retains Android's
  `checked` assertions and the original timeouts. Native Settings switches
  expose `checked` correctly on both platforms.
