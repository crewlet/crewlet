/**
 * The screens arrive as chunks, and every way that can go is a sentence.
 *
 * What this holds: which chunk draws which screen, that a failed load says
 * what fixes it and can be retried rather than failing for the life of the
 * tab, that a hover or a focus starts the fetch, and that the idle prefetch
 * walks every chunk once, one at a time, and stops when told to. The frame's
 * half — what a reader sees while a chunk loads or when it never comes — is
 * `boundaries.test.tsx`.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { startTransition, useState, type ReactNode } from "react";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import {
  CHUNKS,
  ChunkLoadError,
  chunkOf,
  lazyScreen,
  loadChunk,
  overrideChunkForTest,
  prefetchOnIdle,
  preload,
  resetChunksForTest,
  type Chunk,
} from "./lazyScreen.ts";
import { WORKSPACES } from "./nav.ts";
import { DESTINATIONS } from "./nav.ts";
import { resolve } from "./routes.ts";
import { LayerBoundary, PeekBoundary, ScreenBoundary } from "./boundaries.tsx";
import { App } from "./App.tsx";
import { Router } from "./router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import {
  importChain,
  modules,
  parse,
  resolveSource,
  staticClosure,
  staticImports,
  stringValue,
  walk,
  type Node,
} from "~/test/source.ts";
import { afterMicrotasks } from "~/test/settle.ts";

let undo: (() => void)[] = [];

/** Fetch a chunk through this instead of its `import()`, until the case ends. */
function serve(chunk: Chunk, load: () => Promise<unknown>) {
  undo.push(overrideChunkForTest(chunk, load));
}

/** A load the case lets go of when it chooses. */
function held() {
  let release: (module: unknown) => void = () => {};
  let fail: (error: unknown) => void = () => {};
  const promise = new Promise<unknown>((ok, no) => {
    release = ok;
    fail = no;
  });
  return { promise, release, fail };
}

beforeEach(() => {
  resetChunksForTest();
});

afterEach(() => {
  cleanup();
  for (const u of undo.reverse()) u();
  undo = [];
  vi.useRealTimers();
});

