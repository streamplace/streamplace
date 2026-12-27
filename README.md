<p align="center">
  <img src="streamplace-logo.svg" width="200" alt="Streamplace logo">
</p>
<h2 align="center">Streamplace</h2>
<p align="center"><strong>Solving Video for Everybody Forever</strong></p>

Welcome friends! This is the codebase for Streamplace, live video built on the
[AT Protocol](https://atproto.com), which is the same protocol that powers Bluesky.

Get started fast:

- **Web: [stream.place](https://stream.place)**
- **Download: [stream.place/download](https://stream.place/download)**
- **Docs: [stream.place/docs](https://stream.place/docs)**

## Development Resources

The server is written in Go (`pkg/`, `cmd/`) and the app is a
[React Native](https://reactnative.dev/) application in TypeScript (`js/`).
The `place.stream.*` Lexicons live in [`lexicons/`](lexicons/).

You don't _need_ to understand the AT Protocol to work with Streamplace, but
it helps quite a lot. Learn more at [atproto.com](https://atproto.com/guides/overview).

Good places to start:

- [Quick start: streaming](https://stream.place/docs/guides/start-streaming/quick-start)
- [Development setup](https://stream.place/docs/guides/start-contributing/streamplace-dev-setup)
- [Self-hosting](https://stream.place/docs/guides/installing/downloading-streamplace)
- [API reference](https://stream.place/docs/lex-reference/place-stream-defs)

## Contributions

Streamplace's canonical repository is hosted on
[Knotless](https://knotless.dev/stream.place/streamplace) (mirrored to GitHub
for heavy CI runs).

Check for existing issues before filing a new one, and open an issue for
discussion before submitting a large PR. Questions and chat are welcome on
[Discord](https://discord.stream.place).

### Commit Messages & Changelogs

Use [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`,
`fix:`, `perf:`, `refactor:`, `chore:`, `docs:`, `ci:`, `test:`, with `!` for
breaking changes). Release notes in [`CHANGELOG.md`](CHANGELOG.md) are
generated from commits since the previous `vX.Y.Z` tag and published alongside
releases to both Knotless (`dev.knotless.release`) and
[`release.software`](https://release.software/) (`site.standard.document`).

**Keep commit subjects and changelog entries very terse:** one short line
(under 72 characters) stating the user-visible change only. No multi-sentence
prose, no filler, and no implementation play-by-play.

### Release Flow

1. Pushing to `next` on Knotless automatically opens/updates a `chore: release vX.Y.Z`
   Knotless PR bumping versions and `CHANGELOG.md`.
2. Merging that PR into `next` builds and stages all **unsigned** artifacts to
   the CI ATProto repository on `streamplace.com` (zero signing keys in CI).
3. On Jumbotron, run a single local command (`make jumbotron-release VERSION=vX.Y.Z`)
   to download, verify, sign, tag, and publish everywhere.
