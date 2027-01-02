/**
 * The kinds of row the Inbox's pane draws, each in a file of its own.
 *
 * A NEW KIND is a file here, its row's type in `pane.ts`, and a line in each of
 * [KINDS] and [kindOf]: no kind's file knows another's.
 */

import type { ReactNode } from "react";
import type { InboxRow } from "../model.ts";
import { AnsweredPane } from "./answered.tsx";
import { ArtifactNoticePane } from "./artifact.tsx";
import { RunPane } from "./decision.tsx";
import { HeldRunPane } from "./held.tsx";
import type {
  AnsweredRow,
  ArtifactRow,
  HeldRow,
  KindProps,
  PlatformRow,
  QuestionRow,
  ReviewRow,
  RunRow,
  StoppedRow,
  WorkRow,
} from "./pane.ts";
import { ConditionPane } from "./platform.tsx";
import { AskPane } from "./question.tsx";
import { ChangeNoticePane } from "./review.tsx";
import { SeatPane } from "./stopped.tsx";
import { NoticePane } from "./work.tsx";

/** Each kind, and the row its pane takes. */
interface Rows {
  question: QuestionRow;
  decision: RunRow;
  held: HeldRow;
  stopped: StoppedRow;
  platform: PlatformRow;
  work: WorkRow;
  review: ReviewRow;
  artifact: ArtifactRow;
  answered: AnsweredRow;
}

type PaneKind = keyof Rows;

type Panes = { [Kind in PaneKind]: (props: KindProps<Rows[Kind]>) => ReactNode };

const KINDS: Panes = {
  question: AskPane,
  decision: RunPane,
  held: HeldRunPane,
  stopped: SeatPane,
  platform: ConditionPane,
  work: NoticePane,
  review: ChangeNoticePane,
  artifact: ArtifactNoticePane,
  answered: AnsweredPane,
};

/** The kind that draws a row. */
function kindOf(row: InboxRow): PaneKind {
  switch (row.kind) {
    case "decision":
      switch (row.subject.kind) {
        case "ask":
          return "question";
        case "run":
          // A HELD CALL IS ANSWERED BY ITS OWN BUTTONS, never as a question:
          // `answer_executor` refuses a run that holds a call.
          return row.subject.run.held_call ? "held" : "decision";
        case "seat":
          return "stopped";
      }
      break;
    case "condition":
      return "platform";
    case "notice":
      return "work";
    case "change":
      return "review";
    case "artifact":
      return "artifact";
    case "answered":
      return "answered";
  }
}

/** The pane of a row's kind, which takes that row: [kindOf] paired the two. */
export function paneOf(row: InboxRow): (props: KindProps<InboxRow>) => ReactNode {
  return KINDS[kindOf(row)] as (props: KindProps<InboxRow>) => ReactNode;
}
