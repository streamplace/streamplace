// Shared helpers for matching and deduplicating downstream OAuth callback URLs.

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
  let parsed: URL;
  try {
    parsed = new URL(rawUrl);
  } catch {
    return false;
  }

  if (!parsed.searchParams.has("code") && !parsed.searchParams.has("error")) {
    return false;
  }

  if (platformOS === "web") {
    return parsed.pathname === "/login" || parsed.pathname === "/login/";
  }

  // Native callbacks only arrive on the app's custom URL scheme root
  // (`<scheme>:/?...` or `<scheme>://?...`), never on HTTP(S) universal links
  // such as `/oauth/return` or `/api/app-return`.
  if (parsed.protocol === "http:" || parsed.protocol === "https:") {
    return false;
  }
  return (
    parsed.hostname === "" &&
    (parsed.pathname === "" || parsed.pathname === "/")
  );
}

// Returns a deduplication key for stateful OAuth callbacks so dual delivery
// (e.g. openAuthSessionAsync + Linking on Android) never consumes a code twice.
export function getOAuthCallbackKey(rawUrl: string): string | null {
  const query = rawUrl.includes("?") ? rawUrl.split("?")[1] : "";
  const params = new URLSearchParams(query);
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
