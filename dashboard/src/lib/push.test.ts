/**
 * What a browser remembers of its notifications, and the two moments a page acts
 * on it: a session taken, and a sign-out.
 */

import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import {
  FORGET_WITHIN_MS,
  forgetPush,
  pushMarker,
  restatePush,
  setPushMarker,
  usePushMarker,
  type PushMarker,
} from "./push.ts";
import { STORAGE_KEYS } from "./storage.ts";
import { afterMicrotasks } from "~/test/settle.ts";

const MINE: PushMarker = { person: "p-1", device: "d-1", groups: ["needs_you", "messages"] };

/** The module that speaks to a push service, and how often it was loaded. */
function device(restate: () => Promise<void> = async () => {}, forget = async () => {}) {
  const module = { restate: vi.fn(restate), forget: vi.fn(forget) };
  return { ...module, load: vi.fn(async () => module) };
}

let session = 0;
/** A session no case before this one was read in. */
const taken = (person = "p-1") => ({ person, lineage: `s-${++session}` });

beforeEach(() => localStorage.clear());
afterEach(() => vi.useRealTimers());

describe("the marker", () => {
  test("is what was set, until it is cleared", () => {
    setPushMarker(MINE);
    expect(pushMarker()).toEqual({ ...MINE, ended: false });
    setPushMarker({ ...MINE, ended: true });
    expect(pushMarker()?.ended).toBe(true);
    setPushMarker(null);
    expect(pushMarker()).toBeNull();
    expect(localStorage.getItem(STORAGE_KEYS.push)).toBeNull();
  });

  // STORAGE IS ANYBODY'S ON THIS ORIGIN'S. Mutation: trust what parses.
  test.each([
    ["no JSON", "{"],
    ["null", "null"],
    ["no person", JSON.stringify({ ...MINE, person: undefined })],
    ["a device that is no id", JSON.stringify({ ...MINE, device: 7 })],
    ["groups that are no list", JSON.stringify({ ...MINE, groups: "messages" })],
    ["no group this build knows", JSON.stringify({ ...MINE, groups: ["weather"] })],
  ])("is nothing where storage holds %s", (_what, text) => {
    localStorage.setItem(STORAGE_KEYS.push, text);
    expect(pushMarker()).toBeNull();
  });

  // A NEWER BUILD'S GROUP is left out, and what this one knows still stands.
  test("keeps the groups this build knows, in the order they are offered", () => {
    localStorage.setItem(
      STORAGE_KEYS.push,
      JSON.stringify({ ...MINE, groups: ["messages", "weather", "needs_you"] }),
    );
    expect(pushMarker()?.groups).toEqual(["needs_you", "messages"]);
  });

  test("a screen follows it, in this tab and from another", () => {
    const { result } = renderHook(usePushMarker);
    expect(result.current).toBeNull();
    act(() => setPushMarker(MINE));
    expect(result.current?.device).toBe("d-1");
    act(() => {
      localStorage.removeItem(STORAGE_KEYS.push);
      window.dispatchEvent(new StorageEvent("storage", { key: STORAGE_KEYS.push }));
    });
    expect(result.current).toBeNull();
  });
});

describe("a session taken", () => {
  // MOST BROWSERS GET NONE, and pay nothing for it: no module, no request.
  test("asks nothing of a browser that gets no notifications", () => {
    const d = device();
    restatePush(taken(), d.load);
    expect(d.load).not.toHaveBeenCalled();
  });

  test("states the browser as that person's, once for each session", async () => {
    setPushMarker(MINE);
    const d = device();
    const first = taken();
    restatePush(first, d.load);
    restatePush(first, d.load);
    await afterMicrotasks();
    restatePush(first, d.load);
    await afterMicrotasks();
    expect(d.restate).toHaveBeenCalledExactlyOnceWith("p-1");
    restatePush(taken("p-2"), d.load);
    await afterMicrotasks();
    expect(d.restate).toHaveBeenCalledTimes(2);
    expect(d.restate).toHaveBeenLastCalledWith("p-2");
  });

  // THE ENGINE ENDS A BROWSER NOBODY STATED, so one it did not hear is stated at
  // the tab's next read of its session. Mutation: count a session at its start.
  test("states it again at the next read where that did not go through", async () => {
    setPushMarker(MINE);
    const d = device(async () => {});
    d.restate.mockRejectedValueOnce(new Error("no answer"));
    const session = taken();
    restatePush(session, d.load);
    await afterMicrotasks();
    restatePush(session, d.load);
    await afterMicrotasks();
    expect(d.restate).toHaveBeenCalledTimes(2);
  });

  test("a session with no lineage, a token's, states nothing", () => {
    setPushMarker(MINE);
    const d = device();
    restatePush({ person: "t-ops" }, d.load);
    expect(d.load).not.toHaveBeenCalled();
  });
});

describe("a sign-out", () => {
  test("gives up what the browser holds, and says so at once", async () => {
    setPushMarker(MINE);
    const d = device();
    const done = forgetPush(d.load);
    expect(pushMarker()).toBeNull();
    await done;
    expect(d.forget).toHaveBeenCalledOnce();
  });

  test("asks nothing of a browser that gets no notifications", async () => {
    const d = device();
    await forgetPush(d.load);
    expect(d.load).not.toHaveBeenCalled();
  });

  // NOBODY IS HELD SIGNED OUT AND ON THE PAGE by a push service that is slow, or
  // by a chunk that will not load. Mutation: await the module alone.
  test("never keeps the person waiting on a browser that does not answer", async () => {
    vi.useFakeTimers();
    setPushMarker(MINE);
    let left = false;
    void forgetPush(device(undefined, () => new Promise(() => {})).load).then(() => {
      left = true;
    });
    await vi.advanceTimersByTimeAsync(FORGET_WITHIN_MS - 1);
    expect(left).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(left).toBe(true);
  });

  test("a browser that cannot give it up still signs the person out", async () => {
    setPushMarker(MINE);
    const failing = vi.fn(() => Promise.reject(new Error("the chunk is gone")));
    await expect(forgetPush(failing)).resolves.toBeUndefined();
  });
});
