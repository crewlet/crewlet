/**
 * This browser as one a person gets notifications in: what stands in the way of it,
 * what a press comes to, and what is left standing here and at the engine after
 * each.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import {
  choose,
  NoPushService,
  pushSupport,
  restate,
  SUBSCRIBE_WITHIN_MS,
  turnOff,
  turnOn,
} from "./pushDevice.ts";
import { pushMarker, setPushMarker } from "./push.ts";
import { PUSH_WORKER_SCOPE, PUSH_WORKER_URL } from "~/contract/push.ts";
import { RestError } from "~/protocol/index.ts";
import { installDesktop, removeDesktop } from "~/test/desktopApp.ts";
import {
  deviceAt,
  installPushBrowser,
  OLDER_KEY,
  pushEngine,
  removePushBrowser,
  SERVER_KEY,
  servePush,
  type PushBrowser,
  type PushEngine,
} from "~/test/push.ts";

let browser: PushBrowser;
let engine: PushEngine;

beforeEach(() => {
  localStorage.clear();
  browser = installPushBrowser();
  engine = pushEngine();
  servePush(engine);
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  removePushBrowser();
  removeDesktop();
});

/** The browser on already, for `person`, as an earlier press left it. */
async function already(person = "p-1") {
  await turnOn(person, ["needs_you", "messages"]);
  browser.permission = "granted";
  engine.sent = [];
  browser.asked.mockClear();
  browser.subscribe.mockClear();
}
const said = () => engine.sent.map(({ method, path }) => `${method} ${path}`);

describe("what stands in the way", () => {
  // THE FIRST THING IS SAID and nothing after it. Mutation: ask for the API
  // first, and an iPhone's tab is told its browser is no good.
  test("is named for each browser that gets none", () => {
    expect(pushSupport()).toBe("ready");
    browser.permission = "denied";
    expect(pushSupport()).toBe("blocked");

    vi.stubGlobal("PushManager", undefined);
    Reflect.deleteProperty(globalThis, "PushManager");
    expect(pushSupport()).toBe("unsupported");
    Object.defineProperty(navigator, "standalone", { configurable: true, value: false });
    expect(pushSupport()).toBe("home_screen");
    Object.defineProperty(navigator, "standalone", { configurable: true, value: true });
    expect(pushSupport()).toBe("unsupported");

    vi.stubGlobal("isSecureContext", false);
    expect(pushSupport()).toBe("insecure");
    installDesktop([]);
    expect(pushSupport()).toBe("app");
  });
});

