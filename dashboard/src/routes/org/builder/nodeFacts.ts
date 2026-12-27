/**
 * What the node editor and the builder's dialogs read about one node, beyond
 * its own authored fields.
 *
 * READ, NEVER DERIVED. A seat's manager, the units it leads by inheritance
 * and its effective home are the ENGINE's answers, and they come from the
 * derivation the last check returned, placed on nodes through the path index
 * of the document that check sent (`model/document.placeDerivation`, the one
 * placing every reader shares). A node the last check has not described (one
 * added since) has no answer here, and the screens say so rather than guess.
 * What a card also shows is read where the card reads it, so a card and the
 * dialog it opens can never name a seat two ways: a seat's handle is the one
 * its node carries (`model/draft.handleOf`), and the seat a reported handle
 * names and the settings that name a seat come from `chartModel.ts`.
 *
 * ONLY A CHECK OF THE DRAFT AS IT STANDS. A check still out, or one that
 * answered for an older draft, describes a company the operator has since
 * changed: a unit added since is missing from it, a lead changed since is the
 * old one. Read through it, a dialog states the old answer as the
 * consequence of the next change. So nothing here answers from a check of
 * another generation, which is the line the Builder's own context holds
 * (`BuilderApi.derived`), and a screen and the operation it records agree on
 * what is known.
 *
 * A few small rules ARE restated, each because a screen has to say something
 * the engine does not report, and each marked at its definition: the order
 * the company's providers are tried in and the one an unpinned seat runs on
 * (`config.Providers.ProviderOrder`, `agent/phase.Registry.Chain`), which
 * integration block counts as connected, what makes a value a whole reference
 * (`envref.Whole`), the unit `mcp_env` a seat receives (`org.inheritMCPEnv`)
 * and the servers a provisioning vendor enrols a seat by, and what a
 * placement block means (`config.RolePlacement`). None of them decides
 * anything the engine validates.
 *
 * NAMES, NEVER VALUES. Every credential-adjacent helper here returns the
 * names a document uses (a tool server, a variable, a `${NAME}` reference),
 * because no screen renders a credential and a reference is the name of a
 * sealed entry rather than one.
 */

import type {
  AgentRow,
  CompanyDocument,
  ConfigRole,
  ConfigUnit,
  DerivedSeat,
  DerivedUnit,
  OrgProjection,
  ExecutorEntry,
} from "~/protocol/index.ts";
import type { ModuleRow } from "~/contract/modules.ts";
import { wholeReferenceName } from "~/lib/references.ts";
import { activityOf, type SeatBadge } from "~/lib/seats.ts";
import { lookOf, type AgentAvatar } from "~/lib/avatar.ts";
import { kindOf } from "./model/operations.ts";
import { keyOfHandle } from "./chartModel.ts";
import { placeDerivation, type CheckedDocument, type PlacedDerivation } from "./model/document.ts";
import { COMPANY_KEY, isMintedKey, type NodeKey } from "./model/keys.ts";
import {
  allSeats,
  allUnits,
  handleOf,
  identitiesOf,
  locate,
  type Draft,
  type DraftSeat,
  type DraftUnit,
} from "./model/draft.ts";
import { handleProblem, unitKeyProblem } from "./model/identity.ts";
import { getPath, isRecord } from "./model/json.ts";
import { checkedDocument, type BuilderState } from "./model/reducer.ts";

// ---------------------------------------------------------------------------
// The engine's derivation, placed on nodes
// ---------------------------------------------------------------------------

/** What a check of the draft as it stands described, placed on the draft's nodes. */
export interface CurrentCheck extends CheckedDocument, PlacedDerivation {}

/** The last check, when it answered for this very draft with a derivation; see the module doc. */
export function currentCheck(state: BuilderState): CurrentCheck | undefined {
  const checked = checkedDocument(state.check);
  if (!checked || state.check.generation !== state.generation) return undefined;
  return { ...checked, ...placeDerivation(checked.sent.index, checked.derived) };
}

