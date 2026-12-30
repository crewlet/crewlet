/**
 * Adding a unit, an agent seat or a human seat under the company or a unit.
 *
 * TWO SHELLS, ONE FORM. The structure chart stands a ghost card in the place
 * the new node will take and opens the form from it ([AddNodeGhost], and
 * `CanvasView`): a form that asks for a child's name while saying nothing
 * about where the child goes is a form missing the one thing a chart is for.
 * The table, the reporting chart and a phone's chart have no room for that, so
 * they ask in a dialog ([AddNodeDialog]). What the two ask, refuse and record
 * is one piece of code (`useAddNode`, `AddNodeFields`), because there is one
 * answer to what can be added under a parent and it must not come apart.
 *
 * A NAME IS PROSE AND AN IDENTITY IS CHOSEN HERE. Two seats may share a role
 * title: what a lead, a `manages` entry and a seat's placement name is the
 * seat's HANDLE and the unit's KEY (`model/identity.ts`), which a save fixes
 * for good. So the form asks for both, the identity offered from the name as
 * it is typed — free of every handle and key the draft and the saved company
 * hold, a removed node's included, since a new seat under a removed seat's
 * handle would be that seat again — until the person types one of their own.
 * The identity is held to the engine's grammar before the add is recorded,
 * and the engine still validates the draft it lands in.
 *
 * THE KEY IS MINTED HERE, in the event handler, never in the reducer (see
 * `model/keys.ts`), from the Builder's one key source, and the new node goes
 * at the end of its parent's list.
 * Nothing is dispatched until the reducer's own recording door has said it
 * will take the operation, so a refusal stays where the operator is working.
 */

import { useLayoutEffect, useRef, useState } from "react";
import type { ConfigRole, ConfigUnit } from "~/protocol/index.ts";
import { ConfigField } from "~/components/ConfigField.tsx";
import { useBuilder, type AddKind, type BuilderApi } from "./BuilderContext.tsx";
import {
  AvatarField,
  ContactField,
  IDENTITY_HELP,
  NAME_HELP,
  ReadOnlyNote,
  UnitTypeField,
} from "./dialogParts.tsx";
import { locate, siblingsAt, suggestAvatar } from "./model/draft.ts";
import { takenIdentities } from "./nodeFacts.ts";
import { handleProblem, mintHandle, mintUnitKey, unitKeyProblem } from "./model/identity.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { appAccounts, type AppAccount } from "~/lib/connectedApps.ts";
import { useConnectedModules } from "~/routes/settings/integrations/store/modules.ts";
import { COMPANY_KEY, mintKey, type NodeKey } from "./model/keys.ts";
import type { Intent } from "./model/operations.ts";
import { recordIntent } from "./model/reducer.ts";
import { scopeLimit } from "./model/scope.ts";
import { PlusGlyph } from "@crewlethq/icons/glyphs";
import {
  Button,
  focusables,
  OrgNodeLabel,
  Popover,
  SegmentedControl,
  type OrgLabelMark,
} from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { Refused } from "~/components/Refused.tsx";
import { NodeGlyph, seatMark } from "~/ui/orgNodes.tsx";
import { useServedLook } from "../structureLive.tsx";

const KINDS: { value: AddKind; label: string }[] = [
  { value: "unit", label: "Unit" },
  { value: "agent", label: "Agent seat" },
  { value: "human", label: "Human seat" },
];

const DEFAULT_NAMES: Record<AddKind, string> = {
  unit: "New unit",
  agent: "New agent seat",
  human: "New human seat",
};

