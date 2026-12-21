/**
 * The control store against a stubbed engine, on fake timers: every timing a
 * case asserts is the take's `202`'s, reckoned on the page's clock.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { BROWSER_CONTROL_ENDS, BROWSER_NOTE_MAX_CHARS } from "~/contract/browser.ts";
import { RestError } from "~/protocol/rest.ts";
import { sessionRestored } from "~/protocol/signin.ts";
import type { BrowserControl } from "~/protocol/types.ts";
import {
  controlEngine,
  controlView,
  deferred,
  refusal,
  TAKEN,
  type Answer,
  type ControlRequest,
} from "~/test/browserControl.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { controlOf, noteOf, ours, type ControlStore } from "./store.ts";
import { END_WORDS, endedWords, type ControlEnd, type NoteFate } from "./words.ts";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const EPOCH = TAKEN.epoch;
/** The boot every view of a case is numbered under. */
const BOOT = "0123456789abcdef";

const engine = controlEngine();
const { sent, of, answer, always } = engine;
let visibility: DocumentVisibilityState;
let launches = 0;

const unavailable = (retryAfter?: number) =>
  refusal(503, "unavailable", {}, retryAfter ? { "Retry-After": String(retryAfter) } : {});
const notHeld = (endedBy: string) => refusal(409, "control_not_held", { ended_by: endedBy });

/** A refusal something in front of the engine wrote: no engine mark, no code. */
const gateway = (status: number) => new Response("<html>Forbidden</html>", { status });

/** Lets every answer due be read, and every timer due fire. */
const flush = () => vi.advanceTimersByTimeAsync(0);
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

/** A store of its own for each case: a launch no other case names. */
function newStore(): ControlStore {
  launches++;
  return controlOf(TURN, `0190a5c1-0000-7000-8000-${String(launches).padStart(12, "0")}`);
}

/** What a view says of control. */
const view = (phase: BrowserControl["phase"], epoch = EPOCH, you = true) =>
  controlView(phase, { epoch, you });

/** Whether the hold control shows is one of store's takes, asked while none lives. */
function oursIn(store: ControlStore, control: BrowserControl): boolean {
  const state = store.state();
  if (!("told" in state)) throw new Error(`a take lives: the store is ${state.phase}`);
  return ours(state, control);
}

/** A store taken at the case's start and held by its view. */
async function holding(store = newStore()): Promise<ControlStore> {
  store.ask();
  store.confirm();
  await flush();
  store.viewed(view("held"), BOOT);
  expect(store.state().phase).toBe("held");
  return store;
}

/** A store a panel shows, taken and held. */
async function shownHolding(): Promise<ControlStore> {
  const store = newStore();
  store.retain();
  return holding(store);
}

function setVisibility(state: DocumentVisibilityState) {
  visibility = state;
  document.dispatchEvent(new Event("visibilitychange"));
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance", "Date"] });
  vi.spyOn(Math, "random").mockReturnValue(1);
  engine.forget();
  engine.settle();
  visibility = "visible";
  Object.defineProperty(document, "visibilityState", {
    configurable: true,
    get: () => visibility,
  });
  vi.stubGlobal("fetch", vi.fn(engine.fetch));
});

afterEach(async () => {
  // Every store a case left live lets go and every release still asking is
  // answered, so none sends into the next case.
  engine.settle();
  window.dispatchEvent(new Event("pagehide"));
  await vi.runAllTimersAsync();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  Reflect.deleteProperty(document, "visibilityState");
  sessionRestored();
});

