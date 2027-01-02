# TAML in Streamplace

Streamplace writes caption transcripts as
[TAML 0.21](https://gist.github.com/maboa/fd7f9dcd6f70f53eefb5b86ab2f62ea8)
(draft release candidate, 22 December 2026): `ing.dasl.taml.transcript` and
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
- **Live streams.** While a stream is live its transcript is one record,
  updated in place every 30 seconds. New words go into the last chunk, which is
  rewritten as it grows and is followed by another after about 5 minutes. A new
  livestream record (a chapter) starts a new transcript. `media.record` is the
  livestream; `originMs` is the wall-clock start of the session's first
  segment in Unix milliseconds. The streamer's repo only gets one when the
  stream's tracks have records too (see "Livestreams" in
  [muxl-tracks.md](muxl-tracks.md#livestreams)). Without them, a VOD made of the stream has the
  captions in its recording's caption track, and no transcript.
- **Clips.** A clip with tracks of its own has a transcript of its own, with the
  words spoken in it. A clip that refers to the stream's own tracks shows the
  caption track among them; captions a node added by itself don't show on it.
- **Redaction.** Cutting audio removes the words spoken in the range from every
  transcript of it, in place. Keeping the old version, as §6 asks of
  corrections, would keep what was taken out.
- **Audio (§5).** `media.audio` is a `com.atproto.repo.strongRef` to the audio
  track's record: an `ing.dasl.muxl.track` (see [muxl-tracks.md](muxl-tracks.md)),
  or a `place.stream.media.track` for older videos. It names the track's bytes by CID, so its own CID
  changes when the audio does, and TAML needs no hash of its own.
- **VOD imports.** An uploaded VTT/SRT file is one `applyWrites` commit: its
  chunks, then a transcript `derivedFrom` the owner's current transcript of
  the video in that language. Earlier versions are kept.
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
| Chunk length ~10 min, ending at a paragraph break or long pause (§3)                           | About 5 min, at a sentence end or long silence                                                                          |                                                                                                                                      |
| `timingResolutionMs`, gaps below it removed (§2, §4)                                           | Not set; every gap is kept                                                                                              | The resolution isn't reported by the engines                                                                                         |
| `provenance.method` for captions that come with the media (CEA-608/708, pushed) or from a file | Unset (§11 lists this as open); the reader infers them from the media type                                              | No defined value                                                                                                                     |
| `audio` holds a pin: `#muxlTrackPin`, `#trackPin`, `#filePin` or `#hostPin` (§5)               | A plain strongRef to the track record; no pins                                                                          | Agreed with the spec's author after 0.21; the strongRef already changes with the audio                                               |
| `audio` is required (§5)                                                                       | Optional                                                                                                                | Some audio has no record to name                                                                                                     |
| A published version is never changed (§6)                                                      | A live transcript is rewritten in place until the stream ends                                                           | A version every 30 seconds would leave thousands of records behind                                                                   |
| Readers compare the audio with the recording's tracks (§9)                                     | Not checked                                                                                                             |                                                                                                                                      |
| One current version per recording and language (§7)                                            | One per author, language, kind and source; a livestream's sessions are separate chains, and the latest of each is shown | Keeps auto, ingest and imported captions as separate tracks; a livestream record can span sessions                                   |
| Translations, `translatedFrom` (§6)                                                            | Never written; read as the `subtitles` kind                                                                             | No translation pipeline                                                                                                              |
| Adopting another account's correction, `corrector` (§6)                                        | Not implemented                                                                                                         | No contribution flow                                                                                                                 |
| Single-file form, `ing.dasl.taml.file` (§8)                                                    | Not implemented                                                                                                         | No export or import of the file form                                                                                                 |
| Chunks don't overlap in time (§9)                                                              | Not enforced across flushes                                                                                             | A late cue could start before the previous chunk ends                                                                                |

## Answers to the spec's open questions (§11)

- **Pins.** Not used; see the table above.
- **Live captions.** Every chunk is listed as soon as it is written, because the
  transcript is rewritten along with it.
- **Imported captions.** Imports are ordinary transcripts with no `method`.
  Their timings are only as fine as a cue (`timingGranularity: sentence`).
