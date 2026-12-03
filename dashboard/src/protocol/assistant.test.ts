/**
 * The assistant's transport: its routes, and a turn's stream as the engine
 * serves it.
 *
 * THE STREAM IS THE ENGINE'S OWN GOLDEN (`internal/assistant/wire/testdata/
 * frames.sse`), served through a stubbed `fetch` in chunks cut anywhere, so a
 * resume, a stall and a refusal are each exercised over bytes the engine's
 * encoder wrote rather than a fixture typed to agree with this client.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, test, vi } from "vitest";
import { eventually } from "~/test/settle.ts";

import { repoRoot } from "~/test/engineFiles.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { ASSISTANT_PROTOCOL_VERSION } from "~/contract/assistant.ts";
import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";

/** A protocol version this build does not speak. */
const OTHER_VERSION = ASSISTANT_PROTOCOL_VERSION + 1;
import {
  call,
  conversationFile,
  exportFile,
  isAssistantPath,
  openTurnStream,
  versioned,
  type StreamStop,
} from "./assistant.ts";
import type { AssistantNarrowFrame } from "./assistantWire.ts";
import { RestError } from "./rest.ts";

const GOLDEN = readFileSync(
  join(repoRoot(), "internal/assistant/wire/testdata/frames.sse"),
  "utf8",
);
/** The golden's first turn, the events of one stream. */
const FIRST = GOLDEN.split("\n\n")
  .filter((block) => block.includes("3db96f52-a891-5953-9735-0ae522cf6347."))
  .map((block) => `${block}\n\n`);

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

/** A body that hands over `chunks` one read at a time, then ends or hangs. */
function body(chunks: string[], end: "close" | "hang" = "close"): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  let at = 0;
  return new ReadableStream({
    pull(controller) {
      if (at < chunks.length) {
        controller.enqueue(encoder.encode(chunks[at++]!));
        return;
      }
      if (end === "close") controller.close();
      return new Promise(() => {});
    },
  });
}

const sse = (stream: ReadableStream<Uint8Array>) =>
  new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });

/** Every request sent, and a fetch answering each in turn from `answers`. */
function serve(...answers: ((init: RequestInit) => Response | Promise<Response>)[]) {
  const sent: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      sent.push({ url, init });
      const answer = answers[Math.min(sent.length - 1, answers.length - 1)]!;
      return answer(init);
    }),
  );
  return sent;
}

/** Open a stream and collect what it reports until it closes. */
function watch(url: string, lastEventId?: string, stallMs = 60_000) {
  const frames: AssistantNarrowFrame[] = [];
  const states: string[] = [];
  const stops: StreamStop[] = [];
  let closed!: () => void;
  const ended = new Promise<void>((resolve) => {
    closed = resolve;
  });
  const stream = openTurnStream(
    url,
    {
      frame: (f) => frames.push(f),
      state: (s) => {
        states.push(s);
        if (s === "closed") closed();
      },
      stop: (r) => stops.push(r),
    },
    { lastEventId, stallMs, backoffMs: 5, maxBackoffMs: 10 },
  );
  return { frames, states, stops, ended, stream };
}

const URL_ = "/assistant/conversations/c1/stream?turn=3db96f52-a891-5953-9735-0ae522cf6347";

