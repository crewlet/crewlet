/**
 * What jsdom does not provide, and the component suites need — how long a
 * wait in one may take before it is called hung, and the gate that holds
 * every case to what it writes to the console.
 *
 * Kept to the genuine gaps. A polyfill that changes behaviour rather than
 * supplying a missing API would make the suite agree with a browser nobody
 * runs.
 */

import { configure } from "@testing-library/react";
import { afterAll, afterEach, expect } from "vitest";
import { WAIT_BOUND_MS } from "./bounds.ts";
import { installConsoleGate, verdict } from "./console.ts";

// Every `findBy…` and `waitFor` in the suite, rather than a figure per call:
// the one-second default is a wall-clock budget on rendering work, and the
// cases that had already outgrown it each carried an override of their own.
// `bounds.ts` says what the figure is anchored to.
//
// AND NONE STARTS INSIDE AN OPEN `act`. Testing Library turns the act
// environment off for the length of a wait, so while the act around it is
// still open any state change makes React say the environment is "not
// configured to support act(...)": a red case only when one happens to land
// there. Nothing but an open act sets the flag in this suite (`testing.tsx`),
// so a wait that finds it set is refused every time instead.
configure(({ asyncWrapper }) => ({
  asyncUtilTimeout: WAIT_BOUND_MS,
  asyncWrapper: (wait) => {
    const { IS_REACT_ACT_ENVIRONMENT: open } = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
    if (!open) return asyncWrapper(wait);
    return Promise.reject(
      new Error(
        "a findBy or waitFor was started inside act(): wait for the element first, then act on it",
      ),
    );
  },
}));

// THE CONSOLE IS PART OF EVERY CASE'S RESULT: whatever a case writes to
// `console.error` or `console.warn` fails it unless it declared it — see
// `console.ts`. Judged AFTER every other `afterEach` of the case (Vitest runs
// after-hooks last-registered first, its `sequence.hooks` default of
// "stack", and this file's are registered before any suite's), so what an
// unmount says in a suite's `cleanup()` is the case's too, and once more
// after the file, for what was said after its last case ended.
installConsoleGate(() => expect.getState().currentTestName);
const judge = () => {
  const problems = verdict();
  if (problems.length > 0) throw new Error(problems.join("\n"));
};
afterEach(judge);
afterAll(judge);

// A LINK A CASE FOLLOWED MOVES THE ADDRESS IN THAT CASE. jsdom follows a
// clicked link on a later turn of the event loop, which a run of cases that
// await nothing never gives it, so the move landed in whichever case waited
// first, under the screen it had mounted. Each case ends with that turn, and
// the address goes back to where the suite's own hooks left it.
//
// The loop's own `setImmediate`, which jsdom queues on, taken before any case
// can install a fake one.
const nextTurn = globalThis.setImmediate.bind(globalThis);
afterEach(async () => {
  if (typeof location === "undefined") return;
  const left = location.href;
  await new Promise<void>((resolve) => void nextTurn(resolve));
  if (location.href !== left) history.replaceState(null, "", left);
});

// jsdom implements neither. Both are read at module scope by layout-aware
// components, so their absence is a throw rather than a wrong answer.
//
// A TYPE TEST, NOT A KEY TEST, for `matchMedia`: the environment copies
// jsdom's window onto the global with the key PRESENT and the value
// `undefined`, so `"matchMedia" in globalThis` was true, this stub was never
// installed, and every caller met `undefined` — which the ones that spelled
// `matchMedia?.()` survived and the rest never ran under test at all.
if (typeof globalThis.matchMedia !== "function") {
  Object.defineProperty(globalThis, "matchMedia", {
    // CONFIGURABLE, so a suite can stand at a width (`installWindow` in
    // `testing.tsx`) and put this back afterwards: a non-configurable property
    // refuses to be redefined, and the suite dies before its first assertion.
    configurable: true,
    writable: true,
    value: (query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }),
  });
}

if (!("ResizeObserver" in globalThis)) {
  Object.defineProperty(globalThis, "ResizeObserver", {
    writable: true,
    value: class {
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    },
  });
}

// jsdom lays nothing out, so it has no `scrollIntoView` at all — and a caller
// that brings something into view (a span's detail stacked under the rows,
// the list cursor) meets `undefined` and throws. A no-op is the honest
// stand-in: there is no viewport to move. A suite that asserts the scroll
// replaces it for itself. A suite in the node environment has no DOM at all.
if (typeof Element !== "undefined" && typeof Element.prototype.scrollIntoView !== "function") {
  Element.prototype.scrollIntoView = function scrollIntoView(): void {};
}

// Likewise an element's `scrollTo`: nothing to move, and a suite that asserts
// the scroll replaces it for itself.
if (typeof Element !== "undefined" && typeof Element.prototype.scrollTo !== "function") {
  Element.prototype.scrollTo = function scrollTo(): void {};
}

if (!("scrollTo" in globalThis)) {
  Object.defineProperty(globalThis, "scrollTo", { writable: true, value: () => {} });
}

// Web Storage is the third gap, and the one that only shows up on somebody
// else's machine. jsdom exposes it from the document's ORIGIN, so whether it
// is there depends on how the environment was constructed rather than on the
// version: two suites that stored a value there passed every local run and
// failed in CI with `localStorage is undefined`, which is a property of the
// runner, not of the code under test.
//
// An in-memory Storage rather than a mock: the production reads are wrapped
// in try/catch precisely because a real browser can refuse them, so a test
// double that cannot store would exercise the fallback on every run and never
// the path an operator actually takes.
// The test is the VALUE, not the key. In CI the property is present and
// holds undefined, so an `in` check — which is what the two guards above can
// safely use — skipped this polyfill entirely and the suites failed exactly
// as they had before it existed. Reading it can also throw, which is the same
// reason every production read of it is wrapped in try/catch.
//
// sessionStorage has exactly the same origin dependence, and it is filled by
// the same factory rather than a second copy, so the two areas cannot come to
// behave differently in the suite while they behave the same in a browser.
// Each area gets its OWN map: a key written to one must not be readable from
// the other.
type StorageArea = "localStorage" | "sessionStorage";

function storageMissing(area: StorageArea): boolean {
  try {
    return !globalThis[area];
  } catch {
    return true;
  }
}

function memoryStorage(): Storage {
  const store = new Map<string, string>();
  return {
    get length() {
      return store.size;
    },
    key: (index: number) => [...store.keys()][index] ?? null,
    getItem: (key: string) => store.get(key) ?? null,
    setItem: (key: string, value: string) => void store.set(key, String(value)),
    removeItem: (key: string) => void store.delete(key),
    clear: () => store.clear(),
  };
}

for (const area of ["localStorage", "sessionStorage"] as const) {
  if (storageMissing(area)) {
    Object.defineProperty(globalThis, area, { writable: true, value: memoryStorage() });
  }
}

// A RANGE HAS NO LAYOUT EITHER, and the rich editor measures one to keep the
// caret in view and to place what floats beside it. An empty rectangle is
// what a browser answers for a collapsed range in a hidden element, so it is
// a value rather than a pretence; a suite in the node environment has no DOM.
if (typeof Range !== "undefined") {
  const empty = () => new DOMRect(0, 0, 0, 0);
  if (typeof Range.prototype.getBoundingClientRect !== "function") {
    Range.prototype.getBoundingClientRect = empty;
  }
  if (typeof Range.prototype.getClientRects !== "function") {
    Range.prototype.getClientRects = () => [] as unknown as DOMRectList;
  }
}
if (typeof document !== "undefined" && typeof document.elementFromPoint !== "function") {
  document.elementFromPoint = () => null;
}
