/**
 * Deleting a seat, or a unit with everything inside it.
 *
 * A DELETE REACHES PAST THE CHART, and the dialog says how far before it
 * happens. Inside the chart the model clears what named the removed nodes (a
 * lead, a `manages` entry, a root seat's unit reference), and the dialog
 * previews the very operation it will dispatch, so the references it lists
 * are the ones the operation clears. Outside the chart:
 *
 * - A setting that names a removed seat or unit (`model/seatSettings.ts`) is
 *   refused by the engine, and nowhere else in the builder could fix that
 *   refusal. A list that can do without the name loses it with the removal,
 *   listed with the references above; any other, the dialog asks who takes over
 *   and writes the answer with the removal.
 * - What exists for the seat at the vendors (a Slack app, the
 *   Atlassian account it is enrolled for, an account a person made for an installed module) and the secret store entries it
 *   references stay until someone decommissions them, and the dialog lists
 *   them by name (`vendorIdentities`, `moduleAccounts`). An account a module's
 *   own program made is turned off with the seat, which it says apart.
 * - The seat's mailbox is retired 24 hours after the engine applies the
 *   removal, its executor is ended then, and its memory is kept and
 *   reattaches to a seat added later under the same handle
 *   (`docs/concepts/seat-ownership.md`, "The removed seat").
 *
 * - A human seat somebody holds, or an open invitation names, is kept by the
 *   engine: the save that removes it is refused (`seat_held`) until the person
 *   moves to another seat or the invitation is cancelled, in Settings › People.
 *   So the dialog says that of every human seat it deletes, and of the
 *   reader's OWN seat it warns that this is them: it is the one delete the
 *   reader can never save as they stand.
 *
 * Nothing is removed until the draft is reviewed and saved, which the dialog
 * says under its first sentence, so a delete reads as the draft change it is.
 *
 * Root seats placed in a removed unit by their `unit:` reference are the
 * operator's to decide (the chart draws them inside the unit, the document
 * holds them at the root), and a removal of more than half the saved
 * company's seats needs its own acknowledgement.
 */

