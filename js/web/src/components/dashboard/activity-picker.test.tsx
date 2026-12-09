import { useStore } from "@/lib/store";
import { createInstance } from "i18next";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { I18nextProvider, initReactI18next } from "react-i18next";
import { StreamplaceAgent } from "streamplace";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { ActivityPicker } from "./activity-picker";

const i18n = createInstance();
const previousStore = useStore.getState();
vi.hoisted(() =>
  Object.defineProperty(navigator, "locks", {
    configurable: true,
    value: {
      request: () => {
        throw new Error("Unexpected lock request");
      },
    },
  }),
);
beforeAll(async () =>
  i18n.use(initReactI18next).init({ lng: "en", resources: { en: {} } }),
);
let root: Root;
let container: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  useStore.setState(previousStore, true);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it("loads more game-only results on scroll and starts over for a new query", async () => {
  const requests: URL[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    requests.push(url);
    const cursor = url.searchParams.get("cursor");
    const q = url.searchParams.get("q");
    const name =
      q === "another"
        ? "Another game"
        : cursor
          ? "Second page game"
          : "A long Zelda game title that needs two lines";
    return new Response(
      JSON.stringify({
        results: [
          {
            $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
            uri: `at://did:plc:ho26ynsdw2ey7l56xx4owjzd/games.gamesgamesgamesgames.game/${cursor ? "second" : "first"}`,
            name,
          },
        ],
        ...(q === "zelda" && !cursor ? { cursor: "page-2" } : {}),
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker value={undefined} onChange={() => {}} />
      </I18nextProvider>,
    ),
  );
  const input = container.querySelector("input")!;
  async function change(value: string) {
    await act(async () => {
      Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        "value",
      )!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await vi.advanceTimersByTimeAsync(300);
    });
  }
  await change("zelda");
  expect(requests[0].origin).toBe("https://node.example");
  expect(requests[0].searchParams.get("limit")).toBe("15");
  expect(requests[0].searchParams.getAll("types")).toEqual(["game"]);
  expect(container.querySelector(".line-clamp-2")?.textContent).toContain(
    "A long Zelda",
  );
  const list = container.querySelector('[data-testid="game-results"]')!;
  Object.defineProperties(list, {
    scrollTop: { value: 700 },
    scrollHeight: { value: 1000 },
    clientHeight: { value: 300 },
  });
  await act(async () =>
    list.dispatchEvent(new Event("scroll", { bubbles: true })),
  );
  expect(requests[1].searchParams.get("cursor")).toBe("page-2");
  expect(container.textContent).toContain("Second page game");
  expect(container.textContent).toContain("A long Zelda");
  expect(container.textContent).not.toContain("Load more");
  await change("another");
  expect(requests.at(-1)?.searchParams.has("cursor")).toBe(false);
  expect(container.textContent).toContain("Another game");
  expect(container.textContent).not.toContain("Second page game");
  await change("zelda");
  expect(requests.at(-1)?.searchParams.has("cursor")).toBe(false);
  expect(container.textContent).toContain("A long Zelda");
});

it("ignores an older search that finishes after the query changes", async () => {
  let release!: () => void;
  const slow = new Promise<void>((resolve) => {
    release = resolve;
  });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    const query = url.searchParams.get("q");
    if (query === "old") await slow;
    return new Response(
      JSON.stringify({
        results: [
          {
            $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
            uri: "at://did:plc:ho26ynsdw2ey7l56xx4owjzd/games.gamesgamesgamesgames.game/abc",
            name: query === "old" ? "Old result" : "New result",
          },
        ],
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker value={undefined} onChange={() => {}} />
      </I18nextProvider>,
    ),
  );
  const input = container.querySelector("input")!;
  for (const value of ["old", "new"]) {
    await act(async () => {
      Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        "value",
      )!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await vi.advanceTimersByTimeAsync(300);
    });
  }
  expect(container.textContent).toContain("New result");
  await act(async () => release());
  expect(container.textContent).toContain("New result");
  expect(container.textContent).not.toContain("Old result");
});

it("keeps results and allows a retry if loading more fails", async () => {
  let attempts = 0;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    const cursor = url.searchParams.get("cursor");
    if (cursor && ++attempts === 1)
      return new Response(JSON.stringify({ error: "Unavailable" }), {
        status: 503,
        headers: { "Content-Type": "application/json" },
      });
    return new Response(
      JSON.stringify({
        results: [
          {
            $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
            uri: `at://did:plc:ho26ynsdw2ey7l56xx4owjzd/games.gamesgamesgamesgames.game/${cursor ? "second" : "first"}`,
            name: cursor ? "Second game" : "First game",
          },
        ],
        ...(!cursor ? { cursor: "next" } : {}),
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker value={undefined} onChange={() => {}} />
      </I18nextProvider>,
    ),
  );
  const input = container.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(
      HTMLInputElement.prototype,
      "value",
    )!.set!.call(input, "zelda");
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.advanceTimersByTimeAsync(300);
  });
  const list = container.querySelector('[data-testid="game-results"]')!;
  Object.defineProperties(list, {
    scrollTop: { value: 700 },
    scrollHeight: { value: 1000 },
    clientHeight: { value: 300 },
  });
  await act(async () =>
    list.dispatchEvent(new Event("scroll", { bubbles: true })),
  );
  expect(container.textContent).toContain("First game");
  expect(container.textContent).toContain("Try again");
  await act(async () =>
    list.dispatchEvent(new Event("scroll", { bubbles: true })),
  );
  expect(attempts).toBe(1);
  const retry = Array.from(container.querySelectorAll("button")).find((el) =>
    el.textContent?.includes("Try again"),
  )!;
  await act(async () => retry.click());
  expect(attempts).toBe(2);
  expect(container.textContent).toContain("First game");
  expect(container.textContent).toContain("Second game");
});

