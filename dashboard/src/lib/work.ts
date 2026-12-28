/**
 * The tracker's vocabulary and arithmetic, over values.
 *
 * NO REACT AND NO DOM, for the reason `textindex`'s ranking and the tracker's
 * own coercion table are pure on the engine's side: a rule that can only be
 * exercised by rendering a screen is a rule nobody re-measures, and every
 * judgement here — what a status is called, which column a filter builds, which
 * day a due date lands on — has a wrong form that reads as a different fact
 * rather than as a missing one.
 *
 * It also exists because the screens now SHARE these answers. A board, a list,
 * a calendar, a peek panel, an item page and My work all draw the same task,
 * and the previous screen's helpers lived inside the one file that happened to
 * need them first — which is how one screen came to import a change renderer
 * from the board.
 */

// THE ABSENT MARK IS THE DESIGN SYSTEM'S, for the reason `lib/format.ts`
// gives at its own copy of this import: spelled here as a literal it is a
// SECOND glyph beside `EmptyValue`'s en dash, and the work screens drew both
// at once. The constant rather than the component, because this module has
// no React in it and must not acquire any.
import { EMPTY_VALUE } from "@crewlethq/ui";
import {
  civilAt,
  civilKey,
  fmtCivilDay,
  fmtDateTime,
  humanize,
  plural,
  possessive,
} from "./format.ts";
import { dateTimeFormat, type DateShape } from "./formatters.ts";
import { companyDayOf, dayLabelIn, fmtCompanyDay } from "./companyDay.ts";
// MARKDOWN AS TEXT, from the pure half of the markdown files, never the
// renderer: `plainText` walks the grammar the renderer walks, and a private
// stripper here instead would be a second copy of its rules, which is the drift
// `textcut` and `whsec` each record.
import { plainText } from "./markdownText.ts";
import type { GlyphName } from "@crewlethq/icons/glyphs";
import type {
  WorkActivityRecord,
  WorkChange,
  WorkChecklistRow,
  WorkDecision,
  WorkDecisionOption,
  WorkFieldDef,
  WorkFieldValue,
  WorkGroup,
  WorkInboxNotice,
  WorkItemDetail,
  WorkItemRef,
  WorkLink,
  WorkProjectRow,
  WorkProjectTag,
  WorkStatus,
  WorkStatusDef,
  WorkSummary,
  WorkTaskCounts,
  WorkTypeDef,
  WorkView,
} from "~/protocol/index.ts";
import { CHANGES, GROUP_AXES, type WorkViewShape } from "~/contract/work.ts";

export type Tone = "neutral" | "positive" | "caution" | "critical" | "info";

// ---------------------------------------------------------------------------
// Where an item is
// ---------------------------------------------------------------------------

/**
 * What it takes to address a task: its id, the key it carries, and whether
 * that key is somebody else's.
 *
 * Every row shape the engine lists a task in carries the three, under the
 * names of the key they qualify — `key`/`key_collision` on a row, a hit and a
 * link, `subject_key`/`subject_key_collision` on a feed record and a notice
 * (whose id is its `task`, not its subject), `task_key`/`task_key_collision` on
 * a checklist item. The adapters below turn each into this, so a screen never
 * pairs an id with the wrong flag by hand.
 */
export interface ItemRef {
  id: string;
  key?: string;
  key_collision?: boolean;
}

/** What a turn's record says of its item, as far as addressing it goes ([turnItem]). */
export type TurnItemRef = Pick<WorkItemRef, "backend" | "id" | "key">;

/**
 * The address that opens a task: its KEY, unless another task claimed that
 * key first, and then its ID.
 *
 * A KEY TWO TASKS HOLD OPENS THE ONE THAT CLAIMED IT, on every node — the
 * engine resolves a key through its directory before it looks at a row, so
 * every link, chat message and comment written against the claimant keeps
 * reaching it. The task that did not claim it is flagged `key_collision`, and
 * a link, a peek, a selection or a tool call built from its key lands on the
 * claimant: every screen drew two `ENG-7`s and both opened the same task. Its
 * id is the one address that reaches it, and the engine's item route takes an
 * id as readily as a key.
 *
 * THE KEY EVERYWHERE ELSE, because it is what a person reads, pastes into chat
 * and types into a tool call — a page full of uuids is a page nobody can talk
 * about. And the id when a row carries no key at all, since an empty segment
 * addresses nothing.
 *
 * THE ONE PLACE THIS IS WRITTEN. The engine states the same sentence as
 * `worklet.ItemAddress`.
 */
export function itemAddress(ref: ItemRef): string {
  return ref.key && !ref.key_collision ? ref.key : ref.id;
}

/**
 * A cited task's evidence label without a leading copy of one of its `keys`
 * and the separator after it, as the Inbox draws it: after the task's
 * current key, a label that starts with a key read it twice ("GP-20 GP-20
 * sitemap fix").
 *
 * THE WRITE'S RULE, drawn: the engine stores a label this way
 * (`worklet.labelAfterKey`), and this keeps a label stored before it did
 * from reading the key twice. A whole key only: GP-2 is not the start of
 * GP-20, nor GP-20 of GP-20-b. Both read one case table
 * (`internal/worklet/testdata/evidence_labels.json`).
 */
export function labelAfterKey(label: string, keys: readonly string[]): string {
  for (const key of keys) {
    if (key === "" || !label.startsWith(key)) continue;
    const rest = label.slice(key.length);
    if (/^[\p{L}\p{N}_-]/u.test(rest)) continue;
    return rest.replace(/^[\s:,.\-\u2013\u2014\u00b7|]+/u, "");
  }
  return label;
}

/** Where a task's page is: `#/worklet/{address}`. See [itemAddress]. */
export function itemPath(ref: ItemRef): string[] {
  return ["worklet", itemAddress(ref)];
}

/**
 * Where a project's page is: `#/worklet/{KEY}`.
 *
 * A PROJECT KEY IS ITS ADDRESS — no two projects hold one — so this is the
 * route and nothing more. It is a function rather than an array written at the
 * call site so that no route into the tracker is spelled with a key by hand:
 * an item's route is the one shape that must never be.
 */
export function projectPath(key: string): string[] {
  return ["worklet", key];
}

/** A feed record's subject, as a task to address. */
export function subjectItem(row: {
  subject_id: string;
  subject_key?: string;
  subject_key_collision?: boolean;
}): ItemRef {
  return { id: row.subject_id, key: row.subject_key, key_collision: row.subject_key_collision };
}

/**
 * The task an inbox notice is about, as a task to address.
 *
 * ITS `task`, NEVER ITS SUBJECT. A notice about a task commit is about its own
 * subject, but a `prioritised` notice's subject is the PERSON whose list a
 * lead reordered, and its key is the task's — read as a subject, the one
 * notice whose key could open another task had a person's handle for an id,
 * and its link went to `#/worklet/{handle}`. A notice naming no task keeps its
 * key as its only address, and the engine never flags one.
 */
export function noticeItem(notice: WorkInboxNotice): ItemRef {
  return {
    id: notice.task ?? "",
    key: notice.subject_key,
    key_collision: notice.subject_key_collision,
  };
}

/** The task a checklist item sits on. */
export function checklistTask(row: WorkChecklistRow): ItemRef {
  return { id: row.task, key: row.task_key, key_collision: row.task_key_collision };
}

/** The other end of an item's link. */
export function linkedItem(link: WorkLink): ItemRef {
  return { id: link.other, key: link.key, key_collision: link.key_collision };
}

/** The task an item answer is about — its flag is on the ANSWER, beside `blocked`. */
export function detailItem(detail: WorkItemDetail): ItemRef {
  return { id: detail.task.id, key: detail.task.key, key_collision: detail.key_collision };
}

/**
 * The address a task's page moves to when it was opened by another of the
 * task's names, or null where it already stands at the task's address.
 *
 * A MOVE RE-KEYS A TASK AND ITS OLD KEY STILL OPENS IT (`former_keys`), so a
 * page opened at `ENG-56` (by a bookmark, a link, or the Move it was just
 * moved by) answered as `LEAD-43` and kept the old key in the address and in
 * the trail, which names the project by the key it reads there. The same
 * holds for a task opened by its id while it has a key of its own.
 *
 * ONLY A NAME THE ANSWER ITSELF CARRIES, so an answer to the address before
 * (kept while the new one is asked) never sends the page back to it.
 */
export function movedAddress(opened: string, detail: WorkItemDetail): string | null {
  const address = itemAddress(detailItem(detail));
  if (opened === address) return null;
  const { task } = detail;
  const named = opened.toUpperCase();
  const known =
    opened === task.id ||
    (task.former_keys ?? []).includes(named) ||
    (!detail.key_collision && task.key === named);
  return known ? address : null;
}

/**
 * The `backend` a turn's work item names when the item lives in Worklet. Every
 * turn and event record stores it, so it keeps this spelling; a screen
 * compares against it and names the item in Worklet's words instead.
 */
export const WORKLET_ITEM_BACKEND = "native";

/**
 * The task a TURN is charged to, or null where its item is another tracker's:
 * Worklet has no page of that one, answers no question about it, and may have a
 * task of the same key.
 *
 * A turn's work item is the turn's own record, not a tracker row, so it carries
 * no `key_collision`: its key may be one another task claimed first, and asked
 * for or opened by that key the claimant answers. So a task is addressed by its
 * id, which every route and question about a task takes. The key is still what
 * a turn SHOWS.
 */
export function turnItem(ref: TurnItemRef | null | undefined): ItemRef | null {
  if (ref?.backend !== WORKLET_ITEM_BACKEND) return null;
  return ref.id ? { id: ref.id } : { id: ref.id, key: ref.key };
}

/** The address of a turn's task ([turnItem]), or "" where there is none to open or ask about. */
export function turnAddress(ref: TurnItemRef | null | undefined): string {
  const task = turnItem(ref);
  return task ? itemAddress(task) : "";
}

/**
 * Whether an answer about the task with this `id` and `key` is the answer to a
 * question asked by `address` — the id or the key ([itemAddress]) — rather
 * than one still held for the task a seat was on a moment ago.
 */
export function answersAddress(address: string, id: string, key: string): boolean {
  return address !== "" && (address === id || address === key);
}

// ---------------------------------------------------------------------------
// The closed sets
// ---------------------------------------------------------------------------

/**
 * The tracker's SIX statuses, in the order a board draws them.
 *
 * `blocked` is deliberately not among them: a blocker is DATA carried beside
 * the status, because a task can be both in progress and blocked and a single
 * field cannot say so. `cancelled` is here and reads as "finished without
 * being delivered", which is the whole of what a close reason used to say.
 */
export const STATUSES: { value: WorkStatus; label: string; group: string }[] = [
  { value: "todo", label: "To do", group: "not_started" },
  { value: "in_progress", label: "In progress", group: "active" },
  { value: "in_review", label: "In review", group: "active" },
  { value: "done", label: "Done", group: "done" },
  { value: "cancelled", label: "Cancelled", group: "done" },
  { value: "closed", label: "Closed", group: "closed" },
];

/** Whether a task's work is over: delivered, cancelled or closed. */
export function isFinishedWork(row: { status?: string; status_group?: string }): boolean {
  const group = row.status_group ?? STATUSES.find((s) => s.value === row.status)?.group;
  return group === "done" || group === "closed";
}

/**
 * Whether a task READS as blocked. The engine's `blocked` is the raw edge fact
 * (some blocker is open) whatever the task's own status; as a state it only
 * means something on work that can still move, and on a finished task its red
 * mark was the loudest thing in a lane meant to read as done.
 */
export function readsBlocked(row: {
  blocked?: boolean;
  status?: string;
  status_group?: string;
}): boolean {
  return Boolean(row.blocked) && !isFinishedWork(row);
}

/**
 * A status's tone, decided by its GROUP rather than status by status.
 *
 * A status is a STATE, which is the one thing colour is spent on here, and the
 * states a reader scans for are the groups: somebody is on it (`active` —
 * in progress AND in review, blue: work is moving), it is finished (`done`,
 * green), or nothing is happening to it (`not_started`, `closed`, no hue).
 * `in_review` was amber, which is the hue reserved for NEEDS YOU across the
 * whole product — a seat parked on a question, a decision waiting — so every
 * task in review read as a task waiting on the reader. `cancelled` is in the
 * done group and finished without being delivered, so it keeps the quiet
 * pill rather than claiming a delivery.
 */
const GROUP_TONE: Record<string, Tone> = {
  not_started: "neutral",
  active: "info",
  done: "positive",
  closed: "neutral",
};

export const STATUS_TONE: Record<string, Tone> = Object.fromEntries(
  STATUSES.map((s) => [
    s.value,
    s.value === "cancelled" ? "neutral" : (GROUP_TONE[s.group] ?? "neutral"),
  ]),
);

/**
 * What a status is called, preferring the PROJECT's own label.
 *
 * A company may rename what it calls each of the six, and a screen that
 * rendered the slug would be showing a word the team does not use — while a
 * screen that rendered only the project's would have nothing to say on a board
 * that spans projects. So: the project's label, then the shipped one, then the
 * slug itself, which is what a status this build has never heard of renders as
 * rather than vanishing.
 */
export function statusLabel(status: string, defs?: WorkStatusDef[]): string {
  const declared = defs?.find((d) => d.status === status);
  if (declared?.label) return declared.label;
  return STATUSES.find((s) => s.value === status)?.label ?? humanize(status);
}

export const PRIORITIES = ["none", "low", "normal", "high", "urgent"] as const;

/**
 * The icon a task type is drawn with.
 *
 * AN ICON RATHER THAN A HUE, which is the product's own rule: a type is
 * identity, and identity is carried by a name, a mark and a position. Seven
 * slugs ship with the engine; a company's own type falls through to the
 * neutral box rather than to a generated anything.
 */
export const TYPE_ICON: Record<string, GlyphName> = {
  // NOT A STATUS'S MARK. `task` was drawn as `circle-check`, which reads as
  // the check a DELIVERED task is drawn with ([STATUS_SHAPE]) — so every task in To do opened
  // its row with a check, and a reader scanning for what is done found every
  // task instead. A target: ordinary work with an owner and an end.
  task: "target",
  bug: "bug",
  epic: "zap",
  story: "book-open",
  spike: "compass",
  chore: "wrench",
  milestone: "flag",
};

/**
 * The SHAPE each status is drawn in (`components/work.tsx` StatusMark) — the
 * approved artboards' marks: an empty ring for work nobody has started, a ring
 * filled a HALF while somebody is on it and THREE QUARTERS once it is in
 * review, a filled disc with a check once it was delivered.
 *
 * THE SHAPE CARRIES THE STATE, NOT ONLY THE TONE. In progress and in review
 * share the `active` group's blue, so a set that drew both as the same ring
 * told them apart by nothing a reader could see — and a reader who does not
 * see the hue at all could not tell to-do from in-progress either. Cancelled
 * finished without being delivered, so it wears a struck ring rather than a
 * check; closed is a quiet filled disc. A test holds every status to a shape
 * of its own.
 */
export type StatusShape = "ring" | "half" | "most" | "check" | "struck" | "disc";

export const STATUS_SHAPE: Record<WorkStatus, StatusShape> = {
  todo: "ring",
  in_progress: "half",
  in_review: "most",
  done: "check",
  cancelled: "struck",
  closed: "disc",
};

/** A status this build has never heard of is drawn as the plain ring. */
export function statusShape(status: string): StatusShape {
  return STATUS_SHAPE[status as WorkStatus] ?? "ring";
}

/**
 * The type a task is filed under when nobody named one — the engine's
 * `worklet.DefaultTaskType`, a builtin every company has.
 *
 * A CARD DRAWS NO MARK FOR IT. A board is mostly tasks, and a mark on every
 * card says nothing a reader can use; drawn only for the exceptions, the bug
 * and the milestone are what a reader's eye finds across a lane — which is how
 * the approved board draws a card.
 */
export const DEFAULT_TYPE = "task";

export function typeIcon(slug: string | undefined): GlyphName {
  return TYPE_ICON[slug ?? ""] ?? "package";
}

/** What a type is called, preferring the company's own declaration. */
export function typeName(slug: string | undefined, types?: WorkTypeDef[]): string {
  if (!slug) return "";
  return types?.find((t) => t.slug === slug)?.name ?? humanize(slug);
}

/**
 * [CHANGES] by kind — keyed on `string`, because what a history row carries
 * is whatever a peer wrote, a kind this build has never heard of included.
 */
const BY_KIND = new Map<string, (typeof CHANGES)[number]>(
  CHANGES.map((change) => [change.kind, change]),
);

/**
 * The mark a change of this kind is drawn as.
 *
 * TYPED HERE, which is where a mark the glyph set does not draw fails to
 * compile: the contract declares its marks as literals and cannot import the
 * glyph type to check them itself.
 *
 * `difference` — "something changed", claimed by no kind in [CHANGES] — for a
 * kind a NEWER PEER wrote. The event envelope evolves additive-only, so a
 * rolling upgrade puts kinds this build has never heard of on the wire, and a
 * row that drew nothing for one would read as a rendering fault.
 */
export function changeMark(kind: string): GlyphName {
  return BY_KIND.get(kind)?.mark ?? "diff";
}

/** What a change of this kind is called, after the actor's name. */
export function changePhrase(kind: string): string {
  // The raw kind for one from a newer peer — lower-cased and unpunctuated rather
  // than `humanize`d, because this lands mid-sentence after a name.
  return BY_KIND.get(kind)?.phrase ?? kind.replaceAll("_", " ");
}

/** A change's kind as a label of its own: a filter's option, a row with nothing else to say. */
export function changeLabel(kind: string): string {
  const phrase = changePhrase(kind);
  return phrase.charAt(0).toUpperCase() + phrase.slice(1);
}

/**
 * An estimate as a person reads it.
 *
 * A MARKED ABSENCE FOR AN ABSENT ONE, never "0m": zero is a measurement and an
 * unestimated task is one nobody has sized, and those are different facts.
 */
export function fmtMinutes(minutes: number | undefined): string {
  if (!minutes) return EMPTY_VALUE;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  if (hours === 0) return `${rest}m`;
  if (rest === 0) return `${hours}h`;
  return `${hours}h ${rest}m`;
}

// ---------------------------------------------------------------------------
// Grouping
// ---------------------------------------------------------------------------

