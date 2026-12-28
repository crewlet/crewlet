/**
 * The hash router.
 *
 * Hash routing, deliberately: the shell is served from a Go binary at `/` and
 * `/dashboard`, behind whatever path a reverse proxy chose, and a path router
 * would need a rewrite rule on every one of those deployments. It also keeps
 * every link anyone has already bookmarked working across a proxy path change.
 *
 * The interesting part is not parsing, it is WHAT LEAVES A HISTORY ENTRY. The
 * Back button reads the session stack, not the URL, and three rules cover
 * every move this product makes:
 *
 *   | Move                                   | Stack    | Why
 *   |----------------------------------------|----------|-------------------
 *   | a SECTION — a lens, a tab              | pushes   | the reader calls
 *   |                                        |          | these screens; Back
 *   |                                        |          | after three should
 *   |                                        |          | walk out through them
 *   | a FILTER — chips, sort, a search box   | replaces | four ticked chips are
 *   |                                        |          | ONE screen; Back
 *   |                                        |          | means "off this
 *   |                                        |          | list", not "untick
 *   |                                        |          | one"
 *
 * Both shipped wrong once and neither is visible in a URL: Back from a
 * screen's fourth lens left the screen entirely, and Back to a list the reader
 * had scrolled halfway down landed at the top.
 *
 * A MOVE TO ANOTHER ENTRY CAN BE HELD. A surface holding work that exists
 * nowhere else — the org builder's draft, a node editor's typed form —
 * registers a guard, and every push, link, Back and Forward is put to it
 * before it is made. A replace is never held: it stays on the entry, so there
 * is nothing to lose. Back cannot be PREVENTED, only undone, so each entry
 * carries its PLACE in the session beside its scroll key, and the distance
 * between where the reader landed and where the router stood is exactly the
 * number of entries a held traversal is walked back by.
 *
 * THERE IS NO REDIRECT TABLE. There was one, for the routes an earlier shape
 * of this dashboard had — and it was always a liability: a redirect whose old
 * path is now a live route sends every reader of that route somewhere else,
 * for ever, with the address bar agreeing with them. No `v*` tag has ever
 * shipped a route from this tree, so there is nobody holding an old link and
 * nothing for a redirect to rescue. `NotFound` names the screen and offers the
 * palette, which is the honest answer to an address that does not exist. The
 * org pages Structure took over are the one exception, and they are routes
 * rather than a table: `routes.ts` resolves each to `structure-moved`, whose
 * screen replaces the address with the Structure tab that holds it now.
 *
 * SCROLL IS A PROPERTY OF A HISTORY ENTRY, NOT OF A URL. The same screen
 * reached twice is two places the reader has been, and keying a position by
 * URL collapses them onto one. Each navigation stamps a key into
 * `history.state` and files the outgoing position under it; an entry with NO
 * key is exactly the test for "somewhere new", which is the only case that
 * starts at the top.
 */

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";

import { holdScroll, screenScroller } from "~/lib/scroller.ts";
import { fragmentSegment } from "~/lib/segment.ts";

export interface Route {
  /** Path segments, already decoded. `#/seats/pm` → `["seats", "pm"]`. */
  path: string[];
  /** The query string, parsed. */
  query: URLSearchParams;
  /** The whole hash, for keys and comparisons. */
  hash: string;
}

const RouteContext = createContext<Route | null>(null);

export function useRoute(): Route {
  const route = useContext(RouteContext);
  if (!route) throw new Error("useRoute outside a Router");
  return route;
}

/**
 * Whether a path is the page the reader is already on.
 *
 * For the links a component draws WITHOUT knowing where it is rendered. A
 * phase card carries "event →" to its own event, which is a way out on the
 * turn and on the seat — and on that event's own page it is a link back to
 * itself: the reader clicks, the URL does not change, nothing moves, and the
 * only thing they learn is that the control was a lie.
 *
 * Compared on the parsed path rather than on the hash string, so a query the
 * reader happens to have on the URL — a filter, a tab — does not make the
 * same page look like a different one.
 */
