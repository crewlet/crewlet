/**
 * The outbox against a stubbed engine, on fake timers: a held store's input
 * batched, paced, sent again and dropped as the input route's reference says.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import {
  BROWSER_BATCH_BURST,
  BROWSER_BATCH_MAX_BYTES,
  BROWSER_BATCH_MAX_EVENTS,
  BROWSER_BATCH_RATE,
  BROWSER_LATENCY_MAX_MS,
  BROWSER_LATENCY_MAX_SAMPLES,
  BROWSER_TEXT_MAX_CHARS,
  BROWSER_WHEEL_MAX,
} from "~/contract/browser.ts";
import { sessionRestored } from "~/protocol/signin.ts";
import type {
  BrowserControl,
  BrowserControlTaken,
  BrowserInputEvent,
  BrowserLatencySample,
} from "~/protocol/types.ts";
import { ENGINE_HEADERS, engineJson } from "~/test/engineAnswer.ts";
import { outboxOf, type CopyAnswer, type Outbox } from "./outbox.ts";
import { controlOf, type ControlStore } from "./store.ts";

const TURN = "0190a5c1-0000-7000-8000-00000000c0de";
const EPOCH = 7;
const BOOT = "0123456789abcdef";
const REBOOT = "fedcba9876543210";
const TAKEN: BrowserControlTaken = {
  epoch: EPOCH,
  phase: "taking",
  ttl_ms: 30_000,
  renew_every_ms: 10_000,
  arm_limit_ms: 90_000,
  idle_limit_ms: 300_000,
  idle_warn_ms: 240_000,
};

/** What a request is, by its method and path. */
type Kind = "take" | "renew" | "release" | "input";

/** A batch's body as the engine reads it. */
interface Body {
  launch_id: string;
  take: string;
  epoch: number;
  seq: number;
  boot: string;
  events: Record<string, unknown>[];
  latency?: BrowserLatencySample[];
}

/** One request the stub heard, its body as sent, and when. */
interface Sent {
  kind: Kind;
  raw: string;
  body: Record<string, unknown> | undefined;
  at: number;
}

/** An answer: the engine's, one given later, made from the batch, none, or nothing reached. */
type Answer = Response | Promise<Response> | ((body: Body) => Response) | "hang" | "offline";

/** A batch played whole, a copy among it answered with the page's words. */
const applied = (b: Body): Response =>
  engineJson(
    {
      result: "applied",
      applied: b.events.length,
      copied_cut: false,
      ...(b.events.some((e) => e.kind === "copy") ? { copied: "the selection" } : {}),
    },
    200,
  );

/** A batch refused at index for reason, those before it played. */
const refusedAt =
  (index: number, reason: string, extra: Record<string, unknown> = {}) =>
  (b: Body): Response => {
    const copied = b.events.slice(0, index).some((e) => e.kind === "copy");
    return engineJson(
      {
        result: "refused",
        applied: index,
        index,
        reason,
        copied_cut: false,
        ...(copied ? { copied: "the selection" } : {}),
        ...extra,
      },
      200,
    );
  };

/** A batch refused at index until the person's word on id, count characters of the text there gone. */
const asking = (index: number, id: string, count?: number) =>
  refusedAt(index, "unknown_field", {
    field: id,
    ...(count === undefined ? {} : { typed: count }),
  });

/** An engine refusal: its status, code and detail, and any headers. */
function refusal(
  status: number,
  error: string,
  detail: Record<string, unknown> = {},
  headers: Record<string, string> = {},
): Response {
  return engineJson({ error, message: `The engine says ${error}.`, ...detail }, status, headers);
}

const unknownOutcome = () =>
  refusal(503, "unavailable", { outcome: "unknown", epoch: EPOCH, seq: 1 }, { "Retry-After": "1" });

const DEFAULTS: Record<Kind, () => Answer> = {
  take: () => engineJson(TAKEN, 202),
  renew: () => engineJson({ epoch: EPOCH }, 200),
  release: () => new Response(null, { status: 204, headers: ENGINE_HEADERS }),
  input: () => applied,
};

let sent: Sent[];
let queued: Record<Kind, Answer[]>;
let launches = 0;

/**
 * The job's bucket as the engine keeps it, where a case asks for one: every
 * try pays as it arrives, the network holding each for the next of `delays`
 * in turn, and its answer comes back as it arrives.
 */
interface EngineBucket {
  tokens: number;
  at: number;
  delays: number[];
  tries: number;
}
let bucket: EngineBucket | null;

/** The engine's bucket made full now, its tries held for delays in turn. */
function fullBucket(delays = [0]): EngineBucket {
  return { tokens: BROWSER_BATCH_BURST, at: performance.now(), delays, tries: 0 };
}

/** Charges b a try arriving now; false where it holds no token for it. */
function charge(b: EngineBucket): boolean {
  const now = performance.now();
  b.tokens = Math.min(BROWSER_BATCH_BURST, b.tokens + ((now - b.at) * BROWSER_BATCH_RATE) / 1000);
  b.at = now;
  if (b.tokens < 1 - 1e-9) return false;
  b.tokens -= 1;
  return true;
}

/** The engine answers the next requests of kind with these, in turn. */
function answer(kind: Kind, ...next: Answer[]) {
  queued[kind].push(...next);
}

/** An answer the case gives when it chooses. */
function deferred() {
  let give!: (response: Response) => void;
  const promise = new Promise<Response>((resolve) => {
    give = resolve;
  });
  return { promise, give };
}

function kindOf(method: string, path: string, body: Record<string, unknown> | undefined): Kind {
  if (method === "DELETE") return "release";
  if (method === "POST" && path.endsWith("/browser/input")) return "input";
  return body && "epoch" in body ? "renew" : "take";
}

const of = (kind: Kind) => sent.filter((r) => r.kind === kind);
const batches = () => of("input").map((r) => r.body as unknown as Body);
const seqs = () => batches().map((b) => b.seq);

const flush = () => vi.advanceTimersByTimeAsync(0);
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

/** What a view says of control. */
function view(phase: BrowserControl["phase"]): BrowserControl {
  return phase === "free"
    ? { phase, epoch: 0, holder: "", you: false, since: null }
    : { phase, epoch: EPOCH, holder: "lead", you: true, since: "2026-12-14T10:00:00Z" };
}

/** A store of a launch no other case names, taken and held, and its outbox. */
async function holding(): Promise<{ store: ControlStore; outbox: Outbox }> {
  launches++;
  const store = controlOf(TURN, `0190a5c1-0000-7000-8000-${String(launches).padStart(12, "0")}`);
  store.ask();
  store.confirm();
  await flush();
  store.viewed(view("held"), BOOT);
  const outbox = outboxOf(store);
  expect(outbox.accepting()).toBe(true);
  return { store, outbox };
}

const FRAME = { boot: BOOT, seq: 3 };
const move = (x: number, frame = FRAME): BrowserInputEvent => ({
  kind: "mouse",
  action: "move",
  x,
  y: 10,
  frame,
});
const button = (action: "down" | "up", frame = FRAME): BrowserInputEvent => ({
  kind: "mouse",
  action,
  x: 5,
  y: 5,
  button: "left",
  ...(action === "down" ? { clicks: 1 } : {}),
  frame,
});
const wheel = (dy: number, x = 5): BrowserInputEvent => ({
  kind: "wheel",
  x,
  y: 5,
  dx: 0,
  dy,
  frame: FRAME,
});
/** An event of kind's. */
type Of<K extends BrowserInputEvent["kind"]> = Extract<BrowserInputEvent, { kind: K }>;
const typed = (text: string, source: Of<"text">["source"] = "typed"): BrowserInputEvent => ({
  kind: "text",
  text,
  source,
});
const key = (name: Of<"key">["key"]): BrowserInputEvent => ({
  kind: "key",
  action: "press",
  key: name,
});

/** The person's word on id, as the box hears it. */
const word = (id: string): BrowserInputEvent => ({ kind: "confirm_field", field: id });

/** A key pressed with Shift held, which the box keeps down after it. */
const shifted: BrowserInputEvent = {
  kind: "key",
  action: "press",
  key: "ArrowLeft",
  modifiers: ["Shift"],
};

/** A space typed under Shift, which the box keeps Shift down after, as a key's. */
const shiftSpace: BrowserInputEvent = {
  kind: "text",
  text: " ",
  source: "typed",
  modifiers: ["Shift"],
};

/** The bytes of a body as it was sent. */
const bytesOf = (r: Sent) => new TextEncoder().encode(r.raw).length;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance", "Date"] });
  vi.spyOn(Math, "random").mockReturnValue(1);
  sent = [];
  queued = { take: [], renew: [], release: [], input: [] };
  bucket = null;
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string, init: RequestInit) => {
      const path = new URL(url).pathname;
      const raw = typeof init.body === "string" ? init.body : "";
      const body = raw ? (JSON.parse(raw) as Record<string, unknown>) : undefined;
      const kind = kindOf(init.method ?? "GET", path, body);
      sent.push({ kind, raw, body, at: performance.now() });
      const next = queued[kind].shift() ?? DEFAULTS[kind]();
      if (next === "offline") return Promise.reject(new TypeError("Failed to fetch"));
      const engine = kind === "input" ? bucket : null;
      const arrived = (): Response | Promise<Response> | "hang" => {
        if (engine && !charge(engine)) return refusal(429, "too_fast", {}, { "Retry-After": "1" });
        return typeof next === "function" ? next(body as unknown as Body) : next;
      };
      const delay = engine ? engine.delays[engine.tries++ % engine.delays.length]! : 0;
      return new Promise<Response>((resolve, reject) => {
        init.signal?.addEventListener("abort", () =>
          reject(new DOMException("The operation was aborted.", "AbortError")),
        );
        const arrive = () => {
          const given = arrived();
          if (given !== "hang") Promise.resolve(given).then(resolve, reject);
        };
        if (delay > 0) setTimeout(arrive, delay);
        else arrive();
      });
    }),
  );
});

afterEach(async () => {
  // Every hold a case left lets go, so none sends into the next case.
  queued = { take: [], renew: [], release: [], input: [] };
  window.dispatchEvent(new Event("pagehide"));
  await vi.runAllTimersAsync();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  sessionRestored();
});

describe("sending", () => {
  // Mutation: send a batch while another is out.
  test("one batch in flight, sent at once when idle", async () => {
    const { store, outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    expect(outbox.push([button("down"), button("up")])).toBe(true);
    await flush();
    expect(batches()).toEqual([
      {
        launch_id: store.launchId,
        take: of("take")[0]?.body?.take,
        epoch: EPOCH,
        seq: 1,
        boot: BOOT,
        events: [button("down"), button("up")],
      },
    ]);
    expect(of("input")[0]?.at).toBe(0);
    outbox.push([key("Enter")]);
    outbox.push([typed("hello")]);
    await wait(1_000);
    expect(batches()).toHaveLength(1);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 2, events: [key("Enter"), typed("hello")] });
    expect(of("input")[1]?.at).toBe(1_000);
  });

  /** The statuses the engine answered the outbox's tries with, in turn. */
  const answered = () =>
    Promise.all(
      vi
        .mocked(fetch)
        .mock.results.filter((_, i) => sent[i]?.kind === "input")
        .map(async (r) => ((await r.value) as Response).status),
    );

  // Mutation: let a burst of five go.
  test("the bucket never earns a 429, paced at it and not below", async () => {
    const { outbox } = await holding();
    bucket = fullBucket();
    for (let i = 0; i < 300; i++) {
      outbox.push([key(i % 2 ? "ArrowDown" : "ArrowUp")]);
      await wait(10);
    }
    await wait(1_000);
    expect((await answered()).filter((s) => s === 429)).toEqual([]);
    // A burst of 4, then 20 a second.
    expect(of("input").filter((r) => r.at < 3_000)).toHaveLength(BROWSER_BATCH_BURST + 59);
    expect(batches().flatMap((b) => b.events)).toHaveLength(300);
  });

  // Mutation: pay for a try as it is sent.
  test("the bucket never earns a 429, whatever the network holds a try for", async () => {
    const { outbox } = await holding();
    bucket = fullBucket([40, 0]);
    const pushed: BrowserInputEvent[] = [];
    for (let i = 0; i < 300; i++) {
      pushed.push(key(i % 2 ? "ArrowDown" : "ArrowUp"));
      outbox.push([pushed.at(-1)!]);
      await wait(10);
    }
    await wait(2_000);
    expect((await answered()).filter((s) => s === 429)).toEqual([]);
    expect(batches().flatMap((b) => b.events)).toEqual(pushed);
  });

  // Mutation: pay nothing for a try the engine answered `control_arming`.
  test("a try sent again pays as a batch", async () => {
    vi.mocked(Math.random).mockReturnValue(0);
    const { outbox } = await holding();
    bucket = fullBucket();
    answer("input", applied, applied, applied, applied, refusal(409, "control_arming"));
    outbox.push(Array.from({ length: BROWSER_BATCH_MAX_EVENTS }, () => key("Enter")));
    for (let i = 1; i < 7; i++) {
      outbox.push(Array.from({ length: BROWSER_BATCH_MAX_EVENTS }, () => key("Tab")));
    }
    await wait(2_000);
    expect((await answered()).filter((s) => s === 429)).toEqual([]);
    expect(seqs()).toEqual([1, 2, 3, 4, 5, 5, 6, 7]);
  });

  // Mutation: build the body again at each try.
  test("a body is frozen at its first send", async () => {
    const { outbox } = await holding();
    answer(
      "input",
      unknownOutcome(),
      "offline",
      refusal(429, "too_fast", {}, { "Retry-After": "1" }),
    );
    outbox.push([typed("one")]);
    await flush();
    outbox.push([typed("two")]);
    outbox.push([key("Tab")]);
    await wait(10_000);
    const [first, ...rest] = of("input");
    expect(rest.slice(0, 3).map((r) => r.raw)).toEqual([first?.raw, first?.raw, first?.raw]);
    expect(batches()[4]).toMatchObject({ seq: 2, events: [typed("two"), key("Tab")] });
  });

  // Mutation: free the seq of a batch answered 503 naming a wait or 500, or keep the seq of one refused 403 or 415.
  test("only a batch refused before the seat's holder heard of it frees its seq", async () => {
    const cases: [string, Answer, number[]][] = [
      ["unreadable", refusal(400, "invalid_body", { why: "bounds" }), [1, 1]],
      ["too large", refusal(413, "body_too_large"), [1, 1]],
      ["not JSON", refusal(415, "unsupported_media_type"), [1, 1]],
      ["the verb refused", refusal(403, "forbidden"), [1, 1]],
      ["a node no wait repairs", refusal(503, "unavailable"), [1, 1]],
      ["the engine failed", refusal(500, "internal"), [1, 2]],
      ["applied", applied, [1, 2]],
      ["refused at an event", refusedAt(0, "out_of_view"), [1, 2]],
      ["an outcome unknown", unknownOutcome(), [1, 1, 2]],
      ["too fast", refusal(429, "too_fast", {}, { "Retry-After": "1" }), [1, 1, 2]],
      ["arming", refusal(409, "control_arming"), [1, 1, 2]],
      ["given up", refusal(409, "out_of_order", { expected: 9 }), [1, 9, 10]],
      ["a refusal this build does not know", refusal(409, "elsewhere"), [1, 2]],
    ];
    for (const [what, given, numbers] of cases) {
      sent = [];
      const { outbox } = await holding();
      answer("input", given);
      outbox.push([key("Enter")]);
      await wait(3_000);
      outbox.push([key("Tab")]);
      await wait(3_000);
      expect(seqs(), what).toEqual(numbers);
    }
  });

  // Mutation: free the seq of a batch refused after a try nothing answered or whose outcome was unknown.
  test("a refusal after a try that may have reached the holder keeps the seq, and lets go", async () => {
    const cases: [string, Answer[]][] = [
      ["unreadable", ["offline", refusal(400, "invalid_body", { why: "bounds" })]],
      ["the verb refused", [unknownOutcome(), refusal(403, "forbidden")]],
      ["a node no wait repairs", ["offline", refusal(503, "unavailable")]],
    ];
    for (const [what, given] of cases) {
      sent = [];
      const { outbox } = await holding();
      answer("input", ...given);
      outbox.push([button("down")]);
      await wait(3_000);
      expect(
        batches().map((b) => [b.seq, b.events]),
        what,
      ).toEqual([
        [1, [button("down")]],
        [1, [button("down")]],
        [2, [{ kind: "release" }]],
      ]);
      expect(outbox.state().notice, what).toEqual({ kind: "lost" });
    }
  });
});

