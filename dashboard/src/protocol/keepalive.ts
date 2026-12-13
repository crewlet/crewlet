/**
 * Keeping a tab's session alive while it only listens.
 *
 * A session ends once unused for the company's idle limit
 * (`sign_in.idle_timeout_seconds`), and what counts as something happening is a REQUEST: the
 * engine re-issues the cookie with a fresh idle deadline on any answer to a
 * request carrying one that is five minutes old (`session.ReissueAfter`). The
 * live socket neither enforces nor extends that deadline — it is authenticated
 * once, at its handshake — so a tab somebody leaves open on a dashboard that
 * only reads the socket would idle out with the person looking at it, and the
 * next reconnect would land them on the sign-in form.
 *
 * So while the socket is open, a REST read is made at least once per
 * re-issue interval — `GET /auth/session`, the cheapest guarded read there is —
 * unless some other request already heard from the engine since the last
 * tick, which re-issued the cookie just as well. Hidden or not: an open live
 * view is somebody using the dashboard, and the session's absolute deadline
 * still bounds how long that can last. A 401 is read where every other is
 * (`rest.ts`): the engine's is a session that ended, which needs a sign-in.
 *
 * THE READ IS MADE FOR THE TAB'S READER (`auth.keepAlive`), unlike the frame's
 * read of who the session is, so it is also how a tab that only listens learns
 * the browser changed hands under it: somebody signed in as somebody else in
 * another tab and the close of this tab's session never reached its socket.
 * The engine refuses the read `reader_changed`, and the tab is handed over
 * within TWO intervals — under ten minutes of the sign-in — rather than
 * drawing the last person's company for as long as it stays open. Two, not
 * one: a tick passes over a tab the engine answered less than an interval
 * ago, and that answer may have come just before the sign-in.
 *
 * A READ THE ENGINE REFUSED NAMING A WAIT (a `503` it wrote, as while the
 * node cannot read its sessions) renewed nothing, though it counts as an
 * answer ([lastAnsweredAt]): it is made again once that wait is out, as often
 * as the engine names one, while the keepalive runs and the socket is open,
 * as every read no press made waits out the engine's wait (`rest.ts`'s
 * [engineWaitMs]). Any other failure waits for the next tick.
 */

import { auth } from "./auth.ts";
import { engineWaitMs, lastAnsweredAt } from "./rest.ts";

/**
 * How often an open tab makes sure the engine has heard from it, in ms:
 * the engine's own re-issue interval (`session.ReissueAfter`, five minutes).
 * Any sooner re-issues nothing — a cookie younger than that is not
 * re-issued — and any later lets a whole interval go unrenewed.
 */
export const SESSION_KEEPALIVE_MS = 300_000;

/** What the keepalive needs of the socket: whether it is open now. */
export interface Connected {
  readonly connected: boolean;
}

export class SessionKeepAlive {
  private timer: ReturnType<typeof setInterval> | 0 = 0;
  /** The read made again once the wait the engine named for the last one is out. */
  private again: ReturnType<typeof setTimeout> | 0 = 0;

  constructor(private readonly socket: Connected) {}

  start(): void {
    if (this.timer) return;
    this.timer = setInterval(() => this.tick(), SESSION_KEEPALIVE_MS);
  }

  stop(): void {
    clearInterval(this.timer);
    this.timer = 0;
    clearTimeout(this.again);
    this.again = 0;
  }

  /** One interval: a read, unless the socket is down or a request already answered. */
  tick(now: number = Date.now()): void {
    if (!this.socket.connected) return;
    if (now - lastAnsweredAt() < SESSION_KEEPALIVE_MS) return;
    this.read();
  }

  /**
   * The session read. A refusal is noted by `rest.ts` (the engine's 401 needs
   * a sign-in, a `reader_changed` hands the tab over); one naming a wait is
   * read again once it is out while the keepalive runs (see the module's
   * note), and nothing else asks before the next tick.
   */
  private read(): void {
    clearTimeout(this.again);
    this.again = 0;
    auth.keepAlive().catch((err: unknown) => {
      const wait = engineWaitMs(err);
      if (wait === null || this.timer === 0) return;
      this.again = setTimeout(() => {
        this.again = 0;
        if (this.socket.connected) this.read();
      }, wait);
    });
  }
}
