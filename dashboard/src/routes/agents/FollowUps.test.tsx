/**
 * The follow-ups agents scheduled for themselves: asked only where the reader
 * may read the seat's trail, which is who `cancel_followup` admits; each row's
 * task drawn as text; and Cancel asking first, then sending exactly the seat
 * and the follow-up, held with the reason for a reader it cannot act for.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import {
  CancelFollowUp,
  CompanyFollowUps,
  FOLLOWUP_CANCEL_WORDS,
  SeatFollowUps,
  type SeatFollowUp,
} from "./FollowUps.tsx";
import type { FollowUpRow, FollowUpsAnswer } from "~/contract/followups.ts";
import { Router } from "~/app/router.tsx";
import { indexOrg, seatLookup } from "~/lib/seats.ts";
import { useAct, type Act } from "~/lib/useAct.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { WRITE_REASONS } from "~/lib/useWriteAccess.ts";
import { useViewer, type ViewerState } from "~/lib/viewer.ts";
import { CHART_ORG } from "~/test/orgchart.ts";

vi.mock("~/lib/useQuery.ts", () => ({ useQuery: vi.fn() }));
vi.mock("~/lib/useAct.ts", () => ({ useAct: vi.fn() }));
vi.mock("~/lib/viewer.ts", () => ({ useViewer: vi.fn() }));

const NOW = Date.parse("2031-04-14T08:00:00Z");
const INDEX = indexOrg(CHART_ORG);
const WHO = seatLookup(INDEX);
const ID = "6f1c2a9e-3b7d-4c5a-9e8f-0a1b2c3d4e5f";

function followUp(over: Partial<FollowUpRow> = {}): FollowUpRow {
  return {
    id: ID,
    turn_id: "0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11",
    conversation_key: "chat:room",
    task: "Check the deploy went out.",
    at: "2031-04-14T10:00:00Z",
    until: "2031-04-14T10:00:00Z",
    next_fire: "2031-04-14T10:00:00Z",
    last_fire: null,
    working_for: { kind: "seat", seat: "jane" },
    scheduled_by: "swe",
    scheduled_by_kind: "agent",
    scheduled_at: "2031-04-14T07:00:00Z",
    ...over,
  };
}

function act(over: Partial<Act<"cancel_followup">> = {}): Act<"cancel_followup"> {
  return {
    access: { can: true, as: "cto", acts: ["cancel_followup"] },
    busy: false,
    refusal: null,
    run: vi.fn(async () => ({
      kind: "applied" as const,
      tool: "cancel_followup" as const,
      opId: "op-1",
      position: null,
      domain: null,
      result: {},
      caveats: [],
    })) as never,
    retry: vi.fn(async () => null),
    dismiss: vi.fn(),
    ...over,
  };
}

const VIEWER: ViewerState = {
  login: "cto",
  grants: ["worklet"],
  admin: false,
  worklet: true,
  doclet: false,
  chatlet: false,
  gitlet: false,
  handle: "cto",
  owner: "cto",
  name: "CTO",
  acts: ["cancel_followup"],
  project: "",
  kind: "human",
  unbound: false,
  anonymous: false,
  loading: false,
  asking: false,
  failed: null,
  failedRefusal: null,
  configWriter: false,
  configManagedBy: [],
  assistant: "no_model",
  assistantModel: null,
  assistantReadsImages: false,
  assistantCanAssign: false,
  chatVendors: [],
};

/** Each seat's answer, held so a re-render reads the same object, as `useQuery`'s does. */
let answers: Map<string, FollowUpsAnswer>;