describe("answers", () => {
  // Mutation: send the batch the box gave up again, or number the release past `expected`.
  test("`out_of_order` drops the batch and releases at `expected`", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([button("down")]);
    await flush();
    const copied = outbox.copy();
    outbox.push([typed("later")]);
    first.give(refusal(409, "out_of_order", { expected: 5 }));
    await flush();
    expect(batches().slice(1)).toEqual([
      expect.objectContaining({
        seq: 5,
        events: [{ kind: "release" }, { kind: "copy" }, typed("later")],
      }),
    ]);
    // Done before the batch was lost, they say nothing of it.
    expect(outbox.state().notice).toEqual({ kind: "lost" });
    expect(await copied).toEqual({ kind: "copied", text: "the selection", cut: false });

    const gaveUp = deferred();
    answer("input", gaveUp.promise);
    const lost = outbox.copy();
    await flush();
    gaveUp.give(refusal(409, "out_of_order", { expected: 8 }));
    await flush();
    expect(await lost).toEqual({ kind: "lost" });
    expect(batches().at(-1)).toMatchObject({ seq: 8, events: [{ kind: "release" }] });
  });

  // Mutation: drop a batch the box refused as arming, or send it while the store is not held.
  test("arming holds the batch until the store is held", async () => {
    const { store, outbox } = await holding();
    answer("input", refusal(409, "control_arming"));
    outbox.push([key("Enter")]);
    await flush();
    store.viewed(view("taking"), BOOT);
    expect(store.state().phase).toBe("suspended");
    await wait(5_000);
    expect(batches()).toHaveLength(1);
    store.viewed(view("held"), BOOT);
    await flush();
    const [first, again] = of("input");
    expect(again?.raw).toBe(first?.raw);
    expect(again?.at).toBe(5_000);

    answer("input", refusal(409, "control_arming"));
    outbox.push([key("Tab")]);
    await flush();
    await wait(249);
    expect(batches()).toHaveLength(3);
    await wait(1);
    expect(batches()[3]).toEqual(batches()[2]);
  });

  // Mutation: send input again after the box said it plays none.
  test("`control_unavailable` is permanent", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([key("Enter")]);
    await flush();
    const copied = outbox.copy();
    outbox.push([typed("queued")]);
    first.give(refusal(409, "control_unavailable", { why: "box", play: "batch" }));
    await flush();
    expect(outbox.state()).toEqual({ unavailable: true, boot: BOOT, ask: null, notice: null });
    expect(await copied).toEqual({ kind: "lost" });
    expect(outbox.accepting()).toBe(false);
    expect(outbox.push([key("Tab")])).toBe(false);
    outbox.release();
    await wait(60_000);
    expect(batches()).toHaveLength(1);
  });

  // Mutation: send again on the backoff whatever the engine named, or within a
  // second of a 429, a proxy's included: the floor is the store's ([namedWaitMs]).
  test("`Retry-After` is honoured, a `429` waits a second at least, and the backoff runs where nothing answered", async () => {
    /** A proxy's `429`: no engine mark, naming retryAfter where given. */
    const throttled = (retryAfter?: string) =>
      new Response("Too many requests", {
        status: 429,
        headers: retryAfter === undefined ? {} : { "Retry-After": retryAfter },
      });
    const { outbox } = await holding();
    answer(
      "input",
      refusal(503, "unavailable", {}, { "Retry-After": "2" }),
      refusal(429, "too_fast", {}, { "Retry-After": "3" }),
      unknownOutcome(),
      throttled(),
      throttled("0"),
      "offline",
      "offline",
      new Response("Bad gateway", { status: 502 }),
      refusal(400, "unreadable_body"),
      "offline",
    );
    outbox.push([key("Enter")]);
    await wait(25_000);
    const at = of("input").map((r) => r.at);
    const gaps = at.slice(1).map((t, i) => t - at[i]!);
    expect(gaps).toEqual([2_000, 3_000, 1_000, 1_000, 1_000, 250, 500, 1_000, 2_000, 2_000]);
    expect(new Set(of("input").map((r) => r.raw)).size).toBe(1);
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: send again a batch the engine answered 503 naming no wait, or 500.
  test("a `503` naming no wait, and the engine's `500`, are not asked again", async () => {
    const { outbox } = await holding();
    answer("input", refusal(503, "unavailable"));
    outbox.push([key("Enter")]);
    await wait(10_000);
    expect(seqs()).toEqual([1]);
    expect(outbox.state().notice).toMatchObject({
      kind: "unplayed",
      refusal: { status: 503, code: "unavailable" },
    });

    outbox.push([button("down")]);
    await flush();
    answer("input", refusal(500, "internal"));
    outbox.push([button("up")]);
    await wait(10_000);
    // What became of the up is unknown: a release lets go of what it may not have.
    expect(batches().map((b) => [b.seq, b.events])).toEqual([
      [1, [key("Enter")]],
      [1, [button("down")]],
      [2, [button("up")]],
      [3, [{ kind: "release" }]],
    ]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: let a batch wait the transport's default deadline.
  test("a batch unanswered within 4 s is sent again, unchanged", async () => {
    const { outbox } = await holding();
    answer("input", "hang");
    outbox.push([key("Enter")]);
    await wait(3_999);
    expect(of("input")).toHaveLength(1);
    await wait(1 + 250);
    expect(of("input").map((r) => r.at)).toEqual([0, 4_250]);
    expect(of("input")[1]?.raw).toBe(of("input")[0]?.raw);
  });

  // Mutation: end the hold on an input 403, or keep sending while it is checked.
  test("a `403` plays nothing, stops capture and renews at once", async () => {
    const { store, outbox } = await holding();
    const renewal = deferred();
    answer("renew", renewal.promise);
    answer("input", refusal(403, "forbidden"));
    outbox.push([key("Enter")]);
    await flush();
    expect(store.state()).toMatchObject({ phase: "held", checking: true });
    expect(of("renew")).toHaveLength(1);
    expect(outbox.state().notice).toMatchObject({
      kind: "unplayed",
      refusal: { status: 403, code: "forbidden" },
    });
    expect(outbox.accepting()).toBe(false);
    expect(outbox.push([key("Tab")])).toBe(false);
    renewal.give(engineJson({ epoch: EPOCH }, 200));
    await flush();
    expect(store.state()).toMatchObject({ phase: "held", checking: false });
    outbox.push([key("Tab")]);
    await flush();
    expect(batches().map((b) => [b.seq, b.events])).toEqual([
      [1, [key("Enter")]],
      [1, [key("Tab")]],
    ]);

    answer("input", refusal(403, "forbidden"));
    answer("renew", refusal(403, "forbidden"));
    outbox.push([key("Escape")]);
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended", end: "revoked" });
    expect(outbox.accepting()).toBe(false);
  });

  // Mutation: leave the hold standing on an input 401.
  test("a `401` ends signed out, and `control_not_held` with the end it names", async () => {
    const signedOut = await holding();
    answer("input", refusal(401, "invalid_token"));
    signedOut.outbox.push([key("Enter")]);
    await flush();
    expect(signedOut.store.state()).toMatchObject({ phase: "ended", end: "signed_out" });
    expect(signedOut.outbox.accepting()).toBe(false);

    const ended = await holding();
    answer("input", refusal(409, "control_not_held", { ended_by: "idle" }));
    ended.outbox.push([key("Enter")]);
    await flush();
    expect(ended.store.state()).toMatchObject({ phase: "ended", end: "idle" });

    const gone = await holding();
    answer("input", refusal(409, "not_running"));
    gone.outbox.push([key("Enter")]);
    await flush();
    expect(gone.store.state()).toMatchObject({ phase: "ended", end: "job_ended" });
  });

  // Mutation: play the events after a refused one in the next batch.
  test("a refused event and those after it are dropped, never replayed, and said", async () => {
    const { store, outbox } = await holding();
    const out = deferred();
    answer("input", out.promise, refusedAt(2, "sensitive_field"));
    outbox.push([key("Escape")]);
    await flush();
    outbox.push([button("down"), button("up")]);
    outbox.push([typed("secret"), key("Enter")]);
    out.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]?.events).toEqual([
      button("down"),
      button("up"),
      typed("secret"),
      key("Enter"),
    ]);
    const refused = { kind: "refused", reason: "sensitive_field", typed: 0 };
    expect(outbox.state().notice).toEqual(refused);
    outbox.push([move(4)]);
    await wait(100);
    expect(outbox.state().notice).toEqual(refused);
    outbox.push([key("Tab")]);
    await wait(100);
    expect(
      batches()
        .slice(2)
        .map((b) => [b.seq, b.events]),
    ).toEqual([
      [3, [move(4)]],
      [4, [key("Tab")]],
    ]);
    expect(outbox.state().notice).toBeNull();

    answer("input", refusedAt(0, "a_reason_from_a_newer_box"));
    outbox.push([key("Enter")]);
    await flush();
    expect(outbox.state().notice).toEqual({ kind: "refused", reason: null, typed: 0 });

    const renewals = of("renew").length;
    answer("input", refusedAt(0, "not_held"));
    outbox.push([key("Enter")]);
    await flush();
    expect(of("renew").length).toBe(renewals + 1);
    expect(store.state()).toMatchObject({ phase: "held", checking: false });
  });

  // Mutation: drop what followed a copy refused `no_selection`, send the copy
  // again, or put what followed it behind what was done since.
  test("a copy of nothing drops nothing: what followed it goes next, ahead of what was done since", async () => {
    const { outbox } = await holding();
    const cutKey: BrowserInputEvent = {
      kind: "key",
      action: "press",
      code: "KeyX",
      modifiers: ["Control"],
    };
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Enter")]);
    await flush();
    const cut = outbox.copy([cutKey]);
    outbox.push([typed("a")]);
    const refused = deferred();
    answer("input", refused.promise);
    out.give(applied(batches()[0]!));
    await wait(1_000);
    outbox.push([key("Tab")]);
    refused.give(refusedAt(0, "no_selection")(batches()[1]!));
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [key("Enter")],
      [{ kind: "copy" }, cutKey, typed("a")],
      [cutKey, typed("a"), key("Tab")],
    ]);
    expect(seqs()).toEqual([1, 2, 3]);
    expect(await cut).toEqual({ kind: "refused", reason: "no_selection" });
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: clear a notice on any batch applied or asked about, or on one built since it was said.
  test("a notice stands until an act the person did since is applied or asked about", async () => {
    const { outbox } = await holding();
    const tooLong = () => {
      expect(outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1), "paste")])).toBe(false);
      expect(outbox.state().notice).toEqual({ kind: "too_long" });
    };
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Enter")]);
    await flush();
    outbox.push([key("Escape")]);
    tooLong();
    out.give(applied(batches()[0]!));
    await flush();
    // Both went, and neither says anything of the paste they came before.
    expect(batches().map((b) => b.events)).toEqual([[key("Enter")], [key("Escape")]]);
    expect(outbox.state().notice).toEqual({ kind: "too_long" });
    // An act done since clears it, behind a move in its batch, which is none.
    const moved = deferred();
    answer("input", moved.promise);
    outbox.push([key("Home")]);
    await flush();
    tooLong();
    outbox.push([move(4)]);
    outbox.push([key("Tab")]);
    moved.give(applied(batches().at(-1)!));
    await flush();
    expect(batches().at(-1)?.events).toEqual([move(4), key("Tab")]);
    expect(outbox.state().notice).toBeNull();
    await wait(1_000);

    // Nor does an ask about what they typed before it.
    const asked = deferred();
    answer("input", asked.promise);
    outbox.push([typed("x")]);
    await flush();
    tooLong();
    asked.give(asking(0, "p1")(batches().at(-1)!));
    await flush();
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: { what: "page", id: "p1", typed: 0 },
      notice: { kind: "too_long" },
    });
  });

  // A PRESS KEPT FROM THE PAGE AS THE PICTURE MOVED IS SAID until an act done
  // since is applied, as any notice is; nothing is said once input is not
  // taken.
  // Mutation: say it whatever is taken.
  test("a press the picture's move kept from the page is said until an act done since is applied", async () => {
    const { store, outbox } = await holding();
    outbox.moved();
    expect(outbox.state().notice).toEqual({ kind: "moved" });
    outbox.push([key("Enter")]);
    await flush();
    expect(batches().map((b) => b.events)).toEqual([[key("Enter")]]);
    expect(outbox.state().notice).toBeNull();
    store.letGo();
    await flush();
    expect(outbox.accepting()).toBe(false);
    outbox.moved();
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: leave a notice standing past a copy of nothing; or clear it by
  // what followed the copy in its batch, unplayed, or by the copy's act alone.
  test("a copy of nothing clears a notice said before it, as an act applied does", async () => {
    const { outbox } = await holding();
    const tooLong = () => {
      expect(outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1), "paste")])).toBe(false);
      expect(outbox.state().notice).toEqual({ kind: "too_long" });
    };
    tooLong();
    answer("input", refusedAt(0, "no_selection"));
    const copy = outbox.copy();
    await flush();
    expect(await copy).toEqual({ kind: "refused", reason: "no_selection" });
    expect(outbox.state().notice).toBeNull();
    await wait(1_000);

    // A copy done before the notice says nothing of it, nor does the typing
    // after it in its batch until that plays.
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Home")]);
    await flush();
    void outbox.copy();
    tooLong();
    outbox.push([typed("y")]);
    const typing = deferred();
    answer("input", refusedAt(0, "no_selection"), typing.promise);
    out.give(applied(batches().at(-1)!));
    await flush();
    expect(batches().map((b) => b.events)).toEqual([
      [{ kind: "copy" }],
      [key("Home")],
      [{ kind: "copy" }, typed("y")],
      [typed("y")],
    ]);
    expect(outbox.state().notice).toEqual({ kind: "too_long" });
    typing.give(applied(batches().at(-1)!));
    await flush();
    expect(outbox.state().notice).toBeNull();
    await wait(1_000);

    // The word let through ahead of it in its batch, given since, clears it.
    const asked = deferred();
    answer("input", asked.promise);
    outbox.push([typed("z")]);
    await flush();
    void outbox.copy();
    asked.give(asking(0, "p1")(batches().at(-1)!));
    await flush();
    tooLong();
    answer("input", refusedAt(2, "no_selection"));
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().at(-1)?.events).toEqual([word("p1"), typed("z"), { kind: "copy" }]);
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: read a 200 whose body this build cannot read as applied whole, or one refusing past the batch.
  test("a `200` this build cannot read lets go of what it may have pressed, and says so", async () => {
    const { outbox } = await holding();
    const unread = [
      { result: "played" },
      { result: "refused", applied: 1, index: 1, reason: "dialog_open", copied_cut: false },
    ];
    for (const body of unread) {
      answer("input", engineJson(body, 200));
      outbox.push([button("down")]);
      await flush();
      expect(outbox.state().notice, JSON.stringify(body)).toEqual({ kind: "lost" });
      expect(batches().at(-1)).toMatchObject({ events: [{ kind: "release" }] });
      await wait(1_000);
    }
    expect(seqs()).toEqual([1, 2, 3, 4]);
  });
});

