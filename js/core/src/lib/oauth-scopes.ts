// Semantic ATProto OAuth permission scope parsing, matching, and filtering.
// Mirrors pkg/atproto/oauthscope on the Go side and follows
// https://atproto.com/specs/permission.

export const SCOPE_BSKY_POST_CREATE =
  "repo?collection=app.bsky.feed.post&action=create";
export const SCOPE_BSKY_ACTOR_STATUS = "repo?collection=app.bsky.actor.status";

export type RepoAction = "create" | "update" | "delete";
const ALL_REPO_ACTIONS: readonly RepoAction[] = ["create", "update", "delete"];
const VALID_REPO_ACTIONS: Record<string, true> = {
  create: true,
  update: true,
  delete: true,
};
const VALID_ACCOUNT_ATTRS: Record<string, true> = { email: true, repo: true };
const VALID_ACCOUNT_ACTIONS: Record<string, true> = {
  read: true,
  manage: true,
};
const VALID_IDENTITY_ATTRS: Record<string, true> = { "*": true, handle: true };

const NSID_RE =
  /^[a-zA-Z]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+\.[a-zA-Z][a-zA-Z0-9]{0,62}$/;

const KNOWN_RESOURCES: Record<string, true> = {
  repo: true,
  rpc: true,
  blob: true,
  account: true,
  identity: true,
  include: true,
};

type ParsedPermission =
  | { kind: "repo"; collections: string[]; actions: RepoAction[] }
  | { kind: "rpc"; lxms: string[]; aud: string }
  | { kind: "blob"; accepts: string[] }
  | { kind: "account"; attr: string; action: "read" | "manage" }
  | { kind: "identity"; attr: string }
  | { kind: "include"; nsid: string; aud: string }
  | { kind: "opaque"; raw: string };

type ParseResult = { ok: true; perm: ParsedPermission } | { ok: false };

function isPrintableAscii(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 0x21 || c > 0x7e) return false;
  }
  return s.length > 0;
}

function decodePercent(s: string): string | null {
  try {
    return decodeURIComponent(s);
  } catch {
    return null;
  }
}

function isValidNsid(s: string): boolean {
  return s.length <= 317 && NSID_RE.test(s);
}

function isValidBlobAccept(s: string): boolean {
  if (s === "*/*") return true;
  const parts = s.split("/");
  if (parts.length !== 2) return false;
  const [type, subtype] = parts;
  if (!type || type === "*" || !subtype || subtype === "**") return false;
  return true;
}

function isValidServiceRef(s: string): boolean {
  if (!s.startsWith("did:")) return false;
  const hashIdx = s.indexOf("#");
  if (hashIdx === -1 || hashIdx === s.length - 1) return false;
  if (s.indexOf("#", hashIdx + 1) !== -1) return false;
  const did = s.slice(0, hashIdx);
  return did.split(":").length >= 3 && did.length > 4;
}

function parseQueryParams(query: string): Map<string, string[]> | null {
  const params = new Map<string, string[]>();
  if (query === "") return params;
  const pairs = query.split("&");
  for (const pair of pairs) {
    if (pair === "") return null;
    const eqIdx = pair.indexOf("=");
    if (eqIdx <= 0) return null;
    const key = decodePercent(pair.slice(0, eqIdx));
    const val = decodePercent(pair.slice(eqIdx + 1));
    if (key === null || val === null || key === "") return null;
    const existing = params.get(key);
    if (existing) {
      existing.push(val);
    } else {
      params.set(key, [val]);
    }
  }
  return params;
}

function hasOnlyKeys(
  params: Map<string, string[]>,
  ...allowed: string[]
): boolean {
  for (const k of params.keys()) {
    if (!allowed.includes(k)) return false;
  }
  return true;
}

