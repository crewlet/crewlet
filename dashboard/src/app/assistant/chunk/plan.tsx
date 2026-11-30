/**
 * A setup plan, as Ask Crewlet answers "help me finish the Google Play setup":
 * the engine's steps and where each stands, redrawn from the plan route, and
 * each step taken its own way. A setting the engine knows is filled on the
 * integration's page beside the panel and asked as one approval; a key is the
 * person's to paste on the form, which Ask Crewlet only points at; a step at
 * the vendor shows its page, the values to copy and a check. Nothing here
 * decides a step: the drawer only asks, and draws what the engine answers.
 */

import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  Button,
  Callout,
  Card,
  Copyable,
  Stepper,
  Text,
  useMediaMatch,
  type StepperPlanState,
} from "@crewlethq/ui";
import type {
  AssistantPlanStep,
  AssistantPlanStepState,
  AssistantSetupPlanCard,
} from "~/contract/assistant.ts";
import { PHONE_QUERY } from "~/app/layout.ts";
import { newActOpID } from "~/protocol/act.ts";
import { call, versioned } from "~/protocol/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { on as onBus } from "../bus.ts";
import { useAssistantControl } from "../control.ts";
import { draftPaths, fillDraft } from "../context.ts";
import { clearSpotlight, spotlight } from "../spotlight.ts";
import { setupPath } from "~/lib/setupPath.ts";
import type { CardHandlers } from "./blocks.tsx";
import { openInApp } from "./openInApp.ts";
import { OutsideCard } from "./outside.tsx";
import { onWritten } from "./session.ts";
import { beginFill, filled, onFillSettled, pendingFill, stopFill } from "./planFill.ts";

/** The kit's words for a state the wire spells with an underscore. */
const STATE: Record<AssistantPlanStepState, StepperPlanState> = {
  done: "done",
  next: "next",
  waiting: "waiting",
  failed: "failed",
  optional: "optional",
  skipped: "skipped",
  in_progress: "in-progress",
  checking: "checking",
};

/** How long a filled field stays in view on a phone before the panel comes back. */
const FILL_SHOWN_MS = 1800;

/** What the person is doing to one step, before the engine answers. */
type Local = { step: string; state: "in_progress" | "checking" } | null;

/** The plan's moves, as the drawer sends them. */
type Move = "check" | "skip" | "stop";

const MOVE_ROUTE = {
  check: "POST /assistant/cards/{id}/plan/check",
  skip: "POST /assistant/cards/{id}/plan/skip",
  stop: "POST /assistant/cards/{id}/plan/stop",
} as const;

/** The draft path a form step's field is held under on its setup form. */
function pathOf(kind: string, field: string): string | undefined {
  const paths = draftPaths();
  return [setupPath(`${kind}:${field}`), setupPath(field)].find((p) => paths.includes(p));
}

