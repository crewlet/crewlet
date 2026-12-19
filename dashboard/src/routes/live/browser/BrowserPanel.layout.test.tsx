/**
 * A SEAT'S BROWSER PANEL, LAID OUT, in each place it is drawn: a run's page, a
 * parked turn's Executor card and an open launch span, on a phone and a
 * laptop. Each carries the most the box's wire does (`internal/browser/wire.go`:
 * 32 tabs, a 200-character title, a 2,048-byte address, here with a host
 * longer than its row) and real pictures: a whole frame, then a half-size one.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import type { ReactNode } from "react";

import { buildWaterfall } from "~/lib/waterfall.ts";
import { setTabReader } from "~/protocol/index.ts";
import type { BrowserTab, EventRecord } from "~/protocol/index.ts";
import { browserView, fedBody, frame, hello, streamAnswer, view } from "~/test/browserStream.ts";
import {
  InertWebSocket,
  LayoutClient,
  glyphs,
  overflowing,
  sidewaysScrollers,
} from "~/test/layout.tsx";
import { eventually } from "~/test/settle.ts";
import { ExecutorScreen } from "../Executors.tsx";
import { TurnScreen } from "../Turn.tsx";
import { Waterfall, steerMarks } from "../trace/Waterfall.tsx";
import { browserHolds } from "../trace/holds.ts";

const TURN = "turn-1";
const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";

const VIEWER = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet"],
  admin: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
};

const ORG = {
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: "Site Reliability Engineer", handle: "sre", kind: "agent", role: "SRE" },
  ],
  units: [],
};

/** A host longer than any tab row: four labels of 59 characters and a name. */
const LONG_HOST = ["a", "b", "c", "d"].map((c) => c.repeat(59)).join(".") + ".example";
const LONG_ADDRESS = `https://${LONG_HOST}/`.padEnd(2048, "p");

/** The 32 tabs a box's view may carry, the front one titled at the 200 characters it may run. */
const TABS: BrowserTab[] = Array.from({ length: 32 }, (_, i) => ({
  id: `t${i}`,
  title: i === 0 ? "A".repeat(200) : `Tab ${i}`,
  title_cut: i === 0,
  url: i === 1 ? LONG_ADDRESS : `https://example.com/${i}`,
  url_cut: false,
  front: i === 0,
  loading: i === 2,
  crashed: i === 3,
}));

const READY = (() => {
  const { tabs: _tabs, boot: _boot, rev: _rev, ...answer } = browserView(TURN, LAUNCH);
  return answer;
})();

const RUN = {
  turn_id: TURN,
  agent_handle: "sre",
  role: "SRE",
  status: "running",
  harness: "claude",
  placement: "container",
  task_description: "Check the staging site",
  question: "",
  question_context: "",
  audience: "",
  audience_handles: [],
  audience_fallback: false,
  branch: "",
  trace_id: "",
  owner: "node-0",
  box_exists: true,
  paused_at: "",
  pause_ttl_seconds: 0,
  started_at: "2026-06-15T12:00:00Z",
  updated_at: "2026-06-15T12:05:00Z",
  answerable_in_chat: false,
  launch_id: LAUNCH,
  browser: "ready",
};

const TAIL = {
  outcome: "tail",
  turn_id: TURN,
  launch_id: LAUNCH,
  node: "node-0",
  output: {
    text: "checking the staging site",
    source: "transcript",
    cut: false,
    as_of: "2026-06-15T12:05:00Z",
    finished: false,
    reset: true,
    epoch: "transcript@0",
    start: 0,
    end: 25,
    digest: "d25",
  },
};

function event(type: string, at: string, payload: Record<string, unknown>): EventRecord {
  return {
    id: `${type}-${at}`,
    type,
    timestamp: at,
    source: "SRE",
    actor: "SRE",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: TURN, ...payload },
  } as EventRecord;
}

/** The turn parked on one launch with a browser, as the engine records it. */
const EVENTS = [
  event("agent_turn_started", "2026-06-15T12:00:00Z", { started_at: "2026-06-15T12:00:00Z" }),
  event("agent_phase_completed", "2026-06-15T12:00:30Z", {
    phase: "execute",
    iteration: 1,
    role: "SRE",
    duration_ms: 30_000,
  }),
  event("executor_launched", "2026-06-15T12:00:20Z", {
    launch_id: LAUNCH,
    started_at: "2026-06-15T12:00:20Z",
    harness: "claude-code",
    browser: { state: "ready" },
  }),
];