export function useIsCurrent(path: readonly string[]): boolean {
  // NOT useRoute: that one throws outside a Router, deliberately, because a
  // screen reached without one is a wiring bug. This is a leaf component's
  // question, asked by cards that render perfectly well on their own — and
  // outside a router the honest answer is "no", there is no page to be on.
  // Throwing here would make a router the price of drawing a phase card.
  const route = useContext(RouteContext);
  return route ? samePath(route.path, path) : false;
}

/**
 * Whether an address is the page the reader is on now: its path, with every
 * key of its query as given. A key the page holds beside them (a filter, a
 * tab) does not make it another page.
 */
export function useIsShowing(
  path: readonly string[],
  query: Readonly<Record<string, string>>,
): boolean {
  const route = useContext(RouteContext);
  return route
    ? samePath(route.path, path) &&
        Object.entries(query).every(([key, value]) => route.query.get(key) === value)
    : false;
}

/**
 * The open state of a frame popover (Preferences, the engine panel): open only on
 * the route it was opened on, so going Back or to another screen closes it, as
 * the palette and the drawer already close. Outside a Router it never resets.
 */
export function useOpenHere(): [boolean, (open: boolean) => void] {
  const hash = useContext(RouteContext)?.hash ?? "";
  const [openedAt, setOpenedAt] = useState<string | null>(null);
  const setOpen = useCallback((open: boolean) => setOpenedAt(open ? hash : null), [hash]);
  return [openedAt === hash, setOpen];
}

/**
 * Whether two parsed paths name the same page.
 *
 * Split out of the hook so the RULE is testable beside the router's other
 * rules, which run with no DOM at all. Compared segment by segment rather than
 * by joining: a join makes `["events", "a/b"]` and `["events", "a", "b"]`
 * the same string, and an id is not a path.
 */
export function samePath(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((seg, i) => seg === b[i]);
}

