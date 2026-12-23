/**
 * This browser as one a person gets notifications in: its permission, its
 * subscription to its own push service, and what the engine is told of both.
 *
 * # The engine decides, and the page makes it true here
 *
 * A subscription is an address at the browser vendor's push service and the keys
 * a message is sealed for. The engine files it as a device, and answers every
 * statement of it with whether it is on. A browser it says is off gives its
 * subscription up, except one whose session ended: that is kept and stated again
 * for the next session, since a sign-in the engine takes as a proof turns it on
 * with nobody asked anything.
 *
 * # One act at a time
 *
 * A page restates its browser as it loads, which is when a person may be turning
 * it off. Acts run in the order they were asked, so none reads what another is
 * half way through changing.
 */

import { PUSH_WORKER_SCOPE, type PushStated, type PushStatement } from "~/contract/push.ts";
import { desktop } from "~/lib/desktop/desktop.ts";
import { pushMarker, setPushMarker, type PushGroup, type PushMarker } from "~/lib/push.ts";
import { workerAddress } from "~/lib/workerAddress.ts";
import { auth } from "~/protocol/index.ts";

/**
 * Whether this browser can get notifications, or the first thing in the way: the
 * desktop app's window has none; a page opened without https is given none; an
 * iPhone or iPad gives them to a page on its Home Screen alone; a browser may be
 * without them; and a person may have refused them here.
 */
export type PushSupport = "ready" | "app" | "insecure" | "home_screen" | "unsupported" | "blocked";

export function pushSupport(): PushSupport {
  if (desktop() !== null) return "app";
  if (!window.isSecureContext) return "insecure";
  const has = "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
  // `standalone` IS APPLE'S OWN, false in a tab, where Safari has no PushManager.
  if (!has)
    return "standalone" in navigator && !navigator.standalone ? "home_screen" : "unsupported";
  return Notification.permission === "denied" ? "blocked" : "ready";
}

/** The browser would not subscribe: it has no push service, or none it can reach. */
export class NoPushService extends Error {}

/**
 * How long a browser is given to start the worker and to subscribe. Chrome takes
 * three seconds the first time, and waits twenty to thirty before it tries again
 * where Google's service failed it.
 */
export const SUBSCRIBE_WITHIN_MS = 45_000;

let last: Promise<unknown> = Promise.resolve();

function inTurn<T>(act: () => Promise<T>): Promise<T> {
  const next = last.then(act);
  last = next.catch(() => {});
  return next;
}

function base64url(bytes: ArrayBuffer): string {
  const text = btoa(String.fromCharCode(...new Uint8Array(bytes)));
  return text.replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
}

/** Subscribe under the company's key, as a page with a worker running may. */
async function subscribe(serverKey: string): Promise<PushSubscription> {
  let late: ReturnType<typeof setTimeout> | undefined;
  const made = async () => {
    await navigator.serviceWorker.register(workerAddress(), { scope: PUSH_WORKER_SCOPE });
    const { pushManager } = await navigator.serviceWorker.ready;
    return pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: serverKey });
  };
  const timeUp = new Promise<never>((_resolve, reject) => {
    late = setTimeout(() => reject(new Error("no answer in time")), SUBSCRIBE_WITHIN_MS);
  });
  try {
    return await Promise.race([made(), timeUp]);
  } catch (err) {
    throw new NoPushService("this browser did not subscribe", { cause: err });
  } finally {
    clearTimeout(late);
  }
}

/** The subscription this browser holds, where it does. */
async function subscription(): Promise<PushSubscription | null> {
  const worker = await navigator.serviceWorker?.getRegistration(PUSH_WORKER_SCOPE);
  return (await worker?.pushManager.getSubscription()) ?? null;
}

function statementOf(
  held: PushSubscription,
  groups: readonly PushGroup[],
  turnedOn: boolean,
): PushStatement {
  const { p256dh = "", auth: secret = "" } = held.toJSON().keys ?? {};
  const key = held.options.applicationServerKey;
  return {
    endpoint: held.endpoint,
    p256dh,
    auth: secret,
    server_key: key ? base64url(key) : "",
    groups: [...groups],
    turned_on: turnedOn,
  };
}

/**
 * Tell the engine of this browser, subscribing where it holds no subscription.
 * One made under a key the company does not send under is made again, once.
 */