describe("what needs the person's word", () => {
  // Mutation: let the person's later input through while their word is asked for, or count it as no act.
  test("input waits for the person's word, and goes after it", async () => {
    const { outbox } = await holding();
    answer("input", asking(1, "f3"));
    outbox.push([key("Tab"), typed("abc")]);
    await flush();
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: { what: "field", id: "f3", typed: 0 },
      notice: null,
    });
    outbox.push([typed("def")]);
    outbox.push([key("Enter")]);
    outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1), "paste")]);
    await wait(5_000);
    expect(batches()).toHaveLength(1);
    expect(outbox.state().notice).toEqual({ kind: "too_long" });
    outbox.confirmAsk(outbox.state().ask!);
    expect(outbox.state().ask).toBeNull();
    await flush();
    expect(batches()[1]).toMatchObject({
      seq: 2,
      events: [word("f3"), typed("abc"), typed("def"), key("Enter")],
    });
    // Their word is an act of theirs, done since the paste was said too long.
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: answer a copy that waits on the word lost at the ask, leave one unanswered as it plays or is
  // dropped, or let one refused itself, or one that played, wait without its answer.
  test("a copy that waits on the person's word is answered once, as it plays or is dropped", async () => {
    const { outbox } = await holding();
    const answers: CopyAnswer[] = [];
    const copying = (after: BrowserInputEvent[] = []) => {
      void outbox.copy(after).then((a) => answers.push(a));
    };
    const cut: BrowserInputEvent = {
      kind: "key",
      action: "press",
      code: "KeyX",
      modifiers: ["Control"],
    };
    const copied = { kind: "copied", text: "the selection", cut: false };
    const behindText = async (id: string) => {
      const out = deferred();
      answer("input", out.promise, asking(0, id));
      outbox.push([key("Enter")]);
      await flush();
      outbox.push([typed("x")]);
      copying([cut]);
      out.give(applied(batches().at(-1)!));
      await flush();
      expect(outbox.state().ask).toEqual({ what: "page", id, typed: 0 });
    };
    // Behind a text asked about, in its batch: no answer until the word, then its own.
    await behindText("p1");
    await wait(1_000);
    expect(answers).toEqual([]);
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().at(-1)?.events).toEqual([word("p1"), typed("x"), { kind: "copy" }, cut]);
    expect(answers).toEqual([copied]);
    // Kept out, it is answered lost, and the cut never plays.
    await wait(1_000);
    await behindText("p2");
    outbox.dismissAsk(outbox.state().ask!);
    await wait(1_000);
    expect(answers).toEqual([copied, { kind: "lost" }]);
    expect(batches().filter((b) => b.events.some((e) => e.kind === "copy"))).toHaveLength(3);
    // A copy refused itself waits too, and goes with its answer after the word.
    answer("input", asking(0, "f5"));
    copying();
    await wait(100);
    expect(outbox.state().ask).toEqual({ what: "field", id: "f5", typed: 0 });
    expect(answers).toHaveLength(2);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(100);
    expect(batches().at(-1)?.events).toEqual([word("f5"), { kind: "copy" }]);
    expect(answers).toEqual([copied, { kind: "lost" }, copied]);
    // One that played is answered then, though its cut's key waits, which goes with the next copy as any key does.
    answer("input", asking(1, "f6"));
    copying([cut]);
    await wait(100);
    expect(outbox.state().ask).toEqual({ what: "field", id: "f6", typed: 0 });
    expect(answers).toEqual([copied, { kind: "lost" }, copied, copied]);
    copying();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(100);
    expect(batches().at(-1)?.events).toEqual([word("f6"), cut, { kind: "copy" }]);
    expect(answers).toHaveLength(5);
  });

  // Mutation: ask about an id of any letter, or say a page is a field.
  test("an id's letter says what is asked about, and one this build cannot tell is dropped and said", async () => {
    const { outbox } = await holding();
    const told: [string, string][] = [
      ["f3", "field"],
      ["p12", "page"],
      ["d2", "prompt"],
    ];
    for (const [id, what] of told) {
      answer("input", asking(0, id));
      outbox.push([typed("x")]);
      await wait(100);
      expect(outbox.state().ask).toEqual({ what, id, typed: 0 });
      outbox.confirmAsk(outbox.state().ask!);
      await wait(100);
      expect(batches().at(-1)?.events).toEqual([word(id), typed("x")]);
    }
    for (const field of ["q1", "P1", "p", "p1x", "", 7, undefined]) {
      answer("input", refusedAt(0, "unknown_field", { field, typed: 1 }));
      outbox.push([typed("yz"), key("Enter")]);
      await wait(100);
      expect(outbox.state(), String(field)).toEqual({
        unavailable: false,
        boot: BOOT,
        ask: null,
        notice: { kind: "refused", reason: "unknown_field", typed: 1 },
      });
      outbox.push([key("Tab")]);
      await wait(100);
      expect(batches().at(-1)?.events).toEqual([key("Tab")]);
    }
  });

  // A NEW ASK CAN BE DRAWN WITHIN A ROUND TRIP OF A YES, in the last one's
  // place, so a word answers the ask it was given to and no other.
  //
  // Mutation: answer whatever is asked when the word comes.
  test("a word answers the ask it was given to alone, never the one asked after it", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f3"), asking(1, "p4"));
    outbox.push([typed("ab")]);
    await flush();
    const first = outbox.state().ask!;
    outbox.confirmAsk(first);
    await flush();
    const second = outbox.state().ask!;
    expect(second).toEqual({ what: "page", id: "p4", typed: 0 });
    outbox.confirmAsk(first);
    outbox.dismissAsk(first);
    await wait(1_000);
    expect(outbox.state()).toEqual({ unavailable: false, boot: BOOT, ask: second, notice: null });
    expect(batches()).toHaveLength(2);
  });

  // Mutation: send the text whole, cut it by its UTF-16 units, or let what was done since go first.
  test("after the word only what was not typed goes, with what followed it, ahead of what was done since", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", out.promise, asking(1, "p7", 3));
    outbox.push([key("Escape")]);
    await flush();
    outbox.push([key("Tab")]);
    outbox.push([typed("\u{1F600}\u{1F600}go", "ime")]);
    outbox.push([key("Enter")]);
    out.give(applied(batches()[0]!));
    await flush();
    expect(outbox.state().ask).toEqual({ what: "page", id: "p7", typed: 3 });
    outbox.push([typed("since", "ime")]);
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches()[2]?.events).toEqual([
      word("p7"),
      typed("o", "ime"),
      key("Enter"),
      typed("since", "ime"),
    ]);

    // The box keeps the word past its batch, so a full batch's rest goes in the next.
    const full = Array.from({ length: BROWSER_BATCH_MAX_EVENTS }, () => key("Tab"));
    answer("input", asking(0, "f6"));
    outbox.push(full);
    await flush();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(200);
    expect(
      batches()
        .slice(4)
        .map((b) => b.events),
    ).toEqual([[word("f6")], full]);
  });

  // Mutation: count only what the last batch typed, or cut the rest from the text as it was first sent.
  test("the rest of a text may be refused in turn, its count over every batch", async () => {
    const { outbox } = await holding();
    answer(
      "input",
      asking(0, "p1", 2),
      asking(1, "p2", 3),
      refusedAt(1, "keys_only", { typed: 2 }),
    );
    outbox.push([typed("hello w\u00f6rld"), key("Enter")]);
    await flush();
    expect(outbox.state().ask).toEqual({ what: "page", id: "p1", typed: 2 });
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(outbox.state().ask).toEqual({ what: "page", id: "p2", typed: 5 });
    outbox.confirmAsk(outbox.state().ask!);
    await wait(5_000);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "refused", reason: "keys_only", typed: 7 },
    });
    expect(batches().map((b) => b.events)).toEqual([
      [typed("hello w\u00f6rld"), key("Enter")],
      [word("p1"), typed("llo w\u00f6rld"), key("Enter")],
      [word("p2"), typed(" w\u00f6rld"), key("Enter")],
    ]);
  });

  // Mutation: send the rest of a text refused part way again unasked, or say nothing of what went.
  test("a text refused part way that no word lets in is dropped, and said with what went", async () => {
    const { outbox } = await holding();
    const reasons = ["keys_only", "sensitive_field", "picker_hidden", "page_unresponsive"];
    for (const reason of reasons) {
      answer("input", refusedAt(0, reason, { typed: 4 }));
      outbox.push([typed("hello"), key("Enter")]);
      await wait(1_000);
      expect(outbox.state()).toEqual({
        unavailable: false,
        boot: BOOT,
        ask: null,
        notice: { kind: "refused", reason, typed: 4 },
      });
    }
    // The word itself refused, what waited on it is dropped with it.
    answer("input", asking(0, "p1", 1), refusedAt(0, "page_crashed"));
    outbox.push([typed("hello")]);
    await flush();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(outbox.state().notice).toEqual({ kind: "refused", reason: "page_crashed", typed: 1 });
    expect(batches()).toHaveLength(reasons.length + 2);
    // The rest of the text typed whole, a key after it in its group refused: none of that key's.
    answer("input", asking(0, "p2", 2), refusedAt(2, "page_unresponsive"));
    outbox.push([typed("hello"), key("Enter")]);
    await flush();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(batches().at(-1)?.events).toEqual([word("p2"), typed("llo"), key("Enter")]);
    expect(outbox.state().notice).toEqual({
      kind: "refused",
      reason: "page_unresponsive",
      typed: 0,
    });
  });

  // Mutation: cut a text at a count past its length, or read one of a key.
  test("a count this build cannot read sends nothing again, and is said lost", async () => {
    const { outbox } = await holding();
    const unread: [BrowserInputEvent, unknown][] = [
      [typed("h\u00e9llo"), 6],
      [typed("h\u00e9llo"), -1],
      [typed("h\u00e9llo"), 1.5],
      [typed("h\u00e9llo"), "2"],
      [typed("h\u00e9llo"), null],
      [typed("\u{1F600}\u{1F600}"), 3],
      [key("Enter"), 1],
    ];
    for (const [event, count] of unread) {
      answer("input", refusedAt(0, "unknown_field", { field: "p1", typed: count }));
      outbox.push([event]);
      await wait(1_000);
      expect(outbox.state(), JSON.stringify(count)).toEqual({
        unavailable: false,
        boot: BOOT,
        ask: null,
        notice: { kind: "lost" },
      });
    }
    expect(batches()).toHaveLength(unread.length);
    // The whole of it typed, none of it goes again, and no text goes empty.
    answer("input", asking(0, "p1", 5));
    outbox.push([typed("h\u00e9llo"), key("Enter")]);
    await wait(100);
    expect(outbox.state().ask).toEqual({ what: "page", id: "p1", typed: 5 });
    outbox.confirmAsk(outbox.state().ask!);
    await wait(100);
    expect(batches().at(-1)?.events).toEqual([word("p1"), key("Enter")]);
  });

  // Mutation: keep out in silence, let any of what was held go on, or what is done since not be asked about.
  test("kept out, all that was held is dropped and said, and what is done since is asked about afresh", async () => {
    const { outbox } = await holding();
    const answers: CopyAnswer[] = [];
    const out = deferred();
    answer("input", out.promise);
    outbox.push([typed("he")]);
    await flush();
    // Typed before the ask came; then, while it is open, a click on a field, its words and a copy.
    outbox.push([typed("llo")]);
    outbox.push([key("Enter")]);
    out.give(asking(0, "p1", 1)(batches()[0]!));
    await flush();
    expect(outbox.state().ask).toEqual({ what: "page", id: "p1", typed: 1 });
    outbox.push([button("down")]);
    outbox.push([button("up")]);
    outbox.push([typed("cats")]);
    void outbox.copy().then((a) => answers.push(a));
    outbox.dismissAsk(outbox.state().ask!);
    const keptOut = {
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "kept_out", typed: 1 },
    };
    expect(outbox.state()).toEqual(keptOut);
    await wait(1_000);
    // None of it went: an Enter after a word kept out would press whatever has the focus.
    expect(batches().map((b) => b.events)).toEqual([[typed("he")]]);
    expect(outbox.state()).toEqual(keptOut);
    expect(answers).toEqual([{ kind: "lost" }]);

    // What they do since goes alone, and is asked about again.
    answer("input", asking(0, "p1"));
    outbox.push([typed("x")]);
    await flush();
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: { what: "page", id: "p1", typed: 0 },
      notice: null,
    });
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().map((b) => b.events)).toEqual([
      [typed("he")],
      [typed("x")],
      [word("p1"), typed("x")],
    ]);
  });

  // Mutation: give a word again, unasked, where its batch was lost.
  test("a word whose batch was lost is asked for again, never given unasked", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "p1"));
    outbox.push([typed("x")]);
    await flush();
    answer("input", engineJson({ result: "played" }, 200), asking(0, "p1"));
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "lost" },
    });
    outbox.push([typed("y")]);
    await wait(1_000);
    expect(outbox.state().ask).toEqual({ what: "page", id: "p1", typed: 0 });
    expect(batches().map((b) => b.events)).toEqual([
      [typed("x")],
      [word("p1"), typed("x")],
      [typed("y")],
    ]);
  });

  // Mutation: let go at the ask of what waits on the person's word, or count only what is queued as their hands leave.
  test("what waits on the person's word is let go of once it has played, or is dropped", async () => {
    const { outbox } = await holding();
    const release = { kind: "release" };
    outbox.push([button("down")]);
    await flush();
    answer("input", asking(0, "p1"));
    outbox.push([typed("x"), button("up"), button("down"), button("up")]);
    await flush();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    answer("input", asking(0, "p2"));
    outbox.push([typed("y"), button("down")]);
    await flush();
    // Their hands leave the picture to answer.
    outbox.release();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    outbox.push([button("down")]);
    await flush();
    answer("input", asking(0, "p3"));
    outbox.push([typed("z"), button("up")]);
    await flush();
    outbox.dismissAsk(outbox.state().ask!);
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [button("down")],
      [typed("x"), button("up"), button("down"), button("up")],
      [word("p1"), typed("x"), button("up"), button("down"), button("up")],
      [typed("y"), button("down")],
      [word("p2"), typed("y"), button("down"), release],
      [button("down")],
      [typed("z"), button("up")],
      [release],
    ]);
  });
});

