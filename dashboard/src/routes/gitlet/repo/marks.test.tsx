/**
 * A list of commits' marks: asked once per page by its whole ids, a refusal
 * said once, and asked again each minute only while a check on screen runs,
 * a re-ask the node refused being asked again only on the engine's wait.
 */

import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { CODE_POSITION, jsonAnswer, stubCodeEngine } from "~/test/codeScreens.tsx";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { CODE_LOG_POLL_MS } from "../logPoll.ts";
import { useCommitMarks } from "./marks.ts";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const A = "a".repeat(40);
const B = "b".repeat(40);
const C = "c".repeat(40);

function Marks({ pages }: { pages: string[][] }) {
  const marks = useCommitMarks("web", pages);
  return (
    <ul>
      {pages.flat().map((oid) => {
        const m = marks.of(oid);
        const word = m === undefined ? "waiting" : (m?.checks?.[0]?.state ?? "none");
        return <li key={oid}>{`${oid.slice(0, 1)} ${word}`}</li>;
      })}
      {marks.failed && <li>{`failed ${marks.failed.code}: ${marks.failed.sentence ?? ""}`}</li>}
    </ul>
  );
}

const rows = () => screen.getAllByRole("listitem").map((li) => li.textContent);

/** The engine answering marks: `state` for A's rollup, none for the rest. */
function stubMarks(state: () => string) {
  return stubCodeEngine({
    "/query/code_commit_marks": () =>
      jsonAnswer({
        commit_marks: [
          { commit: A, checks: [{ target: "refs/heads/main", state: state(), counts: {} }] },
        ],
        position: CODE_POSITION,
        level: "session",
      }),
  });
}

// ONE ASK PER PAGE, by its whole ids: a page added asks for itself alone, and a commit with
// no marks reads none, never waiting. Mutation: ask every page again on Load more.
test("each page's marks are asked once, by its whole ids", async () => {
  const asked = stubMarks(() => "passed");
  const view = render(<Marks pages={[[A, B]]} />);
  expect(rows()).toEqual(["a waiting", "b waiting"]);
  await afterMicrotasks();
  expect(rows()).toEqual(["a passed", "b none"]);
  view.rerender(<Marks pages={[[A, B], [C]]} />);
  await afterMicrotasks();
  expect(rows()).toEqual(["a passed", "b none", "c none"]);
  expect(asked.map((u) => u.searchParams.get("commits"))).toEqual([`${A},${B}`, C]);
  expect(asked.every((u) => u.searchParams.get("name") === "web")).toBe(true);
});

// A RUNNING CHECK IS ASKED AGAIN each minute, a settled one never. Mutation: poll always.
test("a running check is asked again and a settled one is not", async () => {
  vi.useFakeTimers();
  let state = "running";
  const asked = stubMarks(() => state);
  render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  expect(rows()).toEqual(["a running"]);
  state = "passed";
  act(() => {
    vi.advanceTimersByTime(CODE_LOG_POLL_MS);
  });
  await afterMicrotasks();
  expect(asked).toHaveLength(2);
  expect(rows()).toEqual(["a passed"]);
  act(() => {
    vi.advanceTimersByTime(5 * CODE_LOG_POLL_MS);
  });
  await afterMicrotasks();
  expect(asked).toHaveLength(2);
});

// A FAILED RE-ASK KEEPS THE MARKS DRAWN, and the next minute asks again. Mutation: store the
// failure over the page's marks.
test("a failed re-ask keeps the marks already drawn", async () => {
  vi.useFakeTimers();
  let fail = false;
  const asked = stubCodeEngine({
    "/query/code_commit_marks": () =>
      fail
        ? engineJson({ error: "query_failed" }, 500)
        : jsonAnswer({
            commit_marks: [
              { commit: A, checks: [{ target: "refs/heads/main", state: "running", counts: {} }] },
            ],
            position: CODE_POSITION,
            level: "session",
          }),
  });
  render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  expect(rows()).toEqual(["a running"]);
  fail = true;
  act(() => {
    vi.advanceTimersByTime(CODE_LOG_POLL_MS);
  });
  await afterMicrotasks();
  expect(asked).toHaveLength(2);
  expect(rows()).toEqual(["a running"]);
  act(() => {
    vi.advanceTimersByTime(CODE_LOG_POLL_MS);
  });
  await afterMicrotasks();
  expect(asked).toHaveLength(3);
});

/** `oid`'s marks: one check, running. */
const running = (oid: string) => [
  { commit: oid, checks: [{ target: "refs/heads/main", state: "running", counts: {} }] },
];

/** Marks for A, a running check, until `refusal()` names an answer to give instead. */
function stubRunning(refusal: () => Response | null) {
  return stubCodeEngine({
    "/query/code_commit_marks": () =>
      refusal() ??
      jsonAnswer({
        commit_marks: [
          { commit: A, checks: [{ target: "refs/heads/main", state: "running", counts: {} }] },
        ],
        position: CODE_POSITION,
        level: "session",
      }),
  });
}