async function state(groups: readonly PushGroup[], turnedOn: boolean): Promise<PushStated> {
  let held = await subscription();
  for (let again = false; ; again = true) {
    held ??= await subscribe((await auth.pushDevices()).server_key ?? "");
    const answer = await auth.statePushDevice(statementOf(held, groups, turnedOn));
    if (answer.off !== "server_key" || again) return answer;
    await held.unsubscribe();
    held = null;
  }
}

/** Make true here what the engine answered of a browser that was on. */
async function follow(marker: PushMarker, answer: PushStated): Promise<void> {
  if (answer.on && answer.id) {
    setPushMarker({ person: marker.person, device: answer.id, groups: marker.groups });
    // THE ADDRESS IT HAD BEFORE is one nothing arrives at.
    if (marker.device !== answer.id) await auth.removePushDevice(marker.device);
    return;
  }
  if (answer.off === "removed") await forget();
  else setPushMarker({ ...marker, ended: true });
}

/** What came of a press that turns notifications on here. */
export type TurnedOn =
  /** On; whether its push service took the first message. */
  | { on: true; reached: boolean }
  /** The browser was not allowed, or was asked and not answered. */
  | { on: false; off: "blocked" | "unanswered" }
  /** Its push service would not take the first message, or the engine keeps it off. */
  | { on: false; off: "refused" | "not_kept" };

/**
 * Turn notifications on here for a person who pressed for them. Throws what the
 * engine refused, and [NoPushService] where the browser would not subscribe.
 *
 * THE BROWSER ASKS FIRST, before anything is waited for: it asks only on a press,
 * and Safari has forgotten the press after the first answer waited for.
 */
export async function turnOn(person: string, groups: readonly PushGroup[]): Promise<TurnedOn> {
  const allowed = await Notification.requestPermission();
  if (allowed !== "granted") {
    return { on: false, off: allowed === "denied" ? "blocked" : "unanswered" };
  }
  return inTurn(async () => {
    const before = pushMarker();
    let answer: PushStated;
    try {
      // A NEW ADDRESS unless the browser is on: its push service may have let go of
      // one the engine tells nothing.
      if (before === null || before.ended) await (await subscription())?.unsubscribe();
      answer = await state(groups, true);
    } catch (err) {
      // NOTHING THIS PRESS MADE IS LEFT where the engine did not take it.
      if (before === null) await forget().catch(() => {});
      throw err;
    }
    if (!answer.on || !answer.id) {
      await forget();
      return { on: false, off: answer.off === "refused" ? "refused" : "not_kept" };
    }
    setPushMarker({ person, device: answer.id, groups: [...groups] });
    return { on: true, reached: answer.reached };
  });
}

/** Change what this browser is told, and say whether it is still on. */
export function choose(groups: readonly PushGroup[]): Promise<boolean> {
  return inTurn(async () => {
    const marker = pushMarker();
    if (marker === null) return false;
    const answer = await state(groups, false);
    await follow({ ...marker, groups: [...groups] }, answer);
    return answer.on;
  });
}

/**
 * State this browser for the session its page has taken, as person's.
 *
 * SOMEBODY ELSE'S IS GIVEN UP: whoever is signed in here now asked for nothing.
 * One the browser no longer lets show anything is ended at the engine too.
 */
export function restate(person: string): Promise<void> {
  return inTurn(async () => {
    const marker = pushMarker();
    if (marker === null) return;
    if (marker.person !== person) return forget();
    if (Notification.permission !== "granted") {
      await auth.removePushDevice(marker.device);
      return forget();
    }
    await follow(marker, await state(marker.groups, false));
  });
}

/** Turn notifications off here: at the engine first, then in the browser. */
export function turnOff(): Promise<void> {
  return inTurn(async () => {
    const marker = pushMarker();
    if (marker !== null) await auth.removePushDevice(marker.device);
    await forget();
  });
}

/** Give up what this browser holds: its marker, what it still shows, its subscription. */
export async function forget(): Promise<void> {
  setPushMarker(null);
  const worker = await navigator.serviceWorker?.getRegistration(PUSH_WORKER_SCOPE);
  for (const shown of (await worker?.getNotifications()) ?? []) shown.close();
  await (await worker?.pushManager.getSubscription())?.unsubscribe();
}
