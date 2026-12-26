/**
 * Org chart › Edit org (`#/company/org/edit`), the builder: editing the
 * organization, and creating the company where none exists.
 *
 * THE POSTURE IS WHAT THE ENGINE ANSWERS, never what the browser holds. Being
 * signed in proves nothing about the access the configuration is read and
 * written under (Admin), so `GET /config` is read
 * on mount and again whenever somebody else signs in on this tab, and its
 * answer decides:
 *
 * | `GET /config` answers                            | The builder shows |
 * |---|---|
 * | 200 with its revision                            | edit mode |
 * | 404 `no_active_revision`, no company in the org  | create mode |
 * | 404 `no_active_revision`, a company in the org   | this node has not caught up (never create mode) |
 * | the engine's 401 or 403                          | a request to sign in, worded by whether anybody is |
 * | any other 404, the engine's (`no_route`) or not  | this process does not serve the configuration |
 * | the engine's 503 naming a wait                   | loading, or what it showed, until the read made once the wait is out answers |
 * | any other answer of the engine's (a 503, a 500)  | the engine could not serve the configuration, saying why |
 * | nothing (status 0)                               | the engine could not be reached |
 * | any other answer not the engine's, a page too    | the engine could not be reached, and who answered |
 * | under the engine's mark, unread, any status      | the configuration could not be read, and what came back |
 *
 * A new reader mid-edit re-reads without discarding the draft: the draft and
 * its log stay on screen, the check runs again for the new reader, and a
 * refusal pauses editing rather than throwing the work away.
 *
 * A LEAD EDITS THE UNITS THEY LEAD. A person without Admin who leads
 * a unit (`lib/leadScope.ts`) is not refused here: the builder opens one unit
 * they lead as a document of its own (`model/scope.ts`), read and written at
 * `/config/units/{key}`, and the toolbar says which and offers the others.
 * Until the frame knows who is reading, and what a reader who might lead
 * leads, every answer waits as loading: a refusal read too early is a lead
 * told they may not edit, and their kept draft forgotten with it.
 *
 * WHAT THIS COMPONENT OWNS is everything with a lifetime: the reducer, the
 * dry-run check (`useCheck.ts`), the live region, the shortcuts, the
 * selection in the URL, the fullscreen container and which dialog is open.
 * The views and dialogs it hosts are handed in as [BuilderSurfaces] and reach
 * all of it through `BuilderContext`, so none of them starts a request.
 *
 * THE LAYOUT FILLS THE SCREEN in the canvas view: the builder is a flex column
 * whose canvas takes the height left under the toolbar, so the scroller has
 * nothing to scroll and a wheel over the page never lands in a canvas that is
 * half off screen. Fullscreen takes the whole builder container (toolbar,
 * view, dialogs, its own toast outlet and live region), because a fullscreen
 * element renders only its own subtree, and an editor opened in fullscreen
 * from a canvas alone would open invisibly behind it.
 */

import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ComponentType,
  type ReactNode,
  type RefObject,
} from "react";
import { href, useLeaveGuard, useNavigator, useParam, useUnloadGuard } from "~/app/router.tsx";
import { useAssistantContext } from "~/app/assistant/useAssistantContext.ts";
import type { PageActionSpec } from "~/app/assistant/context.ts";
import { orgDraftSpec, orgOpsArgs, parseOrgOps, type OrgDraftChange } from "./assistantActions.ts";
import { guardedDispatch, useAssistantDraft, useDraftReducer } from "~/app/assistant/draft.ts";
import { useFillScreen } from "~/app/fill.tsx";
import { PHONE_QUERY } from "~/app/layout.ts";
import { holdNewSeats } from "~/lib/newSeats.ts";
import { SurfaceToastProvider } from "~/app/toastInset.tsx";
import { useUndoKeys } from "~/lib/useUndoKeys.ts";
import { useClickOnNothing } from "~/ui/clickOnNothing.ts";
import { fmtDateTime, plural } from "~/lib/format.ts";
import { useConnection, useOrg } from "~/lib/store-hooks.ts";
import { leaveFullscreen } from "~/lib/fullscreen.ts";
import { goSignIn } from "~/lib/session.ts";
import { useViewer } from "~/lib/viewer.ts";
import {
  CONFIG_WRITE_GRANT,
  CONFIG_WRITE_REASONS,
  configGuardedReason,
  useManagedConfig,
  useOrgWriteAccess,
} from "~/lib/useWriteAccess.ts";
import {
  EDITOR_OPEN,
  EDITOR_TABS,
  MODELS_PATH,
  PRINCIPLES_PATH,
  type StructureTab,
} from "~/app/routes.ts";
import { PROVIDER_STEPS } from "~/contract/providersteps.ts";
import { principlesEditQuery } from "~/routes/settings/principles/edit/address.ts";
import { useMayWriteCharter } from "~/routes/settings/principles/edit/access.ts";
import { managedSentence, managerOf } from "~/protocol/configAnswer.ts";
import { answeredByEngine } from "~/protocol/engineAnswer.ts";
import { answeredInFront } from "~/lib/refusal.ts";
import { useLeadScope, type LedUnit } from "~/lib/leadScope.ts";
import type { ConfigProblem, ConfigWarning } from "~/protocol/index.ts";
import type { Tone } from "@crewlethq/ui";
import {
  BuilderContext,
  keepsTheLens,
  type AddKind,
  type BuilderApi,
  type BuilderViewHandle,
  type ChartKind,
  type CompanyEdit,
  type EditorPreset,
  type EditorSectionName,
} from "./BuilderContext.tsx";
import {
  addedSeats,
  allSeats,
  allUnits,
  handleOf,
  locate,
  unitIdOf,
  type Draft,
} from "./model/draft.ts";
import { COMPANY_KEY, seatKey, type NodeKey } from "./model/keys.ts";
import type { PlacedProblem } from "./model/problems.ts";
import {
  builderReducer,
  hasChanges,
  INITIAL_BUILDER,
  type BuilderAction,
  type BuilderState,
  type LastChange,
} from "./model/reducer.ts";
import { describeOperation } from "./model/operations.ts";
import {
  saveRules,
  STEP_UP_REQUIRED,
  type CheckOutcome,
  type CheckStatus,
  type UncheckedWhy,
} from "./model/scheduler.ts";
import { readyToUpdate } from "./model/writes.ts";
import { scopedTransport } from "./model/scope.ts";
import { companyIdentities } from "./nodeFacts.ts";
import { UpdateDraftDialog } from "./UpdateDraftDialog.tsx";
import { isRecord } from "./model/json.ts";
import { projectionRead } from "./model/projection.ts";
import {
  revisionOfEtag,
  type Clock,
  type ConfigTransport,
  type HttpAnswer,
} from "./model/transport.ts";
import type { DraftStorage } from "./model/persistence.ts";
import { clearDraft, keptScope } from "./model/persistence.ts";
import { deriveChanges } from "./model/changes.ts";
import type { KeySource } from "./model/keys.ts";
import { ReviewSaveDialog } from "./ReviewSaveDialog.tsx";
import { AfterSaveStrip, shortRevision } from "./AfterSaveStrip.tsx";
import { CreateCompany, managedModelSentence, NextSteps } from "./CreateCompany.tsx";
import { clearSavedRevision, recordSavedRevision, useSavedRevision } from "./savedRevision.ts";
import { configTransport } from "~/protocol/configWrite.ts";
import { browserClock, randomKeys, sessionDraftStorage, throughWaits } from "./runtime.ts";
import { useSave, type Landed, type SaveEvents } from "./useSave.ts";
import { useCheck } from "./useCheck.ts";
import { useDraftKeeping } from "./useDraftKeeping.ts";
import { addMenu, heldEdits, nodeMenu } from "./nodeActions.tsx";
import { useOpenScreen, useStructure } from "./useCharts.ts";
import { BuilderWarnings, PROBLEM_LINKS, ScreenLink, screenPath } from "./dialogParts.tsx";
import { draftWarnings, type DraftWarnings } from "./model/warnings.ts";
import { engineWords } from "~/components/ConfigWarnings.tsx";
import { chartKindOf } from "~/ui/orgNodes.tsx";
import {
  type GlyphProps,
  PlusGlyph,
  PlugGlyph,
  CheckGlyph,
  TrashGlyph,
  ServerGlyph,
  CircleAlertGlyph,
  MinimizeGlyph,
  MaximizeGlyph,
  KeyGlyph,
  ChevronDownGlyph,
  ChevronUpGlyph,
  EllipsisVerticalGlyph,
  RedoGlyph,
  RotateCwGlyph,
  SaveGlyph,
  UndoGlyph,
  TriangleAlertGlyph,
  ShieldGlyph,
} from "@crewlethq/icons/glyphs";
import {
  Button,
  ButtonLink,
  Callout,
  CodeBlock,
  cx,
  Disclosure,
  EmptyState,
  groupNotices,
  NoticeList,
  IconButton,
  Kbd,
  LayerHost,
  Menu,
  type MenuEntry,
  Skeleton,
  Switch,
  Tag,
  useMediaMatch,
  useToast,
} from "@crewlethq/ui";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";

// ---------------------------------------------------------------------------
// Surfaces
// ---------------------------------------------------------------------------

/** What a dialog about one node is given. */
export interface NodeDialogProps {
  nodeKey: NodeKey;
  onClose: () => void;
}

/** What the node editor is given: a dialog about one node, opened at a part of it. */
export interface EditorDialogProps extends NodeDialogProps {
  section?: EditorSectionName;
  preset?: EditorPreset;
}

/** What the Add dialog is given. */
export interface AddDialogProps {
  /** A unit's key, or `null` for the company root. */
  parent: NodeKey | null;
  kind?: AddKind;
  onClose: () => void;
}

/**
 * The views and dialogs the Builder hosts. They read and act through
 * `BuilderContext`; the Builder decides which is mounted. Every one is
 * required: a builder missing its canvas or its editor is not a smaller builder
 * but a broken one, so an unbound surface is a type error rather than a
 * screen that apologises at run time.
 */
export interface BuilderSurfaces {
  canvas: ComponentType<{
    chart: ChartKind;
    /**
     * What the chart draws in its OWN corners: the fullscreen toggle at the
     * end of the zoom bar, and the Reporting view switch on a bar mirroring
     * it at the top left. They were controls in the page toolbar, 800px from
     * the canvas they act on.
     */
    chrome?: { controls?: ReactNode; start?: ReactNode };
    /** Raised by a layout action that may change no card (Expand all, Collapse all): fit again. */
    fitRequest?: number;
    /**
     * The node an open surface is about, so the chart can push itself back
     * behind the decision. The reader's view of the chart never moves for it.
     */
    about?: string | null;
    /**
     * An add the chart draws ITSELF, from the ghost of the node about to exist,
     * rather than a dialog this host opens over it. Handed here only while a
     * chart with a place for it is on screen: see `adding` below.
     */
    adding?: {
      parent: NodeKey | null;
      kind?: AddKind;
      opening: number;
      onClose: () => void;
    } | null;
  }>;
  table: ComponentType;
  editor: ComponentType<EditorDialogProps>;
  /**
   * The add as a DIALOG, for the views that have no place to draw it in: the
   * table, and the reporting chart, which draws who reports to whom rather
   * than what is inside what. The structure chart draws the same form in the
   * chart instead, through `canvas`'s `adding`.
   */
  add: ComponentType<AddDialogProps>;
  move: ComponentType<NodeDialogProps>;
  remove: ComponentType<NodeDialogProps>;
}

/** A dialog the builder is asked to open. */
type DialogRequest =
  | {
      readonly type: "editor";
      readonly key: NodeKey;
      readonly section?: EditorSectionName;
      readonly preset?: EditorPreset;
    }
  | { readonly type: "move" | "remove"; readonly key: NodeKey }
  | { readonly type: "add"; readonly parent: NodeKey | null; readonly kind?: AddKind }
  | { readonly type: "discard" };

/**
 * A dialog the builder has open, and which opening of it this is.
 *
 * ONE MOUNT PER OPENING. The host keys each dialog by `opening`, so every
 * opening builds its form afresh (another node, or the same node again),
 * while the node an open dialog is about can change its key under it without
 * a remount: the first check keys the base by the engine's handles, and a
 * dialog opened before that follows its node to the new key. Keyed by the
 * node instead, that dialog was torn down and mounted again on the check's
 * answer, which played its entrance again and threw away its focus.
 */
type OpenDialog = DialogRequest & { readonly opening: number };

// ---------------------------------------------------------------------------
// Posture
// ---------------------------------------------------------------------------

