/**
 * A LINK'S WORDS NAME ITS PLACE, AND WHOEVER DRAWS IT SAYS THE VERB ONCE.
 *
 * The engine names every place its link table opens and says no verb
 * (`internal/assistant/cards`, TestALinkNamesItsPlaceAndSaysNoVerb). Each
 * place the drawer draws a link says its own: a plan step's button, the open
 * in app card beside its Open here, and a list read's way to its screen. Every
 * link of the engine's table, as its golden file renders it, is drawn through
 * each of them here. A plan step's button once read "Open Open App Store
 * Connect's agents".
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { AssistantCardEvent, AssistantPlanCard } from "~/contract/assistant.ts";

const { call } = vi.hoisted(() => ({ call: vi.fn() }));
vi.mock("~/protocol/assistant.ts", async (importOriginal) => ({
  ...(await importOriginal<typeof import("~/protocol/assistant.ts")>()),
  call,
}));

const { Router } = await import("~/app/router.tsx");
const { CardBlock } = await import("./blocks.tsx");
const { Answer } = await import("./reads.tsx");

type Link = NonNullable<AssistantPlanCard["steps"][number]["open"]>;

afterEach(() => {
  cleanup();
  call.mockReset();
  location.hash = "";
});

const LINKS = JSON.parse(
  readFileSync(
    join(process.cwd(), "..", "internal", "assistant", "cards", "testdata", "links.json"),
    "utf8",
  ),
) as Link[];

/** A verb a link's own words would repeat beside the drawer's. */
const VERB = /^(open|show|view|see|go|set up|add|edit|rotate|remove|grant|choose)\b/i;

const on = {
  approve: vi.fn(),
  decline: vi.fn(),
  prepareAgain: vi.fn(),
  openHere: vi.fn(),
  ask: vi.fn(),
  undo: vi.fn(),
};

const event = (card: AssistantCardEvent["card"], id = "c1"): AssistantCardEvent => ({
  card_id: id,
  message_id: "m",
  card,
});

/** A goal plan whose next step is taken on `link`'s screen. */
const planOn = (link: Link): AssistantPlanCard => ({
  plan_id: "0193a5c0-0000-7000-8000-00000000a0ff",
  source: "goal",
  title: "Give Site Reliability Engineer its App Store Connect key",
  from: "Composed by Ask Crewlet",
  revision: 1,
  stopped: false,
  steps: [
    {
      reopenable: false,
      id: "there",
      title: "Set up its App Store Connect identity",
      where: "Crewlet",
      kind: "crewlet",
      state: "next",
      text: "Make its key at App Store Connect and hand it in on the sheet.",
      open: link,
      added: 1,
    },
  ],
});

const drawCard = (card: AssistantCardEvent["card"]) =>
  render(
    <Router>
      <CardBlock event={event(card)} local={undefined} on={on} opened={false} />
    </Router>,
  );

test("the engine's table holds the agent links and names every place without a verb", () => {
  expect(LINKS.length).toBeGreaterThan(40);
  expect(LINKS.map((l) => l.screen)).toEqual(
    expect.arrayContaining(["integration-agent", "integration-agent-action"]),
  );
  for (const link of LINKS) expect(link.label, link.screen).not.toMatch(VERB);
});

// A PLAN STEP'S BUTTON SAYS OPEN ONCE, then the place, for every screen.
// Mutation: put "Open " back on an engine title, or draw the label after a
// verb it already holds, and this fails.
test("a plan step's button says Open once, then the place its link names", () => {
  call.mockImplementation(() => new Promise(() => {}));
  for (const link of [
    ...LINKS,
    {
      label: "Site Reliability Engineer's App Store Connect identity",
      screen: "integration-agent-action",
      href: "#/company/integrations/app_store_connect?do=identity&seat=sre&tab=agents",
    },
  ]) {
    drawCard({ type: "plan", plan: planOn(link) });
    const button = screen.getByRole("button", { name: `Open ${link.label}` });
    expect(button.textContent, link.screen).toBe(`Open ${link.label}`);
    expect(document.body.textContent).not.toMatch(/\bOpen (Open|Show)\b/);
    cleanup();
  }
});

// A LONG PLACE NAME WRAPS WITHIN THE STEP rather than running past the card:
// an agent's sheet is named by the agent and the integration. Mutation: drop
// the button's wrap, and this fails.
test("a plan step's Open wraps a long place name within its card", () => {
  call.mockImplementation(() => new Promise(() => {}));
  const label = "Site Reliability Engineer's App Store Connect identity";
  drawCard({
    type: "plan",
    plan: planOn({
      label,
      screen: "integration-agent-action",
      href: "#/company/integrations/app_store_connect?do=identity&seat=sre&tab=agents",
    }),
  });
  const button = screen.getByRole("button", { name: `Open ${label}` });
  expect(button.classList.contains("crewlet-btn--wrap")).toBe(true);
});

// THE OPEN IN APP CARD IS TITLED BY THE PLACE, beside its own Open here.
test("an open in app card is titled by the place, beside its own Open here", () => {
  for (const link of LINKS) {
    drawCard({ type: "open_in_app", open_in_app: { link, permitted: true, asked: false } });
    expect(screen.getAllByText(link.label).length, link.screen).toBeGreaterThan(0);
    expect(document.body.textContent).not.toMatch(/\bOpen (Open|Show)\b/);
    cleanup();
  }
});

// A LIST READ OPENS IN ITS SCREEN, NAMED: "Open in" once, then the place.
test("a list read's way to its screen says Open in once, then the place", () => {
  let ways = 0;
  for (const link of LINKS) {
    const table = event({
      type: "table",
      table: {
        title: "Rows",
        columns: [{ key: "k", label: "Key", type: "label" }],
        rows: [["a"]],
        row_count: 1,
        truncated: false,
        as_of: "2026-12-01T09:00:00Z",
        open: link,
      },
    });
    render(
      <Router>
        <Answer
          text=""
          dimmed={false}
          cards={[table]}
          card={(e) => (
            <CardBlock key={e.card_id} event={e} local={undefined} on={on} opened={false} />
          )}
          on={on}
        />
      </Router>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Rows (1)" }));
    const dialog = screen.getByRole("dialog", { name: "Rows" });
    expect(within(dialog).queryByText(/Open in (Open|Show)\b/), link.screen).toBeNull();
    const way = within(dialog).queryByRole("link", { name: `Open in ${link.label}` });
    if (way) ways++;
    cleanup();
  }
  expect(ways).toBeGreaterThan(40);
});

// AN ITEM OF A LIST IS NAMED ON ITS ROW, so its way there says Open alone and
// names the place to a screen reader.
test("a list item's way to its page says Open, naming the place to a screen reader", () => {
  let ways = 0;
  for (const link of LINKS) {
    const list = event({
      type: "entity",
      entity: {
        id: "list",
        title: "Items",
        items: [{ id: "one", label: "The one item", open: link }],
      },
    });
    render(
      <Router>
        <Answer
          text=""
          dimmed={false}
          cards={[list]}
          card={(e) => (
            <CardBlock key={e.card_id} event={e} local={undefined} on={on} opened={false} />
          )}
          on={on}
        />
      </Router>,
    );
    fireEvent.click(screen.getAllByRole("button")[0]!);
    const way = screen.queryByRole("link", { name: `Open ${link.label}` });
    if (way) {
      ways++;
      expect(way.textContent).toBe("Open");
    }
    cleanup();
  }
  expect(ways).toBeGreaterThan(40);
});
