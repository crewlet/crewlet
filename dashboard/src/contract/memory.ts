/**
 * A seat's memory, as the `agent_memory` answer sends it: what it chose to
 * remember and what it did.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, and held there by
 * `TestTheMemoryScreenReadsWhatThisAnswerSends` in both directions: every
 * member declared here is a key the answer carries, and every key it carries
 * is declared. These types had drifted with no gate at all — a diary entry
 * declared a `scope` and `tags` the engine never sent, an episode an
 * `outcome` and a `content`, a skill a `body` — so the memory tab's
 * fallbacks read fields that were always undefined, while the fields the
 * engine did send (an entry's `source` and `retrievals`, an episode's plan,
 * tool sequence and work key) were invisible to every screen.
 *
 * Every row type is declared once and composed into [AgentMemory], which is
 * the name a screen reads. The diary and episode types are not exported,
 * because nothing reads them on their own.
 */

import type { Coverage } from "./coverage.ts";

/** One diary entry: something the seat chose to remember. */
interface DiaryEntry {
  id: string;
  content: string;
  /** `diary_long` or `diary_short` — whether it lapses. */
  retention: string;
  /** What wrote it: the seat's own tool call (`tool:reflect_and_persist`),
   *  or the first-turn pass (`tool:mark_onboarded`). */
  source: string;
  /** The turn that wrote it, or "" when none did. */
  turn_id: string;
  created_at: string;
  /** When a short entry lapses, or "" for a long one, which never does. */
  ttl_until: string;
  /** How often it has been recalled since — the difference between a memory
   *  that keeps proving useful and one written once and never read. */
  retrievals: number;
}

/** One episode: a completed turn, summarised. */
interface Episode {
  id: string;
  turn_id: string;
  agent_handle: string;
  /** The LABEL of the event that woke the turn ("Message from Ana: Slack
   *  message") — what woke it, never what it did. */
  task_summary: string;
  /** What the turn was asked: "" for a turn that was told nothing. On a
   *  LISTED row this is its opening
   *  — at most 600 bytes, the engine's `learning.EpisodeAccountBytes`: what a
   *  seat is shown of a past turn's words before they are condensed, so a text
   *  listed whole is one a seat was shown whole — and `agent_episode` reads it
   *  whole. */
  ask: string;
  /** The size of the whole ask in bytes: the ask above is all of it exactly
   *  when this is its length. */
  ask_bytes: number;
  /** What the turn DID: the review's account of what landed, or its final
   *  answer — on a listed row its opening, as `ask` is. */
  plan_summary: string;
  /** The size of the whole account, as `ask_bytes` is the ask's. */
  plan_summary_bytes: number;
  /** "" when the turn ended without a review outcome. */
  review_outcome: string;
  /** Null when the turn recorded none. */
  tool_sequence: string[] | null;
  conversation_key: string;
  work_key: string;
  created_at: string;
  ended_at: string;
  /** Milliseconds: a Go duration marshals as nanoseconds, which renders as a
   *  plausible and wildly wrong number. */
  duration_ms: number;
}

/** One episode read WHOLE, as the `agent_episode` answer sends it: what a
 *  listed row carries the openings of, complete — answered by the seat's
 *  holder, which it names. */
export interface AgentEpisode {
  /** The handle the answer is about. */
  handle: string;
  /** The row with its ask and its account whole, or null when the seat no
   *  longer holds it — the retention pass dropped it since it was listed. */
  episode: Episode | null;
  held_by: string;
}

export interface AgentMemory {
  /** The handle the answer is about. */
  id: string;
  /** The newest LIVE entries, newest first — a page of `diary_total`. */
  diary: DiaryEntry[];
  diary_total: number;
  /** The newest episode rows — a page of `episodes_total`. ALWAYS PRESENT,
   *  as every `…_total` is: `0` for a seat that remembers nothing, never
   *  absent. Read off `episodes.length` instead, it is the page size, which
   *  silently under-reports exactly the seat a count exists for. */
  episodes: Episode[];
  episodes_total: number;
  /** The newest live diary entry, whatever page was asked for — what a
   *  profile's summary shows as the latest reflection — or null when the
   *  diary holds none. */
  latest_reflection: DiaryEntry | null;
  /** When the seat first finished onboarding, or "" when it has not. */
  onboarded_at: string;
  /** Who answered: the node holding the seat, whose copy is the one kept
   *  current — or `none` for a seat no node holds, whose answer is empty
   *  because no copy anywhere is current. */
  held_by: string;
}

/** One agent seat's row of `memory_overview`: its totals and newest note,
 *  counted by the node holding it. */
export interface MemoryOverviewSeat {
  /** The seat's agent id, which a row is matched by; `handle` is the handle it
   *  answers to now, which a list draws. */
  agent_id: string;
  handle: string;
  diary_total: number;
  episodes_total: number;
  /** When the newest live diary entry was written, or "" with none. */
  last_reflection_at: string;
  /** That entry, or null. */
  latest_reflection: DiaryEntry | null;
  /** The node holding the seat, or `none` — then nothing is counted,
   *  because no copy anywhere is current. */
  held_by: string;
  /** Why the holder's count is NOT here — it did not answer (or its answer
   *  could not be read), or it is still taking the seat — or "" when it is.
   *  A row with a reason carries zeros that are not a count; never draw
   *  them as one. */
  unavailable: string;
}

/** `memory_overview`: EVERY agent seat in the chart, in handle order — no
 *  cap — with the fleet `coverage` naming each holder that was asked. */
export interface MemoryOverview {
  seats: MemoryOverviewSeat[];
  coverage: Coverage;
}
