/**
 * The wire's closed sets as the design system's components draw them, and
 * the cards an answer carries.
 *
 * ONE MODULE MAPS EVERY WIRE STATE TO EXACTLY ONE COMPONENT STATE: a step's
 * state to `StepList`'s, a turn's phase to `RunChip`'s, a proposal's state to
 * `ProposalCard`'s, a change's kind to `ChangeList`'s row and a word's op to
 * its mark. Each map is a `Record` over the wire's union, so a member the
 * engine adds is a compile error here until it is drawn, and `blocks.test.ts`
 * holds each value to the component's own list.
 *
 * TWO RULES THE MAPPING KEEPS: an `unknown` proposal offers Retry under the
 * same operation key and no other failed one does; and a step-up the engine
 * asks of an approval is confirmed by the dashboard's one step-up dialog
 * (`protocol/rest.ts` replays the approval), never drawn as a failure.
 *
 * A READ IS NEVER A CARD: a table or a record a read built is drawn by its
 * answer (`reads.tsx`), as a chip where the prose names it and on one "Also
 * read" line where it does not, because the answer is the model's prose. A
 * proposal, a refusal and a receipt are the point of the turn and are drawn
 * whole, here.
 *
 * EVERY CARD IS THE ENGINE'S: built from tool results and its own route
 * table, never from the model's words. Only prose is the model's, and no
 * address it writes is opened (`MODEL_WORDS` in `lib/markdown.ts`): a link
 * is live only where the dashboard built it, and no picture is fetched. A card
 * this build cannot draw is a sentence saying so.
 */

import { useSyncExternalStore, type ReactNode } from "react";
import { scopesOfTurn } from "~/lib/desktop/scopes.ts";
import { onWaiting, waitingIn, type BrowserWaiting } from "~/lib/desktop/waiting.ts";
import { onPage, pageOf, type ScopePage } from "~/lib/desktop/pages.ts";
import { hasDesktop, invokeDesktop } from "~/lib/desktop/desktop.ts";
import {
  BriefCard,
  Button,
  Callout,
  PageCard,
  RunChip,
  Tag,
  CopyButton,
  OpenInAppCard,
  ProposalCard,
  Prose,
  ReceiptStrip,
  RefusalCard,
  StepList,
  Text,
  ThinkingIndicator,
  type ChangeListRow,
  type ProposalState,
  type ReceiptStripTone,
  type RunState,
  type StepListStep,
  type StepState,
} from "@crewlethq/ui";
import { LayoutDashboardGlyph } from "@crewlethq/icons/glyphs";
import { DiffView } from "~/components/DiffView.tsx";
import {
  type AssistantBriefAction,
  type AssistantBrowserRequest,
  type AssistantPlanStepRequest,
  type AssistantBriefPoint,
  type AssistantBriefCard,
  type AssistantCardEvent,
  type AssistantErrorCard,
  type AssistantPlanRun,
  type AssistantProposalCard,
  type AssistantStepEvent,
  type AssistantTableCard,
  type AssistantTurnAsked,
  type AssistantTurnBrowser,
} from "~/contract/assistant.ts";
import { narrowCard } from "~/protocol/assistantWire.ts";
import { OutsideCard } from "./outside.tsx";
import {
  Plan,
  PlanReplaced,
  PlanUpdated,
  RUN_SETTLING,
  ranLine,
  runKey,
  type RunPending,
} from "./plan.tsx";
import { statusLabel } from "~/lib/work.ts";
import { MODEL_WORDS, renderMarkdown } from "~/lib/markdown.ts";
import { fmtCount, fmtDateTime, fmtDuration, fmtElapsed, fmtExact, fmtTime } from "~/lib/format.ts";
import { accessNames, youNeedWords } from "~/lib/access.ts";
import { remedyFor } from "~/lib/authorityRemedy.ts";
import { crumbsFor } from "../../crumbs.ts";
import { href as hrefOf, useIsShowing } from "../../router.tsx";
import { openInApp, type InAppTarget } from "./openInApp.ts";
import { pageActionPreview, usePageSnapshot, type PageActionPreview } from "../context.ts";
import { changedNothing, type ActionLocal, type ActionLocalState } from "./pageActions.ts";
import { stepUpAhead } from "~/lib/stepUpWords.ts";
import { DraftFile } from "./DraftFile.tsx";
import { drawPhrase, drawValue } from "./changeValue.tsx";
import { phraseText } from "./phrase.ts";
import { Phrase, Phrases } from "./refs.tsx";
import {
  BROWSER_RUN,
  NEEDS_INPUT,
  isOpen,
  needsInput,
  proposalOf,
  usedBrowser,
  asksForSite,
  type ProposalLocal,
  type SendRefusal,
  type StopCause,
  type TurnPhase,
  type TurnView,
} from "./turn.ts";
import { cautionOf } from "./taint.ts";
import { recordWord } from "../brief.ts";

type WireStepState = AssistantStepEvent["state"];
type WireProposalState = AssistantProposalCard["state"];
type WireChangeKind = AssistantProposalCard["changes"][number]["kind"];
type WireWordOp = NonNullable<AssistantProposalCard["changes"][number]["words"]>[number]["op"];
type WireColumnType = AssistantTableCard["columns"][number]["type"];

/** A step's state as `StepList` draws it. */
export const STEP_STATE: Record<WireStepState, StepState> = {
  running: "running",
  done: "done",
  failed: "failed",
  refused: "refused",
  stopped: "stopped",
  waiting: "waiting",
};

/** A turn's phase as `RunChip` draws it. */
export const RUN_STATE: Record<TurnPhase, RunState> = {
  sending: "thinking",
  thinking: "thinking",
  working: "working",
  awaiting_approval: "waiting",
  browsing: "working",
  applying: "applying",
  unconfirmed: "failed",
  refused: "refused",
  completed: "done",
  stopped: "stopped",
  failed: "failed",
  interrupted: "failed",
  expired: "stopped",
  budget_exhausted: "failed",
};

/** A proposal's wire state as `ProposalCard` draws it. */
export const PROPOSAL_STATE: Record<WireProposalState, ProposalState> = {
  proposed: "pending",
  approved: "applying",
  executing: "applying",
  applying: "applying",
  applied: "applied",
  failed: "failed",
  // NOBODY CAN SAY WHETHER IT LANDED: drawn failed, and the one failed
  // proposal that offers Retry, under the same operation key.
  unknown: "failed",
  declined: "declined",
  expired: "expired",
  stale: "stale",
};