export type Posture =
  | { readonly kind: "loading" }
  | {
      readonly kind: "edit";
      readonly document: Record<string, unknown>;
      readonly revision: string;
    }
  | { readonly kind: "create" }
  | { readonly kind: "behind" }
  | { readonly kind: "guarded"; readonly signedIn: boolean }
  /**
   * A signed-in reader the configuration is guarded from, on a company the
   * org snapshot names: the builder draws the snapshot, read-only
   * (`model/projection.ts`).
   */
  | { readonly kind: "reader" }
  | { readonly kind: "unserved" }
  | { readonly kind: "unreachable"; readonly detail: string }
  /** What came back under the engine's mark could not be read: nothing here knows what it said. */
  | { readonly kind: "unread"; readonly detail: string }
  | { readonly kind: "failed"; readonly detail: string };

/** Whether a posture is one the builder is still settling into, drawn as its short skeleton. */
function settling(
  posture: Posture,
): posture is Extract<Posture, { kind: "loading" | "edit" | "create" | "reader" }> {
  return (
    posture.kind === "loading" ||
    posture.kind === "edit" ||
    posture.kind === "create" ||
    posture.kind === "reader"
  );
}

/** What the org snapshot says about whether a company exists. */
export interface OrgKnowledge {
  /** False until the socket has delivered (or been refused) the org snapshot. */
  readonly known: boolean;
  /** The company name the snapshot carries; "" for none. */
  readonly name: string;
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

/**
 * The posture of a reader the configuration is guarded from: the org snapshot
 * read-only where it names a company and the reader is signed in, else the
 * guarded notice. Decided from a refused read, or, for a reader the viewer
 * already says the engine refuses, without one ([Builder]).
 */
export function guardedPosture(org: OrgKnowledge, signedIn: boolean): Posture {
  if (!signedIn) return { kind: "guarded", signedIn };
  if (!org.known) return { kind: "loading" };
  return org.name ? { kind: "reader" } : { kind: "guarded", signedIn };
}

/** Decides the builder's posture from `GET /config`'s answer and the org snapshot. */
export function postureOf(answer: HttpAnswer, org: OrgKnowledge, signedIn: boolean): Posture {
  const body = isRecord(answer.body) ? answer.body : {};
  const code = text(body.error);
  if (answer.status === 200) {
    const revision = revisionOfEtag(answer.etag);
    if (!isRecord(answer.body) || revision === null) {
      return {
        kind: "failed",
        detail: "Can’t save: the engine didn’t report its active revision.",
      };
    }
    return { kind: "edit", document: answer.body, revision };
  }
  if (answer.status === 0) {
    return { kind: "unreachable", detail: text(body.detail) };
  }
  // AN ANSWER THE ENGINE DID NOT WRITE ([answeredByEngine]) refuses nothing
  // and names no company, whatever its body: a 404 alone says nothing is
  // served at the address, and anything else says who answered, a proxy's
  // 401 page and a page served as a success among them (a sign-in a proxy
  // redirected to is one, as an answer cut short is). What came back under
  // the engine's mark and could not be read says that, whatever its status:
  // nothing here knows what it said, so it names neither an unreachable
  // engine nor a process that does not serve the configuration.
  if (!answeredByEngine(answer.status, code, answer.fromEngine)) {
    if (answer.fromEngine && answer.unread === true) {
      return { kind: "unread", detail: answeredInFront(answer.status, true, text(body.detail)) };
    }
    return answer.status === 404
      ? { kind: "unserved" }
      : {
          kind: "unreachable",
          detail: answeredInFront(answer.status, answer.unread === true, text(body.detail)),
        };
  }
  if (answer.status === 401 || answer.status === 403) return guardedPosture(org, signedIn);
  if (answer.status === 404) {
    if (code !== "no_active_revision") return { kind: "unserved" };
    // A NODE THAT CANNOT SAY WHAT THE COMPANY IS IS NEVER OFFERED CREATE
    // MODE. `GET /config` answers the fleet's pointer, or with none the
    // company this node knows, so a 404 beside an org snapshot that names a
    // company is a node whose two answers have not met yet — one still
    // starting — and a create from here would be refused at best. Until the
    // snapshot has arrived, the answer is not known either way.
    if (!org.known) return { kind: "loading" };
    return org.name ? { kind: "behind" } : { kind: "create" };
  }
  // ANY OTHER ANSWER OF THE ENGINE'S, in its words. One naming a wait never
  // comes here: its read is made again once the wait is out ([load]), as the
  // fleet's pointer the coordination store could not read always names one.
  return {
    kind: "failed",
    detail:
      text(body.detail) ||
      text(body.message) ||
      `The engine answered with status ${answer.status}.`,
  };
}

// ---------------------------------------------------------------------------
// Presentation of the check
// ---------------------------------------------------------------------------

interface StatusLook {
  readonly label: string;
  readonly tone: Tone;
  readonly icon: ComponentType<GlyphProps>;
}

/**
 * How the toolbar reads a check status. A refusal is worded by what lifts it,
 * from the refusal's own `code`: nobody signed in is asked to sign in, a
 * step-up the person declined is theirs to confirm, and only a refusal of
 * ACCESS names Admin — said about a declined confirmation, it sent an admin
 * to another admin for nothing. Anything else
 * is "Refused", and the banner beneath carries its sentence.
 */
function statusLook(
  status: CheckStatus,
  problems: number,
  signedIn: boolean,
  code: string,
  unchecked: UncheckedWhy,
): StatusLook {
  switch (status) {
    case "checking":
      return { label: "Checking", tone: "neutral", icon: RotateCwGlyph };
    // THE CONFIGURATION'S CHECK, named apart from the agents' own problems
    // the status chips count.
    case "clean":
      return { label: "Configuration OK", tone: "success", icon: CheckGlyph };
    case "problems":
      return {
        label: plural(problems, "configuration problem"),
        tone: "danger",
        icon: CircleAlertGlyph,
      };
    case "unchecked":
      return { label: UNCHECKED_LABELS[unchecked], tone: "warning", icon: PlugGlyph };
    case "conflict":
      return { label: "The configuration changed", tone: "warning", icon: TriangleAlertGlyph };
    case "guarded":
      return { label: guardedLabel(code, signedIn), tone: "danger", icon: KeyGlyph };
    case "managed":
      return { label: "Managed by another system", tone: "neutral", icon: ShieldGlyph };
  }
}

/** The toolbar's word for a refusal on authority (see [statusLook]). */
function guardedLabel(code: string, signedIn: boolean): string {
  if (!signedIn) return "Needs sign-in";
  if (code === STEP_UP_REQUIRED) return "Needs confirmation";
  return configGuardedReason(code) === CONFIG_WRITE_REASONS.no_grant
    ? "Needs Admin access"
    : "Refused";
}

/**
 * What the toolbar says of a check left unchecked, by why: "could not reach"
 * only where the engine's answer never arrived, never of one that came back
 * under its mark and could not be read. A drain, a start and an engine that
 * failed or was stopped each answered, and said so.
 */
const UNCHECKED_LABELS: Readonly<Record<UncheckedWhy, string>> = {
  unanswered: "Could not reach the engine to check",
  unread: "Not checked: its answer could not be read",
  failed: "The engine failed to check",
  draining: "Not checked: this node is draining",
  starting: "Not checked: this node is starting",
  engine_failed: "Not checked: this node’s engine can’t run",
  engine_stopped: "Not checked: this node was stopped",
  unavailable: "Not checked: who holds the seats could not be read",
};

/** Why the check stands unchecked, read like [guardedCodeOf] from the last answer. */
function uncheckedWhyOf(state: BuilderState): UncheckedWhy {
  const outcome = state.check.outcome;
  return outcome?.status === "unchecked" ? outcome.why : "unanswered";
}

/**
 * The code the refusal the check stands on named, or "" for none. Read, like
 * [conflictOf], from THE LAST ANSWER WHATEVER GENERATION IT WAS FOR: a
 * refusal halts the check too, so a draft that changes afterwards hears no
 * newer answer.
 */
function guardedCodeOf(state: BuilderState): string {
  const outcome = state.check.outcome;
  return outcome?.status === "guarded" ? outcome.code : "";
}

/**
 * The conflict the check stands on, or `null`. Called only while the status
 * is `conflict`.
 *
 * THE LAST ANSWER, WHATEVER GENERATION IT WAS FOR. A conflict halts the check:
 * a draft that changes afterwards (a kept draft restored into it) sends
 * nothing more, so no answer for the new generation ever arrives, and the
 * engine still holds the newer revision the last answer named. Read only for
 * the current generation, that answer vanished and took the Update my draft
 * banner with it, leaving a builder paused with no way forward.
 */
function conflictOf(state: BuilderState): Extract<CheckOutcome, { status: "conflict" }> | null {
  const outcome = state.check.outcome;
  return outcome?.status === "conflict" ? outcome : null;
}

/**
 * Who manages the document, from the check's own answer, or `null`. Called
 * only while the status is `managed`; the last answer decides, for the reason
 * [conflictOf] gives.
 */
function managedByOf(state: BuilderState): readonly string[] | null {
  const outcome = state.check.outcome;
  return outcome?.status === "managed" ? outcome.managedBy : null;
}

// ---------------------------------------------------------------------------
// Selection in the URL
// ---------------------------------------------------------------------------

/** The URL filters that name a node: a unit by its key, a seat by its handle. */
interface SelectionParams {
  readonly unit: string;
  readonly seat: string;
}

/**
 * Whether a key still names something in the draft.
 *
 * The company is a node like any other to a view (its card carries the Add
 * menu and Rename company, and selecting it puts its actions on the toolbar)
 * and the only one `locate` cannot find: it is the tree's root rather than an
 * element of a list. Read as absent, a selected company card was cleared again on the next
 * state change.
 */
function isPresent(state: BuilderState, key: NodeKey): boolean {
  return key === COMPANY_KEY || locate(state.draft, key) !== undefined;
}

/** The filters that name `key`, or `null` when the node has no name the URL can carry yet. */
function paramsOf(state: BuilderState, key: NodeKey): SelectionParams | null {
  // The company is what the builder opens on, so it names itself with no filter.
  if (key === COMPANY_KEY) return { unit: "", seat: "" };
  const found = locate(state.draft, key);
  if (!found) return null;
  if (found.kind === "unit") {
    const id = unitIdOf(found.node);
    return id ? { unit: id, seat: "" } : null;
  }
  const handle = handleOf(found.node);
  return handle ? { unit: "", seat: handle } : null;
}

/** The node the filters name, or `null`. */
function keyOfParams(state: BuilderState, params: SelectionParams): NodeKey | null {
  if (params.seat) {
    const direct = seatKey(params.seat);
    if (locate(state.draft, direct)) return direct;
    for (const { seat } of allSeats(state.draft))
      if (handleOf(seat) === params.seat) return seat.key;
    return null;
  }
  if (params.unit) {
    for (const { unit } of allUnits(state.draft)) {
      if (unitIdOf(unit) === params.unit) return unit.key;
    }
  }
  return null;
}

/** The kind an `add=` asks for, or `null` for a value that names none. */
function addKindOf(value: string): AddKind | null {
  return value === "unit" || value === "agent" || value === "human" ? value : null;
}

/**
 * What the address a reader ARRIVED at asks the builder to do, beyond showing
 * the organization: open one node's editor (the node `seat=` or `unit=` names,
 * with `editor=open`), or open an Add (`add=`, under the unit `unit=` names or
 * at the company's root). The
 * company's principles are not opened here: they are written on Company ›
 * Principles, which every way into them links to directly.
 *
 * WHY A LINK OPENS SOMETHING AT ALL. Every way into this section from another
 * screen is a request to change one thing: the profile's "Edit" beside a
 * seat's setup, the seat menu's "Edit in org", the org chart's "Add seat". The
 * section used to answer all of them with the whole chart at fit-to-view and
 * one node outlined somewhere in it, so the reader had to find the card they
 * had just asked for and press it again — and `add=` was not read at all, so
 * "Add seat" opened a chart with nothing to add.
 *
 * ONLY WHEN THE LINK SAYS SO, AND ONCE. `seat=` and `unit=` are where the
 * builder MIRRORS its own selection, so every press on a card writes them, and
 * a reload, a Back or a seat page's crumb lands on the address the builder
 * itself wrote. A selection alone therefore opens nothing: the request is
 * `editor=open` (or `add=`, or `project=`), which a link from another screen
 * sets and the builder takes out of the address once it is answered, or once
 * the reader moves the selection before the builder could answer it. So a
 * place returned to shows its node selected and never opens an editor by
 * itself, and a copied link asks for one editor, not one per reload.
 *
 * AND ONLY WHEN THE BUILDER CAN EDIT. The draft has to be loaded, in edit
 * mode and not paused — a kept draft waiting for Keep or Discard, a save whose
 * outcome is unknown, a conflict. The request waits through all of those
 * rather than opening a form that could not be applied, and a reader who
 * resolves them is then shown what the link asked for.
 */
interface Arrival {
  readonly unit: string;
  readonly seat: string;
  readonly add: string;
  /**
   * A tracker project key for the node, from Worklet's New project: its editor
   * opens on the Project field holding the key, not yet applied. Taken out of
   * the address once answered, as `add=` is, so a reload asks nothing twice.
   */
  readonly project: string;
  /** `editor=`: `open`, or the seat editor's tab to open on ([EDITOR_TABS]). */
  readonly editor: string;
}

/**
 * What the toast says about a save that landed.
 *
 * A SAVE FOUND BENEATH A LATER REVISION IS NOT THE ONE BEING APPLIED. Settling
 * a lost answer walks back from the active revision
 * (`writes.settleUnknownWrite`), and finds the write as readily below a
 * revision somebody built on it since as at the top; every node then applies
 * that later revision, the save's changes with it. Told the save was being
 * applied, the operator read that beside the strip mounted for the same save,
 * which reads the fleet's activation and says the later revision has been
 * activated since.
 */
function landedSentence(landed: Landed): string {
  if (landed.activeRevisionId !== null && landed.activeRevisionId !== landed.revisionId) {
    const later = `Revision ${shortRevision(landed.activeRevisionId)}, built on it, is active now.`;
    return landed.resumed ? `Your last save was stored. ${later}` : `Saved. ${later}`;
  }
  return landed.resumed
    ? "Your last save was stored and is being applied."
    : "Saved. The engine is applying it.";
}

// ---------------------------------------------------------------------------
// The live region
// ---------------------------------------------------------------------------

/**
 * How long the region stays empty before a sentence is written into it. A
 * screen reader announces a CHANGE of a polite region's text, so the same
 * sentence twice in a row (two undos of the same kind) would be announced
 * once unless the region is emptied first; a few frames apart is enough for
 * every screen reader to observe the empty state.
 */
export const ANNOUNCE_DELAY_MS = 50;

/**
 * What the live region says about the last change to the draft.
 *
 * AN UNDO SAYS IT UNDID. The model describes an operation in the past tense
 * ("Edited CEO: goal."), and announced bare after an undo that sentence tells
 * a screen reader the edit was just made, the opposite of what happened.
 */
export function announcementOf(last: LastChange): string {
  switch (last.kind) {
    case "applied":
      return last.description;
    case "undone":
      return `Undone: ${last.description}`;
    case "redone":
      return `Redone: ${last.description}`;
  }
}

function useLiveRegion(): { text: string; announce: (message: string) => void } {
  const [text, setText] = useState("");
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  const announce = useCallback((message: string) => {
    clearTimeout(timer.current);
    setText("");
    timer.current = setTimeout(() => setText(message), ANNOUNCE_DELAY_MS);
  }, []);
  return { text, announce };
}

// ---------------------------------------------------------------------------
// The builder
// ---------------------------------------------------------------------------

/** Undo and redo, as the keyboard handler below accepts them. */
const UNDO_KEYS = ["Mod", "z"] as const;
const REDO_KEYS = ["Mod", "Shift", "z"] as const;

export function Builder({
  surfaces,
  view = "chart",
  transport = configTransport,
  clock = browserClock,
  storage,
  keys = randomKeys,
}: {
  surfaces: BuilderSurfaces;
  /** Which of Structure's tabs draws it: the chart, or the table. */
  view?: StructureTab;
  /** Injected by a suite; the browser bindings otherwise. */
  transport?: ConfigTransport;
  clock?: Clock;
  /** Where the draft's log is kept; the tab's session storage otherwise. */
  storage?: DraftStorage | null;
  /** Where write ids come from; the browser's random source otherwise. */
  keys?: KeySource;
}) {
  const container = useRef<HTMLDivElement>(null);
  const [kept] = useState(() => (storage === undefined ? sessionDraftStorage() : storage));
  return (
    <div ref={container} className="org-builder">
      {/* The builder's own layer host, with its own toast stack INSIDE it. A
          fullscreen element renders only its own subtree, so a dialog or a
          toast portalled to the application's root while the canvas is
          fullscreen is not painted at all: the reader presses Save and
          nothing happens. useToast finds the nearest provider, which keeps
          the app's stack's edge and inset and says its room to the page. */}
      <LayerHost>
        <SurfaceToastProvider>
          <BuilderScreen
            surfaces={surfaces}
            tab={view}
            transport={transport}
            clock={clock}
            storage={kept}
            keys={keys}
            container={container}
          />
        </SurfaceToastProvider>
      </LayerHost>
    </div>
  );
}

function BuilderScreen({
  surfaces,
  tab,
  transport,
  clock,
  storage,
  keys,
  container,
}: {
  surfaces: BuilderSurfaces;
  tab: StructureTab;
  transport: ConfigTransport;
  clock: Clock;
  storage: DraftStorage | null;
  keys: KeySource;
  container: RefObject<HTMLDivElement | null>;
}) {
  const nav = useNavigator();
  const toast = useToast();
  const org = useOrg();
  const { authRejected, accessRefused } = useConnection();
  // WHO IS READING: a signed-in reader refused is refused a GRANT, and one
  // nobody signed in is asked to sign in — two different repairs.
  const viewer = useViewer();
  const signedIn = !viewer.anonymous;
  // THE TAB IS THE VIEW: Structure's Org chart draws the canvas, its Table the rows.
  const view = tab === "table" ? "table" : "visualization";
  const [chartParam, setChart] = useParam("chart", "structure", "section");
  const chart: ChartKind = chartKindOf(chartParam);
  const [unitParam] = useParam("unit", "", "filter");
  const [seatParam] = useParam("seat", "", "filter");
  const [addParam] = useParam("add", "", "filter");
  const [projectParam] = useParam("project", "", "filter");
  const [editorParam] = useParam("editor", "", "filter");

  // THE DRAFT IS HELD IN A BRANDED REDUCER, so a modal that records through
  // its dispatch (the editor's side sheet, each dialog) is part of this page
  // to the draft gate (`draftGate.test.ts`), as its change outlives it.
  const [state, dispatchRaw] = useDraftReducer(builderReducer, INITIAL_BUILDER);
  const stateRef = useRef(state);
  stateRef.current = state;
  const [loaded, setLoaded] = useState(false);
  // ASKS THE CHART TO FIT AGAIN after a layout action that changes no card.
  const [fitRequest, setFitRequest] = useState(0);

  const phone = useMediaMatch(PHONE_QUERY);
  const live = useLiveRegion();
  const { announce } = live;

  // ---- Reading the configuration -----------------------------------------

  const orgName = org?.name ?? "";
  // WHAT THE ORG SNAPSHOT SAYS IS KNOWN ONCE IT HAS ARRIVED, or once the
  // socket was refused and none will. The slice is null until the snapshot
  // (the socket's first frame, or the REST fallback's read) fills it, and the
  // socket OPENING proves nothing: the snapshot follows the open. Read off the
  // open, a lead's scope was computed from no org at all, so their first read
  // went out as the company's and its refusal forgot the draft they kept, and
  // a node behind the fleet answering before its snapshot was offered create
  // mode.
  const orgKnown = org !== null || authRejected || accessRefused !== null;

  // WHICH DOCUMENT THIS BUILDER EDITS: the company, or — for a reader without
  // Admin who leads a unit — one unit they lead (see the module doc):
  // the one they chose, else the one holding the node the address they
  // arrived at names, else the first.
  //
  // A RELOAD CHOOSES THE UNIT A KEPT DRAFT WAS MADE OF. Nothing else holds
  // which unit a lead chose — the toolbar writes no address, and a seat the
  // draft added has none the chart knows — and opened on another unit, the
  // kept draft would be discarded as that unit's (`useDraftKeeping`).
  const leads = useLeadScope();
  const writesCompany = viewer.grants.includes(CONFIG_WRITE_GRANT);
  const undecided = viewer.asking || (!writesCompany && viewer.handle !== "" && !orgKnown);
  const [chosen, setChosen] = useState<string | null>(() => keptScope(storage));
  const [arrivedAt] = useState(() => ({ unit: unitParam, seat: seatParam }));
  const scope =
    writesCompany || leads.tops.length === 0
      ? null
      : chosen !== null && leads.tops.some((t) => t.key === chosen)
        ? chosen
        : (leads.units.get(arrivedAt.unit) ??
          leads.seats.get(arrivedAt.seat) ??
          leads.tops[0]!.key);
  // NOT ASKED WHERE THE ANSWER IS KNOWN: a reader holding no admin and
  // leading no unit is refused the configuration, so the read only put a 403
  // on the wire and in the console; such a reader reads the org snapshot.
  const refusedRead = !undecided && !writesCompany && scope === null;
  const companyName = useRef(orgName);
  companyName.current = orgName;
  // The document a read is made of, and the one the draft's own checks and
  // saves are about: the second follows the draft (`state.scope`), so a draft
  // with work stays on its own unit whatever the reader is offered next.
  const readTransport = useMemo(
    () =>
      scope === null ? transport : scopedTransport(transport, scope, () => companyName.current),
    [transport, scope],
  );
  const draftTransport = useMemo(
    () =>
      state.scope === null
        ? transport
        : scopedTransport(transport, state.scope, () => companyName.current),
    [transport, state.scope],
  );
  // The same, for a request no press asked for: one the engine refused naming
  // a wait is made again once the wait is out, on the builder's clock.
  const readWaiting = useMemo(() => throughWaits(readTransport, clock), [readTransport, clock]);
  const draftWaiting = useMemo(() => throughWaits(draftTransport, clock), [draftTransport, clock]);

  const [read, setRead] = useState<{
    answer: HttpAnswer;
    seq: number;
    scope: string | null;
  } | null>(null);
  const reading = useRef<{ seq: number; controller: AbortController } | null>(null);
  const readSeq = useRef(0);
  // A save loads the stored revision even though it names the base the draft
  // already stands on: the engine's document, not the one that was sent.
  const forceLoad = useRef(false);

  const load = useCallback(
    (force = false) => {
      if (refusedRead) return;
      reading.current?.controller.abort();
      const seq = ++readSeq.current;
      const controller = new AbortController();
      reading.current = { seq, controller };
      if (force) forceLoad.current = true;
      // A READ THE ENGINE REFUSED NAMING A WAIT is made again once it is out
      // on the builder's clock, what is drawn standing meanwhile, as a
      // screen's own read is.
      readWaiting.current(controller.signal).then(
        (answer) => {
          if (reading.current?.seq !== seq) return;
          reading.current = null;
          setRead({ answer, seq, scope });
        },
        () => {
          // Aborted by a newer read or by the unmount, which own the answer.
        },
      );
    },
    [readWaiting, scope, refusedRead],
  );

  // Nothing is read before it is known WHAT to read: a lead's first read of
  // the company would only be refused.
  useEffect(() => {
    if (undecided || refusedRead) return;
    load();
    return () => reading.current?.controller.abort();
  }, [load, undecided, refusedRead]);

  const posture = useMemo(
    (): Posture =>
      refusedRead
        ? guardedPosture({ known: orgKnown, name: orgName }, signedIn)
        : read && !undecided && read.scope === scope
          ? postureOf(read.answer, { known: orgKnown, name: orgName }, signedIn)
          : { kind: "loading" },
    [read, undecided, refusedRead, scope, orgKnown, orgName, signedIn],
  );

  /* THE VISUALIZATION TAKES THE WINDOW. A canvas fills the box its screen
     gives it and clips, so the application frame's scroller has to stop being
     one while this view is on: a wheel turned over a page that scrolls
     otherwise lands in a canvas half off screen. The table is an ordinary
     column and gives the scroller straight back, and so does a posture this
     builder draws instead of either, which can run long.

     FROM THE FIRST FRAME OF A CHART STILL SETTLING: its skeleton is short, and
     asking only once it had settled took the scroller's gutter away after the
     first paint, moving the page bar 6px.

     ABOVE THE POSTURE RETURN, because a hook below one runs on some renders
     and not others. */
  useFillScreen((loaded || settling(posture)) && view === "visualization");

  const check = useCheck({
    state,
    stateRef,
    dispatch: dispatchRaw,
    loaded,
    transport: draftTransport,
    clock,
  });

  // Adopt what a read found: the company to edit, or nothing to create from.
  const adopted = useRef<{ seq: number; kind: Posture["kind"] } | null>(null);
  useEffect(() => {
    if (!read) return;
    if (adopted.current?.seq === read.seq && adopted.current.kind === posture.kind) return;
    adopted.current = { seq: read.seq, kind: posture.kind };
    const current = stateRef.current;
    const hasWork = current.log.ops.length > 0 || current.log.undone.length > 0;
    const force = forceLoad.current;
    forceLoad.current = false;
    // A DRAFT WITH WORK ON IT STAYS ON ITS BASE, whatever the read found. A
    // newer revision is the check's to report as a conflict, and the operator
    // decides what happens to the work; without work there is nothing to lose
    // by standing on it. A forced read is no exception: it reads back what a
    // save stored, whose own answer already keyed the base and left the builder
    // editable, so an edit made while that read was out stands on the saved
    // revision already, and reading the same revision over it would throw the
    // edit away unasked for a document that differs from the one sent only by
    // the engine's own normalization.
    //
    // ANOTHER UNIT OF A LEAD'S is opened only over a draft with no changes
    // (`LeadUnit`), and opening it is what the lead asked for: what it loses is
    // a redo history at most.
    if (posture.kind === "edit") {
      const switched = current.scope !== read.scope;
      const stale =
        switched || current.mode !== "edit" || current.base.revision !== posture.revision;
      const keeps = switched ? hasChanges(current) : hasWork;
      if (!loaded || ((force || stale) && !keeps)) {
        dispatchRaw({
          type: "load",
          mode: "edit",
          document: posture.document,
          revision: posture.revision,
          ...(read.scope === null ? {} : { scope: read.scope }),
        });
        setLoaded(true);
      }
    } else if (posture.kind === "create") {
      if (!loaded || ((force || current.mode !== "create") && !hasWork)) {
        dispatchRaw({ type: "load", mode: "create", document: null, revision: null });
        setLoaded(true);
      }
    }
  }, [read, posture, loaded]);

  // A READER THE CONFIGURATION IS GUARDED FROM reads the org snapshot, and
  // follows it as the company changes: read-only, there is no work to keep.
  const projected = posture.kind === "reader";
  useEffect(() => {
    if (!projected || !org) return;
    dispatchRaw({ type: "read", ...projectionRead(org) });
    setLoaded(true);
  }, [projected, org]);

  // SOMEBODY ELSE SIGNING IN IS A NEW READER. The draft stays on screen;
  // storage forgets it (the tab may have changed hands), and both the
  // configuration and the check are asked again for the new reader. The
  // first answer the viewer gives is not a change — it is who was reading
  // all along.
  const { reset, requestReset } = check;
  const reader = viewer.loading ? null : viewer.login;
  const lastReader = useRef<string | null>(null);
  useEffect(() => {
    if (reader === null) return;
    const before = lastReader.current;
    lastReader.current = reader;
    if (before === null || before === reader) return;
    requestReset();
    dispatchRaw({ type: "readerChanged" });
    load();
  }, [reader, requestReset, load]);

  // An org push follows every apply, so the configuration may have moved
  // under the draft: check again rather than wait for the next edit. A create
  // draft has no configuration to move, and hears only of one appearing: a
  // push that names a company is exactly that, and its check is the refusal
  // that says so.
  //
  // THE FIRST ORG THIS TAB HEARS OF IS NOT AN APPLY. The slice is `null` until
  // the socket's snapshot delivers the company as the engine held it when the
  // socket subscribed, and on a cold open of this builder the draft is read from
  // `/config` at that same moment, so the two describe one configuration.
  // Re-checking on it sent the same dry run twice on every such open, the
  // second aborting the first. The one apply that could land between them is
  // still caught: the save's `If-Match` names the base the draft was read at,
  // and the engine's 409 is the same conflict a check reports. A socket that
  // reconnects replaces an org the tab already holds, and that IS re-checked,
  // since the socket may have missed an apply while it was down.
  const lastOrg = useRef(org);
  useEffect(() => {
    const was = lastOrg.current;
    if (was === org) return;
    lastOrg.current = org;
    if (!loaded || was === null) return;
    if (stateRef.current.mode === "edit" || orgName !== "") reset();
  }, [org, orgName, loaded, reset]);

  // ---- Editing ------------------------------------------------------------

  const problemsCurrent = state.check.generation === state.generation;
  // THE LAST ANSWER ABOUT THIS DRAFT, whoever asked. The check machine knows
  // what it sent; a save's refusal is an answer about the same document that
  // the machine never saw, and it lands in the reducer. So a settled answer
  // for the current draft decides the status, and the machine decides it only
  // while a check is out or before any answer.
  const answered = problemsCurrent ? state.check.outcome : null;
  const status: CheckStatus =
    check.machine.status === "checking" || !answered ? check.machine.status : answered.status;
  const keeping = useDraftKeeping({ state, dispatch: dispatchRaw, loaded, storage, now: Date.now });
  const { forget } = keeping;
  // A refused read may be the tab changing hands: the kept draft is not
  // offered to whoever holds it next.
  useEffect(() => {
    if (posture.kind === "guarded") forget();
  }, [posture.kind, forget]);

  // What a save's answer leads to. A ref, because a save outlives the render
  // that started it, and may outlive the Builder.
  const saveEvents = useRef<SaveEvents>({
    onSending: () => {},
    onNotLanded: () => {},
    onLanded: () => {},
    onConflict: () => {},
    onRefused: () => {},
  });
  const save = useSave({ stateRef, transport: draftTransport, clock, keys, events: saveEvents });

  // A SAVE A PREVIOUS VISIT NEVER HEARD BACK FROM is settled before its kept
  // log is offered: it may have landed, and the log replayed onto its own
  // revision would apply every operation twice (see `useDraftKeeping`).
  const { resume } = save;
  useEffect(() => {
    if (keeping.unsettled) resume(keeping.unsettled);
  }, [keeping.unsettled, resume]);

  // WHICH REFUSAL HOLDS THE BUILDER, by its code. A refused READ of the
  // configuration is a grant (a read asks for no step-up), so only a refused
  // check or save names anything else, and every one is worded as every other
  // writer of the company document words it ([configGuardedReason]). The one
  // a person lifts on the spot is a step-up they declined: a check sent again
  // asks them to confirm again (`protocol/rest.ts`).
  const guarded = posture.kind === "guarded" || status === "guarded";
  const guardedCode =
    posture.kind !== "guarded" && status === "guarded" ? guardedCodeOf(state) : "";
  const stepUp = guardedCode === STEP_UP_REQUIRED;

  // A MANAGED DOCUMENT IS WRITTEN SOMEWHERE ELSE (ADR-0030): the engine says
  // so on the viewer, and the builder stays a reader of it — every control
  // drawn, every one disabled with who manages it — rather than collecting a
  // draft the engine refuses at the save, or that the managing system
  // replaces at its next reconcile if this credential were let through. It
  // holds whoever reads, an admin and a lead's own unit alike:
  // where the company is written is not a question of who may write it.
  //
  // AND IF THE ENGINE SAYS SO FIRST — a check answered `config_managed`
  // before the viewer did — the check's own answer decides the same way.
  const viewerManaged = useManagedConfig();
  const checkManagedBy = status === "managed" ? managedByOf(state) : null;
  const managedBy = checkManagedBy ?? (viewerManaged !== null ? viewer.configManagedBy : null);
  const managed = managedBy === null ? null : managedSentence(managedBy);
  // AND WHO MANAGES THE DOCUMENT AT ALL, whoever reads it — a writer it names
  // included, whose edits `managedBy` lets through. It decides where a model
  // comes from rather than whether this reader may edit: no reader of a
  // managed document can take the terminal steps, whose offline import it
  // refuses ([managedModelSentence]).
  const documentManagedBy =
    checkManagedBy ?? (viewer.configManagedBy.length > 0 ? viewer.configManagedBy : null);

  // Why editing is paused, as the sentence the live region says after
  // "Editing is paused." A reader the engine gives no write of the org reads
  // it here, every edit drawn and held with the gate's own reason.
  const write = useOrgWriteAccess("anywhere");
  const readOnlyReason = useMemo((): string | null => {
    if (projected)
      return write.can ? "Reading the configuration needs Admin access." : write.reason;
    if (save.unsettled || keeping.unsettled) {
      return "The outcome of the last save is not known yet.";
    }
    if (managedBy !== null) {
      return `This company's configuration is managed by ${managerOf(managedBy)}.`;
    }
    if (keeping.offer) return "A kept draft is waiting for Keep or Discard.";
    if (guarded) return signedIn ? configGuardedReason(guardedCode) : "Nobody is signed in.";
    if (status === "conflict") return "The configuration changed since this draft was started.";
    return null;
  }, [
    projected,
    write,
    save.unsettled,
    keeping.unsettled,
    managedBy,
    keeping.offer,
    guarded,
    guardedCode,
    status,
    signedIn,
  ]);
  const readOnly = !loaded || readOnlyReason !== null;
  // A READER WHO MAY NOT CHANGE THE ORG finds every edit drawn and held, saying why.
  const editsHeld = projected || !write.can ? readOnlyReason : null;

  const dispatch = useMemo(
    () =>
      guardedDispatch(dispatchRaw, (action: BuilderAction, pass) => {
        const mutates =
          action.type === "record" ||
          action.type === "undo" ||
          action.type === "redo" ||
          action.type === "discard";
        if (mutates && readOnlyReason !== null) {
          announce(`Editing is paused. ${readOnlyReason}`);
          return;
        }
        pass(action);
      }),
    [dispatchRaw, readOnlyReason, announce],
  );

  // --- assistant page actions (WP12) ---
  // INTO THE DRAFT ONLY, through the one door every edit takes
  // ([parseOrgOps]): the operation log, undo, the dry run and the review run
  // as they do for a person's own edits, and saving stays the person's. The
  // draft's generation is the page's data, so a change prepared against an
  // older draft is stale.
  useAssistantContext({
    dataVersion: `org:${state.base.revision ?? "new"}:${state.generation}`,
    actions: {
      "org.draft.apply_ops": {
        scope: "This org chart draft (not saved)",
        args: orgOpsArgs(state.draft),
        parse: (raw) => parseOrgOps(raw, state, keys),
        preview: (change) =>
          change.words.map((words, i) => ({
            field: `Change ${i + 1}`,
            next: words,
            current: null,
          })),
        blocked: () =>
          readOnlyReason !== null
            ? `Editing is paused. ${readOnlyReason}`
            : loaded
              ? null
              : "The company has not loaded yet.",
        apply: (change) => {
          for (const intent of change.intents) dispatch({ type: "record", intent });
        },
      } satisfies PageActionSpec<OrgDraftChange>,
    },
  });
  // --- end assistant page actions (WP12) ---

  // Say what the last operation did, and put focus where it leads.
  const viewHandle = useRef<BuilderViewHandle | null>(null);
  const focusNode = useCallback((key: NodeKey) => viewHandle.current?.focusNode(key), []);
  // ONE IDENTITY FOR THE BUILDER'S LIFETIME. A view registers in an effect that
  // depends on this function, so a new one per state change unregistered and
  // registered the mounted view again after every edit and every answer.
  const registerView = useCallback((handle: BuilderViewHandle) => {
    viewHandle.current = handle;
    return () => {
      if (viewHandle.current === handle) viewHandle.current = null;
    };
  }, []);
  useEffect(() => {
    if (!state.last) return;
    announce(announcementOf(state.last));
    focusNode(state.last.focus);
  }, [state.last, announce, focusNode]);

  const [refusal, setRefusal] = useState<string | null>(null);
  useEffect(() => {
    if (!state.refusal) return;
    setRefusal(state.refusal.message);
    announce(state.refusal.message);
  }, [state.refusal, announce]);
  useEffect(() => {
    if (state.last) setRefusal(null);
  }, [state.last]);

  // Undo and redo from the keyboard, anywhere in the builder that is not a
  // text field (where the same keys undo typing) and never under a modal.
  useUndoKeys({
    container,
    onUndo: () => dispatch({ type: "undo" }),
    onRedo: () => dispatch({ type: "redo" }),
  });

  // ---- Selection ------------------------------------------------------------

  const [selected, setSelected] = useState<NodeKey | null>(null);
  const selectedRef = useRef(selected);
  selectedRef.current = selected;
  const [dialog, setDialog] = useState<OpenDialog | null>(null);
  const openings = useRef(0);
  const openDialog = useCallback(
    (next: DialogRequest) => setDialog({ ...next, opening: ++openings.current }),
    [],
  );

  // A NODE HELD ACROSS A SAVE KEEPS ITS PLACE. A save re-keys the nodes it
  // created, from the keys they were minted with to their handles and unit
  // keys. The reducer lists what moved (`state.rekeyed`), and an
  // open dialog or the selection reads its node through that list in the
  // very render the keys change: followed a render later, an open editor was
  // drawn as gone ("This node is no longer in the draft") for that render and
  // then mounted again. The effect moves the held keys over for good, before
  // the selection effect below, which would otherwise clear a selection whose
  // key has gone.
  const { rekeyed } = state;
  const follow = useCallback((key: NodeKey) => rekeyed.get(key) ?? key, [rekeyed]);
  useEffect(() => {
    if (rekeyed.size === 0) return;
    if (selectedRef.current !== null) {
      selectedRef.current = follow(selectedRef.current);
      setSelected(selectedRef.current);
    }
    setDialog((open) => (open && "key" in open ? { ...open, key: follow(open.key) } : open));
  }, [rekeyed, follow]);
  const selection = selected === null ? null : follow(selected);

  // THE URL AND THE DRAFT BOTH MOVE THE SELECTION, and one effect answers
  // both: a link (or the command palette) naming a unit or a seat selects it,
  // and a rename in the draft rewrites the name the URL holds. Which of the
  // two moved is read off the draft: a URL that names a node still in the
  // draft is a new selection, and a selected node whose name the URL no
  // longer matches was renamed.
  useEffect(() => {
    const params = { unit: unitParam, seat: seatParam };
    const named = params.unit !== "" || params.seat !== "";
    const key = selectedRef.current;
    const present = key !== null && isPresent(state, key);
    if (present) {
      const now = paramsOf(state, key);
      if (!now || (now.unit === params.unit && now.seat === params.seat)) return;
      const fromUrl = keyOfParams(state, params);
      if (fromUrl && fromUrl !== key) setSelected(fromUrl);
      else nav.filter({ unit: now.unit || null, seat: now.seat || null });
      return;
    }
    const resolved = named ? keyOfParams(state, params) : null;
    if (resolved) {
      setSelected(resolved);
      return;
    }
    if (key !== null) {
      // The selected node was removed: the selection goes with it.
      setSelected(null);
      if (named) nav.filter({ unit: null, seat: null });
    }
  }, [state, unitParam, seatParam, nav]);

  const select = useCallback(
    (key: NodeKey | null) => {
      setSelected(key);
      const params = key ? paramsOf(stateRef.current, key) : null;
      nav.filter({ unit: params?.unit || null, seat: params?.seat || null });
    },
    [nav],
  );

  // A CLICK ON NOTHING LETS THE SELECTION GO: on the empty field, the space
  // round the table or the page under either (`ui/clickOnNothing.ts`). A
  // selected node used to stay selected wherever the reader clicked next.
  useClickOnNothing(selection !== null ? () => select(null) : null);

  // ---- Dialogs ----------------------------------------------------------------

  const closeDialog = useCallback(() => setDialog(null), []);
  const openIfWritable = useCallback(
    (next: DialogRequest) => {
      if (readOnlyReason !== null) {
        announce(`Editing is paused. ${readOnlyReason}`);
        return;
      }
      openDialog(next);
    },
    [readOnlyReason, announce, openDialog],
  );

  // WHERE THE TOOLBAR'S PRINCIPLES ENTRY GOES. They are written on Company ›
  // Principles and nowhere else, so once a company exists the toolbar offers
  // that page, in edit for a reader who may write them and plainly for one
  // who may not, as a seat's Edit opens a read-only editor. Who may write them
  // is the page's own gate (`useMayWriteCharter`), so the builder never offers
  // an editor the page then withholds. A company this draft is still CREATING
  // has no page yet, so there is no entry. The company's node offers none of
  // this (`nodeActions.editsInPlace`). The move goes through the leave guard,
  // and the draft is kept for the return either way (`useDraftKeeping`).
  const principlesWritable = useMayWriteCharter();
  const principles: CompanyEdit =
    state.mode === "create" ? null : principlesWritable ? "write" : "read";
  const openPrinciples = useCallback(() => {
    if (principles === "write") nav.to(PRINCIPLES_PATH, principlesEditQuery());
    else nav.to(PRINCIPLES_PATH);
  }, [principles, nav]);

  // WHAT THE ADDRESS THIS BUILDER WAS MOUNTED ON ASKED FOR — see [Arrival].
  // Read once, in the first render, and spent the moment it is answered or the
  // reader moves the selection before the builder could answer it.
  const arrival = useRef<Arrival | null>(
    addParam !== "" ||
      projectParam !== "" ||
      editorParam === EDITOR_OPEN.editor ||
      (EDITOR_TABS as readonly string[]).includes(editorParam)
      ? {
          unit: unitParam,
          seat: seatParam,
          add: addParam,
          project: projectParam,
          editor: editorParam,
        }
      : null,
  );
  useEffect(() => {
    const asked = arrival.current;
    if (asked === null) return;
    if (asked.unit !== unitParam || asked.seat !== seatParam) {
      // The reader chose another node (or none) first: the link is spent.
      arrival.current = null;
      return;
    }
    if (!loaded || state.mode !== "edit" || readOnlyReason !== null || dialog !== null) return;
    arrival.current = null;
    if (asked.add !== "") {
      nav.filter({ add: null });
      const kind = addKindOf(asked.add);
      if (kind === null) return;
      const parent = asked.unit !== "" ? keyOfParams(state, { unit: asked.unit, seat: "" }) : null;
      // A unit the draft does not hold is no place to add under, and the
      // company's root is not what the link meant either.
      if (asked.unit !== "" && parent === null) return;
      openDialog({ type: "add", parent, kind });
      return;
    }
    // SPENT, as `add=` is: a reload, a Back or a crumb back here finds the
    // node selected and its editor closed.
    nav.filter({ project: null, editor: null });
    const key = keyOfParams(state, { unit: asked.unit, seat: asked.seat });
    if (key === null) return;
    // A TAB THE ADDRESS NAMES is where the editor opens (`editor=model`).
    const tab = EDITOR_TABS.find((t) => t === asked.editor);
    openDialog(
      asked.project !== ""
        ? { type: "editor", key, section: "project", preset: { project: asked.project } }
        : tab
          ? { type: "editor", key, section: tab }
          : { type: "editor", key },
    );
  }, [loaded, state, readOnlyReason, dialog, unitParam, seatParam, nav, openDialog]);

  const signIn = useCallback(() => {
    // The sign-in screen is the shell's, outside the fullscreen element; the
    // move goes through the leave guard, so a draft with work is asked about.
    leaveFullscreen();
    goSignIn();
  }, []);

  // ---- Updating onto a newer revision -------------------------------------------

  const [updateNote, setUpdateNote] = useState<{ busy: boolean; message: string | null }>({
    busy: false,
    message: null,
  });
  const updateRead = useRef<AbortController | null>(null);
  useEffect(() => () => updateRead.current?.abort(), []);

  // Reads the revision the engine holds now, and hands the reducer the update
  // only once this node serves that revision or a later one: a node behind a
  // load balancer can still answer with the draft's own base, and rebasing
  // onto that would lose the change the conflict was about. `stand` is the
  // builder with no work moving onto that revision (see below): an update of
  // nothing, confirmed at once, so nothing is offered for review.
  const beginUpdate = useCallback(
    async (conflictRevisionId: string | null, stand = false) => {
      const base = stateRef.current.base.revision;
      if (base === null) return;
      updateRead.current?.abort();
      const controller = new AbortController();
      updateRead.current = controller;
      setUpdateNote({ busy: true, message: null });
      try {
        const ready = await readyToUpdate(
          stand ? draftWaiting : draftTransport,
          { baseRevision: base, conflictRevisionId },
          controller.signal,
          stateRef.current.scope,
        );
        if (controller.signal.aborted) return;
        if (ready.kind === "ready") {
          dispatchRaw({
            type: "updateBegin",
            document: ready.document,
            revision: ready.revisionId,
            derived: ready.derived,
          });
          // Only while there is still nothing to carry over: confirming an
          // update that carries work would drop any operation whose target
          // is gone without the operator seeing it listed.
          const { log } = stateRef.current;
          if (stand && log.ops.length === 0 && log.undone.length === 0) {
            dispatchRaw({ type: "updateConfirm" });
          }
          setUpdateNote({ busy: false, message: null });
        } else {
          setUpdateNote({
            busy: false,
            message:
              ready.kind === "behind" ? "Still catching up. Try again shortly." : ready.detail,
          });
        }
      } catch {
        // Aborted: the Builder went away, or a newer attempt replaced this one.
      }
    },
    [draftTransport, draftWaiting],
  );

  const conflict = status === "conflict" ? conflictOf(state) : null;
  const creating = state.mode === "create";
  const templateApplied = state.log.ops.some((op) => op.type === "applyTemplate");
  useEffect(() => {
    if (conflict?.reason === "already_configured") setCompanyExists(true);
  }, [conflict]);

  // A DRAFT WITH NO WORK STANDS ON THE NEWER REVISION. The conflict flow
  // exists to protect the operator's changes; with none (a builder somebody is
  // only reading when a colleague saves, which the org push reports at
  // once) it would pause editing behind a banner offering to update nothing.
  // A kept draft still waiting for its decision is left alone: it was offered
  // against this base, and moving the base under the offer would refuse its
  // Keep. No press asks for this update, so it waits out a wait the engine
  // names, the banner standing meanwhile ([throughWaits]).
  //
  // THROUGH THE UPDATE, NEVER A PLAIN READ. A plain read replaces the draft
  // whole, so an open editor with a typed, unapplied form was drawn as gone
  // and mounted again empty, and the selection was cleared. The update
  // rebases the draft onto the newer revision (`writes.readyToUpdate`), and
  // a node keyed by its seat's handle or its unit's key keeps that key across
  // the two revisions.
  const draftIsEmpty = state.log.ops.length === 0 && state.log.undone.length === 0;
  const keptPending = keeping.pending || keeping.offer !== null;
  useEffect(() => {
    if (!conflict || !draftIsEmpty || keptPending) return;
    if (conflict.reason === "revision_advanced" || conflict.reason === "base_moved") {
      void beginUpdate(conflict.currentRevisionId, true);
    }
  }, [conflict, draftIsEmpty, keptPending, beginUpdate]);

  // ---- Saving -------------------------------------------------------------------

  const savedRevision = useSavedRevision();
  const [created, setCreated] = useState(false);
  // A company that appeared while a create draft was being written: the draft
  // cannot be applied to it, and must never be replayed onto it.
  const [companyExists, setCompanyExists] = useState(false);
  // The one way on from such a draft, offered by the dialog that reports it
  // and by the banner that stays once the operator keeps the draft to read.
  const openExistingCompany = useCallback(() => {
    setCompanyExists(false);
    dispatchRaw({ type: "discard" });
    load(true);
  }, [load]);
  const [reviewing, setReviewing] = useState(false);
  const reviewAfterUpdate = useRef(false);
  const changed = useMemo(() => hasChanges(state), [state]);

  // ---- Leaving with work --------------------------------------------------------

  // A CLOSED TAB TAKES THE DRAFT WITH IT. The log is kept in the tab's own
  // session storage, which a reload or a trip to another screen of this page
  // finds again and a closed tab does not, so while the draft has changes the
  // browser asks before the tab goes. Where storage cannot keep the draft at
  // all, leaving the builder loses it as well, and that move is asked about
  // first; moving within the builder (a view, a chart, a selection) keeps it.
  useUnloadGuard(changed);
  const [leaving, setLeaving] = useState<{ leave: () => void } | null>(null);
  useLeaveGuard(
    changed && !keeping.survives
      ? (to, leave) => {
          if (keepsTheLens(to)) return false;
          setLeaving({ leave });
          return true;
        }
      : null,
  );
  const rules = saveRules(status, changed);
  const openReview = useCallback(() => {
    save.prepare();
    setReviewing(true);
  }, [save]);

  saveEvents.current = {
    // These run even when the Builder has gone away while the save was out,
    // so each works on storage and the tab-lived store directly.
    onSending: (attempt) => keeping.markWrite(attempt.writeId),
    onNotLanded: () => keeping.markWrite(null),
    onLanded: (landed) => {
      // Recorded and cleared first: a kept log of a saved draft would be
      // offered for replay onto its own revision. A lead's save found by
      // settling names no revision for the strip to follow.
      if (landed.revisionId !== null) {
        recordSavedRevision({
          revisionId: landed.revisionId,
          parentRevisionId: landed.parentRevisionId,
          epoch: landed.epoch,
        });
      }
      clearDraft(storage);
      keeping.markWrite(null);
      // THE SEATS THIS SAVE ADDED have no state until a node has placed them.
      if (!landed.resumed) holdNewSeats(addedSeats(stateRef.current.draft));
      // A SAVE A PREVIOUS VISIT SENT IS NOT THE DRAFT ON SCREEN: this visit
      // stands on that save's base with nothing restored, so making the draft
      // the base would label the old document with the new revision. The
      // revision it stored is read like any newer one instead (unforced, so
      // it is never read over work), and a save of this visit's own draft
      // makes that draft the base until the stored document is read back.
      if (!landed.resumed) {
        dispatchRaw({ type: "saved", revisionId: landed.base, derived: landed.derived });
      }
      setReviewing(false);
      if (landed.mode === "create") setCreated(true);
      // THE TOAST IS THE ANNOUNCEMENT: its host is a polite live region of
      // its own, so saying the same sentence through the Builder's region as
      // well had a screen reader read it twice.
      toast.ok(landedSentence(landed));
      load(!landed.resumed);
    },
    onConflict: ({ reason, currentRevisionId }) => {
      setReviewing(false);
      reset();
      if (reason === "already_configured") setCompanyExists(true);
      if (reason === "revision_advanced" || reason === "base_moved") {
        reviewAfterUpdate.current = true;
        void beginUpdate(currentRevisionId);
      }
    },
    onRefused: (settled) => {
      // The refusal is the engine's answer about exactly this draft, so it is
      // placed like a check's; asking again would only repeat it.
      if (settled.generation === stateRef.current.generation) {
        dispatchRaw({ type: "checked", settled });
      } else {
        reset();
      }
    },
  };

  // An update that started from a refused save goes back to the review once
  // it is confirmed: the operator was saving, and still is.
  const reviewAfterConfirm = useRef(false);
  const confirmUpdate = useCallback(() => {
    reviewAfterConfirm.current = reviewAfterUpdate.current;
    reviewAfterUpdate.current = false;
    dispatchRaw({ type: "updateConfirm" });
  }, []);
  const cancelUpdate = useCallback(() => {
    reviewAfterUpdate.current = false;
    dispatchRaw({ type: "updateCancel" });
  }, []);
  useEffect(() => {
    if (!reviewAfterConfirm.current || state.update) return;
    reviewAfterConfirm.current = false;
    if (hasChanges(stateRef.current)) openReview();
  }, [state.update, openReview]);

  // ---- The context --------------------------------------------------------------

  const identities = useMemo(() => companyIdentities(org), [org]);
  const api = useMemo((): BuilderApi => {
    const byNode = problemsCurrent ? state.check.problems.byNode : new Map();
    const sources = (key: NodeKey, severity: PlacedProblem["severity"]) =>
      ((byNode.get(key) ?? []) as readonly PlacedProblem[])
        .filter((p) => p.severity === severity)
        .map((p) => p.source);
    const derived = problemsCurrent ? state.check.derived : null;
    return {
      state,
      dispatch,
      derived: derived ? { seats: derived.seats ?? [], units: derived.units ?? [] } : null,
      problemsFor: (key) => sources(key, "problem") as ConfigProblem[],
      warningsFor: (key) => sources(key, "warning") as ConfigWarning[],
      documentProblems: problemsCurrent
        ? state.check.problems.document
            .filter((p) => p.severity === "problem")
            .map((p) => p.source as ConfigProblem)
        : [],
      selection: { key: selection, select },
      openEditor: (key, section) => openDialog({ type: "editor", key, section }),
      openCompanyRename: () => openIfWritable({ type: "editor", key: COMPANY_KEY }),
      openPrinciples,
      principles,
      openAdd: (parent, kind) => openIfWritable({ type: "add", parent, kind }),
      openMove: (key) => openIfWritable({ type: "move", key }),
      openDelete: (key) => openIfWritable({ type: "remove", key }),
      announce,
      focusNode,
      readOnly,
      editsHeld,
      identities,
      keys,
      registerView,
    };
  }, [
    state,
    problemsCurrent,
    dispatch,
    selection,
    select,
    openDialog,
    openIfWritable,
    openPrinciples,
    principles,
    announce,
    focusNode,
    readOnly,
    editsHeld,
    identities,
    keys,
    registerView,
  ]);

  // The structure chart the views draw, for the toolbar's node actions.
  const structure = useStructure(state);
  const openScreen = useOpenScreen();

  // WHAT IS OPEN, for the assistant: the draft being edited, read only
  // ([orgDraftSpec]); a change to it is `org.draft.apply_ops` above. The
  // create form declares its own while no template is recorded, and a
  // builder still loading has nothing open.
  useAssistantDraft(
    loaded && !(creating && !templateApplied)
      ? orgDraftSpec({
          state,
          held: dispatch,
          view,
          selected:
            selection === null
              ? null
              : selection === COMPANY_KEY
                ? "The company"
                : nameIn(selection, [state.draft]),
        })
      : null,
  );

  // EACH ARRANGEMENT IS ITS OWN CANVAS, so the Reporting view switch is drawn
  // again when it moves; focus is put back on it there. Above the posture
  // return, because a hook below one runs on some renders and not others.
  const reportingSwitch = useRef<HTMLSpanElement | null>(null);
  const keepSwitchFocus = useRef(false);
  useEffect(() => {
    if (!keepSwitchFocus.current) return;
    keepSwitchFocus.current = false;
    reportingSwitch.current?.querySelector("input")?.focus({ preventScroll: true });
  }, [chart]);

  // ---- Rendering --------------------------------------------------------------

  if (!loaded) {
    return <PostureScreen posture={posture} onRetry={() => load()} onSignIn={signIn} />;
  }

  const problemCount = problemsCurrent ? state.check.problems.problemCount : 0;
  const look = statusLook(status, problemCount, signedIn, guardedCode, uncheckedWhyOf(state));
  const canUndo = !readOnly && state.log.ops.length > 0;
  const canRedo = !readOnly && state.log.undone.length > 0;
  // THE CREATE FORM HAS NO TOOLBAR: there is no draft to undo, check or save
  // until a template is recorded. Not rendered rather than hidden with the
  // attribute, because `.org-builder-toolbar` sets `display: flex` and an
  // author rule beats the user agent's `[hidden] { display: none }`.
  const startingCompany = creating && !templateApplied;
  const pending = state.update;
  const Canvas = surfaces.canvas;
  const Table = surfaces.table;
  const fill = view === "visualization";
  const providers = state.base.document?.providers;
  const llm = isRecord(providers) ? providers.llm : undefined;
  // THE COMPANY RUNS AND ITS AGENTS WAIT. The engine applies a company with no
  // providers.llm and places its seats, then holds every delivery on the
  // seat's inbox until an apply brings a provider (engine/nomodels.go). The
  // dashboard writes none, so the builder gives the terminal steps that add
  // one — the same the card after a create gives, from the same declaration —
  // or, on a document another system manages, says the model is added there,
  // since those steps end in an import a managed document refuses.
  // So while that card is up the caution waits: it would say the same thing
  // twice, steps and all. A lead's draft holds one unit and no settings, so it
  // says nothing either way.
  // A READER OF THE PROJECTION is shown no document's providers, so it says nothing of them.
  const noProvider =
    state.mode === "edit" &&
    state.scope === null &&
    !projected &&
    !created &&
    !(isRecord(llm) && Object.keys(llm).length > 0);
  const documentRefusals = problemsCurrent
    ? state.check.problems.document.filter((p) => p.severity === "problem")
    : [];
  // ONE LIST FOR THE BANNER AND THE REVIEW ([draftWarnings]). Read after
  // the screen's early returns, so it is a plain call and no hook.
  const warnings = draftWarnings(state);

  /*
   * WHAT THE CHART DRAWS IN ITS OWN CORNER. The console chart keeps one group
   * at the top right of the canvas: the zoom bar with the fullscreen toggle
   * at its end, then the switch between the two charts as a bar under it.
   * Both were controls of the page toolbar here, 800px from the chart they
   * act on, and the switch named two things that only exist inside it.
   *
   * The toggle follows the VIEW rather than living in one place: the table has
   * no canvas to hang it in, so it stays in the toolbar there. One control, in
   * the one place that view puts it.
   *
   * THE ARRANGEMENT IS ONE SWITCH IN THE OPPOSITE CORNER, on a bar mirroring
   * the zoom bar: off draws the teams, on draws who reports to whom. Each
   * arrangement is its own canvas, so the switch is drawn again when it moves,
   * and focus is put back on it there.
   */
  const chartChrome = {
    controls: <FullscreenToggle container={container} />,
    start: (
      <span ref={reportingSwitch}>
        <Switch
          size="sm"
          label="Reporting view"
          checked={chart === "reporting"}
          onCheckedChange={(on) => {
            keepSwitchFocus.current =
              reportingSwitch.current?.contains(document.activeElement) ?? false;
            setChart(on ? "reporting" : "structure");
          }}
        />
      </span>
    ),
  };

  /*
   * WHERE AN ADD IS ASKED FOR, which is the one request this host does not
   * always answer with a dialog.
   *
   * THE STRUCTURE CHART DRAWS IT ITSELF, from the ghost of the node about to
   * exist, on the branch it will hang from, in the rank it will land in: a
   * form that asks for a child's name while saying nothing about where the
   * child goes is a form missing the one thing a chart is for, and a modal
   * over a blurred picture is that form with the answer hidden behind it. The
   * canvas is handed the request; nothing is mounted here.
   *
   * THE TABLE AND THE REPORTING CHART STILL ASK IN A DIALOG, because neither
   * draws a place for a unit's next child: the table is a grid of the rows
   * that exist, and the reporting chart draws who reports to whom, which is
   * derived and has no slot a new seat can be put into before it has a
   * manager. It is the ONE case that falls back, and it falls back to the same
   * form in a different shell rather than to a second, quieter add.
   *
   * WHICH VIEW IS ON SCREEN IS THIS HOST'S ANSWER and nobody else's, so the
   * decision is here: a canvas that claimed the add itself would leave the
   * host mounting a dialog for the same request whenever the reader was
   * looking at the table.
   *
   * A PHONE'S CANVAS HAS NO ROOM BESIDE A GHOST either: the form would cover
   * the card it was opened from, so a phone asks in the dialog, at full size.
   *
   * AND AN ADD WHOSE PARENT HAS GONE HAS NOWHERE TO HANG. A unit can leave the
   * draft under an open add (an undo takes no dialog, so it reaches the toolbar
   * while the ghost is drawn), and a ghost on a branch that is not there is not
   * drawable. That add falls back to the dialog, which is where the refusal
   * saying so has always been drawn ("That unit is no longer in the draft"):
   * a chart that simply stopped drawing the ghost would take the form away
   * with no word about why.
   */
  const inTheChart = view === "visualization" && chart === "structure" && !phone;
  const adding =
    dialog !== null &&
    dialog.type === "add" &&
    inTheChart &&
    structure.nodes.has(dialog.parent ?? COMPANY_KEY)
      ? dialog
      : null;
  const surface = adding === null ? dialog : null;

  /*
   * WHICH NODE THE OPEN SURFACE IS ABOUT, for the chart behind it. Every
   * dialog is about its own node and the discard question about the whole
   * draft. An add drawn IN the chart is not here at all: it is not a surface
   * over the picture, so the picture is neither pushed back nor moved off
   * what the reader was looking at -- the ghost itself is what the chart
   * eases onto, and the design system does that.
   */
  const about =
    surface === null || surface.type === "discard"
      ? null
      : surface.type === "add"
        ? (surface.parent ?? COMPANY_KEY)
        : surface.key;

  const handlers = {
    undo: () => dispatch({ type: "undo" }),
    redo: () => dispatch({ type: "redo" }),
    // BOTH FIT THE CHART AGAIN, even where no branch moves.
    expandAll: () => {
      viewHandle.current?.expandAll();
      setFitRequest((n) => n + 1);
    },
    collapseAll: () => {
      viewHandle.current?.collapseAll();
      setFitRequest((n) => n + 1);
    },
    discard: () => openDialog({ type: "discard" }),
  };
  // THE TOOLBAR MIRRORS THE SELECTED NODE'S ACTIONS. A canvas card's own
  // buttons are pointer-only (a tree item may not contain tab stops), so this
  // is where a keyboard reaches them, and it is also where a node's actions
  // are when the outline is the view. They are the card's and the row's own
  // list (`nodeActions.nodeMenu`), not a copy of it: the same entries in the
  // same order under the same names and icons, Edit reports and the rule for
  // Open seat included, so what an operator learned on the canvas holds here.
  // With nothing selected it offers what the company's Add menu offers.
  const selectedView = selection !== null ? structure.nodes.get(selection) : undefined;
  const selectedName = selectedView
    ? selectedView.name || (selectedView.type === "company" ? "the company" : "the selected node")
    : "";
  // ON THE TABLE each row carries its own actions, so the toolbar keeps Add.
  const mirrored = view === "visualization" ? selectedView : undefined;
  const heldEdit = readOnly ? (readOnlyReason ?? undefined) : undefined;

  const more: MenuEntry[] = [
    {
      key: "undo",
      label: "Undo",
      icon: <UndoGlyph />,
      onSelect: handlers.undo,
      disabled: !canUndo,
      hint: <Kbd keys={UNDO_KEYS} />,
    },
    {
      key: "redo",
      label: "Redo",
      icon: <RedoGlyph />,
      onSelect: handlers.redo,
      disabled: !canRedo,
      hint: <Kbd keys={REDO_KEYS} />,
    },
    // The narrow toolbar's menu offers the same two, under the marks the
    // design system's own tree controls draw for them: down for the state an
    // open row's chevron points at, up for the closed one. They wore the plus
    // and the minus, which is the drawing the Add beside them wears.
    { kind: "separator", key: "s1" },
    {
      key: "expand",
      label: "Expand all",
      icon: <ChevronDownGlyph />,
      onSelect: handlers.expandAll,
    },
    {
      key: "collapse",
      label: "Collapse all",
      icon: <ChevronUpGlyph />,
      onSelect: handlers.collapseAll,
    },
    { kind: "separator", key: "s2" },
    {
      key: "discard",
      label: "Discard changes",
      icon: <TrashGlyph />,
      onSelect: handlers.discard,
      disabled: readOnly || !changed,
      danger: true,
    },
  ];

  return (
    <BuilderContext.Provider value={api}>
      <div className={cx("org-builder-body", fill && "fill")}>
        {!startingCompany && (
          <div className="org-builder-toolbar" role="toolbar" aria-label="Organization builder">
            <span className="org-builder-wide row gap-1">
              <IconButton
                label="Undo"
                icon={<UndoGlyph />}
                size="sm"
                onClick={handlers.undo}
                disabled={!canUndo}
                aria-keyshortcuts="Control+Z Meta+Z"
              />
              <IconButton
                label="Redo"
                icon={<RedoGlyph />}
                size="sm"
                onClick={handlers.redo}
                disabled={!canRedo}
                aria-keyshortcuts="Shift+Control+Z Shift+Meta+Z"
              />
              {/* THE PAIR LIVES HERE, ON BOTH VIEWS. The table's rows close
                  as the chart's cards do (a unit's row carries its own
                  chevron), so the guard that kept these two off it was wrong
                  about what it draws, and the design system's own pair over
                  the table was a second implementation of one action: two
                  buttons that moved from the toolbar to the table's top edge
                  when the reader changed view. `TableView` passes
                  `controls={false}` so this is the only one. */}
              <Button size="small" variant="ghost" onClick={handlers.expandAll}>
                Expand all
              </Button>
              <Button size="small" variant="ghost" onClick={handlers.collapseAll}>
                Collapse all
              </Button>
            </span>
            <span className="org-builder-narrow">
              <Menu label="More builder actions" items={more} />
            </span>
            {/* THE TOOLBAR'S HEIGHT DEPENDS ON NEITHER THE SELECTION NOR THE
                DRAFT, or a press on a card moves the card under the pointer
                and a double-click misses it. So the selection has a slot
                whether or not anything is selected, taking what the row leaves,
                and its name is cut rather than wrapping the row. */}
            <span className="org-builder-selection">
              {mirrored && (
                <Menu
                  // THE SELECTION'S OWN NAME, apart from its card's Actions menu,
                  // which a screen reader would otherwise meet twice by one name.
                  label={`Actions for ${selectedName}, selected`}
                  icon={<EllipsisVerticalGlyph />}
                  triggerVariant="ghost"
                  items={heldEdits(nodeMenu(api, mirrored, openScreen), heldEdit)}
                  {...(heldEdit ? { header: heldEdit } : {})}
                  trigger={
                    <span className="org-builder-selected" title={selectedName}>
                      {selectedName}
                    </span>
                  }
                />
              )}
            </span>
            {state.scope !== null && (
              <span className="org-builder-lead">
                <LeadUnit
                  tops={leads.tops}
                  scope={state.scope}
                  name={state.draft.units[0]?.data.name ?? ""}
                  locked={changed || readOnly}
                  onChoose={setChosen}
                />
              </span>
            )}
            {/* THE SAVE CLUSTER WRAPS AS ONE, at the row's end: wrapping item by
                item, Review and save dropped alone to the start of a second
                row at 1024 while the check and Discard stayed on the first. */}
            <span className="org-builder-save">
              {/* ON THE TABLE ONLY: the visualization draws it at the end of
                  the chart's own zoom bar, where the console chart keeps it. */}
              {view === "table" && <FullscreenToggle container={container} />}
              {/* A READER WITH NO CONFIGURATION TO CHECK is shown no check. */}
              {!projected && (
                // A SLOT OF ONE WIDTH, the words cut where they run past it: a
                // check that answers in longer words must not wrap the row.
                <span className="org-builder-check">
                  <Tag variant={look.tone} leadingIcon={<look.icon />} title={look.label}>
                    <span className="truncate">{look.label}</span>
                  </Tag>
                </span>
              )}
              <span className="org-builder-wide">
                <Button
                  size="small"
                  variant="ghost"
                  onClick={handlers.discard}
                  disabled={readOnly || !changed}
                >
                  Discard changes
                </Button>
              </span>
              {/* ADD AND REVIEW AND SAVE WRAP TOGETHER, the one fill kept for
                  the save; Add is the brand's outline beside it. */}
              <span className="org-builder-act">
                {heldEdit ? (
                  <Button
                    tooltip
                    size="small"
                    variant="outline"
                    leadingIcon={<PlusGlyph />}
                    aria-label="Add to the organization"
                    disabledReason={heldEdit}
                  >
                    Add
                  </Button>
                ) : (
                  <Menu
                    label="Add to the organization"
                    icon={<PlusGlyph />}
                    triggerVariant="outline"
                    items={addMenu(api, structure.nodes.get(COMPANY_KEY)!)}
                    trigger="Add"
                  />
                )}
                {/* ONE BUTTON AT EVERY WIDTH AND IN EVERY STATE, its words left
                    to its name on a phone, where they took the toolbar to three
                    rows as soon as there was a change. */}
                <Button
                  size="small"
                  variant="primary"
                  leadingIcon={<SaveGlyph />}
                  aria-label="Review and save"
                  onClick={openReview}
                  disabled={!rules.review || save.unsettled}
                  title={rules.reason ?? "Review and save"}
                >
                  <span className="org-builder-wide-words">Review and save</span>
                </Button>
              </span>
            </span>
          </div>
        )}

        {managed !== null && <Callout variant="info">{managed}</Callout>}
        {/* A DECLINED STEP-UP IS CHECKED AGAIN, NOT SIGNED OUT OF: the person
            holds the grant and is signed in, and the check sent again is what
            asks them to confirm. */}
        {guarded && (
          <Callout
            variant="danger"

            action={
              stepUp ? (
                <Button variant="secondary" size="small" onClick={reset}>
                  Check again
                </Button>
              ) : (
                <Button variant="secondary" size="small" onClick={signIn}>
                  {signedIn ? "Sign in as somebody else" : "Sign in"}
                </Button>
              )
            }
          >
            {signedIn
              ? `${configGuardedReason(guardedCode)} Your draft is kept.`
              : "Sign in to edit. Your draft is kept, and leaving to sign in asks first."}
          </Callout>
        )}
        {posture.kind === "unreachable" && (
          <Callout variant="warning">Can’t reach the engine. Your draft is kept.</Callout>
        )}
        {(posture.kind === "failed" ||
          posture.kind === "unread" ||
          posture.kind === "unserved" ||
          posture.kind === "behind") && (
          <Callout
            variant="warning"
            action={
              <Button variant="secondary" size="small" onClick={() => load()}>
                Retry
              </Button>
            }
          >
            Couldn’t refresh the configuration. Editing the version you started from.
          </Callout>
        )}
        {/* KEPT TO READ, NEVER TO SAVE. Every check and save of this draft is
            refused while the builder is read-only over it, so the way on stays
            on screen after the dialog that first offered it is closed. */}
        {conflict && conflict.reason === "already_configured" && !companyExists && (
          <Callout
            variant="warning"

            action={
              <Button size="small" variant="primary" onClick={openExistingCompany}>
                Discard it and open the company
              </Button>
            }
          >
            A company was created meanwhile, so this draft can’t be saved.
          </Callout>
        )}
        {conflict && conflict.reason === "no_active_revision" && (
          <Callout
            variant="warning"

            action={
              <Button
                variant="secondary"
                size="small"
                onClick={() => {
                  dispatchRaw({ type: "discard" });
                  load(true);
                }}
              >
                Discard and reload
              </Button>
            }
          >
            This draft’s configuration is no longer active, so it can’t be saved.
          </Callout>
        )}
        {conflict && state.mode === "edit" && conflict.reason !== "no_active_revision" && (
          <Callout
            variant="warning"

            action={
              <span className="row gap-1 wrap">
                {/* WHAT CHANGED SINCE THE DRAFT'S BASE is the newer revision
                    against that base. Settings › Configuration compares with
                    the active revision unless told otherwise, and the base
                    against the active one reads every change backwards. */}
                {state.scope === null && state.base.revision && conflict.currentRevisionId && (
                  <ButtonLink
                    size="small"
                    variant="ghost"
                    href={href(screenPath("config"), {
                      lens: "diff",
                      revision: conflict.currentRevisionId,
                      against: state.base.revision,
                    })}
                  >
                    Show what changed
                  </ButtonLink>
                )}
                <Button
                  size="small"
                  variant="primary"
                  disabled={updateNote.busy}
                  onClick={() => void beginUpdate(conflict.currentRevisionId)}
                >
                  Update my draft
                </Button>
              </span>
            }
          >
            The configuration changed since you started editing.
            {updateNote.message && <span className="org-builder-note">{updateNote.message}</span>}
          </Callout>
        )}
        {keeping.offer && (
          <Callout
            variant="info"

            action={
              <span className="row gap-1 wrap">
                <Button variant="secondary" size="small" onClick={keeping.discard}>
                  Discard it
                </Button>
                <Button size="small" variant="primary" onClick={keeping.keep}>
                  Keep the draft
                </Button>
              </span>
            }
          >
            This tab kept a draft with {plural(keeping.offer.ops.length, "change")} from{" "}
            {fmtDateTime(new Date(keeping.offer.savedAt).toISOString())}.
          </Callout>
        )}
        {keeping.notice && (
          <Callout variant={keeping.notice.tone} onDismiss={keeping.dismissNotice}>
            {keeping.notice.message}
          </Callout>
        )}
        {noProvider && (
          <Callout
            variant="warning"
            title="No model provider is set"
            action={
              documentManagedBy === null && (
                <ButtonLink
                  variant="secondary"
                  size="small"
                  href={href(MODELS_PATH, { flow: "add" })}
                >
                  Add a model
                </ButtonLink>
              )
            }
          >
            {documentManagedBy === null ? (
              <>
                Agents can’t work until one is added, here or from a terminal on the node’s host.
                <Disclosure title="From a terminal" size="compact" headingLevel="none">
                  <CodeBlock plain wrap code={PROVIDER_STEPS} />
                </Disclosure>
              </>
            ) : (
              <>Agents can’t work until one is added. {managedModelSentence(documentManagedBy)}</>
            )}
          </Callout>
        )}
        {refusal && (
          <Callout variant="warning" onDismiss={() => setRefusal(null)}>
            {refusal}
          </Callout>
        )}
        <DocumentProblems refusals={documentRefusals} warnings={warnings} />

        {savedRevision && <AfterSaveStrip saved={savedRevision} onDismiss={clearSavedRevision} />}

        {save.unsettled && !reviewing && (
          <Callout
            variant="warning"
            action={
              <span className="row gap-1 wrap">
                <Button variant="secondary" size="small" onClick={() => void save.checkAgain()}>
                  Check again
                </Button>
                {/* A save a previous visit sent has no draft on screen to
                    review: its log waits in storage until the save is known. */}
                {changed && (
                  <Button size="small" variant="primary" onClick={openReview}>
                    Open the review
                  </Button>
                )}
              </span>
            }
          >
            Checking whether the last save was stored.
          </Callout>
        )}

        {created && <NextSteps onDismiss={() => setCreated(false)} managedBy={documentManagedBy} />}

        {startingCompany ? (
          <CreateCompany
            keys={keys}
            disabled={readOnly}
            onApply={(intent) => dispatch({ type: "record", intent })}
          />
        ) : (
          <>
            {view === "visualization" ? (
              <Canvas
                chart={chart}
                chrome={chartChrome}
                about={about}
                fitRequest={fitRequest}
                adding={
                  adding === null
                    ? null
                    : {
                        parent: adding.parent,
                        ...(adding.kind ? { kind: adding.kind } : {}),
                        opening: adding.opening,
                        onClose: closeDialog,
                      }
                }
              />
            ) : (
              <Table />
            )}
          </>
        )}

        {reviewing && save.writeId && (
          <ReviewPanel
            state={state}
            status={status}
            rules={rules}
            phase={save.phase}
            onSave={(summary) => void save.save(summary)}
            onCheckAgain={() => void save.checkAgain()}
            onClose={() => {
              save.acknowledge();
              setReviewing(false);
            }}
          />
        )}

        {pending && (
          <UpdateDraftDialog
            update={pending}
            describe={(op) =>
              describeOperation(op, pending.restoring ? pending.baseDraft : state.draft)
            }
            nameOf={(key) => nameIn(key, [state.draft, state.baseDraft, pending.baseDraft])}
            onChoose={(index, choice) => dispatchRaw({ type: "updateChoose", index, choice })}
            onConfirm={confirmUpdate}
            onCancel={cancelUpdate}
          />
        )}

        {leaving && (
          <Modal
            open
            stackBody
            title="Leave the builder?"
            icon={<TriangleAlertGlyph />}
            onClose={() => setLeaving(null)}
            footer={
              <>
                <Button variant="secondary" onClick={() => setLeaving(null)}>
                  Stay
                </Button>
                <Button
                  variant="danger"
                  onClick={() => {
                    const { leave } = leaving;
                    setLeaving(null);
                    leave();
                  }}
                >
                  Leave without the draft
                </Button>
              </>
            }
          >
            <p>Leaving discards your changes. Save first, or leave without them.</p>
          </Modal>
        )}

        {companyExists && (
          <Modal
            open
            stackBody
            title="A company already exists on this engine"
            icon={<TriangleAlertGlyph />}
            onClose={() => setCompanyExists(false)}
            footer={
              <>
                <Button variant="secondary" onClick={() => setCompanyExists(false)}>
                  Keep my draft
                </Button>
                <Button variant="danger" onClick={openExistingCompany}>
                  Discard it and open the company
                </Button>
              </>
            }
          >
            <p>Open it and make your changes there.</p>
          </Modal>
        )}

        {surface && (
          <DialogHost
            dialog={surface}
            follow={follow}
            surfaces={surfaces}
            onClose={closeDialog}
            onDiscard={() => {
              dispatch({ type: "discard" });
              closeDialog();
            }}
          />
        )}

        {/* A HOOK, NOT A STYLE. `sr-only` does the hiding; this attribute only
            names the region so a case can find it. Written as data rather than
            as a class because a class that declares nothing reads as a missing
            rule to the next person, and to the scan that looks for one. */}
        <div className="sr-only" data-live-region role="status" aria-live="polite">
          {live.text}
        </div>
      </div>
    </BuilderContext.Provider>
  );
}

/**
 * Which unit a lead's draft is about, and the others they lead.
 *
 * ONE UNIT PER DRAFT: the engine writes a lead's unit whole at its own
 * address, so a change to a second unit is a second draft. Another unit is
 * offered only while this draft has nothing to lose, and opening it reads that
 * unit as the builder reads the company.
 */
function LeadUnit({
  tops,
  scope,
  name,
  locked,
  onChoose,
}: {
  tops: readonly LedUnit[];
  scope: string;
  name: string;
  locked: boolean;
  onChoose: (key: string) => void;
}) {
  const label = `Editing ${name || scope} as its lead`;
  if (tops.length < 2) return <Tag variant="neutral">{label}</Tag>;
  return (
    <Menu
      // THE NAME KEEPS THE WORDS ON THE BUTTON, then says what it opens.
      label={`${label}, choose another unit you lead`}
      trigger={label}
      items={tops.map((top) => {
        const held = locked && top.key !== scope;
        return {
          key: top.key,
          label: top.name,
          checked: top.key === scope,
          disabled: held,
          ...(held ? { description: "Save or discard this draft to open another unit." } : {}),
          onSelect: () => onChoose(top.key),
        };
      })}
    />
  );
}

/** The review, with the changes derived from the draft as it stands. */
function ReviewPanel({
  state,
  status,
  rules,
  phase,
  onSave,
  onCheckAgain,
  onClose,
}: {
  state: BuilderState;
  status: CheckStatus;
  rules: ReturnType<typeof saveRules>;
  phase: Parameters<typeof ReviewSaveDialog>[0]["phase"];
  onSave: (summary: string) => void;
  onCheckAgain: () => void;
  onClose: () => void;
}) {
  const current = state.check.generation === state.generation;
  const changes = useMemo(
    () =>
      deriveChanges({
        base: { draft: state.baseDraft, derived: state.base.derived },
        next: { draft: state.draft, derived: current ? state.check.derived : null },
        ops: state.log.ops,
        reports: state.reports,
      }),
    [state, current],
  );
  return (
    <ReviewSaveDialog
      mode={state.mode}
      changes={changes}
      rules={rules}
      status={status}
      warnings={draftWarnings(state)}
      problemCount={current ? state.check.problems.problemCount : 0}
      documentProblems={current ? state.check.problems.document : []}
      phase={phase}
      onSave={onSave}
      onCheckAgain={onCheckAgain}
      onClose={onClose}
    />
  );
}

/**
 * A node's name, from the first draft that holds its key. A conflict's keys
 * name nodes of the draft, of the base it stood on or of the newer revision,
 * and a key is the same node in all three.
 */
function nameIn(key: NodeKey, drafts: readonly Draft[]): string | null {
  for (const draft of drafts) {
    const found = locate(draft, key);
    if (found) return found.node.data.name || null;
  }
  return null;
}

function DialogHost({
  dialog,
  follow,
  surfaces,
  onClose,
  onDiscard,
}: {
  dialog: OpenDialog;
  /** Reads a key the dialog holds through the last save's keying (`state.rekeyed`). */
  follow: (key: NodeKey) => NodeKey;
  surfaces: BuilderSurfaces;
  onClose: () => void;
  onDiscard: () => void;
}) {
  switch (dialog.type) {
    case "discard":
      /*
       * ONE QUESTION, ONE ANSWER, in the shape every other confirmation in
       * this builder takes: the node editor asks the same thing and asks it as a
       * prompt. Written here as a framed Modal it carried a head band, a
       * pencil-sized mark and a close control that did exactly what the Keep
       * editing two inches below it did, so one question was drawn two ways on
       * one screen. `destructive` makes it an alertdialog, which asks a
       * reader's software to announce the consequence with the name.
       */
      return (
        <ConfirmModal
          open
          destructive
          title="Discard changes?"
          message="The saved configuration stays as it is."
          cancelLabel="Keep editing"
          confirmLabel="Discard changes"
          onClose={onClose}
          onConfirm={onDiscard}
        />
      );
    case "add": {
      const Add = surfaces.add;
      return (
        <Add
          key={dialog.opening}
          parent={dialog.parent === null ? null : follow(dialog.parent)}
          kind={dialog.kind}
          onClose={onClose}
        />
      );
    }
    case "editor": {
      const Editor = surfaces.editor;
      return (
        <Editor
          key={dialog.opening}
          nodeKey={follow(dialog.key)}
          section={dialog.section}
          preset={dialog.preset}
          onClose={onClose}
        />
      );
    }
    default: {
      const Node = surfaces[dialog.type];
      return <Node key={dialog.opening} nodeKey={follow(dialog.key)} onClose={onClose} />;
    }
  }
}

/**
 * What the engine said about the configuration as a whole: its refusals (on no
 * node; a node's own stop the save on the node) in the danger tone, and every
 * warning of the check, merged by kind, in the warning tone under a title that
 * says the engine runs it.
 */
function DocumentProblems({
  refusals,
  warnings,
}: {
  refusals: readonly PlacedProblem[];
  warnings: DraftWarnings;
}) {
  const refused = groupNotices(
    refusals.map((p) => ({
      kind: `${p.link ?? ""}\u0000${p.message}`,
      title: engineWords(p.message),
      action:
        p.link === null ? null : (
          <ScreenLink to={p.link} standalone>
            {PROBLEM_LINKS[p.link]}
          </ScreenLink>
        ),
    })),
    { count: (s) => plural(s.length, "seat") },
  );
  return (
    <>
      {refused.length > 0 && (
        <Callout
          variant="danger"
          role="group"
          aria-label="Problems with the whole configuration"
          title={`The engine refuses ${refused.length === 1 ? "this" : `this for ${refused.length} reasons`}`}
        >
          <NoticeList label="Problems" notices={refused} />
        </Callout>
      )}
      <BuilderWarnings
        draft={warnings}
        label="Warnings about the configuration"
        surface="org-structure"
      />
    </>
  );
}

function PostureScreen({
  posture,
  onRetry,
  onSignIn,
}: {
  posture: Posture;
  onRetry: () => void;
  onSignIn: () => void;
}) {
  const retry = (
    <Button variant="secondary" onClick={onRetry}>
      Retry
    </Button>
  );
  if (settling(posture)) return <Skeleton label="Loading the company" variant="text" rows={4} />;
  switch (posture.kind) {
    case "behind":
      return (
        <EmptyState
          icon={<RotateCwGlyph />}
          title="This node is still catching up"
          description="Try again shortly, or open the console on another node."
          action={retry}
        />
      );
    case "guarded":
      return (
        <EmptyState
          icon={<KeyGlyph />}
          title={
            posture.signedIn
              ? "Reading the configuration needs Admin access."
              : "Editing the organization needs you to sign in."
          }
          description="The configuration is guarded, reads included. A unit's lead edits the units they lead here without it."
          action={
            <Button variant="primary" onClick={onSignIn}>
              {posture.signedIn ? "Sign in as somebody else" : "Sign in"}
            </Button>
          }
        />
      );
    case "unserved":
      return (
        <EmptyState
          icon={<ServerGlyph />}
          title="This process does not serve the configuration"
          description="Open the console on a node running the engine."
        />
      );
    case "unreachable":
      return (
        <EmptyState
          icon={<PlugGlyph />}
          title="The engine could not be reached"
          description={posture.detail || "Nothing answered the request for the configuration."}
          action={retry}
        />
      );
    case "unread":
      return (
        <EmptyState
          icon={<CircleAlertGlyph />}
          title="The configuration could not be read"
          description={posture.detail}
          action={retry}
        />
      );
    case "failed":
      return (
        <EmptyState
          icon={<CircleAlertGlyph />}
          title="The engine could not serve the configuration"
          description={posture.detail}
          action={retry}
        />
      );
  }
}

// ---------------------------------------------------------------------------
// Fullscreen
// ---------------------------------------------------------------------------

function fullscreenSupported(el: HTMLElement | null): boolean {
  return (
    !!el &&
    typeof el.requestFullscreen === "function" &&
    typeof document !== "undefined" &&
    document.fullscreenEnabled === true
  );
}

/**
 * Fullscreen for the builder container, where the browser offers it. The
 * control is not drawn where the API is missing (iPhone Safari), rather than
 * drawn and failing.
 */
function FullscreenToggle({ container }: { container: RefObject<HTMLDivElement | null> }) {
  const [supported, setSupported] = useState(false);
  const [active, setActive] = useState(false);
  useEffect(() => {
    setSupported(fullscreenSupported(container.current));
    const onChange = () => setActive(document.fullscreenElement === container.current);
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  }, [container]);
  if (!supported) return null;
  return (
    <IconButton
      label={active ? "Leave fullscreen" : "Fullscreen"}
      icon={active ? <MinimizeGlyph /> : <MaximizeGlyph />}
      size="sm"
      onClick={() => {
        const el = container.current;
        if (!el) return;
        if (active) void document.exitFullscreen().catch(() => {});
        else void el.requestFullscreen().catch(() => {});
      }}
    />
  );
}
