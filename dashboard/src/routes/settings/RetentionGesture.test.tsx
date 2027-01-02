/**
 * The retention section's hold on a gesture it just made, across the dialog
 * closing and the report catching up.
 *
 * Its own file because it mocks the screen's query hook, which the renderings
 * in Retention.test.tsx must not see.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { engineFile } from "~/test/engineFiles.ts";
import type {
  RetentionDomain,
  RetentionGateResult,
  RetentionNode,
  RetentionReport,
} from "~/protocol/index.ts";
import { Router } from "~/app/router.tsx";
import { DomainScreen } from "./Domain.tsx";
import { heldGestures, RetentionPanels } from "./Retention.tsx";
import { useRetentionReport } from "./retentionReport.ts";

/** The panels as the page draws them: handed the one report it asked for. */
function Panels() {
  return <RetentionPanels retention={useRetentionReport(true)} />;
}

const query = vi.hoisted(() => ({
  data: null as unknown,
  refetch: (() => {}) as () => void,
}));
vi.mock("~/lib/useQuery.ts", () => ({
  useQuery: () => ({ data: query.data, loading: false, error: null, refetch: query.refetch }),
}));
// THE READER HOLDS Admin, which every gate gesture is decided under.
vi.mock("~/lib/viewer.ts", async () => {
  const actual = await vi.importActual<typeof import("~/lib/viewer.ts")>("~/lib/viewer.ts");
  return {
    ...actual,
    useViewer: () => ({
      login: "ops",
      grants: ["admin"],
      admin: true,
      worklet: true,
      doclet: true,
      chatlet: true,
      gitlet: true,
      handle: "",
      owner: "ops",
      name: "",
      acts: [],
      kind: "",
      project: "",
      unbound: true,
      anonymous: false,
      loading: false,
      asking: false,
      failed: null,
      failedRefusal: null,
    }),
  };
});

const golden = engineFile<{ answers: Record<string, RetentionGateResult> }>(
  "internal/api/testdata/gate_answer.json",
);

const node = (over: Partial<RetentionNode> = {}): RetentionNode => ({
  node_id: "node-4",
  counted: true,
  live: false,
  ...over,
});

const evicted = { by: "ops", at: "", effective_at: "", effective: true };

/**
 * Every log a gate gesture writes, and where the golden's gesture put its
 * record on each — READ FROM THE GOLDEN, which the engine renders over every
 * identity-claiming log it registers, so a log the engine gains is a log these
 * fixtures carry without a line here changing.
 */
const gateLogs = golden.answers["applied"]!.domains.map((d) => ({
  domain: d.domain,
  stream: d.stream,
  seq: d.position!.seq,
}));

/** One identity-claiming log's row, its evictions read unless it says not. */
const logRow = (domain: string, over: Partial<RetentionDomain> = {}): RetentionDomain => ({
  domain,
  stream:
    gateLogs.find((l) => l.domain === domain)?.stream ?? `CREWLET_${domain.toUpperCase()}_LOG`,
  generation: 1,
  replay: "strict",
  first_seq: 1,
  last_seq: 1,
  bytes: 0,
  trim_floor: 0,
  trim_to: 0,
  trim_floor_state: "none_at_generation",
  terms: [],
  ...over,
});

/** Every log a gate gesture writes, each read. */
const everyLog = (): RetentionDomain[] => gateLogs.map((l) => logRow(l.domain));

/** That with one log that can't tell whether it has evicted node. */
const untoldOf = (node: string): RetentionDomain[] =>
  gateLogs.map((l, i) => logRow(l.domain, i === 0 ? { evictions_untold: [node] } : {}));

/**
 * What a report of every log says when one of them is missing from what the
 * serving node could read: each log unread in turn, and a log the gesture wrote
 * with no row at all.
 */
const unreadLogs = (): (readonly [string, RetentionDomain[]])[] => [
  ...gateLogs.map(
    (unread) =>
      [
        `the ${unread.domain} log unread`,
        gateLogs.map((l) =>
          logRow(l.domain, l.domain === unread.domain ? { evictions_unreadable: true } : {}),
        ),
      ] as const,
  ),
  ["nobody can tell it of the node", untoldOf("node-4")] as const,
  ["no row for a log the gesture wrote", everyLog().slice(0, -1)] as const,
];

