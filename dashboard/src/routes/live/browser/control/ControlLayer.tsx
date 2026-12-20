/**
 * A seat's browser's controls, beside its picture: who has the browser, what
 * the reader can do now, and what happens next. The control store says where
 * the reader's control stands (`store.ts`), the watch who has the browser, the
 * panel whether its picture is live and what brings a stopped one back, and
 * `words.ts` every word: the layer decides only what is drawn, what is heard
 * and where focus goes.
 *
 * # One order, one row
 *
 * Every state is drawn top to bottom as who has the browser, always the first
 * line; what a press asks, the warning before a take or the hand-back's form;
 * one row of at most two presses; and what is so meanwhile: how control ended,
 * what the state is or waits for, why a press is held, a refusal, a note kept
 * for the person, the idle warning, the page while held, a late take, an
 * interruption, a picture not shown, who else watches. The idle warning stands
 * with the facts of control, near the picture, never past the page's text
 * field and tabs, out of view; the page's presses take a pointer's press only
 * once they have stood where they are (`presses.ts`), since it moves them.
 *
 * All the engine says stands under the row but who has the browser, which
 * leads every state and can take another line as it changes. So the row's
 * first place goes on and its second steps back, in every state, and a button
 * that moves or changes as it is reached for does what was meant or less:
 * Cancel becomes Let go, which ends the same hold, and the take waited for
 * becomes Hand back, which opens its form. What a press asks begins in the
 * row's own place, with words, so the second click of a double click confirms
 * no take and answers nothing for the person.
 *
 * Take rests as a plain button and is the primary one once it is asked: the
 * accent says what to do, and a panel somebody only watches asks nothing. It
 * is drawn wherever the view says the browser can be controlled and no take of
 * the reader's lives here, held where they cannot take it now and saying why
 * (`words.ts`' [TAKE_HELD]), since a control nobody sees explains nothing.
 *
 * # Beside the picture, never over it, never a dialog
 *
 * A page can draw what looks like one of Crewlet's dialogs, so nothing here is
 * drawn over the frame, and nothing is a dialog: one covers the page, which
 * ends the stream the person acts by. The layer is a child of the panel's
 * root, after its frame, so every word in it stays inside the root Ask Crewlet
 * is never sent (`data-assistant-private`), and `styles/browser-control.css`
 * lays it beside the picture where the panel has the room, under it where not.
 *
 * # Who is named, and what is theirs
 *
 * A name is isolated for direction ([Said]), a handle never shown where the
 * chart has a name (`people.tsx`). A note a hold's end leaves the agent
 * without stays on the page until the next hand-back's form opens with it
 * ([keptAt]): the one handed back, as it was sent, where the agent did not get
 * it or may not have, and the one being written, unsent, where control ended
 * without the person letting go, who drops it by doing so. Each is labelled
 * with what became of it, and lines it wrote stay its own (`unicode-bidi`).
 *
 * # The page, while held
 *
 * While the reader holds the browser, what they act on the page by stands
 * under the row and what it says (`Holding.tsx`): the page's bar, what the
 * page asks, what became of their input, the text field and the tabs, its
 * picture's props handed to the panel ([ControlLayerProps.onPicture]), whose
 * own list of the tabs gives way to the page's ([ControlLayerProps.onTabs]).
 * Meanwhile the picture is kept where the reader sees it, whatever is drawn
 * above the panel, and a press counts only once it stood there (`steady.ts`,
 * [ControlLayerProps.frame]). A box that plays no input leaves Hand back alone
 * ([useWatchOnly]), and the idle warning says to hand it back.
 *
 * # What is heard, and where focus goes
 *
 * One polite region says each fact once, as it comes true ([useHeard]): no
 * figure that only counts, the idle warning again only as what to do before
 * its end changes, and nothing that was true when the region is first drawn,
 * which arrives with the panel rather than as news. The same words of a later
 * fact, a second refusal alike, are said again, and the held page's facts of a
 * change with the layer's, so each change is said whole. A press moves focus
 * to what its state asks next: the warning, which a repeated Enter cannot
 * confirm, the form's first answer, or the controls themselves once control
 * has ended. A state that changes by itself moves focus only where the control
 * that held it went with it (`lib/focusLanding.ts`); where that was the
 * picture's own keyboard, as its picture stops being live, to the controls
 * and none of their presses, since the keys still coming would press one, as
 * a press on the picture that goes nowhere does ([keepKeys]). Those keys were
 * meant for the page: until focus leaves the controls, one that types or
 * moves does nothing there ([typedOn]), where the web browser's own would
 * scroll the dashboard, find in it or go back a page, taking the picture from
 * where the person looks again. Tab still moves on, so no keyboard is caught.
 */

