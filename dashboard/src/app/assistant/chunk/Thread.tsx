/**
 * A conversation's turns, drawn from the reducer's state and nothing else.
 *
 * ONE TURN IS: the person's question in a bubble, with the page and the
 * images it carried under it; the run chip, once the turn has taken a step, which says the
 * turn's state in words and opens on the steps it took (each with the
 * ordinary request it made, in mono); each deep run the assistant switched
 * to, as its own card with the steps it made nested under it; the answer as prose with no container
 * round it; the engine's cards; while the assistant works, the thinking
 * indicator after all of it; and, once the turn has ended, a foot with when
 * it was and Copy. No answer rating: in a self-hosted engine nothing would
 * read one.
 *
 * THE INDICATOR IS THE LIVE LINE: the mark turning, with the running step's
 * sentence, or "Thinking" then "Answering" with the time since the question
 * (`thinkingOf`). It replaces both the
 * skeleton that stood in for the answer (three lines that jumped to one when
 * the first words came) and the caret, which stood on a line of its own. So
 * the run chip says nothing the indicator already says: it is drawn from the
 * first step, and stays closed while the turn runs, its steps one press away.
 *
 * A TURN WORKED IN THE DESKTOP BROWSER IS ITS PLAN STEP'S (ADR-0186): no
 * bubble and no turn of its own here; the step draws it.
 *
 * EVERY CARD THE ENGINE DREW IS DRAWN. Which links an answer carries is the
 * engine's decision alone (it draws none for a target the active plan's
 * current step carries, and tells the model so), so the model's words about
 * what is on screen are always about what is drawn here. Every set of cards,
 * a browser run's included, is drawn through `Answer` (`reads.tsx`), the one
 * place that splits the reads, which are chips, from the cards.
 *
 * ONE TURN THAT CANNOT BE DRAWN COSTS THAT TURN ([TurnBoundary]): it says so,
 * with Try again and its details to copy, and the rest of the conversation
 * stays usable.
 *
 * THE THREAD IS A LOG WITH ITS LIVE REGION OFF: a streaming answer is not
 * read out token by token. What is announced, once, through the one polite
 * announcer, is each transition a reader acts on: an answer ready, a change
 * waiting on them, a turn stopped.
 */

import { useEffect, useMemo, useRef, type ReactNode } from "react";
import { keepFilesOf } from "~/lib/desktop/handoff.ts";
import { runNeedsYou } from "./plan.tsx";
import {
  Callout,
  CopyButton,
  MessageBubble,
  RelativeTime,
  RunChip,
  StepList,
  Tag,
  ThinkingIndicator,
  VisuallyHidden,
  Button,
  Inline,
  Stack,
  Text,
  announce,
} from "@crewlethq/ui";
import { LayoutDashboardGlyph } from "@crewlethq/icons/glyphs";
import type {
  AssistantCardEvent,
  AssistantFileRef,
  AssistantTurnMode,
} from "~/contract/assistant.ts";
import { fmtDateTime } from "~/lib/format.ts";
import { DrawFailed, RecoveringBoundary } from "../../boundaries.tsx";
import { LimitCallout, LimitRemedy } from "~/components/LimitRemedy.tsx";
import { remedyOf } from "~/protocol/remedy.ts";
import {
  ActionReceipt,
  CardBlock,
  ReplyProse,
  RunInStep,
  otherStepsChipOf,
  runChipOf,
  stepListOf,
  stepsOf,
  thinkingOf,
  threadPlansOf,
  type CardHandlers,
  type ThreadPlans,
} from "./blocks.tsx";
import { locksTheBox, refusalLines } from "./bounce.ts";
import { SentAttachments } from "./files.tsx";
import { Answer } from "./reads.tsx";
import { changedNothing } from "./pageActions.ts";
import {
  isBrowserRun,
  isBrowserTool,
  isOpen,
  proposalOf,
  type ConversationView,
  type StopCause,
  type TurnView,
} from "./turn.ts";

/** How long a reconnect may run before the drawer offers to try again by hand. */
export const RECONNECT_PATIENCE_MS = 30_000;

