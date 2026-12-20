import { randomBytes } from "node:crypto";
import { resolveTxt } from "node:dns/promises";

const DID_RE = /^did:[a-z0-9]+:[a-zA-Z0-9._:%-]+$/;
const RESOLVE_TIMEOUT_MS = 10_000;
const TOKEN_PREFIX = "atproto-oauth-sim.";
// Simulated tokens stay valid; refreshing them would need AS metadata the page may have cached.
const TOKEN_LIFETIME_S = 30 * 24 * 60 * 60;
const LOG = "[stream-website:atproto]";
// Electron crashes fulfilling a request that still carries its body. Such
// requests are sent here first (Chromium refuses port 1) and answered once they fail.
const BODY_SINK = "http://127.0.0.1:1/";

export interface ResolvedAtprotoIdentity {
  handle: string;
  did: string;
  pdsUrl: string;
}

interface DidDocumentService {
  id?: unknown;
  type?: unknown;
  serviceEndpoint?: unknown;
}

interface DidDocument {
  service?: unknown;
}

export function extractDidFromTxtRecords(
  records: string[][],
): string | undefined {
  for (const chunks of records) {
    const joined = chunks.join("").trim();
    if (!joined.startsWith("did=")) continue;
    const candidate = joined.slice("did=".length).trim();
    if (DID_RE.test(candidate)) {
      return candidate;
    }
  }
  return undefined;
}

export function extractPdsUrlFromDidDoc(doc: unknown): string | undefined {
  if (!doc || typeof doc !== "object") return undefined;
  const services = (doc as DidDocument).service;
  if (!Array.isArray(services)) return undefined;
  for (const entry of services) {
    if (!entry || typeof entry !== "object") continue;
    const svc = entry as DidDocumentService;
    if (svc.id === "#atproto_pds" || svc.type === "AtprotoPersonalDataServer") {
      if (typeof svc.serviceEndpoint !== "string") continue;
      try {
        const parsed = new URL(svc.serviceEndpoint);
        if (parsed.protocol === "http:" || parsed.protocol === "https:") {
          return parsed.origin;
        }
      } catch {
        continue;
      }
    }
  }
  return undefined;
}

async function resolveHandleToDid(handle: string): Promise<string> {
  if (DID_RE.test(handle)) {
    return handle;
  }

  // 1. Standard ATProto DNS TXT record: _atproto.<handle> -> did=...
  try {
    const records = await resolveTxt(`_atproto.${handle}`);
    const fromDns = extractDidFromTxtRecords(records);
    if (fromDns) return fromDns;
  } catch {
    // Fall through to HTTP well-known.
  }

  // 2. Standard ATProto HTTPS well-known: https://<handle>/.well-known/atproto-did
  try {
    const res = await fetch(`https://${handle}/.well-known/atproto-did`, {
      signal: AbortSignal.timeout(RESOLVE_TIMEOUT_MS),
    });
    if (res.ok) {
      const text = (await res.text()).trim();
      if (DID_RE.test(text)) return text;
    }
  } catch {
    // Fall through to public resolver.
  }

  // 3. Fallback public ATProto handle resolver.
  const res = await fetch(
    `https://public.api.bsky.app/xrpc/com.atproto.identity.resolveHandle?handle=${encodeURIComponent(handle)}`,
    { signal: AbortSignal.timeout(RESOLVE_TIMEOUT_MS) },
  );
  if (res.ok) {
    const body = (await res.json()) as { did?: unknown };
    if (typeof body.did === "string" && DID_RE.test(body.did)) {
      return body.did;
    }
  }

  throw new Error(`Could not resolve ATProto handle "${handle}" to a DID`);
}

async function fetchDidDocument(did: string): Promise<unknown> {
  let url: string;
  if (did.startsWith("did:plc:")) {
    url = `https://plc.directory/${encodeURIComponent(did)}`;
  } else if (did.startsWith("did:web:")) {
    const host = decodeURIComponent(did.slice("did:web:".length));
    url = `https://${host}/.well-known/did.json`;
  } else {
    throw new Error(`Unsupported DID method for "${did}"`);
  }

  const res = await fetch(url, {
    signal: AbortSignal.timeout(RESOLVE_TIMEOUT_MS),
  });
  if (!res.ok) {
    throw new Error(
      `Failed to fetch DID document for ${did} from ${url} (HTTP ${res.status})`,
    );
  }
  return res.json();
}

