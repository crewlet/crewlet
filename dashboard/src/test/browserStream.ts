/**
 * A seat's browser's frames stream as the suites write it: records encoded as
 * the engine's codec writes them (`internal/api/browserapi`), the records and
 * views a case starts from, and the decode of a frame's picture as a case
 * answers it, which jsdom does not.
 *
 * HELD TO THE ENGINE'S OWN BYTES: `protocol/browserStream.test.ts` encodes the
 * codec's golden (`internal/api/browserapi/testdata/stream.json`) with
 * [encodeRecords] and compares it byte for byte, so a stream written here is
 * one the engine could have written. It imports no Node module: the layout
 * suites run it in a browser, where the golden is not read.
 */

import {
  BROWSER_FRAME_MAX_HEIGHT,
  BROWSER_FRAME_MAX_WIDTH,
  BROWSER_MAX_FRAME_BYTES,
  BROWSER_STATUS_VERSION,
  BROWSER_STREAM_TYPE,
  BROWSER_STREAM_VERSION,
} from "~/contract/browser.ts";
import type { BrowserView } from "~/protocol/types.ts";
import { ENGINE_HEADERS } from "./engineAnswer.ts";

/** One record as a suite writes it: its head, verbatim, and the payload its `bytes` counts. */
export interface StreamRecord {
  head: Record<string, unknown>;
  payload?: Uint8Array;
}

/**
 * records as the engine's codec writes them: each head's length as four
 * bytes, big-endian, the head as JSON in UTF-8, then its payload.
 */
export function encodeRecords(records: StreamRecord[]): Uint8Array {
  const encoder = new TextEncoder();
  const parts: Uint8Array[] = [];
  for (const { head, payload } of records) {
    const text = encoder.encode(JSON.stringify(head));
    const size = new Uint8Array(4);
    new DataView(size.buffer).setUint32(0, text.byteLength, false);
    parts.push(size, text, payload ?? new Uint8Array());
  }
  const out = new Uint8Array(parts.reduce((n, part) => n + part.byteLength, 0));
  let at = 0;
  for (const part of parts) {
    out.set(part, at);
    at += part.byteLength;
  }
  return out;
}

/** A body a case feeds as it goes: records, raw bytes, and whether its reader cancelled it. */
export function fedBody() {
  let control!: ReadableStreamDefaultController<Uint8Array>;
  let cancelled = false;
  const stream = new ReadableStream<Uint8Array>({
    start: (c) => {
      control = c;
    },
    cancel: () => {
      cancelled = true;
    },
  });
  return {
    stream,
    send: (records: StreamRecord[]) => control.enqueue(encodeRecords(records)),
    sendBytes: (bytes: Uint8Array) => control.enqueue(bytes),
    get cancelled() {
      return cancelled;
    },
  };
}

/** The engine's answer of a stream: a 200 of the stream's type, or of type, over body. */
export function streamAnswer(
  body: ReadableStream<Uint8Array> | Uint8Array,
  type: string = BROWSER_STREAM_TYPE,
): Response {
  return new Response(body as BodyInit, {
    status: 200,
    headers: { ...ENGINE_HEADERS, "Content-Type": type },
  });
}

/** The watch session every hello here names. */
export const SESSION = "01938a2c-5f1e-7c3a-9d4b-2e6f8a1c0b7d";

/** A stream's hello for the job, as the engine opens every stream, with what extra changes. */
export function hello(
  turnId: string,
  launchId: string,
  extra: Record<string, unknown> = {},
): StreamRecord {
  return {
    head: {
      kind: "hello",
      bytes: 0,
      v: BROWSER_STREAM_VERSION,
      session: SESSION,
      turn_id: turnId,
      launch_id: launchId,
      max_frame_bytes: BROWSER_MAX_FRAME_BYTES,
      ...extra,
    },
  };
}