import {
  Fragment,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type Ref,
  type RefObject,
} from "react";
import { Button, Callout, ConsequenceList, RefusalStrip } from "@crewlethq/ui";

import { useClock, useNow } from "~/lib/clock.ts";
import { focusOnPage, useKeptFocus } from "~/lib/focusLanding.ts";
import { fmtElapsed } from "~/lib/format.ts";
import { loginKind, tierATokenOf } from "~/lib/login.ts";
import { authorityWords } from "~/lib/refusal.ts";
import { useViewer } from "~/lib/viewer.ts";
import type { RestError } from "~/protocol/rest.ts";
import type { BrowserControl, BrowserControlTaken } from "~/protocol/types.ts";
// THE CONTROLS' OWN SHEET, which arrives with them rather than with the panel
// every reader watches.
import "~/styles/browser-control.css";
import type { BrowserWatch } from "../watch.ts";
import { HandBackForm, handBackHeld, type HandBackDraft } from "./HandBackForm.tsx";
import { Holding, type Fact, type PictureProps } from "./Holding.tsx";
import { outboxOf } from "./outbox.ts";
import { WhoHasIt, usePeople, type People, type Somebody } from "./people.tsx";
import { PictureStood, usePicturePresses, type StillPresses } from "./presses.ts";
import { useSteady } from "./steady.ts";
import { Said } from "./Said.tsx";
import {
  controlOf,
  noteOf,
  ours,
  type ControlState,
  type ControlStore,
  type Told,
} from "./store.ts";
import {
  ARMING_TITLE,
  ARMING_WORDS,
  ASKED_WORDS,
  CONTROL_ACTIONS,
  ELSEWHERE_WORDS,
  HANDING_WORDS,
  HELD_WORDS,
  IDLE_TITLE,
  KEPT_NEXT,
  LEAVING_WORDS,
  NOTE_KEPT,
  SUSPENDED_WORDS,
  TAKE_HELD,
  TAKE_WARNING,
  UNSEEN_TITLE,
  WAITING_WORDS,
  WAYS_OUT_WORDS,
  agentHasWords,
  controllingWords,
  controlsLabel,
  endedTitle,
  holderWords,
  idleWords,
  interruptedWords,
  plain,
  returningWords,
  takeTitle,
  takingWords,
  unseenWords,
  waitLimitWords,
  watchersWords,
  type Sentence,
} from "./words.ts";

export interface ControlLayerProps {
  /** The run and the job of it whose browser is shown. */
  turnId: string;
  launchId: string;
  /** The seat as the page names it, "" where it names none. */
  agent: string;
  /** The panel's watch of the browser: who has it, and why its screen stopped. */
  watch: Pick<BrowserWatch, "answer" | "screen">;
  /** Whether the panel's picture is live: drawn, and not dimmed. */
  live: boolean;
  /** The box the panel draws its picture in, kept where the reader sees it while held. */
  frame: RefObject<HTMLElement | null>;
  /**
   * What the panel calls the press it draws that shows a stopped picture again,
   * or null where it draws none: a reload is none, since it lets go.
   */
  again: string | null;
  /**
   * Takes the picture's props while the reader's pointer acts on the page, to
   * spread on its `<img>`, and null once it does not.
   */
  onPicture?: ((picture: PictureProps | null) => void) | undefined;
  /** Told whether the held page draws the browser's tabs, as presses, in place of the panel's list. */
  onTabs?: ((drawn: boolean) => void) | undefined;
}

