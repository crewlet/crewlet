/**
 * The facts a node wears, and the one that had no reader at all.
 *
 * `internal/api/queries/fleet.go` has written `appliers_ready` /
 * `appliers_total` on every node row since they were added, with a comment
 * saying where the fact belongs: "the fleet view", because it is the answer to
 * "why is the new node holding nothing". The client type never declared them
 * and no screen read them, so the answer carried the fact and nobody could see
 * it — the same shape `config_revision_id` was in until it was fixed in this
 * same file.
 *
 * Asserted over the facts function rather than through a render because that
 * is where page and rail agree: `ObjectHeader` takes this list on both.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test } from "vitest";

import { BrokerCell, Fleet, HeldSince, NodePeek, homelessWords, nodeFacts } from "./Fleet.tsx";
import { Shell } from "~/app/Shell.tsx";
import { Router } from "~/app/router.tsx";
import { PAGE_ACTIONS_SLOT } from "~/app/frame/PageActions.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { SessionReading } from "~/lib/frameSession.ts";
import { ViewerProvider } from "~/lib/viewer.ts";
import { LiveSocket, QueryError, Store } from "~/protocol/index.ts";
import type { FleetActivation, FleetAnswer, FleetNode } from "~/protocol/types.ts";
import { fmtDateTime, relTime } from "~/lib/format.ts";

function node(over: Partial<FleetNode> = {}): FleetNode {
  return { id: "n1", roles: [], broker: "member", seats: 0, config_epoch: 3, ...over };
}

/** The revision the fleet activated at epoch 3, and the one before it. */
const ACTIVE = "01JACTIVE00000000000000000A";
const PREVIOUS = "01JPREVIOUS000000000000000P";
const activation: FleetActivation = {
  epoch: 3,
  revision_id: ACTIVE,
  at: "2026-10-26T08:00:00Z",
  summary: "",
};
const AT3 = { activation };

function fact(n: FleetNode, label: string, answer: { activation?: FleetActivation | null } = AT3) {
  return nodeFacts({ node: n, answer }).find((f) => f.label === label);
}

/** A node that runs the revision the fleet activated at epoch 3. */
const runsActive: Partial<FleetNode> = {
  config_status: "ok",
  config_revision_id: ACTIVE,
  config_serving_revision_id: ACTIVE,
};

/** A node that refused it at epoch 3 and runs the one before. */
const refusedIt: Partial<FleetNode> = {
  config_status: "error",
  config_error: "env var CREWLET_X is not set",
  config_revision_id: ACTIVE,
  config_serving_revision_id: PREVIOUS,
};

describe("the broker column", () => {
  afterEach(cleanup);

  // WHAT EACH NODE'S BROKER IS, off the engine's own row: `unknown` is a value
  // the engine sends for a presence that does not say, and it is the one kind
  // marked, because it is a guess.
  test("each kind is a tag, and unknown is the one marked", () => {
    for (const kind of ["member", "leaf", "client"]) {
      const { container } = render(<BrokerCell broker={kind} />);
      const tag = within(container).getByText(kind);
      expect(tag.closest(".crewlet-tag")!.className).toContain("crewlet-tag--neutral");
      cleanup();
    }
    const { container } = render(<BrokerCell broker="unknown" />);
    expect(within(container).getByText("unknown").closest(".crewlet-tag")!.className).toContain(
      "crewlet-tag--warning",
    );
  });

  test("the peek names the broker, since the column gives way under it", () => {
    // A COLUMN HIDDEN IN FAVOUR OF THE PEEK HAS TO BE IN IT.
    expect(fact(node({ broker: "leaf" }), "Broker")).toBeTruthy();
  });
});

describe("nodeFacts", () => {
  test("a node that is still replaying says how far it has come", () => {
    // Two integers, not a bool: "3 of 5" and "0 of 2" are the two readings an
    // operator has to tell apart, which is why the engine sends a pair.
    expect(fact(node({ appliers_ready: 3, appliers_total: 5 }), "Copies")?.value).toBe(
      "3 of 5 ready",
    );
    expect(fact(node({ appliers_ready: 0, appliers_total: 2 }), "Copies")?.value).toBe(
      "0 of 2 ready",
    );
  });

  // A BUILD STRING IS ONE TOKEN. In one fact track the clamp broke a
  // pseudo-version as "v0.0.0-" over "20260929172955-…"; a token fact takes
  // two tracks on one line and carries the whole string in its title.
  test("the build version is one token, titled with the whole string", () => {
    const version = "v0.0.0-20260929172955-0123456789ab";
    const f = nodeFacts({ node: node(), answer: AT3, version }).find((x) => x.label === "Version");
    expect(f?.token).toBe(true);
    render(<>{f?.value}</>);
    expect(screen.getByText(version).getAttribute("title")).toBe(version);
    cleanup();
    // Unknown stays a worded empty, never a token-styled blank.
    expect(nodeFacts({ node: node(), answer: AT3 }).find((x) => x.label === "Version")?.token).toBe(
      undefined,
    );
  });

  test("a node that published nothing states no reading at all", () => {
    // ABSENT IS NOT ZERO. The node publishes the pair only once the total is
    // non-zero, so a dash here would claim a reading the engine does not keep
    // — and `FactLine` drops an empty value, which is the honest rendering.
    expect(fact(node(), "Copies")?.value).toBe("");
    expect(fact(node({ appliers_total: 0 }), "Copies")?.value).toBe("");
  });

  // THE ROLES ARE A FACT, AND A SET: the Nodes table gives its Roles column
  // way beside a peek, so the peek has to say them, on one line of chips.
  test("a node's roles are a set fact, drawn whole on its page and in its peek", () => {
    const roles = fact(node({ roles: ["ingress", "seats", "workers"] }), "Roles");
    expect(roles?.set).toBe(true);
    render(<>{roles?.value}</>);
    for (const role of ["ingress", "seats", "workers"])
      expect(screen.getByText(role)).toBeDefined();
    cleanup();
  });

  test("the reading sits beside the epoch, because it is the other question", () => {
    // A node can hold the current revision and still be replaying the log its
    // state is derived from; only one of those makes its seats servable.
    const labels = nodeFacts({
      node: node({ appliers_ready: 1, appliers_total: 4 }),
      answer: AT3,
    }).map((f) => f.label);
    expect(labels.indexOf("Copies")).toBe(labels.indexOf("Epoch") + 1);
  });

  // THE EPOCH IS THE ONE IT ATTEMPTED. A node that refused the target reports
  // the target's epoch, and the epoch-only rule called its lag "current".
  test("a node that refused the active revision is not current, and its lag says so", () => {
    expect(fact(node(runsActive), "Lag")?.value).toBe("current");
    expect(fact(node(refusedIt), "Epoch")?.value).toBe("3 of 3");
    expect(fact(node(refusedIt), "Lag")?.value).toBe(
      `refused the active revision; runs ${PREVIOUS.slice(0, 10)}`,
    );
  });

  test("a node at the target epoch on another revision is not current", () => {
    const other = node({
      ...runsActive,
      config_revision_id: PREVIOUS,
      config_serving_revision_id: PREVIOUS,
    });
    expect(fact(other, "Lag")?.value).not.toBe("current");
    expect(fact(other, "Lag")?.value).toBe(`on another revision, ${PREVIOUS.slice(0, 10)}`);
  });

  test("with no activation there is no target, so no lag and no denominator", () => {
    const lag = fact(node(runsActive), "Lag", { activation: null });
    expect(lag?.value).not.toBe("current");
    render(<>{lag?.value}</>);
    expect(screen.getByText("No revision activated yet")).toBeDefined();
    cleanup();
    expect(fact(node(runsActive), "Epoch", { activation: null })?.value).toBe("3");
  });
});

