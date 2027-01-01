/**
 * One task, whole — as a page, and as the panel a list opens beside itself.
 *
 * # The page is the approved Issue artboard
 *
 * A reading column and a rail beside it, each its own scroller, flush with
 * the sheet. The column is the task in the order a person reads one: what it
 * is (title and description), what "done" means (its checklists), what it is
 * made of (its sub-tasks), and what has happened on it (its activity — the
 * changes, the conversation and every agent turn charged to it, with the one
 * running now at the foot and the box to write in under that). The rail is
 * its fields, its relations and pages, what it has cost in tokens and who
 * follows it.
 *
 * # Changed as the person reading it
 *
 * Every field, the title and description, a checklist tick, a sub-task, a
 * comment, an ask, a hand-off and following it are writes made as the
 * signed-in person (ADR-0024) — never hidden, and for a reader who cannot
 * make them, disabled with the one sentence that says why. The page's field
 * edits share one write and one refusal ([ItemEditsProvider]).
 *
 * # The page and the peek are one definition of what a task shows
 *
 * They differ in chrome and in nothing else. Written twice they would drift,
 * and the drift has a direction: the peek is the one somebody reads forty
 * times a day, so it would be the one that kept its fields while the page fell
 * behind. The peek heads itself with the task's identity (it has no page bar),
 * stacks the rail above the body in its one column, and leaves out what only
 * the page has room for: the cost and the record.
 *
 * # Where the rail cannot stand beside the column
 *
 * The page stacks, and a rail after the column put who holds a task and its
 * status below every comment. So the column leads with those fields under the
 * title ([ItemLead]), still the controls that change them, and the rest of the
 * rail folds into Details before the activity, so no fact depends on how long
 * the feed has grown. The peek keeps its own order: it already leads with the rail.
 *
 * # Opened by the person an ask names, without Worklet
 *
 * The engine answers `work_item` to a reader without Worklet while an open
 * ask on the task names them, so that they can answer it (and nothing else).
 * Every other read here (the project, the sub-tasks, the histories) is
 * Worklet's, so for such a reader none is asked: the task is drawn from its
 * own answer, its thread is the one that answer carried, and the ask in it is
 * answered on its row ([Activity]). The frame lets the task's address through
 * for exactly this reader (`App.tsx`'s `Screen`).
 */

import { useEffect, useId, useMemo, useRef, type ReactNode } from "react";
import {
  ButtonLink,
  Callout,
  Disclosure,
  EmptyState,
  InlineCode,
  Menu,
  Skeleton,
  Tabs,
  tabId,
  Tag,
  useMediaMatch,
} from "@crewlethq/ui";
import {
  ActivityGlyph,
  EllipsisGlyph,
  PackageGlyph,
  SquareKanbanGlyph,
} from "@crewlethq/icons/glyphs";
import { heldReason, heldSetting, itemHold } from "~/lib/heldConversation.ts";
import { ADVISOR_POLL_MS } from "~/lib/useAttention.ts";
import { href, useNavigator, useRoute } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { Coverage, FlowTag, type RowChrome } from "~/components/work.tsx";
import { badgedFlow } from "~/lib/flow.ts";
import { RestoreButton } from "~/components/writes.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useNarrowerThan } from "~/lib/useNarrowerThan.ts";
import { useCodeQuery } from "~/lib/useCodeQuery.ts";
import { useServicesAsk } from "~/lib/services.ts";
import { useTab } from "~/app/frame/tabs.ts";
import { ChangeList } from "~/routes/gitlet/ChangeList.tsx";
import { CODE_LOG_POLL_MS } from "~/routes/gitlet/logPoll.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useAgents, useOrg } from "~/lib/store-hooks.ts";
import {
  authorKinds,
  indexOrg,
  kindWithAuthors,
  statusOf,
  activityOf,
  seatResolvers,
} from "~/lib/seats.ts";
import type { OrgIndex } from "~/lib/seats.ts";
import type { AdvisorNotice } from "~/protocol/advisor.ts";
import { turnIdOf, watchHref } from "~/lib/turns.ts";
import { useNow } from "~/lib/clock.ts";
import {
  typeIcon,
  type LabelContext,
  detailItem,
  itemAddress,
  movedAddress,
  projectPath,
  WORKLET_ITEM_BACKEND,
  readsBlocked,
} from "~/lib/work.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { ObjectHeader } from "~/app/frame/ObjectHeader.tsx";
import { usePeekControls } from "~/app/frame/peekAddress.ts";
import { refToken } from "~/app/frame/objects.ts";
import { usePageLabels, usePageMenu } from "~/app/Shell.tsx";
import type { PageMenuEntry } from "~/app/header/PageHeader.tsx";
import { useFillScreen } from "~/app/fill.tsx";
import { PHONE_BREAKPOINT, TASK_RAIL_STACKS } from "~/app/layout.ts";
import { ListPosition } from "./ListPosition.tsx";
import { ItemEditNote, ItemEditsProvider } from "./item/edit.tsx";
import { Checklists, ItemDescription, ItemTitle, Subtasks } from "./item/Body.tsx";
import { Activity } from "./item/Activity.tsx";
import { ItemLead, ItemRail } from "./item/Rail.tsx";
import { taskEntries, taskTargetOf, useTaskActions, type TaskActions } from "./taskMenu.tsx";
import type {
  AgentRow,
  WorkItemsAnswer,
  WorkFlowState,
  WorkItemDetail,
  WorkProjectDetail,
  WorkSummary,
  WorkTombstone,
} from "~/protocol/index.ts";
import { ago } from "~/lib/ago.ts";
import { narrowTo, workTurnsOf } from "~/lib/seatturn.ts";