export interface ThreadProps {
  view: ConversationView;
  now: number;
  on: CardHandlers;
  /** The cards whose place the reader opened beside the conversation. */
  opened: ReadonlySet<string>;
  /** Send a question again, with the images it carried, for a turn that failed on something that may pass. */
  onRetry: (
    text: string,
    attachments: readonly AssistantFileRef[],
    mode: AssistantTurnMode,
  ) => void;
  /** Why a question cannot be sent now (Send's own reason), which holds Try again off too. */
  retryDisabledReason?: string | undefined;
  /** Dial the running turn's stream again. */
  onReconnect: () => void;
  /**
   * The key of the refused turn whose question the drawer put back in the box,
   * or null: the one turn whose notice says so (`bounce.ts`).
   */
  inBox?: string | null;
  /**
   * Whether the reader administers the company, and so is shown each step's
   * request beside its sentence (`stepDetail`). Optional only for a suite
   * that draws a thread by itself; the drawer always says.
   */
  technical?: boolean;
}

/** The page a question carried, as the read-only chip under its bubble. */
export function SentWith({ title }: { title: string }) {
  return (
    <Tag size="xs" appearance="outline" leadingIcon={<LayoutDashboardGlyph size="xs" />}>
      <VisuallyHidden>Sent with </VisuallyHidden>
      {title}
    </Tag>
  );
}

/** The proposal states whose write is on its way, or landed without anyone hearing. */
const MAY_HAVE_LANDED: ReadonlySet<string> = new Set([
  "approved",
  "executing",
  "applying",
  "unknown",
]);

/**
 * What a turn that stopped or failed left changed, in the words its end is
 * said with. A STOP OR A FAILURE ENDS WHAT IS LEFT, NOT WHAT WAS DONE: a
 * change approved earlier in the same turn stays applied, and one whose
 * outcome nobody heard may have landed, so "Nothing changed." is said only
 * where neither is true.
 */
export function consequenceOf(turn: TurnView): string {
  let uncertain = false;
  for (const event of turn.cards) {
    const state = proposalOf(event)?.state;
    if (state === "applied") return "What was already applied stays applied.";
    if (state !== undefined && MAY_HAVE_LANDED.has(state)) uncertain = true;
  }
  for (const local of Object.values(turn.actionStates)) {
    if (!changedNothing(local.state)) return "What was already applied stays applied.";
  }
  return uncertain
    ? "A change may have landed. Its card says where it stands."
    : "Nothing changed.";
}

/** Why a turn this tab saw stop was stopped, in one line, by what stopped it. */
const STOPPED_BY: Record<StopCause, string> = {
  you: "You stopped it before it finished.",
  plan_stopped: "The plan was stopped before it finished.",
  plan_guided: "You switched to Walk me through it before it finished.",
  step_reopened: "Its step was made current again before it finished.",
  conversation_deleted: "Its conversation was deleted before it finished.",
};

/**
 * A stopped turn's line: why it stopped, what it left changed, and what
 * picks it up. A STOP ALWAYS SAYS WHY: where this tab did not send it (a
 * reload, another tab), it says only that it was stopped before it finished.
 * NOTHING PICKS ONE UP in a deleted conversation (`deleted`), which takes no
 * more questions, whatever stopped it.
 */
export function stoppedLine(turn: TurnView, deleted: boolean): string {
  const why = turn.stoppedBy ? STOPPED_BY[turn.stoppedBy] : "It was stopped before it finished.";
  const done = `Stopped. ${why} ${consequenceOf(turn)}`;
  if (deleted) return done;
  const next = turn.browser
    ? "The step's Try again picks it up where it stands."
    : "Ask again to pick it up where it stopped.";
  return `${done} ${next}`;
}

/** What an ended turn's foot copies: the answer as Markdown. */
function answerText(turn: TurnView): string {
  return turn.replies.map((r) => r.text).join("\n\n");
}

/** What a turn whose snapshot left part of it out says, where it begins. */
/**
 * What the plan's own question says above it: the plan asked it for the
 * person, in the engine's words, and it is never theirs (ADR-0186).
 */
