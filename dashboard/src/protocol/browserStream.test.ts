/**
 * A seat's browser's frames stream as the panel reads it: the reader of the
 * engine's records, held to the codec's own golden, and the loop that keeps a
 * stream open until something ends it for good.
 *
 * THE STREAM IS THE ENGINE'S OWN (`internal/api/browserapi/testdata/
 * stream.json`, which the codec writes), read here cut at every size, and the
 * suites' encoder (`test/browserStream.ts`) is held to it byte for byte, so
 * every stream a case writes is one the engine could have written. The loop's
 * cases run on a faked clock, over `fetch` answering the engine's bodies.
 */

import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import {
  BROWSER_MAX_FRAME_BYTES,
  BROWSER_STREAM_HEAD_MAX_BYTES,
  BROWSER_STREAM_TYPE,
  BROWSER_STREAM_VERSION,
} from "~/contract/browser.ts";
import { READER_HEADER } from "~/contract/identity.ts";
import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import {
  browserView,
  encodeRecords,
  end,
  fedBody,
  frame,
  hello,
  keepalive,
  streamAnswer,
  view,
  type StreamRecord,
} from "~/test/browserStream.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { engineFile } from "~/test/engineFiles.ts";
import {
  BROWSER_STREAM_STALL_MS,
  BrowserRecords,
  BrowserStreamFault,
  openBrowserStream,
  type BrowserStreamRecord,
  type BrowserStreamShown,
  type BrowserStreamState,
  type BrowserStreamStop,
} from "./browserStream.ts";
import { currentSessionNeed, sessionRestored, setTabReader } from "./signin.ts";

/** The codec's golden: the stream whole, and each record as the engine reads it back. */
interface Golden {
  stream: string;
  records: { head: Record<string, unknown>; payload: string }[];
}

const GOLDEN = engineFile<Golden>("internal/api/browserapi/testdata/stream.json");
const bytesOf = (base64: string) => Uint8Array.from(atob(base64), (c) => c.charCodeAt(0));
const STREAM = bytesOf(GOLDEN.stream);
const GOLDEN_JOB = GOLDEN.records[0]!.head as { turn_id: string; launch_id: string };

const TURN = "turn-7";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";
const READER = "018f3a9c-0000-7000-8000-0000000000aa";
const JPEG = new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]);
const HELLO = hello(TURN, LAUNCH);
const READY = browserView(TURN, LAUNCH);

/** A record as the golden holds it: its head, and its payload. */
function shapeOf(record: BrowserStreamRecord): { head: unknown; payload: Uint8Array } {
  if (record.kind === "closed") throw new Error("the golden holds no end this build does not name");
  const parts = record.kind === "frame" ? record.parts : [];
  const payload = new Uint8Array(parts.reduce((n, part) => n + part.byteLength, 0));
  let at = 0;
  for (const part of parts) {
    payload.set(part, at);
    at += part.byteLength;
  }
  return { head: record.head, payload };
}

/** Every record the reader takes from bytes handed over in chunks of size. */
function readAll(bytes: Uint8Array, size: number, turnId = TURN, launchId = LAUNCH) {
  const reader = new BrowserRecords(turnId, launchId);
  const records: BrowserStreamRecord[] = [];
  for (let at = 0; at < bytes.length; at += size) {
    reader.push(bytes.subarray(at, at + size));
    for (let record = reader.next(); record !== null; record = reader.next()) records.push(record);
  }
  return records;
}

/** What the reader makes of records handed over whole: what it read, then its fault. */
function read(records: StreamRecord[]): {
  records: BrowserStreamRecord[];
  fault: BrowserStreamStop | null;
} {
  const reader = new BrowserRecords(TURN, LAUNCH);
  reader.push(encodeRecords(records));
  const out: BrowserStreamRecord[] = [];
  try {
    for (let record = reader.next(); record !== null; record = reader.next()) out.push(record);
    return { records: out, fault: null };
  } catch (err) {
    if (!(err instanceof BrowserStreamFault)) throw err;
    return { records: out, fault: err.stop };
  }
}