/** A change's wire kind as `ChangeList`'s row kind. */
export const CHANGE_KIND: Record<WireChangeKind, ChangeListRow["kind"]> = {
  fact: "fact",
  changed: "changed",
  added: "added",
  removed: "removed",
  text: "text",
};

/** A word's op as `ChangeList`'s word mark. */
export const WORD_OP: Record<WireWordOp, "=" | "+" | "-"> = {
  same: "=",
  added: "+",
  removed: "-",
};

/**
 * How a table's cell, or an entity's fact, is written, by its type: with the
 * formatters the dashboard's own screens use for the same fields, so the
 * drawer and the screens never word one value two ways.
 */
const CELL: Record<WireColumnType, (value: string | number | boolean | null) => string> = {
  text: (v) => (v === null ? "" : String(v)),
  number: (v) => (typeof v === "number" ? fmtExact(v) : v === null ? "" : String(v)),
  tokens: (v) => (typeof v === "number" ? fmtCount(v) : v === null ? "" : String(v)),
  duration: (v) => (typeof v === "number" ? fmtDuration(v) : v === null ? "" : String(v)),
  datetime: (v) => (typeof v === "string" ? fmtDateTime(v) : v === null ? "" : String(v)),
  // A closed set's slug, in the words the work screens name it by (a
  // project's own status words aside, which a card does not carry).
  label: (v) => (typeof v === "string" && v !== "" ? statusLabel(v) : v === null ? "" : String(v)),
};

/** A table's cell as it is drawn, by its column's type. */
export function cellText(type: WireColumnType, value: string | number | boolean | null): string {
  return CELL[type](value);
}

/** The types whose wire value is a number, which a fact carries as a string. */
const NUMERIC = new Set<WireColumnType>(["number", "tokens", "duration"]);

/** A fact's value as it is drawn, by its type. */
export function factText(fact: { value: string; type?: WireColumnType }): string {
  const type = fact.type ?? "text";
  const n = Number(fact.value);
  return CELL[type](NUMERIC.has(type) && fact.value !== "" && Number.isFinite(n) ? n : fact.value);
}

/**
 * Whether a refusal refused the person access, which the drawer draws as "Not
 * permitted": the API's permission codes, or a refusal naming grants, which
 * only the authority table names. Every other refusal (a value not accepted, a
 * record not found, a request the assistant wrote wrong) is not a permission
 * problem and is never drawn as one.
 *
 * NOT WHETHER ACCESS IS THE WAY PAST IT, which the rule that refused says
 * ([refusalWords]): a stale proof names the grants that admitted the person,
 * and a verb the assistant never takes stays with them whatever they hold.
 */
export function isAccessRefusal(refusal: { code: string; grants?: string[] } | undefined): boolean {
  if (!refusal) return false;
  if ((refusal.grants ?? []).length > 0) return true;
  return ACCESS_CODES.has(refusal.code);
}

/** The refusal codes that refuse the person access. */
const ACCESS_CODES: ReadonlySet<string> = new Set([
  "unauthorized",
  "forbidden",
  "access_withdrawn",
  "assistant_not_permitted",
]);

const steps = (n: number) => `${n} ${n === 1 ? "step" : "steps"}`;

/** A run's step count as the chip's meta: none for a turn that took no step. */
const stepMeta = (n: number) => (n > 0 ? steps(n) : undefined);

/** The title of a site run's chip for the turn's other steps. */
export const OTHER_STEPS = "Steps outside the browser";

/**
 * The chip for a site run's other steps (a read, a prepared change): a
 * neutral title, their own count, and the mark of their own state, so it never
 * says a run state beside the one the site's run says. Once the turn has
 * ended, a step it left running or waiting takes the turn's end, never a live
 * mark.
 */
export function otherStepsChipOf(
  list: readonly AssistantStepEvent[],
  phase: TurnPhase,
): {
  state: RunState;
  title: string;
  meta: string;
} {
  const any = (state: WireStepState) => list.some((s) => s.state === state);
  const live = any("running") ? "working" : any("waiting") ? "waiting" : null;
  const state: RunState =
    live !== null
      ? isOpen(phase)
        ? live
        : RUN_STATE[phase]
      : any("failed")
        ? "failed"
        : list.some((s) => s.state === "refused" && !s.refusal?.own_call)
          ? "refused"
          : any("stopped")
            ? "stopped"
            : "done";
  return { state, title: OTHER_STEPS, meta: steps(list.length) };
}

/** The run chip for a turn: its state, the words it says, and what it says beside them. */
export function runChipOf(
  turn: TurnView,
  now: number,
): { state: RunState; title: string; meta?: string } {
  const elapsed = turn.done?.duration_ms ?? Math.max(0, now - Date.parse(turn.askedAt));
  const taken = turn.done?.steps ?? turn.steps.length;
  const state = RUN_STATE[turn.phase];
  switch (turn.phase) {
    case "sending":
    case "thinking":
      // A LATER ROUND IS WORK: once a step has run, the model thinking
      // again is the turn still working, not a turn that has not started.
      if (turn.steps.length > 0) {
        return { state: RUN_STATE.working, title: "Working", meta: fmtElapsed(elapsed) };
      }
      return { state, title: "Thinking" };
    case "working":
      return { state, title: "Working", meta: fmtElapsed(elapsed) };
    case "applying":
      return { state, title: "Applying", meta: stepMeta(taken) };
    case "browsing":
      // ONE RUN FROM START TO END: a hand-off waiting on the person is said,
      // every park on a browser call is the run still at work.
      return needsInput(turn)
        ? { state: RUN_STATE.awaiting_approval, title: NEEDS_INPUT, meta: stepMeta(taken) }
        : { state, title: BROWSER_RUN, meta: fmtElapsed(elapsed) };
    case "awaiting_approval":
      return { state, title: "Waiting for your approval", meta: stepMeta(taken) };
    case "completed": {
      // A TURN READ BACK FROM ITS TRANSCRIPT carries no duration; the time
      // since it was asked is not how long it ran, so it says Done alone.
      const done = turn.done ? `Done in ${fmtDuration(turn.done.duration_ms)}` : "Done";
      // A REFUSED STEP IS SAID ON THE CHIP, never only behind it. One refused
      // for what Ask Crewlet's own call named is the model's to correct or
      // explain, so a completed turn counts it quietly.
      const refused = turn.steps.filter((s) => s.state === "refused");
      if (refused.some((s) => !s.refusal?.own_call)) {
        return {
          state: RUN_STATE.refused,
          title: `${done}, ${steps(refused.length)} refused`,
          meta: stepMeta(taken),
        };
      }
      const meta =
        refused.length > 0 ? `${steps(taken)}, ${refused.length} refused` : stepMeta(taken);
      return { state, title: done, meta };
    }
    case "stopped":
    case "expired": {
      const done = turn.steps.filter((s) => s.state === "done").length;
      return {
        state,
        title: `Stopped after ${fmtDuration(elapsed)}`,
        meta: taken > 0 ? `${done} of ${steps(taken)}` : undefined,
      };
    }
    case "refused": {
      // NOT PERMITTED ONLY FOR AN ACCESS REFUSAL: a value the engine did not
      // accept is not a permission problem.
      const at = turn.steps.find((s) => s.state === "refused");
      if (at && !isAccessRefusal(at.refusal)) {
        return { state, title: "Could not finish", meta: stepMeta(taken) };
      }
      return { state, title: "Not permitted", meta: stepMeta(taken) };
    }
    case "unconfirmed":
      return { state, title: "Could not confirm the change" };
    case "failed":
    case "interrupted":
    case "budget_exhausted": {
      const at = turn.steps.find((s) => s.state === "failed" || s.state === "refused");
      const refused = at?.state === "refused";
      if (refused && isAccessRefusal(at.refusal)) {
        return { state: "refused", title: "Not permitted", meta: stepMeta(taken) };
      }
      if (refused) return { state, title: `Could not finish step ${at.index}` };
      return { state, title: at ? `Failed at step ${at.index}` : "Failed" };
    }
  }
}

