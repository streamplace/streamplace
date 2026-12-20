import type { BrowserWindow, WebContents } from "electron";
import { resolveTxt } from "node:dns/promises";
import type { AtprotoCredentials } from "./stream-website-config";

const DID_RE = /^did:[a-z0-9]+:[a-zA-Z0-9._:%-]+$/;
const RESOLVE_TIMEOUT_MS = 10_000;
const NAV_TIMEOUT_MS = 30_000;
const OAUTH_SETTLE_WAIT_MS = 4_000;
const OAUTH_ROUNDTRIP_TIMEOUT_MS = 60_000;
const OAUTH_RETURN_PATH_TIMEOUT_MS = 15_000;
const MAX_CONSECUTIVE_PDS_ACTIONS = 10;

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

export function isPdsAuthorizeUrl(
  urlString: string,
  pdsOrigin: string,
): boolean {
  try {
    const parsed = new URL(urlString);
    return (
      parsed.origin === pdsOrigin &&
      parsed.pathname.startsWith("/oauth/authorize")
    );
  } catch {
    return false;
  }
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

function waitForNextLoad(
  wc: WebContents,
  timeoutMs: number,
  label: string,
): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      cleanup();
      reject(new Error(`Timed out waiting for ${label}`));
    }, timeoutMs);

    const onFinish = () => {
      cleanup();
      resolve();
    };

    const onFail = (
      _event: Electron.Event,
      errorCode: number,
      errorDescription: string,
      validatedURL: string,
      isMainFrame: boolean,
    ) => {
      if (!isMainFrame || errorCode === -3) return;
      cleanup();
      reject(
        new Error(
          `Navigation failed during ${label}: ${errorDescription} (${errorCode}) at ${validatedURL}`,
        ),
      );
    };

    const cleanup = () => {
      clearTimeout(timer);
      wc.off("did-finish-load", onFinish);
      wc.off("did-fail-load", onFail);
    };

    wc.on("did-finish-load", onFinish);
    wc.on("did-fail-load", onFail);
  });
}

interface AccountPageInspection {
  signedInAsDid: boolean;
  hasSignInForm: boolean;
  has2fa: boolean;
  errorText: string | null;
}

async function inspectVlpdsAccountPage(
  wc: WebContents,
  did: string,
): Promise<AccountPageInspection> {
  return wc.executeJavaScript(
    `(() => {
      const did = ${JSON.stringify(did)};
      const signOutInputs = Array.from(
        document.querySelectorAll('form[action="/oauth/account/sign-out"] input[name="did"]'),
      );
      const signedInAsDid = signOutInputs.some((el) => el.value === did);
      const form = document.querySelector('form[action="/oauth/account/sign-in"]');
      const has2fa = Boolean(document.querySelector('input[name="step"][value="2fa"]'));
      const errEl = document.querySelector('p.err[role="alert"]');
      const errorText = errEl && !errEl.hidden && errEl.textContent ? errEl.textContent.trim() : null;
      return {
        signedInAsDid,
        hasSignInForm: Boolean(form),
        has2fa,
        errorText,
      };
    })()`,
  );
}

async function submitVlpdsSignInForm(
  wc: WebContents,
  formAction: string,
  identifier: string,
  password: string,
): Promise<boolean> {
  return wc.executeJavaScript(
    `(() => {
      const form = document.querySelector(${JSON.stringify(`form[action="${formAction}"]`)});
      if (!form) return false;
      const idInput = form.querySelector('input[name="identifier"]');
      const pwInput = form.querySelector('input[name="password"]');
      const btn = form.querySelector('button[type="submit"][name="action"][value="sign-in"]');
      if (!idInput || !pwInput || !btn) return false;
      idInput.value = ${JSON.stringify(identifier)};
      pwInput.value = ${JSON.stringify(password)};
      if (typeof form.requestSubmit === "function") {
        form.requestSubmit(btn);
      } else {
        btn.click();
      }
      return true;
    })()`,
  );
}

/**
 * Ensures the target BrowserWindow's session is signed into the VLPDS OAuth
 * browser session (`/oauth/account`) as `identity.did`.
 */
