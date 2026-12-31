/**
 * The follow-ups agents scheduled for themselves: a seat's asked only where the
 * reader may read its trail, every other seat's working for the reader from one
 * read of theirs, which is who `cancel_followup` admits; each row's task drawn
 * as text and each follow-up once; and Cancel asking first, then sending
 * exactly the seat and the follow-up, held with the reason for a reader it
 * cannot act for.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";

import {
  CancelFollowUp,
  CompanyFollowUps,
  FOLLOWUP_CANCEL_WORDS,
  SeatFollowUps,
} from "./FollowUps.tsx";
import type { FollowUpRow, FollowUpsAnswer, FollowUpsForMeAnswer } from "~/contract/followups.ts";
import { buildPageView } from "~/app/assistant/view.ts";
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
vi.mock("~/lib/store-hooks.ts", async (original) => ({
  ...(await original<typeof import("~/lib/store-hooks.ts")>()),
  // A PAGE AFTER THE FIRST is never asked in these cases: no answer names one.
  useClient: () => ({ socket: { query: vi.fn() } }),
}));

const NOW = Date.parse("2031-04-14T08:00:00Z");
const INDEX = indexOrg(CHART_ORG);
const WHO = seatLookup(INDEX);
const ID = "6f1c2a9e-3b7d-4c5a-9e8f-0a1b2c3d4e5f";

function followUp(over: Partial<FollowUpRow> = {}): FollowUpRow {
  return {
    handle: "swe",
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
  chatVendor: null,
  trackerVendor: null,
  knowledgeVendor: null,
};

/** Each seat's answer, held so a re-render reads the same object, as `useQuery`'s does. */
let answers: Map<string, FollowUpsAnswer>;
/** The reader's own, every seat's working for them, held likewise. */
let mine: FollowUpsForMeAnswer;

