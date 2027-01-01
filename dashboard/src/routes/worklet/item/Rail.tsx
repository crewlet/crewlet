/**
 * Everything about the task that is not its prose, down its right-hand side:
 * its fields, what it is related to, the pages it cites, the atlas entries it
 * touches, what it has cost and who follows it.
 *
 * # Every field a writer can change is changed where it is read
 *
 * A writer's value IS the control — the status mark opens the statuses, the
 * labels open the project's labels, a date opens a date — through the page's
 * one write ([useItemEdits]), conditional on the version the page was drawn
 * from. A reader sees the same values, and the page says once why they cannot
 * change them. Each row still says who last set it and when, from the task's
 * own history ([attribution]).
 *
 * # What this task has cost, in tokens
 *
 * The task's own counters — every turn the engine charged to it (ADR-0022) —
 * so the cost here, the turn cards' numbers and the board card's figure are one
 * count. Tokens and agent time only: this product renders no money.
 *
 * # An absent value is an em dash, never a zero
 *
 * Zero is a measurement: an unestimated task drawn as "0m" and an unheld one
 * as a blank would be two claims nobody wrote down. A task with no turns yet
 * has cost nothing, which IS a measurement, and says so in words.
 */

import { useMemo, useState, type ReactNode } from "react";
import {
  AvatarStack,
  Button,
  EmptyValue,
  IconButton,
  Input,
  LockedLabel,
  Menu,
  Tag,
  Text,
  cx,
} from "@crewlethq/ui";
import {
  ArrowUpRightGlyph,
  CalendarGlyph,
  EyeGlyph,
  EyeOffGlyph,
  FileTextGlyph,
  LinkGlyph,
  PencilGlyph,
  PlusGlyph,
  TriangleAlertGlyph,
  XGlyph,
} from "@crewlethq/icons/glyphs";
import { LayerBoundary } from "~/app/boundaries.tsx";
import { lazyScreen } from "~/app/lazyScreen.ts";
import { usePeekControls } from "~/app/frame/peekAddress.ts";
import { href } from "~/app/router.tsx";
import { PropertiesRail, type Property, type PropertyGroup } from "~/app/frame/PropertiesRail.tsx";
import type { SetBy } from "~/app/frame/ObjectHeader.tsx";
import { pathOf } from "~/app/frame/objects.ts";
import { SeatChip } from "~/components/common.tsx";
import { AssignButton } from "~/components/answers.tsx";
import { StopWatchButton } from "~/components/writes.tsx";
import { FlowTag, PriorityMark, StatusMark, TypeIcon, type RowChrome } from "~/components/work.tsx";
import { badgedFlow, flowBadgeText, flowWhy } from "~/lib/flow.ts";
import { seatPath } from "~/lib/seats.ts";
import { seatBadge } from "~/ui/SeatAvatar.tsx";
import { andList } from "~/lib/words.ts";
import { attribution, type ChangeField } from "~/lib/attribution.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { ATLAS, DOCLET, accessNames, holds, lockReason } from "~/lib/access.ts";
import { useNow } from "~/lib/clock.ts";
import { companyDayOf, dayLabelIn, fmtCompanyDay, useCompanyZone } from "~/lib/companyDay.ts";
import { daysBetween } from "~/lib/timeline.ts";
import { useArtifactPeople } from "~/lib/artifacts/people.ts";
import { unlinkChange, unlinkedSentence } from "~/lib/taskRelations.ts";
import type { AtlasNamed, AtlasSummary } from "~/contract/atlas.ts";
import { ListedArtifactCard } from "~/routes/artifacts/parts.tsx";
import { KindGlyph } from "~/routes/atlas/glyph.tsx";
import { KINDS as ENTRY_KINDS } from "~/routes/atlas/words.ts";
import { NewArtifactMenu } from "~/routes/artifacts/new/NewArtifactMenu.tsx";
import {
  fmtCount,
  fmtCivilDay,
  fmtDateTime,
  fmtDuration,
  humanize,
  plural,
  relTime,
} from "~/lib/format.ts";
import {
  PRIORITIES,
  STATUSES,
  fieldValueState,
  fieldValueText,
  fmtMinutes,
  statusLabel,
  typeName,
  itemPath,
  linkedItem,
  detailItem,
  itemAddress,
} from "~/lib/work.ts";
import type { ActResult } from "~/protocol/act.ts";
import type {
  WorkFieldDef,
  WorkFieldValue,
  WorkFlow,
  WorkItem,
  WorkItemDetail,
  WorkLink,
  WorkProjectDetail,
  WorkUnitRef,
  WorkWatch,
} from "~/protocol/index.ts";
import { RAIL_FIELD, useInlineEdit, useItemEdits } from "./edit.tsx";
import { spendFigure, spendTitle } from "~/lib/spend.ts";

/**
 * What a relation is CALLED from this end.
 *
 * The derived half of a dependency is the one nobody authored — `waiting_on`
 * mirrored onto the blocker — and calling both ends "waiting on" would tell a
 * reader their task is blocked by the very task it is blocking. So the word
 * comes from the pair (kind, derived) rather than from the kind alone.
 */
export function linkHeading(link: WorkLink): string {
  switch (link.kind) {
    case "waiting_on":
      return link.derived ? "Blocks" : "Waiting on";
    case "duplicates":
      return link.derived ? "Duplicated by" : "Duplicates";
    case "page":
      return "Pages";
    default:
      return "Related";
  }
}

/** The relation a task names an atlas entry by (`worklet.RelationEntry`). */
const ATLAS_ENTRY = "atlas_entry";

/**
 * Whether a link's other end is a task (`worklet.RelationKind.NamesTask`): a
 * page and an atlas entry are named by their own ids, and each has a group of
 * its own.
 */
function namesTask(link: WorkLink): boolean {
  return link.kind !== "page" && link.kind !== ATLAS_ENTRY;
}

interface RailProps {
  detail: WorkItemDetail;
  chrome: RowChrome;
  project?: WorkProjectDetail | null;
  now: number;
}

/** Who last set each field, named the way the rows beside it name people. */
function useSetBy({ detail, chrome, now }: RailProps) {
  const seatName = chrome.seatName ?? ((h: string) => h);
  const setBy = useMemo(() => attribution(detail.history), [detail.history]);
  // NAMED THE WAY THE ROWS BESIDE IT NAME PEOPLE: the change log carries a
  // handle, and a line reading `agent-ceo · 21h ago` under a Reporter row
  // saying "Agent CEO" is one person with two names on one screen.
  return (field: ChangeField): SetBy | undefined => {
    const who = setBy.get(field);
    return who
      ? { ...who, actor: seatName(who.actor), ago: who.at ? relTime(who.at, now) : undefined }
      : undefined;
  };
}

/**
 * The task's own fields, each the control that changes it, as ONE list of
 * records: the rail draws them, and so does the lead where the rail falls below
 * the column, so the two cannot disagree about a value or how it is changed.
 */
