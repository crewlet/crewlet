/**
 * A conversation as the drawer draws it, and the one function that moves it.
 *
 * A PURE REDUCER: every way a turn moves (the person sends, the engine
 * accepts, a frame arrives, the stream drops, the person stops or approves)
 * is an event, and [reduce] is the only thing that turns events into state.
 * So the state machine is a table a suite reads row by row (`turn.test.ts`),
 * and the drawer is a function of the state rather than of the order its
 * effects happened to run in.
 *
 * # The state machine for one turn
 *
 *     sending            --accepted-->            thinking
 *     sending            --refused-->             refused
 *     sending            --withdrawn-->           gone: an answer was running, so it waits
 *                                                 to go next (`session.ts`'s queue)
 *     thinking, working  --step-->                working
 *     thinking, working  --proposal card-->       awaiting_approval
 *     thinking, working  --action, confirm none-> applying
 *     awaiting_approval  --approve-->             applying
 *     applying           --page applied it-->     working, its card applied
 *     awaiting_approval  --page moved-->          awaiting_approval, the card marked stale
 *     applying           --settled-->             working
 *     applying           --unknown-->             unconfirmed
 *     any open           --done-->                the done's state
 *     any open           --stopped-->             stopped
 *
 * A TURN BOUND TO A PLAN STEP'S BROWSER RUN (`browser`) reads as one state,
 * `browsing`, from its acceptance until it ends ([asRun]). The engine parks
 * it on every browser call and resumes it on the tab's report, so its wire
 * state swings between running and waiting for approval once per call; none
 * of those waits is the person's approval, and drawn as they arrive every
 * indicator flickered between at work and waiting. Only a change of its own
 * waiting on the person takes it to `awaiting_approval`, and an approved one
 * to `applying`; the person's turn in the browser itself is the desktop
 * app's to say (`browser.changed`'s `waiting`) or a hand-off step's.
 *
 * A FRAME AT OR BELOW THE SEQ A TURN HAS IS DROPPED, so a resumed stream that
 * replays what the drawer already drew never draws a delta twice, and a
 * `snapshot` (what a resume answers when the frame log cannot fill the gap)
 * replaces the turn's steps, replies and cards whole.
 *
 * NOTHING HERE IS A MODEL'S WORDS DECIDING A STATE. A phase moves on the
 * engine's own frames and the person's own gestures; reply text is carried
 * as text and drawn as prose, never read.
 */

import type {
  AssistantActionEvent,
  AssistantCardEvent,
  AssistantFileRef,
  AssistantTurnMode,
  AssistantDoneEvent,
  AssistantErrorEvent,
  AssistantPageContextEvent,
  AssistantProposalCard,
  AssistantStatusEvent,
  AssistantStepEvent,
  AssistantTranscript,
  AssistantTurnAsked,
  AssistantTurnBrowser,
} from "~/contract/assistant.ts";
import {
  ASSISTANT_ACTION_CONTEXT_INVALIDATE,
  ASSISTANT_REDACTION_MARKER,
} from "~/contract/assistant.ts";
import { trimLikeEngine } from "~/lib/trim.ts";
import type { AssistantNarrowFrame } from "~/protocol/assistantWire.ts";
import type { StreamState } from "~/protocol/assistant.ts";
import type { ActionLocal } from "./pageActions.ts";
import { plainPhrase } from "./phrase.ts";
import type { Remedy } from "~/protocol/remedy.ts";

/** The page a message was sent with, as its chip shows it. */
export type PageChip = NonNullable<AssistantPageContextEvent["page"]>;

/** A wire turn state, the closed set a `done` frame ends a segment in. */
type WireTurnState = AssistantDoneEvent["state"];

/** Where one turn stands, as the drawer draws it. */
export type TurnPhase =
  /** The question is on its way to the engine. */
  | "sending"
  /** Accepted, and no tool has been called yet. */
  | "thinking"
  /** A tool is running, or the answer is streaming. */
  | "working"
  /** A proposed change waits on the person. */
  | "awaiting_approval"
  /** A plan step's browser run, from its acceptance until it ends: see the file's doc. */
  | "browsing"
  /** An approved change is being applied. */
  | "applying"
  /** An approved change was sent and nobody can say whether it landed. */
  | "unconfirmed"
  /** The engine refused the question before any turn began. */
  | "refused"
  /** Ended: the turn's own final states. */
  | "completed"
  | "stopped"
  | "failed"
  | "interrupted"
  | "expired"
  | "budget_exhausted";

/** The phases a turn never leaves except by a new turn. */
export const ENDED_PHASES: ReadonlySet<TurnPhase> = new Set([
  "refused",
  "completed",
  "stopped",
  "failed",
  "interrupted",
  "expired",
  "budget_exhausted",
]);

/** Whether a turn is still moving: a question in flight, a run, or a change waiting. */
export function isOpen(phase: TurnPhase): boolean {
  return !ENDED_PHASES.has(phase);
}

/** A question the engine refused before it became a turn. */
export interface SendRefusal {
  /** The engine's code: `assistant_busy`, `assistant_turn_running`, `assistant_protocol_mismatch`. */
  code: string;
  /** The sentence a person is shown. */
  sentence: string;
  /** What to do, where the engine said: a model that is not ready names its fix. */
  hint: string | null;
  /** Seconds the engine said to wait, where it said. */
  retryAfterSeconds: number | null;
  /** Where the limit that refused it is raised, for a refusal a limit caused (a spent budget). */
  remedy: Remedy | null;
  /**
   * Whether the question may have landed all the same, which only a refusal
   * the engine wrote rules out: no answer came back, one came that the engine
   * did not write ([RestError.unanswered]), the engine said it cannot tell
   * (`outcome: unknown`), or this tab failed where nothing places the failure
   * before the question left. The conversation is read again for it, after
   * any wait the engine named (`session.ts`), and a read holding its turn
   * drops it ([unsentTail]) and the words it gave back to the box ([takenBy]).
   */
  unknown: boolean;
}

