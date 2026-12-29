/**
 * What came and went against the budgets: each window of the company's, and an agent's own only
 * once it runs short. What follows from a window that is used up is said under it, with the
 * time it ends at.
 */

import { useMemo } from "react";
import { Meter, Section } from "@crewlethq/ui";
import type { EmailBudget, EmailRoom, EmailShareOf } from "~/contract/email.ts";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtAt } from "~/lib/format.ts";
import { useOrgIndex } from "~/lib/seats.ts";
import { agentsShort, companyBudgets } from "./state.ts";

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
          {windows.map((b) => {
            const agent = b.agent && (index.byHandle.get(b.agent)?.name || b.agent);
            return (
              <li key={JSON.stringify([b.agent, b.counts, b.period, b.setting])}>
                <Meter
                  label={titleOf(b, agent)}
                  value={b.used + b.held}
                  max={b.limit}
                  state={b.state}
                  valueText={roomWords(b)}
                />
                {[spentWords(b, agent, now), b.setting ? "" : YOUNG].filter(Boolean).map((line) => (
                  <p key={line} className="t-caption">
                    {line}
                  </p>
                ))}
              </li>
            );
          })}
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

const PART_USED_UP: Record<EmailShareOf, string> = {
  outsiders: "The three quarters for people outside the company are used up.",
  new: "The half for writers no agent has answered yet is used up.",
};

/**
 * What a window without room does to one more email, as the engine says it (`may`, `until`): to
 * everybody's, or to those alone whose part is used up. The largest such part says it, since nobody in
 * a smaller one gets in then either. An agent's own window holds up that agent's.
 */
function spentWords(b: EmailBudget, agent: string | undefined, now: number): string {
  const to = agent ? ` to ${agent}` : "";
  const until = (room: EmailRoom) => (room.until ? fmtAt(room.until, now) : "");
  if (b.may === "yes") {
    const part = b.shares.find((share) => share.may !== "yes");
    return part
      ? `${PART_USED_UP[part.of]} Their emails${to} ` +
          `${part.may === "no" ? "are refused" : "wait"} until ` +
          `${until(part) || "there is room again"}.`
      : "";
  }
  const at = until(b);
  const refused = b.may === "no";
  if (b.counts === "received")
    return (
      `Used up${at && ` until ${at}`}. ` +
      (refused
        ? `Until then an email${to} is refused, and whoever wrote it is told the date.`
        : `Emails${to} wait at the mail servers they come from, which try again.`)
    );
  const writes = agent ? `${agent} writes` : "your agents write";
  const own = !at
    ? `What is left is kept for answers, and those still go out. Whatever else ${writes} waits ` +
      "until there is room again."
    : refused
      ? `Used up until ${at}. Until then ${agent ?? "your agents"} can’t write ` +
        `an email, and ${agent ? "is" : "are"} told the date.`
      : `Used up until ${at}. What ${writes} waits, and leaves then.`;
  return `${own} New emails${to} aren’t taken either, since no answer to them could go out.`;
}
