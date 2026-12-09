/**
 * Applying a finding's fix: re-checked first, sent under the revision the
 * re-check read, then told to the engine, which checks its effect.
 *
 * # Why a re-check before every send
 *
 * A finding may sit unread for days while the engine moves under it, so what
 * was true and safe when it was found may be neither now. Apply therefore
 * asks the engine to derive the finding again from the latest records and
 * rebuild its fix (`POST /advisor/findings/{id}/recheck`), and draws what it
 * answers:
 *
 * - `holds`: the same condition and the same change, with the preview of
 *   what sending it does now;
 * - `changed`: the condition holds but its numbers or its change moved, so
 *   each moved value is shown, was beside now, with the updated change, and
 *   nothing is sent until the person confirms that one;
 * - `resolved`: the condition no longer holds, so the finding is closed and
 *   nothing is sent;
 * - `not_applicable`: what it was about is gone, or its change can no longer
 *   be built, so it is retired and nothing is sent.
 *
 * A re-check answers for ten minutes (`expires_at`): an older answer is asked
 * again before anything is sent, and sent only where the engine answers the
 * same change (its digest) again; any other answer is shown in its place.
 *
 * # Why the person's session sends it
 *
 * The engine never sends a fix (ADR-0115). The change goes from this session,
 * under the route's own authority, after its dry run, with the `If-Match` of
 * the exact revision the re-check read: a target that moved between the
 * re-check and the send is refused (412) rather than overwritten, and the
 * finding is re-checked again and shown. The engine is then told what the
 * send came to (`applied`), and checks the change's effect itself.
 */

import { refusalText } from "~/lib/refusal.ts";
import type { ActResult } from "~/protocol/act.ts";
import { RestError, pathSegment, rest } from "~/protocol/rest.ts";
import type {
  AdvisorAppliedReport,
  AdvisorKeptFinding,
  AdvisorMove,
  AdvisorRecheck,
  AdvisorSend,
} from "~/protocol/advisorFindings.ts";
import { REASSIGN } from "./view.ts";

export { REASSIGN };

/** Where an Apply stands. */
export type ApplyState =
  | { kind: "checking" }
  /** The engine answered the re-check; the person decides from it. */
  | { kind: "checked"; check: AdvisorRecheck }
  | { kind: "sending"; check: AdvisorRecheck }
  /** The change was sent and the engine took it: its effect is being checked. */
  | { kind: "applied"; finding: AdvisorKeptFinding }
  /**
   * The finding is no longer open: applied from another window, or closed,
   * since this page read it. Nothing was sent from here.
   */
  | { kind: "moved"; finding: AdvisorKeptFinding }
  /**
   * The re-check, the send or the report failed in a way a re-check does not
   * answer. `saved` where the change itself landed and only the report did not.
   */
  | { kind: "failed"; message: string; check: AdvisorRecheck | null; saved: boolean };

/** What a re-check came to: the engine's answer, or the finding as it now stands where it is open no more. */
export type Rechecked =
  { kind: "checked"; check: AdvisorRecheck } | { kind: "moved"; finding: AdvisorKeptFinding };

/** Reads the finding as the engine holds it now (the `advisor_finding` question). */
export type ReadFinding = (id: string) => Promise<AdvisorKeptFinding>;

/**
 * Ask the engine whether the finding still holds, now, with its fix's `option`
 * built again.
 *
 * A RE-CHECK REFUSED AS A CONFLICT (409) is a finding that moved since this
 * page read it: applied from another window, closed by a run, dismissed. The
 * finding is read once and, where it is no longer open, answered as it now
 * stands, so the person is told where it is in words and never the engine's
 * refusal of a move. One still open was revised between two reads, and is
 * re-checked once more.
 */
export async function recheck(
  id: string,
  option: number,
  read: ReadFinding,
  signal?: AbortSignal,
): Promise<Rechecked> {
  try {
    return { kind: "checked", check: await askRecheck(id, option, signal) };
  } catch (err) {
    // THE ENGINE'S `409 conflict` ALONE: a gateway's 409 says nothing of the
    // finding ([RestError.unanswered]), nor does the engine's
    // `reader_changed`, a 409 any route answers, so each is the failure it is.
    if (!movedOn(err)) throw err;
  }
  const finding = await read(id);
  if (finding.state !== "open") return { kind: "moved", finding };
  return { kind: "checked", check: await askRecheck(id, option, signal) };
}