function useItemFields(props: RailProps): Property[] {
  const { detail, chrome, project, now } = props;
  const item = detail.task;
  // WHAT A HAND-OFF NAMES THE TASK BY: its key, or its id where another task
  // claimed the key first and the key would hand off the claimant.
  const address = itemAddress(detailItem(detail));
  const edits = useItemEdits();
  const can = Boolean(edits?.can);
  const seatName = chrome.seatName ?? ((h: string) => h);
  const seatKind = chrome.seatKind ?? (() => undefined);
  const seatAvatar = chrome.seatAvatar ?? (() => undefined);
  // WHOEVER THE RECORD NAMES (`iam.ActorFor`): a person the identity
  // directory binds to a seat files AS that seat, so the reporter is them.
  const reporter = item.reporter;
  const by = useSetBy(props);
  const tagLabel = (slug: string) => project?.tags?.find((t) => t.slug === slug)?.label ?? slug;
  return [
    {
      label: "Status",
      value: (
        <Pick
          label={`Status of ${item.key}`}
          current={item.status}
          options={STATUSES.map((s) => ({
            value: s.value,
            label: statusLabel(s.value, chrome.statuses),
          }))}
          onPick={(next) =>
            edits?.edit(
              { status: next },
              `Moved ${item.key} to ${statusLabel(next, chrome.statuses)}`,
            )
          }
        >
          <span className="row gap-2">
            <StatusMark status={item.status} />
            {statusLabel(item.status, chrome.statuses)}
          </span>
        </Pick>
      ),
      setBy: by("status"),
    },
    // WHY IT IS OR IS NOT MOVING, as the engine reads it (ADR-0162).
    ...(detail.flow
      ? [
          {
            label: "Flow",
            value: (
              <FlowValue
                flow={detail.flow}
                now={now}
                item={item}
                address={address}
                chrome={chrome}
                stuckHours={project?.stuck_after_hours}
              />
            ),
          },
        ]
      : []),
    {
      label: "Priority",
      // `none` IS A VALUE THE ENGINE MINTS, not an absence: a create
      // defaults the field to it and the change log records it, so the
      // rail answers what the field is SET TO in the word. An absent
      // priority is a different case and still dashes.
      value: !item.priority ? undefined : (
        <Pick
          label={`Priority of ${item.key}`}
          current={item.priority}
          options={PRIORITIES.map((p) => ({
            value: p,
            label: p === "none" ? "No priority" : humanize(p),
          }))}
          onPick={(next) => edits?.edit({ priority: next }, `Set ${item.key} to ${next} priority`)}
        >
          {item.priority === "none" ? (
            <span>No priority</span>
          ) : (
            <PriorityMark priority={item.priority} word />
          )}
        </Pick>
      ),
      setBy: by("priority"),
    },
    {
      label: "Assignee",
      value: (
        <span className="row gap-2 task-rail-assignee">
          {item.assignee ? (
            <>
              <SeatChip
                name={seatName(item.assignee)}
                handle={item.assignee}
                kind={seatKind(item.assignee)}
                avatar={seatAvatar(item.assignee)}
              />
              <Tag appearance="outline" size="xs">
                {seatKind(item.assignee) === "human" ? "person" : "agent"}
              </Tag>
            </>
          ) : (
            <span className="muted">Unassigned</span>
          )}
          {/* THE HAND-OFF HAS ITS OWN DIALOG, with who and one line saying
              why, which is what the new holder is woken with, and it
              is never hidden from a reader who cannot make it. Not on a
              removed task: assigning what nobody can see on a board
              reaches nobody, and the page offers Restore instead. */}
          {!item.removed && (
            <AssignButton
              item={address}
              label={item.key}
              version={item.version}
              assignee={item.assignee ?? ""}
            />
          )}
        </span>
      ),
      setBy: by("assignee"),
    },
    {
      label: "Reporter",
      value: reporter ? (
        <SeatChip
          name={seatName(reporter)}
          handle={reporter}
          kind={seatKind(reporter)}
          avatar={seatAvatar(reporter)}
        />
      ) : undefined,
      setBy: by("reporter"),
    },
    {
      label: "Project",
      // THE KEY BESIDE THE NAME: the name is what a person calls it and
      // the key is what every item, board and link is addressed by. The
      // project read is the one that supplies this rail's vocabulary, so a
      // rail still loading shows the key alone rather than waiting.
      value: (
        <span className="row gap-2">
          <span className="project-key mono">{item.project}</span>
          {project?.name && <RailName>{project.name}</RailName>}
        </span>
      ),
      path: ["worklet", item.project],
      setBy: by("project"),
    },
    {
      label: "Type",
      value: item.type ? (
        <span className="row gap-1">
          <TypeIcon type={item.type} types={chrome.types} decorative />
          {typeName(item.type, chrome.types)}
        </span>
      ) : undefined,
      setBy: by("type"),
    },
    {
      label: "Labels",
      value: (
        <LabelsValue
          current={item.tags ?? []}
          declared={(project?.tags ?? []).filter((t) => !t.archived)}
          labelOf={tagLabel}
          itemKey={item.key}
        />
      ),
      setBy: by("tags"),
    },
    {
      label: "Due",
      value: (
        <DateValue
          field="due"
          label={`Due date of ${item.key}`}
          at={item.due_at}
          now={now}
          allDay={item.due_all_day}
          standing={detail.due_standing}
          onSave={(day) =>
            edits?.edit(
              { due: day },
              day ? `Set ${item.key} due ${fmtCivilDay(day)}` : `Cleared ${item.key}'s due date`,
            )
          }
        />
      ),
      setBy: by("due"),
    },
    ...(item.start_at || can
      ? [
          {
            label: "Start",
            value: (
              <DateValue
                field="start"
                label={`Start date of ${item.key}`}
                at={item.start_at}
                now={now}
                onSave={(day) =>
                  edits?.edit(
                    { start: day },
                    day
                      ? `Set ${item.key} to start ${fmtCivilDay(day)}`
                      : `Cleared ${item.key}'s start`,
                  )
                }
              />
            ),
            setBy: by("start"),
          },
        ]
      : []),
    // WHY IT WAITS, as whoever set the wait said it: plain text, one line.
    // Whether the start has come is the engine's flow, never this clock.
    ...(item.wait_reason
      ? [{ label: waitLabel(detail.flow), value: <span>{item.wait_reason}</span> }]
      : []),
    {
      label: "Estimate",
      value: (
        <EstimateValue points={item.points} minutes={item.estimate_minutes} itemKey={item.key} />
      ),
      setBy: by("points") ?? by("estimate"),
    },
  ];
}

/** The wait's words, labelled by the flow: still waited for, waited for, or neither known. */
function waitLabel(flow: WorkFlow | null): string {
  if (flow?.cause === "start") return "Waits for";
  return flow?.state === "due" ? "Waited for" : "Wait reason";
}

/**
 * The rail's flow: its badge, or the ordinary case's words, why it holds, and
 * where its cause is lifted.
 */
