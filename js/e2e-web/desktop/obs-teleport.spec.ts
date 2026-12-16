import { type APIRequestContext } from "@playwright/test";
import { spawn } from "node:child_process";
import { mkdir, readdir, stat, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { setTimeout } from "node:timers/promises";
import { expect, test } from "./fixture";
import { loginThroughSystemBrowser } from "./login";

const livestream = "place.stream.livestream";
const switchName = "Stop OBS after a teleport";

async function teleportAndWaitForEnd(request: APIRequestContext) {
  const repo = process.env.ACCOUNT_DID!;
  const pds = `${process.env.PDS_HTTP_URL}/xrpc`;
  const session = await request.post(
    `${pds}/com.atproto.server.createSession`,
    {
      data: { identifier: repo, password: process.env.ACCOUNT_PASSWORD },
    },
  );
  expect(session.ok(), await session.text()).toBe(true);
  const headers = {
    Authorization: `Bearer ${(await session.json()).accessJwt}`,
  };
  const create = async (
    collection: string,
    record: Record<string, unknown>,
  ) => {
    const response = await request.post(
      `${pds}/com.atproto.repo.createRecord`,
      {
        headers,
        data: { repo, collection, record: { $type: collection, ...record } },
      },
    );
    expect(response.ok(), await response.text()).toBe(true);
    return (await response.json()) as { uri: string; cid: string };
  };
  const now = new Date().toISOString();
  const origin = await create(livestream, {
    title: "Teleport from Desktop OBS",
    createdAt: now,
    lastSeenAt: now,
  });
  await create("place.stream.live.teleport", {
    streamer: process.env.UNRELATED_ACCOUNT_DID,
    startsAt: new Date(Date.now() + 1000).toISOString(),
    livestream: origin,
  });
  await expect
    .poll(async () => {
      const response = await request.get(`${pds}/com.atproto.repo.getRecord`, {
        params: {
          repo,
          collection: livestream,
          rkey: origin.uri.split("/").at(-1)!,
        },
      });
      expect(response.ok(), await response.text()).toBe(true);
      return (await response.json()).value;
    })
    .toMatchObject({ endedAt: expect.any(String), endedByTeleport: true });
}

for (const keepRecording of [true, false]) {
  test(`teleport stops real OBS and ${keepRecording ? "keeps" : "stops"} recording`, async ({
    desktop,
    request,
  }, info) => {
    test.skip(
      process.platform !== "linux",
      "Uses the Linux OBS runtime and config layout",
    );
    await loginThroughSystemBrowser(desktop);
    let page = desktop.page;
    const toggle = () => page.getByRole("switch", { name: switchName });
    await expect(toggle()).toBeChecked();
    if (keepRecording) {
      await toggle().click();
      await expect(toggle()).not.toBeChecked();
      page = await desktop.restart();
      await expect(toggle()).toBeVisible();
      await expect(toggle()).not.toBeChecked();
    }
    await toggle().screenshot({
      path: info.outputPath("obs-teleport-setting.png"),
    });

    const configHome = await desktop
      .electronApp()
      .evaluate(() => process.env.XDG_CONFIG_HOME!);
    const config = join(configHome, "obs-studio");
    const profile = join(config, "basic", "profiles", "Desktop");
    const recordings = join(dirname(configHome), "recordings");
    await mkdir(profile, { recursive: true });
    await mkdir(recordings);
    const scenes = join(config, "basic", "scenes");
    await mkdir(scenes, { recursive: true });
    // OBS ignores --startstreaming when it has to create a first-run scene.
    await writeFile(
      join(scenes, "Desktop.json"),
      JSON.stringify({
        name: "Desktop",
        current_scene: "Scene",
        current_program_scene: "Scene",
        sources: [{ name: "Scene", id: "scene", settings: { items: [] } }],
      }),
    );
    await writeFile(
      join(config, "global.ini"),
      [
        "[General]",
        "FirstRun=true",
        "[Basic]",
        "Profile=Desktop",
        "ProfileDir=Desktop",
        "SceneCollection=Desktop",
        "SceneCollectionFile=Desktop",
        "[BasicWindow]",
        "RecordWhenStreaming=true",
        `KeepRecordingWhenStreamStops=${keepRecording}`,
        "",
      ].join("\n"),
    );
    await writeFile(
      join(profile, "basic.ini"),
      [
        "[General]",
        "Name=Desktop",
        "[Video]",
        "BaseCX=640",
        "BaseCY=360",
        "OutputCX=640",
        "OutputCY=360",
        "[Output]",
        "Mode=Simple",
        "[SimpleOutput]",
        `FilePath=${recordings}`,
        "StreamEncoder=x264",
        "RecQuality=Stream",
        "",
      ].join("\n"),
    );
    await page
      .getByRole("button", { name: "Connect OBS", exact: true })
      .click();
    await expect(page.getByTestId("desktop-obs-connected")).toBeVisible();

    const obs = spawn(
      "obs",
      ["--multi", "--disable-shutdown-check", "--startstreaming"],
      {
        env: {
          ...process.env,
          XDG_CONFIG_HOME: configHome,
          LD_LIBRARY_PATH: "",
          LIBGL_ALWAYS_SOFTWARE: "1",
          // Keep the rtmp-services updater from replacing the fixture's service.
          https_proxy: "http://127.0.0.1:1",
        },
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    let log = "";
    for (const stream of [obs.stdout, obs.stderr]) {
      stream.setEncoding("utf8").on("data", (chunk) => {
        log += chunk;
      });
    }
    const { promise: exited, resolve: markExited } =
      Promise.withResolvers<void>();
    obs.once("close", markExited);
    obs.once("error", (error) => {
      log += String(error);
    });
    try {
      await expect.poll(() => log).toContain("==== Streaming Start");
      await expect.poll(() => log).toContain("==== Recording Start");
      if (keepRecording) {
        await teleportAndWaitForEnd(request);
        // Give both the local index and OBS's poller time to see the opted-out end.
        await setTimeout(4500);
        expect(log).not.toContain("==== Streaming Stop");
        await toggle().click();
        await expect(toggle()).toBeChecked();
        // Re-enabling must not replay the opted-out teleport.
        await setTimeout(3500);
        expect(log).not.toContain("==== Streaming Stop");
      }

      await teleportAndWaitForEnd(request);
      await expect.poll(() => log).toContain("==== Streaming Stop");
      if (keepRecording) {
        const [file] = await readdir(recordings);
        const recording = join(recordings, file);
        const bytesAtStop = (await stat(recording)).size;
        await expect
          .poll(async () => (await stat(recording)).size)
          .toBeGreaterThan(bytesAtStop);
        expect(log).not.toContain("==== Recording Stop");
      } else {
        await expect.poll(() => log).toContain("==== Recording Stop");
      }
    } finally {
      obs.kill("SIGKILL");
      await exited;
      await info.attach("OBS log", { body: log, contentType: "text/plain" });
    }
  });
}
