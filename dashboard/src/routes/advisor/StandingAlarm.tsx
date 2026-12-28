/**
 * Where the alarm a finding is about stands now: on which nodes and since when (`fleet`), or
 * what the engine last heard of the one model, tool server or node it is about (`llm_entries`,
 * `mcp_servers_status`, `retention`); and what each node said of the errors the engine puts
 * down to it (`engine_errors`).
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
import { marked } from "~/ui/Problems.tsx";
import { useEngineErrors, useEntryAlarms, useFleetAlarms } from "./api.ts";
import { SaidRow } from "./LoggedError.tsx";

export function StandingAlarm({ finding: f }: { finding: AdvisorFindingDetail }) {
  const kind = f.alarm ?? "";
  return (
    <>
      <section className="col gap-2" aria-labelledby="advisor-alarm">
        <Text as="h3" variant="label" id="advisor-alarm">
          Where it stands
        </Text>
        {f.subject.kind === "alarm" ? (
          <OnNodes finding={f} kind={kind} />
        ) : (
          <OfOne finding={f} kind={kind} />
        )}
      </section>
      <PutDownToIt kind={kind} />
    </>
  );
}

/** When a finding whose alarm has cleared closes; nothing once it has. */
const closesWords = (f: AdvisorFindingDetail) =>
  f.state === "open"
    ? ` The finding closes once it has stayed clear for ${CLOSES_AFTER_MINUTES} minutes.`
    : "";

/** Each node the alarm stands on, and those that have not said. */
function OnNodes({ finding: f, kind }: { finding: AdvisorFindingDetail; kind: string }) {
  const read = useFleetAlarms();
  const nodes = read.data?.nodes ?? [];
  const on = nodes.flatMap((n) =>
    (n.alarms ?? []).filter((a) => a.kind === kind).map((a) => ({ node: n.id, since: a.since })),
  );
  const silent = nodes.filter((n) => !n.alarms).map((n) => n.id);
  return (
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
          {closesWords(f)}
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
  );
}

/** The page of each kind of thing an alarm is about, by its subject's kind. */
const ENTRY_PAGES: Readonly<Record<string, string[]>> = {
  model: ["settings", "models"],
  tool_server: ["settings", "mcp-tools", "servers"],
  node: ["settings", "nodes"],
};

/** The one thing the alarm is about, with what the engine last heard of it. */
function OfOne({ finding: f, kind }: { finding: AdvisorFindingDetail; kind: string }) {
  const { alarms, ...read } = useEntryAlarms(f.subject.kind);
  const entry = alarms.find((a) => a.kind === kind)?.entries?.find((e) => e.key === f.subject.id);
  const page = ENTRY_PAGES[f.subject.kind];
  const name = <span className="mono">{f.subject.name}</span>;
  return (
    <QueryState
      error={read.error}
      refusal={read.refusal}
      detail={read.detail}
      loading={read.loading && !read.data}
    >
      {entry ? (
        <ul className="run-ledger">
          <li className="run step-mark">
            <div className="run-head">
              {page ? (
                <Link href={href([...page, f.subject.id])} size="caption">
                  {name}
                </Link>
              ) : (
                name
              )}
              {entry.since ? (
                <span className="t-caption muted">
                  began <AgoTime value={entry.since} />
                </span>
              ) : null}
            </div>
            {/* A NODE'S IS THE ENGINE'S OWN SENTENCE, drawn with its instants in the reader's
                zone; a vendor's or a server's words may hold a link, and are drawn as text. */}
            <div className="t-caption">
              {f.subject.kind === "node" ? marked(entry.detail, "inherit") : entry.detail}
            </div>
          </li>
        </ul>
      ) : read.data ? (
        <Text as="p" variant="caption" tone="secondary">
          This alarm has cleared.
          {closesWords(f)}
        </Text>
      ) : null}
    </QueryState>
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
        href={drawnOnBackups(kind) ? href(to.path, to.query) : href(home.path, home.query)}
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
