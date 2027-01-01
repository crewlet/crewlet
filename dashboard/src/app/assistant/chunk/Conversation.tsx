/**
 * One conversation with Ask Crewlet, as every place that holds one draws it:
 * the drawer beside a screen and Ask Crewlet's own page. Both are views of
 * the one store (`session.ts`), so a conversation opened in one is the one in
 * the other, and each draws it from the parts here, never a copy of them.
 *
 * # Anatomy
 *
 * [AskProvider] holds what a conversation needs beside the store: the draft,
 * the images attached to the next question, whether the page under it goes
 * with that question, the question put back after a refusal, and every
 * gesture that moves the conversation. The place that holds it draws:
 *
 * - [AskThread], the one scroller: a log with its live region off, the home
 *   until a question is asked, then the conversation;
 * - [AskFoot], the composer, with the page attached to the next question as a
 *   chip inside its edge (removing it sends the question with no page, until
 *   the reader adds it back or opens another page, which attaches itself);
 *   in the desktop app, beside it, the page in front of its browser, which
 *   goes only once the reader adds it (the "Browser:" chip, ADR-0187) and
 *   stays until they remove it or the browser shows another site,
 *   and the one line that says the assistant can be wrong. Images join the
 *   page in that row, picked with Attach image, dropped on the composer or
 *   pasted into it (a screenshot): each is uploaded at once and drawn as a
 *   chip with its thumbnail, and one the engine would refuse is refused above
 *   the composer in words that say what to do. Where no question can carry
 *   an image, Attach image is drawn disabled with that reason and a dropped
 *   or pasted image is refused in words that say what works. Above it, while
 *   the engine knows the model cannot answer (signed out, its plan spent, its
 *   harness unable to start), a notice says so in the engine's words and Send
 *   stays off with that reason: the reader is told before they ask, never
 *   after a wait. An administrator's notice also opens the models' settings;
 * - [AskDeleteConfirm], the confirmation Delete asks for, of the open
 *   conversation or of any other the holder lists, and [AskRename], the
 *   dialog Rename opens, either way.
 *
 * A CONVERSATION BEING OPENED is a skeleton with the composer held, never the
 * home; one not opened says whether it is missing (404) or unread, with Try
 * again; one deleted while open says so and takes no more questions.
 *
 * Ask Crewlet's own page attaches no page: it is the conversation, not a
 * screen the conversation is about.
 *
 * # Keys
 *
 * Enter sends and Shift with Enter adds a line (the kit's composer, IME
 * safe). Escape in the composer stops a running answer before anything else
 * hears it. Up in an empty composer brings back the last question.
 *
 * # A message sent while an answer is at work
 *
 * It waits as the conversation's next message, drawn after the thread with
 * what becomes of it ([QueuedBubble]), and goes once the answer ends
 * (`session.ts`). While the answer works, Send queues the words in the box and
 * Stop stands in for it only while the box is empty.
 */

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ClipboardEvent,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import {
  AttachmentChip,
  Button,
  Callout,
  ChatThread,
  EmptyState,
  FileDrop,
  FilePickButton,
  FormField,
  Inline,
  Input,
  RefusalStrip,
  SendButton,
  Skeleton,
  Link,
  Tag,
  Text,
  announce,
  useToast,
  type ChatThreadHandle,
} from "@crewlethq/ui";
import { ConfirmModal, Modal } from "~/components/Modal.tsx";
import {
  CircleAlertGlyph,
  GlobeGlyph,
  LayoutDashboardGlyph,
  LockGlyph,
  MessageSquareGlyph,
  PaperclipGlyph,
  PlusGlyph,
} from "@crewlethq/icons/glyphs";
import {
  ASSISTANT_INPUT_MAX_RUNES,
  ASSISTANT_TITLE_MAX_RUNES,
  type AssistantBrowserRequest,
  type AssistantPlanStepRequest,
  type AssistantTurnAsked,
  type AssistantTurnBrowser,
  type AssistantFileRef,
} from "~/contract/assistant.ts";
import { RestError } from "~/protocol/rest.ts";
import { questionFits } from "~/protocol/assistantWire.ts";
import { fmtWait, oneLine } from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import { rereadViewer, useViewer } from "~/lib/viewer.ts";
import { layersInUse } from "~/lib/instructions.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { DrawFailed, RecoveringBoundary } from "../../boundaries.tsx";
import { href } from "../../router.tsx";
import { keyRow, matchesRow, pressText } from "../../keymap.ts";
import { useKeyHints } from "../../layout.ts";
import { on as onBus, emit } from "../bus.ts";
import { usePageSnapshot, type PageSnapshot } from "../context.ts";
import { frontSite, onFront } from "~/lib/desktop/front.ts";
import { briefQuestion } from "../brief.ts";
import {
  ASSISTANT_COMPOSER_ID,
  takeQueuedConversation,
  takeQueuedQuestion,
  useQueuedConversation,
  useQueuedQuestion,
  type QueuedQuestion,
} from "../control.ts";
import type { AssistantModelProblem, AssistantUnavailable, AttachClosed } from "../availability.ts";
import type { InAppTarget } from "./openInApp.ts";
import {
  approve,
  ask as askMessage,
  decline,
  deleteConversation,
  deleteRefusal,
  holdsMessages,
  markOpened,
  newConversation,
  openConversation,
  pageMoved,
  queueRefusal,
  reconnect,
  renameConversation,
  recordRestore,
  restoreOf,
  sayOpened,
  send,
  stop,
  stopTurn,
  takeHandedBack,
  takeReached,
  undoAction,
  useConversation,
  useHandedBack,
  useOpenedCards,
  useQueued,
  useReached,
} from "./session.ts";
import { AskComposer, useDraftBox, type DraftBox } from "./AskComposer.tsx";
import { ATTACH_ACCEPT, ATTACH_HINT, useAttachments } from "./attachments.ts";
import { prepareAgainQuestion } from "./blocks.tsx";
import { Home } from "./Home.tsx";
import { QueuedBubble, QUEUED_WORDS } from "./Queued.tsx";
import { Thread } from "./Thread.tsx";
import { bouncedOf, locksTheBox, reachedWords, waitLeft } from "./bounce.ts";
import {
  NOT_SENT,
  openTurn,
  stoppable,
  type ConversationView,
  type Opening,
  type SendRefusal,
} from "./turn.ts";