describe("a page's dialog while a word is asked", () => {
  /** The person's answer to a page's dialog, a prompt's with its text. */
  const answered = (id: string, text?: string): BrowserInputEvent =>
    text === undefined
      ? { kind: "dialog", dialog: id, action: "dismiss" }
      : { kind: "dialog", dialog: id, action: "accept", text };
  const release: BrowserInputEvent = { kind: "release" };
  const busy = () => refusal(503, "unavailable", {}, { "Retry-After": "2" });

  // AN ANSWER TO A PAGE'S DIALOG WAITS ON NO WORD: the box plays nothing of
  // the person's on a page while a dialog is open there, so what waits on the
  // word could not play until the dialog is answered. Its answer goes ahead of
  // what waits, and of what was done meanwhile; a prompt's text with its own
  // word; and nothing else goes with it.
  //
  // Mutation: hold a dialog's answer behind the word, or let anything else of
  // the person's go with it.
  test("a dialog's answer goes ahead of what waits on the word", async () => {
    const { outbox } = await holding();
    answer("input", asking(1, "f3"));
    outbox.push([key("Tab"), typed("abc")]);
    await flush();
    outbox.push([typed("def")]);
    outbox.push([answered("d1")]);
    outbox.push([key("Enter")]);
    outbox.push([word("d2"), answered("d2", "notes")]);
    await wait(1_000);
    expect(batches().flatMap((b) => b.events)).toEqual([
      key("Tab"),
      typed("abc"),
      answered("d1"),
      word("d2"),
      answered("d2", "notes"),
    ]);
    expect(outbox.state().ask).toEqual({ what: "field", id: "f3", typed: 0 });
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().at(-1)?.events).toEqual([
      word("f3"),
      typed("abc"),
      typed("def"),
      key("Enter"),
    ]);
  });

  // ONE FOLLOWING THE EVENT REFUSED FOR THE WORD goes ahead of it too, and one
  // still queued as the word comes stays ahead of what waited: behind them it
  // would be refused with them while the dialog is open.
  //
  // Mutation: keep a dialog's answer that followed the refused event with what
  // waits, or put what waited ahead of one queued as the word comes.
  test("a dialog's answer behind the refused event, or queued as the word comes, goes first", async () => {
    const { outbox } = await holding();
    const first = deferred();
    const third = deferred();
    answer("input", first.promise, asking(0, "f3"), third.promise);
    outbox.push([key("Escape")]);
    await flush();
    outbox.push([typed("abc")]);
    outbox.push([answered("d1")]);
    outbox.push([typed("def")]);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]?.events).toEqual([typed("abc"), answered("d1"), typed("def")]);
    expect(outbox.state().ask).toMatchObject({ id: "f3" });
    await flush();
    expect(batches()[2]?.events).toEqual([answered("d1")]);

    outbox.push([answered("d2")]);
    outbox.confirmAsk(outbox.state().ask!);
    third.give(applied(batches()[2]!));
    await wait(100);
    expect(
      batches()
        .slice(3)
        .map((b) => b.events),
    ).toEqual([[answered("d2")], [word("f3"), typed("abc"), typed("def")]]);
  });

  // AT THE ASK, WHAT WAITS ON THE WORD CLEARS A NOTICE as an act applied
  // does, and an answer that goes ahead of the word only as it plays: until
  // then it is no act applied or asked about.
  //
  // Mutation: clear a notice at the ask by an answer gone ahead of the word,
  // or not by what waits on the word.
  test("at the ask, what waits on the word clears a notice, and an answer ahead only as it plays", async () => {
    const { outbox } = await holding();
    const tooLong = () =>
      expect(outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1), "paste")])).toBe(false);
    const first = deferred();
    const third = deferred();
    answer("input", first.promise, asking(0, "f3"), third.promise);
    outbox.push([key("Escape")]);
    await flush();
    outbox.push([typed("abc")]);
    tooLong();
    outbox.push([answered("d1")]);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches().map((b) => b.events)).toEqual([
      [key("Escape")],
      [typed("abc"), answered("d1")],
      [answered("d1")],
    ]);
    expect(outbox.state()).toMatchObject({ ask: { id: "f3" }, notice: { kind: "too_long" } });
    third.give(applied(batches()[2]!));
    await flush();
    expect(outbox.state()).toMatchObject({ ask: { id: "f3" }, notice: null });
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);

    const out = deferred();
    answer("input", out.promise, asking(0, "f4"));
    outbox.push([key("Home")]);
    await flush();
    outbox.push([typed("ghi")]);
    tooLong();
    outbox.push([key("Tab")]);
    out.give(applied(batches().at(-1)!));
    await flush();
    expect(batches().at(-1)?.events).toEqual([typed("ghi"), key("Tab")]);
    expect(outbox.state()).toMatchObject({ ask: { id: "f4" }, notice: null });
  });

  // ONE ASK AT A TIME: an answer refused for a word while another is asked is
  // dropped and said, and what waits on the first waits still.
  //
  // Mutation: ask again in the first ask's place, and what waited on it is lost.
  test("an answer refused for a word while another is asked is dropped and said", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f3"), asking(1, "d4"));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([word("d2"), answered("d2", "notes")]);
    await wait(1_000);
    expect(outbox.state().ask).toEqual({ what: "field", id: "f3", typed: 0 });
    expect(outbox.state().notice).toMatchObject({ kind: "refused", reason: "unknown_field" });
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().at(-1)?.events).toEqual([word("f3"), typed("abc")]);
  });

  // WHAT WAITS ON THE WORD IS JUDGED STALE ONLY ONCE IT COMES, though a
  // dialog's answer goes meanwhile.
  //
  // Mutation: drop what waits as stale as a dialog's answer goes.
  test("what waits on the word is not dropped as a dialog's answer goes a lease later", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f3"));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([key("Enter")]);
    await wait(40_000);
    outbox.push([answered("d1")]);
    await flush();
    expect(batches().at(-1)?.events).toEqual([answered("d1")]);
    expect(outbox.state().notice).toBeNull();
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    expect(batches().at(-1)?.events).toEqual([word("f3"), typed("abc"), key("Enter")]);
  });

  // KEPT OUT, WHAT WAITED IS DROPPED with all done since, but an answer queued
  // ahead of the word never waited on it, and goes.
  //
  // Mutation: drop an answer queued ahead with what was kept out.
  test("an answer queued ahead of a word kept out still goes", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", asking(0, "f3"), out.promise);
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    outbox.push([answered("d2")]);
    outbox.push([typed("def")]);
    outbox.dismissAsk(outbox.state().ask!);
    out.give(applied(batches().at(-1)!));
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [typed("abc")],
      [answered("d1")],
      [answered("d2")],
    ]);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "kept_out", typed: 0 },
    });
  });

  // AN ANSWER GIVEN UP TAKES NOTHING THAT WAITS ON THE WORD, which rests on no
  // answer: unplayed, the dialog stays open, and the box plays none of it. The
  // answers queued behind it go with it, as all done after any act given up.
  //
  // Mutation: drop what waits on the word with an answer given up ahead of it,
  // or keep the answers behind it.
  test("an answer given up while a word is asked takes the answers behind it, not what waits", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f3"), ...Array.from({ length: 15 }, busy));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    outbox.push([answered("d2")]);
    outbox.push([key("Enter")]);
    await wait(30_000);
    expect(outbox.state()).toMatchObject({ ask: { id: "f3" }, notice: { kind: "lost" } });
    outbox.confirmAsk(outbox.state().ask!);
    await flush();
    const events = batches().map((b) => b.events);
    expect(events.slice(1, -1)).toEqual(Array.from({ length: 15 }, () => [answered("d1")]));
    expect(events.at(-1)).toEqual([word("f3"), typed("abc"), key("Enter")]);
  });

  // A RELEASE IN PLACE OF WHAT WAS DROPPED WAITS ON NO WORD EITHER: put first
  // as the box gives up an answer's batch, it goes at once, alone or with the
  // answers queued behind it, whether the word is then given or kept out.
  //
  // Mutation: hold that release, and the answers behind it, behind the word.
  test("a release put first while a word is asked goes at once, the answers behind it with it", async () => {
    const { outbox } = await holding();
    const gaveUp = async (id: string, expected: number, behind: BrowserInputEvent[][]) => {
      const out = deferred();
      answer("input", asking(0, id), out.promise);
      outbox.push([typed("abc")]);
      await flush();
      outbox.push([answered("d1")]);
      await flush();
      for (const events of behind) outbox.push(events);
      out.give(refusal(409, "out_of_order", { expected }));
      await wait(100);
      expect(batches().at(-1)).toMatchObject({
        seq: expected,
        events: [release, ...behind.flat()],
      });
    };
    await gaveUp("f3", 5, [[answered("d2")]]);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(100);
    expect(batches().at(-1)?.events).toEqual([word("f3"), typed("abc")]);
    await gaveUp("f4", 9, []);
    outbox.dismissAsk(outbox.state().ask!);
    await wait(1_000);
    expect(batches().at(-1)?.events).toEqual([release]);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "kept_out", typed: 0 },
    });
  });

  // AS THE PERSON'S HANDS LEAVE, what goes ahead of a word plays before what
  // waits on it, so a release put first lets go of none of what waits.
  //
  // Mutation: count what waits on the word as played before what goes ahead of it.
  test("as the hands leave, what waits on the word is let go of after a release put first", async () => {
    const { outbox } = await holding();
    answer(
      "input",
      asking(0, "f3"),
      applied,
      applied,
      refusal(409, "out_of_order", { expected: 5 }),
    );
    outbox.push([typed("x"), shifted]);
    await flush();
    for (const id of ["d0", "d1", "d2"]) {
      outbox.push([answered(id)]);
      await flush();
    }
    // The bucket spent, the release put first waits for a token as they leave.
    expect(batches()).toHaveLength(4);
    outbox.release();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(
      batches()
        .slice(4)
        .map((b) => b.events),
    ).toEqual([[release], [word("f3"), typed("x"), shifted, release]]);
  });

  // ONE PUT FIRST ONCE THE WORD IS GIVEN goes with the answers still ahead of
  // it, never with the word, which would be dropped with them.
  //
  // Mutation: queue it with what follows the answers ahead, which then join the word's batch.
  test("a release put first once the word is given goes with the answers ahead, not the word", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", asking(0, "f3"), out.promise, refusedAt(1, "no_dialog"));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    await flush();
    outbox.push([answered("d2")]);
    outbox.confirmAsk(outbox.state().ask!);
    out.give(refusal(409, "out_of_order", { expected: 5 }));
    await wait(1_000);
    expect(batches().slice(2)).toEqual([
      expect.objectContaining({ seq: 5, events: [release, answered("d2")] }),
      expect.objectContaining({ seq: 6, events: [word("f3"), typed("abc")] }),
    ]);
    expect(outbox.state().notice).toEqual({ kind: "refused", reason: "no_dialog", typed: 0 });
  });

  // WHAT GOES AHEAD OF A WORD GOES IN BATCHES OF ITS OWN, before the word once
  // given: the box plays nothing after an event it refuses, so the word and
  // what waited, behind an answer in its batch, would be dropped with it.
  //
  // Mutation: let the word and what waited join an answer's batch.
  test("an answer still queued as the word comes goes alone, its refusal taking nothing that waited", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", asking(0, "f3"), out.promise, refusedAt(0, "no_dialog"));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    await flush();
    outbox.push([answered("d2")]);
    outbox.confirmAsk(outbox.state().ask!);
    out.give(applied(batches().at(-1)!));
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [typed("abc")],
      [answered("d1")],
      [answered("d2")],
      [word("f3"), typed("abc")],
    ]);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "refused", reason: "no_dialog", typed: 0 },
    });
  });

  // ONCE THE WORD IS GIVEN TOO, an answer ahead given up takes the answers
  // behind it, and never the word or what waited, which rest on none.
  //
  // Mutation: drop the word and what waited with an answer given up ahead of them.
  test("an answer given up after the word takes the answers behind it, not the word", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f3"), ...Array.from({ length: 15 }, busy));
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    await flush();
    outbox.push([answered("d2")]);
    await wait(10_000);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(25_000);
    const events = batches().map((b) => b.events);
    expect(events.slice(1, -1)).toEqual(Array.from({ length: 15 }, () => [answered("d1")]));
    expect(events.at(-1)).toEqual([word("f3"), typed("abc")]);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "lost" },
    });
  });

  // AND ONE GONE STALE ONCE THE WORD IS GIVEN, behind a release put first,
  // which no lease gives up, takes the answers behind it, not the word.
  //
  // Mutation: drop the word and what waited with an answer gone stale ahead of them.
  test("an answer gone stale after the word takes the answers behind it, not the word", async () => {
    const { outbox } = await holding();
    answer(
      "input",
      asking(0, "f3"),
      refusal(409, "out_of_order", { expected: 3 }),
      ...Array.from({ length: 16 }, busy),
    );
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([answered("d1")]);
    await wait(100);
    expect(batches().at(-1)?.events).toEqual([release]);
    outbox.push([answered("d2")]);
    outbox.push([answered("d3")]);
    await wait(10_000);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(25_000);
    const events = batches().map((b) => b.events);
    expect(events.slice(2, -1)).toEqual(Array.from({ length: 17 }, () => [release]));
    expect(events.at(-1)).toEqual([word("f3"), typed("abc")]);
    expect(outbox.state()).toEqual({
      unavailable: false,
      boot: BOOT,
      ask: null,
      notice: { kind: "lost" },
    });
  });
});

