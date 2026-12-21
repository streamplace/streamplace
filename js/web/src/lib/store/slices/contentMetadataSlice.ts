import type { CaptionPolicy } from "@streamplace/core";
import { StateCreator } from "zustand";
import { getPDSServiceEndpoint, resolveDIDDocument } from "../../did";
import { AppStore } from "../index";

type ContentMetadataRead = {
  userDid: string;
  record: any | null;
  uri: string | null;
  cid: string | null | undefined;
};

export interface ContentMetadataSlice {
  creating: boolean;
  updating: boolean;
  error: string | null;
  lastCreatedRecord: any | null;
  // actions
  createContentMetadata: (params: {
    captionPolicy?: CaptionPolicy;
    contentWarnings?: string[];
    distributionPolicy?: {
      deleteAfter?: number;
      allowedBroadcasters?: string[];
    };
    contentRights?: {
      creator?: string;
      copyrightNotice?: string;
      copyrightYear?: number;
      license?: string;
      creditLine?: string;
    };
  }) => Promise<void>;
  updateContentMetadata: (params: {
    captionPolicy?: CaptionPolicy;
    livestreamRef?: { uri: string; cid: string };
    contentWarnings?: string[];
    distributionPolicy?: {
      deleteAfter?: number;
      allowedBroadcasters?: string[];
    };
    contentRights?: {
      creator?: string;
      copyrightNotice?: string;
      copyrightYear?: number;
      license?: string;
      creditLine?: string;
    };
  }) => Promise<void>;
  getContentMetadata: (params?: {
    userDid?: string;
    rkey?: string;
  }) => Promise<ContentMetadataRead | undefined>;
  clearError: () => void;
}

export const createContentMetadataSlice: StateCreator<
  AppStore,
  [],
  [],
  ContentMetadataSlice
