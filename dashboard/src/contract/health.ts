import type { Coverage } from "./coverage.ts";

/**
 * The alarm table as a public health body carries it: how many are firing and
 * which has stood longest. `api.HealthAlarms` in Go, held member for member by
 * the same gate as `EngineHealth`.
 *
 * A COUNT AND ONE NAME, never the rows: the envelope is public, and what each
 * alarm measured is the operator-only `work_retention` answer.
 */
interface HealthAlarms {
  /** How many alarms are firing. Zero is a real zero: the table was evaluated. */
  count: number;
  /**
   * The alarm that has been firing LONGEST — the condition that has gone
   * unanswered longest, since the engine's table asserts no severity of its
   * own. Absent when nothing is firing.
   */
  worst?: string;
  /** That alarm's title in a company owner's words; absent beside an absent `worst`. */
  worst_title?: string;
}

/**
 * The object store's half of a health body: `api.HealthObjects` in Go, held
 * member for member by the same gate as `EngineHealth`.
 */
interface HealthObjects {
  /**
   * `available` where an upload may go straight to the S3 bucket on a
   * presigned put, or `unavailable (<reason>)`: the broker's own bucket, or a
   * provider the boot probe could not prove enforces the checksum and the
   * If-None-Match condition. Unavailable is no fault: every upload then
   * streams through the engine.
   */
  direct_upload: string;
}

/**
 * What the issuer is asked again about, in sign-ins: `api.HealthIssuerChecks` in Go,
 * held member for member by the same gate as `EngineHealth`.
 */
interface HealthIssuerChecks {
  /** How many have a live session. */
  sign_ins: number;
  /** How many of them the issuer has not confirmed for over an hour. */
  unanswered: number;
  /** How many the issuer can't be asked about, no refresh token being kept. */
  unasked: number;
  /** How many of its answers the coordination store hasn't taken, for which nobody else is asked about. */
  unkept: number;
  /** How many haven't been confirmed for over an hour, while no node has got through them for as long. */
  waiting: number;
  /** What to do where some wait, or can't be asked about; absent where none is so. */
  detail?: string;
}

/**
 * A node's last concluded apply attempt: `api.ConfigAttempt` in Go, held member
 * for member by the same gate as `EngineHealth`.
 */
export interface ConfigAttempt {
  /** The epoch the node attempted. */
  epoch: number;
  /**
   * The revision it attempted at that epoch: an epoch number names two
   * revisions once a rebuilt coordination store has restarted the count.
   */
  revision_id: string;
  /**
   * `ok`, `error` (refused, still serving the epoch before), or `degraded`
   * (refused after part of the company had already been rebuilt). A value a
   * newer engine adds arrives as itself.
   */
  status: "ok" | "error" | "degraded" | (string & {});
}

/**
 * A node's engine that can't run: `api.EngineFailed` in Go, held member for
 * member by the same gate as `EngineHealth`. Never why it failed, which the
 * engine tells its own administrators alone.
 */
export interface EngineFailed {
  /** How many engines have failed in a row. */
  tries: number;
  /** When the first of them did. */
  since: string;
  /** When the next one is started. */
  next_try: string;
}

/**
 * A node that somebody stopped: `api.EngineStopped` in Go, held member for member
 * by the same gate as `EngineHealth`. Never who did, which the node tells its own
 * administrators alone.
 */
export interface EngineStopped {
  /** When it was told to stop. */
  since: string;
}

/**
 * What a node says about itself: the `health` push, which is `api.Health` in
 * Go, WHOLE — in the snapshot and on every five-second tick. There is no query
 * for it any more; read it with `useEngineHealth()`.
 *
 * EVERY JSON TAG ON THAT STRUCT IS A MEMBER HERE AND NOTHING ELSE IS, held by
 * `internal/api.TestTheDashboardDeclaresExactlyTheHealthTheEngineReports` —
 * and a field the engine omits when empty is optional here, because a required
 * member the wire can leave out is a claim the type cannot keep. The two this
 * interface was missing, `stall_lag_seconds` and `unproven_seconds`, are the
 * two an operator most needs before a node restarts itself, and neither could
 * reach a screen while nothing declared them.
 *
 * EVERY MEMBER THE STRUCT ALWAYS SENDS IS REQUIRED HERE. A member a LATER
 * build adds is declared optional by that build, never required: every node
 * serves the bundle it embeds, so behind a load balancer a newer bundle can
 * open its socket to a node still running this one, and its screens have to
 * say "unknown" for what this node does not send rather than read
 * `undefined` as a value.
 */
