/** Which sentence stands on top of the email page, and what is read below it first. */

import { describe, expect, test as it } from "vitest";
import type { EmailNode } from "~/contract/email.ts";
import {
  ENTRIES,
  OFF,
  OPEN,
  SPENT,
  STOPPED,
  UNSET,
  WAITING,
  budget,
  server,
  test,
  tests,
  worker,
} from "./fixtures.ts";
import {
  agentsShort,
  canTurnOn,
  companyBudgets,
  entriesText,
  entryValue,
  serverLines,
  standingOf,
  stoppedBy,
  testTitle,
} from "./state.ts";

/** A server that `address` says no to: the name leads to another one, or to none. */
const ASIDE = server("node-b", {
  state: "shut",
  takes: false,
  works: false,
  sends: false,
  tests: [test("address", { answer: "no", said: "It points to node-a." }), test("boxes_25")],
});

/** One that the name has left: behind its open door it goes on with what it took. */
const LEFT = server("node-b", {
  takes: false,
  sends: false,
  tests: tests({
    address: { answer: "no", said: "It points to node-a." },
    dns: { answer: "no", said: "The SPF entry doesn't list 203.0.113.26." },
  }),
});

describe("the one state", () => {
  it.each([
    ["nothing is set up", UNSET, "unset"],
    ["set up and off", OFF, "off"],
    ["something is missing", WAITING, "waiting"],
    ["every test says yes", OPEN, "on"],
    ["somebody stopped it", STOPPED, "stopped"],
    ["a stop outlasts the switch", { ...UNSET, stop: STOPPED.stop }, "stopped"],
  ] as const)("%s", (_, status, want) => {
    expect(standingOf(status).state).toBe(want);
  });

  it.each<[string, Partial<EmailNode>]>([
    ["a server that was only just told tests itself", { state: "shut", takes: false, tests: [] }],
    // WHETHER A SERVER SENDS IS THE ENGINE'S TO SAY: its tests of the way out may not have answered.
    ["nothing leaves, though no test says why", {}],
  ])("waits while %s", (_, with_) => {
    const nodes = [server("node-a", { sends: false, ...with_ })];
    const standing = standingOf({ ...OPEN, leaves: false, nodes });
    expect(standing.state).toBe("waiting");
    expect(standing.open).toEqual([]);
  });

  it("can be turned on only where the switch is what keeps it off", () => {
    expect(canTurnOn(OFF)).toBe(true);
    expect(
      canTurnOn({ ...OFF, off: [{ why: "no_company", said: "This node runs no company yet." }] }),
    ).toBe(false);
  });
});

describe("who stopped it", () => {
  it.each([
    [{ by: "ana.ito", by_kind: "human" }, "ana.ito"],
    [{ by: "token:founder", by_kind: "operator" }, "founder (API token)"],
    [{ by: "outbox", by_kind: "system" }, "Crewlet itself"],
    [{ by: "", by_kind: "" }, "Somebody"],
  ])("%o", (by, said) => {
    expect(stoppedBy({ ...STOPPED.stop!, ...by })).toBe(said);
  });
});

