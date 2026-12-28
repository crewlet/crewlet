/**
 * The Dashboard Assistant's protocol, as the engine speaks it
 * (`internal/assistant/wire`).
 *
 * EVERY DECLARATION HERE IS HELD TO ITS GO TWIN, both ways, by the gates in
 * `internal/assistant/wire/client_gate_test.go`: each closed set is the same
 * set, each limit the same number, and each shape carries the same members
 * with the same optionality (a Go field that is `omitempty` is optional here,
 * and every other member is required). A copy that drifts is a failing build
 * on the engine's side until this file follows it.
 *
 * A frame nests its payload under a member named for its kind, so
 * `protocol/assistantWire.ts` narrows a frame by `kind` to exactly one
 * payload. A kind or a card this build does not know is ignored, or drawn as a
 * notice, within one protocol version.
 *
 * A shape only another shape composes is declared without `export`: the gates
 * still read it, and a screen that needs one by name exports it then.
 */

import type { Remedy } from "./remedies.ts";

/** The protocol version every frame and every request carries. */
export const ASSISTANT_PROTOCOL_VERSION = 3;
/** The longest question a turn takes, in characters (Unicode code points). */
export const ASSISTANT_INPUT_MAX_RUNES = 4000;
/**
 * What the engine writes in place of each credential it redacts from words it
 * records, a question's among them, followed by what the credential was and `]`.
 */
export const ASSISTANT_REDACTION_MARKER = "[REDACTED:";
/** The most a turn's page context may encode to, in bytes. */
export const ASSISTANT_PAGE_CONTEXT_MAX_BYTES = 24576;
/** The most resources a page context names. */
export const ASSISTANT_PAGE_CONTEXT_MAX_RESOURCES = 50;
/** The most page actions a page context offers. */
export const ASSISTANT_PAGE_CONTEXT_MAX_ACCEPTS = 32;
/** A screen's name, as the page context names it: `worklet-tasks`. */
export const ASSISTANT_PAGE_SCREEN_PATTERN = "^[a-z][a-z0-9-]{0,63}$";
/**
 * A name the page context keys a value by: a route parameter, a query key, a
 * draft's step, a draft field's path (`colors.primary`).
 */
export const ASSISTANT_PAGE_KEY_PATTERN = "^[a-z][a-z0-9_.]{0,63}$";
/** The longest page title, in characters. */
export const ASSISTANT_PAGE_TITLE_MAX_RUNES = 120;
/** The longest title a person may give a conversation, in characters. */
export const ASSISTANT_TITLE_MAX_RUNES = 60;
/** The longest route parameter or query value, in bytes, and an action's enumerated or constant value. */
export const ASSISTANT_PAGE_VALUE_MAX_BYTES = 512;
/** The longest id the page context names (a resource, its version, a revision, a draft's id), in bytes. */
export const ASSISTANT_PAGE_ID_MAX_BYTES = 200;
/** The most keys the route parameters, or the query, carry. */
export const ASSISTANT_PAGE_MAP_MAX_KEYS = 32;
/** The most fields an open draft's snapshot lists; the rest are counted in its `more`. */
export const ASSISTANT_PAGE_DRAFT_MAX_FIELDS = 40;
/** The longest value a draft field carries, in characters; a longer one is cut and marked `truncated`. */
export const ASSISTANT_PAGE_DRAFT_VALUE_MAX_RUNES = 1000;
/** The longest help a screen gives with its draft, in characters. */
export const ASSISTANT_PAGE_DRAFT_HELP_MAX_RUNES = 600;
/** The longest label a draft field carries, in characters: a page title's bound. */
export const ASSISTANT_PAGE_DRAFT_LABEL_MAX_RUNES = 120;
/** The longest hint a draft field carries, in characters. */
export const ASSISTANT_PAGE_DRAFT_HINT_MAX_RUNES = 200;
/** The longest name a proposed file of a draft's file field carries, in bytes. */
export const ASSISTANT_PAGE_DRAFT_FILE_NAME_MAX_BYTES = 200;
/**
 * A draft field path that names a credential, read by segment: such a field is
 * sent redacted whatever the screen said (`wire.PageDraftSecretPath`).
 */
export const ASSISTANT_PAGE_DRAFT_SECRET_PATH =
  "(^|[._])(password|passphrase|secret|secrets|token|tokens|credential|credentials|(api|private|signing|access|secret)[._]?key)([._]|$)";
/** The most a page context's outline of the screen encodes to, in bytes. */
export const ASSISTANT_PAGE_VIEW_MAX_BYTES = 8192;
/** The most entries the outline lists; past it the outline says `trimmed`. */
export const ASSISTANT_PAGE_VIEW_MAX_NODES = 200;
/** The longest name an outline entry carries, in characters. */
export const ASSISTANT_PAGE_VIEW_NAME_MAX_RUNES = 300;
/** The longest error an outline field carries, in characters. */
export const ASSISTANT_PAGE_VIEW_ERROR_MAX_RUNES = 200;
/**
 * The most one page action's arguments (its `action_args` schema) encode to,
 * in bytes, as the engine encodes them: a page context declaring more is
 * refused, and every question with it.
 */
export const ASSISTANT_ACTION_ARGS_MAX_BYTES = 6144;
/** The most members one object of a page action's arguments declares, by name and by pattern together. */
export const ASSISTANT_ACTION_ARGS_MAX_MEMBERS = 32;
/** The most values one enum of a page action's arguments lists. */
export const ASSISTANT_ACTION_ARGS_MAX_ENUM = 64;
/** The longest description one part of a page action's arguments carries, in characters. */
export const ASSISTANT_ACTION_ARGS_DESCRIPTION_MAX_RUNES = 300;
/** The longest reason an administrator gives for a compliance read. */
export const ASSISTANT_AUDIT_REASON_MAX_RUNES = 500;
/** How often a quiet stream writes a keepalive comment, in seconds. */
export const ASSISTANT_KEEPALIVE_SECONDS = 15;
/** The reserved action the server sends after a write lands. */
export const ASSISTANT_ACTION_CONTEXT_INVALIDATE = "context.invalidate";
/**
 * The longest revision, reason or receipt a page's report of a page action
 * carries, in bytes: each one short line. The engine refuses a report past it,
 * and a refused report is one the turn never hears.
 */
export const ASSISTANT_ACTION_REPORT_LINE_MAX_BYTES = 256;
/** The most sites one plan step's browser scope names: the desktop bridge's own bound. */
export const ASSISTANT_BROWSER_MAX_SITES = 5;
/** The longest page outline a browser report carries, in bytes; the tab cuts a longer page. */
export const ASSISTANT_BROWSER_OUTLINE_MAX_BYTES = 16384;

/** The most tabs the desktop browser holds, and a report lists (`wire.BrowserMaxTabs`). */
export const ASSISTANT_BROWSER_MAX_TABS = 8;

/** The longest site a question's browser context names, in bytes: a DNS name's bound (`wire.BrowserSiteMaxBytes`). */
export const ASSISTANT_BROWSER_SITE_MAX_BYTES = 253;