/** What a question sent into a conversation deleted elsewhere is told. */
export const DELETED_REFUSAL: SendRefusal = {
  code: "conversation_deleted",
  sentence: "Your question was not sent: this conversation was deleted.",
  hint: null,
  retryAfterSeconds: null,
  remedy: null,
  unknown: false,
};

/** A proposal's state as the drawer holds it, with what the person's gesture added. */
export interface ProposalLocal {
  /** The page under the drawer moved since the change was prepared. */
  pageMoved: boolean;
  /** Why a page change failed on this screen, in the screen's words. */
  failure: string | null;
  /**
   * Why the person's last decision was refused, or went unanswered, while
   * the card still waits on one; cleared by the next press.
   */
  refusal: DecisionRefusal | null;
}

/** A decision the engine refused, or nobody answered, in the drawer's words. */
export interface DecisionRefusal {
  sentence: string;
  hint: string | null;
}

/**
 * Who or what stopped a turn this tab saw stop: the person's own Stop, a
 * plan taking its step's run back (stopped, walked through, a step made
 * current again), or its conversation deleted, whose turns the engine stops
 * as it clears it.
 */
export type StopCause =
  "you" | "plan_stopped" | "plan_guided" | "step_reopened" | "conversation_deleted";

/** One turn, and everything the drawer draws for it. */
export interface TurnView {
  /** The drawer's own key for it, fixed from the moment it is sent. */
  key: string;
  /** The engine's turn id; empty while the question is on its way. */
  id: string;
  phase: TurnPhase;
  /** The last frame applied. */
  seq: number;
  /** The person's question, as typed. */
  question: string;
  /** The page it was sent with, or null where the person removed it. */
  page: PageChip | null;
  /** The images the person attached to the question. */
  attachments: AssistantFileRef[];
  /**
   * What the question asked for, where this tab sent it: a brief's Try again
   * asks for a brief again. Absent is an ordinary question, and a turn read
   * back from the transcript, which does not say.
   */
  mode?: AssistantTurnMode;
  /** When the person asked, RFC 3339. */
  askedAt: string;
  /**
   * When the turn last answered, RFC 3339: its done frame, or, in a reloaded
   * transcript, its last reply. Null until it has. What the turn's foot says,
   * since a turn that waited minutes on an approval was answered long after
   * it was asked.
   */
  answeredAt: string | null;
  /** The engine's step count while a segment runs. */
  stepsDone: number;
  steps: AssistantStepEvent[];
  /** The assistant's messages in this turn, in order. */
  replies: { id: string; text: string }[];
  cards: AssistantCardEvent[];
  /**
   * The last snapshot left part of the turn out to fit one frame; reopening
   * the conversation reads all of it. Absent for a turn drawn whole.
   */
  cut?: true;
  /** What the person's own gestures added to each proposal, by its id. */
  proposals: Record<string, ProposalLocal>;
  /** The page actions the engine sent, for the page to claim and apply. */
  actions: AssistantActionEvent[];
  /** What became of each page action in this tab, by its id. */
  actionStates: Record<string, ActionLocal>;
  done: AssistantDoneEvent | null;
  error: AssistantErrorEvent | null;
  refusal: SendRefusal | null;
  /** A stop is on its way. */
  stopping: boolean;
  /**
   * Who or what stopped the turn, where this tab sent the stop or saw its
   * conversation deleted; absent otherwise.
   */
  stoppedBy?: StopCause;
  /**
   * The plan step the turn works in the desktop browser, from the request
   * this tab sent or the engine's record of it: the drawer draws the turn
   * inside that step, never as a question of the person's.
   */
  browser?: AssistantTurnBrowser;
  /**
   * For a plan's own question (its runner, or the person's Prepare or Do it),
   * never the person's words: the step it asked about and what for, from the
   * request this tab sent or the engine's record of it.
   */
  asked?: AssistantTurnAsked;
  /**
   * For a question this tab asked: the newest of the engine's turns it drew as
   * it asked, "" for none. Only a turn after it in a read can be the question's
   * own, as the engine keeps a conversation's turns in order, and only one
   * holding the question as the engine records it ([takenIn]).
   */
  askedAfter?: string;
}

/** Why the conversation's stream stopped for good, as the drawer says it. */
export type ConversationFault = "protocol_mismatch" | "malformed" | "refused" | null;

/**
 * A conversation this tab is opening, or could not open: drawn in place of the
 * conversation, so one still on its way is never an empty new one.
 */
export interface Opening {
  /** The conversation asked for. */
  id: string;
  /** `reading` while on its way, `missing` on a 404, `failed` on any other failure. */
  state: "reading" | "missing" | "failed";
  /** Why it could not be read, in the engine's words where it gave them ([NOT_SENT] where not). */
  sentence: string | null;
}

/** What a failed read of a conversation is said as where the engine gave no words for it. */
export const NOT_SENT = "The engine did not send it.";

/** One administrator's compliance read of the conversation (D06). */
export type AuditRead = AssistantTranscript["audit_reads"][number];

