/**
 * Where a browser goes on its way into a session, and what it does once it
 * has one.
 *
 * # `next` is an address on THIS page, or it is nothing
 *
 * Every sign-in screen takes `?next=`, the route the reader was on when the
 * engine said they were not signed in, and returns them there. That makes it
 * the one parameter an outsider can choose for somebody else — a link to
 * `#/login?next=…` sent in a message — and a sign-in that forwards wherever
 * `next` says is the ordinary way a sign-in page becomes somebody else's
 * redirect. So `next` is honoured only as a HASH ROUTE of this dashboard,
 * rebuilt through the router's own parser so what is followed is what the
 * router would have produced, and anything else falls back to the landing
 * screen: an absolute URL, a scheme, a protocol-relative `//host`, a
 * backslash a browser reads as a slash, a control character a browser strips
 * before it parses, and a route back into a sign-in screen, which would loop.
 *
 * # A sign-in ends in one of two places
 *
 * A session that may do everything goes to `next`, REPLACING the sign-in
 * screen's history entry — Back from the page the reader asked for must not
 * land them on a form for a session they already hold. The sign-in DIALS
 * NOTHING: `next` is a screen in the frame, which reads the new session and
 * dials for it only if it may read the company (`app/Shell.tsx`) — a sign-in
 * that dialled on its own was a refused handshake, a refused probe and a
 * refused snapshot for every person invited with no grants. A session that
 * may only enrol a second factor goes to the enrolment screen instead,
 * carrying `next` along.
 *
 * Either way the sign-in's answer REPLACES the session need a transport
 * recorded (`protocol/signin.ts`): it is the newest fact about this browser,
 * and every sign-in starts from a recorded `sign_in`, which left in place
 * sends the enrolment straight back to the sign-in form.
 *
 * # And a sign-out leaves nothing behind
 *
 * Signing out, here or everywhere, ends in a RELOAD at the sign-in — see
 * [page] — because the tab is about to be somebody else's. And the BROWSER is
 * too: the recents and stars kept per reader in its `localStorage` outlive
 * any tab, so a sign-out deletes every reader's, and a sign-in every one but
 * the signing-in person's own (`lib/recents.ts` says why). A sign-out also gives
 * up the notifications this browser gets (`lib/push.ts`).
 *
 * # Nor does a session that ended some other way
 *
 * A session also ends with nobody signing out — an idle deadline, a
 * revocation, a sign-out in another tab — and the tab is then ROUTED to the
 * sign-in rather than reloaded, with everything it held still in it. So a
 * sign-in by somebody other than the person this tab was read by
 * (`lib/reader.ts`) hands the tab over exactly as a sign-out does, and only
 * the same person coming back carries on where they were.
 *
 * # Nor does a browser somebody else signed in to
 *
 * A sign-in in another tab moves the cookie this tab shares, and the close of
 * the session this tab was opened with is best effort. Every request the tab
 * makes names its reader, the engine refuses one made for anybody but the
 * cookie's principal (`reader_changed`), and the transport says so
 * ([sessionMoved]) — which reads who the session is and hands the tab to them
 * as their sign-in here would.
 */

import { useCallback } from "react";
import { buildHash, parseHash, useNavigator } from "~/app/router.tsx";
import { framelessOf } from "~/app/nav.ts";
import { forgetPush, restatePush } from "~/lib/push.ts";
import { adoptReader, currentReader, noteReader } from "~/lib/reader.ts";
import { forgetOtherReaders as forgetOtherRecents } from "~/lib/recents.ts";
import { forgetOtherReaders as forgetOtherStars } from "~/lib/starred.ts";
import {
  auth,
  sessionNeedsEnrolment,
  sessionRestored,
  type SessionAnswer,
  type SessionStatus,
} from "~/protocol/index.ts";

/** Where a sign-in lands when `next` names nowhere it may go. */
export const LANDING = "#/";

