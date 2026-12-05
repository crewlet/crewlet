import { useEffect, useId, useMemo, useRef, type FocusEvent } from "react";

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
  /** For the container: a move off it within the page forgets what it kept ([movedOff]). */
  onBlur: (event: FocusEvent) => void;
  /** Whether a commit took away what it kept, which it then forgets. */
  gone: () => boolean;
}

/**
 * What last took focus in a container, for a control a commit takes away
 * while it holds focus, which the browser drops on the page: once [gone]
 * says so and focus is on the page ([focusOnPage]), the container lands it
 * where it belongs. A dialog it opens is portalled out, and keeps focus its
 * own way.
 */
export function useKeptFocus(): KeptFocus {
  const kept = useRef<Element | null>(null);
  return useMemo<KeptFocus>(
    () => ({
      onFocus: (event) => {
        kept.current = event.currentTarget.contains(event.target) ? event.target : null;
      },
      onBlur: (event) => {
        if (movedOff(event)) kept.current = null;
      },
      gone: () => {
        const was = kept.current;
        if (was === null || was.isConnected) return false;
        kept.current = null;
        return true;
      },
    }),
    [],
  );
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
