/**
 * The dry-run check: when the builder asks the engine about the draft, what
 * the answer means, and what saving is allowed to do meanwhile.
 *
 * THE ENGINE IS THE VALIDATOR, SO IT IS ASKED OFTEN AND ASKED EXACTLY. Every
 * change to the draft (an operation, an undo, a redo, a rebase, a discard, a
 * load) moves its GENERATION, and the check that answers for a generation is
 * the only one whose answer is used: a request is aborted as soon as a newer
 * generation supersedes it, and an answer that still arrives for an older one
 * is dropped. Each answer travels with the document that was sent, because
 * the problems in it name paths in THAT document.
 *
 * A PURE STATE MACHINE, AND A SMALL DRIVER. [transition] takes the state and
 * one event and returns the next state with the effects to perform (send,
 * abort, wake me at). [CheckRunner] performs them with an injected clock and
 * transport. The machine is where every rule is, and every rule is tested
 * without a timer or a socket.
 *
 * ONE REQUEST IN FLIGHT. A dry run validates and derives the whole company, so
 * two in flight for one tab would only race to be dropped.
 *
 * STATES. `checking` while an answer for the current generation is due;
 * `clean` and `problems` for a validated draft; `conflict` when the engine
 * holds a newer revision than the draft's base (a 409, a 412, or a dry run
 * reporting a different base); `guarded` when it refused this browser on
 * authority (401 or 403, carrying the refusal's code); `unchecked` when no
 * answer said whether the draft is valid: the engine's answer never arrived,
 * or the engine failed (status 0, or a 5xx), each said apart by its `why`. A
 * draining node's `503 draining` is one of those, deliberately: the drain
 * ends, so the retry reaches a peer behind a load balancer, or this node once
 * it has restarted. So is a starting node's `503 starting`, for the same
 * reason the other way round: the node is about to serve, and the retry
 * reaches it once it does. So is a `503 engine_failed`, since the server starts
 * its engine again by itself, and a `503 engine_stopped`, since somebody may start
 * it, or a load balancer finds a peer. And so is a `503 seat_holders_unavailable` that
 * names a wait: the node could not read just now who holds the seats the
 * draft removes, so it stored nothing, and the retry asks again once it can.
 * Each of those names its wait, and the retry waits exactly that.
 *
 * TWO OF THEM HALT. `conflict` and `guarded` do not change by asking again
 * on their own: the answer to the next check is the same refusal. So a change
 * to the draft in one of them sends nothing, and checking resumes only on a
 * reset (a load, an updated draft, a change of reader, or the person asking).
 * A step-up the person declined ([STEP_UP_REQUIRED]) is the one refusal they
 * lift on the spot: the transport asks them to confirm again whenever the
 * check is sent again, which is theirs to ask for, never a timer's — a
 * dialog that reopened at every keystroke would be one they could not leave.
 *
 * `unchecked` IS ASKED AGAIN WHEN THE ENGINE SAYS, never sooner on a wait of
 * the builder's own. An answer the engine gave names its wait in its `503`'s
 * `Retry-After` (a drain's thirty seconds), read by `retryAfterMs`; one naming
 * none (a `503` without it, a `500`) is a node no wait repairs, so nothing asks
 * again on a timer and the next change is a fresh question. Only a check the
 * engine never answered (no connection, or something in front of it) backs
 * off: [backoffDelay], doubling per consecutive one up to a cap, so a network
 * that is down is not hammered with requests that each wait out the deadline.
 * Changes made while a retry is due ride it instead of scheduling their own.
 */

import type { ConfigProblem, ConfigWarning, Derived, DryRunResult } from "~/protocol/index.ts";
import {
  classifyConfigRefusal,
  unsettledSentence,
  type ConfigConflictReason,
  type ConfigNotServing,
} from "~/protocol/configAnswer.ts";
import { retryAfterMs } from "~/protocol/retry.ts";
import type { IndexedDocument } from "./document.ts";
import { isRecord } from "./json.ts";
import type {
  BuilderMode,
  Clock,
  CancelTimer,
  ConfigRequest,
  ConfigTransport,
  HttpAnswer,
} from "./transport.ts";

