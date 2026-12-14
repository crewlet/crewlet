/**
 * The changes a screen offers today, each as one control. The answers a
 * decision row offers in place, Home's among them, are `answers.tsx`'s.
 *
 * Every one of them is a [WriteButton] over `useAct` — drawn for every reader,
 * disabled with the reason where this browser cannot act, and confirmed by
 * the engine before anything on screen moves (`lib/useAct.ts`). They live
 * together because each is offered by more than one screen (a task is
 * restored from its page and from the trash grid; a view is pinned from its
 * page and, soon, from the strip), and a control written twice is two
 * readings of one argument list.
 *
 * `app/writeGate.test.tsx` renders every control here for an anonymous, an
 * unbound and a bound reader, and fails for a module that makes a change
 * without being one of them.
 */

import { useMemo, useState } from "react";
import {
  Button,
  Callout,
  Checkbox,
  Combobox,
  Composer,
  FormField,
  Input,
  Select,
  Switch,
  type ComboboxOption,
  type SelectOption,
} from "@crewlethq/ui";
import { Modal } from "./Modal.tsx";
import {
  UndoGlyph,
  PinGlyph,
  MessageSquareGlyph,
  PencilGlyph,
  PlusGlyph,
  SearchGlyph,
  CompassGlyph,
  TrashGlyph,
} from "@crewlethq/icons/glyphs";
import { RefusalNote, WriteButton, pressable } from "./WriteButton.tsx";
import { QueryState } from "./common.tsx";
import { useAct } from "~/lib/useAct.ts";
import { projectEditHold } from "~/lib/useWriteAccess.ts";
import { useSeatMessage } from "~/lib/seatMessage.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useSearchQuery } from "~/lib/useSearchQuery.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { useViewer } from "~/lib/viewer.ts";
import { handleLabel, indexOrg, nameOfIn } from "~/lib/seats.ts";
import { itemAddress, targetLabel } from "~/lib/work.ts";
import { useOpenNewTask } from "~/app/newTask.ts";
import { STEER_NOTE_MAX_RUNES } from "~/contract/steer.ts";
import { steerReadsSentence } from "~/lib/steer.ts";
import {
  STUCK_AFTER_HOURS_DEFAULT,
  STUCK_AFTER_HOURS_MAX,
  STUCK_AFTER_HOURS_MIN,
  VIEW_NAME_MAX_BYTES,
} from "~/contract/work.ts";
import { plural, possessive, textBudget } from "~/lib/format.ts";
import { ChoiceFace } from "~/ui/SeatAvatar.tsx";
import type { ActResult } from "~/protocol/index.ts";
import { useServicesRun } from "~/lib/services.ts";
import { useDictation } from "~/lib/dictation/source.ts";

/**
 * One item's move to a seat, through the work item's own write, as a Reassign
 * makes it (`AssignButton` in `answers.tsx`): at the version the caller read
 * (`if_match`), with the line its new holder is woken with.
 */
export type MoveWork = (
  move: { item: string; version: number; reason: string },
  assignee: string,
) => Promise<ActResult | null>;

/**
 * Confirm work the Advisor moves: the press hands `onConfirm` the move it
 * makes, and the caller moves each item with it, re-checking between them, so
 * one press moves the work the person was shown and nothing else. Gated as
 * every write is: a reader who cannot reassign is told why, and nothing moves.
 */
export function MoveWorkConfirm({
  label,
  blocked,
  onConfirm,
}: {
  label: string;
  /** Why the press is held now (a move in flight), or undefined. */
  blocked?: string | undefined;
  onConfirm: (move: MoveWork) => void;
}) {
  const write = useAct("update_work_item");
  return (
    <WriteButton
      write={write}
      size="small"
      variant="primary"
      showRefusal={false}
      blocked={blocked}
      onPress={() =>
        onConfirm((m, assignee) =>
          write.run(
            { item: m.item, assignee, if_match: m.version, reason: m.reason },
            { done: `Moved ${m.item}` },
          ),
        )
      }
    >
      {label}
    </WriteButton>
  );
}

/**
 * Bring a task back from the trash, at any age.
 *
 * NAMED FOR ITS TASK ("Restore ENG-42") while it reads "Restore": the trash
 * grid draws one per row, and a screen reader listing a page's buttons would
 * otherwise announce a column of identical controls with nothing to tell
 * which task each brings back. The visible word leads the name, so a person
 * speaking "Restore" to voice control still reaches it.
 */
export function RestoreButton({
  item,
  label,
}: {
  /**
   * The task's address ([itemAddress]): restored by its key, a duplicate in
   * the trash beside the task that claimed its key would bring back the
   * claimant — or be refused because the claimant was never removed.
   */
  item: string;
  /** What the control and its toast call the task — its key — where `item` is its id. */
  label?: string;
}) {
  const write = useAct("restore_work_item");
  const named = label || item;
  return (
    <WriteButton
      write={write}
      size="small"
      variant="ghost"
      leadingIcon={<UndoGlyph />}
      aria-label={`Restore ${named}`}
      onPress={() => void write.run({ item }, { done: `Restored ${named}` })}
    >
      Restore
    </WriteButton>
  );
}

