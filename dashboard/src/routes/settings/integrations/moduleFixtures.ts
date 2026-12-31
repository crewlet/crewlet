/**
 * A made-up module as the engine answers for it, for the suites that follow one
 * from Set up to its connection. Nothing outside this file names it.
 */

import type { AccessAnswer, AccessOptions, AccessSeatLane } from "~/contract/access.ts";
import type { IntegrationsAnswer } from "~/contract/integrations.ts";
import type { ModuleRow } from "~/contract/modules.ts";
import type { CompanyDocument } from "~/protocol/index.ts";
import type { SetupRequirement, SetupSeatState, SetupToolState } from "~/contract/setup.ts";

export const DESK: ModuleRow = {
  name: "desk",
  title: "Acme Desk",
  summary: "A support desk nobody runs.",
  category: "support",
  source: "",
  version: "1.0.0",
  digest: `sha256:${"a".repeat(64)}`,
  asks: {
    hosts: [],
    links: [],
    secrets: [],
    people: null,
    box: [],
    git: [],
    events: [],
    tools: [],
    checks: [],
    atlas: [],
    owns: [],
    servers: [],
    program: false,
    accounts: false,
    accounts_chosen: false,
    permissions: [],
    ends: false,
    runs: [],
    trips: [],
    sign_in: null,
    spend: null,
    jobs: [],
    products: [],
  },
  connections: [],
  logo: "",
  readme: "",
  licence: "",
};

/** The module as one that asks each person for their account there. */
export const PEOPLED_DESK: ModuleRow = {
  ...DESK,
  logo: "<svg/>",
  asks: {
    ...DESK.asks,
    people: {
      label: "Desk member ID",
      hint: [{ text: "Copy it from " }, { ui: ["Profile"] }],
      mention: "@{id}",
    },
  },
};

/** The module as one whose agents may ask to spend, in accounts the company caps. */
export const SPENDING_DESK: ModuleRow = {
  ...DESK,
  asks: {
    ...DESK.asks,
    tools: [{ name: "set_budget", about: "Set a budget.", writes: true, asks: "some", from: "" }],
    spend: {
      label: "Ad account",
      hint: [{ text: "The number after " }, { ui: ["act_"] }],
      example: "act_1234567890",
      note: "Acme Desk may spend more than a daily budget on a single day.",
    },
  },
};

/** A module of two connections' worth: its account, and a product that asks people for theirs. */
export const SUITE: ModuleRow = {
  ...DESK,
  name: "suite",
  title: "Acme Suite",
  summary: "The account that Acme's products share.",
  category: "cloud",
  logo: "<svg/>",
  asks: {
    ...DESK.asks,
    products: [
      {
        name: "suite_mail",
        title: "Acme Mail",
        summary: "Mail nobody sends.",
        category: "support",
        asks: {
          ...PEOPLED_DESK.asks,
          accounts: true,
          accounts_chosen: false,
          tools: [{ name: "send", about: "Send a mail.", writes: true, asks: "each", from: "" }],
        },
      },
    ],
  },
};

/** `company` with that module connected twice, and its product at both. */
export function withSuites(company: CompanyDocument): CompanyDocument {
  return {
    ...company,
    modules: { suite: { version: "1.0.0", digest: SUITE.digest } },
    integrations: {
      ...company.integrations,
      suite: { settings: {} },
      suite_eu: { module: "suite", settings: {} },
      suite_mail: { base: "suite", settings: {} },
      mail_eu: { base: "suite_eu", product: "suite_mail", settings: {} },
    },
  } as CompanyDocument;
}

/** `company` with the module connected twice, and a second module once. */
export function withDesks(company: CompanyDocument): CompanyDocument {
  const entry = { version: "1.0.0", digest: DESK.digest };
  return {
    ...company,
    modules: { desk: entry, meter: entry },
    integrations: {
      ...company.integrations,
      desk: { settings: {} },
      desk_eu: { module: "desk", settings: {} },
      meter: { settings: {} },
    },
  } as CompanyDocument;
}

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

/**
 * What the engine answers for a connection to [SUITE], or with a `base` for one to its
 * product that rests on the connection of that name.
 */
export function suiteSetup(key: string, base: string, connected: boolean): SetupToolState {
  const says = (name: string, value: string): SetupRequirement =>
    field(`connection.${name}`, {
      config_path: `integrations.${key}.${name}`,
      hidden: true,
      default: value,
      ...(connected ? { present: true, value } : {}),
    });
  const { public_url: _, ...setup } = deskSetup(key, connected);
  const at = { name: "suite", version: SUITE.version, announce: [], kept: [] };
  return {
    ...setup,
    requirements: base
      ? [says("base", base), says("product", "suite_mail")]
      : [says("module", "suite")],
    module: base
      ? { ...at, product: "suite_mail", base, title: "Acme Mail", category: "support" }
      : { ...at, title: SUITE.title, category: SUITE.category },
  };
}

/** The integrations answer of a company with a connection to the module under each of `keys`. */
export function connectedAs(
  keys: readonly string[],
  to: (key: string) => object = () => ({ module: "desk", title: "Acme Desk" }),
): IntegrationsAnswer {
  return {
    integrations: keys.map((key) => ({
      key,
      configured: true,
      inbound: 0,
      ...to(key),
      reconcile: { phase: "ready" },
    })),
    tools: keys.map((key) => ({
      key,
      surfaces: [key],
      unused: false,
      state: "connected" as const,
      label: "Connected",
      reason: "",
    })),
    traffic_known: true,
    traffic_since: null,
  } as IntegrationsAnswer;
}

