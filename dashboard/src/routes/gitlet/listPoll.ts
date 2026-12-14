/**
 * The cadence of a listing of the code log, wherever it is mounted: Gitlet's
 * change rows in a task, a seat's Code section or the reviews a person owes
 * (`ChangeList.tsx`), and Home's code card. A module of its own, so a screen
 * that paces a read by it fetches none of the listing.
 */

/**
 * How often a listing's first page is read again while it is open and
 * nothing past it is loaded: a MINUTE, the cadence every reader of the code
 * log keeps (Gitlet › Changes, Repositories, Pushes). The code log has no push
 * to the dashboard, so another seat's review reaches the screen by this read
 * or not at all.
 */
export const CODE_LIST_POLL_MS = 60_000;
