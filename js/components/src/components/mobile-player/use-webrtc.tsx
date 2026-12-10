import {
  offerWithoutAV1,
  useSmoothAV1,
  type AudioTrackGroup,
} from "@streamplace/core";
import { useEffect, useRef, useState } from "react";
import * as sdpTransform from "sdp-transform";
import { place, StreamplaceAgent } from "streamplace";
import {
  PlayerStatus,
  useDID,
  useHandle,
  usePlayerStore,
  usePossiblyUnauthedPDSAgent,
  useStreamKey,
  useStreamplaceStore,
  type PlayerState,
} from "../..";
import { useLivestreamStoreOptional } from "../../livestream-store/use-store";
import { resolveWebRTCRendition } from "../../player-store/abr";
import {
  RTCPeerConnection,
  RTCRtpReceiver,
  RTCSessionDescription,
} from "./webrtc-primitives";

// The group of the audio track the node sends on an audio transceiver, from
// its answer: stems are "audio-g<group>" (see media.WebRTCPlayback2) and the
// full mix "audio". Undefined until the answer is set.
function transceiverGroup(
  pc: RTCPeerConnection,
  transceiver: RTCRtpTransceiver,
): AudioTrackGroup {
  const sdp = pc.remoteDescription?.sdp;
  if (!sdp || transceiver.mid === null) {
    return undefined;
  }
  const media = sdpTransform
    .parse(sdp)
    .media.find((m) => String(m.mid) === transceiver.mid);
  const track = media?.msid?.[0]?.appdata;
  if (track === "audio") {
    return null;
  }
  const stem = track?.match(/^audio-g(\d+)$/);
  return stem ? Number(stem[1]) : undefined;
}