/** The phases in which the assistant itself is busy on a turn: not waiting on the person, not applying a change. */
const BUSY: ReadonlySet<TurnPhase> = new Set(["sending", "thinking", "working", "browsing"]);

/**
 * What the thinking indicator says under a turn, or null where it is not
 * drawn: only while the assistant itself is busy on the turn, never while it
 * waits on the person or applies an approved change, which their cards say.
 *
 * WHAT IS HAPPENING NOW, AND FOR HOW LONG: "Stopping", the running step's
 * sentence (the run chip counts its time), or "Thinking" then "Answering" with
 * the time since the question, so a long answer never reads as stalled. The
 * time is its own part (`elapsed`), so a tick changes the number and never
 * the words, whose line would otherwise fade in again every second.
 */
export function thinkingOf(
  turn: TurnView,
  now: number,
): { status: string; elapsed?: string } | null {
  if (!BUSY.has(turn.phase)) return null;
  if (turn.stopping) return { status: "Stopping" };
  const running = turn.steps.filter((step) => step.state === "running").at(-1);
  if (running) return { status: running.label };
  if (turn.phase === "browsing") return { status: needsInput(turn) ? NEEDS_INPUT : BROWSER_RUN };
  const writing = (turn.replies.at(-1)?.text.trim() ?? "") !== "";
  const elapsed = fmtElapsed(Math.max(0, now - Date.parse(turn.askedAt)));
  return { status: writing ? "Answering" : "Thinking", elapsed };
}

/**
 * The shortest step whose time is said. Under it a step said "0.0s", which
 * reads as a step that did nothing rather than one that was quick, so a step
 * that quick says no time at all.
 */
export const STEP_DURATION_FLOOR_MS = 100;

/** A step's time as its line says it, or nothing for one under the floor or not yet ended. */
export function stepDuration(ms: number | undefined): string | undefined {
  return ms === undefined || ms < STEP_DURATION_FLOOR_MS ? undefined : fmtDuration(ms);
}

/** A turn's chip steps as `StepList` draws them; `technical` for an administrator. */
export function stepsOf(turn: TurnView, technical: boolean): StepListStep[] {
  return stepListOf(turn.steps, technical);
}

/**
 * Steps as `StepList` draws them: the engine's sentence for each, its time,
 * why it failed or was refused as prose ([stepNote]), and the request under it.
 */
export function stepListOf(
  steps: readonly AssistantStepEvent[],
  technical: boolean,
): StepListStep[] {
  return steps.map((step) => {
    const duration = stepDuration(step.duration_ms);
    const note = stepNote(step);
    const detail = stepDetail(step, technical);
    return {
      id: step.step_id,
      label: step.label,
      state: STEP_STATE[step.state],
      ...(duration === undefined ? {} : { duration }),
      ...(note === "" ? {} : { note }),
      ...(detail === "" ? {} : { detail }),
    };
  });
}

/** Why a step failed or was refused, in the engine's sentence for a person; empty for any other. */
export function stepNote(step: TurnView["steps"][number]): string {
  if (step.state !== "failed" && step.state !== "refused") return "";
  return step.refusal
    ? [step.refusal.message, step.refusal.hint].filter(Boolean).join(" ")
    : (step.summary ?? "");
}

/**
 * The request a step made, in mono under its sentence, for an administrator.
 *
 * NO TOOL NAME, EVER: "Listing tasks" is what it did; "list_tasks · GET
 * /worklet" is how the engine spells it, which a person does not read.
 */
export function stepDetail(step: TurnView["steps"][number], technical: boolean): string {
  return technical && step.request ? `${step.request.method} ${step.request.route}` : "";
}

/**
 * A model's prose, drawn inert; `dimmed` for an abandoned attempt.
 *
 * NO CARET WHILE IT STREAMS: the turn's `ThinkingIndicator` stands after the
 * answer instead. A caret drawn by the block landed after its last paragraph
 * or list, on a line of its own, and on an empty reply alone above its cards.
 */
export function ReplyProse({ text, dimmed = false }: { text: string; dimmed?: boolean }) {
  // A SILENT ROUND IS STORED as an empty message its cards hang from, and
  // draws nothing of its own, streaming or not.
  if (text.trim() === "") return null;
  return <ProseBlock dimmed={dimmed}>{renderMarkdown(text, MODEL_WORDS)}</ProseBlock>;
}

/**
 * Rendered Markdown as a reply draws it. A DIV, NOT PROSE'S DEFAULT PARAGRAPH:
 * rendered Markdown is blocks (paragraphs, lists), which a <p> may not hold.
 * `prose md` is the class pair the dashboard's Markdown rhythm is written for,
 * as every other rendered body here carries it, so the reply's paragraphs are
 * spaced. An answer whose mentions are chips (`reads.tsx`) is drawn by it too.
 *
 * ITS WORDS READ AT A MEASURE, ITS TABLES AND CODE AT THE THREAD'S WIDTH
 * (`ask-answer`): a measure on the whole block cut a table to a column.
 */
export function ProseBlock({
  children,
  dimmed = false,
}: {
  children: ReactNode;
  dimmed?: boolean;
}) {
  return (
    <Prose as="div" measure="none" dimmed={dimmed} className="prose md ask-answer">
      {children}
    </Prose>
  );
}

