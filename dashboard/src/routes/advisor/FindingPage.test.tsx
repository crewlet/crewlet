/**
 * A finding's page over its routes, stubbed at `fetch` and the socket: whose
 * words are the model's, where a snoozed or dismissed finding stands and what
 * its presses say, and the fix's presses beside its words.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { AssistantControlContext, type AssistantControl } from "~/app/assistant/control.ts";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import { FindingPage } from "./FindingPage.tsx";
import type {
  AdvisorAct,
  AdvisorAction,
  AdvisorFindingDetail,
  AdvisorHistoryEntry,
  AdvisorLook,
  AdvisorStep,
  AdvisorSteps,
} from "~/protocol/advisorFindings.ts";
import type { ChangesAnswer } from "~/contract/changes.ts";
import type { EngineErrorsAnswer } from "~/contract/engineErrors.ts";
import type { McpServersStatusAnswer } from "~/contract/mcp.ts";
import type { FleetAnswer, RetentionReport } from "~/protocol/index.ts";
import type { IssueReportRow, IssueReportsAnswer } from "~/protocol/issueReports.ts";
import type { ModelEntriesAnswer } from "~/protocol/models.ts";

// AN AGE THE PAGE SAYS IS GIVEN WITH A HALF: it counts whole minutes on a clock that may be
// a second behind this file's (`lib/clock.ts`), so exactly 20 minutes back can read 19.
const NOW = Date.now();
const ago = (minutes: number) => new Date(NOW - minutes * 60_000).toISOString();
const ID = "00000000-0000-4000-8000-000000000042";

/** One line of a finding's history, `minutes` back, the engine's unless it says whose. */
const line = (
  event: string,
  minutes: number,
  over: Partial<AdvisorHistoryEntry> = {},
): AdvisorHistoryEntry => ({
  at: ago(minutes),
  event,
  by: { kind: "engine", handle: "" },
  moved: [],
  act: null,
  ...over,
});

function detail(patch: Partial<AdvisorFindingDetail> = {}): AdvisorFindingDetail {
  return {
    id: ID,
    key: "sandbox.direct_box:seat:agent-swe",
    class: "sandbox.direct_box",
    source: "rule",
    actor: "owner",
    area: "sandbox",
    severity: "note",
    subject: {
      kind: "seat",
      id: "agent-swe",
      name: "Agent SWE",
      seat: "agent-swe",
      unit: "",
      schedule: "",
    },
    alarm: null,
    title: "Agent runs share the engine's server.",
    why: "Runs share the server, so a runaway run slows every seat.",
    item: "",
    names: [],
    path: "",
    entries: null,
    explanation: null,
    look: null,
    looking: false,
    state: "open",
    close_reason: null,
    ineffective: null,
    snoozed_until: null,
    opened_at: ago(60 * 24),
    last_confirmed_at: ago(4),
    closed_at: null,
    effect_due_at: null,
    alone: false,
    confirmed: "fresh",
    revision: 1,
    seen_before: 0,
    impact: null,
    evidence: { window: { from: ago(60 * 24 * 7), to: ago(0) }, facts: [], records: [] },
    fix: { kind: "none", sentence: "Nothing to send: open the records to look.", options: [] },
    headline: patch.title ?? "Agent runs share the engine's server.",
    stats: [],
    chart: null,
    seats: [],
    actions: { primary: null, secondary: [] },
    premise_checked_at: null,
    history: [line("opened", 60 * 24)],
    episodes: [],
    ...patch,
  };
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

/** What the page asked over the socket, by question, since the last test, and with what. */
const asked: string[] = [];
const askedWith: Record<string, unknown> = {};

/** Each question a press put in Ask Crewlet's box, since the last test. */
const questions: string[] = [];

/** What the engine answers over the socket now: a test changes it as a later check would, or has it refuse. */
let engine: {
  finding: AdvisorFindingDetail;
  steps: AdvisorSteps;
  reports?: IssueReportsAnswer;
  errors?: EngineErrorsAnswer;
  fleet?: FleetAnswer;
  servers?: McpServersStatusAnswer;
  models?: ModelEntriesAnswer;
  retention?: RetentionReport;
  changes?: ChangesAnswer;
  refuses?: string;
};

/** The engine: the finding and its steps over the socket, each decision answered with `answered`, every request recorded. */
function mount(
  shown: AdvisorFindingDetail,
  answered: AdvisorFindingDetail = shown,
  steps: AdvisorSteps = { steps: [], turns: 0, coverage: { nodes: [], complete: true } },
) {
  engine = { finding: shown, steps };
  const sent: { path: string; body: unknown }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string, init: RequestInit = {}) => {
      const url = new URL(input);
      sent.push({ path: url.pathname, body: init.body ? JSON.parse(String(init.body)) : null });
      return url.pathname.endsWith("/decision")
        ? json(answered)
        : json({ error: "not_found" }, 404);
    }),
  );
  const store = new Store();
  const socket = new LiveSocket(store);
  type Query = (name: string, params?: unknown) => Promise<unknown>;
  (socket as unknown as { query: Query }).query = (name, params) => {
    asked.push(name);
    askedWith[name] = params;
    if (engine.refuses) return Promise.reject(new QueryError(engine.refuses));
    return Promise.resolve(
      name === "advisor_finding"
        ? engine.finding
        : name === "advisor_finding_steps"
          ? engine.steps
          : name === "issue_reports"
            ? engine.reports
            : name === "engine_errors"
              ? engine.errors
              : name === "fleet"
                ? engine.fleet
                : name === "mcp_servers_status"
                  ? engine.servers
                  : name === "llm_entries"
                    ? engine.models
                    : name === "retention"
                      ? engine.retention
                      : name === "changes"
                        ? engine.changes
                        : {},
    );
  };
  const control: AssistantControl = {
    open: false,
    unavailable: null,
    toggle: () => {},
    ask: () => {},
    askAbout: (question) => {
      questions.push(question);
    },
  };
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <AssistantControlContext.Provider value={control}>
          <ToastProvider>
            <LayerHost>
              <FindingPage id={ID} />
            </LayerHost>
          </ToastProvider>
        </AssistantControlContext.Provider>
      </Router>
    </ClientContext.Provider>,
  );
  return sent;
}

afterEach(() => {
  cleanup();
  sessionStorage.clear();
  asked.length = 0;
  questions.length = 0;
  vi.unstubAllGlobals();
});

// THE MODEL'S WORDS ARE SAID TO BE ITS OWN: drawn as a second paragraph under
// the engine's why, they read as the engine's.
test("the model's explanation is headed as the model's, and a model finding is marked", async () => {
  mount(
    detail({
      source: "model",
      explanation: "One failed disk would take every log with it.",
    }),
  );
  const said = await screen.findByRole("region", { name: "The Advisor's model explains" });
  expect(within(said).getByText("One failed disk would take every log with it.")).toBeDefined();
  expect(screen.getByText("Found by the Advisor's model")).toBeDefined();
  expect(
    within(screen.getByRole("region", { name: "Why" })).queryByText(/One failed disk/),
  ).toBeNull();
});

