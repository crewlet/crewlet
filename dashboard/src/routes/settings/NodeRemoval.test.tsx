/**
 * Removing a node and having it back, on the screens that offer either: what the engine's check of it
 * says, what is asked for then, and what the fleet shows of a node that somebody removed.
 */

import { act, cleanup, fireEvent, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";

import type { AwayNode, NodeRemoval, NodeRemovalSaid } from "~/contract/fleet.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import type { FleetAnswer } from "~/protocol/index.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineAnswer, mountSettings, stubEngine } from "~/test/settingsScreen.tsx";
import { toastText } from "~/testing.tsx";
import { Fleet, NodePeek } from "./Fleet.tsx";
import { fleetOf, NODE, type Reply } from "./nodeSettingsFixtures.ts";

const AT = "2026-12-24T12:00:00Z";

function removal(over: Partial<NodeRemoval> = {}): NodeRemoval {
  return {
    node: NODE,
    step: "moving",
    by: "ada",
    by_kind: "human",
    at: AT,
    now: false,
    without_roles: false,
    without_copies: false,
    stays_out: over.step === "leaving" || over.step === "out",
    copies: 3,
    since: AT,
    ...over,
  };
}

/** What the engine says of core-1's removal: that others are given three copies first. */
function said(over: Partial<NodeRemovalSaid> = {}): NodeRemovalSaid {
  return {
    removal: removal(),
    again: false,
    runs: true,
    bytes: 3 * 2 ** 30,
    warnings: [],
    ...over,
  };
}

const down = (over: Partial<AwayNode> = {}): AwayNode => ({
  node: NODE,
  peer: "p-1",
  reason: "stop",
  state: "stopped",
  by: "ada",
  since: AT,
  in_flight: 0,
  overdue: false,
  ...over,
});

/** The fleet with core-1 removed as `over` has it: at work still, or down with what is known of that. */
const removed = (over: Partial<NodeRemoval> = {}, away?: AwayNode[]): FleetAnswer => {
  const fleet = fleetOf(away, { removals: [removal(over)] });
  return away ? { ...fleet, nodes: fleet.nodes.filter((n) => n.id !== NODE) } : fleet;
};

type Asked = [to: string, how: Record<string, string>];

/**
 * The engine, which answers what is asked about a removal with the next of `replies`, and what that was.
 * It knows no session: what the reader holds is the viewer's.
 */
function engine(...replies: Reply[]): Asked[] {
  const asked: Asked[] = [];
  stubEngine(({ method, path }) => {
    const { pathname, searchParams } = new URL(path, "http://engine.test");
    if (method === "GET") return engineAnswer({}, 404);
    const [status, body] =
      replies[asked.push([`${method} ${pathname}`, Object.fromEntries(searchParams)]) - 1]!;
    return engineAnswer(body, status);
  });
  return asked;
}

const REMOVE = `POST /fleet/remove/${NODE}`;
const READMIT = `POST /fleet/readmit/${NODE}`;
/** What each request says at the least, and what a check of a removal does. */
const named = { confirm: NODE };
const looks = { ...named, dry_run: "true" };

/** The list of the nodes, whose way to a page beside it asks the frame who reads it. */
const list = (
  <SessionReading>
    <Fleet />
  </SessionReading>
);

/** Opens core-1's page, or `ui`, over what the fleet answers each time it is asked. */
async function open(
  fleet: () => FleetAnswer = () => fleetOf(),
  ui = <Fleet node={NODE} />,
  more: Record<string, unknown> = {},
) {
  const { asked } = mountSettings(ui, { fleet, ...more }, { hash: `#/settings/nodes/${NODE}` });
  await afterMicrotasks();
  return { reads: () => asked.filter((what) => what === "fleet").length };
}

const button = (name: string) => screen.queryByRole("button", { name });
const dialog = () => screen.getByRole("alertdialog", { name: `Remove ${NODE}?` });
const confirm = () => within(dialog()).getByRole("button", { name: "Remove" });
const held = () => confirm().getAttribute("aria-disabled") === "true";

async function press(what: HTMLElement | null) {
  fireEvent.click(what!);
  await afterMicrotasks();
}

/** Ticks the dialog's choice called `label`, or takes the tick away. */
const tick = (label: string) => press(within(dialog()).getByText(label));

beforeEach(() => void engine());

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

