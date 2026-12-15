import assert from "node:assert/strict";
import { writeSync } from "node:fs";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const { E2E_IOS_DEVICE: device, SAFARIDRIVER_PORT: port } = process.env;
assert(device && port);

const endpoint = `http://localhost:${port}`;
const elementKey = "element-6066-11e4-a52e-4f735466cecf";
class WebDriverError extends Error {
  readonly code: string;

  constructor(code: string, message: string) {
    super(message);
    this.code = code;
  }
}

async function command<T>(path: string, body?: object, method?: string) {
  const verb = method ?? (body ? "POST" : "GET");
  let response: Response;
  try {
    response = await fetch(`${endpoint}${path}`, {
      method: verb,
      headers: body ? { "content-type": "application/json" } : undefined,
      body: body ? JSON.stringify(body) : undefined,
      signal: AbortSignal.timeout(100_000),
    });
  } catch (error) {
    throw new Error(`${verb} ${path} failed`, { cause: error });
  }
  const { value } = await response.json();
  if (!response.ok) {
    throw new WebDriverError(value.error, `${path}: ${value.message}`);
  }
  return value as T;
}

async function until<T>(
  description: string,
  check: () => Promise<T | false>,
  timeout = 120_000,
): Promise<T> {
  const deadline = performance.now() + timeout;
  do {
    const result = await check();
    if (result !== false) return result;
    await delay(200);
  } while (performance.now() < deadline);
  throw new Error(`Timed out waiting for ${description}`);
}

async function openSession() {
  let startupError: unknown;
  try {
    await until("SafariDriver HTTP listener", async () => {
      try {
        const response = await fetch(`${endpoint}/status`, {
          signal: AbortSignal.timeout(5000),
        });
        if (response.ok) return true;
        startupError = new Error(
          `GET /status returned HTTP ${response.status}`,
        );
      } catch (error) {
        startupError = error;
      }
      return false;
    });
  } catch (error) {
    throw new Error(String(error), { cause: startupError });
  }
  const { sessionId, capabilities } = await createSession().catch(
    (error: unknown) => {
      if (
        !(error instanceof WebDriverError) ||
        error.code !== "session not created" ||
        !error.message.includes(
          "timed out while connecting to a Safari instance",
        )
      ) {
        throw error;
      }
      // The automation window may finish starting after SafariDriver's deadline.
      console.warn(`${error.message}; retrying the Safari handshake once`);
      return createSession();
    },
  );
  assert.equal(capabilities["safari:deviceUDID"], device);
  console.error(`Safari ${capabilities.browserVersion} on iPhone ${device}`);
  return sessionId;
}

async function createSession() {
  return command<{
    sessionId: string;
    capabilities: Record<string, unknown>;
  }>("/session", {
    capabilities: {
      alwaysMatch: {
        browserName: "Safari",
        platformName: "iOS",
        // Let the UI assertions determine readiness, not the cold page load.
        pageLoadStrategy: "none",
        "safari:useSimulator": true,
        "safari:deviceUDID": device,
      },
    },
  });
}

if (process.argv[2] === "--open") {
  writeSync(process.stdout.fd, await openSession());
  process.exit(0);
}

const {
  ACCOUNT_DID: did,
  ACCOUNT_HANDLE: handle,
  ACCOUNT_PASSWORD: password,
  SERVER_HTTPS_URL: station,
  PDS_HTTPS_URL: pds,
  E2E_ARTIFACTS: artifacts,
  SAFARI_SESSION_ID: sessionId,
} = process.env;
assert(did && handle && password && station && pds);
assert(artifacts && sessionId);
const session = `/session/${sessionId}`;
const send = <T,>(path: string, body?: object) =>
  command<T>(`${session}${path}`, body);
const go = (url: string) => send("/url", { url });
const url = () => send<string>("/url");

async function find(selector: string) {
  try {
    const element = await send<Record<typeof elementKey, string>>("/element", {
      using: selector.startsWith("//") ? "xpath" : "css selector",
      value: selector,
    });
    // SafariDriver does not implement the legacy /displayed endpoint.
    const shown = await send<boolean>("/execute/sync", {
      script: `const el = arguments[0];
        return el.getClientRects().length > 0 &&
          getComputedStyle(el).visibility === "visible";`,
      args: [element],
    });
    return shown ? `/element/${element[elementKey]}` : false;
  } catch (error) {
    if (
      error instanceof WebDriverError &&
      ["no such element", "stale element reference"].includes(error.code)
    ) {
      return false;
    }
    throw error;
  }
}

const visible = (selector: string) => until(selector, () => find(selector));
const elementArgument = (path: string) => ({
  [elementKey]: path.slice("/element/".length),
});
// Exercise the rendered controls without SafariDriver's unreliable touch synthesis.
const activate = (element: string) =>
  send("/execute/sync", {
    script: "arguments[0].click();",
    args: [elementArgument(element)],
  });