/**
 * A proposal's change rows in `ChangeList`'s grammar (D10): the facts first,
 * then WHO WILL SEE THE RESULT where its visibility changes (a share, a
 * comment others are told of, D09), as one more fact, then the changes. A
 * record a row names is drawn as itself, opened with `open`.
 */
export function changeRowsOf(
  proposal: AssistantProposalCard,
  open: (target: InAppTarget) => void,
): ChangeListRow[] {
  const rows = proposal.changes.map((change): ChangeListRow => {
    const note = change.note;
    const base = note === undefined ? { label: change.label } : { label: change.label, note };
    const to = drawPhrase(change.to, change.items, open);
    const from = drawPhrase(change.from, change.from_items, open);
    switch (CHANGE_KIND[change.kind]) {
      case "fact": {
        const value = change.to === undefined && change.from !== undefined ? from : to;
        return { ...base, kind: "fact", value: value.node, block: value.block };
      }
      case "changed":
        return {
          ...base,
          kind: "changed",
          from: from.node,
          to: to.node,
          block: from.block || to.block,
        };
      case "added":
        return { ...base, kind: "added", to: to.node, isNew: change.new === true, block: to.block };
      case "removed":
        return { ...base, kind: "removed", from: from.node, block: from.block };
      case "text": {
        // A TEXT ACROSS LINES (a page's body) IS DRAWN AS THE DOCUMENT IT IS,
        // a line diff the way the page's own History draws it: a word diff
        // ran its headings and bullets into one paragraph and read a line
        // break as a word removed and added again.
        const before = phraseText(change.from);
        const after = phraseText(change.to);
        if (before.includes("\n") || after.includes("\n")) {
          return {
            ...base,
            kind: "fact",
            value: <DiffView aria-label={change.label} before={before} after={after} />,
            block: true,
          };
        }
        return {
          ...base,
          kind: "text",
          words: (change.words ?? []).map((w) => ({ op: WORD_OP[w.op], text: w.text })),
        };
      }
    }
  });
  // THE EXACT REQUEST, which the engine sends to an administrator alone, as
  // the last rows until the card has a "Technical details" disclosure of its
  // own (uilet's ProposalCard `details`).
  const technical = proposal.technical;
  if (technical) {
    rows.push({
      kind: "fact",
      label: "Request (technical details)",
      value: <code>{`${technical.method} ${technical.path}`}</code>,
    });
    if (technical.body) {
      const body = drawValue(technical.body);
      rows.push({
        kind: "fact",
        label: "Request body (technical details)",
        value: body.node,
        block: body.block,
      });
    }
  }
  const audience = proposal.audience ?? [];
  if (audience.length === 0) return rows;
  const facts = rows.findIndex((row) => row.kind !== "fact");
  const at = facts < 0 ? rows.length : facts;
  return [
    ...rows.slice(0, at),
    {
      kind: "fact",
      label: "Who will see it",
      value: <Phrases phrases={audience} sep=", " open={open} />,
    },
    ...rows.slice(at),
  ];
}

/** What the person does with a proposal: the drawer's session answers each. */
export interface ProposalHandlers {
  approve: (proposal: AssistantProposalCard) => void;
  decline: (proposal: AssistantProposalCard) => void;
  /**
   * Ask for an expired or stale change again: a question in the same
   * conversation, so a fresh proposal comes through the normal flow against
   * what is there now, never a replay of the old request.
   */
  prepareAgain: (proposal: AssistantProposalCard) => void;
}

/** The question "Prepare it again" asks, naming the change it was. */
export function prepareAgainQuestion(proposal: AssistantProposalCard): string {
  return `Please prepare that change again (${proposal.title}), from how things stand now.`;
}

/** What the person does with a card that leads somewhere. */
export interface CardHandlers extends ProposalHandlers {
  /**
   * Go to an address the engine built, already checked to be this dashboard's
   * own; `cardId` is the open in app card it was pressed on.
   */
  openHere: (target: InAppTarget, cardId?: string) => void;
  /** Ask a question in this conversation: a brief's follow-up, or its ask action. */
  ask: (question: string) => void;
  /**
   * Work one outside plan step in the desktop browser (ADR-0186), drawn inside
   * that step; absent where the drawer cannot ask one.
   */
  askInBrowser?: (
    request: AssistantBrowserRequest,
    step: AssistantTurnBrowser,
  ) => Promise<SendRefusal | null>;
  /**
   * Ask a plan's own question about one of its steps (`asked`, as the engine
   * records it), in the engine's words: the composer's draft and attachments
   * stay, and the answer is why the engine turned it away (null where it did
   * not); absent where only `ask` is.
   */
  askForPlan?: (
    request: AssistantPlanStepRequest,
    asked: AssistantTurnAsked,
  ) => Promise<SendRefusal | null>;
  /**
   * End a plan step's browser run its plan took back (Walk me through it, or
   * the plan stopped): the app's page there ends, and the run is drawn stopped.
   */
  stopRun?: (turnId: string, cause: StopCause) => void;
  /** Undo a page change from its receipt. */
  undo: (actionId: string) => void;
}

/** A page action's outcome as its receipt's tone. */
export const ACTION_TONE: Record<ActionLocalState, ReceiptStripTone> = {
  applied: "success",
  undone: "neutral",
  elsewhere: "info",
  stale: "warning",
  blocked: "danger",
  invalid: "danger",
  no_handler: "danger",
  unconfirmed: "danger",
};

/**
 * What a page change the person approved nothing for (a pure view change,
 * D11) came to: a receipt in the thread, with Undo while the page still shows
 * what it made of it. A change that came with a card is drawn on the card.
 */
export function ActionReceipt({
  actionId,
  local,
  on,
}: {
  actionId: string;
  local: ActionLocal;
  on: CardHandlers;
}) {
  return (
    <ReceiptStrip
      tone={ACTION_TONE[local.state]}
      actions={
        local.undoable ? (
          <Button size="small" variant="ghost" onClick={() => on.undo(actionId)}>
            Undo
          </Button>
        ) : undefined
      }
    >
      {changedNothing(local.state) && local.state !== "undone"
        ? `${local.words} Nothing changed.`
        : local.words}
    </ReceiptStrip>
  );
}