export async function resolveAtprotoIdentity(
  handleOrDid: string,
): Promise<ResolvedAtprotoIdentity> {
  const handle = handleOrDid.trim().replace(/^@/, "").toLowerCase();
  const did = await resolveHandleToDid(handle);
  const doc = await fetchDidDocument(did);
  const pdsUrl = extractPdsUrlFromDidDoc(doc);
  if (!pdsUrl) {
    throw new Error(`DID document for ${did} has no #atproto_pds service`);
  }
  return { handle, did, pdsUrl };
}

// The subset of a Chrome DevTools Protocol session the simulator drives:
// Electron's webContents.debugger in the app, Playwright's CDPSession in e2e.
export interface CdpSession {
  send(method: string, params?: object): Promise<any>;
  on(
    event: "Fetch.requestPaused",
    listener: (event: PausedRequest) => void,
  ): unknown;
}

export interface PausedRequest {
  requestId: string;
  request: {
    url: string;
    method: string;
    headers: Record<string, string>;
    hasPostData?: boolean;
    postData?: string;
    postDataEntries?: { bytes?: string }[];
  };
  responseStatusCode?: number;
  responseErrorReason?: string;
}

export interface AppPasswordAccount {
  pdsUrl: string;
  identifier: string;
  password: string;
}

type Endpoint = "par" | "authorize" | "token" | "revoke" | "introspect";

interface PushedRequest {
  redirectUri: string;
  state?: string;
  scope: string;
  responseMode: string;
}

const ENDPOINT_FIELDS: [string, Endpoint][] = [
  ["pushed_authorization_request_endpoint", "par"],
  ["authorization_endpoint", "authorize"],
  ["token_endpoint", "token"],
  ["revocation_endpoint", "revoke"],
  ["introspection_endpoint", "introspect"],
];

function jwtExpiryMs(jwt: string): number {
  const payload = JSON.parse(
    Buffer.from(jwt.split(".")[1], "base64url").toString(),
  );
  return payload.exp * 1000;
}

function header(
  headers: Record<string, string>,
  name: string,
): string | undefined {
  return Object.entries(headers).find(
    ([key]) => key.toLowerCase() === name,
  )?.[1];
}

function requestBody(request: PausedRequest["request"]): string {
  if (request.postData !== undefined) return request.postData;
  return (request.postDataEntries ?? [])
    .map((entry) => Buffer.from(entry.bytes ?? "", "base64").toString())
    .join("");
}

async function xrpc(
  pdsUrl: string,
  nsid: string,
  init: RequestInit,
): Promise<any> {
  const res = await fetch(`${pdsUrl}/xrpc/${nsid}`, {
    ...init,
    signal: AbortSignal.timeout(RESOLVE_TIMEOUT_MS),
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(
      `${nsid.split("?")[0]} failed with HTTP ${res.status}: ${body.message ?? body.error ?? ""}`,
    );
  }
  return body;
}

async function createAppPasswordSession(account: AppPasswordAccount) {
  const { pdsUrl } = account;
  let session = await xrpc(pdsUrl, "com.atproto.server.createSession", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      identifier: account.identifier,
      password: account.password,
    }),
  });
  let refreshing: Promise<void> | undefined;
  const serviceTokens = new Map<string, string>();

  const accessJwt = async (): Promise<string> => {
    if (jwtExpiryMs(session.accessJwt) - Date.now() < 60_000) {
      refreshing ??= xrpc(pdsUrl, "com.atproto.server.refreshSession", {
        method: "POST",
        headers: { Authorization: `Bearer ${session.refreshJwt}` },
      })
        .then((next) => {
          session = next;
        })
        .finally(() => {
          refreshing = undefined;
        });
      await refreshing;
    }
    return session.accessJwt;
  };

  return {
    did: session.did as string,
    handle: session.handle as string,
    accessJwt,
    async serviceAuth(aud: string, lxm: string): Promise<string> {
      const key = `${aud} ${lxm}`;
      const cached = serviceTokens.get(key);
      if (cached && jwtExpiryMs(cached) - Date.now() > 10_000) return cached;
      const { token } = await xrpc(
        pdsUrl,
        `com.atproto.server.getServiceAuth?${new URLSearchParams({ aud, lxm })}`,
        { headers: { Authorization: `Bearer ${await accessJwt()}` } },
      );
      serviceTokens.set(key, token);
      return token;
    },
  };
}

/**
 * Answers the page's atproto OAuth flow locally and backs it with an
 * app-password session: PAR, authorize and token requests to any
 * authorization server the page discovers are fulfilled here, and XRPC
 * requests carrying the resulting tokens are re-authenticated with the
 * app-password session (or a service-auth token for non-PDS audiences).
 */
