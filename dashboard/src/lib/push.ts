/**
 * What this browser remembers of the notifications it gets, and the two moments
 * every page of the dashboard has to act on them: a session taken, and a sign-out.
 *
 * # What is remembered decides nothing
 *
 * The engine's record decides whether a browser is told anything, and the
 * browser's own subscription whether a message arrives. The MARKER kept here says,
 * without asking either, whether a page has anything to state, so taking a session
 * in a browser that gets no notifications costs neither a request nor the module
 * that speaks to its push service (`lib/pushDevice.ts`).
 *
 * # Stated again for every session
 *
 * A device stands on the session it was last stated under, and a step-up, a changed
 * password and an enrolment each close one session and open the next. So whatever
 * takes a session for the tab (`lib/session.ts`) states the browser under it, once.
 *
 * # Given up with the session
 *
 * A sign-out leaves nothing of a person in the browser: whoever signs in next has
 * asked for no notifications, and a lock screen still showing the last person's
 * would be theirs to read.
 */

import { useSyncExternalStore } from "react";
import { href } from "~/app/router.tsx";
import { PUSH_GROUPS } from "~/contract/push.ts";
import { SECTION_PARAM } from "./remedy.ts";
import { STORAGE_KEYS } from "./storage.ts";

/** The Account page's section for them, which a link names (`lib/arrival.ts`). */
export const NOTIFICATIONS_SECTION = "notifications";

/** Where they are turned on and off. */
export const notificationsHref = () =>
  href(["account"], { [SECTION_PARAM]: NOTIFICATIONS_SECTION });

/** One of the things a person may be told ([PUSH_GROUPS]). */
export type PushGroup = (typeof PUSH_GROUPS)[number];

export interface PushMarker {
  /** Whose notifications they are, by the principal's id. */
  person: string;
  /** The id the engine files this browser under. */
  device: string;
  groups: PushGroup[];
  /**
   * The engine tells this browser nothing since the session it stood on ended. It
   * is told again by itself after a sign-in the engine takes as a proof.
   */
  ended?: boolean;
}

/** Storage is untrusted: a marker only where every field is what it says. */
function valid(text: string | null): PushMarker | null {
  if (text === null) return null;
  try {
    const { person, device, groups, ended } = JSON.parse(text) as Record<string, unknown>;
    const told = Array.isArray(groups) ? PUSH_GROUPS.filter((g) => groups.includes(g)) : [];
    if (typeof person !== "string" || typeof device !== "string" || !told.length) return null;
    return { person, device, groups: told, ended: ended === true };
  } catch {
    return null;
  }
}

/** The last text read and what it says: one snapshot for as long as it stands. */
let held: { text: string | null; marker: PushMarker | null } = { text: null, marker: null };

export function pushMarker(): PushMarker | null {
  let text: string | null = null;
  try {
    text = localStorage.getItem(STORAGE_KEYS.push);
  } catch {
    // Blocked storage: nothing was ever turned on here.
  }
  if (text !== held.text) held = { text, marker: valid(text) };
  return held.marker;
}

const listeners = new Set<() => void>();

export function setPushMarker(marker: PushMarker | null): void {
  try {
    if (marker === null) localStorage.removeItem(STORAGE_KEYS.push);
    else localStorage.setItem(STORAGE_KEYS.push, JSON.stringify(marker));
  } catch {
    // Kept nowhere: the browser is stated by nobody, and the engine ends it.
  }
  for (const fn of listeners) fn();
}

/** Heard from this tab and, through the browser's own event, from every other. */
function onMarker(fn: () => void): () => void {
  listeners.add(fn);
  window.addEventListener("storage", fn);
  return () => {
    listeners.delete(fn);
    window.removeEventListener("storage", fn);
  };
}

export function usePushMarker(): PushMarker | null {
  return useSyncExternalStore(onMarker, pushMarker, () => null);
}

/** The module that speaks to this browser's push service, for a browser that has one. */
type Device = Pick<typeof import("./pushDevice.ts"), "restate" | "forget">;
const load = (): Promise<Device> => import("./pushDevice.ts");

/** The session this page last stated its browser under, and the one it is stating. */
let stated = "";
let stating = "";

/**
 * State this browser's notifications under a session the tab has taken: once for
 * each, and again at the tab's next read of it where that did not go through.
 */
export function restatePush(
  { person, lineage = "" }: { person: string; lineage?: string },
  device: () => Promise<Device> = load,
): void {
  if (!lineage || lineage === stated || lineage === stating || pushMarker() === null) return;
  stating = lineage;
  device()
    .then((d) => d.restate(person))
    .then(
      () => void (stated = lineage),
      () => {},
    )
    .finally(() => {
      if (stating === lineage) stating = "";
    });
}

/** How long a sign-out waits for the browser to give up its notifications. */
export const FORGET_WITHIN_MS = 2_000;

/**
 * Give up this browser's notifications on the way out of a session, which has
 * ended them at the engine already.
 */
export async function forgetPush(device: () => Promise<Device> = load): Promise<void> {
  if (pushMarker() === null) return;
  setPushMarker(null);
  await Promise.race([
    device()
      .then((d) => d.forget())
      .catch(() => {}),
    new Promise((resolve) => setTimeout(resolve, FORGET_WITHIN_MS)),
  ]);
}
