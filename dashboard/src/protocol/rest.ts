/**
 * The dashboard's one REST transport: every write, and the guarded reads the
 * socket has no question for.
 *
 * The socket remains the data channel for the projection and for every
 * question in the query registry. This is not a second one: it carries the
 * requests that are not questions about state at all, and the reads that no
 * query answers. A screen does not call it for a read directly — it reads
 * through `lib/useRest.ts`, the one loader, so that a superseded answer, an
 * unmounted screen and a server's `Retry-After` are each handled once. Writes
 * never go over the socket, deliberately: a write is judged on its `Origin` by
 * the engine's cross-site check before its handler runs, answers the three
 * write outcomes as statuses with an op id to retry by, and may be refused for
 * a step-up this module confirms and replays — none of which a frame on an
 * open socket carries. And a handful of reads exist only as REST,
 * `GET /secrets` above all, because no query in the registry answers them.
 *
 * ONE MODULE, for the reason `api.ts` states about itself: a screen reaching
 * for its own transport takes its client from somewhere, and the somewhere the
 * Fleet screen chose was a context field the shell never populated, so it
 * shipped dead. Everything here is a plain function over `fetch` against
 * `location.origin`, which is where the dashboard is served from and the only
 * origin the engine answers on (it writes no CORS header at all).
 *
 * THE CREDENTIAL IS THE SESSION COOKIE, which the browser attaches to every
 * same-origin request and this module never sees: it is `HttpOnly`, so no
 * script on the page can read it, and there is no token in storage for one to
 * take instead. A call that must present something else — the API token
 * exchange at `POST /auth/token` — sets its own `Authorization` header for
 * that one request, and nothing keeps it.
 *
 * AND EVERY REQUEST SAYS WHO IT IS FOR — the tab's reader, in the header
 * `signin.ts` reads it into — unless it is one of the two whose point is to
 * learn or change who the session is ([RequestOptions.forReader]). The cookie
 * is the browser's and the screen is the tab's, and a request the engine
 * would serve to somebody the tab was not drawn for is refused `409
 * reader_changed` before it runs, which hands the tab over ([noteSession]).
 */

import type { EngineFailed, EngineStopped } from "../contract/health.ts";
import {
  confirmStepUp,
  needSession,
  READER_CHANGED,
  readerHeaders,
  readerMoved,
} from "./signin.ts";
import type { LogRefusal, QueryRefusal } from "./types.ts";
import { answeredByEngine, markedByEngine } from "./engineAnswer.ts";
import { remedyOf, type Remedy } from "./remedy.ts";
import { retryAfterMs } from "./retry.ts";

/** Why a server's engine is down: it can't run, or somebody stopped it. */
export type EngineDown = { readonly failed: EngineFailed } | { readonly stopped: EngineStopped };

/**
 * What the engine said when it refused.
 *
 * `status` alone is not enough to act on: the setup surface distinguishes a
 * revision that moved under the caller from a config slot holding a literal
 * from a company with no active revision, and all three are a 409. The engine
 * answers those with a `code`, and the screen branches on it.
 */
export class RestError extends Error {
  readonly status: number;
  readonly code: string;
  readonly detail: string;
  readonly hint: string;
  /** Everything else the body carried, for a caller that needs a field. */
  readonly body: Record<string, unknown>;
  /**
   * The `Retry-After` the answer carried, in whole seconds — either form the
   * RFC allows ([retryAfterSeconds]) — or null where it named no wait.
   *
   * A `429` always carries one and says how long the sign-in curve makes the
   * next attempt wait. A `503` the engine wrote carries one where waiting can
   * clear the cause and NONE where it cannot (a node with no keyring, a full
   * log), which is the difference a loader retries on — see [retryHint],
   * which also refuses to read a proxy's header as the engine's.
   */
  readonly retryAfterSeconds: number | null;
  /**
   * Whether the answer carried the engine's mark ([markedByEngine]): the one
   * thing in it nothing in front of the engine writes. FALSE UNLESS SAID, so
   * an error built anywhere that forgot to say reads as not the engine's
   * (an outcome nobody knows), never as a refusal the engine made; [request]
   * records what the response said.
   */
  readonly marked: boolean;
  /**
   * Whether the READER could not read the answer as the engine's: a body that
   * is no JSON object (a page, nothing, one cut short, under the engine's mark
   * or not), one under the engine's mark naming no code, or a success it
   * could not use ([unreadAnswer]). Its own state, set by no body, so no
   * answer can claim it, and carrying no code, so no code the engine writes is
   * read as it; [detail] is its own sentence, which claims who answered only
   * where that is known ([refusalOf]).
   */
  readonly unread: boolean;
  /**
   * Whether the DASHBOARD'S OWN CODE failed on the read ([readFault]): its
   * reading threw on what it was handed, or its request could not be built.
   * It says nothing of an answer: what came back, whether whole and who wrote
   * it are unknown here, so it is said as a fault (`lib/refusal.ts`), never as
   * an answer the reader could not read ([unread]) or the engine did not write.
   */
  readonly fault: boolean;

  constructor(
    status: number,
    body: Record<string, unknown>,
    retryAfter: number | null = null,
    marked = false,
    unread = false,
    fault = false,
  ) {
    const code = typeof body.error === "string" ? body.error : "";
    const detail = typeof body.detail === "string" ? body.detail : "";
    super(detail || code || `HTTP ${status}`);
    this.name = "RestError";
    this.status = status;
    this.code = code;
    this.detail = detail;
    this.hint = typeof body.hint === "string" ? body.hint : "";
    this.body = body;
    this.retryAfterSeconds = retryAfter;
    this.marked = marked;
    this.unread = unread;
    this.fault = fault;
  }

  /**
   * The engine's own sentence for the code — the envelope's `message`, which
   * every refusal it writes carries — or "" for an answer the engine did not
   * write ([unanswered]), whose `message` is a gateway's. What a person is
   * shown when a screen has nothing more specific to say: the sign-in
   * surface's one uniform refusal is exactly this sentence, and a screen that
   * wrote its own would be a second copy of the engine's wording, the one that
   * goes stale.
   */
  get sentence(): string {
    return !this.unanswered && typeof this.body.message === "string" ? this.body.message : "";
  }

