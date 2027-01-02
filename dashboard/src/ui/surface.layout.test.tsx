/**
 * THE SHARED PARTS, LAID OUT: a row's and a card's link is the whole of it, what stands at a row's
 * end is pressed on its own, and a name of any length stays inside, on a page and on a phone.
 */
import { CardGrid, SettingsTable } from "@crewlethq/ui";
import { screen, within } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { Router } from "~/app/router.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { overflowing } from "~/test/layout.tsx";
import { Column, Part, Row, RowList, SetRow, SubjectCard } from "./surface.tsx";

const LONG = "The move of every team to the new deploys, with what each of them has to do first";
/** With no place to break it at, as a variable's name has none. */
const ONE_WORD = "CREWLET_PLATFORM_ENGINEERING_EU_CENTRAL_1_PRODUCTION_DEPLOYMENTS";

let root: Root;
let host: HTMLElement;

beforeEach(() => {
  host = document.createElement("div");
  // The name a page's own column has, which the parts measure themselves by.
  host.style.container = "page / inline-size";
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  flushSync(() => root.unmount());
  host.remove();
});

async function mount(width: number) {
  await page.viewport(width, 900);
  flushSync(() =>
    root.render(
      <Router>
        <Column>
          <Part title="Waiting" end={<a href="#/all">All of them</a>}>
            <RowList label="Waiting">
              <Row
                face={<i>A</i>}
                name={LONG}
                waits="Waits for your answer"
                when={new Date()}
                href="#/first"
                end={<button type="button">Answer</button>}
              />
              <Row name={ONE_WORD} quiet={ONE_WORD} mark end="Reads the logs" href="#/second" />
            </RowList>
          </Part>
          <CardGrid as="ul">
            <li>
              <SubjectCard name={LONG} code="PLATFORM" quiet={`${LONG}. ${LONG}`} href="#/card">
                <p>
                  <button type="button">Open</button>
                </p>
              </SubjectCard>
            </li>
            <li>
              <SubjectCard name="Short" code="SHORT" quiet="Words" href="#/short">
                <p>
                  <button type="button">Open</button>
                </p>
              </SubjectCard>
            </li>
          </CardGrid>
        </Column>
      </Router>,
    ),
  );
  await laidOut();
}

const at = (x: number, y: number) => document.elementFromPoint(x, y)?.closest("a, button");
const boxes = (selector: string) => [...host.querySelectorAll<HTMLElement>(selector)];

// Mutations: take `position: relative` off the row or `z-index` off the button at its end, or lift
// the whole end, words too.
test.each([1168, 390])("a press anywhere on a subject opens it at %ipx", async (width) => {
  await mount(width);
  for (const box of boxes(".surface-row, .surface-card")) {
    const { left, right, top, bottom } = box.getBoundingClientRect();
    const link = box.querySelector(".surface-link");
    for (const [x, y] of [
      [left + 24, top + 4],
      [right - 24, bottom - 4],
    ] as const) {
      expect(at(x, y), box.textContent ?? "").toBe(link);
    }
    const end = box.querySelector(".surface-end:not(:has(button))")?.getBoundingClientRect();
    if (end) expect(at(end.left + end.width / 2, end.top + end.height / 2)).toBe(link);
    for (const button of box.querySelectorAll("button")) {
      const b = button.getBoundingClientRect();
      expect(at(b.left + b.width / 2, b.top + b.height / 2)).toBe(button);
    }
  }
});

// Mutation: take `overflow-wrap` off the words.
test.each([1168, 390, 320])("names of any length stay inside at %ipx", async (width) => {
  await mount(width);
  expect(overflowing(host)).toEqual([]);
});

test("a page read down is centred at one width, and no wider on a wide window", async () => {
  await mount(1920);
  const column = boxes(".surface-column")[0]!.getBoundingClientRect();
  expect(column.width).toBe(1168);
  const outer = host.getBoundingClientRect();
  expect(column.left - outer.left).toBeCloseTo(outer.right - column.right, 0);
});

// Mutation: let the name or the quiet words wrap, or shrink the key.
test.each([1168, 390])(
  "a card cuts its name and words to a line, never its key, at %ipx",
  async (width) => {
    await mount(width);
    const [long, short] = boxes(".surface-card");
    const high = (card: HTMLElement) =>
      card.querySelector(".surface-words")!.getBoundingClientRect().height;
    expect(high(long!)).toBe(high(short!));
    const key = long!.querySelector(".key-mark")!;
    expect(key.scrollWidth).toBeLessThanOrEqual(key.clientWidth);
    expect(key.getBoundingClientRect().right).toBeLessThanOrEqual(
      long!.getBoundingClientRect().right,
    );
    expect(long!.textContent).toContain(LONG + " PLATFORM" + LONG);
  },
);

// THE LINK COVERS THE WORDS, so what a pointer finds there is the card's. Mutations: put the title on
// the words; or give a card one whose lines are whole.
test("a card says the whole of a line it cut, and nothing where both are whole", async () => {
  await mount(1168);
  const [long, short] = boxes(".surface-card");
  const pointed = async (card: HTMLElement) => {
    await userEvent.hover(card);
    await laidOut();
    const { left, top } = card.getBoundingClientRect();
    return document
      .elementFromPoint(left + 40, top + 30)
      ?.closest("[title]")
      ?.getAttribute("title");
  };
  expect(await pointed(long!)).toBe(`${LONG}\n${LONG}. ${LONG}`);
  expect(await pointed(short!)).toBeUndefined();
});

test("a card is as tall as its row", async () => {
  await mount(1168);
  const [first, second] = boxes(".surface-card").map((c) => c.getBoundingClientRect());
  expect(second!.top).toBe(first!.top);
  expect(second!.height).toBe(first!.height);
});

// Mutation: leave the row the kit's columns, the second as wide as the source.
test("a held setting's reason has most of its row on a phone, whatever the source", async () => {
  await page.viewport(390, 900);
  flushSync(() =>
    root.render(
      <Router>
        <SettingsTable aria-label="Limits">
          <SetRow
            label="Log level"
            value="debug"
            from="The command line of this node (-log-level)"
            held={LONG}
            control={<button type="button">Change</button>}
          />
        </SettingsTable>
      </Router>,
    ),
  );
  await laidOut();
  const row = screen.getByRole("row", { name: /^Log level/ });
  const reason = within(row).getByText(LONG).getBoundingClientRect();
  const control = within(row).getByRole("button").getBoundingClientRect();
  expect(reason.width).toBeGreaterThan(row.getBoundingClientRect().width / 2);
  expect(reason.right).toBeLessThanOrEqual(control.left);
  expect(overflowing(host)).toEqual([]);
});