const ANSWERS: Record<string, unknown> = {
  viewer: VIEWER,
  inbox: { handle: "jane", notices: [], primary_reasons: [] },
  executors: { runs: [RUN] },
  turn: { turn_id: TURN, events: EVENTS, truncated: false, nodes: [] },
  executor_tail: TAIL,
  executor_browser: READY,
};

/** The seat's push while its turn is parked on its executor. */
const PARKED_SEAT = {
  id: "sre",
  agent_id: "sre",
  role: "SRE",
  handle: "sre",
  activity: "working",
  turns: [{ turn_id: TURN, started_at: "2026-06-15T12:00:00Z", stage: "parked" }],
  live_calls: [],
};

/** A JPEG of width × height, drawn on a canvas as a box's screen would be. */
async function jpeg(width: number, height: number): Promise<Uint8Array> {
  const canvas = document.createElement("canvas");
  canvas.width = width;
  canvas.height = height;
  const g = canvas.getContext("2d")!;
  g.fillStyle = "rgb(40,90,160)";
  g.fillRect(0, 0, width, height);
  g.fillStyle = "rgb(250,250,250)";
  g.fillRect(width / 8, height / 8, (width * 3) / 4, height / 4);
  const blob = await new Promise<Blob>((done) => canvas.toBlob((b) => done(b!), "image/jpeg"));
  return new Uint8Array(await blob.arrayBuffer());
}

let root: Root | null = null;
let host: HTMLElement | null = null;
let uninstall: () => void = () => {};
let bodies: ReturnType<typeof fedBody>[] = [];

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  bodies = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string) => {
      if (!String(url).includes("/browser/frames")) return new Response(null, { status: 404 });
      const body = fedBody();
      bodies.push(body);
      return streamAnswer(body.stream);
    }),
  );
  uninstall = setTabReader({
    current: () => "018f3a9c-0000-7000-8000-0000000000aa",
    moved: () => {},
  });
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  uninstall();
  vi.unstubAllGlobals();
  location.hash = "";
});

/** The three places a panel is drawn, each as its screen draws it. */
const PLACES: { name: string; hash: string; seats: unknown[]; draw: () => ReactNode }[] = [
  {
    name: "a run's page",
    hash: `#/live/executors/${TURN}`,
    seats: [],
    draw: () => <ExecutorScreen turnId={TURN} />,
  },
  {
    name: "a parked turn's Executor card",
    hash: `#/live/turns/${TURN}?tab=transcript`,
    seats: [PARKED_SEAT],
    draw: () => <TurnScreen turnId={TURN} />,
  },
  {
    name: "an open launch span",
    hash: `#/live/turns/${TURN}`,
    seats: [],
    draw: () => {
      const now = Date.parse("2026-06-15T12:05:00Z");
      const model = buildWaterfall({
        events: EVENTS,
        phases: [],
        now,
        running: true,
        parked: true,
      });
      return (
        <Waterfall
          model={model}
          phases={[]}
          marks={steerMarks(EVENTS, TURN)}
          holds={browserHolds([])}
          agent="SRE"
          selected={`run:${LAUNCH}`}
          onSelect={() => {}}
          now={now}
          turnId={TURN}
        />
      );
    },
  },
];

