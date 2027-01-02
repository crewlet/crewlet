/**
 * What a node's machine did, on its page: each thing in use as a share of what
 * there was of it then, a gap where nobody measured, and nothing at all for a
 * figure the machine does not give; and the nodes that are gone, whose history is
 * all there is left of them.
 */

import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";
import type { ReactNode } from "react";

import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { fmtAt } from "~/lib/format.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import type { FleetAnswer, MachineHistoryAnswer, MachineLine } from "~/protocol/types.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { GoneNode, GoneNodes } from "./GoneNodes.tsx";
import { MachineHistoryCard, machineCharts, stretches } from "./MachineHistory.tsx";

afterEach(() => {
  cleanup();
  location.hash = "#/";
});

/** A size as a history gives it, in MiB. */
const GIB = 1024;
const MINUTE = 60_000;
const START = Date.parse("2026-12-22T11:00:00Z");
const minute = (n: number) => new Date(START + n * MINUTE).toISOString();

/** A figure that was `values` on average, and twice that at its highest. */
const line = (...values: (number | null)[]): MachineLine => ({
  average: values,
  highest: values.map((v) => (v === null ? null : v * 2)),
});

/** Four minutes of a machine that lost half its processors, was silent for the fourth, and came back. */
const history: MachineHistoryAnswer = {
  node: "core-1",
  from: minute(0),
  until: minute(60),
  step_seconds: 60,
  kept: { from: minute(-600), until: minute(60) },
  at: [minute(0), minute(1), minute(2), minute(4)],
  readings: [4, 4, 4, 2],
  cpu: { cores: [8, 8, 4, 4], used: line(1, 2, 0.5, null) },
  memory: {
    room_mib: [16 * GIB, 16 * GIB, 16 * GIB, 16 * GIB],
    used_mib: line(2 * GIB, 3 * GIB, 6 * GIB, 4 * GIB),
  },
  pressure: { io: line(0.01, 0, 0.2, 0.4) },
  crewlet: {
    engine: { cores: line(0.4, 0.4, 0.4, 0.4) },
    runs: { count: line(0.5, 1, 0, 0), cores: line(0.8, 1.6, 0, 0) },
    checks: { count: line(0, 0, 0, 0), cores: line(0, 0.4, 0, null) },
  },
  volumes: [
    {
      mount: "/data",
      holds: ["store"],
      room_mib: [100 * GIB, 100 * GIB, 100 * GIB, 100 * GIB],
      used_mib: line(10 * GIB, 10 * GIB, 20 * GIB, 20 * GIB),
      written_bytes_per_second: line(1024, 2048, 1024, 0),
    },
  ],
};

/** The lines of one chart of `h`, each by its name. */
function linesOf(h: MachineHistoryAnswer, id: string) {
  const chart = machineCharts(h).find((c) => c.id === id);
  return chart && Object.fromEntries(chart.lines.map((l) => [l.name, l.values]));
}

describe("a machine's charts", () => {
  // Mutations: take the share of the newest processors for every step, and the first
  // minutes read twice as full; draw the average as the highest, and a minute at the
  // limit is lost in a step of hours.
  test("draw what was in use as a share of what there was then, with Crewlet's part of it", () => {
    expect(linesOf(history, "cpu")).toEqual({
      Highest: [25, 50, 25, null],
      Average: [12.5, 25, 12.5, null],
      "Runs and checks": [10, 25, 0, null],
      Engine: [5, 5, 10, 10],
    });
    const said = (id: string) => machineCharts(history).find((c) => c.id === id)?.said;
    expect(said("cpu")).toBe("Up to 4 of 8 cores");
    expect(said("memory")).toBe("Up to 12 GiB of 16 GiB");
    expect(said("disk /data")).toBe("Up to 40 GiB of 100 GiB");
    expect(linesOf(history, "disk /data")).toEqual({ "In use": [20, 20, 40, 40] });
  });

  // A figure nobody measured is no zero: its line is left out, and a chart with none.
  //
  // Mutation: read a figure that is absent, or null, as 0.
  test("leave out what nobody measured", () => {
    expect(machineCharts(history).map((c) => c.id)).toEqual([
      "cpu",
      "memory",
      "boxes",
      "waited",
      "disk /data",
      "traffic /data",
    ]);
    expect(linesOf(history, "memory")).toEqual({
      Highest: [25, 37.5, 75, 50],
      Average: [12.5, 18.75, 37.5, 25],
    });
    expect(Object.keys(linesOf(history, "waited")!)).toEqual(["For a disk"]);
    expect(Object.keys(linesOf(history, "traffic /data")!)).toEqual(["Written"]);
    // The runs alone are not what the runs and the checks used.
    const unread = { ...history, crewlet: { ...history.crewlet, checks: undefined } };
    expect(Object.keys(linesOf(unread, "cpu")!)).toEqual(["Highest", "Average", "Engine"]);
    expect(machineCharts({ ...history, cpu: { cores: [8, 8, 4, 4] } })[0]!.id).toBe("cpu");
    expect(
      machineCharts({ ...history, cpu: undefined, crewlet: undefined }).map((c) => c.id),
    ).not.toContain("cpu");
  });

  // Mutation: join the points on either side of a step nobody measured, and a node
  // that was down is drawn as one that ran on.
  test("break a line where the node was silent, or could not read that figure", () => {
    const at = history.at.map((t) => Date.parse(t));
    const drawn = (values: (number | null)[]) =>
      stretches({ id: "l", name: "L", color: "c", values }, at, MINUTE).map((s) =>
        s.points.map((p) => [(p.t - START) / MINUTE, p.v]),
      );
    expect(drawn([1, 2, 3, 4])).toEqual([
      [
        [0, 1],
        [1, 2],
        [2, 3],
      ],
      [[4, 4]],
    ]);
    expect(drawn([1, null, 3, null])).toEqual([[[0, 1]], [[2, 3]]]);
    expect(drawn([null, null, null, null])).toEqual([]);
  });
});