export interface EngineHealth {
  status: string;
  /**
   * How far a STARTING node's boot has got — `recovering`, then `preparing` —
   * beside `status: "starting"`. Only `/health` answers it, before the node
   * serves anything else; every body that reaches a dashboard comes from a node
   * that is serving, so its boot is over and this is absent.
   */
  phase?: "recovering" | "preparing" | (string & {});
  /**
   * The engine that can't run, beside `status: "engine_failed"`: what stands in
   * for it answers this body until the next one is started. Absent for the
   * reason `phase` is.
   */
  failed?: EngineFailed;
  /**
   * That somebody stopped the node, beside `status: "engine_stopped"`: what stands in
   * for its engine answers this body until somebody starts one. Absent for the reason
   * `phase` is.
   */
  stopped?: EngineStopped;
  node: string;
  configured: boolean;
  version: string;
  /**
   * When this node's ENGINE started, which is when the node started: the API
   * is served inside the engine's process, and the fleet view reports the same
   * instant for this node.
   */
  started_at: string;
  queue: string;
  clients: number;
  /**
   * How far back the event log can be read, in SECONDS: the hard bottom of
   * paging, past which every page is empty for ever.
   *
   * `store.EventHistory` is the only thing that decides it, and three screens
   * restated it as literal copy ("the store keeps 30 days") while nothing on
   * the wire carried it — so a change to the retention would have left all
   * three lying with nothing to catch it, and a reader told the wrong floor
   * stops paging early. Seconds rather than days, because a client that
   * re-derives the unit is a second place it can be wrong; the sentence is
   * `eventHistoryLabel` in `lib/format.ts`.
   */
  event_history_seconds: number;
  /**
   * How far back a NAMED spend window can reach, in SECONDS: the replicated
   * usage domain's own history, which is not the event log's. A spend chart
   * states this floor, never `event_history_seconds` — the two answer "can I
   * still chart that month" and "can I still open that turn".
   */
  spend_history_seconds: number;
  in_flight: number;
  shutting_down: boolean;
  posture: string;
  applied_epoch: number;
  /**
   * This node's last concluded apply attempt: the epoch, the revision it tried
   * at that epoch, and how that went (`ok`, `error`, `degraded`). ABSENT before
   * this process has concluded one. It is what tells a refusal from an apply
   * still running, which `applied_epoch` cannot: a failed attempt leaves that
   * where it was. Never the reason — why a node refused is the fleet's
   * `config_error`, Admin's.
   */
  config_attempt?: ConfigAttempt;
  /** The handles THIS node currently holds. */
  seats: string[];
  /**
   * Each identity duty this node armed (the retention sweep) mapped to the
   * interval it runs at, in seconds; `{}` on a node that armed none, which is
   * how an operator tells a duty that never runs from one that finds nothing.
   */
  identity_duty_seconds: Record<string, number>;
  /**
   * How far behind this node's watched duty is, in seconds, present only
   * while it is behind at all: once its last beat is older than the beat
   * interval it keeps (a second at the shipped lease TTL), which is a missed
   * beat, and then the whole time since that beat. It climbs towards the seat
   * lease TTL, at which the watchdog ends the process, so a node degrading
   * shows here before the restart rather than only afterwards in its exit
   * code. Absent on a node whose duty is on its beat.
   */
  stall_lag_seconds?: number;
  /**
   * Each seat stranded by a teardown that could not be proven, mapped to how
   * long it has been stranded in seconds — present only while one is.
   */
  unproven_seconds?: Record<string, number>;
  /**
   * Whether the company has its FIRST PERSON: `ready`, `unclaimed`, or
   * `unknown` where this node cannot read its identity estate — never folded
   * into `unclaimed`, which would tell an operator to invite a founder into a
   * company that has one. Absent where the API was wired with no identity
   * seam. A value a newer engine adds arrives as itself.
   */
  identity?: "ready" | "unclaimed" | "unknown" | (string & {});
  /**
   * How many nodes hold a presence lease — the fleet this node's fan-outs
   * divide their work by. ABSENT WHEN THE PRESENCE READ FAILED, never 0: say
   * "node count unavailable" (`nodeCountLabel` in `lib/format.ts`).
   */
  nodes?: number;
  /**
   * This node's standing alarms, from the one evaluation the engine's gauge and
   * alarm log lines come from. Absent before that evaluation first runs and on
   * a node running no state log — neither has looked, which is not healthy.
   */
  alarms?: HealthAlarms;
  /**
   * Which nodes this node's live projection was seeded from at boot — the
   * feed, the spend window and each seat's last turn every screen starts from.
   * Absent until the seed has run.
   */
  seeded_from?: Coverage;
  /**
   * What this node's object store offers beyond streaming bytes through the
   * engine. Absent on a node running no object store.
   */
  objects?: HealthObjects;
  /**
   * How the OpenID Connect issuer's hourly word on the sign-ins through it stands.
   * Absent on every node but the one that asks the issuer.
   */
  issuer_checks?: HealthIssuerChecks;
}
