/**
 * The fleet's broker, its object store and the nodes that take no work, as the
 * engine bounds them: the kinds a node's broker can be and the disagreements
 * named between the two records of its membership, how long a removal may take,
 * why a node is away and how far it has got, how far one is that somebody
 * removed and one that joins, the states of the object store's report, and what
 * its audit finds of a file; what a node keeps on its machine's volumes, and how
 * far back its history is read at once.
 *
 * Each is a COPY of something the engine owns, because this is a separate
 * build that cannot import a Go identifier — held to the engine's in both
 * directions by `internal/api`'s `broker_client_test.go`, `objects_test.go` and
 * `fleetreference_test.go`, and by `internal/api/queries`. What is done with
 * them is behaviour, and lives in `protocol/broker.ts` and the Settings
 * screens.
 */

/**
 * How a node's broker takes part in the fleet's — `placement.BrokerKind`, as
 * `String()` renders it.
 *
 * `unknown` IS A VALUE, not an absence: a presence advertising a kind this build
 * does not know (a newer build's) is rendered `unknown` so the cell is never
 * empty — an empty cell reads as nothing to look at, and this one is counted
 * as a member wherever that is the safe reading.
 */
export const BROKER_KINDS = ["member", "leaf", "client", "unknown"] as const;

/**
 * The disagreements between the two records of the broker's membership —
 * `engine.BrokerFindingKinds`.
 */
export const BROKER_FINDING_KINDS = ["dead_member", "not_in_group", "unknown_kind"] as const;

/**
 * How long a removal's request may take before the dialog gives up on it.
 *
 * THREE MINUTES AND TEN SECONDS, the command line's own wait and for its
 * reason: the node bounds the whole removal by one deadline
 * (`engine.BrokerRemoveWait`, two minutes and eleven seconds) — the carrying
 * member's own commit budget and one round trip for its answer — and a minute
 * more covers the node listing the fleet and reaching the member. A dialog
 * that gave up first would report a removal the group went on to commit as
 * failed.
 */
export const BROKER_REMOVE_TIMEOUT_MS = 190_000;

/** What a node can be told, `engine.NodeOps`: each is its route's own word. */
export const NODE_OPS = ["restart", "drain", "stop", "start"] as const;

/**
 * How long an order to a node may take before the dialog gives up on it: past
 * `engine.NodeOrderWait`, which bounds what the node answering spends on it, by the
 * command line's own margin. One that gave up first would report an order the node
 * went on to follow as unanswered.
 */
export const NODE_ORDER_TIMEOUT_MS = 32_000;

/**
 * Why a node takes no work now, `coord.AwayReasons`: it goes down and is started
 * again, because it was told to or because its engine failed, it was told to take
 * none and go on serving, it was stopped, by somebody or by what runs it, or what
 * runs it started it.
 */
export const AWAY_REASONS = ["restart", "drain", "stop", "start"] as const;

/**
 * How far it has got, `coord.AwayStates`, in the order a restart passes them:
 * its work finishes, it runs nothing, it waits until the fleet can spare it, its
 * process has ended, and its next one is starting, runs and takes no work yet, or
 * couldn't start. A node that somebody stopped ends in the last, and stays there until
 * somebody starts it.
 */
export const AWAY_STATES = [
  "draining",
  "drained",
  "waiting",
  "gone",
  "starting",
  "joining",
  "failed",
  "stopped",
] as const;

/** What keeps a node's engine from running, `engine.AwayFailure`. */
export interface AwayFailure {
  /** What it ended on, in its own words. */
  error: string;
  /** Its release, absent where no process of one could be started. */
  version?: string;
  /** How many failed in a row, and when the first of them did. */
  tries: number;
  since: string;
  /** When the node starts the next one, absent where what runs the node does. */
  next_try?: string;
}

/** One such node, `engine.AwayNode`. */
export interface AwayNode {
  node: string;
  /** What the fleet's broker counts it by where it is a voter. */
  peer: string;
  /** One of [AWAY_REASONS], a string so that a newer node's is still shown. */
  reason: string;
  /** One of [AWAY_STATES], likewise. */
  state: string;
  /** Who asked, absent where nobody did: what runs the node stopped it. */
  by?: string;
  by_kind?: string;
  operator_id?: string;
  /** When it was told. */
  since: string;
  /** How much work a draining node still runs. */
  in_flight: number;
  /** What a drained one waits for, in the engine's words. */
  waits?: string;
  /** From the first start that failed until one that doesn't. */
  failed?: AwayFailure;
  /**
   * It was to be back by now, and holds nobody up any longer; or it is stopped and
   * nothing answers for it any more, so that only its machine can start it.
   */
  overdue: boolean;
  /** What its next start can cost, for whoever stops or starts it: a sentence's words with no end. */
  warning?: string;
}

