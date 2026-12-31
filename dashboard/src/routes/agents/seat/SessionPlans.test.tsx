/**
 * A session's plans panel, drawn as units: what it shows of each kind of
 * harness, and where the reset is drawn, held or absent. The shapes are the
 * engine's (`contract/sessions.ts`), which `internal/api/queries`'
 * `TestTheSessionPlansPanelReadsWhatTheAnswerSends` holds to the answer.
 */

import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";

import { RESET_APPLIES, SessionPlansView } from "./SessionPlans.tsx";
import type { ExecutorSessionPlansAnswer, ExecutorSessionRow } from "~/contract/sessions.ts";
import type { Act } from "~/lib/useAct.ts";
import { WRITE_REASONS } from "~/lib/useWriteAccess.ts";

afterEach(cleanup);

const TURN = "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11";

function row(over: Partial<ExecutorSessionRow> = {}): ExecutorSessionRow {
  return {
    turn_id: TURN,
    conversation_key: "chat:room",
    work_key: "",
    harness: "claude-code",
    harness_version: "2.1.330",
    captured_at: "2026-10-30T12:00:00Z",
    ended_at: "2026-10-30T12:05:00Z",
    ending: null,
    ask_excerpt: "Fix the flaky cache test.",
    kept: true,
    object_bytes: 2048,
    media_bytes: 0,
    summary_kept: false,
    summary_bytes: 0,
    in_progress: false,
    continuable: null,
    not_continuable: "said on the transcript's first page, which a read of the plans does not ask",
    ...over,
  };
}

function answer(over: Partial<ExecutorSessionPlansAnswer> = {}): ExecutorSessionPlansAnswer {
  return {
    handle: "swe",
    session: row(),
    state: "read",
    plans: {
      kind: "files",
      resettable: true,
      files: [
        { path: `tasks/${TURN}/1.json`, text: '{"subject":"Fix the race"}', bytes: 26, cut: false },
      ],
    },
    reset: null,
    bounds: { bytes: 1 << 20, files: 200 },
    read_level: "stale",
    position: { stream: "CREWLET_EXECUTOR_LOG", generation: 1, seq: 42 },
    complete: true,
    ...over,
  };
}

function act(over: Partial<Act<"reset_session_plans">> = {}): Act<"reset_session_plans"> {
  return {
    access: { can: true, as: "ada", acts: ["reset_session_plans"] },
    busy: false,
    refusal: null,
    run: vi.fn(async () => null),
    retry: vi.fn(async () => null),
    dismiss: vi.fn(),
    ...over,
  };
}

test("a files session shows each file and resets its conversation's plans from the next launch", () => {
  const reset = act();
  render(<SessionPlansView answer={answer()} handle="swe" turn={TURN} reset={reset} />);
  expect(screen.getByText(`tasks/${TURN}/1.json`)).toBeTruthy();
  expect(document.body.textContent).toContain("Fix the race");
  expect(document.body.textContent).toContain(RESET_APPLIES);
  fireEvent.click(screen.getByRole("button", { name: "Reset plans" }));
  expect(reset.run).toHaveBeenCalledWith({ handle: "swe", turn_id: TURN }, expect.anything());
});

// RESET PLANS IS DRAWN FOR A READER WHO CANNOT RESET, held with the sentence
// that says why: it makes a change through the act gate
// (`reset_session_plans`), so the write gate (`app/writeGate.test.tsx`) holds
// this suite to drawing it for each reader the gate refuses.
test.each([
  ["an anonymous reader", "anonymous", WRITE_REASONS.anonymous],
  ["a person the engine does not serve", "not_served", WRITE_REASONS.not_served],
] as const)("Reset plans is drawn for %s, held with the reason", (_who, block, reason) => {
  const reset = act({ access: { can: false, block, reason } });
  render(<SessionPlansView answer={answer()} handle="swe" turn={TURN} reset={reset} />);
  const button = screen.getByRole("button", { name: "Reset plans" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(reset.run).not.toHaveBeenCalled();
  expect(document.body.textContent).toContain(reason);
});

test("a session whose harness keeps its plans in the record shows its plan read-only, with no reset", () => {
  const plans = {
    kind: "in_record" as const,
    why: "kept in the conversation record",
    resettable: false,
    not_resettable: "its plans are kept in the conversation record, which is never rewritten",
    files: [
      { tool: "TodoList", at: "2026-10-30T12:01:00Z", text: '{"todos":[]}', bytes: 12, cut: false },
    ],
  };
  render(
    <SessionPlansView
      answer={answer({ session: row({ harness: "kimi" }), plans })}
      handle="swe"
      turn={TURN}
      reset={act()}
    />,
  );
  expect(screen.queryByRole("button", { name: "Reset plans" })).toBeNull();
  expect(document.body.textContent).toContain("Read-only, kept in the conversation record");
  expect(document.body.textContent).toContain(plans.not_resettable);
  expect(screen.getByText("TodoList call")).toBeTruthy();
});

test("a session whose harness keeps none says why, with no reset", () => {
  const plans = {
    kind: "none" as const,
    why: "this harness keeps no plans a session carries",
    resettable: false,
    not_resettable: "this harness keeps no plans",
    files: [],
  };
  render(<SessionPlansView answer={answer({ plans })} handle="swe" turn={TURN} reset={act()} />);
  expect(screen.queryByRole("button", { name: "Reset plans" })).toBeNull();
  expect(document.body.textContent).toContain(plans.why);
});

// WITHHELD IS NOT NONE: the plans of a turn that held an email are not read by
// who may not read it, and the panel says so, never that the session kept none.
// Mutation: draw the empty list, or drop the sentence.
test("plans out of an email say why they are missing, never that there are none", () => {
  const why = "You may not read those emails.";
  render(
    <SessionPlansView
      answer={answer({
        session: row({ emails: "email", ask_excerpt: "" }),
        plans: { kind: "files", resettable: true, files: [] },
        emails_withheld: why,
      })}
      handle="swe"
      turn={TURN}
      reset={act()}
    />,
  );
  expect(screen.getByText(why)).toBeTruthy();
  expect(document.body.textContent).not.toContain("kept no plan");
  expect(screen.getByRole("button", { name: /Reset/ })).toBeTruthy();
});

test("the shed note and a recorded reset are said", () => {
  const shed = "The pack left out tasks/s/9.json (3.0 MiB) to keep the session within its bound.";
  render(
    <SessionPlansView
      answer={answer({
        session: row({ shed_note: shed }),
        reset: {
          by_kind: "person",
          by: "ada",
          at: "2026-11-02T09:00:00Z",
          pending: true,
          applies: "It applies from the conversation's next launch.",
        },
      })}
      handle="swe"
      turn={TURN}
      reset={act()}
    />,
  );
  expect(document.body.textContent).toContain(shed);
  expect(document.body.textContent).toContain("Reset by ada");
  expect(document.body.textContent).toContain(
    "This session's next launch starts without these plans.",
  );
});
