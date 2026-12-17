/**
 * A TURN'S TRACE, LAID OUT: which of a lane's words give way as its label
 * narrows. What a lane says is `Waterfall.test.tsx`'s.
 */
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";

import { buildWaterfall } from "~/lib/waterfall.ts";
import { InertWebSocket, LayoutClient, ellipsed } from "~/test/layout.tsx";
import { phaseRecord } from "~/test/phaseRecord.ts";
import { Waterfall } from "./Waterfall.tsx";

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
async function mount(width: number): Promise<void> {
  await page.viewport(width, 900);
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px; container: page / inline-size;`;
  document.body.append(host);
  const now = Date.parse("2026-12-05T14:05:00Z");
  const model = buildWaterfall({ events: [], phases: PHASES, now, running: true, parked: false });
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{}} org={{ name: "Acme", roles: [] }}>
        <Waterfall
          model={model}
          phases={PHASES}
          marks={[]}
          agent="SRE"
          selected=""
          onSelect={() => {}}
          now={now}
          turnId="turn-1"
        />
      </LayoutClient>,
    ),
  );
  await document.fonts.ready;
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
