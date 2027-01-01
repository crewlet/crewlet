/**
 * An integration's Agents tab, drawn from the engine's access answer.
 *
 * The invariants: a change is a draft until reviewed, and the review shows
 * the engine's plan and saves against the revision it read; a row's details
 * are five pairs at one size, and a sixth where Crewlet sets anything in the
 * agent's box, with only the actions the seat can take; a seat
 * that is off reads as one sentence; a refusal and a change made by hand each
 * offer their one choice; a reader who may not change access is shown the
 * reading alone; and where the operator manages access, the tab is values
 * only, with one line saying why.
 */

import { Profiler, type ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import { PencilGlyph, PlusGlyph } from "@crewlethq/icons/glyphs";
import { ANNOUNCER_LABEL, AppAnnouncer } from "~/app/announcer.tsx";
import {
  applyPageAction,
  pageSnapshot,
  resetPageContextForTest,
  setFramePage,
  type FramePage,
} from "~/app/assistant/context.ts";
import { Router } from "~/app/router.tsx";
import type { AccessAnswer } from "~/contract/access.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { pick } from "~/testing.tsx";
import { afterMicrotasks } from "~/test/settle.ts";
import { AgentsAccess, type AgentSetup } from "./AgentsAccess.tsx";
import {
  AccessDraftParts,
  AccessDraftPartsContext,
  useGatheredAccessDraft,
} from "./assistantDraft.ts";
import {
  NEUTRAL_LANE,
  ago,
  storefrontAnswer,
  hubAnswer,
  robotsAnswer,
  robotsGrantsAnswer,
  cloudGrantsAnswer,
  PAGER,
  pagerAnswer,
  depotAnswer,
  harborAnswer,
  sshAnswer,
  kioskAnswer,
  neutralAnswer,
  offLane,
  onLane,
  CLOUD_PROD,
  CLOUD_STAGING,
  cloudAnswer,
  seat,
} from "./fixtures.ts";
import { OPERATOR_MANAGED } from "~/lib/seatAccess/api.ts";
import { agentArrivalOf, type AgentArrival } from "../address.ts";

const calls = vi.hoisted(() => ({
  plan: [] as unknown[],
  save: [] as unknown[],
  act: [] as unknown[],
  trip: [] as unknown[],
  /** Where a trip leads. */
  leavesFrom: "",
  stepUp: false,
  /** A save refused as stale, once. */
  stale: false,
  /** The revision the engine's plan is drawn from: the document as it stands now. */
  planRevision: "rev-7",
  /** The plans the engine answers, where a case names its own. */
  plans: null as unknown[] | null,
  /** The body of a refusal the plan answers instead, once set. */
  planRefusal: null as Record<string, unknown> | null,
  /** The agents the plan names to review their open work, where a case names them. */
  reviews: null as unknown[] | null,
}));

vi.mock("~/lib/seatAccess/api.ts", async (actual) => {
  const real = await actual<typeof import("~/lib/seatAccess/api.ts")>();
  return {
    ...real,
    accessApi: {
      read: vi.fn(),
      plan: vi.fn(async (kind: string, seats: unknown) => {
        calls.plan.push({ kind, seats });
        if (calls.planRefusal) {
          const { RestError } = await import("~/protocol/rest.ts");
          throw new RestError(400, calls.planRefusal, null, true);
        }
        return {
          kind,
          revision: calls.planRevision,
          ...(calls.stepUp ? { step_up: true } : {}),
          ...(calls.reviews ? { reviews: calls.reviews } : {}),
          plans: calls.plans ?? [
            {
              handle: "qa",
              lane: PAGER,
              ...(calls.stepUp ? { step_up: true } : {}),
              steps: [
                {
                  op: "create",
                  verb: "create",
                  by: "crewlet",
                  text: "Create the service account crewlet-qa@agents.crewlet.invalid",
                },
                {
                  op: "mint",
                  verb: "mint",
                  by: "crewlet",
                  text: "Mint an application key, sealed as PAGER_APP_KEY_QA",
                },
              ],
            },
          ],
        };
      }),
      save: vi.fn(async (kind: string, seats: unknown, ifMatch: string) => {
        calls.save.push({ kind, seats, ifMatch });
        if (calls.stale) {
          calls.stale = false;
          const { RestError } = await import("~/protocol/rest.ts");
          throw new RestError(409, { error: "revision_advanced" }, null, true);
        }
        return pagerAnswer();
      }),
      trip: vi.fn(async (kind: string, handle: string, lane: string, trip: string) => {
        calls.trip.push({ kind, handle, lane, trip });
        return { url: calls.leavesFrom };
      }),
      act: vi.fn(
        async (kind: string, handle: string, lane: string, action: string, revision?: string) => {
          calls.act.push({ kind, handle, lane, action, ...(revision ? { revision } : {}) });
          return { ...pagerAnswer(), revision: "rev-8" };
        },
      ),
    },
  };
});

beforeEach(() => {
  calls.plan = [];
  calls.save = [];
  calls.act = [];
  calls.trip = [];
  calls.leavesFrom = "http://crewlet.example.com/trips/pager/go?state=one-use";
  calls.stepUp = false;
  calls.reviews = null;
  calls.stale = false;
  calls.planRevision = "rev-7";
  calls.plans = null;
  calls.planRefusal = null;
});
afterEach(cleanup);
afterEach(resetPageContextForTest);

/** The shapes a glyph draws, compared as drawn: the attributes are every glyph's alike. */
const shapes = (glyph: ReactElement) => {
  const drawn = document.createElement("div");
  drawn.innerHTML = renderToStaticMarkup(glyph);
  return drawn.firstElementChild!.innerHTML;
};
const PENCIL = shapes(<PencilGlyph />);
const PLUS = shapes(<PlusGlyph />);
const glyphIn = (el: Element) => el.querySelector("svg")?.innerHTML;
/** The grid cell a text is drawn in. */
const cellWith = (text: string) => screen.getByText(text).closest<HTMLElement>('[role="cell"]')!;

function draw(
  data: AccessAnswer,
  over: {
    held?: string;
    readOnly?: string;
    only?: string;
    avatarOf?: (handle: string) => AgentAvatar | null;
    arrive?: AgentArrival | null;
    setupFor?: (handle: string) => AgentSetup | null;
  } = {},
) {
  const reload = vi.fn();
  const onAnswer = vi.fn();
  // THE APP'S LIVE REGION, as the frame mounts it: the kit's selection bar
  // over the unsaved changes says its count ("One change not saved") through
  // it, and a sentence said with no region mounted is a warning the console
  // gate fails.
  const ui = (answer: AccessAnswer) => (
    <Router>
      <LayerHost>
        <AppAnnouncer />
        <AgentsAccess
          kind={answer.kind}
          name={answer.name}
          data={answer}
          reload={reload}
          onAnswer={onAnswer}
          held={over.held}
          readOnly={over.readOnly}
          only={over.only}
          avatarOf={over.avatarOf ?? (() => null)}
          arrive={over.arrive ?? undefined}
          setupFor={over.setupFor}
        />
      </LayerHost>
    </Router>
  );
  const { rerender } = render(ui(data));
  return { reload, onAnswer, redraw: (next: AccessAnswer) => rerender(ui(next)) };
}

/** Opens an agent's row: its choices where the agent is on, and its details. */
const details = (name: string, product = "Pager") =>
  fireEvent.click(
    screen.getByRole("button", { name: new RegExp(`^Show ${name}'s ${product} .*details$`) }),
  );

test("an on seat's details are five pairs at one size, with only the actions it can take", () => {
  draw(pagerAnswer());
  details("SRE");
  const list = document.querySelector<HTMLElement>('dl[aria-label="SRE on Pager"]')!;
  const facts = within(list);
  expect(facts.getByText("Account")).toBeTruthy();
  expect(facts.getByText("crewlet-sre@agents.crewlet.invalid")).toBeTruthy();
  expect(facts.getByText("Access at Pager")).toBeTruthy();
  expect(facts.getByText("PAGER_APP_KEY_SRE")).toBeTruthy();
  expect(facts.getByText("Called by Crewlet itself")).toBeTruthy();
  expect(list.className).toContain("crewlet-description-list--uniform");
  // ONLY WHAT IT CAN DO: an on seat rotates; removing is for a seat that is off.
  expect(screen.getByRole("button", { name: "Rotate credential" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Remove account" })).toBeNull();
});

// AN OFF AGENT'S OWN BOX SAYS WHAT TURNING IT ON DOES: nothing about off agents
// is said above the grid. Mutation: draw a count of off agents over the table
// and it is back.
test("an off agent's box says what turning it on does, and nothing above the grid does", () => {
  draw(pagerAnswer());
  expect(screen.queryByText(/agents? (is|are) off\./)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Show QA's Pager details" }));
  expect(screen.getByText("Off. Turning it on has Crewlet make its account here.")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Rotate credential" })).toBeNull();
});

// AN OFF AGENT HAS NO PICKER: nothing can be chosen there, and a disabled
// picker with no value read as the kit's "Select an option". Mutation: draw
// the Select for an off seat and its trigger is back in the row.
test("an off agent's access is said in words, not as an empty picker", () => {
  draw(pagerAnswer({ desired: { enabled: true } }));
  details("QA");
  details("SRE");
  expect(screen.queryByRole("combobox", { name: "QA's Pager access" })).toBeNull();
  expect(screen.queryByText("Select an option")).toBeNull();
  expect(screen.getByRole("combobox", { name: "SRE's Pager access" }).textContent).toContain(
    "Choose one",
  );
});

test("a change is a draft, and the review shows the engine's plan and saves against the revision read", async () => {
  const { reload, onAnswer } = draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  expect(screen.getByText("Not saved")).toBeTruthy();
  expect(screen.getByRole("toolbar", { name: "Unsaved changes" }).textContent).toContain(
    "One change not saved",
  );
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  expect(
    await screen.findByText("Create the service account crewlet-qa@agents.crewlet.invalid"),
  ).toBeTruthy();
  expect(calls.plan).toEqual([
    { kind: "pager", seats: { qa: { [PAGER]: { enabled: true, level: "r-ro" } } } },
  ]);
  fireEvent.click(screen.getByRole("button", { name: "Save and sync" }));
  await waitFor(() => expect(calls.save).toHaveLength(1));
  expect(calls.save[0]).toMatchObject({ ifMatch: "rev-7" });
  // THE SAVE'S ANSWER IS THE TAB AS IT NOW STANDS, drawn rather than read again.
  await waitFor(() => expect(onAnswer).toHaveBeenCalledTimes(1));
  expect(reload).not.toHaveBeenCalled();
  // Nor is a screen reader told that what was saved was discarded.
  expect(screen.getByRole("status", { name: ANNOUNCER_LABEL }).textContent).toBe(
    "No unsaved changes",
  );
});

// A SAVE THAT WENT THROUGH LEAVES NOTHING TO ASK ABOUT, nor does one that lands while the
// question stands: it goes by itself, and the next move is free.
// Mutations: keep the question open after the save; hold the guard for as long as the tab is.
test("a save that went through ends the question before leaving", async () => {
  location.hash = "#/company/integrations/pager";
  draw(pagerAnswer());
  const asks = () => !window.dispatchEvent(new Event("beforeunload", { cancelable: true }));
  expect(asks()).toBe(false);
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  expect(asks()).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const save = await screen.findByRole("button", { name: "Save and sync" });
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  location.hash = "#/company/org";
  expect(await screen.findByText("What you changed for Pager isn’t saved.")).toBeTruthy();
  fireEvent.click(save);
  await waitFor(() => expect(screen.queryByText("Leave without saving?")).toBeNull());
  expect(calls.save).toHaveLength(1);
  await waitFor(() => expect(location.hash).toBe("#/company/integrations/pager"));
  expect(asks()).toBe(false);
  location.hash = "";
});

// THE REVIEW IS ONE CARD PER AGENT: the change as labels and values in one
// grid, its turning on said by the tag alone, then the next sync's
// steps as a timeline whose rail keeps the order, each node a glyph rather
// than a number and no lead-in sentence above them. Crewlet's own steps carry
// no mark at all. Mutation: draw the steps as a numbered list again and the
// list is no timeline, its nodes numbers.
test("the review is a card per agent, its change as labels and values, then its steps unnumbered", async () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const steps = await screen.findByRole("list", { name: "What the next sync does at Pager" });
  expect(steps.className).toContain("crewlet-timeline");
  expect(steps.className).toContain("crewlet-timeline--compact");
  expect(steps.className).not.toContain("crewlet-list--numbered");
  expect([...steps.querySelectorAll(".agent-access-step")].map((step) => step.textContent)).toEqual(
    [
      "Create the service account crewlet-qa@agents.crewlet.invalid",
      "Mint an application key, sealed as PAGER_APP_KEY_QA",
    ],
  );
  const nodes = [...steps.querySelectorAll(".crewlet-timeline__node")];
  expect(nodes).toHaveLength(2);
  for (const node of nodes) {
    expect(node.textContent).toBe("");
    expect(node.querySelector("svg")?.getAttribute("class")).toContain("crewlet-glyph");
  }
  expect(within(steps).queryByText("You")).toBeNull();
  const review = screen.getByRole("region", { name: "QA on Pager" });
  expect(review.className).toContain("crewlet-card");
  expect(within(review).getByRole("heading", { name: "QA" })).toBeTruthy();
  expect(within(review).getByText("@qa")).toBeTruthy();
  expect(within(review).getByText("Turned on")).toBeTruthy();
  const change = review.querySelector(".crewlet-change-list")!;
  expect(change.className).not.toContain("crewlet-change-list--inline");
  // TURNED ON IS SAID ONCE, by the tag: no "On Pager: Off to On" row repeats it.
  expect(
    [...change.querySelectorAll(".crewlet-change-list__label")].map((l) => l.textContent),
  ).toEqual(["Access"]);
  expect(screen.queryByText(/the next sync will:/)).toBeNull();
});

// AN AGENT IS DRAWN AS ITSELF: its card wears the face the tab's row wears,
// and its steps take that face's colour. One with no face in the chart draws
// initials and steps in the kit's own ink. Mutation: drop `avatarOf` from the
// review and the character and the hue both go.
test("an agent's card wears its own face, and its steps its own colour", async () => {
  const faces: Record<string, AgentAvatar> = { qa: { character: "hexlet", color: "cyan" } };
  draw(pagerAnswer(), { avatarOf: (handle) => faces[handle] ?? null });
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("switch", { name: "PM on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findAllByRole("list", { name: "What the next sync does at Pager" });
  const qa = screen.getByRole("region", { name: "QA on Pager" });
  const face = qa.querySelector(".crewlet-avatar")!;
  expect(face.className).toContain("crewlet-avatar--character");
  expect(face.className).toContain("crewlet-avatar--hue-cyan");
  expect(within(qa).getByRole("list").className).toContain("crewlet-timeline--hue-cyan");
  const pm = screen.getByRole("region", { name: "PM on Pager" });
  expect(pm.querySelector(".crewlet-avatar")!.className).not.toContain("crewlet-avatar--character");
  expect(pm.querySelector(".crewlet-timeline")?.className ?? "").not.toContain(
    "crewlet-timeline--hued",
  );
});

// SEVERAL AGENTS ARE SEVERAL CARDS, in the tab's order, each saying its change
// in a word. The one turned off carries the danger edge, and each step that
// takes its access away takes the danger node; the revoke that retires a
// replaced key does not. Mutation: drop the rail and the off card reads like
// any other; mark every revoke and the retiring one turns red.
test("several agents are several cards, and the one turned off is drawn as danger", async () => {
  calls.plans = [
    {
      handle: "qa",
      lane: PAGER,
      steps: [
        { op: "create", verb: "create", by: "crewlet", text: "Create the service account" },
        { op: "create", verb: "mint", by: "crewlet", text: "Mint an application key" },
      ],
    },
    {
      handle: "sre",
      lane: PAGER,
      steps: [
        { op: "level", verb: "rerole", by: "crewlet", text: "Change its role" },
        { op: "level", verb: "revoke", by: "crewlet", text: "Delete the key it replaces" },
      ],
    },
    {
      handle: "pm",
      lane: PAGER,
      steps: [
        { op: "disable", verb: "disable", by: "crewlet", text: "Disable the service account" },
        { op: "revoke", verb: "revoke", by: "crewlet", text: "Delete its application key" },
      ],
    },
  ];
  // PM is on here, so the draft turns it off; QA turns on; SRE drops a level.
  const answer = pagerAnswer();
  answer.seats[0]!.lanes[PAGER] = onLane({
    variable: "PAGER_APP_KEY_PM",
    desired: { enabled: true, level: "r-ro" },
  });
  draw(answer);
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("switch", { name: "PM on Pager" }));
  details("SRE");
  pick(screen.getByRole("combobox", { name: "SRE's Pager access" }), /Standard/);
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const dialog = await screen.findByRole("dialog", { name: "Review changes to Pager" });
  await within(dialog).findAllByRole("list", { name: "What the next sync does at Pager" });
  const cards = within(dialog).getAllByRole("region");
  expect(cards.map((c) => c.getAttribute("aria-label"))).toEqual([
    "PM on Pager",
    "QA on Pager",
    "SRE on Pager",
  ]);
  const word = (card: HTMLElement) =>
    card.querySelector(".agent-access-review-change")?.textContent;
  const states = (card: HTMLElement) =>
    [...card.querySelectorAll(".crewlet-timeline__item")].map((i) => i.getAttribute("data-state"));
  const [pm, qa, sre] = cards as [HTMLElement, HTMLElement, HTMLElement];
  expect(word(pm)).toBe("Turned off");
  expect(pm.querySelector(".crewlet-change-list")).toBeNull();
  expect(pm.className).toContain("crewlet-card--rail-danger");
  expect(states(pm)).toEqual(["danger", "danger"]);
  expect(within(pm).getByText(/Crewlet takes away what the agent signs in with/)).toBeTruthy();
  expect(word(qa)).toBe("Turned on");
  expect(qa.className).not.toContain("crewlet-card--rail-danger");
  expect(states(qa)).toEqual(["default", "default"]);
  expect(word(sre)).toBe("Access changed");
  expect(sre.className).not.toContain("crewlet-card--rail-danger");
  expect(states(sre)).toEqual(["default", "default"]);
});

// WHOSE ACCOUNT AN AGENT WORKS WITH is chosen in its box where the company chooses, says what it
// does before it is saved, and goes through the same review as its level.
test("an agent is moved to the company's account in its box, and the review says what that does", async () => {
  const answer = pagerAnswer();
  answer.options = [{ ...answer.options[0]!, identity: "own" }];
  answer.seats[2]!.lanes[PAGER]!.identity = {
    choice: true,
    mode: "own",
    holds: "own",
    said: "Pager sees SRE's own account.",
  };
  draw(answer);
  details("SRE");
  const choice = screen.getByRole("radiogroup", { name: "Whose account SRE works with" });
  expect(screen.getByText("Pager sees SRE's own account.")).toBeTruthy();
  fireEvent.click(within(choice).getByRole("radio", { name: "The company's account" }));
  expect(screen.getByText(/An account of its own is turned off and kept/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const dialog = await screen.findByRole("dialog", { name: "Review changes to Pager" });
  expect(within(dialog).getByText("Account changed")).toBeTruthy();
  expect(within(dialog).getByText(/An account of its own is turned off and kept/)).toBeTruthy();
});

// WHY AN ACCOUNT OF ITS OWN CAN'T BE MADE NOW is said where it would be chosen.
test("an account that can't be made now is not offered, and says why", () => {
  const answer = pagerAnswer();
  answer.options = [
    { ...answer.options[0]!, identity: "company", own_unavailable: "Pager has no seat left." },
  ];
  draw(answer);
  details("SRE");
  const own = screen.getByRole("radio", { name: "Its own account" });
  expect(own.getAttribute("aria-disabled")).toBe("true");
  expect(screen.getByText("Pager has no seat left.")).toBeTruthy();
  fireEvent.click(own);
  expect(screen.queryByRole("button", { name: "Review changes" })).toBeNull();
  expect(screen.getAllByText("The company's account").length).toBeGreaterThan(1);
});

// A VARIABLE A STEP NAMES IS CODE, the name a reader looks up on the Secrets
// screen. Mutation: render the step's text as plain text and the name is
// prose again.
test("a variable a step names is drawn as code", async () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const steps = await screen.findByRole("list", { name: "What the next sync does at Pager" });
  expect(within(steps).getByText("PAGER_APP_KEY_QA").tagName).toBe("CODE");
});

// THE DOCUMENT MOVED SINCE THE TAB READ IT, by a colleague's save or a lapsed
// grant's removal, and a save sent with the tab's older one is refused as stale. The plan names the revision it was drawn from, so
// the tab reads again before Save is offered, keeping the draft, and saves
// against the revision it then read. Mutation: drop the comparison and the
// save goes out with rev-7.
test("a plan drawn from a newer revision reads the tab again before Save is offered", async () => {
  calls.planRevision = "rev-8";
  const { reload, redraw } = draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByText("Create the service account crewlet-qa@agents.crewlet.invalid");
  await waitFor(() => expect(reload).toHaveBeenCalledTimes(1));
  const save = () => screen.getByRole("button", { name: "Save and sync" }) as HTMLButtonElement;
  expect(save().getAttribute("aria-disabled") === "true" || save().disabled).toBe(true);
  redraw({ ...pagerAnswer(), revision: "rev-8" });
  await waitFor(() => expect(calls.plan).toHaveLength(2));
  await waitFor(() =>
    expect(save().getAttribute("aria-disabled") === "true" || save().disabled).toBe(false),
  );
  fireEvent.click(save());
  await waitFor(() => expect(calls.save).toHaveLength(1));
  expect(calls.save[0]).toMatchObject({ ifMatch: "rev-8" });
  expect(calls.plan[1]).toEqual(calls.plan[0]);
  expect(reload).toHaveBeenCalledTimes(1);
  expect(screen.queryByText(/Somebody changed these agents/)).toBeNull();
});

// A LEVEL THE CONNECTION CANNOT GRANT YET is offered, never as a choice that
// would only fail: disabled, with the engine's reason as its second line in
// place of its note. Every other level carries the engine's note.
test("a level a module cannot give is offered disabled, saying why", () => {
  draw(robotsAnswer());
  details("SRE", "Acme Robots");
  fireEvent.click(screen.getByRole("combobox", { name: "SRE's Acme Robots access" }));
  const levels = ["Read", "Operate", "Configure", "Secure"];
  const options = screen.getAllByRole("option");
  expect(options.map((o) => levels.find((l) => o.textContent?.startsWith(l)))).toEqual(levels);
  const option = (name: string) => options.find((o) => o.textContent?.startsWith(name))!;
  const [read, configure, secure] = [option("Read"), option("Configure"), option("Secure")];
  expect(secure.getAttribute("aria-disabled")).toBe("true");
  expect(secure.textContent).toContain(
    "The Secure level is unavailable until the admin key may manage members and shared secrets",
  );
  expect(secure.textContent).not.toContain("Everything Configure does");
  expect(read.textContent).toContain("projects, builds and their logs");
  expect(configure.getAttribute("aria-disabled")).not.toBe("true");
});

test("turning a seat off says in the review what that does at the vendor", async () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "SRE on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  expect(await screen.findByText(/Crewlet takes away what the agent signs in with/)).toBeTruthy();
});

test("a raise to an administration role warns that saving asks to confirm who you are", async () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  // QA turns on at its default role, which the plan does not mark.
  await screen.findByText("Create the service account crewlet-qa@agents.crewlet.invalid");
  expect(screen.queryByText(/Saving asks you to confirm/)).toBeNull();
});

test("where the engine's plan asks for a step-up, the review names who gets administration access", async () => {
  calls.stepUp = true;
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  expect(
    await screen.findByText(
      "QA gets administration access at Pager. Saving asks you to confirm it’s you unless you did recently.",
    ),
  ).toBeTruthy();
});

// THE SAVE SAYS WHO WILL REVIEW WHAT. An agent whose access the draft changes,
// with open work raised under its access now, is named with its count before
// the save, as the tab names it. Mutation: drop the callout and the review says
// nothing of the questions the change makes stale.
test("the review names each agent that will review its open work after the save", async () => {
  calls.reviews = [{ handle: "qa", open: 3, changes: ["Pager: its role is now Read Only."] }];
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  expect(
    await screen.findByText(
      "3 open items from QA were raised under its current access; it will review them after you save.",
    ),
  ).toBeTruthy();
});

test("a plan naming nobody to review says nothing of open work", async () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByText("Create the service account crewlet-qa@agents.crewlet.invalid");
  expect(screen.queryByText("Open work to review")).toBeNull();
});

// A ROW WITH NOTHING TO SAY HAS NOTHING UNDER IT. The message was handed to
// the table as an element, which is never null, so every row drew an empty
// accessory row (11px and a rule) beneath it. Mutation: hand the table the
// element again and the first count goes to three.
test("only a row with something waiting draws a row under it", () => {
  draw(pagerAnswer());
  expect(document.querySelectorAll(".crewlet-data-grid__subrow--accessory")).toHaveLength(0);
  cleanup();
  draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          said: "Pager refused the role change.",
          remedy: "Give that user User Access Manage at Pager, then retry.",
          actor: "you",
          unasked: false,
          step: "rerole",
        },
      },
    }),
  );
  expect(document.querySelectorAll(".crewlet-data-grid__subrow--accessory")).toHaveLength(1);
});

