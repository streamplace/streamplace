import {
  Agent,
  AppBskyActorDefs,
  AppBskyFeedPost,
  AppBskyGraphBlock,
  BlobRef,
  ComAtprotoRepoListRecords,
  RichText,
} from "@atproto/api";
import { bytesToMultibase, Secp256k1Keypair } from "@atproto/crypto";
import { OAuthSession } from "@atproto/oauth-client";
import { storage } from "@streamplace/components";
import {
  formatHandle,
  formatHandleWithAt,
  isTerminalAuthError,
  isTerminalRestoreError,
} from "@streamplace/core";
import { Platform } from "react-native";
import { AppStore } from "store";
import { place, StreamplaceAgent } from "streamplace";
import clearQueryParams from "utils/clear-query-params";
import { StateCreator } from "zustand";
import { getOAuthCallbackKey } from "../../features/bluesky/oauthCallback";
import createOAuthClient from "../../features/bluesky/oauthClient";
import { OAuthClient } from "../../features/bluesky/oauthClientImport";
import { withoutBlueskyScopes } from "../../features/bluesky/scopes";
import { DID_KEY, STORED_KEY_KEY, StreamKey } from "./baseSlice";

type NewLivestream = {
  loading: boolean;
  error: string | null;
  record: place.stream.livestream.Main | null;
};

type LoginOptions = {
  blueskyPermissions?: boolean;
  // a sign-in provider on the entryway PDS (Apple, Google)
  provider?: string;
  // the entryway's email + password form
  screen?: "sign-in";
};

export interface BlueskySlice {
  authStatus: "start" | "loggedIn" | "loggedOut";
  oauthState: null | string;
  oauthSession?: null | OAuthSession;
  // granted OAuth scope of the current session (from /oauth/introspect);
  // null means unknown, which is treated as a full grant
  sessionScope: null | string;
  pdsAgent: null | StreamplaceAgent;
  anonPDSAgent: null | StreamplaceAgent;
  profiles: { [key: string]: AppBskyActorDefs.ProfileViewDetailed };
  profileCache: { [key: string]: AppBskyActorDefs.ProfileViewDetailed };
  client: null | OAuthClient;
  // the node the client was made for: authorization requests go there
  clientUrl: null | string;
  loginState: {
    loading: boolean;
    error: null | string;
  };
  pds: {
    url: string;
    loading: boolean;
    error: null | string;
  };
  newKey: null | StreamKey;
  storedKey: null | StreamKey;
  isDeletingKey: boolean;
  streamKeysResponse: {
    loading: boolean;
    error: null | string;
    records: null | ComAtprotoRepoListRecords.OutputSchema;
  };
  newLivestream: null | NewLivestream;
  chatProfile: {
    loading: boolean;
    error: null | string;
    profile: null | place.stream.chat.profile.Main;
  };
  serverSettings: null | place.stream.server.settings.Main;
  returnRoute: null | { name: string; params?: any };
  notification: {
    message: string;
    type: "error" | "success" | "info";
  } | null;
  // actions
  clearNotification: () => void;
  loadOAuthClient: () => Promise<void>;
  oauthError: (error: string, description: string) => void;
  login: (
    handle: string,
    openLoginLink: (url: string) => Promise<void>,
    options?: LoginOptions,
  ) => Promise<void>;
  // a pushed authorization request for identifier, as the URL to send the
  // user to; QR login keeps it and never sends them
  authorizeUrl: (identifier: string, options?: LoginOptions) => Promise<URL>;
  refreshSessionScope: () => Promise<void>;
  logout: () => Promise<void>;
  getProfile: (actor: string) => Promise<void>;
  // resolves false if the lookup failed, as opposed to finding nothing
  getProfiles: (actors: string[]) => Promise<boolean>;
  oauthCallback: (url: string) => Promise<void>;
  setReturnRoute: (route: { name: string; params?: any } | null) => void;
  showLoginModal: boolean;
  openLoginModal: (returnRoute?: { name: string; params?: any }) => void;
  closeLoginModal: () => void;
  showPdsModal: boolean;
  openPdsModal: () => void;
  closePdsModal: () => void;
  golivePost: (
    text: string,
    now: Date,
    thumbnail?: BlobRef,
  ) => Promise<{ uri: string; cid: string }>;
  createBlockRecord: (subjectDID: string) => Promise<void>;
  createStreamKeyRecord: (store: boolean) => Promise<void>;
  clearStreamKeyRecord: () => void;
  getStreamKeyRecords: () => Promise<void>;
  deleteStreamKeyRecord: (rkey: string) => Promise<void>;
  setPDS: (pds: string) => Promise<void>;
  createLivestreamRecord: (
    title: string,
    customThumbnail?: Blob,
    activity?: place.stream.livestream.Main["activity"],
    tags?: string[],
  ) => Promise<void>;
  updateLivestreamRecord: (
    title: string,
    livestream: any,
    activity?: place.stream.livestream.Main["activity"],
    tags?: string[],
  ) => Promise<void>;
  getChatProfileRecordFromPDS: () => Promise<void>;
  createChatProfileRecord: (
    red: number,
    green: number,
    blue: number,
  ) => Promise<void>;
  followUser: (subjectDID: string) => Promise<void>;
  unfollowUser: (subjectDID: string, followUri?: string) => Promise<void>;
  getServerSettingsFromPDS: () => Promise<void>;
  createServerSettingsRecord: (
    patch: Partial<Omit<place.stream.server.settings.Main, "$type">>,
  ) => Promise<void>;
}

