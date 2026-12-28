/**
 * The `/setup` wire, held to the engine's Go types by
 * `internal/api/setupapi.TestTheSetupFormReadsWhatTheSetupWireSends`.
 */

import type { ModuleCategory } from "./modules.ts";
import type { VendorTextPart } from "./vendortext.ts";

/** What sort of value a requirement holds (`setup.Kinds`); a toggle is a JSON boolean. */
export type SetupRequirementKind =
  | "secret"
  | "url"
  | "id"
  | "choice"
  | "text"
  | "handle"
  | "email"
  | "toggle"
  | "add_identity"
  | "consent"
  | "redirect";

/** One step to connect the app, its UI names marked and its page linked. */
export interface SetupStep {
  /** The step in a few words, and where it is taken ("Crewlet", or the app's console or shell); both or neither. */
  title?: string;
  where?: string;
  text: VendorTextPart[];
  /** Permissions, roles or scopes to grant there, in the app's own words. */
  grants?: string[];
  /** What the person sees once the step worked. */
  result?: VendorTextPart[];
  /** What people hit at this step, each with its fix. */
  trouble?: SetupTrouble[];
  /** The field the step produces a value for. */
  /** The step's id in its guide, for good. */
  id: string;
  yields?: string;
  /** The form's fields the step is answered with, each a step of a setup plan. */
  asks?: string[];
  /** A step the setup works without. */
  optional?: boolean;
  /** Taken once for each agent, on its own row or block; a setup plan reads it from the agents. */
  per_agent?: boolean;
  /** The integration this step connects first. */
  needs?: string;
  /** Whether `needs` is connected: on, with nothing it requires outstanding. */
  connected?: boolean;
  /** Whether the company is past this step; the first step not done is the one it is on. */
  done: boolean;
}

/** One way a step goes wrong: what the person sees, and the fix. */
export interface SetupTrouble {
  sign: VendorTextPart[];
  fix: VendorTextPart[];
}

/** The one risk an app's credential carries, said once per form. */
export interface SetupCaution {
  title: string;
  body: string;
}

/** An identity a person adds at the vendor; `seat` names the agent when `level` is "seat". */
interface SetupIdentityStep {
  email: string;
  role: { id: string; name: string };
  where: VendorTextPart[];
  level: "company" | "seat";
  seat?: string;
  /** Whether the engine saw the identity hold the role. */
  state: "present" | "missing" | "unknown";
}

/** A `redirect` step's address: the engine's sign-in callback, "" with no public address, and the setting it is built on. */
interface SetupRedirectStep {
  url: string;
  key: string;
}

/** One input an integration needs; every word the form draws comes from here. */
/** A block or key a person copies to the app, as the engine drew it. */
export interface SetupPublicView {
  text: string;
  language: string;
  drawn_from?: string[];
  live?: boolean;
}

export interface SetupRequirement {
  field: string;
  label: string;
  kind: SetupRequirementKind;
  config_path: string;
  secret_name?: string;
  /** Kept for one agent alone and named nowhere in the document, so it takes the value itself and no `${VAR}`. */
  sealed_only?: boolean;
  /** Whether the app cannot work without it, where it is asked. */
  required: boolean;
  /** Asked only while another field of the form holds one of these values. */
  asked_when?: { field: string; in: string[] };
  /** A field that establishes the connection: these lead the form. */
  connect?: boolean;
  /** One value across every surface of the tool, asked once (Atlassian's account). */
  shared?: boolean;
  /** The form it is asked in where a tool has more than one: "sign_in" is the Google sign-in client. */
  group?: string;
  /** A suggestion the form offers where the company has no value, never stored by itself. */
  default?: string;
  /** What a non-credential `${VAR}` here reads as, for the links built from it. */
  resolved_value?: string;
  /** The app can check a typed value, a key or not, without storing it, so the form offers Test. */
  checkable?: boolean;
  /** When the app proves a credential no Test can check ahead. */
  check_note?: string;
  /** The other fields one check of this credential is made with. */
  check_with?: string[];
  mintable?: boolean;
  /** A mintable value Crewlet makes as soon as the form opens, so its block shows before any save. */
  mint_first?: boolean;
  /**
   * The engine's rendering of a minted value's public half, to copy to the app,
   * and the fields whose answers it is drawn from. A `live` one is redrawn from
   * what is typed in those fields (`POST /setup/integrations/{kind}/draw`).
   */
  public?: SetupPublicView;
  /** The field whose block, run at the app, prints this value: needed to finish, never to save. */
  printed_by?: string;
  /** An `add_identity` step: the email to add at the vendor, at which role and where. */
  identity?: SetupIdentityStep;
  /** A `redirect` step: the address to register at the vendor. */
  redirect?: SetupRedirectStep;
  /** Written from its default without being asked. */
  hidden?: boolean;
  /** The one line under the field, under fifteen words; a link waits for each `{field}` in its address. */
  hint?: VendorTextPart[];
  /** What a person may want once about the field, behind its disclosure. */
  more?: VendorTextPart[];
  /** `with` is what else choosing one settles: words that say `{field.name}` say it. */
  choices?: { value: string; label: string; hint?: string; with?: Record<string, string> }[];
  format?: string;
  /** The one form a value has to take at the app; absent is a token. */
  shape?: string;
  /** A value that spans lines (a PEM key, a list): a box that keeps line breaks. */
  multiline?: boolean;
  /** A value as the vendor writes one, for an empty box. */
  example?: string;
  /** The file types such a value comes in, for a file picker. */
  accept?: string;
  /** The reconcile finding this input clears; the server's join, not read here. */
  blocks?: string;
  /** What the document holds here, for everything that is not a credential. */
  value?: string;
  /** The document names something here: a literal or a `${VAR}`. */
  present: boolean;
  /** Null for a field the document leaves empty. */
  resolved?: boolean | null;
  seat?: string;
}