/** The current check's derivation of a seat, when that check described it. */
export function derivedSeatOf(state: BuilderState, key: NodeKey): DerivedSeat | undefined {
  return key === COMPANY_KEY ? undefined : currentCheck(state)?.seatByKey.get(key);
}

/** The current check's derivation of a unit, when that check described it. */
export function derivedUnitOf(state: BuilderState, key: NodeKey): DerivedUnit | undefined {
  return key === COMPANY_KEY ? undefined : currentCheck(state)?.unitByKey.get(key);
}

/**
 * The name to show for a handle the engine reported: the seat's name as the
 * draft now has it, else the name the check reported, else the handle.
 */
export function nameOfHandle(state: BuilderState, handle: string): string {
  const key = keyOfHandle(state, handle);
  const found = key === undefined ? undefined : locate(state.draft, key);
  if (found?.kind === "seat") return found.node.data.name;
  const reported = state.check.derived?.seats?.find((s) => s.handle === handle);
  return reported?.name ?? handle;
}

/**
 * The unit a seat is a direct member of, as the current check reported it:
 * the unit it sits in, or the one a root seat's `unit:` reference places it
 * in. `undefined` at the top level, and while no current check describes the
 * seat.
 */
export function homeUnitOf(state: BuilderState, key: NodeKey): DraftUnit | undefined {
  const check = currentCheck(state);
  const path = check?.seatByKey.get(key)?.unit_path;
  if (check === undefined || path === undefined || path === "") return undefined;
  const unit = check.sent.index.byPath.get(path);
  const found = unit === undefined ? undefined : locate(state.draft, unit);
  return found?.kind === "unit" ? found.node : undefined;
}

/**
 * How each seat of the draft is offered where a person picks one, by handle:
 * its name, and its handle beside the name where another seat shares it.
 * A pick is written as the handle, so two seats called "Engineer" have to read
 * apart in the list they are picked from.
 */
export function seatLabels(draft: Draft): Map<string, string> {
  const seats = [...allSeats(draft)].map(({ seat }) => seat);
  const count = new Map<string, number>();
  for (const seat of seats) count.set(seat.data.name, (count.get(seat.data.name) ?? 0) + 1);
  return new Map(
    seats.map((seat) => {
      const handle = handleOf(seat);
      const name = seat.data.name || handle;
      return [handle, (count.get(seat.data.name) ?? 0) > 1 ? `${name} (@${handle})` : name];
    }),
  );
}

/** Each seat of the draft by handle, as its face is drawn beside its name in a picker. */
export function seatFaces(
  draft: Draft,
  served: (handle: string) => AgentAvatar | null | undefined,
): Map<string, Pick<SeatBadge, "name" | "kind" | "avatar">> {
  return new Map(
    [...allSeats(draft)].map(({ seat }) => {
      const handle = handleOf(seat);
      const kind = kindOf(seat.data);
      const avatar = kind === "agent" ? lookOf(seat.data.avatar, served(handle)) : null;
      return [handle, { name: seat.data.name || handle, kind, avatar }];
    }),
  );
}

/** Every handle and unit key the org push says the running company holds. */
export function companyIdentities(org: OrgProjection | null): Set<string> {
  const out = new Set<string>();
  for (const seat of org?.derived?.seats ?? []) out.add(seat.handle);
  for (const unit of org?.derived?.units ?? []) out.add(unit.id);
  out.delete("");
  return out;
}

/**
 * Every handle and unit key a node this draft creates must avoid: the draft's
 * and the saved company's — a removed node's included, since its memory and
 * mailbox still answer to it — and `company`'s, the running company's
 * (`BuilderApi.identities`). The last is how a lead's draft of one unit
 * avoids the rest of the company, which it does not hold and the engine
 * counts all the same: offered a handle another team's seat answers to, the
 * lead learned of it only as a refusal at the company's top level.
 */
export function takenIdentities(state: BuilderState, company: ReadonlySet<string>): Set<string> {
  return new Set([...identitiesOf(state.draft), ...identitiesOf(state.baseDraft), ...company]);
}