describe("removing a node", () => {
  // NOTHING IS DONE BEFORE SOMEBODY HAS READ WHAT IT COMES TO, by the engine's own check: what others
  // are given, and what to know beforehand.
  //
  // Mutations: ask for the removal itself at first; let it be asked for while the engine looks, or say
  // nothing of what it found; leave its warnings out; say that work is waited for where it isn't.
  test("is looked at by the engine first, and asked for once somebody confirms", async () => {
    const warning = "Only core-2 is left to keep the company's data then.";
    const asked = engine([200, said({ warnings: [warning] })], [202, said()]);
    const { reads } = await open();
    fireEvent.click(button("Remove")!);
    expect(held()).toBe(true);
    expect(dialog().textContent).toContain("The engine looks at what that comes to first.");
    await afterMicrotasks();
    expect(asked).toEqual([[REMOVE, looks]]);
    expect(dialog().textContent).toContain("Other nodes are given 3 copies of what it keeps first");
    expect(dialog().textContent).toContain("Then it finishes its work and goes down");
    expect(within(dialog()).getByText(warning)).toBeDefined();
    expect(within(dialog()).queryByText("Remove it all the same")).toBeNull();
    expect(held()).toBe(false);

    await tick("Don’t wait for its work");
    expect(dialog().textContent).toContain("Then it ends the work it runs and goes down");
    const before = reads();
    await press(confirm());
    expect(asked.slice(1)).toEqual([[REMOVE, { ...named, now: "true" }]]);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(toastText()).toContain(`${NODE} is being removed`);
    expect(toastText()).toContain("Other nodes are given 3 copies of what it keeps first.");
    expect(reads()).toBeGreaterThan(before);
  });

  const needed = (detail: string, unless?: string) => ({
    error: "node_needed",
    message: "The company needs this node.",
    detail,
    hint: "put that right first",
    unless,
  });
  const role = "only core-1 has the role gitlet";
  const copy = "core-1 is down, and nothing else has a copy of ORDERS";

  // THE ENGINE SAYS WHAT IT GOES PAST A REFUSAL WITHOUT, and that alone is offered, with what it costs:
  // offered beside every refusal, something would be ticked that can't change it, or given up that
  // nobody was told of. What goes without anything is looked at anew, since it comes to something else.
  //
  // Mutations: offer it after every refusal, or before any; ask for the one loss where the engine names
  // the other, or say its cost; let a removal be asked for that the engine has refused; make one that
  // goes without something with no check of it.
  test("that the engine refuses says why, and goes without a thing only where that gets past it", async () => {
    engine([409, needed("only core-1 has the role workers")]);
    await open();
    await press(button("Remove"));
    expect(within(dialog()).getByText("only core-1 has the role workers")).toBeDefined();
    expect(within(dialog()).queryByText("Remove it all the same")).toBeNull();
    expect(held()).toBe(true);
    cleanup();
    engine([409, needed("what only a newer node knows", "without_history")]);
    await open();
    await press(button("Remove"));
    expect(within(dialog()).queryByText("Remove it all the same")).toBeNull();
    cleanup();

    for (const [why, unless, costs] of [
      [role, "without_roles", /^What only it does for the company isn’t done/],
      [copy, "without_copies", /^What only it has is lost for good/],
    ] as const) {
      const asked = engine([409, needed(why, unless)], [200, said()], [202, said()]);
      await open();
      await press(button("Remove"));
      expect(held()).toBe(true);
      expect(within(dialog()).getByText(costs)).toBeDefined();
      await tick("Remove it all the same");
      expect(within(dialog()).queryByText(why)).toBeNull();
      expect(held()).toBe(false);
      await press(confirm());
      expect(asked).toEqual([
        [REMOVE, looks],
        [REMOVE, { ...looks, [unless]: "true" }],
        [REMOVE, { ...named, [unless]: "true" }],
      ]);
      cleanup();
    }
  });

  // A NODE THAT DIES WHILE SOMEBODY LOOKS has something else to lose, and what was given up says
  // nothing of that.
  //
  // Mutation: go on offering, or asking for, the loss that was ticked before.
  test("that comes to lose something else asks for that by its own name", async () => {
    const asked = engine(
      [409, needed(role, "without_roles")],
      [409, needed(copy, "without_copies")],
      [200, said({ runs: false })],
    );
    await open();
    await press(button("Remove"));
    await tick("Remove it all the same");
    expect(within(dialog()).getByText(copy)).toBeDefined();
    expect(within(dialog()).queryByText(/^What only it does/)).toBeNull();
    expect(held()).toBe(true);
    await tick("Remove it all the same");
    expect(asked.at(-1)).toEqual([REMOVE, { ...looks, without_copies: "true" }]);
    expect(held()).toBe(false);
  });

  // WHAT NOBODY ANSWERED MAY HAVE BEEN DONE, but a check does nothing whatever became of it.
  //
  // Mutation: say of either what is true of the other.
  test("that nobody answered may be under way, and a check that nobody answered is not", async () => {
    const lost = () => within(dialog()).queryByText(/^The fleet may see to it all the same/);
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.reject(new TypeError("network"))),
    );
    await open();
    await press(button("Remove"));
    expect(dialog().textContent).toContain("Nothing is done yet.");
    expect(lost()).toBeNull();
    expect(held()).toBe(true);
    cleanup();

    let asked = 0;
    vi.stubGlobal(
      "fetch",
      vi.fn(() =>
        asked++ === 0
          ? Promise.resolve(engineAnswer(said(), 200))
          : Promise.reject(new TypeError("network")),
      ),
    );
    await open();
    await press(button("Remove"));
    await press(confirm());
    expect(lost()).not.toBeNull();
  });

  // ONE UNDER WAY IS ASKED FOR ONCE MORE to wait for less, by the same dialog.
  //
  // Mutations: let it be asked for with nothing new, or with a loss that there isn't; offer not to wait
  // where nothing is waited for any more, or to go without what doesn't hold it up.
  test("that is under way can be told to wait for less, and to nothing it does already", async () => {
    const again = said({ removal: removal({ waits: "core-2 is full" }), again: true });
    const asked = engine([200, again], [202, again]);
    await open(() => removed({ waits: "core-2 is full" }));
    await press(button("Remove"));
    expect(dialog().textContent).toContain("It’s being removed already.");
    expect(dialog().textContent).toContain("It waits: core-2 is full.");
    expect(held()).toBe(true);
    await tick("Don’t wait for its work");
    expect(held()).toBe(false);
    await press(confirm());
    expect(asked).toEqual([
      [REMOVE, looks],
      [REMOVE, { ...named, now: "true" }],
    ]);
    cleanup();

    const gone = (without_copies: boolean) =>
      said({ removal: removal({ step: "leaving", without_copies }), again: true });
    const waits = { step: "leaving", waits: copy, unless: "without_copies" };
    engine([200, said({ removal: removal(waits), again: true })], [200, gone(false)]);
    await open(() => removed(waits, [down()]));
    await press(button("Remove"));
    await tick("Remove it all the same");
    expect(held()).toBe(true);
    cleanup();
    engine([200, said({ removal: removal(waits), again: true })], [200, gone(true)]);
    await open(() => removed(waits, [down()]));
    await press(button("Remove"));
    await tick("Remove it all the same");
    expect(held()).toBe(false);
    cleanup();

    const offers = async (over: Partial<NodeRemoval>) => {
      engine([200, said({ removal: removal(over), again: true })]);
      await open(() => removed(over));
      await press(button("Remove"));
      const offered = ["Don’t wait for its work", "Remove it all the same"].filter(
        (label) => within(dialog()).queryByText(label) !== null,
      );
      cleanup();
      return offered;
    };
    expect(await offers({ now: true })).toEqual([]);
    expect(await offers({ now: true, waits: "core-2 is full" })).toEqual([]);
    expect(await offers({ now: true, waits: role, unless: "without_roles" })).toEqual([
      "Remove it all the same",
    ]);
    expect(await offers({ waits: "core-2 is full" })).toEqual(["Don’t wait for its work"]);
  });

  // Mutations: offer not to wait for the work of a node that is down; say of every node that it serves
  // the page, or of none.
  test("says what becomes of the page, and waits for no work of a node that is down", async () => {
    const here = /^It serves this page/;
    engine([200, said()]);
    await open();
    await press(button("Remove"));
    expect(within(dialog()).queryByText(here)).toBeNull();
    cleanup();
    engine([200, said()]);
    await open(() => fleetOf([], { this_node: NODE }));
    await press(button("Remove"));
    expect(within(dialog()).getByText(here)).toBeDefined();
    cleanup();
    engine([200, said({ runs: false, removal: removal({ copies: 0 }) })]);
    await open(() => ({ ...fleetOf([down()]), nodes: fleetOf().nodes.slice(1) }));
    await press(button("Remove"));
    expect(dialog().textContent).toContain("It’s down already, and nobody can start it");
    expect(within(dialog()).queryByText("Don’t wait for its work")).toBeNull();
  });

  // THE BROKER COUNTS A NODE THAT DIED LONG AFTER everything else has let go of it, so its panel leads
  // to the same removal, over the list.
  //
  // Mutation: leave the dialog off the list, and that button does nothing.
  test("is asked for from the broker's panel too", async () => {
    const asked = engine([200, said({ runs: false })]);
    const dead = { kind: "dead_member", node: NODE, peer: "p-1", detail: "no live node is it" };
    const fleet_broker = {
      node: "core-2",
      kind: "member",
      group: {
        cluster: "acme",
        leader: "core-2",
        peers: [{ name: NODE, peer: "p-1", current: false, offline: true, active: null }],
      },
      group_from: "core-2",
      nodes: [],
      away: [],
      findings: [dead],
    };
    await open(() => ({ ...fleetOf(), nodes: fleetOf().nodes.slice(1) }), list, { fleet_broker });
    await press(button("Remove the node"));
    expect(dialog()).toBeDefined();
    expect(asked).toEqual([[REMOVE, looks]]);
  });
});

