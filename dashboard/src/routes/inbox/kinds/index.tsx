/**
 * The kinds of row the Inbox's pane draws, each in a file of its own.
 *
 * A NEW KIND is a file here, its row's type in `pane.ts` and its case in
 * [KindPane]: no kind's file knows another's. A row given to another kind's
 * pane, and one given to none, don't compile.
 */

import type { ReactElement } from "react";
import type { InboxRow } from "../model.ts";
import { AnsweredPane } from "./answered.tsx";
import { ArtifactNoticePane } from "./artifact.tsx";
import { RunPane } from "./decision.tsx";
import { HeldRunPane } from "./held.tsx";
import { holdsCall, rowAbout, type KindProps } from "./pane.ts";
import { ConditionPane } from "./platform.tsx";
import { AskPane } from "./question.tsx";
import { ChangeNoticePane } from "./review.tsx";
import { SeatPane } from "./stopped.tsx";
import { NoticePane } from "./work.tsx";

/** A row, drawn by its kind's file. */
export function KindPane({ row, ...around }: KindProps<InboxRow>): ReactElement {
  switch (row.kind) {
    case "decision": {
      const { subject } = row;
      switch (subject.kind) {
        case "ask":
          return <AskPane {...around} row={rowAbout(row, subject)} />;
        case "run": {
          // A HELD CALL IS ANSWERED BY ITS OWN BUTTONS, never as a question:
          // `answer_executor` refuses a run that holds a call.
          const run = rowAbout(row, subject);
          return holdsCall(run) ? (
            <HeldRunPane {...around} row={run} />
          ) : (
            <RunPane {...around} row={run} />
          );
        }
        case "seat":
          return <SeatPane {...around} row={rowAbout(row, subject)} />;
      }
    }
    case "condition":
      return <ConditionPane {...around} row={row} />;
    case "notice":
      return <NoticePane {...around} row={row} />;
    case "change":
      return <ChangeNoticePane {...around} row={row} />;
    case "artifact":
      return <ArtifactNoticePane {...around} row={row} />;
    case "answered":
      return <AnsweredPane {...around} row={row} />;
  }
}