/**
 * The longest `next` honoured. An address in this product is a path of a few
 * segments and a handful of filters; four kilobytes is far past any of them
 * and short of anything a browser would truncate.
 */
const MAX_NEXT = 4096;

/**
 * The same-origin hash route `raw` names, rebuilt canonically, or
 * [LANDING] for anything else. See the note above for what is refused.
 */
export function safeNext(raw: string | null | undefined): string {
  if (!raw || raw.length > MAX_NEXT) return LANDING;
  // A HASH ROUTE AND NOTHING ELSE: `#/` then a path. `#//host` is refused as
  // well, not because a hash can leave the page but because it is the shape
  // of the protocol-relative address it most resembles, and nothing in this
  // product writes one.
  if (!raw.startsWith("#/") || raw.startsWith("#//")) return LANDING;
  // A BACKSLASH OR A CONTROL CHARACTER, tab and newline included: the two
  // things a browser rewrites before it parses an address, which is how a
  // value that reads as a path to one parser becomes a host to another.
  if (/[\\\u0000-\u001f\u007f]/.test(raw)) return LANDING;
  const route = parseHash(raw);
  // NEVER BACK INTO A SIGN-IN SCREEN, which would answer a completed sign-in
  // with another one.
  if (framelessOf(route.path) !== null) return LANDING;
  return buildHash(route.path, route.query);
}

/**
 * The address of the sign-in screen for a reader who was at `from`.
 *
 * A reader already on a sign-in screen carries THAT screen's own `next`
 * rather than the screen itself, so an enrolment interrupted by a lost session
 * still ends where it was going.
 */
export function signInHash(from: string): string {
  const route = parseHash(from);
  const next = framelessOf(route.path) !== null ? route.query.get("next") : route.hash;
  return buildHash(["login"], { next: safeNext(next) });
}

/**
 * Send the reader to sign in, from wherever they are — a control that offers
 * "sign in as somebody else" on a refusal, drawn by components that do not
 * know which screen holds them.
 *
 * A MOVE LIKE A LINK: it goes through the browser's own hash change, so a
 * surface holding unsaved work is asked first, exactly as a link would ask
 * it.
 */
export function goSignIn(): void {
  location.hash = signInHash(location.hash);
}

/**
 * The one move that leaves NOTHING of a session in the tab.
 *
 * A RELOAD, not a navigation. A sign-out on a shared machine is a person
 * handing the tab to somebody else, and a route change would leave the whole
 * company as the last person saw it in memory — the store, every answer a
 * screen cached, the socket's last snapshot — for whoever sits down next. A
 * reload is the only thing that drops all of it at once and cannot miss a
 * cache added later. An object rather than a bare function, so a suite can
 * stand in for a reload jsdom cannot perform.
 */
export const page = {
  reloadInto(hash: string): void {
    history.replaceState(null, "", hash);
    location.reload();
  },
};

/**
 * Sign this browser out, and start again at the sign-in with nothing held.
 *
 * ONLY ON AN ANSWER. The engine clears the cookie whatever its own write did,
 * so any answer means this browser holds no session; a request it never
 * answered — or refused before it ran, as a cross-site post — cleared
 * nothing, and reloading would put the person straight back where they were
 * while telling them they had left. That throws, for the caller to say so.
 *
 * A SESSION THE ENGINE COULD NOT SAY IS OVER outlives this browser's cookie, so
 * the sign-in says it ([STILL_OPEN]): the reload leaves nowhere else to.
 */
export async function signOut(socket: Dialler): Promise<void> {
  await leaving(socket, async () =>
    (await auth.logout()) === "ended" ? "#/login" : buildHash(["login"], { after: STILL_OPEN }),
  );
}

/** The sign-in's `after` for a sign-out that left the session running, or may have. */
export const STILL_OPEN = "still-open";