describe("a press that turns them on", () => {
  test("subscribes under the company's key and states the browser as pressed for", async () => {
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: true, reached: true });
    expect(browser.register).toHaveBeenCalledWith(PUSH_WORKER_URL, { scope: PUSH_WORKER_SCOPE });
    expect(browser.subscribe).toHaveBeenCalledWith({
      userVisibleOnly: true,
      applicationServerKey: SERVER_KEY,
    });
    expect(engine.sent.at(-1)?.body).toEqual({
      endpoint: browser.subscription?.endpoint,
      p256dh: "p256dh",
      auth: "auth",
      server_key: SERVER_KEY,
      groups: ["needs_you"],
      turned_on: true,
    });
    expect(pushMarker()).toMatchObject({ person: "p-1", device: "d-1", groups: ["needs_you"] });
  });

  // SAFARI FORGETS A PRESS once anything was waited for. Mutation: ask the
  // engine for its key before the browser asks the person.
  test("asks the person before it waits for anything", () => {
    void turnOn("p-1", ["needs_you"]).catch(() => {});
    expect(browser.asked).toHaveBeenCalledOnce();
    expect(engine.sent).toEqual([]);
  });

  test.each([
    ["denied", "blocked"],
    ["default", "unanswered"],
  ] as const)("a browser whose person says %s is %s, and nothing is asked", async (says, off) => {
    browser.answers = says;
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: false, off });
    expect(browser.subscribe).not.toHaveBeenCalled();
    expect(engine.sent).toEqual([]);
  });

  test("says that the first message did not arrive, and stays on", async () => {
    engine.next = [{ on: true, id: "d-1", reached: false }];
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: true, reached: false });
    expect(pushMarker()?.device).toBe("d-1");
  });

  // NOTHING IS LEFT of a press that did not take. Mutation: keep the subscription.
  test.each([
    [{ off: "refused" }, "refused"],
    [{ off: "ended" }, "not_kept"],
  ] as const)("one the engine keeps off, %o, leaves nothing here", async (answer, off) => {
    engine.next = [answer];
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: false, off });
    expect(browser.subscription).toBeNull();
    expect(pushMarker()).toBeNull();
  });

  test("one the engine refuses throws its refusal, and leaves nothing here", async () => {
    engine.next = [{ status: 409, error: "too_many_devices", detail: "Remove one first." }];
    const err = await turnOn("p-1", ["needs_you"]).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RestError);
    expect((err as RestError).code).toBe("too_many_devices");
    expect(browser.subscription).toBeNull();
    expect(pushMarker()).toBeNull();
  });

  test("a refused press leaves a browser that was on as it was", async () => {
    await already();
    const held = browser.subscription;
    engine.next = [{ status: 503, error: "unavailable" }];
    await expect(turnOn("p-1", ["finished"])).rejects.toBeInstanceOf(RestError);
    expect(browser.subscription).toBe(held);
    expect(pushMarker()?.groups).toEqual(["needs_you", "messages"]);
  });

  test("a browser with no push service says so", async () => {
    browser.subscribe.mockRejectedValue(new DOMException("denied", "AbortError"));
    await expect(turnOn("p-1", ["needs_you"])).rejects.toBeInstanceOf(NoPushService);
    expect(pushMarker()).toBeNull();
  });

  // A WORKER THAT NEVER STARTS leaves `ready` waiting for good. Mutation: no bound.
  test("a browser that never answers is given up on", async () => {
    vi.useFakeTimers();
    browser.register.mockReturnValue(new Promise(() => {}));
    let came: unknown;
    void turnOn("p-1", ["needs_you"]).catch((err: unknown) => (came = err));
    await vi.advanceTimersByTimeAsync(SUBSCRIBE_WITHIN_MS - 1);
    expect(came).toBeUndefined();
    await vi.advanceTimersByTimeAsync(1);
    expect(came).toBeInstanceOf(NoPushService);
  });

  // ITS PUSH SERVICE MAY HAVE LET GO of an address the engine tells nothing, and
  // refuses the first message there. Mutation: state what the browser holds.
  test.each([
    ["nothing remembers", null],
    ["whose session ended", { person: "p-1", device: "d-1", groups: ["finished"], ended: true }],
  ] as const)("subscribes anew over an address %s", async (_whose, marker) => {
    browser.hold(SERVER_KEY);
    const before = browser.subscription?.endpoint;
    setPushMarker(marker && { ...marker, groups: [...marker.groups] });
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: true, reached: true });
    expect(engine.sent.filter((r) => r.method === "POST")).toHaveLength(1);
    expect(browser.subscription?.endpoint).not.toBe(before);
    expect(pushMarker()).toMatchObject({ device: "d-2", ended: false });
  });

  test("a key that moves meanwhile is subscribed under once more, and no oftener", async () => {
    engine.next = [{ off: "server_key" }, { off: "server_key" }];
    await expect(turnOn("p-1", ["needs_you"])).resolves.toEqual({ on: false, off: "not_kept" });
    expect(browser.subscribe).toHaveBeenCalledTimes(2);
  });
});

describe("a change of what it tells", () => {
  test("is stated without a press, and remembered", async () => {
    await already();
    await expect(choose(["messages", "finished"])).resolves.toBe(true);
    expect(engine.sent.at(-1)?.body).toMatchObject({
      groups: ["messages", "finished"],
      turned_on: false,
    });
    expect(pushMarker()?.groups).toEqual(["messages", "finished"]);
  });

  test("a browser whose session has ended says it is off", async () => {
    await already();
    engine.next = [{ off: "ended" }];
    await expect(choose(["messages"])).resolves.toBe(false);
    expect(pushMarker()?.ended).toBe(true);
  });

  test("a browser that is not on changes nothing", async () => {
    await expect(choose(["messages"])).resolves.toBe(false);
    expect(engine.sent).toEqual([]);
  });
});

