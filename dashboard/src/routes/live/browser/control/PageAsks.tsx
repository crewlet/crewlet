/**
 * What a held browser's page asks of the person holding it, one at a time, in
 * one place below the controls: the box's ask before their typing goes where
 * it cannot answer for it (`outbox.ts`), a dialog a page opened, and the
 * select a page offers in place of the list the picture cannot show.
 *
 * # Which first
 *
 * What holds the page's input up, newest first ([pageAsks]): the dialog of the
 * page in view, which the page waits on, and the ask before typing, which all
 * of the person's input waits behind. The box types nothing on a page while a
 * dialog is open there, so a dialog in view opened after any ask before typing
 * that waits, and comes first; but for an ask about a prompt's own answer,
 * which came of that prompt, and comes before it. An answer to a dialog never
 * waits on the person's word (`outbox.ts`). Then the select, which the
 * person's own press opened; then the dialogs of the other tabs, newest first
 * as the box lists them, each saying which tab. The rest are counted under it.
 *
 * # The page's words are the page's
 *
 * A dialog's message, a prompt's suggestion, an option's label and a tab's
 * title are drawn as the page's: plain text, isolated for direction, after
 * words of Crewlet's saying the page wrote them (`pageWords.ts`). A page can
 * word a dialog as Crewlet would, so no answer here is Crewlet's advice: every
 * answer is drawn alike, and none is the primary one.
 *
 * # Answered by the person's own press
 *
 * An ask takes only a press begun after it was shown where it stands, its
 * answers live (`presses.ts`), and its answer goes at the instant of the press
 * that gave it (`Holding.tsx`'s "When the person did it"). Every ask is drawn
 * by an element of its own, keyed by what it asks, so the next is drawn afresh
 * in the last one's place. An answer sent is drawn at work, and holds the
 * ask's others, until the page drops the ask or the answer is refused.
 *
 * # Focus
 *
 * Nothing here takes focus by itself, but the select's list, which takes it
 * from the picture, and is shown, as the list the person's press opened would
 * be. From the picture, Tab reaches an ask that holds the page's input up
 * (`capture.ts`); an answer hands focus back to the picture, and so does
 * Escape, answering nothing. A screen reader hears each ask once as it comes,
 * from the layer's one live region ([askHeard]).
 *
 * Nothing a person types into a prompt is kept past its dialog, nor logged,
 * nor written into an attribute: the field holds it as its own value alone.
 */

import {
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type Ref,
  type RefObject,
} from "react";
import { Button, FormField, Input, isComposing, useListbox, useOptionKeys } from "@crewlethq/ui";
import { CheckGlyph } from "@crewlethq/icons/glyphs";

import { BROWSER_TEXT_MAX_CHARS } from "~/contract/browser.ts";
import { isClipped } from "~/lib/useClipped.ts";
import type {
  BrowserDialog,
  BrowserInputEvent,
  BrowserSelect,
  BrowserTab,
  BrowserView,
} from "~/protocol/types.ts";
import { committed } from "./capture.ts";
import type { InputAsk } from "./outbox.ts";
import { TabName, tabWords } from "./PageBar.tsx";
import {
  ANSWER_OUT,
  ASK_HEARD,
  DIALOG_ANSWERS,
  DIALOG_DOES,
  DIALOG_TITLES,
  ON_TAB,
  OPTION_BLANK,
  OPTION_CHOSEN,
  OPTION_UNAVAILABLE,
  PAGE_WROTE,
  PAGE_WROTE_CUT,
  PAGE_WROTE_NOTHING,
  PROMPT_EMPTY,
  PROMPT_LABEL,
  PROMPT_LONG,
  PROMPT_SUGGESTED,
  PROMPT_WARNING,
  SELECT_CUT,
  SELECT_LIST,
  SELECT_TITLE,
  SELECT_WORDS,
  TYPING_ANSWERS,
  TYPING_ASKS,
  moreWords,
  typingWaits,
} from "./pageWords.ts";
import { useAskPresses, type AskPresses } from "./presses.ts";

