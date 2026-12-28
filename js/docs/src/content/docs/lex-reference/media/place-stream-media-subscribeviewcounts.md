---
title: place.stream.media.subscribeViewCounts
description: Reference for the place.stream.media.subscribeViewCounts lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `subscription`

Follow a video's view counts as they change. Sends a #viewCounts on connect, then another each time the node indexes a new place.stream.media.viewCount record for the video. Messages are JSON text frames.

**Parameters:**

| Name  | Type     | Req'd | Description                              | Constraints      |
| ----- | -------- | ----- | ---------------------------------------- | ---------------- |
| `uri` | `string` | ✅    | AT-URI of the place.stream.video record. | Format: `at-uri` |

**Message:**

- **Schema:**

**Schema Type:** Union of:<br/>&nbsp;&nbsp;[`#viewCounts`](#viewcounts)

**Possible Errors:**

- `VideoNotFound`: No record indexed at the supplied AT-URI.

---

<a name="viewcounts"></a>

### `viewCounts`

**Type:** `object`

A video's current view counts: the whole totals, not a change to them.

**Properties:**

| Name         | Type                                                                                                          | Req'd | Description | Constraints      |
| ------------ | ------------------------------------------------------------------------------------------------------------- | ----- | ----------- | ---------------- |
| `uri`        | `string`                                                                                                      | ✅    |             | Format: `at-uri` |
| `viewCounts` | [`place.stream.media.getVideo#viewCountSummary`](/lex-reference/place-stream-media-getvideo#viewcountsummary) | ✅    |             |                  |

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.media.subscribeViewCounts",
  "defs": {
    "main": {
      "type": "subscription",
      "description": "Follow a video's view counts as they change. Sends a #viewCounts on connect, then another each time the node indexes a new place.stream.media.viewCount record for the video. Messages are JSON text frames.",
      "parameters": {
        "type": "params",
        "required": ["uri"],
        "properties": {
          "uri": {
            "type": "string",
            "format": "at-uri",
            "description": "AT-URI of the place.stream.video record."
          }
        }
      },
      "message": {
        "schema": {
          "type": "union",
          "refs": ["#viewCounts"]
        }
      },
      "errors": [
        {
          "name": "VideoNotFound",
          "description": "No record indexed at the supplied AT-URI."
        }
      ]
    },
    "viewCounts": {
      "type": "object",
      "description": "A video's current view counts: the whole totals, not a change to them.",
      "required": ["uri", "viewCounts"],
      "properties": {
        "uri": {
          "type": "string",
          "format": "at-uri"
        },
        "viewCounts": {
          "type": "ref",
          "ref": "place.stream.media.getVideo#viewCountSummary"
        }
      }
    }
  }
}
```
