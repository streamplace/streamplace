---
title: place.stream.broadcast.getSyndication
description: Reference for the place.stream.broadcast.getSyndication lexicon
---

**Lexicon Version:** 1

## Definitions

<a name="main"></a>

### `main`

**Type:** `query`

Get whether this node syncs an account. Requires admin authorization.

**Parameters:**

| Name   | Type     | Req'd | Description                   | Constraints             |
| ------ | -------- | ----- | ----------------------------- | ----------------------- |
| `repo` | `string` | ✅    | Handle or DID of the account. | Format: `at-identifier` |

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
  "id": "place.stream.broadcast.getSyndication",
  "defs": {
    "main": {
      "type": "query",
      "description": "Get whether this node syncs an account. Requires admin authorization.",
      "parameters": {
        "type": "params",
        "required": ["repo"],
        "properties": {
          "repo": {
            "type": "string",
            "format": "at-identifier",
            "description": "Handle or DID of the account."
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