export interface LabelContext {
  statuses?: WorkStatusDef[];
  types?: WorkTypeDef[];
  tags?: WorkProjectTag[];
  seatName?: (handle: string) => string;
  /** The company's own fields, so a chip over one can say what it is called. */
  fields?: WorkFieldDef[];
  /**
   * What a UNIT key is called, where the caller can say.
   *
   * The one axis a client cannot name for itself: a row holds the unit's KEY,
   * which is its `id` on a company that set one, and the anonymous org
   * projection carries no ids — so the engine's own column `label` is the only
   * name for it, and a caller holding the answer passes it down here. Absent,
   * the key stands, which is what the address holds and what a filter takes.
   */
  unitName?: (key: string) => string;
  /**
   * WHO IS READING, as the seat handle a wake would have been delivered to.
   *
   * A change record is written ONCE and read by everybody, so a sentence the
   * engine addressed to the seat it woke — "…of your priorities" — is second
   * person to whoever happens to open the log. Only a surface knows who that
   * is, which is the same division `deltaValue` states for the reader's zone:
   * the state log's N nodes write one identical row, and anything that depends
   * on who is looking at it belongs here. Empty is the honest default and means
   * "nobody in particular", which renders the owner's name rather than "you".
   */
  viewer?: string;
  /**
   * What a task id is CALLED, for the fields whose value is another task.
   *
   * A relation delta carries the other task's id rather than its key, and for
   * the same reason `deltaValue` renders an instant rather than a day: the
   * record is the state log's, written identically by N nodes, and a key
   * belongs to the other task's own row — so a node that had not applied that
   * task would store a different string, for ever, in a table nothing repairs.
   * The answer resolves what it can (`WorkActivityAnswer.keys`) and this is how
   * it reaches the sentence.
   */
  taskKey?: (id: string) => string;
  /**
   * The company's zone (`org.timezone`, empty for UTC), which a DAY field's
   * value is read in: a due or start date travels as the company's midnight,
   * and the day is the company's ([companyDayOf]).
   */
  zone?: string;
}

/**
 * A change feed's label context: the screen's chrome, with what its answers
 * name (the tasks a delta points at by id, each page's map in turn, a later
 * one winning) and the company zone a day field is read in.
 *
 * ONE BUILDER for every feed that renders a change: a task's Activity, the
 * History lens and a project's Latest changes each built their own, and the
 * project's dropped the answer's `keys`, so one link read "linked it to
 * ENG-2" on the task and "Linked: added e811dd8f-…" on its project.
 */
export function changeLabels<C extends LabelContext>(
  chrome: C,
  keys: Iterable<Record<string, string> | undefined>,
  zone: string,
): C & LabelContext {
  const named: Record<string, string> = {};
  for (const map of keys) Object.assign(named, map ?? {});
  return { ...chrome, taskKey: (id: string) => named[id] ?? "", zone };
}

/**
 * Who made a change, by the name the rest of the product uses: the seat's name
 * where the author is a seat (an agent, or a person the identity directory
 * binds to one, whom the engine records AS that seat, `iam.ActorFor`), the
 * login of anybody else, and the engine where nobody did. Every feed names its
 * actors through this, so a project's Latest changes no longer printed a
 * handle under rows that named the same person elsewhere.
 */
export function changeActor(record: WorkActivityRecord, chrome: LabelContext): string {
  // THE ENGINE WRITES AS ITS NODE, a name that means nothing beside a person's.
  if (!record.actor || record.actor_kind === "system") return "the engine";
  return chrome.seatName?.(record.actor) ?? record.actor;
}

/**
 * What a board column is headed, per axis.
 *
 * THE EMPTY KEY IS A REAL COLUMN on every axis — "nobody is assigned" is a
 * question a board answers rather than a row it hides — and it is the one the
 * server cannot label, because the label depends on what the axis MEANS: an
 * empty assignee is "Unassigned" and an empty tag is "Untagged", and rendering
 * either as a blank heading leaves a column of work nobody can name.
 */
export function groupLabel(axis: string, group: WorkGroup, ctx: LabelContext = {}): string {
  // THE SERVER'S OWN WORD WINS, where it gave one — it is the only party that
  // can label a key this build has never heard of.
  if (group.label) return group.label;
  return axisLabel(axis, group.key, ctx);
}

/**
 * ONE VALUE OF ONE AXIS, in the company's own words.
 *
 * Split out of [groupLabel] because two surfaces now ask it and only one of
 * them holds a `WorkGroup`: a column head has the group the answer returned,
 * and a filter chip has nothing but the key out of the URL. Spelled a second
 * time for the chip, a board narrowed to one column would have been headed
 * "Ada Okonkwo" and chipped `ada-okonkwo` on the same screen.
 */
export function axisLabel(axis: string, key: string, ctx: LabelContext = {}): string {
  switch (axis) {
    case "status":
      return key ? statusLabel(key, ctx.statuses) : "No status";
    case "status_group":
      return key ? humanize(key) : "No group";
    case "assignee":
      return key ? (ctx.seatName?.(key) ?? key) : "Unassigned";
    case "priority":
      return key ? humanize(key) : "No priority";
    case "type":
      return key ? typeName(key, ctx.types) : "No type";
    case "tag":
      return key ? (ctx.tags?.find((t) => t.slug === key)?.label ?? key) : "Untagged";
    case "parent":
      return key || "No parent";
    case "project":
      return key || "No project";
    case "unit":
    case "routing_unit":
      // THE NAME WHERE THE CALLER HAS ONE, and the key where it does not.
      //
      // A unit key is its `id` on a company that set one — a word chosen so
      // that a rename moves nothing, and therefore a word nobody reads. Only
      // the ENGINE can turn one into a team's name: a unit's `id:` is guarded,
      // so the anonymous org projection this client reads carries names alone
      // and a key out of a URL resolves against nothing here. What the engine
      // does give is a column's own `label`, which [groupLabel] takes before
      // this is reached and which a caller holding the answer can pass down —
      // so a chip and the heading it was cut from say one word.
      return key ? ctx.unitName?.(key) || key : "No unit";
    case "due:bucket":
      // THE ENGINE NAMES THESE and a column head takes that name — the answer
      // carries a `label` per band, so [groupLabel] returns before it reaches
      // here. What reaches here is a CHIP, which holds the key out of the URL
      // and no answer, and the words are the engine's own list: copied here
      // they would be a second declaration nothing holds against `dueBands`,
      // which is the drift `clientsource` exists to catch. Humanised, the key
      // IS the word — `this_week` reads "This week" — so the chip and the
      // heading it came from say the same thing without a second table.
      return key ? humanize(key) : "No due date";
    default:
      return key || EMPTY_VALUE;
  }
}

/**
 * The groups a LIST draws: only the bands that hold something.
 *
 * A BOARD DRAWS EVERY LANE the scope admits — the engine mints the empty ones
 * on a closed axis, so a board is the shape of the process rather than of this
 * week's rows — and a list does not: a band is a heading between runs of
 * rows, and a heading over nothing is a rule across the page separating
 * nothing from nothing. Two drawings of one answer, which is what a shape is;
 * the fetch is the same, as the rule that a shape never fetches differently
 * requires.
 */
export function bandsOf(groups: WorkGroup[]): WorkGroup[] {
  return groups.filter((group) => group.count > 0 || (group.subgroups?.length ?? 0) > 0);
}

/**
 * What an ARRANGEMENT control writes when the reader chooses none of it.
 *
 * THE EMPTY STRING MEANS "INHERIT", not "off", and the two are different
 * answers wherever a saved view supplies a default. `buildItemsParams` resolves
 * an arrangement as "the reader's, or the view's" — so a control writing `""`
 * dropped the key and handed the question straight back to the view: a view
 * grouping by assignee could not be ungrouped at all, because every attempt
 * cleared the override and re-applied the view's own. The scope segment's
 * third value has a name for exactly this reason; so does this.
 *
 * It never reaches the wire. `none` is not an axis or a sort key the engine
 * has, and [buildItemsParams] resolves it to the absence of the key rather
 * than sending it.
 */
export const EXPLICIT_NONE = "none";

/**
 * What an arrangement is actually set to: the reader's choice, the view's, or
 * nothing.
 *
 * ONE RESOLVER for the grouping, the second grouping and the order, because
 * all three are the same three-way question and a spelling per key is how one
 * of them came to answer it differently. The PICKERS read this too, so the
 * control shows what the query was sent with rather than what the URL happens
 * to hold — which is the other half of the same defect: a saved view's
 * grouping was in force while its picker sat on "No grouping".
 */
export function effectiveArrangement(asked: string, inherited: unknown): string {
  if (asked === EXPLICIT_NONE) return "";
  if (asked) return asked;
  return typeof inherited === "string" ? inherited : "";
}

/**
 * The axes the Display menu's Group by offers, for one shape at one scope.
 *
 * A BOARD IS ALWAYS GROUPED — it is what a board is — and its default axis is
 * status, so on a board there is no "No grouping" row and "Status" is the
 * axis's own entry. The menu used to list both: a `""` row LABELLED "Status"
 * ahead of the `status` axis, two rows reading the same word with different
 * URL effects, one of which marked the control active and one of which did
 * not. Every other shape can be ungrouped, so it leads with that.
 */
export function groupAxisOptions(
  shape: Shape,
  workspace: boolean,
): { value: string; label: string }[] {
  const axes = GROUP_AXES.filter((a) => !a.workspace || workspace).map(({ value, label }) => ({
    value,
    label,
  }));
  return shape === "board" ? axes : [{ value: "", label: "No grouping" }, ...axes];
}

/**
 * The second axis's options: never the first, which the engine refuses because
 * every row would be alone in its own band.
 */
export function secondAxisOptions(
  first: string,
  workspace: boolean,
): { value: string; label: string }[] {
  return [
    { value: "", label: "No subgroups" },
    ...groupAxisOptions("board", workspace).filter((a) => a.value !== first),
  ];
}

/** What an axis is CALLED, or "" for one this build does not offer. */
export function axisName(axis: string): string {
  return GROUP_AXES.find((a) => a.value === axis)?.label ?? "";
}

/** The orderings a list may ask for. */
/** The engine's manual order, the one a drag changes and a project's default. */
export const MANUAL_ORDER = "rank";

/** The most recently touched first: the company-wide list's default. */
export const RECENT_ORDER = "-updated";

/**
 * The most recently removed first: the trash's default. The engine orders a
 * removed listing by `removed_at DESC` when nothing names an order
 * (`internal/worklet/viewsread.go`), and the trash view names none.
 */
export const TRASH_ORDER = "-removed";

/** The start date: a timeline's own axis, and its default. */
export const TIMELINE_ORDER = "start";

/**
 * The order the engine applies when nothing names one: the timeline's axis,
 * the trash's removal order, the company's most recently touched, a
 * project's manual order. ONE ANSWER for the grid's heads, the picker's
 * default and the query, so the three never disagree about what the rows are
 * in: read from two places, the trash drew "Updated, descending" over rows
 * in removal order.
 */
export function defaultOrderOf(shape: Shape, workspace: boolean, trash: boolean): string {
  if (shape === "timeline") return TIMELINE_ORDER;
  if (trash) return TRASH_ORDER;
  return workspace ? RECENT_ORDER : MANUAL_ORDER;
}

export const SORTS: { value: string; label: string }[] = [
  { value: MANUAL_ORDER, label: "Manual order" },
  { value: RECENT_ORDER, label: "Recently updated" },
  { value: "due", label: "Due soonest" },
  { value: "-priority", label: "Most important" },
  { value: "-created", label: "Newest" },
  { value: "title", label: "Title" },
  // TOKENS, NEVER MONEY: the engine keeps each task's spend as the tokens its
  // turns were charged (`internal/worklet`'s `spend_tokens`), and that is the
  // one measure of cost this dashboard draws.
  { value: "-spend_tokens", label: "Most tokens" },
];

/**
 * Whether the rows are in the MANUAL order — the one order a drag can change.
 *
 * `rank` said out loud, or nothing said inside a project, whose default IS the
 * manual order; across the company the default is the most recently touched,
 * so an unsorted company list is not a manual one and a drag there would
 * place a card in an order nobody is looking at.
 */
export function manualOrder(sort: string, project: string): boolean {
  return sort === MANUAL_ORDER || (sort === "" && project !== "");
}

// ---------------------------------------------------------------------------
// Rendering a change
// ---------------------------------------------------------------------------

/**
 * One commit in a sentence, for the activity feed.
 *
 * FROM THE DELTAS where there are any, because "todo → in_progress" is what
 * every reader of a change wants and the kind alone does not say it. The
 * excerpt is the fallback, and the kind is the last resort — a row with
 * neither is still a real commit, and rendering it blank would make it look
 * like a rendering bug.
 */
export function describeChange(record: WorkActivityRecord, ctx: LabelContext): string {
  if (isChartReapply(record)) return "Org chart re-applied";
  // A SAVED VIEW IS NAMED, not dumped: its record moves the container, the
  // rank and a params blob — "Params: – → blocked=true, Rank: – → a1" — which
  // is the engine's storage of a view rather than anything a person did to
  // one. What they did was save it, or change it, under a name.
  if (record.kind === "view_saved") {
    const name = (record.fields?.name as { from?: unknown; to?: unknown } | undefined) ?? {};
    const was = scalar(name.from);
    const now = scalar(name.to) || was;
    if (!was && now) return `Saved the view “${now}”`;
    if (now)
      return was && was !== now
        ? `Renamed the view “${was}” to “${now}”`
        : `Changed the view “${now}”`;
    return "Changed a saved view";
  }
  // A FILE'S RECORD IS ITS STORED FACTS (hash, type, size), and what happened is
  // that a path was written or removed.
  if (record.kind === "file_written" || record.kind === "file_removed") {
    const path = fileDeltaPath(record.fields);
    if (path) return `${record.kind === "file_written" ? "Wrote" : "Removed"} ${path}`;
  }
  // A CREATE IS ONE THING THAT HAPPENED, not eleven fields moving from nothing.
  if (record.kind === "created" && Object.keys(record.fields ?? {}).length > 0) {
    return filedSentence(record.fields, ctx);
  }
  // A WATCH OR AN UNWATCH IS SAID AS ONE ([ownWatch]), whatever else moved.
  const watch = ownWatch(record.fields, record.actor);
  if (watch.own) {
    const own = watch.own.charAt(0).toUpperCase() + watch.own.slice(1);
    const more = deltaSentence(watch.rest, ctx);
    return more ? `${own}, ${more}` : own;
  }
  const moved = deltaSentence(record.fields, ctx);
  if (moved) return moved;
  // THE PROSE THE BODY RENDERS TO, not its source. The excerpt is a cut of a
  // comment or a description, both markdown by contract, so an unflattened one
  // printed `## Understanding the work` with the hashes in it.
  //
  // RE-ADDRESSED, because a cross-item log is read by everybody and an excerpt
  // was written for one recipient. See [readdress].
  if (record.excerpt) {
    const said = plainText(record.excerpt);
    return readdress(
      ENGINE_SENTENCES.has(record.kind) ? nameAuthor(said, authorOf(record), ctx.seatName) : said,
      record,
      ctx,
    );
  }
  return changeLabel(record.kind);
}

/**
 * Every field a change moved, for the row's title, where [describeChange] says
 * less than that: a create's sentence is its short form. Otherwise that sentence.
 */
export function changeWhole(record: WorkActivityRecord, ctx: LabelContext): string {
  const said = describeChange(record, ctx);
  const short = record.kind === "created" || record.kind.startsWith("file_");
  return short ? deltaSentence(record.fields, ctx) || said : said;
}

/** The path a file record is about, from whichever side of its delta holds one. */
function fileDeltaPath(fields: Record<string, unknown> | undefined): string {
  const delta = fields?.path as { from?: unknown; to?: unknown } | undefined;
  return scalar(delta?.to) || scalar(delta?.from);
}

/**
 * What a create filed, in the words a reader would say it: where it went, who
 * holds it and when it is due. The rest of its fields are a record's defaults,
 * read on the task's page and on the row's title ([changeWhole]).
 */
function filedSentence(fields: Record<string, unknown> | undefined, ctx: LabelContext): string {
  const to = (field: string) => scalar((fields?.[field] as { to?: unknown } | undefined)?.to ?? "");
  const type = to("type") && to("type") !== DEFAULT_TYPE ? typeName(to("type"), ctx.types) : "";
  const project = to("project");
  const said = [
    `Filed ${type ? `as ${type} ` : ""}${project ? `in ${project}` : ""}`.trim(),
    to("assignee") && `assigned to ${deltaValue("assignee", to("assignee"), ctx)}`,
    to("due") && `due ${deltaValue("due", to("due"), ctx)}`,
  ];
  return said.filter(Boolean).join(", ");
}

/**
 * What an asker did after its question was answered (`followed_up`), in the
 * activity feed's words: the deltas where it moved something, its own text
 * where it wrote a comment, the kind otherwise. Never a person's sentence the
 * engine composed, which [describeChange] renames, since a follow-up is the
 * asker's own record on its own task.
 */
export function describeFollowUp(
  change: { kind: string; excerpt?: string; fields?: Record<string, unknown> },
  ctx: LabelContext,
): string {
  const moved = deltaSentence(change.fields, ctx);
  if (moved) return moved;
  if (change.excerpt) return plainText(change.excerpt);
  return change.kind.replaceAll("_", " ");
}

/**
 * The change kinds whose excerpt is a sentence the ENGINE composed naming a
 * PERSON by handle, rather than somebody's own prose: a reorder of somebody's
 * list (`worklet.prioritisedWake`, "<person> put ENG-1 at position 1 of your
 * priorities"). Every other excerpt is a comment or a description, whose
 * words are whoever wrote them — and a purge's line names the credential's
 * login (`worklet.purgeExcerpt`), which no screen renames.
 */
export const ENGINE_SENTENCES: ReadonlySet<string> = new Set(["prioritised"]);

/**
 * Who made a change, as the handle the engine's own sentence names them by:
 * the author where the author is a seat — an agent, or a person the identity
 * directory binds to one, whom the engine records AS that seat
 * (`iam.ActorFor`) — and nobody for an `operator`, whose name is a login no
 * chart holds.
 */
export function authorOf(change: { actor?: string; actor_kind?: string }): string {
  return change.actor_kind === "operator" ? "" : (change.actor ?? "");
}

/**
 * An engine-written sentence with its author named as the company names them.
 *
 * THE ENGINE WRITES HANDLES, because a SEAT reads the sentence — a woken agent
 * is told "maya-ops put LEAD-3 at position 1 of your priorities" and a handle
 * is what it can ask. A screen names every person by name, so the Inbox row
 * whose head read "Maya Ops on LEAD-3" read "maya-ops put LEAD-3…" under it:
 * one person, two ways, in one row.
 *
 * ONLY THE AUTHOR, matched as a WHOLE handle (a hyphen is part of one, so
 * `maya-ops` never matches inside `maya-ops-2`), and only where a caller has
 * decided the sentence is the engine's ([ENGINE_SENTENCES]): a handle in a
 * comment is what somebody typed. A handle the company has no name for stays.
 */
export function nameAuthor(
  text: string,
  author: string,
  seatName?: (handle: string) => string,
): string {
  const name = author && seatName ? seatName(author) : "";
  if (!name || name === author) return text;
  const handle = author.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return text.replace(new RegExp(`(?<![\\w-])${handle}(?![\\w-])`, "g"), name);
}

