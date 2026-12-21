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
 * or more after the ask was shown where it stands: painted with its answers
 * live, and not moved since by what is drawn above it. It takes no part of a
 * click after the first of several (`detail` above 1), and no held key's
 * repeat. Each ask is drawn by an element of its own, keyed by what it asks,
 * so the next one is drawn afresh even in the last one's place.
 *
 * The tabs and the text field's Send stand below what comes by itself, which
 * moves them, so a pointer's press of them is taken alike only once they have
 * stood where they are ([useStillPresses]); a key's press is the focused
 * control's, wherever it stands. What is drawn above the panel moves them too,
 * with the picture, where it cannot be kept from it (`steady.ts`): a press is
 * taken only once the picture has stood alike ([PictureStood]), and so is one
 * of the controls' row, which moves with it ([usePicturePresses]).
 *
 * # Stood from the frame that shows it
 *
 * Nothing stands for a person before their screen shows it. React commits an
 * element before the web browser paints it, and a page busy past the commit
 * (a long task, a slow device) paints it later still: a press made meanwhile,
 * aimed at what the screen still showed, lands on the element by the new
 * layout, however long after the commit it was made. So the wait runs from
 * the first instant the element is known painted where it stands, ready: a
 * task after the frame that follows its commit ([afterPaint]). A commit that
 * moves it, or holds an ask's answers, before then starts the wait over, and a
 * page that draws no frame, as a hidden tab, takes no press until it is shown.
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
  createContext,
  useContext,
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
 * How long after an ask is shown, answerable, where it stands a press of it
 * begins, at the least, to answer it. HALF A SECOND, the interval within which
 * a desktop counts a second click as part of a double click by default, so the
 * second press of one begun before the ask was shown falls inside it; a phone
 * counts each tap as one click, and the bound holds its second tap out alike.
 * Reading an ask takes a person longer.
 */
export const SEEN_MS = 500;

/** When the person made the press e is of, as its event says ([actedAt]). */
function madeAt(e: { timeStamp: number }): number {
  return actedAt(e.timeStamp);
}

/**
 * Calls painted once the next frame is painted, unless what this returns calls
 * it off first. A frame's animation callbacks run before its style, layout and
 * paint, and nothing runs at the paint itself, so a message posted from one is
 * a task after that frame: the earliest the page can know the frame was
 * painted (a timer's task can come later, clamped or aligned). A page that
 * draws no frame, as a hidden tab, runs no animation callback.
 */
export function afterPaint(painted: () => void): () => void {
  let port: MessagePort | null = null;
  const frame = requestAnimationFrame(() => {
    const { port1, port2 } = new MessageChannel();
    port = port1;
    port1.onmessage = () => {
      port1.close();
      painted();
    };
    port2.postMessage(null);
  });
  return () => {
    cancelAnimationFrame(frame);
    if (port) {
      port.onmessage = null;
      port.close();
    }
  };
}

/**
 * Whether a press begun at an instant came once the held picture stood where
 * the person's screen shows it (`steady.ts`), since what moves the panel from
 * outside it moves every control in it: always, outside a hold.
 */
export const PictureStood = createContext<(began: number) => boolean>(() => true);

/**
 * Whether a press that began at a time was made once el had stood, ready,
 * where it is for [SEEN_MS], counted from the frame that shows it so (the
 * module doc's "Stood from the frame that shows it"): never while it is not
 * ready, and again from each commit that moves it, since a sibling drawn above
 * it does, and from each move of the held picture ([PictureStood]).
 */
function useStood(el: RefObject<HTMLElement | null>, ready: boolean): (began: number) => boolean {
  /** When el was first known painted where it stands, ready: Infinity until then. */
  const since = useRef(Infinity);
  /** Where el stood at its last commit, or at a paint that found it moved; null undrawn. */
  const place = useRef<number | null>(null);
  /** Calls off the wait for the frame that shows el where it stands, while one is pending. */
  const wait = useRef<(() => void) | null>(null);
  const callOff = () => {
    wait.current?.();
    wait.current = null;
  };
  // A PAINT FINDING EL MOVED SINCE ITS COMMIT, by what no commit here drew (a
  // font loading above it), may have shown it where it stood before: the wait
  // goes on to the frame that shows it where it is now.
  const stand = () => {
    wait.current = afterPaint(() => {
      wait.current = null;
      const top = el.current?.offsetTop ?? null;
      if (top === place.current) {
        since.current = performance.now();
      } else {
        place.current = top;
        stand();
      }
    });
  };
  // A WAIT OUTLASTS COMMITS that leave el ready where it stood, or a panel
  // drawn again in every frame would never let it stand; any other calls the
  // wait off, so no frame painted before that commit counts.
  useLayoutEffect(() => {
    const top = el.current?.offsetTop ?? null;
    if (!ready || top !== place.current) {
      callOff();
      since.current = Infinity;
    }
    place.current = top;
    if (ready && top !== null && since.current === Infinity && wait.current === null) stand();
  });
  // Unmounted, or unmounted to be mounted again as StrictMode does: nothing
  // waits on a frame for it, and a mount waits afresh.
  useLayoutEffect(() => callOff, []);
  const pictureStood = useContext(PictureStood);
  return (began) => began - since.current >= SEEN_MS && pictureStood(began);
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

/**
 * The presses of controls that move with the held picture alone, by stood
 * (`steady.ts`): a pointer's click taken only where its press began once the
 * picture had stood, each of a double click alike; a click no pointer began
 * wherever it stands.
 */
export function usePicturePresses(stood: (began: number) => boolean): StillPresses {
  return usePointer((e, began) => e.detail === 0 || (began !== null && stood(began)));
}