/** Send's words, with Stop named for what it ends: the answer, not the conversation. */
const SEND_LABELS = { send: "Send", stop: "Stop answering" } as const;

/** What Send says while an answer works: the words go when it ends. */
const QUEUE_TITLE = "Send when the current answer ends";

/** Ask Crewlet's page, where every conversation is listed. */
export const ASK_PAGE_PATH: readonly string[] = ["ask"];

/** What a place holding a conversation says about where it is. */
export interface AskPlace {
  /** Why the reader may not ask, or null where they may. */
  unavailable: AssistantUnavailable | null;
  /** Why the assistant's model cannot answer now, or null when nothing is known to be wrong. */
  model: AssistantModelProblem | null;
  /** Why a question cannot carry images, or null where it can. */
  attach: AttachClosed | null;
  /** The reader holds admin: the model notice also opens the models' settings. */
  admin: boolean;
  /** The reader's own name, for the home's greeting. */
  name: string;
  /**
   * Whether the screen under the conversation goes with a question: the
   * drawer's screen does; Ask Crewlet's own page is the conversation itself.
   */
  withPage: boolean;
  /**
   * A key the composer hears before the conversation's own, true where it
   * took it: the modal drawer's ⌘., which closes it from inside.
   */
  onComposerKey?: ((event: KeyboardEvent<HTMLTextAreaElement>) => boolean) | undefined;
  /** A conversation was deleted from the person's history, the open one or another. */
  onDeleted?: ((id: string) => void) | undefined;
}

/** A conversation as its parts read it: the store's view and every gesture on it. */
interface Ask {
  place: AskPlace;
  view: ConversationView;
  now: number;
  draft: DraftBox;
  composer: RefObject<HTMLTextAreaElement | null>;
  thread: RefObject<ChatThreadHandle | null>;
  /** The screen under the conversation, where it goes with questions. */
  page: PageSnapshot | null;
  /** The page as the next question carries it, or null where the reader removed it. */
  attached: PageSnapshot | null;
  /** The site of the desktop browser's page in front, while the app shows it; null otherwise. */
  frontSite: string | null;
  /** The reader added that page to the next question ("Browser:" chip). */
  browserAdded: boolean;
  addBrowserPage: () => void;
  removeBrowserPage: () => void;
  attachments: ReturnType<typeof useAttachments>;
  /** Why no question can be sent now, or undefined where one can. */
  disabledReason: string | undefined;
  stoppable: boolean;
  /** The message waiting to go once the answer ends, or null. */
  queued: ReturnType<typeof useQueued>;
  /** The composer's images uploaded and ready to go with the next message. */
  readyImages: number;
  /** Why a waiting message was handed back to the box, until dismissed. */
  handedBack: string | null;
  dismissHandedBack: () => void;
  stopTitle: string;
  /** The key of the refused turn whose question is back in this box, or null. */
  inBox: string | null;
  opened: ReadonlySet<string>;
  deleteFailed: string | null;
  /** The conversation Delete is asking about, or null. */
  deleting: string | null;
  /** The conversation Rename is open on, with the title it opened with, or null. */
  renaming: { id: string; title: string } | null;
  ask: (text: string, again?: readonly AssistantFileRef[]) => void;
  /**
   * Work one outside plan step in the desktop browser, drawn inside that step;
   * answers why the engine turned it away, null where it did not.
   */
  askInBrowser: (
    request: AssistantBrowserRequest,
    step: AssistantTurnBrowser,
  ) => Promise<SendRefusal | null>;
  /**
   * Ask a plan's own question about one of its steps (`asked`, as the engine
   * records it), in the engine's words, leaving the composer's draft and
   * attachments as they are; answers why the engine turned it away, null
   * where it did not.
   */
  askForPlan: (
    request: AssistantPlanStepRequest,
    asked: AssistantTurnAsked,
  ) => Promise<SendRefusal | null>;
  brief: () => void;
  fill: (text: string) => void;
  removePage: () => void;
  addPage: () => void;
  openHere: (target: InAppTarget, cardId?: string) => void;
  onKeyDown: (event: KeyboardEvent<HTMLTextAreaElement>) => void;
  onPaste: (event: ClipboardEvent<HTMLTextAreaElement>) => void;
  /** Ask the reader to confirm deleting a conversation: the open one, where none is named. */
  askDelete: (id?: string) => void;
  setDeleting: (id: string | null) => void;
  setDeleteFailed: (words: string | null) => void;
  /** Open Rename on a conversation: the open one, where none is named. */
  askRename: (id?: string, title?: string) => void;
  setRenaming: (renaming: { id: string; title: string } | null) => void;
  /** Forget a page the reader removed: the next one goes with questions again. */
  resetPage: () => void;
}

