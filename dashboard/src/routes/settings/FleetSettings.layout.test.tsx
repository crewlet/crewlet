/**
 * WHAT ALL NODES HAVE ONE VALUE OF, LAID OUT: what a setting waits for is a sentence of the engine's,
 * with names in it as long as somebody gave them, and stays in its row beside a control that can be
 * pressed, at the width of a page and on a phone.
 */
import { fireEvent, screen, within } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { ellipsed, InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { Fleet } from "./Fleet.tsx";
import { allNodes, changed, COPIES, fleetEngine } from "./fleetSettingsFixtures.ts";
import { fleetOf } from "./nodeSettingsFixtures.ts";

const SERVER = "platform-engineering-eu-central-1-production-data-3";
const WAITS = `\`CREWLET_ARTIFACTDATA_LOG\` waits for ${SERVER}, which has room for 1.2 GiB and would need 9.6 GiB`;

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  location.hash = "#/settings/nodes?view=settings";
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

async function mount(width: number) {
  await page.viewport(width, 900);
  const since = "2026-12-24T12:00:00Z";
  fleetEngine(
    () => allNodes({ [COPIES]: { is: 1, done: 4, met: false, since, waits: WAITS } }),
    [200, changed({ warnings: [{ path: COPIES, message: WAITS, introduced: true }] })],
  );
  const fleet = fleetOf();
  fleet.nodes[0]!.id = SERVER;
  fleet.nodes[0]!.alarms = [
    { kind: "fleet_setting_not_set", title: "A setting isn’t set", person: WAITS, since },
  ];
  host = document.createElement("div");
  host.className = "app";
  host.innerHTML = `<main class="crewlet-app-shell__main" style="display:block;block-size:900px"><div class="crewlet-app-shell__content"></div></main>`;
  document.body.append(host);
  root = createRoot(host.querySelector(".crewlet-app-shell__content")!);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ fleet }} org={{ name: "Acme", roles: [] }}>
        <Fleet />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.textContent).toContain("Copies of every stream"));
  await eventually(() => expect(host!.textContent).toContain("A setting isn’t set"));
  await document.fonts.ready;
  await laidOut();
}

/** The kit's empty host of its dialogs, which spans the window with the scrollbar's gutter. */
const LAYERS = "div.crewlet-layer-host";

// Mutation: keep a value's words on one line (`.setting-value`).
test.each([1158, 390])("nothing runs out of its row or out of reach at %ipx", async (width) => {
  await mount(width);
  const boxes = [
    host!.querySelector("main")!,
    ...host!.querySelectorAll('[role="cell"], .alarm-row'),
  ];
  expect(boxes.flatMap((box) => overflowing(box)).filter((what) => what !== LAYERS)).toEqual([]);
  for (const pencil of screen.getAllByRole("button", { name: /^Change / })) {
    pencil.scrollIntoView({ block: "center", inline: "nearest" });
    const { left, right, top, height } = pencil.getBoundingClientRect();
    for (const x of [left + 3, right - 3]) {
      expect(pencil.contains(document.elementFromPoint(x, top + height / 2))).toBe(true);
    }
  }
  const pencil = screen.getByRole("button", { name: "Change Copies of every stream" });
  pencil.scrollIntoView({ block: "center" });
  fireEvent.click(pencil);
  const panel = await screen.findByRole("dialog", { name: "Copies of every stream" });
  fireEvent.change(within(panel).getByRole("spinbutton"), { target: { value: "5" } });
  fireEvent.click(within(panel).getByRole("button", { name: "Review change" }));
  const review = await screen.findByRole("dialog", { name: "Change this for all nodes?" });
  await eventually(() => expect(review.textContent).toContain("1.2 GiB"));
  await laidOut();
  expect(overflowing(review)).toEqual([]);
});

// Mutations: have the two stores stand side by side however little room there is; cut the words on how
// the nodes sign in to one line.
test.each([1158, 390])("the form on where the files are kept fits at %ipx", async (width) => {
  await mount(width);
  const pencil = screen.getByRole("button", { name: "Change Where files are kept" });
  pencil.scrollIntoView({ block: "center" });
  fireEvent.click(pencil);
  const form = await screen.findByRole("dialog", { name: "Where files are kept" });
  fireEvent.click(within(form).getByRole("radio", { name: "In an S3 bucket" }));
  fireEvent.click(within(form).getByRole("button", { name: /^Other S3 stores/ }));
  fireEvent.click(within(form).getByRole("button", { name: "Review change" }));
  await within(form).findByText("Say which bucket.");
  await laidOut();
  expect(overflowing(form)).toEqual([]);
  expect(ellipsed(within(form).getByRole("region", { name: "How the nodes sign in" }))).toBe(false);
  const cards = within(form)
    .getAllByRole("radio")
    .map((radio) => radio.closest("label")!.getBoundingClientRect().top);
  expect(cards[0] === cards[1]).toBe(width > 390);
});
