/**
 * The Inbox's rules as values: the rows, where the selection goes once an
 * item is settled, what a notice is called, the read position "Mark all
 * read" sends, the snooze presets and the quiet sentences.
 */

import { describe, expect, expectTypeOf, test } from "vitest";
import type { InboxRowKey } from "~/app/routes.ts";

import {
  answerWords,
  answeredQuestion,
  answeredRows,
  artifactCard,
  artifactRowKey,
  artifactWords,
  ASK_HEADING,
  askContext,
  askHeadline,
  askPreview,
  askQuestion,
  changeCard,
  changeGate,
  classesLine,
  earlierOf,
  closedReplyPlaceholder,
  followThrough,
  holdingLead,
  measuredLine,
  findingsLine,
  inboxQuiet,
  inboxResources,
  inboxSelection,
  inboxRows,
  legacyRowKey,
  nextAfter,
  noticeKeyRecord,
  noticeFloor,
  noticeNote,
  noticeRows,
  noticeText,
  noticeTitle,
  pairAnswered,
  readThrough,
  rowItem,
  rowKey,
  rowName,
  rowNamed,
  rowWho,
  snoozePresets,
  type InboxRow,
} from "./model.ts";
import type { DecisionSubject } from "~/lib/decisions.ts";
import type {
  AgentRow,
  AnsweredRun,
  AnsweredWorkAsk,
  ArtifactInboxNotice,
  CodeInboxNotice,
  ExecutorRow,
  InboxAnswer,
  InboxNotice,
  WorkAskRow,
  WorkInboxNotice,
} from "~/protocol/index.ts";
import { itemAddress } from "~/lib/work.ts";
import { indexOrg } from "~/lib/seats.ts";
import { withDerived } from "~/test/org.ts";

function notice(id: string, extra: Partial<WorkInboxNotice> = {}): WorkInboxNotice {
  return {
    record_id: id,
    log_seq: 1,
    log_stream: "CREWLET_TRACKER_LOG",
    log_generation: 1,
    at: "2026-09-27T10:00:00Z",
    reason: "watcher",
    primary: false,
    addressed: false,
    kind: "comment",
    subject_id: "t",
    reply_to_you: false,
    read: false,
    ...extra,
  };
}

/** A tracker notice as the composed inbox carries it. */
function composed(n: WorkInboxNotice): InboxNotice {
  return {
    source: "tracker",
    record_id: n.record_id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: n.kind,
    subject: { id: n.subject_id, key: n.subject_key },
    read: n.read,
    extra: n,
  };
}

/** A code notice as the composed inbox carries it. */
function codeNotice(id: string, extra: Partial<CodeInboxNotice> = {}): InboxNotice {
  const n: CodeInboxNotice = {
    record_id: id,
    log_seq: 7,
    log_stream: "CREWLET_CODE_LOG",
    log_generation: 1,
    at: "2026-09-27T11:00:00Z",
    reason: "review_requested",
    primary: true,
    addressed: true,
    repo: "web",
    change_id: "change-1",
    change_ref: "web!42",
    change: { title: "Retry the upload once", state: "open" },
    read: false,
    ...extra,
  };
  return {
    source: "code",
    record_id: n.record_id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: "change",
    subject: { id: n.change_id, key: n.change_ref, title: n.change?.title },
    read: n.read,
    extra: n,
  };
}

/** A comment on an artifact as the artifacts' own notice carries it. */
function artifactExtra(id: string, extra: Partial<ArtifactInboxNotice> = {}): ArtifactInboxNotice {
  return {
    record_id: id,
    log_seq: 9,
    log_stream: "CREWLET_ARTIFACTS_LOG",
    log_generation: 1,
    at: "2026-09-27T12:00:00Z",
    reason: "owner",
    primary: true,
    addressed: false,
    op: "comment_open",
    artifact: "art-1",
    thread: "th-1",
    remark: "The **Q3** numbers look off",
    excerpt: "The **Q3** numbers look off",
    actor: "maya",
    actor_kind: "human",
    title: "Q3 plan",
    artifact_kind: "doc",
    read: false,
    ...extra,
  };
}

/** A comment on an artifact as the composed inbox carries it. */
function artifactNotice(id: string, extra: Partial<ArtifactInboxNotice> = {}): InboxNotice {
  const n = artifactExtra(id, extra);
  const notice: InboxNotice = {
    source: "artifacts",
    record_id: n.record_id,
    position: { stream: n.log_stream, generation: n.log_generation, seq: n.log_seq },
    at: n.at,
    reason: n.reason,
    primary: n.primary,
    addressed: n.addressed,
    kind: "comment",
    subject: { id: n.artifact, title: n.title },
    actor: n.actor,
    actor_kind: n.actor_kind,
    read: n.read,
    extra: n,
  };
  if (n.excerpt !== undefined) notice.excerpt = n.excerpt;
  return notice;
}

const ASK_ROW = {
  id: "t",
  key: "LEAD-12",
  project: "LEAD",
  title: "Q4 release plan",
  type: "task",
  status: "todo",
  comment: "c-12",
  asked_by: "cto",
  asked_at: "2026-09-27T09:00:00Z",
  body: "2.4 is scheduled for Thursday.",
  answer_with: "",
  decision: {
    question: "Hold the release?",
    options: [
      { id: "a", label: "A" },
      { id: "b", label: "B" },
    ],
    role: "approver",
  },
} as unknown as WorkAskRow;

const ASK: DecisionSubject = { kind: "ask", at: "2026-09-27T09:00:00Z", ask: ASK_ROW };