/**
 * One thing the page asks: `key` names it, and no other ask, across the
 * hold. A dialog's `tab` is the tab it is open on where that is not the one in
 * view, null where it is; an ask about a prompt's answer carries the prompt,
 * where the view still lists it.
 */
export type PageAsk =
  | { kind: "typing"; key: string; ask: InputAsk; prompt: BrowserDialog | null }
  | { kind: "dialog"; key: string; dialog: BrowserDialog; tab: BrowserTab | null }
  | { kind: "select"; key: string; select: BrowserSelect };

/** Whether ask holds the page's input up: Tab reaches it from the picture. */
export function blocking(ask: PageAsk): boolean {
  return ask.kind === "typing" || (ask.kind === "dialog" && ask.tab === null);
}

const typingKeys = new WeakMap<InputAsk, string>();
let typingAsks = 0;

/** The box's ask's key: its own, since another ask can name the same id. */
function typingKey(ask: InputAsk): string {
  let key = typingKeys.get(ask);
  if (key === undefined) {
    key = `typing ${++typingAsks}`;
    typingKeys.set(ask, key);
  }
  return key;
}

/** A tab the view does not list, as a dialog on it names it. */
const UNLISTED: BrowserTab = {
  id: "",
  title: "",
  title_cut: false,
  url: "",
  url_cut: false,
  front: false,
  loading: false,
  crashed: false,
};

/**
 * What the page asks, the one to answer first first (the module doc's "Which
 * first"): of view, null where none is read, only the box's ask before typing.
 */
export function pageAsks(view: BrowserView | null, typing: InputAsk | null): PageAsk[] {
  const prompt =
    typing?.what === "prompt" ? (view?.dialogs.find((d) => d.id === typing.id) ?? null) : null;
  const typed: PageAsk[] = typing
    ? [{ kind: "typing", key: typingKey(typing), ask: typing, prompt }]
    : [];
  if (view === null) return typed;
  const front = view.tabs.find((t) => t.front)?.id;
  const asked = (dialog: BrowserDialog): PageAsk => ({
    kind: "dialog",
    key: `dialog ${view.boot} ${dialog.id}`,
    dialog,
    tab: dialog.tab === front ? null : (view.tabs.find((t) => t.id === dialog.tab) ?? UNLISTED),
  });
  const inView = view.dialogs.filter((d) => d.tab === front).map(asked);
  const select: PageAsk[] = view.select
    ? [{ kind: "select", key: `select ${view.boot} ${view.select.id}`, select: view.select }]
    : [];
  return [
    ...(prompt?.tab === front ? [...typed, ...inView] : [...inView, ...typed]),
    ...select,
    ...view.dialogs.filter((d) => d.tab !== front).map(asked),
  ];
}

/**
 * What a screen reader hears of ask as it comes, saying Tab reaches it where it
 * does: fromPage, where keys go to the page.
 */
export function askHeard(ask: PageAsk, fromPage: boolean): string {
  const title =
    ask.kind === "typing"
      ? TYPING_ASKS[ask.ask.what].title
      : ask.kind === "select"
        ? SELECT_TITLE
        : DIALOG_TITLES[ask.dialog.type];
  const where = ask.kind === "dialog" && ask.tab ? ` ${ON_TAB} ${tabWords(ask.tab)}.` : "";
  const end = /[.?]$/.test(title) ? "" : ".";
  return `${title}${end}${where}${fromPage && blocking(ask) ? ` ${ASK_HEARD}` : ""}`;
}

/** How the person answers what the page asks: the panel's, for every ask alike. */
export interface Answering {
  /** Why no answer is taken now, or undefined where one is. */
  held: string | undefined;
  /** The answer sent and not yet settled: the key of its ask, and the answer pressed; or null. */
  sent: { key: string; pressed: string } | null;
  /**
   * Sends events as the person's answer to the ask keyed key, by the answer
   * pressed, at the instant the press's event says (`timeStamp`).
   */
  answer: (key: string, pressed: string, events: BrowserInputEvent[], at: number) => void;
  /** The person's word on the box's ask, given at at: their typing goes through, or is kept out. */
  word: (ask: InputAsk, through: boolean, at: number) => void;
  /** Hands focus back to the picture, where keys go to the page, if it is drawn. */
  back: () => void;
  /** Whether focus is on the picture now. */
  onPicture: () => boolean;
  /** The person's answer to a prompt so far, by its ask's key. */
  draft: (key: string) => string;
  setDraft: (key: string, text: string) => void;
}