/** Mount a place in a page column `width` wide, and wait for its panel. */
async function mount(place: (typeof PLACES)[number], width: number): Promise<HTMLElement> {
  location.hash = place.hash;
  host = document.createElement("div");
  // THE PAGE COLUMN the panel folds by (`@container page`).
  host.style.cssText = `width: ${width}px; container: page / inline-size;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={ANSWERS} org={ORG} seats={place.seats}>
        {place.draw()}
      </LayoutClient>,
    ),
  );
  const panel = await eventually(() => {
    const found = document.querySelector<HTMLElement>(".browser-panel");
    expect(found, place.name).not.toBeNull();
    return found!;
  });
  await document.fonts.ready;
  panel.scrollIntoView({ block: "center" });
  return panel;
}

/** The picture drawn, once its image has loaded the frame of the width given. */
async function drawn(panel: HTMLElement, width: number): Promise<HTMLImageElement> {
  return eventually(() => {
    const img = panel.querySelector<HTMLImageElement>(".browser-frame img");
    expect(img?.complete && img.naturalWidth).toBe(width);
    return img!;
  });
}

/** The card a panel is drawn in, and its content box. */
function cardOf(panel: HTMLElement) {
  const card = panel.closest<HTMLElement>(".crewlet-card")!;
  const box = card.getBoundingClientRect();
  const style = getComputedStyle(card);
  const inset = (side: "Left" | "Right") =>
    parseFloat(style[`padding${side}`]) + parseFloat(style[`border${side}Width`]);
  return { card, left: box.left + inset("Left"), right: box.right - inset("Right") };
}

/** Whether two boxes share any area. */
const overlaps = (a: DOMRect, b: DOMRect) =>
  a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;

for (const [width, height] of [
  [390, 844],
  [1440, 900],
] as const) {
  // THE PANEL FITS: nothing past its card or scrolling sideways, the frame at
  // the card's width and the frame's ratio unless 70vh holds it, the same box
  // for a half-size frame, and nothing of Crewlet's over the picture.
  //
  // Mutations: give the frame a width of its own; lay the address unbroken;
  // drop the phone's fold; size the frame's box from the JPEG.
  test(`the panel fits a ${width}px screen in each place it is drawn`, async () => {
    await page.viewport(width, height);
    const whole = await jpeg(1280, 800);
    const half = await jpeg(640, 400);
    for (const place of PLACES) {
      const panel = await mount(place, width);
      await eventually(() => expect(bodies.length, place.name).toBe(1));
      bodies[0]!.send([
        hello(TURN, LAUNCH),
        view(browserView(TURN, LAUNCH, { tabs: TABS })),
        frame(whole),
      ]);
      await drawn(panel, 1280);
      const { card, left, right } = cardOf(panel);
      expect(overflowing(card), place.name).toEqual([]);
      expect(sidewaysScrollers(card), place.name).toEqual([]);

      const box = panel.querySelector(".browser-frame")!.getBoundingClientRect();
      expect(box.left, place.name).toBeGreaterThanOrEqual(left - 0.5);
      expect(box.right, place.name).toBeLessThanOrEqual(right + 0.5);
      expect(box.height, place.name).toBeLessThanOrEqual(0.7 * innerHeight + 0.5);
      if (box.height < 0.7 * innerHeight - 1) {
        expect(Math.abs(box.height - (box.width * 800) / 1280), place.name).toBeLessThan(1);
      }

      bodies[0]!.send([frame(half, { width: 640, height: 400, seq: 2 })]);
      await drawn(panel, 640);
      const after = panel.querySelector(".browser-frame")!.getBoundingClientRect();
      expect(Math.abs(after.width - box.width), place.name).toBeLessThan(0.5);
      expect(Math.abs(after.height - box.height), place.name).toBeLessThan(0.5);

      const stop = [...panel.querySelectorAll("button")].find(
        (b) => b.textContent === "Stop watching",
      )!;
      expect(overlaps(stop.getBoundingClientRect(), after), place.name).toBe(false);

      const list = panel.querySelector<HTMLElement>(".browser-tabs");
      if (width === 390) {
        expect(list?.checkVisibility() ?? false, `${place.name}: the tabs, folded`).toBe(false);
        [...panel.querySelectorAll("button")]
          .find((b) => b.textContent?.includes("32 tabs"))!
          .click();
      }
      const longHost = await eventually(() => {
        const found = [...panel.querySelectorAll<HTMLElement>(".browser-tab-host")].find(
          (h) => h.textContent === LONG_HOST,
        );
        expect(found?.checkVisibility()).toBe(true);
        return found!;
      });
      const shown = longHost.getBoundingClientRect();
      const last = glyphs(longHost).at(-1)!;
      expect(last.c, place.name).toBe("e");
      expect(last.right, `${place.name}: the host's last glyph`).toBeLessThanOrEqual(
        shown.right + 0.5,
      );
      expect(last.left, `${place.name}: the host's last glyph`).toBeGreaterThanOrEqual(
        shown.left - 0.5,
      );
      expect(overflowing(card), place.name).toEqual([]);

      flushSync(() => root?.unmount());
      host?.remove();
      root = null;
      host = null;
      bodies = [];
    }
  });
}