describe("taking", () => {
  // Mutation: send a fresh take with every request of one gesture.
  test("a take is one per gesture, the same take asked again after a 503 naming a wait", async () => {
    const store = newStore();
    answer("take", unavailable(2));
    store.ask();
    expect(store.state().phase).toBe("confirming");
    expect(sent).toEqual([]);
    store.confirm();
    const since = Date.now();
    await flush();
    const take = of("take")[0]?.body?.take;
    // A refusal naming a wait is shown while the take is asked again.
    expect(store.state()).toEqual({
      phase: "taking",
      take,
      since,
      taken: null,
      overdue: false,
      refusal: expect.objectContaining({ status: 503 }),
    });
    await wait(1_999);
    expect(of("take")).toHaveLength(1);
    await wait(1);
    const [first, again] = of("take");
    expect(again?.body).toEqual(first?.body);
    expect(first?.body).toEqual({ launch_id: store.launchId, take: expect.any(String) });
    expect(first?.path).toBe(`/executors/${TURN}/browser/control`);
    // Counted from the confirm, however often it was asked.
    expect(store.state()).toMatchObject({ phase: "taking", since, taken: TAKEN });

    store.viewed(view("held"), BOOT);
    store.letGo();
    store.ask();
    store.confirm();
    await flush();
    expect(of("take")).toHaveLength(3);
    const third = of("take")[2];
    expect(third?.body?.take).not.toBe(first?.body?.take);
  });

  // Mutation: give up on a take whose answer was lost.
  test("a take whose answer was lost is asked again, the same take, on the backoff", async () => {
    const store = newStore();
    answer("take", "offline", new Response("Bad gateway", { status: 502 }));
    store.ask();
    store.confirm();
    await flush();
    await wait(500);
    await wait(1_000);
    const takes = of("take");
    expect(takes).toHaveLength(3);
    expect(new Set(takes.map((t) => t.body?.take)).size).toBe(1);
    expect(store.state()).toMatchObject({ phase: "taking", taken: TAKEN, refusal: null });
  });

  // Mutation: keep a take's lost answers to the store, so a page waits on a
  // take nothing answers and says only that it is asking.
  test("a take asked again says why, each time, until it is answered", async () => {
    const store = newStore();
    answer("take", "offline", new Response("Bad gateway", { status: 502 }));
    store.ask();
    store.confirm();
    await flush();
    expect(store.state()).toMatchObject({ phase: "taking", taken: null });
    const lost = store.state().phase === "taking" ? store.state() : null;
    expect(lost).toMatchObject({ refusal: { unanswered: true, status: 0 } });
    await wait(500);
    expect(store.state()).toMatchObject({ refusal: { unanswered: true, status: 502 } });
    await wait(1_000);
    expect(store.state()).toMatchObject({ phase: "taking", taken: TAKEN, refusal: null });
  });

  // Mutation: leave a take the transport's 30 s, the lease's whole length.
  test("a take whose answer stalls is asked again, the same take, inside the hold it may have marked", async () => {
    const store = newStore();
    answer("take", "hang");
    // The engine keeps the hold the first ask marked one lease from its send.
    always("take", () =>
      performance.now() < TAKEN.ttl_ms ? engineJson(TAKEN, 202) : notHeld("lapsed"),
    );
    store.ask();
    store.confirm();
    await flush();
    await wait(TAKEN.ttl_ms + 1_000);
    const [stalled, again] = of("take");
    expect(again?.body).toEqual(stalled?.body);
    // A third of the lease, then the backoff's first step.
    expect(again?.at).toBe(TAKEN.ttl_ms / 3 + 500);
    expect(store.state()).toMatchObject({ phase: "taking", taken: TAKEN });
  });

  // Mutation: ask again after every refusal the engine wrote, or end a take
  // refused before the engine's store as a hold the person had.
  test("a take the engine refuses holds nothing and shows its refusal", async () => {
    const held = newStore();
    answer("take", refusal(409, "browser_held", { holder: "lead", since: "x", you: true }));
    held.ask();
    held.confirm();
    await flush();
    await wait(60_000);
    const state = held.state();
    expect(state.phase).toBe("idle");
    expect(state.phase === "idle" && state.refusal?.code).toBe("browser_held");
    expect(state.phase === "idle" && state.refusal?.body.holder).toBe("lead");
    expect(of("take")).toHaveLength(1);

    // A 503 naming no wait, and what the take's admission and the browser's
    // state answer before the engine's store, after a revocation or the job's end.
    const cases: [number, string, Response][] = [
      [503, "unavailable", unavailable()],
      [403, "forbidden", refusal(403, "forbidden")],
      [409, "not_running", refusal(409, "not_running")],
      [409, "no_browser", refusal(409, "no_browser")],
    ];
    for (const [status, code, refused] of cases) {
      engine.forget();
      const store = newStore();
      answer("take", refused);
      store.ask();
      store.confirm();
      await flush();
      await wait(60_000);
      expect(store.state(), code).toMatchObject({ phase: "idle", refusal: { status, code } });
      expect(of("take"), code).toHaveLength(1);
      expect(of("release"), code).toEqual([]);
    }

    const signedOut = newStore();
    answer("take", refusal(401, "invalid_token"));
    signedOut.ask();
    signedOut.confirm();
    await flush();
    expect(signedOut.state()).toMatchObject({ phase: "ended", end: "signed_out" });
  });

  // Mutation: keep the refusal beside a view saying who holds the browser, or
  // keep it in hand for when nobody does.
  test("a take refused because somebody holds the browser gives way to the view that says who", async () => {
    const held = () => refusal(409, "browser_held", { holder: "lead", since: "x", you: false });
    const store = newStore();
    const nobody = { phase: "idle", refusal: null, told: 0, untold: false };
    answer("take", held());
    store.viewed(view("free"), BOOT);
    store.ask();
    store.confirm();
    await flush();
    // The view is a moment behind, and says nobody holds it.
    store.viewed(view("free"), BOOT);
    expect(store.state()).toMatchObject({ phase: "idle", refusal: { code: "browser_held" } });
    store.viewed(view("held", EPOCH, false), BOOT);
    expect(store.state()).toEqual(nobody);
    store.viewed(view("free"), BOOT);
    expect(store.state()).toEqual(nobody);

    // A view that said who first: the refusal is never shown.
    answer("take", held());
    store.ask();
    store.viewed(view("taking", EPOCH + 1, false), BOOT);
    const heard: string[] = [];
    const stop = store.subscribe(() => heard.push(JSON.stringify(store.state())));
    store.confirm();
    await flush();
    stop();
    expect(store.state()).toEqual(nobody);
    expect(heard.filter((state) => state.includes("browser_held"))).toEqual([]);

    // Any other refusal says what no view does.
    answer("take", refusal(403, "forbidden"));
    store.ask();
    store.confirm();
    await flush();
    store.viewed(view("held", EPOCH + 1, false), BOOT);
    expect(store.state()).toMatchObject({ phase: "idle", refusal: { code: "forbidden" } });
  });

  // Mutation: show a take asked again once its hold has ended beside Take, in
  // the engine's words for a hold the person had, ask it again, or send no
  // take for the next Take.
  test("a take asked again once its hold has ended is over, never worded as a hold this page had", async () => {
    // How the take's first ask went, and when it is asked again.
    const cases: [string, Answer, number][] = [
      ["its 202 lost", "offline", 500],
      ["answered 503 once its hold was marked, asked again past the hold", unavailable(30), 30_000],
    ];
    for (const [what, first, again] of cases) {
      engine.forget();
      const store = newStore();
      answer("take", first, notHeld("lapsed"));
      store.ask();
      store.confirm();
      await flush();
      await wait(again);
      expect(store.state(), what).toEqual({
        phase: "ended",
        end: "missed",
        note: null,
        sent: null,
        words: END_WORDS.missed,
        told: 0,
        untold: true,
      });
      await wait(60_000);
      const [spent, ...retried] = of("take").map((t) => t.body);
      expect(retried, what).toEqual([spent]);
      expect(of("release"), what).toEqual([]);
      store.ask();
      store.confirm();
      await flush();
      const next = of("take");
      expect(next, what).toHaveLength(3);
      expect(next[2]?.body?.take, what).not.toBe(spent?.take);
      store.cancel();
    }
  });

  // Mutation: take a 202 whatever its figures say.
  test("a take answered with figures the page cannot read holds nothing, and its epoch is let go", async () => {
    const store = newStore();
    answer("take", engineJson({ ...TAKEN, ttl_ms: "30s" }, 202));
    store.ask();
    store.confirm();
    await flush();
    const state = store.state();
    expect(state).toMatchObject({ phase: "idle", refusal: { status: 202, unread: true } });
    expect(of("release")).toHaveLength(1);
    expect(of("release")[0]?.query.get("epoch")).toBe(String(EPOCH));
    await wait(60_000);
    expect(of("renew")).toEqual([]);
  });

  // Mutation: judge held on `you` rather than on the take's epoch.
  test("held is the view saying held at the take's own epoch, never another tab's hold", async () => {
    const store = newStore();
    store.viewed(view("held", 6), BOOT);
    expect(store.state().phase).toBe("idle");
    store.ask();
    store.confirm();
    await flush();
    store.viewed(view("held", 6), BOOT);
    expect(store.state().phase).toBe("taking");
    store.viewed(view("taking"), BOOT);
    expect(store.state().phase).toBe("taking");
    store.viewed(view("held"), BOOT);
    const take = of("take")[0]?.body?.take;
    expect(store.state()).toEqual({
      phase: "held",
      take,
      taken: TAKEN,
      unusedSince: null,
      checking: false,
      refusal: null,
    });
  });

  // Mutation: read a hold at a later epoch as an interruption, so the page says
  // the person still has a browser somebody else now holds, or ask anything
  // more of a hold the fencing epoch says is over.
  test("a view of a hold at a later epoch ends the take at once, asking nothing more", async () => {
    // Where the take stands as the view moves on, and the view.
    const cases: [string, (store: ControlStore) => Promise<unknown>, BrowserControl][] = [
      ["held, somebody else's", holding, view("held", EPOCH + 1, false)],
      ["held, the person's in another tab", holding, view("taking", EPOCH + 1)],
      [
        "suspended",
        async (store) => {
          await holding(store);
          store.viewed(view("free"), BOOT);
        },
        view("held", EPOCH + 2, false),
      ],
      [
        "taking, answered",
        async (store) => {
          store.ask();
          store.confirm();
          await flush();
        },
        view("taking", EPOCH + 1, false),
      ],
    ];
    for (const [what, reach, later] of cases) {
      engine.forget();
      const store = newStore();
      await reach(store);
      const asked = sent.length;
      store.viewed(later, BOOT);
      expect(store.state(), what).toMatchObject({ phase: "ended", end: "unknown", note: null });
      await wait(60_000);
      expect(sent.slice(asked), what).toEqual([]);
    }

    // Free, or a hold at the take's own epoch, is no later hold.
    const store = await holding();
    store.viewed(view("free"), BOOT);
    store.viewed(view("taking"), BOOT);
    expect(store.state().phase).toBe("suspended");
  });

  // Mutation: end a hand-back still asked on the view, closing its note's fate
  // before its answer says it.
  test("a hand-back asked as a later hold shows is let say how it ended", async () => {
    const store = await shownHolding();
    const handBack = deferred();
    answer("handBack", handBack.promise);
    store.handBack("done", "Signed in.");
    store.viewed(view("held", EPOCH + 1, false), BOOT);
    expect(store.state().phase).toBe("handing_back");
    handBack.give(engineJson({ note: "delivered" }, 200));
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "delivered" });

    // Given up with its fate open, the hold the view shows over ends it so.
    const lost = await shownHolding();
    always("handBack", () => "offline");
    lost.handBack("done", "Signed in.");
    lost.viewed(view("held", EPOCH + 1, false), BOOT);
    await wait(TAKEN.ttl_ms);
    expect(lost.state()).toMatchObject({ phase: "ended", end: "unknown", note: "unknown" });
  });

  // EVERY PANEL OF THE JOB FEEDS IT, and one hands it the last view of a
  // stream it closed, or of one it had before its controls loaded: a view is
  // told with when it arrived, and one older than the newest told says
  // nothing, neither of the hold nor of the boot.
  //
  // Mutation: drop the arrival's check, and the held store is suspended by the
  // older view and its boot taken for the newest.
  test("a view older than the newest told says nothing", async () => {
    const store = await holding();
    const now = performance.now();
    store.viewed(view("held"), BOOT, now + 20);
    store.viewed(view("free"), "fedcba9876543210", now + 10);
    expect(store.state().phase).toBe("held");
    expect(store.boot()).toBe(BOOT);
    store.viewed(view("free"), BOOT, now + 30);
    expect(store.state().phase).toBe("suspended");
  });

  // Mutation: count the arming notice from the arm limit alone.
  test("the arming notice comes only past arm_limit_ms and renew_every_ms after the 202", async () => {
    const store = newStore();
    store.ask();
    store.confirm();
    await flush();
    await wait(TAKEN.arm_limit_ms + TAKEN.renew_every_ms - 1);
    expect(store.state()).toMatchObject({ phase: "taking", overdue: false });
    await wait(1);
    expect(store.state()).toMatchObject({ phase: "taking", overdue: true });
    store.viewed(view("held"), BOOT);
    expect(store.state().phase).toBe("held");
  });

  // Mutation: draw a live state without the take its requests name.
  test("a live hold names the take every request of it names", async () => {
    const store = newStore();
    store.retain();
    answer("handBack", "hang");
    store.ask();
    store.confirm();
    const seen: [string, unknown][] = [];
    const note = () => {
      const state = store.state();
      if ("take" in state) seen.push([state.phase, state.take]);
    };
    note();
    await flush();
    note();
    store.viewed(view("held"), BOOT);
    note();
    store.viewed(view("free"), BOOT);
    note();
    store.handBack("done", "");
    note();
    const take = of("take")[0]?.body?.take;
    expect(take).toEqual(expect.any(String));
    expect(seen).toEqual(
      ["taking", "taking", "held", "suspended", "handing_back"].map((phase) => [phase, take]),
    );
    expect(of("renew")[0]?.body?.take).toBe(take);
    expect(of("handBack")[0]?.body?.take).toBe(take);
  });
});

