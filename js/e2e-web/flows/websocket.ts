import { expect } from "@playwright/test";

export type Frame = Record<string, any>;

// A connection to the node's /api/websocket for the harness account. The
// initial snapshot arrives as arrays; frames only accumulate, so a match stays
// a match.
export async function openSocket(did = process.env.ACCOUNT_DID!) {
  const url = `${process.env.SERVER_URL!.replace(/^http/, "ws")}/api/websocket/${did}`;
  const socket = new WebSocket(url);
  const frames: Frame[] = [];
  socket.addEventListener("message", (event) => {
    const parsed = JSON.parse(String(event.data));
    frames.push(...(Array.isArray(parsed) ? parsed : [parsed]));
  });
  await new Promise<void>((resolve, reject) => {
    socket.addEventListener("open", () => resolve(), { once: true });
    socket.addEventListener(
      "error",
      () => reject(new Error(`could not open ${url}`)),
      { once: true },
    );
  });
  return {
    close: () => socket.close(),
    async frame(
      description: string,
      predicate: (frame: Frame) => boolean,
      timeout = 30_000,
    ) {
      await expect
        .poll(() => frames.find(predicate), { message: description, timeout })
        .toBeDefined();
      return frames.find(predicate)!;
    },
  };
}