/** What a sign-out needs of the live socket — see `LiveSocket.hold`. */
export interface Dialler {
  hold(): void;
  release(): void;
}

/**
 * Sign out by `gesture`, with the socket held so the close the engine sends
 * this session's socket dials nothing on the way out; a sign-out nothing
 * answered stays, and the socket is released. The gesture answers the sign-in
 * address the tab starts again at.
 */
async function leaving(socket: Dialler, gesture: () => Promise<string>): Promise<void> {
  socket.hold();
  let into: string;
  try {
    into = await gesture();
  } catch (err) {
    socket.release();
    throw err;
  }
  await forgetPush();
  leave(into);
}

/**
 * The tab, handed on with nothing of its last reader in it.
 *
 * THE TAB'S OWN STORAGE GOES FIRST, because a reload keeps it: `sessionStorage`
 * belongs to the tab rather than the page, and what it holds is what this tab
 * was in the middle of for the person leaving — the organization builder's
 * kept draft above all, a log of changes to the company that whoever signs in
 * here next would otherwise be offered as their own. A change of stored token
 * used to forget that draft; a sign-out is the same hand-over.
 */
function leave(into: string): void {
  forgetTab();
  forgetLists(null);
  page.reloadInto(into);
}

/**
 * Delete every reader's recents and stars but `keep`'s — everybody's, where
 * `keep` is null. A sign-out keeps nobody's; a sign-in keeps the person's who
 * signed in, since the browser's session is now theirs alone.
 */
function forgetLists(keep: string | null): void {
  forgetOtherRecents(keep);
  forgetOtherStars(keep);
}

/** Empty the tab's own storage — its reader record with everything else. */
function forgetTab(): void {
  try {
    sessionStorage.clear();
  } catch {
    // A browser that refuses storage holds nothing in it to leave behind.
  }
}

/**
 * The tab, handed to somebody who is not the person it was read by.
 *
 * WHAT A SIGN-OUT DOES, for the case no sign-out covered: a session that
 * ended without one — an idle deadline, a revocation, a sign-out in another
 * tab — routes the tab to the sign-in with everything its last reader saw
 * still in it, and whoever signed in next was served it: the store's company
 * state, a snapshot their own grants would refuse them, and the builder's
 * kept draft as their own. The same reload drops all of it and cannot miss a
 * cache added later; the new reader is recorded between the emptying and the
 * reload, so the tab that comes back knows who it is read by.
 */
function handOver(person: string, hash: string): void {
  forgetTab();
  noteReader(person);
  page.reloadInto(hash);
}

/**
 * The session this browser holds, TAKEN BY THIS TAB — the check every read of
 * it that carries the tab on makes: the frame's (`lib/frameSession.ts`) and the
 * live socket's after a `4401` (`protocol/socket.ts`, handed this by
 * `main.tsx`).
 *
 * A tab nobody has recorded ADOPTS it (`adoptReader`), and the person it was
 * read by carries on. Anybody else is HANDED THE TAB (`handOver`), reloaded
 * where it was with nothing of its last reader kept: their sign-in in another
 * tab moved the cookie this one shares, and ended the session this tab was
 * opened with — so the socket's re-dial reached the company as them, and the
 * frame served them the last reader's tab: the builder's kept draft as their
 * own, and their stars written under the last reader's key. It answers false
 * then, because a reload is under way, and nothing should dial or draw for
 * them in a tab that still holds somebody else's.
 *
 * A session taken is also one this browser's notifications are stated under
 * (`lib/push.ts`): every way a tab comes by a new one passes here.
 */
export function takeSession(
  session: Pick<SessionAnswer, "person" | "lineage" | "opened_by_issuer">,
): boolean {
  const { person } = session;
  byIssuer = session.opened_by_issuer;
  const reader = currentReader();
  if (person === "" || reader === null || reader === person) {
    adoptReader(person);
    restatePush(session);
    return true;
  }
  handOver(person, safeNext(location.hash));
  return false;
}

