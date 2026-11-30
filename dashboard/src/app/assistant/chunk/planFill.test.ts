/**
 * A plan step's fill stays only once its proposal is applied: a declined,
 * expired or never-made proposal puts the form's draft back and takes the
 * ring off, and a ring is taken off only for its own integration's field.
 */

import { afterEach, expect, test, vi } from "vitest";
import type { AssistantNarrowFrame } from "~/protocol/assistantWire.ts";
import type { AssistantProposalCard } from "~/contract/assistant.ts";
import { clearSpotlight, spotlight, useSpotlight } from "../spotlight.ts";
import { askedIn, beginFill, filled, onFillSettled, planFrame, proposalMoved } from "./planFill.ts";
import { renderHook } from "@testing-library/react";

const step = { tool: "do_setup_step" } as AssistantProposalCard;

function ring(kind = "datadog", field = "site") {
  spotlight({
    kind,
    field,
    label: "Filled by Ask Crewlet",
    tone: "accent",
    pulse: true,
    focus: false,
  });
}

function rung(): string | null {
  const { result } = renderHook(() => useSpotlight());
  return result.current === null ? null : `${result.current.kind}.${result.current.field}`;
}

afterEach(() => {
  clearSpotlight();
  proposalMoved(step, "applied");
});

test("a declined step puts the form back and takes its ring off", () => {
  const undo = vi.fn(() => true);
  ring();
  beginFill("datadog", "site");
  filled(undo);
  proposalMoved(step, "proposed");
  expect(undo).not.toHaveBeenCalled();
  proposalMoved(step, "declined");
  expect(undo).toHaveBeenCalledOnce();
  expect(rung()).toBeNull();
});

test("an applied step keeps what it filled", () => {
  const undo = vi.fn(() => true);
  const settled = vi.fn();
  const off = onFillSettled(settled);
  beginFill("datadog", "site");
  filled(undo);
  proposalMoved(step, "applied");
  off();
  expect(undo).not.toHaveBeenCalled();
  expect(settled).toHaveBeenCalledOnce();
});

test("a turn that ends with no proposal puts the fill back", () => {
  const undo = vi.fn(() => true);
  beginFill("datadog", "site");
  filled(undo);
  askedIn("t1");
  planFrame({ kind: "done", turn_id: "t2" } as AssistantNarrowFrame);
  expect(undo).not.toHaveBeenCalled();
  planFrame({ kind: "done", turn_id: "t1" } as AssistantNarrowFrame);
  expect(undo).toHaveBeenCalledOnce();
});

test("a ring is taken off only for its own integration's field", () => {
  ring("jira", "url");
  clearSpotlight("confluence", "url");
  expect(rung()).toBe("jira.url");
  clearSpotlight("jira");
  expect(rung()).toBeNull();
});