const AskContext = createContext<Ask | null>(null);

/** The conversation the nearest [AskProvider] holds. */
function useAsk(): Ask {
  const ask = useContext(AskContext);
  if (ask === null) throw new Error("useAsk needs an AskProvider above it");
  return ask;
}

/** The gestures a holder of the conversation calls from its own controls. */
export function useAskGestures(): Pick<
  Ask,
  "askDelete" | "askRename" | "resetPage" | "view" | "composer"
> & {
  deletable: boolean;
} {
  const { askDelete, askRename, resetPage, view, composer } = useAsk();
  // DELETE AND RENAME ARE OFFERED ONLY FOR A CONVERSATION WITH SOMETHING IN
  // IT: an empty one has nothing to delete or name, and a disabled entry was
  // an action that looked available and did nothing.
  return {
    askDelete,
    askRename,
    resetPage,
    view,
    composer,
    deletable: view.id !== null && view.turns.length > 0 && !view.deleted,
  };
}

/** Holds one conversation's state for the parts drawn under it. */
export function AskProvider({
  place,
  box,
  children,
}: {
  place: AskPlace;
  /** A draft that outlives this provider (the drawer's, kept across a close); its own where absent. */
  box?: DraftBox;
  children: ReactNode;
}) {
  const view = useConversation();
  const screen = usePageSnapshot();
  const page = place.withPage ? screen : null;
  const composer = useRef<HTMLTextAreaElement>(null);
  // THE DRAFT IS NOT THIS COMPONENT'S STATE: a keystroke renders the composer
  // alone, never the thread under it (`AskComposer.tsx` says why).
  const own = useDraftBox();
  const draft = box ?? own;
  const [removed, setRemoved] = useState<string | null>(null);
  // THE BROWSER PAGE GOES ONLY ONCE ADDED, by the site it was added on: it is
  // off by default, and the tab in front leaving that site (for another, a
  // page the app withholds, or a closed browser) takes it off (ADR-0187).
  const site = useSyncExternalStore(onFront, frontSite, () => null);
  const [browserSite, setBrowserSite] = useState<string | null>(null);
  useEffect(() => {
    if (browserSite !== null && site !== browserSite) setBrowserSite(null);
  }, [browserSite, site]);
  const browserAdded = browserSite !== null && browserSite === site;
  const [deleting, setDeleting] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<{ id: string; title: string } | null>(null);
  const [deleteFailed, setDeleteFailed] = useState<string | null>(null);
  const [handedBack, setHandedBack] = useState<string | null>(null);
  const opened = useOpenedCards();
  const waiting = useQueued();
  const running = openTurn(view);
  // THE SHELL'S ONE CLOCK, as every relative time on screen reads it: an
  // answer that ended between two ticks of a clock of its own read "in 1s".
  const now = useNow();
  const attachments = useAttachments(view.id, place.attach?.body ?? null);

  // THE MODEL'S STATE IS ASKED AGAIN AS THE CONVERSATION IS SHOWN, rather
  // than read from the frame's slow poll: a model signed in again since is
  // not refused, and one that went out since is said before the reader asks.
  useEffect(() => rereadViewer(), []);

  // AND THE ENGINE IS TOLD THAT A QUESTION IS ON ITS WAY, where one may be asked: as the
  // conversation is shown, and as the reader types after a pause.
  const mayAsk = place.unavailable === null && place.model === null;
  useEffect(() => {
    if (!mayAsk) return undefined;
    sayOpened();
    return draft.subscribe(sayOpened);
  }, [mayAsk, draft]);

  // A PAGE CHANGE PREPARED AGAINST THE SCREEN UNDER THE CONVERSATION is
  // stale once that screen moves; the screen says so on the bus.
  useEffect(
    () =>
      onBus("assistant.context.invalidate", ({ revision, revisions }) =>
        pageMoved(revision, revisions),
      ),
    [],
  );

  // THE PAGE GOES WITH THE NEXT QUESTION until the reader removes it, and a
  // removal lasts until they open ANOTHER page, which attaches itself.
  const attached = page && page.key !== removed ? page : null;
  const crumb = page?.title ?? "";

  // A QUESTION THE ENGINE TURNED AWAY UNSENT is put back in the box, so the
  // reader's words are not lost to the refusal (`bounce.ts`, the one rule the
  // notice and the box's wait read too). Into an EMPTY box only, never over
  // what the reader typed since, and ONCE per turn (`recordRestore`): a
  // conversation shown again does not put back a question the reader deleted.
  // The notice says the question is back only where it went: in this box.
  const last = view.turns.at(-1);
  const bounced = bouncedOf(view.turns);
  // The decision is the session's; this only draws again once made.
  const [, decided] = useState(0);
  const conversationId = view.id;
  useEffect(() => {
    if (!bounced || restoreOf(bounced.key) !== undefined) return;
    const held = draft.read();
    const put = held === "" ? bounced.question : null;
    if (put !== null) draft.write(put);
    recordRestore(
      bounced,
      conversationId,
      { box: draft, inBox: held === "" || held === bounced.question },
      put,
    );
    decided((n) => n + 1);
  }, [bounced, conversationId, draft]);
  const restored = bounced ? restoreOf(bounced.key) : undefined;
  const inBox = bounced && restored?.box === draft && restored.inBox ? bounced.key : null;

  // ONE THAT REACHED CREWLET AFTER ALL, as a read shows, takes its words back
  // out of the box unless the reader changed it since (`session.ts`): said
  // once, as its notice was, and whether they left this box.
  const reached = useReached();
  useEffect(() => {
    if (reached === null) return;
    const note = takeReached();
    if (note !== null) announce(reachedWords(note.emptied === draft));
  }, [reached, draft]);

  // A WAITING MESSAGE THE STORE COULD NOT KEEP (its conversation was never
  // created) comes back to the box, after anything typed since, and says why.
  const returned = useHandedBack();
  useEffect(() => {
    if (returned === null) return;
    const taken = takeHandedBack();
    if (taken === null) return;
    const held = draft.read();
    draft.write(held === "" ? taken.text : `${held}\n\n${taken.text}`);
    setHandedBack(taken.reason);
    announce(taken.reason);
  }, [returned, draft]);

  const waitSeconds =
    bounced?.refusal && locksTheBox(bounced.refusal) ? (waitLeft(bounced, now) ?? 0) : 0;
  const canStop = stoppable(running);
  // STOP SAYS ITS KEY in its tooltip, as the Ask button says its own, for a
  // reader with keys: Escape in the composer stops a running answer.
  const keyHints = useKeyHints();
  const stopTitle = keyHints
    ? `${SEND_LABELS.stop} (${pressText(keyRow("layer.close").presses[0]!)})`
    : SEND_LABELS.stop;

  const { model } = place;
  const disabledReason = useMemo(() => {
    if (view.opening !== null) {
      return view.opening.state === "reading"
        ? "Opening the conversation"
        : "The conversation is not open";
    }
    if (view.deleted) return "This conversation was deleted";
    if (view.fault === "protocol_mismatch") return "Reload to keep asking";
    if (model !== null) return model.short;
    if (view.stream === "reconnecting") return "Reconnecting to the answer";
    if (waitSeconds > 0) return `You can ask again ${fmtWait(waitSeconds)}`;
    return undefined;
  }, [view.opening, view.deleted, view.fault, model, view.stream, waitSeconds]);

  // THE PERSON'S OWN QUESTION IS ALWAYS SHOWN: the thread follows only while
  // it is read at its end, so a question sent while scrolled up would land out
  // of view behind "Jump to latest". Each ask brings the thread to its end once
  // the question is drawn.
  const thread = useRef<ChatThreadHandle>(null);
  const [asked, setAsked] = useState(0);
  useEffect(() => {
    if (asked > 0) thread.current?.scrollToLatest();
  }, [asked]);

  // A QUESTION CARRIES THE IMAGES IN THE COMPOSER, or, asked again by Try
  // again, the ones it was first sent with. One that cannot join the message
  // already waiting stays in the box, which says why.
  const { take } = attachments;
  const ready = attachments.drafts.filter((d) => d.state === "ready" && d.file).length;
  const ask = useCallback(
    (text: string, again?: readonly AssistantFileRef[]) => {
      const question = text.trim();
      if (question === "" || !questionFits(question)) return;
      const refused = queueRefusal(question, again?.length ?? ready);
      if (refused !== null) {
        announce(refused);
        return;
      }
      draft.write("");
      setAsked((n) => n + 1);
      const outcome = askMessage({
        text: question,
        page: attached,
        attachments: [...(again ?? take())],
        browserPage: browserAdded ? browserSite : null,
      });
      if (outcome === "queued") announce(`Queued. ${QUEUED_WORDS}.`);
    },
    [attached, take, draft, ready, browserAdded, browserSite],
  );
  // A PLAN STEP IN THE DESKTOP BROWSER carries no question of the person's:
  // the engine words it from the step, and the run is drawn inside that step.
  const askInBrowser = useCallback(
    (request: AssistantBrowserRequest, step: AssistantTurnBrowser) =>
      send("", attached, [], "ask", { request, step }),
    [attached],
  );
  // A PLAN'S OWN QUESTION (its runner, or the person's Prepare or Do it on a
  // step) is not the person's words: the engine words it from the step, what
  // they are typing and attaching stays in the composer, and one the engine
  // turns away goes back to the plan, never into the box.
  const askForPlan = useCallback(
    (request: AssistantPlanStepRequest, asked: AssistantTurnAsked) =>
      send("", attached, [], "ask", undefined, { request, asked }),
    [attached],
  );
  // A BRIEF IS OF THE PAGE AS IT IS NOW, attached whatever the chip says: it
  // is what the brief is about. What the reader was typing stays in the box.
  const brief = useCallback(() => {
    if (page === null) return;
    setAsked((n) => n + 1);
    void send(briefQuestion(page.context), page, [], "brief");
  }, [page]);

  const fill = useCallback(
    (text: string) => {
      draft.write(text);
      requestAnimationFrame(() => {
        const field = composer.current;
        if (!field) return;
        field.focus();
        field.setSelectionRange(text.length, text.length);
      });
    },
    [draft],
  );

  const onPaste = (event: ClipboardEvent<HTMLTextAreaElement>) => {
    const files = Array.from(event.clipboardData.files);
    if (files.length === 0) return;
    // A SCREENSHOT IS PASTED AS AN IMAGE ALONE; text copied with a picture
    // still lands in the box as text.
    if (event.clipboardData.getData("text/plain") === "") event.preventDefault();
    attachments.add(files);
  };

  // A CONVERSATION STARTED ELSEWHERE (a room's catch up, continued here) is
  // opened as this one, read again from the engine under this session.
  const queuedConversation = useQueuedConversation();
  useEffect(() => {
    if (queuedConversation === null) return;
    const id = takeQueuedConversation();
    if (id === null) return;
    void openConversation(id).catch(() => {
      // A conversation that is gone (cleared in another tab, purged) is not
      // opened: the conversation stays where it was.
    });
  }, [queuedConversation]);

  // A QUESTION TYPED ELSEWHERE (the palette's row) is asked at once where
  // this conversation could ask it now, and otherwise waits in the box for
  // the person to send when the running answer ends. One a screen offered
  // (a draft) always waits in the box: it is the person's to send. ONE ABOUT
  // SOMETHING A SCREEN SHOWS starts a new conversation with the page attached
  // first, and is decided on the next draw, against that conversation.
  const queued = useQueuedQuestion();
  const [taken, setTaken] = useState<QueuedQuestion | null>(null);
  useEffect(() => {
    if (queued === null) return;
    const question = takeQueuedQuestion();
    if (question === null) return;
    if (question.fresh) {
      newConversation();
      setRemoved(null);
      announce("New conversation");
    }
    setTaken(question);
  }, [queued]);
  useEffect(() => {
    if (taken === null) return;
    setTaken(null);
    const { text, send, fresh } = taken;
    if (send && running === null && disabledReason === undefined && questionFits(text.trim())) {
      // The composer's images are files of the conversation just left.
      ask(text, fresh ? [] : undefined);
    } else {
      fill(text);
    }
  }, [taken, running, disabledReason, ask, fill]);

  const { onComposerKey } = place;
  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (onComposerKey?.(event)) return;
    // ESCAPE STOPS A RUNNING ANSWER FIRST, and is claimed, so the holder and
    // a peek under it stay open; the next Escape is the holder's.
    if (canStop && matchesRow("layer.close", event.nativeEvent)) {
      event.preventDefault();
      void stop();
      return;
    }
    // UP IN AN EMPTY BOX brings back the last question to edit.
    if (event.key === "ArrowUp" && draft.read() === "" && last) {
      event.preventDefault();
      draft.write(last.question);
    }
  };

  const openHere = (target: InAppTarget, cardId?: string) => {
    if (cardId) markOpened(cardId);
    emit("assistant.navigation.open", { path: target.path, query: target.query, mode: "here" });
  };

  const value: Ask = {
    place,
    view,
    now,
    draft,
    composer,
    thread,
    page,
    attached,
    frontSite: site,
    browserAdded,
    addBrowserPage: () => {
      if (site === null) return;
      setBrowserSite(site);
      announce(`The browser page on ${site} added to this question`);
    },
    removeBrowserPage: () => {
      setBrowserSite(null);
      announce("The browser page removed from this question");
    },
    attachments,
    disabledReason,
    stoppable: canStop,
    queued: waiting,
    readyImages: ready,
    handedBack,
    dismissHandedBack: () => setHandedBack(null),
    stopTitle,
    inBox,
    opened,
    deleteFailed,
    deleting,
    renaming,
    ask,
    askInBrowser,
    askForPlan,
    brief,
    fill,
    removePage: () => {
      if (!page) return;
      setRemoved(page.key);
      announce(`${crumb} removed from this question`);
    },
    addPage: () => {
      setRemoved(null);
      announce(`${crumb} added to this question`);
    },
    openHere,
    onKeyDown,
    onPaste,
    askDelete: (id) => {
      const target = id ?? view.id;
      if (target !== null) setDeleting(target);
    },
    setDeleting,
    setDeleteFailed,
    askRename: (id, title) => {
      const target = id ?? view.id;
      if (target !== null) setRenaming({ id: target, title: title ?? view.title });
    },
    setRenaming,
    resetPage: () => setRemoved(null),
  };
  return <AskContext.Provider value={value}>{children}</AskContext.Provider>;
}