/**
 * The first of asks, and how many more wait. ref is the drawn ask's own
 * element, which Tab reaches from the picture where it holds the page's input
 * up.
 */
export function PageAskSlot({
  asks,
  answering,
  ref,
}: {
  asks: readonly PageAsk[];
  answering: Answering;
  ref: Ref<HTMLDivElement>;
}) {
  const ask = asks[0];
  if (!ask) return null;
  const more = asks.length - 1;
  const common = { answering, more, outer: ref };
  switch (ask.kind) {
    case "typing":
      return <TypingAsk key={ask.key} ask={ask.ask} prompt={ask.prompt} {...common} />;
    case "dialog":
      return (
        <DialogAsk key={ask.key} askKey={ask.key} dialog={ask.dialog} tab={ask.tab} {...common} />
      );
    case "select":
      return <SelectAsk key={ask.key} askKey={ask.key} select={ask.select} {...common} />;
  }
}

interface AskProps {
  answering: Answering;
  more: number;
  outer: Ref<HTMLDivElement>;
}

/** The parts every ask draws: its group, title, where it is, and the count waiting behind it. */
function AskFrame({
  own,
  outer,
  presses,
  answering,
  title,
  describedBy,
  tab,
  more,
  children,
}: {
  own: RefObject<HTMLDivElement | null>;
  outer: Ref<HTMLDivElement>;
  presses: AskPresses;
  answering: Answering;
  title: string;
  /** The ids of what the ask is: read as focus reaches it. */
  describedBy: string;
  tab?: BrowserTab | null;
  more: number;
  children: ReactNode;
}) {
  const id = useId();
  const attach = (el: HTMLDivElement | null) => {
    own.current = el;
    if (typeof outer === "function") return outer(el);
    if (outer) outer.current = el;
  };
  return (
    <div
      ref={attach}
      role="group"
      tabIndex={-1}
      aria-labelledby={`${id}-title`}
      aria-describedby={describedBy}
      className="browser-control-page-ask"
      {...presses.watch}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || isComposing(e)) return;
        // AN ASK LEFT BY ITS ESCAPE IS ANSWERED NOTHING: the picture takes focus back.
        e.preventDefault();
        answering.back();
      }}
    >
      <p id={`${id}-title`} className="browser-control-title">
        {title}
      </p>
      {tab && (
        <p className="browser-control-says">
          {ON_TAB} <TabName tab={tab} />
        </p>
      )}
      {children}
      {more > 0 && <p className="browser-control-says">{moreWords(more)}</p>}
    </div>
  );
}

/** Words a page wrote, inline, isolated for direction: `empty` where it wrote none. */
function PageText({ text, empty }: { text: string; empty: string }) {
  if (!text) return <>{empty}</>;
  return <bdi className="browser-control-page-text">{text}</bdi>;
}

/** Whether el's words run past its height, as laid out now, so that it scrolls. */
function useScrolls(el: RefObject<HTMLElement | null>, text: string): boolean {
  const [scrolls, setScrolls] = useState(false);
  useLayoutEffect(() => {
    const node = el.current;
    if (!node) return;
    const measure = () => setScrolls(isClipped(node));
    measure();
    const watch = new ResizeObserver(measure);
    watch.observe(node);
    return () => watch.disconnect();
  }, [el, text]);
  return scrolls;
}

/**
 * Words a page wrote at length, after `lead`, Crewlet's words saying whose
 * they are: their lines kept, each in its own direction. Past their height
 * they scroll, and take a tab stop named by `lead`, so a keyboard reads them
 * all, as a tall record block does (docs/reference/dashboard-design.md).
 */