beforeEach(() => {
  answers = new Map();
  mine = { followups: [] };
  vi.mocked(useAct).mockReturnValue(act());
  vi.mocked(useViewer).mockReturnValue(VIEWER);
  vi.mocked(useQuery).mockImplementation(((
    what: string,
    params: { handle: string },
    options?: { enabled?: boolean },
  ) => {
    const enabled = options?.enabled !== false;
    if (what === "followups_for_me") {
      const data = enabled ? mine : null;
      return { data, loading: false, error: null, refusal: null, refetch: vi.fn(), moved: vi.fn() };
    }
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

// CANCEL ASKS FIRST, says what it does (no more fires; a turn already started
// runs on) and the task it ends, and sends the seat and the id alone.
//
// Mutation: send the press without the dialog, or drop either argument, and
// this reads otherwise.
test("a follow-up's Cancel asks first, then sends its seat and its id", async () => {
  const write = act();
  mount(<CancelFollowUp row={followUp()} write={write} />);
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
  mount(<CancelFollowUp row={followUp()} write={write} />);
  const button = screen.getByRole("button", { name: /^Cancel the follow-up/ });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(button);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(write.run).not.toHaveBeenCalled();
  expect(document.body.textContent).toContain(reason);
});

// A TASK OUT OF AN EMAIL is not the reader's to read unless the email is: the row
// says it is hidden and the list why, in the engine's words, once, and its
// Cancel, which the reader still has, quotes nothing. One the reader may read is
// drawn, and kept out of what goes along with a question to Ask Crewlet.
//
// Mutation: draw the empty task in its quote marks, drop the sentence, or drop
// the mark from the task or from Cancel's name.
test("a follow-up's task out of an email is hidden with the reason, or kept from Ask Crewlet", async () => {
  const swe = INDEX.byHandle.get("swe")!;
  const why = "You may not read those emails.";
  mine = {
    followups: [
      followUp({ task: "", emails: "email", working_for: { kind: "seat", seat: "cto" } }),
    ],
    emails_withheld: why,
  };
  for (const list of [
    <SeatFollowUps seat={swe} index={INDEX} trail={false} now={NOW} />,
    <CompanyFollowUps index={INDEX} who={WHO} now={NOW} />,
  ]) {
    mount(list);
    expect(await screen.findByText("Hidden")).toBeTruthy();
    expect(screen.getAllByText(why)).toHaveLength(1);
    expect(document.body.textContent).not.toContain("“”");
    fireEvent.click(screen.getByRole("button", { name: "Cancel this follow-up" }));
    const dialog = await screen.findByRole("dialog", { name: /Cancel this follow-up\?/ });
    expect(dialog.textContent).not.toContain("“”");
    cleanup();
  }

  for (const emails of ["email", undefined]) {
    answers.set("swe", {
      handle: "swe",
      followups: [followUp({ task: "Refund the zebra.", ...(emails ? { emails } : {}) })],
    });
    mount(<SeatFollowUps seat={swe} index={INDEX} trail now={NOW} />);
    fireEvent.click(await screen.findByRole("button", { name: /^Cancel the follow-up “Refund/ }));
    expect((await screen.findByRole("dialog")).textContent).toContain("Refund the zebra.");
    const told = JSON.stringify(buildPageView(document.body));
    expect(told.includes("zebra"), `a turn that held ${emails ?? "none"}`).toBe(!emails);
    cleanup();
  }
});

// A SEAT'S FOLLOW-UPS ARE ITS TRAIL: where the reader may not read it, the
// seat is never asked, and only the follow-ups working for the reader are
// drawn, from the one read of theirs; with none, nothing is, so no Cancel is
// offered to a reader the engine would refuse it.
//
// Mutation: ask the seat regardless of `trail`, draw another seat's row from
// the reader's own read, or draw the card with none of theirs, and this reads
// otherwise.
test("a seat's trail is not asked for a reader who may not read it, who sees only theirs", async () => {
  const swe = INDEX.byHandle.get("swe")!;
  const { container } = mount(<SeatFollowUps seat={swe} index={INDEX} trail={false} now={NOW} />);
  expect(container.textContent).toBe("");
  cleanup();
  mine = {
    followups: [
      followUp({ working_for: { kind: "seat", seat: "cto" } }),
      followUp({
        handle: "pm",
        id: "a9e1d3c5-7b2f-4e6a-8c0d-1f3e5a7b9c2d",
        task: "Ask the PM's question again.",
        working_for: { kind: "seat", seat: "cto" },
      }),
    ],
  };
  mount(<SeatFollowUps seat={swe} index={INDEX} trail={false} now={NOW} />);
  await screen.findByText("“Check the deploy went out.”");
  expect(document.body.textContent).not.toContain("Ask the PM's question again.");
  expect(screen.getAllByRole("button", { name: /^Cancel the follow-up/ })).toHaveLength(1);
  for (const [what, , options] of vi.mocked(useQuery).mock.calls) {
    if (what === "seat_followups") expect(options?.enabled).toBe(false);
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
// DevRel's, whose follow-ups working for the reader come from the one read of
// theirs; one grid by seat, each follow-up once, though a seat's own answer
// and the reader's both carry it.
//
// Mutation: ask every agent seat, or only the reader's own, leave out the
// reader's read, or draw a follow-up both answers carry twice, and this reads
// otherwise.
test("the company's follow-ups ask only the seats the reader holds or leads, and draw each once", async () => {
  answers.set("swe", { handle: "swe", followups: [followUp()] });
  mine = {
    followups: [
      followUp(),
      followUp({
        handle: "pm",
        id: "a9e1d3c5-7b2f-4e6a-8c0d-1f3e5a7b9c2d",
        task: "Ask the PM's question again.",
        working_for: { kind: "seat", seat: "cto" },
      }),
    ],
  };
  mount(<CompanyFollowUps index={INDEX} who={WHO} now={NOW} />);
  const calls = vi.mocked(useQuery).mock.calls;
  const asked = new Set(
    calls
      .filter(([what]) => what === "seat_followups")
      .map(([, params]) => (params as { handle: string }).handle),
  );
  expect([...asked].sort()).toEqual(["cto", "fe", "swe"]);
  expect(calls.some(([what, , options]) => what === "followups_for_me" && options?.enabled)).toBe(
    true,
  );
  await screen.findByText("“Check the deploy went out.”");
  await screen.findByText("“Ask the PM's question again.”");
  expect(screen.getAllByText("“Check the deploy went out.”")).toHaveLength(1);
  expect(screen.getAllByRole("button", { name: /^Cancel the follow-up/ })).toHaveLength(2);
});

// AN ADMIN READS EVERY SEAT'S TRAIL, so the reader's own read would add
// nothing and is not asked.
//
// Mutation: ask the reader's own read whatever the trail admits, and this
// reads otherwise.
test("the company's follow-ups ask no read of the reader's own where every trail is theirs", () => {
  vi.mocked(useViewer).mockReturnValue({ ...VIEWER, admin: true });
  mount(<CompanyFollowUps index={INDEX} who={WHO} now={NOW} />);
  const calls = vi.mocked(useQuery).mock.calls;
  for (const [what, , options] of calls) {
    if (what === "followups_for_me") expect(options?.enabled).toBe(false);
  }
});
