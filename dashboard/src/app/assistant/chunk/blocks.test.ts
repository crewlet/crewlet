// @vitest-environment node

/**
 * Every wire state the assistant draws, mapped to exactly one state of the
 * design system's component that draws it.
 *
 * THE MAPS ARE RECORDS OVER THE WIRE'S UNIONS, so a member the engine adds is
 * a compile error until it is drawn; this holds each value to the
 * component's OWN list of states, so a component state that is renamed or
 * removed fails here rather than drawing nothing. And it pins the two rules
 * the mapping keeps: an `unknown` proposal is the one failed proposal that
 * offers Retry, and a step-up is the dashboard's dialog, never a failure.
 */

import { isValidElement } from "react";
import { describe, expect, test } from "vitest";
import { PROPOSAL_STATES, RUN_STATES, STEP_STATES } from "@crewlethq/ui";
import {
  CHANGE_KIND,
  PROPOSAL_STATE,
  RUN_STATE,
  STEP_STATE,
  WORD_OP,
  changeRowsOf,
  runChipOf,
  thinkingOf,
} from "./blocks.tsx";
import type { TurnView } from "./turn.ts";

describe("each wire state is exactly one component state", () => {
  test("a step's state", () => {
    for (const [wire, kit] of Object.entries(STEP_STATE)) {
      expect(STEP_STATES, wire).toContain(kit);
    }
    expect(Object.keys(STEP_STATE).sort()).toEqual(
      ["done", "failed", "refused", "running", "stopped", "waiting"].sort(),
    );
  });

  test("a turn's phase", () => {
    for (const [phase, kit] of Object.entries(RUN_STATE)) expect(RUN_STATES, phase).toContain(kit);
  });

  test("a proposal's state, with unknown the one failed state that offers Retry", () => {
    for (const [wire, kit] of Object.entries(PROPOSAL_STATE)) {
      expect(PROPOSAL_STATES, wire).toContain(kit);
    }
    expect(PROPOSAL_STATE.proposed).toBe("pending");
    expect(PROPOSAL_STATE.unknown).toBe("failed");
    // NO WIRE STATE IS A STEP-UP: the engine answers an approval that needs
    // a fresh proof with 403 step_up_required, which the dashboard's own
    // dialog confirms before the approval is sent again.
    expect(Object.values(PROPOSAL_STATE)).not.toContain("stepup");
  });

  test("a change's kind and a word's op", () => {
    expect(CHANGE_KIND).toEqual({
      fact: "fact",
      changed: "changed",
      added: "added",
      removed: "removed",
      text: "text",
    });
    expect(WORD_OP).toEqual({ same: "=", added: "+", removed: "-" });
  });
});

