/**
 * What an answer from the configuration surface MEANS — the pure half of
 * `protocol/configWrite.ts`.
 *
 * ONE READING OF A `/config` REFUSAL, for every screen that writes the
 * company document: the builder's check and save, a budget raised in place,
 * an MCP server added, a model chosen. Each of those used to be one more place
 * a 409 could be read as "invalid" or a 503 as "refused", and the reading that
 * matters most — whether a write that got no answer may have landed — is the
 * one that is easiest to get wrong and hardest to notice wrong.
 *
 * PURE, IMPORTING NOTHING BUT TYPES AND `engineAnswer.ts` (itself importing
 * nothing), so the builder's model (which may not reach the network, a clock
 * or a global, `model/boundary.test.ts`) can classify through it rather than
 * keeping a second copy of the rule. The network half is `configWrite.ts`.
 */

import type { SeatHeldHolder } from "../contract/config.ts";
import { answeredByEngine } from "./engineAnswer.ts";
import type { ConfigProblem, ConfigWarning, Derived } from "./types.ts";

/** What the engine answered: its status, its parsed body and its entity tag.
 *  Status 0 is a request that was never fully answered. */
export interface ConfigAnswer {
  readonly status: number;
  readonly body: unknown;
  readonly etag?: string | null;
  /**
   * Whether the answer carried the engine's mark ([markedByEngine]): false
   * for one something in front of the engine wrote, whatever its body says.
   * REQUIRED, so no answer is built without saying whose it is: `answerOf`
   * records what the response said, and a fixture says `true` for the engine
   * it plays.
   */
  readonly fromEngine: boolean;
  /**
   * Whether the READER could not read the answer ([RestError.unread]): its
   * body then names no code and its `detail` is the reader's own sentence,
   * never a gateway's. Absent for an answer it read.
   */
  readonly unread?: boolean;
  /**
   * When the ENGINE said to ask again ([RestError.retryHint]): its `503`'s
   * `Retry-After` in whole seconds, ZERO where it named none (waiting will not
   * clear the cause), and null or absent for every other answer.
   */
  readonly retryHint?: number | null;
}

/** Why the engine holds a revision the write was not built on. */
export type ConfigConflictReason =
  /**
   * `412 revision_advanced`: another write activated after the base the
   * write's `If-Match` named — `409` for one that named none.
   */
  | "revision_advanced"
  /** `412 already_configured`: a company exists, and the write was creating one. */
  | "already_configured"
  /** `409` or `412 no_active_revision`: the write edits a company the engine no longer holds. */
  | "no_active_revision"
  /** `412 entity_exists`: a create-only entity write named an id the revision already carries. */
  | "entity_exists";

/** What a refusal from the configuration surface means. */
export type ConfigRefusal =
  /**
   * The engine refused the caller on AUTHORITY: this surface is guarded in
   * full. `code` is the refusal's own — `unauthorized` for a grant the caller
   * does not hold, `step_up_required` for a confirmation they declined,
   * `csrf_origin`, `invalid_token` — because each sends a person somewhere
   * different, and only the first is a grant to ask an administrator for.
   */
  | { readonly kind: "guarded"; readonly code: string }
  /**
   * `403 config_managed`: the credential was ACCEPTED and is not one the
   * deployment lets change the company document — another system manages it
   * (ADR-0030), whatever grant or subtree the caller holds. Nothing was
   * stored, and no retry with this credential changes the answer;
   * [managedSentence] is how a screen says so.
   */
  | { readonly kind: "managed"; readonly managedBy: readonly string[] }
  | {
      readonly kind: "conflict";
      readonly reason: ConfigConflictReason;
      /** The revision the engine holds instead, where it named one. */
      readonly currentRevisionId: string | null;
    }
  | ConfigNotServing
  /**
   * A `503` that stored nothing, for a condition of the node that waiting
   * clears (it carried a `Retry-After`): who holds the human seats a write
   * removes could not be read just now. Certain, like a drain's: a check asks
   * again, and a save that met it wrote nothing.
   */
  | { readonly kind: "unavailable"; readonly detail: string }
  | ConfigUnsettled
  /** The document or the request was refused: every other status. */
  | {
      readonly kind: "problems";
      /** Never empty: a refusal carrying none is given one at document level from its detail. */
      readonly problems: readonly ConfigProblem[];
      readonly derived: Derived | null;
      readonly code: string;
      readonly hint: string;
      /**
       * The revision the refusal is ABOUT, where it named one: the active
       * revision a node cannot open ([UNREADABLE_REVISION_CODES]), which a
       * whole document replaces where it is unsealed.
       */
      readonly revisionId?: string;
      /**
       * On `feature_withheld` (ADR-0209), the plan page to ask for the
       * feature on, `want` set to it; absent where none is set.
       */
      readonly planPage?: string;
    };

