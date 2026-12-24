/**
 * Recurring work: what fires, when it next fires, and how it last went.
 *
 * THE NAMES HERE ARE THE SERVER'S. This screen used to read `scope`,
 * `scope_name`, `last_run` and `last_outcome` off a schedule and `name`,
 * `scope_name` and `detail` off a run; `schedule.Row` serialises `scope_type`
 * and `scope_id` and has no last-run field at all, and a fire's row carries
 * `schedule_name`, `fire_label`, `target_handle`, `scheduled_at` and
 * `trace_id`. Seven cells rendered `undefined` on every row, and the sort and
 * row keys they were built from collapsed every row onto one key.
 *
 * The last fire is JOINED from the history rather than read off the row, on
 * the identity the dispatch ledger keys a fire on, (scope_type, scope_id,
 * name), because that is where the fact actually lives.
 *
 * THE ID IS NOT THE NAME. `scope_id` is the scope's IDENTITY — a seat's agent
 * id, a unit's key — which a rename does not move, so every key, join and
 * address here is built from it. `scope_name` is what a person reads (the
 * seat's handle, the unit's key) and draws and links the scope and nothing
 * else ([scopeName]): drawn from the id, a role schedule's scope read as a
 * uuid and linked to a page nobody has.
 *
 * AND A FIRE HAS SIX OUTCOMES. The scheduler records `fired`,
 * `fired_manually` (a person ran it now, off its cron), `skipped_catchup`,
 * `skipped_paused` or `skipped_held`, and the history reports a fire its
 * seat did not run, because a later fire of the schedule ran in its place, as
 * `skipped_superseded`. None of them is a turn's outcome, so "recent
 * failures" counted a value the engine cannot emit and read 0 for ever on
 * every company. What it can honestly say is how many ticks were skipped:
 * the catchup cap doing its job, a node that was down too long, a seat a
 * person had paused, or fires that waited for a seat that could not work and
 * ran once, as the latest.
 *
 * AND A SCHEDULE'S TIMES ARE ON ITS OWN CLOCK, named (`scheduleClock.ts`): the
 * fires after the next, the tick a fire stood for and the next fire's hint are
 * drawn in the zone the schedule fires in, with the reader's own time beside
 * them only where the two clocks differ.
 *
 * THE SCHEDULE'S CONTROLS ARE `ScheduleControls.tsx`'s: New schedule on the
 * list, and Run now, Edit, Pause or Resume and Delete on a schedule's page and
 * its peek.
 */

import { useMemo, type ReactNode } from "react";
import { QueryState } from "~/components/common.tsx";
import {
  AvatarStack,
  ButtonLink,
  Card,
  EmptyState,
  EmptyValue,
  Skeleton,
  StatCard,
  StatGroup,
  Tag,
  InlineCode,
  TableDateCell,
  TableEntityCell,
  TableTextCell,
  PageNote,
  Text,
  type DataGridActivationEvent,
  type DataGridColumn,
  peekClickHandler,
} from "@crewlethq/ui";
import {
  CalendarGlyph,
  FileTextGlyph,
  CircleAlertGlyph,
  ClockGlyph,
} from "@crewlethq/icons/glyphs";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { linkedSeat } from "~/app/frame/cells.tsx";
import { ObjectHeader, type Fact } from "~/app/frame/ObjectHeader.tsx";
import { PropertiesRail } from "~/app/frame/PropertiesRail.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { usePeekNeighbours } from "~/app/frame/PeekHost.tsx";
import type { ObjectRef } from "~/app/frame/objects.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { seatBadge } from "~/ui/SeatAvatar.tsx";
import { useOrg } from "~/lib/store-hooks.ts";
import { indexOrg, seatLookup, seatPath, unitPlace } from "~/lib/seats.ts";
import { describe as describeCron, nextFires } from "~/lib/cron.ts";
import {
  fmtDateTime,
  fmtDuration,
  inTime,
  inTimeExact,
  parseUTC,
  relTime,
  tsKey,
  plural,
} from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import type { LogRefusal, QueryRefusal, ScheduleRow, ScheduleRunRow } from "~/protocol/index.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { usePageLabels } from "~/app/Shell.tsx";
import { href, useNavigator } from "~/app/router.tsx";
import { closedBy } from "~/app/nav.ts";
import { useViewer } from "~/lib/viewer.ts";
import { zone as readerZone } from "~/lib/prefs.ts";
import { NotFound } from "../NotFound.tsx";
import { NewScheduleButton, ScheduleActions } from "./ScheduleControls.tsx";
import { CompanyFollowUps, followUpPlace } from "./FollowUps.tsx";
import { FOLLOWUP_SCOPE } from "~/contract/followups.ts";
import { scopeLabel, type Who } from "./scheduleWords.ts";
import {
  clocksDiffer,
  onClock,
  onClockNamed,
  scheduleTimeHint,
  yourTime,
  zoneWords,
} from "./scheduleClock.ts";
import { ago } from "~/lib/ago.ts";

/** Where the company document a schedule is written in is read. */
const CONFIG_PATH = ["settings", "config"];

/** A fire's five outcomes, and nothing else (see the note above).
 *
 *  NO SKIP IS AMBER. Amber is the one state that asks for a person, and no
 *  skip does: a paused seat's fire follows the decision somebody already
 *  made, a missed tick outside the catchup window is the cap doing its job,
 *  and a fire a later one replaced is the seat doing the duty once, as of now.
 *  A catchup skip was drawn amber, beside the raw enum, on every row of a
 *  company whose node had been down overnight: a page of warnings about
 *  nothing anybody could act on. */
const OUTCOME_TONE: Record<string, "success" | "neutral"> = {
  fired: "success",
  fired_manually: "success",
  skipped_catchup: "neutral",
  skipped_paused: "neutral",
  skipped_held: "neutral",
  skipped_superseded: "neutral",
} satisfies Record<FireOutcome, "success" | "neutral">;

/** What each outcome is called on screen: the history's enum is a wire value,
 *  and `skipped_catchup` in a pill is a column name, not a word. */
const OUTCOME_LABEL: Record<string, string> = {
  fired: "fired",
  fired_manually: "fired · run now",
  skipped_catchup: "skipped · missed",
  skipped_paused: "skipped · paused",
  skipped_held: "skipped · on hold",
  skipped_superseded: "skipped · replaced",
} satisfies Record<FireOutcome, string>;

/**
 * An outcome as a pill: the word, the tone, and why a skip was one. `count` is
 * how many fires in a row it stands for, where that is more than one.
 */
export function OutcomeTag({ outcome, count = 1 }: { outcome: string; count?: number }) {
  const label = OUTCOME_LABEL[outcome] ?? outcome;
  const why = OUTCOME_WHY[outcome];
  if (count <= 1) {
    return (
      <Tag variant={OUTCOME_TONE[outcome] ?? "neutral"} title={why}>
        {label}
      </Tag>
    );
  }
  return (
    <Tag
      variant={OUTCOME_TONE[outcome] ?? "neutral"}
      title={why ? `${why}: ${count} in a row` : `${count} in a row`}
    >
      {label} ×{count}
    </Tag>
  );
}

/** Why a fire was skipped or run by hand, for the badge's title: one sentence
 *  per outcome but the cron's own fire, held to the history's own vocabulary
 *  by the type so a new one cannot arrive unexplained. */
const OUTCOME_WHY: Record<string, string> = {
  fired_manually: "A person ran it now, outside its schedule",
  skipped_catchup: "Missed, and too late to send",
  skipped_paused: "The seat was paused",
  skipped_held: "The company was on hold",
  skipped_superseded: "A later fire of this schedule ran in its place",
} satisfies Record<Exclude<FireOutcome, "fired">, string>;

