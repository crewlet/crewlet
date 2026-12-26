/**
 * A made-up module as the engine answers for it, for the suites that follow one
 * from Set up to its connection. Nothing outside this file names it.
 */

import type { IntegrationsAnswer } from "~/contract/integrations.ts";
import type { ModuleRow } from "~/contract/modules.ts";
import type { SetupRequirement, SetupToolState } from "~/contract/setup.ts";

export const DESK: ModuleRow = {
  name: "desk",
  title: "Acme Desk",
  summary: "A support desk nobody runs.",
  category: "support",
  source: "",
  version: "1.0.0",
  digest: `sha256:${"a".repeat(64)}`,
  asks: { hosts: [], secrets: [], box: [], events: [], tools: [], servers: [] },
  connections: [],
  logo: "",
  readme: "",
  licence: "",
};

const field = (name: string, over: Partial<SetupRequirement>): SetupRequirement =>
  ({
    field: name,
    label: name,
    kind: "text",
    config_path: `integrations.desk.settings.${name}`,
    required: false,
    present: false,
    resolved: null,
    ...over,
  }) as SetupRequirement;

/** What the engine answers for the module, connected as `key` or not at all. */
export function deskSetup(key: string, connected: boolean): SetupToolState {
  return {
    key,
    configured: connected,
    enabled: connected,
    satisfied: connected,
    form_complete: connected,
    agents_waiting: [],
    can_provision: true,
    requirements: [
      field("connection.module", {
        label: "Module",
        config_path: `integrations.${key}.module`,
        hidden: true,
        default: "desk",
        ...(connected ? { present: true, value: "desk" } : {}),
      }),
      field("plan", {
        label: "Plan",
        kind: "choice",
        connect: true,
        default: "team",
        choices: [
          { value: "team", label: "Team", with: { page: "api" } },
          { value: "pro", label: "Pro", with: { page: "api-pro" } },
        ],
        ...(connected ? { present: true, value: "pro" } : {}),
      }),
    ],
    ...(connected ? { public_url: `https://crewlet.example.com/webhooks/${key}` } : {}),
    module: {
      name: "desk",
      version: "1.0.0",
      title: "Acme Desk",
      category: "support",
      announce: [
        {
          id: "webhook-1",
          done: false,
          text: [
            { text: "On the {plan} plan, add the address under " },
            { text: "Webhooks", url: "https://desk.example.com/{plan.page}" },
          ],
        },
      ],
      kept: [
        { label: "Team", made: false, value: "Support", secret_name: "", present: true },
        {
          label: "Signing secret",
          made: true,
          secret_name: "MODULE_DESK__SIGNING_SECRET",
          present: true,
        },
      ],
    },
  };
}

/** The integrations answer of a company with a connection to the module under each of `keys`. */
export function connectedAs(keys: readonly string[]): IntegrationsAnswer {
  return {
    integrations: keys.map((key) => ({
      key,
      configured: true,
      inbound: 0,
      module: "desk",
      title: "Acme Desk",
      reconcile: { phase: "ready" },
    })),
    tools: keys.map((key) => ({
      key,
      surfaces: [key],
      state: "connected" as const,
      label: "Connected",
      reason: "",
    })),
    traffic_known: true,
    traffic_since: null,
  } as IntegrationsAnswer;
}
