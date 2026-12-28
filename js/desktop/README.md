# Streamplace Desktop

Desktop shows only its `/desktop` screen: the app redirects every other route
there except `/multi`, which the self-tests play streams on. Its public HTTP
listener is `127.0.0.1:38080`; OBS ingest uses the internal port `39090` only.

## Logs

The node's output goes to `node.log` (the previous file's to `node.previous.log`)
in Electron's log folder: Windows `%APPDATA%\streamplace-desktop\logs`, macOS
`~/Library/Logs/streamplace-desktop`, Linux `~/.config/streamplace-desktop/logs`.
**Open log folder** on the Desktop screen and in the startup/crash dialogs opens it.
Logs rotate on restart and at 20 MiB; self-test nodes use separate named log files.

## Connecting OBS

Accept Desktop's plugin install, restart OBS, then pick **Settings → Stream →
Streamplace**. Or, with OBS closed, press **Connect OBS** in Desktop to configure
the current profile. The plugin fills an empty key with `streamplace-desktop`;
the node streams as the account logged into Desktop, without copying a key.

**Get Stream Key** opens `http://127.0.0.1:38080/desktop/obs` to bring up Desktop's
login. Ingest goes to `http://127.0.0.1:39090`, never the public listener.

By default, when a teleport ends your livestream, Desktop stops streaming in
OBS. OBS handles recording just as if you clicked **Stop Streaming**. To leave
OBS streaming, turn off **Stop OBS after a teleport** in Desktop's **OBS** card.
The setting requires the updated bundled plugin.

## Streaming a website (`--stream-website`)