export const PLAN_ASKED_LINE = "The plan asked this for you";

export const CUT_LINE =
  "Part of this turn isn't shown here. Reopen the conversation to see all of it.";

/** The cards no answer of the turn holds: none. */
const NO_CARDS: readonly AssistantCardEvent[] = [];

/**
 * A turn's cards by the message each belongs to, and those whose message the
 * turn holds no answer for, each in the order the turn sent them.
 */
function cardsByMessage(
  cards: readonly AssistantCardEvent[],
  replies: ReadonlySet<string>,
): { cardsOf: ReadonlyMap<string, readonly AssistantCardEvent[]>; loose: AssistantCardEvent[] } {
  const cardsOf = new Map<string, AssistantCardEvent[]>();
  const loose: AssistantCardEvent[] = [];
  for (const card of cards) {
    if (!replies.has(card.message_id)) {
      loose.push(card);
      continue;
    }
    const list = cardsOf.get(card.message_id);
    if (list) list.push(card);
    else cardsOf.set(card.message_id, [card]);
  }
  return { cardsOf, loose };
}

/** One turn. */
function Turn({
  turn,
  now,
  on,
  opened,
  plans,
  onRetry,
  retryDisabledReason,
  inBox,
  technical,
  deleted,
}: {
  turn: TurnView;
  now: number;
  on: CardHandlers;
  opened: ReadonlySet<string>;
  plans: ThreadPlans;
  onRetry: (
    text: string,
    attachments: readonly AssistantFileRef[],
    mode: AssistantTurnMode,
  ) => void;
  retryDisabledReason: string | undefined;
  /** Whether the drawer put this turn's refused question back in the box. */
  inBox: boolean;
  technical: boolean;
  /** The conversation was deleted: it takes no more questions. */
  deleted: boolean;
}) {
  const open = isOpen(turn.phase);
  const chip = runChipOf(turn, now);
  const steps = stepsOf(turn, technical);
  const thinking = thinkingOf(turn, now);
  const siteRun = !turn.browser && isBrowserRun(turn);
  // A SITE'S RUN KEEPS THE TURN'S OTHER STEPS (a read, a prepared change) in
  // a chip of their own beside what the browser did; the run's state is the
  // site's alone.
  const others = siteRun ? turn.steps.filter((s) => !isBrowserTool(s.tool)) : null;
  // EACH ANSWER'S CARDS ARE ONE ARRAY while the turn's cards are, so an
  // answer works out its reads and its mentions once per change of its cards,
  // never on every render (a running turn's clock renders it every second).
  const replyIds = turn.replies.map((r) => r.id).join("\n");
  const { cardsOf, loose } = useMemo(
    () => cardsByMessage(turn.cards, new Set(replyIds.split("\n"))),
    [turn.cards, replyIds],
  );
  // A PAGE CHANGE WITH NO CARD of its own (a pure view change, D11) is drawn
  // as its receipt; one a card proposed is drawn on that card.
  const carded = new Set(
    turn.cards.flatMap((c) =>
      c.card.type === "proposal" && c.card.proposal ? [c.card.proposal.proposal_id] : [],
    ),
  );
  const receipts = turn.actions.filter(
    (a) =>
      turn.actionStates[a.action_id] !== undefined &&
      (a.proposal_id === undefined || !carded.has(a.proposal_id)),
  );
  const card = (event: (typeof turn.cards)[number]) => {
    const proposal = event.card.type === "proposal" ? event.card.proposal : undefined;
    return (
      <CardBlock
        key={event.card_id}
        event={event}
        local={proposal ? turn.proposals[proposal.proposal_id] : undefined}
        on={on}
        opened={opened.has(event.card_id)}
        plans={plans}
      />
    );
  };
  return (
    <>
      {turn.fromPlan ? (
        <Text as="p" variant="caption" tone="secondary">
          {PLAN_ASKED_LINE}
        </Text>
      ) : null}
      <MessageBubble
        from={turn.fromPlan ? "other" : "self"}
        label={turn.fromPlan ? PLAN_ASKED_LINE : undefined}
        attachment={
          turn.page || turn.attachments.length > 0 ? (
            <Inline gap={1} wrap>
              {turn.page ? <SentWith title={turn.page.title} /> : null}
              <SentAttachments files={turn.attachments} />
            </Inline>
          ) : undefined
        }
      >
        {turn.question}
      </MessageBubble>
      {turn.cut ? (
        <Text as="p" variant="caption" tone="secondary">
          {CUT_LINE}
        </Text>
      ) : null}
      {turn.refusal ? (
        <LimitCallout
          variant={
            locksTheBox(turn.refusal) || turn.refusal.remedy !== null ? "warning" : "neutral"
          }
          role="status"
          title={turn.refusal.sentence}
          remedy={turn.refusal.remedy}
        >
          {refusalLines(turn, inBox, now)}
        </LimitCallout>
      ) : siteRun && others ? (
        // A SITE THE PERSON ALLOWED (ADR-0187) is drawn as a plan step's run
        // is: what it needs, its page and what it did, in the turn itself.
        <>
          {others.length > 0 ? (
            <RunChip {...otherStepsChipOf(others, turn.phase)} defaultOpen={false}>
              <StepList label="Steps" steps={stepListOf(others, technical)} />
            </RunChip>
          ) : null}
          <RunInStep turn={turn} on={on} plans={plans} inPlan={false} />
        </>
      ) : turn.steps.length > 0 ? (
        <RunChip state={chip.state} title={chip.title} meta={chip.meta} defaultOpen={false}>
          {steps.length > 0 ? <StepList label="Steps" steps={steps} /> : undefined}
        </RunChip>
      ) : null}
      {turn.replies.map((reply) => (
        <Answer
          key={reply.id}
          text={reply.text}
          dimmed={turn.phase === "stopped"}
          cards={cardsOf.get(reply.id) ?? NO_CARDS}
          card={card}
          on={on}
        />
      ))}
      {loose.length > 0 ? (
        <Answer text="" dimmed={false} cards={loose} card={card} on={on} />
      ) : null}
      {receipts.map((a) => (
        <ActionReceipt
          key={a.action_id}
          actionId={a.action_id}
          local={turn.actionStates[a.action_id]!}
          on={on}
        />
      ))}
      {/* ONE ELEMENT FOR THE WHOLE RUN, in a slot of its own, so its status
          region is announced once and only its words change. */}
      {thinking && !siteRun ? (
        <ThinkingIndicator status={thinking.status} elapsed={thinking.elapsed} />
      ) : null}
      {turn.phase === "stopped" ? <ReplyProse text={stoppedLine(turn, deleted)} dimmed /> : null}
      {turn.error ? (
        <Callout
          variant="danger"
          role="alert"
          title={turn.error.message}
          action={
            // EVERY FAILED TURN CAN BE ASKED AGAIN: a reloaded transcript does
            // not say whether waiting helps, and Send's own reason holds this
            // off while something must change first.
            <Button
              size="small"
              variant="secondary"
              disabledReason={retryDisabledReason}
              onClick={() => onRetry(turn.question, turn.attachments, turn.mode ?? "ask")}
            >
              Try again
            </Button>
          }
        >
          {turn.error.hint ? `${turn.error.hint} ` : ""}
          {consequenceOf(turn)}
          {/* WHERE THE CEILING THAT STOPPED THE TURN IS RAISED, beside
              Try again: a spent budget clears as soon as it is. */}
          <LimitRemedy remedy={remedyOf(turn.error.remedy)} />
        </Callout>
      ) : null}
      {!open && !turn.refusal ? (
        <Inline gap={2} align="center">
          {/* THE FOOT IS METADATA, set at the caption step beside Copy. */}
          <Text as="span" variant="caption" tone="secondary">
            <RelativeTime value={turn.answeredAt ?? turn.askedAt} now={now} />
          </Text>
          {turn.replies.length > 0 ? (
            <CopyButton size="small" variant="ghost" text={() => answerText(turn)} />
          ) : null}
        </Inline>
      ) : null}
    </>
  );
}

