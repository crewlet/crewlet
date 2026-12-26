/**
 * The Account page's Notifications card, over a browser that gets them and the
 * engine's record of who does.
 *
 * What a person must never meet: a switch that says on where nothing arrives, one
 * that cannot be turned off, and a press that comes to nothing without a word.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import { Notifications } from "./Notifications.tsx";
import { Router } from "~/app/router.tsx";
import { pushMarker, setPushMarker } from "~/lib/push.ts";
import { SLOW_READ_MS } from "~/lib/useSlowRead.ts";
import type { SessionAnswer } from "~/protocol/index.ts";
import { installDesktop, removeDesktop } from "~/test/desktopApp.ts";
import {
  deviceAt,
  installPushBrowser,
  pushEngine,
  removePushBrowser,
  servePush,
  type PushBrowser,
  type PushEngine,
} from "~/test/push.ts";
import { TestClient } from "~/test/client.tsx";
import { toastText } from "~/testing.tsx";

const ADA: SessionAnswer = {
  person: "p-1",
  login: "ada.lovelace",
  kind: "person",
  grants: ["worklet"],
  expires_at: "2026-10-07T00:00:00Z",
  lineage: "s-1",
  status: "signed_in",
  opened_by_issuer: false,
};

let browser: PushBrowser;
let engine: PushEngine;

beforeEach(() => {
  localStorage.clear();
  browser = installPushBrowser();
  engine = pushEngine();
  servePush(engine);
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  removePushBrowser();
  removeDesktop();
  location.hash = "#/";
});

function mount(session = ADA) {
  const onChanged = vi.fn();
  render(
    <TestClient>
      <Router>
        <ToastProvider>
          <LayerHost>
            <Notifications session={session} onChanged={onChanged} />
          </LayerHost>
        </ToastProvider>
      </Router>
    </TestClient>,
  );
  return onChanged;
}

const onOff = () =>
  screen.findByRole<HTMLInputElement>("switch", { name: "Notifications in this browser" });
const box = (name: string) => screen.findByRole<HTMLInputElement>("checkbox", { name });
/** Where a sentence is SEEN: a held switch also says why, to a screen reader alone. */
const seen = async (says: RegExp) =>
  (await screen.findAllByText(says)).filter((el) => !el.closest(".crewlet-visually-hidden"));
const stated = () => engine.sent.filter((r) => r.method === "POST").map((r) => r.body);

/** This browser on for Ada, as an earlier visit left it. */
function already(groups: ("needs_you" | "messages" | "finished")[] = ["needs_you", "messages"]) {
  browser.permission = "granted";
  browser.hold(engine.serverKey);
  engine.devices = [deviceAt(browser.subscription!.endpoint, { groups })];
  setPushMarker({ person: "p-1", device: engine.devices[0]!.id, groups });
}

