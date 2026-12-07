/**
 * Whether an element is on screen: one observer at threshold 0 on the
 * viewport, false with no element, true where the browser has none, and the
 * element let go with the hook.
 */

import { cleanup, renderHook } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { NearBy } from "~/test/nearBy.ts";
import { useOnScreen } from "./useOnScreen.ts";

afterEach(() => {
  // UNMOUNTED FIRST: a hook left mounted keeps observing its element into the
  // next cases.
  cleanup();
  vi.unstubAllGlobals();
  NearBy.made = [];
  document.body.replaceChildren();
});

/** An element the stand-in names `panel`. */
function panel(): HTMLElement {
  const el = document.createElement("div");
  el.dataset.path = "panel";
  document.body.append(el);
  return el;
}

// ON SCREEN ONLY WHILE IT INTERSECTS THE VIEWPORT, as one observer says.
// Mutation: answer true always.
test("is on screen only while the element intersects the viewport", () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const el = panel();
  const { result } = renderHook(() => useOnScreen(el));
  expect(result.current).toBe(false);
  NearBy.near("panel");
  expect(result.current).toBe(true);
  NearBy.away("panel");
  expect(result.current).toBe(false);
  expect(NearBy.made).toHaveLength(1);
  expect(NearBy.made[0]!.options).toEqual({ threshold: 0 });
});

test("is off screen with no element, and observes nothing", () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const { result } = renderHook(() => useOnScreen(null));
  expect(result.current).toBe(false);
  expect(NearBy.made).toHaveLength(0);
});

// A BROWSER THAT CANNOT TELL draws what it would draw in view.
test("is on screen where the browser has no observer", () => {
  vi.stubGlobal("IntersectionObserver", undefined);
  const el = panel();
  const { result } = renderHook(() => useOnScreen(el));
  expect(result.current).toBe(true);
});

test("lets the element go when the hook unmounts", () => {
  vi.stubGlobal("IntersectionObserver", NearBy);
  const el = panel();
  const { unmount } = renderHook(() => useOnScreen(el));
  expect(NearBy.made[0]!.targets).toEqual([el]);
  unmount();
  expect(NearBy.made[0]!.targets).toEqual([]);
});
