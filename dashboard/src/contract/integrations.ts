/**
 * The `integrations` answer: one row per third-party surface, and what the
 * reconcile loop last found for each.
 *
 * Held against what the engine sends by
 * `internal/api/queries.TestTheIntegrationsRoomReadsWhatThisAnswerSends`, which
 * runs the real answer over a company with every surface configured and a
 * reconcile report with findings, and reads these interfaces by name.
 */

import type { Coverage } from "./coverage.ts";

/** One observation a reconcile pass made that is not "fine". */
export interface ReconcileFinding {
  kind: string;
  subject?: string;
  /**
   * A finding about one agent's own account that the agent's access record
   * also carries (a step waiting on a person, a refusal of its sync). The
   * Agents tab draws it on that agent's row, so the integration's list of
   * issues leaves it out; it still counts toward the integration's phase.
   */
  seat?: boolean;
  /**
   * The finding's lead, a few words a list sets in bold ahead of `detail`
   * ("The vendor can't reach this engine"). Every advisory carries one, which is
   * what the integration's notes lead with; a finding without one is read by
   * its sentence alone.
   */
  title?: string;
  /**
   * The finding in a few words, for a list that gives each one line: its
   * `title`, or where it has none its kind's own words about its `subject`.
   * On every integrations row's finding; absent on a setup pass's own
   * (`SetupRun.findings`), which are marshalled as the pass reported them.
   */
  label?: string;
  /**
   * What is wrong, in one sentence — and only that.
   *
   * What to do about it is `remedy` and which things it is about is
   * `subjects`. Three fields because a reader wants them in three different
   * moments and one string cannot be laid out: glued, they arrived as one
   * unbroken paragraph carrying a problem, a name and an instruction, with
   * the disclosure summary running straight into its last word.
   */
  detail?: string;
  /** What to do about it, rendered as its own line at a quieter weight. */
  remedy?: string;
  action_url?: string;
  /**
   * What this finding MEANS, from the engine's own per-kind verdict table
   * (integration.FindingKind.Verdict) rather than from a second copy of the
   * closed set kept here.
   *
   * Two kinds are advisory — their phase is `ready`: something the engine did
   * not do and cannot undo, on an integration that is working. A reader that
   * treats every finding as a fault reports those as broken; one that keeps
   * its own list of which kinds are advisory reports a kind it has not heard
   * of as fine, which is worse. Optional because a setup pass's own findings
   * (`SetupRun.findings`) are marshalled without a verdict — only the
   * integrations rows carry one. Treat an absent phase as "cannot say",
   * never as ready.
   */
  phase?: string;
  actor?: string;
  /**
   * Everything this finding is about, when there are many and `subject`
   * cannot name them all.
   *
   * `detail` is the card's status line and the engine caps it, so a finding
   * that listed its subjects inline arrived as a wall cut off mid-item —
   * thirty-six service accounts ending `…@agents.cr…`. The engine
   * now puts the COUNT in `detail` and the whole list here, so a reader with
   * room lays them out and one without is still correct.
   *
   * It named three of them in the sentence too, which put every short list
   * on screen twice: once as prose and once as the list, a centimetre apart.
   *
   * Absent on the ordinary finding about one thing.
   */
  subjects?: string[];
  /**
   * How many more things this finding is about than `subjects` names: the
   * engine keeps a surface's findings within a record of fixed size, and a
   * list past it is cut and counted. Absent where the list is whole.
   */
  subjects_omitted?: number;
  /**
   * When the credential a `credential_expiring` finding is about stops
   * working (ISO-8601, UTC). Absent on every other kind.
   */
  expires_at?: string;
}

/**
 * What the reconcile loop last found for one surface.
 *
 * The row's `reconcile` is THREE-VALUED like every count beside it: an object
 * is a real finding, and `null` is either a node that could not read the
 * fleet's rows or a surface the loop has not reached yet. Neither is a claim
 * that the surface is healthy.
 */