  /**
   * Whether the engine refused on AUTHORITY rather than on the request.
   *
   * Both statuses, because a screen locks the same way for either: 401 is
   * "nobody is signed in" and 403 is "the credential you presented does not
   * carry this". Only a 401 sends the reader to sign in ([needsSignIn]): a
   * person holding a perfectly good session meets 403 the moment they open a
   * screen outside their grants, which is the ordinary case.
   *
   * ONLY WHERE THE ENGINE WROTE IT ([unanswered]): a gateway's 403 is no grant
   * this reader lacks, and read as one it asked for access no grant gives; its
   * 401 is no session the engine refused ([needsSignIn]).
   */
  get unauthorized(): boolean {
    return (this.status === 401 || this.status === 403) && !this.unanswered;
  }

  /**
   * Whether the ENGINE said this browser holds nothing it accepts: its own
   * `401`, other than an answer about what was typed ([TYPED_REFUSALS]). What
   * sends a tab to sign in, from a refusal ([noteSession]) or a read of who
   * this is (the socket's, the frame's, the sign-in page's).
   *
   * NEVER A 401 SOMETHING IN FRONT OF THE ENGINE WROTE ([unanswered]), as the
   * API reference has the dashboard and the CLI read it: an auth proxy whose
   * own sign-in lapsed sent the tab to a sign-in that said "You were signed
   * out" of a session the engine never refused, over a form whose every post
   * met the same 401. It is said as who answered (`lib/refusal.ts`).
   */
  get needsSignIn(): boolean {
    return this.status === 401 && !this.unanswered && !TYPED_REFUSALS.has(this.code);
  }

  /** The grants a refusal on authority named — see [refusedGrants]. */
  get grants(): string[] {
    return refusedGrants(this.body);
  }

  /** Where the limit that caused the refusal is changed, or null ([remedyOf]). */
  get remedy(): Remedy | null {
    return remedyOf(this.body.remedy);
  }

  /**
   * The rule a refusal on authority was decided by (the envelope's `reason`),
   * or "" where the answer named none. Beside [grants] it says whether the
   * access they name is a way past the refusal, which they cannot say alone:
   * a stale proof names the grants that admitted the person
   * (`lib/authorityRemedy.ts` decides by both).
   */
  get reason(): string {
    return typeof this.body.reason === "string" ? this.body.reason : "";
  }

  /**
   * This refusal in the shape `QueryState` renders from — the one the
   * socket's error frame carries, under the same keys and on the same terms:
   * a `403 unauthorized`'s rule and the grants that would have admitted the
   * caller, and a 503's state-log code, its own words and whether waiting
   * changes it (no `Retry-After` is the engine saying it will not). Null for
   * anything else, a 401 included: nobody being signed in is not a rule's
   * refusal, and there are no grants to name to nobody.
   *
   * ONLY `unauthorized` IS A RULE'S REFUSAL. Every 403 used to be read as one,
   * with its code standing in for the rule, so a read refused
   * `seat_unavailable` or `csrf_origin` reached the banner as a refusal naming
   * no grant — which says no access would change it, of a rule that never
   * decided: a claim about neither. And only the engine's ([unauthorized]): a
   * gateway's 403 naming the code and a reason is no rule's.
   */
  get refusal(): QueryRefusal | LogRefusal | null {
    if (
      this.unauthorized &&
      this.status === 403 &&
      this.code === "unauthorized" &&
      typeof this.body.reason === "string"
    ) {
      return { reason: this.body.reason, grants: this.grants };
    }
    const hint = this.retryHint;
    if (hint === null) return null;
    return {
      code: typeof this.body.refusal === "string" ? this.body.refusal : null,
      detail: this.detail || null,
      retryAfter: hint,
    };
  }

  /**
   * Why the server's engine is down, where that is what refused this, or null: what
   * stands in for an engine answers so until the next one is started.
   */
  get engineDown(): EngineDown | null {
    if (this.unanswered) return null;
    const said = { engine_failed: this.body.failed, engine_stopped: this.body.stopped }[this.code];
    if (typeof said !== "object" || said === null) return null;
    const { tries, since, next_try } = said as Record<string, unknown>;
    if (typeof since !== "string") return null;
    if (this.code === "engine_stopped") return { stopped: { since } };
    return typeof tries === "number" && typeof next_try === "string"
      ? { failed: { tries, since, next_try } }
      : null;
  }

  /**
   * When the ENGINE said to ask again, in whole seconds, or null where it said
   * nothing: a `503` it wrote says its `Retry-After`, and ZERO where it sent
   * none — its statement that waiting will not change the answer. Every other
   * answer, a `503` something in front of the engine wrote included, carries
   * no hint, because nobody at the engine decided one.
   */
  get retryHint(): number | null {
    return this.status === 503 && !this.unanswered ? (this.retryAfterSeconds ?? 0) : null;
  }

  /**
   * Whether this is NOT the engine's own answer ([answeredByEngine]): nothing
   * came back (status 0), an answer without the engine's mark (a gateway's
   * page or its JSON, whatever the body says), a body the reader could not
   * read ([unread]: a 200 cut off part way through, marked or not), a read its
   * own code failed on ([fault]), or a status with no engine error code in
   * it. Any code the engine writes is its answer, its `400 unreadable_body` (a
   * request body that did not reach IT whole, so nothing was done) among them.
   *
   * WHAT A WRITE'S CALLER NEEDS BEFORE IT READS A REFUSAL AS ONE. A refusal
   * the engine wrote means nothing was done; this means nobody here knows. A
   * reverse proxy whose read timeout is shorter than the fifty seconds the
   * engine takes to answer a node gate (`engine.GateAnswerBudget`) hands a slow
   * eviction to the browser as a 504 — and read as a refusal, its operation id
   * was dropped with it.
   */
  get unanswered(): boolean {
    return !answeredByEngine(this.status, this.code, this.marked);
  }
}

/**
 * The grants a refusal on AUTHORITY named: any ONE of which would have
 * admitted the caller. Empty when the answer named none — a 401 (nobody was
 * recognised), or a rule that asks a relation no grant replaces.
 *
 * READ FROM THE ANSWER, because the engine's envelope carries them under
 * `grants` precisely so no screen has to name a grant itself: a sentence
 * typed into a screen is a second statement of the rule, and the one that
 * goes stale the day the rule's grant moves.
 */
export function refusedGrants(body: unknown): string[] {
  if (typeof body !== "object" || body === null) return [];
  const grants = (body as Record<string, unknown>).grants;
  return Array.isArray(grants) ? grants.filter((g): g is string => typeof g === "string") : [];
}

/**
 * The codes a `401` carries when it is an answer about WHAT WAS TYPED rather
 * than about the browser's credential: a sign-in whose details were not
 * accepted, and one whose password proved itself and now wants the second
 * factor. Every other `401` the engine writes means this browser holds nothing
 * it accepts, and the session needs a sign-in.
 */
