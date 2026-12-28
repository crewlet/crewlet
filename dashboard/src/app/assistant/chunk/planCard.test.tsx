/**
 * A plan card. A setup plan: the engine's steps where they stand, redrawn from
 * the plan route; a step at the vendor with its page, the values to copy and
 * its check; a key as a hand-off that carries no value; and a stopped plan. A
 * goal plan: its revision's marks, removed steps and reason; a change step
 * prepared by asking and approved through its own proposal with its screen
 * open; values the assistant wrote and steps written after outside text said
 * so; and an earlier revision folded under the latest.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useSyncExternalStore } from "react";
import { afterEach, expect, test, vi } from "vitest";
import { engineJson } from "~/test/engineAnswer.ts";
import type { SendRefusal, TurnView } from "./turn.ts";
import type {
  AssistantBrowserRequest,
  AssistantCardEvent,
  AssistantPlanAct,
  AssistantPlanCard,
  AssistantPlanStep,
  AssistantPlanStepRequest,
  AssistantProposalCard,
  AssistantStepEvent,
  AssistantTurnBrowser,
} from "~/contract/assistant.ts";

const { call, turnDone, holding } = vi.hoisted(() => ({
  call: vi.fn(),
  turnDone: new Set<() => void>(),
  // Whether the conversation holds an answer under way, as the session says it.
  holding: { now: false, listeners: new Set<() => void>() },
}));

vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
}));

// A TURN OF THE CONVERSATION ENDING, and an answer under way in it, told the
// way the session tells them.
vi.mock("./session.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./session.ts")>()),
  onTurnDone: (listener: () => void) => {
    turnDone.add(listener);
    return () => turnDone.delete(listener);
  },
  holdsMessages: () => holding.now,
  useHoldsMessages: () =>
    useSyncExternalStore(
      (listener) => {
        holding.listeners.add(listener);
        return () => holding.listeners.delete(listener);
      },
      () => holding.now,
    ),
}));

/** Says the conversation holds an answer under way, or no longer does. */
function holdAnswer(now: boolean) {
  holding.now = now;
  for (const told of holding.listeners) told();
}

const { Announcer } = await import("@crewlethq/ui");
const { Router } = await import("~/app/router.tsx");
const { CardBlock, threadPlansOf } = await import("./blocks.tsx");
const { Thread } = await import("./Thread.tsx");
const { EMPTY } = await import("./turn.ts");
const { pendingFill, proposalMoved, stopFill, stopRing } = await import("./planFill.ts");
const { clearSpotlight } = await import("../spotlight.ts");
const { SpotlitFields } = await import("~/components/Spotlit.tsx");
const { SCREEN_SCROLL_ID } = await import("~/lib/scroller.ts");
const { fileReleased, fileSaved, reloadHandoffForTest, resetHandoffForTest, waitingFile } =
  await import("~/lib/desktop/handoff.ts");
const { installDesktop, removeDesktop, routeFile } = await import("~/test/desktopApp.ts");
const { appStoreConnectIdentityAnswer } =
  await import("~/routes/settings/integrations/access/fixtures.ts");
const { bindTurn, holdScope } = await import("~/lib/desktop/scopes.ts");
const { noteWaiting, resetWaitingForTest } = await import("~/lib/desktop/waiting.ts");
const { notePageRead, resetPagesForTest } = await import("~/lib/desktop/pages.ts");
const { reloadRunnerForTest, resetRunnerForTest } = await import("./planRunner.ts");
const { reloadLeaseForTest, resetLeaseForTest } = await import("./planLease.ts");
const { RestError: LeaseError } = await import("~/protocol/rest.ts");
const { AssistantControlContext } = await import("../control.ts");
const { LayerHost } = await import("@crewlethq/ui");
const { StepUpHost } = await import("~/app/StepUp.tsx");

afterEach(() => {
  cleanup();
  call.mockReset();
  // A FILL A CASE LEFT WAITING would draw its setup step under way in every
  // case after it, its Do it taking no press: each case ends by putting it
  // back, as Stop plan does, and forgetting a change waiting to be ringed.
  const fill = pendingFill();
  if (fill !== null) stopFill(fill.kind);
  stopRing();
  clearSpotlight();
  resetHandoffForTest();
  resetWaitingForTest();
  resetRunnerForTest();
  resetLeaseForTest();
  holding.now = false;
  sessionStorage.clear();
  location.hash = "";
});

const users = "https://play.google.com/console/developers/users-and-permissions";

/** A plan's own question about `step` of `card` for `act`: its request, and the step as the engine records it. */
function asks(card: AssistantPlanCard, step: string, act: AssistantPlanStepRequest["act"]) {
  return [
    { card_id: "plan-1", step, act },
    { plan_id: card.plan_id, step, act },
  ] as const;
}

const plan: AssistantPlanCard = {
  plan_id: "0193a5c0-0000-7000-8000-00000000a001",
  source: "setup",
  setup: "integration",
  kind: "google_play",
  title: "Set up Google Play",
  from: "From Google Play's own setup",
  revision: 1,
  open: {
    label: "Google Play setup",
    screen: "integration-setup",
    href: "#/company/integrations/google_play?edit=settings",
  },
  stopped: false,
  steps: [
    {
      reopenable: true,
      id: "step-1",
      title: "Connect Google Cloud first",
      where: "Crewlet",
      kind: "first",
      state: "done",
    },
    {
      reopenable: true,
      id: "enabled",
      title: "Turn Google Play on",
      where: "Crewlet",
      kind: "change",
      state: "done",
      field: "enabled",
      value: "true",
      value_said: "On",
      change: { tool: "do_setup_step", summary: "Let agents reach Google Play: On" },
    },
    {
      reopenable: false,
      id: "reader",
      title: "Invite the company reader",
      where: "Play Console",
      kind: "outside",
      state: "next",
      field: "reader",
      outside: {
        integration: "google_play",
        place: "users",
        root: "home",
        path: "developers/users-and-permissions",
        declared: true,
        label: ["Play Console", "Users and permissions"],
        url: users,
        host: "play.google.com",
      },
      copy: [
        { label: "Email to invite", value: "reader@acme-id.iam.gserviceaccount.com" },
        { label: "Permission to give", value: "View app information" },
      ],
    },
    {
      reopenable: false,
      id: "api_key",
      title: "API key",
      where: "Crewlet",
      kind: "hand_off",
      state: "waiting",
      field: "api_key",
    },
    {
      reopenable: false,
      id: "step-5",
      title: "Invite each agent's account",
      where: "Play Console",
      kind: "outside",
      state: "optional",
    },
  ],
};

const handlers = () => ({
  approve: vi.fn(),
  decline: vi.fn(),
  prepareAgain: vi.fn(),
  openHere: vi.fn(),
  ask: vi.fn(),
  askForPlan: vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => null),
  undo: vi.fn(),
});

const on = handlers();

/** The engine's refusal of a plan's question, in `sentence`, with `code`. */
const refusal = (sentence: string, code = "assistant_busy"): SendRefusal => ({
  code,
  sentence,
  hint: null,
  retryAfterSeconds: null,
  remedy: null,
  unknown: false,
});

/** The id another tab of the person's names itself by in a claim. */
const OTHER_TAB = "5d0c1b2a-3e4f-4a5b-8c6d-7e8f9a0b1c2d";

const event = (card: AssistantPlanCard, id = "plan-1"): AssistantCardEvent => ({
  card_id: id,
  message_id: "m",
  card: { type: "plan", plan: card },
});

function draw(
  card: AssistantPlanCard = plan,
  { using = on, thread = [] as AssistantCardEvent[], turns = [] as TurnView[] } = {},
) {
  const own = event(card);
  return render(
    <Router>
      <Announcer label="Announcements" />
      <CardBlock
        event={own}
        local={undefined}
        on={using}
        opened={false}
        plans={threadPlansOf([...thread, own], turns)}
      />
    </Router>,
  );
}

test("the plan is redrawn from its route, its outside step carrying the page, the values and a check", async () => {
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return plan;
    if (route === "POST /assistant/cards/{id}/plan/check") {
      return {
        ...plan,
        steps: plan.steps.map((s) =>
          s.id === "reader"
            ? {
                ...s,
                state: "failed",
                check: { outcome: "missing", said: "The reader reaches no app yet.", at: "" },
              }
            : s,
        ),
      };
    }
    throw new Error(`unexpected ${route}`);
  });
  draw();
  await waitFor(() =>
    expect(call).toHaveBeenCalledWith("GET /assistant/cards/{id}/plan", null, { id: "plan-1" }),
  );
  expect(screen.getByText("2 of 4 steps done · From Google Play's own setup")).toBeTruthy();
  expect(screen.getByRole("link", { name: /Open in new tab/ }).getAttribute("href")).toBe(users);
  expect(screen.getByText("reader@acme-id.iam.gserviceaccount.com")).toBeTruthy();
  fireEvent.click(screen.getAllByRole("button", { name: "Check now" })[0]!);
  expect(await screen.findByText("The reader reaches no app yet.")).toBeTruthy();
  const [, body, options] = call.mock.calls.find(
    ([r]) => r === "POST /assistant/cards/{id}/plan/check",
  )!;
  expect(body).toMatchObject({ step: "reader" });
  expect(options.opKey).toBeTruthy();
  expect(screen.getByRole("button", { name: "Check again" })).toBeTruthy();
});

// A STEP AT THE VENDOR WITH NO PAGE THE PLAN CAN LINK opens Crewlet's own, which
// shows the step's links, beside what to copy from it.
// Mutation: draw no Open there, and the person is sent nowhere.
test("a step at the vendor with no page to link opens Crewlet's own, with what to copy", async () => {
  const address = "https://hooks.example.com/webhooks/desk";
  const announced: AssistantPlanCard = {
    ...plan,
    steps: plan.steps.map((s) =>
      s.id === "reader"
        ? {
            id: s.id,
            title: "Add Crewlet's address",
            where: "Desk",
            kind: "outside" as const,
            state: "next" as const,
            reopenable: false,
            copy: [{ label: "Address", value: address }],
            open: {
              label: "Desk's settings",
              screen: "integration-settings",
              href: "#/company/integrations/desk?tab=settings",
            },
          }
        : s,
    ),
  };
  call.mockResolvedValue(announced);
  const using = handlers();
  draw(announced, { using });
  fireEvent.click(await screen.findByRole("button", { name: "Open Desk's settings" }));
  expect(using.openHere).toHaveBeenCalledWith(
    expect.objectContaining({ path: ["company", "integrations", "desk"] }),
    "plan-1",
  );
  expect(screen.getByText(address)).toBeTruthy();
  expect(screen.getByRole("button", { name: "I've done it" })).toBeTruthy();
});

test("a key is a hand-off that shows no value and asks nothing of the model", async () => {
  call.mockResolvedValue({
    ...plan,
    steps: plan.steps.map((s) =>
      s.id === "api_key"
        ? { ...s, state: "next" as const }
        : s.id === "reader"
          ? { ...s, state: "done" as const }
          : s,
    ),
  });
  draw();
  expect(await screen.findByRole("button", { name: "Show me the field" })).toBeTruthy();
  expect(screen.getByText(/Ask Crewlet never sees the value/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Do it" })).toBeNull();
});

test("a setup's change step fills its form, and offers no Prepare or Approve", async () => {
  const next = {
    ...plan,
    steps: plan.steps.map((s) => (s.id === "enabled" ? { ...s, state: "next" as const } : s)),
  };
  call.mockResolvedValue(next);
  draw(next);
  expect(await screen.findByRole("button", { name: "Do it" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Prepare|Approve/ })).toBeNull();
});

// A MOVE THE ENGINE REFUSED IS SAID IN ITS WORDS, AND ONE IT DID NOT ANSWER BY
// WHO ANSWERED (`refusalText`): a gateway's JSON carries a detail of its own,
// and the engine's refusal naming no detail says its sentence, never its code.
// Mutation: say the refusal's `message`, and the gateway's detail and the
// engine's bare code are drawn.
test("a refused move says the engine's words, or who answered where it did not", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  let refusal = new RestError(502, { error: "bad_gateway", detail: "Upstream timed out" });
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return plan;
    throw refusal;
  });
  draw();
  fireEvent.click(await screen.findByRole("button", { name: "Stop plan" }));
  expect(await screen.findByText("Something in front of the engine answered 502.")).toBeTruthy();
  expect(screen.queryByText(/Upstream timed out/)).toBeNull();
  refusal = new RestError(
    404,
    { error: "not_found", message: "There is no such record here." },
    null,
    true,
  );
  fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
  expect(await screen.findByText("There is no such record here.")).toBeTruthy();
  expect(screen.queryByText("not_found")).toBeNull();
});

test("a stopped plan says so and offers no step", async () => {
  call.mockResolvedValue({ ...plan, stopped: true });
  draw();
  expect(await screen.findByText("Plan stopped")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /check|Skip|Stop plan/i })).toBeNull();
});

const budgets = { label: "Budgets", screen: "budgets", href: "#/company/budgets" };

/** A goal plan's second revision: a step kept, one edited, one new, one dropped. */
const goal: AssistantPlanCard = {
  plan_id: "0193a5c0-0000-7000-8000-00000000a002",
  source: "goal",
  title: "Set EXPERIMENT_FLAG for acme/web's deploy",
  from: "Composed by Ask Crewlet",
  revision: 2,
  revised: {
    added: ["cap"],
    edited: ["add-variable"],
    dropped: [
      {
        id: "old",
        title: "Ask the release agent",
        reason: "the variable is per repository",
        revision: 2,
      },
    ],
    reason: "the variable is per repository",
  },
  stopped: false,
  taint: "work_comment",
  steps: [
    {
      reopenable: false,
      id: "add-variable",
      title: "Add the repository variable",
      where: "GitHub",
      kind: "outside",
      state: "next",
      copy: [
        { label: "Name", value: "EXPERIMENT_FLAG", origin: "person" },
        { label: "Value", value: "on-for-staff", origin: "assistant" },
      ],
      verify: "Checked through the next deploy's log.",
      added: 1,
    },
    {
      reopenable: false,
      id: "cap",
      title: "Cap the release agent",
      where: "Crewlet",
      kind: "change",
      state: "waiting",
      change: {
        tool: "set_token_budget",
        summary: "Cap the release agent's tokens",
        screen: budgets,
      },
      added: 2,
    },
    {
      reopenable: false,
      id: "tell",
      title: "Tell the release agent",
      where: "Crewlet",
      kind: "crewlet",
      state: "waiting",
      text: "Say the flag is set.",
      open: { label: "Release agent", screen: "seat", href: "#/agents/release" },
      added: 1,
    },
  ],
};

/** The goal plan with its change step next, at `proposal`'s state, or not prepared at all. */
function capNext(proposal?: { id: string; state: AssistantProposalCard["state"] }) {
  return {
    ...goal,
    steps: goal.steps.map((s) =>
      s.id === "add-variable"
        ? { ...s, state: "done" as const }
        : s.id === "cap"
          ? {
              ...s,
              state: "next" as const,
              change: {
                ...s.change!,
                ...(proposal ? { proposal_id: proposal.id, proposal_state: proposal.state } : {}),
              },
            }
          : s,
    ),
  };
}

/** The proposal do_plan_step prepared for the change step. */
const capProposal = {
  proposal_id: "0193a5c0-0000-7000-8000-00000000a003",
  scope: "company",
  tool: "set_token_budget",
  title: "Cap the release agent",
  changes: [
    { kind: "fact", field: "seat", label: "Seat" },
    { kind: "changed", field: "tokens", label: "Token budget" },
  ],
  digest: "sha256:" + "0".repeat(64),
  expires_at: new Date(Date.now() + 60_000).toISOString(),
  state: "proposed",
  approve_label: "Approve",
} as unknown as AssistantProposalCard;

const proposalEvent: AssistantCardEvent = {
  card_id: "proposal-1",
  message_id: "m",
  card: { type: "proposal", proposal: capProposal },
};

/** The step whose title is `title`, as the stepper draws it. */
const stepItem = (title: string) => screen.getByText(title).closest("li")!;

/** The question the plan's two ways answer, which names their group. */
const WAYS = "How do you want to do this?";
const AUTO_WAY = /^Let Ask Crewlet do it/;
const GUIDE_WAY = /^Walk me through it/;

/** The person's press on one of the plan's two ways, as drawn now. */
async function pressWay(way: RegExp) {
  const group = await screen.findByRole("group", { name: WAYS });
  fireEvent.click(within(group).getByRole("button", { name: way }));
}

/** The person's Change on the recorded way, then their press on `way`. */
async function switchTo(way: RegExp) {
  fireEvent.click(await screen.findByRole("button", { name: "Change how to do this" }));
  await pressWay(way);
}

test("a revision marks its new and edited steps, lists the removed ones, and says why", async () => {
  call.mockResolvedValue(goal);
  draw(goal);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(screen.getByText("Updated after: the variable is per repository")).toBeTruthy();
  expect(within(stepItem("Cap the release agent")).getByText("New")).toBeTruthy();
  expect(within(stepItem("Add the repository variable")).getByText("Edited")).toBeTruthy();
  const kept = stepItem("Tell the release agent");
  expect(within(kept).queryByText("New")).toBeNull();
  expect(within(kept).queryByText("Edited")).toBeNull();
  expect(screen.getByText("Removed")).toBeTruthy();
  expect(screen.getByText("Ask the release agent")).toBeTruthy();
  expect(screen.getByText("after the variable is per repository")).toBeTruthy();
  expect(screen.getByText("0 of 3 steps done · Composed by Ask Crewlet")).toBeTruthy();
});

/** `card` with the step `id` current: every step before it done, every one after it waiting. */
function currentAt(card: AssistantPlanCard, id: string): AssistantPlanCard {
  const at = card.steps.findIndex((s) => s.id === id);
  return {
    ...card,
    steps: card.steps.map((s, i) => ({
      ...s,
      state: i < at ? ("done" as const) : i === at ? ("next" as const) : ("waiting" as const),
    })),
  };
}

/** Whether the step `title`, drawn current, says it was written after reading outside text. */
async function writtenAfter(card: AssistantPlanCard, id: string, title: string): Promise<boolean> {
  cleanup();
  const at = currentAt(card, id);
  call.mockResolvedValue(at);
  draw(at);
  await waitFor(() => expect(call).toHaveBeenCalled());
  return within(stepItem(title)).queryByText("Check this step") !== null;
}

test("a step the revision wrote after reading outside text says so, and a kept one does not", async () => {
  expect(await writtenAfter(goal, "add-variable", "Add the repository variable")).toBe(true);
  expect(await writtenAfter(goal, "cap", "Cap the release agent")).toBe(true);
  expect(await writtenAfter(goal, "tell", "Tell the release agent")).toBe(false);
});

// A PLAN'S CAUTION IS SAID ONCE, PLAINLY (ADR-0186): above its steps, in
// one sentence that says outside words may be in what was read, and each step
// it covers carries a quiet tag, beside any hold line, whose reason may be the
// model's own words. Mutation: drop the tag, drop it where a hold line says
// why, drop the outside words, or name the source as the API's answer, and
// this fails.
test("a plan's caution is said once above its steps, and each step it covers is tagged beside any hold line", async () => {
  const held = currentAt({ ...goal, taint: "api_answer", proceeded: 1 }, "cap");
  call.mockResolvedValue(held);
  draw(held);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(
    screen.getByText(
      "This plan was written after reading the company's records, which may hold words written outside the company, so check each step before you allow it.",
    ),
  ).toBeTruthy();
  const cap = stepItem("Cap the release agent");
  expect(
    within(cap).getByText("Ask Crewlet added this step after the variable is per repository."),
  ).toBeTruthy();
  expect(within(cap).getByText("Check this step")).toBeTruthy();
  expect(within(stepItem("Add the repository variable")).getByText("Check this step")).toBeTruthy();
  expect(screen.queryByText(/Written after reading|answered with/)).toBeNull();
});

// A FINISHED PLAN STILL SAYS WHOSE WORDS WROTE IT, without asking the person
// to check steps nothing waits on, and its steps keep their tags. Mutation:
// hide the caution once the plan is done, or keep asking for checks, and
// this fails.
test("a finished plan still says whose words wrote it, and asks for no more checks", async () => {
  const finished: AssistantPlanCard = {
    ...goal,
    taint: "api_answer",
    steps: goal.steps.map((s) => ({ ...s, state: "done" as const })),
  };
  call.mockResolvedValue(finished);
  draw(finished);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(
    screen.getByText(
      "This plan was written after reading the company's records, which may hold words written outside the company.",
    ),
  ).toBeTruthy();
  expect(screen.queryByText(/check each step/i)).toBeNull();
  expect(within(stepItem("Cap the release agent")).getByText("Check this step")).toBeTruthy();
});

test("every step of a first revision written after reading outside text says so", async () => {
  const first = { ...goal, revision: 1, revised: undefined };
  expect(await writtenAfter(first, "add-variable", "Add the repository variable")).toBe(true);
  expect(await writtenAfter(first, "cap", "Cap the release agent")).toBe(true);
  expect(await writtenAfter(first, "tell", "Tell the release agent")).toBe(true);
});

// ONE NEXT ACTION AT A TIME: only the current step shows its body and buttons;
// a waiting step is its title and state, and a done one folds its body away.
// Mutation: draw every step's body, and the waiting steps' buttons are back.
test("only the current step shows its body and buttons", async () => {
  call.mockResolvedValue(goal);
  draw(goal);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const waiting = stepItem("Tell the release agent");
  expect(within(waiting).queryByRole("button")).toBeNull();
  expect(within(waiting).queryByText("Say the flag is set.")).toBeNull();
  expect(within(waiting).getByText("Waiting")).toBeTruthy();
  expect(within(stepItem("Cap the release agent")).queryByRole("button")).toBeNull();
  expect(
    within(stepItem("Add the repository variable")).getAllByRole("button").length,
  ).toBeGreaterThan(0);
});

test("a value the assistant wrote is said to be its own, and the step says how it is checked", async () => {
  call.mockResolvedValue(goal);
  draw(goal);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Add the repository variable");
  expect(within(step).getAllByText("Written by Ask Crewlet")).toHaveLength(1);
  const value = within(step).getByText("on-for-staff").closest(".plan-card-copy-row")!;
  expect(within(value as HTMLElement).getByText("Written by Ask Crewlet")).toBeTruthy();
  expect(
    within(step).getByText("How it is checked: Checked through the next deploy's log."),
  ).toBeTruthy();
  expect(within(step).getByRole("button", { name: "I've done it" })).toBeTruthy();
});

// THE PERSON'S PREPARE ASKS BY THE STEP IT NAMES, never in words carrying
// the step's title, which the model wrote. Mutation: word the question, or
// ask it as the person's own message, and this fails.
test("a change with no proposal is prepared by asking the assistant", async () => {
  const next = capNext();
  call.mockResolvedValue(next);
  const using = handlers();
  draw(next, { using });
  fireEvent.click(await screen.findByRole("button", { name: "Prepare" }));
  expect(using.askForPlan).toHaveBeenCalledWith(...asks(goal, "cap", "prepare"));
  expect(using.ask).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
});

test("a change whose proposal expired is prepared again", async () => {
  const next = capNext({ id: capProposal.proposal_id, state: "expired" });
  call.mockResolvedValue(next);
  draw(next, { thread: [proposalEvent] });
  expect(await screen.findByRole("button", { name: "Prepare" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
});

test("Approve approves the step's own proposal and opens its screen", async () => {
  const next = capNext({ id: capProposal.proposal_id, state: "proposed" });
  call.mockResolvedValue(next);
  const using = handlers();
  draw(next, { using, thread: [proposalEvent] });
  fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
  expect(using.approve).toHaveBeenCalledWith(capProposal);
  expect(using.openHere).toHaveBeenCalledWith(
    expect.objectContaining({ path: ["company", "budgets"] }),
    "plan-1",
  );
  expect(screen.queryByRole("button", { name: "Prepare" })).toBeNull();
});

test("an approved step's change, once applied, rings the fields its rows name on its screen", async () => {
  const next = capNext({ id: capProposal.proposal_id, state: "proposed" });
  call.mockResolvedValue(next);
  location.hash = "#/company/budgets";
  render(
    <Router>
      <main id={SCREEN_SCROLL_ID}>
        <label>
          Token budget
          <input />
        </label>
        <label>
          Seat
          <input />
        </label>
      </main>
      <SpotlitFields />
      <CardBlock
        event={event(next)}
        local={undefined}
        on={handlers()}
        opened={false}
        plans={threadPlansOf([proposalEvent, event(next)])}
      />
    </Router>,
  );
  fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
  const main = document.getElementById(SCREEN_SCROLL_ID)!;
  expect(main.querySelector(".crewlet-field-spotlight")).toBeNull();
  proposalMoved(capProposal, "applied");
  await waitFor(() =>
    expect(main.querySelectorAll(".crewlet-field-spotlight--success")).toHaveLength(1),
  );
  expect(within(main).getByText("Changed by Ask Crewlet", { selector: "span" })).toBeTruthy();
});

test("a change found already so shows nothing to do", async () => {
  const next = {
    ...capNext(),
    steps: capNext().steps.map((s) =>
      s.id === "cap" ? { ...s, state: "not_needed" as const } : s,
    ),
  };
  call.mockResolvedValue(next);
  draw(next);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Cap the release agent");
  expect(within(step).getByText("Already so")).toBeTruthy();
  expect(within(step).queryByRole("button", { name: /Prepare|Approve|Open Budgets/ })).toBeNull();
  expect(screen.getByText("2 of 3 steps done · Composed by Ask Crewlet")).toBeTruthy();
});

test("an earlier revision folds under the thread's latest, which is drawn whole", async () => {
  call.mockResolvedValue(goal);
  const first = event({ ...goal, revision: 1, revised: undefined }, "plan-0");
  const thread = threadPlansOf([first, event(goal)]);
  render(
    <Router>
      <CardBlock event={first} local={undefined} on={on} opened={false} plans={thread} />
    </Router>,
  );
  expect(screen.getByText("Updated below")).toBeTruthy();
  expect(screen.queryByRole("list", { name: goal.title })).toBeNull();
  expect(call).not.toHaveBeenCalled();
  cleanup();
  draw(goal, { thread: [first] });
  expect(screen.getByRole("list", { name: goal.title })).toBeTruthy();
  expect(screen.queryByText("Updated below")).toBeNull();
});

test("a turn that ends reads the plan again, so a change found already so redraws", async () => {
  const next = capNext();
  call.mockResolvedValueOnce(next);
  draw(next);
  expect(await screen.findByRole("button", { name: "Prepare" })).toBeTruthy();
  call.mockResolvedValueOnce({
    ...next,
    steps: next.steps.map((s) => (s.id === "cap" ? { ...s, state: "not_needed" as const } : s)),
  });
  for (const told of turnDone) told();
  expect(await within(stepItem("Cap the release agent")).findByText("Already so")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Prepare" })).toBeNull();
  expect(call).toHaveBeenCalledTimes(2);
});

// A CHECK STEP IS RUN BY THE ENGINE AS THE PERSON: its button asks the plan
// route to check that step, and a failed check says what it found. Mutation:
// attest a check step, or drop its Check button, and this fails.
test("a check step is run by the engine, never said done", async () => {
  const checked: AssistantPlanCard = {
    ...goal,
    revision: 1,
    revised: undefined,
    taint: undefined,
    steps: [
      {
        reopenable: false,
        id: "deploy-ran",
        title: "The deploy ran",
        where: "Crewlet",
        kind: "check",
        state: "next",
        check_spec: { kind: "engine_read", route: "GET /agents/{id}" },
        added: 1,
      },
    ],
  };
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return checked;
    if (route === "POST /assistant/cards/{id}/plan/check") {
      return {
        ...checked,
        steps: [
          {
            ...checked.steps[0]!,
            state: "failed",
            check: { outcome: "missing", said: "The latest run failed.", at: "" },
          },
        ],
      };
    }
    throw new Error(`unexpected ${route}`);
  });
  draw(checked);
  fireEvent.click(await screen.findByRole("button", { name: "Check" }));
  expect(await screen.findByText("The latest run failed.")).toBeTruthy();
  const [, body] = call.mock.calls.find(([r]) => r === "POST /assistant/cards/{id}/plan/check")!;
  expect(body).toMatchObject({ step: "deploy-ran" });
  expect(screen.queryByRole("button", { name: "I've done it" })).toBeNull();
});

// A CHECK STILL IN PROGRESS AT THE VENDOR IS NEITHER DONE NOR FAILED: the step
// reads Checking with the engine's sentence and no danger callout, and its
// Check again button is pressable and asks the engine again. Mutation: draw a
// pending check as failed, or leave its button spinning, and this fails.
test("a check still in progress reads checking and can be checked again", async () => {
  const pending: AssistantPlanCard = {
    ...goal,
    revision: 1,
    revised: undefined,
    taint: undefined,
    steps: [
      {
        reopenable: false,
        id: "log-shows",
        title: "The deploy log shows the value",
        where: "GitHub",
        kind: "outside",
        state: "checking",
        check_spec: { kind: "vendor_probe", integration: "github", probe: "run_log_contains" },
        check: {
          outcome: "pending",
          said: "The latest run of deploy.yml in acme/web has not finished yet.",
          at: "",
        },
        added: 1,
      },
    ],
  };
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return pending;
    if (route === "POST /assistant/cards/{id}/plan/check") return pending;
    throw new Error(`unexpected ${route}`);
  });
  draw(pending);
  const step = stepItem("The deploy log shows the value");
  expect(await within(step).findByText("Checking")).toBeTruthy();
  expect(
    within(step).getByText("The latest run of deploy.yml in acme/web has not finished yet."),
  ).toBeTruthy();
  expect(within(step).queryByText("Not yet")).toBeNull();
  expect(within(step).queryByText("Failed")).toBeNull();
  const again = within(step).getByRole("button", { name: "Check again" });
  expect(again.hasAttribute("disabled") || again.getAttribute("aria-busy") === "true").toBe(false);
  fireEvent.click(again);
  await waitFor(() =>
    expect(call.mock.calls.some(([r]) => r === "POST /assistant/cards/{id}/plan/check")).toBe(true),
  );
});

/** A turn the engine bound to plan step `step`, in `phase`, with `steps` and `words`. */
function runTurn(
  step: string,
  phase: TurnView["phase"],
  steps: Partial<AssistantStepEvent>[] = [],
  words = "",
): TurnView {
  return {
    key: `run-${step}-${phase}`,
    id: `turn-${step}-${phase}`,
    phase,
    seq: 1,
    question: "",
    page: null,
    attachments: [],
    askedAt: "2026-12-01T09:00:00Z",
    answeredAt: null,
    stepsDone: steps.length,
    steps: steps.map((st, i) => ({
      step_id: `s-${i}`,
      index: i + 1,
      tool: "browser_read",
      label: "Reading the page in your browser",
      state: "done",
      started_at: "2026-12-01T09:00:00Z",
      ...st,
    })) as AssistantStepEvent[],
    replies: words ? [{ id: "r-1", text: words }] : [],
    cards: [],
    proposals: {},
    actions: [],
    actionStates: {},
    done: null,
    error: null,
    refusal: null,
    stopping: false,
    browser: { plan_id: plan.plan_id, step },
  };
}

const browserPlan: AssistantPlanCard = {
  ...plan,
  steps: plan.steps.map((s) =>
    s.id === "reader" ? { ...s, browser: { sites: ["play.google.com"], url: users } } : s,
  ),
};

// A BROWSER RUN IS DRAWN INSIDE ITS STEP (ADR-0186): what it did, a hand-off
// as Needs your input with the person's cue, and the step's buttons wait while it
// runs. Mutation: leave the run out of the step, or keep its buttons live, and
// this fails.
test("a live browser run is drawn in its step, a hand-off says it needs the person's input, and the step's buttons wait", async () => {
  call.mockResolvedValue(browserPlan);
  const live = runTurn("reader", "awaiting_approval", [
    {},
    {
      tool: "browser_handoff",
      label: "Your turn in your browser: Sign in to Play Console, then press Continue.",
      state: "waiting",
    },
  ]);
  draw(browserPlan, { turns: [live] });
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Invite the company reader");
  expect(within(step).getByText("Needs your input")).toBeTruthy();
  expect(within(step).getByText("Sign in to Play Console, then press Continue.")).toBeTruthy();
  expect(within(step).getByText("In progress")).toBeTruthy();
  const check = within(step).getByRole("button", { name: /Check now/ });
  expect(check.getAttribute("aria-disabled") === "true" || check.hasAttribute("disabled")).toBe(
    true,
  );
});

// A RUN THAT ENDED WITHOUT A VALIDATED DONE leaves the step current with its
// buttons, saying what the step needs in the engine's record, else the run's
// own words. Mutation: draw an ended run as done, and this fails.
test("a run that ended not done says what the step needs and keeps the step's buttons", async () => {
  const ended = runTurn("reader", "completed", [{}], "A key already exists, so nothing was made.");
  const notDone = {
    ...browserPlan,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            run: {
              turn_id: ended.id,
              outcome: "not_done" as const,
              said: "A key already exists.",
              at: "2026-12-01T09:01:00Z",
              attempt: 1,
            },
          }
        : s,
    ),
  };
  call.mockResolvedValue(notDone);
  draw(notDone, { turns: [ended] });
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Invite the company reader");
  expect(within(step).getByText("Not done in your browser")).toBeTruthy();
  expect(within(step).getByText("A key already exists.")).toBeTruthy();
  expect(within(step).getByText("Next")).toBeTruthy();
  const check = within(step).getByRole("button", { name: /Check now/ });
  expect(check.getAttribute("aria-disabled") === "true" || check.hasAttribute("disabled")).toBe(
    false,
  );
});

// A PLAN A NEWER PLAN REPLACED folds to one line and offers nothing: the
// newer plan is where the person acts. Mutation: draw every plan card whole,
// and the older one's buttons are back.
test("a plan a newer plan of the conversation replaced folds to a line with nothing to press", async () => {
  call.mockResolvedValue(plan);
  const newer = event({ ...goal }, "plan-2");
  draw(plan, { thread: [] });
  cleanup();
  render(
    <Router>
      <CardBlock
        event={event(plan)}
        local={undefined}
        on={on}
        opened={false}
        plans={threadPlansOf([event(plan), newer])}
      />
    </Router>,
  );
  expect(screen.getByText("Replaced by a newer plan")).toBeTruthy();
  expect(screen.queryByRole("button")).toBeNull();
});

// A KEY SAVED ON ITS PAGE MOVES THE PLAN: the step that took a handed file is
// read again once that page's save lands, so it reads done without a press
// elsewhere. Mutation: re-read the plan only on focus, and this fails.
test("a handed file saved on its page reads the plan again", async () => {
  call.mockResolvedValue(plan);
  draw(plan);
  await waitFor(() => expect(call).toHaveBeenCalledTimes(1));
  const file = routeFile(
    {
      kind: "google_play",
      field: "api_key",
      name: "key.json",
      plan: plan.plan_id,
      step: "api_key",
    },
    "{}",
  );
  await waitFor(() => expect(call).toHaveBeenCalledTimes(2));
  fileSaved(file);
  await waitFor(() => expect(call).toHaveBeenCalledTimes(3));
});

// THE APP SAYS WHEN THE PERSON'S TURN IS IN THE BROWSER: a step waiting for
// them to allow it reads Needs your input in the step whose scope it is, never Done.
// Mutation: ignore the app's word, and only the indicator shows.
test("a run waiting on the person's allow in the browser says it needs their input in its step", async () => {
  call.mockResolvedValue(browserPlan);
  const live = runTurn("reader", "awaiting_approval", [
    {
      tool: "browser_act",
      label: "Pressing a control on the page in your browser",
      state: "waiting",
    },
  ]);
  holdScope({ scopeId: "scope-1", kind: "google_play", upload: null });
  bindTurn("scope-1", "c1", live.id);
  noteWaiting("scope-1", "approval");
  draw(browserPlan, { turns: [live] });
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Invite the company reader");
  expect(within(step).getByText("Needs your input")).toBeTruthy();
  expect(within(step).getByText("Allow the step in your browser.")).toBeTruthy();
  expect(within(step).queryByText(/^Done/)).toBeNull();
});

// A RUN'S CHANGE WAITING ON THE PERSON IS DRAWN EVEN IN A FINISHED STEP, so no
// approvable card hides behind a folded step. Mutation: draw a done step's
// body without its run, and the card is gone.
test("a done step whose run waits on a change still draws the run and what it needs", async () => {
  const done = {
    ...browserPlan,
    steps: browserPlan.steps.map((s) => (s.id === "reader" ? { ...s, state: "done" as const } : s)),
  };
  call.mockResolvedValue(done);
  const waiting = {
    ...runTurn("reader", "awaiting_approval", [{}]),
    cards: [
      {
        card_id: "prop-card",
        message_id: "r-1",
        card: {
          type: "proposal",
          proposal: {
            ...capProposal,
            proposal_id: "p-run",
            state: "proposed",
            title: "Cap the agent",
          },
        },
      } as AssistantCardEvent,
    ],
  };
  draw(done, { turns: [waiting] });
  await waitFor(() => expect(call).toHaveBeenCalled());
  const step = stepItem("Invite the company reader");
  expect(within(step).getByText("Approve “Cap the agent” below.")).toBeTruthy();
});

// A STOPPED PLAN LETS GO OF ITS FILES at once, never at the hold limit.
// Mutation: keep a stopped plan's file, and it still waits.
test("a stopped plan lets go of a file held for its step", async () => {
  const stopped = { ...plan, stopped: true };
  call.mockResolvedValue(stopped);
  routeFile(
    {
      kind: "google_play",
      field: "api_key",
      name: "key.json",
      plan: plan.plan_id,
      step: "api_key",
    },
    "{}",
  );
  draw(stopped);
  await waitFor(() =>
    expect(waitingFile("google_play", "api_key", plan.plan_id, "api_key")).toBeNull(),
  );
});

// A PLAN TAKEN BACK ENDS ITS RUN IN PROGRESS (ADR-0186): Walk me through it, Stop plan
// or Do it again while a step runs in the browser ends that run's page in the app and
// draws it stopped; a run already over is left alone. Mutation: record the
// move and leave the run, and the app keeps the page open.
test("Walk me through it, Stop plan or Do it again while a step runs in the browser ends that run", async () => {
  const auto: AssistantPlanCard = { ...browserPlan, mode: "auto" };
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) =>
    route === "POST /assistant/cards/{id}/plan/mode"
      ? { ...auto, mode: body.mode }
      : route === "POST /assistant/cards/{id}/plan/stop"
        ? { ...auto, stopped: true }
        : auto,
  );
  const live = runTurn("reader", "browsing", [{}]);
  const over = runTurn("api_key", "completed", [{}]);
  installDesktop(["browser.begin"]);
  try {
    const again = async () => {
      const item = stepItem("Turn Google Play on");
      const fold = within(item).queryByRole("button", { name: /Turn Google Play on/ });
      if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
      return within(stepItem("Turn Google Play on")).findByRole("button", { name: "Do it again" });
    };
    // WALK ME THROUGH IT ASKS FIRST while the run goes on, and Switch takes it back.
    const guide = async () => {
      await switchTo(GUIDE_WAY);
      const asked = await screen.findByRole("dialog", { name: "Switch to Walk me through it?" });
      fireEvent.click(within(asked).getByRole("button", { name: "Switch" }));
    };
    const press = (find: () => Promise<HTMLElement>) => async () => fireEvent.click(await find());
    // EACH SAYS WHAT STOPPED THE RUN, which its stopped line says.
    for (const [takeBack, cause] of [
      [guide, "plan_guided"],
      [press(() => screen.findByRole("button", { name: /Stop plan/ })), "plan_stopped"],
      [press(again), "step_reopened"],
    ] as const) {
      const stopRun = vi.fn();
      const view = draw(auto, {
        using: { ...handlers(), askInBrowser: vi.fn(), stopRun } as typeof on,
        turns: [over, live],
      });
      await takeBack();
      await waitFor(() => expect(stopRun).toHaveBeenCalledWith(live.id, cause));
      expect(stopRun).toHaveBeenCalledTimes(1);
      view.unmount();
    }
  } finally {
    removeDesktop();
  }
});

// A SWITCH THAT ENDS A RUN ASKS FIRST: Walk me through it while a step runs
// in the browser ends that run, so it asks first, and Keep going leaves the
// mode and the run as they were. Mutation: switch at once, and the run is
// ended with no question.
test("Walk me through it while a step runs in the browser asks first, and Keep going changes nothing", async () => {
  const auto: AssistantPlanCard = { ...browserPlan, mode: "auto" };
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) =>
    route === "POST /assistant/cards/{id}/plan/mode" ? { ...auto, mode: body.mode } : auto,
  );
  const live = runTurn("reader", "browsing", [{}]);
  const modes = () =>
    call.mock.calls.filter(([route]) => route === "POST /assistant/cards/{id}/plan/mode");
  installDesktop(["browser.begin"]);
  try {
    const stopRun = vi.fn();
    draw(auto, {
      using: { ...handlers(), askInBrowser: vi.fn(), stopRun } as typeof on,
      turns: [live],
    });
    await switchTo(GUIDE_WAY);
    const crewlet = within(screen.getByRole("group", { name: WAYS })).getByRole("button", {
      name: AUTO_WAY,
    });
    const asked = await screen.findByRole("dialog", { name: "Switch to Walk me through it?" });
    expect(
      within(asked).getByText("Crewlet stops working in your browser on this step."),
    ).toBeTruthy();
    expect(modes()).toHaveLength(0);
    expect(crewlet.getAttribute("aria-pressed")).toBe("true");

    fireEvent.click(within(asked).getByRole("button", { name: "Keep going" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(crewlet.getAttribute("aria-pressed")).toBe("true");
    expect(modes()).toHaveLength(0);
    expect(stopRun).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// THE QUESTION GOES WITH THE CHOICE: a plan that stops while Switch to Walk me
// through it is asked closes the question, and nothing is sent for it. Mutation: keep
// the question open past the stop, and it still offers Switch.
test("Switch to Walk me through it closes once the plan stops, and sends nothing", async () => {
  const auto: AssistantPlanCard = { ...browserPlan, mode: "auto" };
  let now = auto;
  call.mockImplementation(async (route: string) =>
    route === "GET /assistant/cards/{id}/plan" ? now : auto,
  );
  const live = runTurn("reader", "browsing", [{}]);
  const modes = () =>
    call.mock.calls.filter(([route]) => route === "POST /assistant/cards/{id}/plan/mode");
  installDesktop(["browser.begin"]);
  try {
    draw(auto, {
      using: { ...handlers(), askInBrowser: vi.fn(), stopRun: vi.fn() } as typeof on,
      turns: [live],
    });
    await switchTo(GUIDE_WAY);
    expect(
      await screen.findByRole("dialog", { name: "Switch to Walk me through it?" }),
    ).toBeTruthy();
    now = { ...auto, stopped: true };
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(modes()).toHaveLength(0);
  } finally {
    removeDesktop();
  }
});

// A RUN READS LIKE A DESKTOP ASSISTANT'S BROWSER: Needs your input while the
// app asks the person, pointing at the browser; the live page with its still
// and a press that brings the browser forward (browser.show); and Used the
// browser, one row per action in the engine's words. The still is the tab's
// own read. Mutation: drop the page card, the press, or the rows' words, and
// this fails.
test("a live run says it needs the person, shows its page and lists what it did", async () => {
  call.mockResolvedValue(browserPlan);
  const app = installDesktop(["browser.begin", "browser.show"], () => ({ shown: true }));
  const live = runTurn("reader", "browsing", [
    { tool: "browser_read", label: "Reading the page", state: "done", summary: "Read the page" },
    {
      tool: "browser_act",
      label: "Clicking “Generate”",
      state: "done",
      summary: "Downloaded AuthKey_ABC123XYZ9.p8",
    },
    { tool: "browser_act", label: "Clicking “Done”", state: "waiting" },
  ]);
  holdScope({ scopeId: "scope-1", kind: "google_play", upload: null });
  bindTurn("scope-1", "c1", live.id);
  noteWaiting("scope-1", "approval");
  notePageRead("scope-1", {
    url: "https://play.google.com/console/users",
    title: "Users and permissions",
    screenshot: { mime: "image/png", data: "iVBORw0KGgo=", width: 1, height: 1 },
  });
  try {
    draw(browserPlan, { turns: [live] });
    await waitFor(() => expect(call).toHaveBeenCalled());
    const step = stepItem("Invite the company reader");
    expect(within(step).getByText("Needs your input")).toBeTruthy();
    expect(within(step).getByText("Allow the step in your browser.")).toBeTruthy();
    const card = within(step).getByRole("article", { name: "Users and permissions" });
    expect(within(card).getByRole("img").getAttribute("src")).toBe(
      "data:image/png;base64,iVBORw0KGgo=",
    );
    fireEvent.click(within(card).getByRole("button", { name: "Show the browser" }));
    expect(app.invoke).toHaveBeenCalledWith("browser.show", {});
    fireEvent.click(within(step).getByRole("button", { name: /Used the browser \(3 actions\)/ }));
    expect(within(step).getByText("Read the page")).toBeTruthy();
    expect(within(step).getByText("Downloaded AuthKey_ABC123XYZ9.p8")).toBeTruthy();
    expect(within(step).getByText("Clicking “Done”")).toBeTruthy();
  } finally {
    removeDesktop();
    resetPagesForTest();
  }
});

// A DONE STEP CAN BE DONE AGAIN, FROM ITS OWN BODY: "Do it again" makes it
// current at once where no later step holds anything the plan recorded, and
// asks first where one does, since doing it again clears that step's too; a
// cancelled question moves nothing. Mutation: reopen without asking, or ask
// for nothing, and this fails.
test("a done step offers Do it again, asking first when later steps would be cleared", async () => {
  call.mockResolvedValue(plan);
  draw(plan);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const again = async (title: string) => {
    const item = stepItem(title);
    const fold = within(item).queryByRole("button", { name: new RegExp(title) });
    if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    return within(stepItem(title)).findByRole("button", { name: "Do it again" });
  };
  const reopened = () =>
    call.mock.calls.filter(([route]) => route === "POST /assistant/cards/{id}/plan/reopen");

  fireEvent.click(await again("Connect Google Cloud first"));
  const confirm = await screen.findByRole("dialog", { name: "Do this step again?" });
  expect(within(confirm).getByText(/Nothing at the vendor or in Crewlet is undone/)).toBeTruthy();
  fireEvent.click(within(confirm).getByRole("button", { name: "Cancel" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(reopened()).toHaveLength(0);

  fireEvent.click(await again("Connect Google Cloud first"));
  const asked = await screen.findByRole("dialog", { name: "Do this step again?" });
  fireEvent.click(within(asked).getByRole("button", { name: "Do it again" }));
  await waitFor(() => expect(reopened()).toHaveLength(1));
  expect(reopened()[0]![1]).toMatchObject({ step: "step-1" });

  fireEvent.click(await again("Turn Google Play on"));
  await waitFor(() => expect(reopened()).toHaveLength(2));
  expect(reopened()[1]![1]).toMatchObject({ step: "enabled" });
  expect(screen.queryByRole("dialog")).toBeNull();
});

// DO IT AGAIN ONLY WHERE THE ENGINE WOULD: a done step it does not mark
// reopenable (read from what is set up now) offers no Do it again, and a
// later step like it is nothing a reopen clears, so it asks no confirmation.
// Mutation: offer it on every done step, or count every done step after it,
// and this fails.
test("Do it again shows only on reopenable steps and counts only what a reopen clears", async () => {
  const live: AssistantPlanCard = {
    ...plan,
    steps: plan.steps.map((s) => (s.id === "enabled" ? { ...s, reopenable: false } : s)),
  };
  call.mockResolvedValue(live);
  draw(live);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const open = (title: string) => {
    const fold = within(stepItem(title)).queryByRole("button", { name: new RegExp(title) });
    if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
  };
  open("Turn Google Play on");
  expect(
    within(stepItem("Turn Google Play on")).queryByRole("button", { name: "Do it again" }),
  ).toBeNull();
  open("Connect Google Cloud first");
  fireEvent.click(
    await within(stepItem("Connect Google Cloud first")).findByRole("button", {
      name: "Do it again",
    }),
  );
  await waitFor(() =>
    expect(call).toHaveBeenCalledWith(
      "POST /assistant/cards/{id}/plan/reopen",
      expect.objectContaining({ step: "step-1" }),
      expect.anything(),
    ),
  );
  expect(screen.queryByRole("dialog")).toBeNull();
});

/** A browser step's plan whose mode nobody chose yet: the card asks first. */
const unstarted = (): AssistantPlanCard => ({ ...browserPlan, mode: undefined });

/** The scope the app answers `browser.begin` with. */
const SCOPE = "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f";

// THE PLAN STARTS AT THE PERSON'S CHOICE (ADR-0186): before it the card asks
// how to do it with two buttons, the recommended one first and marked, and
// no step offers anything; the press on Let Ask Crewlet do it records the mode
// on the revision shown and starts the vendor step in the desktop browser at
// once, the app's own question being the person's say, and the choice folds
// to one line saying what was recorded. Mutation: start a step before the
// choice, draw a step's button before it, wait for a second press, or keep
// the two buttons once chosen, and this fails.
test("the plan starts at the person's choice, and Let Ask Crewlet do it starts the vendor step at once", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askInBrowser = vi.fn();
  try {
    draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
    const choice = await screen.findByRole("group", { name: WAYS });
    const ways = within(choice).getAllByRole("button");
    expect(ways.map((b) => b.getAttribute("aria-pressed"))).toEqual([null, null]);
    expect(ways[0]!.textContent).toMatch(/^Let Ask Crewlet do it.*Recommended$/);
    expect(ways[1]!.textContent).toMatch(GUIDE_WAY);
    expect(within(choice).queryByRole("radio")).toBeNull();
    expect(
      within(choice).getByText(
        "Ask Crewlet works each step in your browser while you watch and approve.",
      ),
    ).toBeTruthy();
    expect(
      within(choice).getByText("Step-by-step instructions and links. You do each step."),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Proceed" })).toBeNull();
    const step = stepItem("Invite the company reader");
    expect(
      within(step).queryByRole("button", { name: /I've done it|Check|Continue|Try again|browser/ }),
    ).toBeNull();
    expect(within(step).queryByRole("link", { name: /Open in new tab/ })).toBeNull();
    await act(async () => {});
    expect(app.invoke).not.toHaveBeenCalled();
    expect(call.mock.calls.some(([r]) => r === "POST /assistant/cards/{id}/plan/mode")).toBe(false);

    fireEvent.click(ways[0]!);
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith(
        "POST /assistant/cards/{id}/plan/mode",
        expect.objectContaining({ mode: "auto", revision: 1 }),
        expect.anything(),
      ),
    );
    await waitFor(() =>
      expect(app.invoke).toHaveBeenCalledWith("browser.begin", {
        title: "Invite the company reader",
        sites: ["play.google.com"],
        url: users,
      }),
    );
    await waitFor(() =>
      expect(askInBrowser).toHaveBeenCalledWith(
        { card_id: "plan-1", step: "reader", scope_id: SCOPE },
        { plan_id: plan.plan_id, step: "reader" },
      ),
    );
    expect(app.invoke).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("group", { name: WAYS })).toBeNull();
    expect(screen.getByText("Recorded: Let Ask Crewlet do it")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /in my browser/ })).toBeNull();
    // THE MODE CAN STILL BE SWITCHED, and walked through the step is the person's.
    await switchTo(GUIDE_WAY);
    const guided = stepItem("Invite the company reader");
    expect(await within(guided).findByRole("link", { name: /Open in new tab/ })).toBeTruthy();
    expect(within(guided).getByRole("button", { name: "Check now" })).toBeTruthy();
    expect(within(guided).queryByRole("button", { name: /I've done it/ })).toBeNull();
    expect(screen.getByText("Recorded: Walk me through it")).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

// CHECKED BEFORE ITS RUN (ADR-0186): on a vendor step its own check reads,
// Let Ask Crewlet do it checks the step before the app is asked for its
// browser. A step the check reads done starts no run and asks the person
// nothing; one it reads not done yet, or could not read, starts the run once,
// after the check, as the engine's own check lets it; a check the engine
// refuses starts nothing. Mutation: ask the app before the check, start a
// run on a step the check reads done or on a refused check, or hold one the
// check could not read, and this fails.
test.each(["done", "missing", "unchecked", "refused"] as const)(
  "a vendor step its check reads %s is checked before its browser run begins",
  async (outcome) => {
    const { RestError } = await import("~/protocol/rest.ts");
    const checked = (
      mode?: "auto" | "guide",
      read?: "done" | "missing" | "unchecked",
    ): AssistantPlanCard => ({
      ...unstarted(),
      mode,
      steps: browserPlan.steps.map((s) =>
        s.id !== "reader"
          ? s
          : {
              ...s,
              watch: "check",
              ...(read && {
                state: read === "done" ? "done" : read === "missing" ? "failed" : s.state,
                check: { outcome: read, said: "", at: new Date().toISOString() },
              }),
            },
      ),
    });
    let now = checked();
    const order: string[] = [];
    call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
      order.push(route);
      if (route === "POST /assistant/cards/{id}/plan/mode") now = checked(body.mode);
      if (route === "POST /assistant/cards/{id}/plan/check") {
        if (outcome === "refused") {
          throw new RestError(
            409,
            { error: "plan_moved", message: "The plan moved on." },
            null,
            true,
          );
        }
        now = checked("auto", outcome);
      }
      return now;
    });
    const app = installDesktop(["browser.begin"], (m) => {
      order.push(m);
      return { scopeId: SCOPE };
    });
    const askInBrowser = vi.fn();
    try {
      draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
      await pressWay(AUTO_WAY);
      await waitFor(() => expect(order).toContain("POST /assistant/cards/{id}/plan/check"));
      if (outcome === "refused") {
        expect(
          await within(stepItem("Invite the company reader")).findByText(/The plan moved on/),
        ).toBeTruthy();
      }
      // JUDGED ONCE THE CHECK'S READING IS DRAWN, which the runner acts on: a
      // reading that moves the step waits out the phase on screen first, so
      // judged before it, nothing the drawn reading starts is seen at all.
      const drawn = { done: "done", missing: "failed" } as const;
      const reading = async () => {
        if (outcome === "done" || outcome === "missing") {
          const step = "Invite the company reader";
          await waitFor(() => expect(stateOfStep(step)).toBe(drawn[outcome]));
        }
        await act(async () => {});
      };
      if (outcome === "done" || outcome === "refused") {
        await reading();
        expect(app.invoke).not.toHaveBeenCalledWith("browser.begin", expect.anything());
        expect(askInBrowser).not.toHaveBeenCalled();
        return;
      }
      await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
      await reading();
      const checkAt = order.indexOf("POST /assistant/cards/{id}/plan/check");
      expect(order.indexOf("browser.begin")).toBeGreaterThan(checkAt);
      expect(order.filter((r) => r === "browser.begin")).toHaveLength(1);
      expect(order.filter((r) => r === "POST /assistant/cards/{id}/plan/check")).toHaveLength(1);
    } finally {
      removeDesktop();
    }
  },
);

// A CHECK INSIDE THE ENGINE'S GAP IS READ OFF THE PLAN, and only the engine's
// 429 says one ran ([RestError.unanswered]): after the engine's, the plan is
// read and the reading on it starts the run; a gateway's is said on the step
// as who answered, and the plan goes unread and no run starts. Mutation: read
// the plan after any 429, and the gateway's starts the run; after none, and
// the engine's starts nothing.
test.each(["engine", "gateway"] as const)(
  "a check the %s refuses 429 is read off the plan only where the engine wrote it",
  async (who) => {
    const { RestError } = await import("~/protocol/rest.ts");
    const checked = (mode?: "auto" | "guide", missing = false): AssistantPlanCard => ({
      ...unstarted(),
      mode,
      steps: browserPlan.steps.map((s) =>
        s.id !== "reader"
          ? s
          : {
              ...s,
              watch: "check",
              ...(missing && {
                state: "failed",
                check: { outcome: "missing", said: "", at: new Date().toISOString() },
              }),
            },
      ),
    });
    let now = checked();
    const order: string[] = [];
    call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
      order.push(route);
      if (route === "POST /assistant/cards/{id}/plan/mode") now = checked(body.mode);
      if (route === "POST /assistant/cards/{id}/plan/check") {
        // THE ENGINE'S CHECK WITHIN ITS GAP left its reading on the plan.
        if (who === "engine") now = checked("auto", true);
        throw new RestError(
          429,
          { error: "step_check_budget", message: "Checked a moment ago." },
          5,
          who === "engine",
        );
      }
      return now;
    });
    const app = installDesktop(["browser.begin"], (m) => {
      order.push(m);
      return { scopeId: SCOPE };
    });
    const askInBrowser = vi.fn();
    const check = "POST /assistant/cards/{id}/plan/check";
    const read = "GET /assistant/cards/{id}/plan";
    try {
      draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
      await pressWay(AUTO_WAY);
      await waitFor(() => expect(order).toContain(check));
      if (who === "engine") {
        await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
        const readAt = order.indexOf(read, order.indexOf(check));
        expect(readAt).toBeGreaterThan(order.indexOf(check));
        expect(order.indexOf("browser.begin")).toBeGreaterThan(readAt);
        return;
      }
      expect(
        await within(stepItem("Invite the company reader")).findByText(
          /Something in front of the engine answered 429\./,
        ),
      ).toBeTruthy();
      await act(async () => {});
      expect(order.indexOf(read, order.indexOf(check))).toBe(-1);
      expect(app.invoke).not.toHaveBeenCalledWith("browser.begin", expect.anything());
      expect(askInBrowser).not.toHaveBeenCalled();
    } finally {
      removeDesktop();
    }
  },
);

// A STEP MADE CURRENT AGAIN IS CHECKED AGAIN BEFORE ITS RUN: this view's
// check let the run start and the app's question was declined, then Ask
// Crewlet made the step current again, which clears its check, claim and run
// and holds it for a press. The plan read after says nothing of the declined
// question and offers Continue, whose press checks the step again before the
// app is asked: past the engine's gap that check reads the step, and inside
// it, which outlasts the reopen, its 429 finds no reading on the plan, so
// the run starts as on a check that could not read the step (ADR-0186).
// Mutation: keep this view's mark of its check past a plan drawn later that
// holds none, and this fails.
test.each(["past", "inside"] as const)(
  "a step made current again after its check is checked again before its run, %s the engine's gap",
  async (gap) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    let now: AssistantPlanCard = {
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      version: 1,
      steps: browserPlan.steps.map((s) =>
        s.id === "reader" ? { ...s, watch: "check" as const } : s,
      ),
    };
    const change = (f: (s: AssistantPlanStep) => AssistantPlanStep) => {
      now = {
        ...now,
        version: (now.version ?? 0) + 1,
        steps: now.steps.map((s) => (s.id === "reader" ? f(s) : s)),
      };
    };
    const check = "POST /assistant/cards/{id}/plan/check";
    let checkedAt = -Infinity;
    call.mockImplementation(
      async (route: string, body: { act?: AssistantPlanAct; round?: string; tab?: string }) => {
        if (route === check) {
          // WHEN THE STEP WAS LAST CHECKED outlasts the reopen.
          if (Date.now() - checkedAt < 10_000) {
            throw new RestError(
              429,
              { error: "step_check_budget", message: "Checked a moment ago." },
              8,
              true,
            );
          }
          checkedAt = Date.now();
          change((s) => ({
            ...s,
            state: "failed",
            check: { outcome: "missing", said: "", at: new Date().toISOString() },
          }));
        } else if (route === "POST /assistant/cards/{id}/plan/claim") {
          change((s) => ({
            ...s,
            claim: { act: body.act!, ...(body.round ? { round: body.round } : {}), tab: body.tab! },
          }));
        } else if (route === "POST /assistant/cards/{id}/plan/resume") {
          change(({ claim: _claim, awaits_press: _held, ...s }) => ({
            ...s,
            presses: (s.presses ?? 0) + 1,
          }));
        }
        return now;
      },
    );
    const desk = declinableDesktop(true);
    const checks = () => call.mock.calls.filter(([r]) => r === check).length;
    const step = () => stepItem("Invite the company reader");
    const declined = "You did not let Crewlet work in your browser, so nothing was started.";
    const press = (name: string) => fireEvent.click(within(step()).getByRole("button", { name }));
    try {
      drawOpen(now, true);
      await wait(700);
      expect(checks()).toBe(1);
      expect(within(step()).getByText(declined)).toBeTruthy();
      await wait(gap === "past" ? 60_000 : 1_000);
      // ASK CREWLET MAKES THE STEP CURRENT AGAIN, its check, run and claim cleared.
      change(({ check: _check, claim: _claim, run: _run, ...s }) => ({
        ...s,
        state: "next",
        awaits_press: true,
      }));
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
      expect(within(step()).queryByText(declined)).toBeNull();
      expect(within(step()).queryByRole("button", { name: "Try again" })).toBeNull();
      press("Continue");
      await wait(700);
      expect(checks()).toBe(2);
      expect(within(step()).queryByText("Checked a moment ago.")).toBeNull();
      expect(desk.pending).toHaveLength(1);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A PRESS WHOSE CHECK A REOPEN CLEARED IS SPENT, WHICHEVER WAS DRAWN FIRST:
// Continue on a held step checks it while an answer runs in the chat, so its
// run waits for that answer to end. In it Ask Crewlet makes the step before
// current again, which clears this step's check and holds both, its read
// drawn after the check's answer or before it; then that step is done again
// and this one checked in the chat, which lifts its hold. Once the answer
// ends the step waits for Continue, starting nothing, and Continue starts it
// (ADR-0186). Mutation: keep the press's ask past a reopen drawn after its
// check's answer, and the run starts with no press since the reopen.
test.each(["after", "before"] as const)(
  "a press whose check a reopen cleared starts no run, the reopen drawn %s the check's answer",
  async (order) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    let now: AssistantPlanCard = {
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      version: 1,
      steps: browserPlan.steps.map((s) =>
        s.id === "reader" ? { ...s, watch: "check" as const, awaits_press: true } : s,
      ),
    };
    const set = (moves: Record<string, (s: AssistantPlanStep) => AssistantPlanStep>) => {
      now = {
        ...now,
        version: (now.version ?? 0) + 1,
        steps: now.steps.map((s) => moves[s.id]?.(s) ?? s),
      };
    };
    const checkedNow = ({ awaits_press: _held, ...s }: AssistantPlanStep): AssistantPlanStep => ({
      ...s,
      state: "failed",
      check: { outcome: "missing", said: "", at: new Date().toISOString() },
    });
    const answered = gateOpen();
    let claims = 0;
    call.mockImplementation(
      async (route: string, body: { step?: string; act?: AssistantPlanAct; tab?: string }) => {
        const id = body?.step ?? "";
        if (route === "POST /assistant/cards/{id}/plan/check") {
          set({ [id]: checkedNow });
          const answer = now;
          if (order === "before") await answered.wait;
          return answer;
        }
        if (route === "POST /assistant/cards/{id}/plan/claim") {
          claims++;
          set({ [id]: (s) => ({ ...s, claim: { act: body.act!, tab: body.tab! } }) });
        } else if (route === "POST /assistant/cards/{id}/plan/resume") {
          set({
            [id]: ({ claim: _claim, awaits_press: _held, ...s }) => ({
              ...s,
              presses: (s.presses ?? 0) + 1,
            }),
          });
        }
        return now;
      },
    );
    let begins = 0;
    installDesktop(["browser.begin"], (method) => {
      if (method === "browser.begin") begins++;
      return new Promise(() => {});
    });
    const step = () => stepItem("Invite the company reader");
    const read = async () => {
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
    };
    try {
      holdAnswer(true);
      drawOpen(now, true);
      await wait(700);
      fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
      await wait(700);
      // THE MODEL'S REOPEN of the step before: both cleared and held.
      set({
        enabled: (s) => ({ ...s, state: "next", awaits_press: true }),
        reader: ({ check: _check, claim: _claim, run: _run, ...s }) => ({
          ...s,
          state: "waiting",
          awaits_press: true,
        }),
      });
      await read();
      await act(async () => answered.open());
      await wait(700);
      set({
        enabled: ({ awaits_press: _held, ...s }) => ({ ...s, state: "done" }),
        reader: (s) => ({ ...s, state: "next" }),
      });
      await read();
      // CHECKED IN THE CHAT, which lifts the step's hold.
      set({ reader: checkedNow });
      await read();
      holdAnswer(false);
      await wait(1_400);
      expect({ claims, begins }).toEqual({ claims: 0, begins: 0 });
      fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
      await wait(700);
      expect({ claims, begins }).toEqual({ claims: 1, begins: 1 });
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A STEP HELD AGAIN AFTER A PRESS ON IT WAITS FOR ANOTHER (ADR-0186): a
// press on a browser step (Continue on it held, in this view, its check
// recorded only after the hold, or asked in the chat, or Do it again on it
// done) whose run waits for an answer running in the chat; in that answer Ask
// Crewlet makes the step before current again, which holds both, and that
// step is done again. Once the answer ends the step waits for Continue,
// starting nothing, whether the press and the hold were drawn in one read or
// two, and Continue starts it. Mutation: let a press the hold outlived lift
// it, or place this view's press by no version, and the run starts.
test.each([
  "in this view",
  "in this view, checked after the hold",
  "in the chat, drawn with the hold",
  "in the chat, drawn before it",
  "with Do it again",
] as const)("a step held again after a press made %s waits for another", async (made) => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const again = made === "with Do it again";
  const checked = made === "in this view, checked after the hold";
  let now: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    version: 1,
    steps: browserPlan.steps.map((s) => {
      if (s.id !== "reader") return s;
      if (again) return { ...s, state: "done", reopenable: true };
      return checked
        ? { ...s, watch: "check" as const, awaits_press: true }
        : { ...s, awaits_press: true };
    }),
  };
  const set = (moves: Record<string, (s: AssistantPlanStep) => AssistantPlanStep>) => {
    now = {
      ...now,
      version: (now.version ?? 0) + 1,
      steps: now.steps.map((s) => moves[s.id]?.(s) ?? s),
    };
  };
  const pressed = ({ claim: _claim, awaits_press: _held, ...s }: AssistantPlanStep) => ({
    ...s,
    presses: (s.presses ?? 0) + 1,
  });
  // THE ENGINE RECORDS THE CHECK once the gate opens, which lifts the hold.
  const recorded = gateOpen();
  let claims = 0;
  call.mockImplementation(
    async (route: string, body: { step?: string; act?: AssistantPlanAct; tab?: string }) => {
      const id = body?.step ?? "";
      if (route === "POST /assistant/cards/{id}/plan/check") {
        await recorded.wait;
        set({
          [id]: ({ awaits_press: _held, ...s }) => ({
            ...s,
            state: "failed",
            check: { outcome: "missing", said: "", at: new Date().toISOString() },
          }),
        });
      } else if (route === "POST /assistant/cards/{id}/plan/claim") {
        claims++;
        set({ [id]: (s) => ({ ...s, claim: { act: body.act!, tab: body.tab! } }) });
      } else if (route === "POST /assistant/cards/{id}/plan/release") {
        set({ [id]: ({ claim: _claim, ...s }) => s });
      } else if (route === "POST /assistant/cards/{id}/plan/resume") {
        set({ [id]: pressed });
      } else if (route === "POST /assistant/cards/{id}/plan/reopen") {
        set({
          [id]: ({ check: _check, claim: _claim, run: _run, ...s }) => ({
            ...s,
            state: "next",
            reopenable: false,
          }),
        });
      }
      return now;
    },
  );
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> =>
    refusal("An answer is still running.", "assistant_turn_running"),
  );
  const step = () => stepItem("Invite the company reader");
  const read = async () => {
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
  };
  try {
    holdAnswer(true);
    drawOpen(now, true, { ...handlers(), askInBrowser } as typeof on);
    await wait(700);
    if (made === "in this view") {
      // TURNED AWAY for the answer running: its claim goes back.
      fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
      await wait(700);
      expect({ claims, begins: begins(), asked: askInBrowser.mock.calls.length }).toEqual({
        claims: 1,
        begins: 1,
        asked: 1,
      });
    } else if (checked) {
      // ITS CHECK IS OUT, recorded only after the hold.
      fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
      await wait(700);
      expect({ claims, begins: begins() }).toEqual({ claims: 0, begins: 0 });
    } else if (again) {
      const fold = within(step()).getByRole("button", { name: /Invite the company reader/ });
      if (fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
      fireEvent.click(within(step()).getByRole("button", { name: "Do it again" }));
      await wait(700);
      expect({ claims, begins: begins() }).toEqual({ claims: 0, begins: 0 });
    } else {
      set({ reader: pressed });
      if (made === "in the chat, drawn before it") await read();
    }
    // THE MODEL'S REOPEN of the step before: both made current again, and held.
    set({
      enabled: (s) => ({ ...s, state: "next", awaits_press: true }),
      reader: ({ check: _check, claim: _claim, run: _run, ...s }) => ({
        ...s,
        state: "waiting",
        awaits_press: true,
      }),
    });
    await read();
    await act(async () => recorded.open());
    await wait(700);
    set({
      enabled: ({ awaits_press: _held, ...s }) => ({ ...s, state: "done" }),
      reader: (s) => (checked ? s : { ...s, state: "next" }),
    });
    await read();
    const before = { claims, begins: begins() };
    holdAnswer(false);
    await wait(1_400);
    expect({ claims, begins: begins() }).toEqual(before);
    askInBrowser.mockResolvedValue(null);
    fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
    await wait(700);
    expect({ claims, begins: begins() }).toEqual({
      claims: before.claims + 1,
      begins: before.begins + 1,
    });
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS A HOLD SPENT TAKES NO RUN (ADR-0186): Continue on a held browser
// step, its check inside the engine's gap, is taken by the engine, but Ask
// Crewlet's reopen of the step before, which holds both and clears the
// step's check, is drawn before the press's answer, which it spends. Once the
// step before is done again and the gap is out, the step waits for Continue,
// drawing no run's page, and Continue checks it before the app is asked.
// Mutation: keep the run the spent press took, and the step draws its run's
// page and Continue asks the app with no check.
test("a press a hold spent before its answer came back takes no run, so Continue checks the step first", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const missing = () => ({ outcome: "missing" as const, said: "", at: new Date().toISOString() });
  let now: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    version: 1,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            watch: "check" as const,
            state: "failed" as const,
            check: missing(),
            awaits_press: true,
          }
        : s,
    ),
  };
  const set = (moves: Record<string, (s: AssistantPlanStep) => AssistantPlanStep>) => {
    now = {
      ...now,
      version: (now.version ?? 0) + 1,
      steps: now.steps.map((s) => moves[s.id]?.(s) ?? s),
    };
  };
  // A PRESS IS TAKEN AT ONCE and answered once `answered` opens; a check is
  // recorded once `recorded` opens; a claim of a held step is refused.
  const answered = gateOpen();
  const recorded = gateOpen();
  let checks = 0;
  let claims = 0;
  call.mockImplementation(
    async (route: string, body: { step?: string; act?: AssistantPlanAct; tab?: string }) => {
      const id = body?.step ?? "";
      if (route === "POST /assistant/cards/{id}/plan/check") {
        checks++;
        await recorded.wait;
        set({
          [id]: ({ awaits_press: _held, ...s }) => ({ ...s, state: "failed", check: missing() }),
        });
      } else if (route === "POST /assistant/cards/{id}/plan/claim") {
        claims++;
        if (now.steps.find((s) => s.id === id)?.awaits_press) {
          throw new LeaseError(409, { error: "invalid_input", message: "held" }, null, true);
        }
        set({ [id]: (s) => ({ ...s, claim: { act: body.act!, tab: body.tab! } }) });
      } else if (route === "POST /assistant/cards/{id}/plan/resume") {
        set({
          [id]: ({ claim: _claim, awaits_press: _held, ...s }) => ({
            ...s,
            presses: (s.presses ?? 0) + 1,
          }),
        });
        const answer = now;
        await answered.wait;
        return answer;
      }
      return now;
    },
  );
  const desk = declinableDesktop(false);
  const step = () => stepItem("Invite the company reader");
  const says = () => ({
    checks,
    claims,
    asked: desk.pending.length,
    page:
      within(step()).queryByRole("article", { name: "Play Console › Users and permissions" }) !==
      null,
  });
  const read = async () => {
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
  };
  try {
    drawOpen(now, true);
    await wait(700);
    fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
    await wait(0);
    // THE MODEL'S REOPEN of the step before, drawn while the press's answer is out.
    set({
      enabled: (s) => ({ ...s, state: "next", awaits_press: true }),
      reader: ({ check: _check, claim: _claim, run: _run, ...s }) => ({
        ...s,
        state: "waiting",
        awaits_press: true,
      }),
    });
    await read();
    await act(async () => answered.open());
    await wait(700);
    set({
      enabled: ({ awaits_press: _held, ...s }) => ({ ...s, state: "done" }),
      reader: (s) => ({ ...s, state: "next" }),
    });
    await read();
    await wait(11_000);
    expect(says()).toEqual({ checks: 0, claims: 0, asked: 0, page: false });
    fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
    await wait(700);
    expect(says()).toEqual({ checks: 1, claims: 0, asked: 0, page: false });
    await act(async () => recorded.open());
    await wait(700);
    expect(says()).toEqual({ checks: 1, claims: 1, asked: 1, page: true });
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** What the engine says of a check it cannot record now, naming no wait. */
const NO_CHECK = "This node cannot record a check now.";

// AN ACT'S REFUSAL IS SAID ONLY WHILE THAT ACT IS ITS STEP'S: this view's
// check before a run, refused with no wait, says why with Try again; once the
// plan the card reads finds the step on its way at the vendor (another tab's
// check), it is watched and says only that Crewlet checks again, through the
// watch's answered checks; and once the check is the step's act again, the
// old words are not said again. Mutation: read a refusal by its step whatever
// its act, or keep it past the step's act moving on, and this fails.
test("a check before a run refused says why only while that check is the step's act", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const reader = (patch: Partial<AssistantPlanStep>): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader" ? { ...s, watch: "check" as const, ...patch } : s,
    ),
  });
  let now = reader({});
  let checks = 0;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check" && ++checks === 1) {
      throw await engineRefusal(NO_CHECK);
    }
    return now;
  });
  const step = () => stepItem("Invite the company reader");
  const says = () => ({
    words: within(step()).queryByText(NO_CHECK) !== null,
    checksAgain: within(step()).queryByText(CHECKS_AGAIN) !== null,
    tryAgain: within(step()).queryByRole("button", { name: "Try again" }) !== null,
  });
  const focus = async () => {
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
  };
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    drawOpen(now, true);
    await wait(700);
    expect(checks).toBe(1);
    expect(says()).toEqual({ words: true, checksAgain: false, tryAgain: true });
    // ANOTHER TAB'S CHECK FOUND THE STEP ON ITS WAY at the vendor.
    now = reader({ check: { outcome: "pending", said: "", at: new Date().toISOString() } });
    await focus();
    expect(says()).toEqual({ words: false, checksAgain: true, tryAgain: false });
    const watched = checks;
    await wait(10_000);
    expect(checks).toBeGreaterThan(watched);
    expect(says()).toEqual({ words: false, checksAgain: true, tryAgain: false });
    // THE CHECK IS THE STEP'S ACT AGAIN, the reading on the plan a minute old.
    now = reader({
      state: "failed",
      check: { outcome: "missing", said: "", at: new Date(Date.now() - 60_000).toISOString() },
    });
    await focus();
    expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
    expect(says().words).toBe(false);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A CHECK'S REFUSAL ENDS THE SAME WHICHEVER CAME BACK FIRST, it or a later
// read that moved its step on: this view's check before a run, refused with
// no wait before or after the plan the card reads finds the step on its way
// at the vendor (another tab's check), says nothing while the step is
// watched, nor once the check is the step's act again, which then offers
// Continue. Mutation: keep a refusal whenever it comes back, or weigh it by
// when it came back, and the refusal after the read is said with Try again.
test.each(["before", "after"] as const)(
  "a check before a run refused %s a later read moved its step on ends saying nothing",
  async (order) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const reader = (patch: Partial<AssistantPlanStep>): AssistantPlanCard => ({
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      steps: browserPlan.steps.map((s) =>
        s.id === "reader" ? { ...s, watch: "check" as const, ...patch } : s,
      ),
    });
    let now = reader({});
    let checks = 0;
    let refuse: (err: unknown) => void = () => {};
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/check" && ++checks === 1) {
        if (order === "before") throw await engineRefusal(NO_CHECK);
        return new Promise((_, reject) => {
          refuse = reject;
        });
      }
      return now;
    });
    const step = () => stepItem("Invite the company reader");
    const says = () => ({
      words: within(step()).queryByText(NO_CHECK) !== null,
      checksAgain: within(step()).queryByText(CHECKS_AGAIN) !== null,
      tryAgain: within(step()).queryByRole("button", { name: "Try again" }) !== null,
      cont: within(step()).queryByRole("button", { name: "Continue" }) !== null,
    });
    const focus = async () => {
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
    };
    installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    try {
      drawOpen(now, true);
      await wait(700);
      expect(checks).toBe(1);
      // ANOTHER TAB'S CHECK FOUND THE STEP ON ITS WAY at the vendor: watched.
      now = reader({ check: { outcome: "pending", said: "", at: new Date().toISOString() } });
      await focus();
      await wait(10_000);
      expect(checks).toBeGreaterThan(2);
      const watched = { words: false, checksAgain: true, tryAgain: false, cont: false };
      expect(says()).toEqual(watched);
      // THIS VIEW'S CHECK IS REFUSED only now, where it was still out.
      refuse(await engineRefusal(NO_CHECK));
      await wait(700);
      expect(says()).toEqual(watched);
      // THE CHECK IS THE STEP'S ACT AGAIN, the reading on the plan a minute old.
      now = reader({
        state: "failed",
        check: { outcome: "missing", said: "", at: new Date(Date.now() - 60_000).toISOString() },
      });
      await focus();
      expect(says()).toEqual({ words: false, checksAgain: false, tryAgain: false, cont: true });
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A RUN'S CLAIM ON THE PLAN IS A CHECK THAT LET IT START, whichever view
// checked: once this view's own check before the run was refused, another
// tab's check and the run it claimed are read here as that run, within the
// check's gap and after it, so the step says another tab started it, with
// Continue, and nothing runs here or says this view's old refusal.
// Mutation: count only this view's check or the gap's reading, and after the
// gap the step offers its check again with the old words.
test.each(["within", "after"] as const)(
  "a run another tab claimed after a check is said started there, %s the check's gap",
  async (gap) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const reader = (patch: Partial<AssistantPlanStep>): AssistantPlanCard => ({
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      steps: browserPlan.steps.map((s) =>
        s.id === "reader" ? { ...s, watch: "check" as const, ...patch } : s,
      ),
    });
    let now = reader({});
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/check") throw await engineRefusal(NO_CHECK);
      return now;
    });
    const askInBrowser = vi.fn();
    const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    const step = () => stepItem("Invite the company reader");
    const taken =
      "Ask Crewlet started this step in another tab or window. Press Continue to start it here instead.";
    try {
      drawOpen(now, true, { ...handlers(), askInBrowser } as typeof on);
      await wait(700);
      expect(within(step()).getByText(NO_CHECK)).toBeTruthy();
      // ANOTHER TAB'S CHECK LEFT THE STEP TO DO, and its run claimed it.
      const ago = gap === "within" ? 0 : 60_000;
      now = claimedInOtherTab(
        reader({
          state: "failed",
          check: { outcome: "missing", said: "", at: new Date(Date.now() - ago).toISOString() },
        }),
        "reader",
        "browser",
      );
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
      expect(within(step()).getByText(taken)).toBeTruthy();
      expect(within(step()).getByRole("button", { name: "Continue" })).toBeTruthy();
      expect(within(step()).queryByRole("button", { name: "Try again" })).toBeNull();
      expect(within(step()).queryByText(NO_CHECK)).toBeNull();
      await wait(60_000);
      expect(within(step()).getByText(taken)).toBeTruthy();
      expect(app.invoke).not.toHaveBeenCalledWith("browser.begin", expect.anything());
      expect(askInBrowser).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// WALK ME THROUGH IT IS THE PERSON'S OWN HANDS: its press shows the guided
// steps at once, and nothing starts by itself. Mutation: run the plan
// whatever the mode, and the browser is asked.
test("Walk me through it shows the guided steps at once, and nothing runs by itself", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(GUIDE_WAY);
    const step = stepItem("Invite the company reader");
    expect(await within(step).findByRole("button", { name: "Check now" })).toBeTruthy();
    expect(call).toHaveBeenCalledWith(
      "POST /assistant/cards/{id}/plan/mode",
      expect.objectContaining({ mode: "guide" }),
      expect.anything(),
    );
    expect(screen.getByText("Recorded: Walk me through it")).toBeTruthy();
    await act(async () => {});
    expect(app.invoke).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// ONE CHOICE IN FLIGHT: the way pressed says it is busy and both hold still
// until the engine answers, so a second press sends nothing. Mutation: send a
// press made while one is in flight, and the route sees two.
test("a choice being recorded holds both ways still, and a second press sends nothing", async () => {
  const answers: (() => void)[] = [];
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) =>
    route === "POST /assistant/cards/{id}/plan/mode"
      ? new Promise<AssistantPlanCard>((resolve) => {
          answers.push(() => resolve({ ...unstarted(), mode: body.mode }));
        })
      : unstarted(),
  );
  installDesktop(["browser.begin"], () => new Promise(() => {}));
  try {
    draw(unstarted(), { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const choice = await screen.findByRole("group", { name: WAYS });
    const auto = within(choice).getByRole("button", { name: AUTO_WAY });
    const guide = within(choice).getByRole("button", { name: GUIDE_WAY });
    const modes = () =>
      call.mock.calls
        .filter(([route]) => route === "POST /assistant/cards/{id}/plan/mode")
        .map(([, body]) => (body as { mode: string }).mode);
    fireEvent.click(auto);
    expect(auto.getAttribute("aria-busy")).toBe("true");
    expect(guide.getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(guide);
    fireEvent.click(auto);
    expect(modes()).toEqual(["auto"]);
    await act(async () => answers[0]!());
    expect(await screen.findByText("Recorded: Let Ask Crewlet do it")).toBeTruthy();
    expect(modes()).toEqual(["auto"]);
  } finally {
    removeDesktop();
  }
});

// CHANGE REOPENS THE CHOICE, the recorded way drawn chosen; a press on that
// way changes nothing (no move, so no hold the engine keeps is lifted and no
// step is started again) and folds the choice back to its line, with focus on
// Change. Mutation: send the recorded way again, and the route sees it.
test("Change reopens the two ways, and the way already recorded sends nothing", async () => {
  const auto: AssistantPlanCard = { ...browserPlan, mode: "auto" };
  call.mockResolvedValue(auto);
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const modes = () =>
    call.mock.calls.filter(([route]) => route === "POST /assistant/cards/{id}/plan/mode");
  try {
    draw(auto, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const change = await screen.findByRole("button", { name: "Change how to do this" });
    expect(screen.getByText("Recorded: Let Ask Crewlet do it")).toBeTruthy();
    expect(screen.queryByRole("group", { name: WAYS })).toBeNull();
    change.focus();
    fireEvent.click(change);
    const choice = await screen.findByRole("group", { name: WAYS });
    const recorded = within(choice).getByRole("button", { name: AUTO_WAY });
    expect(recorded.getAttribute("aria-pressed")).toBe("true");
    expect(
      within(choice).getByRole("button", { name: GUIDE_WAY }).getAttribute("aria-pressed"),
    ).toBe("false");
    await waitFor(() => expect(document.activeElement).toBe(recorded));
    fireEvent.click(recorded);
    expect(await screen.findByText("Recorded: Let Ask Crewlet do it")).toBeTruthy();
    expect(screen.queryByRole("group", { name: WAYS })).toBeNull();
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: "Change how to do this" }),
      ),
    );
    await act(async () => {});
    expect(modes()).toHaveLength(0);
    expect(app.invoke).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// AN INTEGRATION'S OWN SENTENCES ARE ALL ON THE CARD, each on its own, whoever does the
// step, and where one page is not enough Crewlet's own is beside it. Mutation: draw the
// first sentence alone, or drop the button where the vendor's page is linked, and this
// fails.
test.each(["guide", "auto"] as const)(
  "a step shows every sentence of an integration's file, plan on %s",
  async (mode) => {
    const says = ["Open **Keys**.", "Press Generate.", "Download the file."];
    const moduled: AssistantPlanCard = {
      ...plan,
      mode,
      steps: plan.steps.map((s) => (s.id === "reader" ? { ...s, says, open: plan.open } : s)),
    };
    call.mockResolvedValue(moduled);
    draw(moduled);
    const step = stepItem("Invite the company reader");
    await waitFor(() =>
      expect(
        within(step)
          .getAllByRole("listitem")
          .map((li) => li.textContent),
      ).toEqual(says),
    );
    expect(within(step).getByRole("button", { name: `Open ${plan.open!.label}` })).toBeTruthy();
  },
);

// NO HELD-FILE NOTICE: the app saves a copy to Downloads as a file arrives and
// says so itself, so a step whose file the app holds, or let go to Downloads,
// says nothing of where it is and offers no copy. Mutation: draw the old
// notice or its copy button, and this fails.
test("a step whose downloaded file the app holds says nothing of where it is", async () => {
  const keyPlan: AssistantPlanCard = {
    ...plan,
    steps: plan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: "done" as const,
            browser: {
              sites: ["play.google.com"],
              url: users,
              upload: "api_key",
              field: "api_key",
            },
          }
        : s.id === "api_key"
          ? { ...s, state: "next" as const, open: plan.open }
          : s,
    ),
  };
  call.mockResolvedValue(keyPlan);
  installDesktop(["file.export", "file.get"]);
  routeFile(
    {
      kind: "google_play",
      field: "api_key",
      name: "key.json",
      plan: plan.plan_id,
      step: "api_key",
    },
    "{}",
  );
  try {
    draw(keyPlan);
    await waitFor(() => expect(call).toHaveBeenCalled());
    const step = stepItem("API key");
    const silent = () => {
      expect(within(step).queryByText(/held by the Crewlet app/)).toBeNull();
      expect(within(step).queryByText(/Downloads/)).toBeNull();
      expect(within(step).queryByRole("button", { name: /Save a copy/ })).toBeNull();
    };
    silent();
    act(() =>
      fileReleased({ fileId: "f-1", name: "key.json", reason: "downloads", savedAs: "key.json" }),
    );
    silent();
  } finally {
    removeDesktop();
  }
});

/** A goal plan whose browser step downloaded Growth's key for its identity step, current now. */
function keyPlanOf(mode: "auto" | "guide" | undefined): AssistantPlanCard {
  return {
    ...plan,
    source: "goal",
    kind: undefined,
    mode,
    steps: [
      {
        reopenable: true,
        id: "make-key",
        title: "Make a new team key at Apple",
        where: "App Store Connect",
        kind: "outside",
        state: "done",
        outside: { ...plan.steps[2]!.outside!, integration: "app_store_connect" },
        browser: {
          sites: ["appstoreconnect.apple.com"],
          url: users,
          upload: "hand-in",
          identity: {
            seat: "growth",
            agent: "Growth",
            lane: "app_store_connect",
            lane_name: "App Store Connect",
          },
        },
      },
      {
        reopenable: false,
        id: "hand-in",
        title: "Hand the key to Crewlet",
        where: "Crewlet",
        kind: "crewlet",
        state: "next",
        watch: "read",
        open: {
          label: "the agent's App Store Connect identity",
          screen: "integration-agent-action",
          href: "#/company/integrations/app_store_connect?tab=agents&seat=growth&do=identity",
        },
      },
    ],
  };
}

/** The engine for a key save: the access tab, a step-up asked `refusals` times, and the save. */
function keyEngine(refusals: number) {
  const posted: string[] = [];
  let refused = 0;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "GET" && path === "/setup/integrations/app_store_connect/access") {
        return engineJson(appStoreConnectIdentityAnswer("none"), 200);
      }
      if (method === "POST" && path === "/auth/step-up") {
        posted.push("step-up");
        return engineJson({ login: "ana" }, 200);
      }
      if (method === "POST" && path.endsWith("/access/seats/growth/app_store_connect/identity")) {
        posted.push(String(init?.body));
        if (refused < refusals) {
          refused++;
          return engineJson(
            { error: "step_up_required", message: "Confirm it’s you.", window: "step_up" },
            403,
          );
        }
        return engineJson(
          {
            verdict: { outcome: "works", summary: "Apple accepts Growth's own key." },
            access: appStoreConnectIdentityAnswer("ready"),
          },
          200,
        );
      }
      return engineJson({}, 200);
    }),
  );
  return { saves: () => posted.filter((p) => p !== "step-up"), posted };
}

/** The plan card beside the application's own step-up dialog. */
function drawWithStepUp(card: AssistantPlanCard, using: typeof on) {
  const own = event(card);
  return render(
    <Router>
      <Announcer label="Announcements" />
      <LayerHost>
        <StepUpHost />
        <CardBlock
          event={own}
          local={undefined}
          on={using}
          opened={false}
          plans={threadPlansOf([own], [])}
        />
      </LayerHost>
    </Router>,
  );
}

const REQUESTED = "Requested by Ask Crewlet to save the App Store Connect key for Growth";

// THE PLAN SAVES THE KEY ITSELF ON THE PERSON'S CHOICE (ADR-0186): the key the
// browser step downloaded is saved to the agent and lane the step names,
// through the identity sheet's own save, with no button to press; the step-up
// is the application's own dialog over everything, naming who asked, and the
// save goes through once confirmed, the app told the file was taken. Mutation:
// draw a Save the key button, ask the step-up in the step, or drop who asked,
// and this fails.
test("the plan saves the key itself once chosen, confirmed in the application's dialog naming who asked", async () => {
  let now = keyPlanOf(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(1);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    expect(within(dialog).getByText(REQUESTED)).toBeTruthy();
    expect(screen.queryByRole("form", { name: "Confirm it’s you" })).toBeNull();
    expect(screen.queryByRole("button", { name: /Save the key/ })).toBeNull();
    fireEvent.change(within(dialog).getByLabelText("Password"), { target: { value: "s3cret" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.posted[1]).toBe("step-up");
    expect(engine.saves()).toHaveLength(2);
    expect(engine.saves()[0]).toBe(engine.saves()[1]);
    expect(JSON.parse(engine.saves()[0]!)).toMatchObject({
      way: "handed_in",
      file_name: "AuthKey_TESTKEY001.p8",
      id: "TESTKEY001",
    });
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A CANCELLED CONFIRMATION LEAVES THE STEP WAITING WITH ONE WAY TO RETRY: the
// key is not saved, the step says why, nothing tries again by itself, and Try
// again saves it. Mutation: retry on its own, or offer no retry, and this fails.
test("a cancelled confirmation leaves the key step waiting with Try again", async () => {
  let now = keyPlanOf(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(2);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    const step = stepItem("Hand the key to Crewlet");
    expect(
      await within(step).findByText("You did not confirm it’s you, so the key was not saved."),
    ).toBeTruthy();
    await act(async () => {});
    expect(engine.saves()).toHaveLength(1);
    expect(screen.queryByRole("dialog")).toBeNull();
    // ONE QUIET WAY OUT after a refusal, never a second primary button.
    expect(within(step).getAllByRole("button")).toHaveLength(1);
    expect(within(step).getByRole("button", { name: "Try again" }).className).toMatch(
      /crewlet-btn--secondary/,
    );
    fireEvent.click(within(step).getByRole("button", { name: "Try again" }));
    const again = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    fireEvent.change(within(again).getByLabelText("Password"), { target: { value: "s3cret" } });
    fireEvent.click(within(again).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(3);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A STEP-UP IS ONLY EVER THE ENGINE'S TO ASK ([RestError.unanswered]): a
// gateway's 403 naming the code asks for no confirmation, so the key step
// says who answered, never that the person declined one. Mutation: read the
// code whoever wrote it, and the step says the person did not confirm.
test("a gateway's step-up code asks nothing, and the key step says who answered", async () => {
  let now = keyPlanOf(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "POST" && path.endsWith("/identity")) {
        // A GATEWAY'S, without the engine's mark.
        return new Response(
          JSON.stringify({ error: "step_up_required", message: "Confirm it’s you." }),
          { status: 403, headers: { "Content-Type": "application/json" } },
        );
      }
      return engineJson(path.endsWith("/access") ? appStoreConnectIdentityAnswer("none") : {}, 200);
    }),
  );
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    const step = stepItem("Hand the key to Crewlet");
    expect(
      await within(step).findByText("Something in front of the engine answered 403."),
    ).toBeTruthy();
    expect(within(step).queryByText(/You did not confirm/)).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** The person's own buttons on a key step: its identity's Open and their word that it is done. */
function manualButtons(step: HTMLElement): HTMLElement[] {
  return [
    ...within(step).queryAllByRole("button", { name: /Open the agent's App Store Connect/ }),
    ...within(step).queryAllByRole("button", { name: /I've done it/ }),
  ];
}

// A KEY STEP THE PLAN WORKS IS THE RUNNER'S FROM THE CHOICE TO ITS DONE: while
// the key is saved, and once it is saved until the plan reads the step done,
// the step says what the runner does and offers none of the person's own
// buttons. Mutation: let the step fall back to the person's once its key is
// handed over, and Open and I've done it show while the plan is read again.
test("a key step the plan saves shows its own line and none of the person's buttons until the plan reads it done", async () => {
  let now = keyPlanOf(undefined);
  let chosen = false;
  const reads: (() => void)[] = [];
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") {
      chosen = true;
      now = keyPlanOf(body.mode);
      return now;
    }
    // THE PLAN IS READ AGAIN ONLY WHEN THE SUITE SAYS, after the choice.
    if (chosen && route === "GET /assistant/cards/{id}/plan") {
      return new Promise<AssistantPlanCard>((resolve) => reads.push(() => resolve(now)));
    }
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    expect(
      await within(stepItem("Hand the key to Crewlet")).findByText("Saving the key to Growth…"),
    ).toBeTruthy();
    expect(manualButtons(stepItem("Hand the key to Crewlet"))).toEqual([]);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(1);
    // SAVED, AND THE PLAN NOT READ AGAIN YET: still the runner's line.
    await act(async () => {});
    const step = stepItem("Hand the key to Crewlet");
    expect(within(step).getByText("Saving the key to Growth…")).toBeTruthy();
    expect(manualButtons(step)).toEqual([]);
    // THE PLAN READS IT DONE.
    now = {
      ...keyPlanOf("auto"),
      steps: keyPlanOf("auto").steps.map((s) => ({ ...s, state: "done" as const })),
    };
    await act(async () => {
      for (const read of reads.splice(0)) read();
    });
    expect(await screen.findByText("Every step is done")).toBeTruthy();
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// THE PLAN DECIDES A KEY STEP IS THE PERSON'S ONLY ONCE IT KNOWS: while the
// app has not said what it holds the step says the runner looks for the key;
// once it said it holds none, the step says why in one line with one quiet
// way out, its identity's Open, and never the person's I've done it. Walk me
// through it keeps the person's buttons. Mutation: decide before the app's
// list answered, or draw the person's two buttons on a running plan, and this
// fails.
test("a key step with no key held waits for the app's list, then says why with one quiet way out", async () => {
  const { readHeld } = await import("~/lib/desktop/handoff.ts");
  let now = keyPlanOf("auto");
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  let listed: (files: { files: never[] }) => void = () => {};
  installDesktop(["browser.begin", "file.taken", "file.get", "file.list"], (m) =>
    m === "file.list"
      ? new Promise((resolve) => {
          listed = resolve;
        })
      : {},
  );
  const ui = await import("@crewlethq/ui");
  const said: string[] = [];
  vi.spyOn(ui, "announce").mockImplementation((text: string) => void said.push(text));
  try {
    // THE FRAME ASKS THE APP WHAT IT HOLDS as it starts.
    const asked = readHeld();
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    const step = await waitFor(() => stepItem("Hand the key to Crewlet"));
    expect(await within(step).findByText("Looking for the key in the Crewlet app…")).toBeTruthy();
    expect(manualButtons(step)).toEqual([]);
    expect(said.filter((s) => s === "Looking for the key in the Crewlet app…")).toHaveLength(1);
    await act(async () => {
      listed({ files: [] });
      await asked;
    });
    const missing = stepItem("Hand the key to Crewlet");
    expect(
      await within(missing).findByText(
        "The Crewlet app holds no key from the browser step, so add the key on the agent's identity.",
      ),
    ).toBeTruthy();
    const buttons = within(missing).getAllByRole("button");
    expect(buttons).toHaveLength(1);
    expect(buttons[0]!.textContent).toBe("Open the agent's App Store Connect identity");
    expect(buttons[0]!.className).toMatch(/ghost/);
    // WALK ME THROUGH IT KEEPS THE PERSON'S BUTTONS.
    await switchTo(GUIDE_WAY);
    const guided = stepItem("Hand the key to Crewlet");
    expect(await within(guided).findByRole("button", { name: "Check now" })).toBeTruthy();
    expect(
      within(guided).getByRole("button", { name: /Open the agent's App Store Connect/ }),
    ).toBeTruthy();
  } finally {
    vi.restoreAllMocks();
    removeDesktop();
  }
});

// THE MODEL NEVER SAVES A KEY: only the person's own press in this page view
// arms the plan, so a card drawn on a plan already running (a reload) saves
// nothing and offers Continue; and once the key is saved and its step done,
// a turn that makes the step current again with a new key held waits for
// that press too. Mutation: arm the runner on a plan read, or run a step this
// view saw done again, and a key is saved with no press of the person's.
test("a key step waits for Continue on a plan drawn running, and again when a turn reopens it", async () => {
  let now = keyPlanOf("auto");
  call.mockImplementation(async () => now);
  const app = installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    const step = await waitFor(() => stepItem("Hand the key to Crewlet"));
    const resume = await within(step).findByRole("button", { name: "Continue" });
    expect(resume.className).toMatch(/crewlet-btn--primary/);
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
    fireEvent.click(resume);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(1);

    // THE KEY IS SAVED and its step done.
    const k = keyPlanOf("auto");
    now = {
      ...k,
      steps: [k.steps[0]!, { ...k.steps[1]!, state: "done" as const }],
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    // SEEN DONE IN THIS VIEW, as drawn once the phase before it was on
    // screen long enough to read: told again before that, the turn's answer
    // took the done one's place, and the view never saw the step done.
    await waitFor(() => expect(stateOfStep("Hand the key to Crewlet")).toBe("done"));
    // A TURN MAKES THE STEP CURRENT AGAIN, with a new key held: nothing saves it.
    routeFile(
      {
        fileId: "f-2",
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    now = keyPlanOf("auto");
    await act(async () => {
      for (const told of turnDone) told();
    });
    expect(
      await within(stepItem("Hand the key to Crewlet")).findByRole("button", { name: "Continue" }),
    ).toBeTruthy();
    await act(async () => {});
    expect(engine.saves()).toHaveLength(1);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A PRESS BEFORE WALK ME THROUGH IT SAVES NO LATER KEY: the person chose Let
// Ask Crewlet do it here, then Walk me through it, and the plan was chosen to
// run again elsewhere (the chat); the key step that comes current then waits
// for their Continue here. Mutation: keep this view's press once it sees the
// plan walked through, and the key is saved with no press since.
test("a press made before Walk me through it saves no key once the plan runs again from elsewhere", async () => {
  const browsing = (mode?: "auto" | "guide"): AssistantPlanCard => {
    const k = keyPlanOf(mode);
    return {
      ...k,
      steps: [
        { ...k.steps[0]!, state: "next" as const },
        { ...k.steps[1]!, state: "waiting" as const },
      ],
    };
  };
  let now = browsing(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = browsing(body.mode);
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"]);
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    await switchTo(GUIDE_WAY);
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith(
        "POST /assistant/cards/{id}/plan/mode",
        expect.objectContaining({ mode: "guide" }),
        expect.anything(),
      ),
    );
    // CHOSEN AGAIN ELSEWHERE, the browser step done and its key held.
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    now = { ...keyPlanOf("auto"), proceeded: plan.revision };
    await act(async () => {
      for (const told of turnDone) told();
    });
    const resume = await within(stepItem("Hand the key to Crewlet")).findByRole("button", {
      name: "Continue",
    });
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
    fireEvent.click(resume);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(1);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** What the model could read: every request to the assistant's routes and every question asked. */
function modelSide(using: Record<string, unknown>): string {
  const asked = Object.values(using)
    .filter((f): f is ReturnType<typeof vi.fn> => vi.isMockFunction(f))
    .flatMap((f) => f.mock.calls);
  return JSON.stringify([call.mock.calls, asked]);
}

// A REVISION AFTER THE CHOICE HOLDS THE KEY STEP IT CHANGED: the person chose
// the plan as it stood, so a key step that a revision written after outside
// text changed later says why it waits, saves nothing until their Continue,
// which tells the engine first, and the key reaches no request of the
// model's. Mutation: let the choice cover a later revision's change, and the
// key is saved with no press.
test("a key step a revision written after outside text changed after the choice waits for Continue", async () => {
  const card = (rev: 1 | 2, mode?: "auto" | "guide", held = true): AssistantPlanCard => {
    const p = { ...keyPlanOf(mode), taint: "web_page" as const };
    if (rev === 1) {
      return {
        ...p,
        steps: [
          { ...p.steps[0]!, state: "next" as const },
          { ...p.steps[1]!, state: "waiting" as const },
        ],
      };
    }
    return {
      ...p,
      revision: 2,
      proceeded: 1,
      revised: { edited: ["hand-in"], reason: "the key goes to a new sheet" },
      steps: [
        {
          ...p.steps[0]!,
          run: { turn_id: "t", outcome: "done" as const, said: "Made.", at: "", attempt: 1 },
        },
        { ...p.steps[1]!, title: "Hand the new key to Crewlet", awaits_press: held },
      ],
    };
  };
  let now = card(1);
  const order: string[] = [];
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = card(1, body.mode);
    if (route === "POST /assistant/cards/{id}/plan/resume") {
      order.push("resume");
      now = card(2, "auto", false);
    }
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m) =>
    m === "browser.begin" ? { scopeId: SCOPE } : { taken: true },
  );
  const engine = keyEngine(0);
  const using = { ...handlers(), askInBrowser: vi.fn(), askForPlan: vi.fn() };
  try {
    drawWithStepUp(now, using as typeof on);
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(using.askInBrowser).toHaveBeenCalledOnce());
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    now = card(2, "auto");
    await act(async () => {
      for (const told of turnDone) told();
    });
    // THE REVISION IS DRAWN ONCE THE PHASE BEFORE IT WAS READ.
    const step = await waitFor(() => stepItem("Hand the new key to Crewlet"));
    // WHY IT WAITS, in the revision's own reason.
    expect(
      await within(step).findByText(
        "Ask Crewlet changed this step after the key goes to a new sheet.",
      ),
    ).toBeTruthy();
    expect(
      within(step).getByText("The key is saved to Growth only when you press Continue."),
    ).toBeTruthy();
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
    fireEvent.click(within(step).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(order).toEqual(["resume"]);
    expect(engine.saves()).toHaveLength(1);
    expect(modelSide(using)).not.toContain("BEGIN PRIVATE KEY");
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A REFUSED BROWSER STEP PARKS WITH ONE WAY TO RETRY: the app's question
// declined starts nothing, nothing asks again by itself, and Try again asks
// the app again from its own press. Mutation: ask again on its own, and the
// app is asked in a loop.
test("a browser step the person declined in the app waits with Try again", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  let answer: () => Promise<unknown> = async () => {
    throw { name: "CrewletDesktopError", code: "denied", message: "No." };
  };
  const app = installDesktop(["browser.begin"], () => answer());
  const askInBrowser = vi.fn();
  try {
    draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
    await pressWay(AUTO_WAY);
    const step = stepItem("Invite the company reader");
    expect(
      await within(step).findByText(
        "You did not let Crewlet work in your browser, so nothing was started.",
      ),
    ).toBeTruthy();
    await act(async () => {});
    expect(app.invoke).toHaveBeenCalledTimes(1);
    expect(askInBrowser).not.toHaveBeenCalled();
    answer = async () => ({ scopeId: SCOPE });
    fireEvent.click(within(step).getByRole("button", { name: "Try again" }));
    expect(app.invoke).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
  } finally {
    removeDesktop();
  }
});

// A PRESS'S OWN QUESTION REFUSED IS SAID, WHICHEVER CAME BACK FIRST: Try
// again on a browser step asks the app at the press, and the app's refusal
// that comes back before the engine took the press is said with Try again
// once it did. Mutation: forget every refusal of the step at the press's ask
// or its claim, and the app's words are gone.
test("a browser step's question refused before the engine took the press says why", async () => {
  let now = unstarted();
  let taken = () => {};
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    if (route === "POST /assistant/cards/{id}/plan/resume") {
      await new Promise<void>((resolve) => (taken = resolve));
    }
    return now;
  });
  let answer: () => Promise<unknown> = async () => {
    throw { name: "CrewletDesktopError", code: "denied", message: "No." };
  };
  const app = installDesktop(["browser.begin"], () => answer());
  const askInBrowser = vi.fn();
  const failed = "The app could not open its browser for this step.";
  try {
    draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
    await pressWay(AUTO_WAY);
    const step = stepItem("Invite the company reader");
    expect(
      await within(step).findByText(
        "You did not let Crewlet work in your browser, so nothing was started.",
      ),
    ).toBeTruthy();
    answer = async () => {
      throw { name: "CrewletDesktopError", code: "failed", message: "No browser." };
    };
    fireEvent.click(within(step).getByRole("button", { name: "Try again" }));
    expect(await within(step).findByText(failed)).toBeTruthy();
    await act(async () => taken());
    await waitFor(() =>
      expect(
        within(step).getByRole("button", { name: "Try again" }).getAttribute("aria-busy"),
      ).toBeNull(),
    );
    expect(within(step).getByText(failed)).toBeTruthy();
    expect(app.invoke).toHaveBeenCalledTimes(2);
    expect(askInBrowser).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// AN APP'S QUESTION DECLINED ENDS THE SAME WHICHEVER CAME BACK FIRST, it or a
// later read that moved its step on: a browser step's question declined in
// the app before or after the plan the card reads finds the step done
// (another tab ran it) is not said once Ask Crewlet makes the step current
// again, which then waits for Continue and asks the app nothing. Mutation:
// keep a refusal whenever it comes back, or weigh it by when it came back,
// and the question declined after the read is said again with Try again.
test.each(["before", "after"] as const)(
  "a browser step's question declined %s a later read moved it on is not said once it comes back",
  async (order) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const reader = (patch: Partial<AssistantPlanStep>): AssistantPlanCard => ({
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      steps: browserPlan.steps.map((s) => (s.id === "reader" ? { ...s, ...patch } : s)),
    });
    let now = reader({});
    call.mockImplementation(async () => now);
    let decline = () => {};
    const app = installDesktop(["browser.begin"], (method) =>
      method === "browser.begin"
        ? new Promise((_, reject) => {
            decline = () => reject({ name: "CrewletDesktopError", code: "denied", message: "No." });
          })
        : {},
    );
    const declined = "You did not let Crewlet work in your browser, so nothing was started.";
    const focus = async () => {
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
    };
    try {
      drawOpen(now, true);
      await wait(700);
      const asks = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
      expect(asks()).toBe(1);
      if (order === "before") {
        decline();
        await wait(700);
        expect(screen.getByText(declined)).toBeTruthy();
      }
      // ANOTHER TAB RAN THE STEP, and the plan the card reads holds it done.
      now = reader({
        state: "done",
        run: { turn_id: "t-other", outcome: "done", said: "Invited.", at: "", attempt: 1 },
      });
      await focus();
      if (order === "after") {
        decline();
        await wait(700);
      }
      expect(screen.queryByText(declined)).toBeNull();
      // ASK CREWLET MAKES THE STEP CURRENT AGAIN, held for the person's press.
      now = reader({ awaits_press: true });
      await focus();
      const step = stepItem("Invite the company reader");
      expect(within(step).queryByText(declined)).toBeNull();
      expect(within(step).queryByRole("button", { name: "Try again" })).toBeNull();
      expect(within(step).getByRole("button", { name: "Continue" })).toBeTruthy();
      expect(asks()).toBe(1);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A PRESS ON A STEP'S RUN KEEPS THE RUN ITS ACT until this view's claim of it
// is read, though the press clears the run's claim and the check before it
// was made past the engine's gap: Try again on a vendor step whose question
// in the app was declined, held for the press or not, and Continue on a run
// another tab took, ask the app again and check nothing more, and the
// question declined again says why with Try again, the plan read before that
// or not; a read after that claim then says where the step stands, so a press
// made elsewhere has it checked again before its run. Mutation: let the run
// go as the act before its claim is read, or keep it so past that read, and
// this fails.
test.each([
  ["held for the press", "with nothing read before"],
  ["not held", "with the plan read before"],
  ["not held", "with nothing read before"],
  ["taken by another tab", "with nothing read before"],
] as const)(
  "a press on a step's run %s says why its question was declined again, %s",
  async (how, between) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const elsewhere = how === "taken by another tab";
    const minuteAgo = () => new Date(Date.now() - 60_000).toISOString();
    // THE ENGINE AS internal/assistant KEEPS A PLAN: every move counts its
    // version, a check stamps the step, a claim is recorded, and a press
    // clears the step's claim and its hold and counts itself.
    let now: AssistantPlanCard = {
      ...browserPlan,
      mode: "auto",
      proceeded: 1,
      version: 1,
      steps: browserPlan.steps.map((s) =>
        s.id !== "reader"
          ? s
          : {
              ...s,
              watch: "check" as const,
              ...(elsewhere
                ? {
                    state: "failed" as const,
                    check: { outcome: "missing" as const, said: "", at: minuteAgo() },
                    claim: { act: "browser" as const, tab: OTHER_TAB },
                  }
                : {}),
            },
      ),
    };
    const move = (change: (s: AssistantPlanStep) => AssistantPlanStep) => {
      now = {
        ...now,
        version: (now.version ?? 0) + 1,
        steps: now.steps.map((s) => (s.id === "reader" ? change(s) : s)),
      };
    };
    let checks = 0;
    call.mockImplementation(
      async (route: string, body: { act?: AssistantPlanAct; tab?: string }) => {
        if (route === "POST /assistant/cards/{id}/plan/check") {
          checks++;
          const at = new Date().toISOString();
          move((s) => ({ ...s, state: "failed", check: { outcome: "missing", said: "", at } }));
        } else if (route === "POST /assistant/cards/{id}/plan/claim") {
          move((s) => ({ ...s, claim: { act: body.act!, tab: body.tab! } }));
        } else if (route === "POST /assistant/cards/{id}/plan/resume") {
          move(({ claim: _claim, awaits_press: _held, ...s }) => ({
            ...s,
            presses: (s.presses ?? 0) + 1,
          }));
        }
        return now;
      },
    );
    const denied = { name: "CrewletDesktopError", code: "denied", message: "No." };
    let begins = 0;
    let decline = () => {};
    installDesktop(["browser.begin"], (method) => {
      if (method !== "browser.begin") return {};
      if (++begins === 1 && !elsewhere) return Promise.reject(denied);
      return new Promise((_, reject) => {
        decline = () => reject(denied);
      });
    });
    const declined = "You did not let Crewlet work in your browser, so nothing was started.";
    const says = () => {
      const step = stepItem("Invite the company reader");
      return {
        begins,
        checks,
        words: within(step).queryByText(declined) !== null,
        tryAgain: within(step).queryByRole("button", { name: "Try again" }) !== null,
        cont: within(step).queryByRole("button", { name: "Continue" }) !== null,
      };
    };
    const focus = async () => {
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
    };
    try {
      drawOpen(now, true);
      await wait(700);
      // THE FIRST QUESTION DECLINED, where this view checked and claimed the
      // run; a minute later its check is past the engine's gap.
      const first = elsewhere
        ? { begins: 0, checks: 0, words: false, tryAgain: false, cont: true }
        : { begins: 1, checks: 1, words: true, tryAgain: true, cont: false };
      expect(says()).toEqual(first);
      await wait(60_000);
      if (how === "held for the press") {
        move((s) => ({ ...s, awaits_press: true }));
        await focus();
      }
      const press = elsewhere ? "Continue" : "Try again";
      fireEvent.click(
        within(stepItem("Invite the company reader")).getByRole("button", { name: press }),
      );
      await wait(700);
      if (between === "with the plan read before") await focus();
      act(() => decline());
      await wait(700);
      const again = { begins: first.begins + 1, checks: first.checks };
      expect(says()).toEqual({ ...again, words: true, tryAgain: true, cont: false });
      await wait(30_000);
      expect(says()).toEqual({ ...again, words: true, tryAgain: true, cont: false });
      // ANOTHER TAB'S TRY AGAIN, which clears the run's claim: this view checks first.
      move(({ claim: _claim, ...s }) => ({ ...s, presses: (s.presses ?? 0) + 1 }));
      await focus();
      expect(says().checks).toBe(again.checks + 1);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A PRESS ON A HELD STEP'S RUN TAKES NOTHING FOR A CARD CLOSED before the
// engine took it, since the app is asked only once it has: Continue on a held
// run another tab took, pressed as Ask Crewlet closes, leaves the run to the
// plan as read once it is opened again, which goes on from the press by
// checking the step first, the check past the engine's gap, and asks the app
// nothing while that check is out. Mutation: keep the run the press took past
// its card, and this fails.
test("a press on a step's run whose card closed before the engine took it leaves the run to the plan", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  let now: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    version: 1,
    steps: browserPlan.steps.map((s) =>
      s.id !== "reader"
        ? s
        : {
            ...s,
            watch: "check" as const,
            state: "failed" as const,
            check: {
              outcome: "missing" as const,
              said: "",
              at: new Date(Date.now() - 60_000).toISOString(),
            },
            claim: { act: "browser" as const, tab: OTHER_TAB },
            awaits_press: true,
          },
    ),
  };
  let checks = 0;
  let begins = 0;
  let answered = () => {};
  let holdPress = true;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check") {
      checks++;
      // OUT FOR GOOD: what the press did first is all this case reads.
      return new Promise(() => {});
    }
    if (route === "POST /assistant/cards/{id}/plan/resume") {
      now = {
        ...now,
        version: (now.version ?? 0) + 1,
        steps: now.steps.map(({ claim: _claim, awaits_press: _held, ...s }) =>
          s.id === "reader" ? { ...s, presses: (s.presses ?? 0) + 1 } : s,
        ),
      };
      if (holdPress) {
        holdPress = false;
        await new Promise<void>((resolve) => {
          answered = resolve;
        });
      }
    }
    return now;
  });
  installDesktop(["browser.begin"], (method) => {
    if (method === "browser.begin") begins++;
    return new Promise(() => {});
  });
  const press = () =>
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Continue" }),
    );
  try {
    drawOpen(now, true);
    await wait(700);
    press();
    await wait(0);
    // ASK CREWLET CLOSES before the engine takes the press.
    cleanup();
    await act(async () => answered());
    drawOpen(now, true);
    await wait(700);
    expect({ checks, begins }).toEqual({ checks: 1, begins: 0 });
    expect(
      within(stepItem("Invite the company reader")).queryByRole("button", { name: "Continue" }),
    ).toBeNull();
    await wait(30_000);
    expect({ checks, begins }).toEqual({ checks: 1, begins: 0 });
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS MADE AS ASK CREWLET CLOSES IS WORKED ONCE IT OPENS AGAIN (ADR-0186):
// Try again on a step whose check before its run was refused, or Continue on
// one Ask Crewlet held, is pressed and the card closes before the engine's
// answer comes back. The engine took the press, so the card drawn next works
// it as the press asked: the step is checked once more, its refusal's words
// gone, and its run claimed and the app asked, once, through a read and after.
// Mutation: ask for nothing at a press whose card closed, and the step waits
// for that press again.
test.each([
  ["Try again", "whose check was refused"],
  ["Continue", "Ask Crewlet held"],
] as const)(
  "%s on a step %s, pressed as Ask Crewlet closes, is worked once it opens again",
  async (label, how) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const engine = claimingEngine();
    const held = how === "Ask Crewlet held";
    if (held) engine.change((s) => ({ ...s, awaits_press: true }));
    // THE FIRST CHECK IS REFUSED once `refused` opens, and the press's answer
    // comes back once `answered` does.
    const refused = gateOpen();
    if (!held) {
      engine.checkGates.set(
        1,
        refused.wait.then(() =>
          Promise.reject(
            new LeaseError(503, { error: "unavailable", message: NO_CHECK }, null, true),
          ),
        ),
      );
    }
    const answered = gateOpen();
    engine.pressGates.set(1, answered.wait);
    const desk = declinableDesktop(false);
    const says = () => {
      const step = stepItem("Invite the company reader");
      return {
        checks: engine.says().checks,
        claims: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim")
          .length,
        asked: desk.pending.length,
        said: within(step).queryByText(NO_CHECK) !== null,
        press: within(step).queryByRole("button", { name: label }) !== null,
      };
    };
    try {
      drawOpen(engine.now(), true);
      await wait(700);
      await act(async () => refused.open());
      await wait(700);
      const before = held ? 0 : 1;
      expect(says()).toEqual({ checks: before, claims: 0, asked: 0, said: !held, press: true });
      fireEvent.click(
        within(stepItem("Invite the company reader")).getByRole("button", { name: label }),
      );
      await wait(0);
      // ASK CREWLET CLOSES before the engine's answer to the press comes back.
      cleanup();
      await act(async () => answered.open());
      drawOpen(engine.now(), true);
      await wait(700);
      const goes = { checks: before + 1, claims: 1, asked: 1, said: false, press: false };
      expect(says()).toEqual(goes);
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(30_000);
      expect(says()).toEqual(goes);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A CHANGE'S OWN PRESS MADE AS ASK CREWLET CLOSES IS WORKED ONCE IT OPENS
// AGAIN (ADR-0186): Prepare, or a setup's Do it, on a change step held for
// the person's press (a revision changed it after their choice, or Ask
// Crewlet made it current again) is pressed and the card closes before the
// engine's answer comes back. The engine took the press, so the card drawn
// next takes the change up, claiming it and asking Ask Crewlet once, through
// a read and after; the closed card takes nothing. Mutation: arm nothing at a
// change's press whose card closed, and the step waits for that press again.
test.each([
  ["Prepare", "a revision changed"],
  ["Prepare", "Ask Crewlet made current again"],
  ["Do it", "a revision changed"],
] as const)(
  "%s on a change step %s, pressed as Ask Crewlet closes, is worked once it opens again",
  async (label, how) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const change = changeUnderWay(label === "Prepare");
    const revised = how === "a revision changed";
    const engine = leaseEngine(
      revised
        ? change.held({ revision: 2, revised: { edited: [change.id], reason: "another value" } })
        : change.moved({ state: "done" }),
    );
    // THE PRESS IS TAKEN AT ONCE, and its answer comes back once `answered` opens.
    const answered = gateOpen();
    const engineCall = call.getMockImplementation()!;
    call.mockImplementation(async (route: string, ...rest: unknown[]) => {
      const answer = await engineCall(route, ...rest);
      if (route === "POST /assistant/cards/{id}/plan/resume") await answered.wait;
      return answer;
    });
    installDesktop(["browser.begin"]);
    const using = { ...handlers(), askInBrowser: vi.fn() };
    const says = () => ({
      resumes: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/resume")
        .length,
      claims: engine.claims().map((c) => c.act),
      asked: using.askForPlan.mock.calls,
    });
    try {
      drawOpen(engine.now(), true, using as typeof on);
      await wait(700);
      if (!revised) {
        // ASK CREWLET'S REOPEN of the step drawn done here: current again, and held.
        engine.set(change.held({ version: 2 }));
        act(() => void window.dispatchEvent(new Event("focus")));
        await wait(700);
      }
      expect(says()).toEqual({ resumes: 0, claims: [], asked: [] });
      fireEvent.click(within(stepItem(change.title)).getByRole("button", { name: label }));
      await wait(0);
      // ASK CREWLET CLOSES before the engine's answer to the press comes back.
      cleanup();
      await act(async () => answered.open());
      expect(says()).toEqual({ resumes: 1, claims: [], asked: [] });
      drawOpen(engine.now(), true, using as typeof on);
      await wait(700);
      const goes = {
        resumes: 1,
        claims: [change.act],
        asked: [[...asks(plan, change.id, change.act)]],
      };
      expect(says()).toEqual(goes);
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(30_000);
      expect(says()).toEqual(goes);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A HELD CHANGE'S OWN PRESS TAKES ITS ACT AS CONTINUE DOES (ADR-0186):
// Prepare, or a setup's Do it, on the change step under way that Ask Crewlet
// held (its reopen of a step before holds every step from there on) claims
// the act for this tab once the engine took the press, before Ask Crewlet is
// asked, so no other tab of the person's, following the press, takes it
// again. Nor does the plan take anything more for that press by itself: not
// once the answer ends with no change prepared, or the fill is put back, nor
// in the card drawn when Ask Crewlet opens again, through a read and after.
// Mutation: ask without claiming the act, or without taking it as run here,
// and this fails.
test.each(["Prepare", "Do it"] as const)(
  "%s on a change step Ask Crewlet held claims its act for this tab before asking, once",
  async (label) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const change = changeUnderWay(label === "Prepare");
    const engine = leaseEngine(change.held({}));
    // EACH QUESTION STARTS AN ANSWER, which the case ends; what the plan
    // records of the step as it is asked is kept.
    const claimedAtAsk: (string | undefined)[] = [];
    const askForPlan = vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => {
      claimedAtAsk.push(engine.now().steps.find((s) => s.id === change.id)?.claim?.act);
      holdAnswer(true);
      return null;
    });
    installDesktop(["browser.begin"]);
    const using = { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on;
    const says = () => ({
      resumes: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/resume")
        .length,
      claims: engine.claims().map((c) => c.act),
      asked: askForPlan.mock.calls.map(([r]) => r.act),
      claimedAtAsk,
    });
    try {
      drawOpen(engine.now(), true, using);
      await wait(700);
      expect(says()).toEqual({ resumes: 0, claims: [], asked: [], claimedAtAsk: [] });
      fireEvent.click(within(stepItem(change.title)).getByRole("button", { name: label }));
      await wait(700);
      const once = {
        resumes: 1,
        claims: [change.act],
        asked: [change.act],
        claimedAtAsk: [change.act],
      };
      expect(says()).toEqual(once);
      // THE ANSWER ENDS WITH NO CHANGE PREPARED, or the fill it asked for is put back.
      if (change.act === "fill") act(() => proposalMoved(declinedFill, "declined"));
      act(() => holdAnswer(false));
      await wait(700);
      expect(says()).toEqual(once);
      cleanup();
      drawOpen(engine.now(), true, using);
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(30_000);
      expect(says()).toEqual(once);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A HELD CHANGE WALKED THROUGH IS ASKED FOR WITH NO CLAIM (ADR-0186): walked
// through, no view works the plan by itself, so the person's Prepare, or a
// setup's Do it, on a change step Ask Crewlet's reopen held tells the engine
// of the press and asks Ask Crewlet, claiming nothing, which the engine
// refuses on a plan it does not run. Mutation: claim the act walked through
// too, and nothing is asked.
test.each(["Prepare", "Do it"] as const)(
  "%s on a held change step of a plan walked through asks Ask Crewlet with no claim",
  async (label) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const change = changeUnderWay(label === "Prepare");
    let now: AssistantPlanCard = change.held({ mode: "guide" });
    let claims = 0;
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/claim") {
        claims++;
        throw new LeaseError(409, { error: "invalid_input", message: "walked" }, null, true);
      }
      if (route === "POST /assistant/cards/{id}/plan/resume") {
        now = {
          ...now,
          steps: now.steps.map((s) =>
            s.id === change.id
              ? { ...s, awaits_press: undefined, presses: (s.presses ?? 0) + 1 }
              : s,
          ),
        };
      }
      return now;
    });
    installDesktop(["browser.begin"]);
    const using = { ...handlers(), askInBrowser: vi.fn() };
    try {
      drawOpen(now, true, using as typeof on);
      await wait(700);
      fireEvent.click(within(stepItem(change.title)).getByRole("button", { name: label }));
      await wait(700);
      expect({
        resumes: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/resume")
          .length,
        claims,
        asked: using.askForPlan.mock.calls.map(([r]) => r.act),
      }).toEqual({ resumes: 1, claims: 0, asked: [change.act] });
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

/**
 * A running plan whose change step is under way: a goal's to prepare
 * (`prepare`), or a setup's to fill. `moved` draws it with `step` on the
 * step and `patch` on the plan, and `held` held for the person's press.
 */
function changeUnderWay(prepare: boolean) {
  const start: AssistantPlanCard = prepare
    ? prepareNext()
    : {
        ...browserPlan,
        mode: "auto",
        proceeded: 1,
        steps: browserPlan.steps.map((s) =>
          s.id === "enabled"
            ? { ...s, state: "next" as const }
            : s.id === "reader"
              ? { ...s, state: "waiting" as const }
              : s,
        ),
      };
  const id = prepare ? "cap" : "enabled";
  const moved = (
    step: Partial<AssistantPlanStep>,
    patch: Partial<AssistantPlanCard> = {},
  ): AssistantPlanCard => ({
    ...start,
    version: 1,
    ...patch,
    steps: start.steps.map((s) => (s.id === id ? { ...s, ...step } : s)),
  });
  return {
    id,
    title: prepare ? "Cap the release agent" : "Turn Google Play on",
    act: prepare ? ("prepare" as const) : ("fill" as const),
    moved,
    held: (patch: Partial<AssistantPlanCard>) => moved({ awaits_press: true }, patch),
  };
}

/** The fill a setup's Do it asked for, as its proposal comes back declined. */
const declinedFill = {
  ...capProposal,
  proposal_id: "0193a5c0-0000-7000-8000-00000000a0f1",
  tool: "do_setup_step",
  title: "Turn Google Play on",
  changes: [{ kind: "changed", field: "enabled", label: "Let agents reach Google Play" }],
} as unknown as AssistantProposalCard;

// WHAT A CLOSED CARD'S ACT COMES BACK WITH IS THE PLAN'S (ADR-0186): the
// plan's own claim of a step's run, or its check before the run, is out as
// Ask Crewlet closes, after a press made elsewhere or none. A claim granted
// is handed back as though it never ran, and a check's reading or a refusal
// is kept, so the card drawn again past the engine's gap goes on from it:
// the run is claimed and the app asked, which answers that press, or the
// refusal is said with Try again, and nothing more is taken through a read
// and after. Mutation: keep a claim a closed card handed back as run, or
// drop what a closed card's check or claim came back with, and the step
// waits for Continue.
test.each([
  ["its claim of the step's run", "a press made elsewhere taken before it"],
  ["its claim of the step's run", "no press"],
  ["its check before the run", "a press made elsewhere taken before it"],
  ["its check before the run", "no press"],
  ["its claim of the step's run", "a gateway's refusal"],
  ["its check before the run", "the engine's refusal"],
] as const)(
  "a card closed with %s out, with %s, goes on from it once drawn again",
  async (out, how) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const engine = claimingEngine();
    const checked = out === "its check before the run";
    // A STEP NO CHECK WATCHES is claimed at once; one its check watches is checked first.
    if (!checked) engine.change(({ watch: _watch, ...s }) => s);
    const answered = gateOpen();
    const refusal =
      how === "a gateway's refusal"
        ? new LeaseError(502, { error: "bad_gateway", detail: "Upstream timed out" })
        : how === "the engine's refusal"
          ? new LeaseError(503, { error: "unavailable", message: NO_CHECK }, null, true)
          : null;
    // THE ACT'S ANSWER comes back as the gate opens: the engine's, or a refusal in its place.
    const back = refusal ? answered.wait.then(() => Promise.reject(refusal)) : answered.wait;
    if (checked) engine.checkGates.set(1, back);
    else engine.gates.set(1, { before: back });
    const desk = declinableDesktop(false);
    const refusals = ["Something in front of the engine answered 502.", NO_CHECK];
    const says = () => {
      const step = stepItem("Invite the company reader");
      return {
        checks: engine.says().checks,
        claims: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim")
          .length,
        asked: desk.pending.length,
        cont: engine.says().cont,
        tryAgain: engine.says().tryAgain,
        said: refusals.some((words) => within(step).queryByText(words) !== null),
      };
    };
    const checks = checked ? 1 : 0;
    try {
      drawOpen(engine.now(), true);
      await wait(700);
      const quiet = { cont: false, tryAgain: false, said: false };
      expect(says()).toEqual({ checks, claims: 1 - checks, asked: 0, ...quiet });
      if (how === "a press made elsewhere taken before it") {
        engine.change(({ claim: _claim, awaits_press: _held, ...s }) => ({
          ...s,
          presses: (s.presses ?? 0) + 1,
        }));
      }
      // ASK CREWLET CLOSES with the act out, which the engine then answers.
      cleanup();
      await act(async () => answered.open());
      await wait(11_000);
      expect(engine.now().steps.find((s) => s.id === "reader")!.claim).toBeUndefined();
      drawOpen(engine.now(), true);
      await wait(700);
      const goes = refusal
        ? { checks, claims: 1 - checks, asked: 0, cont: false, tryAgain: true, said: true }
        : { checks, claims: 2 - checks, asked: 1, ...quiet };
      expect(says()).toEqual(goes);
      // THAT RUN ANSWERS THE PRESS: nothing more is taken through a read and after.
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(30_000);
      expect(says()).toEqual(goes);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A CLAIM A CLOSED CARD HANDS BACK IS GONE IN THE CARD DRAWN AGAIN, though
// that card drew the claim before the release and no card drew the release:
// Ask Crewlet closes with the plan's own claim of a step's run out and opens
// again before the claim comes back, its read drawing the claim; once the
// closed card hands it back, the step is claimed again and the app asked,
// once, through a read and after. Mutation: read a claim drawn before this
// view's hand-back as taken, and the step waits for Continue.
test("a claim drawn before a closed card handed it back does not hold the step", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  engine.change(({ watch: _watch, ...s }) => s);
  const answered = gateOpen();
  engine.gates.set(1, { after: answered.wait });
  const desk = declinableDesktop(false);
  const says = () => ({
    claims: call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim").length,
    asked: desk.pending.length,
  });
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    expect(says()).toEqual({ claims: 1, asked: 0 });
    // ASK CREWLET CLOSES AND OPENS AGAIN, its read drawing the claim still out.
    cleanup();
    drawOpen(engine.now(), true);
    await wait(700);
    expect(engine.now().steps.find((s) => s.id === "reader")!.claim).toBeDefined();
    expect(says()).toEqual({ claims: 1, asked: 0 });
    await act(async () => answered.open());
    await wait(700);
    const goes = { claims: 2, asked: 1, cont: false };
    expect({ ...says(), cont: engine.says().cont }).toEqual(goes);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(30_000);
    expect({ ...says(), cont: engine.says().cont }).toEqual(goes);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS'S CLAIM A CLOSED CARD HANDS BACK IS TAKEN AGAIN FOR THAT PRESS
// (ADR-0186): Continue on a browser step a revision changed after the choice,
// whose card closes before its claim is back, hands the claim back, and the
// card drawn again takes the step for that press and asks the app once,
// through a read and after, with no second Continue. Mutation: hand back only
// the act, and the step waits for Continue again.
test("Continue on a step a revision changed, its claim out as Ask Crewlet closes, goes on once it opens again", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine(true);
  // NO CHECK WATCHES THE STEP: Continue claims its run at once.
  engine.change(({ watch: _watch, ...s }) => s);
  const back = gateOpen();
  engine.gates.set(1, { before: back.wait });
  const desk = declinableDesktop(false);
  const claims = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim").length;
  const says = () => ({ claims: claims(), asked: desk.pending.length, cont: engine.says().cont });
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    expect(says()).toEqual({ claims: 0, asked: 0, cont: true });
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Continue" }),
    );
    await wait(700);
    expect(claims()).toBe(1);
    // ASK CREWLET CLOSES before the claim is back.
    cleanup();
    await act(async () => back.open());
    drawOpen(engine.now(), true);
    await wait(700);
    const goes = { claims: 2, asked: 1, cont: false };
    expect(says()).toEqual(goes);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(30_000);
    expect(says()).toEqual(goes);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS AN ANSWER COUNTS LIFTS A HOLD DRAWN BEFORE IT (ADR-0186): while the
// plan's check before a step's run, or its claim of the run, is out, this
// view draws Ask Crewlet's hold of the step, and a press made elsewhere
// (asked in the chat) lifts it before the act's answer, which counts that
// press. The run the check lets start goes on, and so does the claim a card
// closed meanwhile hands back, once the card is drawn again, on a step the
// plan works by itself and on one a revision changed, after Continue: the app
// is asked once, through a read and after. Mutation: keep a hold this view
// saw past a press an answer counts, or give that press no ask for the act
// still to take, and the step waits for Continue.
test.each([
  ["the plan's check before the run", "the plan works by itself"],
  ["the claim of a card closed meanwhile", "the plan works by itself"],
  ["the plan's check before the run", "a revision changed, after Continue"],
  ["the claim of a card closed meanwhile", "a revision changed, after Continue"],
] as const)(
  "a press made elsewhere since a hold drawn, counted by %s on a step %s, is worked",
  async (out, on) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const revised = on === "a revision changed, after Continue";
    const engine = claimingEngine(revised);
    const checked = out === "the plan's check before the run";
    // A STEP NO CHECK WATCHES is claimed at once; one its check watches is checked first.
    if (!checked) engine.change(({ watch: _watch, ...s }) => s);
    const answered = gateOpen();
    if (checked) engine.checkGates.set(1, answered.wait);
    else engine.gates.set(1, { before: answered.wait });
    const desk = declinableDesktop(false);
    const claims = () =>
      call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim").length;
    const says = () => ({ claims: claims(), asked: desk.pending.length, cont: engine.says().cont });
    const focus = async () => {
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(700);
    };
    try {
      drawOpen(engine.now(), true);
      await wait(700);
      if (revised) {
        fireEvent.click(
          within(stepItem("Invite the company reader")).getByRole("button", { name: "Continue" }),
        );
        await wait(700);
      }
      expect({ checks: engine.says().checks, claims: claims() }).toEqual(
        checked ? { checks: 1, claims: 0 } : { checks: 0, claims: 1 },
      );
      // ASK CREWLET HOLDS THE STEP, drawn here; a press made elsewhere lifts the hold.
      engine.change((s) => ({ ...s, awaits_press: true }));
      await focus();
      engine.change(({ claim: _claim, awaits_press: _held, ...s }) => ({
        ...s,
        presses: (s.presses ?? 0) + 1,
      }));
      if (!checked) cleanup();
      await act(async () => answered.open());
      await wait(700);
      if (!checked) {
        drawOpen(engine.now(), true);
        await wait(700);
      }
      const goes = { claims: checked ? 1 : 2, asked: 1, cont: false };
      expect(says()).toEqual(goes);
      await focus();
      await wait(30_000);
      expect(says()).toEqual(goes);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// ONE PRESS AT A TIME, BY EVERY WAY IN: while a claim of a step's run is out,
// an earlier press's, the runner's own past the check's gap, or a closed
// card's, the step takes no second press. The press out is drawn waiting in
// whichever card draws the step, a click on it sends nothing, and the
// runner's own claim offers none. Once that claim is back the step offers
// its press again, its question declined saying why with Try again, and it
// stays so through a read and after, checking nothing: a closed card's press
// asked the app at the press, so its claim is kept for the app's answer.
// Mutation: offer the step's press while a claim of its act is out, keep it
// waiting once that claim is back, or hand a closed card's claim back.
test.each(["an earlier press's", "the runner's own", "a closed card's"] as const)(
  "while %s claim of a step's run is out, the step takes no second press",
  async (whose) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const engine = claimingEngine();
    const runner = whose === "the runner's own";
    const desk = declinableDesktop(!runner);
    // THE CLAIM is applied at once and answered only once `earlier` opens.
    const earlier = gateOpen();
    engine.gates.set(runner ? 1 : 2, { after: earlier.wait });
    const claims = () =>
      call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim").length;
    const tryAgain = () =>
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Try again" });
    try {
      drawOpen(engine.now(), true);
      await wait(700);
      if (runner) {
        await wait(11_000);
        expect(engine.says()).toEqual({ checks: 1, words: false, tryAgain: false, cont: false });
      } else {
        await wait(60_000);
        fireEvent.click(tryAgain());
        await wait(700);
        if (whose === "a closed card's") {
          cleanup();
          drawOpen(engine.now(), true);
          await wait(700);
        }
        act(() => desk.pending.shift()!());
        await wait(700);
        expect(tryAgain().getAttribute("aria-busy")).toBe("true");
        fireEvent.click(tryAgain());
        await wait(700);
      }
      expect(claims()).toBe(runner ? 1 : 2);
      await act(async () => earlier.open());
      await wait(700);
      if (runner) {
        act(() => desk.pending.shift()!());
        await wait(700);
      }
      const said = { checks: 1, words: true, tryAgain: true, cont: false };
      expect(engine.says()).toEqual(said);
      expect(tryAgain().getAttribute("aria-busy")).toBeNull();
      expect(claims()).toBe(runner ? 1 : 2);
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(30_000);
      expect(engine.says()).toEqual(said);
      expect(claims()).toBe(runner ? 1 : 2);
      expect(engine.now().steps.find((s) => s.id === "reader")!.claim).toBeDefined();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A PRESS'S QUESTION IN THE APP GOES ON ONCE ITS CARD CLOSES: Try again on a
// vendor step asks the app at the press, and Ask Crewlet closing while the
// engine's answer to the press, or the claim sent after it, is out leaves
// that question to go on. Allowed, before what was out is back or after,
// the run starts under the claim, which nothing hands back. Mutation: claim
// nothing for a press answered once its card closed, or hand a closed
// card's claim back, and the run never starts.
test.each([
  ["the press's answer", "before"],
  ["its claim", "before"],
  ["its claim", "after"],
] as const)(
  "a press's question in the app, its card closed while %s is out, allowed %s it is back, starts the run",
  async (out, when) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const engine = claimingEngine();
    const back = gateOpen();
    if (out === "its claim") engine.gates.set(2, { after: back.wait });
    else engine.pressGates.set(1, back.wait);
    const allowed = gateOpen();
    const denied = { name: "CrewletDesktopError", code: "denied", message: "No." };
    let begins = 0;
    installDesktop(["browser.begin"], async (method) => {
      if (method !== "browser.begin") return {};
      if (++begins === 1) throw denied;
      await allowed.wait;
      return { scopeId: SCOPE };
    });
    const using = { ...handlers(), askInBrowser: vi.fn() };
    const sent = (route: string) => call.mock.calls.filter(([r]) => r === route).length;
    try {
      drawOpen(engine.now(), true, using as typeof on);
      await wait(700);
      expect(engine.says()).toEqual({ checks: 1, words: true, tryAgain: true, cont: false });
      await wait(60_000);
      fireEvent.click(
        within(stepItem("Invite the company reader")).getByRole("button", { name: "Try again" }),
      );
      await wait(700);
      expect(sent("POST /assistant/cards/{id}/plan/claim")).toBe(out === "its claim" ? 2 : 1);
      cleanup();
      drawOpen(engine.now(), true);
      await wait(700);
      for (const gate of when === "before" ? [allowed, back] : [back, allowed]) {
        await act(async () => gate.open());
        await wait(700);
      }
      expect(using.askInBrowser).toHaveBeenCalledExactlyOnceWith(
        { card_id: "plan-1", step: "reader", scope_id: SCOPE },
        { plan_id: plan.plan_id, step: "reader" },
      );
      expect(sent("POST /assistant/cards/{id}/plan/claim")).toBe(2);
      expect(sent("POST /assistant/cards/{id}/plan/release")).toBe(0);
      expect(engine.now().steps.find((s) => s.id === "reader")!.claim).toBeDefined();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// ONE PRESS AT A TIME, THE CHECK BEFORE A RUN INCLUDED: while that check is
// out, the runner's own or the one Continue began on a held step, the step
// offers no second press, the press drawn waiting, so no second check is
// sent; once the check is back, the run it lets start goes on, once.
// Mutation: offer the step's press while the check before its run is out.
test.each(["the runner's", "a press's"] as const)(
  "while %s check before a step's run is out, the step takes no second press",
  async (whose) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const engine = claimingEngine();
    const pressed = whose === "a press's";
    if (pressed) engine.change((s) => ({ ...s, awaits_press: true }));
    const answered = gateOpen();
    engine.checkGates.set(1, answered.wait);
    const desk = declinableDesktop(false);
    const cont = () =>
      within(stepItem("Invite the company reader")).queryByRole("button", { name: "Continue" });
    try {
      drawOpen(engine.now(), true);
      await wait(700);
      if (pressed) fireEvent.click(cont()!);
      await wait(700);
      expect(engine.says().checks).toBe(1);
      if (pressed) {
        expect(cont()!.getAttribute("aria-busy")).toBe("true");
        fireEvent.click(cont()!);
        await wait(700);
      } else {
        expect(cont()).toBeNull();
      }
      expect(engine.says().checks).toBe(1);
      await act(async () => answered.open());
      await wait(700);
      expect(engine.says().checks).toBe(1);
      expect(desk.pending).toHaveLength(1);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// ONE PRESS AT A TIME ON A CHANGE ANOTHER TAB TOOK: its Continue, pressed,
// is drawn waiting in place of the change's own Prepare until its claim is
// back, saying nothing of another tab, so no second press asks Ask Crewlet
// meanwhile; once the claim is back, the change is prepared once.
// Mutation: draw the change's own press while the Continue's claim is out.
test("a change's Continue, pressed, is drawn waiting until its claim is back", async () => {
  let now = claimedInOtherTab(prepareNext(), "cap", "prepare");
  const claimed = gateOpen();
  const claim = "POST /assistant/cards/{id}/plan/claim";
  const setClaim = (tab?: string) => {
    now = {
      ...now,
      steps: now.steps.map(({ claim: _claim, ...s }) =>
        s.id === "cap" && tab ? { ...s, claim: { act: "prepare" as const, tab } } : s,
      ),
    };
  };
  call.mockImplementation(async (route: string, body: { tab?: string }) => {
    if (route === "POST /assistant/cards/{id}/plan/resume") setClaim();
    if (route === claim) {
      await claimed.wait;
      setClaim(body.tab);
    }
    return now;
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        }),
    ),
  );
  installDesktop(["browser.begin"]);
  const using = { ...handlers(), askInBrowser: vi.fn() };
  const item = () => stepItem("Cap the release agent");
  try {
    draw(now, { using: using as typeof on });
    fireEvent.click(await within(item()).findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(call.mock.calls.some(([r]) => r === claim)).toBe(true));
    await act(async () => {});
    const cont = within(item()).getByRole("button", { name: "Continue" });
    expect(cont.getAttribute("aria-busy")).toBe("true");
    expect(within(item()).queryByRole("button", { name: "Prepare" })).toBeNull();
    expect(within(item()).queryByText(/in another tab or window/)).toBeNull();
    fireEvent.click(cont);
    await act(async () => claimed.open());
    await waitFor(() => expect(using.askForPlan).toHaveBeenCalledOnce());
    expect(call.mock.calls.filter(([r]) => r === claim)).toHaveLength(1);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// ONE PRESS AT A TIME ON A CHANGE THE PLAN TAKES UP ITSELF: while the plan's
// own claim of a change step's Prepare is out, the step's own Prepare is
// drawn waiting, so no press asks Ask Crewlet beside the plan's own question,
// which is asked once the claim is back. Mutation: draw a change step's own
// press while an act on its step is not yet under way.
test("a change step's own Prepare is drawn waiting while the plan's claim of it is out", async () => {
  const claimed = gateOpen();
  let now = prepareNext();
  call.mockImplementation(async (route: string, body: { act?: string; tab?: string }) => {
    if (route === "POST /assistant/cards/{id}/plan/claim") {
      now = {
        ...now,
        steps: now.steps.map((s) =>
          s.id === "cap"
            ? { ...s, claim: { act: body.act as AssistantPlanAct, tab: body.tab! } }
            : s,
        ),
      };
      await claimed.wait;
    }
    return now;
  });
  installDesktop(["browser.begin"]);
  const using = { ...handlers(), askInBrowser: vi.fn() };
  const prepare = () =>
    within(stepItem("Cap the release agent")).getByRole("button", { name: "Prepare" });
  try {
    draw(now, { using: using as typeof on });
    await waitFor(() =>
      expect(
        call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim"),
      ).toHaveLength(1),
    );
    await act(async () => {});
    expect(prepare().getAttribute("aria-busy")).toBe("true");
    fireEvent.click(prepare());
    await act(async () => {});
    expect(using.askForPlan).not.toHaveBeenCalled();
    await act(async () => claimed.open());
    await waitFor(() => expect(prepare().getAttribute("aria-busy")).toBeNull());
    expect(using.askForPlan).toHaveBeenCalledExactlyOnceWith(...asks(plan, "cap", "prepare"));
  } finally {
    removeDesktop();
  }
});

// ONE PRESS AT A TIME ON A HELD CHANGE: a change step held for the person's
// press draws its own Prepare, or Do it, working from the press until its
// question to Ask Crewlet is answered, so a second press sends no second
// resume and asks no second question, which the engine would turn away for
// the first's answer still running. Mutation: draw a change step's own press
// while the press's resume, or its question, is out.
test.each(["Prepare", "Do it"] as const)(
  "a held change step's own %s takes no second press until its question is answered",
  async (label) => {
    const resumed = gateOpen();
    const asked = gateOpen();
    const held: AssistantPlanCard =
      label === "Prepare"
        ? {
            ...prepareNext(),
            steps: prepareNext().steps.map((s) =>
              s.id === "cap" ? { ...s, awaits_press: true } : s,
            ),
          }
        : {
            ...plan,
            steps: plan.steps.map((s) =>
              s.id === "enabled" ? { ...s, state: "next" as const, awaits_press: true } : s,
            ),
          };
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/resume") await resumed.wait;
      return held;
    });
    const askForPlan = vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => {
      await asked.wait;
      return null;
    });
    installDesktop(["browser.begin"]);
    const using = { ...handlers(), askForPlan, askInBrowser: vi.fn() };
    const title = label === "Prepare" ? "Cap the release agent" : "Turn Google Play on";
    const press = () => within(stepItem(title)).getByRole("button", { name: label });
    const resumes = () =>
      call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/resume").length;
    try {
      draw(held, { using: using as typeof on });
      fireEvent.click(await within(stepItem(title)).findByRole("button", { name: label }));
      await act(async () => {});
      expect(resumes()).toBe(1);
      expect(press().getAttribute("aria-busy")).toBe("true");
      fireEvent.click(press());
      await act(async () => resumed.open());
      await waitFor(() => expect(askForPlan).toHaveBeenCalledOnce());
      expect(press().getAttribute("aria-busy")).toBe("true");
      fireEvent.click(press());
      await act(async () => asked.open());
      await act(async () => {});
      expect(resumes()).toBe(1);
      expect(askForPlan).toHaveBeenCalledOnce();
      expect(screen.queryByText("Not done")).toBeNull();
    } finally {
      removeDesktop();
    }
  },
);

// ONE PRESS AT A TIME ON A STEP DONE BY HAND: a runner's step that waits on
// the person's word draws its I've done it working while the check it sent
// is out, so a second press sends no second check, which the engine would
// refuse inside its gap and the step say as not done. Mutation: draw the
// runner's I've done it without its check's working state.
test("a runner step's I've done it takes no second press while its check is out", async () => {
  const checked = gateOpen();
  const card: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: [
      {
        reopenable: false,
        id: "byhand",
        title: "Do it by hand",
        where: "GitHub",
        kind: "outside",
        state: "next",
      },
      ...browserPlan.steps
        .filter((s) => s.id === "reader")
        .map((s) => ({ ...s, state: "waiting" as const })),
    ],
  };
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check") await checked.wait;
    return card;
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  installDesktop(["browser.begin"]);
  const done = () =>
    within(stepItem("Do it by hand")).getByRole("button", { name: "I've done it" });
  try {
    drawOpen(card, true);
    fireEvent.click(
      await within(stepItem("Do it by hand")).findByRole("button", { name: "I've done it" }),
    );
    await act(async () => {});
    expect(checks()).toBe(1);
    expect(done().getAttribute("aria-busy")).toBe("true");
    fireEvent.click(done());
    await act(async () => checked.open());
    await waitFor(() => expect(done().getAttribute("aria-busy")).toBeNull());
    expect(checks()).toBe(1);
  } finally {
    removeDesktop();
  }
});

// ONE OF EACH MOVE AT A TIME, IN EVERY CARD OF THE PLAN: Do it again, Skip
// and Stop plan are drawn working while the move they sent is out, in the
// card pressed and in one drawn again after it closed, so no second press
// sends the move again under an operation key of its own. Mutation: draw the
// press without its move's working state, or keep that state in the card.
test.each([
  { label: "Do it again", move: "reopen", step: "Turn Google Play on" },
  { label: "Skip", move: "skip", step: "Invite each agent's account" },
  { label: "Stop plan", move: "stop", step: null },
])(
  "$label takes no second press while its move is out, in every card of the plan",
  async ({ label, move, step }) => {
    const route = `POST /assistant/cards/{id}/plan/${move}`;
    const answered = gateOpen();
    // SKIP IS OFFERED once nothing but the optional step is left.
    const guided: AssistantPlanCard = {
      ...plan,
      mode: "guide",
      steps:
        move === "skip"
          ? plan.steps.map((s) => (s.state === "optional" ? s : { ...s, state: "done" as const }))
          : plan.steps,
    };
    call.mockImplementation(async (r: string) => {
      if (r === route) await answered.wait;
      return guided;
    });
    const moves = () => call.mock.calls.filter(([r]) => r === route).length;
    // A FINISHED STEP FOLDS behind its title, which opens it.
    const press = async () => {
      if (step === null) return screen.findByRole("button", { name: label });
      const fold = within(stepItem(step)).queryByRole("button", { name: new RegExp(step) });
      if (fold?.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
      return within(stepItem(step)).findByRole("button", { name: label });
    };
    draw(guided);
    fireEvent.click(await press());
    await act(async () => {});
    expect(moves()).toBe(1);
    expect((await press()).getAttribute("aria-busy")).toBe("true");
    fireEvent.click(await press());
    cleanup();
    draw(guided);
    expect((await press()).getAttribute("aria-busy")).toBe("true");
    fireEvent.click(await press());
    await act(async () => {});
    expect(moves()).toBe(1);
    await act(async () => answered.open());
    await act(async () => {});
    expect((await press()).getAttribute("aria-busy")).toBeNull();
    expect(moves()).toBe(1);
  },
);

// ONE QUESTION AT A TIME: a step Ask Crewlet is asked about offers no press
// while the question is still being sent, whoever asked it (the plan by
// itself, or the person's Continue, drawn working meanwhile), so no second
// press asks it again; once the question is answered, the press asks again.
// Mutation: hold the act back only until its claim is answered.
test.each(["the plan's own", "a press's"] as const)(
  "%s question to Ask Crewlet takes no second press while it is being sent",
  async (whose) => {
    const pressed = whose === "a press's";
    const base = watchPlan("next", "check");
    let now: AssistantPlanCard = {
      ...base,
      proceeded: 1,
      steps: base.steps.map((s) =>
        s.id === "works"
          ? {
              ...s,
              kind: "crewlet" as const,
              watch: undefined,
              ...(pressed ? { awaits_press: true } : {}),
            }
          : s,
      ),
    };
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/resume") {
        now = {
          ...now,
          steps: now.steps.map(({ awaits_press: _held, ...s }) =>
            s.id === "works" ? { ...s, presses: (s.presses ?? 0) + 1 } : s,
          ),
        };
      }
      return now;
    });
    const sent = gateOpen();
    const askForPlan = vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => {
      await sent.wait;
      return null;
    });
    const cont = () =>
      within(stepItem("The reader works")).queryByRole("button", { name: /Continue|Try again/ });
    installDesktop(["browser.begin"]);
    try {
      drawOpen(now, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
      if (pressed) {
        fireEvent.click(
          await within(stepItem("The reader works")).findByRole("button", { name: "Continue" }),
        );
      }
      await waitFor(() => expect(askForPlan).toHaveBeenCalledOnce());
      await act(async () => {});
      if (pressed) {
        expect(cont()!.getAttribute("aria-busy")).toBe("true");
        fireEvent.click(cont()!);
      } else {
        expect(cont()).toBeNull();
      }
      await act(async () => {});
      expect(askForPlan).toHaveBeenCalledOnce();
      await act(async () => sent.open());
      await waitFor(() => expect(cont()?.getAttribute("aria-busy")).toBeNull());
      expect(askForPlan).toHaveBeenCalledOnce();
    } finally {
      removeDesktop();
    }
  },
);

// AN ANSWER IS ITS OWN PRESS'S: on a step a revision held for the press,
// Continue's check is out when the person asks Ask Crewlet in the chat to go
// on, a press the engine counts. That check's refusal, back after the newer
// press, is the earlier press's: it is never said and spends nothing, and
// the step is checked again for the newer press, one check out at a time.
// Mutation: weigh a check's answer by the newest press rather than the one
// it began under, or send the newer press's check while the first is out.
test("a check refused after a newer press asked for its step says nothing of that press", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const held = heldSecond({ marked: false, revised: true });
  let now: AssistantPlanCard = {
    ...held,
    version: 1,
    steps: held.steps.map((s) => (s.id === "second" ? { ...s, watch: "check" as const } : s)),
  };
  const change = (f: (s: AssistantPlanStep) => AssistantPlanStep) => {
    now = {
      ...now,
      version: (now.version ?? 0) + 1,
      steps: now.steps.map((s) => (s.id === "second" ? f(s) : s)),
    };
  };
  const first = gateOpen();
  const check = "POST /assistant/cards/{id}/plan/check";
  let checks = 0;
  call.mockImplementation(
    async (route: string, body: { act?: AssistantPlanAct; round?: string; tab?: string }) => {
      if (route === check && ++checks === 1) {
        await first.wait;
        throw new RestError(503, { error: "unavailable", message: NO_CHECK }, null, true);
      }
      if (route === check) {
        change((s) => ({
          ...s,
          state: "failed",
          check: { outcome: "missing", said: "", at: new Date().toISOString() },
        }));
      } else if (route === "POST /assistant/cards/{id}/plan/claim") {
        change((s) => ({
          ...s,
          claim: { act: body.act!, ...(body.round ? { round: body.round } : {}), tab: body.tab! },
        }));
      } else if (route === "POST /assistant/cards/{id}/plan/resume") {
        change(({ claim: _claim, ...s }) => ({ ...s, presses: (s.presses ?? 0) + 1 }));
      }
      return now;
    },
  );
  const desk = declinableDesktop(false);
  const step = () => stepItem("Invite the second reader");
  try {
    drawOpen(now, true);
    await wait(700);
    fireEvent.click(within(step()).getByRole("button", { name: "Continue" }));
    await wait(700);
    expect(checks).toBe(1);
    // CONTINUE ASKED IN THE CHAT, which the engine counts as a press.
    change((s) => ({ ...s, presses: (s.presses ?? 0) + 1 }));
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
    expect(checks).toBe(1);
    await act(async () => first.open());
    await wait(700);
    expect(within(step()).queryByText(NO_CHECK)).toBeNull();
    expect(checks).toBe(2);
    expect(desk.pending).toHaveLength(1);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS SEEN COUNTED BEFORE ITS OWN ANSWER IS STILL ITS OWN: Try again on
// a vendor step asks the app at the press, which is declined while the
// engine's answer to the press is out, and a read the card sent then is
// answered with the press counted first. The step still says why with Try
// again, before that answer and after, and checks and asks nothing more.
// Mutation: follow a count risen while the press is out as a press made
// elsewhere, and the words go, with Continue in place of Try again.
test("a press's decline outlasts a read counting that press drawn before its answer", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  const answered = gateOpen();
  engine.pressGates.set(1, answered.wait);
  const desk = declinableDesktop(true);
  const said = { checks: 1, words: true, tryAgain: true, cont: false };
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    expect(engine.says()).toEqual(said);
    await wait(60_000);
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Try again" }),
    );
    await wait(700);
    act(() => desk.pending.shift()!());
    await wait(700);
    // THE WINDOW COMES BACK FROM THE APP: a read, answered with the press counted.
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
    expect(engine.says()).toEqual(said);
    await act(async () => answered.open());
    await wait(700);
    expect(engine.says()).toEqual(said);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(30_000);
    expect(engine.says()).toEqual(said);
    expect(desk.pending).toHaveLength(0);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A CLAIM LANDING AFTER A NEWER PRESS IS THAT PRESS'S ACT: Continue on a held
// vendor step sends its claim, which reaches the engine only after Continue
// asked in the chat was counted and seen here. The claim's answer counts
// that press, so the run it starts answers both: its question declined, the
// step says why with Try again, and asks the app nothing more. Mutation:
// follow a count risen while the claim is out as a press after it, and the
// decline is dropped as an earlier press's, the step offering Continue.
test("a press's claim applied after a newer press it saw counted is that press's act", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  engine.change(({ watch: _watch, ...s }) => ({ ...s, awaits_press: true }));
  const landed = gateOpen();
  engine.gates.set(1, { before: landed.wait });
  const desk = declinableDesktop(false);
  const claims = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/claim").length;
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Continue" }),
    );
    await wait(700);
    // CONTINUE ASKED IN THE CHAT, counted and seen before the claim lands.
    engine.change(({ claim: _claim, awaits_press: _held, ...s }) => ({
      ...s,
      presses: (s.presses ?? 0) + 1,
    }));
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
    await act(async () => landed.open());
    await wait(700);
    expect(desk.pending).toHaveLength(1);
    act(() => desk.pending.shift()!());
    await wait(700);
    const said = { checks: 0, words: true, tryAgain: true, cont: false };
    expect(engine.says()).toEqual(said);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(30_000);
    expect(engine.says()).toEqual(said);
    expect(claims()).toBe(1);
    expect(desk.pending).toHaveLength(0);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS MADE ELSEWHERE IS FOLLOWED WHATEVER ANSWER FIRST COUNTS IT: the
// person's I've done it on a step done by hand is out when Continue on the
// held browser step after it is asked in the chat, so the check's answer is
// the first this view sees count that press. Only a resume's answer counts
// a press of this view's own, so this one is followed: the browser step,
// current once the first is done, starts by itself. Mutation: take every
// count a move's answer carries as this view's own, and the step waits for
// a Continue here.
test("a press made elsewhere first counted on the answer to the person's check is followed", async () => {
  const checked = gateOpen();
  let now: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: [
      {
        reopenable: false,
        id: "byhand",
        title: "Do it by hand",
        where: "GitHub",
        kind: "outside",
        state: "next",
      },
      ...browserPlan.steps
        .filter((s) => s.id === "reader")
        .map((s) => ({ ...s, state: "waiting" as const, awaits_press: true })),
    ],
  };
  call.mockImplementation(async (route: string, body: { act?: AssistantPlanAct; tab?: string }) => {
    if (route === "POST /assistant/cards/{id}/plan/check") {
      await checked.wait;
      // CONTINUE ASKED IN THE CHAT was applied while the check was out.
      now = {
        ...now,
        steps: now.steps.map(({ awaits_press: _held, ...s }) =>
          s.id === "byhand"
            ? { ...s, state: "done" as const }
            : { ...s, state: "next" as const, presses: (s.presses ?? 0) + 1 },
        ),
      };
    } else if (route === "POST /assistant/cards/{id}/plan/claim") {
      now = {
        ...now,
        steps: now.steps.map((s) =>
          s.id === "reader" ? { ...s, claim: { act: body.act!, tab: body.tab! } } : s,
        ),
      };
    }
    return now;
  });
  let begins = 0;
  installDesktop(["browser.begin"], (method) => {
    if (method === "browser.begin") begins++;
    return new Promise(() => {});
  });
  try {
    drawOpen(now, true);
    fireEvent.click(
      await within(stepItem("Do it by hand")).findByRole("button", { name: "I've done it" }),
    );
    await act(async () => {});
    expect(begins).toBe(0);
    await act(async () => checked.open());
    await waitFor(() => expect(begins).toBe(1));
    expect(
      within(stepItem("Invite the company reader")).queryByRole("button", { name: "Continue" }),
    ).toBeNull();
  } finally {
    removeDesktop();
  }
});

// A PRESS MADE ELSEWHERE BEFORE THE CHECK OF A PRESS'S RUN IS ANSWERED BY
// IT: Continue on a held vendor step checks it first, and Continue asked in
// the chat while that check is out is counted, and seen here, before the
// check is recorded. The check's answer counts that press, so the run it
// lets start answers both, the check's answer still waiting to be drawn,
// and the step is checked no more. Mutation: take no count off the check's
// answer, and that press is followed as one the check came before, which
// the step is checked again for.
test("a press made elsewhere before the check of a press's run is answered by that check", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  engine.change((s) => ({ ...s, awaits_press: true }));
  const recorded = gateOpen();
  engine.checkGates.set(1, recorded.wait);
  const desk = declinableDesktop(false);
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Continue" }),
    );
    await wait(0);
    // CONTINUE ASKED IN THE CHAT, counted and seen while the check is out.
    engine.change(({ claim: _claim, awaits_press: _held, ...s }) => ({
      ...s,
      presses: (s.presses ?? 0) + 1,
    }));
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    await act(async () => recorded.open());
    await wait(0);
    expect(desk.pending).toHaveLength(1);
    await wait(30_000);
    expect(engine.says().checks).toBe(1);
    expect(desk.pending).toHaveLength(1);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A RUN THE RUNNER CLAIMS ON ANOTHER VIEW'S CHECK STAYS ITS STEP'S ACT: a
// check another tab made inside the engine's gap starts the run here at
// once, and that gap running out while the app's question is out never
// turns the step back to its check. Declined past the gap, the step says why
// with Try again and checks nothing, both before a read draws the run's
// claim and after. Mutation: claim the run without taking it, and the
// question's words go, Continue is offered and a check runs.
test("a run the runner claimed inside another view's check gap outlasts that gap", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  engine.change((s) => ({
    ...s,
    state: "failed",
    check: { outcome: "missing", said: "", at: new Date(Date.now() - 2_000).toISOString() },
  }));
  const desk = declinableDesktop(false);
  try {
    drawOpen(engine.now(), true);
    await wait(700);
    expect(desk.pending).toHaveLength(1);
    await wait(12_000);
    act(() => desk.pending.shift()!());
    await wait(700);
    const said = { checks: 0, words: true, tryAgain: true, cont: false };
    expect(engine.says()).toEqual(said);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(30_000);
    expect(engine.says()).toEqual(said);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A PRESS WHOSE CLAIM IS REFUSED STILL HOLDS THE RUN IT TOOK until a read
// after that refusal is drawn: Try again on a step held for the press, past
// the check's gap, whose claim another tab's claim beats, says the step was
// started elsewhere and checks nothing beside the press. Mutation: forget
// what the press took when its claim is refused, and this fails.
test("a press whose claim of a run another tab beat checks nothing beside it", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = claimingEngine();
  declinableDesktop(true);
  const own = gateOpen();
  engine.gates.set(2, { before: own.wait });
  const focus = async () => {
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(700);
  };
  try {
    drawOpen(engine.now(), true);
    await wait(60_700);
    engine.change((s) => ({ ...s, awaits_press: true }));
    await focus();
    fireEvent.click(
      within(stepItem("Invite the company reader")).getByRole("button", { name: "Try again" }),
    );
    await wait(700);
    // ANOTHER TAB CLAIMS THE RUN between this press and this view's claim.
    engine.change((s) => ({ ...s, claim: { act: "browser" as const, tab: OTHER_TAB } }));
    await act(async () => own.open());
    await wait(700);
    const step = stepItem("Invite the company reader");
    expect(engine.says().checks).toBe(1);
    expect(step.textContent).toContain("Ask Crewlet started this step in another tab or window");
    await wait(30_000);
    expect(engine.says().checks).toBe(1);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/**
 * The engine as internal/assistant keeps a browser plan: a check stamps the
 * step and lifts only its hold, a claim is refused as plan.go's claimRefusal
 * does or recorded, and a press clears the step's claim and hold and counts
 * itself. `gates` holds a claim, by its number, before or after it applies,
 * `checkGates` a check, by its number, before it applies, and `pressGates`
 * a press's answer, by its number, after it applies. `revised`, the plan is
 * at a revision after the person's choice that changed the step, which the
 * engine holds for their press.
 */
function claimingEngine(revised = false) {
  let now = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    version: 1,
    ...(revised ? { revision: 2, revised: { edited: ["reader"], reason: "another site" } } : {}),
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? { ...s, watch: "check" as const, ...(revised ? { awaits_press: true } : {}) }
        : s,
    ),
  } as AssistantPlanCard;
  const change = (f: (s: AssistantPlanStep) => AssistantPlanStep) => {
    now = {
      ...now,
      version: (now.version ?? 0) + 1,
      steps: now.steps.map((s) => (s.id === "reader" ? f(s) : s)),
    };
  };
  const reader = () => now.steps.find((s) => s.id === "reader")!;
  const gates = new Map<number, { before?: Promise<void>; after?: Promise<void> }>();
  const checkGates = new Map<number, Promise<void>>();
  const pressGates = new Map<number, Promise<void>>();
  let checks = 0;
  let claims = 0;
  let presses = 0;
  call.mockImplementation(
    async (route: string, body: { act?: AssistantPlanAct; round?: string; tab?: string }) => {
      if (route === "POST /assistant/cards/{id}/plan/check") {
        await checkGates.get(++checks);
        change(({ awaits_press: _held, ...s }) => ({
          ...s,
          state: "failed",
          check: { outcome: "missing", said: "", at: new Date().toISOString() },
        }));
      } else if (route === "POST /assistant/cards/{id}/plan/claim") {
        const gate = gates.get(++claims);
        await gate?.before;
        const held = reader().claim;
        const taken =
          held &&
          (held.round ?? "") === (body.round ?? "") &&
          (held.act === body.act || held.tab !== body.tab);
        if (reader().awaits_press || taken) {
          throw new LeaseError(409, { error: "invalid_input", message: "taken" }, null, true);
        }
        change((s) => ({
          ...s,
          claim: { act: body.act!, ...(body.round ? { round: body.round } : {}), tab: body.tab! },
        }));
        const answer = now;
        await gate?.after;
        return answer;
      } else if (route === "POST /assistant/cards/{id}/plan/release") {
        change(({ claim: _claim, ...s }) => s);
      } else if (route === "POST /assistant/cards/{id}/plan/resume") {
        change(({ claim: _claim, awaits_press: _held, ...s }) => ({
          ...s,
          presses: (s.presses ?? 0) + 1,
        }));
        const answer = now;
        await pressGates.get(++presses);
        return answer;
      }
      return now;
    },
  );
  const declined = "You did not let Crewlet work in your browser, so nothing was started.";
  const says = () => {
    const step = stepItem("Invite the company reader");
    return {
      checks,
      words: within(step).queryByText(declined) !== null,
      tryAgain: within(step).queryByRole("button", { name: "Try again" }) !== null,
      cont: within(step).queryByRole("button", { name: "Continue" }) !== null,
    };
  };
  return { now: () => now, change, gates, checkGates, pressGates, says };
}

/** The app: its first question declined at once where `firstDeclined`; each later one waits, `pending` declining it. */
function declinableDesktop(firstDeclined: boolean) {
  const denied = { name: "CrewletDesktopError", code: "denied", message: "No." };
  const pending: (() => void)[] = [];
  let begins = 0;
  installDesktop(["browser.begin"], (method) => {
    if (method !== "browser.begin") return {};
    if (++begins === 1 && firstDeclined) return Promise.reject(denied);
    return new Promise((_, reject) => {
      pending.push(() => reject(denied));
    });
  });
  return { pending };
}

/** A promise, and what resolves it. */
function gateOpen(): { wait: Promise<void>; open: () => void } {
  let open = () => {};
  const wait = new Promise<void>((resolve) => {
    open = resolve;
  });
  return { wait, open };
}

/** A goal plan whose check step, watched by `how`, follows a done outside step, in `mode`. */
function watchPlan(
  works: "next" | "done",
  how: "check" | "read" = "check",
  mode: "auto" | "guide" = "auto",
): AssistantPlanCard {
  return {
    ...plan,
    source: "goal",
    kind: undefined,
    mode,
    steps: [
      {
        id: "make",
        title: "Add the reader",
        where: "Google Play",
        kind: "outside",
        state: "done",
        reopenable: true,
        outside: plan.steps[2]!.outside!,
        browser: { sites: ["play.google.com"], url: users },
      },
      {
        id: "works",
        title: "The reader works",
        where: "Crewlet",
        kind: how === "check" ? "check" : "crewlet",
        state: works,
        reopenable: works === "done",
        watch: how,
      },
    ],
  };
}

/** The plan card in a frame whose Ask Crewlet is `open`. */
function drawOpen(
  card: AssistantPlanCard,
  open: boolean,
  using = { ...handlers(), askInBrowser: vi.fn() } as typeof on,
) {
  const own = event(card);
  const tree = (now: boolean) => (
    <AssistantControlContext.Provider
      value={{
        open: now,
        unavailable: null,
        toggle: () => {},
        ask: () => {},
        askAbout: () => {},
      }}
    >
      <Router>
        <Announcer label="Announcements" />
        <CardBlock
          event={own}
          local={undefined}
          on={using}
          opened={false}
          plans={threadPlansOf([own], [])}
        />
      </Router>
    </AssistantControlContext.Provider>
  );
  const view = render(tree(open));
  return { setOpen: (now: boolean) => view.rerender(tree(now)) };
}

// A WAITING STEP HEALS ITSELF (ADR-0186): in Let Ask Crewlet do it a step the
// plan can see done waits quietly with only a quiet Check now, and is checked
// at once and then after 10, 15 and 30 seconds and every minute, a check
// inside the engine's gap waiting that gap out; paused while the panel is
// closed or the tab hidden, and stopped once the step is done. Mutation: poll
// on a fixed beat, poll while hidden, or draw the person's own buttons, and
// this fails.
test("a watched step waits quietly and is checked on a backoff while the person can see it", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  const ui = await import("@crewlethq/ui");
  const said: string[] = [];
  vi.spyOn(ui, "announce").mockImplementation((text: string) => void said.push(text));
  vi.useFakeTimers();
  // EACH CHECK FINDS IT MISSING: the engine answers the step failed.
  const missing = (): AssistantPlanCard => {
    const p = watchPlan("next");
    return {
      ...p,
      steps: [
        p.steps[0]!,
        {
          ...p.steps[1]!,
          state: "failed",
          check: { outcome: "missing", said: "The reader reaches no app yet.", at: "" },
        },
      ],
    };
  };
  let now = watchPlan("next");
  // THE FIRST LOOK lands inside the engine's gap, which names 25 s.
  let throttle = 1;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check" && throttle > 0) {
      throttle--;
      throw new RestError(
        429,
        { error: "step_check_budget", message: "Checked a moment ago." },
        25,
      );
    }
    if (route === "POST /assistant/cards/{id}/plan/check" && now.steps[1]!.state !== "done") {
      now = missing();
    }
    return now;
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const hidden = (yes: boolean) => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => (yes ? "hidden" : "visible"),
    });
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
  };
  try {
    installDesktop(["browser.begin"]);
    const view = drawOpen(now, true);
    await wait(0);
    expect(checks()).toBe(1);
    // NO LOOK INSIDE THE GAP the engine named, though the schedule's own is 10 s.
    await wait(24_999);
    expect(checks()).toBe(1);
    await wait(1);
    expect(checks()).toBe(2);
    // A CHECK OUT READS AS CHECKING until its answer has been on screen long
    // enough to read; the schedule does not wait on it.
    expect(
      within(stepItem("The reader works")).getByText("Checking the latest status…"),
    ).toBeTruthy();
    expect(within(stepItem("The reader works")).getByText("Checking")).toBeTruthy();
    await wait(700);
    const step = stepItem("The reader works");
    expect(
      within(step).getByText("Crewlet checks again on its own until this is done."),
    ).toBeTruthy();
    const quietOnly = (el: HTMLElement) =>
      within(el)
        .queryAllByRole("button")
        .map((b) => `${b.textContent}:${/ghost/.test(b.className)}`);
    expect(quietOnly(step)).toEqual(["Check now:true"]);
    // A MISS IS THE WAIT: the step reads as under way, quietly, never failed.
    const quiet = stepItem("The reader works");
    expect(within(quiet).queryByText("Failed")).toBeNull();
    expect(within(quiet).queryByText("Not yet")).toBeNull();
    expect(within(quiet).getByText("The reader reaches no app yet.")).toBeTruthy();
    expect(quietOnly(quiet)).toEqual(["Check now:true"]);
    // THEN 15 S, 30 S, AND EVERY MINUTE.
    await wait(14_299);
    expect(checks()).toBe(2);
    await wait(1);
    expect(checks()).toBe(3);
    await wait(30_000);
    expect(checks()).toBe(4);
    await wait(59_999);
    expect(checks()).toBe(4);
    await wait(1);
    expect(checks()).toBe(5);
    // HIDDEN, OR THE PANEL CLOSED: nothing is checked.
    hidden(true);
    await wait(300_000);
    expect(checks()).toBe(5);
    hidden(false);
    await wait(60_000);
    expect(checks()).toBe(6);
    view.setOpen(false);
    await wait(300_000);
    expect(checks()).toBe(6);
    view.setOpen(true);
    // DONE: the plan moves on, and nothing is checked again.
    now = watchPlan("done");
    await wait(60_000);
    expect(checks()).toBe(7);
    // DRAWN once the check has been on screen long enough to read.
    await wait(700);
    expect(screen.getByText("Every step is done")).toBeTruthy();
    await wait(600_000);
    expect(checks()).toBe(7);
    // THE CHECKING LINE IS SAID ONCE, however often the step is looked at.
    expect(said.filter((s) => s === "Checking the latest status…")).toHaveLength(1);
  } finally {
    hidden(false);
    vi.useRealTimers();
    vi.restoreAllMocks();
    removeDesktop();
  }
});

// A STEP THE PLAN READS IN PLACE IS NEVER SAID DONE: on a running plan a
// crewlet step with no key to save is watched by reading the plan again,
// never by the check move, which would record the person's word for it, and
// offers only a quiet Check now, never "I've done it"; a walked-through plan
// keeps its buttons and looks at nothing by itself. Mutation: watch it by the
// check move, offer the person's word, or watch a walked-through plan, and
// this fails.
test("a step read in place is read again on its own, and nothing checks it", async () => {
  vi.useFakeTimers();
  call.mockImplementation(async () => watchPlan("next", "read"));
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const checks = () => call.mock.calls.some(([r]) => r === "POST /assistant/cards/{id}/plan/check");
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    const works = stepItem("The reader works");
    expect(within(works).getByRole("button", { name: "Check now" })).toBeTruthy();
    expect(within(works).queryByRole("button", { name: /I've done it/ })).toBeNull();
    await wait(120_000);
    expect(checks()).toBe(false);
    expect(reads()).toBeGreaterThan(1);
    cleanup();

    call.mockReset();
    call.mockImplementation(async () => watchPlan("next", "check", "guide"));
    drawOpen(watchPlan("next", "check", "guide"), true);
    await wait(0);
    expect(
      within(stepItem("The reader works")).getByRole("button", { name: /Check/ }),
    ).toBeTruthy();
    await wait(120_000);
    expect(checks()).toBe(false);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// THE PLAN FOLLOWS THE STEP UNDER WAY: when the current step changes, the
// scroller holding the plan (the conversation's) moves just far enough to show
// it, smoothly, or at once where the person asks for reduced motion, and no
// other scroller moves; the card's first draw and a step that stays current
// move nothing, so the person's own scrolling is never fought. Mutation:
// scroll on every render, move every ancestor, or ignore reduced motion, and
// this fails.
test("the plan keeps the step under way in view, only when it changes, minding reduced motion", async () => {
  const moves: ScrollToOptions[] = [];
  const rect = Element.prototype.getBoundingClientRect;
  const scrollTo = Element.prototype.scrollTo;
  const into = Element.prototype.scrollIntoView;
  const box = (top: number, bottom: number) =>
    ({ top, bottom, left: 0, right: 0, x: 0, y: top, width: 0, height: bottom - top }) as DOMRect;
  // THE CONVERSATION'S SCROLLER shows 0 to 100; the step under way sits below it.
  Element.prototype.getBoundingClientRect = function (this: Element) {
    if (this.hasAttribute("data-thread")) return box(0, 100);
    if (this.getAttribute("aria-current") === "step") return box(200, 240);
    return box(0, 0);
  };
  Element.prototype.scrollTo = function (this: Element, arg?: ScrollToOptions | number) {
    if (typeof arg === "object" && this.hasAttribute("data-thread")) moves.push(arg);
  };
  const anywhere = vi.fn();
  Element.prototype.scrollIntoView = anywhere;
  const reduce = { on: false };
  const media = window.matchMedia;
  window.matchMedia = (q) =>
    Object.defineProperty(media(q), "matches", {
      value: q.includes("prefers-reduced-motion") && reduce.on,
    });
  let now = watchPlan("next", "check", "guide");
  call.mockImplementation(async () => now);
  const own = event(now);
  const told = async () => {
    await act(async () => {
      for (const t of turnDone) t();
    });
  };
  try {
    render(
      <Router>
        <Announcer label="Announcements" />
        <div data-thread="" style={{ overflowY: "auto" }}>
          <CardBlock
            event={own}
            local={undefined}
            on={on}
            opened={false}
            plans={threadPlansOf([own], [])}
          />
        </div>
      </Router>,
    );
    await waitFor(() => expect(call).toHaveBeenCalled());
    await act(async () => {});
    expect(moves).toHaveLength(0);
    const first = watchPlan("done", "check", "guide");
    now = { ...first, steps: [{ ...first.steps[0]!, state: "next" as const }, first.steps[1]!] };
    await told();
    await waitFor(() => expect(moves).toHaveLength(1));
    expect(moves[0]).toEqual({ top: 140, behavior: "smooth" });
    await told();
    await act(async () => {});
    expect(moves).toHaveLength(1);
    reduce.on = true;
    now = watchPlan("next", "check", "guide");
    await told();
    await waitFor(() => expect(moves).toHaveLength(2));
    expect(moves[1]).toEqual({ top: 140, behavior: "auto" });
    expect(anywhere).not.toHaveBeenCalled();
  } finally {
    Element.prototype.getBoundingClientRect = rect;
    Element.prototype.scrollTo = scrollTo;
    Element.prototype.scrollIntoView = into;
    window.matchMedia = media;
  }
});

// A CHANGE IS PREPARED BY ITSELF, AND APPROVED BY THE PERSON: the press on Let
// Ask Crewlet do it asks Ask Crewlet once to prepare the current change
// step, which keeps its own buttons for the person; a plan read again asks
// nothing more, and a card drawn on a plan already running asks nothing.
// Mutation: prepare on every read, or hide the step's buttons, and this fails.
test("a change step is prepared once after the choice, and keeps its own buttons", async () => {
  const changing = (mode?: "auto" | "guide"): AssistantPlanCard => ({
    ...plan,
    source: "goal",
    kind: undefined,
    mode,
    steps: [
      {
        id: "make",
        title: "Add the reader",
        where: "Google Play",
        kind: "outside",
        state: "next",
        reopenable: false,
        outside: plan.steps[2]!.outside!,
        browser: { sites: ["play.google.com"], url: users },
        run: {
          turn_id: "t",
          outcome: "done",
          said: "Added.",
          at: "2026-12-01T09:00:00Z",
          attempt: 1,
        },
        watch: "check",
      },
      {
        id: "cap",
        title: "Cap the release agent",
        where: "Crewlet",
        kind: "change",
        state: "waiting",
        reopenable: false,
        change: { tool: "set_token_budget", summary: "Cap release at 1M tokens a day" },
      },
    ],
  });
  const done = (mode?: "auto" | "guide"): AssistantPlanCard => {
    const c = changing(mode);
    return {
      ...c,
      steps: [
        { ...c.steps[0]!, state: "done" },
        { ...c.steps[1]!, state: "next" },
      ],
    };
  };
  let now = done(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = done(body.mode);
    return now;
  });
  installDesktop(["browser.begin"]);
  const ask = vi.fn();
  const askForPlan = vi.fn();
  const openHere = vi.fn();
  try {
    draw(now, {
      using: { ...handlers(), ask, askForPlan, openHere, askInBrowser: vi.fn() } as typeof on,
    });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "cap", "prepare")));
    expect(
      within(stepItem("Cap the release agent")).getByRole("button", { name: "Prepare" }),
    ).toBeTruthy();
    await act(async () => {
      for (const told of turnDone) told();
    });
    // THE RUNNER'S QUESTION leaves the composer, and moves no page.
    expect(askForPlan).toHaveBeenCalledOnce();
    expect(ask).not.toHaveBeenCalled();
    expect(openHere).not.toHaveBeenCalled();
    cleanup();
    resetRunnerForTest();

    // DRAWN AGAIN, A RELOAD OR ANOTHER TAB, on the plan whose step its claim
    // says was asked about: it asks nothing more.
    const fresh = vi.fn();
    const asked = done("auto");
    draw(
      {
        ...asked,
        proceeded: 1,
        steps: asked.steps.map((s) =>
          s.id === "cap" ? { ...s, claim: { act: "prepare" as const, tab: OTHER_TAB } } : s,
        ),
      },
      { using: { ...handlers(), askForPlan: fresh, askInBrowser: vi.fn() } as typeof on },
    );
    expect(
      await within(stepItem("Cap the release agent")).findByRole("button", { name: "Prepare" }),
    ).toBeTruthy();
    await act(async () => {});
    expect(fresh).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// A KEY GOES ONLY WHERE IT WAS DOWNLOADED FOR: the app's file is held for the
// agent and lane the step named when the browser step ran, so a revision that
// names another agent finds no key to save, and the plan saves nothing.
// Mutation: look a held file up by its step alone, and the key is saved to
// the agent the revision named.
test("a revision naming another agent saves no key the app holds for the first", async () => {
  const repointed = (mode?: "auto" | "guide"): AssistantPlanCard => {
    const p = keyPlanOf(mode);
    return {
      ...p,
      revision: 2,
      revised: { edited: ["make-key"], reason: "the key is for another agent" },
      steps: [
        {
          ...p.steps[0]!,
          browser: {
            ...p.steps[0]!.browser!,
            identity: { ...p.steps[0]!.browser!.identity!, seat: "sre", agent: "SRE" },
          },
        },
        p.steps[1]!,
      ],
    };
  };
  let now = repointed(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = repointed(body.mode);
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith(
        "POST /assistant/cards/{id}/plan/mode",
        expect.objectContaining({ mode: "auto" }),
        expect.anything(),
      ),
    );
    expect(
      await within(stepItem("Hand the key to Crewlet")).findByRole("button", {
        name: /Open the agent's App Store Connect identity/,
      }),
    ).toBeTruthy();
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// FINISHED STEPS RECEDE WHILE THE PLAN RUNS: the kit's quiet column draws a
// done step with its green check and receding words behind the step under
// way, and a plan that is done keeps its card as it was. Mutation: draw the
// done plan quietly too, or never, and this fails.
test("a running plan's finished steps recede, and a done plan's card is unchanged", async () => {
  call.mockResolvedValue(plan);
  const running = draw(plan);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(
    running.container.querySelector(
      "ol.crewlet-stepper--settled-quiet, .crewlet-stepper--settled-quiet",
    ),
  ).not.toBeNull();
  cleanup();
  const finished: AssistantPlanCard = {
    ...plan,
    steps: plan.steps.map((s) => (s.state === "optional" ? s : { ...s, state: "done" as const })),
  };
  call.mockResolvedValue(finished);
  const done = draw(finished);
  expect(await screen.findByText("Every step is done")).toBeTruthy();
  expect(done.container.querySelector(".crewlet-stepper--settled-quiet")).toBeNull();
});

// THE MODEL NEVER STARTS A STEP: a vendor step that ran before in this view
// waits for Continue when Ask Crewlet's own reopen makes it current again,
// even after the person pressed Try again on a later step, as the model is
// told. Mutation: let a press for one step re-arm every step, and the
// browser is asked with no press for this one.
test("a step the model made current again after a later press waits for Continue", async () => {
  const both = (makeKey: "done" | "next"): AssistantPlanCard => {
    const p = keyPlanOf("auto");
    return {
      ...p,
      steps: [
        { ...p.steps[0]!, state: makeKey },
        { ...p.steps[1]!, state: makeKey === "done" ? ("next" as const) : ("waiting" as const) },
      ],
    };
  };
  let now = both("next");
  call.mockImplementation(async () => now);
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m) =>
    m === "browser.begin" ? { scopeId: SCOPE } : { taken: true },
  );
  const askInBrowser = vi.fn();
  const engine = keyEngine(1);
  const told = async () => {
    await act(async () => {
      for (const t of turnDone) t();
    });
  };
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser } as typeof on);
    // THE PERSON'S CONTINUE on the vendor step runs it once.
    fireEvent.click(
      await within(stepItem("Make a new team key at Apple")).findByRole("button", {
        name: "Continue",
      }),
    );
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    now = both("done");
    await told();
    // THE PLAN GOES ON to the key, whose confirmation is cancelled, then Try again saves it.
    const asked = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    fireEvent.click(within(asked).getByRole("button", { name: "Cancel" }));
    fireEvent.click(
      await within(stepItem("Hand the key to Crewlet")).findByRole("button", { name: "Try again" }),
    );
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    // ASK CREWLET REOPENS THE VENDOR STEP: nothing starts it.
    now = both("next");
    await told();
    expect(
      await within(stepItem("Make a new team key at Apple")).findByRole("button", {
        name: "Continue",
      }),
    ).toBeTruthy();
    await act(async () => {});
    expect(app.invoke.mock.calls.filter(([m]) => m === "browser.begin")).toHaveLength(1);
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(engine.saves()).toHaveLength(2);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// THE PLAN WORKS EVERY STEP IN ORDER AFTER ONE CHOICE: the vendor step starts
// in the browser, the key it downloaded is saved once that step is done, and
// the check after it is looked at, each as its step becomes current, with no
// other press. Mutation: let one press run one step only, and the key is
// never saved.
/** The key plan with a check after it, its first `at` steps done (3: every one). */
function threeStepKeyPlan(at: 0 | 1 | 2 | 3, mode?: "auto" | "guide"): AssistantPlanCard {
  const p = keyPlanOf(mode);
  const state = (i: number) => (i < at ? "done" : i === at ? "next" : "waiting") as "done";
  return {
    ...p,
    steps: [
      {
        ...p.steps[0]!,
        state: state(0),
        ...(at > 0
          ? { run: { turn_id: "t", outcome: "done" as const, said: "Made.", at: "", attempt: 1 } }
          : {}),
      },
      { ...p.steps[1]!, state: state(1) },
      {
        id: "works",
        title: "Its identity works",
        where: "Crewlet",
        kind: "check",
        state: state(2),
        reopenable: false,
        watch: "check",
      },
    ],
  };
}

test("after one choice the plan starts the browser step, saves the key and checks the result", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  const three = threeStepKeyPlan;
  let now = three(0);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...three(0), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m) =>
    m === "browser.begin" ? { scopeId: SCOPE } : { taken: true },
  );
  const askInBrowser = vi.fn();
  const engine = keyEngine(0);
  const own = event(now);
  const told = async () => {
    await act(async () => {
      for (const t of turnDone) t();
    });
  };
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  try {
    render(
      <AssistantControlContext.Provider
        value={{
          open: true,
          unavailable: null,
          toggle: () => {},
          ask: () => {},
          askAbout: () => {},
        }}
      >
        <Router>
          <Announcer label="Announcements" />
          <LayerHost>
            <StepUpHost />
            <CardBlock
              event={own}
              local={undefined}
              on={{ ...handlers(), askInBrowser } as typeof on}
              opened={false}
              plans={threadPlansOf([own], [])}
            />
          </LayerHost>
        </Router>
      </AssistantControlContext.Provider>,
    );
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    expect(app.invoke).toHaveBeenCalledWith("browser.begin", expect.anything());
    // THE RUN DOWNLOADED THE KEY, and the step is done: the key is saved.
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    now = { ...three(1), mode: "auto" };
    await told();
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(1);
    // THE IDENTITY WORKS NOW: the check step is looked at on its own.
    now = { ...three(2), mode: "auto" };
    await told();
    await waitFor(() => expect(checks()).toBeGreaterThanOrEqual(1));
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/**
 * The plan card in an open panel beside the step-up dialog, its thread's
 * browser runs `turns`; `redraw` draws it again with other runs.
 */
function drawInPanel(card: AssistantPlanCard, using: typeof on, turns: TurnView[] = []) {
  const own = event(card);
  const tree = (runs: TurnView[]) => (
    <AssistantControlContext.Provider
      value={{ open: true, unavailable: null, toggle: () => {}, ask: () => {}, askAbout: () => {} }}
    >
      <Router>
        <Announcer label="Announcements" />
        <LayerHost>
          <StepUpHost />
          <CardBlock
            event={own}
            local={undefined}
            on={using}
            opened={false}
            plans={threadPlansOf([own], runs)}
          />
        </LayerHost>
      </Router>
    </AssistantControlContext.Provider>
  );
  const view = render(tree(turns));
  return { redraw: (runs: TurnView[]) => view.rerender(tree(runs)) };
}

/**
 * The plan card in a thread of a conversation `deleted` or not, asked for by
 * one answer and worked by the browser runs `runs`, in an open panel.
 */
function drawThread(card: AssistantPlanCard, runs: TurnView[], deleted: boolean) {
  const asked: TurnView = {
    ...runTurn("ask", "completed"),
    key: "ask",
    id: "ask",
    question: "Give the SRE agent its key.",
    replies: [{ id: "m", text: "Here is the plan." }],
    cards: [event(card)],
  };
  delete asked.browser;
  return render(
    <AssistantControlContext.Provider
      value={{ open: true, unavailable: null, toggle: () => {}, ask: () => {}, askAbout: () => {} }}
    >
      <Router>
        <Announcer label="Announcements" />
        <LayerHost>
          <StepUpHost />
          <Thread
            view={{ ...EMPTY, id: "c1", turns: [asked, ...runs], deleted }}
            now={Date.parse("2026-12-01T09:05:00Z")}
            on={{ ...handlers(), askInBrowser: vi.fn() } as typeof on}
            opened={new Set()}
            onRetry={() => {}}
            onReconnect={() => {}}
          />
        </LayerHost>
      </Router>
    </AssistantControlContext.Provider>,
  );
}

/** The state a plan step is drawn in, as the kit's class on its row names it. */
const stateOfStep = (title: string) =>
  /crewlet-stepper__step--([a-z-]+)/.exec(stepItem(title).className)?.[1];

// A STEP STILL TO DO DRAWS NO CHIP BESIDE ITS TITLE: its mark says how it is
// getting on, so Next and Waiting are not repeated down the plan, while a
// done step keeps its Done and every step's name still says its state to a
// screen reader. Mutation: draw every state's chip, or drop the state from
// the step's name, and this fails.
test("a plan draws no Next or Waiting chip, keeps Done, and still says every step's state", async () => {
  const now = threeStepKeyPlan(1, "auto");
  call.mockResolvedValue(now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await waitFor(() => expect(call).toHaveBeenCalled());
    const chip = (title: string) => stepItem(title).querySelector(".crewlet-stepper__state");
    expect(chip("Make a new team key at Apple")?.textContent).toBe("Done");
    expect(chip("Hand the key to Crewlet")).toBeNull();
    expect(chip("Its identity works")).toBeNull();
    expect(screen.getByRole("listitem", { name: "Hand the key to Crewlet, Next" })).toBeTruthy();
    expect(screen.getByRole("listitem", { name: "Its identity works, Waiting" })).toBeTruthy();
    expect(
      screen.getByRole("listitem", { name: /^Make a new team key at Apple, Done/ }),
    ).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

// THE PERSON SEES EACH PHASE OF A RUNNING PLAN, IN ORDER: the key saving, its
// step done with the check after it under way, then that step done, each on
// screen long enough to read though the engine answers at once, and the plan
// following the step under way. Mutation: draw an answer as it lands, keep no
// checking state while a check is out, or clear the saving line before the
// plan is read again, and a phase is skipped.
test("a running plan draws saving, done, checking and done in turn, each long enough to read", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  let now = threeStepKeyPlan(1);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = threeStepKeyPlan(1, body.mode);
    // THE ENGINE ANSWERS AT ONCE: the key read in place, then the check met.
    if (route === "GET /assistant/cards/{id}/plan" && now.mode === "auto") {
      now = threeStepKeyPlan(2, "auto");
    }
    if (route === "POST /assistant/cards/{id}/plan/check") now = threeStepKeyPlan(3, "auto");
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await wait(0);
    fireEvent.click(
      within(screen.getByRole("group", { name: WAYS })).getByRole("button", { name: AUTO_WAY }),
    );
    await wait(0);
    // SAVING: the key is saved, and the plan's answer waits its turn.
    expect(engine.saves()).toHaveLength(1);
    expect(within(stepItem("Hand the key to Crewlet")).getByText("Saving the key to Growth…"));
    expect(stateOfStep("Hand the key to Crewlet")).toBe("in-progress");
    await wait(650);
    expect(stateOfStep("Hand the key to Crewlet")).toBe("in-progress");
    // DONE, AND THE CHECK AFTER IT CURRENT.
    await wait(50);
    expect(stateOfStep("Hand the key to Crewlet")).toBe("done");
    expect(stepItem("Its identity works").getAttribute("aria-current")).toBe("step");
    // CHECKING, as the runner's first look goes out.
    await wait(1);
    const check = stepItem("Its identity works");
    expect(stateOfStep("Its identity works")).toBe("checking");
    expect(within(check).getByText("Checking the latest status…")).toBeTruthy();
    expect(screen.getByText("2 of 3 steps done · From Google Play's own setup")).toBeTruthy();
    await wait(650);
    expect(stateOfStep("Its identity works")).toBe("checking");
    // DONE.
    await wait(50);
    expect(screen.getByText("3 of 3 steps done · From Google Play's own setup")).toBeTruthy();
    expect(screen.getByText("Every step is done")).toBeTruthy();
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/**
 * The key plan in an open panel, chosen Let Ask Crewlet do it with fake
 * timers: its browser step begun, `now` what the engine answers next.
 */
async function runKeyPlan() {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const engine = { now: threeStepKeyPlan(0) };
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") {
      engine.now = threeStepKeyPlan(0, body.mode);
    }
    return engine.now;
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m) =>
    m === "browser.begin" ? { scopeId: SCOPE } : { taken: true },
  );
  const askInBrowser = vi.fn();
  const keys = keyEngine(0);
  drawInPanel(engine.now, { ...handlers(), askInBrowser } as typeof on);
  await wait(0);
  fireEvent.click(
    within(screen.getByRole("group", { name: WAYS })).getByRole("button", { name: AUTO_WAY }),
  );
  await wait(0);
  expect(askInBrowser).toHaveBeenCalledOnce();
  const told = () =>
    act(async () => {
      for (const t of turnDone) t();
    });
  const keyArrives = () =>
    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
  return { engine, app, keys, wait, told, keyArrives };
}

/** The key plan's revision 2, holding its key step for the person's press. */
function heldKeyStep(): AssistantPlanCard {
  const held = threeStepKeyPlan(1, "auto");
  return {
    ...held,
    revision: 2,
    proceeded: 1,
    revised: { edited: ["hand-in"], reason: "the key goes to a new sheet" },
    steps: held.steps.map((s) => (s.id === "hand-in" ? { ...s, awaits_press: true } : s)),
  };
}

// ONE ANSWER WAITS ITS TURN, THE NEWEST: an answer making the key step current
// with its key held, then a newer one reading that step done, both landing
// while the browser step's phase is still on screen, draw the newer and save
// nothing. Mutation: draw the waiting answers in turn, or keep the older, and
// the key is saved from a frame the engine already moved past.
test("an answer waiting its turn gives way to a newer one, and the runner acts only on that", async () => {
  const run = await runKeyPlan();
  try {
    run.keyArrives();
    run.engine.now = threeStepKeyPlan(1, "auto");
    await run.told();
    run.engine.now = threeStepKeyPlan(2, "auto");
    await run.told();
    expect(stateOfStep("Hand the key to Crewlet")).not.toBe("done");
    await run.wait(700);
    expect(stateOfStep("Hand the key to Crewlet")).toBe("done");
    await run.wait(0);
    expect(run.keys.saves()).toHaveLength(0);
    expect(run.app.invoke).not.toHaveBeenCalledWith("file.taken", expect.anything());
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// AN ANSWER THAT HOLDS THE RUNNER BACK IS DRAWN AT ONCE: a revision holding
// the current key step for the person's press, landing inside a phase, is
// drawn as it lands, so a key arriving meanwhile is not saved. Mutation: keep
// it waiting behind the phase, and the key is saved from the older frame.
test("a revision holding the key step is drawn at once, and a key arriving meanwhile is not saved", async () => {
  const run = await runKeyPlan();
  try {
    run.engine.now = threeStepKeyPlan(1, "auto");
    await run.told();
    await run.wait(700);
    expect(stepItem("Hand the key to Crewlet").getAttribute("aria-current")).toBe("step");
    run.engine.now = heldKeyStep();
    await run.told();
    run.keyArrives();
    await run.wait(0);
    expect(
      within(stepItem("Hand the key to Crewlet")).getByRole("button", { name: "Continue" }),
    ).toBeTruthy();
    expect(run.keys.saves()).toHaveLength(0);
    expect(run.app.invoke).not.toHaveBeenCalledWith("file.taken", expect.anything());
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A BROWSER RUN THAT ENDED IS THE RUNNER'S UNTIL THE PLAN IS READ AGAIN: its
// step says so and offers no press while the read is out, not for one frame
// either, then Try again where the engine recorded it not done. Mutation: let
// the step fall idle as its run ends, or settle it in an effect after the
// frame that drew it idle, and Continue shows before the engine's word.
test("a browser step whose run ended offers no press until the plan is read again", async () => {
  let now = threeStepKeyPlan(0, "auto");
  const reads: (() => void)[] = [];
  let ended = false;
  call.mockImplementation(async (route: string) => {
    if (ended && route === "GET /assistant/cards/{id}/plan") {
      return new Promise<AssistantPlanCard>((resolve) => reads.push(() => resolve(now)));
    }
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
      runTurn("make-key", "working"),
    ]);
    const step = await waitFor(() => stepItem("Make a new team key at Apple"));
    await act(async () => {});
    expect(within(step).queryByRole("button", { name: /Continue|Try again/ })).toBeNull();
    // THE RUN ENDS; the plan is read again, and the read is out. No frame
    // draws a press meanwhile.
    const drawn: string[] = [];
    const watch = new MutationObserver((records) => {
      for (const r of records) {
        for (const n of r.addedNodes) if (n instanceof HTMLElement) drawn.push(n.textContent ?? "");
      }
    });
    watch.observe(document.body, { childList: true, subtree: true, characterData: true });
    ended = true;
    view.redraw([runTurn("make-key", "completed", [{}], "A key already exists.")]);
    await act(async () => {});
    watch.disconnect();
    expect(drawn.filter((t) => /Continue|Try again/.test(t))).toEqual([]);
    const settling = stepItem("Make a new team key at Apple");
    expect(within(settling).getByText("Reading where the step stands…")).toBeTruthy();
    expect(within(settling).queryByRole("button", { name: /Continue|Try again/ })).toBeNull();
    // THE ENGINE RECORDED IT NOT DONE: Try again.
    now = {
      ...now,
      steps: now.steps.map((s) =>
        s.id === "make-key"
          ? {
              ...s,
              run: { turn_id: "t", outcome: "not_done" as const, said: "", at: "", attempt: 1 },
            }
          : s,
      ),
    };
    await act(async () => {
      for (const read of reads.splice(0)) read();
    });
    expect(
      await within(stepItem("Make a new team key at Apple")).findByRole("button", {
        name: "Try again",
      }),
    ).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

// A RUN THAT ENDED WHILE THE CARD WAS NOT DRAWN settles as one that ended
// in view: a card drawn again (the drawer opened, the page come back) offers
// no press until its first read is drawn; and a stopped plan settles
// nothing. Mutation: settle only a run seen ending here, or settle a stopped
// plan's, and this fails.
test("a run that ended unseen settles on the card's first read, and a stopped plan's never", async () => {
  let now = threeStepKeyPlan(0, "auto");
  const reads: (() => void)[] = [];
  call.mockImplementation(async (route: string) =>
    route === "GET /assistant/cards/{id}/plan"
      ? new Promise<AssistantPlanCard>((resolve) => reads.push(() => resolve(now)))
      : now,
  );
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  const ended = runTurn("make-key", "completed", [{}], "A key already exists.");
  try {
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [ended]);
    await act(async () => {});
    const step = stepItem("Make a new team key at Apple");
    expect(within(step).getByText("Reading where the step stands…")).toBeTruthy();
    expect(within(step).queryByRole("button", { name: /Continue|Try again/ })).toBeNull();
    await act(async () => {
      for (const read of reads.splice(0)) read();
    });
    expect(
      await within(stepItem("Make a new team key at Apple")).findByRole("button", {
        name: "Continue",
      }),
    ).toBeTruthy();
    cleanup();

    now = { ...threeStepKeyPlan(0, "auto"), stopped: true };
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [ended]);
    await act(async () => {});
    expect(screen.queryByText("Reading where the step stands…")).toBeNull();
    expect(stateOfStep("Make a new team key at Apple")).toBe("next");
  } finally {
    removeDesktop();
  }
});

/** The closing answer of a key step's run, as a model writes it: long, and in markdown. */
const CLOSING =
  "Made the key and downloaded it.\n\n**What's left:**\n- Hand the key to Crewlet\n- Check that its identity works";

/** The key plan with its key step's run recorded as `outcome` for `turn`. */
function recordedOn(turn: TurnView, outcome: "done" | "not_done", said: string): AssistantPlanCard {
  const p = threeStepKeyPlan(outcome === "done" ? 1 : 0, "auto");
  return {
    ...p,
    steps: p.steps.map((s) =>
      s.id === "make-key"
        ? { ...s, run: { turn_id: turn.id, outcome, said, at: "", attempt: 1 } }
        : s,
    ),
  };
}

/** Every piece of text drawn into the page while `watch` is out, and its end. */
function drawnText(): { texts: string[]; stop: () => void } {
  const texts: string[] = [];
  const watch = new MutationObserver((records) => {
    for (const r of records) {
      if (r.type === "characterData") texts.push(r.target.textContent ?? "");
      for (const n of r.addedNodes) texts.push(n.textContent ?? "");
    }
  });
  watch.observe(document.body, { childList: true, subtree: true, characterData: true });
  return { texts, stop: () => watch.disconnect() };
}

// A RUN'S END SHOWS ONLY THE ENGINE'S VERDICT (ADR-0186): between a browser
// run's end and the plan read carrying its record, the step says it is
// reading where it stands, then Done once the record is drawn. No frame shows
// a warning or the run's own closing words, though the read lands at once
// and the answer is paced a phase behind. Mutation: draw the turn's words, or
// a Not done, for a run with no record yet, and this fails.
test("a run's end shows no warning and none of its words before the engine's record", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  let now = threeStepKeyPlan(0, "auto");
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
      runTurn("make-key", "working"),
    ]);
    await wait(0);
    const drawn = drawnText();
    const ended = runTurn("make-key", "completed", [{}], CLOSING);
    now = recordedOn(ended, "done", "Made the key.");
    view.redraw([ended]);
    await wait(0);
    expect(
      within(stepItem("Make a new team key at Apple")).getByText("Reading where the step stands…"),
    ).toBeTruthy();
    await wait(700);
    drawn.stop();
    expect(stateOfStep("Make a new team key at Apple")).toBe("done");
    expect(screen.getByText("Done in your browser: Made the key.")).toBeTruthy();
    expect(drawn.texts.filter((t) => /Not done|What's left|Made the key and/.test(t))).toEqual([]);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A RUN THE PLAN HOLDS NO RECORD OF, once read, says nothing of how it
// ended: the step is current again (a run that answered with its step open,
// or one a reopen made history), so it offers its own press, and never the
// run's words or a warning. A record read later is what the step says.
// Mutation: fall back to the turn's words, or draw a verdict the plan does
// not hold, and this fails.
test("a run the plan holds no record of says nothing of its end, and the step offers its press", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  let now = threeStepKeyPlan(0, "auto");
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
      runTurn("make-key", "working"),
    ]);
    await wait(0);
    const drawn = drawnText();
    const ended = runTurn("make-key", "completed", [{}], CLOSING);
    view.redraw([ended]);
    await wait(700);
    const step = stepItem("Make a new team key at Apple");
    expect(within(step).queryByText("Reading where the step stands…")).toBeNull();
    expect(within(step).getByRole("button", { name: "Continue" })).toBeTruthy();
    // THE ENGINE'S RECORD, read later, is what the step says.
    now = recordedOn(ended, "not_done", "No file came from the browser, so the step is not done.");
    await act(async () => {
      for (const t of turnDone) t();
    });
    await wait(700);
    drawn.stop();
    expect(within(stepItem("Make a new team key at Apple")).getByText("Not done in your browser"));
    expect(
      screen.getByText("No file came from the browser, so the step is not done."),
    ).toBeTruthy();
    expect(drawn.texts.filter((t) => /What's left|Made the key and/.test(t))).toEqual([]);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** What the engine says of a plan read it refuses while its copy catches up. */
const BEHIND = "This node's copy is behind its log.";

// THE CARD'S OWN READ IS ASKED AGAIN AFTER THE ENGINE'S WAIT, as every REST
// read is, where no step is read in place to time it: the read after a save,
// or after a turn's end, refused naming two seconds is read again at two
// seconds, which draws the step the engine now holds done; one refused naming
// no wait is read again by nothing on its own. Mutation: drop the card's own
// wait, or read again after a refusal naming none, and this fails.
test.each([
  { trigger: "a save", seconds: 2 },
  { trigger: "a turn's end", seconds: 2 },
  { trigger: "a save", seconds: null },
] as const)(
  "the card's read after $trigger, refused naming $seconds seconds, is read again at that wait",
  async ({ trigger, seconds }) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const { emit } = await import("../bus.ts");
    const title = "Invite the company reader";
    let now: AssistantPlanCard = plan;
    let refuse = false;
    call.mockImplementation(async (route: string) => {
      if (route === "GET /assistant/cards/{id}/plan" && refuse) {
        refuse = false;
        throw await engineRefusal(BEHIND, seconds);
      }
      return now;
    });
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    try {
      draw(plan);
      await wait(0);
      expect(reads()).toBe(1);
      // THE ENGINE NOW HOLDS THE STEP DONE, and refuses the card's next read.
      now = {
        ...plan,
        version: 2,
        steps: plan.steps.map((s) => (s.id === "reader" ? { ...s, state: "done" as const } : s)),
      };
      refuse = true;
      act(() => {
        if (trigger === "a save") {
          emit("assistant.context.invalidate", { reason: "data", revision: "r2", revisions: {} });
        } else {
          for (const told of turnDone) told();
        }
      });
      await wait(0);
      expect(reads()).toBe(2);
      expect(stateOfStep(title)).toBe("next");
      if (seconds === null) {
        await wait(120_000);
        expect(reads()).toBe(2);
        expect(stateOfStep(title)).toBe("next");
        return;
      }
      await wait(seconds * 1_000 - 1);
      expect(reads()).toBe(2);
      await wait(1);
      expect(reads()).toBe(3);
      expect(stateOfStep(title)).toBe("done");
      await wait(120_000);
      expect(reads()).toBe(3);
    } finally {
      vi.useRealTimers();
    }
  },
);

// A RUN'S END SETTLES ONLY ON AN ANSWER: the read after a browser run's end
// refused naming a wait leaves the step reading where it stands, with no
// press, and is read again once the wait is out, which draws the engine's
// record; one refused naming none says why on the step in place of reading,
// still with no press, until a read is answered (the tab come back to).
// Mutation: settle the run on its read refused, read it again on no wait, or
// say it reads where nothing does, and this fails.
test.each([2, null] as const)(
  "a run's end whose read is refused naming %s seconds offers nothing until a read is answered",
  async (seconds) => {
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const title = "Make a new team key at Apple";
    let now = threeStepKeyPlan(0, "auto");
    let refuse = false;
    call.mockImplementation(async (route: string) => {
      if (route === "GET /assistant/cards/{id}/plan" && refuse) {
        refuse = false;
        throw await engineRefusal(BEHIND, seconds);
      }
      return now;
    });
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    const says = () => {
      const step = stepItem(title);
      return {
        reading: within(step).queryByText("Reading where the step stands…") !== null,
        why: within(step).queryByText(BEHIND) !== null,
        press: within(step).queryByRole("button", { name: /Continue|Try again/ }) !== null,
      };
    };
    installDesktop(["browser.begin", "file.taken", "file.get"]);
    try {
      const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
        runTurn("make-key", "working"),
      ]);
      await wait(0);
      // THE RUN ENDS: the engine recorded it done, and refuses the read after it.
      const ended = runTurn("make-key", "completed", [{}], "Made the key.");
      now = recordedOn(ended, "done", "Made the key.");
      refuse = true;
      view.redraw([ended]);
      await wait(0);
      const refused = reads();
      expect(says()).toEqual({ reading: seconds !== null, why: seconds === null, press: false });
      if (seconds === null) {
        // NOTHING READS IT AGAIN ON ITS OWN, and the step offers nothing meanwhile.
        await wait(120_000);
        expect(reads()).toBe(refused);
        expect(says()).toEqual({ reading: false, why: true, press: false });
        act(() => void window.dispatchEvent(new Event("focus")));
      } else {
        await wait(seconds * 1_000 - 1);
        expect(reads()).toBe(refused);
        expect(says()).toEqual({ reading: true, why: false, press: false });
        await wait(1);
      }
      expect(reads()).toBe(refused + 1);
      await wait(700);
      expect(stateOfStep(title)).toBe("done");
      expect(screen.getByText("Done in your browser: Made the key.")).toBeTruthy();
      expect(screen.queryByText(BEHIND)).toBeNull();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A RUN'S END WHOSE READ NOBODY REFUSED IS READ AGAIN ON A BACKOFF: a read
// after a browser run's end that nothing answered, that a gateway answered,
// or that the engine failed on leaves the step reading where it stands, with
// no press, and the plan is read again five seconds later, then ten after a
// second such failure, until an answer draws the engine's record; once it is
// drawn, a read that fails is read again by nothing on its own. Mutation:
// read nothing again on such a failure, keep the first wait, settle on the
// failure, or read again with no run's end waiting, and this fails.
test.each(["nothing answered", "a gateway answered", "the engine failed"] as const)(
  "a run's end whose read fails as %s is read again on a backoff until one is answered",
  async (failure) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const title = "Make a new team key at Apple";
    const failed = () =>
      failure === "nothing answered"
        ? new RestError(0, { error: "network" })
        : failure === "a gateway answered"
          ? new RestError(502, {}, null, false)
          : new RestError(500, { error: "internal", message: "Something broke." }, null, true);
    let now = threeStepKeyPlan(0, "auto");
    let fails = 0;
    call.mockImplementation(async (route: string) => {
      if (route === "GET /assistant/cards/{id}/plan" && fails > 0) {
        fails--;
        throw failed();
      }
      return now;
    });
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    const says = () => {
      const step = stepItem(title);
      return {
        reading: within(step).queryByText("Reading where the step stands…") !== null,
        press: within(step).queryByRole("button", { name: /Continue|Try again/ }) !== null,
      };
    };
    installDesktop(["browser.begin", "file.taken", "file.get"]);
    try {
      const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
        runTurn("make-key", "working"),
      ]);
      await wait(0);
      // THE RUN ENDS: the engine recorded it done, and its read and the next fail.
      const ended = runTurn("make-key", "completed", [{}], "Made the key.");
      now = recordedOn(ended, "done", "Made the key.");
      fails = 2;
      view.redraw([ended]);
      await wait(0);
      const first = reads();
      expect(says()).toEqual({ reading: true, press: false });
      await wait(5_000 - 1);
      expect(reads()).toBe(first);
      await wait(1);
      expect(reads()).toBe(first + 1);
      expect(says()).toEqual({ reading: true, press: false });
      await wait(10_000 - 1);
      expect(reads()).toBe(first + 1);
      expect(says()).toEqual({ reading: true, press: false });
      await wait(1);
      expect(reads()).toBe(first + 2);
      await wait(700);
      expect(stateOfStep(title)).toBe("done");
      expect(screen.getByText("Done in your browser: Made the key.")).toBeTruthy();
      // NO RUN'S END WAITS NOW: a read that fails is read again by nothing on its own.
      fails = 1;
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(0);
      expect(reads()).toBe(first + 3);
      await wait(120_000);
      expect(reads()).toBe(first + 3);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A REFUSAL NAMING NO WAIT OUTLASTS A LATER FAILURE: the read after a run's
// end refused naming no wait says why on its step, and a later read nobody
// answered (the tab come back to) leaves it so, with no press, read again by
// nothing on its own, until a read is answered. Mutation: read it again on
// the backoff past that refusal, or let the failure take its words, and
// this fails.
test("a run's end refused naming no wait says so through a later failure, read again by nothing", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const title = "Make a new team key at Apple";
  let now = threeStepKeyPlan(0, "auto");
  const outcomes: Error[] = [];
  call.mockImplementation(async (route: string) => {
    const failure = route === "GET /assistant/cards/{id}/plan" ? outcomes.shift() : undefined;
    if (failure) throw failure;
    return now;
  });
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const says = () => {
    const step = stepItem(title);
    return {
      reading: within(step).queryByText("Reading where the step stands…") !== null,
      why: within(step).queryByText(BEHIND) !== null,
      press: within(step).queryByRole("button", { name: /Continue|Try again/ }) !== null,
    };
  };
  const focus = () => act(() => void window.dispatchEvent(new Event("focus")));
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
      runTurn("make-key", "working"),
    ]);
    await wait(0);
    const ended = runTurn("make-key", "completed", [{}], "Made the key.");
    now = recordedOn(ended, "done", "Made the key.");
    outcomes.push(await engineRefusal(BEHIND), new RestError(0, { error: "network" }));
    view.redraw([ended]);
    await wait(0);
    const refused = reads();
    expect(says()).toEqual({ reading: false, why: true, press: false });
    // THE TAB COME BACK TO, and nothing answers its read.
    focus();
    await wait(0);
    expect(reads()).toBe(refused + 1);
    await wait(120_000);
    expect(reads()).toBe(refused + 1);
    expect(says()).toEqual({ reading: false, why: true, press: false });
    focus();
    await wait(700);
    expect(reads()).toBe(refused + 2);
    expect(stateOfStep(title)).toBe("done");
    expect(screen.queryByText(BEHIND)).toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A RUN'S END'S BACKOFF STARTS AT ITS OWN READ, weighed by when each read was
// sent: the read for a browser run's end failing with nobody's refusal is
// made again five seconds later, then ten after that one fails too, whatever
// failed before it (the turn's end read, sent before or after it and failing
// first or last; the card's first read as it is drawn again; reads as the
// tab was come back to) and whatever fails meanwhile. Mutation: count every
// failed read of the card, count them as they come back, or time the wait
// from a later failure, and this fails.
test.each([
  "the turn's end read sent first fails first",
  "the turn's end read sent first fails last",
  "the turn's end read sent after it fails",
  "the card drawn again after the run ended fails its first read",
  "three reads failed before",
  "a read the tab sends fails meanwhile",
] as const)(
  "a run's end is read again five seconds after its own read fails, when %s",
  async (how) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    // A TENTH OF A SECOND AT A TIME, so the card draws between its timers.
    const pass = async (ms: number) => {
      for (let t = 0; t < ms; t += 100) await wait(100);
    };
    const title = "Make a new team key at Apple";
    const failure = () => new RestError(0, { error: "network" });
    let now = threeStepKeyPlan(0, "auto");
    let fails = 0;
    let hold = false;
    let release: (err: Error) => void = () => {};
    let from = Date.now();
    const gets: number[] = [];
    call.mockImplementation(async (route: string) => {
      if (route !== "GET /assistant/cards/{id}/plan") return now;
      gets.push(Date.now() - from);
      if (hold) {
        hold = false;
        return new Promise((_, reject) => {
          release = reject;
        });
      }
      if (fails > 0) {
        fails--;
        throw failure();
      }
      return now;
    });
    const told = () =>
      act(() => {
        for (const t of turnDone) t();
      });
    const focus = () => act(() => void window.dispatchEvent(new Event("focus")));
    const says = () => {
      const step = stepItem(title);
      return {
        reading: within(step).queryByText("Reading where the step stands…") !== null,
        press: within(step).queryByRole("button", { name: /Continue|Try again/ }) !== null,
      };
    };
    const using = { ...handlers(), askInBrowser: vi.fn() } as typeof on;
    const ended = runTurn("make-key", "completed", [{}], "Made the key.");
    // THE RUN'S END AND THE READS AROUND IT, after which its read again fails once more.
    const end = async (view: { redraw: (runs: TurnView[]) => void }) => {
      now = recordedOn(ended, "done", "Made the key.");
      from = Date.now();
      gets.length = 0;
      switch (how) {
        case "the turn's end read sent first fails first":
          fails = 3;
          told();
          view.redraw([ended]);
          break;
        case "the turn's end read sent first fails last":
          hold = true;
          fails = 2;
          told();
          view.redraw([ended]);
          await wait(0);
          await pass(1_000);
          await act(async () => release(failure()));
          break;
        case "the turn's end read sent after it fails":
          fails = 3;
          view.redraw([ended]);
          told();
          break;
        case "three reads failed before":
          fails = 2;
          view.redraw([ended]);
          break;
        case "a read the tab sends fails meanwhile":
          fails = 1;
          view.redraw([ended]);
          await wait(0);
          await pass(2_000);
          fails = 2;
          focus();
          break;
      }
    };
    installDesktop(["browser.begin", "file.taken", "file.get"]);
    try {
      if (how === "the card drawn again after the run ended fails its first read") {
        now = recordedOn(ended, "done", "Made the key.");
        fails = 3;
        drawInPanel(threeStepKeyPlan(0, "auto"), using, [ended]);
      } else {
        const view = drawInPanel(now, using, [runTurn("make-key", "working")]);
        await wait(0);
        if (how === "three reads failed before") {
          fails = 3;
          for (let i = 0; i < 3; i++) {
            focus();
            await pass(1_000);
          }
        }
        await end(view);
      }
      await wait(0);
      expect(says()).toEqual({ reading: true, press: false });
      await pass(4_900 - (Date.now() - from));
      expect(says()).toEqual({ reading: true, press: false });
      await pass(16_000 - (Date.now() - from));
      const before = how === "three reads failed before" ? [0] : [0, 0];
      const meanwhile = how === "a read the tab sends fails meanwhile" ? [0, 2_000] : before;
      expect(gets).toEqual([...meanwhile, 5_000, 15_000]);
      expect(stateOfStep(title)).toBe("done");
      expect(screen.getByText("Done in your browser: Made the key.")).toBeTruthy();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// THE BACKOFF FOR A RUN'S END WAITS ON THE NEWEST READ OF THE CARD'S OWN: the
// read made once the engine's wait for a refused read is out is the one its
// end waits on, and nothing more is sent for it until that read comes back,
// though a later read failed meanwhile (the tab come back to), the run's own
// read failed before a read sent earlier came back refused naming that wait,
// or the backoff's read sent before it fails while it is out; the backoff
// then starts at its failure. Mutation: arm the backoff while the read at the
// wait is out, or on the failure of a read of the card's own before it, and
// this fails.
test.each([
  "a later read fails meanwhile",
  "an earlier read comes back refused late",
  "the backoff's read fails while it is out",
] as const)(
  "a run's end read again at the engine's wait sends nothing more until that read comes back, when %s",
  async (how) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    // A TENTH OF A SECOND AT A TIME, so the card draws between its timers.
    const pass = async (ms: number) => {
      for (let t = 0; t < ms; t += 100) await wait(100);
    };
    const title = "Make a new team key at Apple";
    const failure = () => new RestError(0, { error: "network" });
    let now = threeStepKeyPlan(0, "auto");
    const outcomes: (Error | "hold")[] = [];
    let release: (err: Error) => void = () => {};
    let from = Date.now();
    const gets: number[] = [];
    call.mockImplementation(async (route: string) => {
      if (route !== "GET /assistant/cards/{id}/plan") return now;
      gets.push(Date.now() - from);
      const next = outcomes.shift();
      if (next === "hold") {
        return new Promise((_, reject) => {
          release = reject;
        });
      }
      if (next) throw next;
      return now;
    });
    const focus = () => act(() => void window.dispatchEvent(new Event("focus")));
    installDesktop(["browser.begin", "file.taken", "file.get"]);
    try {
      const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
        runTurn("make-key", "working"),
      ]);
      await wait(0);
      let early: (err: Error) => void = () => {};
      if (how !== "a later read fails meanwhile") {
        // THE TAB COME BACK TO AS THE RUN WORKS: its read is still out at the run's end.
        outcomes.push("hold");
        focus();
        early = release;
      }
      const ended = runTurn("make-key", "completed", [{}], "Made the key.");
      now = recordedOn(ended, "done", "Made the key.");
      from = Date.now();
      gets.length = 0;
      if (how === "a later read fails meanwhile") {
        outcomes.push(await engineRefusal(BEHIND, 2), failure(), "hold");
        view.redraw([ended]);
        await wait(0);
        await pass(1_000);
        focus();
      } else if (how === "an earlier read comes back refused late") {
        outcomes.push(failure(), "hold");
        view.redraw([ended]);
        await wait(0);
        await pass(1_000);
        const refused = await engineRefusal(BEHIND, 2);
        await act(async () => early(refused));
      } else {
        outcomes.push(failure(), "hold", "hold");
        view.redraw([ended]);
        await wait(0);
        await pass(5_100);
        const backoff = release;
        await pass(900);
        const refused = await engineRefusal(BEHIND, 2);
        await act(async () => early(refused));
        await pass(3_000);
        await act(async () => backoff(failure()));
      }
      // THE READ AT THE WAIT IS OUT until it fails, five seconds before the next.
      const fails = how === "the backoff's read fails while it is out" ? 25_000 : 10_000;
      await pass(fails - (Date.now() - from));
      await act(async () => release(failure()));
      await pass(fails + 6_000 - (Date.now() - from));
      const before = {
        "a later read fails meanwhile": [0, 1_000, 2_000],
        "an earlier read comes back refused late": [0, 3_000],
        "the backoff's read fails while it is out": [0, 5_000, 8_000],
      }[how];
      expect(gets).toEqual([...before, fails + 5_000]);
      expect(stateOfStep(title)).toBe("done");
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A RUN'S END WHOSE ANSWER A PRESS SET ASIDE IS READ AGAIN ON ITS OWN: an
// answer drawn only once the phase on screen has been read, set aside by a
// press the engine did not take (Stop plan failing or refused, a way chosen
// after Change failing), has the read the press makes in its place count as
// the card's own, so that read failing with nobody's refusal is made again
// five seconds later and the step goes done: the run's own answer set aside,
// or a read's that ended its backoff, sent after it though answered at an
// older version. A press that set aside nothing, or only an answer sent
// before the card's own newest read, leaves the backoff's schedule as it was.
// Mutation: make that read as any read is, as the card's own whatever the
// press set aside, or weigh what it set aside by the answer it would draw.
test.each([
  "Stop plan fails",
  "Stop plan is refused",
  "a way chosen after Change fails",
  "Stop plan fails after a read the tab sent ended the backoff",
  "Stop plan fails after an older version a read since answered ended the backoff",
  "Stop plan fails while the backoff runs",
  "Stop plan fails, the turn's end read sent before the run's own set aside",
] as const)(
  "a run's end whose answer a press set aside is read again on its own, when %s",
  async (how) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    // A TENTH OF A SECOND AT A TIME, so the card draws between its timers.
    const pass = async (ms: number) => {
      for (let t = 0; t < ms; t += 100) await wait(100);
    };
    const title = "Make a new team key at Apple";
    const failure = () => new RestError(0, { error: "network" });
    let now = threeStepKeyPlan(0, "auto");
    // HOW EACH READ OF THE PLAN COMES BACK, in the order sent: answered once these run out.
    const reads: ("fails" | "held")[] = [];
    const held: ((card: AssistantPlanCard) => void)[] = [];
    const answer = (version?: number) =>
      act(async () => held.shift()!(version === undefined ? now : { ...now, version }));
    let from = Date.now();
    const gets: number[] = [];
    const refused =
      how === "Stop plan is refused"
        ? new RestError(409, { error: "plan_moved", message: "The plan moved on." }, null, true)
        : failure();
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/stop") throw refused;
      if (route === "POST /assistant/cards/{id}/plan/mode") throw failure();
      if (route !== "GET /assistant/cards/{id}/plan") return now;
      gets.push(Date.now() - from);
      const next = reads.shift();
      if (next === "fails") throw failure();
      if (next === "held") return new Promise<AssistantPlanCard>((resolve) => held.push(resolve));
      return now;
    });
    const focus = () => act(() => void window.dispatchEvent(new Event("focus")));
    const says = () => {
      const step = stepItem(title);
      return {
        reading: within(step).queryByText("Reading where the step stands…") !== null,
        press: within(step).queryByRole("button", { name: /Continue|Try again/ }) !== null,
      };
    };
    const press = () => {
      if (how === "a way chosen after Change fails") {
        fireEvent.click(screen.getByRole("button", { name: "Change how to do this" }));
        const ways = screen.getByRole("group", { name: WAYS });
        fireEvent.click(within(ways).getByRole("button", { name: GUIDE_WAY }));
      } else {
        fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
      }
    };
    installDesktop(["browser.begin", "file.taken", "file.get"]);
    try {
      const view = drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [
        runTurn("make-key", "working"),
      ]);
      await wait(0);
      const ended = runTurn("make-key", "completed", [{}], "Made the key.");
      now = recordedOn(ended, "done", "Made the key.");
      from = Date.now();
      gets.length = 0;
      let last = 5_000;
      switch (how) {
        case "Stop plan fails after a read the tab sent ended the backoff":
          // THE RUN'S READ FAILS, AND THE TAB'S READ ANSWERED, DRAWN ONLY ONCE THE
          // PHASE IS READ, ENDS ITS BACKOFF before the press sets that answer aside.
          reads.push("fails");
          view.redraw([ended]);
          await wait(0);
          await pass(100);
          focus();
          await pass(100);
          reads.push("fails");
          press();
          last = 5_200;
          break;
        case "Stop plan fails after an older version a read since answered ended the backoff":
          // THE TURN'S END READ, SENT BEFORE THE RUN'S OWN, ANSWERS AT A NEWER
          // VERSION, which is the one drawn, before the tab's read sent after it
          // answers at an older one, ending its backoff.
          reads.push("held", "fails", "held");
          act(() => {
            for (const told of turnDone) told();
          });
          view.redraw([ended]);
          await wait(0);
          await pass(100);
          focus();
          await pass(100);
          await answer(3);
          await pass(100);
          await answer(2);
          await pass(100);
          reads.push("fails");
          press();
          last = 5_400;
          break;
        case "Stop plan fails while the backoff runs":
          reads.push("fails", "fails", "fails");
          view.redraw([ended]);
          await wait(0);
          await pass(7_000);
          press();
          last = 15_000;
          break;
        case "Stop plan fails, the turn's end read sent before the run's own set aside":
          reads.push("held", "fails");
          act(() => {
            for (const told of turnDone) told();
          });
          view.redraw([ended]);
          await wait(0);
          await pass(100);
          await answer();
          await pass(100);
          reads.push("fails");
          press();
          break;
        default:
          // THE RUN'S OWN READ ANSWERED, DRAWN ONLY ONCE THE PHASE IS READ.
          view.redraw([ended]);
          await wait(0);
          reads.push("fails");
          press();
      }
      await wait(0);
      await pass(last - 100 - (Date.now() - from));
      expect(says()).toEqual({ reading: true, press: false });
      await pass(last + 1_000 - (Date.now() - from));
      const before = {
        "Stop plan fails": [0, 0],
        "Stop plan is refused": [0, 0],
        "a way chosen after Change fails": [0, 0],
        "Stop plan fails after a read the tab sent ended the backoff": [0, 100, 200],
        "Stop plan fails after an older version a read since answered ended the backoff": [
          0, 0, 100, 400,
        ],
        "Stop plan fails while the backoff runs": [0, 5_000, 7_000],
        "Stop plan fails, the turn's end read sent before the run's own set aside": [0, 0, 200],
      }[how];
      expect(gets).toEqual([...before, last]);
      expect(stateOfStep(title)).toBe("done");
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A STEP MADE CURRENT AGAIN KEEPS ITS EARLIER RUN AS HISTORY: Ask Crewlet
// reopened a step whose run is still the thread's newest of it, the reopen
// cleared its record, and the step waits for Continue. No frame draws that
// run's words, a Not done or a Try again. Mutation: draw a run with no
// record in the turn's words, or offer Try again for it, and this fails.
test("a step made current again shows its earlier run's words nowhere and waits for Continue", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const ended = runTurn("make-key", "completed", [{}], CLOSING);
  const done = recordedOn(ended, "done", "Made the key.");
  let now = done;
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [ended]);
    await wait(700);
    const drawn = drawnText();
    const p = threeStepKeyPlan(0, "auto");
    now = {
      ...p,
      steps: p.steps.map((s) => (s.id === "make-key" ? { ...s, awaits_press: true } : s)),
    };
    await act(async () => {
      for (const t of turnDone) t();
    });
    await wait(700);
    drawn.stop();
    const step = stepItem("Make a new team key at Apple");
    expect(within(step).getByRole("button", { name: "Continue" })).toBeTruthy();
    expect(within(step).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(drawn.texts.filter((t) => /Not done|What's left|Made the key and/.test(t))).toEqual([]);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A SEND REFUSED BEFORE ITS TURN BEGAN, whose run has no id yet, settles
// like any run: the step says it was not started and offers its press.
// Mutation: skip settling a run with an empty id, and the step reads in
// progress for good.
test("a browser send refused before its turn began settles, and its step offers its press", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const now = threeStepKeyPlan(0, "auto");
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    const refused = {
      ...runTurn("make-key", "refused"),
      id: "",
      refusal: {
        code: "assistant_busy",
        sentence: "Ask Crewlet is busy, so try again in a moment.",
        hint: null,
        retryAfterSeconds: null,
        remedy: null,
        unknown: false,
      },
    } as TurnView;
    drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [refused]);
    await wait(700);
    const step = stepItem("Make a new team key at Apple");
    expect(within(step).getByText("Not started in your browser")).toBeTruthy();
    expect(within(step).queryByText("Reading where the step stands…")).toBeNull();
    expect(within(step).getByRole("button", { name: /Continue|Try again/ })).toBeTruthy();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A RUN CUT SHORT, OR ENDED ON AN ERROR, with no record says so in the
// dashboard's own words: Stopped, never Not done, never the run's words.
// Mutation: draw a stopped run's words, or title an error Not done, and this
// fails.
test("a run stopped or ended on an error is said as stopped, in the dashboard's words", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const now = threeStepKeyPlan(0, "auto");
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    for (const ended of [
      runTurn("make-key", "stopped", [{}], CLOSING),
      {
        ...runTurn("make-key", "failed", [{}], CLOSING),
        error: { code: "internal", message: "The run could not reach the model." },
      },
    ] as TurnView[]) {
      drawInPanel(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on, [ended]);
      await wait(700);
      const step = stepItem("Make a new team key at Apple");
      expect(within(step).getByText("Stopped in your browser")).toBeTruthy();
      expect(within(step).queryByText(/Not done|What's left|Made the key and/)).toBeNull();
      cleanup();
    }
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A RUN IN A DELETED CONVERSATION says why it stopped and offers no way on,
// whatever stopped it: a deleted conversation takes no more questions, so the
// step's Try again picks nothing up there, as it does in one not deleted. The
// thread draws it, so its deletion reaches the plan. Mutations: word the
// deletion as any other stop, offer the step's Try again in a deleted
// conversation, or keep the thread's deletion from its plans, and this fails.
test("a run in a deleted conversation says why it stopped, and that nothing picks it up", async () => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const now = threeStepKeyPlan(0, "auto");
  call.mockImplementation(async () => now);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  try {
    for (const [stoppedBy, deleted, words] of [
      ["conversation_deleted", true, "Its conversation was deleted. Nothing more was done there."],
      ["you", true, "You stopped it. Nothing more was done there."],
      [
        "you",
        false,
        "You stopped it. Nothing more was done there; the step's Try again picks it up.",
      ],
    ] as const) {
      const run: TurnView = { ...runTurn("make-key", "stopped", [{}], CLOSING), stoppedBy };
      drawThread(now, [run], deleted);
      await wait(700);
      const step = stepItem("Make a new team key at Apple");
      expect(within(step).getByText("Stopped in your browser")).toBeTruthy();
      expect(within(step).getByText(words)).toBeTruthy();
      cleanup();
    }
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** The plan's revision-1 frame with its key step current and no key held, drawn and settled. */
async function keyStepCurrent(run: Awaited<ReturnType<typeof runKeyPlan>>) {
  run.engine.now = threeStepKeyPlan(1, "auto");
  await run.told();
  await run.wait(700);
  expect(stepItem("Hand the key to Crewlet").getAttribute("aria-current")).toBe("step");
}

// EVERY ANSWER THAT HOLDS THE RUNNER BACK IS DRAWN AS IT LANDS, each read
// through a plan read while the key step is current with no key: a Stop, a
// switch to Walk me through it, Ask Crewlet's own reopen at the same
// revision, and a revision naming another agent; a key arriving meanwhile
// for the first agent is never saved. Mutation: drop any one clause of the
// hold, and the key is saved from the older frame.
test("a stop, a switch, a reopen or a revision read in a plan read is drawn at once", async () => {
  const reopened = (): AssistantPlanCard => {
    const p = threeStepKeyPlan(0, "auto");
    return { ...p, steps: p.steps.map((s) => ({ ...s, awaits_press: true })) };
  };
  const repointed = (): AssistantPlanCard => {
    const p = threeStepKeyPlan(1, "auto");
    return {
      ...p,
      revision: 2,
      proceeded: 1,
      revised: { edited: ["make-key"], reason: "the key is for another agent" },
      steps: p.steps.map((s) =>
        s.browser
          ? {
              ...s,
              browser: {
                ...s.browser,
                identity: { ...s.browser.identity!, seat: "sre", agent: "SRE" },
              },
            }
          : s,
      ),
    };
  };
  for (const [what, holds] of [
    ["a stop", () => ({ ...threeStepKeyPlan(1, "auto"), stopped: true })],
    ["a switch to Walk me through it", () => threeStepKeyPlan(1, "guide")],
    ["a reopen at the same revision", reopened],
    ["a revision naming another agent", repointed],
  ] as const) {
    const run = await runKeyPlan();
    try {
      await keyStepCurrent(run);
      run.engine.now = holds();
      await run.told();
      run.keyArrives();
      await run.wait(0);
      expect(run.keys.saves(), what).toHaveLength(0);
      expect(run.app.invoke, what).not.toHaveBeenCalledWith("file.taken", expect.anything());
    } finally {
      vi.useRealTimers();
      removeDesktop();
      vi.unstubAllGlobals();
      cleanup();
      call.mockReset();
      resetHandoffForTest();
      resetRunnerForTest();
    }
  }
});

// AN OLDER ANSWER NEVER TAKES A NEWER ONE'S PLACE IN WAITING: a read of an
// older version of the plan, answered after one of a newer version is
// already waiting, is not drawn, and the key step that older one shows
// current is not saved. Mutation: keep whichever answer came last, and the
// older plan is drawn and its key saved.
test("an older version of the plan answered later never replaces a newer one waiting", async () => {
  const run = await runKeyPlan();
  try {
    run.engine.now = { ...threeStepKeyPlan(2, "auto"), version: 3 };
    await run.told();
    run.keyArrives();
    run.engine.now = { ...threeStepKeyPlan(1, "auto"), version: 2 };
    await run.told();
    await run.wait(700);
    expect(stateOfStep("Hand the key to Crewlet")).toBe("done");
    await run.wait(0);
    expect(run.keys.saves()).toHaveLength(0);
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// THE PERSON'S PRESS WINS OVER A WAITING ANSWER: Stop plan drops an answer
// waiting its turn, which is never drawn, and while their move is out the
// runner starts nothing, a key arriving meanwhile included. Mutation: draw
// the waiting answer anyway, or let the runner act while a move is out, and
// this fails.
test("a press drops the answer waiting its turn, and the runner waits on the press", async () => {
  const stopOf = () => {
    let answer: () => void = () => {};
    const sent = vi.fn();
    return {
      sent,
      answer: () => answer(),
      route: (now: () => AssistantPlanCard) =>
        new Promise<AssistantPlanCard>((resolve) => {
          sent();
          // THE ENGINE COUNTS THE MOVE on the plan's version.
          answer = () => resolve({ ...now(), stopped: true, version: 1 });
        }),
    };
  };
  for (const key of ["waiting", "arriving"] as const) {
    const run = await runKeyPlan();
    const stop = stopOf();
    const answered = call.getMockImplementation()!;
    call.mockImplementation(async (route: string, body: unknown) =>
      route === "POST /assistant/cards/{id}/plan/stop"
        ? stop.route(() => run.engine.now)
        : answered(route, body),
    );
    try {
      if (key === "waiting") {
        run.keyArrives();
        run.engine.now = threeStepKeyPlan(1, "auto");
        await run.told();
      } else {
        await keyStepCurrent(run);
      }
      fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
      expect(stop.sent).toHaveBeenCalledOnce();
      if (key === "arriving") run.keyArrives();
      await run.wait(800);
      if (key === "waiting") {
        expect(screen.getByText(/^0 of 3 steps done/)).toBeTruthy();
      }
      expect(run.keys.saves(), key).toHaveLength(0);
      await act(async () => stop.answer());
      await run.wait(0);
      expect(screen.getByText("Plan stopped")).toBeTruthy();
      expect(run.keys.saves(), key).toHaveLength(0);
    } finally {
      vi.useRealTimers();
      removeDesktop();
      vi.unstubAllGlobals();
      cleanup();
      call.mockReset();
      resetHandoffForTest();
      resetRunnerForTest();
    }
  }
});

// A REFUSED PRESS READS THE PLAN AGAIN: the answer it dropped is not lost,
// and the plan as it stands is drawn. Mutation: leave the dropped answer
// unread after a refusal, and the card stays on the older frame.
test("a refused press reads the plan again, drawing what the dropped answer said", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  const run = await runKeyPlan();
  const answered = call.getMockImplementation()!;
  call.mockImplementation(async (route: string, body: unknown) => {
    if (route === "POST /assistant/cards/{id}/plan/stop") {
      throw new RestError(409, { error: "plan_moved", message: "The plan moved on." });
    }
    return answered(route, body);
  });
  try {
    run.engine.now = threeStepKeyPlan(2, "auto");
    await run.told();
    fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
    await run.wait(0);
    expect(screen.getByText("Not done")).toBeTruthy();
    await run.wait(700);
    expect(screen.getByText(/^2 of 3 steps done/)).toBeTruthy();
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** The key plan run to its key's save, the engine not yet reading the step done. */
async function keySaved(said: string[] = []) {
  const ui = await import("@crewlethq/ui");
  vi.spyOn(ui, "announce").mockImplementation((text: string) => void said.push(text));
  const run = await runKeyPlan();
  run.keyArrives();
  run.engine.now = threeStepKeyPlan(1, "auto");
  await run.told();
  await run.wait(700);
  await run.wait(1);
  expect(run.keys.saves()).toHaveLength(1);
  return run;
}

const SAVED_LINE = "Saved the key to Growth and checking that it works…";

// A KEY SAVED, NOT YET READ DONE, IS CHECKED: the step says the key is saved
// and that Crewlet checks its identity works, reads as Checking, offers
// nothing to press, and is read again on the watch's backoff until the plan
// reads it done, which then draws the next phase. It is said aloud once.
// Mutation: drop the saved step's line or its reads again, and this fails.
test("a key saved and not yet read done is checked, then the plan goes on", async () => {
  const said: string[] = [];
  const run = await keySaved(said);
  try {
    const step = stepItem("Hand the key to Crewlet");
    expect(within(step).getByText(SAVED_LINE)).toBeTruthy();
    expect(stateOfStep("Hand the key to Crewlet")).toBe("checking");
    expect(within(step).queryAllByRole("button")).toHaveLength(0);
    run.engine.now = threeStepKeyPlan(2, "auto");
    await run.wait(10_100);
    await run.wait(700);
    expect(stateOfStep("Hand the key to Crewlet")).toBe("done");
    expect(stepItem("Its identity works").getAttribute("aria-current")).toBe("step");
    expect(said.filter((s) => s === SAVED_LINE)).toHaveLength(1);
  } finally {
    vi.useRealTimers();
    vi.restoreAllMocks();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A SAVED KEY THE PLAN STILL DOES NOT READ DONE GETS A WAY OUT: once its checks
// back off to a minute apart, the identity's Open is offered beside the line,
// quietly, and never I've done it; the step is still checked. Mutation: offer
// no way out, or offer it at once, and this fails.
test("a saved key's step offers the identity's Open once its checks are a minute apart", async () => {
  const run = await keySaved();
  try {
    await run.wait(54_000);
    expect(within(stepItem("Hand the key to Crewlet")).queryAllByRole("button")).toHaveLength(0);
    await run.wait(1_100);
    const step = stepItem("Hand the key to Crewlet");
    const buttons = within(step).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual([
      "Open the agent's App Store Connect identity",
    ]);
    expect(buttons[0]!.className).toMatch(/crewlet-btn--ghost/);
    expect(within(step).getByText(SAVED_LINE)).toBeTruthy();
  } finally {
    vi.useRealTimers();
    vi.restoreAllMocks();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A KEY SAVED IS STILL SAVED AFTER A RELOAD of the tab: the step says it is
// saved and checked, never that the app holds no key. Mutation: keep the save
// in the page's memory alone, and a reload says the key is missing.
test("a reload keeps a saved key's step saying it is saved", async () => {
  const run = await keySaved();
  try {
    cleanup();
    reloadRunnerForTest();
    reloadHandoffForTest();
    drawInPanel(run.engine.now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await run.wait(0);
    expect(within(stepItem("Hand the key to Crewlet")).getByText(SAVED_LINE)).toBeTruthy();
    expect(screen.queryByText(/holds no key/)).toBeNull();
  } finally {
    vi.useRealTimers();
    vi.restoreAllMocks();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A STEP NEVER RUN HERE, MADE CURRENT AGAIN BY ASK CREWLET, WAITS FOR CONTINUE:
// on a plan drawn already running, the person's Continue saves the key; Ask
// Crewlet's own reopen then makes the vendor step, done when the card was
// drawn, current again, and nothing starts it. Mutation: run a step that
// never ran here whatever made it current, and the browser is asked.
test("a browser step the model reopened waits for Continue, though it never ran here", async () => {
  let now = keyPlanOf("auto");
  call.mockImplementation(async () => now);
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m: string) =>
    m === "browser.begin" ? { scopeId: SCOPE } : { taken: true },
  );
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    const step = await waitFor(() => stepItem("Hand the key to Crewlet"));
    fireEvent.click(await within(step).findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
    expect(engine.saves()).toHaveLength(1);
    const k = keyPlanOf("auto");
    now = {
      ...k,
      steps: [
        { ...k.steps[0]!, state: "next" as const },
        { ...k.steps[1]!, state: "waiting" as const },
      ],
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    expect(
      await within(stepItem("Make a new team key at Apple")).findByRole("button", {
        name: "Continue",
      }),
    ).toBeTruthy();
    await act(async () => {});
    expect(app.invoke.mock.calls.filter(([m]) => m === "browser.begin")).toHaveLength(0);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A STEP THE ENGINE HOLDS FOR A PRESS WAITS FOR CONTINUE: after the choice ran
// the plan's first vendor step, a later one the card says awaits the
// person's press (the model reopened it) is started by nothing but their
// Continue, which also tells the engine it was pressed. Mutation: ignore the
// engine's mark, and the browser is asked again with no press.
test("a step the engine marks as awaiting a press starts only at Continue, which the engine hears", async () => {
  const two = (at: 0 | 1, mode?: "auto" | "guide"): AssistantPlanCard => {
    const base = unstarted();
    const reader = base.steps.find((s) => s.id === "reader")!;
    return {
      ...base,
      mode,
      steps: base.steps.flatMap((s) =>
        s.id === "reader"
          ? [
              at === 0
                ? s
                : {
                    ...s,
                    state: "done" as const,
                    run: {
                      turn_id: "t",
                      outcome: "done" as const,
                      said: "Invited.",
                      at: "",
                      attempt: 1,
                    },
                  },
              {
                ...reader,
                id: "second",
                title: "Invite the second reader",
                state: at === 1 ? ("next" as const) : ("waiting" as const),
                awaits_press: true,
              },
            ]
          : [s],
      ),
    };
  };
  let now = two(0);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = two(0, body.mode);
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askInBrowser = vi.fn();
  try {
    draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    now = two(1, "auto");
    await act(async () => {
      for (const told of turnDone) told();
    });
    const resume = await within(stepItem("Invite the second reader")).findByRole("button", {
      name: "Continue",
    });
    await act(async () => {});
    expect(app.invoke).toHaveBeenCalledTimes(1);
    fireEvent.click(resume);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledTimes(2));
    expect(call).toHaveBeenCalledWith(
      "POST /assistant/cards/{id}/plan/resume",
      expect.objectContaining({ step: "second" }),
      expect.anything(),
    );
  } finally {
    removeDesktop();
  }
});

// A STEP A LATER REVISION ADDS WAITS FOR THE PERSON'S PRESS: the choice runs the
// plan as it stood, and a vendor step a revision adds after it starts only at
// their Continue. Mutation: run a revision's new step by itself, and the
// browser is asked a second time with no press.
test("a browser step a later revision adds waits for the person's press", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(1));
    const base = { ...unstarted(), mode: "auto" as const };
    const reader = base.steps.find((s) => s.id === "reader")!;
    now = {
      ...base,
      revision: 2,
      revised: { added: ["second"], reason: "one more site" },
      steps: base.steps.flatMap((s) =>
        s.id === "reader"
          ? [
              {
                ...s,
                state: "done" as const,
                run: {
                  turn_id: "t",
                  outcome: "done" as const,
                  said: "Invited.",
                  at: "",
                  attempt: 1,
                },
              },
              {
                ...reader,
                id: "second",
                title: "A step the revision added",
                state: "next" as const,
              },
            ]
          : [s],
      ),
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    // THE REVISION IS DRAWN ONCE THE PHASE BEFORE IT WAS READ.
    const added = await waitFor(() => stepItem("A step the revision added"));
    expect(await within(added).findByRole("button", { name: "Continue" })).toBeTruthy();
    await act(async () => {});
    expect(app.invoke).toHaveBeenCalledTimes(1);
  } finally {
    removeDesktop();
  }
});

// A STEP ITS RUN FOUND ALREADY SO IS FINISHED (ADR-0186): drawn with the kit's
// Already so and the run's line, and the plan goes on to its next step by
// itself, as after a done run. Mutation: treat only a done run as finished,
// or draw an already-so step as plain done, and this fails.
test("a browser step its run found already so reads Already so, and the plan goes on by itself", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(1));
    const base = { ...unstarted(), mode: "auto" as const };
    const reader = base.steps.find((s) => s.id === "reader")!;
    now = {
      ...base,
      steps: base.steps.flatMap((s) =>
        s.id === "reader"
          ? [
              {
                ...s,
                state: "done" as const,
                run: {
                  turn_id: "t",
                  outcome: "already" as const,
                  said: "Nothing to invite: the reader is already there.",
                  at: "",
                  attempt: 1,
                },
              },
              {
                ...reader,
                id: "second",
                title: "Invite the second reader",
                state: "next" as const,
              },
            ]
          : [s],
      ),
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    const found = await waitFor(() => stepItem("Invite the company reader"));
    expect(await within(found).findByText("Already so")).toBeTruthy();
    expect(within(found).queryByText("Done")).toBeNull();
    expect(
      within(found).getByText(
        "Already so in your browser: Nothing to invite: the reader is already there.",
      ),
    ).toBeTruthy();
    // THE NEXT STEP STARTS BY ITSELF, with no press.
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(2));
  } finally {
    removeDesktop();
  }
});

// A RUN'S ADJUSTMENT IS DRAWN WITH ITS REASON (ADR-0186): the card says what it
// was updated after; a step it dropped is listed removed and the plan goes on
// by itself, and a step it added waits for Continue, saying why. Mutation:
// hold a kept step after a drop, start an added step with no press, or drop
// the reason, and this fails.
test("a run's adjustment says what it was updated after, goes on past a drop, and holds what it added", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(1));
    const base = { ...unstarted(), mode: "auto" as const, proceeded: 1 };
    const reader = base.steps.find((s) => s.id === "reader")!;
    const ran = {
      ...reader,
      state: "done" as const,
      run: { turn_id: "t", outcome: "done" as const, said: "Invited.", at: "", attempt: 1 },
    };
    // A DROP: the kept browser step after it starts by itself.
    now = {
      ...base,
      revision: 2,
      revised: {
        dropped: [
          { id: "api_key", title: "API key", reason: "finding the key already saved", revision: 2 },
        ],
        reason: "finding the key already saved",
      },
      steps: base.steps.flatMap((s) =>
        s.id === "reader"
          ? [
              ran,
              {
                ...reader,
                id: "second",
                title: "Invite the second reader",
                state: "next" as const,
              },
            ]
          : s.id === "api_key"
            ? []
            : [s],
      ),
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    expect(await screen.findByText("Updated after: finding the key already saved")).toBeTruthy();
    expect(screen.getByText("Removed")).toBeTruthy();
    expect(screen.getByText("after finding the key already saved")).toBeTruthy();
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(2));
    // AN ADDITION: the added step waits for Continue, saying why.
    now = {
      ...now,
      revision: 3,
      revised: { added: ["third"], reason: "finding a third reader to invite" },
      steps: now.steps.flatMap((s) =>
        s.id === "second"
          ? [
              { ...ran, id: "second", title: "Invite the second reader" },
              {
                ...reader,
                id: "third",
                title: "Invite the third reader",
                state: "next" as const,
                awaits_press: true,
              },
            ]
          : [s],
      ),
    };
    await act(async () => {
      for (const told of turnDone) told();
    });
    const added = await waitFor(() => stepItem("Invite the third reader"));
    expect(
      await within(added).findByText(
        "Ask Crewlet added this step after finding a third reader to invite.",
      ),
    ).toBeTruthy();
    expect(within(added).getByRole("button", { name: "Continue" })).toBeTruthy();
    await act(async () => {});
    expect(app.invoke).toHaveBeenCalledTimes(2);
  } finally {
    removeDesktop();
  }
});

// WHILE THE APP ASKS, NOTHING ASKS IT AGAIN: the step says the app is asking
// and offers no second press. Mutation: leave the step idle while the app's
// question is open, and Continue begins a second time.
test("a browser step whose question in the app is open offers no second begin", async () => {
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  const app = installDesktop(["browser.begin"], () => new Promise(() => {}));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(app.invoke).toHaveBeenCalledTimes(1));
    await act(async () => {});
    const step = stepItem("Invite the company reader");
    expect(within(step).getByText("Waiting for you to allow it in the Crewlet app")).toBeTruthy();
    expect(within(step).queryByRole("button", { name: /Continue|Try again/ })).toBeNull();
    expect(app.invoke).toHaveBeenCalledTimes(1);
  } finally {
    removeDesktop();
  }
});

// STOP STANDS: a watched step's check the engine answered before it took
// Stop plan, arriving after Stop's answer, never draws the plan back as
// running (its version is older), and a stopped plan is looked at no more.
// Mutation: draw an answer whatever its version, and the card un-stops.
test("a check answered after Stop plan keeps the card stopped, and polling ends", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const running = { ...watchPlan("next"), version: 1 };
  const halted = { ...running, stopped: true, version: 3 };
  let stopped = false;
  let release: (() => void) | null = null;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/stop") {
      stopped = true;
      return halted;
    }
    if (route === "POST /assistant/cards/{id}/plan/check") {
      if (stopped)
        throw new RestError(409, { error: "invalid_input", message: "stopped" }, null, true);
      // THE CHECK THE ENGINE TOOK FIRST answers late, at the version it made.
      return new Promise((resolve) => {
        release = () => resolve({ ...running, version: 2 });
      });
    }
    return stopped ? halted : running;
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  try {
    installDesktop(["browser.begin"]);
    drawOpen(running, true);
    await wait(0);
    expect(checks()).toBe(1);
    fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
    await wait(0);
    expect(screen.getByText("Plan stopped")).toBeTruthy();
    await act(async () => release!());
    await wait(0);
    expect(screen.queryByText("Plan stopped")).not.toBeNull();
    await wait(600_000);
    expect(checks()).toBe(1);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A STALE READ NEVER DRAWS BACK A MOVED PLAN: a read the engine answered before
// a move, arriving after the move's answer, is older than the plan drawn and
// is not drawn. Mutation: draw every read, and the stopped plan runs again.
test("a read answered after a move is not drawn over it", async () => {
  const running = { ...plan, version: 4 };
  const halted = { ...plan, stopped: true, version: 5 };
  let reading: ((p: AssistantPlanCard) => void) | null = null;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/stop") return halted;
    return new Promise((resolve) => {
      reading = resolve;
    });
  });
  draw(running);
  await waitFor(() => expect(reading).not.toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
  expect(await screen.findByText("Plan stopped")).toBeTruthy();
  await act(async () => reading!(running));
  expect(screen.getByText("Plan stopped")).toBeTruthy();
});

// A REFUSED CHECK ENDS THE WATCH, A FAILED ONE DOES NOT: a check the engine
// refuses for anything but its gap (the plan moved under it) is not asked
// again, the step saying why in the engine's words, never that it checks
// again, and the plan is read as it stands, while a network failure or a
// server's error only waits the next look. Mutation: look again after a
// refusal, say it only for a 503, read nothing, or give up on a failure, and
// this fails.
test("a check refused for anything but the engine's gap ends the watch, and a failure does not", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  let failure: Error = new RestError(500, { error: "internal" }, null, true);
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check") throw failure;
    return watchPlan("next");
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next"), true);
    await wait(0);
    expect(checks()).toBe(1);
    // A SERVER'S ERROR, then a network failure: the next looks still come.
    await wait(10_000);
    expect(checks()).toBe(2);
    failure = new RestError(0, { error: "network" });
    await wait(15_000);
    expect(checks()).toBe(3);
    // THE ENGINE REFUSES THE MOVE: read once more, and look no more.
    failure = new RestError(409, { error: "invalid_input", message: "no such move" }, null, true);
    const read = reads();
    await wait(30_000);
    expect(checks()).toBe(4);
    expect(reads()).toBe(read + 1);
    const step = stepItem("The reader works");
    expect(within(step).getByText("No such move.")).toBeTruthy();
    expect(
      within(step).queryByText("Crewlet checks again on its own until this is done."),
    ).toBeNull();
    await wait(600_000);
    expect(checks()).toBe(4);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A WAIT THE ENGINE NAMES TAKES THE PLACE OF THE WATCH'S NEXT LOOK, sooner or
// later, read as every wait it names is (`protocol/retry.ts`): a 503's hint
// brings the next look forward from the schedule's ten seconds, a 429's wait
// is held to thirty seconds, and a 503 naming none, which no wait changes,
// ends the watch, the plan read once more and the step saying why in the
// engine's words, never that it checks again, the panel closed and opened
// again included. Mutation: take the later of the wait and the schedule,
// wait a 429 out unbounded, look again after a 503 naming no wait or as the
// panel opens again, or keep the checking line after it, and this fails.
test("a wait the engine names takes the place of the watch's next look, and a 503 naming none ends it", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const refusals = [
    new RestError(503, { error: "unavailable" }, 4, true),
    new RestError(429, { error: "step_check_budget", message: "Checked a moment ago." }, 120),
    new RestError(
      503,
      { error: "unavailable", message: "This node cannot record a check now." },
      null,
      true,
    ),
  ];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return watchPlan("next");
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    const view = drawOpen(watchPlan("next"), true);
    await wait(0);
    expect(checks()).toBe(1);
    // THE 503'S HINT, four seconds, before the schedule's ten.
    await wait(3_999);
    expect(checks()).toBe(1);
    await wait(1);
    expect(checks()).toBe(2);
    // THE 429'S TWO MINUTES, held to thirty seconds.
    await wait(29_999);
    expect(checks()).toBe(2);
    const read = reads();
    await wait(1);
    expect(checks()).toBe(3);
    // NO WAIT NAMED: the plan is read once more, nothing looks again, and the
    // step says why in the engine's words, not that it checks again.
    expect(reads()).toBe(read + 1);
    expect(within(step()).getByText("This node cannot record a check now.")).toBeTruthy();
    expect(
      within(step()).queryByText("Crewlet checks again on its own until this is done."),
    ).toBeNull();
    await wait(600_000);
    expect(checks()).toBe(3);
    // ENDED, IT STAYS SO with the panel closed and open again.
    view.setOpen(false);
    view.setOpen(true);
    await wait(120_000);
    expect(checks()).toBe(3);
    expect(within(step()).getByText("This node cannot record a check now.")).toBeTruthy();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A WATCH A REFUSAL STOPPED LOOKS AGAIN AT THE PERSON'S CHECK NOW, which is
// its first look made now: the engine's words go as it is made, and the step,
// its check answered, is back on its schedule, saying it checks again.
// Mutation: send the press as a check of its own, leaving the watch stopped,
// and the words stay over an answered check.
test("a watch a refusal stopped looks again at Check now, and goes on once it is answered", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const refusals = [
    new RestError(
      503,
      { error: "unavailable", message: "This node cannot record a check now." },
      null,
      true,
    ),
  ];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return watchPlan("next");
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next"), true);
    await wait(0);
    expect(checks()).toBe(1);
    expect(within(step()).getByText("This node cannot record a check now.")).toBeTruthy();
    // STOPPED: no look on the schedule's own, which would have made four.
    await wait(120_000);
    expect(checks()).toBe(1);
    fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
    await wait(0);
    expect(checks()).toBe(2);
    expect(within(step()).queryByText("This node cannot record a check now.")).toBeNull();
    await wait(700);
    expect(
      within(step()).getByText("Crewlet checks again on its own until this is done."),
    ).toBeTruthy();
    // ON ITS SCHEDULE AGAIN, from the first look: the next ten seconds after it.
    await wait(9_299);
    expect(checks()).toBe(2);
    await wait(1);
    expect(checks()).toBe(3);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A WATCH THAT READS THE PLAN IS HELD TO THE ENGINE'S WAIT AS A CHECK IS: a
// 503's hint brings its next read forward from the schedule's ten seconds, a
// 429's wait is held to thirty seconds, and a read refused with no wait named
// holds its reads, the step saying why in the engine's words, never that it
// checks again, until the engine answers a read again (the person back in the
// tab), when the words go and the reads go on. Mutation: read through a read
// that keeps its refusal to itself, or read on after a 503 naming no wait,
// and this fails.
test("a watch that reads the plan follows the engine's wait, and a read refused with none holds it", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  // THE CARD'S OWN FIRST READ IS ANSWERED, and the watch's next three refused.
  const refusals = [
    null,
    new RestError(503, { error: "unavailable" }, 4, true),
    new RestError(429, { error: "read_budget", message: "Read a moment ago." }, 120),
    new RestError(
      503,
      { error: "unavailable", message: "This node cannot read the plan now." },
      null,
      true,
    ),
  ];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "GET /assistant/cards/{id}/plan" && refusals.shift();
    if (refusal) throw refusal;
    return watchPlan("next", "read");
  });
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    expect(reads()).toBe(2);
    // THE 503'S HINT, four seconds, before the schedule's ten.
    await wait(3_999);
    expect(reads()).toBe(2);
    await wait(1);
    expect(reads()).toBe(3);
    // THE 429'S TWO MINUTES, held to thirty seconds.
    await wait(29_999);
    expect(reads()).toBe(3);
    await wait(1);
    expect(reads()).toBe(4);
    // NO WAIT NAMED: the step says why in the engine's words, not that it
    // checks again, and nothing reads the plan again on the schedule.
    expect(within(step()).getByText("This node cannot read the plan now.")).toBeTruthy();
    expect(
      within(step()).queryByText("Crewlet checks again on its own until this is done."),
    ).toBeNull();
    // FIVE MINUTES, five of the schedule's looks, short of the watch's exit.
    await wait(300_000);
    expect(reads()).toBe(4);
    // THE PERSON BACK IN THE TAB: the plan's read is answered, the words go,
    // and the watch reads on its schedule again.
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    expect(reads()).toBe(5);
    expect(within(step()).queryByText("This node cannot read the plan now.")).toBeNull();
    expect(
      within(step()).getByText("Crewlet checks again on its own until this is done."),
    ).toBeTruthy();
    await wait(60_000);
    expect(reads()).toBe(6);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** What a watched step says while Crewlet looks at it again on its own. */
const CHECKS_AGAIN = "Crewlet checks again on its own until this is done.";

/** The engine's refusal of a plan read or a check, in `message`, naming `wait` seconds or none. */
async function engineRefusal(message: string, wait: number | null = null) {
  const { RestError } = await import("~/protocol/rest.ts");
  return new RestError(503, { error: "unavailable", message }, wait, true);
}

// A HOLD IS THE PLAN'S, NOT ONE CARD'S: a read the engine refused with no
// wait holds the watch's looks, its step saying why, across Ask Crewlet
// closed and opened again, so the card drawn again reads nothing on the
// schedule and never says it checks again until a read of its own is
// answered, which lifts the hold and its words, or refused naming a wait,
// which lifts them too and times its next read, though none of its looks has
// read. Mutation: keep the hold in the card, lift it on no answer, or time a
// look by a wait only once a look of its round has read, and this fails.
test.each([
  ["its first read is answered", "first"],
  ["the tab is come back to, its first read refused too", "focus"],
  ["the tab is come back to, refused naming a wait", "wait"],
] as const)(
  "a held read outlasts its card, and the card drawn again lifts it once %s",
  async (_, lifts) => {
    vi.useFakeTimers();
    const words = "This node cannot read the plan now.";
    const answered = lifts === "first";
    // THE FIRST CARD'S READ IS ANSWERED and its watch's refused; the card drawn
    // again's own first read as the row says, and the tab's read; every read
    // after them answered.
    const outcomes = [
      null,
      await engineRefusal(words),
      answered ? null : await engineRefusal(words),
      lifts === "wait" ? await engineRefusal(LATER_WORDS, 5) : null,
    ];
    call.mockImplementation(async (route: string) => {
      const refusal = route === "GET /assistant/cards/{id}/plan" && outcomes.shift();
      if (refusal) throw refusal;
      return watchPlan("next", "read");
    });
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    try {
      installDesktop(["browser.begin"]);
      drawOpen(watchPlan("next", "read"), true);
      await wait(0);
      expect(reads()).toBe(2);
      expect(within(step()).getByText(words)).toBeTruthy();
      // ASK CREWLET CLOSED AND OPENED AGAIN: its card is drawn anew.
      cleanup();
      drawOpen(watchPlan("next", "read"), true);
      await wait(0);
      if (!answered) {
        // STILL HELD: the words stand, and nothing reads on the schedule.
        expect(reads()).toBe(3);
        expect(within(step()).getByText(words)).toBeTruthy();
        expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
        await wait(300_000);
        expect(reads()).toBe(3);
        act(() => void window.dispatchEvent(new Event("focus")));
        await wait(0);
        expect(reads()).toBe(4);
      }
      // LIFTED: the words go, and the watch reads again, once the wait is out.
      expect(within(step()).queryByText(words)).toBeNull();
      expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
      const read = reads();
      if (lifts === "wait") {
        await wait(4_999);
        expect(reads()).toBe(read);
        await wait(1);
        expect(reads()).toBe(read + 1);
      }
      await wait(60_000);
      expect(reads()).toBeGreaterThan(read);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A REFUSAL IS WEIGHED BY WHEN ITS REQUEST WAS SENT, as every answer is drawn:
// one of a request sent before a read the engine already answered is stale
// and changes nothing, so a watch's read refused with no wait after a later
// read was answered holds nothing, and a check refused so ends nothing; the
// step goes on saying it checks again, and is looked at on its schedule.
// Mutation: hold the reads, or end the watch, on a refusal whatever was sent
// after it, and this fails.
test.each(["read", "check"] as const)(
  "a %s refused after a later read was answered changes nothing",
  async (how) => {
    vi.useFakeTimers();
    const words =
      how === "read"
        ? "This node cannot read the plan now."
        : "This node cannot record a check now.";
    const refusal = await engineRefusal(words);
    const route =
      how === "read" ? "GET /assistant/cards/{id}/plan" : "POST /assistant/cards/{id}/plan/check";
    // THE WATCH'S FIRST LOOK IS OUT until the test refuses it: the plan's
    // second read, or its first check.
    let refuse: ((err: unknown) => void) | null = null;
    let sent = 0;
    call.mockImplementation((r: string) => {
      if (r === route && ++sent === (how === "read" ? 2 : 1)) {
        return new Promise((_, reject) => {
          refuse = reject;
        });
      }
      return Promise.resolve(watchPlan("next", how));
    });
    const looks = () => call.mock.calls.filter(([r]) => r === route).length;
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    try {
      installDesktop(["browser.begin"]);
      drawOpen(watchPlan("next", how), true);
      await wait(0);
      expect(refuse).not.toBeNull();
      // THE PERSON BACK IN THE TAB: a read sent after the look's is answered first.
      act(() => void window.dispatchEvent(new Event("focus")));
      await wait(0);
      await act(async () => refuse!(refusal));
      await wait(700);
      expect(within(step()).queryByText(words)).toBeNull();
      expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
      const looked = looks();
      await wait(10_000);
      expect(looks()).toBe(looked + 1);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// AN ANSWER TO A REQUEST SENT BEFORE A REFUSAL TAKES NOTHING BACK: the card's
// first read answered only after the watch's read, or its check, was refused
// with no wait leaves the hold, or the watch's end, and the step's words as
// they are, and nothing is looked at on the schedule. Mutation: lift the
// hold on any answer, whenever its read was sent, and this fails.
test.each(["read", "check"] as const)(
  "the card's first read answered after a %s was refused takes nothing back",
  async (how) => {
    vi.useFakeTimers();
    const words =
      how === "read"
        ? "This node cannot read the plan now."
        : "This node cannot record a check now.";
    const refusal = await engineRefusal(words);
    const route =
      how === "read" ? "GET /assistant/cards/{id}/plan" : "POST /assistant/cards/{id}/plan/check";
    // THE CARD'S FIRST READ IS OUT until the test answers it; the watch's
    // first look is refused with no wait.
    let answer: ((p: AssistantPlanCard) => void) | null = null;
    let reads = 0;
    let looked = 0;
    call.mockImplementation((r: string) => {
      if (r === "GET /assistant/cards/{id}/plan" && ++reads === 1) {
        return new Promise((resolve) => {
          answer = resolve;
        });
      }
      if (r === route && ++looked === 1) return Promise.reject(refusal);
      return Promise.resolve(watchPlan("next", how));
    });
    const looks = () => call.mock.calls.filter(([r]) => r === route).length;
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    try {
      installDesktop(["browser.begin"]);
      drawOpen(watchPlan("next", how), true);
      await wait(0);
      expect(within(step()).getByText(words)).toBeTruthy();
      await act(async () => answer!(watchPlan("next", how)));
      await wait(700);
      expect(within(step()).getByText(words)).toBeTruthy();
      expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
      const before = looks();
      await wait(300_000);
      expect(looks()).toBe(before);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

/** What the engine says of a plan read it refuses after the one that held the step's reads. */
const LATER_WORDS = "This node's log is full.";

// EVERY READ OF THE PLAN IS WEIGHED AS ITS WATCH'S OWN, WHATEVER SENT IT: a
// read made as the person comes back to the tab or as an answer ends, of a
// step Crewlet reads in place, refused naming a wait lifts the hold on the
// step's reads and its words, and the step is read again once that wait is
// out; refused with no wait, it holds them, saying its own words; a failure
// nobody answered changes nothing. Mutation: keep that read's refusal to
// itself, or let its wait time nothing, and this fails.
test.each([
  {
    read: "the tab come back to",
    step: "a held step",
    refused: "naming a wait",
    refusal: () => engineRefusal(LATER_WORDS, 5),
    says: null,
  },
  {
    read: "an answer's end",
    step: "a held step",
    refused: "naming a wait",
    refusal: () => engineRefusal(LATER_WORDS, 5),
    says: null,
  },
  {
    read: "the tab come back to",
    step: "a held step",
    refused: "with no wait",
    refusal: () => engineRefusal(LATER_WORDS),
    says: LATER_WORDS,
  },
  {
    read: "the tab come back to",
    step: "a held step",
    refused: "by nobody",
    refusal: async () => new TypeError("Failed to fetch"),
    says: "This node cannot read the plan now.",
  },
  {
    read: "the tab come back to",
    step: "a step read on its schedule",
    refused: "with no wait",
    refusal: () => engineRefusal(LATER_WORDS),
    says: LATER_WORDS,
  },
])("a read made as $read, of $step, refused $refused", async (row) => {
  vi.useFakeTimers();
  const words = "This node cannot read the plan now.";
  // THE CARD'S FIRST READ IS ANSWERED, the watch's first held or answered as
  // the row says, the read the row makes refused, and every read after it
  // answered.
  const outcomes: unknown[] = [
    null,
    row.step === "a held step" ? await engineRefusal(words) : null,
    await row.refusal(),
  ];
  call.mockImplementation(async (route: string) => {
    const outcome = route === "GET /assistant/cards/{id}/plan" ? outcomes.shift() : null;
    if (outcome) throw outcome;
    return watchPlan("next", "read");
  });
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    expect(reads()).toBe(2);
    if (row.read === "an answer's end") act(() => void [...turnDone].forEach((told) => told()));
    else act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    expect(reads()).toBe(3);
    if (row.says === null) {
      // THE HOLD LIFTED: its words go, and the next read waits out the engine's wait.
      expect(within(step()).queryByText(words)).toBeNull();
      expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
      await wait(4_999);
      expect(reads()).toBe(3);
      await wait(1);
      expect(reads()).toBe(4);
    } else {
      // HELD: the step says the words of the refusal that holds it, and nothing reads.
      expect(within(step()).getByText(row.says)).toBeTruthy();
      if (row.says !== words) expect(within(step()).queryByText(words)).toBeNull();
      expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
      await wait(300_000);
      expect(reads()).toBe(3);
    }
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A READ'S REFUSAL IS WEIGHED BY WHEN IT WAS SENT, WHATEVER SENT IT: the
// card's own first read, refused with no wait only after the watch's first
// look, sent after it, was answered, holds nothing; the step goes on saying
// it checks again, and is read on its schedule. Mutation: weigh the card's
// own read's refusal whenever it was sent, and this fails.
test("the card's first read refused after a later read was answered holds nothing", async () => {
  vi.useFakeTimers();
  const words = "This node cannot read the plan now.";
  const refusal = await engineRefusal(words);
  // THE CARD'S FIRST READ IS OUT until the test refuses it; every other is answered.
  let refuse: ((err: unknown) => void) | null = null;
  let sent = 0;
  call.mockImplementation((route: string) => {
    if (route === "GET /assistant/cards/{id}/plan" && ++sent === 1) {
      return new Promise((_, reject) => {
        refuse = reject;
      });
    }
    return Promise.resolve(watchPlan("next", "read"));
  });
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    expect(reads()).toBe(2);
    await act(async () => refuse!(refusal));
    await wait(0);
    expect(within(step()).queryByText(words)).toBeNull();
    expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
    await wait(10_000);
    expect(reads()).toBe(3);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** What the engine says of a read of the plan sent before the one that decides, refused with no wait. */
const OLDER_WORDS = "This node cannot read the plan now.";

/**
 * The reads of the plan the test holds open, by number (1 is the card's
 * first), each until the test settles it: answered with `card` where its
 * outcome is null, refused with it otherwise. Every other request is answered
 * with `card` at once.
 */
function readsHeldOpen(card: () => AssistantPlanCard, held: readonly number[]) {
  const open = new Map<number, (outcome: unknown) => void>();
  let sent = 0;
  call.mockImplementation((route: string) => {
    const n = route === "GET /assistant/cards/{id}/plan" ? ++sent : 0;
    if (!held.includes(n)) return Promise.resolve(card());
    return new Promise((resolve, reject) => {
      open.set(n, (outcome) => (outcome === null ? resolve(card()) : reject(outcome)));
    });
  });
  return {
    /** How many reads of the plan were sent. */
    sent: () => sent,
    /** Settle read `n` with `outcome`: null answers it, anything else refuses it. */
    settle: (n: number, outcome: unknown) => act(async () => open.get(n)!(outcome)),
  };
}

/** How a read of the plan comes back: answered, refused with no wait or naming seconds, or a 429's. */
type ReadBack = "answered" | "no wait" | { wait: number } | { throttled: number };

/**
 * Two reads of a step Crewlet reads in place, by when each was sent: the
 * watch's look, then the read the tab come back to or Check now makes; or the
 * card's own first read, then the watch's look. `next` is when the step is
 * read next after both came back.
 */
const twoReads: { name: string; then: string; older: ReadBack; later: ReadBack; next: number }[] = [
  {
    name: "the look refused with no wait, the tab's read naming 5 s",
    then: "the tab come back to",
    older: "no wait",
    later: { wait: 5 },
    next: 5_000,
  },
  {
    name: "the look refused with no wait, Check now's read naming 5 s",
    then: "Check now",
    older: "no wait",
    later: { wait: 5 },
    next: 5_000,
  },
  {
    name: "the look refused naming 20 s, the tab's read naming 5 s",
    then: "the tab come back to",
    older: { wait: 20 },
    later: { wait: 5 },
    next: 5_000,
  },
  {
    name: "the look answered, the tab's read refused naming 30 s",
    then: "the tab come back to",
    older: "answered",
    later: { wait: 30 },
    next: 30_000,
  },
  {
    name: "the look answered, the tab's read refused naming 2 s",
    then: "the tab come back to",
    older: "answered",
    later: { wait: 2 },
    next: 2_000,
  },
  {
    name: "the look answered, the tab's read throttled for 30 s",
    then: "the tab come back to",
    older: "answered",
    later: { throttled: 30 },
    next: 30_000,
  },
  {
    name: "the card's first read refused naming 30 s, the look answered",
    then: "the look",
    older: { wait: 30 },
    later: "answered",
    next: 10_000,
  },
];

// EVERY WORD ON A STEP'S READS IS WEIGHED BY WHEN ITS READ WAS SENT, NEVER BY
// WHEN IT CAME BACK: of two reads of a step Crewlet reads in place, the later
// sent decides, back first or last. Its refusal naming a wait lifts any hold
// and times the next read, so the older read's refusal holds nothing and
// times nothing, nor does its answer; the card's first read, sent before the
// watch's look, times nothing once the look is answered, which times the next
// read on the schedule. Mutations: keep no place for a counted refusal naming
// a wait, and the rows whose look is refused back after the later read fail;
// time a look out by its own answer whatever was sent after it, and every row
// with the tab's read back first fails.
test.each(
  twoReads.flatMap((row) =>
    (["in the order sent", "the later first"] as const).map((back) => ({ ...row, back })),
  ),
)("$name, back $back, reads the step next as the later read says", async (row) => {
  vi.useFakeTimers();
  const { RestError } = await import("~/protocol/rest.ts");
  const outcome = async (back: ReadBack): Promise<unknown> =>
    back === "answered"
      ? null
      : back === "no wait"
        ? engineRefusal(OLDER_WORDS)
        : "wait" in back
          ? engineRefusal(LATER_WORDS, back.wait)
          : new RestError(
              429,
              { error: "read_budget", message: LATER_WORDS },
              back.throttled,
              true,
            );
  // THE TWO READS ARE OUT until the test settles them: the card's first and
  // the watch's look, or the look and the read sent after it.
  const [older, later] = row.then === "the look" ? [1, 2] : [2, 3];
  const reads = readsHeldOpen(() => watchPlan("next", "read"), [older, later]);
  const settle = async (n: number, back: ReadBack) => reads.settle(n, await outcome(back));
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    if (row.then === "the tab come back to") {
      act(() => void window.dispatchEvent(new Event("focus")));
    } else if (row.then === "Check now") {
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
    }
    await wait(0);
    expect(reads.sent()).toBe(later);
    if (row.back === "in the order sent") {
      await settle(older, row.older);
      await settle(later, row.later);
    } else {
      await settle(later, row.later);
      await settle(older, row.older);
    }
    await wait(0);
    expect(within(step()).queryByText(OLDER_WORDS)).toBeNull();
    expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
    await wait(row.next - 1);
    expect(reads.sent()).toBe(later);
    await wait(1);
    expect(reads.sent()).toBe(later + 1);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// CHECK NOW STARTS THE SCHEDULE AGAIN FROM ITS OWN FIRST LOOK: the watch's
// look out when the person presses it counts for nothing once back, before
// Check now's read or after it, so the step is read again 10 s after that
// read and 15 s after that. Mutation: count a look of the round before, and
// the schedule backs off a step further.
test.each(["before", "after"] as const)(
  "Check now made while a look is out times the schedule from its own, the look back %s it",
  async (back) => {
    vi.useFakeTimers();
    // THE WATCH'S LOOK IS OUT until the test answers it, and Check now's read
    // too where the look comes back before it.
    const held = back === "before" ? [2, 3] : [2];
    const reads = readsHeldOpen(() => watchPlan("next", "read"), held);
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    try {
      installDesktop(["browser.begin"]);
      drawOpen(watchPlan("next", "read"), true);
      await wait(0);
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
      await wait(0);
      expect(reads.sent()).toBe(3);
      for (const n of held) await reads.settle(n, null);
      await wait(9_999);
      expect(reads.sent()).toBe(3);
      await wait(1);
      expect(reads.sent()).toBe(4);
      await wait(14_999);
      expect(reads.sent()).toBe(4);
      await wait(1);
      expect(reads.sent()).toBe(5);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A WATCH PAUSED WHILE ITS LOOK IS OUT SENDS NO SECOND ONE AS IT GOES ON: the
// tab hidden and shown again while a look is out, its first or one the
// engine's wait timed, reads nothing more, and that look times the next as
// it comes back: 10 s after the first, 15 s after the second. Mutation: let
// the watch going on look again whatever is out, and a second read goes at
// once.
test.each([
  { look: "its first look", held: [2], next: 10_000 },
  { look: "a look the engine's wait timed", held: [2, 3], next: 15_000 },
])("a watch paused while $look is out reads once, and goes on as it comes back", async (row) => {
  vi.useFakeTimers();
  const reads = readsHeldOpen(() => watchPlan("next", "read"), row.held);
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const hidden = (yes: boolean) => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => (yes ? "hidden" : "visible"),
    });
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
  };
  try {
    installDesktop(["browser.begin"]);
    drawOpen(watchPlan("next", "read"), true);
    await wait(0);
    if (row.held.length > 1) {
      // THE FIRST LOOK REFUSED NAMING 5 S: the next goes once that wait is out.
      await reads.settle(2, await engineRefusal(LATER_WORDS, 5));
      await wait(5_000);
    }
    const out = row.held.at(-1)!;
    expect(reads.sent()).toBe(out);
    hidden(true);
    hidden(false);
    await wait(0);
    expect(reads.sent()).toBe(out);
    await reads.settle(out, null);
    await wait(row.next - 1);
    expect(reads.sent()).toBe(out);
    await wait(1);
    expect(reads.sent()).toBe(out + 1);
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    vi.useRealTimers();
    removeDesktop();
  }
});

// EACH START OF A WATCH IS A ROUND OF ITS OWN: a look of step A still out as
// the plan moves to step B, another step read in place, and back to A (Do it
// again on A) counts for nothing as it comes back, so A's new watch reads on
// its own schedule alone, 10, 15, 30 and 60 s apart, nothing while the tab
// is hidden and nothing once the card goes. Mutation: key a watch's round by
// its step and Check now alone, and that look starts a second schedule.
test("a look out across another watched step counts for nothing in the watch started again", async () => {
  vi.useFakeTimers();
  const twoReads = (a: "next" | "done", b: "next" | "waiting", version: number) => {
    const base = watchPlan("next", "read");
    return {
      ...base,
      version,
      steps: [
        base.steps[0]!,
        { ...base.steps[1]!, id: "a", title: "Step A", state: a, reopenable: a === "done" },
        { ...base.steps[1]!, id: "b", title: "Step B", state: b, reopenable: false },
      ],
    };
  };
  let now: AssistantPlanCard = twoReads("next", "waiting", 1);
  // A's FIRST LOOK, the plan's second read, is out until the test answers it.
  let release: (() => void) | null = null;
  let sent = 0;
  call.mockImplementation((route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/reopen") {
      now = twoReads("next", "waiting", 3);
      return Promise.resolve(now);
    }
    if (route !== "GET /assistant/cards/{id}/plan") return Promise.resolve(now);
    const answer = now;
    if (++sent !== 2) return Promise.resolve(answer);
    return new Promise((resolve) => (release = () => resolve(answer)));
  });
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const hidden = (yes: boolean) => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => (yes ? "hidden" : "visible"),
    });
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
  };
  try {
    installDesktop(["browser.begin"]);
    drawOpen(twoReads("next", "waiting", 1), true);
    await wait(0);
    expect(sent).toBe(2);
    // THE TAB'S READ DRAWS A DONE AND B CURRENT, whose first look is answered.
    now = twoReads("done", "next", 2);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    await wait(0);
    expect(stateOfStep("Step B")).toBe("next");
    expect(sent).toBe(4);
    // DO IT AGAIN ON A: its watch starts again, its first look at once.
    const fold = within(stepItem("Step A")).queryByRole("button", { name: /Step A/ });
    if (fold?.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    fireEvent.click(within(stepItem("Step A")).getByRole("button", { name: "Do it again" }));
    for (let i = 0; i < 5; i++) await wait(0);
    expect(stateOfStep("Step A")).toBe("next");
    expect(sent).toBe(5);
    // A's LOOK FROM BEFORE B COMES BACK, and starts nothing.
    await act(async () => release!());
    await wait(0);
    expect(sent).toBe(5);
    const marks: number[] = [];
    for (const ms of [10_000, 15_000, 30_000, 60_000]) {
      await wait(ms);
      marks.push(sent);
    }
    expect(marks).toEqual([6, 7, 8, 9]);
    hidden(true);
    await wait(240_000);
    expect(sent).toBe(9);
    hidden(false);
    cleanup();
    await wait(300_000);
    expect(sent).toBe(9);
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    vi.useRealTimers();
    removeDesktop();
  }
});

/** The setup plan the plan runner works, its key's hand-off under way. */
const handOffNext = (): AssistantPlanCard => ({
  ...plan,
  mode: "auto",
  proceeded: 1,
  steps: plan.steps.map((s) =>
    s.id === "reader"
      ? { ...s, state: "done" as const, browser: { sites: ["play.google.com"], url: users } }
      : s.id === "api_key"
        ? { ...s, state: "next" as const }
        : s,
  ),
});

/** The running goal plan whose change the person approved, being applied. */
const applyingNext = (): AssistantPlanCard => {
  const p = prepareNext();
  return {
    ...p,
    steps: p.steps.map((s) =>
      s.id === "cap"
        ? { ...s, change: { ...s.change!, proposal_id: "prop-cap", proposal_state: "approved" } }
        : s,
    ),
  };
};

/**
 * The steps Crewlet reads in place, as the runner draws each while its reads
 * are held: a watched one, and three nothing watches, whose Check now is drawn
 * only while the hold stands. `card` is null for the key plan run to its save.
 */
const heldKinds = [
  {
    kind: "a step the plan reads",
    title: "The reader works",
    card: () => watchPlan("next", "read"),
    watched: true,
    checking: CHECKS_AGAIN,
    buttons: ["Check now"],
  },
  {
    kind: "a saved key",
    title: "Hand the key to Crewlet",
    card: null,
    watched: false,
    checking: SAVED_LINE,
    buttons: ["Check now"],
  },
  {
    kind: "a change being applied",
    title: "Cap the release agent",
    card: applyingNext,
    watched: false,
    checking: null,
    buttons: ["Check now"],
  },
  {
    kind: "a value only the person gives",
    title: "API key",
    card: handOffNext,
    watched: false,
    checking: null,
    buttons: ["Check now", "Show me the field"],
  },
] as const;

/**
 * `card` drawn running (the key plan run to its save where it is null), the
 * next read of its step's watch refused with `refusal`, every read after it
 * answered. Answers the test's clock.
 */
async function holdReads(card: (() => AssistantPlanCard) | null, refusal: unknown) {
  if (card === null) {
    // THE KEY SAVED, its next read refused.
    const run = await keySaved();
    const answered = call.getMockImplementation()!;
    let refuse = true;
    call.mockImplementation(async (route: string, body: unknown) => {
      if (route === "GET /assistant/cards/{id}/plan" && refuse) {
        refuse = false;
        throw refusal;
      }
      return answered(route, body);
    });
    await run.wait(10_100);
    return run.wait;
  }
  // THE CARD'S FIRST READ ANSWERED, its watch's first refused.
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  installDesktop(["browser.begin"]);
  const now = card();
  let sent = 0;
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan" && ++sent === 2) throw refusal;
    return now;
  });
  drawOpen(now, true);
  await wait(0);
  return wait;
}

// A HELD STEP READ IN PLACE SAYS WHY, WITH ONE PRESS THAT READS IT AGAIN:
// whatever its kind, a read the engine refused with no wait puts the engine's
// words on the step, takes back every word that says it is checking and the
// Checking state, and draws one quiet Check now, beside the step's own way out
// where it has one; the press reads the plan once, and its answer lifts the
// hold, the step saying it checks again. Mutation: draw Check now only on a
// watched step, keep the saved key's checking line or state, or read nothing
// at the press, and this fails.
test.each(heldKinds)(
  "$kind whose reads are held says why, with one quiet Check now",
  async (row) => {
    const words = "This node cannot read the plan now.";
    try {
      const wait = await holdReads(row.card, await engineRefusal(words));
      const step = () => stepItem(row.title);
      const reads = () =>
        call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
      expect(within(step()).getByText(words)).toBeTruthy();
      expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
      if (row.checking !== null) expect(within(step()).queryByText(row.checking)).toBeNull();
      if (row.card === null) {
        expect(within(step()).getByText("Saved the key to Growth.")).toBeTruthy();
        expect(stateOfStep(row.title)).not.toBe("checking");
      }
      const buttons = within(step()).getAllByRole("button");
      expect(buttons.map((b) => b.textContent)).toEqual(row.buttons);
      for (const b of buttons) expect(b.className).toMatch(/crewlet-btn--ghost/);
      // HELD: nothing reads on the schedule; the press reads once, and its
      // answer lifts the hold.
      const read = reads();
      await wait(120_000);
      expect(reads()).toBe(read);
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
      await wait(0);
      expect(reads()).toBe(read + 1);
      expect(within(step()).queryByText(words)).toBeNull();
      expect(within(step()).queryAllByRole("button", { name: "Check now" })).toHaveLength(
        row.watched ? 1 : 0,
      );
      if (row.checking !== null) expect(within(step()).getByText(row.checking)).toBeTruthy();
      if (row.card === null) expect(stateOfStep(row.title)).toBe("checking");
    } finally {
      vi.useRealTimers();
      vi.restoreAllMocks();
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

// CHECK NOW ON A HELD STEP IS THE WATCH'S FIRST LOOK, MADE NOW: its read is
// weighed as every look's, so a refusal no wait changes says why again in its
// own words, a failure nobody answered leaves the hold and its words as they
// were, and a wait the engine names lifts the hold and times the next read.
// On an agent's own account the vendor's re-read comes first: failing, it
// says so beside the hold's words and lifts nothing, and its answer clears
// only words of its own. Mutation: read through the card's own read, which
// keeps every refusal to itself, hold the press's look as one on the
// schedule, let the vendor's failure lift the hold, or clear any words at the
// vendor's answer, and this fails.
test.each([
  ["a step the plan reads", "The reader works"],
  ["an agent's own account", "Invite SRE's own account"],
] as const)(
  "Check now on %s whose reads are held reads it as the watch's first look",
  async (kind, title) => {
    const { RestError } = await import("~/protocol/rest.ts");
    vi.useFakeTimers();
    const card = () =>
      kind === "an agent's own account" ? seatPlan("ran", "auto") : watchPlan("next", "read");
    // THE CARD'S FIRST READ IS ANSWERED; then the watch's is refused with no
    // wait, Check now's refused with none again, then failed with nobody
    // answering, then refused naming five seconds; every read after answered.
    const outcomes = [
      null,
      await engineRefusal("This node cannot read the plan now."),
      await engineRefusal("This node still cannot read the plan."),
      new RestError(0, { error: "network" }),
      await engineRefusal("This node reads the plan again shortly.", 5),
    ];
    call.mockImplementation(async (route: string) => {
      const outcome = route === "GET /assistant/cards/{id}/plan" && outcomes.shift();
      if (outcome) throw outcome;
      return card();
    });
    const done = "/setup/integrations/google_play/access/seats/sre/google_play/done";
    const rereads: string[] = [];
    // THE VENDOR ANSWERS each re-read but the one at the press nobody answers.
    let vendorDown = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = new URL(String(input), "http://engine.test").pathname;
        if ((init?.method ?? "GET").toUpperCase() === "POST" && path === done) {
          rereads.push(path);
          if (vendorDown) throw new TypeError("Failed to fetch");
        }
        return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        });
      }),
    );
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem(title);
    const vendorSaid = /No answer came back from the engine/;
    // THE PRESS SETTLES with no time passing: the vendor's re-read first, then the read.
    const press = async () => {
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
      for (let i = 0; i < 5; i++) await wait(0);
    };
    try {
      installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
      drawOpen(card(), true, {
        ...handlers(),
        askForPlan: vi.fn(),
        askInBrowser: vi.fn(),
      } as typeof on);
      await wait(0);
      expect(reads()).toBe(2);
      expect(within(step()).getByText("This node cannot read the plan now.")).toBeTruthy();
      // REFUSED AGAIN WITH NO WAIT: said again, in its own words, never that it
      // checks again, and still nothing reads on the schedule.
      await press();
      expect(reads()).toBe(3);
      expect(within(step()).getByText("This node still cannot read the plan.")).toBeTruthy();
      expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
      await wait(120_000);
      expect(reads()).toBe(3);
      // NOBODY ANSWERED, at the vendor either: the hold and its words stand,
      // the vendor's failure said beside them, and nothing reads on its own.
      vendorDown = true;
      await press();
      expect(reads()).toBe(4);
      expect(within(step()).getByText(/This node still cannot read the plan\./)).toBeTruthy();
      expect(within(step()).queryByText(vendorSaid) !== null).toBe(
        kind === "an agent's own account",
      );
      expect(within(step()).queryByText(CHECKS_AGAIN)).toBeNull();
      await wait(120_000);
      expect(reads()).toBe(4);
      // A WAIT NAMED: the hold goes, and the next read comes five seconds later;
      // the vendor's answer takes its own words back.
      vendorDown = false;
      await press();
      expect(reads()).toBe(5);
      expect(within(step()).queryByText(/This node still cannot read the plan/)).toBeNull();
      expect(within(step()).queryByText(vendorSaid)).toBeNull();
      expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
      await wait(4_999);
      expect(reads()).toBe(5);
      await wait(1);
      expect(reads()).toBe(6);
      // THE VENDOR READ AGAIN at the first look after the run and at each press.
      expect(rereads).toHaveLength(kind === "an agent's own account" ? 4 : 0);
    } finally {
      vi.useRealTimers();
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

// WALKED THROUGH, A STEP WHOSE READS ARE HELD SAYS WHY TOO: a step its browser
// run did is read on its own while the person walks the plan, and a read the
// engine refused with no wait puts its words on the step, whose own Check now
// reads it again, at the vendor first. A press nobody answers, the vendor's
// re-read failing too, leaves the hold and its words, the vendor's failure
// said beside them; answered, every word goes. Mutation: draw the hold's
// words only on a running plan, draw no vendor's words walked through, or let
// the vendor's failure lift the hold, and this fails.
test("walked through, a step whose reads the engine holds says why, and its Check now reads it", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  vi.useFakeTimers();
  const words = "This node cannot read the plan now.";
  const outcomes = [null, await engineRefusal(words), new RestError(0, { error: "network" })];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "GET /assistant/cards/{id}/plan" && outcomes.shift();
    if (refusal) throw refusal;
    return seatPlan("ran", "guide");
  });
  const done = "/setup/integrations/google_play/access/seats/sre/google_play/done";
  let vendorDown = true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if ((init?.method ?? "GET").toUpperCase() === "POST" && path === done && vendorDown) {
        throw new TypeError("Failed to fetch");
      }
      return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
        status: 200,
      });
    }),
  );
  const reads = () =>
    call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("Invite SRE's own account");
  const press = async () => {
    fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
    for (let i = 0; i < 5; i++) await wait(0);
  };
  const held = /This node cannot read the plan now\./;
  const vendorSaid = /No answer came back from the engine/;
  try {
    installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    drawOpen(seatPlan("ran", "guide"), true);
    await wait(0);
    expect(reads()).toBe(2);
    expect(within(step()).getByText(words)).toBeTruthy();
    await wait(120_000);
    expect(reads()).toBe(2);
    // NOBODY ANSWERED, at the vendor or the engine: the hold and its words
    // stand, the vendor's failure said beside them, and nothing reads.
    await press();
    expect(reads()).toBe(3);
    expect(within(step()).getByText(held)).toBeTruthy();
    expect(within(step()).getByText(vendorSaid)).toBeTruthy();
    await wait(120_000);
    expect(reads()).toBe(3);
    // ANSWERED, at the vendor and the engine: every word goes.
    vendorDown = false;
    await press();
    expect(reads()).toBe(4);
    expect(within(step()).queryByText(held)).toBeNull();
    expect(within(step()).queryByText(vendorSaid)).toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** A walked-through plan whose reader step its browser run did, which Crewlet checks on its own. */
function walkedReader(): AssistantPlanCard {
  return {
    ...plan,
    mode: "guide",
    steps: plan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: "checking",
            watch: "check",
            browser: { sites: ["play.google.com"], url: users },
            run: {
              turn_id: "run-1",
              outcome: "done",
              said: "Invited the reader.",
              at: "",
              attempt: 1,
            },
          }
        : s,
    ),
  };
}

// WALKED THROUGH, A STEP CHECKED ON ITS OWN SAYS WHY ITS CHECKING ENDED: a
// step its browser run did that Crewlet checks is checked on its own while
// the person walks the plan, and a check the engine refuses with no wait ends
// that checking, the step saying why in the engine's words until its own
// Check now looks again, which starts the checking again. Mutation: draw the
// words only on a running plan, or make the press a check of its own that
// leaves the checking ended, and this fails.
test("walked through, a step whose check the engine refused says why, and its Check now checks on", async () => {
  vi.useFakeTimers();
  const words = "This node cannot record a check now.";
  const refusals = [await engineRefusal(words)];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return walkedReader();
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("Invite the company reader");
  try {
    installDesktop(["browser.begin"]);
    drawOpen(walkedReader(), true);
    await wait(0);
    expect(checks()).toBe(1);
    expect(within(step()).getByText(words)).toBeTruthy();
    // ENDED: no check on the schedule's own, which would have made four.
    await wait(120_000);
    expect(checks()).toBe(1);
    fireEvent.click(within(step()).getByRole("button", { name: "Check again" }));
    await wait(0);
    expect(checks()).toBe(2);
    expect(within(step()).queryByText(words)).toBeNull();
    // ON ITS SCHEDULE AGAIN, from the press's look: the next ten seconds after it.
    await wait(10_000);
    expect(checks()).toBe(3);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** A runner's question about a step, as `askForPlan` answers it: sent. */
const askedFor = () =>
  vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => null);

/** What the runner asks of Ask Crewlet once ten minutes confirmed nothing. */
const UNCONFIRMED = asks(plan, "works", "unconfirmed");

// A WATCH A REFUSED CHECK ENDED STAYS ENDED UNTIL THE PERSON'S CHECK NOW,
// whichever way the plan is worked: the tab hidden and shown again, and Ask
// Crewlet closed and opened again, which draws the card anew, check nothing,
// the step still saying why; its Check now checks it and takes the words
// back. Mutation: let a look on the schedule check a watch a refusal ended,
// and the tab's return checks it; keep its end in the card alone, and the
// card drawn anew does.
test.each([
  {
    way: "Let Ask Crewlet do it",
    card: (): AssistantPlanCard => ({ ...watchPlan("next", "check"), proceeded: 1 }),
    title: "The reader works",
    press: "Check now",
  },
  {
    way: "walked through",
    card: walkedReader,
    title: "Invite the company reader",
    press: "Check again",
  },
])("a watch a refused check ended, $way, stays ended until Check now", async (row) => {
  vi.useFakeTimers();
  const words = "This node cannot record a check now.";
  const refusals = [await engineRefusal(words)];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return row.card();
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem(row.title);
  const hidden = (yes: boolean) => {
    Object.defineProperty(document, "visibilityState", {
      configurable: true,
      get: () => (yes ? "hidden" : "visible"),
    });
    act(() => void document.dispatchEvent(new Event("visibilitychange")));
  };
  try {
    installDesktop(["browser.begin"]);
    drawOpen(row.card(), true);
    await wait(0);
    expect(checks()).toBe(1);
    expect(within(step()).getByText(words)).toBeTruthy();
    // THE TAB HIDDEN AND SHOWN AGAIN checks nothing.
    hidden(true);
    await wait(60_000);
    hidden(false);
    await wait(120_000);
    expect(checks()).toBe(1);
    expect(within(step()).getByText(words)).toBeTruthy();
    // ASK CREWLET CLOSED AND OPENED AGAIN draws the card anew, and checks nothing.
    cleanup();
    drawOpen(row.card(), true);
    await wait(0);
    await wait(120_000);
    expect(checks()).toBe(1);
    expect(within(step()).getByText(words)).toBeTruthy();
    fireEvent.click(within(step()).getByRole("button", { name: row.press }));
    await wait(0);
    expect(checks()).toBe(2);
    expect(within(step()).queryByText(words)).toBeNull();
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    vi.useRealTimers();
    removeDesktop();
  }
});

// THE TEN-MINUTE QUESTION WAITS WHILE A REFUSED CHECK HAS ENDED THE CHECKING,
// AND FOR THE CHECK THAT GOES ON: it says Crewlet checked the step all that
// time, which it has not since the refusal, so it is asked only once Check
// now's check has answered, and not at all where that check reads the step
// done. Mutations: ask it whatever ended the checking, and it is asked at ten
// minutes; ask it once Check now takes the refusal back, its check out or
// not, and it is asked before the check answers.
test.each([
  { reads: "still to do", asked: true },
  { reads: "done", asked: false },
])(
  "a step whose checking a refused check ended is asked about once Check now's check reads it $reads",
  async ({ reads, asked }) => {
    vi.useFakeTimers();
    const words = "This node cannot record a check now.";
    const card = { ...watchPlan("next", "check"), proceeded: 1 };
    const done = { ...watchPlan("done", "check"), proceeded: 1 };
    let now: AssistantPlanCard = card;
    // THE FIRST CHECK IS REFUSED, which ends the checking, and Check now's is
    // out until the test answers it; a fresh copy, so every answer redraws.
    let checks = 0;
    let answer: (() => void) | null = null;
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/check" && ++checks === 1) {
        throw await engineRefusal(words);
      }
      if (route === "POST /assistant/cards/{id}/plan/check" && checks === 2) {
        await new Promise<void>((resolve) => void (answer = () => resolve()));
      }
      return { ...now };
    });
    const askForPlan = askedFor();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    try {
      installDesktop(["browser.begin"]);
      drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
      await wait(0);
      expect(within(step()).getByText(words)).toBeTruthy();
      await wait(660_000);
      expect(askForPlan).not.toHaveBeenCalled();
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
      for (let i = 0; i < 5; i++) await wait(0);
      // ITS CHECK IS OUT: the refusal is taken back, and nothing is asked yet.
      expect(answer).not.toBeNull();
      expect(within(step()).queryByText(words)).toBeNull();
      expect(askForPlan).not.toHaveBeenCalled();
      now = reads === "done" ? done : card;
      await act(async () => answer!());
      await wait(700);
      if (asked) {
        expect(askForPlan).toHaveBeenCalledWith(...UNCONFIRMED);
      } else {
        expect(stateOfStep("The reader works")).toBe("done");
        expect(askForPlan).not.toHaveBeenCalled();
      }
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A STEP DONE AGAIN IS WATCHED AFRESH: a check step asked about once ten
// minutes confirmed nothing, then read done and made current again by Do it
// again, is not asked at once, its question saying Crewlet checked it for ten
// minutes, but ten minutes after its new watch's first look. Mutation: keep
// the done step's clock, and Do it again asks at once.
test("a step done again is asked about ten minutes after its new watch's first look", async () => {
  vi.useFakeTimers();
  const card = { ...watchPlan("next", "check"), proceeded: 1 };
  const done: AssistantPlanCard = {
    ...card,
    steps: card.steps.map((s) =>
      s.id === "works" ? { ...s, state: "done" as const, reopenable: true } : s,
    ),
  };
  let now: AssistantPlanCard = card;
  let works = false;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check" && works) now = done;
    if (route === "POST /assistant/cards/{id}/plan/reopen") now = card;
    // A FRESH COPY, so every answer redraws the card.
    return { ...now };
  });
  const askForPlan = askedFor();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  try {
    installDesktop(["browser.begin"]);
    drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
    await wait(0);
    await wait(660_000);
    expect(askForPlan).toHaveBeenCalledOnce();
    // ITS NEXT CHECK READS IT DONE.
    works = true;
    await wait(60_000);
    await wait(700);
    expect(stateOfStep("The reader works")).toBe("done");
    works = false;
    const fold = within(stepItem("The reader works")).queryByRole("button", {
      name: /The reader works/,
    });
    if (fold?.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    fireEvent.click(
      within(stepItem("The reader works")).getByRole("button", { name: "Do it again" }),
    );
    for (let i = 0; i < 5; i++) await wait(0);
    await wait(700);
    expect(stateOfStep("The reader works")).not.toBe("done");
    expect(askForPlan).toHaveBeenCalledOnce();
    await wait(600_000);
    expect(askForPlan).toHaveBeenCalledTimes(2);
    expect(askForPlan).toHaveBeenLastCalledWith(...UNCONFIRMED);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// THE TEN-MINUTE QUESTION IS THE CARD'S OWN CLOCK: a step ten minutes after
// its watch's first look with nothing confirming it is asked about at that
// minute, whether its watch reads the plan or checks it, never at whatever
// next draws the card (its watch's looks fall at 9:55 and 10:55). Mutation:
// read the clock only when the card is drawn, and the question waits for the
// next look.
test.each(["read", "check"] as const)(
  "a step watched by its %s is asked about at ten minutes",
  async (how) => {
    vi.useFakeTimers();
    const card = { ...watchPlan("next", how), proceeded: 1 };
    call.mockImplementation(async () => card);
    const askForPlan = askedFor();
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    try {
      installDesktop(["browser.begin"]);
      drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
      await wait(0);
      await wait(599_999);
      expect(askForPlan).not.toHaveBeenCalled();
      await wait(1);
      await wait(0);
      expect(askForPlan).toHaveBeenCalledWith(...UNCONFIRMED);
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A STEP WHOSE READS THE ENGINE HOLDS IS NOT ASKED ABOUT: the question says
// Crewlet checked it for ten minutes, which a watch held from its first look
// never did, so the minute passes, and the card drawn again (Ask Crewlet
// closed and opened) asks nothing; a read answered as the tab is come back to
// lifts the hold, and the question is asked then. Mutation: ask on the clock
// whatever holds the reads, and the question is asked while they are held.
test("a step held from its first look is asked about once its reads go on, never while held", async () => {
  vi.useFakeTimers();
  const words = "This node cannot read the plan now.";
  const card = { ...watchPlan("next", "read"), proceeded: 1 };
  const refusal = await engineRefusal(words);
  let sent = 0;
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan" && ++sent === 2) throw refusal;
    return card;
  });
  const askForPlan = askedFor();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  try {
    installDesktop(["browser.begin"]);
    const view = drawOpen(card, true, {
      ...handlers(),
      askForPlan,
      askInBrowser: vi.fn(),
    } as typeof on);
    await wait(0);
    expect(within(step()).getByText(words)).toBeTruthy();
    await wait(660_000);
    expect(askForPlan).not.toHaveBeenCalled();
    view.setOpen(false);
    await wait(0);
    view.setOpen(true);
    await wait(540_000);
    expect(askForPlan).not.toHaveBeenCalled();
    expect(within(step()).getByText(words)).toBeTruthy();
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    expect(within(step()).queryByText(words)).toBeNull();
    expect(askForPlan).toHaveBeenCalledWith(...UNCONFIRMED);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A HOLD ON A STEP'S READS IS NO REFUSAL OF ITS ACT: a step the runner asked
// about, once ten minutes confirmed nothing, is still watched by reading the
// plan, and when the engine holds those reads it says why and no longer that
// it keeps checking, but keeps the press its question left. Mutation: count
// the hold as the act's refusal, and the press turns to Try again, which
// would ask the question again for a read the engine refused.
test("a step asked about whose reads are held keeps its own press, and says why", async () => {
  vi.useFakeTimers();
  const words = "This node cannot read the plan now.";
  const card = { ...watchPlan("next", "read"), proceeded: 1 };
  const refusal = await engineRefusal(words);
  let refuse = false;
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan" && refuse) {
      refuse = false;
      throw refusal;
    }
    return card;
  });
  const askForPlan = vi.fn(
    async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => null,
  );
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  const buttons = () =>
    within(step())
      .queryAllByRole("button")
      .map((b) => b.textContent);
  const askedHow =
    "Ask Crewlet asks you in the chat how to go on, and Crewlet keeps checking until this is done.";
  try {
    installDesktop(["browser.begin"]);
    drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
    await wait(0);
    // TEN MINUTES WITH NOTHING CONFIRMING IT: the runner asks how to go on.
    await wait(660_000);
    expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "works", "unconfirmed"));
    expect(within(step()).getByText(askedHow)).toBeTruthy();
    const pressed = buttons();
    expect(pressed).toEqual(["Check now", "Continue"]);
    // HELD: the words, no checking line, and the same press as before.
    refuse = true;
    await wait(60_000);
    expect(within(step()).getByText(words)).toBeTruthy();
    expect(within(step()).queryByText(askedHow)).toBeNull();
    expect(buttons()).toEqual(pressed);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A VENDOR RE-READ REFUSED IS NO REFUSAL OF THE STEP'S ACT: on an agent's own
// account asked about once ten minutes confirmed nothing, here or by another
// tab, Check now reads the agent at the vendor again, and the vendor's
// refusal is said on the step beside the press its question left, and beside
// the line naming that press where another tab took the question; Try again
// would ask the question again for a read the vendor refused. Mutation: count
// the re-read's words as the act's refusal, or let them hide the other tab's
// line, and this fails.
test.each([
  { where: "here", elsewhere: false },
  { where: "in another tab", elsewhere: true },
])(
  "a vendor re-read refused on a step asked about $where keeps its own press, and says why",
  async ({ elsewhere }) => {
    vi.useFakeTimers();
    const running = { ...seatPlan("ran", "auto"), proceeded: 1 };
    const card = elsewhere
      ? claimedInOtherTab(running, SEAT_INVITE, "unconfirmed", "run-1")
      : running;
    call.mockImplementation(async () => card);
    const done = "/setup/integrations/google_play/access/seats/sre/google_play/done";
    const refused = "The vendor would not show this account now.";
    let vendorRefuses = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const path = new URL(String(input), "http://engine.test").pathname;
        if ((init?.method ?? "GET").toUpperCase() === "POST" && path === done && vendorRefuses) {
          return engineJson({ error: "forbidden", message: refused }, 403);
        }
        return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        });
      }),
    );
    const askForPlan = vi.fn(
      async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => null,
    );
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("Invite SRE's own account");
    const buttons = () =>
      within(step())
        .queryAllByRole("button")
        .map((b) => b.textContent);
    const taken = () =>
      within(step()).queryByText(
        "Ask Crewlet started this step in another tab or window. Press Continue to start it here instead.",
      ) !== null;
    try {
      installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
      drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
      await wait(0);
      // TEN MINUTES WITH NOTHING CONFIRMING IT: the runner asks how to go on,
      // where another tab has not.
      await wait(660_000);
      expect(askForPlan).toHaveBeenCalledTimes(elsewhere ? 0 : 1);
      expect(buttons()).toEqual(["Check now", "Continue"]);
      expect(taken()).toBe(elsewhere);
      // THE VENDOR REFUSES the re-read at Check now: said, beside the same press.
      vendorRefuses = true;
      fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
      for (let i = 0; i < 5; i++) await wait(0);
      expect(within(step()).getByText(refused)).toBeTruthy();
      expect(buttons()).toEqual(["Check now", "Continue"]);
      expect(taken()).toBe(elsewhere);
    } finally {
      vi.useRealTimers();
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

/** What a step asked about says while its question is out and its watch goes on. */
const ASKED_HOW =
  "Ask Crewlet asks you in the chat how to go on, and Crewlet keeps checking until this is done.";

// A CHECK THAT ENDED A WATCH IS NO REFUSAL OF THE STEP'S ACT: a step asked
// about once ten minutes confirmed nothing is still watched by its check, and
// a check the engine refuses with no wait ends the watch, the step saying why
// and no longer that it keeps checking, but keeping the press its question
// left. Mutation: count the refused check as the act's refusal, and the press
// turns to Try again, which would ask the question again for a check the
// engine refused.
test("a step asked about whose check is refused keeps its own press, and says why", async () => {
  vi.useFakeTimers();
  const words = "This node cannot record a check now.";
  const card = { ...watchPlan("next", "check"), proceeded: 1 };
  const refusal = await engineRefusal(words);
  let refuse = false;
  // A FRESH COPY, so every check redraws the card.
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/check" && refuse) {
      refuse = false;
      throw refusal;
    }
    return { ...card };
  });
  const askForPlan = vi.fn(
    async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => null,
  );
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  const buttons = () =>
    within(step())
      .queryAllByRole("button")
      .map((b) => b.textContent);
  try {
    installDesktop(["browser.begin"]);
    drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
    await wait(0);
    // TEN MINUTES WITH NOTHING CONFIRMING IT: the runner asks how to go on.
    await wait(660_000);
    expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "works", "unconfirmed"));
    expect(within(step()).getByText(ASKED_HOW)).toBeTruthy();
    expect(buttons()).toEqual(["Check now", "Continue"]);
    // THE NEXT CHECK REFUSED WITH NO WAIT: the words, no checking line, and
    // the same press as before.
    refuse = true;
    await wait(60_000);
    expect(within(step()).getByText(words)).toBeTruthy();
    expect(within(step()).queryByText(ASKED_HOW)).toBeNull();
    expect(buttons()).toEqual(["Check now", "Continue"]);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A CHECK THAT ENDED A WATCH IS SAID ONLY WHILE ITS STEP IS WATCHED BY ITS
// CHECK: once a read since finds the step's run refuted, and the runner runs
// it again in the browser, the refusal that ended the old watch is no word of
// the new run's. Mutation: say a stopped watch's words whatever the step's
// act, and the run carries the old refusal.
test("a check that ended a watch is not said on the run that follows it", async () => {
  vi.useFakeTimers();
  const words = "This node cannot record a check now.";
  const reader = (refuted: boolean): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: refuted ? ("failed" as const) : ("checking" as const),
            watch: "check",
            run: {
              turn_id: "run-1",
              outcome: "done",
              said: "Invited the reader.",
              at: "2026-12-01T09:00:00Z",
              attempt: 1,
            },
            ...(refuted
              ? {
                  check: {
                    outcome: "missing" as const,
                    said: "The reader is not listed at Play Console yet.",
                    at: "2026-12-01T09:05:00Z",
                  },
                }
              : {}),
          }
        : s,
    ),
  });
  let now = reader(false);
  const refusals = [await engineRefusal(words)];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return now;
  });
  const askInBrowser = vi.fn(
    async (_: AssistantBrowserRequest, __: AssistantTurnBrowser): Promise<SendRefusal | null> =>
      null,
  );
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("Invite the company reader");
  try {
    installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    drawOpen(now, true, { ...handlers(), askInBrowser } as typeof on);
    await wait(0);
    expect(within(step()).getByText(words)).toBeTruthy();
    // A READ SINCE FINDS THE RUN REFUTED, and the runner runs it again.
    now = reader(true);
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    await wait(700);
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(within(step()).queryByText(words)).toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A REFUSED CHECK ENDS ITS OWN WATCH ALONE: once a read finds the step's run
// refuted and the runner runs it again, the watch that follows the new run
// checks on its own, the old run's refusal neither said nor ending it.
// Mutation: keep a watch's end by its step, and the new run's watch checks
// nothing, under the old run's words.
test("a check that ended a run's watch ends no watch of the run after it", async () => {
  vi.useFakeTimers();
  const words = "This node cannot record a check now.";
  const ran = (turn: string, attempt: number, at: string) => ({
    turn_id: turn,
    outcome: "done" as const,
    said: "Invited the reader.",
    at,
    attempt,
  });
  const reader = (stage: "watched" | "refuted" | "ran again"): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: stage === "refuted" ? ("failed" as const) : ("checking" as const),
            watch: "check",
            run:
              stage === "ran again"
                ? ran("run-2", 2, "2026-12-01T09:10:00Z")
                : ran("run-1", 1, "2026-12-01T09:00:00Z"),
            ...(stage === "refuted"
              ? {
                  check: {
                    outcome: "missing" as const,
                    said: "The reader is not listed at Play Console yet.",
                    at: "2026-12-01T09:05:00Z",
                  },
                }
              : {}),
          }
        : s,
    ),
  });
  let now = reader("watched");
  const refusals = [await engineRefusal(words)];
  call.mockImplementation(async (route: string) => {
    const refusal = route === "POST /assistant/cards/{id}/plan/check" && refusals.shift();
    if (refusal) throw refusal;
    return now;
  });
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const askInBrowser = vi.fn(
    async (_: AssistantBrowserRequest, __: AssistantTurnBrowser): Promise<SendRefusal | null> =>
      null,
  );
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("Invite the company reader");
  try {
    installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    drawOpen(now, true, { ...handlers(), askInBrowser } as typeof on);
    await wait(0);
    expect(within(step()).getByText(words)).toBeTruthy();
    const checked = checks();
    // A READ SINCE FINDS THE RUN REFUTED, and the runner runs it again.
    now = reader("refuted");
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    await wait(700);
    expect(askInBrowser).toHaveBeenCalledOnce();
    // THE NEW RUN DID THE STEP, drawn once the run's start has been on screen
    // its 700 ms: its own watch checks it at once, the old run's words unsaid.
    now = reader("ran again");
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    await wait(700);
    await wait(0);
    expect(checks()).toBeGreaterThan(checked);
    expect(within(step()).queryByText(words)).toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A QUESTION TURNED AWAY IS SAID UNTIL A PRESS, AND NEVER SAID TO BE ASKED: a
// step asked about once ten minutes confirmed nothing, its question turned
// away twice with no answer in view, says why with Try again and only that
// Crewlet checks again, and the watch's next check, answered, takes neither
// back. Mutation: let a check take back the act's words, or say Ask Crewlet
// asks a question it was refused, and this fails.
test("a step whose question was turned away says so until a press, and never that it is asked", async () => {
  vi.useFakeTimers();
  const card = { ...watchPlan("next", "check"), proceeded: 1 };
  // A FRESH COPY, so every check redraws the card.
  call.mockImplementation(async () => ({ ...card }));
  const askForPlan = vi.fn(async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> =>
    refusal("An answer is still running.", "assistant_turn_running"),
  );
  const checks = () =>
    call.mock.calls.filter(([r]) => r === "POST /assistant/cards/{id}/plan/check").length;
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  const step = () => stepItem("The reader works");
  const buttons = () =>
    within(step())
      .queryAllByRole("button")
      .map((b) => b.textContent);
  const words =
    "An answer was still running in this conversation, so this step did not start. Press Try again once it ends.";
  try {
    installDesktop(["browser.begin"]);
    drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
    await wait(0);
    await wait(660_000);
    expect(askForPlan).toHaveBeenCalledTimes(2);
    expect(within(step()).getByText(words)).toBeTruthy();
    expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
    expect(within(step()).queryByText(ASKED_HOW)).toBeNull();
    expect(buttons()).toEqual(["Check now", "Try again"]);
    // THE WATCH'S NEXT CHECK, answered, takes nothing back.
    const checked = checks();
    await wait(60_000);
    expect(checks()).toBeGreaterThan(checked);
    expect(within(step()).getByText(words)).toBeTruthy();
    expect(buttons()).toEqual(["Check now", "Try again"]);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A QUESTION THE ENGINE REFUSED, WHATEVER ITS CODE, IS SAID ON ITS STEP AND
// NEVER SAID TO BE ASKED: a step asked about once ten minutes confirmed
// nothing, its question refused for anything but an answer still running,
// says why inside the step, once, with Try again and only that Crewlet
// checks again; Try again asks again, and the words go. Mutation: send a
// refusal to the card by its code alone, and the step says Ask Crewlet asks
// it, beside Continue.
test.each([
  { why: "two answers running", code: "assistant_busy", said: "Question limit reached." },
  {
    why: "a spent budget",
    code: "budget_exhausted",
    said: "The company's token budget for this window is spent.",
  },
  {
    why: "no answer from the engine",
    code: "",
    said: "The question could not be sent. Check your connection and try again.",
  },
])(
  "a step whose question was refused for $why says so on the step, and never that it is asked",
  async ({ code, said }) => {
    vi.useFakeTimers();
    const card = { ...watchPlan("next", "check"), proceeded: 1 };
    // A FRESH COPY, so every check redraws the card.
    call.mockImplementation(async () => ({ ...card }));
    let answer: SendRefusal | null = refusal(said, code);
    const askForPlan = vi.fn(
      async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => answer,
    );
    const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
    const step = () => stepItem("The reader works");
    const buttons = () =>
      within(step())
        .queryAllByRole("button")
        .map((b) => b.textContent);
    try {
      installDesktop(["browser.begin"]);
      drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
      await wait(0);
      await wait(660_000);
      expect(askForPlan).toHaveBeenCalledOnce();
      expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "works", "unconfirmed"));
      expect(screen.getAllByText(said).map((s) => step().contains(s))).toEqual([true]);
      expect(within(step()).getByText(CHECKS_AGAIN)).toBeTruthy();
      expect(within(step()).queryByText(ASKED_HOW)).toBeNull();
      expect(buttons()).toEqual(["Check now", "Try again"]);
      // TRY AGAIN ASKS AGAIN, taking the words back.
      answer = null;
      fireEvent.click(within(step()).getByRole("button", { name: "Try again" }));
      for (let i = 0; i < 5; i++) await wait(0);
      expect(askForPlan).toHaveBeenCalledTimes(2);
      expect(screen.queryByText(said)).toBeNull();
      expect(within(step()).getByText(ASKED_HOW)).toBeTruthy();
    } finally {
      vi.useRealTimers();
      removeDesktop();
    }
  },
);

// A STEP IN CREWLET WHOSE QUESTION WAS REFUSED IS NOT BEING PREPARED: the
// plain question a step that needs choices asks, refused for anything but an
// answer still running, says why on the step with Try again, never that Ask
// Crewlet prepares it, and Try again asks again. Mutation: send the refusal
// to the card by its code alone, and the step says it is being prepared.
test("a step in Crewlet whose question was refused says so on the step, never that it is prepared", async () => {
  const base = watchPlan("next", "check");
  const card: AssistantPlanCard = {
    ...base,
    proceeded: 1,
    steps: base.steps.map((s) =>
      s.id === "works" ? { ...s, kind: "crewlet" as const, watch: undefined } : s,
    ),
  };
  call.mockImplementation(async () => ({ ...card }));
  const said = "Question limit reached.";
  let answer: SendRefusal | null = refusal(said, "assistant_busy");
  const askForPlan = vi.fn(
    async (_: AssistantPlanStepRequest): Promise<SendRefusal | null> => answer,
  );
  const step = () => stepItem("The reader works");
  const asking = "Ask Crewlet is preparing this from your goal.";
  try {
    installDesktop(["browser.begin"]);
    drawOpen(card, true, { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on);
    await waitFor(() => expect(within(step()).queryByText(said)).not.toBeNull());
    expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "works", "ask"));
    expect(screen.getAllByText(said)).toHaveLength(1);
    expect(within(step()).queryByText(asking)).toBeNull();
    answer = null;
    fireEvent.click(within(step()).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(askForPlan).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(within(step()).queryByText(asking)).not.toBeNull());
    expect(screen.queryByText(said)).toBeNull();
  } finally {
    removeDesktop();
  }
});

// A BROWSER SEND THE ENGINE REFUSED IS SAID ONCE, BY ITS RUN IN ITS STEP: the
// session draws the refused send as the step's run ("Not started in your
// browser", in the engine's words), so the card says it nowhere else.
// Mutation: say the refusal on the card as well, and it is said twice.
test("a browser send the engine refused is said once, by its run in its step", async () => {
  const before = { ...browserPlan, mode: "auto" as const, proceeded: 1 };
  leaseEngine(before);
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const said = "Question limit reached.";
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> =>
    refusal(said, "assistant_busy"),
  );
  try {
    const view = drawInPanel(before, { ...handlers(), askInBrowser } as typeof on);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    await act(async () => {});
    // THE SESSION DRAWS THE REFUSED SEND AS THE STEP'S RUN.
    view.redraw([
      { ...runTurn("reader", "refused"), id: "", refusal: refusal(said, "assistant_busy") },
    ]);
    const step = stepItem("Invite the company reader");
    expect(within(step).getByText("Not started in your browser")).toBeTruthy();
    expect(screen.getAllByText(said).map((s) => step.contains(s))).toEqual([true]);
  } finally {
    removeDesktop();
  }
});

// FOCUS AND WORDS FOLLOW THE RUNNER: once a way is chosen focus lands on the
// step under way, in either way, and after Try again on the step it picked
// up; what the runner starts is said aloud. Mutation: leave focus where the
// pressed button was, or say nothing, and this fails.
test("focus lands on the step after a choice and after Try again, and the runner is heard", async () => {
  const said: string[] = [];
  const ui = await import("@crewlethq/ui");
  const heard = vi.spyOn(ui, "announce").mockImplementation((text: string) => void said.push(text));
  let now = unstarted();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...unstarted(), mode: body.mode };
    return now;
  });
  let answer: () => Promise<unknown> = async () => {
    throw { name: "CrewletDesktopError", code: "denied", message: "No." };
  };
  installDesktop(["browser.begin"], () => answer());
  const onStep = () =>
    document.activeElement?.hasAttribute("data-step-task") === true &&
    document.activeElement.closest("li") === stepItem("Invite the company reader");
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const auto = within(await screen.findByRole("group", { name: WAYS })).getByRole("button", {
      name: AUTO_WAY,
    });
    auto.focus();
    fireEvent.click(auto);
    await waitFor(() => expect(screen.queryByRole("group", { name: WAYS })).toBeNull());
    await waitFor(() => expect(onStep()).toBe(true));
    const step = stepItem("Invite the company reader");
    const retry = await within(step).findByRole("button", { name: "Try again" });
    expect(said).toContain("Waiting for you to allow it in the Crewlet app");
    // WHY IT STOPPED is said once, by its live callout.
    expect(said.some((s) => s.includes("You did not let Crewlet"))).toBe(false);
    expect(
      within(step)
        .getByText("You did not let Crewlet work in your browser, so nothing was started.")
        .closest("[aria-live]")
        ?.getAttribute("aria-live"),
    ).toBe("polite");
    answer = () => new Promise(() => {});
    retry.focus();
    fireEvent.click(retry);
    await waitFor(() => expect(onStep()).toBe(true));
    // WALKED THROUGH, focus lands on the guided step the same way.
    await switchTo(GUIDE_WAY);
    expect(
      await within(stepItem("Invite the company reader")).findByRole("button", {
        name: "Check now",
      }),
    ).toBeTruthy();
    await waitFor(() => expect(onStep()).toBe(true));
  } finally {
    heard.mockRestore();
    removeDesktop();
  }
});

// A HELD STEP'S CHECK NOW LEAVES FOCUS IN THE CARD: on a step read in place
// that nothing watches (a saved key, a change being applied, a value only the
// person gives) Check now is drawn only while its reads are held, so the
// answer to the read it makes takes it away, and the focus it held lands on
// the step's own content, never on the page; a watched step's Check now
// stays, and keeps focus. Mutation: land focus only where a press names it,
// and focus falls to the page.
test.each(heldKinds)(
  "Check now on $kind whose reads are held leaves focus in the card",
  async (row) => {
    const words = "This node cannot read the plan now.";
    try {
      const wait = await holdReads(row.card, await engineRefusal(words));
      const step = () => stepItem(row.title);
      const press = within(step()).getByRole("button", { name: "Check now" });
      press.focus();
      fireEvent.click(press);
      await wait(0);
      expect(within(step()).queryByText(words)).toBeNull();
      if (row.watched) {
        expect(document.activeElement).toBe(
          within(step()).getByRole("button", { name: "Check now" }),
        );
      } else {
        expect(within(step()).queryByRole("button", { name: "Check now" })).toBeNull();
        const task = step().querySelector("[data-step-task]");
        expect(task).not.toBeNull();
        expect(document.activeElement).toBe(task);
      }
    } finally {
      vi.useRealTimers();
      vi.restoreAllMocks();
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

// A HOLD LIFTED BY ANOTHER READ HANDS ITS CHECK NOW'S FOCUS TO THE STEP, AND
// MOVES NO FOCUS THE PERSON TOOK OFF IT: a change being applied, its reads
// held, is read again as the person comes back to the tab, and the answer
// takes Check now away; focus it held lands on the step's own content, and
// focus the person moved off it first stays where they put it. Mutation:
// land focus only after a press, or remember it past the person's own move,
// and this fails.
test.each([
  { focus: "holding focus", left: false },
  { focus: "the person left", left: true },
])("a held step's Check now $focus, once another read lifts the hold", async ({ left }) => {
  try {
    const wait = await holdReads(
      applyingNext,
      await engineRefusal("This node cannot read the plan now."),
    );
    const step = () => stepItem("Cap the release agent");
    const press = within(step()).getByRole("button", { name: "Check now" });
    press.focus();
    if (left) press.blur();
    act(() => void window.dispatchEvent(new Event("focus")));
    await wait(0);
    expect(press.isConnected).toBe(false);
    const task = step().querySelector("[data-step-task]");
    expect(task).not.toBeNull();
    expect(document.activeElement).toBe(left ? document.body : task);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// FOCUS IS KEPT WHILE THE WINDOW IS BEHIND: another app in front blurs the
// control holding focus, which the document keeps, so a held step's Check now
// that goes meanwhile, its own read answered or the hold lifted by an
// answer's end, still hands its focus to the step for the person's return.
// Mutation: forget focus at any blur nothing in the card is related to, and
// focus falls to the page.
test.each([
  { goes: "pressed as the window goes behind", pressed: true },
  { goes: "as an answer's end lifts the hold behind the window", pressed: false },
])("a held step's Check now $goes leaves focus on the step", async ({ pressed }) => {
  const { blurWindow } = await import("~/test/windowFocus.ts");
  try {
    const wait = await holdReads(
      applyingNext,
      await engineRefusal("This node cannot read the plan now."),
    );
    const step = () => stepItem("Cap the release agent");
    const press = within(step()).getByRole("button", { name: "Check now" });
    press.focus();
    if (pressed) fireEvent.click(press);
    blurWindow();
    if (!pressed) act(() => void [...turnDone].forEach((told) => told()));
    await wait(0);
    expect(press.isConnected).toBe(false);
    const task = step().querySelector("[data-step-task]");
    expect(task).not.toBeNull();
    expect(document.activeElement).toBe(task);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

/** The goal plan's read step, `works`, with a check step after it. */
function readThenCheck(works: "next" | "done"): AssistantPlanCard {
  const card = watchPlan(works, "read");
  return {
    ...card,
    steps: [
      ...card.steps,
      {
        id: "stays",
        title: "The reader stays",
        where: "Crewlet",
        kind: "check",
        state: works === "done" ? "next" : "waiting",
        reopenable: false,
        watch: "check",
      },
    ],
  };
}

/** The plan's title, where focus lands with no step under way to take it. */
const planTitle = () => screen.getByRole("heading", { level: 3, name: plan.title });

// A CONTROL THAT GOES WITH FOCUS HANDS IT TO THE STEP UNDER WAY, ELSE TO THE
// PLAN'S TITLE: a step's Check now whose read finds it done lands focus on
// the next step's own content, or on the title where no step is left to do,
// and Stop plan on the title. Mutation: land focus only where a press names
// it, or only on a step, and focus falls to the page.
test.each([
  {
    goes: "Check now on a step whose read finds it done",
    lands: "the next step",
    before: () => readThenCheck("next"),
    after: () => readThenCheck("done"),
    control: () => within(stepItem("The reader works")).getByRole("button", { name: "Check now" }),
    landing: () => stepItem("The reader stays").querySelector("[data-step-task]"),
  },
  {
    goes: "Check now on the last step, its read finding it done",
    lands: "the plan's title",
    before: () => watchPlan("next", "read"),
    after: () => watchPlan("done", "read"),
    control: () => within(stepItem("The reader works")).getByRole("button", { name: "Check now" }),
    landing: planTitle,
  },
  {
    goes: "Stop plan",
    lands: "the plan's title",
    before: () => watchPlan("next", "read"),
    after: () => ({ ...watchPlan("next", "read"), stopped: true }),
    control: () => screen.getByRole("button", { name: "Stop plan" }),
    landing: planTitle,
  },
])("$goes hands its focus to $lands", async (row) => {
  vi.useFakeTimers();
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  let now = row.before();
  call.mockImplementation(async () => now);
  try {
    installDesktop(["browser.begin"]);
    drawOpen(now, true);
    await wait(0);
    const control = row.control();
    control.focus();
    now = row.after();
    fireEvent.click(control);
    await wait(0);
    await wait(700);
    expect(control.isConnected).toBe(false);
    const landing = row.landing();
    expect(landing).not.toBeNull();
    expect(document.activeElement).toBe(landing);
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// A DO IT AGAIN PRESS DOES NOT OUTLIVE A REVISION: a press that asked for the
// steps after the one done again never starts one a later revision changed,
// which the engine holds for the person's press. Mutation: let an earlier
// press's ask lift the engine's hold, and the browser is asked again.
test("a Do it again press does not start a step a later revision changed", async () => {
  const reader = browserPlan.steps.find((s) => s.id === "reader")!;
  const card = (o: { readerDone: boolean; rev: number; awaits: boolean }): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    revision: o.rev,
    ...(o.rev > 1 ? { revised: { edited: ["second"], reason: "another site" } } : {}),
    steps: browserPlan.steps.flatMap((s) =>
      s.id === "reader"
        ? [
            o.readerDone
              ? {
                  ...s,
                  reopenable: true,
                  state: "done" as const,
                  run: {
                    turn_id: "t",
                    outcome: "done" as const,
                    said: "Invited.",
                    at: "",
                    attempt: 1,
                  },
                }
              : { ...s, state: "next" as const },
            {
              ...reader,
              id: "second",
              title: "Invite the second reader",
              state: o.readerDone ? ("next" as const) : ("waiting" as const),
              ...(o.awaits ? { awaits_press: true } : {}),
              // STARTED BEFORE THIS VIEW: its run is the one Do it again replaces.
              ...(o.readerDone && o.rev === 1
                ? { claim: { act: "browser" as const, tab: OTHER_TAB } }
                : {}),
            },
          ]
        : [s],
    ),
  });
  let now = card({ readerDone: true, rev: 1, awaits: false });
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/reopen") {
      now = card({ readerDone: false, rev: 1, awaits: false });
    }
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const item = await waitFor(() => stepItem("Invite the company reader"));
    const fold = within(item).queryByRole("button", { name: /Invite the company reader/ });
    if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    fireEvent.click(
      await within(stepItem("Invite the company reader")).findByRole("button", {
        name: "Do it again",
      }),
    );
    const dialog = screen.queryByRole("dialog", { name: "Do this step again?" });
    if (dialog) fireEvent.click(within(dialog).getByRole("button", { name: "Do it again" }));
    await waitFor(() => expect(begins()).toBe(1));
    now = card({ readerDone: true, rev: 2, awaits: true });
    await act(async () => {
      for (const told of turnDone) told();
    });
    expect(
      await within(stepItem("Invite the second reader")).findByRole("button", { name: "Continue" }),
    ).toBeTruthy();
    await act(async () => {});
    expect(begins()).toBe(1);
  } finally {
    removeDesktop();
  }
});

// A CHOICE THAT PREDATES THE ENGINE'S HOLD SAVES NOTHING: a key step the
// choice asked for while no key was held, later held by the engine for a
// press with a key arrived, waits for Continue. Mutation: let the choice's
// ask lift the engine's hold, and the key is saved with no press on the step.
test("a key step the engine holds for a press saves nothing on a press that predates the mark", async () => {
  let now = keyPlanOf(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  const engine = keyEngine(0);
  try {
    drawWithStepUp(now, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    await pressWay(AUTO_WAY);
    await screen.findByText(/^Recorded: Let Ask Crewlet do it/);
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
    const k = keyPlanOf("auto");
    now = { ...k, steps: [k.steps[0]!, { ...k.steps[1]!, awaits_press: true }] };
    await act(async () => {
      for (const told of turnDone) told();
    });
    act(() => {
      routeFile(
        {
          kind: "app_store_connect",
          field: "identity:growth:app_store_connect",
          plan: plan.plan_id,
          step: "hand-in",
        },
        "-----BEGIN PRIVATE KEY-----",
      );
    });
    expect(
      await within(stepItem("Hand the key to Crewlet")).findByRole("button", { name: "Continue" }),
    ).toBeTruthy();
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A SETUP CHANGE IS ASKED FOR, NOT FILLED: the runner asks the plan's own
// question for a setup step's change, which leaves the composer, opens no
// page and fills no form; a question the engine turns away is said on the
// plan. Mutation: fill through Do it, or drop the refusal, and this fails.
test("a setup change step is asked for by the plan's own question, and a refusal is said on the plan", async () => {
  const setupChange = (mode?: "auto" | "guide"): AssistantPlanCard => ({
    ...unstarted(),
    mode,
    steps: unstarted().steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: "done" as const,
            run: { turn_id: "t", outcome: "done" as const, said: "", at: "", attempt: 1 },
          }
        : s.id === "enabled"
          ? { ...s, state: "next" as const }
          : s,
    ),
  });
  let now = setupChange(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = setupChange(body.mode);
    return now;
  });
  installDesktop(["browser.begin"]);
  const ask = vi.fn();
  const openHere = vi.fn();
  const askForPlan = vi.fn(async () => refusal("Ask Crewlet is busy with another question."));
  try {
    draw(now, {
      using: { ...handlers(), ask, openHere, askForPlan, askInBrowser: vi.fn() } as typeof on,
    });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "enabled", "fill")));
    expect(ask).not.toHaveBeenCalled();
    expect(openHere).not.toHaveBeenCalled();
    expect(await screen.findByText("Ask Crewlet is busy with another question.")).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

// DO IT AGAIN ARMS NOTHING UNTIL THE ENGINE REOPENED IT: a reopen the engine
// refuses leaves no ask behind, so when Ask Crewlet later makes the step
// current again it waits for Continue. Mutation: arm before the reopen is
// answered, and the browser is asked with no press.
test("a Do it again the engine refuses asks for nothing later", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  const done = {
    ...browserPlan,
    mode: "auto" as const,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            reopenable: true,
            state: "done" as const,
            run: { turn_id: "t", outcome: "done" as const, said: "Invited.", at: "", attempt: 1 },
          }
        : s,
    ),
  };
  let now: AssistantPlanCard = done;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/reopen") {
      throw new RestError(409, { error: "invalid_input", detail: "Not now." }, null, true);
    }
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const item = await waitFor(() => stepItem("Invite the company reader"));
    const fold = within(item).queryByRole("button", { name: /Invite the company reader/ });
    if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    fireEvent.click(
      await within(stepItem("Invite the company reader")).findByRole("button", {
        name: "Do it again",
      }),
    );
    const dialog = screen.queryByRole("dialog", { name: "Do this step again?" });
    if (dialog) fireEvent.click(within(dialog).getByRole("button", { name: "Do it again" }));
    expect(await screen.findByText("Not now.")).toBeTruthy();
    // ASK CREWLET REOPENS IT later.
    now = { ...browserPlan, mode: "auto" };
    await act(async () => {
      for (const told of turnDone) told();
    });
    await act(async () => {});
    expect(begins()).toBe(0);
  } finally {
    removeDesktop();
  }
});

// THE CHOICE IS MADE ON THE REVISION THE PERSON SAW: the mode move names it, and
// one the engine refuses as stale reads the plan again. Mutation: send no
// revision, or keep the stale plan, and this fails.
test("Let Ask Crewlet do it names the revision it was pressed on, and a stale one reads the plan again", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") {
      throw new RestError(
        409,
        { error: "invalid_input", message: "The plan changed; read it again." },
        null,
        true,
      );
    }
    return unstarted();
  });
  installDesktop(["browser.begin"]);
  try {
    draw(unstarted(), { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await waitFor(() => expect(call).toHaveBeenCalled());
    const reads = () =>
      call.mock.calls.filter(([r]) => r === "GET /assistant/cards/{id}/plan").length;
    const before = reads();
    await pressWay(AUTO_WAY);
    await waitFor(() =>
      expect(call).toHaveBeenCalledWith(
        "POST /assistant/cards/{id}/plan/mode",
        expect.objectContaining({ mode: "auto", revision: 1 }),
        expect.anything(),
      ),
    );
    await waitFor(() => expect(reads()).toBe(before + 1));
  } finally {
    removeDesktop();
  }
});

// A CHOICE THE ENGINE REFUSED IS SAID IN ITS WORDS, AND ONE IT DID NOT ANSWER
// BY WHO ANSWERED (`refusalText`), as a refused move is: a gateway's JSON
// carries a detail of its own, and the engine's refusal naming no detail says
// its sentence, never its code. Mutation: say the refusal's `message`, and
// the gateway's detail and the engine's bare code are drawn.
test("a refused choice says the engine's words, or who answered where it did not", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  let refusal = new RestError(502, { error: "bad_gateway", detail: "Upstream timed out" });
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") throw refusal;
    return unstarted();
  });
  installDesktop(["browser.begin"]);
  try {
    draw(unstarted(), { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    expect(await screen.findByText("Something in front of the engine answered 502.")).toBeTruthy();
    expect(screen.queryByText(/Upstream timed out/)).toBeNull();
    refusal = new RestError(
      409,
      { error: "plan_moved", message: "The plan moved on." },
      null,
      true,
    );
    await pressWay(AUTO_WAY);
    expect(await screen.findByText("The plan moved on.")).toBeTruthy();
    expect(screen.queryByText("plan_moved")).toBeNull();
  } finally {
    removeDesktop();
  }
});

// A HOLD THIS VIEW SAW OUTLASTS AN ANSWER WITHOUT IT: a step the engine held
// from an earlier revision, on a plan at a later one that no longer marks it
// as revised, does not start by itself after the person's Do it again on an
// earlier step, even where an answer drops the mark, and its Continue tells
// the engine before it starts. Mutation: read the hold from the latest
// answer alone, and the browser is asked a second time or the engine is not
// told.
test("a Do it again on an earlier step does not start a later step the engine held", async () => {
  const reader = browserPlan.steps.find((s) => s.id === "reader")!;
  const card = (o: { readerDone: boolean; marked: boolean }): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    revision: 3,
    revised: { reason: "another note" },
    steps: browserPlan.steps.flatMap((s) =>
      s.id === "reader"
        ? [
            o.readerDone
              ? {
                  ...s,
                  reopenable: true,
                  state: "done" as const,
                  run: {
                    turn_id: "t",
                    outcome: "done" as const,
                    said: "Invited.",
                    at: "",
                    attempt: 1,
                  },
                }
              : { ...s, state: "next" as const },
            {
              ...reader,
              id: "second",
              title: "Invite the second reader",
              state: o.readerDone ? ("next" as const) : ("waiting" as const),
              ...(o.marked ? { awaits_press: true } : {}),
            },
          ]
        : [s],
    ),
  });
  let now = card({ readerDone: true, marked: true });
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/reopen") {
      now = card({ readerDone: false, marked: false });
    }
    return now;
  });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await within(stepItem("Invite the second reader")).findByRole("button", { name: "Continue" });
    const item = stepItem("Invite the company reader");
    const fold = within(item).queryByRole("button", { name: /Invite the company reader/ });
    if (fold && fold.getAttribute("aria-expanded") === "false") fireEvent.click(fold);
    fireEvent.click(
      await within(stepItem("Invite the company reader")).findByRole("button", {
        name: "Do it again",
      }),
    );
    const dialog = screen.queryByRole("dialog", { name: "Do this step again?" });
    if (dialog) fireEvent.click(within(dialog).getByRole("button", { name: "Do it again" }));
    await waitFor(() => expect(begins()).toBe(1));
    now = card({ readerDone: true, marked: false });
    await act(async () => {
      for (const told of turnDone) told();
    });
    const resume = await within(stepItem("Invite the second reader")).findByRole("button", {
      name: "Continue",
    });
    await act(async () => {});
    expect(begins()).toBe(1);
    // ITS CONTINUE TELLS THE ENGINE, which may hold it still, before it starts.
    fireEvent.click(resume);
    await waitFor(() => expect(begins()).toBe(2));
    expect(call).toHaveBeenCalledWith(
      "POST /assistant/cards/{id}/plan/resume",
      expect.objectContaining({ step: "second" }),
      expect.anything(),
    );
  } finally {
    removeDesktop();
  }
});

// AN ANSWER TIED WITH A STOP NEVER UNDOES IT: a check sent before Stop plan
// that the engine answers at the Stop's own version is older than the Stop by
// when it was sent, and is not drawn. Mutation: order answers by version
// alone, and the stopped plan is drawn running again.
test("a check sent before Stop and answered at its version keeps the card stopped", async () => {
  vi.useFakeTimers();
  const running = { ...watchPlan("next"), version: 1 };
  const halted = { ...running, stopped: true, version: 2 };
  let stopped = false;
  let release: (() => void) | null = null;
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/stop") {
      stopped = true;
      return halted;
    }
    if (route === "POST /assistant/cards/{id}/plan/check") {
      return new Promise((resolve) => {
        release = () => resolve({ ...running, version: 2 });
      });
    }
    return stopped ? halted : running;
  });
  const wait = (ms: number) => act(async () => void (await vi.advanceTimersByTimeAsync(ms)));
  try {
    installDesktop(["browser.begin"]);
    drawOpen(running, true);
    await wait(0);
    expect(release).not.toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Stop plan" }));
    await wait(0);
    expect(screen.getByText("Plan stopped")).toBeTruthy();
    await act(async () => release!());
    await wait(0);
    expect(screen.queryByText("Plan stopped")).not.toBeNull();
  } finally {
    vi.useRealTimers();
    removeDesktop();
  }
});

// WALK ME THROUGH IT LETS THE KEY GO (ADR-0186): a switch made while the plan
// saves the key the app holds saves nothing, as Stop plan would. Mutation:
// keep the key on a switch, or save a key the plan let go of, and the
// identity is saved after the person took the plan into their own hands.
test("a switch to Walk me through it while the key is being saved saves nothing", async () => {
  let now = keyPlanOf(undefined);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = keyPlanOf(body.mode);
    return now;
  });
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  let answer: (() => void) | null = null;
  const saves: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "GET" && path === "/setup/integrations/app_store_connect/access") {
        // THE SHEET'S READ is under way when the person switches.
        await new Promise<void>((resolve) => {
          answer = resolve;
        });
        return new Response(JSON.stringify(appStoreConnectIdentityAnswer("none")), { status: 200 });
      }
      if (method === "POST" && path.endsWith("/identity")) saves.push(String(init?.body));
      return new Response(JSON.stringify({}), { status: 200 });
    }),
  );
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(answer).not.toBeNull());
    await switchTo(GUIDE_WAY);
    await waitFor(() =>
      expect(
        waitingFile(
          "app_store_connect",
          "identity:growth:app_store_connect",
          plan.plan_id,
          "hand-in",
        ),
      ).toBeNull(),
    );
    await act(async () => answer!());
    await act(async () => {});
    expect(saves).toHaveLength(0);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A HELD CHANGE IS PREPARED AT THE PERSON'S OWN PRESS: Prepare on a change step
// the engine holds tells the engine it was pressed, and claims the change for
// this tab, before asking, so the change may be prepared, here alone.
// Mutation: ask without lifting the hold, and the engine refuses the
// preparation.
test("Prepare on a change step the engine holds lifts the hold before asking", async () => {
  const held = {
    ...capNext(),
    mode: "auto" as const,
    steps: capNext().steps.map((s) => (s.id === "cap" ? { ...s, awaits_press: true } : s)),
  };
  const order: string[] = [];
  call.mockImplementation(async (route: string) => {
    order.push(route);
    return held;
  });
  const using = handlers();
  using.askForPlan.mockImplementation(async () => {
    order.push("ask");
    return null;
  });
  draw(held, { using });
  fireEvent.click(await screen.findByRole("button", { name: "Prepare" }));
  await waitFor(() => expect(using.askForPlan).toHaveBeenCalledOnce());
  expect(order.filter((r) => r !== "GET /assistant/cards/{id}/plan")).toEqual([
    "POST /assistant/cards/{id}/plan/resume",
    "POST /assistant/cards/{id}/plan/claim",
    "ask",
  ]);
});

/** A running plan whose second reader step is current, held as `held` says. */
function heldSecond(held: { marked: boolean; revised: boolean }): AssistantPlanCard {
  const reader = browserPlan.steps.find((s) => s.id === "reader")!;
  return {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    revision: held.revised ? 2 : 1,
    ...(held.revised ? { revised: { edited: ["second"], reason: "another site" } } : {}),
    steps: browserPlan.steps.flatMap((s) =>
      s.id === "reader"
        ? [
            {
              ...s,
              state: "done" as const,
              run: { turn_id: "t", outcome: "done" as const, said: "Invited.", at: "", attempt: 1 },
            },
            {
              ...reader,
              id: "second",
              title: "Invite the second reader",
              state: "next" as const,
              ...(held.marked ? { awaits_press: true } : {}),
            },
          ]
        : [s],
    ),
  };
}

// CONTINUE ON A HELD STEP STARTS IT ONLY ONCE THE ENGINE TOOK THE PRESS: the
// engine binds no held step, so the dashboard begins the browser step after
// the resume is answered, never beside it, and a held step the engine did not
// mark (a revision after the choice) is told the press too. Mutation: begin the
// step beside the resume, or tell the engine only of a step it marked, and
// this fails.
test("Continue on a held step begins the browser step only once the engine took the press", async () => {
  for (const held of [
    { marked: true, revised: false },
    { marked: false, revised: true },
  ]) {
    const now = heldSecond(held);
    let answer: (() => void) | null = null;
    call.mockImplementation(async (route: string) => {
      if (route === "POST /assistant/cards/{id}/plan/resume") {
        return new Promise((resolve) => {
          answer = () =>
            resolve({ ...now, steps: now.steps.map((s) => ({ ...s, awaits_press: undefined })) });
        });
      }
      return now;
    });
    const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
    try {
      draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
      fireEvent.click(
        await within(stepItem("Invite the second reader")).findByRole("button", {
          name: "Continue",
        }),
      );
      await waitFor(() => expect(answer).not.toBeNull());
      await act(async () => {});
      expect(begins()).toBe(0);
      await act(async () => answer!());
      await waitFor(() => expect(begins()).toBe(1));
    } finally {
      removeDesktop();
      cleanup();
      resetRunnerForTest();
      call.mockReset();
    }
  }
});

// THE CHECK BEFORE A RUN AND THE RUN IT LETS START ARE ONE PRESS'S ACTION on
// a held step too: Continue on a vendor step a revision changed after the
// choice checks it first, and the check leaving it to do starts its run with
// no second press. Mutation: let the check's claim spend the press, and the
// step offers Continue again, its run unstarted.
test("Continue on a held step checked before its run starts the run once the check leaves it to do", async () => {
  const held = heldSecond({ marked: false, revised: true });
  const second = (patch: Partial<AssistantPlanStep>): AssistantPlanCard => ({
    ...held,
    steps: held.steps.map((s) =>
      s.id === "second" ? { ...s, watch: "check" as const, ...patch } : s,
    ),
  });
  let now = second({});
  const order: string[] = [];
  call.mockImplementation(async (route: string) => {
    order.push(route);
    if (route === "POST /assistant/cards/{id}/plan/check") {
      const at = new Date().toISOString();
      now = second({ state: "failed", check: { outcome: "missing", said: "", at } });
    }
    return now;
  });
  const askInBrowser = vi.fn();
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser } as typeof on });
    fireEvent.click(
      await within(stepItem("Invite the second reader")).findByRole("button", {
        name: "Continue",
      }),
    );
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    const resumed = order.indexOf("POST /assistant/cards/{id}/plan/resume");
    expect(order.indexOf("POST /assistant/cards/{id}/plan/check")).toBeGreaterThan(resumed);
    expect(order.filter((r) => r === "POST /assistant/cards/{id}/plan/resume")).toHaveLength(1);
  } finally {
    removeDesktop();
  }
});

// PREPARE ON A CHANGE A REVISION ADDED AFTER THE CHOICE TELLS THE ENGINE FIRST:
// the step is held for the person's press though the answer carries no mark,
// so the press is told to the engine, and the change claimed for this tab,
// before the change is asked for. Mutation: tell the engine only of a step it
// marked, and the question goes first.
test("Prepare on a change a revision added after the choice lifts the hold before asking", async () => {
  const held = { ...capNext(), mode: "auto" as const, proceeded: 1 };
  const order: string[] = [];
  call.mockImplementation(async (route: string) => {
    order.push(route);
    return held;
  });
  const using = handlers();
  using.askForPlan.mockImplementation(async () => {
    order.push("ask");
    return null;
  });
  draw(held, { using });
  fireEvent.click(await screen.findByRole("button", { name: "Prepare" }));
  await waitFor(() => expect(using.askForPlan).toHaveBeenCalledOnce());
  expect(order.filter((r) => r !== "GET /assistant/cards/{id}/plan")).toEqual([
    "POST /assistant/cards/{id}/plan/resume",
    "POST /assistant/cards/{id}/plan/claim",
    "ask",
  ]);
});

/** A plan written after outside text: a browser step, then the step `next` names, current at `at`. */
function taintedAfterBrowser(
  next: "key" | "prepare" | "browser",
  at: 0 | 1,
  mode?: "auto" | "guide",
): AssistantPlanCard {
  const p = keyPlanOf(mode);
  const first = {
    ...p.steps[0]!,
    state: (at === 0 ? "next" : "done") as "next",
    ...(at === 1
      ? { run: { turn_id: "t", outcome: "done" as const, said: "Made.", at: "", attempt: 1 } }
      : {}),
  };
  const state = (at === 1 ? "next" : "waiting") as "next";
  const second =
    next === "key"
      ? { ...p.steps[1]!, state }
      : next === "prepare"
        ? {
            id: "cap",
            title: "Cap the release agent",
            where: "Crewlet",
            kind: "change" as const,
            state,
            reopenable: false,
            change: { tool: "set_token_budget", summary: "Cap release at 1M tokens a day" },
          }
        : {
            id: "invite",
            title: "Invite the company reader",
            where: "Play Console",
            kind: "outside" as const,
            state,
            reopenable: false,
            outside: plan.steps[2]!.outside!,
            browser: { sites: ["play.google.com"], url: users },
          };
  return { ...p, taint: "web_page", steps: [first, second] };
}

// THE STEP AFTER A BROWSER STEP STARTS BY ITSELF on a plan written after
// outside text, once the person chose Let Ask Crewlet do it on the revision
// they saw: a key the step downloaded is saved (the card naming no press, and
// the key reaching no request of the model's). Mutation: hold a step of a
// tainted plan the choice took unchanged, and the key case fails. The change
// and second vendor step cases are guards: no taint held them before, and
// none may now.
test.each([
  {
    next: "key",
    title: "after the choice, a tainted plan's key step after a browser step saves with no press",
  },
  {
    next: "prepare",
    title: "guard: a tainted plan's change after a browser step is still prepared by itself",
  },
  {
    next: "browser",
    title: "guard: a tainted plan's second browser step still starts by itself",
  },
] as const)("$title", async ({ next }) => {
  let now = taintedAfterBrowser(next, 0);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode")
      now = taintedAfterBrowser(next, 0, body.mode);
    return now;
  });
  // THE SECOND STEP'S QUESTION IN THE APP stays open, so its begin is seen
  // and no run of it is drawn as ended.
  let begun = 0;
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (m) =>
    m !== "browser.begin"
      ? { taken: true }
      : begun++ === 0
        ? { scopeId: SCOPE }
        : new Promise(() => {}),
  );
  const askInBrowser = vi.fn();
  const askForPlan = vi.fn();
  const engine = keyEngine(0);
  const using = { ...handlers(), askInBrowser, askForPlan };
  try {
    drawWithStepUp(now, using as typeof on);
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    if (next === "key") {
      routeFile(
        {
          kind: "app_store_connect",
          field: "identity:growth:app_store_connect",
          plan: plan.plan_id,
          step: "hand-in",
        },
        "-----BEGIN PRIVATE KEY-----",
      );
    }
    now = taintedAfterBrowser(next, 1, "auto");
    await act(async () => {
      for (const told of turnDone) told();
    });
    if (next === "key") {
      await waitFor(() => expect(app.invoke).toHaveBeenCalledWith("file.taken", { fileId: "f-1" }));
      expect(engine.saves()).toHaveLength(1);
      expect(screen.queryByText(/only when you press/)).toBeNull();
      expect(modelSide(using)).not.toContain("BEGIN PRIVATE KEY");
    } else if (next === "prepare") {
      await waitFor(() => expect(askForPlan).toHaveBeenCalledOnce());
    } else {
      await waitFor(() => expect(begun).toBe(2));
    }
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// WHAT THE CHOICE COVERS IS IN VIEW BEFORE IT (ADR-0186): a plan written
// after outside text says so above the two ways, and each key step's row
// names the agent and identity the plan saves its key as, from the engine's
// binding, while the step is still folded; once chosen, the record keeps
// where the key goes. Mutation: drop the plan's label, a key step's
// destination or the record's, and this fails.
test("before the choice a plan says whose words wrote it and where each key goes, and the record keeps it", async () => {
  const card = (mode?: "auto" | "guide"): AssistantPlanCard => {
    const p = keyPlanOf(mode);
    return {
      ...p,
      taint: "executor",
      steps: [
        { ...p.steps[0]!, state: "next" as const },
        { ...p.steps[1]!, state: "waiting" as const },
      ],
    };
  };
  let now = card();
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = card(body.mode);
    return now;
  });
  // THE APP'S QUESTION before the vendor step stays open.
  installDesktop(["browser.begin"], () => new Promise(() => {}));
  const where = "Saves the key to Growth as its App Store Connect identity";
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const choice = await screen.findByRole("group", { name: WAYS });
    const label = screen.getByText(
      "This plan was written after reading an agent's question, which may hold words written outside the company, so check each step before you allow it.",
    );
    expect(label.compareDocumentPosition(choice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const key = stepItem("Hand the key to Crewlet");
    expect(within(key).getByText(where)).toBeTruthy();
    expect(within(key).queryByRole("button")).toBeNull();
    await pressWay(AUTO_WAY);
    expect(await screen.findByText(`Recorded: Let Ask Crewlet do it. ${where}.`)).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

// A CHOICE BINDS TO THE PLAN DRAWN WHEN THE PRESS BEGAN: a revision drawn
// between the pointer or key going down and the press landing makes no
// choice, says so, and reads the plan again; a press begun on the plan now
// drawn is the choice, on its revision. Mutation: take the press on whatever
// revision is drawn when it lands, and the move is sent on revision 2.
test("a press begun before a new revision was drawn makes no choice", async () => {
  for (const begin of [
    (el: HTMLElement) => fireEvent.pointerDown(el),
    (el: HTMLElement) => fireEvent.keyDown(el, { key: "Enter" }),
  ]) {
    let now: AssistantPlanCard = unstarted();
    call.mockImplementation(async (route: string) =>
      route === "POST /assistant/cards/{id}/plan/mode" ? { ...now, mode: "auto" } : now,
    );
    installDesktop(["browser.begin"], () => new Promise(() => {}));
    const modes = () =>
      call.mock.calls
        .filter(([r]) => r === "POST /assistant/cards/{id}/plan/mode")
        .map(([, body]) => (body as { revision: number }).revision);
    const auto = () =>
      within(screen.getByRole("group", { name: WAYS })).getByRole("button", { name: AUTO_WAY });
    try {
      draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
      await screen.findByRole("group", { name: WAYS });
      begin(auto());
      now = {
        ...unstarted(),
        revision: 2,
        revised: { added: ["step-5"], reason: "one more agent" },
      };
      await act(async () => {
        window.dispatchEvent(new Event("focus"));
      });
      await screen.findByText("Updated after: one more agent");
      fireEvent.click(auto());
      expect(
        await screen.findByText("The plan changed as you chose, so choose again."),
      ).toBeTruthy();
      await act(async () => {});
      expect(modes()).toEqual([]);
      begin(auto());
      fireEvent.click(auto());
      await waitFor(() => expect(modes()).toEqual([2]));
    } finally {
      removeDesktop();
      cleanup();
      resetRunnerForTest();
      call.mockReset();
    }
  }
});

// A PRESS THE ENGINE REFUSED LEAVES NO FOCUS TO TAKE LATER: Continue on a held
// step whose resume is refused moves nothing, and focus that falls to the
// page afterwards stays there. Mutation: note where focus goes before the
// press lands, and a later redraw pulls focus onto the step.
test("a press the engine refused leaves no focus to take later", async () => {
  const { RestError } = await import("~/protocol/rest.ts");
  const now = heldSecond({ marked: true, revised: false });
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/resume") {
      throw new RestError(
        409,
        { error: "invalid_input", detail: "The plan changed; read it again." },
        null,
        true,
      );
    }
    // A FRESH COPY, so every read redraws the card.
    return { ...now };
  });
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(now, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const resume = await within(stepItem("Invite the second reader")).findByRole("button", {
      name: "Continue",
    });
    resume.focus();
    fireEvent.click(resume);
    expect(await screen.findByText("The plan changed; read it again.")).toBeTruthy();
    (document.activeElement as HTMLElement | null)?.blur();
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await act(async () => {});
    expect(document.activeElement).toBe(document.body);
  } finally {
    removeDesktop();
  }
});

// ONE CHOICE IS SENT AT A TIME by the plan itself, not only by the kit's
// buttons holding still: with the buttons left live, a second press while
// the first is sent sends nothing. Mutation: drop the plan's own guard, and
// the route sees both.
test("one choice is sent at a time, whatever presses the ways", async () => {
  const ui = await import("@crewlethq/ui");
  const kit = ui.ChoiceButtons;
  const live = vi
    .spyOn(ui, "ChoiceButtons")
    .mockImplementation((props) => kit({ ...props, pending: null }));
  call.mockImplementation(async (route: string) =>
    route === "POST /assistant/cards/{id}/plan/mode" ? new Promise(() => {}) : unstarted(),
  );
  installDesktop(["browser.begin"]);
  const modes = () =>
    call.mock.calls
      .filter(([r]) => r === "POST /assistant/cards/{id}/plan/mode")
      .map(([, body]) => (body as { mode: string }).mode);
  try {
    draw(unstarted(), { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    const choice = await screen.findByRole("group", { name: WAYS });
    fireEvent.click(within(choice).getByRole("button", { name: AUTO_WAY }));
    fireEvent.click(within(choice).getByRole("button", { name: GUIDE_WAY }));
    await act(async () => {});
    expect(live).toHaveBeenCalled();
    expect(modes()).toEqual(["auto"]);
  } finally {
    live.mockRestore();
    removeDesktop();
  }
});

const SRE_EMAIL = "sre@acme-id.iam.gserviceaccount.com";

/** The stages of an agent's goal on Google Play's setup, the company reader invited. */
const SEAT_STAGES = ["on", "proposed", "invite", "ran", "ready"] as const;

/** SRE's goal's steps, keyed as the engine keys them: by the agent, the lane and the level. */
const SEAT_ON = "seat-on:11950798a4";
const SEAT_INVITE = "seat-invite:11950798a4";
const SEAT_READY = "seat-ready:11950798a4";

/**
 * Google Play's setup carrying SRE's goal, Operate like its App Store Connect
 * access, at `stage`: SRE turned on, its change proposed, its own account to
 * invite, invited in the browser and not yet read, and its row working.
 */
function seatPlan(stage: (typeof SEAT_STAGES)[number], mode?: "auto" | "guide"): AssistantPlanCard {
  const at = SEAT_STAGES.indexOf(stage);
  const row = "#/company/integrations/google_play/agents/sre";
  return {
    ...plan,
    title: "Set up Google Play for SRE",
    from: "From Google Play's own setup and your goal",
    mode,
    seat: {
      handle: "sre",
      name: "SRE",
      lane: "google_play",
      lane_name: "Google Play",
      level: "operate",
      level_name: "Operate",
    },
    goal:
      at === 4
        ? { said: "SRE works on Google Play at Operate", met: true }
        : {
            said: "SRE works on Google Play at Operate",
            met: false,
            blocks:
              at < 2
                ? "SRE is not turned on at Google Play yet."
                : `SRE's Google Play row is still Refused: ${SRE_EMAIL} is not added to com.example.app in Google Play yet.`,
          },
    steps: [
      plan.steps[0]!,
      plan.steps[1]!,
      { ...plan.steps[2]!, state: "done" },
      {
        id: SEAT_ON,
        title: "Turn SRE on at Operate",
        where: "Crewlet",
        kind: "change",
        state: at >= 2 ? "done" : "next",
        reopenable: false,
        open: { label: "SRE", screen: "integration-agent", href: row },
        change: {
          tool: "set_seat_access",
          summary: "SRE gets Operate on Example (com.example.app).",
          ...(at === 1 ? { proposal_id: "prop-1", proposal_state: "proposed" as const } : {}),
        },
      },
      {
        id: SEAT_INVITE,
        title: "Invite SRE's own account",
        where: "Play Console",
        kind: "outside",
        state: at >= 4 ? "done" : at >= 2 ? "next" : "waiting",
        reopenable: false,
        watch: "read",
        text: "SRE's own account is not the company reader (Crewlet's read-only account): invite it too.",
        outside: plan.steps[2]!.outside!,
        browser: { sites: ["play.google.com"], url: users },
        copy: [
          { label: "Email to invite", value: SRE_EMAIL },
          { label: "Permissions to give", value: "View app information (read-only)" },
        ],
        ...(at === 3
          ? {
              run: {
                turn_id: "run-1",
                outcome: "done" as const,
                said: "Invited SRE's own account.",
                at: "2026-12-01T09:05:00Z",
                attempt: 1,
              },
            }
          : {}),
      },
      {
        id: SEAT_READY,
        title: "Check SRE's Google Play row is In sync",
        where: "Crewlet",
        kind: "check",
        state: at >= 4 ? "done" : "waiting",
        reopenable: false,
        watch: "read",
        open: { label: "SRE", screen: "integration-agent", href: row },
      },
    ],
  };
}

// LET ASK CREWLET DO IT REACHES THE PERSON'S GOAL (ADR-0186): with the company
// reader invited and the goal SRE at Operate, the plan prepares SRE's change
// and waits only for its approval, then invites SRE's own account in the
// browser, reads SRE's identity at Google Play again once the run did it,
// rather than taking anybody's word, says what still blocks the goal until
// the row works, and ends with the goal's own words. No step offers "I've
// done it". Mutation: hand the change step back with the person's buttons,
// confirm the invite on the run's word, or end the plan before the row
// works, and this fails.
test("an agent's goal goes on past the setup to its own row, every step worked by the plan", async () => {
  let now = seatPlan("on");
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...now, mode: body.mode };
    return now;
  });
  const reread: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      reread.push(`${(init?.method ?? "GET").toUpperCase()} ${path}`);
      return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
        status: 200,
      });
    }),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askForPlan = vi.fn();
  const askInBrowser = vi.fn();
  const turnEnds = () =>
    act(async () => {
      for (const told of turnDone) told();
    });
  const noWord = () => expect(screen.queryByRole("button", { name: /I've done it/ })).toBeNull();
  try {
    drawOpen(now, true, { ...handlers(), askForPlan, askInBrowser } as typeof on);
    expect(screen.getByText("SRE is not turned on at Google Play yet.")).toBeTruthy();
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askForPlan).toHaveBeenCalledWith(...asks(plan, SEAT_ON, "prepare")));
    noWord();

    now = seatPlan("proposed", "auto");
    await turnEnds();
    expect(
      await within(stepItem("Turn SRE on at Operate")).findByRole("button", { name: "Approve" }),
    ).toBeTruthy();
    noWord();

    now = seatPlan("invite", "auto");
    await turnEnds();
    await waitFor(() =>
      expect(askInBrowser).toHaveBeenCalledWith(
        { card_id: "plan-1", step: SEAT_INVITE, scope_id: SCOPE },
        { plan_id: plan.plan_id, step: SEAT_INVITE },
      ),
    );
    expect(screen.getByText(/row is still Refused/)).toBeTruthy();
    expect(screen.queryByText("Every step is done")).toBeNull();
    noWord();

    now = seatPlan("ran", "auto");
    await turnEnds();
    expect(
      await screen.findByText(
        "Done in your browser, not confirmed yet: Invited SRE's own account.",
      ),
    ).toBeTruthy();
    await waitFor(() =>
      expect(reread).toContain(
        "POST /setup/integrations/google_play/access/seats/sre/google_play/done",
      ),
    );
    noWord();

    now = seatPlan("ready", "auto");
    await turnEnds();
    expect(await screen.findByText("Every step is done")).toBeTruthy();
    expect(screen.getByText("SRE works on Google Play at Operate.")).toBeTruthy();
    expect(askForPlan).toHaveBeenCalledOnce();
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** SRE's goal with its invite's run `attempt` done, and Crewlet's read since finding no account. */
function refutedSeat(attempt: number, mode?: "auto"): AssistantPlanCard {
  const ran = seatPlan("ran", mode);
  return {
    ...ran,
    steps: ran.steps.map((s) =>
      s.id === SEAT_INVITE
        ? {
            ...s,
            state: "failed" as const,
            run: { ...s.run!, turn_id: `run-${attempt}`, attempt },
            check: {
              outcome: "missing" as const,
              said: "Crewlet read SRE's own account at Play Console after the browser run, and it is not added there yet.",
              at: "2026-12-01T09:06:00Z",
            },
          }
        : s,
    ),
  };
}

// A RUN CREWLET'S READ SINCE REFUTED RUNS ONCE MORE, THEN THE PERSON IS ASKED
// (ADR-0186): on a running plan, SRE's invite that a run ended done but a
// read since finds missing is run in the browser again by itself, once; the
// second run refuted too, Ask Crewlet is asked to ask the person how to go
// on, the card offers Try again, and only that press runs it again. Mutation:
// key the runner's one action a step by the step alone, which never runs it
// again, or run it again past the second run by itself, and this fails.
test("a refuted invite runs once more by itself, then the person is asked, and Try again runs it", async () => {
  let now = refutedSeat(1);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...now, mode: body.mode };
    return now;
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        }),
    ),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askForPlan = vi.fn();
  const askInBrowser = vi.fn();
  const turnEnds = () =>
    act(async () => {
      for (const told of turnDone) told();
    });
  try {
    drawOpen(now, true, { ...handlers(), askForPlan, askInBrowser } as typeof on);
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());

    now = refutedSeat(2, "auto");
    await turnEnds();
    await waitFor(() =>
      expect(askForPlan).toHaveBeenCalledWith(...asks(plan, SEAT_INVITE, "missing")),
    );
    await turnEnds();
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(askForPlan).toHaveBeenCalledOnce();
    fireEvent.click(
      await within(stepItem("Invite SRE's own account")).findByRole("button", {
        name: "Try again",
      }),
    );
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledTimes(2));
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// THE RUNNER'S OWN ANSWER WAITS FOR THE ONE UNDER WAY: while another answer
// runs (which the engine refuses a second beside), the runner starts neither
// the step's browser run nor its question, sends nothing, and starts each
// once that answer ends, with no press. Mutation: start the runner's answer
// whatever the conversation holds, and this fails.
test("the runner starts its browser run and its question only once the answer under way has ended", async () => {
  let now = refutedSeat(1);
  call.mockImplementation(async (route: string, body: { mode?: "auto" | "guide" }) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") now = { ...now, mode: body.mode };
    return now;
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        }),
    ),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askForPlan = vi.fn();
  const askInBrowser = vi.fn();
  const turnEnds = () =>
    act(async () => {
      for (const told of turnDone) told();
    });
  holdAnswer(true);
  try {
    drawOpen(now, true, { ...handlers(), askForPlan, askInBrowser } as typeof on);
    await pressWay(AUTO_WAY);
    await act(async () => {});
    expect(askInBrowser).not.toHaveBeenCalled();
    await act(async () => holdAnswer(false));
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());

    now = refutedSeat(2, "auto");
    holdAnswer(true);
    await turnEnds();
    await act(async () => {});
    expect(askForPlan).not.toHaveBeenCalled();
    await act(async () => holdAnswer(false));
    await waitFor(() => expect(askForPlan).toHaveBeenCalledOnce());
    expect(askInBrowser).toHaveBeenCalledOnce();
  } finally {
    holdAnswer(false);
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// AN AGENT'S IDENTITY IS READ AT THE VENDOR ONCE AFTER THE RUN THAT DID ITS
// STEP: the card drawn again, and the tab reloaded, read the plan again but
// never the vendor, which may ask the person to confirm who they are; only
// their Check now reads it there again. Mutation: keep the once-only guard
// per card, as it was, and this fails.
test("a card drawn again never reads the agent's identity at the vendor again by itself", async () => {
  const now = seatPlan("ran", "auto");
  call.mockImplementation(async () => now);
  const reread: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if ((init?.method ?? "GET").toUpperCase() === "POST") reread.push(path);
      return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
        status: 200,
      });
    }),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const running = { ...handlers(), askForPlan: vi.fn(), askInBrowser: vi.fn() } as typeof on;
  const done = "/setup/integrations/google_play/access/seats/sre/google_play/done";
  const reads = () => reread.filter((p) => p === done).length;
  try {
    drawOpen(now, true, running);
    await waitFor(() => expect(reads()).toBe(1));
    cleanup();
    drawOpen(now, true, running);
    await waitFor(() =>
      expect(call.mock.calls.some(([r]) => r === "GET /assistant/cards/{id}/plan")).toBe(true),
    );
    cleanup();
    reloadRunnerForTest();
    call.mockClear();
    drawOpen(now, true, running);
    await waitFor(() =>
      expect(call.mock.calls.some(([r]) => r === "GET /assistant/cards/{id}/plan")).toBe(true),
    );
    expect(reads()).toBe(1);
    fireEvent.click(
      await within(stepItem("Invite SRE's own account")).findByRole("button", {
        name: "Check now",
      }),
    );
    await waitFor(() => expect(reads()).toBe(2));
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A SYNC UNDER WAY ONLY WHERE THE ENGINE SAYS SO ([RestError.unanswered]):
// its 409 to the agent's identity read again at the vendor says nothing,
// and the step is still watched; a gateway's 409 is said on the step as who
// answered. Mutation: read any 409 as the engine's sync under way, and the
// gateway's goes unsaid.
test("a vendor re-read a gateway answers 409 says who answered, and the engine's sync under way says nothing", async () => {
  const now = seatPlan("ran", "auto");
  const order: string[] = [];
  call.mockImplementation(async (route: string) => {
    order.push(route);
    return now;
  });
  const done = "/setup/integrations/google_play/access/seats/sre/google_play/done";
  const busy = { error: "pass_in_flight", message: "A sync is running." };
  let gateway = false;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if ((init?.method ?? "GET").toUpperCase() === "POST" && path === done) {
        order.push(done);
        return gateway
          ? new Response(JSON.stringify(busy), {
              status: 409,
              headers: { "Content-Type": "application/json" },
            })
          : engineJson(busy, 409);
      }
      return new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
        status: 200,
      });
    }),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const running = { ...handlers(), askForPlan: vi.fn(), askInBrowser: vi.fn() } as typeof on;
  const step = () => stepItem("Invite SRE's own account");
  const readAfter = () =>
    order.lastIndexOf("GET /assistant/cards/{id}/plan") > order.lastIndexOf(done);
  try {
    drawOpen(now, true, running);
    // THE ENGINE'S SYNC UNDER WAY: the plan is read again, and nothing is said.
    await waitFor(() => expect(order).toContain(done));
    await waitFor(() => expect(readAfter()).toBe(true));
    expect(within(step()).queryByText(/Something in front of the engine/)).toBeNull();
    expect(within(step()).queryByText("Not done")).toBeNull();
    // A GATEWAY'S 409, on the person's Check now: said as who answered.
    gateway = true;
    fireEvent.click(within(step()).getByRole("button", { name: "Check now" }));
    expect(
      await within(step()).findByText("Something in front of the engine answered 409."),
    ).toBeTruthy();
    expect(
      within(step()).getByText("Crewlet checks again on its own until this is done."),
    ).toBeTruthy();
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A STEP ITS BROWSER RUN DID IS CONFIRMED BY ITS CHECK IN EITHER MODE: walked
// through, the company reader's step that a run ended done reads done in the
// browser, not confirmed yet, offers no "I've done it" and is checked on its
// own; a step at a vendor done by hand that nothing Crewlet runs can see
// keeps "I've done it". Mutation: draw the person's word on a checked step
// after its run, or leave it to their press, and this fails.
test("walked through, a step its run did is checked on its own, and only a step done by hand asks the person's word", async () => {
  const ranReader = (): AssistantPlanCard => ({
    ...plan,
    mode: "guide",
    steps: plan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            state: "checking",
            watch: "check",
            browser: { sites: ["play.google.com"], url: users },
            run: {
              turn_id: "run-1",
              outcome: "done",
              said: "Invited the reader.",
              at: "",
              attempt: 1,
            },
          }
        : s,
    ),
  });
  call.mockImplementation(async () => ranReader());
  try {
    installDesktop(["browser.begin"]);
    drawOpen(ranReader(), true);
    const reader = stepItem("Invite the company reader");
    expect(
      await within(reader).findByText(
        "Done in your browser, not confirmed yet: Invited the reader.",
      ),
    ).toBeTruthy();
    expect(within(reader).queryByRole("button", { name: /I've done it/ })).toBeNull();
    await waitFor(() =>
      expect(call.mock.calls.some(([r]) => r === "POST /assistant/cards/{id}/plan/check")).toBe(
        true,
      ),
    );
    cleanup();

    const byHand: AssistantPlanCard = {
      ...goal,
      mode: "guide",
      steps: goal.steps.map((s, i) => (i === 0 ? { ...s, state: "next" as const } : s)),
    };
    call.mockImplementation(async () => byHand);
    draw(byHand);
    const first = byHand.steps[0]!;
    expect(first.kind === "outside" && first.check_spec === undefined && !first.watch).toBe(true);
    expect(
      await within(stepItem(first.title)).findByRole("button", { name: "I've done it" }),
    ).toBeTruthy();
  } finally {
    removeDesktop();
  }
});

/** A claim or release move's body, as the runner sends it. */
interface ClaimBody {
  step: string;
  act: string;
  round?: string;
  tab: string;
}

/** The acts the engine takes a claim on (`wire.PlanActs`); it refuses any other. */
const ENGINE_ACTS: ReadonlySet<string> = new Set([
  "browser",
  "save_key",
  "prepare",
  "fill",
  "ask",
  "missing",
  "unconfirmed",
]);

/**
 * The engine's plan, arbitrating each step's claim as the engine does: an act
 * it does not know is refused, and one claim of an act in its round stands
 * until the person's press clears it, which the plan counts (`plan.Press`).
 * Its refusals carry the engine's mark, as a stub playing the engine must
 * (`test/engineAnswer.ts`).
 */
function leaseEngine(
  start: AssistantPlanCard,
  moved: (route: string, body: ClaimBody) => AssistantPlanCard | void = () => {},
) {
  let now = start;
  const moves: { route: string; body: ClaimBody }[] = [];
  const setClaim = (step: string, claim: AssistantPlanStep["claim"]) => {
    now = {
      ...now,
      steps: now.steps.map((s) => {
        if (s.id !== step) return s;
        const { claim: _, ...rest } = s;
        return claim ? { ...rest, claim } : rest;
      }),
    };
  };
  call.mockImplementation(async (route: string, body: ClaimBody) => {
    if (route === "POST /assistant/cards/{id}/plan/claim") {
      moves.push({ route, body });
      if (!ENGINE_ACTS.has(body.act)) {
        throw new LeaseError(
          409,
          { error: "invalid_input", message: `no act ${body.act}` },
          null,
          true,
        );
      }
      // ONE ROUND, ONE ACT ACROSS VIEWS, as the engine's claimRefusal decides.
      const held = now.steps.find((s) => s.id === body.step)?.claim;
      if (
        held &&
        (held.round ?? "") === (body.round ?? "") &&
        (held.act === body.act || held.tab !== body.tab)
      ) {
        throw new LeaseError(
          409,
          { error: "invalid_input", message: "already started" },
          null,
          true,
        );
      }
      setClaim(body.step, {
        act: body.act as AssistantPlanAct,
        ...(body.round ? { round: body.round } : {}),
        tab: body.tab,
      });
    } else if (route === "POST /assistant/cards/{id}/plan/release") {
      moves.push({ route, body });
      setClaim(body.step, undefined);
    } else if (route === "POST /assistant/cards/{id}/plan/resume") {
      setClaim(body.step, undefined);
      now = {
        ...now,
        steps: now.steps.map((s) =>
          s.id === body.step ? { ...s, awaits_press: undefined, presses: (s.presses ?? 0) + 1 } : s,
        ),
      };
    }
    now = moved(route, body) ?? now;
    return now;
  });
  return {
    now: () => now,
    set: (next: AssistantPlanCard) => {
      now = next;
    },
    claims: () => moves.filter((m) => m.route.endsWith("/claim")).map((m) => m.body),
    releases: () => moves.filter((m) => m.route.endsWith("/release")).map((m) => m.body),
  };
}

/** A reload of the tab: the runner and the lease keep only what the tab stored. */
function reloadTab() {
  cleanup();
  reloadRunnerForTest();
  reloadLeaseForTest();
}

// A RELOAD GOES ON WITH THE PLAN, AND NEVER STARTS A STEP TWICE (ADR-0186): a
// view no press was made in starts the step under way on the choice the
// engine recorded, claiming it first; reloaded before the run is drawn, it
// reads the step's claim and starts nothing, offering Continue. Mutation:
// arm only on a press in this view, or skip the claim, and this fails.
test("a reload goes on with the plan the person let Ask Crewlet do, and never starts a step twice", async () => {
  const engine = leaseEngine({ ...browserPlan, mode: "auto", proceeded: 1 });
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  const askInBrowser = vi.fn(async () => null);
  try {
    draw(engine.now(), { using: { ...handlers(), askInBrowser } as typeof on });
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    expect(begins()).toBe(1);
    expect(engine.claims()).toMatchObject([{ step: "reader", act: "browser" }]);

    reloadTab();
    draw(engine.now(), { using: { ...handlers(), askInBrowser } as typeof on });
    expect(
      await within(stepItem("Invite the company reader")).findByRole("button", {
        name: "Continue",
      }),
    ).toBeTruthy();
    await act(async () => {});
    expect(begins()).toBe(1);
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(engine.claims()).toHaveLength(1);
  } finally {
    removeDesktop();
  }
});

// TWO TABS NEVER BOTH START A STEP (ADR-0186): a second tab drawn on the plan
// before the first tab's claim reached it claims too, is refused, starts
// nothing, and says the step was started in another tab, with Continue.
// Mutation: start the act without its claim, or on a refused one, and the
// app is asked twice.
test("two tabs never both start a step: the second is refused its claim and starts nothing", async () => {
  const before = { ...browserPlan, mode: "auto" as const, proceeded: 1 };
  const engine = leaseEngine(before);
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  const askInBrowser = vi.fn(async () => null);
  try {
    draw(before, { using: { ...handlers(), askInBrowser } as typeof on });
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());

    // ANOTHER TAB, with its own id, drawn on the plan as it was before.
    cleanup();
    resetRunnerForTest();
    resetLeaseForTest();
    draw(before, { using: { ...handlers(), askInBrowser } as typeof on });
    const step = stepItem("Invite the company reader");
    expect(
      await within(step).findByText(/Ask Crewlet started this step in another tab or window/),
    ).toBeTruthy();
    expect(within(step).getByRole("button", { name: "Continue" })).toBeTruthy();
    expect(engine.claims()).toHaveLength(2);
    expect(begins()).toBe(1);
    expect(askInBrowser).toHaveBeenCalledOnce();
  } finally {
    removeDesktop();
  }
});

/**
 * `card` with step `id` pressed `presses` times in all, its run answering
 * `answered` of them, and the claim a press clears gone where it pressed since.
 */
function pressedOn(
  card: AssistantPlanCard,
  id: string,
  presses: number,
  answered: number,
): AssistantPlanCard {
  return {
    ...card,
    steps: card.steps.map((s) => {
      if (s.id !== id) return s;
      const { claim, ...rest } = s;
      return {
        ...rest,
        ...(presses > answered || !claim ? {} : { claim }),
        presses,
        run: { ...s.run!, presses: answered },
      };
    }),
  };
}

// A PRESS ASKED IN THE CHAT RUNS THE REFUTED STEP ONCE, IN ONE VIEW (ADR-0186):
// the plan's own runs of SRE's invite were refuted and the plan asked about
// it; the person then asks Ask Crewlet to try again, which the engine counts
// as their press. The view runs the step again in the round of the run it
// follows, claimed first, once; another view drawn on the plan then reads
// that claim and starts nothing. Mutation: run a refuted step again only by
// itself, or start the run without its claim, and this fails.
test("a press asked in the chat runs the refuted step once, in one view", async () => {
  const engine = leaseEngine({
    ...pressedOn(refutedSeat(2, "auto"), SEAT_INVITE, 1, 1),
    proceeded: 1,
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
          status: 200,
        }),
    ),
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askForPlan = vi.fn(async () => null);
  const askInBrowser = vi.fn(async () => null);
  const using = { ...handlers(), askForPlan, askInBrowser } as typeof on;
  const turnEnds = () =>
    act(async () => {
      for (const told of turnDone) told();
    });
  try {
    drawOpen(engine.now(), true, using);
    await waitFor(() =>
      expect(askForPlan).toHaveBeenCalledWith(...asks(plan, SEAT_INVITE, "missing")),
    );
    expect(askInBrowser).not.toHaveBeenCalled();

    // THE PERSON'S PRESS, ASKED IN THE CHAT, as the engine records it.
    engine.set(pressedOn(engine.now(), SEAT_INVITE, 2, 1));
    await turnEnds();
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    const runs = () => engine.claims().filter((c) => c.act === "browser");
    expect(runs()).toMatchObject([{ step: SEAT_INVITE, act: "browser", round: "run-2" }]);

    // ANOTHER VIEW, drawn on the plan with that claim.
    cleanup();
    resetRunnerForTest();
    resetLeaseForTest();
    drawOpen(engine.now(), true, using);
    await act(async () => {});
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(runs()).toHaveLength(1);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

// A VIEW FOLLOWS A PRESS IT DID NOT MAKE (ADR-0186): the reader step's run
// ended not done and waits for a press, its act claimed; the person asks Ask
// Crewlet to try again, the engine counts the press and clears the claim, and
// the view, reading the count risen, starts the step again with no press of
// its own. Mutation: follow only this view's own presses, and the step waits.
test("a press asked in the chat starts again a step whose run ended not done", async () => {
  const notDone: AssistantPlanCard = {
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: browserPlan.steps.map((s) =>
      s.id === "reader"
        ? {
            ...s,
            presses: 1,
            claim: { act: "browser" as const, tab: "an-earlier-tab" },
            run: {
              turn_id: "run-1",
              outcome: "not_done" as const,
              said: "The invite form did not load.",
              at: "2026-12-01T09:01:00Z",
              attempt: 1,
              presses: 1,
            },
          }
        : s,
    ),
  };
  const engine = leaseEngine(notDone);
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askInBrowser = vi.fn(async () => null);
  try {
    draw(engine.now(), { using: { ...handlers(), askInBrowser } as typeof on });
    await act(async () => {});
    expect(askInBrowser).not.toHaveBeenCalled();

    engine.set(pressedOn(engine.now(), "reader", 2, 1));
    await act(async () => {
      for (const told of turnDone) told();
    });
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    expect(engine.claims()).toMatchObject([{ step: "reader", act: "browser" }]);
  } finally {
    removeDesktop();
  }
});

// THE CHECK BEFORE A RUN TAKES NO CLAIM (ADR-0186): it reads the step as the
// person and starts nothing, so a vendor step with a check is checked, and
// the browser run the check lets start is the act claimed. Mutation: claim
// the check too, which the engine refuses as an act it does not know, and
// the step never starts.
test("a vendor step with a check is checked, then its browser run is claimed and starts", async () => {
  const withCheck = (read?: "missing"): AssistantPlanCard => ({
    ...browserPlan,
    mode: "auto",
    proceeded: 1,
    steps: browserPlan.steps.map((s) =>
      s.id !== "reader"
        ? s
        : {
            ...s,
            watch: "check",
            ...(read && {
              state: "failed" as const,
              check: { outcome: read, said: "", at: new Date().toISOString() },
            }),
          },
    ),
  });
  const engine = leaseEngine(withCheck(), (route) =>
    route === "POST /assistant/cards/{id}/plan/check" ? withCheck("missing") : undefined,
  );
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => null);
  try {
    draw(engine.now(), { using: { ...handlers(), askInBrowser } as typeof on });
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    expect(call).toHaveBeenCalledWith(
      "POST /assistant/cards/{id}/plan/check",
      expect.objectContaining({ step: "reader" }),
      expect.anything(),
    );
    expect(engine.claims().map((c) => c.act)).toEqual(["browser"]);
  } finally {
    removeDesktop();
  }
});

// A QUESTION TURNED AWAY FOR AN ANSWER STILL RUNNING IS ASKED AGAIN ONCE IT
// ENDS (ADR-0186): it never started, so its claim goes back, the runner waits
// while the answer is open, and asks again once it ends; turned away twice
// with no answer in view, the step waits for Try again. Mutation: treat the
// refusal as final, or retry with no bound, and this fails.
/** A running goal plan whose browser step is done and whose change step is next. */
const prepareNext = (): AssistantPlanCard => ({
  ...plan,
  source: "goal",
  kind: undefined,
  mode: "auto",
  proceeded: 1,
  steps: [
    {
      id: "make",
      title: "Add the reader",
      where: "Google Play",
      kind: "outside",
      state: "done",
      reopenable: false,
      outside: plan.steps[2]!.outside!,
      browser: { sites: ["play.google.com"], url: users },
      run: {
        turn_id: "t",
        outcome: "done",
        said: "Added.",
        at: "2026-12-01T09:00:00Z",
        attempt: 1,
      },
    },
    {
      id: "cap",
      title: "Cap the release agent",
      where: "Crewlet",
      kind: "change",
      state: "next",
      reopenable: false,
      change: { tool: "set_token_budget", summary: "Cap release at 1M tokens a day" },
    },
  ],
});

test("a plan's question turned away for an answer still running is asked again once the answer ends", async () => {
  installDesktop(["browser.begin"]);
  const engine = leaseEngine(prepareNext());
  let refusals = 1;
  const askForPlan = vi.fn(async (): Promise<SendRefusal | null> => {
    if (refusals === 0) return null;
    refusals--;
    holdAnswer(true);
    return refusal("An answer is still running.", "assistant_turn_running");
  });
  draw(engine.now(), { using: { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on });
  await waitFor(() => expect(engine.releases()).toHaveLength(1));
  await act(async () => {});
  expect(askForPlan).toHaveBeenCalledOnce();
  holdAnswer(false);
  await waitFor(() => expect(askForPlan).toHaveBeenCalledTimes(2));
  expect(askForPlan).toHaveBeenLastCalledWith(...asks(plan, "cap", "prepare"));
  expect(engine.claims()).toHaveLength(2);
  expect(engine.releases()).toHaveLength(1);
});

// A QUESTION HANDED BACK IS OUT UNTIL ITS CLAIM IS: the plan's own question
// on a change, turned away for an answer still running, hands its claim
// back, and the step's own Prepare is drawn waiting until the release is
// answered, so no press asks Ask Crewlet while the act is neither under way
// nor handed back. Mutation: hold the act back only until its question is
// answered.
test("a plan's question turned away for an answer still running is out until its claim is handed back", async () => {
  installDesktop(["browser.begin"]);
  const engine = leaseEngine(prepareNext());
  const engineCall = call.getMockImplementation()!;
  const released = gateOpen();
  const release = "POST /assistant/cards/{id}/plan/release";
  call.mockImplementation(async (route: string, ...rest: unknown[]) => {
    if (route === release) await released.wait;
    return engineCall(route, ...rest);
  });
  const askForPlan = vi.fn(async (): Promise<SendRefusal | null> => {
    holdAnswer(true);
    return refusal("An answer is still running.", "assistant_turn_running");
  });
  const prepare = () =>
    within(stepItem("Cap the release agent")).getByRole("button", { name: "Prepare" });
  try {
    draw(engine.now(), {
      using: { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on,
    });
    await waitFor(() => expect(call.mock.calls.some(([r]) => r === release)).toBe(true));
    await act(async () => {});
    expect(askForPlan).toHaveBeenCalledOnce();
    expect(prepare().getAttribute("aria-busy")).toBe("true");
    await act(async () => released.open());
    await waitFor(() => expect(prepare().getAttribute("aria-busy")).toBeNull());
    expect(engine.releases()).toHaveLength(1);
  } finally {
    removeDesktop();
  }
});

// A BROWSER STEP TURNED AWAY FOR AN ANSWER STILL RUNNING STARTS AGAIN ONCE IT
// ENDS (ADR-0186): its run never started, so its claim goes back and the app
// is asked again for a fresh scope once the answer ends. Mutation: treat the
// browser act's refusal as final, and the app is asked once.
test("a browser step turned away for an answer still running starts again once the answer ends", async () => {
  const before = { ...browserPlan, mode: "auto" as const, proceeded: 1 };
  const engine = leaseEngine(before);
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  let refusals = 1;
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => {
    if (refusals === 0) return null;
    refusals--;
    holdAnswer(true);
    return refusal("An answer is still running.", "assistant_turn_running");
  });
  try {
    draw(before, { using: { ...handlers(), askInBrowser } as typeof on });
    await waitFor(() => expect(engine.releases()).toHaveLength(1));
    await act(async () => {});
    expect(askInBrowser).toHaveBeenCalledOnce();
    holdAnswer(false);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledTimes(2));
    expect(begins()).toBe(2);
    expect(engine.claims().map((c) => c.act)).toEqual(["browser", "browser"]);
  } finally {
    removeDesktop();
  }
});

// A PRESS'S ACT TURNED AWAY IS TAKEN AGAIN FOR THAT PRESS (ADR-0186): Continue
// on a browser step a revision changed after the choice, whose question Ask
// Crewlet turns away for an answer still running, hands its claim back, and
// the plan takes the step again for that press once the answer ends, asking
// the app once more, with no second Continue. Mutation: hand back only the
// act, and the step waits for Continue again.
test("Continue on a step a revision changed, its question turned away, asks again once the answer ends", async () => {
  const engine = leaseEngine(heldSecond({ marked: true, revised: true }));
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  let refusals = 1;
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => {
    if (refusals === 0) return null;
    refusals--;
    holdAnswer(true);
    return refusal("An answer is still running.", "assistant_turn_running");
  });
  const second = () => stepItem("Invite the second reader");
  try {
    draw(engine.now(), { using: { ...handlers(), askInBrowser } as typeof on });
    fireEvent.click(await within(second()).findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(engine.releases()).toHaveLength(1));
    await act(async () => {});
    expect(askInBrowser).toHaveBeenCalledOnce();
    holdAnswer(false);
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledTimes(2));
    expect(begins()).toBe(2);
    expect(engine.claims().map((c) => c.act)).toEqual(["browser", "browser"]);
  } finally {
    removeDesktop();
  }
});

// A CLAIM DRAWN BEFORE ITS HAND-BACK DOES NOT HOLD THE RETRY BACK (ADR-0186):
// the plan read again while the app asks draws this view's own claim, which
// the hand-back then releases; the release's answer is drawn with the new
// try, so the step starts again once the answer ends. Mutation: leave the
// release's answer undrawn, and the step stops at Continue with no caption.
test("a claim drawn before its hand-back does not hold the retry back", async () => {
  const before = { ...browserPlan, mode: "auto" as const, proceeded: 1 };
  const engine = leaseEngine(before);
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const begins = () => app.invoke.mock.calls.filter(([m]) => m === "browser.begin").length;
  let refusals = 1;
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => {
    if (refusals === 0) return null;
    refusals--;
    // THE WINDOW TAKES FOCUS BACK after the app's question: the plan is read again.
    window.dispatchEvent(new Event("focus"));
    await waitFor(() => expect(stepItem("Invite the company reader")).toBeTruthy());
    await act(async () => {});
    holdAnswer(true);
    return refusal("An answer is still running.", "assistant_turn_running");
  });
  try {
    draw(before, { using: { ...handlers(), askInBrowser } as typeof on });
    await waitFor(() => expect(engine.releases()).toHaveLength(1));
    await act(async () => {});
    expect(askInBrowser).toHaveBeenCalledOnce();
    holdAnswer(false);
    // THE ANSWER'S END reads the plan again, as onTurnDone does.
    window.dispatchEvent(new Event("focus"));
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledTimes(2));
    expect(begins()).toBe(2);
  } finally {
    removeDesktop();
  }
});

test("a plan's question turned away twice with no answer in view waits for Try again", async () => {
  installDesktop(["browser.begin"]);
  const engine = leaseEngine(prepareNext());
  const askForPlan = vi.fn(async (): Promise<SendRefusal | null> =>
    refusal("An answer is still running.", "assistant_turn_running"),
  );
  draw(engine.now(), { using: { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on });
  expect(
    await screen.findByText(
      "An answer was still running in this conversation, so this step did not start. Press Prepare once it ends.",
    ),
  ).toBeTruthy();
  await act(async () => {});
  expect(askForPlan).toHaveBeenCalledTimes(2);
  expect(engine.releases()).toHaveLength(1);
  askForPlan.mockImplementation(async () => null);
  fireEvent.click(
    within(stepItem("Cap the release agent")).getByRole("button", { name: "Prepare" }),
  );
  await waitFor(() => expect(askForPlan).toHaveBeenCalledTimes(3));
});

// A CLAIM THE ENGINE REFUSED IS ANOTHER VIEW'S, OR A PLAN THAT MOVED, AND THE
// READ SAYS WHICH; ONE IT DID NOT ANSWER IS SAID BY WHO ANSWERED
// (`refusalText`), as a refused move is, and starts nothing. Mutation: read
// any 409 as the engine's, and a gateway's goes unsaid; say the refusal's
// `message`, and the gateway's code and detail are drawn.
test("a refused claim says who answered where the engine did not, and starts nothing", async () => {
  const before = { ...browserPlan, mode: "auto" as const, proceeded: 1 };
  let answer = new LeaseError(409, { error: "invalid_input", message: "already started" });
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/claim") throw answer;
    return before;
  });
  installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => null);
  try {
    draw(before, { using: { ...handlers(), askInBrowser } as typeof on });
    const step = () => stepItem("Invite the company reader");
    expect(
      await within(step()).findByText("Something in front of the engine answered 409."),
    ).toBeTruthy();
    answer = new LeaseError(502, { error: "bad_gateway", detail: "Upstream timed out" });
    fireEvent.click(within(step()).getByRole("button", { name: "Try again" }));
    expect(
      await within(step()).findByText("Something in front of the engine answered 502."),
    ).toBeTruthy();
    expect(screen.queryByText(/Upstream timed out|invalid_input/)).toBeNull();
    expect(askInBrowser).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

// A CHANGE KEEPS ITS OWN BUTTONS, and its step draws no runner, so a claim of
// its Prepare that the engine did not answer is said on the card, and nothing
// is asked. Mutation: note it on the step's runner alone, and it is said
// nowhere.
test("a change step's claim the engine did not answer is said on its card", async () => {
  call.mockImplementation(async (route: string) => {
    if (route === "POST /assistant/cards/{id}/plan/claim") {
      throw new LeaseError(502, { error: "bad_gateway", detail: "Upstream timed out" });
    }
    return prepareNext();
  });
  installDesktop(["browser.begin"]);
  const askForPlan = vi.fn(async (): Promise<SendRefusal | null> => null);
  try {
    draw(prepareNext(), {
      using: { ...handlers(), askForPlan, askInBrowser: vi.fn() } as typeof on,
    });
    expect(await screen.findByText("Something in front of the engine answered 502.")).toBeTruthy();
    expect(screen.queryByText(/Upstream timed out/)).toBeNull();
    expect(askForPlan).not.toHaveBeenCalled();
  } finally {
    removeDesktop();
  }
});

/** A running setup plan whose form's own change step is next, which the runner fills. */
const fillNext = (): AssistantPlanCard => ({
  ...browserPlan,
  mode: "auto",
  proceeded: 1,
  steps: browserPlan.steps.map((s) => (s.id === "enabled" ? { ...s, state: "next" as const } : s)),
});

/** SRE's goal running, its invite's second run refuted by a read since: the runner asks about it. */
const askNext = (): AssistantPlanCard => ({ ...refutedSeat(2, "auto"), proceeded: 1 });

/** The steps another tab takes: a goal's Prepare, a setup form's Do it, and a runner's question. */
const takenSteps = [
  {
    act: "prepare",
    card: prepareNext,
    step: "cap",
    title: "Cap the release agent",
    own: "Prepare",
    press: "Continue",
    takes: "prepare",
    starts: "askForPlan",
    asked: { act: "prepare" },
  },
  {
    act: "fill",
    card: fillNext,
    step: "enabled",
    title: "Turn Google Play on",
    own: "Do it",
    press: "Continue",
    takes: "fill",
    starts: "askForPlan",
    asked: { act: "fill" },
  },
  {
    act: "missing",
    card: askNext,
    step: SEAT_INVITE,
    title: "Invite SRE's own account",
    own: undefined,
    press: "Try again",
    takes: "browser",
    starts: "askInBrowser",
    asked: { scope_id: SCOPE },
  },
] as const;

// ANOTHER TAB'S CLAIM ON A STEP IS SAID ON IT, HOWEVER IT ARRIVES (ADR-0186):
// a second tab says on the step that it was started in another tab, with
// the press that takes it here (on a change, in place of its own Prepare or
// Do it), whether it was refused the claim itself or read it while the first
// tab's answer runs, when its own runner waits its turn and records nothing.
// Mutation: say it only once this view's runner recorded the claim, or on a
// runner's step alone, and the step offers its own press, or none.
test.each(
  takenSteps.flatMap((row) => [
    { ...row, order: "was refused its own claim", answerRuns: false },
    { ...row, order: "read the claim while that tab's answer runs", answerRuns: true },
  ]),
)(
  "another tab's claim on a step's $act is said on it, with $press, where this tab $order",
  async ({ card, step, title, own, press, takes, starts, asked, answerRuns }) => {
    const engine = leaseEngine(card());
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
            status: 200,
          }),
      ),
    );
    installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
    const browse = () =>
      vi.fn(
        async (_: AssistantBrowserRequest, __: AssistantTurnBrowser): Promise<SendRefusal | null> =>
          null,
      );
    const first = { ...handlers(), askInBrowser: browse() };
    const here = { ...handlers(), askInBrowser: browse() };
    try {
      draw(card(), { using: first as typeof on });
      await waitFor(() => expect(first.askForPlan).toHaveBeenCalledOnce());

      // ANOTHER TAB, with its own id: drawn on the plan as it was before the
      // first tab's claim, or on that claim once the first tab's question is
      // under way, which the session says as an answer the conversation holds.
      if (answerRuns) holdAnswer(true);
      cleanup();
      resetRunnerForTest();
      resetLeaseForTest();
      draw(answerRuns ? engine.now() : card(), { using: here as typeof on });
      const item = () => stepItem(title);
      expect(
        await within(item()).findByText(/Ask Crewlet started this step in another tab or window/),
      ).toBeTruthy();
      expect(within(item()).getByRole("button", { name: press })).toBeTruthy();
      if (own) expect(within(item()).queryByRole("button", { name: own })).toBeNull();
      expect(engine.claims()).toHaveLength(answerRuns ? 1 : 2);
      expect(here.askForPlan).not.toHaveBeenCalled();
      expect(here.askInBrowser).not.toHaveBeenCalled();

      // THE FIRST TAB'S ANSWER ENDS, and the press takes the act here.
      await act(async () => holdAnswer(false));
      fireEvent.click(within(item()).getByRole("button", { name: press }));
      await waitFor(() => expect(here[starts]).toHaveBeenCalledOnce());
      expect(here[starts].mock.calls[0]![0]).toMatchObject({ card_id: "plan-1", step, ...asked });
      const claims = engine.claims();
      expect(claims.at(-1)).toMatchObject({ step, act: takes });
      expect(claims.at(-1)!.tab).not.toBe(claims[0]!.tab);
    } finally {
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

/** `card` with step `step` claimed for `act` in `round` by another tab of the person's. */
const claimedInOtherTab = (
  card: AssistantPlanCard,
  step: string,
  act: AssistantPlanAct,
  round?: string,
): AssistantPlanCard => ({
  ...card,
  steps: card.steps.map((s) =>
    s.id === step ? { ...s, claim: { act, ...(round ? { round } : {}), tab: OTHER_TAB } } : s,
  ),
});

/** The setup plan running, its reader's browser step under way: unstarted, or its run ended `not_done`. */
const readerNext = (ended?: "not_done"): AssistantPlanCard => ({
  ...browserPlan,
  mode: "auto",
  proceeded: 1,
  steps: browserPlan.steps.map((s) =>
    s.id === "reader" && ended
      ? {
          ...s,
          run: {
            turn_id: "run-1",
            outcome: ended,
            said: "A key already exists.",
            at: "2026-12-01T09:01:00Z",
            attempt: 1,
          },
        }
      : s,
  ),
});

// A STEP ANOTHER TAB TOOK NAMES THE PRESS IT OFFERS (ADR-0186): Continue
// where nothing stopped the step, and on a change in place of its Prepare or
// Do it; Try again where its last run ended not done or a read since refuted
// it, the press every tab offers there. Mutation: name Continue whatever the
// step offers, and a step that offers Try again says to press Continue.
test.each([
  {
    state: "nothing ran",
    card: () => claimedInOtherTab(readerNext(), "reader", "browser"),
    title: "Invite the company reader",
    press: "Continue",
    other: "Try again",
  },
  {
    state: "its run ended not done",
    card: () => claimedInOtherTab(readerNext("not_done"), "reader", "browser"),
    title: "Invite the company reader",
    press: "Try again",
    other: "Continue",
  },
  {
    state: "a read since refuted its run",
    card: () => claimedInOtherTab(askNext(), SEAT_INVITE, "missing", "run-2"),
    title: "Invite SRE's own account",
    press: "Try again",
    other: "Continue",
  },
  {
    state: "it is a goal's change",
    card: () => claimedInOtherTab(prepareNext(), "cap", "prepare"),
    title: "Cap the release agent",
    press: "Continue",
    other: "Try again",
  },
  {
    state: "it is a setup form's change",
    card: () => claimedInOtherTab(fillNext(), "enabled", "fill"),
    title: "Turn Google Play on",
    press: "Continue",
    other: "Try again",
  },
])(
  "a step another tab took names the press it offers: $press, where $state",
  async ({ card, title, press, other }) => {
    call.mockResolvedValue(card());
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ kind: "google_play", options: [], seats: [] }), {
            status: 200,
          }),
      ),
    );
    installDesktop(["browser.begin"]);
    try {
      draw(card(), { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
      const item = () => stepItem(title);
      expect(
        await within(item()).findByText(
          `Ask Crewlet started this step in another tab or window. Press ${press} to start it here instead.`,
        ),
      ).toBeTruthy();
      expect(within(item()).getByRole("button", { name: press })).toBeTruthy();
      expect(within(item()).queryByRole("button", { name: other })).toBeNull();
    } finally {
      removeDesktop();
      vi.unstubAllGlobals();
    }
  },
);

// A HELD STEP, AND A KEY'S SAVE, STILL WAIT FOR A PRESS AFTER A RELOAD
// (ADR-0186): the recorded choice arms a new view, but a step the engine
// holds for the person's press starts only at Continue, and a key the app
// holds is saved only after a press made in that view. Mutation: let the
// recorded choice lift a hold, or save the key on it, and this fails.
test("a held step and a key's save still wait for a press after a reload", async () => {
  const held = heldSecond({ marked: true, revised: false });
  leaseEngine(held);
  const app = installDesktop(["browser.begin"], () => ({ scopeId: SCOPE }));
  try {
    draw(held, { using: { ...handlers(), askInBrowser: vi.fn() } as typeof on });
    expect(
      await within(stepItem("Invite the second reader")).findByRole("button", {
        name: "Continue",
      }),
    ).toBeTruthy();
    await act(async () => {});
    expect(app.invoke.mock.calls.filter(([m]) => m === "browser.begin")).toHaveLength(0);
  } finally {
    removeDesktop();
    cleanup();
  }

  const keyed = { ...keyPlanOf("auto"), proceeded: 1 };
  leaseEngine(keyed);
  installDesktop(["browser.begin", "file.taken", "file.get"]);
  routeFile(
    {
      kind: "app_store_connect",
      field: "identity:growth:app_store_connect",
      plan: plan.plan_id,
      step: "hand-in",
    },
    "-----BEGIN PRIVATE KEY-----",
  );
  const engine = keyEngine(0);
  try {
    drawWithStepUp(keyed, { ...handlers(), askInBrowser: vi.fn() } as typeof on);
    const step = stepItem("Hand the key to Crewlet");
    const go = await within(step).findByRole("button", { name: "Continue" });
    await act(async () => {});
    expect(engine.saves()).toHaveLength(0);
    fireEvent.click(go);
    await waitFor(() => expect(engine.saves()).toHaveLength(1));
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});

/** Where a plan of every kind of step stands: before each step, then done. */
const EVERY_STAGES = ["chosen", "proposed", "applied", "downloaded", "saved", "checked"] as const;

/**
 * A goal plan with one step of each kind the runner works: a change, a step
 * in the browser that downloads a key, the key's save to an agent, and a
 * check; at `stage`, every step before it done.
 */
function everyKind(stage: (typeof EVERY_STAGES)[number] | null): AssistantPlanCard {
  const at = stage === null ? -1 : EVERY_STAGES.indexOf(stage);
  const keyed = keyPlanOf("auto");
  const state = (done: boolean, next: boolean) =>
    done ? ("done" as const) : next ? ("next" as const) : ("waiting" as const);
  return {
    ...keyed,
    mode: at >= 0 ? "auto" : undefined,
    ...(at >= 0 ? { proceeded: 1 } : {}),
    steps: [
      {
        reopenable: false,
        id: "cap",
        title: "Cap the release agent",
        where: "Crewlet",
        kind: "change",
        state: state(at >= 2, at < 2),
        change: {
          tool: "set_token_budget",
          summary: "Cap the release agent's tokens",
          ...(at >= 1
            ? {
                proposal_id: capProposal.proposal_id,
                proposal_state: at >= 2 ? ("applied" as const) : ("proposed" as const),
              }
            : {}),
        },
      },
      {
        ...keyed.steps[0]!,
        reopenable: false,
        state: state(at >= 3, at === 2),
        ...(at >= 3
          ? {
              run: {
                turn_id: "turn-make-key-completed",
                outcome: "done" as const,
                said: "Made the key.",
                at: "",
                attempt: 1,
              },
            }
          : {}),
      },
      { ...keyed.steps[1]!, state: state(at >= 4, at === 3) },
      {
        reopenable: false,
        id: "works",
        title: "Growth reaches App Store Connect",
        where: "Crewlet",
        kind: "check",
        state: state(at >= 5, at === 4),
        watch: "check",
      },
    ],
  };
}

// THE PLAN THE PERSON LET ASK CREWLET DO FINISHES WITH NO PRESS BUT THE
// CONSENTS (ADR-0186): a change, a step in the browser that downloads a key,
// the key's save to an agent and a check, worked one after another in one
// view; the person presses Let Ask Crewlet do it, approves the change, allows
// the browser in the app and confirms it is them for the key, and nothing
// else. Mutation: hold any act for a press, or drop a claim the engine
// refuses again, and the plan stops short of done.
test("a plan of every kind of step finishes with no press but the person's consents", async () => {
  let thread: AssistantCardEvent[] = [];
  let turns: TurnView[] = [];
  const engine = leaseEngine(everyKind(null), (route, body) => {
    if (route === "POST /assistant/cards/{id}/plan/mode") return everyKind("chosen");
    if (route === "POST /assistant/cards/{id}/plan/check" && body.step === "works") {
      return everyKind("checked");
    }
  });
  const app = installDesktop(["browser.begin", "file.taken", "file.get"], (method) =>
    method === "browser.begin" ? { scopeId: SCOPE } : {},
  );
  const saves = keyEngine(1);
  const askForPlan = vi.fn(async (): Promise<SendRefusal | null> => null);
  const askInBrowser = vi.fn(async (): Promise<SendRefusal | null> => null);
  const using = { ...handlers(), askForPlan, askInBrowser } as typeof on;
  const own = event(everyKind(null));
  const tree = () => (
    <AssistantControlContext.Provider
      value={{ open: true, unavailable: null, toggle: () => {}, ask: () => {}, askAbout: () => {} }}
    >
      <Router>
        <Announcer label="Announcements" />
        <LayerHost>
          <StepUpHost />
          <CardBlock
            event={own}
            local={undefined}
            on={using}
            opened={false}
            plans={threadPlansOf([...thread, own], turns)}
          />
        </LayerHost>
      </Router>
    </AssistantControlContext.Provider>
  );
  const view = render(tree());
  /** A turn of the conversation ends with the engine's plan at `stage`. */
  const ends = async (stage: (typeof EVERY_STAGES)[number]) => {
    engine.set(everyKind(stage));
    view.rerender(tree());
    await act(async () => {
      for (const told of turnDone) told();
    });
  };
  const noPress = () => {
    for (const name of ["Continue", "Try again", "Prepare", "I've done it"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
  };
  try {
    await pressWay(AUTO_WAY);
    await waitFor(() => expect(askForPlan).toHaveBeenCalledWith(...asks(plan, "cap", "prepare")));

    thread = [proposalEvent];
    await ends("proposed");
    fireEvent.click(
      await within(stepItem("Cap the release agent")).findByRole("button", { name: "Approve" }),
    );
    expect(using.approve).toHaveBeenCalledWith(capProposal);

    await ends("applied");
    await waitFor(() => expect(askInBrowser).toHaveBeenCalledOnce());
    turns = [runTurn("make-key", "browsing")];
    view.rerender(tree());
    noPress();
    turns = [runTurn("make-key", "completed")];

    routeFile(
      {
        kind: "app_store_connect",
        field: "identity:growth:app_store_connect",
        plan: plan.plan_id,
        step: "hand-in",
      },
      "-----BEGIN PRIVATE KEY-----",
    );
    await ends("downloaded");
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    fireEvent.change(within(dialog).getByLabelText("Password"), { target: { value: "s3cret" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(saves.saves()).toHaveLength(2));

    await ends("saved");
    expect(await screen.findByText("Every step is done")).toBeTruthy();
    noPress();
    expect(askForPlan).toHaveBeenCalledOnce();
    expect(askInBrowser).toHaveBeenCalledOnce();
    expect(app.invoke.mock.calls.filter(([m]) => m === "browser.begin")).toHaveLength(1);
    expect(engine.claims().map((c) => c.act)).toEqual(["prepare", "browser", "save_key"]);
  } finally {
    removeDesktop();
    vi.unstubAllGlobals();
  }
});