const uploadThumbnail = async (
  handle: string,
  u: URL,
  pdsAgent: StreamplaceAgent,
  profile: AppBskyActorDefs.ProfileViewDetailed,
  customThumbnail?: Blob,
) => {
  if (customThumbnail) {
    let tries = 0;
    try {
      let thumbnail = await pdsAgent.uploadBlob(customThumbnail);

      while (
        thumbnail.data.blob.size === 0 &&
        customThumbnail.size !== 0 &&
        tries < 3
      ) {
        console.warn(
          "Reuploading blob as blob sizes don't match! Blob size recieved is",
          thumbnail.data.blob.size,
          "and sent blob size is",
          customThumbnail.size,
        );
        thumbnail = await pdsAgent.uploadBlob(customThumbnail);
      }

      if (tries === 3) {
        throw new Error("Could not successfully upload blob (tried thrice)");
      }

      if (thumbnail.success) {
        console.log("Successfully uploaded thumbnail");
        return thumbnail.data.blob;
      }
    } catch (e) {
      throw new Error("Error uploading thumbnail: " + e);
    }
  }
};

const handledOAuthCallbacks = new Set<string>();
let oauthCallbackInFlight = 0;
let oauthCallbackGeneration = 0;
let oauthSessionGeneration = 0;

const clearStoredOAuthDIDs = async () => {
  await storage.removeItem(DID_KEY);
  await storage.removeItem("@@atproto/oauth-client-browser(sub)");
  await storage.removeItem("@@atproto/oauth-client-react-native:did:(sub)");
};

const dropOAuthSession = async (
  set: (partial: Partial<BlueskySlice>) => void,
  get: () => AppStore,
  did?: string,
  options?: {
    revokeClient?: boolean;
    expectedGeneration?: number;
    expectedClient?: BlueskySlice["client"];
  },
) => {
  const revokeClient = options?.revokeClient ?? true;
  const gen = options?.expectedGeneration ?? oauthSessionGeneration;
  if (oauthCallbackInFlight > 0 || oauthSessionGeneration !== gen) {
    return;
  }
  const state = get() as BlueskySlice;
  if (
    options?.expectedClient &&
    state.client &&
    state.client !== options.expectedClient
  ) {
    return;
  }
  const currentDid = state.oauthSession?.did;
  if (did && currentDid && currentDid !== did) {
    return;
  }
  await clearStoredOAuthDIDs();
  await storage.removeItem(STORED_KEY_KEY);
  if (revokeClient && did && state.client) {
    await state.client.revoke(did).catch(() => {});
  }
  if (oauthCallbackInFlight > 0 || oauthSessionGeneration !== gen) {
    return;
  }
  set({
    oauthSession: null,
    pdsAgent: null,
    sessionScope: null,
    authStatus: "loggedOut",
  });
};

export const createBlueskySlice: StateCreator<
  AppStore,
  [],
  [],
  BlueskySlice
