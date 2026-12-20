/**
 * A held browser's picture kept where the person sees it, and whether a press
 * came once it had stood there.
 *
 * # Why
 *
 * While a person holds the browser, what is drawn above its panel goes on
 * changing by itself: the run's live output grows as the agent works on, and
 * a notice comes or goes. Each moves the picture, and a press aimed at one
 * point of the page lands, the picture moved under the pointer, on another,
 * done there as the company. So each frame, while the hold lives here, a move
 * of the picture on the screen that no scroll made is undone by scrolling what
 * holds it as far, before the frame is painted ([useSteady]), where the frame
 * before showed it on the screen. A move is measured from where the picture
 * was kept, never from the last frame, so one too slow to show in any frame
 * adds up all the same. Where what holds it shrinks at its end, the web
 * browser puts its scroll at the new end: that is part of the move, never a
 * scroll. A scroll under way is let finish, a move made meanwhile going with
 * it: one made against a smooth scroll would cut it short or lose to it.
 *
 * The web browser's own scroll anchoring is off while the picture is on the
 * screen: it keeps in place the first thing in view, which the live output
 * above the panel can be, and what grows under it moves the rest; it would
 * also scroll for what this undoes, a second time. With the picture out of
 * view it is on, as it is with nothing held, and keeps in place what the
 * person reads instead.
 *
 * # Whose scroll
 *
 * A scroll of the person's moves the picture where they see it go: one begun
 * by their input the page left to the web browser, a wheel or a key it did not
 * claim or a press or a finger anywhere but on the picture, which claims its
 * own ([SCROLL_SHOWN_FRAMES]), and going on in every frame after that scrolls
 * on, as a smooth scroll and a fling do. Any other, as the dashboard's own when
 * it shows what the page asks, moves it where the person did not make it go.
 *
 * # Where it cannot be kept
 *
 * What scrolls the picture may be at its top or its end, or not scroll at all,
 * a picture drawn at another size or across cannot be scrolled back, and a
 * scroll is never undone. Where the picture moved on the person's screen so,
 * on it or onto it, but by a scroll of theirs, a press goes only where it
 * began [SEEN_MS] or more after the frame that showed it where it stands
 * ([Steady.stood]), and never while it stands somewhere no frame has shown
 * yet: a press on the picture (`capture.ts`), and a pointer's press of the
 * controls' row or of the held page's controls, which moved with it
 * (`presses.ts`).
 */

import { useCallback, useEffect, useRef, type RefObject } from "react";

import { afterPaint, SEEN_MS } from "./presses.ts";

/**
 * The least move of the picture this undoes or counts, in CSS pixels: ONE.
 * Less is layout's rounding, and moves a press read on the picture by less
 * than the page's pixels one of its own spans.
 */
const MOVED_PX = 1;

/**
 * How many frames a scroll begun by the person's input shows within, from the
 * input: THREE. Chromium shows a wheel's and a key's at the second frame after
 * it, as measured on the pinned one, and one more lets a busier page or
 * another browser show it a frame late. A scroll shown later counts as
 * nobody's, which holds a press back rather than letting one through.
 */
const SCROLL_SHOWN_FRAMES = 3;

/** Input the page claims where it is the picture's own: a wheel or a key it reads. */
const CLAIMED = ["wheel", "keydown"];

/** Input that scrolls nothing where it is on the picture: a press, or a finger's move. */
const PLACED = ["pointerdown", "touchmove"];

/** Where a picture stood at a frame. */
interface Place {
  el: HTMLElement;
  scroller: Element;
  /** How far what scrolls it was scrolled, and the farthest it could be. */
  scrolled: number;
  end: number;
  /** Where it is kept on the screen: where a frame showed it, moved since by under [MOVED_PX]. */
  shown: DOMRect;
  /** Whether the frame showed it on the screen, within what scrolls it. */
  seen: boolean;
}

/** Whether two boxes on the screen stand within a pixel of each other, at the same size. */
function same(a: DOMRect, b: DOMRect): boolean {
  return (
    Math.abs(a.top - b.top) < MOVED_PX &&
    Math.abs(a.left - b.left) < MOVED_PX &&
    Math.abs(a.width - b.width) < MOVED_PX &&
    Math.abs(a.height - b.height) < MOVED_PX
  );
}

/** What scrolls el: the nearest ancestor whose overflow scrolls, else the document. */
function scrollerOf(el: HTMLElement): Element {
  const root = document.scrollingElement ?? document.documentElement;
  for (let up = el.parentElement; up && up !== root; up = up.parentElement) {
    const { overflowY } = getComputedStyle(up);
    if (overflowY === "auto" || overflowY === "scroll") return up;
  }
  return root;
}

