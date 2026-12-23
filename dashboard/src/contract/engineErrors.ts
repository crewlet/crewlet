/**
 * `engine_errors`: what the live nodes logged at error within the last hour, by the
 * error's name, each node counting its own.
 *
 * EXACTLY WHAT `internal/api/queries` SENDS, held there by
 * `TestAFindingsPageReadsWhatTheErrorsAnswerSends` in both directions.
 */

/** One node's count of an error, and what its newest line said. */
export interface EngineErrorNode {
  node: string;
  lines: number;
  /** The first line that no hour without one lies after, and the newest, on the node's clock. */
  since: string;
  last: string;
  /** The newest line's own words, "" where it has none: a vendor's or a harness's, often. */
  said: string;
}

/** One alarm an error is put down to: its kind, and its name in words. */
interface EngineErrorAlarm {
  kind: string;
  title: string;
}

/** One error, over every live node that logged it. */
interface EngineErrorRow {
  /** Its fixed name, and the subsystem that logs it. */
  name: string;
  component: string;
  /** How many times within the hour, over every node. */
  lines: number;
  /** It keeps coming back, which is what makes it a finding. */
  recurring: boolean;
  /** The node that logged it most first. */
  nodes: EngineErrorNode[];
  /** The alarms it is put down to, none where it comes back without one. */
  explained_by: EngineErrorAlarm[];
}

export interface EngineErrorsAnswer {
  /** Those that keep coming back first, then the most often. */
  errors: EngineErrorRow[];
  /** Each live node that has not said yet, as one that has just started. */
  silent: string[];
}