/**
 * Ask Crewlet with no model: it needs one, chosen in Settings › Models & Fleets alone,
 * where a reader who may choose it (the engine's `can_assign`) is sent. Anybody
 * else reads why, with no way there. Neither is shown a model or a picker.
 */
function NoModel({ unavailable }: { unavailable: AssistantUnavailable }) {
  const mayChoose = useViewer().assistantCanAssign;
  return (
    <EmptyState
      icon={<LockGlyph size="lg" />}
      title={unavailable.title}
      description={
        mayChoose
          ? "Ask Crewlet needs a model to answer. Choose one in Settings › Models & Fleets; any of the company's models a helper can run on will do."
          : unavailable.body
      }
      action={
        mayChoose ? (
          <Button
            size="small"
            variant="secondary"
            onClick={() =>
              emit("assistant.navigation.open", {
                path: ["settings", "models"],
                query: {},
                mode: "here",
              })
            }
          >
            Model settings
          </Button>
        ) : undefined
      }
    />
  );
}

/** The conversation: the home until a question is asked, then its turns; or why the reader may not ask. */
export function AskThread({
  label = "Conversation",
  column = false,
  onNew,
}: {
  label?: string;
  /** Hold the turns to one centred column: a page of its own, much wider than a line of an answer. */
  column?: boolean;
  /** Leave for a new conversation, as the holder's own New conversation does. */
  onNew: () => void;
}) {
  const a = useAsk();
  const { unavailable, admin, name } = a.place;
  if (unavailable !== null) {
    if (unavailable.reason === "no_model") return <NoModel unavailable={unavailable} />;
    return (
      <EmptyState
        icon={<LockGlyph size="lg" />}
        title={unavailable.title}
        description={unavailable.body}
      />
    );
  }
  if (a.view.opening !== null) return <AskOpening opening={a.view.opening} onNew={onNew} />;
  return (
    <ChatThread ref={a.thread} label={label} busy={openTurn(a.view) !== null} column={column}>
      {a.deleteFailed !== null ? (
        <Callout variant="warning" role="alert">
          {a.deleteFailed}
        </Callout>
      ) : null}
      {/* A THREAD THAT CANNOT BE DRAWN keeps the composer and its ways out: a
          turn's failure stays in its turn (`Thread.tsx`), and anything else
          in the thread is caught here, reset by another conversation. */}
      <RecoveringBoundary
        className="ask-thread-body"
        resetKey={a.view.id ?? ""}
        fallback={(error, retry) => (
          <DrawFailed
            title="This conversation could not be shown"
            error={error}
            alert
            actions={
              <>
                <Button size="small" variant="secondary" onClick={retry}>
                  Try again
                </Button>
                {/* A CONVERSATION NOT YET CREATED has no id, so a new one
                    changes no key: the press draws the thread again itself. */}
                <Button
                  size="small"
                  variant="secondary"
                  onClick={() => {
                    onNew();
                    retry();
                  }}
                >
                  New conversation
                </Button>
              </>
            }
          >
            Start a new conversation to keep asking, or try again. If this keeps happening, copy the
            details for a report.
          </DrawFailed>
        )}
      >
        {a.view.turns.length === 0 ? (
          <Home
            name={name}
            page={a.page}
            onBrief={a.brief}
            onAsk={a.ask}
            onFill={a.fill}
            now={a.now}
          />
        ) : (
          <Thread
            view={a.view}
            now={a.now}
            opened={a.opened}
            on={{
              approve: (proposal) => void approve(proposal),
              decline: (proposal) => void decline(proposal),
              prepareAgain: (proposal) => a.ask(prepareAgainQuestion(proposal)),
              openHere: (target, cardId) => a.openHere(target, cardId),
              ask: (question) => a.ask(question),
              askInBrowser: (request, step) => a.askInBrowser(request, step),
              askForPlan: (request, asked) => a.askForPlan(request, asked),
              stopRun: (turnId, cause) => void stopTurn(turnId, cause),
              undo: undoAction,
            }}
            retryDisabledReason={a.disabledReason}
            inBox={a.inBox}
            technical={admin}
            onRetry={(text, _attachments, mode) => (mode === "brief" ? a.brief() : a.ask(text))}
            onReconnect={reconnect}
          />
        )}
        {a.queued ? (
          <QueuedBubble
            key={a.queued.serial}
            conversation={a.view.id}
            message={a.queued}
            turn={openTurn(a.view)}
          />
        ) : null}
      </RecoveringBoundary>
      {a.view.deleted ? (
        <Callout
          variant="warning"
          role="status"
          title="This conversation was deleted"
          action={
            <Button size="small" variant="secondary" onClick={onNew}>
              New conversation
            </Button>
          }
        >
          It is no longer in your history, so it takes no more questions. What you typed stays in
          the box for a new conversation.
        </Callout>
      ) : null}
    </ChatThread>
  );
}

