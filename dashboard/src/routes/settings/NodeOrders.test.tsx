/**
 * Telling a node to restart, to drain, to stop or to start, on the screens that offer it: what is sent,
 * what a refusal leaves to do, and how far each node that takes no work has got.
 */

import type { ReactNode } from "react";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { ToastProvider } from "@crewlethq/ui";

import { Router } from "~/app/router.tsx";
import { AWAY_REASONS, AWAY_STATES, type AwayNode } from "~/contract/fleet.ts";
import { fmtTime } from "~/lib/format.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { awaySentence, awayWord, notNow, type WorkingNodeOp } from "~/lib/nodeAway.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import type { FleetAnswer, FleetNode } from "~/protocol/types.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { pick, toastText } from "~/testing.tsx";
import { Fleet, NodePeek } from "./Fleet.tsx";
import { orderWords } from "./NodeOrders.tsx";

const SINCE = "2026-12-24T12:00:00Z";

function node(id: string, over: Partial<FleetNode> = {}): FleetNode {
  return {
    id,
    roles: ["data", "ingress", "seats", "workers"],
    broker: "member",
    seats: 3,
    in_flight: 2,
    config_epoch: 3,
    ...over,
  };
}

function away(over: Partial<AwayNode> = {}): AwayNode {
  return {
    node: "core-1",
    peer: "p-1",
    reason: "restart",
    state: "draining",
    by: "ada",
    since: SINCE,
    in_flight: 2,
    overdue: false,
    ...over,
  };
}

/** An engine that failed for the third time in a row. */
const FAILED = {
  error: "stream.store_dir: no such directory",
  version: "v1.2.3",
  tries: 3,
  since: SINCE,
  next_try: "2026-12-24T12:05:10Z",
};

function fleet(nodes: FleetNode[], gone: AwayNode[] = []): FleetAnswer {
  return {
    nodes,
    seats: [],
    duties: [],
    unplaceable: [],
    unmanned_roles: [],
    away: gone,
    removals: [],
    this_node: "core-2",
    target_epoch: 3,
  } as FleetAnswer;
}

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** Mounts a screen over what `read` answers each time the fleet is asked for, and counts them. */
function mount(
  ui: ReactNode,
  read: () => Promise<FleetAnswer>,
  more: Record<string, unknown> = {},
) {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  const store = new Store();
  const socket = new LiveSocket(store);
  const asked = { fleet: 0 };
  (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) => {
    if (what === "fleet") {
      asked.fleet++;
      // EACH READING IS AN ANSWER OF ITS OWN, as each off the wire is.
      return read().then((answer) => structuredClone(answer));
    }
    return what in more ? Promise.resolve(more[what]) : new Promise(() => {});
  };
  const view = render(
    <ClientContext.Provider value={{ store, socket }}>
      <SessionReading>
        <ViewerProvider>
          <ToastProvider>
            <Router>{ui}</Router>
          </ToastProvider>
        </ViewerProvider>
      </SessionReading>
    </ClientContext.Provider>,
  );
  return { ...view, asked };
}

interface Sent {
  to: string;
  with: Record<string, string>;
}

/** Answers the orders with `replies`, one each, and says what was sent; nothing else is answered. */
function engine(...replies: [status: number, body: unknown][]): Sent[] {
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://engine.test");
      if (!url.pathname.startsWith("/fleet/")) return new Promise<Response>(() => {});
      sent.push({
        to: `${init?.method} ${url.pathname}`,
        with: Object.fromEntries(url.searchParams),
      });
      const [status, body] = replies[sent.length - 1]!;
      return Promise.resolve(engineJson(body, status));
    }),
  );
  return sent;
}

/** Presses `verb` on the node's own page or peek, and hands back the dialog it opens. */
async function open(verb: string): Promise<HTMLElement> {
  fireEvent.click(await screen.findByRole("button", { name: verb }));
  return screen.getByRole("dialog");
}

/** Gives the order in `dialog`, and waits for its answer. */
async function give(dialog: HTMLElement, verb: string): Promise<void> {
  fireEvent.click(within(dialog).getByRole("button", { name: verb }));
  await afterMicrotasks();
}

const two = () => Promise.resolve(fleet([node("core-1"), node("core-2")]));

beforeEach(() => {
  location.hash = "#/settings/nodes/core-1";
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  location.hash = "#/";
});