function PageWords({
  lead,
  text,
  cut = false,
  id,
}: {
  lead: string;
  text: string;
  cut?: boolean;
  id?: string;
}) {
  const leadId = useId();
  const box = useRef<HTMLDivElement>(null);
  const scrolls = useScrolls(box, text);
  return (
    <div id={id} className="browser-control-page-words">
      <p id={leadId} className="browser-control-says">
        {lead}
      </p>
      <div
        ref={box}
        className="browser-control-page-quote"
        {...(scrolls ? { tabIndex: 0, role: "region", "aria-labelledby": leadId } : {})}
      >
        <p className="browser-control-page-message" dir="auto">
          {text}
        </p>
      </div>
      {cut && <p className="browser-control-says">{PAGE_WROTE_CUT}</p>}
    </div>
  );
}

/**
 * One answer of an ask: at work while it is on its way, held while it cannot
 * be given, and live otherwise, pressed by the pointer or its own keys
 * (`presses.ts`).
 */
function Answer({
  label,
  presses,
  working = false,
  why,
  onAnswer,
}: {
  label: string;
  presses: AskPresses;
  working?: boolean;
  /** Why it cannot be given now, or undefined where it can. */
  why: string | undefined;
  /** It is given, at the instant of the press that gave it. */
  onAnswer: (at: number) => void;
}) {
  const held = working ? undefined : why;
  const keys = presses.keys((at) => {
    if (!working && held === undefined) onAnswer(at);
  });
  return (
    <Button
      variant="secondary"
      size="small"
      loading={working}
      disabledReason={held}
      title={held}
      {...keys}
      onClick={(e: MouseEvent) => {
        if (presses.taken(e)) onAnswer(e.timeStamp);
      }}
    >
      {label}
    </Button>
  );
}

/**
 * The box's ask before the person's typing goes where it cannot answer for it:
 * a prompt's own words drawn where it asks about one.
 */
function TypingAsk({
  ask,
  prompt,
  answering,
  more,
  outer,
}: AskProps & { ask: InputAsk; prompt: BrowserDialog | null }) {
  const own = useRef<HTMLDivElement | null>(null);
  const presses = useAskPresses(own, answering.held === undefined);
  const id = useId();
  const words = TYPING_ASKS[ask.what];
  const answer = (through: boolean) => (at: number) => {
    answering.word(ask, through, at);
    answering.back();
  };
  const about = prompt?.message ? `${id}-message ` : "";
  return (
    <AskFrame
      {...{ own, outer, presses, answering, more }}
      title={words.title}
      describedBy={`${about}${id}-words ${id}-lasts ${id}-waits`}
    >
      {prompt?.message && (
        <PageWords id={`${id}-message`} lead={PAGE_WROTE} text={prompt.message} cut={prompt.cut} />
      )}
      <p id={`${id}-words`} className="browser-control-says">
        {words.words}
      </p>
      <p id={`${id}-lasts`} className="browser-control-says">
        {words.lasts}
      </p>
      <p id={`${id}-waits`} className="browser-control-says">
        {typingWaits(ask.typed)}
      </p>
      <div className="browser-control-answers">
        <Answer
          label={TYPING_ANSWERS.through}
          presses={presses}
          why={answering.held}
          onAnswer={answer(true)}
        />
        <Answer
          label={TYPING_ANSWERS.out}
          presses={presses}
          why={answering.held}
          onAnswer={answer(false)}
        />
      </div>
    </AskFrame>
  );
}

/** How many characters text holds, as the box counts them: by code point. */
function chars(text: string): number {
  let n = 0;
  for (const _ of text) n++;
  return n;
}

