# e2e-web (Playwright)

Headless-web e2e flows for the Streamplace app — the web counterpart to the
mobile `.maestro/` suite. Shared harness (`streamplace e2e`) and testIDs;
Playwright headless Chromium drives the web-specific surface because Maestro
is mobile-only.

Electron Desktop uses a [separate config, runner, and suite](../desktop/README.md#desktop-e2e-linux).
Its flows live in `desktop/`, outside this config's `flows/` discovery.

## How it fits together

- **Harness:** `streamplace e2e` (see `pkg/cmd/e2e.go`) boots a node + local
  PDS/PLC + a looping WHIP test stream and prints `SERVER_URL` /
  `ACCOUNT_HANDLE` / `ACCOUNT_DID` / `STREAM_KEY` (and `E2E_FIXTURE_MP4`, the
  local file it streams, and `PRELIVE_ACCOUNT_*`, a second account that streams
  the same fixture with no livestream record, so it stays pre-live; absent with
  `SP_E2E_INGEST=none` and in the upstream topology). The node also serves the web app (embedded
  via `//go:embed all:dist/**`), so Playwright just points a browser at
  `SERVER_URL`. `SP_E2E_INGEST=fmp4` loops the stream through the OBS plugin's
  fragmented-MP4 ingest instead (CI runs `flows/stream.spec.ts` that way too),
  and `SP_E2E_INGEST=none` streams nothing, so you can push with `STREAM_KEY`
  from OBS yourself, using the node's internal listener (`SERVER_INTERNAL_URL`)
  as the server. `SP_E2E_VIDEO=av1` streams
  `test/fixtures/av1-h264-opus.mp4` instead: an AV1 source track with an H.264
  fallback track over fMP4, the AV1 track alone over WHIP. `flows/av1.spec.ts`
  runs only then (CI runs it both ways, `flows/stream.spec.ts` too over fMP4).
- **Shared testIDs:** react-native-web maps `testID` -> `data-testid`, so the
  very same IDs the Maestro flows use (`home-stream-card`,
  `settings-use-custom-node`, `settings-custom-node-url`, `settings-save-node`)
  are Playwright selectors here — no separate web instrumentation.
- **Server setup:** the app ships pointed at production, so `global-setup.ts`
  opens `/settings/advanced`, enters the test node's URL, and saves the
  resulting browser state (`storageState`). Every flow reuses it and starts
  already pointed at the harness — the web analogue of
  `.maestro/setup/server-setup.yaml`.

## Adding scenarios

Name specs `flows/<feature-or-behavior-slug>.spec.ts`, without sequence numbers.
Playwright automatically discovers specs under `flows/`; adding a scenario
does not require editing the config, a manifest, or this README.

Each test must establish its own prerequisites: navigate to the page it needs,
log in through `loginThroughPds` when authentication is required, and wait for
the relevant stream or application state. Tests get isolated browser contexts
seeded with the harness node configuration, not authentication from another
test. Never rely on prior test state or filename execution order. The suite runs
serially to limit contention on its shared harness account and looping stream,
not to establish dependencies between scenarios.

## Mobile coverage convention

For shared behavior, use the corresponding semantic slug and mention its mobile
path in the spec comment; no central parity manifest is needed. Logged-out
smoke, navigation, stream, and live caption coverage correspond to
`.maestro/logged-out/{smoke,tabs,stream,captions}.yaml`. OAuth setup corresponds to
`.maestro/setup/oauth-login.yaml`; authenticated chat/profile behavior is covered
on mobile by `.maestro/logged-in/{chat-reply,chat-profile}.yaml`.

`pronouns` covers Bluesky pronouns in streamer identity metadata and chat profile
cards in Expo web and the Vite beta. Pronouns are read-only here; users edit
`app.bsky.actor.profile` through Bluesky. Padded values are trimmed, and blank or
missing values leave no placeholder. The test writes a real PDS profile and
waits for the indexed websocket profile; only public AppView discovery and chat
profile lookup are substituted because the harness account is not public.
The compact case uses maximum-length padded Unicode pronouns at 320px to keep
the identity and expansion control usable. Blank chat-card checks wait for the
profile response and reopen the card against its populated cache.
Cleanup restores the original profile, using an empty record when none existed
because profile deletions are not indexed. The native counterpart is
`.maestro/logged-out/profile-pronouns.yaml`.

`websocket-authors` is a protocol-only third-party consumer flow, with no native
UI counterpart. It writes a real Bluesky profile and avatar blob, then inspects
live chat, reply previews, pins, and reconnect snapshots directly over the
websocket. Livestream authors and nested message authors must carry the indexed
display name, pronouns, and CDN avatar URL without changing their DID or handle.
There are no public AppView substitutions. Cleanup restores the original
profile and removes this flow's chat and pin records.

`invalid-handle` runs against both Expo web and the Vite beta. It moves the
harness account to a real `.test` handle, which cannot pass public
bidirectional verification, and calls `com.atproto.identity.refreshIdentity`.
The home feed must display the DID without `@`, open its DID-addressed stream,
and play real media. It also exercises an invalid typeahead result. Only public
AppView discovery (the harness account is not publicly indexed) and that search
boundary are substituted; the feed, PDS/PLC, refresh endpoint, websocket and
playback remain real. Cleanup restores the original verified handle and waits
for the live-feed cache to catch up, including after a failed assertion.
The corresponding shared native flow is
`.maestro/logged-out/invalid-handle.yaml`.
The login typeahead case changes an invalid result back to a verified handle
without changing its DID or avatar, then accepts the corrected completion. It
covers the shared login hook; the public AppView boundary is substituted because
the local PDS account is not publicly searchable.

`login-typeahead` checks Expo web's completion font and vertical/horizontal
alignment against the handle input at desktop and narrow widths, then accepts
the suggestion with Tab. The completion shares the input's typography and is
vertically centered instead of using a fixed top offset. Public AppView results
are substituted; native iOS/Android typography and positioning are unchanged.

The web app renders the **desktop layout** (a sidebar of nav links), not the
mobile tab bar, so `tabs` drives Home ↔ Settings through the sidebar.
`go-live` checks that the Live Dashboard (`/live`) requires login; this is
web-only coverage, with no current native Go Live scenario. Chat popout is also
web-only, as is `chat-wheel-scroll` (trackpad wheel input in the inverted
chat list), which also runs in a Firefox project because the bug it covers
was reported there. `vod` opens the VOD the harness publishes (its fixture, playable) and checks the node's
page title and the app's tab title (document titles have no native counterpart),
that it plays, and that the page's own `<video>` shows a frame with the app bundle blocked.
`branding-favicons` exercises authenticated light/dark favicon uploads, scheme
switches, persistence and deletion fallbacks, including the HTML before
hydration. It also decodes `/favicon.ico` as a browser image, verifying the ICO
signature, MIME type, branded pixels and bundled fallback after deletion.
It is web-only: native apps have no browser tab favicon, and branding image
uploads are already limited to the web.

`not-found` covers both web shells. Unknown root paths without a period or colon
show a generic 404 with a content-width Home action; query-string punctuation does
not make a path an account. Missing handles and DIDs show "User not found" after
the configured node's `com.atproto.identity.resolveIdentity` lookup; valid accounts
require neither a Bluesky profile nor a reachable PDS. Directory outages offer
Retry rather than claiming the
account is missing. Coverage includes account switching and real handle/DID
playback. The shared iOS/Android deep-link counterpart is
`.maestro/logged-out/not-found.yaml`.

`stream` also covers the narrow portrait web layout at 320 × 568, where the
live video sits above chat. It reveals the player chrome, exercises mute and
fullscreen entry/exit, and verifies that faded controls reveal instead of
accepting an unseen tap. Its readiness check uses the video itself: accumulated
chat history can virtualize the stream's initial system message, so that row is
not a reliable player prerequisite.

`player-viewport` opts into the Vite web beta and starts the real harness's HLS
stream at phone, tablet, square, and desktop sizes. After confirming playback,
it pauses through the normal shortcut and checks control visibility, viewport
containment, opacity, and pointer hit targets with chat open and closed. It
changes volume in both states, opens Settings, and checks fullscreen entry/exit
and control availability in fullscreen. Cases straddle the square-layout and
player-width boundaries; compact players retain theatre and danmu in Settings.
The touch case uses the embed player to verify 44px buttons and a working volume
hit area at narrow and tablet widths. Public AppView identity discovery is
substituted in the chat cases because the harness account is not publicly
indexed. The embed test uses real services throughout. This is web-only: iOS
and Android use the separate Expo/native player.

`player-breakpoints` exercises live playback at 23 widths in portrait and
landscape, including 1080 × 722 and immediately below, at, and above the theme
breakpoints (640, 768, 1024, 1280, 1536), sidebar boundary (981), and desktop
player boundary (1201). It checks that the mute button and whole volume slider
are fully inside the viewport, that opening the slider leaves the mute button
where the pointer found it, and that they change the actual video element's
audio state.
Side-chat layouts repeat those checks with chat open, closed, and reopened. This catches
controls clipped below the web shell's header: the compact player's height must
fill its available parent, not the whole browser window. These controls are
web-only; native live playback uses device volume controls.

`player-volume` checks Expo web's compact and desktop volume controls against the
real stream. Track clicks and thumb drags must agree with left-to-right pointer
position, the thumb must align with the track, and keyboard endpoints must mute
and restore full volume. The slider stays expanded during use and displays both
filled and remaining volume. Native iOS and Android live playback use device
volume controls instead.

`auto-publish-vods` saves and reloads the automatic publishing preference,
checks that the stream form's Create tab and Privacy & Security share it,
including the popout form, and hides the control without VOD beta access or
outside the Create tab. The compact checkbox keeps persistent-consent details in
its tooltip. The native Maestro flow opens the shared form by deep link, enables
the preference there, and verifies persistence in settings after a relaunch.
The browser flow also holds a recording opt-out request to verify another privacy toggle cannot
overwrite it while saving. Deleting the node's settings record also withdraws
automatic publishing consent; the PDS-backed regression for that index deletion
lives in `pkg/atproto/auto_publish_vod_test.go`. It also injects a deletion failure
and checks that later deletions still run while the commit watermark advances
only after successful reprocessing.

`prelive-playback` covers the pre-live account: its own dashboard preview plays
over HLS with an owner playback session, while anonymous requests and the leaked
session replayed from a foreign origin get 404 `StreamNotLive`; the same session
without Origin/Referer (a native player) still plays. The native counterpart,
`.maestro/logged-out/prelive-hidden.yaml`, checks no video plays for another
viewer.

`syndication` plays the test stream from the harness's second node, which pulls
it from the first over Media over QUIC (`SERVER2_URL`; see `docs/moq.md`).
`push` plays it from the third node, which the first node pushes it to
(`SERVER3_URL`, the first node's `--peers`). Both are web-only: node-to-node
transfer has no mobile surface, and the mobile flows play from the ingest node.

Web Push retention is covered at the push-service HTTP boundary by
`TestWebPushNotifierBlast` in `pkg/notifications/webpush_test.go`. Encrypted
requests carry `TTL: 300`, limiting queued delivery to offline browsers to five
minutes. This is a push-service contract, not browser UI behavior; native iOS
and Android notifications use the separate Firebase delivery path.

`captions` exercises both frontends (`sp_web_beta` selects the modern web
app): live/VOD CC preferences, real live text sent through
`place.stream.caption.pushCaptions`, caption-style persistence, dashboard
`captionPolicy` saves, and modern-web VOD caption import/download/rendering.
It uses the harness's `STREAM_KEY` bearer credential for live pushes, never a
PDS access JWT. Cues use the encoder wall clock and are pushed with fresh
timestamps while waiting for mastering and segment delivery. OAuth-only
management checks use `flows/login.ts` and the harness account.

VOD management opens the harness's `VIDEO_URI` directly through
`/dashboard/videos?video=<encoded AT URI>`, loading the owner's published record
from their PDS rather than depending on video-list indexing. Downloads use the
browser's real download flow, which trusts the harness certificate by its SPKI
pin; Playwright's standalone API request client does not inherit that pin.
Stream Settings saves the same `self` metadata configuration record as the
shared app, so caption policy survives reload and applies to future streams.
Avatar lookups are keyed by missing DID contents, so a successful Bluesky
response that omits the harness's Streamplace-only actor cannot trigger a
profile-fetch/render loop during playback. `use-avatars.test.tsx` covers that
case and repeated playback renders.

## OAuth over real HTTPS

`oauth-login` logs in the way a user does, through the node's OAuth proxy
and the local PDS's sign-in and consent pages. atproto OAuth will not run over
plain HTTP, with ports, or on `.test`-style names, and parts of it resolve
`did:plc` against a hardcoded `https://plc.directory`. So
`hack/e2e-web-local.sh` starts the harness with public DNS names for 127.0.0.1:
`--https-pds-hostname localhost-pds.streamplace.network` (plus a wildcard record
under it, for account handles) and
`--https-station-hostname localhost-station.streamplace.team` (the node's
broadcaster host: the app and the OAuth client). The two must be on different
registrable domains, as in production — the PDS rejects a same-site navigation
to its sign-in page. In that mode the harness:

- mints a throwaway CA and serves both on 127.0.0.1:443, routed by SNI (so it
  must be able to bind 443 — the container runs as root);
- publishes this build's lexicons into a local lexicon authority account (the
  stand-in for the account behind `_lexicon.stream.place`) and has the PDS
  resolve lexicons from it, so the OAuth permission set the app asks for
  (`include:place.stream.authFull`) is this branch's, not production's;
- runs a small proxy that sends `plc.directory` to the local PLC; the node and
  the browser use it;
- has each process trust the CA on its own (Go `SSL_CERT_DIR`, Node
  `NODE_EXTRA_CA_CERTS`, Chromium the leaf's SPKI) — nothing is installed
  system-wide;
- additionally prints `SERVER_HTTPS_URL`, `PDS_HTTPS_URL`, `E2E_PROXY_URL` and
  `E2E_TLS_SPKI`, which the config and the flow pick up.

Unauthenticated flows keep using the plain-HTTP `SERVER_URL`; OAuth and chat
popout tests establish their own login using the HTTPS URLs. Run with
`E2E_HTTPS_PDS_HOSTNAME=` to skip HTTPS; those tests then skip themselves.
Details are in `pkg/cmd/e2e_https.go`.

## Upstream-station topology

This is opt-in; the ordinary single-node suite is unchanged. Build the real
atmoq relay at commit `09a604b0b00b1eb063295746de1878a258e88d5b` with locked
Cargo dependencies, as CI does:

```bash
cargo install --git https://github.com/streamplace/atmoq \
  --rev 09a604b0b00b1eb063295746de1878a258e88d5b --locked atmoq
```

This includes the certificate-watcher fix from
[atmoq#20](https://github.com/streamplace/atmoq/pull/20): v0.1.1 treats Linux
certificate reads as changes, causing a continuous reload loop that can starve
live indexing. Build in an isolated directory rather than changing a sibling
checkout. Set `SP_E2E_ATMOQ_BIN` to the executable when it is not on `PATH`.

```bash
# Inside the pinned builder, after make app && make dev:
SP_E2E_ATMOQ_BIN=/path/to/atmoq \
  hack/e2e-web-local.sh --upstream-station -- upstream-station.spec.ts
# Equivalent flag source:
SP_E2E_UPSTREAM_STATION=true SP_E2E_ATMOQ_BIN=/path/to/atmoq \
  hack/e2e-web-local.sh upstream-station.spec.ts
```

The harness starts the existing PDS/PLC, an HTTPS upstream station, a separate
HTTP loopback node configured with `SP_UPSTREAM_STATION=did:web:<station>`,
and `atmoq serve` bridging the PDS's actual WebSocket firehose to QUIC.
The loopback node takes the bridge as its `SP_RELAY_HOST`. QUIC verifies the
throwaway CA and the leaf's loopback IP SAN; there is no insecure TLS override,
mock frame source or fake protocol server. The bridge uses a one-frame group
for sparse per-user traffic. URLs printed as evidence are `SERVER_URL`,
`UPSTREAM_STATION_URL` and `ATMOQ_RELAY_URL`.

The browser completes local → station → PDS login and consent, writes through
both independently DPoP-bound proxies, and verifies the exact returned record
URI appears in the local durable index after initial login sync. It checks the
real indexed PDS remains the PDS, while the local OAuth session targets the
station. A separately created, followed-but-unrelated account emits real PDS
commits before and after login. The local transport audit checks it is neither
scraped nor enumerated, and the local DB checks it is not indexed. Released
relay logs must show the user's DID track and no aggregate `atproto` track:
bandwidth selection comes from these per-DID subscriptions, not from merely
replacing WebSocket with MoQ. The bridge itself still ingests its PDS firehose.

Renewal coverage uses the actual browser's persisted DPoP key and local
`/oauth/token`. Only the stored access-token renewal timestamps are advanced
to make genuine station/PDS refresh deterministic; keys, tokens and protocol
responses are never faked. A grant-scoped fixture trigger keeps the old token's
timestamp expired through concurrent nonce writes; genuine token rotation ends
that override. Each attempt replaces the trigger so CI retries can reuse the
harness databases. A harness-stdin `restart-local` command restarts the real Go node
with its on-disk sessions and acknowledges readiness in a private file.
Authenticated writes and indexed history must survive that restart.
Real browser logout revokes the local downstream session and stops the final
local DID subscription without destroying the station's confidential PDS grant.
Chat submission waits for the restored OAuth session and initial streamer
profile; Enter during initialization leaves the draft intact rather than
clearing a message that cannot yet be sent.

The main account starts this topology with no livestream record, so the harness
encoder streams pre-live into the local node, which signs it unpublished and
pushes it to the station. Global setup logs in once so the local node indexes
the account (and its stream key), waits for that sync, and logs out again.
The first scenario, "a pre-live source stays private on the station until the
dashboard publishes it", then:

1. ends any open livestream through the PDS (the retry starting point) and logs
   in at the local node, as the Desktop user whose subscription lets it learn
   of the record and sign published segments;
2. logs in at the station as the owner, opens `/live` and requires real
   WebRTC frames (`srcObject` is a `MediaStream`; the video's clock advances);
3. checks from a separate anonymous context that the station answers the
   playlist 404 and lists no live user;
4. fills the title and presses Start Livestream on the station dashboard;
5. waits for the moderation feed and public playlist, checks the station posts
   the account's `app.bsky.actor.status`, and confirms the new account stays
   off the station's home page;
6. plays it over WebRTC and HLS with real frames, and requires the harness log
   to show no encoder restart in between ("test stream ended, restarting");
7. requires the local node's own feed to list it, then logs out of the local node
   so the next scenario's final-user revoke still cancels the DID track.

The renewal/restart scenario starts by ensuring an open livestream through the
PDS, so it runs alone as well as after the first.

Focused runs, inside the builder after `make app && make dev`:

```bash
SP_E2E_ATMOQ_BIN=/path/to/atmoq hack/e2e-web-local.sh --upstream-station -- \
  upstream-station.spec.ts -g "pre-live source stays private"
# only the second scenario (creates its own livestream record):
SP_E2E_ATMOQ_BIN=/path/to/atmoq hack/e2e-web-local.sh --upstream-station -- \
  upstream-station.spec.ts -g "local login, isolated DPoP"
```

Edge cases: a CI retry of the first scenario ends the previous attempt's
livestream and waits for the station to hide the stream again before it
starts. The encoder check counts log lines, so a fixture shorter than the run
would fail it. The dashboard record opts out of the idle timeout so it cannot
end itself mid-suite. Not covered here: eviction of older owner sessions (see
`prelive-playback.spec.ts`), pre-live data reaching the harness's MoQ peers,
and the packaged Electron Desktop app.

Prerequisites additionally include Python 3 with SQLite support (for fixture
inspection), a POSIX shell with `mkfifo`, free loopback HTTPS/TCP/UDP ports, and
the HTTPS DNS/trust prerequisites above. The FIFO, child process groups, TLS
keys, temporary databases and relay store are owned by and removed with the run.
Browser traces may contain temporary test-account credentials; treat the test
artifacts as sensitive and do not reuse these accounts outside the harness.

## Run it locally

```bash
# once: install the browser
pnpm --filter @streamplace/e2e-web install-browser

# build a streamplace binary that embeds the web app, then run the suite
make dev
hack/e2e-web-local.sh
```

`hack/e2e-web-local.sh` starts the harness, waits for `SERVER_URL`, runs the
flows, and tears the harness down. On a host without the cgo runtime, run it
inside the build container.

`E2E_SPEED` (`0` conservative, `1` fastest) tunes the initial interval for
fixture readiness and `toPass` assertions without reducing their deadlines.
Both back off exponentially. Pull requests use `0.9`.

Artifacts on failure (traces, screenshots, video) land in `test-results/` and a
report in `playwright-report/` (`pnpm --filter @streamplace/e2e-web report`).

To run just captions after building the current bundles and binary:

```bash
make dev && hack/e2e-web-local.sh flows/captions.spec.ts
```

## CI sharding and test selection

`hack/ci-select.mjs` plans pull-request runs from the branch diff and packs
`flows/*.spec.ts` into duration-balanced parallel shards. Shards and local
explicit-spec runs (`hack/e2e-web-local.sh flows/foo.spec.ts`) omit the MoQ
peer/push nodes and pre-live encoder unless a selected spec references
`SERVER2_URL`, `SERVER3_URL`, or `PRELIVE_ACCOUNT`. Specs that reference them
share one shard when they fit within an average shard, so the other shards
start a single station.

Pull-request descriptions can override selection with an HTML comment:

- `<!-- sp-e2e: focused -->`: run added/modified specs plus `smoke` and `stream`.
- `<!-- sp-e2e: full -->`: run every platform, shard, and ingest/PDS topology.
- `<!-- sp-e2e: web=flows/chat-*.spec.ts maestro=logged-in/chat-*.yaml -->`:
  run explicit spec/flow globs (combine with flags such as `av1`, `fmp4`,
  `alt-pds`, `upstream`, `edge`, `no-ios`, `no-safari`, `no-android`, `no-desktop`).

Preview the computed plan locally with `node hack/ci-select.mjs`.

## iPhone Simulator Safari

The macOS CI build runs one smoke test with Apple’s SafariDriver, not
Playwright’s desktop WebKit. It signs in to the harness’s PDS, sends a message
from a channel's page, checks that the draft clears, and reloads to verify the
message reached chat history. Safari pairs with its driver before starting
the one-station fixture. This smoke does not start video ingest or test
playback, so the OAuth and chat services do not compete with the media pipeline.
The shared native counterpart is `.maestro/logged-in/chat-submit.yaml`.

On macOS with Xcode and an installed iOS Simulator runtime:

```bash
make
brew install socat
sudo bash hack/e2e-https-macos.sh install
sudo /usr/bin/safaridriver --enable
# Temporarily map plc.directory to 127.0.0.1 in the host's /etc/hosts.
bash hack/e2e-safari-local.sh
```

Remove the hosts entry after the run. To remove the HTTPS relay, run
`sudo bash hack/e2e-https-macos.sh uninstall`. The runner deletes its
disposable simulator and only installs the harness CA there. Logs and failure
screenshots go to `js/e2e-web/test-results/safari` by default; set
`E2E_ARTIFACTS` to change that path. The test fills fields through Safari's
editor because [WebKit #322938](https://bugs.webkit.org/show_bug.cgi?id=322938)
can make Send Keys silently drop text on iOS. It checks that Send is reachable
at its on-screen center, then activates the rendered controls through the DOM;
it does not cover native taps, the software keyboard, or autocorrect.

## Benchmarks

`bench/` holds timing benchmarks, run by their own config against the same
harness (no looping stream, which would compete for the CPU):

```bash
SP_E2E_INGEST=none hack/e2e-web-local.sh --config playwright.bench.config.ts
```

`vod-ttff` uploads two copies of the harness fixture, then measures time to
first frame at `/<handle>/video/<tid>`: from navigation start to the first
frame the `<video>` presents (`requestVideoFrameCallback`). **Cold** opens it
in a fresh browser context (empty HTTP cache); **warm** opens it in a context
that has just played the other video for a few seconds. Each runs unthrottled
and over Chromium's network emulation (10 Mbps, plus 40 ms latency),
`VOD_TTFF_RUNS` times (default 5). It writes `bench-results/vod-ttff.{md,json}`
with medians and a per-milestone breakdown; CI's `bench-vod` job posts the
Markdown to the run summary.

A scenario fails when its median exceeds `bench/vod-ttff-baseline.json` by
both 25% and 300 ms. The baseline holds CI runner numbers: after a deliberate
change (or a faster result), copy `firstFrameMs` from the `bench-vod`
artifact's `vod-ttff.json` into it.

### Against a deployed node

`VOD_TTFF_VIDEOS` runs `vod-ttff` against any node, such as production,
without the harness. It takes two published watch URLs: warm runs play the
first one, and all runs measure the second. Upload and node setup are
skipped, and no baseline is applied unless `VOD_TTFF_BASELINE` names one.
A previous run's `vod-ttff.json` works as a baseline. To compare a deploy:

```bash
cd js/e2e-web
export VOD_TTFF_VIDEOS=https://stream.place/<handle>/video/<tid1>,https://stream.place/<handle>/video/<tid2>
pnpm bench && cp bench-results/vod-ttff.json /tmp/before.json
# ...deploy...
VOD_TTFF_BASELINE=/tmp/before.json pnpm bench
```

`cold` is cold only in the browser: from the second run on, the node's and
any CDN's caches hold the target video. Throttling adds to the real network
path, and results depend on it, so compare runs from the same machine.

### The proof of concept

`hack/vod-poc-local.sh` serves [`js/vod-poc`](../vod-poc/README.md) and runs
this config against it: `vod-poc` checks that its first frame needs no
request but the page and that it switches up to 1080p, and `vod-ttff`
measures it the same way as a node. CI's `bench-vod` job posts both reports.
