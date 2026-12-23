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

/**
 * The most a point an event names may be, in CSS pixels, as a frame's device
 * size and top offset are bounded — `browser.MaxDeviceSize`: a batch holding a
 * point past it is refused whole. HELD BY
 * `internal/browser.TestTheDashboardMapsAPointWithinTheEnginesBound`.
 */
export const BROWSER_MAX_DEVICE_SIZE = 8_192;

/**
 * How many batches of a person's input one job's browser takes a second, and
 * how many beside them at once — `browser.BatchRate`, `browser.BatchBurst`:
 * the outbox paces every try of a batch to them, so the job's bucket never
 * refuses it `too_fast`. HELD BY
 * `internal/browser.TestTheDashboardBatchesInputWithinTheEnginesBounds`, as
 * are the bounds below.
 */
export const BROWSER_BATCH_RATE = 20;
export const BROWSER_BATCH_BURST = 4;

/** The most events one batch holds — `browser.MaxBatchEvents`. */
export const BROWSER_BATCH_MAX_EVENTS = 64;

/** The most a batch's body holds, in bytes of its UTF-8 — `browser.MaxBatchBytes`. */
export const BROWSER_BATCH_MAX_BYTES = 16_384;

/**
 * The most one text event holds, in characters counted as code points —
 * `browser.MaxTextChars`: the most a person pastes at once.
 */
export const BROWSER_TEXT_MAX_CHARS = 2_000;

/** The most a wheel event scrolls each way, in CSS pixels — `browser.MaxWheelDelta`. */
export const BROWSER_WHEEL_MAX = 10_000;

/**
 * The most latency samples one batch carries — `browser.MaxLatencySamples`: a
 * batch of more, or holding one past the bound below, is refused whole.
 */
export const BROWSER_LATENCY_MAX_SAMPLES = 16;

/** The longest a sample says a batch took to show, in ms — `browser.MaxLatencyMS`. */
export const BROWSER_LATENCY_MAX_MS = 60_000;

/**
 * Why a box refuses one event of a batch, as its `200` names it —
 * `browser.RefusalReasons()`. HELD BY
 * `internal/browser.TestTheDashboardReadsEveryAnswerToABatch`, as are the
 * letters and the results below.
 */
export const BROWSER_INPUT_REFUSALS = [
  "dialog_open",
  "tab_changed",
  "frame_unknown",
  "out_of_view",
  "sensitive_field",
  "unknown_field",
  "keys_only",
  "no_selection",
  "picker_hidden",
  "no_dialog",
  "no_select",
  "option_unknown",
  "no_tab",
  "nav_failed",
  "page_crashed",
  "boot_changed",
  "not_held",
  "no_answer",
  "page_unresponsive",
  "undeclared",
] as const;

/**
 * The letters an `unknown_field` refusal's id begins with, digits after it, by
 * what the person's word on it lets their text into: `f`, a field the box could
 * not read; `p`, a document, whose own key listeners get it as keys; `d`, a
 * prompt, as its answer — the ids `browser.CheckBatch` takes of a
 * `confirm_field`.
 */
export const BROWSER_ASK_LETTERS = ["f", "p", "d"] as const;

/**
 * What became of a batch the box read — `browser.BatchResults()`: applied
 * whole, or refused at one event, which a `200` says; or given up, which is
 * answered `409 out_of_order`.
 */
export const BROWSER_BATCH_RESULTS = ["applied", "refused", "out_of_order"] as const;

/**
 * What each event of a batch is — `browser.EventKinds()`: the union a batch's
 * events are typed by (`protocol/types.ts`) has a kind for each and no other.
 * HELD BY `internal/browser.TestTheDashboardBuildsEveryEventAsTheBoxReadsIt`,
 * as are the lists and the bound below.
 */
export const BROWSER_INPUT_EVENT_KINDS = [
  "mouse",
  "wheel",
  "key",
  "text",
  "tab",
  "nav",
  "dialog",
  "select",
  "confirm_field",
  "copy",
  "release",
] as const;

/** What a mouse event does — `browser.MouseActions()`. */
export const BROWSER_MOUSE_ACTIONS = ["move", "down", "up", "click"] as const;

/** The button a mouse event presses or lets go — `browser.MouseButtons()`. */
export const BROWSER_MOUSE_BUTTONS = ["left", "middle", "right"] as const;

/** The most clicks one press counts, a triple click's — `browser.MaxClicks`. */
export const BROWSER_MAX_CLICKS = 3;

