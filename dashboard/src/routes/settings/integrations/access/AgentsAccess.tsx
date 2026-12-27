/**
 * Every agent's access to one integration: on or off, the access it holds in
 * the vendor's own terms, its scope where the vendor has one, and what the
 * last sync found. Changes are a draft until reviewed; the review shows what
 * the next sync does at the vendor, step by step and by whom, and saving
 * writes one revision of the company document and starts a sync.
 *
 * Drawn on an integration's Agents tab for every agent, and on an agent's own
 * page for that agent alone (`only`), one component for both (D13).
 *
 * A ROW SAYS WHAT NOTHING HERE CAN DO ON ITS OWN: a vendor that refused, a
 * step only a person can take, an account somebody changed at the vendor by
 * hand, each with the one choice it offers. Its details are one list at one
 * size (option A): the account, the access it holds, its key, its tool and its
 * last sync, with only the actions the seat can take now.
 *
 * WHERE THE OPERATOR WRITES THE DOCUMENT, access settings live on each
 * agent's Seat object, so the tab says so in one line and draws nothing that
 * writes a revision (no switch, picker, scope, Keep or save). Actions at the
 * vendor write none and still run: rotate, remove, restore, retry, check
 * again and install.
 *
 * THE DRAFT IS ASK CREWLET'S TO READ AND PROPOSE TO (`assistantDraft.ts`):
 * every control is a field, set through the same update path the control
 * calls, so a proposal the person approves is the change the control would
 * have made, and it is saved, like any other, through Review.
 */

import { memo, useContext, useEffect, useId, useRef, useState, type ReactNode } from "react";
import {
  Button,
  ButtonLink,
  type AgentIdentityBrought,
  type AgentIdentityVerdict,
  Callout,
  DescriptionList,
  EmptyValue,
  IconButton,
  Inline,
  InlineCode,
  Link,
  ListOverflow,
  Select,
  SelectionBar,
  Spinner,
  Switch,
  Tag,
  VisuallyHidden,
  type DataGridColumn,
  type DataGridRowTone,
  type SelectOption,
} from "@crewlethq/ui";
import { KeyGlyph, PencilGlyph, PlusGlyph } from "@crewlethq/icons/glyphs";
import type {
  AccessAnswer,
  AccessDesired,
  AccessIdentity,
  AccessLaneKey,
  AccessSeat,
  AccessSeatAction,
  AccessSeatLane,
} from "~/contract/access.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { useAssistantDraft, useDraftState, writeTo } from "~/app/assistant/draft.ts";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { asSentence, fmtDate } from "~/lib/format.ts";
import { reveal } from "~/lib/scroller.ts";
import { handleLabel } from "~/lib/seats.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { Clocked } from "../Clocked.tsx";
import "~/styles/access.css";
import {
  accessApi,
  refusalParts,
  refusalWords,
  type AccessDraft,
  type PlacedRefusal,
} from "~/lib/seatAccess/api.ts";
import {
  accessDraft,
  accessDraftPart,
  AccessDraftPartsContext,
  useAccessDraftPart,
} from "./assistantDraft.ts";
import {
  PermissionsDialog,
  RemoveDialog,
  ReviewDialog,
  RotateDialog,
  ScopeDialog,
} from "./Dialogs.tsx";
import { HandoffSheet } from "./HandoffSheet.tsx";
import { saveIdentity, settleHanded } from "~/lib/seatAccess/identitySave.ts";
import {
  fileFilled,
  heldFile,
  identitySlot,
  readFile,
  type HandedFile,
} from "~/lib/desktop/handoff.ts";
import { IdentityBox, IdentitySheet, identityActs, verdictOf } from "./Identity.tsx";
import type { AgentArrival, SeatLinkAction } from "../address.ts";
import {
  accessWords,
  availableActions,
  boxSettingsFact,
  ceilingNote,
  choosesAccess,
  clockValue,
  credentialNote,
  emptyScopeHint,
  FORGETS,
  handoffOf,
  joinLevels,
  lanesOf,
  levelIds,
  levelName,
  managedOutside,
  MANAGED_OUTSIDE,
  menuName,
  levelsHeading,
  levelSummary,
  noToolRemedy,
  offSentence,
  permissionCount,
  permissionWords,
  productOnlyNote,
  providedExternally,
  refusedLevel,
  refusedScope,
  rotateHandoffOf,
  sameDesired,
  scopeApplies,
  scopeLabel,
  scopeQuiet,
  scopeUnavailable,
  scopeWords,
  statusOf,
  statusRank,
  toolWords,
  wantOf,
  withEnabled,
  withLevel,
  withPermission,
  withScope,
  withGrant,
  withoutGrant,
  type Handoff,
  type Lane,
  type SeatAction,
  type Status,
} from "./logic.ts";
import { laneWords, RETIRED_GENERIC } from "./words.ts";
import { AddGrantDialog, GrantsCell } from "./Grants.tsx";
import { ago } from "~/lib/ago.ts";

export interface AgentsAccessProps {
  /** The integration's key, which the access routes are keyed on. */
  kind: string;
  /** The integration in the reader's own words. */
  name: string;
  data: AccessAnswer;
  /** Read again: after a write that was refused, or one that answered nothing to draw. */
  reload: () => void;
  /** Draw the answer a write returned, which is the tab as it now stands. */
  onAnswer?: ((answer: AccessAnswer) => void) | undefined;
  /** Why nothing here may be changed (a managed document, a reader who is not an admin), or undefined. */
  held: string | undefined;
  /** The one line a read-only tab shows (the operator manages access), or undefined. */
  readOnly?: string | undefined;
  avatarOf: (handle: string) => AgentAvatar | null;
  /** Draw this agent alone, as its own page does. */
  only?: string | undefined;
  /** The integration's own key replacement, for the shared-credential notice. */
  onReplaceKey?: (() => void) | undefined;
  /** The gesture a person takes at the vendor for one seat (GitHub's create and install), where there is one. */
  stepFor?: ((handle: string) => ReactNode) | undefined;
  /** An agent's own setup at the integration, where it has a form of its own (an installed module's). */
  setupFor?: ((handle: string) => AgentSetup | null) | undefined;
  /** Why the vendor's list of scope entries could not be read (names may be missing), and the fix; said once. */
  scopeNote?: string | undefined;
  /** The agent the address names (`seat=`), and the sheet of its row it asks for (`do=`). */
  arrive?: AgentArrival | undefined;
  /**
   * Takes what the address asked for off it, by a replace: `do=` once the
   * sheet it opened closes or it cannot be opened, and `seat=` too for an
   * agent no row holds. So the address names what is on screen, and a link
   * asking for the same sheet again is a move the page hears.
   */
  settle?: ((drop: readonly ("seat" | "do")[]) => void) | undefined;
}

/** One agent's own setup, as its row draws it. */
export interface AgentSetup {
  /** The control that opens its form, or null where it can't be opened or asks nothing. */
  open: ReactNode;
  /** What is left for a person at the app, and what Crewlet keeps for the agent. */
  about: ReactNode;
}

/** One row of the table: one agent on one product. */
interface AccessRow {
  key: string;
  seat: AccessSeat;
  lane: Lane;
  saved: AccessSeatLane;
  want: AccessDesired;
  drafted: boolean;
  /** The agent's first product, where its name is drawn. */
  first: boolean;
  status: Status;
}

/** A row's sheet a link asks for (`do=`), in the words a refusal says it with. */
const SHEET_WORDS: Record<SeatLinkAction, string> = {
  identity: "identity",
  grant: "new grant",
  permissions: "permissions",
  scope: "scope",
  rotate: "credential rotation",
};