function FlowValue({
  flow,
  now,
  item,
  address,
  chrome,
  stuckHours,
}: {
  flow: WorkFlow;
  now: number;
  item: WorkItem;
  address: string;
  chrome: RowChrome;
  stuckHours: number | undefined;
}) {
  const zone = useCompanyZone();
  const words = {
    zone,
    assignee: item.assignee,
    seatName: chrome.seatName,
    seatKind: chrome.seatKind,
    stuckHours,
  };
  const why = flow.cause === "start" ? "" : flowWhy(flow, words);
  return (
    <span className="task-flow">
      {badgedFlow(flow) ? (
        <FlowTag flow={flow} assignee={item.assignee} chrome={chrome} stuckHours={stuckHours} />
      ) : (
        <span>{flowBadgeText(flow, now, zone)}</span>
      )}
      {why && <span className="t-caption">{why}</span>}
      <FlowRemedy flow={flow} item={item} address={address} chrome={chrome} />
    </span>
  );
}

/**
 * Where a hold is lifted: the seat's own page for a stopped seat (its pause
 * reason and Resume), the models for a model limit, and a hand-off for an
 * item whose assignee left or that has none.
 */
function FlowRemedy({
  flow,
  item,
  address,
  chrome,
}: {
  flow: WorkFlow;
  item: WorkItem;
  address: string;
  chrome: RowChrome;
}) {
  const handle = item.assignee ?? "";
  const name = handle ? (chrome.seatName?.(handle) ?? handle) : "";
  switch (flow.cause) {
    case "paused":
    case "unplaced":
    case "budget":
    case "ending":
    case "parked_elsewhere":
      return handle ? (
        <a className="t-link" href={href(seatPath({ handle, name: "" }))}>
          {`Open ${name}`}
        </a>
      ) : null;
    case "limit":
      return (
        <a className="t-link" href={href(["settings", "models"])}>
          Open the models
        </a>
      );
    case "departed":
    case "nobody":
      return item.removed ? null : (
        <AssignButton item={address} label={item.key} version={item.version} assignee={handle} />
      );
  }
  return null;
}

/**
 * The fields a person opens a task to read or change on a phone. Where the
 * rail cannot stand beside the column they lead it, under the title, so what
 * holds a task never depends on how long its feed has grown.
 */
const LEAD_FIELDS: ReadonlySet<string> = new Set(["Status", "Flow", "Priority", "Assignee", "Due"]);

/** The fields that lead the column where the rail has fallen below it. */
export function ItemLead(props: RailProps) {
  const fields = useItemFields(props).filter((field) => LEAD_FIELDS.has(field.label));
  return (
    <div className="task-lead">
      <PropertiesRail groups={[{ properties: fields }]} headings="sentence" />
    </div>
  );
}

export function ItemRail({
  compact,
  ledAbove,
  ...props
}: RailProps & {
  /** The peek's column: the page's rail less the cost and the record. */
  compact?: boolean;
  /** [ItemLead] states the lead fields above, so the rail does not state them twice. */
  ledAbove?: boolean;
}) {
  const { detail, chrome, project } = props;
  const item = detail.task;
  const seatName = chrome.seatName ?? ((h: string) => h);
  const by = useSetBy(props);
  const fields = useItemFields(props);
  const defs = useMemo(() => {
    const map = new Map<string, WorkFieldDef>();
    for (const group of project?.fields ?? []) {
      for (const field of group.fields) map.set(field.id, field);
    }
    return map;
  }, [project]);

  const groups: PropertyGroup[] = [
    {
      properties: ledAbove ? fields.filter((field) => !LEAD_FIELDS.has(field.label)) : fields,
    },
  ];

  if ((detail.fields ?? []).length > 0) {
    groups.push({
      name: "Fields",
      properties: (detail.fields ?? []).map((field) => ({
        label: field.name || field.slug || field.id,
        value: <FieldValueRow field={field} defs={defs} seatName={seatName} itemKey={item.key} />,
      })),
    });
  }

  // THE RECORD IS READ LAST — when and where the task was filed is what a
  // reader looks up, not what they come to the rail for — so it closes the
  // rail rather than sitting between the fields and the relations.
  const record: PropertyGroup[] = [];
  if (!compact) {
    record.push({
      name: "Record",
      properties: [
        { label: "Created", value: item.created_at ? fmtDateTime(item.created_at) : undefined },
        { label: "Updated", value: item.updated_at ? fmtDateTime(item.updated_at) : undefined },
        {
          label: "In status since",
          value: item.status_entered_at ? fmtDateTime(item.status_entered_at) : undefined,
        },
        ...(item.done_at ? [{ label: "Delivered", value: fmtDateTime(item.done_at) }] : []),
        item.filed_unit
          ? unitProperty("Filed into", detail.units?.filed, item.filed_unit)
          : { label: "Filed into", value: <span className="muted">no unit</span> },
        // ROUTING IS THE MUTABLE HALF — whose lead hears about this now —
        // shown only where it has MOVED: the pair being equal is the
        // ordinary case and repeating it is noise.
        ...(item.routing_unit && item.routing_unit !== item.filed_unit
          ? [
              {
                ...unitProperty("Routes to", detail.units?.routing, item.routing_unit),
                setBy: by("routing_unit"),
              },
            ]
          : []),
        ...((item.former_keys ?? []).length > 0
          ? [
              {
                label: "Former keys",
                value: <span className="mono">{(item.former_keys ?? []).join(", ")}</span>,
              },
            ]
          : []),
      ],
    });
  }

  return (
    <div className="task-rail-body">
      <PropertiesRail groups={groups} headings="sentence" />
      <Relations detail={detail} chrome={chrome} />
      <PageLinks links={(detail.links ?? []).filter((l) => l.kind === "page")} />
      <EntryLinks detail={detail} />
      <ArtifactLinks item={detail.task.key} />
      <Watches detail={detail} />
      {!compact && <Cost detail={detail} />}
      <Watching detail={detail} chrome={chrome} />
      {record.length > 0 && (
        <div className="task-rail-section">
          <PropertiesRail groups={record} headings="sentence" />
        </div>
      )}
    </div>
  );
}

/**
 * A writer's picker, drawn AS THE VALUE: the kit's menu, whose trigger is the
 * mark the rail always drew, so a writer's rail reads exactly like a reader's
 * and the choices open under the value they change.
 */
function Pick({
  label,
  current,
  options,
  onPick,
  children,
}: {
  label: string;
  current: string;
  options: readonly { value: string; label: string }[];
  onPick: (value: string) => unknown;
  children: ReactNode;
}) {
  const edits = useItemEdits();
  if (!edits?.can) return <>{children}</>;
  return (
    <span className="cell-edit">
      <Menu
        // THE TRIGGER IS THE VALUE: flush, in the rail's own size and ink.
        // NAMED BY THE VALUE IT SHOWS, then by `label` ("In review, Status
        // of ENG-42"), which the kit's value trigger says after it.
        valueTrigger
        label={label}
        trigger={children}
        items={options.map((option) => ({
          key: option.value || "-",
          label: option.label,
          checked: option.value === current,
          disabled: edits.busy,
          onSelect: () => {
            if (option.value !== current) void onPick(option.value);
          },
        }))}
      />
    </span>
  );
}