/**
 * WHERE AN ADD OPENS: on the KIND, in both shells.
 *
 * It is the question the add is asking, and everything else in the form
 * follows from the answer. The name is pre-filled for THAT KIND and changes
 * when the kind does, and so does the handle or key offered from it; the unit
 * type exists only for a unit and the contact identity only for a human seat.
 * A reader who wants exactly what was offered presses the primary control and
 * is done without touching the name at all.
 *
 * SO THE NAME ASKS FOR NOTHING. It carried `autoFocus`, which was a second
 * answer to the same question and the two shells resolved it differently:
 * in the dialog nothing is hidden, so the field took the focus, and in the
 * chart the ghost is not laid out on the tick the form mounts, a hidden
 * element cannot be focused at all, and the request was lost. One set of
 * fields opening on two different controls is worse than either answer, and
 * a request in the markup that nothing can honour is what made that hard to
 * see. Where the chart is the shell, the form's panel puts focus on its first
 * control once it is placed, which is the same one.
 */

/**
 * What an add under a parent is called: "Add to Engineering" under a unit,
 * and the company's own name at the root — "the company" only while it has
 * none.
 *
 * ONE WORDING FOR BOTH SHELLS AND EVERY CONTROL THAT OPENS ONE. The dialog
 * said "Add to the company" over the root while the chart's pill, the ghost
 * that pill opened and the table's row all said "Add to Acme" for the same
 * parent.
 */
export function addLabel(parentName: string): string {
  return `Add to ${parentName || "the company"}`;
}

/** The name of the parent an add hangs from, as [addLabel] says it. */
function parentName(draft: BuilderApi["state"]["draft"], parent: NodeKey | null): string {
  const key = parent ?? COMPANY_KEY;
  if (key === COMPANY_KEY) {
    const name = draft.company.name;
    return typeof name === "string" ? name.trim() : "";
  }
  const found = locate(draft, key);
  // A UNIT NO LONGER IN THE DRAFT is named as one rather than as the company,
  // which is what the root's fallback would otherwise have called it; the
  // form's refusal says what became of it.
  return found?.kind === "unit" ? found.node.data.name : "a removed unit";
}

/** What either shell is given. */
export interface AddProps {
  /** A unit's key, or `null` for the company root. */
  parent: NodeKey | null;
  kind?: AddKind;
  onClose: () => void;
}

/** What the fields draw and what the foot submits: one add, asked in two places. */
interface AddForm {
  kind: AddKind;
  chooseKind: (next: AddKind) => void;
  name: string;
  setName: (next: string) => void;
  type: string;
  setType: (next: string) => void;
  /** The handle (a seat) or key (a unit): offered from the name until typed. */
  address: string;
  setAddress: (next: string) => void;
  /** Why `address` cannot be added, or `null`. */
  addressProblem: string | null;
  /** The connection `contact` is an account at; empty where no app asks people for one. */
  identity: string;
  setIdentity: (next: string) => void;
  accounts: readonly AppAccount[];
  contact: string;
  setContact: (next: string) => void;
  /** Why a lead's draft asks for no contact identity (`model/scope.ts`), or `null`. */
  contactLimit: string | null;
  /** How the agent seat is drawn: suggested when the form opens, its author's to change. */
  avatar: AgentAvatar;
  setAvatar: (next: AgentAvatar) => void;
  refusal: string | null;
  /** The reason nothing can be recorded, drawn wherever the form is drawn. */
  missingParent: boolean;
  readOnly: boolean;
  blocked: boolean;
  /** What the primary control says, which names the kind it will add. */
  action: string;
  add: () => void;
}

/**
 * The whole of an add: its answers, what would refuse it, and the one action
 * that records it.
 */
