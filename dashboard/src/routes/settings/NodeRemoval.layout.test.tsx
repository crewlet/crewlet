/**
 * A NODE THAT SOMEBODY REMOVED, LAID OUT: its header has a button for each order it still takes, the
 * note under it one more, what its removal waits for is a sentence of the engine's with names in it as
 * long as somebody gave them, and a dialog says what a removal comes to. All of it stays in its place,
 * where it can be pressed, at the width of a page, in the rail and on a phone.
 */
import type { ReactNode } from "react";
import { fireEvent, screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import type { NodeRemoval } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { ADMIN_VIEWER } from "~/test/viewer.ts";
import { Fleet, NodePeek } from "./Fleet.tsx";
import { fleetOf } from "./nodeSettingsFixtures.ts";

const SITE = "platform-engineering-eu-central-1-production";
const SERVER = `${SITE}-data-3`;
const WAITS =
  `CREWLET_ARTIFACTDATA_LOG can't leave it yet: ${SITE}-data-1 may store 1.2 GiB, and one more copy ` +
  "would leave less than a tenth of that free: give it a larger volume, or more " +
  "`stream.store_max_bytes` where that is set, and restart it";

const REMOVAL: NodeRemoval = {
  node: SERVER,
  step: "moving",
  by: "ada",
  by_kind: "human",
  at: "2026-12-24T12:00:00Z",
  now: false,
  without_roles: false,
  without_copies: false,
  stays_out: false,
  copies: 3,
  since: "2026-12-24T12:00:00Z",
  waits: WAITS,
};

/** What a check of its removal warns of, each a sentence of the engine's. */
const WARNINGS = [
  `It has to wait for something first: ${WAITS}.`,
  `No other node that takes work can run ${SITE}-reviewer and ${SITE}-releaser: give them another placement first, or another node what they need, or they stop with this one.`,
];

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  stubEngine(({ method }) =>
    method === "GET"
      ? engineAnswer({}, 404)
      : engineAnswer(
          { removal: REMOVAL, again: false, runs: true, bytes: 3 * 2 ** 30, warnings: WARNINGS },
          200,
        ),
  );
  location.hash = `#/settings/nodes/${SERVER}`;
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

/**
 * `ui` in the frame's own scroller, `width` wide, over a fleet with these removals. What else its
 * screens ask stays in flight.
 */
async function mount(ui: ReactNode, width: number, removals: NodeRemoval[]) {
  await page.viewport(width, 900);
  const fleet = fleetOf([], { removals });
  fleet.nodes[0]!.id = SERVER;
  const answers = { fleet, viewer: ADMIN_VIEWER };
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
        <SessionReading>{ui}</SessionReading>
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.textContent).toContain(removals.length > 0 ? WAITS : SERVER));
  await document.fonts.ready;
  await laidOut();
}

/** What spans more than its box by design: the host of the kit's dialogs, and a row's own press. */
const SPANS = ["div.crewlet-layer-host", "a.crewlet-data-grid__row-link"];

// Mutation: keep a removal's words on one line, on the page (`RemovalNote`) or in the list.
test.each([
  ["its page", 1158, <Fleet node={SERVER} />],
  ["its page", 390, <Fleet node={SERVER} />],
  ["its page", 360, <Fleet node={SERVER} />],
  ["the rail", 420, <NodePeek id={SERVER} />],
  ["the list", 1158, <Fleet />],
  ["the list", 390, <Fleet />],
])("nothing runs out of %s or out of reach at %ipx", async (what, width, ui) => {
  await mount(ui, width, [REMOVAL]);
  const boxes = [host!.querySelector("main")!, ...host!.querySelectorAll('[role="cell"]')];
  expect(boxes.flatMap((box) => overflowing(box)).filter((el) => !SPANS.includes(el))).toEqual([]);
  if (what === "the list") return;
  for (const name of ["Restart", "Drain", "Stop", "Have it back", "Remove"]) {
    const button = screen.getByRole("button", { name });
    button.scrollIntoView({ block: "center", inline: "nearest" });
    const { left, right, top, height } = button.getBoundingClientRect();
    for (const x of [left + 3, right - 3]) {
      expect(button.contains(document.elementFromPoint(x, top + height / 2)), name).toBe(true);
    }
  }
});

test.each([1158, 390])("what a removal comes to stays in its dialog at %ipx", async (width) => {
  await mount(<Fleet node={SERVER} />, width, []);
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));
  const dialog = await screen.findByRole("alertdialog", { name: `Remove ${SERVER}?` });
  await eventually(() => expect(dialog.textContent).toContain("they stop with this one"));
  await laidOut();
  expect(overflowing(dialog)).toEqual([]);
});