describe("the rows", () => {
  test("an ask's notices ride on its row in Needs you and leave Updates", () => {
    const rows = inboxRows({
      subjects: [ASK],
      conditions: [],
      notices: [
        composed(notice("r-1", { ask: { comment: "c-12", asked_of: "jane", open: true } })),
        composed(notice("r-2")),
      ],
    });
    expect(rows.needs).toHaveLength(1);
    expect(
      rows.needs[0]!.kind === "decision" && rows.needs[0]!.notices.map((n) => n.record_id),
    ).toEqual(["r-1"]);
    expect(rows.updates.map((r) => r.key)).toEqual(["notice:r-2"]);
  });

  // AN ITEM OF THE READER'S NOBODY IS MOVING WAITS ON THEM (ADR-0162): its
  // notice is listed in Needs you after the decisions, never in the closed
  // Updates group, until it is read.
  test("a notice that an item is not moving is in Needs you, not Updates", () => {
    const rows = inboxRows({
      subjects: [ASK],
      conditions: [],
      notices: [
        composed(notice("r-flow", { reason: "flow", kind: "flow", primary: true })),
        composed(notice("r-2")),
      ],
    });
    expect(rows.needs.map((r) => r.key)).toEqual([rows.needs[0]!.key, "notice:r-flow"]);
    expect(rows.needs[0]!.kind).toBe("decision");
    expect(rows.updates.map((r) => r.key)).toEqual(["notice:r-2"]);
  });

  test("Earlier lists only what is read, since the engine answers read and unread alike", () => {
    expect(
      earlierOf(
        [notice("a"), notice("b", { read: true }), notice("c", { read: true })].map(composed),
      ).map((n) => n.record_id),
    ).toEqual(["b", "c"]);
  });

  test("a code notice is a change row, keyed apart from every tracker record", () => {
    const rows = noticeRows([composed(notice("r-1")), codeNotice("r-1")]);
    expect(rows.map((r) => [r.kind, r.key])).toEqual([
      ["notice", "notice:r-1"],
      ["change", "change:r-1"],
    ]);
    expect(rowName(rows[1]!, null)).toBe("web!42");
  });

  // A COMMENT ON AN ARTIFACT IS A ROW OF ITS OWN, keyed behind its own prefix.
  // Mutation: key it by its bare record id, and it names the Worklet row too.
  test("an artifact notice is an artifact row, keyed apart from every other source's", () => {
    const rows = noticeRows([composed(notice("r-1")), codeNotice("r-1"), artifactNotice("r-1")]);
    expect(rows.map((r) => [r.kind, r.key])).toEqual([
      ["notice", "notice:r-1"],
      ["change", "change:r-1"],
      ["artifact", "artifact:r-1"],
    ]);
    expect(artifactRowKey("r-1")).toBe("artifact:r-1");
  });
});

// A COMMENT ON AN ARTIFACT, as its row and its card say it: who did what to
// which artifact, the remark as words, why it reached the reader, and where
// the thread stands, with the address that opens the artifact on it.
describe("a comment on an artifact", () => {
  const index = indexOrg(
    withDerived({
      name: "Acme",
      roles: [
        { handle: "maya", name: "Maya Ops", kind: "human" },
        { handle: "cto", name: "CTO", kind: "agent" },
      ],
    }) as never,
  );
  const row = (extra: Partial<ArtifactInboxNotice> = {}): InboxRow => ({
    kind: "artifact",
    key: "artifact:a-1",
    at: "2026-09-27T12:00:00Z",
    notice: artifactExtra("a-1", extra),
  });

  // Mutation: word a resolve as a comment, or draw the remark as markup.
  test("says what its author did to the artifact, and the remark as plain words", () => {
    expect(artifactWords(artifactExtra("a-1"))).toEqual({
      did: "commented on Q3 plan",
      on: "commented on",
      heading: "Commented",
      excerpt: "The Q3 numbers look off",
    });
    const did = (op: ArtifactInboxNotice["op"]) =>
      artifactWords(artifactExtra("a-1", { op, excerpt: undefined }));
    expect(did("comment_reply").did).toBe("commented on Q3 plan");
    expect(did("comment_resolve")).toEqual({
      did: "resolved a comment on Q3 plan",
      on: "resolved a comment on",
      heading: "Resolved a comment",
    });
    expect(did("comment_reopen")).toEqual({
      did: "reopened a comment on Q3 plan",
      on: "reopened a comment on",
      heading: "Reopened a comment",
    });
  });

  test("is from whoever wrote it, drawn as the seat they write as", () => {
    expect(rowWho(row(), index)?.name).toBe("Maya Ops");
    expect(rowWho(row({ actor: "cto", actor_kind: "agent" }), index)?.kind).toBe("agent");
    expect(rowWho(row({ actor: "crewlet", actor_kind: "system" }), index)).toBeNull();
  });

  test("is about no task, and names no record the page context reads", () => {
    expect(rowItem(row())).toBeNull();
    expect(rowKey(row())).toBe("");
    expect(inboxSelection(row())).toBeNull();
  });

  // Mutation: say why in Worklet's phrases, and "owner" reads as raw words.
  test("says why it reached the reader in its own words", () => {
    const why = (reason: string) =>
      artifactCard(artifactExtra("a-1", { reason: reason as ArtifactInboxNotice["reason"] }), index)
        .why;
    expect(why("owner")).toBe("On your artifact");
    expect(why("mention")).toBe("Mentioned you");
    expect(why("participant")).toBe("In a thread you're in");
    expect(why("assignee")).toBe("For your work item");
    // A REASON A NEWER ENGINE RECORDS is said in its own words.
    expect(why("follower_added")).toBe("follower added");
  });

  // Mutation: open the artifact without its panel or its thread.
  test("opens the artifact on its comments, at its thread", () => {
    expect(artifactCard(artifactExtra("a-1"), index).href).toBe(
      "#/artifacts/art-1?panel=comments&thread=th-1",
    );
  });

  // Mutation: say "Open" for a resolved thread, or drop who resolved it.
  test("says where the thread stands, where the read carried it", () => {
    expect(artifactCard(artifactExtra("a-1"), index).thread).toBeNull();
    const open = artifactCard(
      artifactExtra("a-1", {
        thread_state: { status: "open", version: 2, quote: "Revenue grew 12%", remarks: 3 },
      }),
      index,
    ).thread;
    expect(open).toEqual({
      quote: "Revenue grew 12%",
      resolved: false,
      status: "Open",
      facts: "3 remarks · started on version 2",
    });
    const resolved = artifactCard(
      artifactExtra("a-1", {
        thread_state: {
          status: "resolved",
          version: 1,
          remarks: 1,
          resolved_by: "maya",
          resolved_version: 4,
        },
      }),
      index,
    ).thread;
    expect(resolved).toEqual({
      quote: "",
      resolved: true,
      status: "Resolved by Maya Ops",
      facts: "1 remark · started on version 1",
    });
  });
});

/** A code notice whole, as its card reads it from the composed notice's `extra`. */
function codeExtra(extra: Partial<CodeInboxNotice> = {}): CodeInboxNotice {
  const n = codeNotice("r-1", extra);
  if (n.source !== "code") throw new Error("codeNotice composes a code notice");
  return n.extra;
}