const TYPED_REFUSALS = new Set(["sign_in_refused", "second_factor_required"]);

/**
 * What a refusal says about the browser's SESSION, noted where every path that
 * meets one passes ([refused]), so no screen has to recognise a lost session
 * itself, and none can forget to.
 *
 * A `401` that is not an answer about typed details ([RestError.needsSignIn])
 * is a browser the engine is not letting through: never signed in, or its
 * session ended, expired or revoked. A `403
 * second_factor_enrolment_required` is a session that may do nothing but
 * enrol the second factor the deployment requires. A `409 reader_changed` is a
 * session that is somebody else's than the tab that sent the request — whoever
 * signed in in another tab — and the tab is handed to them. Every other
 * refusal is about the REQUEST, and the session is fine.
 *
 * EACH IS THE ENGINE'S ANSWER ALONE ([RestError.unanswered]): only the engine
 * refuses a session, asks for an enrolment or hands the tab to another reader,
 * and a gateway's answer, its 401 among them, does none of it.
 */
function noteSession(refusal: RestError): void {
  if (refusal.unanswered) return;
  if (refusal.needsSignIn) needSession("sign_in");
  if (refusal.status === 403 && refusal.code === "second_factor_enrolment_required") {
    needSession("second_factor");
  }
  if (refusal.status === 409 && refusal.code === READER_CHANGED) readerMoved();
}

/**
 * A `Retry-After` header value as whole seconds from `now`, or null for a
 * header that is absent or says nothing usable.
 *
 * BOTH FORMS RFC 9110 ALLOWS. The engine writes delay-seconds, but a proxy in
 * front of it may answer for it with an HTTP-date, and reading that as "no
 * hint" would drop the one instruction the refusal carried. A date already
 * past is a wait of zero, never a negative one.
 */
export function retryAfterSeconds(header: string | null | undefined, now: number): number | null {
  const value = header?.trim() ?? "";
  if (value === "") return null;
  if (/^\d+$/.test(value)) return Number(value);
  // AN HTTP-DATE NAMES ITS DAY OR MONTH IN LETTERS in every form the RFC
  // admits, and `Date.parse` alone would read "-4" as a year.
  if (!/[A-Za-z]/.test(value)) return null;
  const at = Date.parse(value);
  if (Number.isNaN(at)) return null;
  return Math.max(0, Math.ceil((at - now) / 1000));
}

/** The seconds a response's `Retry-After` names, or null for none. */
function retryAfterOf(response: Response): number | null {
  return retryAfterSeconds(response.headers.get("Retry-After"), Date.now());
}