/**
 * The delta fields that are the engine's own bookkeeping rather than anything
 * a person changed, and are never printed.
 *
 * `chart_epoch` is the config activation a project's chart fields were last
 * re-declared at. The tracker records it because it is the only thing such a
 * re-declaration moves (`internal/worklet/deltas.go`), so the row is not empty
 * — but "Chart epoch: 1790538626 → 1790538628" is an internal counter, not a
 * fact about the work. A record whose ONLY delta it is reads as the org chart
 * being re-applied ([isChartReapply]), and runs of them fold into one line
 * ([foldChartReapplies]).
 */
const BOOKKEEPING = new Set(["chart_epoch"]);

/**
 * WHAT THE ENGINE KEEPS ABOUT A FIELD AND NO READER MOVED. A due date's all-day
 * flag is said by the due date; a catalogue's version by what changed in it; a
 * person's read marks and log position are where their inbox got to.
 */
const NEVER_SAID = new Set([
  "due_all_day",
  "start_all_day",
  "tags_version",
  "rank",
  "read",
  "unread",
  "snoozed",
  "primary_reasons",
  "seen_through",
  "seen_through_stream",
]);

/** Whether a record is a project's chart being re-applied and nothing else. */
export function isChartReapply(record: WorkActivityRecord): boolean {
  const fields = Object.keys(record.fields ?? {});
  return (
    record.subject_kind === "project" &&
    fields.length > 0 &&
    fields.every((field) => BOOKKEEPING.has(field))
  );
}

/** One line of a change log: a record, or a run of chart re-applications. */
export type ChangeLine =
  | { kind: "record"; record: WorkActivityRecord }
  | {
      kind: "reapply";
      /** The newest record's id, so the line has a stable key. */
      id: string;
      /** The newest record's instant: a log is read newest first. */
      at: string;
      /** The projects the run touched, in the order the log met them. */
      projects: string[];
      records: WorkActivityRecord[];
    };

/**
 * The log's records as lines, CONSECUTIVE chart re-applications folded into
 * one.
 *
 * A config activation re-declares every project the chart names, and each is a
 * record — so one apply over a company of twelve projects was twelve rows of
 * nothing a person did, pushing the work they came for off the page. ONLY
 * CONSECUTIVE records fold: a run broken by a real change is two runs, because
 * a log whose lines moved past each other would not be the log.
 */
export function foldChartReapplies(records: readonly WorkActivityRecord[]): ChangeLine[] {
  const out: ChangeLine[] = [];
  for (const record of records) {
    const last = out[out.length - 1];
    if (!isChartReapply(record)) {
      out.push({ kind: "record", record });
      continue;
    }
    const project = record.project || record.subject_key || record.subject_id;
    if (last?.kind === "reapply") {
      last.records.push(record);
      if (!last.projects.includes(project)) last.projects.push(project);
      continue;
    }
    out.push({
      kind: "reapply",
      id: record.id,
      at: record.at,
      projects: [project],
      records: [record],
    });
  }
  return out;
}

/** What a folded run says: "Org chart re-applied to ENG", or "to 3 projects". */
export function reapplySentence(projects: readonly string[]): string {
  return projects.length === 1
    ? `Org chart re-applied to ${projects[0]}`
    : `Org chart re-applied to ${plural(projects.length, "project")}`;
}

/**
 * A sentence the engine addressed to ONE seat, re-addressed to whoever is
 * reading it.
 *
 * `worklet.Writer.prioritisedWake` writes "<actor> put ENG-1 at position 1 of
 * your priorities" — a notification CARD's text, correct for the seat the wake
 * was delivered to and second person to everybody else. The company-wide log
 * draws the same record for a founder, a lead and every other agent, so there
 * it says "your" to a reader whose queue it is not.
 *
 * ONLY A SURFACE CAN FIX THIS, which is the division `deltaValue` states for
 * the reader's zone one function below: the record is the state log's, written
 * identically by N nodes, so it cannot carry a rendering that depends on who
 * opens it. What the record DOES carry is whose record it is (a person
 * subject's id is the handle itself, `worklet.PersonSubject`), so the owner is
 * always nameable, and second person survives exactly when the reader is that
 * owner.
 *
 * SCOPED TO A PERSON SUBJECT, because that is the only kind whose records are
 * addressed to somebody: a task's excerpt is a comment body or a description
 * and its "you" belongs to whoever wrote it.
 */
function readdress(text: string, record: WorkActivityRecord, ctx: LabelContext): string {
  if (record.subject_kind !== "person" || !text) return text;
  const owner = record.subject_id;
  // THE RECORD'S OWNER IS THE ONLY IDENTITY THAT CAN MATCH HERE. A person
  // subject's id is the name their own record is kept under
  // (`worklet.PersonSubject`, `iam.RecordOwner`): their seat when the
  // directory binds them to one, their login when it does not, which is what
  // `/viewer` answers as `owner` (`lib/viewer.ts`) and what a surface passes
  // as [LabelContext.viewer]. Compared against the seat handle alone, an
  // unbound reader's own queue read as somebody else's.
  if (!owner || owner === ctx.viewer) return text;
  const name = ctx.seatName?.(owner) ?? owner;
  // THE POSSESSIVE FIRST, so "your priorities" does not become "<name> s
  // priorities" by way of the bare pronoun. Case-insensitive because the
  // engine's sentences are prose and a rule that only matched one casing would
  // be one that silently stopped matching.
  return text.replace(/\byour\b/gi, possessive(name)).replace(/\byou\b/gi, name);
}

/**
 * One entry of a task's own history, in a sentence.
 *
 * A DIFFERENT SHAPE FROM THE FEED'S, and that is not duplication: a history
 * entry's `fields` arrives typed `Record<string, unknown>`, so this renderer
 * proves the shape rather than assuming it — one that assumed wrong printed
 * `[object Object]`.
 *
 * THE BARE-VALUE ARM IS DEFENSIVE, NOT A SHAPE THE ENGINE WRITES, and the
 * comment that stood here said otherwise: it claimed the applier writes "the
 * notification's own fields" as plain scalars for a comment, a mention or an
 * ask. It does not, and never did. `fields_json` is `jsonOf` of a
 * `map[string]Delta` on both of its two paths (`internal/worklet/apply_history.go`),
 * and `Delta`'s `From`/`To` carry no `omitempty` — so every value this engine
 * has ever written to that column has BOTH keys and takes the pair arm. The
 * arm below is what stops a payload this build cannot type-check from
 * rendering as `[object Object]`, which is a different and smaller claim.
 *
 * THE EXCERPT IS DELIBERATELY NOT A RUNG. It used to be the one below the
 * deltas, and for the whole comment family the excerpt IS the comment body:
 * `worklet.Wake.excerpt` copies it verbatim, cut to six hundred bytes. So the
 * History tab printed the Thread tab back, one clipped line per comment, and the
 * row never said what the change WAS. What the item's history is for is what
 * MOVED; what was said is one click away on the tab beside it, whole and
 * threaded. The excerpt is still rendered where it is not a copy of something
 * already on the screen — the trash band reads `record.excerpt` for a purge line
 * no row survives to carry, and the Woke tab's routing pane shows what each
 * recipient was actually told.
 *
 * So the ladder is two rungs: what moved, else what happened. The KIND's own
 * mark is drawn beside it, which is what makes the two distinguishable at a
 * glance rather than only on a careful read.
 */
export function describeHistory(entry: WorkChange, ctx: LabelContext): string {
  return deltaSentence(entry.fields, ctx) || changePhrase(entry.kind);
}

/**
 * EVERY FIELD A RECORD SAYS IT MOVED, as one sentence — and "" where it moved
 * none.
 *
 * ONE FUNCTION FOR BOTH SURFACES, because the feed and an item's own history
 * are the same claim about the same column: a delta worded two ways on two
 * screens is the drift this module exists to end, and it had already started —
 * the feed read `fields` as a from/to map and the history read it as either
 * shape, so the two disagreed about what a comment's `mentions` said. They
 * differ on ONE rung and only one, the excerpt, which each states for itself.
 *
 * GENERIC OVER THE KIND, deliberately, and there is no per-kind sentence
 * anywhere below. `fields_json` is written by two producers — the applier's own
 * document comparison, and the notification's fields where no comparison was
 * possible — and neither tags its entries with what they are about, so a
 * renderer that switched on the kind would be guessing at the shape rather than
 * reading it. Which kinds carry fields at all is the ENGINE's answer and it
 * grows: a `relations`, `project_updated`, `view_saved` or `person_updated`
 * record that starts carrying deltas is rendered by this function on the day it
 * does, with nothing here to change.
 *
 * ONE SHAPE ARRIVES, AND THE SECOND ARM IS DEFENSIVE — which is the opposite
 * of what this comment used to claim, and the claim cost somebody a bug report.
 * It said the engine writes "the notification's own fields where it cannot
 * compare two documents (a comment, a mention, an ask)", and therefore that a
 * reader decoding only from/to pairs would silently drop those records.
 * `internal/worklet/apply_history.go` refutes it in its own words (a comment's
 * wake builds its deltas with `TaskDeltas` like every other, so the fallback
 * branch there "can carry no key the one above could not"), and both of that
 * column's producers are `map[string]Delta`, so every value on the wire is a
 * pair and a comment stores `{}`. Measured over a company exercising comments
 * with mentions and asks, status moves, re-parents and project writes: seven
 * history rows, none of them anything but pairs.
 *
 * The `else` is kept anyway, because it costs one branch and it is the
 * difference between a value nobody planned for rendering as itself and
 * rendering as `[object Object]`. What it is NOT is a second shape the engine
 * produces, and nothing should be built on the belief that it is.
 */
function deltaSentence(fields: Record<string, unknown> | undefined, ctx: LabelContext): string {
  const said: string[] = [];
  for (const [field, raw] of Object.entries(fields ?? {})) {
    // ENGINE BOOKKEEPING IS NOT A CHANGE A PERSON MADE. See [BOOKKEEPING].
    if (BOOKKEEPING.has(field) || NEVER_SAID.has(field)) continue;
    // A BODY'S STORED FORM IS ITS SIZE ("973 bytes"), which says nothing about
    // it: what happened is that somebody wrote or changed the words.
    if (field === "body") {
      const delta = raw as { from?: unknown; to?: unknown } | null;
      said.push(bodyClause(scalar(delta?.from), scalar(delta?.to)));
      continue;
    }
    // A SET'S MOVES FIRST: its delta carries empty `from`/`to` beside them,
    // so the pair arm below would print "— → —" for it.
    const moved = setMoves(raw);
    if (moved) {
      said.push(setClause(field, moved, ctx));
      continue;
    }
    const delta = raw as { from?: unknown; to?: unknown } | null;
    if (delta && typeof delta === "object" && ("from" in delta || "to" in delta)) {
      // A CHECKLIST'S STORED FORM IS BOTH WHOLE SIDES: its clause says what moved.
      const moves =
        field === "checklists" ? checklistClauses(scalar(delta.from), scalar(delta.to)) : null;
      if (moves?.length) {
        said.push(moves.map((m) => m.charAt(0).toUpperCase() + m.slice(1)).join(", "));
        continue;
      }
      said.push(deltaClause(field, scalar(delta.from), scalar(delta.to), ctx));
      continue;
    }
    const value = deltaValue(field, scalar(raw), ctx);
    said.push(value ? `${humanize(field)}: ${value}` : humanize(field));
  }
  return said.join(", ");
}

/** What happened to a description, from its two stored sizes. */
function bodyClause(from: string, to: string): string {
  if (!from) return "Wrote the description";
  if (!to || to === "0 bytes") return "Removed the description";
  return "Edited the description";
}

/**
 * What a SET gained and lost, when `raw` is a set's delta (`worklet.Delta`'s
 * `added` and `removed`, each sorted and each member whole), and null for any
 * other shape.
 *
 * A SET RECORDS ITS MOVES, NOT BOTH SIDES. The engine used to carry both
 * whole sides joined and cut to six hundred bytes, and this module diffed them
 * to find what joined — which, on a set too large for the cut, found the two
 * "+N more" counts instead of the member a commit added.
 */
function setMoves(raw: unknown): { added: string[]; removed: string[] } | null {
  if (!raw || typeof raw !== "object") return null;
  const delta = raw as { added?: unknown; removed?: unknown };
  const members = (side: unknown) => (Array.isArray(side) ? side.map(scalar).filter(Boolean) : []);
  const added = members(delta.added);
  const removed = members(delta.removed);
  return added.length > 0 || removed.length > 0 ? { added, removed } : null;
}

/**
 * The record's maker's own Watch or Unwatch, read out of the two sets the
 * gesture moves, and the fields left to say as they are.
 *
 * ONE GESTURE, TWO SETS. Watch puts whoever pressed it in `watchers` and takes
 * them out of `muted`, and Unwatch does the reverse (`internal/worklet`'s
 * watch write), in one record. Worded set by set, a person's own press read
 * "added Jane Founder to the muted and removed Jane Founder from the
 * watchers". So the maker's move is said as the gesture it was, and anybody
 * else's (an assignment that made somebody a watcher) keeps its set words.
 * A record that moves its maker both ways says nothing of its own, rather
 * than guess which.
 */
function ownWatch(
  fields: Record<string, unknown> | undefined,
  actor: string | undefined,
): { own: "started watching" | "stopped watching" | null; rest: Record<string, unknown> } {
  const all = fields ?? {};
  if (!actor) return { own: null, rest: all };
  const watchers = setMoves(all.watchers);
  const muted = setMoves(all.muted);
  const started = !!(watchers?.added.includes(actor) || muted?.removed.includes(actor));
  const stopped = !!(watchers?.removed.includes(actor) || muted?.added.includes(actor));
  if (started === stopped) return { own: null, rest: all };
  const rest: Record<string, unknown> = { ...all };
  for (const field of ["watchers", "muted"] as const) {
    const moved = setMoves(all[field]);
    if (!moved) continue;
    const added = moved.added.filter((h) => h !== actor);
    const removed = moved.removed.filter((h) => h !== actor);
    if (added.length === 0 && removed.length === 0) delete rest[field];
    else rest[field] = { ...(all[field] as object), added, removed };
  }
  return { own: started ? "started watching" : "stopped watching", rest };
}

/** One set's moves as a label: "Watchers: added Ana, Bo; removed Cy". */
function setClause(
  field: string,
  moved: { added: string[]; removed: string[] },
  ctx: LabelContext,
): string {
  const named = (members: string[]) => members.map((m) => deltaValue(field, m, ctx)).join(", ");
  const parts: string[] = [];
  // THE MUTED SET IS NOBODY'S WORD: it is who stopped watching a task.
  if (field === "muted") {
    if (moved.added.length > 0) parts.push(`Muted for ${named(moved.added)}`);
    if (moved.removed.length > 0) parts.push(`Unmuted for ${named(moved.removed)}`);
    return parts.join("; ");
  }
  if (moved.added.length > 0) parts.push(`added ${named(moved.added)}`);
  if (moved.removed.length > 0) parts.push(`removed ${named(moved.removed)}`);
  return `${humanize(field)}: ${parts.join("; ")}`;
}

/**
 * ONE FIELD'S VALUE, in the word the rest of the product uses for it.
 *
 * A DELTA IS STORED AS THE LOG'S OWN TEXT. `worklet.TaskDeltas` writes
 * `in_review`, a bare handle and a whole RFC3339 instant; the item's header chip
 * reads "In review", its assignee chip reads the seat's name and its Due row
 * reads "Sep 19, 2026". The history was the ONE surface in this product printing
 * the stored form — six inches under the properties rail printing the other —
 * and a reader comparing the two lines could not tell they were about the same
 * value.
 *
 * WHY THE ENGINE CANNOT DO THIS. The delta is the state log's: N nodes write it
 * identically, so it may not carry a rendering that depends on the company's
 * live vocabulary or on this reader's zone. `internal/worklet/wake.go` says
 * exactly that from the other end — "rendering a day from it belongs to a
 * surface, which knows the zone". This is that surface.
 *
 * AN UNKNOWN FIELD RENDERS ITS VALUE UNTOUCHED, and `humanize` is deliberately
 * not the default: a title and a comment are prose, so "update config.yaml"
 * would come back "Update config yaml".
 */
function deltaValue(field: string, value: string, ctx: LabelContext): string {
  if (!value) return "";
  // THE ENGINE JOINS A LIST WITH ", " BEFORE IT STORES IT (wake.go), so it
  // splits back on the same separator.
  const people = (handles: string) =>
    handles
      .split(", ")
      .map((h) => ctx.seatName?.(h) ?? h)
      .join(", ");
  switch (field) {
    case "status":
      return statusLabel(value, ctx.statuses);
    case "type":
      return typeName(value, ctx.types);
    // A FIELD WHOSE VALUE IS PEOPLE, which travels as HANDLES: the one a task
    // is assigned to, the one who reported it, and the three sets
    // `worklet.TaskDeltas` sorts before it stores them: the watchers, the
    // handles that muted the task, and its collaborators. A handle nobody can
    // resolve renders as the handle, which is what `seatName` already does:
    // a seat the chart no longer holds still moved this field.
    case "assignee":
    case "reporter":
    case "watchers":
    case "muted":
    case "collaborators":
    // WHO LAST SET SOMEBODY ELSE'S PRIORITIES — a handle like the rest, and
    // it printed as one ("Priorities set by: – → jane-founder") beside rows
    // that named every other person.
    case "priorities_set_by":
      return people(value);
    case "tags":
      return value
        .split(", ")
        .map((slug) => ctx.tags?.find((t) => t.slug === slug)?.label ?? slug)
        .join(", ");
    case "routing_unit":
      return ctx.unitName?.(value) ?? value;
    // [fmtCompanyDay], which is what the Plan group of the rail renders Start
    // and Due with: the day on the COMPANY's calendar, never the instant read
    // on this browser's clock, so "changed the due date to Nov 30" says the
    // day that was picked to every reader. In full rather than compact:
    // dropping the year is for a COLUMN of dates, where the one date not in
    // this year is what has to stand out.
    case "due":
    case "start":
      return fmtCompanyDay(value, ctx.zone);
    // THE STORED FORM IS `90m` (minutesText) and the rail reads "1h 30m". A form
    // this build does not recognise passes through rather than being guessed at.
    case "estimate":
      return /^\d+m$/.test(value) ? fmtMinutes(Number(value.slice(0, -1))) : value;
    // A FIELD WHOSE VALUE IS OTHER TASKS, which travels as their IDS: three of
    // `worklet.RelationKinds`, the `blocking` mirror, the ordered queue a
    // person record carries, the parent a re-parent moves a task between, and
    // the root a cascade removed it with. The last two are SCALARS rather than
    // lists and take the same arm, because one id splits into one member. NOT
    // `page`, which is the fourth relation kind and names a wiki page —
    // resolving it here would be claiming a page is a task, and the answer
    // deliberately leaves those ids out of its map.
    //
    // AN ID THE ANSWER DID NOT RESOLVE RENDERS AS THE ID. The map omits what
    // the answering node holds no row for — a record naming a counterparty it
    // has not applied, or anything past the answer's own cap — and a value
    // nobody can explain is still a value somebody set, where a blank reads as
    // a task with no name.
    case "waiting_on":
    case "linked":
    case "duplicates":
    case "blocking":
    case "priorities":
    case "parent":
    case "removed_with":
      return value
        .split(", ")
        .map((id) => ctx.taskKey?.(id) || id)
        .join(", ");
    default:
      return value;
  }
}

