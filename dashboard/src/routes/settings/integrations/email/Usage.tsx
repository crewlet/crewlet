/**
 * What came and went against the budgets: each window of the company's, and an agent's own only
 * once it runs short. What follows from a window that is used up is said under it, with the
 * time it ends at.
 */

import { useMemo } from "react";
import { Meter, Section } from "@crewlethq/ui";
import type { EmailBudget, EmailRoom } from "~/contract/email.ts";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtAt } from "~/lib/format.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { agentsShort, companyBudgets } from "./state.ts";

/** A window that opens within this has emails wait for it; for a later one they are refused. */
const WAITS_MS = 24 * 60 * 60 * 1000;

export function Usage({ budgets }: { budgets: readonly EmailBudget[] | null }) {
  const now = useNow();
  const index = useOrgIndex();
  const windows = useMemo(
    () => (budgets ? [...companyBudgets(budgets), ...agentsShort(budgets)] : []),
    [budgets],
  );
  return (
    <Section spacing="tight" title="What came and went">
      {budgets === null ? (
        <p className="t-caption">The email budgets can’t be read at the moment.</p>
      ) : (
        <ul className="int-email-usage">
          {windows.map((b) => (
            <li key={JSON.stringify([b.agent, b.counts, b.period, b.setting])}>
              <Meter
                label={titleOf(b, b.agent && (index.byHandle.get(b.agent)?.name || b.agent))}
                value={b.used + b.held}
                max={b.limit}
                state={b.state}
                valueText={roomWords(b)}
              />
              {[...spentWords(b, now), ...(b.setting ? [] : [YOUNG])].map((line) => (
                <p key={line} className="t-caption">
                  {line}
                </p>
              ))}
            </li>
          ))}
        </ul>
      )}
    </Section>
  );
}

const YOUNG =
  "This limit is low because the mail domain is new. It rises by itself after every three days " +
  "on which email leaves, and no setting raises it.";

/** "Sent today", or "Maya, sent today" for an agent's own. */
function titleOf(b: EmailBudget, agent: string | undefined): string {
  const what = `${b.counts} ${PERIOD_WORDS[b.period]}`;
  const title = agent ? `${agent}, ${what}` : what.charAt(0).toUpperCase() + what.slice(1);
  return b.setting ? title : `${title}, from a new mail domain`;
}

function roomWords(b: EmailRoom): string {
  const used = `${b.used.toLocaleString()} of ${b.limit.toLocaleString()}`;
  return b.held > 0 ? `${used}, and ${b.held.toLocaleString()} kept for answers` : used;
}

/** What a window that is used up means until it ends, whole or in the half of new writers. */
function spentWords(b: EmailBudget, now: number): string[] {
  const at = fmtAt(b.resets_at, now);
  const waits = Date.parse(b.resets_at) - now <= WAITS_MS;
  if (b.state !== "refusing") {
    if (b.new.state !== "refusing") return [];
    return [
      `Writers no agent has answered yet have used up their half. Their emails ` +
        `${waits ? "wait" : "are refused"} until ${at}.`,
    ];
  }
  if (b.counts === "received")
    return [
      `Used up until ${at}. ` +
        (waits
          ? "Emails wait at the mail servers they come from, which try again then."
          : "Until then an email is refused, and whoever wrote it is told the date."),
    ];
  return [
    `Used up until ${at}. ` +
      (waits
        ? "What is written waits, and leaves then."
        : "Until then nobody can write an email, and the agent is told the date.") +
      " New emails aren’t taken either, since no answer to them could go out.",
  ];
}