async function askRecheck(
  id: string,
  option: number,
  signal?: AbortSignal,
): Promise<AdvisorRecheck> {
  const answer = await rest.request("POST", `/advisor/findings/${pathSegment(id)}/recheck`, {
    body: option === REASSIGN ? { action: "reassign" } : { option },
    ...(signal ? { signal } : {}),
  });
  return answer.body as AdvisorRecheck;
}

/** A send the target refused because it moved since the re-check read it. */
export class MovedSinceRecheck extends Error {
  constructor() {
    super("What the change was built on moved since it was checked.");
  }
}

/**
 * Send the change the re-check built: its dry run first, where its route has
 * one, then the change itself, each under the re-check's revision.
 */
export async function sendFix(send: AdvisorSend, signal?: AbortSignal): Promise<void> {
  const options = {
    ...(send.body === undefined || send.body === null ? {} : { body: send.body }),
    headers: send.headers,
    ...(signal ? { signal } : {}),
  };
  try {
    if (send.dry_run_path) await rest.request(send.method, send.dry_run_path, options);
    await rest.request(send.method, send.path, options);
  } catch (err) {
    if (err instanceof RestError && err.status === 412 && !err.unanswered) {
      throw new MovedSinceRecheck();
    }
    throw err;
  }
}

/**
 * Send every request the re-check built, in order: a fix on several seats
 * changes each of them, and the engine marks it applied only once every one
 * holds.
 */
export async function sendAll(check: AdvisorRecheck, signal?: AbortSignal): Promise<void> {
  const sends =
    check.sends && check.sends.length > 0 ? check.sends : check.send ? [check.send] : [];
  for (const send of sends) await sendFix(send, signal);
}

/** A move the work item's own write refused, in the engine's words. */
export class MoveRefused extends Error {}

/**
 * One item's move to a seat, made through the work item's own write
 * (`components/writes.tsx`'s MoveWorkConfirm, the Reassign a work item
 * offers). Null where nothing was sent.
 */
export type MoveItem = (move: AdvisorMove, to: string) => Promise<ActResult | null>;

/**
 * Move each item the re-check answered to `to`, at the version the re-check
 * read: an item that moved since is refused as stale and the finding
 * re-checked.
 */
export async function moveAll(
  moves: readonly AdvisorMove[],
  to: string,
  move: MoveItem,
): Promise<void> {
  for (const m of moves) {
    const result = await move(m, to);
    if (result === null) throw new MoveRefused(`${m.item} was not moved.`);
    if (result.kind === "refused") {
      if (result.code === "stale_version") throw new MovedSinceRecheck();
      throw new MoveRefused(`${m.item} was not moved: ${result.sentence}`);
    }
    if (result.kind === "unknown") {
      throw new MoveRefused(`Whether ${m.item} moved is not known yet: ${result.reason}`);
    }
  }
}

/** The engine was told of the send and holds a newer revision: re-check before anything else. */
export class RecheckFirst extends Error {
  constructor() {
    super("The finding moved since it was checked.");
  }
}

/**
 * Tell the engine the change was sent: it reads the target itself and marks
 * the finding applied, its effect to be checked.
 */
export async function reportApplied(
  id: string,
  digest: string,
  signal?: AbortSignal,
): Promise<AdvisorKeptFinding> {
  const report: AdvisorAppliedReport = { digest };
  try {
    const reply = await rest.request("POST", `/advisor/findings/${pathSegment(id)}/applied`, {
      body: report,
      ...(signal ? { signal } : {}),
    });
    return reply.body as AdvisorKeptFinding;
  } catch (err) {
    if (movedOn(err)) throw new RecheckFirst();
    throw err;
  }
}