describe("an order to a node", () => {
  // THE NAME IS SENT TWICE because the engine asks for it, and what nobody chose is not
  // sent: a restart naming a mode comes back in it, and one that waits for nothing ends turns.
  // A node that works is offered no start, which would do nothing, and one that stops is asked
  // what to start as when it is started.
  //
  // Mutations: send a drain or a stop to the restart's route, `now` whether it is ticked or not,
  // or a restart without the mode chosen; offer every order there is, or a stop its next mode.
  test("goes to its own route with what was chosen and nothing else", async () => {
    let sent = engine([202, away()], [202, away({ mode: "maintenance" })]);
    mount(<Fleet node="core-1" />, two);
    let dialog = await open("Restart");
    expect(screen.queryByRole("button", { name: /^Start/ })).toBeNull();
    await give(dialog, "Restart");
    expect(sent).toEqual([{ to: "POST /fleet/restart/core-1", with: { confirm: "core-1" } }]);
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(toastText()).toContain("core-1 is restarting");

    dialog = await open("Restart");
    pick(within(dialog).getByLabelText("Start it"), /^Maintenance/);
    fireEvent.click(within(dialog).getByText("Don’t wait for its turns"));
    await give(dialog, "Restart");
    expect(sent[1]).toEqual({
      to: "POST /fleet/restart/core-1",
      with: { confirm: "core-1", mode: "maintenance", now: "true" },
    });

    cleanup();
    sent = engine([202, away({ reason: "drain" })]);
    mount(<Fleet node="core-1" />, two);
    dialog = await open("Drain");
    expect(within(dialog).queryByLabelText("Start it")).toBeNull();
    await give(dialog, "Drain");
    expect(sent).toEqual([{ to: "POST /fleet/drain/core-1", with: { confirm: "core-1" } }]);

    sent = engine([202, away({ reason: "stop" })]);
    dialog = await open("Stop");
    expect(within(dialog).queryByLabelText("Start it")).toBeNull();
    fireEvent.click(within(dialog).getByText("Don’t wait for its work"));
    await give(dialog, "Stop");
    expect(sent).toEqual([
      { to: "POST /fleet/stop/core-1", with: { confirm: "core-1", now: "true" } },
    ]);
    expect(toastText()).toContain("core-1 is stopping");
  });

  // THE ENGINE SAYS WHAT FORCING GETS PAST. Offered beside every refusal, it would be ticked
  // for one it can't change; asked for before the order can be given again, it would be
  // ticked by somebody who only waited for the other node.
  //
  // Mutations: offer forcing after every refusal, or before any; hold the button until it is
  // ticked; keep it ticked for the next order; leave out what forcing can lose.
  test("a refusal says why, and is forced only where the engine says that gets past it", async () => {
    const elsewhere = {
      error: "nodes_away",
      detail: "core-2 is restarting",
      hint: "wait for it, or force core-1 to go all the same",
      actions: ["wait", "force"],
    };
    const sent = engine([409, elsewhere], [409, elsewhere], [409, elsewhere], [202, away()]);
    mount(<Fleet node="core-1" />, two);
    const dialog = await open("Restart");
    expect(within(dialog).queryByText("Restart it all the same")).toBeNull();
    await give(dialog, "Restart");
    expect(within(dialog).getByText("core-2 is restarting")).toBeDefined();
    expect(within(dialog).getByText(/^wait for it, or force/)).toBeDefined();
    await give(dialog, "Restart");
    expect(within(dialog).getByText(/stop writing.* may be lost for good\.$/)).toBeDefined();
    fireEvent.click(within(dialog).getByText("Restart it all the same"));
    await give(dialog, "Restart");
    await give(dialog, "Restart");
    expect(sent.map((s) => s.with.force)).toEqual([undefined, undefined, "true", undefined]);
    expect(screen.queryByRole("dialog")).toBeNull();

    cleanup();
    engine([409, { error: "node_starting", detail: "core-1 is starting", hint: "ask again" }]);
    mount(<Fleet node="core-1" />, two);
    const other = await open("Restart");
    await give(other, "Restart");
    expect(within(other).getByText("core-1 is starting")).toBeDefined();
    expect(within(other).queryByText("Restart it all the same")).toBeNull();
  });

  // WHAT FORCING COSTS IS WHAT REFUSED IT: a node that wouldn't start again stays down, which
  // no copy on the broker has to do with. One that waits, drained, can come to wait for
  // either by the time somebody has it go.
  //
  // Mutations: say of either what the other costs; leave out of a waiting one's that it can
  // stay down.
  test("forcing one that wouldn't start again says that it stays down", async () => {
    engine([
      409,
      {
        error: "node_would_not_start",
        detail: "core-1 wouldn't start again: api.port: 70000 is no port",
        hint: "put that right and ask again, or force core-1 to go all the same",
        actions: ["wait", "force"],
      },
    ]);
    mount(<Fleet node="core-1" />, two);
    const dialog = await open("Restart");
    await give(dialog, "Restart");
    expect(within(dialog).getByText(/api\.port: 70000 is no port/)).toBeDefined();
    expect(within(dialog).getByText("Restart it all the same")).toBeDefined();
    expect(within(dialog).getByText(/^It stays down until/)).toBeDefined();
    expect(within(dialog).queryByText(/stop writing/)).toBeNull();

    cleanup();
    const waits = away({ state: "waiting", in_flight: 0, waits: "core-1 wouldn't start again" });
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-1")], [waits])));
    const waiting = await open("Restart");
    expect(within(waiting).getByText(/core-1 wouldn't start again/)).toBeDefined();
    expect(within(waiting).getByText("Go down without waiting")).toBeDefined();
    expect(within(waiting).getByText(/stop writing.* it stays down\.$/)).toBeDefined();
  });

  // NOBODY KNOWS WHETHER IT WAS GIVEN, so it is no refusal to try again: the node may be on
  // its way down.
  //
  // Mutation: say it as a refusal, or close the dialog on it.
  test("that nobody answered says the node may be doing it", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(() => Promise.reject(new TypeError("network"))),
    );
    mount(<Fleet node="core-1" />, two);
    const dialog = await open("Restart");
    await give(dialog, "Restart");
    expect(within(dialog).getByText(/^The node may be doing it/)).toBeDefined();
    expect(within(dialog).queryByText("Restart it all the same")).toBeNull();
  });

  // THE NODE'S OWN ANSWER IS THE FIRST NEWS OF IT, before any reading of the fleet has it,
  // and stands only until one lands.
  //
  // Mutations: wait for the reading, and the page shows a node that works as before; keep the
  // answer past it, and the page never moves on.
  test("shows what the node says of itself until the fleet is read again", async () => {
    engine([202, away()]);
    let land = (_: FleetAnswer) => {};
    let read = two;
    mount(<Fleet node="core-1" />, () => read());
    const dialog = await open("Restart");
    read = () => new Promise((resolve) => (land = resolve));
    await give(dialog, "Restart");
    // Off the page's own note, which says who asked: the notice says the same sentence once.
    const note = () => screen.getByText(/^Asked by ada, /).parentElement?.textContent;
    expect(note()).toContain("It finishes what it runs: 2 to go.");
    await act(async () => land(fleet([node("core-2")], [away({ state: "gone" })])));
    await afterMicrotasks();
    expect(note()).toContain("It’s down, and starts again.");
  });

  // NOBODY ASKED IT TO: it goes back from changed settings that nobody had it keep, and "asked by
  // engine" would send a reader looking for whoever that is. An operator may well be called so.
  //
  // Mutations: name the engine as whoever asked; take an operator of that name for the node.
  test("says of a node that it restarts by itself", async () => {
    for (const [by_kind, says] of [
      ["system", /^By itself, /],
      ["operator", /^Asked by engine, /],
    ] as const) {
      cleanup();
      const goes = away({ by: "engine", by_kind });
      mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-2")], [goes])));
      expect(await screen.findByText(says)).toBeDefined();
    }
  });

  // Mutations: count a node that takes no work itself among those that take the seats; say
  // a drained one still has seats to hand over.
  test("says what the company does without the node", () => {
    const seats = node("core-1");
    const alone = "No other node can take its seats";
    expect(orderWords("restart", seats, fleet([seats, node("core-2")]))).toBe(
      "It finishes the turns it runs, and hands its seats to the other nodes. Then it goes down and starts again.",
    );
    expect(orderWords("drain", seats, fleet([seats, node("core-2")]))).toContain(
      "takes no work until it’s restarted",
    );
    expect(orderWords("restart", seats, fleet([seats]))).toContain(alone);
    expect(
      orderWords("restart", seats, fleet([seats, node("core-2")], [away({ node: "core-2" })])),
    ).toContain(alone);
    expect(
      orderWords("restart", seats, fleet([seats, node("core-2", { roles: ["data"] })])),
    ).toContain(alone);
    const bare = "It goes down and starts again.";
    expect(orderWords("restart", node("core-1", { roles: ["data"] }), fleet([seats]))).toBe(bare);
    const drained = away({ reason: "drain", state: "drained" });
    expect(orderWords("restart", seats, fleet([seats], [drained]))).toBe(bare);

    // A STOP WAITS FOR ITS BOXES TOO, and nobody has it back but whoever starts it.
    const stays = "it goes down, and stays down until somebody starts it.";
    expect(orderWords("stop", seats, fleet([seats, node("core-2")]))).toBe(
      `It finishes its turns and what agents run in boxes there, and hands its seats to the other nodes. Then ${stays}`,
    );
    expect(orderWords("stop", seats, fleet([seats]))).toContain(alone);
    expect(orderWords("stop", seats, fleet([seats], [drained]))).toBe(
      "It goes down, and stays down until somebody starts it.",
    );
    const failed = away({ state: "failed", failed: FAILED });
    expect(orderWords("stop", seats, fleet([], [failed]))).toBe(
      "It’s tried no more, and stays down until somebody starts it.",
    );
  });

  // WHAT A STOP CAN COST ISN'T WHAT A RESTART'S IS: it may be for days, so what the node alone does
  // stays undone, and what its agents left in boxes there can’t be reached. That there is something
  // in one the fleet's answer doesn't count, so not to wait is offered whatever it says.
  //
  // Mutations: offer that only of a node with turns; leave out what stays there, or say it of a
  // node that runs no agents, or of a restart; say of either what the other costs.
  test("a stop says what can’t be reached while the node is stopped", async () => {
    const kept = /^What agents keep in boxes there/;
    const idle =
      (over: Partial<FleetNode> = {}) =>
      () =>
        Promise.resolve(fleet([node("core-1", { in_flight: 0, ...over }), node("core-2")]));
    engine([
      409,
      {
        error: "node_needed",
        detail: "no other node takes work",
        hint: "have another node do that first, or force core-1 to go, and do without it until it is started",
        actions: ["wait", "force"],
      },
    ]);
    mount(<Fleet node="core-1" />, idle());
    let dialog = await open("Restart");
    expect(within(dialog).queryByText(/^Don’t wait/)).toBeNull();
    expect(within(dialog).queryByText(kept)).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    dialog = await open("Stop");
    expect(within(dialog).getByText("Don’t wait for its work")).toBeDefined();
    expect(within(dialog).getByText(kept)).toBeDefined();
    await give(dialog, "Stop");
    expect(within(dialog).getByText("no other node takes work")).toBeDefined();
    expect(
      within(dialog).getByText(/^What only this node does isn’t done.*stop writing/),
    ).toBeDefined();

    cleanup();
    mount(<Fleet node="core-1" />, idle({ roles: ["data"] }));
    dialog = await open("Stop");
    expect(within(dialog).queryByText(kept)).toBeNull();

    cleanup();
    const waits = '"ceo" still works in a box on core-1';
    const waiting = away({ reason: "stop", state: "waiting", in_flight: 0, waits });
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-1")], [waiting])));
    dialog = await open("Stop");
    expect(
      within(dialog).getByText(new RegExp(`waits before it goes down: ${waits}$`)),
    ).toBeDefined();
    expect(within(dialog).getByText("Go down without waiting")).toBeDefined();
    expect(within(dialog).getByText(/in boxes there ends, and runs again/)).toBeDefined();
    expect(within(dialog).queryByText(/it stays down\.$/)).toBeNull();
  });

  // THE PAGE GOES WITH THE NODE THAT SERVES IT, and comes back with a restart alone.
  //
  // Mutations: say it of any node, or of a drain; send whoever stops the only one that serves
  // people to another.
  test("says what becomes of the page that the node serves", async () => {
    const serves = /^It serves this page/;
    const said = async (verb: string, id: string, others: FleetNode[]) => {
      cleanup();
      mount(<NodePeek id={id} />, () => Promise.resolve(fleet([node("core-2"), ...others])));
      const dialog = await open(verb);
      return within(dialog).queryByText(serves)?.textContent;
    };
    const other = node("core-1");
    expect(await said("Restart", "core-2", [other])).toContain("comes back with it");
    expect(await said("Drain", "core-2", [other])).toBeUndefined();
    expect(await said("Stop", "core-1", [other])).toBeUndefined();
    expect(await said("Stop", "core-2", [other])).toContain("from another node");
    expect(await said("Stop", "core-2", [node("core-1", { roles: ["data"] })])).toContain(
      "no other node can",
    );
  });
});

