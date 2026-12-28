import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";
import { signIn } from "./pds";
import { openSocket } from "./websocket";

// Native counterpart: .maestro/logged-in/chat-pin.yaml.
const node = process.env.SERVER_HTTPS_URL;
const did = process.env.ACCOUNT_DID!;
const pinCollection = "place.stream.chat.pinnedRecord";

test.skip(!node, "needs the HTTPS harness for dashboard login");

test("the live dashboard keeps an existing pin when returning from chat", async ({
  page,
  request,
}) => {
  // Use the compact dashboard, which opens chat on a separate screen.
  await page.setViewportSize({ width: 900, height: 850 });
  await loginThroughPds(page);
  const account = await signIn(request);
  const socket = await openSocket();
  try {
    const text = `Dashboard pin ${Date.now()}`;
    const createdAt = new Date().toISOString();
    const message = await account.create("place.stream.chat.message", {
      text,
      streamer: did,
      createdAt,
    });
    const pin = await account.create(pinCollection, {
      pinnedMessage: message.uri,
      pinnedBy: did,
      createdAt,
    });
    await socket.frame(
      "indexed pin",
      (frame) =>
        frame.$type === "place.stream.chat.defs#pinnedRecordView" &&
        frame.message?.record?.text === text,
    );

    await page.goto(`${node}/live`);
    const goToChat = page.getByText("Go to chat", { exact: true });
    const banner = page.getByTestId("dashboard-pinned-comment");
    await expect(banner).toContainText(text);
    await goToChat.click();
    await expect(page).toHaveURL(/\/chat-popout\//);
    await expect(
      page.getByTestId("chat-list").getByText(text, { exact: true }),
    ).toBeVisible();
    await page.goBack();
    await expect(goToChat).toBeVisible();
    await expect(banner).toBeVisible();
    await expect(banner).toContainText(text);
    await account.remove(pinCollection, pin.uri);
    await expect(banner).toBeHidden();
  } finally {
    socket.close();
    await account.cleanup();
  }
});
