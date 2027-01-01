// @vitest-environment node

/**
 * The org index every screen consumes, and the seat-state rules.
 *
 * THE HIERARCHY IS THE ENGINE'S. The projection fixture is written out field
 * for field from `internal/api`'s `OrgProjection` with its public `derived`
 * block, because every reporting line, inherited lead and placement pinned
 * here is a READING of that block rather than a rule this client applies: the
 * TypeScript copy that used to apply them had drifted from Go on four counts,
 * and nothing compared the two.
 *
 * It is resolved ONCE, into an index, because doing it per screen is how the
 * previous dashboard came to walk the whole roster once per rendered row: its
 * `managerOf` was a linear scan called per seat AND again per row, roughly
 * 80,000 array scans per event push on a 200-seat company.
 */

import { describe, expect, test } from "vitest";
import {
  activityOf,
  countedStateOf,
  handleLabel,
  indexOrg,
  labelOf,
  nameOfIn,
  leadsInLine,
  liveOnRows,
  roundLabel,
  roundOf,
  stoppedLine,
  seatWord,
  shownStateOf,
  stateGroupOf,
  stateGroupWord,
  stateWord,
  llmChain,
  mcpEnvOf,
  seatPath,
  seatSettings,
  stateLine,
  statusOf,
  staleness,
  toneOf,
  turnItemKey,
  STALE_MS,
  STALLED_MS,
  unitDirectLabel,
  unitSeatsLabel,
  unitSettings,
  unitTally,
  UNIT_TOTAL_HINT,
  principalOfSeat,
  workingLongestFirst,
  type SeatState,
} from "./seats.ts";
import { principalOfUnit } from "./artifacts/people.ts";
import { AVATAR_STATUSES } from "@crewlethq/ui";
import type {
  AgentRow,
  CompanyDocument,
  DerivedSeat,
  LiveCall,
  OrgProjection,
  WorkSummary,
} from "~/protocol/index.ts";
import {
  type Lang,
  type Node,
  lineOf,
  memberName,
  modules,
  parse,
  stringValue,
  walk,
} from "~/test/source.ts";

const seat = (over: Partial<DerivedSeat> & Pick<DerivedSeat, "handle" | "name">): DerivedSeat => ({
  kind: "agent",
  placed_by_ref: false,
  manager: "",
  managers: null,
  reports: null,
  auto_reports: null,
  ...over,
});

const org: OrgProjection = {
  name: "Acme",
  roles: [
    { name: "Jane Founder", kind: "human", manages: ["CEO"] },
    { name: "CEO", handle: "ceo", manages: ["Engineering"] },
    // A root seat whose `unit:` reference the ENGINE moved into Backend. The
    // document writes it above every unit; only the derived block says where
    // it actually sits.
    { name: "Designer" },
  ],
  units: [
    {
      id: "eng",
      name: "Engineering",
      type: "department",
      lead: "vpe",
      roles: [{ name: "VP Engineering", handle: "vpe" }],
      children: [
        {
          id: "backend",
          name: "Backend",
          type: "team",
          // No lead: it inherits VP Engineering from the parent.
          roles: [{ name: "Dev A" }, { name: "Dev B" }],
        },
      ],
    },
  ],
  derived: {
    seats: [
      seat({ handle: "jane-founder", name: "Jane Founder", kind: "human", reports: ["ceo"] }),
      seat({
        handle: "ceo",
        name: "CEO",
        manager: "jane-founder",
        managers: ["jane-founder"],
        reports: ["vpe", "dev-a", "dev-b"],
      }),
      seat({ handle: "vpe", name: "VP Engineering", manager: "ceo", managers: ["ceo"] }),
      seat({ handle: "dev-a", name: "Dev A", manager: "ceo", managers: ["ceo"] }),
      seat({ handle: "dev-b", name: "Dev B", manager: "ceo", managers: ["ceo"] }),
      seat({
        handle: "designer",
        name: "Designer",
        placed_by_ref: true,
        manager: "vpe",
        managers: ["vpe"],
        auto_reports: null,
      }),
    ],
    units: [
      {
        id: "eng",
        name: "Engineering",
        type: "department",
        lead: "vpe",
        lead_inherited: false,
        channel: "",
        channel_inherited: false,
        seats: ["vpe"],
      },
      {
        id: "backend",
        name: "Backend",
        type: "team",
        lead: "vpe",
        lead_inherited: true,
        channel: "",
        channel_inherited: false,
        seats: ["dev-a", "dev-b", "designer"],
      },
    ],
  },
};

const index = indexOrg(org);

// A LEAD IS ANYBODY ABOVE IN THE CHART, as the engine reads "somebody in
// their line" (`leadsOf` walks every ancestor): a founder leads everybody.
describe("who leads whom", () => {
  test("a direct manager and every manager above are in the line", () => {
    expect(leadsInLine(index, "ceo", "dev-a")).toBe(true);
    expect(leadsInLine(index, "jane-founder", "dev-a")).toBe(true);
    expect(leadsInLine(index, "jane-founder", "designer")).toBe(true);
  });

  test("a peer, a report and the person themselves are not", () => {
    expect(leadsInLine(index, "dev-a", "dev-b")).toBe(false);
    expect(leadsInLine(index, "dev-a", "ceo")).toBe(false);
    expect(leadsInLine(index, "ceo", "ceo")).toBe(false);
  });

  // A CONFIG CAN EXPRESS A CYCLE, which the engine's own walk ends; so does
  // this one, rather than hanging the tab.
  test("a management cycle ends the walk", () => {
    const loop = indexOrg({
      name: "Loop",
      roles: [
        { name: "A", handle: "a" },
        { name: "B", handle: "b" },
        { name: "C", handle: "c" },
      ],
      units: [],
      derived: {
        units: [],
        seats: [
          seat({ handle: "a", name: "A", managers: ["b"], reports: ["b"] }),
          seat({ handle: "b", name: "B", managers: ["a"], reports: ["a"] }),
          seat({ handle: "c", name: "C" }),
        ],
      },
    });
    expect(leadsInLine(loop, "c", "a")).toBe(false);
    expect(leadsInLine(loop, "b", "a")).toBe(true);
  });
});