/** The longest page address a question's browser context carries, in bytes (`wire.BrowserPageURLMaxBytes`). */
export const ASSISTANT_BROWSER_PAGE_URL_MAX_BYTES = 2048;

/** The longest selection a question carries, in bytes (`wire.BrowserSelectionMaxBytes`). */
export const ASSISTANT_BROWSER_SELECTION_MAX_BYTES = 4096;
/** The longest downloaded file name a browser report names, in bytes. */
export const ASSISTANT_BROWSER_FILE_NAME_MAX_BYTES = 255;
/** The most downloaded file names one browser report carries. */
export const ASSISTANT_BROWSER_MAX_FILES = 4;
/** How long a browser call waits for the tab holding its scope to claim it, in milliseconds. */
export const ASSISTANT_BROWSER_CLAIM_WINDOW_MS = 30000;
/** How long a claimed browser read or step may take to be reported, in milliseconds. */
export const ASSISTANT_BROWSER_STEP_WINDOW_MS = 180000;
/** How long a claimed hand-off to the person may take to be reported, in milliseconds. */
export const ASSISTANT_BROWSER_HANDOFF_WINDOW_MS = 900000;
/** What opens a proposal's digest on the wire. */
export const ASSISTANT_DIGEST_PREFIX = "sha256:";

/** The largest file a person attaches. */
export const ASSISTANT_FILE_MAX_BYTES = 5242880;
/** The most files one question carries. */
export const ASSISTANT_ATTACHMENTS_PER_TURN = 4;

/** A frame's kind on the live stream. */
export type AssistantEventKind =
  | "conversation"
  | "page_context"
  | "status"
  | "delta"
  | "step"
  | "card"
  | "action"
  | "done"
  | "error"
  | "snapshot";

/** Where a turn stands. */
type AssistantTurnState =
  | "running"
  | "waiting_for_approval"
  | "completed"
  | "stopped"
  | "failed"
  | "interrupted"
  | "expired"
  | "budget_exhausted"
  | "superseded";

/** The run chip's state while a segment runs. */
type AssistantStatusState = "thinking" | "working" | "waiting_for_approval" | "applying";

/** One tool step's state. */
type AssistantStepState = "running" | "done" | "failed" | "refused" | "stopped" | "waiting";

/** An engine-built card's kind. */
export type AssistantCardKind =
  | "table"
  | "entity"
  | "proposal"
  | "open_in_app"
  | "open_outside"
  | "plan"
  | "error"
  | "notice"
  | "oversize"
  | "brief";

/** Where a proposal stands. */
type AssistantProposalState =
  | "proposed"
  | "approved"
  | "executing"
  | "applying"
  | "applied"
  | "failed"
  | "unknown"
  | "declined"
  | "expired"
  | "stale";

/** What a proposal changes: the company, the screen the person has open, or a call of their desktop browser. */
type AssistantProposalScope = "server" | "page" | "browser";

/** How much care a proposal asks of the person approving it; absent for an ordinary change. */
type AssistantProposalRisk = "destructive";

/** The surface whose outside text a turn read before proposing (`provenance.Sources`). */
export type AssistantTaintSource =
  | "page_body"
  | "page_comment"
  | "work_description"
  | "work_comment"
  | "project_file"
  | "chat_thread"
  | "chat_room"
  | "artifact_file"
  | "artifact_row"
  | "artifact_comment"
  | "change_note"
  | "alert"
  | "notification"
  | "meet_message"
  | "executor"
  | "executor_session"
  | "brand_voice"
  | "api_answer"
  | "page_context"
  | "repo_file"
  | "repo_patch"
  | "repo_commit"
  | "change_description"
  | "change_review"
  | "change_comment"
  | "check_log"
  | "turn_ending"
  | "server_output"
  | "delegated_request"
  | "atlas"
  | "web_page"
  | "browser_page"
  | "browser_hand_back"
  | "module_file"
  | "assistant_instructions"
  | "email"
  | "email_draft";

/** One row of a proposal's change list, in the before and after grammar. */
type AssistantChangeKind = "fact" | "changed" | "added" | "removed" | "text";

/** What happened to one run of words in a text change. */
type AssistantWordOp = "same" | "added" | "removed";

/**
 * How a table card's column, or an entity's fact, is drawn and exported:
 * `label` is a slug from one of the engine's closed sets (a status, a
 * priority, an outcome), drawn in the words the dashboard's screens use.
 */
type AssistantColumnType = "text" | "number" | "tokens" | "duration" | "datetime" | "label";

/** A table column's alignment. */
type AssistantAlign = "start" | "end";

/** A notice card's tone. */
type AssistantNoticeTone = "info" | "warning";

/** A turn-level failure on an error frame. */
export type AssistantErrorCode =
  | "model_unavailable"
  | "model_signed_out"
  | "model_busy"
  | "model_timeout"
  | "turn_timeout"
  | "step_limit"
  | "budget_exhausted"
  | "turn_interrupted"
  | "grant_ended"
  | "internal_error"
  | "access_withdrawn"
  | "brief_invalid";

/** What a page context's resource or selection names. */
type AssistantResourceKind =
  | "task"
  | "project"
  | "seat"
  | "unit"
  | "page"
  | "container"
  | "artifact"
  | "turn"
  | "run"
  | "schedule"
  | "view"
  | "room"
  | "atlas_entry"
  | "web_page";

/**
 * What the person calls the record a screen has open, as the drawer names it
 * ("Brief me on this decision"): an ask in the Inbox is a decision, a seat an
 * agent.
 */
export type AssistantRecordNoun =
  | "decision"
  | "update"
  | "task"
  | "project"
  | "agent"
  | "artifact"
  | "page"
  | "turn"
  | "run"
  | "room";

/** What a question asks for: an answer, or a brief of the page or its open record. */
export type AssistantTurnMode = "ask" | "brief";

/** How loud a brief's row is; danger only where the engine read a fact that says so. */
type AssistantBriefTone = "danger" | "warning";

/** What a brief's action does: open a record's screen, or ask a question. Never a write. */
type AssistantBriefActionKind = "open" | "ask";

/** Why the assistant is not available to the viewer. */
export type AssistantViewerReason =
  "no_model" | "model_problem" | "not_a_person" | "no_permission" | "model_not_ready";

/** Whether a page action asks for the person's approval. */
type AssistantActionConfirm = "approve" | "none" | "read";

/** What the page reports about a page action it was sent. */
type AssistantActionState =
  "applying" | "applied" | "stale" | "blocked" | "invalid" | "no_handler" | "unanswered";

/** A call a browser action makes of the desktop bridge. */
export type AssistantBrowserCall =
  | "browser.read"
  | "browser.act"
  | "browser.handoff"
  | "browser.end"
  | "browser.request"
  | "browser.useTab"
  | "browser.tabs";

/** Why the desktop bridge refused a call: its own codes. */
type AssistantBrowserCode =
  | "unsupported"
  | "invalid"
  | "activation"
  | "denied"
  | "unavailable"
  | "stale"
  | "cancelled"
  | "failed";