/** How often a task and its sub-tasks are asked again: nothing pushes either. */
const ITEM_POLL_MS = 15_000;
const SUBTASKS_POLL_MS = 60_000;

/** What a reader who cannot change the task is told, once. */
const READ_ONLY = "The fields, checklists and description are read-only here.";

/**
 * The flags a task wears above its title, and nothing else.
 *
 * ONLY WHAT IS EXCEPTIONAL — something else is holding this one up, the record
 * has been archived, it is in the trash. The status is a FIELD rather than a
 * flag, because every task has one and a badge every task wears says nothing.
 *
 * IT TAKES THE DETAIL RATHER THAN THE TASK, because `blocked` is DERIVED and
 * lives on the answer (see [WorkItemDetail.blocked]).
 *
 * `undefined` rather than an empty element, so an ordinary task draws no row.
 */
export function itemFlags(detail: WorkItemDetail, chrome: RowChrome = {}) {
  const item = detail.task;
  const blocked = readsBlocked({ ...item, blocked: detail.blocked });
  // WHY IT IS NOT MOVING (ADR-0162), less what the page says another way: the
  // live row says working, and the Blocked flag blocked.
  const flow = badgedFlow(detail.flow);
  const flowed = flow && !FLAG_FLOW_SKIP.includes(flow.state);
  // IN THE TRASH IS NOT A FLAG HERE: [RemovedNote] is its one mark, drawn
  // wherever these are, and a chip over it said the same thing twice.
  if (!blocked && !item.archived && !flowed) return undefined;
  return (
    <span className="row gap-1 task-flags">
      {blocked && (
        <Tag variant="danger" appearance="outline">
          Blocked
        </Tag>
      )}
      <FlowTag
        flow={detail.flow}
        skip={FLAG_FLOW_SKIP}
        assignee={item.assignee}
        chrome={chrome}
        stuckHours={chrome.stuckHours}
      />
      {item.archived && <Tag appearance="outline">Archived</Tag>}
    </span>
  );
}

/** The flow states the page draws other than as a flag. */
const FLAG_FLOW_SKIP: readonly WorkFlowState[] = ["working", "blocked"];

/**
 * The engine's hold on the item's conversation (ADR-0117), said where a reader
 * would expect the agent to be working on it, with what releases it.
 */
export function HeldNote({ hold }: { hold: AdvisorNotice }) {
  return (
    <Callout variant="info">
      <span>
        <strong>Held by the engine:</strong> {heldReason(hold)}. Writing on it, or changing the
        agent's {heldSetting(hold)}, releases it.
      </span>
    </Callout>
  );
}

/**
 * The removal, said where the reader is about to act on the task: who, when,
 * and whether it went with its container.
 */