/** A screen's preview row in `ChangeList`'s grammar: what it sets, from what. */
function previewRow(row: PageActionPreview["rows"][number]): ChangeListRow {
  // A PROPOSED FILE IS DRAWN, by its name, its type and a thumbnail.
  const next = row.file
    ? { node: <DraftFile file={row.file} ground={row.fileGround} />, block: false }
    : drawValue(row.next, row.items);
  if (row.current === null || (row.file && row.current === "(empty)")) {
    return { kind: "added", label: row.field, to: next.node, isNew: false, block: next.block };
  }
  if (!row.file && row.current === row.next) {
    return { kind: "fact", label: row.field, value: next.node, block: next.block };
  }
  const current = drawValue(row.current, row.currentItems);
  return {
    kind: "changed",
    label: row.field,
    from: current.node,
    to: next.node,
    block: current.block || next.block,
  };
}

/**
 * The screen's own account of a page proposal still waiting on the person,
 * or null where the card keeps the engine's rows: an action no screen here
 * declares, a payload its parser refuses, or a card already decided.
 */
export function screenPreviewOf(proposal: AssistantProposalCard): PageActionPreview | null {
  if (proposal.scope !== "page" || proposal.state !== "proposed" || !proposal.page_action) {
    return null;
  }
  return pageActionPreview(proposal.page_action.name, proposal.page_action.payload);
}

/** A proposal card, at its state now: a write or a page change, never a browser call. */
function Proposal({
  proposal,
  local,
  on,
}: {
  proposal: AssistantProposalCard & { scope: "server" | "page" };
  local: ProposalLocal | undefined;
  on: CardHandlers;
}) {
  const open = on.openHere;
  // THE PAGE UNDER THE DRAWER IS READ AGAIN AS IT MOVES, so the card's rows
  // and its gate are the screen's as it is now.
  usePageSnapshot();
  const screen = screenPreviewOf(proposal);
  const unknown = proposal.state === "unknown";
  const stale = local?.pageMoved === true && proposal.state === "proposed";
  const state: ProposalState = stale ? "stale" : PROPOSAL_STATE[proposal.state];
  // A FAILED CARD SAYS WHY in the page's words where the page refused it
  // here first, else the engine's; one nobody could confirm says so in the
  // card's own words (failureOutcome) and never "Nothing changed.".
  const failure = local?.failure ?? proposal.failure?.refusal.message;
  const refusal = local?.refusal;
  return (
    <ProposalCard
      title={proposal.title}
      subtitle={scopeLine(proposal.scope, proposal.own)}
      scope={proposal.scope}
      state={state}
      // A CHANGE PREPARED AFTER OUTSIDE TEXT SAYS SO FIRST (D25), naming the
      // surface the turn read it in; the person weighs whether that text
      // asked for it.
      caution={proposal.taint ? cautionOf(proposal.taint) : undefined}
      // WHAT IT DOES LEADS THE CARD, above every row, in the engine's words:
      // what a destructive change takes away (ADR-0055), never only a
      // struck-through row among the others.
      summary={proposal.summary ? <Phrase phrase={proposal.summary} open={open} /> : undefined}
      changes={screen ? screen.rows.map(previewRow) : changeRowsOf(proposal, open)}
      note={proposal.note ? <Phrase phrase={proposal.note} open={open} /> : undefined}
      // THE SCREEN'S GATE HOLDS APPROVE, with its sentence, before the person
      // presses anything; the page checks it again when it applies the change.
      approveBlocked={screen?.blocked ?? undefined}
      approveLabel={proposal.approve_label}
      // WHAT APPROVING INVOLVES, said before the press: the engine's own
      // step-up flag (the identity check the approval may ask for) and the
      // proposal's expiry, after which the engine refuses the approval.
      stepUp={proposal.step_up === true}
      labels={{ stepUpAhead: stepUpAhead("Approving") }}
      expiresAt={proposal.expires_at}
      onApprove={() => on.approve(proposal)}
      onDecline={() => on.decline(proposal)}
      onPrepareAgain={
        state === "expired" || state === "stale" ? () => on.prepareAgain(proposal) : undefined
      }
      onRetry={unknown || proposal.failure?.retryable ? () => on.approve(proposal) : undefined}
      receipt={
        proposal.receipt ? <Phrase phrase={proposal.receipt.summary} open={open} /> : undefined
      }
      failure={failure}
      failureOutcome={unknown ? "unknown" : undefined}
      // THE ROUTE'S NEXT STEP, on its own line in the failure strip, where the
      // engine's own refusal is shown (never beside the drawer's own words).
      failureHint={local?.failure ? undefined : proposal.failure?.refusal.hint}
      // A DECISION THE ENGINE REFUSED, or nobody answered, while the card
      // still waits: said above the decision, until the next press clears it.
      decisionRefusal={
        refusal ? { sentence: refusal.sentence, hint: refusal.hint ?? undefined } : undefined
      }
    />
  );
}

/**
 * Where a change lands, as the card's subtitle. Only where: the card's tag
 * says its state ("Needs your approval", "Saved"), so the line does not.
 */
export function scopeLine(scope: AssistantProposalCard["scope"], own = false): string {
  if (scope === "page") return "This page only";
  return own ? "Only for you" : "For the company";
}

/** A crumb that is a record's raw id (a UUID), which a person does not read. */
const RAW_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * Where an address goes, as a trail of the dashboard's own crumbs, without a
 * raw id: "Live › Turns", never "Live › Turns › 01a175e0-6ced-...". The card's
 * title names the record.
 */
export function placeOf(target: InAppTarget): string {
  return crumbsFor(target.path)
    .map((c) => c.label)
    .filter((label) => !RAW_ID.test(label.trim()))
    .join(" › ");
}

/**
 * What a refusal card says, and whether a permission is the way past it.
 *
 * THE RULE'S REASON DECIDES, through the dashboard's remedy table
 * ([remedyFor]), never the grants alone: a stale proof names the grants that
 * admitted the person, and an artifact names the admin override beside its
 * owner's share. Deciding by the code and the grants, the card said "You do
 * not have permission", offered a request to an admin and said the assistant
 * acts with the person's access for every refusal on authority, a proof to
 * confirm and a verb the assistant never takes among them, and told an admin
 * whose proof had gone stale that they needed Admin.
 *
 * WHERE ACCESS IS NOT THE WAY PAST, THE ENGINE'S OWN SENTENCE (`message`),
 * which follows the rule. Not `REFUSAL_SENTENCES`, which word a screen's own
 * requests (an `unnamed` there is a bug in the screen): this request was the
 * assistant's.
 */
function refusalWords(refusal: AssistantErrorCard["refusal"]): { access: boolean; why: string } {
  const grants = refusal.grants ?? [];
  const access = remedyFor(refusal.reason ?? "", grants).namesAccess;
  return { access, why: access ? youNeedWords(grants) : refusal.message };
}

