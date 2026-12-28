/** Which sentence stands on top of the email page, and what is read below it first. */

import { describe, expect, test as it } from "vitest";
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
  companyBudgets,
  entriesText,
  entryValue,
  standingOf,
  stoppedBy,
  testTitle,
} from "./state.ts";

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

  it("waits while a server that was only just told tests itself", () => {
    const status = {
      ...OPEN,
      nodes: [server("node-a", { state: "shut", takes: false, tests: [] })],
    };
    const standing = standingOf(status);
    expect(standing.state).toBe("waiting");
    expect(standing.open).toEqual([]);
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

  it("asks nothing of a server whose name leads to another one", () => {
    const aside = server("node-b", {
      state: "shut",
      takes: false,
      tests: [test("address", { answer: "no", said: "It points to node-a." }), test("boxes_25")],
    });
    const standing = standingOf({ ...OPEN, nodes: [server("node-a"), aside] });
    expect(standing.state).toBe("on");
    expect(standing.rest.map((t) => t.said)).toContain("It points to node-a.");
    // WHERE IT LEADS TO NONE it is the thing to mend, and the other tests follow it.
    const alone = standingOf({ ...OPEN, nodes: [aside] });
    expect(alone.open.map((t) => t.title)).toEqual(["The mail server’s name"]);
    expect(alone.othersFollow).toBe(true);
  });

  it("names a fleet without a mail server, and one that says nothing", () => {
    expect(standingOf({ ...OPEN, nodes: [worker("node-a")] }).open[0]!.said).toContain(
      "the role `mail`",
    );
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

  it("knows whether what agents write waits while emails come in", () => {
    expect(standingOf(WAITING)).toMatchObject({ receives: true, sendingHeld: true });
    const other = server("node-b");
    expect(standingOf({ ...WAITING, nodes: [...WAITING.nodes, other] }).sendingHeld).toBe(false);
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
    const { value: _, ...a } = ENTRIES[1]!;
    expect(entryValue(a)).toBe("");
    expect(entriesText([a])).toContain("public IPv4 address");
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
