/**
 * The desktop app is feature-detected, never assumed: no bridge, another
 * protocol, or a capability the app does not list all read as no app, and
 * the bridge's refusals are plain objects with a known code.
 */

import { afterEach, expect, test, vi } from "vitest";
import type { CrewletDesktop } from "./bridge.ts";
import { desktop, hasDesktop, invokeDesktop, isDesktopError, onDesktop } from "./desktop.ts";

function fakeDesktop(
  capabilities: CrewletDesktop["capabilities"],
  invoke: CrewletDesktop["invoke"] = vi.fn() as unknown as CrewletDesktop["invoke"],
  on: CrewletDesktop["on"] = vi.fn(() => () => {}) as unknown as CrewletDesktop["on"],
): CrewletDesktop {
  return {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities,
    permission: vi.fn(),
    invoke,
    on,
  };
}

afterEach(() => {
  delete window.crewletDesktop;
});

test("a plain browser has no app, and nothing it offers", async () => {
  expect(desktop()).toBeNull();
  expect(hasDesktop("browser.begin")).toBe(false);
  expect(onDesktop("ask.open", () => {})).toBeTypeOf("function");
  await expect(
    invokeDesktop("browser.begin", { title: "t", sites: ["a.example"] }),
  ).rejects.toMatchObject({
    name: "CrewletDesktopError",
    code: "unsupported",
  });
});

test("an app speaking another protocol is no app", () => {
  window.crewletDesktop = {
    ...fakeDesktop(["browser.begin"]),
    protocol: 2,
  } as unknown as CrewletDesktop;
  expect(desktop()).toBeNull();
  expect(hasDesktop("browser.begin")).toBe(false);
});

test("a capability is used only where the app lists it", async () => {
  const invoke = vi.fn(async () => ({ scopeId: "s" }));
  const on = vi.fn(() => () => {});
  window.crewletDesktop = fakeDesktop(
    ["browser.begin", "ask.open"],
    invoke as unknown as CrewletDesktop["invoke"],
    on as unknown as CrewletDesktop["on"],
  );
  expect(hasDesktop("browser.begin")).toBe(true);
  expect(hasDesktop("browser.read")).toBe(false);
  await expect(
    invokeDesktop("browser.begin", { title: "t", sites: ["a.example"] }),
  ).resolves.toEqual({
    scopeId: "s",
  });
  await expect(invokeDesktop("browser.read", {})).rejects.toMatchObject({ code: "unsupported" });
  expect(invoke).toHaveBeenCalledTimes(1);
  onDesktop("ask.open", () => {});
  onDesktop("file.received", () => {});
  expect(on).toHaveBeenCalledTimes(1);
});

test("the bridge's refusal is a plain object with its code, and anything else is failed", async () => {
  const refusal = { name: "CrewletDesktopError", code: "denied", message: "No." };
  expect(isDesktopError(refusal)).toBe(true);
  expect(isDesktopError(new Error("No."))).toBe(false);
  expect(isDesktopError({ ...refusal, code: "made-up" })).toBe(false);
  window.crewletDesktop = fakeDesktop(["browser.end"], (async () => {
    throw new Error("boom");
  }) as unknown as CrewletDesktop["invoke"]);
  await expect(invokeDesktop("browser.end", { scopeId: "s" })).rejects.toMatchObject({
    name: "CrewletDesktopError",
    code: "failed",
  });
});