/** A conversation on its way, or one that could not be opened, in place of the conversation. */
function AskOpening({ opening, onNew }: { opening: Opening; onNew: () => void }) {
  const fresh = (
    <Button size="small" variant="secondary" onClick={onNew}>
      New conversation
    </Button>
  );
  switch (opening.state) {
    case "reading":
      return (
        <div className="ask-opening ask-opening--reading">
          <Skeleton variant="text" rows={5} label="Reading this conversation" />
        </div>
      );
    case "missing":
      return (
        <div className="ask-opening">
          <EmptyState
            icon={<MessageSquareGlyph size="lg" />}
            title="This conversation isn't in your history"
            description="It may have been deleted, or it is somebody else's. Conversations are kept for 30 days."
            action={fresh}
          />
        </div>
      );
    case "failed":
      return (
        <div className="ask-opening">
          <EmptyState
            icon={<CircleAlertGlyph size="lg" />}
            title="This conversation could not be read"
            description={`${opening.sentence ?? NOT_SENT} Nothing in it was changed.`}
            action={
              <Inline gap={2} wrap>
                <Button
                  size="small"
                  variant="primary"
                  onClick={() => void openConversation(opening.id).catch(() => {})}
                >
                  Try again
                </Button>
                {fresh}
              </Inline>
            }
          />
        </div>
      );
  }
}