import { useState, type ReactNode } from "react";
import type { SeatSetting } from "~/protocol/index.ts";
import type { ModuleRow } from "~/contract/modules.ts";
import { listed, plural } from "~/lib/format.ts";
import { ConfigField, type FieldChoice } from "~/components/ConfigField.tsx";
import { useAgents, useExecutors } from "~/lib/store-hooks.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useBuilder } from "./BuilderContext.tsx";
import {
  acknowledgementChoice,
  EditorSection,
  ReadOnlyNote,
  Refusal,
  ScreenLink,
  settingPlace,
  StrandedNotes,
  WorkingNotes,
} from "./dialogParts.tsx";
import {
  allSeats,
  allUnits,
  handleOf,
  locate,
  managedBy,
  seatWithHandle,
  unitByRef,
  unitIdOf,
  type DraftSeat,
} from "./model/draft.ts";
import { isRecord } from "./model/json.ts";
import { COMPANY_KEY, isMintedKey, type NodeKey } from "./model/keys.ts";
import { kindOf, type Intent, type ReferenceEffect } from "./model/operations.ts";
import { recordIntent, type BuilderState } from "./model/reducer.ts";
import { lossesOf, NO_SEAT, settingSubject, type SeatNamed } from "./model/seatSettings.ts";
import { isWorking, moduleAccounts, referenceNames, vendorIdentities } from "./nodeFacts.ts";
import { massRemoval, newlyStranded, removedSeats, removedUnits, simulate } from "./preflight.ts";
import { TrashGlyph } from "@crewlethq/icons/glyphs";
import {
  Button,
  Callout,
  ChangeGroups,
  ConsequenceList,
  consequencesAnswered,
  ResourceName,
  SegmentedControl,
  type ChangeGroup,
  type ChangeListRow,
  type ConsequenceFact,
  type ConsequenceItem,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { useConnectedModules } from "~/routes/settings/integrations/store/modules.ts";
import { useServedLook } from "../structureLive.tsx";
import { ChoiceFace } from "~/ui/SeatAvatar.tsx";
import { lookOf } from "~/lib/avatar.ts";

type PlacedChoice = "keep" | "remove";

/** A name the removal takes from a setting that can't do without it, and who may take over. */
interface Reassignment {
  readonly key: string;
  readonly named: SeatNamed;
  /** The name as the setting writes it, and what a reader calls it. */
  readonly from: string;
  readonly who: string;
  readonly choices: readonly FieldChoice[];
  /** The choice made, while it is still on offer; empty for none. */
  readonly chosen: string;
}

export function DeleteDialog({ nodeKey, onClose }: { nodeKey: NodeKey; onClose: () => void }) {
  const api = useBuilder();
  const served = useServedLook();
  const viewer = useViewer();
  const rows = useAgents();
  const executors = useExecutors();
  const { state } = api;
  const installed = useConnectedModules(state.draft.company);
  const [placedSeats, setPlacedSeats] = useState<PlacedChoice>("keep");
  const [answers, setAnswers] = useState<Readonly<Record<string, string>>>({});
  const [acknowledged, setAcknowledged] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const found = locate(state.draft, nodeKey);

  if (!found) {
    return (
      <Modal
        open
        stackBody
        title="Delete"
        // The one action IS Close; a control beside the title saying the same
        // word twice is the duplicate this pass is removing.
        showCloseButton={false}
        onClose={onClose}
        footer={
          <Button variant="secondary" onClick={onClose}>
            Close
          </Button>
        }
      >
        <p className="t-body">This node is no longer in the draft.</p>
      </Modal>
    );
  }

  const name = found.node.data.name;

  // What the removal takes, before anything takes over from it: what takes over
  // cannot be one of the seats or units it removes.
  const bare = simulate(state, { type: "remove", target: nodeKey, placedSeats });
  const gone = new Set<NodeKey>(
    bare.ok
      ? [...removedSeats(state.draft, bare.after), ...removedUnits(state.draft, bare.after)].map(
          ({ key }) => key,
        )
      : [],
  );
  const staying = (holds: SeatSetting["holds"]): FieldChoice[] =>
    holds === "unit"
      ? [...allUnits(state.draft)]
          .filter(({ unit }) => !gone.has(unit.key))
          .map(({ unit }) => ({ value: unitIdOf(unit), label: unit.data.name }))
      : [...allSeats(state.draft)]
          .map(({ seat }) => seat)
          .filter((seat) => !gone.has(seat.key) && [kindOf(seat.data), "seat"].includes(holds))
          .map((seat) => {
            const kind = kindOf(seat.data);
            const avatar =
              kind === "agent" ? lookOf(seat.data.avatar, served(handleOf(seat))) : null;
            return {
              value: handleOf(seat),
              label: seat.data.name,
              leading: <ChoiceFace seat={{ name: seat.data.name, kind, avatar }} />,
            };
          });
  const reassignments: Reassignment[] = lossesOf(state.draft, gone).flatMap((loss) => {
    const { setting, holder } = loss;
    // One name stands once in a list, so what stays and what an earlier
    // question of the same setting took are no longer on offer.
    const names = [...loss.staying];
    return loss.going.slice(0, loss.asks).map((from) => {
      const nobody = setting.list
        ? names.length > 0
          ? "Nobody: the others stay"
          : undefined
        : (setting.none ?? (setting.needs === 0 ? "Nobody" : undefined));
      const choices = [
        ...(nobody === undefined ? [] : [{ value: NO_SEAT, label: nobody }]),
        ...staying(setting.holds).filter(({ value }) => !names.includes(value)),
      ];
      const key = [holder, ...setting.path, from].join(" ");
      // A CHOICE COUNTS ONLY WHILE IT IS STILL ON OFFER. The choices follow
      // the removal, and "Delete them too" can take the seat that was chosen,
      // so a stale one would write a setting naming a seat this very removal
      // deletes: the next check refuses it, and nothing in the builder fixes it.
      const answer = answers[key] ?? "";
      const chosen = choices.some((c) => c.value === answer) ? answer : "";
      if (chosen !== "" && chosen !== NO_SEAT) names.push(chosen);
      const node =
        setting.holds === "unit" ? unitByRef(state.draft, from) : seatWithHandle(state.draft, from);
      return { key, named: loss, from, who: node?.data.name ?? from, choices, chosen };
    });
  });

  const reassign = reassignments
    .filter(({ chosen }) => chosen !== "")
    .map(({ named: { holder, setting }, from, chosen }) => ({
      holder,
      path: setting.path,
      from,
      // "Nobody" where the setting has no word for it is no answer at all.
      ...(chosen === NO_SEAT && setting.none === undefined ? {} : { handle: chosen }),
    }));
  const intent: Intent = {
    type: "remove",
    target: nodeKey,
    placedSeats,
    ...(reassign.length > 0 ? { reassign } : {}),
  };
  const preview = simulate(state, intent);
  const after = preview.ok ? preview.after : state.draft;
  const units = preview.ok ? removedUnits(state.draft, after).filter((u) => u.key !== nodeKey) : [];
  const seats = preview.ok ? removedSeats(state.draft, after) : [];
  const cleared = preview.ok ? preview.report.cleared : [];
  const stranded = preview.ok ? newlyStranded(state.draft, after) : [];
  const mass = preview.ok ? massRemoval(state.baseDraft, after) : null;
  const agents = seats.filter((seat) => kindOf(seat.data) === "agent");
  const people = seats.filter((seat) => kindOf(seat.data) === "human");
  const own = viewer.handle ? people.find((seat) => handleOf(seat) === viewer.handle) : undefined;
  const working = seats
    .filter((seat) => isWorking(handleOf(seat), rows, executors))
    .map((seat) => seat.data.name);

  const acknowledgement: ConsequenceItem[] = mass
    ? [
        acknowledgementChoice("mass_removal", {
          checked: acknowledged,
          onCheckedChange: setAcknowledged,
          massRemoval: mass,
        }),
      ]
    : [];

  const blocked =
    !preview.ok ||
    api.readOnly ||
    reassignments.some(({ chosen }) => chosen === "") ||
    !consequencesAnswered(acknowledgement);

  function remove() {
    if (blocked) return;
    const answer = recordIntent(state, intent);
    if (!answer.ok) {
      setRefusal(answer.message);
      return;
    }
    api.dispatch({ type: "record", intent });
    onClose();
  }

  return (
    <Modal
      open
      stackBody
      title={`Delete ${name}`}
      icon={<TrashGlyph />}
      size="md"
      /*
       * AN ALERT, NOT A DIALOG. This interrupts to ask something consequential
       * and irreversible once the draft is saved, so a reader's software is
       * asked to announce the whole surface rather than its name alone: the
       * name says what is being deleted and the body says what goes with it.
       *
       * It keeps the framed shape, unlike the discard prompt, and that is not
       * an oversight. The console's delete is one sentence because its model
       * has no references: this one carries what the removal clears, who
       * takes over an integration's setting, which vendor identities are left
       * behind, and a mass-removal acknowledgement. Those are sections of a
       * form, and a form with no bands around it is a wall of text.
       */
      role="alertdialog"
      // ONE WAY OUT PER JOB: Cancel is in the foot.
      showCloseButton={false}
      onClose={onClose}
      onSubmit={remove}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="danger" type="submit" disabled={blocked}>
            Delete
          </Button>
        </>
      }
    >
      {api.readOnly && <ReadOnlyNote />}
      <Refusal message={refusal ?? (preview.ok ? null : preview.message)} />
      <p className="t-body">
        {found.kind === "unit"
          ? units.length === 0 && seats.length === 0
            ? `Deletes the unit ${name}, which holds nothing.`
            : `Deletes the unit ${name} with ${[
                units.length > 0 ? plural(units.length, "unit") : "",
                seats.length > 0 ? plural(seats.length, "seat") : "",
              ]
                .filter(Boolean)
                .join(" and ")} inside it.`
          : `Deletes the ${kindOf(found.node.data) === "human" ? "human" : "agent"} seat ${name}.`}{" "}
        Nothing changes until you review and save.
      </p>
      <HeldSeats seats={people} own={own} />

      {bare.ok && bare.op.type === "remove" && bare.op.placed.length > 0 && (
        <EditorSection
          title="Seats placed here by unit reference"
          hint={`These seats sit at the top level but point to this team: ${bare.op.placed
            .map((p) => (isRecord(p.json) && typeof p.json.name === "string" ? p.json.name : p.key))
            .join(", ")}.`}
        >
          <SegmentedControl<PlacedChoice>
            label="Seats placed here by unit reference"
            semantics="radio"
            value={placedSeats}
            onValueChange={setPlacedSeats}
            options={[
              { value: "keep", label: "Keep them at the top level" },
              { value: "remove", label: "Delete them too" },
            ]}
          />
        </EditorSection>
      )}

      <ClearedReferences state={state} cleared={cleared} />

      <OutsideTheChart
        state={state}
        installed={installed}
        agents={agents}
        reassignments={reassignments}
        onReassign={(key, value) => setAnswers((was) => ({ ...was, [key]: value }))}
      />

      <StrandedNotes stranded={stranded} />
      <WorkingNotes names={working} />

      {acknowledgement.length > 0 && <ConsequenceList items={acknowledgement} />}
    </Modal>
  );
}

