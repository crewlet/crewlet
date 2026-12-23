// @vitest-environment node
/**
 * The dashboard's service worker (`sw.js`), run as a browser runs it: its script
 * over a worker's own global, with no module of the app about.
 *
 * What a message carries is held to what the engine sends by
 * `internal/webpush.TestTheWorkerShowsEveryMemberOfAMessage`.
 */

import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { beforeEach, expect, test, vi } from "vitest";
import { PUSH_WORKER_SCOPE } from "~/contract/push.ts";

const APP = join(process.cwd(), "src/app");
const script = readFileSync(join(APP, "sw.js"), "utf8");
const SCOPE = `https://crewlet.example.com${PUSH_WORKER_SCOPE}`;

interface Page {
  url: string;
  postMessage: ReturnType<typeof vi.fn>;
  focus: ReturnType<typeof vi.fn>;
}

/** The worker's global, and what the browser would do of what it asks. */
function worker() {
  const heard = new Map<string, (event: unknown) => void>();
  const pages: Page[] = [];
  const show = vi.fn((_title: string, _options: Record<string, unknown>) => Promise.resolve());
  const openWindow = vi.fn((_url: string) => Promise.resolve(null));
  const self = {
    addEventListener: (type: string, fn: (event: unknown) => void) => void heard.set(type, fn),
    skipWaiting: vi.fn(),
    registration: { scope: SCOPE, showNotification: show },
    clients: { matchAll: vi.fn(() => Promise.resolve(pages)), openWindow },
  };
  new Function("self", script)(self);
  /** Hand the worker one event, and wait for all it asked the browser to. */
  const hand = async (type: string, event: object) => {
    const work: Promise<unknown>[] = [];
    heard.get(type)?.({ ...event, waitUntil: (p: Promise<unknown>) => void work.push(p) });
    expect(work, `the browser may stop the worker before its ${type} is done`).toHaveLength(1);
    await Promise.all(work);
  };
  return {
    self,
    show,
    install: () => heard.get("install")?.({}),
    openWindow,
    pages,
    push: (text?: string) =>
      hand("push", { data: text === undefined ? null : { json: () => JSON.parse(text) } }),
    press: async (data: unknown) => {
      const close = vi.fn();
      await hand("notificationclick", { notification: { data, close } });
      return close;
    },
  };
}

const page = (url: string): Page => ({ url, postMessage: vi.fn(), focus: vi.fn() });

const MESSAGE = {
  title: "Ada asks for your approval",
  body: "Deploy the site?",
  tag: "ask:ENG-42",
  renotify: true,
  timestamp: 1_790_000_000_000,
  navigate: `${SCOPE}#/inbox/ask/ENG-42`,
};
const sent = (notification: object) => JSON.stringify({ web_push: 8030, notification });

let sw: ReturnType<typeof worker>;
beforeEach(() => {
  sw = worker();
});

test("a message is shown as it was declared, and remembers where it opens", async () => {
  await sw.push(sent(MESSAGE));
  const { title, navigate, ...said } = MESSAGE;
  expect(sw.show).toHaveBeenCalledExactlyOnceWith(title, {
    ...said,
    icon: expect.any(String),
    badge: expect.any(String),
    data: { open: navigate },
  });
});

// A BROWSER THROWS for one that rings again and names nothing it replaces.
test("a message with nothing to replace never asks to ring again", async () => {
  await sw.push(sent({ ...MESSAGE, tag: undefined }));
  expect(sw.show.mock.calls[0]?.[1].renotify).toBe(false);
});

// A PUSH THAT SHOWS NOTHING IS SAID BY THE BROWSER, and after a few of them it
// delivers no more. Mutation: show only what was read.
test.each([
  ["no message at all", undefined],
  ["one that is no JSON", "hello"],
  ["one with nothing to show", JSON.stringify({ web_push: 8030 })],
  ["one with no title", sent({ body: "Deploy the site?" })],
])("%s still shows something, which opens the Inbox", async (_what, text) => {
  await sw.push(text);
  const [title, options] = sw.show.mock.calls[0] ?? [];
  expect(title).toBeTruthy();
  await sw.press(options?.data);
  expect(sw.openWindow).toHaveBeenCalledExactlyOnceWith(`${SCOPE}#/inbox`);
});

test("the pictures it shows are ones the build writes", async () => {
  await sw.push(sent(MESSAGE));
  const { icon, badge } = sw.show.mock.calls[0]?.[1] ?? {};
  for (const picture of [icon, badge]) {
    const name = /^\/static\/dashboard\/(icons\/[\w-]+\.png)$/.exec(String(picture))?.[1];
    expect(name, `${String(picture)} is no picture of the build`).toBeTruthy();
    expect(existsSync(join(APP, name!)), name).toBe(true);
  }
});

// THE TAB THAT HOLDS THE DASHBOARD is brought forward and told where to go, so
// what it holds unsaved is asked about; it is never navigated from here.
test("a press goes to the tab that holds the dashboard, the last used first", async () => {
  const [last, first] = [page(`${SCOPE}#/worklet`), page(`${SCOPE}?density=compact#/inbox`)];
  sw.pages.push(page("https://crewlet.example.com/artifacts/plan"), last, first);
  const close = await sw.press({ open: MESSAGE.navigate });
  expect(close).toHaveBeenCalledOnce();
  expect(last.postMessage).toHaveBeenCalledExactlyOnceWith({ open: "#/inbox/ask/ENG-42" });
  expect(last.focus).toHaveBeenCalledOnce();
  expect(first.focus).not.toHaveBeenCalled();
  expect(sw.openWindow).not.toHaveBeenCalled();
});

// A TAB OPENED BEFORE THE WORKER RAN is not one it controls, and holds the
// dashboard all the same.
test("a press asks for every tab, not only the ones the worker controls", async () => {
  await sw.press({ open: MESSAGE.navigate });
  expect(sw.self.clients.matchAll).toHaveBeenCalledWith({
    type: "window",
    includeUncontrolled: true,
  });
});

test("a press with no dashboard open opens one, on this engine whatever the message said", async () => {
  sw.pages.push(page("https://crewlet.example.com/artifacts/plan"));
  await sw.press({ open: "https://elsewhere.example.net/dashboard#/inbox/ask/ENG-42" });
  expect(sw.openWindow).toHaveBeenCalledExactlyOnceWith(`${SCOPE}#/inbox/ask/ENG-42`);
});

// THE LAST BUILD'S WORKER WOULD RUN ON until every tab of the dashboard was closed.
test("a changed worker takes over at once", () => {
  sw.install();
  expect(sw.self.skipWaiting).toHaveBeenCalledOnce();
});
