---
title: place.stream.caption.importCaptions
description: Reference for the place.stream.caption.importCaptions lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `procedure`

Import a WebVTT or SRT caption file for one of the caller's videos as a TAML transcript (ing.dasl.taml.transcript and ing.dasl.taml.chunk records) in the caller's repo. When the caller already has a transcript of the video in that language, the import is a new version of it (derivedFrom).

**Parameters:** _(None defined)_

**Input:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name       | Type     | Req'd | Description | Constraints                |
| ---------- | -------- | ----- | ----------- | -------------------------- |
| `video`    | `string` | ✅    |             | Format: `at-uri`           |
| `language` | `string` | ✅    |             | Format: `language`         |
| `format`   | `string` | ✅    |             | Known Values: `vtt`, `srt` |
| `body`     | `string` | ✅    |             | Max Length: 5000000        |

**Output:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name         | Type                                                                                                                                   | Req'd | Description                                            | Constraints |
| ------------ | -------------------------------------------------------------------------------------------------------------------------------------- | ----- | ------------------------------------------------------ | ----------- |
| `transcript` | [`com.atproto.repo.strongRef`](https://github.com/bluesky-social/atproto/tree/main/lexicons/com/atproto/repo/strongref.json#undefined) | ✅    | The new transcript version.                            |             |
| `uris`       | Array of `string`                                                                                                                      | ✅    | Every record written: the chunks, then the transcript. |             |

**Possible Errors:**

- `NotFound`
- `Forbidden`
- `InvalidCaptions`

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.caption.importCaptions",
  "defs": {
    "main": {
      "type": "procedure",
      "description": "Import a WebVTT or SRT caption file for one of the caller's videos as a TAML transcript (ing.dasl.taml.transcript and ing.dasl.taml.chunk records) in the caller's repo. When the caller already has a transcript of the video in that language, the import is a new version of it (derivedFrom).",
      "input": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["video", "language", "format", "body"],
          "properties": {
            "video": {
              "type": "string",
              "format": "at-uri"
            },
            "language": {
              "type": "string",
              "format": "language"
            },
            "format": {
              "type": "string",
              "knownValues": ["vtt", "srt"]
            },
            "body": {
              "type": "string",
              "maxLength": 5000000
            }
          }
        }
      },
      "output": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["transcript", "uris"],
          "properties": {
            "transcript": {
              "type": "ref",
              "ref": "com.atproto.repo.strongRef",
              "description": "The new transcript version."
            },
            "uris": {
              "type": "array",
              "items": {
                "type": "string",
                "format": "at-uri"
              },
              "description": "Every record written: the chunks, then the transcript."
            }
          }
        }
      },
      "errors": [
        {
          "name": "NotFound"
        },
        {
          "name": "Forbidden"
        },
        {
          "name": "InvalidCaptions"
        }
      ]
    }
  }
}
```