/**
 * How long the draft must stay unchanged before it is checked.
 *
 * An operation is a discrete act (a dialog confirmed, a drop, a key press;
 * the node editor applies a whole form as one operation, so typing is not a
 * stream of them), and the answer to a single act should arrive while the
 * operator is still looking at what they did. What must coalesce is a burst:
 * a held Alt+Down or Ctrl+Z repeats at the platform's key-repeat interval,
 * about 30 to 50 ms, after an initial delay of 250 ms or more. Three hundred
 * milliseconds sits above the repeat interval, so a held key sends one check
 * when it is released rather than one per repeat, and well under the half
 * second after which a response to an action stops feeling like its result.
 */
export const CHECK_DEBOUNCE_MS = 300;

/**
 * The wait before the first retry after a check the engine never answered. One
 * second is long enough not to spin against a refused connection and short
 * enough to recover as soon as a restarting engine accepts one.
 */
export const CHECK_BACKOFF_BASE_MS = 1_000;

/**
 * The longest wait between retries: `REQUEST_TIMEOUT_MS` in `protocol/rest.ts`,
 * the longest a single attempt may itself take, so an engine that recovers is
 * never noticed later than one more attempt would have taken to fail.
 */
export const CHECK_BACKOFF_MAX_MS = 30_000;

/** The wait before retry `failures` (1 for the first). */
export function backoffDelay(failures: number): number {
  const exponent = Math.max(0, failures - 1);
  return Math.min(CHECK_BACKOFF_MAX_MS, CHECK_BACKOFF_BASE_MS * 2 ** Math.min(exponent, 30));
}

export type CheckStatus =
  "checking" | "clean" | "problems" | "conflict" | "guarded" | "managed" | "unchecked";

/**
 * Why a check was left unchecked, which is what the toolbar says: the
 * engine's answer never arrived, what came back under its mark could not be
 * read (`unread`), the engine failed, the node serves no request now
 * ([ConfigNotServing]), or it could not read, for now, something the check
 * needs (`unavailable`: who holds the seats the draft removes). Every one lets
 * a save through ([checkRetry] says when each is asked again).
 */
export type UncheckedWhy =
  "unanswered" | "unread" | "failed" | ConfigNotServing["kind"] | "unavailable";

/**
 * Why the engine holds a revision the draft was not built on: every reason
 * a `/config` refusal names (`protocol/configAnswer.ts`), and one only a
 * check can see.
 */
export type ConflictReason =
  | ConfigConflictReason
  /** A dry run validated against a base other than the draft's. */
  | "base_moved";

/** What one answered check means. */
export type CheckOutcome =
  | {
      readonly status: "clean";
      readonly warnings: readonly ConfigWarning[];
      readonly derived: Derived | null;
    }
  | {
      readonly status: "problems";
      /** Never empty: a refusal carrying none is given one at document level from its detail. */
      readonly problems: readonly ConfigProblem[];
      readonly derived: Derived | null;
      readonly code: string;
      readonly hint: string;
    }
  | {
      readonly status: "conflict";
      readonly reason: ConflictReason;
      readonly currentRevisionId: string | null;
    }
  | { readonly status: "guarded"; readonly code: string }
  /** Another system manages the document, and this credential is not it (ADR-0030). */
  | { readonly status: "managed"; readonly managedBy: readonly string[] }
  | {
      readonly status: "unchecked";
      readonly why: UncheckedWhy;
      /** The status that came back; 0 where nothing did. */
      readonly answerStatus: number;
      readonly detail: string;
    };

/**
 * What an unchecked answer was, in one sentence: [unsettledSentence] for the
 * engine's own two, and for a condition waiting clears the engine's own
 * sentence, which says what it could not read and that nothing was written.
 */