describe("a hold's end", () => {
  // Mutation: let an ask, or a copy waiting on the person's word, outlive its hold.
  test("an ask ends with its hold, a copy that waited on it answered lost", async () => {
    const { store, outbox } = await holding();
    const answers: CopyAnswer[] = [];
    const out = deferred();
    answer("input", out.promise, asking(0, "p1"));
    outbox.push([key("Enter")]);
    await flush();
    outbox.push([typed("x")]);
    void outbox.copy().then((a) => answers.push(a));
    out.give(applied(batches()[0]!));
    await flush();
    expect(outbox.state().ask).toEqual({ what: "page", id: "p1", typed: 0 });
    store.letGo();
    await flush();
    expect(outbox.state()).toEqual({ unavailable: false, boot: BOOT, ask: null, notice: null });
    expect(answers).toEqual([{ kind: "lost" }]);
  });
});

describe("a new boot", () => {
  // Mutation: keep the queue across a boot, or send while the view names a boot the box refused.
  test("a new boot, by view or by `boot_changed`, drops the old boot's queue and asks, and sends nothing until its view", async () => {
    const viewed = await holding();
    const out = deferred();
    answer("input", out.promise);
    viewed.outbox.push([button("down")]);
    await flush();
    viewed.outbox.push([button("up")]);
    viewed.outbox.push([typed("hi")]);
    viewed.store.viewed(view("held"), REBOOT);
    expect(viewed.outbox.state().notice).toEqual({ kind: "restarted" });
    out.give(applied(batches()[0]!));
    await wait(5_000);
    expect(batches()).toHaveLength(1);
    expect(viewed.outbox.push([move(1)])).toBe(false);
    viewed.outbox.release();
    expect(viewed.outbox.push([move(1, { boot: REBOOT, seq: 1 })])).toBe(true);
    await flush();
    expect(batches()[1]).toMatchObject({
      seq: 2,
      boot: REBOOT,
      events: [move(1, { boot: REBOOT, seq: 1 })],
    });

    sent = [];
    const refused = await holding();
    answer("input", asking(0, "f1"));
    refused.outbox.push([typed("into a field")]);
    await flush();
    expect(refused.outbox.state().ask).toEqual({ what: "field", id: "f1", typed: 0 });
    refused.outbox.dismissAsk(refused.outbox.state().ask!);
    answer("input", refusedAt(0, "boot_changed"));
    refused.outbox.push([key("Enter")]);
    await flush();
    expect(refused.outbox.state()).toEqual({
      unavailable: false,
      boot: "",
      ask: null,
      notice: { kind: "restarted" },
    });
    expect(refused.outbox.accepting()).toBe(false);
    expect(refused.outbox.push([key("Tab")])).toBe(false);
    refused.store.viewed(view("held"), BOOT);
    await wait(5_000);
    expect(batches()).toHaveLength(2);
    expect(refused.outbox.state().boot).toBe("");
    refused.store.viewed(view("held"), REBOOT);
    expect(refused.outbox.state().boot).toBe(REBOOT);
    expect(refused.outbox.push([key("Tab")])).toBe(true);
    await flush();
    expect(batches()[2]).toMatchObject({ seq: 3, boot: REBOOT, events: [key("Tab")] });

    // A text cut part way goes with its boot, the rest of it never sent.
    sent = [];
    const asked = await holding();
    answer("input", asking(0, "p2", 4));
    asked.outbox.push([typed("cut part way")]);
    await flush();
    const was = asked.outbox.state().ask!;
    expect(was).toEqual({ what: "page", id: "p2", typed: 4 });
    asked.store.viewed(view("held"), REBOOT);
    expect(asked.outbox.state()).toEqual({
      unavailable: false,
      boot: REBOOT,
      ask: null,
      notice: { kind: "restarted" },
    });
    asked.outbox.confirmAsk(was);
    await wait(1_000);
    expect(batches()).toHaveLength(1);
  });

  // Mutation: read an answer to a batch of a boot the browser left as one of the boot in view.
  test("an answer to a batch of a boot the browser left asks nothing and says nothing more", async () => {
    const answers: ((b: Body) => Response)[] = [
      applied,
      asking(2, "p1", 3),
      refusedAt(2, "keys_only", { typed: 3 }),
      refusedAt(0, "out_of_view"),
      () => refusal(409, "out_of_order", { expected: 5 }),
    ];
    for (const given of answers) {
      const { store, outbox } = await holding();
      const out = deferred();
      answer("input", out.promise);
      outbox.push([button("down"), button("up"), typed("into a field")]);
      await flush();
      const tries = of("input").length;
      store.viewed(view("held"), REBOOT);
      out.give(given(batches().at(-1)!));
      await wait(1_000);
      expect(outbox.state()).toEqual({
        unavailable: false,
        boot: REBOOT,
        ask: null,
        notice: { kind: "restarted" },
      });
      // Nothing is let go of: the box forgot the old boot's presses with its browser.
      expect(of("input")).toHaveLength(tries);
    }
  });

  // Mutation: keep what the old boot's box held pressed across a restart.
  test("what the box held pressed is forgotten with its boot", async () => {
    const { store, outbox } = await holding();
    outbox.push([button("down")]);
    await flush();
    store.viewed(view("held"), REBOOT);
    outbox.release();
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([[button("down")]]);
  });

  // Mutation: make good a dropped batch of a boot the browser left.
  test("a batch of a boot the browser left, dropped, lets go of nothing", async () => {
    const { store, outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([button("down")]);
    await flush();
    store.viewed(view("held"), REBOOT);
    out.give(engineJson({ result: "played" }, 200));
    await wait(1_000);
    expect(batches()).toHaveLength(1);
  });
});

describe("a boot left", () => {
  // Mutation: take a view naming a boot the browser left for a new boot.
  test("a view naming a boot the browser left is not a new boot", async () => {
    const { store, outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    store.viewed(view("held"), REBOOT);
    expect(outbox.state().notice).toEqual({ kind: "restarted" });
    outbox.push([move(1, { boot: REBOOT, seq: 1 })]);
    await flush();
    outbox.push([typed("queued")]);
    store.viewed(view("held"), BOOT);
    expect(outbox.state().notice).toEqual({ kind: "restarted" });
    expect(outbox.state().boot).toBe(REBOOT);
    expect(outbox.push([move(2)])).toBe(false);
    expect(outbox.push([key("Tab")])).toBe(true);
    out.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({
      seq: 2,
      boot: REBOOT,
      events: [typed("queued"), key("Tab")],
    });
  });
});

describe("building a batch", () => {
  // Mutation: build a batch past the event bound or the byte bound.
  test("batches stay within 64 events and 16 KiB of UTF-8", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Enter")]);
    await flush();
    for (let i = 0; i < 100; i++) outbox.push([key(i % 2 ? "ArrowLeft" : "ArrowRight")]);
    const wide = "\u{1F600}".repeat(BROWSER_TEXT_MAX_CHARS);
    outbox.push([typed(wide)]);
    outbox.push([typed(wide)]);
    outbox.push([typed(wide)]);
    out.give(applied(batches()[0]!));
    await wait(1_000);
    expect(batches().map((b) => b.events.length)).toEqual([1, BROWSER_BATCH_MAX_EVENTS, 37, 2]);
    for (const r of of("input")) expect(bytesOf(r)).toBeLessThanOrEqual(BROWSER_BATCH_MAX_BYTES);
    // The third batch is as full as the bound lets it be: the next text would pass it.
    const third = of("input")[2]!;
    const next = JSON.stringify(typed(wide));
    expect(bytesOf(third) + 1 + new TextEncoder().encode(next).length).toBeGreaterThan(
      BROWSER_BATCH_MAX_BYTES,
    );

    expect(outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1))])).toBe(false);
    expect(outbox.state().notice).toEqual({ kind: "too_long" });
    expect(
      outbox.push(Array.from({ length: BROWSER_BATCH_MAX_EVENTS + 1 }, () => key("Tab"))),
    ).toBe(false);
  });

  // Mutation: coalesce into the batch in flight, or past the wheel's or the text's bound.
  test("coalescing never crosses a batch in flight", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([move(1)]);
    await flush();
    outbox.push([move(2)]);
    outbox.push([move(3)]);
    outbox.push([wheel(6_000)]);
    outbox.push([wheel(4_000)]);
    outbox.push([wheel(1)]);
    outbox.push([wheel(5, 9)]);
    outbox.push([typed("ab")]);
    outbox.push([typed("cd")]);
    outbox.push([typed("ef", "paste")]);
    const long = "y".repeat(BROWSER_TEXT_MAX_CHARS - 1);
    outbox.push([typed(long, "ime")]);
    outbox.push([typed("zz", "ime")]);
    out.give(applied(batches()[0]!));
    await flush();
    expect(batches()[0]?.events).toEqual([move(1)]);
    expect(batches()[1]?.events).toEqual([
      move(3),
      wheel(BROWSER_WHEEL_MAX),
      wheel(1),
      wheel(5, 9),
      typed("abcd"),
      typed("ef", "paste"),
      typed(`${long}z`, "ime"),
      typed("z", "ime"),
    ]);
  });

  // Mutation: run a text naming Shift into another, or another into it, and the engine refuses its
  // batch whole.
  test("a space typed under Shift runs into no other text, nor another into it", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([move(1)]);
    await flush();
    for (const e of [typed("a"), shiftSpace, shiftSpace, typed(" "), typed("b")]) outbox.push([e]);
    out.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]?.events).toEqual([typed("a"), shiftSpace, shiftSpace, typed(" b")]);
  });

  // Mutation: give a text or a wheel run into a queued one the older act.
  test("what runs into a queued text or wheel is an act done since a notice said before it", async () => {
    const { outbox } = await holding();
    const pairs: [BrowserInputEvent, BrowserInputEvent][] = [
      [typed("a"), typed("b")],
      [wheel(1), wheel(2)],
    ];
    for (const [first, then] of pairs) {
      const out = deferred();
      answer("input", out.promise);
      outbox.push([key("Enter")]);
      await flush();
      outbox.push([first]);
      expect(outbox.push([typed("x".repeat(BROWSER_TEXT_MAX_CHARS + 1), "paste")])).toBe(false);
      outbox.push([then]);
      out.give(applied(batches().at(-1)!));
      await flush();
      expect(batches().at(-1)?.events).toHaveLength(1);
      expect(outbox.state().notice, first.kind).toBeNull();
      await wait(1_000);
    }
  });

  // Mutation: lose the count of a text cut part way as more of it is typed, or what is typed on.
  test("what is typed on runs into the rest of a text cut part way, its count kept", async () => {
    const { outbox } = await holding();
    answer("input", applied, applied, applied, asking(0, "p1", 2), asking(1, "p2", 3));
    for (const name of ["Tab", "Escape", "Home"] as const) {
      outbox.push([key(name)]);
      await flush();
    }
    outbox.push([typed("hello")]);
    await flush();
    // The bucket is spent, so the word waits for a token.
    outbox.confirmAsk(outbox.state().ask!);
    outbox.push([typed("!")]);
    await wait(50);
    expect(batches().at(-1)?.events).toEqual([word("p1"), typed("llo!")]);
    expect(outbox.state().ask).toEqual({ what: "page", id: "p2", typed: 5 });
  });

  // Mutation: let two copies share a batch, whose one `copied` answers only one.
  test("a copy answers its text or its refusal, one copy a batch", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Enter")]);
    await flush();
    const first = outbox.copy();
    const cut = outbox.copy([
      { kind: "key", action: "press", code: "KeyX", modifiers: ["Control"] },
    ]);
    answer("input", applied, refusedAt(0, "no_selection"));
    out.give(applied(batches()[0]!));
    await wait(1_000);
    expect(batches().map((b) => b.events.map((e) => e.kind))).toEqual([
      ["key"],
      ["copy"],
      ["copy", "key"],
      ["key"],
    ]);
    expect(await first).toEqual({ kind: "copied", text: "the selection", cut: false });
    expect(await cut).toEqual({ kind: "refused", reason: "no_selection" });
  });
});