describe("the engine's hierarchy", () => {
  test("every role becomes a seat, wherever the document wrote it", () => {
    expect(index.seats.map((s) => s.name).sort()).toEqual([
      "CEO",
      "Designer",
      "Dev A",
      "Dev B",
      "Jane Founder",
      "VP Engineering",
    ]);
  });

  // THE HANDLE IS THE ENGINE'S AND IS NEVER DERIVED HERE. The copy this
  // replaced lower-cased "İlker" into `i-lker` where Go derives `ilker`, and
  // the handle keys a seat's memory — so a link pinning the client's version
  // pointed at nothing.
  test("a handle is the engine's, declared or not", () => {
    // Dev A's document entry declares none: the handle is the derived one.
    expect(index.byName.get("Dev A")?.handle).toBe("dev-a");
    expect(index.byName.get("CEO")?.handle).toBe("ceo");
    expect(index.byName.get("Dev A")?.key).toBe("dev-a");
  });

  // A LINK STILL REACHES A SEAT ADDRESSED FROM A DOCUMENT ENTRY THAT DECLARES
  // NO HANDLE: the seat screen resolves a name as well as a handle, and the
  // rule lives in one place.
  test("a seat is addressed by its handle, or by name where none is known", () => {
    expect(seatPath(index.byName.get("Dev A")!)).toEqual(["company", "org", "seats", "dev-a"]);
    expect(seatPath({ handle: "", name: "Dev A" })).toEqual(["company", "org", "seats", "Dev A"]);
  });

  // ONLY THE ENGINE KNOWS WHERE A ROOT SEAT SITS. The document wrote Designer
  // above every unit; its `unit:` reference put it in Backend.
  test("a root seat the engine placed sits in its unit, and says it was placed", () => {
    const designer = index.byName.get("Designer")!;
    expect(designer.unit?.name).toBe("Backend");
    expect(designer.placedByRef).toBe(true);
    expect(index.rootSeats.map((s) => s.name).sort()).toEqual(["CEO", "Jane Founder"]);
  });

  test("a unit with no lead of its own takes the inherited one, marked", () => {
    // It behaves identically to an explicit lead everywhere in the engine, so
    // hiding the difference is how an operator comes to think a unit is
    // unmanaged.
    const backend = index.units.find((u) => u.name === "Backend")!;
    expect(backend.effectiveLead?.name).toBe("VP Engineering");
    expect(backend.leadInherited).toBe(true);
    expect(index.units.find((u) => u.name === "Engineering")!.leadInherited).toBe(false);
    expect(index.byName.get("Dev A")?.unitLead).toBe("VP Engineering");
    expect(index.byName.get("Dev A")?.unitChain.map((u) => u.name)).toEqual([
      "Engineering",
      "Backend",
    ]);
  });

  test("reporting lines are the engine's", () => {
    expect(
      index.byName
        .get("CEO")!
        .reports.map((r) => r.name)
        .sort(),
    ).toEqual(["Dev A", "Dev B", "VP Engineering"]);
    expect(index.byName.get("Dev A")!.manager?.name).toBe("CEO");
    expect(index.byName.get("CEO")!.manager?.name).toBe("Jane Founder");
  });

  // THE BLOCK IS READ, NEVER REFUSED: the engine derives it from the same
  // document as the tree in the same call, so there is no mismatch to guard,
  // and the index is built in the sidebar, outside every error boundary — so
  // a handle the block mentions without listing is skipped, never thrown on.
  test("a handle the block does not list is skipped rather than thrown on", () => {
    const dangling = indexOrg({
      ...org,
      derived: {
        ...org.derived!,
        seats: (org.derived!.seats ?? []).map((d) =>
          d.handle === "dev-a" ? { ...d, manager: "nobody-here", managers: ["nobody-here"] } : d,
        ),
        units: (org.derived!.units ?? []).map((u) =>
          u.name === "Backend" ? { ...u, seats: [...(u.seats ?? []), "ghost"] } : u,
        ),
      },
    });
    expect(dangling.byName.get("Dev A")!.manager).toBeNull();
    expect(dangling.byName.get("Dev A")!.managers).toEqual([]);
    expect(dangling.units.find((u) => u.name === "Backend")!.seats.map((s) => s.handle)).toEqual([
      "dev-a",
      "dev-b",
      "designer",
    ]);
  });

  // A NAME HELD TWICE IS TWO SEATS, each with its own document entry: a name
  // is prose, and as many seats as a company likes may share one. A declared
  // handle pairs first; only an entry declaring none is claimed by its name.
  test("two seats with one name each pair with their own entry", () => {
    const twice = indexOrg({
      name: "Twice",
      roles: [
        { name: "Ops", handle: "ops-night", goal: "nights" },
        { name: "Ops", goal: "days" },
      ],
      units: [],
      derived: {
        units: [],
        seats: [seat({ handle: "ops", name: "Ops" }), seat({ handle: "ops-night", name: "Ops" })],
      },
    });
    expect(twice.seats.map((s) => [s.handle, s.goal])).toEqual([
      ["ops", "days"],
      ["ops-night", "nights"],
    ]);
  });

  // AN ENTRY DECLARING A HANDLE IS THAT SEAT'S AND NOBODY ELSE'S: a namesake
  // the block lists under another handle never borrows it, even with no
  // entry of its own left to claim.
  //
  // Mutation: let a name claim an entry declaring another handle, and the
  // second seat draws the first one's goal.
  test("a namesake never claims an entry declaring another seat's handle", () => {
    const one = indexOrg({
      name: "One",
      roles: [{ name: "Ops", handle: "ops-night", goal: "nights" }],
      units: [],
      derived: {
        units: [],
        seats: [seat({ handle: "ops", name: "Ops" }), seat({ handle: "ops-night", name: "Ops" })],
      },
    });
    expect(one.seats.map((s) => [s.handle, s.goal])).toEqual([
      ["ops", ""],
      ["ops-night", "nights"],
    ]);
  });

  // UNITS PAIR BY KEY, never by position or by name: two teams may share a
  // name, and the block need not list them in the document's order.
  //
  // Mutation: pair by position, and each Platform takes the other's lead.
  test("units pair with the block by key", () => {
    const twins = indexOrg({
      name: "Twins",
      roles: [],
      units: [
        { id: "platform", name: "Platform", roles: [{ name: "Ada", handle: "ada" }] },
        { id: "platform-2", name: "Platform", roles: [{ name: "Bo", handle: "bo" }] },
      ],
      derived: {
        seats: [seat({ handle: "ada", name: "Ada" }), seat({ handle: "bo", name: "Bo" })],
        units: [
          {
            id: "platform-2",
            name: "Platform",
            type: "team",
            lead: "bo",
            lead_inherited: false,
            channel: "p2",
            channel_inherited: false,
            seats: ["bo"],
          },
          {
            id: "platform",
            name: "Platform",
            type: "team",
            lead: "ada",
            lead_inherited: false,
            channel: "p1",
            channel_inherited: false,
            seats: ["ada"],
          },
        ],
      },
    });
    expect(twins.units.map((u) => [u.id, u.effectiveLead?.handle, u.channel])).toEqual([
      ["platform", "ada", "p1"],
      ["platform-2", "bo", "p2"],
    ]);
    expect(twins.byHandle.get("bo")?.unit?.id).toBe("platform-2");
  });

  // NOTHING YET IS AN EMPTY COMPANY. Before the projection arrives, and on
  // `{}` (a node running no company), there is no tree and no block.
  test("an org not read yet, and a node with no company, are an empty hierarchy", () => {
    for (const nothing of [undefined, null, {}]) {
      const empty = indexOrg(nothing);
      expect(empty.seats).toEqual([]);
      expect(empty.units).toEqual([]);
    }
  });

  test("a human seat holds a place in the hierarchy", () => {
    // Addressable-only: no runtime, no inbox, no LLM — but escalation has to
    // terminate at a person.
    const founder = index.byName.get("Jane Founder");
    expect(founder?.kind).toBe("human");
    expect(founder?.reports.map((r) => r.name)).toEqual(["CEO"]);
  });

  test("nobody manages themselves", () => {
    for (const s of index.seats) {
      expect(s.reports.map((r) => r.name)).not.toContain(s.name);
    }
  });
});