beforeEach(() => {
  answers = new Map();
  vi.mocked(useAct).mockReturnValue(act());
  vi.mocked(useViewer).mockReturnValue(VIEWER);
  vi.mocked(useQuery).mockImplementation(((
    _what: string,
    params: { handle: string },
    options?: { enabled?: boolean },
  ) => {
    const enabled = options?.enabled !== false;
    let data = enabled ? answers.get(params.handle) : undefined;
    if (enabled && !data) {
      data = { handle: params.handle, followups: [] };
      answers.set(params.handle, data);
    }
    return {
      data: data ?? null,
      loading: false,
      error: null,
      refusal: null,
      refetch: vi.fn(),
      moved: vi.fn(),
    };
  }) as never);
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const mount = (node: React.ReactNode) =>
  render(
    <LayerHost>
      <ToastProvider>
        <Router>{node}</Router>
      </ToastProvider>
    </LayerHost>,
  );

const row = (over: Partial<FollowUpRow> = {}): SeatFollowUp => ({
  ...followUp(over),
  handle: "swe",
});

// CANCEL ASKS FIRST, says what it does (no more fires; a turn already started
// runs on) and the task it ends, and sends the seat and the id alone.
//
// Mutation: send the press without the dialog, or drop either argument, and
// this reads otherwise.
test("a follow-up's Cancel asks first, then sends its seat and its id", async () => {
  const write = act();
  mount(<CancelFollowUp row={row()} write={write} />);
  fireEvent.click(screen.getByRole("button", { name: /^Cancel the follow-up/ }));
  let dialog = await screen.findByRole("dialog", { name: /Cancel this follow-up\?/ });
  expect(dialog.textContent).toContain(FOLLOWUP_CANCEL_WORDS);
  expect(dialog.textContent).toContain("Check the deploy went out.");
  fireEvent.click(within(dialog).getByRole("button", { name: "Keep it" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(write.run).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("button", { name: /^Cancel the follow-up/ }));
  dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel it" }));
  await waitFor(() => expect(write.run).toHaveBeenCalledTimes(1));
  expect(write.run).toHaveBeenCalledWith({ handle: "swe", followup_id: ID }, expect.anything());
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
});

// CANCEL IS DRAWN FOR A READER IT CANNOT ACT FOR, held with the sentence that
// says why, and opens nothing: the write gate (`app/writeGate.test.tsx`) holds
// this suite to drawing it for each reader the gate refuses.
test.each([
  ["an anonymous reader", "anonymous", WRITE_REASONS.anonymous],
  ["a person the engine does not serve", "not_served", WRITE_REASONS.not_served],
] as const)("Cancel is drawn for %s, held with the reason", (_who, block, reason) => {
  const write = act({ access: { can: false, block, reason } });
  mount(<CancelFollowUp row={row()} write={write} />);
  const button = screen.getByRole("button", { name: /^Cancel the follow-up/ });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(write.run).not.toHaveBeenCalled();
  expect(document.body.textContent).toContain(reason);
});

// A SEAT'S FOLLOW-UPS ARE ITS TRAIL: where the reader may not read it,
// nothing is asked and nothing drawn, so no Cancel is offered to a reader the
// engine would refuse it.
//
// Mutation: ask regardless of `trail`, or draw the card for a reader without
// it, and this reads otherwise.
test("a seat's follow-ups are neither asked nor drawn for a reader who may not read its trail", () => {
  const swe = INDEX.byHandle.get("swe")!;
  const { container } = mount(<SeatFollowUps seat={swe} index={INDEX} trail={false} now={NOW} />);
  expect(container.textContent).toBe("");
  for (const [, , options] of vi.mocked(useQuery).mock.calls) {
    expect(options?.enabled).toBe(false);
  }
});

// A TASK IS ITS MODEL'S WORDS, drawn as text: a link written in it is no link.
// A one-shot recurs "Once" and a recurrence names its cron, its zone and its
// end; the turn that scheduled it is linked, with the conversation it is on.
test("a seat's follow-ups draw each task as text, its recurrence and the turn that scheduled it", () => {
  answers.set("swe", {
    handle: "swe",
    followups: [
      followUp({ task: "Read [the runbook](https://example.com/runbook) **first**." }),
      followUp({
        id: "a9e1d3c5-7b2f-4e6a-8c0d-1f3e5a7b9c2d",
        at: null,
        cron: "0 9 * * 1",
        timezone: "Europe/Berlin",
        until: "2031-05-12T07:00:00Z",
        conversation_key: "",
        working_for: { kind: "nobody" },
        last_fire: "2031-04-07T07:00:00Z",
      }),
    ],
  });
  const swe = INDEX.byHandle.get("swe")!;
  mount(<SeatFollowUps seat={swe} index={INDEX} trail now={NOW} />);
  expect(document.querySelector('a[href="https://example.com/runbook"]')).toBeNull();
  expect(document.body.textContent).toContain("Read the runbook first.");
  expect(document.body.textContent).toContain("Once");
  expect(document.body.textContent).toContain("0 9 * * 1");
  expect(document.body.textContent).toContain("Nobody but its agent");
  expect(document.body.textContent).toContain("Its fires keep a conversation of their own");
  const turn = screen.getByRole("link", { name: "chat:room" });
  expect(turn.getAttribute("href")).toBe("#/live/turns/0193f0c2-6a1e-7c55-9d1a-3b6f0e2a4c11");
  expect(screen.getAllByRole("button", { name: /^Cancel the follow-up/ })).toHaveLength(2);
});

// THE COMPANY'S FOLLOW-UPS ASK ONLY THE SEATS WHOSE TRAIL THE READER READS:
// the CTO's own and the two engineers it leads, never the CEO's, the PM's or
// DevRel's, and draws theirs in one grid by seat.
//
// Mutation: ask every agent seat, or only the reader's own, and the set of
// seats asked reads otherwise.
test("the company's follow-ups ask only the seats the reader holds or leads, and list them by seat", async () => {
  answers.set("swe", { handle: "swe", followups: [followUp()] });
  mount(<CompanyFollowUps index={INDEX} who={WHO} now={NOW} />);
  const asked = new Set(
    vi
      .mocked(useQuery)
      .mock.calls.filter(([what]) => what === "seat_followups")
      .map(([, params]) => (params as { handle: string }).handle),
  );
  expect([...asked].sort()).toEqual(["cto", "fe", "swe"]);
  await screen.findByText("“Check the deploy went out.”");
  expect(screen.getAllByRole("button", { name: /^Cancel the follow-up/ })).toHaveLength(1);
});