/**
 * Why `value` cannot be the identity of a node this draft created, or `null`
 * when it can: the engine's grammar, and every identity in `taken`
 * ([takenIdentities]) except `self`, the node's own.
 */
export function identityProblemOf(
  taken: ReadonlySet<string>,
  kind: "seat" | "unit",
  value: string,
  self: string,
): string | null {
  const others = new Set(taken);
  others.delete(self);
  return kind === "seat" ? handleProblem(value, others) : unitKeyProblem(value, others);
}

/** The units whose DECLARED lead names this seat's handle, in the document's order. */
export function unitsLedBy(draft: Draft, handle: string): DraftUnit[] {
  return [...allUnits(draft)].map(({ unit }) => unit).filter((unit) => unit.data.lead === handle);
}

// ---------------------------------------------------------------------------
// Integrations
// ---------------------------------------------------------------------------

/** The tools a seat or unit field depends on, as the company document names their blocks. */
export type Tool =
  | "github"
  | "slack"
  | "gitlab"
  | "jira"
  | "confluence"
  | "datadog"
  | "atlassian"
  | "cloudflare"
  | "expo"
  | "digitalocean"
  | "scaleway"
  | "aws"
  | "google_cloud"
  | "ssh"
  | "google_analytics"
  | "admob"
  | "adsense"
  | "google_ads"
  | "search_console"
  | "google_play";

/** How each tool is named on screen. */
export const TOOL_NAMES: Readonly<Record<Tool, string>> = {
  github: "GitHub",
  slack: "Slack",
  gitlab: "GitLab",
  jira: "Jira",
  confluence: "Confluence",
  datadog: "Datadog",
  atlassian: "Atlassian",
  cloudflare: "Cloudflare",
  expo: "Expo",
  digitalocean: "DigitalOcean",
  scaleway: "Scaleway",
  aws: "AWS",
  google_cloud: "Google Cloud",
  ssh: "SSH",
  google_analytics: "Google Analytics",
  admob: "AdMob",
  adsense: "AdSense",
  google_ads: "Google Ads",
  search_console: "Search Console",
  google_play: "Google Play",
};

/**
 * Whether the company has connected a tool: its `integrations.<tool>` block
 * is present.
 *
 * PRESENCE, NOT `enabled`, which is the reading the builder's operations use
 * too (`model/seatSettings.ts` writes a setting only into a block that is there
 * and never creates one). A block with `enabled` off is still the company's
 * settings for that tool, and a seat's field under it is what applies when the
 * tool is switched on. A field for a tool with no
 * block at all would read as a working setting and do nothing, so the editor
 * says the tool is not connected instead of offering it.
 */
export function isConnected(company: CompanyDocument, tool: Tool): boolean {
  return isRecord(getPath(company, ["integrations", tool]));
}

/**
 * The backend a company's tracker or knowledge base runs on, derived as the
 * engine derives it (`config.Company.TrackerBackendFor` and
 * `KnowledgeBackendFor`): the backend the document names, else the vendor
 * whose block is connected, else the engine's own.
 *
 * NOT `isConnected`: a seat's or a unit's `project` and `space` are
 * vendor-neutral, so they mean something on Worklet and Doclet (the
 * defaults, which need no block at all), and only a company that runs NONE
 * has nothing for them to name.
 */
export function backendFor(company: CompanyDocument, axis: "tracker" | "knowledge"): string {
  const named = getPath(company, [axis, "backend"]);
  if (typeof named === "string" && named !== "") return named;
  if (axis === "tracker") return isConnected(company, "jira") ? "jira" : "worklet";
  return isConnected(company, "confluence") ? "confluence" : "doclet";
}

/**
 * Whether a seat's code access means anything here: the company runs Gitlet
 * (`code.backend: gitlet`), which caps what the chart grants a seat by it. Nothing else
 * reads the tier. GitHub registers a seat's app with the seat's own
 * `integrations.github.permissions`, which GitHub's Agents tab on the
 * Integrations screen sets, so on a company without Gitlet a tier would read
 * as the app's permissions and do nothing (the engine warns as much, and
 * refuses nothing).
 */