// THE INTENT-FIRST CARD: what the change is for — the work item it
// implements, its description — then what stands in its way, the diff one
// press away, every word of it the notice's own, with no question per card.
describe("a code notice's gate (M5)", () => {
  const HEAD = "f".repeat(40);
  const answer = (
    preconditions: {
      kind: string;
      state: string;
      detail: string;
      waits_on?: { handle: string; kind: string }[];
    }[],
    classes?: Record<string, unknown>,
  ) =>
    ({
      change: {
        repo: "web",
        number: 42,
        head: HEAD,
        revision: 2,
        readiness: { met: 0, total: preconditions.length, first: "", preconditions },
      },
      revisions: [
        {
          n: 1,
          head: "e".repeat(40),
          facts: { touched: ["a.go"], classes: { comment_only: [0], complete: true } },
        },
        {
          n: 2,
          head: HEAD,
          facts: { touched: ["a.go", "b.go", "c.go"], ...(classes ? { classes } : {}) },
        },
      ],
    }) as never;
  const check = (name: string, state: string, extra: Record<string, unknown> = {}) => ({
    repo_id: "id-web",
    oid: HEAD,
    target: "refs/heads/main",
    name,
    attempt: 1,
    state,
    ...extra,
  });
  const CHECKED = [{ kind: "check", state: "unmet", detail: "unit failed" }];

  test("names what the head's required checks measured, in durations", () => {
    const gate = changeGate(
      answer(CHECKED),
      [
        check("unit", "failed", { required: true, duration_ms: 64_000 }),
        check("lint", "passed", { duration_ms: 3_000 }),
        check("e2e", "queued", { required: true }),
      ] as never,
      "jane",
    );
    expect(gate.measured?.map(measuredLine)).toEqual(["unit failed in 1m 4s", "e2e queued"]);
  });

  test("says the head revision's classes, never an earlier one's", () => {
    expect(changeGate(answer(CHECKED), [], "jane").classes).toBe("");
    expect(
      changeGate(answer(CHECKED, { whitespace_only: [0, 1], complete: false }), [], "jane").classes,
    ).toBe("Of the 3 paths it touches, 2 change only whitespace");
    expect(classesLine({ whitespaceOnly: 0, commentOnly: 0, touched: 2, complete: true })).toBe(
      "Every path it touches changes code",
    );
    expect(classesLine({ whitespaceOnly: 0, commentOnly: 1, touched: null, complete: true })).toBe(
      "Of the paths it touches, 1 only comments; the rest change code",
    );
  });

  test("names the human paths that wait on the reader, and no one else's", () => {
    const human = {
      kind: "human_approval",
      state: "unmet",
      waits_on: [{ handle: "jane", kind: "person" }],
      detail:
        "revision 2 touches .crewlet/**, which refs/heads/main holds to a person's approval: it waits on jane",
    };
    expect(changeGate(answer([human]), [], "jane").humanPaths).toBe(human.detail);
    expect(changeGate(answer([human]), [], "ada").humanPaths).toBe("");
  });

  test("a change with no gate says nothing of one", () => {
    const gate = changeGate(
      answer([{ kind: "mergeable", state: "met", detail: "merges cleanly" }]),
      [check("unit", "passed", { required: true, duration_ms: 1 })] as never,
      "jane",
    );
    expect(gate).toEqual({ measured: null, classes: "", humanPaths: "" });
    expect(changeGate(undefined, [], "jane")).toEqual({
      measured: null,
      classes: "",
      humanPaths: "",
    });
  });
});

describe("a code notice's card", () => {
  const change = {
    title: "Retry the upload once",
    state: "open",
    work_item: { backend: "native", id: "item-7", key: "LEAD-7", project: "LEAD" },
    body: "Uploads retried twice doubled the bill",
    body_cut: true,
    agent_findings: { nit: 3, brand_new: 1, blocker: 1, major: 0 },
    readiness: { met: 3, total: 5, first: "web!42 waits on an approval from a reviewer" },
  };

  test("leads with the work item it implements, as the row's task", () => {
    const n = codeExtra({ change });
    const card = changeCard(n);
    expect(card.item).toEqual({ id: "item-7" });
    expect(card.itemKey).toBe("LEAD-7");
    const row: InboxRow = { kind: "change", key: "change:r-1", at: n.at, notice: n };
    expect(rowItem(row)).toEqual({ id: "item-7" });
    expect(rowKey(row)).toBe("LEAD-7");
    // ANOTHER TRACKER'S ITEM is no task to open, and the row still says its key.
    const elsewhere = codeExtra({
      change: { ...change, work_item: { backend: "acme_crm", id: "10042", key: "ENG-4" } },
    });
    expect(changeCard(elsewhere).item).toBeNull();
    expect(changeCard(elsewhere).itemKey).toBe("ENG-4");
    expect(rowItem({ ...row, notice: elsewhere })).toBeNull();
    expect(rowKey({ ...row, notice: elsewhere })).toBe("ENG-4");
    expect(changeCard(codeExtra()).item).toBeNull();
  });

  test("carries the description, marked where the engine cut it", () => {
    expect(changeCard(codeExtra({ change })).intent).toBe(
      "Uploads retried twice doubled the bill…",
    );
    expect(changeCard(codeExtra({ change: { ...change, body_cut: false } })).intent).toBe(
      "Uploads retried twice doubled the bill",
    );
    expect(changeCard(codeExtra()).intent).toBe("");
  });

  test("counts the open agent findings heaviest first, a weight it does not know last", () => {
    const card = changeCard(codeExtra({ change }));
    expect(card.findings).toEqual([
      { severity: "blocker", count: 1 },
      { severity: "nit", count: 3 },
      { severity: "brand_new", count: 1 },
    ]);
    expect(findingsLine(card.findings)).toBe("Blocker 1 · Nit 3 · brand_new 1");
    expect(findingsLine(changeCard(codeExtra()).findings)).toBe("");
  });

  test("says where a live change's merge stands, and nothing for one that merges nothing", () => {
    expect(changeCard(codeExtra({ change })).readiness).toBe(
      "web!42 waits on an approval from a reviewer",
    );
    const merged = { title: change.title, state: "merged", agent_findings: change.agent_findings };
    expect(changeCard(codeExtra({ change: merged })).readiness).toBeNull();
  });

  test("opens the diff on the change's own page, in one press", () => {
    expect(changeCard(codeExtra()).diff).toBe("#/gitlet/repos/web/changes/42?tab=files");
    expect(changeCard(codeExtra({ change_ref: "not a change" })).diff).toBeNull();
  });

  test("says why it reached the reader in Gitlet's own words", () => {
    expect(changeCard(codeExtra({ reason: "review_requested" })).why).toBe("asked for your review");
    expect(changeCard(codeExtra({ reason: "re_review" })).why).toBe("asked to look again");
  });
});

// THE NEXT ITEM OPENS once the open one is settled, and it is the one AFTER it
// in the list as it stood, not the first of the list as it now is.
describe("where the selection goes next", () => {
  test("to the row after it, in the order it had", () => {
    expect(nextAfter("b", ["a", "b", "c", "d"], ["a", "b", "c", "d"], new Set(["b"]))).toBe("c");
  });

  test("past a row that has left the list since", () => {
    // `b` was read and left Updates; `c` was read elsewhere meanwhile.
    expect(nextAfter("b", ["a", "b", "c", "d"], ["a", "d"], new Set())).toBe("d");
  });

  test("past a row already settled here", () => {
    expect(nextAfter("a", ["a", "b", "c"], ["a", "b", "c"], new Set(["a", "b"]))).toBe("c");
  });

  test("back to the first unsettled row when nothing follows it", () => {
    expect(nextAfter("c", ["a", "b", "c"], ["a", "b", "c"], new Set(["a", "c"]))).toBe("b");
  });

  test("nowhere when nothing is left to open", () => {
    expect(nextAfter("a", ["a"], [], new Set(["a"]))).toBeNull();
    expect(nextAfter("a", ["a", "b"], ["a", "b"], new Set(["a", "b"]))).toBeNull();
  });
});