/** What the tab says of a link naming an agent no row holds. */
function noAgentWords(handle: string, integration: string): string {
  return `${integration} has no agent "${handle}", so the link opened nothing.`;
}

/** What an off agent's Access, scope and grants cells read, as one dash. */
const OFF_WORDS = "None while off";

/** A row whose agent is off and still in the company: its access cells hold nothing to show. */
function offRow(seat: AccessSeat, want: AccessDesired): boolean {
  return !want.enabled && !seat.departed;
}

/** The rail a row's status takes: the kit's three, and none for a row at rest. */
function toneOf(status: Status): DataGridRowTone | undefined {
  if (status.busy) return "info";
  return status.tone === "danger" || status.tone === "warning" ? status.tone : undefined;
}

/** The unsaved changes, in the kit's selection bar's words. `cleared` is said after a save as after Discard. */
const UNSAVED_WORDS = {
  count: (n: number) => (n === 1 ? "One change not saved" : `${n} changes not saved`),
  cleared: "No unsaved changes",
  clear: "Discard",
  label: "Unsaved changes",
};

function levelOptions(lane: Lane): SelectOption[] {
  // WHERE THE LIST COMES FROM is the menu's own heading; the empty level
  // (product access only) carries the vendor's note on what it then sees. A
  // multi-select has no empty row: choosing nothing is that level. A level the
  // connection cannot grant yet is offered disabled, saying why.
  const group = levelsHeading(lane);
  return lane.levels
    .filter((l) => !(lane.multiple && l.id === ""))
    .map((l) => ({
      value: l.id,
      label: menuName(l),
      ...(l.unavailable
        ? { description: l.unavailable, disabled: true }
        : l.note
          ? { description: l.note }
          : {}),
      group,
    }));
}

/**
 * `memo`, with stable props from its pages: an unchanged re-read of the
 * readings around it draws no row again.
 */
