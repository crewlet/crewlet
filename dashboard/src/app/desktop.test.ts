/**
 * The frame hears the desktop app: its browser folds the rail for a while,
 * its shortcut opens Ask Crewlet, and a file a plan step downloaded is held for
 * the plan's step whose page takes it, for this tab's own scope only, with its
 * name, never its bytes, kept for the report.
 */

import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { FILE_HOLD_MS, type CrewletDesktop, type EventPayloads } from "~/lib/desktop/bridge.ts";
import {
  armFile,
  fileFilled,
  fileReleased,
  fileSaved,
  heldFile,
  heldListed,
  keepFilesOf,
  letGoPlan,
  onHandedFile,
  onHeldList,
  readFile,
  readHeld,
  reloadHandoffForTest,
  resetHandoffForTest,
  waitingFile,
} from "~/lib/desktop/handoff.ts";
import { bindTurn, holdScope, takeFiles } from "~/lib/desktop/scopes.ts";
import { afterMicrotasks, eventually } from "~/test/settle.ts";
import { frontSite, frontTab, resetFrontForTest } from "~/lib/desktop/front.ts";
import { listenToDesktop } from "./desktop.ts";
import { receiveFile } from "./desktopSteps.ts";
import { foldForBrowser, setRailShape, useRailShape } from "./sidebar/railShape.ts";

const scope = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";
const pem = "-----BEGIN PRIVATE KEY-----\nMIGTAgEAMBMG\n-----END PRIVATE KEY-----\n";

const file = (
  over: Partial<EventPayloads["file.received"]> = {},
): EventPayloads["file.received"] => ({
  scopeId: scope,
  fileId: "f-1",
  name: "AuthKey_ABC123.p8",
  mime: "application/octet-stream",
  size: pem.length,
  data: btoa(pem),
  savedAs: "AuthKey_ABC123.p8",
  ...over,
});

beforeEach(() => {
  sessionStorage.clear();
  resetHandoffForTest();
});

afterEach(() => {
  delete window.crewletDesktop;
});

/** The app, offering `capabilities`, whose calls `invoke` answers. */
function app(capabilities: string[], invoke: (method: string) => Promise<unknown>) {
  const spy = vi.fn(invoke);
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: capabilities as never,
    permission: vi.fn(),
    invoke: spy as never,
    on: vi.fn(() => () => {}) as never,
  };
  return spy;
}

/** A step of this tab whose download goes to the private key's field, in plan p1 of conversation c1. */
function keyStep(field = "private_key") {
  holdScope({
    scopeId: scope,
    kind: "app_store_connect",
    upload: {
      field,
      path: ["company", "integrations", "app_store_connect"],
      query: {},
      plan: "p1",
      step: "private_key",
    },
  });
  bindTurn(scope, "c1", "t1");
}

test("a downloaded file is held for its step's page, offered only by its step, and the app drops its copy only once that page saves it", async () => {
  const until = Date.now() + FILE_HOLD_MS;
  const invoke = app(["file.taken", "file.hold"], async (m) =>
    m === "file.hold" ? { held: true, until } : { taken: true },
  );
  keyStep();
  expect(receiveFile(file())).toBe(true);
  expect(invoke).toHaveBeenCalledWith("file.hold", { fileId: "f-1" });
  await eventually(() =>
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.where).toEqual({
      at: "app",
      until,
    }),
  );
  expect(takeFiles(scope)).toEqual({ attached: [], ready: ["AuthKey_ABC123.p8"], downloaded: [] });
  // NOT A PAGE'S UNTIL ITS STEP'S BUTTON OFFERS IT.
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(
    await readFile(waitingFile("app_store_connect", "private_key", "p1", "private_key")!),
  ).toBe(pem);
  expect(armFile("app_store_connect", "private_key", "p1", "private_key")).toBe(true);
  const held = heldFile("app_store_connect", "private_key")!;
  fileFilled(held);
  expect(takeFiles(scope)).toEqual({ attached: ["AuthKey_ABC123.p8"], ready: [], downloaded: [] });
  expect(invoke).not.toHaveBeenCalledWith("file.taken", expect.anything());
  fileSaved(held);
  expect(invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" });
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
  expect(JSON.stringify(sessionStorage)).not.toContain("PRIVATE KEY");
  expect(JSON.stringify(sessionStorage)).not.toContain(btoa(pem));
});

test("a file no step here can take, or one an app cannot hold, is left with the app and reported in Downloads", () => {
  app(["file.taken"], async () => ({ taken: true }));
  expect(receiveFile(file())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: [] });
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  expect(receiveFile(file())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: ["AuthKey_ABC123.p8"] });
  keyStep();
  // AN OLDER APP, with no file.hold, saves it to Downloads after its own wait.
  expect(receiveFile(file())).toBe(false);
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: ["AuthKey_ABC123.p8"] });
  app(["file.taken", "file.hold"], async () => ({ held: true, until: Date.now() + FILE_HOLD_MS }));
  expect(receiveFile(file({ data: btoa("\u00ff\u00fe\u00fd") }))).toBe(false);
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
});