/**
 * The bridge codes after which a browser step's scope is over
 * (`wire.BrowserCode.Ends`): the tab ends its scope on these, and on any answer
 * to `browser.end`, where the engine ends the step and offers no browser tool.
 */
export const ASSISTANT_BROWSER_ENDING_CODES = [
  "unavailable",
  "cancelled",
] as const satisfies readonly AssistantBrowserCode[];

/** Who said a message. */
type AssistantMessageRole = "user" | "assistant";

/** Why an open in app card may not be opened. */
type AssistantOpenReason = "not_permitted";

/** One event on a turn's live stream: the head and exactly one payload. */
export interface AssistantFrame {
  v: number;
  conversation_id: string;
  turn_id: string;
  seq: number;
  at: string;
  kind: AssistantEventKind;
  conversation?: AssistantConversationEvent;
  page_context?: AssistantPageContextEvent;
  status?: AssistantStatusEvent;
  delta?: AssistantDeltaEvent;
  step?: AssistantStepEvent;
  card?: AssistantCardEvent;
  action?: AssistantActionEvent;
  done?: AssistantDoneEvent;
  error?: AssistantErrorEvent;
  snapshot?: AssistantSnapshotEvent;
}

/** The first frame of every stream. */
export interface AssistantConversationEvent {
  title: string;
  created_at: string;
  resumed: boolean;
}

/** What the turn was told about the screen. */
export interface AssistantPageContextEvent {
  used: boolean;
  trimmed: boolean;
  page?: AssistantPageChip;
}

/** The page a message was sent with, as its chip shows it. */
interface AssistantPageChip {
  title: string;
  screen: string;
}

/** The run chip's state. */
export interface AssistantStatusEvent {
  state: AssistantStatusState;
  steps_done: number;
}

/** Text appended to one assistant message; `restart` discards what it drew. */
export interface AssistantDeltaEvent {
  message_id: string;
  text: string;
  restart?: boolean;
}

/** One tool step, at its start and at its end. */
export interface AssistantStepEvent {
  step_id: string;
  /** The step's turn: set on every transcript and snapshot step; a live frame's head names it. */
  turn_id?: string;
  index: number;
  tool: string;
  label: string;
  request?: AssistantStepRequest;
  state: AssistantStepState;
  started_at: string;
  duration_ms?: number;
  summary?: string;
  refusal?: AssistantRefusal;
}

/** The ordinary request a step made: its method and route pattern. */
interface AssistantStepRequest {
  method: string;
  route: string;
}

/**
 * A refusal in the engine's own words. `reason` is the deciding rule's own word
 * where the authority table refused: `grants` alone cannot say whether access
 * is the way past it (a stale proof names the access that admitted the person),
 * and the rule can.
 */
interface AssistantRefusal {
  code: string;
  message: string;
  hint?: string;
  reason?: string;
  grants?: string[];
  /** A refusal of what Ask Crewlet's own call named or wrote: something not here, or a form the engine does not take. */
  own_call?: boolean;
}

/** One card, attached to the assistant message it belongs to. */
export interface AssistantCardEvent {
  card_id: string;
  message_id: string;
  card: AssistantCard;
}

/** An instruction for the page. */
export interface AssistantActionEvent {
  action_id: string;
  name: string;
  proposal_id?: string;
  source_revision?: string;
  payload?: unknown;
  confirm?: AssistantActionConfirm;
  invalidate?: AssistantInvalidate;
}

/** A write that landed, so open screens read at or after its position. */
interface AssistantInvalidate {
  domain: string;
  position: string;
}

/** The end of a turn segment. */
export interface AssistantDoneEvent {
  state: AssistantTurnState;
  duration_ms: number;
  steps: number;
  message_id?: string;
  trace_id?: string;
}

/** A turn-level failure the person reads. */
export interface AssistantErrorEvent {
  code: AssistantErrorCode;
  message: string;
  hint?: string;
  retryable: boolean;
  retry_after_seconds?: number;
  /** Where the limit that caused the error is changed (a token budget spent). */
  remedy?: Remedy;
}

/** What a resuming client redraws when the frame log cannot serve it. */
export interface AssistantSnapshotEvent {
  messages: AssistantMessage[];
  steps: AssistantStepEvent[];
  cards: AssistantCardEvent[];
  /** The turn's records passed one frame and some are left out; the transcript holds them all. */
  cut?: boolean;
}

/** One engine-built card: its kind and exactly that kind's body. */
export interface AssistantCard {
  type: AssistantCardKind;
  table?: AssistantTableCard;
  entity?: AssistantEntityCard;
  proposal?: AssistantProposalCard;
  open_in_app?: AssistantOpenInAppCard;
  open_outside?: AssistantOpenOutsideCard;
  plan?: AssistantPlanCard;
  error?: AssistantErrorCard;
  notice?: AssistantNoticeCard;
  oversize?: AssistantOversizeCard;
  brief?: AssistantBriefCard;
}

/** Rows from a read. */
export interface AssistantTableCard {
  title: string;
  window?: string;
  columns: AssistantColumn[];
  rows: (string | number | boolean | null)[][];
  total?: (string | number | boolean | null)[];
  row_count: number;
  truncated: boolean;
  /**
   * The answer says rows lie past the page it read, so `row_count` is a page
   * and never the total: the card's screen shows the rest.
   */
  more?: boolean;
  as_of: string;
  exports?: AssistantExports;
  open?: AssistantLink;
  /** A step the person takes outside Crewlet, at an address the engine built. */
  outside?: AssistantOutside;
}

/** A table card's column. */
interface AssistantColumn {
  key: string;
  label: string;
  type: AssistantColumnType;
  align?: AssistantAlign;
  /** Left out of the drawer to fit it; the downloads and the model keep it. */
  detail?: boolean;
}

/** A table card's download paths. */
interface AssistantExports {
  csv: string;
  xlsx: string;
}

/** A dashboard address the engine built from its own route table. */
interface AssistantLink {
  label: string;
  screen: string;
  href: string;
}

/** A step outside Crewlet at an https address the engine built, opened through the interstitial. */
export interface AssistantOutside {
  label: string;
  url: string;
}

/** One record, or a list of records. */
export interface AssistantEntityCard {
  /** The dashboard object the record is; absent for a generic read's record, which is the API's. */
  kind?: AssistantResourceKind;
  id: string;
  /**
   * The short name the record is written by in prose: a task's key
   * ("GOP-11"), a project's ("GOP"). The answer's first mention of it is the
   * record's chip (`app/assistant/chunk/mentions.ts`); absent for a record
   * with none, a seat included, which the answer names by its name.
   */
  key?: string;
  title: string;
  subtitle?: string;
  facts?: AssistantFact[];
  text?: string;
  items?: AssistantEntityItem[];
  /** How many items the record holds where `items` is only the first of them. */
  items_total?: number;
  /**
   * The answer says items lie past the page it read (a thread's older
   * comments), so `items` is a page and never the whole list: the record's
   * screen shows the rest.
   */
  items_more?: boolean;
  /** What one item and several are called ("policy", "policies"), where the card has a list. */
  items_noun?: AssistantNoun;
  open?: AssistantLink;
  /** A step the person takes outside Crewlet, at an address the engine built. */
  outside?: AssistantOutside;
}