/**
 * One field's move, as one clause.
 *
 * AN EMPTY SIDE IS AN EM DASH on either end: "Assignee:  → Ada" reads as a
 * rendering bug where "Assignee: — → Ada" reads as an assignment.
 *
 * AND A DELTA NEVER RENDERS AS NO CHANGE. `worklet.TaskDeltas` compares the
 * WHOLE instant precisely so that pulling a due time from 09:00 to 17:00 is a
 * change at all; rendered as a day, both sides of that move print "Sep 19, 2026"
 * and the line claims a field moved to where it already was — the exact failure
 * that comment was written against, handed back from the rendering end. So a
 * pair that collapses onto one string is promoted: a date to its instant,
 * anything else to what the engine stored, which differs by construction because
 * the engine only records a delta when it does.
 */
function deltaClause(field: string, from: string, to: string, ctx: LabelContext): string {
  let a = deltaValue(field, from, ctx);
  let b = deltaValue(field, to, ctx);
  if (from !== to && a === b) {
    if (field === "due" || field === "start") {
      a = from ? fmtDateTime(from) : "";
      b = to ? fmtDateTime(to) : "";
    } else {
      a = from;
      b = to;
    }
  }
  return `${fieldLabel(field)}: ${a || EMPTY_VALUE} → ${b || EMPTY_VALUE}`;
}

/** A field's name as a label, in the word a reader knows it by. */
function fieldLabel(field: string): string {
  switch (field) {
    case "routing_unit":
      return "Team";
    // A COUNT, never the entries: the delta holds how many the task named
    // before and after, since a reader of its history may not read the atlas.
    case "atlas_entry":
      return "Atlas entries";
    default:
      return humanize(field);
  }
}

/**
 * A change's moves as clauses of a SENTENCE about the task — "set priority to
 * High", "cleared the due date", "added the Acceptance checklist", "ticked 1
 * of 4 on Acceptance" — for a feed that reads its rows as sentences with the
 * actor in front ("Jane Founder ticked 1 of 4 on Acceptance").
 *
 * NOT [describeChange], which is a LABEL ("Priority: Normal → High") for a
 * column of changes with no actor in the line. Both read the same deltas
 * through [deltaValue], so a value is worded one way everywhere; only the
 * grammar around it differs. A field name is lower-case here because it sits
 * mid-sentence.
 *
 * CHECKLISTS ARE COUNTS PER NAMED LIST (`checklistText` in
 * `internal/worklet/wake.go`), so the clause compares the two sides list by
 * list: one only on the new side was added, one only on the old was removed,
 * and one on both moved its done count or its size. A side this build cannot
 * parse falls through to the generic clause rather than guessing.
 */
export function changeClauses(
  fields: Record<string, unknown> | undefined,
  ctx: LabelContext,
  actor?: string,
): string[] {
  // THE MAKER'S OWN WATCH OR UNWATCH FIRST, as the gesture ([ownWatch]).
  const watch = ownWatch(fields, actor);
  const out: string[] = watch.own ? [watch.own] : [];
  for (const [field, raw] of Object.entries(watch.rest)) {
    if (BOOKKEEPING.has(field) || NEVER_SAID.has(field)) continue;
    if (field === "body") {
      const delta = raw as { from?: unknown; to?: unknown } | null;
      out.push(bodyClause(scalar(delta?.from), scalar(delta?.to)).toLowerCase());
      continue;
    }
    // A SET'S MOVES, named as what joined and what left — the engine records
    // exactly that ([setMoves]). A relation reads in its own words ("made it
    // block ENG-4"); any other set as members added to or removed from it.
    const moved = setMoves(raw);
    if (moved) {
      const relation = RELATION_WORDS[field] ?? MEMBER_WORDS[field];
      const named = (members: string[]) => members.map((m) => deltaValue(field, m, ctx)).join(", ");
      if (moved.added.length > 0)
        out.push(
          relation
            ? `${relation.added} ${named(moved.added)}`
            : `added ${named(moved.added)} to the ${fieldWord(field)}`,
        );
      if (moved.removed.length > 0)
        out.push(
          relation
            ? `${relation.removed} ${named(moved.removed)}`
            : `removed ${named(moved.removed)} from the ${fieldWord(field)}`,
        );
      continue;
    }
    const delta = raw as { from?: unknown; to?: unknown } | null;
    if (!delta || typeof delta !== "object" || !("from" in delta || "to" in delta)) {
      const value = deltaValue(field, scalar(raw), ctx);
      out.push(value ? `set ${fieldWord(field)} to ${value}` : `changed ${fieldWord(field)}`);
      continue;
    }
    const from = scalar(delta.from);
    const to = scalar(delta.to);
    if (field === "checklists") {
      const said = checklistClauses(from, to);
      if (said) {
        out.push(...said);
        continue;
      }
    }
    // THE PARENT IS A SCALAR with relation words, so the clause names what it
    // was filed under and taken out of — "filed it under ENG-4" rather than
    // "set the parent to ENG-4". Every other relation is a set, and took the
    // arm above.
    const relation = RELATION_WORDS[field];
    if (relation) {
      const ids = (side: string) => (side ? side.split(", ") : []);
      const named = (id: string) => ctx.taskKey?.(id) || id;
      const was = ids(from);
      const now = ids(to);
      const joined = now.filter((id) => !was.includes(id)).map(named);
      const left = was.filter((id) => !now.includes(id)).map(named);
      if (joined.length > 0) out.push(`${relation.added} ${joined.join(", ")}`);
      if (left.length > 0) out.push(`${relation.removed} ${left.join(", ")}`);
      if (joined.length > 0 || left.length > 0) continue;
    }
    let a = deltaValue(field, from, ctx);
    let b = deltaValue(field, to, ctx);
    if (from !== to && a === b) {
      a = field === "due" || field === "start" ? (from ? fmtDateTime(from) : "") : from;
      b = field === "due" || field === "start" ? (to ? fmtDateTime(to) : "") : to;
    }
    if (!b) out.push(`cleared the ${fieldWord(field)}`);
    else if (!a) out.push(`set the ${fieldWord(field)} to ${b}`);
    else out.push(`changed the ${fieldWord(field)} from ${a} to ${b}`);
  }
  return out;
}

/**
 * How a sentence says a task joined or left one of this task's relations —
 * the three authored kinds, the `blocking` mirror and the parent.
 */
const RELATION_WORDS: Record<string, { added: string; removed: string }> = {
  waiting_on: { added: "made it wait on", removed: "stopped it waiting on" },
  blocking: { added: "made it block", removed: "stopped it blocking" },
  linked: { added: "linked it to", removed: "unlinked it from" },
  duplicates: { added: "marked it a duplicate of", removed: "unmarked it as a duplicate of" },
  parent: { added: "filed it under", removed: "took it out of" },
};

/**
 * How a sentence says somebody joined or left a set whose name is no word a
 * person uses: `muted` is the people who stopped watching a task.
 */
const MEMBER_WORDS: Record<string, { added: string; removed: string }> = {
  muted: { added: "muted it for", removed: "unmuted it for" },
};

/** A field's name mid-sentence: the tracker's own word, lower-case. */
function fieldWord(field: string): string {
  switch (field) {
    case "tags":
      return "labels";
    case "due":
      return "due date";
    case "start":
      return "start date";
    case "routing_unit":
      return "routing team";
    case "atlas_entry":
      return "number of atlas entries it names";
    default:
      return humanize(field).toLowerCase();
  }
}

/** One side of a checklist delta — see [changeClauses]. */
interface ListCount {
  done: number;
  total: number;
  promoted: number;
}

function parseChecklists(side: string): Map<string, ListCount> | null {
  const lists = new Map<string, ListCount>();
  if (!side) return lists;
  const entry = /(.+?): (\d+) of (\d+) done(?: \((\d+) promoted\))?(?:, |$)/gy;
  let at = 0;
  for (let m = entry.exec(side); m; m = entry.exec(side)) {
    lists.set(m[1]!, { done: +m[2]!, total: +m[3]!, promoted: +(m[4] ?? 0) });
    at = entry.lastIndex;
  }
  return at === side.length ? lists : null;
}

function checklistClauses(from: string, to: string): string[] | null {
  const before = parseChecklists(from);
  const after = parseChecklists(to);
  if (!before || !after) return null;
  const out: string[] = [];
  for (const [name, now] of after) {
    const was = before.get(name);
    if (!was) {
      out.push(
        `added the ${name} checklist${now.total ? ` (${now.total} ${now.total === 1 ? "item" : "items"})` : ""}`,
      );
      continue;
    }
    if (now.total > was.total) {
      const n = now.total - was.total;
      out.push(`added ${n} ${n === 1 ? "item" : "items"} to ${name}`);
    } else if (now.total < was.total) {
      const n = was.total - now.total;
      out.push(`took ${n} ${n === 1 ? "item" : "items"} off ${name}`);
    }
    if (now.done > was.done && now.total === was.total) {
      out.push(`ticked ${now.done - was.done} on ${name}, ${now.done} of ${now.total} done`);
    } else if (now.done < was.done && now.total === was.total) {
      out.push(`unticked ${was.done - now.done} on ${name}, ${now.done} of ${now.total} done`);
    }
    if (now.promoted > was.promoted) {
      const n = now.promoted - was.promoted;
      out.push(
        `made ${n === 1 ? "an item" : `${n} items`} of ${name} ${n === 1 ? "a sub-task" : "sub-tasks"}`,
      );
    }
  }
  for (const name of before.keys()) {
    if (!after.has(name)) out.push(`removed the ${name} checklist`);
  }
  return out.length > 0 ? out : null;
}

/** One value of a snapshot as text. Objects and arrays are rare and shallow. */
function scalar(value: unknown): string {
  if (value === null || value === undefined) return "";
  if (Array.isArray(value)) return value.map(scalar).filter(Boolean).join(", ");
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}

/**
 * A custom field's value, in the word a person reads.
 *
 * THE OPTION'S NAME RATHER THAN ITS ID. A choice field stores the option's id
 * — which is what lets a company rename an option without orphaning every task
 * that chose it — so a panel that rendered the stored value would print a uuid
 * under a field heading. The id is the fallback for an option the declaration
 * no longer carries, because a value nobody can explain is still a value
 * somebody set.
 */
export function fieldValueText(
  field: WorkFieldValue,
  defs: Map<string, WorkFieldDef>,
  seatName: (handle: string) => string = (h) => h,
): string {
  const value = field.value;
  if (value === null || value === undefined || value === "") return EMPTY_VALUE;
  const def = defs.get(field.id);
  const options = def?.config?.options ?? [];
  const named = (id: unknown) => options.find((o) => o.id === id)?.name ?? String(id);

  switch (field.type) {
    case "checkbox":
      return value === true ? "Yes" : "No";
    // A DATE WITHOUT A TIME IS STORED AS ITS DATE (`internal/worklet`'s
    // coerce), and a date is drawn as itself: read as an instant it parsed as
    // UTC midnight and named the day before west of Greenwich.
    case "date":
      return def?.config?.time ? fmtDateTime(String(value)) : fmtCivilDay(String(value));
    case "number":
    case "progress":
    case "rollup": {
      const unit = def?.config?.unit ? ` ${def.config.unit}` : "";
      return `${value}${unit}`;
    }
    case "dropdown":
      return named(value);
    case "labels":
      return Array.isArray(value) ? value.map(named).join(", ") : named(value);
    case "people":
      return Array.isArray(value)
        ? value.map((h) => seatName(String(h))).join(", ")
        : seatName(String(value));
    case "relationship":
      return Array.isArray(value) ? value.map(String).join(", ") : String(value);
    default:
      return typeof value === "object" ? JSON.stringify(value) : String(value);
  }
}

/** The one-word state a field value is in, or empty for an ordinary one. */
export function fieldValueState(field: WorkFieldValue): string {
  if (field.undeclared) return "undeclared";
  if (field.foreign) return "from another tracker";
  if (field.hidden) return "archived";
  return "";
}

// ---------------------------------------------------------------------------
// Views
// ---------------------------------------------------------------------------

/**
 * The renderings, which are the WIRE's — [WorkViewShape] in
 * `contract/work.ts`, where the gate that holds them against the engine's
 * closed set reads them.
 *
 * An alias rather than a second union: a view's `type` IS the shape, so two
 * spellings of one closed set would be two lists that can disagree, in one
 * build, about which tab renders anything.
 */
export type Shape = WorkViewShape;

/** Whether a `shape=` off the address is one this product draws. */
export function isShape(value: string): value is Shape {
  return (
    value === "list" ||
    value === "board" ||
    value === "table" ||
    value === "calendar" ||
    value === "timeline"
  );
}

/**
 * WHAT A CONTAINER OPENS ON when nothing else decides it.
 *
 * THE LIST, BECAUSE A BOARD'S INFORMATION IS THE COMPARISON ACROSS ITS LANES.
 * That makes it the worst shape at low N and the best at high N: four lanes
 * holding one card between them say nothing a lane could not say alone, and
 * the one card is a 292px object in a 1500px field. A list degrades to one
 * full-width row, which is still a list — the same drawing at one item and at
 * four hundred. So the landing shape is the one that never stops working, and
 * the board is one press away in the Display menu, named by what it is for.
 *
 * NOT CONDITIONAL ON HOW MUCH WORK EXISTS. A landing screen whose shape
 * changes as a company fills up is a screen nobody can learn, and the first
 * item somebody files would silently redraw the page.
 *
 * AND IT IS THE CLIENT'S FALLBACK, not a builtin marked `default` in the
 * engine: one view row may carry `default` and the applier settles that in the
 * same transaction as the write, so a builtin claiming it would collide with
 * whatever a company saved. This is what holds when nothing claims it.
 */
export const LANDING_SHAPE: Shape = "list";

/** The shape a view is drawn in. */
export function shapeOf(viewKey: string, views: WorkView[]): Shape {
  const view = views.find((v) => v.key === viewKey);
  if (view) return view.type;
  // A KEY NOTHING RESOLVES DRAWS [LANDING_SHAPE] rather than nothing: a strip
  // that has not arrived yet is the ordinary state of the first paint, and a
  // body that waited for it would flash empty on every navigation.
  return LANDING_SHAPE;
}

/**
 * The tab a container lands on.
 *
 * ONE ROW MAY CARRY `default` and the applier settles that in the same
 * transaction as the write, so there is never a second claim to fall back
 * from. Absent, the key of the shape every container has without anybody
 * saving one — see [LANDING_SHAPE] for why that is the list.
 */
export function defaultView(views: WorkView[]): string {
  return views.find((v) => v.default)?.key ?? LANDING_SHAPE;
}

/**
 * Where RUNNING a saved view goes: the list of the container it was saved on,
 * with the view's key as `view=` — the engine's own expansion, so every one of
 * its parameters is still the reader's to change.
 *
 * ONE ANSWER for every door that runs a view — a sidebar pin, the inventory's
 * Run — because a view saved on a project is a question about that project,
 * and a pin that ran it over the whole workspace would answer with the view's
 * filters and none of its scope.
 */
export function viewRun(view: Pick<WorkView, "key" | "container">): {
  path: string[];
  query: Record<string, string>;
} {
  const path =
    view.container.kind === "project" && view.container.id
      ? ["worklet", view.container.id]
      : ["worklet", "tasks"];
  return { path, query: { view: view.key } };
}

/** A view's saved query, or an empty set of defaults. */
export function viewParams(viewKey: string, views: WorkView[]): Record<string, string> {
  return views.find((v) => v.key === viewKey)?.params ?? {};
}

// ---------------------------------------------------------------------------
// The query a screen builds
// ---------------------------------------------------------------------------

export interface TrackerFilters {
  q: string;
  status: string;
  type: string;
  priority: string;
  assignee: string;
  /** One of the PROJECT's own labels — the set is a project's, never the
   *  company's, so this narrows only where that set is known. */
  tag: string;
  /**
   * The TEAM the work is filed into, by the unit's id or by its name.
   *
   * URL-ONLY, and deliberately: it arrives from an item's own "Filed into"
   * line rather than from a control, because naming a team from a picker
   * would need a list of unit KEYS, and the anonymous org projection this
   * client reads carries names alone (a unit's `id:` is guarded). It still
   * carries a chip, which is how a reader sees it and takes it off.
   *
   * The engine matches the SET of the unit's spellings, so the one key an
   * item holds reaches every task of that team however it was filed — which
   * a `group=` narrowing on the unit axis cannot do, since a column IS one
   * stored spelling.
   */
  unit: string;
  /** One of [SCOPES]: `open` (the default), `closed` or `all`. */
  scope: string;
  groupBy: string;
  /** The SECOND axis, drawn as bands inside the first — see [buildItemsParams]. */
  groupBy2: string;
  /**
   * WHICH COLUMN THE WHOLE QUERY IS NARROWED TO, and it is THREE-VALUED.
   *
   * `undefined` is the whole board. `""` is the column holding the rows with
   * NO value on this axis — "Unassigned", "Untagged", "No parent" — and
   * anything else is that value. The engine reads the key's PRESENCE
   * (`Params.Has`) for exactly this reason: ITS key for the unset column IS
   * the empty string, on every axis, so "" cannot also mean "no narrowing".
   *
   * This is the same defect `EXPLICIT_NONE` records one field above, with the
   * opposite resolution. An ARRANGEMENT needed a NAME for "off", because its
   * empty string already meant "inherit the view's" and a word is the only way
   * to tell a choice from an absence. A column narrowing needs PRESENCE,
   * because its empty string already means a real column and no word could be
   * spelled that some axis will not one day hold as a value. So the URL carries
   * `group=` with nothing after it, which `URLSearchParams` round-trips, and
   * every reader asks whether the key is there rather than what it says.
   *
   * Spelled as a plain string it was unreachable end to end: the query builder
   * dropped an empty one on the way to the wire, the address writer deleted the
   * key, and the unset column's own "N more →" link loaded the whole board.
   */
  group: string | undefined;
  sort: string;
  blocked: boolean;
  /**
   * WHEN it is due, as the grammar's one `due` key.
   *
   * ONE KEY, NOT TWO. The bar carried an Overdue switch writing `overdue=true`
   * while the grammar has a single `due` parameter that the calendar's own
   * window also spends — so a screen offering both a switch and a date filter
   * would have had two URL keys competing for one wire parameter and a
   * precedence rule between them that nothing could state on screen. Overdue
   * is now what it is on the wire: one value of this filter
   * (`internal/worklet/dates.go` resolves it, carrying the open-status
   * condition with it), beside the engine's own aliases.
   */
  due: string;
  /**
   * The other three dates a person narrows by: when the work is to start,
   * when it was filed and when it last moved, each one of the engine's own
   * aliases ([DATE_FILTERS]) on the key of the same name.
   */
  start: string;
  created: string;
  updated: string;
  /**
   * The trash, AS A FILTER, because that is what the engine says it is.
   *
   * `internal/worklet/viewsread.go`: "what makes it the trash is `removed=true`
   * … any view carrying that parameter is a trash listing and a client may
   * treat it as one". It was a TAB in the view strip beside five shapes — so a
   * reader could reach removed work only by leaving whatever arrangement they
   * were in, and a trash of one project's bugs was not expressible at all.
   */
  removed: boolean;
  /**
   * The company's OWN fields, by `f.<slug>`, exactly as the grammar spells
   * them.
   *
   * A MAP RATHER THAN A KEY EACH, because the set is the company's: a build
   * that named them would offer the fields it shipped knowing about, which is
   * none of them. The screen collects every `f.` key off the address and hands
   * them through — so a saved view's custom-field narrowing, a pasted URL and
   * the Filter menu are one path rather than three.
   */
  fields: Record<string, string>;
}

