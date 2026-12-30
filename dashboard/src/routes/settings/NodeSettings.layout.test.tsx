/**
 * A NODE'S SETTINGS, LAID OUT: a value as long as an address or a list gets stays in its row, and
 * every control can be pressed, at the width of a page and on a phone, in the review as on the page.
 * The changes not made yet are at hand wherever the page is scrolled to, and cover none of its rows.
 */
import { fireEvent, screen, within } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { NodeSettingsScreen } from "./NodeSettings.tsx";
import { core1, fleetOf, lastChange, NODE, nodeEngine, taken } from "./nodeSettingsFixtures.ts";

const ADDRESS = "https://crewlet.platform-engineering.eu-central-1.example.com/operations";
const VARIABLE = "${CREWLET_PLATFORM_ENGINEERING_EXTERNAL_ADDRESS}";

const SAYS = core1({
  file: "/srv/platform-engineering/crewlet/production/eu-central-1/crewlet.yaml",
  change: lastChange({
    settings: ["api.external_url", "api.auth.tokens", "node.labels", "stream.store_max_bytes"],
    state: "trying",
    needs_keeping: true,
    keep_by: "2026-12-24T12:20:00Z",
  }),
});
SAYS.settings = { ...SAYS.settings, api: { external_url: VARIABLE } };
SAYS.effective = SAYS.effective.map((s) =>
  s.path === "api.external_url"
    ? { ...s, value: ADDRESS }
    : s.path === "node.labels"
      ? { ...s, value: Object.fromEntries("abcdefgh".split("").map((k) => [`zone-${k}`, ADDRESS])) }
      : s,
);

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  location.hash = `#/settings/nodes/${NODE}/settings`;
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

/** The page in the frame it stands in, whose one scroller is as high as the window. */
async function mount(width: number) {
  await page.viewport(width, 900);
  nodeEngine(
    () => SAYS,
    [
      200,
      taken({
        moves: [
          { path: "node.max_concurrent", class: "open", person: false, before: 4, after: 8 },
          {
            path: "api.external_url",
            class: "person",
            person: true,
            before: ADDRESS,
            after: `${ADDRESS}/v2`,
          },
        ],
        needs_keeping: true,
      }),
    ],
  );
  host = document.createElement("div");
  host.className = "app";
  host.innerHTML = `<main class="crewlet-app-shell__main" style="display:block;block-size:900px"><div class="crewlet-app-shell__content"></div></main>`;
  document.body.append(host);
  root = createRoot(host.querySelector(".crewlet-app-shell__content")!);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ fleet: fleetOf() }} org={{ name: "Acme", roles: [] }}>
        <NodeSettingsScreen id={NODE} />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.textContent).toContain("Turns at once"));
  await document.fonts.ready;
  await laidOut();
}

/** The page's one scroller, which clips what runs past it. */
const scroller = () => host!.querySelector("main")!;

/** The kit's empty host of its dialogs, which spans the window with the scrollbar's gutter. */
const LAYERS = "div.crewlet-layer-host";

/** What runs out of the page, and what runs out of its own column in a row. */
const runsOut = () =>
  [scroller(), ...host!.querySelectorAll('[role="cell"]')]
    .flatMap((box) => overflowing(box))
    .filter((what) => what !== LAYERS);

/** Whether a press at either end of `control` reaches it: it is in view, with nothing over it. */
function reached(control: HTMLElement): boolean {
  const { left, right, top, height } = control.getBoundingClientRect();
  return [left + 3, right - 3].every((x) =>
    control.contains(document.elementFromPoint(x, top + height / 2)),
  );
}

/** The controls at the rows' ends that a person can't press, however they scroll. */
function unreachable(): string[] {
  const names = ["Change ", "Undo ", "How to "].map(
    (name) => `[role="row"] [aria-label^="${name}"]`,
  );
  const controls = [...host!.querySelectorAll<HTMLElement>(names.join())];
  expect(controls.length).toBeGreaterThan(8);
  return controls.flatMap((control) => {
    control.scrollIntoView({ block: "center", inline: "nearest" });
    return reached(control) ? [] : [control.getAttribute("aria-label")!];
  });
}

// Mutations: keep a value or a variable's name on one line (`.setting-value`); let the bar of the
// changes stand after the last card alone, or over the last one's end (`.node-settings-changes`),
// or say more than a phone has room for.
test.each([1158, 390])("nothing runs out of its row or out of reach at %ipx", async (width) => {
  await mount(width);
  expect(runsOut()).toEqual([]);
  const pencil = screen.getByRole("button", { name: "Change Turns at once" });
  // A panel goes with its button out of view.
  pencil.scrollIntoView({ block: "center" });
  fireEvent.click(pencil);
  await laidOut();
  const panel = await screen.findByRole("dialog", { name: "Turns at once" });
  fireEvent.change(within(panel).getByRole("spinbutton"), { target: { value: "8" } });
  fireEvent.click(within(panel).getByRole("button", { name: "Add change" }));
  await laidOut();
  scroller().scrollTop = 0;
  expect(scroller().scrollHeight).toBeGreaterThan(scroller().clientHeight + 100);
  expect(reached(screen.getByRole("button", { name: "Review changes" }))).toBe(true);
  expect(unreachable()).toEqual([]);
  expect(runsOut()).toEqual([]);
  scroller().scrollTop = scroller().scrollHeight;
  const last = [...host!.querySelectorAll('[role="row"]')].at(-1)!;
  const bar = screen.getByRole("toolbar", { name: "Changes not made yet" });
  expect(last.getBoundingClientRect().bottom).toBeLessThanOrEqual(bar.getBoundingClientRect().top);

  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  const review = await screen.findByRole("dialog");
  await eventually(() => expect(review.textContent).toContain(`${ADDRESS}/v2`));
  await laidOut();
  expect(overflowing(review)).toEqual([]);
});
