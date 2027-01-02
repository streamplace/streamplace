---
title: place.stream.moderation.redactMedia
description: Reference for the place.stream.moderation.redactMedia lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `procedure`

Permanently redact video, audio, or both across a time range of a livestream recording or VOD. Requires 'clip' permission. The redaction reaches everything the node keeps of that time: the live window, recordings, ing.dasl.muxl.track records and the videos and clips that use them, and the words in ing.dasl.taml.transcript records.

**Parameters:** _(None defined)_

**Input:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name       | Type      | Req'd | Description                                                                                                                                                                                        | Constraints                    |
| ---------- | --------- | ----- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------ |
| `streamer` | `string`  | ✅    | The DID of the source streamer.                                                                                                                                                                    | Format: `did`                  |
| `videoUri` | `string`  | ❌    | AT-URI of the root place.stream.video VOD to redact. Omit when redacting a livestream/DVR range by wall-clock timestamps.                                                                          | Format: `at-uri`               |
| `start`    | `string`  | ❌    | Wall-clock start time (RFC3339) when redacting a livestream/DVR range.                                                                                                                             | Format: `datetime`             |
| `end`      | `string`  | ❌    | Wall-clock end time (RFC3339) when redacting a livestream/DVR range.                                                                                                                               | Format: `datetime`             |
| `startMs`  | `integer` | ❌    | Start offset in milliseconds when redacting a VOD.                                                                                                                                                 |                                |
| `endMs`    | `integer` | ❌    | End offset in milliseconds when redacting a VOD.                                                                                                                                                   |                                |
| `mode`     | `string`  | ✅    | Which media tracks to redact: 'both' excises the segments while preserving downstream timestamps, 'audio' replaces audio tracks with silence, and 'video' replaces video tracks with black frames. | Enum: `both`, `audio`, `video` |

**Output:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name               | Type      | Req'd | Description                                         | Constraints      |
| ------------------ | --------- | ----- | --------------------------------------------------- | ---------------- |
| `redactedSegments` | `integer` | ✅    | Number of segments redacted.                        |                  |
| `videoUri`         | `string`  | ❌    | Updated VOD AT-URI when a VOD record was rewritten. | Format: `at-uri` |
| `blobCid`          | `string`  | ❌    | New content blob CID when a VOD blob was rewritten. |                  |

**Possible Errors:**

- `Unauthorized`: The request lacks valid authentication credentials.
- `Forbidden`: The caller does not have permission to redact media for this streamer.
- `NotFound`: No media segments were found in the specified range.

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.moderation.redactMedia",
  "defs": {
    "main": {
      "type": "procedure",
      "description": "Permanently redact video, audio, or both across a time range of a livestream recording or VOD. Requires 'clip' permission. The redaction reaches everything the node keeps of that time: the live window, recordings, ing.dasl.muxl.track records and the videos and clips that use them, and the words in ing.dasl.taml.transcript records.",
      "input": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["streamer", "mode"],
          "properties": {
            "streamer": {
              "type": "string",
              "format": "did",
              "description": "The DID of the source streamer."
            },
            "videoUri": {
              "type": "string",
              "format": "at-uri",
              "description": "AT-URI of the root place.stream.video VOD to redact. Omit when redacting a livestream/DVR range by wall-clock timestamps."
            },
            "start": {
              "type": "string",
              "format": "datetime",
              "description": "Wall-clock start time (RFC3339) when redacting a livestream/DVR range."
            },
            "end": {
              "type": "string",
              "format": "datetime",
              "description": "Wall-clock end time (RFC3339) when redacting a livestream/DVR range."
            },
            "startMs": {
              "type": "integer",
              "description": "Start offset in milliseconds when redacting a VOD."
            },
            "endMs": {
              "type": "integer",
              "description": "End offset in milliseconds when redacting a VOD."
            },
            "mode": {
              "type": "string",
              "enum": ["both", "audio", "video"],
              "description": "Which media tracks to redact: 'both' excises the segments while preserving downstream timestamps, 'audio' replaces audio tracks with silence, and 'video' replaces video tracks with black frames."
            }
          }
        }
      },
      "output": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["redactedSegments"],
          "properties": {
            "redactedSegments": {
              "type": "integer",
              "description": "Number of segments redacted."
            },
            "videoUri": {
              "type": "string",
              "format": "at-uri",
              "description": "Updated VOD AT-URI when a VOD record was rewritten."
            },
            "blobCid": {
              "type": "string",
              "description": "New content blob CID when a VOD blob was rewritten."
            }
          }
        }
      },
      "errors": [
        {
          "name": "Unauthorized",
          "description": "The request lacks valid authentication credentials."
        },
        {
          "name": "Forbidden",
          "description": "The caller does not have permission to redact media for this streamer."
        },
        {
          "name": "NotFound",
          "description": "No media segments were found in the specified range."
        }
      ]
    }
  }
}
```
