/**
 * What a person holding a seat's browser acts by, beside its picture: the
 * page's bar, what the page asks (`PageAsks.tsx`), what became of their input
 * and of a copy, the text field and the tabs, and the capture of their keys
 * and pointer (`capture.ts`), whose picture's props go to the panel
 * ([HoldingProps.onPicture]). One is drawn for each hold, so nothing of one
 * hold's, typed, copied or asked, outlives it. While the page's parts are
 * drawn, its tabs among them, the panel's own list of the tabs gives way
 * ([HoldingProps.onTabs]), so one list of them is drawn: the newest view's
 * read, held with the rest while the page takes nothing.
 *
 * # When the page takes input
 *
 * Only while the browser is held, not checked, and its box plays input
 * (`outbox.ts`, `accepting`); and its stream is open and its newest view read,
 * of the boot the outbox sends under, since a dialog's or a select's id names
 * another in another boot, and a stream behind another panel's can show a
 * boot the browser has left. Meanwhile the page's parts are held, and one
 * line says why: a view this build cannot read as that, since its picture is
 * live, and with what reloading the dashboard costs. While the picture is not
 * live, only the answers to what the page asks go: they need no picture, and
 * a page's dialog can hold its frames up until it is answered, but the
 * pointer, the keys, the bar, the tabs and the text field would act on a page
 * the person cannot see. A picture not seen here, its stream stopped, draws
 * none of it, the layer saying how to see it again; nor does a box that plays
 * no input, which says so while the hold lasts, Hand back alone left beside
 * it.
 *
 * # In this order
 *
 * The bar first, with how keys leave the page beside it; then what comes by
 * itself, what the page asks first, so it stands near the picture even on a
 * phone; then the text field and the tabs, which what comes by itself moves:
 * a pointer's press of them is taken only once they have stood where they are
 * (`presses.ts`), and of the bar alike, which what the layer says above it
 * moves, the idle warning for one. On a phone the tabs fold under their
 * count.
 *
 * # When the person did it
 *
 * Every answer, press and word goes at the instant its DOM event says the
 * person made it (`timeStamp`), as the capture's events do, so how fast it
 * showed counts a busy page's wait to read it (`outbox.ts`): a click's, the
 * key's that pressed an answer, and a choice's, of the pointer's press or the
 * Enter the page's list took it on. A word kept out sends nothing the person
 * did, so it dates nothing.
 *
 * # Heard once
 *
 * What this draws is heard from the layer's one live region
 * ([HoldingProps.onHeard]), each as it comes, and again where the same words
 * come of a new refusal, ask or copy. Each report names the layer's own facts
 * it was drawn beside ([HoldingProps.step]), so the layer says a change of
 * both whole.
 *
 * # How fast it shows
 *
 * While the hold lives, each picture the panel paints tells the outbox which
 * batches it is the first to show ([BrowserScreen.onPaint], [Outbox.painted]),
 * which times them; a panel nobody holds from asks for no paints, so a
 * watcher's stream keeps no tags.
 *
 * Nothing a person types, pastes or copies is logged here, nor kept past its
 * use: the text field's words go as they are sent, a prompt's with its dialog,
 * a copy's at the next copy, and all of them with the hold.
 */

import {
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type RefObject,
} from "react";
import { Button, Callout, FormField, RefusalStrip, Textarea } from "@crewlethq/ui";

import type { BrowserScreen } from "~/lib/useBrowserStream.ts";
import { authorityWords } from "~/lib/refusal.ts";
import type { BrowserInputEvent } from "~/protocol/types.ts";
import { useCapture, type Capture, type CaptureOutbox } from "./capture.ts";
import { ByHand, useCopying } from "./Copying.tsx";
import {
  acted,
  actedAt,
  outboxOf,
  type CopyAnswer,
  type InputAsk,
  type InputNotice,
  type Outbox,
} from "./outbox.ts";
import { PageAskSlot, askHeard, blocking, pageAsks, type Answering } from "./PageAsks.tsx";
import { PagePresses, PageTabs, TabName, tabWords } from "./PageBar.tsx";
import {
  BY_HAND,
  INPUT_WORDS,
  KEYS_HELP,
  ON_TAB,
  PAUSED_WORDS,
  REFUSED_UNKNOWN,
  REFUSED_WORDS,
  SINK_HELP,
  SINK_LABEL,
  TEXT_HELP,
  TEXT_LABEL,
  TEXT_SEND,
  UNAVAILABLE_TITLE,
  UNAVAILABLE_WORDS,
  fileWords,
  keptOutWords,
  refusedWords,
} from "./pageWords.ts";
import { PictureStood, useStillPresses } from "./presses.ts";
import type { ControlStore } from "./store.ts";