/**
 * Whether the advisor answered that the finding moved: its `409 conflict`,
 * the engine's own ([RestError.unanswered]) and by its code, never a 409's
 * status alone, which a gateway writes too and the engine also answers a tab
 * whose browser changed hands with (`reader_changed`).
 */
function movedOn(err: unknown): boolean {
  return (
    err instanceof RestError && !err.unanswered && err.status === 409 && err.code === "conflict"
  );
}

/** Whether a re-check's answer may still be sent from, at `now`. */
export function fresh(check: AdvisorRecheck, now: number): boolean {
  const until = Date.parse(check.expires_at);
  return Number.isFinite(until) && now < until;
}

/** Whether a re-check's answer offers a change to send. */
export function sendable(check: AdvisorRecheck): boolean {
  return (
    (check.outcome === "holds" || check.outcome === "changed") &&
    (check.send !== null || (check.moves ?? []).length > 0) &&
    check.refusal === null
  );
}

/** A failure in the person's words: the engine's sentence where it wrote one. */
export function failureWords(err: unknown): string {
  if (
    err instanceof MovedSinceRecheck ||
    err instanceof RecheckFirst ||
    err instanceof SentUntold ||
    err instanceof MoveRefused
  ) {
    return err.message;
  }
  // AN ANSWER THE ENGINE DID NOT WRITE ([RestError.unanswered]) refuses
  // nothing, a gateway's 409 included: said as the answer it is.
  if (err instanceof RestError && err.unanswered) return refusalText(err);
  // A CONFLICT LEFT AFTER THE ONE RE-CHECK IT EARNS ([recheck]) is a finding
  // still moving under the page: said in words, never as the engine's refusal
  // of a move ("a finding that is applied is not applied").
  if (movedOn(err)) {
    return "The finding moved while it was being checked. Close this and press Apply again.";
  }
  if (err instanceof RestError) {
    return err.detail || err.sentence || err.hint || "The engine refused the change.";
  }
  return "Couldn't reach the engine. Try again in a moment.";
}

/**
 * Send the change a re-check answered, at `now`, and say what came of it:
 * applied, or the fresh re-check to show the person in place of the one they
 * pressed on.
 *
 * A STALE ANSWER IS ASKED AGAIN, and sent only where the engine answers the
 * same change (its digest) again. A target that moved since the re-check
 * (412), or an engine that holds a newer revision of the finding (409), is
 * re-checked once and that answer shown, or the finding as it now stands
 * where it is open no more ([recheck]): the person always decides on what is
 * true now, and is never sent a change they were not shown. A reassignment
 * moves its items through `reassign.move` to `reassign.to`, the seat the
 * person kept or chose.
 */
export async function applyFrom(
  id: string,
  option: number,
  pressed: AdvisorRecheck,
  now: () => number,
  read: ReadFinding,
  signal?: AbortSignal,
  reassign?: { to: string; move: MoveItem },
): Promise<{ kind: "applied"; finding: AdvisorKeptFinding } | Rechecked> {
  let check = pressed;
  if (!fresh(check, now())) {
    const again = await recheck(id, option, read, signal);
    if (again.kind === "moved") return again;
    if (again.check.digest !== pressed.digest || !sendable(again.check)) return again;
    check = again.check;
  }
  try {
    const moves = check.moves ?? [];
    if (moves.length > 0) {
      if (!reassign) throw new MoveRefused("This press moves no work.");
      await moveAll(moves, reassign.to || moves[0]!.to, reassign.move);
    } else {
      await sendAll(check, signal);
    }
  } catch (err) {
    if (err instanceof MovedSinceRecheck) return recheck(id, option, read, signal);
    throw err;
  }
  try {
    return { kind: "applied", finding: await reportApplied(id, check.digest, signal) };
  } catch (err) {
    if (err instanceof RecheckFirst) return recheck(id, option, read, signal);
    throw new SentUntold();
  }
}

/**
 * The change landed but the engine could not be told: nothing is lost, since
 * the finding's next re-derivation finds the change on its own.
 */
export class SentUntold extends Error {
  constructor() {
    super(
      "The change was saved, but the Advisor could not be told. Its next check finds the change on its own.",
    );
  }
}