// ---------------------------------------------------------------------------
// The guarded half
// ---------------------------------------------------------------------------

// EVERYTHING BELOW IS OFF THE COMPANY DOCUMENT, not the projection. `/org` is
// anonymously readable, so email, the model chain, the token budget, contact
// identities, `mcp_env`, `space:` and `id:` are not on it at all.
// AS THE ENGINE STORES IT: every seat carries the handle the engine minted for
// it and every unit the key, because those — never a name — are what the
// document is addressed by.
const doc: CompanyDocument = {
  name: "Acme",
  roles: [
    {
      name: "Jane Founder",
      handle: "jane-founder",
      kind: "human",
      contact: { accounts: { desk: "acc-founder" } },
    },
    { name: "CEO", handle: "ceo", email: "ceo@example.com", token_budget: { week: 250000 } },
  ],
  units: [
    {
      name: "Engineering",
      id: "eng",
      mcp_env: { github: { GITHUB_HOST: "example.com" } },
      roles: [{ name: "VP Engineering", handle: "vpe" }],
      children: [
        {
          name: "Backend",
          id: "backend",
          space: "ENG",
          mcp_env: { github: { GITHUB_TOKEN: "${BACKEND_TOKEN}" } },
          roles: [
            {
              name: "Dev A",
              handle: "dev-a",
              mcp_env: { github: { GITHUB_TOKEN: "${DEV_A_TOKEN}" } },
            },
            { name: "Dev B", handle: "dev-b" },
          ],
        },
      ],
    },
  ],
};

describe("what only the company document says", () => {
  test("a seat is found by the handle the document addresses it by", () => {
    const found = seatSettings(doc, index.byName.get("CEO")!);
    expect(found.state).toBe("found");
    expect(found.state === "found" && found.role.email).toBe("ceo@example.com");
    expect(found.state === "found" && found.role.token_budget).toEqual({ week: 250000 });
  });

  // THE PROJECTION AND THE DOCUMENT CAN DISAGREE for a moment either side of
  // an apply, and a seat that is in one and not the other is a state to say
  // rather than a blank panel.
  test("a seat the document does not hold is missing, not empty", () => {
    expect(seatSettings(doc, index.byName.get("Designer")!).state).toBe("missing");
    expect(seatSettings(null, index.byName.get("CEO")!).state).toBe("missing");
  });

  // TWO SEATS WITH ONE HANDLE can only come from a document this engine did
  // not write, and attributing either one's settings to the page would be a
  // guess.
  test("a handle held by two seats is ambiguous rather than the first match", () => {
    const twice: CompanyDocument = {
      ...doc,
      roles: [...(doc.roles ?? []), { name: "Chief Executive", handle: "ceo" }],
    };
    expect(seatSettings(twice, index.byName.get("CEO")!).state).toBe("ambiguous");
  });

  // TWO SEATS WITH ONE NAME are two seats: the name is prose, and matching on
  // it handed one seat's settings to the other.
  test("a name another seat shares does not confuse the seat's own entry", () => {
    const namesake: CompanyDocument = {
      ...doc,
      roles: [...(doc.roles ?? []), { name: "CEO", handle: "ceo-2" }],
    };
    expect(seatSettings(namesake, index.byName.get("CEO")!).state).toBe("found");
  });

  test("mcp_env merges DOWN the unit chain with the seat's own winning", () => {
    const env = mcpEnvOf(seatSettings(doc, index.byName.get("Dev A")!), "agent").github;
    expect(env?.GITHUB_HOST).toBeUndefined();
    expect(env?.GITHUB_TOKEN).toBe("${DEV_A_TOKEN}");
    const inherited = mcpEnvOf(seatSettings(doc, index.byName.get("Dev B")!), "agent").github;
    expect(inherited?.GITHUB_TOKEN).toBe("${BACKEND_TOKEN}");
  });

  // A HUMAN SEAT RUNS NO TOOLS, so it inherits none of its unit's credentials.
  test("a human seat inherits no tool credentials", () => {
    const found = seatSettings(doc, index.byName.get("Dev B")!);
    expect(Object.keys(mcpEnvOf(found, "human"))).toEqual([]);
  });

  test("a unit's guarded fields are read from the document by its key, and only from it", () => {
    expect(unitSettings(doc, { id: "eng" })?.name).toBe("Engineering");
    expect(unitSettings(doc, { id: "backend" })?.space).toBe("ENG");
    expect(unitSettings(doc, { id: "Backend" })).toBeNull();
    expect(unitSettings(null, { id: "backend" })).toBeNull();
  });
});

