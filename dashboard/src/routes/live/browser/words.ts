/**
 * What a seat's browser is called on a run's box card: its state, why a launch
 * withheld it, and what its box claims of it.
 *
 * `Record`s over the contract's lists, so a value the engine adds is a type
 * error here rather than a state drawn with no words. Every word states the
 * engine's rule and what to change, as the docs' table of withheld browsers
 * does (docs/concepts/code-sandbox.md, "When a browser is withheld"), and names
 * a figure only where the contract carries a copy the engine holds.
 */

import {
  BROWSER_ENSURE_TIMEOUT_MS,
  BROWSER_MIN_NODE_MAJOR,
  BROWSER_MIN_NPM_MAJOR,
  type BROWSER_CHROMIUM_BUILDS,
  type BROWSER_CHROMIUM_SANDBOXES,
  type BROWSER_RUN_STATES,
  type BROWSER_SUPERVISOR_PRESENCES,
  type BROWSER_VIEW_OUTCOMES,
  type BROWSER_WITHHELD_CAUSES,
  type BROWSER_WITHHELD_REASONS,
} from "~/contract/browser.ts";
import { fmtSetting } from "~/lib/format.ts";

export type BrowserOutcome = (typeof BROWSER_VIEW_OUTCOMES)[number];
export type BrowserRunState = (typeof BROWSER_RUN_STATES)[number];
export type SupervisorPresence = (typeof BROWSER_SUPERVISOR_PRESENCES)[number];
export type WithheldReason = (typeof BROWSER_WITHHELD_REASONS)[number];
export type WithheldCause = (typeof BROWSER_WITHHELD_CAUSES)[number];
export type ChromiumBuild = (typeof BROWSER_CHROMIUM_BUILDS)[number];
export type ChromiumSandbox = (typeof BROWSER_CHROMIUM_SANDBOXES)[number];

/**
 * The row's word for each outcome, as a person reading the run is told it.
 * `box_paused`'s says kept, not paused: the record keeps the box from its
 * collection's claim, which reads the box before it pauses it.
 * `owner_silent`'s is for an answer naming no node: nothing holds the seat, or
 * its lease could not be read, so no node was asked. A holder that was asked
 * and did not answer is named ([silentHolderWords]).
 */
export const OUTCOME_WORDS: Record<BrowserOutcome, string> = {
  ready: "Ready",
  launching: "Starting with its job",
  not_running: "Not running",
  no_browser: "None",
  withheld: "Withheld",
  live_view_unavailable: "Ready, with no live view",
  box_paused: "Kept with its box",
  owner_silent: "No node is answering for the seat right now",
  helper_silent: "Not heard from its box",
};

/** `owner_silent` from the node holding the seat, which was asked and did not answer. */
export function silentHolderWords(node: string): string {
  return `No answer from ${node}, which holds the seat`;
}

/**
 * What the row says after its own word for an answer this build cannot read
 * (`readableAnswer`): a value or version a newer build sends, which this
 * version of the dashboard has no words for.
 */
export const UNREADABLE_ANSWER = "This version of the dashboard cannot say more: reload the page.";

/**
 * Whether a ready browser's supervisor answers its box's relay, said beside
 * its outcome only where it does not: the outcome stays `ready`, since the
 * relay checks in, but nothing in the box keeps the browser running, so it is
 * said in place of what the browser is doing.
 */
export const PRESENCE_WORDS: Record<SupervisorPresence, string> = {
  answering: "",
  absent: "its supervisor not answering",
};

/** What a ready browser is doing, beside its outcome, where it is not running. */
export const RUN_STATE_WORDS: Record<BrowserRunState, string> = {
  running: "",
  restarting: "starting again after a crash",
  crashed_out: "crashed until the box's next launch",
};

const node = `Node.js ${BROWSER_MIN_NODE_MAJOR} or newer`;

/**
 * Why a launch withheld its job's browser, as one clause that states the rule:
 * lower case and with no full stop, so it reads after "This box cannot run the
 * agent's browser:".
 */