test("a vendor's refusal is said under the row with a retry", () => {
  draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          said: "Pager refused the role change with 403 Forbidden.",
          remedy: "Give that user User Access Manage at Pager, then retry.",
          actor: "you",
          unasked: false,
          step: "rerole",
          action_url: "https://pager.example.com/organization-settings/users",
        },
      },
      status: "refused",
    }),
  );
  expect(screen.getByText("Refused")).toBeTruthy();
  expect(screen.getByText("Pager refused the role change with 403 Forbidden.")).toBeTruthy();
  expect(screen.getByRole("link", { name: /Open Pager/ }).getAttribute("href")).toBe(
    "https://pager.example.com/organization-settings/users",
  );
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(calls.act).toEqual([{ kind: "pager", handle: "sre", lane: PAGER, action: "retry" }]);
});

// A FAULT ON THE WAY IS NO REFUSAL: nobody at the app said no, and nobody is asked for
// anything. Mutation: title it as every failed sync.
test("a sync that Crewlet makes again is not called refused", () => {
  draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          said: "Pager could not be reached.",
          remedy: "Crewlet tries again by itself",
          actor: "crewlet",
          unasked: false,
          step: "observe",
        },
      },
      status: "trying_again",
    }),
  );
  expect(screen.getByText("Trying again")).toBeTruthy();
  expect(screen.getByText("The last sync did not finish")).toBeTruthy();
  expect(screen.queryByText(/refused/i)).toBeNull();
});

