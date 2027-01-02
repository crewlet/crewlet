/** What every kind's pane is given, and the rows each kind draws. */

import type { ReactNode } from "react";
import type { RunAnswer } from "~/components/answers.tsx";
import type { McpHeldCall } from "~/contract/mcp.ts";
import type { DecisionSubject } from "~/lib/decisions.ts";
import type { OrgIndex } from "~/lib/seats.ts";
import type { ExecutorRow } from "~/protocol/index.ts";
import type { InboxRow, Who } from "../model.ts";

/** What each role is asked for, as the byline says it. */
export const ASKED: Readonly<Record<string, string>> = {
  approver: "asks for your approval",
  contributor: "asks for your input",
};

/** The pieces every kind of row shares: who, the task, and the line over the item. */
export interface Frame {
  who: Who | null;
  name: string;
  task: ReactNode;
  /**
   * The task's ADDRESS ([itemAddress]), or "": what the pane threads, replies,
   * answers and reassigns by. Its key is only what it prints, since a key
   * another task claimed first would read and write the claimant's
   * conversation from a duplicate's notice.
   */
  address: string;
  /** The key it prints — what a reply's or an answer's toast names it by — or "". */
  itemKey: string;
  byline: (sentence: ReactNode, note?: string) => ReactNode;
}

/** What a kind's pane is drawn from: its own row, and what the screen knows around it. */
export interface KindProps<Row extends InboxRow> {
  row: Row;
  frame: Frame;
  index: OrgIndex;
  now: number;
  /** The company's clock, which the snooze presets are read on. */
  zone: string | undefined;
  maxSnoozeAhead: number | undefined;
  /**
   * The answer given here to the row, which has moved to Answered and which
   * the engine does not list as answered yet. The pane draws it, read-only,
   * where the controls that gave it were: drawn again, they would answer the
   * question a second time. Undefined for every other row.
   */
  answered?: RunAnswer | undefined;
  /**
   * The row was dealt with here. `label` says how ("Answered") for a row that
   * stays in the list as done, with the answer that was given; null for a
   * notice, which leaves its group.
   *
   * `hold` keeps the row open rather than moving on to the next one: an
   * answer the engine has accepted and not yet settled is shown as sent, and
   * the row stays where the person can see what became of it. Null with
   * `hold` takes back a label given earlier, for an answer the engine could
   * not use.
   */
  onSettled: (label: string | null, answer?: RunAnswer, hold?: boolean) => void;
}

type RowOf<Kind extends InboxRow["kind"]> = Extract<InboxRow, { kind: Kind }>;
type DecisionOf<Kind extends DecisionSubject["kind"]> = RowOf<"decision"> & {
  subject: Extract<DecisionSubject, { kind: Kind }>;
};

export type QuestionRow = DecisionOf<"ask">;
export type RunRow = DecisionOf<"run">;
/** A run that holds a call, which its own answer can't decide. */
export type HeldRow = RunRow & { subject: { run: ExecutorRow & { held_call: McpHeldCall } } };
export type StoppedRow = DecisionOf<"seat">;
export type PlatformRow = RowOf<"condition">;
export type WorkRow = RowOf<"notice">;
export type ReviewRow = RowOf<"change">;
export type ArtifactRow = RowOf<"artifact">;
export type AnsweredRow = RowOf<"answered">;

/** A decision's row as the row of its subject, whose kind the caller has read. */
export function rowAbout<Subject extends DecisionSubject>(
  row: RowOf<"decision">,
  subject: Subject,
): RowOf<"decision"> & { subject: Subject } {
  return { ...row, subject };
}

/** Whether a run's row is one that holds a call. */
export function holdsCall(row: RunRow): row is HeldRow {
  return Boolean(row.subject.run.held_call);
}