function report(nodes: RetentionNode[], domains: RetentionDomain[] = everyLog()): RetentionReport {
  return {
    v: 1,
    node_id: "node-1",
    at: "2026-09-24T00:00:00Z",
    domains,
    nodes,
    register_readable: true,
    presence_readable: true,
    snapshots: [],
    replica: { store_bytes: 0, projected_join_seconds: 0, rejoin_window_seconds: 0 },
    alarms: [],
  };
}

/** What the screen holds against a report served by `servedBy`. */
function held(
  gestures: Parameters<typeof heldGestures>[0],
  nodes: RetentionNode[],
  servedBy?: string,
  domains: RetentionDomain[] = everyLog(),
) {
  return heldGestures(gestures, { nodes, domains, node_id: servedBy ?? "" });
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

// A GESTURE THAT FINISHED IS HELD UNTIL THE REPORT SHOWS IT.
//
// The report is polled. Until its next answer, the row behind a dialog that
// had just said "evicted on every log — do not retry" still read "Evict…", and
// reopening it minted a fresh operation id: a second record on every log,
// re-dating the eviction. The screen now asks the report again at once, and
// until the report agrees the row reopens the gesture's own answer.
test("a complete gesture reopens as itself until the report shows it", async () => {
  const refetch = vi.fn();
  query.refetch = refetch;
  query.data = report([node(), node({ node_id: "node-1" })]);
  const sent: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      sent.push(String(input));
      return new Response(JSON.stringify(golden.answers["pending"]), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    }),
  );
  const { rerender } = render(
    <Router>
      <Panels />
    </Router>,
  );

  // A FLEET OF TWO: the only node of a fleet is held from eviction.
  fireEvent.click(rowButton("node-4", "Evict…"));
  fireEvent.change(screen.getByLabelText("Type node-4 to confirm"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(screen.getByText(/Recorded on every log/)).toBeTruthy());
  // THE REPORT IS ASKED AGAIN AT ONCE, rather than at the next poll.
  expect(refetch).toHaveBeenCalled();

  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[0]!);
  // NOT "Evict…" — which would start a second gesture over the logs this one
  // already holds.
  fireEvent.click(screen.getByRole("button", { name: "Eviction sent…" }));
  expect(screen.getByText(/Recorded on every log/)).toBeTruthy();
  expect(screen.queryByLabelText("Type node-4 to confirm")).toBeNull();
  expect(sent.length).toBe(1);
  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[0]!);

  // ONCE THE REPORT SHOWS IT, it is let go of: the node's own state decides.
  query.data = report([node({ evicted })]);
  rerender(
    <Router>
      <Panels />
    </Router>,
  );
  await waitFor(() => expect(screen.getByRole("button", { name: "Readmit…" })).toBeTruthy());
});

// A NODE THAT SOMEBODY REMOVED IS HAD BACK WHOLE, on its own page: the engine refuses to readmit it by
// itself, and its removal is what evicted and stopped it.
//
// Mutations: offer it a gesture; say what its removal did to it beside that it was removed.
test("a removed node opens its page, and is offered no gesture here", () => {
  const away = { reason: "stop", state: "stopped" } as const;
  for (const [removal, word, over] of [
    ["leaving", "being removed", { away }],
    ["out", "removed", {}],
    ["returning", "coming back", { away }],
  ] as const) {
    query.data = report([node({ removal, evicted, ...over }), node({ node_id: "node-5" })]);
    render(
      <Router>
        <Panels />
      </Router>,
    );
    const row = within(screen.getByRole("row", { name: /node-4/ }));
    expect(row.getByText(word)).toBeTruthy();
    expect(row.queryByText(/evicted|stopped|not live/)).toBeNull();
    expect(row.queryByRole("button", { name: /Evict|Readmit/ })).toBeNull();
    expect(row.getByRole("link", { name: "Open node-4" }).getAttribute("href")).toBe(
      "#/settings/nodes/node-4",
    );
    const other = within(screen.getByRole("row", { name: /node-5/ }));
    expect(other.getByRole("button", { name: "Evict…" })).toBeTruthy();
    cleanup();
  }
});

