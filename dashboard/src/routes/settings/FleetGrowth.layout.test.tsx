/**
 * THE COMPANY'S DATA ON ITS WAY ONTO THREE SERVERS, LAID OUT: a node's id is whatever somebody called it,
 * 64 letters with no space between them, and the card, the word on how far it is and both dialogs hold
 * three of those. All of it stays in its place at the width of a page and on a phone, and every button
 * can be pressed.
 */
import { fireEvent, screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import type { FleetGrowth } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import type { FleetNode } from "~/protocol/index.ts";
import { InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Fleet } from "./Fleet.tsx";
import { fleetOf } from "./nodeSettingsFixtures.ts";

const long = (head: string) => `${head}-production-${"compute-".repeat(8)}`.slice(0, 64);
const [KEEPER, B, C, D] = ["core", "agents-b", "agents-c", "agents-d"].map(long) as [
  string,
  string,
  string,
  string,
];
const AT = "2027-01-02T12:00:00Z";

const node = (id: string) =>
  ({
    id,
    broker: id === KEEPER ? "member" : "leaf",
    roles: id === KEEPER ? ["data", "ingress", "seats", "workers"] : ["seats"],
    seats: 1,
    in_flight: 0,
    config_epoch: 3,
  }) as FleetNode;

const SERVERS = [KEEPER, B, C].map((id) => ({ node: id, address: "2001:db8:85a3:8d3:1319:8a2e:370:7348" }));
const WHY =
  `${C} doesn’t reach ${B} at port 6222: dial tcp [2001:db8:85a3:8d3:1319:8a2e:370:7348]:6222: ` +
  "connect: no route to host.";

const GROWTH: FleetGrowth = {
  id: "0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a01",
  keeper: KEEPER,
  servers: SERVERS,
  port: 6222,
  now: false,
  by: "ada",
  by_kind: "human",
  at: AT,
  step: "preparing",
  since: AT,
  waits: `${B} finishes its agents’ work and ${C} gets ready`,
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  stubEngine(({ path }) =>
    path.startsWith("/fleet/growth")
      ? engineAnswer(
          {
            ready: false,
            whys: [WHY],
            warnings: [],
            servers: SERVERS,
            port: 6222,
            bytes: 2 ** 31,
            still_seconds: 220,
          },
          200,
        )
      : engineAnswer({}, 404),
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
async function mount(width: number, others: string[], growth: FleetGrowth | null = null) {
  await page.viewport(width, 900);
  const nodes = [KEEPER, ...others].map(node);
  const answers = {
    fleet: fleetOf([], { nodes, growth, this_node: KEEPER }),
    viewer: ADMIN_VIEWER,
  };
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
  await eventually(() => expect(host!.textContent).toContain(KEEPER));
  await document.fonts.ready;
  await laidOut();
}

/** Each button named so is where a finger finds it, at both of its ends. */
function pressable(name: string) {
  const button = screen.getByRole("button", { name });
  button.scrollIntoView({ block: "center", inline: "nearest" });
  const { left, right, top, height } = button.getBoundingClientRect();
  for (const x of [left + 3, right - 3]) {
    expect(button.contains(document.elementFromPoint(x, top + height / 2)), name).toBe(true);
  }
}

const WIDTHS = [1158, 620, 430, 390, 360];

// Mutation: keep the button beside the card's title on one line that the two don't fit.
test.each(WIDTHS)("who has the data stays in its card at %ipx", async (width) => {
  await mount(width, [B, C]);
  const card = screen.getByText(/has it alone/).closest(".crewlet-card")!;
  expect(overflowing(card)).toEqual([]);
  pressable("Keep it on three servers");
});

// Mutation: keep a node's id on one line.
test.each(WIDTHS)("how far it is stays in its place at %ipx", async (width) => {
  await mount(width, [B, C], GROWTH);
  const said = screen.getByText(/get ready first/).closest('[role="status"]')!;
  expect(overflowing(said)).toEqual([]);
  pressable("Call it off");
});

/** What holds a dialog's words, and cuts off what is wider than itself. */
const within = (dialog: Element) => dialog.querySelector(".crewlet-modal__body")!;

test.each([1158, 360])("what is in the way stays in its dialog at %ipx", async (width) => {
  await mount(width, [B, C, D]);
  fireEvent.click(screen.getByRole("button", { name: "Keep it on three servers" }));
  const which = await screen.findByRole("dialog", { name: "Which two servers?" });
  await laidOut();
  expect(overflowing(within(which))).toEqual([]);
  for (const id of [B, C]) fireEvent.click(screen.getByRole("checkbox", { name: id }));
  fireEvent.click(screen.getByRole("button", { name: "Next" }));
  const asks = await screen.findByRole("dialog", { name: /^Keep the company’s data on/ });
  await eventually(() => expect(asks.textContent).toContain("no route to host"));
  await laidOut();
  expect(overflowing(within(asks))).toEqual([]);
  pressable("Look again");
});
