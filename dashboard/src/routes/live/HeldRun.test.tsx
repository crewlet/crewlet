/**
 * What a held run's page says it waits for: each piece by kind and, where
 * the reader is shown it, its name; how many more; whose choice; and the
 * engine's own instants. No runner sets `hold` yet, so these are fixtures.
 */

import { Tag } from "@crewlethq/ui";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { fmtDateTime } from "~/lib/format.ts";
import type { ExecutorRow, HeldWork, RunHold } from "~/protocol/index.ts";
import { isDrawnAs } from "~/testing.tsx";
import { boardCounts, doingLine } from "./Executors.tsx";
import { HeldRunSummary } from "./HeldRun.tsx";
import { RunStatus } from "./runStatus.tsx";

afterEach(cleanup);

function run(extra: Partial<ExecutorRow> = {}): ExecutorRow {
  return {
    question_waits: false,
    answer_taken: false,
    declined_answers: [],
    answer_ids: [],
    answered_by: "",
    answered_at: "",
    turn_id: "turn-1",
    agent_handle: "ada",
    role: "SWE",
    status: "running",
    harness: "claude",
    placement: "direct",
    task_description: "Ship it",
    question: "",
    question_context: "",
    audience: "",
    audience_handles: [],
    audience_fallback: false,
    branch: "",
    trace_id: "",
    owner: "node-0",
    box_exists: true,
    paused_at: "",
    pause_ttl_seconds: 0,
    started_at: "2026-06-15T12:00:00Z",
    updated_at: "2026-06-15T12:05:00Z",
    answerable_in_chat: false,
    ...extra,
  };
}

function hold(extra: Partial<RunHold> = {}): RunHold {
  return {
    held_since: "2026-06-15T12:06:00Z",
    held_for: [{ id: "call_1", kind: "subagent", name: "review the diff" }],
    held_for_more: 0,
    next_check_at: "2026-06-15T14:06:00Z",
    hold_by: "agent",
    ...extra,
  };
}

/** The caption of each held piece, in order. */
function pieces(container: HTMLElement): string[] {
  return [...container.querySelectorAll("section > span.t-caption")].map(
    (s) => s.textContent ?? "",
  );
}

/** A RUN THAT IS NOT HELD SHOWS NOTHING, absent or null alike. */
test("a run with no hold draws no hold", () => {
  render(<HeldRunSummary run={run()} />);
  render(<HeldRunSummary run={run({ hold: null })} />);
  expect(screen.queryByText("Held open for")).toBeNull();
});

/**
 * HELD BY ITS AGENT: what it waits for, whose choice that is, and the
 * engine's two instants, as the times they are.
 */
test("a run its agent keeps open says so, with when it was held and is next asked", () => {
  const { container } = render(<HeldRunSummary run={run({ hold: hold() })} />);
  expect(pieces(container)).toEqual(["Sub-agent review the diff"]);
  const text = container.textContent ?? "";
  expect(text).toContain("Its agent chose to keep the run open for this work.");
  expect(text).toContain(`Held since ${fmtDateTime("2026-06-15T12:06:00Z")}`);
  expect(text).toContain(`next asked at ${fmtDateTime("2026-06-15T14:06:00Z")}`);
});

/** HELD BY THE DEFAULT RULES, where the agent gave no answer. */
test("a run the default rules keep open says its agent has not said", () => {
  const { container } = render(
    <HeldRunSummary run={run({ hold: hold({ hold_by: "default" }) })} />,
  );
  expect(container.textContent).toContain(
    "Its agent has not said what becomes of this work, so the engine's default rules keep the run open.",
  );
  expect(container.textContent).not.toContain("chose to keep");
});

/**
 * A READER NOT SHOWN THE RUN'S BODY gets the kind alone: no name, and no
 * empty code mark where one would be.
 *
 * Mutation: draw the name when it is empty, and an empty code mark follows
 * the kind.
 */
test("a piece with no name shows its kind alone", () => {
  const { container } = render(
    <HeldRunSummary
      run={run({
        hold: hold({
          held_for: [
            { id: "", kind: "shell" },
            { id: "", kind: "shell", name: "" },
          ],
        }),
      })}
    />,
  );
  expect(pieces(container)).toEqual(["Shell command", "Shell command"]);
  expect(container.querySelectorAll("code")).toHaveLength(0);
});