// WHETHER A NODE RUNS THE FLEET'S REVISION, on every part of the screen that
// says it: the tile, the row, and the node's Running panel. Each case is one
// the epoch-only rule got wrong — a refusal and another revision both report
// the target's epoch, and an answer with no activation has no target.
describe("whether a node runs the fleet's revision", () => {
  class InertWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    readyState = InertWebSocket.CONNECTING;
    send(): void {}
    close(): void {}
  }

  const fleet = (
    nodes: FleetNode[],
    active: FleetActivation | null = activation,
    unplaceable: FleetAnswer["unplaceable"] = [],
  ) => ({
    nodes,
    seats: [],
    duties: [],
    unplaceable,
    unmanned_roles: [],
    away: [],
    removals: [],
    joins: [],
    growth: null,
    this_node: nodes[0]?.id ?? "",
    target_epoch: active?.epoch ?? 0,
    activation: active,
  });

  function mount(answer: ReturnType<typeof fleet>, id?: string) {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = id ? `#/settings/nodes/${id}` : "#/settings/nodes";
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
      what === "fleet" ? Promise.resolve(answer) : new Promise(() => {});
    return render(
      <ClientContext.Provider value={{ store, socket }}>
        <SessionReading>
          <ViewerProvider>
            <Router>
              <Fleet node={id} />
            </Router>
          </ViewerProvider>
        </SessionReading>
      </ClientContext.Provider>,
    );
  }

  /** The figure of the tile called `label`. */
  function tileOf(container: HTMLElement, label: string) {
    const tile = [...container.querySelectorAll<HTMLElement>(".crewlet-statcard")].find((c) =>
      c.textContent?.includes(label),
    );
    expect(tile, "the tile is drawn").toBeDefined();
    return tile!.querySelector(".crewlet-statcard__number")?.textContent;
  }
  const behindTile = (container: HTMLElement) => tileOf(container, "Behind on config");

  afterEach(() => {
    cleanup();
    location.hash = "#/";
  });

  test("the tile counts a refusal and another revision, and the rows say which", async () => {
    const view = mount(
      fleet([
        node({ id: "current-0", ...runsActive }),
        node({ id: "refused-0", ...refusedIt }),
        node({ id: "other-0", ...runsActive, config_revision_id: PREVIOUS }),
      ]),
    );
    expect(await screen.findAllByText("refused-0")).not.toHaveLength(0);
    expect(behindTile(view.container)).toBe("2");
    const row = (id: string) =>
      [...view.container.querySelectorAll<HTMLElement>(".crewlet-data-grid__row")].find((r) =>
        r.textContent?.includes(id),
      )!;
    expect(within(row("refused-0")).getByText("refused")).toBeDefined();
    expect(within(row("other-0")).getByText("elsewhere")).toBeDefined();
    expect(within(row("current-0")).queryByText(/behind|refused|elsewhere/)).toBeNull();
  });

  // The engine sends the constraint as an object; it once reached the
  // sentence through a template literal and read "[object Object]".
  test("a seat no node may claim names the constraint that rules every node out", async () => {
    const view = mount(
      fleet([node({ id: "only-0", ...runsActive })], activation, [
        { handle: "pinned", placement: { node: "nowhere-1" } },
        { handle: "labelled", placement: { labels: { zone: "us", gpu: "true" } } },
        { handle: "both", placement: { node: "n9", labels: { zone: "eu" } } },
      ]),
    );
    const card = (await screen.findByText("Not running anywhere")).closest<HTMLElement>(
      ".crewlet-card",
    )!;
    const item = (handle: string) =>
      [...card.querySelectorAll<HTMLElement>(".crewlet-notice-list__item")].find(
        (c) => c.querySelector(".crewlet-notice-list__subject")?.textContent === handle,
      )!;
    const said = (handle: string) =>
      item(handle).querySelector(".crewlet-notice-list__detail")?.textContent?.replace(/\s+/g, " ");
    expect(view.container.textContent).not.toContain("[object Object]");
    expect(item("pinned").querySelector(".crewlet-notice-list__title")?.textContent).toBe(
      "pinned: Can’t be placed",
    );
    expect(said("pinned")).toBe("Because no live node that runs seats is named nowhere-1.");
    expect(said("labelled")).toBe(
      "Because no live node that runs seats carries the labels gpu=true and zone=us.",
    );
    expect(said("both")).toBe(
      "Because no live node that runs seats is named n9 and carries the label zone=eu.",
    );
    expect(
      within(item("pinned")).getByRole("link", { name: "Open the seat" }).getAttribute("href"),
    ).toBe("#/company/org/seats/pinned");
  });

  // Mutations, each red: count every one of the list; leave one that waits off the card.
  test("an agent that waits for a node to take agents again isn't counted as one that none can run", async () => {
    const view = mount(
      fleet([node({ id: "only-0", ...runsActive })], activation, [
        { handle: "pinned", placement: { node: "nowhere-1" } },
        { handle: "waits", placement: {}, closed: ["only-0"] },
      ]),
    );
    await screen.findByText(/takes no agents right now/);
    expect(tileOf(view.container, "Unplaceable")).toBe("1");
    expect(screen.getByText("2 roles with no seat running")).toBeDefined();
  });

  // Mutation: leave the card off the page.
  test("what a node's machine is missing is said on its own page", async () => {
    const lacks = [{ kind: "program", name: "codex", seats: ["dev"] }];
    mount(fleet([node({ id: "only-0", ...runsActive, lacks })]), "only-0");
    const card = (await screen.findByText("Missing here")).closest<HTMLElement>(".crewlet-card")!;
    expect(within(card).getByText("codex")).toBeDefined();
  });

  // THE WAY TO BACKUPS WAITS FOR THE PAGE: painted under the loading
  // skeleton, it jumped down the screen when the cards arrived.
  test("the Backups & retention row is drawn with the content, not under the skeleton", async () => {
    const answers = (fleetAnswer: Promise<unknown>) => (what: string) =>
      what === "viewer"
        ? Promise.resolve({
            login: "ana",
            owner: "ana",
            handle: "ana",
            grants: ["admin"],
            acts: [],
          })
        : what === "fleet"
          ? fleetAnswer
          : new Promise(() => {});
    const view = (fleetAnswer: Promise<unknown>) => {
      Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
      location.hash = "#/settings/nodes";
      const store = new Store();
      const socket = new LiveSocket(store);
      (socket as unknown as { query: (what: string) => Promise<unknown> }).query =
        answers(fleetAnswer);
      return render(
        <ClientContext.Provider value={{ store, socket }}>
          <SessionReading>
            <ViewerProvider>
              <Router>
                <Fleet />
                <p>viewer read</p>
              </Router>
            </ViewerProvider>
          </SessionReading>
        </ClientContext.Provider>,
      );
    };
    const backups = { name: /Backups & retention/ };
    view(new Promise(() => {}));
    await act(async () => {});
    expect(screen.queryByRole("link", backups)).toBeNull();
    cleanup();
    view(Promise.resolve(fleet([node({ id: "only-0", ...runsActive })])));
    expect(await screen.findByRole("link", backups)).toBeTruthy();
  });

  test("an answer with no activation counts no node behind", async () => {
    const view = mount(fleet([node({ id: "lone-0", config_epoch: 1, ...refusedIt })], null));
    expect(await screen.findAllByText("lone-0")).not.toHaveLength(0);
    expect(behindTile(view.container)).toBe("0");
    expect(screen.getByText("no target epoch")).toBeDefined();
  });

  /** The node page's Running card. */
  async function runningPanel() {
    const title = await screen.findByText("Running", { selector: ".crewlet-card__title" });
    const card = title.closest<HTMLElement>(".crewlet-card");
    expect(card, "the Running card is drawn").not.toBeNull();
    return card!;
  }

  test("a refused node's Running panel names the refusal and what it runs", async () => {
    mount(fleet([node({ id: "refused-0", ...refusedIt })]), "refused-0");
    const panel = await runningPanel();
    expect(
      within(panel).getByText(`refused the active revision; runs ${PREVIOUS.slice(0, 10)}`),
    ).toBeDefined();
    expect(within(panel).queryByText("running the active revision")).toBeNull();
    expect(within(panel).getByText(/env var CREWLET_X is not set/)).toBeDefined();
  });

  test("a current node's Running panel says it runs the active revision", async () => {
    mount(fleet([node({ id: "current-0", ...runsActive })]), "current-0");
    const panel = await runningPanel();
    expect(within(panel).getByText("running the active revision")).toBeDefined();
  });
});