export function uncheckedSentence(outcome: Extract<CheckOutcome, { status: "unchecked" }>): string {
  switch (outcome.why) {
    case "draining":
      return "This node is draining.";
    case "starting":
      return "This node is still starting.";
    case "engine_failed":
      return "This node’s engine can’t run.";
    case "engine_stopped":
      return "This node was stopped.";
    case "unavailable":
      return outcome.detail;
    case "unanswered":
    case "unread":
    case "failed":
      return unsettledSentence({
        kind: "unsettled",
        answered: outcome.why === "failed",
        ...(outcome.why === "unread" ? { unreadUnderMark: true } : {}),
        status: outcome.answerStatus,
        detail: outcome.detail,
      });
  }
}

/**
 * The code of a `guarded` refusal that is a step-up the person declined: the
 * transport (`protocol/rest.ts`) asked them to confirm who they are and they
 * did not. Not a grant they lack and not the tab changing hands, so it is
 * worded, offered and kept as neither.
 */
export const STEP_UP_REQUIRED = "step_up_required";

const text = (value: unknown): string => (typeof value === "string" ? value : "");
const list = <T>(value: unknown): readonly T[] => (Array.isArray(value) ? (value as T[]) : []);
const derivedOf = (value: unknown): Derived | null =>
  isRecord(value) ? (value as unknown as Derived) : null;

/**
 * What an answer to a check means for a draft built on `baseRevision`, of the
 * unit a lead's draft is about (`scope`) or of the whole company (`null`).
 *
 * Also used for a save's refusal: a write answers with the same codes, and a
 * 201 is classified by `writes.ts`, which is the only place a success differs.
 */
export function classifyCheck(
  answer: HttpAnswer,
  mode: BuilderMode,
  baseRevision: string | null,
  scope: string | null,
): CheckOutcome {
  if (answer.status >= 200 && answer.status < 300) {
    const body = isRecord(answer.body) ? answer.body : {};
    const result = body as Partial<DryRunResult>;
    const answeredBase = text(result.base_revision_id);
    // A LEAD'S DRAFT STANDS ON ITS UNIT'S TAG, which the engine held this
    // check to (`If-Match`, refused 412 when the unit moved), while
    // `base_revision_id` names the company's revision: the two never match.
    const moved = scope === null && answeredBase !== "" && answeredBase !== baseRevision;
    if (mode === "edit" ? moved : answeredBase !== "") {
      return {
        status: "conflict",
        reason: mode === "edit" ? "base_moved" : "already_configured",
        currentRevisionId: answeredBase,
      };
    }
    return {
      status: "clean",
      warnings: list<ConfigWarning>(result.warnings),
      derived: derivedOf(result.derived),
    };
  }
  // A PART REFUSED IS A PROBLEM WITH A LEAD'S DRAFT, NEVER THE COMPANY'S.
  // Whoever drafts the whole company holds Admin as the node answering
  // `viewer` serves it — a reader holding no Admin and leading no unit is
  // refused the company's read before any check is sent. An admin's write is
  // never refused part by part where admin is served; it is where a check
  // lands on a node whose `api.auth.admin` is `refuse`, which a fleet
  // mid-rollout legally holds beside one serving it: that node's route admits
  // anybody bound to a seat until it has read what a write changes, so it
  // names each part, starting with an unchanged draft's `document`. That is a
  // grant the reader lacks there, which pauses editing, and not a problem with
  // each edit. A declined step-up is a 403 of this arm too, and keeps its code.
  //
  // EVERY REFUSAL IS READ THE WAY EVERY OTHER /config WRITER READS IT
  // (`protocol/configAnswer.ts`). A check has no stored revision to settle,
  // so a drain and an unanswered request are the same thing to it: the
  // engine could not be asked, and the scheduler asks again.
  //
  // A MANAGED DOCUMENT IS NEVER THE GRANT MISSING, whoever drafts: it is a
  // 403 too (ADR-0030), and read as a whole-company draft's missing grant it
  // sent somebody who holds every grant to an administrator who cannot help
  // them. A 403 the ENGINE did not write (a proxy's) is no grant of anybody's,
  // and stays the unsettled answer the classifier reads it as.
  const refusal = classifyConfigRefusal(answer);
  if (
    answer.status === 403 &&
    scope === null &&
    refusal.kind !== "managed" &&
    refusal.kind !== "unsettled"
  ) {
    return { status: "guarded", code: text(isRecord(answer.body) ? answer.body.error : "") };
  }
  switch (refusal.kind) {
    case "guarded":
      return { status: "guarded", code: refusal.code };
    case "managed":
      return { status: "managed", managedBy: refusal.managedBy };
    case "conflict":
      return {
        status: "conflict",
        reason: refusal.reason,
        currentRevisionId: refusal.currentRevisionId,
      };
    case "draining":
    case "starting":
    case "engine_failed":
    case "engine_stopped":
    case "unavailable":
      return {
        status: "unchecked",
        why: refusal.kind,
        answerStatus: answer.status,
        detail: refusal.detail,
      };
    case "unsettled":
      return {
        status: "unchecked",
        why: refusal.answered ? "failed" : refusal.unreadUnderMark ? "unread" : "unanswered",
        answerStatus: refusal.status,
        detail: refusal.detail,
      };
    case "problems":
      return {
        status: "problems",
        problems: refusal.problems,
        derived: refusal.derived,
        code: refusal.code,
        hint: refusal.hint,
      };
  }
}

