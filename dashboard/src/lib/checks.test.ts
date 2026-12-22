/**
 * The checks and queues model every code screen and the Inbox card share.
 *
 * The invariants: an attempt a check was rerun past is history, never its
 * state; a meter of a commit's checks counts only the ones its branch
 * REQUIRES, by state, the rest its remainder; an entry's elapsed time is read
 * against the slowest required check's timeout; a queue is drawn a band per
 * repository and branch, in queue order, each entry beside the train
 * testing it and each band's ejections beside its live entries; a card names
 * what the head's required checks measured — durations, never tokens — the
 * change classes only where a lexer classified something, and the human
 * paths only where they wait on the reader.
 */

import { expect, test } from "vitest";

import type {
  CodeCandidateRow,
  CodeCheckRow,
  CodeTargetChecks,
  CodeQueueRow,
  CodeReadiness,
} from "~/protocol/index.ts";
import {
  notPassedWords,
  checkStateTone,
  checkStateWord,
  classCount,
  ejectReasonWord,
  gatedByChecks,
  humanPathsAsking,
  latestAttempts,
  longestTimeout,
  measuredChecks,
  queueBands,
  requiredMeter,
  rollupFor,
  rollupTitle,
  rollupWord,
} from "./checks.ts";

const A = "a".repeat(40);
const B = "b".repeat(40);
const POSITION = { stream: "CREWLET_CODE_LOG", generation: 1, seq: 9 };

function attempt(
  name: string,
  n: number,
  state: string,
  extra: Partial<CodeCheckRow> = {},
): CodeCheckRow {
  return {
    repo_id: "id-web",
    repo: "web",
    oid: A,
    target: "refs/heads/main",
    name,
    attempt: n,
    state,
    ...extra,
  };
}

test("a check's latest attempt is its state: a rerun leaves the earlier one history", () => {
  const rows = [
    attempt("unit", 1, "errored"),
    attempt("lint", 1, "passed"),
    attempt("unit", 2, "passed"),
  ];
  expect(latestAttempts(rows).map((r) => `${r.name}#${r.attempt}`)).toEqual(["unit#2", "lint#1"]);
});

test("one name checked for two branches is two checks", () => {
  const rows = [
    attempt("unit", 1, "passed"),
    attempt("unit", 1, "failed", { target: "refs/heads/release" }),
  ];
  expect(latestAttempts(rows)).toHaveLength(2);
});

test("a meter counts the required checks alone, by state, the rest its remainder", () => {
  const meter = requiredMeter([
    attempt("unit", 1, "failed", { required: true }),
    attempt("unit", 2, "passed", { required: true }),
    attempt("vet", 1, "failed", { required: true }),
    attempt("e2e", 1, "running", { required: true }),
    attempt("bench", 1, "queued", { required: true }),
    attempt("lint", 1, "failed"),
  ]);
  expect(meter.total).toBe(4);
  expect(Object.fromEntries(meter.parts.map((p) => [p.id, p.value]))).toEqual({
    passed: 1,
    failed: 1,
    running: 1,
  });
});

test("an entry's time is read against its slowest required check's timeout", () => {
  expect(
    longestTimeout([
      attempt("unit", 1, "running", { required: true, timeout_seconds: 600 }),
      attempt("e2e", 1, "queued", { required: true, timeout_seconds: 1800 }),
      attempt("soak", 1, "queued", { timeout_seconds: 7200 }),
    ]),
  ).toBe(1800);
  expect(longestTimeout([attempt("unit", 1, "queued")])).toBe(0);
});

function entry(
  repo: string,
  target: string,
  place: number,
  extra: Partial<CodeQueueRow> = {},
): CodeQueueRow {
  return {
    repo_id: `id-${repo}`,
    repo,
    entry_id: `${repo}-${target}-${place}`,
    target_ref: target,
    change_id: `c-${place}`,
    number: place,
    place,
    seq: POSITION,
    head_oid: A,
    method: "merge",
    enqueued_by: { handle: "cto", kind: "agent" },
    state: "waiting",
    enqueued_at: "2026-11-01T10:00:00Z",
    ...extra,
  };
}

