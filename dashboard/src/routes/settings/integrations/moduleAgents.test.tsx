/**
 * The agents of a module nobody here has heard of, followed as an administrator
 * follows them: from the table to one agent's own form, to its row once it is
 * on, and off again. Everything said of the module comes from the answers.
 */

import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { useRoute } from "~/app/router.tsx";
import type { AccessOptions, AccessPlanAnswer } from "~/contract/access.ts";
import { Access } from "~/routes/agents/seat/Access.tsx";
import {
  engineAnswer,
  mountSettings,
  stubEngine,
  type EngineCall,
} from "~/test/settingsScreen.tsx";
import { pick } from "~/testing.tsx";
import { Integrations } from "./Directory.tsx";
import {
  DESK,
  LEVELS,
  connectedAs,
  deskAccess,
  staffedSetup,
  type Standings,
} from "./moduleFixtures.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  location.hash = "";
});

const TAB = "#/company/integrations/desk?tab=agents";
const STANDINGS: Standings = { cto: "off", dev: "waiting", qa: "on" };

function Routed() {
  const { path } = useRoute();
  return path[0] === "agents" ? (
    <Access handle="dev" name="Dev" />
  ) : (
    <Integrations kind={path[2]} module={path[3]} />
  );
}

async function open(
  hash: string,
  operator = false,
  levels?: typeof LEVELS,
  says?: Partial<AccessOptions>,
  /** The module's program makes the accounts, and these are the steps the engine plans. */
  plans?: AccessPlanAnswer["plans"],
  /** Somebody asked to disconnect it, and it is not over yet. */
  disconnecting = false,
  /** What the engine answers a save of an agent's form with, where it takes none. */
  refused?: object,
  /** An agent there has to be given a project before it can be on, and nobody chose any. */
  held = false,
): Promise<EngineCall[]> {
  const standings: Record<string, Standings[string]> = { ...STANDINGS };
  const calls = stubEngine((call) => {
    const [path] = call.path.split("?");
    if (path === "/modules") {
      return engineAnswer({ modules: [{ ...DESK, connections: ["desk"] }] }, 200);
    }
    if (path === "/setup/integrations") {
      const desk = staffedSetup("desk", standings, levels, held);
      if (plans) desk.seats = desk.seats?.map((s) => ({ ...s, requirements: [] }));
      return engineAnswer({ tools: [desk], external_url: null }, 200);
    }
    if (path === "/setup/integrations/desk/access") {
      const answer = { ...deskAccess("desk", standings, levels, says), disconnecting };
      return engineAnswer(operator ? { ...answer, managed_by: "operator" } : answer, 200);
    }
    if (path?.endsWith("/access/plan")) {
      return engineAnswer({ revision: "r1", plans: plans ?? [], reviews: [] }, 200);
    }
    if (path?.endsWith("/verify")) {
      return engineAnswer({ outcome: "works", summary: "Signs in as cto@acme-desk." }, 200);
    }
    if (path?.endsWith("/inputs")) {
      if (refused) return engineAnswer(refused, 400);
      standings[(call.body as { seat: string }).seat] = "on";
      return engineAnswer(
        { revision_id: "r2", state: staffedSetup("desk", standings, levels) },
        201,
      );
    }
    return engineAnswer({}, 200);
  });
  const answers = { integrations: connectedAs(["desk"]), settings: { settings: [] } };
  mountSettings(<Routed />, answers, { hash });
  await act(async () => {});
  return calls;
}

const saves = (calls: EngineCall[]) =>
  calls.filter((c) => c.path.endsWith("/inputs")).map((c) => c.body);

// THE NAME IS THE ANSWER'S, and an agent there is on or off and nothing else.
test("the Agents tab names the module and has no access to choose", async () => {
  await open(TAB);
  const table = await screen.findByRole("table", { name: "Agents on Acme Desk" });
  expect(within(table).getByRole("switch", { name: "Dev on Acme Desk" })).toBeTruthy();
  expect(within(table).queryByRole("columnheader", { name: "Access" })).toBeNull();
  expect(document.body.textContent).toContain('Fill in its "Personal token".');
  expect(document.body.textContent).toContain("Dev has a step left, on its row below.");
});