let byIssuer = false;

/**
 * Whether single sign-on opened the session this tab last took, which is
 * confirmed with a code and never a password: what the step-up draws until its
 * own read of the session answers, so its fields don't change under somebody.
 */
export function openedByIssuer(): boolean {
  return byIssuer;
}

/** The read [sessionMoved] is waiting on, joined by every refusal that lands meanwhile. */
let moving: Promise<void> | null = null;

/**
 * The engine refused a request this tab made for its reader: the browser's
 * session is somebody else's (`protocol/signin.ts`'s `readerMoved`, which
 * `main.tsx` installs this behind).
 *
 * READ WHO, ONCE, AND TAKE IT ([takeSession]): the session read names no
 * reader (`auth.session`), so it is answered for whoever holds the cookie,
 * and a tab read by anybody else is handed to them — emptied and reloaded
 * where it was. However many requests were refused together, that is one
 * read and one hand-over. A read that fails hands nothing over: the engine's
 * `401` is noted where every refusal is (`rest.ts`) and sends the reader to
 * sign in, and anything else leaves the tab as it was, refused again by its
 * next request.
 */
export function sessionMoved(): Promise<void> {
  moving ??= auth
    .session()
    .then(
      (session) => void takeSession(session),
      () => undefined,
    )
    .finally(() => {
      moving = null;
    });
  return moving;
}

/**
 * End every session this person holds, on every device, and this one with
 * them.
 *
 * A REVOCATION NOBODY CAN CONFIRM is a `503` carrying its operation id, and
 * it throws rather than reloading: saying "signed out everywhere" about a
 * laptop left open somewhere, when nothing can say it was, is the one claim
 * this gesture exists to make true.
 */
export async function signOutEverywhere(socket: Dialler): Promise<void> {
  await leaving(socket, async () => {
    await auth.logoutEverywhere();
    return "#/login";
  });
}

/**
 * What a sign-in answered, as far as where the browser goes next depends on
 * it: what the session may do, and WHO it is — `person` is the principal's id
 * every sign-in answers, absent only where a screen was handed no answer.
 */
export interface SignedInAs {
  status: SessionStatus;
  person?: string;
}

/**
 * What a screen calls once the browser holds a session — with what the engine
 * answered for it, and the `next` the screen was given.
 *
 * A SIGN-IN AS SOMEBODY OTHER THAN THIS TAB'S READER HANDS THE TAB OVER
 * (`handOver`) and reloads into where the sign-in was going. The same person
 * signing in again — their session lapsed while they were away — keeps the
 * tab, and with it the draft the builder kept for when they came back.
 */
export function useSignedIn(): (answer: SignedInAs, next: string | null) => void {
  const nav = useNavigator();
  return useCallback(
    ({ status, person = "" }, next) => {
      const target = safeNext(next);
      const enrol = status === "second_factor_enrolment_required";
      // THE BROWSER IS NOW THIS PERSON'S, so no other reader's lists stay in
      // it — whoever they were left without signing out. An answer that
      // named nobody says nothing about whose it is, and deletes nothing.
      if (person !== "") forgetLists(person);
      const reader = currentReader();
      if (person !== "" && reader !== null && reader !== person) {
        handOver(person, enrol ? buildHash(["enrol"], { next: target }) : target);
        return;
      }
      noteReader(person);
      if (enrol) {
        // THE NEED FIRST, for the same reason as below: the `sign_in` a
        // transport recorded while nobody was signed in would otherwise send
        // the enrolment screen straight back to the sign-in form.
        sessionNeedsEnrolment();
        nav.replace(["enrol"], { next: target });
        return;
      }
      // THE NEED CLEARS FIRST, so the screen `next` names does not mount
      // under a need it would be routed away for.
      sessionRestored();
      const route = parseHash(target);
      nav.replace(route.path, route.query);
    },
    [nav],
  );
}