/** The composer and what stands above it; nothing where the reader may not ask. */
export function AskFoot() {
  const a = useAsk();
  const { model, admin, attach, unavailable } = a.place;
  // NO COMPOSER WHERE NO CONVERSATION CAN BE: the reader may not ask, or the
  // one asked for is not theirs to open.
  if (unavailable !== null || a.view.opening?.state === "missing") return null;
  const { attachments, disabledReason, page, attached, frontSite: browserSite, browserAdded } = a;
  const crumb = page?.title ?? "";
  // WHY NO IMAGE IS TAKEN NOW, as the Attach button and the drop overlay say it.
  const dropClosed = disabledReason ?? attach?.short;
  return (
    <>
      {model ? (
        <Callout
          variant="warning"
          className="assistant-model-notice"
          title={model.title}
          action={
            admin ? (
              <Button
                size="small"
                variant="secondary"
                onClick={() =>
                  emit("assistant.navigation.open", {
                    path: ["settings", "models"],
                    query: {},
                    mode: "here",
                  })
                }
              >
                Model settings
              </Button>
            ) : undefined
          }
        >
          {model.body}
        </Callout>
      ) : null}
      {a.handedBack !== null ? (
        <RefusalStrip className="assistant-attach-refusal" onDismiss={a.dismissHandedBack}>
          {a.handedBack}
        </RefusalStrip>
      ) : null}
      {attachments.refusal !== null ? (
        <RefusalStrip className="assistant-attach-refusal" onDismiss={attachments.dismiss}>
          {attachments.refusal}
        </RefusalStrip>
      ) : null}
      {/* IMAGES DROPPED ANYWHERE ON THE COMPOSER are attached; the button in
          its foot is the keyboard's way to the same. THE DROP IS ALWAYS
          TAKEN, so a file never replaces the dashboard in the tab: where none
          may be attached, the overlay and the refusal say why, as the Attach
          button does. */}
      <FileDrop
        title={dropClosed ?? "Drop images to attach them"}
        hint={dropClosed === undefined ? ATTACH_HINT : undefined}
        onFiles={(dropped) =>
          disabledReason === undefined
            ? attachments.add(dropped.map((d) => d.file))
            : attachments.refuse(`${disabledReason}, so nothing was attached.`)
        }
      >
        <AskComposer
          ref={a.composer}
          box={a.draft}
          id={ASSISTANT_COMPOSER_ID}
          label="Ask Crewlet"
          onSubmit={(text) => {
            if (!attachments.uploading) a.ask(text);
          }}
          onKeyDown={a.onKeyDown}
          onPaste={disabledReason === undefined ? a.onPaste : undefined}
          sendHint={false}
          maxLength={ASSISTANT_INPUT_MAX_RUNES}
          placeholder={
            a.view.turns.length === 0 ? "Ask about agents, tasks or spend" : "Ask a follow-up"
          }
          disabledReason={disabledReason}
          attachmentsLabel="Attached to this question"
          attachments={
            page === null && browserSite === null && attachments.drafts.length === 0 ? undefined : (
              <>
                {page === null ? null : attached ? (
                  <Tag
                    size="sm"
                    appearance="outline"
                    leadingIcon={<LayoutDashboardGlyph size="xs" />}
                    title="Ask Crewlet can see this page"
                    onRemove={a.removePage}
                    removeAriaLabel={`Remove ${crumb} from this question`}
                  >
                    {crumb}
                  </Tag>
                ) : (
                  <Button
                    size="small"
                    variant="ghost"
                    leadingIcon={<PlusGlyph size="sm" />}
                    aria-label={`Add ${crumb} to this question`}
                    onClick={a.addPage}
                  >
                    Add this page
                  </Button>
                )}
                {browserSite === null ? null : browserAdded ? (
                  <Tag
                    size="sm"
                    appearance="outline"
                    leadingIcon={<GlobeGlyph size="xs" />}
                    title="Ask Crewlet can see this browser page's address, title and selection"
                    onRemove={a.removeBrowserPage}
                    removeAriaLabel={`Remove the browser page on ${browserSite} from this question`}
                  >
                    {`Browser: ${browserSite}`}
                  </Tag>
                ) : (
                  <Button
                    size="small"
                    variant="ghost"
                    leadingIcon={<PlusGlyph size="sm" />}
                    aria-label={`Add the browser page on ${browserSite} to this question`}
                    onClick={a.addBrowserPage}
                  >
                    Add the browser page
                  </Button>
                )}
                {attachments.drafts.map((d) => (
                  <AttachmentChip
                    key={d.key}
                    name={d.name}
                    preview={d.preview}
                    state={d.state}
                    onRemove={() => {
                      attachments.remove(d.key);
                      announce(`${d.name} removed from this question`);
                    }}
                  />
                ))}
              </>
            )
          }
          actions={
            <FilePickButton
              size="small"
              variant="ghost"
              leadingIcon={<PaperclipGlyph size="sm" />}
              accept={ATTACH_ACCEPT}
              disabledReason={dropClosed}
              onFiles={(picked) => attachments.add(picked.map((p) => p.file))}
            >
              Attach image
            </FilePickButton>
          }
          trailing={(text) => {
            // STOP WHILE THE BOX IS EMPTY, SEND WHILE IT HOLDS WORDS: a pointer
            // queues a message exactly as Enter does, and Escape still stops.
            const stops = a.stoppable && text.trim() === "";
            const queues = holdsMessages();
            return (
              <SendButton
                mode={stops ? "stop" : "send"}
                labels={SEND_LABELS}
                title={stops ? a.stopTitle : queues ? QUEUE_TITLE : undefined}
                onPress={stops ? () => void stop() : () => a.ask(text)}
                disabledReason={
                  stops
                    ? openTurn(a.view)?.stopping
                      ? "Stopping"
                      : undefined
                    : (disabledReason ??
                      (text.trim() === ""
                        ? "Type a question first"
                        : attachments.uploading
                          ? "Images are still uploading"
                          : (queueRefusal(text, a.readyImages) ?? undefined)))
                }
              />
            );
          }}
        />
      </FileDrop>
      <Text as="p" variant="caption" tone="tertiary" className="assistant-disclaimer">
        Ask Crewlet can be wrong. Check before you approve.
      </Text>
      <InstructionsInUse />
    </>
  );
}