/**
 * A brief row's action as its one press: an open the engine built, followed
 * only where it is one of this dashboard's own addresses, or a question asked
 * in the conversation. Anything else draws no button.
 */
function briefPress(
  action: AssistantBriefAction,
  on: CardHandlers,
): { label: string; onSelect: () => void } | undefined {
  if (action.kind === "ask") {
    const question = action.question;
    return question ? { label: action.label, onSelect: () => on.ask(question) } : undefined;
  }
  const target = action.link ? openInApp(action.link.href) : null;
  return target ? { label: action.label, onSelect: () => on.openHere(target) } : undefined;
}

/**
 * A room brief's point's press: the room, opened at the message it came from,
 * which the room draws flashed (a reply in its thread). The address is the
 * room screen's own, built from the source the engine read back, never from
 * the model's words.
 */
function pointPress(
  point: AssistantBriefPoint,
  on: CardHandlers,
): { label: string; onSelect: () => void } | undefined {
  const { channel_id, message_id, thread_root } = point.source;
  const target = openInApp(hrefOf(["chatlet", channel_id], { message: message_id }));
  if (!target) return undefined;
  return {
    label: thread_root ? "Open the thread" : "Open the message",
    onSelect: () => on.openHere(target),
  };
}

/**
 * A brief, drawn by the design system's `BriefCard`: what it covers (the page,
 * or the one record it was limited to) and when it was read, what the page is
 * about, the ranked rows with their presses, the context line, and the
 * follow-ups, each asked in this conversation.
 *
 * THE VERDICT IS THE CARD'S, FROM THE ROWS: whether anything needs the reader
 * is the number of rows the engine kept (ADR-0062), which `BriefCard` counts
 * into its head, so nothing here passes a verdict of its own.
 */
function Brief({ brief, on }: { brief: AssistantBriefCard; on: CardHandlers }) {
  const record = brief.scope.record;
  const word = record ? recordWord(record) : null;
  const scope =
    record && word
      ? `${word.charAt(0).toUpperCase()}${word.slice(1)} ${record.id}`
      : brief.scope.title;
  return (
    <BriefCard
      scope={scope}
      asOf={`As of ${fmtTime(brief.as_of)}`}
      about={brief.about}
      needs={brief.needs.map((need) => ({
        key: `${need.ref.kind}:${need.ref.id}`,
        text: need.text,
        ...(need.detail ? { detail: need.detail } : {}),
        tone: need.tone,
        action: briefPress(need.action, on),
      }))}
      points={(brief.points ?? []).map((point) => ({
        key: point.source.message_id,
        text: point.text,
        source: pointPress(point, on),
      }))}
      context={brief.context}
      followUps={brief.follow_ups.map((question) => ({
        key: question,
        question,
        onSelect: () => on.ask(question),
      }))}
    />
  );
}

/**
 * An open in app card, opened while its page is the one showing: "Opened" once
 * pressed, and not drawn where the person was there before, so Open here is
 * never a press that changes nothing.
 */
function OpenTarget({
  title,
  target,
  opened,
  onOpenHere,
}: {
  title: string;
  target: InAppTarget;
  opened: boolean;
  onOpenHere: () => void;
}) {
  // A PAGE THAT TAKES ITS ARRIVAL OFF THE ADDRESS (a form's `open=`) is still
  // the one opened, so an opened card asks for its path alone.
  const showing = useIsShowing(target.path, opened ? {} : target.query);
  // ALREADY OPEN BESIDE THE CONVERSATION before anything was pressed: a card
  // that would only say so offers nothing, and is not drawn.
  if (showing && !opened) return null;
  return (
    <OpenInAppCard
      icon={<LayoutDashboardGlyph size="md" />}
      title={title}
      path={placeOf(target)}
      href={hrefOf(target.path, target.query)}
      onOpenHere={onOpenHere}
      state={showing ? "opened" : "ready"}
    />
  );
}

/** What a plan card reads from the whole thread: each plan's latest card, its runs, and the proposals. */
export interface ThreadPlans {
  /** The card holding each plan's highest revision, by plan id. */
  latest: ReadonlyMap<string, string>;
  /** Every proposal card the thread holds, by proposal id. */
  proposals: ReadonlyMap<string, AssistantProposalCard>;
  /**
   * The conversation's active plan: the plan of its newest plan card, by the
   * engine's own rule (`plan.Active`). Every other plan is replaced.
   */
  active: string | null;
  /** The newest turn worked in the desktop browser for each plan step, by [runKey]. */
  runs: ReadonlyMap<string, TurnView>;
  /** The conversation was deleted: it takes no more questions, so nothing picks a run up. */
  deleted: boolean;
}

/**
 * The thread's plans, runs and proposals, from its cards and turns in the
 * order they came, in a conversation `deleted` or not.
 */
export function threadPlansOf(
  cards: Iterable<AssistantCardEvent>,
  turns: readonly TurnView[] = [],
  deleted = false,
): ThreadPlans {
  const latest = new Map<string, string>();
  const revision = new Map<string, number>();
  const proposals = new Map<string, AssistantProposalCard>();
  let active: string | null = null;
  for (const event of cards) {
    const { plan, proposal } = event.card;
    if (event.card.type === "plan" && plan) {
      active = plan.plan_id;
      if (plan.revision >= (revision.get(plan.plan_id) ?? 0)) {
        latest.set(plan.plan_id, event.card_id);
        revision.set(plan.plan_id, plan.revision);
      }
    }
    if (event.card.type === "proposal" && proposal) proposals.set(proposal.proposal_id, proposal);
  }
  const runs = new Map<string, TurnView>();
  for (const turn of turns) {
    if (turn.browser) runs.set(runKey(turn.browser.plan_id, turn.browser.step), turn);
  }
  return { latest, proposals, active, runs, deleted };
}

/** What a browser hand-off's step says before the person's cue. */
const HANDOFF_CUE = /^Your turn in your browser: /;

/** What the desktop app says the person's turn in its browser is, for a turn's scope in this tab. */
function useBrowserWaiting(turn: string): BrowserWaiting | null {
  return useSyncExternalStore(onWaiting, () => {
    const scope = scopesOfTurn(turn)[0];
    return scope ? waitingIn(scope) : null;
  });
}

/** The calls that worked the person's browser, the rows of a run's action list. */
const ACTION_TOOLS: ReadonlySet<string> = new Set([
  "browser_open",
  "browser_use_tab",
  "browser_tabs",
  "browser_read",
  "browser_act",
  "browser_handoff",
]);