/** The levels the module has, in a suite of a module with levels. */
export const LEVELS = [
  { id: "read", name: "Read" },
  { id: "answer", name: "Answer", note: "Reads and answers tickets." },
  { id: "run", name: "Run the desk", administers: true },
];

/** Where one agent of the connection stands. */
export type Standing = "off" | "waiting" | "on";

/** The agents of the made-up company, each where a suite puts it. */
export type Standings = Readonly<Record<string, Standing>>;

const NAMES: Record<string, string> = { cto: "CTO", dev: "Dev", qa: "QA" };

/** The connection as [deskSetup] has it, with what it asks of each agent. */
export function staffedSetup(
  key: string,
  standings: Standings,
  levels?: typeof LEVELS,
  held = false,
): SetupToolState {
  const handles = Object.keys(standings);
  return {
    ...deskSetup(key, true),
    agents_waiting: handles.filter((handle) => standings[handle] === "waiting"),
    seats: handles.map((handle) => agentSetup(key, handle, standings[handle]!, levels, held)),
  };
}

function agentSetup(
  key: string,
  handle: string,
  standing: Standing,
  levels: typeof LEVELS | undefined,
  held: boolean,
): SetupSeatState {
  const sealed = `MODULE_DESK__TOKEN__${handle.toUpperCase()}`;
  const name = NAMES[handle] ?? handle;
  const on = standing !== "off";
  return {
    handle,
    name,
    enrolled: on,
    present: on,
    satisfied: standing === "on",
    ...(standing === "waiting" ? { detail: 'Fill in its "Personal token"' } : {}),
    public_url: `https://crewlet.example.com/webhooks/${key}/${handle}`,
    requirements: [
      field("connection.enabled", {
        label: "On",
        kind: "toggle",
        hidden: true,
        default: "true",
        present: true,
        value: String(on),
      }),
      field("token", {
        label: "Personal token",
        kind: "secret",
        connect: true,
        required: true,
        sealed_only: true,
        secret_name: sealed,
        checkable: true,
        ...(standing === "on" ? { present: true, resolved: true, value: `\${${sealed}}` } : {}),
      }),
      field("nickname", { label: "Nickname", connect: true }),
    ],
    module: {
      steps: [{ id: "setup-1", done: false, text: [{ text: "Create an account for the agent." }] }],
      announce: [
        { id: "webhook-1", done: false, text: [{ text: "Add this agent's address to it." }] },
      ],
      kept: [
        {
          label: "Agent signing secret",
          made: true,
          secret_name: `MODULE_DESK__SIGNING__${handle.toUpperCase()}`,
          present: on,
        },
      ],
      // Of an agent that is off, where there is a level to have, or a project it must have.
      ...(on || !(levels || held)
        ? {}
        : {
            turns_on: held
              ? {
                  says: `With no project chosen, ${name} can't be turned on at Acme Desk.`,
                  choose: `${name}'s projects`,
                  held,
                }
              : {
                  says: `Saving turns ${name} on at ${levels![0]!.name}.`,
                  choose: "another level",
                },
          }),
    },
  };
}

/** What the engine says of a module that only signs in as accounts a person makes. */
export const SIGNED_IN: Partial<AccessOptions> = { signed_in: true };

/** Who is on at the connection, as the Agents tab asks: nothing to choose but on and off. */
export function deskAccess(
  key: string,
  standings: Standings,
  levels?: typeof LEVELS,
  says: Partial<AccessOptions> = SIGNED_IN,
): AccessAnswer {
  const lane = key;
  return {
    kind: key,
    name: "Acme Desk",
    revision: "r1",
    unconnected: false,
    disconnecting: false,
    options_pending: false,
    syncing: false,
    options: [{ lane, live: false, ...(levels ? { levels, levelled: true } : {}), ...says }],
    seats: Object.entries(standings).map(([handle, standing]) => ({
      handle,
      name: NAMES[handle] ?? handle,
      lanes: { [lane]: atLevel(LANES[standing](handle), levels?.[0]?.id) },
    })),
  };
}

/** An agent that is on, with the level it was given and the one its account has. */
function atLevel(at: AccessSeatLane, level: string | undefined): AccessSeatLane {
  if (level === undefined || !at.desired.enabled) return at;
  return {
    ...at,
    desired: { ...at.desired, level },
    observed: at.observed.exists ? { ...at.observed, level } : at.observed,
  };
}

const LANES: Record<Standing, (handle: string) => AccessSeatLane> = {
  off: () => ({
    desired: { enabled: false },
    observed: { exists: false, enabled: false },
    status: "off",
    status_label: "Off",
    plan: [],
    tool: "off",
  }),
  waiting: () => ({
    desired: { enabled: true },
    observed: { exists: false, enabled: false },
    status: "needs_you",
    status_label: "Needs you",
    plan: [{ op: "create", verb: "create", text: 'Fill in its "Personal token"', by: "you" }],
    tool: "off",
  }),
  on: (handle) => ({
    desired: { enabled: true },
    observed: {
      exists: true,
      enabled: true,
      account: `${handle}@acme-desk`,
      credential: { variable: `MODULE_DESK__TOKEN__${handle.toUpperCase()}` },
    },
    status: "in_sync",
    status_label: "In sync",
    plan: [],
    tool: "builtin",
  }),
};
