---
title: place.stream.playback.getVideoStoryboardSheet
description: Reference for the place.stream.playback.getVideoStoryboardSheet lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `query`

Fetch one JPEG sprite sheet of a content blob's storyboard, as listed by getVideoStoryboard. Content-addressed by the blob's CID, so it is cacheable forever.

**Parameters:**

| Name    | Type      | Req'd | Description                                    | Constraints |
| ------- | --------- | ----- | ---------------------------------------------- | ----------- |
| `cid`   | `string`  | ✅    | BLAKE-3 BDASL CID of the video's content blob. |             |
| `sheet` | `integer` | ✅    | Zero-based sheet index.                        | Min: 0      |

**Output:**

- **Encoding:** `image/jpeg`
- **Schema:**

_Schema not defined._
**Possible Errors:**

- `StoryboardNotFound`: This node has no such sheet.

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.playback.getVideoStoryboardSheet",
  "defs": {
    "main": {
      "type": "query",
      "description": "Fetch one JPEG sprite sheet of a content blob's storyboard, as listed by getVideoStoryboard. Content-addressed by the blob's CID, so it is cacheable forever.",
      "parameters": {
        "type": "params",
        "required": ["cid", "sheet"],
        "properties": {
          "cid": {
            "type": "string",
            "description": "BLAKE-3 BDASL CID of the video's content blob."
          },
          "sheet": {
            "type": "integer",
            "minimum": 0,
            "description": "Zero-based sheet index."
          }
        }
      },
      "output": {
        "encoding": "image/jpeg"
      },
      "errors": [
        {
          "name": "StoryboardNotFound",
          "description": "This node has no such sheet."
        }
      ]
    }
  }
}
```