const fill = async (selector: string, value: string) => {
  const element = await visible(selector);
  // WebKit #322938: iOS Send Keys can report success without inserting text.
  // Insert through the editor so React receives the browser's input event.
  const inserted = await send<boolean>("/execute/sync", {
    script: `const [el, value] = arguments;
      el.focus();
      const inserted = document.execCommand("insertText", false, value);
      el.blur();
      return inserted && el.value === value;`,
    args: [elementArgument(element), value],
  });
  assert(inserted, `Safari did not fill ${selector}`);
};
const id = (name: string) => `[data-testid="${name}"]`;
const text = (value: string) => `//*[text()=${JSON.stringify(value)}]`;
const input = (name: string) => `input${id(name)}, ${id(name)} input`;
const button = (...labels: string[]) => {
  const label =
    "translate(normalize-space(.), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')";
  return `//button[${labels.map((value) => `${label}='${value}'`).join(" or ")}]`;
};

try {
  // The bundled Expo web app defaults to its own origin.
  console.log("Signing in through the fixture PDS");
  await go(`${station}/login`);
  await fill(input("login-handle"), handle);
  // iOS 26 Simulator WebKit can deadlock reusing a suspended service worker after the cross-origin PDS return.
  await send("/execute/async", {
    script: `const done = arguments[0];
      if (!("serviceWorker" in navigator)) return done(0);
      navigator.serviceWorker.getRegistrations()
        .then((regs) => Promise.all(regs.map((r) => r.unregister())))
        .then((res) => done(res.length), () => done(-1));`,
    args: [],
  });
  await activate(await visible(id("login-submit")));
  await until("PDS sign-in page", async () => {
    const current = new URL(await url());
    if (current.origin === station && current.searchParams.has("error")) {
      throw new Error(
        `OAuth authorization failed: ${current.searchParams.get("error_description") ?? current.searchParams.get("error")}`,
      );
    }
    return current.origin === pds;
  });
  await fill('input[type="password"]', password);
  await activate(await visible(button("sign in", "next")));
  const consent = await until("PDS consent or OAuth callback", async () => {
    if (new URL(await url()).origin === station) return null;
    return find(button("authorize"));
  });
  if (consent) await activate(consent);
  // Give iOS Simulator WebKit its own budget to cross back to the station origin.
  await until(
    "OAuth callback on station",
    async () => {
      const current = new URL(await url());
      if (current.origin !== station) return false;
      if (current.searchParams.has("error")) {
        throw new Error(
          `OAuth authorization failed: ${current.searchParams.get("error_description") ?? current.searchParams.get("error")}`,
        );
      }
      return true;
    },
    180_000,
  );
  await visible(text(`@${handle}`));

  console.log("Sending chat and checking reloaded history");
  await go(`${station}/${did}`);
  const chatInput = input("chat-input");
  const message = `hello from iPhone Safari ${Date.now()}`;
  const chatMessage = `//*[@data-testid="chat-list"]${text(message)}`;
  await fill(chatInput, message);
  const enabledSend = async () => {
    const element = await find(id("chat-send"));
    return (
      element &&
      (await send<boolean>(`${element}/enabled`)) &&
      (await send<string | null>(`${element}/attribute/aria-disabled`)) !==
        "true" &&
      element
    );
  };
  const sendButton = await until("chat composer to be ready", enabledSend);
  assert(
    await send<boolean>("/execute/sync", {
      script: `const button = arguments[0];
        const { x, y, width, height } = button.getBoundingClientRect();
        return button.contains(document.elementFromPoint(x + width / 2, y + height / 2));`,
      args: [elementArgument(sendButton)],
    }),
    "Chat Send is obscured or outside the viewport",
  );
  await activate(sendButton);
  await visible(chatMessage);
  assert.equal(await send(`${await visible(chatInput)}/property/value`), "");

  // The draft clears optimistically; Send stays disabled until the write settles.
  await until("chat write to finish", enabledSend);
  assert(await find(chatMessage), "Chat message disappeared after submission");

  const timeOrigin = () =>
    send<number>("/execute/sync", {
      script: "return performance.timeOrigin;",
      args: [],
    });
  const beforeReload = await timeOrigin();
  await send("/refresh", {});
  await until(
    "new document after reload",
    async () => (await timeOrigin()) !== beforeReload,
  );
  await visible(chatMessage);
  console.log("Passed: chat persisted after reload");
} catch (error) {
  try {
    const screenshot = await send<string>("/screenshot");
    await writeFile(
      join(artifacts, "safari.png"),
      Buffer.from(screenshot, "base64"),
    );
  } catch (screenshotError) {
    console.error("Could not capture Safari screenshot:", screenshotError);
  }
  throw error;
} finally {
  await command(session, undefined, "DELETE").catch((error: unknown) => {
    console.error("Could not close SafariDriver session:", error);
  });
}