describe("which chunk draws a screen", () => {
  // A CHUNK IS A SCREEN DIRECTORY, not a sidebar row: Company's rows draw
  // screens from five of them, and a row that moves moves no code.
  test("every screen directory is a chunk; the org editor and Gitlet's repository and change pages are their own", () => {
    expect([...CHUNKS].sort()).toEqual(
      [
        "account",
        "advisor",
        "agents",
        "artifacts",
        "assistant",
        "atlas",
        "brand",
        "chatlet",
        "gitlet",
        "gitlet-change",
        "gitlet-repo",
        "home",
        "inbox",
        "integrations",
        "doclet",
        "access",
        "fleet-wizard",
        "live",
        "mcp-tools",
        "me",
        "model-wizard",
        "org",
        "palette",
        "settings",
        "spend",
        "worklet",
      ].sort(),
    );
    // EVERY SIDEBAR ROW'S LANDING is drawn by one of them.
    for (const ws of WORKSPACES) {
      const where = resolve(ws.path);
      expect(where.resolved && CHUNKS.includes(chunkOf(where)), ws.key).toBe(true);
    }
  });

  // THE DESIGN DOC NAMES EVERY SCREEN DIRECTORY, exactly as `ScreenDir`
  // declares them. Its tree in "How it is built" named nine while the code had
  // thirteen, so a reader never learned that Chatlet, Artifacts, Brand or the
  // Account page is a directory and a chunk of its own. Both lists are read,
  // never copied here: the type from lazyScreen.ts's syntax tree, and the
  // doc's from the tree's `src/routes/<dir>/` entry.
  test("the design doc's tree lists every screen directory, and only those", () => {
    const source = modules().find((m) => m.path === "app/lazyScreen.ts")!;
    const declared: string[] = [];
    walk(parse(source.text, source.lang), (node) => {
      if (node.type !== "TSTypeAliasDeclaration" || (node.id as Node).name !== "ScreenDir") return;
      walk(node.typeAnnotation as Node, (member) => {
        if (member.type !== "TSLiteralType") return;
        const name = stringValue(member.literal as Node);
        if (name !== null) declared.push(name);
      });
      return false;
    });
    expect(declared.length, "ScreenDir is not where this reads it").toBeGreaterThan(0);
    const doc = readFileSync(
      join(process.cwd(), "..", "docs", "reference", "dashboard-design.md"),
      "utf8",
    );
    const entry = /^ {2}src\/routes\/<[a-z]+>\/[^(]*\(([^)]*)\)/m.exec(doc);
    expect(entry, "the tree in How it is built has no src/routes/ entry").not.toBeNull();
    const listed = entry![1]!.split(",").map((name) => name.trim());
    expect([...listed].sort()).toEqual([...declared].sort());
  });

  // EVERY SCREEN OPENS THE PALETTE WITH A KEY, so it is the first chunk the
  // idle prefetch fetches: a ⌘K pressed after the first idle moment finds it in.
  test("the palette is a chunk of its own, and the first one prefetched", async () => {
    expect(CHUNKS[0]).toBe("palette");
    const module = await loadChunk("palette");
    expect(typeof module.CommandPalette).toBe("function");
  });

  // STRUCTURE'S TWO TABS ARE THE BUILDER, so both are the org chunk, and so is
  // an earlier org page's address, whose screen moves it on to a tab of it. A
  // seat's page and the schedules stay in the agents chunk.
  test("a screen is drawn by its directory's chunk, the builder by the org chunk", () => {
    const at = (...path: string[]) => {
      const where = resolve(path);
      return where.resolved ? chunkOf(where) : null;
    };
    expect(at("company", "org")).toBe("org");
    expect(at("company", "org", "table")).toBe("org");
    expect(at("company", "org", "edit")).toBe("org");
    expect(at("company", "org", "roster")).toBe("org");
    expect(at("company", "org", "teams", "core")).toBe("org");
    expect(at("company", "org", "seats", "pm")).toBe("agents");
    expect(at("company", "schedules")).toBe("agents");
    expect(at("company")).toBe("settings");
    expect(at("company", "budgets")).toBe("spend");
    // THE ATLAS AND ITS MAP CODE ARE A CHUNK OF THEIR OWN, the map and every entry.
    expect(at("company", "atlas")).toBe("atlas");
    expect(at("company", "atlas", "88888888-8888-4888-8888-888888888888")).toBe("atlas");
    expect(at("settings", "spend")).toBe("spend");
    expect(at("worklet", "ENG-4")).toBe("worklet");
    expect(at("gitlet")).toBe("gitlet");
    expect(at("gitlet", "repos")).toBe("gitlet");
    expect(at("gitlet", "pushes")).toBe("gitlet");
  });

  // GITLET IS THREE CHUNKS, BY ADDRESS, so a first click into one fetches neither other.
  // Mutation: fold a repository's or a change's pages back into the section pages' index.
  test("Gitlet is three chunks, by address", async () => {
    const at = (...path: string[]) => {
      const where = resolve(path);
      return where.resolved ? chunkOf(where) : null;
    };
    const commit = "0123456789abcdef0123456789abcdef01234567";
    expect(at("gitlet")).toBe("gitlet");
    expect(at("gitlet", "repos")).toBe("gitlet");
    expect(at("gitlet", "pushes")).toBe("gitlet");
    expect(at("gitlet", "repos", "web")).toBe("gitlet-repo");
    expect(at("gitlet", "repos", "web", "commits", commit)).toBe("gitlet-repo");
    expect(at("gitlet", "repos", "web", "compare")).toBe("gitlet-repo");
    expect(at("gitlet", "repos", "web", "changes", "4")).toBe("gitlet-change");
    const repo = await loadChunk("gitlet-repo");
    expect(Object.keys(repo).sort()).toEqual(["CommitPage", "ComparePage", "RepositoryPage"]);
    const change = await loadChunk("gitlet-change");
    expect(Object.keys(change).sort()).toEqual(["ChangePage", "ChangePeek"]);
    const sections = await loadChunk("gitlet");
    for (const page of [
      "RepositoryPage",
      "CommitPage",
      "ComparePage",
      "ChangePage",
      "ChangePeek",
    ]) {
      expect(page in sections, page).toBe(false);
    }
  });

  // ACCESS.TSX IS A CHUNK BESIDE SETTINGS', its three pages and the person peek
  // they hold, so a person link fetches none of Settings (lazyScreen.ts says why).
  // Mutation: draw People from Settings' chunk, or export the peek from its index.
  test("People, service accounts, API tokens and the person peek are a chunk of their own", async () => {
    const at = (...path: string[]) => {
      const where = resolve(path);
      return where.resolved ? chunkOf(where) : null;
    };
    expect(at("settings", "general")).toBe("settings");
    expect(at("settings", "people")).toBe("access");
    expect(at("settings", "service-accounts")).toBe("access");
    expect(at("settings", "tokens")).toBe("access");
    const drawn = ["ApiTokens", "People", "PersonPeek", "ServiceAccounts"];
    const access = await loadChunk("access");
    const settings = await loadChunk("settings");
    for (const name of drawn) {
      expect(name in access, name).toBe(true);
      expect(name in settings, name).toBe(false);
    }
  });

  // MCP & TOOLS IS A CHUNK BESIDE SETTINGS', its pages and the tool peek they
  // hold, so a tool link fetches none of Settings (lazyScreen.ts says why), and
  // a failed load names the page as the sidebar does.
  // Mutation: draw McpTools from Settings' chunk, or export the peek from its index.
  test("MCP & tools and the tool peek are a chunk of their own", async () => {
    const at = (...path: string[]) => {
      const where = resolve(path);
      return where.resolved ? chunkOf(where) : null;
    };
    expect(at("settings", "mcp-tools")).toBe("mcp-tools");
    expect(at("settings", "mcp-tools", "search_code")).toBe("mcp-tools");
    expect(at("settings", "mcp-tools", "servers", "github")).toBe("mcp-tools");
    const drawn = ["McpTools", "ToolPeek"];
    const tools = await loadChunk("mcp-tools");
    const settings = await loadChunk("settings");
    for (const name of drawn) {
      expect(name in tools, name).toBe(true);
      expect(name in settings, name).toBe(false);
    }
    expect(new ChunkLoadError("mcp-tools", null).title).toBe(
      "The MCP & tools screens could not be loaded",
    );
  });

  // INTEGRATIONS IS A CHUNK BESIDE SETTINGS', its directory, every page of it and
  // the integration peek, so neither fetches the other (lazyScreen.ts says why),
  // and a failed load names the page as the sidebar does.
  // Mutation: draw Integrations from Settings' chunk, or export the peek from its index.
  test("Integrations and the integration peek are a chunk of their own", async () => {
    const at = (...path: string[]) => {
      const where = resolve(path);
      return where.resolved ? chunkOf(where) : null;
    };
    expect(at("company", "integrations")).toBe("integrations");
    expect(at("company", "integrations", "email")).toBe("integrations");
    expect(at("company", "integrations", "store", "acme")).toBe("integrations");
    expect(at("company")).toBe("settings");
    const drawn = ["IntegrationPeek", "Integrations"];
    const integrations = await loadChunk("integrations");
    const settings = await loadChunk("settings");
    for (const name of drawn) {
      expect(name in integrations, name).toBe(true);
      expect(name in settings, name).toBe(false);
    }
    expect(new ChunkLoadError("integrations", null).title).toBe(
      "The Integrations screens could not be loaded",
    );
  });

  test("each kind's create page is a chunk of its own, and none is prefetched", () => {
    const doc = resolve(["artifacts", "new", "doc"]);
    const html = resolve(["artifacts", "new", "html"]);
    expect(doc.resolved && chunkOf(doc)).toBe("new-doc");
    expect(html.resolved && chunkOf(html)).toBe("new-html");
    expect(CHUNKS.some((c) => c.startsWith("new-"))).toBe(false);
  });

  // Every place the sidebar and the palette can send a reader has a chunk that
  // loads — a `routes/<workspace>/index.ts` that stopped exporting a screen
  // would compile (the dispatch picks by name) and fail here.
  test("every destination's chunk loads and exports a screen", async () => {
    for (const d of DESTINATIONS) {
      const where = resolve(d.path);
      if (!where.resolved) continue;
      const module = await loadChunk(chunkOf(where));
      expect(Object.keys(module).length, d.path.join("/")).toBeGreaterThan(0);
    }
  });
});

