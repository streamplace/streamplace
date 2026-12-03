---
title: place.stream.broadcast.syndicate
description: Reference for the place.stream.broadcast.syndicate lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `procedure`

Syndicate an account on this node: rebroadcast its livestreams and sync all of its data. Requires admin authorization.

**Parameters:** _(None defined)_

**Input:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** `object`

| Name   | Type     | Req'd | Description                                | Constraints             |
| ------ | -------- | ----- | ------------------------------------------ | ----------------------- |
| `repo` | `string` | ✅    | Handle or DID of the account to syndicate. | Format: `at-identifier` |

**Output:**

- **Encoding:** `application/json`
- **Schema:**

**Schema Type:** [`place.stream.broadcast.defs#syndicationState`](/lex-reference/place-stream-broadcast-defs#syndicationstate)

**Possible Errors:**

- `Unauthorized`: The authenticated DID is not an admin of this node
- `RepoNotFound`: The account could not be resolved

---

## Lexicon Source

```json
{
  "lexicon": 1,
  "id": "place.stream.broadcast.syndicate",
  "defs": {
    "main": {
      "type": "procedure",
      "description": "Syndicate an account on this node: rebroadcast its livestreams and sync all of its data. Requires admin authorization.",
      "input": {
        "encoding": "application/json",
        "schema": {
          "type": "object",
          "required": ["repo"],
          "properties": {
            "repo": {
              "type": "string",
              "format": "at-identifier",
              "description": "Handle or DID of the account to syndicate."
            }
          }
        }
      },
      "output": {
        "encoding": "application/json",
        "schema": {
          "type": "ref",
          "ref": "place.stream.broadcast.defs#syndicationState"
        }
      },
      "errors": [
        {
          "name": "Unauthorized",
          "description": "The authenticated DID is not an admin of this node"
        },
        {
          "name": "RepoNotFound",
          "description": "The account could not be resolved"
        }
      ]
    }
  }
}
```
