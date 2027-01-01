/**
 * The socket's own vocabulary: the push kinds a frame can carry, how much of
 * the activity feed a tab keeps, and the words a seat's state is served in.
 */

/**
 * Every `kind` a frame from `/ws/stream` carries: the pushes, the pushes
 * addressed to a ROOM rather than to every tab (`inbox_changed`, sent only to
 * a socket whose `watch` of that seat was allowed, and `artifact_changed`,
 * `artifact_data` and `artifact_presence`, sent only to the sockets whose
 * `artifact_join` of that artifact was allowed), the company's own chat
 * (`chat_*`, each frame sent only to the viewers its room admits, a person's
 * read state only to their own sockets), the two answers to a query, and the
 * pong.
 *
 * EXACTLY THE ENGINE'S `stream.Kind` CONSTANTS, held both ways by
 * `internal/api/stream`'s push-kind gate. A kind the engine sends that this
 * union does not name is a frame `LiveSocket.onMessage` falls straight
 * through — silently, which is right for a newer peer's kind and wrong for
 * this build's own; one named here that the engine never sends is a dispatch
 * branch nothing can reach.
 */
export type PushKind =
  | "snapshot"
  | "event"
  | "agents"
  | "seats"
  | "executors"
  | "tokens"
  | "budget"
  | "schedules"
  | "org"
  | "tools"
  | "health"
  | "inbox_changed"
  | "artifact_changed"
  | "artifact_data"
  | "artifact_presence"
  | "chat_posted"
  | "chat_edited"
  | "chat_deleted"
  | "chat_reacted"
  | "chat_taken"
  | "chat_room_changed"
  | "chat_membership_changed"
  | "chat_cursor_moved"
  | "chat_presence"
  | "result"
  | "error"
  | "pong";

/**
 * An `inbox_changed` frame's data: one committed batch of a domain's applier
 * moved this seat's inbox — or, with no subject and nothing counted, every
 * watched inbox is to be read again, because the engine switched where that
 * domain's movements come from.
 *
 * EXACTLY THE ENGINE'S `stream.InboxChange`, every key required, held there
 * by `internal/api/stream`'s
 * `TestTheDashboardReadsAnInboxFrameAsTheEngineSendsIt`.
 *
 * IDENTIFIERS AND A COUNT, NEVER CONTENT. The frame says only that the inbox
 * should be asked again; what is in it is read through the inbox questions,
 * which decide who may read it. `unread_delta` is a HINT — it counts the
 * notices the batch wrote, and a redelivery the engine has already collapsed
 * may count one twice — so no screen adds it to a badge.
 */
export interface InboxChange {
  /** The domain whose part of the inbox moved, `tracker`, `code` or `artifacts`, on a movement
   *  and on a re-read alike. Either way the screen re-reads the composed `inbox` question:
   *  `work_inbox` answers the tracker's alone. */
  source: string;
  handle: string;
  unread_delta: number;
  /** The id of the object the newest of those notices was written on: the
   *  task for a task commit, the change for a record about a change, the
   *  PERSON for a `prioritised` notice — whose task the tracker's notice
   *  names as `task`. Empty on a re-read, and always for `artifacts`. */
  subject: string;
  /** The reason that notice was routed under, in its domain's own
   *  vocabulary. Empty on a re-read. */
  reason: string;
}

/**
 * A live call's HEAVY fields, by the version that numbers each — the engine's
 * `livestate.CallDetail`, held there both ways by `internal/api/livestate`'s
 * `TestTheDashboardMergesEveryVersionedField`.
 *
 * An `agents` push carries these only when their version moved since the last
 * push for the same call — they move once a round, once a tool call or once a
 * harness run, while the row is pushed five times a second as a round streams —
 * and names every version always. The store keeps the copy it holds of a field the push left
 * out, and asks for the call whole (`live_call`) when a push names a version
 * newer than the one it holds: the push that moved it was dropped. A field
 * named here that the engine does not version is one a push never leaves out
 * and the merge waits on for ever; one the engine versions that is not named
 * here is a field the merge drops from the screen.
 */
