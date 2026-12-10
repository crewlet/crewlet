/**
 * The builder core's interfaces, bound to the browser.
 *
 * THE ONE PLACE THE MODEL MEETS A GLOBAL. `model/` takes time, storage,
 * randomness and the network as arguments so every rule in it runs under a
 * test with a fake clock and a scripted engine; `Builder.tsx` owns their
 * lifetimes, and this module is what it hands over.
 *
 * - The TRANSPORT is not here: it is `protocol/configWrite.ts`'s
 *   `configTransport`, the one path every screen that writes the company
 *   document takes, and the model's `ConfigTransport` is its shape. What is
 *   here is its form for a request no press asked for ([throughWaits]).
 * - The CLOCK is monotonic (`performance.now`), because the check's debounce
 *   and backoff, and the wait the engine names for a read, are durations and
 *   a wall clock moved by NTP or a suspended laptop would fire them early or
 *   never.
 * - Randomness is `crypto.getRandomValues`, which every browsing context has.
 *   `crypto.randomUUID` does not: it exists only in a secure context, and the
 *   dashboard of a node reached at `http://10.0.0.4:8000` is not one.
 * - Storage is `sessionStorage`, reached through a guarded read because the
 *   accessor itself can throw (a sandboxed frame, blocked site data).
 */

import { answerThroughWaits } from "~/protocol/configWrite.ts";
import type { DraftStorage } from "./model/persistence.ts";
import type { KeySource } from "./model/keys.ts";
import { isCheckRequest, type Clock, type ConfigTransport } from "./model/transport.ts";

/** A monotonic clock and one-shot timers. */
export const browserClock: Clock = {
  now: () => performance.now(),
  setTimer: (callback, ms) => {
    const timer = setTimeout(callback, ms);
    return () => clearTimeout(timer);
  },
};

/**
 * `transport` for the builder's requests no press asked for: the document's
 * read, a save a previous visit sent settled, a draft with no work stood on
 * a newer revision. A read or a dry run the engine refused naming a wait is
 * made again once the wait is out on `clock`, as often as it names one,
 * until its signal ends ([answerThroughWaits]), as a screen's own read is. A
 * save goes as it is: a write is never sent again unasked.
 */
export function throughWaits(transport: ConfigTransport, clock: Clock): ConfigTransport {
  const again: typeof answerThroughWaits = (read, signal) =>
    answerThroughWaits(read, signal, (fire, ms) => clock.setTimer(fire, ms));
  return {
    send: (request, signal) =>
      isCheckRequest(request)
        ? again((s) => transport.send(request, s), signal)
        : transport.send(request, signal),
    current: (signal) => again((s) => transport.current(s), signal),
    revision: (id, signal) => again((s) => transport.revision(id, s), signal),
  };
}

/**
 * How many random bytes a minted token carries. Sixteen bytes is 128 bits,
 * the entropy of a random UUID: enough that two keys minted in one draft, or
 * two write ids from two tabs, never collide. Hex-encoded that is 32
 * characters, inside the 64 a minted key and a write id may hold.
 */
const TOKEN_BYTES = 16;

/** Random tokens for minted node keys and write ids. */
export const randomKeys: KeySource = {
  next: () => {
    const bytes = crypto.getRandomValues(new Uint8Array(TOKEN_BYTES));
    return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  },
};

/** The tab's session storage, or `null` when the browser refuses it. */
export function sessionDraftStorage(): DraftStorage | null {
  try {
    return globalThis.sessionStorage ?? null;
  } catch {
    return null;
  }
}
