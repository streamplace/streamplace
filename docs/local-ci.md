# Running the GitLab pipeline locally

`make all` runs the build jobs from `.gitlab-ci.yml` in the pinned builder
container, in the same order the CI jobs produce them, and leaves artifacts in
`bin/`.

```sh
make all
```

Run it from a Linux host (or WSL2) with Docker. On the host it calls
`hack/container.sh`; inside the builder container it runs in place. The script
is `hack/all.sh`.

Native compiler failures stop the build before downstream packaging. Artifacts
already present after a failed run may be stale; rebuild rather than treating
existing `.deb` files as proof that the matching archives compiled successfully.

## What runs

- `test`: `make dev`, the Go test suite with `STREAMPLACE_TEST_COUNT=1`, and a
  lexicon regeneration check. The check fails only if running `make lexicons`
  changes the tree, so it also works with unrelated local edits (CI's
  `make ci-lexicons` compares the whole diff). The test build uses
  `build-test-linux-amd64` so that it does not share a build directory with the
  static release build.
- `linux-amd64`, `linux-arm64`, `windows-amd64`, `darwin-amd64`,
  `darwin-arm64`: the node build, `test-vod` (where the binary can run),
  `desktop-$TARGET`, and `pkg-$TARGET`.
- `android-debug` and `android-release`: build APKs, AABs, and bundletool `.apks`
  archives directly, without the GitLab registry upload steps.
- `desktop-darwin`: `make desktop-darwin-linux` packages both architectures
  with Electron Forge, signs each `.app` with `rcodesign` in the Forge
  `postPackage` hook, and builds the DMG with `hack/make-dmg.sh` (hfsprogs +
  libdmg-hfsplus). Without `DEVELOPER_CERTIFICATE_BASE64` the app is ad-hoc
  signed; with `APPLE_CODESIGN_API_KEY` it is notarized and stapled.
- `build-ios`: `make ios` on a macOS machine. This is the only job that cannot
  run on Linux, because it needs Xcode. With `MAC_HOST`, `make all` checks the
  remote commit and retrieves the resulting archive into the local `bin/`.
  GitLab's `build-ios` job remains disabled until a macOS runner exists.

The tag-only publishing jobs (`npm-release`, `release`, `deb-release`,
`homebrew-release`) are not run: they need CI credentials and should not fire
by accident.

## Tag checkouts

`make all` detects an exact tag with `git describe --tags --exact-match` and
sets `CI_COMMIT_TAG`, so `make version` produces `vX.Y.Z` instead of a
`vX.Y.Z-<hash>` snapshot and the embedded update URLs use the `latest`
channel. The checkout must be exactly at the tag and clean; one commit past it
is a branch build.

The mobile app's `version`, `runtimeVersion`, and Android `versionCode` come
from `js/app/package.json` at that tag, not from the tag name. Verify the tag
contains the intended release bump:

```sh
git show v0.12.12:js/app/package.json | grep -E '"(version|runtimeVersion)"'
```

`make all` skips iOS unless `MAC_HOST` is set. The remote checkout must be at
the same commit; the script verifies that and passes the tag/branch metadata
into the remote `make version`. If the tag was created after the remote clone,
run `git fetch --tags` there; the script checks that the remote has the tag.

## Publishing releases on ATProto

After configuring a PDS app password, one command builds the supported pipeline,
uploads the release files as PDS blobs, and publishes release records:

```sh
export SP_RELEASE_PDS=https://your-pds.example
export SP_RELEASE_PASSWORD=your-app-password

# Development build: the existing DESC version, published to next.
make release-atproto

# Stable build: run at the commit identified by this existing tag.
make release-atproto RELEASE_VERSION=v0.12.12
```

Build-and-publish requires a clean checkout, including nonignored untracked files,
so the source commit actually identifies the code being built. It reuses
`make all`, including its signing configuration; it does not cut a tag or publish
to npm, Homebrew, or the Debian repository. Stable versions must match their tag;
development versions must contain the source commit's hash prefix and an ancestor
version tag. Stable releases use `latest`; development builds use `next`.
Stable build-and-publish also sets `SP_PRODUCTION_RELEASE=true` for the builder
and remote Mac, selecting Streamplace's production mobile identity (`tv.aquareum`)
instead of the standalone development identity (`tv.aquareum.dev`).