// A MISSING POSTURE IS ONE OF TWO ABSENCES, and the dash says which, in the
// node's row and among its facts alike. A node that could not read its control
// plane on a heartbeat still publishes the rest of its status, so its row
// carries `in_flight` and no posture; one whose heartbeat carried no status
// carries neither. Both used to read "This node has published no presence
// heartbeat", which neither is: a listed node holds the presence lease its
// heartbeat renews. The words are the dash's title as well as what a screen
// reader hears, since a sighted reader otherwise sees one dash for both.
describe("a node's posture", () => {
  class InertWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    readyState = InertWebSocket.CONNECTING;
    send(): void {}
    close(): void {}
  }

  const UNREAD = "This node could not read the control plane on its last heartbeat";
  const SILENT = "This node's last heartbeat carried no status";

  /** A status published whole but for its posture, as such a heartbeat sends it. */
  const unread = node({
    id: "unread-0",
    in_flight: 2,
    draining: false,
    started_at: "2020-05-01T08:00:00Z",
  });
  /** No status at all: no in-flight count and no posture. */
  const silent = node({ id: "silent-0" });
  const serving = node({ id: "serving-0", in_flight: 0, draining: false, posture: "serve" });

  /** Draws the Nodes screen over these nodes, and answers each one's row by id. */
  async function rowsOf(nodes: FleetNode[]) {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = "#/settings/nodes";
    const answer = {
      nodes,
      seats: [],
      duties: [],
      unplaceable: [],
      unmanned_roles: [],
      away: [],
      removals: [],
      joins: [],
      growth: null,
      this_node: nodes[0]!.id,
      target_epoch: 3,
    };
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
      what === "fleet" ? Promise.resolve(answer) : new Promise(() => {});
    const view = render(
      <ClientContext.Provider value={{ store, socket }}>
        <SessionReading>
          <ViewerProvider>
            <Router>
              <Fleet />
            </Router>
          </ViewerProvider>
        </SessionReading>
      </ClientContext.Provider>,
    );
    expect(await screen.findAllByText(nodes[0]!.id)).not.toHaveLength(0);
    return (id: string) =>
      [...view.container.querySelectorAll<HTMLElement>(".crewlet-data-grid__row")].find((r) =>
        r.textContent?.includes(id),
      )!;
  }

  /** The node's Posture fact, drawn as its page and its peek draw it. */
  function postureFact(n: FleetNode) {
    return render(<>{fact(n, "Posture")?.value}</>).container;
  }

  afterEach(() => {
    cleanup();
    location.hash = "#/";
  });

  test("a status without a posture is a control plane the node could not read", async () => {
    const row = await rowsOf([unread, silent]);
    // Its title for a sighted reader, and the same words for a screen reader.
    expect(within(row("unread-0")).getByTitle(UNREAD).textContent).toContain(UNREAD);
    expect(within(row("silent-0")).queryByTitle(UNREAD)).toBeNull();
    cleanup();
    expect(within(postureFact(unread)).getByTitle(UNREAD).textContent).toContain(UNREAD);
  });

  test("a heartbeat that carried no status says so, never that the node sent none", async () => {
    const row = await rowsOf([silent, unread]);
    expect(within(row("silent-0")).getByTitle(SILENT).textContent).toContain(SILENT);
    expect(within(row("unread-0")).queryByTitle(SILENT)).toBeNull();
    expect(screen.queryByText(/published no presence heartbeat/)).toBeNull();
    cleanup();
    expect(within(postureFact(silent)).getByTitle(SILENT).textContent).toContain(SILENT);
  });

  test("a serving posture is a plain word, the same in its row and its facts", async () => {
    const row = await rowsOf([serving]);
    expect(within(row("serving-0")).getByText("Serving").closest(".crewlet-tag")).toBeNull();
    cleanup();
    expect(within(postureFact(serving)).getByText("Serving").closest(".crewlet-tag")).toBeNull();
  });

  test("any other posture is a warning tag in words", async () => {
    const row = await rowsOf([
      node({ id: "shedding-0", in_flight: 0, draining: false, posture: "shed" }),
    ]);
    const tag = within(row("shedding-0")).getByText("Shedding").closest(".crewlet-tag");
    expect(tag?.className).toContain("crewlet-tag--warning");
  });
});

