---
title: place.stream.playback.getLiveSegment
description: Reference for the place.stream.playback.getLiveSegment lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `query`

Fetch a single live HLS segment, or a track's init segment, from the in-memory live window. `seg` is `init` for the EXT-X-MAP init segment, otherwise the segment's media-sequence number; a cosmetic `.m4s` suffix is accepted (and ignored) so ffmpeg-based HLS players will fetch it. HTTP Range is honored. Segments are the verbatim signed canonical .m4s, so provenance travels with playback. With `captions`, `seg` is a subtitle segment's media-sequence number (the same numbering as the video's, with a cosmetic `.vtt` suffix) and the response is a text/vtt document.

**Parameters:**

| Name       | Type     | Req'd | Description                                                                                                                                      | Constraints |
| ---------- | -------- | ----- | ------------------------------------------------------------------------------------------------------------------------------------------------ | ----------- |
| `streamer` | `string` | ✅    | The streamer: a DID or a Bluesky handle (resolved to its DID).                                                                                   |             |
| `track`    | `string` | ❌    | Track ID (stringified u32 matching the MUXL container). Required unless `captions` is set.                                                       |             |
| `captions` | `string` | ❌    | Caption track id from place.stream.caption.listTracks, for a WebVTT subtitle segment instead of a media segment.                                 |             |
| `seg`      | `string` | ✅    | `init` for the track's init segment, or the segment's media-sequence number. A trailing `.m4s` (`.vtt` with `captions`) is accepted and ignored. |             |
| `sid`      | `string` | ❌    | The playback session from the media playlist that referenced this segment; required on this route, and it gates pre-live segments.               |             |

**Output:**

- **Encoding:** `*/*`
- **Schema:**

_Schema not defined._
**Possible Errors:**

- `StreamNotLive`: No live window for this streamer on this node.
- `SegmentNotFound`: The requested segment has slid out of the window, or never existed.
- `PlaybackStartedElsewhere`: A newer owner session has taken over this pre-live stream.

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.playback.getLiveSegment",
  "defs": {
    "main": {
      "type": "query",
      "description": "Fetch a single live HLS segment, or a track's init segment, from the in-memory live window. `seg` is `init` for the EXT-X-MAP init segment, otherwise the segment's media-sequence number; a cosmetic `.m4s` suffix is accepted (and ignored) so ffmpeg-based HLS players will fetch it. HTTP Range is honored. Segments are the verbatim signed canonical .m4s, so provenance travels with playback. With `captions`, `seg` is a subtitle segment's media-sequence number (the same numbering as the video's, with a cosmetic `.vtt` suffix) and the response is a text/vtt document.",
      "parameters": {
        "type": "params",
        "required": ["streamer", "seg"],
        "properties": {
          "streamer": {
            "type": "string",
            "description": "The streamer: a DID or a Bluesky handle (resolved to its DID)."
          },
          "track": {
            "type": "string",
            "description": "Track ID (stringified u32 matching the MUXL container). Required unless `captions` is set."
          },
          "captions": {
            "type": "string",
            "description": "Caption track id from place.stream.caption.listTracks, for a WebVTT subtitle segment instead of a media segment."
          },
          "seg": {
            "type": "string",
            "description": "`init` for the track's init segment, or the segment's media-sequence number. A trailing `.m4s` (`.vtt` with `captions`) is accepted and ignored."
          },
          "sid": {
            "type": "string",
            "description": "The playback session from the media playlist that referenced this segment; required on this route, and it gates pre-live segments."
          }
        }
      },
      "output": {
        "encoding": "*/*"
      },
      "errors": [
        {
          "name": "StreamNotLive",
          "description": "No live window for this streamer on this node."
        },
        {
          "name": "SegmentNotFound",
          "description": "The requested segment has slid out of the window, or never existed."
        },
        {
          "name": "PlaybackStartedElsewhere",
          "description": "A newer owner session has taken over this pre-live stream."
        }
      ]
    }
  }
}
```