/** What one thing and several are called, in the lower case a count is said with. */
interface AssistantNoun {
  one: string;
  many: string;
}

/** One labelled value on an entity card. */
interface AssistantFact {
  label: string;
  /** The value as the API answered it, in the form its type names. */
  value: string;
  /** How the value is drawn; absent, it is text. */
  type?: AssistantColumnType;
  mono?: boolean;
  /** Kept on the card for the model (a version an update is proposed against), not drawn. */
  detail?: boolean;
}

/** One row of an entity card's list. */
interface AssistantEntityItem {
  /** The dashboard object the item is; absent for none. */
  kind?: AssistantResourceKind;
  id: string;
  label: string;
  fact?: string;
  depth?: number;
  /**
   * What the item carries beyond its label and fact, each a detail the
   * drawer leaves out and the model reads (a comment's question, whom it
   * asks, its options and the recommendation). Absent on an item with none.
   */
  facts?: AssistantFact[];
  open?: AssistantLink;
}

/** A change waiting on the person, rendered from the server's own preview. */
export interface AssistantProposalCard {
  proposal_id: string;
  scope: AssistantProposalScope;
  tool: string;
  title: string;
  target?: string;
  changes: AssistantChange[];
  /** What the change does, above the rows, where the title does not say it: what a destructive change takes away. */
  summary?: AssistantPhrase;
  /** The consequence, under the rows: whether and how the change can be reverted, and who it reaches. */
  note?: AssistantPhrase;
  risk?: AssistantProposalRisk;
  /** The exact request, for an approver who administers the company; absent for everybody else. */
  technical?: AssistantTechnicalRequest;
  /** Who will see the result where visibility changes, one phrase each. */
  audience?: AssistantPhrase[];
  /** A change to the person's own record, which reaches nobody else. */
  own?: boolean;
  /** The surface of the outside text the turn read before proposing; absent for none. */
  taint?: AssistantTaintSource;
  /** Approving asks the person to confirm it is them first. */
  step_up?: boolean;
  digest: string;
  expires_at: string;
  state: AssistantProposalState;
  source_revision?: string;
  page_action?: AssistantPageActionRef;
  approve_label: string;
  receipt?: AssistantReceipt;
  failure?: AssistantFailure;
}

/** A proposal's request as an administrator reads it behind "Technical details". */
interface AssistantTechnicalRequest {
  method: string;
  path: string;
  body?: string;
}

/** The page action a page-scope proposal applies; the screen parses the payload. */
interface AssistantPageActionRef {
  name: string;
  payload: unknown;
}

/** One row of a proposal's change list. */
interface AssistantChange {
  kind: AssistantChangeKind;
  field: string;
  label: string;
  from?: AssistantPhrase;
  to?: AssistantPhrase;
  /** `to` as a list, one entry per item, where the value is a list. */
  items?: AssistantPhrase[];
  /** `from` as a list, likewise. */
  from_items?: AssistantPhrase[];
  words?: AssistantWord[];
  new?: boolean;
  note?: string;
}

/** One run of words in a text change. */
interface AssistantWord {
  op: AssistantWordOp;
  text: string;
}

/** A record a proposal or its receipt names: kind, id, shown name, an artifact's kind, its page. */
export interface AssistantRef {
  kind: AssistantResourceKind;
  id: string;
  name: string;
  artifact_kind?: string;
  open?: AssistantLink;
}

/** One run of a phrase: words, or exactly one record they name. */
export interface AssistantPart {
  text?: string;
  ref?: AssistantRef;
}

/** Words that name records, run by run (`wire.Phrase`). */
type AssistantPhrase = AssistantPart[];

/** What an applied proposal did. */
interface AssistantReceipt {
  summary: AssistantPhrase;
  position?: string;
  /** Where it takes the person who approved it, which their tab opens at once. */
  open?: AssistantLink;
}

/** A proposal that did not apply. */
interface AssistantFailure {
  refusal: AssistantRefusal;
  retryable: boolean;
}

/** A link to a screen or a record, and whether this person may open it. */
/**
 * A page at an integration's vendor, built by the engine from a root the
 * company holds and a path: opened in a new tab, never in place.
 */
export interface AssistantOpenOutsideCard {
  /** The integration's kind, which names the vendor's mark. */
  integration: string;
  /** The shortcut's id; absent for a page composed from a root and a path. */
  place?: string;
  root: string;
  /** The page's path under its root, as built. */
  path?: string;
  /** A shortcut, labelled in the vendor's words; false for a composed page. */
  declared: boolean;
  /** The page in the vendor's words, outermost first. */
  label: string[];
  url: string;
  host: string;
  /** A site the person named for a plan step, with no integration: its one label is its host. */
  site?: boolean;
}

/** How a plan's step is taken. */
type AssistantPlanStepKind =
  "first" | "change" | "hand_off" | "outside" | "crewlet" | "check" | "wait" | "setup";

/**
 * Where a plan's step stands. `in_progress` is the drawer's own; `checking` is
 * the drawer's while a check runs, and the engine's while the thing checked is
 * still in progress at the vendor.
 */
export type AssistantPlanStepState =
  | "done"
  | "next"
  | "waiting"
  | "failed"
  | "optional"
  | "skipped"
  | "set_aside"
  | "not_needed"
  | "in_progress"
  | "checking";

/**
 * What a step's check came to; `pending` is a thing still in progress at the vendor, and `unread`
 * a read that did not happen this time, which keeps the step checking.
 */
type AssistantPlanCheckOutcome =
  "done" | "missing" | "unchecked" | "pending" | "unread" | "attested";

/** Let Ask Crewlet do it (`auto`) or Walk me through it (`guide`): how the person works a plan. */
export type AssistantPlanMode = "auto" | "guide";

/** How a plan sees a step done without the person's word: its own check run again, or a read of what is set up. */
type AssistantPlanWatch = "check" | "read";

/** Where a plan's steps come from: an integration's own setup, or a goal Ask Crewlet composed. */
type AssistantPlanSource = "setup" | "goal";

/** Whose words a goal plan's value to copy is. */
type AssistantPlanCopyOrigin = "person" | "engine" | "assistant";

/**
 * A plan taken one step at a time: an integration's setup, built by the
 * engine, or a goal composed from steps the engine bound. Each step's state is
 * the engine's, redrawn from the plan route.
 */