/**
 * Why a task in the trash takes no change: the engine freezes a tombstoned
 * task (no comment, body, field or relation of it changes) until a restore.
 */
const RESTORE_FIRST = "Restore it to change it.";
export const IN_THE_TRASH = `It is in the trash. ${RESTORE_FIRST}`;

/**
 * The one mark of a task in the trash, said where the task is read: who put
 * it there, by name, when, and that it reads only until it is restored.
 *
 * BY NAME, as every other row on the page names its actor: the tombstone
 * records the seat's handle and its kind, which printed "jane-founder
 * (human)" beside a feed that says "Jane Founder".
 */
export function RemovedNote({
  tomb,
  now,
  seatName,
}: {
  tomb: WorkTombstone;
  now: number;
  seatName?: ((handle: string) => string) | undefined;
}) {
  const by = tomb.by ? (seatName?.(tomb.by) ?? tomb.by) : "";
  return (
    <Callout variant="warning">
      <span>
        <strong>In the trash.</strong>
        {` Moved to the trash${by ? ` by ${by}` : ""} ${ago(tomb.at, now, { clock: true })}`}
        {tomb.removed_with ? (
          <>
            {" "}
            along with <InlineCode>{tomb.removed_with}</InlineCode>
          </>
        ) : null}
        {`. ${RESTORE_FIRST}`}
      </span>
    </Callout>
  );
}

/**
 * The chart's names and kinds, the project's vocabulary — and the kinds this
 * item's OWN writers were recorded under: a task filed through an operator
 * token has a reporter the chart does not list, drawn with a person's circle
 * because its writes say so ([kindWithAuthors]).
 */
function useItemChrome(
  index: OrgIndex,
  detail: WorkItemDetail | null | undefined,
  project: WorkProjectDetail | null | undefined,
): RowChrome & LabelContext {
  const authors = useMemo(
    () => authorKinds([...(detail?.history ?? []), ...(detail?.comments ?? [])]),
    [detail?.history, detail?.comments],
  );
  return useMemo(() => {
    const chart = seatResolvers(index);
    return {
      ...chart,
      seatKind: kindWithAuthors(chart.seatKind, authors),
      types: project?.types,
      statuses: project?.statuses,
      tags: project?.tags,
      ...(project ? { stuckHours: project.stuck_after_hours } : {}),
    };
  }, [index, authors, project]);
}

/**
 * The seat running a turn on this task now: its assignee, where the engine
 * reads the task's flow `working` (ADR-0162) and the seat's own state is
 * `working` too. Whether the task is worked is the flow's to say, never a turn
 * matched by key; a seat on several turns at once is read through the one
 * charged to this task's id where one is (`narrowTo`), else its first.
 */
export function liveOn(
  rows: readonly AgentRow[],
  detail: Pick<WorkItemDetail, "flow"> & { task: { assignee?: string; id?: string } },
): AgentRow | null {
  const handle = detail.task.assignee;
  if (detail.flow?.state !== "working" || !handle) return null;
  const seat = rows.find((row) => row.handle === handle && row.activity === "working");
  if (!seat) return null;
  const here = workTurnsOf(seat).find((t) => detail.task.id && t.work_item?.id === detail.task.id);
  return (here && narrowTo(seat, here.turn_id)) ?? seat;
}

/**
 * One task's reads: the task, its project's vocabulary and its sub-tasks —
 * the last two Worklet's, asked only of a reader holding it (see the
 * file's doc).
 */
function useTask(id: string) {
  const { worklet } = useViewer();
  const state = useQuery("work_item", { id }, { enabled: id !== "", pollMs: ITEM_POLL_MS });
  const item = state.data?.task;
  // ENABLED ON THE ITEM, not just parameterised by it: `undefined` params are
  // an EMPTY question on the wire rather than a skipped one, and the engine
  // refuses a project with no key.
  const project = useQuery("work_project", item ? { key: item.project } : undefined, {
    enabled: Boolean(item) && worklet,
    pollMs: 300_000,
  });
  // A SUBTREE IS ITS OWN QUESTION, and the one read that can see a task's
  // children. Every status is wanted: a done sub-task is a sub-task.
  const children = useQuery(
    "work_items",
    item ? { container: `project:${item.project}`, parent: item.id, limit: 100 } : undefined,
    { enabled: Boolean(item) && worklet, pollMs: SUBTASKS_POLL_MS },
  );
  return { state, item, project, children, worklet };
}

