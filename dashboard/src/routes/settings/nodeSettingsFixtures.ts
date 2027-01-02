/** One node's settings for the suites that change them: what the engine answers, and what it was asked. */

import type { AwayNode } from "~/contract/fleet.ts";
import type {
  NodeSetting,
  NodeSettingInForce,
  NodeSettings,
  NodeSettingsChange,
  NodeSettingsChanged,
} from "~/contract/nodeSettings.ts";
import { REDACTED } from "~/lib/format.ts";
import { pathSegment, type FleetAnswer, type FleetNode } from "~/protocol/index.ts";
import { engineAnswer, stubEngine, type EngineCall } from "~/test/settingsScreen.tsx";

export const NODE = "core-1";

export const setting = (path: string, over: Partial<NodeSetting> = {}): NodeSetting => ({
  path,
  class: "open",
  person: over.class === "person",
  type: "string",
  minimum: null,
  maximum: null,
  secret: false,
  fleet_wide: false,
  description: "",
  ...over,
});

/** One setting of each kind there is to change, and of each that there isn't. */
export const SETTINGS: readonly NodeSetting[] = [
  setting("node.id", {
    class: "procedure",
    how: "docs/guides/node-settings.md#giving-a-node-another-id",
  }),
  setting("node.max_concurrent", {
    type: "integer",
    minimum: 1,
    maximum: 100,
    description: "How many turns this node runs at one time (default 4).",
  }),
  setting("node.roles", { type: "array", items: "string", enum: ["data", "ingress", "seats"] }),
  setting("node.labels", { type: "object", items: "string" }),
  setting("logging.level", { enum: ["debug", "info", "warn"] }),
  setting("logging.stderr", { type: "boolean" }),
  setting("api.external_url", { class: "person" }),
  setting("api.port", { class: "person", type: "integer", minimum: 0, maximum: 65535 }),
  setting("api.auth.tokens", { class: "person", type: "array", items: "object", secret: true }),
  setting("stream.store_max_bytes", { type: "integer", minimum: 6 * 1024 ** 3 }),
  setting("stream.replicas", {
    class: "fleet",
    how: "docs/guides/node-settings.md#settings-of-the-whole-fleet",
    type: "integer",
    minimum: 0,
    maximum: 5,
  }),
  setting("backup.interval"),
  setting("platform_mail.key", { class: "person", secret: true }),
];

/** What nobody gives core-1, which it runs with all the same. */
const DEFAULTS: readonly NodeSettingInForce[] = [
  { path: "logging.stderr", value: true, from: "default" },
  { path: "stream.store_max_bytes", value: 10 * 1024 ** 3, from: "default" },
  { path: "backup.interval", value: "6h", from: "default" },
  { path: "stream.replicas", value: 3, from: "fleet" },
];

/** core-1 as it says what it runs with. */
export function core1(over: Partial<NodeSettings> = {}): NodeSettings {
  return {
    node: NODE,
    tag: "t1",
    file: "/etc/crewlet/crewlet.yaml",
    settings: {
      node: { id: NODE, max_concurrent: 4, roles: ["data", "seats"], labels: { zone: "eu" } },
      api: {
        external_url: "https://crew.example.com",
        port: "${PORT}",
        auth: { tokens: [{ id: "founder", token: REDACTED }] },
      },
      platform_mail: { key: "${MAIL_KEY}" },
    },
    effective: [
      { path: "node.id", value: NODE, from: "file" },
      { path: "node.max_concurrent", value: 4, from: "file" },
      { path: "node.roles", value: ["data", "seats"], from: "file" },
      { path: "node.labels", value: { zone: "eu" }, from: "file" },
      { path: "logging.level", value: "debug", from: "flag", by: "-log-level" },
      { path: "api.external_url", value: "https://crew.example.com", from: "file" },
      { path: "api.port", value: 8080, from: "file" },
      { path: "api.auth.tokens", value: [{ id: "founder", token: REDACTED }], from: "file" },
      { path: "platform_mail.key", value: REDACTED, from: "file" },
      ...DEFAULTS,
    ],
    refusal: null,
    ...over,
  };
}

/** The last change of it, which ada asked for. */
export function lastChange(over: Partial<NodeSettingsChange> = {}): NodeSettingsChange {
  return {
    by: "ada",
    by_kind: "person",
    at: "2026-12-24T12:00:00Z",
    settings: ["node.max_concurrent"],
    needs_keeping: false,
    state: "kept",
    settled_at: "2026-12-24T12:01:00Z",
    ...over,
  };
}

/** core-1 as it restarts with a change. */
export function restarting(over: Partial<AwayNode> = {}): AwayNode {
  return {
    node: NODE,
    peer: "p-1",
    reason: "restart",
    state: "draining",
    by: "ada",
    since: "2026-12-24T12:00:00Z",
    in_flight: 2,
    overdue: false,
    ...over,
  };
}

/** What core-1 answers where it takes a change of its turns at once, or where a check says it would. */
export function taken(over: Partial<NodeSettingsChanged> = {}): NodeSettingsChanged {
  return {
    node: NODE,
    changed: true,
    moves: [{ path: "node.max_concurrent", class: "open", person: false, before: 4, after: 8 }],
    warnings: [],
    needs_keeping: false,
    tried_by: "restart",
    away: null,
    ...over,
  };
}

export function fleetOf(gone: AwayNode[] = [], over: Partial<FleetAnswer> = {}): FleetAnswer {
  const node = (id: string): FleetNode => ({
    id,
    roles: ["data", "ingress", "seats", "workers"],
    broker: "member",
    seats: 3,
    in_flight: 2,
    config_epoch: 3,
  });
  return {
    nodes: [node(NODE), node("core-2")],
    seats: [],
    duties: [],
    unplaceable: [],
    unmanned_roles: [],
    away: gone,
    removals: [],
    joins: [],
    growth: null,
    this_node: "core-2",
    target_epoch: 3,
    ...over,
  } as FleetAnswer;
}

/** What a stub answers a change or a keep with. */
export type Reply = readonly [status: number, body: unknown];

/**
 * The engine, which answers for core-1 with what `says` gives as it is asked, and a change, a check
 * of one or a keep with the next of `replies`. It hands back all that it was asked but to read.
 */
export function nodeEngine(says: () => NodeSettings | Reply, ...replies: Reply[]): EngineCall[] {
  const asked: EngineCall[] = [];
  stubEngine((call) => {
    if (call.method !== "GET") {
      const reply = replies[asked.push(call) - 1];
      if (!reply) throw new Error(`nothing answers ${call.method} ${call.path}`);
      return engineAnswer(reply[1], reply[0]);
    }
    if (call.path === "/fleet/settings") return engineAnswer({ settings: SETTINGS }, 200);
    if (call.path !== `/fleet/settings/${pathSegment(NODE)}`) {
      return engineAnswer({ error: "not_found" }, 404);
    }
    const now = says();
    return "node" in now
      ? engineAnswer(now, 200, { ETag: `"${now.tag}"` })
      : engineAnswer(now[1], now[0]);
  });
  return asked;
}

/** A request as the suites say one: what was asked for of whom, with what was said along with it. */
export function told(call: EngineCall): Record<string, unknown> {
  const { pathname, searchParams } = new URL(call.path, "http://engine.test");
  return {
    to: `${call.method} ${pathname}`,
    with: Object.fromEntries(searchParams),
    from: call.headers.get("If-Match"),
    body: call.body,
  };
}