/** The labels, and for a writer the project's declared set to tick. */
function LabelsValue({
  current,
  declared,
  labelOf,
  itemKey,
}: {
  current: string[];
  declared: { slug: string; label: string }[];
  labelOf: (slug: string) => string;
  itemKey: string;
}) {
  const edits = useItemEdits();
  const chips =
    current.length > 0 ? (
      <span className="row wrap gap-1">
        {current.map((slug) => (
          <Tag key={slug} appearance="outline" size="sm">
            {labelOf(slug)}
          </Tag>
        ))}
      </span>
    ) : (
      <EmptyValue label="No labels" />
    );
  // THE PROJECT'S OWN SET, and nothing else: `labels` REPLACES the task's,
  // and every one must be a tag the project declares — the engine refuses the
  // rest rather than inventing a grouping somebody mistyped.
  if (!edits?.can || declared.length === 0) return chips;
  return (
    <span className="cell-edit">
      <Menu
        // THE TRIGGER IS THE VALUE: flush, in the rail's own size and ink.
        valueTrigger
        label={`Labels of ${itemKey}`}
        trigger={chips}
        items={declared.map((tag) => {
          const on = current.includes(tag.slug);
          return {
            key: tag.slug,
            label: tag.label,
            checked: on,
            disabled: edits.busy,
            onSelect: () => {
              const next = on ? current.filter((s) => s !== tag.slug) : [...current, tag.slug];
              void edits.edit(
                { labels: next },
                `${on ? "Took" : "Put"} “${tag.label}” ${on ? "off" : "on"} ${itemKey}`,
              );
            },
          };
        })}
      />
    </span>
  );
}

/** A day: the date and how far off it is — and for a writer, a date to pick. */
/**
 * A due date's distance in CALENDAR days on the company's clock, as the
 * engine stood it: "today", "tomorrow", "in 42 days", "2 days overdue".
 *
 * OVERDUE IS THE ENGINE'S WORD, not the sign of `days`: finished work past
 * its date is not late, it is done, and it reads "2 days ago" like any other
 * past date. Whole days rather than the shared clock's hours, because a date
 * is a day on a calendar — "1d ago" for a task due the day before yesterday
 * was an instant's distance read against the reader's own midnight.
 */
export function standingWords(standing: { days: number; overdue?: boolean }): string {
  const { days, overdue } = standing;
  if (days === 0) return "today";
  if (days === 1) return "tomorrow";
  if (days > 1) return `in ${days} days`;
  const late = -days;
  if (overdue) return `${plural(late, "day")} overdue`;
  return late === 1 ? "yesterday" : `${late} days ago`;
}

function DateValue({
  field,
  label,
  at,
  now,
  allDay,
  standing,
  onSave,
}: {
  field: "due" | "start";
  label: string;
  at?: string;
  now: number;
  allDay?: boolean;
  /** The engine's standing of a DUE date on the company's calendar — see
   *  [standingWords]. A start date has none, and its distance is counted the
   *  same way here, in whole days of the company's calendar. */
  standing?: { days: number; overdue?: boolean };
  /** A `YYYY-MM-DD`, or null to clear. */
  onSave: (day: string | null) => Promise<ActResult | null> | undefined;
}) {
  const edits = useItemEdits();
  const zone = useCompanyZone();
  const editor = useInlineEdit<string>(field, `the ${field} date`, RAIL_FIELD);
  const { draft } = editor;
  if (draft !== null && edits?.can) {
    return (
      <form
        className="task-rail-edit"
        onKeyDown={editor.keys}
        onSubmit={(event) => {
          event.preventDefault();
          void editor.save(onSave(draft || null));
        }}
      >
        <Input
          type="date"
          aria-label={label}
          value={draft}
          autoFocus
          onChange={(event) => editor.set(event.target.value)}
        />
        <Button size="small" variant="primary" type="submit" loading={edits.busy}>
          Save
        </Button>
        <Button size="small" variant="ghost" onClick={editor.close}>
          Cancel
        </Button>
      </form>
    );
  }
  // THE DISTANCE, never the date a second time: past a month the shared
  // clock's relative reading IS the absolute date, and the rail printed
  // "Nov 09, 2026" twice. A due date takes the engine's words instead.
  //
  // THE DATE IS THE COMPANY'S ([companyDayOf]), the calendar the engine's
  // standing beside it is counted on: read on this browser's clock, a day
  // picked as Nov 30 read Nov 29 to every reader west of the company. Only a
  // due date with a time of its own names an instant, on the title.
  const absolute = at ? fmtCompanyDay(at, zone) : "";
  const instant = at && field === "due" && !allDay ? fmtDateTime(at) : undefined;
  // A DATE WITH NO STANDING (a start date) is counted the way the engine
  // counts one: whole days on the company's calendar, from its today.
  const day = at ? companyDayOf(at, zone) : "";
  const distance = !at
    ? ""
    : standing
      ? standingWords(standing)
      : day
        ? standingWords({ days: daysBetween(dayLabelIn(now, zone), day) })
        : "";
  const shown = at ? (
    <span className={cx("task-date", standing?.overdue && "overdue")}>
      <CalendarGlyph size="xs" />
      <span title={instant}>{absolute}</span>
      {distance && distance !== absolute && (
        <span className={standing?.overdue ? undefined : "muted"}>{distance}</span>
      )}
      {allDay && <span className="muted">all day</span>}
    </span>
  ) : undefined;
  if (!edits?.can) return shown ?? <EmptyValue />;
  return (
    <span className="row gap-1">
      {shown ?? <EmptyValue />}
      <IconButton
        ref={editor.pencil}
        size="sm"
        variant="ghost"
        className="task-edit"
        label={`Change the ${label.toLowerCase()}`}
        icon={<PencilGlyph size="xs" />}
        onClick={() => editor.start(day)}
      />
    </span>
  );
}