describe("a chunk that does not load", () => {
  test("is a ChunkLoadError that names the workspace and says to reload", async () => {
    serve("spend", () =>
      Promise.reject(new TypeError("Failed to fetch dynamically imported module")),
    );
    const error = await loadChunk("spend").catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ChunkLoadError);
    const message = (error as ChunkLoadError).message;
    expect(message).toMatch(/^The Spend and Budgets screens could not be loaded\./);
    expect(message).toContain("The engine was updated.");
    expect(message).toMatch(/Reload/);
    // The cause survives for whoever reads the console.
    expect((error as ChunkLoadError).cause).toBeInstanceOf(TypeError);
  });

  // ITS SENTENCE NAMES THE PAGES THE CHUNK DRAWS, and a sidebar group need not
  // be them: the Access group's Sign-in policy and Delegated decisions are
  // Settings' chunk's, so "The Access screens" would also blame two pages that load.
  test("names each page of a sidebar group its chunk draws, and none it does not", async () => {
    serve("access", () => Promise.reject(new TypeError("Failed to fetch")));
    const error = await loadChunk("access").catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ChunkLoadError);
    const title = (error as ChunkLoadError).title.toLowerCase();
    const group = WORKSPACES.flatMap((ws) => ws.sections).filter((s) => s.group === "Access");
    expect(group.length, "the sidebar has no Access group for this to read").toBeGreaterThan(1);
    for (const section of group) {
      const where = resolve(section.path);
      const drawn = where.resolved && chunkOf(where) === "access";
      expect(title.includes(section.label.toLowerCase()), section.label).toBe(drawn);
    }
  });

  // `React.lazy` keeps a rejection for the life of the page; this cache must
  // not, or a dropped request would fail the workspace until a reload.
  test("is forgotten, so the next ask fetches again", async () => {
    let calls = 0;
    serve("spend", () => {
      calls++;
      return calls === 1
        ? Promise.reject(new Error("dropped"))
        : Promise.resolve({ Spend: () => null });
    });
    await expect(loadChunk("spend")).rejects.toBeInstanceOf(ChunkLoadError);
    await expect(loadChunk("spend")).resolves.toHaveProperty("Spend");
    expect(calls).toBe(2);
  });

  test("while a load that arrived is fetched once, however often it is asked", async () => {
    let calls = 0;
    serve("spend", () => {
      calls++;
      return Promise.resolve({ Spend: () => null });
    });
    await Promise.all([loadChunk("spend"), loadChunk("spend"), loadChunk("spend")]);
    await loadChunk("spend");
    expect(calls).toBe(1);
  });
});