/** Every outcome the history can report for a fire. */
type FireOutcome = Exclude<ScheduleRunRow["outcome"], "">;

/**
 * Who a schedule wakes, in a cell: one seat by name, several by face and count.
 *
 * THE FACES ARE THE CHART'S. Each badge is the seat's own (`seatBadge`), as
 * every other badge of a seat is, and the kit takes an agent's initials past
 * its leading "agent" word, so "Agent SWE", "Agent Frontend SWE" and "Agent AI
 * Systems Engineer" are SW, FS and AS here as they are on the chart and the
 * roster, rather than AS, AI and AA, three badges nobody could match to a card. And at the kit's
 * default step, the design's stack: at the extra-small one the 8px each badge
 * is overlapped by cut every monogram's second letter away.
 */
export function Wakes({ runners, who }: { runners: string[]; who: Who }) {
  if (runners.length === 0) return <EmptyValue label="Nobody" />;
  // ONE SEAT IS THE GRID'S SEAT CELL, which keeps the whole name and the
  // handle on hover: as a chip, a name cut in a narrow column had neither.
  if (runners.length === 1) {
    return <TableEntityCell {...linkedSeat({ handle: runners[0]!, ...who(runners[0]!) })} />;
  }
  const names = runners.map((h) => who(h).name);
  return (
    <span className="row gap-1" title={names.join(", ")}>
      <AvatarStack
        max={3}
        decorative
        members={runners.map((h) => {
          const seat = who(h);
          return { id: h, ...seatBadge(seat.name, seat.kind, seat.avatar) };
        })}
      />
      {/* ELLIPSISED, never clipped: in a column held at its cap beside a
          peek the count was cut to "3 sea" at the cell's edge. The whole
          answer is the title's and the screen reader's. */}
      <span className="t-caption truncate">{plural(runners.length, "seat")}</span>
      <span className="sr-only">: {names.join(", ")}</span>
    </span>
  );
}

/**
 * The narrowest a schedule's name is drawn in a grid: twelve ems, which holds
 * a name like `morning-tracker-review` whole. A schedule's name is a slug, one
 * word the engine made of the author's, so a column narrower than the word is
 * a column that says nothing — beside a peek at 1280 the runs grid drew every
 * one as "b.". ONE FLOOR FOR BOTH GRIDS, because the two name one thing.
 */
const NAME_FLOOR = "12rem";

/**
 * The narrowest the one schedule's Woke column is drawn: a seat's badge and a
 * name like "Agent Frontend SWE" whole. It is the column that FILLS that grid,
 * so this is only the width below which it would start cutting names.
 */
const WOKE_FLOOR = "12rem";

/**
 * The track an outcome column takes: its own content, whole. A grid caps a
 * content-sized column at a fifth of itself because a value like a seat's name
 * has no ceiling; an outcome does: it is one of [OUTCOME_LABEL]'s four
 * words — so the cap only ever cut the skip pills.
 */
const OUTCOME_WIDTH = "max-content";

/** The identity a fire and a schedule row share. */
function identity(scopeType: string, scopeID: string, name: string): string {
  return `${scopeType}:${scopeID}:${name}`;
}

const rowID = (s: ScheduleRow) => identity(s.scope_type, s.scope_id, s.name);
const runID = (r: ScheduleRunRow) => identity(r.scope_type, r.scope_id, r.schedule_name);

/**
 * A grid row's click, for a row that is also a link: a plain press or `enter`
 * runs `go`, and a press the browser owns (a modifier, the middle button)
 * follows the row's real link, as `peekClickHandler` decides.
 */
function activate(go: () => void, e: DataGridActivationEvent): void {
  if (!("button" in e)) {
    go();
    return;
  }
  peekClickHandler(go)?.(e);
}

/** Where a fire's row leads: its schedule's peek, or a follow-up's seat ([followUpPlace]). */
function fireHref(r: ScheduleRunRow): string {
  if (r.scope_type !== FOLLOWUP_SCOPE) {
    return peekHref(scheduleRef(r.scope_type, r.scope_id, r.schedule_name));
  }
  const place = followUpPlace(r.target_handle);
  return href(place.path, place.query);
}

/** What a fire is of: its schedule's name, or "Follow-up", whose name is its id. */
function fireName(r: ScheduleRunRow): string {
  return r.scope_type === FOLLOWUP_SCOPE ? "Follow-up" : r.schedule_name;
}

/** A fire's scope as its cell names it: a follow-up's is the seat that scheduled it. */
function fireScope(r: ScheduleRunRow): string {
  return r.scope_type === FOLLOWUP_SCOPE ? r.target_handle : scopeName(r);
}

/**
 * A schedule's address, as the FRAME spells it.
 *
 * THREE SEGMENTS JOINED BY A SLASH, which is `objects.ts`'s own grammar for
 * this kind and not a second spelling of [identity]: that one is a map key
 * inside this screen and may use whatever separator it likes, this one is
 * carried in a URL and read back by `KINDS.schedule.pathOf`. Both are all
 * three segments for the same reason — two units may each declare a
 * "standup", and a role and a unit may both — so an address that carried the
 * name alone would open whichever one the rail happened to find first.
 */
export function scheduleRef(scopeType: string, scopeId: string, name: string): ObjectRef {
  return { kind: "schedule", id: [scopeType, scopeId, name].join("/") };
}

/**
 * Where a scope's own page lives: a seat for a role schedule, a unit for a
 * unit one — FROM THE NAME AND NOT THE ID ([scopeName]): a link built from the
 * id would reach a uuid nobody has a page for.
 */
function scopePlace(
  scopeType: string,
  name: string,
): { path: string[]; query?: Record<string, string> } {
  return scopeType === "role"
    ? { path: seatPath({ handle: name, name }) }
    : unitPlace({ id: name });
}

/** What a person calls a scope: the seat's handle, the unit's key. */
function scopeName(row: { scope_name: string }): string {
  return row.scope_name;
}

/**
 * What a schedule IS — the four facts, in one order, for the page and the rail.
 *
 * ONE BUILDER, for the reason `ObjectHeader` exists: a schedule is recognised
 * by WHEN it fires, and "when" is two facts that are easy to mistake for each
 * other — the EXPRESSION, which is what its author wrote, and NEXT, which is
 * what the engine worked out from it in the row's own timezone. A page that
 * led with one and a rail that led with the other would make a reader
 * re-derive the schedule every time it changed frame.
 */
export function scheduleFacts(row: ScheduleRow, now: number, who: Who): Fact[] {
  return [
    {
      label: "Cron",
      // THE EXPRESSION OVER WHAT IT MEANS, as the grid the schedule was
      // opened from draws it — see [CronReading]. WHOLE, because the stack is
      // two lines by construction: clamped, the expression took the first and
      // the sentence under it was cut to "every 20 minutes…".
      value: <CronReading cron={row.cron} timezone={row.timezone} now={now} />,
      whole: true,
    },
    { label: "Timezone", value: row.timezone },
    {
      label: "Next",
      // THE ENGINE'S ANSWER, and the REASON where it has none. A schedule
      // whose timezone was renamed has an empty `next_run` and would read as
      // merely idle — the row says so in its own `problem` field and this is
      // the only place a reader sees it.
      // ITS HINT ON THE SCHEDULE'S CLOCK, named, and the reader's beside it
      // where that differs ([scheduleTimeHint]).
      value: row.next_run ? (
        <span title={scheduleTimeHint(row.next_run, row.timezone)}>
          {inTime(row.next_run, now)}
        </span>
      ) : row.problem ? (
        <Tag variant="danger" title={row.problem}>
          {row.problem}
        </Tag>
      ) : (
        <span className="muted">{row.enabled ? "never" : "paused"}</span>
      ),
    },
    {
      // WHO A FIRE REACHES, resolved by the engine from the scope and the
      // target rather than worked out here: a unit schedule targeting `each`
      // wakes every member, one targeting `lead` wakes one seat, and a role
      // schedule's target is meaningless rather than defaulted.
      //
      // BY NAME, AS THE GRID SAYS IT. This fact joined the raw handles —
      // "agent-swe, agent-frontend-swe, agent…" — in the header of the one
      // page about the schedule, while the row it was opened from drew the
      // same seats by face and name: a handle is an address, not a label.
      label: "Wakes",
      value: <Wakes runners={row.runners ?? []} who={who} />,
      // TWO TRACKS AND NEVER CLAMPED, as a set of seats is drawn: in one
      // track a seat's name was cut at 168px with the rest of the row empty.
      set: true,
    },
  ];
}