/** The size: points, time, or both — and for a writer, both to set. */
function EstimateValue({
  points,
  minutes,
  itemKey,
}: {
  points?: number;
  minutes?: number;
  itemKey: string;
}) {
  const edits = useItemEdits();
  const editor = useInlineEdit<{ points: string; minutes: string }>(
    "estimate",
    "the estimate",
    RAIL_FIELD,
  );
  const { draft } = editor;
  if (draft !== null && edits?.can) {
    const toNumber = (raw: string) => (raw.trim() === "" ? null : Number(raw));
    const p = toNumber(draft.points);
    const m = toNumber(draft.minutes);
    const bad = [p, m].some((v) => v !== null && (!Number.isFinite(v) || v < 0));
    return (
      <form
        className="task-rail-edit"
        onKeyDown={editor.keys}
        onSubmit={(event) => {
          event.preventDefault();
          if (bad) return;
          void editor.save(edits.edit({ points: p, estimate_minutes: m }, `Sized ${itemKey}`));
        }}
      >
        {/* LABELLED IN SIGHT, not by a placeholder that goes the moment a
            number is typed; the name a screen reader hears starts with the
            same word and says whose. */}
        <label className="task-rail-edit-field">
          <span>Points</span>
          <Input
            type="number"
            min={0}
            aria-label={`Points of ${itemKey}`}
            value={draft.points}
            autoFocus
            onChange={(event) => editor.set({ ...draft, points: event.target.value })}
          />
        </label>
        <label className="task-rail-edit-field">
          <span>Minutes</span>
          <Input
            type="number"
            min={0}
            aria-label={`Minutes estimated for ${itemKey}`}
            value={draft.minutes}
            onChange={(event) => editor.set({ ...draft, minutes: event.target.value })}
          />
        </label>
        <Button
          size="small"
          variant="primary"
          type="submit"
          loading={edits.busy}
          disabledReason={bad ? "A size is a number, zero or more." : undefined}
        >
          Save
        </Button>
        <Button size="small" variant="ghost" onClick={editor.close}>
          Cancel
        </Button>
      </form>
    );
  }
  const parts = [
    points ? `${points} ${points === 1 ? "point" : "points"}` : "",
    minutes ? fmtMinutes(minutes) : "",
  ].filter(Boolean);
  const shown = parts.length > 0 ? <span>{parts.join(" · ")}</span> : undefined;
  if (!edits?.can) return shown ?? <EmptyValue label="Not estimated" />;
  return (
    <span className="row gap-1">
      {shown ?? <EmptyValue label="Not estimated" />}
      <IconButton
        ref={editor.pencil}
        size="sm"
        variant="ghost"
        className="task-edit"
        label={`Change the estimate of ${itemKey}`}
        icon={<PencilGlyph size="xs" />}
        onClick={() =>
          editor.start({
            points: points ? String(points) : "",
            minutes: minutes ? String(minutes) : "",
          })
        }
      />
    </span>
  );
}

/**
 * A custom field's value — and for a writer, the value to set, in the shape
 * its declaration takes: one of its options, a box to tick, or the value as
 * text, which the engine checks against the declaration and refuses naming the
 * rule rather than rounding or coercing it to fit.
 */
function FieldValueRow({
  field,
  defs,
  seatName,
  itemKey,
}: {
  field: WorkFieldValue;
  defs: Map<string, WorkFieldDef>;
  seatName: (handle: string) => string;
  itemKey: string;
}) {
  const edits = useItemEdits();
  const def = defs.get(field.id);
  const state = fieldValueState(field);
  const unset = field.value === null || field.value === undefined || field.value === "";
  const name = field.name || field.slug || field.id;
  const editor = useInlineEdit<string>(`field:${field.id}`, name, RAIL_FIELD);
  const { draft } = editor;
  // A FIELD NOTHING DECLARES, or one another tracker wrote, is read and never
  // set from here: there is no declaration to check a value against.
  const editable = Boolean(edits?.can && def && !def.archived && field.slug && !state);
  const set = (value: unknown, done: string) =>
    edits?.edit({ fields: { [field.slug!]: value } }, done);
  const shown = (
    <>
      {unset ? <EmptyValue label="Not set" /> : fieldValueText(field, defs, seatName)}
      {state && <span className="work-field-state">{state}</span>}
    </>
  );
  if (!editable || !def) return shown;
  const options = def.config?.options ?? [];
  if (def.type === "dropdown" && options.length > 0) {
    return (
      <Pick
        label={`${name} of ${itemKey}`}
        current={String(field.value ?? "")}
        options={[
          { value: "", label: "Not set" },
          ...options.map((o) => ({ value: o.id, label: o.name })),
        ]}
        onPick={(next) => set(next || null, `Set ${name} on ${itemKey}`)}
      >
        {shown}
      </Pick>
    );
  }
  if (def.type === "checkbox") {
    return (
      <Pick
        label={`${name} of ${itemKey}`}
        current={field.value === true ? "yes" : field.value === false ? "no" : ""}
        options={[
          { value: "yes", label: "Yes" },
          { value: "no", label: "No" },
        ]}
        onPick={(next) => set(next === "yes", `Set ${name} on ${itemKey}`)}
      >
        {shown}
      </Pick>
    );
  }
  if (draft !== null) {
    return (
      <form
        className="task-rail-edit"
        onKeyDown={editor.keys}
        onSubmit={(event) => {
          event.preventDefault();
          void editor.save(
            set(draft.trim() === "" ? null : draft.trim(), `Set ${name} on ${itemKey}`),
          );
        }}
      >
        <Input
          type={def.type === "date" && !def.config?.time ? "date" : "text"}
          aria-label={`${name} of ${itemKey}`}
          value={draft}
          autoFocus
          onChange={(event) => editor.set(event.target.value)}
        />
        <Button size="small" variant="primary" type="submit" loading={edits?.busy}>
          Save
        </Button>
        <Button size="small" variant="ghost" onClick={editor.close}>
          Cancel
        </Button>
      </form>
    );
  }
  return (
    <span className="row gap-1">
      {shown}
      <IconButton
        ref={editor.pencil}
        size="sm"
        variant="ghost"
        className="task-edit"
        label={`Change ${name}`}
        icon={<PencilGlyph size="xs" />}
        onClick={() =>
          editor.start(
            unset ? "" : Array.isArray(field.value) ? field.value.join(", ") : String(field.value),
          )
        }
      />
    </span>
  );
}

/**
 * A name in the rail: one line, cut with an ellipsis, and whole on hover while
 * it is cut. `.truncate` on an inline box cuts nothing, and alone says nothing.
 */
function RailName({ children }: { children: ReactNode }) {
  return (
    <Text variant="inherit" truncate>
      {children}
    </Text>
  );
}

/**
 * A team this item names, as a person reads it and as a link to its work.
 *
 * THE NAME IS WHAT IS DRAWN AND THE KEY IS WHAT IS FOLLOWED — the key is what
 * the row holds, and the engine matches it against the whole set of that
 * team's spellings. A reference the chart no longer has is a finding, drawn in
 * a warning tag and unlinked.
 */
function unitProperty(label: string, unit: WorkUnitRef | undefined, stored: string): Property {
  if (unit && unit.resolved === false) {
    return {
      label,
      value: (
        <Tag variant="warning" appearance="outline" title="The current org chart has no such unit">
          {unit.key || stored}
        </Tag>
      ),
    };
  }
  const key = unit?.key || stored;
  return {
    label,
    value: <RailName>{unit?.name || key}</RailName>,
    path: ["worklet", "tasks"],
    query: { unit: key },
  };
}

/**
 * What the task is attached to, by what each relation MEANS from this end —
 * the task it is filed under first, then its dependencies and relations.
 *
 * EACH RELATION COMES OFF FROM HERE, for a reader who may change the task: on
 * the end that holds the edge (`lib/taskRelations.ts`), which for a related
 * link or a duplicate drawn from the other task is a change to that task.
 */