// A NARROW PAGE IN A WIDE WINDOW, as beside a pinned assistant: the panel
// folds by the page's width, the frame at the card's and the label wrapping.
//
// Mutation: fold by the window, and a 443px page keeps the laptop's layout.
test("the panel folds by the page's width, not the window's", async () => {
  await page.viewport(1440, 900);
  const panel = await mount(PLACES[0]!, 443);
  await eventually(() => expect(bodies.length).toBe(1));
  bodies[0]!.send([
    hello(TURN, LAUNCH),
    view(browserView(TURN, LAUNCH, { tabs: TABS })),
    frame(await jpeg(1280, 800)),
  ]);
  await drawn(panel, 1280);
  const { card } = cardOf(panel);
  expect(overflowing(card)).toEqual([]);
  expect(sidewaysScrollers(card)).toEqual([]);
  // THE CARD'S WIDTH: the frame spans the panel, and the panel what holds it.
  const box = panel.querySelector(".browser-frame")!.getBoundingClientRect();
  const holder = panel.parentElement!;
  const room = holder.getBoundingClientRect();
  const style = getComputedStyle(holder);
  expect(Math.abs(box.left - room.left - parseFloat(style.paddingLeft))).toBeLessThan(1);
  expect(Math.abs(room.right - parseFloat(style.paddingRight) - box.right)).toBeLessThan(1);
  expect(getComputedStyle(panel.querySelector(".browser-panel-label")!).flexWrap).toBe("wrap");
  const row = panel.querySelector<HTMLElement>(".browser-tab")!;
  expect(getComputedStyle(row).gridTemplateColumns.trim().split(/\s+/)).toHaveLength(1);
});

// AN ADDRESS IS READ WITH ITS OWN TITLE: on a narrow page it goes under it, and
// stands nearer it than the next tab's.
//
// Mutation: give a tab's two lines the gap of its two columns.
test("on a narrow page a tab's address stands nearest its own title", async () => {
  await page.viewport(1440, 900);
  const panel = await mount(PLACES[0]!, 443);
  await eventually(() => expect(bodies.length).toBe(1));
  bodies[0]!.send([hello(TURN, LAUNCH), view(browserView(TURN, LAUNCH, { tabs: TABS }))]);
  const tabs = await eventually(() => {
    const rows = [...panel.querySelectorAll(".browser-tab")];
    expect(rows).toHaveLength(TABS.length);
    return rows.map((row) => [...row.children].map((line) => line.getBoundingClientRect()));
  });
  tabs.slice(0, -1).forEach(([title, address], i) => {
    const [next] = tabs[i + 1]!;
    expect(address!.top, `tab ${i}`).toBeGreaterThanOrEqual(title!.bottom);
    expect(address!.top - title!.bottom, `tab ${i}`).toBeLessThan(next!.top - address!.bottom);
  });
});

// A FRAME REACHES THE <img> ONLY DECODED, in a real browser: every picture the
// frame's <img> is handed is one whose decode() has answered, so its box is
// never painted before its picture decodes, and one that cannot be decoded
// never reaches it, the picture shown staying.
//
// Mutation: hand the <img> each frame as it comes, and it is handed pictures
// no decode has answered.
test("the frame's <img> is handed only pictures a decode has answered", async () => {
  await page.viewport(1440, 900);
  const proto = HTMLImageElement.prototype;
  const real = proto.decode;
  const decoded = new Set<string>();
  const refused = new Set<string>();
  proto.decode = function decode(this: HTMLImageElement): Promise<void> {
    const url = this.getAttribute("src") ?? "";
    return real.call(this).then(
      () => void decoded.add(url),
      (err: unknown) => {
        refused.add(url);
        throw err;
      },
    );
  };
  /** Each picture the frame's <img> was handed, and those no decode had answered. */
  const handed: string[] = [];
  const early: string[] = [];
  let watcher: MutationObserver | null = null;
  try {
    const panel = await mount(PLACES[0]!, 1440);
    const img = () => panel.querySelector<HTMLImageElement>(".browser-frame img");
    watcher = new MutationObserver(() => {
      const src = img()?.getAttribute("src");
      if (!src || src === handed.at(-1)) return;
      handed.push(src);
      if (!decoded.has(src)) early.push(src);
    });
    watcher.observe(panel, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["src"],
    });
    await eventually(() => expect(bodies.length).toBe(1));
    bodies[0]!.send([
      hello(TURN, LAUNCH),
      view(browserView(TURN, LAUNCH)),
      frame(await jpeg(1280, 800)),
    ]);
    await drawn(panel, 1280);
    expect(early, "handed before its decode answered").toEqual([]);
    bodies[0]!.send([frame(new Uint8Array([0xff, 0xd8, 1, 2, 3, 0xff, 0xd9]), { seq: 2 })]);
    await eventually(() => expect(refused.size).toBe(1));
    expect(img()?.naturalWidth, "the picture shown, after one that cannot be decoded").toBe(1280);
    bodies[0]!.send([frame(await jpeg(640, 400), { width: 640, height: 400, seq: 3 })]);
    await drawn(panel, 640);
    expect(early, "handed before its decode answered").toEqual([]);
    expect(handed).toHaveLength(2);
    expect(refused.has(handed[0]!) || refused.has(handed[1]!)).toBe(false);
  } finally {
    watcher?.disconnect();
    proto.decode = real;
  }
});
