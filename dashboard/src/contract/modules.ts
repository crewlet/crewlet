/**
 * The modules a company installed and what the catalog offers, as `/modules`
 * answers them: `GET /modules`, `GET /modules/catalog` and what it has of one
 * module under `/modules/catalog/{name}`, and an offer, which
 * `POST /modules/look` and `POST /modules` answer alike.
 *
 * EXACTLY WHAT THE ENGINE SENDS, held in both directions by
 * `TestThePageReadsWhatTheRoutesSend` in `internal/api/modulesapi`.
 */

import type { VendorTextPart } from "./vendortext.ts";

/** Where the Integrations page lists a module (`module.Categories`). */
export type ModuleCategory =
  | "chat"
  | "work"
  | "docs"
  | "code"
  | "alerts"
  | "cloud"
  | "mobile"
  | "design"
  | "support"
  | "sales"
  | "payments"
  | "analytics"
  | "advertising"
  | "ad_revenue"
  | "other";

/** One credential a person hands over. */
interface ModuleSecret {
  name: string;
  label: string;
  /** One for each agent, and false for one of the company's. */
  agents: boolean;
  /** One that can be left out, by itself or with another answer of the form. */
  optional: boolean;
}

/** The account each person of the company has at the app, which their seat then says. */
export interface ModulePeople {
  label: string;
  /** How a person finds theirs. */
  hint: VendorTextPart[];
  /** What agents write to name a person, `{id}` the account. Empty for no way to. */
  mention: string;
}

/** The account at the app that is billed for what agents ask to spend, which the company caps. */
export interface ModuleSpend {
  /** What the app calls one. */
  label: string;
  /** Where a person finds it. */
  hint: VendorTextPart[];
  /** One nobody has. */
  example: string;
  /** What to know of how the app spends, empty for nothing. */
  note: string;
}

/** One thing that wakes agents: what happened, and what else each reads with it. */
interface ModuleEvent {
  did: string;
  told: string[];
  /** Tells two versions of an event apart. Never shown. */
  wakes: string[];
}

/** Which of a tool's calls an administrator allows first (`asks.Askings`): none, those its program says, or each. */
type ModuleAsking = "" | "some" | "each";

/**
 * A part of the engine a module answers for (`asks.AllJobs`): `chat` is the company's chat,
 * for one that chooses it, and `chat_thread` what was said in a thread there, as its program tells an agent;
 * `code_host` is the company's code, and `code_files` its files that say what runs where, for
 * the atlas; `tracker` is where the company keeps its work, for one that chooses it, and
 * `knowledge` its pages.
 */
export type ModuleJob =
  "chat" | "chat_thread" | "code_host" | "code_files" | "tracker" | "knowledge";

/** One tool an agent gets. */
export interface ModuleTool {
  name: string;
  about: string;
  writes: boolean;
  asks: ModuleAsking;
  /** What a person calls the least level that has it, empty where every agent does. */
  from: string;
}

/** One thing a plan's step or an agent's watch may look at. */
interface ModuleCheck {
  name: string;
  about: string;
  /** The sentence a reading is told in, empty for the engine's own. */
  said: string;
}

/** One listing a module puts on the company's atlas. */
interface ModuleAtlasPart {
  name: string;
  label: string;
  /** The vendor whose the entries are said to be, by its word on the atlas. */
  as: string;
}

/** One of the app's permissions an agent can be given. */
interface ModulePermission {
  name: string;
  label: string;
}

/** A text the module writes for a person to run or paste at the app, by the setting it answers. */
interface ModuleRun {
  name: string;
  label: string;
  /** One to paste, such as a public key, and false for a script. */
  text: boolean;
}

/** One way a person is sent to the app and back, by what its button says. */
interface ModuleTrip {
  name: string;
  label: string;
}

/** What somebody of the company signs in at the app for. What goes out with it is done as them. */
interface ModuleSignIn {
  label: string;
  hint: VendorTextPart[];
  /** What the app asks them to allow, by its own names. */
  scopes: string[];
  /** It does some of its work where nobody signed in. */
  optional: boolean;
}

