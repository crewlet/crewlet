/**
 * A seat's browser's frames stream, read record by record
 * (`GET /executors/{turn_id}/browser/frames`): the reader of the records the
 * engine's codec writes (`internal/api/browserapi`), and the loop that keeps
 * one stream open for a panel until something ends it for good.
 *
 * # The records
 *
 * Each is a four-byte big-endian head length, the head (a JSON object with a
 * string `kind` and a whole `bytes`), then `bytes` of payload. [BrowserRecords]
 * holds one record and the rest of the chunk it came in, never more: a head's
 * length past the bound fails before any of it is held, a frame's payload is
 * the chunk views that hold it, and a kind this build does not name is
 * counted off as it arrives. The `hello` comes first, once, for the job
 * asked, and bounds every frame after it; a frame is held to that bound, to
 * its metadata and to the box's viewport, and handed on without a batch tag
 * this build cannot read; a view this build cannot read ([readableView]) is
 * handed on refused, for its reader to keep the last.
 * Nothing here relies on the order of views and frames. A stream this build
 * cannot read is final ([BrowserStreamFault]): a redial meets the same bytes,
 * and every redial is a watch the engine audits.
 *
 * # The loop
 *
 * [openBrowserStream] dials only by a request that names its reader, and
 * stops `unlearned` rather than dial one that would name nobody. It redials a
 * dropped connection, a body that ends without an end, a stall
 * ([BROWSER_STREAM_STALL_MS]), an end of `draining`, `failed` or one this
 * build does not name, a 5xx but the engine's 503, a 408, and an answer that
 * is not the stream, on a backoff only a frame or a view resets; it waits out
 * the engine's 503 as `retryAfterMs` reads its hint (`retry.ts`) and a 429's
 * `Retry-After`, both bounded at `RETRY_AFTER_MAX_MS`. It stops for good on
 * everything else, telling why
 * ([BrowserStreamStop]): a `409` or an end naming `not_running` or
 * `no_browser` is the outcome it names, never a failure. Every way out ends
 * the connection.
 *
 * NOT EXPORTED FROM THE BARREL (`index.ts`): its one reader is the dashboard's
 * panel, and the e2e replay that loads the barrel reads no browser stream.
 */

// RELATIVE, as every contract import in this directory is: protocol/ is also
// built alone as protocol.js, where the `~` alias does not exist.
import {
  BROWSER_DIALOG_TYPES,
  BROWSER_FRAME_MAX_HEIGHT,
  BROWSER_FRAME_MAX_WIDTH,
  BROWSER_MAX_FRAME_BYTES,
  BROWSER_STREAM_ENDS,
  BROWSER_STREAM_HEAD_MAX_BYTES,
  BROWSER_STREAM_KEEPALIVE_SECONDS,
  BROWSER_STREAM_KINDS,
  BROWSER_STREAM_TYPE,
  BROWSER_STREAM_VERSION,
} from "../contract/browser.ts";
import { READER_HEADER } from "../contract/identity.ts";
import { readableAnswer, readableUnwatchable } from "./browserAnswer.ts";
import { isAbort, openStream, pathSegment, RestError, streamRefusal } from "./rest.ts";
import { retryAfterMs, throttledWaitMs } from "./retry.ts";
import { readerHeaders } from "./signin.ts";
import type {
  BrowserBatchTag,
  BrowserStreamEnd,
  BrowserStreamEndHead,
  BrowserStreamFrameHead,
  BrowserStreamHello,
  BrowserStreamKeepaliveHead,
  BrowserStreamViewHead,
  BrowserUnwatchable,
  BrowserView,
} from "./types.ts";

/**
 * How long a stream may stay silent before it is judged stalled, in ms: two of
 * the keepalives the engine writes into a quiet one, so one lost to a slow
 * proxy is not a stall, and any chunk re-arms it.
 */
export const BROWSER_STREAM_STALL_MS = 2 * BROWSER_STREAM_KEEPALIVE_SECONDS * 1000;

