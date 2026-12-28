/**
 * The alarms about the company's nodes, as the engine raised them (`GET /fleet`):
 * at the top of the Nodes page, on the page of the one node each is about, over the settings that all
 * nodes have one value of, and those of agents' email on its own page.
 *
 * A NODE THAT SHOULD RUN AND DOESN'T MAY BE IN NO OTHER LIST THERE: it holds no lease, and one
 * that died at its work never told anybody it was leaving. So its alarm is the way to it.
 */

import { Card } from "@crewlethq/ui";
import type { ReactNode } from "react";
import { TriangleAlertGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { FLEET_SETTING_NOT_SET_ALARM, NODE_GONE_ALARM } from "~/contract/alarms.ts";
import { AlarmFinding, useAlarmFindings } from "~/lib/alarmFindings.tsx";
import { alarmTitle, EMAIL_ALARMS, FLEET_SETTING_ALARMS } from "~/lib/alarms.ts";
import type { FleetAnswer } from "~/protocol/index.ts";

/** Those there are, or nothing: `node`'s alone on its own page. */
export function NodeAlarms({ answer, node }: { answer: FleetAnswer; node?: string }) {
  const alarms = (answer.alarms ?? []).filter(
    (a) => a.about === "node" && (node === undefined || a.name === node),
  );
  const findingOf = useAlarmFindings(alarms.length > 0);
  return (
    <Alarms
      rows={alarms.map((a) => {
        const finding = findingOf(a.kind, a.name);
        return {
          ...a,
          at: node === undefined ? ["settings", "nodes", a.name] : null,
          then: (
            <>
              {a.kind === NODE_GONE_ALARM && (
                <>
                  {" If it keeps the company’s data and won’t return, evict it under "}
                  <a className="t-link prose-link" href={href(["settings", "backups"])}>
                    Backups &amp; retention
                  </a>
                  .
                </>
              )}
              {finding && (
                <>
                  {" "}
                  <AlarmFinding finding={finding} />.
                </>
              )}
            </>
          ),
        };
      })}
    />
  );
}

/**
 * Those about the settings that all nodes have one value of, which a node raises among its own. THE
 * NODE IS NAMED WHERE IT IS ITS FILE that the alarm is about: whichever one brings the settings about
 * raises the other, which is of no node.
 */
export function FleetSettingAlarms({ answer }: { answer: FleetAnswer }) {
  return (
    <Alarms
      rows={answer.nodes.flatMap(({ id, alarms = [] }) =>
        alarms
          .filter((a) => a.kind.startsWith(FLEET_SETTING_ALARMS))
          .map((a) => ({
            ...a,
            name: id,
            at:
              a.kind === FLEET_SETTING_NOT_SET_ALARM ? ["settings", "nodes", id, "settings"] : null,
          })),
      )}
    />
  );
}

/** Those about agents' email, each beside the node that raised it. */
export function EmailAlarms({ answer }: { answer: FleetAnswer }) {
  return (
    <Alarms
      rows={answer.nodes.flatMap(({ id, alarms = [] }) =>
        alarms
          .filter((a) => a.kind.startsWith(EMAIL_ALARMS))
          .map((a) => ({ ...a, name: id, at: ["settings", "nodes", id] })),
      )}
    />
  );
}

/** One alarm of the list. */
interface AlarmRow {
  kind: string;
  title?: string;
  person?: string;
  /** Empty where the node didn't say. */
  since: string;
  /** The node it is about or that raised it, and the page to open for that, null for none. */
  name: string;
  at: string[] | null;
  /** What is said after when it was raised. */
  then?: ReactNode;
}

function Alarms({ rows }: { rows: readonly AlarmRow[] }) {
  if (rows.length === 0) return null;
  return (
    <Card padding="none">
      <Card.Header icon={<TriangleAlertGlyph size="sm" />} count={rows.length}>
        <Card.Title>Alarms</Card.Title>
      </Card.Header>
      <ul className="alarm-rows">
        {rows.map((a) => (
          <li key={`${a.kind}:${a.name}`} className="alarm-row">
            <span className="alarm-row-glyph" aria-hidden>
              <TriangleAlertGlyph size="sm" />
            </span>
            <div className="alarm-body">
              <p className="alarm-title">
                {alarmTitle(a)}
                {a.at && (
                  <>
                    {": "}
                    <a className="t-link mono" href={href(a.at)}>
                      {a.name}
                    </a>
                  </>
                )}
              </p>
              <p>{a.person}</p>
              {(a.since || a.then) && (
                <p className="t-caption muted">
                  {a.since && (
                    <>
                      Raised <AgoTime value={a.since} />.
                    </>
                  )}
                  {a.then}
                </p>
              )}
            </div>
          </li>
        ))}
      </ul>
    </Card>
  );
}
