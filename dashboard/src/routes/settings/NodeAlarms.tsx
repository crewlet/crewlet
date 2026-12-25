/**
 * The alarms about the company's nodes, as the engine raised them (`GET /fleet`'s `alarms`):
 * at the top of the Nodes page, and on the page of the one node each is about.
 *
 * A NODE THAT SHOULD RUN AND DOESN'T MAY BE IN NO OTHER LIST THERE: it holds no lease, and one
 * that died at its work never told anybody it was leaving. So its alarm is the way to it.
 */

import { Card } from "@crewlethq/ui";
import { TriangleAlertGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { AgoTime } from "~/components/AgoTime.tsx";
import { NODE_GONE_ALARM } from "~/contract/alarms.ts";
import { AlarmFinding, useAlarmFindings } from "~/lib/alarmFindings.tsx";
import { alarmTitle } from "~/lib/alarms.ts";
import type { FleetAnswer } from "~/protocol/index.ts";

/** Those there are, or nothing: `node`'s alone on its own page. */
export function NodeAlarms({ answer, node }: { answer: FleetAnswer; node?: string }) {
  const alarms = (answer.alarms ?? []).filter(
    (a) => a.about === "node" && (node === undefined || a.name === node),
  );
  const findingOf = useAlarmFindings(alarms.length > 0);
  if (alarms.length === 0) return null;
  return (
    <Card padding="none">
      <Card.Header icon={<TriangleAlertGlyph size="sm" />} count={alarms.length}>
        <Card.Title>Alarms</Card.Title>
      </Card.Header>
      <ul className="alarm-rows">
        {alarms.map((a) => {
          const finding = findingOf(a.kind, a.name);
          return (
            <li key={`${a.kind}:${a.name}`} className="alarm-row">
              <span className="alarm-row-glyph" aria-hidden>
                <TriangleAlertGlyph size="sm" />
              </span>
              <div className="alarm-body">
                <p className="alarm-title">
                  {alarmTitle(a)}
                  {node === undefined && (
                    <>
                      {": "}
                      <a className="t-link mono" href={href(["settings", "nodes", a.name])}>
                        {a.name}
                      </a>
                    </>
                  )}
                </p>
                <p>{a.person}</p>
                <p className="t-caption muted">
                  Raised <AgoTime value={a.since} />.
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
                </p>
              </div>
            </li>
          );
        })}
      </ul>
    </Card>
  );
}