describe("the run chip says the turn's state in words", () => {
  const base: TurnView = {
    key: "k",
    id: "t",
    phase: "working",
    seq: 0,
    question: "q",
    page: null,
    attachments: [],
    askedAt: "2026-10-24T09:41:00Z",
    answeredAt: null,
    stepsDone: 0,
    steps: [],
    replies: [],
    cards: [],
    proposals: {},
    actions: [],
    actionStates: {},
    done: null,
    error: null,
    refusal: null,
    stopping: false,
  };
  const at = Date.parse("2026-10-24T09:41:03Z");

  test("working, with the time it has run", () => {
    expect(runChipOf(base, at)).toEqual({ state: "working", title: "Working", meta: "3s" });
  });

  // A LATER ROUND IS WORK: the model thinking again after a step has run is
  // the turn still working. Mutation: title every thinking phase "Thinking"
  // and this reads as a turn that never started.
  test("thinking again after a step reads as working", () => {
    expect(runChipOf({ ...base, phase: "thinking" }, at).title).toBe("Thinking");
    const later = {
      ...base,
      phase: "thinking" as const,
      steps: [
        {
          step_id: "s1",
          index: 1,
          tool: "get_task",
          label: "Read ENG-1",
          state: "done" as const,
          started_at: "2026-10-24T09:41:00Z",
        },
      ],
    };
    expect(runChipOf(later, at)).toEqual({ state: "working", title: "Working", meta: "3s" });
  });

  test("done, with its duration and its steps", () => {
    const done = {
      ...base,
      phase: "completed" as const,
      done: { state: "completed" as const, duration_ms: 5000, steps: 2 },
    };
    expect(runChipOf(done, at)).toEqual({ state: "done", title: "Done in 5s", meta: "2 steps" });
  });

  // A LIVE CHIP COUNTS WHOLE SECONDS ([fmtElapsed]): a tenth of a second
  // churned on every tick and read as a glitch; a finished run is measured
  // ([fmtDuration]) in minutes past one, never as a count of seconds.
  test("a live chip ticks in whole seconds, and a long run is said in minutes", () => {
    const working = {
      ...base,
      phase: "thinking" as const,
      steps: [
        {
          step_id: "s1",
          index: 1,
          tool: "get_task",
          label: "Read ENG-1",
          state: "done" as const,
          started_at: "2026-10-24T09:41:00Z",
        },
      ],
    };
    // 450ms in: "0s", never "0.5s" ticking through tenths.
    expect(runChipOf(working, at - 2550).meta).toBe("0s");
    expect(runChipOf(working, at + 1450).meta).toBe("4s");
    const long = {
      ...base,
      phase: "completed" as const,
      done: { state: "completed" as const, duration_ms: 845_000, steps: 3 },
    };
    expect(runChipOf(long, at).title).toBe("Done in 14m 5s");
  });

  test("done, with no step count when it took no step", () => {
    const done = {
      ...base,
      phase: "completed" as const,
      done: { state: "completed" as const, duration_ms: 1000, steps: 0 },
    };
    expect(runChipOf(done, at)).toEqual({ state: "done", title: "Done in 1s", meta: undefined });
  });

  test("done, read back from a transcript, says no duration it does not know", () => {
    const reloaded = { ...base, phase: "completed" as const, askedAt: "2026-10-24T09:00:00Z" };
    expect(runChipOf(reloaded, at).title).toBe("Done");
  });

  test("waiting for the person's approval", () => {
    expect(runChipOf({ ...base, phase: "awaiting_approval" }, at).title).toBe(
      "Waiting for your approval",
    );
  });

  test("a turn that failed on an access refusal says Not permitted rather than failed", () => {
    const refused = {
      ...base,
      phase: "failed" as const,
      steps: [
        {
          step_id: "s",
          index: 2,
          tool: "create_work_item",
          label: "File a task",
          state: "refused" as const,
          started_at: "2026-10-24T09:41:01Z",
          refusal: {
            code: "unauthorized",
            message: "You do not have the access this needs.",
            grants: ["worklet"],
          },
        },
      ],
    };
    expect(runChipOf(refused, at)).toMatchObject({ state: "refused", title: "Not permitted" });
  });

  // A STEP REFUSED FOR WHAT ASK CREWLET'S OWN CALL NAMED is the model's to
  // correct, and a turn that completed after it did: the chip says it quietly,
  // in its count. Any other refused step still turns the chip. Mutation: count
  // an own call's refusal as any other, or drop it from the meta, and this fails.
  test("a completed turn says a refusal of its own call quietly", () => {
    const step = (index: number, ownCall: boolean) => ({
      step_id: `s${index}`,
      index,
      tool: "read_api",
      label: "Reading seat · github › sre › github",
      state: "refused" as const,
      started_at: "2026-10-24T09:41:01Z",
      refusal: {
        code: ownCall ? "no_such_seat" : "unauthorized",
        message: ownCall
          ? "Ask Crewlet asked for an agent that is not set up on GitHub."
          : "You do not have the access this needs.",
        ...(ownCall ? { own_call: true } : {}),
      },
    });
    const done = (...steps: ReturnType<typeof step>[]) => ({
      ...base,
      phase: "completed" as const,
      steps,
      done: { state: "completed" as const, duration_ms: 5000, steps: 3 },
    });
    expect(runChipOf(done(step(1, true)), at)).toEqual({
      state: "done",
      title: "Done in 5s",
      meta: "3 steps, 1 refused",
    });
    expect(runChipOf(done(step(1, false)), at)).toEqual({
      state: "refused",
      title: "Done in 5s, 1 step refused",
      meta: "3 steps",
    });
    expect(runChipOf(done(step(1, true), step(2, false)), at)).toMatchObject({
      state: "refused",
      title: "Done in 5s, 2 steps refused",
    });
  });

  // A VALUE THE ENGINE DID NOT ACCEPT IS NOT A PERMISSION PROBLEM, and is never
  // drawn as one. Mutation: say Not permitted for every refused step.
  test("a turn that failed on a refused value never says Not permitted", () => {
    const refused = {
      ...base,
      phase: "failed" as const,
      steps: [
        {
          step_id: "s",
          index: 2,
          tool: "propose_page_change",
          label: "Preparing a change to this screen",
          state: "refused" as const,
          started_at: "2026-10-24T09:41:01Z",
          refusal: { code: "invalid_input", message: "One of its values was not accepted." },
        },
      ],
    };
    expect(runChipOf(refused, at).title).toBe("Could not finish step 2");
  });
});

