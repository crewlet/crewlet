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
 * of the picture within what scrolls it, which no scroll makes, is undone by
 * scrolling that as far, before the frame is painted ([useSteady]), while the
 * picture is on the screen: a person reading the page elsewhere is not moved
 * along. The web browser's own scroll anchoring is off there meanwhile: it
 * keeps in place the first thing in view, which the live output above the
 * panel can be, and what grows under it moves the rest; it would also scroll
 * for what this undoes, a second time.
 *
 * # Where it cannot be kept
 *
 * What scrolls the picture may be at its top or its end, or not scroll at
 * all, and a picture drawn at another size or across cannot be scrolled back.
 * It moved on the person's screen then, and a press goes only where it began
 * [SEEN_MS] or more after the frame that showed the picture where it stands
 * ([Steady.stood]), and never while it stands somewhere no frame has shown
 * yet: a press on the picture (`capture.ts`), and a press of a control beside
 * or under it, which moved with it (`presses.ts`). A scroll the person made
 * moves it where they see it go, so it is no such move.
 */

import { useCallback, useEffect, useRef, type RefObject } from "react";

import { afterPaint, SEEN_MS } from "./presses.ts";

/**
 * The least move of the picture this undoes or counts, in CSS pixels: ONE.
 * Less is layout's rounding, and moves a press read on the picture by less
 * than the page's pixels one of its own spans.
 */
const MOVED_PX = 1;

/** Where a picture stood at a frame. */
interface Place {
  el: HTMLElement;
  scroller: Element;
  /** Its top within what scrolls it, which scrolling it leaves as it is. */
  within: number;
  /** How far what scrolls it was scrolled. */
  scrolled: number;
  /** Where the frame showed it on the screen. */
  shown: DOMRect;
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
  const top = root ? 0 : scroller.getBoundingClientRect().top + scroller.clientTop;
  return {
    el,
    scroller,
    within: shown.top - top + scroller.scrollTop,
    scrolled: scroller.scrollTop,
    shown,
  };
}

/** Whether a box is on the screen. */
function inView(box: DOMRect): boolean {
  return box.bottom > 0 && box.top < innerHeight && box.right > 0 && box.left < innerWidth;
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
  /** Where the picture stood at the last frame, null with none drawn or nothing held. */
  const last = useRef<Place | null>(null);
  /** When the person's screen last showed the picture moved: -Infinity where it never did. */
  const moved = useRef(-Infinity);
  useEffect(() => {
    if (!held) return;
    /** The anchoring each scroller had, to give back as the hold ends here. */
    const anchoring = new Map<HTMLElement, string>();
    let callOff: (() => void) | null = null;
    const tick = () => {
      next = requestAnimationFrame(tick);
      const el = frame.current;
      const before = last.current;
      if (!el) {
        last.current = null;
        return;
      }
      const scroller = before?.el === el ? before.scroller : scrollerOf(el);
      if (scroller instanceof HTMLElement && !anchoring.has(scroller)) {
        anchoring.set(scroller, scroller.style.overflowAnchor);
        scroller.style.overflowAnchor = "none";
      }
      let now = placeOf(el, scroller);
      if (before?.el !== el || before.scroller !== scroller) {
        last.current = now;
        return;
      }
      // How far the person scrolled it since the last frame: no anchoring
      // does, and this has not yet.
      const theirs = now.scrolled - before.scrolled;
      // DRAWN ELSEWHERE WITHIN WHAT SCROLLS IT, by what no scroll did: undone
      // by scrolling as far, where the person can see it.
      const drift = now.within - before.within;
      if (Math.abs(drift) >= MOVED_PX && inView(now.shown)) {
        scroller.scrollBy({ top: drift, behavior: "instant" });
        now = placeOf(el, scroller);
      }
      // WHERE THE PERSON'S OWN SCROLL PUTS IT, it moved nowhere they did not see it go.
      const { x, width, height } = before.shown;
      if (!same(now.shown, new DOMRect(x, before.shown.y - theirs, width, height))) {
        moved.current = performance.now();
        callOff?.();
        callOff = afterPaint(() => {
          callOff = null;
          moved.current = performance.now();
        });
      }
      last.current = now;
    };
    let next = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(next);
      callOff?.();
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
