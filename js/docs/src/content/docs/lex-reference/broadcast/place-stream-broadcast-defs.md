---
title: place.stream.broadcast.defs
description: Reference for the place.stream.broadcast.defs lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="broadcastoriginview"></a>

### `broadcastOriginView`

**Type:** `object`

**Properties:**

| Name     | Type                                                                                                                                             | Req'd | Description | Constraints      |
| -------- | ------------------------------------------------------------------------------------------------------------------------------------------------ | ----- | ----------- | ---------------- |
| `uri`    | `string`                                                                                                                                         | ✅    |             | Format: `at-uri` |
| `cid`    | `string`                                                                                                                                         | ✅    |             | Format: `cid`    |
| `author` | [`app.bsky.actor.defs#profileViewBasic`](https://github.com/bluesky-social/atproto/tree/main/lexicons/app/bsky/actor/defs.json#profileViewBasic) | ✅    |             |                  |
| `record` | `unknown`                                                                                                                                        | ✅    |             |                  |

---

<a name="syndicationstate"></a>

### `syndicationState`

**Type:** `object`

Whether this node indexes an account, and whether an admin has syndicated it.

**Properties:**

| Name         | Type      | Req'd | Description                                                                                          | Constraints      |
| ------------ | --------- | ----- | ---------------------------------------------------------------------------------------------------- | ---------------- |
| `did`        | `string`  | ✅    |                                                                                                      | Format: `did`    |
| `handle`     | `string`  | ❌    |                                                                                                      | Format: `handle` |
| `syncing`    | `boolean` | ✅    | True when this node backfills the account's repo rather than only indexing its live firehose events. |                  |
| `syndicated` | `boolean` | ✅    | True when an admin has syndicated the account on this node.                                          |                  |

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.broadcast.defs",
  "defs": {
    "broadcastOriginView": {
      "type": "object",
      "required": ["uri", "cid", "author", "record"],
      "properties": {
        "uri": {
          "type": "string",
          "format": "at-uri"
        },
        "cid": {
          "type": "string",
          "format": "cid"
        },
        "author": {
          "type": "ref",
          "ref": "app.bsky.actor.defs#profileViewBasic"
        },
        "record": {
          "type": "unknown"
        }
      }
    },
    "syndicationState": {
      "type": "object",
      "description": "Whether this node indexes an account, and whether an admin has syndicated it.",
      "required": ["did", "syncing", "syndicated"],
      "properties": {
        "did": {
          "type": "string",
          "format": "did"
        },
        "handle": {
          "type": "string",
          "format": "handle"
        },
        "syncing": {
          "type": "boolean",
          "description": "True when this node backfills the account's repo rather than only indexing its live firehose events."
        },
        "syndicated": {
          "type": "boolean",
          "description": "True when an admin has syndicated the account on this node."
        }
      }
    }
  }
}
```
