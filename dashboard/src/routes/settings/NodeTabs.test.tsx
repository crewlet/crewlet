/**
 * A node's page as tabs: what the fleet knows of it, and a look inside it, which the node answers
 * itself: what it logged, what runs on its machine and what its engine is busy with.
 */

import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { AssistantControlContext, type AssistantControl } from "~/app/assistant/control.ts";
import type { AwayNode } from "~/contract/fleet.ts";
import { eventually } from "~/test/settle.ts";
import { mountSettings } from "~/test/settingsScreen.tsx";
import { Fleet } from "./Fleet.tsx";
import {
  at,
  LOG,
  lookedInto,
  NATS,
  NOW,
  OLDER,
  PROFILE,
  PROGRAMS,
  type Asked,
  type Says,
} from "./nodeLooksFixtures.ts";
import { fleetOf, NODE } from "./nodeSettingsFixtures.ts";

/** Opens core-1's page over what it says of itself: one answer for each question, or a function. */
function open({
  query = "",
  says = {},
  away = [],
  nodes,
  assistant,
}: {
  query?: string;
  says?: Says;
  away?: AwayNode[];
  /** The live nodes, where not core-1 and core-2. */
  nodes?: [];
  assistant?: Partial<AssistantControl>;
} = {}): Asked[] {
  const asked = lookedInto(says);
  const page = <Fleet node={NODE} />;
  mountSettings(
    assistant ? (
      <AssistantControlContext.Provider value={assistant as AssistantControl}>
        {page}
      </AssistantControlContext.Provider>
    ) : (
      page
    ),
    { fleet: () => fleetOf(away, nodes && { nodes }) },
    { hash: `#/settings/nodes/${NODE}${query}` },
  );
  return asked;
}

const tab = (name: string) => screen.findByRole("tab", { name });
const button = (name: string | RegExp) => screen.findByRole("button", { name });
/** The grid's rows called so, each as its cells' words. */
const rowsOf = (grid: string) =>
  within(screen.getByRole("table", { name: grid }))
    .getAllByRole("row")
    .map((row) =>
      within(row)
        .queryAllByRole("cell")
        .map((cell) => cell.textContent),
    )
    .filter((cells) => cells.length > 0);
const heads = (grid: string) =>
  within(screen.getByRole("table", { name: grid }))
    .getAllByRole("columnheader")
    .map((head) => head.textContent);

beforeEach(() => {
  // The clock alone stands still: what waits for a pause or for an answer runs as ever.
  vi.useFakeTimers({ toFake: ["Date"], now: NOW });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  location.hash = "";
});

const down = (over: Partial<AwayNode> = {}): AwayNode => ({
  node: NODE,
  peer: "",
  reason: "stop",
  state: "stopped",
  by: "ada",
  since: at("13:00:00"),
  in_flight: 0,
  overdue: false,
  ...over,
});

describe("a node's tabs", () => {
  // THE NODE WORKS FOR EACH LOOK, some seconds long.
  // Mutations: ask for every look as the page opens; ask again as the reader comes back to a tab
  // without being asked to; drop the answer while the node is asked again.
  test("ask the node for a look only as each is opened, and again as somebody says so", async () => {
    let watched = 0;
    const asked = open({ says: { programs: () => ({ ...PROGRAMS, seconds: ++watched }) } });
    expect(await screen.findByText("Placement")).toBeDefined();
    expect(asked).toEqual([]);
    fireEvent.click(await tab("Programs"));
    expect(await screen.findByText(/^Watched for 1s until/)).toBeDefined();
    expect(asked).toEqual([["programs", {}]]);
    expect(location.hash).toContain("tab=programs");
    fireEvent.click(await button("Look again"));
    expect(screen.getByText("cc1plus")).toBeDefined();
    expect(await screen.findByText(/^Watched for 2s until/)).toBeDefined();
    expect(asked).toHaveLength(2);
    fireEvent.click(await tab("Overview"));
    expect(await screen.findByText("Placement")).toBeDefined();
    expect(location.hash).not.toContain("tab=");
    expect(asked).toHaveLength(2);
  });

  // Mutations: say a refusal's code; leave no way to ask again.
  test("say why the node didn't answer in its own words, and take another try", async () => {
    let tries = 0;
    open({
      query: "?tab=engine",
      says: {
        profile: () =>
          tries++ === 0
            ? [503, { error: "node_unread", detail: "another profile is being taken" }]
            : PROFILE,
      },
    });
    expect(await screen.findByText("Another profile is being taken.")).toBeDefined();
    fireEvent.click(await button("Look again"));
    expect(await screen.findByText("What the engine works on")).toBeDefined();
    expect(screen.queryByText("Another profile is being taken.")).toBeNull();
  });

  // WHAT ANSWERS FOR A NODE WHOSE ENGINE IS DOWN knows the machine and the log, and there is no
  // engine to watch. Nothing answers for one that is on its way back.
  // Mutations: offer the engine of a node that is down; offer a look at one that nothing answers for.
  test("are those that something answers for", async () => {
    const tabs = () => screen.queryAllByRole("tab").map((t) => t.textContent);
    open();
    await tab("Overview");
    expect(tabs()).toEqual(["Overview", "Log", "Programs", "Engine"]);
    cleanup();
    open({ away: [down()], nodes: [], query: "?tab=engine" });
    await tab("Overview");
    expect(tabs()).toEqual(["Overview", "Log", "Programs"]);
    cleanup();
    open({ away: [down({ state: "joining" })], nodes: [] });
    expect((await screen.findAllByText(NODE)).length).toBeGreaterThan(0);
    expect(tabs()).toEqual([]);
  });
});