export function SetupPlan({
  cardId,
  card,
  on,
}: {
  cardId: string;
  card: AssistantSetupPlanCard;
  on: CardHandlers;
}) {
  const [plan, setPlan] = useState(card);
  const [local, setLocal] = useState<Local>(null);
  const [refused, setRefused] = useState("");
  const phone = useMediaMatch(PHONE_QUERY);
  const control = useAssistantControl();
  // READ LIVE in a timer: the click's closure holds the panel as it was then.
  const panelOpen = useRef(control.open);
  panelOpen.current = control.open;
  const alive = useRef(true);

  const reload = useCallback(async () => {
    try {
      const next = await call("GET /assistant/cards/{id}/plan", null, { id: cardId });
      if (alive.current) setPlan(next);
    } catch {
      // THE CARD AS DRAWN stays: a plan that cannot be read now is read again
      // on the next change or focus.
    }
  }, [cardId]);

  useEffect(() => {
    alive.current = true;
    void reload();
    // A SAVE LANDED (the screen's or an approved change) OR THE PERSON CAME
    // BACK from the vendor's tab: read again.
    const off = onBus("assistant.context.invalidate", () => void reload());
    const offWritten = onWritten(() => void reload());
    // A STEP'S FILL SETTLED (applied, or put back on any other outcome).
    const offFill = onFillSettled(() => {
      if (!alive.current) return;
      setLocal((was) => (was?.state === "in_progress" ? null : was));
      void reload();
    });
    const focus = () => void reload();
    window.addEventListener("focus", focus);
    return () => {
      alive.current = false;
      off();
      offWritten();
      offFill();
      window.removeEventListener("focus", focus);
    };
  }, [reload]);

  // A STEP THE ENGINE NOW SAYS IS DONE ends what the drawer was doing to it,
  // and takes the ring off its field.
  useEffect(() => {
    for (const s of plan.steps)
      if (s.state === "done" && s.field) clearSpotlight(plan.kind, s.field);
    if (local !== null && plan.steps.find((s) => s.id === local.step)?.state === "done")
      setLocal(null);
  }, [plan, local]);

  async function move(m: Move, step = "") {
    setRefused("");
    if (m === "check") setLocal({ step, state: "checking" });
    // A STOPPED PLAN POINTS AT NOTHING.
    if (m === "stop") {
      stopFill(plan.kind);
      clearSpotlight(plan.kind);
    }
    try {
      const next = await call(
        MOVE_ROUTE[m],
        { ...versioned, step },
        { id: cardId, opKey: newActOpID() },
      );
      if (alive.current) setPlan(next);
    } catch (err) {
      if (alive.current)
        setRefused(err instanceof RestError ? err.message : "This could not be done.");
    } finally {
      if (alive.current && m === "check") setLocal(null);
    }
  }

  /** Go to the step's page beside the panel, stepping aside on a phone. */
  function goTo(step: AssistantPlanStep): boolean {
    const target = step.open ? openInApp(step.open.href) : null;
    if (!target) return false;
    if (phone && control.open) control.toggle();
    on.openHere(target, cardId);
    return true;
  }

  function doIt(step: AssistantPlanStep) {
    if (!step.field || !step.value) return;
    setLocal({ step: step.id, state: "in_progress" });
    beginFill(plan.kind, step.field);
    goTo(step);
    spotlight({
      kind: plan.kind,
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
      const path = pathOf(plan.kind, field);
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

  function showField(step: AssistantPlanStep) {
    if (!step.field) return;
    goTo(step);
    spotlight({
      kind: plan.kind,
      field: step.field,
      label: "Ask Crewlet: paste your key here",
      tone: "accent",
      pulse: false,
      focus: true,
    });
  }

  // A FILL WAITING ON ITS APPROVAL is the drawer's, so a card drawn again
  // (a phone's panel coming back) still shows its step in progress.
  const waiting = pendingFill();
  const stateOf = (s: AssistantPlanStep): AssistantPlanStepState => {
    if (s.state === "done") return s.state;
    if (local?.step === s.id) return local.state;
    return waiting?.kind === plan.kind && waiting.field === s.field ? "in_progress" : s.state;
  };
  const required = plan.steps.filter((s) => s.state !== "optional" && s.state !== "skipped");
  const done = required.filter((s) => s.state === "done").length;
  const complete = done === required.length;
  const current = plan.steps.find((s) =>
    ["next", "failed", "in_progress", "checking"].includes(stateOf(s)),
  );

  return (
    <Card as="article" padding="md" className="setup-plan" aria-label={plan.title}>
      <div className="setup-plan-head">
        <Text variant="heading" as="h3">
          {plan.title}
        </Text>
        <Text variant="caption" tone="secondary">
          {done} of {required.length} steps done · {plan.source}
        </Text>
      </div>
      <Stepper
        variant="plan"
        label={plan.title}
        current={current?.id ?? null}
        collapseDone
        steps={plan.steps.map((s) => ({
          id: s.id,
          label: s.title,
          state: STATE[stateOf(s)],
          description: s.where === "Crewlet" ? "In Crewlet" : `Outside · ${s.where}`,
          body: plan.stopped ? undefined : (
            <StepBody
              step={s}
              state={stateOf(s)}
              onDo={() => doIt(s)}
              onShow={() => showField(s)}
              onOpen={() => goTo(s)}
              onCheck={() => void move("check", s.id)}
              onSkip={() => void move("skip", s.id)}
            />
          ),
        }))}
      />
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
          {plan.title.replace(/^Set up /, "")} is set up. Ask what your agents can do with it now.
        </Callout>
      ) : (
        <div className="setup-plan-foot">
          <Text variant="caption" tone="tertiary">
            One approval per step. Nothing runs without you.
          </Text>
          <Button size="small" variant="ghost" onClick={() => void move("stop")}>
            Stop plan
          </Button>
        </div>
      )}
    </Card>
  );
}

function Actions({ children }: { children: ReactNode }) {
  return <span className="setup-plan-actions">{children}</span>;
}

/** One step's own content: what to do there, and its controls. */
function StepBody({
  step,
  state,
  onDo,
  onShow,
  onOpen,
  onCheck,
  onSkip,
}: {
  step: AssistantPlanStep;
  state: AssistantPlanStepState;
  onDo: () => void;
  onShow: () => void;
  onOpen: () => void;
  onCheck: () => void;
  onSkip: () => void;
}): ReactNode {
  if (state === "done" || state === "skipped") {
    return step.check?.said ? (
      <Text variant="caption" tone="secondary" as="span">
        {step.check.said}
      </Text>
    ) : null;
  }
  const active = state !== "waiting";
  const check = (
    <Button size="small" variant="secondary" loading={state === "checking"} onClick={onCheck}>
      {state === "failed"
        ? "Check again"
        : step.kind === "outside"
          ? "I've done it, check"
          : step.field
            ? "Check"
            : "I've done it"}
    </Button>
  );
  const skip = state === "optional" && (
    <Button size="small" variant="ghost" onClick={onSkip}>
      Skip
    </Button>
  );
  const failed = state === "failed" && step.check?.said && (
    <Callout variant="danger" title="Not yet">
      {step.check.said}
    </Callout>
  );
  switch (step.kind) {
    case "form":
      return (
        <span className="setup-plan-task">
          {step.text && (
            <Text variant="caption" as="span">
              {step.text}
            </Text>
          )}
          {active && (
            <Actions>
              <Button
                size="small"
                variant="primary"
                loading={state === "in_progress"}
                onClick={onDo}
              >
                Do it
              </Button>
              {skip}
            </Actions>
          )}
        </span>
      );
    case "hand_off":
      return (
        <span className="setup-plan-task">
          <Text variant="caption" as="span">
            {step.text || `Paste ${step.label ?? step.title} on the form and save it there.`} Ask
            Crewlet never sees the value.
          </Text>
          {failed}
          {active && (
            <Actions>
              <Button size="small" variant="primary" onClick={onShow}>
                Show me the field
              </Button>
              {check}
              {skip}
            </Actions>
          )}
        </span>
      );
    case "outside":
      return (
        <span className="setup-plan-task">
          {step.outside && <OutsideCard card={step.outside} stacked />}
          {step.copy && step.copy.length > 0 && (
            <span className="setup-plan-copy">
              {step.copy.map((c) => (
                <span key={c.label} className="setup-plan-copy-row">
                  <Text variant="caption" tone="secondary" as="span">
                    {c.label}
                  </Text>
                  <Copyable value={c.value} variant="block" copiedMessage={`${c.label} copied`} />
                </span>
              ))}
            </span>
          )}
          {failed}
          {active && (
            <Actions>
              {check}
              {skip}
            </Actions>
          )}
        </span>
      );
    default:
      return (
        <span className="setup-plan-task">
          {step.text && (
            <Text variant="caption" as="span">
              {step.text}
            </Text>
          )}
          {active && (
            <Actions>
              {step.open && (
                <Button size="small" variant="secondary" onClick={onOpen}>
                  Open {step.open.label}
                </Button>
              )}
              {step.kind === "crewlet" && check}
              {skip}
            </Actions>
          )}
        </span>
      );
  }
}
