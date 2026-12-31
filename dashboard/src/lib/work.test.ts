/**
 * The tracker's derivations, and the wrong form each one has.
 *
 * Every case below is a rendering whose wrong shape reads as a DIFFERENT FACT
 * rather than as a missing one — a column headed with a blank instead of
 * "Unassigned", a filter that silently widens to the whole company, a
 * calendar that puts a task on the wrong side of midnight. None of them is
 * visible in a diff and none of them throws.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "vitest";
// THE ONE MARK, from the design system rather than re-spelled here: a test
// carrying its own copy of the glyph goes green on whatever is written.
import { EMPTY_VALUE } from "@crewlethq/ui";
import {
  movedAddress,
  SCOPES,
  STATUSES,
  STATUS_TONE,
  STATUS_SHAPE,
  statusShape,
  TYPE_ICON,
  totalHint,
  anyFilter,
  axisLabel,
  bandsOf,
  groupAxisOptions,
  secondAxisOptions,
  filterChips,
  bucketByDay,
  askedByParams,
  buildItemsParams,
  calendarWeeks,
  dayKey,
  defaultView,
  authorOf,
  changeActor,
  changeClauses,
  changeLabels,
  changeLabel,
  changeWhole,
  describeChange,
  nameAuthor,
  foldChartReapplies,
  endNote,
  LANDING_SHAPE,
  SCOPE_GROUPS,
  effectiveArrangement,
  EXPLICIT_NONE,
  describeHistory,
  fieldValueText,
  filterPatchForGroup,
  fmtMinutes,
  gridRange,
  groupLabel,
  monthOf,
  NO_FILTERS,
  projectKeys,
  scopeOf,
  scopeOfParams,
  RECENT_SINCE,
  seededScope,
  shapeOf,
  shiftMonth,
  shownRows,
  statusLabel,
  typeIcon,
  typeName,
  type LabelContext,
  type Shape,
  countedLabel,
  dayLabel,
  monthOrNow,
  pageCount,
  pageNote,
  targetLabel,
  unfinished,
  answersAddress,
  turnAddress,
  turnItem,
  labelAfterKey,
  readsBlocked,
} from "./work.ts";
import type {
  WorkActivityRecord,
  WorkChange,
  WorkFieldDef,
  WorkFieldValue,
  WorkGroup,
  WorkProjectRow,
  WorkSummary,
  WorkView,
} from "~/protocol/index.ts";

const row = (id: string, over: Partial<WorkSummary> = {}): WorkSummary => ({
  flow: null,
  id,
  key: "ENG-" + id,
  project: "ENG",
  title: id,
  type: "task",
  status: "todo",
  updated: "2031-04-16T00:00:00Z",
  version: 1,
  ...over,
});

const view = (over: Partial<WorkView> = {}): WorkView => ({
  key: "board",
  name: "Board",
  type: "board",
  container: { kind: "project", id: "ENG" },
  builtin: true,
  ...over,
});

const group = (key: string, over: Partial<WorkGroup> = {}): WorkGroup => ({
  key,
  count: 1,
  rows: [],
  ...over,
});

// ---------------------------------------------------------------------------
// Vocabulary
// ---------------------------------------------------------------------------

// A STATUS WEARS THE PROJECT'S OWN WORD. A company may rename what it calls
// each of the six, and a screen that rendered the slug shows a word the team
// does not use.
test("a status takes the project's label, then the shipped one, then itself", () => {
  expect(statusLabel("in_progress")).toBe("In progress");
  expect(
    statusLabel("in_progress", [
      { status: "in_progress", label: "Doing", group: "active", description: "" },
    ]),
  ).toBe("Doing");
  // A STATUS THIS BUILD HAS NEVER HEARD OF RENDERS AS ITSELF rather than
  // vanishing — the set is closed on the engine and open on the wire.
  expect(statusLabel("escalated")).toBe("Escalated");
});

// A TYPE IS AN ICON, and a company's own type is the neutral box rather than
// nothing: a card with no mark reads as a card whose type failed to load.
//
// THE NAMES ARE THE DESIGN SYSTEM'S — Lucide's — rather than words we chose,
// which is the point: one vocabulary means the mark a table asks for and the
// mark `NamedGlyph` draws cannot be two different ideas spelled the same.
test("every shipped type has its own icon and an unknown one falls back", () => {
  expect(typeIcon("bug")).toBe("bug");
  expect(typeIcon("milestone")).toBe("flag");
  expect(typeIcon("incident")).toBe("package");
  expect(typeIcon(undefined)).toBe("package");
});

// AND NO TWO TYPES SHARE A MARK, which is the property the table exists for
// and the one a rename can quietly break: every substitution in the port was a
// choice between drawings, so two types landing on one glyph would read as one
// type with nothing in the build to say otherwise.
test("no two work types draw the same mark", () => {
  const marks = Object.values(TYPE_ICON);
  expect([...new Set(marks)].sort()).toEqual([...marks].sort());
});

// A TYPE IS NEVER DRAWN WITH A MARK THAT READS AS A STATUS. The two sit side
// by side on a row, and `task` once opened every row with the check a
// delivered task wears, so a list of work nobody had started read as a list of
// finished work. A status is drawn in its own shapes now, and the kit glyphs
// that LOOK like one — a ring, a ring with a check — stay off every type.
test("no work type draws a mark that reads as a status", () => {
  const statusLike = new Set<string>(["circle", "circle-check"]);
  for (const [type, mark] of Object.entries(TYPE_ICON)) {
    expect(statusLike.has(mark), `${type} is drawn as ${mark}`).toBe(false);
  }
  expect(statusLike.has(typeIcon("an-unknown-type"))).toBe(false);
});

// EVERY STATUS HAS A SHAPE OF ITS OWN, so the state reads without its hue:
// in progress and in review share the active blue, and were once the same
// empty ring as to-do.
test("every status is drawn in a shape no other status uses", () => {
  const shapes = STATUSES.map((s) => STATUS_SHAPE[s.value]);
  expect(new Set(shapes).size).toBe(STATUSES.length);
  expect(STATUS_SHAPE.in_progress).toBe("half");
  expect(STATUS_SHAPE.done).toBe("check");
  expect(statusShape("a-status-from-a-newer-build")).toBe("ring");
});

test("a type takes the company's own name for it", () => {
  expect(typeName("bug")).toBe("Bug");
  expect(typeName("bug", [{ slug: "bug", name: "Defect" }])).toBe("Defect");
});

// AN UNESTIMATED TASK IS A DASH, never "0m": zero is a measurement and an
// unsized task is one nobody has sized, and those are different facts.
test("an absent estimate is a dash and a present one reads in hours", () => {
  expect(fmtMinutes(undefined)).toBe(EMPTY_VALUE);
  expect(fmtMinutes(0)).toBe(EMPTY_VALUE);
  expect(fmtMinutes(45)).toBe("45m");
  expect(fmtMinutes(90)).toBe("1h 30m");
  expect(fmtMinutes(480)).toBe("8h");
});

// ---------------------------------------------------------------------------
// Grouping
// ---------------------------------------------------------------------------

// THE EMPTY COLUMN IS NAMED, and only the client can name it: the label
// depends on what the axis MEANS, so an empty assignee is "Unassigned" and an
// empty tag is "Untagged". A blank heading leaves a column of real work
// nobody can identify.
test("an empty group key is named for its own axis", () => {
  expect(groupLabel("assignee", group(""))).toBe("Unassigned");
  expect(groupLabel("tag", group(""))).toBe("Untagged");
  expect(groupLabel("type", group(""))).toBe("No type");
});

test("a group takes the server's label when it sends one", () => {
  expect(groupLabel("type", group("f1", { label: "Severity: high" }))).toBe("Severity: high");
});

test("an assignee column shows the seat's name rather than its handle", () => {
  expect(groupLabel("assignee", group("ada"), { seatName: () => "Ada Lovelace" })).toBe(
    "Ada Lovelace",
  );
});

// ---------------------------------------------------------------------------
// Changes
// ---------------------------------------------------------------------------

const record = (over: Partial<WorkActivityRecord> = {}): WorkActivityRecord => ({
  id: "r",
  log_seq: 1,
  log_stream: "s",
  log_generation: 1,
  at: "2031-04-16T00:00:00Z",
  effective_at: "2031-04-16T00:00:00Z",
  kind: "status",
  subject_kind: "task",
  subject_id: "t",
  notified: true,
  ...over,
});

test("a feed change renders its deltas, then its excerpt, then its kind", () => {
  expect(
    describeChange(record({ fields: { status: { from: "todo", to: "in_progress" } } }), {}),
  ).toBe("Status: To do → In progress");
  expect(describeChange(record({ kind: "comment", excerpt: "rolled back" }), {})).toBe(
    "rolled back",
  );
  expect(describeChange(record({ kind: "comment_resolved" }), {})).toBe("Resolved a comment");
});

// AN EMPTY SIDE IS A DASH on either end: "Assignee:  → ada" reads as a
// rendering bug, where `Assignee: ${EMPTY_VALUE} → ada` reads as an assignment.
test("an empty side of a feed delta renders as a dash", () => {
  expect(describeChange(record({ fields: { assignee: { from: "", to: "ada" } } }), {})).toBe(
    `Assignee: ${EMPTY_VALUE} → ada`,
  );
  expect(describeChange(record({ fields: { assignee: { from: "ada", to: "" } } }), {})).toBe(
    `Assignee: ada → ${EMPTY_VALUE}`,
  );
});

// AN EXCERPT IS A CUT OF A MARKDOWN BODY, and this string is drawn in a one-line
// cell. Returned raw it printed the source: "## Understanding the work This task
// is to interview…", hashes and all.
test("a change's excerpt is the prose it renders to, not its markdown", () => {
  expect(
    describeChange(
      record({
        kind: "created",
        excerpt: "## Understanding the work\n\nInterview three **desks**.",
      }),
      {},
    ),
  ).toBe("Understanding the work Interview three desks.");
  expect(
    describeChange(record({ kind: "comment", excerpt: "see [the guide](https://x.example)" }), {}),
  ).toBe("see the guide");
});

// AND A HISTORY ENTRY DOES NOT QUOTE THE THREAD AT ALL. The excerpt of a comment
// IS the comment body, so the History tab printed the Thread tab back one
// clipped line at a time and the row never said what the change WAS. The feed
// above keeps its excerpt rung — a cross-item feed has no thread beside it — and
// this one names the kind instead.
test("a history entry says what the change was, and never quotes it", () => {
  expect(describeHistory(change({ kind: "comment", excerpt: "shipped it" }), {})).toBe("commented");
  expect(describeHistory(change({ kind: "watchers" }), {})).toBe("changed the watchers");
  // A KIND THIS BUILD HAS NEVER HEARD OF still renders as itself: a rolling
  // upgrade puts a newer peer's kinds on the wire.
  expect(describeHistory(change({ kind: "watcher_added" }), {})).toBe("watcher added");
});

// A HISTORY LINE SPEAKS THE READER'S LANGUAGE, NOT THE LOG'S.
//
// The engine stores `in_review`, a handle and a whole RFC3339 instant, while the
// same page's header chip says "In review", its assignee chip says the seat's
// name and its Due row says "Sep 19, 2026". The history was the one surface in
// the product printing the stored form, six inches under the rail printing the
// other.
test("a history entry renders every field in the reader's own vocabulary", () => {
  const ctx: LabelContext = {
    seatName: (h) => (h === "frontend-engineer" ? "Frontend Engineer" : h),
  };
  expect(
    describeHistory(
      change({
        fields: {
          status: { from: "todo", to: "in_review" },
          assignee: { from: "", to: "frontend-engineer" },
          due: { from: "", to: "2026-09-19T00:00:00Z" },
        },
      }),
      ctx,
    ),
  ).toBe(
    `Status: To do → In review, Assignee: ${EMPTY_VALUE} → Frontend Engineer, ` +
      `Due: ${EMPTY_VALUE} → Sep 19, 2026`,
  );
});

// AND A DELTA NEVER RENDERS AS NO CHANGE. `internal/worklet/wake.go` compares
// the WHOLE instant precisely so that moving a due time inside one day is a
// change at all; printed as a day, both sides read "Sep 19, 2026" and the line
// claims a field moved to where it already was.
test("a due-time move inside one day renders the time on both sides", () => {
  const said = describeHistory(
    change({ fields: { due: { from: "2026-09-19T07:00:00Z", to: "2026-09-19T15:00:00Z" } } }),
    {},
  );
  expect(said).toContain("09:00");
  expect(said).toContain("17:00");
});

test("a delta takes the project's own label and the project's own tag name", () => {
  expect(
    describeHistory(change({ fields: { status: { from: "todo", to: "done" } } }), {
      statuses: [{ status: "done", label: "Shipped", group: "done", description: "" }],
    }),
  ).toBe("Status: To do → Shipped");
  expect(
    describeHistory(change({ fields: { tags: { from: "", to: "", added: ["p1"] } } }), {
      tags: [{ slug: "p1", label: "Priority one" }],
    }),
  ).toBe("Tags: added Priority one");
});

const change = (over: Partial<WorkChange> = {}): WorkChange => ({
  id: "h",
  kind: "status",
  at: "2031-04-16T00:00:00Z",
  log_seq: 1,
  ...over,
});

// A HISTORY ENTRY'S FIELDS ARRIVE TYPED `Record<string, unknown>`, and a
// renderer that assumed the shape printed `[object Object]` on the other one.
//
// THE BARE-VALUE ARM IS DEFENSIVE rather than a shape the engine writes —
// `fields_json` is a `map[string]Delta` whose `From`/`To` carry no `omitempty`,
// so every value this engine has ever written takes the PAIR arm. The case
// that stood here asserted the bare arm with `mentions`, a key no build has
// ever produced, AND with an empty context — under which `people()` and the
// `default` passthrough return byte-identical strings. It could not fail: it
// went on passing after `case "mentions"` was deleted. A real field name is
// what makes the two arms distinguishable, because only then does the
// translated value differ from the raw one.
test("a history entry renders a delta pair and a bare value alike", () => {
  expect(describeHistory(change({ fields: { status: { from: "todo", to: "done" } } }), {})).toBe(
    "Status: To do → Done",
  );
  // The bare arm, exercised so it can FAIL: `status` is translated, so this
  // reads "Done" where the passthrough default would read "done".
  expect(describeHistory(change({ fields: { status: "done" } }), {})).toBe("Status: Done");
});

// ONE SENTENCE, TWO SURFACES. The feed read `fields` as a from/to map and the
// item's history read it as either shape, so the two worded one commit two ways
// — and the feed printed `[object Object]` for the half it could not read. Both
// go through one function now and differ on the excerpt rung alone, which is
// what these two halves assert together.
test("the feed and a history entry word one commit identically", () => {
  const fields = { status: { from: "todo", to: "done" }, assignee: { from: "", to: "ada" } };
  const said = `Status: To do → Done, Assignee: ${EMPTY_VALUE} → ada`;
  expect(describeChange(record({ kind: "comment", fields, excerpt: "ignore me" }), {})).toBe(said);
  expect(describeHistory(change({ kind: "comment", fields }), {})).toBe(said);
});

// AND THE WORDING IS GENERIC OVER THE KIND. Nothing below the entry point
// switches on it: `fields_json` carries no tag saying what its entries are
// about, so a renderer that branched on the kind would be guessing at a shape
// it can read. The consequence is what this case pins — a kind this build has
// never heard of renders its deltas exactly as a `status` commit does, which is
// also what will happen the day the engine starts recording deltas for the
// kinds that carry none today (`relations`, `project_updated`, `view_saved`,
// `person_updated`), with nothing here to change.
test("a delta renders the same whatever kind of change carried it", () => {
  const fields = { purpose: { from: "Ship it", to: "Ship it well" } };
  for (const kind of ["project_updated", "view_saved", "person_updated", "a_kind_from_2030"]) {
    expect(describeHistory(change({ kind, fields }), {})).toBe("Purpose: Ship it → Ship it well");
  }
  // A COLLECTION THE NOTIFICATION CARRIED WHOLE, which is the other shape and
  // takes no second rule either.
  expect(
    describeHistory(change({ kind: "relations", fields: { waiting_on: ["ENG-1"] } }), {}),
  ).toBe("Waiting on: ENG-1");
});

// AND A KIND THAT MOVED NOTHING IS STILL THE KIND. The engine records no deltas
// at all for several of these today, and inventing a sentence for them would be
// this screen making something up about somebody's company.
test("a change with nothing recorded against it names its kind", () => {
  expect(describeHistory(change({ kind: "project_updated" }), {})).toBe("changed the project");
  expect(describeChange(record({ kind: "project_updated" }), {})).toBe("Changed the project");
});

// A CREATE IS ONE THING THAT HAPPENED. It moves about eleven fields from nothing,
// so one label per field was a wall of "Field: – → value" under every new task;
// what a reader asks of a new task is where it went, who holds it and when it is
// due, and the row's title keeps every field.
test("a create says what was filed, and the whole list stays on its title", () => {
  const created = record({
    kind: "created",
    fields: {
      assignee: { from: "", to: "ada" },
      body: { from: "", to: "974 bytes" },
      due: { from: "", to: "2031-11-09T07:00:00Z" },
      due_all_day: { from: "false", to: "true" },
      priority: { from: "", to: "low" },
      project: { from: "", to: "ENG" },
      routing_unit: { from: "", to: "trust" },
      title: { from: "", to: "A long title" },
      type: { from: "", to: "task" },
    },
  });
  const ctx = { seatName: () => "Ada Okonkwo" };
  const said = describeChange(created, ctx);
  expect(said).toMatch(/^Filed in ENG, assigned to Ada Okonkwo, due Nov/);
  expect(said).not.toContain("Priority");
  const whole = changeWhole(created, ctx);
  expect(whole).toContain("Priority");
  expect(whole).toContain("Team");
  expect(whole).not.toContain("Due all day");
  expect(whole).not.toContain("bytes");
  // A TYPE WORTH SAYING is the exception, and only the exception: most work is a task.
  expect(
    describeChange(
      record({
        kind: "created",
        fields: { type: { from: "", to: "bug" }, project: { from: "", to: "ENG" } },
      }),
      {},
    ),
  ).toBe("Filed as Bug in ENG");
});

// THE ENGINE'S BOOKKEEPING AND THE STORED FORM OF A BODY ARE NOT A CHANGE. A
// body's delta is its size and a person's read marks are where their inbox got
// to: neither says what anybody did, and a log position means nothing to a reader.
test("a body edit says so, and bookkeeping is never said", () => {
  expect(
    describeChange(record({ fields: { body: { from: "273 bytes", to: "280 bytes" } } }), {}),
  ).toBe("Edited the description");
  expect(describeChange(record({ fields: { body: { from: "", to: "9 bytes" } } }), {})).toBe(
    "Wrote the description",
  );
  expect(describeChange(record({ fields: { body: { from: "9 bytes", to: "" } } }), {})).toBe(
    "Removed the description",
  );
  expect(
    describeChange(
      record({
        kind: "person_updated",
        fields: {
          read: { from: "4", to: "0" },
          seen_through: { from: "LOG@0:34807", to: "LOG@0:35178" },
        },
      }),
      {},
    ),
  ).toBe("Changed their pins or inbox");
  expect(changeClauses({ body: { from: "9 bytes", to: "11 bytes" } }, {})).toEqual([
    "edited the description",
  ]);
});

// THE ENTRIES A TASK NAMES ARE THE ATLAS'S, so their delta holds two counts
// and never an id: a reader of the task's history may not read the atlas.
// The counts are said as counts, under the group's own name, and never
// resolved as tasks.
test("a change to the atlas entries a task names reads as how many it names", () => {
  const fields = { atlas_entry: { from: "2", to: "3" } };
  const taskKey = () => "ACME-12";
  expect(describeChange(record({ fields }), { taskKey })).toBe("Atlas entries: 2 → 3");
  expect(changeClauses(fields, { taskKey })).toEqual([
    "changed the number of atlas entries it names from 2 to 3",
  ]);
});

// A FILE'S RECORD IS ITS STORED FACTS. A hash and a content type are the record of
// a write, not what anybody did, and they ran to four lines under one small change.
test("a file change says which path was written or removed", () => {
  const fields = {
    content_type: { from: "", to: "text/plain; charset=utf-8" },
    hash: { from: "", to: "461eb6fe069d" },
    path: { from: "", to: "notes.txt" },
    size: { from: "0", to: "14" },
  };
  const written = record({ kind: "file_written", fields });
  expect(describeChange(written, {})).toBe("Wrote notes.txt");
  expect(changeWhole(written, {})).toContain("461eb6fe069d");
  expect(
    describeChange(
      record({ kind: "file_removed", fields: { path: { from: "notes.txt", to: "" } } }),
      {},
    ),
  ).toBe("Removed notes.txt");
});

// A CHECKLIST'S STORED FORM IS BOTH WHOLE SIDES. Printed as a pair it repeated the
// list's name twice to say one item joined.
test("a checklist move says what moved, not both of its sides", () => {
  const moved = (from: string, to: string) =>
    describeChange(record({ kind: "checklist", fields: { checklists: { from, to } } }), {});
  expect(moved("Rollout: 0 of 1 done", "Rollout: 0 of 2 done")).toBe("Added 1 item to Rollout");
  expect(moved("Rollout: 1 of 2 done", "Rollout: 2 of 2 done")).toBe(
    "Ticked 1 on Rollout, 2 of 2 done",
  );
});

// A RECORD WITH NOTHING ELSE TO SAY READS THE ONE WORD THE PRODUCT HAS FOR ITS KIND.
test("a kind reads as the product's word, and a newer peer's as itself", () => {
  expect(changeLabel("relations")).toBe("Changed a relation");
  expect(changeLabel("from_a_newer_peer")).toBe("From a newer peer");
});

// A RELATION NAMES ANOTHER TASK BY ID, and for the reason a due date travels as
// an instant: the record is the state log's, written identically by N nodes, and
// a key belongs to the other task's own row — so a node that had not applied
// that task would store a different string for ever. The answer resolves what it
// can and the surface renders it, which is the same division every other value
// in this file takes.
test("a relation delta reads as the other task's key where the answer knew it", () => {
  const ctx: LabelContext = { taskKey: (id) => (id === "t-2" ? "ENG-2" : "") };
  expect(
    describeHistory(
      change({ kind: "relations", fields: { waiting_on: { from: "", to: "", added: ["t-2"] } } }),
      ctx,
    ),
  ).toBe("Waiting on: added ENG-2");
  // EVERY FIELD WHOSE VALUE IS TASKS, so one added to the engine's set and
  // missed here is a column of uuids rather than a silent omission. The last
  // two are SCALARS — a task has one parent and went with one root — and they
  // take the same arm because one id splits into one member.
  for (const field of [
    "waiting_on",
    "linked",
    "duplicates",
    "blocking",
    "priorities",
    "parent",
    "removed_with",
  ]) {
    expect(describeHistory(change({ fields: { [field]: ["t-2"] } }), ctx)).toContain("ENG-2");
  }
  // A RE-PARENT, WHICH IS THE PAIR ARM AND THE KIND THIS WAS ADDED FOR: the
  // row read "changed its parent" and named neither end until `TaskDeltas`
  // started comparing the field.
  expect(
    describeHistory(
      change({ kind: "reparented", fields: { parent: { from: "", to: "t-2" } } }),
      ctx,
    ),
  ).toBe(`Parent: ${EMPTY_VALUE} → ENG-2`);
  // AND AN UNRESOLVED PARENT IS ITS ID, on the side the answer could not
  // resolve and not on the other: a node that has not applied the old parent
  // still knows where the task went.
  expect(
    describeHistory(
      change({ kind: "reparented", fields: { parent: { from: "t-9", to: "t-2" } } }),
      ctx,
    ),
  ).toBe("Parent: t-9 → ENG-2");
  // AND `page` IS NOT ONE OF THEM. It is the fourth relation kind and it names
  // a wiki page, so the answer leaves its ids out of the map entirely and
  // resolving it here would be claiming a page is a task.
  expect(describeHistory(change({ fields: { page: ["t-2"] } }), ctx)).toBe("Page: t-2");
  // AN ID THE ANSWER DID NOT RESOLVE RENDERS AS ITSELF. The commonest reason is
  // a counterparty this node has not applied, and a value nobody can explain is
  // still a value somebody set — a blank would read as a task with no name.
  expect(describeHistory(change({ fields: { waiting_on: ["t-9"] } }), ctx)).toBe("Waiting on: t-9");
  // AND A SET'S MOVES ARE RESOLVED MEMBER BY MEMBER, both sides of it: the
  // engine records what joined and what left, whole members, however large
  // the set — it used to cut both sides with a `+N more` tail, which hid the
  // member a commit added.
  expect(
    describeHistory(
      change({
        fields: { blocking: { from: "", to: "", added: ["t-2", "t-9"], removed: ["t-3"] } },
      }),
      ctx,
    ),
  ).toBe("Blocking: added ENG-2, t-9; removed t-3");
});

// A PEOPLE FIELD IS HANDLES, and every other surface on this screen says the
// name. The engine stores what it can write identically on N nodes — a handle
// — and the chart that turns one into "Ada Lovelace" is the reader's, which is
// the same division a status slug and a due instant take. A watcher row that
// read `agent-ceo` sat inches under a Watching row reading "Agent CEO", which
// is the failure the assignee arm was already written against.
test("a people delta reads as the seat's name where the chart knew it", () => {
  const ctx: LabelContext = { seatName: (h) => (h === "ada" ? "Ada Lovelace" : h) };
  // A SET TRAVELS AS ITS MOVES, sorted, so it resolves member by member and
  // an unknown handle stays a handle — a seat the chart no longer holds still
  // moved this field.
  expect(
    describeHistory(
      change({
        kind: "watchers",
        fields: { watchers: { from: "", to: "", added: ["ada", "zz"] } },
      }),
      ctx,
    ),
  ).toBe("Watchers: added Ada Lovelace, zz");
  // EVERY FIELD WHOSE VALUE IS PEOPLE, for the reason the task-id loop above
  // gives: one added to the engine's set and missed here is a column of
  // handles nobody asked for.
  for (const field of [
    "assignee",
    "reporter",
    "watchers",
    "muted",
    "collaborators",
    // WHO SET SOMEBODY'S PRIORITIES — a person record's delta, and it printed
    // "jane-founder" in a log naming every other person.
    "priorities_set_by",
  ]) {
    expect(
      describeHistory(change({ fields: { [field]: { from: "", to: "ada" } } }), ctx),
    ).toContain("Ada Lovelace");
  }
  // AND `routing_unit` IS NOT ONE OF THEM, although it sits beside them in the
  // same comparison: a unit is not a seat, and resolving it through the chart's
  // people would answer with whatever seat happens to share the name.
  expect(describeHistory(change({ fields: { routing_unit: { from: "", to: "ada" } } }), ctx)).toBe(
    `Team: ${EMPTY_VALUE} → ada`,
  );
});

// A NOTIFICATION IS ADDRESSED AND A LOG IS NOT. `worklet.prioritisedWake` writes
// the card the woken seat reads — "…of your priorities" — which is correct for
// that seat and second person to every other reader of the company-wide log.
// The record names whose it is (a person subject's id IS the handle), so the
// owner is always nameable.
test("a sentence written for one seat is re-addressed to whoever is reading it", () => {
  const woken = record({
    kind: "prioritised",
    subject_kind: "person",
    subject_id: "agent-swe",
    excerpt: "founder put ENG-1 at position 1 of your priorities",
  });
  expect(describeChange(woken, { viewer: "ada" })).toBe(
    "founder put ENG-1 at position 1 of agent-swe's priorities",
  );
  // THE COMPANY'S OWN WORD FOR THEM, like every other handle on the screen.
  expect(describeChange(woken, { viewer: "ada", seatName: () => "Sam Wu" })).toContain(
    "Sam Wu's priorities",
  );
  // AND SECOND PERSON SURVIVES FOR THE ONE READER IT IS TRUE OF.
  expect(describeChange(woken, { viewer: "agent-swe" })).toContain("your priorities");
  // NOBODY IN PARTICULAR IS NOT THE OWNER: an anonymous reader is told whose
  // queue it is rather than being addressed as them.
  expect(describeChange(woken, {})).toContain("agent-swe's priorities");
});

// AND ITS AUTHOR IS NAMED AS THE LOG NAMES PEOPLE. The engine writes the
// person's HANDLE, for the seat it wakes; the log's reader is a person, who
// read "maya put ENG-1…" beside rows naming everybody else by name.
test("an engine-written sentence names its author by name, and a comment is left as typed", () => {
  const seatName = (h: string) => ({ maya: "Maya Ops", "agent-swe": "Sam Wu" })[h] ?? h;
  const reordered = record({
    kind: "prioritised",
    subject_kind: "person",
    subject_id: "agent-swe",
    actor: "maya",
    actor_kind: "human",
    excerpt: "maya put ENG-1 at position 1 of your priorities",
  });
  expect(describeChange(reordered, { viewer: "ada", seatName })).toBe(
    "Maya Ops put ENG-1 at position 1 of Sam Wu's priorities",
  );
  // A WHOLE HANDLE, never a part of a longer one.
  expect(nameAuthor("maya-ops-2 and maya", "maya", seatName)).toBe("maya-ops-2 and Maya Ops");
  // A LOGIN NO CHART HOLDS IS NOT RENAMED: a principal bound to no seat
  // writes as an `operator`, under its own login.
  expect(authorOf({ actor: "ci.bot", actor_kind: "operator" })).toBe("");
  // AND A COMMENT IS WHAT SOMEBODY TYPED.
  expect(
    describeChange(
      record({ kind: "comment", subject_key: "ENG-1", actor: "maya", excerpt: "maya will do it" }),
      { viewer: "ada", seatName },
    ),
  ).toBe("maya will do it");
});

// SCOPED TO A PERSON SUBJECT, because that is the only kind of record the engine
// addresses to somebody. A task's excerpt is a comment body or a description,
// and its "you" belongs to whoever wrote it — rewriting that would put the
// task's own owner into a sentence somebody else typed.
test("an excerpt on a task is left exactly as it was written", () => {
  expect(
    describeChange(
      record({ kind: "comment", subject_key: "ENG-1", excerpt: "can you take this one?" }),
      { viewer: "ada" },
    ),
  ).toBe("can you take this one?");
});

// ---------------------------------------------------------------------------
// Custom fields
// ---------------------------------------------------------------------------

const defs = new Map<string, WorkFieldDef>([
  [
    "f-sev",
    {
      id: "f-sev",
      slug: "severity",
      name: "Severity",
      type: "dropdown",
      config: {
        options: [
          { id: "o-1", slug: "high", name: "High" },
          { id: "o-2", slug: "low", name: "Low" },
        ],
      },
    },
  ],
  [
    "f-eff",
    { id: "f-eff", slug: "effort", name: "Effort", type: "number", config: { unit: "days" } },
  ],
]);

const value = (over: Partial<WorkFieldValue> & { id: string }): WorkFieldValue => ({
  value: null,
  ...over,
});

// A CHOICE STORES THE OPTION'S ID, which is what lets a company rename an
// option without orphaning the tasks that chose it — so a panel that rendered
// the stored value would print a uuid under a field heading.
test("a choice renders its option's name, and an unknown option its id", () => {
  expect(fieldValueText(value({ id: "f-sev", type: "dropdown", value: "o-1" }), defs)).toBe("High");
  expect(fieldValueText(value({ id: "f-sev", type: "dropdown", value: "o-9" }), defs)).toBe("o-9");
});

test("a number wears its declared unit and a checkbox reads as a word", () => {
  expect(fieldValueText(value({ id: "f-eff", type: "number", value: 3 }), defs)).toBe("3 days");
  expect(fieldValueText(value({ id: "f-x", type: "checkbox", value: false }), defs)).toBe("No");
  expect(fieldValueText(value({ id: "f-x", type: "checkbox", value: true }), defs)).toBe("Yes");
});

// AN UNSET FIELD IS A DASH. Rendering `null` as "null" is the shape that makes
// a properties panel look broken on every task that did not set a field.
test("an unset value is an em dash", () => {
  expect(fieldValueText(value({ id: "f-eff", type: "number", value: null }), defs)).toBe(
    EMPTY_VALUE,
  );
});

test("a people field resolves each handle to a name", () => {
  expect(
    fieldValueText(value({ id: "f-p", type: "people", value: ["ada"] }), defs, () => "Ada"),
  ).toBe("Ada");
});

// ---------------------------------------------------------------------------
// Views and the query
// ---------------------------------------------------------------------------

test("a builtin view's shape is its own, and an unknown key draws the landing shape", () => {
  const views = [
    view({ key: "list", type: "list" }),
    view({ key: "calendar", type: "calendar" }),
    view({ key: "saved", type: "calendar", builtin: false }),
  ];
  expect(shapeOf("list", views)).toBe("list");
  expect(shapeOf("calendar", views)).toBe("calendar");
  expect(shapeOf("saved", views)).toBe("calendar");
  // A STRIP THAT HAS NOT ARRIVED is the ordinary state of the first paint,
  // and a body that waited for it would flash empty on every navigation.
  expect(shapeOf("board", [])).toBe(LANDING_SHAPE);
});

// A CONTAINER NOBODY HAS SAVED A DEFAULT FOR OPENS ON THE LIST. A board's
// information is the comparison across its lanes, so it is the worst shape at
// low N — one card 292px wide in a 1500px field — where a list degrades to one
// full-width row and keeps being a list. The board stays one press away.
test("the landing tab is the one the container marks, else the list", () => {
  expect(defaultView([view({ key: "list" }), view({ key: "mine", default: true })])).toBe("mine");
  expect(defaultView([view({ key: "board" })])).toBe("list");
  expect(LANDING_SHAPE).toBe("list");
});

const build = (over: Partial<Parameters<typeof buildItemsParams>[0]> = {}) =>
  buildItemsParams({
    container: "project:ENG",
    shape: "board",
    view: {},
    filters: NO_FILTERS,
    ...over,
  });

// THE SCREEN'S OWN VOCABULARY NEVER REACHES THE WIRE. `scope` is the word this
// dashboard uses for a control the engine's grammar does not have — it asks for
// a status GROUP.
// The engine REFUSES a parameter it does not read rather than ignoring one,
// which is right and which makes a leaked key fail the WHOLE read: the
// answer is then empty, indistinguishable from an empty container. That is
// exactly how an item page's subtask panel came to draw nothing at all.
test("a control's own name is translated rather than sent", () => {
  const params = build({
    filters: { ...NO_FILTERS, scope: "closed", due: "overdue" },
  });
  expect(Object.keys(params)).not.toContain("scope");
  // The questions are still asked, in the engine's own words.
  expect(params.status_group).toBe("done,closed");
  // AND `due` IS ALREADY THE GRAMMAR'S OWN KEY, which is why the Overdue switch
  // this screen used to carry is one VALUE of it rather than a second key: the
  // grammar has exactly one `due`, and the calendar's window spends the same
  // one.
  expect(params.due).toBe("overdue");
});

// OPEN AND CLOSED ARE STATUS GROUPS, not a boolean, and the third segment
// DELETES the key — including one a view brought with it. A control that
// could not reach "everything" is how a board that never shows a closed item
// ships.
test("the three scope segments are three real questions", () => {
  expect(build({ filters: { ...NO_FILTERS, scope: "open" } }).status_group).toBe(
    "not_started,active",
  );
  expect(build({ filters: { ...NO_FILTERS, scope: "closed" } }).status_group).toBe("done,closed");
  const all = build({
    view: { status_group: "not_started,active" },
    filters: { ...NO_FILTERS, scope: "" },
  });
  expect(all.status_group).toBeUndefined();
});

// AND TWO OF THE THREE HAVE TO SAY `show_closed`, because a status group
// alone cannot widen the answer: `internal/worklet/read.go` ANDs an
// unconditional `t.status_group IN ('not_started','active')` unless the key
// is set. So `done,closed` without it is the intersection of two disjoint
// halves — Closed returned NOTHING on every company, and All returned
// exactly what Open did, with no error and no empty state to say so.
//
// Asserted here rather than on a screen because it is not a rendering
// question: both segments drew a perfectly ordinary empty board.
test("the segments that include finished work say so on the wire", () => {
  expect(build({ filters: { ...NO_FILTERS, scope: "closed" } }).show_closed).toBe("true");
  expect(build({ filters: { ...NO_FILTERS, scope: "" } }).show_closed).toBe("true");
  // Open is the one that must NOT: the group already excludes finished work,
  // and a key contradicting the segment a reader picked is worse than absent.
  expect(build({ filters: { ...NO_FILTERS, scope: "open" } }).show_closed).toBeUndefined();
});

// AND IT IS A FLOOR, NOT AN OVERRIDE. A saved view carrying `show_closed`
// states a NARROWER window inside the same segment — `recent:168h` is
// "finished in the last week" — and the segment is derived from that same
// view's `status_group`, so writing `true` over it would turn the view its
// author saved into "everything ever closed" without anybody touching the
// control. Measured on a running engine: under `done,closed`, `true` answers
// 1 row and `recent:1h` answers 0, so the difference is real rather than
// theoretical.
test("a view's own show_closed survives the segment on screen", () => {
  const view = { show_closed: "recent:168h" };
  expect(build({ view, filters: { ...NO_FILTERS, scope: "closed" } }).show_closed).toBe(
    "recent:168h",
  );
  expect(build({ view, filters: { ...NO_FILTERS, scope: "" } }).show_closed).toBe("recent:168h");
  // Untouched under `open` too, where every value of the key is inert because
  // the group already excludes everything it could admit.
  expect(build({ view, filters: { ...NO_FILTERS, scope: "open" } }).show_closed).toBe(
    "recent:168h",
  );
});

// A VIEW IS A SET OF DEFAULTS AND EVERY EXPLICIT KEY OVERRIDES IT, which is
// what makes picking another assignee on a saved board give you that board
// with one key changed rather than a board that quietly stops being saved.
test("an explicit filter beats the view it was opened from", () => {
  const params = build({
    view: { assignee: "ada", q: "login" },
    filters: { ...NO_FILTERS, assignee: "bo" },
  });
  expect(params.assignee).toBe("bo");
  expect(params.q).toBe("login");
});

// A BOARD IS COLUMNS AND MINTS NO CURSOR; a list is a page. Sending `limit` on
// a grouped answer bounds nothing, and sending `group_by` on a list turns its
// rows into columns the list cannot draw.
test("each shape asks its own question of the one grammar", () => {
  const board = build({ shape: "board" });
  expect(board.group_by).toBe("status");
  expect(board.group_limit).toBe(50);
  expect(board.limit).toBeUndefined();

  const list = build({ shape: "list" });
  expect(list.group_by).toBeUndefined();
  expect(list.limit).toBe(100);

  const grouped = build({ shape: "list", filters: { ...NO_FILTERS, groupBy: "assignee" } });
  expect(grouped.group_by).toBe("assignee");
  expect(grouped.group_limit).toBe(100);
});

// THE CALENDAR HAS ITS OWN AXIS: a grouping brought in by a view would replace
// the rows with columns, and a month drawn from columns has empty cells.
test("the calendar drops every grouping and asks for the grid's own range", () => {
  const params = build({
    shape: "calendar",
    view: { group_by: "status" },
    range: { from: "2031-03-31", to: "2031-05-05" },
  });
  expect(params.group_by).toBeUndefined();
  expect(params.due).toBe("range:2031-03-31..2031-05-05");
  expect(params.limit).toBe(500);
  expect(params.sort).toBe("due");
});

// THE SORT IS OMITTED where nobody asked for one, so the ENGINE's default
// applies — the manual order inside a project and the most recently touched
// across the company, which are two different right answers.
test("no sort is sent unless somebody chose one", () => {
  expect(build({ shape: "list" }).sort).toBeUndefined();
  expect(build({ shape: "list", filters: { ...NO_FILTERS, sort: "due" } }).sort).toBe("due");
});

// ---------------------------------------------------------------------------
// The arrangement: the reader's, the view's, or off
// ---------------------------------------------------------------------------

// AN ARRANGEMENT IS THREE-VALUED and an empty string is only two of them. The
// reader's own choice, the saved view's where they made none, and OFF — which
// `""` cannot say, because the router DELETES a key set to it and the view's
// own value is then handed straight back. So there is a word for off, and one
// resolver reads it for all three keys.
test("an arrangement is the reader's, then the view's, then nothing", () => {
  expect(effectiveArrangement("assignee", "status")).toBe("assignee");
  expect(effectiveArrangement("", "status")).toBe("status");
  expect(effectiveArrangement("", undefined)).toBe("");
  expect(effectiveArrangement(EXPLICIT_NONE, "status")).toBe("");
  // AND `none` NEVER REACHES THE WIRE: it is this dashboard's word for the
  // absence of a key, not an axis or a sort the engine has.
  expect(effectiveArrangement(EXPLICIT_NONE, undefined)).toBe("");
});

// A SAVED VIEW'S GROUPING IS IN FORCE UNTIL SOMEBODY TURNS IT OFF, and turning
// it off has to be SAID. `group_by=` deleted the override and left the view
// supplying the axis, so the one control for it could not do the one thing it
// offered.
test("a reader turns a view's own grouping off rather than deleting the key", () => {
  const inherited = build({ shape: "list", view: { group_by: "assignee" } });
  expect(inherited.group_by).toBe("assignee");

  const blank = build({ shape: "list", view: { group_by: "assignee" }, filters: NO_FILTERS });
  expect(blank.group_by).toBe("assignee");

  const off = build({
    shape: "list",
    view: { group_by: "assignee" },
    filters: { ...NO_FILTERS, groupBy: EXPLICIT_NONE },
  });
  expect(off.group_by).toBeUndefined();
  expect(off.group_limit).toBeUndefined();
});

test("the second grouping and the order are turned off the same way", () => {
  const view = { group_by: "status", group_by2: "priority", sort: "due" };

  const inherited = build({ shape: "list", view });
  expect(inherited.group_by2).toBe("priority");
  expect(inherited.sort).toBe("due");

  const off = build({
    shape: "list",
    view,
    filters: { ...NO_FILTERS, groupBy2: EXPLICIT_NONE, sort: EXPLICIT_NONE },
  });
  expect(off.group_by).toBe("status");
  expect(off.group_by2).toBeUndefined();
  expect(off.sort).toBeUndefined();
});

// A TIMELINE'S DEFAULT ORDER IS ITS DATE AXIS rather than the engine's, so an
// explicit "default order" over a view's own sort lands there and not on a
// deleted key — the bars would otherwise arrive in whatever order the engine
// prefers and zig-zag down the page.
test("a timeline's own default order is what an explicit none resolves to", () => {
  expect(build({ shape: "timeline", view: { sort: "due" } }).sort).toBe("due");
  expect(
    build({
      shape: "timeline",
      view: { sort: "due" },
      filters: { ...NO_FILTERS, sort: EXPLICIT_NONE },
    }).sort,
  ).toBe("start");
});

// A BOARD IS ALWAYS GROUPED — it is what a board IS — so turning a view's axis
// off lands on the status axis rather than on a board with no columns.
test("a board turned off its view's axis falls back to status", () => {
  expect(build({ shape: "board", view: { group_by: "assignee" } }).group_by).toBe("assignee");
  expect(
    build({
      shape: "board",
      view: { group_by: "assignee" },
      filters: { ...NO_FILTERS, groupBy: EXPLICIT_NONE },
    }).group_by,
  ).toBe("status");
});

test("the quick filters map onto the grammar's own keys", () => {
  expect(build({ filters: { ...NO_FILTERS, blocked: true } }).blocked).toBe(true);
  expect(build({ filters: { ...NO_FILTERS, due: "overdue" } }).due).toBe("overdue");
  // THE TRASH IS A FILTER, which is what the engine says it is — and it carries
  // `show_closed` with it, because a removed task is very often a finished one
  // and the group predicate is ANDed unconditionally otherwise.
  const trash = build({ filters: { ...NO_FILTERS, removed: true, scope: "all" } });
  expect(trash.removed).toBe("true");
  expect(trash.show_closed).toBe("true");
  // AND THE COMPANY'S OWN FIELDS GO THROUGH VERBATIM: the grammar for one is
  // the engine's, and a client that re-spelled it would be a second copy of a
  // table the engine refuses against.
  const fields = build({ filters: { ...NO_FILTERS, fields: { "f.area": "any:api,ui" } } });
  expect(fields["f.area"]).toBe("any:api,ui");
});

// `shape`, NEVER `view`. The two are different keys — a view is the saved query
// and the shape is how it is drawn — and writing `view=list` here threw away
// whichever saved view the reader was on, so following "52 more" out of a saved
// board landed them on the container's default filters.
test("a column's overflow lands on the list, narrowed to that column", () => {
  expect(filterPatchForGroup("assignee", "ada")).toEqual({
    shape: "list",
    group_by: "assignee",
    group: "ada",
  });
  // AND THE UNSET COLUMN'S KEY IS THE EMPTY STRING, which the patch carries as
  // a VALUE. Dropped, the "Unassigned" column's own "N more →" narrowed to
  // nothing and loaded the whole board — the one column whose overflow a lead
  // actually follows.
  expect(filterPatchForGroup("assignee", "").group).toBe("");
});

// THE NARROWING IS THREE-VALUED, and the middle value is the one the engine
// distinguishes with `Params.Has`: absent is the whole board, `""` is the
// column holding the rows with NO value on this axis, and anything else is that
// value. Spelled as one string, the empty column could not be asked for at all.
test("an absent column narrowing and an empty one are different questions", () => {
  const narrowed = (group: string | undefined) =>
    build({ shape: "list", view: {}, filters: { ...NO_FILTERS, groupBy: "assignee", group } });
  // ABSENT: no key on the wire, so the answer is every column.
  expect("group" in narrowed(undefined)).toBe(false);
  // PRESENT AND EMPTY: the key is sent, holding nothing, which is the
  // unassigned column.
  expect(narrowed("")).toMatchObject({ group: "" });
  expect("group" in narrowed("")).toBe(true);
  expect(narrowed("ada")).toMatchObject({ group: "ada" });
  // AND A VIEW'S OWN `group` STANDS where the reader asked for nothing — a
  // view is a set of defaults, and absence is what inherits them.
  expect(
    build({
      shape: "list",
      view: { group_by: "assignee", group: "ada" },
      filters: { ...NO_FILTERS, group: undefined },
    }),
  ).toMatchObject({ group: "ada" });
});

test("a clear control appears only once something is narrowing the rows", () => {
  expect(anyFilter(NO_FILTERS)).toBe(false);
  expect(anyFilter({ ...NO_FILTERS, scope: "all" })).toBe(true);
  expect(anyFilter({ ...NO_FILTERS, assignee: "ada" })).toBe(true);
  expect(anyFilter({ ...NO_FILTERS, removed: true })).toBe(true);
  expect(anyFilter({ ...NO_FILTERS, fields: { "f.area": "api" } })).toBe(true);
  // THE ARRANGEMENT IS NOT A NARROWING. Group by, then by and the order decide
  // how the same answer is DRAWN — they are the Display menu's — and counting
  // them here put a Clear control over a board nobody had filtered which, once
  // pressed, flattened the arrangement the reader had chosen and removed
  // nothing.
  expect(anyFilter({ ...NO_FILTERS, groupBy: "assignee" })).toBe(false);
  expect(anyFilter({ ...NO_FILTERS, groupBy2: "type" })).toBe(false);
  expect(anyFilter({ ...NO_FILTERS, sort: "due" })).toBe(false);
  // Narrowing a board to ONE of its columns narrows the whole query, totals
  // included, so that one stays — READ ON ITS PRESENCE, because the unset
  // column's own key is the empty string and a truth test called that no
  // narrowing at all.
  expect(anyFilter({ ...NO_FILTERS, group: "ada" })).toBe(true);
  expect(anyFilter({ ...NO_FILTERS, group: "" })).toBe(true);
  expect(anyFilter({ ...NO_FILTERS, group: undefined })).toBe(false);
});

test("a view's status groups map back onto the three segments", () => {
  expect(scopeOf("not_started,active")).toBe("open");
  expect(scopeOf("done,closed")).toBe("closed");
  // AND THE THIRD SEGMENT HAS A NAME. It was the empty string, and a scope is a
  // URL key: the router's own writer DELETES a key set to `""`, so choosing All
  // wrote nothing, the parameter read back as its fallback — `open` on almost
  // every container — and the segment snapped back on the next render. The one
  // segment whose whole job is to show finished work could not be selected.
  expect(scopeOf("active")).toBe("all");
  expect(scopeOf(undefined)).toBe("all");
});

// AND THE ROUND TRIP IS WHAT THE SEGMENT IS SEEDED FROM.
//
// The tracker reads a view's `status_group` back through [scopeOf] to decide
// which segment the control shows, and [buildItemsParams] then writes that
// segment BACK onto `status_group`, overwriting whatever the view spread in.
// So the two have to be inverses over the groups a view can carry: anywhere
// they are not, a saved view is answered with a filter nobody saved, and the
// segment names a scope the rows do not match.
//
// Seeded from the view the pair is a round trip; seeded from a constant it
// was not, which is the whole of the defect — a view saved over closed work
// opened on the default segment and was answered as OPEN work.
test("a view's own status group survives being read into the segment and back", () => {
  for (const group of ["not_started,active", "done,closed"]) {
    const params = build({
      view: { status_group: group },
      filters: { ...NO_FILTERS, scope: scopeOf(group) },
    });
    expect(params.status_group).toBe(group);
  }
});

// A VIEW WITH NO GROUP LEAVES THE SEGMENT AT ITS OWN DEFAULT, which is `open`
// — the tracker opens on unfinished work, and a view that says nothing about
// status is not a view asking for everything.
//
// OVER THE SEEDING ITSELF, because this used to compute `scopeOf(undefined) ||
// "open"` inside the assertion: it held for any falsy answer and equally for
// one that returned "open" outright, and the `||` that actually decides it sat
// in the screen where no test reached it. Deleting it there left this suite
// green and opened the tracker on every closed task the company has.
test("a view naming no status group is seeded open rather than empty", () => {
  expect(seededScope(undefined)).toBe("open");
  expect(seededScope({})).toBe("open");
  expect(seededScope({ status_group: "" })).toBe("open");
  // And a group the segments DO express seeds itself, which is the round trip.
  expect(seededScope({ status_group: "not_started,active" })).toBe("open");
  expect(seededScope({ status_group: "done,closed" })).toBe("closed");
});

// A VIEW THAT WIDENED TO FINISHED WORK ITSELF OPENS ON THE WIDE SEGMENT.
//
// `open` is the seed for a view that says NOTHING about status. A view setting
// `show_closed` has said something: it asked for finished work explicitly, and
// seeding `open` over it writes `status_group=not_started,active`, which
// excludes exactly the half it widened to. Two real views were in that shape —
// "and whatever finished this week" answered as open work alone, and the
// builtin TRASH tab answered as the removed tasks that were still open,
// silently hiding every removal of anything already done, which is the one
// thing that tab exists to show.
//
// THROUGH THE QUERY, not just the segment, because the segment is only half
// the round trip: seeded `open`, `buildItemsParams` writes the narrow group
// back over the view and the widening is lost there rather than here.
test("a view that asked for finished work is not re-narrowed to open", () => {
  for (const widened of ["true", "recent:168h"]) {
    const view = { removed: "true", show_closed: widened };
    const scope = seededScope(view);
    expect(scope, widened).toBe("all");
    const params = build({ view, filters: { ...NO_FILTERS, scope } });
    expect(params.status_group, widened).toBeUndefined();
    // AND THE VIEW'S OWN VALUE STANDS: the empty segment supplies the key
    // only where nothing else did, so `recent:168h` is not overwritten with
    // "everything ever closed".
    expect(params.show_closed, widened).toBe(widened);
  }
  // `false` is an author EXCLUDING finished work on purpose, which is not a
  // widening: seeding the empty segment there would label the screen "All"
  // over a query that shows less.
  expect(seededScope({ show_closed: "false" })).toBe("open");
  // And a view that names a group is decided by the group, whatever else it
  // carries — the three segments can express it, so the round trip holds.
  expect(seededScope({ status_group: "done,closed", show_closed: "true" })).toBe("closed");
});

// AND A GROUP THE SEGMENTS CANNOT EXPRESS STILL OPENS ON UNFINISHED WORK,
// which is the one case where the round trip cannot preserve the view: three
// segments cannot name a fourth set, and [buildItemsParams] overwrites
// `status_group` from the segment whichever one it is. So the only question is
// which wider set — `open` adds the rest of open work, the empty segment would
// add every closed task too — and what matters is that the control and the
// query AGREE about the one on screen.
//
// This fed the query `scope: ""` and named the value `seeded`, a state the
// screen produces for no group at all: it certified a reading the product does
// not have, over an input only a deliberate click on All can reach.
test("a group outside the three segments opens wider, and says which", () => {
  expect(scopeOf("active")).toBe("all");
  const scope = seededScope({ status_group: "active" });
  expect(scope).toBe("open");
  const params = build({
    view: { status_group: "active" },
    filters: { ...NO_FILTERS, scope },
  });
  expect(params.status_group).toBe("not_started,active");
  // The segment says open work, and the query does not quietly add closed.
  expect(params.show_closed).toBeUndefined();
});

// ---------------------------------------------------------------------------
// Rows
// ---------------------------------------------------------------------------

test("a flat answer's rows are its items and a grouped one's are its columns'", () => {
  const items = [row("a"), row("b")];
  expect(shownRows(items, [])).toEqual(items);
  expect(
    shownRows(
      [],
      [
        group("todo", { count: 40, rows: [row("a"), row("b")] }),
        group("in_progress", { count: 7, rows: [row("c")] }),
      ],
    ).map((r) => r.id),
  ).toEqual(["a", "b", "c"]);
});

test("a subgroup's rows are not counted twice", () => {
  expect(
    shownRows(
      [],
      [
        group("todo", {
          count: 2,
          rows: [row("a"), row("b")],
          subgroups: [group("api", { rows: [row("a")] })],
        }),
      ],
    ).map((r) => r.id),
  ).toEqual(["a", "b"]);
});

// THE PROJECT FILTER OFFERS THE COMPANY'S PROJECTS, not the page's. Derived
// from the rows it could only ever offer what was already on screen, so a
// board narrowed to one project offered exactly that one and no way back.
test("the project list comes from the listing, falling back to the rows", () => {
  const listed: WorkProjectRow[] = [
    {
      key: "ENG",
      name: "Engineering",
      unit: { resolved: true },
      lead: {},
      task_counts: { todo: 1, active: 0, done: 0, closed: 0 },
      version: 1,
    },
    {
      key: "OPS",
      name: "Operations",
      unit: { resolved: true },
      lead: {},
      task_counts: { todo: 0, active: 0, done: 0, closed: 0 },
      version: 1,
    },
  ];
  expect(projectKeys(listed, [row("a")])).toEqual(["ENG", "OPS"]);
  // AND FALLS BACK RATHER THAN EMPTYING while the listing is in flight: a
  // control that disappears on every re-read is worse than one offering less.
  expect(projectKeys(undefined, [row("a"), row("b", { project: "OPS" })])).toEqual(["ENG", "OPS"]);
  expect(projectKeys([], [row("a")])).toEqual(["ENG"]);
});

// ---------------------------------------------------------------------------
// The calendar
// ---------------------------------------------------------------------------

// MONDAY FIRST, because `internal/worklet/dates.go` pins the week's start
// there: a saved view carrying `sow`/`eow` means Monday, and a grid that
// started on Sunday would draw "this week" across two of its own rows.
test("a month's grid starts on the Monday on or before the first", () => {
  // 1 April 2031 is a Tuesday, so the grid opens on 31 March.
  const weeks = calendarWeeks("2031-04", "");
  expect(weeks[0]?.[0]?.key).toBe("2031-03-31");
  expect(weeks[0]?.[0]?.inMonth).toBe(false);
  expect(weeks[0]?.[1]?.key).toBe("2031-04-01");
  expect(weeks[0]?.[1]?.inMonth).toBe(true);
  expect(weeks.every((w) => w.length === 7)).toBe(true);
});

// FIVE ROWS OR SIX, as the month needs. A fixed six leaves an empty row on
// most months, and an empty row of a calendar reads as a week in which nothing
// is due rather than as a week that is not there.
test("a month takes as many rows as it needs and no more", () => {
  // February 2027 starts on a Monday and has 28 days: exactly four rows.
  expect(calendarWeeks("2027-02", "")).toHaveLength(4);
  // March 2031 starts on a Saturday and has 31 days: six.
  expect(calendarWeeks("2031-03", "")).toHaveLength(6);
});

test("exactly one cell is today, and only when it is in the grid", () => {
  const weeks = calendarWeeks("2031-04", "2031-04-16");
  const marked = weeks.flat().filter((c) => c.today);
  expect(marked).toHaveLength(1);
  expect(marked[0]?.day).toBe(16);
  expect(
    calendarWeeks("2031-04", "2029-01-01")
      .flat()
      .some((c) => c.today),
  ).toBe(false);
});

// THE RANGE IS HALF-OPEN AND COVERS THE GRID, not the month: the first and
// last rows carry days of the neighbouring months, and a query bounded by the
// month would draw those cells permanently empty.
test("the grid's range runs from its first cell to the day after its last", () => {
  const weeks = calendarWeeks("2031-04", "");
  const range = gridRange(weeks);
  expect(range.from).toBe("2031-03-31");
  const last = weeks[weeks.length - 1]?.[6]?.key;
  expect(last).toBe("2031-05-04");
  expect(range.to).toBe("2031-05-05");
});

test("a month shifts across a year boundary in both directions", () => {
  expect(shiftMonth("2031-12", 1)).toBe("2032-01");
  expect(shiftMonth("2031-01", -1)).toBe("2030-12");
});

// A DUE DATE IS BUCKETED ON THE COMPANY'S DAY. A day picked as the 16th is
// stored as the company's midnight, which is the evening of the 15th for a
// reader west of it (this suite reads in Berlin, so a New York company's
// midnight is 06:00 here), and the cell is the day that was picked.
test("a due date is bucketed on the company's day it names", () => {
  expect(dayKey("2031-04-16T04:00:00Z", "America/New_York")).toBe("2031-04-16");
  expect(dayKey("2031-04-15T22:00:00Z", "Europe/Berlin")).toBe("2031-04-16");
  expect(dayKey("2031-04-16T00:00:00Z", "")).toBe("2031-04-16");
  expect(dayKey(undefined, "")).toBe("");
  expect(dayKey("not a date", "")).toBe("");
});

// ROWS WITHOUT A DUE DATE ARE DROPPED rather than bucketed under today:
// putting undated work on the current day invents a deadline nobody set.
test("only dated rows reach a day, ordered by when they are due", () => {
  const due = (iso: string) => new Date(iso).toISOString();
  const buckets = bucketByDay(
    [
      row("late", { due: due("2031-04-16T18:00:00Z") }),
      row("early", { due: due("2031-04-16T06:00:00Z") }),
      row("undated"),
    ],
    "",
  );
  const key = dayKey(due("2031-04-16T06:00:00Z"), "");
  expect(buckets.get(key)?.map((r) => r.id)).toEqual(["early", "late"]);
  expect([...buckets.values()].flat()).toHaveLength(2);
});

test("the current month comes from the company's clock", () => {
  // 23:30 UTC on 31 July is already August in Tokyo.
  const now = Date.parse("2031-07-31T23:30:00Z");
  expect(monthOf(now, "UTC")).toBe("2031-07");
  expect(monthOf(now, "Asia/Tokyo")).toBe("2031-08");
});

// A COUNT SAID TWICE IS A COUNT THAT READS AS TWO FACTS. The hint exists to
// say there is MORE than what is on screen; when there is not, the row count
// has already answered and "15 items of 15 matching" just asks the reader to
// compare two numbers that can never differ.
test("the total hint is silent when it repeats what is on screen", () => {
  expect(totalHint(15, 15)).toBe("");
  expect(totalHint(9, 15)).toBe("");
  expect(totalHint(0, 0)).toBe("");
  expect(totalHint(240, 50)).toBe("of 240 matching");
});

// THE CAP IS THE ENGINE'S, and it is reported whatever the shown count is:
// "10000+" is a statement about how far the engine counted, which no number
// of rows on screen can imply.
test("a capped count says so even when every row is on screen", () => {
  expect(totalHint(10000, 10000, true)).toBe("of 10000+ matching");
});

// ---------------------------------------------------------------------------
// What a count is a count OF
// ---------------------------------------------------------------------------

// FOUR SHAPES DRAW THIS INDICATOR over the same question and the calendar does
// not: its fetch is bounded to the grid's days, so under identical filters it
// counted six where the list counted seventeen, in the same corner of the same
// bar in the same words. `total_hint` cannot cover it — the engine counts it
// over the same predicate as the rows, so it equals the row count and
// `totalHint` correctly falls silent.
test("a count over a windowed question says which window it counted", () => {
  expect(countedLabel(17, {})).toBe("17 items");
  expect(countedLabel(1, {})).toBe("1 item");
  // THE ROUND TRIP, so the two sides cannot drift: the sentence is derived from
  // the params that were actually sent.
  const windowed = buildItemsParams({
    container: "project:ENG",
    shape: "calendar",
    view: {},
    filters: NO_FILTERS,
    range: { from: "2031-03-31", to: "2031-05-05" },
  });
  expect(countedLabel(6, windowed)).toBe("6 items due in this window");
});

// A COUNT NAMES THE SCOPE IT COUNTED, so the bar's "25 in Recent" and a
// project's "Items 19" (its open tasks) are two different figures by their
// words rather than two numbers both called "items".
test("a count on a scoped screen names its scope", () => {
  expect(countedLabel(25, {}, "Recent")).toBe("25 in Recent");
  expect(countedLabel(1, {}, "Open")).toBe("1 in Open");
});

// A LIST THAT ENDED AND A LIST THAT WAS CUT OFF END THE SAME WAY without this:
// rows, then page ground. `totalHint` is silent once everything matching is on
// screen and a cursor is invisible, so the reader of a hundred rows cannot tell
// whether the hundred-and-first exists.
test("a complete list says it is complete and an incomplete one says nothing", () => {
  const cases: { note: string; want: string }[] = [
    // Complete: the hint counted the same set the rows came from.
    { note: endNote({ shown: 2, hint: 2, narrowed: false }), want: "That is all of it · 2 items" },
    { note: endNote({ shown: 1, hint: 1, narrowed: false }), want: "That is all of it · 1 item" },
    // A NARROWING CHANGES THE NOUN AND NOTHING ELSE. It never says how many the
    // filter hides: `total_hint` counts what MATCHED, over the same predicate
    // as the rows, so the unfiltered total is not in this answer at all.
    {
      note: endNote({ shown: 2, hint: 2, narrowed: true }),
      want: "That is all of it · 2 items match",
    },
    {
      note: endNote({ shown: 1, hint: 1, narrowed: true }),
      want: "That is all of it · 1 item matches",
    },
    // A page with a cursor is not the end of anything.
    { note: endNote({ shown: 100, hint: 100, cursor: "c1", narrowed: false }), want: "" },
    // More matches than rows: the count in the bar already says there is more.
    { note: endNote({ shown: 100, hint: 240, narrowed: false }), want: "" },
    // A COUNT THAT STOPPED AT THE CEILING is not a count that finished.
    { note: endNote({ shown: 100, hint: 100, capped: true, narrowed: false }), want: "" },
    // AND AN EMPTY LIST GETS THE EMPTY STATE, never "that is all of it" over
    // nothing at all.
    { note: endNote({ shown: 0, hint: 0, narrowed: false }), want: "" },
    { note: endNote({ shown: 0, hint: 0, narrowed: true }), want: "" },
  ];
  for (const c of cases) expect(c.note).toBe(c.want);
});

// THE GRAMMAR HAS ONE `due` KEY, and the calendar's own axis is already spending
// it — so a due filter set on another shape could survive into this one and
// narrow nothing at all, which is how a reader concludes their filter matched
// everything. The Filter menu does not offer one here for the same reason.
test("the calendar's window wins the one due key, and never leaves it unset", () => {
  const range = { from: "2031-03-31", to: "2031-05-05" };
  const pressed = buildItemsParams({
    container: "project:ENG",
    shape: "calendar",
    view: {},
    filters: { ...NO_FILTERS, due: "overdue" },
    range,
  });
  expect(pressed.due).toBe("range:2031-03-31..2031-05-05");
  // AND NO WINDOW MEANS NO CALENDAR QUESTION: `sort=due` over the whole backlog
  // returns the five hundred soonest-due tasks in the company, which the grid
  // cannot draw and the toolbar would count as if the reader had asked for them.
  const unwindowed = buildItemsParams({
    container: "project:ENG",
    shape: "calendar",
    view: {},
    filters: { ...NO_FILTERS, due: "overdue" },
  });
  expect(unwindowed.due).toBeUndefined();
});

// A MONTH THE ADDRESS BAR MANGLED FALLS BACK TO THE COMPANY'S OWN. `calendarWeeks`
// over an unparseable one returns NO WEEKS: `Number` gives `NaN`, `??` does not
// catch `NaN`, the cell count is `NaN` and the loop never runs — which takes
// `buildItemsParams` down the calendar branch with no range at all.
test("a month the address bar mangled falls back to the company's own", () => {
  const today = "2031-05-16";
  expect(monthOrNow("2031-04", today)).toBe("2031-04");
  expect(monthOrNow("oops", today)).toBe("2031-05");
  expect(monthOrNow("2031-13", today)).toBe("2031-05");
  expect(monthOrNow("", today)).toBe("2031-05");
  // WHY the guard exists, rather than tidiness.
  expect(calendarWeeks("oops", "")).toHaveLength(0);
});

// A CELL'S DATE IS SAID IN FULL, because the grid's own answer to "which month
// is this" is a colour. Asserted without naming a month: the locale is the
// reader's and a literal would pin the suite to the runner's.
test("a day's label carries more than the numeral, and separates repeated ones", () => {
  expect(dayLabel("2031-03-31")).toContain("31");
  expect(dayLabel("2031-03-31")).not.toBe("31");
  // April 2031's grid holds 1 April and 1 May. Same numeral, two cells.
  expect(dayLabel("2031-04-01")).not.toBe(dayLabel("2031-05-01"));
  // And it is the browser's calendar, like the cells it labels — never a UTC
  // instant, which shifts a day west of Greenwich.
  expect(dayLabel("2031-03-31")).toBe(
    new Date(2031, 2, 31).toLocaleDateString(undefined, {
      weekday: "long",
      day: "numeric",
      month: "long",
      year: "numeric",
    }),
  );
});

// A COUNT OVER ONE PAGE SAYS WHETHER THE PAGE IS THE WHOLE OF IT. The card draws
// this string verbatim, so the `+` is the entire claim.
test("a count over one page says whether the page is the whole of it", () => {
  expect(pageCount(3, false)).toBe("3");
  expect(pageCount(20, true)).toBe("20+");
});

test("a page that is the whole set says nothing at all", () => {
  // Not "and that is all of them": a note that always drew is a note nobody
  // reads by the time it matters.
  expect(pageNote(3, false, "change")).toBe("");
});

test("a capped page names what it is the newest of, agreeing with its noun", () => {
  expect(pageNote(20, true, "change")).toBe("The newest 20 changes; there are more.");
  expect(pageNote(1, true, "change")).toBe("The newest 1 change; there are more.");
});

// ---------------------------------------------------------------------------
// The chips
// ---------------------------------------------------------------------------

// A CHIP IS ONE URL KEY, which is what makes it removable without a table of
// removers beside the table of chips — the screen clears the key the chip
// names. Asserted over the PARAMS rather than over the words, because the
// words are a company's own and the keys are the grammar's.
test("every applied filter is one chip, naming the key it clears", () => {
  const chips = filterChips({
    ...NO_FILTERS,
    q: "auth",
    status: "in_progress",
    type: "bug",
    priority: "high",
    assignee: "ada",
    tag: "api",
    due: "overdue",
    blocked: true,
    removed: true,
    fields: { "f.area": "any:api,ui" },
  });
  expect(chips.map((c) => c.param)).toEqual([
    "q",
    "status",
    "type",
    "priority",
    "assignee",
    "tag",
    "due",
    "blocked",
    "removed",
    "f.area",
  ]);
});

// NOTHING IS ON, SO THERE IS NO ROW. An unfiltered list draws no chips at all,
// which is the whole difference from the bar of eleven controls this replaced:
// the two that were narrowing looked exactly like the nine that were not.
test("an unfiltered list has no chips", () => {
  expect(filterChips(NO_FILTERS)).toEqual([]);
  // AND THE SCOPE IS NEVER ONE. It is a three-valued switch that is always set
  // to something, drawn in the bar beside them: as a chip it would either be
  // permanently present or absent on its default, which hides the one segment
  // that decides whether finished work is on screen.
  expect(filterChips({ ...NO_FILTERS, scope: "all" })).toEqual([]);
});

// IN THE COMPANY'S OWN WORDS, resolved through the same context a column head
// uses — so a board narrowed to one column is headed and chipped with one word
// rather than with a name and a slug.
test("a chip says what the company calls the value", () => {
  const ctx: LabelContext = {
    statuses: [{ status: "in_progress", label: "Doing", group: "active", description: "" }],
    types: [{ slug: "bug", name: "Defect" }],
    tags: [{ slug: "api", label: "API" }],
    seatName: (handle) => (handle === "ada" ? "Ada Okonkwo" : handle),
    fields: [{ id: "f1", slug: "area", name: "Area", type: "labels" }],
  };
  const chips = filterChips(
    {
      ...NO_FILTERS,
      status: "in_progress",
      type: "bug",
      tag: "api",
      assignee: "ada",
      fields: { "f.area": "not_null" },
    },
    ctx,
  );
  const value = (param: string) => chips.find((c) => c.param === param)?.value;
  expect(value("status")).toBe("Doing");
  expect(value("type")).toBe("Defect");
  expect(value("tag")).toBe("API");
  expect(value("assignee")).toBe("Ada Okonkwo");
  // `null` AND `not_null` ARE QUESTIONS ABOUT THE ROW rather than about a
  // value, and printed raw they read as "nothing" and "anything".
  expect(chips.find((c) => c.param === "f.area")?.label).toBe("Area");
  expect(value("f.area")).toBe("set");
  expect(
    filterChips({ ...NO_FILTERS, fields: { "f.area": "null" } }, ctx).find(
      (c) => c.param === "f.area",
    )?.value,
  ).toBe("not set");
});

// UNASSIGNED IS A VALUE the grammar spells `none` — the one a lead opens a
// board to ask for — and printed raw it reads as a filter that failed to
// resolve somebody's name.
test("the unassigned filter is a word rather than the grammar's token", () => {
  expect(filterChips({ ...NO_FILTERS, assignee: "none" })[0]?.value).toBe("Unassigned");
});

// THE COLUMN A BOARD WAS NARROWED TO is named by its own AXIS, which is the
// same resolver the column head uses.
test("a board narrowed to one column is chipped by that column's axis", () => {
  const chip = filterChips(
    { ...NO_FILTERS, groupBy: "assignee", group: "ada" },
    { seatName: () => "Ada Okonkwo" },
  )[0];
  expect(chip?.label).toBe("Assignee");
  expect(chip?.value).toBe("Ada Okonkwo");
  // AND THE UNSET COLUMN IS NAMED BY ITS AXIS, not left unchipped: a board
  // narrowed to Unassigned is a narrowed board, and a chip is the only thing
  // that says so and the only way off it.
  const unset = filterChips({ ...NO_FILTERS, groupBy: "assignee", group: "" })[0];
  expect(unset?.label).toBe("Assignee");
  expect(unset?.value).toBe("Unassigned");
});

// ONE VALUE OF ONE AXIS, split out of `groupLabel` because two surfaces ask it
// and only one of them holds a group: a column head has the answer the engine
// returned, and a chip has nothing but the key out of the URL.
test("an axis names its own empty key", () => {
  expect(axisLabel("assignee", "")).toBe("Unassigned");
  expect(axisLabel("tag", "")).toBe("Untagged");
  expect(axisLabel("status", "")).toBe("No status");
});

// A UNIT KEY IS THE ONE AXIS THIS CLIENT CANNOT NAME FOR ITSELF. What a row
// holds is the unit's `id` on a company that set one — a word chosen so that a
// rename moves nothing — and the anonymous org projection carries no ids, so
// the engine's own column label is the only name for it. Given one, a chip and
// the heading it was cut from say the same word; without one the key stands,
// which is what the address holds and what the filter takes.
test("a unit reads by the name its answer gave, and by its key otherwise", () => {
  expect(axisLabel("unit", "eng")).toBe("eng");
  expect(axisLabel("unit", "eng", { unitName: () => "Engineering" })).toBe("Engineering");
  expect(axisLabel("routing_unit", "eng", { unitName: () => "" })).toBe("eng");
  expect(axisLabel("unit", "")).toBe("No unit");
});

// AND THE TEAM'S OWN COLUMN ROUND-TRIPS, which is the whole of what a unit
// column's overflow link does: the engine now heads that column with the
// team's NAME over a key that is its `id`, so a patch built from the label
// would narrow to a value no row holds. The patch carries the column's KEY,
// the engine folds either spelling onto it, and the chip reads the name back
// through the same answer the heading came from — which is how `ItemsView`
// builds `unitName`. Written the other way round, following "12 more →" out of
// the Engineering column landed on an empty list chipped "Engineering".
test("a unit column's overflow carries the key and chips the name", () => {
  const column = { key: "eng", label: "Engineering", count: 12, rows: [] };
  expect(groupLabel("unit", column)).toBe("Engineering");

  const patch = filterPatchForGroup("unit", column.key);
  expect(patch).toEqual({ shape: "list", group_by: "unit", group: "eng" });

  // THE ANSWER IS WHAT NAMES IT, exactly as the screen asks: the column whose
  // key the address holds.
  const unitName = (key: string) => (key === column.key ? column.label : "");
  expect(axisLabel("unit", patch.group ?? "", { unitName })).toBe("Engineering");
});

// AND A TEAM IS AN ORDINARY FILTER KEY, arriving from an item's own "Filed
// into" line rather than from a control: it narrows the query, it carries a
// chip, and the chip clears it like any other.
test("a unit filter is one chip that clears its own key", () => {
  const chips = filterChips(
    { ...NO_FILTERS, unit: "eng" },
    { unitName: (key) => (key === "eng" ? "Engineering" : "") },
  );
  expect(chips.map((c) => c.param)).toEqual(["unit"]);
  expect(chips[0]?.value).toBe("Engineering");
  expect(anyFilter({ ...NO_FILTERS, unit: "eng" })).toBe(true);
});

// ---------------------------------------------------------------------------
// The scope segment
// ---------------------------------------------------------------------------

// ONE SPELLING OF THE SCOPE MAPPING, because two readers turn on it: the query
// builder writes the key and `scopeOf` reads it back off a saved view. Written
// twice it drifts silently — a segment whose group nothing reads back snaps the
// control to the wrong value over a query that is narrowing correctly. The
// lanes a board draws were a third reader until the engine started deriving
// them from its own predicate.
test("the scope segment and the query read one mapping", () => {
  for (const scope of SCOPES) {
    const params = buildItemsParams({
      container: "workspace",
      shape: "board",
      view: {},
      filters: { ...NO_FILTERS, scope },
    });
    // READ BACK THROUGH THE VIEW'S OWN PARAMS, which is what a saved view
    // holds: Recent is `closed_since` rather than a group, and read through
    // the group alone it came back as All.
    expect(scopeOfParams(params as Record<string, unknown>), scope).toBe(scope);
    expect(params.status_group ?? "", scope).toBe(SCOPE_GROUPS[scope]);
    // ONE SEGMENT, ONE QUESTION ABOUT FINISHED WORK: the engine refuses
    // `closed_since` beside `show_closed`, so Recent carries only the one and
    // every other segment never the other.
    if (scope === "recent") {
      expect(params.closed_since).toBe(RECENT_SINCE);
      expect(params.show_closed).toBeUndefined();
    } else {
      expect(params.closed_since).toBeUndefined();
    }
  }
});

// ---------------------------------------------------------------------------
// The host's own lock
// ---------------------------------------------------------------------------

// A LOCKED NARROWING IS THE LAST WORD, on every branch and over every other
// source of the same key. `#/me`'s Queue IS one person's work, so a
// saved default, a custom field or a hand-edited `?assignee=` must not widen
// it past that person — and three of this builder's branches return early, so
// a lock written inside one of them is a lock two shapes do not have.
test("the host's lock outranks every other source of the key it names", () => {
  const shapes: Shape[] = ["list", "table", "board", "calendar", "timeline"];
  for (const shape of shapes) {
    const params = buildItemsParams({
      container: "workspace",
      shape,
      // A view that saved somebody ELSE's work, and a reader who typed a
      // third handle on the address: neither may reach the wire.
      view: { assignee: "rui" },
      filters: { ...NO_FILTERS, assignee: "cto" },
      range: shape === "calendar" ? { from: "2026-03-01", to: "2026-04-05" } : undefined,
      lock: { assignee: "ada" },
    });
    expect(params.assignee, shape).toBe("ada");
  }
});

// AND AN ASKER'S LOCK IS THE PERSON, ON EVERY SHAPE — under that one name.
// Asked by me is held to the questions somebody is waiting on, recorded under
// the asker's own record name; a branch that dropped the asker answered with
// the whole company's work. And NO `viewer` rides with it: the engine refuses
// that key on every question (whose record a read is about is never a typed
// name), so a lock that still sent one turned the whole section into a
// refusal.
test("an asker's lock carries the asker and nothing naming a viewer, on every shape", () => {
  const shapes: Shape[] = ["list", "table", "board", "calendar", "timeline"];
  for (const shape of shapes) {
    const params = buildItemsParams({
      container: "workspace",
      shape,
      view: { asked_by: "rui" },
      filters: { ...NO_FILTERS, assignee: "cto" },
      range: shape === "calendar" ? { from: "2026-03-01", to: "2026-04-05" } : undefined,
      lock: { asked_by: "ada" },
    });
    expect(params.asked_by, shape).toBe("ada");
    expect("viewer" in params, shape).toBe(false);
    // THE ASSIGNEE STAYS THE READER'S OWN FILTER under an asker's lock.
    expect(params.assignee, shape).toBe("cto");
  }
  expect(askedByParams("ada")).toEqual({ asked_by: "ada" });
});

// AND NO LOCK LEAVES THE KEY ALONE, which is what keeps `#/worklet` the screen it
// was: the assignee filter there is a chip a reader added and can take off.
test("without a lock the assignee is whatever the reader and the view said", () => {
  expect(
    buildItemsParams({
      container: "workspace",
      shape: "list",
      view: { assignee: "rui" },
      filters: { ...NO_FILTERS, assignee: "cto" },
    }).assignee,
  ).toBe("cto");
  expect(
    buildItemsParams({
      container: "workspace",
      shape: "list",
      view: { assignee: "rui" },
      filters: NO_FILTERS,
    }).assignee,
  ).toBe("rui");
});

// A HOST OPENS THE LIST AND DOES NOT SET IT. Its parameters fill the same slot
// a saved view's do, so the reader's own arrangement overrides them — a host
// whose defaults could not be overridden would be a Display menu that lies.
test("a host's defaults are overridden by the reader's own arrangement", () => {
  const opens = { group_by: "due:bucket", sort: "due" };
  const asOpened = buildItemsParams({
    container: "workspace",
    shape: "list",
    view: opens,
    filters: NO_FILTERS,
    lock: { assignee: "ada" },
  });
  expect(asOpened.group_by).toBe("due:bucket");
  expect(asOpened.sort).toBe("due");

  const rearranged = buildItemsParams({
    container: "workspace",
    shape: "list",
    view: opens,
    filters: { ...NO_FILTERS, groupBy: "status", sort: "-priority" },
    lock: { assignee: "ada" },
  });
  expect(rearranged.group_by).toBe("status");
  expect(rearranged.sort).toBe("-priority");
  // AND THE LOCK SURVIVES THE REARRANGEMENT, which is the whole point of it
  // being applied after the branch rather than inside it.
  expect(rearranged.assignee).toBe("ada");
});

// ---------------------------------------------------------------------------
// The lanes a board draws and the bands a list draws
// ---------------------------------------------------------------------------

// A BOARD DRAWS EVERY LANE AND A LIST DRAWS ONLY THE BANDS THAT HOLD SOMETHING.
// The engine mints the empty lanes on a closed axis so a board is the shape of
// the process; a list is runs of rows under headings, and a heading over
// nothing separates nothing from nothing. Two drawings of one answer.
test("a list keeps only the bands that hold rows, or lanes of their own", () => {
  const groups = [
    group("todo", { count: 1, rows: [row("1")] }),
    group("in_progress", { count: 0, rows: [] }),
    group("in_review", { count: 0, rows: [], subgroups: [group("high", { count: 0, rows: [] })] }),
  ];
  expect(bandsOf(groups).map((g) => g.key)).toEqual(["todo", "in_review"]);
  expect(bandsOf([])).toEqual([]);
});

// "NOTHING MATCHES" IS THE FILTER-MISS SENTENCE, and it was drawn over an
// unfiltered board. An empty scope is a different fact with a different
// remedy, and the scope segment — always set to something — decides WHICH of
// the three, never whether the filter sentence is due.

// A BOARD LISTS "STATUS" ONCE. The menu used to list a `""` row labelled
// "Status" ahead of the status axis itself — two rows reading one word with
// different URL effects — and a project axis only where the engine takes it.
test("the grouping picker offers each axis once, and project at workspace scope only", () => {
  const board = groupAxisOptions("board", true);
  expect(board.filter((o) => o.label === "Status")).toHaveLength(1);
  expect(board.some((o) => o.value === "")).toBe(false);
  expect(board.some((o) => o.value === "project")).toBe(true);
  expect(groupAxisOptions("board", false).some((o) => o.value === "project")).toBe(false);
  // EVERY OTHER SHAPE CAN BE UNGROUPED, so it leads with that.
  expect(groupAxisOptions("list", true)[0]).toEqual({ value: "", label: "No grouping" });
  // AND THE SECOND AXIS NEVER OFFERS THE FIRST, which the engine refuses.
  expect(secondAxisOptions("status", true).some((o) => o.value === "status")).toBe(false);
  expect(secondAxisOptions("status", true)[0]?.value).toBe("");
});

// THE UNFINISHED WORK IS WAITING AND STARTED TOGETHER. The engine sends the two
// apart and no longer sends their sum, so a surface asking "how much is left"
// reads it here — and a sum that dropped either half would under-count every
// project whose work is in progress.
test("unfinished work is the waiting and the started together", () => {
  expect(unfinished({ todo: 4, active: 3, done: 9, closed: 2 })).toBe(7);
});

// A TARGET IS A DAY, and drawn as the same day wherever the reader is: parsed as
// UTC midnight it would be the 17th anywhere west of Greenwich.
test("a target day is drawn as that calendar day", () => {
  expect(targetLabel("2026-12-18")).toBe(
    new Date(2026, 11, 18).toLocaleDateString(undefined, {
      day: "numeric",
      month: "short",
      year: "numeric",
    }),
  );
  // A VALUE THAT IS NOT A DAY IS SHOWN AS SENT, rather than as the epoch.
  expect(targetLabel("soon")).toBe("soon");
});

// A STATUS'S HUE IS ITS GROUP'S. Amber is the product's word for NEEDS YOU —
// a seat parked on a question, a decision waiting — and `in_review` drew it,
// so every task in review read as a task waiting on the reader.
test("a status is coloured by its group, and review is work moving", () => {
  expect(STATUS_TONE.in_progress).toBe("info");
  expect(STATUS_TONE.in_review).toBe(STATUS_TONE.in_progress);
  expect(STATUS_TONE.done).toBe("positive");
  // Finished without being delivered claims no delivery.
  expect(STATUS_TONE.cancelled).toBe("neutral");
  expect(STATUS_TONE.todo).toBe("neutral");
  expect(STATUS_TONE.closed).toBe("neutral");
  // And no status the tracker ships is drawn in the NEEDS-YOU hue.
  expect(Object.values(STATUS_TONE)).not.toContain("caution");
  expect(Object.keys(STATUS_TONE)).toHaveLength(STATUSES.length);
});

// THE CHART EPOCH IS NEVER A CLAUSE A PERSON READS: beside a real change it is
// dropped, and alone it is the chart being re-applied.
test("a project's chart epoch is bookkeeping, never printed", () => {
  const epoch = { chart_epoch: { from: "1790538626", to: "1790538628" } };
  const project = { kind: "project_updated", subject_kind: "project", subject_id: "ENG" };
  expect(describeChange(record({ ...project, fields: epoch }), {})).toBe("Org chart re-applied");
  const mixed = describeChange(
    record({ ...project, fields: { ...epoch, name: { from: "Core", to: "Platform" } } }),
    {},
  );
  expect(mixed).not.toMatch(/epoch|1790538626/i);
  expect(mixed).toContain("Platform");
  // AND ONLY CONSECUTIVE ONES FOLD.
  const lines = foldChartReapplies([
    record({ ...project, id: "a", project: "ENG", fields: epoch }),
    record({ ...project, id: "b", project: "PROD", fields: epoch }),
    record({ id: "c", fields: { status: { from: "todo", to: "done" } } }),
    record({ ...project, id: "d", project: "ENG", fields: epoch }),
  ]);
  expect(lines.map((l) => (l.kind === "reapply" ? l.projects.join("+") : "record"))).toEqual([
    "ENG+PROD",
    "record",
    "ENG",
  ]);
});

// A SAVED VIEW'S RECORD IS ITS STORAGE — container, rank, a params blob — and
// the log said "Params: – → blocked=true, Rank: – → a1". What a person did was
// save a view under a name, or change one.
test("a saved view's change is named by the view, not by its storage", () => {
  const saved = record({
    kind: "view_saved",
    fields: {
      name: { from: "", to: "Blocked, org-wide" },
      params: { from: "", to: "blocked=true" },
      rank: { from: "", to: "a1" },
    },
  });
  expect(describeChange(saved, {})).toBe("Saved the view “Blocked, org-wide”");
  const renamed = record({ kind: "view_saved", fields: { name: { from: "A", to: "B" } } });
  expect(describeChange(renamed, {})).toBe("Renamed the view “A” to “B”");
  const changed = record({ kind: "view_saved", fields: { params: { from: "a", to: "b" } } });
  expect(describeChange(changed, {})).toBe("Changed a saved view");
});

// A TURN'S TASK CARRIES NO COLLISION FLAG: it is the turn's record, not a
// tracker row, so its key may be one another task claimed first. A task is
// therefore addressed by its id, which every question about a task takes, and
// another tracker's item not at all: Worklet may have a task of the same key.
test("a turn's task is addressed by its id, and another tracker's item not at all", () => {
  const worklet = { backend: "native", id: "t-dup", key: "ENG-7", project: "ENG" };
  expect(turnAddress(worklet)).toBe("t-dup");
  expect(turnAddress({ ...worklet, id: "" })).toBe("ENG-7");
  for (const other of [
    { backend: "desk", id: "10042", key: "ENG-7" },
    { backend: "desk", id: "i-7", key: "desk/ENG-7" },
    null,
    undefined,
  ]) {
    expect(turnItem(other), other?.backend).toBeNull();
    expect(turnAddress(other), other?.backend).toBe("");
  }
  // An answer about the task is the answer to the question either way.
  expect(answersAddress("t-dup", "t-dup", "ENG-7")).toBe(true);
  expect(answersAddress("OPS-3", "", "OPS-3")).toBe(true);
  expect(answersAddress("t-dup", "t-claimant", "ENG-7")).toBe(false);
  expect(answersAddress("", "", "")).toBe(false);
});

// A CITED TASK'S LABEL IS DRAWN WITHOUT THE KEY BEFORE IT, by the rule the
// engine stores it by: one case table, read by both, so a label stored before
// the engine stripped it ("GP-20 GP-20 sitemap fix") reads once too.
//
// Mutation: return the label as given and every stripping case fails.
test("an evidence label loses a leading copy of the task's key, by the engine's own cases", () => {
  const table = JSON.parse(
    readFileSync(
      join(process.cwd(), "..", "internal", "worklet", "testdata", "evidence_labels.json"),
      "utf8",
    ),
  ) as { keys: string[]; cases: { label: string; want: string }[] };
  expect(table.cases.length).toBeGreaterThanOrEqual(10);
  for (const c of table.cases) expect(labelAfterKey(c.label, table.keys), c.label).toBe(c.want);
});

// A FINISHED TASK IS NOT HELD UP. The engine's bit stays the edge fact; the state
// a reader sees is about work that can still move. `status` answers where a row
// carries no group.
test("only open work reads as blocked", () => {
  expect(readsBlocked({ blocked: true, status_group: "active" })).toBe(true);
  expect(readsBlocked({ blocked: true, status: "todo" })).toBe(true);
  expect(readsBlocked({ blocked: true, status_group: "done" })).toBe(false);
  expect(readsBlocked({ blocked: true, status: "cancelled" })).toBe(false);
  expect(readsBlocked({ blocked: true, status_group: "closed" })).toBe(false);
  expect(readsBlocked({ status_group: "active" })).toBe(false);
});

// THE GROUPING IS ONE FAMILY OF KEYS, written whole for every shape. Each shape
// used to delete the keys it did not draw one at a time, and the ones it forgot
// rode in from a saved view: the engine refuses a `group_limit` or a `group`
// with no `group_by`, and a `subgroup` with no `group_by2`, so the whole list
// answered a refusal.
test("a view's grouping keys never outlive the axis they qualify", () => {
  const view = {
    group_by: "status",
    group: "todo",
    group_limit: "20",
    group_by2: "assignee",
    subgroup: "ana",
  };
  const grouped = ["group_by", "group", "group_limit", "group_by2", "subgroup"];
  const keys = (params: Record<string, unknown>) =>
    grouped.filter((key) => params[key] !== undefined);
  // NO GROUPING on a list: nothing of the family is sent.
  const off = { ...NO_FILTERS, groupBy: EXPLICIT_NONE };
  expect(keys(build({ shape: "list", view, filters: off }))).toEqual([]);
  expect(keys(build({ shape: "timeline", view, filters: off }))).toEqual([]);
  expect(keys(build({ shape: "calendar", view }))).toEqual([]);
  // A BOARD draws every column and no lanes.
  expect(keys(build({ shape: "board", view }))).toEqual(["group_by", "group_limit"]);
  // A TIMELINE draws one axis: its column, never a lane.
  expect(keys(build({ shape: "timeline", view }))).toEqual(["group_by", "group", "group_limit"]);
  // THE LIST keeps the whole family while the axes are the view's own.
  expect(keys(build({ shape: "list", view }))).toEqual(grouped);
  // AND A NARROWING BELONGS TO ITS AXIS: regrouped, the view's column and
  // lane name values the new axes do not have.
  const regrouped = build({
    shape: "list",
    view,
    filters: { ...NO_FILTERS, groupBy: "priority", groupBy2: "type" },
  });
  expect(keys(regrouped)).toEqual(["group_by", "group_limit", "group_by2"]);
  // THE READER'S OWN COLUMN, including the unset one, is sent on its presence.
  const unset = build({
    shape: "list",
    filters: { ...NO_FILTERS, groupBy: "assignee", group: "" },
  });
  expect(unset.group).toBe("");
});

// A NARROWING A SHAPE DOES NOT SEND SAYS SO on its chip, rather than standing
// in the row as though it applied: a board draws every column, a calendar's
// window is its own `due`.
test("a chip the shape sets aside says why", () => {
  const filters = { ...NO_FILTERS, groupBy: "status", group: "done", due: "overdue" };
  const inert = (shape: Shape) =>
    Object.fromEntries(filterChips(filters, {}, shape).map((c) => [c.param, c.inert]));
  expect(inert("list")).toEqual({ due: undefined, group: undefined });
  expect(inert("board")).toEqual({ due: undefined, group: "not on a board" });
  expect(inert("calendar")).toEqual({ due: "not on the calendar", group: "not on the calendar" });
});

// AN ARCHIVED PROJECT'S OWN TASKS ARE ITS ANSWER: the engine leaves archived
// work out unless asked, scoped to that project included, so its Tasks lens
// drew nothing over a project still counting its tasks.
test("an archived project's own list asks for its archived work", () => {
  expect(build({ shape: "list", archivedContainer: true }).archived).toBe("true");
  expect(build({ shape: "list" }).archived).toBeUndefined();
  // A VIEW'S OWN CHOICE IS ITS AUTHOR'S.
  expect(
    build({ shape: "list", archivedContainer: true, view: { archived: "only" } }).archived,
  ).toBe("only");
});

// A PAGE OPENED BY ANOTHER OF THE TASK'S NAMES MOVES TO ITS ADDRESS: a key a
// move left it, its id while it has a key, a key typed in lower case. Never a
// name the answer does not carry, which is an answer to the address before.
test("a task's page moves to its address from another of its names, and only from one", () => {
  const moved = {
    task: { id: "t-1", key: "LEAD-43", former_keys: ["ENG-56"] },
  } as unknown as Parameters<typeof movedAddress>[1];
  expect(movedAddress("ENG-56", moved)).toBe("LEAD-43");
  expect(movedAddress("t-1", moved)).toBe("LEAD-43");
  expect(movedAddress("lead-43", moved)).toBe("LEAD-43");
  expect(movedAddress("LEAD-43", moved)).toBeNull();
  expect(movedAddress("ENG-57", moved)).toBeNull();
  // A DUPLICATE OF A KEY IS ADDRESSED BY ITS ID, and its key is not its name.
  const duplicate = {
    task: { id: "t-2", key: "ENG-5" },
    key_collision: true,
  } as unknown as Parameters<typeof movedAddress>[1];
  expect(movedAddress("t-2", duplicate)).toBeNull();
  expect(movedAddress("ENG-5", duplicate)).toBeNull();
});

// WATCH AND UNWATCH ARE ONE GESTURE OVER TWO SETS: the maker joins `watchers`
// and leaves `muted`, or the reverse, in one record. Worded set by set it read
// "Jane Founder added Jane Founder to the muted and removed Jane Founder from
// the watchers". Mutation: drop the actor from [changeClauses] and the set
// words come back.
test("a person's own Watch and Unwatch read as the gesture, never as set edits", () => {
  const ctx: LabelContext = { seatName: (h) => (h === "jane" ? "Jane Founder" : h) };
  const unwatch = {
    watchers: { from: "", to: "", removed: ["jane"] },
    muted: { from: "", to: "", added: ["jane"] },
  };
  const watch = {
    watchers: { from: "", to: "", added: ["jane"] },
    muted: { from: "", to: "", removed: ["jane"] },
  };
  expect(changeClauses(unwatch, ctx, "jane")).toEqual(["stopped watching"]);
  expect(changeClauses(watch, ctx, "jane")).toEqual(["started watching"]);
  expect(describeChange(record({ kind: "watchers", actor: "jane", fields: unwatch }), ctx)).toBe(
    "Stopped watching",
  );
  expect(describeChange(record({ kind: "watchers", actor: "jane", fields: watch }), ctx)).toBe(
    "Started watching",
  );
  // UNWATCHING A TASK ONE NEVER WATCHED moves the muted set alone.
  expect(changeClauses({ muted: { added: ["jane"] } }, ctx, "jane")).toEqual(["stopped watching"]);
  // SOMEBODY ELSE'S MOVE keeps its set's words, and nobody reads "the muted".
  expect(changeClauses({ watchers: { added: ["ada"] } }, ctx, "jane")).toEqual([
    "added ada to the watchers",
  ]);
  expect(changeClauses({ muted: { added: ["ada"] } }, ctx, "jane")).toEqual(["muted it for ada"]);
  expect(
    describeChange(
      record({
        kind: "watchers",
        actor: "jane",
        fields: { muted: { from: "", to: "", added: ["ada"] } },
      }),
      ctx,
    ),
  ).toBe("Muted for ada");
  // AND THE GESTURE IS SAID BESIDE WHATEVER ELSE THE RECORD MOVED.
  expect(changeClauses({ ...watch, watchers: { added: ["jane", "ada"] } }, ctx, "jane")).toEqual([
    "started watching",
    "added ada to the watchers",
  ]);
});

// A DAY IN A SENTENCE IS THE COMPANY'S: "set the due date to Nov 30" for a day
// picked as the 30th, read here in Berlin west of a Tokyo company, where its
// midnight is the afternoon of the 29th. Mutation: read it on the reader's
// clock and the sentence names the 29th.
test("a due or start date in a sentence is the company's day", () => {
  const ctx: LabelContext = { zone: "Asia/Tokyo" };
  expect(changeClauses({ due: { from: "", to: "2026-11-29T15:00:00Z" } }, ctx)).toEqual([
    "set the due date to Nov 30, 2026",
  ]);
  expect(
    describeChange(
      record({ kind: "fields", fields: { start: { from: "", to: "2026-11-19T15:00:00Z" } } }),
      ctx,
    ),
  ).toBe(`Start: ${EMPTY_VALUE} → Nov 20, 2026`);
});

// ONE BUILDER OF A FEED'S LABELS, so no feed drops what its answers name.
test("a change feed's labels resolve every page's task keys, the later page winning", () => {
  const labels = changeLabels(
    { viewer: "jane" },
    [{ "t-1": "ENG-1", "t-2": "OLD-2" }, undefined, { "t-2": "ENG-2" }],
    "Asia/Tokyo",
  );
  expect(labels.taskKey?.("t-1")).toBe("ENG-1");
  expect(labels.taskKey?.("t-2")).toBe("ENG-2");
  expect(labels.taskKey?.("t-9")).toBe("");
  expect(labels.zone).toBe("Asia/Tokyo");
  expect(labels.viewer).toBe("jane");
  expect(changeActor(record({ actor: "jane" }), { seatName: () => "Jane Founder" })).toBe(
    "Jane Founder",
  );
  expect(changeActor(record({ actor: "node-1", actor_kind: "system" }), {})).toBe("the engine");
});