describe("what a node logged", () => {
  const log = "What the node logged";

  // Mutations: ask for a window by a clock that has a minute's steps; go on from the first page's
  // own end; say the log's beginning where the window's is later.
  test("is its last hour, and goes on to the window's beginning", async () => {
    const asked = open({
      query: "?tab=log",
      says: { log: ({ until }: Record<string, string>) => (until ? OLDER : LOG) },
    });
    expect(await screen.findByText("3 lines")).toBeDefined();
    expect(asked).toEqual([["log", { level: "info", since: at("12:30:00") }]]);
    expect(screen.getByText(/The harness ended|exit status 1/)).toBeDefined();
    fireEvent.click(await button("Load older lines"));
    expect(await screen.findByText(/signal: killed/)).toBeDefined();
    expect(asked[1]).toEqual([
      "log",
      { level: "info", since: at("12:30:00"), until: at("13:10:00") },
    ]);
    expect(screen.getByText("That is the oldest line in this window.")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Load older lines" })).toBeNull();
  });

  // A NAMED WINDOW ENDS AS THE NODE IS ASKED, and another one is another question.
  // Mutations: take every named window for the same question; begin it where the last look did.
  test("is asked anew for another window, and up to the moment of each look", async () => {
    const asked = open({ query: "?tab=log" });
    await screen.findByText("3 lines");
    location.hash = `#/settings/nodes/${NODE}?tab=log&window=6h`;
    await waitFor(() => expect(asked).toHaveLength(2));
    vi.setSystemTime(NOW + 1000);
    fireEvent.click(await button("Look again"));
    await waitFor(() => expect(asked).toHaveLength(3));
    expect(asked.map(([, params]) => params.since)).toEqual([
      at("12:30:00"),
      at("07:30:00"),
      at("07:30:01"),
    ]);
  });

  // Mutation: say nothing where the log is younger than the window.
  test("says where the log itself begins later than the window", async () => {
    open({
      query: "?tab=log",
      says: { log: { ...LOG, next: undefined, kept_since: at("13:00:00") } },
    });
    expect(await screen.findByText(/^This is the oldest line the node still has/)).toBeDefined();
  });

  // Mutations: keep the arrangement by name after a press on one; leave the level or the search out
  // of what is asked.
  test("is narrowed by level, by words and by a name's press", async () => {
    const asked = open({ query: "?tab=log&by=names" });
    await screen.findByText("3 lines");
    expect(rowsOf(`${log}, by name`).map(([level, name, , lines]) => [level, name, lines])).toEqual(
      [
        ["error", "harness_failed", "2"],
        ["info", "turn_started", "1"],
      ],
    );
    fireEvent.click(await button(/harness_failed/));
    await waitFor(() => expect(asked.at(-1)![1].q).toBe("harness_failed"));
    expect(location.hash).not.toContain("by=");
    expect(await screen.findByRole("table", { name: log })).toBeDefined();
    fireEvent.click(screen.getByRole("radio", { name: "Errors" }));
    await waitFor(() =>
      expect(asked.at(-1)![1]).toEqual({
        level: "error",
        q: "harness_failed",
        since: at("12:30:00"),
      }),
    );
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: " dana  t1 " } });
    await eventually(() => expect(asked.at(-1)![1].q).toBe("dana  t1"));
  });

  // Mutation: leave out what the engine makes of a failure, or all else the line says.
  test("opens a line to all it says", async () => {
    open({ query: "?tab=log" });
    fireEvent.click(await button(/^Show the whole of harness_failed/));
    for (const said of [
      "exit status 1",
      "The harness ended before it answered.",
      "seat=dana turn_id=t1",
    ]) {
      expect(screen.getAllByText(said, { exact: false }).length, said).toBeGreaterThan(0);
    }
  });
});

