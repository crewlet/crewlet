/**
 * WHO USED A SEAT'S BROWSER, LAID OUT on its turn's trace, on a phone and a
 * laptop: the longest the record carries (a 500-character note, a 200-character
 * title and a site's 253-character host, none with a break in it), a note in
 * two directions, where its launch's lane puts its marks, and what is never
 * broken over two lines. What it says is `holds.test.tsx`'s.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import type { EventRecord } from "~/protocol/index.ts";
import {
  InertWebSocket,
  LayoutClient,
  ellipsed,
  glyphs,
  overflowing,
  sidewaysScrollers,
} from "~/test/layout.tsx";
import { eventually } from "~/test/settle.ts";
import { displayOrigin } from "../browser/address.ts";
import { TurnScreen } from "../Turn.tsx";

const TURN = "turn-1";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";

const at = (time: string) => `2026-12-05T${time}Z`;

function event(type: string, time: string, payload: Record<string, unknown>): EventRecord {
  return {
    id: `${type}-${time}`,
    type,
    timestamp: at(time),
    source: "SRE",
    actor: "SRE",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: TURN, ...payload },
  };
}

/** Sites with hyphens to break at wherever a line ends. */
const SITES = ["sign-in", "cost-and-usage", "audit-log", "sub-accounts", "support-desk"].map(
  (name) => `https://${name}.vendor-console.example`,
);
const LONG_HOST = [59, 63, 63, 57].map((n) => "a".repeat(n)).join(".") + ".example";
const LONG_TITLE = "W".repeat(200);
const LONG_NOTE = "W".repeat(500);
const MIXED_NOTE = "החשבונית נמצאת תחת Billing.\nPlease download it before 17:00.";

/** A person's hold of the launch's browser, whole, its note the one given. */
const held = (note: string) =>
  event("agent_turn_browser_held", "14:09:12", {
    launch_id: LAUNCH,
    epoch: 3,
    person: "jane",
    from: at("14:05:03"),
    to: at("14:09:12"),
    ended_by: "handed_back",
    result: "done",
    note,
    armed_at: at("14:05:11"),
    agent_held_off: false,
    box_report: true,
    model_refused: 2,
    cut: true,
    origins: [...SITES, `https://${LONG_HOST}:65535`],
    tabs_opened: [
      { id: "t1", title: LONG_TITLE, origin: `https://${LONG_HOST}` },
      { id: "t2", title: "Sign in", origin: "https://login.vendor.example:8443" },
      { id: "t3", title: "Billing", origin: "https://vendor.example" },
    ],
    tabs_closed: [],
    tabs_more: 3,
    latency: null,
  });

/** A finished turn of one launch, which a note and a person's hold each came to. */
const EVENTS = [
  event("agent_turn_started", "14:00:00", { started_at: at("14:00:00") }),
  event("executor_launched", "14:00:20", {
    launch_id: LAUNCH,
    started_at: at("14:00:20"),
    harness: "claude-code",
  }),
  event("executor_collected", "14:15:00", {
    launch_id: LAUNCH,
    iteration: 1,
    harness: "claude-code",
    duration_ms: 880_000,
  }),
  event("agent_turn_steered", "14:04:00", {
    note_id: "n1",
    outcome: "delivered",
    note: "The vendor moved billing.",
    boundary: "tool_batch",
    phase: "execute",
    iteration: 1,
    launch_id: LAUNCH,
  }),
];

const ORG = {
  name: "Acme",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Site Reliability Engineer", handle: "sre", kind: "agent", role: "SRE" },
  ],
};

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  location.hash = `#/live/turns/${TURN}`;
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  delete document.documentElement.dataset.density;
  location.hash = "";
});

/** The turn's screen in a page column `width` wide, once its trace draws the hold. */
async function mount(width: number, note: string): Promise<HTMLElement> {
  await page.viewport(width, 900);
  const events = [...EVENTS, held(note)];
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px; container: page / inline-size;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient
        answers={{
          viewer: { login: "jane", grants: ["admin"], admin: true, handle: "jane", kind: "human" },
          inbox: { handle: "jane", notices: [], primary_reasons: [] },
          turn: { turn_id: TURN, events, truncated: false, nodes: [] },
        }}
        org={ORG}
      >
        <TurnScreen turnId={TURN} />
      </LayoutClient>,
    ),
  );
  const trace = await eventually(() => {
    expect(document.querySelector(".waterfall .browser-hold")).not.toBeNull();
    return document.querySelector<HTMLElement>(".waterfall")!;
  });
  await document.fonts.ready;
  return trace;
}