describe("what the store is told", () => {
  // Mutation: anchor the idle clock on a 503 that names no outcome, or on a batch answered again.
  test("the idle anchors reported are exactly the queued seqs", async () => {
    const { store, outbox } = await holding();
    const queuedSpy = vi.spyOn(store, "queued");
    const steps: [Answer[], number][] = [
      [[applied], 1],
      [[unknownOutcome(), applied], 1],
      [[refusal(503, "unavailable", {}, { "Retry-After": "1" }), applied], 1],
      [
        [refusal(503, "unavailable", {}, { "Retry-After": "1" }), refusal(413, "body_too_large")],
        0,
      ],
      [[refusal(409, "control_arming"), applied], 1],
      [[refusal(400, "invalid_body", { why: "bounds" })], 0],
      [[refusal(403, "forbidden")], 0],
      [[refusal(409, "out_of_order", { expected: 9 }), applied], 2],
      [["offline", refusedAt(0, "dialog_open")], 1],
    ];
    for (const [given, anchors] of steps) {
      queuedSpy.mockClear();
      answer("input", ...given);
      outbox.push([key("Enter")]);
      await wait(5_000);
      expect(queuedSpy, JSON.stringify(given.map(String))).toHaveBeenCalledTimes(anchors);
    }
    expect(seqs()).toEqual([1, 2, 2, 3, 3, 4, 4, 4, 4, 5, 5, 5, 9, 10, 10]);
  });

  // Mutation: send a release with nothing pressed, or leave a dropped release unmade.
  test("a release goes only where something may be pressed, and makes good one dropped", async () => {
    const { outbox } = await holding();
    outbox.release();
    await flush();
    expect(batches()).toEqual([]);
    outbox.push([button("down")]);
    await flush();
    answer("input", refusedAt(0, "out_of_view"));
    outbox.push([button("up")]);
    await flush();
    expect(batches().map((b) => b.events)).toEqual([
      [button("down")],
      [button("up")],
      [{ kind: "release" }],
    ]);
    outbox.release();
    await flush();
    expect(batches()).toHaveLength(3);
    outbox.push([button("down")]);
    outbox.release();
    await wait(100);
    expect(
      batches()
        .slice(3)
        .map((b) => b.events),
    ).toEqual([[button("down")], [{ kind: "release" }]]);
  });

  // Mutation: let a release dropped behind a refused event go unmade.
  test("a release dropped behind a refused event is made good", async () => {
    const { outbox } = await holding();
    outbox.push([button("down")]);
    await flush();
    const out = deferred();
    answer("input", out.promise, refusedAt(0, "sensitive_field"));
    outbox.push([key("Tab")]);
    await flush();
    outbox.push([typed("x")]);
    outbox.release();
    out.give(applied(batches()[1]!));
    await flush();
    expect(batches().map((b) => b.events)).toEqual([
      [button("down")],
      [key("Tab")],
      [typed("x"), { kind: "release" }],
      [{ kind: "release" }],
    ]);
  });

  // Mutation: count only the presses and let gos a dropped event names, or, as the hands leave, play what
  // waits on the person's word after what was done meanwhile.
  test("a modifier the box holds is let go where what would have let it go is dropped", async () => {
    const { outbox } = await holding();
    const ended: BrowserInputEvent = {
      kind: "key",
      action: "press",
      key: "End",
      modifiers: ["Control"],
    };
    const release = { kind: "release" };
    // Kept out, as a press on the ask's button blurs the sink and the person's hands leave first.
    outbox.push([shifted]);
    await flush();
    answer("input", asking(0, "f3"));
    outbox.push([typed("x")]);
    await flush();
    outbox.release();
    outbox.dismissAsk(outbox.state().ask!);
    await wait(1_000);
    // Let in, the text refused at its first character.
    outbox.push([shifted]);
    await flush();
    answer("input", asking(0, "f4"), refusedAt(1, "sensitive_field"));
    outbox.push([typed("y")]);
    await flush();
    outbox.release();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    // In flight as the hands leave, refused at its first character.
    outbox.push([shifted]);
    await flush();
    const out = deferred();
    answer("input", out.promise);
    outbox.push([typed("z")]);
    await flush();
    outbox.release();
    out.give(refusedAt(0, "sensitive_field")(batches().at(-1)!));
    await wait(1_000);
    // An event naming other modifiers, dropped behind a refused press, which lets none go.
    outbox.push([shifted]);
    await flush();
    answer("input", refusedAt(0, "out_of_view"));
    outbox.push([button("down"), ended]);
    await wait(1_000);
    // Shift pressed while a text waits on the word, which plays first: held once both have.
    answer("input", asking(0, "f5"));
    outbox.push([typed("w")]);
    await flush();
    outbox.push([shifted]);
    outbox.release();
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [shifted],
      [typed("x")],
      [release],
      [shifted],
      [typed("y")],
      [word("f4"), typed("y")],
      [release],
      [shifted],
      [typed("z")],
      [release],
      [shifted],
      [button("down"), ended],
      [release],
      [typed("w")],
      [word("f5"), typed("w"), shifted, release],
    ]);
  });

  // Mutation: let go ahead of what plays first of a modifier it presses, or judge by what the box holds now.
  test("what a dropped act would have let go of is let go in its place, once what is ahead has pressed it", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "p1"));
    outbox.push([typed("a")]);
    await flush();
    outbox.push([shifted]);
    outbox.push([wheel(3)]);
    // The wheel, played with no modifier, would have let Shift go, so nothing more is owed as their hands leave.
    outbox.release();
    await wait(30_000);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(batches().map((b) => b.events)).toEqual([
      [typed("a")],
      [word("p1"), typed("a"), shifted, { kind: "release" }],
    ]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: forget the modifiers the box keeps down after an event, a space's Shift among them,
  // or keep them past one naming none or a text typed in part.
  test("an event's modifiers are held until a later event names others, and let go on leaving", async () => {
    const { outbox } = await holding();
    const pointed: BrowserInputEvent = {
      kind: "mouse",
      action: "move",
      x: 4,
      y: 10,
      modifiers: ["Control"],
      frame: FRAME,
    };
    /** Sends events, then lets go as the person's hands leave; the bucket full again after. */
    const leaving = async (...groups: BrowserInputEvent[][]) => {
      for (const events of groups) outbox.push(events);
      await flush();
      outbox.release();
      await wait(1_000);
    };
    await leaving([shifted]);
    await leaving([pointed], [key("Enter")]);
    await leaving([shifted, typed("x")]);
    // A text typed in part let them go before its first key; one refused first may not have.
    answer("input", refusedAt(1, "keys_only", { typed: 1 }));
    await leaving([shifted, typed("y\n")]);
    answer("input", refusedAt(1, "keys_only"));
    await leaving([shifted, typed("\n")]);
    // A refused event may have pressed its modifiers before it stopped.
    answer("input", refusedAt(0, "page_unresponsive"));
    await leaving([pointed]);
    // What an answer this build cannot read did is unknown: let go of it.
    answer("input", engineJson({ result: "played" }, 200));
    await leaving([shifted]);
    // A space typed under Shift holds it, as a key does, until a text naming none.
    await leaving([shiftSpace]);
    await leaving([shiftSpace, typed("z")]);
    expect(batches().map((b) => b.events)).toEqual([
      [shifted],
      [{ kind: "release" }],
      [pointed],
      [key("Enter")],
      [shifted, typed("x")],
      [shifted, typed("y\n")],
      [shifted, typed("\n")],
      [{ kind: "release" }],
      [pointed],
      [{ kind: "release" }],
      [shifted],
      [{ kind: "release" }],
      [shiftSpace],
      [{ kind: "release" }],
      [shiftSpace, typed("z")],
    ]);
  });
});