/** Where answers follow instructions, a quiet link to where they are set; nothing otherwise. */
function InstructionsInUse() {
  const { data } = useQuery("assistant_instructions");
  const inUse = layersInUse(data);
  if (!inUse.company && !inUse.mine) return null;
  const whose =
    inUse.company && inUse.mine
      ? "the company's instructions and your own"
      : inUse.mine
        ? "your instructions"
        : "the company's instructions";
  const path = ["settings", "ask-crewlet"];
  return (
    <Text as="p" variant="caption" tone="tertiary" className="assistant-disclaimer">
      <Link
        variant="subtle"
        size="inherit"
        href={href(path)}
        title={`Answers follow ${whose}. Change them in Settings, Ask Crewlet.`}
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
          e.preventDefault();
          emit("assistant.navigation.open", { path, query: {}, mode: "here" });
        }}
      >
        Instructions in use
      </Link>
    </Text>
  );
}

/** Delete's confirmation, for the conversation [Ask.deleting] names. */
export function AskDeleteConfirm() {
  const a = useAsk();
  const toast = useToast();
  const { onDeleted } = a.place;
  const target = a.deleting;
  return (
    <ConfirmModal
      open={target !== null}
      destructive
      size="sm"
      title="Delete this conversation?"
      message="It is removed from your history. Any approval still waiting in it is withdrawn."
      confirmLabel="Delete conversation"
      cancelLabel="Cancel"
      onClose={() => a.setDeleting(null)}
      onConfirm={async () => {
        if (target === null) return;
        try {
          await deleteConversation(target);
          a.setDeleteFailed(null);
          a.setDeleting(null);
          onDeleted?.(target);
          toast.show({
            variant: "success",
            title: "Conversation deleted",
            message: "It is no longer in your history.",
          });
        } catch (err) {
          a.setDeleteFailed(deleteRefusal(err));
          a.setDeleting(null);
        }
      }}
    />
  );
}

