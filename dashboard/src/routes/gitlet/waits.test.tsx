/**
 * Gitlet's own reads of code, made with no press: a directory's listing, each
 * entry's last commit, a blob's lines for colour, a ref found past a find's
 * first page, the rest of a commit's checks, a reviewer's standing findings
 * and a part followed to its last page. Each one the engine refused naming a
 * wait is read again once the wait is out, and not before, what it draws held
 * as it was meanwhile; one whose reader left is not read again.
 */

import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { useLatestChecks } from "~/lib/useLatestChecks.ts";
import type { CodeChangeDetail, CodeTreeEntry } from "~/protocol/index.ts";
import { jsonAnswer, stubCodeEngine } from "~/test/codeScreens.tsx";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { useRefDetail } from "./branchDetail.ts";
import { usePagedViewed, useStandingFindings } from "./change/reads.ts";
import { useTreeCommits } from "./repo/entries.ts";
import { forgetTrees, useRepoTree } from "./repo/tree.ts";
import { useBlobLines } from "./syntax.tsx";

const A = "a".repeat(40);
const B = "b".repeat(40);
const CHANGE = { repo: "web", number: 7, state: "open", version: 1 } as CodeChangeDetail;
const GO_MOD: CodeTreeEntry = { mode: "100644", type: "blob", oid: A, path: "go.mod" };

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
});