describe("what a notice is called", () => {
  test("a notice the reader is on the hook for is named by its reason", () => {
    expect(noticeTitle(notice("a", { reason: "mention", primary: true }))).toBe("Mentioned you");
    expect(noticeTitle(notice("a", { reason: "assignee", primary: true, kind: "assignee" }))).toBe(
      "Assigned to you",
    );
  });

  test("any other notice is named by what the change did", () => {
    expect(noticeTitle(notice("a", { kind: "comment" }))).toBe("Commented");
    expect(noticeTitle(notice("a", { kind: "status" }))).toBe("Changed its status");
    // A KIND THIS BUILD HAS NO WORDS FOR is still said, never dropped.
    expect(noticeTitle(notice("a", { kind: "brand_new_kind" }))).toBe("Brand new kind");
  });

  test("says why it reached the reader only where its title does not", () => {
    const until = (at: string) => `at ${at}`;
    expect(noticeNote(notice("a", { reason: "watcher" }), until)).toBe("you follow this task");
    expect(noticeNote(notice("a", { reason: "mention", primary: true }), until)).toBe("");
    expect(noticeNote(notice("a", { primary: true, fallback: true }), until)).toBe(
      "nobody better was found for it",
    );
    expect(
      noticeNote(notice("a", { snoozed: true, snoozed_until: "2030-01-01T09:00:00Z" }), until),
    ).toBe("snoozed until at 2030-01-01T09:00:00Z");
  });
});

describe("what an ask says", () => {
  test("a structured ask states its question apart from its body", () => {
    expect(askQuestion(ASK_ROW)).toBe("Hold the release?");
    expect(askContext(ASK_ROW)).toBe("2.4 is scheduled for Thursday.");
  });

  test("a free-text ask's question is its first line, and the rest its context", () => {
    const words = {
      ...ASK_ROW,
      decision: undefined,
      body: "\nShould we ship Friday?\nThe webinar moved.\n",
    } as unknown as WorkAskRow;
    expect(askQuestion(words)).toBe("Should we ship Friday?");
    expect(askHeadline(words)).toBe("Should we ship Friday?");
    expect(askContext(words)).toBe("The webinar moved.");
  });

  test("a free-text ask written as one long paragraph is read whole under a plain heading", () => {
    const body =
      "@morgan Thanks for approving. PR #24 is still open at head `da7fe81`, clean and " +
      "QA-approved. My GitHub app is refused on merge (403), so please merge it yourself.";
    const words = { ...ASK_ROW, decision: undefined, body } as unknown as WorkAskRow;
    expect(askHeadline(words)).toBe(ASK_HEADING);
    expect(askContext(words)).toBe(body);
    // The row still previews the message itself.
    expect(askQuestion(words)).toBe(body);
  });

  test("a structured ask is headlined by its question, however long", () => {
    const question =
      `${"Hold the release until the migration lands and the rollback is rehearsed? ".repeat(2)}`.trim();
    const long = {
      ...ASK_ROW,
      decision: { ...ASK_ROW.decision, question },
    } as unknown as WorkAskRow;
    expect(askHeadline(long)).toBe(question);
  });

  test("a row reads an ask's question as words, its markdown stripped", () => {
    const words = {
      ...ASK_ROW,
      decision: undefined,
      body: "QA verdict at head **b003820**: **approved** with `ruff`.\nRan the suite.",
    } as unknown as WorkAskRow;
    expect(askPreview(words)).toBe("QA verdict at head b003820: approved with ruff.");
  });
});

describe("mark all read", () => {
  test("reads through the newest unread notice loaded, by generation then sequence", () => {
    expect(
      readThrough(
        [
          notice("a", { log_generation: 1, log_seq: 90 }),
          notice("b", { log_generation: 2, log_seq: 3 }),
          notice("c", { log_generation: 2, log_seq: 40, read: true }),
        ].map(composed),
      ),
    ).toEqual({ tracker: "CREWLET_TRACKER_LOG@2:3", code: null, artifacts: null });
    expect(readThrough([composed(notice("a", { read: true }))])).toEqual({
      tracker: null,
      code: null,
      artifacts: null,
    });
  });

  // Mutation: read the artifacts through the newest notice of any source, and
  // their log is sent the tracker's position.
  test("reads each source through its own newest notice, never one through another's", () => {
    expect(
      readThrough([
        composed(notice("a", { log_generation: 1, log_seq: 90 })),
        codeNotice("x", { log_generation: 1, log_seq: 4 }),
        codeNotice("y", { log_generation: 1, log_seq: 2 }),
        artifactNotice("p", { log_generation: 2, log_seq: 1 }),
        artifactNotice("q", { log_generation: 1, log_seq: 50 }),
        artifactNotice("s", { log_generation: 2, log_seq: 6, read: true }),
      ]),
    ).toEqual({
      tracker: "CREWLET_TRACKER_LOG@1:90",
      code: "CREWLET_CODE_LOG@1:4",
      artifacts: "CREWLET_ARTIFACTS_LOG@2:1",
    });
  });
});

// A MARK'S FLOOR IS THE FURTHEST NOTICE IT NAMES, so the deciding node waits
// for every one of them. Mutation: take the first notice named rather than the
// furthest — the generation-two notice is waited for at generation one, red.
describe("a mark's floor", () => {
  test("is the furthest of the notices it names, by generation then sequence", () => {
    expect(
      noticeFloor([
        notice("a", { log_generation: 1, log_seq: 90 }),
        notice("b", { log_generation: 2, log_seq: 3 }),
        notice("c", { log_generation: 1, log_seq: 95 }),
      ]),
    ).toBe("CREWLET_TRACKER_LOG@2:3");
    expect(noticeFloor([notice("a", { log_generation: 1, log_seq: 7 })])).toBe(
      "CREWLET_TRACKER_LOG@1:7",
    );
  });

  test("is none for no notices, which waits for nothing", () => {
    expect(noticeFloor([])).toBeUndefined();
  });
});