/** What a title the engine would refuse is told, before Save; undefined for one it takes. */
export function titleProblem(title: string): string | undefined {
  const words = oneLine(title);
  if (words === "") return "Give it a title.";
  const length = [...words].length;
  if (length > ASSISTANT_TITLE_MAX_RUNES) {
    return `At most ${ASSISTANT_TITLE_MAX_RUNES} characters; this is ${length}.`;
  }
  return undefined;
}

/**
 * Rename's dialog on [Ask.renaming]: one line of 1 to 60 characters, Enter
 * saves, Escape cancels, and the engine's refusal is said under the field.
 */
export function AskRename() {
  const a = useAsk();
  const target = a.renaming;
  if (target === null) return null;
  return <RenameDialog key={target.id} target={target} onClose={() => a.setRenaming(null)} />;
}

function RenameDialog({
  target,
  onClose,
}: {
  target: { id: string; title: string };
  onClose: () => void;
}) {
  const [value, setValue] = useState(target.title);
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<string | null>(null);
  const toast = useToast();
  const wrong = titleProblem(value);
  const save = async () => {
    if (busy || wrong !== undefined) return;
    if (oneLine(value) === target.title.trim()) {
      onClose();
      return;
    }
    setBusy(true);
    setRefused(null);
    try {
      await renameConversation(target.id, value);
      onClose();
      toast.show({ variant: "success", title: "Conversation renamed" });
    } catch (err) {
      setRefused(renameRefusal(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      open
      onClose={onClose}
      title="Rename conversation"
      size="sm"
      placement="top"
      closeDisabledReason={busy ? "Renaming" : undefined}
      footer={
        <>
          <Button
            size="small"
            variant="ghost"
            disabledReason={busy ? "Renaming" : undefined}
            onClick={onClose}
          >
            Cancel
          </Button>
          <Button
            size="small"
            variant="primary"
            loading={busy}
            disabledReason={wrong}
            onClick={() => void save()}
          >
            Save
          </Button>
        </>
      }
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          void save();
        }}
      >
        <FormField
          label="Title"
          error={value === target.title ? undefined : (wrong ?? refused ?? undefined)}
        >
          {(field) => (
            <Input
              id={field.id}
              aria-describedby={field.describedBy}
              aria-invalid={field.invalid}
              width="full"
              autoFocus
              value={value}
              onChange={(event) => {
                setValue(event.target.value);
                setRefused(null);
              }}
            />
          )}
        </FormField>
      </form>
    </Modal>
  );
}

/** What a rename the engine did not take says: its own words where it gave them. */
export function renameRefusal(err: unknown): string {
  if (err instanceof RestError) {
    if (err.unanswered) return "Crewlet could not be reached. Check your connection and try again.";
    const words = err.detail || err.sentence;
    if (words) return words;
  }
  return "The conversation could not be renamed. Try again.";
}
