/**
 * What goes on inside a node, as it says itself: what it logged, what runs on its machine,
 * and what its engine is busy with.
 *
 * Each is a COPY of something the engine owns, held to the engine's in both directions by
 * `internal/api`'s `nodelooks_client_test.go`.
 */

import type { MachineCPU, MachineMemory, MachinePressure, MachineShare } from "./fleet.ts";

/** The levels a node's log is asked for by, the least first: `nodelog.Levels`. */
export const NODE_LOG_LEVELS = ["info", "warn", "error"] as const;

/** What a node's log holds of a window, on the node's own clock: `node_log`. */
export interface NodeLogAnswer {
  node: string;
  since: string;
  until: string;
  /** The oldest line there is: none where the log holds nothing yet. */
  kept_since?: string;
  /** The worst level first, then the most lines, and at most 25 of `names_total`. */
  names: NodeLogName[];
  names_total: number;
  /** How many lines the window holds, listed or not. */
  total: number;
  /** The newest first. */
  lines: NodeLogLine[];
  /** The `until` that goes on with the lines before these: none where there are none. */
  next?: string;
}

/** The lines of one name in a window. */
export interface NodeLogName {
  name: string;
  component: string;
  /** One of [NODE_LOG_LEVELS]. */
  level: string;
  lines: number;
  first: string;
  last: string;
}

export interface NodeLogLine {
  at: string;
  /** One of [NODE_LOG_LEVELS]. */
  level: string;
  /** The part of the engine that logged it, and the line's fixed name. */
  component: string;
  name: string;
  /** What failed, in the words of whoever answered so. */
  error?: string;
  /** What the engine says of that. */
  detail?: string;
  /** All else it says, as `key=value`. */
  said?: string;
}

/** Whose a program on a node's machine is, `machine.Owners`. */
export const PROGRAM_OWNERS = ["engine", "box", "kernel", "other"] as const;

/** What an answer about a machine's programs may be unable to show, `machine.EveryUnseen`. */
export const PROGRAMS_UNSEEN = ["other_users", "outside_this_container", "boxes"] as const;

/** What runs on a node's machine, watched for some seconds until `at`: `node_programs`. */
export interface NodeProgramsAnswer {
  node: string;
  at: string;
  seconds: number;
  /** The whole machine's figures of the same time. */
  cpu?: MachineCPU;
  memory?: MachineMemory;
  pressure?: MachinePressure;
  /** Those that take most of it, the most first. */
  programs: NodeProgram[];
  /** All others together. */
  rest?: NodeProgramsRest;
  /** Each one of [PROGRAMS_UNSEEN]. */
  unseen?: string[];
}

/** Every process of one name that is one owner's. */
export interface NodeProgram extends MachineShare {
  name: string;
  /** One of [PROGRAM_OWNERS]. */
  of: string;
  /** The box it runs in, and the agent and turn or the check that has it, as far as the node knows. */
  box?: string;
  agent?: string;
  turn_id?: string;
  check?: string;
  /** Who another program runs as. */
  user?: string;
  /** How many processes, and since when the oldest runs. */
  count: number;
  since: string;
  swapped_bytes?: number;
  /** How many of their threads waited for a disk. */
  waiting_for_disk?: number;
  read_bytes_per_second?: number;
  written_bytes_per_second?: number;
}

interface NodeProgramsRest extends MachineShare {
  programs: number;
  count: number;
}

/** What a node's engine did for some seconds until `at`: `node_profile`. */
export interface NodeProfileAnswer {
  node: string;
  at: string;
  seconds: number;
  /** How many processors it kept busy, and how many it may at once. */
  cores: number;
  cores_allowed: number;
  /** `busy`, what went into all other places and what into collecting garbage make up `cores`. */
  busy: ProfileBusy[];
  elsewhere_cores: number;
  collecting_cores: number;
  /** How long work that was ready waited for a processor: none where none did. */
  waited_to_run?: ProfileWaits;
  locks: ProfileLocks;
  goroutines: ProfileGoroutines;
  memory: ProfileMemory;
}

/** A place in the code, which every list of a profile is of. */
export interface ProfilePlace {
  /** Whose the functions are where none is Crewlet's: the package they are in. */
  of?: string;
  /** The functions that led there, each called by the one before. */
  path: string[];
  /** The first function of somebody else's that the last of them called. */
  in?: string;
}

export interface ProfileBusy extends ProfilePlace {
  cores: number;
}

/** Half of the waits took `half_ms` at most, and 99 of a hundred `p99_ms`. */
interface ProfileWaits {
  half_ms: number;
  p99_ms: number;
}

/** The locks that were let go meanwhile, and how long others had waited for them together. */
interface ProfileLocks {
  waited_seconds: number;
  held: ProfileHeld[];
}

export interface ProfileHeld extends ProfilePlace {
  waited_seconds: number;
}

/** What the goroutines did at the end, `states` by the Go runtime's words. */
interface ProfileGoroutines {
  count: number;
  states: Record<string, number>;
  waiting: ProfileWaiting[];
}

export interface ProfileWaiting extends ProfilePlace {
  count: number;
  state: string;
  /** Whole minutes: 0 where none has waited one. */
  longest_minutes: number;
}

/** What the engine holds of the machine's memory. The store's own is not in it. */
export interface ProfileMemory {
  total_bytes: number;
  /** In use when garbage was last collected, and at how much it is again. */
  live_bytes: number;
  collects_at_bytes: number;
  limit_bytes?: number;
  collections: number;
  allocated_bytes_per_second: number;
  holding: ProfileHolding[];
}

export interface ProfileHolding extends ProfilePlace {
  bytes: number;
}