/**
 * Stop a watch the engine runs for a task: it ends, and the wait it set comes
 * off the task. The task's assignee, its project's lead or an admin may, as the
 * engine decides on the task it reads.
 */
export function StopWatchButton({
  item,
  watch,
  label,
}: {
  /** The task's address ([itemAddress]), for [RestoreButton]'s reason. */
  item: string;
  /** The watch's id. */
  watch: string;
  /** What the control and its toast call the watch: its words. */
  label: string;
}) {
  const write = useAct("watch_work_item");
  return (
    <WriteButton
      write={write}
      size="small"
      variant="ghost"
      flush
      aria-label={`Stop ${label}`}
      onPress={() => void write.run({ item, stop: watch }, { done: `Stopped ${label}` })}
    >
      Stop
    </WriteButton>
  );
}

/**
 * Pin a saved view to your own strip, or take it off. A pin is per person:
 * it moves nobody else's sidebar.
 */
export function PinButton({ view, name, pinned }: { view: string; name: string; pinned: boolean }) {
  const write = useAct("set_pins");
  return (
    <WriteButton
      write={write}
      size="small"
      variant="secondary"
      leadingIcon={<PinGlyph />}
      pressed={pinned}
      onPress={() =>
        void write.run(
          { views: pinned ? { remove: [view] } : { add: [view] } },
          { done: pinned ? `Unpinned ${name}` : `Pinned ${name}` },
        )
      }
    >
      {pinned ? "Unpin" : "Pin"}
    </WriteButton>
  );
}

/**
 * "Edit project": a project's own policy, the facets a person sets in one
 * press: its target date, who unassigned work lands on, and whether it takes
 * new work at all. Its labels and its fields are edited where About lists
 * them (`routes/worklet/ProjectSettings.tsx`), since each is a list rather
 * than a value.
 *
 * A COMPANY WRITE (`contract/actions.ts` scope `company`): a project's
 * settings are what every seat's tracker reads, so it is offered on the
 * project's own page and nowhere else. WHO MAY is the engine's rule, read here
 * before anything is filled ([projectEditHold]): the project's lead or an
 * admin, and for archiving a person, not an agent. Anybody else sees the
 * control held with that sentence rather than a dialog whose Save is refused;
 * a refusal that still comes back is said in the engine's words.
 *
 * ONLY WHAT MOVED IS SENT, because each facet is decided on its own: a lead
 * who changed the date is not asked about the archive, and an empty date
 * CLEARS the target, which the tool reads as `null`. The button is blocked
 * while nothing differs from what is set, so a press always changes something.
 *
 * ARCHIVING IS ITS OWN STEP INSIDE THE DIALOG: the switch alone changes
 * nothing, and while it is on the Save button says "Archive project" under a
 * callout that says what that does, so the press that takes a project out of
 * circulation is one somebody read.
 *
 * THE PROJECT IS CALLED BY ITS NAME, in the dialog's title and in the toast
 * that confirms it — the key is what a person types, the name is what the
 * page they pressed this on is headed with — and the day is written the way
 * the Target fact on that page writes it ([targetLabel]), not as the wire's
 * `2026-10-30`.
 */
