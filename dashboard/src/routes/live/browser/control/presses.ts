/**
 * Which press answers what a held browser's page asks, and which press of a
 * control drawn below what comes by itself is the person's: only one begun
 * after what it lands on stood where it is, as long after as seeing it takes.
 *
 * # Why
 *
 * A new ask can be drawn within one round trip of an answer, in the very
 * place of the last: the first key of the rest of what was typed moves the
 * focus, and a page can do that on purpose. The second click of a double
 * click, a key held down, or a tap made as the ask came would then answer an
 * ask the person never saw. So each ask watches the presses that begin on its
 * own element ([useAskPresses]) and takes one only where it began [SEEN_MS]
 * or more after the ask could be answered where it stands: drawn with its
 * answers live, and not moved since by what is drawn above it. It takes no
 * part of a click after the first of several (`detail` above 1), and no held
 * key's repeat. Each ask is drawn by an element of its own, keyed by what it
 * asks, so the next one is drawn afresh even in the last one's place.
 *
 * The tabs and the text field's Send stand below what comes by itself, which
 * moves them, so a pointer's press of them is taken alike only once they have
 * stood where they are ([useStillPresses]); a key's press is the focused
 * control's, wherever it stands.
 *
 * # A press, from where it began
 *
 * A press is timed by the instant its event says the person made it
 * (`timeStamp`, read as the outbox reads one: `outbox.ts`'s [actedAt]), never
 * by when the dashboard reads it, which a busy page puts off: a press made as
 * an ask came would then pass for one made once it had stood. A pointer's
 * click is judged by when its press began on the element, and every click
 * there, a held control's too, reads that press and forgets it. An answer's
 * keys press it themselves ([AskPresses.keys]): Enter as it goes down and
 * Space as it is let go, as a button's would, each judged by when its key went
 * down and going with the instant of the key event that pressed it, as a click
 * goes with its own (`Holding.tsx`'s "When the person did it"). The web
 * browser's own click of them is stopped, since a click says nothing of the
 * key that made it; so a click no pointer began (`detail` 0), as a screen
 * reader's, is judged by its own instant.
 */

import {
  useLayoutEffect,
  useRef,
  type FocusEvent,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type RefObject,
} from "react";

import { actedAt } from "./outbox.ts";

/**
 * How long after an ask can be answered where it stands a press of it begins,
 * at the least, to answer it. HALF A SECOND, the interval within which a
 * desktop counts a second click as part of a double click by default, so the
 * second press of one begun before the ask was drawn falls inside it; a phone
 * counts each tap as one click, and the bound holds its second tap out alike.
 * Reading an ask takes a person longer.
 */
export const SEEN_MS = 500;

/** When the person made the press e is of, as its event says ([actedAt]). */
function madeAt(e: { timeStamp: number }): number {
  return actedAt(e.timeStamp);
}

/**
 * Whether a press that began at a time was made once el had stood, ready,
 * where it is for [SEEN_MS]: never while it is not ready, and counted again
 * from each commit that moves it, since a sibling drawn above it does.
 */
function useStood(el: RefObject<HTMLElement | null>, ready: boolean): (began: number) => boolean {
  const since = useRef(Infinity);
  const place = useRef<number | null>(null);
  useLayoutEffect(() => {
    const top = el.current?.offsetTop ?? null;
    if (!ready) since.current = Infinity;
    else if (since.current === Infinity || top !== place.current) since.current = performance.now();
    place.current = top;
  });
  return (began) => began - since.current >= SEEN_MS;
}

/** The pointer's presses on an element: each read by the click it makes, and forgotten. */
function usePointer(judge: (e: MouseEvent, began: number | null) => boolean) {
  /** When the pointer's press on the element last began; null once a click has read it. */
  const pointer = useRef<number | null>(null);
  /** The click being dispatched on the element, and whether it is the person's. */
  const click = useRef<{ event: Event; taken: boolean } | null>(null);
  return {
    watch: {
      onPointerDownCapture: (e: PointerEvent) => {
        pointer.current = madeAt(e);
      },
      onClickCapture: (e: MouseEvent) => {
        const began = pointer.current;
        pointer.current = null;
        click.current = { event: e.nativeEvent, taken: judge(e, began) };
      },
    },
    taken: (e: MouseEvent) => click.current?.event === e.nativeEvent && click.current.taken,
  };
}

/** The presses an ask watches, and the judges of a press on one of its answers. */
export interface AskPresses {
  /** Spread on the ask's own element. */
  watch: {
    onPointerDownCapture: (e: PointerEvent) => void;
    onClickCapture: (e: MouseEvent) => void;
  };
  /** Whether a click on one of the ask's answers is the person's answer to it. */
  taken: (e: MouseEvent) => boolean;
  /** Whether a key pressed on the ask, as it goes down, is the person's answer to it. */
  keyTaken: (e: KeyboardEvent) => boolean;
  /** Whether a pointer press on the ask, as it goes down, is the person's answer to it. */
  downTaken: (e: MouseEvent) => boolean;
  /**
   * An answer's keys, spread on it: Enter and Space press it, calling press
   * where taken, at the instant the key event that pressed it says (`timeStamp`).
   */
  keys: (press: (at: number) => void) => {
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => void;
    onKeyUp: (e: KeyboardEvent<HTMLElement>) => void;
    onBlur: (e: FocusEvent<HTMLElement>) => void;
  };
}

/**
 * The presses of the ask drawn by ask's element, which can be answered while
 * ready: its answers live.
 */
export function useAskPresses(ask: RefObject<HTMLElement | null>, ready: boolean): AskPresses {
  const seen = useStood(ask, ready);
  const pointer = usePointer((e, began) => {
    if (e.detail === 0) return seen(madeAt(e));
    return e.detail === 1 && began !== null && seen(began);
  });
  /** The Space down on an answer: the answer, and when it went down. */
  const space = useRef<{ on: EventTarget; began: number } | null>(null);
  return {
    watch: pointer.watch,
    taken: pointer.taken,
    keyTaken: (e) => !e.repeat && seen(madeAt(e)),
    downTaken: (e) => e.detail <= 1 && seen(madeAt(e)),
    keys: (press) => ({
      onKeyDown: (e) => {
        if (e.key !== "Enter" && e.key !== " ") return;
        e.preventDefault();
        if (e.key === "Enter") {
          if (!e.repeat && seen(madeAt(e))) press(e.timeStamp);
        } else if (!e.repeat) {
          space.current = { on: e.currentTarget, began: madeAt(e) };
        }
      },
      onKeyUp: (e) => {
        if (e.key !== " ") return;
        e.preventDefault();
        const down = space.current;
        space.current = null;
        if (down?.on === e.currentTarget && seen(down.began)) press(e.timeStamp);
      },
      // A Space let go elsewhere presses nothing.
      onBlur: () => {
        space.current = null;
      },
    }),
  };
}

/** The presses of controls that stand below what comes by itself. */
export interface StillPresses {
  /** Spread on the element holding the controls. */
  watch: AskPresses["watch"];
  /** Whether a click on one of the controls is the person's press of it. */
  taken: (e: MouseEvent) => boolean;
}

/**
 * The presses of the controls in el, drawn below what comes by itself: a
 * pointer's click taken only where its press began once el had stood where it
 * is, and never the rest of a double click; a click no pointer began wherever
 * it stands.
 */
export function useStillPresses(el: RefObject<HTMLElement | null>): StillPresses {
  const seen = useStood(el, true);
  return usePointer(
    (e, began) => e.detail === 0 || (e.detail === 1 && began !== null && seen(began)),
  );
}
