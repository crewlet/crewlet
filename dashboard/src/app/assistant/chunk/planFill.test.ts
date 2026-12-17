/**
 * A plan step's fill stays only once its own proposal is applied. Declined,
 * expired (by its expiry passing, with no frame), stale on approval, settled
 * in a transcript read again, never made, or the plan stopped: each puts the
 * form's draft back and takes the ring off. A ring is taken off only for its
 * own integration's field. A goal step's approved change rings the fields its
 * rows changed only once it is applied.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { renderHook } from "@testing-library/react";
import type { AssistantNarrowFrame } from "~/protocol/assistantWire.ts";
import type { AssistantCardEvent, AssistantProposalCard } from "~/contract/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { clearSpotlight, spotlight, useNamedSpotlight, useSpotlight } from "../spotlight.ts";

const call = vi.hoisted(() => vi.fn());
vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
  openTurnStream: vi.fn(() => ({ close: () => {} })),
}));

const {
  askedIn,
  beginFill,
  filled,
  onFillSettled,
  planCards,
  planFrame,
  proposalMoved,
  ringWhenApplied,
  stopFill,
  stopRing,
} = await import("./planFill.ts");
const { approve } = await import("./session.ts");

/** The step's proposal for Datadog's region, expiring `inMs` from now. */
function step(id = "p1", inMs = 60_000): AssistantProposalCard {
  return {
    proposal_id: id,
    tool: "do_setup_step",
    state: "proposed",
    digest: "sha256:" + "0".repeat(64),
    expires_at: new Date(Date.now() + inMs).toISOString(),
    changes: [{ kind: "changed", field: "site", label: "Datadog site" }],
  } as unknown as AssistantProposalCard;
}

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

/** A Do it on the region, its fill's undo, and the asking turn `t1`. */
function doIt() {
  const undo = vi.fn(() => true);
  ring();
  beginFill("datadog", "site");
  filled(undo);
  askedIn("t1");
  return undo;
}

const card = (p: AssistantProposalCard) =>
  ({
    kind: "card",
    turn_id: "t1",
    card: { card: { type: "proposal", proposal: p } },
  }) as AssistantNarrowFrame;

beforeEach(() => call.mockReset());

afterEach(() => {
  vi.useRealTimers();
  stopFill("datadog");
  stopRing();
  clearSpotlight();
});

test("a declined step puts the form back and takes its ring off", () => {
  const undo = doIt();
  planFrame(card(step()));
  expect(undo).not.toHaveBeenCalled();
  proposalMoved(step(), "declined");
  expect(undo).toHaveBeenCalledOnce();
  expect(rung()).toBeNull();
});

test("an applied step keeps what it filled", () => {
  const settled = vi.fn();
  const off = onFillSettled(settled);
  const undo = doIt();
  planFrame(card(step()));
  proposalMoved(step(), "applied");
  off();
  expect(undo).not.toHaveBeenCalled();
  expect(settled).toHaveBeenCalledOnce();
});

test("a proposal whose expiry passes with no frame puts the fill back", () => {
  vi.useFakeTimers();
  const undo = doIt();
  planFrame(card(step("p1", 5_000)));
  vi.advanceTimersByTime(4_999);
  expect(undo).not.toHaveBeenCalled();
  vi.advanceTimersByTime(2);
  expect(undo).toHaveBeenCalledOnce();
  expect(rung()).toBeNull();
});

test("approving a card the engine finds stale puts the fill back", async () => {
  const undo = doIt();
  planFrame(card(step()));
  call.mockRejectedValueOnce(
    new RestError(409, { error: "proposal_stale", message: "It moved." }, null, true),
  );
  await approve(step());
  expect(undo).toHaveBeenCalledOnce();
});

test("a transcript read again settles the step's own proposal and no older one", () => {
  const undo = doIt();
  planFrame(card(step("p2")));
  const reread = (p: AssistantProposalCard, state: string) =>
    ({
      card_id: p.proposal_id,
      message_id: "m",
      card: { type: "proposal", proposal: { ...p, state } },
    }) as AssistantCardEvent;
  planCards([reread(step("p1"), "applied")]);
  expect(undo).not.toHaveBeenCalled();
  planCards([reread(step("p2"), "expired")]);
  expect(undo).toHaveBeenCalledOnce();
});

test("a turn that ends with no proposal puts the fill back", () => {
  const undo = doIt();
  planFrame({ kind: "done", turn_id: "t2" } as AssistantNarrowFrame);
  expect(undo).not.toHaveBeenCalled();
  planFrame({ kind: "done", turn_id: "t1" } as AssistantNarrowFrame);
  expect(undo).toHaveBeenCalledOnce();
});

test("stopping the plan puts its fill back", () => {
  const undo = doIt();
  stopFill("jira");
  expect(undo).not.toHaveBeenCalled();
  stopFill("datadog");
  expect(undo).toHaveBeenCalledOnce();
});

test("a ring is taken off only for its own integration's field", () => {
  ring("jira", "url");
  clearSpotlight("confluence", "url");
  expect(rung()).toBe("jira.url");
  clearSpotlight("jira");
  expect(rung()).toBeNull();
});

/** The fields a ring by label names now, or null for none. */
function named(): string[] | null {
  const { result } = renderHook(() => useNamedSpotlight());
  return result.current === null ? null : [...result.current.names];
}

/** A goal step's change: a fact about it, then the rows it changes. */
function change(id = "g1"): AssistantProposalCard {
  return {
    proposal_id: id,
    tool: "set_token_budget",
    state: "proposed",
    changes: [
      { kind: "fact", field: "seat", label: "Seat" },
      { kind: "changed", field: "tokens", label: "Token budget" },
      { kind: "added", field: "window", label: "Window" },
    ],
  } as unknown as AssistantProposalCard;
}

test("a goal step's change rings the fields its rows change once applied, on its screen", () => {
  ringWhenApplied(change(), ["company", "budgets"]);
  planFrame(card(change("other")));
  proposalMoved(change(), "executing");
  expect(named()).toBeNull();
  planFrame(card({ ...change(), state: "applied" }));
  expect(named()).toEqual(["Token budget", "Window"]);
});

test("a goal step's change that is declined, or whose plan stopped, rings nothing", () => {
  ringWhenApplied(change(), ["company", "budgets"]);
  proposalMoved(change(), "declined");
  proposalMoved(change(), "applied");
  expect(named()).toBeNull();
  ringWhenApplied(change(), ["company", "budgets"]);
  stopRing();
  proposalMoved(change(), "applied");
  expect(named()).toBeNull();
});

// Mutation: search a screen for fields alone.
test("a change rings the fields its screen draws, else the section that shows it", () => {
  ringWhenApplied(change(), ["company", "budgets"]);
  proposalMoved(change(), "applied");
  const { result } = renderHook(() => useNamedSpotlight());
  const { find, names } = result.current!;
  const around = (field: string) => {
    const page = document.createElement("main");
    page.innerHTML = `<section><h3>Window</h3>${field}</section>`;
    return find(page, names).map((el) => el.tagName);
  };
  expect(around(`<label>Token budget <input /></label>`)).toEqual(["INPUT"]);
  expect(around("")).toEqual(["SECTION"]);
});

test("a ring by label is never taken off by a setup step's field", () => {
  ringWhenApplied(change(), ["company", "budgets"]);
  proposalMoved(change(), "applied");
  clearSpotlight("datadog", "site");
  clearSpotlight("datadog");
  expect(named()).toEqual(["Token budget", "Window"]);
  expect(rung()).toBeNull();
});