> = (set, get) => ({
  authStatus: "start",
  oauthState: null,
  oauthSession: undefined,
  sessionScope: null,
  pdsAgent: null,
  anonPDSAgent: null,
  profiles: {},
  profileCache: {},
  client: null,
  clientUrl: null,
  loginState: {
    loading: false,
    error: null,
  },
  pds: {
    url: "bsky.social",
    loading: false,
    error: null,
  },
  newKey: null,
  storedKey: null,
  isDeletingKey: false,
  streamKeysResponse: {
    loading: true,
    error: null,
    records: null,
  },
  newLivestream: null,
  chatProfile: {
    loading: false,
    error: null,
    profile: null,
  },
  serverSettings: null,
  returnRoute: null,
  showLoginModal: false,
  showPdsModal: false,
  notification: null,

  clearNotification: () => {
    clearQueryParams(["iss", "state", "code", "error", "error_description"]);
    set({ notification: null });
  },

  setReturnRoute: async (route: { name: string; params?: any } | null) => {
    console.log("setReturnRoute:", route);
    if (route) {
      await storage.setItem("returnRoute", JSON.stringify(route));
    } else {
      await storage.removeItem("returnRoute");
    }
    set({ returnRoute: route });
  },

  openLoginModal: async (returnRoute?: { name: string; params?: any }) => {
    console.log("openLoginModal with returnRoute:", returnRoute);
    if (returnRoute) {
      await storage.setItem("returnRoute", JSON.stringify(returnRoute));
    }
    set({ showLoginModal: true, returnRoute: returnRoute || null });
  },

  closeLoginModal: () => {
    console.log("closeLoginModal");
    set({ showLoginModal: false });
  },

  openPdsModal: () => {
    set({ showPdsModal: true });
  },

  closePdsModal: () => {
    set({ showPdsModal: false });
  },

  loadOAuthClient: async () => {
    if (oauthCallbackInFlight > 0) {
      return;
    }
    const callbackGen = oauthCallbackGeneration;
    set({ authStatus: "start" });
    try {
      console.log("loadOAuthClient");
      const streamplaceUrl = get().url;
      let client: OAuthClient | null = null;
      client = await createOAuthClient(streamplaceUrl, {
        onSessionDeleted: (sub) => {
          void dropOAuthSession(set, get, sub, {
            revokeClient: false,
            expectedClient: client,
          });
        },
      });
      const anonPDSAgent = new StreamplaceAgent(streamplaceUrl);
      const maybeDIDs = await Promise.all([
        storage.getItem(DID_KEY),
        storage.getItem("@@atproto/oauth-client-browser(sub)"),
        storage.getItem("@@atproto/oauth-client-react-native:did:(sub)"),
      ]);
      const did = maybeDIDs.find((d) => d !== null) || null;
      let session: OAuthSession | null = null;
      if (did) {
        try {
          session = await client.restore(did);
        } catch (e) {
          console.error("Error restoring session", e);
          if (!isTerminalRestoreError(e)) {
            // Keep DID_KEY intact on transient network/boot errors so retry succeeds.
            throw e;
          }
          // oh well, delete the session and start fresh
          await clearStoredOAuthDIDs();
          await client.revoke(did).catch(() => {});
        }
      }
      console.log("loadOAuthClient fulfilled", {
        client,
        session,
        anonPDSAgent,
      });
      console.log("session?", session);
      if (session) {
        oauthSessionGeneration++;
        storage.setItem(DID_KEY, session.did).catch((e) => {
          console.error("Error setting did", e);
        });
        set({
          client,
          clientUrl: streamplaceUrl,
          authStatus: "loggedIn",
          oauthSession: session,
          pdsAgent: new StreamplaceAgent(session),
          anonPDSAgent,
        });
        void (get() as BlueskySlice).refreshSessionScope();
      } else if (
        oauthCallbackInFlight === 0 &&
        oauthCallbackGeneration === callbackGen
      ) {
        set({
          oauthSession: session,
          authStatus: "loggedOut",
          client,
          clientUrl: streamplaceUrl,
          anonPDSAgent,
        });
      } else {
        set({ client, clientUrl: streamplaceUrl, anonPDSAgent });
      }
    } catch (error) {
      console.error("loadOAuthClient error", error);
    }
  },

  oauthError: (error: string, description: string) => {
    const message = description || error || "authentication failed";
    set({
      loginState: {
        loading: false,
        error: message,
      },
      authStatus: "loggedOut",
      notification: {
        message,
        type: "error",
      },
    });
  },

  refreshSessionScope: async () => {
    const session = (get() as BlueskySlice).oauthSession;
    if (!session) {
      set({ sessionScope: null });
      return;
    }
    const gen = oauthSessionGeneration;
    try {
      const res = await session.fetchHandler("/oauth/introspect", {
        method: "POST",
      });
      if (oauthSessionGeneration !== gen) {
        return;
      }
      if (res.status === 401) {
        await dropOAuthSession(set, get, session.did, {
          expectedGeneration: gen,
        });
        return;
      }
      if (!res.ok) {
        throw new Error(`introspection failed with status ${res.status}`);
      }
      const data = await res.json();
      if (oauthSessionGeneration !== gen) {
        return;
      }
      if (data?.active === false) {
        await dropOAuthSession(set, get, session.did, {
          expectedGeneration: gen,
        });
        return;
      }
      set({
        sessionScope: typeof data?.scope === "string" ? data.scope : null,
      });
    } catch (error) {
      if (oauthSessionGeneration !== gen) {
        return;
      }
      if (isTerminalAuthError(error)) {
        await dropOAuthSession(set, get, session.did, {
          expectedGeneration: gen,
        });
        return;
      }
      // older servers don't serve /oauth/introspect; treat scope as unknown
      console.error("failed to introspect oauth session", error);
      set({ sessionScope: null });
    }
  },

  login: async (
    handle: string,
    openLoginLink: (url: string) => Promise<void>,
    options?: LoginOptions,
  ) => {
    console.log("Logging in");
    set({
      loginState: {
        loading: true,
        error: null,
      },
      notification: null,
    });
    try {
      await (get() as BlueskySlice).loadOAuthClient();
      const u = await (get() as BlueskySlice).authorizeUrl(handle, options);
      // The node's OAuth proxy passes these on to the entryway PDS, as its
      // /oauth/federated/start?provider= and /oauth/authorize?screen=.
      // Appended by hand: React Native's URL repeats the whole query when
      // searchParams is touched.
      const extra = new URLSearchParams();
      if (options?.provider) extra.set("provider", options.provider);
      if (options?.screen) extra.set("screen", options.screen);
      let href = u.toString();
      if (extra.toString()) href += `&${extra.toString()}`;
      console.log("Opening link");
      await openLoginLink(href);
      if (Platform.OS === "web") {
        // Brief delay on web so the button doesn't flash back before navigation.
        await new Promise((resolve) => setTimeout(resolve, 5000));
      }
      set((s) => ({
        loginState: {
          ...s.loginState,
          loading: false,
        },
      }));
    } catch (error) {
      console.error("login rejected", error);
      set({
        loginState: {
          loading: false,
          error: error?.message ?? null,
        },
        notification: {
          message: error?.message || "unknown error",
          type: "error",
        },
      });
    }
  },

  authorizeUrl: async (identifier: string, options?: LoginOptions) => {
    // the client loaded at startup, unless the node has changed since:
    // reloading resets authStatus, which remounts the login form this is
    // called from
    const { client: current, clientUrl } = get() as BlueskySlice;
    if (!current || clientUrl !== get().url) {
      await (get() as BlueskySlice).loadOAuthClient();
    }
    const client = (get() as BlueskySlice).client;
    if (!client) {
      throw new Error("No client");
    }
    const authorizeOptions: { scope?: string } = {};
    if (options?.blueskyPermissions === false) {
      const fullScope = client.clientMetadata.scope;
      if (fullScope) {
        authorizeOptions.scope = withoutBlueskyScopes(fullScope);
      }
    }
    return await client.authorize(identifier, authorizeOptions);
  },

  logout: async () => {
    const state = get() as BlueskySlice;
    const session = state.oauthSession;
    oauthSessionGeneration++;
    await clearStoredOAuthDIDs();
    await storage.removeItem(STORED_KEY_KEY);
    set({
      oauthSession: null,
      pdsAgent: null,
      sessionScope: null,
      authStatus: "loggedOut",
    });
    if (session) {
      try {
        await session.signOut();
      } catch (e) {
        console.error("Remote session revocation failed", e);
      }
    }
  },

  getProfile: async (actor: string) => {
    const gen = oauthSessionGeneration;
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const result = await state.pdsAgent.getProfile({ actor });
      clearQueryParams();
      if (oauthSessionGeneration !== gen) {
        return;
      }
      set((s) => ({
        authStatus: "loggedIn",
        profiles: {
          ...(s as BlueskySlice).profiles,
          [actor]: result.data,
        },
      }));
    } catch (error) {
      clearQueryParams();
      if (isTerminalAuthError(error)) {
        await dropOAuthSession(set, get, actor, { expectedGeneration: gen });
        return;
      }
      console.error("getProfile error", error);
    }
  },

  getProfiles: async (actors: string[]) => {
    if (actors.length > 25) {
      throw Error("Requested too many actors! (max 25 actors)");
    }
    try {
      const bskyAgent = new Agent("https://public.api.bsky.app");
      const payload = await bskyAgent.getProfiles({ actors });
      let parsedProfiles = {};
      payload.data.profiles.forEach((p) => {
        parsedProfiles[p.did] = p;
      });
      // an unchanged cache must stay the same object, or every subscriber
      // re-renders for nothing
      if (Object.keys(parsedProfiles).length === 0) {
        return true;
      }
      set((s) => ({
        profileCache: {
          ...(s as BlueskySlice).profileCache,
          ...parsedProfiles,
        },
      }));
      return true;
    } catch (error) {
      console.error("getProfiles error", error);
      return false;
    }
  },

  oauthCallback: async (url: string) => {
    const callbackKey = getOAuthCallbackKey(url);
    if (callbackKey) {
      if (handledOAuthCallbacks.has(callbackKey)) {
        return;
      }
      handledOAuthCallbacks.add(callbackKey);
    }
    oauthCallbackGeneration++;
    oauthCallbackInFlight++;
    let callbackAttempted = false;
    set({
      authStatus: "start",
      notification: null,
      loginState: {
        loading: false,
        error: null,
      },
    });
    try {
      console.log("oauthCallback", url);
      if (!url.includes("?")) {
        throw new Error("No query params");
      }
      const params = new URLSearchParams(url.split("?")[1]);
      if (!(params.has("code") && params.has("state") && params.has("iss"))) {
        if (params.has("error")) {
          callbackAttempted = true;
          const blueskySlice = get() as BlueskySlice;
          blueskySlice.oauthError(
            params.get("error") ?? "",
            params.get("error_description") ?? "",
          );
        }
        throw new Error("Missing params, got: " + url);
      }
      const streamplaceUrl = get().url;
      let client: OAuthClient | null = null;
      client = await createOAuthClient(streamplaceUrl, {
        onSessionDeleted: (sub) => {
          void dropOAuthSession(set, get, sub, {
            revokeClient: false,
            expectedClient: client,
          });
        },
      });
      callbackAttempted = true;
      try {
        const ret = await client.callback(params);
        oauthSessionGeneration++;
        await storage.setItem(DID_KEY, ret.session.did);
        console.log("oauthCallback fulfilled", {
          session: ret.session,
          client,
        });
        set({
          client,
          clientUrl: streamplaceUrl,
          oauthSession: ret.session,
          pdsAgent: new StreamplaceAgent(ret.session),
          authStatus: "loggedIn",
          notification: null,
          loginState: {
            loading: false,
            error: null,
          },
        });
        void (get() as BlueskySlice).refreshSessionScope();
      } catch (e) {
        let message = e.message;
        let cause = e.cause;
        while (cause) {
          message = `${message}: ${cause.message}`;
          cause = cause.cause;
        }
        console.error("oauthCallback error", message);
        set({
          authStatus: "loggedOut",
          notification: {
            message,
            type: "error",
          },
        });
      }
    } catch (error) {
      if (callbackKey && !callbackAttempted) {
        handledOAuthCallbacks.delete(callbackKey);
      }
      console.error("oauthCallback rejected", error);
      const message = error?.message || "authentication failed";
      set({
        authStatus: "loggedOut",
        notification: {
          message,
          type: "error",
        },
      });
    } finally {
      oauthCallbackInFlight--;
    }
  },

  golivePost: async (text: string, now: Date, thumbnail?: BlobRef) => {
    const state = get() as BlueskySlice;
    if (!state.pdsAgent) {
      throw new Error("No agent");
    }
    const did = state.oauthSession?.did;
    if (!did) {
      throw new Error("No DID");
    }
    const profile = state.profiles[did];
    if (!profile) {
      throw new Error("No profile");
    }
    const streamplaceUrl = get().url;
    const u = new URL(streamplaceUrl);
    const params = new URLSearchParams({
      did: did,
      time: new Date().toISOString(),
    });

    const user = formatHandle(profile);
    const linkUrl = `${u.protocol}//${u.host}/${user}?${params.toString()}`;
    const prefix = `🔴 LIVE `;
    const textUrl = `${u.protocol}//${u.host}/${user}`;
    const suffix = ` ${text}`;
    const content = prefix + textUrl + suffix;

    const rt = new RichText({ text: content });
    rt.detectFacetsWithoutResolution();

    const record: AppBskyFeedPost.Record = {
      $type: "app.bsky.feed.post",
      text: content,
      "place.stream.livestream": {
        url: linkUrl,
        title: text,
      },
      facets: rt.facets,
      createdAt: now.toISOString(),
      langs: ["en"],
    };
    record.embed = {
      $type: "app.bsky.embed.external",
      external: {
        description: text,
        thumb: thumbnail,
        title: `${formatHandleWithAt(profile)} is 🔴LIVE on ${u.host}!`,
        uri: linkUrl,
      },
    };
    return await state.pdsAgent.post(record);
  },

  createBlockRecord: async (subjectDID: string) => {
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      const record: AppBskyGraphBlock.Record = {
        $type: "app.bsky.graph.block",
        subject: subjectDID,
        createdAt: new Date().toISOString(),
      };
      await state.pdsAgent.com.atproto.repo.createRecord({
        repo: did,
        collection: "app.bsky.graph.block",
        record,
      });
      console.log("createBlockRecord fulfilled");
    } catch (error) {
      console.error("createBlockRecord rejected", error);
    }
  },

  createStreamKeyRecord: async (store: boolean) => {
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      const keypair = await Secp256k1Keypair.create({ exportable: true });
      const exportedKey = await keypair.export();
      const didBytes = new TextEncoder().encode(did);
      const combinedKey = new Uint8Array([...exportedKey, ...didBytes]);
      const multibaseKey = bytesToMultibase(combinedKey, "base58btc");
      const newKey = {
        privateKey: multibaseKey,
        did: keypair.did(),
      };

      let platform: string = Platform.OS;

      if (Platform.OS === "web" && window && window.navigator) {
        let splitUA = window.navigator.userAgent
          .split(" ")
          .pop()
          ?.split("/")[0];
        if (splitUA) {
          platform = splitUA;
        }
      } else if (platform === "android") {
        platform = "Android";
      } else if (platform === "ios") {
        platform = "iOS";
      } else if (platform === "macos") {
        platform = "macOS";
      } else if (platform === "windows") {
        platform = "Windows";
      }

      const record: place.stream.key.Main = {
        $type: "place.stream.key",
        signingKey: keypair.did(),
        createdAt: new Date().toISOString(),
        createdBy: "Streamplace on " + platform,
      } as any;
      const { $type: _keyType, ...keyRecordInput } = record;
      await state.pdsAgent.client.create(place.stream.key, keyRecordInput);
      if (store) {
        await storage.setItem(STORED_KEY_KEY, JSON.stringify(newKey));
      }
      set({
        newKey: newKey,
        storedKey: store ? newKey : null,
      });
    } catch (error) {
      console.error("createStreamKeyRecord rejected", error);
    }
  },

  clearStreamKeyRecord: () => {
    set({ newKey: null });
  },

  getStreamKeyRecords: async () => {
    set({
      streamKeysResponse: {
        loading: true,
        error: null,
        records: null,
      },
    });
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      const result = await state.pdsAgent.client.list(place.stream.key, {
        repo: did as any,
        limit: 100,
      });
      console.log(result);
      set({
        streamKeysResponse: {
          loading: false,
          error: null,
          records: result as any,
        },
      });
    } catch (error) {
      console.error("listStreamKeyRecords rejected", error);
      set({
        streamKeysResponse: {
          loading: false,
          error: error?.message ?? null,
          records: null,
        },
      });
    }
  },

  deleteStreamKeyRecord: async (rkey: string) => {
    set({ isDeletingKey: true });
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      await state.pdsAgent.client.delete(place.stream.key, {
        rkey: rkey as any,
      });
      let records = state.streamKeysResponse.records
        ? state.streamKeysResponse.records.records.filter(
            (r) => r.uri.split("/").pop() !== rkey,
          )
        : [];
      set({
        isDeletingKey: false,
        streamKeysResponse: {
          ...state.streamKeysResponse,
          records: {
            ...state.streamKeysResponse.records!,
            records,
          },
        },
      });
    } catch (error) {
      console.error("deleteStreamKeyRecord rejected", error);
      set({ isDeletingKey: false });
    }
  },

  setPDS: async (pds: string) => {
    set({
      pds: {
        ...(get() as BlueskySlice).pds,
        loading: true,
      },
    });
    try {
      await storage.setItem("pdsURL", pds);
      console.log("setPDS fulfilled", pds);
      set({
        pds: {
          ...(get() as BlueskySlice).pds,
          loading: false,
          url: pds,
        },
      });
    } catch (error) {
      set({
        pds: {
          ...(get() as BlueskySlice).pds,
          loading: false,
          error: error?.message ?? null,
        },
      });
    }
  },

  createLivestreamRecord: async (
    title: string,
    customThumbnail?: Blob,
    activity?: place.stream.livestream.Main["activity"],
    tags?: string[],
  ) => {
    set({
      newLivestream: {
        loading: true,
        error: null,
        record: null,
      },
    });
    try {
      const now = new Date();
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }

      let thumbnail: BlobRef | undefined = undefined;
      const streamplaceUrl = get().url;
      const u = new URL(streamplaceUrl);

      if (customThumbnail) {
        try {
          thumbnail = await uploadThumbnail(
            profile.handle,
            u,
            state.pdsAgent,
            profile,
            customThumbnail,
          );
        } catch (e) {
          throw new Error(`Custom thumbnail upload failed ${e}`);
        }
      } else {
        let tries = 0;
        try {
          for (; tries < 3; tries++) {
            try {
              console.log(
                `Fetching thumbnail from ${u.protocol}//${u.host}/api/playback/${formatHandle(profile)}/stream.png`,
              );
              const thumbnailRes = await fetch(
                `${u.protocol}//${u.host}/api/playback/${formatHandle(profile)}/stream.png`,
              );
              if (!thumbnailRes.ok) {
                throw new Error(
                  `Failed to fetch thumbnail: ${thumbnailRes.status})`,
                );
              }
              const thumbnailBlob = await thumbnailRes.blob();
              console.log(thumbnailBlob);
              thumbnail = await uploadThumbnail(
                profile.handle,
                u,
                state.pdsAgent,
                profile,
                thumbnailBlob,
              );
            } catch (e) {
              console.warn(
                `Failed to fetch thumbnail, retrying (${tries + 1}/3): ${e}`,
              );
              await new Promise((resolve) => setTimeout(resolve, 2000));
              if (tries === 2) {
                throw new Error(
                  `Failed to fetch thumbnail after 3 tries: ${e}`,
                );
              }
            }
          }
        } catch (e) {
          throw new Error(`Thumbnail upload failed ${e}`);
        }
      }

      const newPost = await state.golivePost(title, now, thumbnail);

      if (!newPost?.uri || !newPost?.cid) {
        throw new Error(
          "Cannot read properties of undefined (reading 'uri' or 'cid')",
        );
      }

      const record: place.stream.livestream.Main = {
        $type: "place.stream.livestream",
        title: title,
        url: streamplaceUrl,
        createdAt: new Date().toISOString(),
        post: {
          uri: newPost.uri,
          cid: newPost.cid,
        },
        thumb: thumbnail,
        activity,
        tags: tags && tags.length > 0 ? tags : undefined,
      } as any;

      const { $type: _lsType, ...livestreamRecordInput } = record;
      await state.pdsAgent.client.create(
        place.stream.livestream,
        livestreamRecordInput,
      );
      set({
        newLivestream: {
          loading: false,
          error: null,
          record: record,
        },
      });
    } catch (error) {
      console.error("createLivestreamRecord rejected", error);
      set({
        newLivestream: {
          loading: false,
          error: error?.message ?? null,
          record: null,
        },
      });
    }
  },

  updateLivestreamRecord: async (
    title: string,
    livestream: any,
    activity?: place.stream.livestream.Main["activity"],
    tags?: string[],
  ) => {
    set({
      newLivestream: {
        loading: true,
        error: null,
        record: null,
      },
    });
    try {
      const now = new Date();
      const state = get() as BlueskySlice;

      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }

      let oldRecord = livestream;
      if (!oldRecord) {
        throw new Error("No latest record");
      }

      let rkey = oldRecord.uri.split("/").pop();
      let oldRecordValue: place.stream.livestream.Main = oldRecord.record;

      if (!rkey) {
        throw new Error("No rkey?");
      }

      console.log("Updating rkey", rkey);

      const streamplaceUrl = get().url;
      const record: place.stream.livestream.Main = {
        $type: "place.stream.livestream",
        title: title,
        url: streamplaceUrl,
        createdAt: new Date().toISOString(),
        post: oldRecordValue.post,
        activity,
        tags: tags && tags.length > 0 ? tags : undefined,
      } as any;

      const { $type: _lsType, ...livestreamRecordInput } = record;
      await state.pdsAgent.client.put(
        place.stream.livestream,
        livestreamRecordInput,
        { rkey: rkey as any },
      );
      set({
        newLivestream: {
          loading: false,
          error: null,
          record: record,
        },
      });
    } catch (error) {
      console.error("createLivestreamRecord rejected", error);
      set({
        newLivestream: {
          loading: false,
          error: error?.message ?? null,
          record: null,
        },
      });
    }
  },

  getChatProfileRecordFromPDS: async () => {
    set({
      chatProfile: {
        loading: true,
        error: null,
        profile: null,
      },
    });
    try {
      const state = get() as BlueskySlice;
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const res = await state.pdsAgent.client.get(place.stream.chat.profile);

      if (place.stream.chat.profile.$isTypeOf(res.value)) {
        set({
          chatProfile: {
            loading: false,
            error: null,
            profile: res.value,
          },
        });
      } else {
        console.log("not a record", res.value);
      }
    } catch (error) {
      console.error("getChatProfileRecordFromPDS error", error);
    }
  },

  createChatProfileRecord: async (red: number, green: number, blue: number) => {
    set({
      chatProfile: {
        loading: true,
        error: null,
        profile: null,
      },
    });
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }

      const existingProfile = (get() as BlueskySlice).chatProfile?.profile;
      const chatProfile: place.stream.chat.profile.Main = {
        ...existingProfile,
        $type: "place.stream.chat.profile",
        color: {
          red: red,
          green: green,
          blue: blue,
        },
      } as any;

      const { $type: _cpType, ...chatProfileInput } = chatProfile;
      await state.pdsAgent.client.put(
        place.stream.chat.profile,
        chatProfileInput,
      );
      set({
        chatProfile: {
          loading: false,
          error: null,
          profile: chatProfile,
        },
      });
    } catch (error) {
      console.error("createChatProfileRecord rejected", error);
      set({
        chatProfile: {
          loading: false,
          error: error?.message ?? null,
          profile: null,
        },
      });
    }
  },

  followUser: async (subjectDID: string) => {
    try {
      console.log("followUser pending");
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      await state.pdsAgent.follow(subjectDID);
      console.log("followUser fulfilled", { subjectDID });
    } catch (error) {
      console.error("followUser rejected", error);
    }
  },

  unfollowUser: async (subjectDID: string, followUri?: string) => {
    try {
      console.log("unfollowUser pending");
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }

      if (followUri) {
        await state.pdsAgent.deleteFollow(followUri);
      } else {
        const streamplaceUrl = get().url;
        const res = await fetch(
          `${streamplaceUrl}/xrpc/place.stream.graph.getFollowingUser?subjectDID=${encodeURIComponent(subjectDID)}&userDID=${encodeURIComponent(did)}`,
          {
            credentials: "include",
          },
        );
        const data = await res.json();

        if (!data.follow || !data.follow.uri) {
          throw new Error("Follow record not found");
        }

        await state.pdsAgent.deleteFollow(data.follow.uri);
      }

      console.log("unfollowUser fulfilled", { subjectDID });
    } catch (error) {
      console.error("unfollowUser rejected", error);
    }
  },

  getServerSettingsFromPDS: async () => {
    try {
      const state = get() as BlueskySlice;
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const streamplaceUrl = get().url;
      const u = new URL(streamplaceUrl);
      const res = await state.pdsAgent.client.get(
        place.stream.server.settings,
        {
          rkey: u.host,
        },
      );

      if (place.stream.server.settings.$isTypeOf(res.value)) {
        set({
          serverSettings: res.value as place.stream.server.settings.Main,
        });
      } else {
        console.log("not a record", res.value);
      }
    } catch (error) {
      console.error("getServerSettingsFromPDS rejected", error);
    }
  },

  createServerSettingsRecord: async (
    patch: Partial<Omit<place.stream.server.settings.Main, "$type">>,
  ) => {
    try {
      const state = get() as BlueskySlice;
      if (!state.pdsAgent) {
        throw new Error("No agent");
      }
      const did = state.oauthSession?.did;
      if (!did) {
        throw new Error("No DID");
      }
      const profile = state.profiles[did];
      if (!profile) {
        throw new Error("No profile");
      }
      const streamplaceUrl = get().url;
      const u = new URL(streamplaceUrl);
      // Merge the patch onto the current record so toggling one flag doesn't
      // clobber the others (the record holds several independent settings).
      const serverSettings: place.stream.server.settings.Main = {
        ...(state.serverSettings ?? {}),
        $type: "place.stream.server.settings",
        ...patch,
      } as any;

      const { $type: _ssType, ...serverSettingsInput } = serverSettings;
      await state.pdsAgent.client.put(
        place.stream.server.settings,
        serverSettingsInput,
        { rkey: u.host },
      );
      set({
        serverSettings: serverSettings,
      });
    } catch (error) {
      console.error("createServerSettingsRecord rejected", error);
    }
  },
});