/** The controls of one launch's browser: a later launch's start afresh. */
export function ControlLayer(props: ControlLayerProps) {
  return <Layer key={props.launchId} {...props} />;
}

/** Who has the browser, as a line says it: `soon`, where the engine has yet to say what it does. */
interface Has {
  who: Somebody;
  sentence: Sentence;
  soon?: true;
}

/** The states no take of the page's lives in: what [ours] reads is theirs. */
type Untaken = Extract<ControlState, Told>;

/** Whether a hold of this page's ended with its job, which gives the agent nothing back. */
function withTheJob(state: Untaken): boolean {
  return state.phase === "ended" && state.end === "job_ended";
}

/** Who has the browser: the reader while a take of this page lives, else whom the view names. */
function whoHasIt(
  state: ControlState,
  control: BrowserControl | null,
  agent: string,
  people: People,
): Has | null {
  switch (state.phase) {
    case "taking":
      return { who: people.reader, sentence: takingWords(agent) };
    case "held":
    case "handing_back":
      return { who: people.reader, sentence: controllingWords(agent) };
    case "suspended":
      return { who: people.reader, sentence: interruptedWords(agent) };
  }
  if (control === null) return null;
  if (control.phase === "free") {
    return { who: people.agent(agent), sentence: agentHasWords(agent) };
  }
  if (ours(state, control)) {
    if (withTheJob(state)) return null;
    return { who: people.agent(agent), sentence: returningWords(agent), soon: true };
  }
  if (control.you) return { who: people.reader, sentence: [ELSEWHERE_WORDS] };
  const who = people.person(control.holder);
  return { who, sentence: holderWords(who.name, control.phase) };
}

/**
 * Why the reader cannot take the browser now, the first in [TAKE_HELD]'s order,
 * or null where they can. A token's or a service account's session is told
 * by its login, which the engine refuses whatever else holds.
 */
function takeHeld(
  state: Untaken,
  control: BrowserControl | null,
  mayControl: boolean,
  login: string,
  live: boolean,
): keyof typeof TAKE_HELD | null {
  if (!mayControl || control === null) {
    return tierATokenOf(login) !== "" || loginKind(login) === "machine" ? "yourself" : "refused";
  }
  if (control.phase !== "free") {
    if (!control.you) return "theirs";
    if (!ours(state, control)) return "yours";
    return withTheJob(state) ? "refused" : "returning";
  }
  return live ? null : "unseen";
}

const unwatched = () => () => {};

/**
 * Whether the box plays no input for the hold held (`outbox.ts`,
 * `unavailable`): only Hand back is left then, since nothing can be done in
 * the page, and the agent is told what the person came to do.
 */
function useWatchOnly(store: ControlStore, holding: boolean): boolean {
  const outbox = holding ? outboxOf(store) : null;
  return useSyncExternalStore(
    outbox?.subscribe ?? unwatched,
    () => outbox?.state().unavailable === true,
  );
}

const keyOf = (fact: Fact) => fact.key ?? fact.words;

/** What the live region says, and how many times it has said something new. */
interface Heard {
  said: string;
  told: number;
}

/** The held page's facts, as its take's page reported them beside the layer's step. */
interface PageHeard {
  take: string;
  step: string;
  facts: readonly Fact[];
}

/**
 * What a live region says of facts: those that came true since the last
 * change, each once, in the words they have then, and none after it is over,
 * so a fact that comes true again is said again. Nothing while the region is
 * not drawn, and nothing true as it is first drawn (the module doc's "What is
 * heard"). Nothing changes while the held page's facts of a change are still
 * to come (`ready`): a layout pass, never painted, after which they are said
 * with the layer's. `told` counts what was said, so the region draws the same
 * words of a later fact anew.
 */
function useHeard(facts: readonly Fact[], drawn: boolean, ready: boolean): Heard {
  const keys = facts.map(keyOf);
  const [last, setLast] = useState({ keys, said: "", told: 0, drawn: drawn && ready });
  if (!ready) return last;
  const same = keys.length === last.keys.length && keys.every((key, i) => key === last.keys[i]);
  if (!drawn || !last.drawn) {
    if (!same || last.drawn !== drawn || last.said !== "") {
      setLast({ keys, said: "", told: last.told, drawn });
    }
    return { said: "", told: last.told };
  }
  if (same) return last;
  const fresh = facts.filter((fact) => !last.keys.includes(keyOf(fact)));
  const said = fresh.map((fact) => fact.words).join(" ");
  const told = fresh.length > 0 ? last.told + 1 : last.told;
  setLast({ keys, said, told, drawn });
  return { said, told };
}