describe("what a seat is doing", () => {
  const now = Date.parse("2026-01-01T12:00:00Z");

  test("a seat's state is the ENGINE'S word, and nothing is folded in here", () => {
    // The client used to fold the running-runs panel into the seat's state
    // itself, three different ways on three screens. The engine now serves
    // one word per seat — its runs included — and this reads it unchanged.
    expect(activityOf({ id: "a", agent_id: "a", role: "Dev A", activity: "working" })).toBe(
      "working",
    );
    expect(activityOf({ id: "a", agent_id: "a", role: "Dev A", activity: "needs" })).toBe("needs");
    expect(activityOf({ id: "a", agent_id: "a", role: "Dev A", activity: "idle" })).toBe("idle");
    // No row from the engine yet is its own answer, never a guess.
    expect(activityOf(undefined)).toBe("offline");
    expect(activityOf({ id: "a", agent_id: "a", role: "Dev A" })).toBe("offline");
  });

  test("an avatar's status is the engine's word, and an idle seat gets none", () => {
    // An idle seat drawn as a green pill read as activity. The fix for that
    // is not a duller mark, it is none.
    expect(statusOf("idle")).toBeUndefined();
    expect(statusOf("offline")).toBeUndefined();
    expect(statusOf(undefined)).toBeUndefined();
    expect(statusOf("working")).toBe("working");
    expect(statusOf("needs")).toBe("needs");
    expect(statusOf("stopped")).toBe("stopped");
    expect(toneOf("idle")).toBe("neutral");
    expect(toneOf("working")).toBe("info");
  });

  test("the kit draws a status for every word the engine says a seat is doing", () => {
    // THE KIT'S STATUSES ARE THE ENGINE'S WORDS. A word the engine adds that
    // the kit cannot draw is a seat whose state vanishes from its badge.
    const words: SeatState[] = ["working", "needs", "stopped", "idle"];
    expect(words.map(statusOf).filter(Boolean)).toEqual([...AVATAR_STATUSES]);
  });

  test("waiting on a person and being stopped are DIFFERENT tones", () => {
    // Both have stopped, and only one is a failure of the seat. Red is
    // reserved for a stop, amber for the one state that asks for a person.
    expect(toneOf("needs")).toBe("warning");
    expect(toneOf("stopped")).toBe("danger");
    expect(stateWord("needs")).toBe("Needs you");
  });

  test("a label is the engine's words, with the reason and the pauser", () => {
    expect(labelOf({ id: "a", agent_id: "a", role: "Dev A", activity: "working" }, now)).toBe(
      "Working",
    );
    expect(labelOf({ id: "a", agent_id: "a", role: "Dev A", activity: "idle" }, now)).toBe("Idle");
    expect(labelOf(undefined, now)).toBe("No state from the engine yet");
    expect(
      labelOf(
        { id: "a", agent_id: "a", role: "Dev A", activity: "stopped", stopped_reason: "budget" },
        now,
      ),
    ).toBe("Stopped: its token budget is spent until the window resets or the ceiling is raised");
    expect(
      labelOf(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "stopped",
          stopped_reason: "paused",
          paused: { by_kind: "human", by: "jane", at: "2026-01-01T11:48:00Z", stop_running: false },
        },
        now,
      ),
    ).toBe("Paused by jane · 12m");
    // THE PAUSER BY NAME where the chart knows them: `paused.by` is the seat
    // handle their token is bound to, and "Paused by jane-founder" names an
    // address where a person is meant. A key the chart does not hold — a
    // token's own name — is drawn as it came.
    const paused = {
      id: "a",
      agent_id: "a",
      role: "Dev A",
      activity: "stopped" as const,
      stopped_reason: "paused" as const,
      paused: {
        by_kind: "human",
        by: "jane-founder",
        at: "2026-01-01T11:48:00Z",
        stop_running: false,
      },
    };
    const nameOf = (key: string) => (key === "jane-founder" ? "Jane Founder" : key);
    expect(labelOf(paused, now, nameOf)).toBe("Paused by Jane Founder · 12m");
    expect(stoppedLine(paused, nameOf)).toBe("paused by Jane Founder");
    expect(stateLine(paused, { now, nameOf })).toBe("Paused by Jane Founder · 12m");
    // A PAUSE MADE A MOMENT AGO is just now, never "· 0m"; nor a turn that just ended "0m ago".
    const fresh = { ...paused, paused: { ...paused.paused, at: new Date(now).toISOString() } };
    expect(stateLine(fresh, { now, nameOf })).toBe("Paused by Jane Founder · just now");
    expect(
      stateLine(
        {
          ...paused,
          activity: "idle" as const,
          stopped_reason: undefined,
          paused: undefined,
          last_turn: { ended_at: new Date(now).toISOString() },
        } as never,
        { now, nameOf },
      ),
    ).toBe("Idle · last turn just now");
    expect(labelOf({ ...paused, paused: { ...paused.paused, by: "ops-bot" } }, now, nameOf)).toBe(
      "Paused by ops-bot · 12m",
    );
    // A reason this build does not know draws the word, never a guess.
    expect(
      labelOf(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "stopped",
          stopped_reason: "later" as never,
        },
        now,
      ),
    ).toBe("Stopped");
  });

  // ONE STATE, ONE WORD. A paused seat read "Paused" on its own page and
  // "Stopped" on the roster, the chart and in the Inbox; a stop for a fault
  // read "Stopped · provider" on one screen and "Stopped" on the next.
  test("a paused seat and a stopped seat each have one word, short and long", () => {
    const stopped = (reason: string, extra: object = {}) =>
      ({
        id: "a",
        agent_id: "a",
        role: "QA",
        activity: "stopped",
        stopped_reason: reason,
        ...extra,
      }) as unknown as Parameters<typeof labelOf>[0];
    const paused = stopped("paused", {
      paused: { by_kind: "human", by: "jane", at: "2026-01-01T11:48:00Z", stop_running: false },
    });
    expect(shownStateOf(paused)).toBe("paused");
    expect(seatWord(paused)).toBe("Paused");
    expect(labelOf(paused, now)).toBe("Paused by jane · 12m");
    expect(shownStateOf(stopped("provider"))).toBe("stopped");
    expect(seatWord(stopped("provider"))).toBe("Stopped");
    expect(labelOf(stopped("provider"), now)).toBe("Stopped: its models are at their usage limit");
    expect(labelOf(stopped("unplaced"), now)).toBe("Stopped: not placed on any node");
    expect(labelOf(stopped("ending"), now)).toBe(
      "Stopped: its last run can't be closed yet, so its messages wait",
    );
    // THE LONG FORM OPENS WITH THE SHORT ONE for every state the engine
    // reports, so a pill and the line beside it never name two states.
    const rows = [
      paused,
      stopped("provider"),
      stopped("budget"),
      stopped("unplaced"),
      stopped("ending"),
      stopped("gremlins"),
      { id: "a", agent_id: "a", role: "QA", activity: "working" },
      { id: "a", agent_id: "a", role: "QA", activity: "needs" },
      { id: "a", agent_id: "a", role: "QA", activity: "idle" },
    ] as Parameters<typeof labelOf>[0][];
    for (const row of rows) expect(labelOf(row, now).startsWith(seatWord(row))).toBe(true);
    // ONE GROUP holds both, and says so.
    expect(stateGroupWord("stopped")).toBe("Paused or stopped");
    expect(stateGroupWord("needs")).toBe(stateWord("needs"));
    // A paused seat wears the stop's badge, and the words tell them apart; its
    // tone is neutral, since a pause somebody chose is no fault.
    expect(statusOf(shownStateOf(paused))).toBe("stopped");
    expect(toneOf(shownStateOf(paused))).toBe("neutral");
  });

  // A PAUSE COUNTS FROM THE MOMENT IT IS TAKEN: a seat finishing its turn or
  // asking a person under a pause is in the paused group, never Working or
  // Needs you, while its row keeps its own word. Mutation: read `activity`
  // alone in `countedStateOf`, and the first two land in their activity's group.
  test("a paused seat counts in the paused group whatever its turn is doing", () => {
    const seat = (activity: string, extra: object = {}) =>
      ({ id: "a", agent_id: "a", role: "QA", activity, ...extra }) as unknown as Parameters<
        typeof countedStateOf
      >[0];
    const pause = { paused: { by_kind: "human", by: "jane", at: "2026-01-01T11:48:00Z" } };
    const cases: [Parameters<typeof countedStateOf>[0], string, string, string][] = [
      [seat("working", pause), "Working", "paused", "stopped"],
      [seat("needs", pause), "Needs you", "paused", "stopped"],
      [seat("stopped", { stopped_reason: "paused", ...pause }), "Paused", "paused", "stopped"],
      [seat("stopped", { stopped_reason: "budget" }), "Stopped", "stopped", "stopped"],
      [seat("working"), "Working", "working", "working"],
      [seat("needs"), "Needs you", "needs", "needs"],
      [seat("idle"), "Idle", "idle", "idle"],
      [undefined, "No state yet", "offline", "offline"],
    ];
    for (const [row, word, counted, group] of cases) {
      expect([seatWord(row), countedStateOf(row), stateGroupOf(countedStateOf(row))]).toEqual([
        word,
        counted,
        group,
      ]);
    }
  });

  // A CREDENTIAL'S SPELLING IS NOT A NAME. `paused.by` is `token:review` for a
  // Tier A token's session, and "Paused by token:review" printed it raw.
  test("a pauser the chart does not hold is said in plain words, never token:", () => {
    const index = indexOrg(null);
    const nameOf = nameOfIn(index);
    expect(nameOf("token:review")).toBe("review (API token)");
    expect(nameOf("jane.doe")).toBe("jane.doe");
    const row = {
      id: "a",
      agent_id: "a",
      role: "QA",
      activity: "stopped" as const,
      stopped_reason: "paused" as const,
      paused: {
        by_kind: "operator",
        by: "token:review",
        at: "2026-01-01T11:48:00Z",
        stop_running: false,
      },
    };
    for (const words of [
      labelOf(row, now, nameOf),
      labelOf(row, now),
      stoppedLine(row, nameOf),
      stoppedLine(row),
      stateLine(row, { now, nameOf }),
    ]) {
      expect(words).toContain("review (API token)");
      expect(words).not.toContain("token:");
    }
  });

  test("a state line describes the engine's state and never invents one", () => {
    expect(
      stateLine(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "working",
          current_phase: "execute",
          turns: [{ stage: "running", work_item: { id: "t", key: "ENG-412" } } as never],
        },
        { now },
      ),
    ).toBe("Executing ENG-412");
    expect(
      stateLine(
        { id: "a", agent_id: "a", role: "Dev A", activity: "stopped", stopped_reason: "unplaced" },
        { now },
      ),
    ).toBe("Stopped: not placed on any node");
    expect(
      stateLine(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "idle",
          last_turn: { ended_at: "2026-01-01T11:36:00Z" } as never,
        },
        { now },
      ),
    ).toBe("Idle · last turn 24m ago");
    // AN IDLE SEAT THAT NEVER RAN says that, not "Idle" a second time beside
    // the pill that already says it.
    expect(stateLine({ id: "a", agent_id: "a", role: "Dev A", activity: "idle" }, { now })).toBe(
      "No turn yet",
    );
    expect(stateLine(undefined, { now })).toBe("No state from the engine yet");
    expect(stateLine(null, { now, seat: index.byName.get("Jane Founder")! })).toMatch(
      /human|Human/,
    );
  });

  test("a parked turn is its executor while working, and says so", () => {
    // The executor parks the turn while it works in its box: no model call is
    // in flight, so the call's phase has nothing to say and the line is
    // Execute's.
    expect(
      stateLine(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "working",
          current_phase: "execute",
          turns: [{ stage: "parked", work_item: { id: "t", key: "ENG-9" } } as never],
        },
        { now },
      ),
    ).toBe("Executing ENG-9");
    expect(
      labelOf(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "needs",
          turns: [{ stage: "parked" } as never],
        },
        now,
      ),
    ).toBe("Needs you · executor parked");
  });

  // A RUN THAT IS OVER IS NO EXECUTOR AT WORK: with no other turn on the seat the
  // line says what the engine does. Mutation: say it whatever else the seat is on.
  test("a seat whose last run is being closed says so, and its other turns first", () => {
    const line = (turns: object[], stuck = false, phase = "", calls: object[] = []) =>
      stateLine(
        {
          id: "a",
          agent_id: "a",
          role: "Dev A",
          activity: "working",
          ending: { turn_id: "t-1", at: "2026-01-01T11:59:00Z", stuck, holds_inbox: stuck },
          current_phase: phase,
          live_calls: calls as never[],
          turns: turns as never[],
        },
        { now },
      );
    expect(line([])).toBe("Finishing its last run");
    expect(line([{ turn_id: "t-1", stage: "parked" }])).toBe("Finishing its last run");
    expect(line([{ turn_id: "t-2", stage: "parked" }])).toBe("Executing");
    expect(line([{ turn_id: "t-2", stage: "running" }])).toBe("Working");
    // ONE THAT CAN'T BE CLOSED is no work, nor is its turn: another run of the seat is, and that
    // one's turn is named, wherever it stands. Mutations: read the stuck run's turn as an
    // executor at work, or its phase as the seat's, or count it; say no more than "Working" of
    // any other.
    const stuck = { turn_id: "t-1", stage: "parked", work_item: { key: "ENG-1" } };
    const other = { turn_id: "t-2", stage: "parked", work_item: { key: "ENG-2" } };
    expect(line([stuck], true, "execute")).toBe("Working");
    expect(line([], true)).toBe("Working");
    expect(line([stuck, other], true)).toBe("Executing ENG-2");
    expect(line([other, stuck], true)).toBe("Executing ENG-2");
    // Mutation: leave the call that the stuck turn kept, which may outlive that.
    const kept = { turn_id: "t-1", phase: "execute", work_item: { key: "ENG-1" } };
    expect(line([stuck, other], true, "", [kept])).toBe("Executing ENG-2");
    expect(line([other], true, "", [kept])).toBe("Executing ENG-2");
    expect(line([stuck], true, "", [kept])).toBe("Working");
    expect(line([stuck, { turn_id: "t-3", stage: "running" }, other], true)).toBe(
      "Working · 2 turns",
    );
    // Mutations: leave that turn out where it runs again, or where its run can still be closed.
    expect(line([{ ...stuck, stage: "running" }, other], true)).toBe("Working on ENG-1 · 2 turns");
    expect(line([stuck, other])).toBe("Executing ENG-1 · 2 turns");
  });

  test("a seat with no handle prints none, rather than a bare @", () => {
    expect(handleLabel("pm")).toBe("@pm");
    expect(handleLabel("")).toBe("");
    expect(handleLabel(undefined)).toBe("");
    expect(handleLabel("  ")).toBe("");
  });
});

