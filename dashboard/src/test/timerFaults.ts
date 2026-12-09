/**
 * What timer callbacks throw while a case runs, kept rather than left uncaught.
 *
 * A fault of the page's own is said where every uncaught error is said, from a
 * timer (`lib/useRest.ts`, `lib/refusal.ts`), and one left uncaught fails the
 * run whatever the case asserts. A case that provokes one on purpose keeps
 * what the timers throw from then on, reads it from `thrown`, and puts the
 * timers back with `restore`. Every timer still runs at its own delay: this
 * changes what a throw does, never when anything fires.
 */

import { vi } from "vitest";

export function keepTimerFaults(): { thrown: unknown[]; restore: () => void } {
  const thrown: unknown[] = [];
  const real = globalThis.setTimeout;
  const spy = vi.spyOn(globalThis, "setTimeout").mockImplementation(((
    run: (...args: unknown[]) => void,
    ms?: number,
    ...args: unknown[]
  ) =>
    real(() => {
      try {
        run(...args);
      } catch (err) {
        thrown.push(err);
      }
    }, ms)) as typeof setTimeout);
  return { thrown, restore: () => spy.mockRestore() };
}
