/**
 * "Auxiliary calls": what the model calls outside a phase spent, by what each
 * call was FOR — the rollup's `by_worker`, which the engine files every
 * `auxiliary_spend` record under by its purpose: a busy seat's wake triage, a
 * parked provider's probe, a person's Dashboard Assistant and the Advisor's
 * model.
 *
 * A BREAKDOWN, NOT AN ADDITION: every one of these calls is already inside
 * the row of the seat — or the person — it was made for, under the Auxiliary
 * band. Said separately because no other card can say WHICH machinery spent
 * it, and that is the question a reader of a large auxiliary share has.
 *
 * Embedding calls are not here: they are metered nowhere, by design — see
 * docs/guides/budgets-and-spend.md.
 */

import { BarList, Card, DATA_COLORS, EmptyState, Skeleton } from "@crewlethq/ui";
import { purposeLabel } from "~/lib/auxiliary.ts";
import { plural } from "~/lib/format.ts";
import { spendFigure } from "~/lib/spend.ts";
import type { Rollup } from "~/protocol/types.ts";

export function Workers({ rollup, loading }: { rollup: Rollup | null; loading: boolean }) {
  const rows = (rollup?.by_worker ?? []).filter((w) => w.total_tokens > 0);
  return (
    <Card className="spend-card spend-list" padding="none">
      <Card.Header>
        <Card.Title>Auxiliary calls</Card.Title>
      </Card.Header>
      <Card.Body padding="md">
        {loading && !rollup ? (
          <Skeleton height="4.5rem" />
        ) : rows.length === 0 ? (
          // ONE EMPTY STATE FOR EVERY EMPTY CARD ON THE PAGE: a ranked list's
          // bare sentence beside the tables' and the chart's empty states read
          // as two kinds of answer to one question.
          <EmptyState
            size="inline"
            title="No auxiliary call spent tokens in this window"
            description="They appear here once one is made."
          />
        ) : (
          <BarList
            className="spend-bars"
            layout="beside"
            data={rows
              .slice()
              .sort((a, b) => b.total_tokens - a.total_tokens)
              .map((w) => ({
                id: w.worker,
                label: purposeLabel(w.worker),
                sub: plural(w.calls, "call"),
                value: w.total_tokens,
                display: spendFigure(w.total_tokens, w.gapped),
                color: DATA_COLORS[0],
              }))}
          />
        )}
      </Card.Body>
    </Card>
  );
}
