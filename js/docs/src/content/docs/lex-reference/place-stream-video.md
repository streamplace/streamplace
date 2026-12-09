---
title: place.stream.video
description: Reference for the place.stream.video lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `record`

Some audiovisual content.

**Record Key:** `tid`

**Record Properties:**

| Name                | Type                                                                                                                                                                                                                                                                                                                                                    | Req'd | Description                                                                                                                                                                                       | Constraints                                   |
| ------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------- |
| `title`             | `string`                                                                                                                                                                                                                                                                                                                                                | ✅    | Title of the video referenced by this record                                                                                                                                                      | Max Length: 1400<br/>Max Graphemes: 140       |
| `createdAt`         | `string`                                                                                                                                                                                                                                                                                                                                                | ✅    | Timestamp when this video record was created. Populated server-side at publication time by place.stream.media.publishVideo.                                                                       | Format: `datetime`                            |
| `source`            | Union of:<br/>&nbsp;&nbsp;[`place.stream.media.defs#sourceTracks`](/lex-reference/place-stream-media-defs#sourcetracks)<br/>&nbsp;&nbsp;[`place.stream.media.defs#sourceClip`](/lex-reference/place-stream-media-defs#sourceclip)<br/>&nbsp;&nbsp;[`place.stream.media.defs#sourceLivestream`](/lex-reference/place-stream-media-defs#sourcelivestream) | ✅    | What is the source of this video?                                                                                                                                                                 |                                               |
| `description`       | `string`                                                                                                                                                                                                                                                                                                                                                | ❌    | Description of this video                                                                                                                                                                         | Max Length: 50000<br/>Max Graphemes: 5000     |
| `durationMs`        | `integer`                                                                                                                                                                                                                                                                                                                                               | ✅    | Duration of the video in milliseconds                                                                                                                                                             |                                               |
| `descriptionFacets` | Array of [`place.stream.richtext.videoFacet`](/lex-reference/place-stream-richtext-videofacet)                                                                                                                                                                                                                                                          | ❌    | Annotations of text (mentions, URLs, etc)                                                                                                                                                         |                                               |
| `thumb`             | `blob`                                                                                                                                                                                                                                                                                                                                                  | ❌    | Thumbnail image for the video.                                                                                                                                                                    | Accept: `image/*`<br/>Max Size: 1000000 bytes |
| `connections`       | Array of Union of:<br/>&nbsp;&nbsp;[`#connection`](#connection)                                                                                                                                                                                                                                                                                         | ❌    | Free-form list of atproto records related in some way to this video                                                                                                                               |                                               |
| `contentWarnings`   | [`place.stream.metadata.contentWarnings`](/lex-reference/place-stream-metadata-contentwarnings)                                                                                                                                                                                                                                                         | ❌    | content warning data for this VOD                                                                                                                                                                 |                                               |
| `contentRights`     | [`place.stream.metadata.contentRights`](/lex-reference/place-stream-metadata-contentrights)                                                                                                                                                                                                                                                             | ❌    | copyright and licensing information for this VOD                                                                                                                                                  |                                               |
| `activity`          | Union of:<br/>&nbsp;&nbsp;[`place.stream.defs#activityGame`](/lex-reference/place-stream-defs#activitygame)<br/>&nbsp;&nbsp;[`place.stream.defs#activityLabel`](/lex-reference/place-stream-defs#activitylabel)                                                                                                                                         | ❌    | The game or activity in the video.                                                                                                                                                                |                                               |
| `tags`              | Array of `string`                                                                                                                                                                                                                                                                                                                                       | ❌    | Freeform tags for this stream. Each tag must be alphanumeric (a-z, A-Z, 0-9) plus colon. Tags with colons indicate a specific tag group (e.g. 'lang:en' indicates the stream's primary language). | Max Items: 10                                 |
| `clippingPolicy`    | `string`                                                                                                                                                                                                                                                                                                                                                | ❌    | Optional post-facto override for who may create clips from this video ('everyone', 'mods', or 'off'). When absent, the policy burned into the media segments' S2PA manifest applies.              | Enum: `everyone`, `mods`, `off`               |
| `isClip`            | `boolean`                                                                                                                                                                                                                                                                                                                                               | ❌    | True when this video record was published as a clip rather than a full VOD.                                                                                                                       |                                               |

---

<a name="connection"></a>

### `connection`

**Type:** `object`

**Properties:**

| Name  | Type                                                                                                                                   | Req'd | Description | Constraints |
| ----- | -------------------------------------------------------------------------------------------------------------------------------------- | ----- | ----------- | ----------- |
| `ref` | [`com.atproto.repo.strongRef`](https://github.com/bluesky-social/atproto/tree/main/lexicons/com/atproto/repo/strongref.json#undefined) | ❌    |             |             |

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.video",
  "defs": {
    "main": {
      "type": "record",
      "description": "Some audiovisual content.",
      "key": "tid",
      "record": {
        "required": ["title", "source", "durationMs", "createdAt"],
        "type": "object",
        "properties": {
          "title": {
            "type": "string",
            "maxLength": 1400,
            "maxGraphemes": 140,
            "description": "Title of the video referenced by this record"
          },
          "createdAt": {
            "type": "string",
            "format": "datetime",
            "description": "Timestamp when this video record was created. Populated server-side at publication time by place.stream.media.publishVideo."
          },
          "source": {
            "type": "union",
            "refs": [
              "place.stream.media.defs#sourceTracks",
              "place.stream.media.defs#sourceClip",
              "place.stream.media.defs#sourceLivestream"
            ],
            "description": "What is the source of this video?"
          },
          "description": {
            "type": "string",
            "maxLength": 50000,
            "maxGraphemes": 5000,
            "description": "Description of this video"
          },
          "durationMs": {
            "type": "integer",
            "description": "Duration of the video in milliseconds"
          },
          "descriptionFacets": {
            "type": "array",
            "description": "Annotations of text (mentions, URLs, etc)",
            "items": {
              "type": "ref",
              "ref": "place.stream.richtext.videoFacet"
            }
          },
          "thumb": {
            "description": "Thumbnail image for the video.",
            "type": "blob",
            "accept": ["image/*"],
            "maxSize": 1000000
          },
          "connections": {
            "type": "array",
            "description": "Free-form list of atproto records related in some way to this video",
            "items": {
              "type": "union",
              "refs": ["#connection"]
            }
          },
          "contentWarnings": {
            "description": "content warning data for this VOD",
            "type": "ref",
            "ref": "place.stream.metadata.contentWarnings"
          },
          "contentRights": {
            "description": "copyright and licensing information for this VOD",
            "type": "ref",
            "ref": "place.stream.metadata.contentRights"
          },
          "activity": {
            "type": "union",
            "description": "The game or activity in the video.",
            "refs": [
              "place.stream.defs#activityGame",
              "place.stream.defs#activityLabel"
            ]
          },
          "tags": {
            "type": "array",
            "description": "Freeform tags for this stream. Each tag must be alphanumeric (a-z, A-Z, 0-9) plus colon. Tags with colons indicate a specific tag group (e.g. 'lang:en' indicates the stream's primary language).",
            "maxLength": 10,
            "items": {
              "type": "string",
              "maxLength": 640,
              "maxGraphemes": 64
            }
          },
          "clippingPolicy": {
            "type": "string",
            "enum": ["everyone", "mods", "off"],
            "description": "Optional post-facto override for who may create clips from this video ('everyone', 'mods', or 'off'). When absent, the policy burned into the media segments' S2PA manifest applies."
          },
          "isClip": {
            "type": "boolean",
            "description": "True when this video record was published as a clip rather than a full VOD."
          }
        }
      }
    },
    "connection": {
      "type": "object",
      "properties": {
        "ref": {
          "type": "ref",
          "ref": "com.atproto.repo.strongRef"
        }
      }
    }
  }
}
```
