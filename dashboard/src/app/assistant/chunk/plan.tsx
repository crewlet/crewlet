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
  type StepperPlanMark,
  type StepperPlanState,
} from "@crewlethq/ui";
import {
  ASSISTANT_BROWSER_MAX_SITES,
  type AssistantPlanCard,
  type AssistantPlanStep,
  type AssistantPlanStepState,
  type AssistantProposalCard,
} from "~/contract/assistant.ts";
import { PHONE_QUERY } from "~/app/layout.ts";
import { newActOpID } from "~/protocol/act.ts";
import { call, versioned } from "~/protocol/assistant.ts";
import { refusalText } from "~/lib/refusal.ts";
import { on as onBus } from "../bus.ts";
import { useAssistantControl } from "../control.ts";
import { draftPaths, fillDraft } from "../context.ts";
import { clearSpotlight, spotlight } from "../spotlight.ts";
import { setupPath } from "~/lib/setupPath.ts";
import { hasDesktop, invokeDesktop, isDesktopError } from "~/lib/desktop/desktop.ts";
import { holdScope } from "~/lib/desktop/scopes.ts";
import type { CardHandlers } from "./blocks.tsx";
import { openInApp, type InAppTarget } from "./openInApp.ts";
import { OutsideCard } from "./outside.tsx";
import { onTurnDone, onWritten } from "./session.ts";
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
type Move = "check" | "skip" | "stop";

const MOVE_ROUTE = {
  check: "POST /assistant/cards/{id}/plan/check",
  skip: "POST /assistant/cards/{id}/plan/skip",
  stop: "POST /assistant/cards/{id}/plan/stop",
} as const;

type Link = NonNullable<AssistantPlanStep["open"]>;

const NO_PROPOSALS: ReadonlyMap<string, AssistantProposalCard> = new Map();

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

/** An earlier revision of a plan the thread also holds a later one of. */
export function PlanUpdated({ title }: { title: string }) {
  return (
    <span className="plan-card-updated">
      <Text variant="caption" as="span">
        {title}
      </Text>
      <Text variant="caption" tone="secondary" as="span">
        Updated below
      </Text>
    </span>
  );
}