/** A conversation as the drawer draws it. */
export interface ConversationView {
  /** The engine's conversation id, or null for a conversation not yet created. */
  id: string | null;
  title: string;
  /** Who read this conversation for compliance, and why, as the engine records it (D06). */
  auditReads: readonly AuditRead[];
  turns: TurnView[];
  stream: StreamState;
  /** When the current outage began (ms), while reconnecting. */
  reconnectingSince: number | null;
  fault: ConversationFault;
  /** The conversation being opened in place of this one, or that could not be. */
  opening: Opening | null;
  /** The conversation was deleted while open here (in another tab, or found gone on a send). */
  deleted: boolean;
  /**
   * Why this conversation, read again, could not be, for a reason no wait
   * clears: what is drawn may be behind until a read answers.
   */
  behind: string | null;
}

/** A conversation nobody has started: the drawer's home. */
export const EMPTY: ConversationView = {
  id: null,
  title: "",
  auditReads: [],
  turns: [],
  stream: "closed",
  reconnectingSince: null,
  fault: null,
  opening: null,
  deleted: false,
  behind: null,
};

/** Every way a conversation moves. */
export type TurnEvent =
  | {
      type: "send";
      key: string;
      text: string;
      page: PageChip | null;
      attachments: AssistantFileRef[];
      mode: AssistantTurnMode;
      at: string;
      browser?: AssistantTurnBrowser;
      asked?: AssistantTurnAsked;
    }
  | { type: "created"; id: string; title: string }
  | { type: "accepted"; key: string; turnId: string; afterSeq: number }
  | { type: "refused"; key: string; refusal: SendRefusal }
  | { type: "withdrawn"; key: string }
  | { type: "frame"; frame: AssistantNarrowFrame }
  | { type: "stream"; state: StreamState; since: number | null }
  | { type: "fault"; fault: Exclude<ConversationFault, null> }
  | { type: "stopping"; turnId: string; cause: StopCause }
  | { type: "stop_failed"; turnId: string }
  | { type: "stopped"; turnId: string; state: WireTurnState }
  | { type: "approve"; proposalId: string }
  | { type: "approval_settled"; proposalId: string; state: AssistantProposalCard["state"] }
  | {
      type: "approval_failed";
      proposalId: string;
      refusal: DecisionRefusal;
      unknown: boolean;
    }
  | { type: "page_moved"; revision: string; revisions: Readonly<Record<string, string>> }
  | { type: "action_local"; actionId: string; local: ActionLocal }
  | { type: "transcript"; transcript: AssistantTranscript }
  | { type: "opening"; id: string }
  | { type: "open_failed"; id: string; missing: boolean; sentence: string | null }
  /** A read of conversation `id` again failed for a reason no wait clears, which `sentence` says. */
  | { type: "reread_failed"; id: string; sentence: string }
  | { type: "renamed"; id: string; title: string }
  | { type: "deleted"; id: string }
  | { type: "reset" };

/** The phase a turn's wire state names. */
export function phaseOf(state: WireTurnState): TurnPhase {
  switch (state) {
    case "running":
      return "working";
    case "waiting_for_approval":
      return "awaiting_approval";
    case "superseded":
      // THE PERSON ASKED THE NEXT QUESTION while this turn waited on a card:
      // its loop is over, and its cards keep their own states (a proposal
      // stays approvable until it expires).
      return "completed";
    default:
      return state;
  }
}

/** The phase a status frame names. */
function statusPhase(state: AssistantStatusEvent["state"]): TurnPhase {
  return state === "waiting_for_approval" ? "awaiting_approval" : state;
}

/** Replace the turn `match` picks with what `change` makes of it. */
function withTurn(
  view: ConversationView,
  match: (turn: TurnView) => boolean,
  change: (turn: TurnView) => TurnView,
): ConversationView {
  let changed = false;
  const turns = view.turns.map((turn) => {
    if (changed || !match(turn)) return turn;
    changed = true;
    return change(turn);
  });
  return changed ? { ...view, turns } : view;
}

/** A proposal card's body, where a card event is one. */
export function proposalOf(card: AssistantCardEvent): AssistantProposalCard | null {
  return card.card.type === "proposal" ? (card.card.proposal ?? null) : null;
}

/** Whether any proposal in the turn still waits on the person: a browser call's never does. */
function waitsOnPerson(turn: TurnView): boolean {
  return turn.cards.some((card) => {
    const proposal = proposalOf(card);
    return proposal?.state === "proposed" && proposal.scope !== "browser";
  });
}

/** What a browser run says while it is at work, wherever it is drawn. */
export const BROWSER_RUN = "Working in your browser";

/** What a browser run says while it waits on the person: a hand-off, or the app asking. */
export const NEEDS_INPUT = "Needs your input";

/** The calls that work the person's desktop browser, a plan step's or a site's they allowed. */
const BROWSER_CALLS: ReadonlySet<string> = new Set([
  "browser_open",
  "browser_use_tab",
  "browser_tabs",
  "browser_read",
  "browser_act",
  "browser_handoff",
  "browser_end",
]);

/** The calls that ask the person, in the app, to let Ask Crewlet use a site or the page in front. */
const SITE_CALLS: ReadonlySet<string> = new Set(["browser_open", "browser_use_tab"]);

/** Whether `tool` asks the person to let Ask Crewlet use a site or the page in front (ADR-0187). */
export function asksForSite(tool: string): boolean {
  return SITE_CALLS.has(tool);
}