export interface ReconcileStatus {
  /** unconfigured | awaiting_admin | activating | degraded | ready */
  phase: string;
  /**
   * The phase in a reader's words, from [integration.Phase.Label] in Go.
   *
   * Optional because a setup pass's own report (`SetupRun.report`) is
   * marshalled without one — the integrations rows always carry it — not
   * because a screen may skip it: derive nothing from `phase` that this can
   * answer.
   */
  phase_label?: string;
  /**
   * Whether a disconnect has been ASKED FOR, which is a fact the phase
   * cannot carry on its own: between the request and the first teardown pass
   * the stored phase is still whatever the last reconcile concluded.
   */
  disconnecting?: boolean;
  /** Whether that disconnect also removes the accounts Crewlet made there, as was chosen. */
  remove_seats?: boolean;
  /** "" | engine | admin | operator — who has to act. */
  actor?: string;
  detail?: string;
  action_url?: string;
  /** settled | waiting | blocked */
  outcome?: string;
  attempts?: number;
  last_error?: string;
  /** `last_error` in a person's words, where the engine knows what it comes to. */
  last_problem?: string;
  /** The last pass failed because the app gave no answer: it refused nothing. */
  unreached?: boolean;
  /**
   * What the last failed disconnect pass was held by: `vendor` (the
   * third-party app's half) or `settings` (the company's settings refused the
   * revision that removes the integration). Empty where none failed.
   */
  teardown_held_by?: string;
  last_attempt_at?: string | null;
  settled_at?: string | null;
  next_attempt_at?: string | null;
  /** Everything the pass saw, not only what the phase was derived from. */
  findings?: ReconcileFinding[];
  /**
   * How many findings the engine's record of this surface's findings dropped
   * from the end of `findings` to fit its size, how many of an agent's own
   * (`seat`) it kept without their words, which each agent's row still draws,
   * and how many others it kept without their words (title, detail, remedy
   * and link), each finding counted once. Zero where it kept them all. Absent
   * on a setup pass's own report.
   */
  findings_omitted?: number;
  seat_findings_omitted?: number;
  words_omitted?: number;
  /**
   * The findings could not be read beside the status (a pass wrote between
   * the two reads, or their record is gone): `findings` is then empty and
   * says nothing, until the next read.
   */
  findings_unread?: boolean;
}

/**
 * One third-party surface, as the `integrations` answer rows it.
 *
 * THE DECLARED MEMBERS ARE THE ONES A SCREEN READS BY NAME, and every one of
 * them is something the engine sends: `internal/api/queries`' integrations
 * gate fails on a declared member no row carries, as well as on a required one
 * some row omits. `label` and `detail` were declared here for as long as the
 * room existed and never sent, so the card's summary line read a field that
 * was always undefined and its fallback was the only branch that ever ran. The
 * rest of a row — the per-surface detail (`url`, `seats`, `org_id`, …) and the
 * flags the room reads loosely — rides the index signature, because which of
 * them a row carries depends on the surface.
 */
export interface IntegrationRow {
  key: string;
  configured: boolean;
  /**
   * Where its app's events arrive, or null for a surface that is sent none, now or
   * ever. Left out where this node has not read its module, so cannot say.
   */
  inbound_path?: string | null;
  /**
   * Deliveries that arrived at this row's own ingress — one delivery presented
   * to one seat, counted once across the fleet: a verified webhook. Zero when
   * nothing was measured, which `traffic_known` says.
   */
  inbound?: number;
  /**
   * The two OUTCOME counts, three-valued: a number, or null when this process
   * could not read its event log. Reporting that as 0 would claim every
   * delivery woke a seat on a node that cannot tell.
   *
   * They are read together with `inbound` and are misleading apart: "128
   * arrived" alone cannot tell a working integration from one whose every
   * delivery reaches nobody, and a seat draining a thread's backlog as one
   * turn looks like a seat that ignored twelve messages. All three are
   * counted over the one window `traffic_since` names.
   */
  skipped?: number | null;
  coalesced?: number | null;
  /** Null means "nothing here can say", never "this surface is fine". */
  reconcile?: ReconcileStatus | null;
  /**
   * The public base URL this surface's registration at the third-party app
   * points at, and whether it is still the one in force — compared with the
   * address vendors reach this deployment at (the setup listing's
   * `external_url`: the public listener's where one is configured), never
   * with the address people reach the dashboard at.
   *
   * `endpoint_current` is three-valued: null is "nothing has recorded an
   * address for this surface", which is not the same claim as "the address
   * moved". False is a delivery route pointing somewhere that no longer
   * answers, which for a surface no pass converges only a person can fix.
   */
  endpoint?: string | null;
  endpoint_current?: boolean | null;
  /**
   * The installed module this is a connection to, the one of its products where it is to one,
   * and the title of either where this node has read it.
   */
  module?: string;
  product?: string;
  title?: string;
  [key: string]: unknown;
}

/**
 * This page as a sentence names it. The engine sends people to it in the same words, held
 * by `internal/seataccess.TestTheEngineNamesTheIntegrationsPageAsTheDashboardDoes`, and
 * `app/navIntegrations.test.ts` holds them to the sidebar's.
 */
export const INTEGRATIONS_PAGE = "Company › Integrations";

/**
 * Every tool the catalogue draws, keyed by the tool, with the answer's
 * surface keys behind it in the engine's order.
 *
 * Held against `integration.Tools` by
 * `internal/integration.TestTheDashboardGroupsSurfacesAsTheEngineDoes`: a card
 * whose surfaces differ from the roll-up's carries a state in its header that
 * its own body cannot account for.
 */
export const INTEGRATION_TOOLS = {
  ssh: ["ssh"],
} as const;

/**
 * How a person names each tool, from `integration.Tools`, held by
 * `internal/integration.TestTheDashboardNamesEachToolAsTheEngineDoes`: a
 * place named off its own page (an Ask Crewlet card) reads its name, not its key.
 */