/** A note kept on the page: its words, and what became of it ([NOTE_KEPT]). */
interface KeptNote {
  words: string;
  kind: keyof typeof NOTE_KEPT;
}

/**
 * The notes ended leaves on the page (the module doc's "Who is named, and
 * what is theirs"), draft being what the form held as it ended.
 */
function keptAt(ended: Extract<ControlState, { phase: "ended" }>, draft: string): KeptNote[] {
  const kept: KeptNote[] = [];
  const fate = ended.note;
  // Handed back with the note the agent got: the draft was what went, as the
  // form takes no word while a hand-back is out.
  if (fate === "delivered") return kept;
  const sent = ended.sent?.trim() ?? "";
  if (sent !== "") kept.push({ words: sent, kind: fate === "unknown" ? "unknown" : "lost" });
  const unsent = noteOf(draft).note.trim();
  if (unsent !== "" && unsent !== sent && ended.end !== "released") {
    kept.push({ words: unsent, kind: "unsent" });
  }
  return kept;
}

/**
 * One press of the row: why it is held, if it is, and whether its answer is out.
 * The kit's button does nothing while it is either.
 */
interface Press {
  label: string;
  onPress?: () => void;
  held?: string | undefined;
  out?: boolean;
}

const NO_DRAFT: HandBackDraft = { result: null, note: "" };

/** Keys that move a caret in a field, and elsewhere scroll the page or, held with some, go back a page. */
const MOVING_KEYS = new Set([
  "ArrowUp",
  "ArrowDown",
  "ArrowLeft",
  "ArrowRight",
  "Home",
  "End",
  "PageUp",
  "PageDown",
]);

/** Keys that edit a field's text, beside those typing a character. */
const EDITING_KEYS = new Set(["Enter", "Backspace", "Delete"]);

/**
 * Whether e is a key of typing in a field: one that moves, whatever is held
 * with it, and one that types a character, a space among them, or edits,
 * held with neither Control nor Meta, whose shortcuts are the person's own.
 */
function typedOn(e: { key: string; ctrlKey: boolean; metaKey: boolean }): boolean {
  if (MOVING_KEYS.has(e.key)) return true;
  if (e.ctrlKey || e.metaKey) return false;
  return EDITING_KEYS.has(e.key) || [...e.key].length === 1;
}