function useAddNode({ parent, kind: initialKind = "agent", onClose }: AddProps): AddForm {
  const api = useBuilder();
  const { state } = api;
  const parentKey = parent ?? COMPANY_KEY;
  const parentNode = parentKey === COMPANY_KEY ? undefined : locate(state.draft, parentKey);

  // EVERY IDENTITY THE COMPANY HAS HELD, the saved company's as well as the
  // draft's — a removed seat's handle is still its memory and mailbox — and
  // the running company's beyond a lead's unit.
  const taken = takenIdentities(state, api.identities);
  const [kind, setKind] = useState<AddKind>(initialKind);
  const [name, setName] = useState(DEFAULT_NAMES[initialKind]);
  const [named, setNamed] = useState(false);
  const [typed, setTyped] = useState<string | null>(null);
  const [type, setType] = useState("");
  const accounts = appAccounts(state.draft.company, useConnectedModules(state.draft.company), {});
  // THE FIRST ONE UNTIL CHOSEN: which apps there are is read after the form opens.
  const [chosen, setIdentity] = useState<string | null>(null);
  const identity = chosen ?? accounts[0]?.connection ?? "";
  const [contact, setContact] = useState("");
  // SUGGESTED ONCE, when the form opens: the first character no agent wears
  // and the next colour round, which the author may change before adding.
  const served = useServedLook();
  const [avatar, setAvatar] = useState<AgentAvatar>(() => suggestAvatar(state.draft, served));
  const [refusal, setRefusal] = useState<string | null>(null);
  const contactLimit = scopeLimit(state.scope, state.draft, parentKey, "key");

  const trimmed = name.trim();
  const address =
    typed ?? (kind === "unit" ? mintUnitKey(trimmed, taken) : mintHandle(trimmed, taken));
  const addressProblem =
    kind === "unit" ? unitKeyProblem(address, taken) : handleProblem(address, taken);
  const missingParent = parentKey !== COMPANY_KEY && parentNode?.kind !== "unit";
  const blocked = trimmed === "" || addressProblem !== null || api.readOnly || missingParent;

  function add() {
    if (blocked) return;
    const siblings = siblingsAt(state.draft, parentKey, kind === "unit" ? "unit" : "seat") ?? [];
    const placement = { parent: parentKey, after: siblings.at(-1)?.key ?? null };
    const key = mintKey(api.keys);
    let intent: Intent;
    if (kind === "unit") {
      const data: ConfigUnit = {
        name: trimmed,
        id: address,
        ...(type.trim() ? { type: type.trim() } : {}),
      };
      intent = { type: "addUnit", key, placement, data };
    } else {
      const data: ConfigRole = { name: trimmed, handle: address };
      if (kind === "human") {
        data.kind = "human";
        const value = contact.trim();
        if (contactLimit === null && value && identity !== "") {
          data.contact = { accounts: { [identity]: value } };
        }
      } else {
        data.avatar = { character: avatar.character, color: avatar.color };
      }
      intent = { type: "addSeat", key, placement, data };
    }
    const answer = recordIntent(state, intent);
    if (!answer.ok) {
      setRefusal(answer.message);
      return;
    }
    api.dispatch({ type: "record", intent });
    onClose();
  }

  return {
    kind,
    chooseKind: (next) => {
      setKind(next);
      // A default nobody typed over follows the kind; a typed name is kept,
      // and so is a typed handle unless the kind moved between a seat and a
      // unit, whose identities follow different grammars.
      if (!named) setName(DEFAULT_NAMES[next]);
      if ((next === "unit") !== (kind === "unit")) setTyped(null);
      setRefusal(null);
    },
    name,
    setName: (next) => {
      setName(next);
      setNamed(true);
      setRefusal(null);
    },
    address,
    setAddress: (next) => {
      setTyped(next.trim());
      setRefusal(null);
    },
    addressProblem,
    type,
    setType,
    identity,
    setIdentity,
    accounts,
    contact,
    setContact,
    contactLimit,
    avatar,
    setAvatar,
    refusal,
    missingParent,
    readOnly: api.readOnly,
    blocked,
    action: `Add ${KINDS.find((k) => k.value === kind)!.label.toLowerCase()}`,
    add,
  };
}

/**
 * Everything an add asks, in the order it asks it.
 *
 * DRAWN THE SAME IN BOTH SHELLS. The ghost is a card of the chart rather than
 * a dialog, but what it asks is the same question with the same helps and the
 * same refusals: a form that shed a field or a warning when it moved into the
 * chart would be a second, quieter add. [AddNodeRefusal] is on each shell's own
 * foot.
 */