/** A KIND THIS DASHBOARD DOES NOT KNOW is still work waited for, said plainly. */
test("an unknown kind reads as other work", () => {
  const { container } = render(
    <HeldRunSummary
      run={run({
        hold: hold({
          held_for: [
            { id: "x", kind: "unknown", name: "probe" },
            { id: "y", kind: "monitor" as HeldWork["kind"] },
          ],
        }),
      })}
    />,
  );
  expect(pieces(container)).toEqual(["Other work probe", "Other work"]);
});

/**
 * FIVE NAMED AND THE REST COUNTED.
 *
 * Mutation: drop the count, and a run held for twelve pieces reads as held
 * for five.
 */
test("five pieces and how many more", () => {
  const five: HeldWork[] = [1, 2, 3, 4, 5].map((n) => ({
    id: `s${n}`,
    kind: "shell",
    name: `job ${n}`,
  }));
  const { container } = render(
    <HeldRunSummary run={run({ hold: hold({ held_for: five, held_for_more: 7 }) })} />,
  );
  expect(pieces(container)).toEqual([
    "Shell command job 1",
    "Shell command job 2",
    "Shell command job 3",
    "Shell command job 4",
    "Shell command job 5",
    "+7 more",
  ]);
});

/**
 * KEYED BY POSITION: ids repeat and are empty, and every piece is still drawn,
 * in order, through a change of the list.
 *
 * Mutation: key the rows by id, and React warns of the repeated key and keeps
 * a stale row through the re-render.
 */
test("pieces with repeated or empty ids each render, in order", () => {
  const errors = vi.spyOn(console, "error").mockImplementation(() => {});
  try {
    const first: HeldWork[] = [
      { id: "work-0123456789abcdef", kind: "shell", name: "make watch" },
      { id: "work-0123456789abcdef", kind: "subagent", name: "write tests" },
      { id: "", kind: "shell" },
      { id: "", kind: "subagent" },
    ];
    const { container, rerender } = render(
      <HeldRunSummary run={run({ hold: hold({ held_for: first }) })} />,
    );
    expect(pieces(container)).toEqual([
      "Shell command make watch",
      "Sub-agent write tests",
      "Shell command",
      "Sub-agent",
    ]);
    const second: HeldWork[] = [
      { id: "work-0123456789abcdef", kind: "subagent", name: "write tests" },
      { id: "", kind: "subagent" },
    ];
    rerender(<HeldRunSummary run={run({ hold: hold({ held_for: second }) })} />);
    expect(pieces(container)).toEqual(["Sub-agent write tests", "Sub-agent"]);
    expect(container.textContent).not.toContain("work-0123456789abcdef");
    expect(errors).not.toHaveBeenCalled();
  } finally {
    errors.mockRestore();
  }
});

/** A NAME IS TEXT: markup in it is drawn as characters, never as an element or a link. */
test("a name is drawn as text", () => {
  const { container } = render(
    <HeldRunSummary
      run={run({
        hold: hold({
          held_for: [{ id: "a", kind: "shell", name: '<a href="https://example.com">x</a>' }],
        }),
      })}
    />,
  );
  expect(container.querySelector("a")).toBeNull();
  expect(container.textContent).toContain('<a href="https://example.com">x</a>');
});

/**
 * A HELD RUN READS AS HELD, not as at work: its status and what it is doing
 * say so wherever the run is drawn.
 */
test("a held run's status and doing line say it is held", () => {
  const held = run({ hold: hold() });
  render(<RunStatus status={held.status} ending={held.ending} hold={held.hold} />);
  expect(screen.getByText("held open")).toBeTruthy();
  expect(doingLine(held)).toBe("Held open for work its agent left running.");
  expect(doingLine(run())).toBe("The harness is working.");
});

/**
 * A HELD RUN THAT PARKS READS AS PARKED: a held agent asked at a check, or
 * woken by a note, can put a question to a person, and the hold stays on its
 * row through the park, which is what the run then waits on.
 *
 * Mutation: check the hold before the status, and the park reads "held open"
 * in the tone of a run at work.
 */