/**
 * A run's browser calls as its action list's rows: what each did once its
 * page answered (the engine's words: "Clicked “Generate”", "Downloaded
 * AuthKey_X.p8", "Failed: …"), what it is doing while it runs.
 */
export function browserRowsOf(steps: readonly AssistantStepEvent[]): StepListStep[] {
  // ONLY WHAT RAN THERE: a call refused before it ran is no action, and a site
  // counts once it opened, never while the app asks nor once it was declined.
  const calls = steps.filter(
    (s) =>
      ACTION_TOOLS.has(s.tool) && usedBrowser(s) && (!asksForSite(s.tool) || s.state === "done"),
  );
  return stepListOf(calls, false).map((row, i) => {
    const step = calls[i]!;
    const said = step.state !== "running" && step.state !== "waiting" ? step.summary : undefined;
    if (!said) return row;
    // THE ROW IS WHAT IT DID, a failure's reason included in those words.
    const { note: _, ...rest } = row;
    return { ...rest, label: said };
  });
}

/** Bring the desktop app's browser forward as it is (`browser.show`), where the app can. */
function showBrowser(): void {
  void invokeDesktop("browser.show", {}).catch(() => {});
}

/** The site a page's address is on, or the address itself where it is not one. */
function siteOf(url: string): string {
  try {
    return new URL(url).host || url;
  } catch {
    return url;
  }
}

/** The page a turn's scope is on, read again whenever the app shows another. */
function useScopePage(turn: string): ScopePage | null {
  return useSyncExternalStore(onPage, () => {
    const scope = scopesOfTurn(turn)[0];
    return scope ? pageOf(scope) : null;
  });
}

/**
 * A plan step's run in the desktop browser, drawn inside the step (ADR-0186)
 * from the turn the engine bound to it, the way a desktop assistant draws its
 * browser: Needs your input while the run waits on the person (the app asking
 * to allow a step, or a hand-off), the live page with its still and a press
 * that brings the browser forward, and Used the browser, one row per action.
 * A change it prepared is its card. How it ended is said only where its
 * plan step draws it, from the engine's record of its end and never the
 * turn's own words: while the plan is read again it is being read (or says
 * nothing where its step says why the engine refused that read), a run
 * stopped says so, and one the plan holds no record of once read (a step
 * made current again since, or an answer that left the step open) says
 * nothing, leaving the step its own press.
 */
export function RunInStep({
  turn,
  ended,
  on,
  plans,
  inPlan = true,
}: {
  turn: TurnView;
  /** The plan's record of its step's run, and whether the plan is still read for it. */
  ended?: { record: AssistantPlanRun | undefined; pending: RunPending };
  on: CardHandlers;
  plans: ThreadPlans | undefined;
  /** A plan step's run, which draws the changes it prepared; a site's run leaves them to its answer. */
  inPlan?: boolean;
}) {
  const live = isOpen(turn.phase);
  const rows = browserRowsOf(turn.steps);
  const waiting = live
    ? turn.steps.findLast((s) => s.state === "waiting" || s.state === "running")
    : undefined;
  // THE PERSON'S TURN IN THE BROWSER, as the app says it for this run's scope;
  // the hand-off's own step says it where the app does not. The app draws the
  // question itself, never the page: this points at the browser.
  const app = useBrowserWaiting(turn.id);
  const page = useScopePage(turn.id);
  const cue = waiting?.tool === "browser_handoff" ? waiting.label.replace(HANDOFF_CUE, "") : null;
  const needs =
    live && app === "approval"
      ? "Allow the step in your browser."
      : cue !== null
        ? cue
        : waiting !== undefined && asksForSite(waiting.tool) && waiting.state === "waiting"
          ? "Answer the Crewlet app's question about the site."
          : live && app === "handoff"
            ? "Finish in your browser, then press Continue there."
            : null;
  const shows = hasDesktop("browser.show");
  const asking = turn.cards.filter((c) => {
    const p = proposalOf(c);
    return p !== null && p.scope !== "browser";
  });
  const waitsOn = asking.map(proposalOf).find((p) => p?.state === "proposed");
  const recorded = ended?.record?.turn_id === turn.id ? ended.record : undefined;
  const actions = rows.length === 1 ? "1 action" : `${rows.length} actions`;
  return (
    <span className="plan-card-run">
      {needs !== null ? (
        <span className="plan-card-needs" role="status">
          <Tag size="sm" variant="warning">
            {NEEDS_INPUT}
          </Tag>
          <Text variant="caption" as="span">
            {needs}
          </Text>
          {shows ? (
            <Button size="small" variant="secondary" onClick={showBrowser}>
              Show the browser
            </Button>
          ) : null}
        </span>
      ) : waitsOn ? (
        <Callout variant="info" title={NEEDS_INPUT}>
          {`Approve “${waitsOn.title}” below.`}
        </Callout>
      ) : live ? (
        <ThinkingIndicator status={turn.stopping ? "Stopping" : BROWSER_RUN} />
      ) : null}
      {live && page ? (
        <PageCard
          title={page.title || siteOf(page.url)}
          site={siteOf(page.url)}
          thumbnail={page.still ? { src: page.still, alt: `The page ${page.title}` } : undefined}
          loading={page.loading}
          action={shows ? { label: "Show the browser", onPress: showBrowser } : undefined}
        />
      ) : null}
      {rows.length > 0 ? (
        <RunChip
          state={live ? RUN_STATE.browsing : RUN_STATE.completed}
          title={`Used the browser (${actions})`}
          defaultOpen={false}
        >
          <StepList label="In your browser" steps={rows} />
        </RunChip>
      ) : null}
      {/* A PLAN STEP DRAWS ITS RUN'S CHANGES, which no answer in the thread
          does; a site's run in its turn leaves them to the turn's answer. */}
      {inPlan
        ? asking.map((event) => (
            <CardBlock
              key={event.card_id}
              event={event}
              local={turn.proposals[proposalOf(event)!.proposal_id]}
              on={on}
              opened={false}
              plans={plans}
            />
          ))
        : null}
      {live || !ended ? null : recorded ? (
        ranLine(recorded) ? (
          <Text variant="caption" tone="secondary" as="span">
            {ranLine(recorded)}
          </Text>
        ) : (
          <Callout variant="warning" title="Not done in your browser">
            {recorded.said}
          </Callout>
        )
      ) : turn.refusal ? (
        <Callout variant="warning" title="Not started in your browser">
          {turn.refusal.sentence}
        </Callout>
      ) : ended.pending === "reading" ? (
        <Text variant="caption" tone="secondary" as="span">
          {RUN_SETTLING}
        </Text>
      ) : ended.pending === "refused" ? null : turn.error ? (
        <Callout variant="danger" title="Stopped in your browser">
          {turn.error.message}
        </Callout>
      ) : turn.phase === "stopped" || turn.phase === "expired" ? (
        <Callout variant="neutral" title="Stopped in your browser">
          {runStopped(turn, plans?.deleted ?? false)}
        </Callout>
      ) : null}
    </span>
  );
}

