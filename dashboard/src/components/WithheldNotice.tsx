/**
 * A feature whatever runs the engine withholds from this company (ADR-0209):
 * that it is not part of the company's plan, and the plan page to ask for it
 * on, which the engine links with what was asked (`?want=`). Drawn where a
 * screen offers such a feature and where a refusal of one (`feature_withheld`)
 * is said.
 *
 * WHAT A MEMBER KNOWS BEFORE ASKING comes with the notices every tab reads
 * (`operator_notices`), so a screen says so before its reads are refused.
 */

import type { ReactNode } from "react";
import { Callout, Link } from "@crewlethq/ui";
import type { FeatureKey, WithheldFeature } from "~/contract/operatorNotices.ts";
import { NOTICES_POLL_MS } from "~/app/frame/OperatorNotices.tsx";
import { useQuery } from "~/lib/useQuery.ts";

/** Each feature as the notice's title says it is withheld. */
const WITHHELD_TITLES: Record<FeatureKey, string> = {
  approvals: "Delegated decisions aren’t part of this company’s plan",
  team_budgets: "Ceilings for each agent and person aren’t part of this company’s plan",
  audit_log: "The audit log isn’t part of this company’s plan",
  audit_export: "Exporting the audit log isn’t part of this company’s plan",
};

/** A feature's title; one a later engine adds is said as a feature. */
export function withheldTitle(feature: string): string {
  return Object.hasOwn(WITHHELD_TITLES, feature)
    ? WITHHELD_TITLES[feature as FeatureKey]
    : "This feature isn’t part of this company’s plan";
}

/** The plan page as a control: it leaves the dashboard for the host's own page. */
export function PlanLink({ planPage }: { planPage: string }) {
  return (
    <Link href={planPage} external>
      See the plan
    </Link>
  );
}

export function WithheldNotice({
  feature,
  planPage,
  children,
}: {
  feature: string;
  /** The plan page with `want` set to the feature; absent where none is set. */
  planPage?: string | undefined;
  /** What stays as it was while it is withheld, where the screen has more to say. */
  children?: ReactNode;
}) {
  return (
    <Callout
      variant="info"
      title={withheldTitle(feature)}
      action={planPage ? <PlanLink planPage={planPage} /> : undefined}
    >
      {children ??
        (planPage
          ? "Its plan page says how to add it."
          : "Whoever runs this engine decides which features it has.")}
    </Callout>
  );
}

/** Whether a feature is withheld from this company, with its plan page. */
export interface Withholding {
  readonly withheld: boolean;
  readonly planPage?: string;
}

/**
 * Whether `feature` is withheld from this company, off the notices every tab
 * reads; null until they answer, so a screen never says so on a guess. Notices
 * that could not be read say nothing withheld: the engine still refuses a use.
 */
export function useWithheld(feature: FeatureKey): Withholding | null {
  const { data, error } = useQuery("operator_notices", undefined, {
    pollMs: NOTICES_POLL_MS,
    refetchOnFocus: true,
  });
  if (!data) return error ? { withheld: false } : null;
  const held: WithheldFeature | undefined = data.withheld.find((w) => w.feature === feature);
  if (!held) return { withheld: false };
  return held.plan_page ? { withheld: true, planPage: held.plan_page } : { withheld: true };
}