/**
 * The `409`s that refuse a revision THIS NODE CANNOT OPEN: stored without a
 * seal (`unsealed_*`), sealed under a key the node's keyring does not hold
 * (`unreadable_*`), or in a form this build does not read. None of them is a
 * race: no re-read changes the answer, and reading one as `revision_advanced`
 * offered a reload that met the same refusal for ever. Each carries the
 * engine's own sentence (`detail`) and remedy (`hint`), and names the revision
 * (`revision_id`).
 */
export const UNREADABLE_REVISION_CODES: ReadonlySet<string> = new Set([
  "unsealed_revision",
  "unsealed_fleet_revision",
  "unreadable_revision",
  "unreadable_fleet_revision",
  "unknown_seal_revision",
]);

/**
 * Whether a refusal is the active revision stored WITHOUT A SEAL: the one
 * unreadable revision a write can replace, with a whole document that reads
 * nothing from it (`PUT /config`).
 */
export function isUnsealedRefusal(refusal: {
  readonly kind: string;
  readonly code?: string;
}): boolean {
  return (
    refusal.kind === "problems" &&
    (refusal.code === "unsealed_revision" || refusal.code === "unsealed_fleet_revision")
  );
}

/**
 * A `503` of a node that serves no write now, refused BEFORE anything read the
 * request, so nothing was stored: the 5xx that are certain. The kind is the
 * code, and each has a remedy of its own:
 *
 *  - `draining`: it is going away. Another node takes the same write;
 *  - `starting`: it is about to serve. The same write sent again in a moment
 *    is right;
 *  - `engine_failed`: its engine can't run, and is started again by itself;
 *  - `engine_stopped`: somebody stopped it, and has to start it again.
 */
export interface ConfigNotServing {
  readonly kind: "draining" | "starting" | "engine_failed" | "engine_stopped";
  readonly detail: string;
}

const NOT_SERVING: ReadonlySet<string> = new Set<ConfigNotServing["kind"]>([
  "draining",
  "starting",
  "engine_failed",
  "engine_stopped",
]);

const isNotServing = (code: string): code is ConfigNotServing["kind"] => NOT_SERVING.has(code);

/**
 * An answer that does not say whether a write landed: never answered, or a
 * 5xx that is none of the certain ones above. For a WRITE this is "it may
 * have landed", so settle it before believing either way; for a check, ask
 * again later. Both causes share that, and differ only in what a screen
 * SAYS, which is [unsettledSentence].
 */
export interface ConfigUnsettled {
  readonly kind: "unsettled";
  /**
   * Whether the ENGINE answered ([answeredByEngine]). False where nothing did
   * (a dropped connection, the client's own deadline) or something in front
   * of it did (a gateway's 504 page, a proxy's 403 or 413), whatever the
   * status: its answer never reached this screen; and where what came back
   * under its mark could not be read ([unreadUnderMark]). True where it
   * answered a 5xx of its own, which is an engine that FAILED, possibly after
   * it stored the revision.
   */
  readonly answered: boolean;
  /**
   * Whether what came back carried the engine's mark and could not be read
   * ([ConfigAnswer.unread]): nothing here knows what it said, so it is said in
   * `detail`, the reader's own sentence, never as an engine that did not
   * answer ([unsettledSentence]). Absent for every other answer.
   */
  readonly unreadUnderMark?: boolean;
  /** The status that came back; 0 where nothing did. */
  readonly status: number;
  /** The engine's own sentence where it answered, else what the transport knows. */
  readonly detail: string;
  /**
   * The revision the write STORED, where the engine said so: a `503` with
   * `outcome: "unknown"` is a write that stored this revision and got no
   * answer to its activation. Whether it is the company is then a read of
   * `/config` away, and if it is not, a revert of this revision makes it so;
   * sending the write again makes a second revision over it. Absent for every
   * other unsettled answer, which names nothing it stored.
   */
  readonly storedRevisionId?: string;
  /**
   * The node whose history alone holds `storedRevisionId`: a revision whose
   * activation did not land is in no other node's history, so its revert is
   * answered by that node and `404` by any other.
   */
  readonly node?: string;
}

