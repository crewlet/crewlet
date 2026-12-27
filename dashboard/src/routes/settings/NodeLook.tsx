/**
 * What the tabs that look inside a node share: for how long it watched itself, the
 * wait while it does, its refusal in the engine's words, the button that has it look
 * again, and a column of figures.
 */

import { Button, Callout, Skeleton, TableNumberCell, type DataGridColumn } from "@crewlethq/ui";
import { RefreshCwGlyph } from "@crewlethq/icons/glyphs";
import type { ReactNode } from "react";

import { PageToolbar } from "~/app/frame/PageToolbar.tsx";
import { QueryState } from "~/components/common.tsx";
import { fmtDateTime, fmtDuration } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import type { RestResult } from "~/lib/useRest.ts";

export function LookAgain({ look }: { look: RestResult<unknown> }) {
  return (
    <Button
      variant="secondary"
      size="small"
      leadingIcon={<RefreshCwGlyph size="sm" />}
      loading={look.loading}
      onClick={() => void look.reload()}
    >
      Look again
    </Button>
  );
}

/** The row over what a node watched: for how long and until when, or that it is watching now. */
export function WatchBar({
  look,
  node,
  children,
}: {
  look: RestResult<{ at: string; seconds: number }>;
  node: string;
  /** What else there is to do with it, before "Look again". */
  children?: ReactNode;
}) {
  const { data, loading } = look;
  const watched =
    data && `Watched for ${fmtDuration(data.seconds * 1000)} until ${fmtDateTime(data.at)}`;
  return (
    <PageToolbar>
      <span className="t-caption" role="status">
        {loading ? `Watching ${node}…` : watched}
      </span>
      <span className="spacer" />
      {children}
      <LookAgain look={look} />
    </PageToolbar>
  );
}

/** What the node answered, drawn by `children`. AN ANSWER STAYS while it is asked again. */
export function Looked<T>({
  look: { data, error, code, refusal, loading },
  waiting,
  children,
}: {
  look: RestResult<T>;
  /** What it does meanwhile, for whoever can't see the page: "Watching core-1". */
  waiting: string;
  children: (answer: T) => ReactNode;
}) {
  return (
    <>
      {error &&
        (error.unauthorized ? (
          <QueryState error={code} refusal={refusal} loading={false} />
        ) : (
          <Callout variant="warning" role="status">
            <span>{refusalText(error)}</span>
          </Callout>
        ))}
      {data ? children(data) : loading && <Skeleton variant="text" rows={8} label={waiting} />}
    </>
  );
}

/** A column of one figure, sorted by it. */
export function figure<T>({
  key,
  header,
  of,
  format,
  emptyLabel,
  drop,
}: {
  key: string;
  header: string;
  /** Undefined where there is none, which `emptyLabel` says. */
  of: (row: T) => number | undefined;
  format: (n: number) => string;
  emptyLabel?: string;
  drop?: number;
}): DataGridColumn<T> {
  return {
    key,
    header,
    align: "right",
    shrink: true,
    drop,
    sortValue: (row) => of(row) ?? null,
    cell: (row) => <TableNumberCell value={of(row)} format={format} emptyLabel={emptyLabel} />,
  };
}