test("a queue is a band per repository and branch, in queue order, each entry beside its train", () => {
  const train: CodeCandidateRow = {
    repo_id: "id-web",
    candidate_id: "cand-1",
    target_ref: "refs/heads/main",
    train: "t1",
    ordinal: 1,
    base_oid: B,
    tip_oid: A,
    entries: [{ entry_id: "web-refs/heads/main-1", commit: A }],
    state: "testing",
    position: POSITION,
  };
  const bands = queueBands(
    [
      entry("web", "refs/heads/main", 2),
      entry("web", "refs/heads/main", 1, { state: "testing" }),
      entry("api", "refs/heads/main", 1),
    ],
    [train],
    [
      {
        repo_id: "id-web",
        repo: "web",
        entry_id: "gone",
        target_ref: "refs/heads/release",
        change_id: "c-9",
        number: 9,
        head_oid: A,
        enqueued_by: { handle: "cto", kind: "agent" },
        reason: "check_failed",
        checks: ["unit"],
        enqueued_at: "2026-11-01T09:00:00Z",
        ejected_at: "2026-11-01T09:30:00Z",
      },
    ],
  );
  expect(bands.map((b) => `${b.repo} ${b.target}`)).toEqual([
    "web refs/heads/main",
    "api refs/heads/main",
    "web refs/heads/release",
  ]);
  expect(bands[0]!.places.map((p) => p.row.place)).toEqual([1, 2]);
  expect(bands[0]!.places[0]!.candidate?.base_oid).toBe(B);
  expect(bands[0]!.places[1]!.candidate).toBeNull();
  expect(bands[2]!.places).toEqual([]);
  expect(bands[2]!.ejected.map((e) => e.number)).toEqual([9]);
});

test("a card's checks are what the head's required checks measured, durations and never tokens", () => {
  const measured = measuredChecks(
    [
      attempt("unit", 1, "passed", { required: true, duration_ms: 61_000 }),
      attempt("lint", 1, "failed", { duration_ms: 2_000 }),
      attempt("e2e", 1, "running", { required: true }),
      attempt("unit", 1, "failed", { required: true, oid: B, duration_ms: 5 }),
    ],
    A,
  );
  expect(measured).toEqual([
    { name: "unit", state: "passed", durationMs: 61_000 },
    { name: "e2e", state: "running", durationMs: null },
  ]);
});

test("change classes are counted only where a lexer classified something", () => {
  const facts = {
    target_ref: "refs/heads/main",
    target_oid: B,
    touched: ["a.go", "b.go", "c.go"],
    node: "git-a",
    measured_at: "2026-10-27T09:38:10Z",
  };
  expect(classCount(undefined)).toBeNull();
  expect(classCount(facts)).toBeNull();
  expect(classCount({ ...facts, classes: {} })).toBeNull();
  expect(
    classCount({ ...facts, classes: { whitespace_only: [0], comment_only: [2], complete: true } }),
  ).toEqual({
    whitespaceOnly: 1,
    commentOnly: 1,
    touched: 3,
    complete: true,
  });
  expect(
    classCount({ ...facts, touches_all: true, classes: { comment_only: [0] } })?.touched,
  ).toBeNull();
});

const READINESS = (preconditions: CodeReadiness["preconditions"]): CodeReadiness => ({
  met: 0,
  total: preconditions.length,
  first: preconditions[0]?.detail ?? "",
  preconditions,
});

test("the human paths are named only where they wait on the reader", () => {
  const asking = READINESS([
    {
      kind: "human_approval",
      state: "unmet",
      waits_on: [{ handle: "jane", kind: "person" }],
      detail:
        "revision 2 touches .crewlet/**, which refs/heads/main holds to a person's approval: it waits on jane",
    },
  ]);
  expect(humanPathsAsking(asking, "jane")).toMatch(/\.crewlet\/\*\*/);
  expect(humanPathsAsking(asking, "ada")).toBeNull();
  expect(
    humanPathsAsking(
      READINESS([
        { kind: "human_approval", state: "met", detail: "touches none of main's human paths" },
      ]),
      "jane",
    ),
  ).toBeNull();
  expect(humanPathsAsking(undefined, "jane")).toBeNull();
});

test("a change is gated by checks only where its readiness judges one", () => {
  expect(gatedByChecks(READINESS([{ kind: "check", state: "unmet", detail: "unit failed" }]))).toBe(
    true,
  );
  expect(
    gatedByChecks(READINESS([{ kind: "mergeable", state: "met", detail: "merges cleanly" }])),
  ).toBe(false);
  expect(gatedByChecks(undefined)).toBe(false);
});

test("states and reasons are the engine's words, and an unknown one is drawn as sent", () => {
  expect(checkStateWord("passed")).toBe("passed");
  expect(checkStateWord("frozen")).toBe("frozen");
  expect(checkStateTone("passed")).toBe("success");
  expect(checkStateTone("failed")).toBe("danger");
  expect(checkStateTone("errored")).toBe("neutral");
  expect(ejectReasonWord("check_failed")).toBe("a required check failed");
  expect(ejectReasonWord("repo_mirrored")).toBe("the repository became a pull mirror");
  expect(ejectReasonWord("tide_turned")).toBe("tide_turned");
});