/**
 * THE MAPPER IS THE ONLY READER, held over the whole tree.
 *
 * A screen that decides a seat is working because a live call is in flight,
 * or a run is attached, is the fold `activity` replaced — and it drifts from
 * the engine's own word on exactly the cases that matter (a parked run, a
 * run past its age-out). So no module but this one may turn a live call's or
 * a run's fields into one of the state words.
 */
describe("no screen derives a seat's state", () => {
  const WORDS = new Set(["working", "idle", "needs", "stopped", "offline"]);
  const SOURCES = /^(in_progress|live_calls|turns|executors|runs|running_calls|stage)$/;

  /** Whether an expression reads one of the fields a state could be folded from. */
  const reads = (node: Node | null | undefined): boolean => {
    if (!node) return false;
    let found = false;
    walk(node, (n) => {
      if (found) return false;
      const name = memberName(n) ?? (n.type === "Identifier" ? String(n.name) : null);
      if (name !== null && SOURCES.test(name)) found = true;
    });
    return found;
  };

  /** The expression under a type assertion: `{…} as const` is still `{…}`. */
  const bare = (node: Node | null | undefined): Node | null => {
    let n = node ?? null;
    while (n && /^TS(As|Satisfies|NonNull)Expression$|^TSTypeAssertion$/.test(n.type)) {
      n = n.expression as Node;
    }
    return n;
  };

  /** Whether an object literal maps anything to a state word. */
  const mapsToWord = (node: Node | null | undefined): boolean => {
    const obj = bare(node);
    if (obj?.type !== "ObjectExpression") return false;
    return (obj.properties as Node[]).some((p) => {
      const word = p.type === "Property" ? stringValue(bare(p.value as Node) ?? undefined) : null;
      return word !== null && WORDS.has(word);
    });
  };

  /**
   * Whether a branch HANDS BACK a state word: is one, returns one, or assigns
   * one — in any statement under it, but not inside a function it declares,
   * whose returns are that function's own.
   */
  const yieldsWord = (node: Node | null | undefined): boolean => {
    if (!node) return false;
    const direct = stringValue(bare(node) ?? undefined);
    if (direct !== null) return WORDS.has(direct);
    let found = false;
    walk(node, (n) => {
      if (found) return false;
      if (n !== node && /Function/.test(n.type)) return false;
      const value =
        n.type === "ReturnStatement"
          ? (n.argument as Node | null)
          : n.type === "AssignmentExpression"
            ? (n.right as Node)
            : n.type === "VariableDeclarator"
              ? (n.init as Node | null)
              : null;
      const word = value ? stringValue(bare(value) ?? undefined) : null;
      if (word !== null && WORDS.has(word)) found = true;
    });
    return found;
  };

  /**
   * Every place in one module's text that decides a state word from a call's
   * or a run's fields — in each shape a decision is written in: a ternary, an
   * `if`, a `switch`, a `&&`/`||`/`??`, and a LOOKUP (an object literal mapping
   * to a word, indexed by such a field, written inline or declared once and
   * indexed later).
   *
   * THE TERNARY WAS THE ONLY ONE THIS READ, which is the gate claiming more than
   * it held: `if (call.in_progress) return "working"` is the same fold in a
   * different spelling, and so is `STATE[run.status]`.
   */
  const offences = (text: string, lang: Lang): number[] => {
    const tree = parse(text, lang);
    const wordMaps = new Set<string>();
    walk(tree, (n) => {
      if (n.type !== "VariableDeclarator") return;
      const id = n.id as Node;
      if (id.type === "Identifier" && mapsToWord(n.init as Node)) wordMaps.add(String(id.name));
    });
    const at: number[] = [];
    walk(tree, (n) => {
      switch (n.type) {
        case "ConditionalExpression":
        case "IfStatement":
          if (
            reads(n.test as Node) &&
            (yieldsWord(n.consequent as Node) || yieldsWord(n.alternate as Node))
          ) {
            at.push(n.start);
          }
          return;
        case "SwitchStatement":
          if (
            reads(n.discriminant as Node) &&
            (n.cases as Node[]).some((c) => (c.consequent as Node[]).some(yieldsWord))
          ) {
            at.push(n.start);
          }
          return;
        case "LogicalExpression":
          if (reads(n.left as Node) && yieldsWord(n.right as Node)) at.push(n.start);
          return;
        case "MemberExpression": {
          if (!n.computed || !reads(n.property as Node)) return;
          const object = bare(n.object as Node);
          const named = object?.type === "Identifier" && wordMaps.has(String(object.name));
          if (named || mapsToWord(object)) at.push(n.start);
          return;
        }
      }
    });
    return at;
  };

  test("nothing but the mapper turns a call's or a run's fields into a state word", () => {
    const offenders: string[] = [];
    for (const mod of modules()) {
      if (mod.path === "lib/seats.ts" || mod.lang === "dts") continue;
      const line = lineOf(mod.text);
      for (const start of offences(mod.text, mod.lang))
        offenders.push(`${mod.path}:${line(start)}`);
    }
    expect(offenders, "a seat's state is `activity`, read through lib/seats.ts").toEqual([]);
  });

  // EVERY SHAPE IS CAUGHT, and the ordinary reads are not: a gate that goes
  // quiet on a spelling is one that certifies less than it says.
  test("the rule can tell, in every spelling a decision is written in", () => {
    const caught = (text: string) => offences(text, "ts").length > 0;
    expect(caught('const s = agent.live_calls?.[0]?.in_progress ? "working" : "idle";')).toBe(true);
    expect(caught('function f(c) { if (c.in_progress) return "working"; return "x"; }')).toBe(true);
    expect(
      caught('function f(c) { let s = "x"; if (c.live_calls) { s = "working"; } return s; }'),
    ).toBe(true);
    expect(caught('function f(t) { switch (t.stage) { case "parked": return "needs"; } }')).toBe(
      true,
    );
    expect(caught('const s = agent.live_calls && "working";')).toBe(true);
    expect(caught('const s = { parked: "needs", phase: "working" }[turn.stage];')).toBe(true);
    expect(
      caught('const BY = { parked: "needs" } as const; const s = BY[agent.turns[0].stage];'),
    ).toBe(true);
    // …and the reads that are not a state at all.
    expect(caught('const s = agent.activity === "working" ? "Working" : "";')).toBe(false);
    expect(caught('const n = call.in_progress ? "running" : "done";')).toBe(false);
    expect(
      caught('function f(c) { if (c.in_progress) { const g = () => "idle"; return g; } }'),
    ).toBe(false);
  });
});

