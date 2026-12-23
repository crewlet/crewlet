/**
 * Where the alarm a finding is about stands now, on which nodes and since when (`fleet`),
 * and what each of them said of the errors the engine puts down to it (`engine_errors`).
 *
 * THE ALARM MAY BE OVER before its finding closes, which waits for it to stay clear: the
 * page then says so, rather than showing nothing.
 */

import { Link, Text } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { QueryState } from "~/components/common.tsx";
import { CLOSES_AFTER_MINUTES } from "~/contract/alarms.ts";
import { alarmHome, alarmsLink, drawnOnBackups } from "~/lib/alarms.ts";
import type { AdvisorFindingDetail } from "~/protocol/advisorFindings.ts";
import { useEngineErrors, useFleetAlarms } from "./api.ts";
import { SaidRow } from "./LoggedError.tsx";

export function StandingAlarm({ finding: f }: { finding: AdvisorFindingDetail }) {
  const kind = f.subject.id;
  const read = useFleetAlarms();
  const nodes = read.data?.nodes ?? [];
  const on = nodes.flatMap((n) =>
    (n.alarms ?? []).filter((a) => a.kind === kind).map((a) => ({ node: n.id, since: a.since })),
  );
  const silent = nodes.filter((n) => !n.alarms).map((n) => n.id);
  return (
    <>
      <section className="col gap-2" aria-labelledby="advisor-alarm">
        <Text as="h3" variant="label" id="advisor-alarm">
          Where it stands
        </Text>
        <QueryState
          error={read.error}
          refusal={read.refusal}
          detail={read.detail}
          loading={read.loading && !read.data}
        >
          {on.length > 0 ? (
            <ul className="run-ledger">
              {on.map((a) => (
                <li key={a.node} className="run step-mark">
                  <div className="run-head">
                    <Link href={href(["settings", "nodes", a.node])} size="caption">
                      <span className="mono">{a.node}</span>
                    </Link>
                    {a.since ? (
                      <span className="t-caption muted">
                        raised <AgoTime value={a.since} />
                      </span>
                    ) : null}
                  </div>
                </li>
              ))}
            </ul>
          ) : null}
          {read.data && on.length === 0 ? (
            <Text as="p" variant="caption" tone="secondary">
              No node has this alarm now.
              {f.state === "open"
                ? ` The finding closes once it has stayed clear for ${CLOSES_AFTER_MINUTES} minutes.`
                : ""}
            </Text>
          ) : null}
          {/* THE ANSWERING NODE'S OWN LIST is the one its section draws, with
              what it measured, so the way there is only as good as that node's
              having the alarm. */}
          {on.some((a) => a.node === read.data?.this_node) ? <Measured kind={kind} /> : null}
          {silent.length > 0 ? (
            <Text as="p" variant="caption" tone="secondary">
              Just started, and not heard from yet: {silent.join(", ")}.
            </Text>
          ) : null}
        </QueryState>
      </section>
      <PutDownToIt kind={kind} />
    </>
  );
}

/** Where the alarm is drawn with what was measured. */
function Measured({ kind }: { kind: string }) {
  const home = alarmHome(kind);
  const to = alarmsLink();
  return (
    <Text as="p" variant="caption" tone="secondary">
      What was measured is on{" "}
      <a
        className="prose-link"
        href={drawnOnBackups(kind) ? href(to.path, to.query) : href(home.path)}
      >
        {home.label}
      </a>
      .
    </Text>
  );
}

/** The errors the engine puts down to the alarm, each with every node's own words; nothing where there are none. */
function PutDownToIt({ kind }: { kind: string }) {
  const read = useEngineErrors();
  const errors = (read.data?.errors ?? []).filter((e) =>
    e.explained_by.some((a) => a.kind === kind),
  );
  if (errors.length === 0 && !read.error) return null;
  return (
    <section className="col gap-2" aria-labelledby="advisor-alarm-errors">
      <Text as="h3" variant="label" id="advisor-alarm-errors">
        Errors put down to it
      </Text>
      <QueryState
        error={read.error}
        refusal={read.refusal}
        detail={read.detail}
        loading={read.loading && !read.data}
      >
        {errors.map((e) => (
          <div key={e.name} className="col gap-1">
            <Text as="h4" variant="caption">
              <span className="mono">{e.name}</span>
            </Text>
            <ul className="run-ledger" aria-label={e.name}>
              {e.nodes.map((n) => (
                <SaidRow key={n.node} said={n} />
              ))}
            </ul>
          </div>
        ))}
      </QueryState>
    </section>
  );
}
