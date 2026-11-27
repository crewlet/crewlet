/**
 * A seat's browser, as the engine decides and words its state
 * (`internal/browser`, `internal/browser/screen` and `internal/browser/boxhelper`).
 *
 * Each is a COPY of something the engine owns, held to it by the gate its row
 * names (`internal/clientsource/contract.go`). What each value is called is
 * behaviour, and lives in `routes/live/browser/words.ts`.
 */

/**
 * The version of a seat's browser's state this build reads —
 * `screen.StatusVersion`: an answer of a newer one is refused, as an answer
 * holding a value off one of these lists is (`protocol/browserAnswer.ts`).
 * HELD BY
 * `internal/browser/screen.TestTheDashboardReadsABrowsersStateAtTheEnginesVersion`.
 */
export const BROWSER_STATUS_VERSION = 1;

/**
 * What a person is told of a seat's browser — `screen.ViewOutcomes`, each
 * decided where it is known: by the run's record, by whether the seat's holder
 * answers, or by the hub there. HELD BY
 * `internal/browser/screen.TestTheDashboardKnowsEveryBrowserOutcome`.
 */
export const BROWSER_VIEW_OUTCOMES = [
  "ready",
  "launching",
  "not_running",
  "no_browser",
  "withheld",
  "live_view_unavailable",
  "box_paused",
  "owner_silent",
  "helper_silent",
] as const;

/**
 * What a box's browser is doing, as its state says — `browser.RunStates`.
 * HELD BY `internal/browser.TestTheDashboardKnowsEveryWithheldReasonCauseAndState`.
 */
export const BROWSER_RUN_STATES = ["running", "restarting", "crashed_out"] as const;

/**
 * Whether a box's supervisor answers its relay, as the relay checks in —
 * `browser.SupervisorPresences`: a ready browser whose supervisor is absent is
 * still `ready`, its check-in saying so. HELD BY
 * `internal/browser.TestTheDashboardKnowsEveryPresenceOfABoxsSupervisor`.
 */
export const BROWSER_SUPERVISOR_PRESENCES = ["answering", "absent"] as const;

/**
 * What a box's ensure answered of its job's browser, as the launch recorded it
 * — `browser.EnsureVerdicts`: the executor row's word and the answer's
 * `browser.state`. HELD BY
 * `internal/browser.TestTheDashboardKnowsEveryVerdictBuildAndSandboxOfABrowser`,
 * as are the two lists below.
 */
export const BROWSER_ENSURE_VERDICTS = ["ready", "withheld"] as const;

/**
 * What a ready browser's box knows of the Chromium it chose —
 * `browser.ChromiumBuilds`: the build the pinned Playwright expects, or another.
 */
export const BROWSER_CHROMIUM_BUILDS = ["expected", "untested"] as const;

/** A ready browser's Chromium sandbox — `browser.ChromiumSandboxes`: required, or waived. */
export const BROWSER_CHROMIUM_SANDBOXES = ["required", "waived"] as const;

/**
 * Why a launch withheld its job's browser — `browser.EnsureReasons`, the box's
 * in the order ensure checks them, then the engine's. HELD BY
 * `internal/browser.TestTheDashboardKnowsEveryWithheldReasonCauseAndState`.
 */
export const BROWSER_WITHHELD_REASONS = [
  "node_missing",
  "node_too_old",
  "folder_unusable",
  "playwright_missing",
  "chromium_missing",
  "chromium_sandbox_unavailable",
  "chromium_start_failed",
  "supervisor_failed",
  "cell_not_container",
  "web_denied",
  "bridge_deferred",
  "host_network",
  "helper_unwritten",
  "ensure_timeout",
  "ensure_unreadable",
] as const;

/**
 * What a launch could tell of a reason's cause — every reason's
 * `browser.EnsureReason.Causes`, each once. HELD BY
 * `internal/browser.TestTheDashboardKnowsEveryWithheldReasonCauseAndState`.
 */
export const BROWSER_WITHHELD_CAUSES = [
  "not_on_path",
  "below_floor",
  "not_directory",
  "not_owned",
  "mode",
  "path_too_long",
  "no_space",
  "unwritable",
  "digest_mismatch",
  "npm_missing",
  "npm_too_old",
  "registry_unreachable",
  "registry_refused",
  "integrity_mismatch",
  "timeout",
  "install_failed",
  "not_found",
  "root",
  "seccomp",
  "userns",
  "apparmor",
  "launcher",
  "unknown",
  "libraries",
  "profile_held",
  "exited",
  "another_kernel",
  "loopback",
  "gateway",
  "host_alias",
  "rootless_gateway",
  "proxy",
  "unchecked",
  "refused",
  "failed",
  "no_line",
  "bad_line",
] as const;

/** The oldest Node.js major a box's browser runs on — `boxhelper.MinNodeMajor`. */
export const BROWSER_MIN_NODE_MAJOR = 22;

/** The oldest npm major a box's browser is installed with — `boxhelper.MinNPMMajor`. */
export const BROWSER_MIN_NPM_MAJOR = 10;

/**
 * How long ensure is given to ready a box's browser, in ms —
 * `boxhelper.EnsureTimeout`, in whole seconds. The three figures are HELD BY
 * `internal/browser/boxhelper.TestTheDashboardWordsAWithheldBrowserAtTheHelpersFigures`.
 */
export const BROWSER_ENSURE_TIMEOUT_MS = 120_000;