/** text as a JSON object, or null for anything else: no JSON, a list, a scalar, nothing. */
function jsonObject(text: string): Record<string, unknown> | null {
  try {
    const parsed: unknown = JSON.parse(text);
    return parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)
      ? (parsed as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

/**
 * A refused answer as the [RestError] it is, THE ONE READING wherever it was
 * met (a request, a download, a stream, the snapshot, the socket's re-ask):
 * its body as the engine's JSON object, its `Retry-After` and the engine's
 * mark ([refusalOf]). `text` is the body where the caller has read it; else it
 * is read here. A success read here is one its caller could not read, a body
 * cut short or not JSON, said in the reader's own sentence, which claims
 * nothing of who wrote it, under the mark it came with.
 */
export async function readRefusal(response: Response, text?: string): Promise<RestError> {
  const marked = markedByEngine(response.headers);
  if (response.ok) {
    return unreadAnswer(502, "the answer was cut short, or is not the engine's JSON", null, marked);
  }
  const body = text ?? (await response.text().catch(() => ""));
  return refusalOf(response.status, jsonObject(body), retryAfterOf(response), marked);
}

/**
 * A refusal of `status` as the [RestError] it is, from its `envelope` (null
 * for a body that is no JSON object): the reading [readRefusal] and
 * [streamRefusal] share.
 *
 * UNDER THE ENGINE'S MARK, ONLY ITS ENVELOPE IS READ: a JSON object naming a
 * code. Anything else under the mark (a page, nothing, a body cut short, JSON
 * naming no code) came back but could not be read ([unreadAnswer]), and is
 * said as that alone: only the engine sets the mark, so nothing here knows
 * who wrote what came back (a refusal of the engine's cut short on the way is
 * one) or what it said, and the words claim neither. WITHOUT THE MARK the
 * engine wrote none of it: its JSON is kept as the answer something in front
 * of it gave ([RestError.unanswered]), and any other body is said as that.
 * Either way its `Retry-After` travels, since a proxy's 503 page for a
 * restarting engine says when to come back in the header.
 */
function refusalOf(
  status: number,
  envelope: Record<string, unknown> | null,
  retryAfter: number | null,
  marked: boolean,
): RestError {
  if (envelope !== null) {
    const refusal = new RestError(status, envelope, retryAfter, marked);
    if (!marked || refusal.code !== "") return refusal;
  }
  return unreadAnswer(
    status,
    marked
      ? `a ${status} came back but could not be read, so nothing here knows what it said`
      : `a ${status} came back without the engine's JSON, so something in front of it answered`,
    retryAfter,
    marked,
  );
}

/**
 * A read the dashboard's OWN CODE failed on ([RestError.fault]): its reading
 * threw on what it was handed, or it could not build its request
 * (`lib/useRest.ts`). It carries nothing of an answer, no body, code or mark,
 * and a 502, as an answer its reader could not use does: never a 0, which
 * would claim that nothing came back.
 */
export function readFault(): RestError {
  return new RestError(502, {}, null, false, false, true);
}

/**
 * An answer of `status` the READER could not read ([RestError.unread]),
 * `detail` saying what came back: the one way that state is made, by
 * [readRefusal] and by a reader that could not use a success.
 *
 * NO CODE, because codes are the engine's to write: a name given here is one
 * an engine answer can carry too (its `400 unreadable_body` is a body that did
 * not reach IT whole), then read as nobody's, and one a gateway's JSON can
 * claim, to have its words said as the reader's.
 */
export function unreadAnswer(
  status: number,
  detail: string,
  retryAfter: number | null = null,
  marked = false,
): RestError {
  return new RestError(status, { detail }, retryAfter, marked, true);
}

/**
 * A refused answer read ([readRefusal]), with what it says of the session
 * noted ([noteSession]): what every path calls that meets a refusal for a
 * screen, so the engine's `401` sends the tab to sign in from each of them
 * alike.
 */
export async function refused(response: Response, text?: string): Promise<RestError> {
  const refusal = await readRefusal(response, text);
  noteSession(refusal);
  return refusal;
}

/**
 * The refusal a stream's last record carries, as the [RestError] the same
 * refusal before the stream would have been ([refusalOf]): under the engine's
 * mark, since only the engine writes inside its stream, and noted as every
 * refusal is ([noteSession]), so a sign-out during a stream sends the reader
 * to sign in.
 */
export function streamRefusal(status: number, envelope: Record<string, unknown>): RestError {
  const refusal = refusalOf(status, envelope, null, true);
  noteSession(refusal);
  return refusal;
}

/**
 * The wait before a request `err` refused is made again, or `null` where it
 * is not: only the engine's own, a `503` it wrote naming one
 * ([RestError.retryHint], read by `retryAfterMs`). A failure nobody answered,
 * a gateway's page and any other refusal name none, and nothing asks again on
 * a timer of the client's own: what follows them is the caller's.
 */
export function engineWaitMs(err: unknown): number | null {
  return err instanceof RestError && err.retryHint !== null ? retryAfterMs(err.retryHint) : null;
}

/**
 * `read`, made again after the wait the engine named on a refusal of it
 * ([engineWaitMs], or `waitOf` for a route with a budget of its own), as
 * often as it names one, until it answers or is refused naming none: the
 * REST loader's retry, for a reader outside it that holds what it draws
 * through the wait. Any other refusal, and a failure nobody answered, is
 * the reader's at once. `signal` ends a wait as it ends a read, rejecting
 * as an abort.
 */
export async function readThroughWaits<T>(
  read: (signal: AbortSignal) => Promise<T>,
  signal: AbortSignal,
  waitOf: (err: unknown) => number | null = engineWaitMs,
): Promise<T> {
  for (;;) {
    try {
      return await read(signal);
    } catch (err) {
      const wait = waitOf(err);
      if (wait === null || signal.aborted) throw err;
      await waitOut(wait, signal);
    }
  }
}

/** Runs `fire` once after `ms`; the result cancels it. */
export type SetTimer = (fire: () => void, ms: number) => () => void;

/** The browser's own timer, which a wait runs on unless its reader keeps a clock. */
function browserTimer(fire: () => void, ms: number): () => void {
  const timer = setTimeout(fire, ms);
  return () => clearTimeout(timer);
}

/**
 * Resolves once `ms` is out on `setTimer`, or rejects with `signal`'s reason
 * once it aborts.
 */
export function waitOut(
  ms: number,
  signal: AbortSignal,
  setTimer: SetTimer = browserTimer,
): Promise<void> {
  return new Promise((done, stop) => {
    if (signal.aborted) {
      stop(signal.reason);
      return;
    }
    const end = () => {
      cancel();
      stop(signal.reason);
    };
    const cancel = setTimer(() => {
      signal.removeEventListener("abort", end);
      done();
    }, ms);
    signal.addEventListener("abort", end, { once: true });
  });
}

/**
 * A request that never reached the engine: DNS, a dropped connection. Status
 * 0, so a caller testing `status === 409` cannot mistake it for an answer,
 * and no code, which is the engine's to write ([unreadAnswer]).
 */
function offline(err: unknown): RestError {
  return new RestError(0, {
    detail: err instanceof Error ? err.message : "the engine could not be reached",
  });
}

/**
 * How long a request may take before it is abandoned.
 *
 * A REQUEST THAT NEVER SETTLES NEVER SETTLES, and that is not a slow spinner
 * here: every write in this UI runs behind a `busy` flag whose only reset is
 * the `finally` of its own await, and every dialog disables its own exits
 * while busy — Escape, the veil click and the Cancel button. An unresolved
 * fetch was a modal with every way out switched off and a reload as the only
 * escape.
 *
 * ANCHORED TO THE LONGEST ORDINARY PATH THIS API HAS: a setup submission
 * seals a credential in the fleet's store, patches the company document,
 * validates it whole and advances the epoch, each a round trip of its own.
 * Thirty seconds is comfortably above that and comfortably below the point at
 * which a person concludes the page is broken.
 *
 * It is the DEFAULT, not the only deadline: a call whose deadline differs
 * passes [RequestOptions.timeoutMs] rather than removing the deadline. Longer
 * where its path is: a backup copies the whole store before it answers, and
 * the node gate answers a gesture within `engine.GateAnswerBudget`, which a
 * client waits the longer `GATE_REQUEST_TIMEOUT_MS` for (`contract/gate.ts`),
 * so thirty seconds gave up on a gesture the node went on to finish, holding
 * nothing to finish it with. Shorter where waiting longer would outlive what
 * the request keeps: a seat's browser's take waits a third of the hold it may
 * begin, and its renewal and release the hold's `renew_every_ms`, since one
 * stuck for thirty seconds would outlive the hold, a try of its hand-back what
 * is left of one lease from the press, and a batch of a person's input to it a
 * little past the seat's holder's own budget for answering one
 * (`routes/live/browser/control/outbox.ts`), since every batch after it waits
 * on its answer.
 */
export const REQUEST_TIMEOUT_MS = 30_000;

/**
 * [pathSegment] is the one rule of what a path segment may be, kept beside
 * the link builder it shares the check with (`lib/segment.ts`).
 */
export { pathSegment } from "../lib/segment.ts";

/** A query-string value. `undefined` leaves the parameter out. */
export type QueryValue = string | number | boolean | undefined;

export interface RequestOptions {
  /**
   * The request body. A `Blob` is sent byte for byte under whatever type it
   * names. Anything else is encoded as JSON unless `contentType` names a type
   * that is not JSON, in which case it must already be a string and is sent
   * as it is: `PUT /secrets/{name}` takes the credential itself, and an
   * encoding step would seal JSON quotes into it; an artifact's picture is
   * its bytes.
   */
  body?: unknown;
  /**
   * What the body is. Defaults to `application/json` when there is a body.
   * `application/merge-patch+json` is JSON too, and is encoded as such.
   */
  contentType?: string;
  headers?: Record<string, string>;
  /** Appended to the path's query string; `undefined` values are skipped. */
  query?: Record<string, QueryValue>;
  /**
   * The caller's own cancellation. An aborted request rejects with the
   * signal's reason (an `AbortError` unless the caller gave another), which
   * [isAbort] recognises: a request the caller superseded is not an engine
   * that could not be reached, and reporting it as one would put an
   * "unreachable" state on a screen whose only fault was being quick.
   */
  signal?: AbortSignal;
  /**
   * How a SUCCESSFUL body is read. `json` (the default) parses it; `text`
   * hands it over as the string the engine sent, for the one kind of answer
   * that is a file rather than a document: `GET /config?format=yaml`, which a
   * JSON parse turned into an answer the reader could not read
   * ([unreadAnswer]). A refusal is read as JSON either way, because every
   * refusal the engine writes is one.
   */
  read?: "json" | "text";
  /**
   * Whether this request is made FOR THE TAB'S READER, and so names them
   * (`readerHeaders`) and is refused `reader_changed` when the browser's
   * session is somebody else's. True unless the request's whole point is to
   * learn or change who the session is: the read of who it is, which is how
   * a tab refused for its reader learns who to be handed to, and the token
   * exchange, which signs somebody in. Either refused for naming the reader
   * would leave a tab nothing to be handed over with.
   */
  forReader?: boolean;
  /**
   * How long this request may take before it is abandoned, in milliseconds —
   * [REQUEST_TIMEOUT_MS] unless the caller's deadline differs and says so
   * here, rather than removing the deadline; the refusal it gets on expiry
   * names ITS deadline, not the default's. Longer for a path that is: `POST
   * /backup`, whose copy is synchronous and bounded by the size of the store
   * rather than by anything a screen decides, and the node gate
   * (`contract/gate.ts`). Shorter where waiting longer would outlive what the
   * request keeps: a seat's browser's take, renewal, release and hand-back
   * (`routes/live/browser/control/store.ts`), within the hold's lease, and a
   * batch of a person's input to it (`routes/live/browser/control/outbox.ts`),
   * which every later batch waits on.
   */
  timeoutMs?: number;
  /**
   * Whether the request may outlive its page: the browser finishes it after
   * the tab closes or navigates away, where it cancels an ordinary request
   * with the page. It is for the last word a page owes the engine as it goes,
   * sent from `pagehide`, as letting go of a seat's browser is; nothing is
   * left to read its answer, and the browser caps such a request's body (64
   * KiB across all of them in flight). Not the session's keepalive
   * (`keepalive.ts`), which renews the sign-in.
   */
  keepalive?: boolean;
  /**
   * Who asked for this request, where it was not the person's own press (a
   * plan Ask Crewlet works saving a key): the application's step-up dialog
   * says it in one line if the request is refused for a fresh proof.
   */
  stepUpRequestedBy?: string;
}

/** What the engine answered, whole: the status and entity-tag beside the body. */
export interface RestResponse {
  status: number;
  /**
   * The parsed JSON body, or null for an empty one (a 204, a 304). With
   * `read: "text"` a success's body is the text itself, empty included.
   */
  body: unknown;
  /**
   * The `ETag` header verbatim, quoted as the engine writes it, or null. The
   * config surface tags a document with its revision id, and `If-Match` takes
   * the tag back exactly as it was given.
   */
  etag: string | null;
  /** Whether the answer carried the engine's mark ([markedByEngine]). */
  marked: boolean;
  /**
   * Whether the engine marked the answer as never changing (`Cache-Control:
   * immutable`, internal/api/httpjson's Immutable): an answer whose bytes are
   * a function of what its request named, which a caller may keep and answer
   * the same request from without asking again. The transport keeps nothing
   * itself (see [request]); a caller that keeps answers reads this.
   */
  immutable: boolean;
}

/** Whether a response's `Cache-Control` names `immutable` (RFC 8246). */
function markedImmutable(headers: Headers): boolean {
  return (headers.get("Cache-Control") ?? "")
    .split(",")
    .some((directive) => directive.trim().toLowerCase() === "immutable");
}

/** A deadline as a person would say it: seconds under two minutes, minutes
 *  under two hours, else hours — a backup's twelve-hour wait read as "720
 *  minutes" is a number nobody reads at a glance. */
function waitWords(ms: number): string {
  const seconds = Math.round(ms / 1000);
  if (seconds < 120) return `${seconds} seconds`;
  const minutes = Math.round(seconds / 60);
  return minutes < 120 ? `${minutes} minutes` : `${Math.round(minutes / 60)} hours`;
}

/** Whether a rejection is the caller's own abort rather than a failure. */
export function isAbort(err: unknown): boolean {
  return (
    typeof err === "object" && err !== null && (err as { name?: unknown }).name === "AbortError"
  );
}

/** JSON is `application/json` and every `+json` type, merge patch included. */
function isJson(contentType: string): boolean {
  const essence = contentType.split(";")[0]!.trim().toLowerCase();
  return essence === "application/json" || essence.endsWith("+json");
}

/** The path with the caller's query parameters merged into its own. */
function withQuery(path: string, query: Record<string, QueryValue> | undefined): string {
  if (!query) return path;
  const at = path.indexOf("?");
  const params = new URLSearchParams(at < 0 ? "" : path.slice(at + 1));
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined) params.set(key, String(value));
  }
  const qs = params.toString();
  return (at < 0 ? path : path.slice(0, at)) + (qs ? `?${qs}` : "");
}