export async function ensurePdsLoggedIn(
  targetWindow: BrowserWindow,
  identity: ResolvedAtprotoIdentity,
  password: string,
): Promise<void> {
  const wc = targetWindow.webContents;
  const accountUrl = `${identity.pdsUrl}/oauth/account`;
  console.log(
    `[stream-website:atproto] checking PDS session at ${accountUrl} for ${identity.handle} (${identity.did})`,
  );

  await targetWindow.loadURL(accountUrl);
  let state = await inspectVlpdsAccountPage(wc, identity.did);

  if (state.signedInAsDid) {
    console.log(
      `[stream-website:atproto] already signed in to ${identity.pdsUrl} as ${identity.handle}`,
    );
    return;
  }

  if (!state.hasSignInForm) {
    // Another account is already signed in on this browser; open the add-account form.
    await targetWindow.loadURL(`${accountUrl}?add=1`);
    state = await inspectVlpdsAccountPage(wc, identity.did);
  }

  if (state.has2fa) {
    throw new Error(
      `PDS ${identity.pdsUrl} requires 2FA for ${identity.handle}, which is not supported in headless mode`,
    );
  }
  if (!state.hasSignInForm) {
    throw new Error(
      `Expected VLPDS sign-in form at ${wc.getURL()}, but none was found`,
    );
  }

  const nextLoad = waitForNextLoad(wc, NAV_TIMEOUT_MS, "PDS sign-in");
  const submitted = await submitVlpdsSignInForm(
    wc,
    "/oauth/account/sign-in",
    identity.handle,
    password,
  );
  if (!submitted) {
    throw new Error(`Could not submit VLPDS sign-in form at ${wc.getURL()}`);
  }
  await nextLoad;

  const after = await inspectVlpdsAccountPage(wc, identity.did);
  if (after.errorText) {
    throw new Error(`PDS sign-in failed: ${after.errorText}`);
  }
  if (after.has2fa) {
    throw new Error(
      `PDS ${identity.pdsUrl} requires 2FA for ${identity.handle}, which is not supported in headless mode`,
    );
  }
  if (!after.signedInAsDid) {
    throw new Error(
      `PDS sign-in did not establish a session for ${identity.did} (landed on ${wc.getURL()})`,
    );
  }

  console.log(
    `[stream-website:atproto] signed in to ${identity.pdsUrl} as ${identity.handle}`,
  );
}

type AuthorizeStepResult =
  | { kind: "consent-allowed" }
  | { kind: "account-selected"; did: string }
  | { kind: "sign-in-submitted" }
  | { kind: "error"; message: string }
  | { kind: "unrecognized" };

async function advanceVlpdsAuthorizePage(
  wc: WebContents,
  identity: ResolvedAtprotoIdentity,
  password: string,
): Promise<AuthorizeStepResult> {
  return wc.executeJavaScript(
    `(() => {
      const errEl = document.querySelector('p.err[role="alert"]');
      if (errEl && !errEl.hidden && errEl.textContent && errEl.textContent.trim()) {
        return { kind: "error", message: errEl.textContent.trim() };
      }

      if (document.querySelector('input[name="step"][value="2fa"]')) {
        return { kind: "error", message: "PDS requires 2FA during OAuth authorization" };
      }

      const submitWith = (form, btn) => {
        if (typeof form.requestSubmit === "function") {
          form.requestSubmit(btn);
        } else {
          btn.click();
        }
      };

      // 1. Consent page: tick all scope rows and click Allow.
      const consentForm = document.querySelector('form[action="/oauth/authorize/consent"]');
      if (consentForm) {
        const allowBtn = consentForm.querySelector('button[type="submit"][name="action"][value="allow"]');
        if (allowBtn) {
          for (const cb of consentForm.querySelectorAll('input[type="checkbox"][name="row"]')) {
            cb.checked = true;
          }
          submitWith(consentForm, allowBtn);
          return { kind: "consent-allowed" };
        }
      }

      // 2. Account chooser: pick our DID, or "Use another account" if not listed.
      const selectForms = Array.from(document.querySelectorAll('form[action="/oauth/authorize/select"]'));
      if (selectForms.length > 0) {
        const targetDid = ${JSON.stringify(identity.did)};
        const matching = selectForms.find((f) => {
          const input = f.querySelector('input[name="did"]');
          return input && input.value === targetDid;
        });
        const chosen = matching || selectForms.find((f) => {
          const input = f.querySelector('input[name="did"]');
          return input && input.value === "";
        });
        if (chosen) {
          const btn = chosen.querySelector('button[type="submit"]');
          const chosenDid = chosen.querySelector('input[name="did"]')?.value ?? "";
          if (btn) {
            submitWith(chosen, btn);
            return { kind: "account-selected", did: chosenDid };
          }
        }
      }

      // 3. Sign-in form on /oauth/authorize (e.g. if PDS session expired).
      const signInForm = document.querySelector('form[action="/oauth/authorize/sign-in"]');
      if (signInForm) {
        const idInput = signInForm.querySelector('input[name="identifier"]');
        const pwInput = signInForm.querySelector('input[name="password"]');
        const btn = signInForm.querySelector('button[type="submit"][name="action"][value="sign-in"]');
        if (idInput && pwInput && btn) {
          idInput.value = ${JSON.stringify(identity.handle)};
          pwInput.value = ${JSON.stringify(password)};
          submitWith(signInForm, btn);
          return { kind: "sign-in-submitted" };
        }
      }

      return { kind: "unrecognized" };
    })()`,
  );
}