export const INTEGRATION_TOOL_NAMES: Record<keyof typeof INTEGRATION_TOOLS, string> = {
  ssh: "SSH",
};

/**
 * A tool's standing, from `integration.ToolStates`, held by
 * `internal/integration.TestTheDashboardKnowsExactlyTheRollupStates`.
 *
 * `attention` is only ever something a PERSON can do, which is what makes it
 * countable; `not_connected` is configured and not working yet with nobody
 * owing anything (a card in it offers no action); `not_in_use` is no block,
 * or every block switched off — `label` says which.
 */
export type IntegrationToolState = "attention" | "not_connected" | "connected" | "not_in_use";

/**
 * One tool's roll-up, decided in the engine (`integration.Rollup`) rather than
 * on the client: which surface's word wins and when a ready phase still needs
 * a person are rules, and two copies of a rule drift.
 */
export interface IntegrationTool {
  /** The tool: a key of `INTEGRATION_TOOLS`. */
  key: string;
  /** Its surface keys, configured or not, in the engine's order. */
  surfaces: string[];
  state: IntegrationToolState;
  /** The state in a reader's words — a phase's label, or the roll-up's own. */
  label: string;
  /** One sentence saying why, about `surface`. Empty when nothing is owed. */
  reason: string;
  /** True where nobody signs in at a connected tool yet, so nothing says that it works. */
  unused: boolean;
  /** The surface the state was taken from; absent when nothing is configured. */
  surface?: string;
}

export interface IntegrationsAnswer {
  integrations: IntegrationRow[];
  /** One roll-up per tool in `INTEGRATION_TOOLS`, whether configured or not. */
  tools?: IntegrationTool[];
  traffic_known: boolean;
  /** Where the ONE window every count covers starts — `inbound`, `skipped`,
   *  `coalesced` and `last_at` alike — which ends when the answer was read:
   *  the 30-day history floor when no delivery lies past the delivery page
   *  (an empty page included: nothing delivered in 30 days is a count, and
   *  the drops and merges of those 30 days are counted beside it), or just
   *  after the oldest delivery a capped page reached. Null only when no event
   *  log could be read. RFC 3339 to the microsecond, as `last_at` is. */
  traffic_since: string | null;
  /** Which nodes the traffic counts were read from — a delivery is stored on
   *  whichever node received it — or null when no store could be read. */
  coverage?: Coverage | null;
}

/**
 * One kind of page at an app that a module connects (`queries.LinkForm`).
 *
 * `address` has a name in braces wherever it varies, each alone between two
 * slashes, and `shown` is how the app's people write such a page, of the same
 * names: `{owner}` and `{name}` are one part of the path each, `{repository}`
 * two or more, or both of those where the address has them; `{number}` is an
 * issue's or a change's, and `{commit}` a commit's whole id. An item of an app
 * that keeps work is `{key}` in both, one part of the path, and a page of one
 * that keeps pages is `{id}`, with `{space}` where its address has the space. A
 * message in a chat is `{message}`, with `{channel}`, in `address` alone.
 */
export interface LinkForm {
  address: string;
  shown: string;
  /** Whether it is a change's to a repository, which a room previews. */
  change: boolean;
}

/** An app that a module connects, as links to it are drawn (`queries.LinkApp`). */
interface LinkApp {
  title: string;
  /** An SVG file, the module's author's; empty where the module's package could not be read. */
  logo: string;
  /** Its pages. The first one written with a sign (`#`, `!`, `@`) is where a reference with it goes. */
  forms: LinkForm[];
}

/**
 * Where one of the company's apps lives in a browser: its base address, a code
 * host's owners, and what a module says of its app. Every reader may ask for
 * these (`link_hosts`), where the `integrations` answer is an administrator's,
 * so it carries no repository, project, team, credential or health.
 *
 * Held against what the engine sends by
 * `internal/api/queries.TestTheLinkHostsAnswerCarriesHostsAndNothingElse`.
 */
export interface LinkHost {
  /** Scheme, host, port and path, with no trailing slash: `https://wiki.example.com/confluence`. */
  url: string;
  /**
   * A code host's organizations or groups, lower case and sorted: the owners
   * a bare `owner/repo` in prose is read as a repository under, and the only
   * owners a reference or an address on the host is linked under, so a host
   * with none links none (`lib/codeHosts.ts`). Absent where the app is no code host.
   */
  owners?: string[];
  /** The app itself, as its module says it. */
  app: LinkApp;
}

/** The app of an installed module that the company connects (`queries.ModuleApp`). */
interface ModuleApp {
  title: string;
  /** An SVG file somebody else wrote: drawn as an image alone (`ModuleLogo`).
   *  Empty where the serving node could not read it. */
  logo: string;
}

/** The `link_hosts` answer. */
export interface LinkHostsAnswer {
  hosts: LinkHost[];
  /** Every connected module's app, with links or without, by the word it goes
   *  by: its name, or its product's. The atlas's vendors are these words. */
  apps: Readonly<Record<string, ModuleApp>>;
}
