# TAML in Streamplace

Streamplace writes caption transcripts as
[TAML 0.20](https://gist.github.com/maboa/d6f7fa98e9457ad99dc4c9d402458e99)
(draft release candidate, 18 December 2026): `ing.dasl.taml.transcript` and
`ing.dasl.taml.chunk` records. This page records how the implementation maps
onto the spec, and where it doesn't yet.

Code: lexicons in `lexicons/ing/dasl/taml/` (generated into `pkg/ingdasl`),
token encoding in `pkg/captions/transcript`, records in
`pkg/captions/records` (writer, importer, provider), indexing in
`pkg/model/taml.go`.

## What is implemented

- **Tokens and timings (§2).** Writers NFC-normalize text, separate tokens
  with exactly one U+0020, collapse tabs, line breaks and repeated spaces, and
  keep non-breaking (and ideographic) spaces inside tokens. Durations are at
  least 1 ms and silences never repeat. Imported captions whose layout needs
  other whitespace (a cue's line break) use `tokenLengths`, with the
  whitespace belonging to the token before it. The reader follows the §9
  recovery table for timings and `tokenLengths`.
- **Chunks (§3).** `transcript` is the address of the version the chunk was
  first written for; rkeys are `<version tid>-<n>`.
- **Transcripts (§4).** `media` is `#hostedMedia`; `provenance` carries
  `method` (`automatic` for speech recognition, `manual` for human captions),
  `engine` (the model), `alignment: estimated`, `timingGranularity: sentence`
  for cue-derived timings, `producer` (Streamplace and the node DID), and `live`.
- **Live streams.** A session writes each track's final words as a chunk every
  minute. Every ten minutes and when the session ends it writes a new version
  listing every chunk so far, `derivedFrom` the previous one. A new livestream
  record (a chapter) starts a new transcript. `media.record` is the
  livestream; `originMs` is the wall-clock start of the session's first
  segment in Unix milliseconds.
- **Live audio pin (§5).** A `#trackPin` over the session's audio: for every
  segment, the BDASL CID of the lowest-numbered sound track's MUXL canonical
  segment, without the per-segment C2PA `uuid` box (not part of MUXL's
  canonical form), listed as DRISL CID links.
- **VOD imports.** An uploaded VTT/SRT file is one `applyWrites` commit: its
  chunks, then a transcript `derivedFrom` the owner's current transcript of
  the video in that language. Earlier versions are kept. The audio is pinned
  with a `#hostPin` whose `id` is the content CID of the video's audio
  `ing.dasl.muxl.track`, named in `audio.record`. An older video's audio shares
  its blob with other tracks, so its `place.stream.media.track` record's CID is
  used instead.
- **Reading (§7, §9).** For a video, the owner's and this node's transcripts
  are shown. Versions named in another's `derivedFrom` are not current; of the
  rest, the latest by record key is. Chunks are fetched by the listed URIs; a
  CID mismatch is used anyway, a missing chunk is a gap, and unlisted chunks
  are ignored.
- **OAuth.** Streamplace asks for `repo:ing.dasl.taml.transcript` and
  `repo:ing.dasl.taml.chunk`.

## Gaps and choices

| Spec                                                                                           | Now                                                                                                                     | Why                                                                                                                                  |
| ---------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------ |
| Lexicons published by DASL under `ing.dasl.taml.*`                                             | Provisional copies transcribed from the spec text                                                                       | No lexicon JSON is published; reconcile when it is                                                                                   |
| `ing.dasl.taml.authWrite` permission set (§1)                                                  | Not defined or requested; raw repo scopes instead                                                                       | An `include:` nobody can resolve would break sign-in. Sessions from before this change lack the scopes until the user signs in again |
| Facets and `speakers` (§2, §4)                                                                 | Never written; readers ignore facets                                                                                    | No diarization or paragraphing yet                                                                                                   |
| Chunk length ~10 min, ending at a paragraph break or long pause (§3)                           | ~1 min live, ending at flush time; imports chunk at about 5 min, at a sentence end or long silence                      | Live chunks are written as speech arrives                                                                                            |
| `timingResolutionMs`, gaps below it removed (§2, §4)                                           | Not set; every gap is kept                                                                                              | The resolution isn't reported by the engines                                                                                         |
| `provenance.method` for captions that come with the media (CEA-608/708, pushed) or from a file | Unset (§11 lists this as open); the reader infers them from the media type                                              | No defined value                                                                                                                     |
| Published-track-CID pin kind (§5, §11)                                                         | VOD: `#hostPin` with the CID of the audio track's own blob                                                              | Kind undefined; see [muxl-tracks.md](muxl-tracks.md)                                                                                 |
| Live `audio.record`                                                                            | Unset                                                                                                                   | No audio track record exists until the VOD is finalized                                                                              |
| Live trackPin scope                                                                            | Covers one writer session's segments                                                                                    | A livestream record can span several ingest sessions                                                                                 |
| Readers check pins (§5, §9)                                                                    | Not checked                                                                                                             | Needs the audio segments at read time                                                                                                |
| One current version per recording and language (§7)                                            | One per author, language, kind and source; a livestream's sessions are separate chains, and the latest of each is shown | Keeps auto, ingest and imported captions as separate tracks; a livestream record can span sessions                                   |
| Translations, `translatedFrom` (§6)                                                            | Never written; read as the `subtitles` kind                                                                             | No translation pipeline                                                                                                              |
| Adopting another account's correction, `corrector` (§6)                                        | Not implemented                                                                                                         | No contribution flow                                                                                                                 |
| Single-file form, `ing.dasl.taml.file` (§8)                                                    | Not implemented                                                                                                         | No export or import of the file form                                                                                                 |
| Chunks don't overlap in time (§9)                                                              | Not enforced across flushes                                                                                             | A late cue could start before the previous chunk ends                                                                                |
| Old versions                                                                                   | Never deleted                                                                                                           | Long streams accumulate versions that each list every chunk so far                                                                   |

## Answers to the spec's open questions (§11)

- **Signatures and the track pin.** Streamplace's stored segments put a C2PA
  `uuid` box in front of each track's MUXL canonical segment. MUXL's canonical
  form excludes it, so the pin hashes the segment without it. MUXL's own
  `unwrap` and `muxl cid --segments` keep the box. A third party computing a
  pin with those tools gets other CIDs.
- **Live captions.** Chunks written since the last version aren't listed
  until the next one, at most ten minutes later. A node that crashes leaves
  them unlisted.
- **Imported captions.** Imports are ordinary transcripts with no `method`.
  Their timings are only as fine as a cue (`timingGranularity: sentence`).
