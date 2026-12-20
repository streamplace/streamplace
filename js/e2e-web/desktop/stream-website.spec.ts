import { once } from "node:events";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { expect, test } from "./fixture";

// Every frame differs and a tone plays, so both encoders get real input.
const PAGE = `<!doctype html><body style="margin:0"><canvas width="1280" height="720"></canvas><script>
const g = document.querySelector("canvas").getContext("2d");
let n = 0;
(function draw() {
  g.fillStyle = "hsl(" + (n++ % 360) + ",80%,50%)";
  g.fillRect(0, 0, 1280, 720);
  requestAnimationFrame(draw);
})();
const ctx = new AudioContext();
const tone = ctx.createOscillator();
tone.connect(ctx.destination);
tone.start();
</script></body>`;

type Segment = {
  record: {
    startTime: string;
    video: {
      codec: string;
      width: number;
      height: number;
      bframes?: boolean;
    }[];
    audio: { codec: string }[];
  };
};

// Linux-only like the rest of the Desktop suite; mobile has no --stream-website.
test("--stream-website pushes WebCodecs fMP4 through its node to the station", async ({
  desktop,
  request,
}) => {
  // The station lists only published segments, which need a livestream record.
  const repo = process.env.ACCOUNT_DID!;
  const pds = `${process.env.PDS_HTTP_URL}/xrpc`;
  const session = await request.post(
    `${pds}/com.atproto.server.createSession`,
    { data: { identifier: repo, password: process.env.ACCOUNT_PASSWORD } },
  );
  expect(session.ok(), await session.text()).toBe(true);
  const headers = {
    Authorization: `Bearer ${(await session.json()).accessJwt}`,
  };
  const collection = "place.stream.livestream";
  const now = new Date().toISOString();
  const created = await request.post(`${pds}/com.atproto.repo.createRecord`, {
    headers,
    data: {
      repo,
      collection,
      record: {
        $type: collection,
        title: "Desktop --stream-website",
        createdAt: now,
        lastSeenAt: now,
      },
    },
  });
  expect(created.ok(), await created.text()).toBe(true);
  const rkey = ((await created.json()) as { uri: string }).uri
    .split("/")
    .at(-1)!;
  const site = createServer((_req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end(PAGE);
  });
  try {
    site.listen(0, "127.0.0.1");
    await once(site, "listening");
    const startedAt = Date.now();
    const { port } = site.address() as AddressInfo;
    // The account isn't logged in to Desktop: its stream key alone authorizes the push.
    await desktop.streamWebsite([
      `http://127.0.0.1:${port}/`,
      "--stream-key",
      process.env.STREAM_KEY!,
      "--width",
      "1280",
      "--height",
      "720",
    ]);
    // The node signs what the encoders sent, as-is.
    await expect
      .poll(
        async () => {
          // Refused until the run's node is listening.
          const response = await request
            .get(`${desktop.nodeURL}/xrpc/place.stream.live.getSegments`, {
              params: { userDID: repo },
            })
            .catch(() => undefined);
          if (!response?.ok()) return response?.status();
          const { segments = [] } = (await response.json()) as {
            segments?: Segment[];
          };
          const fresh = segments.find(
            (s) => Date.parse(s.record.startTime) >= startedAt,
          );
          return (
            fresh && {
              video: fresh.record.video,
              audio: fresh.record.audio.map((a) => a.codec).sort(),
            }
          );
        },
        { timeout: 120_000 },
      )
      .toMatchObject({
        video: [{ codec: "h264", width: 1280, height: 720 }],
        audio: ["aac", "opus"],
      });
    // An anonymous viewer of the station finds the pushed stream live.
    const station = process.env.UPSTREAM_STATION_URL!;
    await expect
      .poll(
        async () => {
          const playlist = await request.get(
            `${station}/xrpc/place.stream.playback.getLivePlaylist`,
            { params: { streamer: repo }, ignoreHTTPSErrors: true },
          );
          const live = await request.get(
            `${station}/xrpc/place.stream.live.getLiveUsers`,
            { params: { limit: 50 }, ignoreHTTPSErrors: true },
          );
          return {
            playlist: playlist.status(),
            listed: (await live.text()).includes(repo),
          };
        },
        { timeout: 60_000 },
      )
      .toEqual({ playlist: 200, listed: true });
  } finally {
    site.close();
    await request.post(`${pds}/com.atproto.repo.deleteRecord`, {
      headers,
      data: { repo, collection, rkey },
    });
  }
});
