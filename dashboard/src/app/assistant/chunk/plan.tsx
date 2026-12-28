/**
 * A plan, as Ask Crewlet answers "help me finish the Google Play setup" or a
 * goal it composed: the engine's steps and where each stands, redrawn from the
 * plan route. A setup's setting is filled on its page and asked as one
 * approval, a key is pointed at for the person to paste, a goal's change is
 * prepared then approved from its step with its screen open, and a step at the
 * vendor shows its page, the values to copy and how it is checked. Nothing
 * here decides a step: the drawer only asks, and draws what the engine answers.
 *
 * IN THE DESKTOP APP, a plan whose steps the app's browser can work asks how
 * to work it, and starts at the person's press on one of the two ways
 * (ADR-0186), which then folds to a line saying what was recorded. With Let
 * Ask Crewlet do it, the plan runner (`planRunner.ts`) works each step in turn:
 * it asks the app to start a vendor step's scope on the sites the engine
 * named and Ask Crewlet to work it there, saves a key the step downloaded
 * where the plan names, and watches a step it can see done. The run is drawn
 * inside its step, and the plan keeps the step under way in view.
 *
 * ONE NEXT ACTION: only the current step shows its body and buttons; the
 * others fold to their title and state, and a plan a newer one replaced folds
 * to a line (`blocks.tsx`).
 */

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import {
  announce,
  Button,
  Callout,
  Card,
  ChoiceButtons,
  Clamp,
  Copyable,
  Inline,
  Stepper,
  Tag,
  Text,
  useMediaMatch,
  type ChoiceButtonOption,
  type StepperPlanMark,
  type StepperPlanState,
} from "@crewlethq/ui";
import {
  ASSISTANT_BROWSER_MAX_SITES,
  ASSISTANT_PLAN_LABEL_APPROVE,
  ASSISTANT_PLAN_LABEL_AUTO,
  ASSISTANT_PLAN_LABEL_CHECK,
  ASSISTANT_PLAN_LABEL_CONTINUE,
  ASSISTANT_PLAN_LABEL_DO_IT,
  ASSISTANT_PLAN_LABEL_DONE,
  ASSISTANT_PLAN_LABEL_GUIDE,
  ASSISTANT_PLAN_LABEL_OPEN,
  ASSISTANT_PLAN_LABEL_PREPARE,
  ASSISTANT_PLAN_LABEL_REOPEN,
  ASSISTANT_PLAN_LABEL_RETRY,
  ASSISTANT_PLAN_LABEL_SHOW_FIELD,
  type AssistantPlanBrowserIdentity,
  type AssistantPlanCard,
  type AssistantPlanMode,
  type AssistantPlanRun,
  type AssistantPlanStep,
  type AssistantPlanStepRequest,
  type AssistantPlanStepState,
  type AssistantProposalCard,
} from "~/contract/assistant.ts";
import { PHONE_QUERY } from "~/app/layout.ts";
import { ConfirmModal } from "~/components/Modal.tsx";
import { newActOpID } from "~/protocol/act.ts";
import { call, versioned } from "~/protocol/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { retryAfterMs, throttledWaitMs } from "~/protocol/retry.ts";
import { RETRY_AFTER_MAX_MS, UNAVAILABLE_RETRY_MS } from "~/contract/retry.ts";
import { refusalText } from "~/lib/refusal.ts";
import { on as onBus } from "../bus.ts";
import { useAssistantControl } from "../control.ts";
import { draftPaths, fillDraft } from "../context.ts";
import { clearSpotlight, spotlight } from "../spotlight.ts";
import { setupPath } from "~/lib/setupPath.ts";
import { scrollerOf } from "~/lib/scroller.ts";
import { focusOnPage, useKeptFocus } from "~/lib/focusLanding.ts";
import { focusQuietly } from "~/lib/wizardFocus.ts";
import { hasDesktop, invokeDesktop, isDesktopError } from "~/lib/desktop/desktop.ts";
import {
  armFile,
  heldListed,
  formSlot,
  identitySlot,
  letGoPlan,
  onHandedFile,
  onHeldList,
  waitingFile,
  type HandedFile,
} from "~/lib/desktop/handoff.ts";
import { endScope, holdScope, type StepUpload } from "~/lib/desktop/scopes.ts";
import type { CardHandlers } from "./blocks.tsx";
import { openInApp, type InAppTarget } from "./openInApp.ts";
import { OutsideCard } from "./outside.tsx";
import { saveHeldKey } from "./saveKey.ts";
import { accessApi, refusalWords } from "~/lib/seatAccess/api.ts";
import {
  answeredAfter,
  arm,
  busyOf,
  checkedHere,
  checkedWithinGap,
  claim,
  claimReread,
  failedOf,
  FINISHED,
  guideAct,
  holdOf,
  isOneShot,
  leftAuto,
  moveBack,
  movingOn,
  nextSend,
  noteAnswered,
  noteBusy,
  noteBack,
  noteChecked,
  noteFailed,
  noteMove,
  noteOut,
  notePresses,
  noteReread,
  noteSaved,
  noteStopped,
  noteWatching,
  onRunner,
  outOn,
  mayRun,
  onRevision,
  PREPARE_AGAIN,
  proceededAt,
  proceededOn,
  readHeldOn,
  readRefused,
  readsInPlace,
  readWaitFrom,
  rearm,
  rereadFailedOf,
  savedHere,
  sawAct,
  sawDone,
  sawDrawn,
  sawMarked,
  sawMarkOn,
  sawPresses,
  ranItsStep,
  runnerAct,
  startsAnswer,
  stoppedOf,
  runnerVersion,
  takeRun,
  takingRun,
  tookRun,
  watchDelay,
  watchedLong,
  watchedOut,
  watchedOutAt,
  watchKey,
  unclaim,
  type OneShot,
  type RunnerAct,
  type StepFacts,
} from "./planRunner.ts";
import {
  claimedElsewhere,
  claimedOn,
  claimOf,
  isLeased,
  type LeasedAct,
  handBacks,
  handedBack,
  handedBackSince,
  leaseRound,
  startedOver,
  turnedAway,
} from "./planLease.ts";
import { holdsMessages, onTurnDone, onWritten, useHoldsMessages } from "./session.ts";
import { isOpen, type StopCause, type TurnView } from "./turn.ts";
import { planWrittenAfterOf, TAINTED_STEP } from "./taint.ts";
import {
  beginFill,
  filled,
  onFillSettled,
  pendingFill,
  ringWhenApplied,
  stopFill,
  stopRing,
} from "./planFill.ts";

/** The kit's words for a state the wire spells with an underscore. */
const STATE: Record<AssistantPlanStepState, StepperPlanState> = {
  done: "done",
  next: "next",
  waiting: "waiting",
  failed: "failed",
  optional: "optional",
  skipped: "skipped",
  set_aside: "set-aside",
  not_needed: "not-needed",
  in_progress: "in-progress",
  checking: "checking",
};

/** How long a filled field stays in view on a phone before the panel comes back. */
const FILL_SHOWN_MS = 1800;

/** The proposal states whose approval is on its way. */
const APPLYING: ReadonlySet<string> = new Set(["approved", "executing", "applying"]);

/** What the person is doing to one step, before the engine answers. */
type Local = { step: string; state: "in_progress" | "checking" } | null;

/** The plan's moves, as the drawer sends them. */
type Move = "check" | "skip" | "stop" | "reopen" | "resume";

const MOVE_ROUTE = {
  check: "POST /assistant/cards/{id}/plan/check",
  skip: "POST /assistant/cards/{id}/plan/skip",
  stop: "POST /assistant/cards/{id}/plan/stop",
  reopen: "POST /assistant/cards/{id}/plan/reopen",
  resume: "POST /assistant/cards/{id}/plan/resume",
} as const;

/** The runner's claim on a step's act, and its hand-back unstarted ([planLease.ts]). */
const LEASE_ROUTE = {
  claim: "POST /assistant/cards/{id}/plan/claim",
  release: "POST /assistant/cards/{id}/plan/release",
} as const;

/**
 * How tall a plan stands before it folds behind Show more: about ten compact
 * rows (26rem) and the nine 8px gaps the kit sets between them.
 */
const PLAN_FOLD = "30.5rem";

/**
 * The two ways to work a plan the desktop browser can do, the first
 * recommended there. Each is a button that acts at once: a radio must not act
 * as the arrow keys move its selection.
 */
const MODE_OPTIONS = [
  {
    value: "auto",
    label: ASSISTANT_PLAN_LABEL_AUTO,
    detail: "Ask Crewlet works each step in your browser while you watch and approve.",
  },
  {
    value: "guide",
    label: ASSISTANT_PLAN_LABEL_GUIDE,
    detail: "Step-by-step instructions and links. You do each step.",
  },
] as const satisfies readonly (ChoiceButtonOption & { value: AssistantPlanMode })[];

/** The question the two ways answer, which names their group. */
const MODE_QUESTION = "How do you want to do this?";

/** The words of the way `mode` the plan records. */
const modeLabel = (mode: AssistantPlanMode): string =>
  MODE_OPTIONS.find((o) => o.value === mode)!.label;

type Link = NonNullable<AssistantPlanStep["open"]>;

const NO_PROPOSALS: ReadonlyMap<string, AssistantProposalCard> = new Map();
const NO_RUNS: ReadonlyMap<string, TurnView> = new Map();

/** A plan step's key among a thread's browser runs. */
export const runKey = (plan: string, step: string): string => `${plan}\u0000${step}`;

/**
 * What a step's browser run that left its goal met says under it: done, or
 * found already so, with its one line; undefined for any other end.
 */
export function ranLine(run: AssistantPlanRun | undefined): string | undefined {
  if (!run || !ranItsStep(run)) return undefined;
  return `${run.outcome === "already" ? "Already so" : "Done"} in your browser: ${run.said}`;
}

/** The words of `said` that stand, as one passage; undefined where none does. */
const passage = (said: readonly (string | undefined)[]): string | undefined =>
  said.filter((w) => w !== undefined).join(" ") || undefined;

/**
 * What a step its browser run did says while Crewlet has not confirmed it
 * yet: a step its own check or a read decides is done only on that.
 */
export function unconfirmedLine(run: AssistantPlanRun): string {
  return `${run.outcome === "already" ? "Already so" : "Done"} in your browser, not confirmed yet: ${run.said}`;
}

/** The quiet press that reads a step Crewlet checks or reads again, now. */
const CHECK_NOW = "Check now";

/**
 * Whether Crewlet sees step `s` done without the person's word: its own
 * check, a read of what is set up, or a requirement the setup checks.
 */
export function seenByCrewlet(s: AssistantPlanStep): boolean {
  return s.watch !== undefined || s.check_spec !== undefined || (s.field ?? "") !== "";
}

/** What a step in Crewlet the runner asks Ask Crewlet to do says until its change is drawn. */
const ASKING = "Ask Crewlet is preparing this from your goal.";

/** What a watched step says once the runner asked how to go on with it. */
const ASKED_HOW =
  "Ask Crewlet asks you in the chat how to go on, and Crewlet keeps checking until this is done.";

/** Why a step the runner took waits after an answer kept turning its question away, naming the press that starts it. */
const stillAnswering = (press: string): string =>
  `An answer was still running in this conversation, so this step did not start. Press ${press} once it ends.`;

/** The person's press that starts `act` on its step: a change's own, else Try again. */
const pressOf = (act: OneShot): string =>
  act.kind === "prepare"
    ? ASSISTANT_PLAN_LABEL_PREPARE
    : act.kind === "fill"
      ? ASSISTANT_PLAN_LABEL_DO_IT
      : ASSISTANT_PLAN_LABEL_RETRY;

/**
 * What a step says that the runner took in another tab or window of the
 * person's, naming `press`, the press the step offers there: Continue, or
 * Try again where its state calls for one, as it does in every tab.
 */
const takenElsewhere = (press: string): string =>
  `Ask Crewlet started this step in another tab or window. Press ${press} to start it here instead.`;

/**
 * Whether `act` runs only after a press made in this page view: a key's save,
 * since the key is the desktop app's and no record of the plan covers it.
 */
const needsPress = (act: OneShot): boolean => act.kind === "save_key";

/** Whether `s` is done because its browser run found it already so: drawn as the kit's Already so. */
const alreadySo = (s: AssistantPlanStep): boolean =>
  s.state === "done" && s.run?.outcome === "already";

/**
 * Why a step a revision added or changed after the person's choice waits for
 * their press, in the revision's own reason; undefined for any other step.
 */
function changedAfter(plan: AssistantPlanCard, id: string): string | undefined {
  const mark = markOf(plan, id);
  const reason = plan.revised?.reason.replace(/[\s.]+$/, "");
  if (!mark || !reason) return undefined;
  return `Ask Crewlet ${mark === "new" ? "added" : "changed"} this step after ${reason}.`;
}

/** What a step's buttons say while its browser run is live. */
const RUNNING = "Working in your browser";

/** A step's first browser run, the one its check before it lets start ([runnerAct]). */
const BROWSER_RUN: OneShot = { kind: "browser" };

/** Whether `act` is a step's first browser run ([BROWSER_RUN]). */
const isFirstRun = (act: OneShot): boolean => act.kind === "browser" && act.again === undefined;

/** What a step the runner watches says while it waits. */
const WATCHING = "Crewlet checks again on its own until this is done.";

/** What a step the runner watches says while one of its checks is out. */
const CHECKING = "Checking the latest status…";

/** What a step whose browser run ended says until the plan is read again. */
export const RUN_SETTLING = "Reading where the step stands…";

/**
 * Whether how a step's ended run went is still read for: `reading`, which
 * says [RUN_SETTLING], or `refused`, where the engine refused that read naming
 * no wait and the step says why instead; false once the plan read says.
 */
export type RunPending = false | "reading" | "refused";

/** What a key step says while the app has not said what it holds. */
const LOOKING = "Looking for the key in the Crewlet app…";

/** What a key step says once the runner saved its key, until the plan reads it done. */
const keySaved = (identity: AssistantPlanBrowserIdentity): string =>
  `Saved the key to ${identity.agent} and checking that it works…`;

/** What a saved key's step says while the engine holds its reads: nothing is checking it. */
const keyKept = (identity: AssistantPlanBrowserIdentity): string =>
  `Saved the key to ${identity.agent}.`;

/** What a key step the runner cannot do says: no key is held for it. */
const KEY_MISSING =
  "The Crewlet app holds no key from the browser step, so add the key on the agent's identity.";

/**
 * How long one phase of a running plan stays drawn at least (a key saving, a
 * step done, a check out): long enough to read its short line, so an engine
 * answering faster never skips a phase. It is reading time, not motion, so
 * reduced motion keeps it.
 */
const PHASE_MS = 700;

/**
 * Where step `into` takes a file a browser step downloads: the slot the file is
 * held in and the page that takes it, from the engine's own binding (the field of
 * the company's form or an agent's, or the agent its identity sheet's link names). Null for a
 * step no browser step uploads into.
 */
function uploadOf(
  plan: AssistantPlanCard,
  into: AssistantPlanStep,
  setup: string | null,
): (StepUpload & { kind: string }) | null {
  const from = plan.steps.find((s) => s.browser?.upload === into.id);
  const target = into.open ? openInApp(into.open.href) : null;
  if (!from?.browser || !target) return null;
  const { field: named, seat, identity } = from.browser;
  const field = named
    ? formSlot(named, seat)
    : identity && identitySlot(identity.seat, identity.lane);
  const kind = setup ?? from.outside?.integration;
  return field && kind
    ? { kind, field, path: target.path, query: target.query, plan: plan.plan_id, step: into.id }
    : null;
}

/** What a step asks, in the engine's words or an installed integration's, every sentence of it. */
function StepWords({ step }: { step: AssistantPlanStep }) {
  const says = step.says ?? [];
  return (
    <>
      {step.text && <Caption>{step.text}</Caption>}
      {says.length === 1 && <Caption>{says[0]}</Caption>}
      {says.length > 1 && (
        <ol className="plan-card-says">
          {says.map((line, i) => (
            <li key={i}>
              <Caption>{line}</Caption>
            </li>
          ))}
        </ol>
      )}
    </>
  );
}