describe("a lazy screen", () => {
  test("draws the skeleton until its chunk is in, then the screen", async () => {
    const load = held();
    serve("spend", () => load.promise);
    const Spend = lazyScreen("spend", (m) => m.Spend);
    // AWAITED, as every render that can suspend has to be under act: React
    // retries a suspended render from act's queue, so a synchronous act never
    // sees the retry.
    await act(async () => {
      render(
        <ScreenBoundary resetKey="spend">
          <Spend />
        </ScreenBoundary>,
      );
    });
    expect(screen.getByText("Loading this screen")).toBeDefined();
    await act(async () => load.release({ Spend: () => <p>the spend screen</p> }));
    expect(await screen.findByText("the spend screen")).toBeDefined();
    expect(screen.queryByText("Loading this screen")).toBeNull();
  });

  // A COMPONENT THAT SUSPENDED ON `use` CALLS IT AGAIN when it resumes. A
  // navigation renders in a TRANSITION, where React keeps the screen it has
  // and replays the suspended component in place once its chunk arrives; a
  // fast path that read the arrived chunk before `use` skipped it on exactly
  // that replay, and React logged "did not call use() when it finished" for
  // every screen a reader opened before its chunk was in.
  test("calls use on the render that resumes, so React reports nothing", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      const load = held();
      serve("spend", () => load.promise);
      const Spend = lazyScreen("spend", (m) => m.Spend);
      let open: () => void = () => {};
      function Navigation() {
        const [opened, setOpened] = useState(false);
        open = () => startTransition(() => setOpened(true));
        return (
          <ScreenBoundary resetKey="spend">
            {opened ? <Spend /> : <p>the home screen</p>}
          </ScreenBoundary>
        );
      }
      render(<Navigation />);
      await act(async () => open());
      expect(screen.getByText("the home screen")).toBeDefined();
      await act(async () => load.release({ Spend: () => <p>the spend screen</p> }));
      expect(await screen.findByText("the spend screen")).toBeDefined();
      expect(errors.mock.calls.map((call) => String(call[0]))).toEqual([]);
    } finally {
      errors.mockRestore();
    }
  });

  // ONE ASK AN ATTEMPT. React renders a suspended screen again when its load
  // settles, and again once more when that render throws, before the boundary
  // draws anything; a cache that forgot the rejection at once handed each of
  // those renders a fresh `import()` — another request for a chunk the reader
  // was about to be told had failed, and React's "suspended by an uncached
  // promise" in the console. The failure is kept until the boundary draws it
  // in the region's place, and the next attempt — the reader's Try again —
  // asks again.
  test("whose chunk fails is asked once, told, and asked again by Try again", async () => {
    let asks = 0;
    let fail = true;
    serve("spend", () => {
      asks++;
      return fail
        ? Promise.reject(new TypeError("Failed to fetch dynamically imported module"))
        : Promise.resolve({ Spend: () => <p>the spend screen</p> });
    });
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      await act(async () => {
        render(
          <ScreenBoundary resetKey="spend">
            <Spend />
          </ScreenBoundary>,
        );
      });
      expect(
        await screen.findByText("The Spend and Budgets screens could not be loaded"),
      ).toBeDefined();
      expect(asks).toBe(1);
      const said = errors.mock.calls.map((call) => String(call[0]));
      expect(said.filter((line) => line.includes("uncached promise"))).toEqual([]);
    } finally {
      errors.mockRestore();
    }
    fail = false;
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    });
    expect(await screen.findByText("the spend screen")).toBeDefined();
    expect(asks).toBe(2);
  });

  // A LAYER HAS NO TRY AGAIN: closing it unmounts it, and the next press opens
  // a fresh one. That fresh one asks again, because the failure the closed
  // dialog showed was forgotten when the dialog was drawn in the layer's
  // region, not when it was retried.
  test("whose chunk failed in a layer is asked again when the layer opens again", async () => {
    let asks = 0;
    let fail = true;
    serve("spend", () => {
      asks++;
      return fail
        ? Promise.reject(new TypeError("Failed to fetch dynamically imported module"))
        : Promise.resolve({ Spend: () => <p>the layer's body</p> });
    });
    const Body = lazyScreen("spend", (m) => m.Spend);
    const layer = () => (
      <LayerBoundary title="New task" onClose={() => {}}>
        <Body />
      </LayerBoundary>
    );
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    const view = render(<></>);
    try {
      await act(async () => view.rerender(layer()));
      expect(
        await screen.findByRole("dialog", { name: "New task could not be drawn" }),
      ).toBeDefined();
      expect(asks).toBe(1);
    } finally {
      errors.mockRestore();
    }
    view.rerender(<></>);
    fail = false;
    await act(async () => view.rerender(layer()));
    expect(await screen.findByText("the layer's body")).toBeDefined();
    expect(asks).toBe(2);
  });

  // THE DIALOG ENDS THE LAYER'S ATTEMPT, as a screen's sentence ends its
  // region's: while it is open, an ask — the idle prefetch, a hover — fetches
  // afresh rather than being handed the failure the dialog already says.
  test("whose layer drew its failure is asked again while the dialog is open", async () => {
    let asks = 0;
    let fail = true;
    serve("spend", () => {
      asks++;
      return fail
        ? Promise.reject(new TypeError("Failed to fetch dynamically imported module"))
        : Promise.resolve({ Spend: () => <p>the layer's body</p> });
    });
    const Body = lazyScreen("spend", (m) => m.Spend);
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      await act(async () => {
        render(
          <LayerBoundary title="New task" onClose={() => {}}>
            <Body />
          </LayerBoundary>,
        );
      });
      expect(
        await screen.findByRole("dialog", { name: "New task could not be drawn" }),
      ).toBeDefined();
      expect(asks).toBe(1);
    } finally {
      errors.mockRestore();
    }
    fail = false;
    await expect(loadChunk("spend")).resolves.toHaveProperty("Spend");
    expect(asks).toBe(2);
  });

  // A load nobody was drawing — a hover's preload, the idle prefetch — that
  // failed is forgotten at once: nobody was told, so the navigation that
  // follows asks again rather than showing a failure it never saw happen.
  test("whose chunk a preload failed to fetch asks again when it is drawn", async () => {
    let asks = 0;
    serve("spend", () => {
      asks++;
      return asks === 1
        ? Promise.reject(new Error("dropped"))
        : Promise.resolve({ Spend: () => <p>the spend screen</p> });
    });
    await expect(loadChunk("spend")).rejects.toBeInstanceOf(ChunkLoadError);
    const Spend = lazyScreen("spend", (m) => m.Spend);
    await act(async () => {
      render(
        <ScreenBoundary resetKey="spend">
          <Spend />
        </ScreenBoundary>,
      );
    });
    expect(await screen.findByText("the spend screen")).toBeDefined();
    expect(asks).toBe(2);
  });

  // A FAILURE NOBODY CAN SEE ANY MORE IS FORGOTTEN. The reader opened the
  // screen and left before its chunk came; when the request fails there is no
  // boundary left to show it, so it is no answer to anybody's next attempt — a
  // hover asks again, and the screen opened again asks again, rather than
  // being handed a failure the reader never saw happen.
  test("whose region went before its chunk failed is asked again by the next attempt", async () => {
    let asks = 0;
    const loads: ReturnType<typeof held>[] = [];
    serve("spend", () => {
      asks++;
      const load = held();
      loads.push(load);
      return load.promise;
    });
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const region = () => (
      <ScreenBoundary resetKey="spend">
        <Spend />
      </ScreenBoundary>
    );
    const view = render(<></>);
    await act(async () => view.rerender(region()));
    expect(screen.getByText("Loading this screen")).toBeDefined();
    await act(async () => view.rerender(<></>));
    await act(async () =>
      loads[0]!.fail(new TypeError("Failed to fetch dynamically imported module")),
    );
    // THE HOVER ASKS AGAIN, and is answered by the new request.
    preload(["settings", "spend"]);
    expect(asks).toBe(2);
    await act(async () => loads[1]!.release({ Spend: () => <p>the spend screen</p> }));
    await expect(loadChunk("spend")).resolves.toHaveProperty("Spend");
    await act(async () => view.rerender(region()));
    expect(screen.getByText("the spend screen")).toBeDefined();
    expect(screen.queryByText("The Spend and Budgets screens could not be loaded")).toBeNull();
    expect(asks).toBe(2);
  });

  // THE SAME, WHERE THE REGION STAYS: the routed screen's boundary is mounted
  // for the life of the page and a navigation only changes its key, so a
  // reader who moved on is a boundary drawing something else, not one that
  // went. Coming back is the next attempt, and it asks.
  test("whose reader moved on before its chunk failed asks again on the way back", async () => {
    let asks = 0;
    const loads: ReturnType<typeof held>[] = [];
    serve("spend", () => {
      asks++;
      const load = held();
      loads.push(load);
      return load.promise;
    });
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const at = (key: string, body: ReactNode) => (
      <ScreenBoundary resetKey={key}>{body}</ScreenBoundary>
    );
    const view = render(<></>);
    await act(async () => view.rerender(at("spend", <Spend />)));
    expect(screen.getByText("Loading this screen")).toBeDefined();
    await act(async () => view.rerender(at("home", <p>home</p>)));
    expect(screen.getByText("home")).toBeDefined();
    await act(async () =>
      loads[0]!.fail(new TypeError("Failed to fetch dynamically imported module")),
    );
    await act(async () => view.rerender(at("spend", <Spend />)));
    expect(asks).toBe(2);
    await act(async () => loads[1]!.release({ Spend: () => <p>the spend screen</p> }));
    expect(screen.getByText("the spend screen")).toBeDefined();
    expect(screen.queryByText("The Spend and Budgets screens could not be loaded")).toBeNull();
  });

  // AND ONE KEPT FOR A REGION THAT IS STILL ON goes when the region does. A
  // region that stopped drawing the screen without changing its key — the
  // screen's own path, drawing a check of the reader's access instead — keeps
  // the failure for when it draws the screen again, since that is the same
  // attempt; once the region goes, nobody can draw it.
  test("whose failure a region kept is forgotten when that region goes", async () => {
    let asks = 0;
    const loads: ReturnType<typeof held>[] = [];
    serve("spend", () => {
      asks++;
      const load = held();
      loads.push(load);
      return load.promise;
    });
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const region = (body: ReactNode) => <ScreenBoundary resetKey="spend">{body}</ScreenBoundary>;
    const view = render(<></>);
    await act(async () => view.rerender(region(<Spend />)));
    await act(async () => view.rerender(region(<p>checking your access</p>)));
    await act(async () =>
      loads[0]!.fail(new TypeError("Failed to fetch dynamically imported module")),
    );
    // STILL THE REGION'S: an ask now is handed the failure it will draw.
    await expect(loadChunk("spend")).rejects.toBeInstanceOf(ChunkLoadError);
    expect(asks).toBe(1);
    await act(async () => view.rerender(<></>));
    preload(["settings", "spend"]);
    expect(asks).toBe(2);
  });

  // TWO REGIONS DRAWING ONE CHUNK — a screen and the object peeked beside it,
  // both out of one chunk — are told of its failure by ONE request: the
  // failure is kept until neither can show it any more, so the region whose
  // boundary draws it second is not handed a fresh request by the first one's.
  test("whose chunk two regions draw is asked once for both, and both say so", async () => {
    let asks = 0;
    const loads: ReturnType<typeof held>[] = [];
    serve("spend", () => {
      asks++;
      const load = held();
      loads.push(load);
      return load.promise;
    });
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      await act(async () => {
        render(
          <>
            <ScreenBoundary resetKey="settings/spend">
              <Spend />
            </ScreenBoundary>
            <PeekBoundary resetKey="budget:company">
              <Spend />
            </PeekBoundary>
          </>,
        );
      });
      await act(async () =>
        loads[0]!.fail(new TypeError("Failed to fetch dynamically imported module")),
      );
      expect(screen.getAllByText("The Spend and Budgets screens could not be loaded")).toHaveLength(
        2,
      );
      expect(asks).toBe(1);
    } finally {
      errors.mockRestore();
    }
  });

  // A LAZY SCREEN IS DRAWN IN A REGION, or nothing could say when its failure
  // is forgotten: one drawn outside every boundary is refused by name.
  test("drawn outside every boundary is refused, naming its chunk", () => {
    const Spend = lazyScreen("spend", (m) => m.Spend);
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    try {
      expect(() => render(<Spend />)).toThrow(/Lazy\(spend\) was drawn outside a ChunkRegion/);
    } finally {
      errors.mockRestore();
    }
  });

  // A chunk the idle prefetch already fetched must not flash its skeleton:
  // `use` suspends once on a promise React has not seen, settled or not.
  test("whose chunk is already in draws at once, with no skeleton", async () => {
    serve("spend", () => Promise.resolve({ Spend: () => <p>the spend screen</p> }));
    await loadChunk("spend");
    const Spend = lazyScreen("spend", (m) => m.Spend);
    render(
      <ScreenBoundary resetKey="spend">
        <Spend />
      </ScreenBoundary>,
    );
    expect(screen.getByText("the spend screen")).toBeDefined();
  });
});

