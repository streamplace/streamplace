---
title: place.stream.media.createClip
description: Reference for the place.stream.media.createClip lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `procedure`

Publish a clip as a place.stream.video record in the authenticated user's repository. Accepts either a VOD/clip source (`video` + `startMs` + `endMs`, creating a zero-copy `sourceClip` record and flattening clips of clips to the root `sourceTracks` video) or a livestream source (`streamer` + `start` + `end`, whose segments in range, S2PA signatures intact, become ing.dasl.muxl.track records in the streamer's repository covering just the clip, with ing.dasl.taml.transcript records of its captions; with DVR on, the clip instead refers to the stream's own track records).

**Parameters:** _(None defined)_

**Input:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name          | Type      | Req'd | Description                                                                                                     | Constraints                               |
| ------------- | --------- | ----- | --------------------------------------------------------------------------------------------------------------- | ----------------------------------------- |
| `video`       | `string`  | ❌    | AT-URI of a place.stream.video record (VOD or existing clip) to clip from.                                      | Format: `at-uri`                          |
| `startMs`     | `integer` | ❌    | Clip start offset in milliseconds within `video`'s timeline.                                                    | Min: 0                                    |
| `endMs`       | `integer` | ❌    | Clip end offset in milliseconds within `video`'s timeline. Must be greater than `startMs`, by at most one hour. | Min: 1                                    |
| `streamer`    | `string`  | ❌    | The livestreamer (DID or handle) when clipping a live stream.                                                   |                                           |
| `start`       | `string`  | ❌    | Wall-clock start time when clipping a live stream.                                                              | Format: `datetime`                        |
| `end`         | `string`  | ❌    | Wall-clock end time when clipping a live stream. Must be after `start`, at most one hour later.                 | Format: `datetime`                        |
| `title`       | `string`  | ❌    | Title for the published clip. Defaults to the source stream or video title when omitted.                        | Max Length: 1400<br/>Max Graphemes: 140   |
| `description` | `string`  | ❌    | Optional description for the published clip.                                                                    | Max Length: 10000<br/>Max Graphemes: 1000 |

**Output:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name  | Type     | Req'd | Description                                           | Constraints      |
| ----- | -------- | ----- | ----------------------------------------------------- | ---------------- |
| `uri` | `string` | ✅    | AT-URI of the created place.stream.video clip record. | Format: `at-uri` |
| `cid` | `string` | ✅    | CID of the created place.stream.video clip record.    | Format: `cid`    |

**Possible Errors:**

- `ClipNotFound`: The source video or livestream segments in the requested range were not found on this node.
- `ClipUnavailable`: Part of the requested live range is still being recorded on another node.

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.media.createClip",
  "defs": {
    "main": {
      "type": "procedure",
      "description": "Publish a clip as a place.stream.video record in the authenticated user's repository. Accepts either a VOD/clip source (`video` + `startMs` + `endMs`, creating a zero-copy `sourceClip` record and flattening clips of clips to the root `sourceTracks` video) or a livestream source (`streamer` + `start` + `end`, whose segments in range, S2PA signatures intact, become ing.dasl.muxl.track records in the streamer's repository covering just the clip, with ing.dasl.taml.transcript records of its captions; with DVR on, the clip instead refers to the stream's own track records).",
      "input": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "properties": {
            "video": {
              "type": "string",
              "format": "at-uri",
              "description": "AT-URI of a place.stream.video record (VOD or existing clip) to clip from."
            },
            "startMs": {
              "type": "integer",
              "minimum": 0,
              "description": "Clip start offset in milliseconds within `video`'s timeline."
            },
            "endMs": {
              "type": "integer",
              "minimum": 1,
              "description": "Clip end offset in milliseconds within `video`'s timeline. Must be greater than `startMs`, by at most one hour."
            },
            "streamer": {
              "type": "string",
              "description": "The livestreamer (DID or handle) when clipping a live stream."
            },
            "start": {
              "type": "string",
              "format": "datetime",
              "description": "Wall-clock start time when clipping a live stream."
            },
            "end": {
              "type": "string",
              "format": "datetime",
              "description": "Wall-clock end time when clipping a live stream. Must be after `start`, at most one hour later."
            },
            "title": {
              "type": "string",
              "maxGraphemes": 140,
              "maxLength": 1400,
              "description": "Title for the published clip. Defaults to the source stream or video title when omitted."
            },
            "description": {
              "type": "string",
              "maxGraphemes": 1000,
              "maxLength": 10000,
              "description": "Optional description for the published clip."
            }
          }
        }
      },
      "output": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["uri", "cid"],
          "properties": {
            "uri": {
              "type": "string",
              "format": "at-uri",
              "description": "AT-URI of the created place.stream.video clip record."
            },
            "cid": {
              "type": "string",
              "format": "cid",
              "description": "CID of the created place.stream.video clip record."
            }
          }
        }
      },
      "errors": [
        {
          "name": "ClipNotFound",
          "description": "The source video or livestream segments in the requested range were not found on this node."
        },
        {
          "name": "ClipUnavailable",
          "description": "Part of the requested live range is still being recorded on another node."
        }
      ]
    }
  }
}
```