function parseToken(token: string): ParseResult {
  if (!isPrintableAscii(token)) return { ok: false };

  const qIdx = token.indexOf("?");
  const front = qIdx === -1 ? token : token.slice(0, qIdx);
  const query = qIdx === -1 ? "" : token.slice(qIdx + 1);

  const cIdx = front.indexOf(":");
  const resource = cIdx === -1 ? front : front.slice(0, cIdx);
  const hasPositional = cIdx !== -1;
  const rawPositional = hasPositional ? front.slice(cIdx + 1) : "";

  if (!Object.hasOwn(KNOWN_RESOURCES, resource)) {
    return { ok: true, perm: { kind: "opaque", raw: token } };
  }

  let positional: string | null = null;
  if (hasPositional) {
    if (rawPositional === "") return { ok: false };
    positional = decodePercent(rawPositional);
    if (positional === null) return { ok: false };
  }

  const params = parseQueryParams(query);
  if (params === null) return { ok: false };

  switch (resource) {
    case "repo": {
      if (!hasOnlyKeys(params, "collection", "action")) {
        return { ok: false };
      }
      const paramCollections = params.get("collection");
      if (positional !== null && paramCollections !== undefined) {
        return { ok: false };
      }
      const collections =
        positional !== null ? [positional] : (paramCollections ?? []);
      if (collections.length === 0) return { ok: false };
      for (const c of collections) {
        if (c !== "*" && !isValidNsid(c)) return { ok: false };
      }
      const paramActions = params.get("action");
      let actions: RepoAction[];
      if (paramActions === undefined) {
        actions = [...ALL_REPO_ACTIONS];
      } else {
        if (paramActions.length === 0) return { ok: false };
        const deduped = new Set<RepoAction>();
        for (const a of paramActions) {
          if (!Object.hasOwn(VALID_REPO_ACTIONS, a)) return { ok: false };
          deduped.add(a as RepoAction);
        }
        actions = Array.from(deduped);
      }
      return {
        ok: true,
        perm: {
          kind: "repo",
          collections: Array.from(new Set(collections)),
          actions,
        },
      };
    }

    case "rpc": {
      if (!hasOnlyKeys(params, "lxm", "aud")) {
        return { ok: false };
      }
      const paramLxms = params.get("lxm");
      if (positional !== null && paramLxms !== undefined) {
        return { ok: false };
      }
      const lxms = positional !== null ? [positional] : (paramLxms ?? []);
      if (lxms.length === 0) return { ok: false };
      const paramAud = params.get("aud");
      if (!paramAud || paramAud.length !== 1) return { ok: false };
      const aud = paramAud[0];
      if (aud !== "*" && !isValidServiceRef(aud)) return { ok: false };
      for (const lxm of lxms) {
        if (lxm === "*") {
          if (aud === "*") return { ok: false };
        } else if (!isValidNsid(lxm)) {
          return { ok: false };
        }
      }
      return {
        ok: true,
        perm: { kind: "rpc", lxms: Array.from(new Set(lxms)), aud },
      };
    }

    case "blob": {
      if (!hasOnlyKeys(params, "accept")) {
        return { ok: false };
      }
      const paramAccepts = params.get("accept");
      if (positional !== null && paramAccepts !== undefined) {
        return { ok: false };
      }
      const rawAccepts =
        positional !== null ? [positional] : (paramAccepts ?? []);
      if (rawAccepts.length === 0) return { ok: false };
      const accepts: string[] = [];
      for (const a of rawAccepts) {
        const lower = a.toLowerCase();
        if (!isValidBlobAccept(lower)) return { ok: false };
        accepts.push(lower);
      }
      return {
        ok: true,
        perm: { kind: "blob", accepts: Array.from(new Set(accepts)) },
      };
    }

    case "account": {
      if (!hasOnlyKeys(params, "attr", "action")) {
        return { ok: false };
      }
      const paramAttr = params.get("attr");
      if (positional !== null && paramAttr !== undefined) return { ok: false };
      let attr: string;
      if (positional !== null) {
        attr = positional;
      } else if (paramAttr && paramAttr.length === 1) {
        attr = paramAttr[0];
      } else {
        return { ok: false };
      }
      if (!Object.hasOwn(VALID_ACCOUNT_ATTRS, attr)) return { ok: false };
      const paramAction = params.get("action");
      let action: "read" | "manage" = "read";
      if (paramAction !== undefined) {
        if (
          paramAction.length !== 1 ||
          !Object.hasOwn(VALID_ACCOUNT_ACTIONS, paramAction[0])
        ) {
          return { ok: false };
        }
        action = paramAction[0] as "read" | "manage";
      }
      return { ok: true, perm: { kind: "account", attr, action } };
    }

    case "identity": {
      if (!hasOnlyKeys(params, "attr")) {
        return { ok: false };
      }
      const paramAttr = params.get("attr");
      if (positional !== null && paramAttr !== undefined) return { ok: false };
      let attr: string;
      if (positional !== null) {
        attr = positional;
      } else if (paramAttr && paramAttr.length === 1) {
        attr = paramAttr[0];
      } else {
        return { ok: false };
      }
      if (!Object.hasOwn(VALID_IDENTITY_ATTRS, attr)) return { ok: false };
      return { ok: true, perm: { kind: "identity", attr } };
    }

    case "include": {
      if (!hasOnlyKeys(params, "nsid", "aud")) {
        return { ok: false };
      }
      const paramNsid = params.get("nsid");
      if (positional !== null && paramNsid !== undefined) return { ok: false };
      let nsid: string;
      if (positional !== null) {
        nsid = positional;
      } else if (paramNsid && paramNsid.length === 1) {
        nsid = paramNsid[0];
      } else {
        return { ok: false };
      }
      if (!isValidNsid(nsid)) return { ok: false };
      const paramAud = params.get("aud");
      let aud = "";
      if (paramAud !== undefined) {
        if (paramAud.length !== 1 || !paramAud[0]) return { ok: false };
        aud = paramAud[0];
        if (aud !== "*" && !isValidServiceRef(aud)) return { ok: false };
      }
      return { ok: true, perm: { kind: "include", nsid, aud } };
    }

    default:
      return { ok: false };
  }
}