describe("staleness", () => {
  const now = Date.parse("2026-01-01T12:00:00Z");

  test("a live round that has not moved is called out", () => {
    // A live row animates, which sells motion — so a turn on round 3 for
    // eleven minutes looked exactly like one that started two seconds ago.
    expect(staleness(new Date(now - 5_000).toISOString(), now)).toBe("");
    expect(staleness(new Date(now - STALE_MS - 1).toISOString(), now)).toBe("stale");
    expect(staleness(new Date(now - STALLED_MS - 1).toISOString(), now)).toBe("stalled");
  });

  test("a missing stamp makes no claim", () => {
    expect(staleness(undefined, now)).toBe("");
  });

  test("a parked turn is silent on purpose, and is never called stalled", () => {
    // An executor in its box stops the round by design for as long as it
    // takes; the alarm keyed on "no update" fired on every one of them.
    const old = new Date(now - STALLED_MS - 1).toISOString();
    expect(staleness(old, now, "parked")).toBe("");
    expect(staleness(old, now, "running")).toBe("stalled");
  });
});

// ---------------------------------------------------------------------------
// The model chain, in every shape the config accepts
// ---------------------------------------------------------------------------

// `config.PhaseLLM` marshals as a STRING for one provider, an ARRAY for a
// fallback chain, and an OBJECT keyed on phase for a per-phase mapping. The
// client declared a string, so an array rendered as `fast,backup` and a
// mapping as `[object Object]`, and any consumer calling a string method on
// one threw on a config the engine accepts.
describe("llmChain", () => {
  test("reads all three shapes the engine marshals", () => {
    expect(llmChain("fast")).toEqual(["fast"]);
    expect(llmChain(["fast", "backup"])).toEqual(["fast", "backup"]);
    expect(llmChain({ default: "big", review: "tiny", intake: "fast" })).toEqual([
      "big",
      "tiny",
      "fast",
    ]);
  });

  // A SEAT THAT SAYS NOTHING takes the default provider, and that is not the
  // same as a seat pinned to a provider called "".
  test("an unset field is an empty chain, not a chain of one empty key", () => {
    expect(llmChain(undefined)).toEqual([]);
    expect(llmChain("")).toEqual([]);
    expect(llmChain([])).toEqual([]);
    expect(llmChain({})).toEqual([]);
  });

  // THE SAME KEY REACHED THROUGH TWO PHASES IS NOT TWO MODELS. Without this
  // the common mapping — one strong model for most phases, a cheap one for the
  // intake — reads as four models on the seat page.
  test("one key named by several phases is listed once", () => {
    expect(llmChain({ default: "big", review: ["big", "tiny"], intake: "tiny" })).toEqual([
      "big",
      "tiny",
    ]);
  });

  // A PHASE FALLS BACK TO `default`, exactly as the engine's own resolution
  // does — so asking for the intake of a seat that never named one answers the
  // model the intake will actually run on.
  test("a named phase falls back to default", () => {
    const llm = { default: "big", intake: "tiny" };
    expect(llmChain(llm, "intake")).toEqual(["tiny"]);
    expect(llmChain(llm, "review")).toEqual(["big"]);
    // And a flat chain answers the same for every phase, because it is one.
    expect(llmChain(["fast", "backup"], "intake")).toEqual(["fast", "backup"]);
  });
});