/** One record as [BrowserRecords] reads it. */
export type BrowserStreamRecord =
  | { kind: "hello"; head: BrowserStreamHello }
  /** A frame: its metadata, and its JPEG as the chunk views that hold it. */
  | { kind: "frame"; head: BrowserStreamFrameHead; parts: Uint8Array[] }
  /** A view as it came, and whether [readableView] reads it. */
  | { kind: "view"; head: BrowserStreamViewHead; readable: boolean }
  | { kind: "keepalive"; head: BrowserStreamKeepaliveHead }
  | { kind: "end"; head: BrowserStreamEndHead }
  /** An end this build does not name, read as a body that closed without one. */
  | { kind: "closed" };

/** What a panel is handed of a stream: its frames and its views. */
export type BrowserStreamShown = Extract<BrowserStreamRecord, { kind: "frame" | "view" }>;

/** Where a stream stands: dialling, open, dialling again, or none open. */
export type BrowserStreamState = "connecting" | "live" | "reconnecting" | "closed";

/**
 * Why a stream stopped for good. Every kind but `halted` is the loop's own;
 * `halted` is its person's, set by whoever closed it for them
 * (`lib/useBrowserStream.ts`): their Stop watching, or a panel that opened
 * stopped because the device asks for less motion.
 */
export type BrowserStreamStop =
  /** The person opened a newer stream of the job elsewhere. */
  | { code: "superseded" }
  /** A `409` or an end naming the outcome the panel shows in its place. */
  | { code: "ended"; outcome: BrowserUnwatchable }
  /** Any other refusal, as the request before the stream would have met it. */
  | { code: "refused"; error: RestError }
  /** A stream this build cannot read. */
  | { code: "malformed"; detail: string }
  /** A later version of the stream, or an outcome this build cannot word. */
  | { code: "protocol_mismatch"; detail: string }
  /** The tab has not recorded who is signed in, so no request names its reader. */
  | { code: "unlearned" }
  | { code: "halted"; motion: boolean };

/** A stream this build cannot read: final, since a redial meets the same bytes. */
export class BrowserStreamFault extends Error {
  readonly stop: Extract<BrowserStreamStop, { code: "malformed" | "protocol_mismatch" }>;

  constructor(stop: Extract<BrowserStreamStop, { code: "malformed" | "protocol_mismatch" }>) {
    super(stop.detail);
    this.name = "BrowserStreamFault";
    this.stop = stop;
  }
}

/** A record's head as read: a JSON object with a string kind and a whole byte count. */
type Head = Record<string, unknown> & { kind: string; bytes: number };

function isObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Whether value is a whole number from `least` to `most`. */
function whole(value: unknown, least: number, most = Number.MAX_SAFE_INTEGER): value is number {
  return Number.isSafeInteger(value) && (value as number) >= least && (value as number) <= most;
}

function listed<T extends string>(list: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (list as readonly string[]).includes(value);
}

const malformed = (detail: string) => new BrowserStreamFault({ code: "malformed", detail });

/**
 * Whether view, a stream's view, can be read: an object, readable as the
 * query's answer is (`browserAnswer.ts`), with its tabs a list, its dialogs a
 * list of objects each of a type on its list, and its file chooser and select
 * each an object or null.
 */
export function readableView(view: unknown): view is BrowserView {
  return (
    isObject(view) &&
    readableAnswer(view as unknown as BrowserView) &&
    Array.isArray(view.tabs) &&
    Array.isArray(view.dialogs) &&
    view.dialogs.every((d) => isObject(d) && listed(BROWSER_DIALOG_TYPES, d.type)) &&
    (view.file_chooser === null || isObject(view.file_chooser)) &&
    (view.select === null || isObject(view.select))
  );
}

/**
 * Whether tag, a frame's batch tag, can be read: an epoch, the batches it
 * lists and the box's milliseconds, each a whole number.
 */