describe("having a node back", () => {
  // Mutations: ask for it without a question; say of a node with nothing to start it that it is
  // started, or of one that is still going down that it only runs on; keep why it was refused to
  // itself.
  test("is asked first, says what starts it, and why it can't be had", async () => {
    const asked = engine([202, removal({ step: "returning" })]);
    await open(() => removed({ step: "out", copies: 0 }, [down()]));
    await press(button("Have it back"));
    expect(asked).toEqual([]);
    const back = () => screen.getByRole("dialog", { name: `Have ${NODE} back?` });
    expect(back().textContent).toContain("Its engine is started for that.");
    await press(within(back()).getByRole("button", { name: "Have it back" }));
    expect(asked).toEqual([[READMIT, named]]);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(toastText()).toContain(`${NODE} is coming back`);
    cleanup();

    const none = { error: "node_not_removed", message: "Nobody removed this node." };
    engine([404, none]);
    await open(() => removed({ step: "out", copies: 0 }, []));
    await press(button("Have it back"));
    expect(back().textContent).toContain("Once you have done this, start it on its machine.");
    await press(within(back()).getByRole("button", { name: "Have it back" }));
    expect(within(back()).getByText("Nobody removed this node.")).toBeDefined();
    cleanup();

    const ends = down({ state: "draining", in_flight: 2 });
    const caught = "It may run again, and counts again once it has caught up with the others.";
    for (const [fleet, says] of [
      [
        fleetOf([ends], { removals: [removal({ step: "stopping" })] }),
        `${caught} It’s still going down, so it restarts.`,
      ],
      [removed(), caught],
    ] as const) {
      await open(() => fleet);
      await press(button("Have it back"));
      expect(within(back()).getByText(says)).toBeDefined();
      cleanup();
    }
  });
});