/** A rollup for `target`, passed unless a case says otherwise. */
const rollup = (target: string, extra: Partial<CodeTargetChecks> = {}): CodeTargetChecks => ({
  target,
  state: "passed",
  counts: { passed: 2 },
  required: 2,
  required_passed: 2,
  ...extra,
});

// A ROW'S CHECK IS THE BRANCH READ'S, else the default branch's, else the first; none for
// a commit with none. Mutation: always take the first.
test("a commit's rollup is the branch read's, then the default's, then the first", () => {
  const main = rollup("refs/heads/main");
  const feature = rollup("refs/heads/feature", { state: "running" });
  const other = rollup("refs/heads/other");
  const mark = { commit: A, checks: [other, main, feature] };
  expect(rollupFor(mark, "refs/heads/feature", "refs/heads/main")).toBe(feature);
  expect(rollupFor(mark, "refs/heads/gone", "refs/heads/main")).toBe(main);
  expect(rollupFor({ commit: A, checks: [other] }, "refs/heads/x", "refs/heads/main")).toBe(other);
  expect(rollupFor({ commit: A }, "refs/heads/main", "refs/heads/main")).toBeUndefined();
  expect(rollupFor(null, "refs/heads/main", "refs/heads/main")).toBeUndefined();
});

// A ROLLUP'S WORD: a failure names its first failing check and how many more; a state this
// build does not know is the engine's word. Mutation: word a failure "Passed".
test("a rollup is one word, a failure naming what failed", () => {
  const main = "refs/heads/main";
  expect(rollupWord(rollup(main))).toBe("Passed");
  expect(rollupWord(rollup(main, { state: "running" }))).toBe("Running");
  expect(rollupWord(rollup(main, { state: "pending" }))).toBe("Pending");
  expect(rollupWord(rollup(main, { state: "cancelled" }))).toBe("Cancelled");
  expect(rollupWord(rollup(main, { state: "deferred" }))).toBe("deferred");
  const failed = (failing: CodeTargetChecks["failing"], more?: number) =>
    rollupWord(
      rollup(main, { state: "failing", failing, ...(more ? { failing_more: more } : {}) }),
    );
  expect(failed([{ name: "e2e", state: "failed", required: true }])).toBe("e2e failed");
  expect(failed([{ name: "unit", state: "errored" }])).toBe("unit errored");
  expect(failed([{ name: "e2e", state: "failed" }], 1)).toBe("e2e and 1 more failed");
  expect(
    failed([
      { name: "e2e", state: "failed" },
      { name: "lint", state: "errored" },
    ]),
  ).toBe("e2e and 1 more failed");
  expect(failed([])).toBe("Failed");
});

// A ROLLUP'S TITLE counts in words, names the target only where it is not the branch read,
// and says its times in words at the one clock's now. Mutation: name the target always.
test("a rollup's title counts its checks and says when they ran", () => {
  const now = Date.parse("2026-11-15T12:00:00Z");
  const r = rollup("refs/heads/main", {
    state: "failing",
    counts: { passed: 2, failed: 1 },
    required: 2,
    required_passed: 1,
    last_ended: "2026-11-15T07:00:00Z",
  });
  expect(rollupTitle(r, "refs/heads/main", now)).toBe(
    "3 checks: 2 passed, 1 failed. 1 of 2 required passed. Last ended 5 hours ago.",
  );
  expect(rollupTitle(r, "refs/heads/feature", now)).toBe(
    "3 checks for main: 2 passed, 1 failed. 1 of 2 required passed. Last ended 5 hours ago.",
  );
  const running = rollup("refs/heads/main", {
    state: "running",
    counts: { running: 1 },
    required: 0,
    required_passed: 0,
    running_since: "2026-11-15T11:58:00Z",
    more: true,
  });
  expect(rollupTitle(running, "refs/heads/main", now)).toBe(
    "1 check: 1 running. Running since 2 minutes ago. Counted over the checks one read holds.",
  );
});

// AN ERRORED CHECK IS NEVER SAID TO HAVE FAILED: it measured nothing. Mutation: count
// errored among the failed, and "2 checks errored" reads "2 checks failed".
test("checks that did not pass are named failed or errored by how they ended", () => {
  expect(notPassedWords(2, 0)).toBe("2 checks failed");
  expect(notPassedWords(0, 2)).toBe("2 checks errored");
  expect(notPassedWords(0, 1)).toBe("1 check errored");
  expect(notPassedWords(1, 2)).toBe("1 check failed and 2 errored");
});