/** Where el stands now, within scroller. */
function placeOf(el: HTMLElement, scroller: Element): Place {
  const shown = el.getBoundingClientRect();
  const root = scroller === (document.scrollingElement ?? document.documentElement);
  const view = root ? new DOMRect(0, 0, innerWidth, innerHeight) : scroller.getBoundingClientRect();
  return {
    el,
    scroller,
    scrolled: scroller.scrollTop,
    end: scroller.scrollHeight - scroller.clientHeight,
    shown,
    seen:
      shown.bottom > Math.max(view.top, 0) &&
      shown.top < Math.min(view.bottom, innerHeight) &&
      shown.right > Math.max(view.left, 0) &&
      shown.left < Math.min(view.right, innerWidth),
  };
}

/** A held picture as [useSteady] keeps it. */
export interface Steady {
  /**
   * Whether a press begun at began (on the page's clock) came once the
   * picture stood where the screen shows it, for [SEEN_MS]: always while
   * nothing is held.
   */
  stood(began: number): boolean;
}

/**
 * Keeps the picture drawn in frame where the person sees it while held (the
 * module doc), and says whether a press came once it stood there.
 */
export function useSteady(frame: RefObject<HTMLElement | null>, held: boolean): Steady {
  /** Where the picture is kept, null with none drawn or nothing held. */
  const last = useRef<Place | null>(null);
  /** When the person's screen last showed the picture moved: -Infinity where it never did. */
  const moved = useRef(-Infinity);
  useEffect(() => {
    if (!held) return;
    /** Each scroller's own anchoring, given back as the picture leaves view or the hold ends. */
    const anchoring = new Map<HTMLElement, string>();
    const anchor = (scroller: Element, on: boolean) => {
      if (!(scroller instanceof HTMLElement)) return;
      const own = anchoring.get(scroller);
      if (on && own !== undefined) {
        scroller.style.overflowAnchor = own;
        anchoring.delete(scroller);
      } else if (!on && own === undefined) {
        anchoring.set(scroller, scroller.style.overflowAnchor);
        scroller.style.overflowAnchor = "none";
      }
    };
    /**
     * How many frames more a scroll is the person's, from their last input,
     * and whether the last frame's was.
     */
    let armed = 0;
    let theirs = false;
    const arm = (e: Event) => {
      const on = e.target instanceof Node && frame.current?.contains(e.target) === true;
      if (CLAIMED.includes(e.type) ? !e.defaultPrevented : !on) armed = SCROLL_SHOWN_FRAMES;
    };
    for (const type of [...CLAIMED, ...PLACED]) addEventListener(type, arm, { passive: true });
    let callOff: (() => void) | null = null;
    /** The picture moved on the person's screen: it stands from the frame that shows it so. */
    const stamp = () => {
      moved.current = performance.now();
      callOff?.();
      callOff = afterPaint(() => {
        callOff = null;
        moved.current = performance.now();
      });
    };
    const tick = () => {
      next = requestAnimationFrame(tick);
      const yours = armed > 0;
      armed = Math.max(0, armed - 1);
      const el = frame.current;
      const before = last.current;
      if (!el) {
        last.current = null;
        return;
      }
      const scroller = before?.el === el ? before.scroller : scrollerOf(el);
      let now = placeOf(el, scroller);
      if (before?.el !== el || before.scroller !== scroller) {
        theirs = false;
        anchor(scroller, !now.seen);
        last.current = now;
        return;
      }
      // THE WEB BROWSER'S OWN SCROLL, as what scrolls it shrank past where it
      // was scrolled: it was put at the new end, which is part of the move.
      const clamped = before.scrolled - now.end >= MOVED_PX;
      const scroll = now.scrolled - (clamped ? now.end : before.scrolled);
      if (clamped ? Math.abs(scroll) >= MOVED_PX : scroll !== 0) {
        // A SCROLL UNDER WAY, which this did not make, moves it with what moved
        // it meanwhile: one made against it would cut it short or lose to it.
        // One the person's input began moved it where they see it go, and one
        // with the picture out of view, before and after, nowhere on the screen.
        theirs = yours || theirs;
        if (!theirs && !same(now.shown, before.shown) && (before.seen || now.seen)) stamp();
      } else {
        theirs = false;
        // MOVED ON THE SCREEN BY WHAT NO SCROLL DID: undone by scrolling as far,
        // where the person could see it; out of view, the web browser's own
        // anchoring keeps what they read.
        const off = now.shown.top - before.shown.top;
        if (Math.abs(off) >= MOVED_PX && before.seen) {
          scroller.scrollBy({ top: off, behavior: "instant" });
          now = placeOf(el, scroller);
        }
        if (same(now.shown, before.shown)) now = { ...now, shown: before.shown };
        else if (before.seen || now.seen) stamp();
      }
      anchor(scroller, !now.seen);
      last.current = now;
    };
    let next = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(next);
      callOff?.();
      for (const type of [...CLAIMED, ...PLACED]) removeEventListener(type, arm);
      last.current = null;
      for (const [scroller, was] of anchoring) scroller.style.overflowAnchor = was;
    };
  }, [frame, held]);
  const stood = useCallback((began: number) => {
    const at = last.current;
    if (at && !same(at.el.getBoundingClientRect(), at.shown)) return false;
    return began - moved.current >= SEEN_MS;
  }, []);
  return { stood };
}
