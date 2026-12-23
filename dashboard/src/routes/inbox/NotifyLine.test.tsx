/**
 * The Inbox's word about notifications: offered where this browser could give
 * them and does not, said where they stopped, and nothing anywhere else.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { NotifyLine } from "./NotifyLine.tsx";
import { setPushMarker, type PushMarker } from "~/lib/push.ts";
import { TestClient } from "~/test/client.tsx";
import {
  installPushBrowser,
  pushEngine,
  removePushBrowser,
  servePush,
  type PushBrowser,
  type PushEngine,
} from "~/test/push.ts";
import { settled } from "~/test/settle.ts";

const { reader } = vi.hoisted(() => ({ reader: { is: "p-1" } }));
vi.mock("~/lib/reader.ts", async (original) => ({
  ...(await original<typeof import("~/lib/reader.ts")>()),
  useReader: () => reader.is,
}));

const MINE: PushMarker = { person: "p-1", device: "d-1", groups: ["needs_you"] };
const ACCOUNT = "#/account?section=notifications";

let browser: PushBrowser;
let engine: PushEngine;

beforeEach(() => {
  localStorage.clear();
  browser = installPushBrowser();
  engine = pushEngine();
  servePush(engine);
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  removePushBrowser();
});

async function drawn(): Promise<HTMLElement | null> {
  render(
    <TestClient>
      <NotifyLine />
    </TestClient>,
  );
  await settled(() => engine.sent.length);
  return screen.queryByRole("link");
}

test("a browser that could give them is offered them, where they are turned on", async () => {
  const link = await drawn();
  expect(link?.textContent).toBe("Get notifications here");
  expect(link?.getAttribute("href")).toBe(ACCOUNT);
});

test("so is an iPhone's tab, whose way there is on that page", async () => {
  Reflect.deleteProperty(globalThis, "PushManager");
  Object.defineProperty(navigator, "standalone", { configurable: true, value: false });
  expect((await drawn())?.textContent).toBe("Get notifications here");
});

// SILENCE READS AS NOTHING WAITING, to somebody who turned them on.
test("one that stopped says so", async () => {
  setPushMarker({ ...MINE, ended: true });
  const link = await drawn();
  expect(link?.textContent).toBe("Notifications stopped here");
  expect(link?.getAttribute("href")).toBe(ACCOUNT);
});

test("one that gives them already says nothing, and asks nothing", async () => {
  setPushMarker(MINE);
  expect(await drawn()).toBeNull();
  expect(engine.sent).toEqual([]);
});

test("one that gives them to somebody else is offered them", async () => {
  setPushMarker({ ...MINE, person: "p-2" });
  expect((await drawn())?.textContent).toBe("Get notifications here");
});

// AN OFFER NOBODY CAN TAKE UP is a dead end met on every visit.
test("an engine that sends none offers none", async () => {
  engine.available = false;
  expect(await drawn()).toBeNull();
});

test.each<[string, () => void]>([
  ["refuses them", () => (browser.permission = "denied")],
  ["has none", () => void Reflect.deleteProperty(globalThis, "PushManager")],
])("a browser that %s is offered none, and asks nothing", async (_what, arrange) => {
  arrange();
  expect(await drawn()).toBeNull();
  expect(engine.sent).toEqual([]);
});