export const AgentsAccess = memo(function AgentsAccess({
  kind,
  name,
  data,
  reload,
  onAnswer,
  held,
  readOnly,
  avatarOf,
  only,
  onReplaceKey,
  stepFor,
  setupFor,
  scopeNote,
  arrive,
  settle,
}: AgentsAccessProps) {
  const [draft, setDraft] = useDraftState<AccessDraft>({});
  // WHICH ROWS ARE OPEN, by row key: the grid's expansion is controlled.
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => new Set());
  const [review, setReview] = useState(false);
  const [removing, setRemoving] = useState<{ seat: AccessSeat; lane: Lane } | null>(null);
  const [editing, setEditing] = useState<{ seat: AccessSeat; lane: Lane } | null>(null);
  const [scoping, setScoping] = useState<{ seat: AccessSeat; lane: Lane } | null>(null);
  const [rotating, setRotating] = useState<{ seat: AccessSeat; lane: Lane } | null>(null);
  const [granting, setGranting] = useState<{ seat: AccessSeat; lane: Lane } | null>(null);
  // THE HANDOFF IS HELD AS IT WAS OPENED, so the sheet keeps its robot and
  // role while the answer behind it moves on to In sync.
  const [handing, setHanding] = useState<{
    seat: AccessSeat;
    lane: Lane;
    handoff: Handoff;
  } | null>(null);
  // THE IDENTITY SHEET IS HELD AS IT WAS OPENED, so its steps stay put while
  // the answer behind it moves on; `checking` is the rows whose check runs.
  const [identifying, setIdentifying] = useState<{
    seat: AccessSeat;
    lane: Lane;
    identity: AccessIdentity;
    back: boolean;
    /** A file a plan step downloaded for this agent's sheet, held until it is saved. */
    handed: { held: HandedFile; file: File } | null;
  } | null>(null);
  /**
   * Open the agent's identity sheet; one its plan step's button opened takes
   * the file that step holds for it, and a replacement's never does.
   */
  const identify = (
    seat: AccessSeat,
    lane: Lane,
    identity: AccessIdentity,
    back: boolean,
    takes = false,
  ) => {
    const held = takes ? heldFile(kind, identitySlot(seat.handle, lane.key)) : null;
    setIdentifying({ seat, lane, identity, back, handed: null });
    if (!held) return;
    // THE FILE'S TEXT IS THE APP'S (`file.get` after a reload): the sheet takes
    // it once it answers, as if the person had chosen it.
    void readFile(held).then((text) => {
      if (text === null) return;
      fileFilled(held);
      setIdentifying((was) =>
        was?.seat.handle === seat.handle && was.lane.key === lane.key
          ? { ...was, handed: { held, file: new File([text], held.name) } }
          : was,
      );
    });
  };
  // EVERY ROW'S RUNNING CHECKS, so one finishing never clears another's.
  const [checking, setChecking] = useState<ReadonlySet<string>>(new Set());
  const [said, setSaid] = useState("");
  // A REFUSAL ABOUT ONE SEAT'S CONTROL, drawn beside that control until the
  // seat's draft changes.
  const [refusal, setRefusal] = useState<PlacedRefusal | null>(null);
  const uid = useId();
  const refusalId = (seat: AccessSeat, lane: Lane) => `${uid}-refused-${seat.handle}-${lane.key}`;
  /** The refusal about this seat's lane and one of these controls, or undefined. */
  const refusalAt = (seat: AccessSeat, lane: Lane, ...fields: PlacedRefusal["field"][]) =>
    refusal?.seat === seat.handle && refusal.lane === lane.key && fields.includes(refusal.field)
      ? refusal
      : undefined;
  /** What a control a refusal names carries: the refused mark, and the sentence that says why. */
  const refusedProps = (seat: AccessSeat, lane: Lane, ...fields: PlacedRefusal["field"][]) =>
    refusalAt(seat, lane, ...fields)
      ? { error: true, "aria-describedby": refusalId(seat, lane) }
      : {};
  // WHAT EACH SEAT'S LANE HAS IN FLIGHT, so its own buttons say so and the
  // rest of the table stays usable.
  const [pending, setPending] = useState<Record<string, Pending>>({});
  // INSTALL LINKS THE BROWSER WOULD NOT OPEN in a new tab, drawn as links.
  const [links, setLinks] = useState<Record<string, string>>({});
  const keyOf = (seat: AccessSeat, lane: Lane) => `${seat.handle}:${lane.key}`;
  const begin = (seat: AccessSeat, lane: Lane, what: Pending) =>
    setPending((p) => ({ ...p, [keyOf(seat, lane)]: what }));
  const end = (seat: AccessSeat, lane: Lane) =>
    setPending((p) => {
      const { [keyOf(seat, lane)]: _, ...rest } = p;
      return rest;
    });
  /** Draw a write's answer, or read again where the caller keeps none. */
  const adopt = (answer: AccessAnswer) => (onAnswer ? onAnswer(answer) : reload());

  const lanes = lanesOf(data);
  const seats = only ? data.seats.filter((s) => s.handle === only) : data.seats;
  const scoped = lanes.some((l) => l.scoped);
  const granted = lanes.some((l) => l.grants !== undefined);
  // A HELD TAB says why on each control; a read-only one draws no control at all.
  // A HOLD stops everything; a read-only document stops only what writes it.
  const locked = held !== undefined || readOnly !== undefined || data.syncing;

  const desiredOf = (seat: AccessSeat, lane: AccessLaneKey): AccessDesired =>
    wantOf(draft, seat, lane);

  let changes = 0;
  // A DRAFT THE ENGINE WOULD REFUSE is held at the review, with its reason.
  let refused: string | undefined;
  for (const seat of data.seats)
    for (const lane of lanes) {
      const d = draft[seat.handle]?.[lane.key];
      const saved = seat.lanes[lane.key];
      if (d && saved && !sameDesired(lane, d, saved.desired)) {
        changes++;
        refused ??= refusedLevel(lane, d) ?? refusedScope(lane, d, seat.name) ?? undefined;
      }
    }

  /**
   * One control's change to one seat's lane, made by the tab's update path
   * (`logic.ts`) over the draft as it stands: the banner's sentence goes, and
   * so does a refusal about that lane's controls.
   */
  const change = (seat: AccessSeat, lane: Lane, to: (d: AccessDraft) => AccessDraft) => {
    setSaid("");
    setRefusal((r) => (r?.seat === seat.handle && r.lane === lane.key ? null : r));
    setDraft(to);
  };

  // WHAT IS OPEN, for Ask Crewlet, to a reader who may change it here: every
  // control's value as the draft stands, each set through the update path its
  // control calls (`assistantDraft.ts`). A held or read-only tab has no draft
  // to tell. On an agent's own page, which draws a tab per integration, the
  // page gathers every tab into its one draft instead.
  const gathered = useContext(AccessDraftPartsContext);
  const part =
    held === undefined && readOnly === undefined && lanes.length > 0 && seats.length > 0
      ? accessDraftPart(
          { kind, name, syncing: data.syncing, lanes, seats },
          draft,
          writeTo(setDraft, {
            also: (next) => {
              setSaid("");
              // A REFUSAL ABOUT A LANE THE CHANGE MOVED goes, as it does when its
              // own control changes it. The engine names the lane by its key.
              const at = (d: AccessDraft, r: PlacedRefusal) => d[r.seat]?.[r.lane as AccessLaneKey];
              setRefusal((r) => (r && at(draft, r) !== at(next, r) ? null : r));
            },
          }),
        )
      : null;
  useAssistantDraft<AccessDraft>(
    gathered === null && part !== null ? accessDraft(part, data.revision) : null,
  );
  useAccessDraftPart(gathered, part);

  // THE TAB OPENS IN THE CLICK, so a popup blocker lets it through, and goes
  // to the link once the engine has minted it: single-use, so never stored.
  // A BLOCKED TAB is said, and the link drawn where the button was.
  const install = async (seat: AccessSeat, lane: Lane) => {
    const tab = window.open("", "_blank");
    begin(seat, lane, "install");
    try {
      const { url } = await accessApi.install(kind, seat.handle, lane.key);
      if (new URL(url).protocol !== "https:") throw new Error("The install link was not secure.");
      if (tab) {
        tab.opener = null;
        tab.location.href = url;
      } else {
        setLinks((l) => ({ ...l, [keyOf(seat, lane)]: url }));
      }
      setSaid("");
    } catch (err) {
      tab?.close();
      setSaid(refusalWords(err));
    } finally {
      end(seat, lane);
    }
  };

  const act = async (seat: AccessSeat, lane: Lane, action: AccessSeatAction) => {
    begin(seat, lane, action);
    try {
      // KEEP WRITES THE DOCUMENT, so it states the revision it read; a save
      // in between refuses it `revision_advanced`, and the tab reads again.
      const answer = await accessApi.act(
        kind,
        seat.handle,
        lane.key,
        action,
        action === "keep" ? data.revision : undefined,
      );
      setSaid("");
      setLinks((l) => {
        const { [keyOf(seat, lane)]: _, ...rest } = l;
        return rest;
      });
      adopt(answer);
    } catch (err) {
      setSaid(refusalWords(err));
      reload();
    } finally {
      end(seat, lane);
    }
  };

  // AN AGENT'S OWN IDENTITY, saved the one way (`lib/seatAccess/identitySave.ts`), which a
  // plan's own save of a downloaded key shares: the verdict and the tab as it now stands.
  const checkIdentity = async (
    seat: AccessSeat,
    lane: Lane,
    brought: AgentIdentityBrought,
  ): Promise<AgentIdentityVerdict> => {
    const key = keyOf(seat, lane);
    setChecking((s) => new Set(s).add(key));
    try {
      const { verdict, access } = await saveIdentity({ kind, seat, lane: lane.key }, brought);
      adopt(access);
      return verdictOf(verdict);
    } catch (err) {
      // NO VERDICT CAME BACK: the kit says the check did not finish, the tab
      // says why, and is read again in case the engine wrote part of it.
      setSaid(refusalWords(err));
      reload();
      throw err;
    } finally {
      setChecking((s) => {
        const next = new Set(s);
        next.delete(key);
        return next;
      });
    }
  };

  const useCompany = async (seat: AccessSeat, lane: Lane) => {
    begin(seat, lane, "retry");
    try {
      const { access } = await accessApi.useCompany(kind, seat.handle, lane.key);
      setSaid("");
      adopt(access);
    } catch (err) {
      setSaid(refusalWords(err));
      reload();
    } finally {
      end(seat, lane);
    }
  };

  // ONE ROW PER AGENT AND PRODUCT: Atlassian's agents have two, every other
  // integration's one. The agent is named on its first.
  const rows: AccessRow[] = seats.flatMap((seat) =>
    lanes.flatMap((lane, i) => {
      const saved = seat.lanes[lane.key];
      if (!saved) return [];
      const want = desiredOf(seat, lane.key);
      const drafted = !sameDesired(lane, want, saved.desired);
      return [
        {
          key: `${seat.handle}:${lane.key}`,
          seat,
          lane,
          saved,
          want,
          drafted,
          first: i === 0 || !lanes.slice(0, i).some((l) => seat.lanes[l.key]),
          status: statusOf(lane, saved, drafted),
        },
      ];
    }),
  );

  // WHAT A ROW'S OWN CONTROLS OFFER NOW, each decided once: for the control
  // that draws it, and for an address that asks for it (`do=`).
  const shut = (seat: AccessSeat) => locked || seat.departed === true;
  const identityOf = ({ seat, saved }: AccessRow) =>
    saved.identity && saved.desired.enabled && !seat.departed ? saved.identity : undefined;
  const identityHeld = (row: AccessRow) =>
    held ??
    readOnly ??
    (data.syncing
      ? "A sync of this integration is running"
      : pending[row.key] !== undefined
        ? "Waiting for the last change"
        : undefined);
  const editsPermissions = ({ seat, lane, want }: AccessRow) =>
    !offRow(seat, want) &&
    !managedOutside(lane) &&
    !readOnly &&
    lane.levels.length === 0 &&
    Boolean(lane.permissions);
  const editsScope = ({ seat, lane, want }: AccessRow) =>
    Boolean(laneWords(lane.key).scope) &&
    Boolean(lane.scoped) &&
    !managedOutside(lane) &&
    !offRow(seat, want) &&
    scopeApplies(lane, want) &&
    !readOnly &&
    !scopeUnavailable(lane, want.scope);
  const grantsShown = ({ seat, lane, want }: AccessRow) =>
    lane.grants !== undefined && !offRow(seat, want);
  // ONE CONTROL FOR ONE ACTION: where the box offers Replace identity, the
  // details offer no rotate beside it.
  const detailActions = (row: AccessRow) =>
    availableActions(row.lane, row.saved, held !== undefined, data.syncing).filter(
      (a) => !(a === "rotate" && identityOf(row)?.offered),
    );
  const offers = (row: AccessRow): ReadonlySet<SeatLinkAction> => {
    const out = new Set<SeatLinkAction>();
    const identity = identityOf(row);
    if (identity?.guide && identityActs(identity) && identityHeld(row) === undefined)
      out.add("identity");
    if (!shut(row.seat)) {
      if (grantsShown(row)) out.add("grant");
      if (editsPermissions(row)) out.add("permissions");
      if (editsScope(row)) out.add("scope");
    }
    if (detailActions(row).includes("rotate") && pending[row.key] === undefined) out.add("rotate");
    return out;
  };
  // A ROW THAT MAY OFFER A SHEET SOON: a sync or one of its own writes is running.
  const waitsToOffer = (row: AccessRow) => data.syncing || pending[row.key] !== undefined;
  /** Why a link's sheet cannot open on `row`, in a sentence the tab says. */
  const notOfferedWords = (row: AccessRow, action: SeatLinkAction) => {
    const reason =
      held ??
      readOnly ??
      (row.seat.departed
        ? `${row.seat.name} has left the company`
        : action === "identity"
          ? `There is nothing to set up for it now`
          : `This agent's row does not offer it now`);
    return `${row.seat.name}'s ${SHEET_WORDS[action]} could not be opened. ${asSentence(reason)}`;
  };
  const onAction = (row: AccessRow, a: SeatAction) => {
    const identity = identityOf(row);
    // A NEW CREDENTIAL A PERSON MAKES AT THE VENDOR opens its sheet at the
    // hand-in; every other lane rotates by itself.
    if (a === "rotate" && identity?.offered && identity.guide) {
      identify(row.seat, row.lane, identity, true);
      return;
    }
    const handoff = a === "rotate" ? rotateHandoffOf(row.lane, row.saved) : undefined;
    if (handoff) setHanding({ seat: row.seat, lane: row.lane, handoff });
    else if (a === "rotate") setRotating({ seat: row.seat, lane: row.lane });
    else setRemoving({ seat: row.seat, lane: row.lane });
  };
  /** Open the sheet of one of the row's own actions; `linked` is a link's arrival (a plan step's). */
  const openSheet = (row: AccessRow, action: SeatLinkAction, linked = false) => {
    const { seat, lane } = row;
    if (linked) linkedSheet.current = true;
    const identity = identityOf(row);
    if (action === "identity" && identity) identify(seat, lane, identity, false, linked);
    else if (action === "grant") setGranting({ seat, lane });
    else if (action === "permissions") setEditing({ seat, lane });
    else if (action === "scope") setScoping({ seat, lane });
    else if (action === "rotate") onAction(row, "rotate");
  };

  // THE AGENT THE ADDRESS NAMES: its row opened and marked, then brought into
  // view and focused, once per agent. THE SHEET IT ASKS FOR (`do=`) opens
  // once the row offers it: at once, after a sync or a write in flight ends,
  // or never, which is said and taken off the address. A sheet a link opened
  // takes `do=` off the address when it closes, so the address names what is
  // on screen and the next link asking for it is a move this page hears. An
  // agent no row holds is said, and taken off the address.
  const box = useRef<HTMLDivElement>(null);
  const [arrived, setArrived] = useState<{ key: string } | null>(null);
  const [asking, setAsking] = useState<{ key: string; action: SeatLinkAction } | null>(null);
  const seatFor = useRef("");
  const actionFor = useRef("");
  const focusedFor = useRef<typeof arrived>(null);
  const linkedSheet = useRef(false);
  const wantSeat = arrive && !only ? arrive.seat : null;
  const wantAction = arrive && !only ? arrive.action : null;
  useEffect(() => {
    if (wantSeat === null) {
      seatFor.current = "";
      actionFor.current = "";
    } else {
      const own = rows.filter((r) => r.seat.handle === wantSeat);
      if (own.length === 0) {
        if (seatFor.current !== `missing:${wantSeat}`) {
          seatFor.current = `missing:${wantSeat}`;
          setSaid(noAgentWords(wantSeat, name));
          settle?.(["seat", "do"]);
        }
        return;
      }
      if (seatFor.current !== wantSeat) {
        seatFor.current = wantSeat;
        actionFor.current = "";
        const row = (wantAction && own.find((r) => offers(r).has(wantAction))) || own[0]!;
        setOpened((was) => new Set(was).add(row.key));
        setArrived({ key: row.key });
      }
      if (wantAction === null) actionFor.current = "";
      else if (actionFor.current !== wantAction) {
        const row = own.find((r) => offers(r).has(wantAction));
        if (row) {
          actionFor.current = wantAction;
          setOpened((was) => new Set(was).add(row.key));
          setArrived((was) => (was?.key === row.key ? was : { key: row.key }));
          setAsking({ key: row.key, action: wantAction });
        } else if (!own.some(waitsToOffer)) {
          actionFor.current = wantAction;
          setSaid(notOfferedWords(own[0]!, wantAction));
          settle?.(["do"]);
        }
      }
    }
    if (arrived && focusedFor.current !== arrived) {
      const el = box.current?.querySelector<HTMLElement>('[role="row"][aria-current="true"]');
      if (!el || !rows.some((r) => r.key === arrived.key)) return;
      focusedFor.current = arrived;
      reveal(el);
      // FOCUSED BEFORE THE SHEET OPENS, so closing it hands focus back to the row.
      el.querySelector<HTMLElement>("button[aria-expanded]")?.focus({ preventScroll: true });
    }
    if (asking) {
      const row = rows.find((r) => r.key === asking.key);
      setAsking(null);
      if (row && offers(row).has(asking.action)) openSheet(row, asking.action, true);
    }
  });
  // A SHEET A LINK OPENED takes its `do=` off the address once it closes.
  const sheetOpen = Boolean(
    identifying || granting || editing || scoping || rotating || handing || removing,
  );
  useEffect(() => {
    if (sheetOpen || !linkedSheet.current) return;
    linkedSheet.current = false;
    settle?.(["do"]);
  }, [sheetOpen, settle]);
  const marked = (row: AccessRow) => arrived?.key === row.key && wantSeat === row.seat.handle;

  // ONE ORDER OVER WHAT THE CLIENT HOLDS WHOLE: every agent is in the answer,
  // so Agent and Status sort here. Not across two products (Atlassian), whose
  // rows for one agent must stay together under its name.
  const sortable = lanes.length === 1 && !only;
  const whoWord = only ? "Product" : "Agent";
  const scopeWord = laneWords(lanes.find((l) => l.scoped)?.key ?? "").scope?.noun ?? "Scope";
  const columns: Record<string, DataGridColumn<AccessRow>> = {
    who: {
      key: "who",
      header: whoWord,
      label: whoWord,
      // CAPPED AND WRAPPING, so a long seat name takes two lines rather than
      // pushing the access, scope and status columns past the edge.
      ...(only ? {} : { width: "minmax(10rem, 18rem)", overflow: "wrap" as const }),
      ...(sortable ? { sortValue: ({ seat }: AccessRow) => seat.name.toLowerCase() } : {}),
      cell: ({ seat, lane, first }) =>
        only ? (
          <span className="agent-access-name">{lane.name}</span>
        ) : first ? (
          <span className="agent-access-who">
            <SeatAvatar
              name={seat.name}
              kind="agent"
              avatar={avatarOf(seat.handle)}
              size="sm"
              decorative
            />
            <span className="agent-access-name">
              <span>{seat.name}</span>
              <span className="t-caption mono">{handleLabel(seat.handle)}</span>
            </span>
          </span>
        ) : null,
    },
    product: { key: "product", header: "Product", shrink: true, cell: ({ lane }) => lane.name },
    on: {
      key: "on",
      header: "On",
      shrink: true,
      cell: ({ seat, lane, want }) => (
        <>
          {readOnly ? (
            <span className="agent-access-quiet">{want.enabled ? "On" : "Off"}</span>
          ) : (
            <Switch
              label={<VisuallyHidden>{`${seat.name} on ${lane.name}`}</VisuallyHidden>}
              checked={want.enabled}
              disabled={locked || seat.departed}
              title={held}
              onCheckedChange={(checked) =>
                change(seat, lane, (d) => withEnabled(d, seat, lane, checked))
              }
            />
          )}
        </>
      ),
    },
    access: {
      key: "access",
      header: "Access",
      floor: "9rem",
      drop: 2,
      cell: (row) => {
        const { seat, lane, want } = row;
        // AN OFF AGENT HOLDS NO ACCESS, so its row says none rather than the
        // level it would get once on, which read as access it has now.
        if (offRow(seat, want)) return <EmptyValue label={OFF_WORDS} />;
        return (
          <>
            {editsPermissions(row) ? (
              <Inline gap={1}>
                <span title={permissionWords(lane, want.permissions)}>
                  {permissionCount(lane, want.permissions)}
                </span>
                <IconButton
                  size="sm"
                  variant="ghost"
                  icon={<PencilGlyph size="sm" />}
                  label={`Edit ${seat.name}'s ${lane.name} permissions`}
                  title={permissionWords(lane, want.permissions)}
                  disabled={shut(seat)}
                  aria-describedby={
                    refusalAt(seat, lane, "permissions") ? refusalId(seat, lane) : undefined
                  }
                  onClick={() => setEditing({ seat, lane })}
                />
              </Inline>
            ) : managedOutside(lane) ? (
              <span className="agent-access-quiet">{MANAGED_OUTSIDE}</span>
            ) : readOnly ? (
              <span className="agent-access-quiet">
                {lane.permissions
                  ? permissionCount(lane, want.permissions)
                  : (laneWords(lane.key).fixed ?? levelName(lane, want.level))}
              </span>
            ) : lane.multiple && lane.levels.length > 0 ? (
              <Select
                size="sm"
                width="full"
                multiple
                ariaLabel={`${seat.name}'s ${lane.name} permissions`}
                {...refusedProps(seat, lane, "level")}
                value={levelIds(want.level)}
                options={levelOptions(lane)}
                disabled={locked || seat.departed}
                placeholder={levelName(lane, "")}
                onChange={(v) => {
                  const level = joinLevels(lane, (Array.isArray(v) ? v : [v]).map(String));
                  change(seat, lane, (d) => withLevel(d, seat, lane, level));
                }}
                renderMultiLabel={(sel) =>
                  levelSummary(lane, sel.map((x) => String(x.value)).join(" "))
                }
              />
            ) : lane.levels.length > 0 ? (
              <Select
                size="sm"
                width="full"
                ariaLabel={`${seat.name}'s ${lane.name} access`}
                {...refusedProps(seat, lane, "level")}
                value={want.level ?? ""}
                options={levelOptions(lane)}
                placeholder="Choose one"
                disabled={locked || seat.departed}
                onChange={(v) => change(seat, lane, (d) => withLevel(d, seat, lane, String(v)))}
              />
            ) : laneWords(lane.key).fixed ? (
              <span className="agent-access-quiet">{laneWords(lane.key).fixed}</span>
            ) : null}
          </>
        );
      },
    },
    scope: {
      key: "scope",
      header: scopeWord,
      label: scopeWord,
      // ROOM FOR THE LONGEST EMPTY WORDS ("All installed repositories") AND
      // THE CONTROL BESIDE THEM, on one line.
      floor: "14rem",
      drop: 1,
      cell: (row) => {
        const { seat, lane, want } = row;
        const words = laneWords(lane.key).scope;
        if (!words || !lane.scoped || managedOutside(lane)) return null;
        if (offRow(seat, want)) return <EmptyValue label={OFF_WORDS} />;
        if (!scopeApplies(lane, want)) return null;
        const label = `${seat.name}'s ${lane.name} ${words.noun.toLowerCase()}`;
        const held = want.scope ?? [];
        // THE CHOICE, READ-ONLY, ON ONE LINE: the first entry as a chip and
        // the rest as a count that names them, or the lane's words for none.
        const names = held.map((id) => scopeLabel(lane, id));
        const rest = names.slice(1);
        // EACH NAME WITH ITS IDS, the chip's on hover and the rest's in the count's.
        const titled = held.map((id, i) =>
          [names[i], scopeQuiet(lane, id)].filter(Boolean).join(" · "),
        );
        const shown =
          names.length === 0 ? (
            <span className="agent-access-quiet">{words.empty}</span>
          ) : (
            <>
              {/* AN INLINE OF ITS OWN, whose minimum width is none where a
                  flex item's is its content, so a long name ends in an
                  ellipsis and the count and the control keep their line. */}
              <Inline>
                <Tag appearance="outline" size="xs" title={titled[0]}>
                  {names[0]}
                </Tag>
              </Inline>
              {rest.length > 0 && (
                <ListOverflow
                  size="xs"
                  noun={{ one: words.singular, other: words.noun.toLowerCase() }}
                  items={rest.map((name, i) => (
                    <Tag key={`${i}:${name}`} appearance="outline" size="xs" title={titled[i + 1]}>
                      {name}
                    </Tag>
                  ))}
                />
              )}
            </>
          );
        // CHANGED IN A DIALOG, as permissions are: a pencil where entries are
        // chosen, a plus where none is yet.
        if (editsScope(row))
          return (
            <Inline gap={1}>
              {shown}
              <IconButton
                size="sm"
                variant="ghost"
                icon={held.length > 0 ? <PencilGlyph size="sm" /> : <PlusGlyph size="sm" />}
                label={`${held.length > 0 ? "Edit" : "Choose"} ${label}`}
                disabled={shut(seat)}
                aria-describedby={
                  refusalAt(seat, lane, "scope") ? refusalId(seat, lane) : undefined
                }
                onClick={() => setScoping({ seat, lane })}
              />
            </Inline>
          );
        const unavailable = scopeUnavailable(lane, want.scope);
        if (readOnly || !unavailable) return <Inline gap={1}>{shown}</Inline>;
        return (
          <span className="agent-access-quiet">
            {unavailable.words}
            {unavailable.link && (
              <>
                {". "}
                <Link href={unavailable.link.href} external size="inherit">
                  {unavailable.link.label}
                </Link>
              </>
            )}
          </span>
        );
      },
    },
    grants: {
      key: "grants",
      header: "Grants",
      label: "Grants beside the level",
      floor: "12rem",
      drop: 2,
      cell: (row) => {
        const { seat, lane, want } = row;
        return lane.grants === undefined ? null : !grantsShown(row) ? (
          <EmptyValue label={OFF_WORDS} />
        ) : (
          <GrantsCell
            seat={seat}
            lane={lane}
            want={want}
            disabled={shut(seat)}
            onRemove={(i) => change(seat, lane, (d) => withoutGrant(d, seat, lane, i))}
            onAdd={() => setGranting({ seat, lane })}
          />
        );
      },
    },
    status: {
      key: "status",
      header: "Status",
      // ITS WHOLE WORDS, as the agents grid of a service keeps its state.
      width: "max-content",
      ...(sortable ? { sortValue: ({ status }: AccessRow) => statusRank(status) } : {}),
      cell: ({ status }) => (
        <Tag
          size="sm"
          variant={status.tone}
          appearance={status.outline ? "outline" : "soft"}
          leadingIcon={status.busy ? <Spinner size="em" /> : undefined}
        >
          {status.label}
        </Tag>
      ),
    },
  };
  const order = [
    "who",
    ...(lanes.length > 1 && !only ? ["product"] : []),
    "on",
    ...(lanes.some(choosesAccess) ? ["access"] : []),
    ...(scoped ? ["scope"] : []),
    ...(granted ? ["grants"] : []),
    "status",
  ];

  if (lanes.length === 0 || seats.length === 0) {
    return (
      <p className="t-caption">
        {only
          ? `This agent has no access to manage on ${name}.`
          : `No agent to show on ${name} yet.`}
      </p>
    );
  }

  const withoutTool = seats.filter((s) =>
    Object.values(s.lanes).some((l) => l.tool === "no_server"),
  );

  return (
    <div className="agent-access" ref={box}>
      {readOnly && <p className="t-caption">{readOnly}</p>}
      {data.notice && !only && (
        <Callout
          variant={data.notice.tone}
          title={data.notice.title}
          action={
            data.notice.replace_key && onReplaceKey ? (
              <Button
                size="small"
                variant="primary"
                leadingIcon={<KeyGlyph size="sm" />}
                onClick={onReplaceKey}
              >
                Replace key
              </Button>
            ) : undefined
          }
        >
          {data.notice.body}
        </Callout>
      )}
      {withoutTool.length > 0 && (
        <Callout
          variant="warning"
          title={`No ${name} tool for ${only ? "this agent" : "its agents"}`}
        >
          {`${withoutTool.map((s) => s.name).join(", ")} ${withoutTool.length === 1 ? "has" : "have"} an account at ${name} and nothing to use it with: ${noToolRemedy(lanes[0]!)}`}
        </Callout>
      )}

      {scoped && scopeNote && (
        <p className="t-caption agent-access-quiet">{asSentence(scopeNote)}</p>
      )}

      {/* ONE KEY PER INTEGRATION: an agent's Access tab draws a grid for each
          integration it reaches, and one shared `access` key re-sorted them all. */}
      <DataGrid<AccessRow>
        name={`access-${kind}`}
        rows={rows}
        rowKey={(row) => row.key}
        aria-label={only ? `Access on ${name}` : `Agents on ${name}`}
        columns={order.map((key) => columns[key]!)}
        rowTone={(row) => toneOf(row.status)}
        isSelected={marked}
        expansion={{
          isExpanded: (row) => opened.has(row.key),
          onToggle: (row) =>
            setOpened((was) => {
              const next = new Set(was);
              if (!next.delete(row.key)) next.add(row.key);
              return next;
            }),
          label: (row, isOpen) =>
            `${isOpen ? "Hide" : "Show"} ${row.seat.name}'s ${row.lane.name} details`,
          // EVERY ROW OPENS: an off agent's own box says what turning it on does.
          canExpand: () => true,
          render: (row) => {
            const identity = identityOf(row);
            return (
              <Details
                lane={row.lane}
                seat={row.seat}
                saved={row.saved}
                identity={
                  identity ? (
                    <IdentityBox
                      seat={row.seat}
                      vendor={row.lane.name}
                      identity={identity}
                      checking={checking.has(row.key)}
                      held={identityHeld(row)}
                      onSetUp={() => openSheet(row, "identity")}
                      onUseCompany={() => void useCompany(row.seat, row.lane)}
                    />
                  ) : undefined
                }
                setup={row.seat.departed ? null : (setupFor?.(row.seat.handle) ?? null)}
                actions={detailActions(row)}
                pending={pending[row.key]}
                onAction={(a) => onAction(row, a)}
              />
            );
          },
        }}
        rowAccessory={(row) => {
          // NOTHING TO SAY IS NO ROW: the message is read here, not handed to
          // a component that might draw nothing, because an element is never
          // null and every row grew an empty accessory row under it.
          const message = row.drafted
            ? null
            : laneMessage({
                lane: row.lane,
                seat: row.seat,
                saved: row.saved,
                syncing: data.syncing,
                held,
                readOnly: readOnly !== undefined,
                step: stepFor?.(row.seat.handle),
                setup: setupFor?.(row.seat.handle)?.open ?? null,
                pending: pending[row.key],
                link: links[row.key],
                onAct: (a) => void act(row.seat, row.lane, a),
                onInstall: () => void install(row.seat, row.lane),
                onHandoff: (handoff) => setHanding({ seat: row.seat, lane: row.lane, handoff }),
                onRemove: () => setRemoving({ seat: row.seat, lane: row.lane }),
              });
          const hint = emptyScopeHint(row.lane, row.want) ?? productOnlyNote(row.lane, row.want);
          const placed = refusalAt(row.seat, row.lane, "level", "permissions", "scope");
          const ceiling = row.seat.departed
            ? null
            : ceilingNote(row.lane, row.want, row.saved.observed);
          return message || hint || placed || ceiling ? (
            <div className="agent-access-under">
              {message}
              {placed && (
                <p
                  id={refusalId(row.seat, row.lane)}
                  className="t-caption agent-access-refused"
                  role="alert"
                >
                  {placed.words}
                </p>
              )}
              {hint && <p className="t-caption">{hint}</p>}
              {ceiling && <p className="t-caption">{ceiling}</p>}
            </div>
          ) : null;
        }}
      />

      {said && (
        <Callout variant="danger" live="polite">
          {said}
        </Callout>
      )}

      {/* THE KIT'S STICKY BAR, which docks to the foot on a phone and says the
          count as it changes: what is drafted, Discard, and the review. */}
      {!readOnly && (
        <SelectionBar
          count={changes}
          onClear={() => {
            setDraft({});
            setRefusal(null);
          }}
          labels={UNSAVED_WORDS}
        >
          <Button
            size="small"
            variant="primary"
            disabledReason={refused}
            onClick={() => {
              if (!refused) setReview(true);
            }}
          >
            Review changes
          </Button>
        </SelectionBar>
      )}

      {review && (
        <ReviewDialog
          kind={kind}
          name={name}
          data={data}
          draft={draft}
          avatarOf={avatarOf}
          onClose={() => setReview(false)}
          onSaved={(answer) => {
            setDraft({});
            setReview(false);
            adopt(answer);
          }}
          // A DOCUMENT THAT MOVED (a save refused as stale, or a plan drawn
          // from a newer revision) keeps the draft and reads again; the review
          // plans it again against the revision that came back.
          onStale={reload}
          // A REFUSAL ABOUT A SEAT ON THIS TABLE is drawn beside its control;
          // one about a seat the table does not show is said in the banner.
          onRefused={(r) => {
            setReview(false);
            if (rows.some((row) => row.seat.handle === r.seat && row.lane.key === r.lane))
              setRefusal(r);
            else setSaid(r.words);
          }}
        />
      )}
      {granting && (
        <AddGrantDialog
          seat={granting.seat}
          lane={granting.lane}
          onAdd={(grant) =>
            change(granting.seat, granting.lane, (d) =>
              withGrant(d, granting.seat, granting.lane, grant),
            )
          }
          onClose={() => setGranting(null)}
        />
      )}
      {editing && (
        <PermissionsDialog
          seat={editing.seat}
          lane={editing.lane}
          want={desiredOf(editing.seat, editing.lane.key)}
          onChange={(perm, value) =>
            change(editing.seat, editing.lane, (d) =>
              withPermission(d, editing.seat, editing.lane, perm, value),
            )
          }
          onClose={() => setEditing(null)}
        />
      )}
      {scoping && (
        <ScopeDialog
          seat={scoping.seat}
          lane={scoping.lane}
          want={desiredOf(scoping.seat, scoping.lane.key)}
          refused={refusalAt(scoping.seat, scoping.lane, "scope")?.words}
          note={scopeNote && asSentence(scopeNote)}
          onChange={(scope) =>
            change(scoping.seat, scoping.lane, (d) =>
              withScope(d, scoping.seat, scoping.lane, scope),
            )
          }
          onClose={() => setScoping(null)}
        />
      )}
      {removing && (
        <RemoveDialog
          name={name}
          seat={removing.seat}
          lane={removing.lane}
          onClose={() => setRemoving(null)}
          onRemove={async () => {
            await act(removing.seat, removing.lane, "remove");
            setRemoving(null);
          }}
        />
      )}
      {handing && (
        <HandoffSheet
          seat={handing.seat}
          lane={handing.lane}
          handoff={handing.handoff}
          onClose={() => setHanding(null)}
          onPaste={async (token) => {
            const { verdict, access } = await accessApi.credential(
              kind,
              handing.seat.handle,
              handing.lane.key,
              token,
            );
            adopt(access);
            return verdict;
          }}
          onCheck={() => void act(handing.seat, handing.lane, "done")}
          refusal={refusalParts}
        />
      )}
      {identifying && identifying.identity.guide && (
        <IdentitySheet
          seat={identifying.seat}
          identity={identifying.identity}
          guide={identifying.identity.guide}
          startAtBack={identifying.back}
          handed={
            identifying.handed ? { file: identifying.handed.file, from: "your browser" } : undefined
          }
          onClose={() => setIdentifying(null)}
          onCheck={async (brought) => {
            const verdict = await checkIdentity(identifying.seat, identifying.lane, brought);
            // SAVED AND CHECKED AS HANDED: the app drops its own copy, and keeps
            // it where the person chose another file.
            const handed = identifying.handed;
            if (handed) settleHanded(handed.held, brought.file, handed.file, verdict.ok);
            return verdict;
          }}
        />
      )}
      {rotating && (
        <RotateDialog
          seat={rotating.seat}
          lane={rotating.lane}
          onClose={() => setRotating(null)}
          onRotate={async () => {
            await act(rotating.seat, rotating.lane, "rotate");
            setRotating(null);
          }}
        />
      )}
    </div>
  );
});