/** What a version of a module asks of the company that installs it. */
export interface ModuleAsks {
  hosts: string[];
  /** The hosts of the vendor's pages people are sent to. The engine sends nothing there. */
  links: string[];
  secrets: ModuleSecret[];
  /** What each person is asked for, null for nothing. */
  people: ModulePeople | null;
  box: string[];
  /** The hosts that git in an agent's box signs in to with the agent's own credential. */
  git: string[];
  events: ModuleEvent[];
  tools: ModuleTool[];
  checks: ModuleCheck[];
  atlas: ModuleAtlasPart[];
  /** The kinds of name on the atlas it says are the company's own. */
  owns: string[];
  servers: string[];
  /** It brings a program, which runs on the company's nodes and sends to its hosts. */
  program: boolean;
  /** The program makes each agent an account of its own there, changes it and takes it away. */
  accounts: boolean;
  /**
   * An agent gets one only once somebody gives it one, and works with the company's until then.
   * Without `accounts`, in an update, each that nobody chose for moves to the company's.
   */
  accounts_chosen: boolean;
  /** What each agent can be given there, one by one. */
  permissions: ModulePermission[];
  /** What an agent signs in with is ended there once it is turned off or gets another. */
  ends: boolean;
  /** What a person runs or pastes there with their own rights, to set the app up. */
  runs: ModuleRun[];
  /** What a person is sent there for, to approve what an agent then works with. */
  trips: ModuleTrip[];
  /** What somebody signs in there for, null where nobody does. */
  sign_in: ModuleSignIn | null;
  /** What agents may ask to spend there, null for nothing. */
  spend: ModuleSpend | null;
  /** What the engine takes its word on. */
  jobs: ModuleJob[];
  products: ModuleProduct[];
}

/**
 * One product of a module, connected by itself where the module is, and what it asks for
 * then. In what is new of an update it is one the version before had not, or what one asks
 * for beyond that.
 */
interface ModuleProduct {
  name: string;
  title: string;
  summary: string;
  category: ModuleCategory;
  asks: ModuleAsks;
}

/** One version of a module, and how the settings name it. */
export interface ModuleRow {
  name: string;
  title: string;
  summary: string;
  category: ModuleCategory;
  /** Empty for one added as a file. */
  source: string;
  version: string;
  digest: string;
  asks: ModuleAsks;
  /** What it is connected as. It can't be removed while it has one. */
  connections: string[];
  /** An SVG file, its author's: shown as an image, never put into the page. */
  logo: string;
  /** Markdown. */
  readme: string;
  licence: string;
}

export interface ModulesAnswer {
  modules: ModuleRow[];
}

/** A tool, a check or an event whose words an update changes. */
export interface ModuleRewording {
  of: string;
  was: string[];
  now: string[];
}

/** A module that was looked up or handed over, and what installing it would ask for. */
export interface ModuleOffer {
  module: ModuleRow;
  /** Who the catalog says made it: empty where it isn't listed, null where the node can't read that. */
  publisher: string | null;
  /** The version installed under the same name. */
  installed: ModuleRow | null;
  /** What it asks for that `installed` does not; everything where none is. */
  new: ModuleAsks;
  reworded: ModuleRewording[];
  /** Answers to its form this version doesn't take, which leave with the change. */
  stale: ModuleAnswer[];
  /** What it is the first to need. It doesn't work until somebody fills them in. */
  needed: ModuleAnswer[];
}

/** One answer to a module's form, given for a connection to it. */
export interface ModuleAnswer {
  connection: string;
  /** The handle of the agent whose answer it is, empty for the company's own. */
  agent: string;
  /** Empty for the connection's spending caps, which stand under its `spend`. */
  setting: string;
  label: string;
}

/** One version in the catalog. */
interface CatalogVersion {
  version: string;
  source: string;
  digest: string;
  published: string;
  format: number;
}

/** One product of a module in the catalog. */
interface CatalogProduct {
  name: string;
  title: string;
  summary: string;
  category: ModuleCategory;
}

/** One module in the catalog: what it is found and told apart by. */
export interface CatalogModule {
  name: string;
  title: string;
  summary: string;
  category: ModuleCategory;
  publisher: string;
  /** What comes with `newest`. */
  products: CatalogProduct[];
  /** The digest of its logo, which `/modules/catalog/{name}/logo` answers. */
  logo: string;
  /** The newest version this engine runs, null where every one needs a newer engine. */
  newest: CatalogVersion | null;
}

/** What the page of one module in the catalog shows: all that the list has of it, and the rest. */
export interface CatalogModulePage extends CatalogModule {
  /** Markdown. */
  readme: string;
  licence: string;
  /** What `newest` asks for, null where there is none. */
  asks: ModuleAsks | null;
}

export interface CatalogLogo {
  /** Which logo this is, by what is in it. */
  digest: string;
  /** An SVG file, its author's: shown as an image, never put into the page. */
  logo: string;
}

export interface CatalogAnswer {
  /** The node reads no list. */
  off: boolean;
  /** Why there is no list, or why the one shown is not the newest. */
  problem: string;
  read_at: string | null;
  modules: CatalogModule[];
}