describe("a suite's override", () => {
  // A CASE THAT BREAKS ONE CHUNK BREAKS ONLY THAT ONE. Forgetting every chunk
  // sent the rest the frame draws — the palette a case opens with ⌘K — back to
  // a cold `import()`, which a loaded machine stretched past a wait's bound,
  // and a case about a broken Spend screen failed on the palette.
  test("forgets the chunk it replaces and keeps every other in memory", async () => {
    let asks = 0;
    serve("palette", () => {
      asks++;
      return Promise.resolve({ CommandPalette: () => null });
    });
    await loadChunk("palette");
    serve("spend", () => Promise.reject(new Error("broken")));
    await loadChunk("palette");
    expect(asks).toBe(1);
    await expect(loadChunk("spend")).rejects.toBeInstanceOf(ChunkLoadError);
  });
});

describe("preload", () => {
  test("starts the chunk a path draws, and nothing for a path with no screen", async () => {
    const asked: Chunk[] = [];
    for (const chunk of CHUNKS) {
      serve(chunk, () => {
        asked.push(chunk);
        return Promise.resolve({});
      });
    }
    preload(["company", "org", "table"]);
    preload(["settings", "secrets"]);
    preload(["nowhere", "at", "all"]);
    // Whatever the preloads began has asked by the boundary.
    await afterMicrotasks();
    expect(asked).toEqual(["org", "settings"]);
  });

  test("swallows a failure, which the navigation will report", async () => {
    serve("spend", () => Promise.reject(new Error("offline")));
    const unhandled = vi.fn();
    process.on("unhandledRejection", unhandled);
    preload(["settings", "spend"]);
    // Node reports a rejection nobody handled once the microtasks around it
    // have drained and before the next task runs, so by this boundary an
    // unhandled one has been reported: an ordering, not a sleep.
    await afterMicrotasks();
    process.off("unhandledRejection", unhandled);
    expect(unhandled).not.toHaveBeenCalled();
  });
});

