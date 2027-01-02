/**
 * The wire, typed.
 *
 * Every name here is a `json` tag on a Go struct the engine already ships, and
 * the pairing is deliberate: this file is the client half of a protocol whose
 * server half is `internal/api/livestate/types.go`, `internal/tokens` and
 * `internal/api/queries`. A field renamed on one side and not the other is a
 * broken dashboard rather than a refactor, which is why the e2e gate replays
 * real server frames through this package (internal/e2e/golden_test.go).
 *
 * Two rules the shapes encode, both learned the hard way:
 *
 *  - **Optional is not nullable is not absent.** An overlay is MERGED onto the
 *    row a client already holds, so an omitted key reads as "unchanged". That
 *    is why `stopped_reason` is required-but-possibly-null while `budget` is
 *    `| null`: one has to be able to say "no longer stopped", the other has to
 *    be able to say "nobody is measuring".
 *  - **A count that could not be taken is `null`, never `0`.** The integrations
 *    answer and the budgets answer both distinguish "zero" from "this process
 *    cannot say", and collapsing them is how a dashboard reports a healthy
 *    silence over a store it never reached.
 */

import type { BrokerKind, FleetBrokerAnswer } from "./broker.ts";
import type { IssueReportsAnswer } from "./issueReports.ts";
import type { GoLiveReviewAnswer } from "./goLive.ts";
import type { TurnOutcomesAnswer } from "./turnOutcomes.ts";
import type { InsightsAnswer } from "./insights.ts";
import type { AccessFixAnswer, AdvisorAnalysisAnswer, AdvisorAnswer } from "./advisor.ts";
import type {
  AdvisorFindingDetail,
  AdvisorFindingList,
  AdvisorNoticesAnswer,
  AdvisorReport,
  AdvisorReportList,
  AdvisorRunSummary,
  AdvisorSnapshot,
  AdvisorSteps,
} from "./advisorFindings.ts";
import type {
  ModelCheck,
  ModelDevice,
  ModelEntriesAnswer,
  ModelsAnswer,
  RunnersAnswer,
} from "./models.ts";
import type { FleetsAnswer } from "./fleets.ts";
import type { MeetAnswer, MeetsAnswer } from "./meet.ts";
import type { LogPosition } from "./session.ts";
// THE SHAPES AN ENGINE GATE HOLDS ARE NOT DECLARED HERE. They live in
// `../contract/`, the one home of every declaration a Go test reads, and this
// file composes them into the answers and frames it declares. RELATIVE, like
// every contract import in this directory: it is also built alone as
// `protocol.js`, where the `~` alias does not exist.
import type { BUDGET_WINDOWS } from "../contract/config.ts";
import type { SettingRange } from "../contract/limits.ts";
import type { GrowthChangesAnswer } from "../contract/growth.ts";
import type {
  AwayFailure,
  AwayNode,
  MACHINE_HOLDINGS,
  MACHINE_WINDOWS,
  MachineCPU,
  MachineMemory,
  MachinePressure,
  MachineShare,
  NodeJoin,
  NodeRemoval,
  OBJECT_FINDINGS,
  OBJECTS_STATES,
} from "../contract/fleet.ts";
import type { BudgetState, GROUPS } from "../contract/spend.ts";
import type { EXECUTOR_TAIL_OUTCOMES } from "../contract/executor.ts";
import type {
  BROWSER_BATCH_RESULTS,
  BROWSER_CHROMIUM_BUILDS,
  BROWSER_CHROMIUM_SANDBOXES,
  BROWSER_CONTROL_PHASES,
  BROWSER_DIALOG_ACTIONS,
  BROWSER_DIALOG_TYPES,
  BROWSER_ENSURE_VERDICTS,
  BROWSER_HAND_BACK_RESULTS,
  BROWSER_INPUT_EVENT_KINDS,
  BROWSER_INPUT_REFUSALS,
  BROWSER_KEY_ACTIONS,
  BROWSER_KEY_CODES,
  BROWSER_MODIFIERS,
  BROWSER_MOUSE_ACTIONS,
  BROWSER_MOUSE_BUTTONS,
  BROWSER_NAMED_KEYS,
  BROWSER_NAV_ACTIONS,
  BROWSER_NOTE_DELIVERIES,
  BROWSER_RUN_STATES,
  BROWSER_SHIFT_SPACE,
  BROWSER_STREAM_ENDS,
  BROWSER_SUPERVISOR_PRESENCES,
  BROWSER_TEXT_SOURCES,
  BROWSER_VIEW_OUTCOMES,
  BROWSER_WITHHELD_CAUSES,
  BROWSER_WITHHELD_REASONS,
} from "../contract/browser.ts";
import type { LIVE_CALL_DETAIL } from "../contract/wire.ts";
import type { DictationReason } from "../contract/dictation.ts";
import type { CHECK_PURPOSES, CHECK_STATES, QUEUE_STATES } from "../contract/checks.ts";
import type {
  McpHeldCall,
  McpMemberServersStatusAnswer,
  McpServersStatusAnswer,
} from "../contract/mcp.ts";
import type { ToolRow } from "../contract/tools.ts";
import type { Coverage } from "../contract/coverage.ts";
import type { OrgServices } from "../contract/services.ts";
import type {
  CHANGE_MOVE_KINDS,
  CHANGE_STATES,
  CodeSearchAnswer,
  COMMAND_OUTCOMES,
  FINDING_CATEGORIES,
  FINDING_SEVERITIES,
  PRECONDITION_KINDS,
  PRECONDITION_STATES,
  PUSHER_KINDS,
  REPO_STATUSES,
} from "../contract/code.ts";
import type { LimitsAnswer } from "../contract/limits.ts";
import type { SettingsAnswer } from "../contract/settings.ts";
import type {
  DelegatedAct,
  DelegatedBranchesAnswer,
  DelegatedChecksAnswer,
  DelegatedDecisionsAnswer,
  DelegatedRepositoriesAnswer,
} from "../contract/delegated.ts";
import type {
  AtlasActivityAnswer,
  AtlasEntriesAnswer,
  AtlasEntryAnswer,
  AtlasEntryWorkAnswer,
  AtlasFacetsAnswer,
  AtlasLogAnswer,
  AtlasMapAnswer,
  AtlasNamedAnswer,
  AtlasReviewAnswer,
  AtlasSourcesAnswer,
  AtlasTraceAnswer,
  AtlasWorkAnswer,
} from "../contract/atlas.ts";
import type { AssistantViewerAssistant } from "../contract/assistant.ts";
import type { SignInPolicyAnswer } from "../contract/signin.ts";
import type { EngineHealth } from "../contract/health.ts";
import type { StopReason } from "../contract/stops.ts";
import type {
  IntegrationsAnswer,
  LinkHostsAnswer,
  ReconcileFinding,
  ReconcileStatus,
} from "../contract/integrations.ts";
import type { SetupToolState } from "../contract/setup.ts";
import type { BackupsAnswer } from "../contract/backups.ts";
import type { ChangesAnswer } from "../contract/changes.ts";
import type {
  EmailMessageAnswer,
  EmailsAnswer,
  EmailShareOf,
  EmailStatusAnswer,
} from "../contract/email.ts";
import type { EngineErrorsAnswer } from "../contract/engineErrors.ts";
import type { OperatorNoticesAnswer } from "../contract/operatorNotices.ts";
import type {
  ExecutorSessionAnswer,
  ExecutorSessionPlansAnswer,
  ExecutorSessionsAnswer,
} from "../contract/sessions.ts";
import type { HarnessFileAnswer, HarnessMemoryAnswer } from "../contract/harnessMemory.ts";
import type { FollowUpsAnswer, FollowUpsForMeAnswer } from "../contract/followups.ts";
import type {
  LinkedFromStatus,
  PageBacklinks,
  PageReadsAnswer,
  SkillLoad,
} from "../contract/pages.ts";
import type { PushKind, SeatActivity, StoppedReason } from "../contract/wire.ts";
import type {
  ARTIFACT_CAPABILITIES,
  ARTIFACT_HISTORY_OPS,
  ARTIFACT_KINDS,
  ARTIFACT_ROLES,
  SHAREABLE_ROLES,
} from "../contract/artifacts.ts";
import type {
  ARTIFACT_FOLDER_VISIBILITIES,
  ARTIFACT_LIST_SCOPES,
  ARTIFACT_LIST_SORTS,
  AUDIENCE_KINDS,
  COLLECTION_PRESETS,
  COLUMN_TYPES,
  DASHBOARD_AGGS,
  DASHBOARD_COLUMN_TYPES,
  DASHBOARD_COLUMN_WORDS,
  DASHBOARD_DATASET_STATUSES,
  DASHBOARD_NUMBER_FORMATS,
  DASHBOARD_REFRESH_MODES,
  DASHBOARD_SOURCE_KINDS,
  DASHBOARD_WIDGET_TYPES,
  DATA_OP_KINDS,
  DATA_VERDICTS,
  FIELD_CONDITIONS,
  ORIGIN_MODES,
  READ_RULES,
} from "../contract/artifactsworkspace.ts";
import { PRESENCE_ACTIVITIES, PRESENCE_ROOMS } from "../contract/presence.ts";
import type { WorkViewShape } from "../contract/work.ts";
import type { AssistantInstructions } from "../contract/instructions.ts";
import type {
  RetentionGenerationState,
  RetentionIdentityCause,
  RetentionRowsStanding,
  RetentionTermName,
  RetentionTrimFloorState,
} from "../contract/retention.ts";

// ---------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------

/**
 * One object an engine line names (`named.Ref`): its kind, its id, and the
 * words the line spells it with, which are a run of the line, found left to
 * right (`lib/inlineTokens.ts`). `kind` is a string rather than a closed
 * union: a kind a newer engine names arrives as itself and is drawn as its
 * words.
 */
export interface NamedRef {
  kind: string;
  id: string;
  text: string;
}

/** One payload-free row of the activity feed. */
export interface FeedRow {
  id: string;
  type: string;
  timestamp: string;
  source: string;
  actor: string;
  summary: string;
  /** What `summary` names (`named.Ref`), absent where it names nothing. */
  refs?: NamedRef[];
  category: string;
  trace_id: string;
  span_id: string;
  parent_span_id: string;
  topic: string;
  failed: boolean;
  /** The seat the event concerns, by the id every node derives for it — the
   *  store's own `agent_id`, on the live row and the seeded one alike, so the
   *  event log narrows its live rows to one seat (`seat=`) exactly as the
   *  engine narrows the rows it pages in. Absent for an event about no seat. */
  agent_id?: string;
  /** The meet the event belongs to — the store's own `meet_id`, carried as
   *  `agent_id` is and for its reason: a meet's page reads its record again
   *  on each live row naming it, and the event log narrows to one meet
   *  (`meet=`). Absent on every event that is not a meet's. */
  meet_id?: string;
  /** What the event's turn held of its agent's emails, absent where it held
   *  none. A reader who may not read those is sent the row without its words,
   *  its type's name in their place; what is drawn of one that has them is
   *  marked as an email's words (`emailWords`). */
  emails?: string;
  /**
   * The filterable dimensions the store promoted out of the payload — present
   * on a row read from history (`events`), absent on a live one. A listing
   * never carries the payload, so this is where a history row says what only
   * its payload holds: the node that published it (`node`), and the runtime
   * audit's tool and direction (`tool`, `dir`) and its author's kind and the
   * credential it acted through (`actor_kind`, `operator_id`) — the author
   * itself is the row's own `actor`.
   */
  tags?: Record<string, string>;
}

/**
 * A feed row plus the payload, as the live `event` push carries it.
 *
 * `failed` is REQUIRED here, and that is the point: it is derived once on the
 * server and stamped onto this frame as well as onto the snapshot's own row, so
 * the live half of a list and its hydrated half agree about the same event. It
 * used to be on the row alone, and a turn that failed while somebody was
 * watching rendered exactly like one that succeeded — then grew its failure
 * mark on the next reload.
 */
export interface EventEnvelope extends FeedRow {
  payload?: Record<string, unknown>;
}

/** One stored event, as `GET /events/{id}` and the `event` query answer it. */
export interface EventRecord {
  id: string;
  type: string;
  timestamp: string;
  source: string;
  actor: string;
  summary: string;
  /** What `summary` names (`named.Ref`), absent where it names nothing. */
  refs?: NamedRef[];
  category: string;
  trace_id: string;
  span_id: string;
  parent_span_id: string;
  topic: string;
  payload?: Record<string, unknown>;
  tags?: Record<string, string>;
  /** What its turn held of its agent's emails — see [FeedRow.emails]. */
  emails?: string;
  /**
   * Whether the work this event reports failed, derived SERVER-SIDE from the
   * event type plus the stored `failed` tag (store.EventRecord.Failed). It has
   * always been on the wire and this interface did not declare it, so every
   * screen reading a stored record had to cast to FeedRow to see it — which is
   * how a turn could render red in the feed and clean on its own page.
   */
  failed?: boolean;
  /**
   * The unit of work this row's run was an attempt at — see `adr/0017`.
   * Off the promoted column server-side. Absent on an event no run published,
   * and on one from a run with no ledgerable trigger (a scheduled fire, a
   * sub-agent).
   */
  work_key?: string;
  /**
   * The node that PUBLISHED this event — where the work it describes ran —
   * read off the row server-side (store.EventRecord.Node). Not the node that
   * answered with it: a data node keeps the events of a node without `data`
   * in custody and holds rows it never published. Absent only on a row no node
   * published.
   */
  node?: string;
}

/**
 * What a screen reads off an `executor_answered` or `executor_answer_given`
 * payload beyond its summary (`types.ExecutorAnswered`): the
 * delegated-decisions rule a delegate answered under (ADR-0125). Absent,
 * never 0, on a person's answer.
 */
export interface ExecutorAnswerPayload {
  delegated_rule?: number;
  /** What the answer became; `withdrawn` is no answer, but a question the
   *  engine withdrew as it ended its run at the turn's cap (ADR-0213). */
  outcome?: string;
}

export interface EventsPage {
  events: FeedRow[];
  /** The cursor for the next page, or null at the end of the retained record. */
  next: { before_time: string; before_id: string } | null;
  /** True when the store itself has nothing older, as opposed to this page ending. */
  exhausted: boolean;
  /** Which nodes the page was merged from; a node that did not answer is named. */
  coverage?: Coverage;
  /** Why rows of it come without their words: their turn held emails this
   *  reader may not read. The engine's own sentence, absent where none does. */
  emails_withheld?: string;
}

export interface TraceAnswer {
  trace_id: string;
  events: EventRecord[];
  /**
   * True when the store stopped at its per-trace cap rather than at the end of
   * the trace. A trace shown short with no note reads as a complete causal
   * chain that simply ends, which is the one thing a reader must not conclude
   * from it — and the store's own doc asks the caller to say so.
   */
  truncated: boolean;
  /** Which nodes the trace was assembled from. */
  coverage?: Coverage;
  /** See [EventsPage.emails_withheld]. */
  emails_withheld?: string;
}

// ---------------------------------------------------------------------------
// Seats
// ---------------------------------------------------------------------------

/** Why a seat stopped. One shape for every kind of stop. */
export interface ErrorInfo {
  /** The classifier's kind, which a screen words for a person
   *  (`failureWords`). */
  kind: string;
  /** The failure in its own words: sent only to an admin, since it names
   *  the company's model entries and carries what a vendor or a tool wrote
   *  (`livestate.Reach.Config`). */
  detail?: string;
  /** What the turn that failed held of its agent's emails, which its words can
   *  repeat — see [FeedRow.emails]. */
  emails?: string;
  phase: string;
  turn_id: string;
  at: string;
  event_id: string;
}

/** One tool the model called, as the phase event records it. */
export interface ToolExecution {
  name: string;
  /** The round this call belongs to. THE ordering key — see `rounds()`. */
  round: number;
  arguments: unknown;
  /** What the tool returned — or, on a failed call, what it failed with. */
  result: string;
  /** False on a call that failed. */
  success: boolean;
  /** Present only on a failed call, repeating its `result`. */
  error?: string;
  /**
   * The call's own id — what tells two calls of one response apart, and what
   * a running call (`running_calls[].id`) is matched to once it answers.
   * Absent where nothing named the call.
   */
  call_id?: string;
  /** When the call was handed to the tool (RFC 3339, UTC), and how long it
   *  took. Both absent on a row nothing timed. */
  started_at?: string;
  duration_ms?: number;
  /** `builtin` or `mcp:<server>` for the tool that answered, and the bare
   *  server name for an `mcp:` one. Absent on a call no tool answered. */
  origin?: string;
  server?: string;
  /**
   * An executor run's call held for a person's approval (`held`) — recorded
   * failed, since nothing it asked for happened, and no failure: it is the
   * run's question for a person — and the call they approved (`approved`).
   * Both WITHHOLD their arguments, which ride the run's row sealed and are
   * never on a record in the clear, so `arguments` on either is `{}` and is
   * not what the call sent. Absent on every other call.
   */
  held?: boolean;
  approved?: boolean;
  /**
   * Why no record says what the call was made with (`ArgumentsUnknown` in
   * contract/calls.ts): `unread`, arguments in text that could not be read,
   * or `unkept`, an executor run's call still in flight as its round was
   * read. `arguments` on such a row is not what the call sent, and is drawn
   * as arguments not known, never as `{}`. A string rather than the union, so
   * a reason a newer engine records arrives as itself. Absent on every other
   * call.
   */
  arguments_unknown?: string;
}

/**
 * One part of a prompt as the builder that wrote it marked it out
 * (`types.PromptSection`): a stable snake_case key, the title a reader sees,
 * and how many UTF-8 BYTES of the prompt it spans.
 *
 * A prompt's sections TILE it exactly, in order: their bytes add up to the
 * prompt's length in UTF-8, every boundary falls between two characters, and a
 * headed span starts with its own heading line. A reader that finds a map
 * breaking any of that derives the outline from the headings instead
 * (`lib/promptmap.ts`), because a map that does not tile would mis-slice.
 */
export interface PromptSection {
  key: string;
  title: string;
  bytes: number;
  /**
   * The span begins with its own heading line, whose text is `title` — what
   * the builder's `Heading` writes. False or absent for a part that opens
   * with no heading of its own (a `Lead`: a persona, a task, a trigger's
   * text), whose first line may still be a heading somebody else wrote and
   * the span QUOTES. The engine writes it only when true.
   */
  headed?: boolean;
}

/** One message of the prompt a phase was given. */
export interface PromptMessage {
  role?: string;
  content?: string;
  /** This message's own section map; absent from an engine that wrote none. */
  sections?: PromptSection[] | null;
}

/**
 * A round in flight. Never merged into `round_narration` — arriving text and
 * committed text are different facts, and a reader has to be able to tell
 * them apart. `abandoned` holds attempts a provider gave up on partway
 * through, oldest first.
 */
export interface PartialRound {
  round?: number;
  content?: string;
  abandoned?: RoundNarration[] | null;
}

/** One round's model turn, as the engine recorded it. */
export interface RoundNarration {
  round?: number;
  content?: string;
  /**
   * The model answered this round in prose and called no tool, in a phase
   * that had to end in a tool call (a submission tool, or a required call).
   * Absent means false. A later round means the engine asked again; a
   * declined last round of a settled phase means it ended without its
   * submission.
   */
  declined?: boolean;
}

/** One round of a phase's tool loop, as the engine timed it (`types.PhaseRound`). */
export interface PhaseRound {
  /** One-based, on the scale `tool_executions[].round` shares. */
  round: number;
  started_at: string;
  duration_ms: number;
  model?: string;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  tool_calls: number;
  /**
   * Why the model stopped writing this round's response: `end`, `tool_use`
   * or `cap` (see `contract/stops.ts`). Absent where its backend reported
   * none — "not reported", never "ended normally".
   */
  stop_reason?: StopReason;
}

/**
 * One harness run of a phase (`types.PhaseInvocation`): one process driving its
 * own loop over the phase's tools, from launch to exit — the unit the engine
 * observes for every harness, where a round is one model request that a harness's
 * record shows for most harnesses and not for all.
 */
export interface PhaseInvocation {
  started_at: string;
  duration_ms: number;
  /** The `providers.llm` entry and the model that served the run. */
  provider_key?: string;
  model?: string;
  /**
   * How the run ended: `end` (its model stopped), `cap` (its harness's own turn
   * cap), `stopped` (the engine ended it) or `failed`. A string rather than a
   * union, so an outcome a newer engine records arrives as itself.
   */
  outcome: string;
  /**
   * The rounds the run made, both inclusive, on the scale `rounds[].round`,
   * `tool_executions[].round` and `round_narration[].round` share — what a
   * round is filed under its run by. Both 0 on a run that made no request.
   */
  first_round: number;
  last_round: number;
  /**
   * False for a run whose harness's record showed no model requests: the whole
   * run is then ONE round, which nothing timed on its own — its span is the
   * run's.
   */
  requests_observed: boolean;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  /** How many of the phase's tools the run called. */
  tool_calls: number;
}

/**
 * One tool call a phase is running right now (`types.RunningCall`) — one entry
 * of `running_calls`, since a harness may run a response's calls at once.
 */
export interface RunningCall {
  /** The call's own id: what its `tool_executions` row carries as `call_id`
   *  once it answers. Absent where nothing named the call. */
  id?: string;
  round: number;
  name: string;
  /** What the call was handed — part of the seat's BODY, so absent on a call
   *  whose body is withheld from this reader ([LiveCall.body_withheld]); its
   *  name and timing are status and always sent. */
  arguments?: string;
  started_at: string;
}

/** A person's note a phase read mid-turn, and the round that first read it
 *  (`types.PhaseSteer`). */
export interface PhaseSteer {
  round: number;
  note_id: string;
  /** The kind of step that read it (`types.SteerBoundary`, one of
   *  `STEER_BOUNDARIES`): a round of the engine's loop, or a step of the
   *  executor in its box. */
  boundary: string;
}

/** The one work item a turn is charged to (`types.WorkItem`). */
export interface WorkItemRef {
  backend: string;
  id: string;
  key: string;
  project: string;
}

/** Where in a turn a seat is (`livestate.Stage`). */
export type TurnStage = "context" | "phase" | "parked";

/** One turn a seat is on — running, or parked while its executor runs in its box. */
export interface LiveTurn {
  turn_id: string;
  work_item?: WorkItemRef | null;
  work_item_basis?: string;
  /** When the turn began; a resumed segment keeps the turn's first start. */
  started_at: string;
  stage: TurnStage;
  node?: string;
}

/** Who paused a seat, when and why (`livestate.Paused`). An INPUT to the
 *  seat's state, not the state: the engine says whether a paused seat reads as
 *  stopped. */
export interface Paused {
  /** The seat a bound person or token writes as, or the credential's own login. */
  by: string;
  /** What `by` names, in `iam.ActorKind`'s vocabulary (`agent`, `human`,
   *  `operator`, `system`) — a string, so a kind a newer engine adds arrives
   *  as itself. */
  by_kind: string;
  /** The credential the pause was taken through (`pat:<id>`,
   *  `session:<lineage>`, a token's login); absent when none made it. */
  operator_id?: string;
  at: string;
  reason?: string;
  /** Whether the pause also ended the seat's running work: the turn it was
   *  on, at its next round, and its executor in its box, at once. */
  stop_running: boolean;
}

/**
 * A seat's models at their usage limit (`livestate.ProviderLimit`): ONE steady
 * condition for as long as the limit lasts, moved only by what says it began
 * or ended, never by the turns and probes in between.
 *
 * It names no `providers.llm` entry: which are spent and which carries a seat is
 * read on Settings › Models & Fleets.
 */
export interface ProviderLimit {
  /** Whether the seat waits for the limit (every model refused) rather than
   *  running on a fallback, which is not named. */
  parked: boolean;
  /** When the vendor said the limit lifts, in UTC; null where unknown. */
  resets_at: string | null;
  /** When the condition began, in UTC. */
  since: string;
  /** The harness the limited entry drives (`claude-code`), a key of
   *  `HARNESS_PRODUCTS`; empty where the report did not say. */
  harness: string;
  /** Whether that harness signs in on a plan rather than a metered key. */
  subscription: boolean;
}

/** The newest turn a seat ended (`livestate.LastTurn`). */
export interface LastTurn {
  turn_id: string;
  /** The turn's newest event: its completion. */
  ended_at: string;
  /** `stopped` when a person ended it with a pause — never a failure. */
  outcome: "completed" | "failed" | "stopped";
}

/** The in-flight LLM call: the latest progress round, or a phase-start seed. */
export interface LiveCall {
  /**
   * ONE RUN of a turn. A trigger that fails without acting is redelivered, so
   * one unit of work legitimately runs several times, and each run is its own
   * id: `(turn_id, phase, iteration)` is the key every phase row is stored
   * under, and it has to be unique per execution. See `adr/0017`.
   */
  turn_id: string;
  /**
   * The unit of work behind that run — what groups a trigger's attempts.
   * Absent for a run with no ledgerable trigger (a scheduled fire, a
   * sub-agent).
   */
  work_key?: string;
  phase: string;
  iteration: number;
  model: string;
  /**
   * THE BODY — `trigger`, `prompt`, `prompt_messages`, `response`,
   * `tool_executions`, `round_narration`, `partial_round` and every running
   * call's `arguments` — is the seat's TRAIL, and the engine sends it only to
   * a reader who may read that seat's trail: an admin, or the seat's lead.
   * Everybody else is sent the call's STATUS with every one of these keys
   * absent, every body version zero and [body_withheld] set — so each is
   * optional here, and a screen draws a withheld one as hidden (lib/access.ts),
   * never as an empty prompt.
   */
  trigger?: Record<string, unknown> | null;
  prompt?: string;
  /**
   * The conversation as the phase was given it: the system and user
   * messages only. Typed rather than `unknown[]` — it was untyped, so the
   * live view could not read the system prompt off it and hardcoded "".
   */
  prompt_messages?: PromptMessage[] | null;
  response?: string;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  tool_executions?: ToolExecution[] | null;
  /**
   * How many of the phase's calls `tool_executions` does not list, and those
   * calls by tool: what a failed phase's record left out of the list its call
   * is frozen with, which a record holds to its share of one message. Zero and
   * empty on a running phase's call.
   */
  calls_elided?: number;
  elided_calls?: ElidedCall[] | null;
  /**
   * Per-round model turns — `{round, content}` — where `round`
   * matches `tool_executions[].round`, which is what lets the two lists
   * interleave into one ledger. Absent on a phase this engine recorded
   * before it sent them.
   */
  round_narration?: RoundNarration[] | null;
  /** The round being written right now; absent when no round is open. */
  partial_round?: PartialRound | null;
  round_num: number;
  /**
   * The round the phase is on, ONE-BASED: the rounds that have come back, and
   * the one in flight from the frame the loop publishes as its provider call
   * is made — the same name and quantity a finished phase record carries as
   * `rounds_used`, so a running phase and a settled one are read from one
   * field.
   */
  rounds_used: number;
  /** Each round's own timing and tokens, as the loop recorded it. */
  rounds?: PhaseRound[] | null;
  /**
   * How many of the phase's rounds `rounds`, and the lists beside it, do not
   * carry: past the most rounds a frame or a record lists, the first half and
   * the newest half are kept.
   */
  rounds_elided?: number;
  /**
   * The phase's harness runs that have ENDED, in order. The run in flight is not
   * on it until it ends: its rounds are the ones past every entry's
   * `last_round`. Status, like `rounds`: a reader withheld the body is sent
   * it.
   */
  invocations?: PhaseInvocation[] | null;
  /** The round cap this phase runs under; absent on a frame that did not state it. */
  max_rounds?: number;
  /**
   * When the LATEST round began its provider call: later than every entry in
   * `rounds` while that call is out, equal to the last one's start while the
   * round's tools run, absent before the first round opens. Only the first
   * case is a model call in flight — see `lib/waterfall.ts`.
   */
  round_started_at?: string;
  /**
   * When the harness run in flight was launched — the run whose rounds are past
   * every entry in `invocations`, which lists only the runs that have ended.
   * Absent between runs.
   */
  run_started_at?: string;
  /**
   * Every tool call running RIGHT NOW, in the order they arrived — a coding
   * harness may run a response's calls at once. Absent between calls.
   */
  running_calls?: RunningCall[] | null;
  /** How many more calls were in flight than `running_calls` lists, which a
   *  frame holds to its share; each is on `tool_executions` once it settles. */
  running_calls_elided?: number;
  /**
   * Every person's note the phase has read so far, with the round whose
   * provider call first saw it. What the note said and who sent it are on the
   * turn's `agent_turn_steered` rows.
   */
  steers?: PhaseSteer[] | null;
  /** The share of `input_tokens` the prompt cache served and stored — a
   *  breakdown of it, never an addition to it. */
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  /** The item the turn is charged to, when it is on one. */
  work_item?: WorkItemRef | null;
  /** The node running the call. */
  node?: string;
  in_progress: boolean;
  failed?: boolean;
  error?: ErrorInfo | null;
  updated_at: string;
  /** When the call began. Unlike `updated_at`, it never moves. */
  started_at?: string;
  /**
   * The version of the copy this call holds of each heavy field
   * (`LIVE_CALL_DETAIL`). A push names every one and carries a field only
   * when its version moved; the store fills in the rest from what it holds.
   * Always present, on every surface that carries a call. A call whose body
   * is withheld from this reader names every body version ZERO, so the store
   * never asks for a body it will not be sent (`mergeLiveCall`).
   */
  versions: CallVersions;
  /**
   * The engine withheld this call's BODY from this reader — see [prompt].
   * Absent (or false) on a call sent whole.
   */
  body_withheld?: boolean;
  /** What its turn holds of its agent's emails — see [FeedRow.emails]. The body
   *  of such a call is sent to who may read those as well, and to nobody else. */
  emails?: string;
}

/** A live call's heavy-field versions, keyed as `LIVE_CALL_DETAIL` is. */
export type CallVersions = Record<keyof typeof LIVE_CALL_DETAIL, number>;

/** The `live_call{agent_id}` answer: one seat's calls in flight, whole, one
 *  per turn it runs, `[]` for none — asked and answered by the seat's AGENT
 *  ID, the key every overlay is merged by, never by its name, which two seats
 *  may share. */
export interface LiveCallAnswer {
  agent_id: string;
  /** The handle the seat answers to — a label, never what the answer is
   *  paired by. */
  handle: string;
  live_calls: LiveCall[];
  /** The overlay sequence these calls are at — see `Overlay.live_call_seq`,
   *  and present beside an empty list too. The answer can reach the tab after a
   *  push that was generated later, so one behind what the store has applied
   *  is dropped for a turn whose slot has since been cleared or taken by
   *  another call, and otherwise brings only the heavy fields it holds at a
   *  newer version (`Store.applyLiveCall`). */
  live_call_seq: number;
  /** Why a call of it comes without its words — see [EventsPage.emails_withheld]. */
  emails_withheld?: string;
}

/** One calendar window of one scope's token counter — the day, the ISO week or
 *  the month on the company's clock — as the engine states it
 *  (`types.BudgetWindow`). Never comparable to a spend rollup, which is a
 *  window over time a reader chose rather than the window a ceiling is written
 *  for. */
export interface BudgetWindow {
  period: (typeof BUDGET_WINDOWS)[number]["period"];
  /** The window's label on the company clock: `2026-09-23`, `2026-W39`,
   *  `2026-09`. */
  window: string;
  /** The window's half-open span, in UTC. `resets_at` is when its allowance
   *  comes back without a ceiling being raised. */
  starts_at: string;
  resets_at: string;
  used: number;
  /** The ceiling, ABSENT where nothing caps the window — never 0. The live
   *  push lists capped windows only, so there it is always present. */
  limit?: number;
  /** When the window last turned a call away, in UTC; absent while it has
   *  not: a charge it refused, or work turned away unsent because the window
   *  was already full (a turn's next call, a parked delivery, a person's
   *  question). The gate's own record, kept in the shared
   *  counter beside the spend, so every node reports the same one; it clears
   *  on the scope's next admitted charge or when the window turns over. */
  refused_at?: string;
  /** The engine's judgement of the window. The client computes none. */
  state: BudgetState;
}

/** A live token meter: the fleet's SHARED counters for one scope, one entry per
 *  CAPPED window. */
export interface BudgetMeter {
  windows: BudgetWindow[];
}

/** A run that is over and not closed yet, when its ending was decided, "" where nobody
 *  knows, whether it can't be closed, and whether all its messages wait for it then,
 *  whatever the seat reads. */
export interface SeatEnding {
  turn_id: string;
  at: string;
  stuck: boolean;
  holds_inbox: boolean;
}

/** The live half of a seat row, merged onto its static config row. */
export interface Overlay {
  /**
   * What the seat is doing — the ONE seat-state vocabulary, computed by the
   * engine and on every row. A screen maps it; it never derives it.
   */
  activity?: SeatActivity;
  /** Why a `stopped` seat cannot take work; null on a seat that is not
   *  stopped. Always present, so a seat that started again sheds its reason. */
  stopped_reason?: StoppedReason | null;
  /** A run of the seat's that is over and not closed yet: what a `working` seat
   *  finishes, or what can't be closed (`stuck`). Null for none. */
  ending?: SeatEnding | null;
  /** The phase a turn of the seat last started, cleared when that turn ends. A
   *  screen reads a turn's own phase off its call (`lib/seatturn.ts`). */
  current_phase?: string | null;
  current_iteration?: number;
  /** The seat's calls in flight, ONE PER TURN it runs, oldest first, each
   *  paired with its turn by `turn_id`. A call its phase's failure froze stays
   *  after its turn ends, so a call may name a turn `turns` no longer lists.
   *  Always a list, `[]` for none. */
  live_calls?: LiveCall[];
  /** Orders the `live_calls` slot across calls and across a clear: the engine's
   *  own monotonic sequence read when any of the seat's calls last changed —
   *  set, folded, frozen or cleared — carried on every surface the calls are,
   *  an empty list included. A tab records the newest it has applied per seat,
   *  and a push or an answer whose sequence is behind it changes a turn's call
   *  only where it is still that same call — and then only by a heavy field at
   *  a newer version — so a `live_call` answer that a clearing or newer-call
   *  push overtook on the wire cannot put an older call back on screen. Reset
   *  from each snapshot; comparable only within one node's projection, the
   *  only one a socket reads between snapshots. */
  live_call_seq?: number;
  last_error?: ErrorInfo | null;
  budget?: BudgetMeter | null;
  /** The turns the seat is on, oldest first by start, `[]` when it is on none:
   *  up to its `sandbox.max_concurrent_runs` at once, where it has one. Always
   *  present, for `stopped_reason`'s reason. */
  turns?: LiveTurn[];
  /** The newest turn the seat ended, or null while none is known. */
  last_turn?: LastTurn | null;
  /** Who paused the seat, or null while nobody has. Always present, for
   *  `stopped_reason`'s reason: an omitted key would leave a resumed seat paused. */
  paused?: Paused | null;
  /** The seat's models at their usage limit, or null while they are not.
   *  Always present, so a limit that lifted is shed. */
  provider_limit?: ProviderLimit | null;
  /** What waits in the seat's inbox that no turn is running on yet, as the
   *  node holding the seat reports it (`livestate.Waiting`); null while no
   *  holder has reported it, or once its holder went quiet. */
  waiting?: InboxWaiting | null;
}

/** What waits in a seat's inbox, per mailbox: `priority` counts the messages
 *  in its priority lane, each one a person wrote that the seat owes an answer
 *  to (a count of messages, not of people), `background` the rest of its work. */
export interface InboxWaiting {
  priority: number;
  background: number;
}

/**
 * One row of an `agents` push: a seat's overlay, and the AGENT ID that names
 * the roster row it is merged onto — nothing else that names the seat, since
 * the roster carries its name and handle as they are now and an event carries
 * them as they were.
 */
export interface OverlayRow extends Overlay {
  agent_id: string;
}

/** A seat row: static config identity, plus whatever overlay has been merged. */
export interface AgentRow extends Overlay {
  /** The seat's HANDLE — what every screen addresses it by. */
  id: string;
  /**
   * The seat's AGENT ID, which the engine derives from its handle (ADR-0013):
   * a handle never changes, so neither does this, and no two seats share it.
   * THE key a live overlay, an executor's row, a spend row and a phase record
   * carry and pair with this row by — never `role`, which is prose two seats
   * may share.
   */
  agent_id: string;
  /** The seat's name. Display only: nothing pairs a row by it. */
  role: string;
  handle?: string;
  [key: string]: unknown;
}

/** One executor in flight, in its box. */
export interface ExecutorEntry {
  turn_id: string;
  /** What the seat was called when the run started — display only; the run
   *  pairs with its seat's row by `agent_id`. */
  role: string;
  agent_handle: string;
  agent_id: string;
  harness: string;
  /** The executor-chain member the run was launched on, and its model — which
   *  a fallback at launch makes other than the chain's head. The member is the
   *  company's configuration and is sent to an admin alone; the model goes to
   *  every reader. */
  provider_key?: string;
  model?: string;
  sandbox_id: string;
  /**
   * What the run was asked to do — the seat's TRAIL, sent only to an admin
   * and the seat's lead ([body_withheld] says when it was withheld).
   */
  task?: string;
  /** The run record's own word: `launching`, `running`,
   *  `awaiting_clarification`, `reseed`, `answered` or `finishing`. */
  status: string;
  started_at: string;
  /**
   * The question a parked run asks — sent to whoever may read the seat's
   * trail AND to the people it is put to, who answer it.
   */
  question?: string;
  /** What the question says beside its title, as Markdown. Always sent, ""
   *  where there is none. */
  question_context: string;
  /** The options the question offers, where it asks to choose. Absent,
   *  never null, on an open question. */
  decision?: WorkDecision;
  /** The several questions it asks at once, in `decision`'s place. Absent,
   *  never null, on any other. */
  questions?: RunAskedQuestion[];
  audience?: string;
  /** Whether the question waits on a person: the run is parked on it, or held
   *  with it put while it still works (ADR-0213), which `status` alone does not
   *  say. */
  question_waits: boolean;
  /** The item the launching turn is charged to, when it is on one. */
  work_item?: WorkItemRef | null;
  /** The node driving the run. */
  owner?: string;
  /** When the run's box began being held paused while it waits on a person. */
  paused_at?: string;
  /** The engine withheld the run's body (`task`) from this reader. */
  body_withheld?: boolean;
  /** What the run holds of its agent's emails — see [LiveCall.emails]. */
  emails?: string;
  /** The job the run is on. */
  launch_id?: string;
  /** The job that asked the question waiting on a person, which an answer names:
   *  `launch_id`, or an earlier one a meet carried the run on from. Absent
   *  where none waits. */
  asked_in?: string;
  /**
   * The tool call its question is about, where the run asks to make one: it
   * is answered through `POST /mcp-approvals/{id}`, never `answer_executor`.
   * Withheld with the question.
   */
  held_call?: McpHeldCall;
}

/**
 * The seven statuses a run record can hold.
 *
 * THERE IS NO `done` OR `failed` HERE, and that is the engine's shape rather
 * than an omission: a run's record is DELETED once the run settles and its box
 * is reclaimed, so `sandbox.Active` is every status a record can carry and the
 * terminal pair can never reach a client. How a run ended is on the event
 * stream — the resumed turn's own events, an `executor_failed` naming the
 * reason, or an `executor_stopped` naming who stopped it — never on this row.
 */
export type ExecutorStatus =
  | "launching"
  | "running"
  | "awaiting_clarification"
  | "reseed"
  | "answered"
  | "resumed"
  | "finishing";

/** One executor's durable row, as the `executors` query answers it. */
/** A file a take of a run's harness memory left out, or one entry of it
 *  (`entry`, by its name), and why (the engine's `executorkeep.LeftOutReason`);
 *  `size` is its bytes, null for one nobody sized. */
export interface MemoryLeftOutFile {
  path: string;
  entry?: string;
  why: string;
  size: number | null;
}

/** What a take of a run's harness memory left out: the files named, and how
 *  many more. */
export interface MemoryLeftOut {
  files: MemoryLeftOutFile[];
  more: number;
}

/** One piece of work a run is held open for. Its id and name are empty for a
 *  reader not shown the run's body. */
export interface HeldWork {
  id: string;
  /** `unknown` is a newer runner's kind this engine does not know. */
  kind: "subagent" | "shell" | "unknown";
  name?: string;
}

/** What a run whose agent ended its turn with work still running is held open
 *  for: since when, whose choice it is, and when its agent is next asked. */
export interface RunHold {
  held_since: string;
  held_for: HeldWork[];
  /** How many more pieces than `held_for` names. */
  held_for_more: number;
  next_check_at: string;
  hold_by: "agent" | "default";
}

export interface ExecutorRow {
  /** The turn this launch belongs to — one execution of a turn, and this
   *  record's own key. See `adr/0017`. */
  turn_id: string;
  /** The launch the row holds NOW — a turn can launch more than one — and
   *  what `executor_tail` is asked by. Empty on an executor the live
   *  projection knows of before its durable row is read. */
  launch_id?: string;
  /** The launch that asked the question it holds, which `answer_executor`
   *  answers by: `launch_id`, or an earlier one a meet carried the executor on
   *  from while the question waits. One name for as long as it does. Empty
   *  where `launch_id` is. */
  asked_in?: string;
  /** The unit of work behind that run. Absent on a turn with no ledgerable
   *  trigger, and on a live entry whose durable row has not been read yet. */
  work_key?: string;
  agent_handle: string;
  role: string;
  status: ExecutorStatus;
  harness: string;
  /** The executor-chain member the job was launched on, and its model. Absent
   *  on a live entry that named none; the member is also absent for every
   *  reader but an admin, since it is the company's configuration. */
  provider_key?: string;
  model?: string;
  /** Which configured cell the run's box is in: direct, container or kubernetes. */
  placement: string;
  /** Whether the job's browser is ready or withheld, as its launch readied it:
   *  everybody's, as the status is. Absent for a job with no browser, and on a
   *  live entry whose durable row has not been read yet. Why one was withheld
   *  is `executor_browser`'s, which only the seat's leads read. */
  browser?: (typeof BROWSER_ENSURE_VERDICTS)[number];
  /**
   * THE RUN'S BODY (`task_description`, `question`, `question_context`,
   * `decision`, `reply` and `bridge_calls`) is the launching seat's trail:
   * sent to an admin and the seat's lead, and the question with its context
   * and decision also to the people it is put to. Absent for everybody else,
   * who are told so by [body_withheld].
   */
  task_description?: string;
  /** The question: the title of what the run asks (body). A row from an older
   *  build may carry a free-text question past the title's cap, which a reader
   *  draws clamped rather than split. */
  question?: string;
  /** What the question says beside its title, as Markdown (body). Always
   *  sent, "" where there is none, on the durable row and the live entry
   *  alike. */
  question_context: string;
  /** The options the run asks a person to choose between, in a work item's
   *  ask's shape, never with an `inform` (body). Absent, never null, on an
   *  open question, which is answered in words. */
  decision?: WorkDecision;
  /** The several questions the run asks at once, which `question` then names in
   *  a line (body). In `decision`'s place, never beside it, and absent, never
   *  null, on any other. */
  questions?: RunAskedQuestion[];
  /** What reached the waiting party, where something did — body. */
  reply?: string;
  audience: string;
  /** Who the question is put to, resolved against the org chart when the run
   *  parked. Empty on a run that is not parked. */
  audience_handles?: string[];
  /** True when `audience` named nobody the chart has and the question was put
   *  to the seat's lead chain instead. */
  audience_fallback?: boolean;
  branch: string;
  trace_id: string;
  owner: string;
  box_exists: boolean;
  paused_at: string;
  pause_ttl_seconds: number;
  /** When the launch began waiting for the memory and processors its run
   *  needs on its node, which other runs hold; empty on every other row. */
  room_wait_since?: string;
  /** What the run is held open for; null for one that is not, and absent on a
   *  live entry whose durable row has not been read yet. */
  hold?: RunHold | null;
  /** What the newest take of the run's harness memory left out, each file by
   *  why; null where it left nothing out. Absent for a reader the seat's
   *  trail is withheld from. */
  memory_left_out?: MemoryLeftOut | null;
  started_at: string;
  updated_at: string;
  answerable_in_chat: boolean;
  /**
   * The answers the run's question let go of, by the id of the delivery each
   * arrived in (`answer_executor` answers it as `answer_id`): an answer here was
   * not used, and the run waits on its question again. Always sent.
   */
  declined_answers: string[];
  /**
   * The answer recorded on the run, by the deliveries it arrived in, who gave
   * it and when. The first recorded answer wins: an answer whose id is not
   * here was not used. Empty on a run with no recorded answer. Where
   * `answer_refused` is set, what these name is a reply too large for the
   * executor to take, which closed the question with none of it reaching the
   * executor: no answer at all. Always sent, empty strings for no answer.
   */
  answer_ids: string[];
  answered_by: string;
  answered_at: string;
  /** Whether the executor's agent has the recorded answer: a run held open
   *  for work records its answer while it still runs, and is given it at its
   *  box's next report (ADR-0213). Always sent. */
  answer_taken: boolean;
  /**
   * Set where the reply recorded on the run was REFUSED as too large for the
   * executor to take (ADR-0114): it closed the question, the executor is
   * resumed told it did not reach it, and it asks again if it still needs an
   * answer. Never the reply's words, which no record keeps. Null on every
   * other row; absent on a row from an engine that does not say.
   */
  answer_refused?: ExecutorAnswerRefused | null;
  /** The item the launching turn was charged to; null when it was on none. */
  work_item?: WorkItemRef | null;
  /**
   * The run's ending, once it is decided and until its record is gone; null on
   * a run nobody has ended. Such a run is OVER whatever its `status` still
   * says: its record waits only for the ending's last steps, which on an engine
   * that records every turn's end include recording that end once the turn's
   * captures have settled, and can take minutes. The seat's next work waits
   * behind it. Absent on a row from an engine that does not say.
   */
  ending?: ExecutorEnding | null;

  /**
   * The call this run holds for a person's approval (ADR-0077), which its
   * question is about: answered through `POST /mcp-approvals/{id}`, never
   * `answer_executor`, which refuses it. Absent on a run that holds none.
   */
  held_call?: McpHeldCall;
  /**
   * What that call would send, opened from its seal: sent as it stands to
   * whoever may answer the call while it waits, and to any other reader of the
   * seat's trail redacted, a command for a server left out of it
   * (`kept.Unrecorded`); null where its seal does not open on the answering
   * node. Absent for every other reader, and on a run that holds no call.
   */
  held_arguments?: Record<string, unknown> | null;

  /**
   * WHERE THE RUN STANDS FOR THIS READER, as the engine decides it for every
   * screen that draws a parked run (`runanswer.Waiting`): who it waits on now
   * by handle (its delegates while a delegated call waits on them, else the
   * people its question is put to), whether it is put to the reader, whether
   * the reader may answer it (the answer route's own authority), and whether
   * it waits on them: put to them, or theirs to answer and escalated by its
   * delegates or past their deadline. Empty and false on a run that waits on
   * nobody; absent on a live entry whose durable row is not read yet.
   */
  put_to?: string[];
  put_to_you?: boolean;
  may_answer?: boolean;
  needs_you?: boolean;
  /** Whether the question waits on a person: parked on it, or held with it put
   *  while the run still works (ADR-0213). The engine's word; `status` alone
   *  no longer says it. */
  question_waits: boolean;
  /** Since when a person is waited on: the pause, or a held run's put. Empty
   *  where nobody is. */
  waiting_since?: string;

  /**
   * What this run called through the MCP bridge, in order.
   *
   * THE ONE TOOL LOG THAT HAS NOWHERE ELSE TO LIVE. Every run's calls are
   * made by its harness, a process outside the engine, over the MCP bridge
   * — minutes or hours apart and possibly across a restart. ALWAYS AN ARRAY on
   * a row the store answered, empty for a run that has called nothing yet;
   * absent where it is not known — a live entry whose row is not read yet, or
   * a body withheld from this reader.
   */
  bridge_calls?: BridgeCall[];

  /**
   * How many calls were dropped from the MIDDLE of that list.
   *
   * The engine bounds the log at 200 and drops the middle rather than the
   * start — how a run began and how it ended are what explain it. Reported
   * rather than hidden: a log that silently skips is a log that lies about
   * what the run did.
   */
  bridge_calls_elided?: number;

  /**
   * What those dropped calls were: one entry per tool and argument digest,
   * with how many calls had it and how many of those failed. The count
   * bound costs the board the calls themselves, never which tools the run
   * called how often. Always beside `bridge_calls`, empty where nothing was
   * dropped. Past its own share of the run's record an entry gives up its
   * digest, and then its tool too: the count is kept either way. Calls an
   * older engine dropped without keeping their identities are one entry with
   * no tool, so the entries always account for `bridge_calls_elided`.
   */
  bridge_elided_calls?: ElidedCall[];

  /**
   * The late calls of the log (a call a relaunch outlived, or one its harness
   * gave up on) that the job working as each landed took into its own session:
   * no continuation of that session is told them again. Always an array on a
   * row the store answered; absent on a live entry.
   */
  bridge_calls_told?: ToldCall[];
  /** The engine withheld this run's body from this reader — see [task_description]. */
  body_withheld?: boolean;
  /**
   * What the run holds of its agent's emails, "" for none — see
   * [LiveCall.emails]. A reader of the seat's trail who may not read those is
   * sent the run's calls by their tools alone, with what became of each.
   */
  emails?: string;
}

/** Calls a run's record dropped from the middle of its log, by identity. */
export interface ElidedCall {
  /** The tool. Absent where not even the tool was kept. */
  name?: string;
  /** The digest of the calls' whole arguments. Absent where it was not kept. */
  digest?: string;
  calls: number;
  failed?: number;
}

/**
 * A run's decided ending, as the `executors` board carries it: when it was
 * decided, the reason it announces (empty for a run whose turn came back,
 * which announces nothing), who stopped it, for a person's stop (empty
 * otherwise), and whether the engine is still keeping its box's files for the
 * conversation's next turn, minutes for a large home: absent on a row from an
 * engine that does not say.
 */
export interface ExecutorEnding {
  at: string;
  reason: string;
  stopped_by: string;
  keeping_box?: boolean;
}

/**
 * A reply refused as too large for its executor to take: how many messages it
 * was, what it came to as the run's record would hold it, and what an answer
 * may come to there.
 */
export interface ExecutorAnswerRefused {
  messages: number;
  bytes: number;
  max_bytes: number;
}

/** One call a bridged run made. */
export interface BridgeCall {
  name: string;
  /**
   * What the caller passed, as JSON TEXT — never a decoded map. As the run's
   * record keeps it: past its share the largest values are left out, each a
   * string marker naming its size, and [args_bytes] says so.
   */
  args?: string;
  /** What the call answered; past its share, its opening and a marker ([output_bytes]). */
  output?: string;
  failed?: boolean;
  /**
   * The size in bytes of what the call was sent with and of what it answered,
   * set ONLY where the run's record keeps less than the whole: the board
   * decides "partly kept" by these and never by reading a marker. Absent: the
   * payload above is the whole.
   */
  args_bytes?: number;
  output_bytes?: number;
  /** The call's identity: the digest of its whole arguments, as the run counts its calls. */
  digest?: string;
  /** When the row recorded the call, on the store's clock. Always present. */
  at: string;
  /**
   * The bridge's own measurement of the call: when it was handed to the
   * seat's tools (RFC 3339, UTC) and how long they took to answer. Both
   * absent on a call nobody measured — "not recorded", never "instant".
   */
  started_at?: string;
  duration_ms?: number;
  /** `builtin` or `mcp:<server>` for the tool that answered, and the bare
   *  server name for an `mcp:` one. Absent on a call no tool answered. */
  origin?: string;
  server?: string;
  /**
   * A call to a tool at Needs approval that was NOT made: the run recorded it
   * as its question for a person and parked on their answer. The engine marks
   * it `failed` too, since nothing it asked for happened, but it is no failure
   * and is never counted as one. Its arguments are never here: they ride the
   * run's row sealed beside its question, for whoever may approve it.
   */
  held?: boolean;
  /**
   * The call a person let be made once its run asked for their approval:
   * made by the run's resume on the engine host rather than by the job over
   * its bridge, and recorded among its round's calls. Its arguments and its
   * result are never here: they rode the run sealed, for the job that carried
   * the work on, so neither is drawn as empty.
   */
  approved?: boolean;
  /**
   * A call whose arguments DID NOT PARSE: the bridge answered it unrun,
   * holding no object of what the model wrote, so `args` is absent as it is
   * on a call made with none. Drawn as arguments not known, never as
   * "(none)", which is a different call. Absent on every other call.
   */
  args_unparsed?: boolean;
  /**
   * A call the round's record took only after the job that made it was
   * replaced by a relaunch that carried the round on: still running as the
   * relaunch was readied, and finished after. A call of the round all the
   * same, whose effect happened — but what it cost is charged to no job, it is
   * never the round's submission, and every later continuation of the round is
   * told it but one of a session that took it while it worked
   * ([ExecutorRow.bridge_calls_told]). Absent on every other call.
   */
  late?: boolean;
  /**
   * A call nobody waited for by the time it returned: its run's harness had
   * given up on it, or the run's session on the bridge ended while it ran. It
   * ran and its effect happened, while the session that made it holds it with
   * no outcome, as timed out or as still running; told as a late call is.
   * Absent on every other call.
   */
  abandoned?: boolean;
  /**
   * The call's place, from 1, in the order the round's log took its calls,
   * which [ExecutorRow.bridge_calls_told] names a call by. Absent on a call an
   * older engine appended.
   */
  appended?: number;
}

/**
 * A late call of the run's log that the job working as it landed took into its
 * own session, by the call's place in the log ([BridgeCall.appended]) and that
 * job, never a word of the call.
 */
export interface ToldCall {
  appended: number;
  launch: string;
}

// ---------------------------------------------------------------------------
// Spend
// ---------------------------------------------------------------------------

/**
 * One slice of spend, in TOKENS — the one unit every call is measured in.
 *
 * THE ENGINE'S BUCKET CARRIES A PRICE BESIDE THESE, AND THIS DECLARES NONE OF
 * IT. Only a subscription harness quotes what a run cost, so a currency
 * figure covers the minority of calls that quote one while the token count
 * beside it covers all of them — and on a screen the first reads as the
 * company's spend. The dashboard renders tokens only, never money (rule 19 in
 * `docs/reference/dashboard-design.md`); a field nothing declares is a field
 * no screen can reach for, and `money.test.tsx` and the bundle scan in
 * `internal/api/dashboardjs_test.go` hold that from both ends.
 */
export interface Bucket {
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  calls: number;
  /**
   * The share of `input_tokens` the provider's prompt cache served and
   * stored. A BREAKDOWN of the input, never an addition to it: every backend
   * counts the cached prefix inside its input total, so the cache's share is
   * `cache_read_tokens / input_tokens` and adding the two double-counts the
   * prefix (`tokens.Bucket`). Both are zero where no backend reported a
   * cache, which is not the same as "nothing was cached" — see
   * `routes/spend/model.ts`' `cacheShare`.
   */
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  /** How many of the runs summed here Crewlet could not read whole: with any,
   *  the figure is a lower bound, or unknown at zero (`lib/spend.ts`'
   *  `spendFigure`). Absent is none. */
  gapped?: number;
}

export interface PhaseRow extends Bucket {
  phase: string;
}
export interface ModelRow extends Bucket {
  model: string;
}
export interface WorkerRow extends Bucket {
  worker: string;
}
/** One SEAT's spend: one row per agent id, so two seats sharing a name are two
 *  rows. `role` and `handle` are what the chart calls the seat now. */
export interface AgentSpendRow extends Bucket {
  role: string;
  handle: string;
  agent_id: string;
  /** A PERSON's row rather than a seat's: what auxiliary calls spent for
   *  the human seat `handle` names — a question answered on the operator
   *  surface. No `agent_id`, and on a named window no `turns`. */
  person?: boolean;
  by_phase: Record<string, Bucket>;
  /** How many of the seat's turns ENDED in the window, and how many failed —
   *  on a named window only. The live window holds phase records and cannot
   *  count endings, so there both are absent, never zero. */
  turns?: number;
  failed?: number;
}
/** One configured provider entry (`providers.llm.<key>`): what it served, the
 *  models it answered with, and the seats that leaned on it most. */
export interface ProviderSpendRow extends Bucket {
  provider_key: string;
  /** Every model the entry answered with, biggest first. */
  models: string[];
  /** The three seats that spent the most through it, by handle; `seats_total`
   *  is how many did at all. */
  seats: string[];
  seats_total: number;
}
/** How far back a named spend window can reach: the usage domain's history in
 *  days, and the oldest company day still answerable. */
export interface SpendHorizon {
  days: number;
  floor: string;
}
export interface TurnSpendRow extends Bucket {
  /** ONE ROW PER RUN. Each attempt at a redelivered trigger really did spend
   *  what it spent, so summing them would charge one turn with another's
   *  tokens — `work_key` is what relates them. See `adr/0017`. */
  turn_id: string;
  /** The unit of work this run was an attempt at, absent when it had none. */
  work_key?: string;
  role: string;
  handle: string;
  agent_id: string;
  started_at: string;
  ended_at: string;
  by_phase: Record<string, Bucket>;
}

export interface Rollup {
  /** The window this covers, as two RFC3339 instants — `until` exclusive. */
  since: string;
  until: string;
  /** A NAMED window's company days — first, last (inclusive) and how many.
   *  Absent on the live window, which is a rolling span. */
  from?: string;
  to?: string;
  days?: number;
  /** The one seat this answer was narrowed to, by agent id — the identity
   *  the usage domain records a seat under, and so the one it was filtered
   *  by. Absent for the whole company. */
  agent_id?: string;
  /** That seat's handle NOW, read off the chart for a link to it — never the
   *  handle the request typed. Absent for the whole company and for a seat
   *  the chart no longer holds. */
  seat?: string;
  /** How far back a named window can reach. Absent on the live window. */
  horizon?: SpendHorizon;
  totals: Bucket;
  by_phase: PhaseRow[];
  by_model: ModelRow[];
  by_provider?: ProviderSpendRow[];
  /** True where `by_provider` was left out because the reader is not an
   *  admin: the company's model entries are its configuration. */
  entries_withheld?: boolean;
  by_worker: WorkerRow[];
  by_agent: AgentSpendRow[];
  /** The tail of recent turns — the LIVE window's only. A company day holds no
   *  turn, so a named window has none; per-turn spend is `turns` sorted by
   *  tokens. */
  by_turn?: TurnSpendRow[];
  /** How far the live window has counted; absent on a named window, whose
   *  company days carry no per-call instant. */
  aggregated_through?: string;
}

/**
 * THE SAME SPEND WITH A TIME AXIS — `token_series`.
 *
 * `Rollup` is a breakdown whose every row is a sum over the whole window, so
 * it cannot say WHEN. The engine buckets because it is the one place that can:
 * the browser holds at most the live window's records, so an axis folded here
 * would be correct for a day and absent for every other range.
 */
export interface SeriesBand extends Bucket {
  /**
   * The band's key in each point's `groups`. Empty on, and only on, `other`.
   * By seat it is the seat's agent id and by unit the unit's key — an
   * IDENTITY, since two seats or two units may share a name — which is why
   * `label` exists.
   */
  group: string;
  /** What a seat or unit band is called, the band of seats in no unit
   *  included. Absent where `group` is already the words: a phase, a model,
   *  a worker, a turn id. */
  label?: string;
  handle?: string;
  /** How many seats spent in a UNIT band over the window. */
  seats?: number;
  /** How many of `seats` are people rather than agents. */
  people?: number;
  /**
   * A UNIT band split by the seats that spent in it, biggest first, summing to
   * the band. Absent on every other grouping and on the residual row.
   */
  parts?: SeriesPart[];
  /** The residual: every group past the chart's cap, and how many it stands for. */
  other: boolean;
  folded: number;
}

/** One seat's share of a unit band (`tokens.GroupPart`). */
export interface SeriesPart extends Bucket {
  /** The seat as `group: seat` keys its band: its handle, else its role. */
  group: string;
  handle?: string;
}

export interface SeriesPoint extends Bucket {
  /** The bucket's START — the first instant of its company day or ISO week,
   *  RFC 3339 in UTC. A week's start can be before the window's. */
  at: string;
  /** The bucket's label on the company calendar: `2026-09-23` or `2026-W39`. */
  window: string;
  /** How many of the window's days fall in the bucket — 7 for a whole week,
   *  fewer for the first and last a window cuts short. */
  days: number;
  groups: Record<string, Bucket>;
  other: Bucket;
}

export interface TokenSeries {
  group: (typeof GROUPS)[number]["value"];
  bucket: "day" | "week";
  /** The window, as instants (`until` exclusive) and as its company days. */
  since: string;
  until: string;
  from: string;
  to: string;
  days: number;
  seat?: string;
  horizon: SpendHorizon;
  series: SeriesPoint[];
  by_group: SeriesBand[];
  /**
   * Every record in the window, INCLUDING the ones this grouping places in no
   * band — so `totals` is not the sum of `by_group`, and `grouped` is what the
   * bands do cover. Grouping by worker leaves out every phase that is not a
   * worker's, and the gap is the answer to "why is this less than the rollup".
   */
  totals: Bucket;
  grouped: Bucket;
}

/** One bucket of the event log's time axis. */
export interface EventBar {
  /** The bucket's START, RFC3339 — never its middle and never its end. */
  at: string;
  count: number;
  /** How many of `count` reported a failure — a SPLIT of the bar, never an
   *  addition to it, counted by the engine with the rule a turn's own
   *  `failed` mark uses. */
  failed?: number;
}

/**
 * The event log's own time axis.
 *
 * WHAT A PAGE OF ROWS CANNOT SAY: a listing answers what happened and has no
 * dimension for when the company was busy. Counted by the ENGINE through the
 * same predicate the listing filters with, so a bar can never claim rows the
 * list beside it would not show.
 */
export interface EventSeries {
  bucket: "minute" | "hour" | "day";
  /** The window COVERED, snapped outward to whole buckets — and never below
   *  the first whole bucket inside the engine's 30-day history, so a window
   *  the history clips starts later than it was asked to, and one lying wholly
   *  below that bucket comes back empty (`since` equal to `until`, no bars). */
  since: string;
  until: string;
  /** Every bucket in the window, INCLUDING the empty ones. */
  bars: EventBar[];
  /** The window's whole count, stated rather than left as a sum of the bars. */
  total: number;
  /** The window's failed count — the sum of the bars' `failed`. */
  failed?: number;
  /**
   * How many rows each category would give, over the window, with the CATEGORY
   * filter lifted and every other one applied — which is the only meaning a
   * facet count can have. A category with no rows is absent, so a screen
   * rendering the closed set reads a missing key as the zero it is.
   */
  by_category: Record<string, number>;
  /** Which nodes the bars were summed over. */
  coverage?: Coverage;
}

/** The org-wide live meter, plus the identity of the engine run reporting it
 *  and the company clock its windows were cut on.
 *
 *  A REPORT, never the absence of one: before any node has reported the
 *  snapshot and the push carry `null`, which the store holds as `null` — "no
 *  reading yet". `org.windows` empty is the other fact, "nothing is capped",
 *  and the two send a reader to opposite places ("Set one" is offered only on
 *  the second). */
export interface OrgBudget {
  meter_id: string;
  seq: number;
  timezone: string;
  org: BudgetMeter;
}

/** The `budgets` answer: every scope's day, week and month, capped or not. */
export interface BudgetsAnswer {
  /** The company clock every window is cut on (IANA, or `UTC`). */
  timezone: string;
  /** False means the durable counters could not be READ — never that they are
   *  zero — and every window list is then empty. */
  durable: boolean;
  /** The share of a ceiling at which the engine calls a window `near`: the
   *  one threshold a screen may draw as a mark. */
  near_fraction: number;
  org: { windows: BudgetWindow[] };
  seats: {
    agent_id: string;
    role: string;
    handle: string;
    windows: BudgetWindow[];
  }[];
  /**
   * The ceiling every person's Dashboard Assistant spend is held to
   * (`assistant.token_budget`): all three windows, `limit` where capped.
   * `used` is the VIEWER's own spend only where `counted` is true (a person,
   * under a company that caps a person's spend); elsewhere it is a zero
   * nobody measured, and a screen draws no figure.
   */
  assistant: { counted: boolean; windows: BudgetWindow[] };
  /**
   * The ceiling on what checking the company's emails spends
   * (`email.checks.token_budget`), and the parts of it that all outsiders have
   * together and those of them no agent has answered yet, the larger first.
   */
  email_checks: {
    windows: BudgetWindow[];
    shares: { of: EmailShareOf; percent: number; windows: BudgetWindow[] }[];
  };
}

// ---------------------------------------------------------------------------
// The company document (the guarded `config` query, `GET /config`)
// ---------------------------------------------------------------------------

/**
 * The company document as the configuration surface serves it, REDACTED: a
 * credential field holds a whole `${VAR}` reference or the mask
 * `__redacted__`, never a value.
 *
 * WHERE EVERYTHING THE PROJECTION DOES NOT CARRY IS READ. `/org` is
 * anonymous, so it carries a charter, a tree, the budgets and each seat's
 * RESOLVED chain and tool sources ([OrgProjection]); a seat's email, authored
 * `llm` fields, contact identities, tool credentials, integration blocks and
 * schedules live here instead, behind Admin.
 *
 * A SUPERSET, deliberately open. Only the fields a screen reads are named, and
 * the index signature keeps every other key the engine writes — including the
 * keys a NEWER engine writes that this build has never heard of — part of the
 * value rather than something a typed copy silently drops.
 */
export interface CompanyDocument {
  name?: string;
  mission?: string;
  vision?: string;
  policies?: string[];
  roles?: ConfigRole[];
  units?: ConfigUnit[];
  integrations?: Record<string, unknown>;
  providers?: Record<string, unknown>;
  /** The code block; `backend: gitlet` is a company on Gitlet. */
  code?: Record<string, unknown>;
  [key: string]: unknown;
}

/**
 * A `token_budget:` mapping, as `config.TokenBudget` writes it: the most one
 * scope may spend in each calendar window on the company clock. A window with
 * no key has no ceiling; the engine refuses a 0 rather than reading it as
 * unlimited.
 */
export type TokenBudget = {
  readonly [P in (typeof BUDGET_WINDOWS)[number]["period"]]?: number;
};

/** One seat in the company document, as `config.Role` writes it. */
export interface ConfigRole {
  name: string;
  /** What the seat does ("Software Engineer"), so the name can be anything. */
  title?: string;
  kind?: string;
  handle?: string;
  email?: string;
  /** A root seat's home unit: the engine MOVES the seat into it. */
  unit?: string;
  goal?: string;
  backstory?: string;
  responsibilities?: string[];
  behavioral_guidelines?: string[];
  manages?: string[];
  /** This seat's own ceilings, per calendar window; absent is uncapped. */
  token_budget?: TokenBudget;
  llm?: PhaseLLM;
  llm_review?: ProviderKeys;
  llm_intake?: ProviderKeys;
  contact?: HumanContact;
  availability?: string;
  /**
   * How an agent seat is drawn: a Crewlet character and a colour, each
   * optional, an absent one the first of its list in `contract/avatar.ts`.
   * Agent seats only; the engine refuses it on a human seat.
   */
  avatar?: { character?: string; color?: string; [key: string]: unknown };
  /** Server name to variable name to a `${VAR}` reference or the mask. */
  mcp_env?: Record<string, Record<string, string>>;
  sandbox?: Record<string, unknown>;
  placement?: Record<string, unknown>;
  /**
   * The seat's code access, `role.code.access`: how much of a repository the
   * seat may do on Gitlet, whose chart grants it caps. No other code host reads
   * it: there a seat has what its integration's Agents tab grants.
   */
  code?: { access?: string; [key: string]: unknown };
  integrations?: ConfigRoleIntegrations;
  /**
   * The tracker project a root-level seat owns. Vendor-neutral, so on the seat
   * itself and never under `integrations:`; a unit member takes its unit's.
   * Guarded.
   */
  project?: string;
  /**
   * The knowledge container a root-level seat writes in, beside `project`.
   * Guarded.
   */
  space?: string;
  schedules?: ScheduleSpec[];
  [key: string]: unknown;
}

/** A human seat's accounts elsewhere. A person with none is reached through the dashboard alone. */
export type HumanContact = {
  /** The account at each connection to an installed module, by the connection. */
  accounts?: Record<string, string>;
};

/**
 * A seat's own integration blocks, as `config.RoleIntegrations` writes them:
 * the accounts it acts as, by integration. Its project and space are not here:
 * they are [ConfigRole]'s own `project` and `space`.
 */
export interface ConfigRoleIntegrations {
  [key: string]: unknown;
}

/** One unit in the company document, as `config.Unit` writes it. */
export interface ConfigUnit {
  name: string;
  type?: string;
  /**
   * The unit's KEY and STABLE IDENTITY, which a name is not — a rename moves
   * nothing keyed on this. The engine mints it from the name on every write
   * that stores a unit without one, so every stored unit carries it; [OrgUnit]
   * carries the same value as `id`.
   */
  id?: string;
  purpose?: string;
  lead?: string;
  goals?: string[];
  channel?: string;
  knowledge?: string[];
  /** Inherited by the unit's direct AGENT members; a seat's own values win. */
  mcp_env?: Record<string, Record<string, string>>;
  /** The tracker project this unit owns. Vendor-neutral, and guarded. */
  project?: string;
  /** The knowledge container this unit writes pages in. Guarded. */
  space?: string;
  roles?: ConfigRole[];
  children?: ConfigUnit[];
  schedules?: ScheduleSpec[];
  [key: string]: unknown;
}

/**
 * What a validation problem IS, as a value to branch on. Widened with
 * `string & {}` for the reason every other open enum here is: a newer engine
 * may name a kind this build does not know, and it renders as its message.
 */
export type ConfigProblemKind =
  | "missing"
  | "unknown_value"
  | "out_of_range"
  | "conflict"
  | "unknown_field"
  | "shape"
  | "invalid"
  | (string & {});

/**
 * One located, classified validation failure, as `config.Problem` writes it.
 *
 * `segments` is the same place as `path`, split: a map key in a config path
 * can hold a dot or a hyphen, so a path string cannot be split back into
 * segments reliably, and nothing in this client parses `path` to find out
 * where a problem is.
 */
export interface ConfigProblem {
  /** The authored path in the validated document; "" for a parse failure. */
  path: string;
  /**
   * Strings for keys, numbers for indexes. `null` for a document-level parse
   * failure, whose path is "": Go marshals a nil slice that way, as it does
   * every list in [Derived].
   */
  segments: (string | number)[] | null;
  kind: ConfigProblemKind;
  /** The full line, exactly as the refusal's `detail` carries it. */
  message: string;
  /** The handle of the seat it is about. */
  seat?: string;
  unit?: string;
  /** 1-based line in the submitted text, for parse failures only. */
  line?: number;
  /**
   * The bound a value outside its setting's declared range broke
   * (`config.Range`), for a screen to say in its own words and the setting's
   * unit: `message` is the engine's line for an operator, path and all.
   */
  range?: SettingRange;
  /**
   * The problem in a person's words, where the engine's rule wrote them: no
   * key, no path. Absent where it wrote none, and `message` is then the only
   * wording there is.
   */
  said?: string;
}

/**
 * Something the engine will run but a person should know: a reference naming
 * nothing, or a rule a stored revision breaks that a new write would be
 * refused for.
 */
export interface ConfigWarning {
  kind: "dangling_reference" | "admission" | (string & {});
  ref: "lead" | "unit" | "manages" | "" | (string & {});
  path: string;
  /** As on [ConfigProblem]: `null` when it names no place in the document. */
  segments: (string | number)[] | null;
  seat: string;
  unit: string;
  /** Display text: who or what holds the reference. */
  from: string;
  /** Display text: what it names. */
  to: string;
  message: string;
  /** What an advisory is about, for the setup advisor; absent on most warnings. */
  class?: string;
  /**
   * The warning in the words of the person who owns the company, beside
   * `message`, which is the operator's: what it risks and what to do, naming
   * no document key. Every advisory carries it, the same for every warning of
   * one rule (`seat`, `unit` and `item` name what each is about), so a screen
   * says it once. Read through `warningWords`.
   */
  person?: string;
  /**
   * What an advisory is about in a few words, the same for every warning of
   * its rule: a list's title, with `person` as the explanation.
   */
  title?: string;
  /** The one thing within the seat or unit it is about: a schedule's name and how often it runs. */
  item?: string;
  /**
   * On a dry run's answer only: whether THIS write brings the warning, rather
   * than the active revision already carrying it (`configapi.checkedWarning`).
   * A write's own answer and every other reader leave it out.
   */
  introduced?: boolean;
}

/** `200` from `PUT` or `PATCH /config?dry_run=true`: nothing was stored. */
export interface DryRunResult {
  valid: true;
  /** The revision the draft was validated against. */
  base_revision_id: string;
  /** Whether the write would change the document at all. */
  changed: boolean;
  warnings: ConfigWarning[] | null;
  derived: Derived;
}

/**
 * `200` from `PATCH /config` or `PUT /config/{kind}/{id}` that left the
 * document exactly as it was: nothing was stored or activated, and
 * `revision_id` is the revision that already says it.
 */
export interface UnchangedResult {
  changed: false;
  revision_id: string;
  warnings: ConfigWarning[] | null;
  derived: Derived;
}

/** `201` from a configuration write that stored and activated a revision. */
export interface WriteResult {
  revision_id: string;
  epoch: number;
  warnings: ConfigWarning[] | null;
  /** The hierarchy the stored document derives to, as `configapi` writes it
   *  beside the revision id on every 201. It was missing from this shape,
   *  which is how a caller that wanted the new chart after a save came to
   *  read it back from a second request the answer already carried. */
  derived: Derived;
}

// ---------------------------------------------------------------------------
// Org, tools, schedules
// ---------------------------------------------------------------------------

/** The `llm:` field of a seat, in every shape `config.PhaseLLM` accepts:
 *
 *      llm: fast                        one provider for every phase
 *      llm: [fast, backup]              a fallback chain for every phase
 *      llm: {default: fast, intake: tiny} a chain per phase
 *
 *  A phase left unset in the mapping form falls back to `default`. */
export type ProviderKeys = string | string[];
export type PhaseLLM =
  | ProviderKeys
  | {
      default?: ProviderKeys;
      review?: ProviderKeys;
      intake?: ProviderKeys;
    };

/**
 * One seat on the ANONYMOUS org projection (`/org`, the snapshot's `org` key
 * and the `org` push), as `internal/api`'s `OrgSeat` writes it.
 *
 * AN EXPLICIT PUBLIC SHAPE, never a marshal of the config's own role. The
 * projection used to be `config.Role` verbatim, so every field a role gained
 * reached anonymous readers the day it landed: contact identities, per-seat
 * credentials, placement labels and sandbox setup commands among them. What
 * is NOT here — `email`, `contact`, the authored `llm_*` fields,
 * `schedules`, `integrations`, `mcp_env` — is read through the `config`
 * query instead, as [CompanyDocument], which takes Admin.
 *
 * `llm` and `tool_sources` are RESOLVED by the engine, never the authored
 * fields of the same name: a client re-running the precedence between a flat
 * `llm_<phase>`, the `llm` mapping and the company's default provider — or
 * the grant rule between a shared server, a template and a unit's `mcp_env` —
 * would be a second implementation of a rule the engine already applies.
 *
 * `handle` is what the DOCUMENT declares — the engine mints one from the name
 * on every write that stores a seat without one, and never moves it after. The
 * handle a seat actually runs under is [DerivedSeat.handle]; this client never
 * derives one of its own.
 */
export interface OrgSeat {
  name: string;
  /** What the seat does, drawn beside its name; absent when the seat has none. */
  title?: string;
  kind?: string;
  handle?: string;
  goal?: string;
  backstory?: string;
  responsibilities?: string[];
  behavioral_guidelines?: string[];
  manages?: string[];
  availability?: string;
  /** This seat's own ceilings per window, as written; absent = only the company's. */
  token_budget?: TokenBudget;
  /**
   * Every phase's provider chain as a turn resolves it, keyed by phase wire
   * name (`execute`, `review`, …): the first key is the model the phase runs
   * on, every later one a fallback in the order tried. Provider KEYS only.
   * Absent on a human seat, on a company configuring no provider, and for
   * every reader but an admin — so an absent one says the seat has none only
   * to an admin (`lib/seats.ts`'s `resolvedAbsence`).
   */
  llm?: Record<string, string[]>;
  /**
   * Where this seat's tools come from, in the registry's origin grammar:
   * `builtin`, then `mcp:<server>` per server it is GRANTED, in declaration
   * order. The grant, not what is running — the node status record's MCP report
   * says whether a server started. Absent on a human seat and for every
   * reader but an admin.
   */
  tool_sources?: string[];
  /**
   * The Crewlet character and the colour this agent seat is drawn as, as
   * the engine resolved them: its defaults are already filled in. Absent on
   * a human seat, which is drawn as the person it is.
   */
  avatar?: { character: string; color: string };
}

/**
 * One unit on the org projection, as `internal/api`'s `OrgUnit` writes it.
 *
 * `project`, `space`, `mcp_env` and `schedules` are GUARDED and are not here:
 * `internal/api/orgprojection_test.go` classifies every field of `config.Unit`
 * and fails the build over an unclassified one. A screen that needs one of
 * them reads the company document through the `config` query.
 */
export interface OrgUnit {
  /**
   * The unit's KEY — its declared `id`, which the engine mints from the name
   * where the document declares none — which is what a `manages:` entry and a
   * seat's `unit:` resolve, what `/config/units/{id}` addresses, and what every
   * route to a unit carries. `name` is prose and two units may share one, so
   * nothing addresses a unit by it.
   */
  id: string;
  name: string;
  type?: string;
  purpose?: string;
  /** The seat HANDLE the document declares as lead. Empty when it inherits one. */
  lead?: string;
  goals?: string[];
  channel?: string;
  /** Free-text knowledge references. NOT a read scope. */
  knowledge?: string[];
  roles?: OrgSeat[];
  children?: OrgUnit[];
}

/**
 * The company as the overview's projection carries it: its charter, its seats
 * and units in the positions the document wrote them, and the hierarchy the
 * ENGINE derived from that document.
 *
 * `derived` is absent only on `{}`, a node running no company, and comes from
 * the same document as the tree beside it in the same call, so the two pair
 * by construction. A screen never reconstructs what it says from the
 * authored tree: `lib/seats.ts` lays it over the tree as the authority.
 */
export interface OrgProjection {
  name?: string;
  mission?: string;
  vision?: string;
  policies?: string[];
  /**
   * The company's ONE clock (ADR-0018), as the ENGINE resolved it: the IANA
   * zone the document writes, or `UTC` where it writes none — never empty on
   * a running company, so a reader has nothing to default. Every day the
   * engine cuts ("today", a due band, an overdue mark) is cut on it, so a
   * screen deciding which DAY something falls on cuts on this rather than on
   * the browser's own zone. Absent only on `{}`, a node running no company.
   */
  timezone?: string;
  /** The company's own ceilings per window, as written; absent = uncapped. */
  token_budget?: TokenBudget;
  /**
   * Which tracker and knowledge base the company runs, as the engine
   * resolved them (see `contract/services.ts`). Every reader is handed it.
   * Absent only on `{}`, a node running no company: not known yet, never
   * "none".
   */
  services?: OrgServices;
  roles?: OrgSeat[];
  units?: OrgUnit[];
  derived?: Derived;
}

/**
 * The hierarchy the engine derived from a company document: every rule this
 * client must not re-implement — handle derivation, root seats moved into a
 * unit by their `unit:` reference, lead and channel inheritance, unit names
 * expanded inside `manages`, automatic management by a unit lead, and which
 * of several managers is primary — resolved once, in Go, by `config.Derive`.
 *
 * Every list here may arrive as `null`: Go marshals a nil slice that way, and
 * a company with no units has a nil unit list. A reader treats `null` as
 * empty.
 */
export interface Derived {
  /** In the engine's own seat order (`Organization.AllRoles`). */
  seats: DerivedSeat[] | null;
  /** Depth first, parents before children: the authored unit tree's order. */
  units: DerivedUnit[] | null;
  /**
   * Every setting outside the chart that names a seat or a unit, filled in or
   * not. Carried by the guarded config answers alone, and absent when there is
   * none.
   */
  seat_settings?: SeatSetting[];
}

/** One setting that names a seat or a unit: where it is written, never what it holds. */
export interface SeatSetting {
  /** The segments down to the answer: from the company, or from each seat with `per_seat`. */
  path: (string | number)[];
  /** Every seat has an answer of its own. */
  per_seat: boolean;
  /** What the setting is of, as a person reads it: `Desk (desk_eu)`, `Tool server docs`. */
  subject: string;
  label: string;
  /** Whom it takes: a seat of one kind or of either by its handle, or a unit by its key or name. */
  holds: "agent" | "human" | "seat" | "unit";
  /** An answer of several names. */
  list: boolean;
  /**
   * How many names it is left with for one to go with nobody asked who takes
   * over: 0 where it may be without an answer.
   */
  needs: number;
  /** The words for the answer `none`, where the setting takes it. */
  none?: string;
}

export interface DerivedSeat {
  /**
   * The seat's authored path in the document (`units[0].roles[1]`). Carried by
   * the GUARDED config answers and omitted from the overview's projection,
   * which hands a reader no document to point into.
   */
  path?: string;
  handle: string;
  name: string;
  kind: string;
  /**
   * The authored path of the seat's effective home unit, "" at the root.
   * Omitted from the overview's projection with `path`: there, membership is
   * [DerivedUnit.seats].
   */
  unit_path?: string;
  /**
   * A root seat the engine moved into a unit because of its `unit:` reference.
   *
   * Absent wherever `path` is — the projection hands a reader no document to
   * have been moved in, so "not moved" would be an answer rather than an
   * absence. Read it as false.
   */
  placed_by_ref?: boolean;
  /** Handle of the primary manager, by the engine's own rule. "" when none. */
  manager: string;
  /** Handles of every seat that manages this one, in engine order. */
  managers: string[] | null;
  /** Handles of this seat's reports after expansion, explicit and automatic. */
  reports: string[] | null;
  /** The subset of `reports` added by lead auto-management. */
  auto_reports: string[] | null;
}

export interface DerivedUnit {
  /** Authored path; omitted from the overview's projection, as on a seat. */
  path?: string;
  /**
   * The unit's KEY — what a `manages:` entry and a seat's placement resolve.
   * `name` is prose and two units may share one, so a derived unit is matched
   * to its authored unit by this.
   */
  id: string;
  name: string;
  /** The EFFECTIVE type, after the engine's default. */
  type: string;
  /** Handle of the effective lead, declared or inherited. "" when it has none. */
  lead: string;
  lead_inherited: boolean;
  channel: string;
  channel_inherited: boolean;
  /** Handles of the direct members, after root seats were attached. */
  seats: string[] | null;
}

/**
 * One entry of a seat's or a unit's `schedules:`, as `org.Schedule` writes it.
 *
 * GUARDED, like everything else a seat's own configuration holds: it reaches
 * this client through the `config` query or through `/schedules`, never
 * through the anonymous org projection.
 */
export interface ScheduleSpec {
  name: string;
  cron: string;
  task: string;
  timezone?: string;
  /** A unit schedule's runner: the lead, or every member. */
  target?: string;
  /** Unset means ENABLED, so this is three-valued rather than a bool. */
  enabled?: boolean | null;
  timeout_seconds?: number;
  catchup?: boolean | null;
}

/** One declared schedule, as `schedule.Row` serialises it.
 *
 *  THE NAMES ARE THE SERVER'S. This type used to declare `scope`,
 *  `last_run` and `last_outcome`; the server sends `scope_type`, `scope_id`
 *  and `scope_name` and has no last-run field at all — the ledger is a
 *  separate answer — so three of its fields rendered as `undefined` on every
 *  row. */
export interface ScheduleRow {
  /** `role` or `unit`. */
  scope_type: string;
  /** The scope's IDENTITY, which is what the at-most-once ledger keys a fire
   *  on: a seat's agent id, or a unit's key. Opaque; read `scope_name` to
   *  show or link it. */
  scope_id: string;
  /** The same scope as a person reads it: the seat's handle, or the unit's
   *  key. Display and links only; nothing is filed under it. A seat the
   *  company no longer holds has no handle, and the engine sends its id. */
  scope_name: string;
  name: string;
  cron: string;
  /** The zone this schedule FIRES in, resolved by the engine: its own
   *  `timezone`, or the company's clock (ADR-0018) where it names none — so
   *  it is never empty, and a reader defaults nothing. */
  timezone: string;
  task: string;
  /** Empty for a role schedule, where a target is meaningless rather than
   *  defaulted — see `schedule.Row`. */
  target: string;
  enabled: boolean;
  /** The cap a run is held to: the engine's default where the schedule sets
   *  none, which `timeout_default` says. */
  timeout_seconds: number;
  /** True when the schedule writes no cap of its own and runs to the
   *  engine's default. */
  timeout_default: boolean;
  catchup: boolean;
  /** The seats a fire actually reaches, resolved from the scope and target. */
  runners: string[];
  /** ABSENT when there is no next fire: disabled, an expression that cannot
   *  be parsed, or a date the calendar never reaches. The engine used to send
   *  Go's zero instant here, which parses as a time two thousand years ago —
   *  so every "when next" read it as overdue. */
  next_run?: string;
  /** Why `next_run` is empty when the reason is a DEFECT rather than a choice
   *  — an unparseable cron, an unknown timezone. Empty for a healthy row and
   *  for a merely disabled one, so a blank cell is never the only symptom. */
  problem?: string;
}

/** One fire, from the schedules' replicated history: every data node's fires,
 *  each with what became of it.
 *
 *  `outcome` is what the scheduler recorded (`fired`, `fired_manually` for a
 *  run a person asked for now, off the cron, `skipped_catchup`,
 *  `skipped_paused` for a runner seat that was paused when the fire came due,
 *  or `skipped_held` for a company on hold when it came due),
 *  or `skipped_superseded` for a fire its seat did not run because a later
 *  fire of the same schedule ran in its place. None of them is a turn's
 *  outcome: nothing here can say a turn failed; the turn says that. */
export interface ScheduleRunRow {
  scope_type: string;
  /** See `ScheduleRow.scope_id`: the identity this fire is keyed on. */
  scope_id: string;
  /** See `ScheduleRow.scope_name`, resolved at read time from the company the
   *  node is running. */
  scope_name: string;
  schedule_name: string;
  /** The tick this fire stands for, as the dispatch ledger's own
   *  at-most-once key. */
  fire_label: string;
  target_handle: string;
  scheduled_at: string;
  fired_at: string;
  outcome:
    | "fired"
    | "fired_manually"
    | "skipped_catchup"
    | "skipped_paused"
    | "skipped_held"
    | "skipped_superseded"
    | "";
  trace_id: string;
  /** How many fires the row stands for, where the schedule skipped several in
   *  a row for one reason: the row's own fields are the last one's, and
   *  `since` is when the first was due. Both absent for a fire of its own. */
  count?: number;
  since?: string;
}

export interface SchedulesAnswer {
  schedules: ScheduleRow[];
  /** The cap a schedule that sets none runs to, as the engine holds it. */
  default_timeout_seconds: number;
  /** The COMPANY's newest fires by when each was due, capped across every schedule — so a company
   *  with twenty hourly ones fills this in a couple of hours. One schedule's
   *  own history is `schedule_runs`. */
  recent_runs?: ScheduleRunRow[];
}

/** One schedule's own history, newest first. */
export interface ScheduleRunsAnswer {
  scope_type: string;
  scope_id: string;
  scope_name: string;
  schedule_name: string;
  runs: ScheduleRunRow[];
  /** The page filled, so older fires are past it. */
  truncated: boolean;
}

// ---------------------------------------------------------------------------
// Health and fleet
// ---------------------------------------------------------------------------

export interface FleetNode {
  id: string;
  roles: string[];
  /**
   * How the node's broker takes part in the fleet's — derived from its own
   * `stream` block, never from its roles. `unknown` for a node advertising a
   * kind this build does not know (a newer build's).
   */
  broker: BrokerKind | string;
  labels?: Record<string, string> | null;
  /** What its machine is without of what agents that may run there need; absent where nothing is. */
  lacks?: (MachineThing & { seats: string[] })[];
  /** The lease's fencing token — node id plus a per-process suffix. */
  owner?: string;
  /** The seat-ownership protocol version this node speaks. */
  protocol?: number;
  /** A COUNT, not a list: which seats is `FleetAnswer.seats`. */
  seats: number;
  /** Seconds until this node's own lease expires. */
  expires_in?: number;
  /**
   * The epoch this node last ATTEMPTED, with `config_status` saying how that
   * went and `config_error` why it failed — never, by itself, the epoch it
   * runs: a node that refused the fleet's revision reports that revision's
   * epoch beside `error`, and goes on serving the one before it. Which revision
   * it runs is `config_serving_revision_id`; whether that is the fleet's is
   * `configStanding`'s question (`lib/configStanding.ts`).
   */
  config_epoch?: number;
  config_status?: string;
  config_error?: string;
  /**
   * WHICH revision this node last attempted, at `config_epoch` — which the
   * epoch does not say.
   *
   * Carried on the apply record for exactly this reason: a fleet view is read
   * while nodes are mid-transition, and a node still on the previous revision
   * is what an operator is looking for. Whether the attempt took is
   * `config_status`; what the node runs is `config_serving_revision_id`.
   */
  config_revision_id?: string;
  /**
   * The revision this node's engine RUNS: the one its last successful apply
   * installed, or the one it booted on; empty while it runs none. A node that
   * refused the fleet's revision goes on serving the one before, and this is
   * the field an operator reads to see which.
   *
   * NOT "IT DIFFERS FROM `config_revision_id`" AS THE TEST FOR A REFUSAL: a
   * refused re-activation of the revision a node already runs — the
   * credential-rotation gesture — names one revision in both, and read that
   * way a refused rotation is a node that converged. `config_status` (`error`
   * or `degraded`) is what says the attempt was refused; this says what runs
   * regardless (`coord.NodeApply.Serving`).
   */
  config_serving_revision_id?: string;
  /**
   * The revision this node would COME BACK ON if it restarted now: its boot
   * row's, as its reconciler last read or wrote it. Absent from a node that
   * boots on nothing — one whose own database is discarded at every start, one
   * that has never applied a revision and holds no offline choice, and a build
   * older than the field — and never absent because the row could not be read.
   *
   * A THIRD FACT, not a reading of `config_serving_revision_id`: what a node
   * boots on moves only once an apply has SUCCEEDED, and that write is local
   * and best effort, so while a failed one is retried the node runs a revision
   * it would not start on and the two names differ (`coord.NodeApply.Boots`).
   */
  config_boot_revision_id?: string;
  /**
   * The epoch this node last APPLIED — its reconciler's own progress, the
   * fleet view's copy of the `applied_epoch` its health push carries — beside
   * `config_epoch`, the one it last ATTEMPTED. The two differ exactly when
   * `config_status` says that attempt failed: a node that applied 5 and
   * refused 6 reports `config_epoch` 6 and this 5, and only this says the
   * epoch it runs. A save is judged on a node by comparing the saved epoch
   * with this, as the node's own push is judged (`coord.NodeApply.Applied`).
   *
   * ABSENT, never 0, from a node that has applied nothing since it started —
   * it runs what it booted on, or nothing — and from a build older than the
   * field: a 0 is an epoch a comparison would read.
   */
  config_applied_epoch?: number;
  config_reported_at?: string;
  /**
   * How far this node's state-log appliers have come up — `ready` of `total`,
   * one per registered domain.
   *
   * A DIFFERENT QUESTION FROM THE EPOCH: a node can hold the current revision
   * and still be replaying the log the state is derived from, and only one of
   * those makes its seats servable. `internal/coord/nodestatus.go` says where
   * the fact belongs — "where an operator asking why is the new node holding
   * nothing can see it, which is the fleet view" — and it writes TWO integers
   * rather than a bool because "3 of 5" and "0 of 2" are the readings that
   * have to be told apart.
   *
   * ABSENT RATHER THAN ZERO. The node publishes them only once the total is
   * non-zero, so absent is "this node is not saying", never "nothing is
   * ready" — the same rule `in_flight` follows.
   */
  appliers_ready?: number;
  appliers_total?: number;
  /**
   * How many turns are running on this node, off its presence heartbeat.
   * ABSENT, never 0, when its last heartbeat carried no status, and present on
   * every heartbeat that carried one: a published status always states it,
   * beside `draining`. So it also says whether a status was published at all,
   * which is how an absent `posture` is read.
   */
  in_flight?: number;
  draining?: boolean;
  started_at?: string;
  /**
   * The node's config posture, its control plane's own word: `serve`, `wait`,
   * `shed`, `isolated` or `stuck`.
   *
   * ABSENT FOR ONE OF TWO REASONS, which `in_flight` tells apart. With it
   * present, the node could not read its control plane on its last heartbeat
   * and published the rest of its status without a posture, rather than
   * broadcast the `serve` its readiness probe falls back to
   * (`coord.NodeStatus.Posture`). With it absent too, that heartbeat carried
   * no status at all.
   */
  posture?: string;
  /**
   * The alarms firing on this node, as its own table found them at its last
   * beat — the longest-standing first. ABSENT RATHER THAN EMPTY on a node
   * that has evaluated no table (one running no state log, or mid-boot): an
   * empty list is a node that looked and found nothing. One about a model, a
   * tool server or another node is none of its own: `FleetAnswer.alarms`.
   */
  alarms?: FleetNodeAlarm[];
  /**
   * What the machine under this node is doing, as the node measured it within
   * the last minute. ABSENT from a node that is not saying: one that has just
   * started, or whose record could not be read.
   */
  machine?: MachineReading;
}

/**
 * What a node's machine is doing: `machine.Reading`. A figure the machine does
 * not give is ABSENT, never zero.
 */
export interface MachineReading {
  /** When the node measured it, by the node's own clock. */
  at: string;
  cpu?: MachineCPU;
  memory?: MachineMemory;
  volumes?: MachineVolume[];
  network?: MachineNetwork;
  pressure?: MachinePressure;
  crewlet?: MachineCrewlet;
  system?: MachineSystem;
}

/** What a node keeps on a volume. */
export type MachineHolding = (typeof MACHINE_HOLDINGS)[number];

/** One filesystem the node writes to. */
export interface MachineVolume {
  /** Where it is mounted, or the directory on it held to a quota of its own. */
  mount: string;
  /** What the node keeps on it; a newer build's may name one this build does not. */
  holds: (MachineHolding | string)[];
  total_bytes: number;
  used_bytes: number;
  /** What the node may still write: less than the rest where some is kept for root. */
  free_bytes: number;
  /** By everything on its disk. */
  read_bytes_per_second?: number;
  written_bytes_per_second?: number;
}

/** What crossed the machine's network, loopback left out. */
export interface MachineNetwork {
  in_bytes_per_second: number;
  out_bytes_per_second: number;
}

/** What Crewlet itself uses of the machine. */
export interface MachineCrewlet {
  engine?: MachineShare;
  /**
   * The boxes its agents' runs work in together, and those a change is checked
   * in. ABSENT where the node could not list them, never none.
   */
  runs?: MachineShare & { count: number };
  checks?: MachineShare & { count: number };
  /** The boxes that hold the most memory, that one first: fewer than the two counts say, on a node with many. */
  boxes?: MachineBox[];
}

/** One box on the machine with something running in it. */
export interface MachineBox extends MachineShare {
  box: string;
  /** The seat whose run works in it, by its handle, and that run's turn. */
  agent?: string;
  turn_id?: string;
  /** The name of the check it is for, where it is no run's. */
  check?: string;
}

/** What the machine runs, and since when it has been up. */
export interface MachineSystem {
  os?: string;
  kernel?: string;
  arch?: string;
  booted_at?: string;
}

/** How long a stretch of a machine's history one answer is of. */
export type MachineWindow = (typeof MACHINE_WINDOWS)[number];

/** From when until when what a machine did is kept. */
export interface MachineStretch {
  from: string;
  until: string;
}

/** `GET /fleet/history`: every node whose machine has a history, gone or not, the last heard of first. */
export interface MachineHistoriesAnswer {
  nodes: (MachineStretch & { node: string })[];
  /** Every one there is, where the list stops short of it. */
  total: number;
}

/** One figure at each step of a history, null where no reading of that step had it. */
export type MachineColumn = (number | null)[];

/** What each step's readings had of a figure on average, and the highest of them. */
export interface MachineLine {
  average: MachineColumn;
  highest: MachineColumn;
}

/** [MachineShare] over the steps. */
export interface MachineShareLines {
  cores?: MachineLine;
  memory_mib?: MachineLine;
}

/**
 * `GET /fleet/history/{node}`: what a node's machine did, in steps
 * (`queries.MachineHistory`). EVERY LIST IS AS LONG AS `at`, which leaves out a step
 * with no reading; a figure no step had is ABSENT. Units are [MachineReading]'s but
 * for a size, which is in MiB; `cores`, `room_mib` and `swap_total_mib` are the least
 * there was in a step.
 */
export interface MachineHistoryAnswer extends MachineStretch {
  node: string;
  step_seconds: number;
  /** All there is of this machine, however little of it this stretch shows. */
  kept: MachineStretch;
  /** When each step began. */
  at: string[];
  readings: number[];
  cpu?: {
    cores?: MachineColumn;
    used?: MachineLine;
    iowait?: MachineLine;
    steal?: MachineLine;
    load_average?: MachineLine;
  };
  memory?: {
    room_mib?: MachineColumn;
    used_mib?: MachineLine;
    swap_total_mib?: MachineColumn;
    swap_used_mib?: MachineLine;
  };
  network?: { in_bytes_per_second?: MachineLine; out_bytes_per_second?: MachineLine };
  pressure?: { cpu?: MachineLine; memory?: MachineLine; io?: MachineLine };
  crewlet?: {
    engine?: MachineShareLines;
    runs?: MachineShareLines & { count?: MachineLine };
    checks?: MachineShareLines & { count?: MachineLine };
  };
  volumes?: {
    mount: string;
    holds: (MachineHolding | string)[];
    room_mib?: MachineColumn;
    used_mib?: MachineLine;
    read_bytes_per_second?: MachineLine;
    written_bytes_per_second?: MachineLine;
  }[];
}

/** One alarm firing on a node, as the fleet's node row carries it. */
export interface FleetNodeAlarm {
  kind: string;
  /** The kind's words for a company owner; absent for a kind this build does not raise. */
  title?: string;
  person?: string;
  /** When it was raised, empty where the node did not say. */
  since: string;
}

/** An alarm about one model, tool server or node, as the fleet answer lists it. */
export interface FleetCompanyAlarm {
  kind: string;
  /** Which one: the model's key, the tool server's name, or the node's id. */
  name: string;
  /** When the first node to find it did. */
  since: string;
  /** What `name` names, and the kind's words for a company owner; absent for a kind this build does not raise. */
  about?: "model" | "tool_server" | "node";
  title?: string;
  person?: string;
}

/**
 * The fleet answer's object-store block — `queries.FleetObjects`.
 *
 * THE ENGINE'S OWN RENDERING IS THIS SCREEN'S FIXTURE: the card's suite reads
 * `internal/api/testdata/objects_answer.json`, which the Go renderer writes,
 * so a field renamed on either side fails a test until the other follows it.
 */

/** One of [OBJECTS_STATES]. */
export type ObjectsState = (typeof OBJECTS_STATES)[number];

/**
 * Another company's collector in the place where this company's works, which deletes nothing there
 * for as long: what it doesn't know may be the other's file.
 */
export interface ObjectsHeld {
  /** When it was last there. */
  left: string;
  /** When this company's deletes again, unless it comes back. */
  until: string;
  /** Whether both work there now, rather than one after the other. */
  beside: boolean;
}

/** One collection pass: what the store held, and what no row named any more. */
export interface ObjectCollect {
  at: string;
  /** Listed the whole store and judged every object old enough to judge. */
  completed: boolean;
  listed: number;
  /** Past the day's grace, and so judged. */
  aged: number;
  deleted: number;
  referenced: number;
  /** Objects that no row names, which it left there for the sake of `held`. */
  kept: number;
  /** Another company's collector that works in the same place; absent where none does. */
  held?: ObjectsHeld;
  /** Uploads begun more than a day ago and never finished, abandoned. */
  abandoned: number;
  /** Why the pass stopped judging; absent when it ran in full. Its counts stand either way. */
  skipped?: string;
  /** What kept the pass from abandoning unfinished uploads; the collection stands. */
  sweep_error?: string;
  error?: string;
}

/**
 * One of [OBJECT_FINDINGS]: what the audit found of a file it cannot count on
 * reading.
 */
export type ObjectFinding = (typeof OBJECT_FINDINGS)[number];

/** One file whose bytes the store cannot give back. */
export interface ObjectMissingFile {
  /** The object the file's row names. */
  object: string;
  /** The file, as `PROJECT/path`. */
  named_by: string;
  /** What the audit found of it. */
  finding: ObjectFinding;
}

/** What an audit that ran to its end found. */
export interface ObjectFindings {
  at: string;
  /** Over an estate that was complete; when false the counts are floors. */
  completed: boolean;
  referenced: number;
  missing: number;
  damaged: number;
  unanswered: number;
  /**
   * The first hundred files that cannot be read; `missing` + `damaged` +
   * `unanswered` is the whole count.
   */
  missing_files?: ObjectMissingFile[];
}

/** The last audit attempt: every object a live (required) row names, asked of the store. */
export interface ObjectAudit {
  at: string;
  /** Asked about every named object, over an estate that was complete. */
  completed: boolean;
  referenced: number;
  missing: number;
  damaged: number;
  unanswered: number;
  error?: string;
  /**
   * What the last audit to run to its end found — this attempt, or the one
   * before it when this one failed. Absent before any has.
   */
  found?: ObjectFindings;
}

/** The collector's last report, every field but the passes present. */
export interface ReportedObjects {
  state: "reported";
  /** `nats`, or `s3:<endpoint>/<bucket>/<prefix>` — the store the fleet agreed on. */
  backend: string;
  /** The data node that ran the passes. */
  node: string;
  /** Absent until a pass of that kind has ended. */
  collect?: ObjectCollect;
  audit?: ObjectAudit;
}

/**
 * Where the company's files are kept, and what the collector last found.
 *
 * THREE STATES NAMED APART rather than folded into an empty report: a store
 * that would not give the record up, a fleet whose collector has not reported
 * yet, and a report.
 */
export type FleetObjects = { state: Exclude<ObjectsState, "reported"> } | ReportedObjects;

/**
 * The state log's retention document, as `crewlet retention status --json` and
 * `GET /worklet/retention` both serve it.
 *
 * MIRRORS `statelog.Report` FIELD FOR FIELD, deliberately. It is one wire
 * contract with three readers — a CLI, a script and this screen — and a shape
 * restated loosely here would be a fourth idea of what the answer is.
 */
export interface RetentionReport {
  v: number;
  node_id: string;
  at: string;
  backup_owner?: string;
  domains: RetentionDomain[];
  nodes: RetentionNode[];
  /**
   * False means the node block is what could be READ of the fleet rather than
   * the fleet. An empty list is otherwise two different answers — "this fleet
   * has no nodes", which cannot happen, and "coordination could not be
   * listed", which happens during exactly the outage somebody is reading this
   * during.
   */
  register_readable: boolean;
  /** What didn't answer the node, absent where everything did. */
  unread?: RetentionUnread[];
  /** False means that the node couldn't tell which nodes are live or away: a
   *  row that says neither is no answer then. */
  presence_readable: boolean;
  /**
   * The level the node SERVED this document at, which is what keeps a
   * replication answer inside the read-level contract rather than exempt from
   * it. Nobody chooses it, on any surface: `stale` while the node could
   * measure its own distance from the log, `consistent_prefix` when it could
   * not — because `stale` is a claim about AGE and an unmeasured lag cannot
   * make one. Anything but `stale` is rendered, since a document that cannot
   * claim an age otherwise looks exactly like one that can.
   */
  read_level?: ReadLevel;
  snapshots: RetentionSnapshot[];
  replica: RetentionReplica;
  /** The old blocks of stream copies the node's broker took anew. Absent when it keeps none, `kept_until` where it runs alone. */
  set_aside?: { stream: string; dir: string; kept_until?: string }[];
  /** The copies nobody could tell of for ten minutes whether they are whole. Absent when there is none. */
  uncompared?: { stream: string; beside: string; since: string; why: string }[];
  /** What the node keeps of copies that were whole beside its broker's own files, in one sum. Absent when it keeps none. */
  last_whole?: {
    streams: number;
    bytes: number;
    dirs: string[];
    kept_until?: string;
    given_up: number;
  };
  alarms: RetentionAlarm[];
}

/** One registered domain's row. */
export interface RetentionDomain {
  domain: string;
  stream: string;
  generation: number;
  replay: string;
  first_seq: number;
  last_seq: number;
  bytes: number;
  max_bytes?: number;
  /** On a log that claims identity, the top of `max_bytes` kept for the
   *  records that install or lift a gate, so an eviction still lands on a log
   *  full for everything else. ABSENT on a log that keeps none. */
  reserve_bytes?: number;
  /** Of the ceiling ORDINARY writes are held to — `max_bytes` less
   *  `reserve_bytes`. ABSENT when the broker could not be asked — which is not
   *  zero headroom. */
  headroom_fraction?: number;
  /** What the log took in over the trailing day — the rate `log_ceiling_short`
   *  holds the ceiling against `min_age` of. ABSENT where nothing was measured
   *  (a compacted log, one in its first two days, a node whose trim has not
   *  ticked), and `0` only for a log that took in nothing: the two are
   *  opposite facts and must never share a rendering. */
  bytes_per_day?: number;
  /** Everything below it may already be gone; it never moves down within a
   *  generation. Meaningful only where `trim_floor_state` is `published`. */
  trim_floor: number;
  /** What the last tick concluded may be removed — zero while blocked.
   *  Meaningful only where `trim_floor_state` is `published`. */
  trim_to: number;
  /**
   * Whether the floor, the conclusion, the terms and the blocking term are a
   * conclusion at all. After every reanchor the trim has concluded nothing
   * about the adopted stream until its first tick on it, and that row read
   * as "floor 0 · advancing" — about a trim that had looked at nothing.
   */
  trim_floor_state: RetentionTrimFloorState;
  /** An EMPTY LIST where nothing is concluded — never null. */
  terms: RetentionTerm[];
  blocked_by?: RetentionTermName;
  blocked_since?: string;
  /** Why the answering node refuses every read of this domain right now, and
   *  which finding is behind a `wrong_stream`. ABSENT while it serves them. */
  not_ready?: RetentionRefusal;
  /** Why it refuses this domain's WRITES while serving its reads — a peer's
   *  rows hold records the log lost (`log_truncated`) or, on the log of emails,
   *  email isn't stopped yet for what it lost, or the node can't tell whether
   *  it lost any (`floor_unknown`). */
  writes_refused?: RetentionRefusal;
  /** While the answering node finds that the log lost records some node's rows
   *  hold: how far each node's rows reach on it. ABSENT otherwise. */
  lost_records?: RetentionRowsReach[];
  /** What the answering node left out because it builds on what a re-anchor gave
   *  up, by the generation that was opened after it was written, the newest
   *  first. ABSENT where nothing was. */
  left_out?: RetentionLeftOut[];
  /** The sentence a blocked trim leads with. */
  prose?: string;
  /** The snapshot loop's OWN skip reason — a different problem from a blocked
   *  trim, with a different remedy, which is why it is its own field. */
  snapshot_blocked_by?: string;
  /**
   * The answering node could not read this log's evictions when it assembled
   * the report — a failed store read, or the replicated estate closed for an
   * adoption's rename or a shutdown. An unread log contributes no tombstone,
   * so every node reads as NOT evicted there: a guess, not a fact, and never
   * proof that a node was readmitted. ABSENT when they were read.
   */
  evictions_unreadable?: boolean;
  /**
   * When the backup this log's trim counts was taken: the newest verified
   * point the `backup_floor` policy counts that covers this log's stream — a
   * node's copy, or the operator's acknowledgement of this log. ABSENT where
   * none covers it, which is the state the backup term blocks on and
   * `backup_age` names, per log.
   */
  backup_at?: string;
}

/** The changes left out that were made before one generation was opened, and the newest of them. */
export interface RetentionLeftOut {
  generation: number;
  count: number;
  newest: {
    seq: number;
    kind: string;
    subject: string;
    writer?: string;
    op_id?: string;
    stored_at: string;
  };
}

/** How far one node's rows reach on a log that lost records. */
export interface RetentionRowsReach {
  node_id: string;
  seq: number;
  /** Kept open, so a standing a newer node names is shown rather than dropped. */
  rows: RetentionRowsStanding | (string & {});
  /** The one that reaches furthest of those holding what the log lost. No node
   *  is while another had read further than that one's rows reach, or stands `unread`. */
  furthest: boolean;
  /** How far the node had read, where its rows hold less now. ABSENT elsewhere. */
  read?: number;
}

/** Why the answering node refuses a domain. */
export interface RetentionRefusal {
  /** A read refusal (`wrong_stream`, `stalled`, …) or a write refusal (`log_truncated`). */
  code: string;
  /** Kept open, so a cause a newer node names is shown rather than dropped. */
  causes?: (RetentionIdentityCause | (string & {}))[];
  /** The sentence the refusal carries everywhere else it is met. */
  detail: string;
}

/**
 * A term's value made explicit: read, unreadable, not applicable, or read and
 * binding nothing.
 *
 * `unbounded` is the one that is not about readability. A term permitting
 * everything — no hold pins the log, a solo fleet takes no snapshots — has a
 * sequence of 2^64-1 inside the engine, which is the identity for the minimum
 * the trim takes and not a position at all. It used to arrive here as `ok`
 * with that number on it, and the screen printed `18446744073709552000` beside
 * the term's own prose saying nothing was pinning anything — not even the
 * right digits, since a JSON number is a float64.
 */
export type RetentionTermState = "ok" | "unknown" | "n/a" | "unbounded";

export interface RetentionTerm {
  name: RetentionTermName;
  state: RetentionTermState;
  /** Meaningless unless `state` is "ok", and zero in every other state. */
  seq?: number;
  detail?: string;
  /** On every term. The screens print it for the term holding the trim, or
   *  setting its floor, which is the one an operator acts on. */
  remedy: string;
}

export interface RetentionNode {
  node_id: string;
  /** Counted means the trim waits for it; live means it holds a lease right
   *  now. INDEPENDENT: counted-and-not-live is the node pinning the log, and
   *  live-and-not-counted is one inside its eviction fence window. */
  counted: boolean;
  live: boolean;
  /** What it does where it takes no work and still runs or comes back, or that
   *  somebody stopped it, ABSENT otherwise. It has the last word over `live`. */
  away?: RetentionNodeAway;
  /** How far somebody's removal of it is, ABSENT for a node that nobody removed.
   *  The engine refuses to readmit it by itself: it is had back whole. */
  removal?: NodeRemoval["step"];
  /** ABSENT for a node that is live and has never reported, which renders as
   *  "counted, no position yet" rather than as a node at position zero, and
   *  for one whose row can't be read. */
  at?: string;
  /** Its row in the positions register can't be read, damaged or a newer
   *  build's: nobody can tell where it stands. ABSENT otherwise. */
  row_unreadable?: boolean;
  domains?: Record<string, RetentionNodeDomain>;
  evicted?: RetentionEviction;
  /** Each log that it is evicted from where that isn't all of them, ABSENT
   *  otherwise: those drop what it writes. */
  evicted_on?: string[];
}

/** The part of its entry in `GET /fleet`'s `away` that says what the node does. */
export interface RetentionNodeAway {
  reason: AwayNode["reason"];
  state: AwayNode["state"];
  failed?: Pick<AwayFailure, "tries" | "since">;
}

export interface RetentionNodeDomain {
  /** NULL, as `seq` and `applied_through` are, where the node can't say how
   *  far its rows have the log: its database is damaged there. */
  generation: number | null;
  seq: number | null;
  /** BESIDE seq, never instead of it: a node applying nothing while its
   *  position advances looks identical to a caught-up one from either alone. */
  applied_through: number | null;
  /** Whether `seq` compares with the log's at all. */
  generation_state: RetentionGenerationState;
  /** ABSENT rather than zero when the stream could not be read — and for a
   *  position from another generation, whose sequence is in another space. */
  lag?: number;
  deferred?: number;
  /** The node's own report that the log holds another record at its
   *  checkpoint than the one it consumed there. */
  log_diverged?: boolean;
  /** The stream its rows are keyed to, and the record its checkpoint stands
   *  on — what a reanchor weighs. ABSENT where the node did not publish them. */
  stream_created_at?: string;
  checkpoint_stored_at?: string;
}

export interface RetentionEviction {
  by: string;
  at: string;
  /** When the trim stops counting the node — one fence window after the
   *  gesture. Printed because the gesture is NOT immediate, and an operator
   *  who does not know that reads the unchanged watermark as a failure. */
  effective_at: string;
  effective: boolean;
}

export interface RetentionSnapshot {
  node_id: string;
  /** Absent when the node holds none, in which case `skip` says why. */
  domains?: Record<string, number>;
  at?: string;
  bytes?: number;
  /** The loop's own reason for holding none, which is what turns "node-4
   *  none" into an answer. */
  skip?: string;
}

export interface RetentionReplica {
  store_bytes: number;
  projected_join_seconds: number;
  rejoin_window_seconds: number;
  /** Why the store couldn't be measured: the two figures of it say nothing then. */
  store_unmeasured?: string;
}

/** What alarms are judged by and didn't answer the node: `statelog.UnreadReport`. */
export interface RetentionUnread {
  source: string;
  /** When the node's heartbeat first missed it, absent where only this report has. */
  since?: string;
  /** Its alarms are judged on what it last said. Otherwise they stand as they stood. */
  kept: boolean;
  /** Every alarm judged by it, standing or not. */
  alarms: string[];
}

/**
 * One standing alarm: `statelog.Alarm`. ONE PER KIND, whatever number of logs
 * it stands on, which is why its length is the health envelope's count.
 */
export interface RetentionAlarm {
  kind: string;
  /** What is wrong, for a company owner: the same for every alarm of the kind. */
  title: string;
  /** What it affects and what to do, in a sentence or two; `detail` and `remedy` are the operator's. */
  person: string;
  /** The measurement, or the most pressing log's where it stands on several. */
  detail: string;
  remedy: string;
  /**
   * Every measurement the alarm stands on, each naming the logs it was taken
   * on. Under `backup_age` these are the logs whose own counted backup is
   * missing or older than the policy — each log is acknowledged and aged on
   * its own — and one of them the backup term has held past its replay window
   * carries the term there, raising no `trim_blocked` of its own. Absent for a
   * node-wide condition.
   */
  domains?: RetentionAlarmDomain[];
  /**
   * Everything the alarm stands on where it is about one model, tool server or node: which
   * one, what was measured of it, and since when. Absent for every other alarm.
   */
  entries?: { key: string; detail: string; since?: string }[];
}

/**
 * One measurement an alarm stands on, and the logs it was taken on:
 * `statelog.AlarmDomain`. ONE LOG where a term is set, since a held trim's
 * instant and count are its own; EVERY LOG MEASURED IN THE SAME WORDS
 * otherwise, so a missing backup arrives once, naming every log,
 * and is drawn once.
 */
export interface RetentionAlarmDomain {
  /** The logs, in the report's own order: never empty. */
  domains: string[];
  detail: string;
  /** The trim term holding this log, where the alarm is about its trim: under
   *  `trim_blocked`, and under `backup_age` for a hold folded there. */
  term?: RetentionTermName;
  /** When this log's trim stopped advancing. */
  since?: string;
}

/**
 * What a retention gate answered once the gesture was past its judgement: ONE
 * GESTURE over every identity-claiming log, answered per log.
 *
 * The shape is `api.GateAnswer`, and the fixtures this dashboard's suite
 * renders it from are the engine's own rendering
 * (`internal/api/testdata/gate_answer.json`) — the dialog read a top-level
 * `outcome` for as long as the route had stopped writing one, on fixtures it
 * had typed itself, and rendered every gesture as "no acknowledgement".
 */
export interface RetentionGateResult {
  node: string;
  evicted: boolean;
  /** The GESTURE's operation id — what finishes it, sent back unchanged. */
  op_id: string;
  /** Whether every log holds the record durably (`applied` or `pending`). */
  complete: boolean;
  /** As of when it is known what the evicted node had read, or that it isn't,
   *  in a sentence. Of a readmission, the refusal that the force flag went
   *  past and what it costs, absent where it went past nothing. */
  gives_up?: string;
  domains: RetentionGateDomain[];
}

/** One log's answer to a gate gesture. */
export interface RetentionGateDomain {
  domain: string;
  stream: string;
  /** This log's own operation, derived from the gesture's. */
  op_id: string;
  /**
   * The write's three-valued outcome (the state log's), ABSENT when `error` is set: a
   * refusal is not one of the three. `applied` is durable AND in this node's
   * rows; `pending` is durable at the position and unapplied HERE; `unknown`
   * may or may not be on the log.
   */
  outcome?: "applied" | "pending" | "unknown";
  /**
   * Set on an `unknown` THIS node cannot settle: its operation ledger may
   * have lost the row the operation needs, so it published nothing and
   * answers the same gesture the same way every time. Its remedy is another
   * node (`other_node`), never Finish here.
   */
  unvouched?: boolean;
  /** Where the record is durable — ABSENT for `unknown`, which has none: a
   *  zero position would read as a record at the log's origin. */
  position?: { stream: string; generation: number; seq: number };
  /** What the evicted node had read of this log that the log doesn't hold,
   *  and its eviction gives up, in a sentence. Absent where there is none. */
  gives_up?: string;
  /** What a re-anchor on the node that answers gives up of what the log HOLDS, once
   *  the node is evicted, in a sentence. Not the eviction's own price. */
  reanchor_gives_up?: string;
  /** Why the log gave no outcome, and the refusal's name (`log_full`,
   *  `evicted`, …) where it was a refusal. */
  error?: string;
  reason?: string;
  /**
   * What to do about a log the gesture did not finish — values of
   * [GATE_ACTIONS], kept as strings so an action a newer node sends is shown
   * rather than dropped — and the sentence saying why, naming no surface's
   * controls. Both absent on a finished log.
   */
  actions?: string[];
  hint?: string;
  /** Beside the action `name_record`, each record to name to go past it. */
  past?: string[];
}

/**
 * What evicting a node comes to (`POST /worklet/retention/evict/{node}?dry_run=true`),
 * in the words its own answer then has. Nothing is written for it.
 */
export interface RetentionEvictionCheck {
  node: string;
  gives_up?: string;
  /** Whether all of it was read: only then does a log that names nothing lose
   *  nothing that is known. */
  all_read: boolean;
  domains: Pick<RetentionGateDomain, "domain" | "stream" | "gives_up" | "reanchor_gives_up">[];
}

/** What a seat's last runs used, a figure read of none of them absent. */
export interface SeatLastRuns {
  /** How many: at most ten, none older than seven days. */
  count: number;
  /** What one kept busy on average. */
  cores?: number;
  most_cores?: number;
  most_memory_bytes?: number;
}

export interface FleetSeatLease {
  handle: string;
  /** The node holding it. `owner` beside it is the fencing token, not an id. */
  node: string;
  owner?: string;
  epoch?: number;
  expires_in?: number;
  /**
   * Since when `node` has held it: the tenure's start (RFC 3339, UTC, the
   * coordination store's clock), which a renewal does not move.
   */
  acquired_at: string;
  /** Absent where nothing was measured of any. */
  last_runs?: SeatLastRuns;
}

/** So much of what a quota allows, taken by anything it counts. */
export interface QuotaTaken {
  used: number;
  hard: number;
}

/** What the quota on the boxes' namespace holds them to, what it does not limit absent. */
export interface BoxQuota {
  pods?: QuotaTaken;
  /** What the boxes ask the cluster to set aside for them. */
  requests_cores?: QuotaTaken;
  requests_memory_bytes?: QuotaTaken;
  /** The most they may each use, added up. */
  limits_cores?: QuotaTaken;
  limits_memory_bytes?: QuotaTaken;
}

/** The boxes on Kubernetes together (`coord.BoxPods`), as the node that counts them read them. */
export interface BoxPods {
  at: string;
  runs: number;
  checks: number;
  /** Ask Crewlet's, one of which may stand ready for the next question. */
  questions: number;
  /** How many of those the cluster has measured, which are the ones that follow. */
  measured: number;
  /** Absent where boxes are open and none is measured. */
  cores?: number;
  memory_bytes?: number;
  /** Absent where it could not be read, and empty where nothing limits them. */
  quota?: BoxQuota;
}

export interface FleetDutyLease {
  duty: string;
  node: string;
  expires_in?: number;
}

/** The fleet's activation pointer as the fleet answer renders it. */
export interface FleetActivation {
  epoch: number;
  revision_id: string;
  /** RFC 3339, or empty where the pointer carried no instant. */
  at: string;
  summary: string;
}

/**
 * Where a seat may run, as the engine's `placement.SeatPlacement` crosses the
 * wire: an exact node id, required node labels, or both (ANDed). A half the
 * seat does not constrain has no key.
 */
export interface FleetPlacement {
  node?: string;
  labels?: Record<string, string>;
}

/**
 * Something of a node's machine that agents need (`placement.Thing`): a cell that a run is made in, a
 * program that the engine (`program`) or a run on its host (`box-program`) starts, or what signs a model in.
 */
export interface MachineThing {
  kind: "cell" | "program" | "box-program" | "sign-in" | (string & {});
  name: string;
}

/** An agent seat that runs nowhere and that no live node takes, with why. */
export interface UnplaceableSeat {
  handle: string;
  /** Where it may run. */
  placement?: FleetPlacement;
  /** What keeps it from each live node that this names; absent where it names none. */
  missing?: { node: string; lacks: MachineThing[] }[];
  /** The node it was on and waits for, where no live node is signed in for its work. */
  waits_for?: string;
  /** The live nodes that could run it, where none of them takes an agent now. */
  closed?: string[];
}

export interface FleetAnswer {
  nodes: FleetNode[];
  seats: FleetSeatLease[];
  duties: FleetDutyLease[];
  unplaceable: UnplaceableSeat[];
  unmanned_roles: string[];
  /** The nodes that take no work now, in the order they were told. */
  away: AwayNode[];
  /** Those that somebody removed, and hasn't had back all the way, in the order of that. */
  removals: NodeRemoval[];
  /** The servers that join, in the order their codes were made. */
  joins: NodeJoin[];
  this_node: string;
  /**
   * The epoch every node is meant to converge on. A number, not an id: which
   * revision it stands for is `activation`. 0 when there is no activation or
   * it could not be read.
   */
  target_epoch: number;
  /**
   * The activation `target_epoch` is — which revision, activated when, with
   * the summary whoever activated it wrote. Read in the same read as the
   * epoch, so the two never describe different activations. NULL when nothing
   * has been activated or the pointer could not be read: there is then no
   * target, and no node is behind one.
   */
  activation?: FleetActivation | null;
  /** Where the company's files are kept; absent where the node reads no record. */
  objects?: FleetObjects;
  /** Absent where no node counts any, and where none could read them. */
  box_pods?: BoxPods;
  /**
   * The alarms about the company's models, tool servers and nodes, each once
   * whichever nodes found it, the longest-standing first. ABSENT RATHER THAN EMPTY
   * where no node has judged them: an empty list is one that found nothing.
   */
  alarms?: FleetCompanyAlarm[];
  /** How many more there are than the nodes' records name; absent where they name them all. */
  alarms_more?: number;
}

// ---------------------------------------------------------------------------
// Knowledge
// ---------------------------------------------------------------------------

export interface KnowledgeHit {
  id: string;
  title: string;
  url: string;
  container: string;
  snippet: string;
  /**
   * What of the title and the page the query matched, as they write it: a word
   * in the form written there, a name typed whole. What a screen marks in them.
   */
  matched: string[];
  updated_at: string;
}

/**
 * Why a knowledge search did not run. `""` means it ran. Widened to `string`
 * because the engine may learn a reason this build does not know, and an
 * unknown one must render as its prose `note` rather than crash the screen.
 */
export type KnowledgeReason =
  | ""
  | "no_company"
  | "no_backend"
  | "no_scope"
  /** The backend keeps a local index and it is still catching up. NOT the
   *  same fact as an empty result: on a freshly joined node this is true for
   *  the whole first index build, and rendering it as "nothing found" tells a
   *  reader the company has written nothing down. */
  | "building"
  /** The caller holds Worklet and not Doclet: the knowledge base is not
   *  theirs to search, so nothing was searched, which is never "nothing
   *  matched". The dashboard asks the question only with Doclet access
   *  (`lib/useSearchQuery.ts`), and draws this for an answer that raced an
   *  access change. */
  | "no_access"
  | (string & {});

/**
 * What a ranked search covered, on `knowledge` and `work_search` alike: the
 * fleet it was divided across, and how many of the corpus's buckets no answer
 * covered. A search that did not run, or whose backend did not answer, covers
 * no node: `nodes` is empty and `complete` false.
 */
export interface SearchCoverage extends Coverage {
  buckets_missing: number;
}

export interface KnowledgeAnswer {
  backend: string;
  query: string;
  hits: KnowledgeHit[];
  /** False when the search did not run at all; `reason` says which state. */
  available: boolean;
  /**
   * The state, as a value to branch on. Never branch on `note` — it is prose
   * for a person and free to be reworded — and never infer the state from
   * `backend`, which is empty for "no backend" and "no company" alike.
   */
  reason: KnowledgeReason;
  /** Why the search did not run, for a person to read; empty when it ran. */
  note: string;
  coverage: SearchCoverage;
}

// ---------------------------------------------------------------------------
// Worklet and Doclet
// ---------------------------------------------------------------------------
//
// These are the engine's OWN backends. A company on other apps has
// none of these questions registered at all, and the screens say so rather
// than drawing an empty board. Every field here is the Go type's own JSON
// tag; the wire shape is the `worklet` and `doclet` packages' own types (for
// example [worklet.TaskDetail], [doclet.Summary] and [doclet.Detail]),
// serialised as they stand.

/** The tracker's SIX statuses. `blocked` is deliberately not among them: a
 *  blocker is DATA a badge and a filter read, carried beside the status on
 *  `WorkSummary.blocked`, because a task can be both in progress and blocked
 *  and a single field cannot say so. There is no `close_reason` either —
 *  `cancelled` IS "finished without being delivered", which is what keeps it
 *  invisible to a delivery count with no second value to keep in step. */
export type WorkStatus =
  "todo" | "in_progress" | "in_review" | "done" | "cancelled" | "closed" | (string & {});

/** The four groups every rule is written at. */
export type WorkStatusGroup = "not_started" | "active" | "done" | "closed" | (string & {});

/** OPEN, not an enum: the type catalogue is the workspace's, and a company
 *  filing "incident" is filing something this build has never heard of. */
export type WorkType = string;
export type WorkPriority = "none" | "low" | "normal" | "high" | "urgent" | (string & {});

/** How stale an answer may be, as the engine ACTUALLY served it — never the
 *  level asked for. A level never silently downgrades, so the two can differ
 *  only by a refusal.
 *
 *  THE FOUR THE ENGINE HAS. It listed `monotonic`, which is not one of them
 *  and never arrives, and omitted `consistent_prefix`, which does — so the one
 *  value a screen has to treat specially was the one the type did not name.
 *  `session` is here because the framework has it; no read surface offers it,
 *  since it waits for a position no client can supply.
 *
 *  The open `string` arm stays: a newer build may serve a level this bundle
 *  does not know, and a badge that renders it is better than a type error. */
export type ReadLevel = "linearizable" | "session" | "stale" | "consistent_prefix" | (string & {});

/** One task as a board row draws it. The BODY IS ABSENT — fifty tasks at
 *  64 KiB each is three megabytes to draw a list of titles. */
export interface WorkSummary {
  id: string;
  key: string;
  /** The key is one ANOTHER task claimed first, so it opens that task and this
   *  one is reached by its id. Never open a row by `key` directly: hand it to
   *  `itemAddress`, which is the one place that rule is written. */
  key_collision?: boolean;
  project: string;
  title: string;
  /** The slug a card is drawn under. On the ROW rather than only on the
   *  document, because a board draws an icon per card and a column per type,
   *  and a row that could be GROUPED BY a value it did not CARRY rendered
   *  every card as the same kind of thing. */
  type: WorkType;
  status: WorkStatus;
  status_group?: WorkStatusGroup;
  priority?: WorkPriority;
  assignee?: string;
  parent?: string;
  depth?: number;
  start?: string;
  due?: string;
  /** The row's OWN copy of the overdue predicate, so a renderer never
   *  re-derives it differently — which is how one screen shows a task as
   *  overdue and another does not. */
  overdue?: boolean;
  estimate_min?: number;
  points?: number;
  /** Data a badge and a filter read. It gates nothing: closing a task with
   *  open blockers is allowed. */
  blocked?: boolean;
  /** What `blocked` is the one-bit answer to: the same edges, carrying WHICH
   *  task holds this one up rather than only that something does.
   *
   *  It is on the ROW because a renderer that draws the RELATION between two
   *  rows cannot derive it from either of them — the alternative is a
   *  single-task read per bar. `blocked` is exactly "some entry here is
   *  `open`", computed from the same rows in the same statement, so a badge
   *  can never appear beside no edges.
   *
   *  A blocker the caller's own filter excluded is an id this page holds no
   *  row for. That is the honest answer, not an omission: the edge exists and
   *  this page cannot draw it. */
  waiting_on?: WorkBlocker[];
  archived?: boolean;
  rank?: string;
  updated: string;
  /** The composed log position this row was last written at. */
  version: number;
  /** THE OPT-IN CARD FACTS, present only on an answer that named them in
   *  `fields=` — and then present at zero too (`[]`, `0`), so "asked, and
   *  none" is never an absent key. The same row is what an agent reads
   *  through `list_work_items`, which never asks. */
  tags?: string[];
  /** Live tasks waiting on this one, through the authored `waiting_on`
   *  edges `blocking=` reads — the card's "blocks N". */
  dependents_count?: number;
  /** Questions on the task still waiting for their answer. */
  open_asks?: number;
  spend?: WorkRowSpend;
  /** Why the item is or is not moving, read by the engine in the row's own
   *  statement; null on an item not in progress. Draw what it says: no screen
   *  compares a start with its own clock. */
  flow: WorkFlow | null;
}

/** Why an item in progress is or is not moving, the first that holds winning:
 *  a turn or run on it, an open blocker, a wait (a later start, the
 *  assignee's own question, a run parked on it), a seat that cannot take a
 *  turn, a start that passed with nothing done, nothing changed for the
 *  project's window, or none of these. `moving` is the ordinary case. */
export type WorkFlowState =
  "working" | "blocked" | "waiting" | "held" | "due" | "stuck" | "moving" | (string & {});

/** The fact behind a working, waiting or held item; "" on the other states. */
export type WorkFlowCause =
  | ""
  | "turn"
  | "run"
  | "start"
  | "question"
  | "parked"
  | "paused"
  | "unplaced"
  | "budget"
  | "limit"
  | "ending"
  | "parked_elsewhere"
  | "departed"
  | "nobody"
  | (string & {});

/** An item's flow. Every key is sent: an instant nobody knows is null. */
export interface WorkFlow {
  state: WorkFlowState;
  cause: WorkFlowCause;
  /** When the state began, where the facts give it. */
  since: string | null;
  /** When it ends, where known: the start waited for, a seat's reset. */
  until: string | null;
  /** The wait's words, on an item waiting for its start; "" otherwise. */
  reason: string;
}

/** One recorded change of an item's flow, or one notice of it to a person
 *  (`worklet.FlowEntry`): never the item's own history, which recording the
 *  flow does not touch. */
export interface WorkFlowEntry {
  /** The record's derived key: what landed it once. */
  id: string;
  task: string;
  state: WorkFlowState;
  cause: WorkFlowCause;
  /** When the state began, where the facts give it; null where they give none. */
  since: string | null;
  until: string | null;
  /** The item's assignee as read; "" for nobody. */
  seat: string;
  /** The role a notice told `told` in; "" on a change of state, which tells nobody. */
  notice: "" | "assignee" | "lead" | (string & {});
  told: string;
  /** Derived from the item's past rather than read as it happened. */
  backfilled: boolean;
  /** When the record was recorded. */
  at: string;
  /** Its log position, which orders it among the item's `history`. */
  log_seq: number;
}

/** What one task has cost, as a card and the most expensive tasks draw it:
 *  tokens only, never a price. */
export interface WorkRowSpend {
  tokens: number;
  turns: number;
  sent_back: number;
  reopens: number;
  /** How many of the runs summed here Crewlet could not read whole: with any,
   *  the figure is a lower bound, or unknown at zero (`lib/spend.ts`'
   *  `spendFigure`). Absent is none. */
  gapped?: number;
}

/** Where `around=` placed one task in an answer's DRAWING order — the list's
 *  own sort, or a board read column by column and lane by lane — over the
 *  whole answer rather than the page. `prev`/`next` are ADDRESSES
 *  (`worklet.ItemAddress`), null at the ends: a neighbour's key, or its id
 *  where another task claimed that key first — stepping to the key would open
 *  the claimant, which is not on this board. `position` is null past the
 *  count's ceiling. On a label board the
 *  order counts cards, so `total_hint` here is the number drawn. */
export interface WorkAround {
  position: number | null;
  prev: string | null;
  next: string | null;
  total_hint: number;
  total_capped?: boolean;
}

/** One person's load, as `work_workload` answers it.
 *
 *  It counts OPEN work — every task assigned to them, whatever its dates —
 *  because "who is carrying the most" is a question about a whole queue. */
export interface WorkloadRow {
  handle: string;
  open: number;
  /** Both measures a company may size in, both carried rather than one
   *  chosen: which one is used differs by team, so a company-wide answer
   *  that picked one would be wrong for everybody sizing in the other. */
  points: number;
  estimate_min: number;
  /** The three shapes of "this is not simply work in progress". A person
   *  whose whole queue is blocked has a different problem from one who is
   *  simply busy. */
  blocked: number;
  overdue: number;
  unscheduled: number;
  /** Their items in progress, a count per flow state. */
  flow: WorkFlowCounts;
  /** Their items in progress that want the seat now: working, moving, due and
   *  stuck. An item parked until tomorrow, blocked or held is open work and
   *  no load. */
  load: number;
}

/** One seat's items in progress, a count per `WorkFlowState`. */
export interface WorkFlowCounts {
  working: number;
  blocked: number;
  waiting: number;
  held: number;
  due: number;
  stuck: number;
  moving: number;
}

export interface WorkloadAnswer {
  rows: WorkloadRow[];
  /** The answer stopped at the handle cap. */
  truncated?: boolean;
  /** The rows' flow read the seats' live facts; false on a node whose live
   *  projection is not seeded, where no item reads working or held by a
   *  seat's stop. */
  flow_live: boolean;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** One dependency edge as the task that waits on it sees it.
 *
 *  THE STATE TRAVELS WITH THE EDGE rather than being looked up per end,
 *  because a renderer holds one page of rows and a blocker is routinely not on
 *  it: without `open` here, drawing a cleared edge differently from a live one
 *  would need a read per blocker — and with the blocker off the page there is
 *  nothing to read it from. */
export interface WorkBlocker {
  /** The blocking task's ID, never its key: an edge is drawn between two rows
   *  on one page and `WorkSummary.id` is what they are matched on. */
  id: string;
  /** The blocking task's key, so a page that holds no row for the blocker
   *  can still name it; absent for an edge to something that is not a task. */
  key?: string;
  /** The blocker's key is one another task claimed first. */
  key_collision?: boolean;
  /** Whether the blocker is still holding this task up. Always stated:
   *  `false` is a settled fact, the blocker has finished. */
  open: boolean;
  /** The blocker not listing this task back: the residue of a dependency
   *  gesture whose mirror did not land, which the repair duty is working on. */
  one_sided?: boolean;
  /** The repair duty's DECISION that this edge will never be mirrored — a
   *  different fact from "not mirrored yet", and the one that stops a reader
   *  waiting for it to settle. */
  one_sided_final?: boolean;
  /** A pull request the task waits on that nothing moves: open, with no
   *  reviewer asked, no review of its head and no merge asked (ADR-0128). */
  dead?: boolean;
}

/** What an answer could NOT account for: records this node holds and cannot
 *  decode, whose scope could intersect the question. */
export interface WorkIncomplete {
  records: number;
  from: { stream: string; generation: number; seq: number };
  /** What is affected. It does NOT say in which direction — that is what
   *  "cannot decode" means. */
  scope: string[];
  /** The record fields this node could not read: what an operator needs to
   *  pick a build. Absent where the lowest record is held for another reason,
   *  a key this node lacks or an earlier record it cannot apply. */
  unread?: string[];
}

/** One aggregate over an answer's whole matched set. */
export interface WorkTotal {
  key: string;
  column: string;
  op: string;
  /** ABSENT when no row contributed — which is not zero: "nothing is
   *  estimated" and "everything is estimated at nothing" are different
   *  facts. */
  value?: number;
  /** The instant, for a min or a max over a date column. */
  at?: string;
  /** How many of the runs summed here Crewlet could not read whole: with any,
   *  the figure is a lower bound, or unknown at zero (`lib/spend.ts`'
   *  `spendFigure`). Absent is none. */
  gapped?: number;
}

/** One column of a grouped answer.
 *
 *  `count` is over the WHOLE set, never over `rows`: a column of four hundred
 *  tasks says four hundred and carries twenty. */
export interface WorkGroup {
  key: string;
  label?: string;
  count: number;
  rows: WorkSummary[];
  subgroups?: WorkGroup[];
  /** Lanes this column has beyond the cap, said rather than silently cut —
   *  the same rule `groups_dropped` follows for the columns themselves. A
   *  swimlane board is bounded by its CELLS: the statement count is the
   *  product of the two axes, so the column cap drops when lanes are asked
   *  for. */
  subgroups_dropped?: number;
}

export interface WorkItemsAnswer {
  items: WorkSummary[];
  /** The board's columns. `items` is EMPTY whenever this is set — returning
   *  both would be the same rows twice. */
  groups?: WorkGroup[];
  /** Columns that did not fit the cap. A board that drew sixty-four of two
   *  hundred and said nothing would look like a company with sixty-four
   *  assignees. */
  groups_dropped?: number;
  /** True on an axis where one task is on several columns — a label board —
   *  so a reader knows the counts do not sum to `total_hint`. */
  groups_overlap?: boolean;
  totals?: WorkTotal[];
  /** What this answer was expanded from, echoed so a payload that arrives
   *  detached from its request can still say which saved view it is. */
  view?: string;
  preset?: string;
  /** Capped by construction: an exact total over an unbounded set is the one
   *  query in this grammar that turns a poll into a scan. */
  total_hint: number;
  /** True when the count STOPPED at the ceiling rather than reaching the end.
   *  Read this rather than comparing `total_hint` against a threshold of your
   *  own: that is a second copy of the engine's ceiling, and it is wrong at
   *  exactly one value — a set of exactly ten thousand is exact. */
  total_capped?: boolean;
  next_cursor?: string;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  /** ABSENT rather than zero when the broker could not be reached: a read
   *  asks how far behind an answer may be, and an unreachable broker answers
   *  "not at all". */
  log_lag?: number;
  /** False means rows may be missing, rows that should have left may still be
   *  present, and the totals were computed over the incomplete set. A screen
   *  that swallows this is worse than a stale tile: staleness and coverage
   *  are different facts, and `read_level` speaks only to the first. */
  complete: boolean;
  incomplete?: WorkIncomplete;
  /** The rows' flow read the seats' live facts (`WorkloadAnswer.flow_live`). */
  flow_live: boolean;
  /** Present only when the request named `around=`, and NULL when that task
   *  is not in this answer — it moved off the board — rather than absent. */
  around?: WorkAround | null;
}

/** One entry in a container's view strip.
 *
 *  A BUILTIN ROW HAS NO ID. Every container has a list, a board, a calendar and
 *  a timeline without anybody saving one — they are not objects, so there is
 *  nothing to rename, protect, rank or pin — and a screen renders them from
 *  `key`. */
export interface WorkView {
  id?: string;
  key: string;
  name: string;
  type: WorkViewShape;
  container: { kind: string; id: string };
  builtin: boolean;
  /** Empty is a SHARED view; a handle makes it personal to that person. */
  owner?: string;
  protected?: boolean;
  /** The container's landing tab, and at most one row carries it. */
  default?: boolean;
  /** THIS VIEWER's, never the row's: the same view is pinned for one reader
   *  and not for another. */
  pinned?: boolean;
  rank?: string;
  icon?: string;
  /** The saved query, in `work_items`' own parameter names. */
  params?: Record<string, string>;
  /** How many tasks the view selects when RUN — the board's own `total_hint`
   *  for it — carried only on a row pinned for the viewer, and only when the
   *  strip was asked with `counts=true`. Absent is "not counted", never zero. */
  count?: number;
  /** The count stopped at the engine's ceiling, so it is a floor. */
  count_capped?: boolean;
  /** Why a pinned row asked for a count carries none: the view no longer
   *  compiles against this company (a filtered field was archived, say). */
  count_refused?: string;
}

/** One file kept in a project, as a listing draws it — everything but the
 *  key of the object holding its bytes, which only a download reads. */
export interface WorkFile {
  project: string;
  path: string;
  content_type?: string;
  hash?: string;
  size: number;
  /** What `If-Match` takes back, as the download's ETag carries it. */
  version: number;
  created_by?: string;
  created_at: string;
  updated_by?: string;
  updated_at: string;
  /** Set on a removed file, which only a listing asking for them returns. */
  removed_by?: string;
  removed_at?: string;
}

export interface WorkFilesAnswer {
  project: string;
  files: WorkFile[];
  /** The path to pass as `after` for the next page; absent on the last. */
  next?: string;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

export interface WorkViewsAnswer {
  views: WorkView[];
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** A project's chart-owned unit, as a reader renders it.
 *
 *  `resolved` IS A FIELD rather than an absence, because "this project names a
 *  unit the chart no longer has" is a finding — and an absent unit would be
 *  indistinguishable from a project that names none. */
export interface WorkUnitRef {
  key?: string;
  name?: string;
  resolved: boolean;
}

/** A task's two unit references as a reader renders them — see
 *  [WorkItemDetail.units].
 *
 *  BOTH HALVES, ALWAYS, because they answer different questions and a screen
 *  draws them side by side: `filed` is the team the work belongs to and never
 *  moves, `routing` is whose lead hears about it now. */
export interface WorkItemUnits {
  filed: WorkUnitRef;
  routing: WorkUnitRef;
}

export interface WorkLeadRef {
  handle?: string;
  kind?: "agent" | "human" | "operator" | "system";
}

/** A project's task census, one number per status group.
 *
 *  MAINTAINED by the applier on every status-group change and every arrival or
 *  departure, never aggregated per poll — which is what makes a sixty-second
 *  refresh four column reads rather than a scan of every task in the
 *  company.
 *
 *  There is no `open`: it folded the work nobody has started into the work
 *  somebody is doing, which are the two states a reader acts on oppositely.
 *  Every unfinished item is `todo + active` — see `unfinished` in
 *  `lib/work.ts`. */
export interface WorkTaskCounts {
  /** Not started. */
  todo: number;
  /** Started — the `active` status group. */
  active: number;
  done: number;
  closed: number;
}

/** When a project's work last changed, and who changed it.
 *
 *  MAINTAINED beside the counts, by the apply that writes the project's own
 *  history row — so this is the head of that project's activity feed and never
 *  disagrees with it. A turn's spend, a board re-order and an edit to the
 *  project's own settings do not move it: none of them is the work changing.
 *
 *  `actor_kind` is which of the four kinds the handle belongs to, because
 *  `ana` the person and `ana` the seat are different answers; an `operator` is
 *  a token acting for the company and belongs to no seat. Either field may be
 *  empty — a commit can name nobody — and the instant is what says the answer
 *  exists at all. */
export interface WorkLastChange {
  at: string;
  actor?: string;
  actor_kind?: "agent" | "human" | "operator" | "system";
}

export interface WorkProjectRow {
  key: string;
  name: string;
  purpose?: string;
  unit: WorkUnitRef;
  lead: WorkLeadRef;
  default_assignee?: string;
  /** The day (`YYYY-MM-DD`, on the company's clock) the lead means the
   *  project to be finished. ABSENT when none is set — not the earliest
   *  date, so `sort=target` puts those rows last in both directions. */
  target_date?: string;
  task_counts: WorkTaskCounts;
  /** ABSENT for a project no work has ever been filed into, which is a
   *  different fact from a project whose work is old — see
   *  {@link WorkLastChange}. */
  last_change?: WorkLastChange;
  archived?: boolean;
  version: number;
}

/**
 * How many projects each archival set holds, under the listing's own `q` and
 * `unit` and nothing else.
 *
 * `archived=` SELECTS one set, which is what makes the listing honest and also
 * what leaves an empty answer ambiguous: a screen asking for the live projects
 * and getting none cannot tell a company with no projects from one that has
 * archived every one of them, and a reader acts on those two oppositely. The
 * census is the same question minus the archival term, so the screen never
 * guesses and never asks twice.
 */
export interface WorkProjectCensus {
  active: number;
  archived: number;
}

export interface WorkProjectsAnswer {
  projects: WorkProjectRow[];
  /** The count of the set that was ASKED for — `census` of that mode. */
  total: number;
  truncated?: boolean;
  census: WorkProjectCensus;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** One label in a project's tag set. */
export interface WorkProjectTag {
  slug: string;
  label: string;
  color?: string;
  description?: string;
  archived?: boolean;
}

export interface WorkFieldGroup {
  applies_to?: string;
  fields: WorkFieldDef[];
}

export interface WorkStatusDef {
  status: WorkStatus;
  label: string;
  group: string;
  description: string;
}

export interface WorkProjectDetail extends WorkProjectRow {
  statuses: WorkStatusDef[];
  types: WorkTypeDef[];
  fields: WorkFieldGroup[];
  /** The workspace field ids this project redeclares — the state a field in
   *  the middle of a move between scopes is in. */
  shadowed?: string[];
  /** The project's OWN field declarations as stored, archived ones included:
   *  the whole set a `fields` write on `write_project` replaces. `fields`
   *  above is the effective set a task files against. */
  own_fields?: WorkFieldDef[];
  tags?: WorkProjectTag[];
  /** The labels that take no new work, which `tags` leaves out. */
  archived_tags?: WorkProjectTag[];
  /** How many hours an item in progress here may go unchanged before it
   *  reads stuck: the lead's setting, or the default where
   *  `stuck_after_hours_set` is false. */
  stuck_after_hours: number;
  stuck_after_hours_set: boolean;
  policy_stamp: number;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** One task type a company may file under — the DECLARATION, where
 *  [WorkType] is the slug a task carries. */
export interface WorkTypeDef {
  slug: string;
  name: string;
  plural?: string;
  icon?: string;
  description?: string;
  /** True for a slug this build ships. It survives a company renaming the
   *  type, because what it says is that the ENGINE knows the slug. */
  builtin?: boolean;
  archived?: boolean;
}

/** One custom-field declaration. */
/** One choice on a `dropdown`, `labels` or `relationship` field.
 *
 *  A VALUE STORES THE ID, so rendering one means looking its name up here —
 *  which is the whole reason the declaration travels beside the value. */
export interface WorkFieldOption {
  id: string;
  slug: string;
  name: string;
  color?: string;
  order?: number;
  archived?: boolean;
}

/** What a field's type lets it be configured with. */
export interface WorkFieldConfig {
  options?: WorkFieldOption[];
  unit?: string;
  precision?: number;
  min?: number;
  max?: number;
  /** A `date` field that holds a time of day as well as a day. */
  time?: boolean;
  progress?: string;
  multi?: boolean;
}

export interface WorkFieldDef {
  id: string;
  slug: string;
  name: string;
  description?: string;
  type: string;
  config?: WorkFieldConfig;
  applies_to?: string[];
  required?: boolean;
  required_in_subtasks?: boolean;
  /** ONE-WAY: the values left the value table, so restoring means a new
   *  field with a new id. */
  archived?: boolean;
  pinned?: boolean;
  hide_from_agents?: boolean;
}

export interface WorkCatalogueAnswer {
  /** The EFFECTIVE set: what this build ships plus what the company declared,
   *  a declaration replacing a builtin of the same slug. */
  types: WorkTypeDef[];
  /** The company's OWN type declarations, archived ones included whatever was
   *  asked: what a write of `types` replaces, so a writer sends back exactly
   *  these with its change, never the effective set. */
  declared_types: WorkTypeDef[];
  /** The WORKSPACE's declarations. A project declares its own beside them. */
  fields: WorkFieldDef[];
  policy_version: number;
  types_version: number;
  fields_version: number;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** One entry in a person's inbox, with the log position it was at. */
export interface WorkInboxEntry {
  record_id: string;
  /** The notice's PACKED log position, `(generation << 40) | seq`, read by the
   *  engine from the notice's own history row. */
  position: number;
  /** On a snooze, when it comes back. */
  until?: string;
}

/** One human's own state.
 *
 *  `held` is false for somebody nobody has written yet, which is an EMPTY
 *  state rather than a missing one: every human starts with no inbox, no pins
 *  and no priorities, and the first write is what creates the record. */
/**
 * The reader's Home board, kept under the seat they hold
 * (`internal/api/queries`, `home_board`).
 */
export interface HomeBoardAnswer {
  /** The seat the board is kept under, or "" for a sign-in that holds none. */
  seat: string;
  /** The board as last saved, untrusted until validated; null when none is stored. */
  board: unknown;
  /** The stored record's revision, which a save names as `if_match`; 0 when none. */
  revision: number;
}

/**
 * How Ask Crewlet writes to the reader, the company's instructions beside their
 * own (`internal/api/queries`, `assistant_instructions`).
 */
export interface AssistantInstructionsAnswer {
  /** The seat their own are kept under, or "" for a sign-in that holds none. */
  seat: string;
  /** The company's layer, which every member reads and an administrator sets. */
  company: AssistantInstructions;
  /** The reader's own layer, which wins over the company's where they differ. */
  mine: AssistantInstructions;
  /** Their layer's stored revision, which a save names as `if_match`; 0 when none. */
  revision: number;
}

export interface WorkPersonState {
  handle: string;
  /** EXCEPTIONS to `seen_through`: `unread` holds notices at or below it
   *  marked unread again, `read` notices above it marked read out of order. */
  unread?: WorkInboxEntry[];
  read?: WorkInboxEntry[];
  snoozed?: WorkInboxEntry[];
  /** Snoozes whose time has come. REPORTED, never promoted — putting one back
   *  is a write, and a read that performed one would change fleet state. */
  due?: WorkInboxEntry[];
  primary_reasons?: string[];
  priorities?: string[];
  pinned_views?: string[];
  favorites?: { kind: string; id: string }[];
  /** Who last set the queue when it was not this person, and empty when it
   *  was theirs. Their own next change clears it. */
  priorities_set_by?: string;
  priorities_set_at?: string;
  /** How far this person has read. The generation is OMITTED when it is
   *  zero — a record carrying one is stamped for the build that stores it. */
  seen_through?: { stream: string; generation?: number; seq: number };
  /** The record's version: what `set_priorities`' `if_match` states. */
  version: number;
  /** How far ahead a snooze may be set, in SECONDS — the engine's bound, so a
   *  screen offers only the presets the write accepts. */
  max_snooze_ahead: number;
  held: boolean;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

export interface WorkComment {
  id: string;
  task: string;
  author: string;
  author_kind?: string;
  body: string;
  reply_to?: string;
  /** A colleague this comment is a QUESTION to, who owes it an answer — set
   *  only at creation, because turning an old remark into a question would
   *  wake somebody for a conversation that has moved on. */
  ask?: string;
  /** The comment id this one answers, which is what closes that question. */
  answers?: string;
  /** The structure an ask carries when it asks somebody to choose. Set only
   *  on the comment that asks, and never changed after. */
  decision?: WorkDecision;
  /** What one of those options approves, sent with the digest that binds it.
   *  The words of a comment that carries one never change. */
  act?: WorkAskAct;
  /** The option an answer chose, by id — one of the answered ask's own. */
  choice?: string;
  /** A person's "not yet" on the answer that put an ask off. */
  deferral?: WorkDeferral;
  mentions?: string[];
  resolved?: boolean;
  resolved_by?: string;
  resolved_at?: string;
  removed?: boolean;
  created_at: string;
  updated_at?: string;
}

/** One page of a task's thread, walking back from the newest (`work_comments`).
 *  The page is in the order it was written; `next_cursor` reads the page
 *  before it and is absent when this reaches the first comment. */
export interface WorkCommentsAnswer {
  item: string;
  key: string;
  title: string;
  comments: WorkComment[];
  next_cursor?: string;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  complete?: boolean;
  incomplete?: WorkIncomplete;
}

/** Another task as a reader names it (`worklet.TaskRef`). */
export interface WorkTaskRef {
  id: string;
  key: string;
  /** The key is one another task claimed first, so it opens THAT task and
   *  this one is reached by its id (`itemAddress`). */
  key_collision?: boolean;
  title: string;
  status: WorkStatus;
}

/** One tool a turn called, and how many times (`worklet.TurnTool`). */
export interface WorkTurnTool {
  name: string;
  calls: number;
}

/** One turn charged to a task, its segments folded (`worklet.TaskTurn`). */
export interface WorkItemTurn {
  /** The run the segments share — what the trace link carries. */
  turn_id: string;
  /** "Turn n": the task's own count of turns. Zero for a turn with no counted
   *  segment on this task (more of a turn charged elsewhere). */
  ordinal: number;
  seat: string;
  trigger?: string;
  /** How many completions were charged here; more than one for a turn that
   *  parked on its executor. */
  segments: number;
  /** Input plus output, over every segment — what the task's spend sums. */
  tokens: number;
  cache_read: number;
  rounds: number;
  wall_ms: number;
  sent_back?: number;
  /** How the turn ended, off its newest segment: its decision, `failed`,
   *  `stopped` where a person's pause ended it, or `suspended` while its
   *  executor is still out in its box. */
  outcome: string;
  phases: string[];
  /** The phase that failed, when `outcome` is `failed` because one did.
   *  `phases` lists it too — it ran — so a card marks that chip rather than
   *  ticking every phase beside a pill that names none. */
  failed_in?: string;
  /** What it did, in the agent's own words. Absent when the turn failed or
   *  parked before any segment wrote one. */
  summary?: string;
  /** What the newest review that sent the work back asked for. */
  review?: string;
  tools?: WorkTurnTool[];
  /** When the newest segment landed. */
  at: string;
}

/** One page of the turns charged to a task, newest first (`work_item_turns`).
 *  From the tracker's own rows — the account the task's spend sums — so it
 *  outlives the event history and answers on any node. */
export interface WorkItemTurnsAnswer {
  item: string;
  key: string;
  /** The key is one ANOTHER task claimed first, so it opens that task and this
   *  one is reached by `item`. Never open the task by `key` directly: hand it
   *  to `itemAddress`, which is the one place that rule is written. */
  key_collision?: boolean;
  turns: WorkItemTurn[];
  next_cursor?: string;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

export interface WorkChange {
  id: string;
  kind: string;
  actor?: string;
  actor_kind?: string;
  operator_id?: string;
  comment_id?: string;
  excerpt?: string;
  turn_id?: string;
  fields?: Record<string, unknown>;
  /** A commit that woke nobody — a fact about the change rather than about
   *  its importance, since every subtask a merge re-parents is quiet by
   *  construction. */
  quiet?: boolean;
  /** The item's hand-off counter AS THIS COMMIT LEFT IT — the "3" of "hand-off
   *  3 of 8" on a row that moved the assignee. Absent on a row the answering
   *  node holds no count for, never a zero it did not derive. */
  reassignments?: number;
  /** The EFFECTIVE instant: the fleet-agreed one rather than the writer's own
   *  clock, so two nodes render one feed in one order. */
  at: string;
  /** Where the change sits on the log, which is the cursor a feed pages on.
   *  A position on one stream, so it is never compared with one from
   *  another. */
  log_seq: number;
}

export interface WorkLink {
  kind: string;
  other: string;
  key?: string;
  /** The other end's `key_collision`: its key opens another task, so this end
   *  is reached by `other`. See `linkedItem`. */
  key_collision?: boolean;
  title?: string;
  status?: WorkStatus;
  note?: string;
  /** The half nobody authored. A UI renders it differently, and an editor
   *  knows which end to change. */
  derived?: boolean;
  /** An edge whose mirror was never written, and one whose mirror was
   *  refused permanently. The first is a repair a duty retries; the second is
   *  an attention flag a person resolves. */
  one_sided?: boolean;
  one_sided_final?: boolean;
}

/** One task WHOLE, as the item screen draws it.
 *
 *  NOT an extension of WorkSummary, deliberately. A board row and a task are
 *  two different shapes and six of the row's fields do not exist on the wire
 *  here: `blocked` and `overdue` are DERIVED per row and live on the answer
 *  (see WorkItemDetail.blocked), and the row's `updated`, `start`, `due` and
 *  `estimate_min` are spelled `updated_at`, `start_at`, `due_at` and
 *  `estimate_minutes` on a task. Inheriting them made the compiler promise
 *  fields the server never sends — which is how a Blocked badge that renders
 *  on the board silently never renders on the item it links to. */
/** Who removed a task, when, and what removed it alongside.
 *
 *  A REMOVAL IS REVERSIBLE AT ANY AGE — `restore_work_item` takes it back and
 *  there is no window — so this is a state the task is in rather than the end
 *  of its record. `removed_with` names the parent whose removal took this one
 *  with it, which is what tells a task somebody deleted from one that went
 *  with its container. */
export interface WorkTombstone {
  by: string;
  /** `agent`, `human` or `operator`, as every other authored row on this
   *  wire spells it — a plain string, because an unknown value off a newer
   *  build must decode rather than throw. */
  kind?: string;
  at: string;
  removed_with?: string;
}

export interface WorkItem {
  id: string;
  key: string;
  project: string;
  /** The unit this was FILED into, immutable and a record of what was true;
   *  routing_unit is the mutable half — whose lead hears about it now. */
  filed_unit?: string;
  routing_unit?: string;
  parent?: string;
  depth?: number;
  type?: WorkType;
  title: string;
  body?: string;
  body_version?: number;
  status: WorkStatus;
  status_group?: WorkStatusGroup;
  priority?: WorkPriority;
  rank?: string;
  reporter?: string;
  assignee?: string;
  collaborators?: string[];
  /** The set, and `muted` the subtraction: "not a watcher" and "watching but
   *  muted" are different facts and both travel. */
  watchers?: string[];
  muted?: string[];
  tags?: string[];
  start_at?: string;
  /** Why the item waits until `start_at`, in one line, as whoever set the wait said it. */
  wait_reason?: string;
  /** The assignee's typed answer to the check the item asks it to make, absent until it answers. */
  verified?: WorkVerification;
  due_at?: string;
  due_all_day?: boolean;
  estimate_minutes?: number;
  points?: number;
  archived?: boolean;
  /** PRESENT ONLY WHEN THE TASK IS IN THE TRASH. The detail read does not
   *  filter removed tasks, so a removed task's page resolves and answers
   *  exactly like a live one's — this field is what tells the screen which it
   *  is looking at. NOT on the row: the listing's SELECT does not read the
   *  tombstone, so a summary never carries one. */
  removed?: WorkTombstone;
  /** The item's own hand-off budget, spent by an agent reassigning it and
   *  reset by any human touch. Past its cap the engine refuses the next
   *  hand-off rather than letting the item circle. */
  reassignments?: number;
  /** Keys this task used to answer to — a project rename or a merge leaves
   *  them, and every one still resolves, which is why they are worth
   *  showing beside the current one. */
  former_keys?: string[];
  /** What this task blocks: the MIRRORED half of a dependency, carried so a
   *  close can say who it unblocks without scanning the company. */
  dependents?: string[];
  checklists?: WorkChecklist[];
  spend?: WorkSpend;
  body_author?: string;
  body_at?: string;
  /** When the task entered the status it is in — the EFFECTIVE instant, so
   *  two nodes compute one duration. */
  status_entered_at?: string;
  done_at?: string;
  closed_at?: string;
  created_at?: string;
  updated_at?: string;
  /** The composed log position this task was last written at. */
  version: number;
}

/** One sub-item of a checklist. It mints no object and appears on no board. */
export interface WorkChecklistItem {
  id: string;
  name: string;
  done?: boolean;
  assignee?: string;
  parent?: string;
  order?: number;
}

export interface WorkChecklist {
  id: string;
  name: string;
  items?: WorkChecklistItem[];
}

/** What a task has cost, in turns rather than in a seat's month.
 *
 *  A FUNCTION of the applied records rather than a separately transmitted
 *  number, which is what makes it impossible for it to disagree with the
 *  turns it summarises. */
export interface WorkSpend {
  turns?: number;
  rounds?: number;
  input?: number;
  output?: number;
  cache_read?: number;
  cache_write?: number;
  wall_ms?: number;
  tokens?: number;
  /** How many reviews sent the work back — the count that says WHY a task
   *  was expensive. */
  sent_back?: number;
  /** How many of the runs summed here Crewlet could not read whole: with any,
   *  the figure is a lower bound, or unknown at zero (`lib/spend.ts`'
   *  `spendFigure`). Absent is none. */
  gapped?: number;
}

/** One custom-field value with the declaration that explains it.
 *
 *  The three marks are states a filter already excludes, and each is a
 *  different fact: `hidden` is a value whose declaration was ARCHIVED,
 *  `foreign` is one mirrored in from another tracker, and `undeclared` is one
 *  this company explains nowhere. A panel that rendered all three as ordinary
 *  fields would invite somebody to filter on a field that cannot be filtered. */
export interface WorkFieldValue {
  slug?: string;
  name?: string;
  id: string;
  type?: string;
  value: unknown;
  hidden?: boolean;
  foreign?: boolean;
  undeclared?: boolean;
}

/** A seat's typed answer to the check its item asks it to make. `evidence` is
 *  one line of the seat's own words, shown as its words. `outcome` is
 *  `passed`, `failed` or `unknown`, a plain string so a newer build's value
 *  decodes. */
export interface WorkVerification {
  outcome: string;
  evidence?: string;
  by: string;
  at: string;
}

/** The check a watch runs, as the engine bound it: only its kind's fields are
 *  set. A screen names a watch by its `said`, never by these. */
export interface WorkCheckSpec {
  kind: string;
  route?: string;
  path?: Record<string, string>;
  field?: string;
  integration?: string;
  requirement?: string;
  probe?: string;
  target?: Record<string, string>;
  url?: { host?: string; path?: string; listing?: string };
  seat?: string;
  ask?: string;
  item?: string;
  cond?: { op: string; value?: string };
}

/** One reading a watch kept: its outcome (`passed`, `failed`, `unknown` or
 *  `error`), the engine's sentence, and the typed value it read, absent where
 *  that value was words or nothing was read. */
export interface WorkCheckResult {
  outcome: string;
  said: string;
  observed?: string;
  at: string;
}

/** A check the engine runs on the item's behalf with no model turn, waking the
 *  item when the result changes or matches (ADR-0162). `said` is the check in
 *  the engine's words; `first` and `last` are null until a run keeps one; the
 *  next run is the coordination store's and not on this wire. `ended` is null
 *  while the watch runs, and `end` then says how it ended (`woke`, `expired`,
 *  `left` or `stopped`). */
export interface WorkWatch {
  id: string;
  task: string;
  seat: string;
  check: WorkCheckSpec;
  every_seconds: number;
  until: string;
  wake_on: string;
  said: string;
  first: WorkCheckResult | null;
  last: WorkCheckResult | null;
  ended: string | null;
  end: string;
  ended_by: string;
  created_by: string;
  created_at: string;
}

export interface WorkItemDetail {
  task: WorkItem;
  comments?: WorkComment[];
  history?: WorkChange[];
  /** The item's recorded flow, newest first, read with `history`. */
  flow_history?: WorkFlowEntry[];
  /** The watches on the item, running ones first, then the latest ended. */
  watches?: WorkWatch[];
  /** What the tasks this answer's `history` POINTS AT are called, id to item
   *  key — the same map `WorkActivityAnswer.keys` carries, asked of one task's
   *  own rows.
   *
   *  A relation, parent or cascade delta names the other end by its ID,
   *  because a key belongs to that task's own row and a history row is written
   *  once by every data node and repaired by nothing. Neither side can fix
   *  "Parent: — → 1d573f85-…" alone: the engine may not put a key on the
   *  record, and this build holds no map to resolve one with. It is what
   *  `LabelContext.taskKey` is threaded from.
   *
   *  PRESENT ONLY WHERE THE HISTORY IS, since those are the rows it labels,
   *  and an id the answering node holds no row for is simply ABSENT — a
   *  renderer falls back to the id, which is a value somebody set. */
  keys?: Record<string, string>;
  links?: WorkLink[];
  /** How many atlas entries the task names, for a reader without the atlas
   *  app: those links are left out of `links`, so the count is all this
   *  reader is told. Always stated: 0 where the answer left none out. */
  entries_withheld: number;
  /** The task this one is filed under, named — absent for a top-level task
   *  and for a parent this node holds no row for. */
  parent?: WorkTaskRef;
  /** The task's custom-field values, ANNOTATED — see [WorkFieldValue]. The
   *  raw map stays on the task; this is the reader's view of it. */
  fields?: WorkFieldValue[];
  /** The task's two unit references RESOLVED against the org chart, on exactly
   *  the terms `fields` is the custom-field map's reader view: the strings
   *  stay on the task because they are the record, and this is what a person
   *  reads.
   *
   *  It exists because what those strings hold is the unit's KEY — its `id` on
   *  a company that gave its units one, which is a word chosen so that a
   *  rename moves nothing and therefore a word nobody reads. `key` repeats
   *  exactly what the row holds, so a filter built from it reaches the same
   *  rows, and `resolved: false` is the finding "this names a team the chart
   *  no longer has".
   *
   *  ABSENT for a task filed into no team at all, because that is what its two
   *  empty strings already say. */
  units?: WorkItemUnits;
  /** Pages the thread backwards, and is empty when this page is all of it. */
  comments_cursor?: string;
  /** The SAME predicate WorkSummary.blocked carries — an open dependency edge
   *  — computed by the server in the same transaction as the task, so the
   *  badge here and the badge on the board row cannot disagree. It is on the
   *  ANSWER rather than on the task because it is derived rather than stored:
   *  `links` say what the relations are, not whether any blocker is open. */
  blocked?: boolean;
  /** The task's `key_collision`, on the ANSWER for `blocked`'s reason: it is
   *  derived rather than stored. The task's key opens the task that claimed
   *  it first, so everything this screen hands onward — the board link, a
   *  peek, a call to copy — goes by `detailItem`'s address. */
  key_collision?: boolean;
  /** Where the due date stands against the COMPANY's today, computed where
   *  a row's `overdue` is: whole calendar days to the due day (negative once
   *  it has passed) and whether it is overdue (open work only). Absent for a
   *  task with no due date. A renderer never re-derives it from the
   *  browser's clock, which read "1d ago" beside a board marking the same
   *  task two days late. */
  due_standing?: { days: number; overdue?: boolean };
  /** How many times agents may hand this item on before the engine refuses
   *  the next one — the limit `task.reassignments` counts against, served by
   *  the engine that enforces it so no screen carries a figure of its own. */
  reassignment_budget?: number;
  /** The item's flow at the read's instant, as its board row reads it; null
   *  on an item not in progress. */
  flow: WorkFlow | null;
  /** The flow read the seats' live facts (`WorkloadAnswer.flow_live`). */
  flow_live: boolean;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

export type PageStatus = "published" | "draft" | "trashed" | (string & {});

export interface PageSummary {
  id: string;
  container: string;
  parent_id?: string;
  title: string;
  status: PageStatus;
  author?: string;
  version: number;
  /** A tool-skill page: machinery the sync publishes, not prose somebody
   *  wrote to be read. */
  skill?: boolean;
  labels?: string[];
  updated_at: string;
  revision: number;
  /** How many pages sit directly under this one that the SAME listing would
   *  show (its status and skill narrowing applied), so a tree draws an
   *  expander only where one opens onto something. Absent means none. */
  children?: number;
  /** A page with nothing written in it: its body is empty. Derived by the
   *  engine on every read and never stored, so it cannot disagree with the
   *  page. */
  folder?: boolean;
  /** The last change to what the page SAYS (its create, a save or a rename),
   *  which `updated_at` is not: a label, a watch or a move moves that. Who
   *  made it is named as `author` is: a seat's handle for a person or an
   *  agent, a credential's login for one bound to no seat. */
  saved_by?: string;
  saved_at?: string;
}

export interface PagesAnswer {
  pages: PageSummary[];
  limit: number;
  /** How many pages the filter matches IN ALL — never the window's length,
   *  which is what every screen drew as the size of a container before. */
  total: number;
  /** What to pass as `after` for the next window; absent on the last one. A
   *  cursor rather than an offset, because a listing read while seats write
   *  repeats and skips rows under an offset. */
  after?: string;
  /** Who each listed TOOL SKILL reached as a skill over thirty company days,
   *  keyed by page id — sent only on a `skills: true` listing, for every page
   *  in it (an unloaded skill as an empty list). */
  skill_loaded_by?: Record<string, SkillLoad[]>;
  /** THE COVERAGE HALF, which `Sources.pageList` returns and this type dropped
   *  — so a page list served far behind the log was pixel-identical to a
   *  complete one. Same envelope as every other state-log answer. */
  read_level?: ReadLevel;
  position?: number;
  log_lag?: number;
  complete?: boolean;
}

export interface PageContainer {
  key: string;
  name?: string;
  purpose?: string;
  created_at?: string;
  /** How many pages this container holds, TRASHED ONES EXCLUDED — so the
   *  number in the tree and the list behind it agree. DERIVED beside the
   *  container rather than stored on it: the document is what a writer wrote,
   *  and a count on it would have every page create rewrite its container. */
  pages: number;
}

export interface PageComment {
  id: string;
  page_id: string;
  author: string;
  author_kind?: string;
  body: string;
  mentions?: string[];
  /** The comment this one answers. */
  reply_to?: string;
  created_at: string;
  /** Moved by an edit, and equal to `created_at` on a comment never edited. */
  updated_at: string;
}

/** One past version, METADATA ONLY: the projection keeps no bodies, and
 *  reading one is a coordination read on demand. */
export interface PageRevision {
  version: number;
  author?: string;
  message?: string;
  created_at: string;
}

export interface Page extends PageSummary {
  body?: string;
  watchers?: string[];
  /** Who stopped following the page. A watch is a seat in `watchers` that is
   *  not here: an unwatch keeps the seat in `watchers` and mutes it, so a
   *  later mention does not re-subscribe them silently. */
  muted?: string[];
  created_at?: string;
  trashed_at?: string;
}

/** One change to a page, from the wiki's own history table. */
export interface PageChange {
  id: string;
  page_id: string;
  /** The page's CURRENT title and container, resolved by the read: a feed of
   *  uuids is a feed nobody reads. Empty for a page that has been purged, whose
   *  entries are the record it ever existed. */
  title?: string;
  container?: string;
  /** The page's CURRENT status, read with its title: a page in the trash keeps
   *  its title, and this is how a reader tells it from a live one. */
  status?: PageStatus;
  kind: string;
  actor?: string;
  actor_kind?: string;
  operator_id?: string;
  comment_id?: string;
  excerpt?: string;
  /** The turn that made this change — what a wiki cannot have, and what makes
   *  "why did this page change" one click. */
  turn_id?: string;
  /** A change that announced nothing. A fact about the change rather than its
   *  importance: a label edit is quiet by construction. */
  quiet?: boolean;
  at: string;
  log_seq: number;
}

export interface PageActivityAnswer {
  changes: PageChange[];
  next_cursor?: string;
  read_level?: ReadLevel;
  /** This node's checkpoint on the pages log and the prefix of it whose
   *  records it applied — a tracker answer's two numbers, for the same
   *  reason: a node holding a record it cannot decode moves its checkpoint
   *  past it, and only the applied prefix stopping short says it is behind. */
  log_seq?: number;
  applied_through?: number;
  complete?: boolean;
}

/** One saved version of a page, BODY INCLUDED — which is what the revision
 *  summaries on the detail could say existed and never show. */
export interface PageRevisionBody {
  page_id: string;
  version: number;
  title: string;
  body: string;
  message?: string;
  author?: string;
  created_at: string;
}

export interface PageDetail {
  page: Page;
  revision: number;
  /** Whether the applier DERIVED the page as a tool skill. Beside `page`
   *  rather than on it: it is nothing a writer wrote. */
  skill: boolean;
  /** The page's body is empty: a folder, a page that only groups pages. */
  folder?: boolean;
  /** For a tool-skill page: the seats it reached as a skill over thirty
   *  company days, most recent first. Absent on any other page. */
  skill_loaded_by?: SkillLoad[];
  /** The pages and tasks linking here, from the answering node's index;
   *  absent where the node has no index to ask, and where
   *  `linked_from_status` says why the node that has one could not answer. */
  linked_from?: PageBacklinks;
  linked_from_status?: LinkedFromStatus;
  comments?: PageComment[];
  history?: PageRevision[];
  /** The first page of children by title; `children_total` is all of them. */
  children?: PageSummary[];
  children_total?: number;
  /** The parent chain, outermost first — the breadcrumb. */
  ancestors?: PageSummary[];
}

// ---------------------------------------------------------------------------
// Chat
// ---------------------------------------------------------------------------

/**
 * A point on one of the engine's state logs, as an answer reports it —
 * DECLARED ONCE, in `contract/positions.ts`, which the floor that parses the
 * same point off a write's answer (`session.ts`) and the answers declared in
 * the contract import too: a position this file declared again would be a
 * second shape for one value, and the floor and a chat cursor would be free to
 * come to mean different things by it.
 *
 * Chatlet needs the shape by name for a reason the other answers do not: a READ
 * CURSOR is the PACKED form of one (`(generation << 40) | seq`), so the client
 * has to carry a whole position from a message to the flush rather than a
 * number it read off a field.
 *
 * Several answers above spell the same shape inline with every field optional,
 * and they are left as they are deliberately: those are answers that may omit
 * the position entirely, and widening this type to match would make a cursor
 * built from one a compile-time promise the engine does not keep.
 */
export type { LogPosition };
export type {
  SetupRequirement,
  SetupRequirementKind,
  SetupSeatState,
  SetupStep,
  SetupToolState,
  SetupVerdict,
  SetupVerdictFact,
  SetupVerdictWarning,
  VerifyOutcome,
} from "../contract/setup.ts";

/** What every chat answer carries beside its rows — `chatlet.Served`. */
export interface ChatServed {
  /** What the read was SERVED at, never what was asked for. */
  read_level: ReadLevel;
  /** False when a deferred record's scope met this read: rows may be missing. */
  complete: boolean;
  /** The point on the chat log these rows were derived through. */
  position: LogPosition;
  /** ABSENT rather than zero when the broker could not be reached. */
  log_lag?: number;
}

/** A room's kind. OPEN, because a newer peer may write one this build does not
 *  know — and a room whose kind this build cannot classify is one the engine
 *  refuses every write on, so the screen renders it read-only rather than
 *  guessing it is public. */
export type ChatKind = "public" | "private" | "unit" | "dm" | "group" | (string & {});

/** Who said something, as `iam.ActorFor` names a principal: a person — or a
 *  machine the identity directory binds to them — writes as `human`, under
 *  the seat they hold; a seat's own turn as `agent`; and `system` is the
 *  engine speaking as itself. `operator` is a credential acting as itself,
 *  which no chat gesture admits, and is here only because a row a newer peer
 *  wrote may carry it — a screen draws it as a person, never as an agent.
 *  Open for the reason [ChatKind] is. */
export type ChatAuthorKind = "agent" | "human" | "operator" | "system" | (string & {});

/** The record op a live frame carries — `chatlet.OpKind`, the same word the event
 *  store's own column holds. Open for the reason [ChatKind] is. */
export type ChatOp =
  | "create"
  | "patch"
  | "members"
  | "post"
  | "edit"
  | "delete"
  | "react"
  | "take"
  | "erase"
  | "prune"
  | (string & {});

/** A room. The NAME IS IMMUTABLE — there is no rename in the value layer — so
 *  an address built from a room's id is stable and its name is safe to cache. */
export interface ChatChannel {
  v: number;
  id: string;
  kind: ChatKind;
  /** Empty for a direct conversation, which has no name and is titled by who
   *  is in it. */
  name?: string;
  topic?: string;
  purpose?: string;
  /** The unit whose room this is, for `kind: unit`. */
  unit?: string;
  /** This room's own horizon in days, overriding the company's. 0 is "for
   *  ever" and absent is "the company's answer", which is why it is nullable
   *  rather than a number defaulting to zero. */
  retention_days?: number | null;
  created_at: string;
  created_by?: string;
  created_by_kind?: ChatAuthorKind;
  /** Present on an archived room, which is readable for ever and writable by
   *  nobody. */
  archived_at?: string;
  /** Every seat that joins the company from now on, agent or person, is put
   *  in this room by the engine, with a `joined` event authored by `system`.
   *  Set by an administrator alone (`update_channel`'s `auto_join`); turning
   *  it on adds nobody already in the company. Absent is off. */
  auto_join?: boolean;
}

/** One message, whole. */
export interface ChatMessage {
  v: number;
  id: string;
  channel_id: string;
  /** The message this hangs off, empty for a room post. A thread is ONE LEVEL
   *  DEEP: a reply to a reply carries the same root. */
  thread_root?: string;
  author: string;
  author_kind: ChatAuthorKind;
  /** Empty on a tombstone: a delete blanks the body and keeps the row, so a
   *  thread does not lose the message it hangs off. */
  body?: string;
  links?: string[];
  /** The handles this message named, already resolved by whichever surface
   *  read what somebody typed. */
  mentions?: string[];
  /** `@channel` — the room as a whole. */
  collective?: boolean;
  /** Whom a PERSON'S message reached and why, in routing order, written by
   *  the engine from the post's own routing. Absent on everything else; an
   *  empty `recipients` is a message that reached no agent. */
  reach?: ChatReach;
  created_at: string;
  edited_at?: string;
  edited_by?: string;
  edited_by_kind?: ChatAuthorKind;
  deleted_at?: string;
  deleted_by?: string;
  deleted_by_kind?: ChatAuthorKind;
  /** Present on a ROOM EVENT rather than words somebody wrote: the row is the
   *  room's own change, drawn as a quiet line in the transcript. Its author is
   *  who made the change (`system` for the org chart's own membership), its
   *  body, links and mentions are empty, it is never in a thread, and it takes
   *  no reply, reaction, edit or delete. It counts toward no unread or mention
   *  badge, is never a rail preview, and is never a search hit. */
  event?: ChatRoomEvent;
}

/** What a room event says happened. OPEN, for the reason [ChatKind] is: a
 *  line a newer peer wrote renders as a plain room event.
 *
 *  - `joined`: `handles` came into the room themselves, or were its founding
 *    members, or the org chart put them in a unit's room.
 *  - `added`: the author put `handles` in the room.
 *  - `left`: `handles` took themselves out, or the org chart took them out of
 *    a unit's room.
 *  - `removed`: the author took `handles` out of the room.
 *  - `description` and `topic`: the author set the room's purpose or topic to
 *    `text`; an empty `text` cleared it.
 *  - `template`: the author set the room up from the template named `text`,
 *    one line in place of a `topic` and a `description` line. */
export type ChatEventKind =
  "joined" | "added" | "left" | "removed" | "description" | "topic" | "template" | (string & {});

/** A room's own change, as its transcript row carries it. */
export interface ChatRoomEvent {
  kind: ChatEventKind;
  /** Who joined, was added, left or was taken out, sorted. Absent for the
   *  three kinds about the room's words. */
  handles?: string[];
  /** The new description or topic (empty when it was cleared), or the
   *  template's name. Words somebody wrote, drawn as text. */
  text?: string;
}

/** A root's replies, as the transcript shows them under it. Present only on
 *  a room post that has at least one reply. */
export interface ChatThreadSummary {
  /** Every reply, a deleted one included: its tombstone still sits in the
   *  thread. */
  replies: number;
  /** The newest reply's broker instant. */
  last_reply_at: string;
  /** The newest reply's record, PACKED the way a read cursor is, so a screen
   *  can tell whether the thread moved past what this reader has read. */
  last_reply_position: LogPosition;
  /** The first few people and agents who replied, in the order of their first
   *  reply, at most `chatlet.MaxThreadRepliers` (3). The engine's own line is
   *  a reply and no replier. */
  repliers: string[];
  /** How many different people and agents replied, for the "+N" past
   *  `repliers`. */
  replier_count: number;
}

/** Why a message woke a seat. OPEN, for a reason a newer engine adds. */
export type ChatReachReason =
  | "dm"
  | "mention"
  | "reply_to_own_root"
  | "collective_request"
  | "answerer"
  | "reply"
  | "collective"
  | "follow"
  | "follow_all"
  | (string & {});

/** Whom a person's message reached. */
export interface ChatReach {
  /** The agents it woke, in routing order. Absent or empty: no agent. */
  recipients?: { handle: string; reason: ChatReachReason }[];
  /** A routing cap left seats out. */
  truncated?: boolean;
}

/** A seat's answer to a message it was reached by. */
export interface ChatAnswer {
  handle: string;
  /** The message that answered, and its broker instant. */
  message_id: string;
  at: string;
}

/** What a seat's running turn did with a message it took instead of a turn
 *  of its own: took it into the work (`joined`), read it and handed it back to
 *  wait for a turn of its own, which answers it (`handed_back`, replacing
 *  `joined`), or read it and was stopped by its sender before answering
 *  (`stopped`, replacing `joined` or `handed_back`). OPEN. */
export type ChatTakenAs = "joined" | "handed_back" | "stopped" | (string & {});

/** A seat's running turn having taken a message it was reached by, while it
 *  has not answered it. */
export interface ChatTake {
  handle: string;
  as: ChatTakenAs;
  /** The broker instant of the record that said so. */
  at: string;
}

/** Where a person's message stands with the agents it reached. `unknown` is
 *  a message whose reach was never recorded (stored before messages recorded
 *  it), which shows no receipt: it is not `no_agent`. OPEN. */
export type ChatDelivery =
  "unknown" | "no_agent" | "waiting" | "partly_answered" | "answered" | (string & {});

/** Why a draft would reach no agent: the room has none to answer it, or the
 *  words name only people. OPEN. */
export type ChatQuiet = "no_agent" | "addressed_to_people" | (string & {});

/** The `chat_reach{channel_id, body, reply_to?}` answer: whom a draft would
 *  reach if it were sent now, decided by the post's own routing. */
export interface ChatDraft {
  channel_id: string;
  thread_root?: string;
  reach?: ChatReach;
  mentions?: string[];
  collective?: boolean;
  quiet?: ChatQuiet;
}

/** One emoji on one message, with whether this viewer is among the reactors. */
export interface ChatReaction {
  emoji: string;
  count: number;
  mine?: boolean;
}

/** One message as a transcript draws it: the message, where it sits in the
 *  room, and where the record that wrote it sits on the log. */
export interface ChatMessageView {
  message: ChatMessage;
  /** The room's own per-message number, minted by the applier from log order.
   *  It is what a transcript cursor is built from and what a live frame's
   *  contiguity is checked on. */
  channel_seq: number;
  /** The record's point on the log. Its PACKED form is what a read cursor
   *  stores, which is why the position travels rather than the sequence. */
  position: LogPosition;
  reactions?: ChatReaction[];
  /** The replies under a room post, on a transcript page and on a thread's
   *  root. Absent on a reply, a room event and a post nobody answered. */
  thread?: ChatThreadSummary;
  /** Which of the agents a person's message reached have answered it, in the
   *  order they answered. */
  answered?: ChatAnswer[];
  /** Which of them took it into a running turn instead of a turn of its own,
   *  and how, while they have not answered it. */
  taken?: ChatTake[];
  /** Where a person's message stands with them (one it stopped the
   *  running turn of counts as answered); absent on anything that is not a
   *  person's message. */
  delivery?: ChatDelivery;
}

/** The newest message in a room, as the rail previews it. */
export interface ChatMessagePreview {
  message_id: string;
  author?: string;
  author_kind?: ChatAuthorKind;
  /** Bounded by the engine (`chatlet.MaxExcerpt`), and a cut one ends in an
   *  ellipsis — so a preview never has to claim to be the whole message. */
  excerpt?: string;
  channel_seq: number;
  at: string;
  /** The newest message is a tombstone. The room still moved, and the row
   *  still sorts by it. */
  deleted?: boolean;
  position: LogPosition;
}

/** One of the viewer's rooms, as the rail renders it. */
export interface ChatChannelSummary {
  channel: ChatChannel;
  /** The room's own log revision, which a later edit states as its
   *  expectation. */
  revision: number;
  /** THIS VIEWER'S membership flag: every message in the room reaches them. */
  follow_all?: boolean;
  /** The viewer is in the room. False only for a room listed because they
   *  starred it and may read it (a team's room they are outside), from which
   *  nothing reaches them unless it names them. */
  member: boolean;
  /** Room posts above this viewer's cursor, counted to `chatlet.UnreadLimit`
   *  (100). Their own messages, the tombstones, room events and replies in a
   *  thread do not count: a reply is read in its thread. */
  unread: number;
  /** The count stopped at the limit — the "99+" case, stated rather than
   *  inferred from the number. */
  unread_capped?: boolean;
  last?: ChatMessagePreview;
  /** Who is in a direct conversation, which is how one is titled. */
  participants?: string[];
  /** This viewer silenced the room. It suppresses NOTICE and never delivery. */
  muted?: boolean;
}

/**
 * What waits on the reader in one place: a room's own posts (`root_id` empty)
 * or one thread's replies — `chatlet.Waiting`.
 */
export interface ChatWaitingPlace {
  channel_id: string;
  root_id: string;
  count: number;
  /** The room's count stopped at its window of its newest 100 messages: a floor. */
  capped: boolean;
}

/** The viewer's own rooms, newest activity first — `chat_channels`. */
export interface ChatChannelsAnswer extends ChatServed {
  channels: ChatChannelSummary[];
  /**
   * What waits on the reader, place by place, over every room they may read:
   * the unread posts of a direct conversation or of a room they set to every
   * message, a message naming them or the room, and a reply in a thread they
   * follow, each once, none in a muted room: every badge is this one count.
   * Each room is counted over its newest 100 messages. Empty when
   * `read_state` is false.
   */
  waiting: ChatWaitingPlace[];
  /** A count in `waiting` stopped at its window, or rooms were left out: a floor. */
  waiting_capped: boolean;
  /**
   * Rooms were left out: this person is in more rooms than
   * `chatlet.MaxRailChannels` (256), or more matched than the `limit` the
   * read asked for (this screen asks for none, and so for all of them).
   */
  truncated?: boolean;
  /** Rooms this build could not present — one a newer peer wrote. */
  unreadable?: number;
  /**
   * What a room created WITHOUT a stated visibility will be, from
   * `chat.chatlet.default_channel_private`.
   *
   * IT IS FOR THE FORM TO BE HONEST WITH, not for the form to enforce. The
   * server resolves an omitted kind itself, so this only decides what the
   * visibility selector OPENS on — and it has to, because a form showing
   * "public" while the company default is private misleads a person about a
   * privacy control at the one moment they are deciding it.
   *
   * Absent means public, which is the field's own default.
   */
  default_private?: boolean;
  /**
   * The badges on these rows are a MEASUREMENT.
   *
   * False means the coordination record could not be read: the counts are
   * then zero, the mutes absent and `read` with them, which is not "you have
   * read everything" but "nobody could look". A screen that renders a zero
   * without reading this says the first when the engine said the second.
   */
  read_state: boolean;
  /**
   * This person's WHOLE read state, as the badges were counted against it —
   * every room they muted (the rows mark only the rooms listed), when their
   * do-not-disturb ends, and the `revision` that orders it against every
   * later `chat_cursor_moved`. It is how a tab opened a moment ago knows the
   * state before anything moves it. Absent when `read_state` is false.
   */
  read?: ChatReadState;
}

/** One member of a room. */
export interface ChatMember {
  handle: string;
  role?: string;
  /**
   * Who decides this membership, derived from the ROOM'S KIND: `org` for
   * every member of a unit room, whose membership the org chart restates
   * WHOLE at every activation and no gesture can change (a join, a leave and
   * a members edit are each refused on a unit room); `explicit` for every
   * member of every other room. A screen must never offer to remove an `org`
   * member: the next apply would put them straight back.
   */
  source?: string;
  follow_all?: boolean;
  joined_at: string;
}

/** One room, its membership and what it is true as of — `chat_channel`. */
export interface ChatChannelDetail extends ChatServed {
  channel: ChatChannel;
  revision: number;
  /** The room's high-water mark: the number the next message will take, minus
   *  one. NOT a count — a prune removes rows and deliberately does not move
   *  it. */
  message_seq: number;
  members?: ChatMember[];
  /** Whether the VIEWER is in the room, which a public room answers no to
   *  without that meaning they cannot read it. */
  member: boolean;
}

/** A page of one room, newest first — `chat_messages`. */
export interface ChatMessagesAnswer extends ChatServed {
  channel_id: string;
  messages: ChatMessageView[];
  /** Where the next OLDER page starts, empty at the start of the room. Pass it
   *  back unchanged: it is the room's own per-message number, never an offset
   *  and never an instant. */
  next_cursor?: string;
  /** Rows on this page this build could not decode. */
  unreadable?: number;
}

/** One thread, its root and its replies, oldest first — `chat_thread`. */
export interface ChatThreadAnswer extends ChatServed {
  channel_id: string;
  /** Read even when it is a tombstone, which is what the tombstone is for. */
  root: ChatMessageView;
  replies?: ChatMessageView[];
  /** Who has spoken here, derived by the applier. It is not a follow. */
  participants?: string[];
  /** Where the next page of replies starts — this one pages FORWARD. */
  next_cursor?: string;
  unreadable?: number;
}

/** One room the viewer may read, as prose names it. */
export interface ChatRoomName {
  id: string;
  /** The address a sentence writes as `#launch`: lower case, never renamed. */
  name: string;
  kind: ChatKind;
  archived?: boolean;
}

/**
 * The name of every room the viewer may READ, joined or not, the archived
 * ones included — `chat_room_names`. A room's name may be spelled exactly as a
 * colour (`#e2e`) or an issue's number (`#2026`), so prose is read by it
 * (`lib/roomNames.ts`); the room finder offers the same rooms.
 */
export interface ChatRoomNamesAnswer extends ChatServed {
  /** The live rooms in name order, then the archived ones, the most recently
   *  archived first. */
  rooms: ChatRoomName[];
  /** Rooms were left out past `chatlet.MaxRoomNames` (1000), the archived
   *  ones first: a name this answer lacks may still be a room. */
  truncated?: boolean;
}

/** One room as Browse lists it (`chat_rooms`). */
export interface ChatDirectoryRoom {
  channel: ChatChannel;
  /** How many people and agents are in it. */
  members: number;
  /** The reader is in it. A public room and a unit's room are readable
   *  without it; joining is what Browse offers. */
  member?: boolean;
  /** The newest message's broker instant, room events excluded. Absent for a
   *  room nobody has spoken in. */
  last_at?: string;
}

/**
 * Every NAMED room the reader may read, joined or not, the archived ones
 * included (`chat_rooms`): what Browse lists, sorts and filters on the client.
 * A private room is listed to its members alone, and a direct conversation is
 * never listed. Live rooms in name order, then the archived ones, the most
 * recently archived first.
 */
export interface ChatRoomsAnswer extends ChatServed {
  rooms: ChatDirectoryRoom[];
  /** Rooms were left out past `chatlet.MaxRoomNames` (1000), the archived
   *  ones first. */
  truncated?: boolean;
  /** Rooms this build could not present, one a newer peer wrote. */
  unreadable?: number;
}

/** One matched message. */
export interface ChatHit {
  message_id: string;
  channel_id: string;
  /** The thread the match was said in, empty on a room post — which is what
   *  lets a result open the thread rather than the room. */
  thread_root?: string;
  author?: string;
  /** The kind the message was said as: `system` is the engine's own line,
   *  which no seat said whatever name it is stored under. */
  author_kind?: ChatAuthorKind;
  /** What the message says around the words that matched, bounded by the
   *  index itself and marked where it was cut. */
  snippet?: string;
  /** What of the message the query matched, as it is written: what a screen
   *  marks in it. */
  matched: string[];
  at: string;
  score: number;
}

/** A ranked search over the rooms this viewer may read — `chat_search`.
 *
 *  It does NOT extend [ChatServed]: the ranking is a read of this node's own
 *  index, which is not on the log at all, so the only half that can be behind
 *  is the visible-room set — which is what `read_level` and `position` here
 *  describe. */
export interface ChatSearchAnswer {
  hits: ChatHit[];
  /**
   * How many rooms this query actually ran over — the DENOMINATOR a reader
   * needs. "Nothing matched" over three rooms and over three hundred are
   * different answers.
   */
  searched: number;
  /**
   * The answering node's index had not caught up with its transcript while
   * it searched, so the hits are drawn from part of it: "the index is still
   * building", which a screen must say rather than "nobody said that".
   */
  building?: boolean;
  /**
   * What the search left unread, absent for nothing: words said in more
   * messages than one search reads, and when the newest message one of them
   * was not looked for in was posted. Every later one that says a word looked
   * for was weighed; an older one may be missing, which a screen says for the
   * same reason.
   */
  cut?: { words: string[]; since: string };
  /** What the VISIBLE SET was resolved at. */
  read_level: ReadLevel;
  /** This node's applied position, read BEFORE the visible set was resolved,
   *  so it is at or below the read's rather than above it. */
  position: LogPosition;
}

/**
 * One committed chat record, as the socket announces it.
 *
 * EVIDENCE THAT SOMETHING LANDED, NEVER A COPY OF THE MESSAGE. There is no
 * body here on purpose: a frame carrying one would be a second rendering path
 * for a conversation, and the two would disagree the first time an edit raced
 * a reload. What it carries is enough to decide what to do — the room, the
 * message and the CONTIGUOUS per-room sequence.
 *
 * A FRAME NAMING NO ROOM IS A GAP, and carries nothing else: the engine's word
 * that this socket may have missed frames in any room — the node's live relay
 * switched source, or the hub could not hand it a batch — so every screen
 * reads what it holds again (`Store.applyChatChange`).
 */
export interface ChatChange {
  /** The room. Empty ONLY on a gap. */
  channel_id: string;
  /** The record's own word for what happened. Absent on a gap. */
  op?: ChatOp;
  /** The record's idempotency key, so a client recognises its own effect
   *  coming back and renders it once. Absent on a gap. */
  op_id?: string;
  message_id?: string;
  /** The room's own per-message number. Contiguous, so a client holding 41 and
   *  handed 43 knows it missed one. */
  channel_seq?: number;
  thread_root?: string;
  author?: string;
  author_kind?: ChatAuthorKind;
  /** The BROKER'S own instant, which is what every node renders. Absent on a
   *  gap. */
  at?: string;
  /** Where the record sits on the log — what a read cursor stores. Absent on
   *  a gap. */
  position?: LogPosition;
  /** At most `chatlet.MaxExcerpt` bytes of what a card shows, from the record's
   *  routing snapshot — carried by every post and edit an author made, even
   *  one that woke nobody, and ABSENT on a record that carries none (a system
   *  line, a delete, a reaction, a room record). Never a substitute for
   *  reading the room. */
  excerpt?: string;
  /** The handles the message names, from the same snapshot and absent
   *  wherever `excerpt` is — so a system line's post, which writes mention
   *  rows, carries none. */
  mentions?: string[];
  /** For a toast about a room the tab is not looking at. Empty for a direct
   *  conversation, which has no name. */
  channel_name?: string;
  channel_kind?: ChatKind;
}

/** One seat running a turn against a message in a room. */
export interface ChatWorking {
  handle: string;
  /** The message the work will be answered under, which is what puts the
   *  indicator where the reply will land. */
  thread?: string;
  /** The phrase to render, and an empty one renders the bare indicator. The
   *  engine's hub declares it renders words, so every frame it sends carries
   *  one. */
  status?: string;
  /** The seat has not started on the message: it waits behind what the seat
   *  is already doing, and `status` says what ("is queued behind its current
   *  task"). Drawn as the kit's queued indicator, still, until the turn that
   *  picks it up takes the line over in place. */
  queued?: boolean;
}

/** Who is in one room right now, as the room's screen draws it — derived from
 *  the room's members (`chatRoomPresence`, routes/chatlet/live.ts). None of it is
 *  durable and none of it is on the log. */
export interface ChatRoomPresence {
  /** The people with this room open. Handles, because a person in chat IS a
   *  seat. */
  viewing?: string[];
  /** Composing in it — a subset of `viewing` that lapses on its own. */
  typing?: string[];
  /** Composing a reply in one of its threads, apart from `typing`. */
  typingIn?: ChatTypingIn[];
  working?: ChatWorking[];
}

/** A person writing a reply in one thread of a room. */
export interface ChatTypingIn {
  handle: string;
  /** The thread's root. */
  thread: string;
}

/**
 * A `chat_presence` push (`stream.ChatPresence`): one chat room's presence,
 * as the presence hub fans it out (ADR-0038). With `roster` set it is the
 * room WHOLE — what the socket is handed as it joins, and a roster naming
 * nobody when it is taken out — so what was held is replaced; otherwise it is
 * a change, the members now presented that are new or changed and the
 * sessions no longer presented.
 */
export interface ChatPresencePush {
  channel_id: string;
  roster?: boolean;
  upsert: RoomMember[] | null;
  leave: string[] | null;
  counts?: { human: number; agent: number };
  truncated: boolean;
}

/** What this tab holds of the chat rooms' presence: per room, its members by
 *  session, as the pushes left them. */
export interface ChatPresenceState {
  rooms: Record<string, RoomRoster>;
}

/**
 * Where one person's eye has reached — `coord.PersonChatRead`.
 *
 * It is NOT on the log: a cursor is a fact about one reader's attention that
 * nobody replays. It is kept under the SEAT the person holds, so whoever holds
 * the seat next inherits it, as they inherit its inbox. It reaches a tab three
 * ways, in this one form: the rail's `read`, the answer to a read-state write
 * the tab made itself ([ChatReadReceipt]), and the `chat_cursor_moved` push,
 * derived from the coordination record and sent to every socket reading as
 * that seat — the one that made the write included — and nobody else's.
 */
export interface ChatReadState {
  /**
   * WHOSE STATE THIS IS — the seat the engine read it for, on every state it
   * sends a client. The `revision` orders two states of ONE seat and nothing
   * else, so a state naming another seat than the one a tab holds — the seat
   * its session is bound to moved — replaces it rather than being compared
   * with it.
   */
  handle: string;
  /** Channel id to the PACKED log position that person has read through.
   *  Packed because it is only ever compared, never decomposed. */
  cursors?: Record<string, number>;
  /** The rooms that raise no badge. A mute suppresses NOTICE, never
   *  delivery. */
  muted?: string[];
  /** When do-not-disturb ends. Absent is not in it. */
  dnd_until?: string;
  /** Thread root id to the PACKED log position read through in that thread,
   *  flushed by the thread pane. A reply is new to the reader when it is
   *  above both this and the room's own cursor. */
  thread_cursors?: Record<string, number>;
  /** The rooms this reader set to every message (`notify: "all"`), sorted.
   *  A room is in at most one of this and `muted`; in neither, it notifies
   *  the reader of mentions only, the default. */
  every?: string[];
  /** The rooms this reader starred, sorted. A star is the reader's own and
   *  changes nothing for anybody else. */
  starred?: string[];
  /** The messages this reader saved for later, the newest save first. */
  saved?: ChatSavedMark[];
  /** The threads this reader followed or unfollowed by hand, the newest mark
   *  first. A thread they started, replied in or were named in is followed
   *  without one. */
  threads?: ChatThreadMark[];
  updated_at?: string;
  /** The record's own revision, which ORDERS two states of one seat: its
   *  flushes are taken in one order and their pushes can arrive in another,
   *  so a screen keeps the state with the highest, except where one takes the
   *  place of what is held ([Store.applyChatRead]). Absent is a seat with no
   *  record. */
  revision?: number;
}

/**
 * A `chat_cursor_moved` push (`stream.ChatRead`): the seat's read state, and
 * whether it takes the place of the one held whatever their revisions, as what
 * the record held when the engine began to watch it does.
 */
export interface ChatReadPush extends ChatReadState {
  replaces: boolean;
}

/**
 * What a chat gesture's tool answered: the `receipt` of
 * `POST /operator/act/{tool}` (`protocol/act.ts`), which is the tool's own
 * JSON. The outcome and the position are lifted out of it by the act
 * transport; what is left is what the screen does next.
 *
 * EVERY ONE NAMES ITS ROOM, by id: the room `create_channel` made, the
 * conversation `open_dm` opened or reached, the room a message was said in or
 * a membership moved. A screen goes there only on an outcome that landed — an
 * id echoed by an answer nobody can vouch for may name nothing.
 */
export interface ChatReceipt {
  channel: string;
  /** A post's or a reply's message, by the id the engine derived from the
   *  press's operation key (its `Idempotency-Key`) — which is why a retry
   *  under that key is the same message. */
  message_id?: string;
  /**
   * `open_dm` only: whether this call made the conversation or reached the
   * one already open. A direct conversation's id is derived from the sorted
   * handles of the people in it, so two people opening one from two nodes
   * converge on one room and the loser of the race is handed the winner's.
   *
   * IT IS NOT AN ERROR FLAG. `created: false` beside a landed outcome is the
   * ordinary answer — the conversation is open, and it is that one.
   */
  created?: boolean;
  /**
   * `add_channel_members` only: who this call put in the room, sorted. The
   * people named who were already in it are left out, and an empty list
   * beside a landed outcome is everybody named already being a member.
   */
  added?: string[];
}

/**
 * What `mark_chat_read` answered: the `receipt` of its press, which names no
 * room — a read state is the seat's, across every room.
 */
export interface ChatReadReceipt {
  /**
   * The seat's whole read state as the write left it, in the form the push
   * and the rail carry. The tab that wrote applies it, and the push the same
   * write raises reaches that tab too: the record's revision makes the two one
   * state, whichever arrives first.
   */
  read: ChatReadState;
}

// ---------------------------------------------------------------------------
// Chat: the reader's own marks and views. What waits for them (Activity), the
// threads they follow, what they saved, what they sent, a room's shared links,
// and the marks behind them, kept in the reader's read state
// (`internal/coord`'s chat read record) and written through `mark_chat_read`.
// Each answer is the JSON of its `internal/chatlet` type (`reader.go`).
// ---------------------------------------------------------------------------

/** How a room reaches this reader: every message, mentions only (the
 *  default), or nothing. A reader's own choice; it wakes nobody and changes
 *  nothing for anybody else. */
export type ChatNotifyLevel = "all" | "mentions" | "muted";

/** One message the reader saved for later. */
export interface ChatSavedMark {
  channel_id: string;
  message_id: string;
  /** When it was saved. */
  at: string;
}

/**
 * One thread the reader followed or unfollowed BY HAND.
 *
 * A thread the reader started, replied in or was named in is followed
 * without a mark. A mark DECIDES: `following: false` keeps a thread they
 * spoke in out of Threads and Activity, and `following: true` follows one they
 * never spoke in. Replying again does not undo an unfollow by itself: a screen
 * that replies in a thread the reader unfollowed sends `follow` with the reply.
 */
export interface ChatThreadMark {
  channel_id: string;
  root_id: string;
  following: boolean;
  /** When the mark was made, which is what the cap drops by. */
  at: string;
}

/** A message, as `save` and `unsave` name one. */
export interface ChatMessageRef {
  channel_id: string;
  message_id: string;
}

/** A thread, as `follow` and `unfollow` name one: its root message. */
export interface ChatThreadRef {
  channel_id: string;
  root_id: string;
}

/**
 * Why an Activity row is there. `mention`: a message named the reader, or the
 * whole room. `reply`: a reply in a thread the reader follows that did not
 * name them. `reaction`: somebody else reacted to the reader's message.
 */
export type ChatActivityKind = "mention" | "reply" | "reaction";

/** One row of the reader's Activity, newest first. */
export interface ChatActivityItem {
  /** Unique in the feed and stable across reads: the list's key. */
  key: string;
  kind: ChatActivityKind;
  /** The message the row is about: the one that named the reader, the reply,
   *  or the reader's own message somebody reacted to. */
  message_id: string;
  channel_id: string;
  /** Absent for a direct conversation, which is titled by its people. */
  channel_name?: string;
  channel_kind: ChatKind;
  /** The thread the message is in, absent on a room post. */
  thread_root?: string;
  /** Who did it: the author of a mention or a reply, the reactor of a
   *  reaction. */
  actor: string;
  /** Absent on a reaction, which records only who reacted. */
  actor_kind?: ChatAuthorKind;
  /** A mention of the whole room (`@channel`) rather than of the reader. */
  collective?: boolean;
  /** What the message says NOW, cut at `chatlet.MaxExcerpt` bytes as a
   *  mention's excerpt is: the message's own words, which a screen draws as
   *  plain text with the transcript's own helper. */
  excerpt?: string;
  /** A reaction's emoji. */
  emoji?: string;
  /** When the reader was named, the reply was said, or the reaction made. */
  at: string;
  /** A mention or a reply above the reader's places for it (the room's and,
   *  in a thread, the thread's), in a room they have not muted: what waits on
   *  them, as `chat_channels`' `waiting` counts it. ABSENT on a reaction,
   *  which asks nothing of anybody, and on every row when `read_state` is
   *  false. */
  unread?: boolean;
  /** The PACKED log position that, sent through `mark_chat_read` as the
   *  thread's place (`thread_cursors`) for a row in a thread and the room's
   *  otherwise, marks this row read. A place only moves forward, so it also
   *  marks what was said before it there read. Absent on a reaction. */
  read_through?: number;
}

/** What waits in Activity, for the badges: unread mentions and unread
 *  replies, each counted over its newest `chatlet.UnreadLimit` (100) rows. */
export interface ChatActivityCounts {
  mention: number;
  reply: number;
  /** A count stopped at the limit: the "99+" case. */
  capped?: boolean;
}

/**
 * The reader's Activity, newest first: `chat_activity`, asked with
 * `{ kind?: ChatActivityKind, unread?: true, cursor?, limit? }`. It reads only
 * rooms the reader may read. `unread` counts are the answer's whatever
 * `kind`, `unread` and `cursor` asked, so the Rooms panel's badge asks
 * `{ limit: 1 }`.
 */
export interface ChatActivityAnswer extends ChatServed {
  items: ChatActivityItem[];
  /** Pass back unchanged for the next older page; absent at the end. */
  next_cursor?: string;
  unread: ChatActivityCounts;
  /** False when the read state could not be read: no row says `unread`,
   *  the counts are zero and `unread: true` is refused, which is "nobody could
   *  look", never "all read". */
  read_state: boolean;
}

/** Why the reader follows a thread, the strongest reason first. */
export type ChatFollowReason = "marked" | "started" | "replied" | "named";

/** One thread the reader follows. */
export interface ChatFollowedThread {
  channel_id: string;
  channel_name?: string;
  channel_kind: ChatKind;
  reason: ChatFollowReason;
  /** The root, which carries the thread line (`thread`). */
  root: ChatMessageView;
  /** The newest replies, at most two, oldest first. */
  latest: ChatMessageView[];
}

/**
 * The threads the reader follows, newest reply first: `chat_threads`, asked
 * with `{ cursor?, limit? }` (20 by default, 50 at most).
 */
export interface ChatThreadsAnswer extends ChatServed {
  threads: ChatFollowedThread[];
  next_cursor?: string;
  /** False when the read state could not be read: the threads marked by
   *  hand are then unknown, so one the reader unfollowed may be listed and one
   *  they followed by hand may not. */
  read_state: boolean;
}

/** One saved message as the Saved view lists it. */
export interface ChatSavedEntry {
  mark: ChatSavedMark;
  channel_name?: string;
  channel_kind?: ChatKind;
  /** The message, absent when it is gone. */
  view?: ChatMessageView;
  /** The message is not there to show: taken back, erased, pruned by the
   *  room's horizon, or in a room the reader may no longer read (answered
   *  exactly as one that is gone). The mark stays until `unsave`. */
  gone?: boolean;
}

/**
 * The reader's saved messages, the newest save first: `chat_saved`, asked with
 * `{ cursor?, limit? }`.
 */
export interface ChatSavedAnswer extends ChatServed {
  saved: ChatSavedEntry[];
  next_cursor?: string;
  /** False when the read state could not be read: nothing can be listed. */
  read_state: boolean;
}

/** One of the reader's own messages, where it was said. */
export interface ChatSentMessage {
  channel_name?: string;
  channel_kind: ChatKind;
  view: ChatMessageView;
}

/**
 * What the reader said in every room, newest first: `chat_sent`, asked with
 * `{ cursor?, limit? }`. Taken-back messages are left out.
 */
export interface ChatSentAnswer extends ChatServed {
  messages: ChatSentMessage[];
  next_cursor?: string;
}

/**
 * One link a room shared: each link of each message that carried one, a
 * taken-back message's left out. The address exactly as it was sent; what it
 * points at (a task, a page, an artifact, a pull request) is the screen's to
 * resolve, by the link rules and the reads it already uses for a message's
 * links.
 */
export interface ChatSharedLink {
  url: string;
  message_id: string;
  thread_root?: string;
  author: string;
  author_kind: ChatAuthorKind;
  at: string;
  /** The message's own number in the room, which a jump opens it at. */
  channel_seq: number;
}

/**
 * One message by its id, with what reading it in place needs: `chat_message`,
 * asked with `{ channel_id, message_id }`. A room the reader may not read, or
 * a message that is gone, is not found.
 */
export interface ChatMessageAnswer extends ChatServed {
  channel_name?: string;
  channel_kind: ChatKind;
  view: ChatMessageView;
  /** The thread's root, when the message is a reply. */
  root?: ChatMessageView;
  /** Up to two replies said just before it in its thread, oldest first. */
  before?: ChatMessageView[];
}

/** What a link points at, as `chat_unfurls` resolved it. */
export type ChatUnfurlKind = "task" | "page" | "artifact" | "pull_request";

/**
 * One link resolved for its preview. Only what the reader may read is
 * resolved: a link to something they may not open, or that is not there, is
 * absent from the answer and drawn by the link rules alone.
 */
export interface ChatUnfurl {
  /** The address exactly as the message carries it: the key to match the
   *  preview to the link it is for. */
  url: string;
  kind: ChatUnfurlKind;
  /** Where the preview opens, BUILT by the engine from the record and never
   *  echoed from the message: the dashboard's own route for a task, a page or
   *  an artifact, opened in place, or a pull request's canonical address on
   *  the configured code host, opened in a new tab. */
  href: string;
  /** The object's own code: a task's key, a pull request's `owner/repo#14`. */
  code?: string;
  title: string;
  /** The object's status in its own words ("In progress", "Merged"). */
  status?: string;
  /** The status's tone, for its dot. */
  tone?: "neutral" | "info" | "success" | "warning" | "danger";
  /** Who owns it, as a seat's HANDLE (an assignee, an author, an owner), which
   *  the screen names and draws through the org chart. Absent when nobody, or
   *  nobody the company holds a seat for (a pull request's outside author). */
  owner?: string;
  /** One quiet line of details ("+120 -14", "Updated 2 days ago"). */
  meta?: string;
}

/**
 * The previews for a message's links, in one read: `chat_unfurls`, asked with
 * `{ urls: string[] }` (at most `chatlet.MaxLinks`, eight). Resolved as the
 * reader, by the reads their own screens use.
 */
/**
 * Which of the references a page draws the reader may open (`references`):
 * each through the question its object's own page asks, as the reader. One
 * absent from both lists is closed (refused or gone, never told apart); one
 * under `unresolved` could not be settled by the node, and is asked again.
 */
export interface ReferencesAnswer {
  references: { kind: string; id: string; title?: string }[];
  /** Each `<kind>:<id>` the node could not settle. */
  unresolved: string[];
}

export interface ChatUnfurlsAnswer {
  unfurls: ChatUnfurl[];
}

/**
 * The links one room shared, newest first: `chat_links`, asked with
 * `{ channel_id, cursor?, limit? }`. A room the reader may not read is not
 * found.
 */
export interface ChatLinksAnswer extends ChatServed {
  channel_id: string;
  links: ChatSharedLink[];
  next_cursor?: string;
}

// ---------------------------------------------------------------------------
// Turn
// ---------------------------------------------------------------------------

/** A page of the company's phase records, payloads included. */
export interface PhasesPage {
  phases: EventRecord[];
  /** Pass back verbatim to page further. Empty at the end of the record. */
  next: { before_time?: string; before_id?: string };
  exhausted: boolean;
  /** Which nodes the page was merged from. */
  coverage?: Coverage;
  /** See [EventsPage.emails_withheld]. */
  emails_withheld?: string;
}

/** Every stored event of one RUN of a turn, ordered oldest first. */
export interface TurnAnswer {
  turn_id: string;
  /**
   * The unit of work this run was an attempt at, and every run of it the
   * store holds, OLDEST FIRST.
   *
   * A turn id names one execution (see `adr/0017`), so a trigger that failed
   * without reaching outside the engine and was redelivered is several turns
   * — and this screen is where every deep link in the product lands. One
   * element (this turn) is the ordinary case; an empty `work_key` means the
   * trigger had no key to collapse on, and `attempts` is then empty too.
   */
  work_key?: string;
  attempts?: TurnRow[];
  events: EventRecord[];
  /**
   * True when the store stopped at its per-turn cap rather than at the end of
   * the turn.
   *
   * A turn is read OLDEST FIRST, so the rows a cut loses are its ENDING — the
   * two records the screen reads its outcome, its wall clock and its plan
   * summary off. Without this, a truncated turn is indistinguishable from one
   * that never finished: the header said "no turn record" directly above the
   * rows it did get, and captioned an event span as the turn's own
   * measurement.
   */
  truncated: boolean;
  /**
   * EVERY TRACE THIS TURN TOUCHED, as the store itself indexed them.
   *
   * The screen can derive a list from the rows it holds, and does — but only
   * from the rows it HOLDS. A turn read to the per-turn cap is missing its
   * middle, and a turn whose events fell out of the retention window is
   * missing most of itself, so a derived list silently loses whichever traces
   * lived in the gap. `internal/api/queries/insight.go` seeks these
   * separately for that reason and DEGRADES to an empty list rather than
   * failing the read, so an absent or empty value means "the seek did not
   * answer", never "this turn touched no trace".
   */
  trace_ids?: string[];
  /** Which data nodes the turn was assembled from — a turn resumed on another
   *  node can have rows on two of them, and one that did not answer may hold
   *  the missing part. */
  coverage?: Coverage;
  /** Where it RAN: the nodes that PUBLISHED its events, read off the rows,
   *  sorted. Not the nodes in `coverage`: a turn run on a node without `data`
   *  is held by the data node keeping its events in custody, which never ran
   *  it. Empty when no answering node held any of its events yet. */
  nodes: string[];
  /** See [EventsPage.emails_withheld]. */
  emails_withheld?: string;
}

/**
 * What an executor has said in its box, read from the box by the node that hosts
 * it (`sandbox.Output`), redacted by the engine: what the asker's CURSOR lacks
 * — the text after the offset it holds through (`start`), or on `reset` the
 * last 256 KiB (what the record will hold) in whole lines, which replaces what
 * it held. Offsets are UTF-8 bytes of the reading named `epoch`; `end` and
 * `digest` go back on the next request.
 *
 * `epoch`, `start`, `end` and `digest` are ALWAYS PRESENT, 0 included — a
 * reading that has settled nothing yet answers at end 0 and is followed from
 * start 0, and an offset the engine left out at 0 once read as absent, so a
 * delta from 0 was taken for one that did not follow and thrown away.
 */
export interface ExecutorOutput {
  text: string;
  /** Which of the job's two accounts of itself this is. */
  source: "transcript" | "stderr" | "none";
  /** Output came before what this answer carries and is not in it. */
  cut: boolean;
  /** When the box was read, on its host's clock. */
  as_of: string;
  /** The job is over and waiting to be collected; it will not grow again. */
  finished: boolean;
  epoch: string;
  start: number;
  end: number;
  digest: string;
  /** The text replaces what the asker holds rather than following it. */
  reset?: boolean;
  /** Bytes of the job's stream the host's reading has not read yet, while it
   *  catches up: `finished` may be true already; 0 once caught up. */
  behind: number;
  /** Bytes written but not shown yet, until their redaction is settled. */
  held?: number;
}

/**
 * One `executor_tail{turn_id, launch_id}` answer (`sandbox.TailAnswer`): the
 * tail of that job while it runs, `launching` while its box is still being
 * made, `not_running` with the record's own status once it is not,
 * `box_paused` for a running record whose box is paused (never woken to be
 * read), `box_gone` for one whose box its backend says is gone for good, or
 * the node that hosts its box NAMED where it did not answer (`host_silent`).
 */
export interface ExecutorTailAnswer {
  outcome: (typeof EXECUTOR_TAIL_OUTCOMES)[number];
  turn_id: string;
  launch_id: string;
  /**
   * The node the run's box is on, the one that launched it, whoever holds the
   * seat: the one that answered, or did not. Absent where no record is left.
   */
  node?: string;
  /** Why the job is not running: the record's status, `replaced`, or absent
   *  where no record is left. */
  status?: string;
  output?: ExecutorOutput;
}

/**
 * A launch's browser as its record has it (`screen.Browser`): ready, or
 * withheld for a reason and the cause that could be told, with the Chromium
 * the box chose and what the box claims of it. Every closed value is one of
 * the contract's lists.
 */
export interface ExecutorBrowserRecord {
  state: (typeof BROWSER_ENSURE_VERDICTS)[number];
  /** Why it was withheld, "" for a ready one. */
  reason: "" | (typeof BROWSER_WITHHELD_REASONS)[number];
  /** What could be told of the reason's cause, "" where nothing could. */
  cause: "" | (typeof BROWSER_WITHHELD_CAUSES)[number];
  /** The box's Chromium version, and its first number; "" and 0 where ensure
   *  learnt none. */
  chromium: string;
  chromium_major: number;
  /** A ready browser's: the build the pinned Playwright expects, or another;
   *  Chromium's own sandbox required, or waived. "" on a withheld one. */
  build: "" | (typeof BROWSER_CHROMIUM_BUILDS)[number];
  sandbox: "" | (typeof BROWSER_CHROMIUM_SANDBOXES)[number];
  /** Older than the build this Crewlet's Playwright expects: a warning, never
   *  a reason. */
  outdated: boolean;
}

/** Whether a job's model connection holds its box's browser, and whether the
 *  box's supervisor answers the relay that says so (`screen.Checkin`). */
export interface BrowserCheckin {
  connected: boolean;
  supervisor: (typeof BROWSER_SUPERVISOR_PRESENCES)[number];
  /** Since when, by the clock of the node holding the seat. */
  since: string;
}

/** A person watching a seat's browser, as somebody else is shown them: their
 *  name, and whether they are the reader. Never their id. */
export interface BrowserWatcher {
  name: string;
  you: boolean;
}

/**
 * A person's control of a seat's browser as a reader of its run is told it
 * (`screen.StatusControl`): its phase, and of a live tenure its epoch, the
 * holder, whether that is the reader, and since when; `free` with epoch 0, no
 * holder and no instant. `you` marks the person, not the tab, so a take from
 * their other tab reads as theirs. Never the holder's id.
 */
export interface BrowserControl {
  phase: (typeof BROWSER_CONTROL_PHASES)[number];
  epoch: number;
  /** The holder's seat handle, "" with nobody holding it. */
  holder: string;
  you: boolean;
  /** When they took it, the coordination store's instant; null when free. */
  since: string | null;
}

/**
 * One `executor_browser{turn_id, launch_id}` answer (`screen.Status`): what
 * state that launch's browser is in. The outcome is decided where it is known —
 * the run's record, whether the seat's holder answered, the hub there — and
 * the rest is the record's and the holder's account. NEVER A WORD OF THE PAGE:
 * no tab, title or address, which only a watch's stream carries. Read through
 * `readableAnswer` (`protocol/browserAnswer.ts`) before any of it is worded.
 */
export interface ExecutorBrowserAnswer {
  v: number;
  turn_id: string;
  launch_id: string;
  outcome: (typeof BROWSER_VIEW_OUTCOMES)[number];
  /** The record's status where the outcome is `not_running` (`replaced` for a
   *  record naming another launch, `ended` for a run whose ending is decided),
   *  "" with no record and for any other. */
  status: string;
  /** The node of a holder that did not answer, for `owner_silent`; "" where
   *  nothing holds the seat or its lease could not be read, so none was asked. */
  node: string;
  /** The Chromium major a box's screen is shown at or above. */
  floor: number;
  /** Null where the job's record names no browser. */
  browser: ExecutorBrowserRecord | null;
  /** What the browser is doing, as the holder last heard; "" before it heard a
   *  state. It, `checkin`, `relay_seen` and the watchers are the hub's account
   *  of the box, sent only with the hub's own `ready` or `helper_silent`:
   *  empty with an outcome the record decides, with `owner_silent`, and from a
   *  holder serving no screen for the job. */
  running: "" | (typeof BROWSER_RUN_STATES)[number];
  /** Null before the relay checked in. */
  checkin: BrowserCheckin | null;
  /** When the holder last heard the box's relay, by its clock; null before it
   *  has. */
  relay_seen: string | null;
  /** Who watches, each person once, at most 64, and how many more. */
  watchers: BrowserWatcher[];
  watchers_more: number;
  /** A person's control of the browser, of the hub's account: null where the
   *  holder serves none, where the box has not named the hold among what it
   *  plays (a box that cannot never does), and wherever that account is not
   *  sent. */
  control: BrowserControl | null;
  /** Whether the reader may take the browser: a take of theirs admitted, of a
   *  ready browser whose control is shown, so never through a collection or a
   *  park. Whether somebody else holds it is the take's to answer. */
  may_control: boolean;
}

/**
 * A frame's metadata as a box's browser sent it (`browser.FrameMeta`): the
 * boot and number it was made under, the tab it shows, how and when it was
 * taken, its JPEG's size, the page's layout it maps a point through, its
 * bytes, and the batches of a person's input it is the first to show, if any.
 */
export interface BrowserFrameMeta {
  v: number;
  boot: string;
  seq: number;
  tab: string;
  /** How it was taken, a capture or a screencast's frame; the panel reads none of it. */
  capture: string;
  /** When it was taken, by the box's clock, never compared with another. */
  at_ms: number;
  width: number;
  height: number;
  device_width: number;
  device_height: number;
  offset_top: number;
  page_scale: number;
  bytes: number;
  batch?: BrowserBatchTag;
}

/**
 * The batches of a person's input a frame is the first to show
 * (`browser.BatchTag`): the `seqs` of `epoch`'s, rising, and `box_ms` from the
 * box's relay handing the last of them over to the frame, by the box's clock,
 * never compared with another.
 */
export interface BrowserBatchTag {
  epoch: number;
  seqs: number[];
  box_ms: number;
}

/**
 * One tab of a seat's browser as its box reports it (`browser.Tab`): words a
 * page chose, shown as text. `front` is the page in view, at most one;
 * `title_cut` and `url_cut` say the box cut the title, or replaced the address
 * by its origin, to fit.
 */
export interface BrowserTab {
  id: string;
  title: string;
  title_cut: boolean;
  url: string;
  url_cut: boolean;
  front: boolean;
  loading: boolean;
  crashed: boolean;
}

/**
 * A seat's browser as a person watching it is shown it (`screen.StreamView`):
 * the query's answer, personalised for them, with the page as its box last
 * reported it. Only a watch's stream carries it, a watch being audited. Read
 * through `readableView` (`protocol/browserStream.ts`) before any of it is
 * worded.
 */
export interface BrowserView extends ExecutorBrowserAnswer {
  /** The browser's tabs; [] before the box has reported any. */
  tabs: BrowserTab[];
  /** The dialogs its pages have open; [] with none. */
  dialogs: BrowserDialog[];
  /** The file chooser a page opened, and the popup select one offers, while a
   *  person holds the browser; null with none, and wherever the hub's account
   *  is not sent. */
  file_chooser: BrowserFileChooser | null;
  select: BrowserSelect | null;
  /** The boot and rev the box numbered this state under; "" and 0 before any. */
  boot: string;
  rev: number;
}

/**
 * A dialog open on one of a seat's browser's tabs (`browser.Dialog`): its id
 * in the state's boot, the tab, what it asks, its message (`cut` where the box
 * cut it to fit), and a prompt's default answer, "" for any other type. The
 * message and the default are the page's words, shown as text.
 */
export interface BrowserDialog {
  id: string;
  tab: string;
  type: (typeof BROWSER_DIALOG_TYPES)[number];
  message: string;
  cut: boolean;
  default: string;
}

/** A file chooser a page opened while a person held the browser
 *  (`browser.FileChooser`), and whether it takes several files. Nothing of
 *  the person's files reaches the box. */
export interface BrowserFileChooser {
  tab: string;
  multiple: boolean;
}

/**
 * The popup select a page offers while a person holds the browser
 * (`browser.Select`): its id in the state's boot, the tab, `cut` where the box
 * left options out to fit, and the options. One value is chosen of it.
 */
export interface BrowserSelect {
  id: string;
  tab: string;
  cut: boolean;
  options: BrowserOption[];
}

/** One option of a select (`browser.Option`): the value a choice names, its
 *  label, and whether it is selected or disabled. Both are the page's words. */
export interface BrowserOption {
  value: string;
  label: string;
  selected: boolean;
  disabled: boolean;
}

/**
 * A take's `202` (`PUT /executors/{turn_id}/browser/control`): the hold's
 * epoch, its phase, `taking` until the box holds the agent off, and every
 * figure its taker counts by, in ms: the lease, how often to renew it, how
 * long the box lets the agent's running call finish, and when a hold nobody
 * uses ends and is warned of. The dashboard copies none of them.
 */
export interface BrowserControlTaken {
  epoch: number;
  phase: (typeof BROWSER_CONTROL_PHASES)[number];
  ttl_ms: number;
  renew_every_ms: number;
  arm_limit_ms: number;
  idle_limit_ms: number;
  idle_warn_ms: number;
}

/** A hand-back's body (`POST …/browser/control/hand-back`): the hold as a
 *  renewal names it, what the person says they did, and their note, every
 *  control character but the line feed stripped. */
export interface BrowserHandBack {
  launch_id: string;
  take: string;
  epoch: number;
  result: (typeof BROWSER_HAND_BACK_RESULTS)[number];
  note: string;
}

/** A hand-back's `200`: what became of its note. */
export interface BrowserHandedBack {
  note: (typeof BROWSER_NOTE_DELIVERIES)[number];
}

/**
 * A batch of a person's input (`POST /executors/{turn_id}/browser/input`):
 * the hold as a renewal names it, the batch's number in the hold, the boot its
 * points and ids were read from, its events, played in order, and how fast
 * earlier batches of the hold showed, if any wait to be said.
 */
export interface BrowserInputBody {
  launch_id: string;
  take: string;
  epoch: number;
  seq: number;
  boot: string;
  events: BrowserInputEvent[];
  latency?: BrowserLatencySample[];
}

/**
 * How fast an earlier batch of the hold showed on this screen
 * (`browser.LatencySample`): whole milliseconds from the first thing the person
 * did of it but move the pointer, or their word where it waited on one, to the
 * first paint showing it, of the frame whose tag lists it or, where this screen
 * never painted that one, of the next it painted. Numbers alone, never a word
 * of what it carried.
 */
export interface BrowserLatencySample {
  seq: number;
  key_to_paint_ms: number;
}

/** The frame a point was read from (`browser.FrameRef`): its boot and number. */
export interface BrowserFrameRef {
  boot: string;
  seq: number;
}

/** A key held through a pointer, key or text event (`browser.Modifier`). */
export type BrowserModifier = (typeof BROWSER_MODIFIERS)[number];

/**
 * The members each kind of event takes besides its kind (`browser.Event`), as
 * the route's reference lists them: a member left out is one the kind does not
 * take, or whose absence the reference names (a prompt's own default, an
 * option's empty value). A text is the person's words.
 */
interface BrowserInputEventMembers {
  mouse: {
    action: (typeof BROWSER_MOUSE_ACTIONS)[number];
    x: number;
    y: number;
    button?: (typeof BROWSER_MOUSE_BUTTONS)[number];
    clicks?: number;
    modifiers?: BrowserModifier[];
    frame: BrowserFrameRef;
  };
  wheel: {
    x: number;
    y: number;
    dx: number;
    dy: number;
    modifiers?: BrowserModifier[];
    frame: BrowserFrameRef;
  };
  key: {
    action: (typeof BROWSER_KEY_ACTIONS)[number];
    key?: (typeof BROWSER_NAMED_KEYS)[number];
    code?: (typeof BROWSER_KEY_CODES)[number];
    modifiers?: BrowserModifier[];
  };
  // Only one space typed names a modifier, Shift alone, which a page reads
  // as Shift+Space (`BROWSER_SHIFT_SPACE`).
  text:
    | { text: string; source: (typeof BROWSER_TEXT_SOURCES)[number]; modifiers?: never }
    | {
        text: (typeof BROWSER_SHIFT_SPACE)["text"];
        source: (typeof BROWSER_SHIFT_SPACE)["source"];
        modifiers: [...(typeof BROWSER_SHIFT_SPACE)["modifiers"]];
      };
  tab: { tab: string };
  nav: { action: (typeof BROWSER_NAV_ACTIONS)[number] };
  dialog: { dialog: string; action: (typeof BROWSER_DIALOG_ACTIONS)[number]; text?: string };
  select: { select: string; value?: string };
  confirm_field: { field: string };
  copy: object;
  release: object;
}

/**
 * One event of a batch: a kind of the engine's (`BROWSER_INPUT_EVENT_KINDS`)
 * and that kind's members, so a kind the engine adds fails to typecheck here
 * until its members are declared.
 */
export type BrowserInputEvent = {
  [K in (typeof BROWSER_INPUT_EVENT_KINDS)[number]]: { kind: K } & BrowserInputEventMembers[K];
}[(typeof BROWSER_INPUT_EVENT_KINDS)[number]];

/**
 * A batch's `200` (`browserapi.played`): whether the box applied it whole or
 * refused one event, how many it applied, where it stopped and why, the id of
 * what it asks the person's word on (`field`), how many characters of the text
 * refused went first (`typed`, in code points, left out at none), and the text
 * a copy read, `copied_cut` where the box cut it to fit. The copy is the page's
 * words.
 */
export interface BrowserInputPlayed {
  result: (typeof BROWSER_BATCH_RESULTS)[number];
  applied: number;
  index?: number;
  reason?: (typeof BROWSER_INPUT_REFUSALS)[number];
  field?: string;
  typed?: number;
  copied?: string;
  copied_cut: boolean;
}

/** How a seat's browser's stream says it ended. */
export type BrowserStreamEnd = (typeof BROWSER_STREAM_ENDS)[number];

/**
 * A browser stream's first record: the records' shape, the watch session, the
 * job, and the largest frame it carries.
 */
export interface BrowserStreamHello {
  kind: "hello";
  bytes: number;
  v: number;
  session: string;
  turn_id: string;
  launch_id: string;
  max_frame_bytes: number;
}

/** A browser stream's frame: the JPEG's length, which follows the head, and its metadata. */
export interface BrowserStreamFrameHead {
  kind: "frame";
  bytes: number;
  frame: BrowserFrameMeta;
}

/** A browser stream's view: the browser's state as the watcher is shown it. */
export interface BrowserStreamViewHead {
  kind: "view";
  bytes: number;
  view: BrowserView;
}

/** A quiet browser stream's record, written after the keepalive's silence. */
export interface BrowserStreamKeepaliveHead {
  kind: "keepalive";
  bytes: number;
}

/**
 * A browser stream's last record: why it ended, and for an end a request
 * before the stream is refused for, that refusal's envelope and status, so it
 * reads as the same refusal before it.
 */
export interface BrowserStreamEndHead {
  kind: "end";
  bytes: number;
  reason: BrowserStreamEnd;
  refusal?: Record<string, unknown>;
  refusal_status?: number;
}

/**
 * What a `409` before a seat's browser's stream, or an end of it, names of the
 * job in a stream's place, as the engine writes the refusal: a run whose
 * record does not run the job, with the record's status, or a job with no
 * browser to show, with what its record says of the browser and the floor it
 * is shown at. Read through `readableUnwatchable` (`protocol/browserAnswer.ts`).
 */
export type BrowserUnwatchable =
  | { error: "not_running"; status: string }
  | {
      error: "no_browser";
      outcome: "no_browser" | "withheld" | "live_view_unavailable";
      reason: "" | (typeof BROWSER_WITHHELD_REASONS)[number];
      cause: "" | (typeof BROWSER_WITHHELD_CAUSES)[number];
      floor: number;
      chromium_major: number;
    };

/** A seat's phase history, newest first, with a cursor. */
/** One seat's live state and finished calls, asked by its handle and answered
 *  by the agent id that handle resolves to. */
export interface AgentAnswer {
  /** The handle the seat answers to NOW — a retired one asked for resolves. */
  handle: string;
  agent_id: string;
  role: string;
  /** The live overlay, its call masked as every live call is ([LiveCall.body_withheld]). */
  live: Overlay | null;
  /**
   * The seat's finished phases. Each record's `payload` — the prompt and the
   * answer — is its trail, and absent for a reader the engine withholds the
   * trail from ([body_withheld]); the record's own columns are its status.
   */
  llm_history: EventRecord[];
  /** The engine withheld this seat's trail from this reader. */
  body_withheld?: boolean;
  /** Why its phases and calls come without some words — see [EventsPage.emails_withheld]. */
  emails_withheld?: string;
  /** Pass back as `before` to page further into the record. */
  next: string;
  /** Which data nodes the history came from — a seat's history is kept by
   *  every data node it ran on, or that kept its events in custody while it
   *  ran on a node without `data` — or null when it could not be read at
   *  all. */
  coverage?: Coverage | null;
}

// ---------------------------------------------------------------------------
// Config
// ---------------------------------------------------------------------------

/**
 * One revision, as `configapi.meta` writes it.
 *
 * The field names are the SERVER's. They were `id`, `author` and `active`
 * here, which no answer has ever carried: the screen read `undefined` for
 * every one of them and threw on the first `.slice(10)`. A shape declared
 * from memory rather than from the emitter is a screen that renders once and
 * then never again.
 */
export interface RevisionMeta {
  revision_id: string;
  parent_revision_id?: string;
  summary: string;
  source: string;
  /** The revision's AUTHOR — a seat's handle for a person bound to one, a
   *  login otherwise, `token:<id>` for a Tier A token, the engine's own name
   *  for a write a timer made. */
  created_by: string;
  /**
   * WHAT `created_by` names, in the engine's one vocabulary of authors
   * (`iam.ActorKind`): `agent`, `human`, `operator` or `system` — the last for
   * the engine's own write (a boot seed, the reconcile loop). Always present:
   * the engine refuses to store a revision that does not say who wrote it. A
   * kind a newer engine adds arrives as itself, so this is a string rather
   * than a closed union a newer value would silently fall outside of.
   */
  created_by_kind: string;
  /** The credential the revision was written through — a machine token's
   *  `pat:<id>`, a browser session's `session:<lineage>` — and empty for a
   *  write no credential made. */
  operator_id: string;
  created_at: string;
  activated_at?: string;
  is_active?: boolean;
}

/**
 * One revision with its document, as `GET /config/revisions/{id}` answers:
 * the metadata of [RevisionMeta] beside a REDACTED `payload`.
 *
 * The builder reads it to settle a write whose answer never arrived: the
 * write landed exactly when the revision now active names the draft's base
 * as its parent and its summary carries the write id the save sent.
 */
export interface ConfigRevision extends RevisionMeta {
  payload: CompanyDocument;
}

/** One difference, as `configapi.Change` writes it: `kind`, not `op`. */
export interface ConfigChange {
  path: string;
  kind: "added" | "removed" | "changed";
  from?: unknown;
  to?: unknown;
}

export interface ConfigDiff {
  from: string;
  to: string;
  changes: ConfigChange[];
  /** How many differences there ARE, which is not how many `changes`
   *  carries: the answer is cut at the server's response budget, and this is
   *  what says so. `crewlet config diff` has no such budget and prints every
   *  one. Render this as the count and say what the listing left out.
   *  ALWAYS PRESENT — `configapi.Service.Diff` writes it on every answer, so
   *  identical revisions report `0` rather than omitting it. Optional here,
   *  a reader had to fall back to `changes.length`, which is the response
   *  budget and therefore reads a cut diff as the whole comparison. */
  changes_total: number;
}

// ---------------------------------------------------------------------------
// Setup
// ---------------------------------------------------------------------------

/** One provisioning pass, live or finished. */
export interface SetupRun {
  run_id: string;
  key: string;
  state: "running" | "done" | "failed";
  started_at: string;
  ended_at?: string;
  findings?: ReconcileFinding[];
  error?: string;
  /** What `error` comes to in a person's words, where the engine knows. */
  problem?: string;
  report?: ReconcileStatus;
  /** Since when each pass of the loop's found the same, where several share this row. */
  since?: string;
  /** What started it, and the person who did, where one did. */
  cause?: "provision" | "check" | "save" | "access" | "loop";
  by?: string;
}

export interface SetupListing {
  tools: SetupToolState[];
  /**
   * Where a THIRD-PARTY APP reaches this deployment: the address every
   * webhook address on this screen is built on. The public listener's `api.public.external_url` where
   * `api.public` is configured, and `api.external_url` otherwise —
   * `config_path` names which key it was read from, since there are two once
   * a public listener is set (the engine's `config.API.WebhookBase` and
   * `WebhookBaseKey`). NEVER the address a person or a cookie uses: that is
   * always `api.external_url`, which a vendor's address may not be.
   *
   * ONE FIELD WHERE THERE WERE FOUR. While this was a key in the company
   * document — a Tier B pointer a node resolved per epoch — the screen also
   * needed `present`, `resolved` and the variable's `reference`, because
   * "configured and resolving to nothing" was a state a banner had to name.
   * Both keys are Tier A, required on a node serving this screen and resolved
   * before the file is decoded, so a node answering at all has an address and
   * those three fields described a state that can no longer occur.
   */
  external_url: {
    value: string;
    config_path: string;
    /**
     * The address names a loopback host, which only the engine's own machine
     * reaches, so no third-party app can deliver to it: the engine's rule
     * (`config.LoopbackURL`), answered rather than re-derived here.
     */
    loopback: boolean;
  };
}

/** A node that the next encryption key waits for (`fleetkeys.Waiting`). */
export interface KeyWaiting {
  node: string;
  /** The keys, by name, that its file lacks and the other nodes have. Empty for one that
   *  just hasn't said yet that it has the new key. */
  needs: string[];
}

/** How the company's encryption key stands, as `GET /secrets` says it and as whoever asks
 *  for another one is answered (`secretsapi.Renewal`). */
export interface KeyRenewal {
  in_use_since: string;
  /** When the next one comes by itself. */
  due_at: string;
  /** The one that is made and comes into use once every node has it, null where none is. */
  next: { waits_for: KeyWaiting[] } | null;
}

export interface SecretRow {
  name: string;
  key_id: string;
  updated_at: string;
  /** Who last stored the value, and — beside them — what sort of author and
   *  the credential they stored it through, as a revision records the same
   *  three. The credential is empty on a row no credential wrote: the
   *  engine's own, and one a `crewlet` command wrote directly with its
   *  node's engine stopped. */
  updated_by: string;
  updated_by_kind?: string;
  operator_id?: string;
  /** Which write path last stored it, in that path's own word — `api`,
   *  `setup`, `provision`, `cli`, `llm-login`, `models` or `mcp` — never a
   *  word the writer chose.
   *  What each means is `provenance` in routes/settings/Secrets.tsx. */
  source: string;
  /** Whether no reveal answers the value: one stored from Settings › MCP &
   *  tools, which the engine reads for its `${VAR}` and never hands back. */
  write_only: boolean;
  /** The setup of an integration that this key was made for and nobody has finished: the
   *  connection it would make, what that is to, and what a person reads for it. Null for a
   *  key of no such setup, and absent where the node could not read the settings. */
  made_for?: { connection: string; title: string; name: string } | null;
}

/**
 * One `${VAR}` the active company document names, and the field that names it.
 *
 * `GET /config/references` answers a list of these. `path` is the operator's
 * own spelling of the field — `roles[0].mcp_env.notes.NOTES_API_TOKEN` — so it
 * is something they can find, and a credential with several readers appears
 * once per reader.
 */
export interface ConfigReference {
  path: string;
  name: string;
}

// ---------------------------------------------------------------------------
// Frames
// ---------------------------------------------------------------------------

/** The connect handshake. Built entirely from memory — no store round trip. */
export interface Snapshot {
  agents?: AgentRow[];
  events?: FeedRow[];
  executors?: ExecutorEntry[];
  org?: OrgProjection;
  tools?: ToolRow[];
  health?: EngineHealth;
  tokens?: Rollup;
  /** `null` until a node has reported the counters — see {@link OrgBudget}. */
  budget?: OrgBudget | null;
  schedules?: ScheduleRow[];
}

export interface Frame {
  kind: PushKind;
  data?: unknown;
  id?: number;
  what?: string;
  error?: string;
  ts?: string;
  /** The seat an `inbox_changed` frame is about. Only a socket WATCHING that
   *  seat is sent one, so a frame here is already this tab's own. */
  seat?: string;
  /** On an `unauthorized` error frame: the rule that refused — see
   *  {@link QueryRefusal}. Absent on every other frame. */
  reason?: string;
  /** On an `unauthorized` error frame: the grants any one of which would have
   *  admitted the caller. An EMPTY list is an answer — no grant would. */
  grants?: string[];
  /** On a QUERY's `unavailable` error frame: the state log's own refusal
   *  code, when one is behind the answer, or the code of a surface the node
   *  serves none of now — `no_active_revision` for a work, page or search
   *  question on a node that has no company yet, Gitlet's own for a
   *  code question — see {@link LogRefusal}. Never on a watch's, whose words
   *  stay in the node's log because what the directory says about a login
   *  names its seat. */
  refusal?: string;
  /**
   * A sentence for the person, on two error frames and nowhere else: a query's
   * `unavailable` (the state log's sentence for its refusal, what happened and
   * what to do, whose advice agrees with `retry_after`) and a `bad_params` (the
   * parameter to change and what it accepts). Both are written FOR the caller;
   * every other failure's text stays in the node's log, and so does a
   * refusal's own detail, so this is never a path, a position, a setting or a
   * driver's message.
   */
  detail?: string;
  /** On an `unavailable` error frame, a query's or a watch's: seconds before
   *  asking this node again, and ZERO when waiting will not change the
   *  answer. Never omitted there — and waited out, through
   *  `unavailableRetryMs`, by everything that asks again. */
  retry_after?: number;
  /** On a `feature_withheld` error frame: the feature whatever runs the engine
   *  withholds from the company (ADR-0209). Absent on every other frame. */
  feature?: string;
  /** On a `feature_withheld` error frame: the plan page to ask for it on,
   *  `want` set to it; absent where none is set, and on every other frame. */
  plan_page?: string;
  /** On an `artifact_join` error frame: the artifact whose room was refused
   *  (with the join's `id`) or withdrawn (with no `id`, because the reader's
   *  access narrowed while they were in it). Absent on every other frame: a
   *  room's pushes name their artifact in their own payload. */
  artifact?: string;
}

/**
 * Why the engine refused a question on AUTHORITY — the machine-readable half of
 * an `unauthorized` answer, which the socket's error frame carries under the
 * same keys the REST envelope does.
 *
 * `grants` are the capabilities any ONE of which would have admitted the
 * caller; an empty list means no capability would, and what the rule asks is
 * something else — a relation the org chart does not hold, an agent's own
 * seat, a seat to act as — which `reason`, the deciding rule's own word
 * (`not_self`, `unseated`, …), names and `contract/authority.ts` says.
 */
export interface QueryRefusal {
  reason: string;
  grants: string[];
}

/**
 * What an `unavailable` answer says beyond its code — the machine-readable half
 * the socket's error frame carries under the keys a REST 503 does
 * (`refusal`, `detail`, and the `Retry-After` header as `retry_after`).
 *
 * `unavailable` covers two opposite facts. A node that is catching up, or whose
 * coordination store blinked, answers the same question a few seconds later;
 * a node whose state log is full, that holds a record it cannot decode or whose
 * broker refused the read's barrier answers it the same however often it is
 * asked. `retryAfter` is what tells them apart, and its ZERO is the answer:
 * asking this node again changes nothing, so a screen stops asking on a timer
 * and says what would.
 */
export interface LogRefusal {
  /** The state log's own code (`behind`, `log_full`, `deferred`, …), or the
   *  code of a surface the node serves none of now — `no_active_revision`
   *  where it has not been handed a company yet and the question is over its
   *  tracker or knowledge base, Gitlet's own (`applying`,
   *  `config_apply_failed`, …) for a code question — the code a REST 503
   *  carries for it, or null where none is behind the answer. */
  code: string | null;
  /** The engine's sentence for the condition, written for a person: what
   *  happened and what to do, in step with `retryAfter`. Every condition has
   *  one, a state-log refusal's and a coordination store that did not answer
   *  alike, and `QueryState` draws it as it stands. Never the refusal's own
   *  detail, which names positions and settings for whoever runs the node and
   *  stays in its log. */
  detail: string | null;
  /** Seconds before asking THIS node again; zero when waiting will not
   *  change the answer, and then nothing re-asks on a timer. Read through
   *  `retryAfterMs`, which bounds it at `RETRY_AFTER_MAX_MS`. */
  retryAfter: number;
}

/** The named answers the socket's request/response channel serves. */
/** One field's move, AS TEXT — every renderer of a delta wants
 *  "todo → in_progress", and the typed value is on the row for anything that
 *  needs it. A SET (watchers, an edge kind, tags) carries what it gained and
 *  lost instead, each sorted and each member whole, with `from` and `to`
 *  empty (`worklet.Delta`). */
export interface WorkDelta {
  from: string;
  to: string;
  added?: string[];
  removed?: string[];
}

/** One commit, as the activity feed renders it.
 *
 *  `at` is the AUTHORED instant — what the writer's own clock said, and what a
 *  card renders — and `effective_at` is the fleet-agreed one every duration is
 *  measured on. Both, because they are different facts and a surface carrying
 *  one of them silently answers a different question than it looks like. */
export interface WorkActivityRecord {
  id: string;
  log_seq: number;
  log_stream: string;
  log_generation: number;
  at: string;
  effective_at: string;
  kind: string;
  actor?: string;
  actor_kind?: string;
  operator_id?: string;
  subject_kind: string;
  subject_id: string;
  subject_key?: string;
  /** `subject_key` opens ANOTHER task — one that claimed it first — so the
   *  subject is reached by `subject_id`. See `subjectItem`. */
  subject_key_collision?: boolean;
  project?: string;
  excerpt?: string;
  fields?: Record<string, WorkDelta>;
  comment_id?: string;
  turn_id?: string;
  /** The question this commit asked or answered, as it stands NOW. */
  ask?: WorkAskView;
  /** How a reader tells "nothing was announced" from "nothing happened" —
   *  which is the whole reason a quiet commit still writes a row. */
  notified: boolean;
  /** An announcement a repair duty issued rather than the write it is about
   *  — the mirror of a one-sided dependency, or the "ready" an unblocked
   *  task's assignee never got — so a card read late says why it came then.
   *  It says nothing about when the broker accepted the commit. */
  late?: boolean;
}

export interface WorkActivityAnswer {
  records: WorkActivityRecord[];
  /** The key of every task id these records NAME, resolved on the answering
   *  node — a relation delta carries the other task's id, because a key belongs
   *  to that task's own row and a history row is written once by N nodes and
   *  repaired by nothing. So the id is what the record claims and the key is
   *  what this answer resolves, which is the same split `subject_key` already
   *  takes.
   *
   *  ABSENT IS NOT EMPTY, in both directions. An id the answering node holds no
   *  row for is left OUT rather than mapped to "" — a deferred record names a
   *  task this node has not applied, and a blank key renders as a task with no
   *  name — and a page whose deltas name nothing resolvable carries no map at
   *  all, so a reader guards for undefined rather than for `{}`. */
  keys?: Record<string, string>;
  /** Resumes exactly after the last row, as a log POSITION — a bare sequence
   *  names no stream and no generation, so a cursor built from one cannot
   *  survive a reanchor. */
  next_cursor?: string;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
}

/** A structured ask: the question, two to four options, what the asker
 *  recommends and why, what it looked at, and the role the person is asked
 *  in. The engine enforces its shape, that an agent's names its
 *  recommendation and why, and that an answer's `choice` names one of its
 *  options. */
export interface WorkDecision {
  question: string;
  options: WorkDecisionOption[];
  /** An option id. Always set on an agent's decision; absent when a person
   *  asking has no view, and on the engine's approval of a held call. */
  recommended?: string;
  rationale?: string;
  evidence?: WorkDecisionEvidence[];
  /** `approver`: the answer IS the decision. `contributor`: it is an input
   *  to a decision somebody else makes. */
  role: "approver" | "contributor";
  /** Where the asker will report what was decided: a channel of the company's
   *  chat, `surface` being that chat's own name (`chat`, a vendor's, or a
   *  connection's), which the engine writes. */
  inform?: { surface: string; channel: string };
}

/** What a question is for, where one of its options approves one exact thing,
 *  such as a command for a server (`worklet.AskAct`, ADR-0125). The engine sets
 *  it, and only on a question it composed itself. */
export interface WorkAskAct {
  kind: DelegatedAct;
  /** The option whose choice approves it, which a screen sends only once the
   *  whole question was shown (`AnswerAsk`). */
  approve: string;
}

export interface WorkDecisionOption {
  id: string;
  label: string;
  detail?: string;
}

/** One of the several questions a run asks at once, as its harness's own
 *  question tool puts them (`decision.Question`). Its options are a decision's. */
export interface RunAskedQuestion {
  /** What its answer names it by. */
  id: string;
  /** What it is about, in a word or two. */
  header?: string;
  question: string;
  options: WorkDecisionOption[];
  /** Whether several of its options may be chosen. */
  multiple: boolean;
  /** The options the asker would choose, by id: one at most, unless
   *  `multiple`. */
  recommended?: string[];
}

/** What a person gave one of them (`decision.Answer`): options, words or both,
 *  as `answer_executor` takes it in `answers`. */
export interface RunQuestionAnswer {
  question: string;
  options?: string[];
  words?: string;
}

/** One thing a decision cites. A task's `ref` is its id — resolved at write,
 *  because a key moves with the task — and a url's is https. */
export interface WorkDecisionEvidence {
  kind: "task" | "page" | "turn" | "run" | "artifact" | "url";
  ref: string;
  label?: string;
}

/** One question waiting on somebody, with what to do about it. */
export interface WorkAskRow extends WorkSummary {
  comment: string;
  asked_by: string;
  asked_at: string;
  /** The question whole, or empty where `work_my_work` left it out, which
   *  `body_not_included` then says with its size. */
  body: string;
  body_not_included?: string;
  /** Present when the ask asks somebody to choose, which an agent's
   *  question to a person always does; an older one asked in words has none. */
  decision?: WorkDecision;
  /** What one of those options approves; absent where none approves anything. */
  act?: WorkAskAct;
  /** Whether the ask is still waiting on an answer. */
  open?: boolean;
  /** The literal call that answers it. A model handed a comment id still has
   *  to compose the call, and every one it composes differently is a round
   *  spent being refused. Absent on an answered ask, which nothing answers
   *  again. */
  answer_with?: string;
}

/** One sub-item claimed by somebody. It lives on ANOTHER person's task, which
 *  is why it is its own block: no assignee filter over tasks reaches it. */
export interface WorkChecklistRow {
  task: string;
  task_key: string;
  /** `task_key` opens another task, so the task is reached by `task`. See
   *  `checklistTask`. */
  task_key_collision?: boolean;
  task_title: string;
  checklist: string;
  item: string;
  name: string;
  done: boolean;
}

/** How many rows one `work_my_work` block holds in full. `capped` says the
 *  count stopped at the engine's ceiling, so `total` is a floor, not a fact. */
export interface WorkClaimTotal {
  total: number;
  capped?: boolean;
}

/** One [WorkClaimTotal] per block, keyed by the block's own name. */
export interface WorkMyWorkTotals {
  priorities: WorkClaimTotal;
  assigned: WorkClaimTotal;
  asked_of_me: WorkClaimTotal;
  checklist_items: WorkClaimTotal;
  collaborating: WorkClaimTotal;
  watching_recent: WorkClaimTotal;
  unblocked_recent: WorkClaimTotal;
  holding_up: WorkClaimTotal;
}

/** One open item a person holds that other open work waits on. */
export interface WorkHoldingRow extends WorkSummary {
  /** How many open items wait on it, directly or through another, each once. */
  blocks: number;
  /** The count stopped at the engine's ceiling, so `blocks` is a floor. */
  blocks_capped?: boolean;
  /** Who holds the waiting work, the person left out, sorted, at most eight. */
  holders: string[];
  /** When the person came to hold it: when it was last assigned (or filed
   *  already assigned), or when the question it is held by was put. Absent
   *  where neither is recorded. */
  held_since?: string;
  /** The open question to the person this row is held by, its comment id,
   *  where they hold the item by being asked: the item itself waits on them. */
  asked?: string;
  /** How many agent items wait on the person through this row. */
  agent_waiting: number;
}

/** `holding_up` summed over agent work, across every held item walked. */
export interface WorkHoldingAgents {
  /** Held items that agent items wait on. */
  items: number;
  /** Distinct agent items waiting on the person. */
  agent_items: number;
  /** A walk stopped at its bound, so both counts are floors. */
  capped?: boolean;
}

/** Everything one person is expected to look at — eight different CLAIMS on
 *  their attention, each bounded the same so no block crowds out another. */
export interface WorkMyWork {
  handle: string;
  /** In the STORED order, never re-sorted: the order is the content — it is
   *  what somebody decided — and sorting it discards the decision. */
  priorities: WorkSummary[];
  assigned: WorkSummary[];
  asked_of_me: WorkAskRow[];
  checklist_items: WorkChecklistRow[];
  collaborating: WorkSummary[];
  watching_recent: WorkSummary[];
  unblocked_recent: WorkSummary[];
  /** What they hold that other open work waits on, the most waited on first. */
  holding_up: WorkHoldingRow[];
  /** `holding_up` summed over agent work: what the Inbox leads with. */
  holding_agents: WorkHoldingAgents;
  /** Every block counted in FULL, by the predicate that drew its page and in
   *  the same transaction. A block is a page of at most twenty rows; its total
   *  is the claim — so a count is drawn from here, never from a length. */
  totals: WorkMyWorkTotals;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete: boolean;
  incomplete?: WorkIncomplete;
  /** Every row's flow read the seats' live facts (`WorkloadAnswer.flow_live`). */
  flow_live: boolean;
}

/** One notice in a person's inbox, as `worklet.InboxNotice` serialises it.
 *
 *  THE ONE FACT NO COMMERCIAL TRACKER RECORDS is `reason`: the applier writes
 *  WHY this change found this person, as one of nineteen, in the precedence
 *  order that decided it. A notice also says whether it ASKS something of them
 *  (`addressed`) or merely informs, and whether it arrived only because nobody
 *  better was found (`fallback`). */
export interface WorkInboxNotice {
  /** The history row this came from, and what a mark names. */
  record_id: string;
  log_seq: number;
  log_stream: string;
  log_generation: number;
  /** The AUTHORED instant — a card saying "yesterday" must not move because a
   *  record was redelivered. */
  at: string;
  reason: string;
  /** Which half of the person's own split this fell in. */
  primary: boolean;
  /** It asks something rather than informing: a turn that must answer. */
  addressed: boolean;
  /** Delivered only because nobody better was found — a lead hearing about a
   *  report's task because the report has left. */
  fallback?: boolean;
  kind: string;
  subject_id: string;
  /** The human-readable key, resolved by the applier so the read is an index
   *  range rather than a join. */
  subject_key?: string;
  /** The id of the TASK this notice is about, absent when it names none: the
   *  subject for a task commit, and the task a lead put at the top of the list
   *  for a `prioritised` notice — whose subject is the PERSON while
   *  `subject_key` is the task's. See `noticeItem`. */
  task?: string;
  /** The key STORED here now opens a task other than `task`, so the notice is
   *  reached by `task` — asked of this key rather than read off the task,
   *  because a task moved since answers to a new one. See `noticeItem`. */
  subject_key_collision?: boolean;
  /** That task as it stands NOW (`worklet.NoticeTask`), where the notice says
   *  what happened then. Absent on a notice that names no task, and once the
   *  task was deleted permanently. */
  task_now?: {
    title: string;
    status: WorkStatus;
    status_group: WorkStatusGroup;
    assignee?: string;
    /** It is in the trash. */
    removed: boolean;
  };
  /** What the change moved of that task (`worklet.NoticeMoves`), `assignee`
   *  whom it was handed to. Absent where it moved neither. */
  moved?: { status_from?: WorkStatus; status_to?: WorkStatus; assignee?: string };
  /** The change is a comment in a thread they had written in before it,
   *  whichever reason it reached them under. */
  reply_to_you: boolean;
  excerpt?: string;
  actor?: string;
  actor_kind?: string;
  /** The comment this change wrote and the agent turn that made it. */
  comment_id?: string;
  turn_id?: string;
  /** The question this notice is about — the ask itself for `asked`, the ask
   *  it answered for `answered` — read NOW, so an answered one reads closed. */
  ask?: WorkAskView;
  read: boolean;
  snoozed?: boolean;
  /** When its snooze ends; with `snoozed` false, when the notice came back. */
  snoozed_until?: string;
}

/** A position on one domain's log, as a mark reads through it. */
export interface InboxPosition {
  stream: string;
  generation?: number;
  seq: number;
}

/** What a code notice carries of its change, read with the page
 *  (`gitlet.NoticeChange`): its title, state and work item — and, where the
 *  read asked for `cards`, what its card draws besides, read once the page
 *  was composed for the notices it kept. */
export interface CodeNoticeChange {
  title: string;
  state: string;
  work_item?: { backend: string; id: string; key: string; project?: string };
  /** The description's first KiB; `body_cut` says there is more. A card's. */
  body?: string;
  body_cut?: boolean;
  /** The findings seats raised that stand open, by severity. A card's. */
  agent_findings?: Record<string, number>;
  /** Where a live change's merge stands, judged for its reader; absent for a
   *  merged or closed change, which merges nothing. A card's. */
  readiness?: CodeNoticeReadiness;
}

/** What a code notice carries of its change's readiness
 *  (`gitlet.NoticeReadiness`): its counts and its first sentence — the first
 *  unmet precondition's, else the first still computing, else that it is
 *  ready. The change's own page reads every precondition. */
export interface CodeNoticeReadiness {
  met: number;
  total: number;
  first: string;
}

/** One notice Gitlet routed to a person (`gitlet.InboxNotice`). */
export interface CodeInboxNotice {
  record_id: string;
  log_seq: number;
  log_stream: string;
  log_generation: number;
  at: string;
  reason: string;
  primary: boolean;
  addressed: boolean;
  fallback?: boolean;
  repo: string;
  change_id: string;
  /** The change's name, web!42. */
  change_ref: string;
  excerpt?: string;
  change?: CodeNoticeChange;
  read: boolean;
  snoozed?: boolean;
  /** When its snooze ends; with `snoozed` false, when the notice came back. */
  snoozed_until?: string;
}

/** Why a comment on an artifact reached a person: owner, assignee of its work item, mentioned, or
 *  already in the thread. The first three are primary by default; `participant` is context. */
export type ArtifactInboxReason = "owner" | "assignee" | "mention" | "participant";

/** What the record behind an artifact notice did to its comment thread. */
export type ArtifactCommentOp =
  "comment_open" | "comment_reply" | "comment_resolve" | "comment_reopen";

/** A comment thread as it stands, read with the page where the read asked for
 *  `cards` (`artifactsdomain.NoticeThread`): a card's alone. */
export interface ArtifactNoticeThread {
  status: "open" | "resolved";
  /** The version the thread was made on. */
  version: number;
  /** The text the commenter selected, where they selected any. */
  quote?: string;
  /** The remarks the thread still holds. */
  remarks: number;
  resolved_by?: string;
  resolved_version?: number;
}

/** One notice about a comment on an artifact (`artifactsdomain.InboxNotice`).
 *  Commenting is a relation to the artifact, so no app holds it. */
export interface ArtifactInboxNotice {
  /** The record on the artifacts log, and what a mark names. */
  record_id: string;
  log_seq: number;
  log_stream: string;
  log_generation: number;
  at: string;
  reason: ArtifactInboxReason;
  primary: boolean;
  addressed: boolean;
  op: ArtifactCommentOp;
  /** The artifact's id. */
  artifact: string;
  /** The thread's id. */
  thread: string;
  /** The remark the record made, for an open or a reply. */
  remark?: string;
  /** Its first 600 bytes; absent for a resolve or a reopen, and once removed. */
  excerpt?: string;
  actor: string;
  actor_kind: string;
  /** The artifact's title and kind as they stand, read with the page; absent
   *  where the page's heads hold none. */
  title?: string;
  artifact_kind?: string;
  thread_state?: ArtifactNoticeThread;
  read: boolean;
  snoozed?: boolean;
  /** When its snooze ends; with `snoozed` false, when the notice came back. */
  snoozed_until?: string;
}

/** One notice of a person's COMPOSED inbox (`inbox.Notice`): what every source
 *  says alike, and the source's own notice whole in `extra`. */
export type InboxNotice =
  | InboxNoticeOf<"tracker", WorkInboxNotice>
  | InboxNoticeOf<"code", CodeInboxNotice>
  | InboxNoticeOf<"artifacts", ArtifactInboxNotice>;

export interface InboxNoticeOf<S extends string, E> {
  source: S;
  record_id: string;
  /** Where it sits on its source's log: what that source's mark reads through. */
  position: InboxPosition;
  at: string;
  reason: string;
  primary: boolean;
  addressed: boolean;
  fallback?: boolean;
  kind: string;
  subject: { id: string; key?: string; title?: string };
  excerpt?: string;
  actor?: string;
  actor_kind?: string;
  read: boolean;
  snoozed?: boolean;
  /** When its snooze ends; with `snoozed` false, when the notice came back. */
  snoozed_until?: string;
  extra: E;
}

/** One source a composed inbox read, and what it said of the person's marks. */
export interface InboxSourceState {
  /** Worklet's, Gitlet's, or the artifacts', each counted on its own log. */
  name: "tracker" | "code" | "artifacts";
  seen_through?: InboxPosition;
  primary_reasons: string[];
  /** The newest notice of this source the page carries. */
  newest?: InboxPosition;
}

/** A page of a person's composed inbox — every native domain's notices,
 *  interleaved by when each happened (`inbox.Page`). */
export interface InboxAnswer {
  handle: string;
  notices: InboxNotice[];
  /** The sources read: each one the reader may read, and no other. */
  sources: InboxSourceState[];
  /** Counts over THIS PAGE. */
  unread: number;
  primary: number;
  /** One position per source, past this page; absent once every source is read. */
  next_cursor?: string;
  /** The WEAKEST level a source was read at: the page is no fresher than its stalest half. */
  read_level?: ReadLevel;
  /** Every source read held every notice its scan reached. */
  complete: boolean;
}

/** The ask a notice or a feed row is about, as it stands at the read. */
export interface WorkAskView {
  /** The ask's own comment id — what an answer names in `answers`. */
  comment: string;
  asked_of: string;
  open: boolean;
  /** An open ask the facts settled: asked again since (`superseded`), or its
   *  item finished (`moot`). It waits on nobody; an answer is still recorded. */
  overtaken?: "superseded" | "moot";
  /** Who closed it and when: the answer's author, or with `resolved` whoever
   *  resolved it without an answer. Absent while open. */
  answered_by?: string;
  answered_at?: string;
  resolved?: boolean;
  /** The option the answer chose, by id. */
  choice?: string;
  decision?: WorkDecision;
  /** Why its asker withdrew it, where the withdrawal recorded it. */
  withdrawn?: WorkWithdrawn;
  /** The person's "not yet" that closed it, where it was put off. */
  deferral?: WorkDeferral;
}

/** A person's "not yet, check back on ..." to an ask (`worklet.Deferral`). */
export interface WorkDeferral {
  /** When the asker is handed the item again. */
  until: string;
  reason: string;
}

/** Why an asker withdrew their question (`worklet.Withdrawn`), and what now
 *  covers it. */
export interface WorkWithdrawn {
  /** The reason's words as they stand; empty where it was since removed. */
  reason: string;
  reason_comment: string;
  /** What covers it: another work item, or a link. */
  replaced_by?: { item?: WorkTaskRef; url?: string };
}

/** A page of one person's inbox. */
export interface WorkInboxAnswer {
  handle: string;
  notices: WorkInboxNotice[];
  /** The split that was APPLIED, defaulted — so a screen can say "you are
   *  seeing these because" without repeating the defaulting rule. */
  primary_reasons: string[];
  /** Where this person's own record says they have read to. */
  seen_through?: { stream?: string; generation?: number; seq?: number };
  next_cursor?: string;
  /** Counts over THIS PAGE, and the answer says so: a total over the table
   *  would be a second scan of rows this answer did not return. A badge built
   *  on them therefore saturates at the page size rather than claiming a
   *  total. */
  unread: number;
  primary: number;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete?: boolean;
  incomplete?: WorkIncomplete;
}

/** One ranked hit from the company's own lexical item search. */
export interface WorkRanked {
  id: string;
  key: string;
  /** As `WorkSummary.key_collision`: the key opens another task. */
  key_collision?: boolean;
  title: string;
  project: string;
  type: string;
  status: string;
  assignee?: string;
  /** The item's own priority, drawn as the Board draws it. */
  priority: string;
  /** A PLACE, 1-based, and not a score: a ranking's weights mean something
   *  only beside its own others. */
  rank: number;
  /** The index's own excerpt, which is what makes a ranked answer readable
   *  without opening every hit. */
  snippet?: string;
}

/** The ranked search, and the one refusal that is not a failure.
 *
 *  `available: false` with `reason: "building"` means this node joined
 *  recently and is still indexing — items that exist are simply not findable
 *  from here yet. It is reported rather than returned as an error because
 *  nothing is wrong, and a screen that drew "nothing matches" would have a
 *  reader file the duplicate. */
export interface WorkSearchAnswer {
  hits: WorkRanked[];
  available: boolean;
  reason?: string;
  note?: string;
  coverage: SearchCoverage;
}

/** One person a change reached, and why.
 *
 *  `reason` is the ONE of nineteen that named them — the resolution is ordered
 *  and a handle appears once — and `addressed` is whether the notice ASKS
 *  something of them rather than informing them. */
export interface RoutingRecipient {
  handle: string;
  reason: string;
  addressed: boolean;
  fallback?: boolean;
  fallback_rank?: number;
  excerpt?: string;
}

/** What this node can say about who one change reached.
 *
 *  THE THREE EMPTY STATES ARE THREE ANSWERS and each sends a reader somewhere
 *  different: `nobody` at who has left the company, `swept` at the retention
 *  horizon, `unknown` at neither. `quiet` is the commit that announced nothing
 *  at all, which is most of them. */
export type Delivery = "quiet" | "reached" | "nobody" | "swept" | "unknown";

/** Who one change woke, and under which reason. */
export interface WorkRoutingAnswer {
  record_id: string;
  /** False when no change with that id exists here — a dead link, or a
   *  reanchor that has not replayed this far. NOT the same as a change that
   *  woke nobody. */
  held: boolean;
  kind?: string;
  subject_id?: string;
  subject_key?: string;
  actor?: string;
  actor_kind?: string;
  at?: string;
  /** Whether the commit CARRIED a notification. It does not mean somebody was
   *  woken: the applier deliberately does not hold the roster that would
   *  need, so an announced change can still reach nobody. */
  notified: boolean;
  recipients: RoutingRecipient[];
  delivery: Delivery;
  /** The instant the stated retention horizon falls on — what `delivery` was
   *  decided against. */
  retained_from?: string;
  /** The list was cut. It cannot happen for a change this engine wrote, so
   *  it means a peer wrote a larger recipient set. */
  truncated?: boolean;
  addressed: number;
  fallback: number;
  read_level?: ReadLevel;
  log_seq?: number;
  applied_through?: number;
  log_lag?: number;
  complete?: boolean;
  incomplete?: WorkIncomplete;
}

/** One unit of agent work, as a list row. */
export interface TurnRow {
  /**
   * ONE RUN of a turn. A trigger that fails without acting is redelivered, so
   * one unit of work legitimately runs several times, and each run is its own
   * id: `(turn_id, phase, iteration)` is the key every phase row is stored
   * under, and it has to be unique per execution. See `adr/0017`.
   */
  turn_id: string;
  /**
   * The unit of work behind that run — what groups a trigger's attempts.
   * Absent for a run with no ledgerable trigger (a scheduled fire, a
   * sub-agent).
   */
  work_key?: string;
  agent_id?: string;
  role?: string;
  /** The span of the turn's own EVENTS, which is not its duration. */
  started_at: string;
  ended_at: string;
  /** The turn's OWN measurement: the sum of every completed segment's, so a
   *  turn that parked and resumed counts both and not the wait between them.
   *  Zero for one that has completed no segment — `complete` and `parked` say
   *  which. */
  duration_ms: number;
  /** Whether the turn ENDED: its newest completion record is not a
   *  suspension. A turn with no completion is either running or died
   *  mid-flight, and those look identical from a list. */
  complete: boolean;
  /** Whether the turn is waiting on its executor in its box: its newest
   *  completion is a suspension, and it completes again when the launch is
   *  collected. Never true beside `complete`. */
  parked?: boolean;
  phases: number;
  /** SELF-ITERATE rounds — the highest iteration any phase reached. A phase's
   *  TOOL rounds are `rounds_used` on its own record; the two are different
   *  quantities and were both called "rounds", so a one-iteration turn listed
   *  "Rounds 1" directly above phase rows reading "3r" and "1r". */
  iterations: number;
  /** Whether ANY event of the turn was a failure, which is a different
   *  question from its outcome: a turn can recover from a failed provider
   *  call and still end well. */
  failed: boolean;
  /** Why it failed: the message and class of the record that ended it (the
   *  turn's own completion first, then a failed phase or a failure event).
   *  Absent for a turn that carried no failure. */
  error?: string;
  error_kind?: string;
  /** Whether a PERSON ended the turn — a pause with `stop_running` reached it
   *  at a round, or ended the executor it was parked on. Never a failure:
   *  a stopped completion carries no `failed`. Absent when nobody stopped it. */
  stopped?: boolean;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  /** The share of `input_tokens` the provider's prompt cache served and
   *  stored — a BREAKDOWN of the input, never an addition to it. */
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  /** How many of the turn's runs Crewlet could not read whole: with any, its
   *  tokens are a lower bound (`lib/spend.ts`' `spendFigure`). */
  gapped?: number;
  /** Every distinct model the turn used, comma-joined. */
  models?: string;
  summary?: string;
  trigger?: string;
  /** Whether the turn held emails of its agent, which its `summary` and what
   *  failed of it can repeat: a reader who may not read those is sent neither. */
  emails?: boolean;
  /** What started the turn: the object its earliest trigger named and why it
   *  reached the seat. Absent where no record names one, and withheld from a
   *  reader without the object's app. */
  origin?: TurnOrigin;
  /** The one work item the turn is charged to, off its completion record.
   *  Absent for a turn on nothing — which includes one still running, since a
   *  sole write names its item only at the end. */
  work_item?: TurnWorkItem;
}

/** What started a turn (`types.TriggerOrigin`). `kind` is `chat_message`
 *  (`id` the message's, `reason` the routing reason it reached the seat),
 *  `work_item` (`id` the item's key, `reason` the tracker's), `schedule` (`id`
 *  its name), `code_change` (`id` the change as the Gitlet screens name it,
 *  `web!42`, `reason` the code notice's), `alarm` (`id` the alarm instance as the alarms page names it,
 *  `reason` its transition: `fired` or `cleared`), `delegated_request`
 *  (`id` the request a delegate decides, `reason` its act), `followup`
 *  (`id` the follow-up the seat scheduled for itself), `meet` (`id` the
 *  meet whose call or message started it) or `email` (`id` the email that came
 *  for the seat or that it wrote, `reason` who wrote it or what became of it).
 *  OPEN, for a kind a newer engine adds. */
export interface TurnOrigin {
  kind:
    | "chat_message"
    | "work_item"
    | "schedule"
    | "code_change"
    | "alarm"
    | "delegated_request"
    | "followup"
    | "meet"
    | "email"
    | (string & {});
  id: string;
  reason?: string;
}

/** The work item a turn is charged to — `work_item` on the turn events. The
 *  `id` is the identity and `key` the label a person reads; `<backend>:<id>`
 *  is unique across trackers, the bare id is not. `native` is Worklet, the
 *  spelling every stored record keeps, and no screen shows it
 *  (`lib/work.ts`'s `WORKLET_ITEM_BACKEND`). */
export interface TurnWorkItem {
  backend: "native" | (string & {});
  id: string;
  key: string;
  project: string;
}

export interface TurnsAnswer {
  turns: TurnRow[];
  /** The cursor to resume from — an OPAQUE token, handed back as `before`
   *  exactly as it came and never built from a row, since it names where the
   *  page's last turn is listed and that turn's id rather than any field a row
   *  carries — and `null` on the last page, present only while more turns lie
   *  past this one. The fleet's, so it can be present on an empty page: where
   *  a node's page stopped, with nothing above it left to show. */
  next: string | null;
  /** Which nodes the page was merged from. */
  coverage?: Coverage;
  /** Why turns of it come without what they say — see [EventsPage.emails_withheld]. */
  emails_withheld?: string;
}

/** Who the engine resolved this caller to — see `lib/viewer.ts`. */
export interface Viewer {
  /** The principal's login: a person's dotted name, or a machine's `class:id`. */
  login: string;
  /** The capabilities this caller carries, after the node's ceiling. */
  grants: string[];
  /** The seat the identity directory binds this caller to, or "".
   *  UNBOUND IS AN ORDINARY STATE, not a misconfiguration. */
  handle: string;
  /** That seat's display name, or "". */
  name: string;
  /** That seat's kind — `human` or `agent` — or "" for no seat. */
  kind: string;
  /**
   * The name this caller's OWN record is kept under — their inbox, pins,
   * priorities and personal views: the seat for a bound person, the login for
   * everybody the directory binds to none. Every tool writes their record under
   * it, so every personal read asks by it. "" for a caller with no record.
   */
  owner: string;
  /** The tools `POST /operator/act/{tool}` would serve this caller: the
   *  catalogue's writes the authority table can admit them to before any
   *  object is named, so a screen enables exactly the controls a press of
   *  could be served. NOBODY IS REFUSED FOR BEING UNBOUND (ADR-0024): an
   *  unbound credential acts under its own login. Empty on a node that has
   *  not been handed a company — every press would be refused there. */
  acts: string[];
  /** The project this person's create lands in when it names none — the
   *  engine's own default for their seat, which `create_work_item` applies.
   *  "" for a caller bound to no seat, and when their team and every team
   *  above it owns none. */
  project: string;
  /** Whether this caller's credential may CHANGE the company document —
   *  the engine's own `config.APIAuth.MayWriteCompany`, the rule its config
   *  surface refuses a write with. False for an anonymous caller, and for
   *  every credential a managed document's `api.auth.company_writers` does
   *  not list (ADR-0030): a person's session, a machine token and a lead
   *  among them. It says nothing about authority — Admin, or a lead's
   *  subtree, still decides whether this caller may write at all. */
  config_writer: boolean;
  /** The Tier A token ids that alone may change a managed company document —
   *  who manages it — and EMPTY when it is not managed. An anonymous caller
   *  is told none. */
  config_managed_by: string[];
  /** Whether this caller may ask the Dashboard Assistant, and if not, why:
   *  the first failing condition (`internal/assistant/wire.ViewerAssistant`).
   *  Absent from an engine that does not serve the assistant, which the
   *  client reads as off (`assistantUnavailable`). */
  assistant?: AssistantViewerAssistant;
  /** On a company whose chat is a vendor's (`services.chat` is `vendor` on
   *  the org projection), that chat: told to a caller holding the Chatlet
   *  app, and null for anybody else and everywhere else. */
  chat_vendor: ServiceVendor | null;
  /** On a company that keeps its work in an app a module connects
   *  (`services.tracker` is `vendor`), that app: told to a caller holding the
   *  Worklet app, and null for anybody else and everywhere else. */
  tracker_vendor: ServiceVendor | null;
  /** On a company that keeps its pages in such an app (`services.knowledge` is
   *  `vendor`), that app: told to a caller holding the Doclet app, and null for
   *  anybody else and everywhere else. */
  knowledge_vendor: ServiceVendor | null;
  /** Whether this deployment names an artifact origin, so a framed kind's page
   *  can be opened at all (Tier A's `api.artifacts.external_url`). */
  artifact_pages?: boolean;
  /** Whether a composer's microphone can dictate through this node's own
   *  recognizer, and why not (`speech.Availability`). */
  dictation?: ViewerDictation;
}

/** A vendor's app in a Crewlet service's place, as the viewer's `chat_vendor`, `tracker_vendor` and
 *  `knowledge_vendor` name it. */
export interface ServiceVendor {
  /** Its line on Company › Integrations: the connection's name. */
  name: string;
  /** What a person calls it. */
  title: string;
}

/** The viewer's `dictation`: `reason` only while it is unavailable. */
export interface ViewerDictation {
  available: boolean;
  reason?: DictationReason;
}

// ---------------------------------------------------------------------------
// The sign-in surface — `/auth`, read by `protocol/auth.ts`
// ---------------------------------------------------------------------------

/**
 * What a session opened by a sign-in may do: everything its grants allow, or
 * — on a deployment that requires a second factor the person does not hold —
 * nothing but enrol one. The second is the code the engine refuses every
 * other route with, so one string names it wherever it is met.
 */
export type SessionStatus = "signed_in" | "second_factor_enrolment_required";

/**
 * What became of the session a browser signed out of: over, still running, or
 * nobody can say, since a node was asked to end it and its answer was lost.
 */
export type SessionEnd = "ended" | "not_ended" | "unknown";

/**
 * What every completed sign-in answers — a password, a redemption, a token
 * exchange, a step-up, an enrolment's replacement session.
 *
 * NO BEARER IN IT. The cookie the response set is the credential, and a body
 * carrying it too would put the one value most worth stealing where a script
 * can read it.
 */
export interface SignedIn {
  person: string;
  /** The login as the estate holds it, which is how a screen names them. */
  login: string;
  seat?: string;
  /** The absolute deadline, which no re-issue moves. */
  expires_at: string;
  position: string;
  status: SessionStatus;
}

/** What an invitation's screen renders from, before anything is spent. */
export interface InvitationView {
  /** The address it is for, opened for this one answer. */
  email: string;
  /** Who sent it, or absent. */
  invited_by?: string;
  /** The login this form PROPOSES from the address, or absent when nothing in
   *  it fits the grammar and the person must type one. */
  login?: string;
  /** The floor every password is held to. */
  min_password_length: number;
  /** The seat redeeming it binds the person to, as the chart calls it now —
   *  with no handle where the chart no longer holds it. Every invitation
   *  names one, because every person holds a human seat; one that names none
   *  (absent, or empty) is one whose redemption the engine refuses, and the
   *  screen says so before anybody types a password. */
  seat?: { handle?: string; name?: string };
  /** The login this BROWSER is signed in as, or absent for nobody: redeeming
   *  ends that session, so the form says so first. */
  signed_in_as?: string;
}

/** A password set from a reset link — and no session: the person signs in next. */
export interface PasswordSet {
  status: "password_set";
  login: string;
}

/**
 * A second factor's seed: the first leg of an enrolment, which stores nothing.
 * The second leg sends `secret` back with a code derived from it.
 */
export interface SecondFactorSeed {
  /** The seed in base32, for an app that is typed into. */
  secret: string;
  /** The `otpauth://` form an authenticator app opens, and scans as the setup's QR code. */
  uri: string;
}

/** A completed enrolment. */
export interface SecondFactorEnrolled {
  status: "enrolled";
  /** The whole session that replaced an enrolment-only one, or absent. */
  session?: SignedIn;
  /** What to do next where this node has not applied the factor yet, so the
   *  enrolment-only session was not replaced; absent otherwise. */
  detail?: string;
}

/**
 * What redeeming an invitation answers: the session it opened, or, where this
 * node has not applied the redemption yet, that the person has joined and how
 * they sign in.
 */
export type InvitationRedeemed = SignedIn | { status: "joined"; detail: string };

/** The one and only time a set of recovery codes is readable. */
export interface RecoveryCodes {
  codes: string[];
}

/** Who a session is, as `GET /auth/session` answers — the part a screen reads. */
export interface SessionAnswer {
  person: string;
  /** Their own name as their directory row holds it, or absent — what a screen
   *  calls a person no seat names. */
  name?: string;
  login: string;
  seat?: string;
  /** `person` or `machine`: a machine holds no second factor to manage. */
  kind: string;
  /** What this node lets the caller do: their grants, cut to its ceiling. */
  grants?: string[] | null;
  /** The absolute deadline of the session the request carried, or absent for
   *  a credential that is not a session. */
  expires_at?: string;
  /** The session the request carried, by the id a listing of the person's
   *  sessions names it by — absent exactly where `expires_at` is. */
  lineage?: string;
  status: SessionStatus;
  /** Whether single sign-on opened the session, which is confirmed with a
   *  second factor alone, never a password. */
  opened_by_issuer: boolean;
}

/**
 * What changing your own password answers: the new session that keeps this
 * browser signed in, or — where this node has not applied the change yet — the
 * plain fact that every session ended, this browser's with them.
 */
export type PasswordChanged = SignedIn | { status: "password_changed"; detail: string };

/** One seat a name could mean, and why. */
export interface ColleagueCandidate {
  handle: string;
  /** The tier that found it, as a person reads it ("handle matches exactly"). */
  why: string;
}

/**
 * A name resolved through the engine's own four tiers — the ones an agent's
 * `lookup_colleague` uses. `match` is set only when EXACTLY ONE seat is meant;
 * several is a list for the person to choose from, never a pick.
 */
export interface ColleagueAnswer {
  match: ColleagueCandidate | null;
  /** Every seat the name could mean, best tier first (the match included). */
  candidates: ColleagueCandidate[];
}

/** One window of the `work_flow` series: the census at its end (at now for
 *  the window now falls in) and how many tasks were delivered in it. */
export interface WorkFlowPoint {
  /** The window's label on the company calendar: `2026-09-23`, `2026-W39`. */
  window: string;
  start: string;
  end: string;
  not_started: number;
  active: number;
  done: number;
  closed: number;
  /** Changes in the window that took a task from not delivered to
   *  delivered: a cancellation is not one, and done → closed is not a
   *  second. */
  completed: number;
}

/** The company's work as a series — `work_flow`, the tracker's history
 *  replayed backward from today's census on the company clock. */
export interface WorkFlowAnswer {
  bucket: "day" | "week";
  project?: string;
  /** Oldest first; the last is the window now falls in. */
  points: WorkFlowPoint[];
  /** Today's open census, with the two shapes of trouble only the present
   *  can answer. */
  now: { not_started: number; active: number; blocked: number; overdue: number };
  /** Always false: nothing records when a task became blocked, so the past
   *  has no blocked count and a chart must not draw one. */
  blocked_history: boolean;
  read_level?: ReadLevel;
  complete: boolean;
}

/** One tracker row of the company feed. */
export interface FeedWorkRow {
  id: string;
  kind: "created" | "completed" | "handoff";
  at: string;
  cursor: string;
  actor?: string;
  actor_kind?: string;
  task: string;
  key?: string;
  /** The key is one another task claimed first, so a link built from it
   *  opens THAT task and this row's is reached by its id (`itemAddress`). */
  key_collision?: boolean;
  title?: string;
  project?: string;
  /** On a completion: the task's running totals, tokens only. */
  spend?: { tokens: number; turns: number; gapped?: number };
  /** On a completion with a charged turn: no reviewer ever sent it back. */
  first_pass?: boolean;
  /** On a create: the chat surface and conversation it was filed from. */
  origin?: { surface: string; conversation?: string };
  /** On a hand-off. */
  from?: string;
  to?: string;
  reassignments?: number;
  reassignment_budget?: number;
}

/** One merged row of `company_feed`: exactly one body, the kind's. */
export interface FeedEntry {
  kind: "completed" | "created" | "handoff" | "schedule" | "page";
  at: string;
  work?: FeedWorkRow;
  page?: {
    id: string;
    page_id: string;
    title?: string;
    container?: string;
    change: string;
    actor?: string;
    actor_kind?: string;
    turn_id?: string;
  };
  schedule?: FeedScheduleRun;
}

/**
 * A schedule's RUN in the company feed — a fire the scheduler dispatched,
 * never a tick it skipped — or several in a row: the engine folds consecutive
 * runs of one schedule for one runner that nothing else falls between into the
 * newest of them.
 */
export interface FeedScheduleRun {
  scope_type: string;
  scope_id: string;
  name: string;
  target?: string;
  outcome?: string;
  trace_id?: string;
  turn_id?: string;
  /** How many consecutive runs this row stands for, at least 1. */
  runs: number;
  /** The oldest of them, when `runs` is above 1. */
  since?: string;
}

/** `company_feed`: what the company did, newest first, merged across the
 *  tracker, the pages and the schedules' runs. */
export interface CompanyFeedAnswer {
  rows: FeedEntry[];
  /** Resumes every source where this page stopped; absent at the end. */
  next_cursor?: string;
  read_level?: ReadLevel;
  complete: boolean;
}

/** One thing waiting on a person's decision. */
export interface DecisionItem {
  kind: "ask" | "run";
  at: string;
  ask?: WorkAskRow;
  run?: ExecutorRow;
  /**
   * The agent that asked was asked under access it no longer holds: what
   * changed in its access since, as the lines it is told. Empty where the
   * change cannot be said line by line; absent once it asks again.
   */
  access_changed?: { lines: string[] };
  /** Where it stands for the caller: put to them, theirs to answer, and
   *  waiting on them (a run's are its row's own). */
  put_to_you: boolean;
  may_answer: boolean;
  needs_you: boolean;
}

/** `decisions`: the open asks put to a person and the executors parked on
 *  a question to them, newest first; and, on the caller's own record, the
 *  runs they may answer that wait on somebody else. */
export interface DecisionsAnswer {
  handle: string;
  items: DecisionItem[];
  /** Something lies past this page: an item `limit` left out, or an open ask
   *  past the 50 the tracker reads. */
  more: boolean;
  /** Everything that waits on the person, not the page: what is put to
   *  them, and on their own record what they may answer that its delegates
   *  escalated or left past their deadline. What the badge says. */
  total: number;
  /** The runs the caller may answer that wait on somebody else in good time:
   *  listed, and asking nothing of them yet. */
  answerable: number;
  /** The ask count reached the engine's ceiling, so `total` is a floor. */
  capped: boolean;
  /** When the longest-waiting one began waiting. */
  oldest_at?: string;
  read_level?: ReadLevel;
  complete?: boolean;
}

/** What closed one ask (`worklet.AskAnswer`): an answer, by the person asked
 *  or by somebody else, or a resolution without one. */
export interface WorkAskAnswer {
  /** Whoever closed it, by record name: not always the person asked. */
  by: string;
  by_kind?: string;
  at: string;
  /** The answer's own comment id; absent for an ask resolved without one. */
  comment?: string;
  /** The option chosen, by id. */
  choice?: string;
  /** The answer's words: the option's label where nothing else was written. */
  body: string;
  /** Closed without an answer: withdrawn by its asker. */
  resolved?: boolean;
  /** Why the asker withdrew it, where the withdrawal recorded it. */
  withdrawn?: WorkWithdrawn;
  /** The person's "not yet", where the answer put the ask off. */
  deferral?: WorkDeferral;
}

/** The asker's first record on the task after the ask closed
 *  (`worklet.AskFollowUp`), in the activity feed's terms. */
export interface WorkAskFollowUp {
  at: string;
  kind: string;
  excerpt?: string;
  fields?: Record<string, WorkDelta>;
  comment_id?: string;
}

/** One ask on a work item put to a person and closed lately
 *  (`worklet.AnsweredAsk`). */
export interface AnsweredWorkAsk {
  /** When it closed: `answer.at`. */
  at: string;
  ask: WorkAskRow;
  answer: WorkAskAnswer;
  /** Absent while the asker has written nothing on the task since, and for a
   *  reader the tracker shows no task to. */
  followed_up?: WorkAskFollowUp;
}

/** An executor's question as the record of its answer states it
 *  (`queries.RunAsked`), asked in a work item's ask's shape (ADR-0068). */
export interface AnsweredRunAsk {
  turn_id: string;
  /** The launch that asked: a turn's executor asks again under a new one. */
  launch_id: string;
  /** The seat whose executor asked. */
  agent_handle: string;
  /** What the run held of its agent's emails, which its question can repeat — see
   *  [EventRecord.emails]. */
  emails?: string;
  /** The question: the title of what the executor asked. */
  question: string;
  /** What the question says beside its title, as Markdown. Always sent, ""
   *  where the run gave none. */
  question_context: string;
  /** The options the run asked a person to choose between. Absent, never
   *  null, on an open question, which was answered in words. */
  decision?: WorkDecision;
  /** The several questions it asked at once, in `decision`'s place. */
  questions?: RunAskedQuestion[];
  asked_at: string;
  /** The task the run was on, where it was on one. */
  work_item?: WorkItemRef;
}

/** One executor's question a person answered lately and the executor took
 *  (`queries.AnsweredRunAsk`). An executor's question has no thread, so it carries
 *  no `followed_up`, and `answer.by` is always the person it is listed for. */
export interface AnsweredRun {
  /** When it was answered: `answer.at`. */
  at: string;
  run: AnsweredRunAsk;
  /** `body` is the person's words, or the chosen option's label where nothing
   *  else was written, as a work item's answer is. */
  answer: WorkAskAnswer;
  /** What they gave each of its several questions; absent where it asked one,
   *  or where they answered the lot in words. */
  answers?: RunQuestionAnswer[];
}

/** One question put to a person and closed lately: a work item's ask, or a
 *  executor's question, which is the one that carries `run`. */
export type AnsweredDecision = AnsweredWorkAsk | AnsweredRun;

/** `answered_decisions`: the asks put to a person and closed in the last
 *  week and the executors' questions they answered in it, newest closing
 *  first, together at most 50. */
export interface AnsweredDecisionsAnswer {
  handle: string;
  items: AnsweredDecision[];
  /** The start of the window. */
  since?: string;
  /** The window held more than the page. */
  truncated?: boolean;
  read_level?: ReadLevel;
  complete?: boolean;
}

/** One company day of one seat's turns, summed across every data node. */
export interface SeatActivityDay {
  /** A company date label, `2026-09-23`. */
  day: string;
  turns: number;
  failed: number;
  tokens: number;
}

/** One seat's totals over the window before, with `previous=true`. */
export interface SeatActivityTotals {
  turns: number;
  failed: number;
  reviewed: number;
  first_pass: number;
  sent_back: number;
  tokens: number;
  /** The changes the seat opened, the reviews it gave, and the findings the
   *  reviews of its own changes raised (`usage.CodeDay`), over the window. */
  changes_opened: number;
  reviews_given: number;
  findings_received: number;
  /** Every day of the previous window, oldest first — so the fortnight a
   *  week-on-week figure is made over comes from the same answer. */
  per_day: SeatActivityDay[];
}

/**
 * One seat's turns over a window of company days, from the replicated usage
 * domain — every data node's days summed (`seat_activity`).
 */
export interface SeatActivityRow {
  handle: string;
  role?: string;
  agent_id?: string;
  /** False for a seat whose days are in the window and that has left the chart. */
  in_chart: boolean;
  turns: number;
  failed: number;
  reviewed: number;
  first_pass: number;
  /** `first_pass` over REVIEWED turns, 0–100 — ABSENT when none was reviewed,
   *  which is no rate at all rather than 0%. */
  first_pass_pct?: number;
  /** Reviews that sent work back, not turns. */
  sent_back: number;
  /** Duration quantiles within `quantile_resolution`; absent with no turn. */
  p50_ms?: number;
  p90_ms?: number;
  tokens: number;
  /** The changes the seat opened, the reviews it gave, and the findings the
   *  reviews of its own changes raised (`usage.CodeDay`), over the window. */
  changes_opened: number;
  reviews_given: number;
  findings_received: number;
  /** Every day of the window, oldest first, a quiet day as zeros. */
  per_day: SeatActivityDay[];
  last_turn_at?: string;
  previous?: SeatActivityTotals;
}

/** `seat_activity`: every agent seat's turns over `days` company days. */
export interface SeatActivityAnswer {
  since: string;
  until: string;
  days: number;
  previous_since?: string;
  previous_until?: string;
  seats: SeatActivityRow[];
  /** The worst relative error of a quantile (0.06). */
  quantile_resolution: number;
}

// ---- artifacts ---------------------------------------------------------- //
//
// The artifacts' answers and pushes, as `internal/artifactsdomain`,
// `internal/artifactdata`, `internal/api/artifactsapi`,
// `internal/api/artifactdataapi` and `internal/api/stream` send them. The
// closed sets they are made of are the contract's (`contract/artifacts.ts`,
// what the frame reads, and `contract/artifactsworkspace.ts`, what only the
// artifacts workspace reads), held there against the engine; these are
// composed from them.

/** What an artifact is (`artifacts.Kind`). */
export type ArtifactKind = (typeof ARTIFACT_KINDS)[number];
/** A runtime capability a version declares (`artifacts.Capability`). */
export type ArtifactCapability = (typeof ARTIFACT_CAPABILITIES)[number];
/** A principal's relation to one artifact (`artifacts.Role`). */
export type ArtifactRole = (typeof ARTIFACT_ROLES)[number];
/** A role a share may grant. */
export type ShareableRole = (typeof SHAREABLE_ROLES)[number];
/** Who a share names. */
export type AudienceKind = (typeof AUDIENCE_KINDS)[number];
/** How the artifact origin isolates a page. */
export type OriginMode = (typeof ORIGIN_MODES)[number];
/** What a present member is doing. */
export type PresenceActivity = (typeof PRESENCE_ACTIVITIES)[number];
/** The kind of room a `presence` frame names (`presence.RoomKind`). */
export type PresenceRoomKind = (typeof PRESENCE_ROOMS)[number];
/** What a listing is about. */
export type ArtifactListScope = (typeof ARTIFACT_LIST_SCOPES)[number];
/** How a listing is ordered. */
export type ArtifactListSort = (typeof ARTIFACT_LIST_SORTS)[number];
/** What an artifact's history row is filed under (`artifactsdomain.HistoryOps`). */
export type ArtifactHistoryOp = (typeof ARTIFACT_HISTORY_OPS)[number];
/**
 * A top-level folder's visibility (`artifactsdomain.FolderVisibility`): a
 * preset a create may ask for, or `custom` for shares no preset describes,
 * which is answered and never asked for.
 */
export type ArtifactFolderVisibility = (typeof ARTIFACT_FOLDER_VISIBILITIES)[number] | "custom";
/** How one datastore field is stored and drawn. */
export type ColumnType = (typeof COLUMN_TYPES)[number];
/** Who reads a collection's rows. */
export type ReadRule = (typeof READ_RULES)[number];
/** A collection policy picked by intent. */
export type CollectionPreset = (typeof COLLECTION_PRESETS)[number];
/** What narrows a column's write rule. */
export type FieldCondition = (typeof FIELD_CONDITIONS)[number];
/** What one datastore op does. */
export type DataOpKind = (typeof DATA_OP_KINDS)[number];
/** What the applier decided about one write. */
export type DataVerdict = (typeof DATA_VERDICTS)[number];

/**
 * Who did something (`iam.Actor`). `kind` is `agent`, `human`, `operator` or
 * `system`; `operator_id` is the credential the author acted through, absent
 * where the row records none.
 */
export interface ArtifactActor {
  name: string;
  kind: string;
  operator_id?: string;
}

/** The principal set one share names (`artifacts.Audience`). `id` is empty for the company. */
export interface ArtifactAudience {
  kind: AudienceKind;
  id?: string;
}

/** One audience's role on one artifact (`artifacts.Share`). */
export interface ArtifactShare {
  audience: ArtifactAudience;
  role: ArtifactRole;
  granted_by: ArtifactActor;
  granted_at: string;
}

/** An artifact's status (`artifactsdomain.Status`). */
export type ArtifactStatus = "live" | "trashed";

/** One artifact's head (`artifactsdomain.Head`). */
export interface ArtifactHead {
  id: string;
  /** The DNS host label: the id in lowercase Crockford base32. */
  label: string;
  kind: ArtifactKind;
  title: string;
  description?: string;
  icon?: string;
  owner: string;
  owner_kind: string;
  source_key?: string;
  /** The folder it is filed in, absent at the top level. A folder grants nothing. */
  folder?: string;
  head_number: number;
  contract?: string;
  /** What the head version declares; empty, never absent, for none. */
  capabilities: ArtifactCapability[];
  status: ArtifactStatus;
  trashed_by: ArtifactActor;
  trashed_at: string;
  /** When its purge began, the zero time for one no purge has begun on: such an artifact is in the trash and is never restored. */
  purge_begun_at: string;
  access_epoch: number;
  bytes_held: number;
  /** The audience, to the owner and editors only; absent below. */
  shares?: ArtifactShare[];
  created_by: ArtifactActor;
  updated_by: ArtifactActor;
  created_at: string;
  updated_at: string;
  /** The packed position of the last write to the artifact's row. */
  version: number;
}

/** A head as a reader is shown it (`artifactsapi.Artifact`). */
export interface ArtifactRow extends ArtifactHead {
  /** The reader's own role. */
  role: ArtifactRole;
  /** How many shares it carries, which a reader below editor is shown in place of the list. */
  share_count: number;
  /** Only the admin path admitted this read, and the engine recorded it. */
  elevated?: boolean;
  /** Its link on the company's address (`<api.external_url>/artifact/<label>`, ADR-0200): what Copy link copies. */
  link: string;
}

/** `artifact{id}`: one artifact as its page reads it (`artifactsapi.Detail`). */
export interface ArtifactDetail extends ArtifactRow {
  /** The reader may publish a new version: the artifacts app beside the role. */
  writer: boolean;
}

/** One row of a listing (`artifactsapi.ListItem`). */
export interface ArtifactListItem extends ArtifactRow {
  pinned?: boolean;
  /** When this reader last opened it; the zero instant for never. */
  opened_at: string;
  /** The folder it is filed in as this reader sees it (`Marketing/Q4/`); absent at the top level or in a folder the reader cannot see. */
  folder_path?: string;
}

/**
 * One child folder of a one-level listing (`artifactsdomain.CommonPrefix`), as
 * S3's ListObjectsV2 answers a common prefix.
 */
export interface ArtifactCommonPrefix {
  /** The folder's path with a trailing `/` (`Marketing/Q4/Campaigns/`): what to list next. */
  prefix: string;
  /** The folder's id: the address a create or a move files into, and a rename-proof link. */
  folder: string;
  name: string;
  visibility: ArtifactFolderVisibility;
  /** The artifacts directly in it this reader can see. */
  items: number;
  /** The folders directly in it this reader can see. */
  folders: number;
}

/**
 * `artifacts{prefix | folder, delimiter, max-keys, continuation-token, scope, kind, q, sort, status, pinned, work_item}`:
 * one page in S3's ListObjectsV2 terms. With `delimiter: "/"` the page is one
 * level (the prefix's artifacts and its child folders as `common_prefixes`);
 * without it, everything beneath the prefix. `folder` (an id) names the
 * folder in place of `prefix`, which the answer then echoes as the resolved
 * path: a path may name two folders a reader sees (a company "Drafts" and
 * their own private one, `422 folder_ambiguous`), and an id never does.
 */
export interface ArtifactListAnswer {
  /** The query's prefix, echoed; empty for the top level. */
  prefix: string;
  delimiter?: string;
  contents: ArtifactListItem[];
  /** A one-level page's child folders, A to Z, all on the first page. */
  common_prefixes?: ArtifactCommonPrefix[];
  /** What this page shows: contents and common prefixes together. */
  key_count: number;
  is_truncated: boolean;
  /** Send back as `continuation-token` for the next page. */
  next_continuation_token?: string;
  /** How many matched the estate's own filter; a row the authority table withheld is counted and not listed. */
  total: number;
  read_level: string;
  position: LogPosition;
  complete: boolean;
}

/** One folder (`artifactsdomain.Folder`). Shares are shown to its owner and managers only. */
export interface ArtifactFolder {
  id: string;
  /** The folder it sits in; absent for a top-level folder. */
  parent?: string;
  /** Its top-level folder, its own id for a top-level folder. */
  root: string;
  name: string;
  owner: string;
  owner_kind: string;
  /** 1 for a top-level folder. */
  depth: number;
  max_depth: number;
  visibility: ArtifactFolderVisibility;
  /** The top-level folder's owner, whom its visibility is decided on. */
  root_owner?: string;
  root_owner_kind?: string;
  /** Answered only to a reader whose `role` on the folder is `owner`. */
  shares?: ArtifactShare[];
  status: "live" | "removed";
  created_by: ArtifactActor;
  created_at: string;
  updated_by: ArtifactActor;
  updated_at: string;
  version: number;
}

/** One folder of a reader's tree, with what is directly in it that they can see (`artifactsdomain.FolderItem`). */
export interface ArtifactFolderItem extends ArtifactFolder {
  artifacts: number;
  folders: number;
  /**
   * What the reader may do with the folder, as the engine decided it:
   * `owner` renames, moves, removes and unfiles (the folder's owner, the
   * owner's lead, or an administrator), `contributor` files into it and makes
   * subfolders, `viewer` sees it only.
   */
  role: ArtifactFolderRole;
}

/** A reader's decided relation to one folder (`ArtifactFolderItem.role`). */
export type ArtifactFolderRole = "owner" | "contributor" | "viewer";

/** `artifact_folders{}` and `GET /artifact-folders`: every folder the reader can see (`artifactsdomain.FolderTree`). */
export interface ArtifactFoldersAnswer {
  /** Parents before children, siblings A to Z. */
  folders: ArtifactFolderItem[];
  /** The artifacts the reader can see that sit in no folder they can see ("Not in a folder"). */
  top_level: number;
  read_level: string;
  position: LogPosition;
  complete: boolean;
}

/** `POST /artifact-folders`: one folder, or a path created with its missing parents. */
export type ArtifactFolderCreateRequest =
  | { name: string; parent?: string; visibility?: "company" | "private" }
  | { path: string; parents: true; parent?: string; visibility?: "company" | "private" };

/** What a folder create answers (`artifactsdomain.FolderCreated`): the chain, parents first. */
export interface ArtifactFolderCreated {
  folders: ArtifactFolder[];
  /** How many of them this request made: 0 (answered `200`) when the whole path was already there. */
  created: number;
  op_id: string;
  outcome: string;
  position: LogPosition;
}

/** `PATCH /artifact-folders/{id}`: a rename or a move, one a request (a body naming both is refused). */
export interface ArtifactFolderPatchRequest {
  name?: string;
  /** The new parent's id; an empty string moves it to the top level. */
  parent?: string;
  /**
   * The reader saw and accepted that the move widens who sees the folder (a
   * private tree into a company one): without it such a move is refused
   * `409 folder_widens`.
   */
  confirm_widen?: boolean;
}

/** What `PATCH /artifact-folders/{id}` answers. */
export interface ArtifactFolderPatched {
  /** The folder as it is now, absent while the write is still pending here. */
  folder?: ArtifactFolder;
  op_id: string;
  outcome: string;
  position: LogPosition;
}

/** `PUT /artifacts/{id}/folder`: file one artifact; an empty string files it at the top level. */
export interface ArtifactMoveRequest {
  folder: string;
}

/** `POST /artifacts/folder-moves`: file up to `ARTIFACT_MOVE_MAX_ITEMS` artifacts, each decided alone. */
export interface ArtifactMovesRequest {
  items: { artifact: string; folder: string }[];
}

/** What `PUT /artifacts/{id}/folder` answers. */
export interface ArtifactMoved {
  artifact: string;
  /** The folder it is filed in now, `""` for the top level. */
  folder: string;
  op_id: string;
  outcome: string;
  position: LogPosition;
}

/** One item's outcome in `POST /artifacts/folder-moves`. */
export interface ArtifactMoveResult {
  artifact: string;
  /**
   * `moved`, or the refusal's code: `not_found`, `unauthorized`,
   * `folder_not_found`, `artifact_trashed`, `invalid` or `unavailable`.
   */
  outcome: string;
  /** What to do about a refusal, in a sentence. */
  message?: string;
}

/** What `POST /artifacts/folder-moves` answers. */
export interface ArtifactMovesAnswer {
  results: ArtifactMoveResult[];
}

/** A brand colour role's value: `#rrggbb`, lowercase. */
export type BrandColor = string;

/** One typeface of a brand (`brandformat.Face`): exactly one of `kit`, `stack`, or `family` with `files`. */
export interface BrandFace {
  kit?: string;
  stack?: string;
  family?: string;
  files?: { path: string; weight: number; style: "normal" | "italic" }[];
  licensed?: boolean;
}

/**
 * A kit's `brand.json` (`brandformat.Brand`). A DRAFT may lack its primary
 * logo and its primary colour (a publish requires only the name); an adoption
 * requires both.
 */
export interface BrandDocument {
  v: 1;
  name: string;
  tagline?: string;
  logos: { primary?: string; on_dark?: string; mark?: string };
  colors: {
    primary?: BrandColor;
    secondary?: BrandColor;
    text?: BrandColor;
    light_ground?: BrandColor;
    dark_ground?: BrandColor;
    primary_on_dark?: BrandColor;
  };
  type: { heading: BrandFace; body: BrandFace };
  voice: { summary?: string; write_like?: string[]; avoid?: string[] };
}

/** One file the adopted brand serves (`artifactsdomain.BrandFile`), read through `GET /brand/files/{hash}`. */
export interface BrandFileRef {
  /** `css`, `logo.primary`, `logo.on_dark`, `logo.mark`, `font.heading.<n>` or `font.body.<n>`. */
  slot: string;
  content_type: string;
  object: ArtifactObject;
}

/** `brand{}` and `GET /brand`: the company's adopted brand, or `{brand: null}`. */
export interface BrandAnswer {
  brand: {
    kit: string;
    kit_version: number;
    document: BrandDocument;
    css_sha: string;
    files: BrandFileRef[];
    adopted_by: ArtifactActor;
    adopted_at: string;
    /**
     * The newest version of the adopted kit, when it is newer than the
     * adopted one: the Brand page's draft notice. Answered only to a reader
     * who can see the kit or is an administrator.
     */
    newer_version?: number;
    /** Who published `newer_version`, answered with it. */
    newer_by?: ArtifactActor;
  } | null;
}

/** `POST /brand/adoptions`: adopt one version of a kit (an administrator, a person, a recent proof). */
export interface BrandAdoptRequest {
  kit: string;
  version: number;
}

/** The stored bytes behind one file (`objstore.Object`). */
export interface ArtifactObject {
  key?: string;
  hash: string;
  size: number;
}

/** What the linter derived for one HTML file (`artifacts.ScriptPolicy`). */
export interface ArtifactScriptPolicy {
  nonced: boolean;
  handler_hashes?: string[];
  unsafe_eval?: boolean;
  wasm_eval?: boolean;
}

/** One published file of a version (`artifacts.Entry`). */
export interface ArtifactEntry {
  path: string;
  content_type: string;
  object: ArtifactObject;
  carried?: boolean;
  script?: ArtifactScriptPolicy;
}

/** Every file of one version (`artifacts.Manifest`). */
export interface ArtifactManifest {
  /** The path served at the version's root; empty for a native sheet. */
  entry: string;
  files: ArtifactEntry[];
}

/** One retained version without its manifest (`artifactsdomain.VersionSummary`). */
export interface ArtifactVersionSummary {
  artifact: string;
  number: number;
  version_id: string;
  base: number;
  restored_from?: number;
  forced?: boolean;
  label?: string;
  entry?: string;
  contract?: string;
  /** What the version declares; empty, never absent, for none. */
  capabilities: ArtifactCapability[];
  files: number;
  bytes: number;
  author: ArtifactActor;
  created_at: string;
  position: number;
  /**
   * The adopted brand stylesheet's digest this version was published under,
   * which the artifact origin links at serve time. An HTML page's and a
   * design's only; absent where none was adopted, and on every other kind.
   */
  brand?: string;
}

/** `artifact_version{id, n}`: one version with its manifest. */
export interface ArtifactVersion extends ArtifactVersionSummary {
  manifest: ArtifactManifest;
}

/** `artifact_versions{id, cursor, limit}`: newest first. */
export interface ArtifactVersionsAnswer {
  versions: ArtifactVersionSummary[];
  after?: string;
}

/** One live file of an artifact's asset store (`artifactsdomain.Asset`). */
export interface ArtifactAsset {
  artifact: string;
  id: string;
  name: string;
  content_type: string;
  object: ArtifactObject;
  added_by: ArtifactActor;
  added_at: string;
  version: number;
}

/** `artifact_assets{id}`. */
export interface ArtifactAssetsAnswer {
  assets: ArtifactAsset[];
}

/** What one history row says beyond its op (`artifactsdomain.HistorySummary`). */
export interface ArtifactHistorySummary {
  files?: number;
  bytes?: number;
  pruned?: number[];
  forced?: boolean;
  restored_from?: number;
  label?: string;
  fields?: string[];
  audience?: string;
  role?: string;
  from?: string;
  to?: string;
  asset?: string;
  name?: string;
  paths?: string[];
  head?: number;
  limit?: number;
  usage?: number;
  key?: string;
  /** A move's folders by id, absent for the top level: never a folder's name. */
  from_folder?: string;
  to_folder?: string;
}

/** One row of an artifact's change record (`artifactsdomain.HistoryEntry`). */
export interface ArtifactHistoryEntry {
  position: number;
  op_id: string;
  /**
   * An [ArtifactHistoryOp]. Typed as text, because a newer engine may file a
   * row under an op this build has not met, which is still said in its own
   * words.
   */
  op: string;
  outcome: "applied" | "refused";
  reason?: string;
  number?: number;
  actor: ArtifactActor;
  elevated?: boolean;
  origin?: string;
  work_item?: string;
  at: string;
  summary: ArtifactHistorySummary;
}

/** `artifact_history{id, cursor, limit}`: newest first, shaped by the reader's role. */
export interface ArtifactHistoryAnswer {
  entries: ArtifactHistoryEntry[];
  after?: string;
}

/**
 * One row of the company trail (`artifactsdomain.TrailEntry`): a history row
 * of any artifact, with the artifact it is about and its title and owner now.
 */
export interface ArtifactTrailEntry extends ArtifactHistoryEntry {
  artifact: string;
  title: string;
  owner: string;
}

/**
 * `artifact_trail{op, cursor, limit}`: every artifact's history across the
 * company, newest first in the log's order; an administrator's question
 * (`audit.read`).
 */
export interface ArtifactTrailAnswer {
  entries: ArtifactTrailEntry[];
  after?: string;
  position: LogPosition;
  complete: boolean;
}

/** `artifact_seen_by{id}`: who has opened it, or `shown: false` where the company withholds it. */
export interface ArtifactSeenByAnswer {
  shown: boolean;
  reads: { seat: string; opened_at: string }[];
}

/** What a comment thread points at (`commentanchor.Kind`). */
export type ArtifactCommentAnchorKind = "version" | "html" | "slides" | "design";

/** Where a thread points (`commentanchor.Anchor`): keyed by `kind`, each with its own fields. */
export interface ArtifactCommentAnchor {
  kind: ArtifactCommentAnchorKind;
  /** html: the page's path in the version. */
  page?: string;
  /** html: a name the page declares. */
  name?: string;
  /** html: a point as fractions (0..1) of the page document, where no name is. */
  point?: { x: number; y: number };
  /** slides: the slide's id, the element's path of child indexes ("0/2/1"), its tag and first 200 characters. */
  slide?: string;
  path?: string;
  tag?: string;
  text?: string;
  /** design: the artboard's file, and a point in its own pixels (0 is left out on the wire). */
  board?: string;
  x?: number;
  y?: number;
}

/** Where a thread is on the version asked: as made, moved, gone (outdated), or made later. */
export type ArtifactCommentPlacement = "here" | "moved" | "outdated" | "later";

/** One remark of a thread. A removed remark keeps its place and author; its words are gone. */
export interface ArtifactCommentRemark {
  id: string;
  author: string;
  author_kind: string;
  /** Markdown, as its author wrote it. */
  body: string;
  mentions?: string[];
  reply_to?: string;
  created_at: string;
  edited_at?: string;
  removed?: boolean;
}

/** One thread, placed on the version asked. */
export interface ArtifactCommentThread {
  id: string;
  /** The version it was made on. */
  version: number;
  anchor: ArtifactCommentAnchor;
  /** Where it points, in words, as the engine says it to people and agents alike. */
  label: string;
  placement: ArtifactCommentPlacement;
  /** The anchor as found on the version asked; absent when outdated. */
  place?: ArtifactCommentAnchor;
  /** The anchored part's words as the commenter saw them. */
  quote?: string;
  /** A picture of the part as the commenter saw it, as a data URL. */
  crop?: string;
  status: "open" | "resolved";
  resolved_by?: string;
  resolved_by_kind?: string;
  resolved_at?: string;
  /** The version that addressed it. */
  resolved_version?: number;
  created_by: string;
  created_by_kind: string;
  created_at: string;
  updated_at: string;
  remarks: ArtifactCommentRemark[];
  /** The thread began on the page before: these are the rest of its remarks. */
  continued: boolean;
  /** The next page carries more of this thread's remarks. */
  remarks_cut: boolean;
}

/** `artifact_comments{id, version, cursor}`: a page of the threads, placed on the version asked;
 *  `next` asks for the page after. `open` counts open threads still placed, `outdated` open ones
 *  whose part is gone, `resolved` every resolved one, each thread on the page it begins on. */
export interface ArtifactCommentsAnswer {
  artifact: string;
  version: number;
  head: number;
  counts: { open: number; resolved: number; outdated: number };
  /** The reader may comment: commenter or above, on a live artifact. */
  can_comment: boolean;
  role: ArtifactRole;
  threads: ArtifactCommentThread[];
  next?: string;
}

/** One share and the seats a unit share reaches today (`artifactsapi.ShareAccess`). */
export interface ArtifactShareAccess extends ArtifactShare {
  members?: string[];
  /**
   * The share reaches nobody: a login named as a seat, which a build before the
   * grant rule wrote. Listed so its owner removes it; never offered a role.
   */
  invalid?: boolean;
}

/** `artifact_access{id}`: the share dialog's list (`artifactsapi.Access`). */
export interface ArtifactAccessAnswer {
  owner: string;
  owner_kind: string;
  role: ArtifactRole;
  /** To the owner and editors; absent below. */
  shares?: ArtifactShareAccess[];
  /** The seats that lead an agent owner, each holding owner on its artifacts. */
  leads?: string[];
  share_count: number;
}

/** The plan quotas in force (`artifacts.Limits`). */
export interface ArtifactLimits {
  company_bytes: number;
  artifacts: number;
  data_bytes: number;
  data_store_bytes: number;
  pending_bytes: number;
}

/** `artifact_usage`: the company's artifacts against its quota. */
export interface ArtifactUsageAnswer {
  usage: {
    artifacts: number;
    bytes: number;
    versions: number;
    assets: number;
    position: LogPosition;
    complete: boolean;
  };
  limits: ArtifactLimits;
}

/** `POST /artifacts/{id}/tickets`: what the viewer embeds (`artifacts.Frame`). */
export interface ArtifactFrame {
  frame_url: string;
  origin: string;
  version: number;
  expires_at: string;
  sandbox: string;
  allow: string;
  mode: OriginMode;
  nonce: string;
  /** The page the frame opens: the entry of a page, one artboard of a design. */
  document: string;
  /**
   * What the frame's ticket grants, in the canonical order, `[]` for none:
   * what the page's runtime is told as it loads, and so the one list its host
   * may tell it at the handshake.
   */
  capabilities: ArtifactCapability[];
}

/** How one declared file's bytes reach the store (`artifacts.Transfer`). */
export interface ArtifactTransfer {
  path: string;
  method: string;
  url: string;
  headers?: Record<string, string>;
  /** Straight to the bucket; false for a put through the engine, the dashboard's only kind. */
  direct: boolean;
}

/** `POST /artifacts/{id}/uploads` (`artifacts.UploadIntent`). */
export interface ArtifactUploadIntent {
  upload: string;
  expires_at: string;
  carried?: string[];
  transfers?: ArtifactTransfer[];
}

/**
 * One thing the publish linter found in a page (`lint.Finding`): a refusal
 * that refuses the publish, or a warning it lands with. `line` is 0 where the
 * finding is about the version rather than one line of it.
 */
export interface ArtifactLintFinding {
  path: string;
  line?: number;
  code: string;
  message: string;
}

/** `POST /artifacts/checks` (`artifactupload.CheckReport`): what a publish of the files would say. */
export interface ArtifactCheckAnswer {
  refusals: ArtifactLintFinding[];
  warnings: ArtifactLintFinding[];
}

/** One tab of a doc, with its Markdown (`docindex.Tab`). */
export interface DocTab {
  path: string;
  title: string;
  text: string;
}

/** A version's doc, tab by tab (`docindex.Doc`). */
export interface ArtifactDoc {
  /** Whether the version opens on a `doc.json` index rather than one Markdown file. */
  indexed: boolean;
  tabs: DocTab[];
}

/** `GET /artifacts/{id}/versions/{n}/doc` (`artifactsapi.DocAnswer`). */
export interface ArtifactDocAnswer {
  artifact: string;
  version: number;
  doc: ArtifactDoc;
}

/** `GET /artifacts/{id}/versions/{n}/source`: a version's entry as text (`artifactsapi.Source`). */
export interface ArtifactSource {
  artifact: string;
  kind: ArtifactKind;
  version: number;
  path: string;
  content_type: string;
  size: number;
  text: string;
}

/** One declaration of a slide's canonical style (`slideformat.Decl`). */
export interface SlideDecl {
  p: string;
  v: string;
}

/** One element, or one run of text, of a slide (`slideformat.Node`): an element has a tag, a run of text has text alone. */
export interface SlideNode {
  tag?: string;
  text?: string;
  attrs?: Record<string, string>;
  style?: SlideDecl[];
  children?: SlideNode[];
}

/** One slide of a deck, read (`slideformat.Slide`). */
export interface DeckSlide {
  id: string;
  path: string;
  title: string;
  hidden?: boolean;
  transition?: string;
  notes?: string;
  /** The `<section>`, its notes taken out. */
  root: SlideNode;
}

/** One run of a deck's outline (`slideformat.Section`). */
export interface DeckSection {
  description: string;
  start: string;
}

/** One typeface a deck loads from a font file of its version (`slideformat.Face`). */
export interface DeckFace {
  family: string;
  src: string;
}

/** A version's deck as the dashboard draws it (`slideformat.Deck`). */
export interface ArtifactDeck {
  title: string;
  /** The theme the deck began in (`deck.json`'s `theme`), absent for a deck that names none. */
  theme?: string;
  cover: string;
  sections: DeckSection[] | null;
  faces: DeckFace[] | null;
  slides: DeckSlide[] | null;
}

/** One slide a starter deck opens with: a layout and its title (`slideformat.PlanSlide`). */
export interface DeckPlanSlide {
  layout: string;
  /** Absent is the layout's own heading; a cover's is the deck's title. */
  title?: string;
}

/** What a starter deck is composed from (`slideformat.Plan`), sent as a create's `deck`. */
export interface DeckPlan {
  theme?: string;
  slides?: DeckPlanSlide[];
}

/** One layout a starter deck can hold (`slideformat.Layout`). */
export interface DeckLayout {
  id: string;
  name: string;
  description: string;
  /** The title a slide of this layout opens with when its plan names none. */
  heading: string;
}

/** One theme a deck can begin in, drawn as a deck of every layout once (`artifactsapi.SlidesStarterTheme`). */
export interface DeckTheme {
  id: string;
  name: string;
  tag: string;
  sample: ArtifactDeck;
  /**
   * The brand theme's cover logo (`artifactsapi.SampleLogo`): the path its
   * sample names and the adopted brand's file slot (`logo.primary`) it is
   * drawn from, since a sample holds no bytes. Absent for every other theme.
   */
  logo?: { path: string; slot: string };
}

/** `GET /artifacts/starters/slides` (`artifactsapi.SlidesStartersAnswer`). */
export interface SlidesStartersAnswer {
  themes: DeckTheme[];
  layouts: DeckLayout[];
  default: DeckPlan;
}

/** `GET /artifacts/{id}/versions/{n}/deck` (`artifactsapi.DeckAnswer`). */
export interface ArtifactDeckAnswer {
  artifact: string;
  version: number;
  deck: ArtifactDeck;
}

/** One slide of a deck's outline (`slideformat.OutlineSlide`). */
export interface DeckOutlineSlide {
  id: string;
  path: string;
  title: string;
  hidden?: boolean;
  notes?: boolean;
}

/** `GET /artifacts/{id}/versions/{n}/outline` (`artifactsapi.OutlineAnswer`). */
export interface ArtifactOutline {
  artifact: string;
  kind: ArtifactKind;
  version: number;
  slides?: {
    title: string;
    count: number;
    cover: string;
    sections: DeckSection[] | null;
    slides: DeckOutlineSlide[] | null;
    cover_slide: DeckSlide;
  };
  /** A doc's tabs and the first tab's opening (`docindex.Outline`). */
  doc?: {
    tabs: { path: string; title: string; bytes: number }[];
    cover: { tab: string; markdown: string };
  };
  design?: DesignOutline;
  /** A board's outline: its widgets and its first stats, never a value (D64). */
  dashboard?: DashboardOutline;
  /** A brand kit's outline: its `brand.json`, read (`brandformat.Brand`). */
  brand?: { document: BrandDocument };
}

// ---- dashboards (`internal/artifacts/dashspec`, `internal/api/datasetsapi`) ----

export type DashboardWidgetType = (typeof DASHBOARD_WIDGET_TYPES)[number];
export type DashboardSourceKind = (typeof DASHBOARD_SOURCE_KINDS)[number];
export type DashboardRefreshMode = (typeof DASHBOARD_REFRESH_MODES)[number];
export type DashboardDatasetStatus = (typeof DASHBOARD_DATASET_STATUSES)[number];
export type DashboardAgg = (typeof DASHBOARD_AGGS)[number];
export type DashboardNumberFormat = (typeof DASHBOARD_NUMBER_FORMATS)[number];
export type DashboardColumnType = (typeof DASHBOARD_COLUMN_TYPES)[number];
export type DashboardColumnWords = (typeof DASHBOARD_COLUMN_WORDS)[number];

/** One column of a dataset (`dashspec.Column`). */
export interface DashboardColumn {
  key: string;
  type: DashboardColumnType;
  label?: string;
  /** The vocabulary the column's ids are drawn in, if any. */
  words?: DashboardColumnWords;
}

/** A value of a row: text, a number, a boolean, a date as its canonical text, or none. */
export type DashboardValue = string | number | boolean | null;

/** One row of a dataset, keyed by column. */
export type DashboardRow = Record<string, DashboardValue>;

/** A dataset's rows as one viewer may read them (`dashspec.Table`). */
export interface DashboardTable {
  columns: DashboardColumn[];
  key?: string;
  rows: DashboardRow[];
  truncated?: boolean;
}

/** A filter the board offers (`dashspec.Param`). */
export interface DashboardParam {
  key: string;
  label: string;
  options: { value: string; label: string }[];
  default: string;
}

/** An engine argument: a literal in its text form, or a filter it is bound to. */
export type DashboardArg = string | number | boolean | { param: string };

/** One calculation step (`dashspec.Step`), flat as written. */
export interface DashboardStep {
  op: "filter" | "group" | "compute" | "join" | "sort" | "limit" | "select";
  where?: { column: string; cmp: string; value?: DashboardArg }[];
  by?: string[];
  aggregates?: { column: string; agg: DashboardAgg; of?: string }[];
  column?: string;
  fn?: string;
  left?: string | number;
  right?: string | number;
  with?: string;
  on?: string;
  columns?: string[];
  order?: { column: string; desc?: boolean }[];
  count?: number;
}

/** One dataset of a board as the spec declares it (`dashspec.Dataset`). */
export interface DashboardDataset {
  id: string;
  title: string;
  source: DashboardSourceKind;
  store?: { collection: string };
  file?: { path: string };
  engine?: { name: string; params?: Record<string, DashboardArg> };
  calc?: { from: string; steps: DashboardStep[] };
  columns?: DashboardColumn[];
  key?: string;
  refresh?: { every_seconds: number };
}

/** One widget of a board (`dashspec.Widget`), flat as written. */
export interface DashboardWidget {
  id: string;
  type: DashboardWidgetType;
  title?: string;
  dataset?: string;
  w: number;
  h?: number;
  value?: string;
  agg?: DashboardAgg;
  format?: DashboardNumberFormat;
  unit?: string;
  max?: number;
  max_field?: string;
  x?: string;
  y?: string[];
  by?: string;
  label?: string;
  limit?: number;
  columns?: string[];
  text?: string;
  tone?: string;
  children?: DashboardWidget[];
}

/** A board's spec (`dashspec.Spec`). */
export interface DashboardSpec {
  v: number;
  title?: string;
  params?: DashboardParam[];
  datasets: DashboardDataset[];
  widgets: DashboardWidget[];
}

/** How a dataset is kept current (`dashspec.Freshness`). */
export interface DashboardFreshness {
  mode: DashboardRefreshMode;
  collection?: string;
  signal?: "agents" | "tokens";
  every_seconds?: number;
  inputs?: string[];
}

/** One parameter of an engine source (`dashspec.SourceParam`). */
export interface DashboardSourceParam {
  key: string;
  type: "text" | "number" | "enum";
  summary: string;
  enum?: string[];
  min?: number;
  max?: number;
  max_bytes?: number;
  default?: string;
}

/** One entry of the engine source catalogue (`dashspec.EngineSource`). */
export interface DashboardEngineSource {
  name: string;
  domain: string;
  summary: string;
  access: string;
  params: DashboardSourceParam[];
  columns: DashboardColumn[];
  key: string;
  signal?: "agents" | "tokens";
  /** The source reads a span of time (spend over company days). */
  windowed?: boolean;
  max_rows: number;
}

/** One dataset as the Sources rail describes it (`artifactsapi.BoardDataset`). */
export interface DashboardBoardDataset {
  id: string;
  title: string;
  source: DashboardSourceKind;
  shape: { columns: DashboardColumn[]; key?: string };
  freshness: DashboardFreshness;
  engine?: DashboardEngineSource;
}

/** A board's outline (`dashspec.Outline`). */
export interface DashboardOutline {
  title?: string;
  widgets: {
    id: string;
    type: DashboardWidgetType;
    title?: string;
    w: number;
    dataset?: string;
    group?: string;
  }[];
  stats: { widget: string; label: string; dataset: string; dataset_title: string }[];
  datasets: { id: string; title: string; source: DashboardSourceKind }[];
}

/** A version's board (`GET …/versions/{n}/dashboard`, `artifactsapi.BoardAnswer`). */
export interface DashboardBoardAnswer {
  artifact: string;
  version: number;
  board: DashboardSpec;
  datasets: DashboardBoardDataset[];
  outline: DashboardOutline;
}

/** What one read of a dataset or a source answered (`datasetsapi.Reading`). */
export interface DashboardReading {
  status: DashboardDatasetStatus;
  as_of?: string;
  table?: DashboardTable;
  refusal?: { dataset: string; reason: string; grants?: string[] };
  detail?: string;
}

/** One dataset as its viewer may read it (`GET …/sources/{dataset}`, `datasetsapi.Answer`). */
export interface DashboardDatasetAnswer extends DashboardReading {
  artifact: string;
  version: number;
  dataset: string;
}

/** One engine source read directly, before any board exists (`GET /artifacts/sources/preview/{name}`, `datasetsapi.Preview`). */
export interface DashboardSourcePreview extends DashboardReading {
  source: string;
}

/** The engine source catalogue (`GET /artifacts/sources`). */
export interface DashboardCatalogueAnswer {
  sources: DashboardEngineSource[];
}

/** A rectangle of a design's canvas, in canvas pixels (`canvasformat.Rect`). */
export interface DesignRect {
  x: number;
  y: number;
  w: number;
  h: number;
}

/** One board of a design's outline (`canvasformat.OutlineBoard`). */
export interface DesignOutlineBoard extends DesignRect {
  path: string;
  title?: string;
}

/** A design's outline (`canvasformat.Outline`): its boards' frames, for a cover. */
export interface DesignOutline {
  title?: string;
  count: number;
  cover: string;
  bounds: DesignRect;
  boards: DesignOutlineBoard[];
  notes: number;
}

/** A create's or a publish's answer (`artifactsapi.publishedAnswer`). */
export interface ArtifactPublished {
  artifact: string;
  label: string;
  number: number;
  version_id: string;
  warnings?: ArtifactLintFinding[];
  /** The version's files by where their bytes came from (`artifactupload.FileCounts`). */
  files?: { stored: number; carried: number };
  op_id: string;
  outcome: "applied" | "pending" | "unknown";
  position: LogPosition;
}

/** One choice of a select, multiselect or status column (`artifacts.Option`). */
export interface DataOption {
  id: string;
  label: string;
  color?: string;
  category?: string;
  archived?: boolean;
}

/** One declared field of a collection (`artifacts.Column`). */
export interface DataColumn {
  key: string;
  type: ColumnType;
  label?: string;
  required?: boolean;
  primary?: boolean;
  hidden?: boolean;
  min?: number;
  max?: number;
  max_length?: number;
  max_items?: number;
  options?: DataOption[];
  default?: unknown;
  write?: ArtifactRole;
  when?: FieldCondition;
  assigned_field?: string;
  mode?: "append";
  immutable?: boolean;
  humans_only?: boolean;
}

/** One named set of documents with its rules (`artifacts.Collection`). */
export interface DataCollection {
  name: string;
  title?: string;
  preset?: CollectionPreset;
  read: ReadRule;
  create: ArtifactRole;
  delete: ArtifactRole;
  max_rows?: number;
  max_rows_per_principal?: number;
  once_per_principal?: boolean;
  /** Absent for a schemaless collection under the closed default. */
  columns?: DataColumn[];
  indexed?: string[];
}

/** A store's catalogue row (`artifactdata.StoreInfo`). */
export interface DataStoreInfo {
  artifact: string;
  docs: number;
  /** `doc_bytes` plus `history_bytes`: what the store's rows cost on every data node. */
  footprint: number;
  doc_bytes: number;
  history_bytes: number;
  body_bytes: number;
  field_entries: number;
  writes: number;
  digest: string;
  history_floor: number;
  tombstones_floor: number;
  version: number;
}

/** `artifact_data_schema{id}`: the collections the reader may see, the store, and the reader's role. */
export interface DataSchemaAnswer {
  collections: DataCollection[];
  store: DataStoreInfo;
  role: ArtifactRole;
}

/** One document (`artifactdata.Doc`). */
export interface DataDoc {
  collection: string;
  id: string;
  /** Canonical JSON of the fields, a column's default filled where absent; absent on a tombstone. */
  fields?: Record<string, unknown>;
  deleted?: boolean;
  /** The document's version: the `if_version` a guarded write names. */
  version: number;
  created_by: ArtifactActor;
  created_at: string;
  updated_by: ArtifactActor;
  updated_at: string;
  defaulted?: string[];
  /** Stored fields the schema no longer admits, shown as a warning. */
  invalid?: string[];
}

/** `artifact_data{id, collection, since, cursor, limit}` and `artifact_data_query`: a page of documents. */
export interface DataDocPage {
  docs: DataDoc[];
  after?: string;
  /** The `since` asked is below what the store still accounts for: read the collection whole. */
  resync?: boolean;
  /**
   * The next catch-up's `since`, adopted once the read's LAST page is in: a
   * whole read's pages answer the version its first page saw, and a catch-up's
   * the version every change at or below which it has returned.
   */
  through: number;
  position: LogPosition;
  complete: boolean;
}

/** One field's change in a history row (`artifactdata.FieldChange`). */
export interface DataFieldChange {
  f: string;
  b?: unknown;
  a?: unknown;
  bh?: string;
  ah?: string;
}

/** One document's change in a history row (`artifactdata.Change`). */
export interface DataChange {
  c: string;
  d?: string;
  /** `create`, `update`, `delete`, `migrate`, `conflict` or `schema`. */
  op: string;
  /** The row's creator at this change: a row deleted and created again by somebody else changes hands. */
  cb?: string;
  bv?: number;
  av?: number;
  f?: DataFieldChange[];
}

/** One row of a store's history (`artifactdata.HistoryEntry`). */
export interface DataHistoryEntry {
  seq: number;
  op_id: string;
  /** `write`, `undo`, `configure` or `purge`. */
  op: string;
  verdict: DataVerdict;
  reason?: string;
  actor: ArtifactActor;
  origin?: string;
  work_item?: string;
  elevated?: boolean;
  client_id?: string;
  at: string;
  changes: DataChange[];
  undoable?: boolean;
  undoes?: number;
  digest: string;
}

/** `artifact_data_history{id, collection, doc, field, actor, cursor, limit}`. */
export interface DataHistoryAnswer {
  entries: DataHistoryEntry[];
  after?: string;
  /** The oldest position the hot history still holds. */
  floor: number;
  position: LogPosition;
  complete: boolean;
}

/** One of the reader's per-viewer state keys (`artifactdata.StateEntry`). */
export interface DataStateEntry {
  key: string;
  value: unknown;
  version: number;
}

/** `artifact_data_state{id}`. */
export interface DataStateAnswer {
  state: DataStateEntry[];
}

/** `artifact_data_usage`: the company's datastore footprint against its quota. */
export interface DataUsageAnswer {
  usage: {
    stores: number;
    docs: number;
    footprint: number;
    position: LogPosition;
    complete: boolean;
  };
  data_bytes: number;
  data_store_bytes: number;
}

/** One op of a datastore write (`artifacts.DataOp`). */
export interface DataOp {
  op: DataOpKind;
  collection: string;
  doc: string;
  if_version?: number;
  fields?: Record<string, unknown>;
  field?: string;
  value?: unknown;
}

/** A datastore write's answer, success or the applier's refusal (`artifactdataapi.answer`). */
export interface DataWriteAnswer {
  op_id: string;
  position?: LogPosition;
  /** How the write ended: the applier's verdict, or `pending` while the node that took it has not applied it. */
  verdict: DataVerdict | "pending";
  /** The write's place in the store's history: what an undo names. */
  seq?: number;
  detail?: string;
  /** The current documents, on a `conflict`. */
  conflict?: DataDoc[];
}

/**
 * Where in a room a member is looking (`presence.Focus`). An artifact's room
 * names a version, a region, a record or a field; a chat room names the
 * thread a member is typing under, or an agent will answer in.
 */
export interface PresenceFocus {
  version?: number;
  region?: string;
  collection?: string;
  doc?: string;
  field?: string;
  thread?: string;
}

/** One open viewer of one room, an artifact's or a chat room's (`presence.Member`). */
export interface RoomMember {
  session: string;
  /** The seat handle, which the dashboard resolves to a name, or the login of one acting under no seat. */
  seat: string;
  kind: string;
  activity: PresenceActivity;
  focus: PresenceFocus;
  at: string;
  /** For an agent, the run of the turn that last put it in the room. */
  turn?: string;
  /** For an agent at work in a chat room, the line shown beside its name; empty for the bare indicator. */
  status?: string;
  /** For an agent, that `status` is about a person's message waiting behind
   *  what the agent is already doing rather than work under way: the room
   *  draws the indicator still. Never set for a person. */
  queued?: boolean;
}

/** Who is in one room (`presence.Roster`). */
export interface RoomRoster {
  members: RoomMember[] | null;
  counts?: { human: number; agent: number };
  truncated?: boolean;
}

/** An `artifact_join`'s answer (`stream.ArtifactJoined`). */
export interface ArtifactJoined {
  artifact: string;
  session: string;
  role: ArtifactRole;
  roster: RoomRoster;
  through: number;
  resync: boolean;
}

/** What an `artifact_changed` push says moved (`artifactsdomain.MoveKinds`). `folder` is a refiling
 *  (a folder's removal pushes nothing per artifact); `comment` is any write on a thread. */
export type ArtifactChangedWhat =
  | "version"
  | "meta"
  | "share"
  | "asset"
  | "trash"
  | "restore"
  | "purge"
  | "transfer"
  | "folder"
  | "comment"
  | "reset";

/** An `artifact_changed` push (`stream.ArtifactChange`): a hint, never content. */
export interface ArtifactChangedPush {
  artifact: string;
  what: ArtifactChangedWhat;
  head?: number;
  position: LogPosition;
}

/** One changed document, inline in an `artifact_data` push (`artifactdata.DocDelta`). */
export interface DataDocDelta {
  collection: string;
  doc: string;
  version: number;
  deleted?: boolean;
  body?: Record<string, unknown>;
  read: ReadRule;
  created_by: string;
  updated_by: ArtifactActor;
  updated_at: string;
}

/** An `artifact_data` push, as this reader may see it (`stream.ArtifactData`). */
export interface ArtifactDataPush {
  artifact: string;
  deltas?: DataDocDelta[];
  /** The changed documents named and not carried, with `reread`. */
  keys?: { collection: string; doc: string; version: number; deleted?: boolean }[];
  reread?: boolean;
  schema?: boolean;
  resync?: boolean;
  gone?: boolean;
  through?: number;
}

/** An `artifact_presence` push (`stream.ArtifactPresence`). */
export interface ArtifactPresencePush {
  artifact: string;
  upsert: RoomMember[] | null;
  leave: string[] | null;
  counts?: { human: number; agent: number };
  truncated: boolean;
}

export interface QueryMap {
  viewer: Viewer;
  references: ReferencesAnswer;
  work_inbox: WorkInboxAnswer;
  inbox: InboxAnswer;
  agent: AgentAnswer;
  live_call: LiveCallAnswer;
  events: EventsPage;
  event_series: EventSeries;
  event: EventRecord & { coverage: Coverage; emails_withheld?: string };
  trace: TraceAnswer;
  turn: TurnAnswer;
  turns: TurnsAnswer;
  phases: PhasesPage;
  tokens: Rollup;
  token_series: TokenSeries;
  seat_activity: SeatActivityAnswer;
  fleet: FleetAnswer;
  fleet_broker: FleetBrokerAnswer;
  machine_histories: MachineHistoriesAnswer;
  machine_history: MachineHistoryAnswer;
  issue_reports: IssueReportsAnswer;
  engine_errors: EngineErrorsAnswer;
  changes: ChangesAnswer;
  go_live_review: GoLiveReviewAnswer;
  turn_outcomes: TurnOutcomesAnswer;
  diagnostics_insights: InsightsAnswer;
  advisor: AdvisorAnswer;
  advisor_analysis: AdvisorAnalysisAnswer;
  advisor_findings: AdvisorFindingList;
  advisor_finding: AdvisorFindingDetail;
  advisor_finding_steps: AdvisorSteps;
  advisor_run: AdvisorRunSummary;
  advisor_notices: AdvisorNoticesAnswer;
  advisor_reports: AdvisorReportList;
  advisor_report: AdvisorReport;
  advisor_snapshot: AdvisorSnapshot;
  advisor_access: AccessFixAnswer;
  /** The administrator's reading, or a member's: narrow on `reading`. */
  mcp_servers_status: McpServersStatusAnswer | McpMemberServersStatusAnswer;
  backups: BackupsAnswer;
  budgets: BudgetsAnswer;
  /** How agents' email stands. */
  email_status: EmailStatusAnswer;
  /** What an agent got and sent by email, the newest first, and one of them with its text. */
  email_messages: EmailsAnswer;
  email_message: EmailMessageAnswer;
  schedules: SchedulesAnswer;
  schedule_runs: ScheduleRunsAnswer;
  integrations: IntegrationsAnswer;
  link_hosts: LinkHostsAnswer;
  /** What whatever runs the engine tells every member, open ones only. */
  operator_notices: OperatorNoticesAnswer;
  executors: { runs: ExecutorRow[]; emails_withheld?: string };
  executor_tail: ExecutorTailAnswer;
  /** What state a launch's browser is in, with no word of the page — decided
   *  as a watch of it is, so its leads' and an admin's alone. */
  executor_browser: ExecutorBrowserAnswer;
  /** A seat's executor sessions, a page at a time — its trail, as the run's
   *  live output is. */
  executor_sessions: ExecutorSessionsAnswer;
  /** One turn's session and a page of its transcript. */
  executor_session: ExecutorSessionAnswer;
  /** One turn's session and its plans and task lists. */
  executor_session_plans: ExecutorSessionPlansAnswer;
  /** The files a seat's harnesses keep in its home, a page of harnesses at a
   *  time, no contents — its trail, as its sessions are. */
  seat_harness_memory: HarnessMemoryAnswer;
  /** One harness file's text, part by part with the turn that wrote each. */
  seat_harness_file: HarnessFileAnswer;
  /** A seat's pending follow-ups — its trail, since each task is its
   *  model's words. */
  seat_followups: FollowUpsAnswer;
  /** Every seat's pending follow-ups working for the reader, in one read — a
   *  person's own, whichever seat's trail they may not read. */
  followups_for_me: FollowUpsForMeAnswer;
  retention: RetentionReport;
  sign_in_policy: SignInPolicyAnswer;
  limits: LimitsAnswer;
  /** The settings that are not numbers, as the engine applies them: an administrator's. */
  settings: SettingsAnswer;
  /** The rules delegates decide by, and what they decided: an administrator's
   *  and the people a rule escalates to (ADR-0125). */
  delegated_decisions: DelegatedDecisionsAnswer;
  /** What a rule can name from the company's code host: its repositories, one's
   *  branches and the checks on a branch's newest commit (an administrator's). */
  delegated_repositories: DelegatedRepositoriesAnswer;
  delegated_branches: DelegatedBranchesAnswer;
  delegated_checks: DelegatedChecksAnswer;
  /** The company's atlas (ADR-0126), each read as its asker on the atlas
   *  app: a page of its entries, the map, one entry, a trace from one, and
   *  the counts a filter menu offers. */
  atlas_entries: AtlasEntriesAnswer;
  atlas_map: AtlasMapAnswer;
  atlas_entry: AtlasEntryAnswer;
  atlas_trace: AtlasTraceAnswer;
  atlas_facets: AtlasFacetsAnswer;
  atlas_log: AtlasLogAnswer;
  atlas_activity: AtlasActivityAnswer;
  /** What waits for a person in the atlas, computed on the read. */
  atlas_review: AtlasReviewAnswer;
  /** Each source the atlas reads for the company, and the ask waiting on it. */
  atlas_sources: AtlasSourcesAnswer;
  /** The work that touches the atlas, each read as its asker on both apps:
   *  how many open tasks name each entry, the tasks naming one entry, and
   *  the entries a task's links name. */
  atlas_work: AtlasWorkAnswer;
  atlas_entry_work: AtlasEntryWorkAnswer<WorkSummary>;
  atlas_named: AtlasNamedAnswer;
  work_items: WorkItemsAnswer;
  work_item: WorkItemDetail;
  work_comments: WorkCommentsAnswer;
  work_item_turns: WorkItemTurnsAnswer;
  work_views: WorkViewsAnswer;
  work_files: WorkFilesAnswer;
  /** Every saved view a viewer can see, across every container. */
  work_saved_views: WorkViewsAnswer;
  work_projects: WorkProjectsAnswer;
  work_project: WorkProjectDetail;
  work_workload: WorkloadAnswer;
  work_activity: WorkActivityAnswer;
  work_my_work: WorkMyWork;
  work_catalogue: WorkCatalogueAnswer;
  work_person: WorkPersonState;
  work_search: WorkSearchAnswer;
  work_routing: WorkRoutingAnswer;
  work_flow: WorkFlowAnswer;
  company_feed: CompanyFeedAnswer;
  decisions: DecisionsAnswer;
  /** The reader's Home board as the engine keeps it under their seat. */
  home_board: HomeBoardAnswer;
  /** How Ask Crewlet writes to the reader: the company's layer and their own. */
  assistant_instructions: AssistantInstructionsAnswer;
  /** The agents' growth acts, newest first (`internal/accessdomain`), an administrator's read. */
  growth_changes: GrowthChangesAnswer;
  answered_decisions: AnsweredDecisionsAnswer;
  /* THE CHAT FAMILY IS THE CHATLET APP'S, ALL OF IT, and asked for the seat the
     caller acts as and nobody else: none of these takes a handle — there is
     nowhere to write one. A caller without the app is refused `unauthorized`
     naming it; a credential acting as no seat (a deployment's own token, a
     service account bound to nobody) is refused `unauthorized` naming no
     grant, since no grant would cure it — a binding in the identity
     directory (`crewlet iam bind`) would. */
  chat_channels: ChatChannelsAnswer;
  chat_channel: ChatChannelDetail;
  chat_messages: ChatMessagesAnswer;
  chat_reach: ChatDraft;
  /* A THREAD IS ITS OWN QUESTION, not a filter on the room: it is opened
     beside the transcript and paged in the opposite direction, because a
     conversation is read forwards. */
  chat_thread: ChatThreadAnswer;
  /* THE READER'S OWN VIEWS, each answered for the seat the caller acts as:
     what waits for them, the threads they follow, what they saved, what they
     sent, and a room's shared links. */
  chat_activity: ChatActivityAnswer;
  chat_threads: ChatThreadsAnswer;
  chat_saved: ChatSavedAnswer;
  chat_sent: ChatSentAnswer;
  chat_links: ChatLinksAnswer;
  chat_message: ChatMessageAnswer;
  chat_unfurls: ChatUnfurlsAnswer;
  /* EVERY ROOM THE CALLER MAY READ, BY NAME, joined or not: what a room
     written in prose is told from a colour or an issue's number by. */
  chat_room_names: ChatRoomNamesAnswer;
  chat_rooms: ChatRoomsAnswer;
  /* REGISTERED ONLY WHERE THE INDEX EXISTS, so a node with rooms and no index
     answers `unknown_query` rather than a ranking that finds nothing. */
  chat_search: ChatSearchAnswer;
  pages: PagesAnswer;
  page: PageDetail;
  /* `skills` NAMES THE SPACE TOOL SKILLS ARE WRITTEN IN, absent on a company
     that turned tool skills off: Agent skills points at it when it holds none. */
  containers: { containers: PageContainer[]; skills?: string };
  page_activity: PageActivityAnswer;
  page_reads: PageReadsAnswer;
  page_revision: PageRevisionBody;
  meets: MeetsAnswer;
  meet: MeetAnswer;
  knowledge: KnowledgeAnswer;
  colleague: ColleagueAnswer;
  config: CompanyDocument | null;
  config_audit: RevisionMeta[];
  config_diff: ConfigDiff;
  config_entities: { kind: string; ids?: string[]; id?: string; entity?: unknown };
  artifacts: ArtifactListAnswer;
  artifact_folders: ArtifactFoldersAnswer;
  artifact: ArtifactDetail;
  artifact_versions: ArtifactVersionsAnswer;
  artifact_version: ArtifactVersion;
  artifact_history: ArtifactHistoryAnswer;
  artifact_assets: ArtifactAssetsAnswer;
  artifact_seen_by: ArtifactSeenByAnswer;
  artifact_access: ArtifactAccessAnswer;
  artifact_comments: ArtifactCommentsAnswer;
  artifact_usage: ArtifactUsageAnswer;
  artifact_trail: ArtifactTrailAnswer;
  artifact_data: DataDocPage;
  artifact_data_doc: DataDoc;
  artifact_data_query: DataDocPage;
  artifact_data_history: DataHistoryAnswer;
  artifact_data_schema: DataSchemaAnswer;
  artifact_data_state: DataStateAnswer;
  artifact_data_usage: DataUsageAnswer;
  brand: BrandAnswer;
  /** Every model, in an admin's reading or a member's (Settings › Models & Fleets). */
  llm_entries: ModelEntriesAnswer;
  /** Where a model's executors can run, on each node. Admin. */
  llm_runners: RunnersAnswer;
  /** The models a harness can run (`harness`, and `provider` for OpenCode). Admin. */
  llm_models: ModelsAnswer;
  /** One device sign-in (`id`). Admin. */
  llm_device_sign_in: ModelDevice;
  /** One model's latest test (`key`), running or ended. Admin. */
  llm_check: ModelCheck;
  /** Every LLM fleet, its members' readings, and what each seat and helper runs on. */
  llm_fleets: FleetsAnswer;
}

export type QueryName = keyof QueryMap;

/*
 * GITLET'S QUESTIONS, asked over REST (`lib/useCodeQuery.ts`) rather
 * than on the socket, so a screen of the Gitlet workspace never holds one of
 * the socket's in-flight slots: its answers are pages of rows a person
 * scrolls, and an answer by object id is immutable, kept by the tab and never
 * asked again while it is kept.
 * They are registry questions all the same — the one answer every transport
 * gives, read back at the tab's floor on the code log (`contract/domains.ts`'s
 * `SESSION_QUERIES.code`) — and each answer is the engine's one read answer
 * (`gitlet.ReadAnswer`) as the question's kind fills it.
 */

/**
 * Where a repository is in its life (`contract/code.ts`'s `REPO_STATUSES`,
 * held to `gitlet.RepoStatuses`), or a state a newer engine names, which a row
 * shows as it is.
 */
export type CodeRepoStatus = (typeof REPO_STATUSES)[number] | (string & {});

/** Who owns a repository: one unit, by its key, or one seat, by its handle (`gitlet.Owner`). */
export interface CodeOwner {
  kind: "unit" | "seat" | (string & {});
  ref: string;
}

/** One protection rule over the refs a pattern matches (`gitlet.Protection`). */
export interface CodeProtection {
  pattern: string;
  allow_force?: boolean;
  allow_delete?: boolean;
  /** `persons` lets a person push to a matching ref; `none` lets nobody. */
  direct_push: "persons" | "none" | (string & {});
}

/** A repository as a listing draws it (`gitlet.RepoSummary` over `gitlet.RepoRef`). */
export interface CodeRepoSummary {
  id: string;
  name: string;
  status: CodeRepoStatus;
  /**
   * What decides its settings and its life: `config`, the company document's
   * `code.repos`, or `tools`, the lifecycle requests of the tools that made it.
   */
  managed_by: "config" | "tools" | (string & {});
  /** What it is for: `project`, or `scratch` — a seat's own, named `<handle>.<slug>` after it. */
  kind: "project" | "scratch" | (string & {});
  owner: CodeOwner;
  /** Which SEATS read it: `company`, every seat, or `unit`, the owner's. A person reads every repository. */
  visibility: "company" | "unit" | (string & {});
  /**
   * How code search reads it: `indexed`, from an index of its default branch, or `grep`, only by a
   * search naming it.
   */
  search: "indexed" | "grep" | (string & {});
  /**
   * A pull mirror (`gitlet.RepoRef.Mirrored`): it moves only by Gitlet's syncs
   * from a repository at another host, and takes no push and no change of its own.
   * Absent for one that is not.
   */
  mirrored?: boolean;
  default_branch: string;
  description?: string;
  protections?: CodeProtection[];
  /** When it was deleted, absent for a repository that was not. */
  deleted_at?: string;
  /**
   * Its last push, rename, settings change or restore — the clock a scratch
   * repository expires by; never a read.
   */
  last_activity_at?: string;
  /** Its live refs, branches and tags together. */
  refs: number;
  live_packs: number;
  live_bytes: number;
  live_objects: number;
  /** How many expunges have begun on it; absent for one never expunged. */
  drop_epoch?: number;
  /**
   * Its current name, where it was asked for by an OLD one a rename left
   * redirecting to it — and when that old name is released. Absent where it
   * was asked for by its own.
   */
  redirect?: string;
  redirect_until?: string;
  /** The checkpoint its rows were read at. */
  position: LogPosition;
  /** The reader's standing on it: read, review, write or maintain. */
  access?: string;
  /** The default branch's object id; absent for an empty repository. */
  head?: string;
  /** Pushes ever. */
  pushes: number;
  /** Absent for a repository nobody pushed to. */
  last_push_at?: string;
  /** Its pushes on each of the asker's days, oldest first, zeros included, where `repo_facts=true` asks with `day_bounds` (`gitlet.RepoSummary.Spark`); absent where not answered. */
  spark?: number[];
  /** Its changes by state, where `repo_facts=true` asks (`gitlet.RepoSummary.ChangeCounts`). */
  change_counts?: CodeChangeCounts;
  /** Its card, where `repo_facts=true` asks (`gitlet.RepoSummary.Card`); absent is not answered. */
  card?: CodeRepoCard;
}

/** Changes by state (`gitlet.ChangeCounts`); `live` is the draft and the open together. */
export interface CodeChangeCounts {
  live: number;
  draft: number;
  open: number;
  closed: number;
  merged: number;
}

/** What a listing's row draws of a repository (`gitlet.RepoCard`); each part absent where unknown or none. */
export interface CodeRepoCard {
  push_mirrored?: boolean;
  last_push?: CodeLastPush;
  tip_checks?: CodeCheckRollup;
}

/** Its newest push that was no expiry (`gitlet.LastPush`), with what became of its commands. */
export interface CodeLastPush extends CodeRefMover {
  at: string;
  outcome: CodePushCounts;
}

/** Repositories by status (`gitlet.RepoCounts`); `live` is the importing, active and archived together. */
export interface CodeRepoCounts {
  live: number;
  importing: number;
  active: number;
  archived: number;
  deleted: number;
  purging: number;
}

/** Repositories by kind, each by status (`gitlet.RepoKindCounts`). */
export interface CodeRepoKindCounts {
  project: CodeRepoCounts;
  scratch: CodeRepoCounts;
}

/**
 * A listing's whole, all its pages (`gitlet.ReposTotal`); `live_bytes` absent where the company
 * holds more than 10 000 repositories of its kinds and statuses, whatever the caller reads.
 */
export interface CodeReposTotal {
  repos: number;
  live_bytes?: number;
}

/** One ref update a push asked for, and what became of it (`gitlet.Command`). */
export interface CodePushCommand {
  ref: string;
  old: string;
  new: string;
  forced?: boolean;
  /** `ok` moved the ref, `noop` asked for the value it had, `ng` was refused. */
  result: "ok" | "noop" | "ng" | (string & {});
  /** Why an `ng` command was refused, as the engine names the refusal. */
  reason?: string;
  detail?: string;
}

/**
 * Commands of a push counted by what became of each (`gitlet.CommandCounts`),
 * keyed by the outcome's word (`contract/code.ts`'s `COMMAND_OUTCOMES`) — or by
 * one a newer engine names, which a summary says as it is. Each count is
 * absent at zero.
 */
export type CodePushCounts = Readonly<
  Partial<Record<(typeof COMMAND_OUTCOMES)[number], number>> & Record<string, number | undefined>
>;

/** What made a seat's push, as the engine stamped it from the call (`gitlet.RunProvenance`). */
export interface CodePushRun {
  turn_id: string;
  /** The tracker the turn's work item is in, and its key there. */
  work_backend?: string;
  work_key?: string;
  model?: string;
  /** The executor behind a box's push — its launch's job id — and the harness it ran: both or neither. */
  run_id?: string;
  harness?: string;
}

/** One push as its repository's history keeps it (`gitlet.PushRow`). */
export interface CodePushRow {
  push_id: string;
  repo_id: string;
  position: LogPosition;
  /** When its record landed on the code log. */
  at: string;
  /** A seat's handle, or the credential an operator pushed through (`pat:…`, `session:…`). */
  actor: string;
  actor_kind: "agent" | "operator" | "system" | (string & {});
  /** The seat: the seat itself, or the human seat an operator's credential is bound to. */
  actor_seat?: string;
  /**
   * `git` for what a client's git sent, `engine` for a commit the engine built
   * from a tool's call, `merge` for a branch a change's merge record moved,
   * `expiry` for an idle seat branch the engine's own account deleted,
   * `queue` for a branch a merge queue's landing moved, one push a change,
   * `import` for refs an import set and `mirror` for refs a pull mirror's
   * sync moved, each on the engine's own account.
   */
  via: "git" | "engine" | "merge" | "expiry" | "queue" | "import" | "mirror" | (string & {});
  /** A seat's push: the turn, its work item and its model. */
  run?: CodePushRun;
  node?: string;
  atomic?: boolean;
  /**
   * Every ref update it asked for — null only where the engine kept none. On a
   * row read in brief (`brief`), at most five of them: its refused ones first,
   * then the first it sent, with the rest counted in `omitted`.
   */
  commands: CodePushCommand[] | null;
  /**
   * The change its own record merged on a branch it set (`gitlet.PushRow.Change`): a merge's or a merge queue's
   * landing's, else the lowest-numbered a push merged; absent where it merged none, or an older engine answered.
   */
  change?: CodeChangeName;
  /** How many more changes its record merged beside `change`; absent at none. */
  changes_more?: number;
  /**
   * The ref updates a row read in brief leaves out of `commands`, counted by
   * what became of each; absent where nothing is left out, so `commands` and
   * this are every update the push asked for.
   */
  omitted?: CodePushCounts;
  pack_id?: string;
  pack_bytes?: number;
  /**
   * The commits it introduced, at most a bounded list of them, and never on a
   * row read in brief; `introduced_count` is the whole.
   */
  introduced?: string[];
  introduced_count?: number;
  /** An attempt's commits offered: absent on every other row, and where none was counted. */
  offered?: number;
  received_at: string;
}

/** A page of a code listing: its cursor, and the checkpoint and level it was read at. */
interface CodePage {
  /** The cursor to the next page, absent at the end. */
  next?: string;
  position: LogPosition;
  level: ReadLevel;
}

/** `code_repos`: the repositories the asker may read, by name or by last push. */
export interface CodeReposAnswer extends CodePage {
  /** Absent on a page that holds none, which may still carry a `next`. */
  repos?: CodeRepoSummary[];
  /** The whole listing, on a first page `repo_facts=true` asks. */
  repos_total?: CodeReposTotal;
}

/** `code_pushes`: one repository's pushes, newest first in log order. */
export interface CodePushesAnswer extends CodePage {
  /** Absent on a page that holds none. */
  pushes?: CodePushRow[];
  /**
   * On every page of a history narrowed by `pusher_kind`, `pusher`, `since` or `until` (`gitlet.PushScan`); absent
   * on an unnarrowed page, and where an engine that predates the narrowing answered, which then narrowed nothing.
   */
  push_scan?: CodePushScan;
  /** The repository's pushes on each of the asker's days, oldest first, zeros included, where `day_bounds` asks (`gitlet.ReadAnswer.PushDays`); absent where not answered, as an older node answers. */
  push_days?: number[];
}

/** How far a narrowed page read: `to`, on a page with a `next`, the instant of the push it ended at. */
export interface CodePushScan {
  to?: string;
}

/**
 * Where a change is in its life (`contract/code.ts`'s `CHANGE_STATES`, held to
 * `gitlet.ChangeStates`), or a state a newer engine names, shown as it is.
 */
export type CodeChangeState = (typeof CHANGE_STATES)[number] | (string & {});

/**
 * What a change's rows name a principal as (`gitlet.PartyKind`): a seat by its
 * handle, or a person by the human seat they hold.
 */
export type CodePartyKind = "agent" | "person" | (string & {});

/** One principal a change's readiness names (`gitlet.Party`). */
export interface CodeParty {
  handle: string;
  kind: CodePartyKind;
}

/**
 * Who may clear one standing blocker (`gitlet.ClearedBy`): its raiser, the seats
 * that maintain the repository, and — always — any person.
 */
export interface CodeClearedBy {
  raiser: CodeParty;
  maintainers?: string[];
  persons?: boolean;
}

/** One standing blocker a readiness names (`gitlet.Blocker`). */
export interface CodeBlocker {
  finding_id: string;
  /** `open`, or the answer an author gave: `resolved`, `wont_fix` or `disputed`. */
  state: string;
  cleared_by: CodeClearedBy;
}

/**
 * One precondition of a change's merge, judged (`gitlet.Precondition`): its kind
 * (`PRECONDITION_KINDS`), where it stands (`PRECONDITION_STATES`), whom an
 * unmet one waits on, a blocker precondition's standing blockers, and the
 * engine's one sentence about it.
 */
export interface CodePrecondition {
  kind: (typeof PRECONDITION_KINDS)[number] | (string & {});
  state: (typeof PRECONDITION_STATES)[number] | (string & {});
  waits_on?: CodeParty[];
  blockers?: CodeBlocker[];
  blockers_omitted?: number;
  /** A queue precondition's live entry and its place; absent on every other kind. */
  queue?: CodeQueuedFacts;
  detail: string;
}

/** A change's live entry in its target's merge queue, and its place (`gitlet.QueuedFacts`). */
export interface CodeQueuedFacts {
  entry_id: string;
  target_ref: string;
  state: (typeof QUEUE_STATES)[number] | (string & {});
  place: number;
}

/**
 * Whether a live change may merge (`gitlet.Readiness`), judged by the engine on
 * the read that answered it: every precondition one a kind, in the engine's
 * order, how many are met of how many, and the sentence of the first that is
 * not.
 */
export interface CodeReadiness {
  met: number;
  total: number;
  first: string;
  preconditions: CodePrecondition[];
}

/** A change as its row holds it (`gitlet.ChangeRow`). */
export interface CodeChangeRow {
  id: string;
  repo_id: string;
  /** Its number on its repository: `web!42`'s 42. */
  number: number;
  title: string;
  state: CodeChangeState;
  /** The branch it proposes, and the branch it proposes it into, each in full. */
  source_ref: string;
  target_ref: string;
  /** The source branch's head at its latest revision, and that revision's number. */
  head: string;
  revision: number;
  owner: string;
  owner_kind: CodePartyKind;
  owner_operator_id?: string;
  work_item?: WorkItemRef;
  created_turn?: string;
  created_run?: string;
  opened_at: string;
  opened_position: LogPosition;
  closed_at?: string;
  close_reason?: string;
  /** Who closed it, while it is closed; absent where a push nobody made closed it. */
  closed_by?: string;
  closed_by_kind?: CodePartyKind;
  merged_at?: string;
  merged_via?: string;
  merge_oid?: string;
  merged_by?: string;
  merged_by_kind?: CodePartyKind;
  merged_operator_id?: string;
  override_reason?: string;
  /** How long its description is; absent for none. */
  body_bytes?: number;
  /** The records that changed the row — what a lifecycle write expects. */
  version: number;
  position: LogPosition;
}

/** A change as a listing draws it (`gitlet.ChangeSummary`). */
export interface CodeChangeSummary extends CodeChangeRow {
  /** Its repository's name, and its reference: `web!42`. */
  repo: string;
  ref: string;
  /** The reader's access to its repository: read, review, write or maintain. */
  access?: string;
  /** Absent for a change that is no longer live, which merges nothing. */
  readiness?: CodeReadiness;
  /**
   * How many of its findings stand open — none of its authors has answered
   * them (`code_conversations.open_findings`); 0 for a change nobody reviewed.
   */
  open_findings: number;
  /**
   * When it last moved: the later of its lifecycle's last record (an open, an
   * edit, a close, a merge, a push that moved its head) and the last thing
   * somebody wrote about it (an ask for review, a comment, a review, an answer
   * to a finding) — never the home's facts. What `window=` narrows by. A
   * change read in brief carries its lifecycle's alone.
   */
  updated_at: string;
  /** Its card, where `cards=true` asks (`gitlet.ChangeSummary.Card`); absent is not answered. */
  card?: CodeChangeCard;
  /** On a `needs=me` listing, why it is listed: the reader's `review`, or a `fix` of their own. */
  waits_for?: "review" | "fix" | (string & {});
}

/** One reviewer on a listed change's card (`gitlet.ReviewerFace`). */
export interface CodeReviewerFace {
  handle: string;
  kind: CodePartyKind;
  /** Their standing verdict and the revision it judged, absent where they hold none. */
  verdict?: CodeVerdict;
  verdict_revision?: number;
  /** An ask of them waits; `reason` is why: `requested` or `path_owner`. */
  asked?: boolean;
  reason?: string;
  /** The globs their path owner's ask is for, where it waits, was answered or ended, and how many more. */
  owned_paths?: string[];
  owned_paths_omitted?: number;
}

/** The train an ejection's checks failed on (`gitlet.EjectionTrain`). */
export interface CodeEjectionTrain {
  candidate_id: string;
  /** The commit the candidate was merged onto: the branch's tip, for a train's first. */
  base_oid: string;
  /** The commit the checks failed on, the candidate's merge up to the entry. */
  commit_oid: string;
}

/** Why and when a queue last put a live change out (`gitlet.CardEjection`). */
export interface CodeCardEjection {
  reason: string;
  at: string;
  /** The required checks that failed, at most 8, and how many more. */
  checks?: string[];
  checks_more?: number;
  /** The train they failed on, where its ejection names one. */
  tested_in?: CodeEjectionTrain;
}

/** What a listing's row draws beside its readiness (`gitlet.ChangeCard`). */
export interface CodeChangeCard {
  comments: number;
  reviews: number;
  changes_requested: number;
  /** At most 8 faces, changes requested first, then waiting asks, then approvals. */
  reviewers?: CodeReviewerFace[];
  reviewers_omitted?: number;
  /** Where its head's checks stand for its target; absent where no attempt is kept. */
  checks?: CodeCheckRollup;
  /** Set where a live change's newest queue entry was put out within the last day. */
  ejected?: CodeCardEjection;
}

/** How wholly a listing narrowed by its words (`text`) searched; on every such page, `{}` where whole. */
export interface CodeChangesText {
  /** The answering node's index of changes' words was behind its rows: a match may be missing. */
  building?: boolean;
  /** While the answering node's index is first built, newest first: changes opened at or before this instant may be missing. */
  indexed_back_to?: string;
  /** More changes may hold the words than one search reads: the page is drawn from the newest. */
  truncated?: boolean;
}

/**
 * `code_changes`: the changes a listing's filters name — a page READ, not
 * kept, so one can be short or empty with a cursor — in the order the index
 * its filters lead walks; a page its words lead is served full.
 */
export interface CodeChangesAnswer extends CodePage {
  /** Absent on a page that holds none. */
  changes?: CodeChangeSummary[];
  /** The bucket a `readiness=` page was narrowed to, on every such page; absent where it was not narrowed, as an older node answers. */
  narrowed_to?: string;
  /** On every page a `text=` listing narrowed; absent where it was not narrowed, as an older node answers. */
  changes_text?: CodeChangesText;
}

/** One author of a change (`gitlet.ChangeAuthor`), from the revision they first wrote. */
export interface CodeChangeAuthor {
  author: string;
  kind: CodePartyKind;
  first_revision: number;
  position: LogPosition;
}

/**
 * What a change's conversation counts (`gitlet.ConversationRow`): its comments,
 * its reviews, its findings none of its authors has answered, its standing
 * blockers, and how many reviewers' latest verdict asks for changes.
 */
export interface CodeConversationRow {
  comments: number;
  reviews: number;
  open_findings: number;
  open_blockers: number;
  changes_requested: number;
  version: number;
  position: LogPosition;
  /**
   * When somebody last wrote on the change — an ask for review, a comment, a
   * thread resolved, a review, an answer to a finding — never the home's
   * facts. Absent until somebody has.
   */
  spoken_at?: string;
}

/**
 * Whether a change's latest merged revision merges into its target, as its
 * home Gitlet node recorded it (`gitlet.MergeabilityRow`).
 */
export interface CodeMergeabilityRow {
  revision: number;
  target_ref: string;
  target_oid: string;
  state: "clean" | "conflict" | "unknown" | (string & {});
  conflicts?: string[];
  conflicts_omitted?: number;
  node: string;
  at: string;
}

/** One change in detail (`gitlet.ChangeDetail`): its summary, description and authors. */
export interface CodeChangeDetail extends CodeChangeSummary {
  body?: string;
  authors: CodeChangeAuthor[];
  /** Absent for a change nobody has discussed. */
  conversation?: CodeConversationRow;
  /** Absent for a change its home has merged no revision of yet. */
  mergeability?: CodeMergeabilityRow;
  /** Its target branch's tip as the read found it; absent where no live branch holds the name. */
  target_tip?: string;
  /** Who takes part in its conversation, by handle (`gitlet.ParticipantList`); absent where not answered. */
  participants?: CodeParticipantList;
  /** The latest change opened to revert this one (`code_revert_change`); absent where none was. */
  reverted_by?: CodeChangeName;
}

/** A revision's facts, as its home Gitlet node recorded them (`gitlet.RevisionFactsRow`). */
export interface CodeRevisionFacts {
  target_ref: string;
  target_oid: string;
  base_oid?: string;
  patch_id?: string;
  patch_id_omitted?: boolean;
  touched: string[];
  touches_all?: boolean;
  /** The revision's change classes, each a list of places in `touched`; absent where none is classed. */
  classes?: CodeRevisionClasses;
  node: string;
  /** When its home read them, by its own clock, to the microsecond. */
  measured_at: string;
}

/**
 * Which of a revision's touched paths change only whitespace or only comments
 * (`gitlet.RevisionClasses`): each a list of places in its facts' `touched`,
 * and `complete` where every touched path was classified — a lexer read each
 * one — so a path in neither list changes code.
 */
export interface CodeRevisionClasses {
  whitespace_only?: number[];
  comment_only?: number[];
  complete?: boolean;
}

/** One revision of a change (`gitlet.RevisionRow`): a move of its source branch's head. */
export interface CodeRevisionRow {
  n: number;
  head: string;
  pusher: string;
  pusher_kind: CodePartyKind;
  push_id?: string;
  position: LogPosition;
  at: string;
  /** How the push that made it was built (`git`, `engine`); absent where no push made it. */
  via?: string;
  /** It rewrote the source branch: a force-push, or through the engine a rebase onto the target. */
  forced?: boolean;
  /** Absent for a revision its home has recorded no facts of yet. */
  facts?: CodeRevisionFacts;
}

/** One reviewer a change has asked (`gitlet.ReviewerRow`). */
export interface CodeReviewerRow {
  reviewer: string;
  kind: CodePartyKind;
  /** `requested`, or `path_owner` for one a revision's path owners asked. */
  reason: string;
  /** `requested` while it waits, `reviewed` once their review answered it, `ended` with the change, `withdrawn` once taken back. */
  state: string;
  requested_by: string;
  requested_by_kind: CodePartyKind;
  note?: string;
  position: LogPosition;
  /** When the record at `position` landed; absent past the notices' horizon or for a record that told nobody. */
  at?: string;
  /** For a path owner's ask, the globs it is for, and how many more; absent on an ask by name. */
  owned_paths?: string[];
  owned_paths_omitted?: number;
}

/** A verdict a review gives (`gitlet.Verdicts`). */
export type CodeVerdict = "approve" | "request_changes" | "comment" | (string & {});

/** One review of a change (`gitlet.ReviewRow`). */
export interface CodeReviewRow {
  id: string;
  revision: number;
  reviewer: string;
  reviewer_kind: CodePartyKind;
  operator_id?: string;
  verdict: CodeVerdict;
  summary?: string;
  findings: number;
  turn_id?: string;
  model?: string;
  position: LogPosition;
  at: string;
  /**
   * The change it judged, on a `code_reviews` listing's rows, which span
   * changes; absent on a change's own read, which names its change.
   */
  change?: CodeChangeName;
}

/** Where a comment on a line points (`gitlet.CommentAnchor`). */
export interface CodeCommentAnchor {
  revision: number;
  path: string;
  side: "old" | "new" | (string & {});
  line: number;
  blob_oid: string;
}

/** One comment on a change (`gitlet.CommentRow`), in thread order. */
export interface CodeCommentRow {
  id: string;
  /** Its own id for a thread's first comment, the finding's for a reply to one. */
  thread_id: string;
  parent_id?: string;
  finding_id?: string;
  author: string;
  author_kind: CodePartyKind;
  author_operator_id?: string;
  anchor?: CodeCommentAnchor;
  resolved?: boolean;
  resolved_by?: string;
  resolved_by_kind?: CodePartyKind;
  turn_id?: string;
  /** Empty on a deleted comment, whose row keeps its place in its thread. */
  body: string;
  position: LogPosition;
  at: string;
  /** When its author last edited it. */
  edited_at?: string;
  /** When it was deleted, and by whom. */
  deleted_at?: string;
  deleted_by?: string;
  deleted_by_kind?: CodePartyKind;
}

/** One finding on a change (`gitlet.FindingRow`). */
export interface CodeFindingRow {
  id: string;
  review_id: string;
  raiser: string;
  raiser_kind: CodePartyKind;
  revision: number;
  commit_oid: string;
  path: string;
  blob_oid: string;
  side: "old" | "new" | (string & {});
  line_start: number;
  line_end: number;
  severity: (typeof FINDING_SEVERITIES)[number] | (string & {});
  category: (typeof FINDING_CATEGORIES)[number] | (string & {});
  title: string;
  body?: string;
  /** The lines it would put in place of its own, where it suggests some. */
  suggestion?: string;
  /** open, resolved, wont_fix, disputed, dismissed or superseded. */
  state: string;
  resolution_note?: string;
  resolved_by?: string;
  resolved_by_kind?: CodePartyKind;
  resolved_commit?: string;
  position: LogPosition;
  /** When the review that raised it landed. */
  raised_at?: string;
}

/**
 * Where a finding's lines are in the revision a read asks about
 * (`gitlet.FindingPlace`): moved by the lines changed above them; OUTDATED where
 * its own lines changed; GONE where the revision holds no file at its path.
 */
export interface CodeFindingPlace {
  start?: number;
  end?: number;
  outdated?: boolean;
  gone?: boolean;
}

/** One file a diff changed (`gitlet.DiffFile`). */
export interface CodeDiffFile {
  path: string;
  /** The path in base64 where it is no valid UTF-8 (`gitlet.WirePath`). */
  path_b64?: string;
  old_path?: string;
  /** Git's own letter: A added, D deleted, M modified, R renamed, T type changed. */
  status: string;
  similarity?: number;
  old_mode?: string;
  new_mode?: string;
  added: number;
  deleted: number;
  binary?: boolean;
  old_oid?: string;
  new_oid?: string;
}

/** One file's patch, or the part of it a page holds (`gitlet.FilePatch`). */
export interface CodeFilePatch {
  /** Its place among the diff's files, from 0, in the stat's order. */
  file: number;
  path: string;
  path_b64?: string;
  status: string;
  patch: string;
  /** The next page goes on with this file's patch. */
  continues?: boolean;
  /** The patch stops before a line longer than one answer holds; the rest is left out. */
  rest_omitted?: boolean;
}

/** A page of a diff's files, of one file's patch, or of every file's patch (`gitlet.DiffAnswer`). */
export interface CodeDiffAnswer {
  base: string;
  head: string;
  files: CodeDiffFile[] | null;
  total: number;
  added: number;
  deleted: number;
  /** One file's patch, as git writes it. */
  patch?: string;
  /** A page of every file's patch, where `patches=true` asks; `files` is empty on it, and a diff of no file has none. */
  patches?: CodeFilePatch[];
}

/**
 * `code_change`, a part at a time: the change's detail rides the first page of
 * its revisions (no `part`, or `part=revisions`); each other part answers its
 * own page beside the change — its reviewers, comments, reviews or findings,
 * or the asker's own standing findings (`standing`, in `findings`);
 * `files` and `diff` a revision's files or one file's patch (`diff`), read by
 * object id on its home Gitlet node; `findings` placed in the revision asked
 * about (`placed`, by the finding's id); `finding_paths`, its findings counted
 * by path, state and revision; `viewed`, the asker's own viewed files, and
 * `viewed_key`; and `excerpts`, the lines around each finding of a findings page
 * as its own revision's diff marks them.
 */
export interface CodeChangeAnswer extends CodePage {
  change?: CodeChangeDetail;
  revisions?: CodeRevisionRow[];
  reviewers?: CodeReviewerRow[];
  /** The `moves` part: the moves of its lifecycle, oldest first. */
  moves?: CodeChangeMoveRow[];
  /** The `queue` part: its queue entries, in queue order. */
  queue_entries?: CodeChangeQueueEntryRow[];
  comments?: CodeCommentRow[];
  reviews?: CodeReviewRow[];
  findings?: CodeFindingRow[];
  /** The `finding_paths` part: its findings counted by path, state and revision. */
  finding_paths?: CodeFindingPathRow[];
  /** The `viewed` part: the asker's own viewed marks on the change's files, in `path_digest` order. */
  viewed?: CodeViewedRow[];
  /** The repository's viewed key beside a `viewed` page holding a mark: 32 bytes in lowercase hex. */
  viewed_key?: string;
  /** The `files` and `diff` parts: the revision read at, and the one read since. */
  revision?: number;
  since_revision?: number;
  diff?: CodeDiffAnswer;
  /** The `findings` part's placing of each finding, by its id. */
  placed?: Record<string, CodeFindingPlace>;
  /** The `excerpts` part: each finding's excerpt by its id, and the context applied. */
  excerpts?: Record<string, CodeExcerpt>;
  context?: number;
}

/**
 * One lifecycle move (`gitlet.ChangeMove`); `was`/`became` are a retarget's or work item's values.
 */
export interface CodeChangeMoveRow {
  kind: (typeof CHANGE_MOVE_KINDS)[number] | (string & {});
  by?: string;
  by_kind?: CodePartyKind;
  reason?: string;
  was?: string;
  became?: string;
  position: LogPosition;
  at: string;
}

/**
 * One queue entry of a change (`gitlet.ChangeQueueEntry`); `reason` is absent for a landing.
 */
export interface CodeChangeQueueEntryRow {
  entry_id: string;
  target_ref: string;
  head_oid: string;
  method: string;
  enqueued_by: CodeParty;
  state: (typeof QUEUE_STATES)[number] | (string & {});
  reason?: string;
  checks?: string[];
  paths?: string[];
  commit_oid?: string;
  enqueued_position: LogPosition;
  enqueued_at: string;
  ended_position?: LogPosition;
  ended_at?: string;
}

/** One line of a finding's excerpt (`gitlet.ExcerptLine`). */
export interface CodeExcerptLine {
  /** " " both sides hold it, "+" the revision adds it, "-" it deletes it. */
  mark: " " | "+" | "-" | (string & {});
  old?: number;
  new?: number;
  text?: string;
  /** Its size where its text was too long to show. */
  text_bytes?: number;
}

/** The lines around a finding's range, marked as its revision's diff marks them (`gitlet.Excerpt`). */
export interface CodeExcerpt {
  id: string;
  /** A, D, M or R as the revision changes the file; absent for a file it leaves as it was. */
  status?: string;
  binary?: boolean;
  lines: CodeExcerptLine[];
  /** The window held more lines than an excerpt shows. */
  more?: boolean;
}

/** One participant of a change's conversation (`gitlet.ParticipantRow`). */
export interface CodeParticipantRow {
  handle: string;
  kind: CodePartyKind;
  verdict?: CodeVerdict;
  verdict_revision?: number;
}

/** A change's participants, at most 32, and how many more (`gitlet.ParticipantList`). */
export interface CodeParticipantList {
  rows: CodeParticipantRow[];
  omitted?: number;
}

/** How many of a change's findings on one path stand in one state, raised on one revision. */
export interface CodeFindingPathRow {
  path: string;
  state: string;
  revision: number;
  findings: number;
}

/**
 * One file the asker marked viewed (`gitlet.ViewedRow`): HMAC-SHA256 digests under `viewed_key` of its
 * path, and of its path, a NUL, `new_oid`, a NUL and `new_mode` as marked (both empty for a deletion).
 */
export interface CodeViewedRow {
  path_digest: string;
  file_digest: string;
  at: string;
}

/** One handle a record about a change reached (`gitlet.RoutedRecipient`). */
export interface CodeRoutedRecipient {
  handle: string;
  kind: CodePartyKind;
  reason: string;
  addressed?: boolean;
  fallback?: boolean;
  fallback_rank?: number;
}

/** One record about a change, and whom it reached (`gitlet.RoutedRecord`). */
export interface CodeRoutedRecord {
  record_id: string;
  position: LogPosition;
  at: string;
  excerpt?: string;
  recipients: CodeRoutedRecipient[];
}

/** `code_change_routing`: whom a change's records reached, newest first (`gitlet.RoutedPage`). */
export interface CodeChangeRoutingAnswer extends CodePage {
  routed?: {
    change: { repo: string; ref: string; title: string; state: CodeChangeState };
    opened_at: string;
    records: CodeRoutedRecord[] | null;
    /** `reached`, `nobody` or `swept` (`routing.Delivery`). */
    delivery: string;
    retained_from: string;
  };
}

/**
 * One branch rule's merge gate (`gitlet.MergeGate`): who may merge, how many
 * approvals it waits for and what spares a change them, the paths a person
 * must approve, the checks it waits for, how many changes its queue tests at
 * once, and its switches.
 */
export interface CodeMergeGate {
  merge_by: "writers" | "maintainers" | "persons" | (string & {});
  approvals: "none" | "one" | (string & {});
  approvals_unless?: string[];
  human_paths?: { glob: string; unless?: string[] }[];
  checks?: string[];
  landing: { depth: number; batch: number };
  owners_approve?: boolean;
  delete_source: "seats" | "none" | (string & {});
  agents_edit_checks?: boolean;
}

/** A rule's merge gate, named by the rule's pattern (`gitlet.RuleGate`). */
export interface CodeRuleGate {
  pattern: string;
  gate: CodeMergeGate;
}

/**
 * Who set one of a repository's rules and when, named by the rule's pattern
 * (`gitlet.RuleSource`): the decider of the record that last changed the rule —
 * a seat's handle (`agent`), a person's seat or a credential's login
 * (`operator`), nobody where the configuration set it (`config`) — and that
 * record's instant.
 */
export interface CodeRuleSource {
  pattern: string;
  set_by?: string;
  set_by_kind: "operator" | "config" | "system" | "agent" | (string & {});
  set_at: string;
}

/** Who owns which of a repository's paths, for review (`gitlet.PathOwner`): globs over its tree. */
export interface CodePathOwner {
  owner: CodeOwner;
  paths: string[];
}

/**
 * One repository in detail (`gitlet.RepoDetail`): its summary, how many
 * branches, tags and deleted refs it holds, when it was declared, and — to
 * this question, which asks for them — who owns its paths and its rules'
 * merge gates, with who set each rule and when (asked for with the gates).
 */
export interface CodeRepoDetail extends CodeRepoSummary {
  branches: number;
  tags: number;
  tombstones: number;
  created_at: string;
  path_owners?: CodePathOwner[];
  gates?: CodeRuleGate[];
  rule_sources?: CodeRuleSource[];
  /** Who pushed to it on the whole UTC days that begin within its `day_bounds`, where `repo_facts=true` asks with them; absent where not answered. */
  pushers?: CodePushers;
  /** Where its expunges stand (`gitlet.ExpungeState`); absent for one never purged with none asked. */
  expunge?: CodeExpungeState;
  /** Where it stands with other hosts (`gitlet.RemoteState`); absent for none. */
  remotes?: CodeRemoteState;
  /** The record that last moved it (`gitlet.RepoDetail.Version`); absent from an older node. */
  version?: LogPosition;
}

/** Who pushed to a repository on whole UTC days, from `from` up to `until` (`gitlet.Pushers`). */
export interface CodePushers {
  from: string;
  until: string;
  /** Most pushes first; absent where nobody pushed. */
  top?: CodePusher[];
  /** The pushers past the ones named, and their pushes together; absent at zero. */
  omitted?: number;
  omitted_pushes?: number;
}

/** One pusher (`gitlet.PusherPushes`): a seat by its handle, a person by the human seat they hold, or Gitlet. */
export interface CodePusher {
  kind: (typeof PUSHER_KINDS)[number] | (string & {});
  handle?: string;
  pushes: number;
}

/** A repository's expunges (`gitlet.ExpungeState`): the one open, the purge asked, the last committed. */
export interface CodeExpungeState {
  open?: string;
  /** The purge a person asked for that its maintainer has not served yet, by its id. */
  request?: string;
  requested?: LogPosition;
  expunged_at?: string;
  dropped_objects?: number;
  dropped_bytes?: number;
}

/** A pull mirror's source (`gitlet.MirrorSource`); `credential` is a `${VAR}` reference, never a token. */
export interface CodeMirrorSource {
  url: string;
  credential?: string;
}

/** A push mirror's target (`gitlet.MirrorTarget`): pushed as the seat `as`, the refs it names. */
export interface CodeMirrorTarget {
  url: string;
  credential: string;
  as: string;
  /** Absent for the default: the default branch and `refs/tags/*`. */
  refs?: string[];
}

/** A repository's other hosts (`gitlet.RemoteState`). */
export interface CodeRemoteState {
  mirror_from?: CodeMirrorSource;
  mirror_to?: CodeMirrorTarget;
  /** The import its create filled it from, and how far it went (`gitlet.ImportState`). */
  import?: {
    source: CodeMirrorSource;
    chunks: number;
    /** Absent while it runs. */
    done_at?: string;
    /** Why it ended short; absent for one that landed whole. */
    error?: string;
  };
  /** A pull mirror's last sync; absent for never. */
  mirror_synced_at?: string;
}

/** `code_repo`: one repository, by its name — or by an old one a rename left redirecting. */
export interface CodeRepoAnswer extends CodePage {
  repo?: CodeRepoDetail;
  /** The address a person's git clones it from, on this deployment's own address. */
  clone_url?: string;
}

/** One live ref (`gitlet.RefRow`): its whole name, the object it points at, and where its last move landed. */
export interface CodeRefRow {
  ref: string;
  oid?: string;
  position: LogPosition;
}

/** The push that last moved a ref (`gitlet.RefMover`), drawn as a pusher is. */
export interface CodeRefMover {
  push_id: string;
  actor: string;
  actor_kind: string;
  actor_seat?: string;
  via: CodePushRow["via"];
}

/** The rules matching a ref (`gitlet.RefProtection`), in order, and what they allow together. */
export interface CodeRefProtection {
  patterns: string[];
  allow_force?: boolean;
  allow_delete?: boolean;
  direct_push: "persons" | "none" | (string & {});
}

/** The change a branch heads, else the newest from it (`gitlet.RefChange`). */
export interface CodeRefChange {
  number: number;
  title: string;
  state: CodeChangeState;
}

/** One ref read in detail (`gitlet.RefListing`): when and by whom it moved, its rules, its change, and whether the reader may delete it. */
export interface CodeRefListing {
  ref: string;
  oid: string;
  position: LogPosition;
  moved_at: string;
  /** Absent past the push history's 181 days, or where one record moved it there twice. */
  moved_by?: CodeRefMover;
  protection?: CodeRefProtection;
  change?: CodeRefChange;
  /** Set where the reader may delete it now; otherwise the refusal and its sentence are. */
  may_delete?: boolean;
  delete_refusal?: string;
  delete_detail?: string;
}

/** `code_refs`: a repository's live refs under one prefix, its branches by default, in name order, or by when each branch moved. */
export interface CodeRefsAnswer extends CodePage {
  /** Absent on a page that holds none, and on a page read in detail. */
  refs?: CodeRefRow[];
  /** A page read with `detail=true`, in place of `refs`. */
  refs_detail?: CodeRefListing[];
  /** A first page's count of the branches other than the default moved since `active_since`; `more` past 1 000. */
  active_branches?: { count: number; more?: boolean };
}

/** Who acts on a repository (`gitlet.Principal`): a seat, or a credential and the seat it acts as. */
export interface CodePrincipal {
  kind: "agent" | "operator" | (string & {});
  operator_id?: string;
  seat?: string;
  run?: CodePushRun;
}

/** The push that INTRODUCED a commit, as its Gitlet node's index holds it (`gitlet.PushedBy`). */
export interface CodePushedBy {
  push_id: string;
  position: LogPosition;
  at: string;
  principal: CodePrincipal;
  via: string;
}

/** What a Gitlet node's index of pushes covers (`gitlet.Coverage`). */
export interface CodeCoverage {
  from: LogPosition;
  through: LogPosition;
  complete?: boolean;
  gap_from?: LogPosition;
  gap_through?: LogPosition;
}

/** A ref a request's revision named, as it was resolved (`queries.CodeResolved`). */
export interface CodeResolved {
  ref: string;
  oid: string;
  moved?: LogPosition;
}

/** One entry of a directory's listing (`gitlet.TreeEntry`), in git's own order. */
export interface CodeTreeEntry {
  /** Git's: 040000 a directory, 100644 a file, 100755 an executable, 120000 a link, 160000 a submodule. */
  mode: string;
  type: "tree" | "blob" | "commit" | (string & {});
  oid: string;
  /** From the repository's root; in base64 as `path_b64` where it is no valid UTF-8. */
  path: string;
  path_b64?: string;
  /** A file's bytes; none for a directory, a submodule or an empty file. */
  size?: number;
}

/** One page of a directory's listing (`gitlet.TreeAnswer`). */
export interface CodeTreeAnswer {
  tree: string;
  path?: string;
  entries: CodeTreeEntry[] | null;
  /** Every entry of the listing, on every page. */
  total: number;
}

/** One file a find found (`gitlet.FindMatch`). */
export interface CodeFindMatch {
  /** From the repository's root; in base64 as `path_b64` where it is no valid UTF-8. */
  path: string;
  path_b64?: string;
  oid: string;
  /** Git's: 100644 a file, 100755 an executable, 120000 a link. */
  mode: string;
  /** The runs of `path` the query matched, each [start, end) in code points of `path`: index `Array.from(path)`, not the string. */
  spans: [number, number][];
}

/**
 * The files of a revision's tree whose path holds a query's characters in
 * order (`gitlet.FindAnswer`): the best, best first, with how many match and
 * how many files the tree holds. One answer, no next page.
 */
export interface CodeFindAnswer {
  tree: string;
  matches: CodeFindMatch[] | null;
  total: number;
  files: number;
}

/** One page of a file's lines (`gitlet.BlobAnswer`). */
export interface CodeBlobAnswer {
  path?: string;
  oid: string;
  size: number;
  /** A file git calls binary, answered by its size with no text. */
  binary?: boolean;
  /** How many lines the whole file has. */
  lines: number;
  /** The lines `text` holds — begun `start_byte` bytes into the first where a page begins inside a line. */
  start_line?: number;
  end_line?: number;
  start_byte?: number;
  /** The page's text, which with every other page's concatenates to the file byte for byte. */
  text?: string;
  /** The page ends inside `end_line`, which the next page goes on with. */
  continues?: boolean;
}

/** One commit of a history (`gitlet.LogCommit`), every unbounded field described past its bound. */
export interface CodeLogCommit {
  oid: string;
  parents?: string[];
  parent_count?: number;
  author?: string;
  author_bytes?: number;
  author_email?: string;
  author_email_bytes?: number;
  /** Who committed it, as the commit states it; absent past its bound with `committer_bytes` its size. */
  committer?: string;
  committer_bytes?: number;
  committer_email?: string;
  committer_email_bytes?: number;
  /** The engine's committer convention (`Crewlet` at `engine@` on any domain), which authenticates
   *  nothing; absent from a build that names no committer. */
  engine_committed?: boolean;
  authored_at: string;
  committed_at: string;
  /** The message's first paragraph; absent past its bound with `subject_bytes` its size. */
  subject?: string;
  subject_bytes?: number;
}

/** One page of a history (`gitlet.LogAnswer`), newest first by generation. */
export interface CodeLogAnswer {
  path?: string;
  commits: CodeLogCommit[] | null;
  scanned: number;
  complete?: boolean;
  /** On a page narrowed by `pushed_by`: the commits the node's index could not judge, neither listed nor
   *  ruled out. Absent from every other page. */
  unjudged?: number;
}

/** One line of a blame (`gitlet.BlameLine`): its number, the commit that last changed it, and its text. */
export interface CodeBlameLine {
  line: number;
  commit: string;
  orig_line: number;
  orig_path?: string;
  /** Left out for an empty line too. */
  text?: string;
  /** Its size where its text was too long to send: the one mark of a line elided. */
  text_bytes?: number;
}

/** A commit a blame's lines name (`gitlet.BlameCommit`). */
export interface CodeBlameCommit {
  author?: string;
  author_email?: string;
  /** Who committed it, as `CodeLogCommit` names it, with the engine's convention marked. */
  committer?: string;
  committer_bytes?: number;
  committer_email?: string;
  committer_email_bytes?: number;
  engine_committed?: boolean;
  authored_at: string;
  /** The message's first LINE, as git's blame names it. */
  subject?: string;
  subject_bytes?: number;
}

/** One page of a blame (`gitlet.BlameAnswer`): its lines, and each commit they name once. */
export interface CodeBlameAnswer {
  path: string;
  start_line: number;
  end_line: number;
  lines: CodeBlameLine[] | null;
  commits: Record<string, CodeBlameCommit> | null;
}

/** One entry's last commit (`gitlet.TreeCommit`): none for a directory that never held a file, or with `out_of_time`. */
export interface CodeTreeCommit {
  path: string;
  path_b64?: string;
  commit?: string;
  out_of_time?: boolean;
}

/** One page of a directory's last commits (`gitlet.TreeCommitsAnswer`), in the listing's order; `out_of_time` where the read's time ended it early. */
export interface CodeTreeCommitsAnswer {
  tree: string;
  path?: string;
  path_b64?: string;
  entries: CodeTreeCommit[] | null;
  commits: CodeLogCommit[] | null;
  total: number;
  out_of_time?: boolean;
}

/**
 * A repository's content as a code question answers it (`queries.CodePage`):
 * the repository by the name it was asked by, the read's kind and its part,
 * the object a tree or a file was read at, and the next page's cursor — and,
 * on a read naming a ref, which is never immutable, each ref it resolved by
 * the parameter that named it, the answering copy's position and the push
 * that introduced each commit the page names. A read by whole object ids is
 * answered with none of those, immutably, and kept by the tab
 * (`lib/useCodeQuery.ts`).
 */
export interface CodeGitAnswer {
  repo: string;
  kind: "tree" | "blob" | "log" | "blame" | "diff" | "compare" | "find" | (string & {});
  rev?: string;
  next?: string;
  tree?: CodeTreeAnswer;
  blob?: CodeBlobAnswer;
  log?: CodeLogAnswer;
  blame?: CodeBlameAnswer;
  find?: CodeFindAnswer;
  diff?: CodeDiffAnswer;
  compare?: CodeCompareFacts;
  /** A `code_tips` page (kind `tips`). */
  tips?: CodeTipsAnswer;
  /** A `code_tags` page (kind `tags`). */
  tags?: CodeTagsAnswer;
  /** A `code_tree_commits` page (kind `tree_commits`). */
  tree_commits?: CodeTreeCommitsAnswer;
  resolved?: Record<string, CodeResolved>;
  position?: LogPosition;
  pushed_by?: Record<string, CodePushedBy>;
  coverage?: CodeCoverage;
  /** The tags naming each commit a history's page names; absent where unknown. */
  tagged?: CodeTagMarks;
}

/** How two commits relate (`gitlet.CompareAnswer`). */
export interface CodeCompareFacts {
  /** The commits compared, whole; their best common ancestor, absent for histories that share none. */
  base: string;
  head: string;
  merge_base?: string;
  /** Head contains base (a fast-forward from base to head), and the reverse. */
  base_is_ancestor: boolean;
  head_is_ancestor: boolean;
  /** The commits head has that base lacks, and the reverse. */
  ahead: number;
  behind: number;
  /** The first page of what head changed since the merge base; the counts are over all of it. */
  files: CodeDiffFile[] | null;
  total: number;
  added: number;
  deleted: number;
}

/**
 * What merging head into base would do, as the repository's home merges it
 * (`queries.CodeMergePreview`): `clean`, `conflict` with the paths, or
 * `unknown` for a merge its home could not decide within a read's time.
 */
export interface CodeMergePreview {
  state: "clean" | "conflict" | "unknown" | (string & {});
  conflicts?: string[];
  conflicts_omitted?: number;
}

/** `code_compare`: how two revisions relate, and the merge preview (`queries.CodeComparison`). */
export interface CodeComparisonAnswer extends CodeGitAnswer {
  preview: CodeMergePreview;
}

/** An annotated tag's own facts (`gitlet.TipTag`), each unbounded field described past its bound. */
export interface CodeTipTag {
  tagger?: string;
  tagger_bytes?: number;
  tagger_email?: string;
  tagger_email_bytes?: number;
  tagged_at?: string;
  subject?: string;
  subject_bytes?: number;
}

/** One object of a tips read (`gitlet.Tip`): what it peels to, its tag and commit, and its counts against a base. */
export interface CodeTip {
  oid: string;
  type: "commit" | "tag" | "tree" | "blob" | (string & {});
  peeled: string;
  peeled_type: "commit" | "tag" | "tree" | "blob" | (string & {});
  tag?: CodeTipTag;
  commit?: CodeLogCommit;
  /** The commits the base has that the tip lacks, and the reverse; absent where the read ran out of time. */
  behind?: number;
  ahead?: number;
  counts_out_of_time?: boolean;
}

/** One page of a tips read (`gitlet.TipsAnswer`): the base's commit, and the tips in the order asked. */
export interface CodeTipsAnswer {
  base?: string;
  tips: CodeTip[] | null;
}

/** The tags naming one commit (`gitlet.CommitTags`): up to 8 refs newest first, and how many more. */
export interface CodeCommitTags {
  refs: string[];
  more?: number;
}

/** The tags naming each commit an answer names (`gitlet.TagMarks`); an absent `tagged` is unknown, never "no tags". */
export interface CodeTagMarks {
  commits?: Record<string, CodeCommitTags>;
}

/** One tag of a `code_tags` page (`gitlet.TagRow`): its object, what it peels to, and git's creatordate. */
export interface CodeTagRow {
  ref: string;
  oid: string;
  type: "commit" | "tag" | "tree" | "blob" | (string & {});
  peeled: string;
  peeled_type: "commit" | "tag" | "tree" | "blob" | (string & {});
  date?: string;
  /** A date past the year 9999, in unix seconds, which `date` cannot carry. */
  date_unix?: number;
}

/** One page of a repository's tags, newest first (`gitlet.TagsAnswer`); `total` counts every tag. */
export interface CodeTagsAnswer {
  tags: CodeTagRow[] | null;
  total: number;
}

/** A change as a row about it names it (`gitlet.ChangeName`): its repository, reference, title and state. */
export interface CodeChangeName {
  repo: string;
  ref: string;
  title: string;
  state: CodeChangeState;
}

/** A check rollup's one word (`gitlet.CheckRollupState`), the first that holds, in this order. */
export type CodeCheckRollupState =
  "failing" | "running" | "pending" | "cancelled" | "passed" | (string & {});

/** How many checks' latest attempts are in each state (`gitlet.CheckCounts`); `other` a state a later build records. */
export interface CodeCheckCounts {
  queued?: number;
  running?: number;
  passed?: number;
  failed?: number;
  errored?: number;
  cancelled?: number;
  skipped?: number;
  other?: number;
}

/** One check that did not pass (`gitlet.FailingCheck`). */
export interface CodeFailingCheck {
  name: string;
  state: (typeof CHECK_STATES)[number] | (string & {});
  required?: boolean;
}

/**
 * Where a set of checks stands (`gitlet.CheckRollup`): each check's latest
 * attempt of one commit for one branch, judged as the merge gate judges a
 * check.
 */
export interface CodeCheckRollup {
  state: CodeCheckRollupState;
  counts: CodeCheckCounts;
  /** How many of the checks are required, and how many of those passed or were skipped: "Passed 2 of 2". */
  required: number;
  required_passed: number;
  last_ended?: string;
  running_since?: string;
  /** Required first, then by name; `failing_more` counts the rest. */
  failing?: CodeFailingCheck[];
  failing_more?: number;
  /** The commit holds more checks for the branch than a rollup reads: the counts are of those it read. */
  more?: boolean;
}

/** Where a commit's checks stand for one branch (`gitlet.TargetChecks`). */
export interface CodeTargetChecks extends CodeCheckRollup {
  /** The branch, in full: `refs/heads/main`. */
  target: string;
}

/** One approval of the merged revision a merge's gate names (`gitlet.GateApproval`). */
export interface CodeGateApproval {
  handle: string;
  kind: CodePartyKind;
  revision: number;
}

/** A merge's gate as the rows keep it (`gitlet.LandingGate`), on a commit's page alone. */
export interface CodeLandingGate {
  approvals?: CodeGateApproval[];
  approvals_more?: boolean;
  /** The commit the gate's checks ran on, and where they stand; both absent where no attempt is kept. */
  checks_on?: string;
  checks?: CodeCheckRollup;
  /** No attempt is kept and the merged revision was pushed over 30 days ago: its checks may have been swept. */
  gone?: boolean;
}

/** A change as a commit names it, with how it landed once merged (`gitlet.ChangeLanding`). */
export interface CodeChangeLanding extends CodeChangeName {
  merge_oid?: string;
  merged_at?: string;
  merged_via?: "push" | "direct" | "queue" | (string & {});
  merged_by?: string;
  merged_by_kind?: CodePartyKind;
  /** A person's reason for merging past the gate, on a commit's page alone. */
  override_reason?: string;
  /** The gate it merged through, on a commit's page alone. */
  gate?: CodeLandingGate;
}

/** What a history page draws beside one commit (`gitlet.CommitMark`). */
export interface CodeCommitMark {
  commit: string;
  checks?: CodeTargetChecks[];
  checks_more?: boolean;
  merged?: CodeChangeLanding[];
  heads?: { change: CodeChangeLanding; n: number }[];
  more?: boolean;
}

/** `code_commit_marks`: the marks of up to 100 commits, in the order they were named. */
export interface CodeCommitMarksAnswer {
  commit_marks?: CodeCommitMark[];
  position: LogPosition;
  level: ReadLevel;
}

/** A counts read's parts, each absent where not asked (`gitlet.Counts`). */
export interface CodeCounts {
  changes?: CodeChangeCounts;
  repos?: CodeRepoKindCounts;
  /** The live entries of the scope's merge queues, counted when read; `more` where the count stopped at its bound. */
  queue?: { live: number; more?: boolean };
}

/** `code_counts`: a scope's counts, the parts it was asked. */
export interface CodeCountsAnswer {
  counts?: CodeCounts;
  position: LogPosition;
  level: ReadLevel;
}

/**
 * `code_commit`: one commit by its whole id (`queries.CodeCommit`) — as the
 * history lists it, the push that introduced it (by the Gitlet node's index, and
 * that push's row where the history still holds it) and the changes it
 * belongs to: those whose merge it is and the revisions it heads.
 */
export interface CodeCommitAnswer {
  repo: string;
  commit: CodeLogCommit;
  pushed_by?: CodePushedBy;
  push?: CodePushRow;
  coverage?: CodeCoverage;
  merged?: CodeChangeLanding[];
  revisions?: { change: CodeChangeLanding; n: number }[];
  more?: boolean;
  position: LogPosition;
  level: ReadLevel;
  tagged?: CodeTagMarks;
}

/** One live entry of a branch's merge queue (`gitlet.QueueRow`), in queue order. */
export interface CodeQueueRow {
  repo_id: string;
  repo: string;
  entry_id: string;
  target_ref: string;
  change_id: string;
  /** Its change's number on its repository: `web!42`'s 42. */
  number: number;
  /** Its change's title and source branch: absent from an older build's answer. */
  title?: string;
  source_ref?: string;
  /** Its place in its branch's queue, from 1. */
  place: number;
  seq: LogPosition;
  head_oid: string;
  method: string;
  delete_source?: boolean;
  close_task?: boolean;
  enqueued_by: CodeParty;
  enqueued_operator?: string;
  state: (typeof QUEUE_STATES)[number] | (string & {});
  /** The train and the candidate testing it, and the commit the candidate built of it: absent until one takes it. */
  train?: string;
  candidate_id?: string;
  commit_oid?: string;
  enqueued_at: string;
}

/** One candidate a merge queue built (`gitlet.CandidateRow`): a train's merge of its entries onto `base_oid`. */
export interface CodeCandidateRow {
  repo_id: string;
  candidate_id: string;
  target_ref: string;
  train: string;
  ordinal: number;
  base_oid: string;
  tip_oid: string;
  entries: { entry_id: string; commit: string }[];
  pack_id?: string;
  state: string;
  position: LogPosition;
}

/**
 * One entry a queue put out lately (`gitlet.EjectedRow`): the change, who
 * enqueued it, why, and the required checks that failed on what it was tested
 * in, and the train they failed on, or the paths its merge conflicted on.
 */
export interface CodeEjectedRow {
  repo_id: string;
  repo: string;
  entry_id: string;
  target_ref: string;
  change_id: string;
  number: number;
  /** Its change's title and source branch: absent from an older build's answer. */
  title?: string;
  source_ref?: string;
  head_oid: string;
  enqueued_by: CodeParty;
  /** How it was to land, what a re-queue sends; absent from an older build's answer, which answers neither flag. */
  method?: string;
  delete_source?: boolean;
  close_task?: boolean;
  reason: string;
  checks?: string[];
  paths?: string[];
  enqueued_at: string;
  ejected_at: string;
  /**
   * The train its checks failed on: its run is code_check at commit_oid for
   * target_ref. Absent on every other ejection and from an older build.
   */
  tested_in?: CodeEjectionTrain;
}

/**
 * `code_queue`: a page of the live entries of merge queues, in queue order,
 * beside a named repository's trains and — on its first page — what its
 * queues put out in the last day, and every repository's trains and
 * ejections where `trains=true` asks.
 */
export interface CodeQueueAnswer {
  queue?: CodeQueueRow[];
  trains?: CodeCandidateRow[];
  ejected?: CodeEjectedRow[];
  /** How many entries the queues the caller reads put out in the last day, where `trains=true` asked. */
  ejected_total?: { total: number; more?: boolean };
  next?: string;
  position: LogPosition;
  level: ReadLevel;
}

/**
 * One attempt of one check of one commit, checked for one branch
 * (`gitlet.CheckRow`): its key, where it stands, what it was checking, and what
 * its queue, its run and its ending say.
 */
export interface CodeCheckRow {
  repo_id: string;
  /** Its repository's name, which every link to it takes: absent only on a box admission's read. */
  repo?: string;
  oid: string;
  /** The branch it was checked for, in full: `refs/heads/main`. */
  target: string;
  name: string;
  attempt: number;
  state: (typeof CHECK_STATES)[number] | (string & {});
  purpose?: (typeof CHECK_PURPOSES)[number] | (string & {});
  change_id?: string;
  revision?: number;
  candidate_id?: string;
  entry_id?: string;
  /** The change the attempt judges, on a standing listing alone: absent elsewhere, on a tip's attempt, and from an older build. */
  change?: CodeChangeName;
  /** That change's branch, and the head it was checked at: a candidate's entry's, or a head's own commit. */
  source_ref?: string;
  change_head?: string;
  base?: string;
  defs_oid?: string;
  /** Whether the branch's protection requires it. */
  required?: boolean;
  timeout_seconds?: number;
  reason?: string;
  runner?: string;
  placement?: string;
  box?: string;
  reporter?: string;
  queued_at?: string;
  started_at?: string;
  finished_at?: string;
  duration_ms?: number;
  exit_code?: number;
  summary?: string;
  failures_omitted?: number;
  url?: string;
}

/** One failure an ending names (`gitlet.CheckFailure`): where, which test, and what it said. */
export interface CodeCheckFailure {
  path?: string;
  line?: number;
  test_id?: string;
  message: string;
}

/** One attempt read whole (`gitlet.CheckDetail`): its row, its definition, its tail, its failures and its log. */
export interface CodeCheckDetail extends CodeCheckRow {
  def?: { name: string; run: string; timeout_seconds: number; paths?: string[] };
  tail?: string;
  /** Its JUnit report's counts; absent where none was read or from an older build. */
  tests?: { total: number; failed?: number; skipped?: number };
  /** Lines of the whole output, the tail's first line's number in it, and whether the tail begins inside that line; absent where uncounted. */
  log_lines?: number;
  tail_first_line?: number;
  tail_cut?: boolean;
  failures?: CodeCheckFailure[];
  log?: { object: string; hash: string; size: number };
}

/** `code_checks`: a page of attempts of checks, newest ended first, or where each stands (`standing`). */
export interface CodeChecksAnswer {
  checks?: CodeCheckRow[];
  /** A standing listing's first page's attempts by state; a state in `at_least` counted to its bound (128). */
  standing_counts?: {
    counts: CodeCheckCounts;
    at_least?: ((typeof CHECK_STATES)[number] | (string & {}))[];
  };
  next?: string;
  position: LogPosition;
  level: ReadLevel;
}

/** `code_check`: one attempt whole. */
export interface CodeCheckAnswer {
  check?: CodeCheckDetail;
  position: LogPosition;
  level: ReadLevel;
}

/** `code_check_log`: one page of the log a failed run kept (`queries.CheckLogPage`). */
export interface CodeCheckLogPage {
  object: string;
  size: number;
  offset: number;
  text: string;
  /** Where the next page starts; absent on the page that reaches the end. */
  next?: number;
}

/** The code questions the dashboard asks, and what each answers. */
export interface CodeQueryMap {
  code_queue: CodeQueueAnswer;
  code_checks: CodeChecksAnswer;
  code_check: CodeCheckAnswer;
  code_check_log: CodeCheckLogPage;
  code_commit_marks: CodeCommitMarksAnswer;
  code_counts: CodeCountsAnswer;
  code_commit: CodeCommitAnswer;
  code_diff: CodeGitAnswer;
  code_tips: CodeGitAnswer;
  code_tags: CodeGitAnswer;
  code_compare: CodeComparisonAnswer;
  code_repos: CodeReposAnswer;
  code_repo: CodeRepoAnswer;
  code_refs: CodeRefsAnswer;
  code_tree: CodeGitAnswer;
  code_find: CodeGitAnswer;
  code_blob: CodeGitAnswer;
  code_log: CodeGitAnswer;
  code_blame: CodeGitAnswer;
  code_tree_commits: CodeGitAnswer;
  code_pushes: CodePushesAnswer;
  code_changes: CodeChangesAnswer;
  code_change: CodeChangeAnswer;
  code_change_routing: CodeChangeRoutingAnswer;
  code_reviews: CodeReviewsAnswer;
  /** Read at no session floor: it answers at the tip it names (`contract/code.ts`). */
  code_search: CodeSearchAnswer;
}

/**
 * `code_reviews`: one reviewer's reviews across the repositories the asker may
 * read, newest first, each naming the change it judged.
 */
export interface CodeReviewsAnswer extends CodePage {
  /** Absent on a page that holds none. */
  reviews?: CodeReviewRow[];
}

export type CodeQueryName = keyof CodeQueryMap;