describe("the reader", () => {
  // THE ENGINE'S BYTES, CUT ANYWHERE: a record split across any number of
  // chunks, at every size from one byte, reads as the codec wrote it.
  // Mutations: take one record per chunk, or read a frame's metadata at
  // `frame_meta`, and a size or a record differs.
  test("the engine's own stream is read whole, however it is chunked", () => {
    const want = GOLDEN.records.map((r) => ({ head: r.head, payload: bytesOf(r.payload) }));
    expect(want.map((r) => r.head.kind)).toEqual([
      "hello",
      "view",
      "frame",
      "keepalive",
      "end",
      "end",
      "end",
    ]);
    for (let size = 1; size <= STREAM.length; size++) {
      const got = readAll(STREAM, size, GOLDEN_JOB.turn_id, GOLDEN_JOB.launch_id).map(shapeOf);
      if (got.length !== want.length) expect(got, `chunks of ${size}`).toEqual(want);
      got.forEach((record, i) => expect(record, `record ${i}, chunks of ${size}`).toEqual(want[i]));
    }
  });

  // THE ENCODER THE SUITES WRITE THEIR STREAMS WITH IS THE CODEC, byte for
  // byte, encoding the golden's own heads (a struct head keeps its fields'
  // order, an end's refusal its keys sorted, and the golden holds no U+2028,
  // which the engine escapes and `JSON.stringify` does not). Mutation: write
  // the lengths little-endian.
  test("the suites' encoder writes the engine's bytes", () => {
    const records = GOLDEN.records.map((r) => ({ head: r.head, payload: bytesOf(r.payload) }));
    expect(encodeRecords(records)).toEqual(STREAM);
  });

  // THE ENGINE'S OWN VIEW IS ONE THIS BUILD READS: the golden, not wiregate,
  // holds the keys a view carries, since wiregate pairs no interface whose
  // members a struct does not hold whole. Mutation: rename the view's
  // `outcome` in the codec and regenerate, and the view is refused.
  test("the engine's own view is readable", () => {
    const records = readAll(STREAM, STREAM.length, GOLDEN_JOB.turn_id, GOLDEN_JOB.launch_id);
    const views = records.flatMap((r) => (r.kind === "view" ? [r.readable] : []));
    expect(views).toEqual([true]);
  });

  // NOTHING PAST THE BOUND IS HELD: the head's length alone fails it. Mutation:
  // drop the bound, and the reader waits for a head it should refuse.
  test("a head past its bound fails as soon as its length is read", () => {
    const length = (n: number) => {
      const bytes = new Uint8Array(4);
      new DataView(bytes.buffer).setUint32(0, n, false);
      return bytes;
    };
    const past = new BrowserRecords(TURN, LAUNCH);
    past.push(length(BROWSER_STREAM_HEAD_MAX_BYTES + 1));
    expect(() => past.next()).toThrow(BrowserStreamFault);
    const at = new BrowserRecords(TURN, LAUNCH);
    at.push(length(BROWSER_STREAM_HEAD_MAX_BYTES));
    expect(at.next()).toBeNull();
  });

  // THE SMALLER OF THE TWO: a newer engine may name a larger bound in its
  // hello, and fails only a frame this reader cannot hold. Mutation: read one
  // bound alone, and one of the two passes.
  test("a frame past the hello's bound fails", () => {
    const bound = JPEG.byteLength - 1;
    expect(read([hello(TURN, LAUNCH, { max_frame_bytes: bound }), frame(JPEG)]).fault?.code).toBe(
      "malformed",
    );
    expect(
      read([hello(TURN, LAUNCH, { max_frame_bytes: JPEG.byteLength }), frame(JPEG)]).records,
    ).toHaveLength(2);
  });

  test("a frame past the contract's bound fails, whatever the hello names", () => {
    const past = BROWSER_MAX_FRAME_BYTES + 1;
    const { head } = frame(JPEG, { bytes: past });
    const { fault } = read([
      hello(TURN, LAUNCH, { max_frame_bytes: 2 * BROWSER_MAX_FRAME_BYTES }),
      { head: { ...head, bytes: past } },
    ]);
    expect(fault?.code).toBe("malformed");
  });

  // A FRAME IS ITS METADATA'S, AT THE BOX'S VIEWPORT. Mutation: skip the
  // check, and each of these is read as a frame.
  test("a frame unlike its metadata, or larger than the viewport, fails", () => {
    for (const [what, meta] of [
      ["bytes unlike its metadata's", { bytes: JPEG.byteLength + 1 }],
      ["wider than the viewport", { width: 1281 }],
      ["taller than the viewport", { height: 801 }],
      ["no width", { width: 0 }],
    ] as const) {
      expect(read([HELLO, frame(JPEG, meta)]).fault?.code, what).toBe("malformed");
    }
  });

  // THE PICTURE STANDS WITHOUT ITS BATCH TAG, which only measures how fast a
  // person's input shows: one this build cannot read is left off, and the
  // frame handed on. Mutations: fail the stream for it; hand it on unread.
  test("a frame whose batch tag cannot be read is handed on without it", () => {
    const tag = { epoch: 3, seqs: [4, 6], box_ms: 90 };
    for (const [what, batch] of [
      ["no object", "4"],
      ["null", null],
      ["an epoch below 1", { ...tag, epoch: 0 }],
      ["one seq, not a list", { ...tag, seqs: 4 }],
      ["a seq below 1", { ...tag, seqs: [0, 4] }],
      ["a seq that is no number", { ...tag, seqs: ["4"] }],
      ["milliseconds below 0", { ...tag, box_ms: -1 }],
    ] as const) {
      expect(read([HELLO, frame(JPEG, { batch })]), what).toEqual(read([HELLO, frame(JPEG)]));
    }
    const { records } = read([HELLO, frame(JPEG, { batch: tag })]);
    expect(records.at(-1)).toMatchObject({ kind: "frame", head: { frame: { batch: tag } } });
  });

  // THE HELLO FIRST, ONCE, FOR THE JOB ASKED, its launch compared as the UUID
  // the engine writes back. Mutation: accept each.
  test("a record before the hello, a second hello, and a hello for another job fail", () => {
    for (const [what, records] of [
      ["a view first", [view(READY)]],
      ["a frame first", [frame(JPEG)]],
      ["a kind this build does not name first", [{ head: { kind: "cursor", bytes: 0 } }]],
      ["a second hello", [HELLO, HELLO]],
      ["another launch", [hello(TURN, "1c9e7b3f-2a60-4e3f-8a5d-6f2d9c1e4b7a")]],
      ["another turn", [hello("turn-8", LAUNCH)]],
      ["no frame bound", [hello(TURN, LAUNCH, { max_frame_bytes: 0 })]],
    ] as [string, StreamRecord[]][]) {
      expect(read(records).fault?.code, what).toBe("malformed");
    }
    expect(read([hello(TURN, LAUNCH.toUpperCase())]).fault).toBeNull();
  });

  test("a hello of a later version is a mismatch, not a malformed stream", () => {
    expect(read([hello(TURN, LAUNCH, { v: BROWSER_STREAM_VERSION + 1 })]).fault?.code).toBe(
      "protocol_mismatch",
    );
  });

  // A LATER ENGINE'S KIND IS COUNTED OFF BY ITS LENGTH, AS IT ARRIVES, and
  // none of it is held. Mutations: fail on it; hold its payload until it is
  // whole.
  test("a kind this build does not name is skipped and the next record read", () => {
    const reader = new BrowserRecords(TURN, LAUNCH);
    reader.push(encodeRecords([HELLO, { head: { kind: "cursor", bytes: 6 } }]));
    expect(reader.next()?.kind).toBe("hello");
    reader.push(new Uint8Array(4));
    expect(reader.next()).toBeNull();
    expect(reader.holding).toBe(0);
    reader.push(new Uint8Array(2));
    reader.push(encodeRecords([view(READY)]));
    expect(reader.next()).toMatchObject({ kind: "view", readable: true });
    expect(reader.next()).toBeNull();
  });

  // ONLY A FRAME CARRIES A PAYLOAD: a byte count on any other record would
  // have its bytes read as the next record's length, and every record after
  // it misread. Mutation: skip the check, and each waits for a record more.
  test("a record other than a frame that names a payload fails", () => {
    const two = new Uint8Array(2);
    for (const [what, records] of [
      ["a hello", [{ head: { ...HELLO.head, bytes: 2 }, payload: two }]],
      ["a view", [HELLO, { head: { kind: "view", bytes: 2, view: READY }, payload: two }]],
      ["a keepalive", [HELLO, { head: { kind: "keepalive", bytes: 2 }, payload: two }]],
      ["an end", [HELLO, { head: { kind: "end", bytes: 2, reason: "draining" }, payload: two }]],
    ] as [string, StreamRecord[]][]) {
      expect(read(records).fault?.code, what).toBe("malformed");
    }
  });

  // THE ENGINE WRITES SUCH AN END `failed` WHERE IT HAS NO REFUSAL TO CARRY.
  // Mutation: read it as the outcome with nothing more.
  test("a refused, not_running or no_browser end without its refusal is malformed", () => {
    for (const reason of ["refused", "not_running", "no_browser"]) {
      expect(read([HELLO, end(reason)]).fault?.code, reason).toBe("malformed");
      const noStatus = { head: { kind: "end", bytes: 0, reason, refusal: { error: reason } } };
      expect(read([HELLO, noStatus]).fault?.code, `${reason} without its status`).toBe("malformed");
    }
  });

  // A CLOSED VALUE OFF ITS LIST, OR NO TABS, IS A NEWER BUILD'S VIEW: handed
  // on refused, for its reader to keep the last one it could read. Nothing the
  // holder told is still a view. Mutations: check the tabs alone; skip
  // `readableAnswer`.
  test("a view readableView refuses is handed on refused", () => {
    const { records, fault } = read([
      HELLO,
      view({ ...READY, tabs: null }),
      view({ ...READY, tabs: undefined }),
      view({ ...READY, outcome: "streaming" }),
      view({ ...READY, running: "", checkin: null }),
    ]);
    expect(fault).toBeNull();
    expect(records.flatMap((r) => (r.kind === "view" ? [r.readable] : []))).toEqual([
      false,
      false,
      false,
      true,
    ]);
  });

  // WHAT A PAGE ASKS OF A PERSON IS READ AS ITS LIST TOO: a dialog of a type
  // this build does not know, or a page's dialogs, file chooser or select
  // missing, is a newer build's view, never a page asking nothing. Mutations:
  // check the dialogs' list but not each one's type; let a select be any value.
  test("a view's dialogs, file chooser and select are read as the engine sends them", () => {
    const prompt = {
      id: "d3",
      tab: "t1",
      type: "prompt",
      message: "Table for two?",
      cut: false,
      default: "two",
    };
    const select = {
      id: "s5",
      tab: "t1",
      cut: false,
      options: [{ value: "a", label: "A", selected: true, disabled: false }],
    };
    const cases: [string, Record<string, unknown>, boolean][] = [
      ["nothing asked", {}, true],
      [
        "a prompt, a chooser and a select",
        { dialogs: [prompt], file_chooser: { tab: "t1", multiple: true }, select },
        true,
      ],
      [
        "a dialog of a type off the list",
        { dialogs: [prompt, { ...prompt, type: "print" }] },
        false,
      ],
      ["a dialog that is no object", { dialogs: ["d3"] }, false],
      ["no dialogs", { dialogs: undefined }, false],
      ["no file chooser", { file_chooser: undefined }, false],
      ["a file chooser that is no object", { file_chooser: "t1" }, false],
      ["no select", { select: undefined }, false],
      ["a select that is no object", { select: ["s5"] }, false],
    ];
    const { records, fault } = read([
      HELLO,
      ...cases.map(([, extra]) => view({ ...READY, ...extra })),
    ]);
    expect(fault).toBeNull();
    const readable = records.flatMap((r) => (r.kind === "view" ? [r.readable] : []));
    cases.forEach(([what, , want], i) => expect(readable[i], what).toBe(want));
  });
});