export interface AssistantPlanCard {
  /** The plan's identity, which every revision keeps. */
  plan_id: string;
  source: AssistantPlanSource;
  setup?: string;
  kind?: string;
  title: string;
  /** What the steps came from ("From Google Play's own setup"). */
  from: string;
  /** 1 for the first card, one more for each revision. */
  revision: number;
  revised?: AssistantPlanRevision;
  open?: AssistantLink;
  steps: AssistantPlanStep[];
  stopped: boolean;
  /** The surface whose words the turn had read before it wrote these steps. */
  taint?: AssistantTaintSource;
  /**
   * How the person chose to work a plan the desktop browser can do; absent
   * until their first press on one of the two ways, which starts the plan.
   */
  mode?: AssistantPlanMode;
  /** The revision the person last chose Let Ask Crewlet do it on; absent before. */
  proceeded?: number;
  /** How many moves the plan has recorded: an answer older than one drawn is not drawn. */
  version?: number;
  /** The agent a setup plan sets the integration up for, the person's goal; absent for none. */
  seat?: AssistantPlanSeat;
  /** What the plan is for and whether it holds now, as the engine reads it. */
  goal?: AssistantPlanGoal;
}

/** One agent's access a setup plan reaches for, bound by the engine. */
interface AssistantPlanSeat {
  handle: string;
  name: string;
  lane: string;
  /** The lane's vendor, by its own name ("Google Play"). */
  lane_name: string;
  /** The level the person's words settle, by id and name; absent where none is settled yet. */
  level?: string;
  level_name?: string;
}

/** A plan's goal as the engine reads it now. */
interface AssistantPlanGoal {
  said: string;
  met: boolean;
  /** What still blocks the goal, in one line; absent once it holds. */
  blocks?: string;
}

/** What one revision of a goal plan changed, and why. */
interface AssistantPlanRevision {
  added?: string[];
  edited?: string[];
  /** Every step taken out since the person chose how to work the plan, this revision's among them. */
  dropped?: AssistantPlanDropped[];
  reason: string;
}

/** A step a revision took out: the revision that did, and why. */
interface AssistantPlanDropped {
  id: string;
  title: string;
  reason: string;
  revision: number;
}

/** A change step's proposal, prepared once the step is next. */
interface AssistantPlanChange {
  tool: string;
  args?: Record<string, unknown>;
  summary: string;
  /** The screen that shows what the change changes. */
  screen?: AssistantLink;
  proposal_id?: string;
  proposal_state?: AssistantProposalState;
}

/** One step of a plan. */
export interface AssistantPlanStep {
  id: string;
  title: string;
  where: string;
  kind: AssistantPlanStepKind;
  state: AssistantPlanStepState;
  text?: string;
  /** What an installed integration's file has done at the step, sentence by sentence. */
  says?: string[];
  field?: string;
  label?: string;
  /** What a setup's change step proposes, never a credential. */
  value?: string;
  value_said?: string;
  outside?: AssistantOpenOutsideCard;
  /** How an outside step is worked in the person's desktop browser. */
  browser?: AssistantPlanBrowser;
  /** How the step's latest browser run ended it, once the engine validated its end. */
  run?: AssistantPlanRun;
  copy?: AssistantPlanCopy[];
  check?: AssistantPlanCheck;
  /** The page in Crewlet the step is taken on. */
  open?: AssistantLink;
  change?: AssistantPlanChange;
  /** How a step no check sees will be verified. */
  verify?: string;
  /** A check step's check, or an outside step's verification, as the engine spells it. */
  check_spec?: Record<string, unknown>;
  /** The integration a setup step sets up. */
  integration?: string;
  /** The revision that added the step. */
  added?: number;
  /** A done step the reopen move makes current again (Do it again). */
  reopenable: boolean;
  /** How the plan sees the step done when nobody acts on it in the plan; absent for none. */
  watch?: AssistantPlanWatch;
  /**
   * The dashboard works the step only at the person's own press: the model's
   * reopen made it current again, or a revision after their choice changed it.
   */
  awaits_press?: boolean;
  /**
   * The runner act a tab of the person's took on the step and was not asked
   * to take again since: any tab takes that act again only after the
   * person's own press on the step.
   */
  claim?: AssistantPlanClaim;
  /**
   * The presses recorded that asked the runner for the step again (the card's
   * Continue or Try again, or the same asked in the chat): a tab follows a
   * press it did not make from the count rising.
   */
  presses?: number;
}

/** A one-shot act of the plan runner on a step. */
export type AssistantPlanAct =
  "browser" | "save_key" | "prepare" | "fill" | "ask" | "missing" | "unconfirmed";

/**
 * One runner act a tab takes on a step of a running plan: the body of the
 * `claim` and `release` moves, and what the step then records.
 */
export interface AssistantPlanClaim {
  act: AssistantPlanAct;
  /** The run or change the act follows; absent for a step's first. */
  round?: string;
  /** The tab that took it, for its own captions: a claim stands whichever tab took it. */
  tab: string;
}

/** The sites, first page and upload field an outside step is worked with in the desktop browser. */
interface AssistantPlanBrowser {
  sites: string[];
  url: string;
  /** The plan step whose page takes a file the step downloads. */
  upload?: string;
  /** The setup form's field there; absent where that page is an agent's identity sheet. */
  field?: string;
  /** The agent whose own form at an installed integration holds `field`, by handle. */
  seat?: string;
  /** The agent and the lane whose identity takes that file, where the page is an identity sheet. */
  identity?: AssistantPlanBrowserIdentity;
}

/** The agent identity a browser step's file is for: the agent and the lane, by key and by name. */
export interface AssistantPlanBrowserIdentity {
  seat: string;
  agent: string;
  lane: string;
  lane_name: string;
}

/** How a step's browser run ended it: the turn, its outcome and its one line. */
export interface AssistantPlanRun {
  turn_id: string;
  outcome: AssistantPlanRunOutcome;
  said: string;
  /** When the engine recorded it, RFC 3339. */
  at: string;
  /** The identity the step's upload page kept when a done run ended, which the new one replaces. */
  replaces?: string;
  /** Which run of the step since it was last made current this was, from 1. */
  attempt: number;
  /** The step's `presses` when the run ended: a press since asks for one more run of a refuted step. */
  presses?: number;
}

/** How a browser run ended its step: done, not done, or found already so. */
type AssistantPlanRunOutcome = "done" | "not_done" | "already";

/** The plan step a turn worked in the desktop browser; the drawer draws the turn inside it. */
export interface AssistantTurnBrowser {
  plan_id: string;
  step: string;
}

/** The plan card's words for its buttons and modes, which Ask Crewlet names when it says what to press. */
export const ASSISTANT_PLAN_LABEL_DONE = "I've done it";
export const ASSISTANT_PLAN_LABEL_SHOW_FIELD = "Show me the field";
export const ASSISTANT_PLAN_LABEL_PREPARE = "Prepare";
export const ASSISTANT_PLAN_LABEL_APPROVE = "Approve";
export const ASSISTANT_PLAN_LABEL_DO_IT = "Do it";
export const ASSISTANT_PLAN_LABEL_CHECK = "Check";
export const ASSISTANT_PLAN_LABEL_OPEN = "Open";
export const ASSISTANT_PLAN_LABEL_AUTO = "Let Ask Crewlet do it";
export const ASSISTANT_PLAN_LABEL_GUIDE = "Walk me through it";
export const ASSISTANT_PLAN_LABEL_CONTINUE = "Continue";
export const ASSISTANT_PLAN_LABEL_RETRY = "Try again";
export const ASSISTANT_PLAN_LABEL_REOPEN = "Do it again";