/** The file waiting for `slot`'s plan step, read again whenever one is handed over, saved or let go. */
function useWaiting(
  slot: { kind: string; field: string; plan: string; step: string } | null,
): HandedFile | null {
  return useSyncExternalStore(onHandedFile, () =>
    slot ? waitingFile(slot.kind, slot.field, slot.plan, slot.step) : null,
  );
}

/** Whether a step's run is drawn even where its body is not: live, or a change of it waiting. */
export function runNeedsYou(run: TurnView | undefined): boolean {
  return (
    run !== undefined &&
    (isOpen(run.phase) ||
      run.cards.some((c) => c.card.type === "proposal" && c.card.proposal?.state === "proposed"))
  );
}

/** The draft path a setup step's field is held under on its setup form. */
function pathOf(kind: string, field: string): string | undefined {
  const paths = draftPaths();
  return [setupPath(`${kind}:${field}`), setupPath(field)].find((p) => paths.includes(p));
}

/** Each step's press count on `plan` ([sawPresses]). */
function pressesOf(plan: AssistantPlanCard): Map<string, number> {
  return new Map(plan.steps.map((s) => [s.id, s.presses ?? 0]));
}

/** The presses `plan` counts on step `id`. */
function pressesOn(plan: AssistantPlanCard, id: string): number {
  return plan.steps.find((s) => s.id === id)?.presses ?? 0;
}

/**
 * The step a choice of Let Ask Crewlet do it pressed, as the engine's
 * plan.Choose presses its plan.Current: the first step still to do.
 */
function pressedByChoice(plan: AssistantPlanCard): AssistantPlanStep | undefined {
  return plan.steps.find(
    (s) => s.state === "next" || s.state === "failed" || s.state === "checking",
  );
}

/** What the latest revision did to a step, as the kit's mark. */
function markOf(plan: AssistantPlanCard, id: string): StepperPlanMark | undefined {
  if (plan.revised?.added?.includes(id)) return "new";
  if (plan.revised?.edited?.includes(id)) return "edited";
  return undefined;
}

/**
 * What an answer changes that the person sees move: whether the plan runs,
 * how it is worked, its revision, and where each step stands. An answer
 * changing none of these is drawn at once.
 */
function phaseOf(p: AssistantPlanCard): string {
  return [
    p.stopped,
    p.mode ?? "",
    p.revision,
    ...p.steps.map((s) => `${s.id}:${s.state}:${s.run?.outcome ?? ""}`),
  ].join("\u0000");
}

/**
 * Whether answer `next` holds the runner back from what `drawn` lets it do: a
 * new revision, a stop, another way of working the plan, or a step newly held
 * for the person's press. The dashboard alone holds a key's save, so such an
 * answer is never kept waiting behind a phase.
 */
function restrains(next: AssistantPlanCard, drawn: AssistantPlanCard): boolean {
  const held = new Set(drawn.steps.filter((s) => s.awaits_press).map((s) => s.id));
  return (
    next.revision > drawn.revision ||
    (next.stopped && !drawn.stopped) ||
    (next.mode ?? null) !== (drawn.mode ?? null) ||
    next.steps.some((s) => s.awaits_press && !held.has(s.id))
  );
}

/**
 * Whether a step was written after reading outside text: every step of a
 * first revision, and a later revision's new and edited ones.
 */
function tainted(plan: AssistantPlanCard, id: string): boolean {
  return plan.taint !== undefined && (plan.revision === 1 || markOf(plan, id) !== undefined);
}

/** A plan folded to one line: its title, and why it offers nothing. */
function FoldedPlan({ title, why }: { title: string; why: string }) {
  return (
    <span className="plan-card-updated">
      <Text variant="caption" as="span">
        {title}
      </Text>
      <Text variant="caption" tone="secondary" as="span">
        {why}
      </Text>
    </span>
  );
}

/** An earlier revision of a plan the thread also holds a later one of. */
export function PlanUpdated({ title }: { title: string }) {
  return <FoldedPlan title={title} why="Updated below" />;
}

/** A plan a newer plan of the conversation replaced: one line, nothing to press. */
export function PlanReplaced({ title }: { title: string }) {
  return <FoldedPlan title={title} why="Replaced by a newer plan" />;
}