it("does not append an old page after the query changes", async () => {
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  const requests: URL[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    requests.push(url);
    const cursor = url.searchParams.get("cursor");
    const q = url.searchParams.get("q");
    if (cursor) await pending;
    return new Response(
      JSON.stringify({
        results: [
          {
            $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
            uri: `at://did:plc:ho26ynsdw2ey7l56xx4owjzd/games.gamesgamesgamesgames.game/${q}`,
            name: cursor ? "Old page" : q,
          },
        ],
        ...(q === "old" && !cursor ? { cursor: "next" } : {}),
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker value={undefined} onChange={() => {}} />
      </I18nextProvider>,
    ),
  );
  const input = container.querySelector("input")!;
  async function change(value: string) {
    await act(async () => {
      Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        "value",
      )!.set!.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await vi.advanceTimersByTimeAsync(300);
    });
  }
  await change("old");
  const list = container.querySelector('[data-testid="game-results"]')!;
  Object.defineProperties(list, {
    scrollTop: { value: 700 },
    scrollHeight: { value: 1000 },
    clientHeight: { value: 300 },
  });
  await act(async () => {
    list.dispatchEvent(new Event("scroll", { bubbles: true }));
    list.dispatchEvent(new Event("scroll", { bubbles: true }));
  });
  expect(requests).toHaveLength(2);
  await change("new");
  await act(async () => release());
  expect(container.textContent).toContain("new");
  expect(container.textContent).not.toContain("Old page");
});

const uri =
  "at://did:web:gamesgamesgamesgames.games/games.gamesgamesgamesgames.game/3mghjjzsvqv2d";
const cartridgeURL = "https://cartridge.dev/game/cooking-simulator";
const igdbURL = "https://www.igdb.com/games/cooking-simulator";

async function search(query: string) {
  const input = container.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(
      HTMLInputElement.prototype,
      "value",
    )!.set!.call(input, query);
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await vi.advanceTimersByTimeAsync(300);
  });
}