// NOBODY AT THE APP WAS ASKED, so nothing there refused and a retry would end the same: the row
// says what to choose. Mutation: title it as the app's refusal, or offer the retry.
test("a sync held by what was chosen says to choose it, with no retry", () => {
  draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          said: "no Pager access is set for this agent",
          remedy: "Choose its access on the integration's Agents tab",
          actor: "you",
          unasked: true,
          step: "grant",
        },
      },
      status: "needs_you",
    }),
  );
  expect(screen.getByText("Needs you")).toBeTruthy();
  expect(screen.getByText("Choose SRE's access at Pager")).toBeTruthy();
  expect(screen.queryByText(/refused/i)).toBeNull();
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

test("a role changed by hand offers restore or keep", () => {
  const base = pagerAnswer().seats[2]!.lanes[PAGER]!;
  draw(
    pagerAnswer({
      observed: { ...base.observed, level: "r-ro", changed_by_hand_at: new Date().toISOString() },
      plan: [{ op: "level", verb: "restore", by: "crewlet", text: "Change the role", drift: true }],
    }),
  );
  expect(screen.getByText(/Pager shows Read Only/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Keep Pager's setting" }));
  // KEEP WRITES THE DOCUMENT, so it states the revision it read.
  expect(calls.act).toEqual([
    { kind: "pager", handle: "sre", lane: PAGER, action: "keep", revision: "rev-7" },
  ]);
});

test("a reader who may not change access gets the reading and no control", () => {
  draw(pagerAnswer(), { held: "Admins change an agent's access." });
  expect((screen.getByRole("switch", { name: "QA on Pager" }) as HTMLInputElement).disabled).toBe(
    true,
  );
  details("SRE");
  expect(screen.queryByRole("button", { name: "Rotate credential" })).toBeNull();
});

test("Harbor's permissions are edited in the vendor's own words, in a dialog", async () => {
  draw(harborAnswer());
  details("QA", "Harbor");
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor permissions" }));
  const dialog = await screen.findByRole("dialog", { name: "QA's Harbor permissions" });
  const contents = within(dialog).getByRole("radiogroup", { name: "QA's Contents permission" });
  fireEvent.click(within(contents).getByRole("radio", { name: "Read and write" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  expect(screen.getByText("Not saved")).toBeTruthy();
});

// A MODULE'S PERMISSIONS ARE THE SAME COLUMN AND DIALOG, by its own name, and one that
// can't be given yet says why and takes no more than the agent has. Mutation: drop
// `closedTo` from the dialog.
test("a module's permissions are edited in the same dialog, and a closed one says why", async () => {
  draw(hubAnswer());
  expect(screen.getByText("2 permissions")).toBeTruthy();
  details("SRE", "Acme Hub");
  fireEvent.click(screen.getByRole("button", { name: "Edit SRE's Acme Hub permissions" }));
  const dialog = await screen.findByRole("dialog", { name: "SRE's Acme Hub permissions" });
  const workflows = within(dialog).getByRole("radiogroup", { name: "SRE's Workflows permission" });
  const write = within(workflows).getByRole("radio", { name: "Read and write" });
  expect(write.hasAttribute("disabled") || write.getAttribute("aria-disabled") === "true").toBe(
    true,
  );
  expect(within(workflows).queryByRole("radio", { name: "Read-only" })).toBeNull();
  expect(dialog.textContent).toContain("Your plan has no workflows: upgrade it");
  const contents = within(dialog).getByRole("radiogroup", { name: "SRE's Contents permission" });
  fireEvent.click(within(contents).getByRole("radio", { name: "Read and write" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  expect(screen.getByText("Not saved")).toBeTruthy();
});

// PERMISSIONS READ AS A VALUE WITH A PENCIL, the dashboard's mark for a value
// that is changed in place, so a reader sees they can be edited; a read-only
// tab draws the count alone. Mutation: drop the pencil, or draw it read-only.
test("an agent's permissions are a count beside a pencil that edits them, and read-only draws neither", () => {
  draw(harborAnswer());
  expect(screen.getByText("6 permissions")).toBeTruthy();
  details("QA", "Harbor");
  const edit = screen.getByRole("button", { name: "Edit QA's Harbor permissions" });
  expect(glyphIn(edit)).toBe(PENCIL);
  fireEvent.keyDown(document.body, { key: "Tab" });
  act(() => edit.focus());
  expect(screen.getByRole("tooltip", { hidden: true }).textContent).toContain(
    "Issues: Read and write",
  );
  act(() => edit.blur());
  expect((edit as HTMLButtonElement).disabled).toBe(false);
  cleanup();
  draw(harborAnswer(), { readOnly: OPERATOR_MANAGED });
  expect(screen.getByText("6 permissions")).toBeTruthy();
  details("QA", "Harbor");
  expect(screen.queryByRole("button", { name: /permissions$/ })).toBeNull();
  const table = screen.getByRole("table", { name: "Agents on Harbor" });
  expect([...table.querySelectorAll("svg")].map((g) => g.innerHTML)).not.toContain(PENCIL);
});

// THE PENCIL IS HELD WHERE THE COUNT'S BUTTON WAS: an agent that has left and
// a tab nobody here may change. An agent that is off holds no access to edit.
test("the permissions pencil is held for an agent that is gone and on a held tab, and absent while off", () => {
  const data = harborAnswer();
  data.seats.push(seat("pm", "PM", { harbor: offLane() }));
  data.seats.push({
    ...seat("ops", "Ops", {
      harbor: onLane({
        variable: "HARBOR_KEY_OPS",
        desired: { enabled: true, permissions: { contents: "read" } },
      }),
    }),
    departed: true,
  });
  draw(data);
  for (const who of ["QA", "PM", "Ops"]) details(who, "Harbor");
  const held = (who: string) =>
    (screen.getByRole("button", { name: `Edit ${who}'s Harbor permissions` }) as HTMLButtonElement)
      .disabled;
  expect(held("QA")).toBe(false);
  expect(screen.queryByRole("button", { name: "Edit PM's Harbor permissions" })).toBeNull();
  expect(held("Ops")).toBe(true);
  cleanup();
  draw(harborAnswer(), { held: "Admins change an agent's access." });
  details("QA", "Harbor");
  expect(held("QA")).toBe(true);
});

// NO AGENT'S ACCESS CHANGES WHILE THE INTEGRATION IS BEING DISCONNECTED, a draft made before it
// included, and the tab says so. What an agent that left has there can still be removed.
// Mutation: drop `leaving` from `locked`, or from the review's reason, and a control works.
test("an integration being disconnected holds every control but an account's removal", () => {
  const shown = harborAnswer();
  shown.seats.push(seat("pm", "PM", { harbor: shown.seats[0]!.lanes.harbor! }), {
    ...seat("ops", "Ops", {
      harbor: { ...offLane(), observed: { exists: true, enabled: false }, status: "departed" },
    }),
    departed: true,
  });
  const { redraw } = draw(shown);
  details("QA", "Harbor");
  const pencil = () => screen.getByRole("button", { name: "Edit QA's Harbor permissions" });
  const toggle = () => screen.getByRole("switch", { name: "QA on Harbor" });
  const review = () => screen.getByRole("button", { name: "Review changes" });
  expect(pencil()).toHaveProperty("disabled", false);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Harbor" }));
  expect(review()).toBeTruthy();

  redraw({ ...shown, disconnecting: true });
  const why = "Crewlet is disconnecting Harbor.";
  expect(screen.getByText(why, { selector: "p" })).toBeTruthy();
  expect(pencil()).toHaveProperty("disabled", true);
  for (const s of screen.getAllByRole("switch")) expect(s).toHaveProperty("disabled", true);
  expect(toggle().closest("[title]")?.getAttribute("title")).toBe(why);
  fireEvent.click(review());
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("button", { name: "Remove account" })).toBeTruthy();
});

test("on an agent's own page, the table is that agent's alone", () => {
  draw(pagerAnswer(), { only: "sre" });
  expect(screen.getByRole("table", { name: "Access on Pager" })).toBeTruthy();
  expect(screen.queryByRole("switch", { name: "QA on Pager" })).toBeNull();
  expect(screen.getByRole("switch", { name: "SRE on Pager" })).toBeTruthy();
});

test("where the operator writes the document, only what writes a revision is hidden", () => {
  const base = pagerAnswer().seats[2]!.lanes[PAGER]!;
  draw(
    pagerAnswer({
      observed: { ...base.observed, level: "r-ro" },
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          step: "rerole",
          said: "Pager refused.",
          remedy: "Retry.",
          actor: "crewlet",
          unasked: false,
        },
      },
    }),
    { readOnly: OPERATOR_MANAGED },
  );
  expect(screen.getByText(OPERATOR_MANAGED)).toBeTruthy();
  expect(screen.queryByRole("switch")).toBeNull();
  expect(screen.queryByRole("combobox")).toBeNull();
  // ACTIONS AT THE VENDOR write no revision, so they stay; Keep would write one.
  expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /^Keep / })).toBeNull();
  details("SRE");
  expect(screen.getByRole("button", { name: "Rotate credential" })).toBeTruthy();
});

// TWO CLOCKS IN THE DETAILS: when a pass last read the vendor (Check now's dry
// run included) and when a sync last applied the setting.
// AT A STATED INSTANT, so the shell's clock and the fixture read one time.
test("an agent's details say when it was checked and when its access was last applied", () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  try {
    const now = Date.parse("2026-11-10T12:00:00Z");
    vi.setSystemTime(now);
    draw(
      pagerAnswer({
        observed_at: new Date(now - 60_000).toISOString(),
        sync: { at: new Date(now - 10 * 60_000).toISOString(), outcome: "ok", steps: [] },
      }),
    );
    details("SRE");
    const list = document.querySelector<HTMLElement>('dl[aria-label="SRE on Pager"]')!;
    expect(within(list).getByText("Sync")).toBeTruthy();
    expect(list.textContent).toContain("Checked 1 minute ago, last applied 10 minutes ago");
  } finally {
    vi.useRealTimers();
  }
});

// THE APP'S PERMISSIONS ARE A CEILING TOKENS ARE NARROWED FROM, so one the
// grant lacks is said under the row, and widening the draft quiets it.
test("a permission the agent's app holds past its grant is said under the row", () => {
  const data = harborAnswer();
  const qa = data.seats[0]!.lanes.harbor!;
  qa.observed.ceiling = { ...qa.observed.ceiling, workflows: "write" };
  draw(data);
  expect(
    screen.getByText("The app also holds Workflows; this agent does not use it."),
  ).toBeTruthy();
});

test("an agent that left the company offers to remove its account", () => {
  const data = pagerAnswer();
  data.seats.push({
    ...seat("ops", "Ops", {
      [PAGER]: {
        ...offLane("r-ro"),
        observed: { exists: true, enabled: false },
        status: "departed",
      },
    }),
    departed: true,
  });
  draw(data);
  expect(screen.getByText("Agent left")).toBeTruthy();
  expect(screen.getByText("Ops left the company")).toBeTruthy();
  expect((screen.getByRole("switch", { name: "Ops on Pager" }) as HTMLInputElement).disabled).toBe(
    true,
  );
  fireEvent.click(screen.getByRole("button", { name: "Remove account" }));
  expect(screen.getByRole("alertdialog", { name: "Remove Ops's Pager account?" })).toBeTruthy();
});

test("an account turned off at the vendor by hand offers Turn back on and Keep off, with no plan", () => {
  // AS THE ENGINE SENDS IT: the seat stays on in the document, the account is
  // off by hand, nothing is planned and no change-by-hand time is set.
  const base = pagerAnswer().seats[2]!.lanes[PAGER]!;
  draw(
    pagerAnswer({
      observed: { ...base.observed, enabled: false, disabled_by: "hand" },
      plan: [],
    }),
  );
  expect(screen.getByText("Turned off at Pager by somebody else")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Turn back on" }));
  expect(calls.act).toEqual([{ kind: "pager", handle: "sre", lane: PAGER, action: "restore" }]);
  expect(screen.getByRole("button", { name: "Keep off" })).toBeTruthy();
});

// A WAIT IS ONE SENTENCE OF WHAT TO DO, and the buttons carry the rest: where,
// and saying it is done. A remedy line restating the buttons is not drawn.
test("a wait says the one thing to do, and links where the engine says", () => {
  draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "waiting",
        steps: [{ op: "create", verb: "create", by: "you", text: "Approve it", done: false }],
        error: {
          step: "create",
          said: "The app is waiting for an owner to approve its install.",
          remedy: "An organization owner approves it under Installed apps.",
          actor: "you",
          unasked: false,
          action_url: "https://example.invalid/approve",
        },
      },
    }),
  );
  expect(screen.getByText("The app is waiting for an owner to approve its install.")).toBeTruthy();
  expect(screen.queryByText("An organization owner approves it under Installed apps.")).toBeNull();
  expect(screen.queryByText("Approve it.")).toBeNull();
  expect(screen.getByRole("button", { name: "Done, check again" })).toBeTruthy();
  expect(screen.getByRole("link", { name: /Open Pager/ }).getAttribute("href")).toBe(
    "https://example.invalid/approve",
  );
});