// A HOLD THE APP REFUSES (stale: it saved its copy to Downloads already) is
// read back from the app's own list, and the step says the file is there.
test("a hold the app refuses is read back from the app, which no longer holds the file", async () => {
  app(["file.taken", "file.hold", "file.list"], async (m) => {
    if (m === "file.list") return { files: [] };
    throw { name: "CrewletDesktopError", code: "stale", message: "already saved" };
  });
  keyStep();
  expect(receiveFile(file())).toBe(true);
  await eventually(() =>
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.where).toEqual({
      at: "downloads",
    }),
  );
  expect(armFile("app_store_connect", "private_key", "p1", "private_key")).toBe(false);
});

// THE APP SAYS WHERE A FILE WENT (file.released): left to its copy in
// Downloads, or taken; and a file goes with its plan or conversation.
// Mutation: keep a released file offered, and this fails.
test("a file the app releases says where it went, and a file goes with its plan or conversation", async () => {
  app(["file.taken", "file.hold"], async () => ({ held: true, until: Date.now() + FILE_HOLD_MS }));
  keyStep();
  expect(receiveFile(file())).toBe(true);
  fileReleased({
    fileId: "f-1",
    name: "AuthKey_ABC123.p8",
    reason: "downloads",
    savedAs: "AuthKey_ABC123 (2).p8",
  });
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.where).toEqual({
    at: "downloads",
  });
  expect(armFile("app_store_connect", "private_key", "p1", "private_key")).toBe(false);
  fileReleased({ fileId: "f-1", name: "AuthKey_ABC123.p8", reason: "taken", savedAs: null });
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();

  expect(receiveFile(file())).toBe(true);
  keepFilesOf("c1", "p1");
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).not.toBeNull();
  keepFilesOf("c1", "p2");
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
  expect(receiveFile(file())).toBe(true);
  keepFilesOf("c2", "p1");
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
});

// A RELOADED TAB FINDS ITS FILE AGAIN: the route survives in session storage
// and the bytes are read from the app (file.get), never from storage. One the
// app no longer lists went to Downloads while the tab was away. A copy to
// Downloads is the app's, and the step says its name. Mutation: keep routes
// in memory only, or read the bytes from storage, and this fails.
test("a reloaded tab finds the held file again through the app, and one it holds no more is in Downloads", async () => {
  const until = Date.now() + FILE_HOLD_MS;
  const listed = [
    {
      fileId: "f-1",
      scopeId: scope,
      name: "AuthKey_ABC123.p8",
      mime: "x",
      size: 1,
      until,
      savedAs: "AuthKey_ABC123.p8",
    },
  ];
  const invoke = app(["file.taken", "file.hold", "file.list", "file.get"], async (m) => {
    if (m === "file.hold") return { held: true, until };
    if (m === "file.list") return { files: listed };
    if (m === "file.get") return { ...listed[0]!, data: btoa(pem) };
    return { taken: true };
  });
  keyStep();
  expect(receiveFile(file())).toBe(true);
  reloadHandoffForTest();
  await readHeld();
  const found = waitingFile("app_store_connect", "private_key", "p1", "private_key")!;
  expect(found.where).toEqual({ at: "app", until });
  expect(armFile("app_store_connect", "private_key", "p1", "private_key")).toBe(true);
  expect(await readFile(heldFile("app_store_connect", "private_key")!)).toBe(pem);
  expect(invoke).toHaveBeenCalledWith("file.get", { fileId: "f-1" });
  expect(JSON.stringify(sessionStorage)).not.toContain(btoa(pem));
  listed.length = 0;
  await readHeld();
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.where.at).toBe(
    "downloads",
  );
});

test("a file a page fills as it arrives is named once, attached", () => {
  app(["file.taken", "file.hold"], async () => ({ held: true, until: Date.now() + FILE_HOLD_MS }));
  keyStep();
  const stop = onHandedFile(() => {
    const ready = waitingFile("app_store_connect", "private_key", "p1", "private_key");
    if (ready) fileFilled(ready);
  });
  expect(receiveFile(file())).toBe(true);
  stop();
  expect(takeFiles(scope)).toEqual({ attached: ["AuthKey_ABC123.p8"], ready: [], downloaded: [] });
});

test("a newer file for the same step replaces one never saved", () => {
  app(["file.taken", "file.hold"], async () => ({ held: true, until: Date.now() + FILE_HOLD_MS }));
  keyStep();
  expect(receiveFile(file({ fileId: "f-1", name: "first.p8" }))).toBe(true);
  expect(receiveFile(file({ fileId: "f-2", name: "second.p8" }))).toBe(true);
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.name).toBe(
    "second.p8",
  );
});