// A view says `you` in every tab, so a page that has just let go would be told
// its own hold is another tab's until the view moves.
describe("whose hold a view shows", () => {
  // Mutation: read `you` alone, forget the epoch once the hold is over, or read
  // only the newest.
  test("a hold is this page's up to the newest epoch its takes were told, over or not", async () => {
    const store = newStore();
    expect(oursIn(store, view("held"))).toBe(false);
    await holding(store);
    store.letGo();
    await flush();
    expect(oursIn(store, view("held"))).toBe(true);
    expect(oursIn(store, view("held", EPOCH + 1))).toBe(false);
    expect(oursIn(store, view("held", EPOCH, false))).toBe(false);
    expect(oursIn(store, view("free"))).toBe(false);

    // A later take moves it on, and a view behind it still shows this page's.
    answer("take", engineJson({ ...TAKEN, epoch: EPOCH + 2 }, 202));
    store.ask();
    store.confirm();
    await flush();
    store.cancel();
    await flush();
    expect(oursIn(store, view("held", EPOCH + 2))).toBe(true);
    expect(oursIn(store, view("held", EPOCH))).toBe(true);
    expect(oursIn(store, view("held", EPOCH + 3))).toBe(false);
  });

  // Mutation: tell the epoch only of a 202 this page reads, so a hold its take
  // wrote is called another tab's.
  test("an answer naming its epoch tells it, read or not", async () => {
    const store = newStore();
    answer("take", engineJson({ epoch: EPOCH, phase: "taking" }, 202));
    store.ask();
    store.confirm();
    await flush();
    expect(store.state()).toMatchObject({ phase: "idle", refusal: { status: 202 } });
    expect(oursIn(store, view("held"))).toBe(true);
    expect(oursIn(store, view("held", EPOCH + 1))).toBe(false);
  });

  // Mutation: keep what the view is judged by off the state, so a panel says a
  // hold is this page's long after the take that might have held it is answered.
  test("a cancelled take's answer, arriving later, is published", async () => {
    const slow = deferred();
    const store = newStore();
    answer("take", slow.promise);
    store.ask();
    store.confirm();
    store.cancel();
    const before = store.state();
    expect(before).toMatchObject({ phase: "ended", untold: true });
    slow.give(refusal(409, "browser_held", { you: true }));
    await flush();
    expect(store.state()).not.toBe(before);
    expect(store.state()).toMatchObject({ phase: "ended", untold: false });
    expect(oursIn(store, view("held", EPOCH + 2))).toBe(false);
  });

  // Mutation: say it is another tab's while the take's answer is out or lost,
  // or go on calling every later hold of the person's this page's.
  test("while a take's epoch is not known, any hold of the person's is this page's", async () => {
    const slow = deferred();
    const store = newStore();
    answer("take", slow.promise);
    store.ask();
    store.confirm();
    store.cancel();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    expect(oursIn(store, view("taking", 30))).toBe(true);
    store.viewed(view("free"), BOOT);
    expect(oursIn(store, view("taking", 30))).toBe(true);
    slow.give(engineJson(TAKEN, 202));
    await flush();
    expect(oursIn(store, view("taking"))).toBe(true);
    expect(oursIn(store, view("taking", 30))).toBe(false);

    // Its answer lost for good, or its hold over before its answer was heard:
    // the person's hold is this page's until a view shows none of theirs.
    const unheard: [string, Answer[]][] = [
      ["lost twice", ["offline", "offline"]],
      ["over before it was heard", ["offline", notHeld("lapsed")]],
    ];
    for (const [what, answers] of unheard) {
      const lost = newStore();
      answer("take", ...answers);
      lost.ask();
      lost.confirm();
      await flush();
      if (what === "lost twice") lost.cancel();
      await wait(500);
      expect(lost.state().phase, what).toBe("ended");
      lost.viewed(view("taking", 30), BOOT);
      expect(oursIn(lost, view("taking", 30)), what).toBe(true);
      lost.viewed(view("free"), BOOT);
      expect(oursIn(lost, view("held", 31)), what).toBe(false);
    }

    // Lost, then answered: its epoch is known, and nothing later is this page's.
    const late = newStore();
    answer("take", "offline", engineJson(TAKEN, 202));
    late.ask();
    late.confirm();
    await flush();
    await wait(500);
    late.viewed(view("held"), BOOT);
    expect(late.state().phase).toBe("held");
    late.letGo();
    expect(oursIn(late, view("taking", 30))).toBe(false);
  });
});

