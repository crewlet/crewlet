/**
 * One team's panel, over Structure's Table: who leads it, how many people and agents it has, where
 * its tasks are filed, what it is for, its own members and the teams inside it. A team has no page
 * of its own; this panel is what a link to one opens (`lib/seats.ts`'s `unitPlace`).
 *
 * IT READS THE PUSHED TREE AND ASKS NOTHING: the org arrives whole with the handshake and is
 * replaced whole when a configuration activates, so a panel opened from a pasted address draws
 * with nothing else on screen, and between a builder's save and this node applying it, it has not
 * moved.
 */

import { useMemo } from "react";
import {
  DescriptionList,
  EmptyState,
  HeadingLevelProvider,
  Skeleton,
  headingTag,
  nextHeadingLevel,
  useHeadingLevel,
  type DescriptionListEntry,
} from "@crewlethq/ui";
import { ArrowRightGlyph, NetworkGlyph } from "@crewlethq/icons/glyphs";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { href } from "~/app/router.tsx";
import { PROJECT_PAGE } from "~/contract/work.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtCount, plural } from "~/lib/format.ts";
import { projectsByUnit } from "~/lib/orgchart.ts";
import {
  activityOf,
  indexOrg,
  labelOf,
  liveRowFor,
  seatPath,
  seatResolvers,
  stateLine,
  statusOf,
  unitByKey,
  type NameOf,
  type Seat,
  type Unit,
} from "~/lib/seats.ts";
import { useAgents, useConnection, useOrg } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { TeamTile } from "~/ui/TeamTile.tsx";
import { Part, Row, RowList } from "~/ui/surface.tsx";

/**
 * Every live project filed to each unit, by unit key, from Worklet. A
 * company on another tracker answers nothing, and a unit then carries no key
 * rather than a wrong one, as it does for a reader without Worklet, who is
 * not asked.
 */
function useUnitProjects(): Map<string, string[]> {
  const { worklet } = useViewer();
  const projects = useQuery(
    "work_projects",
    { limit: PROJECT_PAGE },
    { pollMs: 120_000, enabled: worklet },
  );
  const rows = projects.error ? undefined : projects.data?.projects;
  return useMemo(() => projectsByUnit(rows ?? []), [rows]);
}

/** A seat's face. One that waits for somebody is marked by its row, never twice. */
function SeatFace({ seat, status }: { seat: Seat; status?: ReturnType<typeof statusOf> }) {
  return (
    <SeatAvatar
      name={seat.name}
      kind={seat.kind === "human" ? "human" : "agent"}
      avatar={seat.avatar}
      status={status}
      size="sm"
      decorative
    />
  );
}

/** A team's own members: what each does now under the name, and their role at the end. */
function Members({ seats, nameOf }: { seats: readonly Seat[]; nameOf: NameOf }) {
  const agents = useAgents();
  const now = useNow();
  return (
    <RowList label="Members">
      {seats.map((seat) => {
        const about = { name: seat.name, end: seat.title || undefined, href: href(seatPath(seat)) };
        if (seat.kind === "human") {
          return (
            <Row
              key={seat.key}
              {...about}
              face={<SeatFace seat={seat} />}
              quiet={seat.availability || "Person"}
            />
          );
        }
        const row = liveRowFor(agents, seat);
        const state = activityOf(row);
        return state === "needs" ? (
          <Row
            key={seat.key}
            {...about}
            face={<SeatFace seat={seat} />}
            waits={labelOf(row, now, nameOf)}
          />
        ) : (
          <Row
            key={seat.key}
            {...about}
            face={<SeatFace seat={seat} status={statusOf(state)} />}
            quiet={stateLine(row, { now, seat, nameOf })}
          />
        );
      })}
    </RowList>
  );
}

/** The teams directly under one, each opening its own panel. */
function TeamsInside({ teams }: { teams: readonly Unit[] }) {
  return (
    <RowList label="Teams inside">
      {teams.map((team) => (
        <Row
          key={team.key}
          face={<TeamTile team={team} />}
          name={team.name}
          end={
            <>
              {team.effectiveLead?.name}
              <ArrowRightGlyph size="sm" />
            </>
          }
          href={peekHref({ kind: "unit", id: team.id })}
        />
      ))}
    </RowList>
  );
}