/** One app's setup: its requirements and the words its form says around them. */
/** One step of an SSH server's latest Test connection. */
interface SetupSSHTestStep {
  id: string;
  ok: boolean;
  detail: string;
}

/** An SSH server's latest Test connection with the current authority. */
interface SetupSSHTest {
  host: string;
  /** The authority's SHA-256 fingerprint. */
  authority: string;
  at: string;
  by: string;
  by_kind: string;
  operator_id?: string;
  ok: boolean;
  steps: SetupSSHTestStep[];
}

/**
 * One registered SSH server, its keys as fingerprints and as the lines it pins,
 * which an edit sends back whole with its allowlist.
 */
export interface SetupSSHServer {
  id: string;
  address: string;
  port: number;
  fingerprints: string[];
  host_keys: string[];
  users: { read: string; operate?: string };
  description?: string;
  containers?: boolean;
  /** The commands the read user may run, where they replace the default list. */
  read_allowlist?: string[];
  /** Whether the engine itself reads the server for the atlas. Off when absent. */
  inventory?: boolean;
  /** Every agent naming it, on or off: it is not removed while one does. */
  granted_to: string[];
  last_test?: SetupSSHTest;
}

/**
 * One host key a server presented to a scan (`ssh.ScannedKey`): its line, its
 * type and fingerprint, and why it cannot be pinned where it cannot.
 */
export interface SetupSSHScannedKey {
  line: string;
  type: string;
  fingerprint_sha256: string;
  problem?: string;
}

/** One command of the atlas's inventory, as the server's gate takes it. */
interface SetupSSHInventoryCommand {
  command: string;
  /** Run only on a server whose read user may list containers. */
  containers: boolean;
}

/** The SSH integration's servers and the authority lines servers trust. */
interface SetupSSHServers {
  /** The revision the servers were read from: an edit's `if_match`. */
  revision_id: string;
  ca_public_key?: string;
  next_ca_public_key?: string;
  /** The lines a rotation retired, newest last. */
  retired_ca_public_keys: string[];
  setup_version: number;
  /** The closed set the engine runs on a server that opts in to the atlas's inventory. */
  inventory_commands: SetupSSHInventoryCommand[];
  hosts: SetupSSHServer[];
}

/** The module a connection is to, and what is left to do at its app once it is made. */
interface SetupModule {
  /** Its name under `modules`; more connections than one may be to it. */
  name: string;
  /** Which of its products the connection is to, and the connection that one rests on. */
  product?: string;
  base?: string;
  version: string;
  title: string;
  category: ModuleCategory;
  /** What a person does at the app once connected, the address its events arrive at among it. */
  announce?: SetupStep[];
  kept?: SetupKept[];
}

/** A value the engine keeps for a connection that nobody typed. */
export interface SetupKept {
  label: string;
  /** The engine made it, for a person to paste at the app. */
  made: boolean;
  /** Absent for a secret, which `secret_name` names. */
  value?: string;
  secret_name: string;
  present: boolean;
}

/** What a person is told of one agent at a connected module, beside its form. */
interface SetupSeatModule {
  /** What to do at the app before the agent's form is filled in. */
  steps?: SetupStep[];
  /** What to do there once the agent is on, the address its own events arrive at among it. */
  announce?: SetupStep[];
  kept?: SetupKept[];
}