/**
 * What of a browser run its step does not draw, with no bubble and no run
 * chip: its other cards (a plan it revised, a record it read). A run of a
 * replaced plan has no step to draw it, so it is drawn here whole, its Your
 * turn and its changes.
 *
 * ITS CARDS GO THROUGH `Answer`, as a turn's do: a read the run made is a chip
 * on the Also looked up line, never a card (`CardBlock` refuses one).
 */
function RunCards({
  turn,
  on,
  opened,
  plans,
}: {
  turn: TurnView;
  on: CardHandlers;
  opened: ReadonlySet<string>;
  plans: ThreadPlans;
}) {
  const inStep = turn.browser?.plan_id === plans.active;
  const others = useMemo(() => turn.cards.filter((c) => proposalOf(c) === null), [turn.cards]);
  const card = (event: AssistantCardEvent) => (
    <CardBlock
      key={event.card_id}
      event={event}
      local={undefined}
      on={on}
      opened={opened.has(event.card_id)}
      plans={plans}
    />
  );
  return (
    <>
      {inStep || !runNeedsYou(turn) ? null : <RunInStep turn={turn} on={on} plans={plans} />}
      {others.length > 0 ? (
        <Answer text="" dimmed={false} cards={others} card={card} on={on} />
      ) : null}
    </>
  );
}