export function readsCodeAccess(company: CompanyDocument): boolean {
  return getPath(company, ["code", "backend"]) === "gitlet";
}

/** Whether GitLab provisioning is connected: what makes each agent's account. */
export function hasGitLabProvisioning(company: CompanyDocument): boolean {
  return isRecord(getPath(company, ["integrations", "gitlab", "provisioning"]));
}

/** GitLab's own roles, by the number a seat's `access_level` holds (`config.GitLabRoles`). */
export const GITLAB_ROLES: Readonly<Record<number, string>> = {
  10: "Guest",
  15: "Planner",
  20: "Reporter",
  30: "Developer",
  40: "Maintainer",
  50: "Owner",
};

/**
 * What an agent may do at GitLab, from its own `integrations.gitlab`. There is
 * no company default: an agent that is not on has no access, whatever role its
 * block keeps for when it is turned on.
 */
export function gitLabAccess(data: ConfigRole): string {
  const block = getPath(data, ["integrations", "gitlab"]);
  if (!isRecord(block) || block.enabled !== true) return "No access";
  const { access_level: level, member_role_id: custom } = block;
  if (typeof level === "number" && level !== 0) return GITLAB_ROLES[level] ?? `Role ${level}`;
  if (typeof custom === "number" && custom !== 0) return `Custom role ${custom}`;
  return "On, with no role chosen";
}

// ---------------------------------------------------------------------------
// Models
// ---------------------------------------------------------------------------

/**
 * The keys of `providers.llm`, in the order seats resolve them.
 *
 * RESTATES `config.Providers.ProviderOrder`: the declared `llm_order` first,
 * keeping only keys the map has and each once, then every other key sorted.
 * The model picker offers the keys in the order the engine would fall back
 * through them, which is the order an operator reads a chain in.
 */
export function providerOrder(company: CompanyDocument): string[] {
  const llm = getPath(company, ["providers", "llm"]);
  if (!isRecord(llm)) return [];
  const keys = Object.keys(llm);
  const declared = getPath(company, ["providers", "llm_order"]);
  const out: string[] = [];
  for (const key of Array.isArray(declared) ? declared : []) {
    if (typeof key === "string" && keys.includes(key) && !out.includes(key)) out.push(key);
  }
  const rest = keys.filter((key) => !out.includes(key)).sort();
  return [...out, ...rest];
}

/**
 * The provider a seat that names no model runs on, or `undefined` when the
 * company has none.
 *
 * RESTATES the last two levels of `agent/phase.Registry.Chain`: a provider
 * keyed `default`, else the first provider in the company's order.
 */
export function unpinnedProvider(company: CompanyDocument): string | undefined {
  const order = providerOrder(company);
  return order.includes("default") ? "default" : order[0];
}

/** The per-phase model fields a seat may carry beside `llm`, as the document names them. */
export const PHASE_MODEL_FIELDS = ["llm_review", "llm_intake"] as const;

// ---------------------------------------------------------------------------
// Placement
// ---------------------------------------------------------------------------

/**
 * Which nodes may run a seat, as the configuration document says it: a node
 * it is pinned to, and labels a node must carry, every one of them
 * (`config.RolePlacement`). A block that names neither constrains nothing.
 */
export function placementSummary(placement: Readonly<Record<string, unknown>>): string {
  const node = typeof placement.node === "string" ? placement.node.trim() : "";
  const labels = isRecord(placement.labels)
    ? Object.entries(placement.labels).map(([key, value]) => `${key}=${String(value)}`)
    : [];
  if (node !== "" && labels.length > 0) {
    return `Pinned to node ${node}, which must be labelled ${labels.join(", ")}`;
  }
  if (node !== "") return `Pinned to node ${node}`;
  if (labels.length > 0) return `Nodes labelled ${labels.join(", ")}`;
  return "Any node that runs seats";
}

// ---------------------------------------------------------------------------
// Names a document uses for credentials
// ---------------------------------------------------------------------------

/**
 * Every secret store entry a value refers to by a whole `${NAME}`, sorted and
 * each once. Masked literals and partial references are not names and are
 * never returned: they are credentials, or parts of one.
 */