// A REFUSED READ IS UNKNOWN, NOT ZERO. With no reading ever taken the screen
// drew "0 nodes" in its header, four tiles of 0, "No nodes are reporting" and
// a banner calling the refusal "the last reading that succeeded" — while the
// Settings column beside it said 1 node. The frame now answers a reader it
// knows holds no credential (see App.test.tsx); this is the screen's own half,
// for the reader nobody has answered for yet, whose read is refused anyway.
describe("the fleet, refused before any reading", () => {
  class InertWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    readyState = InertWebSocket.CONNECTING;
    send(): void {}
    close(): void {}
  }

  afterEach(() => {
    cleanup();
    location.hash = "#/";
  });

  test("draws the refusal alone: no count, no tiles, no empty fleet", async () => {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = "#/settings/nodes";
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
      what === "viewer" ? new Promise(() => {}) : Promise.reject(new QueryError("unauthorized"));
    const view = render(
      <ClientContext.Provider value={{ store, socket }}>
        <Router>
          <Shell>
            <Fleet />
          </Shell>
        </Router>
      </ClientContext.Provider>,
    );
    expect(await screen.findByText("You don’t have access to this.")).toBeDefined();
    expect(document.getElementById(PAGE_ACTIONS_SLOT)?.textContent).toBe("");
    expect(view.container.querySelector(".crewlet-statcard")).toBeNull();
    expect(screen.queryByText("No nodes are reporting")).toBeNull();
    expect(screen.queryByText(/last good reading/)).toBeNull();
  });
});

// SINCE IS THE TENURE'S START. The lease's `acquired_at` is stamped when the
// epoch is minted and carried through every renewal, so it is the answer to
// "when did this seat last move" — and never the lease's end.
describe("the seat's held-since column", () => {
  afterEach(cleanup);
  const now = Date.parse("2031-05-01T10:02:00Z");

  test("a stamped tenure reads as how long ago it began, with the instant in its title", () => {
    // The lease also expires in an hour, so a cell reading the lease's END
    // rather than its START would say "in 1h" and title 11:02, not 08:02.
    const acquired = "2031-05-01T08:02:00Z";
    render(
      <HeldSince
        lease={{ handle: "swe", node: "n1", acquired_at: acquired, expires_in: 3600 }}
        now={now}
      />,
    );
    const cell = screen.getByText(relTime(acquired, now));
    expect(cell.textContent).toMatch(/2h/);
    expect(cell.getAttribute("title")).toBe(fmtDateTime(acquired));
    expect(cell.getAttribute("title")).not.toBe(
      fmtDateTime(new Date(now + 3600_000).toISOString()),
    );
  });
});