// ---------------------------------------------------------------------------
// A unit's headcount
// ---------------------------------------------------------------------------

/**
 * TWO HONEST NUMBERS, AND ONE PLACE THAT DECIDES WHICH.
 *
 * Every surface used to count for itself and draw the answer bare: the
 * workspace rail summed the whole subtree, the org chart's block counted the
 * unit's own members, the roster's group head counted whatever was on screen,
 * and the unit page printed three figures over two different trees. So
 * "Leadership" carried 5, 2 and a third number across one product, with
 * nothing anywhere saying which question any of them had answered.
 *
 * The fixture is the shape that makes the difference visible: Engineering
 * holds one seat of its own and one sub-unit holding three.
 */
describe("a unit's headcount", () => {
  const engineering = index.units.find((u) => u.name === "Engineering")!;
  const backend = index.units.find((u) => u.name === "Backend")!;

  test("counts its own members and its subtree separately", () => {
    expect(unitTally(engineering)).toEqual({ direct: 1, total: 4, subUnits: 1 });
    // A LEAF'S TWO ANSWERS AGREE, which is why most units never showed the bug.
    expect(unitTally(backend)).toEqual({ direct: 3, total: 3, subUnits: 0 });
  });

  // THE SUBTREE INCLUDES A SEAT THE DOCUMENT PUT SOMEWHERE ELSE. `Designer` is
  // written above every unit and the ENGINE placed it in Backend, so a count
  // derived from the document's own nesting would miss it — and did, on the
  // one surface that walked `org.units` instead of the index.
  test("the subtree is the engine's placement, not the document's nesting", () => {
    expect(engineering.allSeats.map((s) => s.handle).sort()).toEqual([
      "designer",
      "dev-a",
      "dev-b",
      "vpe",
    ]);
  });

  // ONE SENTENCE PER SURFACE, and the appended clause only where the two
  // numbers differ: "3 seats, 3 directly" reads as two facts about a team that
  // has one.
  test("says the subtree first and names the direct count only when it differs", () => {
    expect(unitSeatsLabel(unitTally(engineering))).toBe("4 seats, 1 directly");
    expect(unitSeatsLabel(unitTally(backend))).toBe("3 seats");
  });

  // THE OTHER HALF, for a surface that can only ever show direct members: a
  // seat sits in exactly one group, so a roster grouped by unit is the unit's
  // own members and nothing under it.
  test("a roster group says that it is the direct members", () => {
    expect(unitDirectLabel(3)).toBe("3 seats directly in it");
    expect(unitDirectLabel(1)).toBe("1 seat directly in it");
  });

  // AND THE HEADLINE NUMBER CARRIES ITS OWN SENTENCE. A bare number beside a
  // name is read as "how many there are"; this is what the sidebar's badge and
  // the unit page's fact both hand a reader instead.
  test("the total's hint names what it counted", () => {
    expect(UNIT_TOTAL_HINT).toContain("everything under it");
  });
});

// A TASK CARD'S STRIP NAMES THE ROUND THE STEPPER NAMES. It read the engine's
// zero-based `round_num` raw — "round 6 of 25" on a card beside "round 7 of
// 25" on the seat's own profile — and read the first round, 0, as no round.
test("a working seat's strip on a task counts its round from one", () => {
  const working = (round_num: number, rounds_used: number): AgentRow =>
    ({
      role: "SWE",
      handle: "swe",
      activity: "working",
      live_calls: [{ phase: "execute", round_num, rounds_used, max_rounds: 25 }],
    }) as unknown as AgentRow;
  const rows = [workedRow("i")];
  expect(liveOnRows(rows, [working(6, 6)]).get("i")?.doing).toMatch(/round 7 of 25$/);
  expect(liveOnRows(rows, [working(0, 0)]).get("i")?.doing).toMatch(/round 1 of 25$/);
});