/**
 * Whether the drawer offers Stop for `turn`: while the assistant is at work on
 * it, never while it waits on the person (a change to approve, a page handed
 * to them, the app asking about a site), which is answered where it asks.
 */
export function stoppable(turn: TurnView | null): boolean {
  return (
    turn !== null &&
    turn.phase !== "awaiting_approval" &&
    turn.phase !== "unconfirmed" &&
    !(turn.phase === "browsing" && needsInput(turn))
  );
}

/** The calls whose step waits on the person: a page handed to them, or the app asking about a site. */
const ASKING_CALLS: ReadonlySet<string> = new Set(["browser_handoff", ...SITE_CALLS]);

/**
 * Whether a browser run's newest call waits on the person: a page handed to
 * them, or the desktop app asking them to allow a site. The run then needs
 * their input, not their patience.
 */
export function needsInput(turn: Pick<TurnView, "steps">): boolean {
  const last = turn.steps.findLast((s) => BROWSER_CALLS.has(s.tool));
  return last !== undefined && ASKING_CALLS.has(last.tool) && last.state === "waiting";
}

/** Whether `tool` works the person's desktop browser. */
export function isBrowserTool(tool: string): boolean {
  return BROWSER_CALLS.has(tool);
}

/**
 * Whether a step used the person's browser, or is using it now: a call that
 * ran there, never one refused before it ran nor a site the person or the app
 * did not open.
 */
export function usedBrowser(step: Pick<AssistantStepEvent, "tool" | "state">): boolean {
  if (!BROWSER_CALLS.has(step.tool) || step.state === "refused") return false;
  return !SITE_CALLS.has(step.tool) || (step.state !== "failed" && step.state !== "stopped");
}

/**
 * Whether `turn` is a browser run: bound to a plan step's browser by the
 * person's press, or one that asked to use a site in the desktop browser
 * (ADR-0187), from its first browser call that ran or runs.
 */
export function isBrowserRun(turn: Pick<TurnView, "browser" | "steps">): boolean {
  return turn.browser !== undefined || turn.steps.some(usedBrowser);
}

/** The phases a bound turn reads as its one browser run. */
const RUN_PHASES: ReadonlySet<TurnPhase> = new Set([
  "thinking",
  "working",
  "awaiting_approval",
  "browsing",
]);

/**
 * `turn` as its browser run reads: `browsing` while it is bound to a plan
 * step's browser and at work or parked on a browser call, `awaiting_approval`
 * only while a change of its own waits on the person. Any other turn as it is.
 */
function asRun(turn: TurnView): TurnView {
  if (!isBrowserRun(turn) || !RUN_PHASES.has(turn.phase)) return turn;
  const phase: TurnPhase = waitsOnPerson(turn) ? "awaiting_approval" : "browsing";
  return phase === turn.phase ? turn : { ...turn, phase };
}

/** Every bound turn of `view` as its run reads, the same view where none moved. */
function asRuns(view: ConversationView): ConversationView {
  let moved = false;
  const turns = view.turns.map((turn) => {
    const run = asRun(turn);
    moved ||= run !== turn;
    return run;
  });
  return moved ? { ...view, turns } : view;
}

/** Insert or replace by key, keeping arrival order for a new one. */
function upsert<T>(list: readonly T[], item: T, same: (a: T) => boolean): T[] {
  const at = list.findIndex(same);
  if (at < 0) return [...list, item];
  const next = [...list];
  next[at] = item;
  return next;
}

/** One frame applied to its turn; see the file's doc for what each kind does. */
function applyFrame(turn: TurnView, frame: AssistantNarrowFrame): TurnView {
  if (frame.seq <= turn.seq) return turn;
  const next: TurnView = { ...turn, seq: frame.seq };
  const open = isOpen(turn.phase);
  switch (frame.kind) {
    case "conversation":
      return next;
    case "page_context": {
      const used = frame.page_context;
      return { ...next, page: used.used ? (used.page ?? turn.page) : null };
    }
    case "status": {
      const phase = open ? statusPhase(frame.status.state) : turn.phase;
      return { ...next, phase, stepsDone: frame.status.steps_done };
    }
    case "delta": {
      const { message_id, text, restart } = frame.delta;
      const at = next.replies.findIndex((r) => r.id === message_id);
      const replies = [...next.replies];
      if (at < 0) replies.push({ id: message_id, text });
      else replies[at] = { id: message_id, text: restart ? text : replies[at]!.text + text };
      return {
        ...next,
        replies,
        phase: open && turn.phase === "thinking" ? "working" : next.phase,
      };
    }
    case "step": {
      const steps = upsert(next.steps, frame.step, (s) => s.step_id === frame.step.step_id).sort(
        (a, b) => a.index - b.index,
      );
      return {
        ...next,
        steps,
        phase: open && turn.phase === "thinking" ? "working" : next.phase,
      };
    }
    case "card": {
      const cards = upsert(next.cards, frame.card, (c) => c.card_id === frame.card.card_id);
      const proposal = proposalOf(frame.card);
      const waiting =
        open && proposal?.state === "proposed" && turn.phase !== "applying"
          ? "awaiting_approval"
          : next.phase;
      return { ...next, cards, phase: waiting };
    }
    case "action": {
      const actions = [...next.actions, frame.action];
      const applies =
        open &&
        frame.action.name !== ASSISTANT_ACTION_CONTEXT_INVALIDATE &&
        frame.action.confirm === "none";
      return { ...next, actions, phase: applies ? "applying" : next.phase };
    }
    case "done":
      return {
        ...next,
        done: frame.done,
        phase: phaseOf(frame.done.state),
        stopping: false,
        answeredAt: frame.at,
      };
    case "error":
      return {
        ...next,
        error: frame.error,
        phase: open ? "failed" : next.phase,
        answeredAt: open ? frame.at : next.answeredAt,
      };
    case "snapshot": {
      const { messages, steps, cards, cut } = frame.snapshot;
      const asked = messages.find((m) => m.role === "user");
      // A SNAPSHOT REPLACES THE TURN WHOLE, the mark of an earlier cut one
      // included: a later snapshot that fits clears it.
      const { cut: _earlier, ...whole } = next;
      return {
        ...whole,
        attachments: asked?.attachments ?? next.attachments,
        steps: [...steps].sort((a, b) => a.index - b.index),
        cards: [...cards],
        replies: messages
          .filter((m) => m.role === "assistant")
          .map((m) => ({ id: m.id, text: m.text })),
        ...(cut ? { cut: true as const } : {}),
      };
    }
  }
}

