/**
 * A plan card. A setup plan: the engine's steps where they stand, redrawn from
 * the plan route; a step at the vendor with its page, the values to copy and
 * its check; a key as a hand-off that carries no value; and a stopped plan. A
 * goal plan: its revision's marks, removed steps and reason; a change step
 * prepared by asking and approved through its own proposal with its screen
 * open; values the assistant wrote and steps written after outside text said
 * so; and an earlier revision folded under the latest.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type {
  AssistantCardEvent,
  AssistantPlanCard,
  AssistantProposalCard,
} from "~/contract/assistant.ts";

const { call, turnDone } = vi.hoisted(() => ({
  call: vi.fn(),
  turnDone: new Set<() => void>(),
}));

vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
}));

// A TURN OF THE CONVERSATION ENDING, told the way the session tells it.
vi.mock("./session.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./session.ts")>()),
  onTurnDone: (listener: () => void) => {
    turnDone.add(listener);
    return () => turnDone.delete(listener);
  },
}));

const { Announcer } = await import("@crewlethq/ui");
const { Router } = await import("~/app/router.tsx");
const { CardBlock, threadPlansOf } = await import("./blocks.tsx");
const { proposalMoved } = await import("./planFill.ts");
const { clearSpotlight } = await import("../spotlight.ts");
const { SpotlitFields } = await import("~/components/Spotlit.tsx");
const { SCREEN_SCROLL_ID } = await import("~/lib/scroller.ts");

afterEach(() => {
  cleanup();
  call.mockReset();
  clearSpotlight();
  location.hash = "";
});

const users = "https://play.google.com/console/developers/users-and-permissions";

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
      id: "step-1",
      title: "Connect Google Cloud first",
      where: "Crewlet",
      kind: "first",
      state: "done",
    },
    {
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
      id: "api_key",
      title: "API key",
      where: "Crewlet",
      kind: "hand_off",
      state: "waiting",
      field: "api_key",
    },
    {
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
  undo: vi.fn(),
});

const on = handlers();

const event = (card: AssistantPlanCard, id = "plan-1"): AssistantCardEvent => ({
  card_id: id,
  message_id: "m",
  card: { type: "plan", plan: card },
});

function draw(
  card: AssistantPlanCard = plan,
  { using = on, thread = [] as AssistantCardEvent[] } = {},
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
        plans={threadPlansOf([...thread, own])}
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
  fireEvent.click(screen.getAllByRole("button", { name: "I've done it, check" })[0]!);
  expect(await screen.findByText("The reader reaches no app yet.")).toBeTruthy();
  const [, body, options] = call.mock.calls.find(
    ([r]) => r === "POST /assistant/cards/{id}/plan/check",
  )!;
  expect(body).toMatchObject({ step: "reader" });
  expect(options.opKey).toBeTruthy();
  expect(screen.getByRole("button", { name: "Check again" })).toBeTruthy();
});

test("a key is a hand-off that shows no value and asks nothing of the model", async () => {
  call.mockResolvedValue({
    ...plan,
    steps: plan.steps.map((s) => (s.id === "api_key" ? { ...s, state: "next" as const } : s)),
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
    dropped: [{ id: "old", title: "Ask the release agent" }],
    reason: "the variable is per repository",
  },
  stopped: false,
  taint: "work_comment",
  steps: [
    {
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

test("a revision marks its new and edited steps, lists the removed ones, and says why", async () => {
  call.mockResolvedValue(goal);
  draw(goal);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(screen.getByText("Updated: the variable is per repository")).toBeTruthy();
  expect(within(stepItem("Cap the release agent")).getByText("New")).toBeTruthy();
  expect(within(stepItem("Add the repository variable")).getByText("Edited")).toBeTruthy();
  const kept = stepItem("Tell the release agent");
  expect(within(kept).queryByText("New")).toBeNull();
  expect(within(kept).queryByText("Edited")).toBeNull();
  expect(screen.getByText("Removed")).toBeTruthy();
  expect(screen.getByText("Ask the release agent")).toBeTruthy();
  expect(screen.getByText("0 of 3 steps done · Composed by Ask Crewlet")).toBeTruthy();
});

test("a step the revision wrote after reading outside text says so, and a kept one does not", async () => {
  call.mockResolvedValue(goal);
  draw(goal);
  await waitFor(() => expect(call).toHaveBeenCalled());
  const line = "Written after reading a comment on a task";
  expect(within(stepItem("Add the repository variable")).getByText(line)).toBeTruthy();
  expect(within(stepItem("Cap the release agent")).getByText(line)).toBeTruthy();
  expect(within(stepItem("Tell the release agent")).queryByText(line)).toBeNull();
});

test("every step of a first revision written after reading outside text says so", async () => {
  const first = { ...goal, revision: 1, revised: undefined };
  call.mockResolvedValue(first);
  draw(first);
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(screen.getAllByText("Written after reading a comment on a task")).toHaveLength(3);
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

test("a change with no proposal is prepared by asking the assistant", async () => {
  const next = capNext();
  call.mockResolvedValue(next);
  const using = handlers();
  draw(next, { using });
  fireEvent.click(await screen.findByRole("button", { name: "Prepare" }));
  expect(using.ask).toHaveBeenCalledWith(
    `Prepare the "Cap the release agent" step of the plan "Set EXPERIMENT_FLAG for acme/web's deploy".`,
  );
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

test("a step at the vendor is worked in the desktop app's browser only where the app offers it", async () => {
  const withBrowser: AssistantPlanCard = {
    ...plan,
    steps: plan.steps.map((s) =>
      s.id === "reader" ? { ...s, browser: { sites: ["play.google.com"], url: users } } : s,
    ),
  };
  call.mockImplementation(async (route: string) => {
    if (route === "GET /assistant/cards/{id}/plan") return withBrowser;
    throw new Error(`unexpected ${route}`);
  });
  const askInBrowser = vi.fn();
  draw(withBrowser, { using: { ...handlers(), askInBrowser } as typeof on });
  await waitFor(() => expect(call).toHaveBeenCalled());
  expect(screen.queryByRole("button", { name: "Do this in my browser" })).toBeNull();
  cleanup();

  const invoke = vi.fn(async () => ({ scopeId: "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f" }));
  window.crewletDesktop = {
    protocol: 1,
    app: { version: "1.0.0", platform: "darwin" },
    capabilities: ["browser.begin"],
    permission: vi.fn(),
    invoke: invoke as never,
    on: vi.fn(() => () => {}) as never,
  };
  try {
    draw(withBrowser, { using: { ...handlers(), askInBrowser } as typeof on });
    fireEvent.click(await screen.findByRole("button", { name: "Do this in my browser" }));
    // THE APP NEEDS THE CLICK: the scope is asked for before anything is awaited.
    expect(invoke).toHaveBeenCalledWith("browser.begin", {
      title: "Invite the company reader",
      sites: ["play.google.com"],
      url: users,
    });
    await waitFor(() =>
      expect(askInBrowser).toHaveBeenCalledWith(
        { card_id: "plan-1", step: "reader", scope_id: "6f1c2a3e-1d2b-4c5d-8e9f-0a1b2c3d4e5f" },
        "Do the plan step “Invite the company reader” in my browser.",
      ),
    );
  } finally {
    delete window.crewletDesktop;
  }
});
