/**
 * The audit reads four subsystems as one feed, and says what it cannot see.
 *
 * Three claims, and each is the whole reason the screen exists:
 *
 *  1. IT ASKS FOR WHO WAS WRITING. Both history feeds are asked with
 *     `actor_kinds`, not with a set of handles — an `operator` commit carries
 *     a token's own label where an `agent` one carries a seat handle, so the
 *     two name spaces are disjoint, and the set of people is the roster, which
 *     changes. Asked by handle, this screen would quietly lose every write
 *     made by somebody who has since left, which is the one write an audit is
 *     usually opened to find.
 *  2. FOUR SOURCES, ONE ORDER. A tracker commit, a page change, a config
 *     revision and a credential write are four honest records in four places;
 *     read separately they cannot answer "what did we change on Tuesday".
 *  3. A PAGE THAT DID NOT REACH THE WINDOW SAYS SO. Only the tracker's feed
 *     takes a wall-clock window; the other three are narrowed here, so a busy
 *     company's window can extend past the oldest row that arrived — and a
 *     screen silent about that is claiming those rows do not exist.
 */

import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

import { toCsv } from "@crewlethq/ui";
import {
  Audit,
  artifactDetail,
  auditCsv,
  pastEventHistory,
  runtimeDetail,
  runtimeWhere,
  writerOf,
} from "./Audit.tsx";
import { Router } from "~/app/router.tsx";
import { ACT_ERRORS } from "~/contract/errors.ts";
import { useAgents, useClient, useConnection, useEngineHealth, useOrg } from "~/lib/store-hooks.ts";
import { QueryError, type QueryName } from "~/protocol/index.ts";
import { withDerived } from "~/test/org.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { settled } from "~/test/settle.ts";

vi.mock("~/lib/store-hooks.ts", async () => {
  const actual =
    await vi.importActual<typeof import("~/lib/store-hooks.ts")>("~/lib/store-hooks.ts");
  return {
    ...actual,
    useClient: vi.fn(),
    useConnection: vi.fn(),
    useOrg: vi.fn(),
    useEngineHealth: vi.fn(() => null),
    useAgents: vi.fn(() => []),
  };
});

/** An answer as the engine writes one, under its mark (`test/engineAnswer.ts`). */
const json = (body: unknown, status = 200) => engineJson(body, status);

/**
 * The engine's two REST reads this screen makes — the credential listing and
 * the identity trail — each answered as told, every read recorded by its path.
 */
let restAnswers: {
  secrets: () => Response;
  identity: () => Response | Promise<Response>;
};
let restReads: { path: string; query: URLSearchParams }[] = [];

/** The reads made of one REST path, in order. */
const readsOf = (path: string) => restReads.filter((r) => r.path === path);

beforeEach(() => {
  location.hash = "#/settings/audit";
  restReads = [];
  restAnswers = {
    secrets: () => json({ secrets: [] }),
    identity: () => json({ events: [], next: 0, position: "CREWLET_IAM_LOG@1:1" }),
  };
  Object.defineProperty(globalThis, "fetch", {
    writable: true,
    value: vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), "http://engine.test");
      restReads.push({ path: url.pathname, query: url.searchParams });
      if (url.pathname === "/iam/audit") return restAnswers.identity();
      if (url.pathname === "/secrets") return restAnswers.secrets();
      return json({});
    }),
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.useRealTimers();
  // The tab's visibility goes back to jsdom's own, which stops the clock.
  delete (document as { visibilityState?: unknown }).visibilityState;
  location.hash = "";
});

/**
 * A clock only the test moves, started half way through a minute — so a few
 * seconds passing cross no minute, and a poll a minute on comes after one —
 * in a tab that is VISIBLE, which the shared clock ticks only in. Nothing
 * moves it but the case, so what a case waits for after it is a signal
 * ([settledScreen]), never testing-library's waits, which never look again
 * on a frozen clock.
 */
function clockMidMinute() {
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  vi.useFakeTimers();
  vi.setSystemTime(Math.ceil(Date.now() / 60_000) * 60_000 + 30_000);
}

/** Every read the screen asked has answered and been drawn: its questions and its REST reads. */
const settledScreen = (query: { mock: { calls: unknown[] } }) =>
  settled(
    () => query.mock.calls.length,
    () => restReads.length,
  );

/** An instant inside every window this screen offers. */
const RECENTLY = new Date(Date.now() - 60_000).toISOString();

function commit(over: Record<string, unknown> = {}) {
  return {
    id: "h-1",
    log_seq: 1,
    log_stream: "CREWLET_WORK_LOG",
    log_generation: 1,
    at: RECENTLY,
    effective_at: RECENTLY,
    kind: "removed",
    actor: "U0FOUNDER",
    actor_kind: "operator",
    subject_kind: "task",
    subject_id: "t-1",
    subject_key: "ENG-9",
    excerpt: "took it off the board",
    notified: false,
    ...over,
  };
}

/** The socket's answers, one per question; an Error is the question refused. */
function serving(answers: Partial<Record<QueryName, unknown>> = {}) {
  const query = vi.fn(async (what: string) => {
    const answer = answers[what as QueryName];
    if (answer instanceof Error) throw answer;
    // THE NOTICES EVERY TAB READS, withholding nothing unless a case says.
    if (what === "operator_notices") return answer ?? { notices: [], withheld: [] };
    return answer ?? {};
  });
  vi.mocked(useClient).mockReturnValue({ socket: { query } } as never);
  vi.mocked(useConnection).mockReturnValue({ connected: true, accessRefused: null } as never);
  vi.mocked(useOrg).mockReturnValue(
    withDerived({
      name: "Acme",
      roles: [
        { name: "Ada Okonkwo", handle: "ada", kind: "agent" },
        { name: "Jane Founder", handle: "jane", kind: "human" },
      ],
    }) as never,
  );
  return query;
}

const mount = () =>
  render(
    <Router>
      <Audit />
    </Router>,
  );

/** The parameters one question was actually asked with. */
function asked(query: ReturnType<typeof serving>, what: QueryName): Record<string, unknown> {
  const calls = query.mock.calls as unknown as [string, Record<string, unknown>?][];
  return calls.findLast(([name]) => name === what)?.[1] ?? {};
}

// IT ASKS BY KIND, ON BOTH FEEDS.
test("both history feeds are asked for who was writing, not for a list of people", async () => {
  const query = serving({ work_activity: { records: [], complete: true } });
  mount();
  await waitFor(() => expect(asked(query, "work_activity").actor_kinds).toBeTruthy());

  for (const what of ["work_activity", "page_activity"] as const) {
    const kinds = String(asked(query, what).actor_kinds ?? "");
    expect(kinds, what).toContain("operator");
    // A PERSON AT THE DASHBOARD AND A TOKEN ARE DIFFERENT KINDS, and both are
    // an operator's write: the tracker refuses to record a token under a seat
    // handle precisely so the distinction survives, and an audit asking for
    // one of them is an audit missing half of what it is for.
    expect(kinds, what).toContain("human");
    expect(asked(query, what).actor, what).toBeUndefined();
  }
  // AND THE ONE FEED THAT TAKES A CLOCK IS GIVEN ONE. `from`/`to` bound the
  // AUTHORED instants, which is what a person typing "last week" means.
  expect(asked(query, "work_activity").from).toBeTruthy();
  expect(asked(query, "work_activity").to).toBeTruthy();
});

