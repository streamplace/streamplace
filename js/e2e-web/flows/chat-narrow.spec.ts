import { expect, test } from "@playwright/test";
import { loginThroughPds } from "./login";

// A narrow, portrait window stacks the video above the chat; the composer
// there must accept and send a message. Native counterpart: chat-submit.yaml.
const HTTPS_URL = process.env.SERVER_HTTPS_URL;

test.skip(!HTTPS_URL, "harness started without its HTTPS hostnames");

test("chat-narrow: send chat with the video stacked above it", async ({
  page,
}) => {
  await loginThroughPds(page);
  await page.setViewportSize({ width: 400, height: 800 });

  await page.goto(`${HTTPS_URL}/`);
  await page.getByTestId("home-stream-card").first().click();
  await expect(
    page.getByText("Now streaming - e2e test stream").first(),
  ).toBeVisible({ timeout: 30_000 });

  const chatInput = page.getByPlaceholder("Type a message...");
  await expect(chatInput).toBeInViewport({ ratio: 1 });
  const message = `narrow chat ${Date.now()}`;
  await chatInput.click();
  await chatInput.pressSequentially(message);
  await page.getByTestId("chat-send").click();
  await expect(page.getByText(message).first()).toBeVisible({
    timeout: 15_000,
  });
});