function readableTag(tag: unknown): tag is BrowserBatchTag {
  return (
    isObject(tag) &&
    whole(tag.epoch, 1) &&
    Array.isArray(tag.seqs) &&
    tag.seqs.every((seq) => whole(seq, 1)) &&
    whole(tag.box_ms, 0)
  );
}

/**
 * A stream's records, read as its chunks arrive: [push] each chunk, then take
 * every whole record [next] has. It throws [BrowserStreamFault] for a stream
 * this build cannot read.
 */
export class BrowserRecords {
  private readonly chunks: Uint8Array[] = [];
  /** How far into the first chunk the next byte is. */
  private at = 0;
  private held = 0;
  /** Payload of a kind this build does not name, still to be counted off. */
  private skipping = 0;
  /** The frame whose payload is awaited. */
  private frame: BrowserStreamFrameHead | null = null;
  private greeted = false;
  /** The largest frame this stream may carry: the hello's bound, or the contract's below it. */
  private frameBound = BROWSER_MAX_FRAME_BYTES;
  private readonly decoder = new TextDecoder("utf-8", { fatal: true });

  /** turnId and launchId are the job the stream was asked for, which its hello must name. */
  constructor(
    private readonly turnId: string,
    private readonly launchId: string,
  ) {}

  /** How many bytes the reader holds: at most a record and the rest of its last chunk. */
  get holding(): number {
    return this.held;
  }

  push(chunk: Uint8Array): void {
    if (chunk.byteLength === 0) return;
    this.chunks.push(chunk);
    this.held += chunk.byteLength;
  }

  /** The next whole record, or null until more of the body arrives. */
  next(): BrowserStreamRecord | null {
    for (;;) {
      if (this.skipping > 0) {
        const n = Math.min(this.skipping, this.held);
        this.take(n, false);
        this.skipping -= n;
        if (this.skipping > 0) return null;
      }
      if (this.frame !== null) {
        if (this.held < this.frame.bytes) return null;
        const head = this.frame;
        this.frame = null;
        return { kind: "frame", head, parts: this.take(head.bytes, true) };
      }
      if (this.held < 4) return null;
      const size = this.peekLength();
      // FAILED AS SOON AS ITS LENGTH IS READ, before any of it is held.
      if (size > BROWSER_STREAM_HEAD_MAX_BYTES) {
        throw malformed(`a record's head is ${size} bytes, past ${BROWSER_STREAM_HEAD_MAX_BYTES}`);
      }
      if (this.held < 4 + size) return null;
      this.take(4, false);
      const record = this.read(this.head(this.take(size, true)));
      if (record !== null) return record;
    }
  }

  /** The record head describes, or null where its payload is still to come. */
  private read(head: Head): BrowserStreamRecord | null {
    if (!this.greeted && head.kind !== "hello") {
      throw malformed(`a ${head.kind} record came before the hello`);
    }
    if (!listed(BROWSER_STREAM_KINDS, head.kind)) {
      // COUNTED OFF, NEVER HELD: a kind a later engine writes.
      this.skipping = head.bytes;
      return null;
    }
    if (head.kind !== "frame" && head.bytes !== 0) {
      throw malformed(`a ${head.kind} record carries ${head.bytes} bytes, where it carries none`);
    }
    switch (head.kind) {
      case "hello":
        return this.hello(head);
      case "frame":
        this.frame = this.frameHead(head);
        return null;
      case "view":
        return {
          kind: "view",
          head: head as unknown as BrowserStreamViewHead,
          readable: readableView(head.view),
        };
      case "keepalive":
        return { kind: "keepalive", head: head as unknown as BrowserStreamKeepaliveHead };
      case "end":
        return this.end(head);
    }
  }