/** The action a seat's lane has in flight, if any, for its buttons' pending state. */
type Pending = AccessSeatAction | "install" | undefined;

/**
 * What a lane is waiting on, under its row: a seat that left, a refusal, an
 * account turned off at the vendor by hand, a change made there, or a step
 * only a person can take. Null where it waits on nothing, so the row under it
 * is not drawn at all. A plain function of the lane, holding no state.
 */
function laneMessage({
  lane,
  seat,
  saved,
  syncing,
  held,
  readOnly,
  step,
  setup,
  pending,
  link,
  onAct,
  onInstall,
  onRemove,
  onHandoff,
}: {
  lane: Lane;
  seat: AccessSeat;
  saved: AccessSeatLane;
  syncing: boolean;
  held: string | undefined;
  /** The operator writes the document: Keep, which would write it, is not offered. */
  readOnly: boolean;
  step: ReactNode;
  /** Opens the agent's own form ([AgentSetup.open]). */
  setup: ReactNode;
  pending: Pending;
  /** An install link the browser would not open in a new tab, drawn as a link instead. */
  link: string | undefined;
  onAct: (action: "retry" | "keep" | "restore" | "done" | "release") => void;
  onInstall: () => void;
  onRemove: () => void;
  /** Opens the Set up sheet, where only a person can make the seat's account at the vendor. */
  onHandoff: (handoff: Handoff) => void;
}): ReactNode {
  if (syncing && saved.plan.length > 0) return null;
  const busy = held !== undefined;
  const keep = !busy && !readOnly;
  const o = saved.observed;
  const signsIn = laneWords(lane.key).signsIn;
  const press = (
    action: "retry" | "keep" | "restore" | "done" | "release",
    label: ReactNode,
    quiet = false,
  ) => (
    <Button
      size="small"
      variant={quiet ? "ghost" : "secondary"}
      loading={pending === action}
      disabled={pending !== undefined && pending !== action}
      onClick={() => onAct(action)}
    >
      {label}
    </Button>
  );
  // WHERE A PERSON ACTS AT THE VENDOR is the engine's to say, step by step.
  const at = (url: string | undefined) =>
    url ? (
      <ButtonLink size="small" variant="ghost" href={url} external>
        Open {lane.name}
      </ButtonLink>
    ) : null;
  let body: ReactNode = null;
  if (seat.departed) {
    body = (
      <Callout
        variant="warning"
        title={`${seat.name} left the company`}
        action={
          busy || !o.exists || signsIn ? undefined : (
            <Button
              size="small"
              variant="secondary"
              loading={pending === "remove"}
              disabled={pending !== undefined && pending !== "remove"}
              onClick={onRemove}
            >
              Remove account
            </Button>
          )
        }
      >
        {signsIn
          ? FORGETS
          : o.exists
            ? `Its account at ${lane.name} is kept until you remove it.`
            : `It has no account at ${lane.name}.`}
      </Callout>
    );
  } else if (saved.sync?.outcome === "failed" && saved.sync.error) {
    body = (
      <Callout
        variant="danger"
        title={`${lane.name} refused the last sync`}
        action={
          <span className="agent-access-actions">
            {setup}
            {!busy && press("retry", "Retry")}
            {at(saved.sync.error.action_url)}
            {keep &&
              saved.desired.level !== o.level &&
              o.level &&
              press("keep", `Keep ${levelName(lane, o.level)}`, true)}
          </span>
        }
      >
        <p>{saved.sync.error.said}</p>
        <p>{saved.sync.error.remedy}</p>
      </Callout>
    );
  } else if (
    // TURNED OFF AT THE VENDOR BY HAND (D3): the engine plans nothing for it,
    // and leaves the seat off until somebody decides, so this is read off the
    // account alone.
    saved.desired.enabled &&
    o.exists &&
    !o.enabled &&
    o.disabled_by === "hand"
  ) {
    const at = o.changed_by_hand_at;
    body = (
      <Callout
        variant="warning"
        title={
          <>
            Turned off at {lane.name}
            {at && (
              <>
                {" "}
                <Clocked text={(now) => ago(at, now, { clock: true })} />
              </>
            )}{" "}
            by somebody else
          </>
        }
        action={
          busy ? undefined : (
            <span className="agent-access-actions">
              {press("restore", "Turn back on")}
              {keep && press("keep", "Keep off", true)}
            </span>
          )
        }
      >
        Crewlet leaves {seat.name} off until you decide, in case that was deliberate.
        {keep && " Keep off turns it off here too."}
      </Callout>
    );
  } else if (o.changed_by_hand_at && saved.plan.length > 0) {
    const at = o.changed_by_hand_at;
    const levelMoved = saved.desired.level !== o.level;
    body = (
      <Callout
        variant="warning"
        title={
          <>
            Changed at {lane.name} <Clocked text={(now) => ago(at, now, { clock: true })} />
          </>
        }
        action={
          busy ? undefined : (
            <span className="agent-access-actions">
              {press("restore", "Restore now")}
              {keep && press("keep", `Keep ${lane.name}'s setting`, true)}
            </span>
          )
        }
      >
        {lane.name} shows {levelMoved ? accessWords(lane, o) : scopeWords(lane, o.scope)}, and
        Crewlet&apos;s setting is{" "}
        {levelMoved ? levelName(lane, saved.desired.level) : scopeWords(lane, saved.desired.scope)}.
        {keep
          ? ` The next sync restores Crewlet's setting unless you keep ${lane.name}'s.`
          : " The next sync restores Crewlet's setting."}
      </Callout>
    );
  } else if (saved.desired.enabled && (o.retired?.length ?? 0) > 0) {
    // AN OLD CREDENTIAL STILL WORKS AT THE VENDOR, which only a person can
    // delete there: each by the label the vendor shows and when it was made,
    // in place of the wait that repeats it every pass, and cleared on its own
    // once the vendor shows it gone.
    const retired = o.retired!;
    const words = laneWords(lane.key).retired ?? RETIRED_GENERIC;
    const one = retired.length === 1;
    body = (
      <Callout
        variant="warning"
        title={
          one
            ? `${words.one} still works at ${lane.name}`
            : `${retired.length} ${words.many} still work at ${lane.name}`
        }
        action={
          <span className="agent-access-actions">
            {at(saved.sync?.error?.action_url ?? lane.action_url)}
            {!busy && press("done", "Done, check again", true)}
          </span>
        }
      >
        {retired.map((r) => (
          <p key={r.label}>
            <InlineCode>{r.label}</InlineCode>
            {r.since && `, created ${fmtDate(r.since)}`}
          </p>
        ))}
        <p>{`Delete ${one ? "it" : "them"} at ${lane.name}. Crewlet notices once ${one ? "it is" : "they are"} gone.`}</p>
      </Callout>
    );
  } else if (
    saved.sync?.outcome === "waiting" ||
    (!saved.sync && saved.plan.some((s) => s.by === "you"))
  ) {
    // A WAIT IS ONE SENTENCE OF WHAT TO DO, in the sync's own words where it
    // recorded them, else the step it stopped at; the buttons beside it are
    // where and how to say it is done. The plan is read only before any sync
    // ran.
    const error = saved.sync?.error;
    const waiting = saved.sync
      ? saved.sync.steps.find((s) => s.by === "you" && !s.done)
      : saved.plan.find((s) => s.by === "you");
    const todo = error?.said || waiting?.text;
    if (!todo) return null;
    const install = laneWords(lane.key).install;
    // KEEPING THE ACCOUNT AT THE VENDOR IS THE PERSON'S CHOICE on the wait to
    // delete it there, where the lane allows it; Crewlet records it rather
    // than waits on.
    const release =
      error?.step === "remove" && lane.releasable
        ? (laneWords(lane.key).release ?? `Keep the account at ${lane.name}`)
        : undefined;
    // A HANDOFF IS ONE BUTTON THAT OPENS ITS SHEET, which holds the vendor's
    // page, the account to make and the paste; nothing to check again here.
    // AN IDENTITY THE AGENT'S BOX SETS UP is waited on there, by its sheet.
    if (saved.identity?.offered && handoffOf(lane, saved)) return null;
    const handoff = busy ? undefined : handoffOf(lane, saved);
    const control = handoff ? (
      <HandoffButton handoff={handoff} onOpen={() => onHandoff(handoff)} />
    ) : (
      (setup ?? step)
    );
    const where = at(error?.action_url ?? waiting?.action_url);
    body = (
      <Callout
        variant="warning"
        title="Waiting on a person"
        action={
          <span className="agent-access-actions">
            {control ??
              where ??
              (link ? (
                <ButtonLink size="small" variant="secondary" href={link} external>
                  Open the install page
                </ButtonLink>
              ) : !busy && install ? (
                <Button
                  size="small"
                  variant="secondary"
                  loading={pending === "install"}
                  disabled={pending !== undefined && pending !== "install"}
                  onClick={onInstall}
                >
                  {install}
                </Button>
              ) : null)}
            {!busy && !control && press("done", "Done, check again", true)}
            {!busy && release && press("release", release, true)}
          </span>
        }
      >
        <p>{asSentence(todo)}</p>
        {link && <p>Your browser kept the install page from opening in a new tab.</p>}
      </Callout>
    );
  }
  return body;
}

