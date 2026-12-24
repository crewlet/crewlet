/**
 * Who set each property, from the object's own change log.
 *
 * # The one thing this product can say that a tracker cannot
 *
 * Every write in this engine is attributed to somebody — a seat, a person, a
 * login bound to no seat — and carries the turn it happened in. So a properties rail
 * here can say `set by ada · 3h ago · turn ↗` on the row, where Jira, Linear
 * and ClickUp can only put an actor on a feed entry and leave the reader to
 * match it up. `ObjectHeader.Fact` and `PropertiesRail.Property` were both
 * built to render that line and NOTHING EVER PASSED ONE: the field was
 * declared, the markup was written, the class was in the stylesheet, and the
 * producer was never written — so the product's own differentiator rendered on
 * zero rows.
 *
 * # It is a derivation, not a wire field
 *
 * The engine already answers it. `work_item` returns `history[]`, each entry
 * carrying `actor`, `actor_kind`, `turn_id`, `at` and a `fields` bag keyed on
 * the tracker's own field names — every one [CHANGE_FIELDS] names — and
 * the item screen already reads it for the History tab. So this is a walk over
 * data the page has in hand, not a query, and it costs nothing to render.
 *
 * # The window is why an absent answer is an answer
 *
 * `history` is the newest `DetailHistoryDefault` (50) changes, `log_seq DESC`.
 * A property whose last change fell out of that window has no attribution HERE
 * — and the honest response is no line at all. Naming the oldest entry in the
 * window would read as "ada set this" when what happened is "ada made the
 * oldest change we can still see", which is a fact about the page size.
 *
 * # A create attributes nothing
 *
 * A create sets every field at once, and the rail already states who filed the
 * task and when — its Reporter row and its record — so attributing the create
 * drew one sentence naming seven fields ("Priority, Assignee, Reporter,
 * Project, Type, Labels and Due · set by …") under whichever of them came
 * last, reading as that one field's provenance. The line is for what CHANGED
 * after the task was filed, which is the question a reader asks of a row; a
 * field nobody has touched since the create draws none.
 *
 * # Named as the person, as every record names them
 *
 * The engine records every author the one way (`iam.ActorFor`): a person the
 * identity directory binds to a seat AS that seat, kind `human`; anybody
 * bound to none under their whole login, kind `operator`; and the CREDENTIAL
 * they acted through beside either as `operator_id`. So `actor` is already the
 * name the activity feed beside the rail draws — one person, one name on one
 * page — and nothing here re-derives a person from a credential. Which
 * credential wrote is [throughOf]'s, a column of its own.
 */

import type { SetBy } from "~/app/frame/ObjectHeader.tsx";
import type { WorkChange } from "~/protocol/index.ts";
import { CHANGE_FIELDS } from "~/contract/attribution.ts";
import { ADVISOR_LOGIN, ASSIST_CREDENTIAL_PREFIX } from "~/contract/identity.ts";
import { tierATokenOf } from "~/lib/login.ts";

/** The author kinds the wire carries, as `SetBy` spells them. */
const KINDS = new Set(["agent", "human", "operator", "system"]);

/** One of the names [CHANGE_FIELDS] declares — a typo is a compile failure. */
export type ChangeField = (typeof CHANGE_FIELDS)[number];

/**
 * The latest change to each named property, keyed on the property's own name.
 *
 * NEWEST FIRST IS THE INPUT ORDER, so the first entry naming a field wins and
 * nothing has to compare instants. The server orders on `log_seq`, which is a
 * position on one stream rather than a clock, so it is the ordering that holds
 * when two nodes wrote in the same second.
 */
export function attribution(history: readonly WorkChange[] | undefined): Map<string, SetBy> {
  const out = new Map<string, SetBy>();
  for (const change of history ?? []) {
    // A change with no actor attributes nothing: the line's whole content is
    // who, and "set by" with nobody after it is worse than silence.
    if (!change.actor) continue;
    if (change.kind === "created") continue;
    for (const [field, delta] of Object.entries(change.fields ?? {})) {
      if (out.has(field)) continue;
      out.set(field, {
        actor: change.actor,
        // A KIND THE WIRE DOES NOT SPELL IS DROPPED rather than passed
        // through: the line's outline is drawn from it.
        actorKind: KINDS.has(change.actor_kind ?? "")
          ? (change.actor_kind as SetBy["actorKind"])
          : undefined,
        turnId: change.turn_id || undefined,
        at: change.at,
        cleared: emptied(delta),
      });
    }
  }
  return out;
}

/**
 * The credential a write was made through, where it says something its author
 * does not — or empty.
 *
 * TWO NAMES, because every trail records two: the AUTHOR whose authority a
 * write exercised, and the CREDENTIAL it was made through — a person's machine
 * token (`pat:<id>`) or browser session (`session:<lineage>`). A Tier A token's
 * login is both, and "token:ops through token:ops" says one thing twice, so
 * that credential is not repeated. The engine's command line draws the same
 * line (`describeAuthor` in cmd/crewlet).
 */
export function throughOf(author: string, operatorId: string | undefined): string {
  // THE ASSISTANT IS SAID, NEVER ITS GRANT: `assist:<grant>` is an id a reader
  // cannot use, and the record of the grant is the audit trail's to show.
  if (assisted(operatorId)) return ASSISTANT;
  return operatorId && operatorId !== author ? operatorId : "";
}