export function EditProjectButton({
  project,
  name,
  target,
  assignee,
  archived,
  stuck,
  lead,
  open: held,
  onOpenChange,
}: {
  project: string;
  /** The project's name, as its page is headed; the key when it has none. */
  name?: string;
  target?: string;
  /** The project's stuck window in hours, where its lead set one (ADR-0162). */
  stuck?: number | undefined;
  /** Who unassigned work lands on now, a seat's handle, or "" for triage. */
  assignee?: string;
  archived?: boolean;
  /** Who leads the project (its record's `lead.handle`), who may edit it beside an admin. */
  lead?: string | undefined;
  /**
   * Whether the dialog is open, for a page that also opens it from somewhere
   * other than this button — the page bar's "More" on a phone, where the
   * button itself is folded away. Left out, the button holds it.
   */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
}) {
  const write = useAct("write_project");
  const ruled = projectEditHold(useViewer(), lead);
  const [own, setOwn] = useState(false);
  const open = held ?? own;
  const setOpen = (next: boolean) => {
    setOwn(next);
    onOpenChange?.(next);
  };
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="secondary"
        leadingIcon={<PencilGlyph />}
        showRefusal={false}
        blocked={ruled}
        onPress={() => setOpen(true)}
      >
        Edit project
      </WriteButton>
      {open && (
        <EditProjectDialog
          project={project}
          name={name || project}
          now={{
            target: target ?? "",
            assignee: assignee ?? "",
            archived: archived ?? false,
            stuck: stuck ? String(stuck) : "",
          }}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

/** A project's policy as the dialog edits it. */
export interface ProjectPolicy {
  target: string;
  assignee: string;
  archived: boolean;
  /** The stuck window's hours as typed, "" for the default. */
  stuck: string;
}

/** Why a typed stuck window is refused, or undefined for one the engine takes. */
function stuckRefusal(text: string): string | undefined {
  if (text === "") return undefined;
  const hours = Number(text);
  return Number.isInteger(hours) && hours >= STUCK_AFTER_HOURS_MIN && hours <= STUCK_AFTER_HOURS_MAX
    ? undefined
    : `A whole number of hours from ${STUCK_AFTER_HOURS_MIN} to ${STUCK_AFTER_HOURS_MAX}.`;
}

/**
 * The `write_project` arguments for what moved between `was` and `now`, or
 * null when nothing did.
 */
function policyArgs(
  project: string,
  was: ProjectPolicy,
  now: ProjectPolicy,
): Record<string, unknown> | null {
  const args: Record<string, unknown> = {};
  if (now.target !== was.target) args.target_date = now.target || null;
  if (now.assignee !== was.assignee) args.default_assignee = now.assignee;
  if (now.archived !== was.archived) args.archived = now.archived;
  if (now.stuck !== was.stuck) args.stuck_after_hours = now.stuck ? Number(now.stuck) : null;
  return Object.keys(args).length === 0 ? null : { project, ...args };
}

/** The toast for a policy write: the one change in its own words, else a summary. */
function policyDone(name: string, was: ProjectPolicy, now: ProjectPolicy, seat: string): string {
  const moved = [
    now.target !== was.target,
    now.assignee !== was.assignee,
    now.archived !== was.archived,
    now.stuck !== was.stuck,
  ].filter(Boolean).length;
  if (moved > 1) return `Saved ${possessive(name)} settings`;
  if (now.stuck !== was.stuck) {
    return now.stuck
      ? `Items in ${name} now read stuck after ${plural(Number(now.stuck), "hour")}`
      : `Items in ${name} now read stuck after the default ${plural(STUCK_AFTER_HOURS_DEFAULT, "hour")}`;
  }
  if (now.archived !== was.archived) return `${now.archived ? "Archived" : "Unarchived"} ${name}`;
  if (now.assignee !== was.assignee) {
    return now.assignee
      ? `New work in ${name} now lands on ${seat}`
      : `New work in ${name} now goes to triage`;
  }
  return now.target
    ? `Set ${possessive(name)} target to ${targetLabel(now.target)}`
    : `Cleared ${possessive(name)} target date`;
}

function EditProjectDialog({
  project,
  name,
  now: was,
  write,
  onClose,
}: {
  project: string;
  name: string;
  now: ProjectPolicy;
  write: ReturnType<typeof useAct<"write_project">>;
  onClose: () => void;
}) {
  const org = useOrg();
  const seats = useMemo(() => indexOrg(org).seats, [org]);
  const [policy, setPolicy] = useState<ProjectPolicy>(was);
  const args = policyArgs(project, was, policy);
  const stuckWrong = stuckRefusal(policy.stuck);
  const blocked = stuckWrong ?? (args ? undefined : "Change something first.");
  const seatName = (handle: string) => seats.find((s) => s.handle === handle)?.name ?? handle;
  const archiving = policy.archived && !was.archived;
  const submit = async () => {
    // THE BUTTON'S OWN GATE: the dialog is a form whose date field submits
    // it on Enter, and a second Enter while the first answer was out wrote
    // the same change again.
    if (!args || !pressable(write, blocked)) return;
    const result = await write.run(args, {
      done: policyDone(name, was, policy, seatName(policy.assignee)),
    });
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  // THE SEAT HELD NOW STAYS A CHOICE even where the chart no longer has it,
  // under its handle, so opening the dialog never reads as a change of it.
  const assigneeOptions: SelectOption[] = [
    { value: "", label: "Nobody: the lead triages it", leading: <ChoiceFace seat={null} /> },
    ...(was.assignee && !seats.some((s) => s.handle === was.assignee)
      ? [{ value: was.assignee, label: handleLabel(was.assignee) }]
      : []),
    ...seats.map((s) => ({
      value: s.handle,
      label: s.name,
      leading: <ChoiceFace seat={s} />,
      hint: `${handleLabel(s.handle)} · ${s.kind === "human" ? "person" : "agent"}`,
    })),
  ];
  return (
    <Modal
      open
      size="sm"
      title={`Edit ${name}`}
      subtitle={name === project ? undefined : project}
      icon={<PencilGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      dismissable={!write.busy}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant={archiving ? "danger" : "primary"}
            showRefusal={false}
            onPress={() => void submit()}
            blocked={blocked}
          >
            {archiving ? "Archive project" : "Save"}
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <FormField
          label="Target date"
          optional
          htmlFor="project-target"
          helper="Company time zone. Leave empty to clear."
        >
          <div className="row gap-2">
            <Input
              id="project-target"
              type="date"
              value={policy.target}
              onChange={(event) => setPolicy((p) => ({ ...p, target: event.target.value }))}
            />
            {policy.target && (
              <Button
                size="small"
                variant="ghost"
                // WHAT IT CLEARS, for a reader who reaches it by name.
                aria-label="Clear target date"
                onClick={() => setPolicy((p) => ({ ...p, target: "" }))}
              >
                Clear
              </Button>
            )}
          </div>
        </FormField>
        <FormField
          label="Default assignee"
          htmlFor="project-assignee"
          helper="Who a task filed here with nobody named lands on."
        >
          <Select
            id="project-assignee"
            ariaLabel="Default assignee"
            searchable
            searchPlaceholder="Find a seat"
            value={policy.assignee}
            options={assigneeOptions}
            onChange={(next) => setPolicy((p) => ({ ...p, assignee: String(next) }))}
          />
        </FormField>
        <FormField
          label="Stuck after"
          optional
          htmlFor="project-stuck"
          helper={
            stuckWrong ??
            `Hours an item in progress may go unchanged before it reads stuck. Leave empty for the default of ${STUCK_AFTER_HOURS_DEFAULT}.`
          }
        >
          <Input
            id="project-stuck"
            type="number"
            inputMode="numeric"
            min={STUCK_AFTER_HOURS_MIN}
            max={STUCK_AFTER_HOURS_MAX}
            placeholder={String(STUCK_AFTER_HOURS_DEFAULT)}
            value={policy.stuck}
            onChange={(event) => setPolicy((p) => ({ ...p, stuck: event.target.value.trim() }))}
          />
        </FormField>
        <Switch
          label="Archived"
          description="An archived project takes no new work. Its tasks stay as they are."
          checked={policy.archived}
          onCheckedChange={(archived) => setPolicy((p) => ({ ...p, archived }))}
        />
        {archiving && (
          <Callout variant="warning">
            Nobody can file new work in {name} once it is archived, and it leaves the active
            projects list. Unarchive it here to take work again.
          </Callout>
        )}
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}

/**
 * "+ View": the query on screen, saved under a name on the container it is
 * about.
 *
 * WHAT IS SAVED IS THE QUESTION, in the grammar's own keys — the filters, the
 * scope, the grouping and the order — and the SHAPE as the view's type, so
 * the saved view opens drawn the way it was saved. Paging and a shape's own
 * window are not saved (the caller strips them): a view that carried the
 * calendar's month would open on that month for ever.
 *
 * SHARED unless the person keeps it to themselves, which makes it theirs alone
 * (`personal`): a shared view is in everybody's strip, and saving somebody's
 * private query into it is a change to their screen too. WHOSE it is then is
 * the engine's answer and never an argument — the caller's own record, the
 * one their pins are kept under — so the dialog sends a flag rather than a
 * name somebody could fill with another person's.
 *
 * On `applied` it hands the new view's id back, so the screen opens it.
 */
export function SaveViewButton({
  container,
  type,
  params,
  onSaved,
}: {
  /** `workspace` or `project:<KEY>`. */
  container: string;
  /** The shape the view opens as. */
  type: string;
  /** The query, as the grammar spells it. */
  params: Record<string, string>;
  /** The saved view's id, once the engine has it. */
  onSaved?: (id: string) => void;
}) {
  const write = useAct("save_work_view");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="ghost"
        leadingIcon={<PlusGlyph />}
        showRefusal={false}
        onPress={() => setOpen(true)}
      >
        View
      </WriteButton>
      {open && (
        <SaveViewDialog
          container={container}
          type={type}
          params={params}
          write={write}
          onClose={(id) => {
            write.dismiss();
            setOpen(false);
            if (id) onSaved?.(id);
          }}
        />
      )}
    </>
  );
}

/**
 * A saved view's name and who sees it, changed on its own page.
 *
 * THE SAME WRITE AS SAVING ONE, naming the view it replaces (`id`) and sending
 * the rest of it as it stands, so a rename changes the name and nothing the
 * view asks. Whether the reader may is the engine's (a protected personal
 * view is its owner's alone), said in its own words. Taking the view away is
 * [DeleteViewButton]'s.
 */
export function EditViewButton({
  view,
}: {
  /** The view as the inventory answered it, its container spelled as the tool takes it. */
  view: {
    id: string;
    name: string;
    container: string;
    type: string;
    params: Record<string, string>;
    personal: boolean;
  };
}) {
  const write = useAct("save_work_view");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="secondary"
        leadingIcon={<PencilGlyph />}
        showRefusal={false}
        onPress={() => setOpen(true)}
      >
        Edit view
      </WriteButton>
      {open && (
        <SaveViewDialog
          container={view.container}
          type={view.type}
          params={view.params}
          editing={view}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

/** A saved view as its delete names it: by id to the engine, by name to the reader. */
export interface DeletableView {
  id: string;
  name: string;
  /** A personal view: only its owner's strip and pins lose it. */
  personal: boolean;
}

/**
 * Delete on a saved view's own page, and on its row in the Saved views list,
 * asked first ([DeleteViewDialog]).
 *
 * DRAWN FOR EVERY READER, held with the engine's reason where the reader may
 * not delete it, as every write control is. Whether they may is the engine's:
 * the view's own owner and container decide it, as they decide a save that
 * would replace it. `compact` is the row's: the glyph alone, named for the
 * view it deletes, since a list of rows each saying "Delete view" names none.
 */
export function DeleteViewButton({
  view,
  onDeleted,
  compact = false,
}: {
  view: DeletableView;
  /** Told once the engine has the delete, so the page leaves the view. */
  onDeleted: () => void;
  compact?: boolean;
}) {
  const write = useAct("delete_work_view");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant={compact ? "ghost" : "secondary"}
        leadingIcon={<TrashGlyph />}
        showRefusal={false}
        onPress={() => setOpen(true)}
        {...(compact ? { "aria-label": `Delete the view “${view.name}”` } : {})}
      >
        {compact ? null : "Delete view"}
      </WriteButton>
      {open && (
        <DeleteViewDialog
          view={view}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
          onDeleted={onDeleted}
        />
      )}
    </>
  );
}

/**
 * Deleting a saved view, said before it is done.
 *
 * CONFIRMED, NOT OPTIMISTIC: the view stays on screen until the engine has the
 * delete, and the dialog says what goes with it (every strip and pin it is
 * in, or the reader's own for a personal view), that the work it shows is not
 * touched, and that nothing brings the view back. A refusal stays in the
 * dialog, in the engine's words.
 */
function DeleteViewDialog({
  view,
  write,
  onClose,
  onDeleted,
}: {
  view: DeletableView;
  write: ReturnType<typeof useAct<"delete_work_view">>;
  onClose: () => void;
  onDeleted: () => void;
}) {
  const submit = async () => {
    if (!pressable(write, undefined)) return;
    const result = await write.run({ id: view.id }, { done: `Deleted the view ${view.name}` });
    if (result && (result.kind === "applied" || result.kind === "pending")) {
      onClose();
      onDeleted();
    }
  };
  return (
    <Modal
      open
      size="sm"
      title={`Delete the view “${view.name}”?`}
      icon={<TrashGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="danger"
            showRefusal={false}
            onPress={() => void submit()}
          >
            Delete view
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <p>
          {view.personal
            ? "It leaves your strip, your pins and the Saved views list."
            : "It leaves the strip, the pins and the Saved views list of everyone who sees it."}{" "}
          The work it shows is not touched. Nothing brings the view back.
        </p>
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}

function SaveViewDialog({
  container,
  type,
  params,
  editing,
  write,
  onClose,
}: {
  container: string;
  type: string;
  params: Record<string, string>;
  /** The view this replaces, for an edit; absent for a new one. */
  editing?: { id: string; name: string; personal: boolean };
  write: ReturnType<typeof useAct<"save_work_view">>;
  onClose: (id?: string) => void;
}) {
  const [name, setName] = useState(editing?.name ?? "");
  const [mine, setMine] = useState(editing?.personal ?? false);
  const budget = textBudget(name, VIEW_NAME_MAX_BYTES, "a view's name");
  const blocked = !name.trim()
    ? "Give the view a name first."
    : budget.over
      ? `Shorten the name: it is ${budget.overBy}.`
      : undefined;
  const submit = async () => {
    // THE BUTTON'S OWN GATE, because the dialog is a form its one field
    // submits on Enter: a second Enter saved a second view.
    if (!pressable(write, blocked)) return;
    const title = name.trim();
    const result = await write.run(
      {
        ...(editing ? { id: editing.id } : {}),
        container,
        name: title,
        type,
        params,
        ...(mine ? { personal: true } : {}),
      },
      { done: editing ? `Saved ${title}` : `Saved the view ${title}` },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) {
      const id = (result.receipt as { id?: unknown } | null)?.id;
      onClose(typeof id === "string" ? id : undefined);
    }
  };
  return (
    <Modal
      open
      size="sm"
      title={editing ? "Edit view" : "Save this view"}
      icon={editing ? <PencilGlyph /> : <PinGlyph />}
      onClose={() => onClose()}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button variant="secondary" onClick={() => onClose()} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="primary"
            showRefusal={false}
            onPress={() => void submit()}
            blocked={blocked}
          >
            {editing ? "Save changes" : "Save view"}
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <FormField
          label="Name"
          htmlFor="save-view-name"
          helper={
            budget.over
              ? undefined
              : (budget.line ?? "The tab's label, in the strip above the work.")
          }
          error={budget.over ? budget.line : undefined}
        >
          <Input
            id="save-view-name"
            value={name}
            error={budget.over}
            onChange={(event) => setName(event.target.value)}
            autoFocus
          />
        </FormField>
        <Checkbox
          checked={mine}
          onChange={(event) => setMine(event.target.checked)}
          label="Only for me"
          description="Otherwise everyone sees it."
        />
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}

// ---------------------------------------------------------------------------
// A seat's own controls: message it, give it work, pause it
// ---------------------------------------------------------------------------

/**
 * Message a seat (`lib/seatMessage.ts`): a direct conversation where one can
 * be, an ask elsewhere, held with the press's own reason either way.
 */
export function MessageSeatButton({
  handle,
  variant = "secondary",
}: {
  handle: string;
  variant?: "primary" | "secondary";
}) {
  const direct = useAct("open_dm");
  const ask = useAct("create_work_item");
  const message = useSeatMessage(handle);
  if (message === null) return null;
  return (
    <WriteButton
      write={message.kind === "direct" ? direct : ask}
      size="small"
      variant={variant}
      leadingIcon={<MessageSquareGlyph size="sm" />}
      showRefusal={false}
      // THE ACT'S OWN REASON IS THE BUTTON'S where it cannot act at all, and
      // the hold above is that same reason then, so this is only ever the
      // own-seat or no-seat hold, which ranks after everything else.
      blocked={message.held || undefined}
      onPress={message.open}
    >
      Message
    </WriteButton>
  );
}

/** How many tasks the assign dialog lists for a term: a screenful. */
const ASSIGN_MATCHES = 8;

/** How many matches the assign dialog ASKS for, of which it lists
 *  [ASSIGN_MATCHES]: the engine's own default search page (`queries.
 *  DefaultSearchLimit`, 25). Wider than the list because the list puts the
 *  tasks that can be handed over FIRST — asked for eight, a term like "retry"
 *  came back with seven the seat already held, and the one task that could
 *  move was the only choice while others sat just past the page. */
const ASSIGN_SEARCH = 25;

/**
 * The assign dialog's matches in the order it lists them: the tasks this seat
 * does NOT hold first, in the search's own order, then the seat's own, drawn
 * but DISABLED and saying so — seen, so "why is ENG-26 not here" has an
 * answer, and never chosen, since the only thing choosing one did was say it
 * was already theirs. Capped at [ASSIGN_MATCHES].
 *
 * WHOSE A HIT IS, here, is the tracker's row as of the SEARCH — the engine
 * reads each ranked hit's assignee from the replicated rows the task's own
 * read comes from, so it is current when the list is drawn and stale only by
 * how long the list has been open. That is why the dialog still decides on
 * the task's READ once one is chosen; a task handed away from the seat after
 * the list was drawn becomes choosable when the term is next searched.
 */
function assignOptions(
  hits: readonly {
    id: string;
    key: string;
    key_collision?: boolean;
    title: string;
    assignee?: string;
  }[],
  handle: string,
  nameOf: (handle: string) => string,
): ComboboxOption[] {
  const movable = hits.filter((h) => (h.assignee ?? "") !== handle);
  const theirs = hits.filter((h) => (h.assignee ?? "") === handle);
  return [...movable, ...theirs].slice(0, ASSIGN_MATCHES).map((hit) => {
    const own = (hit.assignee ?? "") === handle;
    return {
      // THE ID IS THE VALUE, the key the label: a key two tasks hold is one
      // value for two options, and the one that did not claim it is reached
      // by its id alone (`itemAddress`).
      value: hit.id,
      label: `${hit.key} · ${hit.title}`,
      hint: own ? "already theirs" : hit.assignee ? `with ${nameOf(hit.assignee)}` : "unassigned",
      ...(own ? { disabled: true } : {}),
    };
  });
}

/** The shortest term the assign dialog searches on, as the palette's tasks do. */
const ASSIGN_MIN_TERM = 2;

/**
 * Give a seat a task: one that exists, found by search, or a new one.
 *
 * AN EXISTING TASK IS HANDED OVER CONDITIONALLY. The search hit says what the
 * task is, not the version it is at, so the chosen task is READ (`work_item`)
 * and the hand-off is made against the version that read returned
 * (`if_match`) — the same rule the task page's own Assign keeps: a task
 * somebody moved in between is refused "changed since you opened it" rather
 * than taken from whoever holds it now without anybody seeing that they did.
 *
 * A NEW ONE is the New task sheet with the seat preset as its assignee, whose
 * Create is its own write.
 */
export function AssignToSeatButton({
  handle,
  name,
  open: held,
  onOpenChange,
}: {
  handle: string;
  name: string;
  /**
   * Whether the dialog is open, for a page that also opens it from its bar's
   * "More" on a phone, where this button is folded away — as
   * [EditProjectButton] takes it. Left out, the button holds it.
   */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
}) {
  const write = useAct("update_work_item");
  const [own, setOwn] = useState(false);
  const open = held ?? own;
  const setOpen = (next: boolean) => {
    setOwn(next);
    onOpenChange?.(next);
  };
  // A TASK TO ASSIGN IS WORKLET'S, so where the company runs none there
  // is no button (`lib/services.ts`).
  const runs = useServicesRun();
  if (!runs.tracker) return null;
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="secondary"
        leadingIcon={<PlusGlyph size="sm" />}
        showRefusal={false}
        onPress={() => setOpen(true)}
      >
        Assign task
      </WriteButton>
      {open && (
        <AssignToSeatDialog
          handle={handle}
          name={name}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

function AssignToSeatDialog({
  handle,
  name,
  write,
  onClose,
}: {
  handle: string;
  name: string;
  write: ReturnType<typeof useAct<"update_work_item">>;
  onClose: () => void;
}) {
  const org = useOrg();
  const nameOf = useMemo(() => nameOfIn(indexOrg(org)), [org]);
  const openNewTask = useOpenNewTask();
  const [term, setTerm] = useState("");
  const [listOpen, setListOpen] = useState(false);
  const [chosen, setChosen] = useState<{
    id: string;
    /** What the engine opens this task by ([itemAddress]). */
    address: string;
    key: string;
    title: string;
    assignee: string;
  } | null>(null);
  const [reason, setReason] = useState("");
  const q = term.trim();
  // THE BOUND IS THE HOOK'S: a pasted description past it is not sent, and
  // the list says why rather than "No task matches" (`useSearchQuery`).
  const search = useSearchQuery(
    "work_search",
    { q, mode: "hybrid", limit: ASSIGN_SEARCH },
    { enabled: q.length >= ASSIGN_MIN_TERM },
  );
  // THE VERSION THE HAND-OFF IS CONDITIONAL ON, read for the task chosen.
  const read = useQuery("work_item", chosen ? { id: chosen.address } : undefined, {
    enabled: chosen !== null,
  });
  // A REFUSED SEARCH LISTS NOTHING: `useQuery` keeps its last answer across
  // a failure, which here is the hits of a term the box no longer holds.
  const hits = q.length >= ASSIGN_MIN_TERM && !search.error ? (search.data?.hits ?? []) : [];
  const options = useMemo(() => assignOptions(hits, handle, nameOf), [hits, handle, nameOf]);
  const task = read.data && read.data.task.id === chosen?.id ? read.data.task : null;
  const version = task ? task.version : null;
  // WHOSE IT IS NOW is the READ's, once it lands — the same answer the
  // hand-off's `if_match` is taken from. The search hit's assignee is the
  // row as of the SEARCH, which a hand-off since can have moved, so it is
  // only what the dialog says while the read is in flight.
  const holder = task ? (task.assignee ?? "") : (chosen?.assignee ?? "");
  const theirs = !!chosen && holder === handle;
  const blocked = !chosen
    ? "Find the task to hand over first."
    : theirs
      ? `${chosen.key} is already ${possessive(name)}.`
      : version === null
        ? read.error
          ? `${chosen.key} could not be read, so it cannot be handed over safely.`
          : `Reading ${chosen.key}…`
        : undefined;
  const submit = async () => {
    // THE BUTTON'S OWN GATE, because the dialog is a form Enter submits.
    if (!pressable(write, blocked) || !chosen || version === null) return;
    const result = await write.run(
      {
        item: chosen.address,
        assignee: handle,
        if_match: version,
        ...(reason.trim() ? { reason: reason.trim() } : {}),
      },
      { done: `Assigned ${chosen.key} to ${name}` },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  return (
    <Modal
      open
      size="md"
      title={`Assign a task to ${name}`}
      icon={<PlusGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footerStart={
        <Button
          variant="ghost"
          leadingIcon={<PlusGlyph size="sm" />}
          onClick={() => {
            onClose();
            openNewTask({ assignee: handle });
          }}
        >
          New task for {name}
        </Button>
      }
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="primary"
            showRefusal={false}
            onPress={() => void submit()}
            blocked={blocked}
          >
            Assign
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        {/* THE MATCHES ARE IN THE DIALOG'S FLOW (`.assign-seat-find`), not
            the kit's anchored panel: anchored inside a dialog body that
            scrolls, eight matches were clipped to two and a half behind the
            footer, over the field below them. Finding the task is the
            dialog's first step, so its list is the dialog's content while it
            is open, and the dialog grows to hold it. */}
        <FormField label="Find a task" htmlFor="assign-seat-find">
          {(field) => (
            <div className="assign-seat-find">
              <Combobox
                id={field.id}
                // THE LIST'S NAME; the field's is the label above it.
                label="Matching tasks"
                aria-describedby={field.describedBy}
                placeholder="Search by key or words in the task"
                leading={<SearchGlyph size="sm" />}
                value={term}
                onValueChange={(next) => {
                  setTerm(next);
                  setChosen(null);
                  setListOpen(next.trim().length >= ASSIGN_MIN_TERM);
                }}
                open={listOpen && q.length >= ASSIGN_MIN_TERM}
                onOpenChange={setListOpen}
                options={options}
                emptyMessage={
                  search.tooLong ??
                  search.withheld ??
                  (search.error ? (
                    <QueryState
                      error={search.error}
                      refusal={search.refusal}
                      detail={search.detail}
                      loading={false}
                    />
                  ) : search.loading ? (
                    "Searching…"
                  ) : search.data && !search.data.available ? (
                    "Still indexing. Try again shortly."
                  ) : (
                    "No task matches"
                  ))
                }
                onCommit={(option) => {
                  const hit = hits.find((h) => h.id === option.value);
                  if (!hit) return;
                  setChosen({
                    id: hit.id,
                    address: itemAddress(hit),
                    key: hit.key,
                    title: hit.title,
                    assignee: hit.assignee ?? "",
                  });
                  setTerm(`${hit.key} · ${hit.title}`);
                  setListOpen(false);
                }}
              />
            </div>
          )}
        </FormField>
        {/* THE REASON IS FOR A HAND-OFF, so it is asked once there is one:
            before a task is chosen there is nothing for it to be the reason
            for, and the field only stood under the matches. */}
        {chosen && theirs && (
          // SAID WHERE IT IS READ, not only on a disabled button's title: the
          // match list offers the seat's own tasks too.
          <p className="t-caption">
            {chosen.key} is already assigned to {name}.
          </p>
        )}
        {chosen && !theirs && (
          <>
            <p className="t-caption">
              {holder
                ? `${chosen.key} is with ${nameOf(holder)} now.`
                : `${chosen.key} is unassigned now.`}
            </p>
            <FormField
              label="Why it is theirs now"
              optional
              htmlFor="assign-seat-reason"
              helper={`Sent to ${name} and kept in history.`}
            >
              <Input
                id="assign-seat-reason"
                value={reason}
                onChange={(event) => setReason(event.target.value)}
              />
            </FormField>
          </>
        )}
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}

// ---------------------------------------------------------------------------
// A running turn's own control: a note it reads at its next step
// ---------------------------------------------------------------------------

/**
 * Why a turn cannot take a note now, or undefined when it can.
 *
 * EVERY TURN THAT IS STILL GOING TAKES ONE (`internal/agent/steer`): a turn in
 * the engine's own loop reads it at its next round, one whose executor is in
 * its box keeps it on the executor's record — read by the executor at its next
 * step, or after its question is answered, or by the review that follows it.
 * Only a turn that has ended is held, because nothing would ever read the note.
 */
function steerBlocked(running: boolean): string | undefined {
  return running ? undefined : "The turn has ended.";
}

/**
 * Steer a running turn: a short note the turn reads at its next step — a round
 * of the engine's own loop, or a step of its executor in its box — and keeps
 * to for the rest of the turn.
 *
 * WHAT A PRESS PROMISES IS `pending`: the engine took the note, and says when
 * the turn will read it (`reads`), which the toast says. What became of it —
 * read at a round or by the executor, or expired because the turn ended first — is
 * the turn's own `agent_turn_steered`, which the trace draws where it was read.
 * A retry of an unknown answer reuses the request id, and the request id IS
 * the note's id, so the turn takes it once.
 */
export function SteerTurnButton({
  turnId,
  seat,
  running,
}: {
  turnId: string;
  /** Whose turn it is, by name, for the dialog's title and the toast. */
  seat: string;
  running: boolean;
}) {
  const write = useAct("steer_turn");
  const [open, setOpen] = useState(false);
  return (
    <>
      <WriteButton
        write={write}
        size="small"
        variant="secondary"
        leadingIcon={<CompassGlyph />}
        showRefusal={false}
        blocked={steerBlocked(running)}
        onPress={() => setOpen(true)}
      >
        Steer
      </WriteButton>
      {open && (
        <SteerTurnDialog
          turnId={turnId}
          seat={seat}
          write={write}
          onClose={() => {
            write.dismiss();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

export function SteerTurnDialog({
  turnId,
  seat,
  write,
  onClose,
}: {
  turnId: string;
  seat: string;
  write: ReturnType<typeof useAct<"steer_turn">>;
  onClose: () => void;
}) {
  const [note, setNote] = useState("");
  const dictation = useDictation();
  const length = [...note.trim()].length;
  const blocked =
    length === 0
      ? "Write the note first."
      : length > STEER_NOTE_MAX_RUNES
        ? `Notes are limited to ${STEER_NOTE_MAX_RUNES} characters.`
        : undefined;
  const submit = async () => {
    if (!pressable(write, blocked)) return;
    const result = await write.run(
      { turn_id: turnId, note: note.trim() },
      { done: `Sent your note to ${possessive(seat)} turn`, landed: steerReadsSentence },
    );
    if (result && (result.kind === "applied" || result.kind === "pending")) onClose();
  };
  return (
    <Modal
      open
      size="md"
      title={`Steer ${possessive(seat)} turn`}
      icon={<CompassGlyph />}
      onClose={onClose}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button variant="secondary" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          <WriteButton
            write={write}
            variant="primary"
            showRefusal={false}
            onPress={() => void submit()}
            blocked={blocked}
          >
            Send note
          </WriteButton>
        </>
      }
    >
      <div className="col gap-3">
        <FormField
          label="Note"
          htmlFor="steer-turn-note"
          helper={`The turn reads it at its next step. ${length} of ${STEER_NOTE_MAX_RUNES} characters.`}
        >
          {(field) => (
            <Composer
              id={field.id}
              aria-describedby={field.describedBy}
              label="Note"
              rows={4}
              value={note}
              onChange={setNote}
              dictation={dictation}
            />
          )}
        </FormField>
        <RefusalNote write={write} />
      </div>
    </Modal>
  );
}