/**
 * When an `unchecked` check is asked again: after the engine's own wait in ms,
 * never on a timer (null), or on the [backoffDelay] (`"backoff"`).
 */
export type CheckRetry = number | null | "backoff";

/**
 * When the check that `answer` left `outcome` is asked again. The engine's
 * answer is asked again on the wait it named ([HttpAnswer.retryHint], read by
 * `retryAfterMs`: bounded, and a zero or none is never on a timer); only one it
 * never gave, or one that came back and could not be read, backs off.
 */
export function checkRetry(answer: HttpAnswer, outcome: CheckOutcome): CheckRetry {
  if (
    outcome.status === "unchecked" &&
    (outcome.why === "unanswered" || outcome.why === "unread")
  ) {
    return "backoff";
  }
  const hint = answer.retryHint ?? null;
  return hint === null ? null : retryAfterMs(hint);
}

// ---------------------------------------------------------------------------
// The state machine
// ---------------------------------------------------------------------------

/** The one request in flight: which draft generation it checks, and its own number. */
export interface InFlight {
  readonly generation: number;
  /**
   * Numbered per request, not per generation: a reset checks the SAME
   * generation again (a token change moves no generation), and the answer
   * to the request it replaced must not be taken for the answer to the new
   * one.
   */
  readonly request: number;
}

export interface CheckState {
  /** The draft generation the machine last heard of. */
  readonly generation: number;
  readonly status: CheckStatus;
  readonly inFlight: InFlight | null;
  /** How many requests have been sent: the next request's number. */
  readonly requests: number;
  /** When the next request is due, if one is scheduled. */
  readonly dueAt: number | null;
  /**
   * Consecutive checks the engine never answered: the backoff's count. An
   * answer of the engine's resets it, since its own wait times the next.
   */
  readonly failures: number;
  /** A halting status holds: changes send nothing until a reset. */
  readonly halted: boolean;
}

