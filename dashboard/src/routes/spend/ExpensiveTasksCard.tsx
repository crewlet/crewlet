/**
 * The overview's most expensive tasks: the three that spent the most among
 * those last changed inside the window, and the way to the whole list
 * (`ExpensiveTasks.tsx`, whose doc says what a task's tokens count).
 *
 * A MODULE OF ITS OWN, never exported from the list's: the Spend overview and
 * Spend's widget on Home both draw it, and Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so
 * the card taken from `ExpensiveTasks.tsx` fetched that screen on every visit
 * to Home.
 *
 * ABSENT ON A COMPANY WHOSE TRACKER IS NOT WORKLET: `work_items` is then
 * not served (`unknown_query`) and there is no task spend to rank.
 *
 * AND NOT ASKED OF A READER WITHOUT WORKLET. The overview is everybody's, a
 * task is Worklet's, and a question the engine would refuse drew its refusal
 * — a "Sign in" callout to somebody already signed in — on every visit; the
 * card says what would open it instead, as the median tile beside it does.
 * The list at `#/settings/spend/tasks` is its own section, drawn locked by
 * the navigation for the same reader.
 */

import { useRef, useState } from "react";
import { Card, EmptyState, Skeleton, useFitRows } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { QueryState } from "~/components/common.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { WORKLET, accessNames } from "~/lib/access.ts";
import { itemAddress } from "~/lib/work.ts";
import type { WorkSummary } from "~/protocol/types.ts";
import { WidgetFoot, useWidgetSized } from "~/routes/home/board/kit.tsx";
import { expensiveTasksParams, taskFacts } from "./model.ts";
import { spendFigure, spendTitle } from "~/lib/spend.ts";

/** How many the overview's card lists — the design's three. */
export const TOP_TASKS = 3;

/** A task's peek, at its address ([itemAddress]). */
export function itemRef(row: WorkSummary): { kind: "item"; id: string } {
  return { kind: "item", id: itemAddress(row) };
}

/**
 * The overview's card: the three tasks that spent the most among those last
 * changed inside the window, and the way to the whole list.
 */
export function ExpensiveTasksCard({
  since,
  until,
  window,
}: {
  /** The window's two instants, from the spend answer — `until` exclusive;
   *  absent until it arrives. */
  since?: string;
  until?: string;
  /** `window=` as the overview carries it, so "All" opens the same window. */
  window: string;
}) {
  const viewer = useViewer();
  // ON A HOME BOARD, SIZED BY THE READER, the list shows the tasks that fit and counts the rest.
  const sized = useWidgetSized();
  const list = useRef<HTMLUListElement>(null);
  const [shown, setShown] = useState<number | null>(null);
  useFitRows(list, { enabled: sized, onFit: setShown });
  const ready = Boolean(since && until);
  const answer = useQuery(
    "work_items",
    ready ? expensiveTasksParams(since!, until!, TOP_TASKS) : undefined,
    { enabled: ready && viewer.worklet },
  );
  if (answer.error === "unknown_query") return null;
  if (!viewer.loading && !viewer.worklet) {
    // NO "ALL" LINK: the list is Worklet's too, so it would lead to the
    // same lock this card already says.
    return (
      <Card className="spend-card" padding="none">
        <Card.Header>
          <Card.Title>Most expensive tasks</Card.Title>
        </Card.Header>
        <p className="spend-card-body spend-caption">{`Needs ${accessNames([WORKLET])} access`}</p>
      </Card>
    );
  }
  const rows = answer.data?.items ?? [];
  return (
    <Card className="spend-card" padding="none">
      <Card.Header
        actions={
          <a
            className="t-link spend-caption"
            href={href(["settings", "spend", "tasks"], { window })}
          >
            All
          </a>
        }
      >
        <Card.Title>Most expensive tasks</Card.Title>
      </Card.Header>
      <QueryState
        error={answer.error}
        refusal={answer.refusal}
        detail={answer.detail}
        loading={false}
      >
        {!answer.data ? (
          <div className="spend-card-body">
            <Skeleton height="6rem" />
          </div>
        ) : rows.length === 0 ? (
          // THE SAME EMPTY STATE AS THE EXPENSIVE TASKS PAGE, in the card's
          // compact size: one message, one treatment.
          <EmptyState
            size="inline"
            title="No task last changed in this window has spent tokens"
            description="Tasks appear once agents spend tokens on them."
          />
        ) : (
          <ul
            ref={list}
            className={sized ? "spend-task-list spend-task-list--fit" : "spend-task-list"}
          >
            {rows.map((row) => (
              <li key={row.id}>
                <a className="spend-task" href={peekHref(itemRef(row))}>
                  <span className="spend-task-main">
                    <span className="spend-task-title">
                      {row.key && <span className="spend-task-key">{row.key}</span>}
                      <span className="truncate" title={row.title}>
                        {row.title}
                      </span>
                    </span>
                    {row.spend && <span className="spend-caption">{taskFacts(row.spend)}</span>}
                  </span>
                  <span
                    className="spend-task-tokens"
                    title={spendTitle(row.spend?.tokens, row.spend?.gapped)}
                  >
                    {spendFigure(row.spend?.tokens, row.spend?.gapped)}
                  </span>
                </a>
              </li>
            ))}
          </ul>
        )}
      </QueryState>
      {sized && (
        <WidgetFoot
          open={null}
          left={{ count: Math.max(0, rows.length - (shown ?? rows.length)), capped: false }}
        />
      )}
    </Card>
  );
}