describe("a page that restates its browser", () => {
  test("states what it is told, and never as pressed for", async () => {
    await already();
    await restate("p-1");
    expect(said()).toEqual(["POST /auth/push"]);
    expect(engine.sent[0]?.body).toMatchObject({
      groups: ["needs_you", "messages"],
      turned_on: false,
    });
    expect(browser.asked).not.toHaveBeenCalled();
  });

  // WHOEVER SIGNS IN HERE NEXT asked for nothing, and the last person's are not
  // theirs to read. Mutation: state it as the new person's.
  test("gives up somebody else's, and tells the engine nothing of it", async () => {
    await already("p-2");
    await restate("p-1");
    expect(engine.sent).toEqual([]);
    expect(browser.subscription).toBeNull();
    expect(pushMarker()).toBeNull();
  });

  test("ends one the browser no longer lets show anything", async () => {
    await already();
    browser.permission = "denied";
    await restate("p-1");
    expect(said()).toEqual(["DELETE /auth/push/d-1"]);
    expect(pushMarker()).toBeNull();
  });

  test("gives up one its person removed from another browser, and what it still shows", async () => {
    await already();
    browser.shown = [{ close: vi.fn() }, { close: vi.fn() }];
    engine.next = [{ off: "removed" }];
    await restate("p-1");
    expect(browser.subscription).toBeNull();
    expect(pushMarker()).toBeNull();
    for (const { close } of browser.shown) expect(close).toHaveBeenCalledOnce();
  });

  // KEPT FOR THE NEXT SIGN-IN, which turns it on by itself where the engine takes
  // it as a proof. Mutation: give it up, and a person is asked to press again.
  test("keeps one whose session ended, says it stopped, and hears it is on again", async () => {
    await already();
    engine.next = [{ off: "ended" }];
    await restate("p-1");
    expect(browser.subscription).not.toBeNull();
    expect(pushMarker()?.ended).toBe(true);
    await restate("p-1");
    expect(pushMarker()?.ended).toBe(false);
  });

  // A BROWSER DROPS A SUBSCRIPTION of its own accord, and the next is another
  // address, which the engine files as another device.
  test("subscribes again where the browser dropped it, and removes the address it had", async () => {
    await already();
    browser.subscription = null;
    engine.next = [{ on: true, id: "d-2" }];
    await restate("p-1");
    expect(said()).toEqual(["GET /auth/push", "POST /auth/push", "DELETE /auth/push/d-1"]);
    expect(pushMarker()?.device).toBe("d-2");
  });

  // THE COMPANY'S KEY MOVES when it is restored or made anew, and a push service
  // takes no message under another. Mutation: state the old one and stop.
  test("subscribes again under today's key where it held an older one", async () => {
    browser.permission = "granted";
    browser.hold(OLDER_KEY);
    setPushMarker({ person: "p-1", device: "d-1", groups: ["needs_you"] });
    await restate("p-1");
    expect(engine.sent.filter((r) => r.method === "POST").map((r) => r.body?.server_key)).toEqual([
      OLDER_KEY,
      SERVER_KEY,
    ]);
    expect(browser.subscription?.endpoint).toBe("https://push.example.net/2");
  });

  test("a browser that was never turned on says nothing", async () => {
    await restate("p-1");
    expect(engine.sent).toEqual([]);
    expect(browser.register).not.toHaveBeenCalled();
  });
});

describe("a press that turns them off", () => {
  test("ends them at the engine and here", async () => {
    await already();
    engine.devices.push(deviceAt("https://push.example.net/other"));
    await turnOff();
    expect(engine.devices.map((d) => d.id)).toEqual(["d-other"]);
    expect(browser.subscription).toBeNull();
    expect(pushMarker()).toBeNull();
  });

  // THE ENGINE FIRST: given up here alone, it would go on being told, and the
  // person would see it on in every list. Mutation: forget before the answer.
  test("leaves it on where the engine did not answer", async () => {
    await already();
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.reject(new TypeError("Failed to fetch"))),
    );
    await expect(turnOff()).rejects.toBeInstanceOf(RestError);
    expect(browser.subscription).not.toBeNull();
    expect(pushMarker()?.device).toBe("d-1");
  });
});

// A PAGE RESTATES ITS BROWSER AS IT LOADS, and a press may come meanwhile.
// Mutation: run them side by side, and the statement answered last turns on what
// was just turned off.
test("acts run in the order they were asked, whichever answers first", async () => {
  await already();
  const restating = restate("p-1");
  const ending = turnOff();
  await Promise.all([restating, ending]);
  expect(said()).toEqual(["POST /auth/push", "DELETE /auth/push/d-1"]);
  expect(engine.devices).toEqual([]);
  expect(pushMarker()).toBeNull();
});

test("an act that failed holds up none after it", async () => {
  setPushMarker({ person: "p-1", device: "d-1", groups: ["needs_you"] });
  browser.permission = "granted";
  browser.subscribe.mockRejectedValueOnce(new DOMException("denied", "AbortError"));
  await expect(restate("p-1")).rejects.toBeInstanceOf(NoPushService);
  await expect(turnOff()).resolves.toBeUndefined();
});
