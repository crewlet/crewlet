/**
 * The Spend hero: the window's tokens, the change against the window before,
 * how far back a window may reach, and three tiles: the monthly budget, the
 * prompt cache's share of the input, and the median task.
 *
 * Each tile is its own file (`BudgetTile`, `CacheTile`, `TaskMedianTile`)
 * because each answers a different question from a different source, and says
 * when it has no answer rather than drawing a zero.
 */

import { Card, EmptyValue, Skeleton } from "@crewlethq/ui";
import { changeVsPrevious, changeWords } from "./model.ts";
import { BudgetTile } from "./BudgetTile.tsx";
import { CacheTile } from "./CacheTile.tsx";
import { TaskMedianTile } from "./TaskMedianTile.tsx";
import { companyDateLabel } from "~/lib/format.ts";
import type { QueryResult } from "~/lib/useQuery.ts";
import type { OrgBudget, Rollup, TokenSeries } from "~/protocol/types.ts";
import { spendFigure, spendTitle } from "~/lib/spend.ts";

export function Hero({
  rollup,
  loading,
  words,
  named,
  prior,
  budget,
  mayConfigure,
}: {
  rollup: Rollup | null;
  loading: boolean;
  /** The window in words, from the answer ("last 30 days"), or null before it. */
  words: string | null;
  /** Whether the window is a named range, which the comparison names alike. */
  named: boolean;
  prior: QueryResult<TokenSeries>;
  /** `null` until a node has reported the counters. */
  budget: OrgBudget | null;
  /**
   * Whether the reader may set a ceiling: `mayChangeConfig` — they hold
   * Admin and, on a managed document, are one of its writers.
   */
  mayConfigure: boolean;
}) {
  const total = rollup?.totals.total_tokens;
  return (
    <Card className="spend-card spend-hero">
      <div className="spend-hero-figure">
        <span className="spend-label">{words ? `Tokens · ${words}` : "Tokens"}</span>
        {rollup ? (
          <span className="spend-hero-number" title={spendTitle(total, rollup.totals.gapped)}>
            {spendFigure(total, rollup.totals.gapped)}
          </span>
        ) : loading ? (
          <span className="spend-hero-number">
            <Skeleton
              variant="box"
              width="10rem"
              height="var(--font-size-4xl)"
              marginTop={0}
              borderRadius={4}
            />
          </span>
        ) : (
          <span className="spend-hero-number">
            <EmptyValue label="This window has not answered" />
          </span>
        )}
        {rollup && <Comparison current={total ?? 0} prior={prior} named={named} rollup={rollup} />}
        {rollup?.horizon && (
          // HOW FAR BACK A WINDOW MAY REACH, which is how long spend is kept:
          // one past it is refused. Not "history from", which claimed months
          // of spend on a company whose first turn was today.
          <span className="spend-caption">
            A window can reach back {rollup.horizon.days} days, to{" "}
            {companyDateLabel(rollup.horizon.floor)}
          </span>
        )}
        {/* THE LINES THE ANSWER WILL FILL HOLD THEIR HEIGHT while it loads, so
            the hero, and the chart its row sizes, do not grow when it lands.
            Every placeholder here is a `box`: the kit's default variant is a
            card (a title and two lines) that ignores the size it is given. */}
        {!rollup && loading && (
          <>
            <span className="spend-hero-change">
              <Skeleton variant="box" width="12rem" height="1lh" marginTop={0} borderRadius={4} />
            </span>
            <span className="spend-caption">
              <Skeleton variant="box" width="14rem" height="1lh" marginTop={0} borderRadius={4} />
            </span>
          </>
        )}
      </div>
      <BudgetTile budget={budget} mayConfigure={mayConfigure} />
      <div className="spend-tiles">
        <CacheTile totals={rollup?.totals ?? null} loading={loading} words={words} />
        <TaskMedianTile since={rollup?.since} until={rollup?.until} words={words} />
      </div>
    </Card>
  );
}

/**
 * "+18% vs previous 30 days" — the window against the one before it, as the
 * ENGINE cut it (`previous=true`): subtracting here would cut the two windows
 * on this browser's clock, and a comparison of two different weeks reports a
 * change nobody made.
 */
function Comparison({
  current,
  prior,
  named,
  rollup,
}: {
  current: number;
  prior: QueryResult<TokenSeries>;
  named: boolean;
  rollup: Rollup;
}) {
  const before = named && rollup.days ? `previous ${rollup.days} days` : "the window before";
  if (prior.error) {
    // THE WINDOW BEFORE A LONG ENOUGH ONE STARTS PAST THE HISTORY, and the
    // engine refuses it naming why — which is what the reader is told.
    return (
      <span className="spend-hero-change" title={prior.detail}>
        No comparison: {prior.detail ?? "the window before this one could not be read"}
      </span>
    );
  }
  if (!prior.data) return <span className="spend-hero-change">&nbsp;</span>;
  const change = changeVsPrevious(current, prior.data.totals.total_tokens);
  if (change === null) {
    return (
      <span className="spend-hero-change">
        <span className="spend-muted">Nothing was spent in the {before}</span>
      </span>
    );
  }
  return (
    <span className="spend-hero-change">
      {changeWords(change)} <span className="spend-muted">vs {before}</span>
    </span>
  );
}