test("the browser folds the rail and the shortcut opens Ask Crewlet, in the app only", () => {
  const handlers = new Map<string, (p: unknown) => void>();
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["layout.changed", "ask.open", "file.received", "browser.stopped"],
    permission: vi.fn(),
    invoke: vi.fn() as unknown as CrewletDesktop["invoke"],
    on: ((event: string, handler: (p: unknown) => void) => {
      handlers.set(event, handler);
      return () => handlers.delete(event);
    }) as unknown as CrewletDesktop["on"],
  };
  const open = vi.fn();
  const fold = vi.fn();
  const stop = listenToDesktop({ openAssistant: open, fold });
  handlers.get("ask.open")?.({ source: "shortcut" });
  expect(open).toHaveBeenCalledTimes(1);
  handlers.get("layout.changed")?.({ browserOpen: true, dashboardWidth: 600, browserWidth: 800 });
  expect(fold).toHaveBeenLastCalledWith(true);
  expect([...handlers.keys()].sort()).toEqual([
    "ask.open",
    "browser.stopped",
    "file.received",
    "layout.changed",
  ]);
  stop();
  expect(handlers.size).toBe(0);
  expect(fold).toHaveBeenLastCalledWith(false);
});

test("a resize while the app's browser is open keeps the rail the reader unfolded", () => {
  const handlers = new Map<string, (p: unknown) => void>();
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["layout.changed"],
    permission: vi.fn(),
    invoke: vi.fn() as unknown as CrewletDesktop["invoke"],
    on: ((event: string, handler: (p: unknown) => void) => {
      handlers.set(event, handler);
      return () => handlers.delete(event);
    }) as unknown as CrewletDesktop["on"],
  };
  const { result } = renderHook(() => useRailShape());
  const stop = listenToDesktop({ openAssistant: vi.fn(), fold: foldForBrowser });
  const layout = (browserOpen: boolean, dashboardWidth: number) =>
    act(() => handlers.get("layout.changed")?.({ browserOpen, dashboardWidth, browserWidth: 800 }));
  layout(true, 600);
  expect(result.current).toBe("compact");
  act(() => setRailShape("full"));
  layout(true, 640);
  expect(result.current).toBe("full");
  layout(false, 1400);
  layout(true, 600);
  expect(result.current).toBe("compact");
  act(() => stop());
  expect(result.current).toBe("full");
});

// A HELD FILE IS ITS PLAN STEP'S: only that step's button offers it, its page
// takes it once, and stopping its plan lets it go. Mutation: arm by slot alone,
// keep a filled file offered, or keep a stopped plan's file, and this fails.
test("a held file is offered only by its own plan step, taken once, and let go with its stopped plan", () => {
  app(["file.taken", "file.hold"], async () => ({ held: true, until: Date.now() + FILE_HOLD_MS }));
  keyStep();
  expect(receiveFile(file())).toBe(true);
  expect(armFile("app_store_connect", "private_key", "p2", "private_key")).toBe(false);
  expect(waitingFile("app_store_connect", "private_key", "p2", "private_key")).toBeNull();
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(armFile("app_store_connect", "private_key", "p1", "private_key")).toBe(true);
  const held = heldFile("app_store_connect", "private_key")!;
  fileFilled(held);
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBe(held);
  letGoPlan("p1");
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
  expect(takeFiles(scope).downloaded).toEqual(["AuthKey_ABC123.p8"]);
});

// A FILE ROUTED WHILE THE APP'S LIST IS ON ITS WAY is not taken for one that
// left: the list was asked for before the app held it, so its absence there
// says nothing. Mutation: read every routed file missing from any list as gone
// to Downloads, and this fails.
test("a file routed while the app's list is on its way stays held by the app", async () => {
  let answer: (v: unknown) => void = () => {};
  app(["file.list", "file.hold"], (method: string) =>
    method === "file.list"
      ? new Promise((done) => (answer = done))
      : Promise.resolve({ held: true, until: Date.now() + FILE_HOLD_MS }),
  );
  keyStep();
  const listing = readHeld();
  receiveFile(file());
  await eventually(() => waitingFile("app_store_connect", "private_key", "p1", "private_key"));
  answer({ files: [] });
  await listing;
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.where.at).toBe(
    "app",
  );
});