/**
 * How many browser runs of one step the runner starts by itself: its first,
 * and one more where a check after a finished run reads the step missing.
 */
export const ASSISTANT_PLAN_RUNS_BY_ITSELF = 2;
/**
 * How long the runner watches a step done in the browser, or a change
 * applied, that no check confirms, before it asks the person, in milliseconds.
 */
export const ASSISTANT_PLAN_WATCH_ASK_AFTER_MS = 600000;
/**
 * The least time between two checks of one step, in milliseconds: a check
 * this recent is the step's state, so the runner starts a browser run on it
 * without checking again.
 */
export const ASSISTANT_PLAN_CHECK_GAP_MS = 10000;

/** A value the person copies to the vendor. */
interface AssistantPlanCopy {
  label: string;
  value: string;
  origin?: AssistantPlanCopyOrigin;
}

/** A step's last check, in plain words. */
interface AssistantPlanCheck {
  outcome: AssistantPlanCheckOutcome;
  said: string;
  at: string;
  /** Whether an installed integration's file words part of `said`. */
  authored?: boolean;
}

export interface AssistantOpenInAppCard {
  link: AssistantLink;
  permitted: boolean;
  reason?: AssistantOpenReason;
  /** The person's own question asked to go there: the tab that sent it opens it once. */
  asked: boolean;
}

/** A refusal or a failure in the engine's own words. */
export interface AssistantErrorCard {
  refusal: AssistantRefusal;
  phrase?: string;
  hint?: string;
  retryable?: boolean;
}

/** A line the engine adds. */
export interface AssistantNoticeCard {
  tone: AssistantNoticeTone;
  text: string;
}

/**
 * A read whose answer was past what one step reads, so none of it is shown:
 * what it read, the screen that shows all of it, and what would narrow it.
 * The drawer lists it with the turn's other reads (ADR-0061).
 */
export interface AssistantOversizeCard {
  title: string;
  open?: AssistantLink;
  narrow?: string[];
}

/**
 * What a screen tells a turn about itself: what is in view by id, never a
 * record's content, and the draft the person has open with its values.
 */
export interface AssistantPageContext {
  screen: string;
  title: string;
  params: Record<string, string>;
  query: Record<string, string>;
  resources: AssistantResource[];
  selection: AssistantResourceRef | null;
  source_revision: string;
  accepts: string[];
  /**
   * What each accepted action takes on this screen now, by action id: every
   * accepted action but `draft.set`, whose arguments are the open draft's
   * editable fields. The engine holds a proposal to it before any card.
   */
  action_args?: Record<string, AssistantActionArgs>;
  /** Each accepted action's own revision: what it depends on, so it goes stale only when that moves. */
  action_revisions?: Record<string, string>;
  draft?: AssistantPageDraft;
  /** An outline of what the screen shows, never a field's value (`view.ts`). */
  view?: AssistantPageView;
}

/** What the screen shows, read from its accessibility tree: an open dialog first, then the main pane. */
export interface AssistantPageView {
  nodes: AssistantViewNode[];
  /** Entries past the outline's bounds were left out. */
  trimmed?: boolean;
}

/** What an outline entry is. */
type AssistantViewRole =
  | "heading"
  | "section"
  | "dialog"
  | "field"
  | "button"
  | "link"
  | "tab"
  | "step"
  | "alert"
  | "notice";

/** A field's shape in the outline. */
export type AssistantViewFieldKind = "text" | "secret" | "choice" | "check" | "file";

/** One outline entry: its role and accessible name, and a field's state, never its value. */
export interface AssistantViewNode {
  role: AssistantViewRole;
  name: string;
  depth?: number;
  level?: number;
  field?: AssistantViewFieldKind;
  filled?: boolean;
  required?: boolean;
  disabled?: boolean;
  current?: boolean;
  error?: string;
}

/** A JSON type an action's argument takes. */
type AssistantArgType = "object" | "array" | "string" | "number" | "integer" | "boolean" | "null";

/**
 * A page action's arguments as the screen declares them: a closed subset of
 * JSON Schema (`internal/assistant/wire.ActionArgs`), built from the same
 * declaration the screen's parser reads, so the two cannot disagree. The
 * engine refuses a keyword outside this subset.
 */
export interface AssistantActionArgs {
  type?: AssistantArgType | AssistantArgType[];
  description?: string;
  enum?: string[];
  const?: string;
  minLength?: number;
  maxLength?: number;
  /** An RE2 expression a string matches as written, anchored where it says `^...$`. */
  pattern?: string;
  minItems?: number;
  maxItems?: number;
  items?: AssistantActionArgs;
  properties?: Record<string, AssistantActionArgs>;
  required?: string[];
  patternProperties?: Record<string, AssistantActionArgs>;
  additionalProperties?: boolean;
  oneOf?: AssistantActionArgs[];
  /** Whole values the screen takes; top level only, each held to the schema itself. */
  examples?: unknown[];
}

/** Where an open draft's values live: in the page until saved, or saved. */
export type AssistantDraftKind = "client" | "server";

/** What is open in a screen's editor: which draft, where the person is, and its values. */
export interface AssistantPageDraft {
  kind: AssistantDraftKind;
  id?: string;
  revision?: string;
  step?: string;
  help?: string;
  fields: AssistantDraftField[];
  more: number;
}

/** A draft field's shape, and so of the value a change to it takes. */
export type AssistantDraftFieldKind = "text" | "list" | "file";

/** One value of an open draft: a list's items one per line, a file's name. */
export interface AssistantDraftField {
  path: string;
  label: string;
  kind: AssistantDraftFieldKind;
  value: string;
  hint?: string;
  editable?: boolean;
  redacted?: boolean;
  truncated?: boolean;
}

/**
 * The value a change to a file field takes: a file of the person's own
 * conversation, by id, never its bytes or its markup.
 */
export interface AssistantDraftFileRef {
  kind: AssistantDraftFieldKind;
  file_id: string;
  conversation_id: string;
  name: string;
  media_type: string;
}

/** One thing in view, by id. */
interface AssistantResource {
  kind: AssistantResourceKind;
  id: string;
  version?: string;
}

/** One thing, named, with what the screen calls it where it says. */
export interface AssistantResourceRef {
  kind: AssistantResourceKind;
  id: string;
  noun?: AssistantRecordNoun;
}

/** A body carrying only the protocol version. */
export interface AssistantVersioned {
  protocol_version: number;
}