/** What a key event does with its key — `browser.KeyActions()`. */
export const BROWSER_KEY_ACTIONS = ["down", "up", "press"] as const;

/**
 * The keys a key event names, those that type no text — `browser.NamedKeys()`:
 * the capture sends a key the person presses by its name only where it is one
 * of these.
 */
export const BROWSER_NAMED_KEYS = [
  "Enter",
  "Tab",
  "Backspace",
  "Delete",
  "Escape",
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
  "Home",
  "End",
  "PageUp",
  "PageDown",
  "Insert",
  "F1",
  "F2",
  "F3",
  "F4",
  "F5",
  "F6",
  "F7",
  "F8",
  "F9",
  "F10",
  "F11",
  "F12",
  "Shift",
  "Control",
  "Alt",
  "Meta",
  "ContextMenu",
] as const;

/**
 * A key that types a character, by its place on a US layout (a letter's, a
 * digit's, punctuation's, Space or a keypad operator's), which a key event
 * names only under Alt, Control or Meta — `browser.KeyCodes()`: a shortcut's
 * key.
 */
export const BROWSER_KEY_CODES = [
  "KeyA",
  "KeyB",
  "KeyC",
  "KeyD",
  "KeyE",
  "KeyF",
  "KeyG",
  "KeyH",
  "KeyI",
  "KeyJ",
  "KeyK",
  "KeyL",
  "KeyM",
  "KeyN",
  "KeyO",
  "KeyP",
  "KeyQ",
  "KeyR",
  "KeyS",
  "KeyT",
  "KeyU",
  "KeyV",
  "KeyW",
  "KeyX",
  "KeyY",
  "KeyZ",
  "Digit0",
  "Digit1",
  "Digit2",
  "Digit3",
  "Digit4",
  "Digit5",
  "Digit6",
  "Digit7",
  "Digit8",
  "Digit9",
  "Minus",
  "Equal",
  "BracketLeft",
  "BracketRight",
  "Backslash",
  "Semicolon",
  "Quote",
  "Comma",
  "Period",
  "Slash",
  "Backquote",
  "Space",
  "NumpadDivide",
  "NumpadMultiply",
  "NumpadSubtract",
  "NumpadAdd",
] as const;

/**
 * What each key of [BROWSER_KEY_CODES] but a letter's or a digit's types on
 * the box's keyboard (Playwright's US layout), then under Shift where that
 * types another: a page reads a shortcut on the key as that character. The
 * capture sends a shortcut on one of these characters, off the digit row, by
 * the key typing it under the Shift held. The main keys come before the
 * keypad's, which type their characters too.
 */
export const BROWSER_KEY_CHARACTERS = {
  Minus: "-_",
  Equal: "=+",
  BracketLeft: "[{",
  BracketRight: "]}",
  Backslash: "\\|",
  Semicolon: ";:",
  Quote: "'\"",
  Comma: ",<",
  Period: ".>",
  Slash: "/?",
  Backquote: "`~",
  Space: " ",
  NumpadDivide: "/",
  NumpadMultiply: "*",
  NumpadSubtract: "-",
  NumpadAdd: "+",
} as const satisfies Partial<Record<(typeof BROWSER_KEY_CODES)[number], string>>;

/** How a person's committed text came — `browser.TextSources()`. */
export const BROWSER_TEXT_SOURCES = ["typed", "paste", "ime"] as const;

/** The keys held through a pointer, key or text event — `browser.Modifiers()`. */
export const BROWSER_MODIFIERS = ["Alt", "Control", "Meta", "Shift"] as const;

/**
 * The one text a person's typing names a modifier on, and that modifier —
 * `browser.Event`'s Text: a space typed under Shift, which changes no space's
 * text but what a page reads of its key (Shift+Space scrolls up). HELD BY
 * `internal/browser.TestTheDashboardNamesShiftOnTheOneTextTheEngineTakesItOn`.
 */
export const BROWSER_SHIFT_SPACE = { text: " ", source: "typed", modifiers: ["Shift"] } as const;

/** Where a nav event takes the tab in view — `browser.NavActions()`. */
export const BROWSER_NAV_ACTIONS = ["back", "forward", "reload"] as const;

/** How a dialog event answers a page's dialog — `browser.DialogActions()`. */
export const BROWSER_DIALOG_ACTIONS = ["accept", "dismiss"] as const;