export default function useWebRTC(
  streamer: string,
  rendition: string,
): [
  MediaStream | null,
  boolean,
  (MediaStreamTrack | undefined)[],
  AudioTrackGroup[],
  boolean,
] {
  const [mediaStream, setMediaStream] = useState<MediaStream | null>(null);
  // The received audio tracks by transceiver: the full mix, then each stem.
  const [audioTracks, setAudioTracks] = useState<
    (MediaStreamTrack | undefined)[]
  >([]);
  // Each audio transceiver's group, from the node's answer: the stems a
  // connection carries are fixed when it is answered, whatever the stream's
  // stems become later.
  const [audioGroups, setAudioGroups] = useState<AudioTrackGroup[]>([]);
  const [stuck, setStuck] = useState<boolean>(false);
  // Whether this connection has received video frames: playing (above) also
  // counts audio, which flows without a picture.
  const [videoFrames, setVideoFrames] = useState<boolean>(false);
  const setStatus = usePlayerStore((x) => x.setStatus);
  const setElsewhere = usePlayerStore((x) => x.setPlaybackStartedElsewhere);
  const playbackSession = usePlayerStore((x) => x.playbackSession);
  // Read when a connection fails; not a reason to reconnect.
  const sessionActions =
    useRef<PlayerState["playbackSessionActions"]>(undefined);
  sessionActions.current = usePlayerStore((x) => x.playbackSessionActions);
  let agent = usePossiblyUnauthedPDSAgent();
  const myDID = useDID();
  const myHandle = useHandle();
  const playbackWorkerUrl = useStreamplaceStore(
    (state) => state.playbackWorkerUrl,
  );
  const isOwnStream = !!(
    myDID &&
    (streamer === myDID || streamer === myHandle)
  );
  // The streamer's owner session opens their pre-live stream; a new one
  // means a new connection.
  const sid = isOwnStream ? playbackSession : undefined;
  const videos = useLivestreamStoreOptional((x) => x.segment?.video);
  const liveRenditions = useLivestreamStoreOptional((x) => x.renditions);
  const allowHighQuality = usePlayerStore((x) => x.allowHighQuality);
  // The stream's video tracks, the source first: the node sends the source
  // when the offer lists its codec, else the H.264 fallback. A connection is
  // made again if this device turns out not to take the AV1 source, or if
  // auto playback caps a >1080p60 source to a lower/fallback rendition.
  const smoothAV1 = useSmoothAV1(videos);
  const { rendition: targetRendition, allowAV1 } = resolveWebRTCRendition({
    selectedRendition: rendition,
    allowHighQuality,
    smoothAV1,
    videos,
    liveRenditions,
  });
  const lastChange = useRef<number>(0);

  useEffect(() => {
    if (!agent) {
      return;
    }
    setVideoFrames(false);
    const peerConnection = new RTCPeerConnection({
      bundlePolicy: "max-bundle",
    });
    const videoTransceiver = peerConnection.addTransceiver("video", {
      direction: "recvonly",
    });
    if (!allowAV1) {
      offerWithoutAV1(videoTransceiver, RTCRtpReceiver);
    }
    // The node sends the full mix on the first audio transceiver and up to
    // two stems on the others.
    const audioTransceivers = [0, 1, 2].map(() =>
      peerConnection.addTransceiver("audio", {
        direction: "recvonly",
      }),
    );
    const received: (MediaStreamTrack | undefined)[] = [];
    // The first transceiver always carries the full mix; the others' groups
    // come from the answer, which react-native-webrtc may set only after
    // firing the track events, so they are read again once it is stable.
    const syncGroups = () =>
      setAudioGroups(
        audioTransceivers.map((t, i) =>
          i === 0 ? null : transceiverGroup(peerConnection, t),
        ),
      );
    peerConnection.addEventListener("signalingstatechange", () => {
      if (peerConnection.signalingState === "stable") {
        syncGroups();
      }
    });
    peerConnection.addEventListener("track", (event) => {
      const track = event.track;
      if (!track) {
        return;
      }
      const i = audioTransceivers.findIndex(
        (t) => t.receiver.track?.id === track.id,
      );
      if (i >= 0) {
        received[i] = track;
      }
      // Keep the stream the video and full mix arrive on: a transceiver the
      // node leaves unused fires a track event too, with no stream (Chrome) or
      // a stream of its own (Firefox), which has no video.
      const nodeStream =
        i === 0 || track.id === videoTransceiver.receiver.track?.id;
      if (nodeStream && event.streams[0]) {
        setMediaStream(event.streams[0]);
      }
      // A fresh array for every track, so consumers that also read the
      // stream's tracks catch up with each arrival.
      setAudioTracks([...received]);
      syncGroups();
    });
    peerConnection.addEventListener("connectionstatechange", () => {
      console.log("connection state change", peerConnection.connectionState);
      if (
        peerConnection.connectionState === "closed" ||
        peerConnection.connectionState === "failed" ||
        peerConnection.connectionState === "disconnected"
      ) {
        console.log("setting stuck to true", peerConnection.connectionState);
        setStuck(true);
      }
      if (peerConnection.connectionState !== "connected") {
        return;
      }
    });
    peerConnection.addEventListener("negotiationneeded", () => {
      negotiateConnectionWithClientOffer(
        peerConnection,
        streamer,
        undefined,
        agent,
        isOwnStream,
        playbackWorkerUrl,
        targetRendition,
        sid,
      ).catch((e) => {
        if (peerConnection.connectionState === "closed") return;
        const name = sessionError(e);
        if (name === "PlaybackStartedElsewhere") setElsewhere(true);
        // A rejected (e.g. IP-changed) session: replace it, rate-limited.
        else if (name === "InvalidSession") sessionActions.current?.remint();
        else console.error("webrtc negotiation failed", e);
      });
    });

    // The last progress seen on each inbound stream, by stats id: with
    // several audio tracks, one shared value flips between them forever.
    const lastProgress = new Map<string, number>();

    const handle = setInterval(async () => {
      const stats = await peerConnection.getStats();
      stats.forEach((stat) => {
        if (stat.type !== "inbound-rtp") {
          return;
        }
        const mediaType = stat.mediaType /* web */ ?? stat.kind; /* native */
        const progress =
          mediaType === "audio"
            ? stat.lastPacketReceivedTimestamp
            : mediaType === "video"
              ? stat.framesReceived
              : undefined;
        if (
          progress === undefined ||
          (lastProgress.get(stat.id) ?? 0) === progress
        ) {
          return;
        }
        lastProgress.set(stat.id, progress);
        lastChange.current = Date.now();
        setStatus(PlayerStatus.PLAYING);
        setStuck(false);
        if (mediaType === "video") {
          setVideoFrames(true);
        }
      });
      if (Date.now() - lastChange.current > 2000) {
        setStuck(true);
      }
    }, 200);

    return () => {
      clearInterval(handle);
      peerConnection.close();
    };
  }, [
    streamer,
    agent,
    isOwnStream,
    playbackWorkerUrl,
    targetRendition,
    allowAV1,
    sid,
  ]);
  return [mediaStream, stuck, audioTracks, audioGroups, videoFrames];
}