describe("the snooze presets", () => {
  const now = Date.parse("2026-09-23T15:00:00Z"); // a Wednesday

  test("are an hour, tomorrow at nine and next Monday at nine on the company's clock", () => {
    const presets = snoozePresets(now, "Europe/Lisbon", undefined);
    expect(presets.map((p) => [p.key, p.until])).toEqual([
      ["hour", "2026-09-23T16:00:00.000Z"],
      // 09:00 in Lisbon is 08:00 UTC in September (WEST).
      ["tomorrow", "2026-09-24T08:00:00.000Z"],
      ["monday", "2026-09-28T08:00:00.000Z"],
    ]);
  });

  test("say the day a company-clock preset lands on", () => {
    const presets = snoozePresets(now, "Europe/Lisbon", undefined);
    expect(presets.map((p) => p.day)).toEqual([undefined, "Thu, Sep 24", "Mon, Sep 28"]);
  });

  test("on a Monday, next Monday is a week away", () => {
    const monday = Date.parse("2026-09-28T07:00:00Z");
    expect(snoozePresets(monday, "UTC", undefined).find((p) => p.key === "monday")?.until).toBe(
      "2026-10-05T09:00:00.000Z",
    );
  });

  // ON A SUNDAY NEXT MONDAY IS TOMORROW: the menu offered one moment twice.
  test("offer each moment once, so a Sunday has no second Monday", () => {
    const sunday = Date.parse("2026-10-11T17:40:00Z");
    const presets = snoozePresets(sunday, "America/Vancouver", undefined);
    expect(presets.map((p) => p.key)).toEqual(["hour", "tomorrow"]);
    expect(presets[1]!.day).toBe("Mon, Oct 12");
  });

  // A COMPANY ZONE THIS BROWSER CANNOT READ is read as UTC, the day a preset
  // lands on and the instant it names alike, as every company-clock reading
  // is (`companyDay.ts`'s companyZone): never a menu that fails to draw.
  test("read a company zone this browser cannot read as UTC", () => {
    expect(snoozePresets(now, "Not/AZone", undefined)).toEqual(
      snoozePresets(now, "UTC", undefined),
    );
    expect(snoozePresets(now, "Not/AZone", undefined)[1]!.until).toBe("2026-09-24T09:00:00.000Z");
  });

  // THE ENGINE'S BOUND: a preset it refuses is not offered.
  test("offers nothing past the engine's max_snooze_ahead", () => {
    const keys = (ahead: number) => snoozePresets(now, "UTC", ahead).map((p) => p.key);
    expect(keys(2 * 86_400)).toEqual(["hour", "tomorrow"]);
    expect(keys(3_600)).toEqual(["hour"]);
    expect(keys(30 * 86_400)).toEqual(["hour", "tomorrow", "monday"]);
  });
});

describe("the quiet sentences", () => {
  const base = {
    bound: true,
    error: false,
    shown: 0,
    watched: "every seat's own state",
    answered: true,
  };
  const answer: InboxAnswer = {
    handle: "jane",
    notices: [],
    sources: [
      { name: "tracker", primary_reasons: [] },
      { name: "code", primary_reasons: [] },
      { name: "artifacts", primary_reasons: ["owner", "mention", "assignee"] },
    ],
    unread: 0,
    primary: 0,
    complete: true,
  };

  test("say nothing before an answer, beside a refusal or over rows", () => {
    expect(inboxQuiet({ ...base, answer: null })).toBeNull();
    expect(inboxQuiet({ ...base, answer, error: true })).toBeNull();
    expect(inboxQuiet({ ...base, answer, shown: 1 })).toBeNull();
  });

  test("claim no read history for a person who never marked one", () => {
    expect(inboxQuiet({ ...base, answer })?.title).toBe("Nothing has reached you yet");
    // ANY SOURCE'S READ POSITION is evidence of having read something.
    const read = (name: "tracker" | "code" | "artifacts"): InboxAnswer => ({
      ...answer,
      sources: answer.sources.map((s) =>
        s.name === name ? { ...s, seen_through: { stream: "S", seq: 4 } } : s,
      ),
    });
    expect(inboxQuiet({ ...base, answer: read("tracker") })?.title).toBe("You are caught up");
    expect(inboxQuiet({ ...base, answer: read("code") })?.title).toBe("You are caught up");
    expect(inboxQuiet({ ...base, answer: read("artifacts") })?.title).toBe("You are caught up");
  });

  test("name what the conditions were measured over for a reader who is nobody", () => {
    expect(inboxQuiet({ ...base, bound: false, answer: null })?.hint).toContain(
      "every seat's own state",
    );
  });

  // NOTHING IS CHECKED AND CLEAR BEFORE THE ENGINE HAS ANSWERED: a reader the
  // engine knows nothing of was told "Checked and clear" over a socket that
  // had not answered yet. Mutation: drop `answered`, and both are said.
  test("claim nothing while a read the list stands on has not answered", () => {
    expect(inboxQuiet({ ...base, bound: false, answer: null, answered: false })).toBeNull();
    expect(inboxQuiet({ ...base, answer, answered: false })).toBeNull();
  });
});

// A PARKED RUN'S TASK is a turn's: its work item carries no collision flag, so
// the pane opens, threads and replies by the Worklet task's id, since a key another
// task claimed first would read and write the claimant's conversation.
test("a parked run's task is addressed by its id", () => {
  const run = {
    work_item: { backend: "native", id: "t-dup", key: "ENG-7", project: "ENG" },
  } as unknown as ExecutorRow;
  const row: InboxRow = {
    kind: "decision",
    key: "run:1",
    subject: { kind: "run", at: "2026-09-27T10:00:00Z", run },
    notices: [],
  };
  const item = rowItem(row);
  expect(item && itemAddress(item)).toBe("t-dup");
});

// WHOEVER THE RECORD NAMES (`iam.ActorFor`): a person writes AS their seat, so
// the row is the seat and draws its name; a credential bound to no seat writes
// under its own login, which is a name rather than a secret; and only a change
// the engine made itself names nobody.
describe("who a notice is from", () => {
  const index = indexOrg(
    withDerived({
      name: "Acme",
      roles: [{ handle: "maya", name: "Maya Ops", kind: "human" }],
    }) as never,
  );
  const row = (extra: Partial<WorkInboxNotice>): InboxRow => ({
    kind: "notice",
    key: "notice:r-1",
    at: "2026-09-27T10:00:00Z",
    notice: notice("r-1", extra),
  });

  test("a person is drawn as the seat they write as", () => {
    const who = rowWho(row({ actor: "maya", actor_kind: "human" }), index);
    expect(who?.name).toBe("Maya Ops");
    expect(who?.kind).toBe("human");
  });

  test("a credential bound to no seat is drawn as its login, as a person", () => {
    const who = rowWho(row({ actor: "ci.bot", actor_kind: "operator" }), index);
    expect(who?.name).toBe("ci.bot");
    expect(who?.kind).toBe("human");
  });

  test("the engine's own change names nobody, and the row says so", () => {
    const r = row({ actor: "crewlet", actor_kind: "system" });
    expect(rowWho(r, index)).toBeNull();
    expect(rowName(r, null)).toBe("The engine");
  });
});

