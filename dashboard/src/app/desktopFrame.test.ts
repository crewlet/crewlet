/**
 * The frame loads its desktop half only inside the app and hears the app
 * through it.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { resetHandoffForTest } from "~/lib/desktop/handoff.ts";
import { afterMicrotasks, eventually } from "~/test/settle.ts";
import { hearDesktop } from "./desktopFrame.ts";

const frame = { openAssistant: () => {}, fold: () => {} };

beforeEach(() => {
  resetHandoffForTest();
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["file.list"] as never,
    permission: vi.fn(),
    invoke: vi.fn(() => new Promise(() => {})) as never,
    on: vi.fn(() => () => {}) as never,
  };
});

afterEach(() => {
  delete window.crewletDesktop;
});

// THE LOADED HALF HEARS THE APP, AND STOPPING STOPS IT: one stopped before it
// loaded never starts. Mutation: listen after a stop, or never stop, and this
// fails.
test("the loaded half hears the app until the frame stops it", async () => {
  const off = vi.fn();
  const listenToDesktop = vi.fn(() => off);
  const stop = hearDesktop(frame, async () => ({ listenToDesktop }));
  await eventually(() => expect(listenToDesktop).toHaveBeenCalledOnce());
  expect(listenToDesktop).toHaveBeenCalledWith(frame);
  stop();
  expect(off).toHaveBeenCalledOnce();

  const late = vi.fn(() => off);
  hearDesktop(frame, async () => ({ listenToDesktop: late }))();
  await afterMicrotasks();
  expect(late).not.toHaveBeenCalled();
});