function AddNodeFields({ form }: { form: AddForm }) {
  const noun = form.kind === "unit" ? "unit" : "seat";
  return (
    <>
      {form.readOnly && <ReadOnlyNote />}
      <Refused>
        {form.missingParent &&
          "That unit is no longer in the draft, so nothing can be added to it."}
      </Refused>
      <SegmentedControl<AddKind>
        label="What to add"
        semantics="radio"
        value={form.kind}
        options={KINDS}
        onValueChange={form.chooseKind}
      />
      <ConfigField label="Name" value={form.name} onChange={form.setName} help={NAME_HELP[noun]} />
      <ConfigField
        label={noun === "unit" ? "Key" : "Handle"}
        kind="id"
        value={form.address}
        onChange={form.setAddress}
        help={IDENTITY_HELP[noun]}
        error={form.addressProblem ?? undefined}
      />
      {form.kind === "unit" && <UnitTypeField value={form.type} onChange={form.setType} />}
      {form.kind === "agent" && <AvatarField value={form.avatar} onChange={form.setAvatar} />}
      {form.kind === "human" &&
        (form.contactLimit === null ? (
          <>
            {form.accounts.length > 0 && (
              <ContactField
                identity={form.identity}
                accounts={form.accounts}
                value={form.contact}
                onIdentity={form.setIdentity}
                onValue={form.setContact}
              />
            )}
            <p className="t-caption">
              {form.accounts.length > 0
                ? "Optional: the account another system knows them by (a chat vendor’s, a code host’s or the tracker’s), so an agent there can reach them. Without one they’re reached through the dashboard only. Add it now or later in the seat’s editor."
                : "They’re reached through the dashboard. Once you connect an app that knows them, add their account there in the seat’s editor."}
            </p>
          </>
        ) : (
          <p className="t-caption">
            They’re reached only through the dashboard. Another system finds a person by their
            contact identity, so adding one takes Admin access.
          </p>
        ))}
    </>
  );
}

/** What the press was refused with, over the buttons of either shell. */
function AddNodeRefusal({ form }: { form: AddForm }) {
  return <Refused>{form.refusal}</Refused>;
}

/**
 * Where the form's panel stands along the ghost's edge: past the card, on the
 * side with room for it, so the place the new node will take stays in view
 * beside the form. Neither side has room on a narrow canvas, where the layer
 * slides the panel back inside its bounds, over the card.
 */
function besideGhost(panel: HTMLElement, anchor: HTMLElement): number {
  const card = (anchor.closest("[data-composing]") ?? anchor).getBoundingClientRect();
  const own = anchor.getBoundingClientRect();
  const width = panel.getBoundingClientRect().width;
  const host = panel.offsetParent?.getBoundingClientRect();
  if (!host) return 0;
  if (host.right - card.right >= width + 2 * GHOST_GAP) return card.right + GHOST_GAP - own.left;
  if (card.left - host.left >= width + 2 * GHOST_GAP)
    return card.left - GHOST_GAP - width - own.left;
  return 0;
}

/** The space between the ghost and the form it opens, in the screen's pixels. */
const GHOST_GAP = 16;

/**
 * The add as the structure chart draws it: a ghost card of the node about to
 * exist, naming it as it is typed, with the form opened from it.
 *
 * THE FORM IS AT THE SCREEN'S SCALE, NOT THE CHART'S. A card is drawn in the
 * canvas's transformed world, so a form inside one was as small as the chart
 * it stood in: 27% on arrival by a link, 62% through the Add, a form nobody
 * could read or aim at. The kit's popover draws into the canvas's own
 * untransformed layer and follows its anchor through a pan and a zoom, so the
 * ghost stays in the chart saying where the node goes and the form is read at
 * its own size at any zoom.
 *
 * IT OPENS ONCE THE CHART HAS FOCUSED THE PLACED GHOST. The canvas puts focus
 * on the first control in the ghost, asking again until the card is placed, and
 * would take it back from a panel that had moved it sooner. Opening after that
 * lets the panel take focus once the canvas has spent its request, which lands
 * it on the form's first control on either way in.
 *
 * ONLY ESCAPE AND THE FORM'S OWN BUTTONS END IT. A press on the chart is how a
 * reader pans to read what they are adding to, and carrying the ghost out of
 * view is not a decision either, so the panel's other dismissals change
 * nothing and what has been typed stays.
 *
 * SAID ONCE TO A SCREEN READER. The ghost and the panel are named with this
 * same sentence, announced on the way in, so the line is hidden from assistive
 * technology rather than read a second time.
 *
 * NO CLOSE CONTROL BESIDE A CANCEL. One way out per job, which is the rule the
 * dialogs of this builder keep; Escape is the other spelling of the same one.
 */
