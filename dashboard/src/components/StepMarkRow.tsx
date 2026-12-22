/**
 * One step of a run that a review marked, as a list's row: whose fault the
 * review said it looks like, the step and why, then how often it failed and what
 * it printed. `children` is what the screen knows of it besides.
 *
 * WHOEVER DRAWS THE LIST SAYS WHOSE OPINION IT IS: a model read what a tool
 * printed, and nothing was changed or filed on it.
 */

import type { ReactNode } from "react";
import { Tag } from "@crewlethq/ui";
import { causeLabel, stepCounts, type StepMark } from "~/lib/phases.ts";

export function StepMarkRow({ mark: m, children }: { mark: StepMark; children?: ReactNode }) {
  return (
    <li className="run step-mark">
      <div className="run-head">
        <Tag variant="neutral">{causeLabel(m.cause)}</Tag>
        <span className="mono t-caption">{m.call ? `${m.tool}: ${m.call}` : m.tool}</span>
      </div>
      {m.why && <div className="t-caption">{m.why}</div>}
      <div className="t-caption muted">
        {stepCounts(m)}
        {m.first && <div className="mono">{m.first}</div>}
        {m.last && <div className="mono">{m.last}</div>}
      </div>
      {children}
    </li>
  );
}