/** What the Advisor's model found when it looked into a finding 20.5 minutes ago. */
const look = (over: Partial<AdvisorLook> = {}): AdvisorLook => ({
  run: "run-2",
  at: ago(20.5),
  outcome: "setting",
  cause: "The backups' bucket is in another region.",
  advice: "Set backup.bucket.region to eu-west-1.",
  read: ["the engine's errors", "what changed, 20 Dec 10:00 to 21 Dec 10:00 UTC"],
  ...over,
});

const found = () => screen.findByRole("region", { name: "What the Advisor's model found" });

// WHAT A LOOK FOUND STANDS AS THE MODEL'S, under when it looked and what it read, so a
// reader can tell how old it is and what it rests on. A finding nobody looked into has no
// such part.
//
// Mutations, each red: leave the advice out; say no time; leave what it read out; head an
// empty part.
test("what a look found is the model's words, with when and from what", async () => {
  mount(detail({ look: look() }));
  const part = await found();
  expect(within(part).getByText("The backups' bucket is in another region.")).toBeDefined();
  expect(within(part).getByText("backup.bucket.region").tagName).toBe("CODE");
  expect(part.textContent).toContain("Set backup.bucket.region to eu-west-1.");
  expect(part.textContent).toContain(
    "Looked into 20 minutes ago. It read: the engine's errors · what changed, 20 Dec 10:00 to 21 Dec 10:00 UTC.",
  );
  cleanup();
  mount(detail());
  await screen.findByRole("region", { name: "Why" });
  expect(screen.queryByRole("region", { name: "What the Advisor's model found" })).toBeNull();
});

// A LOOK WITH LITTLE OR NOTHING TO SAY SAYS WHAT IT CAME TO, never a heading over a time
// alone: a reader would take that for a page that did not load.
//
// Mutations, each red: say what it came to only where it has words; say of a setting it
// named that its words could not be shown.
test.each([
  ["unclear", "", "It found no cause it could be sure of."],
  ["unclear", "The disk has room.", "It found no cause it could be sure of.The disk has room."],
  [
    "passed",
    "The disk was full.",
    "The disk was full.It was over by then, with nothing left to do.",
  ],
  [
    "bug",
    "A write is tried for ever.",
    "A write is tried for ever.It looks like a bug in Crewlet, which no setting ends.",
  ],
  ["setting", "", "It found that a setting ends this, but not in words that may be shown here."],
  ["by_hand", "", "It found that somebody has to act, but not in words that may be shown here."],
  ["by_hand", "The sign-in ran out.", "The sign-in ran out.Looked into"],
])("a look that came to %s with the words %j says so", async (outcome, cause, says) => {
  mount(detail({ look: look({ outcome, cause, advice: "", read: [] }) }));
  const part = await found();
  expect(part.textContent).toContain(says);
  expect(part.textContent).not.toContain("It read");
});

/** Something the Advisor did by itself in its last look, unless it says otherwise. */
const did = (over: Partial<AdvisorAct> = {}): AdvisorAct => ({
  run: "run-2",
  did: "Tested MCP server linear",
  method: "POST",
  path: "/mcp-servers/linear/check",
  result: "taken",
  refusal: null,
  ...over,
});

/** The finding's timeline, each line's words over its caption. */
const timeline = async () =>
  within(await screen.findByRole("region", { name: "What happened to it" }))
    .getAllByRole("listitem")
    .map((l) => [...l.querySelectorAll("p")].map((p) => p.textContent));

// WHAT THE ADVISOR DID BY ITSELF IS SAID TWICE OVER: beside what its look found, for what
// that look did and no earlier one, with the way to the switch; and on the timeline, each
// thing dated with what became of it, a person's change beside it still theirs. One nothing
// answered never reads as done.
//
// Mutations, each red: count an earlier look's acts as this one's; leave the result out where
// it was not done; say "A change was applied" of the Advisor's own ending.
test("what the Advisor did by itself is said, with what became of each", async () => {
  mount(
    detail({
      state: "applied",
      alone: true,
      effect_due_at: new Date(NOW + 3_600_000).toISOString(),
      look: look({ outcome: "fixed", cause: "Its sign-in had lapsed.", advice: "", read: [] }),
      history: [
        line("opened", 90),
        line("acted", 80, { act: did({ run: "run-1", result: "refused", refusal: "conflict" }) }),
        line("looked", 79),
        line("acted", 22, { act: did() }),
        line("acted", 21, {
          act: did({ did: "Tried again what is down of MCP server linear", result: "unanswered" }),
        }),
        line("applied", 20),
      ],
    }),
  );
  const part = await found();
  expect(part.textContent).toContain(
    "Its sign-in had lapsed.It ended this by itself: tested MCP server linear · tried again what is " +
      "down of MCP server linear (no answer, so it may not have been done). What it may do",
  );
  expect(part.textContent).not.toContain("conflict");
  expect(within(part).getByRole("link", { name: "What it may do" }).getAttribute("href")).toBe(
    "#/settings/advisor",
  );
  const lines = await timeline();
  expect(lines.map(([words]) => words)).toEqual([
    "Found",
    "Tested MCP server linear",
    "Looked into by the Advisor's model",
    "Tested MCP server linear",
    "Tried again what is down of MCP server linear",
    "Ended by the Advisor itself",
  ]);
  expect(lines.map(([, caption]) => caption!.split(" · ").slice(1).join(" · "))).toEqual([
    "",
    "by the Advisor itself · refused (conflict)",
    "",
    "by the Advisor itself · done",
    "by the Advisor itself · no answer, so it may not have been done",
    "",
  ]);
  // WHERE IT STANDS: nothing was applied to it, and it is being checked.
  expect(screen.getByText("Checking")).toBeDefined();
  expect(
    screen.getByText(/ended by the Advisor itself, checking until .* that it is gone/),
  ).toBeDefined();
});

// A LOOK THAT DID SOMETHING AND ENDED NOTHING says what it did, never that it ended it, and
// one that did nothing says nothing of it.
test("what a look did is said whatever it came to", async () => {
  mount(detail({ look: look(), history: [line("acted", 21, { act: did() })] }));
  expect((await found()).textContent).toContain("It did this by itself: tested MCP server linear.");
  cleanup();
  mount(detail({ look: look() }));
  expect((await found()).textContent).not.toContain("by itself");
});