// FOUR SOURCES, ONE FEED, NEWEST FIRST.
test("a tracker commit, a page change and a config revision land in one list", async () => {
  serving({
    work_activity: { records: [commit()], complete: true },
    page_activity: {
      changes: [
        {
          id: "p-1",
          page_id: "pg-1",
          kind: "saved",
          actor: "ada",
          actor_kind: "human",
          at: RECENTLY,
          log_seq: 2,
          title: "Deploy runbook",
          container: "ENG",
          excerpt: "rewrote the rollback step",
        },
      ],
      complete: true,
    },
    config_audit: [
      {
        revision_id: "rev-abcdef12",
        summary: "turn on the Slack integration",
        source: "dashboard",
        created_by: "founder",
        created_by_kind: "operator",
        created_at: RECENTLY,
      },
    ],
  });
  mount();

  await waitFor(() => expect(screen.getByText("took it off the board")).toBeTruthy());
  expect(screen.getByText("rewrote the rollback step")).toBeTruthy();
  expect(screen.getByText("turn on the Slack integration")).toBeTruthy();
  // AND EVERY ROW SAYS WHICH KIND OF WRITER MADE IT, which is the fact that
  // separates "a person did this" from "a token did" from "the engine did".
  expect(screen.getAllByText("operator").length).toBeGreaterThan(0);
  expect(screen.getAllByText("human").length).toBeGreaterThan(0);
});

// A PURGED TASK IS NOT A LINK.
//
// Its rows are destroyed and this entry is the only evidence it existed, so an
// anchor here is a NotFound on the one row a reader most wants to follow.
test("a purge names its key and does not link to a page that is gone", async () => {
  serving({
    work_activity: {
      records: [commit({ kind: "purged", excerpt: "duplicate of ENG-4" })],
      complete: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("duplicate of ENG-4")).toBeTruthy());
  // BY ROLE, not by walking up from a span: a grid wraps each cell, so the
  // wrapper's own `closest("a")` is null whether or not the anchor is INSIDE
  // it — an assertion that passes either way.
  expect(screen.getByText("ENG-9")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "ENG-9" })).toBeNull();
  // A removal of a task that still exists IS a link, which is what makes the
  // case above about the purge rather than about the column.
  cleanup();
  serving({ work_activity: { records: [commit()], complete: true } });
  mount();
  await waitFor(() => expect(screen.getByText("took it off the board")).toBeTruthy());
  expect(screen.getByRole("link", { name: "ENG-9" })).toBeTruthy();
});

// A SHORT PAGE IS REPORTED, NOT SWALLOWED.
//
// The three sources with no server-side window are asked for their newest page
// and narrowed here. A window reaching further back than that page does is a
// window this screen cannot honestly claim to have covered.
test("a source whose page stops inside the window says so", async () => {
  const old = new Date(Date.now() - 60_000).toISOString();
  serving({
    work_activity: { records: [], complete: true },
    // A FULL PAGE whose oldest row is still inside the window: the page
    // filled up before it reached the start, so there are older rows the
    // screen never saw.
    page_activity: {
      changes: Array.from({ length: 100 }, (_, i) => ({
        id: `p-${i}`,
        page_id: "pg-1",
        kind: "saved",
        actor: "ada",
        actor_kind: "human",
        at: old,
        log_seq: 100 - i,
        title: "Deploy runbook",
        container: "ENG",
        excerpt: `edit ${i}`,
      })),
      complete: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText(/newest rows/)).toBeTruthy());
  // AND IT NAMES WHICH SOURCE. "Some of this may be missing" is a caption
  // nobody can act on; "Doclet shows only its newest rows" says where to
  // look.
  expect(screen.getByText(/newest rows/).textContent).toBe(
    "Only the newest rows of Doclet are shown.",
  );
});

// THE EXPORT IS WHAT IS ON SCREEN.
//
// A file that carried more than the grid shows cannot be reconciled with the
// page it was exported from; one that claimed to be complete would be a claim
// about rows this screen never read. And a comma or a quote in a summary must
// not shift every later column — which is the failure that makes a CSV export
// worse than none, because a spreadsheet opens it without complaint.
test("the export escapes what a spreadsheet would otherwise split", () => {
  const csv = auditCsv([
    {
      id: "config:rev-1",
      at: "2031-04-16T00:00:00Z",
      source: "config",
      kind: "dashboard",
      actor: "founder",
      actorKind: "human",
      through: "pat:0192f00d",
      subject: "rev-1",
      detail: 'turn on Slack, and say "done"',
    },
  ]);
  const [header, row] = csv.split("\r\n");
  expect(header).toBe("at,where,who,who_kind,through,what,to,detail,node,failed");
  expect(row).toContain(",pat:0192f00d,");
  // A COMMA OR A QUOTE IN A CELL IS QUOTED, its quotes doubled, so it never
  // moves the columns after it: ten columns, whatever the detail held.
  const detail = '"turn on Slack, and say ""done"""';
  expect(row).toContain(detail);
  expect(row?.replace(detail, "DETAIL").split(",")).toHaveLength(10);
  // AND A NEWLINE IN A CELL IS QUOTED, so the row stays one record.
  const multi = auditCsv([
    {
      id: "config:rev-3",
      at: "2031-04-16T00:00:00Z",
      source: "config",
      kind: "dashboard",
      actor: "founder",
      actorKind: "human",
      through: "",
      subject: "rev-3",
      detail: "line one\nline two",
    },
  ]);
  expect(multi.split("\r\n")[1]).toContain('"line one\nline two"');
});

// A CELL SOMEBODY ELSE WROTE IS NEVER A FORMULA. A summary is text a model or a
// person typed, and a spreadsheet evaluates a leading `=` in it when the file
// opens — so the export marks it as text, the spreadsheet's own way.
test("the export opens a formula-looking cell as text", () => {
  const csv = auditCsv([
    {
      id: "config:rev-2",
      at: "2031-04-16T00:00:00Z",
      source: "config",
      kind: "dashboard",
      actor: "founder",
      actorKind: "human",
      through: "",
      subject: "rev-2",
      detail: '=HYPERLINK("https://example.com","click")',
    },
  ]);
  expect(csv.split("\r\n")[1]).toContain(`"'=HYPERLINK(""https://example.com"",""click"")"`);
  // AND A COUNT STAYS A NUMBER: only text is marked, so a negative number is
  // still one a spreadsheet sums.
  expect(toCsv(["n"], [[-3]])).toBe("n\r\n-3\r\n");
});

// A PERSON BOUND TO A SEAT WRITES AS THE SEAT, AND A LOGIN IS NOT A SEAT.
//
// A bound person's write names their seat, kind `human`, and draws that seat
// as a person, linked. A credential bound to none writes under its whole login,
// kind `operator`, which no chart holds — so the cell fell to the chart's
// default and drew it as an agent's squircle, linking to a seat page that does
// not exist.
test("a bound person is drawn as their seat, and a login as plain text", async () => {
  serving({
    work_activity: {
      records: [
        commit({ id: "h-1", actor: "maya.lee", actor_kind: "operator", excerpt: "unbound write" }),
        commit({
          id: "h-2",
          actor: "token:deploy",
          actor_kind: "operator",
          excerpt: "a Tier A token's write",
        }),
        commit({
          id: "h-3",
          actor: "jane",
          actor_kind: "human",
          operator_id: "pat:0192f00d",
          excerpt: "bound write",
        }),
      ],
      complete: true,
    },
  });
  const { container } = mount();
  await waitFor(() => expect(screen.getByText("unbound write")).toBeTruthy());

  // UNBOUND: the human circle and the login, with nothing to follow.
  expect(screen.getByText("maya.lee")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /maya/ })).toBeNull();
  expect(screen.getByText("token:deploy")).toBeTruthy();
  expect(screen.queryByRole("link", { name: /token:deploy/ })).toBeNull();
  // BOUND: the seat, by its name, linked — and the credential it came through
  // in its own column.
  const bound = screen.getByRole("link", { name: /Jane Founder/ });
  expect(bound.getAttribute("href")).toBe("#/company/org/seats/jane");
  // IN WORDS, its id behind the copy control rather than cut on the row.
  expect(
    screen.getByRole("button", { name: "Copy the personal access token's id, 0192f00d" }),
  ).toBeTruthy();
  expect(screen.queryByText("pat:0192f00d")).toBeNull();
  // ALL THREE ARE CIRCLES: the kit's outline for a person.
  expect(container.querySelectorAll(".crewlet-avatar--human").length).toBe(3);
  expect(container.querySelectorAll(".crewlet-avatar--agent").length).toBe(0);
  // No row links to a seat named after a login.
  for (const link of container.querySelectorAll("a[href^='#/company/org/seats/']")) {
    expect(link.getAttribute("href")).not.toMatch(/maya|token/);
  }
});