describe("what it waits for", () => {
  it("has a no before what nobody can tell", () => {
    expect(standingOf(WAITING).open.map((t) => [t.title, t.answer])).toEqual([
      ["The DNS entries", "no"],
      ["The way out", "cant_tell"],
    ]);
  });

  it("says once what several servers found, with the oldest time", () => {
    const shut = (asked: string) =>
      tests({ port: { answer: "no", said: "Something else listens there.", asked } });
    const { open } = standingOf({
      ...OPEN,
      nodes: [
        server("node-a", { tests: shut("2026-12-28T09:30:00Z") }),
        server("node-b", { tests: shut("2026-12-28T09:20:00Z") }),
        server("node-c", {
          tests: tests({ port: { answer: "no", said: "It needs a line in its unit." } }),
        }),
      ],
    });
    expect(open.map((t) => [t.said, t.servers, t.asked])).toEqual([
      ["Something else listens there.", ["node-a", "node-b"], "2026-12-28T09:20:00Z"],
      ["It needs a line in its unit.", ["node-c"], "2026-12-28T09:30:00Z"],
    ]);
  });

  it("asks nothing of a server that the name leads past, and lists its no as no yes", () => {
    const standing = standingOf({ ...OPEN, nodes: [server("node-a"), ASIDE] });
    expect(standing).toMatchObject({ state: "on", othersFollow: false });
    expect(standing.passed.map((t) => t.answer)).toEqual(tests().map(() => "yes"));
    // WHERE IT LEADS TO NONE it is the thing to mend, and the other tests follow it.
    const alone = standingOf({ ...OPEN, nodes: [ASIDE] });
    expect(alone.open.map((t) => t.title)).toEqual(["The mail server’s name"]);
    expect(alone.othersFollow).toBe(true);
    // BEHIND A DOOR THAT IS STILL OPEN they are asked all the same, so nothing follows.
    const opened = standingOf({ ...OPEN, leaves: false, nodes: [LEFT] });
    expect(opened.open.map((t) => t.title)).toEqual(["The mail server’s name", "The DNS entries"]);
    expect(opened).toMatchObject({ othersFollow: false, opened: true });
  });

  it("counts of a server that the name has left its agents' boxes and a lock that didn't hold", () => {
    const standing = standingOf({ ...OPEN, nodes: [server("node-a"), LEFT] });
    expect(standing.state).toBe("on");
    expect(standing.open).toEqual([]);
    const its = standing.passed.filter((t) => t.servers.includes("node-b"));
    expect(its.map((t) => t.title)).toEqual(["The agents’ boxes"]);
    // WHAT GETS OUT OF THEM can write in the company's name to whoever trusts its servers.
    const out = tests({
      address: { answer: "no" },
      boxes_25: { answer: "no", said: "One got out." },
      lock: { answer: "no", said: "It could read a file." },
    });
    const { open } = standingOf({ ...OPEN, nodes: [server("node-a"), { ...LEFT, tests: out }] });
    expect(open.map((t) => [t.said, t.servers])).toEqual([
      ["One got out.", ["node-b"]],
      ["It could read a file.", ["node-b"]],
    ]);
  });

  it("goes by no door that the name leads past", () => {
    const port = tests({ port: { answer: "no", said: "Something else listens there." } });
    const shut = server("node-a", { state: "shut", takes: false, tests: port });
    const standing = standingOf({ ...OPEN, nodes: [shut, LEFT] });
    expect(standing).toMatchObject({ state: "waiting", opened: false, receives: false });
    expect(standing.open.map((t) => t.servers)).toEqual([["node-a"]]);
  });

  it("waits for a server that can't tell whether the name leads to it", () => {
    const unsure = tests({ address: { answer: "cant_tell", said: "No DNS server answers." } });
    const standing = standingOf({
      ...OPEN,
      nodes: [server("node-a"), server("node-b", { tests: unsure })],
    });
    expect(standing.open.map((t) => [t.title, t.answer, t.servers])).toEqual([
      ["The mail server’s name", "cant_tell", ["node-b"]],
    ]);
  });

  it("names a fleet in which no mail server runs, and one that says nothing", () => {
    const no_server = "No server that runs now has the role `mail`. Start one that has it.";
    expect(standingOf({ ...OPEN, no_server, nodes: [worker("node-a")] }).open).toMatchObject([
      { title: "A mail server", answer: "no", said: no_server, servers: [] },
    ]);
    const silent = server("node-a", { said: false, takes: false, tests: [] });
    expect(standingOf({ ...OPEN, nodes: [silent] }).open[0]).toMatchObject({
      answer: "cant_tell",
      servers: ["node-a"],
    });
  });

  it("draws a reason that is neither the switch nor the stop in the engine's words", () => {
    const held = {
      ...OPEN,
      on: false,
      off: [
        { why: "stopped", said: "Ana Ito stopped email." },
        { why: "held", said: "The company is on hold (a move).", do: "Email goes on by itself." },
      ],
    };
    expect(standingOf(held).open.map((t) => [t.title, t.said])).toEqual([
      ["The company is on hold (a move).", "Email goes on by itself."],
    ]);
  });

  it("sums up the DNS while email is off, when no server is asked for it", () => {
    expect(standingOf(OFF).open.map((t) => t.said)).toEqual([
      "6 of 6 aren’t there yet. They stand below, to be copied.",
    ]);
    // ADVICE IS NOTHING THAT EMAIL WAITS FOR.
    expect(standingOf({ ...OFF, entries: ENTRIES }).open).toEqual([]);
  });

  it("takes from the engine what comes in and what leaves", () => {
    expect(standingOf(WAITING)).toMatchObject({ opened: true, receives: true, sends: false });
    // ONE SERVER READS WHAT ANOTHER SENDS, so what leaves is the company's and no server's.
    const nodes = [server("node-a", { sends: false }), server("node-b", { takes: false })];
    expect(standingOf({ ...OPEN, nodes }).sends).toBe(true);
    expect(standingOf({ ...OPEN, leaves: false }).sends).toBe(false);
    // A STOP THAT THE SERVERS HAVEN'T HEARD OF YET ends all three.
    expect(standingOf({ ...OPEN, on: false })).toMatchObject({
      opened: false,
      receives: false,
      sends: false,
    });
  });

  it("draws a test that only a later engine asks", () => {
    const later = { name: "greylisting", answer: "no" as const, said: "It is on." };
    const { open } = standingOf({
      ...OPEN,
      nodes: [server("node-a", { tests: [later, ...tests()] })],
    });
    expect(open.map((t) => t.title)).toEqual(["Greylisting"]);
    expect(testTitle("toString")).toBe("ToString");
  });
});