describe("input waits a lease at most", () => {
  const busy = () => refusal(503, "unavailable", {}, { "Retry-After": "2" });

  // Mutation: send a batch again past its lease, keep its seq where no try reached the holder, or let what was
  // done after the act it holds go on.
  test("a batch is given up a lease after the act it holds, with all done after it, its seq freed", async () => {
    const { outbox } = await holding();
    answer("input", ...Array.from({ length: 15 }, busy));
    outbox.push([button("down"), button("up")]);
    await wait(10_000);
    outbox.push([typed("cats")]);
    const copied = outbox.copy();
    await wait(19_999);
    expect(outbox.state().notice).toBeNull();
    await wait(1);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
    expect(await copied).toEqual({ kind: "lost" });
    await wait(10_000);
    // Typed after a click that never played, the words would have gone into another field.
    expect(of("input").map((r) => r.at)).toEqual(Array.from({ length: 15 }, (_, i) => i * 2_000));
    expect(new Set(of("input").map((r) => r.raw)).size).toBe(1);
    outbox.push([key("Tab")]);
    await flush();
    expect(batches().at(-1)).toMatchObject({ seq: 1, events: [key("Tab")] });
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: free the seq of a batch given up after a try that may have reached the holder.
  test("a batch given up after a try that may have reached the holder keeps its seq, and lets go", async () => {
    const { outbox } = await holding();
    answer("input", ...Array.from({ length: 30 }, unknownOutcome));
    outbox.push([button("down")]);
    await wait(31_000);
    expect(batches().filter((b) => b.seq === 1)).toHaveLength(30);
    expect(batches().at(-1)).toEqual(
      expect.objectContaining({ seq: 2, events: [{ kind: "release" }] }),
    );
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: drop what was done in the new boot with a batch of the old one given up.
  test("a batch of a boot the browser left, given up, takes nothing done since", async () => {
    const { store, outbox } = await holding();
    answer("input", ...Array.from({ length: 15 }, busy));
    outbox.push([key("Enter")]);
    await wait(1_000);
    store.viewed(view("held"), REBOOT);
    outbox.push([key("Tab")]);
    await wait(30_000);
    expect(batches().at(-1)).toMatchObject({ seq: 1, boot: REBOOT, events: [key("Tab")] });
    expect(outbox.state().notice).toBeNull();
  });

  // Mutation: age what waited on the person's word, or the typing that runs on from it, from when it was done; let a
  // move end that typing; or let the rest of a refused group be no act.
  test("what the word asked about, and the typing that runs on from it, go within a lease of the word", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "p1", 2));
    outbox.push([typed("hello")]);
    await flush();
    outbox.push([typed(" world")]);
    // On the way to the ask's buttons.
    outbox.push([move(3)]);
    outbox.push([key("Enter")]);
    await wait(40_000);
    answer("input", ...Array.from({ length: 15 }, busy));
    outbox.confirmAsk(outbox.state().ask!);
    await wait(29_999);
    expect(outbox.state().notice).toBeNull();
    expect(batches()).toHaveLength(16);
    expect(batches().at(-1)?.events).toEqual([
      word("p1"),
      typed("llo"),
      typed(" world"),
      move(3),
      key("Enter"),
    ]);
    await wait(1);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
    await wait(10_000);
    expect(batches()).toHaveLength(16);

    // What it asked about goes, whatever it is.
    answer("input", asking(0, "f1"));
    const copied = outbox.copy();
    await wait(40_000);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(1_000);
    expect(await copied).toEqual({ kind: "copied", text: "the selection", cut: false });
    expect(outbox.state().notice).toBeNull();

    // In a batch after the word's, it is given up a lease after the word too.
    const full = Array.from({ length: BROWSER_BATCH_MAX_EVENTS }, () => key("Tab"));
    answer("input", asking(0, "f2"), applied, ...Array.from({ length: 15 }, busy));
    outbox.push(full);
    await wait(1_000);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(40_000);
    expect(
      batches()
        .slice(-17)
        .map((b) => b.events),
    ).toEqual([full, [word("f2")], ...Array.from({ length: 15 }, () => full)]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: let the word vouch for a click done while it was asked, or for what was typed after one.
  test("what was done from the first other act on, while the word was asked, goes within a lease of when it was done", async () => {
    const { outbox } = await holding();
    /** Has a text asked about, does act, types on 10 s later and gives the word waited ms after act, then's answers following. */
    const asked = async (
      id: string,
      act: BrowserInputEvent[],
      waited: number,
      ...then: Answer[]
    ) => {
      answer("input", asking(0, id), ...then);
      outbox.push([typed("abc")]);
      await flush();
      expect(outbox.state()).toMatchObject({ ask: { id }, notice: null });
      outbox.push(act);
      await wait(10_000);
      outbox.push([typed("cats")]);
      await wait(waited - 10_000);
      outbox.confirmAsk(outbox.state().ask!);
    };
    const click = [button("down"), button("up")];
    await asked("f1", click, 29_999);
    await wait(1_000);
    expect(batches().at(-1)?.events).toEqual([word("f1"), typed("abc"), ...click, typed("cats")]);
    expect(outbox.state().notice).toBeNull();
    // The click a lease old, the words typed after it go with it: typed, they would land in the first field.
    await asked("f2", click, 30_000);
    await wait(1_000);
    expect(batches().at(-1)?.events).toEqual([word("f2"), typed("abc")]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
    outbox.push([key("Home")]);
    await wait(1_000);

    // The click in time, the words left for a batch of their own go within a lease of when they were typed.
    const tabs = Array.from({ length: BROWSER_BATCH_MAX_EVENTS - 4 }, () => key("Tab"));
    await asked("f3", [...click, ...tabs], 25_000, applied, ...Array.from({ length: 15 }, busy));
    await wait(14_999);
    expect(batches().at(-1)?.events).toEqual([typed("cats")]);
    expect(outbox.state().notice).toBeNull();
    await wait(1);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: send queued input a lease old, or what was done after it, or leave held what either let go of.
  test("queued input a lease old is dropped with all done after it, said, and what it let go of is let go", async () => {
    const { outbox } = await holding();
    outbox.push([button("down")]);
    await flush();
    // Queued behind a move, whose batch is never given up.
    answer("input", ...Array.from({ length: 15 }, busy));
    outbox.push([move(3)]);
    await flush();
    outbox.push([key("Tab")]);
    await wait(15_000);
    outbox.push([button("up")]);
    outbox.push([typed("cats")]);
    await wait(14_999);
    expect(outbox.state().notice).toBeNull();
    await wait(1);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
    await wait(1_000);
    expect(batches().slice(16)).toEqual([
      expect.objectContaining({ seq: 2, events: [move(3)] }),
      expect.objectContaining({ seq: 3, events: [{ kind: "release" }] }),
    ]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: date a text or a wheel run into a queued one anew, or leave a text's part past the bound no act.
  test("a queued text or wheel is as old as its oldest act, run together or cut at the bound", async () => {
    const { outbox } = await holding();
    const runs = [(n: number) => typed(String(n)), (n: number) => wheel(n)];
    for (const run of runs) {
      answer("input", ...Array.from({ length: 15 }, busy));
      outbox.push([move(1)]);
      await flush();
      outbox.push([run(1)]);
      await wait(20_000);
      outbox.push([run(2)]);
      await wait(10_000);
      expect(outbox.state().notice, run(1).kind).toEqual({ kind: "lost" });
      outbox.push([key("Home")]);
      await wait(1_000);
      expect(batches().at(-1)?.events, run(1).kind).toEqual([key("Home")]);
      expect(outbox.state().notice).toBeNull();
    }

    // A text's part past the bound, left for the next batch by one answered a lease after it was typed.
    const late = deferred();
    const out = deferred();
    answer("input", out.promise, ...Array.from({ length: 14 }, busy), late.promise);
    outbox.push([move(2)]);
    await flush();
    const tabs = Array.from({ length: BROWSER_BATCH_MAX_EVENTS - 1 }, () => key("Tab"));
    outbox.push(tabs);
    outbox.push([typed("a".repeat(BROWSER_TEXT_MAX_CHARS - 10))]);
    outbox.push([typed("b".repeat(20))]);
    out.give(applied(batches().at(-1)!));
    await wait(30_000);
    late.give(applied(batches().at(-1)!));
    await wait(1_000);
    expect(batches().at(-1)?.events).toEqual([
      ...tabs,
      typed("a".repeat(BROWSER_TEXT_MAX_CHARS - 10) + "b".repeat(10)),
    ]);
    expect(outbox.state().notice).toEqual({ kind: "lost" });
  });

  // Mutation: drop a release or a move queued a lease ago, or give up a batch of them a lease after it went.
  test("a release and a move go however long they wait, being no act of the person's", async () => {
    const { outbox } = await holding();
    outbox.push([button("down")]);
    await flush();
    answer("input", ...Array.from({ length: 20 }, busy));
    outbox.push([move(1)]);
    await flush();
    outbox.release();
    outbox.push([move(2)]);
    answer("input", applied, ...Array.from({ length: 20 }, busy));
    await wait(40_000);
    expect(batches().at(-1)).toMatchObject({ seq: 3, events: [{ kind: "release" }, move(2)] });
    await wait(40_000);
    expect(batches().filter((b) => b.seq === 3)).toHaveLength(21);
    expect(batches().at(-1)).toMatchObject({ seq: 3, events: [{ kind: "release" }, move(2)] });
    expect(outbox.state().notice).toBeNull();
  });
});

describe("how fast the input shows", () => {
  /** The panel paints a frame listing the hold's batches of seqs, at at, on a stream open since since. */
  const paint = (
    outbox: Outbox,
    seqs: number[],
    at: number,
    { epoch = EPOCH, since = 0 }: { epoch?: number; since?: number } = {},
  ) => outbox.painted({ tag: { epoch, seqs, box_ms: 90 }, at, since });
  /** What each batch sent carried of the ones before it. */
  const carried = () => batches().map((b) => b.latency);
  /** A key pressed and its batch answered, the bucket full again after. */
  async function pressed(outbox: Outbox, name: Of<"key">["key"] = "Tab") {
    outbox.push([key(name)]);
    await wait(50);
  }

  // A SAMPLE RUNS FROM THE FIRST THING THE PERSON DID OF A BATCH, not from its
  // send, and rides the next batch whichever came last, the batch's answer or
  // its paint: a batch still out carries none, its own least of all. Mutations:
  // stamp a batch as it is sent, or with its last event; measure a batch only
  // once it is answered, or only before.
  test("a sample rides the batch after the one it measured, its answer and its paint in either order", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([button("down")]);
    await wait(30);
    outbox.push([key("Enter")]);
    await wait(40);
    outbox.push([key("Tab")]);
    paint(outbox, [1], 45);
    await wait(10);
    expect(batches(), "the first still out").toHaveLength(1);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 2, events: [key("Enter"), key("Tab")] });
    expect(carried()[1], "painted before its answer").toEqual([{ seq: 1, key_to_paint_ms: 45 }]);
    await pressed(outbox);
    expect(carried()[2], "answered and not painted").toBeUndefined();
    paint(outbox, [2], 230);
    await pressed(outbox);
    expect(carried()[3], "painted after its answer").toEqual([{ seq: 2, key_to_paint_ms: 200 }]);
  });

  // ONLY WHAT A TAG LISTS IS MEASURED, ONCE: a batch between two listed drew
  // nothing or was refused, as the box alone knows, and a frame sent again, or
  // a second panel's paint of it, measures nothing more. Mutations: measure
  // every batch at or below the newest listed; measure a batch at each paint.
  test("only the batches a tag lists are measured, each at its first paint", async () => {
    const { outbox } = await holding();
    answer("input", applied, refusedAt(0, "out_of_view"));
    for (let i = 0; i < 3; i++) await pressed(outbox);
    paint(outbox, [1, 3], 180);
    paint(outbox, [1, 3], 400);
    await pressed(outbox);
    expect(carried()[3]).toEqual([
      { seq: 1, key_to_paint_ms: 180 },
      { seq: 3, key_to_paint_ms: 80 },
    ]);
    await pressed(outbox);
    expect(carried()[4], "sent once").toBeUndefined();
  });

  // THE TIME A PERSON LOOKED AWAY IS NO SCREEN'S: a batch done before the
  // stream showing it opened is not measured by it, though a panel watching
  // all along still measures it. Mutations: measure whatever a tag lists;
  // forget a batch such a stream shows.
  test("a batch done before the stream showing it opened is not measured by it", async () => {
    const { outbox } = await holding();
    await pressed(outbox);
    await pressed(outbox);
    paint(outbox, [1, 2], 8_200, { since: 50 });
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: 8_150 }]);
    paint(outbox, [1, 2], 240);
    await pressed(outbox);
    expect(carried()[3], "by a stream open before it").toEqual([{ seq: 1, key_to_paint_ms: 240 }]);
  });

  // ONE SAMPLE THE ENGINE DOES NOT TAKE REFUSES THE WHOLE BATCH, the person's
  // events with it: whole milliseconds, none past the bound (dropped, since a
  // figure clamped to it would be one nobody measured), and at most as many as
  // a batch takes, the newest. Mutations: clamp a sample past the bound; send
  // a fraction; send every sample, or the oldest.
  test("samples stay within the engine's bounds, the oldest dropped past them", async () => {
    const { outbox } = await holding();
    await pressed(outbox);
    await pressed(outbox);
    paint(outbox, [1], BROWSER_LATENCY_MAX_MS + 1);
    paint(outbox, [2], 50 + BROWSER_LATENCY_MAX_MS - 0.4);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: BROWSER_LATENCY_MAX_MS }]);
    for (let seq = 4; seq < 4 + BROWSER_LATENCY_MAX_SAMPLES; seq++) await pressed(outbox);
    const last = 3 + BROWSER_LATENCY_MAX_SAMPLES;
    const all = Array.from({ length: BROWSER_LATENCY_MAX_SAMPLES + 1 }, (_, i) => i + 3);
    paint(outbox, all.slice(0, 2), performance.now());
    paint(outbox, all.slice(2), performance.now());
    await pressed(outbox);
    expect(carried()[last]?.map((s) => s.seq)).toEqual(all.slice(1));
  });

  // THE PERSON'S EVENTS GO FIRST: samples ride only in the room those leave of
  // the body's bytes, else with the next batch. Mutation: send them whatever
  // the bytes, and the body passes the bound.
  test("samples never take a batch past the bound on its bytes", async () => {
    const { outbox } = await holding();
    for (let i = 0; i < 5; i++) await pressed(outbox);
    const out = deferred();
    answer("input", out.promise);
    outbox.push([key("Enter")]);
    await flush();
    const wide = "\u{1F600}".repeat(BROWSER_TEXT_MAX_CHARS);
    outbox.push([typed(wide)]);
    outbox.push([typed(wide, "paste")]);
    paint(outbox, [1, 2, 3, 4, 5], 300);
    out.give(applied(batches()[5]!));
    await wait(50);
    expect(batches()[6]?.events).toHaveLength(2);
    expect(carried()[6]).toBeUndefined();
    await pressed(outbox);
    expect(carried()[7]?.map((s) => s.seq)).toEqual([1, 2, 3, 4, 5]);
    const full = bytesOf(of("input")[6]!);
    const samples = new TextEncoder().encode(JSON.stringify({ latency: carried()[7] })).length;
    expect(full).toBeLessThanOrEqual(BROWSER_BATCH_MAX_BYTES);
    expect(full + samples - 1, "with the samples it would pass").toBeGreaterThan(
      BROWSER_BATCH_MAX_BYTES,
    );
  });

  // ANOTHER HOLD'S NUMBERS ARE ITS OWN: its tags and samples name batches this
  // one never sent. Mutations: read a tag whatever hold it names; keep the
  // samples, or the stamps, of the hold before.
  test("a hold sends and reads nothing of another's", async () => {
    const { store, outbox } = await holding();
    // A panel shows the launch, so its store and outbox are the next hold's too.
    store.retain();
    await pressed(outbox);
    paint(outbox, [1], 10, { epoch: EPOCH - 1 });
    await pressed(outbox);
    expect(carried()[1]).toBeUndefined();
    const out = deferred();
    answer("input", out.promise);
    await pressed(outbox);
    paint(outbox, [1], 160);
    answer("take", engineJson({ ...TAKEN, epoch: EPOCH + 1 }, 202));
    out.give(refusal(409, "control_not_held", { ended_by: "idle" }));
    await flush();
    expect(store.state()).toMatchObject({ phase: "ended" });
    store.ask();
    store.confirm();
    await flush();
    store.viewed({ ...view("held"), epoch: EPOCH + 1 }, BOOT);
    sent = [];
    paint(outbox, [2], 170, { epoch: EPOCH + 1 });
    await pressed(outbox);
    await pressed(outbox);
    expect(batches().map((b) => [b.epoch, b.seq, b.latency])).toEqual([
      [EPOCH + 1, 1, undefined],
      [EPOCH + 1, 2, undefined],
    ]);
  });

  // A NUMBER FREED IS THE NEXT BATCH'S, its stamp with it: the one refused
  // before the box heard of it showed nothing. Mutation: keep the first stamp
  // a number was given.
  test("a batch numbered as one refused before it is measured from its own first event", async () => {
    const { outbox } = await holding();
    answer("input", refusal(403, "forbidden"));
    await pressed(outbox);
    await wait(950);
    await pressed(outbox);
    expect(seqs()).toEqual([1, 1]);
    paint(outbox, [1], 1_110);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 1, key_to_paint_ms: 110 }]);
  });

  // A HOLD MAY LAST HOURS, and much of its input changes nothing on screen: a
  // stamp too old to give a sample goes as the next is made. Mutation: keep
  // every stamp no paint measured.
  test("a stamp no paint can measure any more is forgotten", async () => {
    const { outbox } = await holding();
    await pressed(outbox);
    await wait(BROWSER_LATENCY_MAX_MS);
    await pressed(outbox);
    await pressed(outbox);
    expect([...outbox["stamps"].keys()]).toEqual([2, 3]);
  });

  // A BATCH SENT AGAIN IS THE SAME BODY, its samples among it. Mutation: take
  // the samples at each send.
  test("a batch sent again carries the samples it did", async () => {
    const { outbox } = await holding();
    await pressed(outbox);
    paint(outbox, [1], 75);
    answer("input", unknownOutcome());
    outbox.push([key("Enter")]);
    await wait(1_000);
    const [, tried, again] = of("input");
    expect(again?.raw).toBe(tried?.raw);
    expect(carried()[2]).toEqual([{ seq: 1, key_to_paint_ms: 75 }]);
  });

  // A SAMPLE COUNTS THE WAIT BEFORE THE PANEL READ THE EVENT: a batch is
  // stamped as its first event's DOM event says the person did it, a busy
  // page's wait to read it included, and as it is queued where that says a
  // time to come, as a browser stamping events from 1970 does. Mutations:
  // stamp a batch as it is queued; take any instant given.
  test("a batch is measured from when its event says the person did it", async () => {
    const { outbox } = await holding();
    await wait(100);
    outbox.push([key("Tab")], 70);
    await wait(50);
    outbox.push([key("Enter")], Date.now());
    await wait(50);
    paint(outbox, [1, 2], 230);
    await pressed(outbox);
    expect(carried()[2]).toEqual([
      { seq: 1, key_to_paint_ms: 160 },
      { seq: 2, key_to_paint_ms: 80 },
    ]);
  });

  // A POINTER'S MOVE IS NO INPUT SHOWN: the box lists a move on the frame
  // showing the next change within 250 ms, the click the pointer went to among
  // them, so a sample of it would time the pointer's travel, and a batch of
  // moves alone gives none, though a tag lists it. Mutation: stamp a batch of
  // moves alone.
  test("a batch of pointer moves alone is not measured", async () => {
    const { outbox } = await holding();
    outbox.push([move(10)]);
    await wait(50);
    outbox.push([button("down")]);
    await wait(50);
    expect(batches().map((b) => b.events)).toEqual([[move(10)], [button("down")]]);
    paint(outbox, [1, 2], 160);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: 110 }]);
  });

  // A CLICK CARRYING MOVES IS MEASURED FROM THE CLICK: moves queued behind the
  // batch in flight ride the click's batch, which is measured, from the press,
  // never from the move before it. Mutations: leave a batch holding a move
  // unmeasured; stamp it with the move.
  test("a click batch carrying moves is measured from the click", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([key("Tab")]);
    await wait(20);
    outbox.push([move(10)]);
    await wait(30);
    outbox.push([move(20)]);
    await wait(30);
    outbox.push([button("down")]);
    await wait(20);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 2, events: [move(20), button("down")] });
    paint(outbox, [2], 200);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: 120 }]);
  });

  // A DRAG'S MOVES ARE NO INPUT SHOWN EITHER: made with a button held, they
  // go unmeasured as a hover's do, since one that draws nothing is listed on
  // the frame showing the let go, while the press and the let go are
  // measured. Mutation: measure a batch of moves made while the box holds a
  // button down.
  test("a drag's batch of moves alone is not measured, its press and let go are", async () => {
    const { outbox } = await holding();
    outbox.push([button("down")]);
    await wait(50);
    outbox.push([move(10)]);
    await wait(50);
    outbox.push([move(20)]);
    await wait(50);
    outbox.push([button("up")]);
    await wait(50);
    expect(batches().map((b) => b.events)).toEqual([
      [button("down")],
      [move(10)],
      [move(20)],
      [button("up")],
    ]);
    paint(outbox, [1], 60);
    paint(outbox, [2], 110);
    paint(outbox, [3, 4], 190);
    await pressed(outbox);
    expect(carried()[4]).toEqual([
      { seq: 1, key_to_paint_ms: 60 },
      { seq: 4, key_to_paint_ms: 40 },
    ]);
  });

  // THE TIME A PERSON TAKES TO GIVE THEIR WORD IS THEIRS: what waited on it is
  // measured from the word, a click done while it was asked, which keeps its
  // own age for its lease, among it. Mutation: stamp a batch with its first
  // event whatever waited.
  test("what waited on the person's word is measured from the word", async () => {
    const { outbox } = await holding();
    answer("input", asking(0, "f1"));
    outbox.push([typed("hello")]);
    await wait(100);
    expect(outbox.state().ask).toEqual({ what: "field", id: "f1", typed: 0 });
    outbox.push([button("down")]);
    await wait(4_900);
    outbox.confirmAsk(outbox.state().ask!, 4_990);
    await flush();
    expect(batches()[1]?.events).toEqual([word("f1"), typed("hello"), button("down")]);
    paint(outbox, [2], 5_050);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: 60 }]);
  });

  // A WORD GIVEN TO AN ASK NO LONGER ASKED IS NO WORD: it answers nothing, so
  // nothing done before it waited on it. Mutation: take the word's instant
  // before asking whether its ask stands.
  test("a word given to an ask no longer asked floors nothing", async () => {
    const { outbox } = await holding();
    const out = deferred();
    answer("input", asking(0, "f1"), applied, out.promise);
    outbox.push([typed("a")]);
    await flush();
    const asked = outbox.state().ask!;
    outbox.confirmAsk(asked, 0);
    await flush();
    outbox.push([key("Tab")]);
    await wait(100);
    outbox.push([key("Enter")], 100);
    await wait(100);
    outbox.confirmAsk(asked, 150);
    out.give(applied(batches()[2]!));
    await wait(100);
    expect(batches()[3]?.events).toEqual([key("Enter")]);
    paint(outbox, [4], 400);
    await pressed(outbox);
    expect(carried()[4]).toEqual([{ seq: 4, key_to_paint_ms: 300 }]);
  });

  // WHAT GOES AHEAD OF A WORD WAITED ON NONE: a dialog's answer still queued
  // behind the batch in flight as the word comes goes first, and is measured
  // from when the person answered, its wait for that batch counted; what
  // waited on the word, from the word. Mutation: stamp every batch no earlier
  // than the last word given.
  test("a dialog's answer that goes ahead of a word is measured from the answer", async () => {
    const dismissed = (id: string): BrowserInputEvent => ({
      kind: "dialog",
      dialog: id,
      action: "dismiss",
    });
    const { outbox } = await holding();
    const out = deferred();
    answer("input", asking(0, "f3"), out.promise);
    outbox.push([typed("abc")]);
    await flush();
    outbox.push([dismissed("d1")]);
    await wait(100);
    outbox.push([dismissed("d2")], 100);
    await wait(200);
    outbox.confirmAsk(outbox.state().ask!, 290);
    out.give(applied(batches()[1]!));
    await wait(100);
    expect(batches().map((b) => b.events)).toEqual([
      [typed("abc")],
      [dismissed("d1")],
      [dismissed("d2")],
      [word("f3"), typed("abc")],
    ]);
    paint(outbox, [3, 4], 450);
    await pressed(outbox);
    expect(carried()[4]).toEqual([
      { seq: 3, key_to_paint_ms: 350 },
      { seq: 4, key_to_paint_ms: 160 },
    ]);
  });

  // A RELEASE PUT BEFORE WHAT WAITED IS NO EARLIER THAN IT: a batch behind
  // the release the box asked for, once it gave a batch up, is measured from
  // the first thing the person did of it, done before the release was made.
  // Mutation: stamp a batch with its first group.
  test("a batch led by a release made since is measured from the first thing the person did of it", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([key("Tab")]);
    await wait(40);
    outbox.push([key("Enter")]);
    await wait(60);
    first.give(refusal(409, "out_of_order", { expected: 5 }));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 5, events: [{ kind: "release" }, key("Enter")] });
    paint(outbox, [5], 150);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 5, key_to_paint_ms: 110 }]);
  });

  // A RELEASE MADE FOR NOTHING THE PERSON DID IS NO PART OF A MEASURE: one
  // made as their hands left, while a batch was out, goes with what they did
  // on coming back, which is measured from when they did it, and a batch of
  // such releases alone gives none. Mutations: stamp a batch with its oldest
  // group, a release among them; stamp a batch of releases alone as made.
  test("a release made as the hands leave is no part of a batch's measure, and alone gives none", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([shifted]);
    await wait(100);
    outbox.release();
    await wait(400);
    outbox.push([button("down")]);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 2, events: [{ kind: "release" }, button("down")] });
    paint(outbox, [2], 600);
    await wait(200);
    outbox.release();
    await flush();
    expect(batches()[2]).toMatchObject({ seq: 3, events: [{ kind: "release" }] });
    paint(outbox, [3], 760);
    await pressed(outbox);
    expect(carried().slice(2)).toEqual([[{ seq: 2, key_to_paint_ms: 100 }], undefined]);
  });

  // A BUTTON LET GO OFF THE PAGE IS THE PERSON'S: the release in its place
  // goes with when they let go, a busy page's wait to read it counted, and a
  // batch it leads is measured from it. Mutations: take that release as made
  // for nothing they did, or at when the outbox is told of it.
  test("a release for a button let go off the page is measured from the let go", async () => {
    const { outbox } = await holding();
    const first = deferred();
    answer("input", first.promise);
    outbox.push([button("down")]);
    await wait(100);
    outbox.release(80);
    await wait(100);
    outbox.push([key("Tab")]);
    first.give(applied(batches()[0]!));
    await flush();
    expect(batches()[1]).toMatchObject({ seq: 2, events: [{ kind: "release" }, key("Tab")] });
    paint(outbox, [2], 300);
    await pressed(outbox);
    expect(carried()[2]).toEqual([{ seq: 2, key_to_paint_ms: 220 }]);
  });

  // A NUMBER FREED TAKES ITS STAMP AWAY: the release made in place of a let go
  // the engine refused before the box heard of it holds nothing the person
  // did, so a paint listing that number measures nothing, the let go's stamp
  // gone. Mutation: keep the stamp a number had where its next batch has none.
  test("a batch of releases alone numbered as one refused before it is not measured", async () => {
    const { outbox } = await holding();
    outbox.push([button("down")]);
    await wait(50);
    answer("input", refusal(413, "body_too_large"));
    outbox.push([button("up")]);
    await flush();
    expect(batches().map((b) => [b.seq, b.events])).toEqual([
      [1, [button("down")]],
      [2, [button("up")]],
      [2, [{ kind: "release" }]],
    ]);
    paint(outbox, [2], 120);
    await pressed(outbox);
    expect(carried()[3]).toBeUndefined();
  });

  // AHEAD OF A WORD TOO: a release put first as the box gives up a batch of
  // the dialog's answers, the bucket spent, goes with an answer the person
  // gave before it could go, which is measured from their answer. Mutation:
  // stamp what goes ahead of a word with its oldest group, a release among
  // them.
  test("a release put first ahead of a word is no part of the measure of an answer behind it", async () => {
    const dismissed = (id: string): BrowserInputEvent => ({
      kind: "dialog",
      dialog: id,
      action: "dismiss",
    });
    const { outbox } = await holding();
    const gaveUp = refusal(409, "out_of_order", { expected: 5 });
    answer("input", asking(0, "f3"), applied, applied, gaveUp);
    outbox.push([typed("x")]);
    await flush();
    for (const id of ["d0", "d1", "d2"]) {
      outbox.push([dismissed(id)]);
      await flush();
    }
    await wait(30);
    outbox.push([dismissed("d3")]);
    await wait(20);
    expect(batches()[4]).toMatchObject({ seq: 5, events: [{ kind: "release" }, dismissed("d3")] });
    paint(outbox, [5], 100);
    outbox.confirmAsk(outbox.state().ask!);
    await wait(50);
    expect(batches()[5]).toMatchObject({ seq: 6, events: [word("f3"), typed("x")] });
    expect(carried()[5]).toEqual([{ seq: 5, key_to_paint_ms: 70 }]);
  });

  // SAMPLES FIT TO THE BYTE: they ride a batch they bring exactly to the bound
  // on its bytes, and not one they would take a byte past it, which goes with
  // the person's events alone and leaves them to the next. Mutation: count the
  // samples a byte longer, or one shorter.
  test("samples ride a batch they bring exactly to the bound, and no fuller one", async () => {
    const wide = "\u{1F600}".repeat(BROWSER_TEXT_MAX_CHARS);
    for (const past of [0, 1]) {
      sent = [];
      const { outbox } = await holding();
      const from = performance.now();
      for (let i = 0; i < 3; i++) await pressed(outbox);
      const out = deferred();
      answer("input", out.promise);
      outbox.push([key("Enter")]);
      await flush();
      paint(outbox, [1, 2, 3], from + 400);
      const samples = [1, 2, 3].map((seq) => ({ seq, key_to_paint_ms: 450 - 50 * seq }));
      // The person's texts: one wide, then a paste and an input method's words
      // of the bytes left, which emoji fill four at a time and letters to the byte.
      const events = (pasted: string, ime: string) => [
        typed(wide),
        typed(pasted, "paste"),
        typed(ime, "ime"),
      ];
      const utf8 = (body: object) => new TextEncoder().encode(JSON.stringify(body)).length;
      const empty = utf8({ ...batches()[0]!, seq: 5, events: events("", ""), latency: samples });
      const room = BROWSER_BATCH_MAX_BYTES + past - empty;
      const ime = "a".repeat(8 + (room % 4));
      const fill = events("\u{1F600}".repeat((room - ime.length) / 4), ime);
      for (const e of fill) outbox.push([e]);
      out.give(applied(batches()[3]!));
      await wait(50);
      const at = past === 0 ? "exactly to the bound" : "a byte past it";
      expect(batches()[4], at).toMatchObject({ seq: 5, events: fill });
      const member = JSON.stringify({ latency: samples }).length - 1;
      expect(bytesOf(of("input")[4]!) + (past === 0 ? 0 : member), at).toBe(
        BROWSER_BATCH_MAX_BYTES + past,
      );
      expect(carried()[4], at).toEqual(past === 0 ? samples : undefined);
      await pressed(outbox);
      expect(carried()[5], at).toEqual(past === 0 ? undefined : samples);
    }
  });
});