export function referenceNames(value: unknown): string[] {
  const out = new Set<string>();
  const walk = (v: unknown) => {
    if (typeof v === "string") {
      const name = wholeReferenceName(v);
      if (name !== undefined) out.add(name);
    } else if (Array.isArray(v)) v.forEach(walk);
    else if (isRecord(v)) Object.values(v).forEach(walk);
  };
  walk(value);
  return [...out].sort();
}

/** A unit's or seat's tool credentials, as server names and the variable names under each. */
export function toolCredentialNames(
  data: ConfigRole | ConfigUnit,
): { server: string; variables: string[] }[] {
  const env = data.mcp_env;
  if (!isRecord(env)) return [];
  return Object.entries(env).map(([server, vars]) => ({
    server,
    variables: isRecord(vars) ? Object.keys(vars) : [],
  }));
}

/**
 * The tool servers a seat holds credentials for, by name: its own `mcp_env`
 * and its home unit's, which the engine layers under every direct member
 * (`org.inheritMCPEnv`).
 */
export function toolServersOf(seat: ConfigRole, home: DraftUnit | undefined): Set<string> {
  return new Set(
    [...toolCredentialNames(seat), ...(home ? toolCredentialNames(home.data) : [])].map(
      (entry) => entry.server,
    ),
  );
}

/**
 * The seat blocks each provisioning vendor keeps an account for, by their key
 * under `roles[].integrations` (`config.SeatAccessLanes`): GitLab's, Datadog's,
 * Expo's, AWS's and Google Cloud's own, and Atlassian's two products over its
 * one account. A seat is enrolled with a vendor by having one of them on. Its
 * `mcp_env` says nothing about it: the engine seals each account's credential
 * under a name of its own and refuses one written there for a managed
 * integration.
 */
const VENDOR_LANES = {
  gitlab: ["gitlab"],
  datadog: ["datadog"],
  atlassian: ["jira", "confluence"],
  expo: ["expo"],
  aws: ["aws"],
  google_cloud: ["google_cloud"],
} as const;

/**
 * What exists at the vendors for a seat, by name, never by value: its own
 * GitHub App and Slack app, the GitLab, Datadog, Atlassian and
 * Google Cloud accounts it is enrolled for, and its Expo robot. Each stays when
 * the seat is deleted or stops being an agent, until somebody decommissions it.
 *
 * NOTHING FOR A SEAT THIS DRAFT CREATED: it was never saved, so no engine
 * made anything for it anywhere. And an account is named only where the seat
 * is enrolled for it (see [VENDOR_LANES]) and the company provisions it,
 * because the engine creates accounts for those seats only; naming one for
 * every seat of a company that connected the tool sends somebody to
 * decommission an account that does not exist.
 *
 * NOTHING FOR CLOUDFLARE: a seat's token is all it has there, and the engine
 * deletes it once the seat is off or gone, so nothing is left to decommission.
 *
 * AN EXPO ROBOT STAYS until a person deletes it at Expo: Crewlet drops the
 * seat's token at once, but only a person can delete a robot there, or keep
 * it, so it is named wherever the seat is enrolled at a connected Expo.
 *
 * NOTHING FOR DIGITALOCEAN: a seat's token is all it has there, and Crewlet
 * revokes it itself once the seat is off or gone, so nothing is left to
 * decommission.
 *
 * NOTHING FOR SCALEWAY: a seat's IAM application, policy and API key are all it
 * has there, and the engine deletes them once the seat is off or gone.
 *
 * AWS'S IAM ROLE STAYS: the engine denies it everything when the seat goes,
 * and deletes it only when somebody removes it on the Agents tab.
 *
 * GOOGLE CLOUD'S SERVICE ACCOUNT STAYS: the engine disables it when the seat
 * goes, and deletes it only when somebody removes it on the Agents tab.
 *
 * NOTHING FOR SSH: a seat holds only certificates the engine signs for minutes,
 * and nothing is made on a server for it, so nothing is left to decommission.
 */
