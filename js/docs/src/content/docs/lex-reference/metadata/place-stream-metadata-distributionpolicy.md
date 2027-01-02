---
title: place.stream.metadata.distributionPolicy
description: Reference for the place.stream.metadata.distributionPolicy lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `object`

Distribution and rebroadcast policy.

**Properties:**

| Name                  | Type              | Req'd | Description                                                                                                                                                                                                                                                                                                                                   | Constraints                     |
| --------------------- | ----------------- | ----- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------- |
| `deleteAfter`         | `integer`         | ❌    | Duration in seconds after which segments should be deleted. Each segment will expire N seconds after its creation time. -1 to allow indefinite archival.                                                                                                                                                                                      |                                 |
| `allowedBroadcasters` | Array of `string` | ❌    | List of did:webs of the broadcasters you want to allow to distribute your content. "*" allows anyone. Starting a line with a "!" bans that broadcaster.                                                                                                                                                                                       |                                 |
| `allowGenAiTraining`  | `boolean`         | ❌    | Whether this content may be used as training data for generative AI models. Absent means undeclared; Streamplace treats undeclared as false and stamps an explicit value into every minted segment. Covers generative AI only — non-generative machine learning (e.g. moderation, accessibility, speech models) is not governed by this flag. |                                 |
| `clippingPolicy`      | `string`          | ❌    | Who may create clips from this content: 'everyone' (any signed-in user; default when undeclared), 'mods' (only the creator and moderators holding the 'clip' permission), or 'off' (clipping disabled). Stamped into every minted segment's S2PA manifest.                                                                                    | Enum: `everyone`, `mods`, `off` |
| `dvrEnabled`          | `boolean`         | ❌    | Whether viewers may rewind this livestream (DVR). Streamplace then keeps ing.dasl.muxl.track and ing.dasl.taml.transcript records of the whole stream up to date in the streamer's repository while it is live. Absent means undeclared; Streamplace treats undeclared as false and stamps an explicit value into every minted segment.       |                                 |
| `dvrWindowSeconds`    | `integer`         | ❌    | Maximum DVR rewind window in seconds for livestreams (e.g. 300 for 5 minutes). 0 or -1 sets no limit; nodes may still cap it (Streamplace at 24 hours). With a limit, no records of the stream are published, since they would name content that is about to be deleted.                                                                      |                                 |
| `trustedTranscoders`  | Array of `string` | ❌    | List of DIDs (did:web, did:plc, or did:key) trusted by the creator to produce transcoded renditions of this content. Stamped into every minted segment's S2PA manifest so any holder of a source can verify transcoder trust offline.                                                                                                         |                                 |

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.metadata.distributionPolicy",
  "defs": {
    "main": {
      "type": "object",
      "description": "Distribution and rebroadcast policy.",
      "properties": {
        "deleteAfter": {
          "type": "integer",
          "description": "Duration in seconds after which segments should be deleted. Each segment will expire N seconds after its creation time. -1 to allow indefinite archival."
        },
        "allowedBroadcasters": {
          "type": "array",
          "description": "List of did:webs of the broadcasters you want to allow to distribute your content. \"*\" allows anyone. Starting a line with a \"!\" bans that broadcaster.",
          "items": {
            "type": "string"
          }
        },
        "allowGenAiTraining": {
          "type": "boolean",
          "description": "Whether this content may be used as training data for generative AI models. Absent means undeclared; Streamplace treats undeclared as false and stamps an explicit value into every minted segment. Covers generative AI only — non-generative machine learning (e.g. moderation, accessibility, speech models) is not governed by this flag."
        },
        "clippingPolicy": {
          "type": "string",
          "enum": ["everyone", "mods", "off"],
          "description": "Who may create clips from this content: 'everyone' (any signed-in user; default when undeclared), 'mods' (only the creator and moderators holding the 'clip' permission), or 'off' (clipping disabled). Stamped into every minted segment's S2PA manifest."
        },
        "dvrEnabled": {
          "type": "boolean",
          "description": "Whether viewers may rewind this livestream (DVR). Streamplace then keeps ing.dasl.muxl.track and ing.dasl.taml.transcript records of the whole stream up to date in the streamer's repository while it is live. Absent means undeclared; Streamplace treats undeclared as false and stamps an explicit value into every minted segment."
        },
        "dvrWindowSeconds": {
          "type": "integer",
          "description": "Maximum DVR rewind window in seconds for livestreams (e.g. 300 for 5 minutes). 0 or -1 sets no limit; nodes may still cap it (Streamplace at 24 hours). With a limit, no records of the stream are published, since they would name content that is about to be deleted."
        },
        "trustedTranscoders": {
          "type": "array",
          "description": "List of DIDs (did:web, did:plc, or did:key) trusted by the creator to produce transcoded renditions of this content. Stamped into every minted segment's S2PA manifest so any holder of a source can verify transcoder trust offline.",
          "items": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