/** Why a plan step's run this tab saw stop was stopped, by what stopped it. */
const RUN_STOPPED_BY: Record<StopCause, string> = {
  you: "You stopped it.",
  plan_stopped: "The plan was stopped.",
  plan_guided: "You switched to Walk me through it.",
  step_reopened: "Its step was made current again.",
  conversation_deleted: "Its conversation was deleted.",
};

/**
 * Why a plan step's run stopped, in one line, and what picks the step up:
 * nothing in a deleted conversation (`deleted`), which takes no more
 * questions, whatever stopped the run.
 */
function runStopped(turn: TurnView, deleted: boolean): string {
  const why =
    turn.phase === "expired"
      ? "It waited past its time."
      : turn.stoppedBy
        ? RUN_STOPPED_BY[turn.stoppedBy]
        : "It was stopped before it finished.";
  if (deleted) return `${why} Nothing more was done there.`;
  return `${why} Nothing more was done there; the step's Try again picks it up.`;
}

/** One card of an answer, drawn as the design system's component for its kind. */
export function CardBlock({
  event,
  local,
  on,
  opened,
  plans,
}: {
  event: AssistantCardEvent;
  local: ProposalLocal | undefined;
  on: CardHandlers;
  /** Whether this card's place was opened beside the conversation. */
  opened: boolean;
  /** The thread's plans and proposals; left out, a plan card is the latest of its plan. */
  plans?: ThreadPlans;
}): ReactNode {
  const card = narrowCard(event.card);
  if (card === null) {
    return (
      <Callout variant="neutral">
        This answer carries a card this version of the dashboard cannot draw. Reload to see it.
      </Callout>
    );
  }
  switch (card.type) {
    case "table":
    case "entity":
    case "oversize":
      // A READ IS NEVER A CARD: its answer draws it, as a chip where the
      // answer names it and on the Also looked up line where it does not
      // (`reads.tsx`). Reaching here is a caller that skipped `Answer`.
      throw new Error(`The ${card.type} read is drawn by its answer, never as a card`);
    case "proposal": {
      // A BROWSER CALL IS NEVER A CARD (ADR-0186): the desktop app asks the
      // person where the step happens, and the turn's step says what it did.
      const proposal = card.proposal;
      return proposal.scope === "browser" ? null : (
        <Proposal proposal={{ ...proposal, scope: proposal.scope }} local={local} on={on} />
      );
    }
    case "open_in_app": {
      const { link, permitted } = card.open_in_app;
      const target = permitted ? openInApp(link.href) : null;
      if (!target) {
        return (
          <RefusalCard title={link.label} heading="You cannot open this from here.">
            {permitted
              ? "The address is not one of this dashboard's pages."
              : "Your access does not include it."}
          </RefusalCard>
        );
      }
      return (
        <OpenTarget
          title={link.label}
          target={target}
          opened={opened}
          onOpenHere={() => on.openHere(target, event.card_id)}
        />
      );
    }
    case "open_outside":
      return <OutsideCard card={card.open_outside} />;
    case "plan": {
      // A LATER REVISION IN THE THREAD replaces this one, which folds to a line,
      // as does a plan a newer plan of the conversation replaced.
      const latest = plans?.latest.get(card.plan.plan_id);
      if (latest !== undefined && latest !== event.card_id) {
        return <PlanUpdated title={card.plan.title} />;
      }
      if (plans && plans.active !== null && plans.active !== card.plan.plan_id) {
        return <PlanReplaced title={card.plan.title} />;
      }
      return (
        <Plan
          cardId={event.card_id}
          card={card.plan}
          on={on}
          proposals={plans?.proposals}
          runs={plans?.runs}
          drawRun={(turn, run, pending) => (
            <RunInStep turn={turn} ended={{ record: run, pending }} on={on} plans={plans} />
          )}
        />
      );
    }
    case "error": {
      const { refusal, phrase } = card.error;
      // THE CARD'S OWN NEXT STEP, or else the refusal's: the engine's words,
      // never the route's `hint`, which only the model reads.
      const hint = card.error.hint ?? refusal.hint;
      const asked = phrase ? `${phrase.charAt(0).toUpperCase()}${phrase.slice(1)}` : undefined;
      // A REFUSAL THAT REFUSED NO ACCESS (a value not accepted, a record not
      // found) is a warning, never a refusal card.
      if (!isAccessRefusal(refusal)) {
        return (
          <Callout variant="warning" title={asked ?? "This could not be done"}>
            {refusal.message}
            {hint ? ` ${hint}` : ""}
          </Callout>
        );
      }
      const { access, why } = refusalWords(refusal);
      return (
        <RefusalCard
          // THE HEAD NAMES WHAT WAS ASKED FOR ("Read the fleet"), and the
          // card's own tag says it was not permitted; the sentence says why.
          title={asked ?? "Not permitted"}
          heading={access && phrase ? `You do not have permission to ${phrase}.` : undefined}
          actions={
            // A REQUEST FOR ACCESS ONLY WHERE ACCESS CLEARS IT: anywhere else
            // an admin could grant nothing that changes the answer.
            access ? (
              <CopyButton
                size="small"
                text={`Please give me ${accessNames(refusal.grants ?? [])} access${phrase ? ` to ${phrase}` : ""}.`}
                label="Copy a request to an admin"
              />
            ) : undefined
          }
        >
          {why}
          {hint ? ` ${hint}` : ""}
          {/* A REFUSED READ IS NOT A CHANGE: the sentence fits a read and a write. */}
          {access ? " Ask Crewlet acts with your access only, so it cannot do this for you." : ""}
        </RefusalCard>
      );
    }
    case "notice":
      return (
        <Callout variant={card.notice.tone === "warning" ? "warning" : "info"}>
          {card.notice.text}
        </Callout>
      );
    case "brief":
      return <Brief brief={card.brief} on={on} />;
  }
}

/** A Try again for a turn that failed for a reason the engine says may pass. */
export function RetryButton({ onRetry }: { onRetry: () => void }) {
  return (
    <Button size="small" variant="secondary" onClick={onRetry}>
      Try again
    </Button>
  );
}