describe("turning them on", () => {
  // WHAT WAITS ON THEM, and not what merely ended. Mutation: every group.
  test("a press asks the browser, and tells what waits on the person", async () => {
    const onChanged = mount();
    const control = await onOff();
    expect(control.checked).toBe(false);
    fireEvent.click(control);
    await waitFor(() => expect(engine.devices).toHaveLength(1));
    expect(stated()[0]).toMatchObject({ groups: ["needs_you", "messages"], turned_on: true });
    expect((await box("What needs you")).checked).toBe(true);
    expect((await box("Messages")).checked).toBe(true);
    expect((await box("Finished work")).checked).toBe(false);
    expect(control.checked).toBe(true);
    // A PROOF ASKED FOR ON THE WAY replaced this browser's session.
    await waitFor(() => expect(onChanged).toHaveBeenCalledOnce());
    expect(within(await screen.findByRole("table")).getByText("This browser")).toBeDefined();
  });

  test("a press while one is under way is not a second, and keeps its place", async () => {
    mount();
    const control = await onOff();
    control.focus();
    fireEvent.click(control);
    expect(control.checked).toBe(true);
    // AS THE FIRST PRESS LEFT IT, where a second would turn it off again.
    fireEvent.click(control);
    expect(control.checked).toBe(true);
    await waitFor(() => expect(engine.devices).toHaveLength(1));
    expect(browser.asked).toHaveBeenCalledOnce();
    expect(document.activeElement).toBe(control);
  });

  // THE SWITCH IS DRAWN ON from the press, which would say that they are. Chrome
  // may take most of a minute. Mutation: wait in silence.
  test("a press that takes a while says that they aren't on yet", async () => {
    browser.asked.mockReturnValue(new Promise(() => {}));
    mount();
    const control = await onOff();
    vi.useFakeTimers();
    fireEvent.click(control);
    await act(() => vi.advanceTimersByTimeAsync(SLOW_READ_MS - 1));
    expect(screen.queryByText(/aren’t on yet/)).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(screen.getByText(/aren’t on yet/)).toBeDefined();
  });

  // EACH IS SAID AS ITSELF, since each is mended somewhere else.
  test.each<[string, () => void, RegExp]>([
    ["asked and not answered", () => (browser.answers = "default"), /choose Allow/],
    [
      "refused by the push service",
      () => (engine.next = [{ off: "refused" }]),
      /push service refused the first message/,
    ],
    ["not kept by the engine", () => (engine.next = [{ off: "ended" }]), /wasn’t kept/],
    [
      "with no push service",
      () => browser.subscribe.mockRejectedValue(new DOMException("denied", "AbortError")),
      /push service didn’t answer/,
    ],
    [
      "refused by the engine",
      () =>
        (engine.next = [
          { status: 409, error: "too_many_devices", detail: "Remove a browser first." },
        ]),
      /weren’t changed\. Remove a browser first\./,
    ],
  ])("a press %s says so, and stays off", async (_what, arrange, says) => {
    arrange();
    mount();
    fireEvent.click(await onOff());
    await waitFor(() => expect(toastText()).toMatch(says));
    expect((await onOff()).checked).toBe(false);
    expect(engine.devices).toEqual([]);
  });

  // SAID ONCE, by the notice beside the switch, which stands for as long as the
  // browser holds the refusal. Mutation: raise the toast as well.
  test("a press the person refuses says where to allow them, once", async () => {
    browser.answers = "denied";
    mount();
    fireEvent.click(await onOff());
    expect(await seen(/blocks notifications from this page/)).toHaveLength(1);
    expect(toastText()).toBe("");
    expect(engine.sent.filter((r) => r.method !== "GET")).toEqual([]);
  });

  test("one the browser refuses and does not keep is said by the press", async () => {
    browser.asked.mockResolvedValue("denied");
    mount();
    fireEvent.click(await onOff());
    await waitFor(() => expect(toastText()).toMatch(/blocks notifications/));
  });

  test("one whose first message went astray is on, and says that it did", async () => {
    engine.next = [{ on: true, id: "d-1", reached: false }];
    engine.devices = [deviceAt("https://push.example.net/1")];
    mount();
    fireEvent.click(await onOff());
    await waitFor(() => expect(toastText()).toMatch(/the first one didn’t go through/));
    expect((await onOff()).checked).toBe(true);
  });
});

describe("what stands in the way", () => {
  test.each<[string, () => void, SessionAnswer, RegExp]>([
    [
      "an engine with no https address, to a person",
      () => (engine.available = false),
      ADA,
      /until an admin gives it an https address/,
    ],
    [
      "an engine with no https address, to an admin",
      () => (engine.available = false),
      { ...ADA, grants: ["admin"] },
      /api\.external_url/,
    ],
    ["the desktop app", () => void installDesktop([]), ADA, /Open the dashboard in a browser/],
    [
      "a page without https",
      () => void vi.stubGlobal("isSecureContext", false),
      ADA,
      /at its https address/,
    ],
    [
      "an iPhone's tab",
      () => {
        Reflect.deleteProperty(globalThis, "PushManager");
        Object.defineProperty(navigator, "standalone", { configurable: true, value: false });
      },
      ADA,
      /Add to Home Screen/,
    ],
    [
      "a browser with none",
      () => void Reflect.deleteProperty(globalThis, "PushManager"),
      ADA,
      /has no notifications for web pages/,
    ],
    ["a person's own refusal", () => (browser.permission = "denied"), ADA, /in its settings/],
  ])("%s is said once, beside a switch that waits", async (_what, arrange, session, says) => {
    arrange();
    mount(session);
    expect(await seen(says)).toHaveLength(1);
    const control = await onOff();
    expect(control.disabled).toBe(false);
    fireEvent.click(control);
    expect(control.checked).toBe(false);
    expect(browser.asked).not.toHaveBeenCalled();
    // AN OWNER IS NOT HANDED A SETTING they cannot reach.
    if (!session.grants?.includes("admin")) expect(screen.queryByText(/external_url/)).toBeNull();
  });

  // ON IS NEVER A TRAP. Mutation: disable the switch wherever something is said.
  test("a browser blocked since it was turned on says so, and still turns off", async () => {
    already();
    browser.permission = "denied";
    mount();
    expect(await seen(/blocks notifications from this page/)).toHaveLength(1);
    const control = await onOff();
    expect(control.checked).toBe(true);
    fireEvent.click(control);
    await waitFor(() => expect(engine.devices).toEqual([]));
    expect(control.checked).toBe(false);
  });

  test("a browser whose sign-in ended says that they stopped", async () => {
    already();
    engine.devices = [];
    setPushMarker({ ...pushMarker()!, ended: true });
    mount();
    expect(await screen.findByText("Notifications stopped in this browser")).toBeDefined();
    fireEvent.click(await onOff());
    await waitFor(() => expect(engine.devices).toHaveLength(1));
    await waitFor(() => expect(screen.queryByText(/stopped in this browser/)).toBeNull());
  });
});

