/**
 * The open conversation, and everything that moves it: the one store the
 * drawer draws from.
 *
 * MODULE STATE, NOT THE DRAWER'S: a reader who closes the drawer mid turn has
 * an answer still coming, and the Ask button says so (`../status.ts`). So the
 * conversation, its stream and its turn outlive the drawer's component, and
 * the drawer is a view of this store. A page reload starts it again from the
 * tab's record (`../tab.ts`) and the engine's transcript.
 *
 * EVERY MOVE IS A [reduce] EVENT (`turn.ts`): the person's gestures dispatch
 * one, and so does every answer and frame, so the state is the reducer's and
 * this module only runs its effects: a request, a stream, a floor raised.
 *
 * WHAT A WRITE THE ASSISTANT MADE MOVED reaches every screen: the engine's
 * `context.invalidate` action names the domain and the position its write
 * landed at, where its answer named one, and arrives for every write that
 * landed. The tab's read floor rises to the position, exactly as a button's
 * own write raises it, and every live read asks again
 * (`protocol/session.ts`'s EVERY_QUESTION), so the page under the drawer
 * reads its own change whichever route made it.
 *
 * A PAGE ACTION the stream carries is taken here, once per tab, by the
 * claim, apply and report flow (`pageActions.ts`): this module knows which
 * changes this tab approved and which questions it asked, which is what
 * decides whether this tab is the one to apply it.
 *
 * A MESSAGE THE PERSON SENDS WHILE AN ANSWER IS AT WORK IS KEPT, never posted
 * into it: the engine runs one turn per conversation and refuses a second
 * (`409 assistant_turn_running`), and the refusal used to stand after the
 * running turn, so the thread read as idle and the words were lost once
 * anything else was sent. The message waits here as the conversation's next
 * one ([QueuedMessage]) and goes through [send] once no answer is open, with
 * the authority of a message sent then: it never approves, declines or stops
 * anything, so an approval the turn holds is still the person's to give.
 */

import { useSyncExternalStore } from "react";
import {
  ASSISTANT_ACTION_CONTEXT_INVALIDATE,
  type AssistantDoneEvent,
  type AssistantErrorCode,
  type AssistantFileRef,
  type AssistantProposalAnswer,
  type AssistantProposalCard,
  type AssistantProposalDecision,
  type AssistantStepEvent,
  type AssistantTranscript,
  ASSISTANT_PLAN_ASK_QUESTIONS,
  type AssistantBrowserRequest,
  type AssistantPlanStepRequest,
  type AssistantTurnAsked,
  type AssistantTurnBrowser,
  type AssistantTurnMode,
  ASSISTANT_ATTACHMENTS_PER_TURN,
  ASSISTANT_HELD_FILES_MAX,
  type AssistantHeldFile,
} from "~/contract/assistant.ts";
import { SESSION_QUERIES } from "~/contract/domains.ts";
import {
  call,
  openTurnStream,
  versioned,
  type StreamStop,
  type TurnStream,
} from "~/protocol/assistant.ts";
import {
  assistantEventId,
  narrowCard,
  questionFits,
  type AssistantNarrowFrame,
} from "~/protocol/assistantWire.ts";
import { newActOpID } from "~/protocol/act.ts";
import { askedIn, planCards, planFrame, proposalMoved } from "./planFill.ts";
import {
  engineWaitMs,
  isAbort,
  pathSegment,
  readThroughWaits,
  RestError,
} from "~/protocol/rest.ts";
import { rereadViewer } from "~/lib/viewer.ts";
import { oneLine } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { EVERY_QUESTION, session as floors, type SessionDomain } from "~/protocol/session.ts";
import { writeFailed } from "~/protocol/writeOutcome.ts";
import { setAssistantActivity } from "../status.ts";
import { CONVERSATION_ID, writeTab } from "../tab.ts";
import { pageSnapshot, undoPageAction, type PageSnapshot } from "../context.ts";
import { withView } from "../view.ts";
import { endScopesOf, isBrowserCall, takeBrowserAction } from "./browserActions.ts";
import {
  bindTurn,
  endScope,
  noteConfirmed,
  scopesBesides,
  unconfirmedOf,
} from "~/lib/desktop/scopes.ts";
import { hasDesktop } from "~/lib/desktop/desktop.ts";
import { browserContextNow } from "./browserContext.ts";
import { filesOf } from "~/lib/desktop/handoff.ts";
import { takeAction } from "./pageActions.ts";
import { emit } from "../bus.ts";
import { openInApp } from "./openInApp.ts";
import { createDraftBox, type DraftBox } from "./AskComposer.tsx";
import {
  DELETED_REFUSAL,
  EMPTY,
  NOT_SENT,
  activityOf,
  isOpen,
  openTurn,
  reduce,
  stoppable,
  takenBy,
  type ConversationView,
  type DecisionRefusal,
  type SendRefusal,
  type StopCause,
  type TurnEvent,
  type TurnView,
} from "./turn.ts";

let view: ConversationView = EMPTY;
let stream: TurnStream | null = null;

/**
 * The streams of earlier turns followed beside the conversation's own: a
 * decision on a card of a turn the next question superseded resumes nothing,
 * and its receipt arrives on that turn's stream, which is read here rather
 * than in place of the turn now running.
 */
const asides = new Set<TurnStream>();

/** End every stream this tab reads: the conversation's and the asides. */
function closeStreams(): void {
  stream?.close();
  stream = null;
  for (const aside of asides) aside.close();
  asides.clear();
}
/** The drawer's unsent question, kept across a close for the conversation it resumes. */
export const drawerDraft: DraftBox = createDraftBox();

/** Bumped by every gesture that replaces the conversation, so a late answer for the last one is dropped. */
let generation = 0;

/**
 * Stamps, in the order they happened, each read of the conversation sent,
 * each question of this tab's the engine took and each move another tab told
 * of it while it was being opened: an answer or a refusal is weighed by when
 * its read was sent, never by when it came back ([reread]).
 */
let stamped = 0;

/** The stamp of the newest read of the shown conversation sent: only that read is weighed. */
let newestRead = 0;

/** This tab's newest question the engine took in the shown conversation, stamped as it was. */
let ownQuestion: { turn: string; at: number } | null = null;

/** The stamp of the newest move another tab told of the conversation while it was being opened. */
let movedWhileOpening = 0;

/**
 * The wait the engine named for the conversation's last read, and who waits
 * on it ([readAgainAt]): a reread's, or an opening's. ITS [generation]'S
 * ALONE: whatever begins the next drops it ([supersede]), as does a newer
 * move, which reads at once ([reread]). Neither the panel closing nor the tab
 * hidden stops it, as neither stops the conversation's stream.
 */
let due: { timer: ReturnType<typeof setTimeout>; out: (ran: boolean) => void } | null = null;

/**
 * The reads due once the wait the engine named on a question that may have
 * landed is out ([readForQuestion]). Apart from the read [due], which a newer
 * read drops: one made inside the wait may come before the question lands,
 * so it stands in for none of these. ITS [generation]'S ALONE, as [due] is.
 */
const landing = new Set<ReturnType<typeof setTimeout>>();

/** Begin the conversation's next [generation], dropping what its reads stood at and every read due. */
function supersede(): number {
  generation += 1;
  ownQuestion = null;
  movedWhileOpening = 0;
  reachedNote = null;
  dropDue();
  for (const timer of landing) clearTimeout(timer);
  landing.clear();
  return generation;
}

/** Drop the read [due], if one is: whoever waits on it hears it will not be made. */
function dropDue(): void {
  const was = due;
  due = null;
  if (was === null) return;
  clearTimeout(was.timer);
  was.out(false);
}

/**
 * Wait out `ms`, a wait the engine named for a read of the conversation, as
 * the read [due]: true once it is out, false where something dropped it first.
 */
function readAgainAt(ms: number): Promise<boolean> {
  dropDue();
  return new Promise((out) => {
    const timer = setTimeout(() => {
      due = null;
      out(true);
    }, ms);
    due = { timer, out };
  });
}
const listeners = new Set<() => void>();

/** The busy flag last kept in the tab, so it is written only as it changes. */
let keptBusy: boolean | null = null;

function dispatch(event: TurnEvent): void {
  view = reduce(view, event);
  const activity = activityOf(view);
  setAssistantActivity(activity);
  const busy = activity !== "idle";
  if (busy !== keptBusy) {
    keptBusy = busy;
    writeTab({ busy });
  }
  for (const listener of listeners) listener();
  settle();
}