export function Plan({
  cardId,
  card,
  on,
  proposals = NO_PROPOSALS,
}: {
  cardId: string;
  card: AssistantPlanCard;
  on: CardHandlers;
  /** The proposals the thread holds, by id: a goal step's change is approved through its own. */
  proposals?: ReadonlyMap<string, AssistantProposalCard>;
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
  // The integration a setup plan sets up; null for a goal plan.
  const setup = plan.source === "setup" ? (plan.kind ?? "") : null;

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
    const focus = () => void reload();
    window.addEventListener("focus", focus);
    return () => {
      alive.current = false;
      off();
      offWritten();
      offDone();
      offFill();
      window.removeEventListener("focus", focus);
    };
  }, [reload]);

  // A STEP THE ENGINE NOW SAYS IS DONE ends what the drawer was doing to it,
  // and takes the ring off its field.
  useEffect(() => {
    if (setup !== null) {
      for (const s of plan.steps) if (s.state === "done" && s.field) clearSpotlight(setup, s.field);
    }
    if (local !== null && plan.steps.find((s) => s.id === local.step)?.state === "done")
      setLocal(null);
  }, [plan, local, setup]);

  async function move(m: Move, step = "") {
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
      if (alive.current) setPlan(next);
    } catch (err) {
      // THE ENGINE'S WORDS, OR WHO ANSWERED ([refusalText]): `message` said a
      // gateway's detail as the engine's, and the engine's bare code where its
      // refusal named nothing more. A fault of the page's own is said as one.
      if (alive.current) setRefused(refusalText(err));
    } finally {
      if (alive.current && m === "check") setLocal(null);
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

  function showField(step: AssistantPlanStep) {
    if (setup === null || !step.field) return;
    goTo(step.open);
    spotlight({
      kind: setup,
      field: step.field,
      label: "Ask Crewlet: paste your key here",
      tone: "accent",
      pulse: false,
      focus: true,
    });
  }

  // A STEP IN THE DESKTOP BROWSER, where the app offers one and the drawer can ask.
  const browsing = on.askInBrowser !== undefined && hasDesktop("browser.begin");
  function inBrowser(step: AssistantPlanStep) {
    const b = step.browser;
    const ask = on.askInBrowser;
    if (!b || !ask) return;
    setRefused("");
    // THE APP NEEDS THIS CLICK: the scope is asked for before anything is awaited.
    // THE BRIDGE TAKES A TITLE OF AT MOST 120 CHARACTERS.
    const begun = invokeDesktop("browser.begin", {
      title: step.title.slice(0, 120),
      sites: b.sites,
      url: b.url,
    });
    const into = b.upload ? plan.steps.find((s) => s.id === b.upload) : undefined;
    const target = into?.open ? openInApp(into.open.href) : null;
    begun.then(
      ({ scopeId }) => {
        holdScope({
          scopeId,
          kind: setup ?? step.outside?.integration ?? "",
          upload:
            into && target
              ? { field: into.field ?? into.id, path: target.path, query: target.query }
              : null,
        });
        ask(
          { card_id: cardId, step: step.id, scope_id: scopeId },
          `Do the plan step “${step.title}” in my browser.`,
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
  const stateOf = (s: AssistantPlanStep): AssistantPlanStepState => {
    if (s.state === "done" || s.state === "not_needed") return s.state;
    if (local?.step === s.id) return local.state;
    if (APPLYING.has(proposalOf(s)?.state ?? "")) return "in_progress";
    return setup !== null && waiting?.kind === setup && waiting.field === s.field
      ? "in_progress"
      : s.state;
  };
  const required = plan.steps.filter((s) => s.state !== "optional" && s.state !== "skipped");
  const done = required.filter((s) => s.state === "done" || s.state === "not_needed").length;
  const complete = done === required.length;
  const current = plan.steps.find((s) =>
    ["next", "failed", "in_progress", "checking"].includes(stateOf(s)),
  );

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
      <Stepper
        variant="plan"
        label={plan.title}
        current={current?.id ?? null}
        collapseDone
        removed={plan.revised?.dropped?.map((d) => ({ id: d.id, label: d.title }))}
        steps={plan.steps.map((s) => ({
          id: s.id,
          label: s.title,
          state: STATE[stateOf(s)],
          mark: markOf(plan, s.id),
          description: s.where === "Crewlet" ? "In Crewlet" : `Outside · ${s.where}`,
          body: plan.stopped ? undefined : (
            <StepBody
              step={s}
              state={stateOf(s)}
              busy={local?.step === s.id && local.state === "checking"}
              goal={setup === null}
              taint={plan.taint && tainted(plan, s.id) ? writtenAfterOf(plan.taint) : undefined}
              proposal={proposalOf(s)}
              act={{
                do: () => doIt(s),
                show: () => showField(s),
                open: (link) => void goTo(link),
                check: () => void move("check", s.id),
                skip: () => void move("skip", s.id),
                prepare: () => on.ask(`Prepare the "${s.title}" step of the plan "${plan.title}".`),
                approve: (proposal) => approve(proposal, s),
                ...(browsing &&
                s.browser &&
                s.browser.sites.length > 0 &&
                s.browser.sites.length <= ASSISTANT_BROWSER_MAX_SITES
                  ? { inBrowser: () => inBrowser(s) }
                  : {}),
              }}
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
    </Card>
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
}

function Actions({ children }: { children: ReactNode }) {
  return <span className="plan-card-actions">{children}</span>;
}

function Caption({ children, tone }: { children: ReactNode; tone?: "secondary" | "tertiary" }) {
  return (
    <Text variant="caption" tone={tone} as="span">
      {children}
    </Text>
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
  act: StepActs;
}): ReactNode {
  const written = taint && <Caption tone="secondary">{taint}</Caption>;
  if (state === "done" || state === "skipped" || state === "not_needed") {
    const said = step.check?.said && <Caption tone="secondary">{step.check.said}</Caption>;
    return written || said ? (
      <span className="plan-card-task">
        {written}
        {said}
      </span>
    ) : null;
  }
  const active = state !== "waiting";
  const text = step.text && <Caption>{step.text}</Caption>;
  const verify = step.verify && (
    <Caption tone="secondary">How it is checked: {step.verify}</Caption>
  );
  const open = (link: Link | undefined) =>
    link && (
      <Button size="small" variant="secondary" wrap onClick={() => act.open(link)}>
        Open {link.label}
      </Button>
    );
  // CHECKED BEFORE: the engine's state, which the drawer's own checking hides.
  const checked = step.state === "failed" || step.state === "checking";
  const check = (
    <Button size="small" variant="secondary" loading={busy} onClick={act.check}>
      {checked
        ? "Check again"
        : step.kind === "check"
          ? "Check"
          : goal && step.check_spec
            ? "I've done it, check"
            : goal
              ? "I've done it"
              : step.kind === "outside"
                ? "I've done it, check"
                : step.field
                  ? "Check"
                  : "I've done it"}
    </Button>
  );
  const skip = state === "optional" && (
    <Button size="small" variant="ghost" onClick={act.skip}>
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
                  Do it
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
            Prepare
          </Button>
        ) : prepared === "proposed" || APPLYING.has(prepared) ? (
          <Button
            size="small"
            variant="primary"
            loading={state === "in_progress" || APPLYING.has(prepared)}
            disabledReason={proposal ? undefined : "Its change is not in this conversation"}
            onClick={() => proposal && act.approve(proposal)}
          >
            Approve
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
          {active && (
            <Actions>
              <Button size="small" variant="primary" onClick={act.show}>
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
        <span className="plan-card-task">
          {written}
          {step.outside && <OutsideCard card={step.outside} />}
          {text}
          {step.copy && step.copy.length > 0 && (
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
          {active && (
            <Actions>
              {act.inBrowser && (
                <Button size="small" variant="primary" onClick={act.inBrowser}>
                  Do this in my browser
                </Button>
              )}
              {check}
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
          {active && <Actions>{check}</Actions>}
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
          {active && (
            <Actions>
              {open(step.open)}
              {step.kind === "crewlet" && check}
              {skip}
            </Actions>
          )}
        </span>
      );
  }
}