describe("a browser that is on", () => {
  test("is told what is ticked", async () => {
    already();
    mount();
    fireEvent.click(await box("Finished work"));
    await waitFor(() =>
      expect(engine.devices[0]?.groups).toEqual(["needs_you", "messages", "finished"]),
    );
    expect(stated().at(-1)?.turned_on).toBe(false);
    fireEvent.click(await box("What needs you"));
    await waitFor(() => expect(engine.devices[0]?.groups).toEqual(["messages", "finished"]));
  });

  // A BROWSER TOLD NOTHING IS OFF, and the engine keeps no such record. Mutation:
  // state no groups.
  test("goes off with its last box", async () => {
    already(["messages"]);
    mount();
    fireEvent.click(await box("Messages"));
    await waitFor(() => expect(engine.devices).toEqual([]));
    expect((await onOff()).checked).toBe(false);
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(browser.subscription).toBeNull();
  });

  test("turns on again with what it told before it stopped", async () => {
    already(["finished"]);
    engine.devices = [];
    setPushMarker({ ...pushMarker()!, ended: true });
    mount();
    fireEvent.click(await onOff());
    await waitFor(() => expect(engine.devices[0]?.groups).toEqual(["finished"]));
  });

  // THE ENGINE'S LIST DECIDES, not what this browser remembers of itself.
  test("is off once it was removed from another browser", async () => {
    already();
    engine.devices = [];
    mount();
    expect((await onOff()).checked).toBe(false);
    expect(screen.queryByRole("checkbox")).toBeNull();
  });

  test("removed while the card is open, it says so at the next change", async () => {
    already();
    mount();
    const finished = await box("Finished work");
    engine.next = [{ off: "removed" }];
    engine.devices = [];
    fireEvent.click(finished);
    await waitFor(() => expect(toastText()).toMatch(/was removed from your list/));
    expect((await onOff()).checked).toBe(false);
  });

  test("and one whose sign-in ended meanwhile says that it stopped, once", async () => {
    already();
    mount();
    const finished = await box("Finished work");
    engine.next = [{ off: "ended" }];
    engine.devices = [];
    fireEvent.click(finished);
    expect(await screen.findByText("Notifications stopped in this browser")).toBeDefined();
    expect(toastText()).toBe("");
  });

  // SOMEBODY ELSE'S MARKER IS NOT THIS READER'S. Mutation: read it whoever's it is.
  test("is off for a reader who did not turn it on", async () => {
    already();
    mount({ ...ADA, person: "p-2" });
    expect((await onOff()).checked).toBe(false);
  });
});

describe("the list", () => {
  test("holds every browser, marks this one, and removes another", async () => {
    already();
    const phone = deviceAt("https://push.example.net/phone", {
      user_agent:
        "Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1",
      groups: ["finished", "needs_you"],
    });
    const unread = deviceAt("https://push.example.net/unread", {
      groups: ["needs_you", "messages", "finished"],
    });
    delete unread.user_agent;
    engine.devices.push(phone, unread);
    mount();
    const table = within(await screen.findByRole("table"));
    expect(table.getAllByText("This browser")).toHaveLength(1);
    expect(table.getByText("Safari on iPhone")).toBeDefined();
    expect(table.getByText("What needs you and Finished work")).toBeDefined();
    expect(table.getByText("Unknown browser")).toBeDefined();
    expect(table.getByText("Everything")).toBeDefined();
    fireEvent.click(table.getByRole("button", { name: "Stop notifications in Safari on iPhone" }));
    await waitFor(() => expect(engine.devices.map((d) => d.id)).not.toContain(phone.id));
    await waitFor(() => expect(table.queryByText("Safari on iPhone")).toBeNull());
    expect(pushMarker()?.device).toBe("d-1");
  });

  test("is not drawn while it would be empty", async () => {
    mount();
    await onOff();
    expect(screen.queryByRole("table")).toBeNull();
  });
});

// A LINK LANDS ON THE CARD, from the Inbox and from a notification's own page.
test("an address that names the card arrives at it", async () => {
  location.hash = "#/account?section=notifications";
  mount();
  const control = await onOff();
  // THE PAGE'S BODY HOLDS THE SWITCH TOO, and has the focus where nothing took it.
  await waitFor(() => expect(document.activeElement).not.toBe(document.body));
  expect(document.activeElement?.contains(control)).toBe(true);
});
