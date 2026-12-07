/**
 * Whether an element is on screen: it intersects the viewport, by one
 * `IntersectionObserver` at threshold 0. False with no element, and true where
 * the browser has no observer (jsdom), as a screen that cannot tell draws
 * what it would draw in view.
 *
 * THE ELEMENT, NOT A REF: pass the node a callback ref stored in state, so a
 * node that mounts late or is replaced is observed, and the last one let go.
 */

import { useEffect, useState } from "react";

export function useOnScreen(el: Element | null): boolean {
  const observing = typeof IntersectionObserver !== "undefined";
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    if (!el || !observing) return;
    const watch = new IntersectionObserver(
      (entries) => {
        const last = entries[entries.length - 1];
        if (last) setSeen(last.isIntersecting);
      },
      { threshold: 0 },
    );
    watch.observe(el);
    return () => {
      watch.disconnect();
      setSeen(false);
    };
  }, [el, observing]);
  if (!el) return false;
  return observing ? seen : true;
}
