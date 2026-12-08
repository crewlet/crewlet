import { useEffect, useId, useMemo, useReducer, useRef, type FocusEvent } from "react";

/**
 * The props of an element that takes the focus when the control that held it
 * goes away: its id, `tabIndex: -1` so a script can focus it and a Tab press
 * cannot stop on it, and a name read off its own words.
 */
export interface FocusLanding {
  id: string;
  tabIndex: -1;
  "aria-labelledby": string;
}

/**
 * Where the focus lands once `active` turns true.
 *
 * A PRESS THAT REPLACES ITS OWN BUTTON (an option sending an answer, whose
 * outcome line takes the options' place) drops the focus to the document's
 * body: a keyboard reader's next Tab starts again from the top of the page,
 * and a screen reader is left nowhere near what the press did. The element
 * spread with these props takes it instead, and ONLY WHILE NOTHING ELSE
 * HOLDS IT: a reader who moved on while the write was out keeps their place.
 */
export function useFocusLanding(active: boolean): FocusLanding {
  const id = useId();
  useEffect(() => {
    if (!active) return;
    const held = document.activeElement;
    if (held && held !== document.body) return;
    document.getElementById(id)?.focus();
  }, [active, id]);
  return { id, tabIndex: -1, "aria-labelledby": id };
}

/** What a container keeps of the focus inside it ([useKeptFocus]). */
export interface KeptFocus {
  /** For the container: what takes focus in it is kept. */
  onFocus: (event: FocusEvent) => void;
  /**
   * For the container: a move off it within the page forgets what it kept
   * ([movedOff]); the browser letting go of what can no longer hold focus
   * ([holdsFocus]) draws the container again, for [gone] to say so.
   */
  onBlur: (event: FocusEvent) => void;
  /** Whether what it kept lost focus with no move of the person's, which it then forgets. */
  gone: () => boolean;
}

/**
 * What last took focus in a container, for a control a commit takes away, or
 * leaves in place unable to hold focus, which the browser drops on the page:
 * once [gone] says so and focus is on the page ([focusOnPage]), the container
 * lands it where it belongs. A NODE KEPT IN PLACE LOSES FOCUS TOO: one a
 * commit strips of its tabindex is blurred inside the commit, where React
 * dispatches no event, so [gone] asks whether it still holds focus, never
 * only whether it is in the document; one a commit hides, disables or makes
 * inert is blurred a frame later, and [onBlur] draws the container again for
 * it, but while another window is in front the browser lets go of it with no
 * blur, so the window coming back draws the container again. A dialog it
 * opens is portalled out, and keeps focus its own way.
 */
export function useKeptFocus(): KeptFocus {
  const kept = useRef<Element | null>(null);
  const [, drawAgain] = useReducer((n: number) => n + 1, 0);
  useEffect(() => {
    const back = () => {
      if (kept.current !== null && document.activeElement !== kept.current) drawAgain();
    };
    window.addEventListener("focus", back);
    return () => window.removeEventListener("focus", back);
  }, []);
  return useMemo<KeptFocus>(
    () => ({
      onFocus: (event) => {
        kept.current = event.currentTarget.contains(event.target) ? event.target : null;
      },
      onBlur: (event) => {
        if (!movedOff(event)) return;
        if (holdsFocus(event.target)) kept.current = null;
        else drawAgain();
      },
      gone: () => {
        const was = kept.current;
        if (was === null || (was.isConnected && document.activeElement === was)) return false;
        kept.current = null;
        return true;
      },
    }),
    [],
  );
}

/**
 * Whether `el` can still hold focus: in the document and drawn, neither
 * disabled nor inert, and focusable at all, natively or by a tabindex of its
 * own. A person moving off one leaves it able to; the browser blurs one
 * that no longer is.
 */
function holdsFocus(el: Element): boolean {
  if (!el.isConnected || el.closest("[hidden],[inert]") !== null || el.matches(":disabled")) {
    return false;
  }
  // jsdom lays nothing out, and has no `checkVisibility`.
  if (
    typeof el.checkVisibility === "function" &&
    !el.checkVisibility({ visibilityProperty: true })
  ) {
    return false;
  }
  return el.hasAttribute("tabindex") || (el as HTMLElement).tabIndex >= 0;
}

/**
 * Whether a blur moved focus off its container within the page. THE WINDOW
 * LOSING FOCUS (another app or window in front, the browser's own address
 * bar) blurs the focused element too, with nothing related, but the document
 * keeps it as its active element, the one focus comes back to; a move within
 * the page clears that before its blur, in Chromium, Firefox and WebKit
 * alike. So the active element is the test, never `document.hasFocus()`,
 * which asks whether the page holds focus at all, not where it comes back.
 */
function movedOff(event: FocusEvent): boolean {
  return (
    !event.currentTarget.contains(event.relatedTarget) && document.activeElement !== event.target
  );
}

/** Whether focus is on the page itself: nothing holds it, or what did left the document. */
export function focusOnPage(): boolean {
  const at = document.activeElement;
  return at === null || at === document.body || !at.isConnected;
}
