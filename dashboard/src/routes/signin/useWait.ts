import { useEffect, useState } from "react";

/**
 * The whole seconds until an attempt the engine is holding off is looked at
 * again, 0 when there is no wait, and the way to hold the next attempt for a
 * wait in milliseconds. It ticks once a second, so the button can count it down.
 */
export function useWait(): [number, (ms: number) => void] {
  const [until, setUntil] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (until === 0) return;
    const timer = setInterval(() => {
      const tick = Date.now();
      setNow(tick);
      if (tick >= until) setUntil(0);
    }, 1000);
    return () => clearInterval(timer);
  }, [until]);
  const left = until === 0 ? 0 : Math.max(0, Math.ceil((until - now) / 1000));
  return [
    left,
    (ms) => {
      // A ZERO IS "NOW" (`throttledWaitMs`): nothing to hold.
      if (!(ms > 0)) return;
      const start = Date.now();
      setNow(start);
      setUntil(start + ms);
    },
  ];
}
