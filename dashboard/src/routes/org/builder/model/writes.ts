/**
 * Saving, and settling a save whose answer never arrived.
 *
 * A WRITE CAN LAND WITHOUT ITS ANSWER. A PATCH that activated a revision and
 * then lost its connection is, to the browser, indistinguishable from one
 * that never arrived: both are status 0. So is a 5xx: a gateway that gave up
 * waiting (502, 504) says nothing about the engine behind it, and the engine
 * itself stores the revision before it activates it, so a failure reported
 * after that point leaves a revision that may be active. The two 5xx that are
 * certain are `503 draining`, which the drain gate refuses before the handler
 * runs, and `503 starting`, which a node's listener answers before the node
 * serves at all. Pressing Save again then meets the
 * operator's OWN revision as a 409, and a builder that took every 409 as
 * "somebody else saved" would rebase the draft onto its own save and replay
 * every operation a second time, producing duplicate seats or dropping the
 * work as already applied.
 *
 * SO EVERY SAVE IS SIGNED. It carries a write id, minted by the event handler
 * and appended to its audit summary, and after an unanswered attempt the
 * builder reads the revision that is now active. The write landed exactly when
 * that revision's parent is the draft's base and its summary carries the write
 * id: a revision with that parent and some other summary is a colleague's
 * save, and one with this id and another parent cannot exist. A 409 or a 412
 * that follows an unanswered attempt is settled the same way, before it is
 * believed.
 *
 * THE WRITE MAY NO LONGER BE THE ACTIVE REVISION. A colleague who saved in
 * the seconds between the lost answer and the settling read built on it, so
 * the active revision is theirs and its parent is this write. Settling reads
 * back from the active revision to the draft's base, one parent at a time,
 * and finds the write wherever it sits in that line. Reading only the active
 * revision would call such a write not landed, and the conflict flow would
 * then replay every operation onto a document that already holds them.
 *
 * AN UPDATE WAITS FOR THE READ TO CATCH UP. A 409 names the fleet's revision
 * that won, and the document the draft is rebased onto has to be that
 * revision or a later one. `GET /config` answers the fleet's pointer on every
 * node, but a read that raced the winning write — sent before it landed, or
 * answered by a node whose view of the pointer trails it — can still answer
 * the document before it, and rebasing onto that would lose the very change
 * the conflict was about. [readyToUpdate] reads the active document and
 * accepts it only when it is the conflict's revision or a descendant of it.
 *
 * A LEAD'S DRAFT STANDS ON ITS UNIT'S TAG, which the unit's read and a write
 * of it answer as their `ETag`, and never on the company's revision: the
 * engine judges a unit write against the unit alone.
 *
 * A LEAD READS NO REVISION HISTORY. `GET /config/revisions/{id}` is Admin's,
 * which a lead editing their unit (`scope.ts`) does not hold, so neither walk
 * is open to them. Their lost answer is settled by
 * reading the unit back ([settleUnknownWrite]), and their update accepts the
 * unit the read answers now, which a read that trails the winning write can
 * only make an older one — and an update onto an older revision ends at the save, whose
 * `If-Match` the engine refuses, rather than in a lost change.
 */

import type {
  ConfigRevision,
  ConfigWarning,
  Derived,
  CompanyDocument,
  WriteResult,
} from "~/protocol/index.ts";
import { classifyConfigRefusal, engineWrote, unsettledSentence } from "~/protocol/configAnswer.ts";
import { isRecord, jsonEqual } from "./json.ts";
import type { KeySource } from "./keys.ts";
import { fromDocument, toDocument } from "./document.ts";
import { classifyCheck, uncheckedSentence, type CheckOutcome } from "./scheduler.ts";
import {
  checkRequest,
  revisionOfEtag,
  scopedUnit,
  type BuilderMode,
  type ConfigTransport,
  type HttpAnswer,
} from "./transport.ts";

/** A write id: letters, digits, `_` and `-`, bounded like a minted key. */
const WRITE_ID = /^[A-Za-z0-9_-]{8,64}$/;

/** Whether a value is shaped like a write id, as one read back from storage must be. */
export function isWriteId(value: unknown): value is string {
  return typeof value === "string" && WRITE_ID.test(value);
}

/** A fresh write id. Call it in the event handler that saves. */
export function newWriteId(source: KeySource): string {
  const id = source.next();
  if (!isWriteId(id)) {
    throw new RangeError(
      `newWriteId: the key source produced an unusable token: ${JSON.stringify(id)}`,
    );
  }
  return id;
}