// WHAT IS HELD AGAINST A REPORT: every gesture a request can still finish, and
// every complete one the report does not show yet — and nothing the report
// already shows, or a later gesture on the node would reopen this one.
test("a held gesture is let go of exactly when the report shows it", () => {
  const complete = { opId: "op", force: false, answer: golden.answers["applied"] };
  const partial = { opId: "op", force: false, answer: golden.answers["unknown"] };
  const gestures = { "node-4:evict": complete, "node-5:evict": partial };
  const nodes = [node({ evicted }), node({ node_id: "node-5", evicted })];
  // node-4's eviction is shown and let go of; node-5's is unfinished and kept.
  expect(Object.keys(held(gestures, nodes))).toEqual(["node-5:evict"]);
  // A REPORT THAT DOES NOT SHOW IT YET keeps the complete one.
  expect(Object.keys(held(gestures, [node(), node({ node_id: "node-5" })]))).toEqual([
    "node-4:evict",
    "node-5:evict",
  ]);
  // A READMISSION IS SHOWN when the node is no longer evicted.
  const readmitted = { "node-4:readmit": complete };
  expect(held(readmitted, [node()])).toEqual({});
  expect(Object.keys(held(readmitted, [node({ evicted })]))).toEqual(["node-4:readmit"]);
});

/**
 * The serving node's own row, applied on every log through what `through`
 * answers for it — handed the log and where the golden's gesture put its record.
 */
const servingNode = (
  through: (log: (typeof gateLogs)[number]) => number,
  generation = 1,
): RetentionNode =>
  node({
    node_id: "node-1",
    live: true,
    domains: Object.fromEntries(
      gateLogs.map((log) => [
        log.domain,
        {
          generation,
          seq: through(log),
          applied_through: through(log),
          generation_state: "current",
        },
      ]),
    ) as RetentionNode["domains"],
  });

/** Applied past every record the golden's gesture wrote. */
const pastEvery = (log: (typeof gateLogs)[number]) => log.seq + 10;

// A COMPLETE GESTURE A LATER CHANGE OVERTOOK IS LET GO OF. The operator evicts
// node-4 here and, before the refetch lands, somebody readmits it from the
// command line: the report shows node-4 counted and the row read "Eviction
// sent…" for the rest of the page's life, reopening an answer with nothing to
// press. Once the node serving the report has applied every record the
// gesture wrote, its disagreement is a later change, not a lag.
test("a complete eviction somebody else undid is let go of once the report includes it", () => {
  const complete = { opId: "op", force: false, answer: golden.answers["applied"] };
  const gestures = { "node-4:evict": complete };
  // PAST EVERY RECORD THE GOLDEN'S GESTURE WROTE.
  const past = servingNode(pastEvery);
  expect(held(gestures, [node(), past], "node-1")).toEqual({});
  // The same but for one log that its damaged database can't place it on.
  const unplacedOn = (domain: string): RetentionNode => ({
    ...past,
    domains: {
      ...past.domains,
      [domain]: {
        generation: null,
        seq: null,
        applied_through: null,
        generation_state: "unknown",
      },
    },
  });
  // NOT WHILE THE SERVING NODE IS BEHIND ANY RECORD — a `pending` record it
  // has not applied is exactly why a report disagrees — nor on another
  // generation's number space, nor when it cannot say where it is.
  for (const [why, nodes, servedBy] of [
    ...gateLogs.map(
      (behind) =>
        [
          `behind the ${behind.domain} record`,
          [
            node(),
            servingNode((log) => (log.domain === behind.domain ? log.seq - 1 : log.seq + 10)),
          ],
          "node-1",
        ] as const,
    ),
    ...gateLogs.map(
      (log) =>
        [`unplaced on the ${log.domain} log`, [node(), unplacedOn(log.domain)], "node-1"] as const,
    ),
    ["another generation", [node(), servingNode(pastEvery, 2)], "node-1"] as const,
    ["no row of its own", [node()], "node-1"] as const,
    ["no serving node named", [node(), past], undefined] as const,
  ]) {
    expect(Object.keys(held(gestures, [...nodes], servedBy)), why).toEqual(["node-4:evict"]);
  }
  // AND AN UNFINISHED GESTURE IS NEVER LET GO OF THIS WAY: a request can
  // still finish it.
  const partial = {
    "node-4:evict": { opId: "op", force: false, answer: golden.answers["unknown"] },
  };
  expect(Object.keys(held(partial, [node(), past], "node-1"))).toEqual(["node-4:evict"]);
});