/** Every request sent, and a fetch answering each in turn, the last again for every later one. */
function serve(...answers: (() => Response)[]) {
  const sent: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      sent.push({ url, init });
      return answers[Math.min(sent.length - 1, answers.length - 1)]!();
    }),
  );
  return sent;
}

/** Open the loop on the job, the case's own unless named, and collect what it says. */
function watch(turnId = TURN, launchId = LAUNCH) {
  const shown: BrowserStreamShown[] = [];
  const states: BrowserStreamState[] = [];
  const stops: BrowserStreamStop[] = [];
  const stream = openBrowserStream(turnId, launchId, {
    record: (record) => shown.push(record),
    state: (state) => states.push(state),
    stop: (stop) => stops.push(stop),
  });
  return { shown, states, stops, stream };
}

/** A whole stream that says only records, then closes. */
const saying = (...records: StreamRecord[]) => streamAnswer(encodeRecords([HELLO, ...records]));

describe("the loop", () => {
  let reader: string | null;
  let uninstall: () => void;

  beforeEach(() => {
    vi.useFakeTimers();
    reader = READER;
    uninstall = setTabReader({ current: () => reader, moved: () => {} });
  });

  afterEach(() => {
    uninstall();
    vi.unstubAllGlobals();
    vi.useRealTimers();
    sessionRestored();
  });

  // Mutation: send no reader from the transport's core, and the request names
  // nobody.
  test("it opens naming the tab's reader, with the stream's type and no cache", async () => {
    const sent = serve(() => streamAnswer(fedBody().stream));
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    expect(sent).toHaveLength(1);
    const url = new URL(sent[0]!.url);
    expect(url.pathname).toBe(`/executors/${TURN}/browser/frames`);
    expect([...url.searchParams]).toEqual([["launch_id", LAUNCH]]);
    const headers = new Headers(sent[0]!.init.headers);
    expect(headers.get("Accept")).toBe(BROWSER_STREAM_TYPE);
    expect(headers.get(READER_HEADER)).toBe(READER);
    expect(sent[0]!.init.cache).toBe("no-store");
    expect(sent[0]!.init.credentials).toBe("same-origin");
    expect(w.states).toEqual(["connecting", "live"]);
    w.stream.close();
  });

  // A STREAM IS OPENED ONLY BY A REQUEST THAT NAMES ITS READER, so a tab that
  // recorded nobody dials nothing; and a refusal for naming nobody, the reader
  // cleared between the check and the request, is the same stop, never a lack
  // of access. Mutation: dial anyway, and the request goes out.
  test("a request that would name no reader dials nothing, and a csrf_origin reads as the same stop", async () => {
    reader = null;
    const sent = serve(() => engineJson({ error: "csrf_origin" }, 403));
    const unnamed = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sent).toHaveLength(0);
    expect(unnamed.stops).toEqual([{ code: "unlearned" }]);

    reader = READER;
    const refused = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sent).toHaveLength(1);
    expect(refused.stops).toEqual([{ code: "unlearned" }]);
  });

  // A GATEWAY'S 403 NAMING THE CODE IS NO READER CLEARED: its JSON is not the
  // engine's (`RestError.unanswered`), so it is the refused stream it is, never
  // a page to reload for a reader. Mutation: read the code whoever wrote the
  // answer, and the gateway's 403 asks for a reload.
  test("a gateway's 403 naming csrf_origin is a refused stream, not a reader cleared", async () => {
    const sent = serve(
      () => new Response(JSON.stringify({ error: "csrf_origin" }), { status: 403 }),
    );
    const refused = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sent).toHaveLength(1);
    expect(refused.stops.map((stop) => stop.code)).toEqual(["refused"]);
  });

  // A PROXY'S PAGE IS NOT THE STREAM, whatever it says. Mutation: read it,
  // and its bytes stop the stream as malformed.
  test("an answer of another type is not the engine's, and is redialled", async () => {
    const sent = serve(
      () => streamAnswer(new TextEncoder().encode("<html>sign in</html>"), "text/html"),
      () => streamAnswer(fedBody().stream),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    expect(sent).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sent).toHaveLength(2);
    expect(w.stops).toEqual([]);
    expect(w.states).toEqual(["connecting", "reconnecting", "live"]);
    w.stream.close();
  });

  // TWO MISSED KEEPALIVES: a connection a proxy dropped without a word never
  // errors, so only the silence tells it. Mutation: arm no stall.
  test("a stream silent for two keepalives is aborted and redialled", async () => {
    const first = fedBody();
    const sent = serve(
      () => streamAnswer(first.stream),
      () => streamAnswer(fedBody().stream),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    first.send([HELLO, keepalive()]);
    await vi.advanceTimersByTimeAsync(BROWSER_STREAM_STALL_MS - 1);
    expect(first.cancelled).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(first.cancelled).toBe(true);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sent).toHaveLength(2);
    w.stream.close();
  });

  // BYTES ARRIVING PROVE THE CONNECTION, a record whole or not: a frame split
  // across a long gap is no stall. Mutation: re-arm on whole records alone.
  test("any chunk re-arms the stall, a record whole or not", async () => {
    const body = fedBody();
    serve(() => streamAnswer(body.stream));
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    body.send([HELLO]);
    const split = encodeRecords([frame(JPEG)]);
    const short = BROWSER_STREAM_STALL_MS - 1_000;
    await vi.advanceTimersByTimeAsync(short);
    body.sendBytes(split.subarray(0, 5));
    await vi.advanceTimersByTimeAsync(short);
    body.sendBytes(split.subarray(5));
    await vi.advanceTimersByTimeAsync(short);
    expect(body.cancelled).toBe(false);
    expect(w.shown.map((r) => r.kind)).toEqual(["frame"]);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(body.cancelled).toBe(true);
    w.stream.close();
  });

  // THE BACKOFF GROWS THROUGH AN OUTAGE, which only a frame or a view ends: a
  // node answering hello and then draining is the same outage. Mutations:
  // reset the backoff on hello; redial draining at once.
  test("draining and failed redial on the backoff, and an outage ends only on a frame or a view", async () => {
    const at: number[] = [];
    const answer =
      (...records: StreamRecord[]) =>
      () => {
        at.push(Date.now());
        return saying(...records);
      };
    serve(
      answer(end("draining")),
      answer(end("failed")),
      answer(end("draining")),
      answer(frame(JPEG), end("failed")),
      answer(end("draining")),
      () => {
        at.push(Date.now());
        return streamAnswer(fedBody().stream);
      },
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(at.slice(1).map((t, i) => t - at[i]!)).toEqual([1_000, 2_000, 4_000, 1_000, 2_000]);
    expect(w.stops).toEqual([]);
    w.stream.close();
  });

  // Mutation: redial `superseded`, and the person's newer stream is fought.
  test("superseded, not_running and no_browser stop for good", async () => {
    for (const [reason, refusal] of [
      ["superseded", undefined],
      ["not_running", { error: "not_running", status: "ended" }],
      [
        "no_browser",
        {
          error: "no_browser",
          outcome: "no_browser",
          reason: "",
          cause: "",
          floor: 153,
          chromium_major: 0,
        },
      ],
    ] as const) {
      const sent = serve(() => saying(end(reason, refusal)));
      const w = watch();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(sent, reason).toHaveLength(1);
      expect(
        w.stops.map((s) => s.code),
        reason,
      ).toEqual([reason === "superseded" ? "superseded" : "ended"]);
      expect(w.states.at(-1)).toBe("closed");
    }
  });

  // AN OUTCOME, NEVER A FAILURE: a 409 before the stream and the end that is
  // its twin name what the panel shows in a stream's place, field for field.
  // Mutation: stop with the RestError.
  test("a 409 or an end naming not_running or no_browser stops with the outcome its body names, never a refusal", async () => {
    const withheld = {
      error: "no_browser",
      outcome: "withheld",
      reason: "playwright_missing",
      cause: "npm_too_old",
      floor: 153,
      chromium_major: 0,
    };
    const outcomes: [string, Record<string, unknown>, BrowserStreamStop["code"]][] = [
      ["replaced", { error: "not_running", status: "replaced" }, "ended"],
      ["ended", { error: "not_running", status: "ended" }, "ended"],
      ["resumed", { error: "not_running", status: "resumed" }, "ended"],
      [
        "awaiting a clarification",
        { error: "not_running", status: "awaiting_clarification" },
        "ended",
      ],
      ["withheld", withheld, "ended"],
      [
        "below the floor",
        {
          ...withheld,
          outcome: "live_view_unavailable",
          reason: "",
          cause: "",
          chromium_major: 150,
        },
        "ended",
      ],
      ["an outcome off the list", { ...withheld, outcome: "frozen" }, "protocol_mismatch"],
    ];
    for (const [what, envelope, code] of outcomes) {
      const answers = {
        "an end": () => saying(end(envelope.error as string, envelope)),
        "a 409": () => engineJson(envelope, 409),
      };
      for (const [how, answer] of Object.entries(answers)) {
        const sent = serve(answer);
        const w = watch();
        await vi.advanceTimersByTimeAsync(60_000);
        expect(sent, `${what}, ${how}`).toHaveLength(1);
        expect(w.stops, `${what}, ${how}`).toEqual([
          code === "ended" ? { code, outcome: envelope } : { code, detail: expect.any(String) },
        ]);
      }
    }
  });

  // THE END'S REFUSAL IS THE REQUEST'S: its status beside its envelope, so a
  // sign-out sends the tab to sign in, a lead removed names the grants that
  // would admit, and the watcher's own seat gone reads as authority, naming
  // the seat. Mutation: build the error without its status.
  test("a refusal at the end of a stream is read as the one before it", async () => {
    serve(() => saying(end("refused", { error: "invalid_token", message: "Sign in." }, 401)));
    const signedOut = watch();
    await vi.advanceTimersByTimeAsync(0);
    expect(signedOut.stops[0]).toMatchObject({ code: "refused" });
    expect(currentSessionNeed()).toBe("sign_in");
    sessionRestored();

    serve(() =>
      saying(end("refused", { error: "unauthorized", reason: "not_lead", grants: ["admin"] }, 403)),
    );
    const removed = watch();
    await vi.advanceTimersByTimeAsync(0);
    const lead = removed.stops[0];
    expect(lead?.code === "refused" && lead.error.refusal).toEqual({
      reason: "not_lead",
      grants: ["admin"],
    });
    expect(currentSessionNeed()).toBeNull();

    serve(() => saying(end("refused", { error: "seat_unavailable", detail: "ana" }, 403)));
    const unseated = watch();
    await vi.advanceTimersByTimeAsync(0);
    const seat = unseated.stops[0];
    expect(seat?.code === "refused" && [seat.error.unauthorized, seat.error.refusal]).toEqual([
      true,
      null,
    ]);
    expect(seat?.code === "refused" && seat.error.detail).toBe("ana");
  });

  // THE ENGINE'S OWN ENDS STOP AS THE PANEL SHOWS THEM: not_running and
  // no_browser as the outcome their refusal names, refused as the refusal
  // before the stream, grants and all. An end's refusal is a map wiregate
  // holds opaque, so the golden holds its keys. Mutation: rename a key of the
  // codec's refusal (`chromium_major`, `status`) and regenerate.
  test("the engine's own ends stop as the panel shows them", async () => {
    const [greeting, ...rest] = GOLDEN.records.map((r) => ({
      head: r.head,
      payload: bytesOf(r.payload),
    }));
    const stopsOn = async (reason: string) => {
      const ended = rest.find((r) => r.head.kind === "end" && r.head.reason === reason)!;
      serve(() => streamAnswer(encodeRecords([greeting!, ended])));
      const w = watch(GOLDEN_JOB.turn_id, GOLDEN_JOB.launch_id);
      await vi.advanceTimersByTimeAsync(0);
      return w.stops;
    };
    expect(await stopsOn("not_running")).toEqual([
      {
        code: "ended",
        outcome: expect.objectContaining({ error: "not_running", status: "replaced" }),
      },
    ]);
    expect(await stopsOn("no_browser")).toEqual([
      {
        code: "ended",
        outcome: expect.objectContaining({
          outcome: "withheld",
          reason: "playwright_missing",
          cause: "npm_too_old",
          floor: 153,
          chromium_major: 0,
        }),
      },
    ]);
    const [refused] = await stopsOn("refused");
    expect(refused?.code === "refused" && [refused.error.status, refused.error.refusal]).toEqual([
      403,
      { reason: "not_lead", grants: ["admin"] },
    ]);
  });

  // A GATEWAY'S 5xx AND A 408 ARE CONDITIONS, redialled on the backoff, and so
  // is a 429 naming no wait or a zero, which is now, never a hint's "do not ask
  // again"; one naming a wait waits its Retry-After, bounded at
  // `RETRY_AFTER_MAX_MS`. Mutations: stop on every status from 400 but 503;
  // stop on a 408; read a 429 as a refusal; give one naming none a wait of its
  // own; read its zero as a hint's; wait its header unbounded.
  test("a gateway's 5xx, a 408 and a 429 naming no wait redial on the backoff, and a 429 waits its Retry-After, bounded", async () => {
    for (const [what, answer] of [
      ["a gateway's 502", () => new Response("<html>Bad gateway</html>", { status: 502 })],
      ["a gateway's 504", () => new Response("", { status: 504 })],
      ["the engine's 500", () => engineJson({ error: "internal" }, 500)],
      ["a 408", () => new Response("", { status: 408 })],
      ["a 429 naming no wait", () => new Response("", { status: 429 })],
      [
        "a 429 naming zero",
        () => new Response("", { status: 429, headers: { "Retry-After": "0" } }),
      ],
    ] as [string, () => Response][]) {
      const sent = serve(answer, () => streamAnswer(fedBody().stream));
      const w = watch();
      await vi.advanceTimersByTimeAsync(999);
      expect(sent, what).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent, what).toHaveLength(2);
      expect(w.stops, what).toEqual([]);
      w.stream.close();
    }
    for (const [after, waited] of [
      ["3", 3_000],
      ["3600", RETRY_AFTER_MAX_MS],
    ] as const) {
      const sent = serve(
        () => new Response("", { status: 429, headers: { "Retry-After": after } }),
        () => streamAnswer(fedBody().stream),
      );
      const w = watch();
      await vi.advanceTimersByTimeAsync(waited - 1);
      expect(sent, `Retry-After: ${after}`).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent, `Retry-After: ${after}`).toHaveLength(2);
      expect(w.stops).toEqual([]);
      w.stream.close();
    }
  });

  // A REFUSAL IS AN ANSWER, and the engine's 503 says when to ask again: its
  // `Retry-After`, read by `retryAfterMs`, and a zero is waiting that will not
  // change it. A proxy's 503 is no word of the engine's.
  // Mutation: dial a 503 on the backoff.
  test("a refusal before the stream stops for good, and a 503 waits for the wait it names", async () => {
    const refused = serve(() =>
      engineJson({ error: "unauthorized", reason: "not_lead", grants: ["admin"] }, 403),
    );
    const lead = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(refused).toHaveLength(1);
    expect(lead.stops.map((s) => s.code)).toEqual(["refused"]);

    const waited = serve(
      () => engineJson({ error: "unavailable" }, 503, { "Retry-After": "3" }),
      () => streamAnswer(fedBody().stream),
    );
    const busy = watch();
    await vi.advanceTimersByTimeAsync(2_999);
    expect(waited).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(waited).toHaveLength(2);
    busy.stream.close();

    const told = serve(() => engineJson({ error: "unavailable" }, 503));
    const stuck = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(told).toHaveLength(1);
    expect(stuck.stops.map((s) => s.code)).toEqual(["refused"]);

    const proxied = serve(
      () => new Response("{}", { status: 503, headers: { "Retry-After": "12" } }),
      () => streamAnswer(fedBody().stream),
    );
    const proxy = watch();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(proxied).toHaveLength(2);
    proxy.stream.close();
  });

  // THE ENGINE'S WAIT IS THE DIAL, whatever the backoff has grown to: after
  // three gateway pages the backoff is eight seconds, and the loop waited
  // that for a node that said two. Mutation: wait the larger of the two and
  // the fifth dial lands at fifteen seconds.
  test("a 503's wait is dialled exactly, not the backoff a run of drops grew", async () => {
    const gateway = () => new Response("<html>Bad gateway</html>", { status: 502 });
    const sent = serve(
      gateway,
      gateway,
      gateway,
      () => engineJson({ error: "unavailable" }, 503, { "Retry-After": "2" }),
      () => streamAnswer(fedBody().stream),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(1_000 + 2_000 + 4_000);
    expect(sent).toHaveLength(4);
    await vi.advanceTimersByTimeAsync(2_000 - 1);
    expect(sent).toHaveLength(4);
    await vi.advanceTimersByTimeAsync(1);
    expect(sent).toHaveLength(5);
    w.stream.close();
  });

  // Mutation: stop on it, and a later engine's end ends the watch for good.
  test("an end this build does not name is read as a closed body, and redialled", async () => {
    const sent = serve(
      () => saying(end("paused")),
      () => streamAnswer(fedBody().stream),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sent).toHaveLength(2);
    expect(w.stops).toEqual([]);
    w.stream.close();
  });

  // A CUT IS A DROPPED CONNECTION: a pace cut writes no record. Mutation: call
  // a body that ends inside a record malformed.
  test("a body that ends inside a record is a dropped connection, never a malformed stream", async () => {
    const whole = encodeRecords([HELLO, frame(JPEG)]);
    const sent = serve(
      () => streamAnswer(whole.subarray(0, whole.length - 3)),
      () => streamAnswer(fedBody().stream),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(sent).toHaveLength(2);
    expect(w.stops).toEqual([]);
    w.stream.close();
  });

  // A LATER STREAM'S SHAPE IS NOT READ SHORT OF WHAT IT SAYS, nor dialled
  // again: the panel asks for a reload. Mutation: ignore `v`.
  test("a hello of a later version stops the stream for good, asking for a reload", async () => {
    const sent = serve(() =>
      streamAnswer(encodeRecords([hello(TURN, LAUNCH, { v: BROWSER_STREAM_VERSION + 1 })])),
    );
    const w = watch();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sent).toHaveLength(1);
    expect(w.stops.map((s) => s.code)).toEqual(["protocol_mismatch"]);
  });

  // FRAMES AND VIEWS REACH THE PANEL AS THEY COME, a refused view among them,
  // and nothing else does.
  test("hands on its frames and views, and nothing else", async () => {
    const body = fedBody();
    serve(() => streamAnswer(body.stream));
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    body.send([HELLO, view(READY), keepalive(), frame(JPEG), view({ ...READY, tabs: null })]);
    await vi.advanceTimersByTimeAsync(0);
    expect(w.shown.map((r) => (r.kind === "view" ? `view ${r.readable}` : r.kind))).toEqual([
      "view true",
      "frame",
      "view false",
    ]);
    w.stream.close();
  });

  // A BODY NOBODY READS HOLDS THE ENGINE'S WRITER. Mutation: leave the body
  // open on close.
  test("close aborts the connection and dials nothing more", async () => {
    const body = fedBody();
    const sent = serve(() => streamAnswer(body.stream));
    const w = watch();
    await vi.advanceTimersByTimeAsync(0);
    body.send([HELLO]);
    await vi.advanceTimersByTimeAsync(0);
    w.stream.close();
    await vi.advanceTimersByTimeAsync(0);
    expect(body.cancelled).toBe(true);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(sent).toHaveLength(1);
    expect(w.states.at(-1)).toBe("closed");
    expect(w.stops).toEqual([]);
  });
});
