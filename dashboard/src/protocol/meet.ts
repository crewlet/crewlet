/**
 * A meet as the wire knows it: the record every seat in it agrees on, and the
 * messages that crossed it, read from the event log in the meet's own order.
 *
 * THE RECORD HOLDS NO WORDS but the summary, redacted before it was written.
 * The messages are the meet's `meet_message_sent` rows, its outcome one of them,
 * each redacted as it was published (`meet{id}`).
 *
 * Every closed set is a string on the wire, so a value a newer engine sends is
 * drawn as its own word: the sets themselves are `../contract/meet.ts`'s.
 */

import type { Coverage } from "../contract/coverage.ts";
import type {
  MEET_CLOSE_REASONS,
  MEET_MESSAGE_KINDS,
  MEET_PARTICIPANT_STATES,
  MEET_REASONS,
} from "../contract/meet.ts";
import type { NamedRef } from "./types.ts";

export type MeetReason = keyof typeof MEET_REASONS;
export type MeetCloseReason = keyof typeof MEET_CLOSE_REASONS;
export type MeetParticipantState = (typeof MEET_PARTICIPANT_STATES)[number];
export type MeetMessageKind = keyof typeof MEET_MESSAGE_KINDS;

/** Who called the meet, from the run it called it in. */
export interface MeetCaller {
  seat: string;
  turn_id: string;
  launch_id: string;
  /** Whom the caller's run works for: the requester it holds. */
  works_for: string;
}

/** One called seat, or one run of the caller's seat. */
export interface MeetParticipant {
  seat: string;
  /** A run participant's turn id; empty for a seat's own place. */
  run: string;
  /** Whether the caller needed it: a needed seat that cannot join starts nothing. */
  needed: boolean;
  state: MeetParticipantState | string;
  /** How it joined: in its run on the work (`run`) or a turn started for it (`started`). */
  how: string;
  /** Why it is not in the meet; empty while it is called or joined. */
  reason: MeetReason | string;
  /** When its state last changed. */
  at: string;
  /** `held` while its run holds a wait on the meet, `parked` while parked on one, else empty. */
  waiting: "held" | "parked" | "";
  /** The turn and launch it is in, once joined; empty otherwise. */
  turn_id: string;
  launch_id: string;
  /** Whether it is done with the outcome standing in the meet. */
  done: boolean;
}

/** The outcome standing in a meet: the message that says it, who put it (as `closed_by`)
 *  and when. */
export interface MeetOutcome {
  seq: number;
  by: string;
  at: string;
}

/** One meet's record. */
export interface MeetRow {
  id: string;
  /** The caller's words: what the meet is for. */
  summary: string;
  /** The work it is about, absent for none. */
  work?: NamedRef;
  /** The delegation depth of the call. */
  depth: number;
  caller: MeetCaller;
  participants: MeetParticipant[];
  status: "open" | "closed" | string;
  /** The messages the meet may carry, and how many it has. */
  budget: number;
  used: number;
  /** Absent until an outcome is put to it. */
  outcome?: MeetOutcome;
  /** The key of the participant that closed it before everyone was done (a seat's
   *  handle, or `<seat>/<turn id>` for a run); empty when the engine did. */
  closed_by: string;
  close_reason: MeetCloseReason | string;
  /** Where the outcome was posted, absent until it was. */
  outcome_posted?: NamedRef;
  opened_at: string;
  last_at: string;
  /** Empty while it is open. */
  closed_at: string;
}

/** `meets`: the record's meets, most recently active first. */
export interface MeetsAnswer {
  meets: MeetRow[];
  /** False when this node could not read the record: not "no meets". */
  available: boolean;
  /** Which meets were asked for (`open`, `closed` or `all`); absent when not available. */
  state?: string;
  /** True when the record held more than one answer carries. */
  truncated: boolean;
  /** Why the record could not be read, when it could not. */
  note?: string;
}

/** One message of a meet. */
export interface MeetMessage {
  /** Its place in the meet's one order. */
  seq: number;
  at: string;
  /** The key of the participant that wrote it, as `closed_by`; empty for the
   *  engine's own word; the name of a person where `from_kind` says one did. */
  from: string;
  /** Set only where a person wrote it, who is no participant: `human`, whose name is
   *  their seat's handle, or `operator`, whose name is their login. */
  from_kind?: "human" | "operator" | string;
  /** Whom it was addressed to, by key or a person's name; empty for everyone in the meet. */
  to: string[];
  /** The words, redacted as they were published. */
  words: string;
  asks_answer: boolean;
  /** What it does toward the meet's end; empty for one that only says something. */
  kind: MeetMessageKind | string;
  event_id: string;
  turn_id: string;
}

/** `meet{id}`: one meet's record and what crossed it. */
export interface MeetAnswer {
  /** Null when the record holds no such meet, which `available` tells from "could not look". */
  meet: MeetRow | null;
  available: boolean;
  /** Why the record could not be read, when it could not. */
  note?: string;
  /** Oldest first, by `seq`. */
  messages: MeetMessage[];
  /** True when the log held more of the meet than one read carries. */
  cut: boolean;
  coverage: Coverage;
}
