/** What all nodes have one value of, for the suites that show and change it: what the engine answers, and what it was asked. */

import type {
  FilesSaid,
  FleetSetting,
  FleetSettings,
  FleetSettingsChanged,
  FleetSettingSaid,
} from "~/contract/nodeSettings.ts";
import { engineAnswer, stubEngine, type EngineCall } from "~/test/settingsScreen.tsx";
import { setting, type Reply } from "./nodeSettingsFixtures.ts";

/** One that every stream has as it is set, but for what `over` says. */
export const stands = (over: Partial<FleetSettingSaid> = {}): FleetSettingSaid => ({
  value: null,
  looked: true,
  is: null,
  streams: 1,
  done: 1,
  met: true,
  since: null,
  waits: "",
  holds_more: false,
  ...over,
});

export const COPIES = "stream.replicas";
export const EVENTS = "stream.event_retention_hours";
export const DOCLET = "stream.pages_log_max_bytes";
export const FILES = "store.objects.nats_max_bytes";

/** The files of a company that keeps all of them on its broker, but for what `over` says. */
export const filesIn = (over: Partial<FilesSaid> = {}): FilesSaid => ({
  in: "nats",
  also: [],
  next: "",
  given_up: [],
  count: { files: 3_400, bytes: 12 * 1024 ** 3, at: "2026-12-24T12:00:00Z" },
  met: true,
  since: null,
  waits: "",
  goes_by: false,
  pass: null,
  emptying: null,
  ...over,
});

/** The copies, which ada set last, and some that nobody has: two of them say where the files are. */
export function allNodes(
  said: Record<string, Partial<FleetSettingSaid>> = {},
  over: Partial<FleetSettings> = {},
): FleetSettings {
  const one = (path: string, type: string, is: unknown, more: Partial<FleetSettingSaid> = {}) => ({
    ...setting(path, { class: "fleet", type, minimum: 0 }),
    fleet: stands({ is, ...more, ...said[path] }),
  });
  const settings: FleetSetting[] = [
    one(COPIES, "integer", 3, { value: 3, streams: 17, done: 17 }),
    one(EVENTS, "number", 168, { streams: 2, done: 2 }),
    one(DOCLET, "integer", 13_743_895_347),
    one(FILES, "integer", 8 * 1024 ** 3),
    one("store.objects.backend", "string", "nats"),
    one("store.objects.s3.bucket", "string", null),
  ];
  const fleet = { tag: "t1", by: "ada", at: "2026-12-24T12:00:00Z" };
  return { settings, fleet, files: filesIn(), ...over };
}

/** What a change of the copies does, or a check says that it would. */
export function changed(over: Partial<FleetSettingsChanged> = {}): FleetSettingsChanged {
  return {
    changed: true,
    moves: [{ path: COPIES, class: "fleet", person: false, before: 3, after: 5 }],
    files: "",
    deletes: "",
    warnings: [],
    tag: "t2",
    ...over,
  };
}

/** The secrets that the company keeps, by their names. */
export const SECRETS = ["FILES_KEY_ID", "FILES_SECRET_KEY", "PAGER_TOKEN"];

/**
 * The engine, which says what `says` gives as it is asked, and answers a change or a check of one with
 * the next of `replies`. It keeps [SECRETS], and any other that it is given. It hands back all that it
 * was asked.
 */
export function fleetEngine(says: () => FleetSettings | Reply, ...replies: Reply[]): EngineCall[] {
  const left = [...replies];
  return stubEngine((call) => {
    if (call.path === "/secrets") {
      return engineAnswer({ secrets: SECRETS.map((name) => ({ name })) }, 200);
    }
    if (call.method === "PUT" && call.path.startsWith("/secrets/")) {
      return engineAnswer({ name: call.path.slice("/secrets/".length) }, 200);
    }
    if (!call.path.startsWith("/fleet/settings?") && call.path !== "/fleet/settings") {
      return engineAnswer({ error: "not_found" }, 404);
    }
    if (call.method === "GET") {
      const now = says();
      return "settings" in now ? engineAnswer(now, 200) : engineAnswer(now[1], now[0]);
    }
    const reply = left.shift();
    if (!reply) throw new Error(`nothing answers ${call.method} ${call.path}`);
    return engineAnswer(reply[1], reply[0]);
  });
}
