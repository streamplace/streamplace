import { place } from "streamplace";
import {
  ContentMetadataResult,
  useDID,
  useSetContentMetadata,
  useStreamplaceStore,
} from "./streamplace-store";
import { usePDSAgent } from "./xrpc";

export const useGetBroadcasterDID = () => {
  const pdsAgent = usePDSAgent();
  const did = useDID();
  const setBroadcasterDID = useStreamplaceStore(
    (state) => state.setBroadcasterDID,
  );
  const setServerDID = useStreamplaceStore((state) => state.setServerDID);
  return async () => {
    if (!pdsAgent || !did) {
      throw new Error("No PDS agent or DID available");
    }

    const result = await pdsAgent.client.call(
      place.stream.broadcast.getBroadcaster,
    );
    setBroadcasterDID(result.broadcaster);
    if (result.server) {
      setServerDID(result.server);
    } else {
      setServerDID(null);
    }
  };
};

function isRecordNotFoundError(error: unknown): boolean {
  const errAny = error as Record<string, any> | null | undefined;
  if (!errAny) return false;
  const nested =
    typeof errAny.error === "object" && errAny.error !== null
      ? (errAny.error as Record<string, any>)
      : null;
  const status: number | undefined = errAny.status ?? nested?.status;
  if (status && status >= 500) return false;
  const code: string | undefined =
    typeof errAny.error === "string"
      ? errAny.error
      : (nested?.data?.error ?? errAny.body?.error);
  if (code === "RecordNotFound" || status === 404) return true;
  const msg = [
    errAny.message,
    nested?.message,
    nested?.data?.error,
    nested?.data?.message,
    errAny.body?.message,
  ]
    .filter((s): s is string => typeof s === "string")
    .join(" ")
    .toLowerCase();
  return (
    msg.includes("recordnotfound") ||
    msg.includes("record not found") ||
    msg.includes("could not locate record") ||
    msg.includes("mst: not found")
  );
}

export const useSaveContentMetadata = () => {
  const pdsAgent = usePDSAgent();
  const did = useDID();
  const setContentMetadata = useSetContentMetadata();

  return async (metadataRecord: place.stream.metadata.configuration.Main) => {
    if (!pdsAgent || !did) {
      throw new Error("No PDS agent or DID available");
    }

    try {
      // Try to update existing record first
      const result = await pdsAgent.client.put(
        place.stream.metadata.configuration,
        metadataRecord,
        { repo: did as any, rkey: "self" },
      );

      const contentMetadata: ContentMetadataResult = {
        record: metadataRecord as any,
        uri: result.uri,
        cid: result.cid || "",
        rkey: "self",
      };

      setContentMetadata(contentMetadata);
      return contentMetadata;
    } catch (error) {
      // If record doesn't exist, create it
      if (isRecordNotFoundError(error)) {
        const createResult = await pdsAgent.client.create(
          place.stream.metadata.configuration,
          metadataRecord,
          { repo: did as any, rkey: "self" },
        );

        const contentMetadata: ContentMetadataResult = {
          record: metadataRecord as any,
          uri: createResult.uri,
          cid: createResult.cid || "",
          rkey: "self",
        };

        setContentMetadata(contentMetadata);
        return contentMetadata;
      }
      throw error;
    }
  };
};

// Simple get function
export const useGetContentMetadata = () => {
  const pdsAgent = usePDSAgent();
  const did = useDID();
  const setContentMetadata = useSetContentMetadata();

  return async (params?: { userDid?: string; rkey?: string }) => {
    if (!pdsAgent) {
      throw new Error("No PDS agent available");
    }

    const targetDid = params?.userDid || did;
    if (!targetDid) {
      throw new Error("No DID provided or user not authenticated");
    }

    try {
      const result = await pdsAgent.client.get(
        place.stream.metadata.configuration,
        {
          repo: targetDid as any,
          rkey: (params?.rkey || "self") as "self",
        },
      );

      const contentMetadata: ContentMetadataResult = {
        record: result.value,
        uri: result.uri,
        cid: result.cid || "",
      };

      setContentMetadata(contentMetadata);
      return contentMetadata;
    } catch (error) {
      if (isRecordNotFoundError(error)) {
        return null;
      }
      throw error;
    }
  };
};