/**
 * What an unsettled answer was, as the one sentence every screen opens with,
 * before its own word on what may have happened and what to do.
 *
 * "DID NOT ANSWER" ONLY WHERE THE ENGINE'S ANSWER NEVER ARRIVED. A 5xx the
 * engine wrote was read as "the engine did not answer" while its log showed
 * it answering, which sent the reader to their network for an engine that had
 * failed and said why. Nor where what came back carried its mark and could
 * not be read ([ConfigUnsettled.unreadUnderMark]): the reader's sentence says
 * it came back and that nothing here knows what it said.
 */
export function unsettledSentence(refusal: ConfigUnsettled): string {
  if (refusal.unreadUnderMark) {
    const said = refusal.detail.trim();
    return `${said.charAt(0).toUpperCase()}${said.slice(1)}${/[.!?]$/.test(said) ? "" : "."}`;
  }
  if (!refusal.answered) return "The engine did not answer.";
  const detail = refusal.detail.trim();
  if (detail === "") return `The engine failed with status ${refusal.status}.`;
  return `The engine failed: ${/[.!?]$/.test(detail) ? detail : `${detail}.`}`;
}

/**
 * What a write a node refused while it serves none says: that nothing was
 * stored, and why. The `detail` of one whose engine is down is left out: it tells
 * whoever built the request how to read the reason, or to start it, which no
 * session can.
 */
export function notServingSentence(refusal: ConfigNotServing): string {
  const because = refusal.detail ? `: ${refusal.detail}` : ".";
  switch (refusal.kind) {
    case "draining":
      return `This node is draining and stored nothing${because}`;
    case "starting":
      return `This node is still starting and stored nothing${because}`;
    case "engine_failed":
      return "This node’s engine can’t run, so nothing was stored. It is started again by itself.";
    case "engine_stopped":
      return "This node was stopped, so nothing was stored. It stays so until somebody starts it.";
  }
}

/**
 * Why a managed company document cannot be changed from here, naming who
 * manages it (ADR-0030) — the ONE sentence every screen shows for it, whether
 * the viewer said so before a press or the engine refused one.
 *
 * MANAGED IS NOT A PERMISSION THIS PERSON LACKS, it is where the company is
 * written: another system renders the document and writes it with its own
 * token, and replaces any revision made here at its next reconcile. So the
 * sentence says where to change it.
 */
export function managedSentence(managedBy: readonly string[]): string {
  return `Managed by ${managerOf(managedBy)}. Change it there.`;
}

/**
 * Who manages a company document, as a sentence names it: the writers the
 * engine reported, or "another system" where it named none.
 */
