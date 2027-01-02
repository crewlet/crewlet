/**
 * `changes`: what changed under the company between two instants, newest first: its own
 * configuration, what each node runs on, each node's starts, what a person told it to do and
 * what the whole fleet has one of: its settings, and the key that it encrypts under.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, held there by
 * `TestAFindingsPageReadsWhatTheChangesAnswerSends` in both directions.
 */

import type { Coverage } from "./coverage.ts";

/**
 * `company`: a revision of the configuration began to serve. `node`: a node's release, a
 * setting of its own file, or a harness's release on it. `start`: a node started. `order`:
 * a person told a node to restart, to drain or to start, or let a server join. `fleet`: a person changed what the
 * whole fleet has one value of. `key`: somebody asked for another key to encrypt under, or one
 * came into use.
 */
type ChangeKind = "company" | "node" | "start" | "order" | "fleet" | "key";

export interface ChangeRow {
  /** The event it was read from. */
  id: string;
  at: string;
  kind: ChangeKind;
  /**
   * The node it happened on, "" for the configuration, the fleet's settings and its key, which
   * are every node's.
   */
  node: string;
  /**
   * Who activated the revision, gave the order or changed what the fleet has one of, and the
   * revision's id, each "" for anything a node says of itself.
   */
  author: string;
  revision: string;
  /** What changed, in one sentence, a setting's name in backticks. */
  said: string;
}

export interface ChangesAnswer {
  since: string;
  until: string;
  /** How far back the event log reaches: of a window that ends before it nothing is known. */
  kept_from: string;
  changes: ChangeRow[];
  /** The window holds more than are listed, all of them older. */
  more: boolean;
  /** Which nodes' event logs it was read from. */
  coverage: Coverage;
}
