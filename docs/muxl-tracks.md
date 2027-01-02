# Recorded tracks

Each track of a VOD, a clip or a livestream's DVR is stored and published by itself: one blob of that track's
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

## Livestreams

Two settings of the streamer's `distributionPolicy` decide which records a
livestream gets, besides the VOD made of it when it ends:

|                  | DVR on                                                                                                                        | DVR off                                                                                                |
| ---------------- | ----------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ |
| **Clipping on**  | One track record per track of the stream, and its transcript, updated every 30 seconds. A clip refers to a part of the tracks | Nothing while streaming. A clip gets track records and a transcript of its own, covering only the clip |
| **Clipping off** | The same records, but this node doesn't play or list anyone else's `place.stream.video` made of them                          | Nothing. Anything the node keeps is ephemeral                                                          |

All of these records are in the streamer's repo; a clip's `place.stream.video`
is in the clipper's. A finite `dvrWindowSeconds` also means no records, because
published footage couldn't expire.

- **Recording.** The segments go to one storage object at a time, cut over every
  30 seconds. Each completed object makes the tracks longer
  (`vod.LiveTracks`), and their records are rewritten in place under the same
  record keys.
- **Reading.** The bytes stay interleaved in the recording's objects until the
  stream ends. `vod.WithRecordedTracks` lets the blob store open every version
  of a growing track by its CID, so playback needn't know the difference.
- **Ending.** Two minutes after the last segment each track is written to a blob
  of its own, whose CID its record already has. An hour later the objects that
  were only kept for DVR go away, and with them the older versions. A VOD made
  of the stream reuses the records.
- **Clips.** `#sourceTracksClip` names the tracks, a start and an end. The CIDs
  in it are of the version the clip was made from; a newer version of the same
  record only adds to the end, or takes out what was redacted.

## Redaction

`place.stream.moderation.redactMedia` cuts a time range out of a stream or a
video: its audio, its picture, or both.

- Only the streamer's own media is touched: what is signed for their account, or
  was recorded or uploaded here by them. A record that names a blob proves
  nothing, since anyone can write one.
- The recording's objects are rewritten without the range, and the tracks made
  of them are published again under the same record keys. What follows the cut
  keeps its place on the timeline that clips refer to (`startTicks`), though it
  plays sooner. Silence and black frames can need an init segment of their own
  (`initCid` on a segment). A track with nothing left loses its record.
- Clips refer to the records, so they lose the range too. A clip with nothing
  left isn't found.
- Cutting audio takes the words spoken in the range out of the transcripts of
  the stream, the video and the clips' own tracks, and drops caption tracks'
  cues. A video's transcripts count what plays, so words after a cut move up.
- Replaced blobs are deleted from storage. Copies in a CDN, in browsers and on
  other nodes are out of reach, and so are clip thumbnails in other people's
  repos.

## Older videos

`place.stream.media.track` records name one blob shared by all of a video's
tracks. They stay as they are and still play. Two cases still write them:

- An upload processed before the upgrade and published after it.
- A session that signed in before `ing.dasl.muxl.track` was in the OAuth scope.
  Its records name a blob per track, and the user gets new records after signing
  in again.

A node from before the upgrade skips `ing.dasl.muxl.track` records and can't play
videos that use them. Upgrade nodes that serve other nodes' videos first.