/** A question: `POST /assistant/conversations/{id}/turns`. */
export interface AssistantTurnRequest {
  protocol_version: number;
  input: AssistantTurnInput;
  page_context: AssistantPageContext | null;
  /** What the question asks for; absent is `ask`. A brief needs the page context. */
  mode?: AssistantTurnMode;
  /** Files uploaded to the conversation for this question. */
  attachments?: string[];
  /** Work one outside plan step in the desktop browser, under the scope the person's click started. */
  browser?: AssistantBrowserRequest;
  /** Ask about one step of a plan in the engine's words ([ASSISTANT_PLAN_ASK_QUESTIONS]); input is empty. */
  plan_step?: AssistantPlanStepRequest;
  /** Asked from the desktop app, whose browser works a plan step from its button: words only, never tools. */
  desktop_browser?: boolean;
  /** Where the files the conversation's plan steps downloaded are now, as the desktop app says it. */
  held_files?: AssistantHeldFile[];
  /** The desktop app's browser takes a site Ask Crewlet asks to use (`browser.request`). */
  desktop_open?: boolean;
  /** The desktop app lets Ask Crewlet ask to work in the page in front (`browser.useTab`). */
  desktop_use_tab?: boolean;
  /** The desktop app lists its tabs (`browser.tabs`) and takes a tab on each call. */
  desktop_tabs?: boolean;
  /** The desktop browser as the question found it: the site in front, its page behind the chip. */
  browser_context?: AssistantBrowserContext;
}

/**
 * The desktop browser as a question found it. `site` is the host of the tab
 * in front only while the app lists that tab; `page` rides only while the
 * person keeps the browser chip on the question.
 */
export interface AssistantBrowserContext {
  open: boolean;
  site?: string;
  /** Ask Crewlet works in the browser now. */
  working?: boolean;
  page?: AssistantBrowserPage;
}

/** The page in front the person added: its address with no query or fragment, title and selection. */
export interface AssistantBrowserPage {
  url: string;
  title?: string;
  selection?: string;
}

/** A tab on a site the engine may read, as `browser.tabs` listed it. */
export interface AssistantBrowserTab {
  tab_id: string;
  url: string;
  title?: string;
  active?: boolean;
  /** The person opened it: a label only. */
  person?: boolean;
}

/** The most files a question reports (`wire.HeldFilesMax`). */
export const ASSISTANT_HELD_FILES_MAX = 4;

/** Where a file one of the conversation's plan steps downloaded is now: never its name or bytes. */
export interface AssistantHeldFile {
  plan_id: string;
  step: string;
  where: "app" | "downloads";
  /** While the app holds it: when it moves to Downloads. */
  until?: string;
}

/** A plan card, one outside step on it, and the desktop scope the step is worked under. */
export interface AssistantBrowserRequest {
  card_id: string;
  step: string;
  scope_id: string;
}

/** The acts that ask Ask Crewlet about a plan step. */
type AssistantPlanAsk = Exclude<AssistantPlanAct, "browser" | "save_key">;

/** A plan card, one step on it, and what the plan asks about that step. */
export interface AssistantPlanStepRequest {
  card_id: string;
  step: string;
  act: AssistantPlanAsk;
}

/**
 * The question the engine records for each act a plan asks about a step,
 * which the drawer shows until the turn is read back. They hold no word of
 * the plan's: its titles reach the turn beside the question as the plan's own.
 */
export const ASSISTANT_PLAN_ASK_QUESTIONS: Readonly<Record<AssistantPlanAsk, string>> = {
  prepare: "Prepare this plan step's change for my approval.",
  fill: "Do this setup step with the value the plan filled in.",
  ask: "Do this plan step for my goal: prepare its change, or ask me one question where my goal does not settle it.",
  missing:
    "This plan step was done in my browser, but Crewlet's check since still reads it missing. Tell me the one thing that blocks it, from what the last run found, and what fixes it.",
  unconfirmed:
    "Crewlet has checked this plan step for 10 minutes and still cannot confirm it. Ask me one question, with the recommended option first, on how to go on.",
};

/** The person's question. */
interface AssistantTurnInput {
  text: string;
}

/** The turn a question started, and where to read it. */
export interface AssistantTurnAccepted {
  turn_id: string;
  stream_url: string;
  after_seq: number;
}

/** An approval or a decline, echoing the digest the card showed. */
export interface AssistantProposalDecision {
  protocol_version: number;
  digest: string;
  /** The screen the person decided from, as it is now: the resumed turn runs on it. */
  page_context?: AssistantPageContext | null;
}

/** A decision's answer: the proposal now, and where a resumed turn streams. */
export interface AssistantProposalAnswer {
  proposal: AssistantProposalRef;
  turn_id: string;
  stream_url?: string;
  after_seq?: number;
}

/** A proposal by id and state. */
interface AssistantProposalRef {
  id: string;
  state: AssistantProposalState;
}

/** The page's claim on, then its outcome of, a page action. */
export interface AssistantActionReport {
  protocol_version: number;
  state: AssistantActionState;
  revision: string;
  reason?: string;
  receipt?: string;
  /** The screen as it is after the action, on the report that settles it. */
  page_context?: AssistantPageContext | null;
  /** What the desktop browser answered a browser call. */
  browser?: AssistantBrowserReport;
}

/** The page after a browser call, or the bridge's refusal; a downloaded file by name alone. */
export interface AssistantBrowserReport {
  code?: AssistantBrowserCode;
  url?: string;
  title?: string;
  snapshot_id?: string;
  outline?: string;
  attached?: string[];
  /** Files the tab holds for the plan's upload step, not yet saved there. */
  ready?: string[];
  downloads?: string[];
  /** An allowed `browser.request` or `browser.useTab`: the scope the rest of the turn works in, and its one site. */
  scope_id?: string;
  site?: string;
  /** The tab the call worked in, or the one a scope's first page is in. */
  tab_id?: string;
  /** `browser.tabs`: the tabs on sites the engine may read, and how many others there are. */
  tabs?: AssistantBrowserTab[];
  other_tabs?: number;
}

/** A page action's state after a report. */
export interface AssistantActionAnswer {
  action_id: string;
  state: AssistantActionState;
}

/** A stopped turn's state. */
export interface AssistantStopAnswer {
  state: AssistantTurnState;
}

/** A conversation's purge: the state log's outcome and position. */
export interface AssistantPurgeAnswer {
  outcome: string;
  position: string | null;
}

/** An administrator's compliance read, with the reason they give. */
export interface AssistantAuditReadRequest {
  protocol_version: number;
  reason: string;
}

/** The person's conversations, newest first. */
export interface AssistantConversationList {
  conversations: AssistantConversationSummary[];
  /** Continues the listing, null on its last page. */
  next_cursor: string | null;
}

/** A conversation just created. */
export interface AssistantConversationCreated {
  conversation: AssistantConversationSummary;
}

/** One conversation in a list. */
export interface AssistantConversationSummary {
  id: string;
  /** Null before the first question names it. */
  title: string | null;
  /** Who named it; a person's title is never replaced by the engine's. Null while untitled. */
  title_set_by: AssistantTitleSource | null;
  created_at: string;
  updated_at: string;
  /** When it was last used: the moment the list is ordered by, and the one to show. */
  last_activity_at: string;
  last_turn_state: AssistantTurnState | null;
  /** The turn still running or parked, null for none. */
  open_turn_id: string | null;
  /** The newest turn is a plan step's browser run under way, waiting on no change of its own. */
  last_turn_browsing: boolean;
  /** Whether that browser run waits on the person: a page handed to them, or the app asking to allow a site. */
  last_turn_needs_input: boolean;
}