export function AddNodeGhost({ parent, kind, onClose }: AddProps) {
  const api = useBuilder();
  const form = useAddNode({ parent, kind, onClose });
  const [focused, setFocused] = useState(false);
  const [open, setOpen] = useState(false);
  const card = useRef<HTMLButtonElement>(null);
  const fields = useRef<HTMLFormElement>(null);
  const label = addLabel(parentName(api.state.draft, parent));
  // ON EVERY COMMIT: whether the card is placed is the chart's, and only a
  // later render of the chart says so.
  useLayoutEffect(() => {
    if (
      focused &&
      !open &&
      card.current &&
      getComputedStyle(card.current).visibility !== "hidden"
    ) {
      setOpen(true);
    }
  });
  return (
    <Popover
      open={open}
      label={label}
      className="bchart-add"
      alignOffset={besideGhost}
      onOpenChange={(next, reason) => {
        if (!next && reason === "escape") onClose();
      }}
      trigger={() => (
        <button
          ref={card}
          type="button"
          className="bchart-ghost"
          onFocus={() => setFocused(true)}
          // A READER WHO LEFT THE FORM comes back to it from the card.
          onClick={() => fields.current && focusables(fields.current)[0]?.focus()}
        >
          <OrgNodeLabel
            {...ghostMark(form)}
            name={form.name || DEFAULT_NAMES[form.kind]}
            caption={KINDS.find((k) => k.value === form.kind)?.label}
          />
        </button>
      )}
    >
      <form
        ref={fields}
        className="col gap-3"
        onSubmit={(event) => {
          event.preventDefault();
          form.add();
        }}
      >
        <p className="builder-section-title" aria-hidden="true">
          {label}
        </p>
        <AddNodeFields form={form} />
        <div className="col gap-3 bchart-add-foot">
          <AddNodeRefusal form={form} />
          <div className="row">
            <span className="spacer" />
            <Button variant="ghost" onClick={onClose}>
              Cancel
            </Button>
            <Button variant="primary" type="submit" disabled={form.blocked}>
              {form.action}
            </Button>
          </div>
        </div>
      </form>
    </Popover>
  );
}

/** The mark the ghost leads with: the one the node will carry once it is added. */
function ghostMark(form: AddForm): OrgLabelMark {
  return form.kind === "unit"
    ? { icon: <NodeGlyph kind="unit" /> }
    : seatMark(form.kind, form.avatar);
}

/**
 * The add as a dialog, for the views with no structure chart behind them: the
 * table, and the reporting chart, which draws who reports to whom rather than
 * what is inside what and so has no place for a unit's next child. A phone
 * too, whose canvas has no room for a form beside anything.
 */
export function AddNodeDialog({ parent, kind, onClose }: AddProps) {
  const api = useBuilder();
  const form = useAddNode({ parent, kind, onClose });
  return (
    <Modal
      open
      stackBody
      title={addLabel(parentName(api.state.draft, parent))}
      icon={<PlusGlyph />}
      // ONE WAY OUT PER JOB. Cancel is in the foot; a close control beside the
      // title would be a second, unnamed spelling of it, which is what the
      // console's own dialogs do not have.
      showCloseButton={false}
      onClose={onClose}
      onSubmit={form.add}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" type="submit" disabled={form.blocked}>
            {form.action}
          </Button>
        </>
      }
      outcome={<AddNodeRefusal form={form} />}
    >
      <AddNodeFields form={form} />
    </Modal>
  );
}
