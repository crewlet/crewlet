/**
 * A NODE'S HISTORY AT THE WIDTHS IT IS READ AT: on a phone its charts stand one
 * under the other and nothing of them, a long mount or the dates under a plot, is
 * past the card's edge; on a desktop two stand side by side. Beside a long mount,
 * how much of the disk was in use goes to a line of its own, whole, and ends where
 * every other chart's does.
 *
 * IN A BROWSER, since what fits is as wide as its words in the kit's own type.
 *
 * Mutations: give the charts a fixed width, or keep a disk's name and how much of it
 * was in use on one row, and the phone's case fails; push the figure to the end with a
 * spacer, which stays behind on the name's line, and the desktop's does.
 */
import { afterEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { LayoutClient, overflowing, sidewaysScrollers } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import type { MachineHistoryAnswer, MachineLine } from "~/protocol/types.ts";
import { MachineHistoryCard } from "./MachineHistory.tsx";

/** A size as a history gives it, in MiB. */
const GIB = 1024;
const STEP = 600;
const FROM = Date.parse("2025-12-21T20:30:00Z");
const at = (n: number) => new Date(FROM + n * STEP * 1000).toISOString();

/** A day by the ten minutes, silent for the hour in its middle. */
const steps = Array.from({ length: 144 }, (_, i) => i).filter((i) => i < 70 || i >= 76);
const line = (of: (i: number) => number): MachineLine => ({
  average: steps.map(of),
  highest: steps.map((i) => of(i) * 1.4),
});
const some = (n: number) => steps.map(() => n);

const HISTORY: MachineHistoryAnswer = {
  node: "data-1",
  from: at(0),
  until: at(144),
  step_seconds: STEP,
  kept: { from: at(-2000), until: at(144) },
  at: steps.map(at),
  readings: some(40),
  cpu: { cores: some(16), used: line((i) => 4 + 3 * Math.sin(i / 9)) },
  memory: { room_mib: some(64 * GIB), used_mib: line((i) => (20 + (i % 40) / 3) * GIB) },
  network: {
    in_bytes_per_second: line((i) => 2e6 + 1e6 * Math.sin(i / 5)),
    out_bytes_per_second: line(() => 4e5),
  },
  pressure: {
    cpu: line((i) => 0.05 + 0.04 * Math.sin(i / 7)),
    memory: line(() => 0),
    io: line(() => 0.01),
  },
  crewlet: {
    engine: { cores: line(() => 0.4), memory_mib: line(() => GIB) },
    runs: {
      count: line((i) => (i % 30 > 12 ? 2 : 0)),
      cores: line((i) => (i % 30 > 12 ? 2.5 : 0)),
      memory_mib: line((i) => (i % 30 > 12 ? 6 * GIB : 0)),
    },
    checks: { count: line(() => 0), cores: line(() => 0), memory_mib: line(() => 0) },
  },
  volumes: [
    {
      mount: "/var/lib/containers/storage/volumes/crewlet-data-1/_data",
      holds: ["store", "stream", "git_cache"],
      room_mib: some(900 * GIB),
      used_mib: line((i) => (300 + i) * GIB),
      read_bytes_per_second: line(() => 2e5),
      written_bytes_per_second: line((i) => 3e6 + 2e6 * Math.sin(i / 3)),
    },
  ],
};

let root: Root | null = null;
let host: HTMLElement | null = null;

afterEach(() => {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
});

/** The card in a column `width` wide, settled: the card and its charts. */
async function mount(width: number) {
  await page.viewport(Math.max(width, 400), 900);
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient answers={{ machine_history: HISTORY }} org={{ name: "Acme", roles: [] }}>
        <MachineHistoryCard node="data-1" />
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.querySelectorAll("[data-chart]")).toHaveLength(7));
  await document.fonts.ready;
  await laidOut();
  return {
    card: host.querySelector<HTMLElement>(".crewlet-card")!,
    charts: [...host.querySelectorAll<HTMLElement>("[data-chart]")],
  };
}

/** How many lines each chart's figure beside its name is drawn on. */
const lines = (card: HTMLElement) =>
  [...card.querySelectorAll("[data-said]")].map((said) => {
    const words = document.createRange();
    words.selectNodeContents(said);
    return new Set([...words.getClientRects()].map((r) => r.top)).size;
  });

/** How far short of its chart's edge each of those figures ends. */
const short = (card: HTMLElement) =>
  [...card.querySelectorAll("[data-said]")].map((said) => {
    const chart = said.closest("[data-chart]")!.getBoundingClientRect();
    return Math.round(chart.right - said.getBoundingClientRect().right);
  });

test("on a phone the charts stand in one column and nothing is past the card's edge", async () => {
  const { card, charts } = await mount(343);
  expect(lines(card)).toEqual([1, 1, 1]);
  expect(short(card)).toEqual([0, 0, 0]);
  expect(overflowing(card)).toEqual([]);
  expect(sidewaysScrollers(card)).toEqual([]);
  expect(new Set(charts.map((c) => c.getBoundingClientRect().left)).size).toBe(1);
});

test("on a desktop two charts stand side by side, each inside the card", async () => {
  const { card, charts } = await mount(1100);
  expect(lines(card)).toEqual([1, 1, 1]);
  expect(short(card)).toEqual([0, 0, 0]);
  expect(overflowing(card)).toEqual([]);
  const [first, second, third] = charts.map((c) => c.getBoundingClientRect());
  expect(first!.top).toBe(second!.top);
  expect(third!.top).toBeGreaterThan(first!.top);
});