export const LIVE_CALL_DETAIL = {
  prompt: ["prompt", "prompt_messages"],
  response: ["response"],
  narration: ["round_narration"],
  executions: ["tool_executions", "calls_elided", "elided_calls"],
  rounds: ["rounds", "rounds_elided"],
  invocations: ["invocations"],
} as const;

/**
 * Longest activity feed a tab keeps.
 *
 * EXACTLY THE SERVER'S OWN (`livestate.EventFeedLimit`), held there by
 * `internal/api/livestate`'s feed gate, so a reconnect's snapshot neither
 * truncates the feed nor leaves rows the server cannot resend. It is also the
 * limit of what anything derived from the feed can HONESTLY claim to know: a
 * busy company fills it in minutes, and a panel covering an hour has to say
 * where the record actually starts rather than drawing the gap as quiet.
 */
export const MAX_EVENTS = 400;

/**
 * The type of a data node's word that its event log wrote the row of an
 * announced type, once the row can be read (`types.EventRecorded`): pushed as
 * an `event` to the readers of the row it names, and never a feed row. A
 * screen reading that row asks for it again as the word lands, as an open
 * trace asks for its turn (`protocol/store.ts`'s `recorded`). HELD BY
 * `internal/events/types.TestTheDashboardHearsARowsAnnouncedWrite`.
 */
export const RECORDED_EVENT_TYPE = "event_recorded";

/**
 * How long a query waits for its answer ONCE SENT.
 *
 * The clock starts when the frame goes out, not when the query is made, so time
 * spent waiting for a socket is not counted against the server. Ten seconds is
 * far beyond the slowest query's normal latency and still short enough that a
 * screen shows an error rather than an eternal skeleton.
 *
 * THE QUERY FRAME CARRIES IT (`wait_ms`), and the engine stops answering a
 * question once it has passed, so a read this tab gave up on frees the slots it
 * holds rather than running on for nobody.
 *
 * AND LONGER THAN THE ENGINE'S OWN READS BEHIND AN ANSWER, held there by
 * `internal/api`'s `TestTheDashboardWaitsPastEveryReadAQueryWaitsOn`: the
 * `fleet_broker` query asks a member for the metadata group
 * (`engine.BrokerReadWait`), `llm_models` asks a harness for its models' names
 * (`engine.HarnessNamesWait`), and a question about the company's email has
 * `queries.EmailAnsweredWithin`, past which the node says what it waited for.
 * Each may spend that long, and a screen that gave up first would report a slow
 * answer as a failed one.
 */
export const QUERY_TIMEOUT_MS = 10_000;

/**
 * How long a transcript page's query (`executor_session`) waits for its answer
 * once sent: the engine's `executor.TranscriptAnsweredWithin`, held there by
 * `internal/api/queries`'s `TestTheDashboardWaitsPastAPersonsReadOfASession`.
 *
 * THE SLOWEST READ OF WHAT HARNESSES WRITE PLUS ONE SLOT'S WAIT: a person's
 * read at its bounds takes up to 55 s (`password:` lines to the read budget,
 * 49 s measured and a tenth more), and one queued behind every slot waits at
 * most one such read more. A value no harness writes at that density (a
 * password every few bytes) takes 98 s or more, sets no wait, and FAILS CLOSED
 * once it runs past it: the frame carries the wait, so the engine ends the
 * read there, and the screen says it could not be read in time. A screen that
 * stops waiting sooner (left, or another session chosen) cancels the read
 * (`query_cancel`), which stops it then.
 */
export const TRANSCRIPT_QUERY_TIMEOUT_MS = 110_000;