/** What the Dashboard Assistant is called beside the person it wrote for. */
const ASSISTANT = "Ask Crewlet";

/**
 * Whether a write came through the Dashboard Assistant: its credential is an
 * assistant grant (`assist:<grant>`, the class `iam.AssistPrefix` names).
 *
 * THE SERVER'S MARK, NEVER THE CLIENT'S. The engine writes `operator_id` from
 * the grant the request was authenticated with, so it cannot be claimed by a
 * page. A person's own save of a draft the assistant filled in is their save,
 * through their own session, and reads as theirs alone.
 */
export function assisted(operatorId: string | null | undefined): boolean {
  return !!operatorId && operatorId.startsWith(ASSIST_CREDENTIAL_PREFIX);
}

/**
 * What a recorded author is called: the Advisor where it acted with nobody asked, whose
 * login (`engine:advisor`) a reader has never seen, and any other as it is recorded.
 */
export function calledAuthor(author: string): string {
  return author === ADVISOR_LOGIN ? "the Advisor" : author;
}

/**
 * An author's name as a history line says it: "Morgan, with the assistant"
 * where the write came through the assistant, else the name alone.
 */
export function authorWords(name: string, operatorId: string | null | undefined): string {
  return assisted(operatorId) ? `${name}, with ${ASSISTANT}` : name;
}

/**
 * The credential classes the engine names in `operator_id` (`iam.ActorFor`)
 * by an id, as the Account page names them: a personal access token
 * (`pat:<id>`) and a signed-in session (`session:<lineage>`).
 */
const CREDENTIAL_KINDS: Readonly<Record<string, string>> = {
  pat: "personal access token",
  session: "signed-in session",
};

/**
 * A credential named by its class and an id, read apart: what KIND it is in
 * words ("personal access token") and the id, which names nothing a person
 * knows and is the screen's to give behind a copy control. Null for any
 * other credential: a Tier A token's login, which is a name, or the
 * assistant's grant ([credentialWords]).
 */
export function credentialOf(operatorId: string): { kind: string; id: string } | null {
  const colon = operatorId.indexOf(":");
  const kind = colon > 0 ? CREDENTIAL_KINDS[operatorId.slice(0, colon)] : undefined;
  return kind ? { kind, id: operatorId.slice(colon + 1) } : null;
}

/**
 * A credential as a sentence says it: "a personal access token", "a signed-in
 * session", never the id (`pat:01a1dc39-…`, `session:01a1dc41-…`), which
 * names nothing a person knows; a Tier A token by its own name ("the API
 * token founder"); the assistant as itself.
 */
export function credentialWords(operatorId: string): string {
  if (assisted(operatorId)) return ASSISTANT;
  const credential = credentialOf(operatorId);
  if (credential) return `a ${credential.kind}`;
  const token = tierATokenOf(operatorId);
  return token ? `the API token ${token}` : operatorId;
}

/**
 * A recorded author and the credential beside it, as one line a person reads:
 * `jane.doe (through a personal access token)`, or the author alone where
 * [throughOf] has nothing to add. Empty where no author was recorded, which a
 * caller renders as its own "nobody recorded" rather than as a name.
 *
 * `author` is the label the record carries, which is what the credential is
 * compared with (a Tier A token acting as itself is recorded under its own
 * login, and is not "through" itself); `name` is what the reader is told it
 * is, where the caller has a better name for it than the label (a seat's name
 * on the chart, a login in words, [nameOfIn] in `lib/seats.ts`).
 */
export function authorLabel(
  author: string,
  operatorId: string | undefined,
  name: string = author,
): string {
  const parts = authorParts(author, operatorId, name);
  return parts.through ? `${parts.name} (${parts.through})` : parts.name;
}

/**
 * [authorLabel]'s two halves apart: who, and the credential they wrote through
 * ("through a personal access token"), empty where there is none. A table cell
 * draws the second under the first, where a narrow column cut the one line
 * at "jane-founder (through s…".
 */
export function authorParts(
  author: string,
  operatorId: string | undefined,
  name: string = author,
): { name: string; through: string } {
  if (!author) return { name: "", through: "" };
  if (assisted(operatorId)) return { name: authorWords(name, operatorId), through: "" };
  const through = throughOf(author, operatorId);
  return { name, through: through ? `through ${credentialWords(through)}` : "" };
}

/**
 * Whether this change took the field's value AWAY.
 *
 * THE ONE THING THAT LICENSES PROVENANCE UNDER A BLANK. A rail draws no "set
 * by" under a value that is not there — it would claim a record of somebody
 * setting nothing — but a change that EMPTIED the field is a record the log
 * genuinely holds, and it reads "cleared by". Without this the two are
 * indistinguishable here and the honest rail has to drop both.
 *
 * `worklet.Delta` carries `From` and `To` with no `omitempty`
 * (`internal/worklet/mutation.go`), so every delta this engine has written has
 * both keys and an emptied field is `to: ""`. The defensive arm below is for a
 * payload this build cannot type-check, which is a smaller claim: a delta
 * whose shape is unreadable says nothing about a clearing either way.
 */
function emptied(delta: unknown): boolean {
  if (!delta || typeof delta !== "object") return false;
  if (!("to" in delta)) return false;
  const to = (delta as { to?: unknown }).to;
  return to === "" || to === null || to === undefined;
}