function subscribe(listener: () => void): () => void {
  // A TAB SHOWING A CONVERSATION hears what the others tell of it.
  tabs();
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/**
 * WHAT ONE TAB TELLS THE OTHERS: a conversation moved or was deleted, as an id
 * and a word, never content; what was said is read under the reader's session.
 */
type Told =
  | { kind: "moved"; conversation: string; turn?: string }
  | { kind: "deleted"; conversation: string };

const CHANNEL = "crewlet-assistant-conversations";
let channel: BroadcastChannel | null = null;
/** Bumped by every move another tab tells of, and by a rename here: a list reads again on it. */
let movedElsewhere = 0;
const movedListeners = new Set<() => void>();

function listMoved(): void {
  movedElsewhere += 1;
  for (const listener of movedListeners) listener();
}

/** This tab's channel to the others, opened on first use where the browser has one. */
function tabs(): BroadcastChannel | null {
  if (channel === null && typeof BroadcastChannel !== "undefined") {
    channel = new BroadcastChannel(CHANNEL);
    channel.onmessage = (event: MessageEvent<unknown>) => heard(event.data);
  }
  return channel;
}

/** Tell every other tab of this browser that a conversation moved or was deleted. */
function tell(told: Told): void {
  tabs()?.postMessage(told);
}

/** What another tab told, read as a [Told] or dropped. */
function toldOf(data: unknown): Told | null {
  if (typeof data !== "object" || data === null) return null;
  const { kind, conversation: id, turn } = data as Record<string, unknown>;
  if (typeof id !== "string" || !CONVERSATION_ID.test(id)) return null;
  if (kind === "deleted") return { kind, conversation: id };
  if (kind !== "moved") return null;
  return typeof turn === "string" ? { kind, conversation: id, turn } : { kind, conversation: id };
}

function heard(data: unknown): void {
  const told = toldOf(data);
  if (told === null) return;
  listMoved();
  if (told.kind === "deleted") {
    queues.delete(told.conversation);
    if (view.id !== told.conversation && view.opening?.id !== told.conversation) return;
    gone(told.conversation);
    return;
  }
  // A CONVERSATION BEING OPENED is read again once drawn, where it moved after
  // the read it is drawn from was sent ([openConversation]).
  if (view.opening?.id === told.conversation && view.opening.state === "reading") {
    movedWhileOpening = ++stamped;
    return;
  }
  if (view.id !== told.conversation || !behind(told.turn)) return;
  void reread(told.conversation);
}

/**
 * Whether this tab missed what another says moved: a turn it does not hold, or
 * holds open with no stream reading it.
 */
function behind(turn: string | undefined): boolean {
  if (turn === undefined) return true;
  const held = view.turns.find((t) => t.id === turn);
  if (held === undefined) return true;
  return isOpen(held.phase) && view.stream === "closed";
}

/**
 * Read shown conversation `id` again from the engine, now: another tab moved
 * it, the engine refused a question for an answer this tab does not show,
 * the wait it named for the last read is out ([rereadFailed]), or a question
 * may have landed ([readForQuestion]). ONLY THE NEWEST READ SENT IS WEIGHED,
 * as the REST loader's newer read is, and a wait named for an earlier read
 * goes, never one named on a question. ITS ANSWER IS DRAWN, the
 * running turn followed from it in place of the conversation's stream, which
 * goes on until then, as an earlier turn's receipt read beside it goes on
 * after ([asides]); an answer sent before this tab's own question was taken
 * that lacks it is read again instead, as drawing it would drop that question
 * and its stream.
 */
async function reread(id: string): Promise<void> {
  dropDue();
  const mine = generation;
  const at = ++stamped;
  newestRead = at;
  let transcript: AssistantTranscript;
  try {
    transcript = await call("GET /assistant/conversations/{id}", null, { id });
  } catch (err) {
    if (mine !== generation || at !== newestRead) return;
    // GONE ONLY WHERE THE ENGINE SAYS SO: a gateway's 404 is no word about the
    // conversation ([RestError.unanswered]).
    if (err instanceof RestError && err.status === 404 && !err.unanswered) {
      gone(id);
      return;
    }
    rereadFailed(id, err);
    return;
  }
  if (mine !== generation || at !== newestRead) return;
  const own = ownQuestion;
  if (own !== null && own.at > at && !transcript.turns.some((t) => t.turn_id === own.turn)) {
    await reread(id);
    return;
  }
  stream?.close();
  stream = null;
  shown(transcript);
}

/**
 * Read shown conversation `id` for a question whose outcome is unknown
 * ([SendRefusal.unknown]): once `wait`, the wait the engine named on it, is
 * out, whatever was read meanwhile ([landing]), and at once where it named
 * none ([reread]).
 */
function readForQuestion(id: string, wait: number | null): void {
  if (wait === null) {
    void reread(id);
    return;
  }
  const timer = setTimeout(() => {
    landing.delete(timer);
    void reread(id);
  }, wait);
  landing.add(timer);
}

/**
 * A read of shown conversation `id` that `err` failed. WHERE THE ENGINE
 * NAMED A WAIT it is read again once that is out ([readAgainAt]), quietly, as
 * the loader's hinted retry is (`lib/useRest.ts`): what is drawn, and what
 * was said of an earlier failure, stand meanwhile. Any other failure is said
 * under the conversation in the engine's words ([openFailure]) until a read
 * answers, and ends the wait a refused message held for the read
 * ([readLanded]), as the read made again does once it lands.
 */
function rereadFailed(id: string, err: unknown): void {
  const wait = engineWaitMs(err);
  if (wait !== null) {
    void readAgainAt(wait).then((ran) => {
      if (ran) void reread(id);
    });
    return;
  }
  readLanded(id);
  dispatch({ type: "reread_failed", id, sentence: openFailure(err).sentence ?? NOT_SENT });
}

/**
 * Conversation `id`, shown or being opened, is gone, as another tab told or
 * a read or question of this tab's found: said so, its queued message and
 * the read due dropped, no read of it sent before weighed, and none of its
 * streams followed. The scopes of its turns end here, as no frame of theirs
 * comes to end them: the engine stops the turns of a conversation it clears.
 */
function gone(id: string): void {
  queues.delete(id);
  supersede();
  closeStreams();
  endScopesBesides({ conversation: null });
  dispatch({ type: "deleted", id });
}

/** How many moves other tabs told of, and renames here: a value a list of conversations reads again on. */
export function useMovedElsewhere(): number {
  return useSyncExternalStore(
    (listener) => {
      tabs();
      movedListeners.add(listener);
      return () => {
        movedListeners.delete(listener);
      };
    },
    () => movedElsewhere,
    () => 0,
  );
}

/** The conversation now. */
export function conversation(): ConversationView {
  return view;
}

/** The conversation, as a value the drawer re-renders on. */
export function useConversation(): ConversationView {
  return useSyncExternalStore(subscribe, conversation, () => EMPTY);
}

/** What a refusal of a question says to the person, from the engine's answer. */
export function sendRefusalOf(err: RestError): SendRefusal {
  // NOT THE ENGINE'S ANSWER ([RestError.unanswered]): a gateway's body and
  // headers are not its word, so they name no code, wait, hint or remedy of
  // its, and nothing holds the box or asks for access on them.
  if (err.unanswered) {
    return {
      code: "",
      sentence: refusalWords(err),
      hint: null,
      retryAfterSeconds: null,
      remedy: null,
      unknown: true,
    };
  }
  // THE WAIT THE ENGINE NAMED, on a 429 (the person's question limit) or a
  // 503 (no model answering, or a condition of the node a wait clears): a
  // countdown the person can read, never a guess.
  const retry = err.retryAfterSeconds;
  return {
    code: err.code,
    sentence: refusalWords(err),
    hint: err.code === "assistant_model_not_ready" && err.hint !== "" ? err.hint : null,
    retryAfterSeconds: typeof retry === "number" && retry > 0 ? Math.ceil(retry) : null,
    remedy: err.code === "budget_exhausted" ? err.remedy : null,
    // A WRITE THE ENGINE CANNOT ACCOUNT FOR is no refusal: it may have landed.
    unknown: err.body.outcome === "unknown",
  };
}

/**
 * The engine's own words for a CONDITION of the node, or null for any other
 * refusal: a `503 unavailable` carrying a `detail` the engine wrote for the
 * person, which says what happened and what to do in step with the answer's
 * `Retry-After` (a log at its byte ceiling says who makes room, and asks for
 * no wait). The code's own sentence beside it says only whether waiting
 * helps. A write whose outcome is unknown is no condition: its `detail` is
 * written for a program, which sends the same key again. Nor is an answer the
 * engine did not write ([RestError.unanswered]): a gateway's JSON names a code
 * and a detail of its own, which say nothing of the node.
 */
export function conditionWords(err: RestError): string | null {
  return !err.unanswered &&
    err.code === "unavailable" &&
    err.body.outcome !== "unknown" &&
    err.detail !== ""
    ? err.detail
    : null;
}

/** The sentence for a question the engine would not take. */
function refusalWords(err: RestError): string {
  if (err.unanswered) return "The question could not be sent. Check your connection and try again.";
  switch (err.code) {
    case "assistant_busy":
      return "Question limit reached.";
    case "assistant_turn_running":
      return "An answer is still running in this conversation. Wait for it to finish.";
    case "assistant_protocol_mismatch":
      return "Crewlet was updated. Reload the page to keep asking.";
    case "assistant_unavailable":
      // THE ENGINE'S OWN SENTENCE, which says waiting won't change it: the
      // engine answers this code for a reason of the assistant's own (a model
      // chain it can't build, a node shutting down) with no `Retry-After`. A
      // fixed "Try again in a moment" told the person the opposite of the
      // answer it was drawn over.
      return err.sentence || "Ask Crewlet can't answer here.";
    case "assistant_model_not_ready":
      // THE ENGINE'S OWN SENTENCE for the model's state (signed out, its plan
      // spent), the one a failed answer would have carried.
      return err.detail || err.sentence;
    case "budget_exhausted":
      // WHOSE CEILING, by the remedy the engine named: a person's own is
      // theirs to have raised, and the company's binds everybody.
      return err.remedy?.setting === "assistant_token_budget"
        ? "Your own Ask Crewlet budget for this window is spent."
        : "The company's token budget for this window is spent.";
    default:
      return (
        conditionWords(err) ?? (err.sentence || err.detail || "The engine refused the question.")
      );
  }
}

/** The turn error codes a model failure ends a turn with. */
const MODEL_FAILURES: ReadonlySet<AssistantErrorCode> = new Set([
  "model_signed_out",
  "model_busy",
  "model_timeout",
  "model_unavailable",
]);

/**
 * A turn the model failed asks the viewer again, so the drawer's notice (a
 * model signed out, a plan spent) is drawn before the reader asks again.
 */
function modelFailed(frame: AssistantNarrowFrame): void {
  if (frame.kind === "error" && MODEL_FAILURES.has(frame.error.code)) rereadViewer();
}

/**
 * A write the engine says landed: the tab's read floor raised to it where it
 * names a domain a read waits on, and every live read asked again.
 */
function invalidated(frame: AssistantNarrowFrame): void {
  if (frame.kind !== "action" || frame.action.name !== ASSISTANT_ACTION_CONTEXT_INVALIDATE) return;
  const write = frame.action.invalidate;
  if (!write) return;
  const domain = Object.hasOwn(SESSION_QUERIES, write.domain)
    ? (write.domain as SessionDomain)
    : null;
  floors.written(domain, write.position === "" ? null : write.position, [EVERY_QUESTION]);
  for (const l of writtenListeners) l();
}

/** Who hears that a write the engine made for this person landed: a plan, which reads again. */
const writtenListeners = new Set<() => void>();

/** Hear every write that lands; the answer stops hearing. */
export function onWritten(listener: () => void): () => void {
  writtenListeners.add(listener);
  return () => writtenListeners.delete(listener);
}

/** Who hears that a turn of this conversation ended: a plan, whose steps the turn may have moved. */
const doneListeners = new Set<() => void>();

/** Hear every turn of the open conversation end; the answer stops hearing. */
export function onTurnDone(listener: () => void): () => void {
  doneListeners.add(listener);
  return () => doneListeners.delete(listener);
}

/** The turns this tab asked, so a page action answering one of them is this tab's to apply. */
const asked = new Set<string>();

/** The cards whose place this tab opened: pressed, asked for, or approved. */
let opened: ReadonlySet<string> = new Set();
const openedListeners = new Set<() => void>();

/** Mark a card's place as opened beside the conversation. */
export function markOpened(cardId: string): void {
  if (opened.has(cardId)) return;
  opened = new Set(opened).add(cardId);
  for (const listener of openedListeners) listener();
}

function subscribeOpened(listener: () => void): () => void {
  openedListeners.add(listener);
  return () => {
    openedListeners.delete(listener);
  };
}

/** The cards whose place this tab opened. */
export function useOpenedCards(): ReadonlySet<string> {
  return useSyncExternalStore(
    subscribeOpened,
    () => opened,
    () => opened,
  );
}

/**
 * Where a card takes the person with no press of its own, or null: a place
 * their own question asked for (a card the engine marked `asked`, permitted, on
 * a turn this tab asked), or the one a change they approved in this tab leads to
 * (its receipt's `open`, which its approve button named).
 */
function leadsTo(turnId: string, card: ReturnType<typeof narrowCard>): string | null {
  if (card?.type === "open_in_app") {
    const { link, permitted, asked: wanted } = card.open_in_app;
    return permitted && wanted && asked.has(turnId) ? link.href : null;
  }
  if (card?.type === "proposal" && approvals.has(card.proposal.proposal_id)) {
    return card.proposal.receipt?.open?.href ?? null;
  }
  return null;
}

/**
 * Take the person, once, where a card leads ([leadsTo]), one of this
 * dashboard's own pages. Any other card waits for their press, and a card read
 * again (a reload, another tab) never opens.
 */
function goWhereItLeads(frame: AssistantNarrowFrame): void {
  if (frame.kind !== "card" || opened.has(frame.card.card_id)) return;
  const href = leadsTo(frame.turn_id, narrowCard(frame.card.card));
  const target = href === null ? null : openInApp(href);
  if (!target) return;
  markOpened(frame.card.card_id);
  emit("assistant.navigation.open", { path: target.path, query: target.query, mode: "here" });
}

/** Claim, apply and report a page action the stream carried, if this tab is the one to. */
function pageAction(frame: AssistantNarrowFrame): void {
  if (frame.kind !== "action" || frame.action.name === ASSISTANT_ACTION_CONTEXT_INVALIDATE) return;
  const action = frame.action;
  if (isBrowserCall(action.name)) {
    // A CALL OF THE DESKTOP BROWSER is the app's to run, never the screen's
    // (`browserActions.ts`); its report resumes the turn as a page's does.
    void takeBrowserAction(action, {
      turn: {
        conversation: frame.conversation_id,
        turn: frame.turn_id,
        step: waitingStep(frame.turn_id),
      },
    }).then((reported) => {
      // THE TURN IS READ AGAIN wherever this tab still follows it, its
      // conversation read again meanwhile included, and that read decides a
      // report nobody answered. Where the tab follows the turn no more, its
      // noted scopes end now, unless the conversation is opening again,
      // whose read decides them.
      if (reported && !rejoin(frame.turn_id) && view.opening?.id !== frame.conversation_id) {
        endUnconfirmed(frame.turn_id);
      }
    });
    return;
  }
  const mine =
    asked.has(frame.turn_id) ||
    (action.proposal_id !== undefined && approvals.has(action.proposal_id));
  void takeAction(action, mine, {
    // A SCREEN READ has no receipt: the turn's step says it read the screen.
    settle: (local) => {
      if (action.confirm !== "read") {
        dispatch({ type: "action_local", actionId: action.action_id, local });
      }
    },
  }).then((reported) => {
    // THE TURN RESUMES ONLY ONCE THE PAGE HAS REPORTED, and the stream that
    // carried the action may already have closed on the parked turn, so the
    // tab that reported it reads the turn again from where it was, wherever
    // it still follows the turn, its conversation read again meanwhile
    // included. Only that tab, once: a replayed frame of an action already
    // taken reads nothing.
    if (reported) rejoin(frame.turn_id);
  });
}

/**
 * The stream stopped for good: what the drawer says about it. A refusal is the
 * protocol's moving on only where the engine said so: a gateway's JSON naming
 * the code is no word of the engine's ([RestError.unanswered]).
 */
function stopped(reason: StreamStop): TurnEvent {
  switch (reason.code) {
    case "protocol_mismatch":
      return { type: "fault", fault: "protocol_mismatch" };
    case "refused":
      return {
        type: "fault",
        fault:
          !reason.error.unanswered && reason.error.code === "assistant_protocol_mismatch"
            ? "protocol_mismatch"
            : "refused",
      };
    default:
      return { type: "fault", fault: "malformed" };
  }
}

/** Where the files `conversation`'s plan steps downloaded are now, as a question reports it. */
function heldReport(conversation: string): { held_files?: AssistantHeldFile[] } {
  const files = filesOf(conversation)
    .slice(-ASSISTANT_HELD_FILES_MAX)
    .map((f): AssistantHeldFile =>
      f.where.at === "app"
        ? {
            plan_id: f.plan,
            step: f.step,
            where: "app",
            until: new Date(f.where.until).toISOString(),
          }
        : { plan_id: f.plan, step: f.step, where: "downloads" },
    );
  return files.length > 0 ? { held_files: files } : {};
}

/** Read `turn` at `streamUrl`, resuming after `lastEventId` where one is held. */
function follow(turn: string, streamUrl: string, lastEventId: string | undefined): void {
  stream?.close();
  stream = read(turn, streamUrl, lastEventId, true);
}

/**
 * Read an earlier turn's stream beside the conversation's own, until it ends.
 * Its frames reduce as any turn's do; the connection state the drawer shows
 * stays the running turn's.
 */
function followAside(turn: string, streamUrl: string, lastEventId: string | undefined): void {
  const aside = read(turn, streamUrl, lastEventId, false, () => asides.delete(aside));
  asides.add(aside);
}

/**
 * The step `turn` waits on in this tab's view, "" where it shows none: a turn
 * waits on one call at a time, and the engine ends that call's step `waiting`
 * before it sends the call.
 */
function waitingStep(turn: string): string {
  const held = view.turns.find((t) => t.id === turn);
  return held?.steps.findLast((s) => s.state === "waiting")?.step_id ?? "";
}

/** Step `step` of `turn` as this tab's view holds it: its frames, snapshot or transcript. */
function stepState(turn: string, step: string): AssistantStepEvent["state"] | undefined {
  return view.turns.find((t) => t.id === turn)?.steps.find((s) => s.step_id === step)?.state;
}

/** End the scopes of `turn` whose report nobody answered: no read of this tab's will decide them. */
function endUnconfirmed(turn: string): void {
  for (const { scopeId } of unconfirmedOf(turn)) void endScope(scopeId);
}

/** One turn stream, its frames dispatched while this conversation is open. */
function read(
  turn: string,
  streamUrl: string,
  lastEventId: string | undefined,
  own: boolean,
  closed?: () => void,
): TurnStream {
  const mine = generation;
  const live = (event: TurnEvent) => {
    if (mine === generation) dispatch(event);
  };
  // A REPORT NOBODY ANSWERED, noted before this read opened, is this read's
  // to decide (ADR-0186) by its call's step, which the engine moves out of
  // `waiting` only as it resumes the turn past the call or ends it: the step
  // moved on in the view (by a frame, a snapshot or the transcript the read
  // opened from) is the engine having taken the report, and the step goes
  // on. The engine's word that nothing follows (its 204, or a body that ends
  // after a done) with the step still waiting is the turn where the call
  // left it, unseen here once it lapses, and a read refused for good is a
  // turn this tab no longer follows: both end the scope. A read the tab
  // closes itself decides nothing, nor does one that never shows the step.
  const undecided = new Map(unconfirmedOf(turn).map((n) => [n.scopeId, n.step]));
  const movedOn = () => {
    for (const [scopeId, step] of undecided) {
      const state = stepState(turn, step);
      if (state === undefined || state === "waiting") continue;
      noteConfirmed(scopeId, step);
      undecided.delete(scopeId);
    }
  };
  movedOn();
  const endUndecided = (refused: boolean) => {
    if (mine !== generation || undecided.size === 0) return;
    const still = new Map(unconfirmedOf(turn).map((n) => [n.scopeId, n.step]));
    for (const [scopeId, step] of undecided) {
      if (still.get(scopeId) !== step) continue;
      if (refused || stepState(turn, step) === "waiting") void endScope(scopeId);
    }
    undecided.clear();
  };
  return openTurnStream(
    streamUrl,
    {
      frame: (frame) => {
        if (mine !== generation) return;
        invalidated(frame);
        planFrame(frame);
        dispatch({ type: "frame", frame });
        movedOn();
        pageAction(frame);
        goWhereItLeads(frame);
        modelFailed(frame);
        if (frame.kind === "done") for (const l of doneListeners) l();
        // THE APP'S BROWSER STOPS WITH THE TURN, however it ended: answered,
        // failed, expired or stopped in any tab.
        if (frame.kind === "done" && turnOver(frame.done.state)) void endScopesOf(frame.turn_id);
        if (own && (frame.kind === "done" || frame.kind === "error")) {
          tell({ kind: "moved", conversation: frame.conversation_id, turn: frame.turn_id });
        }
      },
      state: (state, since) => {
        if (own) live({ type: "stream", state, since });
        if (state === "closed") closed?.();
      },
      stop: (reason) => {
        endUndecided(true);
        if (own) live(stopped(reason));
      },
      ended: () => endUndecided(false),
    },
    lastEventId === undefined ? {} : { lastEventId },
  );
}

/**
 * The conversation being created, shared by everything that needs one at
 * once: an image attached and a question sent before the first answer came
 * back are one new conversation, never two.
 */
let creating: { generation: number; id: Promise<string> } | null = null;

/** Make the conversation a question will be asked in, if there is none yet. */
async function ensureConversation(): Promise<string> {
  if (view.id !== null) return view.id;
  if (creating !== null && creating.generation === generation) return creating.id;
  const mine = generation;
  const id = (async () => {
    const created = await call("POST /assistant/conversations", versioned);
    if (mine === generation) {
      rekey(created.conversation.id);
      dispatch({
        type: "created",
        id: created.conversation.id,
        title: created.conversation.title ?? "",
      });
      writeTab({ conversation: created.conversation.id });
      tell({ kind: "moved", conversation: created.conversation.id });
    }
    return created.conversation.id;
  })();
  creating = { generation: mine, id };
  try {
    return await id;
  } finally {
    if (creating?.id === id) creating = null;
  }
}

/** An image uploaded for the next question, and the conversation it was stored in. */
export interface UploadedAttachment {
  conversationId: string;
  file: AssistantFileRef;
}

/**
 * Upload an image the person attached, at once, to the conversation the next
 * question is asked in (made now if there is none yet). Sent under its own
 * operation key through the same request path as every other assistant
 * write, so a step-up, a retry and a refusal are handled as theirs are; a
 * refusal rejects with the engine's `RestError`.
 */
export async function uploadAttachment(
  file: File,
  signal?: AbortSignal,
): Promise<UploadedAttachment> {
  const conversationId = await ensureConversation();
  const stored = await call("POST /assistant/conversations/{id}/files", file, {
    id: conversationId,
    query: { name: file.name },
    opKey: newActOpID(),
    ...(signal ? { signal } : {}),
  });
  return { conversationId, file: stored.file };
}

/**
 * Ask `text`, with the page attached where the person left it attached.
 * Each send is a new question under its own operation key, minted here and
 * kept as the turn's key in the drawer: "Try again" after a failure asks
 * again rather than replaying the turn that failed, which the same key would
 * answer. A question whose answer was lost and is sent again cannot run
 * twice, since a conversation holds one running turn (409
 * `assistant_turn_running`). Answers the refusal of a question turned away
 * unsent, null for one sent. `planStep` is a plan's own question about one
 * of its steps, which the engine words: its request, and the step as the
 * engine records it, which tells its turn in a read ([TurnView.asked]). The
 * person's own message goes through [ask], which keeps it while an answer is
 * at work.
 */
export async function send(
  text: string,
  page: PageSnapshot | null,
  attachments: readonly AssistantFileRef[] = [],
  mode: AssistantTurnMode = "ask",
  browser?: { request: AssistantBrowserRequest; step: AssistantTurnBrowser },
  planStep?: { request: AssistantPlanStepRequest; asked: AssistantTurnAsked },
): Promise<SendRefusal | null> {
  return post(text, page, attachments, mode, browser, planStep, null);
}

/**
 * [send], and for the person's own message (`own`) the way back to the queue
 * where the engine answers that an answer is still running ([requeue]).
 */
async function post(
  text: string,
  page: PageSnapshot | null,
  attachments: readonly AssistantFileRef[],
  mode: AssistantTurnMode,
  browser: { request: AssistantBrowserRequest; step: AssistantTurnBrowser } | undefined,
  planStep: { request: AssistantPlanStepRequest; asked: AssistantTurnAsked } | undefined,
  own: { bounced: boolean; browserPage: string | null } | null,
): Promise<SendRefusal | null> {
  const key = newActOpID();
  const mine = generation;
  // A STEP'S SCOPE IS ENDED unless its turn is bound to it here: a refused
  // start or a conversation left meanwhile leaves nobody else to end it.
  let bound = false;
  let id: string | null = null;
  dispatch({
    type: "send",
    key,
    // A PLAN'S QUESTION is drawn in the words the engine records for it.
    text: planStep ? ASSISTANT_PLAN_ASK_QUESTIONS[planStep.request.act] : text,
    page: page ? { title: page.title, screen: page.context.screen } : null,
    attachments: [...attachments],
    mode,
    at: new Date().toISOString(),
    ...(browser ? { browser: browser.step } : {}),
    ...(planStep ? { asked: planStep.asked } : {}),
  });
  try {
    id = await ensureConversation();
    // THE PERSON'S OWN QUESTION carries the desktop browser as it is now: its
    // site in front, and the page only where they added it on that site.
    const desktopBrowser = own === null ? null : await browserContextNow(own.browserPage);
    const accepted = await call(
      "POST /assistant/conversations/{id}/turns",
      {
        ...versioned,
        // A PLAN STEP, IN THE DESKTOP BROWSER OR ASKED ABOUT, is asked by what
        // it names, never in words: the engine words the question (ADR-0186).
        input: { text: browser || planStep ? "" : text },
        ...(planStep ? { plan_step: planStep.request } : {}),
        // A QUESTION FROM THE DESKTOP APP says so: the engine changes its words
        // about the plan step's browser button, never the turn's tools.
        ...(browser
          ? { browser: browser.request }
          : hasDesktop("browser.begin")
            ? { desktop_browser: true }
            : {}),
        // WHERE THE PLAN'S DOWNLOADED FILES ARE NOW, as the app holds them: the
        // model tells the person, never by a file's name.
        ...heldReport(id),
        // A SITE OUTSIDE A PLAN STEP is asked for where the app's browser takes one.
        ...(!browser && hasDesktop("browser.request") ? { desktop_open: true } : {}),
        // THE PAGE IN FRONT is asked for on the same terms, where the app takes it.
        ...(!browser && hasDesktop("browser.useTab") ? { desktop_use_tab: true } : {}),
        // A RUN NAMES ITS TABS where the app lists them.
        ...(mode !== "brief" && hasDesktop("browser.tabs") ? { desktop_tabs: true } : {}),
        ...(desktopBrowser !== null ? { browser_context: desktopBrowser } : {}),
        page_context: page ? withView(page.context) : null,
        ...(mode === "ask" ? {} : { mode }),
        ...(attachments.length > 0 ? { attachments: attachments.map((a) => a.file_id) } : {}),
      },
      { id, opKey: key },
    );
    if (mine !== generation) return null;
    if (browser) bindTurn(browser.request.scope_id, id, accepted.turn_id);
    bound = true;
    // THE CONVERSATION'S EARLIER TURN IS OVER (superseded, or ended unseen).
    endScopesBesides({ turn: accepted.turn_id });
    asked.add(accepted.turn_id);
    askedIn(accepted.turn_id);
    // DRAWN ALREADY by a read the engine answered after taking it, which
    // follows the turn where it still runs ([shown]).
    const drawn = view.turns.some((t) => t.id === accepted.turn_id);
    dispatch({ type: "accepted", key, turnId: accepted.turn_id, afterSeq: accepted.after_seq });
    tell({ kind: "moved", conversation: id, turn: accepted.turn_id });
    // NEWER WORD OF THE CONVERSATION than a read sent before it ([reread]).
    ownQuestion = { turn: accepted.turn_id, at: ++stamped };
    if (drawn) return null;
    follow(
      accepted.turn_id,
      accepted.stream_url,
      accepted.after_seq > 0 ? assistantEventId(accepted.turn_id, accepted.after_seq) : undefined,
    );
    return null;
  } catch (err) {
    // AN ANSWER RUNNING ONLY WHERE THE ENGINE SAYS SO ([RestError.unanswered]):
    // a gateway's JSON naming the code may stand for a question that landed,
    // which kept to go again would be sent twice.
    if (
      own !== null &&
      id !== null &&
      err instanceof RestError &&
      !err.unanswered &&
      err.code === "assistant_turn_running" &&
      requeue(
        key,
        id,
        { text, page, attachments: [...attachments], browserPage: own.browserPage },
        own.bounced,
        mine === generation,
      )
    ) {
      return null;
    }
    if (mine !== generation || isAbort(err)) return null;
    // A PLAN'S QUESTION TURNED AWAY FOR AN ANSWER STILL RUNNING never
    // started: it leaves the thread, and the plan asks it again once no
    // answer is open, read again first where this tab shows none. Only the
    // engine says so ([RestError.unanswered]): a gateway's JSON naming the
    // code may stand for a question that landed, which stays as one nobody
    // answered.
    if (
      planStep &&
      id !== null &&
      err instanceof RestError &&
      !err.unanswered &&
      err.code === "assistant_turn_running"
    ) {
      dispatch({ type: "withdrawn", key });
      if (view.id === id && openTurn(view) === null) await reread(id);
      return sendRefusalOf(err);
    }
    // THE CONVERSATION IS GONE (deleted in another tab or on another device):
    // said as that, and the conversation takes no more questions.
    if (err instanceof RestError && err.status === 404 && !err.unanswered && view.id !== null) {
      const deleted = view.id;
      dispatch({ type: "refused", key, refusal: DELETED_REFUSAL });
      gone(deleted);
      return DELETED_REFUSAL;
    }
    const refusal =
      err instanceof RestError
        ? sendRefusalOf(err)
        : {
            code: "",
            sentence: "The question could not be sent.",
            hint: null,
            retryAfterSeconds: null,
            remedy: null,
            // A FAULT OF THIS TAB'S OWN, which nothing here places before the
            // question left or after it landed.
            unknown: true,
          };
    dispatch({ type: "refused", key, refusal });
    // A MODEL THE ENGINE KNOWS IS NOT READY: the drawer's notice is drawn now,
    // not at the next poll.
    if (refusal.code === "assistant_model_not_ready") rereadViewer();
    // A QUESTION THAT MAY HAVE LANDED is the conversation's read to decide
    // ([SendRefusal.unknown]): the engine may be answering it, and no other
    // read need ever come. Made once the wait the engine named on it is out,
    // when asking again settles it, and at once where it named none.
    if (refusal.unknown && id !== null && view.id === id) readForQuestion(id, engineWaitMs(err));
    return refusal;
  } finally {
    if (browser && !bound) void endScope(browser.request.scope_id);
  }
}

/** A message as the person sent it: the words, the page it went with, and its images. */
export interface Outgoing {
  text: string;
  page: PageSnapshot | null;
  attachments: AssistantFileRef[];
  /**
   * The site of the desktop browser page the person added with the composer's
   * "Browser:" chip, or null: the page goes only while that site is in front.
   */
  browserPage: string | null;
}

/**
 * The message the person sent while the conversation's answer was open, kept
 * to go as its next one once no answer is open ([settle]). This tab's alone,
 * as the box's draft is: a tab keeps ids and flags, never words (`../tab.ts`),
 * so a reload does not keep it.
 */
export interface QueuedMessage extends Outgoing {
  /**
   * This tab's own number for the message, which its bubble is keyed by. It
   * stays as the message's conversation is created (no id, then one), so an
   * edit open on it is not drawn again from scratch, and no two messages share it.
   */
  serial: number;
  /**
   * Whether it goes by itself once no answer is open. Off only once the
   * engine has twice said an answer runs that this tab cannot see, so the two
   * never disagree in a loop; seeing an answer turns it on again.
   */
  armed: boolean;
  /** The engine refused it once for an answer this tab did not show. */
  bounced: boolean;
  /**
   * The person is editing it, so it waits for them. Only Save or Cancel ends
   * the edit: an editor closed with the panel leaves its words in `draft`.
   */
  editing: boolean;
  /**
   * The words of the open edit as last typed ([typeEdit]). Kept here rather
   * than in the editor, so they go wherever the message goes: to its
   * conversation once created, back to the box, or to an editor opened again.
   * An editor opens again on them as typed, even emptied, since the message
   * keeps its own words and Cancel restores them. The box takes them only
   * where they hold words ([handBack]).
   */
  draft?: string;
  /** The conversation is being read again after a refusal: it waits for that read. */
  rereading: boolean;
}

/** Each conversation's queued message in this tab, by id; null for one still being created. */
const queues = new Map<string | null, QueuedMessage>();

/** The last [QueuedMessage.serial] given. */
let serials = 0;

function setQueued(key: string | null, message: QueuedMessage | null): void {
  if (message === null) queues.delete(key);
  else queues.set(key, message);
  for (const listener of listeners) listener();
}

/** The open conversation's queued message, drawn after its thread. */
export function useQueued(): QueuedMessage | null {
  return useSyncExternalStore(
    subscribe,
    () => queues.get(view.id) ?? null,
    () => null,
  );
}

/**
 * Whether the conversation keeps the person's next message rather than taking
 * it now: an answer is open that is not waiting on a change of theirs, or a
 * message already waits, which goes first. A change waiting on them is asked
 * past by design: the engine supersedes that turn, and its cards stay
 * approvable until they expire.
 */
export function holdsMessages(): boolean {
  if (queues.has(view.id)) return true;
  const turn = openTurn(view);
  return turn !== null && turn.phase !== "awaiting_approval";
}

/**
 * [holdsMessages], as a value a component re-renders on: a plan's runner
 * starts no answer of its own while the conversation holds one, and starts
 * it once that answer ends, as a queued message is sent.
 */
export function useHoldsMessages(): boolean {
  return useSyncExternalStore(subscribe, holdsMessages, () => false);
}

/** Why `images` and `text` cannot be added to `held`, or null where they can. */
function joinRefusal(held: QueuedMessage, text: string, images: number): string | null {
  if (held.editing) return "Save or cancel your edit of the waiting message first";
  if (!questionFits(`${held.text}\n\n${text}`)) return "Too long to add to the waiting message";
  if (held.attachments.length + images > ASSISTANT_ATTACHMENTS_PER_TURN) {
    return `A message carries at most ${ASSISTANT_ATTACHMENTS_PER_TURN} images`;
  }
  return null;
}

/**
 * Why the box's words cannot join the open conversation's waiting message, or
 * null where they can or none waits. ONE MESSAGE WAITS, and a second is added
 * to it rather than replacing it: replacing would throw away words the person
 * sent, and adding keeps both in the order they were written.
 */
export function queueRefusal(text: string, images: number): string | null {
  const held = queues.get(view.id);
  return held === undefined ? null : joinRefusal(held, text.trim(), images);
}

/** `later` added after `first`, or null where one message cannot carry both. */
function joined(first: QueuedMessage, later: Outgoing): QueuedMessage | null {
  if (joinRefusal(first, later.text, later.attachments.length) !== null) return null;
  return {
    ...first,
    text: `${first.text}\n\n${later.text}`,
    attachments: [...first.attachments, ...later.attachments],
    // THE PAGE AS THE PERSON LAST ATTACHED IT, as the composer's chips say.
    page: later.page,
    browserPage: later.browserPage,
  };
}

/**
 * Ask the person's own message: sent now where the conversation takes it
 * ([holdsMessages]), otherwise kept as its next message, added to the one
 * already waiting. `full` where [queueRefusal] would have said why.
 */
export function ask(message: Outgoing): "sent" | "queued" | "full" {
  if (!holdsMessages()) {
    void post(message.text, message.page, message.attachments, "ask", undefined, undefined, {
      bounced: false,
      browserPage: message.browserPage,
    });
    return "sent";
  }
  const held = queues.get(view.id);
  const next =
    held === undefined
      ? {
          ...message,
          serial: ++serials,
          armed: true,
          bounced: false,
          editing: false,
          rereading: false,
        }
      : joined(held, message);
  if (next === null) return "full";
  setQueued(view.id, next);
  return "queued";
}

/**
 * Send the open conversation's queued message once no answer is open in it,
 * taken before it goes so a late frame never sends it twice. While an answer
 * the engine accepted is open, arm it, since an answer this tab can see
 * explains any refusal. A question still on its way (a brief, a plan's step)
 * explains none, and may be refused itself: it holds the message, unarmed.
 */
function settle(): void {
  if (view.opening !== null || view.deleted) return;
  const key = view.id;
  const held = queues.get(key);
  if (held === undefined) return;
  const open = openTurn(view);
  if (open !== null) {
    if (open.id !== "" && (!held.armed || held.bounced || held.rereading)) {
      setQueued(key, { ...held, armed: true, bounced: false, rereading: false });
    }
    return;
  }
  if (!held.armed || held.editing || held.rereading) return;
  setQueued(key, null);
  void post(held.text, pageNow(held.page), held.attachments, "ask", undefined, undefined, {
    bounced: held.bounced,
    browserPage: held.browserPage,
  });
}

/**
 * The page a queued message goes with: the screen as it is now, while it is
 * still the page the message was sent from. A message sent after the person
 * moved on goes with none, since a turn's page and the outline of the screen
 * read as it is sent (`withView`) must be of one page.
 */
function pageNow(page: PageSnapshot | null): PageSnapshot | null {
  const now = pageSnapshot();
  return page !== null && now !== null && now.key === page.key ? now : null;
}

/**
 * The person's message the engine refused for an answer still running (one
 * started in another tab, or a stop not yet landed): it leaves the thread and
 * waits at the head of the queue, and the conversation is read again where
 * this tab shows no answer to wait on. A second such refusal with none in view
 * disarms it ([QueuedMessage.armed]). False where it cannot join the message
 * waiting (too long, or open in its editor), which then stands as the refusal
 * it was.
 */
function requeue(
  key: string,
  conversationId: string,
  message: Outgoing,
  bounced: boolean,
  here: boolean,
): boolean {
  const held = queues.get(conversationId);
  // AN EDIT OPEN ON THE WAITING MESSAGE would save over words added under it.
  if (held?.editing) return false;
  const first: QueuedMessage = {
    ...message,
    // STILL THE WAITING MESSAGE where one waits, now with these words first.
    serial: held?.serial ?? ++serials,
    armed: !bounced,
    bounced: true,
    editing: false,
    rereading: false,
  };
  const next = held === undefined ? first : joined(first, held);
  if (next === null) return false;
  // JOINED, AND HELD FOR THE READ, BEFORE THE REFUSED ONE LEAVES THE THREAD:
  // withdrawing it first let the message waiting behind it go alone.
  const read =
    here &&
    view.id === conversationId &&
    openTurn(reduce(view, { type: "withdrawn", key })) === null;
  setQueued(conversationId, { ...next, armed: first.armed, rereading: read });
  if (here) dispatch({ type: "withdrawn", key });
  if (read) void reread(conversationId);
  return true;
}

/**
 * The queued message's Stop and send now: an answer at work is stopped, and
 * the message goes once the stop lands ([settle]); a stop that fails or leaves
 * the turn open leaves it waiting. An answer waiting on the person (a change
 * to approve, a hand-off) is never stopped, which would decline what it waits
 * on: the message goes past it as Send now.
 */
export async function sendQueuedNow(): Promise<void> {
  const key = view.id;
  const held = queues.get(key);
  if (held === undefined || held.editing) return;
  if (stoppable(openTurn(view))) {
    await stop();
    return;
  }
  setQueued(key, null);
  await post(held.text, pageNow(held.page), held.attachments, "ask", undefined, undefined, {
    bounced: false,
    browserPage: held.browserPage,
  });
}

/** Hold conversation `key`'s queued message while the person edits it. */
export function openEdit(key: string | null): void {
  const held = queues.get(key);
  if (held !== undefined && !held.editing) setQueued(key, { ...held, editing: true });
}

/** The person's Cancel of an edit: the message waits with its words as they were. */
export function cancelEdit(key: string | null): void {
  const held = queues.get(key);
  if (held === undefined || !held.editing) return;
  const { draft: _left, ...kept } = held;
  setQueued(key, { ...kept, editing: false });
  settle();
}

/** The person's Save of an edit; false for words no question takes. */
export function saveEdit(key: string | null, text: string): boolean {
  const held = queues.get(key);
  const words = text.trim();
  if (held === undefined || words === "" || !questionFits(words)) return false;
  const { draft: _left, ...kept } = held;
  setQueued(key, { ...kept, text: words, editing: false });
  settle();
  return true;
}

/**
 * The words of conversation `key`'s open edit, as the person types them. An
 * editor that closes before Save or Cancel (the panel closed, the tab left
 * the conversation) leaves them here, so nothing they were still changing is
 * sent, and the editor opens on them again. Kept without drawing the thread
 * again, since the editor draws its own words.
 */
export function typeEdit(key: string | null, draft: string): void {
  const held = queues.get(key);
  if (held?.editing) queues.set(key, { ...held, draft });
}

/** Drop conversation `key`'s queued message unsent. */
export function cancelQueued(key: string | null): void {
  if (queues.has(key)) setQueued(key, null);
}

/** Give the message queued in a conversation still being created its id. */
function rekey(id: string): void {
  const pending = queues.get(null);
  if (pending === undefined) return;
  queues.delete(null);
  queues.set(id, pending);
}

/** What the box is told of a waiting message handed back to it. */
const NOT_STARTED =
  "Your waiting message is back in the box: its conversation could not be started.";

/**
 * Leave a queued message with its conversation as the tab leaves it: one still
 * being created takes it once it has an id, so the next starts with none. It
 * is never dropped: one that cannot join a message already waiting there, or
 * whose conversation could not be created, goes back in the box ([handBack]).
 */
function parkPending(): void {
  const pending = queues.get(null);
  if (pending === undefined) return;
  queues.delete(null);
  const making = creating?.id;
  if (making === undefined) {
    handBack(pending, NOT_STARTED);
    return;
  }
  void making.then(
    (id) => {
      const held = queues.get(id);
      const next = held === undefined ? pending : joined(held, pending);
      if (next === null) handBack(pending, NOT_STARTED);
      else setQueued(id, next);
    },
    () => handBack(pending, NOT_STARTED),
  );
}

/** Words handed back to the composer, and why, until a composer takes them. */
let handedBack: { text: string; reason: string } | null = null;

/**
 * Hand `message` back to the box: its open edit's words as typed, or its own
 * where the edit holds none. Handed back, the message is gone, so an emptied
 * edit would lose the only copy of its words.
 */
function handBack(message: QueuedMessage, reason: string): void {
  const { draft } = message;
  const text = draft !== undefined && draft.trim() !== "" ? draft : message.text;
  handedBack = { text: handedBack ? `${handedBack.text}\n\n${text}` : text, reason };
  for (const listener of listeners) listener();
}

/** A waiting message handed back to the composer, and why, or null. */
export function useHandedBack(): { text: string; reason: string } | null {
  return useSyncExternalStore(
    subscribe,
    () => handedBack,
    () => null,
  );
}

/** Take the words handed back, once: the composer that draws them owns them now. */
export function takeHandedBack(): { text: string; reason: string } | null {
  const taken = handedBack;
  handedBack = null;
  return taken;
}

/** The end of the read a refused message waited on, landed or failed. */
function readLanded(id: string): void {
  const held = queues.get(id);
  if (held?.rereading) queues.set(id, { ...held, rereading: false });
}

/**
 * End the scopes this tab holds for any turn or conversation but `keep`'s: a
 * tab follows one conversation's one open turn, and drives no other turn's
 * step once it stops following it.
 */
function endScopesBesides(keep: Parameters<typeof scopesBesides>[0]): void {
  for (const scopeId of scopesBesides(keep)) void endScope(scopeId);
}

/** Whether a turn in `state` is over for good: neither running nor waiting to resume. */
function turnOver(state: AssistantDoneEvent["state"]): boolean {
  return state !== "running" && state !== "waiting_for_approval";
}

/** Stop the running turn; any change it is waiting on is declined by the engine. */
export async function stop(): Promise<void> {
  const turn = openTurn(view);
  if (!turn || turn.id === "") return;
  await stopTurn(turn.id);
}

/**
 * Stop one turn of this conversation: the open one, or a plan step's browser
 * run its plan took back (Walk me through it, or the plan stopped), which the engine
 * already ended and answers as stopped.
 */
export async function stopTurn(turnId: string, cause: StopCause = "you"): Promise<void> {
  dispatch({ type: "stopping", turnId, cause });
  // THE APP'S BROWSER STOPS WITH THE TURN: a step it was working is ended
  // there, beside the engine taking back a call no tab has claimed.
  void endScopesOf(turnId);
  try {
    const answer = await call("POST /assistant/turns/{id}/stop", versioned, { id: turnId });
    dispatch({ type: "stopped", turnId, state: answer.state });
  } catch {
    dispatch({ type: "stop_failed", turnId });
  }
}

/** How long a word that Ask Crewlet is open lasts the engine: it makes ready for twice that. */
const OPENED_LASTS_MS = 5 * 60_000;

/** When it was last said, null before the first. */
let openedSaid: number | null = null;

/**
 * SAY THAT A QUESTION IS ON ITS WAY, as the conversation is shown and as one is typed: what an
 * answer needs and takes the engine seconds to make (its box in a cluster) is begun meanwhile.
 * Nothing waits for this, and where it is lost the question waits those seconds instead.
 */
export function sayOpened(): void {
  const now = Date.now();
  if (openedSaid !== null && Math.abs(now - openedSaid) < OPENED_LASTS_MS) return;
  openedSaid = now;
  call("POST /assistant/opened", versioned).catch(() => undefined);
}

/** Leave the conversation for the home; it stays in Conversations. */
export function newConversation(): void {
  parkPending();
  supersede();
  closeStreams();
  endScopesBesides({ conversation: null });
  dispatch({ type: "reset" });
  writeTab({ conversation: null });
}

/**
 * Open a conversation from the engine's transcript, and rejoin a turn still
 * running in it. The view says it is opening, then why it failed; the promise
 * rejects. A read the engine refused naming a wait is made again once that is
 * out ([readAgainAt]), the conversation still drawn as opening, as a reread
 * is ([rereadFailed]). Left before it is drawn, the promise resolves, unless
 * for its deletion, which fails it as a read finding it gone does. It is the
 * conversation the tab is on from the start, so the panel opened again on its
 * page goes on with it (`../tab.ts`). One another tab told moved after the
 * read it is drawn from was sent is read again.
 */
export async function openConversation(id: string): Promise<void> {
  parkPending();
  endScopesBesides({ conversation: id });
  const mine = supersede();
  closeStreams();
  dispatch({ type: "opening", id });
  writeTab({ conversation: id });
  for (;;) {
    const at = ++stamped;
    let transcript: AssistantTranscript;
    try {
      transcript = await call("GET /assistant/conversations/{id}", null, { id });
    } catch (err) {
      if (mine !== generation || isAbort(err)) throw err;
      const wait = engineWaitMs(err);
      if (wait === null) {
        dispatch({ type: "open_failed", id, ...openFailure(err) });
        throw err;
      }
      if (await readAgainAt(wait)) continue;
      break;
    }
    if (mine !== generation) break;
    shown(transcript);
    if (movedWhileOpening > at) void reread(id);
    return;
  }
  // DELETED BEFORE IT WAS DRAWN, as another tab told ([heard]).
  if (view.opening?.id === id && view.opening.state === "missing") {
    throw new Error("The conversation was deleted while it was being opened.");
  }
}

/** A transcript read from the engine, drawn as the conversation, its running turn followed. */
function shown(transcript: AssistantTranscript): void {
  readLanded(transcript.conversation.id);
  reachedIn(transcript);
  dispatch({ type: "transcript", transcript });
  planCards(transcript.cards);
  // A TURN THAT ENDED WHILE THIS TAB WAS NOT FOLLOWING IT ends its scopes too.
  for (const t of transcript.turns) if (turnOver(t.state)) void endScopesOf(t.turn_id);
  writeTab({ conversation: transcript.conversation.id });
  const open = transcript.open_turn;
  if (open) {
    follow(
      open.turn_id,
      open.stream_url,
      open.after_seq > 0 ? assistantEventId(open.turn_id, open.after_seq) : undefined,
    );
  }
}

/**
 * Why a conversation could not be opened: missing on a 404, else the engine's
 * words or that it was unreached. What came back under the engine's mark and
 * could not be read did reach it, and is said in the reader's own sentence
 * ([refusalText]), which says nothing here knows what it said.
 */
export function openFailure(err: unknown): { missing: boolean; sentence: string | null } {
  if (!(err instanceof RestError)) return { missing: false, sentence: null };
  if (err.unread && err.marked) return { missing: false, sentence: refusalText(err) };
  if (err.unanswered) {
    return { missing: false, sentence: "Crewlet could not be reached. Check your connection." };
  }
  if (err.status === 404) return { missing: true, sentence: null };
  return { missing: false, sentence: conditionWords(err) ?? (err.sentence || null) };
}

/**
 * Rename a conversation of the person's to the title, on one line; a title the
 * engine does not take rejects with its `RestError`, in its own words.
 */
export async function renameConversation(id: string, title: string): Promise<string> {
  const wanted = oneLine(title);
  const named = await call(
    "PATCH /assistant/conversations/{id}",
    { ...versioned, title: wanted },
    { id, opKey: newActOpID() },
  );
  const now = named.title ?? wanted;
  dispatch({ type: "renamed", id, title: now });
  listMoved();
  tell({ kind: "moved", conversation: id });
  return now;
}

/**
 * What a Delete the engine did not take says: a condition of the node in the
 * engine's words for it (`conditionWords`), which ask for a wait only where
 * one helps, and otherwise where to try again.
 */
export function deleteRefusal(err: unknown): string {
  const condition = err instanceof RestError ? conditionWords(err) : null;
  return condition === null
    ? "The conversation could not be deleted. Try again from Conversations."
    : `The conversation could not be deleted. ${condition}`;
}

/** Remove the open conversation from the person's history, and go home. */
export async function clearConversation(): Promise<void> {
  const id = view.id;
  if (id === null) return;
  await call("DELETE /assistant/conversations/{id}", null, { id });
  queues.delete(id);
  newConversation();
  tell({ kind: "deleted", conversation: id });
}

/** Dial the running turn's stream again, after the drawer's Try again. */
export function reconnect(): void {
  rejoin();
}

/**
 * Read the open turn again from its last frame; only `turnId`'s, where one is
 * named. Answers whether it opened the read: a conversation deleted, though
 * its view still draws the turn, has none to follow.
 */
function rejoin(turnId?: string): boolean {
  const turn = openTurn(view);
  if (!turn || turn.id === "" || view.id === null || view.deleted) return false;
  if (turnId !== undefined && turn.id !== turnId) return false;
  follow(
    turn.id,
    `/assistant/conversations/${pathSegment(view.id)}/stream?${new URLSearchParams({ turn: turn.id })}`,
    turn.seq > 0 ? assistantEventId(turn.id, turn.seq) : undefined,
  );
  return true;
}

/**
 * Remove one of the person's conversations from their history. The open one
 * leaves for the home, as Clear does; any other is simply gone.
 */
export async function deleteConversation(id: string): Promise<void> {
  if (id === view.id) {
    await clearConversation();
    return;
  }
  await call("DELETE /assistant/conversations/{id}", null, { id });
  queues.delete(id);
  tell({ kind: "deleted", conversation: id });
}

/**
 * The person's recent conversations, newest first. A read the engine refused
 * naming a wait is made again once that is out ([readThroughWaits]), until
 * `signal` ends it.
 */
export async function recentConversations(signal: AbortSignal, limit = 4) {
  const read = (s: AbortSignal) =>
    call("GET /assistant/conversations", null, { query: { limit }, signal: s });
  return (await readThroughWaits(read, signal)).conversations;
}

/**
 * The operation each decision is sent under, by proposal: minted at the first
 * press and sent again on a retry, so a retry after an answer nobody heard is
 * the same decision to the engine, which it collapses (ADR-0051). Approvals
 * and declines keep separate keys, because each is its own operation.
 */
const approvals = new Map<string, string>();
const declines = new Map<string, string>();

/** The operation `keys` holds for proposal `id`, minted on its first use. */
function decisionKey(keys: Map<string, string>, id: string): string {
  let key = keys.get(id);
  if (key === undefined) {
    key = newActOpID();
    keys.set(id, key);
  }
  return key;
}

/**
 * A decision's answer for a card drawn in `conversation`: the proposal at its
 * state now, told for that conversation, and the resumed turn's stream,
 * FOLLOWED ONLY WHILE THAT CONVERSATION IS SHOWN, and not deleted ([rejoin]).
 * One left before the answer came reads its running turn when it is opened
 * again ([shown]); followed here, it would be read in place of the stream of
 * the conversation shown or opening.
 */
function decided(
  proposal: AssistantProposalCard,
  answer: AssistantProposalAnswer,
  conversation: string | null,
): void {
  proposalMoved(proposal, answer.proposal.state);
  if (conversation !== null) tell({ kind: "moved", conversation, turn: answer.turn_id });
  dispatch({
    type: "approval_settled",
    proposalId: proposal.proposal_id,
    state: answer.proposal.state,
  });
  const here = conversation !== null && view.id === conversation && !view.deleted;
  if (!answer.stream_url || !here) return;
  const after = answer.after_seq ? assistantEventId(answer.turn_id, answer.after_seq) : undefined;
  // A CARD OF AN EARLIER TURN, superseded by the question now running:
  // its receipt is read beside that turn, never in place of it.
  const current = openTurn(view);
  if (current && current.id !== "" && current.id !== answer.turn_id) {
    followAside(answer.turn_id, answer.stream_url, after);
  } else {
    follow(answer.turn_id, answer.stream_url, after);
  }
}

/**
 * What a refused or unanswered decision for a card drawn in `conversation`
 * came to, on its card.
 */
function undecided(
  proposal: AssistantProposalCard,
  err: unknown,
  conversation: string | null,
): void {
  const proposalId = proposal.proposal_id;
  if (err instanceof RestError) {
    // THE ENGINE SAYS THE CARD IS AT ANOTHER STATE NOW: it expired, or the
    // record it was prepared against moved. The card says so in its own words.
    if (!err.unanswered && (err.code === "proposal_expired" || err.code === "proposal_stale")) {
      const state = err.code === "proposal_expired" ? "expired" : "stale";
      dispatch({ type: "approval_settled", proposalId, state });
      proposalMoved(proposal, state);
    } else {
      dispatch({ type: "approval_failed", proposalId, ...decisionFailure(err) });
    }
    // THE ENGINE ANSWERED, AND A REFUSED DECISION RESUMES THE TURN with that
    // result (an expired or moved change is told to the model), but no stream
    // comes with a refusal: the turn is read again where its conversation is
    // still shown ([decided]), or the drawer would show it working until the
    // page is reloaded.
    if (view.id === conversation) rejoin();
    return;
  }
  dispatch({ type: "approval_failed", proposalId, ...decisionFailure(err) });
}

/**
 * What a decision the engine refused, or nobody answered, says on its card
 * while the card still waits on one (ProposalCard's `decisionRefusal`): the
 * refusal's own sentence and the route's next step, never "Nothing changed.",
 * which is the card's to say, and only of a failed change. A condition of the
 * node is said in the engine's words for it (`conditionWords`): a fixed
 * sentence for its code asked for a wait whatever the condition was.
 */
export function decisionFailure(err: unknown): { refusal: DecisionRefusal; unknown: boolean } {
  if (err instanceof RestError) {
    const failed = writeFailed(err);
    if (failed.kind !== "unknown") {
      return {
        refusal: { sentence: conditionWords(err) ?? failed.sentence, hint: failed.hint || null },
        unknown: false,
      };
    }
  }
  return {
    refusal: {
      sentence: "Could not confirm the approval. It may have landed.",
      hint: "Approve again: it sends the same change, never a second one.",
    },
    unknown: true,
  };
}

/**
 * Approve a change the assistant prepared, exactly as the card showed it: the
 * digest it was drawn from travels with the approval, and the engine refuses
 * one that moved. A step-up the engine asks for is confirmed by the
 * dashboard's own dialog and the approval sent again (`protocol/rest.ts`).
 */
export async function approve(proposal: AssistantProposalCard): Promise<void> {
  const id = proposal.proposal_id;
  const opKey = decisionKey(approvals, id);
  const conversation = view.id;
  dispatch({ type: "approve", proposalId: id });
  try {
    const answer = await call("POST /assistant/proposals/{id}/approve", decisionBody(proposal), {
      id,
      opKey,
    });
    decided(proposal, answer, conversation);
  } catch (err) {
    if (isAbort(err)) return;
    undecided(proposal, err, conversation);
  }
}

/**
 * A decision's body: the digest the card showed, and the screen the person
 * decided from as it is now, which the turn the decision resumes runs on (the
 * engine keeps a turn asked without a page without one).
 */
function decisionBody(proposal: AssistantProposalCard): AssistantProposalDecision {
  const screen = pageSnapshot();
  return {
    ...versioned,
    digest: proposal.digest,
    ...(screen === null ? {} : { page_context: withView(screen.context) }),
  };
}

/** Decline a change; nothing is changed, and the turn hears that it was declined. */
export async function decline(proposal: AssistantProposalCard): Promise<void> {
  const id = proposal.proposal_id;
  const opKey = decisionKey(declines, id);
  const conversation = view.id;
  try {
    const answer = await call("POST /assistant/proposals/{id}/decline", decisionBody(proposal), {
      id,
      opKey,
    });
    decided(proposal, answer, conversation);
  } catch (err) {
    if (isAbort(err)) return;
    undecided(proposal, err, conversation);
  }
}

/**
 * Undo a page change from its receipt, through the screen that applied it.
 * The receipt then says it was undone, or, where the page has moved on since
 * (or the screen has gone), that it can no longer be undone from here.
 */
export function undoAction(actionId: string): void {
  const answer = undoPageAction(actionId);
  dispatch({
    type: "action_local",
    actionId,
    local:
      answer === "undone"
        ? { state: "undone", words: "Undone. The page is back as it was.", undoable: false }
        : {
            state: "applied",
            words:
              "The page has changed since, so this can no longer be undone from here. Use the page's own controls.",
            undoable: false,
          },
  });
}

/** Tell the conversation the page under the drawer moved, so a prepared page change is stale. */
export function pageMoved(revision: string, revisions: Readonly<Record<string, string>>): void {
  dispatch({ type: "page_moved", revision, revisions });
}

/** What the place drawing a refused question decided about its box ([restores]). */
export interface Restore {
  /** The box that place draws: a drawer's outlives it, a page's goes with it. */
  box: DraftBox;
  /** Whether the question is in that box: put back there, or there already. */
  inBox: boolean;
}

/**
 * The refused questions the place drawing them has decided about, by turn
 * key: decided ONCE per turn for the life of the tab, here rather than in the
 * drawer, which is unmounted when it closes. A drawer opened again never puts
 * back a question the reader deleted, and still says it is in the box where
 * it went there; a place drawing another box (Ask Crewlet's page after the
 * drawer, or the page drawn again) says it is in none.
 */
const restores = new Map<string, Restore>();

/**
 * Words put back in a box for a question whose outcome is unknown
 * ([SendRefusal.unknown]), by turn key, until a read of its conversation
 * shows the engine took it ([reached]): the box outlives the thread that drew
 * the question, so a read after the conversation was left and opened again,
 * or after a later question drew the thread on past it, judges it too.
 */
const givenBack = new Map<string, GivenBack>();

/** A question's words put back in a box ([givenBack]). */
interface GivenBack {
  /** The conversation it was asked in. */
  conversation: string;
  /** The question, as drawn when it was refused. */
  question: TurnView;
  box: DraftBox;
  /** The words, or null once the box changed after they went in: what it holds is the person's. */
  words: string | null;
  /** Stop hearing the box. */
  off: () => void;
}

/** What was decided about a refused turn's question, or undefined before a place decided. */
export function restoreOf(turnKey: string): Restore | undefined {
  return restores.get(turnKey);
}

/**
 * Record what the place drawing `question`, refused in `conversation`,
 * decided about its box: `put` the words it put there, or null for none.
 */
export function recordRestore(
  question: TurnView,
  conversation: string | null,
  restore: Restore,
  put: string | null,
): void {
  restores.set(question.key, restore);
  if (question.refusal?.unknown !== true || conversation === null) return;
  const given: GivenBack = { conversation, question, box: restore.box, words: put, off: () => {} };
  if (put !== null) {
    given.off = restore.box.subscribe(() => {
      given.words = null;
      given.off();
    });
  }
  givenBack.set(question.key, given);
}

/**
 * Questions of this tab's that reached the engine after all, not yet said by
 * the place drawing the conversation ([useReached]): the box their words
 * left, or null where they left none. The conversation's own ([supersede]).
 */
let reachedNote: { emptied: DraftBox | null } | null = null;

/** Judge, before `read` is drawn, the questions given back that it shows the engine took. */
function reachedIn(read: AssistantTranscript): void {
  const id = read.conversation.id;
  const given = [...givenBack.values()].filter((g) => g.conversation === id);
  const others = given.map((g) => g.question);
  const drawn = new Set(view.id === id ? view.turns.map((t) => t.key) : []);
  for (const key of takenBy(view, read, others)) reached(key, drawn.has(key));
}

/**
 * Question `key`, its words given back, that a read shows the engine took
 * ([takenBy]): kept, Send would ask it again. The words leave a box holding
 * them as they went in, never one the person changed since, and it is said
 * where the person sees something change: the box, or the question's notice
 * going, as it does where the thread drew it until this read (`drawn`).
 */
function reached(key: string, drawn: boolean): void {
  const given = givenBack.get(key);
  if (given === undefined) return;
  givenBack.delete(key);
  given.off();
  const emptied = given.words !== null;
  if (emptied) given.box.write("");
  if (drawn || emptied) {
    reachedNote = { emptied: emptied ? given.box : (reachedNote?.emptied ?? null) };
  }
}

/** Questions that reached the engine after all, not yet said, or null. */
export function useReached(): { emptied: DraftBox | null } | null {
  return useSyncExternalStore(
    subscribe,
    () => reachedNote,
    () => null,
  );
}

/** Take the questions that reached the engine after all, once: the place that says so owns them. */
export function takeReached(): { emptied: DraftBox | null } | null {
  const taken = reachedNote;
  reachedNote = null;
  return taken;
}

/** Test seam: a fresh store, as a fresh page has. */
export function resetSessionForTest(): void {
  supersede();
  channel?.close();
  channel = null;
  movedElsewhere = 0;
  creating = null;
  openedSaid = null;
  restores.clear();
  for (const given of givenBack.values()) given.off();
  givenBack.clear();
  queues.clear();
  handedBack = null;
  asked.clear();
  opened = new Set();
  approvals.clear();
  declines.clear();
  closeStreams();
  view = EMPTY;
  keptBusy = null;
  drawerDraft.write("");
  setAssistantActivity("idle");
}