/**
 * The audit summary a save sends: the operator's sentence, then the write id
 * in a form no sentence produces by accident.
 */
export function signedSummary(summary: string, writeId: string): string {
  return `${summary.trim()} (write ${writeId})`;
}

/** Whether a summary is signed with a write id. */
export function summaryCarries(summary: string, writeId: string): boolean {
  return summary.endsWith(`(write ${writeId})`);
}

/** One save as it was sent. */
export interface SaveAttempt {
  readonly writeId: string;
  readonly mode: BuilderMode;
  /** The revision the draft was built on; `null` in create mode. */
  readonly baseRevision: string | null;
  /** The unit a lead's draft is about; `null` for the whole company. */
  readonly scope: string | null;
}

/** What a save's answer means. */
export type SaveOutcome =
  | {
      readonly kind: "saved";
      readonly revisionId: string;
      /**
       * What the draft's next write is conditioned on: the revision, or for a
       * lead's draft the tag of the unit the write stored, which it answers.
       */
      readonly base: string;
      readonly epoch: number;
      readonly warnings: readonly ConfigWarning[];
      readonly derived: Derived | null;
    }
  /** Refused, with the same meaning a check's answer would have. */
  | { readonly kind: "refused"; readonly outcome: CheckOutcome }
  /**
   * Whether it landed is not known yet: settle it with [settleUnknownWrite].
   * `detail` is what the engine said, if it said anything, for a failure
   * that settles as not landed and would otherwise be reported with no cause:
   * its own words, never a gateway's nor a bare code ([engineWrote]).
   */
  | {
      readonly kind: "unknown";
      readonly currentRevisionId: string | null;
      readonly detail: string;
    };

/**
 * Classifies a save's answer. `afterUnknown` says the outcome of the previous
 * attempt of this draft was unknown, which is what makes a 409 or 412
 * ambiguous.
 */
export function classifySave(
  answer: HttpAnswer,
  attempt: SaveAttempt,
  afterUnknown: boolean,
): SaveOutcome {
  const body = isRecord(answer.body) ? answer.body : {};
  if (answer.status === 201) {
    const result = body as Partial<WriteResult>;
    const revisionId = typeof result.revision_id === "string" ? result.revision_id : "";
    return {
      kind: "saved",
      revisionId,
      base: attempt.scope === null ? revisionId : (revisionOfEtag(answer.etag) ?? ""),
      epoch: typeof result.epoch === "number" ? result.epoch : 0,
      warnings: Array.isArray(result.warnings) ? result.warnings : [],
      derived: isRecord(result.derived) ? (result.derived as unknown as Derived) : null,
    };
  }
  // THE TWO 5xx THAT ARE CERTAIN are the drain gate's and a starting node's,
  // each of which refuses a write before the handler runs, so it stored
  // nothing and needs no settling read — where every other 5xx, and an
  // answer that never came, may have been raised after the revision was
  // stored. `protocol/configAnswer.ts` draws exactly that line, for every
  // /config writer.
  const refusal = classifyConfigRefusal(answer);
  const detail = engineWrote(answer) ? engineWords(answer) : "";
  if (refusal.kind === "unsettled") {
    return { kind: "unknown", currentRevisionId: null, detail };
  }
  if (afterUnknown && refusal.kind === "conflict") {
    return { kind: "unknown", currentRevisionId: refusal.currentRevisionId, detail };
  }
  return {
    kind: "refused",
    outcome: classifyCheck(answer, attempt.mode, attempt.baseRevision, attempt.scope),
  };
}

/** Whether a revision is the one a save wrote. */
export function isRevisionOfWrite(
  revision: Pick<ConfigRevision, "parent_revision_id" | "summary">,
  attempt: SaveAttempt,
): boolean {
  const parent = revision.parent_revision_id ? revision.parent_revision_id : null;
  return (
    parent === attempt.baseRevision &&
    typeof revision.summary === "string" &&
    summaryCarries(revision.summary, attempt.writeId)
  );
}