// THE NAME IS THE ONE FLEXIBLE TRACK. Each lease table exists to say which
// seat (or which duty) sits where, so that is the value that must keep its
// width: as a second `1fr`, Held by took half of what the fixed columns left —
// about 155px for a nine-character node id — and "Agent Frontend SWE" was the
// value cut to "Agent Frontend …" at a 1440 frame. Every other column sizes to
// its content, so the name absorbs whatever width the panel has.
describe("the lease tables", () => {
  class InertWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    readyState = InertWebSocket.CONNECTING;
    send(): void {}
    close(): void {}
  }

  afterEach(() => {
    cleanup();
    location.hash = "#/";
  });

  test("give the seat and the duty the only flexible track, first", async () => {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = "#/settings/nodes";
    const answer = {
      nodes: [node({ id: "harness-0", seats: 1 })],
      seats: [
        {
          handle: "agent-frontend-swe",
          node: "harness-0",
          acquired_at: "2031-05-01T08:02:00Z",
          expires_in: 33,
        },
      ],
      duties: [
        { duty: "integration-reconciler", node: "harness-0", expires_in: 60 },
        { duty: "iam_sweep", node: "harness-0", expires_in: 60 },
      ],
      unplaceable: [],
      unmanned_roles: [],
      away: [],
      removals: [],
      joins: [],
      growth: null,
      this_node: "harness-0",
      target_epoch: 3,
    };
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
      what === "fleet" ? Promise.resolve(answer) : new Promise(() => {});
    const view = render(
      <ClientContext.Provider value={{ store, socket }}>
        <SessionReading>
          <ViewerProvider>
            <Router>
              <Fleet />
            </Router>
          </ViewerProvider>
        </SessionReading>
      </ClientContext.Provider>,
    );
    expect(await screen.findByText("integration-reconciler")).toBeDefined();
    // A DUTY BY WHAT IT DOES, its lease key on the title: `iam_sweep` read as
    // the engine's source. A key this build has no words for is itself (the
    // reconciler above). Mutation: draw `d.duty` and the key is the cell.
    const sweep = screen.getByText("Sign-in cleanup");
    expect(sweep.getAttribute("title")).toBe("iam_sweep");
    expect(screen.queryByText("iam_sweep")).toBeNull();
    const leaseGrids = [
      ...view.container.querySelectorAll<HTMLElement>(".crewlet-data-grid"),
    ].filter((g) => /Held by/i.test(g.textContent ?? ""));
    expect(leaseGrids.length).toBe(2);
    for (const grid of leaseGrids) {
      const tracks =
        grid.style.gridTemplateColumns.match(/minmax\([^)]*\)|fit-content\([^)]*\)|\S+/g) ?? [];
      const flexible = tracks.flatMap((t, i) => (t.includes("1fr") ? [i] : []));
      expect(flexible, grid.style.gridTemplateColumns).toEqual([0]);
    }
  });

  // A PAST STAMP, so the relative reading is stable for the life of the test.
  const ACQUIRED = "2020-05-01T08:02:00Z";
  const placed = {
    nodes: [node({ id: "harness-0", seats: 1 })],
    seats: [
      { handle: "agent-frontend-swe", node: "harness-0", acquired_at: ACQUIRED, expires_in: 33 },
    ],
    duties: [{ duty: "integration-reconciler", node: "harness-0", expires_in: 60 }],
    unplaceable: [],
    unmanned_roles: [],
    away: [],
    removals: [],
    joins: [],
    growth: null,
    this_node: "harness-0",
    target_epoch: 3,
  };

  function mountFleet(id?: string, answer: typeof placed = placed) {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = id ? `#/settings/nodes/${id}` : "#/settings/nodes";
    const store = new Store();
    const socket = new LiveSocket(store);
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = (what) =>
      what === "fleet" ? Promise.resolve(answer) : new Promise(() => {});
    return render(
      <ClientContext.Provider value={{ store, socket }}>
        <SessionReading>
          <ViewerProvider>
            <Router>
              <Fleet node={id} />
            </Router>
          </ViewerProvider>
        </SessionReading>
      </ClientContext.Provider>,
    );
  }

  /** Each grid on screen, by its column heads, with the text of each body row. */
  function grids(container: HTMLElement) {
    return [...container.querySelectorAll<HTMLElement>(".crewlet-data-grid")].map((g) => ({
      heads: [...g.querySelectorAll(".crewlet-data-grid__head > .crewlet-data-grid__th")].map((h) =>
        h.textContent?.trim(),
      ),
      rows: [...g.querySelectorAll<HTMLElement>(".crewlet-data-grid__row")],
    }));
  }

  // WHERE A SEAT IS, AND SINCE WHEN (S-39). The since cell is tested on its
  // own above; this holds the COLUMN in both tables that carry a seat's
  // lease, which is what a reader actually sees — deleting it from either
  // table left every other case here green.
  test("Seat placement says since when each seat has been where it is", async () => {
    const view = mountFleet();
    expect(await screen.findByText("integration-reconciler")).toBeDefined();
    const seats = grids(view.container).find((g) => g.heads.includes("Seat"));
    expect(seats?.heads).toEqual(["Seat", "Held by", "Since", "Lease"]);
    const since = relTime(ACQUIRED, Date.now());
    expect(seats?.rows).toHaveLength(1);
    expect(seats?.rows[0]?.textContent).toContain(since);
  });

  // SINCE SORTS BY THE INSTANT, NOT ITS SPELLING. The engine writes the stamp
  // with as many fractional digits as it has, so within one second
  // "…:00.5Z" spells LOWER than "…:00Z" while it is half a second later: read
  // as text, ascending put the newer tenure first. Both lease tables sort it.
  test("Since sorts oldest first by the instant in both lease tables", async () => {
    const answer = {
      ...placed,
      nodes: [node({ id: "harness-0", seats: 2 })],
      seats: [
        {
          handle: "seat-later",
          node: "harness-0",
          acquired_at: "2020-05-01T08:02:00.5Z",
          expires_in: 33,
        },
        {
          handle: "seat-earlier",
          node: "harness-0",
          acquired_at: "2020-05-01T08:02:00Z",
          expires_in: 33,
        },
      ],
    };
    for (const id of [undefined, "harness-0"]) {
      const view = mountFleet(id, answer);
      expect(await screen.findByText("integration-reconciler")).toBeDefined();
      const seats = [...view.container.querySelectorAll<HTMLElement>(".crewlet-data-grid")].find(
        (g) =>
          [...g.querySelectorAll(".crewlet-data-grid__head > .crewlet-data-grid__th")].some(
            (h) => h.textContent === "Seat",
          ),
      )!;
      fireEvent.click(within(seats).getByRole("button", { name: "Since" }));
      const order = [...seats.querySelectorAll<HTMLElement>(".crewlet-data-grid__row")].map((r) =>
        r.textContent?.includes("seat-earlier") ? "earlier" : "later",
      );
      expect(order, id ?? "the fleet").toEqual(["earlier", "later"]);
      cleanup();
    }
  });

  test("a node's own Leases table says since when it has held each seat", async () => {
    const view = mountFleet("harness-0");
    expect(await screen.findByText("integration-reconciler")).toBeDefined();
    const seats = grids(view.container).find((g) => g.heads.includes("Seat"));
    expect(seats?.heads).toEqual(["Seat", "Since", "Lease"]);
    expect(seats?.rows[0]?.textContent).toContain(relTime(ACQUIRED, Date.now()));
  });

  // ONE NODE ID, ONE TREATMENT. The seat table drew it as unlinked primary
  // ink, heavier than the seat's own name, and the duty table beside it drew
  // the same id as a link: two looks for one value on one page. Both are the
  // same link to the node's page now — the seat row's own link is an overlay,
  // so a cell may link inside it.
  test("Held by is the same link to the node in both lease tables", async () => {
    const view = mountFleet();
    expect(await screen.findByText("integration-reconciler")).toBeDefined();
    const held = [...view.container.querySelectorAll(".crewlet-data-grid a")].filter(
      (a) => a.textContent === "harness-0",
    );
    expect(held).toHaveLength(2);
    for (const cell of held) {
      expect(cell.tagName).toBe("A");
      expect(cell.textContent).toBe("harness-0");
      expect(cell.getAttribute("href")).toBe("#/settings/nodes/harness-0");
    }
  });
});