export type CheckEvent =
  /**
   * Check this generation now, whatever is in flight, forgetting any halt: a
   * load, an updated draft, a save, or a token change (which moves no
   * generation but may change every answer).
   */
  | { readonly type: "reset"; readonly generation: number; readonly now: number }
  /** The draft changed. */
  | { readonly type: "changed"; readonly generation: number; readonly now: number }
  /** The wake-up the machine asked for. */
  | { readonly type: "timer"; readonly now: number }
  /** A request settled. */
  | {
      readonly type: "settled";
      readonly request: number;
      readonly status: Exclude<CheckStatus, "checking" | "unchecked">;
      readonly now: number;
    }
  /** A request settled unchecked, and when it is asked again ([checkRetry]). */
  | {
      readonly type: "settled";
      readonly request: number;
      readonly status: "unchecked";
      readonly now: number;
      readonly retry: CheckRetry;
    };

export type CheckEffect =
  | { readonly type: "send"; readonly generation: number; readonly request: number }
  | { readonly type: "abort"; readonly request: number }
  /** Arm the one timer for `at`, replacing any armed one. */
  | { readonly type: "wake"; readonly at: number };

export interface Transition {
  readonly state: CheckState;
  readonly effects: readonly CheckEffect[];
}

/** Before the first load: nothing to check yet. */
export const INITIAL_CHECK: CheckState = {
  generation: -1,
  status: "checking",
  inFlight: null,
  requests: 0,
  dueAt: null,
  failures: 0,
  halted: false,
};

const HALTING: ReadonlySet<CheckStatus> = new Set(["conflict", "guarded", "managed"]);

/** The next state of the check, and what to do about it. */
export function transition(state: CheckState, event: CheckEvent): Transition {
  const effects: CheckEffect[] = [];
  const abort = (keep: (inFlight: InFlight) => boolean): InFlight | null => {
    if (state.inFlight === null || keep(state.inFlight)) return state.inFlight;
    effects.push({ type: "abort", request: state.inFlight.request });
    return null;
  };
  const send = (base: CheckState): Transition => {
    const inFlight = { generation: base.generation, request: base.requests + 1 };
    effects.push({ type: "send", ...inFlight });
    return {
      state: { ...base, status: "checking", inFlight, requests: inFlight.request, dueAt: null },
      effects,
    };
  };

  switch (event.type) {
    case "reset": {
      abort(() => false);
      return send({
        ...state,
        generation: event.generation,
        inFlight: null,
        failures: 0,
        halted: false,
      });
    }

    case "changed": {
      if (event.generation === state.generation) return { state, effects };
      const inFlight = abort((f) => f.generation === event.generation);
      const base = { ...state, generation: event.generation, inFlight };
      if (state.halted) return { state: base, effects };
      // Ride the retry that is already due, the engine's wait or the backoff.
      const retryDue = state.status === "unchecked" || state.failures > 0;
      if (retryDue && state.dueAt !== null) return { state: base, effects };
      if (state.failures > 0) {
        // The backoff's retry was out, and this change aborted it.
        const dueAt = event.now + backoffDelay(state.failures);
        effects.push({ type: "wake", at: dueAt });
        return { state: { ...base, dueAt }, effects };
      }
      const dueAt = event.now + CHECK_DEBOUNCE_MS;
      effects.push({ type: "wake", at: dueAt });
      return { state: { ...base, status: "checking", dueAt }, effects };
    }

    case "timer": {
      if (state.dueAt === null) return { state, effects };
      if (event.now < state.dueAt) {
        effects.push({ type: "wake", at: state.dueAt });
        return { state, effects };
      }
      if (state.inFlight !== null) return { state: { ...state, dueAt: null }, effects };
      return send(state);
    }

    case "settled": {
      if (event.request !== state.inFlight?.request) return { state, effects };
      if (state.inFlight.generation !== state.generation) {
        // Superseded while it was out: the change that superseded it has
        // already scheduled the check that counts.
        return { state: { ...state, inFlight: null }, effects };
      }
      if (event.status === "unchecked") {
        const { retry } = event;
        const failures = retry === "backoff" ? state.failures + 1 : 0;
        const wait = retry === "backoff" ? backoffDelay(failures) : retry;
        // NO WAIT NAMED IS NONE DUE: the next change asks afresh.
        const dueAt = wait === null ? null : event.now + wait;
        if (dueAt !== null) effects.push({ type: "wake", at: dueAt });
        return {
          state: {
            ...state,
            status: "unchecked",
            inFlight: null,
            failures,
            dueAt,
            halted: false,
          },
          effects,
        };
      }
      return {
        state: {
          ...state,
          status: event.status,
          inFlight: null,
          failures: 0,
          dueAt: null,
          halted: HALTING.has(event.status),
        },
        effects,
      };
    }
  }
}

