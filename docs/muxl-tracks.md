# VOD tracks

Each track of a VOD is stored and published by itself: one blob of that track's
canonical [MUXL](https://dasl.ing/muxl.html) segments, and one
`ing.dasl.muxl.track` record describing it. A `place.stream.video` lists the
records in its `source`.

The lexicon (`lexicons/ing/dasl/muxl/track.json`) is a provisional copy: DASL
hasn't published it, and `_lexicon.muxl.dasl.ing` doesn't exist yet.

## The record

- **`content`** names the bytes: the BDASL (BLAKE3) CID and size of exactly what
  `getVideoBlob` serves, S2PA signatures included and with no MP4 header. The
  CID is the track's identity, so anything about a track refers to it by that
  CID. atproto blobs only allow SHA-256, so `content` is an open union with room
  for one later.
- **`media`** summarizes the segments' MUXL catalog, in its vocabulary.
- **`derivedFrom`** lists what the track was made from. It promises a shared
  timeline: a presentation time names the same moment in both tracks.
- **`role`** says what a track is for when it isn't the main version of its
  media (`dub`, `caption`, ...). With `derivedFrom` and no `role`, it is another
  encoding of its source.

Whether a video offers someone else's derived track is up to the app, so nothing
in the record says so. Nothing in Streamplace looks for them yet.

Every union is open, and nodes index a record under its own bytes and CID, so a
newer writer's additions survive.

## Storage and playback

A track is stored at `blobs/<cid>.mp4` with a sidecar at `blobs/<cid>.json` and
an init segment. Playback resolves a video to its tracks' blobs and merges their
sidecars (`vod.MergeMetafiles`).

Tracks of one recording keep the track IDs they were recorded with. Rebuilding
one MP4 from them needs the IDs to differ.

A caption track alone in its blob has no video to time itself against. The node
that finalized a recording places captions by the video; a node that got the
VOD through `/vod-transfer` counts from the caption track's own start, so
captions that began partway through a stream appear too early there.

## Older videos

`place.stream.media.track` records name one blob shared by all of a video's
tracks. They stay as they are and still play. Two cases still write them:

- An upload processed before the upgrade and published after it.
- A session that signed in before `ing.dasl.muxl.track` was in the OAuth scope.
  Its records name a blob per track, and the user gets new records after signing
  in again.

A node from before the upgrade skips `ing.dasl.muxl.track` records and can't play
videos that use them. Upgrade nodes that serve other nodes' videos first.