/**
 * The task menu's entries for the task on screen: Move to project and Move to
 * trash while it is live, Restore and Delete permanently once it is in the
 * trash.
 *
 * WHETHER IT HAS SUBTASKS IS ALREADY READ HERE (its sub-tasks' own question),
 * so the removal asks about them without asking the engine again; until that
 * answer has come, the trash asks it itself.
 */
function taskMenuEntries(
  actions: TaskActions,
  detail: WorkItemDetail,
  children: WorkItemsAnswer | null | undefined,
) {
  const known = children
    ? { subtasks: (children.items?.length ?? 0) > 0 || (children.groups?.length ?? 0) > 0 }
    : undefined;
  const task = detail.task;
  return taskEntries(
    actions,
    [
      taskTargetOf({
        ...detailItem(detail),
        key: task.key,
        title: task.title,
        project: task.project,
        ...(task.parent ? { parent: task.parent } : {}),
      }),
    ],
    Boolean(detail.task.removed),
    known,
  );
}

// ---------------------------------------------------------------------------
// The page
// ---------------------------------------------------------------------------

/**
 * A task's two tabs: the task itself, and the changes proposed to carry it out
 * on Gitlet.
 */
export const TASK_TABS = ["task", "changes"] as const;
export type TaskTab = (typeof TASK_TABS)[number];

/**
 * A task's identity across trackers, as a change names the work item it
 * carries out (`<backend>:<id>`) and `code_changes?work=` is asked by: this
 * page is Worklet's, so its backend is the stored word Worklet's items carry
 * ([WORKLET_ITEM_BACKEND]).
 */
export function changeWorkRef(itemId: string): string {
  return `${WORKLET_ITEM_BACKEND}:${itemId}`;
}

/**
 * Whether a task has a change, and so a Changes tab: ONE ROW of every change
 * of the item, whatever its state — a listing that names a work item and no
 * state lists every one, the work item narrowing the engine's walk — asked
 * only where the company hosts code. The tab is drawn only once the engine
 * has found one — a strip whose second tab always said "nothing" would be a
 * strip on every task of a company that proposes its code changes elsewhere.
 *
 * ONE ROW KEPT, NOT READ: the engine's page is the rows it read, and it drops
 * a change of a repository the reader may not read — one deleted and not yet
 * purged among them — after it, so the newest change of the item can leave
 * the first page empty with `next` set while a readable one sits behind it.
 * So the probe follows `next` (`useCodeQuery`'s fill) until it keeps one, and
 * a reading that stops at its bound with `next` still set draws the tab as
 * well: there may be one, and the tab's own listing pages to it.
 *
 * ASKED ONLY OF A READER HOLDING GITLET (ADR-0110): a listing of changes is
 * the code log's question, refused to anybody else before anything is read,
 * so for them the task keeps its one tab, as it does wherever no change was
 * found. A lock would say there is a change behind it, which nobody asked.
 */
function useTaskHasChanges(itemId: string): boolean {
  const ask = useServicesAsk();
  const viewer = useViewer();
  const probe = useCodeQuery(
    "code_changes",
    { work: changeWorkRef(itemId), limit: 1 },
    { enabled: ask.code && viewer.gitlet && itemId !== "", pollMs: CODE_LOG_POLL_MS, fill: 1 },
  );
  return (probe.data?.changes?.length ?? 0) > 0 || Boolean(probe.data?.next);
}

/**
 * The rest of the rail where it has fallen into the column: folded, and read only
 * once opened, because nobody has asked for it yet and the feed comes after it.
 */
function TaskDetails({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Disclosure className="task-details" title="Details" headingLevel="none" flush lazy>
      <section aria-label={`Properties of ${label}`}>{children}</section>
    </Disclosure>
  );
}