const box = (el: Element) => el.getBoundingClientRect();

for (const width of [390, 1180]) {
  // EVERYTHING THE RECORD CARRIES FITS, at its longest and unbroken.
  //
  // Mutation: let no word of the note break.
  test(`a hold fits its trace at its longest, in a page ${width}px wide`, async () => {
    const trace = await mount(width, LONG_NOTE);
    expect(overflowing(trace)).toEqual([]);
    expect(sidewaysScrollers(trace)).toEqual([]);
  });

  // EACH PARAGRAPH OF A NOTE RUNS ITS OWN WAY, and both inside the one box that
  // is theirs: the first of this one starts at its right and the second, the
  // longer, at its left.
  //
  // Mutation: let the whole note run the way it begins.
  test(`a note in two directions reads each its own way, in a page ${width}px wide`, async () => {
    const trace = await mount(width, MIXED_NOTE);
    const note = trace.querySelector(".browser-hold-note")!;
    const words = glyphs(note);
    const top = Math.min(...words.map((g) => g.bottom));
    const first = words.filter((g) => g.bottom < top + 6);
    const second = words.filter((g) => g.bottom >= top + 6);
    expect(first[0]!.c).toBe("ה");
    expect(first[0]!.right, "the first letter is not at the right").toBe(
      Math.max(...first.map((g) => g.right)),
    );
    expect(second[0]!.c).toBe("P");
    expect(second[0]!.left, "the first letter is not at the left").toBe(
      Math.min(...second.map((g) => g.left)),
    );
    expect(second.at(-1)!.c, "its full stop has moved").toBe(".");
    expect(second.at(-1)!.right).toBe(Math.max(...second.map((g) => g.right)));
    const sides = box(note);
    for (const g of words) {
      expect(g.left).toBeGreaterThanOrEqual(sides.left);
      expect(g.right).toBeLessThanOrEqual(sides.right);
    }
  });

  // A SITE IS READ WITH ITS OWN TAB, AND WHOLE: beside the tab's title, or on a
  // phone under it, nearer it than the next tab's; and a site that fits a line
  // is never broken over two, where a host's end reads as another's name.
  //
  // Mutations, each red: give a tab's two lines the gap of its two columns; let
  // a site break at its hyphen.
  test(`a site stands whole beside its own tab, in a page ${width}px wide`, async () => {
    const trace = await mount(width, "");
    const tabs = [...trace.querySelectorAll(".browser-tab")];
    expect(tabs).toHaveLength(3);
    const [, second, third] = tabs.map((tab) => [...tab.children].map(box));
    const [title, site] = second!;
    if (width < 640) {
      expect(site!.top - title!.bottom).toBeLessThan(third![0]!.top - site!.bottom);
    } else {
      expect(site!.left).toBeGreaterThanOrEqual(title!.right);
      expect(site!.bottom - title!.bottom).toBeLessThan(1);
    }
    const sites = [...trace.querySelectorAll(".browser-hold-site")].map((site) => box(site).height);
    const line = Math.min(...sites);
    expect(sites.slice(0, -1), "a site is broken over two lines").toEqual(SITES.map(() => line));
    expect(sites.at(-1), "the longest wraps").toBeGreaterThan(line);
  });
}