// A NOTICE ON A DUPLICATE'S KEY is reached by its task's id: the key opens the
// task that claimed it first.
test("a notice whose key another task claimed is addressed by its task's id", () => {
  const r: InboxRow = {
    kind: "notice",
    key: "notice:r-1",
    at: "2026-09-27T10:00:00Z",
    notice: notice("r-1", { task: "t-dup", subject_key: "ENG-7", subject_key_collision: true }),
  };
  const item = rowItem(r);
  expect(item && itemAddress(item)).toBe("t-dup");
});

describe("what Needs you names for the assistant", () => {
  test("each question's task, each waiting run and each stopped seat, once each", () => {
    const ask = { kind: "ask", at: "2026-10-26T08:00:00Z", ask: { id: "t1", key: "FAIR-10" } };
    const collided = {
      kind: "ask",
      at: "2026-10-26T08:00:00Z",
      ask: { id: "t9", key: "FAIR-1", key_collision: true },
    };
    const run = { kind: "run", at: "2026-10-26T08:00:00Z", run: { turn_id: "turn-1" } };
    const budget = { kind: "seat", seat: { row: { handle: "pm" }, window: undefined } };
    const needs = [
      { kind: "decision", key: "a", subject: ask, notices: [] },
      { kind: "decision", key: "b", subject: collided, notices: [] },
      { kind: "decision", key: "c", subject: run, notices: [] },
      { kind: "decision", key: "d", subject: budget, notices: [] },
      { kind: "condition", key: "e", item: { id: "error-x", subject: "seat", who: "qa" } },
      { kind: "condition", key: "f", item: { id: "stopped-y", subject: "seat", who: "qa" } },
      { kind: "condition", key: "g", item: { id: "executor-turn-2", subject: "run" } },
      { kind: "condition", key: "h", item: { id: "posture-draining", subject: "engine" } },
    ] as unknown as InboxRow[];
    expect(inboxResources(needs)).toEqual([
      { kind: "task", id: "FAIR-10" },
      { kind: "task", id: "t9" },
      { kind: "run", id: "turn-1" },
      { kind: "seat", id: "pm" },
      { kind: "seat", id: "qa" },
      { kind: "run", id: "turn-2" },
    ]);
  });
});

describe("the row the reader opened, for the assistant", () => {
  test("an ask or a parked run is a decision, an update its task, a stopped seat an agent", () => {
    const ask = { kind: "ask", ask: { id: "t1", key: "FAIR-10" } };
    const collided = { kind: "ask", ask: { id: "t9", key: "FAIR-1", key_collision: true } };
    const run = { kind: "run", run: { turn_id: "turn-1" } };
    const budget = { kind: "seat", seat: { row: { handle: "pm" } } };
    const rows = [
      { kind: "decision", key: "a", subject: ask, notices: [] },
      { kind: "decision", key: "b", subject: collided, notices: [] },
      { kind: "decision", key: "c", subject: run, notices: [] },
      { kind: "decision", key: "d", subject: budget, notices: [] },
      { kind: "condition", key: "e", item: { id: "stopped-y", subject: "seat", who: "qa" } },
      { kind: "condition", key: "f", item: { id: "posture-draining", subject: "engine" } },
      {
        kind: "notice",
        key: "g",
        at: "2026-10-26T08:00:00Z",
        notice: notice("g", { task: "t-3", subject_key: "FAIR-3" }),
      },
      {
        kind: "answered",
        key: "h",
        at: "2026-10-26T08:00:00Z",
        answered: { ask: { id: "t-4", key: "FAIR-4" } },
      },
    ] as unknown as InboxRow[];
    expect(rows.map(inboxSelection)).toEqual([
      { kind: "task", id: "FAIR-10", noun: "decision" },
      { kind: "task", id: "t9", noun: "decision" },
      { kind: "run", id: "turn-1", noun: "decision" },
      { kind: "seat", id: "pm", noun: "agent" },
      { kind: "seat", id: "qa", noun: "agent" },
      null,
      { kind: "task", id: "FAIR-3", noun: "update" },
      { kind: "task", id: "FAIR-4", noun: "decision" },
    ]);
  });

  test("no row opened is nothing selected: the Inbox is what a brief is of", () => {
    expect(inboxSelection(null)).toBeNull();
  });
});

