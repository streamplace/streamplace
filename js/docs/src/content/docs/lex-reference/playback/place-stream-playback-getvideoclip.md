---
title: place.stream.playback.getVideoClip
description: Reference for the place.stream.playback.getVideoClip lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `query`

Export a time range of a place.stream.video record (VOD or clip) as a standalone faststart MP4, cut on MUXL segment boundaries with C2PA signatures preserved. Bounds are in the referenced video's playback timeline (0 == clip start when `uri` is itself a `sourceClip`). Requires a signed-in caller.

**Parameters:**

| Name    | Type      | Req'd | Description                                                                                                               | Constraints      |
| ------- | --------- | ----- | ------------------------------------------------------------------------------------------------------------------------- | ---------------- |
| `uri`   | `string`  | ✅    | AT-URI of the place.stream.video record to export.                                                                        | Format: `at-uri` |
| `start` | `integer` | ❌    | Start offset in milliseconds within the video's timeline. Defaults to 0.                                                  | Min: 0           |
| `end`   | `integer` | ❌    | End offset in milliseconds within the video's timeline. Defaults to the end of the video, at most one hour after `start`. | Min: 1           |

**Output:**

- **Encoding:** `video/mp4`
- **Schema:**

_Schema not defined._
**Possible Errors:**

- `ClipNotFound`: No playable segments overlap the requested range.

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.playback.getVideoClip",
  "defs": {
    "main": {
      "type": "query",
      "description": "Export a time range of a place.stream.video record (VOD or clip) as a standalone faststart MP4, cut on MUXL segment boundaries with C2PA signatures preserved. Bounds are in the referenced video's playback timeline (0 == clip start when `uri` is itself a `sourceClip`). Requires a signed-in caller.",
      "parameters": {
        "type": "params",
        "required": ["uri"],
        "properties": {
          "uri": {
            "type": "string",
            "format": "at-uri",
            "description": "AT-URI of the place.stream.video record to export."
          },
          "start": {
            "type": "integer",
            "minimum": 0,
            "description": "Start offset in milliseconds within the video's timeline. Defaults to 0."
          },
          "end": {
            "type": "integer",
            "minimum": 1,
            "description": "End offset in milliseconds within the video's timeline. Defaults to the end of the video, at most one hour after `start`."
          }
        }
      },
      "output": {
        "encoding": "video/mp4"
      },
      "errors": [
        {
          "name": "ClipNotFound",
          "description": "No playable segments overlap the requested range."
        }
      ]
    }
  }
}
```
