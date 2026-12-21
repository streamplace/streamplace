import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";
import { signIn } from "./pds";

// Native counterpart: .maestro/logged-in/teleport-dashboard.yaml.
const node = process.env.SERVER_HTTPS_URL;
const targetDid = process.env.PRELIVE_ACCOUNT_DID;
const targetHandle = process.env.PRELIVE_ACCOUNT_HANDLE;
const pds = `${process.env.PDS_HTTP_URL}/xrpc`;
const title = "Teleport dashboard destination";
const collection = "place.stream.livestream";

test.skip(
  !node || !targetDid || !targetHandle,
  "needs the HTTPS harness and its pre-live account",
);

for (const beta of [false, true]) {
  test(`teleport from the ${beta ? "Vite" : "Expo"} dashboard`, async ({
    page,
    request,
  }, info) => {
    const session = await request.post(
      `${pds}/com.atproto.server.createSession`,
      {
        data: {
          identifier: targetDid,
          password: process.env.PRELIVE_ACCOUNT_PASSWORD,
        },
      },
    );
    expect(session.ok(), await session.text()).toBe(true);
    const headers = {
      Authorization: `Bearer ${(await session.json()).accessJwt}`,
    };
    const createdAt = new Date().toISOString();
    const record = {
      $type: collection,
      title,
      createdAt,
      lastSeenAt: createdAt,
    };
    const publish = (value: typeof record & { endedAt?: string }) =>
      request.post(`${pds}/com.atproto.repo.putRecord`, {
        headers,
        data: {
          repo: targetDid,
          collection,
          rkey: "3m22222222222",
          record: value,
        },
      });
    const published = await publish(record);
    expect(published.ok(), await published.text()).toBe(true);

    const account = beta ? null : await signIn(request);
    try {
      await loginThroughPds(page);
      await expect
        .poll(async () => {
          const result = await request.get(
            "/xrpc/place.stream.live.getLiveUsers?limit=50",
          );
          expect(result.ok(), await result.text()).toBe(true);
          const { streams = [] } = await result.json();
          return streams.map(
            (stream: { author: { did: string } }) => stream.author.did,
          );
        })
        .toContain(targetDid);

      if (beta) {
        await page
          .context()
          .addCookies([{ name: "sp_web_beta", value: "1", url: node! }]);
      }
      const dashboard = `${node}${beta ? "/dashboard" : "/live"}`;
      await page.goto(dashboard);
      const end = page.getByRole("button", {
        name: "End Livestream",
        exact: true,
      });
      await expect(end).toBeEnabled();

      const pinnedCard = page.getByTestId("dashboard-pinned-comment");
      if (account) {
        const createdAt = new Date().toISOString();
        const message = await account.create("place.stream.chat.message", {
          text: "Please check the schedule in the stream description. ".repeat(
            7,
          ),
          streamer: process.env.ACCOUNT_DID,
          createdAt,
        });
        await account.create("place.stream.chat.pinnedRecord", {
          pinnedMessage: message.uri,
          pinnedBy: process.env.ACCOUNT_DID,
          createdAt,
        });
        await expect(pinnedCard).toBeVisible();
      }

      await page.getByRole("button", { name: "Teleport", exact: true }).click();

      await expect(
        page.getByText("Teleport to another live streamer"),
      ).toBeVisible();
      const search = page.getByPlaceholder("Search by handle or title");
      const destination = page.getByText(`@${targetHandle}`, { exact: true });
      await expect(destination).toBeVisible();
      await search.fill("no-such-destination");
      await expect(destination).toBeHidden();
      await expect(
        page.getByText("No matching live streamers found."),
      ).toBeVisible();
      await search.fill(` @${targetHandle!.slice(0, -4).toUpperCase()}`);
      await destination.click();
      await page.screenshot({ path: info.outputPath("picker.png") });

      const submit = beta
        ? page
            .getByRole("dialog")
            .getByRole("button", { name: "Teleport", exact: true })
        : page.getByTestId("teleport-submit");
      const [response] = await Promise.all([
        page.waitForResponse(
          (res) =>
            new URL(res.url()).pathname ===
              "/xrpc/com.atproto.repo.createRecord" &&
            res
              .request()
              .postData()
              ?.includes('"place.stream.live.teleport"') === true,
        ),
        submit.click(),
      ]);
      expect(response.ok(), await response.text()).toBe(true);
      const { record: departure } = response.request().postDataJSON();
      expect(departure.streamer).toBe(targetDid);
      expect(departure.livestream.uri).toContain(
        `at://${process.env.ACCOUNT_DID}/${collection}/`,
      );

      const countdown = page.getByText(/^Teleporting to /);
      await expect(countdown).toBeVisible({ timeout: 8_000 });
      expect([
        `Teleporting to @${targetHandle}`,
        `Teleporting to ${targetDid}`,
      ]).toContain(await countdown.textContent());
      if (account) {
        const pin = (await pinnedCard.boundingBox())!;
        const teleportCard = page.getByTestId("teleport-notification");
        await expect
          .poll(async () => (await teleportCard.boundingBox())?.y)
          .toBeGreaterThanOrEqual(pin.y + pin.height);
      }
      await page.screenshot({ path: info.outputPath("departure.png") });
      const [cancelled] = await Promise.all([
        page.waitForResponse(
          (res) =>
            new URL(res.url()).pathname ===
              "/xrpc/com.atproto.repo.deleteRecord" &&
            res
              .request()
              .postData()
              ?.includes('"place.stream.live.teleport"') === true,
        ),
        page.getByRole("button", { name: "Cancel", exact: true }).click(),
      ]);
      expect(cancelled.ok(), await cancelled.text()).toBe(true);
      await expect(countdown).toBeHidden();
      await expect(page).toHaveURL(dashboard);
      await expect(end).toBeEnabled();
    } finally {
      const ended = await publish({
        ...record,
        endedAt: new Date().toISOString(),
      });
      expect(ended.ok(), await ended.text()).toBe(true);
      await account?.cleanup();
    }
  });
}