describe("a mail server's line", () => {
  const shut = { state: "shut", takes: false, works: false, sends: false } as const;
  it.each([
    ["takes and sends", {}, "Door open", "It takes email, and sends it."],
    ["only takes", { sends: false }, "Door open", "It takes email, and sends none now."],
    ["only sends", { takes: false }, "Door open", "It takes no email now, and sends it."],
    [
      "goes on behind a shut door",
      { ...shut, works: true, sends: true },
      "Door shut",
      "It takes no email now, and sends it.",
    ],
    ["does neither", shut, "Door shut", "It takes no email now, and sends none."],
    [
      "is in a state of a later Crewlet",
      { ...shut, state: "going_down" as "off" },
      "Going down",
      "It takes no email now, and sends none.",
    ],
  ] as const)("says what one does that %s", (_, with_, door, does) => {
    const [line] = serverLines([server("node-a", with_)]);
    expect([line!.door.label, line!.does]).toEqual([door, does]);
  });

  it("says of one that the name leads past where it leads, and that is no warning", () => {
    const lines = serverLines([server("node-a"), ASIDE, server("node-c"), worker("node-d")]);
    expect(lines.map((l) => l.node)).toEqual(["node-a", "node-b", "node-c"]);
    expect(lines[1]).toMatchObject({
      door: { label: "Door shut", tone: "neutral" },
      does: "It stands aside: the mail server’s name leads to node-a and node-c.",
    });
    // ONE THAT GOES ON WITH WHAT IT TOOK says what it does, and its open door is no yes.
    expect(serverLines([server("node-a"), LEFT])[1]).toMatchObject({
      door: { label: "Door open", tone: "neutral" },
      does: "It takes no email now, and sends none: the mail server’s name leads to node-a.",
    });
  });
});

describe("the entries for the DNS", () => {
  it("are a line each as text, long ones whole", () => {
    const text = entriesText(ENTRIES).split("\n");
    expect(text).toHaveLength(ENTRIES.length);
    expect(text[3]).toBe(`TXT ${ENTRIES[3]!.name} ${ENTRIES[3]!.value}`);
    // THE FORM FOR A REVERSE NAME takes no dot at its end; that of a DNS does.
    expect(text.at(-1)).toBe("PTR 203.0.113.25 mx.agents.example.com");
    expect(text[0]).toBe("MX agents.example.com 10 mx.agents.example.com.");
  });

  it("say where to find a value that no server knows", () => {
    const { value: _, ...a } = { ...ENTRIES[1]!, find: "Its host shows it." };
    expect(entryValue(a)).toBe("");
    expect(entriesText([a])).toBe(`A ${a.name} (Its host shows it.)`);
  });
});

describe("the budgets", () => {
  it("are the company's by direction and window, and an agent's that runs short", () => {
    const month = budget("sent", 1, 20_000, { period: "month" });
    const all = [month, ...SPENT.budgets!, budget("sent", 1, 100, { agent: "sam" })];
    expect(companyBudgets(all).map((b) => `${b.counts} ${b.period}`)).toEqual([
      "received day",
      "sent day",
      "sent month",
    ]);
    expect(agentsShort(all).map((b) => b.agent)).toEqual(["maya"]);
  });
});
