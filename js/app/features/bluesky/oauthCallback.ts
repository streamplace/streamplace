// Shared helpers for matching and deduplicating downstream OAuth callback URLs.

const SCHEME_RE = /^([a-zA-Z][a-zA-Z0-9+.-]*):([^?#]*)/;

function parseQueryParams(rawUrl: string): URLSearchParams | null {
  const queryStart = rawUrl.indexOf("?");
  if (queryStart === -1) {
    return null;
  }
  const hashStart = rawUrl.indexOf("#", queryStart);
  const query =
    hashStart === -1
      ? rawUrl.slice(queryStart + 1)
      : rawUrl.slice(queryStart + 1, hashStart);
  return new URLSearchParams(query);
}

export function getNativeOAuthRedirectUrl(
  scheme: string | string[] | undefined,
): string | undefined {
  const primary = Array.isArray(scheme) ? scheme[0] : scheme;
  return primary ? `${primary}:/` : undefined;
}

export function isOAuthCallbackURL(
  rawUrl: string,
  platformOS: string,
): boolean {
  const params = parseQueryParams(rawUrl);
  if (!params || (!params.has("code") && !params.has("error"))) {
    return false;
  }

  if (platformOS === "web") {
    try {
      const parsed = new URL(rawUrl);
      return parsed.pathname === "/login" || parsed.pathname === "/login/";
    } catch {
      return false;
    }
  }

  // Native callbacks only arrive on the app's custom URL scheme root
  // (`<scheme>:/?...` or `<scheme>://?...`). Parse directly because React
  // Native's built-in URL only extracts hostname/pathname for http(s).
  const match = SCHEME_RE.exec(rawUrl);
  if (!match) {
    return false;
  }
  const scheme = match[1].toLowerCase();
  if (scheme === "http" || scheme === "https") {
    return false;
  }
  const authorityAndPath = match[2];
  return (
    authorityAndPath === "" ||
    authorityAndPath === "/" ||
    authorityAndPath === "//" ||
    authorityAndPath === "///"
  );
}

// Returns a deduplication key for stateful OAuth callbacks so dual delivery
// (e.g. openAuthSessionAsync + Linking on Android) never consumes a code twice.
export function getOAuthCallbackKey(rawUrl: string): string | null {
  const params = parseQueryParams(rawUrl);
  if (!params) {
    return null;
  }
  const state = params.get("state");
  if (!state) {
    return null;
  }
  const code = params.get("code");
  if (code) {
    return `code:${state}:${code}`;
  }
  const error = params.get("error");
  if (error) {
    return `error:${state}:${error}`;
  }
  return null;
}