/** A dialog a page opened, and its answers. */
function DialogAsk({
  askKey,
  dialog,
  tab,
  answering,
  more,
  outer,
}: AskProps & { askKey: string; dialog: BrowserDialog; tab: BrowserTab | null }) {
  const own = useRef<HTMLDivElement | null>(null);
  const sent = answering.sent?.key === askKey ? answering.sent.pressed : null;
  const presses = useAskPresses(own, answering.held === undefined && sent === null);
  const id = useId();
  const draft = answering.draft(askKey);
  const text = committed(draft);
  const long = chars(text) > BROWSER_TEXT_MAX_CHARS ? PROMPT_LONG : undefined;
  // THE ANSWER IS THE FIELD'S OWN VALUE, never an attribute, which a field whose
  // value React keeps is given: put back as the ask is drawn again.
  const field = useRef<HTMLInputElement>(null);
  const [kept] = useState(draft);
  useLayoutEffect(() => {
    if (field.current) field.current.value = kept;
  }, [kept]);
  // A LEAVE DIALOG'S PAGE WORDS NOTHING of it in a web browser of today.
  const wrote = dialog.message !== "" || dialog.type !== "beforeunload";
  const send = (action: "accept" | "dismiss", at: number) => {
    const answer: BrowserInputEvent = { kind: "dialog", dialog: dialog.id, action };
    // A PROMPT'S ANSWER IS THE PERSON'S WORD that their text goes to it: the box
    // cannot tell what the prompt asks for, so it takes text only after one.
    const events: BrowserInputEvent[] =
      action === "accept" && dialog.type === "prompt" && text !== ""
        ? [
            { kind: "confirm_field", field: dialog.id },
            { ...answer, text },
          ]
        : [answer];
    answering.answer(askKey, action, events, at);
    answering.back();
  };
  return (
    <AskFrame
      {...{ own, outer, presses, answering, more, tab }}
      title={DIALOG_TITLES[dialog.type]}
      describedBy={wrote ? `${id}-message ${id}-does` : `${id}-does`}
    >
      {wrote &&
        (dialog.message ? (
          <PageWords
            id={`${id}-message`}
            lead={PAGE_WROTE}
            text={dialog.message}
            cut={dialog.cut}
          />
        ) : (
          <p id={`${id}-message`} className="browser-control-says">
            {PAGE_WROTE_NOTHING}
          </p>
        ))}
      {dialog.type === "prompt" && dialog.default && (
        <PageWords lead={PROMPT_SUGGESTED} text={dialog.default} />
      )}
      {dialog.type === "prompt" && (
        <FormField
          label={PROMPT_LABEL}
          helper={`${dialog.default ? PROMPT_EMPTY.suggested : PROMPT_EMPTY.none} ${PROMPT_WARNING}`}
          error={long}
          limit={long ? { length: chars(text), max: BROWSER_TEXT_MAX_CHARS } : undefined}
        >
          {(rendered) => (
            <Input
              ref={field}
              id={rendered.id}
              aria-describedby={rendered.describedBy}
              aria-invalid={rendered.invalid}
              inputSize="sm"
              readOnly={sent !== null}
              autoComplete="off"
              spellCheck={false}
              onChange={(e) => answering.setDraft(askKey, e.target.value)}
              onKeyDown={(e: KeyboardEvent<HTMLInputElement>) => {
                if (e.key !== "Enter" || isComposing(e)) return;
                e.preventDefault();
                const live = sent === null && !long && answering.held === undefined;
                if (live && presses.keyTaken(e)) send("accept", e.timeStamp);
              }}
            />
          )}
        </FormField>
      )}
      <p id={`${id}-does`} className="browser-control-says">
        {DIALOG_DOES[dialog.type]}
      </p>
      <div className="browser-control-answers">
        {DIALOG_ANSWERS[dialog.type].map(([action, label]) => (
          <Answer
            key={action}
            label={label}
            presses={presses}
            working={sent === action}
            why={
              answering.held ??
              (sent !== null ? ANSWER_OUT : action === "accept" ? long : undefined)
            }
            onAnswer={(at) => send(action, at)}
          />
        ))}
      </div>
    </AskFrame>
  );
}

/** What a choice of a select is sent as, among the answers pressed. */
const CHOSEN = "choice";

