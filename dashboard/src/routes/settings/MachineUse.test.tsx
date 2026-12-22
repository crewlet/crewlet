/**
 * What is using a node's machine: the engine, each run by its agent, each check,
 * and what is left as everything else's, never a figure nobody measured.
 */

import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";

import { MachineUseCard, machineUsers } from "./MachineUse.tsx";
import { Router } from "~/app/router.tsx";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { MachineReading } from "~/protocol/types.ts";

afterEach(cleanup);

const GIB = 1024 ** 3;

const machine: MachineReading = {
  at: "2026-12-22T11:59:50Z",
  cpu: { cores: 8, limited: false, used: 5 },
  memory: {
    total_bytes: 32 * GIB,
    used_bytes: 20 * GIB,
    available_bytes: 12 * GIB,
    limited: false,
  },
  crewlet: {
    engine: { cores: 0.42, memory_bytes: 1 * GIB },
    runs: { count: 2, cores: 2, memory_bytes: 9 * GIB },
    checks: { count: 1, cores: 1.5, memory_bytes: 2 * GIB },
    boxes: [
      { box: "b1", agent: "dana", turn_id: "t1", cores: 1.75, memory_bytes: 6 * GIB },
      { box: "b2", agent: "lee", turn_id: "t2", cores: 0.25, memory_bytes: 3 * GIB },
      { box: "b3", check: "lint", cores: 1.5, memory_bytes: 2 * GIB },
    ],
  },
};

/** The card as a page shows it. */
function show(reading: MachineReading | undefined) {
  const store = new Store();
  return render(
    <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
      <Router>
        <MachineUseCard machine={reading} />
      </Router>
    </ClientContext.Provider>,
  );
}

/** Each row on screen, by its cells' text, the head left out. */
const rows = () =>
  screen
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((c) => c.textContent),
    );

// ONE LIST, THE MOST MEMORY FIRST, so what fills a machine is its first line
// whoever it is: a run by its agent, leading to its executor, a check by its name, the engine
// itself, or a program that is none of Crewlet's.
test("everything using the machine is a row, the most memory first", () => {
  show(machine);
  expect(rows()).toEqual([
    ["Everything else", "1.1", "8.0 GiB"],
    [expect.stringContaining("dana"), "1.8", "6.0 GiB"],
    [expect.stringContaining("lee"), "0.25", "3.0 GiB"],
    ["The lint check", "1.5", "2.0 GiB"],
    ["The engine", "0.42", "1.0 GiB"],
  ]);
  const links = screen.getAllByRole("link").map((a) => a.getAttribute("href"));
  expect(links).toEqual(["t1", "t2"].map((id) => peekHref({ kind: "run", id })));
});

// WHAT IS LEFT IS NOBODY'S WHERE A PART OF IT IS UNKNOWN: a box that could not say, or
// boxes the node could not list; and a node held to a limit reads its own use alone.
// Mutation: take an unmeasured part for zero, and a run is counted as a stranger's
// program.
test("everything else is a figure only where every part of it was measured", () => {
  const { cpu, memory, crewlet } = machine;
  const elseOf = (reading: MachineReading) => machineUsers(reading).find((u) => u.key === "else");
  const [first, ...others] = crewlet!.boxes!;
  const silent = { box: first!.box, agent: "dana", turn_id: "t1", memory_bytes: 6 * GIB };
  expect(
    elseOf({ ...machine, crewlet: { ...crewlet!, boxes: [silent, ...others] } }),
  ).toMatchObject({ cores: undefined, memory_bytes: 8 * GIB });
  const unlisted = { ...machine, crewlet: { engine: crewlet!.engine! } };
  expect(machineUsers(unlisted).map((u) => [u.words, u.memory_bytes])).toEqual([
    ["The engine", 1 * GIB],
    ["Its boxes", undefined],
    ["Everything else", undefined],
  ]);
  expect(elseOf({ ...machine, cpu: { ...cpu!, limited: true } })).toMatchObject({
    cores: undefined,
    memory_bytes: 8 * GIB,
  });
  expect(
    elseOf({
      ...machine,
      cpu: { ...cpu!, limited: true },
      memory: { ...memory!, limited: true },
    }),
  ).toBeUndefined();
  // Read a moment apart, the parts can be more than the whole.
  expect(elseOf({ ...machine, cpu: { ...cpu!, used: 3 } })).toMatchObject({ cores: 0 });
});

test("the boxes a node with many does not name are one row of what they use together", () => {
  const { crewlet } = machine;
  const many = { ...crewlet!, runs: { count: 5, cores: 2.5, memory_bytes: 9.5 * GIB } };
  expect(machineUsers({ ...machine, crewlet: many }).find((u) => u.key === "unlisted")).toEqual({
    key: "unlisted",
    words: "3 more boxes",
    cores: 0.5,
    memory_bytes: 0.5 * GIB,
  });
});

test("a node that does not say what it uses has no such list", () => {
  const { container } = show(undefined);
  expect(container.textContent).toBe("");
  cleanup();
  const { crewlet: _, ...older } = machine;
  expect(show(older).container.textContent).toBe("");
});