export const NO_FILTERS: TrackerFilters = {
  q: "",
  status: "",
  type: "",
  priority: "",
  assignee: "",
  tag: "",
  unit: "",
  scope: "open",
  groupBy: "",
  groupBy2: "",
  // ABSENT, which is the whole board — see [TrackerFilters.group] for why the
  // empty string is a column rather than the lack of one.
  group: undefined,
  sort: "",
  blocked: false,
  due: "",
  start: "",
  created: "",
  updated: "",
  removed: false,
  fields: {},
};

/**
 * Whether anything is narrowing the rows, so a Clear control can appear.
 *
 * THE ARRANGEMENT IS NOT A NARROWING. `groupBy`, `groupBy2` and `sort` decide
 * how the same answer is DRAWN — they are the Display menu's, not the filter
 * chips' — and counting them here made Clear appear over a board nobody had
 * filtered and then, pressed, flatten the arrangement the reader had chosen
 * while removing nothing. `group` stays, because narrowing a board to one
 * column narrows the whole query, totals included.
 */
export function anyFilter(f: TrackerFilters): boolean {
  return Boolean(
    f.q ||
    f.status ||
    f.type ||
    f.priority ||
    f.assignee ||
    f.tag ||
    f.unit ||
    // PRESENCE, NEVER TRUTH: `group=` with nothing after it is the unset
    // column, which narrows the query exactly as a named one does.
    f.group !== undefined ||
    f.blocked ||
    f.due ||
    f.start ||
    f.created ||
    f.updated ||
    f.removed ||
    Object.keys(f.fields).length > 0 ||
    f.scope !== "open",
  );
}

/**
 * WHICH CONTROL OWNS A KEY. A filter is a chip; an arrangement is a control
 * that says what it is set to.
 *
 * The rule is the design's, stated once in
 * `docs/reference/dashboard-design.md`, and it is the boundary these screens
 * lost first: a bar of eleven controls, five of them pickers drawn whether or
 * not they were set, so the two that were narrowing looked exactly like the
 * nine that were not. What a key IS decides where it is set and where it is
 * taken off — a narrowing is added from the **Filter** menu and removed from
 * its own chip, and a drawing is chosen by an ARRANGEMENT control: the shape
 * row, Group by and Sort at the bar's end, and the **Display** menu for what a
 * reader sets once (the second axis, the columns, the lanes put away).
 *
 * A key that is BOTH is two controls for one fact, and they disagree the
 * first time either writes; a key that is NEITHER is a state a reader can
 * reach only by editing the address, with nothing on screen to say it is on.
 * Three keys are deliberately neither, and each carries the reason below.
 */
export type ControlHome = "chip" | "arrangement" | "bar" | "strip" | "shape";

/**
 * Every key the work list carries on the address, and what draws it.
 *
 * KEYED BY THE URL SPELLING rather than by the [TrackerFilters] field that
 * holds it, because the address is what this states: `groupBy` is `group_by`
 * there, and a custom field is not one key at all. The two FAMILIES end in a
 * dot and stand for every key beneath them — the company's own fields, whose
 * set is the company's, and the per-shape column arrangements, whose set is
 * the grid shapes'.
 *
 * `routes/worklet/toolbar/grammar.test.tsx` READS THIS and holds it in both
 * directions: every key the screen puts on the address has a home here, and
 * every home here is a key the screen actually writes — so a key added later
 * with nowhere to live fails rather than shipping invisible.
 */
export const URL_HOMES: Record<string, ControlHome> = {
  // THE NARROWINGS. Each is a chip under the bar, and taking the chip off
  // clears exactly this key. Most are offered by the Filter menu; `q` is the
  // substring mark beside it and `unit` arrives from an item's own "Filed
  // into" line, which changes where a filter is SET and not what it is.
  q: "chip",
  status: "chip",
  type: "chip",
  priority: "chip",
  assignee: "chip",
  tag: "chip",
  unit: "chip",
  due: "chip",
  start: "chip",
  created: "chip",
  updated: "chip",
  blocked: "chip",
  removed: "chip",
  // NARROWING A BOARD TO ONE COLUMN NARROWS THE WHOLE QUERY, totals included
  // — see [TrackerFilters.group], which is also why its chip is drawn on the
  // key's PRESENCE rather than on its value.
  group: "chip",
  /** The company's own fields: one key per declared field, `f.<slug>`. */
  "f.": "chip",

  // THE ARRANGEMENT. None of these narrows anything, which is exactly why
  // none is a chip: they decide how the same answer is DRAWN. The shape is
  // the first row's tabs, Group by and Sort sit at the bar's end where their
  // value is always on screen, and the Display menu holds the rest.
  shape: "arrangement",
  group_by: "arrangement",
  group_by2: "arrangement",
  sort: "arrangement",
  /** The chosen columns, per grid shape: `cols.<shape>` — see `shapes/Grid.tsx`. */
  "cols.": "arrangement",

  // AND THE THREE THAT ARE NEITHER, each for a reason the design states.
  //
  // THE SCOPE is always set to something: as a chip it would either be
  // permanently present, which is not a chip, or absent on its default, which
  // hides the one segment deciding whether finished work is on screen at all.
  // So it stays in the bar as a switch.
  scope: "bar",
  // A SAVED VIEW is a query somebody arranged and put somewhere, so it is a
  // tab in the strip — and a key of its own beside `shape=` precisely so that
  // redrawing a saved board does not throw the saved filters away.
  view: "strip",
  // AND THE CALENDAR'S WINDOW is that shape's own axis, stepped in its own
  // header: a month is not a narrowing somebody added and not another drawing
  // of one answer, it is WHICH answer that shape asks for.
  month: "shape",
  // THE LANES A READER PUT AWAY are a drawing of the same answer — the query
  // still counts them — so the key is the arrangement's: a lane's own ⋯ menu
  // hides it, and the Display menu names what is hidden and brings it back.
  hide: "arrangement",
  // AND THE CARD FACTS A READER PUT AWAY (`CARD_FACTS` in
  // `components/work.tsx`): how a board's cards are drawn, so the Display
  // menu's own.
  card_hide: "arrangement",
};

/**
 * What Clear writes: every narrowing off the address, as one patch.
 *
 * EVERY KEY THE GRAMMAR CALLS A CHIP, from [URL_HOMES] rather than from a
 * list written out by hand. Written out, the screen's own copy was missing
 * `unit` (a key no control on the list writes, which is exactly why nobody
 * noticed), so a list reached from an item's own "Filed into" line could not
 * be widened again by the control that offers to do it. One function, so the
 * Clear button and the assistant's `work.filters.clear` clear the same set.
 *
 * A FAMILY IS NOT A KEY: the company's own fields are one key per declared
 * field, so what is cleared is whichever of them the address holds
 * (`fieldKeys`). AND THE SEGMENT, the one key Clear touches that is not a
 * chip: it decides which half of the company is on screen, so a "nothing
 * matched" that could not widen it would undo less than it says. It returns
 * to the VIEW's segment, since dropping the key lets the view supply it.
 */
export function clearFiltersPatch(fieldKeys: Iterable<string>): Record<string, null> {
  const patch: Record<string, null> = {};
  for (const [key, home] of Object.entries(URL_HOMES)) {
    if (home === "chip" && !key.endsWith(".")) patch[key] = null;
  }
  for (const key of fieldKeys) patch[key] = null;
  patch.scope = null;
  return patch;
}

/**
 * The `work_items` parameters one screen state asks for.
 *
 * # A view is a set of DEFAULTS and every explicit key overrides it
 *
 * Which is what makes picking a different assignee on a saved board give you
 * that board with one key changed, rather than a board that silently stops
 * being the saved one. Storing the view's id and letting it win instead would
 * make the filter controls lie about what is on screen the moment somebody
 * touched one.
 *
 * # The four shapes ask four different questions of one grammar
 *
 * A board is `group_by` and no cursor — across a set of columns there is no
 * single order to be after. A list is a page with a sort. A calendar is a DATE
 * RANGE and no grouping at all, because its own axis is the month it is
 * drawing and a column inside a day is not a thing. A timeline is a big
 * unpaged page ordered by start: its axis is derived from the rows present, so
 * a second page would redraw the first one's window.
 */
/**
 * THE ONE NARROWING A HOST SCREEN FIXES, and each is a person.
 *
 * `#/me`'s Queue is the work one person HOLDS (`assignee`), and its Asked by
 * me is the work one person is WAITING ON an answer for (`asked_by`). One of
 * the two, never both and never neither, which is what the union says: a lock
 * naming nobody would be the screen that is not a host, spelled a second way.
 */
export type ItemsLock =
  { assignee: string } | { asked_by: string } | { watcher: string } | { collaborator: string };

export function buildItemsParams(args: {
  container: string;
  shape: Shape;
  view: Record<string, string>;
  filters: TrackerFilters;
  /** The calendar's own bounds, as `YYYY-MM-DD` — see [gridRange]. */
  range?: { from: string; to: string };
  /**
   * THE HOST SCREEN'S OWN NARROWING, and it is the last word on the key it
   * names.
   *
   * `#/me`'s Queue IS one person's work, so the assignee is not a filter the
   * reader set and can take off — it is what the screen is. Applied after
   * everything else and on every branch, so no saved default, no `f.` key and
   * no hand-edited address can widen the list past the person it is about.
   * It is deliberately NOT routed through [TrackerFilters]: counted there it
   * would make [anyFilter] true on an unfiltered day, and the empty panel
   * would blame a narrowing with no chip to take off.
   */
  lock?: ItemsLock;
  /**
   * The container is a project its lead ARCHIVED. The engine leaves an
   * archived project's work out of every answer unless `archived` asks for
   * it, scoped to that very project included, so its Tasks lens answered
   * nothing over a project still counting its tasks: the work of a retired
   * project is exactly what somebody opens it to read.
   */
  archivedContainer?: boolean;
}): Record<string, unknown> {
  const params = itemsParams(args);
  // A VIEW'S OWN `archived` IS ITS AUTHOR'S, and kept; otherwise the work of
  // the archived project on screen is in the answer.
  if (args.archivedContainer && params.archived === undefined) params.archived = "true";
  // LAST, ON EVERY BRANCH. Three of them return early — the calendar, the
  // timeline and the grid pair — so a lock written inside would have to be
  // written three times, and the one that was forgotten is the one nobody
  // would see: a list drawing somebody else's work under this person's name.
  const lock = args.lock;
  if (lock && "assignee" in lock) params.assignee = lock.assignee;
  if (lock && "asked_by" in lock) Object.assign(params, askedByParams(lock.asked_by));
  // WHAT A PERSON FOLLOWS, OR WAS BROUGHT ONTO, AND DOES NOT HOLD: the
  // question the engine's own My work blocks ask, since what they hold is
  // their Queue already. The leaving-out is ADDED to an assignee the reader
  // picked rather than written over it, so "followed, and held by Ben" is
  // still a question this list answers.
  const follows = lock && "watcher" in lock ? lock.watcher : "";
  const brought = lock && "collaborator" in lock ? lock.collaborator : "";
  const person = follows || brought;
  if (person) {
    if (follows) params.watcher = follows;
    if (brought) params.collaborator = brought;
    params.assignee = [params.assignee, `!${person}`].filter(Boolean).join(",");
  }
  return params;
}

/**
 * The work one person is waiting on an answer for, as `work_items` asks it.
 *
 * `asked_by` ALONE. A question is recorded under its asker's own record name
 * (`iam.ActorFor`): the seat for a person the directory binds to one, the
 * login for anybody else — so one name finds every question a person asked,
 * through a colleague's turn or their own assistant alike, and there is no
 * second name for a `viewer=` to supply. The engine refuses that key on
 * every question: whose record a read is about is never a typed name.
 *
 * ONE PLACE for the list the section draws and the count its tab carries, so
 * the two cannot ask different questions.
 */
export function askedByParams(handle: string): { asked_by: string } {
  return { asked_by: handle };
}

/**
 * How many rows each band of a grouped list, table or timeline carries; the
 * rest of a band is its "N more", the list narrowed to that band.
 */
const BAND_ROWS = 100;

/**
 * The grouping a shape sends, written as ONE FAMILY OF KEYS.
 *
 * `group_by`, the column narrowing `group`, the rows per column
 * `group_limit`, the second axis `group_by2` and its narrowing `subgroup` are
 * one question, and the engine refuses every part of it that stands without
 * the part it qualifies (`internal/worklet/query.go`'s grouping rules): a
 * `group` or a `group_limit` with no `group_by`, a `subgroup` with no
 * `group_by2`, a second axis with no first or equal to it. Each shape used to
 * delete the keys it did not draw one at a time, and the ones it forgot rode
 * in from a saved view and had the whole list refused: a view grouped by
 * status and drawn with No grouping kept its `group_limit`, and a board, a
 * timeline or a calendar dropped a view's `group_by2` and kept its
 * `subgroup`.
 *
 * A NARROWING BELONGS TO ITS AXIS. The reader's `group` (`column`) is sent on
 * its PRESENCE, never its truth: `""` is the unset column, which the engine
 * reads with `Params.Has`. Absent, a view's own `group` keeps supplying the
 * column only while the axis is still the view's own; on another axis it
 * names a column that axis does not have. `null` is a shape that draws every
 * column (a board), which sends no narrowing at all.
 */
function setGrouping(
  params: Record<string, unknown>,
  view: Record<string, string>,
  grouping: { axis?: string; axis2?: string; limit?: number; column?: string | null },
): void {
  const { axis, axis2, limit, column } = grouping;
  const viewColumn = axis && axis === view.group_by ? view.group : undefined;
  const viewLane = axis2 && axis2 === view.group_by2 ? view.subgroup : undefined;
  for (const key of ["group_by", "group", "group_limit", "group_by2", "subgroup"]) {
    delete params[key];
  }
  if (!axis) return;
  params.group_by = axis;
  if (limit !== undefined) params.group_limit = limit;
  // NULL IS A SHAPE THAT DRAWS EVERY COLUMN (a board): no narrowing at all.
  const narrowed = column === null ? undefined : (column ?? viewColumn);
  if (narrowed !== undefined) params.group = narrowed;
  if (!axis2 || axis2 === axis) return;
  params.group_by2 = axis2;
  if (viewLane !== undefined) params.subgroup = viewLane;
}

