/**
 * The frame hears the desktop app: its browser folds the rail for a while,
 * its shortcut opens Ask Crewlet, and a file a plan step downloaded is held for
 * the plan's step whose page takes it, for this tab's own scope only, with its
 * name, never its bytes, kept for the report.
 */

import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { FILE_TAKE_MS, type CrewletDesktop, type EventPayloads } from "~/lib/desktop/bridge.ts";
import { fileFilled, fileSaved, heldFile, resetHandoffForTest } from "~/lib/desktop/handoff.ts";
import { holdScope, takeFiles } from "~/lib/desktop/scopes.ts";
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

test("a downloaded file is held for its step's page, named ready, and the app drops its copy only once that page saves it", () => {
  const invoke = vi.fn(async () => ({ taken: true }));
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["file.taken"],
    permission: vi.fn(),
    invoke: invoke as never,
    on: vi.fn(() => () => {}) as never,
  };
  holdScope({
    scopeId: scope,
    kind: "app_store_connect",
    upload: {
      field: "private_key",
      path: ["company", "integrations", "app_store_connect"],
      query: {},
    },
  });
  expect(receiveFile(file())).toBe(true);
  expect(takeFiles(scope)).toEqual({ attached: [], ready: ["AuthKey_ABC123.p8"], downloaded: [] });
  const held = heldFile("app_store_connect", "private_key");
  expect(held?.text).toBe(pem);
  fileFilled(held!);
  expect(invoke).not.toHaveBeenCalled();
  expect(takeFiles(scope)).toEqual({ attached: ["AuthKey_ABC123.p8"], ready: [], downloaded: [] });
  expect(heldFile("app_store_connect", "private_key")).toBe(held);
  fileSaved(held!);
  expect(invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" });
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(JSON.stringify(sessionStorage)).not.toContain("PRIVATE KEY");
  expect(JSON.stringify(sessionStorage)).not.toContain(btoa(pem));
});

test("a file no step here can take is left with the app, and a step of this tab says it went to Downloads", () => {
  expect(receiveFile(file())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: [] });
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  expect(receiveFile(file())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: ["AuthKey_ABC123.p8"] });
  holdScope({
    scopeId: scope,
    kind: "app_store_connect",
    upload: { field: "private_key", path: ["x"], query: {} },
  });
  expect(receiveFile(file({ data: btoa("\u00ff\u00fe\u00fd") }))).toBe(false);
  expect(heldFile("app_store_connect", "private_key")).toBeNull();
  expect(takeFiles(scope)).toEqual({ attached: [], ready: [], downloaded: ["AuthKey_ABC123.p8"] });
});

test("a held file outlives the app's own wait: the app keeps a copy in Downloads, and a stale answer to its save changes nothing", async () => {
  vi.useFakeTimers();
  const invoke = vi.fn(async () => {
    throw { name: "CrewletDesktopError", code: "stale", message: "no longer held" };
  });
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["file.taken"],
    permission: vi.fn(),
    invoke: invoke as never,
    on: vi.fn(() => () => {}) as never,
  };
  try {
    holdScope({
      scopeId: scope,
      kind: "app_store_connect",
      upload: { field: "identity:sre", path: ["x"], query: {} },
    });
    expect(receiveFile(file())).toBe(true);
    vi.advanceTimersByTime(FILE_TAKE_MS * 4);
    const held = heldFile("app_store_connect", "identity:sre");
    expect(held?.name).toBe("AuthKey_ABC123.p8");
    fileSaved(held!);
    await vi.runAllTimersAsync();
    expect(invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" });
    expect(heldFile("app_store_connect", "identity:sre")).toBeNull();
  } finally {
    vi.useRealTimers();
  }
});

test("a newer file for the same step replaces one never saved", () => {
  holdScope({
    scopeId: scope,
    kind: "app_store_connect",
    upload: { field: "private_key", path: ["x"], query: {} },
  });
  expect(receiveFile(file({ fileId: "f-1", name: "first.p8" }))).toBe(true);
  expect(receiveFile(file({ fileId: "f-2", name: "second.p8" }))).toBe(true);
  expect(heldFile("app_store_connect", "private_key")?.name).toBe("second.p8");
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