// A NODE THAT COULD NOT READ ITS EVICTIONS PROVES NOTHING BY SHOWING NONE. An
// unread log contributes no tombstone, so node-4 reads as not evicted there
// whatever happened — during an adoption's rename, say — and that absence let
// go of an eviction the operator had just made, offering "Evict…" again: a
// second record on every log, re-dating the first.
test("a complete eviction is held while the serving node could not read the evictions", () => {
  const gestures = {
    "node-4:evict": { opId: "op", force: false, answer: golden.answers["applied"] },
  };
  const past = servingNode(pastEvery);
  expect(held(gestures, [node(), past], "node-1")).toEqual({});
  for (const [why, domains] of unreadLogs()) {
    expect(Object.keys(held(gestures, [node(), past], "node-1", [...domains])), why).toEqual([
      "node-4:evict",
    ]);
  }
});

// NOR DOES IT PROVE A READMISSION. The operator readmits node-4 and the answer
// is complete but `pending` on the serving node; the next report cannot read
// one log's evictions, so node-4 reads as not evicted there. Letting go of the
// readmission then offered "Evict…" for a node still evicted, and the report
// after that — reading every log again — offered "Readmit…": a second record.
test("a complete readmission is held while the serving node could not read the evictions", () => {
  const gestures = {
    "node-4:readmit": {
      opId: "op",
      force: false,
      answer: { ...golden.answers["pending"]!, evicted: false },
    },
  };
  // BEHIND EVERY RECORD, so only the node's own row could release it.
  const behind = servingNode(() => 1);
  expect(held(gestures, [node(), behind], "node-1")).toEqual({});
  for (const [why, domains] of unreadLogs()) {
    expect(Object.keys(held(gestures, [node(), behind], "node-1", [...domains])), why).toEqual([
      "node-4:readmit",
    ]);
  }
});

test("a log whose evictions could not be read says so above the node block", () => {
  query.data = report(
    [node()],
    [logRow("tracker"), logRow("pages", { evictions_unreadable: true }), logRow("code")],
  );
  render(
    <Router>
      <Panels />
    </Router>,
  );
  expect(screen.getByText(/evicted nodes may not show/).textContent).toBe(
    "Couldn’t read pages’s evictions, so evicted nodes may not show.",
  );
  expect(screen.getAllByText(/evicted nodes may not show/).length).toBe(1);
});

// A RECORD NOBODY CAN READ STANDS FOR AS LONG AS NOBODY SEES TO IT, and hides its own node alone:
// another node's gesture held for it would read "sent…" for the rest of the page's life.
//
// Mutation: hold every node's gesture where a log can't tell it of one.
test("a log that can't tell of one node names it, and holds no other node's gesture", () => {
  const gestures = {
    "node-4:evict": { opId: "op", force: false, answer: golden.answers["applied"] },
  };
  const past = servingNode(pastEvery);
  expect(held(gestures, [node(), past], "node-1", untoldOf("node-9"))).toEqual({});
  query.data = report([node()], [logRow("tracker", { evictions_untold: ["node-4"] })]);
  render(
    <Router>
      <Panels />
    </Router>,
  );
  expect(screen.getByText(/a record about it can’t be read/).textContent).toBe(
    "Can’t tell whether tracker evicted node-4, because a record about it can’t be read. It’s counted there.",
  );
});

/** What the row naming one node says. */
const rowText = (nodeId: string): string =>
  screen.getByText(nodeId).closest('[role="row"]')?.textContent ?? "";

// ONLY A NODE THAT IS GONE IS DRAWN AS GONE. One that is away says what it does instead, whatever
// the lease its killed process left says, and that its eviction is refused unless forced: read as
// gone, somebody would evict a node that is restarting. One that somebody stopped is evicted as it is.
test("a node that is only away says what it does where one that is gone reads not live", () => {
  query.data = report(
    [
      servingNode(pastEvery),
      node(),
      node({ node_id: "node-5", away: { reason: "drain", state: "drained" } }),
      node({ node_id: "node-6", live: true, away: { reason: "start", state: "starting" } }),
      node({ node_id: "node-7", away: { reason: "stop", state: "stopped" } }),
    ],
    everyLog(),
  );
  render(
    <Router>
      <Panels />
    </Router>,
  );
  expect(rowText("node-4")).toContain("counted · not live");
  expect(rowText("node-7")).toContain("stopped");
  expect(rowText("node-7")).not.toContain("live");
  expect(screen.getByText("stopped").closest("[title]")).toBeNull();
  for (const [id, does] of [
    ["node-5", "drained"],
    ["node-6", "starting"],
  ] as const) {
    expect(rowText(id)).toContain(does);
    expect(rowText(id)).not.toContain("live");
    expect(screen.getByText(does).closest("[title]")?.getAttribute("title")).toBe(
      "It still runs, or comes back. Eviction needs force.",
    );
  }
  expect(screen.queryByText(/Couldn’t tell which nodes still run/)).toBeNull();
});

