// AN AGENT'S CHOICES, LAID OUT in its opened row: they are there at every
// width, whatever columns the table had to give up, and a scope's first chip,
// the count of the rest and the control share one line at any name's length.
import { afterEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { screen } from "@testing-library/react";
import { LayerHost } from "@crewlethq/ui";
import "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import type { AccessAnswer } from "~/contract/access.ts";
import { AppAnnouncer } from "~/app/announcer.tsx";
import { SCREEN_SCROLL_ID } from "~/lib/scroller.ts";
import { accessApi } from "~/lib/seatAccess/api.ts";
import { RestError } from "~/protocol/rest.ts";
import { Router } from "~/app/router.tsx";
import { AgentsAccess } from "./AgentsAccess.tsx";
import {
  cloudAnswer,
  cloudGrantsAnswer,
  harborAnswer,
  robotsGrantsAnswer,
  storefrontAnswer,
} from "./fixtures.ts";

// LONGER THAN THE COLUMN at either width, so the chip has to give way: the
// longest name Harbor allows, a 39 character owner and a 100 character
// repository. A shorter one stopped overflowing at 1440px once the grid drew
// its short columns at their content (@crewlethq/ui 0.130.1) and gave this
// one the room, which left the ellipsis this case is about untested there.
const LONG =
  "example-organization-holding-every-repo/" +
  "customer-onboarding-notification-delivery-service-for-enterprise-tenants-in-every-region-and-zone-xy";

function harborWithLongScope(): AccessAnswer {
  const data = harborAnswer();
  data.options[0] = {
    ...data.options[0]!,
    scope: [LONG, "example/backend", "example/frontend"],
  };
  data.seats[0]!.lanes.harbor!.desired.scope = [LONG, "example/backend", "example/frontend"];
  return data;
}

let root: Root | null = null;
let host: HTMLElement | null = null;

afterEach(() => {
  vi.restoreAllMocks();
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

async function mount(width: number, data: AccessAnswer = harborWithLongScope()) {
  await page.viewport(width, 900);
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <Router>
        <LayerHost>
          <AppAnnouncer />
          <AgentsAccess
            kind={data.kind}
            name={
              {
                harbor: "Harbor",
                robots: "Acme Robots",
                cloud: "Acme Cloud",
                storefront: "Acme Storefront",
              }[data.kind] ?? data.kind
            }
            data={data}
            reload={() => {}}
            held={undefined}
            avatarOf={() => null}
          />
        </LayerHost>
      </Router>,
    ),
  );
  await document.fonts.ready;
}

/** Opens an agent's row, its choices among the details. */
async function openRow(who: string) {
  document
    .querySelector<HTMLElement>(`button[aria-label="Show ${who} access and details"]`)!
    .click();
  await laidOut();
}

// THE PANE BESIDE THE LIST OF APPS IS 684px AT A 1280px WINDOW. The table gives
// up columns there, and the controls once went with them: an agent could be
// turned on and given neither its level nor its projects. Mutation: draw a
// choice in the table's cell again and it is gone at this width.
test.each([684, 390])(
  "an agent turned on at %ipx has its level and its projects to choose in its row",
  async (width) => {
    await mount(width, cloudGrantsAnswer());
    document.querySelector<HTMLElement>('[role="switch"]:not(:checked)')!.click();
    await laidOut();
    const table = document.querySelector<HTMLElement>('[role="table"]')!.getBoundingClientRect();
    for (const name of ["PM's Acme Cloud access", "Choose PM's Acme Cloud projects"]) {
      const control = document.querySelector<HTMLElement>(`[aria-label="${name}"]`)!;
      const box = control.getBoundingClientRect();
      expect(box.width).toBeGreaterThan(0);
      expect(box.left).toBeGreaterThanOrEqual(table.left);
      expect(box.right).toBeLessThanOrEqual(table.right + 0.5);
    }
    // THE REASON THE REVIEW IS HELD is on screen, whole and inside the window.
    const lead = document.querySelector<HTMLElement>(".agent-access-lead")!;
    expect(lead.textContent).toContain("Choose at least one project for PM");
    expect(lead.scrollWidth).toBeLessThanOrEqual(lead.clientWidth + 1);
    expect(lead.getBoundingClientRect().right).toBeLessThanOrEqual(width);
  },
);

// AN ENTRY'S ID NEVER STANDS ON ITS NAME. The kit's row keeps the end for a short one and never
// wraps it, so one as long as a UUID goes under the name, before what is already there.
// Mutation: hand every ID to the row's end, and at 390px the UUID covers its name.
test.each([390, 1280])("an entry's name and its ID are both read at %ipx", async (width) => {
  const short = "6763222842";
  const long = "bbbbbbbb-0000-4000-8000-000000000002";
  const both = "aaaaaaaa-0000-4000-8000-000000000001";
  const data = storefrontAnswer();
  data.options[0] = {
    ...data.options[0]!,
    scope: [short, long, both],
    scope_names: { [short]: "Field Notes", [long]: "Backend", [both]: "Shop" },
    scope_details: { [short]: "com.example.notes", [both]: "com.example.shop" },
    scope_groups: {},
  };
  await mount(width, data);
  await openRow("Growth's Acme Storefront");
  document.querySelector<HTMLElement>(`[aria-label="Edit Growth's Acme Storefront apps"]`)!.click();
  await laidOut();
  const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
  const end = dialog.getBoundingClientRect().right;
  const boxOf = (text: string) => {
    const texts = document.createTreeWalker(dialog, NodeFilter.SHOW_TEXT);
    while (texts.nextNode()) {
      if (texts.currentNode.textContent !== text) continue;
      const range = document.createRange();
      range.selectNodeContents(texts.currentNode);
      return range.getBoundingClientRect();
    }
    throw new Error(`the dialog draws no "${text}"`);
  };
  const beside = boxOf(short);
  expect(beside.left).toBeGreaterThan(boxOf("Field Notes").right);
  expect(beside.right).toBeLessThan(end);
  expect(boxOf("com.example.notes").top).toBeGreaterThanOrEqual(boxOf("Field Notes").bottom - 1);
  for (const [name, under] of [
    ["Backend", long],
    ["Shop", `${both} · com.example.shop`],
  ] as const) {
    expect(boxOf(under).top).toBeGreaterThanOrEqual(boxOf(name).bottom - 1);
    expect(boxOf(under).right).toBeLessThan(end);
  }
});

// THE ROW IS PRESSED WHERE ITS LEVEL IS READ, and its switch is the switch's
// alone. What takes a press is whatever is drawn on top there, so it is asked
// of the browser. Mutation: give the grid no `onRowActivate`.
test("a press on an agent's level opens its row, and one on its switch doesn't", async () => {
  await mount(684, cloudGrantsAnswer());
  const press = async (el: Element) => {
    const box = el.getBoundingClientRect();
    const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
    (hit as HTMLElement).click();
    await laidOut();
  };
  const isOpen = () => document.querySelector(`[aria-label^="Hide SRE's Acme Cloud"]`) !== null;
  const cells = [...document.querySelectorAll('[role="cell"][data-label="Access"] span')];
  const level = cells.find((cell) => cell.textContent === "Operate")!;
  await press(level);
  expect(isOpen()).toBe(true);
  await press(level);
  expect(isOpen()).toBe(false);
  const track = document.querySelector('[role="switch"]:checked')!.parentElement!;
  await press(track);
  expect(document.querySelector('[role="switch"]:checked')).toBeNull();
  expect(isOpen()).toBe(false);
});

// THE BAR DOCKS OVER THE FOOT ON A PHONE, and the choice that is led to stood behind
// it: focused, and out of sight.
test("a choice led to on a phone stands clear of the docked bar", async () => {
  await mount(390, cloudGrantsAnswer());
  // The shell's scroller and the page, with room round the list to put a row where it is
  // wanted.
  host!.id = SCREEN_SCROLL_ID;
  host!.className = "agent-access-page";
  host!.style.cssText += "height: 100dvh; overflow-y: auto;";
  const list = host!.querySelector<HTMLElement>(".agent-access")!;
  list.style.marginBlock = "900px";
  const box = (el: Element) => el.getBoundingClientRect();
  const turnOn = document.querySelector<HTMLElement>('[role="switch"]:not(:checked)')!;
  turnOn.click();
  await laidOut();
  const led = document.activeElement!;
  expect(led.closest(".agent-access-choice")).not.toBeNull();
  const bar = document.querySelector<HTMLElement>(".agent-access-bar")!;
  const lead = bar.querySelector<HTMLElement>(".agent-access-lead")!;
  // BEHIND THE BAR, and inside the window. Mutation: take the choices' scroll margin off.
  host!.scrollTop += box(led).top - (box(bar).top + 4);
  expect(box(led).bottom).toBeGreaterThan(box(bar).top);
  expect(box(led).bottom).toBeLessThan(window.innerHeight);
  lead.click();
  await laidOut();
  expect(document.activeElement).toBe(led);
  // WITH ITS AGENT'S NAME OVER IT. Mutation: take the scroll margin at its start off.
  const name = document.querySelector('[aria-label^="Hide PM\'s Acme Cloud"]')!;
  expect(box(name).top).toBeGreaterThanOrEqual(0);
  expect(box(led).bottom).toBeLessThanOrEqual(box(bar).top);
  // THE SENTENCE HAS A LINE OF ITS OWN, over the review and Discard on one.
  // Mutation: keep the actions a box of their own.
  const [review, discard] = ["Review changes", "Discard"].map((words) =>
    [...bar.querySelectorAll("button")].find((b) => b.textContent === words)!,
  );
  expect(Math.abs(box(review!).top - box(discard!).top)).toBeLessThan(4);
  expect(box(lead).bottom).toBeLessThanOrEqual(box(review!).top);
  expect(box(lead).right).toBeLessThanOrEqual(box(bar).right);
  expect(box(lead).height).toBeLessThan(56);
  // THE PAGE'S END COMES CLEAR OF THE BAR. Mutation: take the room at its foot away.
  list.style.marginBlockEnd = "0";
  host!.scrollTop = host!.scrollHeight;
  const table = document.querySelector('[role="table"]')!;
  expect(box(table).bottom).toBeLessThanOrEqual(box(bar).top);
});

// THE LEVEL IS WHAT AGENTS ARE COMPARED BY, so it outlasts every other column
// that may go. Mutation: let it go before the projects or the grants.
test("a table with no room for every column keeps the level", async () => {
  await mount(684, cloudGrantsAnswer());
  const heads = [...document.querySelectorAll<HTMLElement>('[role="columnheader"]')]
    .filter((head) => head.getBoundingClientRect().width > 0)
    .map((head) => head.textContent);
  expect(heads.join(" ")).toContain("Access");
  expect(heads.join(" ")).not.toContain("Grants");
});

test.each([1440, 390])(
  "a long name's chip, the count and the pencil share one line at %ipx",
  async (width) => {
    await mount(width);
    await openRow("QA's Harbor");
    const edit = document.querySelector<HTMLElement>(
      `[aria-label="Edit QA's Harbor repositories"]`,
    )!;
    const line = edit.closest<HTMLElement>(".agent-access-choice")!;
    const chip = line.querySelector<HTMLElement>(`[title="${LONG}"]`)!;
    const count = line.querySelector<HTMLElement>(".crewlet-list-overflow")!;
    expect(count.textContent).toBe("+2 more repositories");
    const table = edit.closest<HTMLElement>('[role="table"]')!.getBoundingClientRect();
    const [c, n, e] = [chip, count, edit].map((el) => el.getBoundingClientRect());
    const middle = (r: DOMRect) => r.top + r.height / 2;
    expect(Math.abs(middle(c!) - middle(e!))).toBeLessThan(4);
    expect(Math.abs(middle(n!) - middle(e!))).toBeLessThan(4);
    expect(c!.right).toBeLessThanOrEqual(n!.left);
    expect(n!.right).toBeLessThanOrEqual(e!.left);
    expect(e!.right).toBeLessThanOrEqual(table.right + 0.5);
    // THE NAME IS CUT IN THE CHIP, and whole in its title.
    const label = chip.lastElementChild as HTMLElement;
    expect(label.scrollWidth).toBeGreaterThan(label.clientWidth);
  },
);

// THE NAME IS WHAT THE CHIP IS FOR, so the count beside it never takes its room: 684px is the
// pane at a 1280px window, where the row's chip was a 14px ring with no name in it. A name with
// room of its own is whole, and one longer than the column is cut, not gone. Mutation: keep the
// name and the count on one line in the row.
test.each(
  [684, 390].flatMap((width) =>
    ["acme/web", LONG].flatMap((name) => [
      { width, name, rest: "there" },
      { width, name, rest: "gone" },
    ]),
  ),
)("at $width px the chip of $name says its name, the rest $rest", async ({ width, name, rest }) => {
  const data = harborAnswer();
  data.options[0] = {
    ...data.options[0]!,
    scope: rest === "gone" ? [name] : [name, "acme/docs"],
  };
  data.seats[0]!.lanes.harbor!.desired.scope = [name, "acme/docs"];
  await mount(width, data);
  await openRow("QA's Harbor");
  const said = [...document.querySelectorAll<HTMLElement>(`[title="${name}"]`)]
    .filter((chip) => chip.getBoundingClientRect().width > 0)
    .map((chip) => ({
      where: chip.closest(".agent-access-choice") ? "the opened row" : "the column",
      cut: chip.lastElementChild!.scrollWidth - chip.lastElementChild!.clientWidth,
      seen: chip.lastElementChild!.clientWidth,
    }));
  expect(said.map((chip) => chip.where)).toContain("the opened row");
  if (width === 684) expect(said.map((chip) => chip.where)).toContain("the column");
  expect(said.filter((chip) => chip.cut > 0 && chip.seen < 64)).toEqual([]);
});

/** The colour a token has, as a browser computes it. */
function colourOf(token: string): string {
  const probe = document.createElement("i");
  probe.style.color = `var(${token})`;
  document.body.append(probe);
  const { color } = getComputedStyle(probe);
  probe.remove();
  return color;
}

// WHAT THE ENGINE REFUSED IS SEEN, in the row and again in the dialog that changes it. The app's
// sheet comes after this screen's, so beside `.t-caption` the words were as grey as a hint, and
// the button that opens the choice looked like every other. Mutation: put `t-caption` back on
// either, or leave the button's ring out.
test.each([684, 390])("a refused choice says why in the error colour at %ipx", async (width) => {
  const why = "Choose at least one project for sre: an agent in no project can reach nothing";
  vi.spyOn(accessApi, "plan").mockRejectedValue(
    new RestError(
      400,
      { error: "access_not_offered", detail: why, seat: "sre", lane: "cloud", field: "scope" },
      null,
      true,
    ),
  );
  const data = cloudAnswer();
  data.options = [{ ...data.options[0]!, scope_required: false }];
  await mount(width, data);
  document.querySelector<HTMLElement>('[role="switch"]:not(:checked)')!.click();
  await laidOut();
  const press = (words: string) =>
    [...document.querySelectorAll("button")].find((b) => b.textContent === words)!.click();
  press("Review changes");
  const said = await screen.findByText(`${why}.`);
  await laidOut();
  const danger = colourOf("--color-feedback-danger-ink");
  expect(danger).not.toBe(colourOf("--color-text-tertiary"));
  expect(getComputedStyle(said).color).toBe(danger);
  const edit = document.querySelector<HTMLElement>(
    `[aria-label="Edit SRE's Acme Cloud projects"]`,
  )!;
  const ring = getComputedStyle(edit.parentElement!);
  expect(ring.outlineStyle).toBe("solid");
  expect(ring.outlineColor).toBe(colourOf("--color-feedback-danger"));
  const [button, ringed] = [edit, edit.parentElement!].map((el) => el.getBoundingClientRect());
  expect([ringed!.width, ringed!.height]).toEqual([button!.width, button!.height]);
  edit.click();
  await laidOut();
  const again = document.querySelector<HTMLElement>('[role="dialog"] [role="alert"]')!;
  expect(again.textContent).toBe(`${why}.`);
  expect(getComputedStyle(again).color).toBe(danger);
  // AT A CAPTION'S SIZE, which the dialog's own text is not.
  const caption = document.createElement("p");
  caption.className = "t-caption";
  again.after(caption);
  expect(getComputedStyle(again).fontSize).toBe(getComputedStyle(caption).fontSize);
  caption.remove();
});

// THE LEVEL PICKER'S LIST IS READ AT A READING WIDTH, not at its cell's. Each
// level is a name over the sentence saying what it grants, and a list as wide
// as a narrow field (about 120px) reads badly: Secure's sentence broke a
// word or two to a line, taller than the window, and scrolled in a small box.
// The screen's own min-width could not lift it, since the app's sheet, the
// design system's among it, is linked after a screen's.
test.each([1440, 390])(
  "the level picker's list is wide enough to read its levels at %ipx, and leaves its field in view",
  async (width) => {
    const data = robotsGrantsAnswer();
    data.seats[1]!.lanes.robots!.desired.level = "secure";
    await mount(width, data);
    await openRow("SRE's Acme Robots");
    const trigger = document.querySelector<HTMLElement>(`[aria-label="SRE's Acme Robots access"]`)!;
    trigger.click();
    await laidOut();
    const panel = document.querySelector<HTMLElement>(".crewlet-select__menu")!;
    const box = panel.getBoundingClientRect();
    const field = trigger.closest<HTMLElement>(".crewlet-select")!.getBoundingClientRect();
    const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize);
    expect(box.width).toBeGreaterThanOrEqual(Math.min(20 * rem, width - 8));
    expect(box.left).toBeGreaterThanOrEqual(0);
    expect(box.right).toBeLessThanOrEqual(width);
    // No level broken a word or two to a line: Secure's 209 characters take
    // a handful of lines, where at the cell's width they took over twenty.
    const notes = [...panel.querySelectorAll<HTMLElement>(".crewlet-select__option-desc")];
    expect(notes.length).toBeGreaterThan(0);
    for (const note of notes) {
      const line = Number.parseFloat(getComputedStyle(note).lineHeight);
      expect(note.getBoundingClientRect().height / line).toBeLessThanOrEqual(6.5);
    }
    // Every level shows before the list scrolls: the kit's cap for a
    // described list holds the four of them with their notes.
    const list = panel.querySelector<HTMLElement>('[role="listbox"]')!;
    expect(list.scrollHeight).toBeLessThanOrEqual(list.clientHeight + 1);
    // The list opens beside its field, never over the answer it shows.
    expect(box.top >= field.bottom || box.bottom <= field.top).toBe(true);
    expect(panel.querySelector('[aria-selected="true"]')?.textContent).toContain("Secure");
  },
);