it("keeps the pasted game's result when an older search finishes late", async () => {
  let release!: () => void;
  const slowSearch = new Promise<void>((resolve) => {
    release = resolve;
  });
  const agent = new StreamplaceAgent(async (path) => {
    const url = new URL(path, "https://node.example");
    const query = url.searchParams.get("q");
    if (query === "old search") await slowSearch;
    const name = query === "old search" ? "Old result" : "Cooking Simulator";
    if (url.pathname.endsWith(".getGame")) {
      return new Response(JSON.stringify({ uri, name }), {
        headers: { "Content-Type": "application/json" },
      });
    }
    return new Response(
      JSON.stringify({
        results: [
          {
            $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
            uri,
            name,
          },
        ],
      }),
      { headers: { "Content-Type": "application/json" } },
    );
  });
  vi.stubGlobal(
    "fetch",
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input));
      if (url.origin !== "https://node.example")
        return new Response(null, { status: 501 });
      return agent.fetchHandler(url.pathname + url.search, init ?? {});
    },
  );
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  let selected: unknown;
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker
          value={undefined}
          onChange={(value) => {
            selected = value;
          }}
        />
      </I18nextProvider>,
    ),
  );
  await search("old search");
  await search(cartridgeURL);
  expect(selected).toEqual({
    $type: "place.stream.defs#activityGame",
    uri,
    name: "Cooking Simulator",
  });
  await act(async () => release());
  expect(container.textContent).not.toContain("Old result");
  expect(selected).toEqual({
    $type: "place.stream.defs#activityGame",
    uri,
    name: "Cooking Simulator",
  });
});

it("distinguishes an unavailable catalog from no result and accepts a game AT URI", async () => {
  const agent = new StreamplaceAgent(async (path) => {
    const url = new URL(path, "https://node.example");
    const query = url.searchParams.get("q");
    if (url.pathname.endsWith(".getGame")) {
      return new Response(JSON.stringify({ uri, name: "Cooking Simulator" }), {
        headers: { "Content-Type": "application/json" },
      });
    }
    if (query === "unavailable") {
      return new Response(
        JSON.stringify({ error: "UpstreamFailure", message: "Unavailable" }),
        { status: 502, headers: { "Content-Type": "application/json" } },
      );
    }
    const results =
      query === "cooking simulator"
        ? [
            {
              $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
              uri,
              name: "Cooking Simulator",
            },
          ]
        : [];
    return new Response(JSON.stringify({ results }), {
      headers: { "Content-Type": "application/json" },
    });
  });
  vi.stubGlobal(
    "fetch",
    async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(input instanceof Request ? input.url : String(input));
      if (url.origin !== "https://node.example")
        return new Response(null, { status: 501 });
      return agent.fetchHandler(url.pathname + url.search, init ?? {});
    },
  );
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  let selected: unknown;
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker
          value={undefined}
          onChange={(value) => {
            selected = value;
          }}
        />
      </I18nextProvider>,
    ),
  );
  await search("unavailable");
  expect(container.textContent).toContain("Search failed");
  await search("missing");
  expect(container.textContent).toContain("No games found");
  expect(container.textContent).not.toContain("Search failed");
  await search(igdbURL);
  expect(selected).toEqual({
    $type: "place.stream.defs#activityGame",
    uri,
    name: "Cooking Simulator",
  });
  selected = undefined;
  await search(uri);
  expect(selected).toEqual({
    $type: "place.stream.defs#activityGame",
    uri,
    name: "Cooking Simulator",
  });
});

const gameResult = {
  $type: "games.gamesgamesgamesgames.defs#gameSummaryView",
  uri,
  name: "Cooking Simulator",
};

it.each([
  ["Cartridge link", cartridgeURL, "slug", "cooking-simulator"],
  [
    "Cartridge link with a query",
    `${cartridgeURL}/?ref=share#details`,
    "slug",
    "cooking-simulator",
  ],
  ["AT URI", uri, "uri", uri],
])(
  "looks up a %s through the game endpoint",
  async (_name, inputValue, param, value) => {
    let requested: URL | undefined;
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
      requested = new URL(input instanceof Request ? input.url : String(input));
      return new Response(JSON.stringify({ uri, name: "Cooking Simulator" }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    const { input, onChange } = await renderPicker();
    await changeInput(input, inputValue);
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(requested?.pathname).toBe("/xrpc/place.stream.game.getGame");
    expect(requested?.searchParams.get(param)).toBe(value);
    expect(onChange).toHaveBeenCalledWith({
      $type: "place.stream.defs#activityGame",
      uri,
      name: "Cooking Simulator",
    });
  },
);

it("searches IGDB links by title", async () => {
  let requested: URL | undefined;
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    requested = new URL(input instanceof Request ? input.url : String(input));
    return response([]);
  });
  const { input } = await renderPicker();
  await changeInput(input, "https://www.igdb.com/games/resident-evil-4--1");
  await act(async () => vi.advanceTimersByTimeAsync(0));
  expect(requested?.pathname).toBe("/xrpc/place.stream.game.search");
  expect(requested?.searchParams.get("q")).toBe("resident evil 4");
  expect(container.textContent).toContain("No games found");
});