// WHOSE DOING ENDED IT IS SAID EVERYWHERE IT STANDS: a person's change that did not help is
// a change, and the Advisor's own ending that did not last came back.
//
// Mutations, each red: word every ending after the newest; close every one as a person's.
test("an ending that did not last says whose it was", async () => {
  const person = { kind: "person", handle: "jane" };
  mount(
    detail({
      // UNDER AN HOUR: a longer one reads "yesterday" to whoever runs this after midnight.
      ineffective: { fix_digest: "x", applied_at: ago(31.5), alone: true },
      history: [
        line("applied", 50, { by: person }),
        line("ineffective", 40),
        line("applied", 31),
        line("ineffective", 1),
      ],
      episodes: [
        {
          id: "e-1",
          opened_at: ago(9000),
          closed_at: ago(8000),
          close_reason: "fixed_by_this",
          alone: true,
        },
        {
          id: "e-2",
          opened_at: ago(7000),
          closed_at: ago(6000),
          close_reason: "fixed_by_this",
          alone: false,
        },
      ],
    }),
  );
  expect((await timeline()).map(([words]) => words)).toEqual([
    "A change was applied by jane",
    "The change did not clear it",
    "Ended by the Advisor itself",
    "It came back",
  ]);
  expect(screen.getByText(/came back after the Advisor ended it 31 minutes ago/)).toBeDefined();
  expect(
    within(screen.getByRole("region", { name: "Seen before" }))
      .getAllByRole("listitem")
      .map((e) => e.lastElementChild!.textContent),
  ).toEqual(["Fixed by the Advisor itself", "Fixed by the change applied here"]);
});

// Mutation: say it only where nothing has looked into it yet.
test("a finding that is being looked into says so", async () => {
  mount(detail({ looking: true }));
  expect((await found()).textContent).toContain("It is looking into this now");
  cleanup();
  mount(detail({ looking: true, look: look() }));
  const again = await found();
  expect(again.textContent).toContain("It is looking into this again now.");
  expect(again.textContent).toContain("The backups' bucket is in another region.");
});

// A FIX WITH NO PRESS OF ITS OWN keeps its menu on its sentence's line.
test("a fix with nothing to send keeps its menu beside its words", async () => {
  mount(detail());
  const menu = await screen.findByRole("button", { name: /More for/ });
  expect(menu.closest(".advisor-fix-line")?.textContent).toContain(
    "Nothing to send: open the records to look.",
  );
});

// A SNOOZE IS SEEN ON THE PAGE, and can be ended there.
test("a snoozed finding says until when, and End the snooze reopens it", async () => {
  const until = new Date(NOW + 6 * 86_400_000).toISOString();
  const sent = mount(detail({ snoozed_until: until }));
  expect(await screen.findByText(/^Snoozed until /)).toBeDefined();
  expect(screen.queryByText("Open")).toBeNull();
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "End the snooze" }));
  });
  await waitFor(() =>
    expect(sent.find((r) => r.path.endsWith("/decision"))?.body).toEqual({ decision: "reopen" }),
  );
});

// A REOPENED DISMISSAL IS SAID AS IT IS: the engine answers the dismissed
// episode as it was, and the condition comes back as a new finding if it
// still holds, so the page never says "Reopened" over a finding still
// reading Dismissed.
test("reopening a dismissed finding says its dismissal was lifted, not that it reopened", async () => {
  const dismissed = detail({
    state: "dismissed",
    close_reason: "dismissed_wrong",
    closed_at: ago(30),
  });
  mount(dismissed, dismissed);
  await screen.findByText(/Dismissed as wrong/);
  const reopen = await screen.findByRole("button", { name: "Reopen" });
  await act(async () => {
    fireEvent.click(reopen);
  });
  expect(await screen.findByText("Dismissal lifted")).toBeDefined();
  expect(screen.queryByText("Reopened")).toBeNull();
});

test("a dismissal already lifted is not offered again", async () => {
  mount(
    detail({
      state: "dismissed",
      close_reason: "dismissed_known",
      closed_at: ago(30),
      history: [
        line("opened", 90),
        line("closed", 30, { by: { kind: "person", handle: "jane" } }),
        line("released", 10, { by: { kind: "person", handle: "jane" } }),
      ],
    }),
  );
  expect(await screen.findByText(/Its dismissal was lifted/)).toBeDefined();
  expect(screen.queryByRole("button", { name: "Reopen" })).toBeNull();
  expect(screen.getByText(/^Dismissal lifted/)).toBeDefined();
});

/** A finding of a repeated step, resting on `turns`. */
const repeated = (...turns: string[]) =>
  detail({
    class: "step.repeated",
    title: "The same step keeps going wrong in agents' turns.",
    evidence: {
      window: { from: ago(60 * 24 * 7), to: ago(0) },
      facts: [],
      records: turns.map((id) => ({ kind: "turn", id, name: null })),
    },
  });

/** `turn`'s step: a command its box lacks, as the turn's reviewer marked it. */
const step = (turn: string, name: string): AdvisorStep => ({
  at: ago(20.5),
  turn_id: turn,
  seat: "agent-swe",
  name,
  step: {
    tool: "Bash",
    call: `gh pr create ${turn}`,
    made: 1,
    failed: 1,
    worked: false,
    at: 4,
    of: 9,
    first: "exit code 127: gh: command not found",
  },
  cause: "setup",
  why: `gh is not in the box of ${name}`,
  problem: "0123456789abcdef",
});