/**
 * The route a step-up is given at. Asking to confirm the confirmation would
 * be a dialog that reopens for ever, so a refusal there is the refusal.
 */
const STEP_UP_PATH = "/auth/step-up";

/**
 * `waiting`, or the caller's own abort if that comes first. A person can sit
 * at the confirmation for as long as they like, and a screen that gave up on
 * its request meanwhile must not be held to an answer it no longer wants.
 */
function unlessAborted<T>(waiting: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (!signal) return waiting;
  if (signal.aborted) return Promise.reject(signal.reason);
  return new Promise<T>((resolve, reject) => {
    const abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
    waiting.then(
      (value) => {
        signal.removeEventListener("abort", abort);
        resolve(value);
      },
      (err: unknown) => {
        signal.removeEventListener("abort", abort);
        reject(err);
      },
    );
  });
}

/** How many requests are out right now, and who is waiting for none to be. */
let inFlight = 0;
let settled: (() => void)[] = [];

/**
 * Resolves once no request this module sent is still out — at once when none
 * is.
 *
 * WHAT A SOCKET CLOSED 4401 WAITS FOR before it dials again. A step-up
 * REPLACES the session it was made from, so the engine ends the old one and
 * closes every socket it opened; the answer that sets the new cookie may
 * still be on its way, and a dial before it lands carries the cookie the
 * engine just ended and is refused — which would send a person who had just
 * proved who they are to the sign-in form.
 */
export function whenRequestsSettle(): Promise<void> {
  if (inFlight === 0) return Promise.resolve();
  return new Promise((resolve) => settled.push(resolve));
}

/** The wall-clock instant, in ms, the engine last answered a request here. */
let answeredAt = 0;