/** Moves the clock and lets what it wakes settle. */
async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
  await afterMicrotasks();
}

// A RE-ASK THE NODE COULD NOT ANSWER YET is asked again when it said, never
// on the minute: the minute's tick holds off while the wait runs. Mutation:
// treat it as any failed re-ask and the next ask waits the whole minute.
test("a re-ask the node could not answer yet is asked again on the wait it named", async () => {
  vi.useFakeTimers();
  let refuse: Response | null = null;
  const asked = stubRunning(() => refuse);
  render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  refuse = engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "7" });
  await advance(CODE_LOG_POLL_MS);
  expect(asked).toHaveLength(2);
  refuse = null;
  await advance(7_000 - 1);
  expect(asked).toHaveLength(2);
  await advance(1);
  expect(asked).toHaveLength(3);
  expect(rows()).toEqual(["a running"]);
  // ANSWERED, the minute asks again as before.
  await advance(CODE_LOG_POLL_MS - 7_000);
  expect(asked).toHaveLength(4);
});

// A PAGE'S FIRST ASK THE NODE COULD NOT ANSWER YET is asked again when the
// wait it named ends, said nowhere meanwhile: the page stays unanswered, and
// nothing else (another page answering) asks it early. Mutation: store the
// first ask's refusal as the page's answer and it is said and never asked again.
test("a first ask the node could not answer yet is asked again on the wait it named", async () => {
  vi.useFakeTimers();
  let refuse: Response | null = engineJson({ error: "unavailable", detail: "catching up" }, 503, {
    "Retry-After": "4",
  });
  // EACH PAGE ITS OWN MARKS: A's check runs, B has none.
  const asked = stubCodeEngine({
    "/query/code_commit_marks": (url) =>
      refuse ??
      jsonAnswer({
        commit_marks: url.searchParams.get("commits") === A ? running(A) : [],
        position: CODE_POSITION,
        level: "session",
      }),
  });
  const view = render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  expect(asked).toHaveLength(1);
  expect(rows()).toEqual(["a waiting"]);
  refuse = null;
  view.rerender(<Marks pages={[[A], [B]]} />);
  await afterMicrotasks();
  expect(asked.map((u) => u.searchParams.get("commits"))).toEqual([A, B]);
  await advance(4_000 - 1);
  expect(asked).toHaveLength(2);
  expect(rows()).toEqual(["a waiting", "b none"]);
  await advance(1);
  expect(asked.map((u) => u.searchParams.get("commits"))).toEqual([A, B, A]);
  expect(rows()).toEqual(["a running", "b none"]);
});

// NOR DOES THE MINUTE ASK INSIDE A WAIT: refusals waited out one after another
// leave a wait across the minute's tick, which held its ask until the wait
// ended. Mutation: let the minute's tick through and it asks 25 s early.
test("the minute does not ask inside a wait the engine named", async () => {
  vi.useFakeTimers();
  const waits = [30, 25, 30];
  let refusing = false;
  const asked = stubRunning(() => {
    if (!refusing || waits.length === 0) return null;
    return engineJson({ error: "unavailable", detail: "catching up" }, 503, {
      "Retry-After": String(waits.shift()),
    });
  });
  render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  refusing = true;
  // The minute's ask at 60 s, then the engine's at 90 s and 115 s; the last
  // names thirty seconds, across the minute's tick at 120 s.
  await advance(CODE_LOG_POLL_MS + 30_000 + 25_000);
  expect(asked).toHaveLength(4);
  await advance(145_000 - 115_000 - 1);
  expect(asked).toHaveLength(4);
  await advance(1);
  expect(asked).toHaveLength(5);
});

// A ZERO IS SAID, BESIDE THE MARKS DRAWN, and nothing asks it again on a
// timer: the minute only repeated a refusal waiting cannot change. Try again
// asks. Mutation: keep a zero's page on the minute and it is asked again.
test("a re-ask the node says no wait answers is said, and leaves the minute's asks", async () => {
  vi.useFakeTimers();
  let refuse: Response | null = null;
  const asked = stubRunning(() => refuse);
  render(<Marks pages={[[A]]} />);
  await afterMicrotasks();
  refuse = engineJson({ error: "unavailable", detail: "the code log is full" }, 503);
  await advance(CODE_LOG_POLL_MS);
  expect(rows()).toEqual(["a running", "failed unavailable: the code log is full"]);
  await advance(5 * CODE_LOG_POLL_MS);
  expect(asked).toHaveLength(2);
});

// A REFUSAL IS ITS CODE AND THE ENGINE'S SENTENCE, once. Mutation: drop the sentence.
test("a refused read is its code and the engine's sentence", async () => {
  stubCodeEngine({
    "/query/code_commit_marks": () =>
      engineJson({ error: "unavailable", detail: "this node answers no marks yet" }, 503),
  });
  render(<Marks pages={[[A], [B]]} />);
  await afterMicrotasks();
  expect(rows()).toEqual([
    "a waiting",
    "b waiting",
    "failed unavailable: this node answers no marks yet",
  ]);
});