export function Plan({
  cardId,
  card,
  on,
  proposals = NO_PROPOSALS,
  runs = NO_RUNS,
  drawRun,
}: {
  cardId: string;
  card: AssistantPlanCard;
  on: CardHandlers;
  /** The proposals the thread holds, by id: a goal step's change is approved through its own. */
  proposals?: ReadonlyMap<string, AssistantProposalCard>;
  /** The thread's newest browser run of each step, by [runKey]. */
  runs?: ReadonlyMap<string, TurnView>;
  /**
   * Draws a step's browser run inside the step, with how the engine recorded
   * its end, and whether that is still being read ([RunPending]).
   */
  drawRun?: (turn: TurnView, run: AssistantPlanRun | undefined, pending: RunPending) => ReactNode;
}) {
  const [plan, setPlan] = useState(card);
  const [local, setLocal] = useState<Local>(null);
  const [refused, setRefused] = useState("");
  // A DONE STEP ASKED AGAIN WHILE LATER STEPS HOLD WHAT THEY RECORDED, which
  // doing it again clears: the person confirms first.
  const [reopening, setReopening] = useState<AssistantPlanStep | null>(null);
  // Walk me through it asked for while a run of the plan goes on, waiting on the person's say.
  const [leaving, setLeaving] = useState(false);
  // ONE CHOICE IN FLIGHT: the buttons hold still while it is sent.
  const sending = useRef(false);
  // CHANGE PRESSED: the line that records the choice opens to the two ways again.
  const [changing, setChanging] = useState(false);
  // THE BROWSER RUNS that ended unrecorded, by turn: where in the send order
  // the read sent for each went, which an answer to it or later settles.
  const [settleFrom, setSettleFrom] = useState<ReadonlyMap<string, number>>(() => new Map());
  // LOOKS AT A STEP WHOSE KEY WAS SAVED, not yet read done: once they back
  // off to a minute apart, the step offers the identity's Open, quietly.
  const [confirmed, setConfirmed] = useState({ step: "", looks: 0 });
  // WHERE A PRESS SENDS FOCUS outside the step under way, once its button
  // leaves: the recorded way after Change, and Change after a press on the
  // way already recorded. Every other landing is the card's own ([focused]).
  const modeBox = useRef<HTMLDivElement>(null);
  const focusTo = useRef<"choices" | "record" | null>(null);
  // THE REVISION UNDER THE PRESS: a choice binds to the plan drawn when the
  // press began, never to a revision drawn under the pointer before it ended.
  const pressedOn = useRef<number | null>(null);
  const phone = useMediaMatch(PHONE_QUERY);
  const control = useAssistantControl();
  // READ LIVE in a timer: the click's closure holds the panel as it was then.
  const panelOpen = useRef(control.open);
  panelOpen.current = control.open;
  const alive = useRef(true);
  // The integration a setup plan sets up; null for a goal plan.
  const setup = plan.source === "setup" ? (plan.kind ?? "") : null;
  useSyncExternalStore(onRunner, runnerVersion);
  // WHETHER NO KEY HELD IS FINAL: the app said what it holds.
  const listed = useSyncExternalStore(onHeldList, heldListed);

  // A STEP IN THE DESKTOP BROWSER, where the app offers one and the drawer can ask.
  const browsing = on.askInBrowser !== undefined && hasDesktop("browser.begin");
  const inReach = (s: AssistantPlanStep) =>
    browsing &&
    s.browser !== undefined &&
    s.browser.sites.length > 0 &&
    s.browser.sites.length <= ASSISTANT_BROWSER_MAX_SITES;
  // THE MODE THE STEPS ARE DRAWN IN: the person's choice where the desktop
  // browser can work the plan (null until they choose, and no step offers a
  // button meanwhile), and walked through everywhere else.
  const browsable = plan.steps.some(inReach);
  const mode: AssistantPlanMode | null = browsable ? (plan.mode ?? null) : "guide";
  const [choosing, setChoosing] = useState<AssistantPlanMode | null>(null);
  // THE RUNNER WORKS A PLAN the person started with Let Ask Crewlet do it.
  const auto = mode === "auto";

  // ONE PLAN AS IT STANDS: the engine counts each move on the plan's
  // version, and an answer is drawn only after every one drawn, by version and
  // then by when its request was sent (the page view's order, [nextSend]), so
  // a read or a check in flight never draws back a plan a Stop or a switch
  // moved on, even at the same version.
  const shown = useRef({ version: card.version ?? 0, sent: 0, plan: card, phase: phaseOf(card) });
  const send = nextSend;
  const draw = useCallback((next: AssistantPlanCard, at: number) => {
    const version = next.version ?? 0;
    const drawn = shown.current;
    if (
      !alive.current ||
      version < drawn.version ||
      (version === drawn.version && at < drawn.sent)
    ) {
      return;
    }
    shown.current = { version, sent: at, plan: next, phase: phaseOf(next) };
    setPlan(next);
    sawDrawn(next, at);
  }, []);

  // A RUNNING PLAN'S PROGRESS IS DRAWN ONE PHASE AT A TIME: an answer that
  // moves a step waits until the phase on screen has been there [PHASE_MS].
  // ONE ANSWER WAITS, THE NEWEST: the runner acts only on what is drawn, so a
  // stale one drawn first could start a step a newer answer settled. The
  // person's own moves, and an answer that holds the runner back
  // ([restrains]), are drawn at once, and a press drops the waiting answer.
  const paced = useRef(false);
  const phaseAt = useRef(0);
  // EACH ANSWER WAITING is told whether it was drawn, or a newer one in its
  // place; `upTo` is where in the send order the newest of them was sent.
  const queued = useRef<{
    next: AssistantPlanCard;
    at: number;
    upTo: number;
    drawn: ((held: boolean) => void)[];
  } | null>(null);
  const pacer = useRef<number | undefined>(undefined);
  const flush = useCallback(() => {
    window.clearTimeout(pacer.current);
    const wait = phaseAt.current + PHASE_MS - Date.now();
    if (alive.current && queued.current && wait > 0) {
      pacer.current = window.setTimeout(flush, wait);
      return;
    }
    const held = queued.current;
    queued.current = null;
    if (!held) return;
    draw(held.next, held.at);
    for (const done of held.drawn) done(true);
  }, [draw]);
  /**
   * Drop the waiting answers undrawn, settling whoever waits on them: the
   * person pressed. Answers where the newest of them was sent, 0 for none.
   */
  const drop = (): number => {
    window.clearTimeout(pacer.current);
    const held = queued.current;
    queued.current = null;
    for (const done of held?.drawn ?? []) done(false);
    return held?.upTo ?? 0;
  };
  // ONE OF THE PERSON'S MOVES IN FLIGHT holds the runner still until it is answered.
  const [pressing, setPressing] = useState(0);
  /** Begin one of the person's moves: `end` ends it, and `dropped` is what [drop] answered. */
  const press = () => {
    const dropped = drop();
    setPressing((n) => n + 1);
    return {
      dropped,
      end: () => {
        if (alive.current) setPressing((n) => n - 1);
      },
    };
  };
  // WHAT THE CARD HOLDS OF ITS READS, by when each was sent ([nextSend]): the
  // newest answer it holds (drawn, or a newer one drawn in its place; never
  // one a press dropped), the newest refusal of a read of its own, read
  // again at the wait the engine named where no watch's look does it, or,
  // naming none, said on a run's step it leaves settling, and the newest read
  // it made on its own (`ownAt`, [readAgain]) once that failed with nobody's
  // refusal, read again on a backoff while a run's end waits on it ([weighOwn]).
  const [landed, setLanded] = useState(0);
  const refusedAt = useRef(0);
  const [rereadAt, setRereadAt] = useState<{ at: number; due: number } | null>(null);
  const [unread, setUnread] = useState<{ at: number; said: string } | null>(null);
  const [lost, setLost] = useState<{ at: number; n: number } | null>(null);
  const ownAt = useRef(0);
  const take = useCallback(
    (next: AssistantPlanCard, at: number, pace = false): Promise<void> => {
      // THE ENGINE ANSWERED, waiting to be drawn or not: a hold a read sent
      // before this request put on a watch goes, with its words ([noteAnswered]),
      // and so does a refusal, or a failure, of the card's own read sent
      // before it.
      noteAnswered(next.plan_id, at);
      if (alive.current) {
        setRereadAt((was) => (was !== null && was.at < at ? null : was));
        setUnread((was) => (was !== null && was.at < at ? null : was));
        setLost((was) => (was !== null && was.at < at ? null : was));
      }
      const land = (held: boolean) => {
        if (held && alive.current) setLanded((was) => Math.max(was, at));
      };
      if (
        !pace ||
        !paced.current ||
        phaseOf(next) === shown.current.phase ||
        restrains(next, shown.current.plan)
      ) {
        draw(next, at);
        land(true);
        return Promise.resolve();
      }
      return new Promise((done) => {
        const was = queued.current;
        const newer =
          !was ||
          (next.version ?? 0) > (was.next.version ?? 0) ||
          ((next.version ?? 0) === (was.next.version ?? 0) && at > was.at);
        queued.current = {
          next: newer ? next : was.next,
          at: newer ? at : was.at,
          upTo: Math.max(was?.upTo ?? 0, at),
          drawn: [
            ...(was?.drawn ?? []),
            (held) => {
              land(held);
              done();
            },
          ],
        };
        flush();
      });
    },
    [draw, flush],
  );

  /**
   * Weigh `err`, the engine's refusal of a read of the plan this card sent
   * `at`, by when it was sent, as a watch's read is ([weighRead]): one naming
   * a wait has the plan read again once it is out where `timed` (no watch's
   * look does), and one no wait changes is said until an answer comes; a
   * failure nobody refused ([lookAgainIn]'s 0) of the newest read the card
   * made on its own, the `n`th of those to fail in a row ([readAgain]), is
   * [lost] until an answer or a refusal of a later read, and of any other
   * read changes nothing; one sent before a newer refusal or an answer
   * changes nothing.
   */
  const weighOwn = useCallback(
    (at: number, err: unknown, timed: boolean, n?: number) => {
      const wait = lookAgainIn(err);
      if (!alive.current || at <= refusedAt.current) return;
      if (answeredAfter(card.plan_id, at)) return;
      if (wait === 0) {
        if (n !== undefined && at === ownAt.current) setLost({ at, n });
        return;
      }
      refusedAt.current = at;
      setLost((was) => (was !== null && was.at < at ? null : was));
      setUnread(wait === null ? { at, said: refusalText(err) } : null);
      setRereadAt(timed && wait !== null ? { at, due: Date.now() + wait } : null);
    },
    [card.plan_id],
  );

  // THE STEP CREWLET READS IN PLACE, as last drawn, and its watch ([read]).
  const inPlace = useRef<{ plan: string; step: string; waitNamed: () => void } | null>(null);
  /**
   * Read the plan again, as the request sent `at`; settles once its answer is
   * drawn, or not, as [take] decides. ITS REFUSAL IS WEIGHED AS A LOOK'S where
   * a step is read in place ([weighRead]), a wait it names timing that step's
   * next look, and as the card's own read everywhere ([weighOwn]), its wait
   * timing the read again where no step is read in place; `n` places a read
   * the card made on its own in its row of failures ([readAgain]).
   */
  const read = useCallback(
    async (at: number, n?: number): Promise<void> => {
      try {
        await take(await call("GET /assistant/cards/{id}/plan", null, { id: cardId }), at, true);
      } catch (err) {
        const reads = inPlace.current;
        if (reads !== null && weighRead(reads.plan, reads.step, at, err)) reads.waitNamed();
        weighOwn(at, err, reads === null, n);
      }
    },
    [cardId, take, weighOwn],
  );
  /** Read the plan again now ([read]). */
  const reload = useCallback(() => read(send()), [read]);
  /**
   * Read the plan again on the card's own, as the request sent `at`: for a
   * browser run's end, once the wait the engine named is out, on the backoff,
   * or after a press ([readAfterPress]), taking the place of a read due on it
   * ([lostWait]). Its failure nobody refused is the `n`th in a row (0 for the
   * run's read, one at the engine's wait or after a press, one more for each
   * on the backoff), and an earlier one's counts for nothing ([weighOwn]).
   */
  const readAgain = useCallback(
    (at: number, n: number) => {
      ownAt.current = at;
      setLost(null);
      return read(at, n);
    },
    [read],
  );
  /**
   * Read the plan again after a press the engine did not take, in place of
   * the answers the press dropped, the newest sent `dropped` ([drop]): as the
   * card's own ([readAgain]) where none of its own was sent since, as a run's
   * end may then wait on nothing else, and otherwise as any read ([reload]).
   */
  const readAfterPress = (dropped: number) =>
    dropped > 0 && dropped >= ownAt.current ? readAgain(send(), 0) : reload();

  useEffect(() => {
    alive.current = true;
    void reload();
    // A SAVE LANDED (the screen's or an approved change), A TURN ENDED (it may
    // have found a change already so), OR THE PERSON CAME BACK: read again.
    const off = onBus("assistant.context.invalidate", () => void reload());
    const offWritten = onWritten(() => void reload());
    const offDone = onTurnDone(() => void reload());
    // A STEP'S FILL SETTLED (applied, or put back on any other outcome).
    const offFill = onFillSettled(() => {
      if (!alive.current) return;
      setLocal((was) => (was?.state === "in_progress" ? null : was));
      void reload();
    });
    // A HANDED FILE SAVED ON ITS PAGE (an agent's key on its identity sheet)
    // may have done its step, which the engine reads in place.
    const offHanded = onHandedFile(() => void reload());
    const focus = () => void reload();
    window.addEventListener("focus", focus);
    return () => {
      alive.current = false;
      // AN ANSWER WAITING TO BE DRAWN settles unseen.
      flush();
      off();
      offWritten();
      offDone();
      offFill();
      offHanded();
      window.removeEventListener("focus", focus);
    };
  }, [reload, flush]);

  // THE WAIT THE ENGINE NAMED FOR THE CARD'S OWN READ IS OUT: read again ([weighOwn]).
  useEffect(() => {
    if (rereadAt === null) return;
    const timer = window.setTimeout(() => {
      setRereadAt(null);
      void readAgain(send(), 0);
    }, rereadAt.due - Date.now());
    return () => window.clearTimeout(timer);
  }, [rereadAt, readAgain]);

  // A STOPPED PLAN, OR ONE THE PERSON WALKS THROUGH, lets go of every file
  // held for its steps and of this view's press: the runner saves no key on
  // it, nor on a later Let Ask Crewlet do it without a press here since.
  useEffect(() => {
    if (!plan.stopped && plan.mode !== "guide") return;
    letGoPlan(plan.plan_id);
    leftAuto(plan.plan_id);
  }, [plan.stopped, plan.mode, plan.plan_id]);

  // A STEP THE ENGINE NOW SAYS IS DONE ends what the drawer was doing to it,
  // and takes the ring off its field.
  useEffect(() => {
    if (setup !== null) {
      for (const s of plan.steps) if (s.state === "done" && s.field) clearSpotlight(setup, s.field);
    }
    if (local !== null && plan.steps.find((s) => s.id === local.step)?.state === "done")
      setLocal(null);
  }, [plan, local, setup]);

  /** This plan's runs in the desktop browser that are still going. */
  function liveRuns(): TurnView[] {
    return [...runs.values()].filter(
      (run) => run.browser?.plan_id === plan.plan_id && isOpen(run.phase),
    );
  }

  /**
   * A PLAN TAKEN BACK (walked through, or stopped) ends its runs in progress:
   * the engine stopped them, and the app's page for each ends here.
   */
  function endRuns(cause: StopCause) {
    for (const run of liveRuns()) on.stopRun?.(run.id, cause);
  }

  /**
   * The person's press on one of the two ways. The first starts the plan, as
   * every later press of Let Ask Crewlet do it takes it as it stands; the way
   * already recorded changes nothing and folds the choice again. WALK ME
   * THROUGH IT ASKS FIRST WHILE A RUN GOES ON, since it ends the run.
   */
  function pick(next: AssistantPlanMode) {
    const began = pressedOn.current;
    pressedOn.current = null;
    if (began !== null && began !== plan.revision) {
      setRefused("The plan changed as you chose, so choose again.");
      void reload();
    } else if (next === mode) {
      focusTo.current = "record";
      setChanging(false);
    } else if (next === "guide" && liveRuns().length > 0) {
      setLeaving(true);
    } else {
      void choose(next);
    }
  }

  /** The person's Change: the recorded choice opens to the two ways again. */
  function change() {
    focusTo.current = "choices";
    setChanging(true);
  }

  /** Do a done step again, first asking when later steps would be cleared. */
  function again(s: AssistantPlanStep) {
    if (laterRecorded(plan, s.id)) setReopening(s);
    else void reopen(s.id);
  }

  /**
   * The person's Do it again: once the engine reopened it, the runner works
   * the step, and the steps after it as they come, afresh.
   */
  async function reopen(step: string) {
    const at = plan.steps.findIndex((s) => s.id === step);
    await move("reopen", step, (next) =>
      arm(plan.plan_id, {
        own: [step],
        later: plan.steps.slice(at + 1).map((s) => s.id),
        at: next.version ?? 0,
      }),
    );
  }

  /**
   * Make move `m` on `step`; `answered` runs once the engine took it, before
   * it is drawn. The engine's answer where it took it, else null. The move is
   * out, its press drawn working in every card of the plan, until it comes
   * back ([noteMove]).
   */
  async function move(
    m: Move,
    step = "",
    answered?: (next: AssistantPlanCard) => void,
  ): Promise<AssistantPlanCard | null> {
    const at = send();
    noteMove(plan.plan_id, m, step);
    const pressed = press();
    setRefused("");
    if (m === "check") setLocal({ step, state: "checking" });
    // A STOPPED PLAN POINTS AT NOTHING.
    if (m === "stop" && setup !== null) {
      stopFill(setup);
      clearSpotlight(setup);
    } else if (m === "stop") {
      stopRing();
    }
    try {
      const next = await call(
        MOVE_ROUTE[m],
        { ...versioned, step },
        { id: cardId, opKey: newActOpID() },
      );
      if (m === "stop" || m === "reopen") endRuns(m === "stop" ? "plan_stopped" : "step_reopened");
      // ONLY A RESUME IS A PRESS the engine counts: every other count on the
      // answer is followed as any read's is ([sawPresses]).
      if (m === "resume") notePresses(plan.plan_id, step, pressesOn(next, step));
      answered?.(next);
      take(next, at);
      return next;
    } catch (err) {
      if (alive.current) {
        // THE ENGINE'S WORDS, OR WHO ANSWERED ([refusalText]): `message` said a
        // gateway's detail as the engine's, and the engine's bare code where its
        // refusal named nothing more. A fault of the page's own is said as one.
        setRefused(refusalText(err));
        // THE ANSWER THE PRESS DROPPED is read again ([readAfterPress]).
        void readAfterPress(pressed.dropped);
      }
      return null;
    } finally {
      moveBack(plan.plan_id, m, step);
      if (alive.current && m === "check") setLocal(null);
      pressed.end();
    }
  }

  /**
   * Record how the person works the plan, which they may change at any time;
   * once it is recorded, the choice the person pressed goes, handing focus to
   * the step under way ([focused]). One choice is sent at a time.
   */
  async function choose(next: AssistantPlanMode) {
    if (sending.current) return;
    sending.current = true;
    setChoosing(next);
    const at = send();
    const pressed = press();
    setRefused("");
    try {
      // MADE ON THE REVISION THE PERSON SAW: an older one is refused, and the
      // plan is read again for them to choose on.
      const chosen = await call(
        "POST /assistant/cards/{id}/plan/mode",
        { ...versioned, step: "", mode: next, revision: plan.revision },
        { id: cardId, opKey: newActOpID() },
      );
      // LET ASK CREWLET DO IT PRESSES the step still to do, and answers every
      // press its answer counts there ([notePresses]).
      const went = next === "auto" ? pressedByChoice(chosen) : undefined;
      if (went) notePresses(plan.plan_id, went.id, went.presses ?? 0);
      if (next === "guide") endRuns("plan_guided");
      // LET ASK CREWLET DO IT, RECORDED, is the person's press for the step
      // under way, on the plan as it stands.
      if (next === "auto") {
        proceededOn(plan.plan_id, chosen.revision);
        arm(plan.plan_id, { later: current ? [current.id] : [] });
      }
      take(chosen, at);
      if (alive.current) setChanging(false);
    } catch (err) {
      if (alive.current) {
        // SAID AS A MOVE'S REFUSAL IS ([refusalText]), never `message`.
        setRefused(refusalText(err));
        void readAfterPress(pressed.dropped);
      }
    } finally {
      sending.current = false;
      if (alive.current) setChoosing(null);
      pressed.end();
    }
  }

  /** Go to a page beside the panel, stepping aside on a phone. */
  function goTo(link: Link | undefined): InAppTarget | null {
    const target = link ? openInApp(link.href) : null;
    if (!target) return null;
    if (phone && control.open) control.toggle();
    on.openHere(target, cardId);
    return target;
  }

  /**
   * Ask Crewlet about `step` for `act`, in the engine's words (ADR-0186): the
   * runner's own act, or the person's Prepare or Do it. Answers why the
   * engine turned it away, null where it did not.
   */
  const askAbout = (step: AssistantPlanStep, act: AssistantPlanStepRequest["act"]) =>
    on.askForPlan?.(
      { card_id: cardId, step: step.id, act },
      { plan_id: plan.plan_id, step: step.id, act },
    ) ?? Promise.resolve(null);

  /** Fill `step`'s setup field beside the panel and ask Ask Crewlet to fill it: settles once asked. */
  async function doIt(step: AssistantPlanStep): Promise<void> {
    if (setup === null || !step.field || !step.value) return;
    setLocal({ step: step.id, state: "in_progress" });
    beginFill(setup, step.field);
    goTo(step.open);
    spotlight({
      kind: setup,
      field: step.field,
      label: "Filled by Ask Crewlet",
      tone: "accent",
      pulse: true,
      focus: false,
    });
    // THE SCREEN'S OWN DRAFT, once it is drawn: a hidden switch has none and
    // is ringed alone.
    const field = step.field;
    const value = step.value;
    let tries = 0;
    const fill = () => {
      const path = pathOf(setup, field);
      if (path) {
        const fill = fillDraft({ [path]: value });
        if ("undo" in fill) filled(fill.undo);
      } else if (++tries < 20) {
        window.setTimeout(fill, 100);
      }
    };
    fill();
    const asked = askAbout(step, "fill");
    if (phone) window.setTimeout(() => !panelOpen.current && control.toggle(), FILL_SHOWN_MS);
    const refused = await asked;
    if (refused && alive.current) setRefused(refused.sentence);
  }

  /** Offer the file a browser step downloaded for `step` to the page `step` opens. */
  function offer(step: AssistantPlanStep): boolean {
    const upload = uploadOf(plan, step, setup);
    return upload !== null && armFile(upload.kind, upload.field, upload.plan, upload.step);
  }

  function showField(step: AssistantPlanStep) {
    if (setup === null || !step.field) return;
    // A FILE THE BROWSER STEP DOWNLOADED fills the field as the form opens.
    const held = offer(step);
    goTo(step.open);
    spotlight({
      kind: setup,
      field: step.field,
      label: held
        ? "Downloaded in your browser: check it, then save"
        : "Ask Crewlet: paste your key here",
      tone: "accent",
      pulse: held,
      focus: true,
    });
  }

  /**
   * Start `step`'s run in the desktop app's browser: the app asks the person
   * to allow it (its own question is their consent, ADR-0186), then Ask
   * Crewlet works the step under the scope it gave. Asked before anything is
   * awaited, so an older app that wants a press takes the press it came from;
   * the run starts once `taken` says the press and its claim were too, and
   * the scope ends unused where they were not. The act began at `began` in
   * the send order, which weighs its refusal ([noteFailed]).
   */
  function inBrowser(
    step: AssistantPlanStep,
    act: OneShot,
    began: number,
    taken: Promise<boolean> | true = true,
  ) {
    const b = step.browser;
    const ask = on.askInBrowser;
    if (!b || !ask) return;
    setRefused("");
    // BUSY WHILE THE APP ASKS, so nothing here asks it a second time; the
    // run, drawn once its turn is sent, takes over.
    noteBusy(plan.plan_id, step.id, "Waiting for you to allow it in the Crewlet app");
    // THE BRIDGE TAKES A TITLE OF AT MOST 120 CHARACTERS.
    const begun = invokeDesktop("browser.begin", {
      title: step.title.slice(0, 120),
      sites: b.sites,
      url: b.url,
    });
    const into = b.upload ? plan.steps.find((s) => s.id === b.upload) : undefined;
    const upload = into ? uploadOf(plan, into, setup) : null;
    Promise.all([begun, taken]).then(
      ([{ scopeId }, ok]) => {
        if (!ok) {
          noteBusy(plan.plan_id, step.id, null);
          void endScope(scopeId);
          return;
        }
        holdScope({
          scopeId,
          kind: upload?.kind ?? setup ?? step.outside?.integration ?? "",
          upload: upload
            ? {
                field: upload.field,
                path: upload.path,
                query: upload.query,
                plan: upload.plan,
                step: upload.step,
              }
            : null,
        });
        noteBusy(plan.plan_id, step.id, null);
        void Promise.resolve(
          ask(
            { card_id: cardId, step: step.id, scope_id: scopeId },
            { plan_id: plan.plan_id, step: step.id },
          ),
        ).then((refused) => {
          // A REFUSED SEND IS ITS RUN'S, which the step draws ("Not started in
          // your browser"), so nothing here says it again; one turned away for
          // an answer still running is asked again after it.
          if (refused?.code === "assistant_turn_running") void handBack(step, act, began);
        });
      },
      (err: unknown) => {
        noteBusy(plan.plan_id, step.id, null);
        const code = isDesktopError(err) ? err.code : "failed";
        noteFailed(
          plan.plan_id,
          step.id,
          leaseRound(act),
          began,
          code === "denied" || code === "cancelled"
            ? "You did not let Crewlet work in your browser, so nothing was started."
            : code === "activation"
              ? "The Crewlet app needs a press to start this step."
              : "The app could not open its browser for this step.",
        );
      },
    );
  }

  /**
   * Check `step` before its browser run (ADR-0186): a step the check reads
   * done, or on its way at the vendor, asks the person nothing, and one it
   * leaves to do starts its run as the runner's next act, held by every gate
   * an act is, until a plan drawn later holds no check of the step, which a
   * reopen cleared ([noteChecked]). A check the engine ran within its gap is
   * read off the plan. The rule is the engine's: a check that could not read
   * the step (it reads `unchecked`, or a reopen cleared the gap's reading)
   * lets the run start, which decides on the page, while one the engine
   * refuses (the plan moved on or stopped, or the engine could not be
   * reached) starts nothing and spends the press, as a run on that plan would
   * be refused too: the step waits on Try again, unless the plan has moved it
   * on from the check since the check `began` ([noteFailed]).
   */
  async function checkFirst(
    step: AssistantPlanStep,
    act: Extract<OneShot, { kind: "check" }>,
    began: number,
  ) {
    let at = send();
    phaseAt.current = Date.now();
    setLocal({ step: step.id, state: "checking" });
    let answer: AssistantPlanCard | null = null;
    let refused: string | null = null;
    try {
      answer = await call(
        MOVE_ROUTE.check,
        { ...versioned, step: step.id },
        { id: cardId, opKey: newActOpID() },
      );
    } catch (err) {
      // A CHECK INSIDE THE ENGINE'S GAP is read off the plan, and only the
      // engine's 429 says one ran: a gateway's is said as who answered
      // ([RestError.unanswered]).
      if (err instanceof RestError && err.status === 429 && !err.unanswered) {
        at = send();
        answer = await call("GET /assistant/cards/{id}/plan", null, { id: cardId }).catch(
          () => null,
        );
      }
      if (!answer) refused = refusalWords(err);
    }
    // THE CHECK IS BACK, its act out no longer ([noteOut]), and answers
    // every press its answer counts, the run it lets start still to take
    // ([notePresses]). WHAT IT READ IS THE PLAN'S, its card drawn or not, so a
    // card that draws the step next goes on from it ([noteChecked]), or says
    // why it was refused ([noteFailed]).
    if (answer) notePresses(plan.plan_id, step.id, pressesOn(answer, step.id), true);
    noteBack(plan.plan_id, step.id, began);
    if (alive.current) setLocal((was) => (was?.step === step.id ? null : was));
    if (answer) void take(answer, at, true);
    noteChecked(plan.plan_id, step.id, began, answer);
    if (refused !== null) noteFailed(plan.plan_id, step.id, leaseRound(act), began, refused);
  }

  /**
   * Save the key the app holds for `step` where the plan names, through the
   * identity sheet's own save. SAVED, THE STEP STAYS THE RUNNER'S, saying it
   * saves, until the plan read after the save is drawn: the key is let go
   * once saved, and the step is done only on the engine's word. The save
   * began at `began` in the send order, which weighs its refusal ([noteFailed]).
   */
  async function saveKey(
    step: AssistantPlanStep,
    act: Extract<OneShot, { kind: "save_key" }>,
    began: number,
  ) {
    phaseAt.current = Date.now();
    noteBusy(plan.plan_id, step.id, `Saving the key to ${act.identity.agent}…`);
    const outcome = await saveHeldKey(act.file, act.identity, () =>
      noteSaved(plan.plan_id, step.id),
    );
    if (outcome.saved) {
      await reload();
    } else {
      noteFailed(plan.plan_id, step.id, leaseRound(act), began, outcome.said);
    }
    noteBusy(plan.plan_id, step.id, null);
  }

  /**
   * Do the runner's one-shot action on `step`, begun at `began` in the send
   * order. ITS ACT IS OUT UNTIL IT IS UNDER WAY ([noteOut]): the app's
   * question and a key's save say what they do at once, and the check before
   * a run, or a question to Ask Crewlet, is out until it is answered, or
   * handed back for an answer still running ([handBack]).
   */
  function runAct(step: AssistantPlanStep, act: OneShot, began: number) {
    const back = () => noteBack(plan.plan_id, step.id, began);
    switch (act.kind) {
      case "browser":
        inBrowser(step, act, began);
        back();
        return;
      case "check":
        void checkFirst(step, act, began);
        return;
      case "save_key":
        void saveKey(step, act, began);
        back();
        return;
      // THE RUNNER'S OWN QUESTIONS leave the composer as it is, and move no
      // page: the person's Do it fills the form beside the panel. One the
      // engine turns away is said where its step draws it ([refuseAct]),
      // never put back in the composer, and one turned away for an answer
      // still running is asked again after it.
      case "prepare":
      case "fill":
      case "ask":
        void askAbout(step, act.kind === "ask" ? (act.about ?? "ask") : act.kind)
          .then((refused) => {
            if (refused?.code === "assistant_turn_running") return handBack(step, act, began);
            if (refused) refuseAct(step, act, refused.sentence, began);
          })
          .finally(back);
        return;
    }
  }

  /**
   * Say why `act` on `step`, begun at `began` in the send order, did not
   * start, where the step draws it: a change keeps its own buttons, so the
   * card says it; any other act is the runner's, whose step says it, with
   * Try again, where the plan has not moved on from it since ([noteFailed]).
   */
  function refuseAct(step: AssistantPlanStep, act: OneShot, said: string, began: number) {
    if (act.kind === "prepare" || act.kind === "fill") setRefused(said);
    else noteFailed(plan.plan_id, step.id, leaseRound(act), began, said);
  }

  /**
   * Claim `act` on `step` (planLease.ts), then take it. Refused, another view
   * of the person's took it or the plan moved under it, and the plan is read
   * again to say so; taken by a card no longer drawn, it is handed back
   * unstarted, for whichever card draws the step next to take ([release]).
   * The claim's answer is not drawn: it says only what this view did, and the
   * act's own run is drawn as it goes, so a first run it claims is taken as a
   * press's is ([takeRun]), never turned back to its check by a gap running
   * out meanwhile. The act begins with the claim, which takes its place in
   * the send order, and is out until it is under way ([runAct]).
   */
  async function leased(step: AssistantPlanStep, act: OneShot) {
    const began = send();
    if (isFirstRun(act)) takeRun(plan.plan_id, step.id, began);
    noteOut(plan.plan_id, step.id, began);
    if (await claimed(step, act, began)) runAct(step, act, began);
    else noteBack(plan.plan_id, step.id, began);
  }

  /**
   * Claim `act` on `step`, begun at `began` in the send order ([leased]):
   * true where this view took it and is still drawn, or where the act began
   * at the press itself (`atPress`: the app's question, asked before the
   * claim), which goes on as the app answers whatever card draws the step.
   */
  async function claimed(
    step: AssistantPlanStep,
    act: OneShot,
    began: number,
    atPress = false,
  ): Promise<boolean> {
    // THE CHECK BEFORE A RUN TAKES NO CLAIM (planLease.ts): the run it lets start does.
    if (!isLeased(act)) return alive.current;
    // A RUN THIS VIEW TOOK, at a press or by itself, is the plan's to say
    // once a read sent after its claim came back, answered or refused, is
    // drawn; a claim handed back for a card no longer drawn leaves it holding
    // none. Only the take begun at `began` holds it ([tookRun]).
    const back = (held: boolean) => {
      if (isFirstRun(act)) tookRun(plan.plan_id, step.id, began, held ? send() : null);
    };
    // A CARD NO LONGER DRAWN hands back what it took, unstarted, as though it
    // never ran ([release]), except an act already under way at the press:
    // its claim holds the round, so the app's answer, a decline included, is
    // the step's in any card drawn.
    const goes = () => alive.current || atPress;
    try {
      const answer = await call(
        LEASE_ROUTE.claim,
        { ...versioned, step: step.id, ...claimOf(act) },
        { id: cardId, opKey: newActOpID() },
      );
      // THE CLAIM ANSWERS EVERY PRESS IT COUNTS: each was made before it, and
      // the act a hand-back leaves to take again still answers it ([notePresses]).
      notePresses(plan.plan_id, step.id, pressesOn(answer, step.id), !goes());
    } catch (err) {
      back(true);
      // TAKEN ELSEWHERE, OR A PLAN THAT MOVED, only where the engine's 409
      // says so ([RestError.unanswered]), and the read says which. Any other
      // answer is said as a move's refusal is ([refusalText]), never
      // `message`, and where the step draws it ([refuseAct]): a runner's
      // act's in whichever card draws the step, this one closed or not.
      if (!(err instanceof RestError && err.status === 409 && !err.unanswered)) {
        refuseAct(step, act, refusalText(err), began);
      }
      if (alive.current) void reload();
      return false;
    }
    back(goes());
    if (goes()) return true;
    void release(step, act);
    return false;
  }

  /**
   * Hand `act`'s claim on `step` back unstarted: once the engine took it
   * back, the act is as though it never ran, and the runner takes it again as
   * a new try ([handedBack]) wherever a card draws the step, so a press its
   * claim's answer counted is answered by that try. False where the engine
   * did not take it back.
   */
  async function release(step: AssistantPlanStep, act: LeasedAct): Promise<boolean> {
    const at = send();
    const next = await call(
      LEASE_ROUTE.release,
      { ...versioned, step: step.id, ...claimOf(act) },
      { id: cardId, opKey: newActOpID() },
    ).catch(() => null);
    if (next === null) return false;
    handedBack(plan.plan_id, step.id, next.version ?? 0);
    unclaim(plan.plan_id, step.id, leaseRound(act));
    // THE NEW TRY SEES NO CLAIM drawn before the release, this view's own,
    // which read as taken would hold it back: the release is drawn where this
    // card still is, and a card drawn since reads that claim as gone
    // ([handedBackSince]).
    take(next, at);
    return true;
  }

  /**
   * The engine turned `act` on `step` away for an answer still running: it
   * never started, so its claim goes back and the runner takes it again once
   * no answer is open. Twice in a row with no answer in view, or a claim that
   * cannot go back, and the step waits for the person's Try again, said as
   * the act's refusal from where it `began` in the send order ([refuseAct]).
   */
  async function handBack(step: AssistantPlanStep, act: OneShot, began: number) {
    if (
      isLeased(act) &&
      turnedAway(plan.plan_id, step.id, holdsMessages()) &&
      (await release(step, act))
    ) {
      return;
    }
    refuseAct(step, act, stillAnswering(pressOf(act)), began);
  }

  /**
   * The person's Check now on a step Crewlet reads in place: read again, at
   * the vendor too. THE WATCH THAT READS THE STEP looks now, its first look
   * made again, so the read is weighed as every look's is ([readLook]); a
   * step no watch reads is read once.
   */
  async function rereadStep(step: AssistantPlanStep) {
    if (step.kind === "outside" && ranItsStep(step.run)) await confirmSeat(step.id);
    if (readsHere === step.id) watcher.lookNow();
    else await reload();
  }

  /**
   * Read the plan's agent's own identity at the vendor again, as its sheet's
   * own re-read after a step there does, once its browser run did the step:
   * the step is then confirmed by what the vendor answers, never the
   * person's word, and read again on the watch's schedule.
   */
  async function confirmSeat(step: string) {
    const seat = plan.seat;
    if (!seat || setup === null) return;
    try {
      await accessApi.act(setup, seat.handle, seat.lane, "done", undefined, {
        stepUpRequestedBy: `Requested by Ask Crewlet to check ${seat.name}'s own account at ${seat.lane_name}`,
      });
      noteReread(plan.plan_id, step, null);
    } catch (err) {
      // A SYNC ALREADY UNDER WAY reads the identity anyway: the watch goes on.
      // Only the engine's 409 says so: a gateway's is said as who answered
      // ([RestError.unanswered]).
      if (!(err instanceof RestError && err.status === 409 && !err.unanswered)) {
        noteReread(plan.plan_id, step, refusalWords(err));
      }
    }
  }

  /**
   * Read the plan for `step`'s watch, a look on its schedule or the person's
   * Check now alike ([useWatch]), its refusal weighed as every read of the
   * plan is ([weighRead], [weighOwn], whose wait the watch's next look takes):
   * the place in the send order the read took, which the watch's next look
   * is timed from ([readWaitFrom]).
   */
  async function readLook(step: string): Promise<number> {
    const at = send();
    try {
      await take(await call("GET /assistant/cards/{id}/plan", null, { id: cardId }), at, true);
    } catch (err) {
      weighRead(plan.plan_id, step, at, err);
      weighOwn(at, err, false);
    }
    return at;
  }

  /**
   * The person's own press on change step `step` for its `act` (Prepare or
   * Do it, [pressOf]), which `then` asks of Ask Crewlet: a step held for
   * their press is told it was pressed first, so its change may be asked
   * for ([afterLift]). The press is out, drawn waiting, until the engine
   * refused it or its claim, or its question was answered, and the step
   * takes no press meanwhile ([noteOut]).
   */
  function pressChange(step: AssistantPlanStep, act: OneShot, then: () => Promise<void>) {
    const began = send();
    noteOut(plan.plan_id, step.id, began, pressOf(act));
    void afterLift(step, act, began, then).finally(() => noteBack(plan.plan_id, step.id, began));
  }

  /**
   * The person's `press` (Continue or Try again) on a step the runner works:
   * a step held for their press is told it was pressed, and acted on once the
   * engine took it, since the engine starts no held step either. The act
   * begins at the press, ahead of the plan drawn where it is not the step's
   * act there, and the press is out, drawn waiting, until the engine refused
   * it or its claim, or its act is under way ([noteOut], [runAct]).
   */
  function resume(step: AssistantPlanStep, act: OneShot, press: string) {
    const began = send();
    noteOut(plan.plan_id, step.id, began, press);
    const held = waits(step) || sawMarkOn(plan.plan_id, step.id);
    // A BROWSER STEP ASKS THE APP AT THE PRESS ITSELF ([inBrowser]), unless
    // the step is held: the engine starts no held step, so the app is asked
    // once the engine took the press.
    const atPress = act.kind === "browser" && !held;
    // THE PRESS CLEARS THE STEP'S HOLD AND ITS CLAIM on the plan, held or
    // not, so this view may claim its act once more; a press on the step's
    // first run takes it, the step's act until the press's own claim is read
    // ([takeRun]). A card no longer drawn claims nothing, but for the app's
    // question it already asked, which goes on as the app answers ([claimed]):
    // its press still asks for the step, which the card that draws it next
    // works. Nor does a press a hold drawn since spent claim ([arm]).
    const run = isFirstRun(act);
    const takes = run ? () => takeRun(plan.plan_id, step.id, began) : undefined;
    const taken = move("resume", step.id, takes).then(async (took) => {
      if (!took) return false;
      // ASKED FROM THE PRESS, so what its own act answers is its own, and
      // where the engine took it, so a hold since spends it ([arm]).
      arm(plan.plan_id, { own: [step.id], at: took.version ?? 0 }, began);
      startedOver(plan.plan_id, step.id);
      if (
        (alive.current || atPress) &&
        claim(plan.plan_id, step.id, waits(step), leaseRound(act), needsPress(act), began)
      ) {
        return claimed(step, act, began, atPress);
      }
      // NO CLAIM FOLLOWS, so the run the press took holds none: the step's
      // act is the plan's to say at once, its check where a reopen cleared it.
      if (run) tookRun(plan.plan_id, step.id, began, null);
      return false;
    });
    // THE PRESS IS BACK where the engine refused it or its claim, or as its
    // act is under way ([runAct]), so no frame offers it in between: with its
    // claim where the app's question, asked at the press, says what it does.
    const back = (ok: boolean): boolean => {
      noteBack(plan.plan_id, step.id, began);
      return ok;
    };
    if (atPress) inBrowser(step, act, began, taken.then(back));
    else void taken.then((ok) => (ok ? runAct(step, act, began) : back(ok)));
  }

  /**
   * Do `then`, the person's `act` on `step` begun at `began` in the send
   * order: at once, or, where the step is held for the press (the engine's
   * mark, one this view saw, or a revision after the person's choice), once
   * the engine took the press as lifting the hold. WHERE THE PLAN RUNS BY
   * ITSELF, THAT PRESS ASKS FOR THE STEP'S ACT as a Continue does ([resume]):
   * a card still drawn takes it, claimed for this tab ([claimed]), so no view
   * asks it again for the press; a card no longer drawn leaves it to the card
   * that draws the step next; and a press a hold drawn since spent asks
   * nothing ([arm]). Walked through, nothing works the plan by itself.
   */
  async function afterLift(
    step: AssistantPlanStep,
    act: OneShot,
    began: number,
    then: () => Promise<void>,
  ): Promise<void> {
    if (!waits(step) && !sawMarkOn(plan.plan_id, step.id)) return then();
    const took = await move("resume", step.id);
    if (!took) return;
    if (took.mode !== "auto") {
      if (alive.current) await then();
      return;
    }
    arm(plan.plan_id, { own: [step.id], at: took.version ?? 0 }, began);
    startedOver(plan.plan_id, step.id);
    if (
      alive.current &&
      claim(plan.plan_id, step.id, waits(step), leaseRound(act), needsPress(act), began) &&
      (await claimed(step, act, began))
    ) {
      await then();
    }
  }

  /** Approve a goal step's change with its screen open, ringing what it changed once applied. */
  function approve(proposal: AssistantProposalCard, step: AssistantPlanStep) {
    const target = goTo(step.change?.screen);
    if (target) ringWhenApplied(proposal, target.path);
    on.approve(proposal);
  }

  // A FILL WAITING ON ITS APPROVAL is the drawer's, so a card drawn again
  // (a phone's panel coming back) still shows its step in progress.
  const waiting = pendingFill();
  const proposalOf = (s: AssistantPlanStep) =>
    s.change?.proposal_id ? proposals.get(s.change.proposal_id) : undefined;
  // A STEP'S BROWSER RUN, from the turn the engine bound to it: live while
  // that turn is, and its buttons wait meanwhile.
  const runOf = (s: AssistantPlanStep) => runs.get(runKey(plan.plan_id, s.id));
  const running = (s: AssistantPlanStep) => {
    const run = runOf(s);
    return run !== undefined && isOpen(run.phase);
  };
  /** Whether step `s`'s browser run ended with no record of it on the plan as drawn. */
  const unrecorded = (s: AssistantPlanStep): boolean => {
    const run = runOf(s);
    return run !== undefined && !isOpen(run.phase) && s.run?.turn_id !== run.id;
  };
  /**
   * Whether step `s`'s run ended unrecorded and the card holds no answer to
   * the read sent for it, or to a request since ([landed]): how it ended is
   * not known here yet, so its block says so and nothing else
   * ([RUN_SETTLING]), as it is after a remount.
   */
  const pending = (s: AssistantPlanStep): boolean =>
    unrecorded(s) && !(landed >= (settleFrom.get(runOf(s)!.id) ?? Infinity));
  /**
   * Why step `s`'s run is still settling where the engine refused a read of
   * the plan sent for it, or since, naming no wait ([weighOwn]): its words,
   * which nothing reads past on its own until an answer comes.
   */
  const unreadOf = (s: AssistantPlanStep): string | undefined => {
    const from = pending(s) ? settleFrom.get(runOf(s)!.id) : undefined;
    return from !== undefined && unread !== null && unread.at >= from ? unread.said : undefined;
  };
  /**
   * Whether a pending run's step is the runner's meanwhile, offering no
   * press. Derived as drawn, so no frame shows the press first; a stopped
   * plan settles nothing.
   */
  const settling = (s: AssistantPlanStep): boolean => auto && !plan.stopped && pending(s);
  /** What the runner says it does on step `s` now, its own line or a run's settling. */
  const lineOf = (s: AssistantPlanStep): string | undefined =>
    busyOf(plan.plan_id, s.id) ?? (settling(s) ? RUN_SETTLING : undefined);
  const identityOf = (s: AssistantPlanStep) =>
    plan.steps.find((f) => f.browser?.upload === s.id)?.browser?.identity ?? null;
  /**
   * Where the plan saves the key step `s` takes, from the engine's binding
   * and never a step's words: drawn on the step's row from before the choice,
   * which covers it (ADR-0186), wherever the plan may save it itself.
   */
  const keyTo = (s: AssistantPlanStep): string | undefined => {
    const id = browsable && mode !== "guide" ? identityOf(s) : null;
    return id ? `Saves the key to ${id.agent} as its ${id.lane_name} identity` : undefined;
  };
  const keys = [...new Set(plan.steps.map(keyTo).filter((k) => k !== undefined))];
  /** The press beginning on a way: the revision it is made on. */
  const notePress = () => {
    pressedOn.current = plan.revision;
  };
  /** What the runner knows of step `s` beside the step itself. */
  const factsOf = (s: AssistantPlanStep, held?: HandedFile | null): StepFacts => {
    const slot = uploadOf(plan, s, setup);
    return {
      goal: setup === null,
      inReach: inReach(s),
      held:
        held !== undefined
          ? held
          : slot
            ? waitingFile(slot.kind, slot.field, slot.plan, slot.step)
            : null,
      identity: identityOf(s),
      listed,
      saved: savedHere(plan.plan_id, s.id),
      watchedOut: watchedOut(plan.plan_id, watchKey(s), Date.now()),
      // A CHECK ALREADY LET ITS RUN START where the plan holds the run's claim,
      // whichever view's check it was, or this view took that run, at a press
      // or by itself, and no read since its claim says where it stands ([takeRun]).
      checkedNow:
        checkedWithinGap(s, Date.now()) ||
        checkedHere(plan.plan_id, s.id) ||
        claimedOn(s, BROWSER_RUN) ||
        takingRun(plan.plan_id, s.id),
    };
  };
  const stateOf = (s: AssistantPlanStep): AssistantPlanStepState => {
    if (alreadySo(s)) return "not_needed";
    if (s.state === "done" || s.state === "not_needed") return s.state;
    if (running(s)) return "in_progress";
    if (lineOf(s) !== undefined) return "in_progress";
    if (local?.step === s.id) return local.state;
    // A KEY SAVED HERE, NOT YET READ DONE: Crewlet is confirming it, unless
    // the engine holds its reads ([readRefused]).
    if (auto && !plan.stopped && savedHere(plan.plan_id, s.id) && !readHeldOn(plan.plan_id, s.id)) {
      return "checking";
    }
    if (APPLYING.has(proposalOf(s)?.state ?? "")) return "in_progress";
    // A WATCHED STEP'S MISS IS ITS WAIT: the runner looks again, so it reads
    // as the step under way, never as failed; a run a check refuted is not.
    const act = s.state === "failed" && auto && !plan.stopped ? runnerAct(s, factsOf(s)) : null;
    if (act?.kind === "watch" || (act?.kind === "ask" && act.about === "unconfirmed")) {
      return "next";
    }
    return setup !== null && waiting?.kind === setup && waiting.field === s.field
      ? "in_progress"
      : s.state;
  };
  const required = plan.steps.filter((s) => s.state !== "optional" && s.state !== "skipped");
  const done = required.filter((s) => s.state === "done" || s.state === "not_needed").length;
  // THE END IS THE GOAL'S, as the engine reads it: every step done is not
  // the end while the goal's own check still fails.
  const complete = done === required.length && (plan.goal?.met ?? true);
  // A PLAN THAT STOPPED OR FINISHED asks nothing more about its mode.
  const over = plan.stopped || complete;
  useEffect(() => {
    if (over) setLeaving(false);
  }, [over]);
  const current = plan.steps.find((s) =>
    ["next", "failed", "in_progress", "checking"].includes(stateOf(s)),
  );
  // ONLY THE CURRENT STEP IS OPEN: a finished one folds behind its title, an
  // optional one opens only once nothing else is left, and the rest are a line.
  const opens = (s: AssistantPlanStep) => {
    const state = stateOf(s);
    return (
      s.id === current?.id ||
      FINISHED.has(state) ||
      (current === undefined && state === "optional") ||
      runNeedsYou(runOf(s))
    );
  };
  const runIn = (s: AssistantPlanStep) => {
    const run = runOf(s);
    if (!run || !drawRun) return undefined;
    // A READ REFUSED THAT ITS STEP SAYS ([readsSaidOf]) holds its settling, read for no more.
    const held = unreadOf(s) !== undefined || (s.id === readsHere && heldNow);
    return drawRun(run, s.run, !pending(s) ? false : held ? "refused" : "reading");
  };
  /**
   * Whether step `s` waits for the person's press before the runner works
   * it: the engine says so (the model's reopen made it current), or a
   * revision after the person chose Let Ask Crewlet do it added or changed
   * it. The second is read here too, for a revision drawn before the
   * engine's mark reached it. Nothing else holds a step: the choice took the
   * plan as it stood, whatever text its author read first.
   */
  const waits = (s: AssistantPlanStep): boolean => {
    if (s.awaits_press) return true;
    const proceeded = plan.proceeded ?? proceededAt(plan.plan_id);
    return proceeded > 0 && plan.revision > proceeded && markOf(plan, s.id) !== undefined;
  };
  // WHAT THIS VIEW SEES DONE, so a step made current again by anything but a
  // press here waits for one. Before the runner's own effect below.
  const doneIds = plan.steps
    .filter((s) => s.state === "done")
    .map((s) => s.id)
    .join("\u0000");
  // EACH STEP HELD FOR A PRESS, by its press count, at the version drawn: a
  // hold newer than a press that asked for the step spends it ([sawMarked]).
  const holds = plan.steps.filter((s) => s.awaits_press).map((s) => [s.id, s.presses ?? 0]);
  const marks = holds.length === 0 ? "" : JSON.stringify([plan.version ?? 0, holds]);
  // A PRESS MADE ELSEWHERE (asked in the chat, or in another view) is
  // followed from its step's count rising ([sawPresses]).
  const pressCounts = JSON.stringify([...pressesOf(plan)]);
  useEffect(() => {
    onRevision(plan.plan_id, plan.revision);
    sawDone(plan.plan_id, doneIds === "" ? [] : doneIds.split("\u0000"));
    const [at, steps] = (marks === "" ? [0, []] : JSON.parse(marks)) as [
      number,
      [string, number][],
    ];
    sawMarked(plan.plan_id, new Map(steps), at);
    sawPresses(plan.plan_id, new Map(JSON.parse(pressCounts) as [string, number][]));
  }, [plan.plan_id, plan.revision, doneIds, marks, pressCounts]);
  const upload = current ? uploadOf(plan, current, setup) : null;
  const held = useWaiting(upload);
  const holding = useHoldsMessages();
  // WHAT THE RUNNER DOES ON THE CURRENT STEP, on a plan proceeded with Let Ask
  // Crewlet do it that is not over.
  // WALKED THROUGH, a step its browser run did that Crewlet checks is still
  // confirmed by that check, never by the person's word ([guideAct]).
  const act: RunnerAct | null =
    !over && current
      ? auto
        ? runnerAct(current, factsOf(current, held))
        : guideAct(current)
      : null;
  const oneShot = act !== null && isOneShot(act) ? act : null;
  // WHAT AN ACT'S REFUSAL SAYS LASTS WHILE THAT ACT IS THE STEP'S UNDER WAY,
  // as the plan the card read draws it ([sawAct]), never as its first draw,
  // the thread's own copy of the plan, would.
  const acting = current ? `${current.id}\u0000${oneShot ? leaseRound(oneShot) : ""}` : "";
  const readOnce = landed > 0;
  useEffect(() => {
    if (!readOnce) return;
    sawAct(plan.plan_id, current?.id ?? null, oneShot ? leaseRound(oneShot) : null);
    // `current` and `oneShot` are this render's; `acting` names them.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [plan.plan_id, acting, readOnce]);
  // A ONE-SHOT ACTION RUNS ONCE, as its step becomes current after the
  // person's press, and again only at a press for that step; never while its
  // run or its change is under way, nor while an act on it is not yet under
  // way, whoever began it ([noteOut]).
  const idle =
    current !== undefined &&
    pressing === 0 &&
    outOn(plan.plan_id, current.id) === undefined &&
    !running(current) &&
    lineOf(current) === undefined &&
    stateOf(current) !== "in_progress";
  // AN ANSWER OF THE RUNNER'S WAITS ITS TURN: while another answer runs, or
  // the person's message waits to go after it, the engine would refuse it, so
  // it starts once that answer ends, as the waiting message is sent. AN ACT
  // HANDED BACK is a new try of the same act, in the same round, and so is
  // one a press made elsewhere asked for ([sawPresses]).
  // A STEP NOT CONFIRMED IN TEN MINUTES is asked about only while its watch
  // looks, and once a check of it that is out is answered and drawn: the
  // question says Crewlet checked it all that time, which a watch whose reads
  // the engine holds ([readRefused]), or whose checking a refused check ended
  // ([noteStopped]), did not, and a check out, Check now's on such a watch
  // included, may yet read the step done.
  const unconfirmedHeld =
    oneShot?.kind === "ask" &&
    oneShot.about === "unconfirmed" &&
    (readHeldOn(plan.plan_id, current!.id) ||
      stoppedOf(plan.plan_id, watchKey(current!)) !== undefined ||
      (local?.step === current!.id && local.state === "checking"));
  const actKey =
    oneShot && idle && !(holding && startsAnswer(oneShot)) && !unconfirmedHeld
      ? `${current!.id}\u0000${leaseRound(oneShot)}\u0000${handBacks(plan.plan_id, current!.id)}\u0000${current!.presses ?? 0}`
      : null;
  // THE CHOICE THE ENGINE RECORDED arms this view as the press did the one it
  // was made in: a reload, or another tab, goes on with the plan.
  const recorded = auto && !plan.stopped && (plan.proceeded ?? 0) > 0;
  useEffect(() => {
    if (recorded) rearm(plan.plan_id);
  }, [recorded, plan.plan_id]);
  useEffect(() => {
    if (actKey === null || !current || !oneShot) return;
    const round = leaseRound(oneShot);
    // TAKEN ALREADY, by this view or another: it runs again only at a press,
    // but for a claim this view handed back since the plan drawn, which a
    // card no longer drawn sent and no card drew ([handedBackSince]).
    if (
      claimedOn(current, oneShot) &&
      !handedBackSince(plan.plan_id, current.id, plan.version ?? 0)
    ) {
      claim(plan.plan_id, current.id, waits(current), round, needsPress(oneShot));
      return;
    }
    if (claim(plan.plan_id, current.id, waits(current), round, needsPress(oneShot))) {
      void leased(current, oneShot);
    }
    // `current` and `oneShot` are this render's; the key alone decides an act.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [actKey, plan.plan_id, recorded]);
  // A WATCHED STEP IS LOOKED AT on its schedule while the person can see it:
  // a step with a check by its check, which reads as checking until its
  // answer is drawn, and a key step whose key was saved here by reading the
  // plan again (the check move would record the person's word for it).
  // A STEP THE PLAN READS IN PLACE ([readsInPlace]) is watched by reading the
  // plan again, and held while the engine refuses its read with no wait.
  // A STEP ASKED ABOUT is still watched, as it was before the question.
  const asked = act?.kind === "ask" ? act.by : undefined;
  const confirming = act !== null && readsInPlace(act);
  const readsHere = confirming ? current?.id : undefined;
  const heldNow = readsHere !== undefined && readHeldOn(plan.plan_id, readsHere);
  /**
   * What step `s` says of a read it waits on that did not finish: where it
   * reads in place, its agent's re-read at the vendor and its watch's held,
   * and the card's own read its ended run waits on, refused ([unreadOf]),
   * where no hold says so already.
   */
  const readsSaidOf = (s: AssistantPlanStep): (string | undefined)[] => [
    ...(s.id === readsHere ? [rereadFailedOf(plan.plan_id, s.id), holdOf(plan.plan_id, s.id)] : []),
    s.id === readsHere && heldNow ? undefined : unreadOf(s),
  ];
  // A STEP WATCHED BY ITS CHECK: a check the engine refuses ends the watch,
  // in every card of the plan, which says why until the person's Check now
  // looks again ([noteStopped]).
  const checksHere =
    act !== null && (act.kind === "watch" || act.kind === "ask") && act.by === "check"
      ? current?.id
      : undefined;
  /** Why the engine refused the check that ended step `s`'s watch, where it watches by its check. */
  const stoppedHere = (s: AssistantPlanStep): string | undefined =>
    s.id === checksHere ? stoppedOf(plan.plan_id, watchKey(s)) : undefined;
  // THE AGENT'S IDENTITY IS READ AT THE VENDOR once after the run that did
  // its step, in this tab; again only at the person's Check now.
  const rereads =
    current?.kind === "outside" &&
    current.watch === "read" &&
    ranItsStep(current.run) &&
    (act?.kind === "confirm" || asked === "read");
  const timed = act?.kind === "watch" || act?.kind === "confirm" || asked !== undefined;
  // THE WATCH'S TEN MINUTES ARE THE CARD'S OWN CLOCK, as its looks are: the
  // card is drawn again the minute they are out ([watchedOutAt]), so its
  // question is asked then, never at whatever draws the card next.
  const due = timed && current ? watchedOutAt(plan.plan_id, watchKey(current)) : undefined;
  const [, dueDrawn] = useState(0);
  useEffect(() => {
    if (due === undefined) return;
    const left = due - Date.now();
    if (left <= 0) return;
    const timer = window.setTimeout(() => dueDrawn((n) => n + 1), left);
    return () => window.clearTimeout(timer);
  }, [due]);
  const watcher = useWatch(
    (act?.kind === "watch" || asked !== undefined || confirming) && current
      ? { plan: plan.plan_id, step: current.id }
      : null,
    control.open,
    async (step, pressed) => {
      // A WATCH HAS AN EXIT: timed from its first look in this page view.
      if (timed && current) noteWatching(plan.plan_id, watchKey(current), Date.now());
      if (confirming) {
        // HELD, A LOOK ON THE SCHEDULE ASKS NOTHING until the engine answers a
        // read sent after the one it refused, from any card of the plan, or
        // names a wait for one ([readRefused]); the person's Check now is a
        // look that asks.
        if (!pressed && readHeldOn(plan.plan_id, step)) return { next: 0 };
        if (rereads && claimReread(plan.plan_id, step, current.run!.turn_id))
          await confirmSeat(step);
        const read = await readLook(step);
        if (alive.current) {
          setConfirmed((was) => ({ step, looks: was.step === step ? was.looks + 1 : 1 }));
        }
        return { next: 0, read };
      }
      // A WATCH A REFUSED CHECK ENDED STAYS ENDED wherever its card is drawn
      // (the tab come back to, Ask Crewlet opened again): a look on the
      // schedule checks nothing, and the person's Check now, a look made
      // again, takes back what ended it ([noteStopped]).
      const watched = plan.steps.find((s) => s.id === step);
      const watch = watched ? watchKey(watched) : step;
      if (stoppedOf(plan.plan_id, watch) !== undefined) {
        if (!pressed) return { next: "end" };
        noteStopped(plan.plan_id, watch, null);
      }
      const at = send();
      // THE CHECK IS A PHASE OF ITS OWN from the moment it is sent.
      phaseAt.current = Date.now();
      setLocal({ step, state: "checking" });
      const checked = () => {
        if (alive.current) setLocal((was) => (was?.step === step ? null : was));
      };
      try {
        const answer = await call(
          MOVE_ROUTE.check,
          { ...versioned, step },
          { id: cardId, opKey: newActOpID() },
        );
        // THE SCHEDULE NEVER WAITS ON THE DRAW, which may hold the answer back.
        void take(answer, at, true).then(checked);
        return { next: 0 };
      } catch (err) {
        checked();
        // A REFUSAL NO WAIT CHANGES ([lookAgainIn]) ends the watch, which the
        // step says in the engine's words until the person's Check now, and
        // reads the plan again as it stands: a 503 naming no wait, or a
        // refusal of the move itself (a plan stopped, a step gone, a check
        // its reader may not make). One of a check sent before a request the
        // engine already answered is stale, and the watch goes on. A check
        // inside the engine's gap is a 429's wait.
        const wait = lookAgainIn(err);
        if (wait !== null) return { next: wait };
        if (answeredAfter(plan.plan_id, at)) return { next: 0 };
        noteStopped(plan.plan_id, watch, refusalText(err));
        void reload();
        return { next: "end" };
      }
    },
  );
  inPlace.current =
    readsHere === undefined
      ? null
      : { plan: plan.plan_id, step: readsHere, waitNamed: watcher.waitNamed };

  // A BROWSER RUN THAT ENDED settles once the card holds an answer to the read
  // it sends for it, or to a later request ([pending]): a record the engine
  // made before the run ended is on that answer, so one missing there is
  // never coming. A read not answered, or whose answer a press dropped
  // ([readAfterPress]), leaves it settling, read again at the wait the engine
  // named, on a backoff where nobody refused it ([relost]), or, refused
  // naming none, at the next read ([weighOwn]). Keyed by the runs' ids as a
  // list, since a send refused before its turn began has an empty one.
  const pendingRuns = JSON.stringify(plan.steps.filter(pending).map((s) => runOf(s)!.id));
  useEffect(() => {
    const ids = (JSON.parse(pendingRuns) as string[]).filter((id) => !settleFrom.has(id));
    if (ids.length === 0) return;
    const at = send();
    setSettleFrom((was) => new Map([...was, ...ids.map((id) => [id, at] as const)]));
    void readAgain(at, 0);
  }, [pendingRuns, settleFrom, readAgain, send]);
  // A RUN'S END WAITING ON THE CARD'S OWN READ FOR IT, FAILED WITH NOBODY'S
  // REFUSAL ([lost]), has the plan read again on the backoff ([lostWait])
  // while its step says it reads and no wait the engine named is out, timed
  // from that failure alone, which no other read's failure changes, and never
  // while a read the card made on its own since is out ([readAgain]). A step
  // whose read the engine refused naming no wait says so instead, and
  // nothing reads it again on its own.
  const relost =
    lost !== null &&
    rereadAt === null &&
    plan.steps.some(
      (s) =>
        pending(s) &&
        unreadOf(s) === undefined &&
        (settleFrom.get(runOf(s)!.id) ?? Infinity) <= lost.at,
    );
  useEffect(() => {
    if (!relost || lost === null) return;
    const timer = window.setTimeout(() => void readAgain(send(), lost.n + 1), lostWait(lost.n));
    return () => window.clearTimeout(timer);
  }, [relost, lost, readAgain]);

  // THE STEP UNDER WAY STAYS IN VIEW: followed only when it changes, never on
  // the card's first draw, so the person's own scrolling is never fought.
  const steps = useRef<HTMLDivElement>(null);
  const [unfolded, setUnfolded] = useState(false);
  const followed = useRef<string | null | undefined>(undefined);
  const currentId = current?.id ?? null;
  useEffect(() => {
    const first = followed.current === undefined;
    if (followed.current === currentId) return;
    followed.current = currentId;
    if (first || currentId === null) return;
    const el = steps.current?.querySelector<HTMLElement>('[aria-current="step"]');
    const fold = steps.current?.firstElementChild?.getBoundingClientRect();
    if (!el) return;
    // A STEP BEHIND THE FOLD opens the plan, so the step is there to be seen.
    if (fold && el.getBoundingClientRect().bottom > fold.bottom) setUnfolded(true);
    requestAnimationFrame(() => bringIntoView(el));
  }, [currentId]);

  // FOCUS NEVER FALLS TO THE PAGE from the card. What last took focus in it
  // (`focused`, kept while the window is behind) that a commit took away, or
  // left in place unable to hold it, hands focus to the step under way, else
  // to the plan's title, a reading position with no ring: a pressed choice,
  // Continue or Try again, a held step's Check now once a read is answered, a
  // step read done, whose content stays to draw its words with no focus stop,
  // Stop plan. A press whose landing is elsewhere names it (`focusTo`), read
  // once, on the render its press brought, so none is left to take focus later.
  const head = useRef<HTMLDivElement>(null);
  const focused = useKeptFocus();
  useLayoutEffect(() => {
    const want = focusTo.current;
    focusTo.current = null;
    const gone = focused.gone();
    if ((want === null && !gone) || !focusOnPage()) return;
    const target =
      (want === null
        ? null
        : modeBox.current?.querySelector<HTMLElement>(
            want === "choices" ? 'button[aria-pressed="true"]' : "button",
          )) ??
      steps.current?.querySelector<HTMLElement>("[data-step-task]") ??
      head.current?.querySelector<HTMLElement>("h3");
    if (target) focusQuietly(target);
  });
  // THE RUNNER IS HEARD: what it starts, saves or waits on; why it stopped
  // is its live callout's to say (`RunnerStep`), once.
  const busyNow = current ? lineOf(current) : undefined;
  const watching = act?.kind === "watch" && !heldNow ? current?.id : undefined;
  const missing = act?.kind === "key_missing" ? current?.id : undefined;
  // A KEY STEP'S LINE, and a watched step's first check, are said once each;
  // a step whose reads are held says why in its live callout instead.
  const keyLine =
    act?.kind === "key_wait" && !busyNow && !heldNow
      ? act.saved
        ? keySaved(act.identity)
        : LOOKING
      : "";
  const checkingStep =
    act?.kind === "watch" && local?.state === "checking" && local.step === current?.id
      ? current.id
      : "";
  const checkSaid = useRef("");
  useEffect(() => {
    if (busyNow) announce(busyNow);
  }, [busyNow]);
  useEffect(() => {
    if (keyLine) announce(keyLine);
  }, [keyLine]);
  useEffect(() => {
    if (checkingStep === "" || checkSaid.current === checkingStep) return;
    checkSaid.current = checkingStep;
    announce(CHECKING);
  }, [checkingStep]);
  useEffect(() => {
    if (watching) announce(WATCHING);
  }, [watching]);
  useEffect(() => {
    if (missing) announce(KEY_MISSING);
  }, [missing]);

  // THE PHASE ON SCREEN, whose start a paced answer waits from: the plan as
  // drawn, the step under way, its state and the runner's line on it. Only a
  // running plan is paced; its first draw starts no wait.
  paced.current = auto && !over;
  const phase = [
    phaseOf(plan),
    current?.id ?? "",
    current ? stateOf(current) : "",
    busyNow ?? "",
  ].join("\u0001");
  const phased = useRef(false);
  useEffect(() => {
    if (!phased.current) {
      phased.current = true;
      return;
    }
    phaseAt.current = Date.now();
    flush();
  }, [phase, flush]);

  /**
   * Whether step `s` is being checked: by this card, or by the person's
   * check out in any card of the plan, which takes no second ([noteMove]).
   */
  const checkingOn = (s: AssistantPlanStep): boolean =>
    (local?.step === s.id && local.state === "checking") || movingOn(plan.plan_id, "check", s.id);

  /**
   * Whether another tab or window of the person's took the act of `s`, the
   * step under way, in its round: a press here is what picks it up. Read off
   * the claim the plan drawn carries, never off this view's runner, which
   * records that claim only once no answer holds its act back ([actKey]).
   */
  const tookElsewhere = (s: AssistantPlanStep): boolean =>
    oneShot !== null && claimedOn(s, oneShot) && claimedElsewhere(s);

  /** What the runner shows on step `s`, where it works it. */
  const runnerOf = (s: AssistantPlanStep): StepRunner | undefined => {
    // A CHANGE THE RUNNER PREPARED OR FILLED is the person's to approve, with
    // the step's own buttons; walked through, every step is the person's.
    if (
      !auto ||
      s.id !== current?.id ||
      act === null ||
      act.kind === "prepare" ||
      act.kind === "fill" ||
      act.kind === "approve"
    ) {
      return undefined;
    }
    // ONLY THE STEP'S OWN ACT REFUSED ASKS FOR TRY AGAIN ([failedOf]), and
    // only while that act is the step's: a check that ended its watch, a hold
    // on its reads, or its agent's re-read refused at the vendor is said
    // beside the press the step offers, and Check now looks again.
    const own = oneShot !== null ? failedOf(plan.plan_id, s.id, leaseRound(oneShot)) : undefined;
    const refused = own !== undefined;
    // TRY AGAIN where what ran came back undone, or a check since refuted it
    // (which runs it in the browser once more); CONTINUE where nothing ran in
    // this view or something else made the step current again.
    const undone = s.run?.outcome === "not_done";
    // THE SAME RUN A PRESS ASKED IN THE CHAT STARTS ([runnerAct]): one claim
    // of one round, whichever way the person asked.
    const again =
      oneShot?.kind === "ask" && oneShot.about === "missing" && inReach(s)
        ? ({ kind: "browser", again: oneShot.after } as const)
        : oneShot;
    const elsewhere = tookElsewhere(s);
    const label =
      refused || undone || again !== oneShot
        ? ASSISTANT_PLAN_LABEL_RETRY
        : ASSISTANT_PLAN_LABEL_CONTINUE;
    // ONE PRESS AT A TIME: one whose act is not yet under way is drawn
    // waiting, and takes no second press ([noteOut]).
    const waiting = outOn(plan.plan_id, s.id)?.press;
    return {
      act,
      // A RUN'S SETTLING IS SAID IN ITS BLOCK, which says how it ended.
      busy: busyOf(plan.plan_id, s.id),
      checking: checkingOn(s),
      wayOut: confirmed.step === s.id && watchedLong(confirmed.looks),
      failed: passage([own, stoppedHere(s), ...readsSaidOf(s)]),
      refused,
      watchEnded: stoppedHere(s) !== undefined,
      reads: confirming,
      readHeld: heldNow,
      held: waits(s) || sawMarkOn(plan.plan_id, s.id),
      changed: waits(s) ? changedAfter(plan, s.id) : undefined,
      elsewhere,
      // A PRESS PICKS THE STEP UP where nothing is about to: a step held for
      // it, a key's save no press in this page view armed, a step another
      // view claimed, after a refusal, or a round that already ran it.
      resume: waiting
        ? { label: waiting, press: null }
        : oneShot &&
            again &&
            idle &&
            (elsewhere ||
              refused ||
              !mayRun(plan.plan_id, s.id, waits(s), leaseRound(oneShot), needsPress(oneShot)))
          ? { label, press: () => resume(s, again, label) }
          : undefined,
    };
  };

  /**
   * The Continue on change step `s` whose Prepare or Do it another tab or
   * window of the person's took ([tookElsewhere]), as on a runner's step, its
   * press null while that press is out, drawn waiting in place of the step's
   * own ([noteOut]); undefined otherwise. A change draws no runner
   * ([runnerOf]), so its own step says so, with Continue in place of its own press.
   */
  const elsewhereOf = (s: AssistantPlanStep): { press: (() => void) | null } | undefined => {
    if (s.id !== current?.id || (oneShot?.kind !== "prepare" && oneShot?.kind !== "fill")) {
      return undefined;
    }
    if (outOn(plan.plan_id, s.id)?.press === ASSISTANT_PLAN_LABEL_CONTINUE) return { press: null };
    return idle && tookElsewhere(s)
      ? { press: () => resume(s, oneShot, ASSISTANT_PLAN_LABEL_CONTINUE) }
      : undefined;
  };

  return (
    <Card
      as="article"
      padding="md"
      className="plan-card"
      aria-label={plan.title}
      onFocus={focused.onFocus}
      onBlur={focused.onBlur}
    >
      <div ref={head} className="plan-card-head">
        <Text variant="heading" as="h3" tabIndex={-1}>
          {plan.title}
        </Text>
        <Text variant="caption" tone="secondary">
          {done} of {required.length} steps done · {plan.from}
        </Text>
      </div>
      {plan.revised && <Text as="p">Updated after: {plan.revised.reason}</Text>}
      {/* WHAT THE CHOICE COVERS is in view before it: whose words wrote the
          plan, and where each key goes (`keyTo`). */}
      {plan.taint && (
        <Text variant="caption" tone="secondary" as="p">
          {planWrittenAfterOf(plan.taint, !plan.stopped && !complete)}
        </Text>
      )}
      {browsable && !plan.stopped && !complete ? (
        <div ref={modeBox} className="plan-card-mode">
          {mode === null || changing ? (
            // REOPENED BY CHANGE, the recorded way is drawn chosen.
            <ChoiceButtons
              label={MODE_QUESTION}
              options={MODE_OPTIONS}
              recommended="auto"
              chosen={mode ?? undefined}
              pending={choosing}
              onChoose={(value) => pick(value as AssistantPlanMode)}
              onPointerDownCapture={notePress}
              onKeyDownCapture={(e) => {
                if (e.key === "Enter" || e.key === " ") notePress();
              }}
            />
          ) : (
            <Inline gap={2} wrap>
              <Text variant="caption" tone="secondary" as="span">
                Recorded: {modeLabel(mode)}
                {mode === "auto" && keys.length > 0 ? `. ${keys.join(". ")}.` : null}
              </Text>
              <Button
                size="small"
                variant="ghost"
                aria-label="Change how to do this"
                onClick={change}
              >
                Change
              </Button>
            </Inline>
          )}
        </div>
      ) : null}
      <div ref={steps}>
        <Clamp height={PLAN_FOLD} open={unfolded} onOpenChange={setUnfolded}>
          <Stepper
            variant="plan"
            density="compact"
            label={plan.title}
            current={current?.id ?? null}
            collapseDone
            // FINISHED STEPS RECEDE behind the one under way; a plan that is
            // over keeps them as they are, its done card unchanged.
            settled={over ? "default" : "quiet"}
            // A STEP STILL TO DO DRAWS NO CHIP: its mark says how it is
            // getting on, and its name still says it to a screen reader.
            stateTags="except-progress"
            // EVERY STEP TAKEN OUT SINCE THE CHOICE, each with why.
            removed={plan.revised?.dropped?.map((d) => ({
              id: d.id,
              label: (
                <>
                  <span>{d.title}</span> <Caption tone="secondary">{`after ${d.reason}`}</Caption>
                </>
              ),
            }))}
            steps={plan.steps.map((s) => ({
              id: s.id,
              label: s.title,
              state: STATE[stateOf(s)],
              mark: markOf(plan, s.id),
              description:
                [
                  s.id !== current?.id
                    ? undefined
                    : s.where === "Crewlet"
                      ? "In Crewlet"
                      : `Outside · ${s.where}`,
                  keyTo(s),
                ]
                  .filter((d) => d !== undefined)
                  .join(" · ") || undefined,
              // A STOPPED PLAN SHOWS NOTHING TO DO, but a run of it that needs the
              // person (a hand-off, a change to approve) is still drawn.
              body: plan.stopped ? (
                runNeedsYou(runOf(s)) ? (
                  runIn(s)
                ) : undefined
              ) : !opens(s) ? undefined : (
                <StepBody
                  step={s}
                  state={stateOf(s)}
                  busy={checkingOn(s)}
                  starting={outOn(plan.plan_id, s.id) !== undefined}
                  skipping={movingOn(plan.plan_id, "skip", s.id)}
                  doingAgain={movingOn(plan.plan_id, "reopen", s.id)}
                  goal={setup === null}
                  current={s.id === current?.id}
                  tainted={tainted(plan, s.id)}
                  changed={waits(s) ? changedAfter(plan, s.id) : undefined}
                  proposal={proposalOf(s)}
                  run={FINISHED.has(stateOf(s)) && !runNeedsYou(runOf(s)) ? undefined : runIn(s)}
                  inert={running(s) ? RUNNING : undefined}
                  mode={mode}
                  runner={runnerOf(s)}
                  watchSaid={passage([stoppedHere(s), ...readsSaidOf(s)])}
                  watchEnded={stoppedHere(s) !== undefined}
                  elsewhere={elsewhereOf(s)}
                  act={{
                    do: () => pressChange(s, { kind: "fill" }, () => doIt(s)),
                    show: () => showField(s),
                    open: (link) => {
                      offer(s);
                      void goTo(link);
                    },
                    check: () => void move("check", s.id),
                    reread: () => void rereadStep(s),
                    watch: watcher.lookNow,
                    skip: () => void move("skip", s.id),
                    prepare: () =>
                      pressChange(s, { kind: "prepare" }, async () => {
                        const refused = await askAbout(s, "prepare");
                        if (refused && alive.current) setRefused(refused.sentence);
                      }),
                    approve: (proposal) => approve(proposal, s),
                    reopen: () => again(s),
                  }}
                />
              ),
            }))}
          />
        </Clamp>
      </div>
      {refused && (
        <Callout variant="warning" title="Not done">
          {refused}
        </Callout>
      )}
      {/* WHAT STILL BLOCKS THE GOAL, in the engine's one line. */}
      {!plan.stopped && !complete && plan.goal?.blocks && (
        <Text variant="caption" tone="secondary" as="p">
          {plan.goal.blocks}
        </Text>
      )}
      {plan.stopped ? (
        <Callout variant="neutral" title="Plan stopped">
          Nothing more will be done, and what was already saved stays saved.
        </Callout>
      ) : complete ? (
        <Callout variant="success" title="Every step is done">
          {plan.seat && plan.goal
            ? `${plan.goal.said}.`
            : setup !== null
              ? `${plan.goal?.said ?? plan.title} and ready for your agents.`
              : "Nothing is left to do for this plan."}
        </Callout>
      ) : (
        <div className="plan-card-foot">
          <Text variant="caption" tone="tertiary">
            {auto
              ? "You approve each change and sign in yourself."
              : "One approval per step. Nothing runs without you."}
          </Text>
          <Button
            size="small"
            variant="ghost"
            loading={movingOn(plan.plan_id, "stop", "")}
            onClick={() => void move("stop")}
          >
            Stop plan
          </Button>
        </div>
      )}
      <ConfirmModal
        open={reopening !== null}
        size="sm"
        title="Do this step again?"
        message={`“${reopening?.title ?? ""}” and every step after it start again, and what they recorded here is cleared. Nothing at the vendor or in Crewlet is undone.`}
        confirmLabel={ASSISTANT_PLAN_LABEL_REOPEN}
        cancelLabel="Cancel"
        onClose={() => setReopening(null)}
        onConfirm={async () => {
          const step = reopening;
          setReopening(null);
          if (step) await reopen(step.id);
        }}
      />
      <ConfirmModal
        open={leaving && !over}
        size="sm"
        title={`Switch to ${ASSISTANT_PLAN_LABEL_GUIDE}?`}
        message="Crewlet stops working in your browser on this step."
        confirmLabel="Switch"
        cancelLabel="Keep going"
        onClose={() => setLeaving(false)}
        onConfirm={async () => {
          setLeaving(false);
          if (!over) await choose("guide");
        }}
      />
    </Card>
  );
}

/**
 * Move the scroller that holds `el` just far enough to show it, and nothing
 * else: NOT `scrollIntoView`, which moves every scrollable ancestor, the page
 * beside the panel included. At once where the person asks for less motion.
 */
function bringIntoView(el: HTMLElement): void {
  const scroller = scrollerOf(el);
  if (!scroller) return;
  const box = el.getBoundingClientRect();
  const view = scroller.getBoundingClientRect();
  // ABOVE THE VIEW its top comes to the top; BELOW it its bottom comes to the
  // bottom, unless that would put its top above the view.
  const by =
    box.top < view.top
      ? box.top - view.top
      : box.bottom > view.bottom
        ? Math.min(box.bottom - view.bottom, box.top - view.top)
        : 0;
  if (by === 0) return;
  const still = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
  scroller.scrollTo({ top: scroller.scrollTop + by, behavior: still ? "auto" : "smooth" });
}

/**
 * When a watched step is looked at again after `err` refused a look
 * ([useWatch]), its check or its read of the plan alike: in the wait the
 * engine named, which takes the place of the schedule's next look, sooner or
 * later, read as every wait is (`protocol/retry.ts`): a 429's, thirty
 * seconds at most, and a 503's hint. 0, the schedule's own next look, for a
 * failure nobody answered or a server's error (the card's own read a run's
 * end waits on has a backoff for one, [lostWait]); null for a refusal no
 * wait changes: a 503 naming none, a node no wait repairs, or a refusal of
 * the look itself, which no look on a timer may repeat.
 */
function lookAgainIn(err: unknown): number | null {
  if (!(err instanceof RestError)) return 0;
  if (err.status === 429) return throttledWaitMs(err.retryAfterSeconds) ?? 0;
  if (err.retryHint !== null) return retryAfterMs(err.retryHint);
  return err.unanswered || err.status < 400 || err.status >= 500 ? 0 : null;
}

/**
 * How long the card waits to read the plan again after its own read for a
 * run's end failed with nobody's refusal ([relost]), the `n`th of those in a
 * row (0 the run's read, or one made at the wait the engine named or after a
 * press, and one more for each read again on this backoff): five seconds, the
 * engine's own wait when it can say no better ([UNAVAILABLE_RETRY_MS]),
 * doubling to thirty, this dashboard's ceiling on waiting for an engine to
 * come back ([RETRY_AFTER_MAX_MS]).
 */
function lostWait(n: number): number {
  return Math.min(UNAVAILABLE_RETRY_MS * 2 ** n, RETRY_AFTER_MAX_MS);
}

/**
 * Weigh `err`, the engine's refusal of a read of `plan` sent `at`, for the
 * watch that reads `step` in place, whatever sent the read (a look, Check
 * now, the card's own read), by when it was sent ([readRefused]): one no wait
 * changes holds the watch, and a wait named times its next look
 * ([readWaitFrom]); a failure nobody answered, or a server's error, changes
 * nothing ([lookAgainIn]). Answers whether a wait it named counts.
 */
function weighRead(plan: string, step: string, at: number, err: unknown): boolean {
  const wait = lookAgainIn(err);
  if (wait === 0) return false;
  const refusal = wait === null ? { said: refusalText(err) } : { due: Date.now() + wait };
  return readRefused(plan, step, at, refusal) && wait !== null;
}

/**
 * What a look of a watch answers ([useWatch]): when to look next (`next`: a
 * wait, 0 for the schedule's own next look, or `end`), and where it read the
 * plan, the place in the send order that read took (`read`, [nextSend]).
 */
interface Looked {
  next: number | "end";
  read?: number;
}

/** What makes a watch look other than on its schedule ([useWatch]). */
interface Watcher {
  /** The person's Check now: the watch again from a first look made now, a hold stopping none. */
  lookNow: () => void;
  /** The engine named a wait for a read of what it reads ([readWaitFrom]). */
  waitNamed: () => void;
}

/**
 * Look at a watched step on its schedule ([watchDelay]): at once, then
 * backing off, a look's own wait taking the place of the next where it names
 * one (the engine's), as a wait named for a read of the plan sent with the
 * round's last read or since does, back before a look or after
 * ([readWaitFrom]), and no more once a look answers `end`. PAUSED while the
 * panel is closed or the tab hidden, going on after a pause from its next
 * look (which a watch a refused check ended answers `end` again, checking
 * nothing), or as a look still out comes back, never with a second; started
 * again from the first look as it starts (the step changing, to another or
 * to none and back) and at the person's Check now, told it is theirs
 * (`pressed`), an earlier round's look counting for nothing; none for no watch.
 */
function useWatch(
  watch: { plan: string; step: string } | null,
  open: boolean,
  look: (step: string, pressed: boolean) => Promise<Looked>,
): Watcher {
  const looks = useRef(0);
  // WHERE THE ROUND'S LAST READ OF THE PLAN WENT in the send order, 0 before one.
  const read = useRef(0);
  const lookRef = useRef(look);
  lookRef.current = look;
  const [round, setRound] = useState(0);
  const pressed = useRef(false);
  const [visible, setVisible] = useState(() => document.visibilityState !== "hidden");
  useEffect(() => {
    const seen = () => setVisible(document.visibilityState !== "hidden");
    document.addEventListener("visibilitychange", seen);
    return () => document.removeEventListener("visibilitychange", seen);
  }, []);
  // EACH START OF THE WATCH IS A ROUND OF ITS OWN, as each Check now is: the
  // watched step changing, to another or to none and back, starts one, and a
  // pause, which changes neither the step nor Check now, keeps it.
  const watched = watch ? `${watch.plan}\u0000${watch.step}\u0000${round}` : null;
  const start = useRef({ watched, n: 0 });
  if (start.current.watched !== watched) start.current = { watched, n: start.current.n + 1 };
  const key = watched === null ? null : `${watched}\u0000${start.current.n}`;
  const at = useRef(key);
  if (at.current !== key) {
    at.current = key;
    looks.current = 0;
    read.current = 0;
  }
  const retime = useRef<(() => void) | null>(null);
  // THE LOOK OUT, by its round's key, and the schedule it comes back to.
  const out = useRef<string | null>(null);
  const back = useRef<((looked: Looked) => void) | null>(null);
  useEffect(() => {
    if (watch === null || !open || !visible) return;
    let ended = false;
    let timer: number | undefined;
    /** The wait the engine named for a read sent with the round's last read or since, from now. */
    const named = (): number | undefined => {
      const due = readWaitFrom(watch.plan, watch.step, read.current);
      return due === undefined ? undefined : Math.max(0, due - Date.now());
    };
    const next = (wait: number | undefined) => {
      timer = window.setTimeout(
        () => {
          const now = pressed.current;
          pressed.current = false;
          out.current = key;
          void lookRef.current(watch.step, now).then((looked) => {
            if (out.current === key) out.current = null;
            if (at.current !== key) return;
            looks.current++;
            if (looked.read !== undefined) read.current = looked.read;
            back.current?.(looked);
          });
        },
        wait ?? watchDelay(looks.current),
      );
    };
    back.current = (looked) => {
      if (looked.next === "end") ended = true;
      else next(named() ?? (looked.next > 0 ? looked.next : undefined));
    };
    // A LOOK OUT IS TIMED AS IT COMES BACK, by the newest word whatever came
    // back first, one sent before a pause included, and an ended watch stays
    // so. A round starts at once; a pause goes on from the next look as the
    // newest word times it, or from the look still out as it comes back.
    retime.current = () => {
      const wait = out.current === key || ended ? undefined : named();
      if (wait === undefined) return;
      window.clearTimeout(timer);
      next(wait);
    };
    if (out.current !== key) next(looks.current === 0 ? undefined : named());
    return () => {
      back.current = null;
      retime.current = null;
      window.clearTimeout(timer);
    };
    // The key names the watch; `watch` is this render's spelling of it.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, open, visible]);
  const lookNow = useCallback(() => {
    pressed.current = true;
    setRound((n) => n + 1);
  }, []);
  const waitNamed = useCallback(() => retime.current?.(), []);
  return { lookNow, waitNamed };
}

/** What a step's controls do. */
interface StepActs {
  do: () => void;
  show: () => void;
  open: (link: Link) => void;
  check: () => void;
  /**
   * Read a step Crewlet reads in place again, its agent's identity at the
   * vendor included: its watch's first look, made now.
   */
  reread: () => void;
  /** Start a watch a refusal stopped again from its first look, made now. */
  watch: () => void;
  skip: () => void;
  prepare: () => void;
  approve: (proposal: AssistantProposalCard) => void;
  /** Make a done step current again; absent on a stopped plan. */
  reopen?: () => void;
}

/** What the plan runner shows on the step it works ([runnerAct]). */
interface StepRunner {
  act: RunnerAct;
  /** What it does on the step now ("Saving the key to ..."). */
  busy: string | undefined;
  /** A check of the step is out, its own or the person's, which takes no second. */
  checking: boolean;
  /** Its checks of a key it saved have backed off to a minute: the identity's Open is offered. */
  wayOut: boolean;
  /**
   * What did not finish on the step, in the words that say why: the act it
   * has now, the check that ended its watch, its agent's re-read at the
   * vendor, its watch's reads held, the read its ended run waits on.
   */
  failed: string | undefined;
  /** The act the step has now was refused ([failedOf]), so its press is Try again. */
  refused: boolean;
  /** The engine refused a check of its watch, which ended it ([stoppedOf]) until its Check now. */
  watchEnded: boolean;
  /** Its watch reads the plan in place ([readsInPlace]), and Check now is that watch's look. */
  reads: boolean;
  /** Those reads wait on the engine, which refused one with no wait ([readRefused]). */
  readHeld: boolean;
  /** The step waits for the person's press on it (a revision or Ask Crewlet's reopen). */
  held: boolean;
  /** Why a revision after the person's choice holds it ([changedAfter]), undefined otherwise. */
  changed: string | undefined;
  /**
   * The person's press that picks the step up (Continue, Try again), where
   * one is needed: `press` null while it is out, drawn waiting ([noteOut]).
   */
  resume: { label: string; press: (() => void) | null } | undefined;
  /** Another tab or window of the person's took the step's act. */
  elsewhere: boolean;
}

function ActionRow({ children }: { children: ReactNode }) {
  return <span className="plan-card-actions">{children}</span>;
}

/**
 * A step's own content. The step under way's (`data-step-task`) is where focus
 * lands once a control in the card that held it goes ([Plan]'s `focused`).
 */
function Task({ current, children }: { current: boolean; children: ReactNode }) {
  return current ? (
    <span className="plan-card-task" data-step-task="" tabIndex={-1}>
      {children}
    </span>
  ) : (
    <span className="plan-card-task">{children}</span>
  );
}

/** A step's actions before the person chose how to work the plan: none. */
function NoActions(_: { children: ReactNode }) {
  return null;
}

function Caption({ children, tone }: { children: ReactNode; tone?: "secondary" | "tertiary" }) {
  return (
    <Text variant="caption" tone={tone} as="span">
      {children}
    </Text>
  );
}

/** The states a step not done holds only by what the plan recorded of it. */
const RECORDED: ReadonlySet<AssistantPlanStepState> = new Set(["failed", "checking", "not_needed"]);

/**
 * Whether any step after `id` holds what the plan recorded, which reopening
 * `id` clears: a done step the engine marks reopenable, or one not done that a
 * check, a browser run's end or a preview put where it stands. A done step
 * Crewlet reads from what is set up now stays done, and counts for nothing.
 */
function laterRecorded(plan: AssistantPlanCard, id: string): boolean {
  const at = plan.steps.findIndex((s) => s.id === id);
  return plan.steps
    .slice(at + 1)
    .some((s) =>
      s.state === "done"
        ? s.reopenable
        : RECORDED.has(s.state) || s.check !== undefined || s.run !== undefined,
    );
}

/** One step's own content: what to do there, and its controls. */
function StepBody({
  step,
  state,
  busy,
  starting,
  skipping,
  doingAgain,
  goal,
  current,
  tainted,
  changed,
  proposal,
  run,
  inert,
  mode,
  runner,
  watchSaid,
  watchEnded,
  elsewhere,
  act,
}: {
  step: AssistantPlanStep;
  state: AssistantPlanStepState;
  /** The step's check is running now, at the person's press. */
  busy: boolean;
  /**
   * An act on the step is not yet under way, whoever began it: its own
   * Prepare or Do it is drawn waiting and takes no press ([noteOut]).
   */
  starting: boolean;
  /** The person's Skip of the step is out, drawn waiting ([noteMove]). */
  skipping: boolean;
  /** The person's Do it again on the step is out, drawn waiting ([noteMove]). */
  doingAgain: boolean;
  /** A goal plan's step, rather than a setup's. */
  goal: boolean;
  /** The step under way. */
  current: boolean;
  /** Written after reading outside text: the plan's caution covers it. */
  tainted: boolean;
  /** Why a revision after the person's choice holds the step for their press. */
  changed: string | undefined;
  /** The thread's card for the step's prepared change. */
  proposal: AssistantProposalCard | undefined;
  /** The step's browser run, drawn in the step. */
  run: ReactNode;
  /** Why the step's buttons wait (its browser run is live), or undefined. */
  inert: string | undefined;
  /** How the person works the plan; null before they choose, when no step offers a button. */
  mode: AssistantPlanMode | null;
  /** What the plan runner does on this step, where it works it. */
  runner: StepRunner | undefined;
  /**
   * Why a look of this step's watch did not finish: a check refused, which
   * ended the watch, its agent's re-read at the vendor, its reads held; or
   * why the read its ended run waits on did not.
   */
  watchSaid: string | undefined;
  /** Its watch by its check ended at a refusal ([noteStopped]): Check now looks again. */
  watchEnded: boolean;
  /**
   * A change another tab or window of the person's took: the Continue that
   * starts it here, `press` null while it is out, drawn waiting ([noteOut]).
   */
  elsewhere: { press: (() => void) | null } | undefined;
  act: StepActs;
}): ReactNode {
  // EACH MODE DRAWS ITS OWN ACTIONS, and none before the person chooses.
  const Actions = mode === null ? NoActions : ActionRow;
  // A STEP THE PLAN'S CAUTION COVERS is marked by a quiet tag, beside any hold
  // line: a hold's reason may be the model's words, the tag never is.
  const written = tainted && (
    <span className="plan-card-tainted">
      <Tag appearance="quiet">{TAINTED_STEP}</Tag>
    </span>
  );
  if (state === "done" || state === "skipped" || state === "not_needed") {
    const said = step.check?.said && <Caption tone="secondary">{step.check.said}</Caption>;
    const line = ranLine(step.run);
    const ran = line && <Caption tone="secondary">{line}</Caption>;
    // A DONE STEP CAN BE DONE AGAIN, one found already so too: it is made
    // current, and nothing it did at the vendor or in Crewlet is undone.
    const again = step.state === "done" && step.reopenable && act.reopen && (
      <Actions>
        <Button size="small" variant="ghost" loading={doingAgain} onClick={act.reopen}>
          {ASSISTANT_PLAN_LABEL_REOPEN}
        </Button>
      </Actions>
    );
    return written || said || ran || run || again ? (
      <Task current={current}>
        {written}
        {ran}
        {said}
        {run}
        {again}
      </Task>
    ) : null;
  }
  // THE RUNNER'S STEP: what it does, why it stopped, and the one press that
  // picks it up; a watched step waits quietly, with only a quiet Check now.
  if (runner) {
    return <RunnerStep step={step} written={written} run={run} runner={runner} acts={act} />;
  }
  const held = changed && <Caption tone="secondary">{changed}</Caption>;
  const active = state !== "waiting";
  const text = <StepWords step={step} />;
  const verify = step.verify && (
    <Caption tone="secondary">How it is checked: {step.verify}</Caption>
  );
  const open = (link: Link | undefined) =>
    link && (
      <Button size="small" variant="secondary" wrap onClick={() => act.open(link)}>
        {ASSISTANT_PLAN_LABEL_OPEN} {link.label}
      </Button>
    );
  // CHECKED BEFORE: the engine's state, which the drawer's own checking hides.
  const checked = step.state === "failed" || step.state === "checking";
  // SEEN, NEVER SAID: a step Crewlet checks or reads offers at most a quiet
  // Check now; "I've done it" is only a step done by hand that nothing
  // Crewlet runs can see (ADR-0186).
  const seen = seenByCrewlet(step);
  const check = (
    <Button
      size="small"
      variant={seen && step.kind !== "check" ? "ghost" : "secondary"}
      loading={busy}
      disabledReason={inert}
      onClick={step.watch === "read" ? act.reread : watchEnded ? act.watch : act.check}
    >
      {checked
        ? `${ASSISTANT_PLAN_LABEL_CHECK} again`
        : step.kind === "check"
          ? ASSISTANT_PLAN_LABEL_CHECK
          : seen
            ? CHECK_NOW
            : ASSISTANT_PLAN_LABEL_DONE}
    </Button>
  );
  // DONE IN THE BROWSER, NOT CONFIRMED: Crewlet's check confirms it, on its own.
  const unconfirmed = ranItsStep(step.run) && (
    <Caption tone="secondary">{unconfirmedLine(step.run!)}</Caption>
  );
  const skip = state === "optional" && (
    <Button
      size="small"
      variant="ghost"
      loading={skipping}
      disabledReason={inert}
      onClick={act.skip}
    >
      Skip
    </Button>
  );
  const failed = state === "failed" && step.check?.said && (
    <Callout variant="danger" title="Not yet">
      {step.check.said}
    </Callout>
  );
  // STILL IN PROGRESS AT THE VENDOR: neither done nor failed, said quietly.
  const pending = step.check?.outcome === "pending" && step.check.said && (
    <Caption tone="secondary">{step.check.said}</Caption>
  );
  // WALKED THROUGH, A STEP CREWLET CHECKS OR READS ON ITS OWN says why a look
  // of it did not finish, as the runner's does: a check refused, which ends
  // the checking, its agent's re-read at the vendor, or its reads held, and
  // why the read its ended run waits on did not. Its own Check now looks again.
  const watchedSaid = watchSaid && (
    <Callout variant="warning" title="Not done" live="polite">
      {watchSaid}
    </Callout>
  );
  switch (step.kind) {
    case "change": {
      // TAKEN IN ANOTHER TAB OR WINDOW, the step says so, and Continue starts
      // it here in place of its own Prepare or Do it, as on a runner's step,
      // drawn waiting, with nothing said of the other tab, while it is out.
      const taken = elsewhere?.press && (
        <Caption tone="secondary">{takenElsewhere(ASSISTANT_PLAN_LABEL_CONTINUE)}</Caption>
      );
      const here = elsewhere && (
        <Button
          size="small"
          variant="primary"
          loading={elsewhere.press === null}
          onClick={elsewhere.press ?? undefined}
        >
          {ASSISTANT_PLAN_LABEL_CONTINUE}
        </Button>
      );
      // A SETUP FORM'S OWN STEP is filled on the form; any other change (an
      // agent's goal on a setup plan) is prepared and approved as a goal's.
      if (!goal && step.field) {
        return (
          <Task current={current}>
            {text}
            {taken}
            {active && (
              <Actions>
                {here || (
                  <Button
                    size="small"
                    variant="primary"
                    loading={state === "in_progress" || starting}
                    onClick={act.do}
                  >
                    {ASSISTANT_PLAN_LABEL_DO_IT}
                  </Button>
                )}
                {skip}
              </Actions>
            )}
          </Task>
        );
      }
      const change = step.change;
      const prepared = change?.proposal_state;
      const decide =
        prepared === undefined || PREPARE_AGAIN.has(prepared) ? (
          here || (
            <Button size="small" variant="primary" loading={starting} onClick={act.prepare}>
              {ASSISTANT_PLAN_LABEL_PREPARE}
            </Button>
          )
        ) : prepared === "proposed" || APPLYING.has(prepared) ? (
          <Button
            size="small"
            variant="primary"
            loading={state === "in_progress" || APPLYING.has(prepared)}
            disabledReason={proposal ? undefined : "Its change is not in this conversation"}
            onClick={() => proposal && act.approve(proposal)}
          >
            {ASSISTANT_PLAN_LABEL_APPROVE}
          </Button>
        ) : null;
      return (
        <Task current={current}>
          {written}
          {held}
          {change?.summary && <Caption>{change.summary}</Caption>}
          {taken}
          {active && (
            <Actions>
              {decide}
              {open(change?.screen)}
              {skip}
            </Actions>
          )}
        </Task>
      );
    }
    case "hand_off":
      return (
        <Task current={current}>
          <Caption>
            {step.text || `Paste ${step.label ?? step.title} on the form and save it there.`} Ask
            Crewlet never sees the value.
          </Caption>
          {failed}
          {active && (
            <Actions>
              <Button size="small" variant="primary" onClick={act.show}>
                {ASSISTANT_PLAN_LABEL_SHOW_FIELD}
              </Button>
              {check}
              {skip}
            </Actions>
          )}
        </Task>
      );
    case "outside":
      return (
        <Task current={current}>
          {written}
          {step.outside && <OutsideCard card={step.outside} link={mode !== null} />}
          {text}
          {mode !== null && step.copy && step.copy.length > 0 && (
            <span className="plan-card-copy">
              {step.copy.map((c) => (
                <span key={c.label} className="plan-card-copy-row">
                  <span className="plan-card-copy-head">
                    <Caption tone="secondary">{c.label}</Caption>
                    {c.origin === "assistant" && (
                      <Caption tone="tertiary">Written by Ask Crewlet</Caption>
                    )}
                  </span>
                  <Copyable value={c.value} variant="block" copiedMessage={`${c.label} copied`} />
                </span>
              ))}
            </span>
          )}
          {verify}
          {unconfirmed}
          {failed}
          {pending}
          {watchedSaid}
          {run}
          {active && (
            <Actions>
              {/* CREWLET'S OWN PAGE, where the vendor's is none or not enough: it shows the step's links. */}
              {open(step.open)}
              {check}
              {skip}
            </Actions>
          )}
        </Task>
      );
    case "check":
      return (
        <Task current={current}>
          {written}
          {text}
          {state !== "failed" && step.check?.said && (
            <Caption tone="secondary">{step.check.said}</Caption>
          )}
          {failed}
          {active && <Actions>{check}</Actions>}
        </Task>
      );
    case "wait":
      return written || text || verify || failed ? (
        <Task current={current}>
          {written}
          {text}
          {verify}
          {failed}
        </Task>
      ) : null;
    default:
      return (
        <Task current={current}>
          {written}
          {text}
          {verify}
          {failed}
          {pending}
          {active && (
            <Actions>
              {open(step.open)}
              {step.kind === "crewlet" && check}
              {skip}
            </Actions>
          )}
        </Task>
      );
  }
}

/**
 * The step the plan runner works: its own words, the run drawn in it, what
 * the runner does now or why it stopped, and the one press that picks it up.
 * A watched step says it waits, quietly, with only a quiet Check now; a step
 * in Crewlet that needs choices says Ask Crewlet prepares it; a step that
 * waits on the person, or one the runner cannot do, says why, with one quiet
 * way out, never the person's own buttons. A step whose reads the engine
 * holds says why and never that it checks, with a quiet Check now.
 */
function RunnerStep({
  step,
  written,
  run,
  runner,
  acts,
}: {
  step: AssistantPlanStep;
  written: ReactNode;
  run: ReactNode;
  runner: StepRunner;
  acts: StepActs;
}) {
  const { act } = runner;
  const open = acts.open;
  const said = step.check?.said && <Caption tone="secondary">{step.check.said}</Caption>;
  // A STEP ASKED ABOUT is still watched, and says so.
  const askedBy = act.kind === "ask" ? act.by : undefined;
  const watched = act.kind === "watch" || act.kind === "confirm" || askedBy !== undefined;
  // A WATCH BY ITS CHECK is one a refusal stops, saying why on the step until
  // its Check now looks again. One reading the plan in place goes on past a
  // refusal it says, but is held while the engine refuses its read with no
  // wait, saying why, until a read sent since is answered; its Check now is
  // a look that reads, whatever the step's kind ([StepRunner.reads]).
  const byCheck = (act.kind === "watch" && act.by === "check") || askedBy === "check";
  const held = runner.readHeld;
  const stopped = byCheck ? runner.watchEnded : held;
  // CONTINUE IS THE PERSON'S SAY on a held step; TRY AGAIN, after a refusal,
  // is a quiet way out.
  const resume = runner.resume && (
    <ActionRow>
      <Button
        size="small"
        variant={runner.resume.label === ASSISTANT_PLAN_LABEL_CONTINUE ? "primary" : "secondary"}
        loading={runner.resume.press === null}
        onClick={runner.resume.press ?? undefined}
      >
        {runner.resume.label}
      </Button>
    </ActionRow>
  );
  const link = step.open;
  // THE ONE QUIET WAY OUT where the runner can do no more: the identity's Open.
  const quietOpen = link && (
    <ActionRow>
      <Button size="small" variant="ghost" wrap onClick={() => open(link)}>
        {ASSISTANT_PLAN_LABEL_OPEN} {link.label}
      </Button>
    </ActionRow>
  );
  return (
    // ONLY THE STEP UNDER WAY is the runner's.
    <Task current>
      {written}
      {act.kind === "browser" && step.outside && <OutsideCard card={step.outside} link={false} />}
      <StepWords step={step} />
      {runner.held && runner.changed && <Caption tone="secondary">{runner.changed}</Caption>}
      {act.kind === "save_key" && (
        <Caption tone="secondary">
          {runner.held && runner.changed
            ? `The key is saved to ${act.identity.agent} only when you press ${ASSISTANT_PLAN_LABEL_CONTINUE}.`
            : runner.held
              ? `This step changed or was reopened after you chose, so press ${ASSISTANT_PLAN_LABEL_CONTINUE} to save the key to ${act.identity.agent}.`
              : `The key the browser step downloaded is saved to ${act.identity.agent} as its ${act.identity.lane_name} identity.`}
        </Caption>
      )}
      {act.kind === "key_wait" && !runner.busy && (
        <Caption tone="secondary">
          {!act.saved ? LOOKING : held ? keyKept(act.identity) : keySaved(act.identity)}
        </Caption>
      )}
      {act.kind === "key_missing" && <Caption tone="secondary">{KEY_MISSING}</Caption>}
      {act.kind === "key_missing" && quietOpen}
      {watched && ranItsStep(step.run) && (
        <Caption tone="secondary">{unconfirmedLine(step.run!)}</Caption>
      )}
      {/* A WATCH A REFUSAL STOPPED says why below, never that it checks again;
          a step whose question was refused never says Ask Crewlet asks it. */}
      {watched && !stopped && (
        <Caption tone="secondary">
          {runner.checking
            ? CHECKING
            : askedBy !== undefined && !runner.refused
              ? ASKED_HOW
              : WATCHING}
        </Caption>
      )}
      {watched && said}
      {act.kind === "ask" && askedBy === undefined && !runner.busy && !runner.failed && (
        <Caption tone="secondary">{ASKING}</Caption>
      )}
      {act.kind === "wait" && <Caption tone="secondary">{act.why}</Caption>}
      {/* AT MOST ONE QUIET WAY OUT: Check now on a watched step, a waiting
          step's own (its page, its field, or the word of a step done by hand);
          a step whose reads are held adds Check now before its own, the one
          press that reads it again. */}
      {(watched || held) && (
        <ActionRow>
          <Button
            size="small"
            variant="ghost"
            loading={runner.checking}
            onClick={runner.reads ? acts.reread : stopped ? acts.watch : acts.check}
          >
            {CHECK_NOW}
          </Button>
        </ActionRow>
      )}
      {act.kind === "key_wait" && act.saved && runner.wayOut && quietOpen}
      {act.kind === "wait" && act.way === "open" && quietOpen}
      {act.kind === "wait" && act.way === "show_field" && (
        <ActionRow>
          <Button size="small" variant="ghost" onClick={acts.show}>
            {ASSISTANT_PLAN_LABEL_SHOW_FIELD}
          </Button>
        </ActionRow>
      )}
      {act.kind === "wait" && act.way === "done" && (
        <ActionRow>
          <Button size="small" variant="ghost" loading={runner.checking} onClick={acts.check}>
            {ASSISTANT_PLAN_LABEL_DONE}
          </Button>
        </ActionRow>
      )}
      {runner.busy && <Caption tone="secondary">{runner.busy}</Caption>}
      {/* TAKEN IN ANOTHER TAB OR WINDOW, it names the press below, whichever it is. */}
      {runner.elsewhere && runner.resume?.press && !runner.refused && (
        <Caption tone="secondary">{takenElsewhere(runner.resume.label)}</Caption>
      )}
      {runner.failed && (
        <Callout variant="warning" title="Not done" live="polite">
          {runner.failed}
        </Callout>
      )}
      {run}
      {resume}
    </Task>
  );
}
