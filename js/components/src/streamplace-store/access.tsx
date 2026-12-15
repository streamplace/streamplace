import { useCallback, useEffect } from "react";
import { place } from "streamplace";
import {
  getStreamplaceStoreFromContext,
  useStreamplaceStore,
} from "./streamplace-store";
import { usePossiblyUnauthedPDSAgent } from "./xrpc";

export interface AccessStatus {
  did?: string;
  roles: string[];
  policy: Record<string, string>;
  space?: string;
  storedSession?: boolean;
}

const OPEN_ACCESS_STATUS: AccessStatus = { roles: [], policy: {} };

function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (err && typeof err === "object" && "message" in err) {
    if (typeof err.message === "string") return err.message;
  }
  return String(err);
}

function isMethodMissing(err: unknown): boolean {
  if (!err || typeof err !== "object") return false;
  const status =
    "status" in err
      ? err.status
      : "statusCode" in err
        ? err.statusCode
        : undefined;
  if (status === 404 || status === 501) return true;
  const errCode = "error" in err ? String(err.error ?? "") : "";
  const msg = "message" in err ? String(err.message ?? "") : "";
  return /MethodNotImplemented|not implemented|not found|unknown method/i.test(
    `${errCode} ${msg}`,
  );
}

// Fetches place.stream.access.getStatus for the current caller (or anonymously).
export function useFetchAccessStatus() {
  const agent = usePossiblyUnauthedPDSAgent();
  const store = getStreamplaceStoreFromContext();

  return useCallback(async () => {
    try {
      if (!agent) {
        throw new Error("Streamplace agent not available");
      }
      const res = await agent.client.call(place.stream.access.getStatus, {});
      const policy: Record<string, string> = {};
      for (const entry of res.policy?.roles ?? []) {
        policy[entry.role] = entry.mode;
      }
      store.setState({
        accessStatus: {
          did: res.did,
          roles: [...(res.roles ?? [])],
          policy,
          space: res.space,
          storedSession: res.storedSession,
        },
        accessStatusLoaded: true,
        accessStatusError: null,
      });
    } catch (err: unknown) {
      console.error("Failed to fetch access status:", err);
      if (isMethodMissing(err)) {
        store.setState({
          accessStatus: OPEN_ACCESS_STATUS,
          accessStatusLoaded: true,
          accessStatusError: null,
        });
        return;
      }
      store.setState({
        accessStatusLoaded: false,
        accessStatusError: errorMessage(err),
      });
    }
  }, [agent, store]);
}

// Fetches access status at boot and whenever the authenticated DID or node URL changes.
export function useAccessStatusAutoFetch() {
  const fetchAccessStatus = useFetchAccessStatus();
  const store = getStreamplaceStoreFromContext();
  const oauthSession = useStreamplaceStore((s) => s.oauthSession);
  const url = useStreamplaceStore((s) => s.url);
  const did = oauthSession?.did;

  useEffect(() => {
    const { accessStatus, accessStatusLoaded } = store.getState();
    if (accessStatusLoaded && accessStatus?.did !== did) {
      store.setState({ accessStatusLoaded: false });
    }
    fetchAccessStatus();
  }, [did, url, fetchAccessStatus, store]);
}

export const useAccessStatus = () => useStreamplaceStore((s) => s.accessStatus);

export const useAccessStatusLoaded = () =>
  useStreamplaceStore((s) => {
    if (!s.accessStatusLoaded || !s.accessStatus) return false;
    return (
      (s.accessStatus.did ?? undefined) === (s.oauthSession?.did ?? undefined)
    );
  });

export const useAccessStatusError = () =>
  useStreamplaceStore((s) => s.accessStatusError);

// Whether the caller holds role. Admin implies every other role.
export function useHasRole(role: string): boolean {
  return useStreamplaceStore((s) => {
    const roles = s.accessStatus?.roles;
    if (!roles) return false;
    return roles.includes(role) || roles.includes("admin");
  });
}

export const useIsAdmin = () =>
  useStreamplaceStore((s) => {
    const roles = s.accessStatus?.roles;
    if (roles && roles.includes("admin")) return true;
    const did = s.oauthSession?.did;
    return !!did && s.adminDIDs.includes(did);
  });