export function vendorIdentities(state: BuilderState, seat: DraftSeat): string[] {
  if (isMintedKey(seat.key)) return [];
  const company = state.draft.company;
  const enrolled = (vendor: keyof typeof VENDOR_LANES) =>
    VENDOR_LANES[vendor].some(
      (lane) => getPath(seat.data, ["integrations", lane, "enabled"]) === true,
    );
  const out: string[] = [];
  const github = getPath(seat.data, ["integrations", "github"]);
  if (isRecord(github) && typeof github.app_slug === "string" && github.app_slug !== "") {
    out.push(`the GitHub App ${github.app_slug}`);
  }
  if (isRecord(getPath(seat.data, ["integrations", "slack"]))) out.push("its Slack app");
  if (hasGitLabProvisioning(company) && enrolled("gitlab")) {
    out.push("its GitLab service account");
  }
  if (
    isRecord(getPath(company, ["integrations", "datadog", "provisioning"])) &&
    enrolled("datadog")
  ) {
    out.push("its Datadog service account");
  }
  if (isConnected(company, "atlassian") && enrolled("atlassian")) out.push("its Atlassian account");
  if (isConnected(company, "expo") && enrolled("expo")) out.push("its Expo robot");
  if (isConnected(company, "aws") && enrolled("aws")) out.push("its AWS IAM role");
  if (isConnected(company, "google_cloud") && enrolled("google_cloud")) {
    out.push("its Google Cloud service account");
  }
  return out;
}

/** What a seat has at the installed modules it is on at. */
export interface ModuleAccounts {
  /** What a person made there, and so only a person deletes. */
  left: string[];
  /** Where a program made the account and turns it off with the seat. */
  turnedOff: string[];
}

/**
 * A seat's accounts at installed modules, the built-in apps' being
 * [vendorIdentities]'s. `installed` is undefined where the list of modules was
 * not read, and an account is then named with nothing claimed: a module whose
 * agents use the company's own credential gives them none.
 */
export function moduleAccounts(
  state: BuilderState,
  seat: DraftSeat,
  installed: readonly Pick<ModuleRow, "name" | "title" | "asks">[] | undefined,
): ModuleAccounts {
  const out: ModuleAccounts = { left: [], turnedOff: [] };
  for (const { name, module } of moduleConnections(state.draft.company)) {
    if (getPath(seat.data, ["integrations", name, "enabled"]) !== true) continue;
    const row = installed?.find((m) => m.name === module);
    const where = row ? (name === module ? row.title : `${row.title} (${name})`) : name;
    if (!row) out.left.push(`its account at ${where}, if it has one`);
    else if (row.asks.accounts) out.turnedOff.push(where);
    else if (row.asks.secrets.some((s) => s.agents)) out.left.push(`its account at ${where}`);
  }
  return out;
}

/** The company's connections to installed modules, each naming its own or bearing its name. */
export function moduleConnections(company: CompanyDocument): { name: string; module: string }[] {
  const modules = getPath(company, ["modules"]);
  if (!isRecord(modules)) return [];
  return Object.entries(company.integrations ?? {}).flatMap(([name, block]) => {
    const named = getPath(block, ["module"]);
    const module = typeof named === "string" && named !== "" ? named : name;
    return Object.hasOwn(modules, module) ? [{ name, module }] : [];
  });
}

// ---------------------------------------------------------------------------
// Live state
// ---------------------------------------------------------------------------

/**
 * Whether the seat with this handle has work in flight: a turn running, or
 * its executor in its box, which that turn waits on.
 */
export function isWorking(
  handle: string | undefined,
  agents: readonly AgentRow[],
  executors: readonly ExecutorEntry[],
): boolean {
  if (handle === undefined) return false;
  if (executors.some((run) => run.agent_handle === handle)) return true;
  const agent = agents.find((row) => row.handle === handle);
  if (!agent) return false;
  const state = activityOf(agent);
  return state === "working" || state === "needs";
}

/** The sentence every dialog says about a seat with work in flight. */
export function workingNote(name: string): string {
  return `${name} is working now. The change applies to its next turn.`;
}
