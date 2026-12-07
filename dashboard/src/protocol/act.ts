/**
 * The dashboard's one write: a change, made as the principal this browser's
 * session resolves to (ADR-0024).
 *
 * EVERY BUTTON THAT CHANGES THE COMPANY COMES THROUGH HERE, and here goes to
 * exactly one route — `POST /operator/act/{tool}` — where the engine runs the
 * same operator tool a person's own assistant would, decided by the one
 * authority table and attributed the way every surface attributes a write: a
 * person the identity directory binds to a seat writes as that seat, and a
 * credential nobody is bound through writes under its own login. There is no
 * second write path to keep in step with it: `app/source.test.ts` holds every
 * `act(` to a literal tool, `protocol/transport.test.ts` holds every network
 * read to `src/protocol/`, and `contract/actions.ts` is the whole vocabulary,
 * held against the engine's catalogue by a Go gate.
 *
 * THE CREDENTIAL IS THE SESSION COOKIE, as for every request `rest.ts` makes:
 * this module holds nothing a script could read. The engine's `401` is noted
 * there as a session that needs a sign-in, and a `403 step_up_required` is
 * confirmed and the SAME request replayed there — so a press refused for a
 * stale proof is made once the person has confirmed who they are, under the
 * same operation. And every press names the tab's reader there, so a press —
 * or a Retry — from a tab whose browser somebody else has signed in to since
 * is refused `reader_changed` unrun rather than made as them, and the tab is
 * handed over.
 *
 * # What an answer can be, and what each tells a person
 *
 *  - `applied` — the record landed at `position`, and this tab's read floor
 *    for its domain rose to it (`protocol/session.ts`), so every read after
 *    this one includes it;
 *  - `pending` — the engine accepted it and this node has not applied it
 *    yet: the floor rises, and the reads wait for it;
 *  - `unknown` — nobody can say whether it landed: the connection dropped
 *    after the request left, a gateway gave up, or the engine itself said so.
 *    ASKED AGAIN HERE under the same `opId` after the wait the engine named
 *    on it, up to [CONFIRM_ASKS] times, which finds the first attempt's write
 *    rather than making a second; one that named no wait (a lost answer, an
 *    unvouched outcome, a zero), or still unknown, is the person's to retry,
 *    under the same `opId` again;
 *  - `refused` — the engine said no, with a code from `contract/errors.ts`
 *    and the sentence a person is shown for it.
 *
 * AND IT NEVER THROWS for an answer, a refusal or a lost connection — those
 * are all values a screen renders. It rejects only for the caller's own
 * abort, which is not an answer at all.
 */

// RELATIVE, not through `~`: protocol/ is also built alone as protocol.js,
// where the alias does not exist.
import { ACTIONS } from "../contract/actions.ts";
import { session, type SessionDomain, type SessionFloors } from "./session.ts";
import { layoutOpID } from "./gate.ts";
import { isAbort, pathSegment, rest, RestError } from "./rest.ts";
import { retryAfterMs } from "./retry.ts";
import {
  CONNECTION_DROPPED,
  writeFailed,
  writeLanded,
  type ActErrorCode,
  type Caveat,
  type CaveatAction,
} from "./writeOutcome.ts";
import type { Remedy } from "./remedy.ts";
import { refusedFieldSentence } from "./refusedFields.ts";

/** A change the dashboard may make: a key of `contract/actions.ts`. */
export type ActionTool = keyof typeof ACTIONS;

/** The arguments a screen may pass for one change — only those its row names. */
export type ActionArgs<T extends ActionTool> = {
  [K in (typeof ACTIONS)[T]["args"][number]]?: unknown;
};

/** A refusal the act transport can answer with. */
export type { ActErrorCode };

/** What a landed write says beside its outcome, in a person's words. */
export type { Caveat, CaveatAction };

// EVERY ROW'S DOMAIN IS A LOG A READ CAN WAIT ON, checked by the compiler: a
// domain spelled wrong in the table would raise a floor no question reads.
const ROWS: {
  readonly [T in ActionTool]: {
    readonly domain: SessionDomain | null;
    readonly refreshes: readonly string[];
  };
} = ACTIONS;