interface PermissionSet {
  // Atomic repo grants keyed by `${collection}\0${action}`
  repo: Set<string>;
  rpc: Array<{ lxm: string; aud: string }>;
  blob: Set<string>;
  account: Set<string>;
  identity: Set<string>;
  include: Set<string>;
  opaque: Set<string>;
}

function buildPermissionSet(scope: string): PermissionSet {
  const set: PermissionSet = {
    repo: new Set(),
    rpc: [],
    blob: new Set(),
    account: new Set(),
    identity: new Set(),
    include: new Set(),
    opaque: new Set(),
  };

  for (const token of scope.trim().split(/\s+/)) {
    if (!token) continue;
    const parsed = parseToken(token);
    if (!parsed.ok) continue;
    const { perm } = parsed;
    switch (perm.kind) {
      case "repo":
        for (const c of perm.collections) {
          for (const a of perm.actions) {
            set.repo.add(`${c}\0${a}`);
          }
        }
        break;
      case "rpc":
        for (const lxm of perm.lxms) {
          set.rpc.push({ lxm, aud: perm.aud });
        }
        break;
      case "blob":
        for (const accept of perm.accepts) {
          set.blob.add(accept);
        }
        break;
      case "account":
        set.account.add(`${perm.attr}\0${perm.action}`);
        if (perm.action === "manage") {
          set.account.add(`${perm.attr}\0read`);
        }
        break;
      case "identity":
        set.identity.add(perm.attr);
        break;
      case "include":
        set.include.add(`${perm.nsid}\0${perm.aud}`);
        break;
      case "opaque":
        set.opaque.add(perm.raw);
        if (perm.raw === "transition:generic") {
          for (const a of ALL_REPO_ACTIONS) {
            set.repo.add(`*\0${a}`);
          }
          set.blob.add("*/*");
        } else if (perm.raw === "transition:email") {
          set.account.add("email\0read");
        }
        break;
    }
  }
  return set;
}

function blobAcceptCovers(granted: string, wanted: string): boolean {
  if (granted === "*/*" || granted === wanted) return true;
  if (granted.endsWith("/*")) {
    return wanted.startsWith(granted.slice(0, -1));
  }
  return false;
}