test("writerOf: a login is a person's, a seat is the chart's, and the engine is named", () => {
  const seatOf = (handle: string) =>
    handle === "cto" ? { name: "CTO", kind: "agent" as const } : null;
  expect(writerOf({ actor: "maya.lee", actorKind: "operator" }, seatOf)).toEqual({
    as: "login",
    name: "maya.lee",
  });
  // A SEAT THE CHART HOLDS keeps the chart's word; one it no longer holds
  // takes the kind its write was recorded under.
  expect(writerOf({ actor: "cto", actorKind: "human" }, seatOf)).toMatchObject({
    as: "seat",
    kind: "agent",
  });
  expect(writerOf({ actor: "gone", actorKind: "human" }, seatOf)).toMatchObject({
    as: "seat",
    kind: "human",
  });
  // THE ENGINE, NAMED: a node's seed and a loop both write as `system`.
  expect(writerOf({ actor: "node-a", actorKind: "system" }, seatOf)).toEqual({
    as: "system",
    name: "node-a",
  });
  // THE ADVISOR IN WORDS, never by the login its own requests are recorded under.
  expect(writerOf({ actor: "engine:advisor", actorKind: "system" }, seatOf)).toEqual({
    as: "system",
    name: "the Advisor",
  });
  expect(writerOf({ actor: "", actorKind: "" }, seatOf)).toEqual({ as: "engine" });
  // THE IDENTITY TRAIL'S PRINCIPAL KINDS read the same way: a machine is a
  // login, the engine the system, and a person their seat only where the
  // chart holds one by that address.
  expect(writerOf({ actor: "ci:release", actorKind: "machine" }, seatOf)).toEqual({
    as: "login",
    name: "ci:release",
  });
  expect(writerOf({ actor: "sweep", actorKind: "engine" }, seatOf)).toEqual({
    as: "system",
    name: "sweep",
  });
  expect(writerOf({ actor: "jane.doe", actorKind: "person" }, seatOf)).toEqual({
    as: "login",
    name: "jane.doe",
  });
  expect(writerOf({ actor: "cto", actorKind: "person" }, seatOf)).toMatchObject({ as: "seat" });
});

// A CONFIG REVISION SAYS WHAT WROTE IT, AND THE ROW BELIEVES IT.
//
// The row used to be labelled `operator` whatever wrote the revision — so a
// node's boot seed and the reconcile loop's reload after sealing a credential
// read as a person's writes. The kind is the revision's own now.
test("a config revision is labelled with the kind it recorded, not with operator", async () => {
  serving({
    config_audit: [
      {
        revision_id: "rev-seed0001",
        summary: "seeded from company.yaml",
        source: "file",
        created_by: "node-a",
        created_by_kind: "system",
        created_at: RECENTLY,
      },
      {
        revision_id: "rev-loop0001",
        summary: "reload after provisioning sealed a credential",
        source: "api",
        created_by: "reconcile loop",
        created_by_kind: "system",
        created_at: RECENTLY,
      },
    ],
  });
  mount();
  await waitFor(() => expect(screen.getByText("seeded from company.yaml")).toBeTruthy());
  expect(screen.getByText("node-a")).toBeTruthy();
  expect(screen.getByText("reconcile loop")).toBeTruthy();
  expect(screen.getAllByText("system")).toHaveLength(2);
  // NO ROW IS AN OPERATOR'S: none of these was a person's write.
  expect(screen.queryByText("operator")).toBeNull();
  expect(screen.queryByText("the engine")).toBeNull();
});

/** One runtime audit row, as the event log lists it: payload-free, with the
 *  dimensions the store promoted into its tags. */
function runtimeEvent(over: Record<string, unknown> = {}) {
  return {
    id: "ev-1",
    type: "operator_acted",
    timestamp: RECENTLY,
    source: "operator",
    actor: "jane",
    summary: "jane ran update_work_item: refused (conflict)",
    category: "lifecycle",
    trace_id: "",
    span_id: "",
    parent_span_id: "",
    topic: "",
    failed: true,
    tags: {
      node: "node-b",
      actor_kind: "human",
      operator_id: "session:0192f00e",
      tool: "update_work_item",
    },
    ...over,
  };
}