/**
 * Performs the actual SDP exchange.
 *
 * 1. Constructs the client's SDP offer
 * 2. Sends the SDP offer to the server,
 * 3. Awaits the server's offer.
 *
 * SDP describes what kind of media we can send and how the server and client communicate.
 *
 * https://developer.mozilla.org/en-US/docs/Glossary/SDP
 * https://www.ietf.org/archive/id/draft-ietf-wish-whip-01.html#name-protocol-operation
 */
export async function negotiateConnectionWithClientOffer(
  peerConnection: RTCPeerConnection,
  streamer: string,
  bearerToken?: string,
  agent?: StreamplaceAgent,
  isOwnStream?: boolean,
  playbackWorkerUrl?: string | null,
  rendition?: string,
  sid?: string,
) {
  /** https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/createOffer */
  const offer = await peerConnection.createOffer({
    offerToReceiveAudio: true,
    offerToReceiveVideo: true,
  });
  if (!offer.sdp) {
    throw Error("no SDP in offer");
  }

  const newSDP = forceStereoAudio(offer.sdp);

  offer.sdp = newSDP;
  /** https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/setLocalDescription */
  await peerConnection.setLocalDescription(offer);

  /** Wait for ICE gathering to complete */
  let ofr = await waitToCompleteICEGathering(peerConnection);
  if (!ofr) {
    throw Error("failed to gather ICE candidates for offer");
  }

  /**
   * As long as the connection is open, attempt to...
   */
  while (peerConnection.connectionState !== "closed") {
    try {
      /**
       * This response contains the server's SDP offer.
       * This specifies how the client should communicate,
       * and what kind of media client and server have negotiated to exchange.
       */
      let response = await postSDPOffer(
        streamer,
        ofr.sdp,
        bearerToken,
        agent,
        isOwnStream,
        playbackWorkerUrl,
        rendition,
        sid,
      );
      let text = new TextDecoder().decode(response);
      if ((peerConnection.connectionState as string) === "closed") {
        return;
      }
      await peerConnection.setRemoteDescription(
        new RTCSessionDescription({ type: "answer", sdp: text }),
      );
      return "https://stream.place/example";
    } catch (e) {
      // A refused session fails the same way on every retry.
      if (sessionError(e)) throw e;
      console.error(`posting sdp offer failed: ${e}`);
    }

    /** Limit reconnection attempts to at-most once every 5 seconds */
    await new Promise((r) => setTimeout(r, 5000));
  }
}

// The XRPC error name when the node refused the owner session.
function sessionError(e: unknown) {
  const name = (e as { error?: string } | null)?.error;
  return name === "PlaybackStartedElsewhere" || name === "InvalidSession"
    ? name
    : undefined;
}

