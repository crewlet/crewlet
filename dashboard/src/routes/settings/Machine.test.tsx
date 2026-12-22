/**
 * What a node's machine is doing, on its page and in its peek: a bar for each
 * thing it can run out of, a line for each thing that moves, and nothing at all
 * for a figure it did not measure.
 */

import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import { MachineCard, cpuInUse, diskInUse, memoryInUse, shareOf } from "./Machine.tsx";
import type { MachineReading } from "~/protocol/types.ts";
import { relTime } from "~/lib/format.ts";

afterEach(cleanup);

const GIB = 1024 ** 3;
const MIB = 1024 ** 2;
const NOW = Date.parse("2026-12-22T12:00:00Z");

/** A reading with every figure a machine can give. */
const whole: MachineReading = {
  at: "2026-12-22T11:59:50Z",
  cpu: {
    cores: 8,
    limited: false,
    used: 3.12,
    iowait: 0.012,
    steal: 0,
    load_average: [3.4, 2.94, 12.6],
  },
  memory: {
    total_bytes: 32 * GIB,
    used_bytes: 12 * GIB,
    available_bytes: 20 * GIB,
    limited: true,
    swap_total_bytes: 2 * GIB,
    swap_used_bytes: 0,
  },
  volumes: [
    {
      mount: "/",
      holds: ["temp", "boxes"],
      total_bytes: 100 * GIB,
      used_bytes: 20 * GIB,
      free_bytes: 75 * GIB,
      read_bytes_per_second: 3 * MIB,
      written_bytes_per_second: 0,
    },
    {
      mount: "/data",
      holds: ["store", "git_cache", "a_newer_thing"],
      total_bytes: 500 * GIB,
      used_bytes: 300 * GIB,
      free_bytes: 100 * GIB,
    },
  ],
  network: { in_bytes_per_second: 2 * MIB, out_bytes_per_second: 512 },
  pressure: { cpu: 0.018, memory: 0, io: 0.25 },
  system: {
    os: "Debian GNU/Linux 12",
    kernel: "Linux 6.8",
    arch: "arm64",
    booted_at: "2026-12-20T12:00:00Z",
  },
};

/** Each bar on screen: its name, its words, and its tone. */
const bars = () =>
  screen.queryAllByRole("meter").map((bar) => {
    const name = document.getElementById(bar.getAttribute("aria-labelledby") ?? "")?.textContent;
    const toned = bar.closest("[data-tone]") ?? bar.querySelector("[data-tone]");
    return [
      bar.getAttribute("aria-label") ?? name,
      bar.getAttribute("aria-valuetext"),
      toned?.getAttribute("data-tone"),
    ];
  });

/** Each line on screen, by its term. */
const said = (container: HTMLElement) =>
  Object.fromEntries(
    [...container.querySelectorAll("dt")].map((term) => [
      term.textContent,
      term.parentElement?.querySelector("dd")?.textContent,
    ]),
  );

// A FULL BAR IS NOT RED: what is wrong on a node is its alarm table's to say,
// so /data at three quarters is drawn as / is. Mutation: leave a bar's tone to
// the kit's own ramp, and /data's turns.
test("each thing the machine can run out of is a bar with its figures, and none is judged", () => {
  render(<MachineCard machine={whole} now={NOW} />);
  expect(bars()).toEqual([
    ["CPU", "3.1 of 8 cores", "quantity"],
    ["Memory", "12 GiB of 32 GiB", "quantity"],
    ["Disk /", "20 GiB of 95 GiB", "quantity"],
    ["Disk /data", "300 GiB of 400 GiB", "quantity"],
  ]);
  expect(screen.getByText("Temporary files, boxes · 3.0 MiB/s read, 0 B/s written")).toBeDefined();
  // A volume whose disk is not counted says what it holds alone, and a thing a
  // newer engine keeps on it is said as it came.
  expect(screen.getByText("Database, git cache, a_newer_thing")).toBeDefined();
  expect(screen.getByText("Debian GNU/Linux 12, Linux 6.8, arm64")).toBeDefined();
});