`streamplace-desktop --stream-website <url> --stream-key <key>` renders the page
offscreen and streams it until interrupted, at 1920x1080, 60fps and 9000 kbps
unless `--width`, `--height`, `--fps` or `--bitrate` say otherwise. By default
(`--transport fmp4`) it encodes with WebCodecs (`--codec h264|av1`, CBR, 1s keyframes,
`latencyMode: "quality"`, no B-frames) plus both AAC and Opus audio, so no node
has to transcode audio. The fragmented MP4 goes to a node's internal
`/api/ingest/fmp4/<key>`: a bundled node started for the run (`SP_*`
variables configure it as they do Desktop's), or the running node at
`--fmp4-endpoint <internal listener origin>`, which lets one node carry several
captures. The node forwards the stream to its station over MoQ. Any account's
stream key works; the account need not be logged in to the node.
`--transport whip` instead sends WebRTC to `--whip-endpoint`
(default `https://stream.place`). Without hardware encoders, Linux falls back to
software H.264/AV1 and a WASM AAC encoder.

## `pnpm run start`

Boot up Streamplace Desktop for development. It loads the node at
`http://127.0.0.1:38080` (`SP_HTTP_ADDR` overrides that), which serves the
frontend and the APIs. With a node started by `make dev`, its launcher sets
`SP_DEV_FRONTEND_PROXY=http://127.0.0.1:38081` and the node proxies Metro.

- `AQD_SKIP_NODE`: (default `true`): Skip booting a Streamplace node from within
  the app so you can test against the node you're already running locally. Set
  it to `false` to let Desktop start its own node, which serves the frontend
  embedded at build time: after frontend changes run `make app` and then
  `make dev` (`make dev` alone skips an existing `js/app/dist`), and restart the
  node that serves it.

Sign-in opens in the system browser. The local node receives the return at
`/app-return/desktop/<token>` and holds it for the app, which polls the node
and completes the login; the browser shows "You're logged in" and may be
closed. If a dev login stays inside the window, the renderer is running an old
bundle: restart `pnpm run start`.

## Discord presence

The Discord card publishes rich presence from the node's `/api/websocket`
livestream view while the signed-in account's `place.stream.livestream` record
is live: Discord shows `🔴LIVE` and the stream link (the record's
`canonicalUrl`, else `https://stream.place/<handle>`). It connects to the
desktop Discord client over its local RPC socket and retries while the setting
is on, so starting Discord later works.
`AQD_DISCORD_CLIENT_ID` overrides Streamplace's Discord application ID.

## `pnpm run package` / `pnpm run make`

Bundles the node binary (`make <platform>-<arch>`) and the OBS plugin from the
same commit (`make obs-plugin-<platform>-<arch>`, in `bin/`). Desktop installs
or updates that plugin in OBS (`src/obs.ts`); `pnpm run start` uses the copy the
last package run unpacked into `out/obs-plugin/`.

## `pnpm test`

Unit tests for the OBS plugin installer and profile writer.

## Desktop E2E (Linux)

Desktop has its own Playwright config and flows in `js/e2e-web/desktop/`.
It shares the web suite's tooling, dummy PDS/PLC harness, and OAuth login helper,
not its full-node scenarios, browser storage state, or live-stream setup.

Inside the pinned builder, after `make provision`:

```sh
make obs-plugin-linux-amd64
pnpm --filter streamplace-desktop package
cargo install --git https://github.com/streamplace/atmoq --rev 09a604b0b00b1eb063295746de1878a258e88d5b --locked atmoq
apt-get update && apt-get install -y xvfb qt6-qpa-plugins
xvfb-run -a hack/e2e-desktop-local.sh
# Just the login smoke:
xvfb-run -a hack/e2e-desktop-local.sh -- login.spec.ts
```

The teleport flows launch real OBS Studio 30.2.3 and check streaming and
recording. Install the [OBS Studio 30.2.3 release package](https://github.com/obsproject/obs-studio/releases/tag/30.2.3)
for your Ubuntu version before running them.

The runner starts an isolated HTTPS station and dummy PDS, with no media ingest.
Each test launches the real Electron entry point and its own single-user node,
using temporary node/browser/XDG config directories and unused loopback ports.
The login smoke signs in and authorizes at the PDS, returns to Desktop, and checks
the account remains signed in after a reload. The OBS flow also checks the
connection and signed-in account survive closing and reopening Desktop.

`SP_E2E_ATMOQ_BIN` selects an installed atmoq executable; `E2E_DESKTOP_MAIN`
overrides the packaged `.webpack/<arch>/main/index.cjs` entry point.
After Desktop source changes, rerun `pnpm --filter streamplace-desktop package`.
After embedded frontend changes, run `make app && make dev` first.

Add Desktop scenarios as `js/e2e-web/desktop/*.spec.ts`, using `test` from
`./fixture`. No web global setup or existing login state is required.
`e2e-desktop` in GitHub Actions runs this suite separately and uploads
`desktop-test-results/`, `desktop-playwright-report/`, and the harness log on
failure. Traces, Electron/node logs, and failure screenshots are attached to
the Playwright report; local results live under `js/e2e-web/`.

## Single-user node

Desktop's bundled node is a single-user AppView: it runs the same indexing as
any node, but only for the accounts logged into it. It starts with
`SP_UPSTREAM_STATION=did:web:stream.place` and
`SP_RELAY_HOST=moqt://streamplace.network`. Set `SP_UPSTREAM_STATION` to
another station DID to override it, or explicitly to an empty string to run an
ordinary standalone node (which then keeps the default relays).

With a station:

- **Firehose.** The node subscribes to one per-DID track per logged-in
  account on each `--relay-host`, which must all be MoQ relays (atmoq serves a
  per-DID track on demand). It never takes the aggregate firehose, and its own
  PDS firehose is left out.
- **Indexing.** Startup, sweeps, history backfill and event handling use the
  same persisted OAuth eligibility; previously indexed repos do not authorize
  new scraping, and no other account's identity is resolved. Logout removes
  eligibility when the last local grant ends. Existing indexed records remain
  on disk, but no longer receive updates. After subscribing or reconnecting,
  the node queues a head check and shallow repair for that DID behind any
  active sweep. Reconnect bursts coalesce into one pending repair per DID; a
  gap during an active repair retains one follow-up.
- **OAuth.** Three independent DPoP sessions: frontend → loopback node → HTTPS
  station → PDS. Only the station needs a public HTTPS callback and retains the
  long-lived PDS session, so logins last as long as a confidential client's.
  The station is the `#streamplace` HTTPS origin in its DID document; startup
  stops if it is missing. The local node's issuer and frontend callback use its
  actual loopback port; `SP_HTTP_ADDR` and `SP_HTTP_INTERNAL_ADDR` can override
  the Desktop listener defaults. Sign-in opens in the system browser, so
  passkeys work; the node's `/app-return/desktop` page holds the callback for
  the running app, which polls and completes the login.
- **Streams.** Unless `SP_PEERS` is set, the node pushes the streams it
  ingests to the station over MoQ (see `docs/moq.md`).
- **Labelers** are not followed: their firehoses carry other accounts.

For development with the embedded frontend, run `make app && make dev`; a node
started through `make dev` proxies the dev server unless
`SP_DEV_FRONTEND_PROXY=` is set. Auto-update behavior is unchanged.
