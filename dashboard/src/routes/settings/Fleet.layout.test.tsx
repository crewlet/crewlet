/**
 * THE NODES TABLE AT THE WIDTHS IT IS READ AT: it gives way whole columns, how
 * full each machine is last, and each one it hides is a fact the node's own
 * peek draws.
 *
 * IN A BROWSER, since a column is as wide as its words in the kit's own type.
 * Widths written down for a simulated page fitted a table whose heads had since
 * grown a sort mark.
 *
 * Mutation: swap two columns' `drop`, let the note of what was hidden widen a
 * column again (`.crewlet-data-grid__foot-group`), or take the Machine card out
 * of the peek, and a case fails.
 */
import type { ReactNode } from "react";
import { afterEach, expect, test } from "vitest";
import { page } from "vitest/browser";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { LayoutClient } from "~/test/layout.tsx";
import { laidOut } from "~/test/laidOut.ts";
import { eventually } from "~/test/settle.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import type { FleetBrokerAnswer } from "~/protocol/broker.ts";
import type { FleetAnswer, FleetNode } from "~/protocol/types.ts";
import { Fleet, NodePeek } from "./Fleet.tsx";

const GIB = 1024 ** 3;

const node = (id: string): FleetNode => ({
  id,
  roles: ["ingress", "seats", "workers"],
  broker: "client",
  seats: 7,
  in_flight: 2,
  posture: "serve",
  config_status: "ok",
  config_epoch: 3,
  expires_in: 31,
  started_at: "2020-05-01T08:00:00Z",
  machine: {
    at: "2020-05-01T09:00:00Z",
    cpu: { cores: 8, limited: false, used: 3.1 },
    memory: {
      total_bytes: 32 * GIB,
      used_bytes: 12 * GIB,
      available_bytes: 20 * GIB,
      limited: false,
    },
    volumes: [
      {
        mount: "/data",
        holds: ["store"],
        total_bytes: 900 * GIB,
        used_bytes: 720 * GIB,
        free_bytes: 180 * GIB,
      },
    ],
  },
});

const ANSWER: FleetAnswer = {
  nodes: [node("harness-9"), node("harness-10")],
  seats: [],
  duties: [],
  unplaceable: [],
  unmanned_roles: [],
  away: [],
  removals: [],
  joins: [],
  growth: null,
  this_node: "harness-10",
  target_epoch: 3,
};

// The broker's own panel, under the table: an external cluster's says one line.
const BROKER: FleetBrokerAnswer = {
  node: "harness-10",
  kind: "client",
  external: true,
  nodes: [],
  away: [],
  findings: [],
};

const EVERY_COLUMN = [
  "Node",
  "Roles",
  "Broker",
  "Seats",
  "In flight",
  "CPU",
  "Memory",
  "Disk",
  "Posture",
  "Config",
  "Lease",
  "Up since",
];

let root: Root | null = null;
let host: HTMLElement | null = null;

function unmount() {
  flushSync(() => root?.unmount());
  host?.remove();
  root = null;
  host = null;
}

afterEach(unmount);

/** `screen` in a column `width` wide, settled. */
async function mount(screen: ReactNode, width: number) {
  await page.viewport(1440, 900);
  host = document.createElement("div");
  host.style.cssText = `width: ${width}px;`;
  document.body.append(host);
  root = createRoot(host);
  flushSync(() =>
    root!.render(
      <LayoutClient
        answers={{ fleet: ANSWER, fleet_broker: BROKER }}
        org={{ name: "Acme", roles: [] }}
      >
        <SessionReading>{screen}</SessionReading>
      </LayoutClient>,
    ),
  );
  await eventually(() => expect(host!.textContent).toContain("harness-10"));
  await document.fonts.ready;
  // THE FIT RUNS AFTER EACH COMMIT, one column at a time: let it settle.
  await laidOut();
}

/** The Nodes table in a card `width` wide inside its border: its heads and its foot. */
async function table(width: number) {
  await mount(<Fleet />, width + 2);
  const grid = [...host!.querySelectorAll<HTMLElement>(".crewlet-data-grid")].find((g) =>
    g.querySelector(".crewlet-data-grid__th")?.textContent?.startsWith("Node"),
  )!;
  expect(grid.clientWidth).toBe(width);
  return {
    heads: [...grid.querySelectorAll(".crewlet-data-grid__head > .crewlet-data-grid__th")].map(
      (h) => h.textContent?.trim(),
    ),
    foot: grid.querySelector(".crewlet-data-grid__foot")?.textContent ?? "",
    stacked: grid.hasAttribute("data-stacked"),
  };
}

test("beside a peek it keeps the node, its seats, its posture and its config", async () => {
  const at = await table(486);
  expect(at.stacked).toBe(false);
  expect(at.heads).toEqual(["Node", "Seats", "Posture", "Config"]);
  expect(at.foot).toBe(
    "Hidden to fit: Lease, Broker, Up since, Roles, In flight, Disk, Memory and CPU",
  );
});

test("at a 1280 window it says how full each machine is", async () => {
  const at = await table(746);
  expect(at.heads).toEqual(["Node", "Seats", "CPU", "Memory", "Disk", "Posture", "Config"]);
  expect(at.foot).toBe("Hidden to fit: Lease, Broker, Up since, Roles and In flight");
});

test("at a 1440 window it adds how much each node is doing", async () => {
  const at = await table(906);
  expect(at.heads).toEqual([
    "Node",
    "Seats",
    "In flight",
    "CPU",
    "Memory",
    "Disk",
    "Posture",
    "Config",
  ]);
  expect(at.foot).toBe("Hidden to fit: Lease, Broker, Up since and Roles");
});

test("with the room of a wide window every column is drawn", async () => {
  const at = await table(1300);
  expect(at.heads).toEqual(EVERY_COLUMN);
  expect(at.foot).not.toContain("Hidden to fit");
});

test("squeezed past its columns it stacks into card rows and hides nothing", async () => {
  const at = await table(300);
  expect(at.stacked).toBe(true);
  expect(at.foot).not.toContain("Hidden to fit");
});

// A COLUMN HIDDEN IN FAVOUR OF THE PEEK HAS TO BE IN IT, so opening the node
// answers what its row stopped saying.
test("every column it can give way is one the node's peek carries", async () => {
  const kept = (await table(486)).heads;
  unmount();
  const IN_THE_PEEK: Record<string, string> = {
    Roles: "Roles",
    Broker: "Broker",
    "In flight": "In flight",
    CPU: "CPU",
    Memory: "Memory",
    Disk: "Disk",
    Lease: "Its own lease",
    "Up since": "Up since",
  };
  const hidden = EVERY_COLUMN.filter((column) => !kept.includes(column));
  expect(hidden).toEqual(Object.keys(IN_THE_PEEK));
  await mount(<NodePeek id="harness-10" />, 420);
  for (const column of hidden) expect(host!.textContent, column).toContain(IN_THE_PEEK[column]);
});