test("a save refused as stale keeps the draft, reads again and plans again against the new revision", async () => {
  calls.stale = true;
  const { reload, redraw } = draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByText("Create the service account crewlet-qa@agents.crewlet.invalid");
  fireEvent.click(screen.getByRole("button", { name: "Save and sync" }));
  expect(await screen.findByText(/Somebody changed these agents/)).toBeTruthy();
  expect(reload).toHaveBeenCalled();
  expect(screen.getByRole("dialog")).toBeTruthy();
  // The engine now plans from the revision the colleague's save wrote.
  calls.planRevision = "rev-8";
  redraw({ ...pagerAnswer(), revision: "rev-8" });
  await waitFor(() => expect(calls.plan).toHaveLength(2));
  expect(calls.plan[1]).toEqual(calls.plan[0]);
  fireEvent.click(await screen.findByRole("button", { name: "Save and sync" }));
  await waitFor(() => expect(calls.save).toHaveLength(2));
  expect(calls.save[1]).toMatchObject({ ifMatch: "rev-8" });
});

test("a seat action draws the answer it returns rather than reading again", async () => {
  const { reload, onAnswer } = draw(
    pagerAnswer({
      sync: {
        at: new Date().toISOString(),
        outcome: "failed",
        steps: [],
        error: {
          step: "rerole",
          said: "Refused.",
          remedy: "Retry.",
          actor: "crewlet",
          unasked: false,
        },
      },
    }),
  );
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(onAnswer).toHaveBeenCalledTimes(1));
  expect(onAnswer.mock.calls[0]![0]).toMatchObject({ revision: "rev-8" });
  expect(reload).not.toHaveBeenCalled();
});

test("rotating a credential says what it does at the vendor before it runs", async () => {
  draw(pagerAnswer());
  details("SRE");
  fireEvent.click(screen.getByRole("button", { name: "Rotate credential" }));
  const dialog = screen.getByRole("alertdialog", { name: "Rotate SRE's Pager credential?" });
  expect(within(dialog).getByText(/ends the old one/)).toBeTruthy();
  expect(calls.act).toEqual([]);
  fireEvent.click(within(dialog).getByRole("button", { name: "Rotate credential" }));
  await waitFor(() =>
    expect(calls.act).toEqual([{ kind: "pager", handle: "sre", lane: PAGER, action: "rotate" }]),
  );
});

/** SRE's last sync, waiting for somebody to go on the trip of that name. */
const waitsFor = (name: string, label: string) =>
  pagerAnswer({
    sync: {
      at: new Date().toISOString(),
      outcome: "waiting",
      steps: [{ op: "create", verb: "create", by: "crewlet", text: "Make the app", done: false }],
      error: {
        step: "create",
        said: "SRE has no app yet",
        remedy: "",
        actor: "you",
        unasked: false,
        trip: { name, label },
      },
    },
  });