describe("cancelling a take", () => {
  // Mutation: send the release before the take's epoch is known, or never.
  test("Cancel before the 202 lets go only once the epoch is known", async () => {
    const store = newStore();
    const take = deferred();
    answer("take", take.promise);
    store.ask();
    store.confirm();
    await flush();
    store.cancel();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    expect(of("release")).toEqual([]);
    take.give(engineJson(TAKEN, 202));
    await flush();
    const [release] = of("release");
    expect(release?.query.get("epoch")).toBe(String(EPOCH));
    expect(release?.query.get("take")).toBe(of("take")[0]?.body?.take);
    expect(release?.query.get("launch_id")).toBe(store.launchId);
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    await wait(60_000);
    expect(of("renew")).toEqual([]);
  });

  // Mutation: drop the cancelled take whose answer was lost, ask it again for
  // ever, or leave one found over holding back the next take.
  test("a cancelled take whose answer was lost is asked again once, then let go", async () => {
    const lost = newStore();
    const take = deferred();
    answer("take", take.promise);
    lost.ask();
    lost.confirm();
    await flush();
    lost.cancel();
    take.fail();
    await flush();
    await wait(500);
    expect(of("take")).toHaveLength(2);
    expect(of("release")).toHaveLength(1);

    engine.forget();
    const lostTwice = newStore();
    const again = deferred();
    answer("take", again.promise, "offline");
    lostTwice.ask();
    lostTwice.confirm();
    await flush();
    lostTwice.cancel();
    again.fail();
    await wait(60_000);
    expect(of("take")).toHaveLength(2);
    expect(of("release")).toEqual([]);

    // Asked again once its hold has ended: nothing is left to let go, and the
    // next take its panel confirms goes at once.
    engine.forget();
    const ended = newStore();
    ended.retain();
    const late = deferred();
    answer("take", late.promise, notHeld("lapsed"));
    ended.ask();
    ended.confirm();
    await flush();
    ended.cancel();
    late.fail();
    await wait(60_000);
    expect(of("take")).toHaveLength(2);
    expect(of("release")).toEqual([]);
    ended.ask();
    ended.confirm();
    await flush();
    const takes = of("take");
    expect(takes).toHaveLength(3);
    expect(takes[2]?.body?.take).not.toBe(takes[0]?.body?.take);
  });

  // Mutation: let Cancel go only of a take not yet answered.
  test("Cancel after the 202, before the box holds, lets go at once", async () => {
    const store = newStore();
    store.ask();
    store.confirm();
    await flush();
    expect(store.state()).toMatchObject({ phase: "taking", taken: TAKEN });
    store.cancel();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    await flush();
    const [release] = of("release");
    expect(release?.query.get("epoch")).toBe(String(EPOCH));
    expect(release?.query.get("take")).toBe(of("take")[0]?.body?.take);
    await wait(60_000);
    expect(of("renew")).toEqual([]);
  });

  // Mutation: ask a cancelled take again after the engine refused it naming a wait.
  test("a cancelled take the engine refused is not asked again, whatever wait it named", async () => {
    const store = newStore();
    const take = deferred();
    answer("take", take.promise);
    store.ask();
    store.confirm();
    await flush();
    store.cancel();
    take.give(unavailable(5));
    await flush();
    await wait(60_000);
    expect(of("take")).toHaveLength(1);
    expect(of("release")).toEqual([]);
  });

  // Mutation: send a take while an earlier take of the store still holds.
  test("a take confirmed while an earlier one is being let go waits for it", async () => {
    const cancelled = newStore();
    const first = deferred();
    answer("take", first.promise);
    cancelled.ask();
    cancelled.confirm();
    await flush();
    cancelled.cancel();
    cancelled.ask();
    cancelled.confirm();
    await flush();
    expect(sent.map((r) => r.kind)).toEqual(["take"]);
    first.give(engineJson(TAKEN, 202));
    await flush();
    expect(sent.map((r) => r.kind)).toEqual(["take", "release", "take"]);
    const [a, b] = of("take");
    expect(b?.body?.take).not.toBe(a?.body?.take);
    expect(cancelled.state()).toMatchObject({ phase: "taking", take: b?.body?.take, taken: TAKEN });

    const letGo = await holding();
    engine.forget();
    answer("release", unavailable(2));
    letGo.letGo();
    letGo.ask();
    letGo.confirm();
    await flush();
    expect(sent.map((r) => r.kind)).toEqual(["release"]);
    await wait(2_000);
    expect(sent.map((r) => r.kind)).toEqual(["release", "release", "take"]);
  });
});

describe("renewing", () => {
  // Mutation: renew only while the page is in view.
  test("renewal goes on while the page is hidden", async () => {
    const store = await holding();
    setVisibility("hidden");
    await wait(TAKEN.renew_every_ms);
    expect(of("renew")).toHaveLength(1);
    await wait(TAKEN.renew_every_ms);
    expect(of("renew")).toHaveLength(2);
    expect(of("renew")[0]?.body).toEqual({
      launch_id: store.launchId,
      take: of("take")[0]?.body?.take,
      epoch: EPOCH,
    });
    expect(store.state().phase).toBe("held");
  });

  // Mutation: renew only on the period, or send one renewal beside another.
  test("entering suspended, or the page coming into view, renews at once, never two in flight", async () => {
    const store = await holding();
    const renewal = deferred();
    answer("renew", renewal.promise);
    store.viewed(null, BOOT);
    expect(store.state().phase).toBe("suspended");
    expect(of("renew")).toHaveLength(1);
    setVisibility("hidden");
    setVisibility("visible");
    store.viewed(view("held"), BOOT);
    store.viewed(view("free"), BOOT);
    expect(of("renew")).toHaveLength(1);
    renewal.give(engineJson({ epoch: EPOCH }, 200));
    await flush();
    setVisibility("hidden");
    setVisibility("visible");
    expect(of("renew")).toHaveLength(2);
    await flush();
    expect(store.state().phase).toBe("suspended");
  });

  // Mutation: leave the renewal the transport's default deadline, the lease's own length.
  test("a renewal timing out gives way to the next inside one lease", async () => {
    const store = await holding();
    answer("renew", "hang");
    await wait(TAKEN.renew_every_ms);
    await wait(TAKEN.renew_every_ms);
    await wait(500);
    const [stuck, next] = of("renew");
    expect(stuck?.at).toBe(TAKEN.renew_every_ms);
    expect(next?.at).toBe(2 * TAKEN.renew_every_ms + 500);
    await wait(TAKEN.ttl_ms);
    expect(store.state().phase).toBe("held");
  });

  // Mutation: keep asking past the lease, or end it without letting go.
  test("the lease bounds the retries: past it the store ends lapsed and lets go once", async () => {
    const store = await holding();
    always("renew", () => "offline");
    await wait(TAKEN.ttl_ms - 1);
    expect(store.state().phase).toBe("held");
    expect(of("renew").length).toBeGreaterThan(3);
    await wait(1);
    expect(store.state()).toMatchObject({ phase: "ended", end: "lapsed" });
    expect(store.state()).toMatchObject({ words: END_WORDS.lapsed });
    const renewals = of("renew").length;
    expect(of("renew").every((r) => r.at < TAKEN.ttl_ms)).toBe(true);
    await wait(60_000);
    expect(of("renew")).toHaveLength(renewals);
    expect(of("release")).toHaveLength(1);
  });

  // Mutation: count the lease from the renewal's answer rather than its send.
  test("a renewal answered keeps the hold for the lease from its send", async () => {
    const store = await holding();
    always("renew", () => "offline");
    const renewal = deferred();
    answer("renew", renewal.promise);
    await wait(TAKEN.renew_every_ms);
    await wait(5_000);
    renewal.give(engineJson({ epoch: EPOCH }, 200));
    await flush();
    await wait(TAKEN.ttl_ms - 5_000 - 1);
    expect(store.state().phase).toBe("held");
    await wait(1);
    expect(store.state()).toMatchObject({ phase: "ended", end: "lapsed" });
  });

  // Mutation: stop renewing a suspended hold, or offer it no Let go.
  test("suspended keeps renewing and offers Let go", async () => {
    const store = await holding();
    store.viewed(view("free"), BOOT);
    const take = of("take")[0]?.body?.take;
    expect(store.state()).toEqual({
      phase: "suspended",
      take,
      taken: TAKEN,
      unusedSince: null,
      checking: false,
      refusal: null,
    });
    await flush();
    await wait(3 * TAKEN.renew_every_ms);
    expect(of("renew")).toHaveLength(4);
    expect(store.state().phase).toBe("suspended");
    store.letGo();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    await flush();
    expect(of("release")).toHaveLength(1);
  });

  // Mutation: word every refusal as an end nobody can tell.
  test("a refused renewal ends control as the engine says it ended", async () => {
    // What refused it, the end it makes, and whether the store lets go of a
    // hold the engine did not say was over.
    const cases: [string, Response, ControlEnd, number][] = [
      ...BROWSER_CONTROL_ENDS.map((end): [string, Response, ControlEnd, number] => [
        `control_not_held ${end}`,
        notHeld(end),
        end,
        0,
      ]),
      ["no hold of the session", notHeld(""), "unheld", 0],
      ["an end this build does not know", notHeld("evicted"), "unknown", 0],
      ["the run's record gone", refusal(409, "not_running"), "job_ended", 0],
      ["the verb refused", refusal(403, "unauthorized"), "revoked", 0],
      ["signed out", refusal(401, "invalid_token"), "signed_out", 0],
      ["a refusal naming no end", refusal(400, "invalid_body"), "unknown", 1],
    ];
    for (const [what, refused, end, releases] of cases) {
      engine.forget();
      const store = await holding();
      answer("renew", refused);
      await wait(TAKEN.renew_every_ms);
      expect(store.state(), what).toEqual({
        phase: "ended",
        end,
        note: null,
        sent: null,
        words: endedWords(end, null, TAKEN),
        told: EPOCH,
        untold: false,
      });
      expect(of("release"), what).toHaveLength(releases);
      sessionRestored();
    }
  });

  // Mutation: word a session holding no hold as an end nobody can tell.
  test("a renewal finding no hold of the session has words of its own", async () => {
    const store = await holding();
    answer("renew", notHeld(""));
    await wait(TAKEN.renew_every_ms);
    const state = store.state();
    expect(state).toMatchObject({ phase: "ended", end: "unheld", words: END_WORDS.unheld });
    expect(END_WORDS.unheld).not.toBe(END_WORDS.unknown);
  });

  // Mutation: end the hold on a refusal something in front of the engine wrote.
  test("a renewal refused by something in front of the engine ends nothing, and is asked again", async () => {
    const store = await holding();
    answer("renew", gateway(403));
    await wait(TAKEN.renew_every_ms);
    expect(store.state().phase).toBe("held");
    await wait(500);
    expect(of("renew").map((r) => r.at)).toEqual([
      TAKEN.renew_every_ms,
      TAKEN.renew_every_ms + 500,
    ]);
    expect(of("release")).toEqual([]);
  });

  // Mutation: stop asking a renewal again after a 503 naming no wait, draw the
  // backoff without its jitter, or let it climb past 4 s.
  test("a renewal refused 503 naming no wait is asked again on a jittered backoff to 4 s, inside the lease", async () => {
    vi.spyOn(Math, "random").mockReturnValue(0);
    const store = await holding();
    always("renew", () => unavailable());
    await wait(TAKEN.ttl_ms);
    const at = of("renew").map((r) => r.at);
    expect(at[0]).toBe(TAKEN.renew_every_ms);
    expect(at.slice(1).map((t, i) => t - at[i]!)).toEqual([
      250,
      500,
      1_000,
      ...Array.from({ length: 9 }, () => 2_000),
    ]);
    expect(store.state()).toMatchObject({ phase: "ended", end: "lapsed" });
  });

  // Mutation: wait out a wait named past the lease, ending only as it lapses,
  // or end without letting go, or end a hold whose hand-back may still end it.
  test("a wait the engine names past the lease ends the hold at once and lets go, a hand-back aside", async () => {
    const store = await holding();
    answer("renew", refusal(503, "draining", {}, { "Retry-After": "30" }));
    answer("release", unavailable(2));
    await wait(TAKEN.renew_every_ms);
    expect(store.state()).toEqual({
      phase: "ended",
      end: "lapsed",
      note: null,
      sent: null,
      words: END_WORDS.lapsed,
      told: EPOCH,
      untold: false,
    });
    await wait(60_000);
    expect(of("release").map((r) => r.at)).toEqual([
      TAKEN.renew_every_ms,
      TAKEN.renew_every_ms + 2_000,
    ]);
    expect(of("renew")).toHaveLength(1);

    const handing = await shownHolding();
    const handBack = deferred();
    answer("handBack", handBack.promise);
    answer("renew", refusal(503, "draining", {}, { "Retry-After": "30" }));
    handing.handBack("done", "Done.");
    await wait(TAKEN.renew_every_ms);
    expect(handing.state().phase).toBe("handing_back");
    handBack.give(engineJson({ note: "delivered" }, 200));
    await flush();
    expect(handing.state()).toMatchObject({
      phase: "ended",
      end: "handed_back",
      note: "delivered",
    });
  });

  // Mutation: return a hand-back given up to a hold no renewal the engine allows can keep.
  test("a hand-back given up after a renewal was refused a wait past the lease ends lapsed", async () => {
    const store = await shownHolding();
    const handBack = deferred();
    answer("handBack", handBack.promise);
    answer("renew", refusal(503, "draining", {}, { "Retry-After": "30" }));
    store.handBack("done", "Done.");
    await wait(TAKEN.renew_every_ms);
    expect(store.state().phase).toBe("handing_back");
    handBack.give(refusal(503, "draining", {}, { "Retry-After": "30" }));
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "lapsed", note: "not_delivered" });
    expect(of("release").map((r) => r.at)).toEqual([TAKEN.renew_every_ms]);
  });

  // Mutation: renew at once whatever wait the engine named.
  test("a wait the engine named holds back every renewal, the ones at once included", async () => {
    const store = await holding();
    answer("renew", unavailable(5));
    await wait(TAKEN.renew_every_ms);
    setVisibility("hidden");
    setVisibility("visible");
    store.viewed(view("free"), BOOT);
    expect(store.state().phase).toBe("suspended");
    await wait(4_999);
    expect(of("renew")).toHaveLength(1);
    await wait(1);
    expect(of("renew").map((r) => r.at)).toEqual([
      TAKEN.renew_every_ms,
      TAKEN.renew_every_ms + 5_000,
    ]);
  });
});

