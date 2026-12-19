/**
 * A TURN'S TRACE, LAID OUT: which of a lane's words give way as its label
 * narrows, and what its marks are painted over. What a lane says is
 * `Waterfall.test.tsx`'s.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import { buildWaterfall } from "~/lib/waterfall.ts";
import type { EventRecord } from "~/protocol/index.ts";
import { InertWebSocket, LayoutClient, ellipsed } from "~/test/layout.tsx";
import { phaseRecord } from "~/test/phaseRecord.ts";
import { Waterfall, steerMarks } from "./Waterfall.tsx";
import { browserHolds } from "./holds.ts";

const MODEL = "anthropic/claude-opus-5-5-20260601";

/** Two phases of a turn, one after the other, each on a model with a long name. */
const PHASES = [1, 2].map((iteration) =>
  phaseRecord({
    key: `turn-1|execute|${iteration}`,
    iteration,
    model: MODEL,
    startedAt: `2026-12-05T14:0${iteration}:00Z`,
    durationMs: 45_000,
  }),
);

const LAUNCH = "6f2d9c1e-4b7a-4e3f-8a5d-1c9e7b3f2a60";

function event(type: string, time: string, payload: Record<string, unknown>): EventRecord {
  return {
    id: `${type}-${time}`,
    type,
    timestamp: `2026-12-05T${time}Z`,
    source: "SRE",
    actor: "SRE",
    summary: "",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    payload: { turn_id: "turn-1", ...payload },
  };
}

/** A launch the person stopped, and a note its executor read in it. */
const NOTED = [
  event("executor_launched", "14:03:00", { launch_id: LAUNCH, harness: "claude-code" }),
  event("agent_turn_steered", "14:03:20", {
    note_id: "n1",
    outcome: "delivered",
    note: "Use the staging account.",
    boundary: "tool_batch",
    phase: "execute",
    iteration: 2,
    launch_id: LAUNCH,
  }),
  event("executor_stopped", "14:04:00", { launch_id: LAUNCH }),
];

let root: Root | null = null;
let host: HTMLElement | null = null;

beforeEach(() => {
  vi.stubGlobal("WebSocket", InertWebSocket);
  location.hash = "#/live/turns/turn-1";
});

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
  vi.unstubAllGlobals();
  location.hash = "";
});

/** The trace in a page column `width` wide, its fonts loaded. */
async function mount(
  width: number,
  { events = [], selected = "" }: Partial<{ events: EventRecord[]; selected: string }> = {},
): Promise<HTMLElement> {
  await page.viewport(width, 900);
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px; container: page / inline-size;`;
  document.body.append(host);
  const now = Date.parse("2026-12-05T14:05:00Z");
  const model = buildWaterfall({ events, phases: PHASES, now, running: true, parked: false });
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{}} org={{ name: "Acme", roles: [] }}>
        <Waterfall
          model={model}
          phases={PHASES}
          marks={steerMarks(events, "turn-1")}
          holds={browserHolds(events)}
          agent="SRE"
          selected={selected}
          onSelect={() => {}}
          now={now}
          turnId="turn-1"
        />
      </LayoutClient>,
    ),
  );
  await document.fonts.ready;
  return host.querySelector<HTMLElement>(".waterfall")!;
}

for (const width of [640, 900]) {
  // A NAME A READER CANNOT READ IS A ROW THEY CANNOT CHOOSE, so a label too
  // narrow for both its words takes all of it from the model's.
  //
  // Mutation: give the model's name its own width to shrink from, and
  // "Execute" is drawn "Execu…".
  test(`a lane's model gives way before its name, in a page ${width}px wide`, async () => {
    await mount(width);
    const lanes = [...document.querySelectorAll('.wf-row[data-kind="phase"]')];
    const said = lanes.map((lane) =>
      [".wf-name", ".wf-sub"].map((part) => {
        const words = lane.querySelector(part)!;
        return [words.textContent, ellipsed(words) ? "cut" : "whole"];
      }),
    );
    expect(said).toEqual([
      [
        ["Execute", "whole"],
        [MODEL, "cut"],
      ],
      [
        ["Execute · iteration 2", "whole"],
        [MODEL, "cut"],
      ],
    ]);
  });
}

// A LANE'S MARK IS PAINTED OVER THE WATERFALL'S OWN SURFACE where the lane is
// chosen or under the pointer: the kit holds a tag's ink at 4.5:1 over an
// opaque rung, and over the lane's translucent wash it read 4.4:1.
//
// Mutation: hand the marks no ground, and each is painted over the wash.
for (const how of ["chosen", "hovered"] as const) {
  test(`a lane's mark keeps the waterfall's surface under it, ${how}`, async () => {
    const trace = await mount(1180, {
      events: NOTED,
      selected: how === "chosen" ? `run:${LAUNCH}` : "",
    });
    const lane = trace.querySelector<HTMLElement>(`[data-span="run:${LAUNCH}"]`)!;
    if (how === "hovered") await userEvent.hover(lane);
    const mark = lane.querySelector(".wf-label > [title]")!;
    expect(mark.textContent).toBe("note");
    expect(getComputedStyle(mark).backgroundColor).toBe(getComputedStyle(trace).backgroundColor);
  });
}