/**
 * A cron expression and what it means: the expression's chip, and the
 * sentence on the line under it.
 *
 * ONE DRAWING FOR THE GRID AND THE HEADER. A reader who knows cron reads
 * `0 9 * * 1-5`; a founder reads five numbers and a dash on the one screen
 * that says when the company wakes itself up, so both are said. The grid
 * stacked them while the schedule's own header ran the sentence on after the
 * chip, so one value was drawn two ways on one page. An expression this build
 * cannot read shows as itself with nothing claimed about it.
 *
 * THE CHIP HUGS ITS TEXT (`.cron-cell` in screens.css): in a column flex box
 * it was stretched to the width of the sentence under it, a box round blank
 * space.
 */
export function CronReading({
  cron,
  timezone,
  now,
}: {
  cron: string;
  /** The zone the schedule fires in, which its sentence's times are on. */
  timezone?: string;
  /** The screen's clock, at which the reader's zone is compared with it. */
  now?: number;
}) {
  const said = describeCron(cron);
  // THE SENTENCE'S TIMES ARE THE SCHEDULE'S CLOCK, and say so where the
  // reader's reads differently: "weekdays at 09:30" under a reader in Los
  // Angeles was read as their morning, for a standup at 09:30 in Berlin. By
  // the zone's place ([zoneWords]), which a grid cell has room for, and whole
  // in the title.
  const named = said && timezone && now !== undefined && clocksDiffer(now, timezone);
  return (
    <span className="col cron-cell">
      <InlineCode whole title={timezone ? `timezone: ${timezone}` : undefined}>
        {cron}
      </InlineCode>
      {said && (
        <span className="t-caption" title={named ? `${said}, ${timezone} time` : undefined}>
          {named ? `${said}, ${zoneWords(timezone)} time` : said}
        </span>
      )}
    </span>
  );
}

/**
 * Where a schedule is declared, in a cell: a role's SEAT, or a unit; and a
 * follow-up's fire, its seat.
 *
 * A ROLE SCOPE IS A SEAT and a unit scope is not, which is why only half of
 * this is a person: `linkedSeat` is the one rendering of a seat in a grid, and a
 * unit is a name with no avatar, no state and no page of people behind it.
 * ONE CELL FOR BOTH GRIDS: the company's fires drew a role's scope as its raw
 * handle in an outline pill (`agent-pm`) one card below the grid that drew the
 * same scope as "Agent PM" with its badge.
 */
export function ScopeCell({
  scopeType,
  name,
  who,
}: {
  scopeType: string;
  /** The scope as a person reads it ([scopeName]), never its id. */
  name: string;
  who: Who;
}) {
  return scopeType === "role" || scopeType === FOLLOWUP_SCOPE ? (
    <TableEntityCell {...linkedSeat({ handle: name, ...who(name) })} />
  ) : (
    <Tag appearance="outline">{name}</Tag>
  );
}

/**
 * The one thing about a schedule that is a STATE rather than identity.
 *
 * Three badges in the page bar once — which is where a screen's CONTROLS
 * live, so a schedule's own condition was drawn in the one strip that is not
 * about the object. Only one of them can be true at a time and they are not
 * equally bad: a DISABLED schedule is somebody's decision and a schedule that
 * CANNOT FIRE is a defect, so only the second carries a tone.
 */
function scheduleStatus(row: ScheduleRow | undefined, fired: boolean): ReactNode {
  if (!row) {
    // REMOVED ONLY WHERE A FIRE PROVES IT EXISTED: an address with neither a
    // definition nor a fire may never have named a schedule at all.
    return fired ? (
      <Tag appearance="outline" title="Its history outlives the configuration">
        no longer declared
      </Tag>
    ) : undefined;
  }
  if (row.problem) {
    return (
      <Tag variant="danger" title={row.problem}>
        cannot fire
      </Tag>
    );
  }
  if (!row.enabled) {
    return (
      <Tag appearance="outline" title="It does not fire until it is resumed">
        paused
      </Tag>
    );
  }
  return undefined;
}

/**
 * The definition itself, on the page and in the rail alike.
 *
 * THREE OF THESE ROWS HAD NO SURFACE AT ALL. `target`, `catchup` and
 * `timeout_seconds` are on every schedule the engine serialises and were
 * rendered nowhere: whether a missed tick fires late and how long a fire may
 * run before the engine stops it are the two questions asked of a schedule
 * that misbehaved, and the only way to answer either was to read the company
 * configuration.
 */
export function ScheduleDefinition({ row, who }: { row: ScheduleRow; who: Who }) {
  return (
    <Card>
      <Card.Header icon={<FileTextGlyph size="sm" />}>
        <Card.Title>Definition</Card.Title>
      </Card.Header>
      <PropertiesRail
        groups={[
          {
            properties: [
              { label: "Task", value: row.task },
              // NO "MEANS" ROW. What the expression means is said whole in the
              // header's Cron fact now, a hundred pixels above this card in
              // the same column, and a header and a rail stacked in one
              // column are one reading (`ObjectHeader`): the sentence twice
              // was the same answer given twice.
              {
                label: "Scope",
                // A ROLE'S SEAT BY ITS NAME, a unit by its own: `role ·
                // agent-pm` was the one place on the page a seat was still
                // its handle. Linked, which the eyebrow's phrase is not.
                value: scopeLabel(row.scope_type, scopeName(row), who),
                ...scopePlace(row.scope_type, scopeName(row)),
              },
              {
                label: "Target",
                // A ROLE SCHEDULE'S TARGET IS MEANINGLESS rather than
                // defaulted, which is `schedule.Row`'s own rule — so the row
                // says which of the two an empty value is instead of drawing
                // the dash that means "set to nothing".
                value:
                  row.target ||
                  (row.scope_type === "role" ? (
                    <span className="muted">not used by a role schedule</span>
                  ) : (
                    ""
                  )),
                title: "which members of the unit a fire reaches",
              },
              {
                label: "Catchup",
                value: row.catchup ? "runs late if missed" : "a missed tick is dropped",
              },
              {
                label: "Cap",
                // THE CAP THE ENGINE HOLDS A RUN TO, and whose it is: a
                // schedule that sets none runs to the engine's default,
                // which the row says rather than reading as one it wrote.
                value: row.timeout_default ? (
                  <span className="row gap-2 wrap">
                    {fmtDuration(row.timeout_seconds * 1000)}
                    <span className="muted">the engine&rsquo;s default</span>
                  </span>
                ) : (
                  fmtDuration(row.timeout_seconds * 1000)
                ),
                title: "Longest a run may take",
              },
            ],
          },
        ]}
      />
    </Card>
  );
}