export async function negotiateIngestConnectionWithClientOffer(
  peerConnection: RTCPeerConnection,
  endpoint: string,
  bearerToken: string,
) {
  /** https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/createOffer */
  const offer = await peerConnection.createOffer({
    offerToReceiveAudio: true,
    offerToReceiveVideo: true,
  });
  if (!offer.sdp) {
    throw Error("no SDP in offer");
  }

  const newSDP = forceStereoAudio(offer.sdp);

  offer.sdp = newSDP;
  /** https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/setLocalDescription */
  await peerConnection.setLocalDescription(offer);

  /** Wait for ICE gathering to complete */
  let ofr = await waitToCompleteICEGathering(peerConnection);
  if (!ofr) {
    throw Error("failed to gather ICE candidates for offer");
  }

  /**
   * As long as the connection is open, attempt to...
   */
  while (peerConnection.connectionState !== "closed") {
    try {
      /**
       * This response contains the server's SDP offer.
       * This specifies how the client should communicate,
       * and what kind of media client and server have negotiated to exchange.
       */
      let response = await postSDPIngestOffer(endpoint, ofr.sdp, bearerToken);

      if (response.status === 201) {
        if ((peerConnection.connectionState as string) === "closed") {
          return;
        }
        await peerConnection.setRemoteDescription(
          new RTCSessionDescription({
            type: "answer",
            sdp: await response.text(),
          }),
        );
        return "https://stream.place/example";
      } else {
        console.error(await response.text());
      }
    } catch (e) {
      console.error(`posting sdp offer failed: ${e}`);
    }

    /** Limit reconnection attempts to at-most once every 5 seconds */
    await new Promise((r) => setTimeout(r, 5000));
  }
}

async function getPlaybackServerAgent(
  agent: StreamplaceAgent,
  streamer: string,
  playbackWorkerUrl?: string | null,
): Promise<StreamplaceAgent> {
  if (!playbackWorkerUrl) {
    return agent;
  }

  try {
    const lookupAgent = new StreamplaceAgent(playbackWorkerUrl);
    const res = await lookupAgent.client.call(
      place.stream.playback.getPlaybackServer,
      { stream: streamer },
    );
    if (res.servers.length > 0) {
      const serverUrl = res.servers[0];
      console.log(`Using playback server: ${serverUrl}`);
      return new StreamplaceAgent(serverUrl);
    }
  } catch (e) {
    console.error("getPlaybackServer failed, using default agent:", e);
  }
  return agent;
}

async function postSDPOffer(
  streamer: string,
  data: string,
  bearerToken?: string,
  agent?: StreamplaceAgent,
  isOwnStream?: boolean,
  playbackWorkerUrl?: string | null,
  rendition?: string,
  sid?: string,
) {
  if (!agent) {
    throw new Error("No agent found");
  }
  // Own stream: use the authenticated PDS agent directly (needed for
  // unpublished stream preview). Otherwise, look up a playback server
  // and use an anonymous agent for it.
  const playbackAgent = isOwnStream
    ? agent
    : await getPlaybackServerAgent(agent, streamer, playbackWorkerUrl);
  return await playbackAgent.client.call(
    place.stream.playback.whep,
    data as any,
    {
      params: {
        rendition: rendition || "source",
        streamer: streamer,
        ...(sid ? { sid } : {}),
      },
    },
  );
}

async function postSDPIngestOffer(
  endpoint: string,
  data: string,
  bearerToken: string,
) {
  return await fetch(endpoint, {
    method: "POST",
    mode: "cors",
    headers: {
      "content-type": "application/sdp",
      ...(bearerToken ? { Authorization: `Bearer ${bearerToken}` } : {}),
    },
    body: data,
  });
}

/**
 * Receives an RTCPeerConnection and waits until
 * the connection is initialized or a timeout passes.
 *
 * https://www.ietf.org/archive/id/draft-ietf-wish-whip-01.html#section-4.1
 * https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/iceGatheringState
 * https://developer.mozilla.org/en-US/docs/Web/API/RTCPeerConnection/icegatheringstatechange_event
 */
async function waitToCompleteICEGathering(peerConnection: RTCPeerConnection) {
  return new Promise<RTCSessionDescription | null>((resolve) => {
    /** Wait at most 1 second for ICE gathering. */
    setTimeout(function () {
      if (peerConnection.connectionState === "closed") {
        return;
      }
      resolve(peerConnection.localDescription);
    }, 1000);
    peerConnection.addEventListener("icegatheringstatechange", (ev) => {
      if (peerConnection.iceGatheringState === "complete") {
        resolve(peerConnection.localDescription);
      }
    });
  });
}