/** Who named a conversation. */
type AssistantTitleSource = "model" | "person";

/** A person's title for their conversation: `PATCH /assistant/conversations/{id}`. */
export interface AssistantConversationRename {
  protocol_version: number;
  title: string;
}

/** A conversation as its owner reads it after a reload. */
export interface AssistantTranscript {
  conversation: AssistantConversationSummary;
  messages: AssistantMessage[];
  steps: AssistantStepEvent[];
  cards: AssistantCardEvent[];
  open_turn: AssistantOpenTurn | null;
  audit_reads: AssistantAuditRead[];
  /** How each turn stands, oldest first: what a reload draws its outcome line from. */
  turns: AssistantTurnOutcome[];
}

/** How one turn of a transcript stands. */
interface AssistantTurnOutcome {
  turn_id: string;
  state: AssistantDoneEvent["state"];
  /** The turn-level failure it ended with, in its code's sentence. */
  error?: AssistantErrorEvent;
  /** The plan step the turn worked in the desktop browser, drawn inside that step. */
  browser?: AssistantTurnBrowser;
  /** The plan step the plan's own question asked about: the turn's question is the plan's, never the person's. */
  asked?: AssistantTurnAsked;
}

/** The plan step a turn's question asked about in the engine's words (`plan_step`). */
export interface AssistantTurnAsked {
  plan_id: string;
  step: string;
  act: AssistantPlanAsk;
}

/** One message in a transcript. */
interface AssistantMessage {
  id: string;
  turn_id: string;
  role: AssistantMessageRole;
  text: string;
  created_at: string;
  page?: AssistantPageChip;
  /** The files a user message was sent with. */
  attachments?: AssistantFileRef[];
}

/** A turn still running or parked, and where to read it. */
interface AssistantOpenTurn {
  turn_id: string;
  state: AssistantTurnState;
  stream_url: string;
  after_seq: number;
}

/** One administrator's compliance read of a conversation. */
interface AssistantAuditRead {
  reader: string;
  reason: string;
  at: string;
}

/** The `assistant` member of the viewer answer. */
export interface AssistantViewerAssistant {
  available: boolean;
  reason?: AssistantViewerReason;
  /** The model Ask Crewlet runs on; null where none is assigned. */
  model: AssistantViewerModel | null;
  /** What a `model_not_ready` reason means for this person; null for every other reason. */
  notice: AssistantModelNotice | null;
  /** The person may assign Ask Crewlet's model: they hold the company document's write. */
  can_assign: boolean;
  /** A question's images are read: only deep work reads them, so false where the company has none. */
  reads_images: boolean;
}

/** A helper's model as anybody is shown it: its `providers.llm` key and the model it names. */
interface AssistantViewerModel {
  key: string;
  label: string;
}

/**
 * The model problem a person is told before they ask: the error code a turn
 * would fail with, and the same sentence and hint.
 */
export interface AssistantModelNotice {
  code: AssistantErrorCode;
  message: string;
  hint?: string;
  /** When a spent plan is tried again, where its reset is known. */
  retry_at?: string;
}

// --- page actions (WP12) ---

/**
 * Every page action a screen may declare, by id, and whether it asks the
 * person's approval first (D11): `none` for a pure view change, applied at once
 * with an Undo, and `approve` for a change into a draft the person then saves.
 *
 * THE DASHBOARD'S HALF OF ONE LIST: the engine accepts a proposal only for an
 * id `catalog.PageActions` holds, and the page context offers only the ids
 * declared here, so `internal/assistant/catalog`'s client gate holds the two
 * equal in both directions, id and confirm alike.
 */
export const ASSISTANT_PAGE_ACTIONS = {
  "home.range.set": { confirm: "none" },
  "home.feed.set": { confirm: "none" },
  "work.filter.apply": { confirm: "none" },
  "work.filters.clear": { confirm: "none" },
  "work.arrange.set": { confirm: "none" },
  "project.lens.set": { confirm: "none" },
  "item.activity.set": { confirm: "none" },
  "spend.range.set": { confirm: "none" },
  "spend.group.set": { confirm: "none" },
  "live.filter.apply": { confirm: "none" },
  "turns.filter.apply": { confirm: "none" },
  "knowledge.search.set": { confirm: "none" },
  "draft.set": { confirm: "approve" },
  "org.draft.apply_ops": { confirm: "approve" },
  "budgets.ceiling.prefill": { confirm: "approve" },
  "page.read": { confirm: "read" },
} as const satisfies Record<string, { confirm: AssistantActionConfirm }>;

/** What a person may attach: images, sniffed from their bytes by the engine. */
export type AssistantAttachmentMediaType = "image/png" | "image/jpeg" | "image/webp" | "image/gif";

/** One stored file as a message names it. */
export interface AssistantFileRef {
  file_id: string;
  name: string;
  media_type: string;
  size: number;
  /** The owner's route for its bytes, served as an attachment. */
  download: string;
}

/**
 * A brief: what the page is about, and what the person has to do, ranked
 * (each row a record the engine read and resolved for them, the first the
 * one to do first), then questions to ask next. Whether anything needs them
 * is the number of rows, never a field. Its actions only open an address the
 * engine built or ask a question.
 */
export interface AssistantBriefCard {
  scope: AssistantBriefScope;
  about: string;
  needs: AssistantBriefNeed[];
  /** A chat room's brief alone (its catch up): what was said, each point
   *  citing its message. */
  points?: AssistantBriefPoint[];
  context?: string;
  follow_ups: string[];
  as_of: string;
}

/** What a brief covers: the page, or the one record it has open. */
interface AssistantBriefScope {
  screen: string;
  title: string;
  record?: AssistantResourceRef;
}

/** One thing the person has to do, citing its record: what to do, why now, and its press. */
interface AssistantBriefNeed {
  ref: AssistantResourceRef;
  text: string;
  detail?: string;
  tone: AssistantBriefTone;
  action: AssistantBriefAction;
}

/** One point of a room's summary, and the message it came from. */
export interface AssistantBriefPoint {
  text: string;
  source: AssistantBriefSource;
}

/** The message a point came from, as the engine read it for the person: a reply
 *  names its thread, which a screen opens in place of the room. */
interface AssistantBriefSource {
  channel_id: string;
  message_id: string;
  thread_root?: string;
}

/** The one press a brief row offers: an engine-built link to open, or a question to ask. */
export interface AssistantBriefAction {
  kind: AssistantBriefActionKind;
  label: string;
  link?: AssistantLink;
  question?: string;
}

/** An attachment's upload answer: `POST /assistant/conversations/{id}/files`. */
export interface AssistantFileStored {
  file: AssistantFileRef;
}