/**
 * Whether the answer to `request` is the one the machine is waiting for, for
 * the generation it is on: the only answer the reducer may be given.
 */
export function isCurrentAnswer(state: CheckState, request: number): boolean {
  return state.inFlight?.request === request && state.inFlight.generation === state.generation;
}

// ---------------------------------------------------------------------------
// Save rules
// ---------------------------------------------------------------------------

/** What the Review and save control may do. */
export interface SaveRules {
  /** Whether Review and save opens. */
  readonly review: boolean;
  /** Whether the review's Save button is enabled. */
  readonly save: boolean;
  /** Whether Save is waiting for a check to settle before it enables. */
  readonly waiting: boolean;
  /** Why saving is not available, as a sentence to show; `null` when it is. */
  readonly reason: string | null;
}

/**
 * What saving may do in a check status.
 *
 * `unchecked` ALLOWS SAVING: the write validates exactly as the check would
 * have, so a network that dropped a check is no reason to refuse the operator
 * a write that may well get through. `problems` opens the review so the
 * operator can read the changes, with Save disabled, in both modes: the
 * engine will refuse exactly what it just reported. The three halting states
 * refuse even the review, because what it would review is not what the
 * engine holds or will accept.
 */
export function saveRules(status: CheckStatus, hasChanges: boolean): SaveRules {
  if (!hasChanges)
    return { review: false, save: false, waiting: false, reason: "There are no changes to save." };
  switch (status) {
    case "conflict":
      return {
        review: false,
        save: false,
        waiting: false,
        reason: "The configuration changed since you started editing. Update your draft first.",
      };
    case "guarded":
      return {
        review: false,
        save: false,
        waiting: false,
        // THE BANNER SAYS WHICH GRANT, from the refusal itself; this is the
        // disabled button's reason, and it used to name "an operator token",
        // which a signed-in reader holding the wrong grants has no use for.
        reason: "The engine refused this browser's credential to check or save the configuration.",
      };
    case "managed":
      return {
        review: false,
        save: false,
        waiting: false,
        reason: "Managed by another system.",
      };
    case "problems":
      return { review: true, save: false, waiting: false, reason: "Fix the problems above first." };
    case "checking":
      return { review: true, save: false, waiting: true, reason: null };
    case "clean":
    case "unchecked":
      return { review: true, save: true, waiting: false, reason: null };
  }
}

// ---------------------------------------------------------------------------
// The driver
// ---------------------------------------------------------------------------

/** What the runner needs to check one generation of the draft. */
export interface PreparedCheck {
  readonly request: ConfigRequest;
  readonly sent: IndexedDocument;
  readonly mode: BuilderMode;
  readonly baseRevision: string | null;
  /** The unit a lead's draft is about; `null` for the whole company. */
  readonly scope: string | null;
}

/** One answered check, for the reducer. */
export interface SettledCheck {
  readonly generation: number;
  readonly sent: IndexedDocument;
  readonly baseRevision: string | null;
  readonly outcome: CheckOutcome;
}

export interface CheckRunnerOptions {
  readonly clock: Clock;
  readonly transport: ConfigTransport;
  /**
   * The request for `generation`, built from the draft as it stands; `null`
   * when the draft has already moved past that generation.
   */
  readonly prepare: (generation: number) => PreparedCheck | null;
  /** Called once per answer that is still current. */
  readonly onSettled: (settled: SettledCheck) => void;
  /** Called after every transition, for a status display. */
  readonly onState?: (state: CheckState) => void;
}