function Layer({
  turnId,
  launchId,
  agent,
  watch,
  live,
  frame,
  again,
  onPicture,
  onTabs,
}: ControlLayerProps) {
  const store = controlOf(turnId, launchId);
  const state = useSyncExternalStore(store.subscribe, store.state);
  const people = usePeople();
  const { login } = useViewer();
  const { answer } = watch;
  const said = answer?.kind === "answer" ? answer.answer : null;
  const control = said?.control ?? null;
  const mayControl = said?.may_control === true;

  useEffect(() => store.retain(), [store]);
  // THE STREAM'S VIEWS ALONE FEED THE STORE, each as it arrived (its module
  // doc), and BEFORE THE PAINT, so no frame draws a view beside a state it has
  // ended.
  const { stop, view, viewedAt } = watch.screen;
  useLayoutEffect(() => {
    if (view !== null) store.viewed(view.control, view.boot, viewedAt);
  }, [store, view, viewedAt]);

  // THE HAND-BACK'S FORM, kept through an interruption and a refusal, and the
  // notes an end leaves the agent without, kept from the render that draws it.
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<HandBackDraft>(NO_DRAFT);
  const [dictating, setDictating] = useState(false);
  const [kept, setKept] = useState<readonly KeptNote[]>([]);
  const [was, setWas] = useState(state);
  if (was !== state) {
    setWas(state);
    if (state.phase === "ended" && was.phase !== "ended") {
      setKept([...kept, ...keptAt(state, draft.note)]);
      // The form's words go with the hold: what the person must keep is kept apart.
      setDraft(NO_DRAFT);
    }
  }
  // A REFUSAL STANDS UNTIL THE PERSON'S NEXT PRESS, which puts it away.
  const [putAway, setPutAway] = useState<RestError | null>(null);

  const root = useRef<HTMLDivElement>(null);
  const asked = useRef<HTMLDivElement>(null);
  const first = useRef<HTMLButtonElement>(null);
  const focus = useKeptFocus();
  const pressed = useRef(false);
  /** Where the held page reads the picture's keys, and whether it last took focus here. */
  const sink = useRef<HTMLTextAreaElement>(null);
  const typing = useRef(false);
  const holding = state.phase === "held" || state.phase === "suspended";
  const watchOnly = useWatchOnly(store, holding);
  const form = (holding || state.phase === "handing_back") && open;
  // WHAT THE HELD PAGE SAYS (`Holding.tsx`), drawn afresh for each take: read
  // only of the take, and the layer's step, it was drawn beside, and dropped
  // with the take.
  const take = holding || state.phase === "handing_back" ? state.take : null;
  const steady = useSteady(frame, take !== null);
  // THE ROW MOVES WITH THE PICTURE: under it on a phone, a press aimed at the
  // picture's foot as it moved would land on Let go.
  const rowPresses = usePicturePresses(steady.stood);
  const [page, setPage] = useState<PageHeard | null>(null);
  if (page !== null && page.take !== take) setPage(null);
  const onHeard = useCallback(
    (facts: readonly Fact[], step: string) => {
      if (take !== null) setPage({ take, step, facts });
    },
    [take],
  );
  const refused =
    state.phase === "idle" || state.phase === "taking" || holding ? state.refusal : null;
  // THE IDLE WARNING ON THE ONE CLOCK: what is left of the hold, redrawn only
  // as its words change. Where handing it back is all that is left to do, the
  // form open or a box that plays no input, it says to do so before then.
  const handing = form || watchOnly;
  const idle = useClock((now) =>
    (state.phase === "held" || state.phase === "suspended") && state.unusedSince !== null
      ? idleWords(state.taken, state.unusedSince + state.taken.idle_limit_ms - now, handing)
      : "",
  );
  /** The controls' root while it holds the keys the picture let go of, null while not. */
  const keptKeys = useRef<HTMLElement | null>(null);
  /**
   * Hands the keys the picture let go of to the controls and to none of their
   * presses, the keys still coming being meant for the page: as it stops being
   * live, where they would press one, and as a press on it goes nowhere, where
   * they would land on the page's earlier focus.
   */
  const keepKeys = useCallback(() => {
    const el = root.current;
    el?.focus({ preventScroll: true });
    keptKeys.current = el !== null && document.activeElement === el ? el : null;
  }, []);
  useLayoutEffect(() => {
    const ofPress = pressed.current;
    pressed.current = false;
    if (!ofPress && !(focus.gone() && focusOnPage())) return;
    if (!ofPress && typing.current) {
      keepKeys();
      return;
    }
    const answers = form ? asked.current : null;
    const next =
      state.phase === "confirming"
        ? asked.current
        : state.phase === "ended"
          ? root.current
          : (answers?.querySelector<HTMLElement>("input:checked") ??
            answers?.querySelector<HTMLElement>("input") ??
            first.current);
    // A press shows what it asks; what went by itself scrolls nothing.
    (next ?? root.current)?.focus({ preventScroll: !ofPress });
  });
  /** act, a press's, then focus where the state it makes is read. */
  const press = (act: () => void) => () => {
    pressed.current = true;
    setPutAway(refused);
    act();
  };

  const has = whoHasIt(state, control, agent, people);
  const send = () => {
    if (draft.result !== null) store.handBack(draft.result, draft.note);
  };
  /** The form opens with the newest note kept, which is no longer kept apart. */
  const openForm = () => {
    const newest = kept.at(-1);
    if (newest) {
      setDraft({ ...draft, note: newest.words });
      setKept([]);
    }
    setOpen(true);
  };

  let presses: [Press, Press?] | null = null;
  let asks: ReactNode = null;
  let says: ReactNode = null;
  switch (state.phase) {
    case "idle":
    case "ended":
      if (control !== null) {
        const why = takeHeld(state, control, mayControl, login, live);
        const ask = () => {
          setOpen(false);
          setDraft(NO_DRAFT);
          store.ask();
        };
        presses = [
          {
            label: CONTROL_ACTIONS.take,
            onPress: press(ask),
            held: why ? TAKE_HELD[why] : undefined,
          },
        ];
      }
      break;
    case "confirming": {
      const why = takeHeld(state, control, mayControl, login, live);
      presses = [
        {
          label: CONTROL_ACTIONS.take,
          onPress: press(() => store.confirm()),
          held: why ? TAKE_HELD[why === "theirs" ? "taken" : why] : undefined,
        },
        { label: CONTROL_ACTIONS.cancel, onPress: press(() => store.cancel()) },
      ];
      asks = (
        <TakeWarning ref={asked} agent={agent} connected={said?.checkin?.connected !== false} />
      );
      break;
    }
    case "taking":
      presses = [
        { label: CONTROL_ACTIONS.take, out: true },
        { label: CONTROL_ACTIONS.cancel, onPress: press(() => store.cancel()) },
      ];
      // LATE, THE WAIT'S FIGURES ARE PAST: the warning says what is so instead.
      if (!state.overdue) says = <Waiting since={state.since} taken={state.taken} />;
      break;
    case "held":
    case "suspended":
    case "handing_back": {
      const out = state.phase === "handing_back";
      presses = form
        ? [
            {
              label: CONTROL_ACTIONS.handBack,
              onPress: send,
              held: handBackHeld(draft, dictating),
              out,
            },
            {
              label: CONTROL_ACTIONS.keep,
              onPress: press(() => setOpen(false)),
              held: out ? HANDING_WORDS : undefined,
            },
          ]
        : watchOnly
          ? [{ label: CONTROL_ACTIONS.handBack, onPress: press(openForm), out }]
          : [
              { label: CONTROL_ACTIONS.handBack, onPress: press(openForm), out },
              {
                label: CONTROL_ACTIONS.letGo,
                onPress: press(() => store.letGo()),
                held: out ? HANDING_WORDS : undefined,
              },
            ];
      if (form) {
        asks = (
          <HandBackForm
            ref={asked}
            agent={agent}
            draft={draft}
            onChange={setDraft}
            onSend={send}
            out={out}
            dictating={dictating}
            onDictating={setDictating}
          />
        );
      } else {
        const line = [
          ...(state.phase === "suspended" ? [] : [HELD_WORDS]),
          ...(watchOnly ? [] : [WAYS_OUT_WORDS]),
          LEAVING_WORDS,
        ];
        says = <p className="browser-control-says">{line.join(" ")}</p>;
      }
      break;
    }
  }

  const shown = refused !== putAway ? refused : null;
  const refusal =
    shown &&
    authorityWords(
      holding ? "Handing a seat's browser back" : "Taking control of a seat's browser",
      shown,
    );
  // A STREAM THAT ENDED WITH ITS JOB is no picture to bring back: control
  // ends with the job, which the store finds at its next renewal.
  const hidden = holding && stop !== null && stop.code !== "ended" ? unseenWords(again) : null;
  const facts: Fact[] = [];
  const fact = (words: string, key?: string) => facts.push(key ? { words, key } : { words });
  if (state.phase === "ended") fact(state.words);
  if (has && !has.soon) fact(plain(has.sentence));
  if (state.phase === "suspended") fact(SUSPENDED_WORDS);
  if (state.phase === "taking" && state.taken && !state.overdue) fact(`${WAITING_WORDS}.`);
  if (state.phase === "taking" && state.overdue) fact(`${ARMING_TITLE}. ${ARMING_WORDS}`);
  if (state.phase === "handing_back") fact(HANDING_WORDS);
  // THE IDLE WARNING IS NEWS AS IT COMES, AND AS WHAT TO DO BEFORE ITS END
  // CHANGES; never as what is left of it counts down.
  if (idle) fact(idle, handing ? "idle, handing back" : "idle");
  if (hidden) fact(`${UNSEEN_TITLE}. ${hidden}`);
  if (refusal) fact(refusal);
  // NOTHING TO SAY, NOTHING DRAWN: a browser nobody can take, or whose box has
  // yet to say it can be, leaves the picture the whole panel.
  const drawn =
    has !== null || presses !== null || !!refusal || kept.length > 0 || state.phase === "ended";
  // THE HELD PAGE'S FACTS OF A CHANGE COME A LAYOUT PASS AFTER THE LAYER'S, so
  // the region waits for the page's report of the layer's step: said apart,
  // the page's going or coming back would take the layer's news away before a
  // screen reader read it.
  const step = JSON.stringify(facts.map(keyOf));
  const pageFacts = take !== null && page?.take === take && page.step === step ? page.facts : null;
  const heard = useHeard([...facts, ...(pageFacts ?? [])], drawn, take === null || !!pageFacts);
  if (!drawn) return null;

  const why = presses?.[0].out ? undefined : presses?.[0].held;
  const others = watchersWords(
    (said?.watchers ?? [])
      .filter((watcher) => !watcher.you && watcher.name !== control?.holder)
      .map((watcher) => people.person(watcher.name).name),
    said?.watchers_more ?? 0,
  );
  return (
    <div
      ref={root}
      role="group"
      aria-label={controlsLabel(agent)}
      tabIndex={-1}
      className="browser-control-layer"
      onFocus={(event) => {
        focus.onFocus(event);
        const target: EventTarget = event.target;
        typing.current = target === sink.current;
      }}
      onBlur={(event) => {
        focus.onBlur(event);
        // Moved off within the page, not by the window losing focus, which
        // keeps the root the active element.
        const target: EventTarget = event.target;
        if (target === keptKeys.current && document.activeElement !== target) {
          keptKeys.current = null;
        }
      }}
      onKeyDown={(event) => {
        // KEYS THE PICTURE LET GO OF DO NOTHING HERE (the module doc's "What
        // is heard, and where focus goes").
        const target: EventTarget = event.target;
        if (target === keptKeys.current && typedOn(event)) event.preventDefault();
      }}
    >
      {has && <WhoHasIt who={has.who} sentence={has.sentence} />}
      {asks}
      {presses && (
        <div className="browser-control-row" {...rowPresses.watch}>
          <RowButton
            ref={first}
            press={presses[0]}
            taken={rowPresses.taken}
            primary={state.phase !== "idle" && state.phase !== "ended"}
          />
          {presses[1] && <RowButton press={presses[1]} taken={rowPresses.taken} />}
        </div>
      )}
      {state.phase === "ended" && <Ended state={state} />}
      {says}
      {why && <p className="browser-control-says">{why}</p>}
      {refusal && <RefusalStrip announce={false}>{refusal}</RefusalStrip>}
      {kept.length > 0 && (
        <Kept kept={kept} next={mayControl || state.phase === "taking" || holding} />
      )}
      {idle && (
        <Callout variant="warning" title={IDLE_TITLE}>
          {idle}
        </Callout>
      )}
      {(holding || state.phase === "handing_back") && (
        <PictureStood value={steady.stood}>
          <Holding
            key={state.take}
            store={store}
            phase={state.phase}
            checking={state.phase !== "handing_back" && state.checking}
            screen={watch.screen}
            live={live}
            onPicture={onPicture}
            onTabs={onTabs}
            sink={sink}
            step={step}
            onHeard={onHeard}
            away={keepKeys}
          />
        </PictureStood>
      )}
      {state.phase === "taking" && state.overdue && (
        <Callout variant="warning" title={ARMING_TITLE}>
          {ARMING_WORDS}
        </Callout>
      )}
      {state.phase === "suspended" && <Callout variant="info">{SUSPENDED_WORDS}</Callout>}
      {hidden && (
        <Callout variant="info" title={UNSEEN_TITLE}>
          {hidden}
        </Callout>
      )}
      {others && (
        <p className="browser-control-watchers">
          <Said sentence={others} />
        </p>
      )}
      <span className="sr-only" role="status">
        <span key={heard.told}>{heard.said}</span>
      </span>
    </div>
  );
}