/**
 * When the engine last answered any request this module sent, in ms since
 * the epoch, or 0 for never. Any answer to a request carrying the session
 * cookie re-issues it once it is five minutes old, so a tab that has heard
 * from the engine this recently needs no keepalive (`keepalive.ts`).
 *
 * A STREAM COUNTS ONCE, when its answer arrives: a cookie is re-issued only
 * on an answer's headers, and what a stream sends after them carries none.
 * Counted per chunk, a stream kept the keepalive quiet for as long as it ran
 * while the session's idle deadline went unrenewed.
 */
export function lastAnsweredAt(): number {
  return answeredAt;
}

/**
 * The one request path, answering the status and entity-tag as well as the
 * body.
 *
 * NOT CACHED, EVER. Every answer here is either a write or a guarded read of
 * something that changes under the reader (a configuration revision, the
 * sealed store's names, an integration's requirements), and a heuristic cache
 * hit on one of those is a screen showing the company as it was. A 304 still
 * reaches the caller, when the caller sent the precondition that asks for it.
 *
 * # A step-up is confirmed HERE, and the refused request sent again
 *
 * A gesture refused `403 step_up_required` is asked of the person once —
 * through whatever confirms a step-up (`signin.ts`), however many requests
 * were refused together — and then REPLAYED: the same method, path, body and
 * headers, so a form that was being saved is saved, rather than lost to a
 * refusal its screen could only report. Once: a replay refused again is the
 * refusal. Every screen gets this by sending its writes through here, and no
 * screen implements it.
 *
 * The deadline is each ATTEMPT's, not the gesture's: the time a person spends
 * typing their password is not the engine taking too long.
 */
async function request(
  method: string,
  path: string,
  options: RequestOptions = {},
): Promise<RestResponse> {
  try {
    return await counted(method, path, options);
  } catch (err) {
    // THE ENGINE'S ASK ALONE: a gateway's JSON naming the code asks no person
    // to confirm anything ([RestError.unanswered]).
    const refused =
      err instanceof RestError &&
      !err.unanswered &&
      err.status === 403 &&
      err.code === "step_up_required";
    if (!refused || path.split("?")[0] === STEP_UP_PATH) throw err;
    const asked = confirmStepUp(options.stepUpRequestedBy);
    if (!(await unlessAborted(asked, options.signal))) throw err;
    return counted(method, path, options);
  }
}

/**
 * A header value as `fetch` has to be handed text: its UTF-8 bytes, one
 * character per byte.
 *
 * A HEADER VALUE IS BYTES. `fetch` takes it as a string of byte-sized
 * characters, refusing a character past U+00FF and sending U+0080 to U+00FF
 * as one byte each, while the engine reads what arrives as UTF-8 text (a Go
 * string). The header a person writes is a revision's summary (`X-Summary`,
 * the one channel a reload and a revert have): "Zurück" arrived with a byte
 * for its "ü" that no UTF-8 reader reads back, and an emoji threw before the
 * request was made. ASCII, which every other header is, is its own bytes and
 * passes unchanged.
 */
export function headerBytes(value: string): string {
  if (/^[\x00-\x7f]*$/.test(value)) return value;
  return Array.from(new TextEncoder().encode(value), (b) => String.fromCharCode(b)).join("");
}

/** One attempt, counted in flight for [whenRequestsSettle]. */
async function counted(
  method: string,
  path: string,
  options: RequestOptions,
): Promise<RestResponse> {
  inFlight++;
  try {
    return await attempt(method, path, options);
  } finally {
    inFlight--;
    if (inFlight === 0) {
      const waiting = settled;
      settled = [];
      for (const resolve of waiting) resolve();
    }
  }
}

/** One round trip — see [request] for what surrounds it. */
async function attempt(
  method: string,
  path: string,
  options: RequestOptions,
): Promise<RestResponse> {
  const {
    body,
    headers = {},
    query,
    signal,
    read = "json",
    timeoutMs = REQUEST_TIMEOUT_MS,
    forReader = true,
    keepalive,
  } = options;
  const contentType = options.contentType ?? (body === undefined ? undefined : "application/json");
  let encoded: string | Blob | undefined;
  if (body !== undefined) {
    // A BLOB IS BYTES, whatever type it is sent under: a project file picked
    // from disk as `application/json` was encoded as JSON, which spells any
    // Blob as `{}`, and the file's contents never left the browser.
    if (body instanceof Blob) {
      encoded = body;
    } else if (contentType && !isJson(contentType)) {
      if (typeof body !== "string" && !(body instanceof Blob)) {
        throw new TypeError(`rest.request: a ${contentType} body must be a string or a Blob`);
      }
      encoded = body;
    } else {
      encoded = JSON.stringify(body);
    }
  }

  // Refused before a round trip: a caller that already gave up has no use
  // for an answer, and sending the request anyway could still write.
  if (signal?.aborted) throw signal.reason;

  const init: RequestInit = {
    method,
    cache: "no-store",
    // Stated rather than left to the default, because it is the whole of how
    // this request is authenticated: the session cookie, sent to this origin
    // and to no other.
    credentials: "same-origin",
    headers: {
      ...(contentType ? { "Content-Type": contentType } : {}),
      ...Object.fromEntries(Object.entries(headers).map(([k, v]) => [k, headerBytes(v)])),
      // READ AT EACH ATTEMPT, a step-up's replay included, and LAST, so no
      // caller's header can name somebody else in its place.
      ...(forReader ? readerHeaders() : {}),
    },
    ...(encoded === undefined ? {} : { body: encoded }),
    ...(keepalive ? { keepalive } : {}),
  };

  // ABORTED RATHER THAN AWAITED FOR EVER, see [REQUEST_TIMEOUT_MS]. The
  // deadline and the caller's signal abort ONE controller, because a fetch
  // takes one signal; which of them fired decides what the rejection says.
  //
  // BOTH STAY ARMED UNTIL THE BODY HAS BEEN READ, not only until the headers
  // arrive. A fetch resolves on the status line, and an engine that sends its
  // headers and then stalls, or a connection that drops half way through a
  // body, would otherwise leave a request no deadline and no caller could end.
  const controller = new AbortController();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);
  const forward = () => controller.abort(signal?.reason);
  signal?.addEventListener("abort", forward, { once: true });

  // Why a request ended before it had an answer, as the one rejection a
  // caller can act on: its own abort, the deadline, or an engine it never
  // fully heard from.
  const unanswered = (err: unknown): unknown => {
    if (signal?.aborted) return signal.reason;
    return timedOut
      ? new RestError(0, {
          detail: `the engine did not answer within ${waitWords(timeoutMs)}`,
        })
      : offline(err);
  };

  let response: Response;
  let text: string;
  try {
    try {
      response = await fetch(location.origin + withQuery(path, query), {
        ...init,
        signal: controller.signal,
      });
    } catch (err) {
      throw unanswered(err);
    }
    // A 204, a 304 and a body-less 200 are all real answers, and each reads
    // as an empty string. A body that FAILS to read is not one of them: it is
    // a connection that dropped part way through, which says nothing about
    // what the engine did, so it is status 0 like any other request that was
    // never fully answered. Reading it as an empty body turned a write whose
    // outcome is unknown into a success with no body.
    try {
      text = await response.text();
    } catch (err) {
      throw unanswered(err);
    }
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", forward);
  }

  answeredAt = Date.now();

  // 304 IS NOT A REFUSAL. It answers a conditional read whose precondition
  // the caller wrote, and it means the representation the caller holds is
  // still current.
  if (!response.ok && response.status !== 304) throw await refused(response, text);

  if (read === "text" && response.ok) {
    return {
      status: response.status,
      body: text,
      etag: response.headers.get("ETag"),
      marked: markedByEngine(response.headers),
      immutable: markedImmutable(response.headers),
    };
  }

  let parsed: unknown = null;
  if (text !== "") {
    try {
      parsed = JSON.parse(text);
    } catch {
      // A success cut short, or not the engine's JSON: a broken answer
      // either way, so an error rather than a silent null ([readRefusal]).
      throw await readRefusal(response, text);
    }
  }
  return {
    status: response.status,
    body: parsed,
    etag: response.headers.get("ETag"),
    marked: markedByEngine(response.headers),
    immutable: markedImmutable(response.headers),
  };
}