describe("a turn's stream", () => {
  test("reads every frame once, cut anywhere, and closes when the turn is done", async () => {
    const text = FIRST.join("");
    const pieces: string[] = [];
    for (let i = 0; i < text.length; i += 37) pieces.push(text.slice(i, i + 37));
    const sent = serve(() => sse(body(pieces)));
    const w = watch(URL_);
    await w.ended;
    expect(w.frames.map((f) => f.seq)).toEqual(FIRST.map((_, i) => i + 1));
    expect(w.states).toEqual(["connecting", "live", "closed"]);
    expect(w.stops).toEqual([]);
    // THE SESSION COOKIE AND NOTHING ELSE, and no cache in front of it.
    expect(sent[0]!.init.credentials).toBe("same-origin");
    expect(sent[0]!.init.cache).toBe("no-store");
    expect(new Headers(sent[0]!.init.headers).get("Last-Event-ID")).toBeNull();
  });

  // A RESUME ASKS FOR WHAT IT MISSED: the connection dropped after the fifth
  // frame, and the next dial names it, so the engine replays only the rest.
  test("a dropped connection is dialled again from the last frame it read", async () => {
    const sent = serve(
      () => sse(body(FIRST.slice(0, 5))),
      () => sse(body(FIRST.slice(5))),
    );
    const w = watch(URL_);
    await w.ended;
    expect(w.frames.map((f) => f.seq)).toEqual(FIRST.map((_, i) => i + 1));
    expect(w.states).toContain("reconnecting");
    expect(new Headers(sent[1]!.init.headers).get("Last-Event-ID")).toBe(
      "3db96f52-a891-5953-9735-0ae522cf6347.5",
    );
  });

  test("a stream the caller already holds part of resumes from the frame it names", async () => {
    const sent = serve(() => sse(body(FIRST.slice(3))));
    const w = watch(URL_, "3db96f52-a891-5953-9735-0ae522cf6347.3");
    await w.ended;
    expect(new Headers(sent[0]!.init.headers).get("Last-Event-ID")).toBe(
      "3db96f52-a891-5953-9735-0ae522cf6347.3",
    );
  });

  // A QUIET STREAM IS STALLED after two missed keepalives: a connection a
  // proxy silently dropped never errors, it just stops, and only a timer can
  // tell it from a long tool call.
  test("a stream that goes quiet past its keepalives is dialled again", async () => {
    const sent = serve(
      () => sse(body(FIRST.slice(0, 2), "hang")),
      () => sse(body(FIRST.slice(2))),
    );
    const w = watch(URL_, undefined, 30);
    await w.ended;
    expect(sent).toHaveLength(2);
    expect(new Headers(sent[1]!.init.headers).get("Last-Event-ID")).toBe(
      "3db96f52-a891-5953-9735-0ae522cf6347.2",
    );
    expect(w.frames).toHaveLength(FIRST.length);
  });

  test("a frame of another protocol version stops the stream for good", async () => {
    const other = FIRST[0]!.replace(`"v":${ASSISTANT_PROTOCOL_VERSION}`, `"v":${OTHER_VERSION}`);
    const sent = serve(() => sse(body([other, ...FIRST.slice(1)])));
    const w = watch(URL_);
    await w.ended;
    expect(w.stops).toEqual([{ code: "protocol_mismatch", version: OTHER_VERSION }]);
    expect(w.frames).toEqual([]);
    expect(sent).toHaveLength(1);
  });

  // A FAULT ENDS THE CONNECTION TOO, not only the reading: a body left open
  // and unread holds the engine's handler on a write until the tab closes.
  test("a stream stopped by a fault aborts its connection", async () => {
    const other = FIRST[0]!.replace(`"v":${ASSISTANT_PROTOCOL_VERSION}`, `"v":${OTHER_VERSION}`);
    const sent = serve(() => sse(body([other], "hang")));
    const w = watch(URL_);
    await w.ended;
    expect(w.stops[0]?.code).toBe("protocol_mismatch");
    expect(sent[0]!.init.signal?.aborted).toBe(true);
  });

  // A LONG OUTAGE HOLDS NOTHING: each reconnect's wait and each attempt let go
  // of the stream's own signal, the one that outlives every dial, so
  // listeners do not pile up on it per reconnect.
  test("reconnecting leaves no listener behind on the stream's signal", async () => {
    const added = vi.spyOn(AbortSignal.prototype, "addEventListener");
    const removed = vi.spyOn(AbortSignal.prototype, "removeEventListener");
    serve(
      () => new Response("{}", { status: 503 }),
      () => new Response("{}", { status: 503 }),
      () => new Response("{}", { status: 503 }),
      () => sse(body(FIRST)),
    );
    const w = watch(URL_);
    await w.ended;
    const adds = new Map<AbortSignal, number>();
    const held = new Map<AbortSignal, number>();
    const count = (spy: typeof added, by: number) =>
      spy.mock.calls.forEach(([type], i) => {
        if (type !== "abort") return;
        const signal = spy.mock.contexts[i] as AbortSignal;
        if (by > 0) adds.set(signal, (adds.get(signal) ?? 0) + 1);
        held.set(signal, (held.get(signal) ?? 0) + by);
      });
    count(added, 1);
    count(removed, -1);
    added.mockRestore();
    removed.mockRestore();
    // The stream's own signal is the one every dial and every wait listens on.
    const [outer, dials] = [...adds].sort((a, b) => b[1] - a[1])[0]!;
    expect(dials).toBeGreaterThanOrEqual(7);
    expect(held.get(outer)).toBe(0);
  });

  // A BUSY ENGINE IS WAITED OUT, NOT A FAULT: a `429 assistant_busy` on the
  // stream is dialled again after the Retry-After it names, not after the
  // backoff, and the stream is not stopped. Mutation: dial on the backoff
  // and the second dial comes milliseconds after the first.
  // ON THE CASE'S CLOCK, which only the case moves: the dial again comes as
  // the second the engine named ends, and not inside it.
  // Mutation: dial a busy stream again on the backoff alone, and it is
  // dialled inside the engine's second.
  test("a busy stream is dialled again after the wait the engine named", async () => {
    vi.useFakeTimers();
    const sent = serve(
      () =>
        new Response(JSON.stringify({ error: "assistant_busy" }), {
          status: 429,
          headers: { ...ENGINE_HEADERS, "Content-Type": "application/json", "Retry-After": "1" },
        }),
      () => sse(body(FIRST)),
    );
    const w = watch(URL_);
    await vi.advanceTimersByTimeAsync(999);
    expect(sent, "not inside the engine's second").toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(sent, "as it ends").toHaveLength(2);
    await w.ended;
    expect(w.stops).toEqual([]);
    expect(w.frames).toHaveLength(FIRST.length);
  });

  // A 429'S WAIT IS BOUNDED AT `RETRY_AFTER_MAX_MS`, as the engine's hint is:
  // a proxy's header can name a month, and a timer past 2^31-1 ms fires at
  // once, a redial loop with no backoff at all.
  // Mutation: wait the header unbounded, and the hour is waited out.
  test("a 429's wait is bounded at thirty seconds", async () => {
    vi.useFakeTimers();
    const busy = (after: string, headers: Record<string, string>) => () =>
      new Response(JSON.stringify({ error: "assistant_busy" }), {
        status: 429,
        headers: { ...headers, "Content-Type": "application/json", "Retry-After": after },
      });
    for (const [what, answer, waited] of [
      ["the engine's", busy("20", ENGINE_HEADERS), 20_000],
      ["a proxy's", busy("3600", {}), RETRY_AFTER_MAX_MS],
    ] as const) {
      const sent = serve(answer, () => sse(body(FIRST)));
      const w = watch(URL_);
      await vi.advanceTimersByTimeAsync(waited - 1);
      expect(sent, what).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent, what).toHaveLength(2);
      await w.ended;
      expect(w.stops, what).toEqual([]);
    }
  });

  // A 429 NAMING NO WAIT IS A PROXY'S, since the engine's always names one, and
  // a zero is now, never a hint's "do not ask again": each is dialled again on
  // the backoff alone, neither held past it nor taken for a refusal.
  // Mutations: give one naming none a wait of its own; read its zero as a
  // hint's, which stops the stream.
  test("a 429 naming no wait, or a zero, is dialled again on the backoff", async () => {
    vi.useFakeTimers();
    for (const [what, headers] of [
      ["naming none", {}],
      ["naming zero", { "Retry-After": "0" }],
    ] as const) {
      const sent = serve(
        () =>
          new Response("{}", {
            status: 429,
            headers: { "Content-Type": "application/json", ...headers },
          }),
        () => sse(body(FIRST)),
      );
      const w = watch(URL_);
      await vi.advanceTimersByTimeAsync(4);
      expect(sent, what).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent, what).toHaveLength(2);
      await w.ended;
      expect(w.stops, what).toEqual([]);
    }
  });

  // AN ENGINE'S 503 IS READ BY `retryAfterMs` (`retry.ts`): a hint of zero is
  // the engine saying waiting will not change the answer, so the stream stops
  // with its refusal rather than redialling it for as long as the drawer is
  // open; a hint is waited out, bounded; and a proxy's 503, whose header is
  // not the engine's word, keeps the backoff. Mutation: read a 503's wait off
  // `retryAfterSeconds` again, and the zero is redialled while the proxy's
  // waits out its header.
  describe("a 503", () => {
    const engines =
      (headers: Record<string, string> = {}) =>
      () =>
        new Response(JSON.stringify({ error: "unavailable" }), {
          status: 503,
          headers: { ...ENGINE_HEADERS, "Content-Type": "application/json", ...headers },
        });

    test("the engine's naming no wait stops the stream with its refusal", async () => {
      const sent = serve(engines(), () => sse(body(FIRST)));
      const w = watch(URL_);
      await w.ended;
      expect(sent).toHaveLength(1);
      const stop = w.stops[0];
      expect(stop?.code).toBe("refused");
      expect(stop?.code === "refused" && stop.error.retryHint).toBe(0);
    });

    test("the engine's naming a wait is dialled after it, bounded", async () => {
      vi.useFakeTimers();
      const sent = serve(engines({ "Retry-After": "120" }), () => sse(body(FIRST)));
      const w = watch(URL_);
      await vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS - 1);
      expect(sent).toHaveLength(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent).toHaveLength(2);
      await w.ended;
      expect(w.stops).toEqual([]);
      expect(w.frames).toHaveLength(FIRST.length);
    });

    // THE ENGINE'S WAIT IS THE DIAL, whatever the backoff has grown to: a
    // drop grew it to fifteen seconds, and the stream waited that for a node
    // that said two. Mutation: wait the larger of the two and the third dial
    // lands thirteen seconds late.
    test("the engine's wait is dialled exactly, not the backoff a drop grew", async () => {
      vi.useFakeTimers();
      const sent = serve(
        () => {
          throw new TypeError("Failed to fetch");
        },
        engines({ "Retry-After": "2" }),
        () => sse(body(FIRST)),
      );
      openTurnStream(
        URL_,
        { frame: () => {}, state: () => {}, stop: () => {} },
        { backoffMs: 8_000, maxBackoffMs: 15_000 },
      );
      await vi.advanceTimersByTimeAsync(8_000);
      expect(sent).toHaveLength(2);
      await vi.advanceTimersByTimeAsync(2_000 - 1);
      expect(sent).toHaveLength(2);
      await vi.advanceTimersByTimeAsync(1);
      expect(sent).toHaveLength(3);
    });

    test("a proxy's keeps the backoff, whatever wait it names", async () => {
      vi.useFakeTimers();
      const sent = serve(
        () => new Response("{}", { status: 503, headers: { "Retry-After": "12" } }),
        () => sse(body(FIRST)),
      );
      const w = watch(URL_);
      await vi.advanceTimersByTimeAsync(5);
      expect(sent).toHaveLength(2);
      await w.ended;
      expect(w.stops).toEqual([]);
    });
  });

  test("a refusal stops it with the engine's own answer; a 5xx is dialled again", async () => {
    const refused = serve(
      () =>
        new Response(JSON.stringify({ error: "not_found", detail: "no such turn" }), {
          status: 404,
          headers: { "Content-Type": "application/json" },
        }),
    );
    const w = watch(URL_);
    await w.ended;
    expect(refused).toHaveLength(1);
    const stop = w.stops[0];
    expect(stop?.code).toBe("refused");
    expect(stop?.code === "refused" && stop.error).toBeInstanceOf(RestError);

    const retried = serve(
      () => new Response("{}", { status: 503, headers: { "Retry-After": "1" } }),
      () => sse(body(FIRST)),
    );
    const again = watch(URL_);
    await again.ended;
    expect(retried).toHaveLength(2);
    expect(again.stops).toEqual([]);
  });

  // A PARKED TURN REOPENED AT ITS LAST FRAME: the engine answers 204, the
  // event-stream answer that says nothing follows. Mutation: read the 204 as
  // an unreadable answer (or an empty stream) and it is dialled again.
  test("a 204 ends the stream, and nothing is dialled again", async () => {
    const sent = serve(() => new Response(null, { status: 204 }));
    const w = watch(URL_, "3db96f52-a891-5953-9735-0ae522cf6347.21");
    await w.ended;
    expect(sent).toHaveLength(1);
    expect(w.stops).toEqual([]);
    expect(w.states).toEqual(["connecting", "closed"]);
  });

  // THE ENGINE'S WORD THAT NOTHING FOLLOWS is told to the caller, which reads
  // it as the turn being where its last frame left it: a 204, or a segment
  // read to its done. A close of the caller's own and a refusal are no such
  // word. Mutation: tell `ended` from every close, and the closed and the
  // refused streams say it too.
  test("a stream says it ended on the engine's word after a 204 or a done segment, and never on a close or a refusal", async () => {
    const endings = async (answer: () => Response, close = false) => {
      serve(answer);
      let told = 0;
      let closed!: () => void;
      const over = new Promise<void>((resolve) => {
        closed = resolve;
      });
      const frames: AssistantNarrowFrame[] = [];
      const stream = openTurnStream(
        URL_,
        {
          frame: (f) => frames.push(f),
          state: (s) => {
            if (s === "closed") closed();
          },
          stop: () => {},
          ended: () => {
            told += 1;
          },
        },
        { backoffMs: 5, maxBackoffMs: 10 },
      );
      if (close) {
        await eventually(() => expect(frames).toHaveLength(1));
        stream.close();
      }
      await over;
      return told;
    };
    expect(await endings(() => new Response(null, { status: 204 })), "a 204").toBe(1);
    expect(await endings(() => sse(body(FIRST))), "a done segment").toBe(1);
    expect(await endings(() => sse(body(FIRST.slice(0, 1), "hang")), true), "closed").toBe(0);
    const refused = () =>
      new Response(JSON.stringify({ error: "not_found" }), {
        status: 404,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    expect(await endings(refused), "refused").toBe(0);
  });

  // ANSWERED IS NOT PROGRESS: a connection the engine answers and closes with
  // nothing new is the same outage, so the backoff grows and the outage keeps
  // the instant it began (which is what the drawer's "Try again" measures).
  // The dials are timed on the case's clock, so each wait is the backoff's own.
  // Mutation: reset the backoff on the status line, and every dial comes at
  // the first step, as the drawer's loop of 22 requests a minute did.
  test("connections answered with nothing back off as one outage", async () => {
    vi.useFakeTimers();
    const at: number[] = [];
    const empty = () => {
      at.push(Date.now());
      return sse(body([]));
    };
    serve(empty, empty, empty, empty, () => sse(body(FIRST)));
    const since: (number | null)[] = [];
    let closed!: () => void;
    const ended = new Promise<void>((resolve) => {
      closed = resolve;
    });
    openTurnStream(
      URL_,
      {
        frame: () => {},
        state: (state, outage) => {
          if (state === "reconnecting") since.push(outage);
          if (state === "closed") closed();
        },
        stop: () => {},
      },
      { backoffMs: 20, maxBackoffMs: 1_000 },
    );
    await vi.advanceTimersByTimeAsync(20 + 40 + 80 + 160);
    await ended;
    const gaps = at.slice(1).map((t, i) => t - at[i]!);
    expect(gaps).toEqual([20, 40, 80]);
    expect(new Set(since).size).toBe(1);
    expect(since[0]).not.toBeNull();
  });

  test("closing it ends the read and dials nothing more", async () => {
    const sent = serve(() => sse(body(FIRST.slice(0, 1), "hang")));
    const w = watch(URL_);
    await eventually(() => expect(w.frames).toHaveLength(1));
    w.stream.close();
    await w.ended;
    expect(sent).toHaveLength(1);
  });

  test("a stream address that is not the assistant's is never dialled", async () => {
    const sent = serve(() => sse(body(FIRST)));
    const w = watch("https://elsewhere.example/assistant/x");
    await w.ended;
    expect(sent).toHaveLength(0);
    expect(w.stops[0]?.code).toBe("invalid_path");
  });
});