/**
 * What a delete of human seats meets on save: the engine keeps a seat
 * somebody holds or an invitation names, and refuses the save until the
 * person moves or the invitation is cancelled. The reader's own seat is said
 * as theirs, in the warning tone: they hold it, so that save is refused for
 * certain, and the access their seat gives them is what they would be giving
 * up.
 */
function HeldSeats({ seats, own }: { seats: readonly DraftSeat[]; own: DraftSeat | undefined }) {
  if (seats.length === 0) return null;
  const people = <ScreenLink to="people">Open People</ScreenLink>;
  if (own) {
    return (
      <Callout variant="warning" title="This is your own seat">
        You hold {own.data.name}, and your access comes with it. A seat somebody holds is kept, so
        saving this is refused until you move to another seat in People. {people}
      </Callout>
    );
  }
  return (
    <p className="t-body">
      {seats.length === 1
        ? "If somebody holds this seat or an invitation names it, saving is refused until they move to another seat or the invitation is cancelled in People."
        : "If somebody holds one of these seats or an invitation names one, saving is refused until they move to another seat or the invitation is cancelled in People."}{" "}
      {people}
    </p>
  );
}

/** The names of the nodes a reference effect's holder and target refer to. */
function holderName(state: BuilderState, key: NodeKey): string {
  if (key === COMPANY_KEY) return "The company";
  const found = locate(state.draft, key);
  return found ? found.node.data.name : key;
}