export async function simulateAtprotoOAuth(
  cdp: CdpSession,
  account: AppPasswordAccount,
): Promise<void> {
  const pds = await createAppPasswordSession(account);
  const pdsOrigin = new URL(account.pdsUrl).origin;
  console.log(`${LOG} app-password session for ${pds.handle} (${pds.did})`);
  // Pages persist tokens across runs; only this account's are re-authenticated.
  const tokenPrefix = `${TOKEN_PREFIX}${pds.did}.`;
  const newToken = () => tokenPrefix + randomBytes(24).toString("base64url");
  const serviceDids = new Map<string, Promise<string>>();

  // Keyed by endpoint origin + path.
  const endpoints = new Map<string, { role: Endpoint; issuer: string }>();
  const pushed = new Map<string, PushedRequest>();
  // Codes and refresh tokens, and access tokens, issued here with their scope.
  const grants = new Map<string, string>();
  const accessTokens = new Map<string, string>();
  // Replies held for requests diverted to BODY_SINK, by request ID.
  const replies = new Map<string, object>();

  const enable = () =>
    cdp.send("Fetch.enable", {
      patterns: [
        {
          urlPattern: "*/.well-known/oauth-authorization-server*",
          requestStage: "Response",
        },
        { urlPattern: "*/xrpc/*" },
        ...[...endpoints.keys()].map((url) => ({ urlPattern: `${url}*` })),
      ],
    });

  const fulfill = (
    { requestId, request }: PausedRequest,
    responseCode: number,
    headers: Record<string, string>,
    body = "",
  ) => {
    const reply = {
      responseCode,
      responseHeaders: Object.entries({
        "Access-Control-Allow-Origin": header(request.headers, "origin") ?? "*",
        "Cache-Control": "no-store",
        ...headers,
      }).map(([name, value]) => ({ name, value })),
      body: Buffer.from(body).toString("base64"),
    };
    if (!request.hasPostData) {
      return cdp.send("Fetch.fulfillRequest", { requestId, ...reply });
    }
    replies.set(requestId, reply);
    return cdp.send("Fetch.continueRequest", {
      requestId,
      url: BODY_SINK,
      interceptResponse: true,
    });
  };
  const json = (paused: PausedRequest, status: number, value: object) =>
    fulfill(
      paused,
      status,
      { "Content-Type": "application/json" },
      JSON.stringify(value),
    );

  const learnMetadata = async ({ requestId }: PausedRequest) => {
    const { body, base64Encoded } = await cdp.send("Fetch.getResponseBody", {
      requestId,
    });
    const meta = JSON.parse(
      base64Encoded ? Buffer.from(body, "base64").toString() : body,
    );
    if (typeof meta.issuer !== "string") return;
    for (const [field, role] of ENDPOINT_FIELDS) {
      if (typeof meta[field] !== "string") continue;
      const url = new URL(meta[field]);
      endpoints.set(url.origin + url.pathname, { role, issuer: meta.issuer });
    }
    await enable();
  };

  const simulate = async (
    paused: PausedRequest,
    url: URL,
    role: Endpoint,
    issuer: string,
  ) => {
    const form = new URLSearchParams(requestBody(paused.request));
    switch (role) {
      case "par": {
        const requestUri = `urn:ietf:params:oauth:request_uri:${randomBytes(16).toString("base64url")}`;
        pushed.set(requestUri, {
          redirectUri: form.get("redirect_uri") ?? "",
          state: form.get("state") ?? undefined,
          scope: form.get("scope") ?? "atproto",
          responseMode: form.get("response_mode") ?? "query",
        });
        console.log(`${LOG} PAR from ${form.get("client_id")} at ${issuer}`);
        return json(paused, 201, { request_uri: requestUri, expires_in: 300 });
      }
      case "authorize": {
        const requestUri = url.searchParams.get("request_uri") ?? "";
        const request = pushed.get(requestUri);
        if (!request) {
          console.warn(`${LOG} authorize for an unknown PAR at ${issuer}`);
          return cdp.send("Fetch.continueRequest", {
            requestId: paused.requestId,
          });
        }
        pushed.delete(requestUri);
        const code = newToken();
        grants.set(code, request.scope);
        const params = new URLSearchParams({ code, iss: issuer });
        if (request.state !== undefined) params.set("state", request.state);
        const location = new URL(request.redirectUri);
        if (request.responseMode === "fragment") {
          location.hash = params.toString();
        } else {
          for (const [key, value] of params)
            location.searchParams.set(key, value);
        }
        console.log(`${LOG} authorized; returning to ${location.origin}`);
        return fulfill(paused, 302, { Location: location.toString() });
      }
      case "token": {
        const grant =
          form.get("grant_type") === "authorization_code"
            ? form.get("code")
            : form.get("refresh_token");
        const scope = grant ? grants.get(grant) : undefined;
        if (!grant || scope === undefined) {
          return json(paused, 400, { error: "invalid_grant" });
        }
        grants.delete(grant);
        const refreshToken = newToken();
        grants.set(refreshToken, scope);
        const accessToken = newToken();
        accessTokens.set(accessToken, scope);
        return json(paused, 200, {
          access_token: accessToken,
          token_type: "DPoP",
          expires_in: TOKEN_LIFETIME_S,
          refresh_token: refreshToken,
          scope,
          sub: pds.did,
        });
      }
      case "revoke":
        grants.delete(form.get("token") ?? "");
        accessTokens.delete(form.get("token") ?? "");
        return fulfill(paused, 200, {});
      case "introspect": {
        // RFC 7662, or self-introspection by the DPoP Authorization header.
        const token =
          form.get("token") ??
          header(paused.request.headers, "authorization")?.replace(
            /^DPoP /,
            "",
          );
        const scope = token ? accessTokens.get(token) : undefined;
        return json(
          paused,
          200,
          scope === undefined
            ? { active: false }
            : { active: true, scope, sub: pds.did, iss: issuer },
        );
      }
    }
  };

  // A service's DID document names the audience it accepts (Streamplace keeps
  // the port's colon literal), but only a did:web for the destination itself.
  const serviceDid = (url: URL): Promise<string> => {
    let did = serviceDids.get(url.origin);
    if (!did) {
      const fallback = `did:web:${encodeURIComponent(url.host)}`;
      did = fetch(`${url.origin}/.well-known/did.json`, {
        signal: AbortSignal.timeout(RESOLVE_TIMEOUT_MS),
      })
        .then((res) => res.json())
        .then(({ id }) => {
          const host =
            typeof id === "string" && id.startsWith("did:web:")
              ? decodeURIComponent(id.slice("did:web:".length))
              : undefined;
          return host === url.host || host === url.hostname ? id : fallback;
        })
        .catch(() => fallback);
      serviceDids.set(url.origin, did);
    }
    return did;
  };

  // Swaps the simulated DPoP token for the app-password session, or for a
  // service-auth token when the audience is not the PDS.
  const reauthenticate = async (paused: PausedRequest, url: URL) => {
    const nsid = url.pathname.split("/xrpc/")[1];
    let target = paused.request.url;
    let bearer: string;
    if (url.origin === pdsOrigin || nsid.startsWith("com.atproto.")) {
      target = pdsOrigin + url.pathname + url.search;
      bearer = await pds.accessJwt();
    } else {
      bearer = await pds.serviceAuth(await serviceDid(url), nsid);
    }
    const headers = Object.entries(paused.request.headers)
      .filter(([name]) => !/^(authorization|dpop)$/i.test(name))
      .map(([name, value]) => ({ name, value }));
    headers.push({ name: "Authorization", value: `Bearer ${bearer}` });
    await cdp.send("Fetch.continueRequest", {
      requestId: paused.requestId,
      url: target,
      headers,
    });
  };

  const handle = async (paused: PausedRequest) => {
    const reply = replies.get(paused.requestId);
    if (reply) {
      replies.delete(paused.requestId);
      return cdp.send("Fetch.fulfillRequest", {
        requestId: paused.requestId,
        ...reply,
      });
    }
    if (paused.responseStatusCode !== undefined) {
      if (paused.responseStatusCode === 200) {
        await learnMetadata(paused).catch((err) =>
          console.warn(
            `${LOG} unreadable metadata at ${paused.request.url}`,
            err,
          ),
        );
      }
      return cdp.send("Fetch.continueRequest", { requestId: paused.requestId });
    }
    const url = new URL(paused.request.url);
    const endpoint = endpoints.get(url.origin + url.pathname);
    const method = endpoint?.role === "authorize" ? "GET" : "POST";
    if (endpoint && paused.request.method === method) {
      return simulate(paused, url, endpoint.role, endpoint.issuer);
    }
    const auth = header(paused.request.headers, "authorization");
    if (auth?.startsWith(`DPoP ${tokenPrefix}`)) {
      return reauthenticate(paused, url);
    }
    return cdp.send("Fetch.continueRequest", { requestId: paused.requestId });
  };

  cdp.on("Fetch.requestPaused", (paused) => {
    handle(paused).catch((err) => {
      console.error(
        `${LOG} ${paused.request.method} ${paused.request.url}: ${err instanceof Error ? err.message : String(err)}`,
      );
      // Never let a simulated token reach a real server.
      cdp
        .send("Fetch.failRequest", {
          requestId: paused.requestId,
          errorReason: "Failed",
        })
        .catch(() => {});
    });
  });
  await enable();
}