export function Relations({ detail, chrome }: { detail: WorkItemDetail; chrome: RowChrome }) {
  const edits = useItemEdits();
  const links = (detail.links ?? []).filter(namesTask);
  const parent = detail.parent;
  const self = { id: detail.task.id, address: itemAddress(detailItem(detail)) };
  const unlink = (link: WorkLink) => {
    if (!edits?.can) return undefined;
    const other = itemAddress(linkedItem(link));
    const change = unlinkChange(link, self, other);
    if (!change) return undefined;
    const said = unlinkedSentence(link, detail.task.key, link.key || link.other);
    // A GESTURE THE ENGINE RESOLVES AS IT LANDS, so it carries no version: a
    // link taken off composes with whatever else moved on the task.
    return () =>
      void (change.item === self.address
        ? edits.edit(change.args, said, false)
        : edits.write.run({ item: change.item, ...change.args }, { done: said }));
  };
  if (links.length === 0 && !parent && !detail.task.parent) return null;
  return (
    <section className="task-rail-section" aria-label="Relations">
      <div className="task-lbl">Relations</div>
      {(parent || detail.task.parent) && (
        <a
          className="task-rail-link"
          href={href(parent ? itemPath(parent) : ["worklet", detail.task.parent!])}
        >
          <ArrowUpRightGlyph size="xs" />
          <span className="muted">Part of</span>
          <span className="work-key mono">{parent?.key || detail.task.parent}</span>
          {parent?.title && <RailName>{parent.title}</RailName>}
        </a>
      )}
      {links.map((link) => (
        <div key={`${link.kind}:${link.other}`} className="task-rail-link-row">
          <a className="task-rail-link" href={href(itemPath(linkedItem(link)))}>
            <LinkGlyph size="xs" />
            <span className="muted">{linkHeading(link)}</span>
            <span className="work-key mono">{link.key || link.other}</span>
            <RailName>{link.title}</RailName>
          </a>
          {/* THE OTHER END'S STATE AS ITS MARK, with its word on hover and
              to a screen reader: a badge beside a key and a title in a 316px
              rail squeezed the title to three letters. */}
          {link.status && (
            <span className="task-rail-status" title={statusLabel(link.status, chrome.statuses)}>
              <StatusMark status={link.status} />
              <span className="sr-only">{statusLabel(link.status, chrome.statuses)}</span>
            </span>
          )}
          {/* THE REPAIR AND THE FINDING ARE DIFFERENT STATES: the first is a
              commit the tracker duty writes shortly, the second an edge whose
              mirror was refused for good. */}
          {link.one_sided && !link.one_sided_final && (
            <Tag variant="info" size="xs" title="The other side updates shortly">
              mirror pending
            </Tag>
          )}
          {link.one_sided_final && (
            <Tag variant="warning" size="xs" title="The other end is gone, removed, or full">
              one-sided
            </Tag>
          )}
          {(() => {
            const remove = unlink(link);
            return remove ? (
              <IconButton
                size="sm"
                variant="ghost"
                className="task-edit"
                label={`Unlink ${link.key || link.other}`}
                icon={<XGlyph size="xs" />}
                disabled={edits?.busy}
                onClick={remove}
              />
            ) : null;
          })()}
        </div>
      ))}
    </section>
  );
}

/**
 * The pages the task cites, by their titles.
 *
 * A PAGE IS ADDRESSED BY THE FRAME'S OWN MAP — `#/doclet/pages/{id}` — and
 * a page edge's `other` IS that id: the tracker resolves the far end of an edge
 * against its own tasks only, so on a page edge the key and title are empty and
 * the title is the page's own answer.
 */
function PageLinks({ links }: { links: WorkLink[] }) {
  if (links.length === 0) return null;
  return (
    <section className="task-rail-section" aria-label="Pages">
      <div className="task-lbl">Pages</div>
      {links.map((link) => (
        <PageLink key={link.other} id={link.other} />
      ))}
    </section>
  );
}

function PageLink({ id }: { id: string }) {
  // A PAGE IS DOCLET'S, so its title is asked only of a reader holding
  // Doclet; anybody else is told what would name it, rather than a refusal
  // drawn as a page this node cannot read.
  const { doclet, loading } = useViewer();
  const page = useQuery("page", { id }, { pollMs: 300_000, enabled: doclet });
  const locked = !loading && !doclet;
  return (
    <a className="task-rail-link" href={href(pathOf({ kind: "page", id }))}>
      <FileTextGlyph size="xs" />
      <RailName>
        {locked
          ? `A page · needs ${accessNames([DOCLET])} access`
          : page.data?.page?.title || (page.error ? "A page this node cannot read" : id)}
      </RailName>
    </a>
  );
}

/** The link dialog, out of the atlas's chunk: mounted only while open, as the New task sheet is. */
const LinkEntryDialog = lazyScreen("atlas", (module) => module.LinkEntryDialog);

/** How often a task's entries are named again: an entry is renamed rarely. */
const ENTRY_NAMES_POLL_MS = 300_000;

/**
 * The atlas entries the task touches, as chips that open each entry's sheet.
 *
 * AN ENTRY IS THE ATLAS'S, so it is named only for a reader holding Atlas.
 * Anybody else reads how many the task names and the access that would name
 * them: the engine leaves those links out of their answer and counts them
 * (`entries_withheld`), and nothing here asks the atlas on their behalf.
 */
function EntryLinks({ detail }: { detail: WorkItemDetail }) {
  const viewer = useViewer();
  const ids = useMemo(
    () => (detail.links ?? []).filter((l) => l.kind === ATLAS_ENTRY).map((l) => l.other),
    [detail.links],
  );
  if (viewer.loading) return null;
  if (!holds(viewer.grants, ATLAS)) {
    const count = detail.entries_withheld;
    if (count === 0) return null;
    return (
      <section className="task-rail-section" aria-label="Atlas entries">
        <div className="task-lbl">Atlas entries</div>
        <span className="t-caption">
          <LockedLabel reason={lockReason([ATLAS])}>
            {plural(count, "atlas entry", "atlas entries")}
          </LockedLabel>
        </span>
      </section>
    );
  }
  return <NamedEntries ids={ids} itemKey={detail.task.key} />;
}

/** Take links off the task: the ids the task holds, and what a sentence calls their entry. */
type Unlink = (ids: readonly string[], name: string) => void;

/** One entry the task names, with every id the task holds it under. */
interface LinkedEntry {
  entry: AtlasSummary;
  /** The ids as the task stores them, which is what a removal names. */
  stored: string[];
}

/**
 * The entries a read names, one per entry. A task that named two members of
 * one merged entry holds two ids of it, and the engine answers both under the
 * entry they merged into: it is drawn once, and removed by every id.
 */
function linkedEntries(named: readonly AtlasNamed[]): LinkedEntry[] {
  const byEntry = new Map<string, LinkedEntry>();
  for (const { id, entry } of named) {
    const held = byEntry.get(entry.id);
    if (held) held.stored.push(id);
    else byEntry.set(entry.id, { entry, stored: [id] });
  }
  return [...byEntry.values()];
}

/** What a link to an entry the atlas no longer holds is called. */
const GONE_ENTRY = "an entry no longer in the atlas";