/** What a change came to. */
export type ActResult =
  | {
      kind: "applied" | "pending";
      tool: ActionTool;
      /** The operation the change was made under — what a retry sends again. */
      opId: string;
      /** Where the record landed; null for a write that appended nothing. */
      position: string | null;
      domain: SessionDomain | null;
      /**
       * The tool's own answer, without its `warnings`: those are worded for a
       * model, and the engine answers them in `caveats` for a person.
       */
      receipt: unknown;
      /** What the write says beside its outcome, in a person's words. */
      caveats: Caveat[];
    }
  | {
      kind: "unknown";
      tool: ActionTool;
      opId: string;
      /** What is known about why nobody knows. */
      reason: string;
      /**
       * The wait the engine named before the same press may be sent again,
       * in milliseconds (`retryAfterMs`); absent where it named none.
       */
      retryAfterMs?: number;
    }
  | {
      kind: "refused";
      tool: ActionTool;
      opId: string;
      /** The engine's code, or `""` for a refusal that carried none this build knows. */
      code: ActErrorCode | "";
      /** The sentence a person is shown. */
      sentence: string;
      /**
       * The engine's `detail` where it is written for the person
       * (`writeOutcome.ts`'s `WORDED_FOR_A_PERSON`, ADR-0060), and `""` where
       * it sent none or wrote it for whoever built the request. Where there is
       * one it is also the sentence above (`writeOutcome.ts`'s `sentenceOf`); a
       * screen that shows the engine's words for every refusal reads it here
       * (`answer_knowledge`).
       */
      detail: string;
      /** The engine's own remedy, where it sent one. */
      hint: string;
      /**
       * GITLET's own word for a refusal of one of its writes
       * (`refusal` on the answer: `head_moved`, `target_moving`, …), or `""`.
       * Several share one class, so a screen that answers each in its own
       * words — the merge controls — reads this, never the sentence.
       */
      hostRefusal: string;
      /** The field an `invalid` refusal named (`writeOutcome.ts`), or none. */
      fields: string[];
      /**
       * On a refusal on AUTHORITY, the grants any ONE of which would have
       * admitted the caller — read from the answer, never named by a screen.
       * Empty everywhere else.
       */
      grants: string[];
      /**
       * On a refusal on AUTHORITY, the rule that decided it; "" everywhere
       * else. Beside the grants it says whether they are a way past it.
       */
      reason: string;
      /**
       * Whether sending it again may succeed: the engine refused for the
       * NODE rather than the request, and said waiting can change that. A
       * retry sends the same operation.
       */
      retryable: boolean;
      /**
       * The wait the engine named before the same press may land, in ms
       * (`retryAfterMs`); present exactly where [retryable] is, and what a
       * press sent again on its own waits.
       */
      retryAfterMs?: number;
      /** Where the limit that caused it is changed, for a refusal a limit caused (a spent budget, a model at its usage limit). */
      remedy: Remedy | null;
    };

export interface ActOptions {
  /**
   * The gesture's operation key. Minted once per press ([newActOpID]) and
   * sent again, unchanged, on a retry of that press — never minted per
   * attempt, or a retry would be a second write.
   */
  opId?: string;
  signal?: AbortSignal;
  /** The floors a write raises. The tab's own unless a suite brings one. */
  floors?: SessionFloors;
  /** Called before each wait to ask an unknown answer again ([CONFIRM_ASKS]). */
  onRecheck?: () => void;
}

/**
 * How many times an unknown answer is asked again under its key, each after
 * the wait the engine named on it; an answer naming none is never asked again
 * on a timer, since no wait the client picks is the engine's.
 *
 * THREE: the engine names two seconds for a write it could not decide
 * (`authz.RetryUndecidedSeconds`), and a write that lands under a slow store
 * shows within a second or two (a broker stall is a few); past three such
 * waits, about six seconds, a person is better offered the Retry.
 */
export const CONFIRM_ASKS = 3;

/** Resolves after ms, or rejects as an abort ([isAbort]) once signal aborts. */
function pause(ms: number, signal?: AbortSignal): Promise<void> {
  const aborted = () => new DOMException("The press was abandoned.", "AbortError");
  return new Promise((done, fail) => {
    if (signal?.aborted) return fail(aborted());
    const stop = () => {
      clearTimeout(timer);
      fail(aborted());
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", stop);
      done();
    }, ms);
    signal?.addEventListener("abort", stop, { once: true });
  });
}

/**
 * A fresh operation key: a UUIDv7, stamped with the instant the gesture began.
 *
 * VERSION 7 BECAUSE THE ENGINE READS THE INSTANT. The key travels in the
 * `Idempotency-Key` header, which the act route REQUIRES and holds to the
 * engine's operation-id grammar (`statelog.CheckCallerOpID`); the operation's
 * mint instant is the key's own, and it is what the engine uses to decide
 * whether its operation ledger can still vouch for a retry. A key carrying no
 * instant is refused `op_id_invalid`. The layout is the engine's operation-id
 * grammar with no name ([layoutOpID]), so there is one encoder rather than
 * two. The engine then scopes the key by the principal that sent it, so a key
 * somebody copied names an operation of theirs, never this person's.
 *
 * `crypto.getRandomValues`, never `crypto.randomUUID`: the second exists only
 * in a secure context, and a node's dashboard reached at
 * `http://10.0.0.4:8000` is not one — every write there would throw.
 */