describe("a node's history", () => {
  type Asked = { what: string; params?: Record<string, unknown> };
  type Answer = (params: Record<string, unknown>) => Promise<unknown>;

  /** `ui` over an engine that answers each question from `answers`, and what it was asked. */
  function mount(ui: ReactNode, answers: Record<string, Answer>) {
    const asked: Asked[] = [];
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: unknown }).query = (
      what: string,
      params: Record<string, unknown> = {},
    ) => {
      asked.push({ what, params });
      return answers[what]?.(params) ?? new Promise(() => {});
    };
    const view = render(
      <ClientContext.Provider value={{ store, socket }}>
        <Router>{ui}</Router>
      </ClientContext.Provider>,
    );
    return { ...view, asked };
  }

  const now = START + 90 * MINUTE;
  const kept = [
    { node: "gone-1", from: minute(-600), until: minute(-60) },
    { node: "core-1", from: minute(-600), until: minute(60) },
  ];
  const refuse = (code: string) => () => Promise.reject(new QueryError(code));

  // Mutation: keep the first window's question once another is picked, or name a line
  // once for every stretch it is drawn in.
  test("opens on the last day, and reads the window picked", async () => {
    const { asked, container } = mount(<MachineHistoryCard node="core-1" />, {
      machine_history: ({ window }) =>
        Promise.resolve(window === "day" ? history : { ...history, step_seconds: 3600 }),
    });
    const told = (steps: string) =>
      `${fmtAt(minute(0), Date.now())} to ${fmtAt(minute(60), Date.now())}, in steps of ${steps}`;
    expect(await screen.findByText(told("1 minute"))).toBeDefined();
    expect(asked.map((a) => a.params)).toEqual([{ node: "core-1", window: "day" }]);
    const charts = [...container.querySelectorAll<HTMLElement>("[data-chart]")];
    expect(charts.map((c) => c.dataset.chart)).toEqual(machineCharts(history).map((c) => c.id));
    const legend = within(charts[0]!).getAllByRole("listitem");
    expect(legend.map((i) => i.textContent)).toEqual([
      "Highest",
      "Average",
      "Runs and checks",
      "Engine",
    ]);
    fireEvent.click(screen.getByRole("radio", { name: "Week" }));
    expect(await screen.findByText(told("1 hour"))).toBeDefined();
    expect(asked.at(-1)!.params).toEqual({ node: "core-1", window: "week" });
  });

  // Mutation: draw the absence as a refusal, or the picker over it.
  test("says so where nothing is kept", async () => {
    mount(<MachineHistoryCard node="new-1" />, { machine_history: refuse("not_found") });
    expect(await screen.findByText("Nothing is kept of this machine yet")).toBeDefined();
    expect(screen.queryByRole("radio")).toBeNull();
  });

  // Mutation: list every node with a history, or none.
  test("lists the nodes that are gone, each by when it was last heard of", async () => {
    const answers = { machine_histories: () => Promise.resolve({ nodes: kept, total: 2 }) };
    const { container } = mount(<GoneNodes known={[{ id: "core-1" }]} now={now} />, answers);
    expect(await screen.findByText("gone-1")).toBeDefined();
    expect(screen.queryByText("core-1")).toBeNull();
    const link = container.querySelector<HTMLAnchorElement>('a[href*="gone-1"]');
    expect(link?.getAttribute("href")).toBe("#/settings/nodes/gone-1");
    cleanup();
    const all = mount(<GoneNodes known={kept.map((n) => ({ id: n.node }))} now={now} />, answers);
    await afterMicrotasks();
    expect(all.asked).toHaveLength(1);
    expect(all.container.textContent).toBe("");
  });

  // Mutation: open it on the day, and its last hour is a twenty-fourth of the plot;
  // answer it as a node that never was; or answer a history that couldn't be read as
  // one there is none of.
  test("is all there is of a node that is gone, opened on its last hour", async () => {
    /** What the page is given of a node that no list and no alarm names. */
    const nothing = {
      answer: { nodes: [], away: [], removals: [], joins: [], growth: null } as unknown as FleetAnswer,
      notes: null,
      actions: null,
      now,
      none: <p>no such node</p>,
    };
    const gone = mount(<GoneNode id="gone-1" {...nothing} />, {
      machine_history: () => Promise.resolve({ ...history, node: "gone-1" }),
    });
    expect(await screen.findByText("Up to 4 of 8 cores")).toBeDefined();
    expect(gone.asked).toEqual([
      { what: "machine_history", params: { node: "gone-1", window: "hour" } },
    ]);
    expect(screen.getByText("gone")).toBeDefined();
    expect(screen.queryByText("no such node")).toBeNull();
    cleanup();
    const never = mount(<GoneNode id="never-1" {...nothing} />, {
      machine_history: refuse("not_found"),
    });
    expect(await screen.findByText("no such node")).toBeDefined();
    expect(never.container.textContent).toBe("no such node");
    cleanup();
    const unread = mount(<GoneNode id="gone-1" {...nothing} />, {
      machine_history: refuse("unavailable"),
    });
    expect(await screen.findByText("no such node")).toBeDefined();
    expect(unread.container.textContent).not.toBe("no such node");
  });
});
