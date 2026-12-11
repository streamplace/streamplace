import { describe, expect, it } from "vitest";
import { isTerminalAuthError, isTerminalRestoreError } from "./oauth-errors";

describe("isTerminalAuthError", () => {
  it("flags OAuth terminal error classes directly and when wrapped as cause", () => {
    for (const name of [
      "TokenRefreshError",
      "TokenRevokedError",
      "TokenInvalidError",
      "AuthMethodUnsatisfiableError",
    ]) {
      const inner = Object.assign(new Error("session dead"), { name });
      expect(isTerminalAuthError(inner)).toBe(true);
      // XRPCError.from wraps fetchHandler errors with status=1 and cause=err.
      const wrapped = Object.assign(new Error("wrapped"), {
        status: 1,
        cause: inner,
      });
      expect(isTerminalAuthError(wrapped)).toBe(true);
    }
  });

  it("flags 401 and 400 invalid_grant, but not transient or non-auth errors", () => {
    expect(isTerminalAuthError({ status: 401 })).toBe(true);
    expect(isTerminalAuthError({ status: 400, error: "invalid_grant" })).toBe(
      true,
    );
    expect(isTerminalAuthError({ status: 400, error: "InvalidRequest" })).toBe(
      false,
    );
    expect(isTerminalAuthError({ status: 429 })).toBe(false);
    expect(isTerminalAuthError({ status: 500 })).toBe(false);
    expect(isTerminalAuthError({ status: 503 })).toBe(false);
    expect(isTerminalAuthError(new TypeError("Failed to fetch"))).toBe(false);
  });
});

describe("isTerminalRestoreError", () => {
  it("keeps stored sessions on transient network, timeout, 429, and 5xx errors", () => {
    expect(isTerminalRestoreError(new TypeError("Failed to fetch"))).toBe(
      false,
    );
    expect(isTerminalRestoreError(new TypeError("Load failed"))).toBe(false);
    expect(
      isTerminalRestoreError(
        Object.assign(new Error("aborted"), { name: "AbortError" }),
      ),
    ).toBe(false);
    expect(
      isTerminalRestoreError(
        Object.assign(new Error("timeout"), { name: "TimeoutError" }),
      ),
    ).toBe(false);
    expect(
      isTerminalRestoreError(
        Object.assign(new Error("net"), { name: "FetchRequestError" }),
      ),
    ).toBe(false);
    expect(
      isTerminalRestoreError(
        new Error("resolve failed", {
          cause: new TypeError("Failed to fetch"),
        }),
      ),
    ).toBe(false);
    expect(isTerminalRestoreError({ status: 408 })).toBe(false);
    expect(isTerminalRestoreError({ status: 429 })).toBe(false);
    expect(isTerminalRestoreError({ status: 500 })).toBe(false);
    expect(isTerminalRestoreError({ status: 502 })).toBe(false);
  });

  it("drops stored sessions on 4xx and terminal OAuth errors", () => {
    expect(isTerminalRestoreError({ status: 400 })).toBe(true);
    expect(isTerminalRestoreError({ status: 401 })).toBe(true);
    expect(isTerminalRestoreError({ status: 403 })).toBe(true);
    expect(
      isTerminalRestoreError(
        Object.assign(new Error("revoked"), { name: "TokenRefreshError" }),
      ),
    ).toBe(true);
    expect(isTerminalRestoreError(new Error("corrupt storage"))).toBe(true);
  });
});
