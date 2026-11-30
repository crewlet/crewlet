/**
 * The degraded-mode snapshot, over HTTP.
 *
 * The socket carries the projection and every question the query registry
 * answers. This remains for exactly one case: a socket that cannot connect
 * at all — usually a corporate proxy refusing the upgrade, or an engine
 * restarting. While the socket is down the client polls this snapshot so the
 * page keeps telling the truth, and it stops the moment the socket is back.
 *
 * It is not the dashboard's only HTTP. Writes and the guarded reads no query
 * answers (`/secrets`, `/setup`, `/config`) go over REST through `rest.ts`,
 * and a screen reads those through `lib/useRest.ts`. What this file keeps is
 * its own separation: it had a second entry once, and that one is why the
 * Fleet screen shipped dead — a screen reaching for its own transport takes
 * its client from somewhere, and the somewhere it chose was a context field
 * the shell never populated. Only `socket.ts` imports this file.
 */

import { refused } from "./rest.ts";
import { readerHeaders } from "./signin.ts";
import type { Snapshot } from "./types.ts";

/**
 * What one read of the degraded-mode snapshot came to: the snapshot, or no
 * snapshot and when the engine said to ask again.
 *
 * TWO STATES THE CALLER CANNOT MISTAKE FOR EACH OTHER, and never an error
 * object beside a snapshot's fields. That shape was tried: the caller guarded
 * with `!snap._error`, which is TRUE for zero, so the one case this whole
 * fallback exists for — the network completely gone — applied the error object
 * as if it were a snapshot and replaced agents, events, executors, org and
 * tools with empties. The page went blank at the exact moment the last state it
 * received was the only thing it had.
 */
export type SnapshotRead =
  | { readonly state: "read"; readonly snapshot: Snapshot }
  /**
   * The engine's `401`: nobody is signed in, and no later read answers
   * otherwise until somebody is — which the socket's own dial notices.
   */
  | { readonly state: "nobody" }
  | {
      readonly state: "unread";
      /**
       * [RestError.retryHint]: a `503` the engine wrote says when to ask
       * again, zero where waiting will not change it; null for everything
       * else — the network, a proxy, any other refusal.
       */
      readonly retryAfter: number | null;
    };

export const api = {
  /** The degraded-mode snapshot, or why not and when to ask again. */
  async snapshot(): Promise<SnapshotRead> {
    try {
      // The session cookie is the credential, as it is on every request this
      // dashboard makes (see rest.ts).
      const response = await fetch(location.origin + "/stream/snapshot", {
        credentials: "same-origin",
        cache: "no-store",
        // MADE FOR THE TAB'S READER, as every request `rest.ts` makes is: a
        // snapshot of somebody else's company is not one to draw here.
        headers: readerHeaders(),
      });
      if (!response.ok) {
        // READ AS EVERY REFUSED ANSWER IS (`rest.ts`'s `refused`): the
        // engine's 401 is nobody signed in, which the sign-in screen repairs,
        // a 409 `reader_changed` hands the tab to whoever holds the browser
        // now, and only a 503 the engine wrote carries its hint.
        const refusal = await refused(response);
        return refusal.needsSignIn
          ? { state: "nobody" }
          : { state: "unread", retryAfter: refusal.retryHint };
      }
      return { state: "read", snapshot: (await response.json()) as Snapshot };
    } catch {
      // A refused connection, a DNS failure, or a proxy answering 200 with an
      // HTML error page (which fails to parse as JSON).
      return { state: "unread", retryAfter: null };
    }
  },
};