/** The picture's props while the person's pointer acts on the page: spread on its `<img>`. */
export type PictureProps = Capture["picture"];

/**
 * A sentence true now, for the layer's live region, and what makes it news:
 * its words, or its `key` where they change as time passes and say nothing new
 * by it, or where the same words of a later fact are news again.
 */
export interface Fact {
  words: string;
  key?: string;
}

export interface HoldingProps {
  store: ControlStore;
  /** The hold's phase: only `held` takes input. */
  phase: "held" | "suspended" | "handing_back";
  /** The store waits on a renewal to say the hold lives. */
  checking: boolean;
  screen: Pick<BrowserScreen, "frame" | "view" | "viewRefused" | "state" | "stop" | "onPaint">;
  /** Whether the panel's picture is live: drawn, and not dimmed. */
  live: boolean;
  /** The picture's props while the pointer acts on the page, null while it does not. */
  onPicture?: ((picture: PictureProps | null) => void) | undefined;
  /** Whether the page's parts are drawn, its tabs as presses among them: false once they are not. */
  onTabs?: ((drawn: boolean) => void) | undefined;
  /** Where the picture's keys are read while they are: the layer knows them leaving by it. */
  sink: RefObject<HTMLTextAreaElement | null>;
  /** The layer's own facts as it draws this, by their keys: each report names them. */
  step: string;
  /** What the layer's live region is to say of this, beside step: as drawn, and at each change. */
  onHeard: (facts: readonly Fact[], step: string) => void;
  /** Hands the keyboard to the controls, none of their presses: a press on the picture went nowhere. */
  away: () => void;
}

const noticeKeys = new WeakMap<InputNotice, number>();
let notices = 0;

/** A notice's own key: the same refusal twice is two facts. */
function noticeKey(notice: InputNotice): string {
  let n = noticeKeys.get(notice);
  if (n === undefined) {
    n = ++notices;
    noticeKeys.set(notice, n);
  }
  return `notice ${n}`;
}

/** What a notice says. */
function noticeWords(notice: InputNotice): string {
  switch (notice.kind) {
    case "refused":
      if (notice.reason === null) return REFUSED_UNKNOWN;
      return refusedWords(REFUSED_WORDS[notice.reason], notice.typed);
    case "kept_out":
      return keptOutWords(notice.typed);
    case "lost":
      return INPUT_WORDS.lost;
    case "unplayed":
      return `${INPUT_WORDS.unplayed} ${authorityWords("Acting in a seat's browser", notice.refusal)}`;
    case "unreadable":
      return INPUT_WORDS.unreadable;
    case "too_long":
      return INPUT_WORDS.tooLong;
    case "restarted":
      return INPUT_WORDS.restarted;
    case "moved":
      return INPUT_WORDS.moved;
  }
}

/**
 * The outbox as the panel sends by it, and tells of its paints: an act goes at
 * the instant the person made it, so a push, a copy and the word each require one, where the outbox
 * would date an act given none as now. A release may go with none, as the
 * person's hands leave, which is nothing they did on the page.
 */
interface Sender extends Pick<
  Outbox,
  "state" | "subscribe" | "accepting" | "release" | "dismissAsk" | "painted" | "moved"
> {
  push(events: BrowserInputEvent[], at: number): boolean;
  copy(after: BrowserInputEvent[], at: number): Promise<CopyAnswer>;
  confirmAsk(ask: InputAsk, at: number): void;
}

