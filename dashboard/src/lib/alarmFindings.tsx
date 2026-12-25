/**
 * The way from an alarm of one tool server, model or node, on that thing's own page, to what
 * the Advisor makes of it (`advisor_findings`): the finding its model looks into for the cause.
 *
 * ASKED ONLY OF AN ADMINISTRATOR, whom the alarms are drawn for and the Advisor answers. An
 * alarm whose own words say all there is to know has no finding, and nor has one that was
 * raised a moment ago, so a page says nothing where there is none.
 */

import { useCallback } from "react";
import { Link } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import type { AdvisorKeptFinding } from "~/protocol/advisorFindings.ts";
import { ADVISOR_FIGURE_POLL_MS } from "./advisorFigure.ts";
import { useQuery } from "./useQuery.ts";

/** The open finding of the alarm `kind` of the one tool server, model or node called `name`. */
export type AlarmFindingOf = (kind: string, name: string) => AdvisorKeptFinding | undefined;

/** Every such finding there is now, asked where `enabled`: at most one an alarm of each thing. */
export function useAlarmFindings(enabled: boolean): AlarmFindingOf {
  const read = useQuery(
    "advisor_findings",
    enabled ? { state: "open", class: "engine.alarm", limit: 100 } : undefined,
    { enabled, pollMs: ADVISOR_FIGURE_POLL_MS },
  );
  const findings = read.data?.findings;
  return useCallback(
    (kind, name) => findings?.find((f) => f.alarm === kind && f.subject.id === name),
    [findings],
  );
}

/** Whether the Advisor's model looked into it and could say what causes it. */
export function causeFound({ look }: Pick<AdvisorKeptFinding, "look">): boolean {
  return look !== null && look.cause !== "" && look.outcome !== "unclear";
}

/** The link to one, saying whether its cause is known; `of` names whose it is beside others'. */
export function AlarmFinding({
  finding: f,
  of = "",
}: {
  finding: AdvisorKeptFinding;
  of?: string;
}) {
  const about = of ? ` for ${of}` : "";
  return (
    <Link size="inherit" href={href(["advisor", "findings", f.id])}>
      {causeFound(f) ? `See what causes it${about}` : `Open the Advisor's finding${about}`}
    </Link>
  );
}
