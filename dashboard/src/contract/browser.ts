/**
 * A seat's browser, as the engine decides and words its state and streams its
 * screen (`internal/browser`, `internal/browser/screen`,
 * `internal/browser/boxhelper` and `internal/api/browserapi`).
 *
 * Each is a COPY of something the engine owns, held to it by the gate its row
 * names (`internal/clientsource/contract.go`). What each value is called is
 * behaviour, and lives in `routes/live/browser/words.ts`; how the stream's
 * records are read, in `protocol/browserStream.ts`.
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
 * How a person's control of a seat's browser stands — `control.Phases()`:
 * nobody holding it, a take the box has not yet said it holds the agent off
 * for, or held. HELD BY
 * `internal/browser/control.TestTheDashboardKnowsEveryPhaseOfAPersonsControl`.
 */
export const BROWSER_CONTROL_PHASES = ["free", "taking", "held"] as const;

/**
 * How a person's control of a seat's browser ends — `coord.BrowserControlEnds`:
 * let go, handed back, unrenewed past its lease, unused past its idle limit,
 * the job ending under it, or the person no longer allowed it, as a renewal,
 * hand-back or batch of input found. A renewal or hand-back refused
 * `control_not_held` names one, or none where the caller's session holds no
 * hold of that epoch; and a hold's record on its turn's trace names its own.
 * HELD BY
 * `internal/coord.TestTheDashboardKnowsEveryEndOfAPersonsControl`.
 */
export const BROWSER_CONTROL_ENDS = [
  "released",
  "handed_back",
  "lapsed",
  "idle",
  "job_ended",
  "revoked",
] as const;

/**
 * How long a person's hold on a seat's browser lasts from its take's mark or
 * a renewal, in ms — `coord.BrowserControlTTL`. The control store reads it
 * only while it waits for a take's answer, before any `202`, whose `ttl_ms`
 * every later figure is reckoned from. HELD BY
 * `internal/coord.TestTheDashboardAsksAStalledTakeAgainWithinItsHold`.
 */
export const BROWSER_CONTROL_TTL_MS = 30_000;

/**
 * How long past a person's hold of a seat's browser the engine waits for the
 * box's report of it before it records the hold on its turn's trace with none,
 * in ms — `control.HoldReportWait`: by then the record is on its way, so an
 * open trace asks for its turn again. HELD BY
 * `internal/browser/control.TestTheDashboardAsksForAHoldsRecordOnceItIsDue`.
 */
export const BROWSER_HOLD_REPORT_WAIT_MS = 10_000;

/**
 * What a person says of what they did as they hand a seat's browser back —
 * `browser.HandBackResults()`: they did what they took it for, or could not.
 * The hold's record on its turn's trace says it as they did. HELD BY
 * `internal/browser.TestTheDashboardHandsABrowserBackAsTheEngineReadsIt`, as is
 * the note's bound below.
 */
export const BROWSER_HAND_BACK_RESULTS = ["done", "couldnt"] as const;

/**
 * The most a hand-back's note may hold, in characters counted as code points,
 * once every control character but the line feed is stripped —
 * `browser.MaxNoteChars`: a longer one is refused whole.
 */
export const BROWSER_NOTE_MAX_CHARS = 500;

/**
 * What a hand-back's `200` says became of its note —
 * `browserapi.NoteDeliveries()`: kept for the agent, lost, perhaps kept by an
 * end whose answer was lost, or none left. HELD BY
 * `internal/api/browserapi.TestTheDashboardKnowsWhatBecameOfAHandBacksNote`.
 */
export const BROWSER_NOTE_DELIVERIES = ["delivered", "undelivered", "unknown", "none"] as const;

/**
 * What a dialog a page opened asks — `browser.DialogTypes()`: an alert
 * acknowledged, a confirm accepted or dismissed, a prompt's line of text, or
 * whether to leave the page. HELD BY
 * `internal/browser.TestTheDashboardKnowsEveryTypeOfDialogAPageOpens`.
 */
export const BROWSER_DIALOG_TYPES = ["alert", "confirm", "prompt", "beforeunload"] as const;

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
 * — `browser.EnsureVerdicts`: the executor row's word, the answer's
 * `browser.state`, and the launch's announcement's (`executor_launched`'s),
 * which the trace carries on the launch's span. HELD BY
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

/**
 * The frames stream's media type — `browserapi.StreamType`: sent as `Accept`,
 * and a `200` of any other is not the stream. HELD BY
 * `internal/api/browserapi.TestTheDashboardReadsTheStreamAtTheEnginesBounds`,
 * as are the version and the head's bound below.
 */
export const BROWSER_STREAM_TYPE = "application/vnd.crewlet.browser-stream";

/** The records' shape, a hello's `v` — `browserapi.StreamVersion`: a later one is refused. */
export const BROWSER_STREAM_VERSION = 1;

/**
 * Every record a stream writes — `browserapi.StreamKinds`: a kind not named
 * here is skipped by its length. HELD BY
 * `internal/api/browserapi.TestTheDashboardReadsEveryRecordAndEndTheStreamWrites`,
 * as are the ends.
 */
export const BROWSER_STREAM_KINDS = ["hello", "frame", "view", "keepalive", "end"] as const;

/** How an `end` record says the stream ended — `browserapi.StreamEnds`. */
export const BROWSER_STREAM_ENDS = [
  "not_running",
  "no_browser",
  "refused",
  "draining",
  "failed",
  "superseded",
] as const;

/** The largest record head, in bytes — `browserapi.MaxStreamHeadBytes`. */
export const BROWSER_STREAM_HEAD_MAX_BYTES = 262_144;

/**
 * How long a quiet stream waits before it writes a `keepalive`, in seconds —
 * `browserapi.Keepalive`. HELD BY
 * `internal/api/browserapi.TestTheDashboardCountsAStallFromTheEnginesKeepalive`.
 */
export const BROWSER_STREAM_KEEPALIVE_SECONDS = 15;

/**
 * The largest frame, in bytes — `browser.MaxFrameBytes`: the most a hello may
 * name. HELD BY
 * `internal/browser.TestTheDashboardBoundsAFrameAtTheBoxsViewportAndBytes`, as
 * is the viewport below.
 */
export const BROWSER_MAX_FRAME_BYTES = 524_288;

/**
 * The width of the viewport a box's browser lays its page out at, so of the
 * largest frame — `browser.MaxFrameWidth`.
 */
export const BROWSER_FRAME_MAX_WIDTH = 1280;

/** That viewport's height — `browser.MaxFrameHeight`. */
export const BROWSER_FRAME_MAX_HEIGHT = 800;
