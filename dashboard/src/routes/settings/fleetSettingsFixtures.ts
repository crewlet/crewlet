/** What all nodes have one value of, for the suites that show and change it: what the engine answers, and what it was asked. */

import type {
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

/** Four of them: the copies, which ada set last, and three that nobody has. */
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
  ];
  return { settings, fleet: { tag: "t1", by: "ada", at: "2026-12-24T12:00:00Z" }, ...over };
}

/** What a change of the copies does, or a check says that it would. */
export function changed(over: Partial<FleetSettingsChanged> = {}): FleetSettingsChanged {
  return {
    changed: true,
    moves: [{ path: COPIES, class: "fleet", before: 3, after: 5 }],
    deletes: "",
    warnings: [],
    tag: "t2",
    ...over,
  };
}

/**
 * The engine, which says what `says` gives as it is asked, and answers a change or a check of one with
 * the next of `replies`. It hands back all that it was asked.
 */
export function fleetEngine(says: () => FleetSettings | Reply, ...replies: Reply[]): EngineCall[] {
  const left = [...replies];
  return stubEngine((call) => {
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
