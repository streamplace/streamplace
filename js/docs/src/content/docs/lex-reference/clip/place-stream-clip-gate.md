---
title: place.stream.clip.gate
description: Reference for the place.stream.clip.gate lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `record`

Record defining a single gated clip of this streamer's content.

**Record Key:** `tid`

**Record Properties:**

| Name         | Type     | Req'd | Description                                | Constraints        |
| ------------ | -------- | ----- | ------------------------------------------ | ------------------ |
| `hiddenClip` | `string` | ✅    | URI of the hidden clip record.             | Format: `at-uri`   |
| `createdAt`  | `string` | ❌    | Timestamp when this clip gate was created. | Format: `datetime` |

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.clip.gate",
  "defs": {
    "main": {
      "type": "record",
      "key": "tid",
      "description": "Record defining a single gated clip of this streamer's content.",
      "record": {
        "type": "object",
        "required": ["hiddenClip"],
        "properties": {
          "hiddenClip": {
            "type": "string",
            "format": "at-uri",
            "description": "URI of the hidden clip record."
          },
          "createdAt": {
            "type": "string",
            "format": "datetime",
            "description": "Timestamp when this clip gate was created."
          }
        }
      }
    }
  }
}
```