/**
 * How many fires ahead the page works out.
 *
 * Five: enough that a weekly schedule shows a month and a daily one shows a
 * working week, and few enough that the panel is read rather than scrolled.
 */
const UPCOMING_FIRES = 5;

/**
 * And how many the rail does.
 *
 * Three, for the question the rail asks rather than the one the page does:
 * "every 4 hours" and "at 4am" have the same NEXT fire for most of the day
 * and differ on the one after, so two is the smallest number that can answer
 * "is this the schedule I meant" and the third is what tells a weekly from a
 * fortnightly. More than that is a list scrolled inside a 420 px column, and
 * `Open ↗` is one click from the page that shows five.
 */
const PEEK_FIRES = 3;

/** And how many of its last fires — see [PEEK_FIRES]; the page shows the page. */
const PEEK_RUNS = 3;

/**
 * The fires after the next one.
 *
 * THE ENGINE IS THE AUTHORITY on the next fire and the facts above say so.
 * What it does NOT say is the one after — and the fires after the next are
 * what tell a reader whether an expression means what its author thought.
 *
 * Exported for its own suite, in this tree's idiom (`Executors.BridgeLog`):
 * the claim worth pinning is which ZONE the
 * expression is worked out in, and the screen around it needs an org, a
 * roster and three queries before this panel draws at all.
 */
export function NextFires({ row, now, count }: { row: ScheduleRow; now: number; count: number }) {
  // ANCHORED TO THE MINUTE, not to the ticking clock: the list changes when a
  // fire passes, and recomputing it every second would rebuild the panel
  // sixty times for an answer that moves once.
  const minute = Math.floor(now / 60_000);
  // IN THE ROW'S OWN ZONE, which `nextFires` requires and refuses to default —
  // the engine resolves the row's timezone and evaluates the expression there,
  // so a list worked out in UTC was wrong by the zone's STANDING offset on
  // every row of every company that does not run in UTC, not merely across a
  // daylight-saving change. The engine names the zone on EVERY row: a schedule
  // that names none of its own fires on the company's clock (ADR-0018) and
  // arrives carrying it, so there is nothing here to default — and a default
  // of UTC was exactly the wrong clock for such a row. A zone this runtime
  // cannot read yields no fires at all, which is the same refusal an
  // unparseable expression gets and is what `problem` on the row names.
  const upcoming = useMemo(
    () =>
      row.cron && row.enabled
        ? nextFires(row.cron, new Date(minute * 60_000), row.timezone, count)
        : [],
    [row.cron, row.enabled, row.timezone, minute, count],
  );
  // A PAUSED SCHEDULE HAS NO RUNS AHEAD, and the card says so where its runs
  // would be: it listed five times under a header whose Next said paused, as
  // if the switch changed nothing.
  if (!row.enabled) {
    return (
      <Card>
        <Card.Header icon={<CalendarGlyph size="sm" />}>
          <Card.Title>And after that</Card.Title>
        </Card.Header>
        <Text as="p" variant="body" tone="secondary">
          Nothing while it is paused. It runs on its times again once it is resumed.
        </Text>
      </Card>
    );
  }
  // ONE FIRE IS NOT A SERIES. The next fire is already a fact in the header,
  // so a panel repeating it alone would be the same value twice.
  if (upcoming.length <= 1) return null;
  return (
    <Card>
      <Card.Header
        icon={<CalendarGlyph size="sm" />}
        subtitle={`next ${upcoming.length} runs, on ${row.timezone} time`}
      >
        <Card.Title>And after that</Card.Title>
      </Card.Header>
      <ol className="fires">
        {upcoming.map((at) => {
          // ON THE CLOCK THE HEADING NAMES, the one the expression was worked
          // out on: the list said "in Europe/Berlin" over times drawn on the
          // reader's clock, so a reader in Los Angeles read 00:30 for a 09:30
          // standup. The reader's own time is a second line, labelled theirs,
          // and only where their clock reads the instant differently.
          const mine = yourTime(at.getTime(), row.timezone);
          return (
            <li key={at.toISOString()} className="row gap-2">
              <span className="mono t-caption">{onClock(at.getTime(), row.timezone)}</span>
              {mine && <span className="t-caption muted">{mine}</span>}
              <span className="spacer" />
              {/* TO THE MINUTE, because the rows are read against each other:
                  one unit read "in 1h" beside "in 1h" for two fires twenty
                  minutes apart. */}
              <span className="t-caption">{inTimeExact(at.toISOString(), now)}</span>
            </li>
          );
        })}
      </ol>
    </Card>
  );
}

/** What an address that names no schedule and no fire means. */
const NO_SCHEDULE_HINT = "Nothing is defined at this address, and nothing has fired there.";

/** And what a history outliving the configuration means, wherever it shows. */
const UNDECLARED_HINT = "This schedule was removed. Its history is kept for now.";

/**
 * The columns a list of schedules is drawn with: the company's Defined grid
 * and a seat's Recurring work, which list the same rows.
 *
 * ONE COLUMN SET FOR BOTH. The seat's grid was a second, hand-written copy
 * that had drifted from this one for the same rows: no Wakes or Last, an
 * unsortable expression and a task that never gave way.
 */
export function scheduleColumns({
  now,
  who,
  lastFire,
}: {
  now: number;
  who: Who;
  /**
   * Each schedule's latest fire, by [rowID] ([lastFires]); undefined while the
   * history has not answered, which is not a schedule that never fired.
   */
  lastFire: ReadonlyMap<string, ScheduleRunRow> | undefined;
}): DataGridColumn<ScheduleRow>[] {
  return [
    {
      key: "name",
      header: "Name",
      // THE SCHEDULE'S IDENTIFIER KEEPS TWELVE EMS (a name like
      // `morning-tracker-review` whole), and the columns below that
      // a schedule's own page answers give way first, in their
      // `drop` order: how it last went (the runs below say it too),
      // the raw expression (Next says when), then whose it is (Wakes
      // says who). At 1280 every name read "backlog…".
      floor: NAME_FLOOR,
      sortValue: (s) => s.name,
      cell: (s) => (
        <span className="row gap-1">
          <TableTextCell>{s.name}</TableTextCell>
          {!s.enabled && <Tag appearance="outline">paused</Tag>}
        </span>
      ),
    },
    {
      key: "scope",
      header: "Scope",
      shrink: true,
      drop: 3,
      sortValue: (s) => `${s.scope_type}:${scopeName(s)}`,
      cell: (s) => <ScopeCell scopeType={s.scope_type} name={scopeName(s)} who={who} />,
    },
    {
      key: "cron",
      header: "Cron",
      shrink: true,
      drop: 2,
      sortValue: (s) => s.cron,
      cell: (s) => <CronReading cron={s.cron} timezone={s.timezone} now={now} />,
    },
    {
      key: "task",
      header: "Task",
      floor: "8rem",
      sortValue: (s) => s.task,
      cell: (s) => <TableTextCell>{s.task}</TableTextCell>,
    },
    {
      // WHO A FIRE REACHES, resolved by the engine from the scope
      // and the target: a unit schedule targeting `each` wakes
      // every member, one targeting `lead` wakes one seat, and a
      // role schedule's target is meaningless rather than defaulted.
      // ONE SEAT BY NAME, SEVERAL BY FACE AND COUNT. This was a
      // chip per seat in a column that never wraps, so a unit
      // schedule waking three drew three chips whose names were
      // cut to "A" and "Age…": three badges saying nothing. A
      // schedule waking several is read as "who, roughly, and how
      // many"; the names are in the title and said to a screen
      // reader, and the schedule's own page lists them.
      key: "runners",
      header: "Wakes",
      shrink: true,
      cell: (s) => <Wakes runners={s.runners ?? []} who={who} />,
    },
    {
      key: "next",
      align: "right",
      header: "Next",
      shrink: true,
      sortValue: (s) => tsKey(s.next_run) || Number.MAX_SAFE_INTEGER,
      // NOT `TableDateCell`: this is the only column in the product that
      // reads FORWARD, and `relTime` spells a future instant as an
      // elapsed one.
      cell: (s) =>
        s.next_run ? (
          <span className="t-caption" title={scheduleTimeHint(s.next_run, s.timezone)}>
            {inTime(s.next_run, now)}
          </span>
        ) : s.problem ? (
          // THE REASON, not a blank. A schedule whose timezone was
          // renamed shows nothing under Next and looks merely idle.
          <Tag variant="danger" title={s.problem}>
            {s.problem}
          </Tag>
        ) : (
          <EmptyValue label="Paused, or the calendar never reaches it" />
        ),
    },
    {
      key: "last",
      align: "right",
      header: "Last",
      shrink: true,
      drop: 1,
      sortValue: (s) => (lastFire ? tsKey(lastFire.get(rowID(s))?.fired_at ?? "") : null),
      cell: (s) => {
        if (!lastFire) return <EmptyValue label="The run history has not answered" />;
        const run = lastFire.get(rowID(s));
        if (!run) return <EmptyValue label="This schedule has never fired" />;
        return (
          <span className="row gap-1">
            <TableDateCell value={run.fired_at} now={now} />
            {run.outcome && <OutcomeTag outcome={run.outcome} count={run.count} />}
          </span>
        );
      },
    },
  ];
}