export function Holding({
  store,
  phase,
  checking,
  screen,
  live,
  onPicture,
  onTabs,
  sink,
  step,
  onHeard,
  away,
}: HoldingProps) {
  const outbox: Sender = outboxOf(store);
  const box = useSyncExternalStore(outbox.subscribe, outbox.state);
  // EACH PICTURE PAINTED times the batches it is the first to show (the module
  // doc's "How fast it shows").
  const { onPaint } = screen;
  useEffect(() => onPaint(outbox.painted), [onPaint, outbox]);
  // NOT SEEN HERE, its stream stopped, the page is not this panel's to act
  // on: the layer says how to see it again. Nor is it where the box plays no
  // input: then only that is said.
  const held = phase === "held" && screen.stop === null && !box.unavailable;
  const streaming = screen.state === "live" && !screen.viewRefused;
  const view =
    held && streaming && box.boot !== "" && screen.view?.boot === box.boot ? screen.view : null;
  const answering = view !== null && outbox.accepting();
  const capturing = answering && live;
  /** Why nothing goes now, or undefined where the answers to what the page asks do. */
  const paused =
    held && !answering
      ? checking
        ? PAUSED_WORDS.checking
        : screen.state === "live" && screen.viewRefused
          ? PAUSED_WORDS.unreadable
          : PAUSED_WORDS.waiting
      : undefined;
  /** Why the picture, the keys, the bar, the tabs and the text field act on nothing now. */
  const blind = paused ?? (capturing ? undefined : PAUSED_WORDS.blind);

  const copying = useCopying(outbox);
  const { wentOn } = copying;
  const acting: CaptureOutbox = useMemo(
    () => ({
      accepting: () => outbox.accepting(),
      push: (events, at) => {
        const queued = outbox.push(events, at);
        if (queued && events.some(acted)) wentOn();
        return queued;
      },
      copy: (after, at) => outbox.copy(after, at),
      release: (at) => outbox.release(at),
      moved: () => outbox.moved(),
    }),
    [outbox, wentOn],
  );
  // BLIND, the capture takes nothing: the text field's words stay where they are.
  const unseeing: CaptureOutbox = useMemo(
    () => ({
      accepting: () => false,
      push: () => false,
      copy: () => Promise.resolve<CopyAnswer>({ kind: "lost" }),
      release: acting.release,
      moved: () => {},
    }),
    [acting],
  );

  // THE ASK DRAWN, and whether it holds the page's input up: only then does
  // Tab reach it from the picture.
  const askEl = useRef<HTMLDivElement | null>(null);
  const asking = useRef(false);
  const keys = useRef<HTMLButtonElement | null>(null);
  const pictureStood = useContext(PictureStood);
  const capture = useCapture({
    outbox: capturing ? acting : unseeing,
    frame: () => screen.frame?.meta ?? null,
    stood: (at) => pictureStood(actedAt(at)),
    onCopy: copying.onCopy,
    onLeave: () => keys.current?.focus(),
    asked: () => (asking.current ? askEl.current : null),
    away,
  });
  const sinkRef = capture.sink.ref;
  const attachSink = useCallback(
    (el: HTMLTextAreaElement | null) => {
      sink.current = el;
      const detach = sinkRef(el);
      return () => {
        sink.current = null;
        detach?.();
      };
    },
    [sink, sinkRef],
  );
  const { picture, leave } = capture;
  useLayoutEffect(() => {
    onPicture?.(capturing ? picture : null);
    // HELD WITHOUT ITS PICTURE, the person's hands leave the page.
    if (!capturing) leave();
  }, [onPicture, capturing, picture, leave]);
  useLayoutEffect(() => () => onPicture?.(null), [onPicture]);
  useLayoutEffect(() => {
    onTabs?.(held);
  }, [onTabs, held]);
  useLayoutEffect(() => () => onTabs?.(false), [onTabs]);

  const asks = held ? pageAsks(view, box.ask) : [];
  asking.current = asks[0] !== undefined && blocking(asks[0]);

  // AN ANSWER OUT holds its ask until the page drops it or a refusal comes.
  const [sent, setSent] = useState<{
    key: string;
    pressed: string;
    notice: InputNotice | null;
  } | null>(null);
  const out =
    sent !== null &&
    asks.some((ask) => ask.key === sent.key) &&
    (box.notice === null || box.notice === sent.notice)
      ? { key: sent.key, pressed: sent.pressed }
      : null;
  // A PROMPT'S ANSWER GOES WITH ITS DIALOG, as a view read says it closed.
  const [drafts, setDrafts] = useState<ReadonlyMap<string, string>>(new Map());
  const open = view?.dialogs.map((d) => `dialog ${view.boot} ${d.id}`).join("\n") ?? null;
  useLayoutEffect(() => {
    if (open === null) return;
    const still = new Set(open.split("\n"));
    setDrafts((was) => {
      const kept = [...was].filter(([key]) => still.has(key));
      return kept.length === was.size ? was : new Map(kept);
    });
  }, [open]);

  const answers: Answering = {
    held: paused,
    sent: out,
    answer: (key, pressed, events, at) => {
      if (acting.push(events, at)) setSent({ key, pressed, notice: box.notice });
    },
    word: (ask, through, at) => {
      if (through) outbox.confirmAsk(ask, at);
      else outbox.dismissAsk(ask);
    },
    back: capture.focus,
    onPicture: () => sink.current !== null && document.activeElement === sink.current,
    draft: (key) => drafts.get(key) ?? "",
    setDraft: (key, text) => setDrafts((was) => new Map(was).set(key, text)),
  };

  const notice = held && box.notice ? noticeWords(box.notice) : null;
  const front = view?.tabs.find((t) => t.front);
  const chooser = held ? (view?.file_chooser ?? null) : null;
  const chooserTab =
    chooser && chooser.tab !== front?.id
      ? (view?.tabs.find((t) => t.id === chooser.tab) ?? null)
      : null;
  const chooserWords = chooser && fileWords(chooser.multiple);

  // A BOX THAT PLAYS NO INPUT is said for as long as the hold lasts, seen or not.
  const watchOnly = phase !== "handing_back" && box.unavailable;

  // WHAT IS HEARD, each fact as it comes.
  const facts: Fact[] = [];
  if (watchOnly) facts.push({ words: UNAVAILABLE_WORDS, key: UNAVAILABLE_WORDS });
  if (held && blind) facts.push({ words: blind, key: blind });
  if (asks[0]) facts.push({ words: askHeard(asks[0], capturing), key: asks[0].key });
  if (box.notice && notice) facts.push({ words: notice, key: noticeKey(box.notice) });
  if (held && copying.said) facts.push({ words: copying.said.words, key: "copy" });
  if (copying.unwritten) facts.push({ words: BY_HAND.words, key: "by hand" });
  if (chooser && chooserWords) {
    const where = chooserTab ? ` ${ON_TAB} ${tabWords(chooserTab)}.` : "";
    facts.push({
      words: `${chooserWords}${where}`,
      key: `file ${view?.boot} ${chooser.tab} ${chooser.multiple}`,
    });
  }
  const heardKey = facts.map((f) => `${f.key ?? ""}\u0000${f.words}`).join("\u0001");
  const heard = useRef(facts);
  heard.current = facts;
  useLayoutEffect(() => onHeard(heard.current, step), [heardKey, step, onHeard]);

  const keysHelp = useId();
  const sinkHelp = useId();
  const textEl = useRef<HTMLDivElement>(null);
  const still = useStillPresses(textEl);
  const byHand = copying.unwritten && (
    <ByHand unwritten={copying.unwritten} onCopied={copying.onCopied} onDone={copying.onDone} />
  );
  if (!held) {
    if (!watchOnly && !byHand) return null;
    return (
      <div className="browser-control-page">
        {watchOnly && (
          <Callout variant="info" title={UNAVAILABLE_TITLE}>
            {UNAVAILABLE_WORDS}
          </Callout>
        )}
        {byHand}
      </div>
    );
  }
  const push = (events: BrowserInputEvent[], at: number) => void acting.push(events, at);
  return (
    <div className="browser-control-page">
      <PagePresses
        held={blind}
        keysRef={keys}
        onKeys={capture.focus}
        onNav={(action, at) => push([{ kind: "nav", action }], at)}
        onCopy={(at) => copying.onCopy(acting.copy([], at))}
      />
      <p id={keysHelp} className="browser-control-says">
        {KEYS_HELP}
      </p>
      {capturing && (
        <>
          <textarea
            {...capture.sink}
            ref={attachSink}
            tabIndex={-1}
            rows={1}
            aria-label={SINK_LABEL}
            aria-describedby={`${keysHelp} ${sinkHelp}`}
            className="browser-control-sink"
          />
          <span id={sinkHelp} className="sr-only">
            {SINK_HELP}
          </span>
        </>
      )}
      {blind && <p className="browser-control-says">{blind}</p>}
      <PageAskSlot asks={asks} answering={answers} ref={askEl} />
      {chooserWords && (
        <Callout variant="info">
          {chooserWords}
          {chooserTab && (
            <>
              {` ${ON_TAB} `}
              <TabName tab={chooserTab} />
            </>
          )}
        </Callout>
      )}
      {notice &&
        (box.notice?.kind === "kept_out" || box.notice?.kind === "restarted" ? (
          <p className="browser-control-says">{notice}</p>
        ) : (
          <RefusalStrip announce={false}>{notice}</RefusalStrip>
        ))}
      {copying.said &&
        (copying.said.refused ? (
          <RefusalStrip announce={false}>{copying.said.words}</RefusalStrip>
        ) : (
          <p className="browser-control-says">{copying.said.words}</p>
        ))}
      {byHand}
      <FormField label={TEXT_LABEL} helper={TEXT_HELP}>
        {(field) => (
          <div ref={textEl} className="browser-control-text" {...still.watch}>
            <Textarea
              id={field.id}
              aria-describedby={field.describedBy}
              rows={1}
              autoResize
              autoComplete="off"
              spellCheck={false}
              {...capture.field}
            />
            <Button
              variant="secondary"
              size="small"
              disabledReason={blind}
              title={blind}
              onClick={(e) => {
                if (still.taken(e)) capture.send(e.timeStamp);
              }}
            >
              {TEXT_SEND}
            </Button>
          </div>
        )}
      </FormField>
      <PageTabs
        tabs={screen.view?.tabs ?? []}
        held={blind}
        onTab={(tab, at) => push([{ kind: "tab", tab }], at)}
      />
    </div>
  );
}