// EACH BY ITSELF: a node can be held to less memory and to no less CPU.
// Mutation: say it under a figure that is the machine's, and one of these fails.
test.each(["CPU", "Memory"])("%s the node is held to less of says so, and nothing else", (held) => {
  const machine: MachineReading = {
    at: whole.at,
    cpu: { ...whole.cpu!, limited: held === "CPU" },
    memory: { ...whole.memory!, limited: held === "Memory" },
  };
  render(<MachineCard machine={machine} now={NOW} />);
  const under = screen.getAllByText(/^Its own limit/).map((said) => said.parentElement);
  expect(under.map((bar) => bar?.textContent)).toEqual([expect.stringContaining(held)]);
});

// A LIMIT IS NOT ALWAYS THERE TO BE HAD: on a machine, or in a slice, others have
// filled, the node runs out before its own. Mutation: measure it against its
// limit, and a node with no room left is drawn an eighth full.
test("memory others have taken is no room of the node’s", () => {
  const memory = {
    ...whole.memory!,
    total_bytes: 8 * GIB,
    used_bytes: GIB,
    available_bytes: 0.25 * GIB,
  };
  const machine: MachineReading = { at: whole.at, memory };
  render(<MachineCard machine={machine} now={NOW} />);
  expect(bars()).toEqual([["Memory", "1.0 GiB of 1.3 GiB", "quantity"]]);
  expect(shareOf(memoryInUse(machine))).toBeCloseTo(0.8);
  expect(
    screen.getByText("Its own limit is 8.0 GiB, but others have taken part of that."),
  ).toBeDefined();
});

test("what moves and waits on the machine is a line each", () => {
  const { container } = render(<MachineCard machine={whole} now={NOW} />);
  expect(said(container)).toEqual({
    Network: "2.0 MiB/s in, 512 B/s out",
    "Load average": "3.4, 2.9, 13 over 1, 5 and 15 minutes",
    "Work waited for": "a processor 1.8%, memory 0%, a disk 25% of the time",
    "CPU time lost": "1.2% idle, waiting for a disk, 0% taken by its host",
    Swap: "0 B of 2.0 GiB",
    "Up since": relTime(whole.system!.booted_at!, NOW),
  });
});

// ABSENT IS NOT ZERO. A node's first reading has no rates, and a machine that
// counts no pressure never has any: neither is a machine doing nothing.
test("a figure that was not measured has no line and no bar, never a zero", () => {
  const { container } = render(
    <MachineCard machine={{ at: whole.at, cpu: { cores: 1.5, limited: true } }} now={NOW} />,
  );
  expect(bars()).toEqual([]);
  expect(said(container)).toEqual({});
  expect(screen.getByText("1.5 cores")).toBeDefined();
  expect(container.textContent).not.toMatch(/\b0\b/);
  cleanup();

  // A machine with no swap has nothing to say of it either.
  const { memory } = whole;
  const none = render(
    <MachineCard
      machine={{ at: whole.at, memory: { ...memory!, swap_total_bytes: 0 } }}
      now={NOW}
    />,
  );
  expect(said(none.container)).toEqual({});
});

test("a node that is not saying is said to be, with no figure of its own", () => {
  render(<MachineCard now={NOW} />);
  expect(bars()).toEqual([]);
  expect(screen.getByText("This node isn’t saying what its machine is doing")).toBeDefined();
});

// THE TABLE'S DISK IS THE VOLUME THE NODE RUNS OUT OF FIRST, of what the node
// can have: what is kept for root is no room of its own. Mutation: measure a
// volume against its whole size, and the one with nothing left reads 90%.
test("a node's figures in the table are the shares of what it may use", () => {
  expect(shareOf(cpuInUse(whole))).toBeCloseTo(0.39);
  expect(shareOf(memoryInUse(whole))).toBeCloseTo(0.375);
  expect(diskInUse(whole)).toMatchObject({ words: "/data: 300 GiB of 400 GiB" });
  const full = { ...whole.volumes![0]!, mount: "/full", used_bytes: 90 * GIB, free_bytes: 0 };
  const out = diskInUse({ ...whole, volumes: [...whole.volumes!, full] });
  expect(out?.words).toBe("/full: 90 GiB of 90 GiB");
  expect(shareOf(out)).toBe(1);
  for (const none of [cpuInUse, memoryInUse, diskInUse]) {
    expect(shareOf(none(undefined))).toBeNull();
    expect(shareOf(none({ at: whole.at, cpu: { cores: 8, limited: false } }))).toBeNull();
  }
});