describe("letting go", () => {
  // Mutation: give up on a release answered 503.
  test("a release answered 503 is asked again after its wait until 204, after the last panel is gone", async () => {
    const store = newStore();
    const shown = store.retain();
    await holding(store);
    answer("release", unavailable(2), unavailable(2));
    shown();
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    expect(of("release")).toHaveLength(1);
    await wait(2_000);
    expect(of("release")).toHaveLength(2);
    await wait(2_000);
    expect(of("release")).toHaveLength(3);
    await wait(60_000);
    expect(of("release")).toHaveLength(3);
    expect(new Set(of("release").map((r) => r.query.toString())).size).toBe(1);
  });

  // Mutation: ask a release again past the lease.
  test("a release is asked again only until the lease since the last renewal has run out", async () => {
    const store = await holding();
    always("release", () => unavailable(2));
    await wait(TAKEN.renew_every_ms);
    store.letGo();
    await wait(60_000);
    const releases = of("release");
    expect(releases.length).toBeGreaterThan(1);
    expect(releases.every((r) => r.at < TAKEN.renew_every_ms + TAKEN.ttl_ms)).toBe(true);
    expect(releases.at(-1)!.at).toBeGreaterThan(TAKEN.renew_every_ms + TAKEN.ttl_ms - 2_001);
  });

  // Mutation: judge the panel count at once rather than a microtask later.
  test("a panel moved within one commit keeps control, and the last unmount lets go", async () => {
    const store = newStore();
    const first = store.retain();
    await holding(store);
    first();
    const second = store.retain();
    await flush();
    expect(store.state().phase).toBe("held");
    expect(of("release")).toEqual([]);
    second();
    second();
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    expect(of("release")).toHaveLength(1);
  });

  // Mutation: keep a settled store for the launch.
  test("a store nothing shows and nothing is left to send for is forgotten", async () => {
    const store = newStore();
    const shown = store.retain();
    await holding(store);
    answer("release", unavailable(2));
    shown();
    await flush();
    expect(controlOf(TURN, store.launchId)).toBe(store);
    await wait(2_000);
    const again = controlOf(TURN, store.launchId);
    expect(again).not.toBe(store);
    expect(again.state()).toEqual({ phase: "idle", refusal: null, told: 0, untold: false });
  });

  // Mutation: send the page's last release as an ordinary request, or keep renewing after it.
  test("pagehide lets go by a request that outlives the page, and a restored page holds no take", async () => {
    const store = await holding();
    window.dispatchEvent(new Event("pagehide"));
    const [release] = of("release");
    expect(release?.keepalive).toBe(true);
    expect(release?.query.get("epoch")).toBe(String(EPOCH));
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    window.dispatchEvent(Object.assign(new Event("pageshow"), { persisted: true }));
    setVisibility("visible");
    await wait(60_000);
    expect(of("renew")).toEqual([]);
    expect(of("release")).toHaveLength(1);
  });

  // Mutation: let the page go without the hand-back it was asking.
  test("pagehide during a hand-back sends it again by a request that outlives the page", async () => {
    const store = await holding();
    answer("handBack", "hang");
    expect(store.handBack("done", "Signed in.")).toBe(true);
    window.dispatchEvent(new Event("pagehide"));
    const [first, last] = of("handBack");
    expect(last?.keepalive).toBe(true);
    expect(last?.body).toEqual(first?.body);
    expect(of("release")).toEqual([]);
    expect(store.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "unknown" });
  });

  // Mutation: give a release no deadline of its own, the transport's 30 s, the lease's whole length.
  test("a release unanswered gives way to the next try after renew_every_ms", async () => {
    const store = await holding();
    answer("release", "hang");
    store.letGo();
    await wait(TAKEN.renew_every_ms + 500);
    expect(of("release").map((r) => r.at)).toEqual([0, TAKEN.renew_every_ms + 500]);
  });

  // Mutation: ask a release the engine refused for good again.
  test("a release the engine refused for good is not asked again", async () => {
    const cases: [string, Response][] = [
      ["signed out", refusal(401, "invalid_token")],
      ["a refusal naming no wait", refusal(400, "bad_params")],
    ];
    for (const [what, refused] of cases) {
      engine.forget();
      const store = await holding();
      answer("release", refused);
      store.letGo();
      await wait(60_000);
      expect(of("release"), what).toHaveLength(1);
      sessionRestored();
    }
  });

  // Mutation: keep the release's deadline at the lease before a renewal answered after Let go.
  test("a renewal answered after Let go moves the release's deadline with the lease it renewed", async () => {
    const store = await holding();
    const renewal = deferred();
    answer("renew", renewal.promise);
    await wait(TAKEN.renew_every_ms);
    always("release", () => unavailable(2));
    await wait(2_000);
    store.letGo();
    renewal.give(engineJson({ epoch: EPOCH }, 200));
    await flush();
    await wait(60_000);
    const releases = of("release").map((r) => r.at);
    expect(releases.at(-1)).toBeGreaterThan(TAKEN.ttl_ms);
    expect(releases.every((at) => at < TAKEN.renew_every_ms + TAKEN.ttl_ms)).toBe(true);
  });

  // Mutation: leave the releases still asking to the page that is going.
  test("pagehide asks each release still asking once more, by a request that outlives the page", async () => {
    const store = await holding();
    answer("release", unavailable(2));
    store.letGo();
    await flush();
    expect(of("release")).toHaveLength(1);
    window.dispatchEvent(new Event("pagehide"));
    const [first, last] = of("release");
    expect(last?.keepalive).toBe(true);
    expect(last?.query.toString()).toBe(first?.query.toString());
  });

  // Mutation: leave a take not yet answered to be held once its 202 reaches a restored page.
  test("pagehide before the 202 lets the take go once its epoch is known, never held", async () => {
    const store = newStore();
    const take = deferred();
    answer("take", take.promise);
    store.ask();
    store.confirm();
    await flush();
    window.dispatchEvent(new Event("pagehide"));
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    take.give(engineJson(TAKEN, 202));
    await flush();
    store.viewed(view("held"), BOOT);
    expect(store.state()).toMatchObject({ phase: "ended", end: "released" });
    expect(of("release")[0]?.query.get("epoch")).toBe(String(EPOCH));
    await wait(60_000);
    expect(of("renew")).toEqual([]);
  });

  // Mutation: keep a confirmation open past the page or the last panel going.
  test("a confirmation is withdrawn as the page goes, or its last panel", async () => {
    const paged = newStore();
    paged.ask();
    window.dispatchEvent(new Event("pagehide"));
    expect(paged.state()).toEqual({ phase: "idle", refusal: null, told: 0, untold: false });

    const panelled = newStore();
    const shown = panelled.retain();
    panelled.ask();
    shown();
    await flush();
    expect(panelled.state()).toEqual({ phase: "idle", refusal: null, told: 0, untold: false });
    panelled.confirm();
    expect(sent).toEqual([]);
  });

  // Mutation: say a lapse during a hand-back delivered its note, or say one
  // fate whether or not a try may still land.
  test("a lapse during a hand-back says the note's fate as far as its tries tell it", async () => {
    const inFlight = await shownHolding();
    answer("handBack", "hang");
    always("renew", () => "offline");
    await wait(5_000);
    inFlight.handBack("done", "Done.");
    await wait(TAKEN.ttl_ms - 5_000);
    expect(inFlight.state()).toEqual({
      phase: "ended",
      end: "lapsed",
      note: "unknown",
      sent: "Done.",
      words: endedWords("lapsed", "unknown", TAKEN),
      told: EPOCH,
      untold: false,
    });

    const refused = await shownHolding();
    always("handBack", () => unavailable(2));
    await wait(15_000);
    refused.handBack("done", "Done.");
    await wait(TAKEN.ttl_ms - 15_000);
    expect(of("handBack").at(-1)?.at).toBe(2 * TAKEN.ttl_ms - 1_000);
    expect(refused.state()).toMatchObject({ phase: "ended", end: "lapsed", note: "not_delivered" });
  });
});