describe("a proposal's change rows", () => {
  const base = {
    proposal_id: "p",
    scope: "server" as const,
    tool: "share_artifact",
    title: "Share artifact",
    digest: `sha256:${"a".repeat(64)}`,
    expires_at: "2026-10-24T10:41:00Z",
    state: "proposed" as const,
    approve_label: "Share",
    changes: [
      {
        kind: "fact" as const,
        field: "artifact",
        label: "Artifact",
        to: [{ text: "Q4 pricing brief" }],
      },
      {
        kind: "changed" as const,
        field: "readers",
        label: "Readers",
        from: [{ text: "Product" }],
        to: [{ text: "Everyone" }],
      },
    ],
  };

  test("say who will see the result as a fact, after the facts and before the changes (D09)", () => {
    const audience = [[{ text: "Product Management" }], [{ text: "Everyone at Nimbus" }]];
    const rows = changeRowsOf({ ...base, audience }, () => {});
    expect(rows.map((r) => r.label)).toEqual(["Artifact", "Who will see it", "Readers"]);
    // EACH ONE AS A PHRASE, its records drawn by the one renderer (`refs.test.tsx`).
    const value = rows[1]?.kind === "fact" ? rows[1].value : null;
    expect(isValidElement(value) && (value.props as { phrases: unknown }).phrases).toEqual(
      audience,
    );
  });

  test("carry no audience row where the visibility does not change", () => {
    expect(changeRowsOf(base, () => {}).map((r) => r.label)).toEqual(["Artifact", "Readers"]);
  });
});

describe("the thinking indicator says what is happening now", () => {
  const base: TurnView = {
    key: "k",
    id: "t",
    phase: "thinking",
    seq: 0,
    question: "q",
    page: null,
    attachments: [],
    askedAt: "2026-10-24T09:41:00Z",
    answeredAt: null,
    stepsDone: 0,
    steps: [],
    replies: [],
    cards: [],
    proposals: {},
    actions: [],
    actionStates: {},
    done: null,
    error: null,
    refusal: null,
    stopping: false,
  };
  const step = (state: "running" | "done", label: string) => ({
    step_id: label,
    index: 1,
    tool: "list_agents",
    label,
    state,
    started_at: "2026-10-24T09:41:00Z",
  });

  // FORTY SECONDS AFTER THE QUESTION, as the indicator reads its clock.
  const at = Date.parse(base.askedAt) + 40_000;

  test("Thinking, with the time since the question, while nothing of the answer is written", () => {
    expect(thinkingOf({ ...base, phase: "sending" }, at)).toEqual({
      status: "Thinking",
      elapsed: "40s",
    });
    expect(thinkingOf(base, at)).toEqual({ status: "Thinking", elapsed: "40s" });
    // An empty message a silent round's cards hang from is not words.
    expect(
      thinkingOf({ ...base, phase: "working", replies: [{ id: "m", text: "  " }] }, at),
    ).toEqual({ status: "Thinking", elapsed: "40s" });
  });

  test("the running step's own sentence while a tool runs", () => {
    const working = {
      ...base,
      phase: "working" as const,
      steps: [step("done", "Listing the agents"), step("running", "Reading Worklet")],
    };
    expect(thinkingOf(working, at)).toEqual({ status: "Reading Worklet" });
  });

  // A LONG ANSWER STILL SAYS IT IS BEING WRITTEN, and for how long. Mutation:
  // leave the mark alone under the words and a reader cannot tell a slow
  // answer from one that stopped.
  test("Answering, with the time since the question, while the answer's words arrive", () => {
    const streaming = {
      ...base,
      phase: "working" as const,
      steps: [step("done", "Listing the agents")],
      replies: [{ id: "m", text: "Both of your agents" }],
    };
    expect(thinkingOf(streaming, at)).toEqual({ status: "Answering", elapsed: "40s" });
    expect(thinkingOf(streaming, at + 65_000)).toEqual({ status: "Answering", elapsed: "1m 45s" });
  });

  test("Stopping once a stop is on its way", () => {
    expect(thinkingOf({ ...base, phase: "working", stopping: true }, at)).toEqual({
      status: "Stopping",
    });
  });

  // NOT WHILE THE PERSON IS WAITED ON, or a change is applied: their cards say so.
  test("nothing once the assistant is not the one busy", () => {
    for (const phase of [
      "awaiting_approval",
      "applying",
      "unconfirmed",
      "refused",
      "completed",
      "stopped",
      "failed",
      "interrupted",
      "expired",
      "budget_exhausted",
    ] as const) {
      expect(thinkingOf({ ...base, phase }, at), phase).toBeNull();
    }
  });
});