export function newActOpID(now: number = Date.now()): string {
  return layoutOpID(now, crypto.getRandomValues(new Uint8Array(10)), "");
}

/**
 * Make one change, as the signed-in principal.
 *
 * The body is `{args}` as JSON — the engine refuses any other content type,
 * which is what keeps a cross-site form from reaching a write — and the
 * operation rides the `Idempotency-Key` header, where every surface that
 * takes one reads it.
 */
export async function act<T extends ActionTool>(
  tool: T,
  args: ActionArgs<T>,
  options: ActOptions = {},
): Promise<ActResult> {
  // AN ARGUMENT ITS ROW DOES NOT NAME is the screen's mistake, refused before
  // anything is sent: a conditional spread (`...(x ? { a } : {})`) escapes
  // ActionArgs' own check, and a row that lies is a contract nothing holds.
  const named: readonly string[] = ACTIONS[tool].args;
  const stray = Object.keys(args).filter((k) => !named.includes(k));
  if (stray.length > 0) {
    throw new Error(`act: ${tool}'s row in contract/actions.ts names no ${stray.join(", ")}`);
  }
  const opId = options.opId ?? newActOpID();
  let result = await attempt(tool, args, opId, options);
  // ONLY A LANDED ANSWER SETTLES IT: a refusal of the same key asked again may
  // be the first attempt's own effect (a name it took), so it stays unknown.
  // A write keyed on state rather than the key is never asked again.
  const reask = (ACTIONS[tool] as { reask?: boolean }).reask !== false;
  for (let asked = 0; reask && asked < CONFIRM_ASKS; asked++) {
    if (result.kind !== "unknown" || result.retryAfterMs === undefined) break;
    options.onRecheck?.();
    await pause(result.retryAfterMs, options.signal);
    const again = await attempt(tool, args, opId, options);
    if (again.kind === "refused") break;
    result = again;
  }
  return result;
}

/** One request of a press to the act route, and what its answer came to. */
async function attempt<T extends ActionTool>(
  tool: T,
  args: ActionArgs<T>,
  opId: string,
  options: ActOptions,
): Promise<ActResult> {
  const floors = options.floors ?? session;
  const unknown = (reason: string): ActResult => ({ kind: "unknown", tool, opId, reason });

  let body: unknown;
  try {
    ({ body } = await rest.request("POST", `/operator/act/${pathSegment(tool)}`, {
      body: { args },
      contentType: "application/json",
      headers: { "Idempotency-Key": opId },
      signal: options.signal,
    }));
  } catch (err) {
    if (isAbort(err)) throw err;
    if (!(err instanceof RestError)) return unknown(CONNECTION_DROPPED);
    return refusalOf(tool, opId, err, floors);
  }

  // WHAT THE ANSWER MEANS is the one interpreter's (`writeOutcome.ts`), which
  // the assistant's approvals read too.
  const landed = writeLanded(body);
  if (landed.kind === "unknown") return unknown(landed.reason);
  const { domain, refreshes } = ROWS[tool];
  floors.written(domain, landed.position, refreshes);
  return {
    kind: landed.kind,
    tool,
    opId,
    position: landed.position,
    domain,
    receipt: landed.receipt,
    caveats: landed.caveats,
  };
}

/** What a refusal, or a request that never got an answer, came to. */
function refusalOf(
  tool: ActionTool,
  opId: string,
  err: RestError,
  floors: SessionFloors,
): ActResult {
  const failed = writeFailed(err);
  if (failed.kind === "unknown") {
    // THE ENGINE'S WAIT, where its 503 named one; none for no answer at all.
    const wait = err.retryHint === null ? null : retryAfterMs(err.retryHint);
    return {
      kind: "unknown",
      tool,
      opId,
      reason: failed.reason,
      ...(wait === null ? {} : { retryAfterMs: wait }),
    };
  }
  // THE SCREEN IS OUT OF DATE: ask again every question the write would have
  // moved, without raising a floor, since nothing of this tab's landed.
  if (failed.lookAgain) {
    const { domain, refreshes } = ROWS[tool];
    floors.written(domain, null, refreshes);
  }
  const { lookAgain: _lookAgain, ...refused } = failed;
  // THE VALUE REFUSED, named: the class's "Check what was entered" blames the
  // person for a value they may never have entered ([refusedFieldSentence]).
  const named =
    refused.code === "invalid" && refused.detail === "" && refused.fields.length > 0
      ? refusedFieldSentence(tool, refused.fields)
      : null;
  return { ...refused, ...(named ? { sentence: named } : {}), tool, opId };
}