export interface SetupToolState {
  key: string;
  configured: boolean;
  enabled: boolean;
  requirements: SetupRequirement[];
  /** The SSH integration's servers, on its own answer alone. */
  ssh?: SetupSSHServers;
  /** What connecting does; Atlassian's organization says it for Jira and Confluence. */
  summary?: string;
  /** What to do at the app, in order. */
  prepare?: SetupStep[];
  caution?: SetupCaution;
  /** The connection itself needs nothing more; an agent's own step is `agents_waiting`'s. Not a health claim. */
  satisfied: boolean;
  /** The agents with a step of their own left before they can act here, by handle. */
  agents_waiting: string[];
  /** Every box the dialog draws is answered, the seats' included. */
  form_complete: boolean;
  inbound_path?: string;
  public_url?: string;
  can_provision?: boolean;
  /** An agent acts here only through its own app, so one turned on without it is waiting (Slack, GitHub). */
  seats_required?: boolean;
  /** What a person clicks at the app to delete one agent's app. */
  manage_path?: string;
  /** What the document declares in this surface's place, a Crewlet service or a connection, so its block cannot be written beside it. */
  held_by?: "doclet" | "worklet" | (string & {});
  /** What a person calls it. */
  held_by_title?: string;
  /** What this surface would be to the company, whose place that is. */
  held_as?: "tracker" | "knowledge";
  needs_operator?: SetupRequirement | null;
  /** The installed module this is a connection to; absent for what this build has itself. */
  module?: SetupModule;
  /** Per-agent setup, for an app whose credentials live on the seat. */
  seats?: SetupSeatState[];
}

/** What one agent still needs before it can act as itself. */
export interface SetupSeatState {
  handle: string;
  name?: string;
  requirements: SetupRequirement[];
  /** Something is written down for this seat, working or not. */
  present?: boolean;
  /** The seat is meant to be covered, whether or not it holds anything yet. */
  enrolled?: boolean;
  satisfied: boolean;
  inbound_path?: string;
  public_url?: string;
  /** The variables this seat's own credentials live in: names, never values. */
  secrets?: string[];
  /** The app definition this agent's app is created from, ready to paste. */
  manifest?: string;
  /** Why there is no manifest, where there could have been one. */
  manifest_note?: string;
  detail?: string;
  /** What is outstanding, a closed set widened for a newer node's step. */
  step?: "create_app" | "install_app" | (string & {});
  action_url?: string;
  /** Where a person deletes what the engine cannot (a GitHub App registration). */
  manage_url?: string;
  /** Its part of a connection to an installed module; absent for what this build has itself. */
  module?: SetupSeatModule;
}

/** What a Test of a typed credential found (`setup.VerifyOutcomes`). */
export type VerifyOutcome = "works" | "refused" | "unreachable" | "unchecked";

/** One thing a Test read: a term and its value. */
export interface SetupVerdictFact {
  label: string;
  value: string;
  /** The value is an ID (a key, a team), drawn in the mono face. */
  identifier?: boolean;
}

/** One risk or problem a Test found, with what to do. A failed Test may leave the title to its summary. */
export interface SetupVerdictWarning {
  title?: string;
  action: string;
}

/** A Test's answer: one sentence beside the control, the facts it read and the warnings it raises. */
export interface SetupVerdict {
  outcome: VerifyOutcome;
  summary: string;
  facts?: SetupVerdictFact[];
  warnings?: SetupVerdictWarning[];
  /** The step a refused check stopped at, by its id; the steps after it did not run. */
  failed_at?: string;
  /** What each step that ran found, by its id. */
  steps?: SetupVerdictStep[];
}

/** What one step of a check found: why it failed or what it read, and the vendor's answers in a machine's line. */
export interface SetupVerdictStep {
  id: string;
  said?: string;
  detail?: string;
}

/** A consent sign-in (`POST /setup/integrations/{kind}/consent`, `GET /setup/consent-sign-ins/{id}`). */
export interface SetupConsentSignIn {
  id: string;
  kind: string;
  status: "pending" | "completing" | "approved" | "failed";
  detail?: string;
  started_at: string;
  expires_at: string;
  /** Where the browser goes to consent: on the start's answer alone. */
  authorize_url?: string;
}

/** A consent grant given up with its integration's block, on a forced disconnect's answer (`oauth`). */
export interface SetupConsentRevocation {
  /** What Google was asked: `shared` where revoking would have ended another product's sign-in. */
  revocation: "revoked" | "not_offered" | "failed" | "shared";
  said: string;
}