/** `view` without question `key` on its way, if it is. */
function withoutSending(view: ConversationView, key: string): ConversationView {
  const turns = view.turns.filter((t) => t.key !== key || t.phase !== "sending");
  return turns.length === view.turns.length ? view : { ...view, turns };
}

/**
 * The questions at the end of `turns` that `read` does not show the engine
 * took: on their way, refused by it, or with an outcome unknown
 * ([SendRefusal.unknown]) that no turn of `read` holds ([takenIn]). One that
 * `read` holds ends the tail, as a question the engine took does.
 */
function unsentTail(turns: readonly TurnView[], read: AssistantTranscript): TurnView[] {
  const taken = takenIn(turns, read);
  let from = turns.length;
  while (from > 0 && notTaken(turns[from - 1]!, taken)) from -= 1;
  return turns.slice(from);
}

/** Whether `turn` is a question the engine has not taken, `taken` naming the ones a read holds. */
function notTaken(turn: TurnView, taken: ReadonlySet<string>): boolean {
  if (turn.id !== "") return false;
  if (turn.phase === "sending") return true;
  if (turn.refusal === null) return false;
  return !turn.refusal.unknown || !taken.has(turn.key);
}

/** One turn of a transcript, as it stands. */
type ReadTurn = AssistantTranscript["turns"][number];

/**
 * The keys of the questions of `turns` whose outcome is unknown that a turn of
 * `read` holds: each claims the first turn after those this tab drew as it
 * asked ([TurnView.askedAfter]) that holds it as the engine records it
 * ([recorded]) and no question asked before it claimed, so of two asked in the
 * same words one turn stands for one. Nothing in a read names a question's
 * request, so a turn asked elsewhere in the same words stands for it too, but
 * never the turn the engine gave another question of `turns` as it took it
 * (asked again from the box, say): that turn is the other question's.
 */
function takenIn(turns: readonly TurnView[], read: AssistantTranscript): Set<string> {
  const claimed = new Set(turns.filter((t) => t.id !== "" && t.key !== t.id).map((t) => t.id));
  const taken = new Set<string>();
  for (const question of turns) {
    if (question.id !== "" || question.refusal?.unknown !== true) continue;
    const after = read.turns.findIndex((t) => t.turn_id === question.askedAfter);
    const own = read.turns
      .slice(after + 1)
      .find((t) => !claimed.has(t.turn_id) && recorded(read, t, question));
    if (own === undefined) continue;
    claimed.add(own.turn_id);
    taken.add(question.key);
  }
  return taken;
}

/**
 * The questions whose outcome is unknown that `read` shows the engine took
 * ([takenIn]): those `view` draws, judged as its transcript drops them
 * ([unsentTail]), then of `others`, asked in the read's conversation, those it
 * draws no longer.
 */
export function takenBy(
  view: ConversationView,
  read: AssistantTranscript,
  others: readonly TurnView[],
): ReadonlySet<string> {
  const drawn = view.id === read.conversation.id ? view.turns : [];
  const keys = new Set(drawn.map((t) => t.key));
  return takenIn([...drawn, ...others.filter((t) => !keys.has(t.key))], read);
}

/**
 * Whether `turn` of `read` holds `question` as the engine records it: a run in
 * the desktop browser by the plan step it works, and a plan's own question by
 * the step it asks about and what for, as the engine words both; the person's
 * by its words ([sameWords]) and its images, each once, as the engine keeps them.
 */
function recorded(read: AssistantTranscript, turn: ReadTurn, question: TurnView): boolean {
  const { browser, asked } = question;
  if (browser !== undefined || turn.browser !== undefined) {
    return turn.browser?.plan_id === browser?.plan_id && turn.browser?.step === browser?.step;
  }
  if (asked !== undefined || turn.asked !== undefined) {
    return (
      turn.asked?.plan_id === asked?.plan_id &&
      turn.asked?.step === asked?.step &&
      turn.asked?.act === asked?.act
    );
  }
  const held = read.messages.find((m) => m.turn_id === turn.turn_id && m.role === "user");
  if (held === undefined || !sameWords(held.text, question.question)) return false;
  const files = held.attachments ?? [];
  const sent = new Set(question.attachments.map((a) => a.file_id));
  return files.length === sent.size && files.every((f) => sent.has(f.file_id));
}