// NO FILE ROUTED IS FINAL ONLY ONCE THE APP SAID WHAT IT HOLDS: before its
// list answers a step may yet learn of one, an app that cannot list says
// nothing more, and a list never answered is waited on for five seconds.
// Mutation: call it final before the list answers, or wait on it for ever,
// and this fails.
test("no file routed is final once the app's list answered, or did not answer in time", async () => {
  vi.useFakeTimers();
  try {
    expect(heldListed()).toBe(true);
    let answer: (v: unknown) => void = () => {};
    app(["file.list"], () => new Promise((done) => (answer = done)));
    expect(heldListed()).toBe(false);
    const listing = readHeld();
    await vi.advanceTimersByTimeAsync(4_000);
    expect(heldListed()).toBe(false);
    answer({ files: [] });
    await listing;
    expect(heldListed()).toBe(true);

    reloadHandoffForTest();
    app(["file.list"], () => new Promise(() => {}));
    void readHeld();
    await vi.advanceTimersByTimeAsync(4_999);
    expect(heldListed()).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(heldListed()).toBe(true);
  } finally {
    vi.useRealTimers();
  }
});

// THE WAIT STARTS WITH THE FIRST PAGE THAT ASKS, whoever asks the app: a key
// step listening while nothing has asked the app what it holds (its frame's
// half still loading, or never loaded) has its answer within five seconds.
// Mutation: start the wait only when the app is asked, and this fails.
test("a page listening for the app's list has it final within five seconds, asked or not", async () => {
  vi.useFakeTimers();
  try {
    app(["file.list"], () => new Promise(() => {}));
    const off = onHeldList(() => {});
    expect(heldListed()).toBe(false);
    await vi.advanceTimersByTimeAsync(4_999);
    expect(heldListed()).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(heldListed()).toBe(true);
    off();
  } finally {
    vi.useRealTimers();
  }
});

// THE TAB IN FRONT FROM THE START: the frame reads the browser's state once,
// and an event that arrived first is newer than that read and wins. Mutation:
// skip the read, or let it overwrite the event, and a question names a page
// that is no longer in front.
test("the tab in front is read once as the frame starts, and an earlier event wins over that read", async () => {
  const handlers = new Map<string, (p: unknown) => void>();
  let answer: (state: unknown) => void = () => {};
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.changed", "browser.state"],
    permission: vi.fn(),
    invoke: vi.fn(
      () => new Promise((done) => (answer = done)),
    ) as unknown as CrewletDesktop["invoke"],
    on: ((event: string, handler: (p: unknown) => void) => {
      handlers.set(event, handler);
      return () => handlers.delete(event);
    }) as unknown as CrewletDesktop["on"],
  };
  const frame = { openAssistant: vi.fn(), fold: vi.fn() };
  let stop = listenToDesktop(frame);
  answer({ open: true, url: "https://docs.example.com/a", title: "A" });
  await eventually(() => expect(frontSite()).toBe("docs.example.com"));
  stop();

  resetFrontForTest();
  stop = listenToDesktop(frame);
  handlers.get("browser.changed")?.({
    open: true,
    url: "https://other.example.com/b",
    title: "B",
    loading: false,
    scopeId: null,
  });
  answer({ open: true, url: "https://docs.example.com/a", title: "A" });
  await afterMicrotasks();
  expect(frontSite()).toBe("other.example.com");
  stop();
  resetFrontForTest();
});

// THE TAB IN FRONT BY ITS ID, AND WHETHER ASK CREWLET WORKS THERE, from the
// first read: a frame that starts mid-run knows the run at once, and each
// event names the tab in front as the app's `activeTabId`. Mutation: drop the
// id from either, or read a state as nobody working, and a question reads a
// page by no tab, or one Ask Crewlet works in.
test("the frame knows the tab in front by its id and the run working there from its first read", async () => {
  const handlers = new Map<string, (p: unknown) => void>();
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.changed", "browser.state"],
    permission: vi.fn(),
    invoke: vi.fn(async () => ({
      open: true,
      url: "https://docs.example.com/a",
      title: "A",
      tabId: "tab-1",
      scopeId: "scope-1",
    })) as unknown as CrewletDesktop["invoke"],
    on: ((event: string, handler: (p: unknown) => void) => {
      handlers.set(event, handler);
      return () => handlers.delete(event);
    }) as unknown as CrewletDesktop["on"],
  };
  const stop = listenToDesktop({ openAssistant: vi.fn(), fold: vi.fn() });
  try {
    await eventually(() =>
      expect(frontTab()).toEqual({
        open: true,
        url: "https://docs.example.com/a",
        title: "A",
        tabId: "tab-1",
        working: true,
      }),
    );
    const changed: EventPayloads["browser.changed"] = {
      open: true,
      url: "https://docs.example.com/b",
      title: "B",
      loading: false,
      scopeId: null,
      activeTabId: "tab-2",
    };
    handlers.get("browser.changed")?.(changed);
    expect(frontTab()).toMatchObject({ tabId: "tab-2", working: false });
  } finally {
    stop();
    resetFrontForTest();
  }
});