describe("the idle prefetch", () => {
  function recording() {
    const asked: Chunk[] = [];
    const loads = new Map<Chunk, ReturnType<typeof held>>();
    for (const chunk of CHUNKS) {
      serve(chunk, () => {
        asked.push(chunk);
        const load = held();
        loads.set(chunk, load);
        return load.promise;
      });
    }
    return { asked, loads };
  }

  test("fetches every chunk, in the sidebar's order, one at a time", async () => {
    vi.useFakeTimers();
    const { asked, loads } = recording();
    const stop = prefetchOnIdle();
    await vi.advanceTimersByTimeAsync(5_000);
    // ONE AT A TIME: the second waits for the first to settle.
    expect(asked).toEqual([CHUNKS[0]]);
    for (const chunk of CHUNKS) {
      loads.get(chunk)!.release({});
      await vi.advanceTimersByTimeAsync(5_000);
    }
    expect(asked).toEqual([...CHUNKS]);
    stop();
  });

  test("goes on past a chunk that failed", async () => {
    vi.useFakeTimers();
    const { asked, loads } = recording();
    const stop = prefetchOnIdle();
    await vi.advanceTimersByTimeAsync(5_000);
    loads.get(CHUNKS[0]!)!.fail(new Error("offline"));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(asked).toEqual([CHUNKS[0], CHUNKS[1]]);
    stop();
  });

  test("stops when the page that started it goes", async () => {
    vi.useFakeTimers();
    const { asked } = recording();
    const stop = prefetchOnIdle();
    stop();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(asked).toEqual([]);
  });

  test("stands down for a reader who asked to save data", async () => {
    vi.useFakeTimers();
    const { asked } = recording();
    Object.defineProperty(navigator, "connection", {
      configurable: true,
      value: { saveData: true },
    });
    try {
      prefetchOnIdle();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(asked).toEqual([]);
    } finally {
      delete (navigator as { connection?: unknown }).connection;
    }
  });
});