/** A credential the engine redacted from words it recorded: its marker, what it was, and `]`. */
const REDACTED = new RegExp(
  `${ASSISTANT_REDACTION_MARKER.replace(/[[\]\\^$.*+?(){}|]/g, "\\$&")}[^\\]]*\\]`,
);

/**
 * Whether `held`, a question's words as a read holds them, can be `typed`, as
 * this tab sent them: the engine records them trimmed as it trims them
 * ([trimLikeEngine]), each credential in them replaced by its marker
 * ([REDACTED]), which stands for whatever was typed there, at least a character.
 */
function sameWords(held: string, typed: string): boolean {
  const pieces = held.split(REDACTED);
  const words = trimLikeEngine(typed);
  const last = pieces.length - 1;
  if (last === 0) return held === words;
  if (!words.startsWith(pieces[0]!)) return false;
  let at = pieces[0]!.length;
  for (const piece of pieces.slice(1, last)) {
    const found = words.indexOf(piece, at + 1);
    if (found < 0) return false;
    at = found + piece.length;
  }
  return words.endsWith(pieces[last]!) && words.length - pieces[last]!.length > at;
}

/** A turn as a reloaded transcript describes it. */
function fromTranscript(transcript: AssistantTranscript): TurnView[] {
  const order: string[] = [];
  const turns = new Map<string, TurnView>();
  const replyTurn = new Map<string, string>();
  const open = transcript.open_turn;
  // HOW EACH TURN ENDED, as the engine recorded it: a turn stopped or failed
  // before it wrote a word is drawn with its outcome line, as it was live,
  // rather than read as completed and drawn as nothing at all.
  const outcomes = new Map(transcript.turns.map((t) => [t.turn_id, t]));
  for (const message of transcript.messages) {
    let turn = turns.get(message.turn_id);
    if (!turn) {
      order.push(message.turn_id);
      const ended = outcomes.get(message.turn_id);
      turn = {
        key: message.turn_id,
        id: message.turn_id,
        phase:
          open?.turn_id === message.turn_id
            ? phaseOf(open.state)
            : ended
              ? phaseOf(ended.state)
              : "completed",
        seq: open?.turn_id === message.turn_id ? open.after_seq : 0,
        question: "",
        page: null,
        attachments: [],
        askedAt: message.created_at,
        answeredAt: null,
        stepsDone: 0,
        steps: [],
        replies: [],
        cards: [],
        proposals: {},
        actions: [],
        actionStates: {},
        done: null,
        error: open?.turn_id === message.turn_id ? null : (ended?.error ?? null),
        refusal: null,
        stopping: false,
        ...(ended?.browser ? { browser: ended.browser } : {}),
        // THE PLAN'S OWN QUESTION, as the engine recorded it: drawn as the
        // plan's after a reload and in every other view, never as the person's.
        ...(ended?.asked ? { asked: ended.asked } : {}),
      };
      turns.set(message.turn_id, turn);
    }
    if (message.role === "user") {
      turns.set(message.turn_id, {
        ...turn,
        question: message.text,
        page: message.page ?? null,
        attachments: message.attachments ?? [],
        askedAt: message.created_at,
      });
    } else {
      replyTurn.set(message.id, message.turn_id);
      turns.set(message.turn_id, {
        ...turn,
        replies: [...turn.replies, { id: message.id, text: message.text }],
        answeredAt: message.created_at,
      });
    }
  }
  for (const card of transcript.cards) {
    const id = replyTurn.get(card.message_id);
    const turn = id === undefined ? undefined : turns.get(id);
    if (turn) turns.set(turn.id, { ...turn, cards: [...turn.cards, card] });
  }
  // A STEP NAMES ITS TURN where the engine says so; one that does not is not
  // placed under a turn it may not belong to.
  for (const step of transcript.steps) {
    const id = step.turn_id;
    const turn = id === undefined ? undefined : turns.get(id);
    if (turn) {
      turns.set(turn.id, {
        ...turn,
        steps: [...turn.steps, step].sort((a, b) => a.index - b.index),
      });
    }
  }
  return order.map((id) => turns.get(id)!);
}

/** The conversation after `event`. */
export function reduce(view: ConversationView, event: TurnEvent): ConversationView {
  const next = move(view, event);
  return next === view ? view : asRuns(next);
}