/**
 * The latest fire of each schedule in a history, keyed as [rowID] keys a row.
 * `recent_runs` is newest due first, so the first row per identity is the latest.
 */
export function lastFires(runs: readonly ScheduleRunRow[]): Map<string, ScheduleRunRow> {
  const latest = new Map<string, ScheduleRunRow>();
  for (const run of runs) if (!latest.has(runID(run))) latest.set(runID(run), run);
  return latest;
}

export function Schedules({ scope = [] }: { scope?: string[] }) {
  const now = useNow();
  const org = useOrg();
  // WHO A HANDLE IS. A schedule's scope and every fire's target are handles,
  // and a handle is an address rather than a label: drawn bare, this grid put
  // `agent-ai-systems-engineer` where the seat's name belongs, built the
  // badge's monogram out of it, and drew a person's seat as an agent's.
  const index = useMemo(() => indexOrg(org), [org]);
  const who = useMemo(() => seatLookup(index), [index]);
  const { open: openPeek } = usePeekControls();
  const nav = useNavigator();
  // `#/company/schedules/{scope_type}/{scope_id}/{name}` names ONE schedule.
  // Three segments because a schedule's identity is all three: two units may
  // each declare a "standup", and a role and a unit may both.
  const [scopeType, scopeId, scheduleName] = scope;
  const detail = Boolean(scopeType && scopeId && scheduleName);
  // ONE SCHEDULE'S OWN HISTORY, which the company-wide history below cannot
  // be: `schedules.recent_runs` is fifty rows across every schedule, so
  // twenty hourly ones fill it in two and a half hours and "did the standup
  // fire this week" is unanswerable. The three segments were destructured
  // here and never read, so this address rendered the whole list.
  const one = useQuery(
    "schedule_runs",
    { scope_type: scopeType, scope_id: scopeId, name: scheduleName },
    { enabled: detail, pollMs: 30_000 },
  );
  // Schedules are pushed on a config apply, and the RUNS are not pushed at
  // all — so this polls, slowly, because a cron's next fire moves in minutes.
  const { data, loading, error, refusal, refetch } = useQuery("schedules", undefined, {
    pollMs: 30_000,
  });

  const schedules = data?.schedules ?? [];
  const viewer = useViewer();
  const mayReadConfig = !viewer.loading && closedBy(CONFIG_PATH, viewer.grants) === null;
  const runs = data?.recent_runs ?? [];
  const due = schedules.filter((s) => tsKey(s.next_run) > 0 && tsKey(s.next_run) - now < 3_600_000);
  // A schedule that cannot fire at all, which is a defect rather than a
  // choice: a cron nobody can parse, a timezone that no longer exists. The
  // row says so in its own `problem` field and a blank Next cell was the
  // only symptom.
  const broken = schedules.filter((s) => s.problem);
  // THE SOONEST OF THEM, which is what a one-line caption has room for: a
  // schedule's name is founder prose, so joining them was cut mid-word and named
  // a schedule nobody declared. WHICH schedules is the table below's question —
  // every row carries its own Next cell.
  const soonest = due.length
    ? due.reduce((best, s) => (tsKey(s.next_run) < tsKey(best.next_run) ? s : best))
    : undefined;

  // THE ORDER `[` AND `]` WALK, published only from the LIST. On the detail
  // route this same component renders one schedule, and a stepper walking
  // every schedule in the company would step a rail opened from a screen its
  // rows are not on.
  usePeekNeighbours(
    useMemo(
      () => (detail ? [] : schedules.map((s) => scheduleRef(s.scope_type, s.scope_id, s.name))),
      [detail, schedules],
    ),
  );

  // The last fire per schedule, from the history.
  const lastFire = lastFires(runs);
  // THE CLOCK EACH FIRE'S TICK IS DRAWN ON: its schedule's, where the
  // company still declares it.
  const zoneByID = new Map(schedules.map((s) => [rowID(s), s.timezone]));
  const zoneOf = (r: ScheduleRunRow) => zoneByID.get(runID(r));

  const chosen = detail
    ? schedules.find(
        (s) => s.scope_type === scopeType && s.scope_id === scopeId && s.name === scheduleName,
      )
    : undefined;

  /**
   * A row's click, for the two grids whose rows point at a schedule.
   *
   * THE GRID HANDS THIS BOTH EVENTS. `peekClickHandler` is the frame's one copy
   * of "which clicks mean elsewhere" and reads a mouse event — ⌘, ctrl,
   * shift, alt and the middle button belong to the browser, which is what
   * keeps the row a real link to the schedule's page. The `enter` chord
   * carries no button at all and is never "open elsewhere".
   */
  function openSchedule(ref: ObjectRef, e: DataGridActivationEvent): void {
    activate(() => openPeek(ref), e);
  }

  /**
   * A FOLLOW-UP'S FIRE HAS NO SCHEDULE PAGE: its row opens its seat's
   * Schedules, which lists the follow-up while it is pending.
   */
  function openFire(r: ScheduleRunRow, e: DataGridActivationEvent): void {
    if (r.scope_type !== FOLLOWUP_SCOPE) {
      openSchedule(scheduleRef(r.scope_type, r.scope_id, r.schedule_name), e);
      return;
    }
    const place = followUpPlace(r.target_handle);
    activate(() => nav.to(place.path, place.query), e);
  }

  // THE THREE SEGMENTS SPELLED OUT rather than `detail` reused, because this
  // is the one place their being present has to NARROW them: a boolean says
  // the same thing to a reader and nothing at all to the compiler.
  if (scopeType && scopeId && scheduleName) {
    return (
      <OneSchedule
        scopeType={scopeType}
        scopeId={scopeId}
        name={scheduleName}
        row={chosen}
        // WHETHER AN ABSENT ROW MEANS ANYTHING YET. `chosen` is undefined both
        // while the company's schedules are in flight and when none of them
        // is this one, and those say opposite things about the fires below.
        known={Boolean(data)}
        answered={Boolean(one.data)}
        runs={one.data?.runs ?? []}
        truncated={Boolean(one.data?.truncated)}
        loading={one.loading}
        error={one.error}
        refusal={one.refusal}
        now={now}
        onApplied={refetch}
      />
    );
  }

  return (
    <>
      {/* A NEW SCHEDULE, in the bar where a screen's controls live: a
          schedule is a line of the seat or team that declares it, written
          through the company document (`ScheduleControls.tsx`). */}
      <PageActions>
        <NewScheduleButton onApplied={refetch} />
      </PageActions>
      {/* NO COUNT IN THE BAR AND NO INTRODUCTION: the section's tab carries
          the figure ("Schedules 6"), which the bar's "6 schedules defined"
          restated a few pixels above it, and a working screen opens on its
          work, as the others do. What a schedule guarantees is in the docs. */}
      {/* The flush Panel is gone: StatGroup draws that surface itself.
          NOT OVER NOTHING: three tiles reading 0 above an empty state that
          says no schedule is defined said it four times. The figures are
          about schedules, so they are drawn once there is one. */}
      {schedules.length > 0 && (
        <StatGroup columns={3}>
          <StatCard
            icon={<CalendarGlyph size="xs" />}
            label="Schedules"
            value={schedules.length}
            sub="across every seat and unit"
          />
          <StatCard
            icon={<ClockGlyph size="xs" />}
            label="Firing within the hour"
            value={due.length}
            sub={
              soonest
                ? `the soonest ${ago(soonest.next_run, now, { due: true })}`
                : "nothing due soon"
            }
          />
          <StatCard
            icon={<CircleAlertGlyph size="xs" />}
            label="Cannot fire"
            tone={broken.length ? "danger" : undefined}
            value={broken.length}
            // A `problem` IS FREE TEXT the engine writes — no closed set to split
            // on — so the only bounded thing to say is where the reasons are. Each
            // broken row prints its own `problem` in its Next cell, which is the
            // one place it is legible in full.
            sub={
              broken.length
                ? "each one says why in its Next cell"
                : "every expression parses and every timezone resolves"
            }
          />
        </StatGroup>
      )}

      {loading && !schedules.length && (
        <Skeleton variant="text" rows={4} label="Loading schedules" />
      )}
      <QueryState
        error={error}
        refusal={refusal}
        loading={loading}
        empty={
          schedules.length
            ? undefined
            : {
                title: "No recurring work is defined",
                hint: "A schedule wakes a seat, or every agent in a team, on a cron. Add one here, or write it on the seat or team in the company document.",
                // THE WAY ON IS A NEW SCHEDULE, drawn for everybody and held
                // with its reason; and the document a schedule is written in,
                // for a reader who may open it.
                action: (
                  <span className="row gap-2">
                    <NewScheduleButton variant="secondary" onApplied={refetch} />
                    {mayReadConfig && (
                      <ButtonLink variant="secondary" size="small" href={href(CONFIG_PATH)}>
                        Open the configuration
                      </ButtonLink>
                    )}
                  </span>
                ),
              }
        }
      >
        <Card padding="none">
          <Card.Header icon={<CalendarGlyph size="sm" />} count={schedules.length}>
            <Card.Title>Defined</Card.Title>
          </Card.Header>
          <DataGrid
            rows={schedules}
            rowKey={rowID}
            // A SCHEDULE HAS AN ADDRESS, and it is its whole identity: two
            // units may each declare a "standup", and a role and a unit may
            // both, so the trail is all three segments. THE FRAME'S OWN
            // ANSWER to where that address lives, rather than a second copy
            // of the route — the rail's `Open ↗` is built from the same
            // reference, so the link a row carries and the way out of the
            // panel it opens can never name different pages.
            rowHref={(s) => peekHref(scheduleRef(s.scope_type, s.scope_id, s.name))}
            onRowActivate={(s, e) => openSchedule(scheduleRef(s.scope_type, s.scope_id, s.name), e)}
            defaultSort="next"
            columns={scheduleColumns({ now, who, lastFire })}
          />
        </Card>

        <Card padding="none">
          <Card.Header icon={<ClockGlyph size="sm" />} count={runs.length}>
            <Card.Title>Recent runs</Card.Title>
          </Card.Header>
          <DataGrid
            name="runs"
            rows={runs}
            rowKey={(r) => `${r.fired_at}:${runID(r)}:${r.fire_label}`}
            // A FIRE IS NOT AN OBJECT (it has no page of its own), so a row
            // here opens the SCHEDULE it is a fire of. That is the
            // question this table raises: a reader scanning the company's
            // fires stops at one and asks what it was.
            rowHref={fireHref}
            onRowActivate={openFire}
            // THE ANSWER'S OWN ORDER, newest due first: misses are recorded
            // together once the engine is back, so by when a fire was recorded
            // they stand above the runs that came after them.
            empty={{
              title: "No runs recorded",
              hint: "Runs appear here once a schedule fires.",
            }}
            columns={[
              firedColumn(now),
              {
                // THE ROW'S IDENTITY KEEPS ITS NAME WHOLE, as the grid above
                // does, and the facts give way around it in their `drop`
                // order. It was the one flexible column among five sized to
                // their content, so beside a peek at 1280 it was drawn 35px
                // wide — every row read "b." — while the scope repeated the
                // seat the fire woke one column over.
                key: "name",
                header: "Schedule",
                floor: NAME_FLOOR,
                sortValue: (r) => fireName(r),
                cell: (r) => (
                  <TableTextCell>
                    <span title={r.scope_type === FOLLOWUP_SCOPE ? r.scope_id : undefined}>
                      {fireName(r)}
                    </span>
                  </TableTextCell>
                ),
              },
              {
                // GOES FIRST: a role schedule's scope IS the seat it wakes, so
                // this column says what Woke says on every role row, and a
                // unit's scope is one press away in the schedule it opens.
                key: "scope",
                header: "Scope",
                shrink: true,
                drop: 1,
                sortValue: (r) => `${r.scope_type}:${fireScope(r)}`,
                cell: (r) => <ScopeCell scopeType={r.scope_type} name={fireScope(r)} who={who} />,
              },
              {
                // WHICH SEAT this fire woke. A unit schedule targeting `each`
                // fires once per member, so without this column
                // three rows read as one fire repeated. It goes LAST of the
                // three, after the tick, because it is the one fact about a
                // fire the schedule it opens cannot say.
                ...wokeColumn(who),
                shrink: true,
                drop: 3,
              },
              OUTCOME_COLUMN,
              // The tick gives way second: beside Fired it differs only on a
              // catchup, and the peek says it too.
              { ...tickColumn(zoneOf), drop: 2 },
            ]}
          />
        </Card>
      </QueryState>
      {/* THE FOLLOW-UPS AGENTS SCHEDULED FOR THEMSELVES, outside the
          schedules' empty state: a company that declares no schedule can
          still have agents coming back to their work. */}
      <CompanyFollowUps index={index} who={who} now={now} />
    </>
  );
}