  private hello(head: Head): BrowserStreamRecord {
    if (this.greeted) throw malformed("a second hello");
    if (!whole(head.v, 1)) throw malformed("a hello that names no version");
    if (head.v > BROWSER_STREAM_VERSION) {
      throw new BrowserStreamFault({
        code: "protocol_mismatch",
        detail: `a hello of version ${head.v}, past the ${BROWSER_STREAM_VERSION} this build reads`,
      });
    }
    // THE ENGINE WRITES BACK THE LAUNCH IT PARSED, a UUID in lower case.
    if (
      head.turn_id !== this.turnId ||
      typeof head.launch_id !== "string" ||
      head.launch_id.toLowerCase() !== this.launchId.toLowerCase()
    ) {
      throw malformed("a hello for another job");
    }
    if (!whole(head.max_frame_bytes, 1)) throw malformed("a hello that bounds no frame");
    this.greeted = true;
    this.frameBound = Math.min(head.max_frame_bytes, BROWSER_MAX_FRAME_BYTES);
    return { kind: "hello", head: head as unknown as BrowserStreamHello };
  }

  private frameHead(head: Head): BrowserStreamFrameHead {
    const meta = head.frame;
    if (!whole(head.bytes, 1, this.frameBound)) {
      throw malformed(
        `a frame of ${head.bytes} bytes, past the ${this.frameBound} this stream carries`,
      );
    }
    if (!isObject(meta) || meta.bytes !== head.bytes) {
      throw malformed("a frame unlike its metadata");
    }
    if (
      !whole(meta.width, 1, BROWSER_FRAME_MAX_WIDTH) ||
      !whole(meta.height, 1, BROWSER_FRAME_MAX_HEIGHT)
    ) {
      throw malformed("a frame larger than the box's viewport");
    }
    // THE PICTURE STANDS WITHOUT ITS TAG, which only measures how fast a
    // person's input shows: one this build cannot read measures nothing.
    if (meta.batch !== undefined && !readableTag(meta.batch)) delete meta.batch;
    return head as unknown as BrowserStreamFrameHead;
  }

  private end(head: Head): BrowserStreamRecord {
    if (!listed(BROWSER_STREAM_ENDS, head.reason)) return { kind: "closed" };
    // THE ENGINE WRITES SUCH AN END `failed` WHERE IT HAS NO REFUSAL, so one
    // without it is no end this build can read.
    if (
      (head.reason === "refused" ||
        head.reason === "not_running" ||
        head.reason === "no_browser") &&
      (!isObject(head.refusal) || !whole(head.refusal_status, 400, 599))
    ) {
      throw malformed(`an end ${head.reason} without its refusal`);
    }
    return { kind: "end", head: head as unknown as BrowserStreamEndHead };
  }

  private head(parts: Uint8Array[]): Head {
    let head: unknown;
    try {
      head = JSON.parse(this.decoder.decode(joined(parts)));
    } catch {
      throw malformed("a record's head is not JSON in UTF-8");
    }
    if (!isObject(head) || typeof head.kind !== "string" || !whole(head.bytes, 0)) {
      throw malformed("a record's head names no kind and byte count");
    }
    return head as Head;
  }

  /** The head length at the front, read across chunks and not taken. */
  private peekLength(): number {
    let value = 0;
    let chunk = 0;
    let at = this.at;
    for (let i = 0; i < 4; i++) {
      while (at >= this.chunks[chunk]!.byteLength) {
        chunk++;
        at = 0;
      }
      value = value * 256 + this.chunks[chunk]![at++]!;
    }
    return value;
  }

  /** Takes n bytes off the front: the views that held them where kept, else nothing. */
  private take(n: number, keep: boolean): Uint8Array[] {
    const parts: Uint8Array[] = [];
    this.held -= n;
    while (n > 0) {
      const chunk = this.chunks[0]!;
      const end = Math.min(chunk.byteLength, this.at + n);
      if (keep) parts.push(chunk.subarray(this.at, end));
      n -= end - this.at;
      if (end === chunk.byteLength) {
        this.chunks.shift();
        this.at = 0;
      } else {
        this.at = end;
      }
    }
    return parts;
  }
}

/** parts as one array, copied only where there are several. */
function joined(parts: Uint8Array[]): Uint8Array {
  if (parts.length === 1) return parts[0]!;
  const out = new Uint8Array(parts.reduce((n, part) => n + part.byteLength, 0));
  let at = 0;
  for (const part of parts) {
    out.set(part, at);
    at += part.byteLength;
  }
  return out;
}