/**
 * How far a node's removal is, `coord.RemovalSteps`, in order: other nodes are given what
 * only it would take with it, it finishes its work and goes down, the others are told to
 * count on it no more, and it is out. And the one of a node that somebody has back, until
 * it counts again.
 */
export const REMOVAL_STEPS = ["moving", "stopping", "leaving", "out", "returning"] as const;

/**
 * What a removal can be told to go without, `coord.RemovalLosses`, each by its field below and the
 * request's own parameter: a role that no other node has, of a node that runs, and with one that is
 * down and won't start again what nothing else has a copy of, or it had read and no log holds.
 */
export const REMOVAL_LOSSES = ["without_roles", "without_copies"] as const;

/**
 * How long a request about a node's removal may take before the dialog gives up on it: past
 * `engine.NodeRemovalWait`, by the margin that [NODE_ORDER_TIMEOUT_MS] has and for its reason.
 */
export const NODE_REMOVAL_TIMEOUT_MS = 40_000;

/** A node that somebody removed, or has back, `engine.NodeRemovalView`. */
export interface NodeRemoval {
  node: string;
  /** One of [REMOVAL_STEPS], a string so that a newer node's is still shown. */
  step: string;
  /** Who asked for it, or has hurried it or had it go without something since. */
  by: string;
  by_kind: string;
  operator_id?: string;
  /** When it was asked for. */
  at: string;
  /** Its work isn't waited for. */
  now: boolean;
  /** Which of [REMOVAL_LOSSES] there was, and is given up. */
  without_roles: boolean;
  without_copies: boolean;
  /** It went, and stays down until somebody has it back, whatever starts it. */
  stays_out: boolean;
  /** How many copies of the broker's streams others are still to be given. */
  copies: number;
  /** When it last came any further. */
  since: string;
  /** What it waits for since, in a sentence's words with no end. */
  waits?: string;
  /** Which of [REMOVAL_LOSSES] has it go past that, where one does. */
  unless?: string;
  /** Another node, whose removal comes first. */
  behind?: string;
}

/** What asking for a removal is answered with, or for a check of it, `engine.NodeRemovalSaid`. */
export interface NodeRemovalSaid {
  /** As it stands, or for a check as it would be. */
  removal: NodeRemoval;
  /** It was under way already, and nothing below is said of it but what it goes without. */
  again: boolean;
  /** The node's engine runs, and finishes its work before it goes. */
  runs: boolean;
  /** What the copies hold that others are to be given. */
  bytes: number;
  /** What to know beforehand, a sentence each. */
  warnings: string[];
}

/**
 * How far a server is that joins with a code, `nodejoin.Steps`, in order: none has asked with it
 * yet, one has and waits for somebody, it was let in, and it has its settings. And the one of a
 * server that was turned away.
 */
export const JOIN_STEPS = ["open", "asked", "approved", "given", "refused"] as const;

/** What a machine that asks to join says of itself, `nodejoin.Machine`: NOTHING CHECKED IT. */
export interface JoinMachine {
  name: string;
  /** As Go names them: "linux", "arm64". */
  system: string;
  arch: string;
  /** 0 where it couldn't tell, as the bytes of its memory. */
  cores: number;
  memory: number;
  /** Of Crewlet there. */
  version: string;
}

/** A server that joins, `engine.NodeJoinView`. */
export interface NodeJoin {
  /** Of its code, which it doesn't tell. */
  id: string;
  /** One of [JOIN_STEPS], a string so that a newer node's is still shown. */
  step: string;
  /** Who made the code, or has decided since, and when. */
  by: string;
  by_kind: string;
  operator_id?: string;
  at: string;
  /** When it is over by itself. */
  until: string;
  /** Who asked with the code, from which address, and when it first did. */
  machine?: JoinMachine;
  from?: string;
  asked_at?: string;
  /** What its own screen shows too, by which a person knows it again. */
  characters?: string;
  /** What it was let in as, or while it waits an id that is free, where one could be told. */
  node?: string;
}

/** What asking for a code is answered with, `engine.NodeJoinStarted`. */
export interface NodeJoinStarted {
  join: NodeJoin;
  /** The line to run there: it asks at `address` with `code`. In no other answer. */
  command: string;
  address: string;
  code: string;
  /** What would keep a server from joining, or from its work then, a sentence each. */
  warnings: string[];
}

/**
 * How far a company's growth from one server to three is, `coord.FleetGrowthSteps`, in order: the
 * two others get ready, the one that has the data goes down for it to move, and all three keep it.
 * And the one of a growth that came to nothing.
 */