/** A column of a grid of fires: the company's recent runs, one schedule's own. */
type FireColumn = DataGridColumn<ScheduleRunRow>;

/** When a fire ran, relative and exact on hover. */
function firedColumn(now: number): FireColumn {
  return {
    key: "fired",
    align: "right",
    header: "Fired",
    shrink: true,
    sortValue: (r) => tsKey(r.fired_at),
    cell: (r) => <TableDateCell value={r.fired_at} now={now} />,
  };
}

/**
 * Which seat a fire woke, sorted by the name the cell draws. A catchup skip
 * names no runner, so its cell is the "Nobody" absence and it sorts first.
 */
function wokeColumn(who: Who): FireColumn {
  return {
    key: "target",
    header: "Woke",
    sortValue: (r) => (r.target_handle ? who(r.target_handle).name : ""),
    cell: (r) => (
      <TableEntityCell {...linkedSeat({ handle: r.target_handle, ...who(r.target_handle) })} />
    ),
  };
}

/**
 * What became of a fire. DRAWN WHOLE: a fire's four words are a closed set
 * whose longest is "skipped · replaced", so the track is its content
 * (`OUTCOME_WIDTH`) rather than a fifth of the grid, which cut both skips to
 * "skipped · …" beside a peek at 1280. A badge, not `TableStatusCell`: these
 * are a fire's outcomes rather than a lifecycle. AN ABSENT OUTCOME IS NOT A
 * WORD: a badge reading a dash claims the history recorded something it did not.
 */
