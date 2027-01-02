/**
 * THE SERVERS THAT JOIN, LAID OUT: a machine calls itself whatever it likes, in up to 253 letters with
 * no space between them, and the line that one is added with holds the address of the company's
 * dashboard. All of it stays in its place at the width of a page and on a phone, and every button can
 * be pressed.
 */
import { fireEvent, screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import type { NodeJoin } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Fleet } from "./Fleet.tsx";
import { fleetOf } from "./nodeSettingsFixtures.ts";

const MACHINE = `platform-engineering-eu-central-1-production.${"compute-".repeat(20)}internal`;
const ADDRESS = "https://crewlet.platform-engineering.eu-central-1.production.example.com/company";
const AT = "2026-12-24T12:00:00Z";
const UNTIL = "2026-12-25T12:00:00Z";

const made = { by: "ada", by_kind: "human", at: AT, until: UNTIL } as const;
const OPEN: NodeJoin = { ...made, id: "aaaaaaaa", step: "open" };
const ASKED: NodeJoin = {
  ...made,
  id: "bbbbbbbb",
  step: "asked",
  machine: {
    name: MACHINE,
    system: "linux",
    arch: "arm64",
    cores: 192,
    memory: 1536 * 2 ** 30,
    version: "v0.1.1-0.20270101231808-a349db152f86",
  },
  from: "2001:db8:85a3:8d3:1319:8a2e:370:7348",
  asked_at: AT,
  characters: "K7QF-2M9D",
  node: "platform-engineering-eu-central-1-production-compute-compute",
};
const GIVEN: NodeJoin = { ...ASKED, id: "cccccccc", step: "given" };

const WARNING =
  'The company’s settings read "GITHUB_ENTERPRISE_ADMINISTRATION_TOKEN" and "REGISTRY_PASSWORD" from ' +
  "this server’s own environment, which the new one doesn’t have.";

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  const code = `aaaaaaaa-${"x".repeat(26)}`;
  stubEngine(({ method }) =>
    method === "GET"
      ? engineAnswer({}, 404)
      : engineAnswer(
          {
            join: OPEN,
            command: `crewlet join ${ADDRESS} ${code}`,
            address: ADDRESS,
            code,
            warnings: [WARNING],
          },
          201,
        ),
  );
  location.hash = "#/settings/nodes";
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

/** The page of the nodes in the frame's own scroller, `width` wide. What else it asks stays in flight. */
async function mount(width: number) {
  await page.viewport(width, 900);
  const answers = { fleet: fleetOf([], { joins: [OPEN, ASKED, GIVEN] }), viewer: ADMIN_VIEWER };
  host = document.createElement("div");
  host.className = "app";
  host.innerHTML = `<main class="crewlet-app-shell__main" style="display:block;block-size:900px"><div class="crewlet-app-shell__content"></div></main>`;
  document.body.append(host);
  root = createRoot(host.querySelector(".crewlet-app-shell__content")!);
  flushSync(() =>
    root!.render(
      <LayoutClient
        answers={answers}
        ask={(what) => (what in answers ? undefined : new Promise(() => {}))}
        org={{ name: "Acme", roles: [] }}
      >
        <SessionReading>
          <Fleet />
        </SessionReading>
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.textContent).toContain(MACHINE));
  await document.fonts.ready;
  await laidOut();
}

/** What spans more than its box by design: the host of the kit's dialogs, and a row's own press. */
const SPANS = ["div.crewlet-layer-host", "a.crewlet-data-grid__row-link"];

// Mutations: keep a machine's name on one line; give a row's words no more room than they take; let a
// row wrap where its own words don't fit; break the characters that somebody compares over two lines.
test.each([1158, 620, 430, 390, 360])(
  "nothing runs out of the list or out of reach at %ipx",
  async (width) => {
    await mount(width);
    const list = screen.getByRole("list", { name: "New servers" });
    const boxes = [host!.querySelector("main")!, list, ...list.querySelectorAll("li")];
    expect(boxes.flatMap((box) => overflowing(box)).filter((el) => !SPANS.includes(el))).toEqual(
      [],
    );
    for (const name of ["Add a server", "Let it in", "Turn away", "Withdraw", "Forget"]) {
      const button = screen.getByRole("button", { name });
      button.scrollIntoView({ block: "center", inline: "nearest" });
      const { left, right, top, height } = button.getBoundingClientRect();
      for (const x of [left + 3, right - 3]) {
        expect(button.contains(document.elementFromPoint(x, top + height / 2)), name).toBe(true);
      }
    }
    // One under the other: at the rows' end, or where the words begin on a phone.
    const wide = width > 640;
    const edge = (name: string) => {
      const { left, right } = screen.getByRole("button", { name }).getBoundingClientRect();
      return Math.round(wide ? right : left);
    };
    expect(new Set([edge("Withdraw"), edge("Forget")]).size).toBe(1);
    expect(edge(wide ? "Turn away" : "Let it in")).toBe(edge("Forget"));
    expect(screen.getByText(ASKED.characters!).getClientRects()).toHaveLength(1);
  },
);

/** What in `dialog` somebody has to scroll sideways to read: `overflowing` leaves out what scrolls. */
const sideways = (dialog: Element) =>
  [...dialog.querySelectorAll("*")]
    .filter((el) => ["auto", "scroll"].includes(getComputedStyle(el).overflowX))
    .filter((el) => el.scrollWidth > el.clientWidth)
    .map((el) => `${el.tagName.toLowerCase()}.${el.className}`);

test.each([1158, 360])("the line and who asks stay in their dialogs at %ipx", async (width) => {
  await mount(width);
  fireEvent.click(screen.getByRole("button", { name: "Add a server" }));
  fireEvent.click(await screen.findByRole("button", { name: "Get the line" }));
  const line = await screen.findByRole("dialog", { name: "Run this on the new server" });
  await eventually(() => expect(line.textContent).toContain(ADDRESS));
  await laidOut();
  expect(overflowing(line)).toEqual([]);
  expect(sideways(line)).toEqual([]);
  fireEvent.click(screen.getByRole("button", { name: "Done" }));

  fireEvent.click(screen.getByRole("button", { name: "Let it in" }));
  const asks = await screen.findByRole("dialog", { name: `Let ${MACHINE} in?` });
  await laidOut();
  expect(overflowing(asks)).toEqual([]);
  expect(sideways(asks)).toEqual([]);
});