/** [buildItemsParams] before its lock, which is every other rule it has. */
function itemsParams(args: {
  container: string;
  shape: Shape;
  view: Record<string, string>;
  filters: TrackerFilters;
  range?: { from: string; to: string };
}): Record<string, unknown> {
  const { container, shape, view, filters, range } = args;
  // A VIEW'S PARAMS GO STRAIGHT ONTO THE WIRE, and they can only ever be
  // QUERY keys. `cols`, `cols.list` and `cols.table` are DISPLAY keys this
  // screen keeps in the address, and the engine would refuse a read carrying
  // one — but no view can carry one to begin with, so there is nothing to
  // strip here: `internal/worklet/views.go:274` runs every saved view's params
  // through `ParseQuery` at the SAVE, whose `checkKeys`
  // (`internal/worklet/query.go:449`) refuses any key outside `QueryKeys`
  // (`query.go:429`) that is not an `f.<ref>` custom field, and `cols` is in
  // neither. `WriteView` (`views.go:66`) is the only write path and
  // `save_work_view` reaches it (`internal/agent/builtin/workviews.go:216`).
  // The builtin views are this package's own two params, held parseable by
  // `TestEveryImplicitViewsQueryParses`, and both spellings of the display key
  // are held refused by `TestAViewThatCouldNotBeRunIsRefusedAtTheSave`. A
  // client-side filter here would be a second, weaker copy of that refusal —
  // and the weaker one, since it would run after the engine had already
  // decided.
  const params: Record<string, unknown> = { ...view, container };
  // EVERY ROW IS FILTERED ON ITS OWN, because no shape here draws a tree. The
  // grammar's default (`collapsed`) is a predicate on the ROOT that lets the
  // whole subtree ride along unfiltered — right for a surface that folds a
  // tree under its root, and wrong for five flat drawings: under Open a list
  // listed the DONE subtasks of every open parent, a board dealt them into its
  // Done lane, and `#/me`, locked to one person, drew subtasks held by
  // somebody else. Nothing on a flat row says which rows matched and which
  // rode along, so the reader believes the chips over the rows. OVERRULED
  // rather than defaulted, for the reason `list_work_items` overrules it: a
  // saved view may carry a mode chosen for a surface that draws the tree, and
  // this screen still draws none. A task's own subtasks are its page's list.
  params.subtasks = "separate";

  const set = (key: string, value: string) => {
    if (value) params[key] = value;
  };
  set("q", filters.q);
  set("status", filters.status);
  set("type", filters.type);
  set("priority", filters.priority);
  set("assignee", filters.assignee);
  set("tag", filters.tag);
  set("unit", filters.unit);

  // OPEN AND CLOSED ARE STATUS GROUPS, not a boolean: the four groups are
  // what every rule in the tracker is written at, and `done` and `closed` are
  // two of them rather than one negation. The third segment deletes the key,
  // including one a view brought with it.
  //
  // AND THE TWO SEGMENTS THAT INCLUDE FINISHED WORK NEED `show_closed`, because
  // the group alone cannot widen the answer. `internal/worklet/read.go` ANDs an
  // unconditional `t.status_group IN ('not_started','active')` unless this key
  // is set, so sending `done,closed` without it asks for the intersection of
  // two disjoint halves — the Closed segment returned nothing at all, on every
  // company, and All returned exactly what Open did. Measured against a seeded
  // company through a running engine: 0 rows and 14 where the answers are 1
  // and 15.
  //
  // IT IS A FLOOR, NOT AN OVERRIDE. A saved view may carry its own
  // `show_closed` — `recent:168h` is "finished in the last week" — and that is
  // a NARROWER window its author chose, inside the same segment. Writing
  // `true` over it turns their view into "everything ever closed" the moment
  // the segment is derived from their own `status_group`, which is a scope
  // nobody picked. So the segment supplies the key only where nothing else
  // did, and never deletes one.
  //
  // Which is also why `open` touches it at all: under `not_started,active`
  // every value of `show_closed` is inert, since each of the three arms in
  // that switch either adds nothing or adds a predicate the group already
  // implies. Measured, all three answer identically.
  //
  // RECENT IS THE ONE SEGMENT THAT IS NOT A GROUP. It is `closed_since` — open
  // work plus whatever finished since the token — and the engine refuses a
  // query naming that and `show_closed` together, because both say which
  // finished work is in the answer. So Recent deletes a view's own
  // `show_closed` rather than flooring it, and every other segment deletes a
  // view's own `closed_since`: the segment the reader pressed is the answer
  // to that question, and a key left behind from the view would be a second
  // one the engine refuses.
  if (filters.scope === "recent") {
    delete params.status_group;
    delete params.show_closed;
    params.closed_since = RECENT_SINCE;
  } else {
    delete params.closed_since;
    if (filters.scope === "open") {
      params.status_group = SCOPE_GROUPS.open;
    } else if (filters.scope === "closed") {
      params.status_group = SCOPE_GROUPS.closed;
      if (!params.show_closed) params.show_closed = "true";
    } else {
      delete params.status_group;
      if (!params.show_closed) params.show_closed = "true";
    }
  }

  if (filters.blocked) params.blocked = true;
  // THE GRAMMAR HAS ONE `due`, and the calendar branch below spends it on its
  // own window — which is why that branch deletes this rather than relying on
  // assignment order, and why the Filter menu does not offer a due filter on
  // that shape at all.
  if (filters.due) params.due = filters.due;
  for (const { param } of DATE_FILTERS) if (filters[param]) params[param] = filters[param];

  // A REMOVED TASK IS VERY OFTEN A FINISHED ONE, so this carries `show_closed`
  // exactly as the builtin trash view does — the group predicate is ANDed
  // unconditionally otherwise (`internal/worklet/read.go`), which is what hid
  // every removal of anything already done. As a FLOOR rather than an
  // override, for the reason the scope segment gives above: a view that
  // narrowed the window it widened to keeps its own value.
  if (filters.removed) {
    params.removed = "true";
    // AND NOT UNDER RECENT, whose `closed_since` already admits the finished
    // work it asks for — the engine refuses the pair rather than choosing.
    if (!params.show_closed && !params.closed_since) params.show_closed = "true";
  }

  // THE COMPANY'S OWN FIELDS, PASSED THROUGH VERBATIM. The grammar for a
  // custom field is the engine's (`f.<slug>=<op>:<value>`, with the field's own
  // natural comparison for a bare value), and a client that parsed it here
  // would be a second copy of a table the engine refuses against — where a
  // wrong operator is not an error but a clause that matches nothing, which
  // reads as a board with no work on it.
  for (const [key, value] of Object.entries(filters.fields)) {
    if (value) params[key] = value;
    else delete params[key];
  }

  const axis = effectiveArrangement(filters.groupBy, view.group_by);
  // THE SECOND AXIS IS SENT ONLY BESIDE A FIRST, which is the engine's own
  // refusal (`group_by2 was passed without group_by`) rather than a rule of
  // ours — and it is dropped where it EQUALS the first, which the engine also
  // refuses, because every row would then be alone in its own band. The
  // control cannot offer the first axis as the second, so this covers a
  // hand-edited URL rather than a reachable state.
  const axis2 = effectiveArrangement(filters.groupBy2, view.group_by2);
  // AND THE ORDER IS THE SAME THREE-WAY QUESTION. A view's own `sort` is
  // spread into `params` above, so the reader's choice has to overwrite it and
  // their explicit "default order" has to DELETE it — where an empty string
  // deleted the override instead and handed the view's sort back.
  const order = effectiveArrangement(filters.sort, view.sort);

  if (shape === "board") {
    // NO SECOND AXIS ON A BOARD, and no column narrowing: see below.
    setGrouping(params, view, { axis: axis || "status", limit: BOARD_LANE_ROWS, column: null });
    // THE CARD'S OWN FACTS, which no other shape draws: its labels, what it
    // blocks, the questions still open on it and what it has cost. OPT-IN on
    // the wire (`fields=`), because `list_work_items` — the row a model reads
    // on every turn — must not grow by four facts it never uses.
    params.fields = CARD_FIELDS;
    delete params.limit;
    delete params.cursor;
    // A BOARD DRAWS EVERY COLUMN, so a narrowing to one (`group`) is not
    // sent: a lane's own foot is how one column is read further, as a list.
    // NO SECOND AXIS ON A BOARD. A board's second axis is a swimlane GRID —
    // cells, a cap that is the product of the two axes, and an overflow link
    // per cell — which is a different drawing rather than a deeper band, and
    // the Display menu does not offer it here. Sent anyway, by a view or by a
    // hand-edited URL, it would come back as `subgroups` this shape draws
    // nothing for: the rows would simply vanish from their columns.
  } else if (shape === "calendar") {
    // THE CALENDAR HAS ITS OWN AXIS, so a grouping brought in by a view is
    // dropped rather than sent: a grouped answer replaces the rows with
    // columns, and a month drawn from columns has nothing in its cells.
    setGrouping(params, view, {});
    // AND ITS AXIS IS THE `due` KEY ITSELF, which the grammar has exactly one of
    // — so the grid's window and a due filter cannot both be asked for. The
    // window wins, and the filter is therefore not offered on this shape at all
    // (see `FilterMenu`): a chip whose narrowing is overwritten on the way to
    // the wire is how a reader concludes their filter matched everything.
    // Overdue work inside the window is already tinted in place.
    //
    // WRITTEN AS A DROP RATHER THAN LEFT TO THE OVERWRITE two branches above.
    // The old form worked only because `due = "overdue"` happened to be assigned
    // first; it is invisible to a reader of this function and to anyone who
    // reorders it.
    //
    // AND NO WINDOW MEANS NO CALENDAR QUESTION. Without one, `sort=due` over the
    // whole backlog returns the five hundred soonest-due tasks in the company —
    // which the grid cannot draw and the toolbar would count as if the reader
    // had asked for them.
    if (range) params.due = `range:${range.from}..${range.to}`;
    else delete params.due;
    // A PAGE OF THE MONTH, and the cursor offers the rest — see the timeline's.
    params.limit = SPREAD_PAGE;
    params.sort = "due";
    return params;
  } else if (shape === "timeline") {
    // THE TIMELINE KEEPS ITS GROUPING, unlike the calendar: a band per
    // assignee or per status is one axis stacked on the other, which is the
    // arrangement the view is for — where a month drawn from columns has
    // nothing in its cells.
    // A BAND OF BANDS IS NOT A TIMELINE. Its own axis is the date, and a
    // second grouping would nest one band inside another down a shared axis —
    // which is a Gantt swimlane and not what this component draws.
    setGrouping(params, view, { axis, limit: BAND_ROWS, column: filters.group });
    // MORE ROWS THAN A LIST, because a bar is one line where a list row is
    // three or four and the window is derived from the rows present: a
    // timeline paged at a hundred would draw a different axis on every page.
    // A PAGE, NOT A CEILING: past five hundred the answer carries a cursor
    // and the shape offers the rest, because a timeline that stopped at row
    // five hundred drew the busiest quarter as the end of the plan.
    params.limit = SPREAD_PAGE;
    // AND IT ARRIVES IN THE AXIS'S OWN ORDER unless the reader asked
    // otherwise, so the bars descend rather than zig-zag. The builtin view
    // carries the same value; this is what holds when a saved view or a
    // filter change drops it — and what an explicit "default order" resolves
    // to here, because a timeline's default IS its date axis.
    params.sort = order || TIMELINE_ORDER;
    return params;
  } else {
    // THE LIST AND THE TABLE ASK THE SAME QUESTION. They are two arrangements
    // of one answer — the same rows, the same grouping, the same page — and
    // the whole difference is where a field is drawn, so a second arm here
    // would be a second copy of one paging rule.
    // THE ONE SHAPE PAIR A SECOND AXIS IS DRAWN IN: a band inside a band, down
    // one column, which is what nesting means where every row is a line.
    setGrouping(params, view, { axis, axis2, limit: BAND_ROWS, column: filters.group });
    // A PAGE, AND THE CURSOR IS FOLLOWED. This was a hundred with nothing
    // after it: the hundred-and-first task was unreachable from the list, and
    // the foot said only that more existed. `usePagedItems` asks for the next
    // page on "Load more".
    params.limit = LIST_PAGE;
  }

  // THE SORT IS OMITTED where nobody asked for one, so the engine's own
  // default applies — the manual order inside a project and the most recently
  // touched across the company, which are two different right answers and
  // neither is something a client should hard-code. A reader who chose that
  // default over a view's own sort deletes the key the view spread in, which
  // is what [EXPLICIT_NONE] is for.
  if (order) params.sort = order;
  else delete params.sort;
  return params;
}

/**
 * How many rows one page of a list or a table carries.
 *
 * A HUNDRED, because a page is what a reader scans before deciding to narrow:
 * past a hundred rows the next move is a filter, not a scroll, and the engine
 * reads a page by keyset so a smaller one costs a round trip per screenful.
 */
export const LIST_PAGE = 100;

/**
 * How many rows one page of a calendar or a timeline carries.
 *
 * FIVE TIMES A LIST'S, because each row is one chip or one bar rather than a
 * line of text, and both shapes derive their drawing from the rows present —
 * a month or a date axis cut every hundred rows would redraw on every page.
 */
export const SPREAD_PAGE = 500;

/**
 * How many cards a board lane carries before its "N more".
 *
 * FIFTY: a lane is read top-down to its first screenful, and a column of
 * fifty cards is already three screens tall; its count is over the whole set
 * and the rest is a link to the list narrowed to that lane.
 */
export const BOARD_LANE_ROWS = 50;

/**
 * The opt-in row facts a board card draws (`fields=`), as the wire spells
 * them. See [buildItemsParams]'s board branch for why they are opt-in.
 */
export const CARD_FIELDS = "tags,dependents_count,open_asks,spend";

/**
 * Where a board column's overflow lands: the same rows as a list.
 *
 * `shape`, NEVER `view`. The two are different keys now — a view is the saved
 * QUERY and the shape is how it is drawn — and writing `view=list` here threw
 * away whichever saved view the reader was on, so following "52 more" out of a
 * saved board landed them on the container's default filters with the column
 * narrowing applied to the wrong set.
 */
export function filterPatchForGroup(axis: string, key: string): Record<string, string> {
  // AND THE UNSET COLUMN'S KEY IS `""`, which the patch carries as a value
  // rather than as a deletion — see [TrackerFilters.group]. `patchedHref`
  // deletes on `null` for exactly this: written as "clears the key", the
  // "Unassigned" column's own overflow link loaded the whole board.
  return { shape: "list", group_by: axis, group: key };
}

// ---------------------------------------------------------------------------
// The filter chips
// ---------------------------------------------------------------------------

/**
 * One narrowing the reader applied, as the chip that says so and takes it off.
 *
 * WHY CHIPS AT ALL. The bar carried a control per field — a search box and five
 * selects, each drawn whether or not it was set — so eleven controls stood
 * between the reader and the rows, the two that were ON looked exactly like the
 * nine that were not, and a shape that hid a picker (the calendar has no
 * Group by) moved every control beside it. A chip is drawn only where a filter
 * is applied, so the bar is empty on an unfiltered board and says the whole
 * narrowing in one line on a filtered one.
 *
 * `param` IS THE URL KEY, which is what makes a chip removable without a table
 * of removers beside this one: the screen clears the key the chip names.
 */
export interface FilterChipSpec {
  /** The URL key this chip stands for, and what taking it off clears. */
  param: string;
  /** The field's own name — the whole chip on a switch, which has no value. */
  label: string;
  /** The relation, where there is one to state. */
  verb?: string;
  /** What it was set to, in the company's own words. */
  value?: string;
  /** The seat the value names, by handle, for its face; "" for nobody. */
  seat?: string;
  /**
   * Why this shape does not apply it, where it does not: a board draws every
   * column, and a calendar's window is its own `due`. The narrowing stays in
   * the address, so the shape that does apply it still has it, and the chip
   * says it is set aside here rather than claiming a narrowing nothing sent.
   */
  inert?: string;
}

/**
 * Every applied filter, in one order, as the chips a screen draws.
 *
 * PURE, over values, for the reason this file's own preamble gives: a rule that
 * can only be exercised by rendering a screen is a rule nobody re-measures, and
 * every judgement here has a wrong form that reads as a different fact — a chip
 * saying `ada-okonkwo` where the company says Ada Okonkwo, or `in_progress`
 * where the team says Doing.
 *
 * THE SCOPE IS NOT A CHIP. Open / Closed / All is a three-valued switch that is
 * always set to something, drawn in the bar beside these: as a chip it would
 * either be permanently present (a chip that cannot be removed is not a chip)
 * or absent on its default, which hides the one segment that decides whether
 * finished work is on screen at all.
 */
export function filterChips(
  f: TrackerFilters,
  ctx: LabelContext = {},
  shape?: Shape,
): FilterChipSpec[] {
  const out: FilterChipSpec[] = [];
  if (f.q) out.push({ param: "q", label: "Text", verb: "contains", value: f.q });
  if (f.status) {
    out.push({
      param: "status",
      label: "Status",
      verb: "is",
      value: statusLabel(f.status, ctx.statuses),
    });
  }
  if (f.type)
    out.push({ param: "type", label: "Type", verb: "is", value: typeName(f.type, ctx.types) });
  if (f.priority) {
    const read = readPriorityFilter(f.priority);
    out.push({
      param: "priority",
      label: "Priority",
      verb: PRIORITY_VERB[read.op],
      value: read.values.map(humanize).join(", "),
    });
  }
  if (f.assignee) {
    out.push({
      param: "assignee",
      label: "Assignee",
      verb: "is",
      // UNASSIGNED IS A VALUE the grammar spells `none`, and it is the one a
      // lead opens a board to ask for — printed raw it reads as a filter that
      // failed to resolve somebody's name.
      value: f.assignee === "none" ? "Unassigned" : (ctx.seatName?.(f.assignee) ?? f.assignee),
      seat: f.assignee === "none" ? "" : f.assignee,
    });
  }
  if (f.tag) {
    const read = readTagFilter(f.tag);
    out.push({
      param: "tag",
      // "Labels", as the Filter menu and every other surface names the field.
      label: "Labels",
      verb: tagVerb(read),
      value: read.tags
        .map((slug) => ctx.tags?.find((t) => t.slug === slug)?.label ?? slug)
        .join(", "),
    });
  }
  if (f.unit) {
    out.push({
      param: "unit",
      label: "Unit",
      verb: "is",
      // WHATEVER THE ADDRESS HOLDS, which on a company that gave its units
      // ids is a key rather than a word — see [axisLabel]'s unit arm for why
      // this client cannot turn one into a name on its own, and why the chip
      // says the key rather than inventing one.
      value: axisLabel("unit", f.unit, ctx),
    });
  }
  if (f.due) {
    out.push({
      param: "due",
      label: "Due",
      verb: "is",
      value: dueFilterLabel(f.due),
      // [buildItemsParams] spends the one `due` on the calendar's own window.
      ...(shape === "calendar" ? { inert: "not on the calendar" } : {}),
    });
  }
  for (const { param, label } of DATE_FILTERS) {
    if (f[param]) {
      out.push({ param, label, verb: "is", value: dateFilterLabel(param, f[param]) });
    }
  }
  if (f.group !== undefined) {
    // THE COLUMN A BOARD WAS NARROWED TO, named by its own axis — the same
    // resolver the column head uses, so the chip and the heading it came from
    // say the same word. Including the UNSET one: `axisLabel` names an empty
    // key per axis ("Unassigned", "Untagged"), which is the whole reason it
    // takes the key rather than the group.
    out.push({
      param: "group",
      label: axisName(f.groupBy) || "Column",
      verb: "is",
      value: axisLabel(f.groupBy, f.group, ctx),
      // A BOARD DRAWS EVERY COLUMN and a calendar draws none, so neither
      // sends a narrowing to one ([setGrouping]).
      ...(shape === "board"
        ? { inert: "not on a board" }
        : shape === "calendar"
          ? { inert: "not on the calendar" }
          : {}),
    });
  }
  // THE SWITCHES LAST, because they have no value to read: a chip that is only
  // a field name is a different shape from one that is a sentence, and mixing
  // the two through the row makes the row look ragged rather than ordered.
  if (f.blocked) out.push({ param: "blocked", label: "Blocked" });
  if (f.removed) out.push({ param: "removed", label: "Removed items" });
  // THE COMPANY'S OWN FIELDS, LAST AND IN THE ADDRESS'S OWN ORDER. Named from
  // the catalogue where it has arrived and from the SLUG where it has not —
  // which is a value a reader can still act on, rather than a chip that says
  // nothing while a second read is in flight.
  for (const [param, value] of Object.entries(f.fields)) {
    const slug = param.slice("f.".length);
    const def = ctx.fields?.find((d) => d.slug === slug || d.id === slug);
    out.push({ param, label: def?.name || slug, verb: "is", value: fieldFilterValue(value) });
  }
  return out;
}

// ---------------------------------------------------------------------------
// The two filters with an operator
// ---------------------------------------------------------------------------

/**
 * How a priority filter compares: equal to one step, anything but one step,
 * or that step and everything above it.
 *
 * THE WIRE HAS ONE SPELLING FOR ALL THREE, a list of priorities
 * (`internal/worklet/query.go` `parsePriorities`), so the operator is the
 * CLIENT's and it is EXPANDED on the way out: `≥ normal` is
 * `priority=normal,high,urgent`, and `is not low` is every other step. The
 * grammar gains no operator and a saved view carrying either stays a plain
 * list any other reader can run. The address holds the list too, and
 * [readPriorityFilter] reads the operator back off its shape, so a pasted
 * link and a chip agree.
 */
export type PriorityOp = "is" | "not" | "atleast";

/** The operators in the order the Filter menu offers them, with their words. */
export const PRIORITY_OPS: readonly { value: PriorityOp; label: string }[] = [
  { value: "is", label: "is" },
  { value: "not", label: "is not" },
  { value: "atleast", label: "≥" },
];

/** What a chip calls each operator. */
const PRIORITY_VERB: Record<PriorityOp, string> = { is: "is", not: "is not", atleast: "≥" };