export function parseHash(raw: string): Route {
  const hash = raw.replace(/^#/, "") || "/";
  const qIdx = hash.indexOf("?");
  const pathPart = qIdx < 0 ? hash : hash.slice(0, qIdx);
  const queryPart = qIdx < 0 ? "" : hash.slice(qIdx + 1);
  const path = pathPart
    .split("/")
    .filter(Boolean)
    .map((s) => {
      try {
        return decodeURIComponent(s);
      } catch {
        // A hand-edited URL with a stray `%` should land on a screen that says
        // so, not throw during routing and leave a blank page.
        return s;
      }
    });
  return { path, query: new URLSearchParams(queryPart), hash: `#${hash}` };
}

export function buildHash(
  path: readonly string[],
  query?: URLSearchParams | Record<string, string>,
): string {
  const p = path.map(fragmentSegment).join("/");
  const q =
    query instanceof URLSearchParams
      ? query
      : new URLSearchParams(Object.entries(query ?? {}).filter(([, v]) => v !== ""));
  const qs = q.toString();
  return `#/${p}${qs ? `?${qs}` : ""}`;
}

// ---------------------------------------------------------------------------
// Scroll memory
// ---------------------------------------------------------------------------

const positions = new Map<string, number>();
let keySeq = 0;

/** The key of the entry on screen, for a link that leaves it to file its scroll under. */
let shownKey: string | null = null;

function stateKey(): string | null {
  const st = history.state as { crewletKey?: string } | null;
  return st?.crewletKey ?? null;
}

/**
 * Files where the entry on screen is scrolled to, under its key and IN ITS
 * HISTORY STATE, which a reload keeps: a reader who reloads a list they had
 * scrolled halfway down is still halfway down it, and so is a Back to it from
 * a page the reload was made on.
 */
function fileScroll(key: string | null, el: HTMLElement | null): void {
  if (!key || !el) return;
  positions.set(key, el.scrollTop);
  history.replaceState({ ...(history.state as object), crewletScroll: el.scrollTop }, "");
}

/** Where the entry on screen was scrolled to when it was left, or undefined. */
function filedScroll(key: string): number | undefined {
  const kept = (history.state as { crewletScroll?: unknown } | null)?.crewletScroll;
  return positions.get(key) ?? (typeof kept === "number" ? kept : undefined);
}

/**
 * Where an address says its screen is scrolled to (`at`), for an entry the
 * reader has not been on: a link back to a place they left (a seat page's
 * crumb) opens it where they were, as a Back would.
 */
function addressedScroll(hash: string): number | undefined {
  const at = Number(parseHash(hash).query.get("at"));
  return Number.isFinite(at) && at > 0 ? at : undefined;
}

function stampKey(): string {
  const key = `k${++keySeq}`;
  history.replaceState({ ...(history.state as object), crewletKey: key }, "");
  return key;
}

// ---------------------------------------------------------------------------
// Where the reader stands in the session
// ---------------------------------------------------------------------------

/** An entry's place among the session's entries, as the router stamped it; `null` for none. */
function entryIndex(): number | null {
  const index = (history.state as { crewletIndex?: unknown } | null)?.crewletIndex;
  return typeof index === "number" ? index : null;
}

/**
 * The entry the router is on. Module state beside the scroll positions,
 * because both describe the one session history a page has, whichever
 * Router is mounted.
 */
let settled = { hash: "", index: 0 };

/**
 * A held Back or Forward being undone: the entry the page was last seen on, the
 * step that undoes the move from there, and the move itself once the reader has
 * agreed to it. `null` while none is.
 */
let undo: { at: number; step: number; agreed?: () => void } | null = null;

/** Whether the reader agreed to a held Back or Forward, which the next move makes. */
let bypassing = false;

/** Adopts the entry the page loaded on, stamping its place if the router never has. */
function adoptEntry(): void {
  let index = entryIndex();
  if (index === null) {
    index = 0;
    history.replaceState({ ...(history.state as object), crewletIndex: index }, "");
  }
  settled = { hash: location.hash, index };
  undo = null;
  bypassing = false;
}

// ---------------------------------------------------------------------------
// Navigation
// ---------------------------------------------------------------------------

function go(hash: string, replace: boolean, agreed = false, over = false): void {
  // A PUSH IS A MOVE TO ANOTHER ENTRY, which a surface holding work may hold
  // until the reader agrees. A replace stays on the entry, and is never held.
  if (!replace && !agreed && held(parseHash(hash), () => go(hash, false, true, over))) return;
  if (!replace) hash = withOrigin(location.hash, hash);

  // File the outgoing position under the entry we are leaving, before the
  // entry changes.
  const from = stateKey();
  const el = screenScroller();
  fileScroll(from, el);

  // THE PLACE IS THE ENTRY'S OWN. A screen can navigate in its first effect,
  // which React runs before this router's own (`adoptEntry`), and after a
  // reload the entry stands wherever the session had got to while `settled`
  // still says 0: a replace would stamp the wrong place on it, and every Back
  // after it would be undone in the wrong direction.
  const here = entryIndex() ?? settled.index;
  const index = replace ? here : here + 1;
  if (replace) history.replaceState({ crewletKey: from, crewletIndex: index }, "", hash);
  else if (over && el) {
    // A PANEL OVER THE SCREEN is a new entry the screen stands still under:
    // it starts where the entry it was opened from is, so Back takes the
    // panel off and the list under it never moved.
    const key = `k${++keySeq}`;
    positions.set(key, el.scrollTop);
    history.pushState(
      { crewletKey: key, crewletIndex: index, crewletScroll: el.scrollTop },
      "",
      hash,
    );
  } else history.pushState({ crewletIndex: index }, "", hash);
  settled = { hash: location.hash, index };
  // `pushState` does not fire `hashchange`, so the router is told directly.
  window.dispatchEvent(new Event("crewlet:route"));
}

/**
 * Reads a move the BROWSER made (Back, Forward, a link, a URL typed into the
 * address bar) and answers whether the router follows it.
 *
 * A browser fires two events for one such move (`popstate`, then
 * `hashchange`), and one more pair when a held move is undone; the second of
 * a pair, and the pair of the undo, find the router already where the entry
 * is and change nothing. An entry the browser made itself (a link, a typed
 * URL) carries no place yet: it is the one after the entry the reader was
 * on, and is stamped so.
 */
function traversed(): boolean {
  let hash = location.hash;
  const stamped = entryIndex();
  if (stamped === settled.index && (undo || hash === settled.hash)) {
    const agreed = undo?.agreed;
    undo = null;
    agreed?.();
    return false;
  }
  const index = stamped ?? settled.index + 1;
  if (undo) {
    // A SECOND MOVE CAN COME BEFORE THE UNDO (Back pressed twice), which then
    // lands as far from the entry as that move went: it is made again from there.
    const landed = index === undo.at + undo.step;
    undo.at = index;
    if (landed) {
      undo.step = settled.index - index;
      history.go(undo.step);
    }
    return false;
  }
  if (stamped === null) {
    // THE PLACE A LINK LEFT is filed as a push files it, for a Back to it.
    const el = screenScroller();
    if (shownKey && el) positions.set(shownKey, el.scrollTop);
    // A LINK FOLLOWED FROM A PLACE that names itself the origin of where it
    // leads carries that place, exactly as a push does ([withOrigin]).
    const stampedHash = withOrigin(settled.hash, hash);
    history.replaceState(
      { ...(history.state as object), crewletIndex: index },
      "",
      stampedHash === hash ? undefined : stampedHash,
    );
  }
  const delta = index - settled.index;
  if (delta !== 0 && !bypassing) {
    const move = () => {
      bypassing = true;
      history.go(delta);
    };
    // MADE ONLY ONCE THE HELD MOVE IS UNDONE. The question is on the page before
    // that, and so may its answer be; a move made then can be counted from the
    // entry the page is about to leave, and end on another page or on none.
    const leave = () => {
      if (undo) undo.agreed = move;
      else move();
    };
    undo = { at: index, step: -delta };
    if (held(parseHash(hash), leave)) {
      history.go(-delta);
      return false;
    }
    undo = null;
  }
  bypassing = false;
  hash = location.hash;
  settled = { hash, index };
  return true;
}

// ---------------------------------------------------------------------------
// Where a page was opened from
// ---------------------------------------------------------------------------

/**
 * The places mounted now that name themselves the origin of a move from them
 * to a page `accepts` names: see [useTrailOrigin].
 */
const origins: { readonly accepts: (to: Route) => boolean }[] = [];

/**
 * `to`, carrying where it was opened from (`from`, the address of the place
 * left, without its `#`) when that place names itself the origin of such a
 * move. A move within one page (another of its tabs) is no move from a place,
 * and an address that already says where it was opened from keeps it.
 */
function withOrigin(fromHash: string, toHash: string): string {
  const to = parseHash(toHash);
  if (to.query.has("from") || origins.length === 0) return toHash;
  const from = parseHash(fromHash);
  if (samePath(from.path, to.path) || !origins.some((o) => o.accepts(to))) return toHash;
  const query = new URLSearchParams(to.query);
  query.set("from", from.hash.replace(/^#/, ""));
  return buildHash(to.path, query);
}

/**
 * Names the screen drawing this the ORIGIN of a move from it to a page
 * `accepts` names: such a page is opened carrying this screen's whole
 * address (`from`), whichever way it was opened (a link, a press, a panel's
 * button), so its trail names where the reader came from and its crumbs go
 * back to exactly that place.
 */
export function useTrailOrigin(accepts: (to: Route) => boolean): void {
  const latest = useRef(accepts);
  latest.current = accepts;
  useLayoutEffect(() => {
    const entry = { accepts: (to: Route) => latest.current(to) };
    origins.push(entry);
    return () => {
      origins.splice(origins.indexOf(entry), 1);
    };
  }, []);
}

/** The place an address was opened from (its `from`), as a route, or null. */
export function originOf(route: Pick<Route, "query">): Route | null {
  const from = route.query.get("from");
  return from ? parseHash(from) : null;
}

// ---------------------------------------------------------------------------
// Leave guards
// ---------------------------------------------------------------------------

/**
 * Asked before the reader moves to another entry, with the route the move
 * goes to. Answering true holds the move: the guard asks the reader, and
 * calls `leave` to make the move once they agree to lose what it holds.
 * Answering false lets the move go.
 */
export type LeaveGuard = (to: Route, leave: () => void) => boolean;

/**
 * The guards that hold moves, in the order they began to hold. The one that
 * began last is asked first: it is the surface the reader opened last (an
 * editor over the builder that holds a draft), so its question is the one on
 * top.
 */
const guards: { readonly ask: LeaveGuard }[] = [];

/** Whatever a reload or a closed tab would lose, for the browser's own prompt. */
const unloadHolders = new Set<object>();

/**
 * Holds the browser's prompt for a reload or a closed tab until the result is
 * called.
 *
 * LISTENING ONLY WHILE SOMETHING HOLDS. A page with a `beforeunload` listener
 * is kept out of the browser's back-forward cache by some browsers, so every
 * screen of the dashboard would be loaded from scratch on a Back from another
 * site. The listener is added by the first holder and removed with the last.
 */
function holdUnload(holder: object): () => void {
  if (unloadHolders.size === 0) window.addEventListener("beforeunload", onBeforeUnload);
  unloadHolders.add(holder);
  return () => {
    unloadHolders.delete(holder);
    if (unloadHolders.size === 0) window.removeEventListener("beforeunload", onBeforeUnload);
  };
}

/**
 * Whether a guard holds a move to `to`, asking from the last guard down.
 * EVERY GUARD IS ASKED BEFORE THE MOVE IS MADE: the `leave` a guard is handed
 * asks the guards below it, and only the last agreement makes the move, so an
 * editor agreeing to lose its form never also loses the builder's work unasked.
 * The guards are the ones holding when the move was asked for, because
 * agreeing can close a surface and take its guard off the list.
 */
function held(to: Route, move: () => void): boolean {
  const asking = [...guards];
  const from = (i: number): boolean => {
    for (let at = i; at >= 0; at--) {
      if (asking[at]!.ask(to, () => from(at - 1) || move())) return true;
    }
    return false;
  };
  return from(asking.length - 1);
}

function onBeforeUnload(e: BeforeUnloadEvent): void {
  // The browser shows its own sentence; the page only says that it holds
  // something. Both halves, because browsers honour one or the other.
  e.preventDefault();
  e.returnValue = "";
}

/**
 * Holds every move to another entry while `guard` is set, and a reload or a
 * closed tab asks first: for work that exists nowhere else, such as an
 * editor's typed changes. `null` holds nothing.
 *
 * HELD AND RELEASED WITH THE COMMIT THAT DRAWS IT, as a layout effect: a
 * passive one ran after the browser had painted, so for that moment a screen
 * already saying "Saved" still asked before the tab closed, and one showing
 * unsaved writing did not yet.
 */
export function useLeaveGuard(guard: LeaveGuard | null): void {
  const latest = useRef(guard);
  latest.current = guard;
  const holding = guard !== null;
  useLayoutEffect(() => {
    if (!holding) return;
    const entry = { ask: (to: Route, leave: () => void) => latest.current?.(to, leave) ?? false };
    guards.push(entry);
    const release = holdUnload(entry);
    return () => {
      guards.splice(guards.indexOf(entry), 1);
      release();
    };
  }, [holding]);
}

/**
 * A reload or a closed tab asks first while `holding`: for work that
 * survives a move within the page (it is kept elsewhere, such as the org
 * builder's draft in session storage) but not the tab going away.
 */
export function useUnloadGuard(holding: boolean): void {
  // With the commit that draws it, for [useLeaveGuard]'s reason.
  useLayoutEffect(() => (holding ? holdUnload({}) : undefined), [holding]);
}

export interface Navigator {
  /** A new screen. Pushes. */
  to: (path: readonly string[], query?: URLSearchParams | Record<string, string>) => void;
  /** A lens or a tab within this screen. Pushes — the reader called it. */
  section: (key: string, value: string) => void;
  /**
   * A panel laid over this screen (a peek). Pushes, so Back takes it off, and
   * the screen under it keeps its scroll rather than starting at the top as a
   * new screen does: a seat panel opened from row 25 leaves row 25 in view.
   */
  overlay: (key: string, value: string) => void;
  /** A chip, a sort, a search box. Replaces — it is the same screen. */
  filter: (patch: Record<string, string | null>) => void;
  /**
   * A question the reader submitted — a search's phrase, with the filters
   * typed beside it, sent by its button. Pushes, so Back walks a reader's
   * searches rather than their keystrokes; a submission that changes nothing
   * the address says pushes no entry, so a second press is not a step Back
   * has to undo.
   */
  submit: (patch: Record<string, string | null>) => void;
  /** The same place said differently — a canonical form, a resolved default.
   *  Replaces, so Back does not land on the spelling the reader never chose. */
  replace: (path: readonly string[], query?: URLSearchParams | Record<string, string>) => void;
  /**
   * Where the reader already is on this screen, written into its address: a
   * scroll, a chart's zoom. No history entry and no new route, so nothing
   * redraws for it; the address is what a Back, a reload and a link back to
   * this place (a seat page's crumb) read it from.
   */
  note: (patch: Record<string, string | null>) => void;
  back: () => void;
}

const NavContext = createContext<Navigator | null>(null);

export function useNavigator(): Navigator {
  const nav = useContext(NavContext);
  if (!nav) throw new Error("useNavigator outside a Router");
  return nav;
}

/** `query` with `patch` laid over it: a null or empty value removes its key. */
function patched(query: URLSearchParams, patch: Record<string, string | null>): URLSearchParams {
  const out = new URLSearchParams(query);
  for (const [k, v] of Object.entries(patch)) {
    if (v == null || v === "") out.delete(k);
    else out.set(k, v);
  }
  return out;
}

/** An href for an anchor, so a link is a real link — middle-clickable. */
export function href(path: readonly string[], query?: Record<string, string>): string {
  return buildHash(path, query);
}

// ---------------------------------------------------------------------------

export function Router({ children }: { children: ReactNode }) {
  const [route, setRoute] = useState<Route>(() => parseHash(location.hash));
  /** The cancel of the scroll the entry on screen is still holding, if it is. */
  const hold = useRef<(() => void) | null>(null);

  useEffect(() => {
    adoptEntry();
    // The entry the browser is on, when this state is not already on it. The
    // comparison is what makes the catch-up below free: an event for a hash
    // this router already holds leaves the route object alone, so nothing
    // below it re-renders for a move that did not happen.
    const read = () =>
      setRoute((was) => {
        const next = parseHash(location.hash);
        return next.hash === was.hash ? was : next;
      });
    const follow = () => {
      if (traversed()) read();
    };
    window.addEventListener("hashchange", follow);
    window.addEventListener("popstate", follow);
    window.addEventListener("crewlet:route", read);
    // A SCREEN CAN MOVE IN ITS OWN FIRST EFFECT, and React runs a child's
    // effects before its parent's, so the listeners above did not exist when
    // it did. The org builder is the one that does it here: its selection
    // effect reconciles `?unit=`/`?seat=` against the node the chart has, and
    // a correction made on mount wrote the corrected query into the URL while
    // this state kept the one the reader arrived with — an address and a
    // screen disagreeing about which node is open, with nothing to say so.
    read();
    return () => {
      window.removeEventListener("hashchange", follow);
      window.removeEventListener("popstate", follow);
      window.removeEventListener("crewlet:route", read);
    };
  }, []);

  const nav = useMemo<Navigator>(
    () => ({
      to: (path, query) => go(buildHash(path, query), false),
      replace: (path, query) => go(buildHash(path, query), true),
      note: (patch) => {
        const current = parseHash(location.hash);
        const hash = buildHash(current.path, patched(current.query, patch));
        if (hash === location.hash) return;
        // THE ENTRY KEEPS ITS KEY AND PLACE, and the router stands on the new
        // spelling, so the browser's next event for it is no move.
        history.replaceState(history.state, "", hash);
        settled = { hash: location.hash, index: settled.index };
      },
      section: (key, value) => {
        const query = new URLSearchParams(parseHash(location.hash).query);
        if (value) query.set(key, value);
        else query.delete(key);
        go(buildHash(parseHash(location.hash).path, query), false);
      },
      overlay: (key, value) => {
        const current = parseHash(location.hash);
        go(buildHash(current.path, patched(current.query, { [key]: value })), false, false, true);
      },
      filter: (patch) => {
        const current = parseHash(location.hash);
        go(buildHash(current.path, patched(current.query, patch)), true);
      },
      submit: (patch) => {
        const current = parseHash(location.hash);
        const query = patched(current.query, patch);
        if (query.toString() === current.query.toString()) return;
        go(buildHash(current.path, query), false);
      },
      back: () => history.back(),
    }),
    [],
  );

  // Restore scroll for an entry we have seen; start at the top for one we have
  // not. A restored position is re-applied for a short window while the rows
  // arrive — a scroll is clamped to the height that exists, so one attempt
  // lands short — and abandoned the moment the reader touches the page.
  //
  // A REPLACE STAYS ON THE ENTRY THE READER IS LOOKING AT, so there is nothing
  // to restore: they are already where they are. Restoring there set the
  // position the replace had just filed straight back, for a dozen frames —
  // AFTER the screen's own effects had run in the same commit — so a screen
  // that scrolled something into view in answer to its own filter (a turn's
  // span detail opened under the waterfall on a phone) was scrolled back out
  // of view by the router, and the click seemed to do nothing.
  const shown = useRef<string | null>(null);
  useEffect(() => {
    const key = stateKey();
    const el = screenScroller();
    if (key !== null && key === shown.current) return;
    shown.current = key;
    shownKey = key;
    if (!el) return;
    // SOMEWHERE NEW starts at the top, or where its address says it is (`at`).
    let want: number | undefined;
    if (!key) {
      shown.current = shownKey = stampKey();
      want = addressedScroll(location.hash);
    } else {
      want = filedScroll(key) ?? addressedScroll(location.hash);
    }
    // SOMEWHERE NEW ends whatever the entry before it was still holding.
    hold.current?.();
    hold.current = null;
    if (want == null) {
      el.scrollTop = 0;
      return;
    }
    // HELD UNTIL THE PAGE HOLDS IT (`holdScroll`): a list whose rows arrive
    // late clamps a scroll to the height that exists.
    const target = want;
    hold.current = holdScroll(el, () => target);
  }, [route.hash]);

  useEffect(() => () => hold.current?.(), []);

  // A RELOAD LEAVES THE ENTRY TOO, and comes back to it where it was.
  useEffect(() => {
    const keep = () => fileScroll(stateKey(), screenScroller());
    window.addEventListener("pagehide", keep);
    return () => window.removeEventListener("pagehide", keep);
  }, []);

  return (
    <RouteContext.Provider value={route}>
      <NavContext.Provider value={nav}>{children}</NavContext.Provider>
    </RouteContext.Provider>
  );
}

/**
 * A parameter that lives in the URL and behaves like state.
 *
 * `kind` decides the history rule, which is the only judgement call in this
 * router: a lens or a tab is a screen the reader called, a chip is a narrowing
 * of the one they are on.
 */
export function useParam(
  key: string,
  fallback: string,
  kind: "section" | "filter" = "filter",
): [string, (value: string) => void] {
  const route = useRoute();
  const nav = useNavigator();
  const value = route.query.get(key) ?? fallback;
  const set = useCallback(
    (next: string) => {
      if (kind === "section") nav.section(key, next === fallback ? "" : next);
      else nav.filter({ [key]: next === fallback ? null : next });
    },
    [nav, key, fallback, kind],
  );
  return [value, set];
}

/**
 * A draft of a value the address holds — a search box's phrase before it is
 * submitted: edited freely, and seeded again whenever the address comes to
 * say something else, so a box never shows one phrase over the answer to
 * another.
 *
 * THE ADDRESS MOVES WITHOUT THE SCREEN REMOUNTING: Back across a pushed
 * search, or ⌘K's "See every match" pushing a new phrase onto the screen
 * already open. A draft seeded once, on mount, kept the old phrase there —
 * and the next press of the button sent it. Seeded during render rather than
 * in an effect, so the box is never drawn with the stale draft first.
 */
export function useDraft(value: string): [string, (next: string) => void] {
  const [draft, setDraft] = useState(value);
  const [from, setFrom] = useState(value);
  if (from !== value) {
    setFrom(value);
    setDraft(value);
  }
  return [draft, setDraft];
}
