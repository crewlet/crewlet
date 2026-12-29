import { useCallback, useEffect, useRef } from "react";

/**
 * Runs a change of the page once no press is under way: at once, or after the
 * click that the press ends in.
 *
 * WHAT A PRESS TAKES EFFECT ON IS WHERE IT IS LET GO: a field left by pressing
 * a button is left as the button goes down, and a line drawn at that moment
 * moves the button from under the pointer, so nothing is clicked.
 */
export function useAfterPress(): (change: () => void) => void {
  const pressed = useRef(false);
  const waiting = useRef<(() => void)[]>([]);
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const down = () => {
      pressed.current = true;
    };
    const over = () => {
      pressed.current = false;
      // AFTER THE CLICK, which the browser sends once the press is over.
      timer = setTimeout(() => {
        for (const change of waiting.current.splice(0)) change();
      });
    };
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("pointerup", over, true);
    document.addEventListener("pointercancel", over, true);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("pointerup", over, true);
      document.removeEventListener("pointercancel", over, true);
    };
  }, []);
  return useCallback((change) => {
    if (pressed.current) waiting.current.push(change);
    else change();
  }, []);
}