export const FLEET_GROWTH_STEPS = ["preparing", "moving", "done", "failed"] as const;

/**
 * How long the look at a growth may take before the dialog gives up on it: past
 * `engine.FleetGrowthLookWait`, by an order's own margin.
 */
export const FLEET_GROWTH_TIMEOUT_MS = 92_000;

/** One of the three, `coord.FleetGrowthServer`. */
export interface FleetGrowthServer {
  node: string;
  /** Where the others reach it, "" in a look that found no such address. */
  address: string;
}

/** A growth as it is on record, `engine.FleetGrowthView`. */
export interface FleetGrowth {
  id: string;
  /** The server that had the data alone. */
  keeper: string;
  servers: FleetGrowthServer[];
  /** Where the three listen for each other. */
  port: number;
  /** Nobody waits for the agents' work on them. */
  now: boolean;
  by: string;
  by_kind: string;
  operator_id?: string;
  at: string;
  /** One of [FLEET_GROWTH_STEPS], a string so that a newer node's is still shown. */
  step: string;
  since: string;
  /** What it waits for, and what it failed by, each a sentence's words with no end. */
  waits?: string;
  why?: string;
}

/** What a growth comes to, `engine.FleetGrowthSaid`. */
export interface FleetGrowthSaid {
  ready: boolean;
  /** What is in the way, and what to know beforehand, a sentence each. */
  whys: string[];
  warnings: string[];
  servers: FleetGrowthServer[];
  port: number;
  bytes: number;
  still_seconds: number;
}

/** What beginning one is answered with, `engine.FleetGrowthStarted`. */
export interface FleetGrowthStarted {
  growth: FleetGrowth;
  /** It was under way already. */
  again: boolean;
  warnings: string[];
  still_seconds: number;
}

/**
 * Which of the three things the object collector's record was when the fleet
 * view read it — `queries.ObjectsStates`. `not_yet` is a fleet whose collector
 * has not finished a pass; `unavailable` a record the coordination store
 * would not give up.
 */
export const OBJECTS_STATES = ["unavailable", "not_yet", "reported"] as const;

/**
 * What the object collector's audit found of a file it cannot count on
 * reading — `collect.Findings`. Each sends an operator somewhere different:
 * `missing` (the store answered twice that it holds nothing under the file's
 * object) to a backup, `damaged` (it holds it at another size or digest, or as
 * nothing it can read) to the store's own repair, and `unanswered` (it failed
 * twice to answer for it while it answered for the rest) to the store's
 * health.
 */
export const OBJECT_FINDINGS = ["missing", "damaged", "unanswered"] as const;

/**
 * How often the object collector runs each pass, in seconds: a collection
 * every `collect.CollectInterval` and an audit every `collect.AuditInterval`.
 * File storage draws each pass's cadence from these.
 */
export const OBJECT_COLLECT_INTERVAL_SECONDS = 3600;
export const OBJECT_AUDIT_INTERVAL_SECONDS = 86400;

/** How long a stretch of a machine's history one answer is of: `advisordomain.MachineWindows`. */
export const MACHINE_WINDOWS = ["hour", "day", "week", "month"] as const;

/** What a node keeps in a directory it writes to: `machine.Holdings`. */
export const MACHINE_HOLDINGS = [
  "store",
  "snapshots",
  "stream",
  "git_cache",
  "boxes",
  "harnesses",
  "backups",
  "temp",
] as const;

/** The processors the node may use, and how many of them were busy. */
export interface MachineCPU {
  /** A fraction where a quota on the node makes it one. */
  cores: number;
  /** Whether that is less than what the machine has. */
  limited: boolean;
  used?: number;
  /** Shares of their time, 0 to 1: idle for a disk, and taken by their host. None under a quota. */
  iowait?: number;
  steal?: number;
  /** Over 1, 5 and 15 minutes. The machine's alone. */
  load_average?: [number, number, number];
}

/** The memory the node may use, in bytes. */
export interface MachineMemory {
  total_bytes: number;
  /** A file cache the kernel can drop is not in it. */
  used_bytes: number;
  /** What the node may still take: less than the rest where others have taken some of its limit. */
  available_bytes: number;
  /** Whether the total is a limit rather than what the machine has. */
  limited: boolean;
  /** 0 on a machine with no swap. */
  swap_total_bytes?: number;
  swap_used_bytes?: number;
}

/** The share of the time, 0 to 1, some work stood waiting for each. */
export interface MachinePressure {
  cpu?: number;
  memory?: number;
  io?: number;
}

/** How much of the machine something uses. */
export interface MachineShare {
  /** How many processors it kept busy. */
  cores?: number;
  /** The memory it alone holds, file cache not in it. */
  memory_bytes?: number;
}