export function WorkItem({ id }: { id: string }) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const agents = useAgents();
  const now = useNow();
  const { state, item, project, children, worklet } = useTask(id);
  // THE ENGINE'S HOLD ON ITS CONVERSATION, from the notices an administrator reads.
  const admin = useViewer().admin;
  const advisor = useQuery("advisor_notices", undefined, {
    pollMs: ADVISOR_POLL_MS,
    enabled: admin,
  });
  const held = item ? itemHold(admin ? advisor.data?.notices : undefined, item.id) : undefined;
  const chrome = useItemChrome(index, state.data, project.data);
  const { open: openPeek } = usePeekControls();
  const nav = useNavigator();
  // THE TASK AND ITS RAIL EACH SCROLL ON THEIR OWN, so the page takes the
  // window's height rather than growing — above a phone, where the two are one
  // column and the page scrolls as any other.
  const phone = useMediaMatch(`(width < ${PHONE_BREAKPOINT}px)`);
  useFillScreen(!phone);
  // THE PAGE'S OWN WIDTH, as the stylesheet's container query reads it: the
  // sidebar and a peek decide how much of the window the page has.
  const frame = useRef<HTMLDivElement>(null);
  const stacked = useNarrowerThan(frame, TASK_RAIL_STACKS + 1, Boolean(state.data && item));
  const live = state.data ? liveOn(agents, state.data) : null;
  const statusFor = useMemo(() => {
    const byHandle = new Map(agents.map((row) => [row.handle ?? "", row]));
    return (handle: string) => statusOf(activityOf(byHandle.get(handle)));
  }, [agents]);

  // THE TRAIL IS THE PAGE BAR'S, keyed on the key rather than the uuid the
  // address may carry, and the project's crumb is its name.
  const projectName = project.data?.name ?? "";
  usePageLabels(
    item ? { [id]: item.key, ...(projectName ? { [item.project]: projectName } : {}) } : {},
  );
  const liveTurn = turnIdOf(live);
  // THE CHANGES TAB, where the engine finds one: `?tab=changes`. Until it has
  // answered the strip holds the task alone, and an address naming the tab
  // lands on the task rather than on a tab that may not be there.
  const hasChanges = useTaskHasChanges(item?.id ?? "");
  const [tab, setTab] = useTab<TaskTab>("tab", hasChanges ? TASK_TABS : ["task"]);
  const panelId = useId();
  // THE TASK'S ADDRESS, which every write, peek and step on this page names
  // it by: its key, or its id where another task claimed that key first.
  const address = state.data ? itemAddress(detailItem(state.data)) : "";
  const railProps = state.data && { detail: state.data, chrome, project: project.data, now };
  // THE ADDRESS FOLLOWS THE TASK: opened by a key a move left it, or by its
  // id, the page stands at the address it answers to now, and the trail with
  // it. A replace, so Back does not return to the old name.
  const route = useRoute();
  const moved = state.data ? movedAddress(id, state.data) : null;
  useEffect(() => {
    if (moved) nav.replace(["worklet", moved], route.query);
  }, [moved, nav, route.query]);

  // "THIS TASK, ON ITS OWN BOARD", with the rail open: the project is a path
  // and the task is the frame's `peek=` token.
  const openOnBoard = () => {
    if (item && address) {
      nav.to(projectPath(item.project), { peek: refToken({ kind: "item", id: address }) });
    }
  };
  // MOVE AND THE TRASH, from the same menu: see `taskMenu.tsx`.
  const actions = useTaskActions();
  const more = item
    ? [
        {
          key: "board",
          label: "Open on the board",
          icon: <SquareKanbanGlyph size="sm" />,
          onSelect: openOnBoard,
        },
        { kind: "separator" as const, key: "before-trash" },
        ...taskMenuEntries(actions, state.data!, children.data),
      ]
    : [];
  // AND ON A PHONE IT IS IN THE BAR'S ONE "MORE", beside the star and the
  // link, rather than a second ellipsis next to the frame's.
  usePageMenu(more.filter((entry) => entry.kind !== "separator") as PageMenuEntry[]);

  return (
    <>
      <PageActions>
        {/* WHERE THIS TASK SITS IN THE LIST IT WAS OPENED FROM. */}
        {item && address && worklet && <ListPosition address={address} />}
        {/* WATCH LIVE ONLY WHILE A TURN IS RUNNING ON THIS TASK. */}
        {live && liveTurn && (
          <ButtonLink
            size="small"
            variant="secondary"
            leadingIcon={<ActivityGlyph size="sm" />}
            href={watchHref(liveTurn)}
          >
            Watch live
          </ButtonLink>
        )}
        {/* A task in the trash is offered the way back. */}
        {item?.removed && address && (
          <RestoreButton key={item.id} item={address} label={item.key} />
        )}
        {item && (
          <span className="page-action-folds">
            <Menu
              label={`More for ${item.key}`}
              icon={<EllipsisGlyph size="sm" />}
              align="end"
              items={more}
            />
          </span>
        )}
      </PageActions>
      {actions.dialog}

      {state.loading && !state.data && (
        <Skeleton variant="text" rows={8} label="Loading the task" />
      )}
      {/* A MISSING TASK IS AN EMPTY STATE WITH A WAY BACK, as a missing
          project and a missing artifact are, never a full-width grey line. */}
      {state.error === "not_found" ? (
        <EmptyState
          icon={<SquareKanbanGlyph size="xl" />}
          title={`No task called “${id}”`}
          description="It may have been removed, or the link names a key that never existed."
          action={
            <ButtonLink variant="secondary" href={href(["worklet", "tasks"])}>
              Back to Tasks
            </ButtonLink>
          }
        />
      ) : null}
      <QueryState
        error={state.error === "not_found" ? null : state.error}
        refusal={state.refusal}
        loading={state.loading}
      >
        {state.data && item && (
          <ItemEditsProvider
            item={address}
            label={item.key}
            version={item.version}
            seatName={chrome.seatName}
            held={item.removed ? IN_THE_TRASH : ""}
          >
            <div className="task-frame" ref={frame}>
              <div className="task-main">
                <div className="task-col">
                  {hasChanges && (
                    <Tabs
                      variant="underline"
                      ariaLabel={`${item.key}'s sections`}
                      value={tab}
                      onValueChange={(next) => setTab(next as TaskTab)}
                      panelId={panelId}
                      items={[
                        { value: "task", label: "Task" },
                        { value: "changes", label: "Changes" },
                      ]}
                    />
                  )}
                  {tab === "changes" ? (
                    <div
                      className="tabpanel"
                      role="tabpanel"
                      id={panelId}
                      aria-labelledby={tabId(panelId, tab)}
                      tabIndex={0}
                    >
                      {/* EVERY CHANGE OF THE ITEM, whatever its state: a task
                          is carried out by what merged as much as by what is
                          still open. */}
                      <ChangeList
                        params={{ work: changeWorkRef(item.id) }}
                        omit={["work"]}
                        empty={{
                          title: "No changes",
                          hint: "A change that names this task as its work item is listed here.",
                        }}
                      />
                      {stacked && railProps && (
                        <TaskDetails label={item.key}>
                          <ItemRail {...railProps} />
                        </TaskDetails>
                      )}
                    </div>
                  ) : (
                    <>
                      {itemFlags(state.data, chrome)}
                      {item.removed && (
                        <RemovedNote tomb={item.removed} now={now} seatName={chrome.seatName} />
                      )}
                      {held && <HeldNote hold={held} />}
                      <Coverage answer={state.data} />
                      <ItemEditNote readOnly={READ_ONLY} />
                      <ItemTitle item={item} />
                      {stacked && railProps && <ItemLead {...railProps} />}
                      <ItemDescription item={item} />
                      <Checklists item={item} chrome={chrome} />
                      {worklet && (
                        <Subtasks
                          rows={children.data?.items ?? []}
                          error={children.error}
                          refusal={children.refusal}
                          chrome={chrome}
                          parent={item.removed ? undefined : item}
                          statusOf={statusFor}
                          peek={(row: WorkSummary) =>
                            openPeek({ kind: "item", id: itemAddress(row) })
                          }
                        />
                      )}
                      {stacked && railProps && (
                        <TaskDetails label={item.key}>
                          <ItemRail {...railProps} ledAbove />
                        </TaskDetails>
                      )}
                      <Activity
                        item={item}
                        address={address}
                        chrome={chrome}
                        index={index}
                        now={now}
                        live={live}
                        {...(state.data.flow_history
                          ? { flowHistory: state.data.flow_history }
                          : {})}
                        {...(state.data.comments ? { thread: state.data.comments } : {})}
                      />
                    </>
                  )}
                </div>
              </div>
              {!stacked && railProps && (
                <aside className="task-rail" aria-label={`Properties of ${item.key}`}>
                  <ItemRail {...railProps} />
                </aside>
              )}
            </div>
          </ItemEditsProvider>
        )}
      </QueryState>
    </>
  );
}