// THE ONE BUTTON IS THE WAY THERE, in the module's words: the agent's own form
// asks nothing of a person whom the engine sends to the app. The page it opens
// is the engine's own, which may be served without TLS.
test("a wait for a trip has the button that begins it, and it opens the page the engine made", async () => {
  const tab = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
  const open = vi.spyOn(window, "open").mockReturnValue(tab as unknown as Window);
  draw(waitsFor("create", "Create app at Pager"), {
    setupFor: () => ({ open: <a href="#form">Edit setup</a>, about: null }),
  });
  expect(screen.getByText("SRE has no app yet.")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "Edit setup" })).toBeNull();
  expect(screen.getByRole("button", { name: "Done, check again" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Create app at Pager" }));
  await waitFor(() => expect(tab.location.href).toBe(calls.leavesFrom));
  expect(tab.opener).toBeNull();
  expect(calls.trip).toEqual([{ kind: "pager", handle: "sre", lane: PAGER, trip: "create" }]);
  open.mockRestore();
});

test("a trip to an address that no page should open is not opened", async () => {
  calls.leavesFrom = "javascript:alert(1)";
  const tab = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
  const open = vi.spyOn(window, "open").mockReturnValue(tab as unknown as Window);
  draw(waitsFor("create", "Create app at Pager"));
  fireEvent.click(screen.getByRole("button", { name: "Create app at Pager" }));
  expect(await screen.findByText("The link was not a web address.")).toBeTruthy();
  expect(tab.location.href).toBe("");
  expect(tab.close).toHaveBeenCalled();
  open.mockRestore();
});

// THE PAGE BEHIND THE LINK IS GOOD FOR ONE TRIP: followed or not, it is no way
// to begin the next one, which the button is.
test("a page the browser would not open is a link until it is followed, and of its own trip alone", async () => {
  const open = vi.spyOn(window, "open").mockReturnValue(null);
  const { redraw } = draw(waitsFor("create", "Create app at Pager"));
  fireEvent.click(screen.getByRole("button", { name: "Create app at Pager" }));
  const link = await screen.findByRole("link", { name: /Open the page/ });
  expect(link.getAttribute("href")).toBe(calls.leavesFrom);
  expect(screen.getByText("Your browser kept the page from opening in a new tab.")).toBeTruthy();

  redraw(waitsFor("install", "Install at Pager"));
  expect(screen.queryByRole("link", { name: /Open the page/ })).toBeNull();
  expect(screen.getByRole("button", { name: "Install at Pager" })).toBeTruthy();

  redraw(waitsFor("create", "Create app at Pager"));
  fireEvent.click(screen.getByRole("link", { name: /Open the page/ }));
  expect(screen.queryByRole("link", { name: /Open the page/ })).toBeNull();
  expect(screen.getByRole("button", { name: "Create app at Pager" })).toBeTruthy();
  open.mockRestore();
});

// THE GRID IS THE PRODUCT'S DATA GRID, as Schedules is: named, with sortable
// Agent and Status heads over a list the client holds whole, and a chevron on
// a row with something to open. Mutation: back on the DataTable, there is no
// `.crewlet-data-grid` and no head sorts.
test("the agents are the product's data grid, sortable by agent and status", () => {
  draw(pagerAnswer());
  const table = screen.getByRole("table", { name: "Agents on Pager" });
  expect(
    table.closest(".crewlet-data-grid") ?? table.querySelector(".crewlet-data-grid__head"),
  ).toBeTruthy();
  const headers = within(table)
    .getAllByRole("columnheader")
    .map((h) => h.textContent ?? "");
  for (const label of ["Agent", "On", "Access", "Status"])
    expect(headers.some((h) => h.includes(label))).toBe(true);
  expect(within(table).getByRole("button", { name: /Agent/ })).toBeTruthy();
  expect(within(table).getByRole("button", { name: /Status/ })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Show SRE's Pager access and details" })).toBeTruthy();
});

// A CREDENTIAL ONLY A PERSON CAN DELETE leaves the row of an agent that is off
// naming the step, with the page it is done on and a check once it is.
test("a credential to delete at the vendor is a wait with its page and a check", () => {
  const answer = cloudAnswer();
  const pm = answer.seats[0]!.lanes.cloud!;
  pm.desired = { enabled: false };
  const page = "https://cloud.example.com/tokens";
  pm.status = "needs_you";
  pm.sync = {
    at: ago(60_000),
    outcome: "waiting",
    steps: [],
    error: {
      step: "revoke",
      said: "Delete crewlet-acme-pm-… in the control panel",
      remedy: "",
      actor: "you",
      unasked: false,
      action_url: page,
    },
  };
  draw(answer);
  expect(screen.getByText("Delete crewlet-acme-pm-… in the control panel.")).toBeTruthy();
  expect(screen.getByRole("link", { name: /Open Acme Cloud/ }).getAttribute("href")).toBe(page);
  expect(screen.getByRole("button", { name: "Done, check again" })).toBeTruthy();
});

// A TURN-ON MOSTLY A PERSON'S is said so step by step in the review: two steps
// tagged You, Crewlet's check last with no tag, and the footer saying what the
// tag means. Mutation: drop the tag and the steps read as Crewlet's.
test("turning an agent on reviews making and pasting its token as a person's steps", async () => {
  calls.plans = [
    {
      handle: "pm",
      lane: "cloud",
      steps: [
        {
          op: "create",
          verb: "create",
          by: "you",
          text: "In the team menu, switch to acme. Then create a personal access token named `crewlet-acme-pm-read` with Custom Scopes for the Read level",
          action_url: "https://cloud.example.com/tokens",
        },
        { op: "create", verb: "mint", by: "you", text: "Paste the token here" },
        {
          op: "create",
          verb: "mint",
          by: "crewlet",
          text: "Check the token and seal it as `CLOUD_TOKEN_PM`",
        },
      ],
    },
  ];
  const data = cloudAnswer();
  data.seats[0]!.lanes.cloud!.desired.scope = [CLOUD_PROD];
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const dialog = await screen.findByRole("dialog", { name: "Review changes to Acme Cloud" });
  const steps = await within(dialog).findAllByRole("listitem");
  const words = (li: HTMLElement) => li.querySelector(".agent-access-step")?.textContent;
  expect(steps.map(words)).toEqual([
    "In the team menu, switch to acme. Then create a personal access token named crewlet-acme-pm-read with Custom Scopes for the Read level" +
      "You",
    "Paste the token here" + "You",
    "Check the token and seal it as CLOUD_TOKEN_PM",
  ]);
  expect(within(steps[0]!).getByText("You").closest(".crewlet-tag")).toBeTruthy();
  expect(within(steps[2]!).getByText("CLOUD_TOKEN_PM").tagName).toBe("CODE");
  expect(within(dialog).getByText("Steps marked You need somebody at Acme Cloud.")).toBeTruthy();
});

test("several old credentials are counted, each with its date, and one is said by itself", () => {
  const neutral = neutralAnswer();
  neutral.seats[1]!.lanes[NEUTRAL_LANE.key]!.observed.retired = [
    { label: "9f3c1a…", since: "2026-11-01T09:30:00Z" },
    { label: "41be07…", since: "2026-11-02T09:30:00Z" },
  ];
  draw(neutral);
  expect(screen.getByText("2 old credentials still work at neutral")).toBeTruthy();
  expect(screen.getByText("9f3c1a…").parentElement!.textContent).toMatch(/^9f3c1a…, created /);
  expect(screen.getByText(/Delete them at neutral\./)).toBeTruthy();
  cleanup();
  const pager = pagerAnswer();
  pager.seats[2]!.lanes[PAGER]!.observed.retired = [{ label: "app-key-old" }];
  draw(pager);
  expect(screen.getByText("An old credential still works at Pager")).toBeTruthy();
  expect(screen.getByText("app-key-old").parentElement!.textContent).toBe("app-key-old");
});

// A SCOPE READS AS ITS CHOICE, NEVER A FIELD: a chip with no remove, or the
// lane's words for none, beside a pencil where entries are chosen and a plus
// where none is. Mutation: draw the inline picker again, or swap the glyphs.
test("an agent's repositories read as chips beside a pencil, or the lane's words beside a plus", () => {
  const data = harborAnswer();
  data.seats.push(
    seat("pm", "PM", {
      harbor: onLane({
        variable: "HARBOR_KEY_PM",
        desired: { enabled: true, permissions: { contents: "read" } },
      }),
    }),
  );
  draw(data);
  // THE CELL SAYS WHAT IS CHOSEN and changes nothing.
  expect(within(cellWith("acme/backend")).queryByRole("button")).toBeNull();
  expect(screen.getByText("All installed repositories")).toBeTruthy();
  details("QA", "Harbor");
  details("PM", "Harbor");
  const edit = screen.getByRole("button", { name: "Edit QA's Harbor repositories" });
  expect(glyphIn(edit)).toBe(PENCIL);
  expect(glyphIn(screen.getByRole("button", { name: "Choose PM's Harbor repositories" }))).toBe(
    PLUS,
  );
  expect(screen.queryByRole("combobox")).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
});

// THE DIALOG TICKS FROM WHAT THE INSTALLATION REACHES, and what it changes
// waits in the unsaved bar for the review like any other change.
test("the repositories dialog lists what the installation reaches, and a choice waits for review", async () => {
  draw(harborAnswer());
  details("QA", "Harbor");
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor repositories" }));
  const dialog = await screen.findByRole("dialog", { name: "QA's Harbor repositories" });
  expect(within(dialog).getAllByRole("checkbox")).toHaveLength(3);
  const box = (name: string) => within(dialog).getByRole("checkbox", { name }) as HTMLInputElement;
  expect(box("acme/backend").checked).toBe(true);
  expect(box("acme/frontend").checked).toBe(false);
  // WHAT IS TICKED IS COUNTED on the choice, and focus starts on it.
  const chosen = within(dialog).getByRole("radio", { name: /^Chosen repositories,\s*1 chosen$/ });
  expect((chosen as HTMLInputElement).checked).toBe(true);
  await waitFor(() => expect(document.activeElement).toBe(chosen));
  // A SHORT LIST IS READ WHOLE, with nothing to search.
  expect(within(dialog).queryByRole("searchbox")).toBeNull();
  fireEvent.click(box("acme/frontend"));
  expect(within(dialog).getByRole("radio", { name: /^Chosen repositories,\s*2 chosen$/ })).toBe(
    chosen,
  );
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.getByText("Not saved")).toBeTruthy();
  // ONE CHIP AND A COUNT that says what it holds and lists the rest.
  fireEvent.click(screen.getAllByRole("button", { name: "+1 more repository" })[0]!);
  const rest = await screen.findByRole("dialog", { name: "1 more repository" });
  expect(within(rest).getByText("acme/frontend")).toBeTruthy();
  fireEvent.keyDown(rest, { key: "Escape" });
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  expect(calls.plan[0]).toMatchObject({
    seats: { qa: { harbor: { scope: ["acme/backend", "acme/frontend"] } } },
  });
});

// ALL INSTALLED REPOSITORIES IS A CHOICE OF ITS OWN, and choosing it clears
// the picks: the row then reads it beside a plus, and the review sends none.
test("choosing all installed repositories clears the picks", async () => {
  draw(harborAnswer());
  details("QA", "Harbor");
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor repositories" }));
  const dialog = await screen.findByRole("dialog", { name: "QA's Harbor repositories" });
  fireEvent.click(within(dialog).getByRole("radio", { name: "All installed repositories" }));
  expect(within(dialog).queryByRole("checkbox")).toBeNull();
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(screen.getAllByText("All installed repositories")).toHaveLength(2);
  const choose = screen.getByRole("button", { name: "Choose QA's Harbor repositories" });
  expect(glyphIn(choose)).toBe(PLUS);
  // OPENED AGAIN, focus starts on the choice that holds, not the one under it.
  fireEvent.click(choose);
  const again = await screen.findByRole("dialog", { name: "QA's Harbor repositories" });
  const all = within(again).getByRole("radio", { name: "All installed repositories" });
  expect((all as HTMLInputElement).checked).toBe(true);
  await waitFor(() => expect(document.activeElement).toBe(all));
  fireEvent.click(within(again).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  expect(calls.plan[0]).toMatchObject({ seats: { qa: { harbor: { scope: [] } } } });
});

// A LONG LIST IS SEARCHED, and a connection that lists its reach offers
// nothing outside it: a name it does not list matches nothing and cannot be
// added. Mutation: offer the add on a closed lane and this goes red.
test("a long repository list is searched, and offers only what the installation reaches", async () => {
  const data = harborAnswer();
  const many = Array.from({ length: 12 }, (_, i) => `example/service-${i + 1}`);
  data.options[0] = { ...data.options[0]!, scope: ["acme/backend", ...many] };
  draw(data);
  details("QA", "Harbor");
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor repositories" }));
  const dialog = await screen.findByRole("dialog", { name: "QA's Harbor repositories" });
  expect(within(dialog).getAllByRole("checkbox")).toHaveLength(13);
  const find = within(dialog).getByRole("searchbox", { name: "Find a repository" });
  await waitFor(() => expect(document.activeElement).toBe(find));
  fireEvent.change(find, { target: { value: "service-1" } });
  expect(within(dialog).getAllByRole("checkbox")).toHaveLength(4);
  fireEvent.change(find, { target: { value: "example/tools" } });
  expect(within(dialog).queryByRole("checkbox")).toBeNull();
  expect(within(dialog).getByText("No repository matches “example/tools”.")).toBeTruthy();
  expect(within(dialog).queryByRole("button", { name: /^Add/ })).toBeNull();
});

// THE CONTROL IS HELD WHERE THE INLINE FIELD WAS: an agent that is gone, and
// a held tab; a read-only tab draws the choice alone, and an off agent none.
test("the repositories control is held for an agent that is gone and on a held tab, and absent read-only or off", () => {
  const data = harborAnswer();
  data.seats.push(seat("pm", "PM", { harbor: offLane() }));
  data.seats.push({
    ...seat("ops", "Ops", {
      harbor: onLane({
        variable: "HARBOR_KEY_OPS",
        desired: {
          enabled: true,
          permissions: { contents: "read" },
          scope: ["acme/mobile-app"],
        },
      }),
    }),
    departed: true,
  });
  draw(data);
  for (const who of ["QA", "PM", "Ops"]) details(who, "Harbor");
  const held = (name: string) =>
    (screen.getByRole("button", { name }) as HTMLButtonElement).disabled;
  expect(held("Edit QA's Harbor repositories")).toBe(false);
  expect(screen.queryByRole("button", { name: "Choose PM's Harbor repositories" })).toBeNull();
  expect(held("Edit Ops's Harbor repositories")).toBe(true);
  cleanup();
  draw(harborAnswer(), { held: "Admins change an agent's access." });
  details("QA", "Harbor");
  expect(held("Edit QA's Harbor repositories")).toBe(true);
  cleanup();
  draw(harborAnswer(), { readOnly: OPERATOR_MANAGED });
  details("QA", "Harbor");
  expect(screen.queryByRole("button", { name: /Harbor repositories$/ })).toBeNull();
});

// WHERE NO ENTRY REACHES NOTHING the empty list is no choice to offer, so the
// dialog is the list alone, named by the lane's word, and says what is needed.
test("a cloud agent's projects are the list alone, with no empty choice", async () => {
  draw(cloudAnswer());
  details("SRE", "Acme Cloud");
  fireEvent.click(screen.getByRole("button", { name: "Edit SRE's Acme Cloud projects" }));
  const dialog = await screen.findByRole("dialog", { name: "SRE's Acme Cloud projects" });
  expect(within(dialog).queryByRole("radio")).toBeNull();
  const list = within(dialog).getByRole("group", { name: "Projects" });
  expect(within(list).getAllByRole("checkbox").length).toBeGreaterThan(0);
});

// A SCOPE ENTRY IS READ BY ITS NAME: where the vendor names an entry apart from
// the identifier stored (a project's ID), the picker labels it by name with the
// identifier beneath, and the review names it too.
test("a scope entry is picked by its name, with its identifier beneath, and the review names it", async () => {
  draw(openCloud());
  expect(cellWith("acme-prod")).toBeTruthy();
  details("SRE", "Acme Cloud");
  fireEvent.click(screen.getByRole("button", { name: "Edit SRE's Acme Cloud projects" }));
  const dialog = await screen.findByRole("dialog", { name: "SRE's Acme Cloud projects" });
  // THE LANE'S OWN WORDS for an empty list and a chosen one.
  expect(within(dialog).getByRole("radio", { name: "No project" })).toBeTruthy();
  expect(within(dialog).getByRole("radio", { name: /^Chosen projects,\s*1 chosen$/ })).toBeTruthy();
  fireEvent.click(
    within(dialog).getByRole("checkbox", { name: "acme-staging", description: CLOUD_STAGING }),
  );
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(within(review).getByText("acme-prod and acme-staging")).toBeTruthy();
});

// AN OFF AGENT HOLDS NO ACCESS, so its Access and Apps cells read a dash, not
// the level and apps it would get once on; turning it on brings both back.
// Mutation: drop `offRow` from either cell and "View" or "Field Notes" is
// back in the off row.
test("an off agent's access and apps read a dash until it is turned on", () => {
  const data = storefrontAnswer();
  const pm = offLane("read");
  pm.desired.scope = ["6763222842"];
  data.seats.push(seat("pm", "PM", { storefront: pm }));
  draw(data);
  const row = screen
    .getByRole("switch", { name: "PM on Acme Storefront" })
    .closest<HTMLElement>('[role="row"]')!;
  expect(within(row).getAllByText("None while off")).toHaveLength(2);
  expect(within(row).queryByText("View")).toBeNull();
  expect(within(row).queryByText("Field Notes")).toBeNull();
  // THE ROW'S DETAILS STILL OPEN (whose account the agent works with is there), by
  // a press on the row, which its own words name, and by its arrow; nothing edits.
  expect(
    within(row)
      .getAllByRole("button")
      .map((b) => b.getAttribute("aria-label")),
  ).toEqual([null, "Show PM's Acme Storefront details"]);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Storefront" }));
  expect(within(row).queryByText("None while off")).toBeNull();
  expect(within(row).getByText("View")).toBeTruthy();
  expect(within(row).getByText("Field Notes")).toBeTruthy();
  details("PM", "Acme Storefront");
  expect(screen.getByRole("combobox", { name: "PM's Acme Storefront access" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Edit PM's Acme Storefront apps" })).toBeTruthy();
});

// WHERE A MODULE LISTS NOTHING YET the chooser is still the kit's list: it says
// why in the engine's words, and an app typed by its ID is chosen by it.
// Mutation: fall back to the bare checkbox list where no names are read, and
// the field to add one is gone.
test("with no app listed yet, the first app is added by its ID", async () => {
  const data = storefrontAnswer();
  const option = data.options[0]!;
  option.scope = [];
  delete option.scope_names;
  delete option.scope_details;
  option.scope_live = false;
  option.scope_unlisted = "Acme Storefront lists no app yet: add one by its ID.";
  data.seats = [seat("pm", "PM", { storefront: offLane("read") })];
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Storefront" }));
  fireEvent.click(screen.getByRole("button", { name: "Choose PM's Acme Storefront apps" }));
  const dialog = await screen.findByRole("dialog", { name: "PM's Acme Storefront apps" });
  expect(
    within(dialog).getByText("Acme Storefront lists no app yet: add one by its ID."),
  ).toBeTruthy();
  expect(within(dialog).queryByText(/0 of 0 chosen/)).toBeNull();
  fireEvent.change(within(dialog).getByRole("textbox", { name: "Add an app yourself" }), {
    target: { value: "6763222842" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));
  const added = within(dialog).getByRole("checkbox", { name: "6763222842" }) as HTMLInputElement;
  expect(added.checked).toBe(true);
  expect(dialog.textContent).not.toContain("Choose at least one app for PM");
});

/** Why a button is held, as whoever reaches it is told. */
function reasonOf(button: HTMLElement): string {
  const id = button.getAttribute("aria-describedby");
  return (id && document.getElementById(id)?.textContent) || "";
}

// AN APP IS CHOSEN BY ITS NAME: the kit's scope list draws each app the
// connection reaches by name, its two identifiers quiet, the chosen ones
// counted, with Choose all; an ID it does not list may still be added, and only
// one of the shape the engine sends is. Mutation: draw the old checkbox list, or
// drop scope_details, and the count, Choose all or the quiet IDs are gone.
test("an app is chosen by its name, its IDs quiet beside it", async () => {
  draw(storefrontAnswer());
  expect(cellWith("Field Notes").querySelector("[title]")?.getAttribute("title")).toBe(
    "Field Notes · 6763222842 · com.example.notes",
  );
  details("Growth", "Acme Storefront");
  fireEvent.click(screen.getByRole("button", { name: "Edit Growth's Acme Storefront apps" }));
  const dialog = await screen.findByRole("dialog", { name: "Growth's Acme Storefront apps" });
  const notes = within(dialog).getByRole("checkbox", { name: "Field Notes" });
  expect((notes as HTMLInputElement).checked).toBe(true);
  expect(within(dialog).getByText("com.example.notes")).toBeTruthy();
  expect(within(dialog).getByText("6763222842")).toBeTruthy();
  expect(within(dialog).getByText("1 of 2 chosen")).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Choose all" }));
  const add = within(dialog).getByRole("textbox", { name: "Add an app yourself" });
  const form = "It has to be an app's Apple ID, which is digits alone.";
  expect(within(dialog).queryByText(form)).toBeNull();
  fireEvent.change(add, { target: { value: "Trail" } });
  expect(within(dialog).getByRole("button", { name: "Add" }).getAttribute("aria-disabled")).toBe(
    "true",
  );
  expect(within(dialog).getByText(form)).toBeTruthy();
  fireEvent.change(add, { target: { value: "987654321" } });
  expect(within(dialog).queryByText(form)).toBeNull();
  fireEvent.click(within(dialog).getByRole("button", { name: "Add" }));
  // ONE THAT IS THERE ALREADY is not asked for again.
  const held = () => within(dialog).getByRole("button", { name: "Add" });
  expect(reasonOf(held())).toBe("Type an app to add it");
  fireEvent.change(add, { target: { value: "987654321" } });
  expect(reasonOf(held())).toBe("It is in the list already");
  fireEvent.change(add, { target: { value: "" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  expect(calls.plan[0]).toMatchObject({
    seats: { growth: { storefront: { scope: ["6763222842", "1234567890", "987654321"] } } },
  });
});

// AN OPEN CONNECTION LISTS NOT ALL IT REACHES (an app installed on every
// repository, a module that lists no projects), so its picker takes a
// typed entry. The tab once keyed its scope on the list alone and never read
// scope_open, so neither drew a picker. Mutation: drop the open branch and
// both go red.
test.each([
  {
    vendor: "Harbor",
    answer: () => {
      const data = harborAnswer();
      data.options[0] = { ...data.options[0]!, scope: undefined, scope_open: true };
      return data;
    },
    who: "QA's Harbor repositories",
    typed: "acme/web",
    sent: { qa: { harbor: { scope: ["acme/backend", "acme/web"] } } },
  },
  {
    vendor: "Depot",
    answer: depotAnswer,
    who: "Dev's Depot projects",
    typed: "acme/infra",
    sent: { dev: { depot: { scope: ["acme/backend", "acme/infra"] } } },
  },
])(
  "an open $vendor connection takes a typed entry",
  async ({ vendor, answer, who, typed, sent }) => {
    draw(answer());
    details(who.slice(0, who.indexOf("'")), vendor);
    fireEvent.click(screen.getByRole("button", { name: `Edit ${who}` }));
    const dialog = await screen.findByRole("dialog", { name: who });
    const find = within(dialog).getByRole("searchbox", { name: /^Find or add a / });
    fireEvent.change(find, { target: { value: typed } });
    fireEvent.click(within(dialog).getByRole("button", { name: `Add “${typed}”` }));
    expect(
      (within(dialog).getByRole("checkbox", { name: typed }) as HTMLInputElement).checked,
    ).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
    expect(screen.getByText("Not saved")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
    await waitFor(() => expect(calls.plan).toHaveLength(1));
    expect(calls.plan[0]).toMatchObject({ seats: sent });
  },
);

// A PICKER WITH NOTHING TO OFFER SAYS WHY in its place: the list could not be
// read, which says nothing about what exists, or it was read and holds none.
test("a scope list that could not be read, or holds nothing, says so in place of a picker", () => {
  const data = harborAnswer();
  data.seats[0]!.lanes.harbor!.desired.scope = [];
  data.options[0] = { ...data.options[0]!, scope: undefined, scope_live: false };
  const { redraw } = draw(data);
  details("QA", "Harbor");
  expect(screen.getByText("Crewlet could not read what Harbor offers")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /QA's Harbor repositories$/ })).toBeNull();
  redraw({ ...data, options: [{ ...data.options[0]!, scope_live: true }] });
  expect(screen.getByText("No repositories to choose from")).toBeTruthy();
});

// A LANE WHERE AN EMPTY SCOPE REACHES NOTHING holds an agent turned on with
// none at the review, and says under its row what to choose.
test("an agent turned on with no scope where none reaches nothing is held at the review", () => {
  const data = harborAnswer();
  data.options[0] = { ...data.options[0]!, scope_required: true };
  data.seats.push(seat("pm", "PM", { harbor: offLane() }));
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Harbor" }));
  expect(
    screen.getByText(
      "Not in any repository yet, so it can reach nothing. Choose its repositories.",
    ),
  ).toBeTruthy();
  const review = screen.getByRole("button", { name: "Review changes" });
  expect(review.getAttribute("aria-disabled")).toBe("true");
  fireEvent.click(review);
  expect(screen.queryByRole("dialog")).toBeNull();
});

// AN AGENT TURNED ON WITH SOMETHING STILL TO CHOOSE opens its row and puts the
// reader on the first of it, and the sentence that holds the review leads back
// there. Mutation: leave the row shut, or draw the reason in the tooltip alone.
test("turning an agent on leads to what is still to be chosen, and the held review leads back", async () => {
  const data = cloudAnswer();
  data.seats.push(seat("ops", "Ops", { cloud: offLane() }));
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  expect(
    screen.getByRole("button", { name: "Hide PM's Acme Cloud access and details" }),
  ).toBeTruthy();
  const choose = screen.getByRole("button", { name: "Choose PM's Acme Cloud projects" });
  await waitFor(() => expect(document.activeElement).toBe(choose));
  // SHUT AGAIN and another agent turned on: the first row that lacks one is led to.
  fireEvent.click(screen.getByRole("button", { name: "Hide PM's Acme Cloud access and details" }));
  fireEvent.click(screen.getByRole("switch", { name: "Ops on Acme Cloud" }));
  fireEvent.click(screen.getByRole("button", { name: /^Choose at least one project for PM/ }));
  await waitFor(() =>
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: "Choose PM's Acme Cloud projects" }),
    ),
  );
});

test("an agent turned on with no level is led to its level", async () => {
  const data = pagerAnswer();
  delete data.seats[1]!.lanes[PAGER]!.desired.level;
  draw(data);
  const toggle = screen.getByRole("switch", { name: "QA on Pager" });
  act(() => toggle.focus());
  fireEvent.click(toggle);
  const level = screen.getByRole("combobox", { name: "QA's Pager access" });
  await waitFor(() => expect(document.activeElement).toBe(level));
  expect(level.getAttribute("aria-expanded")).toBe("false");
});

// NOTHING LEFT TO CHOOSE opens nothing: the reader stays on the switch.
// Mutation: open the row for every agent turned on.
test("an agent turned on with everything chosen keeps its row shut", () => {
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  expect(screen.queryByRole("button", { name: /^Hide / })).toBeNull();
});

// THE ONLY ENTRY THERE IS is taken as a seat is turned on, where an empty scope
// reaches nothing and the list was read just now, so it shows in the review
// like any other change. A seat turned on anywhere else takes nothing.
test("an agent turned on where one entry is all there is takes it", async () => {
  const data = harborAnswer();
  data.options[0] = { ...data.options[0]!, scope: ["acme/backend"], scope_required: true };
  data.seats.push(seat("pm", "PM", { harbor: offLane() }));
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Harbor" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  expect(calls.plan[0]).toMatchObject({
    seats: { pm: { harbor: { enabled: true, scope: ["acme/backend"] } } },
  });
  cleanup();
  calls.plan = [];
  draw({ ...data, options: [{ ...data.options[0]!, scope: ["a/b", "a/c"] }] });
  fireEvent.click(screen.getByRole("switch", { name: "PM on Harbor" }));
  expect(screen.getByRole("button", { name: "Review changes" }).getAttribute("aria-disabled")).toBe(
    "true",
  );
});

/** The cloud module with a lane that takes an agent in no project, so the review opens. */
function openCloud() {
  const data = cloudAnswer();
  data.options = [{ ...data.options[0]!, scope_required: false }];
  return data;
}

/** The cloud module as the engine answers it while the app is silent: no list, and the names it knew last. */
function silentCloud(known = true) {
  const data = openCloud();
  const { levels, scope, scope_names, ...rest } = data.options[0]!;
  data.options = [
    {
      ...rest,
      live: false,
      scope_live: false,
      ...(known ? { unlisted_levels: levels!, scope_names: scope_names! } : {}),
    },
  ];
  return data;
}

// AN APP THAT DOES NOT ANSWER LEAVES NO CELL EMPTY AND NO ID TO READ: an agent's level and what it
// works in have the names they had last, and an id is all there is only where no name ever was. Its
// row says why there is nothing to choose. Mutation: draw a level from the list alone.
test("an agent's access keeps its names while the app is silent", () => {
  draw(silentCloud());
  const row = cellWith("acme-prod").closest<HTMLElement>('[role="row"]')!;
  expect(within(row).getByText("Operate")).toBeTruthy();
  details("SRE", "Acme Cloud");
  const choices = document.querySelector<HTMLElement>(
    'dl[aria-label="What SRE may do on Acme Cloud"]',
  )!;
  expect(within(choices).getByText("Operate")).toBeTruthy();
  expect(within(choices).getByText("Crewlet could not read what Acme Cloud offers")).toBeTruthy();
  expect(within(choices).queryByRole("combobox")).toBeNull();
  cleanup();
  draw(silentCloud(false));
  const bare = screen.getByText("operate").closest<HTMLElement>('[role="row"]')!;
  expect(within(bare).getByTitle(CLOUD_PROD)).toBeTruthy();
});

// WHILE THE APP IS READ, A LEVEL STANDS BY ITS NAME AND THE ROW SAYS "READING", never that it
// could not be read. Mutation: say the words of a read that failed while one runs.
test("an agent's access stands while the app is read", () => {
  draw({ ...silentCloud(), options_pending: true });
  details("SRE", "Acme Cloud");
  const choices = document.querySelector<HTMLElement>(
    'dl[aria-label="What SRE may do on Acme Cloud"]',
  )!;
  expect(within(choices).getByText("Operate")).toBeTruthy();
  expect(within(choices).getByText("Reading what Acme Cloud offers")).toBeTruthy();
  expect(within(choices).queryByText(/could not read/)).toBeNull();
});

// A REVIEW SAYS THE LEVEL AN AGENT IS TURNED ON AT, listed now or not. Mutation: say it only where
// the app lists its levels.
test("a review made while the app is silent names the level", async () => {
  draw(silentCloud());
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(await within(review).findByText("Read")).toBeTruthy();
});

// A REFUSAL ABOUT ONE SEAT'S CONTROL closes the review and is said beside that
// control, which is marked refused and points at the sentence; a change to the
// seat clears it. Mutation: keep it in the review's banner and this goes red.
test("a refusal about one seat's projects closes the review and is said beside that picker", async () => {
  calls.planRefusal = {
    error: "access_not_offered",
    detail: "Choose at least one project for sre: an agent in no project can reach nothing",
    seat: "sre",
    lane: "cloud",
    field: "scope",
  };
  draw(openCloud());
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const said = await screen.findByText(
    "Choose at least one project for sre: an agent in no project can reach nothing.",
  );
  expect(said.getAttribute("role")).toBe("alert");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const edit = screen.getByRole("button", { name: "Edit SRE's Acme Cloud projects" });
  expect(edit.getAttribute("aria-describedby")).toBe(said.id);
  expect(edit.closest("[data-refused]")).toBeTruthy();
  // THE ROW THE REFUSAL IS ABOUT opened with it, so its control is on screen.
  // THE DIALOG SAYS IT TOO, over the list it is about.
  fireEvent.click(edit);
  const dialog = await screen.findByRole("dialog", { name: "SRE's Acme Cloud projects" });
  expect(
    within(dialog).getByText(
      "Choose at least one project for sre: an agent in no project can reach nothing.",
    ),
  ).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("switch", { name: "SRE on Acme Cloud" }));
  expect(screen.queryByText(/Choose at least one project for sre/)).toBeNull();
  expect(document.querySelector("[data-refused]")).toBeNull();
});

// THE BUTTON THAT CHANGES WHAT WAS REFUSED IS MARKED, and no other: a choice made in a dialog has
// no picker in the row to mark. Mutation: mark it whatever was refused, or drop either mark.
test.each([
  ["permissions", "Edit QA's Harbor permissions"],
  ["scope", "Edit QA's Harbor repositories"],
])("a refusal about an agent's %s marks the button that changes them", async (field, name) => {
  const detail = "Harbor doesn't offer that to qa";
  calls.planRefusal = { error: "access_not_offered", detail, seat: "qa", lane: "harbor", field };
  const data = harborAnswer();
  data.seats.push(seat("pm", "PM", { harbor: offLane() }));
  draw(data);
  fireEvent.click(screen.getByRole("switch", { name: "PM on Harbor" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByText(`${detail}.`);
  const marked = [...document.querySelectorAll<HTMLElement>("[data-refused]")];
  expect(marked).toHaveLength(1);
  expect(within(marked[0]!).getByRole("button", { name })).toBeTruthy();
});

// A REFUSAL NAMING NO CONTROL stays in the review, where the save was asked for.
test("a refusal naming no control stays in the review", async () => {
  calls.planRefusal = { error: "access_not_offered", detail: "cloud grants no lane depot" };
  draw(openCloud());
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  expect(await within(review).findByText("Cloud grants no lane depot.")).toBeTruthy();
});

// WHAT CREWLET PUTS IN AN AGENT'S BOX is named in its details, a setting and a
// credential alike, and only where it puts something there.
test("an agent's details name what Crewlet puts in its box, and only where it does", () => {
  const box = {
    env: [
      { name: "GITLAB_HOST", value: "gitlab.example.com" },
      { name: "GITLAB_TOKEN", value: "${GITLAB_TOKEN_SRE}" },
    ],
  };
  draw(cloudAnswer({ box }));
  details("SRE", "Acme Cloud");
  expect(screen.getByText("Set by Crewlet")).toBeTruthy();
  expect(screen.getByText("GITLAB_HOST and GITLAB_TOKEN")).toBeTruthy();
  cleanup();
  draw(cloudAnswer());
  details("SRE", "Acme Cloud");
  expect(screen.queryByText("Set by Crewlet")).toBeNull();
});

// A CREDENTIAL ISSUED AT USE, A TOOL WAITING ON THE VENDOR AND A FILE IN THE
// BOX each read in the details as what they are: the token by how it is
// issued, the wait in the engine's words, and the file beside the variables
// Crewlet sets.
test("an agent's details read an issued token, the engine's wait and the files Crewlet sets", () => {
  draw(neutralAnswer({ tool: "waiting", tool_reason: "the vendor is still applying the grant" }));
  expect(screen.queryByText("Needs you")).toBeNull();
  details("SRE", "neutral");
  const facts = within(document.querySelector<HTMLElement>('dl[aria-label="SRE on neutral"]')!);
  expect(facts.getByText("VENDOR_TOKEN_SRE").parentElement!.textContent).toBe(
    "VENDOR_TOKEN_SRE, issued at use",
  );
  expect(
    facts.getByText("Waiting: the vendor is still applying the grant, Called by Crewlet itself"),
  ).toBeTruthy();
  expect(facts.getByText("VENDOR_TOKEN_FILE and .config/crewlet/token")).toBeTruthy();
});

// A SEAT'S PROJECTS ARE PICKED BY NAME, stored by ID: the picker reads the
// project's name, never its UUID.
test("a cloud seat's projects read by name", () => {
  draw(cloudAnswer());
  const chips = cellWith("acme-prod");
  expect(chips.textContent).not.toContain("11111111");
});

// NO PROJECT REACHES NOTHING: turning a cloud agent on with none holds the
// review, in the engine's words, and says under its row what to choose.
test("a cloud agent turned on with no project is held at the review", () => {
  draw(cloudAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "PM on Acme Cloud" }));
  expect(
    screen.getByText("Not in any project yet, so it can reach nothing. Choose its projects."),
  ).toBeTruthy();
  const review = screen.getByRole("button", { name: "Review changes" });
  expect(review.getAttribute("aria-disabled")).toBe("true");
});

// AN SSH SEAT HAS NO ACCOUNT AND NO KEY: the details name who the servers log,
// the level and Crewlet's own tools. There is nothing to rotate.
test("an SSH seat's details name who the servers log, its level and Crewlet's tools", () => {
  draw(sshAnswer());
  details("SRE", "SSH");
  const facts = within(document.querySelector<HTMLElement>('dl[aria-label="SRE on SSH"]')!);
  expect(facts.getByText("crewlet/sre")).toBeTruthy();
  expect(facts.getByText("Level on its servers")).toBeTruthy();
  expect(facts.getByText("Operate")).toBeTruthy();
  expect(facts.getByText(/ssh_read, ssh_operate and ask_to_operate, built in/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Rotate credential" })).toBeNull();
});

// A SERVER READS BY ITS NAME, and a company with none registered is pointed at
// the docs section that adds one.
test("an SSH seat's server reads by its name, and none added links to adding one", () => {
  const { redraw } = draw(sshAnswer());
  expect(screen.getByText("web-1 (Storefront)")).toBeTruthy();
  const none = sshAnswer({ scope: [], scope_names: {} });
  none.seats[1]!.lanes.ssh!.desired.scope = [];
  details("SRE", "SSH");
  redraw(none);
  // THE OPENED ROW SAYS IT, where its picker would be.
  expect(screen.getAllByText(/No servers are added yet/)).toHaveLength(1);
  const links = screen.getAllByRole("link", { name: /Add a server/ });
  expect(links.length).toBeGreaterThan(0);
  for (const link of links) {
    expect(link.getAttribute("href")).toBe(
      "https://docs.crewlet.com/engine/latest/integrations/ssh/#add-a-server",
    );
  }
});

// AN AGENT THAT IS OFF KEEPS A SERVER THAT IS GONE, which holds it off: its row says so and
// lets a person take it off, and turning it on is held at the review until they do.
// Mutation: draw a scope only for an agent that is on, and there is no way out on the page.
test("a server that is gone is said on an agent that is off, and can be taken off it", async () => {
  const data = sshAnswer();
  data.seats[0]!.lanes.ssh!.desired.scope = ["web-1", "old-1"];
  draw(data);
  details("PM", "SSH");
  const choices = within(
    document.querySelector<HTMLElement>('dl[aria-label="What PM may do on SSH"]')!,
  );
  expect(choices.getByText("old-1 is no longer there")).toBeTruthy();
  expect(choices.queryByRole("combobox")).toBeNull();
  fireEvent.click(screen.getByRole("switch", { name: "PM on SSH" }));
  const held = () =>
    screen
      .getByRole("button", { name: "Review changes", hidden: true })
      .getAttribute("aria-disabled");
  expect(held()).toBe("true");
  expect(
    screen.getByRole("button", { name: /^old-1 is no longer there\. Edit PM's servers/ }),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("switch", { name: "PM on SSH" }));
  fireEvent.click(screen.getByRole("button", { name: "Edit PM's SSH servers" }));
  const dialog = within(await screen.findByRole("dialog"));
  expect(dialog.getByText("No longer there")).toBeTruthy();
  fireEvent.click(dialog.getByRole("checkbox", { name: /old-1/ }));
  expect(screen.queryByText("old-1 is no longer there")).toBeNull();
  expect(screen.getByRole("button", { name: "Edit PM's SSH servers", hidden: true })).toBeTruthy();
  expect(held()).not.toBe("true");
});

// ONE THAT IS OFF WITH ALL OF ITS SERVERS THERE shows none of them.
test("an agent that is off shows no servers while each is there", () => {
  const data = sshAnswer();
  data.seats[0]!.lanes.ssh!.desired.scope = ["web-1"];
  draw(data);
  details("PM", "SSH");
  expect(document.querySelector('dl[aria-label="What PM may do on SSH"]')).toBeNull();
});

// WHAT TURNING A SEAT OFF DOES IS SAID IN THE REVIEW, in its integration's own
// words: SSH has nothing on a server to take away.
test("turning an SSH seat off says its certificates stop at once", async () => {
  draw(sshAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "SRE on SSH" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  expect(
    await screen.findByText(/Crewlet stops signing the agent's certificates at once/),
  ).toBeTruthy();
});

// AN IDLE TABLE DOES NOT RE-RENDER AS THE CLOCK TICKS. It read the clock at
// the top, so every switch and picker was drawn again once a second for times
// printed in one line of an expanded row. Mutation: read `useNow()` in
// AgentsAccess again and the commits count the ticks.
test("an idle access table does not re-render as the clock ticks", async () => {
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval", "Date"] });
  try {
    let commits = 0;
    render(
      <Router>
        <LayerHost>
          <Profiler id="access" onRender={() => commits++}>
            <AgentsAccess
              kind="pager"
              name="Pager"
              data={pagerAnswer()}
              reload={() => {}}
              held={undefined}
              avatarOf={() => null}
            />
          </Profiler>
        </LayerHost>
      </Router>,
    );
    await afterMicrotasks();
    const settled = commits;
    await act(async () => {
      vi.advanceTimersByTime(5_000);
    });
    expect(commits).toBe(settled);
  } finally {
    vi.useRealTimers();
  }
});

/** The integration's page, as the frame publishes it under the assistant. */
const INTEGRATION_PAGE: FramePage = {
  screen: "integration",
  title: "Company › Integrations › Pager",
  path: ["company", "integrations", "pager"],
  params: {},
  query: {},
};

/** Apply a change Ask Crewlet proposed to the page's draft, as an approval does. */
function propose(values: Record<string, unknown>) {
  const context = pageSnapshot()!.context;
  let result: ReturnType<typeof applyPageAction> | undefined;
  act(() => {
    result = applyPageAction({
      correlation_id: "c1",
      action: "draft.set",
      payload: { values },
      source_revision: context.action_revisions!["draft.set"]!,
    });
  });
  return result;
}

// THE TAB'S DRAFT IS ASK CREWLET'S TO READ: every control a field, and the
// row not saved yet first. A read-only tab, or one held for this reader, has
// no draft to tell. Mutation: declare nothing, or declare a held tab's.
test("tells Ask Crewlet the tab's draft, the row not saved yet first, and nothing where it is held", () => {
  setFramePage(INTEGRATION_PAGE);
  draw(pagerAnswer());
  fireEvent.click(screen.getByRole("switch", { name: "QA on Pager" }));
  const context = pageSnapshot()!.context;
  expect(context.draft?.fields.slice(0, 2).map((f) => [f.path, f.value])).toEqual([
    ["agent_2.pager.enabled", "On"],
    ["agent_2.pager.level", "Read Only"],
  ]);
  expect(context.accepts).toContain("draft.set");
  cleanup();
  draw(pagerAnswer(), { readOnly: OPERATOR_MANAGED });
  expect(pageSnapshot()!.context.draft).toBeUndefined();
  cleanup();
  draw(pagerAnswer(), { held: "Admins change an agent's access." });
  expect(pageSnapshot()!.context.draft).toBeUndefined();
});

// A PROPOSAL IS THE DRAFT THE DIALOGS MAKE: Workflows to Read and write and
// acme/frontend added, once through the permissions and repositories dialogs
// and once as a change Ask Crewlet proposes, reach the review as one draft,
// and the change saves nothing by itself. Mutation: land a proposal by any
// other way than the update path the dialogs call, and the two differ.
test("a change Ask Crewlet proposes reaches the review as the dialogs' own change", async () => {
  setFramePage(INTEGRATION_PAGE);
  draw(harborAnswer());
  details("QA", "Harbor");
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor permissions" }));
  let dialog = await screen.findByRole("dialog", { name: "QA's Harbor permissions" });
  const workflows = within(dialog).getByRole("radiogroup", { name: "QA's Workflows permission" });
  fireEvent.click(within(workflows).getByRole("radio", { name: "Read and write" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Edit QA's Harbor repositories" }));
  dialog = await screen.findByRole("dialog", { name: "QA's Harbor repositories" });
  fireEvent.click(within(dialog).getByRole("checkbox", { name: "acme/frontend" }));
  fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(1));
  cleanup();

  draw(harborAnswer());
  expect(
    propose({
      "agent_1.harbor.permission.workflows": "Read and write",
      "agent_1.harbor.scope": ["acme/backend", "acme/frontend"],
    }),
  ).toMatchObject({ outcome: "applied" });
  expect(screen.getByText("Not saved")).toBeTruthy();
  expect(calls.save).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await waitFor(() => expect(calls.plan).toHaveLength(2));
  expect(calls.plan[1]).toEqual(calls.plan[0]);
  expect(calls.plan[0]).toMatchObject({
    seats: {
      qa: {
        harbor: {
          permissions: { workflows: "write" },
          scope: ["acme/backend", "acme/frontend"],
        },
      },
    },
  });
});

// AN AGENT'S OWN PAGE DRAWS A TAB PER INTEGRATION AND DECLARES ONE DRAFT:
// each tab puts its own into the page's, and declares none of its own, so
// Ask Crewlet reads both rather than whichever tab registered last, and a
// change lands in the tab it names. Mutation: let each tab declare its own,
// or gather none, and one integration's fields are gone; let a gathered tab
// declare its own as well, and a read of a newer revision, which moves that
// tab's own declaration and not the page's, puts it in the page's place.
test("an agent's own page tells Ask Crewlet every tab's draft as one", () => {
  setFramePage({ ...INTEGRATION_PAGE, screen: "seat", path: ["company", "org", "seats", "sre"] });
  const parts = new AccessDraftParts();
  function Gathered() {
    useGatheredAccessDraft(parts, "SRE");
    return null;
  }
  const tabFor = (data: AccessAnswer, name: string) => (
    <AgentsAccess
      kind={data.kind}
      name={name}
      data={data}
      reload={() => {}}
      held={undefined}
      avatarOf={() => null}
      only="sre"
    />
  );
  const page = (pager: AccessAnswer) => (
    <Router>
      <LayerHost>
        <AppAnnouncer />
        <AccessDraftPartsContext.Provider value={parts}>
          <Gathered />
          {tabFor(pager, "Pager")}
          {tabFor(robotsAnswer(), "Acme Robots")}
        </AccessDraftPartsContext.Provider>
      </LayerHost>
    </Router>
  );
  const { rerender } = render(page(pagerAnswer()));
  // ONE AGENT, SO ONE PLACE, and each product's key its own integration's.
  const both = [
    "agent_1.pager.enabled",
    "agent_1.pager.level",
    "agent_1.robots.enabled",
    "agent_1.robots.level",
  ];
  expect(pageSnapshot()!.context.draft?.fields.map((f) => f.path)).toEqual(both);
  rerender(page({ ...pagerAnswer(), revision: "rev-8" }));
  expect(pageSnapshot()!.context.draft?.fields.map((f) => f.path)).toEqual(both);
  expect(propose({ "agent_1.robots.level": "Configure" })).toMatchObject({
    outcome: "applied",
  });
  expect(screen.getAllByText("Not saved")).toHaveLength(1);
  expect(
    within(screen.getByRole("table", { name: "Access on Acme Robots" })).getByText("Not saved"),
  ).toBeTruthy();
});

// AN AGENT'S GRANTS SHOW BESIDE ITS LEVEL, each in the vendor's words with
// where it applies, how long and who granted it, and each removable into the
// draft, which the review saves. Mutation: drop the grants column and no tag
// is drawn.
test("an agent's grants show beside its level, and removing one is a change the review saves", async () => {
  draw(robotsGrantsAnswer());
  const tag = screen.getByText("Builds: Edit · web · Permanent");
  expect(tag.closest("[title]")?.getAttribute("title")).toContain(
    "Granted by Ada: a build for the new backend",
  );
  // THE CELL'S TAG IS WORDS; the row's own takes the grant off.
  expect(screen.queryByRole("button", { name: /^Remove SRE/ })).toBeNull();
  details("SRE", "Acme Robots");
  fireEvent.click(screen.getByRole("button", { name: "Remove SRE's grant of Builds: Edit" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByRole("dialog", { name: "Review changes to Acme Robots" });
  expect(calls.plan).toEqual([
    {
      kind: "robots",
      seats: { sre: { robots: { enabled: true, level: "operate", grants: [] } } },
    },
  ]);
});

// A GRANT SPEAKS ITS LANE'S WORDS: on Acme Cloud a grant naming no project is
// the agent's own projects, the picker labels its entries Projects by the names
// the module gives them, and says where none chosen applies. Mutation: word the
// dialog for zones and the the module picker asks for zones.
test("a cloud grant is worded by projects, by name, and its whole reach is the agent's own", async () => {
  draw(cloudGrantsAnswer());
  expect(
    screen.getByText("KubernetesFullAccess · The agent's own projects · Permanent"),
  ).toBeTruthy();
  details("SRE", "Acme Cloud");
  fireEvent.click(screen.getByRole("button", { name: "Add grant" }));
  const dialog = screen.getByRole("dialog", { name: "Add a grant for SRE" });
  fireEvent.click(within(dialog).getByRole("button", { name: "SRE's new Acme Cloud permission" }));
  fireEvent.mouseDown(
    screen.getAllByRole("option").find((o) => o.textContent?.startsWith("KubernetesFullAccess"))!,
  );
  const projects = within(dialog).getByRole("group", { name: "Projects" });
  expect(within(projects).getByText("None chosen is the agent's own projects.")).toBeTruthy();
  expect(within(dialog).queryByText(/zone/i)).toBeNull();
  fireEvent.click(within(projects).getByRole("checkbox", { name: "acme-staging" }));
  fireEvent.change(within(dialog).getByRole("textbox", { name: "Why SRE needs it" }), {
    target: { value: "the staging cluster too" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Add grant" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByRole("dialog", { name: "Review changes to Acme Cloud" });
  const seats = calls.plan[0] as {
    seats: { sre: { cloud: { grants: Record<string, unknown>[] } } };
  };
  expect(seats.seats.sre.cloud.grants[1]).toMatchObject({
    permission: "KubernetesFullAccess",
    scope: ["22222222-2222-4222-8222-222222222222"],
  });
});

// A PERMISSION GRANTED FOR ONE CHANGE IS OFFERED FOR IT ALONE: what else it
// allows, an hour or four and never Permanent, and a held grant's target.
// Mutation: offer GRANT_HOURS for it and Permanent is a choice.
test("a cloud bucket grant is offered for one change, an hour up to four, saying what else it allows", async () => {
  const answer = cloudGrantsAnswer();
  const lane = answer.seats.find((s) => s.handle === "sre")!.lanes.cloud!;
  lane.desired.grants = [
    ...(lane.desired.grants ?? []),
    {
      id: "gcccccccccc",
      permission: "ObjectStorageBucketsWrite",
      expires_at: new Date(Date.now() + 3_600_000).toISOString(),
      granted_by: "Ada",
      granted_at: new Date().toISOString(),
      reason: "make it private",
      request: "abcdefghij",
      target: "user-uploads",
    },
  ];
  draw(answer);
  expect(
    screen.getByText(/^ObjectStorageBucketsWrite · The agent's own projects · for user-uploads · /),
  ).toBeTruthy();
  details("SRE", "Acme Cloud");
  fireEvent.click(screen.getByRole("button", { name: "Add grant" }));
  const dialog = screen.getByRole("dialog", { name: "Add a grant for SRE" });
  fireEvent.click(within(dialog).getByRole("button", { name: "SRE's new Acme Cloud permission" }));
  const bucket = screen
    .getAllByRole("option")
    .find((o) => o.textContent?.startsWith("ObjectStorageBucketsWrite"))!;
  expect(bucket.textContent).toContain("For one change, up to 4 hours");
  fireEvent.mouseDown(bucket);
  const caution = within(dialog).getByText(/lifecycle rules, which can expire and delete objects/);
  expect(caution.textContent).toContain("for at most 4 hours, never permanently");
  expect(caution.textContent).toContain("asks you to sign in again");
  const lengths = within(dialog)
    .getAllByRole("radio")
    .map((r) => r.textContent);
  expect(lengths).toEqual(["1 hour", "4 hours"]);
  expect(within(dialog).getByRole("radio", { name: "1 hour" }).getAttribute("aria-checked")).toBe(
    "true",
  );
  fireEvent.change(within(dialog).getByRole("textbox", { name: "Why SRE needs it" }), {
    target: { value: "close the public listing" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Add grant" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByRole("dialog", { name: "Review changes to Acme Cloud" });
  const seats = calls.plan[0] as {
    seats: { sre: { cloud: { grants: Record<string, unknown>[] } } };
  };
  const added = seats.seats.sre.cloud.grants.at(-1)!;
  expect(added).toMatchObject({
    permission: "ObjectStorageBucketsWrite",
    reason: "close the public listing",
  });
  const hours = (Date.parse(String(added.expires_at)) - Date.now()) / 3_600_000;
  expect(hours).toBeGreaterThan(0.9);
  expect(hours).toBeLessThanOrEqual(1);
});

// ADD GRANT PICKS ONE PERMISSION FROM THE LIVE CATALOGUE, a write marked as
// asking a fresh sign-in and an unavailable one offered disabled with why,
// and drafts it with its projects, how long and why, leaving the id and author
// for the engine to write. Mutation: offer an unavailable entry enabled and
// the case picks a permission the module cannot give.
test("Add grant drafts one permission from the live catalogue with its projects, length and reason", async () => {
  draw(robotsGrantsAnswer());
  details("SRE", "Acme Robots");
  fireEvent.click(screen.getByRole("button", { name: "Add grant" }));
  const dialog = screen.getByRole("dialog", { name: "Add a grant for SRE" });
  fireEvent.click(within(dialog).getByRole("button", { name: "SRE's new Acme Robots permission" }));
  const dns = screen
    .getAllByRole("option")
    .find((o) => o.textContent?.startsWith("members.write"))!;
  expect(dns.getAttribute("aria-disabled")).toBe("true");
  expect(dns.textContent).toContain("The admin key does not hold members.write");
  fireEvent.mouseDown(
    screen.getAllByRole("option").find((o) => o.textContent?.startsWith("Builds: Edit"))!,
  );
  expect(within(dialog).getByText(/asks you to sign in again/)).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("checkbox", { name: "web" }));
  fireEvent.click(within(dialog).getByRole("radio", { name: "1 day" }));
  fireEvent.change(within(dialog).getByRole("textbox", { name: "Why SRE needs it" }), {
    target: { value: "a second build" },
  });
  fireEvent.click(within(dialog).getByRole("button", { name: "Add grant" }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  await screen.findByRole("dialog", { name: "Review changes to Acme Robots" });
  const seats = calls.plan[0] as {
    seats: { sre: { robots: { grants: Record<string, unknown>[] } } };
  };
  const added = seats.seats.sre.robots.grants[1]!;
  expect(added).toMatchObject({
    permission: "builds.write",
    scope: ["web"],
    reason: "a second build",
  });
  expect(added.id).toBeUndefined();
  expect(added.granted_by).toBeUndefined();
  const hours = (Date.parse(String(added.expires_at)) - Date.now()) / 3_600_000;
  expect(hours).toBeGreaterThan(23);
  expect(hours).toBeLessThanOrEqual(24);
});

// AN APP WHERE EVERY AGENT WORKS AS THE COMPANY reads as finished: In sync, a line
// saying whose account the app sees, and nothing to choose. Mutation: draw the
// choice wherever there is an identity, or drop the line, and this fails.
test("a company-only lane reads In sync and says whose account the app sees", () => {
  draw(kioskAnswer());
  expect(cellWith("In sync")).toBeTruthy();
  details("Growth", "Kiosk");
  expect(screen.getByText("Kiosk sees the company's account for every agent.")).toBeTruthy();
  expect(screen.getByText("The company's, held by Crewlet")).toBeTruthy();
  expect(screen.queryByRole("radiogroup", { name: /Whose account/ })).toBeNull();
});

// AN ACCOUNT OF THE AGENT'S OWN THAT ISN'T MADE YET holds no credential, and has no
// name to say one by. Mutation: name the credential after the account whatever it
// holds, and this fails.
test("an agent whose own account isn't made yet has no credential", () => {
  const answer = kioskAnswer();
  const lane = answer.seats[0]!.lanes.kiosk!;
  lane.identity = {
    choice: true,
    mode: "own",
    holds: "none",
    said: "Growth's own account isn't ready at Kiosk, so its calls are refused until it is.",
  };
  draw(answer);
  details("Growth", "Kiosk");
  expect(screen.getByText("Not minted yet")).toBeTruthy();
  expect(screen.queryByText(/held by Crewlet/)).toBeNull();
});

// TWO ACCOUNTS' APPS ARE LISTED UNDER THEIR ACCOUNTS, each by its name.
// Mutation: drop scope_groups from the rows, and they read as one list with no
// account.
test("a module's chooser lists its apps under the account that holds each", async () => {
  draw(storefrontAnswer());
  details("Growth", "Acme Storefront");
  fireEvent.click(screen.getByRole("button", { name: "Edit Growth's Acme Storefront apps" }));
  const dialog = await screen.findByRole("dialog", { name: "Growth's Acme Storefront apps" });
  for (const [account, app] of [
    ["Example Apps", "Field Notes"],
    ["Trail Co", "Trail Maps"],
  ] as const) {
    const group = within(dialog).getByRole("group", { name: account });
    expect(within(group).getByRole("checkbox", { name: app })).toBeTruthy();
  }
});

// ONE AGENT ON THE TAB IS ADDRESSABLE: `seat=` opens that agent's row, marks it
// as the one the reader came for and moves focus to its toggle, and opens no
// sheet. Mutation: drop the arrival, or focus nothing, and this fails.
test("an address naming an agent opens its row, marks it and focuses it", async () => {
  draw(pagerAnswer(), { arrive: agentArrivalOf("sre", null) });
  const toggle = await screen.findByRole("button", { name: "Hide SRE's Pager access and details" });
  await waitFor(() => expect(document.activeElement).toBe(toggle));
  expect(toggle.closest('[role="row"]')?.querySelector('[aria-current="true"]')).toBeTruthy();
  expect(document.querySelector('dl[aria-label="SRE on Pager"]')).toBeTruthy();
  expect(screen.getByRole("button", { name: "Show QA's Pager details" })).toBeTruthy();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.queryByRole("alertdialog")).toBeNull();
});

// `do=` OPENS THE SHEET THE ROW'S OWN CONTROL OPENS, for that agent, on every
// action a link may carry, with the row open behind it. Mutation: open another
// action's sheet, or skip the row, and a case fails.
test.each([
  ["grant", robotsGrantsAnswer, "sre", "SRE", "Acme Robots"],
  ["permissions", harborAnswer, "qa", "QA", "Harbor"],
  ["scope", harborAnswer, "qa", "QA", "Harbor"],
  ["rotate", () => pagerAnswer(), "sre", "SRE", "Pager"],
] as const)(
  "do=%s opens that sheet on the agent's row",
  async (action, answer, handle, name, product) => {
    draw(answer(), { arrive: agentArrivalOf(handle, action) });
    expect(
      await screen.findByRole("button", { name: `Hide ${name}'s ${product} access and details` }),
    ).toBeTruthy();
    const sheet = {
      grant: () => screen.findByRole("dialog", { name: `Add a grant for ${name}` }),
      permissions: () => screen.findByRole("dialog", { name: `${name}'s ${product} permissions` }),
      scope: () => screen.findByRole("dialog", { name: `${name}'s ${product} repositories` }),
      rotate: () =>
        screen.findByRole("alertdialog", { name: `Rotate ${name}'s ${product} credential?` }),
    }[action];
    expect(await sheet()).toBeTruthy();
  },
);

// AN ACTION THE ROW DOES NOT OFFER NOW OPENS THE ROW ALONE: a held tab, a lane
// with no grants, an agent that is off, an unknown action and a removal (which
// no address carries) open no sheet, and a handle no row holds, or one outside
// the seat grammar, lands on the tab as it is. Mutation: open the sheet
// whatever the row offers, or read `do=remove`, and a case fails.
test("an action the row does not offer, a removal and an unknown agent open no sheet", async () => {
  const offQa = pagerAnswer();
  offQa.seats[1]!.lanes[PAGER]!.observed.exists = true;
  for (const [answer, arrive, opened, over] of [
    [
      storefrontAnswer(),
      agentArrivalOf("growth", "scope"),
      "Growth's Acme Storefront",
      { held: "Saving elsewhere" },
    ],
    [pagerAnswer(), agentArrivalOf("sre", "grant"), "SRE's Pager", {}],
    [pagerAnswer(), agentArrivalOf("qa", "rotate"), "QA's Pager", {}],
    [pagerAnswer(), agentArrivalOf("sre", "delete"), "SRE's Pager", {}],
    [offQa, agentArrivalOf("qa", "remove"), "QA's Pager", {}],
  ] as const) {
    draw(answer, { ...over, arrive });
    expect(
      await screen.findByRole("button", { name: new RegExp(`^Hide ${opened} .*details$`) }),
    ).toBeTruthy();
    await afterMicrotasks();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("alertdialog")).toBeNull();
    cleanup();
  }
  expect(agentArrivalOf("qa", "remove")).toEqual({ seat: "qa", action: null });
  expect(agentArrivalOf("SRE!", "scope")).toBeNull();
  expect(agentArrivalOf("site_reliability", "scope")).toBeNull();
  expect(agentArrivalOf("a".repeat(65), null)).toBeNull();
  draw(pagerAnswer(), { arrive: agentArrivalOf("nobody", "rotate") });
  await afterMicrotasks();
  expect(screen.queryByRole("button", { name: /^Hide / })).toBeNull();
  expect(document.querySelector('[aria-current="true"]')).toBeNull();
  expect(screen.queryByRole("alertdialog")).toBeNull();
});