function ClearedReferences({
  state,
  cleared,
}: {
  state: BuilderState;
  cleared: readonly ReferenceEffect[];
}) {
  if (cleared.length === 0) return null;
  // A REFERENCE NAMES AN IDENTITY, a handle or a unit key, which is said as
  // the name of what it named in the draft before the removal.
  const named = (from: string): string => managedBy(state.draft, from)?.node.data.name || from;
  const groups = new Map<string, ChangeGroup & { rows: ChangeListRow[] }>();
  for (const effect of cleared) {
    const row: ChangeListRow =
      effect.kind === "lead"
        ? {
            kind: "removed",
            label: "Lead",
            from: seatWithHandle(state.draft, effect.from)?.data.name || effect.from,
          }
        : effect.kind === "manages"
          ? { kind: "removed", label: "Manages", from: named(effect.from) }
          : effect.kind === "unit"
            ? {
                kind: "removed",
                label: "Unit reference",
                from: named(effect.from),
                note: "Stays at the top level.",
              }
            : {
                kind: "removed",
                label: effect.subject ?? "Setting",
                from:
                  seatWithHandle(state.draft, effect.from)?.data.name ||
                  unitByRef(state.draft, effect.from)?.data.name ||
                  effect.from,
              };
    const group = groups.get(effect.holder) ?? {
      key: effect.holder,
      subject: holderName(state, effect.holder),
      rows: [],
    };
    group.rows.push(row);
    groups.set(effect.holder, group);
  }
  return (
    <EditorSection title="References that are cleared">
      <ChangeGroups groups={[...groups.values()]} />
    </EditorSection>
  );
}

const HELD_WORD: Record<SeatSetting["holds"], string> = {
  agent: "agent",
  human: "person's seat",
  seat: "seat",
  unit: "unit",
};