/** What the Set up sheet opens on, as the button that opens it. */
function handoffLabel(handoff: Handoff): string {
  if (handoff.step === "create") return "Set up";
  if (handoff.step === "rerole") return "Fix the role";
  return handoff.renew ? "Paste a new token" : "Paste its token";
}

function HandoffButton({ handoff, onOpen }: { handoff: Handoff; onOpen: () => void }) {
  return (
    <Button size="small" variant="primary" onClick={onOpen}>
      {handoffLabel(handoff)}
    </Button>
  );
}

const ACTION_WORDS: Record<SeatAction, string> = {
  rotate: "Rotate credential",
  remove: "Remove account",
};

/**
 * A seat's details, as a full-width row of the table: five pairs at one size,
 * and only the actions it can take now; a seat that is off reads as one
 * sentence.
 */
function Details({
  lane,
  seat,
  saved,
  identity,
  setup,
  actions,
  pending,
  onAction,
}: {
  lane: Lane;
  seat: AccessSeat;
  saved: AccessSeatLane;
  /** Who the vendor sees for the agent, heading its box, where the lane says. */
  identity: ReactNode;
  setup: AgentSetup | null;
  actions: SeatAction[];
  pending: Pending;
  onAction: (action: SeatAction) => void;
}) {
  const o = saved.observed;
  const signsIn = laneWords(lane.key).signsIn;
  const outside = managedOutside(lane);
  // WHAT ELSE CREWLET PUTS IN THE SEAT'S BOX, beside the credentials its tool reads.
  const settings = boxSettingsFact(lane, saved);
  const buttons =
    actions.length > 0 || setup?.open ? (
      <span className="agent-access-detail-actions">
        {setup?.open}
        {actions.map((a) => (
          <Button
            key={a}
            size="small"
            variant="ghost"
            loading={pending === a}
            disabled={pending !== undefined && pending !== a}
            onClick={() => onAction(a)}
          >
            {ACTION_WORDS[a]}
          </Button>
        ))}
      </span>
    ) : null;
  return (
    <div className="agent-access-details">
      {identity}
      {seat.departed || !saved.desired.enabled ? (
        <p className="agent-access-off">{offSentence(lane, saved, seat.departed)}</p>
      ) : (
        <DescriptionList
          uniform
          dense
          fit
          className="agent-access-facts"
          aria-label={`${seat.name} on ${lane.name}`}
          items={[
            // WHERE CREWLET ONLY SIGNS IN, what nobody said of the account is left out:
            // there is none to create or to mint for.
            ...(signsIn
              ? o.account
                ? [["Signs in as", o.account] as const]
                : []
              : [
                  [
                    "Account",
                    o.exists
                      ? (o.account ?? "Created")
                      : outside
                        ? (o.account ?? MANAGED_OUTSIDE)
                        : "Not created yet",
                  ] as const,
                ]),
            ...(choosesAccess(lane)
              ? [
                  [
                    laneWords(lane.key).access,
                    o.exists || outside ? accessWords(lane, o) : "Not granted yet",
                  ] as const,
                ]
              : []),
            ...(signsIn && !o.credential
              ? []
              : [
                  [
                    "Credential",
                    o.credential ? (
                      <span key="credential">
                        <span className="mono">{o.credential.variable}</span>
                        <Clocked text={(now) => credentialNote(lane, o, now)} />
                      </span>
                    ) : providedExternally(lane, o) ? (
                      "Provided externally"
                    ) : saved?.identity && !saved.hand_in ? (
                      // AN ENGINE-HELD LANE seals nothing per agent but its own identity's
                      // credential, and an own-only lane with none kept has nothing at all.
                      saved.identity.holds === "company" ? (
                        "The company's, held by Crewlet"
                      ) : saved.identity.name || saved.identity.id ? (
                        `${saved.identity.name ?? saved.identity.id}, held by Crewlet`
                      ) : (
                        "Not set up yet"
                      )
                    ) : (
                      "Not minted yet"
                    ),
                  ] as const,
                ]),
            ["Tool", toolWords(lane, saved)],
            ...(settings
              ? [
                  [
                    "Set by Crewlet",
                    <span key="box">
                      <span className="mono">{settings.settings}</span>
                      {settings.note && <>. {settings.note}</>}
                    </span>,
                  ] as const,
                ]
              : []),
            ["Sync", <Clocked key="sync" text={(now) => clockValue(saved, now)} />],
          ]}
        />
      )}
      {buttons}
      {saved.desired.enabled && setup?.about && (
        <div className="agent-access-about">{setup.about}</div>
      )}
    </div>
  );
}