/**
 * One of the row's two buttons: held, it keeps focus and says why on hover as
 * on the page; a click it does not take ([StillPresses.taken]) does nothing.
 */
function RowButton({
  ref,
  press,
  taken,
  primary = false,
}: {
  ref?: Ref<HTMLButtonElement>;
  press: Press;
  taken: StillPresses["taken"];
  primary?: boolean;
}) {
  return (
    <Button
      ref={ref}
      variant={primary ? "primary" : "secondary"}
      loading={press.out}
      disabledReason={press.held}
      title={press.held}
      onClick={(e) => {
        if (taken(e)) press.onPress?.();
      }}
    >
      {press.label}
    </Button>
  );
}

/** A fact led by what a glance must catch. */
function led({ lead, rest }: { lead: string; rest: string }): ReactNode {
  return (
    <>
      <strong>{lead}</strong> {rest}
    </>
  );
}

/** The warning before a take: what the agent reads, whose the clicks are, and what it does meanwhile. */
function TakeWarning({
  ref,
  agent,
  connected,
}: {
  ref: Ref<HTMLDivElement>;
  agent: string;
  connected: boolean;
}) {
  const id = useId();
  return (
    <div
      ref={ref}
      role="group"
      tabIndex={-1}
      aria-labelledby={`${id}-title`}
      aria-describedby={`${id}-facts`}
      className="browser-control-ask"
    >
      <p id={`${id}-title`} className="browser-control-title">
        <Said sentence={takeTitle(agent)} />
      </p>
      <div id={`${id}-facts`}>
        <ConsequenceList
          items={[
            { kind: "fact", key: "typed", tone: "warning", text: led(TAKE_WARNING.typed) },
            { kind: "fact", key: "clicked", tone: "warning", text: led(TAKE_WARNING.clicked) },
            {
              kind: "fact",
              key: "agent",
              tone: "info",
              text: connected ? TAKE_WARNING.waits : TAKE_WARNING.unconnected,
            },
          ]}
        />
      </div>
    </div>
  );
}