describe("a node that somebody removed", () => {
  const ORDERS = ["Restart", "Drain", "Stop", "Start"];
  const offered = () => [...ORDERS, "Remove", "Have it back"].filter((name) => button(name));

  // NOBODY CAN START ONE THAT IS OUT, nor keep one up that goes down for it: each order would be
  // refused. One whose copies are still on their way works like any other.
  //
  // Mutations: offer an order that the engine refuses; hide them from one that works or that comes
  // back; offer to remove one that is out, or to have back one that comes back already.
  test("is offered only what can be done with it, on its page and in its peek", async () => {
    const can = async (fleet: FleetAnswer) => {
      const both = [];
      for (const ui of [<Fleet key="page" node={NODE} />, <NodePeek key="peek" id={NODE} />]) {
        await open(() => fleet, ui);
        both.push(offered());
        cleanup();
      }
      expect(both[1]).toEqual(both[0]);
      return both[0];
    };
    expect(await can(fleetOf())).toEqual(["Restart", "Drain", "Stop", "Remove"]);
    expect(await can(removed())).toEqual(["Restart", "Drain", "Stop", "Remove", "Have it back"]);
    expect(await can(removed({ step: "stopping" }))).toEqual(["Remove", "Have it back"]);
    expect(await can(removed({ stays_out: true }))).toEqual(["Remove", "Have it back"]);
    expect(await can(removed({ step: "leaving" }, [down()]))).toEqual(["Remove", "Have it back"]);
    expect(await can(removed({ step: "out" }, [down()]))).toEqual(["Have it back"]);
    expect(await can(removed({ step: "out" }, []))).toEqual(["Have it back"]);
    expect(await can(removed({ step: "returning" }, [down()]))).toEqual(["Start", "Remove"]);
    expect(await can(removed({ step: "returning" }))).toEqual([
      "Restart",
      "Drain",
      "Stop",
      "Remove",
    ]);
  });

  // WHAT IT WAITS FOR IS WHAT SOMEBODY MAY HAVE TO SEE TO, and that a node which was removed is
  // stopped is no news of it.
  //
  // Mutations: leave the note off either; leave out who asked; say of one that is out that it can be
  // started; leave out what a node on its way down still does.
  test("says how far it is over the rest of its page and its peek, and who asked", async () => {
    for (const ui of [<Fleet key="page" node={NODE} />, <NodePeek key="peek" id={NODE} />]) {
      await open(() => removed({ waits: "core-2 is full" }), ui);
      expect(screen.getByText(/It waits: core-2 is full\.$/)).toBeDefined();
      expect(screen.getByText(/^Asked for by ada, /)).toBeDefined();
      expect(screen.getByText("being removed")).toBeDefined();
      cleanup();
      await open(() => removed({ step: "out" }, [down()]), ui);
      expect(screen.getByText(/^It’s down, and nobody can start it/)).toBeDefined();
      expect(screen.getByText("removed")).toBeDefined();
      expect(screen.queryByText("stopped")).toBeNull();
      expect(screen.queryByText(/Stopped by/)).toBeNull();
      cleanup();
      const ends = down({ state: "draining", in_flight: 2 });
      const fleet = fleetOf([ends], { removals: [removal({ step: "stopping" })] });
      await open(() => fleet, ui);
      expect(screen.getByText("It finishes its work and goes down.")).toBeDefined();
      expect(screen.getByText(/2 to go\.$/)).toBeDefined();
      cleanup();
      await open(() => removed({ step: "returning" }), ui);
      expect(screen.getByText(/^Asked for by ada, /)).toBeDefined();
      expect(screen.getByText("coming back")).toBeDefined();
      cleanup();
    }
  });

  // IT IS IN ONE LIST OF ITS OWN, and in none that says it waits for a start or that nobody knows
  // what became of it.
  //
  // Mutations: leave the list out; list the node among those that take no work, or the gone, too.
  test("is listed as removed and nowhere else", async () => {
    const kept = { from: AT, until: AT };
    const more = {
      machine_histories: {
        nodes: [
          { node: NODE, ...kept },
          { node: "core-9", ...kept },
        ],
        total: 2,
      },
    };
    await open(() => removed({ step: "out", copies: 0 }, [down()]), list, more);
    const gone = within(screen.getByRole("table", { name: "Removed" }));
    expect(gone.getByRole("link", { name: NODE }).getAttribute("href")).toBe(
      `#/settings/nodes/${NODE}`,
    );
    expect(gone.getByText(/^It’s down, and nobody can start it/)).toBeDefined();
    expect(screen.queryByText("Taking no work")).toBeNull();
    expect(screen.getByText("core-9")).toBeDefined();
    expect(screen.getAllByText(NODE)).toHaveLength(1);
    cleanup();
    // NOR ONCE its stop is on no record any more, which a month after it is so.
    await open(() => removed({ step: "out", copies: 0 }, []), list, more);
    expect(screen.getAllByText(NODE)).toHaveLength(1);
    cleanup();

    const starts = down({ reason: "start", state: "starting" });
    await open(() => removed({ step: "returning" }, [starts]), list);
    const back = within(screen.getByRole("table", { name: "Removed" }));
    expect(back.getByText("coming back")).toBeDefined();
    expect(back.getByText("It’s starting.")).toBeDefined();
    cleanup();

    await open(() => fleetOf(), list, more);
    expect(screen.queryByRole("table", { name: "Removed" })).toBeNull();
  });

  // A STEP TAKES SECONDS WHERE IT WAITS FOR NOBODY, and days where it waits for somebody.
  //
  // Mutations: read it as seldom as a fleet at rest; go on at that pace once it is out, comes back or
  // waits.
  test("is read every two seconds while it goes on by itself, and no other is", async () => {
    vi.useFakeTimers();
    const readsIn = async (fleet: FleetAnswer, ms: number) => {
      const { reads } = await open(() => structuredClone(fleet));
      const before = reads();
      for (let at = 0; at < ms; at += 1_000) {
        act(() => void vi.advanceTimersByTime(1_000));
        await afterMicrotasks();
      }
      const many = reads() - before;
      cleanup();
      return many;
    };
    expect(await readsIn(removed(), 14_000)).toBe(7);
    expect(await readsIn(removed({ step: "leaving" }), 14_000)).toBe(7);
    expect(await readsIn(removed({ waits: "core-2 is full" }), 14_000)).toBe(0);
    expect(await readsIn(removed({ behind: "core-2" }), 14_000)).toBe(0);
    expect(await readsIn(removed({ step: "out" }), 14_000)).toBe(0);
    expect(await readsIn(removed({ step: "returning" }), 14_000)).toBe(0);
  });
});
