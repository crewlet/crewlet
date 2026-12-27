/** What one node says when its page looks inside it, for the suites of its tabs. */

import type { NodeLogAnswer, NodeProfileAnswer, NodeProgramsAnswer } from "~/contract/nodeLooks.ts";
import { engineAnswer, stubEngine } from "~/test/settingsScreen.tsx";
import { NODE, type Reply } from "./nodeSettingsFixtures.ts";

export const NOW = Date.parse("2026-12-27T13:30:00.000Z");
export const at = (time: string) => `2026-12-27T${time}.000Z`;
const GIB = 1024 ** 3;

export const LOG: NodeLogAnswer = {
  node: NODE,
  since: at("12:30:00"),
  until: at("13:30:00"),
  kept_since: "2026-12-20T08:00:00.000Z",
  names: [
    {
      name: "harness_failed",
      component: "providers",
      level: "error",
      lines: 2,
      first: at("12:40:00"),
      last: at("13:20:00"),
    },
    {
      name: "turn_started",
      component: "runtime",
      level: "info",
      lines: 1,
      first: at("13:10:00"),
      last: at("13:10:00"),
    },
  ],
  names_total: 2,
  total: 3,
  lines: [
    {
      at: at("13:20:00"),
      level: "error",
      component: "providers",
      name: "harness_failed",
      error: "exit status 1",
      detail: "The harness ended before it answered.",
      said: "seat=dana turn_id=t1",
    },
    {
      at: at("13:10:00"),
      level: "info",
      component: "runtime",
      name: "turn_started",
      said: "seat=dana",
    },
  ],
  next: at("13:10:00"),
};

/** What `next` of [LOG] goes on with. */
export const OLDER: NodeLogAnswer = {
  ...LOG,
  until: at("13:10:00"),
  lines: [
    {
      at: at("12:40:00"),
      level: "error",
      component: "providers",
      name: "harness_failed",
      error: "signal: killed",
    },
  ],
  next: undefined,
};

export const PROGRAMS: NodeProgramsAnswer = {
  node: NODE,
  at: at("13:30:00"),
  seconds: 2.1,
  cpu: { cores: 4, limited: false, used: 3.5 },
  memory: {
    total_bytes: 8 * GIB,
    used_bytes: 7 * GIB,
    available_bytes: GIB,
    limited: false,
  },
  pressure: { cpu: 0.42, io: 0.1 },
  programs: [
    {
      name: "cc1plus",
      of: "box",
      box: "b1",
      agent: "dana",
      turn_id: "t1",
      count: 4,
      since: at("13:00:00"),
      cores: 3.2,
      memory_bytes: 6 * GIB,
      swapped_bytes: 1024,
      written_bytes_per_second: 0,
    },
    { name: "node", of: "box", box: "b2", check: "lint", count: 1, since: at("13:00:00") },
    { name: "sh", of: "box", box: "b3", count: 1, since: at("13:00:00") },
    { name: "crewlet", of: "engine", count: 2, since: at("09:00:00") },
    { name: "kworker", of: "kernel", count: 90, since: at("09:00:00") },
    { name: "postgres", of: "other", user: "pg", count: 9, since: at("09:00:00") },
  ],
  rest: { programs: 80, count: 130, cores: 0.1, memory_bytes: 1024 ** 2 },
  unseen: ["outside_this_container", "the_moon"],
};

export const NATS = "github.com/nats-io/nats-server/v2/server";

export const PROFILE: NodeProfileAnswer = {
  node: NODE,
  at: at("13:30:00"),
  seconds: 5,
  cores: 1.25,
  cores_allowed: 4,
  busy: [
    {
      cores: 0.9,
      path: ["tracker.(*Applier).run", "…", "store.(*Tx).Exec"],
      in: "database/sql.(*Tx).ExecContext",
    },
    { cores: 0.2, of: NATS, path: ["(*client).readLoop"] },
  ],
  elsewhere_cores: 0.05,
  collecting_cores: 0.1,
  waited_to_run: { half_ms: 0.02, p99_ms: 1 },
  locks: { waited_seconds: 0, held: [] },
  goroutines: {
    count: 812,
    states: { "chan receive": 700, select: 112 },
    waiting: [
      { count: 700, state: "chan receive", longest_minutes: 90, path: ["seat.(*Runner).wait"] },
      { count: 12, state: "select", longest_minutes: 0, path: ["api.(*App).serve"] },
    ],
  },
  memory: {
    total_bytes: 2 * GIB,
    live_bytes: GIB,
    collects_at_bytes: 1.5 * GIB,
    collections: 1,
    allocated_bytes_per_second: 1024 ** 2,
    holding: [{ bytes: GIB / 2, path: ["store.(*Rows).all"] }],
  },
};

/** What was asked of the node about itself, as `[what, its parameters]`. */
export type Asked = [what: string, params: Record<string, string>];

/** What it answers each look with: a body, a refusal, or either by what was asked. */
export type Says = Partial<Record<"log" | "programs" | "profile", unknown>>;

/** The engine, which answers for core-1 what `says` gives. It hands back all that it was asked. */
export function lookedInto(says: Says = {}): Asked[] {
  const answers = { log: LOG, programs: PROGRAMS, profile: PROFILE, ...says };
  const asked: Asked[] = [];
  stubEngine(({ path }) => {
    const { pathname, searchParams } = new URL(path, "http://engine.test");
    const asks = pathname.split("/");
    const what = asks[2] as keyof typeof answers;
    if (asks[3] !== NODE || !(what in answers)) return engineAnswer({ error: "not_found" }, 404);
    const params = Object.fromEntries(searchParams);
    asked.push([what, params]);
    const said = answers[what];
    const answer: unknown = typeof said === "function" ? said(params) : said;
    const [status, body]: Reply = Array.isArray(answer)
      ? (answer as unknown as Reply)
      : [200, answer];
    return engineAnswer(body, status);
  });
  return asked;
}