// A REPEATED STEP IS SHOWN AS EACH TURN MET IT, under whose opinion the cause is:
// a reader who took it for the engine's would change a setting on a model's
// reading. A turn that has left the event log is counted, never a gap to wonder at.
//
// Mutations: drop the steps; drop whose opinion it is; count no turn as gone;
// link the steps to nothing.
test("a repeated step's finding shows the step of each turn, as its reviewer's opinion", async () => {
  mount(repeated("turn-a", "turn-b", "turn-old"), undefined, {
    steps: [step("turn-b", "Agent QA"), step("turn-a", "Agent SWE")],
    turns: 3,
    coverage: { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true },
  });
  const steps = await screen.findByRole("region", { name: "The steps" });
  expect(await within(steps).findByText("gh is not in the box of Agent QA")).toBeDefined();
  expect(within(steps).getByText(/the opinion of the turn's reviewer/)).toBeDefined();
  expect(within(steps).getAllByText("Setup problem")).toHaveLength(2);
  expect(within(steps).getByText("Bash: gh pr create turn-a")).toBeDefined();
  expect(
    within(steps)
      .getAllByRole("link")
      .map((l) => [l.textContent, l.getAttribute("href")]),
  ).toEqual([
    ["Agent QA, 20m ago", "#/live/turns/turn-b"],
    ["Agent SWE, 20m ago", "#/live/turns/turn-a"],
  ]);
  expect(within(steps).getByText("1 turn it names has left the event log.")).toBeDefined();
});

// A NODE THAT DID NOT ANSWER IS NAMED, and the turns it may hold are not said to
// have left. Mutation: count them gone whatever the coverage says.
test("a repeated step's finding names a node its steps could not be read from", async () => {
  mount(repeated("turn-a", "turn-b"), undefined, {
    steps: [step("turn-a", "Agent SWE")],
    turns: 2,
    coverage: {
      nodes: [
        { id: "node-a", answered: true, error: "" },
        { id: "node-b", answered: false, error: "nothing arrived in time" },
      ],
      complete: false,
    },
  });
  const steps = await screen.findByRole("region", { name: "The steps" });
  expect(await within(steps).findByText("node-b")).toBeDefined();
  expect(within(steps).queryByText(/left the event log/)).toBeNull();
});

// WHICH TURNS LEFT IS COUNTED BY THE ANSWER'S OWN: one the Advisor named since
// was never looked for. Mutation: count by the finding on the page.
test("a turn a newer check named is not said to have left", async () => {
  mount(repeated("turn-new", "turn-a"), undefined, {
    steps: [step("turn-a", "Agent SWE")],
    turns: 1,
    coverage: { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true },
  });
  const steps = await screen.findByRole("region", { name: "The steps" });
  expect(await within(steps).findByText("Bash: gh pr create turn-a")).toBeDefined();
  expect(within(steps).queryByText(/left the event log/)).toBeNull();
});

const WHOLE = { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true };

/** A repeated step of `turns` that the reviews of 3 of its 4 turns call a bug in Crewlet. */
const blamed = (...turns: string[]): AdvisorFindingDetail => {
  const f = repeated(...turns);
  const fact = (key: string, value: number) => ({ key, label: key, value, unit: "turns" as const });
  return {
    ...f,
    evidence: {
      ...f.evidence,
      facts: [fact("turns", 4), fact("seats", 2), fact("setup_turns", 1), fact("bug_turns", 3)],
    },
    fix: { kind: "draft_issue", sentence: "Read the draft issue on its page.", options: [] },
    actions: {
      primary: {
        kind: "fix",
        label: "Draft the issue",
        option: null,
        items: null,
        to: null,
        page: null,
        target: null,
        setting: null,
        url: null,
        question: null,
      },
      secondary: [],
    },
  };
};

/** `turn`'s step as its reviewer put it down to `cause`: a tool of the engine's that printed `last`. */
const failing = (turn: string, name: string, cause: string, last: string): AdvisorStep => ({
  ...step(turn, name),
  step: {
    tool: "mcp__crewlet__work_update",
    made: 1,
    failed: 1,
    worked: false,
    at: 4,
    of: 9,
    last,
  },
  cause,
  why: `because of ${last}`,
});

const draft = () => screen.findByRole("region", { name: "The draft issue" });
const description = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Description" });

// A LIKELY BUG IN CREWLET IS DRAFTED AS AN ISSUE, from the newest step a review
// blamed Crewlet for and with the finding's counts. An issue is public, so it
// holds nothing the page knows of whose the step was: an agent's name, its
// handle, a turn, the finding, the dashboard's address.
//
// Mutations, each red: draft it from the newest step whatever it was put down to;
// say none of the counts; offer the press that only opens this page.
test("a step most reviews call a bug in Crewlet is drafted as an issue that names nobody", async () => {
  mount(blamed("turn-c", "turn-b", "turn-a"), undefined, {
    steps: [
      failing("turn-c", "Agent QA", "setup", "disk full"),
      failing("turn-b", "Agent SWE", "crewlet", "no such column"),
      failing("turn-a", "Agent SWE", "crewlet", "no such table"),
    ],
    turns: 3,
    coverage: WHOLE,
  });
  await draft();
  const title = screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value;
  expect(title).toBe("mcp__crewlet__work_update: no such column");
  expect(description().value).toContain("because of no such column");
  expect(description().value).toContain(
    "in 4 turns of 2 agents. The reviewers of 3 of those turns marked it",
  );
  for (const theirs of ["Agent ", "agent-swe", "turn-", ID, location.host]) {
    expect(title + description().value).not.toContain(theirs);
  }
  expect(screen.queryByRole("link", { name: "Draft the issue" })).toBeNull();
});

/** A press of the engine's, every key sent. */
const press = (over: Partial<AdvisorAction>): AdvisorAction => ({
  kind: "ask",
  label: "",
  option: null,
  items: null,
  to: null,
  page: null,
  target: null,
  setting: null,
  url: null,
  question: null,
  ...over,
});

/** An error on two servers that a look put down to a bug in Crewlet, as the engine answers it. */
const bugLooked = (over: Partial<AdvisorFindingDetail> = {}) =>
  detail({
    class: "engine.error",
    title: "Crewlet keeps hitting the same error.",
    item: "store_write_failed",
    look: look({ outcome: "bug", cause: "A write that fails is tried for ever.", advice: "" }),
    evidence: {
      window: { from: ago(60), to: ago(0) },
      facts: [{ key: "error_nodes", label: "Servers", value: 2, unit: "count" }],
      records: [],
    },
    fix: {
      kind: "ask_crewlet",
      sentence: "Let Ask Crewlet find out.",
      options: [],
      prompt: "Why?",
    },
    actions: {
      primary: press({ kind: "fix", label: "Draft the issue" }),
      secondary: [
        press({ label: "Ask Crewlet to draft it", question: "Why? Start from its look." }),
      ],
    },
    ...over,
  });

// A BUG IN CREWLET THAT A LOOK FOUND IS DRAFTED FROM THE MODEL'S WORDS and the finding's
// numbers. Of what the finding names, the error's own name alone goes in, which is the
// engine's: a seat's, a server's or the finding's id is the company's. The question stays
// the page's press, as the engine words it, which tells Ask Crewlet of the look.
//
// Mutations, each red: draft an issue for whatever a look came to; put the subject in it;
// ask the fix's own question.
test("a bug a look found is drafted as an issue that names nobody, beside the question", async () => {
  mount(bugLooked());
  const part = await draft();
  const title = screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value;
  expect(title).toBe("store_write_failed: A write that fails is tried for ever.");
  expect(description().value).toContain("Servers: 2\nCause: A write that fails is tried for ever.");
  for (const theirs of ["Agent ", "agent-swe", ID, location.host]) {
    expect(title + description().value).not.toContain(theirs);
  }
  const reported = within(part).getByRole("link", { name: /whether somebody has reported it/ });
  expect(new URL(reported.getAttribute("href") ?? "").searchParams.get("q")).toBe(
    "is:issue store_write_failed",
  );
  expect(screen.queryByRole("link", { name: "Draft the issue" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Ask Crewlet to draft it" }));
  expect(questions).toEqual(["Why? Start from its look."]);
  cleanup();
  mount(bugLooked({ look: look(), actions: { primary: null, secondary: [] } }));
  await found();
  expect(screen.queryByRole("region", { name: "The draft issue" })).toBeNull();
});

// A REPEATED STEP A LOOK CALLED A BUG IS DRAFTED FROM THE LOOK: its reviewers blamed
// something else, and a draft from their steps would say that they called it one.
//
// Mutation: draft every step's finding from its steps.
test("a repeated step a look called a bug is drafted from the look, not from its reviews", async () => {
  mount({ ...bugLooked(), class: "step.repeated", item: "4 turns of 2 agents" }, undefined, {
    steps: [step("turn-a", "Agent SWE")],
    turns: 1,
    coverage: WHOLE,
  });
  await screen.findByText("gh is not in the box of Agent SWE");
  expect(description().value).toContain("Cause: A write that fails is tried for ever.");
  expect(description().value).not.toContain("reviewer");
  expect(description().value).not.toContain("4 turns of 2 agents");
});

// THE FIELD SOMEBODY WRITES IN OUTLIVES THE NEXT CHECK, which every hour may name
// other turns, find most reviews blaming something else, and leave no step to read.
//
// Mutations, each red: draw the draft anew for each set of turns; take it away
// once the finding's fix is another, or once no step is left.
test("a draft somebody changed outlives a check that blames something else", async () => {
  const snoozed = new Date(NOW + 6 * 86_400_000).toISOString();
  mount({ ...blamed("turn-b", "turn-a"), snoozed_until: snoozed }, undefined, {
    steps: [failing("turn-b", "Agent SWE", "crewlet", "no such column")],
    turns: 2,
    coverage: WHOLE,
  });
  await draft();
  const written = description();
  fireEvent.change(written, { target: { value: "Mine." } });
  engine = {
    finding: repeated("turn-d", "turn-c"),
    steps: { steps: [], turns: 2, coverage: WHOLE },
  };
  await act(async () => {
    fireEvent.click(screen.getByRole("button", { name: "End the snooze" }));
  });
  expect(await screen.findByText(/2 turns it names have left the event log/)).toBeDefined();
  expect(asked.filter((name) => name === "advisor_finding_steps")).toHaveLength(2);
  expect(description()).toBe(written);
  expect(written.value).toBe("Mine.");
});

// ONE READ AGAIN THAT FAILS TAKES NOTHING OFF THE PAGE: the field somebody is
// writing in stays, and the refusal is said above it.
//
// Mutation: draw the refusal in the finding's place.
test("a draft somebody is writing outlives a check that did not load", async () => {
  const snoozed = new Date(NOW + 6 * 86_400_000).toISOString();
  mount({ ...blamed("turn-a"), snoozed_until: snoozed }, undefined, {
    steps: [failing("turn-a", "Agent SWE", "crewlet", "no such column")],
    turns: 1,
    coverage: WHOLE,
  });
  await draft();
  const written = description();
  fireEvent.change(written, { target: { value: "Mine." } });
  engine.refuses = "timeout";
  fireEvent.click(screen.getByRole("button", { name: "End the snooze" }));
  expect(await screen.findByRole("button", { name: "Try again" })).toBeDefined();
  expect(description()).toBe(written);
  expect(written.value).toBe("Mine.");
});

// WHAT SOMEBODY WROTE IS OFFERED AGAIN ON THE PAGE IT WAS WRITTEN ON, whatever the
// checks have come to since: a page left and opened again would otherwise hold a
// draft no press reaches. Another finding's page holds none of it.
//
// Mutations, each red: offer it only while the fix is a draft; offer it on every
// step's finding.
test("a draft somebody wrote is on the page when they come back", async () => {
  const steps = {
    steps: [failing("turn-a", "Agent SWE", "crewlet", "no such column")],
    turns: 1,
    coverage: WHOLE,
  };
  mount(blamed("turn-a"), undefined, steps);
  await draft();
  fireEvent.change(description(), { target: { value: "Mine." } });
  cleanup();
  mount(repeated("turn-a"), undefined, steps);
  await draft();
  expect(description().value).toBe("Mine.");
  cleanup();
  mount({ ...repeated("turn-a"), id: "00000000-0000-4000-8000-000000000043" }, undefined, steps);
  await screen.findByText(/because of no such column/);
  expect(screen.queryByRole("region", { name: "The draft issue" })).toBeNull();
});

// A FIX THAT SAYS TO READ A DRAFT NEVER LEAVES A READER LOOKING FOR IT: with no
// step left to draft from the page says why, once every node that could hold one
// has answered.
//
// Mutations, each red: say nothing; say it while a node has not answered.
test("a finding whose steps have left the event log says why it has no draft", async () => {
  mount(blamed("turn-a"), undefined, { steps: [], turns: 1, coverage: WHOLE });
  expect(
    within(await draft()).getByText(/have left the event log, so there is nothing to draft/),
  ).toBeDefined();
  expect(screen.queryByRole("textbox")).toBeNull();
  cleanup();
  mount(blamed("turn-a"), undefined, {
    steps: [],
    turns: 1,
    coverage: {
      nodes: [{ id: "node-b", answered: false, error: "nothing arrived in time" }],
      complete: false,
    },
  });
  expect(await screen.findByText("node-b")).toBeDefined();
  expect(screen.queryByRole("region", { name: "The draft issue" })).toBeNull();
});

const PANICKED = "ab".repeat(32);

/** The page of a bug the engine found in itself, whose record is `row` beside another bug's. */
function mountDefect(
  row: Partial<IssueReportRow> | null,
  inert: IssueReportsAnswer["inert"] = "",
): void {
  const record = (fingerprint: string, site: string): IssueReportRow => ({
    class: "engine.panicked",
    title: "The engine panicked",
    fingerprint,
    first_at: ago(60),
    last_at: ago(60),
    status: "unsent",
    issue: "",
    payload: { class: "engine.panicked", fingerprint, site },
  });
  const held = row?.status === "held";
  mount(
    detail({
      class: "engine.defect",
      title: "Crewlet hit a bug in its own code.",
      fix: {
        kind: held ? "external_step" : "draft_issue",
        sentence: "Tell the Crewlet team.",
        options: [],
        target: PANICKED,
      },
    }),
  );
  engine.reports = {
    enabled: false,
    inert,
    relay: "https://reports.crewlet.com/v1/reports",
    previews: [],
    reports: [
      record("cd".repeat(32), "internal/other.place"),
      ...(row ? [{ ...record(PANICKED, "internal/tools.call"), ...row }] : []),
    ],
  };
}

// A BUG THE ENGINE FOUND IN ITSELF IS DRAFTED FROM ITS OWN RECORD, the one the finding
// names, with a look for whoever reported it already first.
//
// Mutations, each red: draft the first record there is; leave out where to look.
test("a bug the engine found is drafted from the record the finding names", async () => {
  mountDefect({});
  const found = await screen.findByRole("textbox", { name: "Title" });
  expect((found as HTMLInputElement).value).toBe("The engine panicked: internal/tools.call");
  expect(description().value).toContain(PANICKED);
  expect(description().value).not.toContain("internal/other.place");
  expect(
    screen.getByRole("link", { name: /See whether somebody has reported it/ }).getAttribute("href"),
  ).toContain(PANICKED);
  expect(screen.queryByText(/change of your own/)).toBeNull();
  expect(asked).not.toContain("advisor_finding_steps");
});

// A DEVELOPMENT BUILD'S BUG IS OFTEN ITS DEVELOPER'S, which an issue on the project's
// tracker would be about code nobody else has.
//
// Mutation: say nothing of the build.
test("a build that isn't an official one says to look at one's own changes first", async () => {
  mountDefect({}, "modified");
  expect(await screen.findByText(/isn't in a change of your own/)).toBeDefined();
});

// A CRASH SOMEBODY OUTSIDE COULD CAUSE IS NEVER DRAFTED AS AN ISSUE: a public one
// would show how to stop every engine.
//
// Mutation: draft it like any other.
test("a crash kept private offers the private report and no issue", async () => {
  mountDefect({ status: "held" });
  expect(await screen.findByText("This crash wasn't sent")).toBeDefined();
  expect(screen.getByRole("button", { name: /copy the report/i })).toBeDefined();
  expect(
    screen.getByRole("link", { name: /report privately on github/i }).getAttribute("href"),
  ).toBe("https://github.com/crewlet/crewlet/security/advisories/new");
  expect(screen.queryByRole("textbox")).toBeNull();
  expect(screen.queryByRole("link", { name: /Open on GitHub/ })).toBeNull();
});

// WHAT THE ENGINE HAS REPORTED ITSELF IS NOT REPORTED AGAIN, and a record that is gone
// is said to be.
//
// Mutations, each red: draft it all the same; draw an empty section for no record.
test("a bug the engine reported itself says where, and one with no record says so", async () => {
  mountDefect({ status: "duplicate", issue: "https://github.com/crewlet/crewlet/issues/42" });
  expect((await screen.findByRole("link", { name: /issue #42/ })).getAttribute("href")).toBe(
    "https://github.com/crewlet/crewlet/issues/42",
  );
  expect(screen.queryByRole("textbox")).toBeNull();
  cleanup();
  mountDefect(null);
  expect(await screen.findByText(/no longer has its record of this bug/)).toBeDefined();
  expect(screen.queryByRole("textbox")).toBeNull();
});

// WHAT SOMEBODY WROTE STAYS though the engine has sent a report of its own since.
//
// Mutation: draw no draft of a bug the engine reported.
test("a draft somebody wrote stays once the engine has reported the bug itself", async () => {
  mountDefect({});
  await screen.findByRole("textbox", { name: "Title" });
  fireEvent.change(description(), { target: { value: "Mine." } });
  cleanup();
  mountDefect({ status: "filed", issue: "https://github.com/crewlet/crewlet/issues/42" });
  expect(await screen.findByRole("link", { name: /issue #42/ })).toBeDefined();
  expect(description().value).toBe("Mine.");
});

/** The page of an error the engine keeps logging, `errors` being what the nodes logged. */
function mountError(errors: EngineErrorsAnswer): void {
  mount(detail({ class: "engine.error", item: "code_repos_not_applied" }));
  engine.errors = errors;
}

const logged = (name: string, ...nodes: [node: string, lines: number, said: string][]) => ({
  name,
  component: "gitlet",
  lines: nodes.reduce((sum, [, lines]) => sum + lines, 0),
  recurring: true,
  nodes: nodes.map(([node, lines, said]) => ({
    node,
    lines,
    since: ago(120),
    last: ago(3.5),
    said,
  })),
  explained_by: [] as EngineErrorsAnswer["errors"][number]["explained_by"],
});

// AN ERROR THAT KEEPS COMING BACK SHOWS WHAT EACH SERVER SAID, under its own name: the
// name alone tells nobody what to do, and two servers can log it for two causes.
//
// Mutations, each red: show the first error there is; show one server's words for all.
test("an error that keeps coming back shows each server's own words", async () => {
  mountError({
    errors: [
      logged("schedule_claim_failed", ["node-a", 90, "no responders"]),
      logged("code_repos_not_applied", ["node-b", 7, "no space left"], ["node-a", 1, ""]),
    ],
    silent: [],
  });
  const said = await screen.findByRole("region", { name: "What the servers said" });
  const rows = await within(said).findAllByRole("listitem");
  expect(rows.map((r) => r.textContent)).toEqual([
    "node-b7 times in the last hour, most recently 3 minutes agono space left",
    "node-a1 time in the last hour, most recently 3 minutes ago",
  ]);
  expect(within(said).queryByText(/not heard from/)).toBeNull();
  expect(within(said).queryByText(/Put down to/)).toBeNull();
});

// ONE AN ALARM EXPLAINS BY NOW SAYS WHICH, in the alarm's words: what ends it is what ends
// the alarm. Mutation: leave it out.
test("an error an alarm explains says which alarm", async () => {
  const low = { kind: "volume_low", title: "A server's disk is nearly full" };
  mountError({
    errors: [
      { ...logged("code_repos_not_applied", ["node-b", 7, "no space left"]), explained_by: [low] },
    ],
    silent: [],
  });
  expect(
    await screen.findByText("Put down to an alarm: A server's disk is nearly full."),
  ).toBeDefined();
});

/** The page of the finding of the alarm `volume_low`, over nodes that each say which alarms they have. */
function mountAlarm(
  nodes: Record<string, string[] | null>,
  errors: EngineErrorsAnswer["errors"] = [],
  over: Partial<AdvisorFindingDetail> = {},
): void {
  mount(
    detail({
      class: "engine.alarm",
      title: "A server's disk is nearly full.",
      subject: { kind: "alarm", id: "volume_low", name: "", seat: "", unit: "", schedule: "" },
      alarm: "volume_low",
      ...over,
    }),
  );
  engine.errors = { errors, silent: [] };
  engine.fleet = {
    this_node: "data-0",
    nodes: Object.entries(nodes).map(([id, kinds]) => ({
      id,
      ...(kinds ? { alarms: kinds.map((kind) => ({ kind, since: ago(40.5) })) } : {}),
    })),
  } as unknown as FleetAnswer;
}

// AN ALARM'S FINDING SHOWS WHERE IT STANDS NOW, each node a way to its own page, and what the
// nodes said of the errors it explains, never another error's. The section that has the
// alarm's measurement is offered only where the node that answers has the alarm: it draws
// that node's alone.
//
// Mutations, each red: list every node; list another alarm's; show every error; offer the
// section whichever node has it.
test("an alarm's finding shows where it stands and what it explains", async () => {
  const low = { kind: "volume_low", title: "A server's disk is nearly full" };
  mountAlarm(
    { "data-0": ["volume_low", "wal_large"], "data-1": ["wal_large"], "data-2": ["volume_low"] },
    [
      { ...logged("backup_failed", ["data-0", 7, "no space left"]), explained_by: [low] },
      logged("schedule_claim_failed", ["data-1", 9, "no responders"]),
    ],
  );
  const where = await screen.findByRole("region", { name: "Where it stands" });
  expect((await within(where).findAllByRole("listitem")).map((r) => r.textContent)).toEqual([
    "data-0raised 40 minutes ago",
    "data-2raised 40 minutes ago",
  ]);
  expect(within(where).getByRole("link", { name: "data-2" }).getAttribute("href")).toContain(
    "/settings/nodes/data-2",
  );
  expect(within(where).getByRole("link", { name: "Backups & retention" })).toBeDefined();
  const errors = await screen.findByRole("region", { name: "Errors put down to it" });
  expect(within(errors).getByRole("list", { name: "backup_failed" }).textContent).toContain(
    "no space left",
  );
  expect(within(errors).queryByText(/schedule_claim_failed|no responders/)).toBeNull();
  cleanup();
  mountAlarm({ "data-0": [], "data-2": ["volume_low"] });
  expect(await screen.findByRole("link", { name: "data-2" })).toBeDefined();
  expect(screen.queryByRole("link", { name: "Backups & retention" })).toBeNull();
  expect(screen.queryByRole("region", { name: "Errors put down to it" })).toBeNull();
});

// ONE THAT CLEARED SAYS SO, and when its finding closes, until it has: an empty list read
// as an answer that failed. A node that has just started is named, since it may have it.
//
// Mutations, each red: draw an empty list; promise a closing of one that is closed; leave
// out who has not said.
test("an alarm that cleared says so, and when its finding closes", async () => {
  mountAlarm({ "data-0": [], "data-1": null });
  expect(await screen.findByText(/No node has this alarm now\. The finding closes/)).toBeDefined();
  expect(screen.getByText(/not heard from yet: data-1/)).toBeDefined();
  cleanup();
  mountAlarm({ "data-0": [] }, [], { state: "resolved", closed_at: ago(5) });
  expect(await screen.findByText("No node has this alarm now.")).toBeDefined();
});

/** The page of the finding of `alarm` about one tool server, model or node, over what the engine says of each. */
function mountEntryAlarm(
  kind: "tool_server" | "model" | "node",
  name: string,
  alarm: string,
): void {
  mount(
    detail({
      class: "engine.alarm",
      title: "Something is down.",
      item: name,
      subject: { kind, id: name, name, seat: "", unit: "", schedule: "" },
      alarm,
    }),
  );
  engine.errors = { errors: [], silent: [] };
  const said = (key: string, detail: string, minutes: number) => ({
    key,
    detail,
    since: ago(minutes),
  });
  engine.servers = {
    reading: "admin",
    alarms: [
      { kind: "mcp_server_partial", entries: [said("linear", "one of two is down", 90.5)] },
      {
        kind: "mcp_server_failing",
        entries: [said("github", "exit status 1", 70.5), said("linear", "no such host", 40.5)],
      },
    ],
  } as unknown as McpServersStatusAnswer;
  engine.models = {
    reading: "admin",
    alarms: [{ kind: "llm_sign_in_refused", entries: [said("claude", "401 revoked", 20.5)] }],
  } as unknown as ModelEntriesAnswer;
  engine.retention = {
    alarms: [
      { kind: "node_failing", entries: [said("data-1", "it has failed 6 times", 10.5)] },
      {
        kind: "node_gone",
        entries: [said("data-2", `nothing has come from data-2 since ${ago(50.5)}`, 50.5)],
      },
    ],
  } as unknown as RetentionReport;
}

// AN ALARM OF ONE TOOL SERVER, MODEL OR NODE SHOWS WHAT THE ENGINE LAST HEARD OF THAT ONE, and
// the way to its page: which nodes have the alarm says nothing of it, since every node judges
// every one alike.
//
// Mutations, each red: show the kind's first server; show another alarm of the server's; ask
// for the models of a tool server; list nodes; send a node's reader to the models; show the
// engine's stamp as it stands in the logs, or a link that a vendor's words hold.
test("an alarm of one tool server, model or node shows what was last heard of it", async () => {
  mountEntryAlarm("tool_server", "linear", "mcp_server_failing");
  const where = () => screen.findByRole("region", { name: "Where it stands" });
  const rows = async () =>
    (await within(await where()).findAllByRole("listitem")).map((r) => r.textContent);
  expect(await rows()).toEqual(["linearbegan 40 minutes agono such host"]);
  expect(
    within(await where())
      .getByRole("link", { name: "linear" })
      .getAttribute("href"),
  ).toBe("#/settings/mcp-tools/servers/linear");
  expect(asked).toContain("mcp_servers_status");
  expect(asked).not.toContain("llm_entries");
  expect(asked).not.toContain("fleet");
  cleanup();
  mountEntryAlarm("model", "claude", "llm_sign_in_refused");
  expect(await rows()).toEqual(["claudebegan 20 minutes ago401 revoked"]);
  expect(
    within(await where())
      .getByRole("link", { name: "claude" })
      .getAttribute("href"),
  ).toBe("#/settings/models/claude");
  cleanup();
  mountEntryAlarm("model", "gpt", "llm_sign_in_refused");
  expect(await screen.findByText(/This alarm has cleared\. The finding closes/)).toBeDefined();
  cleanup();
  mountEntryAlarm("node", "data-2", "node_gone");
  const [node] = await rows();
  expect(node).toMatch(/^data-2began 50 minutes agonothing has come from data-2 since /);
  expect(node).not.toMatch(/\dT\d/);
  expect(
    within(await where())
      .getByRole("link", { name: "data-2" })
      .getAttribute("href"),
  ).toBe("#/settings/nodes/data-2");
  cleanup();
  mountEntryAlarm("model", "claude", "llm_sign_in_refused");
  engine.models!.alarms![0]!.entries![0]!.detail = "[Sign in](https://vendor.example/in)";
  expect(await rows()).toEqual(["claudebegan 20 minutes ago[Sign in](https://vendor.example/in)"]);
});

// ONE THAT STOPPED SAYS SO until the Advisor's next check closes it, and a server that
// has just started is named: its silence is no sign that the error is over.
//
// Mutations, each red: draw an empty list; leave out who has not said.
test("an error that stopped says so, and names who has not said yet", async () => {
  mountError({ errors: [], silent: ["node-c"] });
  expect(await screen.findByText(/it may be over/)).toBeDefined();
  expect(screen.getByText(/not heard from yet: node-c/)).toBeDefined();
  expect(screen.queryByRole("listitem", { name: /node-c/ })).toBeNull();
});

/** The page of a finding with no ready fix, over what changed in the day before it opened. */
function mountChanges(rows: ChangesAnswer["changes"], over: Partial<ChangesAnswer> = {}): void {
  const opened = ago(30);
  mount(
    detail({
      opened_at: opened,
      fix: { kind: "ask_crewlet", sentence: "Ask Crewlet to find the cause.", options: [] },
    }),
  );
  engine.changes = {
    since: ago(60 * 24 + 30),
    until: opened,
    kept_from: ago(60 * 24 * 30),
    changes: rows,
    more: false,
    coverage: { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true },
    ...over,
  };
}

const started = (id: string, node: string, minutes: number): ChangesAnswer["changes"][number] => ({
  id,
  at: ago(minutes),
  kind: "start",
  node,
  author: "",
  revision: "",
  said: "Started",
});

const changedBefore = () => screen.findByRole("region", { name: "What changed in the day before" });

// WHAT CHANGED JUST BEFORE IS BESIDE A FINDING WITH NO READY FIX: whose change of the company
// it was, or which node's, each a way to the revision or the node. It is asked for the day
// before the finding opened, not the day before now. The ages are under an hour, since a
// longer one reads "yesterday" to whoever runs this after midnight.
//
// Mutations, each red: ask for the day before now; draw a node's change as the company's, or the
// whole fleet's or its key's as a node's.
test("a finding with no ready fix lists what changed before it", async () => {
  mountChanges([
    {
      ...started("e1", "node-b", 40.5),
      kind: "node",
      said: "`backup.dir` went from /srv/a to /srv/b",
    },
    started("e2", "node-b", 41.5),
    {
      id: "e3",
      at: ago(55.5),
      kind: "company",
      node: "",
      author: "maya",
      revision: "rev-2",
      said: "Config revision activated: a bigger model for the writers",
    },
    {
      id: "e4",
      at: ago(56.5),
      kind: "fleet",
      node: "",
      author: "ada",
      revision: "",
      said: "ada changed for the whole fleet: stream.replicas from 1 to 3",
    },
    {
      id: "e5",
      at: ago(57.5),
      kind: "key",
      node: "",
      author: "Crewlet",
      revision: "",
      said: "Crewlet brought another encryption key into use",
    },
  ]);
  const listed = await changedBefore();
  const rows = await within(listed).findAllByRole("listitem");
  expect(rows.map((r) => r.textContent)).toEqual([
    "node-b40m agobackup.dir went from /srv/a to /srv/b",
    "node-b41m agoStarted",
    "maya55m agoConfig revision activated: a bigger model for the writers",
    "Every node56m agoada changed for the whole fleet: stream.replicas from 1 to 3",
    "Secrets57m agoCrewlet brought another encryption key into use",
  ]);
  expect(within(rows[0]!).getByText("backup.dir").tagName).toBe("CODE");
  expect(within(rows[0]!).getByRole("link").getAttribute("href")).toContain(
    "/settings/nodes/node-b",
  );
  expect(within(rows[2]!).getByRole("link", { name: "maya" }).getAttribute("href")).toContain(
    "/settings/config/revisions/rev-2",
  );
  expect(within(rows[3]!).getByRole("link").getAttribute("href")).toMatch(
    /\/settings\/nodes\?view=settings$/,
  );
  expect(within(rows[4]!).getByRole("link").getAttribute("href")).toMatch(/\/settings\/secrets$/);
  expect(askedWith["changes"]).toEqual({ until: engine.finding.opened_at });
});

// THAT NOTHING CHANGED IS SAID, since it rules a cause out, and only where every node said
// so for the whole day: a node that did not answer, or a day the event log no longer
// reaches, is no sign of it.
//
// Mutations, each red: draw an empty section; say it over a missing node; say it of a day
// past the log.
test("a day in which nothing changed says so, unless it cannot know", async () => {
  mountChanges([]);
  expect(within(await changedBefore()).queryByRole("listitem")).toBeNull();
  expect(await screen.findByText(/^Nothing: neither the configuration/)).toBeDefined();
  cleanup();
  mountChanges([], {
    coverage: {
      nodes: [
        { id: "node-a", answered: true, error: "" },
        { id: "node-b", answered: false, error: "no answer in time" },
      ],
      complete: false,
    },
  });
  expect(await screen.findByText("This list is missing 1 node")).toBeDefined();
  expect(screen.queryByText(/^Nothing: /)).toBeNull();
  cleanup();
  mountChanges([], { kept_from: ago(60 * 10) });
  expect(await screen.findByText(/no longer reaches back over all of that day/)).toBeDefined();
  expect(screen.queryByText(/^Nothing: /)).toBeNull();
});

// A BUSY DAY IS ITS NEWEST SIX until a press shows the rest, which says when even that is
// not all of it.
//
// Mutations, each red: draw them all at once; leave out that there were more.
test("a day of many changes shows the newest and offers the rest", async () => {
  const many = Array.from({ length: 9 }, (_, i) => started(`e${i}`, `node-${i}`, 70.5 + i));
  mountChanges(many, { more: true });
  const listed = await changedBefore();
  expect(await within(listed).findAllByRole("listitem")).toHaveLength(6);
  expect(within(listed).queryByText(/These are the newest/)).toBeNull();
  fireEvent.click(within(listed).getByRole("button", { name: "Show all 9" }));
  expect(within(listed).getAllByRole("listitem")).toHaveLength(9);
  expect(within(listed).getByText(/These are the newest/)).toBeDefined();
  expect(within(listed).queryByRole("button", { name: /Show all/ })).toBeNull();
});

// A FINDING WHOSE FIX IS READY HAS NO USE FOR IT, and asks for none. Mutation: ask for all.
test("a finding with a ready fix asks for no changes", async () => {
  mount(detail());
  await screen.findByRole("region", { name: "Why" });
  expect(asked).not.toContain("changes");
  expect(screen.queryByRole("region", { name: "What changed in the day before" })).toBeNull();
});

// ONLY A STEP'S FINDING ASKS FOR STEPS. Mutation: ask for every class.
test("another class's finding asks for no steps", async () => {
  mount(detail());
  await screen.findByRole("region", { name: "Why" });
  expect(asked).toContain("advisor_finding");
  expect(asked).not.toContain("advisor_finding_steps");
  expect(screen.queryByRole("region", { name: "The steps" })).toBeNull();
});