describe("handing back", () => {
  // Mutation: count the note in UTF-16 units, or keep its control characters.
  test("a note is stripped and counted as the engine counts it, and one past its bound is not sent", async () => {
    expect(noteOf("a\u0000b\nc\u0085d\te")).toEqual({
      note: "ab\ncde",
      left: BROWSER_NOTE_MAX_CHARS - 6,
    });
    const store = await holding();
    const full = "\u{1F600}".repeat(BROWSER_NOTE_MAX_CHARS);
    expect(store.handBack("done", `${full}x`)).toBe(false);
    expect(of("handBack")).toEqual([]);
    expect(store.state().phase).toBe("held");
    expect(store.handBack("couldnt", `\u0007${full}`)).toBe(true);
    expect(of("handBack")[0]?.body).toEqual({
      launch_id: store.launchId,
      take: of("take")[0]?.body?.take,
      epoch: EPOCH,
      result: "couldnt",
      note: full,
    });
    expect(of("handBack")[0]?.path).toBe(`/executors/${TURN}/browser/control/hand-back`);
  });

  // A NOTE THE AGENT GOT GOES WITH THE HOLD: only one it did not get, or may
  // not have, is kept for the person.
  //
  // Mutations: read what a hand-back's answer says of its note wrongly, end
  // the hold otherwise, or keep a note the agent got.
  test("a hand-back ends control as its answer says, and says what became of the note", async () => {
    const cases: [string, Answer[], ControlEnd, NoteFate][] = [
      ["delivered", [engineJson({ note: "delivered" }, 200)], "handed_back", "delivered"],
      ["undelivered", [engineJson({ note: "undelivered" }, 200)], "handed_back", "undelivered"],
      ["unknown", [engineJson({ note: "unknown" }, 200)], "handed_back", "unknown"],
      [
        "a fate this build does not know",
        [engineJson({ note: "x" }, 200)],
        "handed_back",
        "unknown",
      ],
      ["handed back, its 200 lost", [notHeld("handed_back")], "handed_back", "unknown"],
      ["another end", [notHeld("lapsed")], "lapsed", "not_delivered"],
      ["no hold of the session", [notHeld("")], "unheld", "not_delivered"],
      ["the run's record gone", [refusal(409, "not_running")], "job_ended", "not_delivered"],
      ["the verb refused", [refusal(403, "unauthorized")], "revoked", "shown_to_nobody"],
      ["signed out", [refusal(401, "invalid_token")], "signed_out", "not_delivered"],
      ["asked again after a 503's wait", [unavailable(2)], "handed_back", "delivered"],
      ["asked again after its answer was lost", ["offline"], "handed_back", "delivered"],
    ];
    for (const [what, answers, end, note] of cases) {
      engine.forget();
      const store = await shownHolding();
      answer("handBack", ...answers);
      store.handBack("done", "Signed in as the company.");
      const take = of("take")[0]?.body?.take;
      expect(store.state(), what).toEqual({ phase: "handing_back", take, taken: TAKEN });
      await wait(2_000);
      // The note the fate is of, as the hand-back carried it, where the agent
      // did not get it.
      expect(store.state(), what).toEqual({
        phase: "ended",
        end,
        note,
        sent: note === "delivered" ? null : "Signed in as the company.",
        words: endedWords(end, note, TAKEN),
        told: EPOCH,
        untold: false,
      });
      const bodies = new Set(of("handBack").map((r) => JSON.stringify(r.body)));
      expect(bodies.size, what).toBe(1);
      expect(of("release"), what).toEqual([]);
      sessionRestored();
    }
  });

  // Mutation: say a fate for a hand-back that carried no note.
  test("a hand-back with no note says nothing of one, whatever it was answered", async () => {
    const store = await holding();
    answer("handBack", refusal(403, "unauthorized"));
    store.handBack("done", "\u0000");
    await flush();
    expect(store.state()).toEqual({
      phase: "ended",
      end: "revoked",
      note: "none",
      sent: null,
      words: END_WORDS.revoked,
      told: EPOCH,
      untold: false,
    });
  });

  // Mutation: stop renewing while a hand-back is asked, or end the hold on a refusal that ends nothing.
  test("a hand-back answered 500, 400 or a 503 naming no wait returns to the hold, its renewals gone on", async () => {
    const cases: [number, string][] = [
      [500, "internal_error"],
      [400, "invalid_body"],
      [503, "unavailable"],
    ];
    for (const [status, code] of cases) {
      const what = `${status} ${code}`;
      engine.forget();
      const store = await shownHolding();
      const handBack = deferred();
      answer("handBack", handBack.promise);
      store.handBack("couldnt", "The page asked for a code.");
      await wait(TAKEN.renew_every_ms);
      expect(of("renew"), what).toHaveLength(1);
      handBack.give(refusal(status, code));
      await flush();
      const state = store.state();
      expect(state, what).toMatchObject({ phase: "held", unusedSince: null });
      expect(state.phase === "held" && state.refusal?.sentence, what).toBe(
        `The engine says ${code}.`,
      );
      store.viewed(view("free"), BOOT);
      expect(store.state().phase, what).toBe("suspended");
      expect(store.handBack("done", ""), what).toBe(true);
      await flush();
      expect(store.state(), what).toMatchObject({ phase: "ended", end: "handed_back" });
    }
  });

  // Mutation: read a renewal finding the hold handed back as an end the hand-back did not make.
  test("a renewal finding the hold handed back while the hand-back waits reads as handed back", async () => {
    const store = await shownHolding();
    await wait(TAKEN.renew_every_ms - 1_000);
    answer("handBack", unavailable(2));
    answer("renew", notHeld("handed_back"));
    store.handBack("done", "Done.");
    await wait(1_000);
    expect(store.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "unknown" });
    await wait(60_000);
    expect(of("handBack")).toHaveLength(1);
  });

  // Mutation: let go of a hold whose hand-back is still asked as its last panel goes.
  test("the last panel going lets a hand-back finish", async () => {
    const store = newStore();
    const shown = store.retain();
    await holding(store);
    const handBack = deferred();
    answer("handBack", handBack.promise);
    store.handBack("done", "Done.");
    shown();
    await flush();
    expect(store.state().phase).toBe("handing_back");
    expect(of("release")).toEqual([]);
    handBack.give(engineJson({ note: "delivered" }, 200));
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "delivered" });
    expect(of("release")).toEqual([]);
  });

  // Mutation: return to a hold no panel shows after a hand-back refused, renewing it with nobody watching.
  test("a hand-back refused after the last panel went lets go", async () => {
    const cases: [string, Response][] = [
      ["500", refusal(500, "internal_error")],
      ["a 503 naming no wait", unavailable()],
      ["a 503 naming a wait", unavailable(2)],
    ];
    for (const [what, refused] of cases) {
      engine.forget();
      const store = newStore();
      const shown = store.retain();
      await holding(store);
      const handBack = deferred();
      answer("handBack", handBack.promise);
      store.handBack("done", "Done.");
      shown();
      await flush();
      expect(store.state().phase, what).toBe("handing_back");
      handBack.give(refused);
      await flush();
      expect(store.state(), what).toMatchObject({
        phase: "ended",
        end: "released",
        note: "not_delivered",
      });
      expect(of("release"), what).toHaveLength(1);
      await wait(60_000);
      expect(of("handBack"), what).toHaveLength(1);
      expect(of("renew"), what).toEqual([]);
    }
  });

  // Mutation: keep asking a hand-back again with no panel left to show it.
  test("a hand-back waiting to be asked again as the last panel goes is let go at once", async () => {
    const store = newStore();
    const shown = store.retain();
    await holding(store);
    always("handBack", () => unavailable(2));
    store.handBack("done", "Done.");
    await flush();
    expect(of("handBack")).toHaveLength(1);
    shown();
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released", note: "not_delivered" });
    expect(of("release")).toHaveLength(1);
    await wait(60_000);
    expect(of("handBack")).toHaveLength(1);
  });

  // Mutation: ask a hand-back again for as long as renewals keep its hold, or
  // start a try with less than a renewal period of the lease left.
  test("a hand-back is asked again only within one lease of its press, then returns to the hold", async () => {
    const store = await shownHolding();
    always("handBack", () => unavailable(2));
    store.handBack("done", "Done.");
    await wait(TAKEN.ttl_ms);
    const tries = of("handBack").map((r) => r.at);
    expect(tries).toEqual(Array.from({ length: 11 }, (_, i) => i * 2_000));
    expect(store.state()).toMatchObject({ phase: "held", refusal: { status: 503 } });
    await wait(60_000);
    expect(of("handBack")).toHaveLength(tries.length);
    expect(of("renew").length).toBeGreaterThan(3);
    store.letGo();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released", note: null });
  });

  // Mutation: give each try the transport's whole deadline, or close the note's fate on an unanswered last try.
  test("a hand-back unanswered at the lease's end returns to the hold, its note's fate left open", async () => {
    const store = await shownHolding();
    answer("handBack", unavailable(2), "hang");
    store.handBack("done", "Done.");
    await wait(TAKEN.ttl_ms - 1);
    expect(store.state().phase).toBe("handing_back");
    expect(of("handBack").map((r) => r.at)).toEqual([0, 2_000]);
    await wait(1);
    const state = store.state();
    expect(state.phase).toBe("held");
    expect(state.phase === "held" && state.refusal?.unanswered).toBe(true);
    answer("renew", notHeld("handed_back"));
    await wait(TAKEN.renew_every_ms);
    expect(store.state()).toEqual({
      phase: "ended",
      end: "handed_back",
      note: "unknown",
      sent: "Done.",
      words: endedWords("handed_back", "unknown", TAKEN),
      told: EPOCH,
      untold: false,
    });
  });

  // Mutation: close the note's fate as the hold is let go after a last try whose answer was lost.
  test("letting go after a hand-back whose last try was lost says its note's fate is unknown", async () => {
    const store = await shownHolding();
    always("handBack", () => "hang");
    store.handBack("done", "Done.");
    await wait(TAKEN.ttl_ms);
    expect(store.state().phase).toBe("held");
    expect(of("handBack")).toHaveLength(1);
    store.letGo();
    expect(store.state()).toMatchObject({ phase: "ended", end: "released", note: "unknown" });
  });

  // Mutation: send a try whose timer the page held back past the bound, with nothing left to wait for it.
  test("a hand-back try whose timer fires past its bound is not sent", async () => {
    const store = await shownHolding();
    always("handBack", () => unavailable(2));
    store.handBack("done", "Done.");
    await wait(18_000);
    expect(of("handBack")).toHaveLength(10);
    const now = performance.now.bind(performance);
    vi.spyOn(performance, "now").mockImplementation(() => now() + 1_000);
    await wait(2_000);
    expect(of("handBack")).toHaveLength(10);
    expect(store.state()).toMatchObject({ phase: "held", refusal: { status: 503 } });
  });

  // Mutation: return to held whatever the view says, or leave suspended to its next period.
  test("a hand-back refused while the view says otherwise returns to suspended, renewing at once", async () => {
    const store = await shownHolding();
    const handBack = deferred();
    answer("handBack", handBack.promise);
    store.handBack("done", "Done.");
    store.viewed(view("free"), BOOT);
    expect(store.state().phase).toBe("handing_back");
    expect(of("renew")).toEqual([]);
    handBack.give(refusal(500, "internal_error"));
    await flush();
    expect(store.state().phase).toBe("suspended");
    expect(of("renew")).toHaveLength(1);
  });

  // Mutation: end at a renewal finding the hold handed back while a try is in
  // flight, or forget it as that try is refused.
  test("a renewal finding the hold handed back leaves the try in flight to say the note's fate", async () => {
    const delivered = await shownHolding();
    const first = deferred();
    answer("handBack", first.promise);
    answer("renew", notHeld("handed_back"));
    delivered.handBack("done", "Done.");
    await wait(TAKEN.renew_every_ms);
    expect(delivered.state().phase).toBe("handing_back");
    first.give(engineJson({ note: "delivered" }, 200));
    await flush();
    expect(delivered.state()).toMatchObject({
      phase: "ended",
      end: "handed_back",
      note: "delivered",
    });

    const refused = await shownHolding();
    const second = deferred();
    answer("handBack", second.promise);
    answer("renew", notHeld("handed_back"));
    refused.handBack("done", "Done.");
    await wait(TAKEN.renew_every_ms);
    second.give(refusal(500, "internal_error"));
    await flush();
    expect(refused.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "unknown" });
  });

  // Mutation: ask a hand-back whose answer was lost again at a fixed pace.
  test("a hand-back whose answer was lost is asked again on a doubling backoff", async () => {
    const store = await shownHolding();
    answer("handBack", "offline", "offline", "offline");
    store.handBack("done", "Done.");
    await wait(4_000);
    expect(of("handBack").map((r) => r.at)).toEqual([0, 500, 1_500, 3_500]);
    expect(store.state()).toMatchObject({ phase: "ended", end: "handed_back", note: "delivered" });
  });
});

