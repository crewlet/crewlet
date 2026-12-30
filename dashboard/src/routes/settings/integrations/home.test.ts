import { expect, test } from "vitest";
import {
  agentsFigure,
  cardFigure,
  CONNECT_HINT,
  homeFacts,
  standing,
  type HomeFacts,
  type InUse,
} from "./home.ts";
import type { IntegrationRow } from "~/contract/integrations.ts";
import type { Tool } from "./model.ts";

// A HINT IS A WHOLE SENTENCE in the engine's voice.
test("the connect hint is a whole sentence", () => {
  expect(CONNECT_HINT).toMatch(/^[A-Z].*\.$/);
});

const facts = (inUse: number, hint: string | null = null): HomeFacts => ({
  inUse,
  hint,
  empty: inUse === 0,
});

test.each<[string, InUse[], boolean, HomeFacts]>([
  // A FRESH COMPANY: only Crewlet's own services, counted, and the way to more.
  ["fresh, both services, Admin", ["service", "service"], true, facts(2, CONNECT_HINT)],
  ["fresh, one service, Admin", ["service"], true, facts(1, CONNECT_HINT)],
  // EVERYTHING IN USE COUNTS, built-ins included, never "nothing" beside them.
  ["services and two apps", ["service", "service", "app", "app"], true, facts(4)],
  ["apps only", ["app", "app"], true, facts(2)],
  ["everything", ["app", "app", "service", "app", "app"], true, facts(5)],
  // NOTHING IN USE is said by the empty state, not by a count of zero or a hint.
  ["nothing, Admin", [], true, facts(0)],
  // A READER WITHOUT ADMIN is offered nothing to connect: their note says who does.
  ["reader, both services", ["service", "service"], false, facts(2)],
  ["reader, nothing", [], false, facts(0)],
])("%s", (_, items, admin, want) => {
  expect(homeFacts(items, admin)).toEqual(want);
});

/** An app as the home reads it: what state it is in, and each agent there, on or off, ready or not. */
function app(name: string, bucket: Tool["bucket"], seats: [on: boolean, ready: boolean][]): Tool {
  return {
    entry: { name },
    configured: bucket !== "available",
    bucket,
    seats: seats.map(([enrolled, ready]) => ({
      status: ready ? "ready" : "missing",
      seat: { enrolled },
    })),
  } as unknown as Tool;
}

const OFF: [boolean, boolean] = [false, true];
const ON: [boolean, boolean] = [true, true];
const WAITS: [boolean, boolean] = [true, false];

// AN AGENT THAT IS OFF IS NOT READY FOR ANYTHING, though it lacks nothing.
// Mutation: count every agent and a new connection reads "3 of 3 agents ready".
test("an app is read by the agents that are on it", () => {
  expect(agentsFigure(app("Acme Chat", "ready", [OFF, OFF, OFF]))).toBe("No agent on it");
  expect(agentsFigure(app("Acme Chat", "ready", [ON, OFF, WAITS]))).toBe("1 of 2 agents ready");
  expect(agentsFigure(app("Acme Chat", "ready", [ON]))).toBe("1 of 1 agent ready");
  expect(agentsFigure(app("SSH", "ready", []))).toBe("");
});

// AN APP THAT SENDS NOTHING IS NOT READ BY ITS DELIVERIES: the engine's row says whether it sends
// any, whichever app it is. Mutation: count none there as none yet.
test("a card says nothing of deliveries where the app sends none", () => {
  const now = Date.parse("2026-12-30T12:00:00Z");
  const figure = (
    row: Partial<IntegrationRow>,
    trafficKnown = true,
    seats = [] as [boolean, boolean][],
  ) => {
    const tool = app("Acme", "ready", seats);
    tool.entry.surfaces = [{ key: "acme", name: "Acme" }];
    const rows = new Map([["acme", { key: "acme", configured: true, ...row }]]);
    return cardFigure(tool, { rows, trafficKnown }, now);
  };
  expect(figure({ inbound_path: null })).toBe("");
  expect(figure({ inbound_path: null }, true, [ON])).toBe("1 of 1 agent ready");
  expect(figure({ inbound_path: "/webhooks/acme" })).toBe("Nothing delivered yet");
  expect(figure({ inbound_path: "/webhooks/acme", last_at: "2026-12-30T11:00:00Z" })).toBe(
    "Last delivery 1 hour ago",
  );
  expect(figure({ inbound_path: "/webhooks/acme" }, false)).toBe("");
});

// NO AGENT IS READY at an app that can't be reached or is being taken away. Mutation: count them.
test("an app out of reach or leaving says nothing of its agents", () => {
  for (const bucket of ["away", "retrying", "leaving", "unused"] as const)
    expect(agentsFigure(app("Acme Chat", bucket, [ON, WAITS]))).toBe("");
  expect(agentsFigure(app("Acme Chat", "working", [ON, WAITS]))).toBe("1 of 2 agents ready");
});

// ALL GOOD IS SAID OF ALL OF THEM. Mutation: say it once nothing waits for a person.
test("the home says every app works only where each does and is used", () => {
  const words = (...tools: Tool[]) => standing(tools).map((l) => l.words);
  const good = ["All good. Every connected app is working, and nothing is waiting on you."];
  expect(words(app("Acme Chat", "ready", [ON, OFF]), app("SSH", "ready", []))).toEqual(good);
  expect(words(app("Acme Chat", "available", [OFF]))).toEqual([]);
  expect(words(app("Acme Chat", "ready", [OFF]), app("SSH", "ready", []))).toEqual([
    "No agent is on Acme Chat yet. Turn one on under Agents on its page.",
  ]);
  expect(words(app("Acme Chat", "working", [ON]), app("Acme Board", "attention", [ON]))).toEqual([
    "Acme Board needs attention.",
    "Crewlet is still setting up Acme Chat.",
  ]);
  expect(words(app("Acme Chat", "leaving", [ON]))).toEqual(["Crewlet is disconnecting Acme Chat."]);
  expect(words(app("Acme Chat", "away", [ON]), app("Acme Board", "away", [ON]))).toEqual([
    "Crewlet can't reach Acme Chat and Acme Board right now and tries again by itself.",
  ]);
  expect(words(app("Acme Chat", "retrying", [ON]))).toEqual([
    "Something went wrong with Acme Chat, and Crewlet tries again by itself.",
  ]);
});