/** How an unanswered save settled. */
export type Settlement =
  /**
   * It landed, as `revisionId`. `activeRevisionId` is what is active now:
   * the write itself, or a later revision built on it. Both are `null` for a
   * lead's save, which is found by its unit and reads no revision; `base` is
   * what the draft's next write is conditioned on, as [SaveOutcome] says.
   */
  | {
      readonly kind: "landed";
      readonly revisionId: string | null;
      readonly activeRevisionId: string | null;
      readonly base: string;
    }
  /** It did not land. `currentRevisionId` is what is active instead (`null` for nothing). */
  | { readonly kind: "not_landed"; readonly currentRevisionId: string | null }
  /** Still unknown: the engine could not be asked, or this node does not hold the revision yet. */
  | { readonly kind: "unknown"; readonly detail: string };

/**
 * Settles a save whose answer never arrived, by reading what is active and
 * the line of revisions it descends by.
 *
 * `currentRevisionId` is the revision a 409 or 412 named, when one did;
 * without it the active revision is read from `GET /config`. The walk back
 * stops at the first revision whose parent is the draft's base (in create
 * mode, the first revision of all), which is the only place this write can
 * sit, and gives up as unknown past [UPDATE_ANCESTRY_LIMIT].
 *
 * A LEAD'S SAVE is settled by reading the unit back instead (see the module
 * doc): the base revision still active did not take it; the unit as `sent`
 * at a newer revision is this save; anything else is a newer company, which
 * the update flow rebases onto — finding each change of this save already
 * there, if it landed under a colleague's. A save a previous visit sent comes
 * with no `sent` and is always that newer company: its kept log is offered as
 * an update rather than settled by a guess.
 */
export async function settleUnknownWrite(
  transport: ConfigTransport,
  attempt: SaveAttempt,
  currentRevisionId: string | null,
  signal: AbortSignal,
  /** The document the save sent, for a lead's save; unread otherwise. */
  sent: CompanyDocument | null = null,
): Promise<Settlement> {
  if (attempt.scope !== null) {
    const answer = await transport.current(signal);
    if (answer.status !== 200 || !isRecord(answer.body))
      return { kind: "unknown", detail: unanswered(answer) };
    const current = revisionOfEtag(answer.etag);
    if (current === null)
      return { kind: "unknown", detail: "The engine did not name its active revision." };
    if (current === attempt.baseRevision) return { kind: "not_landed", currentRevisionId: current };
    const read = scopedUnit(answer.body as CompanyDocument);
    return sent !== null && jsonEqual(read, scopedUnit(sent))
      ? { kind: "landed", revisionId: null, activeRevisionId: null, base: current }
      : { kind: "not_landed", currentRevisionId: current };
  }
  let current = currentRevisionId;
  if (current === null) {
    const answer = await transport.current(signal);
    // NO COMPANY ONLY WHERE THE ENGINE SAYS SO ([engineWrote]): a gateway's
    // 404 naming the code says nothing of what the fleet runs.
    if (answer.status === 404 && engineWrote(answer) && codeOf(answer) === "no_active_revision") {
      return { kind: "not_landed", currentRevisionId: null };
    }
    if (answer.status !== 200) return { kind: "unknown", detail: unanswered(answer) };
    current = revisionOfEtag(answer.etag);
    if (current === null)
      return { kind: "unknown", detail: "The engine did not name its active revision." };
  }
  if (current === attempt.baseRevision) return { kind: "not_landed", currentRevisionId: current };

  let at = current;
  for (let step = 0; step < UPDATE_ANCESTRY_LIMIT; step++) {
    const answer = await transport.revision(at, signal);
    if (answer.status !== 200 || !isRecord(answer.body)) {
      // A REVISION THIS NODE DOES NOT HOLD is the engine's `not_found`, and
      // only that: a gateway's 404, or the engine's for a route it does not
      // serve, says nothing of which revisions it holds.
      const behind = answer.status === 404 && engineWrote(answer) && codeOf(answer) === "not_found";
      return {
        kind: "unknown",
        detail: behind ? "This node does not hold the active revision yet." : unanswered(answer),
      };
    }
    const revision = answer.body as unknown as ConfigRevision;
    if (isRevisionOfWrite(revision, attempt)) {
      return { kind: "landed", revisionId: at, activeRevisionId: current, base: at };
    }
    const parent = revision.parent_revision_id ? revision.parent_revision_id : null;
    if (parent === null || parent === attempt.baseRevision) {
      return { kind: "not_landed", currentRevisionId: current };
    }
    at = parent;
  }
  return {
    kind: "unknown",
    detail: "Check the revision history before saving again.",
  };
}