test.each(["awaiting_clarification", "reseed"] as const)(
  "a held run parked as %s reads as the park, in a warning tone",
  (status) => {
    const parked = run({ status, hold: hold() });
    const { container } = render(
      <RunStatus status={parked.status} ending={parked.ending} hold={parked.hold} />,
    );
    expect(screen.queryByText("held open")).toBeNull();
    expect(screen.getByText(status.replace(/_/g, " "))).toBeTruthy();
    // THE TAG ITSELF, the element the design system draws its tone on.
    const tag = container.firstElementChild as HTMLElement;
    expect(isDrawnAs(tag, Tag, { variant: "warning", children: "" }, { children: "" })).toBe(true);
    expect(doingLine(parked)).not.toContain("Held open");
  },
);

/**
 * A FINISHING RUN READS AS FINISHING, never as ending: its turn's ending is
 * decided, and waits on the harness's own passes after the turn, still at work
 * in its box (ADR-2865).
 *
 * Mutation: check the ending before the status, and it reads "ending".
 */
test("a finishing run reads as finishing, in the tone of a run at work", () => {
  const finishing = run({
    status: "finishing",
    ending: { at: "2026-12-19T10:00:00Z", reason: "", stopped_by: "" },
  });
  const { container } = render(
    <RunStatus status={finishing.status} ending={finishing.ending} hold={finishing.hold} />,
  );
  expect(screen.queryByText("ending")).toBeNull();
  expect(screen.getByText("finishing")).toBeTruthy();
  const tag = container.firstElementChild as HTMLElement;
  expect(isDrawnAs(tag, Tag, { variant: "info", children: "" }, { children: "" })).toBe(true);
  expect(doingLine(finishing)).toContain("wrapping up");
});

/**
 * ONE THAT WAITS FOR THE RECORD OF ITS TURN'S END ALONE has no harness at work,
 * though it waits in the same status: it reads as ending, and says for what.
 *
 * Mutation: go by the status alone, in the tag or in the line.
 */
test("a finishing run with only its end to record reads as ending", () => {
  const recording = run({
    status: "finishing",
    ending: { at: "2026-12-19T10:00:00Z", reason: "", stopped_by: "", recording_end: true },
  });
  render(<RunStatus status={recording.status} ending={recording.ending} hold={recording.hold} />);
  expect(screen.queryByText("finishing")).toBeNull();
  expect(screen.getByText("ending")).toBeTruthy();
  expect(doingLine(recording)).toContain("recording how it ended");
});

/**
 * A HELD RUN THAT PARKS SHOWS NO HOLD SUMMARY: it waits on the question its
 * status names, and "next asked at" under it would say otherwise. A running
 * held run still shows it.
 *
 * Mutation: gate the summary on `run.hold` alone, and the parked run shows it.
 */
test("a parked held run shows no hold summary, and a running one does", () => {
  render(
    <HeldRunSummary
      run={run({ status: "awaiting_clarification", question_waits: true, hold: hold() })}
    />,
  );
  expect(screen.queryByText("Held open for")).toBeNull();
  render(<HeldRunSummary run={run({ hold: hold() })} />);
  expect(screen.getByText("Held open for")).toBeTruthy();
});

/**
 * THE BOARD COUNTS HELD RUNS APART FROM RUNNING ONES, so its header and stat
 * cards say what its rows do; a held run that parks counts as waiting.
 *
 * Mutation: count a held run as running, and the header says two run while
 * one row reads "held open".
 */
test("the board counts held runs apart from running and waiting ones", () => {
  const counts = boardCounts([
    run({ turn_id: "a" }),
    run({ turn_id: "b", hold: hold() }),
    run({ turn_id: "c", hold: null }),
    run({ turn_id: "d", status: "awaiting_clarification", question_waits: true, hold: hold() }),
    run({
      turn_id: "e",
      hold: hold(),
      ending: { at: "2026-06-15T12:07:00Z", reason: "stopped", stopped_by: "jane" },
    }),
  ]);
  expect(counts).toEqual({ running: 2, held: 1, waiting: 1 });
  expect(boardCounts([])).toEqual({ running: 0, held: 0, waiting: 0 });
});