export function useWebRTCIngest({
  endpoint,
}: {
  endpoint: string;
}): [MediaStream | null, (mediaStream: MediaStream | null) => void] {
  const [mediaStream, setMediaStream] = useState<MediaStream | null>(null);
  const ingestConnectionState = usePlayerStore((x) => x.ingestConnectionState);
  const setIngestConnectionState = usePlayerStore(
    (x) => x.setIngestConnectionState,
  );
  const storedKey = useStreamKey();
  useEffect(() => {
    if (storedKey?.error) {
      console.error("error creating stream key", storedKey.error);
    }
  }, [storedKey?.error]);
  const [peerConnection, setPeerConnection] =
    useState<RTCPeerConnection | null>(null);

  const videoTransceiver = useRef<RTCRtpTransceiver | null>(null);
  const audioTransceiver = useRef<RTCRtpTransceiver | null>(null);

  const [retryTime, setRetryTime] = useState<number>(0);
  const ingestLive = usePlayerStore((x) => x.ingestLive);

  // "Outer loop": when we need a new peer connection, this sets that up
  useEffect(() => {
    if (!storedKey) {
      return;
    }
    if (!ingestLive) {
      return;
    }
    const peerConnection = new RTCPeerConnection({
      bundlePolicy: "max-bundle",
    });

    videoTransceiver.current = peerConnection.addTransceiver("video", {
      direction: "sendonly",
    });
    audioTransceiver.current = peerConnection.addTransceiver("audio", {
      direction: "sendonly",
    });

    peerConnection.addEventListener("connectionstatechange", (ev) => {
      setIngestConnectionState(peerConnection.connectionState);
      console.log("connection state change", peerConnection.connectionState);
      if (peerConnection.connectionState === "failed") {
        setRetryTime(Date.now());
      }
    });
    peerConnection.addEventListener("negotiationneeded", (ev) => {
      if (!storedKey?.streamKey?.privateKey) {
        throw new Error("no private key found");
      }
      negotiateIngestConnectionWithClientOffer(
        peerConnection,
        endpoint,
        storedKey.streamKey?.privateKey,
      );
    });

    peerConnection.addEventListener("track", (ev) => {
      console.log(
        `got peerconnection track with ${ev.track.kind}`,
        ev.track.id,
      );
      // console.log(ev);
    });

    setPeerConnection(peerConnection);

    return () => {
      peerConnection.close();
    };
  }, [endpoint, storedKey.streamKey?.privateKey, retryTime, ingestLive]);

  // "Inner loop": when our tracks change, we update the transceivers
  useEffect(() => {
    if (!mediaStream) {
      return;
    }
    if (!peerConnection) {
      return;
    }
    if (!ingestLive) {
      return;
    }
    for (const track of mediaStream.getTracks()) {
      console.log(
        "adding track",
        track.kind,
        track.label,
        track.enabled,
        track.readyState,
      );
      if (track.kind === "video") {
        videoTransceiver.current?.sender?.replaceTrack(track);
      } else if (track.kind === "audio") {
        audioTransceiver.current?.sender?.replaceTrack(track);
      }
    }
  }, [peerConnection, mediaStream, ingestLive]);

  return [mediaStream, setMediaStream];
}

export function forceStereoAudio(sdp: string): string {
  const parsedSDP = sdpTransform.parse(sdp);
  const audioMedia = parsedSDP.media.find((m) => m.type === "audio");
  if (!audioMedia) {
    throw Error("no audio media in SDP");
  }
  const opusCodec = audioMedia.rtp.find((c) => c.codec === "opus");
  if (!opusCodec) {
    throw Error("no opus codec in SDP");
  }
  const opusFMTP = audioMedia.fmtp.find((c) => c.payload === opusCodec.payload);
  if (!opusFMTP) {
    throw Error("no opus fmtp in SDP");
  }
  const opusParams = sdpTransform.parseParams(opusFMTP.config);
  opusParams.stereo = 1;
  const newParams = Object.entries(opusParams)
    .map(([k, v]) => `${k}=${v}`)
    .join(";");
  opusFMTP.config = newParams;
  return sdpTransform.write(parsedSDP);
}