/** The conversation after `event`, before a bound turn is read as its run ([asRun]). */
function move(view: ConversationView, event: TurnEvent): ConversationView {
  switch (event.type) {
    case "reset":
      return EMPTY;
    case "created":
      return { ...view, id: event.id, title: event.title };
    case "send":
      return {
        ...view,
        fault: null,
        turns: [
          ...view.turns,
          {
            key: event.key,
            id: "",
            phase: "sending",
            seq: 0,
            question: event.text,
            page: event.page,
            attachments: event.attachments,
            ...(event.mode === "ask" ? {} : { mode: event.mode }),
            askedAt: event.at,
            answeredAt: null,
            stepsDone: 0,
            steps: [],
            replies: [],
            cards: [],
            proposals: {},
            actions: [],
            actionStates: {},
            done: null,
            error: null,
            refusal: null,
            stopping: false,
            ...(event.browser ? { browser: event.browser } : {}),
            ...(event.asked ? { asked: event.asked } : {}),
            askedAfter: view.turns.findLast((t) => t.id !== "")?.id ?? "",
          },
        ],
      };
    case "accepted": {
      // THE QUESTION'S TURN DRAWN ALREADY, by a read the engine answered after
      // taking it: that is the question, as the engine holds it, and the one
      // on its way leaves rather than drawing it twice.
      if (view.turns.some((t) => t.id === event.turnId)) return withoutSending(view, event.key);
      const accepted = withTurn(
        view,
        (t) => t.key === event.key && t.phase === "sending",
        (t) => ({ ...t, id: event.turnId, seq: event.afterSeq, phase: "thinking" }),
      );
      // THE NEXT QUESTION SUPERSEDES A TURN WAITING ON A CARD: its loop is
      // over (the engine records it `superseded`, which this tab hears only
      // if it follows that turn again), and its cards keep their own states,
      // so a proposal in it stays approvable until it expires.
      if (accepted === view) return view;
      // A BROWSER RUN STILL OPEN HERE was parked: a running one would have
      // refused this question.
      const turns = accepted.turns.map((t) =>
        t.key !== event.key && (t.phase === "awaiting_approval" || t.phase === "browsing")
          ? { ...t, phase: "completed" as const }
          : t,
      );
      return { ...accepted, turns };
    }
    case "refused":
      return withTurn(
        view,
        (t) => t.key === event.key && t.phase === "sending",
        (t) => ({ ...t, phase: "refused", refusal: event.refusal }),
      );
    case "withdrawn":
      // A QUESTION THE ENGINE TURNED AWAY FOR AN ANSWER STILL RUNNING leaves the
      // thread: its words wait to go next (`session.ts`'s queue), and a refusal
      // standing for them would draw them twice, once as turned away.
      return withoutSending(view, event.key);
    case "frame": {
      const { frame } = event;
      const withTitle =
        frame.kind === "conversation"
          ? { ...view, id: view.id ?? frame.conversation_id, title: frame.conversation.title }
          : view;
      return withTurn(
        withTitle,
        (t) => t.id === frame.turn_id,
        (t) => applyFrame(t, frame),
      );
    }
    case "stream":
      return {
        ...view,
        stream: event.state,
        reconnectingSince: event.state === "reconnecting" ? event.since : null,
      };
    case "fault":
      return { ...view, fault: event.fault };
    case "stopping":
      return withTurn(
        view,
        (t) => t.id === event.turnId && isOpen(t.phase),
        (t) => ({ ...t, stopping: true, stoppedBy: event.cause }),
      );
    case "stop_failed":
      return withTurn(
        view,
        (t) => t.id === event.turnId,
        (t) => ({ ...t, stopping: false }),
      );
    case "stopped":
      return withTurn(
        view,
        (t) => t.id === event.turnId && isOpen(t.phase),
        (t) => ({ ...t, phase: phaseOf(event.state), stopping: false }),
      );
    case "approve":
      return withProposal(view, event.proposalId, (turn) => {
        // THE NEXT PRESS CLEARS THE LAST REFUSAL: it is about the decision
        // before this one.
        const local = turn.proposals[event.proposalId];
        const proposals = local
          ? { ...turn.proposals, [event.proposalId]: { ...local, refusal: null } }
          : turn.proposals;
        return turn.phase === "awaiting_approval"
          ? { ...turn, proposals, phase: "applying" }
          : { ...turn, proposals };
      });
    case "approval_settled":
      return withProposal(view, event.proposalId, (turn) => {
        const cards = turn.cards.map((card) => {
          const proposal = proposalOf(card);
          if (proposal?.proposal_id !== event.proposalId) return card;
          return { ...card, card: { ...card.card, proposal: { ...proposal, state: event.state } } };
        });
        const settled = { ...turn, cards };
        if (!isOpen(turn.phase)) return settled;
        return { ...settled, phase: waitsOnPerson(settled) ? "awaiting_approval" : "working" };
      });
    case "approval_failed":
      return withProposal(view, event.proposalId, (turn) => ({
        ...turn,
        proposals: {
          ...turn.proposals,
          [event.proposalId]: {
            pageMoved: turn.proposals[event.proposalId]?.pageMoved ?? false,
            failure: turn.proposals[event.proposalId]?.failure ?? null,
            refusal: event.refusal,
          },
        },
        phase: !isOpen(turn.phase)
          ? turn.phase
          : event.unknown
            ? "unconfirmed"
            : waitsOnPerson(turn)
              ? "awaiting_approval"
              : "working",
      }));
    case "action_local":
      return withTurn(
        view,
        (t) => t.actions.some((a) => a.action_id === event.actionId),
        (turn) => actionSettled(turn, event.actionId, event.local),
      );
    case "page_moved":
      return {
        ...view,
        turns: view.turns.map((turn) => {
          if (turn.phase !== "awaiting_approval") return turn;
          const proposals = { ...turn.proposals };
          let moved = false;
          for (const card of turn.cards) {
            const proposal = proposalOf(card);
            // EACH AGAINST ITS ACTION'S OWN REVISION, where the page states
            // one: a change goes stale only when what it depends on moved.
            const now =
              (proposal?.page_action && event.revisions[proposal.page_action.name]) ||
              event.revision;
            if (
              proposal?.scope === "page" &&
              proposal.state === "proposed" &&
              proposal.source_revision !== undefined &&
              proposal.source_revision !== now
            ) {
              proposals[proposal.proposal_id] = {
                failure: proposals[proposal.proposal_id]?.failure ?? null,
                refusal: proposals[proposal.proposal_id]?.refusal ?? null,
                pageMoved: true,
              };
              moved = true;
            }
          }
          return moved ? { ...turn, proposals } : turn;
        }),
      };
    case "transcript": {
      const id = event.transcript.conversation.id;
      // THE QUESTIONS ENDING THE THREAD THAT THE READ DOES NOT SHOW TAKEN stay
      // at the end of the conversation read again: no read holds one it
      // refused, one on its way is its answer's to settle, and a refusal's
      // notice and wait are the box's (`bounce.ts`). One the thread went on
      // past goes, as a reload drops it, and so does one whose outcome is
      // unknown that a turn of the read holds ([takenIn]): kept, it would be
      // drawn twice, once as not sent. Held by none, it was not taken.
      const unsent = view.id === id ? unsentTail(view.turns, event.transcript) : [];
      return {
        id,
        title: event.transcript.conversation.title ?? "",
        auditReads: event.transcript.audit_reads,
        turns: [...fromTranscript(event.transcript), ...unsent],
        stream: "closed",
        reconnectingSince: null,
        fault: null,
        opening: null,
        deleted: false,
        behind: null,
      };
    }
    case "opening":
      // NOTHING OF THE CONVERSATION LEFT is drawn under the one asked for.
      return { ...EMPTY, opening: { id: event.id, state: "reading", sentence: null } };
    case "open_failed":
      return view.opening?.id === event.id
        ? {
            ...view,
            opening: {
              id: event.id,
              state: event.missing ? "missing" : "failed",
              sentence: event.sentence,
            },
          }
        : view;
    case "reread_failed":
      return view.id === event.id ? { ...view, behind: event.sentence } : view;
    case "renamed":
      return view.id === event.id ? { ...view, title: event.title } : view;
    case "deleted":
      if (view.opening?.id === event.id) {
        return { ...view, opening: { id: event.id, state: "missing", sentence: null } };
      }
      if (view.id !== event.id) return view;
      // NOTHING OF A DELETED CONVERSATION IS IN FLIGHT: the engine stopped its
      // turns as it cleared it, and no frame of theirs comes to end them, so
      // an answer at work is drawn stopped, for its conversation's deletion; a
      // question still on its way was not sent.
      return {
        ...view,
        deleted: true,
        behind: null,
        turns: view.turns.map((t) => {
          if (t.phase === "sending") return { ...t, phase: "refused", refusal: DELETED_REFUSAL };
          if (!isOpen(t.phase)) return t;
          return { ...t, phase: "stopped", stopping: false, stoppedBy: "conversation_deleted" };
        }),
      };
  }
}