describe("a 429", () => {
  /** A proxy's `429`: no engine mark, naming retryAfter where given. */
  const throttled = (retryAfter?: string) =>
    new Response("Too many requests", {
      status: 429,
      headers: retryAfter === undefined ? {} : { "Retry-After": retryAfter },
    });

  /** The time from each request of kind to the next. */
  const gaps = (kind: ControlRequest) => {
    const at = of(kind).map((r) => r.at);
    return at.slice(1).map((t, i) => t - at[i]!);
  };

  // Mutation: ask again at once after a 429 naming zero, on the backoff after
  // one naming none, or cut a longer wait one names to the floor.
  test("nothing a 429 refused is asked again within a second, on any path", async () => {
    // What refused it, and the wait before the same request goes again.
    const cases: [string, () => Response, number][] = [
      ["a proxy's naming zero", () => throttled("0"), 1_000],
      ["a proxy's naming no wait", () => throttled(), 1_000],
      [
        "the engine's naming 2 s",
        () => refusal(429, "throttled", {}, { "Retry-After": "2" }),
        2_000,
      ],
    ];
    for (const [what, refused, gap] of cases) {
      engine.forget();
      const taking = newStore();
      answer("take", refused());
      taking.ask();
      taking.confirm();
      await flush();
      await wait(gap + 1_000);
      expect(gaps("take"), `take, ${what}`).toEqual([gap]);
      taking.cancel();

      engine.forget();
      const renewing = await holding();
      answer("renew", refused());
      await wait(TAKEN.renew_every_ms + gap + 1_000);
      expect(gaps("renew"), `renewal, ${what}`).toEqual([gap]);

      engine.forget();
      answer("release", refused());
      renewing.letGo();
      await wait(gap + 1_000);
      expect(gaps("release"), `release, ${what}`).toEqual([gap]);

      engine.forget();
      const handing = await shownHolding();
      answer("handBack", refused());
      handing.handBack("done", "Done.");
      await wait(gap + 1_000);
      expect(gaps("handBack"), `hand-back, ${what}`).toEqual([gap]);
    }

    // A cancelled take a proxy refused may have landed: asked again once, as late.
    engine.forget();
    const cancelled = newStore();
    const take = deferred();
    answer("take", take.promise);
    cancelled.ask();
    cancelled.confirm();
    await flush();
    cancelled.cancel();
    take.give(throttled("0"));
    await wait(2_000);
    expect(gaps("take")).toEqual([1_000]);
  });
});