Both the Linux and GitLab pipelines publish 19 standard distributables, including
Android APKs and AABs. Bundletool `.apks` archives are build intermediates and are
not published. Missing required outputs fail before publication. iOS requires
`MAC_HOST` and optionally `MAC_REPO`; without a Mac it is explicitly reported as
skipped, just as with `make all`. `ALL_STRICT=1` makes that skip fatal. Existing
signing credentials and `SIGN_OFFLINE` behavior are unchanged.

To publish already-built or separately signed artifacts without rebuilding:

```sh
make publish-atproto \
  RELEASE_VERSION=v0.12.5 \
  RELEASE_COMMIT=29e8e011091d3a5c1d2aac73a42f85786e0b16e2 \
  RELEASE_ARTIFACTS=/path/to/release-artifacts
```

The source commit and tags must exist locally. A historical commit is supported
in this prebuilt mode; build and CI modes require the producers' checkout commit.
The artifact directory may contain other versions and known build intermediates:
only the exact version's deliverables are staged. Supplied iOS archives are
included when present; bundletool `.apks` archives are ignored. Unknown
matching-version files, missing standard outputs, ambiguous Windows update
packages, and invalid registry checksums fail rather than publishing an
incomplete release.

Add `RELEASE_DRY_RUN=1` to preview the records without PDS credentials or network
access to the PDS. This does not skip a requested build or GitLab download.
`RELEASE_CHANNEL` overrides the channel and `RELEASE_CHANGELOG` supplies a canonical
changelog URL. Omit the changelog if none is available; it cannot be added to an
immutable version later.

### Records and account

The default publisher is stream.place,
`did:plc:rbvrr34edl5ddpuwcubjiost`. Override `SP_RELEASE_DID` for another account;
`SP_RELEASE_IDENTIFIER` optionally supplies a different login identifier. The
authenticated DID must equal the publishing DID. Keep credentials in environment
variables, not command-line arguments.