/**
 * Performs the machine's effects: one timer, one request, one abort
 * controller. The owner calls [changed] when the draft's generation moves,
 * [reset] on a load, an adopted update, a save or a token change (see
 * `reducer.checkTrigger`), and [dispose] when the builder goes away.
 */
export class CheckRunner {
  private current: CheckState = INITIAL_CHECK;
  private cancelTimer: CancelTimer | null = null;
  private inFlight: { readonly request: number; readonly controller: AbortController } | null =
    null;
  private disposed = false;

  constructor(private readonly options: CheckRunnerOptions) {}

  get state(): CheckState {
    return this.current;
  }

  reset(generation: number): void {
    this.dispatch({ type: "reset", generation, now: this.options.clock.now() });
  }

  changed(generation: number): void {
    this.dispatch({ type: "changed", generation, now: this.options.clock.now() });
  }

  dispose(): void {
    this.disposed = true;
    this.cancelTimer?.();
    this.cancelTimer = null;
    this.inFlight?.controller.abort();
    this.inFlight = null;
  }

  private dispatch(event: CheckEvent): void {
    if (this.disposed) return;
    const { state, effects } = transition(this.current, event);
    this.current = state;
    for (const effect of effects) this.perform(effect);
    this.options.onState?.(this.current);
  }

  private perform(effect: CheckEffect): void {
    switch (effect.type) {
      case "wake": {
        this.cancelTimer?.();
        const delay = Math.max(0, effect.at - this.options.clock.now());
        this.cancelTimer = this.options.clock.setTimer(() => {
          this.cancelTimer = null;
          this.dispatch({ type: "timer", now: this.options.clock.now() });
        }, delay);
        return;
      }
      case "abort":
        if (this.inFlight?.request === effect.request) {
          this.inFlight.controller.abort();
          this.inFlight = null;
        }
        return;
      case "send":
        this.send(effect.generation, effect.request);
        return;
    }
  }

  private send(generation: number, request: number): void {
    const prepared = this.options.prepare(generation);
    if (!prepared) {
      // The draft moved on before the request left, so the change that moved
      // it is already on its way to the machine. Settle this request as
      // superseded rather than leave its slot taken, or that change's check
      // could never go out.
      this.current = { ...this.current, inFlight: null };
      return;
    }
    const controller = new AbortController();
    this.inFlight = { request, controller };
    const settle = (outcome: CheckOutcome, retry: CheckRetry) => {
      if (this.inFlight?.request === request) this.inFlight = null;
      if (controller.signal.aborted || this.disposed) return;
      const current = isCurrentAnswer(this.current, request);
      const now = this.options.clock.now();
      this.dispatch(
        outcome.status === "unchecked"
          ? { type: "settled", request, status: "unchecked", now, retry }
          : { type: "settled", request, status: outcome.status, now },
      );
      if (current) {
        this.options.onSettled({
          generation,
          sent: prepared.sent,
          baseRevision: prepared.baseRevision,
          outcome,
        });
      }
    };
    this.options.transport.send(prepared.request, controller.signal).then(
      (answer) => {
        const outcome = classifyCheck(answer, prepared.mode, prepared.baseRevision, prepared.scope);
        settle(outcome, checkRetry(answer, outcome));
      },
      // An aborted check is superseded, not unchecked, and `settle` drops
      // it. A transport that rejects for any other reason broke its contract,
      // and the check is reported as unanswered rather than left in flight for
      // ever, which would stop every later check.
      (err: unknown) =>
        settle(
          {
            status: "unchecked",
            why: "unanswered",
            answerStatus: 0,
            detail: err instanceof Error ? err.message : String(err),
          },
          "backoff",
        ),
    );
  }
}
