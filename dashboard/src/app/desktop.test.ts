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
  fileSaved,
  heldFile,
  keepFilesOf,
  letGoPlan,
  onHandedFile,
  resetHandoffForTest,
  waitingFile,
} from "~/lib/desktop/handoff.ts";
import { bindTurn, holdScope, takeFiles } from "~/lib/desktop/scopes.ts";
import { eventually } from "~/test/settle.ts";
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
  const invoke = app(["file.taken", "file.hold"], async (m) =>
    m === "file.hold" ? { held: true } : { taken: true },
  );
  keyStep();
  expect(receiveFile(file())).toBe(true);
  expect(invoke).toHaveBeenCalledWith("file.hold", { fileId: "f-1" });
  expect(takeFiles(scope)).toEqual({ attached: [], ready: ["AuthKey_ABC123.p8"], downloaded: [] });
  // NOT A PAGE'S UNTIL ITS STEP'S BUTTON OFFERS IT.
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")?.text).toBe(pem);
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
  app(["file.taken", "file.hold"], async () => ({ held: true }));
  expect(receiveFile(file({ data: btoa("\u00ff\u00fe\u00fd") }))).toBe(false);
  expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
});

test("a hold the app refuses as stale lets the file go, reported in Downloads", async () => {
  app(["file.taken", "file.hold"], async () => {
    throw { name: "CrewletDesktopError", code: "stale", message: "already saved" };
  });
  keyStep();
  expect(receiveFile(file())).toBe(true);
  await eventually(() =>
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull(),
  );
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: ["AuthKey_ABC123.p8"] });
});

test("a held file is let go at the app's hold limit, and with its plan or conversation", () => {
  vi.useFakeTimers();
  try {
    app(["file.taken", "file.hold"], async () => ({ held: true }));
    keyStep();
    expect(receiveFile(file())).toBe(true);
    vi.advanceTimersByTime(FILE_HOLD_MS - 1);
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).not.toBeNull();
    vi.advanceTimersByTime(1);
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
    expect(takeFiles(scope).downloaded).toEqual(["AuthKey_ABC123.p8"]);

    expect(receiveFile(file())).toBe(true);
    keepFilesOf("c1", "p1");
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).not.toBeNull();
    keepFilesOf("c1", "p2");
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
    expect(receiveFile(file())).toBe(true);
    keepFilesOf("c2", "p1");
    expect(waitingFile("app_store_connect", "private_key", "p1", "private_key")).toBeNull();
  } finally {
    vi.useRealTimers();
  }
});

test("a file a page fills as it arrives is named once, attached", () => {
  app(["file.taken", "file.hold"], async () => ({ held: true }));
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
  app(["file.taken", "file.hold"], async () => ({ held: true }));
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
  app(["file.taken", "file.hold"], async () => ({ held: true }));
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