The publisher uses the draft from
[`did:plc:zimrxnxvvkwixvtkazpx3zfx`](https://pds.kart.sh/xrpc/com.atproto.repo.listRecords?repo=did:plc:zimrxnxvvkwixvtkazpx3zfx&collection=com.atproto.lexicon.schema),
pinned in `js/streamplace/scripts/release-schemas.json`. It validates record bodies
and artifact fragments locally before publishing:

- `streamplace` owns node/mobile artifacts; `streamplace-desktop` is its child.
- Each manifest includes a pinned `software.release.defs#gitRevision` and native
  `software.release.defs#blobArtifact` fragments, with runtime targets.
- macOS targets use `macos`; architectures use `amd64` and `arm64`. Android and
  iOS architectures are unspecified rather than inferred from build flavors.
- Version keys are `streamplace.<version>` and
  `streamplace-desktop.<version>`; channel keys similarly use dots, with the
  draft's `channel` field. Manifest keys are TIDs.

Uploads are streamed, verified against local SHA-256 blob CIDs and sizes, and
retain the MIME type returned by the PDS. Once all uploads succeed, projects,
manifests, versions, channels, and changed lexicon schemas are written in one
atomic repository commit.
Conflicting repository writes fail safely. Identical reruns are no-ops; changing
an already published release fails, and rerunning an older release does not roll
its channel back.

The same publisher maintains `com.atproto.lexicon.schema` records for every
`place.stream.*` definition in the current checkout, keyed by its full NSID.
Imported namespaces are not republished. Unlike immutable release manifests,
schema records represent the current namespace definitions: missing records are
created, changed records are updated, and identical records are left untouched.
An identical release can repair its schema records without uploading artifacts
again. Publishing historical prebuilt artifacts still uses the current checkout's
schemas, not a historical schema snapshot.

Run `make lexicons` after changing definitions. It generates
`lexicons/place/stream/authFull.json` from Streamplace's record collections before
generating bindings and documentation; commit those generated outputs. Neither
generation nor schema publication starts Streamplace or its internal PDS.
Publication does not change DNS lexicon-authority configuration.

Choose one build/publisher for each version. Independent rebuilds are not
necessarily byte-identical, especially after signing, and cannot replace an
existing immutable release. Reuse its original artifacts for reruns, with the
same optional iOS artifact set.

The PDS must support large release files. The reference PDS defaults to 5 MiB per
blob; configure a suitable limit, for example `PDS_BLOB_UPLOAD_LIMIT=1073741824`,
along with reverse-proxy limits and sufficient storage for multiple gigabytes per
release. An advertised upload limit is checked before any upload.

### GitLab

The tag-only `release-atproto` job waits for every enabled producer, including
Windows, and the test job. Configure `SP_RELEASE_PDS` and `SP_RELEASE_PASSWORD` as
masked/protected CI variables, plus account overrides if needed. The job runs:

```sh
make ci-release-atproto
```

CI publication runs directly in the job's configured build environment; it does
not require Docker, Podman, or container marker files. Standalone build and
prebuilt-artifact commands retain the existing builder-container workflow.

This collects the exact generic-package name and version using `CI_JOB_TOKEN`,
paginates package/file lists, and verifies downloaded sizes and SHA-256 hashes
before using the same publisher as the host command. Registry credentials are
not forwarded across origin-changing redirects. Existing GitLab releases and
other distribution jobs remain enabled.

GitHub's `release package` check runs `make ci-check-release-atproto` on pull
requests and pushes to `next`. It checks filenames from the GitLab upload recipes
for unknown or missing files without building or uploading artifacts. Tagged
GitLab releases still check the actual registry contents before publishing.
OBS plugin archives already ship inside the desktop app and are not published as
separate ATProto downloads.

The lower-level Node publisher can also run directly on a host with workspace
dependencies installed; `node js/streamplace/scripts/release.mjs` prints its
required flags. Unlike the Make wrappers, it publishes the supplied subset of
files and does not enforce the full producer matrix.

Run release regressions against an isolated local PDS with:

```sh
pnpm --filter @atcute/internal-dev-env test:release
```

## Signing Windows releases

The GitLab `build-windows-amd64` job requires Azure Artifact Signing for release
tags (`vX.Y.Z` or `X.Y.Z`). Ordinary branch and PR builds stay unsigned.
Signing happens before publication: the node ZIP, OBS plugin ZIP, Desktop
installer and Squirrel update all contain signed executables. Signing an
installer alone does not authorize its embedded node or the DLL loaded by OBS.

1. Create an [Artifact Signing account and Public Trust certificate profile](https://learn.microsoft.com/en-us/azure/artifact-signing/quickstart)
   after completing publisher identity validation.
2. Create an Entra application and grant its service principal **Artifact
   Signing Certificate Profile Signer** on that profile. Protect the release
   tag in GitLab. Configure an [OIDC federated credential](https://docs.gitlab.com/ci/cloud_services/azure/)
   with issuer `https://git.stream.place`, audience `api://AzureADTokenExchange`
   and subject `project_path:streamplace/streamplace:ref_type:tag:ref:<exact-tag>`.
   Authorize each new release tag; do not authorize arbitrary branches, forks or PRs.
3. Set protected GitLab variables `AZURE_TENANT_ID`, `AZURE_CLIENT_ID`,
   `AZURE_SIGNING_ACCOUNT`, `AZURE_SIGNING_PROFILE` and `AZURE_SIGNING_ENDPOINT`
   (regional URL, e.g. `https://eus.codesigning.azure.net`). No client secret
   or certificate file is needed. Missing credentials, denied signing requests
   and timestamp failures stop the release.

For a local signed build, grant your Azure identity the same profile role.
Export the account, profile and endpoint above plus:

```sh
export SP_WINDOWS_SIGN=1
export AZURE_SIGNING_ACCESS_TOKEN="$(az account get-access-token \
  --resource https://codesigning.azure.net --query accessToken -o tsv)"
```

Use a trusted builder; never put the token in source, a Make command line, or
an artifact. `make all` forwards it to the Windows lane. For individual
`docker exec` builds pass `-e SP_WINDOWS_SIGN -e AZURE_SIGNING_ACCESS_TOKEN
-e AZURE_SIGNING_ENDPOINT -e AZURE_SIGNING_ACCOUNT -e AZURE_SIGNING_PROFILE`
and run `make windows-amd64`, `make obs-plugin-windows-amd64`, then
`make desktop-windows-amd64`. Refresh the short-lived local token if necessary.
Publishing existing artifacts does not retroactively sign them.

On a fresh Windows test account with Smart App Control **On**, run
`SP_WINDOWS_SIGN=1 bash util/windows-selftest.sh <installer-url>` in MSYS2.
It checks Authenticode before installation and on installed executable
content (including the OBS plugin), launches the embedded node, and runs the
Desktop self-test. Then install the bundled plugin and start an OBS MoQ
stream. Wine can test packaging and startup, but does not enforce SAC.

## Building and signing separately

The macOS artifacts need the Developer ID certificate after they are compiled:
both the Go binary and every Mach-O inside the Electron app gain a signature.
To keep the certificate off the build machine:

```sh
# Big machine (builder container):
make build-signable

# Signing machine (certificate + rcodesign):
make sign SIGN_INPUT=dist/streamplace-<version>-sign-input.tar.gz
```

`build-signable` compiles the two darwin binaries with `SKIP_SIGN=1`, packages
both Electron `.app` bundles with `STREAMPLACE_SKIP_SIGNING=1`, and writes
`dist/streamplace-<version>-sign-input.tar.gz` plus a `.sha256`. The tarball
contains the unsigned binaries, unsigned app bundles, `VERSION`, `COMMIT`, a
`SHA256SUMS` file, and a `SYMLINKS` listing. The build machine does not need
any Apple credentials.

`build-signable` needs the pinned builder container (Go, Node/pnpm, Meson,
Rust, osxcross) and nothing else: no prior `make dev`, no Apple credentials,
and no macOS. `sign` is the opposite: it needs `rcodesign`, `zip`, and the
host DMG tool (`hdiutil`, or hfsprogs/libdmg-hfsplus on Linux), but not the
build toolchain.

`sign` verifies `SHA256SUMS` and `SYMLINKS`, signs each binary and app with
`rcodesign`, optionally notarizes and staples, and writes the release artifacts
to `bin/`:

- `streamplace-<version>-darwin-{amd64,arm64}.tar.gz`
- `streamplace-desktop-<version>-darwin-{amd64,arm64}.{zip,dmg}`
- `streamplace-<version>-SHA256SUMS`

Without `SIGN_INPUT`, `make sign` signs the in-place `build-darwin-*` and
`js/desktop/out` trees (that mode needs Go to compute the version). The signing
machine needs the checkout for `hack/` and `js/desktop/entitlements.plist`.

Signing offline is supported with `SIGN_OFFLINE=1`. Note that Apple notarization
requires a secure timestamp from Apple's timestamp server, so an offline
signature is **not** notarizable without re-signing with the certificate while
online. If the signing machine can reach Apple, leave `SIGN_OFFLINE` unset and
set `APPLE_CODESIGN_API_KEY` to notarize in the same pass.

Relevant environment:

- `DEVELOPER_CERTIFICATE_BASE64`, `DEVELOPER_CERTIFICATE_PASSWORD` — required
  for a real signature; `ALLOW_ADHOC=1` permits an ad-hoc build instead.
- `APPLE_CODESIGN_API_KEY` — App Store Connect API key JSON, enables
  notarization (`SIGN_NOTARIZE=auto` by default).
- `SIGN_NOTARIZE=0|1|auto` — override notarization.
- `SIGN_TIMESTAMP_URL` — rcodesign timestamp server; `none` disables it.
- `SIGN_OFFLINE=1` — implies `SIGN_TIMESTAMP_URL=none` and `SIGN_NOTARIZE=0`.

`make all` still builds and signs in one go on the build machine; the split is
for moving the certificate to a separate environment.

## iOS on a macOS machine

Set `MAC_HOST` to an SSH destination whose checkout is clean and at the same commit:

```sh
MAC_HOST=admin@mac-mini MAC_REPO=/Users/admin/streamplace make all
```

The remote needs the same toolchain the CI macOS job installs (Go, Node 26,
pnpm 12, Meson, Rust, Xcode 26.6). Intel macOS native builds also require NASM
for x264's enabled assembly paths. Without `MAC_HOST`, `make all` prints the
skipped iOS job and exits successfully; set `ALL_STRICT=1` to make that a failure.
`MAC_REPO` overrides the remote checkout path, including paths with spaces or
quotes; it defaults to the local checkout's absolute path.

There is no way to build the iOS archive on Linux or Windows: `xcodebuild`
and the iOS SDK only exist on macOS. On an AMD/Threadripper host, the practical
option is a macOS VM (OSX-KVM/OpenCore with the AMD kernel patches) or a
physical/cloud Mac. Xcode 26.3 supports macOS Sequoia 15.6 and later, so an
x86_64 VM is sufficient; the archive is built with `CODE_SIGNING_ALLOWED=NO`,
so no Apple account is needed for the build itself.

The iOS CI job also runs the existing Home → Videos → Settings Maestro flow
against an unsigned simulator Release build, with OTA updates disabled:

```sh
make ios-simulator
bash hack/ios-smoke.sh
```

The runner creates and removes its own simulator; screenshots and logs remain
under `.maestro/artifacts/ios/`.
CI allows five minutes for Maestro's cold XCTest driver startup. The shell flow
then waits up to one minute for its initial Home tab: on a cold hosted simulator,
the first app hierarchy arrived more than 20 seconds after launch while Maestro
dismissed the notification prompt. Later navigation assertions retain their
default timeouts. Maestro handles notification permission prompts itself; the
shell flow must not tap Allow a second time after the dialog has disappeared.

## Dependency upgrades and deployment

`mise.toml`, `docker/build.Dockerfile`, and the workspace manifests pin the
development toolchain. pnpm settings live in `pnpm-workspace.yaml`, including
the explicit native build-script allowlist; pnpm 12 no longer reads
`node-linker` from `.npmrc`.
Filtered installs still execute the root `prepare` hook. Include the i18n and
brand workspaces so their translation and asset generators have dependencies.
The shared `glex` command clears cross-target compiler and Go environment
variables because code generation must execute on the build machine.
The native Cargo build likewise supplies separate host compiler wrappers for
proc-macro dependencies while retaining Meson's target/sysroot wrappers.
The builder and macOS CI use HTTP/1.1 only for Git fetches from freedesktop.org:
its HTTP/2 responses have truncated pack downloads across fresh CI runners.
The GitLab mirror runs after builder publication so a branch that changes
the immutable image hash cannot start jobs before that image exists.
It permits a non-fast-forward mirror update only when GitHub marks the source
push as forced, so rebases propagate without forcing ordinary branch pushes.

The Expo SDK 58 / React Native 0.88 upgrade requires new iOS and Android
binaries. Its OTA runtime is `0.13.0`, separate from the previous `0.12.0`
runtime; do not publish the upgraded JavaScript to the old runtime.
Regenerate native projects with the existing prebuild target before building.
The deprecated edge-to-edge library is replaced by React Native's built-in
edge-to-edge support and the maintained navigation-bar controls.
Gesture Handler 3 reports unsuccessful completion as `event.canceled`.
Portrait mouse clicks preserve a preceding hover reveal; touch taps still
toggle controls, and canceled gestures do neither.
Firebase Apple SDK 13 is distributed through Swift Package Manager only.
The Expo build-properties plugin selects dynamic iOS frameworks, as required
by React Native Firebase 27; do not restore the old static-linking overrides.
Expo's precompiled React Native integration builds the WebRTC pod as a static
library. The existing WebRTC plugin exposes `WebRTCModuleOptions.h` through the
app's Swift bridging header instead of importing a nonexistent framework module.

Electron's application sources use TypeScript's bundler resolution and preserve
imports for webpack; Forge's Node-loaded configuration keeps Node16 resolution.
Webpack CSS imports and Forge-injected preload paths have ambient declarations.
The desktop updater uses its existing static feed directly, with the same
ten-minute interval and restart prompt, rather than depending on a second updater.
The synthetic desktop playback fixture reads the shipped Geist Mono font from
`app.Assets()`, not obsolete Atkinson filenames in Expo's hashed export output.

Expo's streaming fetch stays enabled. The scoped `@atproto-labs/fetch` patch
backports the bounded JSON reader from [upstream PR #5805](https://github.com/bluesky-social/atproto/pull/5805):
the published parser constructs a streaming `Response` using React Native's
incompatible global constructor, silently preventing DPoP nonce retries.
Remove the patch when a published release includes the upstream correction.
The native timezone fixture starts with a capital letter so sentence
capitalization cannot change the record lookup; its stored offset and send-time
assertions remain unchanged.

Iroh 1.x uses `endpoint...` tickets and a new transport protocol. Upgrade
communicating nodes together and exchange newly generated tickets; old
`node...` tickets and mixed-version peers are not compatible.

Some dependencies intentionally stay on compatible release lines:

- TypeScript 6.0 matches `typescript-eslint`'s supported `<6.1` range; Expo's
  Babel preset still requires Babel 7.
- `debug` 4 synchronously requires `supports-color` but omits its optional peer's
  version range. The package extension supplies the CommonJS-compatible <9
  range: a hoisted ESM-only 10.x detector returned the wrong export shape and
  triggered Node 26's module-facade assertion during Android update generation.
  Consumers that explicitly depend on the ESM detector still resolve 10.x.
- Meson 1.11.2 retains working cross-machine GLib fallback resolution.
  With 1.12.1, native GLib/libffi fallback fails during ARM and Windows static
  configuration and leaves GStreamer unable to retrieve its host GLib subproject.
- Lex schema 0.2.9 avoids the conflicting `walk` exports between the published
  `@atproto/lex` 0.4.4 and schema 0.2.10, which prevent PDS startup in Node.
  Remove that override when the matching lex migration is published.
- UniFFI 0.28 matches the Go binding generator's metadata ABI. Gossip 0.101
  matches the topic types exposed by `iroh-smol-kv`.
- The C2PA fork retains Streamplace's signing APIs, and the FFmpeg fork retains
  Livepeer's signature exports. Use published compatible fork revisions, not
  upstream replacements that remove those APIs.
- Echo 4 and JWX 2 match the public middleware/context and key types exposed
  by the current `oatproxy` and AT Protocol OAuth client dependencies.
- Indigo uses the 2026-10-08 revision before its repository-host API was
  deprecated. Its newer `atproto/repo` replacement explicitly cannot implement
  a repository host yet. This avoids adopting deprecated APIs or rewriting
  repository storage as part of a dependency refresh.
- The builder remains Ubuntu 22.04 to preserve the glibc 2.35 release baseline
  and cross-compilation sysroots. Runtime images use Ubuntu 26.04 LTS.
- The Windows sysroot uses MinGW-w64 14 headers, CRT and winpthreads, built from a
  checksum-pinned release with the existing GNU C++/MSVCRT ABI. GLib 2.90's
  WinRT package parser needs headers missing from Ubuntu 22.04's packaged SDK.
  LLVM-MinGW cannot replace it directly: its C++ standard library and CRT
  objects are incompatible with the existing GNU static-library graph.
  The GNU binutils 2.47 linker understands the exclusion directives emitted by
  current Rust COFF objects; the packaged 2.38 linker ignores them.
- OSXCross uses its supported LLVM flavor with LLVM 23 and `ld64.lld`.
  The legacy cctools flavor uses the old disassembler callback ABI; the newer
  cctools flavor's libdispatch dependency fails LLVM 23's warnings-as-errors
  build. This avoids patching or suppressing diagnostics in either dependency.
- Some current upstream packages still require older dependency APIs: the local
  PDS uses Nodemailer 6 and Zod 3, the local PLC uses Kysely 0.23, and Expo's
  tooling uses older glob/minimatch majors. `pnpm audit --prod` still reports
  advisories in those trees; this refresh does not claim a clean security audit.
  Compatible fixes for pinned form-data, selector-parser, gRPC and stream-json
  releases are scoped in the workspace overrides. The unused native Markdown
  renderer was removed instead of carrying its obsolete parser dependencies.

## Notes

- A fresh checkout is assumed, like a CI runner. If `build-linux-amd64` was
  configured for the shared dev build, `make all` reconfigures it for the
  static release build. Run the release targets manually with a different
  `BUILDDIR` if you need to keep that dev build intact.
- Container build sessions are awaited before returning their exit status, so
  failed commands stop their lane and temporary signing keys remain available
  until the command finishes.
- The builder image must be the one pinned in `.ci/dockerfile-hash.yaml`.
  `hack/container.sh` warns if an existing container runs a different image;
  recreate it after the pin changes.
- The portrait player component suite loads its real controls during test
  collection, before per-test and fake-timer deadlines begin. A cold transform
  can exceed five seconds on hosted macOS; importing inside the first test made
  it time out and leak overlapping React `act` work into later cases. Keep
  control behavior assertions independent of module-transform speed.
