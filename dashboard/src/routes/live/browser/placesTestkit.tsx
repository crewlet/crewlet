/**
 * The three places a seat's browser's panel is drawn, as a layout suite mounts
 * them: a run's page, a parked turn's Executor card and an open launch span,
 * each its own screen, reading one launch of one turn from an engine that
 * answers it. It imports no Node module: the suites run it in a browser, and
 * each answers `fetch`, where the browser's screen is asked, itself. It sits
 * beside the panel, since a module outside `routes/` imports no screen's.
 */

import { flushSync } from "react-dom";
import { createRoot } from "react-dom/client";
import type { ReactNode } from "react";
import { expect } from "vitest";

import { buildWaterfall } from "~/lib/waterfall.ts";
import type { EventRecord, ExecutorBrowserAnswer } from "~/protocol/index.ts";
import { browserView } from "~/test/browserStream.ts";
import { LayoutClient } from "~/test/layout.tsx";
import { eventually } from "~/test/settle.ts";
import { ExecutorScreen } from "../Executors.tsx";
import { TurnScreen } from "../Turn.tsx";
import { Waterfall, steerMarks } from "../trace/Waterfall.tsx";
import { browserHolds } from "../trace/holds.ts";

/** The turn every place shows. */
export const PLACE_TURN = "turn-1";

/** The launch a place shows unless a case names its own. */
export const PLACE_LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";

/**
 * What a place shows: the launch, what the chart calls its seat, what its
 * browser's answer says besides, and how tall what the page column draws
 * above the place stands, in CSS pixels ([drawnAbove]).
 */
export interface PlaceShown {
  launch?: string;
  seat?: string;
  answer?: Partial<ExecutorBrowserAnswer>;
  above?: number;
}

const VIEWER = {
  login: "U0FOUNDER",
  grants: ["admin", "worklet"],
  admin: true,
  handle: "jane",
  owner: "jane",
  name: "Jane Founder",
  kind: "human",
};

const orgOf = (seat: string) => ({
  name: "Acme",
  timezone: "UTC",
  roles: [
    { name: "Jane Founder", handle: "jane", kind: "human" },
    { name: seat, handle: "sre", kind: "agent", role: "SRE" },
  ],
  units: [],
});

const runOf = (launch: string) => ({
  turn_id: PLACE_TURN,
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
  launch_id: launch,
  browser: "ready",
});

const tailOf = (launch: string) => ({
  outcome: "tail",
  turn_id: PLACE_TURN,
  launch_id: launch,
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
});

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
    payload: { turn_id: PLACE_TURN, ...payload },
  } as EventRecord;
}

/** The turn parked on one launch with a browser, as the engine records it. */
const eventsOf = (launch: string) => [
  event("agent_turn_started", "2026-06-15T12:00:00Z", { started_at: "2026-06-15T12:00:00Z" }),
  event("agent_phase_completed", "2026-06-15T12:00:30Z", {
    phase: "execute",
    iteration: 1,
    role: "SRE",
    duration_ms: 30_000,
  }),
  event("executor_launched", "2026-06-15T12:00:20Z", {
    launch_id: launch,
    started_at: "2026-06-15T12:00:20Z",
    harness: "claude-code",
    browser: { state: "ready" },
  }),
];

/** The seat's push while its turn is parked on its executor. */
const PARKED_SEAT = {
  id: "sre",
  agent_id: "sre",
  role: "SRE",
  handle: "sre",
  activity: "working",
  turns: [{ turn_id: PLACE_TURN, started_at: "2026-06-15T12:00:00Z", stage: "parked" }],
  live_calls: [],
};

/** A place a panel is drawn: its name, its address, the seats pushed, and its screen. */
export interface BrowserPlace {
  name: string;
  hash: string;
  seats: unknown[];
  draw: (launch: string, seat: string) => ReactNode;
}