> = (set, get) => ({
  creating: false,
  updating: false,
  error: null,
  lastCreatedRecord: null,

  createContentMetadata: async ({
    captionPolicy,
    contentWarnings = [],
    distributionPolicy = { deleteAfter: undefined },
    contentRights = {},
  }) => {
    set({ creating: true, error: null });
    try {
      const { pdsAgent, oauthSession } = get();
      if (!pdsAgent) {
        throw new Error("No agent");
      }

      const did = oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }

      const metadataRecord = {
        $type: "place.stream.metadata.configuration",
        createdAt: new Date().toISOString(),
        ...(captionPolicy && { captionPolicy }),
        ...(contentWarnings.length > 0 && {
          contentWarnings: { warnings: contentWarnings },
        }),
        ...((distributionPolicy.deleteAfter !== undefined ||
          (distributionPolicy.allowedBroadcasters &&
            distributionPolicy.allowedBroadcasters.length > 0)) && {
          distributionPolicy: {
            ...(distributionPolicy.deleteAfter !== undefined && {
              deleteAfter: distributionPolicy.deleteAfter,
            }),
            ...(distributionPolicy.allowedBroadcasters && {
              allowedBroadcasters: distributionPolicy.allowedBroadcasters,
            }),
          },
        }),
        ...(contentRights &&
          Object.keys(contentRights).length > 0 && {
            contentRights,
          }),
      };

      const result = await pdsAgent.com.atproto.repo.createRecord({
        repo: did,
        collection: "place.stream.metadata.configuration",
        rkey: "self",
        record: metadataRecord,
      });

      const rkey = result.data.uri.split("/").pop();

      set({
        creating: false,
        error: null,
        lastCreatedRecord: {
          record: metadataRecord,
          uri: result.data.uri,
          cid: result.data.cid,
          rkey,
        },
      });
    } catch (error: any) {
      set({
        creating: false,
        error: error?.message ?? "Failed to create content metadata",
      });
      throw error;
    }
  },

  updateContentMetadata: async ({
    captionPolicy,
    livestreamRef,
    contentWarnings,
    distributionPolicy,
    contentRights,
  }) => {
    set({ updating: true, error: null });
    try {
      const { pdsAgent, oauthSession } = get();
      if (!pdsAgent) {
        throw new Error("No agent");
      }

      const did = oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }

      let existingRecord: Record<string, unknown> | undefined;
      try {
        const result = await pdsAgent.com.atproto.repo.getRecord({
          repo: did,
          collection: "place.stream.metadata.configuration",
          rkey: "self",
        });
        existingRecord = result.data.value;
      } catch (error: any) {
        if (error?.error !== "RecordNotFound") {
          throw error;
        }
      }

      const metadataRecord: Record<string, unknown> = {
        ...existingRecord,
        $type: "place.stream.metadata.configuration",
        ...(livestreamRef && { livestreamRef }),
        ...(captionPolicy && { captionPolicy }),
        createdAt: new Date().toISOString(),
      };

      if (contentWarnings !== undefined) {
        if (contentWarnings.length > 0) {
          metadataRecord.contentWarnings = { warnings: contentWarnings };
        } else {
          delete metadataRecord.contentWarnings;
        }
      }

      if (distributionPolicy !== undefined) {
        const { deleteAfter, allowedBroadcasters } = distributionPolicy;
        const existingPolicy = existingRecord?.distributionPolicy as
          { allowGenAiTraining?: boolean } | undefined;
        if (
          deleteAfter !== undefined ||
          allowedBroadcasters?.length ||
          existingPolicy?.allowGenAiTraining !== undefined
        ) {
          metadataRecord.distributionPolicy = {
            ...(deleteAfter !== undefined && { deleteAfter }),
            ...(allowedBroadcasters && { allowedBroadcasters }),
            ...(existingPolicy?.allowGenAiTraining !== undefined && {
              allowGenAiTraining: existingPolicy.allowGenAiTraining,
            }),
          };
        } else {
          delete metadataRecord.distributionPolicy;
        }
      }

      if (contentRights !== undefined) {
        if (Object.keys(contentRights).length > 0) {
          metadataRecord.contentRights = contentRights;
        } else {
          delete metadataRecord.contentRights;
        }
      }

      const result = await pdsAgent.com.atproto.repo.putRecord({
        repo: did,
        collection: "place.stream.metadata.configuration",
        rkey: "self",
        record: metadataRecord,
      });

      set({
        updating: false,
        error: null,
        lastCreatedRecord: {
          record: metadataRecord,
          uri: result.data.uri,
          cid: result.data.cid,
        },
      });
    } catch (error: any) {
      set({
        updating: false,
        error: error?.message ?? "Failed to update content metadata",
      });
      throw error;
    }
  },

  getContentMetadata: async ({ userDid, rkey = "self" } = {}) => {
    set({ error: null });
    try {
      const { pdsAgent, oauthSession } = get();
      if (!pdsAgent) {
        throw new Error("No agent");
      }

      const targetDid = userDid || oauthSession?.did;
      if (!targetDid) {
        throw new Error("No DID provided or user not authenticated");
      }

      try {
        let targetPDS: string | null = null;
        try {
          const didDoc = await resolveDIDDocument(targetDid);
          targetPDS = getPDSServiceEndpoint(didDoc);
        } catch {
          // best-effort: fall through to default agent
        }

        let agent = pdsAgent;
        if (targetPDS && targetPDS !== (pdsAgent as any)?.host) {
          const { StreamplaceAgent } = await import("streamplace");
          agent = new StreamplaceAgent(targetPDS) as any;
        }

        const result = await agent.com.atproto.repo.getRecord({
          repo: targetDid,
          collection: "place.stream.metadata.configuration",
          rkey,
        });

        if (!result.success) {
          throw new Error("Failed to get content metadata record");
        }

        const metadata = {
          userDid: targetDid,
          record: result.data.value,
          uri: result.data.uri,
          cid: result.data.cid,
        };
        set({
          error: null,
          lastCreatedRecord: metadata,
        });
        return metadata;
      } catch (error: any) {
        if (error?.error === "RecordNotFound") {
          const metadata = {
            userDid: targetDid,
            record: null,
            uri: null,
            cid: null,
          };
          set({
            error: null,
            lastCreatedRecord: metadata,
          });
          return metadata;
        }
        throw error;
      }
    } catch (error: any) {
      set({
        error: error?.message ?? "Failed to get content metadata",
      });
    }
  },

  clearError: () => {
    set({ error: null });
  },
});