const OUTCOME_COLUMN: FireColumn = {
  key: "outcome",
  header: "Outcome",
  width: OUTCOME_WIDTH,
  sortValue: (r) => r.outcome,
  cell: (r) =>
    r.outcome ? (
      <OutcomeTag outcome={r.outcome} count={r.count} />
    ) : (
      <EmptyValue label="No outcome recorded" />
    ),
};

/**
 * THE TICK, which is not the instant it ran: a catchup fire runs now for a
 * tick that was due earlier, and the pair is the only way to see that. A TIME,
 * so it stands at the right edge as every time does, and ABSOLUTE, because two
 * relative times an hour apart read as one fire. Cut with an ellipsis over the
 * tick's own label (the ledger's at-most-once key) in the title.
 *
 * ON THE SCHEDULE'S CLOCK, which `zoneOf` names for a fire, with the zone's
 * name in the cell: the tick is the minute of the schedule's own cron, and its
 * label, in the title, is that minute on that clock. Drawn on the reader's
 * clock with no zone said, the cell and its title named two different times.
 */
function tickColumn(zoneOf: (r: ScheduleRunRow) => string | undefined): FireColumn {
  return {
    key: "due",
    header: "For the tick",
    align: "right",
    shrink: true,
    sortValue: (r) => tsKey(r.scheduled_at),
    cell: (r) => <Tick run={r} zone={zoneOf(r)} />,
  };
}

/** Whether a fire was a run a person asked for, which stood for no tick. */
function byHand(run: ScheduleRunRow): boolean {
  // THE LABEL TOO, for a run by hand a later fire superseded: its outcome then
  // reads as that, and its label is still the ask's own, never a minute.
  return run.outcome === "fired_manually" || run.fire_label.startsWith("manual-");
}

/**
 * The tick a fire stood for, on its schedule's clock with the zone named, or
 * the empty value where the history holds no time for it: an unset tick
 * arrives as the epoch, which `parseUTC` refuses. A schedule the company no
 * longer declares names no clock, and its tick is drawn on the reader's, named
 * as theirs. A run a person asked for stood for no tick, and says so. Fires
 * skipped in a row stood for every tick from the first to the last.
 */
function Tick({ run, zone, prefix = "" }: { run: ScheduleRunRow; zone?: string; prefix?: string }) {
  if (byHand(run)) {
    return (
      <span
        className="t-caption truncate"
        title={`Run by hand, asked for at ${scheduleTimeHint(run.scheduled_at, zone || readerZone())}`}
      >
        {prefix ? "run by hand" : "by hand"}
      </span>
    );
  }
  if (!parseUTC(run.scheduled_at)) return <EmptyValue label="No time recorded" />;
  const clock = zone || readerZone();
  if (run.since) {
    return (
      <span
        className="t-caption truncate"
        title={`From ${scheduleTimeHint(run.since, clock)} To ${scheduleTimeHint(run.scheduled_at, clock)}`}
      >
        {prefix}
        {onClock(run.since, clock)} to {onClockNamed(run.scheduled_at, clock)}
      </span>
    );
  }
  return (
    <span
      className="t-caption truncate"
      title={`${scheduleTimeHint(run.scheduled_at, clock)} Its label: ${run.fire_label}.`}
    >
      {prefix}
      {onClockNamed(run.scheduled_at, clock)}
    </span>
  );
}

/**
 * One schedule: what it is, and every fire the company's history holds for it.
 *
 * # Why this is its own read
 *
 * `schedules.recent_runs` is the COMPANY's fifty most recent fires. A company
 * with twenty hourly schedules fills that page in two and a half hours, so a
 * screen wanting one schedule's history had to page the company's and filter —
 * which is exactly the shape that makes a reader conclude a schedule stopped
 * running when it simply fell off the end.
 *
 * # A schedule the config no longer declares still has a history
 *
 * The history outlives the configuration: a schedule somebody removed keeps
 * its fires for the history's 181 days, and this page shows them. So the
 * header degrades to the identity rather than refusing — "there is no such
 * schedule" would be wrong about the rows underneath it.
 */
function OneSchedule({
  scopeType,
  scopeId,
  name,
  row,
  known,
  answered,
  runs,
  truncated,
  loading,
  error,
  refusal,
  now,
  onApplied,
}: {
  scopeType: string;
  scopeId: string;
  name: string;
  row?: ScheduleRow;
  /** Whether the company's schedules have answered — see the caller. */
  known: boolean;
  /** Whether this schedule's own history has answered. */
  answered: boolean;
  runs: ScheduleRunRow[];
  truncated: boolean;
  loading: boolean;
  error: string | null;
  refusal: QueryRefusal | LogRefusal | null;
  now: number;
  /** Read the company's schedules again, once this node applies a change saved here. */
  onApplied: () => void;
}) {
  usePageLabels({ [[scopeType, scopeId, name].join("/")]: name });
  const org = useOrg();
  // WHO A HANDLE IS — see the same lookup on the screen this page came from.
  const who = useMemo(() => seatLookup(indexOrg(org)), [org]);
  // AN ADDRESS THAT NAMES NOTHING, once both reads have answered: no schedule
  // is defined there and none ever fired there, so nothing says it was
  // removed. It is a mistyped or stale link, and reads as one.
  if (known && answered && !row && runs.length === 0) {
    return (
      <NotFound
        what="a schedule"
        hint={`no schedule is defined at ${[scopeType, scopeId, name].join(" / ")}, and none has fired there`}
        away={{ label: "All schedules", path: ["company", "schedules"] }}
      />
    );
  }
  return (
    <>
      <PageActions>
        {/* THE SCHEDULE'S OWN CONTROLS, once the company declares it: a
            schedule only its history remembers has nothing to run or edit. */}
        {row && <ScheduleActions row={row} onApplied={onApplied} />}
        <a className="t-link" href={href(["company", "schedules"])}>
          All schedules →
        </a>
      </PageActions>

      {/* THE SCOPE, THE CONDITION AND THE THREE TILES ARE THE HEADER'S NOW.
          The scope was a badge in the page bar and the condition was two more
          beside it — a schedule's identity drawn in the strip that holds a
          screen's controls — and the tiles under them repeated the three
          facts the header already carries. Nothing is lost: the expression's
          description rides beside the expression, the reason a schedule
          cannot fire is still the Next fact, and the runners are still named
          in full. */}
      <ObjectHeader
        kind="Schedule"
        icon="calendar"
        within={scopeLabel(scopeType, row?.scope_name || scopeId, who)}
        title={name}
        // NEITHER THE BADGE NOR THE NOTE MAKES THE CLAIM BEFORE THE ANSWER
        // DOES. "No longer declared" is a statement about the company
        // configuration, and a read still in flight has not seen one.
        status={known && answered ? scheduleStatus(row, runs.length > 0) : undefined}
        facts={row ? scheduleFacts(row, now, who) : undefined}
      />
      {/* THE TASK IS THE DEFINITION'S, said once under it: as the page's note
          too it was the same paragraph twice in a row on a phone. The note is
          for the one thing no card says, that the definition is gone. */}
      {known && answered && !row && <PageNote>{UNDECLARED_HINT}</PageNote>}

      {row && <ScheduleDefinition row={row} who={who} />}
      {row && <NextFires row={row} now={now} count={UPCOMING_FIRES} />}

      <QueryState
        error={error}
        refusal={refusal}
        loading={loading}
        empty={
          runs.length
            ? undefined
            : {
                title: "This schedule has not fired",
                hint: "Runs appear here when it fires.",
              }
        }
      >
        <Card padding="none">
          <Card.Header
            icon={<ClockGlyph size="sm" />}
            count={runs.length}
            // SAYS WHEN IT CUT: a page that filled is indistinguishable from a
            // schedule that has fired exactly that many times.
            subtitle={truncated ? `newest ${runs.length}` : undefined}
          >
            <Card.Title>Fires</Card.Title>
          </Card.Header>
          <DataGrid
            name="fires"
            rows={runs}
            rowKey={(r) => `${r.fired_at}:${r.fire_label}:${r.target_handle}`}
            // The answer's own order, as the company's recent runs keep it.
            // THE SAME COLUMNS AS THE COMPANY'S RECENT RUNS where the two say
            // the same thing, so a tick reads at one edge and a head sorts
            // alike on both.
            columns={[
              firedColumn(now),
              {
                // THE ONE COLUMN THAT FILLS. Every column here was sized to
                // its content, so the grid ended 580px into a 1142px card and
                // its head band stopped mid-card over nothing. Who a fire woke
                // is the fact a reader scans this list for, and a name is the
                // value that has a use for the room.
                ...wokeColumn(who),
                floor: WOKE_FLOOR,
              },
              OUTCOME_COLUMN,
              tickColumn(() => row?.timezone),
            ]}
          />
        </Card>
      </QueryState>
    </>
  );
}