function OutsideTheChart({
  state,
  installed,
  agents,
  reassignments,
  onReassign,
}: {
  state: BuilderState;
  installed: readonly ModuleRow[] | undefined;
  agents: readonly DraftSeat[];
  reassignments: readonly Reassignment[];
  onReassign: (key: string, value: string) => void;
}) {
  // A seat this draft created was never saved: nothing exists for it at a
  // vendor, no entry was written for it, and it has no mailbox.
  const saved = agents.filter((seat) => !isMintedKey(seat.key));
  const atModules = saved.map((seat) => moduleAccounts(state, seat, installed));
  const identities = saved
    .map((seat, i) => ({
      key: seat.key,
      name: seat.data.name,
      made: [...vendorIdentities(state, seat), ...atModules[i]!.left],
      references: referenceNames(seat.data),
    }))
    .filter((entry) => entry.made.length > 0 || entry.references.length > 0);
  const turnedOff = [...new Set(atModules.flatMap((at) => at.turnedOff))];
  const parts: ReactNode[] = [];

  const asked = reassignments.map(({ named: { setting, holder } }) =>
    [holder, ...setting.path].join(" "),
  );
  for (const [i, { key, named, who, choices, chosen }] of reassignments.entries()) {
    const { setting, holder } = named;
    const owner = holder === COMPANY_KEY ? undefined : locate(state.draft, holder);
    const subject =
      owner?.kind === "seat"
        ? `${settingSubject(setting)}, for ${owner.node.data.name}`
        : settingSubject(setting);
    // Two names of one list are two questions, told apart by whom each is about.
    const twice = asked.filter((one) => one === asked[i]).length > 1;
    const label = twice ? `${subject}, in place of ${who}` : subject;
    const place = settingPlace(setting.path);
    // NO CHOICE IS A DEAD END, AND IT SAYS SO. Delete stays unavailable until
    // one is made, so with nothing to choose the dialog has to name the way out
    // rather than leave a button that never becomes available and a picker with
    // nothing in it.
    parts.push(
      choices.length === 0 ? (
        <Callout
          key={key}
          variant="danger"
          action={
            <ScreenLink to={place.to} standalone>
              {`Open ${place.name}`}
            </ScreenLink>
          }
        >
          {`${subject} names ${who}, and no other ${HELD_WORD[setting.holds]} can take over. Add one first, or ${
            place.to === "integrations" && !setting.list
              ? `disconnect ${setting.subject}`
              : `change it in ${place.name}`
          }.`}
        </Callout>
      ) : (
        <ConfigField
          key={key}
          label={label}
          kind="choice"
          choices={[...choices]}
          value={chosen}
          onChange={(value) => onReassign(key, value)}
          help={`${who} has this now. Choose who takes over.`}
        />
      ),
    );
  }
  const facts: ConsequenceFact[] = [];
  if (identities.length > 0) {
    facts.push(
      {
        kind: "fact",
        key: "decommission",
        tone: "info",
        text: (
          <>
            These stay until you decommission them.{" "}
            <ScreenLink to="integrations">Open Integrations</ScreenLink>{" "}
            <ScreenLink to="secrets">Open Secrets</ScreenLink>
          </>
        ),
      },
      ...identities.map(({ key, name, made, references }): ConsequenceFact => ({
        kind: "fact",
        key: `vendors-${key}`,
        tone: "kept",
        text: (
          <>
            {name}
            {made.length > 0 && `: ${made.join(", ")}`}
            {references.length > 0 && (
              <>
                {made.length > 0 ? "; " : ": "}secret store entries{" "}
                {references.map((ref, i) => (
                  <span key={ref}>
                    {i > 0 && ", "}
                    <ResourceName>{ref}</ResourceName>
                  </span>
                ))}
              </>
            )}
          </>
        ),
      })),
    );
  }
  if (turnedOff.length > 0) {
    facts.push({
      kind: "fact",
      key: "turned-off",
      tone: "info",
      text: (
        <>
          Crewlet turns off {saved.length === 1 ? "its" : "their"}{" "}
          {turnedOff.length === 1 ? "account" : "accounts"} at {listed(turnedOff)}. What is left
          there to remove is on {turnedOff.length === 1 ? "the" : "each"} app&apos;s Agents tab.{" "}
          <ScreenLink to="integrations">Open Integrations</ScreenLink>
        </>
      ),
    });
  }
  if (saved.length > 0) {
    facts.push({
      kind: "fact",
      key: "mailbox",
      tone: "kept",
      text:
        saved.length === 1
          ? "Its mail is kept for 24 hours. Its memory is kept for a seat with the same handle."
          : "Their mail is kept for 24 hours. Their memory is kept for seats with the same handles.",
    });
  }
  if (facts.length > 0) parts.push(<ConsequenceList key="facts" items={facts} />);
  if (parts.length === 0) return null;
  return <EditorSection title="Outside the chart">{parts}</EditorSection>;
}