/** The three places, each as its screen draws it. */
export const BROWSER_PLACES: readonly BrowserPlace[] = [
  {
    name: "a run's page",
    hash: `#/live/executors/${PLACE_TURN}`,
    seats: [],
    draw: () => <ExecutorScreen turnId={PLACE_TURN} />,
  },
  {
    name: "a parked turn's Executor card",
    hash: `#/live/turns/${PLACE_TURN}?tab=transcript`,
    seats: [PARKED_SEAT],
    draw: () => <TurnScreen turnId={PLACE_TURN} />,
  },
  {
    name: "an open launch span",
    hash: `#/live/turns/${PLACE_TURN}`,
    seats: [],
    draw: (launch, seat) => {
      const now = Date.parse("2026-06-15T12:05:00Z");
      const events = eventsOf(launch);
      const model = buildWaterfall({ events, phases: [], now, running: true, parked: true });
      return (
        <Waterfall
          model={model}
          phases={[]}
          marks={steerMarks(events, PLACE_TURN)}
          holds={browserHolds(events)}
          agent={seat}
          selected={`run:${launch}`}
          onSelect={() => {}}
          now={now}
          turnId={PLACE_TURN}
        />
      );
    },
  },
];

/** What takes down each place mounted and not yet taken down. */
const mounted = new Set<() => void>();

/** What the page column of the place mounted last draws above it, which a case may grow or shrink. */
let above: HTMLElement | null = null;

/** What the page column draws above the place mounted last, in the column's scroller. */
export function drawnAbove(): HTMLElement {
  if (!above) throw new Error("no place is mounted");
  return above;
}

/** Takes down every place a case mounted: called after each case, and between two places of one. */
export function unmountPlaces(): void {
  for (const takeDown of mounted) takeDown();
  mounted.clear();
}

/** Mounts a place in a page column `width` wide, and waits for its panel. */
export async function mountPlace(
  place: BrowserPlace,
  width: number,
  {
    launch = PLACE_LAUNCH,
    seat = "Site Reliability Engineer",
    answer = {},
    above: tall = 0,
  }: PlaceShown = {},
): Promise<HTMLElement> {
  location.hash = place.hash;
  const host = document.createElement("div");
  // THE PAGE COLUMN the panel folds by (`@container page`), and the page's
  // scroller, as the shell's `main` is: the document itself never scrolls
  // (`styles/base.css`). The screen is drawn under what the column draws
  // above it.
  host.style.cssText = `width: ${width}px; container: page / inline-size; height: 100dvh; overflow-y: auto;`;
  const drawn = document.createElement("div");
  drawn.style.height = `${tall}px`;
  const screen = document.createElement("div");
  host.append(drawn, screen);
  document.body.append(host);
  above = drawn;
  const root = createRoot(screen);
  mounted.add(() => {
    flushSync(() => root.unmount());
    host.remove();
    if (above === drawn) above = null;
  });
  const { tabs: _tabs, boot: _boot, rev: _rev, ...ready } = browserView(PLACE_TURN, launch);
  const answers = {
    viewer: VIEWER,
    inbox: { handle: "jane", notices: [], primary_reasons: [] },
    executors: { runs: [runOf(launch)] },
    turn: { turn_id: PLACE_TURN, events: eventsOf(launch), truncated: false, nodes: [] },
    executor_tail: tailOf(launch),
    executor_browser: { ...ready, ...answer },
  };
  flushSync(() =>
    root.render(
      <LayoutClient answers={answers} org={orgOf(seat)} seats={place.seats}>
        {place.draw(launch, seat)}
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

/** A JPEG of width × height, drawn on a canvas as a box's screen would be. */
export async function jpeg(width: number, height: number): Promise<Uint8Array> {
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

/** The picture a panel draws, once its image has loaded the frame of the width given. */
export async function pictured(panel: HTMLElement, width: number): Promise<HTMLImageElement> {
  return eventually(() => {
    const img = panel.querySelector<HTMLImageElement>(".browser-frame img");
    expect(img?.complete && img.naturalWidth).toBe(width);
    return img!;
  });
}
