/** An agent stopped at a token limit the reader can raise. */

import { Inline, ReadingPaneLead, ReadingPaneTitle } from "@crewlethq/ui";
import { ReassignItem } from "~/components/DecisionRow.tsx";
import { RaiseBudgetButton } from "~/components/budgetWrite.tsx";
import { fmtAt } from "~/lib/format.ts";
import { budgetLine } from "../model.ts";
import type { KindProps, StoppedRow } from "./pane.ts";

export function SeatPane({ row, frame, now }: KindProps<StoppedRow>) {
  const { seat } = row.subject;
  const w = seat.window;
  return (
    <>
      {frame.byline(
        <>
          <strong>{frame.name}</strong>
          {" stopped"}
          {frame.task && <> on {frame.task}</>}
        </>,
      )}
      <ReadingPaneTitle>{budgetLine(w?.period)}</ReadingPaneTitle>
      <ReadingPaneLead>
        <p>
          {w
            ? `${w.used.toLocaleString()} of ${(w.limit ?? 0).toLocaleString()} tokens spent. Resets ${fmtAt(w.resets_at, now)}.`
            : "The engine refuses this seat's charges until its budget window resets."}{" "}
          Raise the limit or reassign the work.
        </p>
      </ReadingPaneLead>
      <Inline gap={2} wrap>
        <RaiseBudgetButton
          handle={seat.row.handle ?? seat.row.role}
          name={frame.name}
          window={seat.window}
        />
        {frame.address && <ReassignItem item={frame.address} />}
      </Inline>
    </>
  );
}