export interface AtprotoOAuthSessionHandle {
  identity: ResolvedAtprotoIdentity;
  dispose: () => void;
}

/**
 * Logs into the account's VLPDS, loads `targetUrl`, automatically completes
 * any VLPDS OAuth authorization prompts, and waits until the page lands back
 * on `targetUrl`'s origin/path before returning. Keeps the OAuth consent
 * watcher active until `dispose()` is called.
 */
export async function prepareTargetWithAtproto(
  targetWindow: BrowserWindow,
  targetUrlString: string,
  credentials: AtprotoCredentials,
): Promise<AtprotoOAuthSessionHandle> {
  const identity = await resolveAtprotoIdentity(credentials.handle);
  console.log(
    `[stream-website:atproto] resolved ${identity.handle} -> ${identity.did} (PDS ${identity.pdsUrl})`,
  );

  await ensurePdsLoggedIn(targetWindow, identity, credentials.password);

  const wc = targetWindow.webContents;
  const targetUrl = new URL(targetUrlString);
  let consecutivePdsActions = 0;
  let oauthInFlight = false;
  let settleTimer: ReturnType<typeof setTimeout> | null = null;
  let pathTimer: ReturnType<typeof setTimeout> | null = null;
  let overallTimer: ReturnType<typeof setTimeout> | null = null;
  let resolveReady: (() => void) | null = null;
  let rejectReady: ((err: Error) => void) | null = null;

  const finishReady = (err?: Error) => {
    if (settleTimer) {
      clearTimeout(settleTimer);
      settleTimer = null;
    }
    if (pathTimer) {
      clearTimeout(pathTimer);
      pathTimer = null;
    }
    if (overallTimer) {
      clearTimeout(overallTimer);
      overallTimer = null;
    }
    const res = resolveReady;
    const rej = rejectReady;
    resolveReady = null;
    rejectReady = null;
    if (err) {
      rej?.(err);
    } else {
      res?.();
    }
  };

  const checkReturnedToTarget = (urlString: string) => {
    if (!resolveReady || !oauthInFlight) return;
    let parsed: URL;
    try {
      parsed = new URL(urlString);
    } catch {
      return;
    }
    if (parsed.origin !== targetUrl.origin) return;

    if (parsed.pathname === targetUrl.pathname) {
      console.log(
        `[stream-website:atproto] OAuth complete, landed back on ${parsed.pathname}`,
      );
      oauthInFlight = false;
      consecutivePdsActions = 0;
      finishReady();
      return;
    }

    // Returned to target origin on a callback path (e.g. /app/login); give
    // the app a moment to exchange the OAuth code and replaceState back to
    // the target path.
    if (!pathTimer) {
      pathTimer = setTimeout(() => {
        console.log(
          `[stream-website:atproto] OAuth returned to ${wc.getURL()}, proceeding with capture`,
        );
        oauthInFlight = false;
        finishReady();
      }, OAUTH_RETURN_PATH_TIMEOUT_MS);
    }
  };

  const onStartNavigation = (
    _event: Electron.Event,
    urlString: string,
    isInPlace: boolean,
    isMainFrame: boolean,
  ) => {
    if (!isMainFrame || isInPlace) return;
    if (isPdsAuthorizeUrl(urlString, identity.pdsUrl)) {
      if (!oauthInFlight) {
        console.log(
          `[stream-website:atproto] OAuth redirect detected -> ${identity.pdsUrl}/oauth/authorize`,
        );
      }
      oauthInFlight = true;
      if (settleTimer) {
        clearTimeout(settleTimer);
        settleTimer = null;
      }
      if (pathTimer) {
        clearTimeout(pathTimer);
        pathTimer = null;
      }
    }
  };

  const onNavigateInPage = (
    _event: Electron.Event,
    urlString: string,
    isMainFrame: boolean,
  ) => {
    if (!isMainFrame) return;
    checkReturnedToTarget(urlString);
  };

  const onFinishLoad = () => {
    if (targetWindow.isDestroyed()) return;
    const currentUrl = wc.getURL();

    if (isPdsAuthorizeUrl(currentUrl, identity.pdsUrl)) {
      oauthInFlight = true;
      if (settleTimer) {
        clearTimeout(settleTimer);
        settleTimer = null;
      }
      consecutivePdsActions += 1;
      if (consecutivePdsActions > MAX_CONSECUTIVE_PDS_ACTIONS) {
        const err = new Error(
          `Exceeded ${MAX_CONSECUTIVE_PDS_ACTIONS} consecutive PDS OAuth steps; aborting to prevent redirect loop`,
        );
        console.error(`[stream-website:atproto] ${err.message}`);
        finishReady(err);
        return;
      }

      void advanceVlpdsAuthorizePage(wc, identity, credentials.password)
        .then((result) => {
          if (result.kind === "consent-allowed") {
            console.log(
              "[stream-website:atproto] approved OAuth consent prompt on PDS",
            );
          } else if (result.kind === "account-selected") {
            console.log(
              `[stream-website:atproto] selected account ${result.did || "(use another)"} on PDS`,
            );
          } else if (result.kind === "sign-in-submitted") {
            console.log(
              "[stream-website:atproto] submitted PDS sign-in during OAuth flow",
            );
          } else if (result.kind === "error") {
            const err = new Error(`PDS OAuth error: ${result.message}`);
            console.error(`[stream-website:atproto] ${err.message}`);
            finishReady(err);
          } else {
            console.warn(
              `[stream-website:atproto] unrecognized VLPDS authorize page at ${currentUrl}`,
            );
          }
        })
        .catch((err) => {
          const message = err instanceof Error ? err.message : String(err);
          console.error(
            `[stream-website:atproto] failed automating PDS authorize page: ${message}`,
          );
          finishReady(new Error(message));
        });
      return;
    }

    consecutivePdsActions = 0;
    checkReturnedToTarget(currentUrl);
  };

  wc.on("did-start-navigation", onStartNavigation);
  wc.on("did-navigate-in-page", onNavigateInPage);
  wc.on("did-finish-load", onFinishLoad);

  const dispose = () => {
    finishReady();
    if (!targetWindow.isDestroyed()) {
      wc.off("did-start-navigation", onStartNavigation);
      wc.off("did-navigate-in-page", onNavigateInPage);
      wc.off("did-finish-load", onFinishLoad);
    }
  };

  const readyPromise = new Promise<void>((resolve, reject) => {
    resolveReady = resolve;
    rejectReady = reject;
    overallTimer = setTimeout(() => {
      finishReady(
        new Error(
          `Timed out waiting for ATProto OAuth flow to return to ${targetUrl.origin}`,
        ),
      );
    }, OAUTH_ROUNDTRIP_TIMEOUT_MS);
  });

  console.log(`[stream-website] loading ${targetUrlString}`);
  try {
    await targetWindow.loadURL(targetUrlString);
  } catch (err) {
    const isAborted =
      typeof err === "object" &&
      err !== null &&
      (("code" in err && err.code === "ERR_ABORTED") ||
        ("errno" in err && err.errno === -3));
    if (!(oauthInFlight && isAborted)) {
      dispose();
      throw err;
    }
  }

  // If the page is already signed in (no OAuth redirect triggered), allow a
  // brief settle window for client-side OAuth initiation before proceeding.
  if (resolveReady && !oauthInFlight) {
    settleTimer = setTimeout(() => {
      if (!oauthInFlight) {
        finishReady();
      }
    }, OAUTH_SETTLE_WAIT_MS);
  }

  try {
    await readyPromise;
  } catch (err) {
    dispose();
    throw err;
  }

  return { identity, dispose };
}
