const TERMINAL_OAUTH_ERROR_NAMES: Record<string, true> = {
  TokenRefreshError: true,
  TokenRevokedError: true,
  TokenInvalidError: true,
  AuthMethodUnsatisfiableError: true,
};

type OAuthErrorLike = {
  name?: string;
  status?: number;
  error?: string;
  message?: string;
  cause?: unknown;
};

// Returns true when an error from an authenticated request means the OAuth
// session itself is dead/revoked and must be dropped rather than retried.
export function isTerminalAuthError(
  err: unknown,
  seen = new Set<unknown>(),
): boolean {
  if (!err || typeof err !== "object" || seen.has(err)) return false;
  seen.add(err);
  const e = err as OAuthErrorLike;
  if (e.name && TERMINAL_OAUTH_ERROR_NAMES[e.name]) {
    return true;
  }
  if (e.status === 401) {
    return true;
  }
  if (e.status === 400 && e.error === "invalid_grant") {
    return true;
  }
  if (e.cause && isTerminalAuthError(e.cause, seen)) {
    return true;
  }
  return false;
}

// Transient network/timeout/5xx errors during boot shouldn't wipe a stored
// session, whereas 4xx/token errors mean the stored session cannot be restored.
export function isTerminalRestoreError(
  err: unknown,
  seen = new Set<unknown>(),
): boolean {
  if (!err || typeof err !== "object") return true;
  if (seen.has(err)) return true;
  seen.add(err);
  if (isTerminalAuthError(err)) {
    return true;
  }
  const e = err as OAuthErrorLike;
  if (typeof e.status === "number") {
    return (
      e.status >= 400 && e.status < 500 && e.status !== 408 && e.status !== 429
    );
  }
  if (
    e.name === "AbortError" ||
    e.name === "TimeoutError" ||
    e.name === "FetchRequestError" ||
    (err instanceof TypeError &&
      /fetch|network|load failed/i.test(e.message ?? ""))
  ) {
    return false;
  }
  if (e.cause && !isTerminalRestoreError(e.cause, seen)) {
    return false;
  }
  return true;
}