/**
 * How many queries one socket runs at once.
 *
 * EXACTLY THE ENGINE'S OWN (`stream.MaxInFlightQueries`: four, the size of
 * the node's reader pool), held there by `internal/api/stream`'s
 * `TestTheDashboardAsksNoMoreAtOnceThanTheSocketRuns`. Past it the engine stops
 * reading the socket until a query finishes, so a burst a screen asks of its
 * own (Chatlet's link previews, one `chat_unfurls` per message in a
 * transcript and per link in a room's Shared list, `lib/wave.ts`) is bounded
 * to one wave of these: the reads around it then wait behind one read rather
 * than behind several, which is the delay a bound past the socket's would
 * bring back.
 */
export const MAX_IN_FLIGHT_QUERIES = 4;

/**
 * The longest text `colleague{q}` resolves, in UTF-8 bytes.
 *
 * EXACTLY THE ENGINE'S OWN (`queries.ColleagueQueryMax`), held there by
 * `internal/api/queries`'s colleague gate: the engine refuses a longer `q`
 * as `bad_params`, so the command palette sends nothing past it rather than
 * losing the engine's name tiers to a refusal nobody sees.
 */
export const COLLEAGUE_QUERY_MAX = 200;

/**
 * The longest phrase the engine's ranked searches take — `work_search`,
 * `knowledge` and `chat_search` — in UTF-8 bytes.
 *
 * EXACTLY THE ENGINE'S OWN (`knowledge.MaxQueryBytes`), held there by
 * `internal/api/queries`'s search gate: the engine refuses a longer phrase as
 * `bad_params` rather than cutting it, so a screen sends nothing past it and
 * says why — a search box that silently lost its results to a refusal reads as
 * a company with nothing written down.
 */
export const SEARCH_QUERY_MAX = 400;

/**
 * The shortest word the engine's lexical index holds, in UTF-8 bytes.
 *
 * EXACTLY THE ENGINE'S OWN (`textindex.MinTermLength`), held there by
 * `internal/textindex`'s client gate: a word shorter than this is dropped from
 * a query as it is from every message, so a chat search holding no longer word
 * looks for nothing. A screen says so rather than sending it and drawing the
 * empty answer as "nothing matched".
 */
export const SEARCH_TERM_MIN = 2;

/**
 * How far back the turns list reads, in days (`store.MaxTurnDays`): the read
 * clamps a longer window to it, and it is the event store's own retention, so
 * it is as far back as any turn can be read at all. A seat's Turns tab asks
 * for all of it and says so. Held by
 * `internal/api/queries.TestTheTurnsTabSaysTheWindowTheEngineReads`.
 */
export const TURNS_MAX_DAYS = 30;

/**
 * How many artifact rooms one socket is in at once.
 *
 * EXACTLY THE ENGINE'S OWN (`stream.MaxRoomsPerSocket`), held there by
 * `internal/api/stream`'s room gate: the engine refuses a ninth join as
 * `bad_params`, so the socket tells a listener that would be past it at once
 * rather than after a round trip. A tab is looking at one artifact, and at
 * most a handful of its panels are open beside it, so a screen never reaches
 * it.
 */
export const MAX_ARTIFACT_ROOMS = 8;

/**
 * What a seat is doing: the ONE seat-state vocabulary, served on every
 * `agents` row as `activity` and computed by the engine alone
 * (`internal/api/livestate/activity.go`) from the seat's turn, its
 * executor's durable record, its pause, its placement across the fleet and its
 * budget windows. A screen maps it to a tone and a label and derives nothing.
 *
 * EXACTLY THE ENGINE'S `livestate.Activities`, held both ways by
 * `internal/api/livestate`'s seat-state gate.
 */
export type SeatActivity = "working" | "needs" | "stopped" | "idle";

/**
 * Why a `stopped` seat cannot take work — `stopped_reason`, null on a seat that
 * is not stopped. EXACTLY THE ENGINE'S `livestate.StoppedReasons`, held by the
 * same gate.
 */
export type StoppedReason = "paused" | "unplaced" | "budget" | "provider" | "ending";
