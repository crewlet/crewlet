/**
 * The same projects as the directory's table, each as a card: for choosing one by what it is for
 * and how far it is, where the table is for comparing their numbers. Both draw one answer in the
 * engine's order, so a card is never a project the table would not list.
 */

import { useMemo } from "react";
import { AvatarStack, CardGrid } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { liveRowFor, type OrgIndex, type Seat } from "~/lib/seats.ts";
import { workTurnsOf } from "~/lib/seatturn.ts";
import { useAgents } from "~/lib/store-hooks.ts";
import { projectPath, targetLabel } from "~/lib/work.ts";
import type { AgentRow, WorkProjectRow } from "~/protocol/index.ts";
import { seatBadge } from "~/ui/SeatAvatar.tsx";
import { SubjectCard } from "~/ui/surface.tsx";
import { ProjectRing, progressWords } from "./census.tsx";

/** The seats with a turn on one of each project's tasks, by project key, in the chart's order. */
export function workingByProject(
  seats: readonly Seat[],
  agents: readonly AgentRow[],
): Map<string, Seat[]> {
  const out = new Map<string, Seat[]>();
  for (const seat of seats) {
    const on = new Set(workTurnsOf(liveRowFor(agents, seat)).map((t) => t.work_item?.project));
    for (const key of on) if (key) out.set(key, [...(out.get(key) ?? []), seat]);
  }
  return out;
}

export function ProjectCards({
  rows,
  index,
}: {
  rows: readonly WorkProjectRow[];
  index: OrgIndex;
}) {
  const agents = useAgents();
  const working = useMemo(() => workingByProject(index.seats, agents), [index, agents]);
  return (
    <CardGrid as="ul" columns={4} min="lg" aria-label="Projects">
      {rows.map((row) => {
        const on = working.get(row.key) ?? [];
        return (
          <li key={row.key}>
            <SubjectCard
              face={<ProjectRing counts={row.task_counts} />}
              name={
                <>
                  {row.name || row.key} <span className="key-mark">{row.key}</span>
                </>
              }
              quiet={row.purpose && <span className="clamp">{row.purpose}</span>}
              href={href(projectPath(row.key))}
            >
              <div className="project-card-foot">
                <span>{progressWords(row.task_counts)}</span>
                {row.target_date && (
                  <span className="muted">
                    <span className="sr-only">Target </span>
                    {targetLabel(row.target_date)}
                  </span>
                )}
                {on.length > 0 && (
                  <AvatarStack
                    className="project-card-agents"
                    size="sm"
                    max={4}
                    label={`Working on it: ${on.map((s) => s.name).join(", ")}`}
                    members={on.map((s) => ({
                      ...seatBadge(s.name, s.kind, s.avatar),
                      id: s.handle,
                    }))}
                  />
                )}
              </div>
            </SubjectCard>
          </li>
        );
      })}
    </CardGrid>
  );
}