describe("idle", () => {
  // Mutation: anchor the idle clock on a view saying held again.
  // Mutation: say since when it is unused from the warning rather than the
  // anchor, or the anchor before it is due.
  test("idle is anchored on the first held and on queued input only, and never ends control", async () => {
    const store = await holding();
    const held = Date.now();
    await wait(TAKEN.idle_warn_ms - 1);
    expect(store.state()).toMatchObject({ phase: "held", unusedSince: null });
    store.queued();
    const queued = Date.now();
    await wait(TAKEN.idle_warn_ms - 100_000);
    expect(store.state()).toMatchObject({ phase: "held", unusedSince: null });
    store.viewed(view("free"), BOOT);
    store.viewed(view("held"), BOOT);
    await wait(100_000 - 1);
    expect(store.state()).toMatchObject({ phase: "held", unusedSince: null });
    await wait(1);
    expect(store.state()).toMatchObject({ phase: "held", unusedSince: queued });
    expect(queued).toBeGreaterThan(held);
    store.queued();
    expect(store.state()).toMatchObject({ phase: "held", unusedSince: null });
    const renewals = of("renew").length;
    await wait(10 * TAKEN.idle_warn_ms);
    expect(store.state()).toMatchObject({
      phase: "held",
      unusedSince: Date.now() - 10 * TAKEN.idle_warn_ms,
    });
    expect(of("renew").length).toBeGreaterThan(renewals);
  });
});

describe("what the person's input tells it", () => {
  // Mutation: clear checking on the 200 of a renewal sent before input was refused.
  test("input refused for a renewal to judge waits for a renewal sent since", async () => {
    const store = await holding();
    const inFlight = deferred();
    answer("renew", inFlight.promise);
    await wait(TAKEN.renew_every_ms);
    expect(of("renew")).toHaveLength(1);
    store.recheck();
    expect(store.state()).toMatchObject({ phase: "held", checking: true });
    expect(of("renew")).toHaveLength(1);
    inFlight.give(engineJson({ epoch: EPOCH }, 200));
    await flush();
    expect(store.state()).toMatchObject({ phase: "held", checking: false });
    expect(of("renew").map((r) => r.at)).toEqual([TAKEN.renew_every_ms, TAKEN.renew_every_ms]);

    answer("renew", unavailable(2));
    store.recheck();
    await flush();
    expect(store.state()).toMatchObject({ phase: "held", checking: true });
    await wait(2_000);
    expect(store.state()).toMatchObject({ phase: "held", checking: false });

    answer("renew", refusal(403, "forbidden"));
    store.recheck();
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "revoked" });
  });

  // Mutation: end the hold on an input 403, or on a refusal that ends nothing.
  test("input refused by an end of the hold ends it, and nothing else does", async () => {
    /** A refusal as the transport reads one, the engine's where marked. */
    const refused = (status: number, body: Record<string, unknown>, marked = true) =>
      new RestError(status, body, status === 503 ? 1 : null, marked);
    for (const [what, err, end] of [
      ["over", refused(409, { error: "control_not_held", ended_by: "idle" }), "idle"],
      ["the run's record gone", refused(409, { error: "not_running" }), "job_ended"],
      ["signed out", refused(401, { error: "invalid_token" }), "signed_out"],
    ] as const) {
      const store = await holding();
      store.inputRefused(err);
      expect(store.state(), what).toMatchObject({ phase: "ended", end });
    }
    const store = await holding();
    store.inputRefused(refused(403, { error: "forbidden" }));
    store.inputRefused(refused(503, { error: "unavailable" }));
    store.inputRefused(refused(409, { error: "control_not_held", ended_by: "idle" }, false));
    expect(store.state()).toMatchObject({ phase: "held", checking: false });
  });

  // Mutation: tell listeners of a view only where the state it draws changed.
  test("a view naming another boot is told to every listener, the state unchanged", async () => {
    const store = await holding();
    const heard = vi.fn();
    store.subscribe(heard);
    const before = store.state();
    store.viewed(view("held"), BOOT);
    expect(heard).not.toHaveBeenCalled();
    store.viewed(view("held"), "fedcba9876543210");
    expect(heard).toHaveBeenCalledTimes(1);
    expect(store.state()).toBe(before);
    expect(store.boot()).toBe("fedcba9876543210");
  });
});