/** A priority filter as the list the wire takes. */
export function priorityFilter(op: PriorityOp, value: string): string {
  const at = PRIORITIES.indexOf(value as (typeof PRIORITIES)[number]);
  if (at < 0) return value;
  if (op === "not") return PRIORITIES.filter((p) => p !== value).join(",");
  if (op === "atleast") return PRIORITIES.slice(at).join(",");
  return value;
}

/**
 * A priority list read back as the operator that wrote it.
 *
 * IN THE ORDER A READER WOULD SAY IT: one step is "is"; a run from a step to
 * the top is "≥" (so `≥ low` beats "is not none", which is the same set); the
 * scale minus one step is "is not"; anything else — written by hand or by a
 * seat — is "is" over the list as given, which says exactly what it holds.
 */
export function readPriorityFilter(csv: string): { op: PriorityOp; values: string[] } {
  const values = csv
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
  const set = new Set(values);
  const known = values.every((v) => (PRIORITIES as readonly string[]).includes(v));
  if (values.length === 1 || !known) return { op: "is", values };
  const from = PRIORITIES.findIndex((p) => set.has(p));
  const run = PRIORITIES.slice(from);
  if (from > 0 && run.length === set.size && run.every((p) => set.has(p))) {
    return { op: "atleast", values: [PRIORITIES[from]!] };
  }
  const missing = PRIORITIES.filter((p) => !set.has(p));
  if (missing.length === 1 && set.size === PRIORITIES.length - 1) {
    return { op: "not", values: missing };
  }
  return { op: "is", values };
}

/**
 * How a tag filter matches: any of the tags, all of them, or none of them —
 * the grammar's own three modes (`any:`, `all:`, `none:`), spelled here as
 * the engine spells them.
 */
export type TagMode = "any" | "all" | "none";

export const TAG_MODES: readonly { value: TagMode; label: string }[] = [
  { value: "any", label: "any of" },
  { value: "all", label: "all of" },
  { value: "none", label: "not" },
];

/**
 * A tag filter as the grammar takes it.
 *
 * `any` IS WRITTEN BARE, because it is the engine's own default mode and a
 * bare list is what every address and saved view already holds: prefixing
 * it would make two spellings of one filter, and a chip or a gate comparing
 * them would see two.
 */
export function tagFilter(mode: TagMode, tags: string[]): string {
  const list = tags.filter(Boolean).join(",");
  if (!list) return "";
  return mode === "any" ? list : `${mode}:${list}`;
}

/** A tag filter read back into its mode and tags. */
export function readTagFilter(value: string): { mode: TagMode; tags: string[] } {
  const [head, rest] = value.includes(":") ? value.split(/:(.*)/s, 2) : ["", value];
  const mode: TagMode = head === "all" || head === "none" || head === "any" ? head : "any";
  const body = head === mode ? (rest ?? "") : value;
  return {
    mode,
    tags: body
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean),
  };
}

/** What a tag chip's verb says: one tag reads as "is", several name the mode. */
function tagVerb({ mode, tags }: { mode: TagMode; tags: string[] }): string {
  if (mode === "none") return "not";
  if (tags.length === 1) return "is";
  return mode === "all" ? "all of" : "any of";
}

/**
 * The due filters a person is offered, which are the ENGINE'S OWN ALIASES.
 *
 * Every value here is one `internal/worklet/dates.go` expands itself
 * (`DateAlias`, plus `overdue`, which carries an open-status condition with
 * it), so the control cannot compose a window the engine resolves differently
 * from the word on the chip. A comparison this list does not offer —
 * `gte:2026-01-01`, `range:sow..eom` — is still legal on the address and in a
 * saved view, and the chip prints it back verbatim rather than re-wording it.
 *
 * THERE IS NO "no due date". The grammar has no `due=null`: `due` compiles to
 * a comparison against a column, and `due_at IS NULL` is not one. Offering it
 * would mean offering a filter that is refused.
 */
export const DUE_FILTERS: { value: string; label: string }[] = [
  { value: "overdue", label: "Overdue" },
  { value: "earlier", label: "Before today" },
  { value: "thisweek", label: "This week" },
  { value: "next7", label: "Next 7 days" },
  { value: "thismonth", label: "This month" },
  { value: "last7", label: "Last 7 days" },
  { value: "lastmonth", label: "Last month" },
];

/**
 * The three other dates a person narrows by, each with the engine's aliases
 * that ask a question of that date (`internal/worklet/dates.go` expands every
 * one on every date key): work not yet started, filed lately, left alone.
 *
 * NOT `overdue`, which is the due date's alone: it carries an open-status
 * condition with it, and "started late" is not a question that sentence asks.
 */
export const DATE_FILTERS: readonly {
  param: "start" | "created" | "updated";
  label: string;
  options: readonly { value: string; label: string }[];
}[] = [
  {
    param: "start",
    label: "Start",
    options: [
      { value: "earlier", label: "Before today" },
      { value: "thisweek", label: "This week" },
      { value: "next7", label: "Next 7 days" },
      { value: "thismonth", label: "This month" },
    ],
  },
  {
    param: "created",
    label: "Created",
    options: [
      { value: "last7", label: "Last 7 days" },
      { value: "thisweek", label: "This week" },
      { value: "thismonth", label: "This month" },
      { value: "lastmonth", label: "Last month" },
    ],
  },
  {
    param: "updated",
    label: "Updated",
    options: [
      { value: "last7", label: "Last 7 days" },
      { value: "thisweek", label: "This week" },
      { value: "earlier", label: "Before today" },
      { value: "lastmonth", label: "Last month" },
    ],
  },
];

/** What one of [DATE_FILTERS] reads as, or the value itself for one written by hand. */
export function dateFilterLabel(param: string, value: string): string {
  const def = DATE_FILTERS.find((d) => d.param === param);
  return def?.options.find((o) => o.value === value)?.label ?? value;
}

/** What a due filter reads as, or the value itself for one written by hand. */
export function dueFilterLabel(value: string): string {
  const day = dayOfRange(value);
  if (day) return `on ${dayLabel(day)}`;
  return DUE_FILTERS.find((d) => d.value === value)?.label ?? value;
}

/**
 * One of the company's days, as the `due` filter that selects exactly it.
 *
 * TWO BARE DATES, which the engine reads on the COMPANY's clock: the calendar
 * buckets a task into its company day ([dayKey]), the day its due date names,
 * so the list a cell's "+N more" opens is cut on the same calendar as the
 * cell. Half-open, like every range the grammar takes.
 */
export function dayRange(day: string): string {
  const at = civilAt(day);
  if (at === null) return "";
  return `range:${day}..${civilKey(at + 86_400_000)}`;
}

/** The company day a [dayRange] filter selects, or "" for any other value. */
export function dayOfRange(value: string): string {
  const m = /^range:(\d{4}-\d{2}-\d{2})\.\.(\d{4}-\d{2}-\d{2})$/.exec(value);
  if (!m) return "";
  return dayRange(m[1]!) === value ? m[1]! : "";
}

/**
 * What a custom-field filter reads as, WITHOUT parsing the grammar.
 *
 * The engine's spelling is `<op>:<value>` with the field's own natural
 * comparison for a bare value, and the two forms a chip has to separate are
 * `null` / `not_null` — which are questions about the ROW rather than about a
 * value, and read as "nothing" and "anything" printed raw. Everything else is
 * shown as the reader wrote it: a chip that re-worded `range:3..8` would be a
 * second copy of a table the engine refuses against, and one wrong word there
 * is a filter that matches nothing while the chip claims otherwise.
 */
function fieldFilterValue(value: string): string {
  if (value === "null") return "not set";
  if (value === "not_null") return "set";
  return value;
}

// ---------------------------------------------------------------------------
// Rows
// ---------------------------------------------------------------------------

/**
 * EVERY ROW ON SCREEN, grouped or flat.
 *
 * A grouped answer carries NO flat `items` by construction — `groups` replaces
 * them, because returning both would be the same rows twice — so everything
 * derived from `items` alone reported a fully populated board as empty: the
 * header read 0 shown, 0 in progress, 0 blocked, and the panel at the foot of
 * the screen drew "No work has been filed yet" underneath the board's own
 * columns.
 *
 * The top-level rows are enough and subgroup rows are deliberately NOT added:
 * a subgroup's rows are a slice of its own column's, so folding them in would
 * count the same task twice.
 */
export function shownRows(items: WorkSummary[], groups: WorkGroup[]): WorkSummary[] {
  if (groups.length === 0) return items;
  return groups.flatMap((group) => group.rows);
}

/**
 * EVERY ROW IN THE ORDER IT IS DRAWN — what `[` and `]` walk.
 *
 * It walked `items`, which a grouped answer does not carry, so on a board and
 * on every grouped list the peek's stepper had nothing to step through and the
 * two keys did nothing at all. The drawing order is the board read left to
 * right and each lane top to bottom, and a band with sub-bands is drawn
 * through its sub-bands — the same order the engine's `around=` places a task
 * in, so a peek and a task page count the same "3 of 18".
 *
 * `hidden` is the lanes a reader put away (`hide=`): a lane that is not on
 * screen is not stepped through.
 */
export function drawnRows(
  items: WorkSummary[],
  groups: WorkGroup[],
  hidden: ReadonlySet<string> = new Set(),
): WorkSummary[] {
  if (groups.length === 0) return items;
  const out: WorkSummary[] = [];
  const seen = new Set<string>();
  for (const group of groups) {
    if (hidden.has(group.key)) continue;
    const rows = group.subgroups?.length ? group.subgroups.flatMap((sub) => sub.rows) : group.rows;
    for (const row of rows) {
      // A LABEL BOARD DRAWS ONE TASK IN EVERY COLUMN IT IS TAGGED INTO, and the
      // stepper visits it where it is first drawn — the engine's own rule for
      // `around=` — rather than twice.
      if (seen.has(row.id)) continue;
      seen.add(row.id);
      out.push(row);
    }
  }
  return out;
}

/**
 * The lanes of a board that hold FINISHED work, by key — where a lane's
 * "N more" under the Recent scope is this week's, not the company's.
 *
 * ON THE TWO STATUS AXES ONLY, from [STATUSES]' own groups: on any other axis a
 * lane mixes finished and open work and no lane is the finished one.
 */
export function finishedLanes(axis: string): Set<string> {
  if (axis === "status") {
    return new Set(
      STATUSES.filter((s) => s.group === "done" || s.group === "closed").map((s) => s.value),
    );
  }
  if (axis === "status_group") return new Set(["done", "closed"]);
  return new Set();
}

/**
 * The lanes a reader put away, off `hide=`.
 *
 * KEYS, comma separated, and the UNSET lane — whose key is the empty string —
 * is spelled `-`, the same stand-in the lanes already use as a React key: a
 * list of empty strings is a list nobody can read back.
 */
export function hiddenLanes(value: string): Set<string> {
  const out = new Set<string>();
  for (const part of value.split(",")) {
    if (!part) continue;
    out.add(part === UNSET_LANE ? "" : part);
  }
  return out;
}

/** How `hide=` spells the lane holding the rows with no value on its axis. */
export const UNSET_LANE = "-";

/** `hide=` written back from a set of lane keys, in the order given. */
export function hideParam(keys: Iterable<string>): string {
  return [...keys].map((key) => (key === "" ? UNSET_LANE : key)).join(",");
}

/**
 * The list a task was opened from, as the one query key a task page carries.
 *
 * `list=` HOLDS THE QUESTION, never the rows: the task page asks the engine the
 * same question with `around=<key>` and is told where the task sits in the
 * WHOLE answer — "3 of 18", and the keys either side — rather than in whichever
 * page the list had loaded. What paging is (`limit`, `cursor`, `group_limit`)
 * and what the card draws (`fields`) are left out, because they are about the
 * list's drawing and not about which tasks are in it.
 */
export function listParam(params: Record<string, unknown>): string {
  const out = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (LIST_DRAWING_KEYS.has(key) || value === undefined || value === null) continue;
    out.set(key, String(value));
  }
  return out.toString();
}

/**
 * The query on screen as a saved view's `params`: the grammar's own keys, as
 * strings, for `save_work_view`.
 *
 * WITHOUT THE CONTAINER, which the view is saved ON rather than with, and
 * without what is about drawing one page of it ([LIST_DRAWING_KEYS]). A
 * CALENDAR'S WINDOW AND ORDER are its own axis rather than a narrowing
 * somebody chose — [buildItemsParams] writes both from the month on screen —
 * so a calendar view saves neither, or it would open on that month for ever.
 */
export function viewQuery(params: Record<string, unknown>, shape: Shape): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(params)) {
    if (key === "container" || LIST_DRAWING_KEYS.has(key)) continue;
    if (shape === "calendar" && (key === "due" || key === "sort")) continue;
    if (value === undefined || value === null) continue;
    out[key] = String(value);
  }
  return out;
}

/** The keys of a list's query that are about drawing it, not about what is in it. */
const LIST_DRAWING_KEYS = new Set(["limit", "cursor", "group_limit", "fields"]);

/**
 * A task page's `around=` question, from the `list=` it was opened with — or
 * null where it carries none.
 *
 * ONE ROW AND ONE CARD PER LANE, because the answer this page reads is the
 * `around` block and nothing else: the engine places the task over the whole
 * drawing order whatever the page size (`internal/worklet/around.go`), so a
 * full page of rows would be a board's worth of bytes for three numbers.
 */
export function aroundParams(list: string, key: string): Record<string, unknown> | null {
  if (!list || !key) return null;
  const out: Record<string, unknown> = {};
  for (const [name, value] of new URLSearchParams(list)) {
    if (!LIST_DRAWING_KEYS.has(name)) out[name] = value;
  }
  if (!out.container) return null;
  out.around = key;
  if (out.group_by) out.group_limit = 1;
  else out.limit = 1;
  return out;
}

/**
 * The project filter's options: the COMPANY's own listing, falling back to
 * whatever is on the page.
 *
 * The listing is the honest set — a filter built from the rows can only offer
 * the projects that happen to be on them, so a board already narrowed to one
 * offered exactly one choice and no way back. The fallback is not decoration:
 * the listing is a separate poll, and a filter that empties while it is in
 * flight is a control that flickers every time the board is re-read.
 */
export function projectKeys(listed: WorkProjectRow[] | undefined, shown: WorkSummary[]): string[] {
  if (listed && listed.length > 0) return listed.map((p) => p.key);
  const keys = new Set<string>();
  for (const item of shown) keys.add(item.project);
  return [...keys].sort();
}

/** The engine's own count against what is on screen. */
export function totalHint(hint: number, shown: number, capped?: boolean): string {
  if (hint <= 0) return "";
  // THE ENGINE SAYS WHETHER IT COUNTED THAT FAR, and the threshold is not
  // repeated here: comparing the hint against a ceiling of our own was a
  // second copy of the engine's, wrong at exactly one value — a set of
  // exactly ten thousand is EXACT and read as "10000+".
  if (capped) return `of ${hint}+ matching`;
  // SILENT WHEN IT ADDS NOTHING. "15 items of 15 matching" states one
  // number twice; the hint exists to say there is MORE than what is on
  // screen, and when there is not, the row count already said it.
  if (hint <= shown) return "";
  return `of ${hint} matching`;
}

/**
 * What a paged list says beside its "Load more": how many rows are loaded, out
 * of how many match.
 *
 * THE ENGINE'S COUNT, capped where it said so — `10000+` rather than a number
 * it stopped counting at — and just the loaded figure where the hint is no
 * larger, because "100 of 100" states one number twice and a cursor can still
 * be outstanding over a count the engine could not finish.
 */
export function loadedOf(loaded: number, hint: number, capped?: boolean): string {
  const count = loaded.toLocaleString();
  if (capped) return `${count} of ${hint.toLocaleString()}+ loaded`;
  if (hint > loaded) return `${count} of ${hint.toLocaleString()} loaded`;
  return `${count} loaded`;
}

/**
 * WHAT THE COUNT IS A COUNT OF, and the one shape where that is not obvious.
 *
 * Four shapes draw this indicator in the same corner of the same bar, in the
 * same words, over the same question: how many items match the filters you set.
 * The calendar does not. [buildItemsParams] bounds its fetch to the days the
 * grid draws, and `internal/worklet/read.go` compiles that to `due_at IS NOT
 * NULL AND due_at >= ? AND due_at < ?` — so the same filters answered "6 items"
 * beside a list saying "17", with eleven tasks gone and nothing on screen saying
 * where. A number that means two things in one place is worse than no number: a
 * reader compares the two and concludes work disappeared.
 *
 * AND [totalHint] CANNOT COVER IT, which is why this is a second helper rather
 * than a wider one. The engine's `total_hint` is counted over the same predicate
 * as the rows (`countHint`, same `where`, same transaction), so on a windowed
 * answer it EQUALS the row count and `totalHint` correctly falls silent. It says
 * "there is more of what you asked for"; this says "you asked for less than you
 * think".
 *
 * DERIVED FROM THE PARAMS THAT WERE SENT, never from the shape. Which shapes
 * narrow is written in exactly one place, and a second copy of that list here is
 * a copy that stops matching — the day another shape bounds its own axis this
 * sentence goes quietly wrong again, in precisely the way it is being fixed for.
 * It also makes a SAVED view's own `due=range:` window say the same thing on a
 * list, which is true there too.
 *
 * It UNDER-states rather than over-states where it cannot tell: the engine's
 * date aliases (`due=thismonth`) resolve to a range server-side, and that table
 * belongs to `internal/worklet/dates.go`, and a copy of it here is the drift
 * `internal/clientsource` exists to catch. A view carrying one gets the plain
 * count, which is vague rather than wrong.
 */
export function countedLabel(
  shown: number,
  params: Record<string, unknown>,
  scope?: string,
): string {
  const due = typeof params.due === "string" ? params.due : "";
  if (due.startsWith("range:")) return `${plural(shown, "item")} due in this window`;
  // THE SCOPE IT COUNTED, in the Show picker's own word — "25 in Recent" —
  // where a screen says which one it is on. "25 items" sat one row under a
  // project's "Items 19", which counts OPEN tasks: two numbers both called
  // items, a row apart, that disagree.
  return scope ? `${shown.toLocaleString()} in ${scope}` : plural(shown, "item");
}

/**
 * THE END OF A LIST, SAID — and "" where it would be a reassurance.
 *
 * # What it separates
 *
 * A list that has reached its end and a list that was cut off end the same
 * way: rows, then page ground. [totalHint] is deliberately silent once
 * everything matching is on screen, and a page's own cursor is invisible — so
 * the reader of a hundred rows cannot tell whether the hundred-and-first
 * exists. This is the sentence that says it does not.
 *
 * # Why it is not the reassurance [pageNote] refuses
 *
 * `pageNote`'s rule — "a note that always drew would put 'and that is all of
 * them' under every healthy card in the product" — is about a CARD in a
 * column of cards, where the note is one of twenty and nobody reads the
 * twentieth. This is the foot of the page's own subject, drawn once, where the
 * question "is that everything?" is the reason somebody scrolled. It is silent
 * on an empty list (the empty state is the answer there) and on an incomplete
 * one (the count in the bar already says there is more).
 *
 * # It never says what a filter hides
 *
 * The design's own sentence was "Two items match. Widen the filters, or clear
 * them, to see the other six" — and "the other six" is a count over the
 * UNFILTERED set, which no answer carries: `total_hint` is `countHint` over
 * the SAME predicate as the rows (`internal/worklet/read.go`), so it counts
 * what matched and never what was excluded. Stating it would mean a second
 * query at a second instant, printing a difference nobody wrote. So the
 * narrowed form says only that these are the ones that match.
 */