/** The entries a holder of Atlas reads by name, each removable and one more linkable by a writer. */
function NamedEntries({ ids, itemKey }: { ids: readonly string[]; itemKey: string }) {
  const edits = useItemEdits();
  const [adding, setAdding] = useState(false);
  const asked = useMemo(() => ({ ids: ids.join(",") }), [ids]);
  const named = useQuery("atlas_named", asked, {
    pollMs: ENTRY_NAMES_POLL_MS,
    enabled: ids.length > 0,
  });
  const can = Boolean(edits?.can);
  const linked = useMemo(() => linkedEntries(named.data?.named ?? []), [named.data]);
  if (ids.length === 0 && !can) return null;
  const missing = named.data?.missing ?? [];
  // A GESTURE THE ENGINE RESOLVES AS IT LANDS, so it carries no version: a
  // link taken off composes with whatever else moved on the task.
  const unlink: Unlink | undefined =
    edits && can
      ? (stored, name) =>
          void edits.edit(
            { linked_entries: { remove: [...stored] } },
            `Unlinked ${name} from ${itemKey}`,
            false,
          )
      : undefined;
  return (
    <section className="task-rail-section" aria-label="Atlas entries">
      <div className="task-lbl">Atlas entries</div>
      {linked.length + missing.length > 0 && (
        <span className="row wrap gap-1">
          {linked.map((one) => (
            <EntryChip key={one.entry.id} linked={one} onUnlink={unlink} />
          ))}
          {missing.map((id) => (
            <Tag
              key={id}
              variant="warning"
              appearance="outline"
              size="sm"
              title="The atlas no longer holds this entry"
              onRemove={unlink ? () => unlink([id], GONE_ENTRY) : undefined}
              removeAriaLabel={`Unlink ${GONE_ENTRY}`}
            >
              Missing entry
            </Tag>
          ))}
        </span>
      )}
      {!named.data && !named.loading && ids.length > 0 && (
        <p className="t-caption">
          {named.detail ??
            `The atlas could not be read, so ${plural(ids.length, "entry", "entries")} could not be named.`}
        </p>
      )}
      {missing.length > 0 && (
        <p className="t-caption">
          {`${plural(missing.length, "entry", "entries")} ${missing.length === 1 ? "is" : "are"} no longer in the atlas.`}
        </p>
      )}
      {edits && can && (
        <Button
          size="small"
          variant="ghost"
          leadingIcon={<PlusGlyph size="sm" />}
          onClick={() => setAdding(true)}
        >
          Link an atlas entry
        </Button>
      )}
      {edits && adding && (
        <LayerBoundary title="Link an atlas entry" onClose={() => setAdding(false)}>
          <LinkEntryDialog
            item={edits.item}
            named={edits.label}
            linked={[...ids, ...linked.map((one) => one.entry.id)]}
            onClose={() => setAdding(false)}
          />
        </LayerBoundary>
      )}
    </section>
  );
}

/** One entry as its chip: its kind's glyph and its name, opening its sheet. */
function EntryChip({ linked, onUnlink }: { linked: LinkedEntry; onUnlink: Unlink | undefined }) {
  const { open } = usePeekControls();
  const { entry, stored } = linked;
  return (
    <Tag
      appearance="outline"
      size="sm"
      leadingIcon={<KindGlyph kind={entry.kind} size="xs" />}
      title={`${ENTRY_KINDS[entry.kind].word} · ${entry.key}`}
      onClick={() => open({ kind: "atlas", id: entry.id })}
      onRemove={onUnlink ? () => onUnlink(stored, entry.name) : undefined}
      removeAriaLabel={`Unlink ${entry.name}`}
    >
      {entry.name}
    </Tag>
  );
}

/** How many artifacts the rail lists, the most recently changed first. */
const RAIL_ARTIFACTS = 20;

/**
 * The artifacts made or changed for the task: every artifact whose own history
 * names the item a turn was charged to when it wrote, by the item's key, as the
 * engine records it (`artifacts.Authority.WorkItem`).
 *
 * THE ENGINE FILTERS THE LISTING ROW BY ROW, so a reader is shown only the
 * artifacts they could open anyway. The answer's `total` is not drawn: it
 * counts rows the reader's access withheld, and saying "3 more" would tell a
 * reader that artifacts they cannot open exist.
 *
 * A reader holding the artifacts app is offered a new artifact for the task
 * (`NewArtifactMenu`: each kind's create page, carrying `item=`), which the engine then
 * lists here; for anybody else the section is left out until there is
 * something to list.
 */
function ArtifactLinks({ item }: { item: string }) {
  const listed = useQuery(
    "artifacts",
    { work_item: item, "max-keys": RAIL_ARTIFACTS },
    { pollMs: 300_000, enabled: item !== "" },
  );
  const people = useArtifactPeople();
  const now = useNow();
  const { grants } = useViewer();
  const canStart = item !== "" && holds(grants, "artifacts");
  const rows = listed.data?.contents ?? [];
  if (rows.length === 0 && !canStart) return null;
  return (
    <section className="task-rail-section" aria-label="Artifacts">
      <div className="task-lbl">Artifacts</div>
      {rows.length > 0 && (
        <ul className="task-rail-artifacts" role="list">
          {rows.map((artifact) => (
            <li key={artifact.id}>
              <ListedArtifactCard item={artifact} people={people} now={now} size="compact" />
            </li>
          ))}
        </ul>
      )}
      {canStart && <NewArtifactMenu item={item} quiet />}
    </section>
  );
}

/** "What this task has cost": turns, tokens and agent time, and the hand-offs. */
export function Cost({ detail }: { detail: WorkItemDetail }) {
  const item = detail.task;
  const spend = item.spend;
  const handoffs = item.reassignments ?? 0;
  const budget = detail.reassignment_budget;
  return (
    <section className="task-rail-section" aria-label="What this task has cost">
      <div className="task-lbl">What this task has cost</div>
      {/* ANY FIGURE IS A CHARGE. A segment continuing a turn counted on
          another item charges tokens and time with no turn, and gating the
          panel on the turn count alone called that task free. The term comes
          first in each group, as a definition list requires, and the style
          lifts the figure above it. */}
      {spend && (spend.turns || spend.tokens || spend.wall_ms) ? (
        <dl className="task-cost">
          <div>
            <dt>{spend.turns === 1 ? "turn" : "turns"}</dt>
            <dd className="task-num">{fmtCount(spend.turns ?? 0)}</dd>
          </div>
          <div>
            <dt>tokens</dt>
            <dd className="task-num" title={spendTitle(spend.tokens ?? 0, spend.gapped)}>
              {spendFigure(spend.tokens ?? 0, spend.gapped)}
            </dd>
          </div>
          <div>
            <dt>agent time</dt>
            <dd className="task-num">
              {spend.wall_ms ? fmtDuration(spend.wall_ms) : <EmptyValue label="Not measured" />}
            </dd>
          </div>
        </dl>
      ) : (
        <p className="t-caption">No agent turn has been charged to it yet.</p>
      )}
      {/* THE HAND-OFF COUNT IS A BUDGET, not trivia: a task handed on too many
          times has stopped being work and started being a hot potato, and the
          engine refuses the next hand-off rather than letting it circle. The
          limit is the ENGINE'S, served beside the count, and the warning is
          where the engine starts refusing. */}
      <p className="task-handoffs t-caption">
        {/* WHAT THE NUMBER IS, in a sentence: "Hand-offs 0 of 8" left a
            reader to guess that 8 is how many times the engine lets a task
            change hands before it refuses the next. */}
        {budget === undefined
          ? `Handed over ${plural(handoffs, "time")}`
          : `Handed over ${handoffs} of the ${budget} times the engine allows`}
        {budget !== undefined && handoffs >= budget && (
          <span className="task-handoffs-full">
            <TriangleAlertGlyph size="xs" /> the next hand-off will be refused
          </span>
        )}
      </p>
    </section>
  );
}