// AND NONE IS DRAWN AS GONE WHERE NOBODY COULD LOOK, which every row reads like then.
test("where the node asked couldn't tell which nodes still run, none reads not live", () => {
  query.data = {
    ...report([node({ node_id: "node-1" }), node()], everyLog()),
    presence_readable: false,
  };
  render(
    <Router>
      <Panels />
    </Router>,
  );
  expect(screen.getByText(/Couldn’t tell which nodes still run/)).toBeTruthy();
  expect(rowText("node-4")).not.toContain("live");
});

// WHAT THE NODE COULDN'T READ IS SAID, so that an alarm that isn't shown isn't taken for over.
test("what the node couldn't read is named, and an unmeasured store has no size", () => {
  query.data = {
    ...report([node()], everyLog()),
    unread: [
      { source: "backup_points", kept: false, alarms: ["backup_age"] },
      { source: "trim_floors", kept: false, alarms: [] },
    ],
    replica: {
      store_bytes: 0,
      projected_join_seconds: 0,
      rejoin_window_seconds: 0,
      store_unmeasured: "input/output error",
    },
  };
  render(
    <Router>
      <Panels />
    </Router>,
  );
  expect(screen.getByText(/Couldn’t read backup points, trim floors/)).toBeTruthy();
  expect(screen.getAllByText("Unknown").length).toBe(2);
});

// A LOG'S OWN PAGE NAMES THE SAME NODES, and says the same of one that is away, whether or not
// it ever published a position there.
test("a log's page says what a node that is only away does", () => {
  query.data = report(
    [
      servingNode(pastEvery),
      node({ node_id: "node-5", live: true, away: { reason: "drain", state: "drained" } }),
      {
        ...servingNode(pastEvery),
        node_id: "node-6",
        away: { reason: "restart", state: "waiting" },
      },
    ],
    everyLog(),
  );
  render(
    <Router>
      <DomainScreen name={gateLogs[0]!.domain} />
    </Router>,
  );
  expect(rowText("node-1")).toContain("live");
  for (const [id, does] of [
    ["node-5", "drained"],
    ["node-6", "restarting"],
  ] as const) {
    expect(rowText(id)).toContain(does);
    expect(rowText(id)).not.toContain("live");
  }
});

test("the row offers a new eviction once a readmission elsewhere overtook this one", async () => {
  query.refetch = vi.fn();
  query.data = report([node(), servingNode(() => 1)]);
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify(golden.answers["applied"]), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
    ),
  );
  const { rerender } = render(
    <Router>
      <Panels />
    </Router>,
  );
  fireEvent.click(rowButton("node-4", "Evict…"));
  fireEvent.change(screen.getByLabelText("Type node-4 to confirm"), {
    target: { value: "node-4" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Evict" }));
  await waitFor(() => expect(screen.getByText(/evicted on every log/)).toBeTruthy());
  fireEvent.click(screen.getAllByRole("button", { name: "Close" })[0]!);
  expect(screen.getByRole("button", { name: "Eviction sent…" })).toBeTruthy();

  // READMITTED FROM THE COMMAND LINE, and the serving node has applied past
  // every one of this gesture's records: node-4 reads counted, and the row is
  // the node's own state again.
  query.data = report([node(), servingNode(pastEvery)]);
  rerender(
    <Router>
      <Panels />
    </Router>,
  );
  await waitFor(() => expect(screen.queryByRole("button", { name: "Eviction sent…" })).toBeNull());
  expect(rowButton("node-4", "Evict…")).toBeTruthy();
});

/**
 * The gate button on one node's row: the one whose nearest ancestor naming a
 * node names this one — the row, whose first cell is the node id.
 */
function rowButton(nodeId: string, name: string): HTMLElement {
  const rowOf = (b: HTMLElement): string => {
    for (let at = b.parentElement; at; at = at.parentElement) {
      const text = at.textContent ?? "";
      if (/node-\d/.test(text)) return text;
    }
    return "";
  };
  const button = screen.getAllByRole("button", { name }).find((b) => rowOf(b).includes(nodeId));
  if (!button) throw new Error(`no ${name} button on ${nodeId}'s row`);
  return button;
}