/** A proposal's state once its page action settled in this tab, or null where the card is the engine's to move. */
const CARD_AFTER: Record<ActionLocal["state"], AssistantProposalCard["state"] | null> = {
  applied: "applied",
  undone: "applied",
  stale: "stale",
  blocked: "failed",
  invalid: "failed",
  no_handler: "failed",
  unconfirmed: "failed",
  // ANOTHER TAB APPLIES IT: the engine's own card frames say what came of it.
  elsewhere: null,
};

/**
 * A turn once one of its page actions settled in this tab: the outcome kept
 * for its receipt, the proposal it applies drawn at its outcome (applied with
 * the receipt, or refused with the screen's sentence), and the turn back to
 * work once nothing is being applied.
 */
function actionSettled(turn: TurnView, actionId: string, local: ActionLocal): TurnView {
  const action = turn.actions.find((a) => a.action_id === actionId);
  const after = CARD_AFTER[local.state];
  const proposalId = action?.proposal_id;
  let next: TurnView = { ...turn, actionStates: { ...turn.actionStates, [actionId]: local } };
  if (proposalId !== undefined && after !== null) {
    const failed = after === "failed";
    next = {
      ...next,
      cards: next.cards.map((card) => {
        const proposal = proposalOf(card);
        if (proposal?.proposal_id !== proposalId) return card;
        const receipt =
          after === "applied" ? { summary: plainPhrase(local.words) } : proposal.receipt;
        return {
          ...card,
          card: {
            ...card.card,
            proposal: { ...proposal, state: after, ...(receipt ? { receipt } : {}) },
          },
        };
      }),
      proposals: failed
        ? {
            ...next.proposals,
            [proposalId]: {
              pageMoved: next.proposals[proposalId]?.pageMoved ?? false,
              failure: local.words,
              refusal: null,
            },
          }
        : next.proposals,
    };
  }
  if (next.phase !== "applying" || local.state === "elsewhere") return next;
  return { ...next, phase: waitsOnPerson(next) ? "awaiting_approval" : "working" };
}

/** Change the turn holding a proposal. */
function withProposal(
  view: ConversationView,
  proposalId: string,
  change: (turn: TurnView) => TurnView,
): ConversationView {
  return withTurn(
    view,
    (t) => t.cards.some((card) => proposalOf(card)?.proposal_id === proposalId),
    change,
  );
}

/**
 * The turn that is still moving, if any: the last one, while it is open. A
 * refusal is an answer to a request, never a turn, so one drawn after an
 * answer still running never hides it: the answer keeps its Stop, and nothing
 * waiting for it to end is sent into it.
 */
export function openTurn(view: ConversationView): TurnView | null {
  const last = view.turns.findLast((t) => t.phase !== "refused");
  return last && isOpen(last.phase) ? last : null;
}

/** Where the conversation stands, as the Ask button says it while the drawer is closed. */
export function activityOf(view: ConversationView): "idle" | "working" | "waiting" {
  const turn = openTurn(view);
  if (!turn) return "idle";
  return turn.phase === "awaiting_approval" ? "waiting" : "working";
}