/** The body alone, for the callers that need nothing else. */
async function bodyOf(method: string, path: string, options?: RequestOptions): Promise<unknown> {
  return (await request(method, path, options)).body;
}

/**
 * How long a download may take, from its request to its last byte.
 *
 * FIFTEEN MINUTES, not [REQUEST_TIMEOUT_MS]: a project's largest file is a
 * gibibyte, and that is fourteen minutes at ten megabits a second. A deadline
 * sized for a JSON answer would abandon every large download part way.
 */
export const DOWNLOAD_TIMEOUT_MS = 15 * 60_000;

/**
 * A file's bytes, fetched as a blob over the session cookie.
 *
 * NOT A LINK. A plain `<a href>` would carry the cookie too, but its answer is
 * the browser's to handle: a refusal would be saved to disk as the file — the
 * engine's JSON envelope under the file's own name — and a lost session would
 * download a 401 rather than sending the reader to sign in. Fetched here, a
 * refusal is read as every one is ([refused]), with its `Retry-After`, and the
 * engine's `401` sends the reader to sign in exactly as a request's does.
 *
 * NOT COUNTED IN FLIGHT ([whenRequestsSettle]): a download may run for
 * [DOWNLOAD_TIMEOUT_MS], and a socket closed 4401 waits for the requests that
 * could be carrying a new cookie — a GET of a file sets none.
 */
async function blob(path: string, signal?: AbortSignal): Promise<Blob> {
  if (signal?.aborted) throw signal.reason;
  const controller = new AbortController();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, DOWNLOAD_TIMEOUT_MS);
  const forward = () => controller.abort(signal?.reason);
  signal?.addEventListener("abort", forward, { once: true });
  // Why the download ended before its last byte: the caller's own abort, the
  // deadline, or an engine it never fully heard from.
  const unanswered = (err: unknown): unknown => {
    if (signal?.aborted) return signal.reason;
    return timedOut
      ? new RestError(0, {
          detail: `the download did not finish within ${waitWords(DOWNLOAD_TIMEOUT_MS)}`,
        })
      : offline(err);
  };
  try {
    let response: Response;
    try {
      response = await fetch(location.origin + path, {
        method: "GET",
        cache: "no-store",
        // The whole of how this download is authenticated, as for [request].
        credentials: "same-origin",
        // MADE FOR THE TAB'S READER, as every request is (see [request]):
        // the file is one their screen listed.
        headers: readerHeaders(),
        signal: controller.signal,
      });
    } catch (err) {
      throw unanswered(err);
    }
    answeredAt = Date.now();
    if (!response.ok) throw await refused(response);
    try {
      return await response.blob();
    } catch (err) {
      // CUT SHORT. The engine sends a file's length before its bytes and
      // closes the connection when it cannot finish, so a body that fails
      // to read is a download that did not complete — never a smaller file.
      throw unanswered(err);
    }
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener("abort", forward);
  }
}

/** What [openStream] is asked: what its caller reads, and what it sends beside. */
export interface StreamOptions {
  /** The media type the caller reads, sent as `Accept`. */
  accept: string;
  headers?: Record<string, string>;
  /** Appended to the path's query string; `undefined` values are skipped. */
  query?: Record<string, QueryValue>;
  signal?: AbortSignal;
}

/** A long-lived answer, opened: its bytes as they arrive, and what its headers said. */
export interface OpenedStream {
  /**
   * The body's next chunk, or null once it ended. A read that fails rejects
   * as an unanswered request does: the caller's abort, or status 0.
   */
  read: () => Promise<Uint8Array | null>;
  /**
   * The engine answered `204 No Content`: there is nothing to read and
   * nothing will follow, the event-stream answer that says not to dial again.
   */
  noContent: boolean;
  /** The answer's `Content-Type` as it came, "" where it named none. */
  contentType: string;
  /** Whether the answer carried the engine's mark ([markedByEngine]). */
  marked: boolean;
}

/**
 * A long-lived answer, opened for its caller to read as it arrives: the
 * Dashboard Assistant's turn stream ([stream]) and a seat's browser's frames
 * (`browserStream.ts`).
 *
 * THE SAME CREDENTIAL AND THE SAME REFUSALS as every request here: the
 * session cookie and nothing else, the tab's reader named last
 * ([readerHeaders], so a browser that changed hands is refused
 * `reader_changed` and the tab handed over), no browser cache in front of it,
 * and a refusal read as every one is ([refused]), the engine's `401` sending
 * the reader to sign in exactly as a request's does. Only the ANSWER has a deadline
 * ([REQUEST_TIMEOUT_MS]): its status line, and a refusal's body, which is
 * read whole within it as a request's is. A stream's body runs for as long
 * as the engine keeps it open, and the caller decides when a quiet stream has
 * stalled, since only the caller knows how often the engine promised to speak.
 *
 * NOT COUNTED IN FLIGHT ([whenRequestsSettle]), for a download's reason: a
 * stream may run for minutes, and it sets no cookie.
 */
