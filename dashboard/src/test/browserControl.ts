/**
 * The engine a person takes a seat's browser from, as the suites answer it:
 * each request of the control routes kept as the engine reads it, and answered
 * as the case says, else as an engine that takes it. It imports no Node
 * module: the layout suites run it in a browser.
 */

import type { BrowserControl, BrowserControlTaken } from "~/protocol/types.ts";
import { ENGINE_HEADERS, engineJson } from "./engineAnswer.ts";

/** What a request asks, by its method and body. */
export type ControlRequest = "take" | "renew" | "release" | "handBack";

/** One request as the engine reads it, with when it was sent on the page's clock. */
export interface Sent {
  kind: ControlRequest;
  path: string;
  query: URLSearchParams;
  body: Record<string, unknown> | undefined;
  keepalive: boolean;
  at: number;
}

/** An answer: the engine's or a proxy's, one the case gives later, none, or nothing reached. */
export type Answer = Response | Promise<Response> | "hang" | "offline";

/** A take's `202`, its figures the engine's. */
export const TAKEN: BrowserControlTaken = {
  epoch: 7,
  phase: "taking",
  ttl_ms: 30_000,
  renew_every_ms: 10_000,
  arm_limit_ms: 90_000,
  idle_limit_ms: 300_000,
  idle_warn_ms: 240_000,
};

const DEFAULTS: Record<ControlRequest, () => Answer> = {
  take: () => engineJson(TAKEN, 202),
  renew: () => engineJson({ epoch: TAKEN.epoch }, 200),
  release: () => new Response(null, { status: 204, headers: ENGINE_HEADERS }),
  handBack: () => engineJson({ note: "delivered" }, 200),
};

/** An engine refusal: its status, code and detail, and any headers. */
export function refusal(
  status: number,
  error: string,
  detail: Record<string, unknown> = {},
  headers: Record<string, string> = {},
): Response {
  return engineJson({ error, message: `The engine says ${error}.`, ...detail }, status, headers);
}

/** An answer the case gives when it chooses. */
export function deferred() {
  let give!: (response: Response) => void;
  let fail!: () => void;
  const promise = new Promise<Response>((resolve, reject) => {
    give = resolve;
    fail = () => reject(new TypeError("Failed to fetch"));
  });
  return { promise, give, fail };
}

/** What a view says of control: nobody holding it, or a hold at epoch, the reader's where `you`. */
export function controlView(
  phase: BrowserControl["phase"],
  { epoch = TAKEN.epoch, you = true, holder = "lead" }: Partial<BrowserControl> = {},
): BrowserControl {
  return phase === "free"
    ? { phase, epoch: 0, holder: "", you: false, since: null }
    : { phase, epoch, holder, you, since: "2026-12-14T10:00:00Z" };
}

function kindOf(method: string, body: Record<string, unknown> | undefined): ControlRequest {
  if (method === "DELETE") return "release";
  if (method === "POST") return "handBack";
  return body && "epoch" in body ? "renew" : "take";
}

/** An engine of the control routes: stub `fetch` with its [fetch]. */
export function controlEngine() {
  const sent: Sent[] = [];
  let queued: Record<ControlRequest, Answer[]>;
  let fallback: Record<ControlRequest, () => Answer>;

  /** Answers every later request as an engine that takes it. */
  function settle() {
    queued = { take: [], renew: [], release: [], handBack: [] };
    fallback = { ...DEFAULTS };
  }
  settle();

  return {
    /** Every request sent, oldest first. */
    sent: sent as readonly Sent[],
    /** The requests of kind, oldest first. */
    of: (kind: ControlRequest) => sent.filter((r) => r.kind === kind),
    /** The next requests of kind are answered with these, in turn. */
    answer: (kind: ControlRequest, ...next: Answer[]) => void queued[kind].push(...next),
    /** Every later request of kind is answered so. */
    always: (kind: ControlRequest, next: () => Answer) => void (fallback[kind] = next),
    /** Forgets what was sent. */
    forget: () => void (sent.length = 0),
    settle,
    fetch: (url: string, init: RequestInit): Promise<Response> => {
      const target = new URL(url);
      const body =
        typeof init.body === "string"
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined;
      const kind = kindOf(init.method ?? "GET", body);
      sent.push({
        kind,
        path: target.pathname,
        query: target.searchParams,
        body,
        keepalive: init.keepalive === true,
        at: performance.now(),
      });
      const next = queued[kind].shift() ?? fallback[kind]();
      if (next === "offline") return Promise.reject(new TypeError("Failed to fetch"));
      return new Promise<Response>((resolve, reject) => {
        init.signal?.addEventListener("abort", () =>
          reject(new DOMException("The operation was aborted.", "AbortError")),
        );
        if (next !== "hang") Promise.resolve(next).then(resolve, reject);
      });
    },
  };
}