/**
 * One turn's own boundary: a turn that throws is drawn as its question and a
 * sentence saying its answer could not be shown, with Try again and its
 * details to copy. A new card or a new phase is a fresh chance to draw it;
 * the clock is not, so a turn that throws is not redrawn every second.
 */
function TurnBoundary({
  turn,
  bubble,
  children,
}: {
  turn: TurnView;
  /** Whether the turn draws its question: every turn but a browser run its plan step draws. */
  bubble: boolean;
  children: ReactNode;
}) {
  return (
    <RecoveringBoundary
      className="ask-turn"
      resetKey={`${turn.key}/${turn.phase}/${turn.cards.length}/${turn.replies.length}`}
      fallback={(error, retry) => (
        <>
          {bubble ? (
            <MessageBubble
              from={turn.fromPlan ? "other" : "self"}
              label={turn.fromPlan ? PLAN_ASKED_LINE : undefined}
            >
              {turn.question}
            </MessageBubble>
          ) : null}
          <DrawFailed
            title={bubble ? "This answer could not be shown" : "This step's run could not be shown"}
            error={error}
            alert={false}
            actions={
              <Button size="small" variant="secondary" onClick={retry}>
                Try again
              </Button>
            }
          >
            The rest of the conversation still works. If this keeps happening, copy the details for
            a report.
          </DrawFailed>
        </>
      )}
    >
      {children}
    </RecoveringBoundary>
  );
}

/**
 * What a turn moving into `phase` announces, once, or null for a move nobody
 * acts on, in a conversation `deleted` or not.
 */
function announcement(turn: TurnView, deleted: boolean): string | null {
  switch (turn.phase) {
    case "awaiting_approval": {
      const waiting = turn.cards.find(
        (c) => c.card.type === "proposal" && c.card.proposal?.state === "proposed",
      );
      return `Needs your approval: ${waiting?.card.proposal?.title ?? "a change"}`;
    }
    case "completed":
      return "Answer ready";
    case "stopped":
      return stoppedLine(turn, deleted);
    case "failed":
      return turn.error?.message ?? `The answer failed. ${consequenceOf(turn)}`;
    default:
      return null;
  }
}

/** Announce each transition of the last turn once. */
function useAnnouncements(view: ConversationView): void {
  const said = useRef<string>("");
  const last = view.turns.at(-1);
  const key = last ? `${last.key}:${last.phase}` : "";
  const { deleted } = view;
  useEffect(() => {
    if (!last || said.current === key) return;
    const first = said.current === "";
    said.current = key;
    // A CONVERSATION OPENED FROM HISTORY is not news: nothing is said for
    // the turn it was opened on.
    if (first) return;
    const words = announcement(last, deleted);
    if (words) announce(words);
  }, [key, last, deleted]);
}