/** The select a page offers: its options, the chosen marked, one choice sending one value. */
function SelectAsk({
  askKey,
  select,
  answering,
  more,
  outer,
}: AskProps & { askKey: string; select: BrowserSelect }) {
  const own = useRef<HTMLDivElement | null>(null);
  const out = answering.sent?.key === askKey;
  const presses = useAskPresses(own, answering.held === undefined && !out);
  const id = useId();
  const { options } = select;
  const disabled = (index: number) => options[index]?.disabled !== false;
  const choose = (index: number, at: number) => {
    const option = options[index];
    if (!option || option.disabled || out || answering.held !== undefined) return;
    // AN EMPTY VALUE IS LEFT OUT, as the input route takes it.
    const event: BrowserInputEvent = option.value
      ? { kind: "select", select: select.id, value: option.value }
      : { kind: "select", select: select.id };
    answering.answer(askKey, CHOSEN, [event], at);
    answering.back();
  };
  /** The option the kit committed within the press it was handed ([handed]): its commit names no event. */
  const chose = useRef<number | null>(null);
  const listbox = useListbox({
    id,
    open: true,
    count: options.length,
    // ESCAPE IS THE ASK'S: it hands the keyboard back to the picture.
    popup: false,
    onClose: answering.back,
    onCommit: (index) => {
      chose.current = index;
    },
  });
  /** Hands the kit e, a key's or the pointer's press: what it commits within it is chosen at e's instant. */
  const handed = (e: { timeStamp: number }, hand: () => void) => {
    hand();
    const index = chose.current;
    chose.current = null;
    if (index !== null) choose(index, e.timeStamp);
  };
  const keys = useOptionKeys({
    listbox,
    count: options.length,
    disabled,
    textOf: (index) => options[index]?.label ?? "",
  });
  const list = useRef<HTMLUListElement | null>(null);
  // ONCE, AS IT OPENS, on the option the page has chosen: nothing after moves it.
  const opened = useRef(false);
  useLayoutEffect(() => {
    if (opened.current) return;
    opened.current = true;
    listbox.setActive(keys.opening(options.findIndex((o) => o.selected)));
    // AS THE LIST THE PERSON'S PRESS OPENED WOULD, it takes the keyboard from
    // the picture, and nowhere else, and is shown.
    if (!answering.onPicture()) return;
    list.current?.focus({ preventScroll: true });
    list.current?.scrollIntoView({ block: "nearest" });
  });
  const attach = (el: HTMLUListElement | null) => {
    list.current = el;
    listbox.listRef(el);
  };
  return (
    <AskFrame
      {...{ own, outer, presses, answering, more }}
      title={SELECT_TITLE}
      describedBy={`${id}-words`}
    >
      <p id={`${id}-words`} className="browser-control-says">
        {SELECT_WORDS}
      </p>
      {select.cut && <p className="browser-control-says">{SELECT_CUT}</p>}
      <ul
        ref={attach}
        id={listbox.listId}
        role="listbox"
        tabIndex={0}
        aria-label={SELECT_LIST}
        aria-activedescendant={listbox.active >= 0 ? listbox.optionId(listbox.active) : undefined}
        aria-busy={out || undefined}
        className="browser-control-options"
        onKeyDown={(e) => {
          if (e.key === "Escape") return;
          if (e.key === "Enter" && !presses.keyTaken(e)) {
            e.preventDefault();
            return;
          }
          handed(e, () => {
            if (!keys.onKeyDown(e)) listbox.onKeyDown(e);
          });
        }}
      >
        {options.map((option, i) => {
          const handlers = listbox.optionHandlers(i);
          return (
            <li
              key={i}
              id={listbox.optionId(i)}
              role="option"
              aria-selected={i === listbox.active}
              aria-disabled={option.disabled || undefined}
              className="crewlet-listbox__option"
              onMouseEnter={handlers.onMouseEnter}
              onMouseDown={(e) => {
                e.preventDefault();
                if (presses.downTaken(e)) handed(e, () => handlers.onMouseDown(e));
              }}
            >
              <span className="browser-control-option-mark">
                {option.selected && <CheckGlyph size="sm" />}
              </span>
              <span className="browser-control-option-label">
                <PageText text={option.label} empty={OPTION_BLANK} />
              </span>
              {option.selected && <span className="sr-only">, {OPTION_CHOSEN}</span>}
              {option.disabled && (
                <span className="browser-control-option-note">{OPTION_UNAVAILABLE}</span>
              )}
            </li>
          );
        })}
      </ul>
    </AskFrame>
  );
}