describe("a sidebar row", () => {
  // The fetch starts while the reader is deciding: the pointer resting on a
  // row, or the keyboard's focus arriving on it.
  test("starts fetching its workspace on hover and on focus", async () => {
    const asked: Chunk[] = [];
    for (const chunk of ["spend", "live"] as const) {
      serve(chunk, async () => {
        asked.push(chunk);
        return chunk === "spend"
          ? import("~/routes/spend/index.ts")
          : import("~/routes/live/index.ts");
      });
    }
    // The other chunks, back in after the overrides forgot them.
    await Promise.all(CHUNKS.filter((c) => c !== "spend" && c !== "live").map((c) => loadChunk(c)));
    Object.defineProperty(globalThis, "WebSocket", {
      writable: true,
      value: class {
        readyState = 0;
        send(): void {}
        close(): void {}
      },
    });
    location.hash = "#/";
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: () => Promise<unknown> }).query = () => new Promise(() => {});
    await act(async () => {
      render(
        <ClientContext.Provider value={{ store, socket }}>
          <Router>
            <App />
          </Router>
        </ClientContext.Provider>,
      );
    });
    const nav = screen.getByRole("navigation", { name: "Navigation" });
    expect(asked).toEqual([]);
    fireEvent.pointerEnter(nav.querySelector('a[href="#/company/budgets"]')!);
    fireEvent.focus(nav.querySelector('a[href="#/live"]')!);
    expect(asked).toEqual(["spend", "live"]);
  });
});