/** What a take waits for, and for how long it has: the engine, then the agent's own action. */
function Waiting({ since, taken }: { since: number; taken: BrowserControlTaken | null }) {
  const now = useNow();
  return (
    <p className="browser-control-says">
      {taken ? WAITING_WORDS : ASKED_WORDS}
      {" · "}
      <span className="browser-control-elapsed t-num">{fmtElapsed(now - since)}</span>
      {taken && <br />}
      {taken && waitLimitWords(taken)}
    </p>
  );
}

/**
 * How control ended. An end the person made is said plainly, one they did not
 * ask for as a fact that changes what they do next, and a note that did not
 * reach the agent as a warning.
 */
function Ended({
  state: { end, note: fate, words },
}: {
  state: Extract<ControlState, { phase: "ended" }>;
}) {
  const asked = end === "released" || end === "handed_back";
  const lost = fate !== null && fate !== "none" && fate !== "delivered";
  return asked && !lost ? (
    <p className="browser-control-says">{words}</p>
  ) : (
    <Callout variant={lost ? "warning" : "info"} title={endedTitle(end, fate)}>
      {words}
    </Callout>
  );
}

/**
 * The notes kept for the person ([keptAt]), each as they wrote it, and, where
 * they may take the browser again, that the next hand-back starts with the
 * newest.
 */
function Kept({ kept, next }: { kept: readonly KeptNote[]; next: boolean }) {
  return (
    <div className="browser-control-note">
      {kept.map(({ words, kind }, i) => (
        <Fragment key={i}>
          <p className="t-caption">{NOTE_KEPT[kind]}</p>
          <p className="browser-control-note-words" dir="auto">
            {words}
          </p>
        </Fragment>
      ))}
      {next && <p className="t-caption">{kept.length > 1 ? KEPT_NEXT.unsent : KEPT_NEXT.it}</p>}
    </div>
  );
}