// THE NODES TABLE HAS ONE FLEXIBLE TRACK, AND IT IS THE NODE. Roles, Seats and
// In flight were three `1fr` columns, so they split whatever the fixed columns
// left: at 1440 a single digit sat in 150px of air while the role chips
// wrapped onto three lines, and under a peek each column fell to a letter —
// "R.", "S.", "I." — and the chips to empty pills. Now every fact sizes to its
// content, and where the row cannot hold them all, whole columns give way in
// a declared order, each one a fact the node's peek already carries.
describe("the Nodes table", () => {
  class InertWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSED = 3;
    readyState = InertWebSocket.CONNECTING;
    send(): void {}
    close(): void {}
  }

  const answer = {
    nodes: [
      node({
        id: "harness-0",
        roles: ["ingress", "seats", "workers"],
        broker: "member",
        seats: 7,
        in_flight: 0,
        posture: "serve",
        config_status: "ok",
        expires_in: 31,
        started_at: "2020-05-01T08:00:00Z",
        machine: {
          at: "2020-05-01T09:00:00Z",
          cpu: { cores: 8, limited: false, used: 3.1 },
          memory: { total_bytes: 64, used_bytes: 40, available_bytes: 24, limited: false },
          volumes: [
            { mount: "/", holds: ["temp"], total_bytes: 100, used_bytes: 10, free_bytes: 90 },
            { mount: "/data", holds: ["store"], total_bytes: 100, used_bytes: 41, free_bytes: 59 },
          ],
        },
      }),
    ],
    seats: [],
    duties: [],
    unplaceable: [],
    unmanned_roles: [],
    away: [],
    removals: [],
    joins: [],
    growth: null,
    this_node: "harness-0",
    target_epoch: 3,
  };

  function mount(
    ui: React.ReactNode,
    hash = "#/settings/nodes",
    says = answer,
    more: Record<string, unknown> = {},
  ) {
    Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
    location.hash = hash;
    const store = new Store();
    const socket = new LiveSocket(store);
    const answers: Record<string, unknown> = { fleet: says, ...more };
    (socket as unknown as { query: (what: string) => Promise<unknown> }).query = async (what) => {
      if (!(what in answers)) return new Promise(() => {});
      if (answers[what] instanceof QueryError) throw answers[what];
      return answers[what];
    };
    return render(
      <ClientContext.Provider value={{ store, socket }}>
        <SessionReading>
          <ViewerProvider>
            <Router>{ui}</Router>
          </ViewerProvider>
        </SessionReading>
      </ClientContext.Provider>,
    );
  }

  /** The Nodes grid: the one whose heads begin with Node. */
  function nodesGrid(container: HTMLElement) {
    const grid = [...container.querySelectorAll<HTMLElement>(".crewlet-data-grid")].find(
      (g) =>
        g.querySelector(".crewlet-data-grid__th")?.textContent?.trim().startsWith("Node") ?? false,
    );
    expect(grid, "the Nodes grid is drawn").toBeDefined();
    return grid!;
  }

  const heads = (grid: HTMLElement) =>
    [...grid.querySelectorAll(".crewlet-data-grid__head > .crewlet-data-grid__th")].map((h) =>
      h.textContent?.trim(),
    );

  afterEach(() => {
    cleanup();
    location.hash = "#/";
  });

  test("the node is the one flexible track, and it is never narrower than its name", async () => {
    const view = mount(<Fleet />);
    expect(await screen.findByText("workers")).toBeDefined();
    const tracks =
      nodesGrid(view.container).style.gridTemplateColumns.match(
        /minmax\([^)]*\)|fit-content\([^)]*\)|\S+/g,
      ) ?? [];
    expect(tracks).toHaveLength(12);
    // The node: flexible, floored at its content, so an id never wraps or cuts.
    expect(tracks[0]).toBe("minmax(max-content, 1fr)");
    // Roles: the chips' own width, so a chip is never a pill without its word.
    expect(tracks[1]).toBe("max-content");
    // Every other fact: content-sized. No second `1fr` shares the spare width.
    for (const track of tracks.slice(2)) expect(track).toMatch(/^fit-content\(/);
    expect(tracks.filter((t) => t.includes("1fr"))).toHaveLength(1);
  });

  // WHICH NODE IS SHORT OF SOMETHING is read down a column, so each is a share
  // of what the node may use, its fullest volume standing for its disks. A node
  // not saying is a worded dash: a zero would draw it as the least busy.
  //
  // Mutation: draw an absent reading as 0, or the first volume, and this fails.
  test("a node's CPU, memory and disk are the shares of each in use, and a dash where it is not saying", async () => {
    const quiet = node({ id: "quiet-0", posture: "serve" });
    const view = mount(<Fleet />, "#/settings/nodes", {
      ...answer,
      nodes: [...answer.nodes, quiet],
    });
    expect(await screen.findByText("quiet-0")).toBeDefined();
    const grid = nodesGrid(view.container);
    const at = ["CPU", "Memory", "Disk"].map((head) => heads(grid).indexOf(head));
    const cells = (id: string) => {
      const row = [...grid.querySelectorAll<HTMLElement>(".crewlet-data-grid__row")].find((r) =>
        r.textContent?.includes(id),
      )!;
      const all = row.querySelectorAll<HTMLElement>(".crewlet-data-grid__cell");
      return at.map((column) => all[column]!);
    };
    expect(cells("harness-0").map((c) => c.textContent)).toEqual(["39%", "63%", "41%"]);
    expect(
      cells("harness-0").map((c) => c.querySelector("[title]")?.getAttribute("title")),
    ).toEqual(["3.1 of 8 cores", "40 B of 64 B", "/data: 41 B of 100 B"]);
    for (const cell of cells("quiet-0")) {
      expect(cell.textContent).toContain("Not measured");
      expect(cell.textContent).not.toMatch(/\d/);
    }
  });

  // THE BOXES ON KUBERNETES ARE ON NO NODE, so the fleet's own screen says what they
  // use, and says nothing of them where the answer has none.
  //
  // Mutation: leave the card off the screen, or draw it for an answer without it.
  test("the boxes on Kubernetes have a card of their own, where the fleet has any", async () => {
    mount(<Fleet />);
    expect(await screen.findByText("workers")).toBeDefined();
    expect(screen.queryByText("Boxes on Kubernetes")).toBeNull();
    cleanup();
    const box_pods = { at: "2026-12-22T12:00:00Z", runs: 3, checks: 0, questions: 0, measured: 0 };
    mount(<Fleet />, "#/settings/nodes", { ...answer, box_pods } as typeof answer);
    expect(await screen.findByText("Boxes on Kubernetes")).toBeDefined();
    expect(screen.getByText("3 runs")).toBeDefined();
  });

  // A NODE THAT DIED LEAVES NO ROW, so what its machine was doing is found here
  // or nowhere: under the table, and on the page its address still opens.
  //
  // Mutation: take the list off the screen or the history off either page, count
  // the listed alone where there are more, or draw its charts in the peek, which
  // has no width for them.
  test("a node that is gone is listed, and what its machine did is on its page as on a live one's", async () => {
    const kept = { from: "2020-04-20T08:00:00Z", until: "2020-05-01T08:00:00Z" };
    const histories = ["harness-0", "harness-7"].map((id) => ({ node: id, ...kept }));
    const did = { ...kept, step_seconds: 60, kept, at: [], readings: [] };
    const more = { machine_histories: { nodes: histories, total: 2 }, machine_history: did };
    mount(<Fleet />, "#/settings/nodes", answer, more);
    expect(await screen.findByText("harness-7")).toBeDefined();
    expect(screen.getAllByText("harness-0")).toHaveLength(1);
    expect(screen.queryByText(/last heard of\. The others/)).toBeNull();
    cleanup();
    const cut = { ...more, machine_histories: { nodes: histories, total: 1203 } };
    mount(<Fleet />, "#/settings/nodes", answer, cut);
    expect(await screen.findByText(/These are the 1 last heard of\. The others/)).toBeDefined();
    expect(screen.getByText("1,202")).toBeDefined();
    for (const id of ["harness-7", "harness-0"]) {
      cleanup();
      mount(<Fleet node={id} />, `#/settings/nodes/${id}`, answer, more);
      expect(await screen.findByText("History")).toBeDefined();
      expect(screen.queryByText(/holds a lease/)).toBeNull();
    }
    cleanup();
    mount(<NodePeek id="harness-0" />, "#/settings/nodes", answer, more);
    expect(await screen.findByText("Machine")).toBeDefined();
    expect(screen.queryByText("History")).toBeNull();
    cleanup();
    const none = { machine_history: new QueryError("not_found") };
    mount(<Fleet node="harness-99" />, "#/settings/nodes/harness-99", answer, none);
    expect(await screen.findByText(/No node called “harness-99” holds a lease/)).toBeDefined();
  });

  // A NODE THAT SHOULD RUN AND DOESN'T HOLDS NO LEASE, so its alarm is what names it: over the
  // table with the way to each, and on that one's own page and rail alone, whatever else is known
  // of it: nothing, that it is away, or that it is back before the alarm has cleared. ONE THAT ONLY
  // ITS ALARM KNOWS CAN STILL BE REMOVED, which is what may have to be done about it.
  //
  // Mutations, each red: leave the alarms off the list, or off a page or a rail of any of the
  // three; draw a model's among them, or another node's on a node's page; say of the one that its
  // alarm alone knows that there is no such node.
  test("an alarm about a node is over the table, and alone on that node's own page", async () => {
    const since = new Date(Date.now() - 12.5 * 60_000).toISOString();
    const alarm = (kind: string, about: string, name: string, title: string) => ({
      kind,
      about,
      name,
      title,
      person: `See to ${name}.`,
      since,
    });
    const says = {
      ...answer,
      nodes: [...answer.nodes, { ...answer.nodes[0]!, id: "harness-1" }],
      away: [
        {
          node: "harness-8",
          peer: "",
          reason: "restart",
          state: "failed",
          since,
          in_flight: 0,
          failed: { error: "no such key", version: "v1", tries: 7, since },
          overdue: false,
        },
      ],
      alarms: [
        alarm("node_gone", "node", "harness-7", "A server is gone"),
        alarm("llm_limit", "model", "claude", "A model is at its limit"),
        alarm("node_failing", "node", "harness-8", "A server can't start"),
        alarm("node_failing", "node", "harness-1", "A server can't start"),
      ],
    } as unknown as typeof answer;
    const finding = {
      id: "f-7",
      alarm: "node_gone",
      subject: { kind: "node", id: "harness-7" },
      look: null,
    };
    const more = {
      advisor_findings: { findings: [finding] },
      machine_history: new QueryError("not_found"),
    };
    const drawn = (view: { container: HTMLElement }) =>
      [...view.container.querySelectorAll(".alarm-row")].map((r) => r.textContent);
    const gone = "See to harness-7.Raised 12 minutes ago. Open the Advisor's finding.";
    const failing = (name: string) => `See to ${name}.Raised 12 minutes ago.`;
    const list = mount(<Fleet />, "#/settings/nodes", says, more);
    await waitFor(() =>
      expect(drawn(list)).toEqual([
        `A server is gone: harness-7${gone}`,
        `A server can't start: harness-8${failing("harness-8")}`,
        `A server can't start: harness-1${failing("harness-1")}`,
      ]),
    );
    const alarms = within(list.container.querySelector<HTMLElement>(".alarm-rows")!);
    const to = (name: string) => alarms.getByRole("link", { name }).getAttribute("href");
    expect(to("harness-7")).toBe("#/settings/nodes/harness-7");
    expect(to("harness-8")).toBe("#/settings/nodes/harness-8");
    const own: [id: string, known: string | RegExp, alarms: string[]][] = [
      ["harness-7", "gone", [`A server is gone${gone}`]],
      ["harness-8", /no such key/, [`A server can't start${failing("harness-8")}`]],
      ["harness-1", "Machine", [`A server can't start${failing("harness-1")}`]],
      ["harness-0", "Machine", []],
    ];
    for (const [id, known, alarms] of own) {
      for (const page of [<Fleet key="page" node={id} />, <NodePeek key="rail" id={id} />]) {
        cleanup();
        const view = mount(page, `#/settings/nodes/${id}`, says, more);
        expect((await screen.findAllByText(known)).length, id).toBeGreaterThan(0);
        expect(screen.getByRole("button", { name: "Remove" }), id).toBeDefined();
        await waitFor(() => expect(drawn(view), `${id}, the ${page.key}`).toEqual(alarms));
      }
    }
  });

  // THE ROW THE RAIL IS OPEN ON IS MARKED, as the work list marks its peeked
  // item, so the table says which node the rail beside it is about.
  test("the node the peek is open on is the marked row", async () => {
    const view = mount(<Fleet />, "#/settings/nodes?peek=node:harness-0");
    expect(await screen.findByText("workers")).toBeDefined();
    const rows = [...nodesGrid(view.container).querySelectorAll(".crewlet-data-grid__row")];
    expect(rows).toHaveLength(1);
    expect(rows[0]!.classList.contains("crewlet-data-grid__row--selected")).toBe(true);
    cleanup();
    const unpeeked = mount(<Fleet />);
    expect(await screen.findByText("workers")).toBeDefined();
    expect(
      nodesGrid(unpeeked.container).querySelector(".crewlet-data-grid__row--selected"),
    ).toBeNull();
  });
});

// A ROLE NO NODE CAN PLACE HAS NO HOME: the caption counts it with the roles
// no seat runs, and never says every role has one beside an Unplaceable of 1.
test("the seats-placed caption counts unplaced roles with the unmanned ones", () => {
  expect(homelessWords({ unmanned_roles: [], unplaceable: [] })).toBe("every role has a home");
  expect(homelessWords({ unmanned_roles: [], unplaceable: [{ handle: "agent-swe" }] })).toBe(
    "1 role with no seat running",
  );
  expect(
    homelessWords({
      unmanned_roles: ["agent-swe", "agent-pm"],
      unplaceable: [{ handle: "agent-swe" }],
    }),
  ).toBe("2 roles with no seat running");
});