export function managerOf(managedBy: readonly string[]): string {
  return managedBy.length > 0 ? managedBy.join(", ") : "another system";
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

/**
 * Whether the engine wrote `answer` ([answeredByEngine]): the one test a
 * reader asks before it reads a status or a body as the engine's, a 404 as no
 * document among them.
 */
export function engineWrote(answer: ConfigAnswer): boolean {
  const body = isRecord(answer.body) ? answer.body : {};
  return answeredByEngine(answer.status, text(body.error), answer.fromEngine);
}

/**
 * What a non-2xx answer from `/config` means.
 *
 * A 2xx is the caller's to read, because what a success says differs by what
 * was asked (a dry run's base, a save's revision); every refusal means the
 * same thing whichever write it answered.
 */
export function classifyConfigRefusal(answer: ConfigAnswer): ConfigRefusal {
  const body = isRecord(answer.body) ? answer.body : {};
  const code = text(body.error);
  // NOT THE ENGINE'S ANSWER, FIRST, whatever its status: nothing came back,
  // or something in front of the engine answered (a gateway's 504, a proxy's
  // 403 or 413, its HTML or its JSON). It says nothing about what the engine
  // did, so it is no refusal of the engine's to read by status: read as one,
  // a proxy's 403 asked a person for a grant and its 413 for a smaller draft,
  // for a write that may have landed.
  if (!answeredByEngine(answer.status, code, answer.fromEngine)) {
    return {
      kind: "unsettled",
      answered: false,
      status: answer.status,
      // THE READER'S OWN WORDS, where nothing came back or it could not read
      // the body ([ConfigAnswer.unread]), never a gateway's.
      detail: answer.status === 0 || answer.unread === true ? text(body.detail) : "",
      ...(answer.unread === true && answer.fromEngine ? { unreadUnderMark: true } : {}),
    };
  }
  // THE ENGINE'S WORDS FOR WHAT HAPPENED, never its bare code: its detail, a
  // 5xx's `reason` (a 503 `unavailable` says why there), else its sentence for
  // the code, which every code it writes carries. Read as the bare code, an
  // internal failure was "The engine failed: internal_error."
  const said =
    text(body.detail) || (answer.status >= 500 ? text(body.reason) : "") || text(body.message);
  const refusedWithStatus = `The engine refused the change with status ${answer.status}.`;
  // A MANAGED DOCUMENT'S REFUSAL IS NOT ABOUT THE CREDENTIAL, which the
  // engine accepted: it is about where the company is written (ADR-0030), so
  // it is its own answer rather than a grant to ask for. FIRST, because it is
  // also a 403: read as a guarded refusal it would send a person who holds
  // every grant to an administrator who cannot help them.
  if (answer.status === 403 && code === "config_managed") {
    const managedBy = Array.isArray(body.managed_by)
      ? body.managed_by.filter((id): id is string => typeof id === "string")
      : [];
    return { kind: "managed", managedBy };
  }
  // A WRITE REFUSED PART BY PART. Without Admin the engine admits a
  // write only where everything it changes is inside a unit the caller leads,
  // and its refusal names each part that is not (`refused`,
  // `configapi.RefusedChange`): the caller holds what they need for the rest,
  // so it is a problem with the draft, placed on each seat and unit it names,
  // and not a refusal of the person. A caller who leads no unit is refused
  // every part the same way, and a writer that knows its draft is the whole
  // company reads that as the grant they lack (the builder's `classifyCheck`).
  const refused = Array.isArray(body.refused) ? body.refused.filter(isRecord) : [];
  if (answer.status === 403 && refused.length > 0) {
    return {
      kind: "problems",
      problems: refused.map(refusedProblem),
      derived: null,
      code,
      hint: text(body.hint),
    };
  }
  if (answer.status === 401 || answer.status === 403) return { kind: "guarded", code };
  // A 409 THAT IS NOT A RACE. `seat_held` refuses a write taking a human seat
  // out of the company while something holds it — a person, a service
  // account, an open invitation: nothing about it moves with a newer
  // revision, so reading it as one offered to update a draft onto the very
  // revision it was built on, for ever. It is a problem with the draft, one
  // per held seat, which freeing the seat clears.
  if (answer.status === 409 && code === "seat_held") {
    return {
      kind: "problems",
      problems: heldSeatProblems(body.held, said || refusedWithStatus),
      derived: null,
      code,
      hint: text(body.hint),
    };
  }
  // A 503 THAT STORED NOTHING. `seat_holders_unavailable` refuses a write
  // taking a human seat out of the company on a node that couldn't read who
  // holds it: the engine refused it before writing anything. Read as
  // unreachable, the builder settled that definite "nothing was written" as a
  // save that might have landed, and showed the bare code. WHERE WAITING
  // CLEARS IT (a Retry-After came with it) it is a condition to ask again
  // about, which a check does and a save never doubts; where it does not (an
  // evicted node, a full identity log) it is a problem with this change, on
  // each seat the write removes, in the engine's own words for what clears
  // it, and it stays until the draft or the node changes.
  if (answer.status === 503 && code === "seat_holders_unavailable") {
    if ((answer.retryHint ?? 0) > 0) return { kind: "unavailable", detail: said };
    const seats = Array.isArray(body.seats)
      ? body.seats.filter((seat): seat is string => typeof seat === "string")
      : [];
    return {
      kind: "problems",
      problems:
        seats.length > 0
          ? seats.map((seat): ConfigProblem => ({
              path: "",
              segments: null,
              kind: "seat_holders_unavailable",
              seat,
              message: said || refusedWithStatus,
            }))
          : [
              {
                path: "",
                segments: null,
                kind: "seat_holders_unavailable",
                message: said || refusedWithStatus,
              },
            ],
      derived: null,
      code,
      hint: text(body.hint),
    };
  }
  // A FEATURE WHATEVER RUNS THE ENGINE WITHHOLDS, which no re-read changes
  // (ADR-0209): a problem at the setting the draft took it up in, in the
  // engine's words, with the plan page to ask for it on; never a race.
  if (answer.status === 409 && code === "feature_withheld") {
    const planPage = text(body.plan_page);
    return {
      kind: "problems",
      problems: [
        { path: text(body.path), segments: null, kind: code, message: said || refusedWithStatus },
      ],
      derived: null,
      code,
      hint: text(body.hint),
      ...(planPage ? { planPage } : {}),
    };
  }
  // A REVISION THIS NODE CANNOT OPEN, which no re-read changes: a problem
  // in the engine's own words, never a race ([UNREADABLE_REVISION_CODES]).
  if (answer.status === 409 && UNREADABLE_REVISION_CODES.has(code)) {
    const revisionId = text(body.revision_id);
    return {
      kind: "problems",
      problems: [{ path: "", segments: null, kind: code, message: said || refusedWithStatus }],
      derived: null,
      code,
      hint: text(body.hint),
      ...(revisionId ? { revisionId } : {}),
    };
  }
  if (answer.status === 409 || answer.status === 412) {
    const reason: ConfigConflictReason =
      code === "no_active_revision"
        ? "no_active_revision"
        : code === "already_configured"
          ? "already_configured"
          : code === "entity_exists"
            ? "entity_exists"
            : "revision_advanced";
    return {
      kind: "conflict",
      reason,
      currentRevisionId: text(body.current_revision_id) || null,
    };
  }
  const detail = said;
  // THE CERTAIN 5xx ([ConfigNotServing]). Read as unreachable, a save that met
  // a restarting node was settled as one that might have landed, for a write
  // nothing ever read.
  if (answer.status === 503 && isNotServing(code)) return { kind: code, detail };
  if (answer.status >= 500) {
    // A WRITE THAT STORED ITS REVISION and got no answer to its activation
    // says which revision, and on which node: what a screen needs to tell a
    // person to look rather than send it again.
    const stored = body.outcome === "unknown" ? text(body.stored_revision_id) : "";
    return {
      kind: "unsettled",
      answered: true,
      status: answer.status,
      detail,
      ...(stored ? { storedRevisionId: stored, node: text(body.node) } : {}),
    };
  }
  // Every other refusal is about the document or the request that carried it:
  // a validation error, a patch the engine could not apply, a body too large.
  const problems = Array.isArray(body.problems) ? (body.problems as ConfigProblem[]) : [];
  const message = detail || refusedWithStatus;
  return {
    kind: "problems",
    problems:
      problems.length > 0
        ? problems
        : [{ path: "", segments: null, kind: "invalid", message } as ConfigProblem],
    derived: isRecord(body.derived) ? (body.derived as unknown as Derived) : null,
    code,
    hint: text(body.hint),
  };
}

/**
 * One part of a write the caller may not make, as a problem about the seat or
 * the unit it is (`seat` by handle, `unit` by KEY — where a validation
 * problem's `unit` is the unit's name, its kind `refused` says which) or
 * about the company.
 */
function refusedProblem(entry: Record<string, unknown>): ConfigProblem {
  const kind = text(entry.kind);
  const id = text(entry.id);
  return {
    path: "",
    segments: null,
    kind: "refused",
    ...(kind === "seat" ? { seat: id } : {}),
    ...(kind === "unit" ? { unit: id } : {}),
    message: refusedSentence(entry),
  };
}

/** What a refused part says, by WHY the engine refused it. */
export function refusedSentence(entry: Record<string, unknown>): string {
  const kind = text(entry.kind);
  const id = text(entry.id);
  const value = text(entry.value);
  const place = text(entry.place);
  const op = text(entry.op) || "changed";
  const grant = "takes Admin access";
  const subject = kind === "seat" ? `@${id}` : `Unit ${id}`;
  const where = place ? `in ${place}` : "at the company's top level";
  if (kind === "document") {
    return `This write changes nothing, and storing the company as it is ${grant}.`;
  }
  if (kind === "setting") return `The company's ${id} setting ${grant}.`;
  switch (text(entry.why)) {
    case "credential":
      return `${subject}: ${value} is a credential, and setting, changing or clearing one ${grant}.`;
    case "key":
      return `${subject}: ${value} is how another system finds it, and changing it ${grant}.`;
    // A GRANT THE SEAT'S ROLE CARRIES: `health_tools` hands a seat the
    // administrator's view of the deployment, and `email_budget` a share of the
    // emails every agent sends under one name, so what a seat holds of either is
    // the administrator's to decide, set or cleared.
    case "grant":
      return value === "email_budget"
        ? `${subject}: how many emails an agent may receive and send counts for the whole company, so changing it ${grant}.`
        : `${subject}: ${value} gives the seat what only Admin access reads, so setting or clearing it ${grant}.`;
    // AN MCP LIMIT THE WRITE WOULD LIFT OR LOOSEN for the seat, by editing a
    // block or moving the seat out from under one: a lead may narrow what a
    // server lets their team do, never widen it, so `value` is the limit as
    // the seat is held to it today and the default sentence ("outside the
    // units you lead") would be false of a seat in the lead's own team.
    case "widens":
      return `${subject}: ${value} would lift or loosen a limit on an MCP server, which a lead may only narrow, so changing it ${grant}.`;
    // AN AGENT'S ACCESS RAISED AT AN INTEGRATION: the engine says what would be
    // raised there in words (`detail`), since only it knows a vendor's levels.
    case "raises":
      return `${subject}: ${text(entry.detail) || `${value} would be raised`}. Turning an integration on for an agent, or raising what it may do there, ${grant}, on the integration's Agents tab.`;
    case "self":
      return `${subject}'s own lead and place decide who may change it, so changing them ${grant}.`;
    // HOW MUCH A TEAM MAY USE is shared out by whoever leads the team above it,
    // so its own lead is refused though the team is theirs.
    case "limit":
      return place
        ? `${subject}: ${value} is set by whoever leads ${place}, the team it is in, or with Admin access.`
        : `${subject}: what a team at the top of the chart may use ${grant}.`;
    // A REFERENCE AT THE ROOT names a root seat or nothing at all: the engine
    // places both there, so neither is said to be a seat.
    case "lead":
      return place
        ? `${subject}'s lead would be ${value}, in ${place}, outside the units you lead.`
        : `${subject}'s lead would be ${value}, which names no seat inside the units you lead.`;
    case "manages":
      return place
        ? `${subject} would manage ${value}, in ${place}, outside the units you lead.`
        : `${subject} would manage ${value}, which names nothing inside the units you lead.`;
    // The ADDED object, and where an entry already naming its id sits.
    case "named":
      return `${subject}: a lead or manages entry ${where} already names ${value}, outside the units you lead, so adding it ${grant}.`;
    case "duplicate":
      return `${value} answers to two seats or units, and only Admin access can change them.`;
    default:
      return text(entry.side) === "after"
        ? `${subject} would sit ${where}, outside the units you lead.`
        : `${subject} sits ${where}, outside the units you lead, so it cannot be ${op} here.`;
  }
}

/**
 * One problem per seat a `409 seat_held` names, each about that seat (by its
 * handle) and naming the ONE thing holding it (`SeatHeldHolder`) with the
 * command that frees it. A body that names none is one problem at document
 * level carrying the refusal's own sentence.
 *
 * THE REMEDY IS THE HOLDER'S KIND. A person holds a human seat for as long as
 * they exist, so they are MOVED to another human seat or removed — never
 * unbound, which the engine refuses for a person; a service account is
 * unbound; an open invitation is cancelled. One remedy for all of them told
 * an administrator to unbind a person, which could never clear the refusal.
 *
 * IN THE DASHBOARD'S OWN WORDS, AT THE SCREEN THAT DOES IT: every one of
 * those remedies is a control in Settings › People (move, remove, unbind,
 * and Cancel on an open invitation), so the sentence names that screen and
 * never a command line or a raw id. It used to print `crewlet iam
 * cancel-invite <uuid>`, which sent a person who had the button one screen
 * away to a terminal, holding an id they had no use for.
 */
function heldSeatProblems(held: unknown, detail: string): ConfigProblem[] {
  const seats = isRecord(held) ? Object.entries(held).sort(([a], [b]) => a.localeCompare(b)) : [];
  const problems = seats.map(([seat, claim]): ConfigProblem => ({
    path: "",
    segments: null,
    kind: "seat_held",
    seat,
    message: `@${seat} ${heldBy(isRecord(claim) ? (claim as SeatHeldHolder) : {})}, then save again. The seat's page in the org chart says what holds it.`,
  }));
  return problems.length > 0
    ? problems
    : [{ path: "", segments: null, kind: "seat_held", message: detail }];
}

/** What holds one seat and how it is freed, as the middle of a sentence. */
function heldBy(claim: SeatHeldHolder): string {
  const id = text(claim.person);
  const login = text(claim.login);
  if (id && text(claim.kind) === "machine") {
    return `is held by the service account ${login || "with no login"}: unbind it in Settings › People first`;
  }
  if (id) {
    return `is held by ${login || "a person who has not signed in yet"}: move them to another human seat or remove them in Settings › People first`;
  }
  if (text(claim.invitation)) {
    return "is held by an invitation nobody has accepted yet: cancel it under Invitations in Settings › People first";
  }
  return "is held: free it in Settings › People first";
}

/**
 * The warnings a change INTRODUCES: the check's, less the ones the company
 * already had.
 *
 * A check answers every warning the whole document raises, and a company
 * already carrying one — a dangling `manages:` entry three seats away — would
 * otherwise stop every ceiling change on the same unrelated sentence until
 * somebody fixed it. What a person making a change has to see is what THEIR
 * change does: a seat ceiling now above the company's, a week now below its
 * own day, a server nobody is granted.
 */
export function introducedWarnings(
  before: readonly ConfigWarning[],
  after: readonly ConfigWarning[],
): ConfigWarning[] {
  const had = new Set(before.map((w) => `${w.path}\u0000${w.message}`));
  return after.filter((w) => !had.has(`${w.path}\u0000${w.message}`));
}

/**
 * A warning as the person who owns the company reads it: the engine's words
 * for them where it wrote some (`person`, which every advisory the setup
 * advisor acts on carries), and its own sentence where it did not.
 *
 * ONE READING FOR EVERY SCREEN THAT DRAWS A WARNING. `message` is the
 * operator's, the sentence `crewlet validate` prints, naming the document key
 * to change (`providers.llm.default`, `llm_intake`); drawn on a screen it
 * put config paths in front of somebody who never sees the document. The
 * engine writes both, so a screen never words a warning by itself (ADR-0060).
 */
export function warningWords(w: Pick<ConfigWarning, "message" | "person">): string {
  return w.person || w.message;
}

/** Who a warning's seat handle names, as the reader knows them. */
export type SeatNamer = (handle: string) => { name: string; agent: boolean } | undefined;