export async function openStream(path: string, options: StreamOptions): Promise<OpenedStream> {
  const { accept, headers = {}, query, signal } = options;
  if (signal?.aborted) throw signal.reason;
  const controller = new AbortController();
  let timedOut = false;
  const timer = setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, REQUEST_TIMEOUT_MS);
  const forward = () => controller.abort(signal?.reason);
  signal?.addEventListener("abort", forward, { once: true });
  const unanswered = (err: unknown): unknown => {
    if (signal?.aborted) return signal.reason;
    return timedOut
      ? new RestError(0, {
          detail: `the engine did not answer within ${waitWords(REQUEST_TIMEOUT_MS)}`,
        })
      : offline(err);
  };
  const release = () => signal?.removeEventListener("abort", forward);
  let response: Response;
  try {
    response = await fetch(location.origin + withQuery(path, query), {
      method: "GET",
      cache: "no-store",
      // The whole of how this stream is authenticated, as for [request].
      credentials: "same-origin",
      headers: { Accept: accept, ...headers, ...readerHeaders() },
      signal: controller.signal,
    });
  } catch (err) {
    clearTimeout(timer);
    release();
    throw unanswered(err);
  }
  // ANSWERED ONCE, here, and never per chunk ([lastAnsweredAt]).
  answeredAt = Date.now();
  const contentType = response.headers.get("Content-Type") ?? "";
  const marked = markedByEngine(response.headers);
  // NO CONTENT IS AN ANSWER, not an unreadable one: a browser hands a 204
  // no body, and reading it as a failure would dial it again.
  if (response.status === 204) {
    clearTimeout(timer);
    release();
    return { read: async () => null, noContent: true, contentType, marked };
  }
  if (!response.ok || response.body === null) {
    // A REFUSAL'S BODY IS STILL THE ANSWER, read under its deadline: a
    // gateway that sends a status and never finishes the body held the
    // caller, whose stall is armed only once a stream is open, for ever.
    let text: string;
    try {
      text = await response.text();
    } catch (err) {
      throw unanswered(err);
    } finally {
      clearTimeout(timer);
      release();
    }
    throw await refused(response, text);
  }
  clearTimeout(timer);
  const reader = response.body.getReader();
  // AN ABORT ENDS A READ IN FLIGHT: a body whose connection a proxy dropped
  // without a word never errors, so a caller that judged the stream stalled
  // must be able to end the read it is waiting on.
  controller.signal.addEventListener(
    "abort",
    () => {
      reader.cancel(controller.signal.reason).catch(() => {});
    },
    { once: true },
  );
  return {
    noContent: false,
    contentType,
    marked,
    async read() {
      let chunk: ReadableStreamReadResult<Uint8Array>;
      try {
        chunk = await reader.read();
      } catch (err) {
        release();
        throw unanswered(err);
      }
      if (chunk.done) {
        release();
        return null;
      }
      return chunk.value;
    },
  };
}

/** A text stream being read: the next chunk, or null once the engine ended it. */
export interface TextStream {
  next: () => Promise<string | null>;
  /**
   * The engine answered `204 No Content`: there is nothing to read and
   * nothing will follow, the event-stream answer that says not to dial again.
   */
  noContent: boolean;
}

/**
 * A long-lived text answer, read as it arrives: the Dashboard Assistant's
 * turn stream (`assistant.ts`), whose bytes are server-sent events, opened as
 * every stream is ([openStream]) and decoded as UTF-8 across its chunks.
 */
async function stream(
  path: string,
  options: { headers?: Record<string, string>; signal?: AbortSignal } = {},
): Promise<TextStream> {
  const opened = await openStream(path, { ...options, accept: "text/event-stream" });
  if (opened.noContent) return { next: async () => null, noContent: true };
  const decoder = new TextDecoder();
  return {
    noContent: false,
    async next() {
      const chunk = await opened.read();
      if (chunk === null) {
        const tail = decoder.decode();
        return tail === "" ? null : tail;
      }
      return decoder.decode(chunk, { stream: true });
    },
  };
}

export const rest = {
  /**
   * The whole answer: status, entity-tag and body. For a caller that sends a
   * precondition, reads a tag, cancels, or branches on a success status.
   */
  request,
  /** A read's body. `signal` is the loader's: `lib/useRest.ts` aborts a read
   *  it superseded, and a screen reads through that rather than calling this. */
  get: (path: string, signal?: AbortSignal) => bodyOf("GET", path, { signal }),
  post: (path: string, body?: unknown, headers?: Record<string, string>) =>
    bodyOf("POST", path, { body: body ?? {}, headers }),
  put: (path: string, body?: unknown, headers?: Record<string, string>) =>
    bodyOf("PUT", path, { body: body ?? {}, headers }),
  patch: (path: string, body?: unknown, headers?: Record<string, string>) =>
    bodyOf("PATCH", path, { body: body ?? {}, headers }),
  /**
   * THE BODY IS THE VALUE, not a document carrying one.
   *
   * `PUT /secrets/{name}` takes the credential as raw bytes, deliberately: a
   * credential is arbitrary text — a PEM key has newlines, a token can hold
   * anything — and an encoding step between the operator and the byte
   * sequence the vendor compares is a 401 nobody can explain. Sending it
   * through `put` would seal the JSON quotes into the credential.
   */
  putText: (path: string, value: string) =>
    bodyOf("PUT", path, { body: value, contentType: "text/plain; charset=utf-8" }),
  /**
   * A file's bytes as the body, under the file's own type (or
   * `application/octet-stream` where the browser knows none): an artifact's
   * picture moving through the engine's transfer route.
   */
  putBytes: (path: string, value: Blob) =>
    bodyOf("PUT", path, { body: value, contentType: value.type || "application/octet-stream" }),
  // DELETE CARRIES A BODY HERE, which is unusual and deliberate: a
  // disconnect is not one act but a family of them, and which one it is —
  // whether the accounts go too, whether to stop waiting for a third-party
  // app that will never answer — are inputs to the deletion rather than
  // separate routes. Passing them as query parameters would put a destructive
  // choice in a proxy log.
  del: (path: string, body?: unknown, headers?: Record<string, string>) =>
    bodyOf("DELETE", path, { body, headers }),
  /** A file's bytes — see [blob]. */
  blob,
  /** A long-lived text answer, read as it arrives (see [stream]). */
  stream,
};