describe("the assistant's own paths", () => {
  test("only a path under /assistant/ on this origin is followed", () => {
    expect(isAssistantPath("/assistant/cards/c1/export.csv")).toBe(true);
    expect(isAssistantPath("/assistant/conversations/c1/stream?turn=t")).toBe(true);
    for (const refused of [
      "//evil.example/assistant/x",
      "https://evil.example/assistant/x",
      "/assistant/../operator/act/x",
      "/assistant/./x",
      "/assistant/x\\y",
      "/assistant/x\ny",
      "/worklet/items",
      "assistant/x",
    ]) {
      expect(isAssistantPath(refused), refused).toBe(false);
    }
  });

  test("an export is read from its card's own path and refused anywhere else", async () => {
    const sent = serve(() => new Response("a,b\n", { status: 200 }));
    await exportFile("/assistant/cards/c1/export.csv");
    expect(sent[0]!.url.endsWith("/assistant/cards/c1/export.csv")).toBe(true);
    // REFUSED HERE, before any request: status 0, and no code, which is the
    // engine's to write. Mutation: name it `invalid_body`, the engine's own
    // code for a body it refused, and this refusal carries it.
    await expect(exportFile("/operator/act/x")).rejects.toBeInstanceOf(RestError);
    await expect(exportFile("/operator/act/x")).rejects.toMatchObject({ status: 0, code: "" });
    expect(sent).toHaveLength(1);
  });

  test("a conversation file whose reference is no id is refused before any request, naming no code", async () => {
    const sent = serve(() => new Response("bytes", { status: 200 }));
    await expect(conversationFile({ conversation_id: "../x", file_id: "y" })).rejects.toMatchObject(
      { status: 0, code: "" },
    );
    expect(sent).toHaveLength(0);
  });
});