describe("the split", () => {
  // A SCREEN IMPORTED STATICALLY FROM OUTSIDE `routes/` IS BACK IN THE ENTRY.
  // The bundler follows a static import wherever it is, so one line in the
  // frame — a peek, a helper a screen happens to export — pulls that whole
  // workspace into the chunk every reader downloads first, and nothing fails:
  // the page works, only heavier. The screens reach the frame through
  // `lazyScreen.ts`'s `import()` and nothing else. `routes/NotFound.tsx` is the
  // one exception, since it belongs to no workspace and is what the dispatch
  // draws when nothing resolves. A TYPE-ONLY import is erased and pulls in
  // nothing, so it is allowed.
  test("nothing outside routes/ imports a screen's module statically", () => {
    const offences: string[] = [];
    for (const m of modules()) {
      if (m.path.startsWith("routes/")) continue;
      for (const { source, to } of staticImports(m)) {
        if (to.startsWith("routes/") && to !== "routes/NotFound.tsx") {
          offences.push(`${m.path} imports ${source}`);
        }
      }
    }
    expect(
      offences,
      "reach a screen through lazyScreen.ts's import(), never a static import",
    ).toEqual([]);
  });

  // A WORKSPACE'S OWN MODULE UNDER `lib/` IS IN THE ENTRY ONCE THE FRAME
  // REACHES IT. A bundler places a module whole, so the frame importing one
  // small helper from a module that is otherwise a screen's carries all of it
  // into the chunk every reader downloads first: the sidebar's and the
  // palette's `artifactPath` once brought every artifact write and read with
  // it. Such a module is named here, and the entry's static graph, walked
  // from `main.tsx`, must not reach it. So is a LAYER the frame mounts only
  // while open and loads as a chunk of its own: the command palette, the
  // largest single piece of the frame, which one static import of it would
  // put back into the first paint.
  // AND THE ASSISTANT'S PANEL, a layer of the same kind: its store, its
  // reducer, its cards and its stream client stay out of the first paint,
  // where the entry keeps only the Ask button, the page context registry,
  // the bus and the one-word status the button reads.
  // AND THE ARTIFACTS WORKSPACE'S HALF OF THE ARTIFACTS' CONTRACT
  // (`contract/artifactsworkspace.ts`): each format's files and bounds, the
  // datastore's vocabulary, the slide subset and a board's closed sets, which
  // only the workspace's screens, the editors and the page runtime read. The
  // frame's half is `contract/artifacts.ts`, held below to what the entry
  // reads.
  // AND AN AGENT'S ACCESS AT A VENDOR (`lib/seatAccess/`), which the Agents
  // tab, an agent's page and the assistant's plan step share.
  const SCREEN_ONLY = [
    "lib/artifacts/api.ts",
    "lib/seatAccess/api.ts",
    "lib/seatAccess/identitySave.ts",
    "app/palette/Palette.tsx",
    "app/assistant/chunk/index.ts",
    "app/assistant/chunk/Drawer.tsx",
    "app/assistant/chunk/session.ts",
    // The page read by name: the outline the panel sends, and the search for
    // what a ring by label goes round, which the panel hands the frame.
    "app/assistant/fields.ts",
    "app/assistant/view.ts",
    "protocol/assistant.ts",
    "contract/artifactsworkspace.ts",
  ];

  /** The entry, whose static graph is every module the first paint carries. */
  const ENTRY = "main.tsx";

  test("the entry's static graph reaches no module only a screen needs", () => {
    const byPath = new Map(modules().map((m) => [m.path, m]));
    const from = staticClosure(ENTRY, byPath);
    const chain = (path: string) => importChain(from, path);
    expect(
      SCREEN_ONLY.filter((path) => from.has(path)).map(chain),
      "move what the frame needs out of the screen's module",
    ).toEqual([]);
    expect(
      SCREEN_ONLY.filter((path) => !byPath.has(path)),
      "a module named here that no longer exists",
    ).toEqual([]);
  });

  // `contract/artifacts.ts` IS THE FRAME'S HALF OF THE ARTIFACTS' CONTRACT, AND
  // HOLDS NOTHING ELSE. The frame words an artifact through
  // `lib/artifacts/words.ts` and the sidebar asks for its pins there, so the
  // module is in the entry, and a bundler places a module whole: a declaration
  // only the workspace reads, put there beside the kinds and the roles, rides
  // every reader's first paint unread: the formats' bounds, once held to the
  // engine's there, used up all the first paint's budget had left. What only
  // the workspace reads belongs in `contract/artifactsworkspace.ts`, which the
  // case above keeps out of the entry. A TYPE-ONLY import is erased and reads
  // nothing at run time, so it does not count as the frame reading a name.
  test("contract/artifacts.ts declares only what the entry's static graph reads", () => {
    const FRAME_CONTRACT = "contract/artifacts.ts";
    const byPath = new Map(modules().map((m) => [m.path, m]));
    const entry = staticClosure(ENTRY, byPath);
    const contract = byPath.get(FRAME_CONTRACT);
    expect(contract, `${FRAME_CONTRACT} no longer exists`).toBeDefined();
    expect(entry.has(FRAME_CONTRACT), `the entry no longer reaches ${FRAME_CONTRACT}`).toBe(true);
    const read = new Set<string>();
    for (const path of entry.keys()) {
      const m = byPath.get(path);
      if (!m) continue;
      walk(parse(m.text, m.lang), (node) => {
        if (node.type !== "ImportDeclaration") return;
        const decl = node as unknown as { source: Node; importKind?: string; specifiers: Node[] };
        const source = stringValue(decl.source);
        if (decl.importKind === "type" || !source) return;
        if (!(source.startsWith("~/") || source.startsWith("."))) return;
        if (resolveSource(m.path, source) !== FRAME_CONTRACT) return;
        for (const spec of decl.specifiers) {
          if (spec.type !== "ImportSpecifier" || spec.importKind === "type") continue;
          const imported = spec.imported as Node;
          read.add(
            imported.type === "Identifier" ? String(imported.name) : String(stringValue(imported)),
          );
        }
      });
    }
    const declared: string[] = [];
    walk(parse(contract!.text, contract!.lang), (node) => {
      if (node.type !== "ExportNamedDeclaration") return;
      const declaration = (node as unknown as { declaration?: Node | null }).declaration;
      if (declaration?.type !== "VariableDeclaration") return;
      for (const each of declaration.declarations as Node[]) {
        declared.push(String((each.id as Node).name));
      }
    });
    expect(
      declared.length,
      `${FRAME_CONTRACT} declares nothing, so this holds nothing`,
    ).toBeGreaterThan(0);
    expect(
      declared.filter((name) => !read.has(name)),
      "move a declaration only the workspace reads to contract/artifactsworkspace.ts",
    ).toEqual([]);
  });
});