afterEach(() => {
  cleanup();
  forgetTrees();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

/** The engine refusing a read for now, naming `seconds` to wait, as a node still deciding does. */
const refusedFor = (seconds: number) => () =>
  engineJson({ error: "unavailable", message: "Crewlet can't answer this right now." }, 503, {
    "Retry-After": String(seconds),
  });

/** Answers each read with the next of `answers`, the last for every read past them. */
function inTurn(...answers: (() => Response)[]) {
  let n = 0;
  return () => answers[Math.min(n++, answers.length - 1)]!();
}

const readsOf = (asked: URL[], what: string) =>
  asked.filter((u) => u.pathname === `/query/${what}`);

/** Moves the clock on by `ms`, and lets every read that starts land. */
async function after(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
  await afterMicrotasks();
}

// A DIRECTORY'S LISTING REFUSED FOR NOW loads until the wait is out and is then
// read again; drawn refused, it offered nothing to press. Mutation: read the
// first page once, or before the wait ends, and this fails.
test("a directory the engine refused naming a wait loads, and is read again once it is out", async () => {
  const asked = stubCodeEngine({
    "/query/code_tree": inTurn(refusedFor(2), () =>
      jsonAnswer({ tree: { entries: [GO_MOD], total: 1 } }),
    ),
  });
  const tree = renderHook(() => useRepoTree("web", A, [""]));
  await afterMicrotasks();
  expect(readsOf(asked, "code_tree")).toHaveLength(1);
  expect(tree.result.current.levels.get("")?.state).toBe("reading");
  await after(1_999);
  expect(readsOf(asked, "code_tree")).toHaveLength(1);
  await after(1);
  expect(readsOf(asked, "code_tree")).toHaveLength(2);
  expect(tree.result.current.levels.get("")?.entries.map((e) => e.path)).toEqual(["go.mod"]);
});

// A TREE LEFT DURING THE WAIT reads nothing more: its last reader's going
// ends its reads ([release]), and their waits with them. Mutation: drop that
// abort, and this fails.
test("a directory whose tree was left during the engine's wait is not read again", async () => {
  const asked = stubCodeEngine({ "/query/code_tree": refusedFor(2) });
  const tree = renderHook(() => useRepoTree("web", A, [""]));
  await afterMicrotasks();
  tree.unmount();
  await after(30_000);
  expect(readsOf(asked, "code_tree")).toHaveLength(1);
});

// EACH ENTRY'S LAST COMMIT REFUSED FOR NOW is asked again once the wait is out,
// the walk still asking meanwhile, never stopped on a failure. Mutation: read
// the page once, and the walk stops failed.
test("a last-commits page the engine refused naming a wait is read again once it is out", async () => {
  const asked = stubCodeEngine({
    "/query/code_tree_commits": inTurn(refusedFor(2), () =>
      jsonAnswer({
        tree_commits: {
          tree: B,
          entries: [{ path: "go.mod", commit: A }],
          commits: [{ oid: A, subject: "Start" }],
          total: 1,
        },
      }),
    ),
  });
  const entries = [GO_MOD];
  const walk = renderHook(() => useTreeCommits("web", A, "", entries));
  await afterMicrotasks();
  expect(walk.result.current).toMatchObject({ failed: null, done: false });
  await after(1_999);
  expect(readsOf(asked, "code_tree_commits")).toHaveLength(1);
  await after(1);
  expect(readsOf(asked, "code_tree_commits")).toHaveLength(2);
  expect(walk.result.current.of("go.mod")?.commit).toBe(A);
  expect(walk.result.current).toMatchObject({ failed: null, done: true });
});

// A BLOB'S LINES FOR COLOUR REFUSED FOR NOW are read again once the wait is
// out, the lines drawn plain meanwhile, never given up on. Mutation: read them
// once, and the colours never come.
test("a blob's lines for colour the engine refused naming a wait are read again once it is out", async () => {
  const asked = stubCodeEngine({
    "/query/code_blob": inTurn(refusedFor(2), () =>
      jsonAnswer({ blob: { size: 4, text: "a\nb\n", lines: 2, start_line: 1, end_line: 2 } }),
    ),
  });
  const blob = renderHook(() => useBlobLines("web", A));
  await afterMicrotasks();
  expect(blob.result.current).toMatchObject({ lines: null, failed: false });
  await after(1_999);
  expect(readsOf(asked, "code_blob")).toHaveLength(1);
  await after(1);
  expect(readsOf(asked, "code_blob")).toHaveLength(2);
  expect(blob.result.current.lines).toEqual(["a", "b"]);
});

/** A find's first page that names `main-old` alone, and a page after it. */
function findPages(later: () => Response) {
  return stubCodeEngine({
    "/query/code_refs": (url) =>
      url.searchParams.get("cursor") === "p2"
        ? later()
        : jsonAnswer({ refs_detail: [{ ref: "refs/heads/main-old", oid: B }], next: "p2" }),
  });
}

// A REF PAST THE FIND'S FIRST PAGE, its page refused for now, is still being
// searched for until the wait is out and the page is read again. Mutation: read
// the page once, and the ref reads as on no page.
test("a find's later page the engine refused naming a wait is read again once it is out", async () => {
  const asked = findPages(
    inTurn(refusedFor(2), () => jsonAnswer({ refs_detail: [{ ref: "refs/heads/main", oid: A }] })),
  );
  const detail = renderHook(() => useRefDetail("web", "refs/heads/main"));
  await afterMicrotasks();
  expect(detail.result.current).toMatchObject({ row: null, loading: true, error: null });
  await after(1_999);
  expect(readsOf(asked, "code_refs")).toHaveLength(2);
  await after(1);
  expect(readsOf(asked, "code_refs")).toHaveLength(3);
  expect(detail.result.current).toMatchObject({ loading: false, error: null });
  expect(detail.result.current.row?.ref).toBe("refs/heads/main");
});

// A LATER PAGE REFUSED NAMING NO WAIT IS THE DETAIL'S REFUSAL, as the first
// page's is: read as a ref no page holds, a finished change offered Restore
// branch for a branch that stands, and the rail drew a protected target bare.
// Mutation: read a refused page as an empty one, and this fails.
test("a find's later page refused naming no wait is the detail's refusal, not a missing ref", async () => {
  findPages(() => engineJson({ error: "internal_error" }, 500));
  const detail = renderHook(() => useRefDetail("web", "refs/heads/main"));
  await afterMicrotasks();
  expect(detail.result.current).toMatchObject({
    row: null,
    loading: false,
    error: "query_failed",
  });
});

// THE REST OF A COMMIT'S CHECKS, a page refused for now, is read again once the
// wait is out, and the meter drawn once it is whole. Mutation: read it once, and
// the meter is never drawn where nothing polls.
test("a later checks page the engine refused naming a wait is read again once it is out", async () => {
  const row = (name: string) => ({
    repo_id: "r1",
    oid: A,
    target: "refs/heads/main",
    name,
    attempt: 1,
    state: "passed",
  });
  const later = inTurn(refusedFor(2), () => jsonAnswer({ checks: [row("lint")] }));
  const asked = stubCodeEngine({
    "/query/code_checks": (url) =>
      url.searchParams.get("cursor") === "p2"
        ? later()
        : jsonAnswer({ checks: [row("build")], next: "p2" }),
  });
  const checks = renderHook(() => useLatestChecks({ repo: "web", change: 7 }));
  await afterMicrotasks();
  expect(checks.result.current.rows).toBeUndefined();
  await after(1_999);
  expect(readsOf(asked, "code_checks")).toHaveLength(2);
  await after(1);
  expect(readsOf(asked, "code_checks")).toHaveLength(3);
  expect(checks.result.current.rows?.map((r) => r.name)).toEqual(["build", "lint"]);
});

// A REVIEWER'S STANDING FINDINGS REFUSED FOR NOW are read again once the wait is
// out, the dialog still reading meanwhile: drawn refused, its banner said the
// screen retries on its own while nothing did. Mutation: read once.
test("standing findings the engine refused naming a wait are read again once it is out", async () => {
  const asked = stubCodeEngine({
    "/query/code_change": inTurn(refusedFor(2), () =>
      jsonAnswer({ findings: [{ id: "f1", state: "open" }] }),
    ),
  });
  const read = renderHook(() => useStandingFindings(CHANGE, "ada"));
  await afterMicrotasks();
  expect(read.result.current).toMatchObject({ findings: null, error: null });
  await after(1_999);
  expect(readsOf(asked, "code_change")).toHaveLength(1);
  await after(1);
  expect(readsOf(asked, "code_change")).toHaveLength(2);
  expect(read.result.current.findings?.map((f) => f.id)).toEqual(["f1"]);
});

// A DIALOG CLOSED DURING THE WAIT reads nothing more: its closing ends the
// read, and the wait with it. Mutation: drop that abort, and this fails.
test("standing findings whose dialog closed during the engine's wait are not read again", async () => {
  const asked = stubCodeEngine({ "/query/code_change": refusedFor(2) });
  const read = renderHook(() => useStandingFindings(CHANGE, "ada"));
  await afterMicrotasks();
  read.unmount();
  await after(30_000);
  expect(readsOf(asked, "code_change")).toHaveLength(1);
});

// A PART FOLLOWED TO ITS LAST PAGE with no press waits out a page refused for
// now and reads it again: stopped there, a viewed file read as unviewed and
// the toggles held for good. Mutation: page on at a press's rule, and this fails.
test("a followed part's page the engine refused naming a wait is read again once it is out", async () => {
  const mark = (n: number) => ({
    path_digest: `p${n}`,
    file_digest: `f${n}`,
    at: "2026-12-01T00:00:00Z",
  });
  const later = inTurn(refusedFor(2), () => jsonAnswer({ viewed: [mark(2)], viewed_key: "k1" }));
  const asked = stubCodeEngine({
    "/query/code_change": (url) =>
      url.searchParams.get("cursor") === "p2"
        ? later()
        : jsonAnswer({ viewed: [mark(1)], viewed_key: "k1", next: "p2" }),
  });
  const viewed = renderHook(() => usePagedViewed(CHANGE));
  await afterMicrotasks();
  expect(viewed.result.current).toMatchObject({ more: true, paging: true, pageError: null });
  await after(1_999);
  expect(readsOf(asked, "code_change")).toHaveLength(2);
  await after(1);
  expect(readsOf(asked, "code_change")).toHaveLength(3);
  expect(viewed.result.current).toMatchObject({ more: false, paging: false, pageError: null });
  expect(viewed.result.current.items.map((m) => m.path_digest)).toEqual(["p1", "p2"]);
});