describe("a route", () => {
  test("is sent at its table's path with the id encoded, its version and its operation key", async () => {
    const sent = serve(
      () =>
        new Response(JSON.stringify({ turn_id: "t", stream_url: "/assistant/x", after_seq: 0 }), {
          status: 202,
          headers: { "Content-Type": "application/json" },
        }),
    );
    const accepted = await call(
      "POST /assistant/conversations/{id}/turns",
      { ...versioned, input: { text: "hi" }, page_context: null },
      { id: "c/1", opKey: "op-1" },
    );
    expect(accepted.turn_id).toBe("t");
    expect(sent[0]!.url.endsWith("/assistant/conversations/c%2F1/turns")).toBe(true);
    expect(sent[0]!.init.method).toBe("POST");
    const headers = new Headers(sent[0]!.init.headers);
    expect(headers.get("Idempotency-Key")).toBe("op-1");
    expect(headers.get("Content-Type")).toBe("application/json");
    expect(JSON.parse(String(sent[0]!.init.body))).toEqual({
      protocol_version: ASSISTANT_PROTOCOL_VERSION,
      input: { text: "hi" },
      page_context: null,
    });
  });

  test("an attachment is sent as its own bytes, typed by the file, named in the query", async () => {
    const stored = {
      file: {
        file_id: "f",
        name: "shot.png",
        media_type: "image/png",
        size: 3,
        download: "/assistant/x",
      },
    };
    const sent = serve(
      () =>
        new Response(JSON.stringify(stored), {
          status: 201,
          headers: { "Content-Type": "application/json" },
        }),
    );
    const image = new File([new Uint8Array([1, 2, 3])], "shot.png", { type: "image/png" });
    const answer = await call("POST /assistant/conversations/{id}/files", image, {
      id: "c1",
      query: { name: "shot.png" },
      opKey: "op-2",
    });
    expect(answer).toEqual(stored);
    expect(sent[0]!.url).toMatch(/\/assistant\/conversations\/c1\/files\?name=shot\.png$/);
    const headers = new Headers(sent[0]!.init.headers);
    expect(headers.get("Content-Type")).toBe("image/png");
    expect(headers.get("Idempotency-Key")).toBe("op-2");
    expect(sent[0]!.init.body).toBe(image);
  });

  test("a route that names an id refuses to be sent without one", async () => {
    await expect(call("GET /assistant/conversations/{id}", null, {})).rejects.toBeInstanceOf(
      TypeError,
    );
  });
});