// ---------------------------------------------------------------------------
// The peek
// ---------------------------------------------------------------------------

/**
 * The same task, beside the list it was opened from.
 *
 * IT KEEPS THE READER WHERE THEY ARE — a board is scanned, and sending somebody
 * to a page and back to read one description is the navigation every tracker
 * learned not to make. The chrome (the panel, its grip, the way out to the page
 * and the close control) is the frame's, `app/frame/PeekHost.tsx`.
 *
 * IT RESOLVES ITS OWN PEOPLE: the frame mounts it from a `peek=` token knowing
 * nothing about an org chart, and the chart is a store read.
 */
export function ItemPeek({ itemKey }: { itemKey: string }) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const agents = useAgents();
  const now = useNow();
  const { state, item, project, children, worklet } = useTask(itemKey);
  const chrome = useItemChrome(index, state.data, project.data);
  const live = state.data ? liveOn(agents, state.data) : null;
  // THE ADDRESS ITS WRITES NAME, as the page's — see [WorkItem].
  const address = state.data ? itemAddress(detailItem(state.data)) : "";
  // THE TASK'S MENU IS OFFERED HERE TOO, in the header: a calendar's chip and
  // a timeline's bar open this rail, and it is where a reader decides.
  const actions = useTaskActions();

  return (
    <>
      {state.loading && !state.data && (
        <Skeleton variant="text" rows={6} label="Loading the task" />
      )}
      <QueryState error={state.error} refusal={state.refusal} loading={state.loading}>
        {state.data &&
          (item ? (
            <ItemEditsProvider
              item={address}
              label={item.key}
              version={item.version}
              seatName={chrome.seatName}
              held={item.removed ? IN_THE_TRASH : ""}
            >
              {/* IDENTITY AND STATE MARKS ONLY: the rail below is in the SAME
                  column and states every field once. */}
              <ObjectHeader
                size="peek"
                kind="Task"
                icon={typeIcon(item.type)}
                identifier={item.key}
                title={item.title}
                status={itemFlags(state.data, chrome)}
                actions={
                  <Menu
                    label={`More for ${item.key}`}
                    icon={<EllipsisGlyph size="sm" />}
                    triggerVariant="ghost"
                    align="end"
                    items={taskMenuEntries(actions, state.data, children.data)}
                  />
                }
              />
              {actions.dialog}
              <div className="col gap-3 task-peek">
                {item.removed && (
                  <RemovedNote tomb={item.removed} now={now} seatName={chrome.seatName} />
                )}
                <Coverage answer={state.data} />
                <ItemEditNote readOnly={READ_ONLY} />
                <ItemRail
                  detail={state.data}
                  chrome={chrome}
                  project={project.data}
                  now={now}
                  compact
                />
                <ItemDescription item={item} flush />
                <Checklists item={item} chrome={chrome} />
                {/* A CHILD NAVIGATES FROM THE PEEK rather than replacing its
                    parent in it: `[` and `]` step the list the peek was
                    opened from, which this task is in and its child is not. */}
                {worklet && (
                  <Subtasks
                    rows={children.data?.items ?? []}
                    error={children.error}
                    refusal={children.refusal}
                    chrome={chrome}
                  />
                )}
                <Activity
                  item={item}
                  address={address}
                  chrome={chrome}
                  index={index}
                  now={now}
                  live={live}
                  param="peek_activity"
                  {...(state.data.flow_history ? { flowHistory: state.data.flow_history } : {})}
                  {...(state.data.comments ? { thread: state.data.comments } : {})}
                />
              </div>
            </ItemEditsProvider>
          ) : (
            // AN ANSWER CARRYING NO TASK is what a newer build can send (this
            // one answers not_found); the honest reply names the address.
            <EmptyState
              size="compact"
              icon={<PackageGlyph size="xl" />}
              title={`Nothing answers to “${itemKey}”`}
              description="It may have been removed."
            />
          ))}
      </QueryState>
    </>
  );
}