/**
 * One schedule, beside the list it was found in.
 *
 * # Two reads, because a schedule's definition and its history are two facts
 *
 * The DEFINITION is pushed on a config apply and arrives in the company-wide
 * `schedules` answer; the HISTORY is the replicated fires and is not pushed at
 * all. The rail asks for both rather than filtering the company's fifty most
 * recent fires, for the reason the page does: twenty hourly schedules fill
 * that page in two and a half hours, and a schedule whose fires fell off the
 * end is indistinguishable from one that stopped running.
 *
 * # An address with no definition behind it is not an error
 *
 * The history outlives the configuration. A schedule somebody removed keeps
 * its fires for the history's 181 days, so the rail degrades to the
 * identity and says which of the two absences it is — and only an address
 * with neither a definition nor a fire is "no such schedule".
 */
export function SchedulePeek({ scope }: { scope: string }) {
  const now = useNow();
  const org = useOrg();
  // WHO A HANDLE IS. A schedule's scope and every fire's target are handles,
  // and a handle is an address rather than a label: drawn bare, this grid put
  // `agent-ai-systems-engineer` where the seat's name belongs, built the
  // badge's monogram out of it, and drew a person's seat as an agent's.
  const who = useMemo(() => seatLookup(indexOrg(org)), [org]);
  // THE ADDRESS IS ALL THREE SEGMENTS — see [scheduleRef]. A plain split is
  // right because the engine SLUGS a schedule's name, so the only separators
  // in the token are the two this screen put there.
  const [scopeType = "", scopeId = "", name = ""] = scope.split("/");
  const addressed = Boolean(scopeType && scopeId && name);

  const defined = useQuery("schedules", undefined, { enabled: addressed, pollMs: 30_000 });
  const history = useQuery(
    "schedule_runs",
    { scope_type: scopeType, scope_id: scopeId, name },
    { enabled: addressed, pollMs: 30_000 },
  );

  const row = defined.data?.schedules?.find(
    (s) => s.scope_type === scopeType && s.scope_id === scopeId && s.name === name,
  );
  const runs = history.data?.runs ?? [];
  const loading = defined.loading || history.loading;
  const answered = Boolean(defined.data) && Boolean(history.data);
  // The read whose failure the banner shows, its code and refusal together.
  const failed = defined.error ? defined : history;

  return (
    <>
      <ObjectHeader
        size="peek"
        kind="Schedule"
        icon="calendar"
        within={scopeLabel(scopeType, row?.scope_name || history.data?.scope_name || scopeId, who)}
        // THE NAME OUT OF THE ADDRESS, not out of the row: a schedule the
        // configuration has dropped still has a name, and a rail that waited
        // for a row to title itself would draw an empty header over a list of
        // real fires.
        title={name || scope}
        status={answered ? scheduleStatus(row, runs.length > 0) : undefined}
        facts={row ? scheduleFacts(row, now, who) : undefined}
        actions={
          row ? <ScheduleActions row={row} compact onApplied={defined.refetch} /> : undefined
        }
      />
      <div className="col gap-3">
        {loading && !answered && <Skeleton variant="text" rows={6} label="Loading the schedule" />}
        <QueryState
          error={failed.error}
          refusal={failed.refusal}
          loading={loading}
          empty={
            answered && !row && runs.length === 0
              ? { title: `No schedule at “${scope}”`, hint: NO_SCHEDULE_HINT }
              : undefined
          }
        >
          {answered && (
            <>
              {/* WHICH ABSENCE THIS IS, before anything below it. A rail
                  showing fires under no definition reads as a rail that
                  failed to load one. */}
              {!row && runs.length > 0 && <p className="t-caption">{UNDECLARED_HINT}</p>}

              {row && <ScheduleDefinition row={row} who={who} />}
              {row && <NextFires row={row} now={now} count={PEEK_FIRES} />}

              <Card padding="none">
                <Card.Header
                  icon={<ClockGlyph size="sm" />}
                  count={runs.length}
                  // WHICH OF THE COUNT IS DRAWN. The chip is the history's page
                  // and the rows are the newest few of it: a panel that
                  // said 12 over three rows and nothing else would read as a
                  // list that failed to finish rendering.
                  subtitle={runs.length > PEEK_RUNS ? `the newest ${PEEK_RUNS} of them` : undefined}
                >
                  <Card.Title>Last fires</Card.Title>
                </Card.Header>
                {runs.length > 0 ? (
                  <div className="list">
                    {runs.slice(0, PEEK_RUNS).map((r) => (
                      <div
                        key={`${r.fired_at}:${r.fire_label}:${r.target_handle}`}
                        className="thread-entry"
                      >
                        <div className="row gap-1">
                          {r.outcome ? (
                            <OutcomeTag outcome={r.outcome} count={r.count} />
                          ) : (
                            <EmptyValue label="No outcome recorded" />
                          )}
                          <span className="spacer" />
                          <span className="t-caption" title={fmtDateTime(r.fired_at)}>
                            {relTime(r.fired_at, now)}
                          </span>
                        </div>
                        <div className="row gap-1">
                          <TableEntityCell
                            {...linkedSeat({ handle: r.target_handle, ...who(r.target_handle) })}
                          />
                          <span className="spacer" />
                          {/* THE TICK BESIDE THE FIRE, which is the only way
                              to see a catchup: this ran now for something
                              that was due earlier. */}
                          <Tick run={r} zone={row?.timezone} prefix="for " />
                        </div>
                      </div>
                    ))}
                  </div>
                ) : (
                  <EmptyState
                    size="compact"
                    icon={<ClockGlyph size={32} />}
                    title="This schedule has not fired"
                    description="Runs appear here when it fires."
                  />
                )}
              </Card>
            </>
          )}
        </QueryState>
      </div>
    </>
  );
}