describe("what was answered", () => {
  const ask = {
    id: "t-20",
    key: "LEAD-20",
    project: "LEAD",
    title: "Q4 release plan",
    type: "task",
    status: "todo",
    comment: "c-20",
    asked_by: "cto",
    asked_at: "2026-09-30T10:00:00Z",
    body: "",
    decision: {
      question: "Hold?",
      options: [
        { id: "hold", label: "Hold release" },
        { id: "ship", label: "Ship anyway" },
      ],
      recommended: "hold",
      role: "approver" as const,
    },
    open: false,
  };
  const answered = (extra: Partial<AnsweredWorkAsk> = {}): AnsweredWorkAsk => ({
    at: "2026-09-30T11:00:00Z",
    ask: ask as AnsweredWorkAsk["ask"],
    answer: {
      by: "jane",
      at: "2026-09-30T11:00:00Z",
      choice: "hold",
      body: "Chose \u201cHold release\u201d",
    },
    ...extra,
  });
  const index = indexOrg(
    withDerived({
      name: "Nimbus",
      roles: [
        { name: "Jane Founder", handle: "jane", kind: "human" },
        { name: "Maya Ops", handle: "maya", kind: "human" },
        { name: "CTO", handle: "cto", kind: "agent" },
      ],
      units: [],
    }) as never,
  );

  test("an answer says who gave it: you, or the colleague who answered for you", () => {
    expect(answerWords(answered(), "jane", index)).toEqual({
      who: "You",
      verb: "chose",
      said: "Hold release",
      note: "",
      kind: "choice",
      recommended: true,
    });
    const maya = answered({
      answer: { by: "maya", by_kind: "human", at: "2026-09-30T11:00:00Z", body: "Not yet." },
    });
    expect(answerWords(maya, "jane", index)).toMatchObject({
      who: "Maya Ops",
      verb: "replied",
      said: "Not yet.",
      kind: "reply",
    });
    const resolved = answered({
      answer: { by: "cto", at: "2026-09-30T11:00:00Z", body: "", resolved: true },
    });
    expect(answerWords(resolved, "jane", index)).toMatchObject({
      verb: "withdrew it",
      said: "",
      kind: "withdrawn",
    });
  });

  // A WITHDRAWN QUESTION SAYS WHY AND WHAT COVERS IT, rather than only closing:
  // its asker's reason is what the row and the pane say it with.
  //
  // Mutation: drop the reason from answerWords and the card is silent again.
  test("a withdrawn question carries its asker's reason and replacement", () => {
    const pr = "https://github.com/acme/web/pull/62";
    const withdrawn = answered({
      answer: {
        by: "cto",
        at: "2026-09-30T11:00:00Z",
        body: "",
        resolved: true,
        withdrawn: {
          reason: "Covered by the pull request, which runs the migration.",
          reason_comment: "c-2",
          replaced_by: { url: pr },
        },
      },
    });
    expect(answerWords(withdrawn, "jane", index)).toMatchObject({
      verb: "withdrew it",
      said: "Covered by the pull request, which runs the migration.",
      kind: "withdrawn",
      replaced: { url: pr },
    });
  });

  // A CHOICE WITH WORDS OF ITS OWN KEEPS THEM: the record's body states the
  // choice and then the person's words (`worklet.ChoiceWords`), and the note
  // is those words alone. Read as the label alone, the words were dropped from
  // the row and the pane; read whole, the choice was said twice.
  //
  // Mutation: drop `note`, fill it with the label, or keep the stated choice
  // in it, and this fails.
  test("a choice keeps the words written beside it", () => {
    const withWords = answered({
      answer: {
        by: "jane",
        at: "2026-09-30T11:00:00Z",
        choice: "hold",
        body: "Chose \u201cHold release\u201d: Tell support before Thursday.",
      },
    });
    expect(answerWords(withWords, "jane", index)).toMatchObject({
      verb: "chose",
      said: "Hold release",
      note: "Tell support before Thursday.",
      kind: "choice",
    });
  });

  test("how far the asker has got: acted from the tracker, the rest from its seat now", () => {
    const seat = (extra: Record<string, unknown>) =>
      ({ handle: "cto", activity: "idle", ...extra }) as unknown as AgentRow;
    expect(
      followThrough(
        answered({ followed_up: { at: "2026-09-30T11:30:00Z", kind: "status" } }),
        seat({ paused: { at: "x" } }),
      ),
    ).toEqual({ state: "acted", at: "2026-09-30T11:30:00Z" });
    expect(
      followThrough(
        answered(),
        seat({
          activity: "working",
          turns: [
            {
              work_item: { backend: "native", id: "t-20", key: "LEAD-20" },
              started_at: "2026-09-30T11:05:00Z",
            },
          ],
        }),
      ),
    ).toEqual({ state: "acting", at: "2026-09-30T11:05:00Z" });
    // ON ANOTHER TASK IS NOT ON THIS ONE, and nor is another tracker's item of its key.
    for (const on of [
      { backend: "native", id: "t-9", key: "LEAD-9" },
      { backend: "acme_crm", id: "10042", key: "LEAD-20" },
    ]) {
      expect(
        followThrough(answered(), seat({ activity: "working", turns: [{ work_item: on }] })),
      ).toEqual({ state: "waiting" });
    }
    // NOR IS A RUN ON IT THAT IS OVER and can't be closed.
    const over = {
      activity: "working",
      turns: [
        {
          turn_id: "t-1",
          stage: "parked",
          work_item: { backend: "native", id: "t-20", key: "LEAD-20" },
        },
      ],
      ending: { turn_id: "t-1", at: "", stuck: true, holds_inbox: false },
    };
    expect(followThrough(answered(), seat(over))).toEqual({ state: "waiting" });
    expect(followThrough(answered(), seat({ paused: { at: "x" } }))).toEqual({
      state: "held",
      reason: "paused",
    });
    expect(followThrough(answered(), seat({ activity: "stopped" }))).toEqual({
      state: "held",
      reason: "stopped",
    });
    // A PERSON WHO ASKED has no seat state to read.
    expect(followThrough(answered(), undefined)).toBeNull();
  });

  // AN EXECUTOR'S QUESTION, ANSWERED, IS ONE OF THE SAME ROWS: who asked is
  // the executor's seat, its task the one it was on, and the answer reads as
  // an ask's does. Mutation: read `ask` off a run's item, and every case
  // here throws.
  const ranAsk = (extra: Partial<AnsweredRun["run"]> = {}): AnsweredRun => ({
    at: "2026-09-30T11:00:00Z",
    run: {
      turn_id: "turn-7",
      launch_id: "q1",
      agent_handle: "cto",
      question: "Which branch should the fix target?",
      question_context: "The release branch is frozen.",
      decision: {
        question: "Which branch should the fix target?",
        options: [
          { id: "main", label: "Target main" },
          { id: "release", label: "Target the release branch" },
        ],
        recommended: "main",
        role: "approver",
      },
      asked_at: "2026-09-30T10:55:00Z",
      work_item: { backend: "native", id: "t-12", key: "LEAD-12", project: "LEAD" },
      ...extra,
    },
    answer: { by: "jane", at: "2026-09-30T11:00:00Z", choice: "main", body: "Target main" },
  });

  test("an executor's answered question is a row of its own, as an ask's is", () => {
    const [row] = answeredRows({ handle: "jane", items: [ranAsk()] });
    // KEYED BY ITS TURN AND THE LAUNCH THAT ASKED: a turn's executor asks again.
    expect(row!.key).toBe("run:turn-7:q1");
    expect(rowWho(row!, index)?.name).toBe("CTO");
    expect(rowKey(row!)).toBe("LEAD-12");
    // A TURN'S TASK IS ADDRESSED BY ITS ID.
    expect(itemAddress(rowItem(row!)!)).toBe("t-12");
    expect(inboxSelection(row!)).toEqual({ kind: "run", id: "turn-7", noun: "decision" });
    expect(answeredQuestion(ranAsk())).toBe("Which branch should the fix target?");
    expect(answerWords(ranAsk(), "jane", index)).toEqual({
      who: "You",
      verb: "chose",
      said: "Target main",
      note: "",
      kind: "choice",
      recommended: true,
    });
    const inWords = { ...ranAsk(), answer: { by: "jane", at: "x", body: "Neither, hold it." } };
    expect(answerWords(inWords, "jane", index)).toMatchObject({
      verb: "replied",
      said: "Neither, hold it.",
      kind: "reply",
    });
  });

  // ONE QUESTION, ONE ROW. A run's open row is keyed by its turn alone and its
  // answered row by the launch as well, so the two are paired by the question
  // they share, never by key. Mutation: pair by key, and the run is listed in
  // both groups.
  test("a question is in Needs you or under Answered, never both", () => {
    const parked = (launch: string): InboxRow => ({
      kind: "decision",
      key: "run:turn-7",
      at: "2026-09-30T10:55:00Z",
      subject: {
        kind: "run",
        at: "2026-09-30T10:55:00Z",
        run: { turn_id: "turn-7", launch_id: launch, asked_in: launch } as unknown as ExecutorRow,
      },
      notices: [],
    });
    const answeredRow = answeredRows({ handle: "jane", items: [ranAsk()] });
    const none = new Map();
    // ANSWERED ELSEWHERE: the open row the slower read still lists leaves.
    expect(pairAnswered([parked("q1")], answeredRow, none)).toEqual({
      needs: [],
      answered: answeredRow,
    });
    // ANSWERED HERE AND SETTLED: the row moves to the head of Answered as the
    // row that was answered, until the engine lists the question as answered;
    // then the engine's row stands in its place, the one row for it.
    const moved = new Map([["run:turn-7", { row: parked("q1"), moved: true as const, order: 1 }]]);
    expect(pairAnswered([parked("q1")], [], moved)).toEqual({
      needs: [],
      answered: [parked("q1")],
    });
    expect(pairAnswered([parked("q1")], answeredRow, moved)).toEqual({
      needs: [],
      answered: answeredRow,
    });
    // HELD HERE (accepted, not settled): it stays in Needs you, and Answered
    // does not list it.
    const held = new Map([["run:turn-7", { row: parked("q1") }]]);
    expect(pairAnswered([parked("q1")], answeredRow, held)).toEqual({
      needs: [parked("q1")],
      answered: [],
    });
    // THE RUN ASKED AGAIN: its new question still waits.
    expect(pairAnswered([parked("q2")], answeredRow, none)).toEqual({
      needs: [parked("q2")],
      answered: answeredRow,
    });
  });

  // NEWEST FIRST BY WHEN EACH ROW MOVED, never by when it was first answered:
  // a run's answer is held as sent before it settles, so its entry is made
  // before a row answered and moved in the meantime. Mutation: order by the
  // entries' insertion, and the run lands under the ask that moved before it.
  test("Answered's head is in the order the rows moved, newest first", () => {
    const run: InboxRow = {
      kind: "decision",
      key: "run:turn-7",
      subject: { kind: "run", at: "x", run: { turn_id: "turn-7" } as unknown as ExecutorRow },
      notices: [],
    };
    const ask: InboxRow = { kind: "decision", key: "ask:c-12", subject: ASK, notices: [] };
    const settled = new Map([
      ["run:turn-7", { row: run, moved: true as const, order: 2 }],
      ["ask:c-12", { row: ask, moved: true as const, order: 1 }],
    ]);
    expect(pairAnswered([], [], settled).answered).toEqual([run, ask]);
  });
});

