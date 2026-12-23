/**
 * What each server said as it logged the error a finding is about (`engine_errors`).
 * EACH SERVER'S OWN WORDS, since one name can come of two causes on two of them.
 *
 * THE ERROR MAY BE OVER before its finding closes, which the Advisor's next check
 * does: the page then says it stopped, rather than showing nothing. One an alarm
 * explains by now says which, since what ends it is what ends that alarm.
 */

import { Text } from "@crewlethq/ui";
import { AgoTime } from "~/components/AgoTime.tsx";
import { QueryState } from "~/components/common.tsx";
import { alarmTitle } from "~/lib/alarms.ts";
import { plural } from "~/lib/format.ts";
import type { EngineErrorNode } from "~/contract/engineErrors.ts";
import type { AdvisorFindingDetail } from "~/protocol/advisorFindings.ts";
import { useEngineErrors } from "./api.ts";

export function LoggedError({ finding: f }: { finding: AdvisorFindingDetail }) {
  const read = useEngineErrors();
  const row = read.data?.errors.find((e) => e.name === f.item);
  const nodes = row?.nodes ?? [];
  const silent = read.data?.silent ?? [];
  return (
    <section className="col gap-2" aria-labelledby="advisor-logged">
      <Text as="h3" variant="label" id="advisor-logged">
        What the servers said
      </Text>
      <QueryState
        error={read.error}
        refusal={read.refusal}
        detail={read.detail}
        loading={read.loading && !read.data}
      >
        {nodes.length > 0 ? (
          <ul className="run-ledger">
            {nodes.map((n) => (
              <SaidRow key={n.node} said={n} />
            ))}
          </ul>
        ) : null}
        {row && row.explained_by.length > 0 ? (
          <Text as="p" variant="caption" tone="secondary">
            Put down to {row.explained_by.length === 1 ? "an alarm" : "alarms"}:{" "}
            {row.explained_by.map(alarmTitle).join(", ")}.
          </Text>
        ) : null}
        {read.data && nodes.length === 0 ? (
          <Text as="p" variant="caption" tone="secondary">
            No server that is running logged it in the last hour, so it may be over. The Advisor's
            next check says.
          </Text>
        ) : null}
        {silent.length > 0 ? (
          <Text as="p" variant="caption" tone="secondary">
            Just started, and not heard from yet: {silent.join(", ")}.
          </Text>
        ) : null}
      </QueryState>
    </section>
  );
}

/** One server's newest line of it, under how often it came there. */
export function SaidRow({ said: n }: { said: EngineErrorNode }) {
  return (
    <li className="run step-mark">
      <div className="run-head">
        <span className="mono t-caption">{n.node}</span>
        <span className="t-caption muted">
          {plural(n.lines, "time")} in the last hour, most recently <AgoTime value={n.last} />
        </span>
      </div>
      {n.said && <div className="mono t-caption">{n.said}</div>}
    </li>
  );
}