// THE FIFTH SOURCE: EVERY CALL, WHATEVER BECAME OF IT.
//
// A refused tool call and a backup change no tracker or wiki record, so the
// four histories hold nothing about either. The runtime audit does, and it is
// asked for by the source the engine stamps on it, over the same window.
test("runtime calls are merged in, drawn as their author, and narrowed by Where", async () => {
  const query = serving({
    work_activity: { records: [commit()], complete: true },
    events: {
      events: [
        runtimeEvent(),
        runtimeEvent({
          id: "ev-2",
          type: "backup_requested",
          failed: false,
          summary: "jane backed up to /var/backups/one (12 streams)",
          tags: {
            node: "node-a",
            actor_kind: "human",
            operator_id: "session:0192f00e",
            dir: "/var/backups/one",
          },
        }),
      ],
      next: null,
      exhausted: true,
      coverage: { nodes: [{ id: "node-a", answered: true, error: "" }], complete: true },
    },
  });
  mount();
  // THE OUTCOME, the author and the tool left to the cells beside it: the
  // summary's "jane ran update_work_item: refused (conflict)" said both again,
  // the author by a handle.
  await waitFor(() => expect(screen.getByText("Refused (conflict).")).toBeTruthy());
  expect(screen.queryByText(/ran update_work_item/)).toBeNull();
  // WHERE IT WAS MADE: the tool's own place, never "Runtime".
  const call = screen
    .getByText("Refused (conflict).")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(call).getByText("Worklet")).toBeTruthy();
  expect(asked(query, "events").source).toBe("operator");
  expect(asked(query, "events").since).toBeTruthy();
  expect(asked(query, "events").until).toBeTruthy();

  // WHAT WAS DONE: the tool a call ran, and a backup as a backup.
  expect(screen.getByText("update work item")).toBeTruthy();
  expect(screen.getByText("backup")).toBeTruthy();
  // TO WHAT: a backup's directory, linked to the backups it is one of; a tool
  // call's arguments are never recorded, and the cell says so.
  const dirLink = screen.getByRole("link", { name: "/var/backups/one" });
  expect(dirLink.getAttribute("href")).toBe("#/settings/backups");
  // CUT WITH AN ELLIPSIS AT THE COLUMN, the whole directory on the title.
  expect(dirLink.getAttribute("title")).toBe("/var/backups/one");
  expect(dirLink.classList.contains("truncate")).toBe(true);
  expect(screen.getByText("Not recorded")).toBeTruthy();
  // WHO: the seat the person wrote as, with the KIND and the CREDENTIAL the
  // engine recorded on the row — never "operator" for a bound person's call.
  expect(screen.getAllByRole("link", { name: /Jane Founder/ }).length).toBe(2);
  expect(
    screen.getAllByRole("button", { name: "Copy the signed-in session's id, 0192f00e" }).length,
  ).toBe(2);
  expect(screen.getByText("took it off the board")).toBeTruthy();

  // AND A CALL'S PLACE IS A WHERE OF ITS OWN: `kind=backups` is the backup
  // call alone, not the tracker's record nor the Worklet call.
  cleanup();
  location.hash = "#/settings/audit?kind=backups";
  serving({
    work_activity: { records: [commit()], complete: true },
    events: {
      events: [
        runtimeEvent(),
        runtimeEvent({
          id: "ev-2",
          type: "backup_requested",
          failed: false,
          summary: "jane backed up to /var/backups/one (12 streams)",
          tags: { node: "node-a", actor_kind: "human", dir: "/var/backups/one" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() =>
    expect(screen.getByText("Backed up to /var/backups/one (12 streams).")).toBeTruthy(),
  );
  expect(screen.queryByText("took it off the board")).toBeNull();
  expect(screen.queryByText("Refused (conflict).")).toBeNull();
});

// A WATCH OF AN AGENT'S BROWSER IS A LIVE ROW NAMING THE AGENT: its start and
// its end each a "browser watch", the agent named from the record's `agent_id`
// through the agents push and the chart's name for it, linked to Live's
// executors, and the two told apart by their detail. Nothing the box showed is
// in either.
//
// Mutation: map the watch to another Where in runtimeWhere, and the row is not
// Live's.
test("a watch of an agent's browser is a Live row naming the agent", async () => {
  vi.mocked(useAgents).mockReturnValue([{ agent_id: "id-ada", handle: "ada" }] as never);
  const watch = (id: string, summary: string) =>
    runtimeEvent({
      id,
      type: "executor_browser_watched",
      failed: false,
      summary,
      tags: {
        node: "node-a",
        actor_kind: "human",
        operator_id: "session:0192f00e",
        agent_id: "id-ada",
      },
    });
  serving({
    events: {
      events: [
        watch("ev-start", "jane started watching ada's browser"),
        watch("ev-end", "jane stopped watching ada's browser after 4m12s: they closed it"),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Started watching ada's browser.")).toBeTruthy());
  const ended = screen
    .getByText("Stopped watching ada's browser after 4m12s: they closed it.")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(ended).getByText("browser watch")).toBeTruthy();
  expect(within(ended).getByText("Live")).toBeTruthy();
  const agent = within(ended).getByRole("link", { name: "Ada Okonkwo" });
  expect(agent.getAttribute("href")).toBe("#/live/executors");
  expect(screen.getAllByText("browser watch").length).toBe(2);
  expect(runtimeWhere({ type: "executor_browser_watched", tags: {} })).toBe("live");
});

// A TAKE OF AN AGENT'S BROWSER IS A LIVE ROW NAMING THE AGENT, as a watch is:
// its take, its release and its hand-back told apart by their detail, the
// hand-back saying what the person said they did.
//
// Mutation: map the take to another Where in runtimeWhere, and the row is not
// Live's.
test("a take of an agent's browser is a Live row naming the agent", async () => {
  vi.mocked(useAgents).mockReturnValue([{ agent_id: "id-ada", handle: "ada" }] as never);
  const gesture = (id: string, summary: string) =>
    runtimeEvent({
      id,
      type: "executor_browser_controlled",
      failed: false,
      summary,
      tags: {
        node: "node-a",
        actor_kind: "human",
        operator_id: "session:0192f00e",
        agent_id: "id-ada",
      },
    });
  serving({
    events: {
      events: [
        gesture("ev-take", "jane took control of ada's browser"),
        gesture("ev-release", "jane let go of ada's browser"),
        gesture(
          "ev-hand-back",
          "jane handed ada's browser back with a note, saying they did what they took it for",
        ),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Took control of ada's browser.")).toBeTruthy());
  const released = screen
    .getByText("Let go of ada's browser.")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(released).getByText("browser control")).toBeTruthy();
  expect(within(released).getByText("Live")).toBeTruthy();
  expect(within(released).getByRole("link", { name: "Ada Okonkwo" }).getAttribute("href")).toBe(
    "#/live/executors",
  );
  const handed = screen
    .getByText("Handed ada's browser back with a note, saying they did what they took it for.")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(handed).getByText("browser control")).toBeTruthy();
  expect(runtimeWhere({ type: "executor_browser_controlled", tags: {} })).toBe("live");
});

// A SEAT'S TRUST IN A REPOSITORY'S CONFIG IS AN ACCESS ROW NAMING THE
// REPOSITORY, whoever acted: the seat in its own run, or a person revoking it,
// linked to Settings › Access › Repository configs, where it is revoked.
//
// Mutation: map the trust to another Where in runtimeWhere, draw its subject
// from another tag, or drop its path, and the row is not this one.
test("a repository config trust is an Access row naming the repository", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-trust",
          type: "repo_config_trust_acted",
          actor: "cto",
          failed: false,
          summary: "cto trusted the antigravity-cli config of repository web (3f2a9c1b7d04)",
          tags: { node: "node-a", actor_kind: "agent", action: "trust", repo: "web" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() =>
    expect(
      screen.getByText("Trusted the antigravity-cli config of repository web (3f2a9c1b7d04)."),
    ).toBeTruthy(),
  );
  const row = screen
    .getByText("repository config trust")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByRole("link", { name: "web" }).getAttribute("href")).toBe(
    "#/settings/repo-configs",
  );
  expect(within(row).getByText("Access")).toBeTruthy();
  expect(runtimeWhere({ type: "repo_config_trust_acted", tags: { repo: "web" } })).toBe("access");
});

// A REPAIR OF THE DAMAGED REPOSITORY COPIES IS A GITLET ROW that says how many
// were being repaired and names no repository, the Advisor's own among them,
// since every damaged copy is asked for at once.
//
// Mutation: map it to another Where in runtimeWhere, or leave its empty cell
// saying "Not recorded", and the row is not this one.
test("a repair of the damaged repository copies is a Gitlet row", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-repair",
          type: "code_repair_requested",
          actor: "engine:advisor",
          failed: false,
          summary: "engine:advisor had 2 damaged repository copies repaired",
          tags: { node: "node-a", actor_kind: "system", operator_id: "engine:advisor" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() =>
    expect(screen.getByText("Had 2 damaged repository copies repaired.")).toBeTruthy(),
  );
  const row = screen
    .getByText("repository repair")
    .closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByText("Every damaged copy")).toBeTruthy();
  expect(within(row).getByText("Gitlet")).toBeTruthy();
  expect(runtimeWhere({ type: "code_repair_requested", tags: {} })).toBe("gitlet");
});

// AN ORDER TO A NODE NAMES THE NODE THAT WAS TOLD, not the one that took the request,
// which is the row's own node.
//
// Mutation: read the row's node for its subject.
test("a node told to restart is a row about that node", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-order",
          type: "node_ordered",
          actor: "ada",
          failed: false,
          summary: "ada told node-b to restart",
          tags: { node: "node-a", action: "restart", ordered_node: "node-b" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Told node-b to restart.")).toBeTruthy());
  const row = screen.getByText("node restart").closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByRole("link", { name: "node-b" }).getAttribute("href")).toBe(
    "#/settings/nodes/node-b",
  );
  expect(within(row).getByText("Nodes")).toBeTruthy();
});

// THE COMPANY'S DATA SENT ONTO THREE SERVERS, AND CALLED OFF, is about that data, not an order with a
// word of the engine's for its kind.
//
// Mutation: say the action as it is, for either.
test.each(["grow", "stay_alone"])("a node told to %s is a row about the company's data", async (action) => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-grow",
          type: "node_ordered",
          actor: "ada",
          failed: false,
          summary: "ada did something about the data",
          tags: { node: "node-a", action, ordered_node: "node-a" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  const kind = await screen.findByText("company’s data");
  const row = kind.closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByRole("link", { name: "node-a" }).getAttribute("href")).toBe(
    "#/settings/nodes/node-a",
  );
});

// WHAT WAS DONE ABOUT A SERVER THAT JOINS IS A ROW ABOUT THE NODE THAT IT BECAME, once it is one, and
// never about the one that took the request, which is the row's own node.
//
// Mutation: read the row's node for its subject, or leave the type out of what is read.
test("a server that joins is a row about the node that it becomes", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-let-in",
          type: "node_join_acted",
          actor: "ada",
          failed: false,
          summary: "ada let a server join as node-d",
          tags: { node: "node-a", action: "approve", ordered_node: "node-d" },
        }),
        runtimeEvent({
          id: "ev-code",
          type: "node_join_acted",
          actor: "ada",
          failed: false,
          summary: "ada made a code for a server to join with",
          tags: { node: "node-a", action: "make" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  const rowOf = async (said: string) =>
    (await screen.findByText(said)).closest(".crewlet-data-grid__row") as HTMLElement;
  const letIn = await rowOf("Let a server join as node-d.");
  expect(within(letIn).getByRole("link", { name: "node-d" }).getAttribute("href")).toBe(
    "#/settings/nodes/node-d",
  );
  const made = await rowOf("Made a code for a server to join with.");
  expect(within(made).getByText("No node yet")).toBeTruthy();
  for (const row of [letIn, made]) {
    expect(within(row).getByText("server joining")).toBeTruthy();
    expect(within(row).getByText("Nodes")).toBeTruthy();
    expect(within(row).queryByText("node-a")).toBeNull();
  }
});

// A CHANGE OF WHAT THE WHOLE FLEET HAS ONE VALUE OF IS A ROW ABOUT EVERY NODE, and not about the
// one that took the request, which is the row's own node.
//
// Mutation: read the row's node for its subject, leave the type out of what is read, or lead to the
// page's other view.
test("a change of the whole fleet's settings is a row about every node", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-fleet",
          type: "fleet_settings_changed",
          actor: "ada",
          failed: false,
          summary: "ada changed for the whole fleet: stream.replicas from 1 to 3",
          tags: { node: "node-a" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() =>
    expect(
      screen.getByText("Changed for the whole fleet: stream.replicas from 1 to 3."),
    ).toBeTruthy(),
  );
  const row = screen.getByText("fleet settings").closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByRole("link", { name: "Every node" }).getAttribute("href")).toBe(
    "#/settings/nodes?view=settings",
  );
  expect(within(row).getByText("Nodes")).toBeTruthy();
});

// A STORE THAT SOMEBODY GAVE UP IS A ROW ABOUT THE COMPANY'S FILES, and leads to where they are among
// the fleet's settings.
//
// Mutation: leave the type out of what is read, or lead to the settings without theirs.
test("a store that was given up is a row about the company's files", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-store",
          type: "object_store_given_up",
          actor: "ada",
          failed: false,
          summary: "ada gave up the object store nats",
          tags: { node: "node-a" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Gave up the object store nats.")).toBeTruthy());
  const row = screen.getByText("object store").closest(".crewlet-data-grid__row") as HTMLElement;
  expect(within(row).getByRole("link", { name: "The company’s files" }).getAttribute("href")).toBe(
    "#/settings/nodes?view=settings&at=store.objects.backend",
  );
  expect(within(row).getByText("Nodes")).toBeTruthy();
});

// ANOTHER ENCRYPTION KEY IS A ROW ABOUT THE COMPANY'S SECRETS, where it is seen to: that somebody
// asked for one, and that one came into use, which Crewlet says itself.
//
// Mutation: leave the type out of what is read, or lead to the nodes.
test("another encryption key is a row about the company's secrets", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-key-in-use",
          type: "fleet_key_acted",
          actor: "Crewlet",
          failed: false,
          summary: "Crewlet brought another encryption key into use",
          tags: { node: "node-a", action: "use" },
        }),
        runtimeEvent({
          id: "ev-key-asked-for",
          type: "fleet_key_acted",
          actor: "ada",
          failed: false,
          summary: "ada renewed the encryption key",
          tags: { node: "node-b", action: "renew" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Renewed the encryption key.")).toBeTruthy());
  expect(screen.getByText("Brought another encryption key into use.")).toBeTruthy();
  const kinds = screen.getAllByText("encryption key");
  expect(kinds).toHaveLength(2);
  for (const kind of kinds) {
    const row = kind.closest(".crewlet-data-grid__row") as HTMLElement;
    expect(
      within(row).getByRole("link", { name: "The company’s secrets" }).getAttribute("href"),
    ).toBe("#/settings/secrets");
    expect(within(row).getByText("Credentials")).toBeTruthy();
  }
});

// A CALL MADE IN CHATLET OR GITLET SAYS SO, and the filter offers both: every
// call was "Runtime", and the filter had no Chatlet or Gitlet to pick.
// EXPORT FOLDS INTO "MORE" ON A PHONE: beside the window's five choices, the
// bar's menu and Ask, its label is cut short at 390px. The bar hides
// what a screen marks `page-action-folds` at that width (frame.css), and the
// screen publishes the same gesture to the menu. Mutation: drop the mark and
// the button stays on the phone's one line.
test("the export folds into the phone's More menu", async () => {
  serving({ events: { events: [runtimeEvent()], next: null, exhausted: true } });
  mount();
  await waitFor(() => expect(screen.getByText("Refused (conflict).")).toBeTruthy());
  const exportButton = screen.getByRole("button", { name: /Export CSV/ });
  expect(exportButton.closest(".page-action-folds")).not.toBeNull();
});

// THE AUDIT LOG WITHHELD FROM THE COMPANY'S PLAN (ADR-0209) reads none of its
// sources and says so, linking to the plan page with what was asked: the
// trail is refused, and the rest alone would be a partial log under its name.
//
// Mutation: draw the screen whatever the notices say, and its sources are asked.
test("an audit log withheld reads no source and links to the plan page", async () => {
  const query = serving({
    operator_notices: {
      notices: [],
      withheld: [
        { feature: "audit_log", plan_page: "https://console.example.com/plan?want=audit_log" },
      ],
    },
  });
  mount();
  await waitFor(() =>
    expect(screen.getByText("The audit log isn’t part of this company’s plan")).toBeTruthy(),
  );
  expect(screen.getByRole("link", { name: /See the plan/ }).getAttribute("href")).toBe(
    "https://console.example.com/plan?want=audit_log",
  );
  const asked = (query.mock.calls as unknown as [string][]).map(([what]) => what);
  expect(asked.filter((what) => what !== "operator_notices")).toEqual([]);
});

// THE EXPORT WITHHELD is pressed as ever and answered with the notice and its
// plan link; nothing is downloaded, and every row stays on the screen.
//
// Mutation: keep the download button whatever the notices say, and the press
// downloads where it should be refused.
test("an export withheld answers the press with the notice, and downloads nothing", async () => {
  const download = vi.spyOn(URL, "createObjectURL");
  const query = serving({
    events: { events: [runtimeEvent()], next: null, exhausted: true },
    operator_notices: {
      notices: [],
      withheld: [
        {
          feature: "audit_export",
          plan_page: "https://console.example.com/plan?want=audit_export",
        },
      ],
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("Refused (conflict).")).toBeTruthy());
  await settledScreen(query);
  expect(screen.queryByText(/Exporting the audit log isn’t part/)).toBeNull();
  act(() => screen.getByRole("button", { name: /Export CSV/ }).click());
  expect(
    screen.getByText("Exporting the audit log isn’t part of this company’s plan"),
  ).toBeTruthy();
  expect(screen.getByRole("link", { name: /See the plan/ }).getAttribute("href")).toBe(
    "https://console.example.com/plan?want=audit_export",
  );
  expect(download).not.toHaveBeenCalled();
  expect(screen.getByText("Refused (conflict).")).toBeTruthy();
  download.mockRestore();
});

test("a call says the part of the product it was made in", () => {
  expect(runtimeWhere({ type: "operator_acted", tags: { tool: "mark_chat_read" } })).toBe(
    "chatlet",
  );
  expect(runtimeWhere({ type: "operator_acted", tags: { tool: "code_open_change" } })).toBe(
    "gitlet",
  );
  expect(runtimeWhere({ type: "operator_acted", tags: { tool: "git_push", repo: "web" } })).toBe(
    "gitlet",
  );
  expect(runtimeWhere({ type: "model_acted", tags: {} })).toBe("models");
  expect(runtimeWhere({ type: "operator_acted", tags: { tool: "no_such_tool" } })).toBe("runtime");
  expect(
    runtimeDetail({
      type: "operator_acted",
      actor: "jane-founder",
      summary: "jane-founder ran mark_chat_read: applied",
      tags: { tool: "mark_chat_read" },
    }),
  ).toBe("Applied.");
});

// A GIT PUSH IS DRAWN AGAINST ITS REPOSITORY. A refused push writes no row in
// the code domain, so the runtime audit's repository is the only record of
// where it was refused; every other tool call still records no subject.
//
// The row is the one Gitlet writes: the seat the person pushed as for
// its author, kind `human`, and the machine token git presented as the
// credential (`pat:<id>`), in the store's `actor_kind` and `operator_id` tags.
test("a git push names its repository as what it was done to", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-push",
          summary: "jane ran git_push on nimbus-web: refused (protected_force)",
          tags: {
            node: "node-a",
            actor_kind: "human",
            operator_id: "pat:0192f0a1",
            tool: "git_push",
            repo: "nimbus-web",
          },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("git push")).toBeTruthy());
  expect(screen.getByText("nimbus-web")).toBeTruthy();
  expect(screen.queryByText("Not recorded")).toBeNull();
  // WHO: the seat, and the token the push came through.
  expect(screen.getByRole("link", { name: /Jane Founder/ })).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Copy the personal access token's id, 0192f0a1" }),
  ).toBeTruthy();
});