/** Whether a response's type is the stream's, whatever its parameters. */
function isStreamType(contentType: string): boolean {
  return contentType.split(";")[0]!.trim().toLowerCase() === BROWSER_STREAM_TYPE;
}

/**
 * The stop an envelope naming the launch's outcome makes: that outcome, or a
 * mismatch where this build has no words for it.
 */
function outcomeOf(envelope: Record<string, unknown>): BrowserStreamStop {
  return readableUnwatchable(envelope)
    ? { code: "ended", outcome: envelope }
    : { code: "protocol_mismatch", detail: "an outcome this build has no words for" };
}

/** What an end does: the stop it makes, or null to dial again. */
function endOf(head: BrowserStreamEndHead): BrowserStreamStop | null {
  const reason: BrowserStreamEnd = head.reason;
  switch (reason) {
    case "superseded":
      return { code: "superseded" };
    case "not_running":
    case "no_browser":
      return outcomeOf(head.refusal!);
    case "refused":
      return { code: "refused", error: streamRefusal(head.refusal_status!, head.refusal!) };
    case "draining":
    case "failed":
      return null;
  }
}

/**
 * What a refusal before the stream does: the stop it makes, or how long to
 * wait before dialling again, in ms (0 for the backoff alone).
 */
function answerTo(err: RestError): BrowserStreamStop | number {
  if (
    err.status === 409 &&
    !err.unanswered &&
    (err.code === "not_running" || err.code === "no_browser")
  ) {
    return outcomeOf(err.body);
  }
  // THE READER CLEARED BETWEEN THE CHECK AND THE REQUEST: the engine refused
  // a request naming nobody, which is no lack of access.
  if (err.status === 403 && !err.unanswered && err.code === "csrf_origin") {
    return { code: "unlearned" };
  }
  if (err.retryHint !== null) {
    const wait = retryAfterMs(err.retryHint);
    return wait === null ? { code: "refused", error: err } : wait;
  }
  // A PROXY'S, since the engine refuses a watch with no 429: its wait, read by
  // `throttledWaitMs`, or the backoff alone where it names none.
  if (err.status === 429) return throttledWaitMs(err.retryAfterSeconds) ?? 0;
  if (err.status >= 400 && err.status < 500 && err.status !== 408) {
    return { code: "refused", error: err };
  }
  return 0;
}

export interface BrowserStreamHandlers {
  /** A frame or a view, in arrival order. */
  record: (record: BrowserStreamShown) => void;
  state: (state: BrowserStreamState) => void;
  /** The stream stopped for good, for a reason no redial changes. */
  stop: (stop: BrowserStreamStop) => void;
}

export interface BrowserStreamOptions {
  /** How long a stream may stay silent before it is judged stalled, in ms. */
  stallMs?: number;
  /** The first wait before a redial, doubled to [maxBackoffMs]. */
  backoffMs?: number;
  maxBackoffMs?: number;
}

/** A stream being read; `close` ends it and dials nothing more. */
export interface BrowserStream {
  close: () => void;
}

/**
 * Read the browser of launchId, a job of turnId's run, until something ends
 * it for good or [BrowserStream.close]; the file's doc says what each answer
 * does.
 */
