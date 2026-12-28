/**
 * Leaving for the company's single sign-on, and where the tab goes on when it
 * comes back.
 *
 * The page is LOADED ANEW on the way back: the engine lands a completed
 * sign-in on the dashboard's own front page and a failed one on the sign-in,
 * and neither address knows the page the person had opened. So the tab keeps
 * it while it is away, and the next page the tab boots takes it, whatever that
 * page is: kept longer, it would send somebody to a page they asked for in
 * another sitting.
 *
 * ONLY A PAGE OF OURS IS FOLLOWED ([safeNext], where it is taken): what is kept
 * came from the address's `next`, which an outsider can choose, and nothing in
 * the address the browser comes back to is followed at all.
 */

import { buildHash, parseHash } from "~/app/router.tsx";
import { LANDING, safeNext } from "~/lib/session.ts";
import { STORAGE_KEYS } from "~/lib/storage.ts";

/** The move to another site, an object so a suite can stand in for it. */
export const away = {
  go(url: string): void {
    location.assign(url);
  },
};

/** Go to the issuer at `url`, and on to `next` once signed in. */
export function leaveForIssuer(url: string, next: string | null): void {
  try {
    sessionStorage.setItem(STORAGE_KEYS.issuerNext, next ?? LANDING);
  } catch {
    // Refused: the sign-in lands on the front page.
  }
  away.go(url);
}

/** Take the page the tab kept, or null where it kept none. */
export function takeIssuerNext(): string | null {
  try {
    const kept = sessionStorage.getItem(STORAGE_KEYS.issuerNext);
    sessionStorage.removeItem(STORAGE_KEYS.issuerNext);
    return kept === null ? null : safeNext(kept);
  } catch {
    return null;
  }
}

/**
 * Point a page that has just loaded at where the person was going, before
 * anything reads the address: from the front page to that page, and on a
 * sign-in that did not finish into its `next`, so another try still ends
 * there.
 */
export function returnFromIssuer(): void {
  const next = takeIssuerNext();
  if (next === null || next === LANDING) return;
  const route = parseHash(location.hash);
  if (route.path.length === 0) {
    history.replaceState(history.state, "", next);
  } else if (route.path[0] === "login" && route.query.has("issuer_error")) {
    const query = new URLSearchParams(route.query);
    query.set("next", next);
    history.replaceState(history.state, "", buildHash(route.path, query));
  }
}
