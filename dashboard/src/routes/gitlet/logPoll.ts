/**
 * The code log's cadence, the one every screen that reads the code log keeps:
 * Gitlet's listings, pages and peek, and the listings other screens mount
 * (`ChangeList.tsx`), Home's code card among them. A module of its own, so a
 * screen that paces a read by it fetches none of them.
 */

/**
 * How often an open screen reads the code log again: a MINUTE, one value for
 * every reader, so a row, the peek beside it and the page it opens move
 * together. A listing reads its first page again only while nothing past it
 * is loaded. The code log has no push to the dashboard, so another seat's
 * push or review reaches an open screen by this read, or by the reader's own
 * press, or not at all.
 */
export const CODE_LOG_POLL_MS = 60_000;