function unanswered(answer: HttpAnswer): string {
  if (answer.status === 0) return "The engine could not be reached.";
  // AN ANSWER THE ENGINE DID NOT WRITE is said as the config surface says one
  // ([unsettledSentence]), never as what the engine answered.
  const read = answer.status === 200 ? null : classifyConfigRefusal(answer);
  if (read?.kind === "unsettled" && !read.answered) return unsettledSentence(read);
  return engineWords(answer) || `The engine answered with status ${answer.status}.`;
}

/** The engine's words in an answer it wrote: its detail, else its sentence for the code. */
function engineWords(answer: HttpAnswer): string {
  const said = (key: string) =>
    isRecord(answer.body) && typeof answer.body[key] === "string" ? answer.body[key] : "";
  return said("detail") || said("message");
}

/** The error code an answer's body names, or "". */
function codeOf(answer: HttpAnswer): string {
  return isRecord(answer.body) && typeof answer.body.error === "string" ? answer.body.error : "";
}

/**
 * How many revisions [readyToUpdate] and [settleUnknownWrite] follow back from
 * the active one, looking for the conflict's revision or for the write.
 *
 * Each step is one request. A walk only has to cover the writes activated
 * between the moment it is about (a conflict reported, an answer lost) and
 * the read, which is seconds to minutes of a fleet's activity; twenty-five
 * covers far more writes than any fleet activates in that time while bounding
 * what one click can send. Past it an update reports the node as not caught
 * up, which a second attempt resolves, and a settlement stays unknown.
 */
export const UPDATE_ANCESTRY_LIMIT = 25;

/** Whether the node can serve the document a conflicted draft is updated onto. */
export type UpdateReadiness =
  | {
      readonly kind: "ready";
      readonly revisionId: string;
      readonly document: CompanyDocument;
      /**
       * The engine's derivation of that document, from a dry run of it with no
       * changes, kept as the base's own for the review to compare against.
       */
      readonly derived: Derived;
    }
  /** The read still answers the draft's base or an older revision. */
  | { readonly kind: "behind" }
  | { readonly kind: "unknown"; readonly detail: string };

/**
 * Reads the active document and accepts it as the base to update a draft onto
 * only when it is `conflictRevisionId` or descends from it. A conflict that
 * named no revision accepts any active revision other than the draft's base.
 */
export async function readyToUpdate(
  transport: ConfigTransport,
  conflict: { readonly baseRevision: string; readonly conflictRevisionId: string | null },
  signal: AbortSignal,
  /** The unit a lead's draft is about; `null` for the whole company. */
  scope: string | null = null,
): Promise<UpdateReadiness> {
  const answer = await transport.current(signal);
  if (answer.status !== 200 || !isRecord(answer.body))
    return { kind: "unknown", detail: unanswered(answer) };
  const active = revisionOfEtag(answer.etag);
  if (active === null)
    return { kind: "unknown", detail: "The engine did not name its active revision." };
  const document = answer.body as CompanyDocument;
  if (active === conflict.baseRevision) return { kind: "behind" };
  // A lead reads no history, so the unit the node serves now is the one (see
  // the module doc).
  if (scope === null) {
    const target = conflict.conflictRevisionId;
    let descends = target === null || active === target;
    let at: string | null = active;
    for (let step = 0; !descends && step < UPDATE_ANCESTRY_LIMIT && at !== null; step++) {
      const revision = await transport.revision(at, signal);
      if (revision.status !== 200 || !isRecord(revision.body))
        return { kind: "unknown", detail: unanswered(revision) };
      const parent = revision.body.parent_revision_id;
      at = typeof parent === "string" && parent !== "" ? parent : null;
      if (at === target) descends = true;
      else if (at === conflict.baseRevision) return { kind: "behind" };
    }
    if (!descends) return { kind: "behind" };
  }

  const request = checkRequest({
    mode: "edit",
    baseRevision: active,
    base: document,
    sent: toDocument(fromDocument(document)),
    scope,
  });
  const checked = classifyCheck(await transport.send(request, signal), "edit", active, scope);
  if ((checked.status === "clean" || checked.status === "problems") && checked.derived) {
    return { kind: "ready", revisionId: active, document, derived: checked.derived };
  }
  if (checked.status === "conflict") {
    return {
      kind: "unknown",
      detail: "The configuration changed again while it was being read. Try again.",
    };
  }
  return {
    kind: "unknown",
    detail:
      checked.status === "unchecked"
        ? uncheckedSentence(checked)
        : "The engine did not describe the organization.",
  };
}