/** A watch's last outcome as its tag draws it: the state it names. */
const WATCH_OUTCOME_TONE: Record<string, "success" | "danger" | "warning" | "neutral"> = {
  passed: "success",
  failed: "danger",
  error: "warning",
};

/** How an ended watch ended, in a word (`worklet.WatchEnd`). */
const WATCH_END_WORDS: Record<string, string> = {
  woke: "Woke the item",
  expired: "Expired",
  left: "Item left In progress",
  stopped: "Stopped",
};

/** A watch's cadence as the rail says it: "every 5 min". */
export function watchCadence(seconds: number): string {
  const minutes = Math.max(1, Math.round(seconds / 60));
  return minutes % 60 === 0 ? `every ${minutes / 60} h` : `every ${minutes} min`;
}

/**
 * The checks the engine watches for the task (ADR-0162): each running one, and
 * the latest that ended, saying how. Each reads "Watching ..." in the engine's
 * own words, its cadence and its end, and its last result as the outcome and
 * the typed value read; the result's sentence and the next run are not drawn.
 * A running watch offers Stop, which the engine decides.
 */
function Watches({ detail }: { detail: WorkItemDetail }) {
  const all = detail.watches ?? [];
  const latestEnded = all.find((w) => w.ended);
  const shown = [...all.filter((w) => !w.ended), ...(latestEnded ? [latestEnded] : [])];
  const zone = useCompanyZone();
  const now = useNow();
  if (shown.length === 0) return null;
  const address = itemAddress(detailItem(detail));
  return (
    <section className="task-rail-section" aria-label="Watches">
      <span className="task-lbl">Watches</span>
      {shown.map((watch) => (
        <WatchRow key={watch.id} watch={watch} item={address} zone={zone} now={now} />
      ))}
    </section>
  );
}

function WatchRow({
  watch,
  item,
  zone,
  now,
}: {
  watch: WorkWatch;
  item: string;
  zone: string;
  now: number;
}) {
  const said = watch.said.charAt(0).toUpperCase() + watch.said.slice(1);
  const last = watch.last;
  return (
    <div className="task-watch">
      <div className="task-watch-row">
        <Text variant="cell">{said}</Text>
        {watch.ended ? (
          <Tag appearance="outline" size="xs">
            {WATCH_END_WORDS[watch.end] ?? humanize(watch.end)}
          </Tag>
        ) : (
          <StopWatchButton item={item} watch={watch.id} label={watch.said} />
        )}
      </div>
      <Text variant="caption" as="div">
        {`${watchCadence(watch.every_seconds)} · until ${fmtCompanyDay(watch.until, zone, now)}`}
      </Text>
      {last && (
        <div className="task-handoffs">
          <Tag variant={WATCH_OUTCOME_TONE[last.outcome] ?? "neutral"} size="xs">
            {humanize(last.outcome)}
          </Tag>
          {last.observed && (
            <Text variant="caption" mono>
              {last.observed}
            </Text>
          )}
        </div>
      )}
    </div>
  );
}

/**
 * How many watchers' faces the rail draws before it counts the rest: the
 * kit's own default for a stack, the most a glance at who reads.
 */
const WATCHERS_SHOWN = 4;

/**
 * Who follows the task, and — for the reader — following it or not.
 *
 * MUTED IS NOT THE SAME AS NOT WATCHING, and both travel: a set that carried
 * only the difference would silently re-add everybody on the next mention.
 *
 * LAID OUT AS THE RAIL'S OTHER SECTIONS ARE: the label over its content, and
 * the content one row, who watches at its start and the reader's own press
 * at its end. WHO WATCHES IS THE KIT'S STACK, one size and one overlap for a
 * person and an agent alike, named once for a screen reader and, for the
 * pointer, by its title. Drawn face by face in inline spans, a person's
 * initials sat lower than an agent's character beside them.
 */
function Watching({ detail, chrome }: { detail: WorkItemDetail; chrome: RowChrome }) {
  const item = detail.task;
  const edits = useItemEdits();
  const viewer = useViewer();
  const watchers = item.watchers ?? [];
  const muted = new Set(item.muted ?? []);
  // UNDER THE NAME A WATCH IS WRITTEN UNDER (`iam.ActorFor`): a person the
  // directory binds to a seat follows AS the seat, anybody bound to none under
  // their login — so an unbound reader who follows the task reads as following
  // it, where by the seat they hold none of they never did.
  const me = viewer.owner;
  const mine = me !== "" && watchers.includes(me) && !muted.has(me);
  const seatName = chrome.seatName ?? ((h: string) => h);
  const names = andList(watchers.map((h) => `${seatName(h)}${muted.has(h) ? " (muted)" : ""}`));
  return (
    <section className="task-rail-section task-watching" aria-label="Watching">
      <span className="task-lbl">Watching</span>
      <div className="task-watching-row">
        {watchers.length === 0 ? (
          <span className="t-caption">Nobody</span>
        ) : (
          <AvatarStack
            members={watchers.map((handle) => ({
              id: handle,
              ...seatBadge(
                seatName(handle),
                chrome.seatKind?.(handle),
                chrome.seatAvatar?.(handle),
              ),
            }))}
            // THE RAIL'S FACE SIZE, as its people chips draw theirs; the kit
            // overlaps this step by 2px, which keeps both initials clear.
            size="xs"
            max={WATCHERS_SHOWN}
            label={`Watching: ${names}`}
            title={names}
          />
        )}
        {edits && (
          <Button
            size="small"
            variant="ghost"
            flush
            leadingIcon={mine ? <EyeOffGlyph size="sm" /> : <EyeGlyph size="sm" />}
            loading={edits.busy}
            disabledReason={edits.can ? undefined : edits.reason}
            onClick={() =>
              void edits.edit(
                { watch: !mine },
                mine ? `Stopped watching ${item.key}` : `Watching ${item.key}`,
                false,
              )
            }
          >
            {mine ? "Unwatch" : "Watch"}
          </Button>
        )}
      </div>
      {watchers.some((h) => muted.has(h)) && (
        <span className="t-caption">
          {`Muted: ${watchers
            .filter((h) => muted.has(h))
            .map(seatName)
            .join(", ")}`}
        </span>
      )}
    </section>
  );
}
