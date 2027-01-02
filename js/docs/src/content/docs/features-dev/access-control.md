---
title: Access Control
description: Role-based per-account access control for Streamplace station admins
---

Station admins control, per account, who may use each feature of a Streamplace node at runtime with no restart.

## Roles

| Role        | What it gates                                                                                                                                         |
| ----------- | ----------------------------------------------------------------------------------------------------------------------------------------------------- |
| `admin`     | Managing access grants, policy, branding, and syndication. Always `allowlist`. Implies every other role (except when `--disable-syndication` is set). |
| `streamer`  | Going live: creating `place.stream.key` records through the node, calling `place.stream.live.startLivestream`, and ingesting media.                   |
| `vod`       | Uploading VODs (`place.stream.media.createUpload`, `app.bsky.video.uploadVideo`) and live-to-VOD livestream recording.                                |
| `syndicate` | Carrying an account's media from peer nodes.                                                                                                          |

## Modes

Each non-admin role has a node-wide mode:

- **`open`** — every account holds the role (including anonymous callers on `place.stream.access.getStatus`). `did:key` callers never gain `streamer` from `open` mode and require an explicit grant.
- **`allowlist`** — only accounts with a grant (from the space or environment) or admins hold the role.
- **`off`** — nobody holds the role except admins.

## Defaults and Flags

A node with no stored policy and no `--access-policy` preserves existing flag behavior:

| Role        | Default mode                                                                                       | Environment-seeded grants (`source: environment`, read-only) |
| ----------- | -------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ |
| `streamer`  | `open` when `--allowed-streams` is empty (or contains only the auto test stream), else `allowlist` | `--allowed-streams` (`SP_ALLOWED_STREAMS`)                   |
| `vod`       | `allowlist` when `--beta-invite-did` is set; otherwise matches `streamer`'s default                | `--allowed-streams` when `--beta-invite-did` is unset        |
| `syndicate` | `off` when `--syndicate` is empty; `open` when it contains `*`; otherwise `allowlist`              | `--syndicate` (`SP_SYNDICATE`) entries other than `*`        |
| `admin`     | `allowlist`                                                                                        | `--admin-dids` (`SP_ADMIN_DIDS`)                             |

### Precedence and Overrides

Effective mode precedence is:

1. Stored policy record (edited via `place.stream.access.updatePolicy` or **Settings → Access Control**).
2. `--access-policy` / `SP_ACCESS_POLICY` (comma-separated `role=mode` pairs, e.g. `streamer=allowlist,vod=off`). Unknown roles, unknown modes, and `admin=...` are rejected at startup.
3. The defaults above.

Operator overrides always apply on top:

- `--wide-open` (`SP_WIDE_OPEN`) forces `streamer` and `vod` to `open`.
- `--disable-syndication` (`SP_DISABLE_SYNDICATION`) forces `syndicate` to `off`, even for admins.

## XRPC API and Space Addressing

Access records are modeled as records in an atproto permissioned space stored in `statedb` (shared across all nodes in a station):

- Space: `at:space/{broadcasterDID}/place.stream.access.control/self`
- Grant: `at:space/{broadcasterDID}/place.stream.access.control/self/{adminDID}/place.stream.access.grant/{tid}`
- Policy: `at:space/{broadcasterDID}/place.stream.access.control/self/{broadcasterDID}/place.stream.access.policy/self`

XRPC methods under `place.stream.access.*`:

- `place.stream.access.getStatus` — works unauthenticated; returns caller `did`, effective `roles`, `policy`, `space`, and `storedSession`.
- `place.stream.access.listGrants` — admin-only; lists space grants and read-only environment grants.
- `place.stream.access.createGrant` — admin-only; idempotent; accepts a DID or handle.
- `place.stream.access.deleteGrant` — admin-only; revokes a space grant by its `at:space/...` URI. Environment-seeded grants are read-only.
- `place.stream.access.updatePolicy` — admin-only; merges role modes and preserves unknown stored entries.

## Relationship to the Beta Program (`place.stream.beta.*`)

Beta records (`place.stream.beta.invite` and `place.stream.beta.request`) announce access and run the waitlist; they do not grant access directly.

- `place.stream.beta.getStatus` reports `granted` whenever `Allowed(did, feature)` holds for a known role, otherwise `requested` (if a `place.stream.beta.request` exists) or `none`.
- On a node configured with `--beta-invite-did`, existing trusted `place.stream.beta.invite` records whose `feature` matches a known role are imported once into `place.stream.access.grant` records on first start so existing VOD users keep access. After that import, operators grant access through `createGrant` or the Access Control settings screen; invite records only trigger waitlist notifications.
