/**
 * A LOOK INSIDE A NODE, LAID OUT: a program, a function and a line as long as they get stay in
 * their rows, and what a row opens stays in the page, at the width of a page and on a phone.
 */
import { fireEvent, screen } from "@testing-library/react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { InertWebSocket, LayoutClient, overflowing } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { Fleet } from "./Fleet.tsx";
import { LOG, lookedInto, NOW, PROFILE, PROGRAMS } from "./nodeLooksFixtures.ts";
import { fleetOf, NODE } from "./nodeSettingsFixtures.ts";

const ADDRESS = "https://crewlet.platform-engineering.eu-central-1.example.com/operations";
const PACKAGE = "github.com/example/platform-engineering/internal/accept-encoding/v2";
const FUNCTION =
  "(*Index[go.shape.string,github.com/example/platform/internal/words.Posting]).load";

const SAYS = {
  log: {
    ...LOG,
    lines: LOG.lines.map((line) => ({
      ...line,
      name: `${line.name}_after_the_broker_was_reached_again`,
      error: line.error && `Post "${ADDRESS}": ${"the other end hung up. ".repeat(8)}`,
      said: `address=${ADDRESS}/${"segment-".repeat(20)}`,
    })),
    names: LOG.names.map((n) => ({ ...n, name: `${n.name}_after_the_broker_was_reached_again` })),
  },
  programs: {
    ...PROGRAMS,
    programs: PROGRAMS.programs.map((p) => ({
      ...p,
      name: `${p.name}-of-platform-engineering`.slice(0, 32),
      user: p.user && "platform-engineering-automation",
      check: p.check && "integration-tests-on-the-oldest-supported-release",
      read_bytes_per_second: 123_456_789,
      written_bytes_per_second: 123_456_789,
      waiting_for_disk: 3,
    })),
  },
  profile: {
    ...PROFILE,
    busy: PROFILE.busy.map((b) => ({
      ...b,
      of: b.of && PACKAGE,
      path: ["tracker.(*Applier).run", "…", `search.${FUNCTION}`],
      in: `${PACKAGE}.${FUNCTION}`,
    })),
  },
};

/** Each tab with the row that it opens, and what it opens to. */
const TABS = [
  ["log", /^Show the whole of/],
  ["log&by=names", null],
  ["programs", null],
  ["engine", /^Show the way to/],
] as const;

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: NOW });
  vi.stubGlobal("WebSocket", InertWebSocket);
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  vi.useRealTimers();
  location.hash = "";
});

/** One tab of the page in the frame it stands in, whose one scroller is as high as the window. */
async function mount(width: number, tab: string) {
  await page.viewport(width, 900);
  lookedInto(SAYS);
  location.hash = `#/settings/nodes/${NODE}?tab=${tab}`;
  host = document.createElement("div");
  host.className = "app";
  host.innerHTML = `<main class="crewlet-app-shell__main" style="display:block;block-size:900px"><div class="crewlet-app-shell__content"></div></main>`;
  document.body.append(host);
  root = createRoot(host.querySelector(".crewlet-app-shell__content")!);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ fleet: fleetOf() }} org={{ name: "Acme", roles: [] }}>
        <Fleet node={NODE} />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.querySelector('[role="table"]')).not.toBeNull());
  await document.fonts.ready;
  await laidOut();
}

/** What spans more than its box by design: the host of the kit's dialogs, and a row's own press. */
const SPANS = [
  "div.crewlet-layer-host",
  "a.crewlet-data-grid__row-link",
  "button.crewlet-data-grid__row-link",
];

/** What runs out of the page, and what runs out of its own column in a row. */
const runsOut = () =>
  [host!.querySelector("main")!, ...host!.querySelectorAll('[role="cell"]')]
    .flatMap((box) => overflowing(box))
    .filter((what) => !SPANS.includes(what));

for (const width of [1158, 390]) {
  for (const [tab, opens] of TABS) {
    test(`nothing runs out of ${tab} at ${String(width)}px`, async () => {
      await mount(width, tab);
      expect(runsOut()).toEqual([]);
      if (!opens) return;
      fireEvent.click(screen.getAllByRole("button", { name: opens })[0]!);
      await laidOut();
      expect(screen.getAllByRole("button", { name: /^Hide the/ })).toHaveLength(1);
      expect(runsOut()).toEqual([]);
    });
  }
}