describe("a node that takes no work", () => {
  // Mutations: refuse a second restart, which is how one is told not to wait any longer, or a
  // restart out of a drain; offer a drain to a node that goes down, or nothing to one that is back.
  test("can be told only what it can still follow, and says why not the rest", async () => {
    const can = (over: Partial<AwayNode>) =>
      (["restart", "drain", "stop"] as WorkingNodeOp[]).filter(
        (op) => notNow(op, away(over)) === "",
      );
    expect(
      ["restart", "drain", "stop"].map((op) => notNow(op as WorkingNodeOp, undefined)),
    ).toEqual(["", "", ""]);
    expect(can({ state: "draining" })).toEqual(["restart", "stop"]);
    expect(can({ state: "waiting" })).toEqual(["restart", "stop"]);
    expect(can({ state: "gone" })).toEqual([]);
    expect(can({ state: "starting" })).toEqual([]);
    expect(can({ state: "joining" })).toEqual(["restart", "drain", "stop"]);
    expect(can({ state: "gone", overdue: true })).toEqual(["restart", "drain", "stop"]);
    expect(can({ state: "failed", failed: FAILED })).toEqual(["restart", "stop"]);
    expect(can({ state: "gone", failed: FAILED })).toEqual([]);
    expect(can({ reason: "drain", state: "draining" })).toEqual(["restart", "drain", "stop"]);
    expect(can({ reason: "drain", state: "drained" })).toEqual(["restart", "stop"]);
    // ONE THAT SOMEBODY STOPS can be told to come back instead, and one that its machine stops,
    // which nobody is named for, can be told nothing.
    expect(can({ reason: "stop", state: "draining" })).toEqual(["restart", "stop"]);
    expect(can({ reason: "stop", state: "waiting" })).toEqual(["restart", "stop"]);
    expect(can({ reason: "stop", state: "stopped" })).toEqual(["restart", "stop"]);
    expect(can({ reason: "stop", state: "gone" })).toEqual([]);
    expect(can({ reason: "stop", state: "draining", by: undefined })).toEqual([]);
    expect(notNow("drain", away({ reason: "stop" }))).toBe("It’s stopping.");

    const drained = away({ reason: "drain", state: "drained", in_flight: 0 });
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-1")], [drained])));
    const drain = await screen.findByRole("button", { name: "Drain" });
    expect(drain.getAttribute("title")).toBe("It takes no work until it’s restarted.");
    fireEvent.click(drain);
    expect(screen.queryByRole("dialog")).toBeNull();
    await open("Restart");
  });

  // ONE THAT IS DOWN HOLDS NO LEASE, so without the record's row it is on no list while it
  // restarts, or on the one of the nodes that are gone for good.
  //
  // Mutations: leave the list out; list it among the gone; draw nothing of it on its page or
  // in its peek.
  test("is listed while it is down, and its page and peek say how far it is", async () => {
    const down = () =>
      Promise.resolve(fleet([node("core-2")], [away({ state: "gone", in_flight: 0 })]));
    const kept = { from: SINCE, until: SINCE };
    const more = { machine_histories: { nodes: [{ node: "core-1", ...kept }], total: 1 } };
    const list = mount(<Fleet />, down, more);
    expect(await screen.findByText("Taking no work")).toBeDefined();
    expect(screen.getByText("It’s down, and starts again.")).toBeDefined();
    expect(screen.getByText("restarting")).toBeDefined();
    expect(list.container.querySelector('a[href="#/settings/nodes/core-1"]')).not.toBeNull();
    await afterMicrotasks();
    expect(screen.queryByText("Gone")).toBeNull();
    for (const ui of [<Fleet key="page" node="core-1" />, <NodePeek key="peek" id="core-1" />]) {
      cleanup();
      mount(ui, down);
      expect(await screen.findByText("It’s down, and starts again.")).toBeDefined();
      expect(screen.getByText("restarting")).toBeDefined();
      expect(screen.queryByRole("button", { name: "Restart" })).toBeNull();
    }
    cleanup();
    mount(<Fleet />, two, more);
    expect(await screen.findByText("core-2")).toBeDefined();
    expect(screen.queryByText("Taking no work")).toBeNull();
  });

  // Mutations: leave one of the engine's states or reasons without words; say an overdue one
  // starts again, of one that starts that it goes down, or of one that runs that it starts.
  test("has words for every state the engine can say", () => {
    for (const reason of AWAY_REASONS) {
      for (const state of AWAY_STATES) {
        const of = away({ reason, state, waits: "the broker needs it" });
        expect(awaySentence(of), `${reason}, ${state}`).not.toBe("");
        expect(awayWord(of), `${reason}, ${state}`).toMatch(/ing$|ed$/);
      }
    }
    expect(awaySentence(away({ state: "waiting", waits: "core-2 is down" }))).toContain(
      "core-2 is down",
    );
    expect(awaySentence(away({ state: "gone", overdue: true }))).toContain("should be back by now");
    expect(awaySentence(away({ state: "folding" }))).toBe("");
    expect(awayWord(away({ reason: "moving" }))).toBe("moving");
    for (const reason of ["restart", "start"]) {
      expect(awayWord(away({ reason, state: "starting" }))).toBe("starting");
      expect(awayWord(away({ reason, state: "joining" }))).toBe("joining");
    }
    expect(awayWord(away({ reason: "start", state: "gone" }))).toBe("starting");
  });

  // ITS MACHINE IS UP AND ITS ENGINE ISN'T, so nothing else of it is on the screen: why, and
  // whether anybody has to do something, is what this says.
  //
  // Mutations: leave the engine's own words out; say it restarts; go on saying why the last
  // engine failed while the next one starts.
  test("says why its engine can't run, and when it is started again", async () => {
    const says = async (over: Partial<AwayNode>, ui = <Fleet node="core-1" />) => {
      cleanup();
      const gone = away({ by: undefined, in_flight: 0, ...over });
      mount(ui, () => Promise.resolve(fleet([node("core-2")], [gone])));
      await screen.findByText(awaySentence(gone));
      return document.body.textContent;
    };
    const again = `Its engine can’t run. It has failed 3 times, and is started again at ${fmtTime(FAILED.next_try)}.`;
    for (const ui of [<Fleet key="list" />, <Fleet key="page" node="core-1" />]) {
      const failed = await says({ state: "failed", failed: FAILED }, ui);
      for (const words of [again, "engine failed", "stream.store_dir: no such directory"]) {
        expect(failed).toContain(words);
      }
      expect(failed).not.toContain("restarting");
    }
    expect(screen.getByText(/^Its engine first failed/)).toBeDefined();

    const once = { ...FAILED, tries: 1, next_try: undefined };
    expect(await says({ state: "gone", failed: once })).toContain(
      "It has failed once, and what runs the node starts it again.",
    );
    const next = await says({ state: "starting", failed: FAILED });
    expect(next).toContain("starting");
    for (const words of ["restarting", "no such directory"]) expect(next).not.toContain(words);
  });

  // WHOEVER HAS PUT IT RIGHT NEEDN'T WAIT FOR THE NEXT TRY, up to five minutes away. Where what
  // runs the node starts the next one, or nothing answers for it any longer, there is nobody
  // to tell, and the engine would refuse it.
  //
  // Mutations: offer it of either of those, or not where one can; ask for a restart, which ends
  // an engine that runs by then, or say what a start comes back in as a restart's.
  test("has an engine that can't run started now, where something answers for it", async () => {
    const gone = (over: Partial<AwayNode>) => () =>
      Promise.resolve(
        fleet([node("core-2")], [away({ by: undefined, in_flight: 0, failed: FAILED, ...over })]),
      );
    const here = [<Fleet key="page" node="core-1" />, <NodePeek key="peek" id="core-1" />];
    for (const ui of here) {
      const sent = engine([202, away({ state: "gone", mode: "maintenance", in_flight: 0 })]);
      mount(ui, gone({ state: "failed" }));
      const dialog = await open("Start now");
      expect(within(dialog).getByText("Start core-1 now?")).toBeDefined();
      expect(
        within(dialog).getByText(/^Its engine can’t run\. It has failed 3 times/),
      ).toBeDefined();
      expect(within(dialog).queryByText("Don’t wait for its turns")).toBeNull();
      const mode = within(dialog).getByLabelText("Start it");
      expect(mode.textContent).toBe("Same as the last try");
      pick(mode, /^Maintenance/);
      await give(dialog, "Start");
      expect(sent).toEqual([
        { to: "POST /fleet/start/core-1", with: { confirm: "core-1", mode: "maintenance" } },
      ]);
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(toastText()).toContain("core-1 is starting");
      cleanup();
      for (const nobody of [{ state: "gone" }, { state: "failed", overdue: true }]) {
        mount(ui, gone(nobody));
        expect((await screen.findAllByText(/core-1/)).length).toBeGreaterThan(0);
        await afterMicrotasks();
        expect(screen.queryByRole("button", { name: "Start now" })).toBeNull();
        cleanup();
      }
    }
  });

  // SOMEBODY MAY WANT IT TRIED NO MORE, while they mend its machine: it runs nothing to wait for,
  // and keeps nothing of its agents that a stop puts out of reach.
  //
  // Mutations: leave the stop to nodes that work; ask what its next start runs as, or offer not to
  // wait for work it hasn't got.
  test("has an engine that can't run tried no more", async () => {
    const failed = away({ by: undefined, state: "failed", in_flight: 0, failed: FAILED });
    const sent = engine([202, away({ reason: "stop", state: "stopped", in_flight: 0 })]);
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-2")], [failed])));
    const dialog = await open("Stop");
    expect(within(dialog).getByText(/^It’s tried no more/)).toBeDefined();
    expect(within(dialog).queryByLabelText("Start it")).toBeNull();
    expect(within(dialog).queryByText(/^Don’t wait|^What agents keep/)).toBeNull();
    await give(dialog, "Stop");
    expect(sent).toEqual([{ to: "POST /fleet/stop/core-1", with: { confirm: "core-1" } }]);
    expect(toastText()).toContain("core-1 is stopped");
  });

  // A SETTING CAN BE WHAT IT FAILS AT, and what answers for it changes one too. Where nothing does,
  // its settings are out of reach.
  //
  // Mutations: lead there for any node that is away, or for those at work alone.
  test("leads to its settings while something answers for it, as one at work does", async () => {
    const leads = async (nodes: FleetNode[], gone: AwayNode[]) => {
      const found: (string | null | undefined)[] = [];
      for (const ui of [<Fleet key="page" node="core-1" />, <NodePeek key="peek" id="core-1" />]) {
        mount(ui, () => Promise.resolve(fleet([...nodes, node("core-2")], gone)));
        expect((await screen.findAllByText(/core-1/)).length).toBeGreaterThan(0);
        await afterMicrotasks();
        found.push(screen.queryByRole("link", { name: "Settings" })?.getAttribute("href"));
        cleanup();
      }
      return found;
    };
    const there = ["#/settings/nodes/core-1/settings", "#/settings/nodes/core-1/settings"];
    const down = away({ by: undefined, in_flight: 0, state: "failed", failed: FAILED });
    expect(await leads([node("core-1")], [])).toEqual(there);
    expect(await leads([], [down])).toEqual(there);
    expect(await leads([], [away({ reason: "stop", state: "stopped", in_flight: 0 })])).toEqual(
      there,
    );
    expect(await leads([], [away({ state: "gone" })])).toEqual([undefined, undefined]);
    expect(await leads([], [{ ...down, overdue: true }])).toEqual([undefined, undefined]);
  });

  // NO FAULT, AND NO WAY BACK BUT A START: who stopped it and since when, in a quiet tag, and the one
  // thing it can be told, for as long as anything there answers. After that its machine is where it
  // is started, and it is no node that should be back by now.
  //
  // Mutations: warn of it; say that it starts again, or isn't back; offer it a stop, a start as the
  // last try was, or either once nothing answers for it.
  test("that somebody stopped says so, and is started from where it is listed", async () => {
    const stopped = away({ reason: "stop", state: "stopped", in_flight: 0 });
    const quiet = () => {
      const tag = screen.getByText("stopped").closest(".crewlet-tag");
      expect(tag?.classList.contains("crewlet-tag--neutral")).toBe(true);
      expect(document.querySelector(".crewlet-callout--warning")).toBeNull();
    };
    mount(<Fleet />, () => Promise.resolve(fleet([node("core-2")], [stopped])));
    expect(await screen.findByText("It’s down until somebody starts it.")).toBeDefined();
    quiet();
    for (const ui of [<Fleet key="page" node="core-1" />, <NodePeek key="peek" id="core-1" />]) {
      cleanup();
      const starts = away({ state: "gone", in_flight: 0 });
      const sent = engine([202, starts]);
      mount(ui, () => Promise.resolve(fleet([node("core-2")], [stopped])));
      expect(await screen.findByText(/^Stopped by ada, /)).toBeDefined();
      quiet();
      expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
      const dialog = await open("Start");
      expect(within(dialog).getByText("Start core-1?")).toBeDefined();
      expect(within(dialog).getByLabelText("Start it").textContent).toBe("As usual");
      await give(dialog, "Start");
      expect(sent).toEqual([{ to: "POST /fleet/start/core-1", with: { confirm: "core-1" } }]);
      expect(toastText()).toContain("core-1 is starting");

      cleanup();
      mount(ui, () => Promise.resolve(fleet([node("core-2")], [{ ...stopped, overdue: true }])));
      expect(await screen.findByText(/nothing there answers any longer/)).toBeDefined();
      quiet();
      expect(screen.queryByRole("button", { name: /^Start/ })).toBeNull();
    }
  });

  // WHAT ONLY IT HOLDS CAN BE LOST WITH ITS START, which nobody but a person has it do: they are told as they stop it,
  // where it stands stopped, and once more before they start it.
  //
  // Mutations: leave it out of either dialog's answer, of the note, or of what a start is asked with.
  test("says what its next start can cost, as it is stopped and before it is started", async () => {
    const warning =
      "it no longer writes its copies of 2 streams, and they may be the last whole ones";
    const said =
      "It no longer writes its copies of 2 streams, and they may be the last whole ones.";
    const stopped = away({ reason: "stop", state: "stopped", in_flight: 0, warning });
    engine([202, stopped]);
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-1")], [])));
    await give(await open("Stop"), "Stop");
    expect(toastText()).toContain(said);

    cleanup();
    mount(<Fleet node="core-1" />, () => Promise.resolve(fleet([node("core-2")], [stopped])));
    expect(await screen.findByText(said)).toBeDefined();
    const dialog = await open("Start");
    expect(within(dialog).getByText(said)).toBeDefined();
  });

  // IT MAY RUN AGAIN BY THE TIME SOMEBODY SAYS SO, and this screen is behind: a node that runs is
  // what they asked for. In the mode they chose it doesn't run, and what would do that is said.
  //
  // Mutations: say it as a refusal either way, or as done either way; leave the screen as it was.
  test("says so where the engine runs by the time it is to be started", async () => {
    const runs = {
      error: "node_running",
      detail: "the node's engine runs already",
      hint: "restart the node if its engine is to start again all the same",
    };
    let stands = fleet([node("core-2")], [away({ state: "failed", in_flight: 0, failed: FAILED })]);
    engine([409, runs], [409, runs]);
    mount(<Fleet node="core-1" />, () => Promise.resolve(stands));
    const dialog = await open("Start now");
    pick(within(dialog).getByLabelText("Start it"), /^Maintenance/);
    await give(dialog, "Start");
    expect(within(dialog).getByText(/^restart the node/)).toBeDefined();

    pick(within(dialog).getByLabelText("Start it"), "Same as the last try");
    stands = fleet([node("core-1"), node("core-2")]);
    await give(dialog, "Start");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(toastText()).toContain("core-1 runs already");
    expect(await screen.findByRole("button", { name: "Restart" })).toBeDefined();
  });

  // A RESTART IS OVER IN SECONDS, and a drain that has ended stays as it is for days.
  //
  // Mutation: read the fleet as often whatever its nodes do, or never more often.
  test("is read every two seconds while it is on its way, and no other is", async () => {
    vi.useFakeTimers();
    const readsIn = async (gone: AwayNode[], ms: number) => {
      const { asked } = mount(<Fleet node="core-1" />, () =>
        Promise.resolve(fleet([node("core-1"), node("core-2")], gone)),
      );
      await afterMicrotasks();
      const before = asked.fleet;
      for (let at = 0; at < ms; at += 1_000) {
        act(() => void vi.advanceTimersByTime(1_000));
        await afterMicrotasks();
      }
      cleanup();
      return asked.fleet - before;
    };
    expect(await readsIn([away()], 14_000)).toBe(7);
    expect(await readsIn([], 14_000)).toBe(0);
    expect(await readsIn([away({ reason: "drain", state: "drained" })], 14_000)).toBe(0);
    expect(await readsIn([away({ state: "gone", overdue: true })], 14_000)).toBe(0);
    expect(await readsIn([away({ state: "failed", failed: FAILED })], 14_000)).toBe(0);
    expect(await readsIn([away({ reason: "stop", state: "stopped" })], 14_000)).toBe(0);
    expect(await readsIn([], 16_000)).toBe(1);
  });
});