export function endNote(args: {
  shown: number;
  /** The answer's `total_hint`. */
  hint: number;
  /** The answer's `total_capped` — a count that stopped rather than finished. */
  capped?: boolean;
  /** The answer's `next_cursor`: a page with one is not the end of anything. */
  cursor?: string;
  /** Whether a narrowing is on, which is the only thing that changes the noun. */
  narrowed: boolean;
}): string {
  if (args.shown <= 0 || args.cursor || args.capped || args.hint > args.shown) return "";
  const count = plural(args.shown, "item");
  // "1 item matches" / "2 items match": the verb agrees with the count, which
  // a single spelling gets wrong at exactly the number a sparse company has.
  return args.narrowed
    ? `That is all of it · ${count} match${args.shown === 1 ? "es" : ""}`
    : `That is all of it · ${count}`;
}

/**
 * The month the calendar draws, and a fallback for anything that is not one.
 *
 * `month=` is a URL parameter, so it is whatever the address bar holds — and
 * [calendarWeeks] over an unparseable one returns NO WEEKS AT ALL: `Number`
 * gives `NaN`, `??` does not catch `NaN`, the cell count is `NaN` and the loop
 * never runs. An empty grid then takes [buildItemsParams] down the calendar
 * branch with no range, which is the one state that branch must never be in. A
 * mangled month is a bad address, not a company whose work has no dates.
 */
export function monthOrNow(month: string, todayKey: string): string {
  return /^\d{4}-(0[1-9]|1[0-2])$/.test(month) ? month : todayKey.slice(0, 7);
}

/**
 * A count over one PAGE of an answer, and whether that page is the whole of it.
 *
 * `Card.Header count=` renders through the design system's `Count`, which prints
 * its value verbatim and carries no scope of its own — so a caller handing it
 * `records.length` over a read IT capped draws a number a reader takes for a
 * total. The tracker's activity strip asked the engine for twenty commits and
 * drew "20" whether the company had made twenty changes or twenty thousand.
 *
 * THE SECOND ARGUMENT IS REQUIRED, and that is the whole of the rule.
 * `FacetRail` made "over what is loaded or over what exists" a required prop
 * rather than a caption somebody remembers, for exactly this hazard. A header
 * count is the same number in a different slot; an optional flag here would be a
 * rule nobody fills in, which is the state it was already in.
 *
 * `+` RATHER THAN A WORD, because this product already spells "at least this
 * many" that way: [totalHint] renders the tracker's own capped total as `of
 * 10000+ matching`. A second spelling would make one screen's `20+` and
 * another's `20 (more)` read as two different facts.
 */
export function pageCount(shown: number, more: boolean): string {
  return more ? `${shown.toLocaleString()}+` : shown.toLocaleString();
}

/**
 * What a capped page says for itself, and "" when it is the whole set.
 *
 * EMPTY RATHER THAN A REASSURANCE. A note that always drew would put "and that
 * is all of them" under every healthy card in the product, which is how the one
 * case that matters arrives as a changed word nobody reads.
 *
 * The caller passes it on to a `subtitle`, which must be `undefined` and never
 * `""`: the empty string still renders the subtitle's own element.
 */
export function pageNote(shown: number, more: boolean, one: string, many?: string): string {
  return more ? `The newest ${plural(shown, one, many)}; there are more.` : "";
}

/**
 * The three segments, and NONE OF THEM IS THE EMPTY STRING.
 *
 * "Everything" used to be spelled `""`, and a scope is a URL key: the router's
 * own writer deletes a key set to the empty string (`Navigator.filter`), so
 * choosing All wrote nothing, the parameter read back as its fallback — the
 * view's own seeded scope, `open` on almost every container — and the segment
 * snapped back to Open on the next render. The one segment whose whole job is
 * to show finished work could not be selected at all. A zero value has to be
 * meaningful or the type must refuse it; here it could not be meaningful, so
 * the value has a name.
 */
export const SCOPES = ["open", "recent", "closed", "all"] as const;
export type Scope = (typeof SCOPES)[number];

/**
 * WHERE THE RECENT SEGMENT'S WINDOW STARTS: the start of this week on the
 * COMPANY's clock, as the grammar's own date token.
 *
 * A TOKEN RATHER THAN A DATE, so the engine resolves it: `closed_since` goes
 * through the same calendar every `due=` bound does (`internal/worklet/dates.go`),
 * which is what makes "this week" the week the `due:bucket` bands and the Done
 * lane's "N more this week" mean. A date computed here would be the browser's
 * week, and a reader in another zone than the company would see a Done lane
 * that started a day early or late.
 */
export const RECENT_SINCE = "sow";

/**
 * WHICH STATUS GROUPS EACH SEGMENT ADMITS, as the wire spells it.
 *
 * ONE SPELLING FOR BOTH READERS OF IT. [buildItemsParams] writes this key and
 * [scopeOf] reads it back off a saved view — two places that must agree about
 * exactly the same fact, and they already held two copies of the two strings.
 * A mismatch is silent: a segment that writes a group nothing reads back snaps
 * the control to the wrong value over a query that is narrowing correctly.
 *
 * The lanes a board draws were a third reader until the ENGINE started padding
 * a closed axis to what its own predicate admits — the same narrowing, derived
 * from the predicate itself rather than from a copy of it.
 *
 * `all` IS THE EMPTY STRING here and only here: it is the absence of the key
 * rather than a fourth value, which is what [buildItemsParams] deletes and what
 * makes every group admitted.
 */
export const SCOPE_GROUPS: Record<Scope, string> = {
  open: "not_started,active",
  // RECENT NAMES NO GROUP: it is every open task plus what finished since the
  // start of the week, which is `closed_since` rather than a group — the
  // engine answers open work and recently finished work as one predicate, so
  // no status group can express it.
  recent: "",
  closed: "done,closed",
  all: "",
};

/**
 * WHICH SEGMENT A `scope=` OFF THE ADDRESS ACTUALLY IS.
 *
 * A URL key is whatever the address bar holds, and [buildItemsParams] already
 * reads anything the three do not name as `all` — it is the else-branch of one
 * switch. Every other reader of the segment needs the same answer: the control
 * that draws it, the padding that narrows a board's lanes with it, and the
 * empty state that names it. Spelled per reader, a hand-edited `?scope=opne`
 * drew an unset switch over a query showing every closed task, which is the one
 * combination this segment exists to make impossible.
 */
export function asScope(value: string): Scope {
  return SCOPES.includes(value as Scope) ? (value as Scope) : "all";
}

/**
 * A view's own params mapped back onto the four segments.
 *
 * `closed_since` FIRST, because it is the one segment a status group cannot
 * spell: a view saved from the Recent segment carries no `status_group` at
 * all, and read through [scopeOf] alone it came back as All — the segment
 * that also shows every task finished last year.
 */
export function scopeOfParams(view: Record<string, unknown> | undefined): Scope {
  if (typeof view?.closed_since === "string" && view.closed_since.trim()) return "recent";
  return scopeOf(typeof view?.status_group === "string" ? view.status_group : undefined);
}

/** A view's `status_group` mapped back onto the segments a group can spell. */
export function scopeOf(group: string | undefined): Scope {
  if (group === SCOPE_GROUPS.open) return "open";
  if (group === SCOPE_GROUPS.closed) return "closed";
  return "all";
}

/**
 * The segment a view OPENS on, which is the other half of that round trip.
 *
 * TWO DIFFERENT ABSENCES land on the same segment for different reasons. A
 * view naming no `status_group` at all is not a view asking for everything —
 * the tracker opens on unfinished work — so it seeds `open`. A view naming a
 * group the three segments cannot express (`active` alone) seeds `open` too,
 * because [buildItemsParams] overwrites `status_group` from the segment
 * whichever one it is: there is no reading that answers such a view as saved,
 * only a choice of which wider set to show. `open` adds the rest of open work;
 * the empty segment would add every closed task as well. Both are honest —
 * the control and the query agree about which set is on screen — and `open`
 * is the one nearer to what the view's author asked for.
 *
 * EXCEPT WHERE THE VIEW ITSELF WIDENED. `show_closed` with no `status_group`
 * is a view whose author asked for finished work explicitly, and seeding
 * `open` over it writes `status_group=not_started,active`, which excludes
 * exactly the half they widened to. `recent:168h` — "and whatever finished
 * this week" — answered as open work alone; the builtin TRASH tab, which is
 * removed work whatever state it was in when it was removed, answered as the
 * removed tasks that were still open, silently hiding every removal of
 * anything already done. So a view in that shape opens on the empty segment,
 * which deletes the key and lets the view's own `show_closed` stand.
 *
 * `show_closed: "false"` is NOT that: it is an author excluding finished work
 * on purpose, so it keeps the `open` seed and the control agrees with the
 * query rather than saying "All" over a query that shows less.
 *
 * TAKES THE WHOLE PARAMS rather than the one key, because that is the
 * information the decision needs — passed `status_group` alone it could not
 * see the widening and this was not expressible at all.
 *
 * HERE RATHER THAN AT THE CALL SITE so it can be asserted over. Spelled
 * `scopeOf(group) || "open"` inside the screen, it was the one step of the
 * round trip no test could reach: deleting it left every suite green while the
 * tracker opened on every closed task the company has.
 */
export function seededScope(
  view: Record<string, string> | undefined,
  shape: Shape = LANDING_SHAPE,
): Scope {
  const group = view?.status_group;
  const scope = scopeOfParams(view);
  if (scope !== "all") return scope;
  const widened = (view?.show_closed ?? "").trim();
  if (!group && widened && widened !== "false") return "all";
  // A BOARD OPENS ON RECENT, where every other shape opens on Open. A board's
  // last lane is Done, and under Open that lane is a column the predicate
  // admits nothing into — the workflow drawn with its end cut off. Recent is
  // open work plus what finished this week, so the Done lane holds the
  // week's deliveries and says how many more there are. Only where the view
  // said nothing about finished work: a group or an explicit `show_closed`
  // is the author's choice, and the branches above have answered it.
  if (shape === "board" && !group && !widened) return "recent";
  return "open";
}

// ---------------------------------------------------------------------------
// The calendar
// ---------------------------------------------------------------------------

export interface CalendarCell {
  /** The civil `YYYY-MM-DD` this cell is, which is also its row key. */
  key: string;
  day: number;
  inMonth: boolean;
  today: boolean;
}

/** The month an instant falls in on the company's calendar, as `YYYY-MM`. */
export function monthOf(now: number, zone: string | undefined): string {
  return dayLabelIn(now, zone).slice(0, 7);
}

export function shiftMonth(month: string, by: number): string {
  const [y, m] = month.split("-").map(Number);
  return civilKey(Date.UTC(y ?? 1970, (m ?? 1) - 1 + by, 1)).slice(0, 7);
}

/**
 * A civil date spelled in the reader's language. FORMATTED IN UTC because
 * the value is a UTC midnight standing for a date, not an instant: spelled in
 * any zone west of Greenwich it would name the day before.
 */
function civilLabel(at: number, opts: DateShape): string {
  return dateTimeFormat(undefined, "UTC", opts).format(at);
}

export function monthLabel(month: string): string {
  const [y, m] = month.split("-").map(Number);
  return civilLabel(Date.UTC(y ?? 1970, (m ?? 1) - 1, 1), MONTH_YEAR);
}

const MONTH_YEAR: DateShape = Object.freeze({ month: "long", year: "numeric" });

/**
 * One cell's full date, for a reader the colour never reaches.
 *
 * THE GRID'S DISTINCTION IS A COLOUR and a colour is not available to
 * everybody: `31` in the Monday cell of April's first row is March's, and the
 * quieter ground and ink that say so reach nobody on a screen reader. A grid
 * also holds two cells with the SAME numeral — April 2031 runs 31 March to 4 May,
 * so `1` and `4` each appear twice — which is the case a label has to separate
 * and a tint cannot.
 *
 * Spelled as a CIVIL date like [calendarWeeks] rather than through
 * [fmtDate], which draws an INSTANT in the reader's zone: `2031-03-31` read as
 * UTC midnight and rendered west of Greenwich is the 30th, so the spoken label
 * would name a different day from the numeral beside it.
 */
export function dayLabel(key: string): string {
  return civilLabel(civilAt(key) ?? 0, FULL_DAY);
}

const FULL_DAY: DateShape = Object.freeze({
  weekday: "long",
  day: "numeric",
  month: "long",
  year: "numeric",
});

/** Monday first, because the engine's own relative week tokens start there. */
export const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

/**
 * The month's grid, Monday first, with the neighbouring days that fill it.
 *
 * MONDAY because `internal/worklet/dates.go` pins the week's start there: the
 * relative tokens a saved view can carry (`sow`, `eow`) mean Monday, and a
 * calendar that started on Sunday would draw "this week" across two of its own
 * rows.
 *
 * Five rows or six, as the month needs. A fixed six leaves an empty row on
 * most months, and an empty row of a calendar reads as a week in which nothing
 * is due rather than as a week that is not there.
 */
export function calendarWeeks(month: string, todayKey: string): CalendarCell[][] {
  const [y, m] = month.split("-").map(Number);
  const year = y ?? 1970;
  const index = (m ?? 1) - 1;
  // CIVIL ARITHMETIC, at UTC midnight: which weekday the 1st is and how many
  // days the month has are facts about the calendar, not about any zone —
  // see `lib/format.ts`'s [civilAt].
  const lead = (new Date(Date.UTC(year, index, 1)).getUTCDay() + 6) % 7;
  const days = new Date(Date.UTC(year, index + 1, 0)).getUTCDate();
  const cells = Math.ceil((lead + days) / 7) * 7;

  const weeks: CalendarCell[][] = [];
  for (let i = 0; i < cells; i++) {
    const at = new Date(Date.UTC(year, index, 1 - lead + i));
    const key = civilKey(at.getTime());
    if (i % 7 === 0) weeks.push([]);
    weeks[weeks.length - 1]?.push({
      key,
      day: at.getUTCDate(),
      inMonth: at.getUTCMonth() === index,
      today: key === todayKey,
    });
  }
  return weeks;
}

/**
 * The half-open range the grid covers, as the date filter spells it.
 *
 * THE GRID'S OWN BOUNDS rather than the month's, and that is the whole point:
 * the first and last rows carry days of the neighbouring months, and a query
 * bounded by the month would draw those cells permanently empty. The engine
 * resolves a bare date on the COMPANY's clock, which is the calendar the cells
 * are bucketed on ([dayKey]), so the range asks for exactly the cells drawn.
 */
export function gridRange(weeks: CalendarCell[][]): { from: string; to: string } {
  const first = weeks[0]?.[0]?.key ?? "";
  const lastRow = weeks[weeks.length - 1];
  const last = lastRow?.[lastRow.length - 1]?.key ?? "";
  const after = civilAt(last);
  return { from: first, to: after === null ? "" : civilKey(after + 86_400_000) };
}

/**
 * The company's `YYYY-MM-DD` a due date names, or empty when it is unreadable.
 *
 * THE COMPANY'S DAY, never the reader's ([companyDayOf]): a due date picked as
 * Nov 30 is stored as the company's midnight, and bucketed on the reader's
 * clock it sat in Nov 29's cell for every reader west of the company.
 */
export function dayKey(ts: string | undefined, zone: string | undefined): string {
  return companyDayOf(ts, zone);
}

/**
 * The rows of each day, ordered the way a day is read.
 *
 * ROWS WITHOUT A DUE DATE ARE DROPPED rather than bucketed under today: a
 * calendar is about when work is due, and putting undated work on the current
 * day would invent a deadline nobody set. The screen says so beneath the grid,
 * because a reader who cannot see the omission reads the month as the whole
 * backlog.
 */
export function bucketByDay(
  rows: WorkSummary[],
  zone: string | undefined,
): Map<string, WorkSummary[]> {
  const out = new Map<string, WorkSummary[]>();
  for (const row of rows) {
    const key = dayKey(row.due, zone);
    if (!key) continue;
    const day = out.get(key);
    if (day) day.push(row);
    else out.set(key, [row]);
  }
  for (const day of out.values()) {
    day.sort((a, b) => (a.due ?? "").localeCompare(b.due ?? "") || a.key.localeCompare(b.key));
  }
  return out;
}

/** How many chips a calendar cell draws before it folds the rest into a count. */
export const CALENDAR_CELL_CHIPS = 3;

/**
 * Every item in a project not yet finished: waiting and started together.
 *
 * THE ONE SUM, because the engine no longer sends it. The census used to carry
 * `open`, which folded the two into one number; it now carries `todo` and
 * `active` separately, and a surface that wants the old question — how much is
 * left — adds them here rather than each spelling the addition itself.
 */
export function unfinished(counts: WorkTaskCounts): number {
  return counts.todo + counts.active;
}

/**
 * A project's target day, `2026-12-18`, as `18 Dec 2026` in the reader's own
 * locale.
 *
 * A DAY, NOT AN INSTANT — the engine stores the target as the calendar date on
 * the company's clock — so it is a civil date ([civilLabel]): the UTC midnight
 * that starts it, spelled in UTC, which no reader's zone moves. Read through
 * [fmtDate] as an instant it renders as the 17th anywhere west of Greenwich;
 * built as the runtime's local midnight and spelled with no zone, it was the
 * 18th only while the zone the date was built in was still the one it was
 * spelled in.
 */
export function targetLabel(day: string): string {
  const [y, m, d] = day.split("-").map(Number);
  if (!y || !m || !d) return day;
  return civilLabel(Date.UTC(y, m - 1, d), TARGET_DAY);
}

const TARGET_DAY: DateShape = Object.freeze({ day: "numeric", month: "short", year: "numeric" });

/**
 * What a decision says beside its question, as the texts a reader reads with
 * it: the asker's reasoning, then each option's label and detail. ONE COPY
 * for a work item's ask and an executor's, whose `TokenScope` both read it.
 */
export function decisionTexts(decision: WorkDecision | undefined): string[] {
  if (!decision) return [];
  return [decision.rationale ?? "", ...optionTexts(decision.options)];
}

/** What options a person chooses among say, each its label then its detail. */
export function optionTexts(options: readonly WorkDecisionOption[]): string[] {
  return options.flatMap((o) => [o.label, o.detail ?? ""]);
}
