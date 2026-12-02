/**
 * A plan, as Ask Crewlet answers "help me finish the Google Play setup" or a
 * goal it composed: the engine's steps and where each stands, redrawn from the
 * plan route. A setup's setting is filled on its page and asked as one
 * approval, a key is pointed at for the person to paste, a goal's change is
 * prepared then approved from its step with its screen open, and a step at the
 * vendor shows its page, the values to copy and how it is checked. Nothing
 * here decides a step: the drawer only asks, and draws what the engine answers.
 *
 * IN THE DESKTOP APP, a step at the vendor is also offered in the app's own
 * browser (ADR-0186): the click asks the app to start the step's scope on the
 * sites the engine named, then asks Ask Crewlet to work that step under it.
 * The run is drawn inside the step, from the turn the engine bound to it, and
 * a file it downloads is held for the step whose page takes it.
 *
 * ONE NEXT ACTION: only the current step shows its body and buttons; the
 * others fold to their title and state, and a plan a newer one replaced folds
 * to a line (`blocks.tsx`).
 */

import {
  useCallback,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import {
  Button,
  Callout,
  Card,
  ChoiceList,
  Clamp,
  Copyable,
  Stepper,
  Text,
  useMediaMatch,
  type ChoiceListOption,
  type StepperPlanMark,
  type StepperPlanState,
} from "@crewlethq/ui";
import {
  ASSISTANT_BROWSER_MAX_SITES,
  ASSISTANT_PLAN_LABEL_APPROVE,
  ASSISTANT_PLAN_LABEL_AUTO,
  ASSISTANT_PLAN_LABEL_BROWSER,
  ASSISTANT_PLAN_LABEL_CHECK,
  ASSISTANT_PLAN_LABEL_COPY_FILE,
  ASSISTANT_PLAN_LABEL_DO_IT,
  ASSISTANT_PLAN_LABEL_DONE,
  ASSISTANT_PLAN_LABEL_GUIDE,
  ASSISTANT_PLAN_LABEL_OPEN,
  ASSISTANT_PLAN_LABEL_PREPARE,
  ASSISTANT_PLAN_LABEL_REOPEN,
  ASSISTANT_PLAN_LABEL_SHOW_FIELD,
  type AssistantPlanBrowserIdentity,
  type AssistantPlanCard,
  type AssistantPlanMode,
  type AssistantPlanRun,
  type AssistantPlanRunOutcome,
  type AssistantPlanStep,
  type AssistantPlanStepState,
  type AssistantProposalCard,
} from "~/contract/assistant.ts";
import { PHONE_QUERY } from "~/app/layout.ts";
import { ConfirmModal } from "~/components/Modal.tsx";
import { newActOpID } from "~/protocol/act.ts";
import { call, versioned } from "~/protocol/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { on as onBus } from "../bus.ts";
import { useAssistantControl } from "../control.ts";
import { draftPaths, fillDraft } from "../context.ts";
import { clearSpotlight, spotlight } from "../spotlight.ts";
import { setupPath } from "~/lib/setupPath.ts";
import { hasDesktop, invokeDesktop, isDesktopError } from "~/lib/desktop/desktop.ts";
import {
  armFile,
  copyToDownloads,
  identitySlot,
  letGoPlan,
  onHandedFile,
  waitingFile,
  type HandedFile,
} from "~/lib/desktop/handoff.ts";
import { fmtClock } from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import { holdScope, type StepUpload } from "~/lib/desktop/scopes.ts";
import type { CardHandlers } from "./blocks.tsx";
import { openInApp, type InAppTarget } from "./openInApp.ts";
import { OutsideCard } from "./outside.tsx";
import { SaveKey } from "./saveKey.tsx";
import { onTurnDone, onWritten } from "./session.ts";
import { isOpen, type TurnView } from "./turn.ts";
import { writtenAfterOf } from "./taint.ts";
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

/** A change step's proposal states that went nowhere, so the step is prepared again. */
const PREPARE_AGAIN: ReadonlySet<string> = new Set([
  "declined",
  "expired",
  "stale",
  "failed",
  "unknown",
]);

/** The proposal states whose approval is on its way. */
const APPLYING: ReadonlySet<string> = new Set(["approved", "executing", "applying"]);

/** What the person is doing to one step, before the engine answers. */
type Local = { step: string; state: "in_progress" | "checking" } | null;

/** The plan's moves, as the drawer sends them. */
type Move = "check" | "skip" | "stop" | "reopen";

const MOVE_ROUTE = {
  check: "POST /assistant/cards/{id}/plan/check",
  skip: "POST /assistant/cards/{id}/plan/skip",
  stop: "POST /assistant/cards/{id}/plan/stop",
  reopen: "POST /assistant/cards/{id}/plan/reopen",
} as const;

/** How tall a plan stands before it folds behind Show more: about ten compact rows. */
const PLAN_FOLD = "26rem";

/** The two ways to work a plan the desktop browser can do, the first recommended there. */
const MODE_OPTIONS: readonly ChoiceListOption[] = [
  {
    value: "auto",
    label: ASSISTANT_PLAN_LABEL_AUTO,
    detail: "Crewlet works each step in your browser or in Crewlet. You approve and sign in.",
    tag: "Recommended",
  },
  {
    value: "guide",
    label: ASSISTANT_PLAN_LABEL_GUIDE,
    detail: "Step-by-step instructions and links. You do each step.",
  },
];

type Link = NonNullable<AssistantPlanStep["open"]>;

const NO_PROPOSALS: ReadonlyMap<string, AssistantProposalCard> = new Map();
const NO_RUNS: ReadonlyMap<string, TurnView> = new Map();

/** A plan step's key among a thread's browser runs. */
export const runKey = (plan: string, step: string): string => `${plan}\u0000${step}`;

/** The outcome of a browser run that did its step, as the engine records it. */
export const RAN: AssistantPlanRunOutcome = "done";

/** What a step's buttons say while its browser run is live. */
const RUNNING = "Working in your browser";

/** The finished states whose body folds behind the step's title. */
const FINISHED: ReadonlySet<AssistantPlanStepState> = new Set(["done", "not_needed", "skipped"]);

/**
 * Where step `into` takes a file a browser step downloads: the slot the file is
 * held in and the page that takes it, from the engine's own binding (the setup
 * field it names, or the agent its identity sheet's link names). Null for a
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
  const identity = from.browser.identity;
  const field =
    from.browser.field ?? (identity ? identitySlot(identity.seat, identity.lane) : undefined);
  const kind = setup ?? from.outside?.integration;
  return field && kind
    ? { kind, field, path: target.path, query: target.query, plan: plan.plan_id, step: into.id }
    : null;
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

/** What the latest revision did to a step, as the kit's mark. */
function markOf(plan: AssistantPlanCard, id: string): StepperPlanMark | undefined {
  if (plan.revised?.added?.includes(id)) return "new";
  if (plan.revised?.edited?.includes(id)) return "edited";
  return undefined;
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
  /** Draws a step's browser run inside the step, with how the engine recorded its end. */
  drawRun?: (turn: TurnView, run: AssistantPlanRun | undefined) => ReactNode;
}) {
  const [plan, setPlan] = useState(card);
  const [local, setLocal] = useState<Local>(null);
  const [refused, setRefused] = useState("");
  // A DONE STEP ASKED AGAIN WHILE LATER STEPS HOLD WHAT THEY RECORDED, which
  // doing it again clears: the person confirms first.
  const [reopening, setReopening] = useState<AssistantPlanStep | null>(null);
  // Guide me asked for while a run of the plan goes on, waiting on the person's say.
  const [leaving, setLeaving] = useState(false);
  // The mode choice being sent, and the one made meanwhile, sent once it is answered.
  const sending = useRef(false);
  const queued = useRef<AssistantPlanMode | null>(null);
  const phone = useMediaMatch(PHONE_QUERY);
  const control = useAssistantControl();
  // READ LIVE in a timer: the click's closure holds the panel as it was then.
  const panelOpen = useRef(control.open);
  panelOpen.current = control.open;
  const alive = useRef(true);
  // A PRESS IN THIS CARD that may make a check step current, which the
  // automatic check below answers once.
  const pressed = useRef(false);
  // The card's first read of the plan, and whether the plan drawn now is it:
  // what it shows is where the plan stood, never a change this card saw.
  const readOnce = useRef(false);
  const baseline = useRef(false);
  const drawn = useRef(plan);
  drawn.current = plan;
  // The integration a setup plan sets up; null for a goal plan.
  const setup = plan.source === "setup" ? (plan.kind ?? "") : null;

  // A STEP IN THE DESKTOP BROWSER, where the app offers one and the drawer can ask.
  const browsing = on.askInBrowser !== undefined && hasDesktop("browser.begin");
  const inReach = (s: AssistantPlanStep) =>
    s.browser !== undefined &&
    s.browser.sites.length > 0 &&
    s.browser.sites.length <= ASSISTANT_BROWSER_MAX_SITES;
  // THE MODE THE STEPS ARE DRAWN IN: the person's choice where the desktop
  // browser can work the plan (null until they choose, and no step offers a
  // button meanwhile), and guided everywhere else.
  const browsable = browsing && plan.steps.some(inReach);
  const mode: AssistantPlanMode | null = browsable ? (plan.mode ?? null) : "guide";
  const [choosing, setChoosing] = useState<AssistantPlanMode | null>(null);

  const reload = useCallback(async () => {
    try {
      const next = await call("GET /assistant/cards/{id}/plan", null, { id: cardId });
      if (!alive.current) return;
      baseline.current = !readOnce.current && next !== drawn.current;
      readOnce.current = true;
      setPlan(next);
    } catch {
      // THE CARD AS DRAWN stays: a plan that cannot be read now is read again
      // on the next change or focus.
    }
  }, [cardId]);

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
      off();
      offWritten();
      offDone();
      offFill();
      offHanded();
      window.removeEventListener("focus", focus);
    };
  }, [reload]);

  // A STOPPED PLAN lets go of every file held for its steps.
  useEffect(() => {
    if (plan.stopped) letGoPlan(plan.plan_id);
  }, [plan.stopped, plan.plan_id]);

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
   * A PLAN TAKEN BACK (Guide me, or stopped) ends its runs in progress: the
   * engine stopped them, and the app's page for each ends here.
   */
  function endRuns() {
    for (const run of liveRuns()) on.stopRun?.(run.id);
  }

  /**
   * GUIDE ME ASKS FIRST WHILE A RUN GOES ON: a radio moves with the arrow keys,
   * so a run is never ended by a key passing over the choice. With no run in
   * progress the switch is immediate.
   */
  function pick(next: AssistantPlanMode) {
    if (next === "guide" && mode !== "guide" && liveRuns().length > 0) setLeaving(true);
    else void choose(next);
  }

  /** Do a done step again, first asking when later steps would be cleared. */
  function again(s: AssistantPlanStep) {
    if (laterRecorded(plan, s.id)) setReopening(s);
    else void move("reopen", s.id);
  }

  async function move(m: Move, step = "") {
    if (m !== "check") pressed.current = true;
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
      if (m === "stop" || m === "reopen") endRuns();
      if (alive.current) setPlan(next);
    } catch (err) {
      // A CHECK REFUSED (its gap, say) is not one the card ran: the step keeps
      // its Check, and nothing tries again by itself.
      if (m === "check") autoChecked.current.delete(step);
      if (alive.current)
        setRefused(err instanceof RestError ? err.message : "This could not be done.");
    } finally {
      if (alive.current && m === "check") setLocal(null);
    }
  }

  /**
   * Record how the person works the plan; they may change it at any time.
   * ONE CHOICE IN FLIGHT: a choice made while one is sent waits, the latest
   * kept, and is sent once the first is answered; the list shows it chosen.
   */
  async function choose(next: AssistantPlanMode) {
    setChoosing(next);
    if (sending.current) {
      queued.current = next;
      return;
    }
    sending.current = true;
    pressed.current = true;
    setRefused("");
    try {
      const chosen = await call(
        "POST /assistant/cards/{id}/plan/mode",
        { ...versioned, step: "", mode: next },
        { id: cardId, opKey: newActOpID() },
      );
      if (next === "guide") endRuns();
      if (alive.current) setPlan(chosen);
    } catch (err) {
      if (alive.current)
        setRefused(err instanceof RestError ? err.message : "This could not be done.");
    } finally {
      sending.current = false;
      const after = queued.current;
      queued.current = null;
      if (after !== null && after !== next && alive.current) void choose(after);
      else if (alive.current) setChoosing(null);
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

  function doIt(step: AssistantPlanStep) {
    if (setup === null || !step.field || !step.value) return;
    pressed.current = true;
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
    on.ask(`Do the "${step.title}" step of the ${plan.title.replace(/^Set up /, "")} setup plan.`);
    if (phone) window.setTimeout(() => !panelOpen.current && control.toggle(), FILL_SHOWN_MS);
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

  function inBrowser(step: AssistantPlanStep) {
    const b = step.browser;
    const ask = on.askInBrowser;
    if (!b || !ask) return;
    pressed.current = true;
    setRefused("");
    // THE APP NEEDS THIS CLICK: the scope is asked for before anything is awaited.
    // THE BRIDGE TAKES A TITLE OF AT MOST 120 CHARACTERS.
    const begun = invokeDesktop("browser.begin", {
      title: step.title.slice(0, 120),
      sites: b.sites,
      url: b.url,
    });
    const into = b.upload ? plan.steps.find((s) => s.id === b.upload) : undefined;
    const upload = into ? uploadOf(plan, into, setup) : null;
    begun.then(
      ({ scopeId }) => {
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
        ask(
          { card_id: cardId, step: step.id, scope_id: scopeId },
          { plan_id: plan.plan_id, step: step.id },
        );
      },
      (err: unknown) => {
        if (!alive.current) return;
        setRefused(
          isDesktopError(err) && (err.code === "denied" || err.code === "cancelled")
            ? "You did not let Crewlet work in your browser, so nothing was started."
            : "The app could not open its browser for this step.",
        );
      },
    );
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
  const stateOf = (s: AssistantPlanStep): AssistantPlanStepState => {
    if (s.state === "done" || s.state === "not_needed") return s.state;
    if (running(s)) return "in_progress";
    if (local?.step === s.id) return local.state;
    if (APPLYING.has(proposalOf(s)?.state ?? "")) return "in_progress";
    return setup !== null && waiting?.kind === setup && waiting.field === s.field
      ? "in_progress"
      : s.state;
  };
  const required = plan.steps.filter((s) => s.state !== "optional" && s.state !== "skipped");
  const done = required.filter((s) => s.state === "done" || s.state === "not_needed").length;
  const complete = done === required.length;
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
    return run && drawRun ? drawRun(run, s.run) : undefined;
  };
  // CHECKS RUN ON THEIR OWN when Crewlet works the plan: a check step that
  // becomes current is checked once, for the press in this card that made it
  // current or a reopen this card saw. A card drawn again (the conversation
  // opened again, a reload, another tab) never checks by itself, and a failed
  // or refused check waits for the person's Check again.
  const autoChecked = useRef(new Set<string>());
  // A STEP MADE CURRENT AGAIN (Do it again here, or a turn's reopen) is
  // checked on its own again, as one a press made current: it and every step
  // after it leave the set of steps checked, and the check is armed. The card's
  // own first draw and first read are where the plan stood, never a reopen.
  const seenDone = useRef<ReadonlySet<string> | null>(null);
  useEffect(() => {
    const done = new Set(plan.steps.filter((s) => s.state === "done").map((s) => s.id));
    const before = seenDone.current;
    seenDone.current = done;
    const first = before === null || baseline.current;
    baseline.current = false;
    if (first) return;
    const at = plan.steps.findIndex((s) => before.has(s.id) && !done.has(s.id));
    if (at < 0) return;
    for (const s of plan.steps.slice(at)) autoChecked.current.delete(s.id);
    pressed.current = true;
  }, [plan]);
  const autoCheck =
    mode === "auto" && !plan.stopped && current?.kind === "check" && current.state === "next"
      ? current.id
      : null;
  useEffect(() => {
    if (autoCheck === null || !pressed.current || autoChecked.current.has(autoCheck)) return;
    pressed.current = false;
    autoChecked.current.add(autoCheck);
    void move("check", autoCheck);
    // `move` is this render's; the step id alone decides a check.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoCheck]);

  return (
    <Card as="article" padding="md" className="plan-card" aria-label={plan.title}>
      <div className="plan-card-head">
        <Text variant="heading" as="h3">
          {plan.title}
        </Text>
        <Text variant="caption" tone="secondary">
          {done} of {required.length} steps done · {plan.from}
        </Text>
      </div>
      {plan.revised && <Text as="p">Updated: {plan.revised.reason}</Text>}
      {browsable && !plan.stopped && !complete ? (
        // BUSY WHILE A CHOICE IS SENT, said on a box of its own: the kit's
        // list takes no attributes beyond its own.
        <div aria-busy={choosing !== null || undefined}>
          <ChoiceList
            label="How to work this plan"
            options={MODE_OPTIONS}
            value={choosing ?? mode}
            onChange={(value) => pick(value as AssistantPlanMode)}
          />
        </div>
      ) : null}
      <Clamp height={PLAN_FOLD}>
        <Stepper
          variant="plan"
          density="compact"
          label={plan.title}
          current={current?.id ?? null}
          collapseDone
          removed={plan.revised?.dropped?.map((d) => ({ id: d.id, label: d.title }))}
          steps={plan.steps.map((s) => ({
            id: s.id,
            label: s.title,
            state: STATE[stateOf(s)],
            mark: markOf(plan, s.id),
            description:
              s.id !== current?.id
                ? undefined
                : s.where === "Crewlet"
                  ? "In Crewlet"
                  : `Outside · ${s.where}`,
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
                busy={local?.step === s.id && local.state === "checking"}
                goal={setup === null}
                taint={plan.taint && tainted(plan, s.id) ? writtenAfterOf(plan.taint) : undefined}
                proposal={proposalOf(s)}
                run={FINISHED.has(stateOf(s)) && !runNeedsYou(runOf(s)) ? undefined : runIn(s)}
                inert={running(s) ? RUNNING : undefined}
                upload={uploadOf(plan, s, setup)}
                identity={
                  plan.steps.find((f) => f.browser?.upload === s.id)?.browser?.identity ?? null
                }
                mode={mode}
                selfChecked={autoChecked.current.has(s.id)}
                onKeySaved={() => {
                  pressed.current = true;
                  void reload();
                }}
                act={{
                  do: () => doIt(s),
                  show: () => showField(s),
                  open: (link) => {
                    offer(s);
                    void goTo(link);
                  },
                  check: () => void move("check", s.id),
                  skip: () => void move("skip", s.id),
                  prepare: () =>
                    on.ask(`Prepare the "${s.title}" step of the plan "${plan.title}".`),
                  approve: (proposal) => approve(proposal, s),
                  reopen: () => again(s),
                  ...(mode === "auto" && browsing && inReach(s)
                    ? { inBrowser: () => inBrowser(s) }
                    : {}),
                }}
              />
            ),
          }))}
        />
      </Clamp>
      {refused && (
        <Callout variant="warning" title="Not done">
          {refused}
        </Callout>
      )}
      {plan.stopped ? (
        <Callout variant="neutral" title="Plan stopped">
          Nothing more will be done. What was already saved stays saved. Ask again to pick up where
          it stands.
        </Callout>
      ) : complete ? (
        <Callout variant="success" title="Every step is done">
          {setup !== null
            ? `${plan.title.replace(/^Set up /, "")} is set up. Ask what your agents can do with it now.`
            : "Nothing is left to do for this plan."}
        </Callout>
      ) : (
        <div className="plan-card-foot">
          <Text variant="caption" tone="tertiary">
            One approval per step. Nothing runs without you.
          </Text>
          <Button size="small" variant="ghost" onClick={() => void move("stop")}>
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
          if (step) await move("reopen", step.id);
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
 * Where the file a browser step downloaded for this step is, as the desktop
 * app says it: held by the app until a time, with a copy to Downloads offered,
 * or in the person's Downloads under the name it was saved as.
 */
function HeldFileNote({ file }: { file: HandedFile }) {
  const now = useNow();
  const [copying, setCopying] = useState(false);
  const [failed, setFailed] = useState(false);
  if (file.where.at === "downloads") {
    const as = file.where.savedAs;
    return (
      <Callout variant="neutral" title="In your Downloads">
        {as && as !== file.name
          ? `${file.name} went to your Downloads as ${as}. `
          : `${file.name} went to your Downloads. `}
        Choose it from there on the page this step opens.
      </Callout>
    );
  }
  const copy = async () => {
    setCopying(true);
    setFailed(false);
    const name = await copyToDownloads(file);
    setCopying(false);
    if (name === null) setFailed(true);
  };
  return (
    <Callout
      variant="info"
      title="Downloaded in your browser"
      action={
        hasDesktop("file.export") ? (
          <Button size="small" variant="secondary" loading={copying} onClick={() => void copy()}>
            {ASSISTANT_PLAN_LABEL_COPY_FILE}
          </Button>
        ) : undefined
      }
    >
      {`${file.name} is held by the Crewlet app until ${fmtClock(
        new Date(file.where.until).toISOString(),
        now,
      )}. This step opens it on its page, where you check it and save it.`}
      {file.copiedAs ? ` A copy is in your Downloads as ${file.copiedAs}.` : null}
      {failed ? " The app could not save a copy; try again." : null}
    </Callout>
  );
}

/** What a step's controls do. */
interface StepActs {
  do: () => void;
  show: () => void;
  open: (link: Link) => void;
  check: () => void;
  skip: () => void;
  prepare: () => void;
  approve: (proposal: AssistantProposalCard) => void;
  /** Work the step in the desktop app's browser; absent outside the app. */
  inBrowser?: () => void;
  /** Make a done step current again; absent on a stopped plan. */
  reopen?: () => void;
}

function ActionRow({ children }: { children: ReactNode }) {
  return <span className="plan-card-actions">{children}</span>;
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
  goal,
  taint,
  proposal,
  run,
  inert,
  upload,
  identity,
  mode,
  selfChecked,
  onKeySaved,
  act,
}: {
  step: AssistantPlanStep;
  state: AssistantPlanStepState;
  /** The step's check is running now, at the person's press. */
  busy: boolean;
  /** A goal plan's step, rather than a setup's. */
  goal: boolean;
  /** The line a step written after reading outside text carries. */
  taint: string | undefined;
  /** The thread's card for the step's prepared change. */
  proposal: AssistantProposalCard | undefined;
  /** The step's browser run, drawn in the step. */
  run: ReactNode;
  /** Why the step's buttons wait (its browser run is live), or undefined. */
  inert: string | undefined;
  /** Where a file a browser step downloaded for this step is held, or null for none. */
  upload: { kind: string; field: string; plan: string; step: string } | null;
  /** The agent identity that file is for, where the step's page is an identity sheet. */
  identity: AssistantPlanBrowserIdentity | null;
  /** How the person works the plan; null before they chose, when no step offers a button. */
  mode: AssistantPlanMode | null;
  /** This card checked the step on its own; else its Check stays offered in every mode. */
  selfChecked: boolean;
  /** The step's own Save the key saved and checked the key. */
  onKeySaved: () => void;
  act: StepActs;
}): ReactNode {
  const held = useWaiting(upload);
  const auto = mode === "auto";
  // EACH MODE DRAWS ITS OWN ACTIONS, and none before a mode is chosen.
  const Actions = mode === null ? NoActions : ActionRow;
  const written = taint && <Caption tone="secondary">{taint}</Caption>;
  if (state === "done" || state === "skipped" || state === "not_needed") {
    const said = step.check?.said && <Caption tone="secondary">{step.check.said}</Caption>;
    const ran = step.run?.outcome === RAN && (
      <Caption tone="secondary">Done in your browser: {step.run.said}</Caption>
    );
    // A DONE STEP CAN BE DONE AGAIN: it is made current, and nothing it
    // did at the vendor or in Crewlet is undone.
    const again = state === "done" && step.reopenable && act.reopen && (
      <Actions>
        <Button size="small" variant="ghost" onClick={act.reopen}>
          {ASSISTANT_PLAN_LABEL_REOPEN}
        </Button>
      </Actions>
    );
    return written || said || ran || run || again ? (
      <span className="plan-card-task">
        {written}
        {ran}
        {said}
        {run}
        {again}
      </span>
    ) : null;
  }
  // A FILE THE BROWSER STEP DOWNLOADED: where it is, as the app says.
  const ready = held && <HeldFileNote file={held} />;
  const active = state !== "waiting";
  const text = step.text && <Caption>{step.text}</Caption>;
  const verify = step.verify && (
    <Caption tone="secondary">How it is checked: {step.verify}</Caption>
  );
  const open = (link: Link | undefined) =>
    link && (
      <Button
        size="small"
        variant={held ? "primary" : "secondary"}
        wrap
        onClick={() => act.open(link)}
      >
        {ASSISTANT_PLAN_LABEL_OPEN} {link.label}
      </Button>
    );
  // CHECKED BEFORE: the engine's state, which the drawer's own checking hides.
  const checked = step.state === "failed" || step.state === "checking";
  const check = (
    <Button
      size="small"
      variant="secondary"
      loading={busy}
      disabledReason={inert}
      onClick={act.check}
    >
      {checked
        ? `${ASSISTANT_PLAN_LABEL_CHECK} again`
        : step.kind === "check"
          ? ASSISTANT_PLAN_LABEL_CHECK
          : goal && step.check_spec
            ? `${ASSISTANT_PLAN_LABEL_DONE}, check`
            : goal
              ? ASSISTANT_PLAN_LABEL_DONE
              : step.kind === "outside"
                ? `${ASSISTANT_PLAN_LABEL_DONE}, check`
                : step.field
                  ? ASSISTANT_PLAN_LABEL_CHECK
                  : ASSISTANT_PLAN_LABEL_DONE}
    </Button>
  );
  const skip = state === "optional" && (
    <Button size="small" variant="ghost" disabledReason={inert} onClick={act.skip}>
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
  switch (step.kind) {
    case "change": {
      if (!goal) {
        return (
          <span className="plan-card-task">
            {text}
            {active && (
              <Actions>
                <Button
                  size="small"
                  variant="primary"
                  loading={state === "in_progress"}
                  onClick={act.do}
                >
                  {ASSISTANT_PLAN_LABEL_DO_IT}
                </Button>
                {skip}
              </Actions>
            )}
          </span>
        );
      }
      const change = step.change;
      const prepared = change?.proposal_state;
      const decide =
        prepared === undefined || PREPARE_AGAIN.has(prepared) ? (
          <Button size="small" variant="primary" onClick={act.prepare}>
            {ASSISTANT_PLAN_LABEL_PREPARE}
          </Button>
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
        <span className="plan-card-task">
          {written}
          {change?.summary && <Caption>{change.summary}</Caption>}
          {active && (
            <Actions>
              {decide}
              {open(change?.screen)}
              {skip}
            </Actions>
          )}
        </span>
      );
    }
    case "hand_off":
      return (
        <span className="plan-card-task">
          <Caption>
            {step.text || `Paste ${step.label ?? step.title} on the form and save it there.`} Ask
            Crewlet never sees the value.
          </Caption>
          {failed}
          {ready}
          {active && (
            <Actions>
              <Button size="small" variant="primary" onClick={act.show}>
                {ASSISTANT_PLAN_LABEL_SHOW_FIELD}
              </Button>
              {check}
              {skip}
            </Actions>
          )}
        </span>
      );
    case "outside":
      return (
        <span className="plan-card-task">
          {written}
          {step.outside && <OutsideCard card={step.outside} link={mode === "guide"} />}
          {text}
          {!auto && step.copy && step.copy.length > 0 && (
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
          {failed}
          {pending}
          {run}
          {active && (
            <Actions>
              {act.inBrowser && (
                <Button
                  size="small"
                  variant="primary"
                  disabledReason={inert}
                  loading={inert !== undefined}
                  onClick={act.inBrowser}
                >
                  {ASSISTANT_PLAN_LABEL_BROWSER}
                </Button>
              )}
              {!act.inBrowser || checked ? check : null}
              {skip}
            </Actions>
          )}
        </span>
      );
    case "check":
      return (
        <span className="plan-card-task">
          {written}
          {text}
          {state !== "failed" && step.check?.said && (
            <Caption tone="secondary">{step.check.said}</Caption>
          )}
          {failed}
          {active && (!auto || checked || !selfChecked) && <Actions>{check}</Actions>}
        </span>
      );
    case "wait":
      return written || text || verify || failed ? (
        <span className="plan-card-task">
          {written}
          {text}
          {verify}
          {failed}
        </span>
      ) : null;
    default:
      return (
        <span className="plan-card-task">
          {written}
          {text}
          {verify}
          {failed}
          {pending}
          {ready}
          {active && (
            <Actions>
              {auto && held?.where.at === "app" && identity !== null ? (
                <SaveKey file={held} identity={identity} onSaved={onKeySaved} />
              ) : (
                open(step.open)
              )}
              {step.kind === "crewlet" && check}
              {skip}
            </Actions>
          )}
        </span>
      );
  }
}