describe("what runs on a node's machine", () => {
  // Mutations: call a check's box a run's; take the kernel's for another user's; leave the rest or
  // what isn't shown unsaid.
  test("is told with whose each program is, and what isn't shown", async () => {
    open({ query: "?tab=programs" });
    await screen.findByText("cc1plus");
    const rows = rowsOf("What runs on the machine");
    expect(rows.map(([program, whose]) => `${program}: ${whose}`)).toEqual([
      expect.stringMatching(/^cc1plus: .*dana$/),
      "node: The lint check",
      "sh: Box b3",
      "crewlet: Crewlet",
      "kworker: The kernel",
      "postgres: User pg",
      expect.stringMatching(/^80 more programs: /),
    ]);
    expect(screen.getByRole("link", { name: /cc1plus/ }).getAttribute("href")).toContain("t1");
    expect(screen.getByText(/what runs outside that isn’t shown/)).toBeDefined();
    expect(screen.getByText("Not shown: the_moon.")).toBeDefined();
    expect(
      screen.getByText("Work waited for a processor 42%, a disk 10% of the time."),
    ).toBeDefined();
  });

  // Mutation: draw every column always.
  test("has a column for what few machines have only where a program has it", async () => {
    open({ query: "?tab=programs" });
    await screen.findByText("cc1plus");
    expect(heads("What runs on the machine")).toEqual([
      "Program",
      "Whose",
      "Processes",
      "Cores",
      "Memory",
      "Swapped out",
      "Started",
    ]);
  });
});

describe("what a node's engine is busy with", () => {
  // Mutations: name a place by its first function; leave out whose a library's is; put what it was
  // called in for the place itself.
  test("is told by the last function of its own, and the way there opens under it", async () => {
    open({ query: "?tab=engine" });
    await screen.findByText("What the engine works on");
    expect(
      rowsOf("Where the engine kept a processor busy").map((cells) => cells.slice(-2)),
    ).toEqual([
      ["store.(*Tx).Exec in database/sql.(*Tx).ExecContext", "0.900"],
      [`(*client).readLoop of ${NATS}`, "0.200"],
      ["Other places", "0.050"],
      ["Collecting garbage", "0.100"],
    ]);
    fireEvent.click(await button("Show the way to store.(*Tx).Exec"));
    expect(
      screen.getByText(/tracker\.\(\*Applier\)\.run\s+…\s+store\.\(\*Tx\)\.Exec/),
    ).toBeDefined();
    expect(rowsOf("Where the engine’s goroutines wait").map((cells) => cells.slice(-3))).toEqual([
      ["chan receive", "1h 30m", "700"],
      ["select", expect.any(String), "12"],
      [expect.any(String), expect.any(String), "812"],
    ]);
  });

  // Mutation: draw the locks' list where nobody waited for one.
  test("lists the locks only where somebody waited for one", async () => {
    open({ query: "?tab=engine" });
    await screen.findByText("What the engine works on");
    expect(screen.queryByText("What held it up")).toBeNull();
    cleanup();
    const held = [{ waited_seconds: 2.5, path: ["store.(*Writer).Flush"] }];
    open({
      query: "?tab=engine",
      says: { profile: { ...PROFILE, locks: { waited_seconds: 3, held } } },
    });
    expect(await screen.findByText("What held it up")).toBeDefined();
    expect(rowsOf("The locks that others waited for").map((cells) => cells.at(-1))).toEqual([
      "2.500",
      "3.000",
    ]);
  });

  // THE PERSON SENDS IT, and reads what is asked in their name first.
  // Mutations: send it at once; leave the node's name out; offer it to whoever may not ask.
  test("can be asked of Ask Crewlet, where the reader may ask it anything", async () => {
    const askAbout = vi.fn();
    open({ query: "?tab=engine", assistant: { unavailable: null, askAbout } });
    fireEvent.click(await button("Ask Crewlet about this"));
    expect(askAbout.mock.calls).toEqual([[expect.stringContaining(NODE), { send: false }]]);
    cleanup();
    open({ query: "?tab=engine" });
    await screen.findByText("What the engine works on");
    expect(screen.queryByRole("button", { name: "Ask Crewlet about this" })).toBeNull();
  });
});