// A MODULE WITH LEVELS HAS THEM TO CHOOSE, in the module's own words.
test("an agent's level at a module is chosen on its row and named in the review", async () => {
  const calls = await open(TAB, false, LEVELS);
  const row = { name: "Show QA's Acme Desk access and details" };
  fireEvent.click(await screen.findByRole("button", row));
  const level = await screen.findByRole("combobox", { name: "QA's Acme Desk access" });
  expect(level.textContent).toContain("Read");
  expect(screen.queryByRole("combobox", { name: "CTO's Acme Desk access" })).toBeNull();
  pick(level, /^Answer/);
  fireEvent.click(await screen.findByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(review.textContent).toContain("Access changed");
  expect(review.textContent).toMatch(/Read.*Answer/);
  await waitFor(() =>
    expect(JSON.stringify(calls.find((c) => c.path.endsWith("/access/plan"))?.body)).toContain(
      '"level":"answer"',
    ),
  );
});

// WHERE THE MODULE'S PROGRAM MAKES THE ACCOUNT nobody is told that Crewlet only signs
// in, and what an agent is narrowed to is called what the module calls it.
test("a module that makes the accounts has its own words for them and for its scope", async () => {
  await open(TAB, false, LEVELS, {
    scoped: true,
    scope_live: true,
    scope: ["eu", "us"],
    scope_words: { label: "Queues", one: "queue", empty: "Every queue" },
    rotatable: true,
  });
  const table = await screen.findByRole("table", { name: "Agents on Acme Desk" });
  expect(within(table).getByRole("columnheader", { name: "Queues" })).toBeTruthy();
  expect(table.textContent).toContain("Every queue");
  fireEvent.click(screen.getByRole("button", { name: "Show CTO's Acme Desk details" }));
  expect(document.body.textContent).toContain("Turning it on has Crewlet make its account here.");
  fireEvent.click(screen.getByRole("button", { name: "Show QA's Acme Desk access and details" }));
  const facts = await screen.findByLabelText("QA on Acme Desk", { selector: "dl" });
  expect(facts.textContent).toContain("Accountqa@acme-desk");
  fireEvent.click(screen.getByRole("switch", { name: "QA on Acme Desk" }));
  fireEvent.click(await screen.findByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(review.textContent).toContain("The steps say what becomes of its account.");
});

// SAVING THE FORM TURNS THE AGENT ON, so an agent that is off sends its switch
// beside what was typed. Mutation: seed the hidden switch from what is saved.
test("an agent that is off is set up on a form of its own, and saving it turns it on", async () => {
  const calls = await open(TAB);
  fireEvent.click(await screen.findByRole("button", { name: "Show CTO's Acme Desk details" }));
  const link = await screen.findByRole("link", { name: "Set up: CTO" });
  fireEvent.click(link);
  expect(await screen.findByRole("heading", { name: "Set up CTO on Acme Desk" })).toBeTruthy();
  expect(document.body.textContent).toContain("Create an account for the agent.");
  // A TOKEN KEPT FOR ONE AGENT takes no name of a secret, so none is suggested.
  expect(document.body.textContent).not.toContain("${NAME}");
  // NOR IS THE COMPANY'S OWN QUESTION on it.
  expect(screen.queryByText("Plan")).toBeNull();

  const token = screen.getByLabelText("Personal token");
  fireEvent.change(token, { target: { value: "pat-1" } });
  fireEvent.click(screen.getByRole("button", { name: /^Test/ }));
  expect(await screen.findByText(/Signs in as cto@acme-desk/)).toBeTruthy();
  expect(calls.find((c) => c.path.endsWith("/verify"))?.body).toMatchObject({
    seat: "cto",
    field: "token",
    value: "pat-1",
  });

  fireEvent.click(screen.getByRole("button", { name: "Save and turn on" }));
  await waitFor(() => expect(location.hash).toBe(TAB));
  expect(saves(calls)).toEqual([
    { seat: "cto", values: { "connection.enabled": "true", token: "pat-1" }, generate: [] },
  ]);
  expect(await screen.findByRole("table", { name: "Agents on Acme Desk" })).toBeTruthy();
});

// WHAT SAVING GIVES IS SAID BEFORE IT IS SAVED, since the form has nothing to choose a level
// by. The way to the place that does lands on the agent's own row. A module without levels and
// an agent that is on have nothing to say. Mutation: draw the line for every agent.
test("the form of an agent that is off says at which level saving turns it on", async () => {
  const says = "Saving turns CTO on at Read. To choose another level, open the Agents tab first.";
  const calls = await open(`${TAB}&seat=cto&edit=agent`, false, LEVELS);
  expect(await screen.findByRole("heading", { name: "Set up CTO on Acme Desk" })).toBeTruthy();
  const form = screen.getByRole("form", { name: "Set up CTO on Acme Desk" });
  expect(form.textContent).toContain(says);
  expect(within(form).queryByRole("combobox", { name: /access/ })).toBeNull();
  const way = within(form).getByRole("link", { name: "Agents tab" });
  expect(way.getAttribute("href")).toBe(`${TAB}&seat=cto`);

  fireEvent.change(screen.getByLabelText("Personal token"), { target: { value: "pat-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Save and turn on" }));
  await waitFor(() => expect(location.hash).toBe(TAB));
  // NO LEVEL IS SENT: the engine turns the agent on at the one it said.
  expect(saves(calls)).toEqual([
    { seat: "cto", values: { "connection.enabled": "true", token: "pat-1" }, generate: [] },
  ]);

  cleanup();
  await open(`${TAB}&seat=qa&edit=agent`, false, LEVELS);
  expect(await screen.findByRole("heading", { name: "QA on Acme Desk" })).toBeTruthy();
  expect(document.body.textContent).not.toContain("Saving turns");
});

// WHAT THE AGENT CAN'T BE ON WITHOUT IS SAID BEFORE ANYBODY TYPES, with the way to where it is
// chosen, and the form saves nothing until it is: not by its button, nor by Enter. A key can
// still be tested. Mutations: draw the line of a form that can be saved; leave the button free;
// send what Enter submits.
test("the form of an agent with nothing to reach is held until it is chosen", async () => {
  const first = "Choose CTO's projects on the Agents tab first";
  const at = `${TAB}&seat=cto&edit=agent`;
  const calls = await open(at, false, LEVELS, undefined, undefined, false, undefined, true);
  const form = await screen.findByRole("form", { name: "Set up CTO on Acme Desk" });
  expect(form.textContent).toContain(first);
  expect(form.textContent).toContain(
    "With no project chosen, CTO can't be turned on at Acme Desk.",
  );
  expect(form.textContent).not.toContain("To choose");
  const way = within(form).getByRole("link", { name: "Open the Agents tab" });
  expect(way.getAttribute("href")).toBe(`${TAB}&seat=cto`);

  fireEvent.change(screen.getByLabelText("Personal token"), { target: { value: "pat-1" } });
  fireEvent.click(screen.getByRole("button", { name: /^Test/ }));
  expect(await screen.findByText(/Signs in as cto@acme-desk/)).toBeTruthy();
  const save = screen.getByRole("button", { name: "Save and turn on" });
  expect(save.getAttribute("aria-disabled")).toBe("true");
  expect(document.getElementById(save.getAttribute("aria-describedby")!)?.textContent).toBe(
    `${first}.`,
  );
  fireEvent.click(save);
  fireEvent.submit(form);
  await act(async () => {});
  expect(saves(calls)).toEqual([]);

  // ONCE THE ENGINE SAYS WHAT SAVING GIVES the button is free again.
  cleanup();
  const free = await open(at, false, LEVELS);
  fireEvent.change(await screen.findByLabelText("Personal token"), { target: { value: "pat-1" } });
  const button = screen.getByRole("button", { name: "Save and turn on" });
  expect(button.getAttribute("aria-disabled")).toBeNull();
  fireEvent.click(button);
  await waitFor(() => expect(saves(free)).toHaveLength(1));
});

// A TOKEN THAT IS NOT WHAT SAVING GIVES is said on the form as the engine words it, and leads
// nowhere the form does not: the place that it names is linked on the same form.
test("a token of another level is refused on the form of an agent that is off", async () => {
  const detail =
    "Its account has the level Answer, and this turns CTO on at Read. Give its account the " +
    "level Read at Acme Desk, or choose Answer on the Agents tab first.";
  await open(`${TAB}&seat=cto&edit=agent`, false, LEVELS, undefined, undefined, false, {
    error: "invalid_input",
    field: "token",
    detail,
  });
  fireEvent.change(await screen.findByLabelText("Personal token"), { target: { value: "pat-2" } });
  fireEvent.click(screen.getByRole("button", { name: "Save and turn on" }));
  expect(await screen.findByText(detail)).toBeTruthy();
  fireEvent.click(screen.getByRole("link", { name: "Agents tab" }));
  // The refused token is still typed there, so leaving it asks first.
  fireEvent.click(await screen.findByRole("button", { name: "Leave" }));
  expect(await screen.findByRole("table", { name: "Agents on Acme Desk" })).toBeTruthy();
});

// WHAT THE ENGINE SAYS IN A PERSON'S WORDS IS SAID AS IT STANDS, though it names no place: under
// its field where the form has it, and else above the form. Mutation: place a line by the
// paths in it alone.
test("a refused save says a person's words, each at its place", async () => {
  const scope =
    "Choose at least one project for CTO at Acme Desk first: an agent turned on with none can " +
    "reach nothing there.";
  const nickname = "Another agent at Acme Desk has this nickname.";
  await open(`${TAB}&seat=cto&edit=agent`, false, LEVELS, undefined, undefined, false, {
    error: "validation_error",
    detail: `${scope}\n${nickname}`,
    problems: [
      { path: "roles[1].integrations.desk.scope", segments: null, kind: "missing", said: scope },
      {
        path: "roles[1].integrations.desk.settings.nickname",
        segments: null,
        kind: "conflict",
        said: nickname,
      },
    ],
  });
  fireEvent.change(await screen.findByLabelText("Personal token"), { target: { value: "pat-1" } });
  fireEvent.click(screen.getByRole("button", { name: "Save and turn on" }));
  expect(await screen.findByText(scope)).toBeTruthy();
  const field = screen.getByLabelText(/^Nickname/);
  await waitFor(() => expect(field.getAttribute("aria-invalid")).toBe("true"));
  expect(document.body.textContent).toContain(nickname);
});

test("a needed answer left empty is said on the form, and nothing is sent", async () => {
  const calls = await open(`${TAB}&seat=cto&edit=agent`);
  fireEvent.click(await screen.findByRole("button", { name: "Save and turn on" }));
  expect(await screen.findByText("Fill this in to continue.")).toBeTruthy();
  expect(saves(calls)).toEqual([]);
});

// AN AGENT THAT IS ON SENDS WHAT CHANGED ALONE: its switch would be a change to
// the company's settings, which the operator may be the one to write.
test("an agent that is on shows that its token is held, and sends only what is typed", async () => {
  const calls = await open(`${TAB}&seat=qa&edit=agent`);
  expect(await screen.findByRole("heading", { name: "QA on Acme Desk" })).toBeTruthy();
  const token = screen.getByLabelText<HTMLInputElement>("Personal token");
  expect([token.value, token.placeholder]).toEqual(["", "••••••••••••••••"]);
  fireEvent.change(token, { target: { value: "pat-2" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await waitFor(() =>
    expect(saves(calls)).toEqual([{ seat: "qa", values: { token: "pat-2" }, generate: [] }]),
  );
});

test("an agent that is on and has nothing yet is still to be set up", async () => {
  await open(`${TAB}&seat=dev&edit=agent`);
  expect(await screen.findByRole("heading", { name: "Set up Dev on Acme Desk" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
});

test("an agent that is on says who it signs in as and what is left at the app", async () => {
  await open(TAB);
  fireEvent.click(await screen.findByRole("button", { name: "Show QA's Acme Desk details" }));
  const facts = await screen.findByLabelText("QA on Acme Desk", { selector: "dl" });
  expect(facts.textContent).toContain("Signs in asqa@acme-desk");
  expect(facts.textContent).not.toMatch(/Access|Created|minted/);
  expect(screen.getByRole("link", { name: "Edit setup: QA" })).toBeTruthy();
  expect(document.body.textContent).toContain("Add this agent's address to it.");
  expect(document.body.textContent).toContain("https://crewlet.example.com/webhooks/desk/qa");
  expect(screen.getByRole("button", { name: "Show Agent signing secret" })).toBeTruthy();
});

// CREWLET MADE NO ACCOUNT THERE, so turning an agent off promises none is kept,
// disabled or removed.
test("turning an agent off says that Crewlet forgets what it signs in with", async () => {
  await open(TAB);
  fireEvent.click(await screen.findByRole("switch", { name: "QA on Acme Desk" }));
  fireEvent.click(await screen.findByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(review.textContent).toContain("Crewlet forgets what the agent signs in with.");
  expect(review.textContent).not.toMatch(/disable|revoke/i);
});

// WHO IS ON IS THE OPERATOR'S TO WRITE where it writes the document; a token is
// sealed and no part of it, so an agent already on can still be given one.
test("where the operator writes who is on, only an agent that is on has a form", async () => {
  await open(TAB, true);
  expect(await screen.findByRole("link", { name: "Set up: Dev" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Show CTO's Acme Desk details" }));
  expect(screen.queryByRole("link", { name: "Set up: CTO" })).toBeNull();
  cleanup();
  await open(`${TAB}&seat=cto&edit=agent`, true);
  expect(await screen.findByRole("table", { name: "Agents on Acme Desk" })).toBeTruthy();
});

// AN AGENT'S FORM TURNS IT ON, so it has none while the module is being disconnected, by its row
// or by its address. Mutation: hand agentSetupFor or agentSection `held` alone.
test("while it is being disconnected, no agent has a form", async () => {
  await open(TAB, false, undefined, undefined, undefined, true);
  expect(await screen.findByText("Crewlet is disconnecting Acme Desk.")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /^(Set up|Edit setup): / })).toBeNull();
  cleanup();
  await open(`${TAB}&seat=cto&edit=agent`, false, undefined, undefined, undefined, true);
  expect(await screen.findByRole("table", { name: "Agents on Acme Desk" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save and turn on" })).toBeNull();
});

test("disconnecting says that what each agent signs in with goes", async () => {
  await open(TAB);
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const asked = await screen.findByRole("alertdialog");
  expect(asked.textContent).toContain(
    "What each agent signs in with is deleted. Its account there stays.",
  );
  expect(within(asked).queryByRole("checkbox")).toBeNull();
});

// WHAT BECOMES OF AN ACCOUNT IS THE MODULE'S TO SAY: the engine plans the draft in which
// every agent that is on is off, and one step of several agents stands once. Mutation:
// ask for no plan, or write a line for each agent.
test("disconnecting says what the module does to the accounts it made", async () => {
  const deletes = {
    lane: "desk",
    steps: [
      {
        op: "disable" as const,
        verb: "disable" as const,
        text: "Delete its account",
        note: "Acme keeps nothing of it",
        by: "crewlet" as const,
      },
    ],
  };
  const calls = await open(TAB, false, undefined, {}, [
    { handle: "dev", ...deletes },
    { handle: "qa", ...deletes },
  ]);
  fireEvent.click(await screen.findByRole("button", { name: "Disconnect" }));
  const asked = await screen.findByRole("alertdialog");
  await waitFor(() =>
    expect(asked.textContent).toContain(
      "For each of Dev and QA: Delete its account. Acme keeps nothing of it.",
    ),
  );
  expect(within(asked).getByRole("checkbox", { name: /Also remove the accounts/ })).toBeTruthy();
  expect(calls.find((c) => c.path.endsWith("/access/plan"))?.body).toEqual({
    seats: { dev: { desk: { enabled: false } }, qa: { desk: { enabled: false } } },
  });
  expect(calls.some((c) => c.method === "PUT")).toBe(false);
});

test("an agent's own page has the module among its integrations, and opens the same form", async () => {
  await open("#/agents/dev/access");
  const link = await screen.findByRole("link", { name: "Set up: Dev" });
  expect(link.getAttribute("href")).toBe(`${TAB}&seat=dev&edit=agent`);
});

/** Opens the desk's Agents tab after another page, so Back has somewhere to go. */
async function agentsTab(): Promise<EngineCall[]> {
  const calls = await open("#/company/integrations/desk?tab=activity", false, LEVELS);
  fireEvent.click(await screen.findByRole("tab", { name: /Agents/ }));
  await screen.findByRole("table", { name: "Agents on Acme Desk" });
  return calls;
}

/** What the bar over the unsaved changes says; the page's announcer says it too. */
const unsaved = () => screen.getByRole("toolbar", { name: "Unsaved changes" }).textContent;

/** Every way off the tab that a person has, and where each leads. */
const WAYS: [string, () => void, string][] = [
  [
    "another tab",
    () => fireEvent.click(screen.getByRole("tab", { name: "Settings" })),
    "#/company/integrations/desk?tab=settings",
  ],
  [
    "a link",
    () => {
      location.hash = "#/company/integrations";
    },
    "#/company/integrations",
  ],
  ["Back", () => history.back(), "#/company/integrations/desk?tab=activity"],
];

// WHAT WAS CHOSEN FOR AN AGENT IS NOT LOST TO A CLICK: every way off the tab asks first, stays
// with the choice, or leaves and writes nothing. A link and Back have moved the address by the
// time they ask, and are undone after it. Mutation: hold no guard.
test.each(WAYS)(
  "leaving the Agents tab by %s asks where a change isn't saved",
  async (_, go, to) => {
    const calls = await agentsTab();
    fireEvent.click(screen.getByRole("switch", { name: "QA on Acme Desk" }));
    go();
    expect(await screen.findByText("What you changed for Acme Desk isn’t saved.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Keep editing" }));
    await waitFor(() => expect(screen.queryByText("Leave without saving?")).toBeNull());
    await waitFor(() => expect(location.hash).toBe(TAB));
    expect(unsaved()).toContain("One change not saved");
    go();
    const leave = await screen.findByRole("button", { name: "Leave" });
    await waitFor(() => expect(location.hash).toBe(TAB));
    fireEvent.click(leave);
    await waitFor(() => expect(location.hash).toBe(to));
    expect(calls.filter((c) => c.method !== "GET")).toEqual([]);
  },
);

// A SWITCH TURNED OFF AND ON AGAIN IS NO CHANGE. Mutation: hold the guard always.
test.each(WAYS)(
  "leaving the Agents tab by %s asks nothing where nothing changed",
  async (_, go, to) => {
    await agentsTab();
    fireEvent.click(screen.getByRole("switch", { name: "QA on Acme Desk" }));
    fireEvent.click(screen.getByRole("switch", { name: "QA on Acme Desk" }));
    go();
    await waitFor(() => expect(location.hash).toBe(to));
    expect(screen.queryByText("Leave without saving?")).toBeNull();
  },
);

// AN AGENT'S FORM WOULD OPEN WITHOUT WHAT ITS ROW HOLDS UNSAVED, so the way there waits for the
// save and says so; another agent's is free, and asks. A link to a row of the tab stays on it.
// Mutations: draw the link always; hold every agent's; ask of a move within the tab.
test("an agent's Set up is held while its own changes aren't saved", async () => {
  await agentsTab();
  const row = (name: string) =>
    fireEvent.click(screen.getByRole("button", { name: `Show ${name}'s Acme Desk details` }));
  row("CTO");
  expect(screen.getByRole("link", { name: "Set up: CTO" })).toBeTruthy();
  fireEvent.click(screen.getByRole("switch", { name: "CTO on Acme Desk" }));
  const held = await screen.findByRole("button", { name: "Set up: CTO" });
  expect(held.getAttribute("aria-disabled")).toBe("true");
  expect(document.getElementById(held.getAttribute("aria-describedby")!)?.textContent).toBe(
    "Save CTO's changes first.",
  );
  expect(screen.queryByRole("link", { name: "Set up: CTO" })).toBeNull();
  expect(screen.getAllByRole("link", { name: "Set up: Dev" }).length).toBeGreaterThan(0);

  location.hash = `${TAB}&seat=qa`;
  await waitFor(() =>
    expect(screen.getByRole("button", { name: /^Hide QA's Acme Desk/ })).toBeTruthy(),
  );
  expect(screen.queryByText("Leave without saving?")).toBeNull();
  expect(unsaved()).toContain("One change not saved");

  fireEvent.click(screen.getByRole("switch", { name: "CTO on Acme Desk" }));
  expect(await screen.findByRole("link", { name: "Set up: CTO" })).toBeTruthy();
});