/** A task the engine reads `working` under swe (ADR-0162). */
function workedRow(id: string, cause = "turn"): WorkSummary {
  return {
    id,
    key: "ENG-7",
    title: "",
    status: "in_progress",
    assignee: "swe",
    flow: { state: "working", cause, since: "2031-04-16T11:57:00Z", until: null, reason: "" },
  } as WorkSummary;
}

// WHICH TASK A TURN IS ON IS THE TASK'S OWN FLOW (ADR-0162), never a join of
// the push's turns to the cards: a turn the push charges to a task whose flow
// does not read working draws no strip, and of two tasks sharing a key only
// the one the engine reads working draws one.
test("a strip is drawn where the engine reads the task working, and nowhere else", () => {
  const seat = {
    role: "SWE",
    handle: "swe",
    activity: "working",
    live_calls: [
      {
        phase: "execute",
        round_num: 2,
        rounds_used: 2,
        max_rounds: 25,
        work_item: { backend: "native", id: "t-claimant", key: "ENG-7", project: "ENG" },
      },
    ],
  } as unknown as AgentRow;
  const claimant = { ...workedRow("t-claimant"), flow: null };
  const live = liveOnRows([workedRow("t-duplicate"), claimant], [seat]);
  expect(live.get("t-duplicate")?.handle).toBe("swe");
  expect(live.get("t-duplicate")?.since).toBe("2031-04-16T11:57:00Z");
  expect(live.has("t-claimant")).toBe(false);
  // A RUN IS EXECUTING whatever the seat's own turn is doing.
  expect(liveOnRows([workedRow("r", "run")], [seat]).get("r")?.doing).toBe("executing");
  // A WORKING FLOW WHOSE SEAT THE PUSH HAS NOT SEEN WORK still draws, in plain words.
  expect(liveOnRows([workedRow("q")], []).get("q")?.doing).toBe("working");
});

// ONE READING OF THE ROUND, on the roster's card and in the attention queue
// too. `roundLabel` decoded `round_num` itself — a second reading beside the
// one the stepper, the peek and a task's strips share — so a call whose
// counters disagreed was "starting" on the card and "round 3" on the profile.
test("the roster's round label names the round the rest of the product names", () => {
  const calls = [
    { round_num: -1, rounds_used: 0 },
    { round_num: 0, rounds_used: 0 },
    { round_num: 6, rounds_used: 6 },
    { round_num: -1, rounds_used: 3 },
  ] as LiveCall[];
  for (const call of calls) {
    expect(roundLabel(call).text).toBe(`round ${roundOf(call)}`);
  }
  expect(roundLabel({ round_num: -1, rounds_used: 3 } as LiveCall).text).toBe("round 3");
  expect(roundLabel(null).text).toBe("starting");
});

// THE OPENING FRAME IS ROUND ONE. It is published immediately before the
// phase's first provider call and carries the cap so a row can say "round 1 of
// 24" before the model answers; read as round zero, a slow first answer drew
// Execute with no round at all while the task strip said "round 1".
test("a call whose first round has not come back is on round one", () => {
  const opening = { round_num: -1, rounds_used: 0, max_rounds: 24 } as LiveCall;
  expect(roundOf(opening)).toBe(1);
  expect(roundLabel(opening)).toEqual({
    text: "round 1",
    hint: "First round in progress",
  });
  expect(roundOf(null)).toBe(0);
});

// THE ITEM THE TURN IS CHARGED TO — the call's, then the turn's — and nothing
// for a turn on none, never a work key a trigger happened to name.
test("a turn's item key is its call's, then its turn's, else none", () => {
  const item = (key: string) => ({ backend: "native", id: key, key, project: "ENG" });
  const row = (call: string, turn: string) =>
    ({
      id: "a",
      role: "SWE",
      live_calls: call ? [{ turn_id: "t", work_item: item(call), work_key: "slack:x" }] : [],
      turns: turn ? [{ turn_id: "t", work_item: item(turn) }] : [],
    }) as unknown as AgentRow;
  expect(turnItemKey(row("ENG-2", "ENG-1"))).toBe("ENG-2");
  expect(turnItemKey(row("", "ENG-1"))).toBe("ENG-1");
  expect(turnItemKey(row("", ""))).toBe("");
  expect(turnItemKey(undefined)).toBe("");
});

// LONGEST-RUNNING FIRST, AND A SEAT WITH NO READABLE START LAST. The engine
// calls a seat working while its executor is in its box even when no turn record
// names it, and the record that arrives on resume is stamped with the resume
// instant — the newest — so last is where it lands. Read as 0, it led every
// list of running turns and then jumped to the bottom.
test("working seats run oldest first, and one with no readable start sorts after every timed one", () => {
  const seat = (id: string, startedAt: string | null, activity = "working") =>
    ({
      id,
      role: id,
      activity,
      turns:
        startedAt === null ? [] : [{ turn_id: `t-${id}`, stage: "phase", started_at: startedAt }],
      live_calls: [],
    }) as unknown as AgentRow;
  const order = workingLongestFirst([
    seat("none", null),
    seat("late", "2026-09-21T10:09:00Z"),
    seat("garbled", "not a time"),
    seat("idle", "2026-09-21T09:00:00Z", "idle"),
    seat("early", "2026-09-21T10:01:00Z"),
  ]).map((r) => r.id);
  // THE TWO UNKNOWNS TIE, so they keep the push's order rather than whatever
  // a NaN comparison happens to leave.
  expect(order).toEqual(["early", "late", "none", "garbled"]);
});

// THE LINE UNDER A NAME IS A UNIT OR NOTHING. The share dialog's owner row read
// "Morgan / morgan": the handle said the name again in lower case.
test("a seat's principal is subtitled by its unit, never its handle", () => {
  const at = (handle: string) => principalOfSeat(index.byHandle.get(handle), handle);
  expect(at("dev-a").detail).toBe("Backend");
  expect(at("jane-founder").detail).toBeUndefined();
  expect(principalOfSeat(undefined, "gone").detail).toBeUndefined();
});

// A LOGIN WITH NO SEAT IS SOMEBODY SIGNED IN, not an agent: drawn as one it
// wore an agent's face and the share dialog said it acted "in its turns".
test("a handle the chart does not hold is a person when it is a login", () => {
  expect(principalOfSeat(undefined, "token:review").kind).toBe("person");
  expect(principalOfSeat(undefined, "jane.doe").kind).toBe("person");
  expect(principalOfSeat(undefined, "gone").kind).toBe("agent");
});

// A COUNT OF NONE IS LEFT OUT of a team's line: "0 people, 2 agents" was half
// about what the team does not hold.
test("a unit's principal counts only what it holds", () => {
  const unit = (id: string) => index.units.find((u) => u.id === id);
  expect(principalOfUnit(unit("backend"), "backend").detail).toBe("3 agents");
  expect(principalOfUnit(unit("eng"), "eng").detail).toBe("4 agents");
});