it("shows no result for an unknown game link", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        JSON.stringify({ error: "NotFound", message: "game not found" }),
        {
          status: 404,
          headers: { "Content-Type": "application/json" },
        },
      ),
  );
  const { input } = await renderPicker();
  await changeInput(input, cartridgeURL);
  await act(async () => vi.advanceTimersByTimeAsync(0));
  expect(container.textContent).toContain("No games found");
  expect(container.textContent).not.toContain("Search failed");
});

it.each([
  "https://cartridge.dev/user/example",
  "https://cartridge.dev/game/cooking%2Fsimulator",
  "https://someone@cartridge.dev/game/example",
  "https://igdb.com/games/",
])("rejects invalid game link %s", async (value) => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  const { input } = await renderPicker();
  await changeInput(input, value);
  await act(async () => vi.advanceTimersByTimeAsync(0));
  expect(fetch).not.toHaveBeenCalled();
  expect(container.textContent).toContain("Search failed");
});

function response(
  results: { uri: string; name: string }[],
  input?: RequestInfo | URL,
) {
  const url = input
    ? new URL(input instanceof Request ? input.url : String(input))
    : undefined;
  const body = url?.pathname.endsWith(".getGame") ? results[0] : { results };
  return new Response(JSON.stringify(body), {
    headers: { "Content-Type": "application/json" },
  });
}

async function renderPicker() {
  useStore.setState({ url: "https://node.example", pdsAgent: null });
  const onChange = vi.fn();
  await act(async () =>
    root.render(
      <I18nextProvider i18n={i18n}>
        <ActivityPicker value={undefined} onChange={onChange} />
      </I18nextProvider>,
    ),
  );
  return { onChange, input: container.querySelector("input")! };
}

async function changeInput(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(
      HTMLInputElement.prototype,
      "value",
    )!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

it.each(["paste", "enter"])(
  "selects one game on %s without waiting for the debounce",
  async (action) => {
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
      response([gameResult], input),
    );
    const { input, onChange } = await renderPicker();
    await changeInput(input, action === "paste" ? cartridgeURL : "cooking");
    if (action === "enter") {
      await act(async () =>
        input.dispatchEvent(
          new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
        ),
      );
    }
    await act(async () => vi.advanceTimersByTimeAsync(0));
    expect(onChange).toHaveBeenCalledWith({
      $type: "place.stream.defs#activityGame",
      uri,
      name: "Cooking Simulator",
    });
  },
);

it("leaves multiple matches for the user to choose", async () => {
  vi.stubGlobal("fetch", async () =>
    response([
      { ...gameResult, name: "First game" },
      { ...gameResult, uri: `${uri}2`, name: "Second game" },
    ]),
  );
  const { input, onChange } = await renderPicker();
  await changeInput(input, igdbURL);
  await act(async () => vi.advanceTimersByTimeAsync(0));
  expect(onChange).not.toHaveBeenCalled();
  expect(container.textContent).toContain("First game");
  expect(container.textContent).toContain("Second game");
});

it("does not select a pasted link after the query changes", async () => {
  let release!: () => void;
  const pending = new Promise<void>((resolve) => {
    release = resolve;
  });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    await pending;
    return response([gameResult], input);
  });
  const { input, onChange } = await renderPicker();
  await changeInput(input, cartridgeURL);
  await act(async () => vi.advanceTimersByTimeAsync(0));
  await changeInput(input, "another game");
  await act(async () => release());
  expect(onChange).not.toHaveBeenCalled();
});

it("waits for enter when a game link is typed character by character", async () => {
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
    response([gameResult], input),
  );
  const { input, onChange } = await renderPicker();
  for (let i = 1; i <= cartridgeURL.length; i++) {
    await changeInput(input, cartridgeURL.slice(0, i));
  }
  await act(async () => vi.advanceTimersByTimeAsync(300));
  expect(onChange).not.toHaveBeenCalled();
  await act(async () =>
    input.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
    ),
  );
  expect(onChange).toHaveBeenCalledWith({
    $type: "place.stream.defs#activityGame",
    uri,
    name: "Cooking Simulator",
  });
});