// A LAUNCH'S LANE CAN SAY FOUR THINGS: its name, its harness, that a note
// reached it and that a person took its browser. Too narrow for them, it cuts
// its harness, and a mark with no room left beside the name goes under it:
// a badge cut to "bro…" names nothing, and the name is what a reader chooses
// the lane by. A phone's page draws no harness. Its marks stand clear of the
// lane's borders, and a lane of one line is as tall as one with none, however
// close the reader has the dashboard's rows.
//
// Mutations, each red: keep the label on one line; give it no room over and
// under its marks; give it twice as much.
for (const [width, said, under] of [
  [700, ["Launch whole", "claude-code cut", "note whole", "browser taken whole"], false],
  [390, ["Launch whole", "note whole", "browser taken whole"], true],
  [320, ["Launch whole", "note whole", "browser taken whole"], true],
] as const) {
  test(`a lane's marks stand whole, under its name where it has no room, in a page ${width}px wide`, async () => {
    const trace = await mount(width, "");
    const lane = trace.querySelector(`[data-span="run:${LAUNCH}"] .wf-label`)!;
    expect(
      [...lane.children]
        .filter((words) => words.checkVisibility())
        .map((words) => `${words.textContent} ${ellipsed(words) ? "cut" : "whole"}`),
    ).toEqual(said);
    const [name, , note, taken] = [...lane.children].map(box);
    expect(taken!.top >= name!.bottom, "the badge is under the name").toBe(under);
    expect(overflowing(lane)).toEqual([]);
    const height = (span: string) => box(trace.querySelector(`[data-span="${span}"]`)!).height;
    const row = box(lane.parentElement!);
    expect(note!.top - row.top, "the note's mark is at the border over it").toBeGreaterThan(2);
    expect(row.bottom - taken!.bottom, "the badge is at the border under it").toBeGreaterThan(2);
    for (const density of under ? [] : ["compact", "normal", "comfortable"]) {
      document.documentElement.dataset.density = density;
      expect(height(`run:${LAUNCH}`), density).toBe(height("turn"));
    }
  });
}

// A TIME OR A LENGTH IS NEVER BROKEN OVER TWO LINES: "4m" ending one and "9s"
// starting the next read as two lengths. The page narrows until a line has
// ended at each of the hold's words.
//
// Mutation: let the length break at its space.
test("a hold's times and its length each stand on one line", async () => {
  const trace = await mount(420, "");
  const parts = [...trace.querySelectorAll(".browser-hold-line:first-child > :is(time, span)")];
  expect(parts.map((part) => part.textContent)).toHaveLength(3);
  for (let width = 420; width >= 260; width -= 2) {
    host!.style.width = `${width}px`;
    for (const part of parts)
      expect(part.getClientRects(), `${part.textContent} at ${width}px`).toHaveLength(1);
  }
});

// A HOLD'S FACTS ARE ONE LIST TO THE EYE, whoever said them: the box's, under
// the line saying they are its, keep the column the agent's facts start.
//
// Mutation: let each list size its own column of names.
for (const width of [390, 1180]) {
  test(`a hold's two lists of facts share a column, in a page ${width}px wide`, async () => {
    const trace = await mount(width, "");
    const starts = [...trace.querySelectorAll(".browser-hold dd")].map((dd) => box(dd).left);
    expect(starts.length).toBeGreaterThan(4);
    expect(new Set(starts)).toEqual(new Set([starts[0]]));
  });
}

// THE SECTION WEIGHS WHAT THE NOTES BESIDE IT DO: in larger words it would read
// as what the trace is about, over the notes and the lanes.
//
// Mutation: draw a hold's lines, or the note of one, at the page's own size.
test("a hold's words are the size of a note's to the turn", async () => {
  const trace = await mount(1180, "Signed in.");
  const size = (el: Element) => getComputedStyle(el).fontSize;
  const sizes = [
    ...trace.querySelectorAll(".browser-hold-line, .browser-hold-note, .browser-hold dd"),
  ];
  expect(sizes.length).toBeGreaterThan(6);
  expect(new Set(sizes.map(size))).toEqual(new Set([size(trace.querySelector(".steer-mark")!)]));
});

// A PAGE OF THE BROWSER'S OWN IS NAMED IN WORDS IN A READER'S BROWSER TOO: the
// box names one by its scheme and colon alone, which Chromium's parser refuses
// for its own schemes and Node's, which runs `address.test.ts`, does not. A
// scheme is read whatever its case, as a parser reads it.
//
// Mutations, each red: read a scheme alone with the parser; read it in lower
// case only.
test("a page of the browser's own is named in words where its scheme does not parse", () => {
  for (const origin of ["chrome-error:", "CHROME-ERROR:"]) {
    expect(() => new URL(origin)).toThrow();
    expect(displayOrigin(origin)).toBe("a page of the browser's own");
  }
});