/**
 * What a team comes to. PEOPLE AND AGENTS ARE EVERYBODY IN IT, the teams inside included, which is
 * how big a team is to somebody who asks; the members under them are its own.
 */
function facts(
  unit: Unit,
  people: number,
  agents: number,
  projects: readonly string[],
): DescriptionListEntry[] {
  // THE EFFECTIVE LEAD, the nearest team's above where this one names none, and it says so:
  // hiding the difference is how somebody concludes that a team has nobody.
  const lead = unit.effectiveLead;
  return [
    [
      "Led by",
      lead ? (
        <>
          <a className="team-lead" href={href(seatPath(lead))}>
            <SeatAvatar
              name={lead.name}
              kind={lead.kind === "human" ? "human" : "agent"}
              avatar={lead.avatar}
              size="xs"
              decorative
            />
            {lead.name}
          </a>
          {unit.leadInherited && <span className="muted"> (inherited)</span>}
        </>
      ) : (
        "Nobody"
      ),
    ],
    ["People", fmtCount(people)],
    ["Agents", fmtCount(agents)],
    // ABSENT rather than "none" on a company whose tracker is not this engine's.
    ...(projects.length > 0
      ? [
          [
            "Tasks in",
            <span key="projects" className="team-projects">
              {projects.map((key) => (
                <a
                  key={key}
                  className="unit-key"
                  href={href(["worklet", key])}
                  title={`The ${key} project`}
                >
                  {key}
                </a>
              ))}
            </span>,
          ] as const,
        ]
      : []),
  ];
}

export function UnitPeek({ id }: { id: string }) {
  const org = useOrg();
  const projects = useUnitProjects();
  const { connected } = useConnection();
  const index = useMemo(() => indexOrg(org), [org]);
  const nameOf = useMemo(() => seatResolvers(index).seatName, [index]);
  const unit = unitByKey(index, id);
  const level = useHeadingLevel();

  if (!unit) {
    // THE STORE STARTS WITH AN EMPTY TREE, so until the connection is up an unknown key is a tree
    // that has not arrived, and never a team that does not exist.
    if (!connected) return <Skeleton variant="text" rows={6} label="Loading the teams" />;
    return (
      <EmptyState
        size="compact"
        icon={<NetworkGlyph size={32} />}
        title={`No team has the key “${id}”`}
        description="Teams are linked by key, which a rename keeps. It may have been removed, or the link used its name."
      />
    );
  }

  const Heading = headingTag(level);
  const people = unit.allSeats.filter((s) => s.kind === "human").length;
  const agents = unit.allSeats.length - people;
  return (
    <>
      <div className="team-head">
        <TeamTile team={unit} size="lg" />
        <div>
          <Heading className="team-name">
            <span className="sr-only">Team </span>
            {unit.name}
          </Heading>
          <p className="t-caption muted">
            {unit.parent ? (
              <>
                Inside{" "}
                <a className="prose-link" href={peekHref({ kind: "unit", id: unit.parent.id })}>
                  {unit.parent.name}
                </a>
              </>
            ) : (
              `${plural(people, "person", "people")}, ${plural(agents, "agent")}`
            )}
          </p>
        </div>
      </div>
      <HeadingLevelProvider level={nextHeadingLevel(level)}>
        <div className="team-panel">
          <DescriptionList
            fit
            className="team-facts"
            aria-label="About the team"
            items={facts(unit, people, agents, projects.get(unit.id) ?? [])}
          />
          {/* ALWAYS SAID, also where nobody wrote one: a purpose that is missing from the panel reads
              as one the reader did not scroll to. */}
          <p className="t-body measure">
            {unit.purpose || (
              <span className="muted">Nobody has written what this team is for.</span>
            )}
          </p>
          <Part title="Members">
            {unit.seats.length > 0 ? (
              <Members seats={unit.seats} nameOf={nameOf} />
            ) : (
              <p className="t-body muted">
                {unit.allSeats.length > 0
                  ? "Everybody in it is in one of the teams inside."
                  : "Nobody is in this team. Tasks filed to it go to its lead, if it has one."}
              </p>
            )}
          </Part>
          {unit.children.length > 0 && (
            <Part title="Teams inside">
              <TeamsInside teams={unit.children} />
            </Part>
          )}
        </div>
      </HeadingLevelProvider>
    </>
  );
}