function permissionSetCovers(
  granted: PermissionSet,
  wanted: ParsedPermission,
): boolean {
  switch (wanted.kind) {
    case "repo":
      for (const c of wanted.collections) {
        for (const a of wanted.actions) {
          if (!granted.repo.has(`${c}\0${a}`) && !granted.repo.has(`*\0${a}`)) {
            return false;
          }
        }
      }
      return true;

    case "rpc": {
      const hasGeneric = granted.opaque.has("transition:generic");
      const hasChatBsky = granted.opaque.has("transition:chat.bsky");
      for (const lxm of wanted.lxms) {
        const coveredByTransition =
          lxm === "*"
            ? hasGeneric && hasChatBsky
            : lxm.startsWith("chat.bsky.")
              ? hasChatBsky
              : hasGeneric;
        if (coveredByTransition) continue;
        const covered = granted.rpc.some(
          (g) =>
            (g.lxm === "*" || g.lxm === lxm) &&
            (g.aud === "*" || g.aud === wanted.aud),
        );
        if (!covered) return false;
      }
      return true;
    }

    case "blob":
      for (const wAccept of wanted.accepts) {
        let covered = false;
        for (const gAccept of granted.blob) {
          if (blobAcceptCovers(gAccept, wAccept)) {
            covered = true;
            break;
          }
        }
        if (!covered) return false;
      }
      return true;

    case "account":
      return granted.account.has(`${wanted.attr}\0${wanted.action}`);

    case "identity":
      return granted.identity.has("*") || granted.identity.has(wanted.attr);

    case "include":
      return granted.include.has(`${wanted.nsid}\0${wanted.aud}`);

    case "opaque":
      return granted.opaque.has(wanted.raw);
  }
}

/**
 * Pure ATProto OAuth scope containment check: reports whether `granted`
 * semantically grants every permission expressed in `wanted`.
 */
export function grantsScope(granted: string, wanted: string): boolean {
  const wantedTokens = wanted.trim().split(/\s+/).filter(Boolean);
  if (wantedTokens.length === 0) return true;
  if (!granted.trim()) return false;

  const grantedSet = buildPermissionSet(granted);
  for (const token of wantedTokens) {
    const parsed = parseToken(token);
    if (!parsed.ok) return false;
    if (!permissionSetCovers(grantedSet, parsed.perm)) return false;
  }
  return true;
}

/**
 * Strip scopes that grant write access to the user's Bluesky account
 * (`repo` collections under `app.bsky.`), for logins where the user declined
 * Bluesky permissions. Read-only `rpc:app.bsky.*` scopes and untouched tokens
 * are preserved verbatim.
 */
export function withoutBlueskyScopes(scope: string): string {
  const out: string[] = [];
  for (const token of scope.trim().split(/\s+/)) {
    if (!token) continue;
    const parsed = parseToken(token);
    if (!parsed.ok || parsed.perm.kind !== "repo") {
      out.push(token);
      continue;
    }
    const kept = parsed.perm.collections.filter(
      (c) => !c.startsWith("app.bsky."),
    );
    if (kept.length === 0) {
      continue;
    }
    if (kept.length === parsed.perm.collections.length) {
      out.push(token);
      continue;
    }
    const parts = kept.map((c) => `collection=${c}`);
    if (parsed.perm.actions.length < ALL_REPO_ACTIONS.length) {
      for (const a of parsed.perm.actions) {
        parts.push(`action=${a}`);
      }
    }
    out.push(`repo?${parts.join("&")}`);
  }
  return out.join(" ");
}

/**
 * Whether the current session's granted scope includes `wanted`. A null or
 * empty sessionScope means we couldn't determine it (older server or the
 * introspection call failed); those sessions predate declinable permissions
 * and were granted everything, so treat unknown as granted.
 */
export function scopeGrants(
  sessionScope: string | null,
  wanted: string,
): boolean {
  if (!sessionScope || !sessionScope.trim()) {
    return true;
  }
  return grantsScope(sessionScope, wanted);
}
