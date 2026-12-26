/**
 * A browser's notifications follow the session its tab holds: stated under each
 * new one, and given up with a sign-out. Run whole, from the session to the
 * engine's record, since the two modules between know nothing of who calls them.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { pushMarker, setPushMarker } from "./push.ts";
import { page, sessionMoved, signOut, takeSession } from "./session.ts";
import { STORAGE_KEYS } from "./storage.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { eventually } from "~/test/settle.ts";
import {
  deviceAt,
  installPushBrowser,
  pushEngine,
  removePushBrowser,
  type PushBrowser,
  type PushEngine,
} from "~/test/push.ts";

let browser: PushBrowser;
let engine: PushEngine;
/** The session the browser's cookie names, and whether a sign-out is answered. */
let lineage: string;
let answers: boolean;

beforeEach(() => {
  localStorage.clear();
  sessionStorage.setItem(STORAGE_KEYS.reader, "p-1");
  browser = installPushBrowser("granted");
  browser.hold("-_-_AQ");
  engine = pushEngine({ devices: [deviceAt(browser.subscription!.endpoint)] });
  setPushMarker({ person: "p-1", device: engine.devices[0]!.id, groups: ["messages"] });
  answers = true;
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(String(input), location.href);
      if (!answers) throw new TypeError("Failed to fetch");
      if (pathname === "/auth/session") {
        return engineJson({ person: "p-1", lineage, status: "signed_in" }, 200);
      }
      if (pathname === "/auth/logout") return engineJson({ session: "ended" }, 200);
      const body: unknown = init?.body ? JSON.parse(String(init.body)) : undefined;
      return engine.answer(init?.method ?? "GET", pathname, body) ?? engineJson({}, 404);
    }),
  );
  vi.spyOn(page, "reloadInto").mockImplementation(() => {});
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  removePushBrowser();
  sessionStorage.clear();
});

const statements = () => engine.sent.filter((r) => r.method === "POST").length;

// A STEP-UP, A CHANGED PASSWORD AND AN ENROLMENT each open a session of their own,
// and a device nobody states under it is ended. Mutation: take the session and
// state nothing.
test("the browser is stated again under each session its tab comes to hold", async () => {
  expect(takeSession({ person: "p-1", lineage: "push-1", opened_by_issuer: false })).toBe(true);
  await eventually(() => expect(statements()).toBe(1));
  lineage = "push-2";
  await sessionMoved();
  await eventually(() => expect(statements()).toBe(2));
});

// THE NEXT PERSON'S LOCK SCREEN is not the last one's to be read on. Mutation:
// leave the subscription with the browser.
test("a sign-out gives up what this browser holds before the page goes", async () => {
  const held = vi.fn();
  vi.mocked(page.reloadInto).mockImplementation(() => held(browser.subscription, pushMarker()));
  await signOut({ hold: () => {}, release: () => {} });
  expect(held).toHaveBeenCalledExactlyOnceWith(null, null);
});

test("a sign-out nothing answered gives up nothing: the person is still signed in", async () => {
  answers = false;
  await expect(signOut({ hold: () => {}, release: () => {} })).rejects.toThrow();
  expect(browser.subscription).not.toBeNull();
  expect(pushMarker()?.groups).toEqual(["messages"]);
});