// THE INBOX LEADS WITH THE AGENT WORK WAITING ON THE READER (ADR-0124), and
// says nothing when none waits.
//
// Mutation: lead on `items` alone and a person holding only their own work is
// told agents wait on them.
describe("the holding lead", () => {
  test("names the held items and the agent items waiting, a floor where capped", () => {
    expect(holdingLead(undefined)).toBeNull();
    expect(holdingLead({ items: 3, agent_items: 0 })).toBeNull();
    expect(holdingLead({ items: 1, agent_items: 1 })).toBe(
      "You hold 1 item that 1 agent item waits on.",
    );
    expect(holdingLead({ items: 3, agent_items: 10 })).toBe(
      "You hold 3 items that 10 agent items wait on.",
    );
    expect(holdingLead({ items: 3, agent_items: 10, capped: true })).toBe(
      "You hold at least 3 items that at least 10 agent items wait on.",
    );
  });
});

// A CLOSED QUESTION'S COMPOSER INVITES WHAT THE READER CAN DO: add to their own
// answer, or reply where the asker withdrew it or somebody else answered it,
// since there is no answer of theirs to add to.
//
// Mutation: offer "Add to your answer" on every closed question and a withdrawn
// one reads as though the person had answered it.
describe("the closed question's composer", () => {
  const words = (kind: "choice" | "reply" | "withdrawn", who: string) => ({
    who,
    verb: "",
    said: "",
    note: "",
    kind,
    recommended: false,
  });
  test("adds to the reader's own answer, and replies otherwise", () => {
    expect(closedReplyPlaceholder(words("choice", "You"), "CTO")).toBe(
      "Add to your answer for CTO. @mention to bring someone in.",
    );
    expect(closedReplyPlaceholder(words("withdrawn", "CTO"), "CTO")).toBe(
      "Reply to CTO. @mention to bring someone in.",
    );
    expect(closedReplyPlaceholder(words("reply", "Maya Ops"), "CTO")).toBe(
      "Reply to CTO. @mention to bring someone in.",
    );
  });
});

// AN ADDRESS NAMES ONE ROW, whichever group holds it now.
describe("the row an address names", () => {
  const run = (key: string, kind: "decision" | "answered") =>
    ({ kind, key, at: "2026-09-30T10:00:00Z" }) as unknown as InboxRow;

  // AN EXECUTOR NAMED BY ITS TURN is the question it asks now, and, with none
  // open, the newest it answered. Mutation: match the turn's prefix on an open
  // row, and a link to one answered question opens another.
  test("an executor's turn opens its open question, else its newest answered one", () => {
    const open = run("run:turn-7", "decision");
    const first = run("run:turn-7:q2", "answered");
    const older = run("run:turn-7:q1", "answered");
    expect(rowNamed([open, first, older], "run:turn-7")).toBe(open);
    expect(rowNamed([first, older], "run:turn-7")).toBe(first);
    expect(rowNamed([first, older], "run:turn-7:q1")).toBe(older);
    expect(rowNamed([first, older], "run:turn-8")).toBeUndefined();
    expect(rowNamed([open], "")).toBeUndefined();
  });

  test("a notice's key names the record the engine reads it by, and nothing else does", () => {
    expect(noticeKeyRecord("notice:r-1")).toBe("r-1");
    expect(noticeKeyRecord("change:rec-9/change-42")).toBe("rec-9/change-42");
    expect(noticeKeyRecord("artifact:a-5")).toBe("a-5");
    expect(noticeKeyRecord("ask:c-12")).toBeNull();
    expect(noticeKeyRecord("condition:x")).toBeNull();
  });

  // A `?row=` ADDRESS spelled a Worklet notice by its bare record id.
  test("a `?row=` key is read in today's spelling", () => {
    expect(legacyRowKey("r-1")).toBe("notice:r-1");
    expect(legacyRowKey("ask:c-12")).toBe("ask:c-12");
    expect(legacyRowKey("run:turn-7")).toBe("run:turn-7");
    expect(legacyRowKey("change:c-5")).toBe("change:c-5");
  });
});

// A FLOW NOTICE NAMES THE ITEM'S SEAT AS THE COMPANY NAMES IT. The engine
// writes the handle, which a woken lead can ask; a screen names a person.
test("a notice that an item is not moving names its seat, not its handle", () => {
  const index = indexOrg(
    withDerived({
      name: "Acme",
      roles: [{ handle: "riley-ops", name: "Riley Ops", kind: "human" }],
    }) as never,
  );
  const said = noticeText(
    notice("r-1", {
      kind: "flow",
      reason: "flow",
      excerpt: "Its start passed and riley-ops has not picked it up since.",
    }),
    index,
  );
  expect(said).toBe("Its start passed and Riley Ops has not picked it up since.");
});

// EVERY ROW'S KEY IS AN ADDRESSABLE ONE: a row kind keyed by a plain string fails the typecheck.
test("every Inbox row is keyed by an addressable row key", () => {
  expectTypeOf<InboxRow["key"]>().toEqualTypeOf<InboxRowKey>();
});