export const REASON_CLAUSES: Record<WithheldReason, string> = {
  node_missing: `a browser needs ${node} on the box's login path, which has none`,
  node_too_old: `a browser needs ${node}, and the box's is older`,
  folder_unusable: "a browser needs its folder in the box's home kept to the box's own user",
  playwright_missing:
    "a browser needs the Playwright release this Crewlet locks installed in the box",
  chromium_missing: "a browser needs a Chromium in the box's image",
  chromium_sandbox_unavailable:
    "a browser runs inside Chromium's own sandbox unless its cell waives it",
  chromium_start_failed: "a browser needs a Chromium that starts in the box",
  supervisor_failed: "a browser needs its supervisor running in the box",
  cell_not_container: "a browser runs only in a container or kubernetes box",
  web_denied: "a browser runs only on an entry that lets its harness reach the web",
  bridge_deferred:
    "a browser runs only where its tools leave the seat's own tools in its harness's view",
  host_network: "a browser runs only in a box that cannot reach the engine's own host",
  helper_unwritten: "a browser needs the engine's helper written into the box",
  ensure_timeout: `a browser must be ready within ${fmtSetting(BROWSER_ENSURE_TIMEOUT_MS / 1000)} of its launch`,
  ensure_unreadable: "a browser must say it is ready in a line the engine reads",
};

/**
 * What to change for each cause, as a sentence, where the person reading the
 * run can act on it; "" where the reason's clause says all there is, or where
 * nothing is theirs to change. `host_network`'s are all "": its clause states
 * the rule, and the docs' table names each cause.
 */
export const CAUSE_WORDS: Record<WithheldCause, string> = {
  not_on_path: "",
  below_floor: "",
  not_directory:
    "Leave ~/.crewlet/browser-box to the engine: no setup step or image file under it.",
  not_owned: "Run the box as one user from its first launch on.",
  mode: "Give the boxes a filesystem that keeps file modes.",
  path_too_long: "",
  no_space: "A write in the box found the disk full: free room for its home and its npm cache.",
  unwritable:
    "A write in the box was refused: make its home and its npm cache writable by the user it runs as.",
  digest_mismatch: "",
  npm_missing: "Install the npm that Node.js bundles.",
  npm_too_old: `Install npm ${BROWSER_MIN_NPM_MAJOR} or newer.`,
  registry_unreachable:
    "Let the box reach the npm registry, name a mirror it reaches, or give its image the npm cache.",
  registry_refused: "Give the mirror the locked release, or the box its token.",
  integrity_mismatch:
    "The mirror or the image's npm cache holds other bytes for the locked release: fix the mirror, or rebuild the cache.",
  timeout: "It ran out of time.",
  install_failed: "Run npm ci of the lock in the image to read npm's own error.",
  not_found: "",
  root: "The box runs as root, where Chromium's sandbox does not run: use a rootful runtime, or waive the sandbox.",
  seccomp:
    "A seccomp filter refuses the sandbox: give the box Playwright's seccomp profile, or waive the sandbox.",
  userns: "User namespaces are off on the host: turn them on, or waive the sandbox.",
  apparmor:
    "Ubuntu's AppArmor restriction refuses the sandbox: lift it on the host, or waive the sandbox.",
  launcher:
    "The Chromium found drops its own sandbox: install the build the lock's installer installs.",
  unknown: "Start the image's Chromium by hand to read why.",
  libraries: "A library Chromium needs is missing from the image.",
  profile_held: "",
  exited: "It ended before it was ready.",
  another_kernel: "",
  loopback: "",
  gateway: "",
  host_alias: "",
  rootless_gateway: "",
  proxy: "",
  unchecked: "",
  refused: "Leave ~/.crewlet/browser-box to the engine.",
  failed: "",
  no_line: "",
  bad_line: "",
};

/**
 * What a ready browser's box claims of its Chromium's build, said as the box's:
 * "" for the build this Crewlet's Playwright expects, which claims nothing.
 */
export const BUILD_CLAIMS: Record<ChromiumBuild, string> = {
  expected: "",
  untested: "a build this Crewlet has not tested",
};

/** What it claims of Chromium's own sandbox: "" where the sandbox is required. */
export const SANDBOX_CLAIMS: Record<ChromiumSandbox, string> = {
  required: "",
  waived: "its own sandbox waived",
};

/**
 * What it claims of a Chromium older than the build this Crewlet's Playwright
 * expects (`browser.Outdated`): a flag of the launch's record, not a value of
 * a list, so the one claim no table holds.
 */
export const OUTDATED_CLAIM = "older than the build this Crewlet's Playwright expects";

/** A Chromium named by its version, as its box reported it. */
export function chromiumWords(version: string): string {
  return `Chromium ${version}`;
}