/** A frame carrying jpeg, laid out at the whole viewport unless meta says otherwise. */
export function frame(jpeg: Uint8Array, meta: Record<string, unknown> = {}): StreamRecord {
  return {
    head: {
      kind: "frame",
      bytes: jpeg.byteLength,
      frame: {
        v: 1,
        boot: "0123456789abcdef",
        seq: 1,
        tab: "t1",
        capture: "screenshot",
        at_ms: 1781524800000,
        width: BROWSER_FRAME_MAX_WIDTH,
        height: BROWSER_FRAME_MAX_HEIGHT,
        device_width: BROWSER_FRAME_MAX_WIDTH,
        device_height: BROWSER_FRAME_MAX_HEIGHT,
        offset_top: 0,
        page_scale: 1,
        bytes: jpeg.byteLength,
        ...meta,
      },
    },
    payload: jpeg,
  };
}

/** A view's record, the view as given: a case's own shape included. */
export function view(shown: unknown): StreamRecord {
  return { head: { kind: "view", bytes: 0, view: shown } };
}

/** A quiet stream's record. */
export function keepalive(): StreamRecord {
  return { head: { kind: "keepalive", bytes: 0 } };
}

/** An end for reason, carrying refusal and its status where one is given. */
export function end(reason: string, refusal?: Record<string, unknown>, status = 409): StreamRecord {
  return {
    head: {
      kind: "end",
      bytes: 0,
      reason,
      ...(refusal ? { refusal, refusal_status: status } : {}),
    },
  };
}

/**
 * A ready browser's view of the job, as a stream shows its watcher, one tab in
 * front, with what extra changes.
 */
export function browserView(
  turnId: string,
  launchId: string,
  extra: Partial<BrowserView> = {},
): BrowserView {
  return {
    v: BROWSER_STATUS_VERSION,
    turn_id: turnId,
    launch_id: launchId,
    outcome: "ready",
    status: "",
    node: "",
    floor: 153,
    browser: {
      state: "ready",
      reason: "",
      cause: "",
      chromium: "158.0.8127.18",
      chromium_major: 158,
      build: "expected",
      sandbox: "required",
      outdated: false,
    },
    running: "running",
    checkin: { connected: true, supervisor: "answering", since: "2026-06-15T12:00:00Z" },
    relay_seen: "2026-06-15T12:00:04Z",
    watchers: [{ name: "ana", you: true }],
    watchers_more: 0,
    control: null,
    may_control: false,
    tabs: [
      {
        id: "t1",
        title: "Example Domain",
        title_cut: false,
        url: "https://example.com/",
        url_cut: false,
        front: true,
        loading: false,
        crashed: false,
      },
    ],
    dialogs: [],
    file_chooser: null,
    select: null,
    boot: "0123456789abcdef",
    rev: 1,
    ...extra,
  };
}

/** A picture's decode a case holds: the picture's URL, and how the case answers it. */
export interface HeldDecode {
  url: string;
  /** The picture is decoded, ready to paint. */
  decoded: () => void;
  /** The picture cannot be decoded, as a browser refuses one. */
  refused: () => void;
}

/**
 * `HTMLImageElement.prototype.decode`, which jsdom lacks, answered by the case
 * until the function returned puts back what was there: every picture decoded
 * as soon as it is asked, whatever its bytes, or, given `held`, each decode
 * pushed there for the case to answer.
 */
export function standInDecode(held?: HeldDecode[]): () => void {
  const proto = HTMLImageElement.prototype;
  const was = Object.getOwnPropertyDescriptor(proto, "decode");
  Object.defineProperty(proto, "decode", {
    configurable: true,
    writable: true,
    value(this: HTMLImageElement): Promise<void> {
      if (!held) return Promise.resolve();
      const url = this.getAttribute("src") ?? "";
      return new Promise<void>((decoded, refuse) => {
        held.push({
          url,
          decoded: () => decoded(),
          refused: () =>
            refuse(new DOMException("The source image cannot be decoded.", "EncodingError")),
        });
      });
    },
  });
  return () => {
    if (was) Object.defineProperty(proto, "decode", was);
    else Reflect.deleteProperty(proto, "decode");
  };
}