/**
 * WHO READ THIS CONVERSATION FOR COMPLIANCE, and why, at the top of it (D06):
 * an administrator may read somebody's conversation only with a reason, and
 * the engine records each read on the conversation itself, so its owner sees
 * every one of them where they read their own words.
 */
function AuditReads({ reads }: { reads: ConversationView["auditReads"] }) {
  if (reads.length === 0) return null;
  return (
    <Callout
      variant="info"
      title={
        reads.length === 1
          ? "An administrator read this conversation"
          : `Administrators read this conversation ${reads.length} times`
      }
    >
      <Stack gap={1}>
        {reads.map((read) => (
          <span key={`${read.at}/${read.reader}`}>
            {`${read.reader}, ${fmtDateTime(read.at)}: “${read.reason}”`}
          </span>
        ))}
      </Stack>
    </Callout>
  );
}

export function Thread({
  view,
  now,
  on,
  opened,
  onRetry,
  retryDisabledReason,
  onReconnect,
  inBox = null,
  technical = false,
}: ThreadProps) {
  useAnnouncements(view);
  // A PLAN IS DRAWN AT ITS LATEST REVISION, approves through the thread's
  // proposal cards, and draws its steps' browser runs.
  const plans = useMemo(
    () =>
      threadPlansOf(
        view.turns.flatMap((t) => t.cards),
        view.turns,
        view.deleted,
      ),
    [view.turns, view.deleted],
  );
  // A FILE HELD FOR A PLAN'S STEP goes with that plan: another conversation,
  // or a newer plan in this one, lets it go.
  const conversation = view.id;
  const active = plans.active;
  useEffect(() => keepFilesOf(conversation, active), [conversation, active]);
  const reconnecting = view.stream === "reconnecting";
  const patient =
    view.reconnectingSince !== null && now - view.reconnectingSince > RECONNECT_PATIENCE_MS;
  return (
    <>
      <AuditReads reads={view.auditReads} />
      {view.turns.map((turn) => {
        // THE STEP DRAWS ITS RUN, where the thread holds its plan; any other
        // card the run drew (a plan it revised) stays where it came.
        const inStep = turn.browser !== undefined && plans.latest.has(turn.browser.plan_id);
        return (
          <TurnBoundary key={turn.key} turn={turn} bubble={!inStep}>
            {inStep ? (
              <RunCards turn={turn} on={on} opened={opened} plans={plans} />
            ) : (
              <Turn
                turn={turn}
                now={now}
                on={on}
                opened={opened}
                plans={plans}
                onRetry={onRetry}
                retryDisabledReason={retryDisabledReason}
                inBox={turn.key === inBox}
                technical={technical}
                deleted={view.deleted}
              />
            )}
          </TurnBoundary>
        );
      })}
      {reconnecting ? (
        <Callout
          variant="info"
          role="status"
          title="Reconnecting"
          action={
            patient ? (
              <Button size="small" variant="secondary" onClick={onReconnect}>
                Try again
              </Button>
            ) : undefined
          }
        >
          The connection dropped. Your question keeps running in Crewlet, and the answer continues
          here once you are back online.
        </Callout>
      ) : null}
      {view.fault === "protocol_mismatch" ? (
        <Callout
          variant="warning"
          role="alert"
          title="Crewlet was updated"
          action={
            <Button size="small" variant="primary" onClick={() => location.reload()}>
              Reload
            </Button>
          }
        >
          Reload the page to keep asking. Your conversation is kept.
        </Callout>
      ) : view.fault !== null ? (
        <Callout variant="warning" role="alert" title="The answer could not be followed">
          Open the conversation again from Conversations to see where it stands.
        </Callout>
      ) : null}
      {view.behind !== null ? (
        <Callout variant="warning" role="status" title="This conversation may be out of date">
          {view.behind} Open it again from Conversations to see where it stands.
        </Callout>
      ) : null}
    </>
  );
}