// A MODEL GESTURE IS DRAWN AS WHAT WAS DONE TO WHICH MODEL, linked to the
// models, and the secret names a credential call touched stay in its summary.
test("a model gesture names its action and its entry", async () => {
  serving({
    work_activity: { records: [], complete: true },
    events: {
      events: [
        runtimeEvent({
          id: "ev-3",
          type: "model_acted",
          failed: false,
          summary: "jane set the credential of model sonnet (ANTHROPIC_API_KEY_SONNET)",
          tags: {
            node: "node-a",
            actor_kind: "human",
            operator_id: "session:0192f00e",
            action: "device_sign_in",
            provider_key: "sonnet",
          },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("model device sign in")).toBeTruthy());
  const entry = screen.getByRole("link", { name: "sonnet" });
  expect(entry.getAttribute("href")).toBe("#/settings/models");
});

/** One row of the company trail of every artifact, as `artifact_trail` answers it. */
function trailRow(over: Record<string, unknown> = {}) {
  return {
    artifact: "0192f00e-0000-7000-8000-00000000a001",
    title: "Salary review",
    owner: "jane",
    position: 41,
    op_id: "op-1",
    op: "read_elevated",
    outcome: "applied",
    number: 2,
    actor: { name: "root@example.com", kind: "operator", operator_id: "session:0192f00e" },
    elevated: true,
    at: RECENTLY,
    summary: {},
    ...over,
  };
}

// EVERY ARTIFACT'S HISTORY IS THE SEVENTH SOURCE (D09). An administrator's
// read of somebody's private artifact is recorded only in that artifact's own
// history, which its owner and editors see; here it is found company-wide,
// said in words, linked to the artifact and narrowed by Where.
test("every artifact's history is merged in, an administrator's read said in words", async () => {
  const query = serving({
    work_activity: { records: [commit()], complete: true },
    artifact_trail: {
      entries: [
        trailRow(),
        trailRow({
          position: 40,
          op: "publish",
          number: 3,
          elevated: false,
          actor: { name: "jane", kind: "human" },
        }),
      ],
      complete: true,
    },
  });
  mount();
  await waitFor(() =>
    expect(screen.getByText("Read version 2 as an administrator, with no share")).toBeTruthy(),
  );
  expect(asked(query, "artifact_trail").limit).toBe(200);
  // THE ROW'S OWN SENTENCE, and the op as a word a reader knows, never the
  // log's `read_elevated`.
  expect(screen.getByText("Published version 3")).toBeTruthy();
  expect(screen.getByText("admin read")).toBeTruthy();
  expect(screen.queryByText("read elevated")).toBeNull();
  const links = screen.getAllByRole("link", { name: "Salary review" });
  expect(links[0]?.getAttribute("href")).toBe("#/artifacts/0192f00e-0000-7000-8000-00000000a001");
  expect(screen.getByText("took it off the board")).toBeTruthy();

  // AND `kind=artifacts` IS THE ARTIFACT ROWS ALONE.
  cleanup();
  location.hash = "#/settings/audit?kind=artifacts";
  serving({
    work_activity: { records: [commit()], complete: true },
    artifact_trail: { entries: [trailRow()], complete: true },
  });
  mount();
  await waitFor(() =>
    expect(screen.getByText("Read version 2 as an administrator, with no share")).toBeTruthy(),
  );
  expect(screen.queryByText("took it off the board")).toBeNull();
});

const NAMES = {
  audience: (raw: string) => (raw === "seat:pat" ? "Pat Mills" : raw),
  seat: (handle: string) => (handle === "pat" ? "Pat Mills" : handle),
};

test("artifactDetail: a refusal says why in words, and an override says it was one", () => {
  expect(
    artifactDetail(
      trailRow({
        op: "publish",
        outcome: "refused",
        reason: "head_moved",
        number: 0,
        elevated: false,
      }) as never,
      NAMES,
    ),
  ).toBe("Refused: a newer version was published first");
  expect(artifactDetail(trailRow({ op: "trash", elevated: true, number: 0 }) as never, NAMES)).toBe(
    "Moved it to the trash (as an administrator)",
  );
  expect(
    artifactDetail(
      trailRow({
        op: "share",
        elevated: false,
        number: 0,
        summary: { audience: "seat:pat", role: "editor" },
      }) as never,
      NAMES,
    ),
  ).toBe("Shared it with Pat Mills: can edit");
});

test("a trail row whose artifact is gone names it as an artifact, unlinked", async () => {
  serving({
    artifact_trail: {
      entries: [trailRow({ title: "", op: "purge_begin", number: 0, elevated: false })],
      complete: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText("artifact 0192f00e")).toBeTruthy());
  expect(screen.getByText("Began deleting it for good")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "artifact 0192f00e" })).toBeNull();
});

test("a refused artifact trail names the grant, and the other sources stand", async () => {
  serving({
    work_activity: { records: [commit()], complete: true },
    artifact_trail: new QueryError("unauthorized", { reason: "no_grant", grants: ["admin"] }),
  });
  mount();
  await waitFor(() => expect(screen.getByText("took it off the board")).toBeTruthy());
  expect(screen.getByText(/Reading every artifact's history needs Admin/)).toBeTruthy();
});

// A WINDOWED PAGE THAT FILLED IS REPORTED TOO. The runtime audit and the
// tracker's feed are windowed by the engine, but a page is still a page: a busy
// week reaches further back than one, and the screen must not claim it saw the
// whole window.
test("a windowed source whose page filled says so", async () => {
  serving({
    events: {
      events: Array.from({ length: 200 }, (_, i) => runtimeEvent({ id: `ev-${i}` })),
      next: null,
      exhausted: false,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText(/newest rows/)).toBeTruthy());
  // A NOTICE OF ITS OWN, never the card header's one line, which cut an
  // earlier sentence short at every width.
  const note = screen.getByText(/newest rows/);
  expect(note.textContent).toBe("Only the newest rows of Tool calls are shown.");
  expect(note.closest(".crewlet-card")).toBeNull();
});

// THE IDENTITY TRAIL'S PAGE SAYS WHETHER MORE FOLLOWS, short of its limit or
// not: it ends at a size in bytes too. The CONTROL is the same page with nothing
// after it. Mutation: judge it by how many rows arrived and nothing is said.
test.each([
  [40, 1],
  [0, 0],
])("a short identity page whose next is %i is reported %i times", async (next, notices) => {
  restAnswers.identity = () => json({ events: [identityEntry()], next, position: "" });
  serving({});
  mount();
  await waitFor(() => expect(screen.getByText("invited sam.okafor")).toBeTruthy());
  expect(screen.queryAllByText("Only the newest rows of Identity are shown.")).toHaveLength(
    notices,
  );
});

// EVERY SOURCE THAT FILLED IS NAMED, in one notice. The two smallest pages
// (the wiki's 100 and the configuration's 50) keep the grid this case draws
// small.
test("two sources whose pages filled are named together", async () => {
  serving({
    page_activity: {
      changes: Array.from({ length: 100 }, (_, i) => ({
        id: `p-${i}`,
        page_id: "pg-1",
        kind: "saved",
        actor: "ada",
        actor_kind: "human",
        at: RECENTLY,
        log_seq: 100 - i,
        title: "Deploy runbook",
        container: "ENG",
        excerpt: `edit ${i}`,
      })),
      complete: true,
    },
    config_audit: Array.from({ length: 50 }, (_, i) => ({
      revision_id: `rev-${i}`,
      summary: `revision ${i}`,
      source: "api",
      created_by: "founder",
      created_by_kind: "operator",
      created_at: RECENTLY,
    })),
  });
  mount();
  await waitFor(() => expect(screen.getByText(/newest rows/)).toBeTruthy());
  expect(screen.getByText(/newest rows/).textContent).toBe(
    "Only the newest rows of Doclet and Configuration are shown.",
  );
});

// AN EMPTY "TO" SAYS WHY, IN THE ROW'S OWN TERMS. "Not recorded" is the
// runtime audit's policy about a tool call's ARGUMENTS; a backup row that
// carries no directory tag is a different fact and must not borrow it.
test("an empty To cell says why in the row's own terms", async () => {
  serving({
    events: {
      events: [
        runtimeEvent({
          id: "ev-nodir",
          type: "backup_requested",
          failed: false,
          summary: "U0FOUNDER backed up to /var/backups/two (12 streams)",
          tags: { node: "node-a" },
        }),
      ],
      next: null,
      exhausted: true,
    },
  });
  mount();
  await waitFor(() => expect(screen.getByText(/backed up to \/var\/backups\/two/)).toBeTruthy());
  expect(screen.getByText("No directory recorded")).toBeTruthy();
  expect(screen.queryByText("Not recorded")).toBeNull();
});

/** One entry of the identity trail, as `GET /iam/audit` answers it. */
function identityEntry(over: Record<string, unknown> = {}) {
  return {
    id: "ih-1",
    class: "change",
    object_kind: "person",
    object_id: "0198f0a0-0000-7000-8000-0000000000e5",
    person: "0198f0a0-0000-7000-8000-0000000000e5",
    op: "invite",
    actor: "jane",
    actor_kind: "person",
    operator_id: "session:0192f00e",
    summary: "invited sam.okafor",
    at: RECENTLY,
    position: 41,
    ...over,
  };
}

// THE SIXTH SOURCE: WHO CAN REACH THE COMPANY, AND WHO CHANGED IT.
//
// An invitation, a grant edit and a revoked token change no tracker or wiki
// record either. The identity estate keeps its own trail, which the route
// pages by POSITION — so the window's start is handed over as an instant for
// the route to resolve.
test("the identity trail is merged in, asked from the window's start", async () => {
  restAnswers.identity = () =>
    json({ events: [identityEntry()], next: 0, position: "CREWLET_IAM_LOG@1:41" });
  serving({ work_activity: { records: [commit()], complete: true } });
  mount();
  await waitFor(() => expect(screen.getByText("invited sam.okafor")).toBeTruthy());
  const read = readsOf("/iam/audit")[0]!;
  expect(Date.parse(read.query.get("at") ?? "")).toBeLessThan(Date.now() - 6 * 86_400_000);
  expect(read.query.get("limit")).toBe("200");
  // ITS AUTHOR drawn as the seat the chart holds by that address, and the
  // credential it came through beside it.
  expect(screen.getAllByRole("link", { name: /Jane Founder/ }).length).toBeGreaterThan(0);
  expect(
    screen.getAllByRole("button", { name: "Copy the signed-in session's id, 0192f00e" }).length,
  ).toBeGreaterThan(0);
  // AND THE REST STAND beside it.
  expect(screen.getByText("took it off the board")).toBeTruthy();
});

// AN IDENTITY ENTRY NAMES WHOSE IT IS by the login the engine joins in, where
// a page of id prefixes said whose session opened to nobody. The CONTROL is an
// entry about somebody removed, which has no login and keeps its short id.
// Mutation: name every subject by its id and the logins are nowhere.
test("an identity entry names whose it is by their login", async () => {
  restAnswers.identity = () =>
    json({
      events: [
        identityEntry({ login: "sam.okafor", summary: "invited sam" }),
        identityEntry({
          id: "ih-2",
          class: "session",
          object_kind: "session",
          object_id: "01a10f3d-0000-7000-8000-000000000001",
          op: "open",
          login: "sam.okafor",
          summary: "signed in",
          position: 42,
        }),
        identityEntry({ id: "ih-3", summary: "removed", position: 43 }),
      ],
      next: 0,
      position: "CREWLET_IAM_LOG@1:43",
    });
  serving({});
  mount();
  await waitFor(() => expect(screen.getByText("sam.okafor's session")).toBeTruthy());
  expect(screen.getAllByText("sam.okafor").length).toBeGreaterThan(0);
  expect(screen.getAllByText("person 0198f0a0").length).toBeGreaterThan(0);
});

// A REFUSED TRAIL IS SAID, AND THE REST STAND: the directory's trail is
// Admin's, and a reader refused it keeps every other source.
test("a refused identity trail names the grant, and the other sources stand", async () => {
  restAnswers.identity = () =>
    json({ error: "unauthorized", reason: "no_grant", grants: ["admin"] }, 403);
  serving({ work_activity: { records: [commit()], complete: true } });
  mount();
  await waitFor(() =>
    expect(screen.getByText(/Reading the identity trail needs Admin/)).toBeTruthy(),
  );
  expect(screen.getByText("took it off the board")).toBeTruthy();
});

// A SOURCE REFUSED ON AUTHORITY IS WITHHELD, AND THE REST STAND.
//
// The section opens on Admin, and so do the configuration's revisions. A node
// that refuses one source anyway, and only that source, still shows the
// sources it answered rather than the refusal banner alone, which hid every
// row of the sources the reader may read.
test("a source refused on authority names its grant, and the other sources stand", async () => {
  serving({
    work_activity: { records: [commit()], complete: true },
    config_audit: new QueryError("unauthorized", { reason: "no_grant", grants: ["admin"] }),
  });
  mount();
  await waitFor(() => expect(screen.getByText("took it off the board")).toBeTruthy());
  expect(screen.getByText(/Reading the configuration's revisions needs Admin/)).toBeTruthy();
  expect(screen.queryByText(/no access would change that/)).toBeNull();
});

// TWO SOURCES REFUSED IN THE SAME WORDS ARE ONE SENTENCE: a refusal naming no
// grant says no access (`lib/refusal.ts`'s `authorityWords`) whichever source
// it refused, and the notice said it once a source, keyed by the sentence.
test("two sources refused in the same words are said once", async () => {
  serving({
    work_activity: { records: [commit()], complete: true },
    config_audit: new QueryError("unauthorized"),
    artifact_trail: new QueryError("unauthorized"),
  });
  mount();
  await waitFor(() => expect(screen.getByText("took it off the board")).toBeTruthy());
  expect(screen.getAllByText(ACT_ERRORS.unauthorized)).toHaveLength(1);
});

// AND A REFUSAL REPLACES WHAT IT REFUSED: rows read before a grant was taken
// away are not drawn under the sentence saying they are withheld.
test("a source refused after it answered takes its rows off the grid", async () => {
  clockMidMinute();
  const query = serving();
  let asked = 0;
  query.mockImplementation(async (what: string) => {
    if (what === "operator_notices") return { notices: [], withheld: [] };
    if (what !== "config_audit") return {};
    if (asked++ > 0) {
      throw new QueryError("unauthorized", { reason: "no_grant", grants: ["admin"] });
    }
    return [
      {
        revision_id: "rev-seed0001",
        summary: "seeded from company.yaml",
        source: "file",
        created_by: "node-a",
        created_by_kind: "system",
        created_at: RECENTLY,
      },
    ];
  });
  mount();
  await settledScreen(query);
  expect(screen.getByText("seeded from company.yaml")).toBeTruthy();
  for (let second = 0; second < 61; second++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
  }
  expect(screen.getByText(/Reading the configuration's revisions needs Admin/)).toBeTruthy();
  expect(screen.queryByText("seeded from company.yaml")).toBeNull();
});

// THE WINDOW IS NOT THE SECOND HAND.
//
// The windowed questions were keyed on edges read off the one-second clock,
// so each was asked again every tick — the fleet-wide event read among them,
// whose answer can take two seconds and was dropped for the next tick's.
test("a second passing asks the windowed sources nothing again", async () => {
  clockMidMinute();
  const query = serving({ work_activity: { records: [], complete: true } });
  mount();
  const asks = (what: QueryName) => query.mock.calls.filter(([name]) => name === what).length;
  await settledScreen(query);
  expect(asks("events")).toBeGreaterThan(0);
  const before = { work: asks("work_activity"), events: asks("events") };
  await act(async () => {
    await vi.advanceTimersByTimeAsync(3_000);
  });
  expect(asks("work_activity")).toBe(before.work);
  expect(asks("events")).toBe(before.events);
});

// THE WINDOW ENDS WITH THE POLL IN PROGRESS, after the clock even on a minute.
// Mutation: round the edge up with `Math.ceil`, which leaves a clock on a minute
// where it is, so a row written in that instant is past the window's end.
test("a clock on a minute asks up to the end of that minute", async () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-11-18T13:00:00Z"));
  location.hash = "#/settings/audit?window=7d";
  const query = serving({ work_activity: { records: [], complete: true } });
  mount();
  await waitFor(() => expect(asked(query, "events").until).toBeTruthy());
  expect(asked(query, "events").until).toBe("2026-11-18T13:01:00.000Z");
  expect(asked(query, "events").since).toBe("2026-11-11T13:01:00.000Z");
});

// A RE-READ OF THE TRAIL IS QUIET, AND STILL MOVES THE WINDOW.
//
// A REST read whose key changes shows nothing until it answers. Keyed on the
// window's start, the trail's rows left the grid every time the window moved,
// and a read slower than that was aborted by the next and never answered.
test("the identity trail stays on screen while its poll asks from the moved start", async () => {
  clockMidMinute();
  let answered = 0;
  restAnswers.identity = () =>
    answered++ === 0
      ? json({ events: [identityEntry()], next: 0, position: "CREWLET_IAM_LOG@1:41" })
      : new Promise<Response>(() => {});
  const query = serving({ work_activity: { records: [], complete: true } });
  mount();
  await settledScreen(query);
  expect(screen.getByText("invited sam.okafor")).toBeTruthy();

  // A SECOND AT A TIME, as the clock ticks: one jump of a minute would be
  // sixty ticks rendered inside one update.
  for (let second = 0; second < 61; second++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
  }
  const [first, second] = readsOf("/iam/audit");
  expect(second).toBeTruthy();
  expect(Date.parse(second!.query.get("at")!)).toBeGreaterThan(Date.parse(first!.query.get("at")!));
  // THE SECOND READ HAS NOT ANSWERED, and the first one's rows are still drawn.
  expect(screen.getByText("invited sam.okafor")).toBeTruthy();
});

// A WINDOW OF HUNDREDS OF ROWS IS DRAWN A PAGE AT A TIME, sorted as a whole.
//
// Every merged row in the grid made each resize lay out and refit hundreds of
// rows at once. The page is cut from the whole sorted window, never sorted on
// its own, or a press on a head would order only the rows loaded.
test("a busy window draws one page, sorted over the whole window, with more to load", async () => {
  const minutesAgo = (n: number) => new Date(Date.now() - n * 60_000).toISOString();
  const records = Array.from({ length: 120 }, (_, i) =>
    commit({ id: `h-${i}`, log_seq: i + 1, at: minutesAgo(i + 1), excerpt: `change ${i + 1}` }),
  );
  serving({ work_activity: { records, complete: true } });
  location.hash = "#/settings/audit?sort=at";
  const view = mount();

  const drawn = () => [...view.container.querySelectorAll(".crewlet-data-grid__row")];
  await waitFor(() => expect(drawn()).toHaveLength(50));
  // OLDEST FIRST OVER ALL 120, not over the first page the feed returned.
  expect(drawn()[0]?.textContent).toContain("change 120");
  expect(screen.getByText("50 of 120 shown")).toBeTruthy();

  await act(async () => screen.getByRole("button", { name: "Load more" }).click());
  expect(drawn()).toHaveLength(100);
  await act(async () => screen.getByRole("button", { name: "Load more" }).click());
  expect(drawn()).toHaveLength(120);
  expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
});

// THE SCREEN DOES NOT RE-RENDER ON THE ONE-SECOND CLOCK. Read at the root, it
// redrew every row and every control each second while nothing changed.
test("seconds passing redraw nothing on a quiet screen", async () => {
  clockMidMinute();
  const query = serving({ work_activity: { records: [commit()], complete: true } });
  const view = mount();
  await settledScreen(query);
  expect(screen.getByText("took it off the board")).toBeTruthy();
  const seen: MutationRecord[] = [];
  const watch = new MutationObserver((records) => seen.push(...records));
  watch.observe(view.container, { subtree: true, attributes: true, childList: true });
  for (let second = 0; second < 3; second++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_000);
    });
  }
  watch.disconnect();
  expect(
    seen.map((r) => `${r.type} ${(r.target as Element).className ?? ""} ${r.attributeName ?? ""}`),
  ).toEqual([]);
});

// A WINDOW WIDER THAN THE EVENT LOG KEEPS SAYS SO. Tool calls are read from the
// event log, which keeps the span the engine reports; a 90-day window drew 30
// days of them as though that were all there was.
test("a window past the event log's span says tool calls reach back only that far", async () => {
  const thirtyDays = 30 * 86_400;
  const now = Date.parse("2026-06-15T12:00:00Z");
  expect(pastEventHistory(new Date(now - 90 * 86_400_000).toISOString(), now, thirtyDays)).toBe(
    "Tool calls reach back only the last 30 days: the event log keeps none older, so this window shows none before that. The other sources are not affected.",
  );
  expect(
    pastEventHistory(new Date(now - 7 * 86_400_000).toISOString(), now, thirtyDays),
  ).toBeNull();
  // NOT KNOWN YET: nothing is claimed about a span the engine has not said.
  expect(pastEventHistory(new Date(now - 90 * 86_400_000).toISOString(), now, null)).toBeNull();

  vi.mocked(useEngineHealth).mockReturnValue({ event_history_seconds: thirtyDays } as never);
  serving({});
  location.hash = "#/settings/audit?window=90d";
  mount();
  expect(await screen.findByText(/Tool calls reach back only the last 30 days/)).toBeTruthy();
  cleanup();
  location.hash = "#/settings/audit?window=7d";
  mount();
  await act(async () => {});
  expect(screen.queryByText(/Tool calls reach back only/)).toBeNull();
});