export function openBrowserStream(
  turnId: string,
  launchId: string,
  handlers: BrowserStreamHandlers,
  options: BrowserStreamOptions = {},
): BrowserStream {
  // THE BACKOFF, 1 s DOUBLING TO 15 s, the assistant's for its reason: a
  // dropped stream is mostly one node restarting, back in seconds, and the
  // ceiling holds an outage's redials, each a watch the engine audits, to
  // four a minute.
  const { stallMs = BROWSER_STREAM_STALL_MS, backoffMs = 1_000, maxBackoffMs = 15_000 } = options;
  const outer = new AbortController();
  let stopped = false;
  let wait = backoffMs;

  const setState = (state: BrowserStreamState) => {
    if (outer.signal.aborted && state !== "closed") return;
    handlers.state(state);
  };
  const stop = (reason: BrowserStreamStop | null) => {
    if (stopped) return;
    stopped = true;
    if (reason !== null) handlers.stop(reason);
    setState("closed");
  };

  /** Wait ms, or until the stream is closed, holding nothing on the signal after. */
  const sleep = (ms: number) =>
    new Promise<void>((resolve) => {
      const wake = () => {
        clearTimeout(timer);
        outer.signal.removeEventListener("abort", wake);
        resolve();
      };
      const timer = setTimeout(wake, ms);
      outer.signal.addEventListener("abort", wake, { once: true });
    });

  /**
   * One connection: the stop it ends in, or how long to wait before the next,
   * in ms (0 for the backoff alone).
   */
  async function attempt(): Promise<BrowserStreamStop | number> {
    // CHECKED BY WHAT THE REQUEST WILL SEND, so the check and the request
    // cannot disagree: a stream is opened only by a request naming its reader.
    if (readerHeaders()[READER_HEADER] === undefined) return { code: "unlearned" };
    const own = new AbortController();
    const forward = () => own.abort();
    outer.signal.addEventListener("abort", forward, { once: true });
    let stall: ReturnType<typeof setTimeout> | undefined;
    const arm = () => {
      clearTimeout(stall);
      stall = setTimeout(() => own.abort(), stallMs);
    };
    const records = new BrowserRecords(turnId, launchId);
    try {
      const opened = await openStream(`/executors/${pathSegment(turnId)}/browser/frames`, {
        accept: BROWSER_STREAM_TYPE,
        query: { launch_id: launchId },
        signal: own.signal,
      });
      // NOT THE ENGINE'S STREAM: a proxy's page, or a 204 nobody wrote.
      if (!isStreamType(opened.contentType)) return 0;
      setState("live");
      arm();
      for (;;) {
        const chunk = await opened.read();
        // A BODY THAT ENDS WITHOUT AN END is a dropped connection, inside a
        // record or between two: a pace cut writes no record.
        if (chunk === null) return 0;
        arm();
        records.push(chunk);
        for (let record = records.next(); record !== null; record = records.next()) {
          switch (record.kind) {
            case "frame":
            case "view":
              // THE OUTAGE ENDS ON WHAT THE PANEL SHOWS, not on a hello alone.
              wait = backoffMs;
              handlers.record(record);
              break;
            case "end": {
              const ended = endOf(record.head);
              return ended ?? 0;
            }
            case "closed":
              return 0;
          }
        }
      }
    } catch (err) {
      if (outer.signal.aborted) return 0;
      if (err instanceof BrowserStreamFault) return err.stop;
      if (err instanceof RestError) return answerTo(err);
      // THE STALL: this connection's own abort.
      if (isAbort(err)) return 0;
      throw err;
    } finally {
      // EVERY WAY OUT ENDS THE CONNECTION: a body nobody reads holds the
      // engine's writer until the tab closes.
      clearTimeout(stall);
      outer.signal.removeEventListener("abort", forward);
      own.abort();
    }
  }

  void (async () => {
    setState("connecting");
    for (;;) {
      let answer: BrowserStreamStop | number;
      try {
        answer = await attempt();
      } catch (err) {
        stop({ code: "malformed", detail: String(err) });
        return;
      }
      if (outer.signal.aborted || stopped) break;
      if (typeof answer !== "number") {
        stop(answer);
        return;
      }
      setState("reconnecting");
      // THE ENGINE'S WAIT WHERE IT NAMED ONE, in place of the backoff, which
      // a run of drops had grown past it; 0, the backoff.
      await sleep(answer > 0 ? answer : wait);
      wait = Math.min(maxBackoffMs, wait * 2);
      if (outer.signal.aborted) break;
    }
    stop(null);
  })();

  return {
    close: () => {
      outer.abort();
      stop(null);
    },
  };
}
