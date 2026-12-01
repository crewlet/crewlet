/**
 * The frame hears the desktop app: its browser folds the rail for a while,
 * its shortcut opens Ask Crewlet, and a file a plan step downloaded goes onto
 * the step's form field for this tab's own scope only, with its name, never
 * its bytes, kept for the report.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { CrewletDesktop, EventPayloads } from "~/lib/desktop/bridge.ts";
import { resetHandoffForTest, takeHandedFile } from "~/lib/desktop/handoff.ts";
import { holdScope, takeFiles } from "~/lib/desktop/scopes.ts";
import { listenToDesktop } from "./desktop.ts";
import { receiveFile } from "./desktopSteps.ts";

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

test("a downloaded file goes onto its step's field; the app drops its copy and only the name is kept once the form takes it", () => {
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
  const opened = vi.fn();
  expect(receiveFile(file(), opened)).toBe(true);
  expect(takeFiles(scope)).toEqual({ attached: [], downloaded: [] });
  expect(invoke).not.toHaveBeenCalled();
  expect(takeHandedFile("app_store_connect", "private_key")?.text).toBe(pem);
  expect(invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" });
  expect(opened).toHaveBeenCalledWith(["company", "integrations", "app_store_connect"], {});
  expect(JSON.stringify(sessionStorage)).not.toContain("PRIVATE KEY");
  expect(JSON.stringify(sessionStorage)).not.toContain(btoa(pem));
  expect(takeFiles(scope)).toEqual({ attached: ["AuthKey_ABC123.p8"], downloaded: [] });
});

test("a file no step here can take is left with the app, and a step of this tab says it went to Downloads", () => {
  expect(receiveFile(file(), vi.fn())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], downloaded: [] });
  holdScope({ scopeId: scope, kind: "app_store_connect", upload: null });
  expect(receiveFile(file(), vi.fn())).toBe(false);
  expect(takeFiles(scope)).toEqual({ attached: [], downloaded: ["AuthKey_ABC123.p8"] });
  holdScope({
    scopeId: scope,
    kind: "app_store_connect",
    upload: { field: "private_key", path: ["x"], query: {} },
  });
  expect(receiveFile(file({ data: btoa("\u00ff\u00fe\u00fd") }), vi.fn())).toBe(false);
  expect(takeHandedFile("app_store_connect", "private_key")).toBeNull();
  expect(takeFiles(scope)).toEqual({ attached: [], downloaded: ["AuthKey_ABC123.p8"] });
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
  const stop = listenToDesktop({ openAssistant: open, openPage: vi.fn(), fold });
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
