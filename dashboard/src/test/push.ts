/**
 * A browser that gets notifications and an engine that files it, for the suites
 * that turn them on: jsdom has no worker, no push service and no permission to ask
 * for. Each keeps what the real one keeps between two questions, so a suite asks
 * what is left standing rather than which calls were made.
 */

import { vi } from "vitest";
import type { PushDevice, PushStated, PushStatement } from "~/contract/push.ts";
import { engineJson } from "~/test/engineAnswer.ts";

/** Two keys, whose bytes spell every character base64url changes and drops. */
export const SERVER_KEY = "-_-_AQ";
export const OLDER_KEY = "_-_-AA";

const bytesOf = (key: string) =>
  Uint8Array.from(atob(key.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0))
    .buffer;

interface Subscription {
  endpoint: string;
  options: { applicationServerKey: ArrayBuffer };
  toJSON: () => { keys: { p256dh: string; auth: string } };
  unsubscribe: () => Promise<boolean>;
}

/** The browser's own state, which a suite sets and reads. */
export interface PushBrowser {
  permission: NotificationPermission;
  /** What the person answers when the browser asks. */
  answers: NotificationPermission;
  asked: ReturnType<typeof vi.fn>;
  /** Where the worker was registered from, and for which page. */
  register: ReturnType<typeof vi.fn>;
  subscribe: ReturnType<typeof vi.fn>;
  subscription: Subscription | null;
  /** What its worker still shows. */
  shown: { close: ReturnType<typeof vi.fn> }[];
  /** Give it a subscription, as an earlier visit left one, under a key. */
  hold: (key: string) => void;
}

export function installPushBrowser(permission: NotificationPermission = "default"): PushBrowser {
  let addresses = 0;
  let registration: object | null = null;
  let start: (value: object) => void = () => {};
  const ready = new Promise<object>((resolve) => (start = resolve));

  const made = (key: string): Subscription => ({
    endpoint: `https://push.example.net/${++addresses}`,
    options: { applicationServerKey: bytesOf(key) },
    toJSON: () => ({ keys: { p256dh: "p256dh", auth: "auth" } }),
    unsubscribe: () => {
      browser.subscription = null;
      return Promise.resolve(true);
    },
  });
  const begin = () => {
    registration ??= {
      pushManager: {
        getSubscription: () => Promise.resolve(browser.subscription),
        subscribe: browser.subscribe,
      },
      getNotifications: () => Promise.resolve(browser.shown),
    };
    start(registration);
    return registration;
  };

  const browser: PushBrowser = {
    permission,
    answers: "granted",
    asked: vi.fn(() => {
      browser.permission = browser.answers;
      return Promise.resolve(browser.answers);
    }),
    register: vi.fn(() => Promise.resolve(begin())),
    subscribe: vi.fn(({ applicationServerKey: key }: { applicationServerKey: string }) => {
      // A BROWSER THAT HOLDS ONE UNDER ANOTHER KEY refuses to make a second.
      if (browser.subscription)
        return Promise.reject(new DOMException("held", "InvalidStateError"));
      browser.subscription = made(key);
      return Promise.resolve(browser.subscription);
    }),
    subscription: null,
    shown: [],
    hold: (key) => {
      begin();
      browser.subscription = made(key);
    },
  };

  vi.stubGlobal("isSecureContext", true);
  vi.stubGlobal("PushManager", class {});
  vi.stubGlobal("Notification", {
    get permission() {
      return browser.permission;
    },
    requestPermission: browser.asked,
  });
  Object.defineProperty(navigator, "serviceWorker", {
    configurable: true,
    value: {
      ready,
      register: browser.register,
      getRegistration: () => Promise.resolve(registration ?? undefined),
      addEventListener: () => {},
    },
  });
  return browser;
}

/** Take the browser back; `vi.unstubAllGlobals` has the rest. */
export function removePushBrowser(): void {
  Reflect.deleteProperty(navigator, "serviceWorker");
  Reflect.deleteProperty(navigator, "standalone");
}

/** One request the engine was sent. */
export interface PushRequest {
  method: string;
  path: string;
  body: PushStatement | null;
}

/** The engine's record of a person's browsers. */
export interface PushEngine {
  available: boolean;
  serverKey: string;
  devices: PushDevice[];
  sent: PushRequest[];
  /** What the next statements are answered instead, in order: an answer, or a refusal. */
  next: (Partial<PushStated> | { status: number; error: string; detail?: string })[];
  /** Answer one request, or undefined for a path that is not this record's. */
  answer: (method: string, path: string, body: unknown) => Response | undefined;
}

export const deviceAt = (endpoint: string, fields: Partial<PushDevice> = {}): PushDevice => ({
  id: `d-${endpoint.split("/").at(-1)}`,
  user_agent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 14.6; rv:132.0) Gecko/20100101 Firefox/132.0",
  service: "https://push.example.net",
  groups: ["needs_you", "messages"],
  added_at: "2026-10-05T09:00:00Z",
  seen_at: "2026-10-06T00:00:00Z",
  ...fields,
});

export function pushEngine(fields: Partial<PushEngine> = {}): PushEngine {
  const engine: PushEngine = {
    available: true,
    serverKey: SERVER_KEY,
    devices: [],
    sent: [],
    next: [],
    answer: (method, path, body) => {
      if (path !== "/auth/push" && !path.startsWith("/auth/push/")) return undefined;
      engine.sent.push({ method, path, body: (body as PushStatement | undefined) ?? null });
      if (method === "GET") {
        return engineJson(
          {
            available: engine.available,
            ...(engine.available ? { server_key: engine.serverKey } : {}),
            devices: engine.devices,
          },
          200,
        );
      }
      if (method === "DELETE") {
        const id = path.slice("/auth/push/".length);
        engine.devices = engine.devices.filter((d) => d.id !== id);
        return engineJson({ status: "removed" }, 200);
      }
      return stated(engine, body as PushStatement);
    },
    ...fields,
  };
  return engine;
}

/** File the browser stated: one that is on stays on, a new one needs the press. */
function stated(engine: PushEngine, statement: PushStatement): Response {
  const said = engine.next.shift();
  if (said && "status" in said) {
    const { status, ...body } = said;
    return engineJson(body, status);
  }
  if (said) return engineJson({ reached: false, on: false, ...said }, 200);
  if (statement.server_key !== engine.serverKey) {
    return engineJson({ on: false, off: "server_key", reached: false }, 200);
  }
  const device = deviceAt(statement.endpoint, { groups: statement.groups });
  const known = engine.devices.some((d) => d.id === device.id);
  if (!known && !statement.turned_on) {
    return engineJson({ on: false, off: "ended", reached: false }, 200);
  }
  engine.devices = [...engine.devices.filter((d) => d.id !== device.id), device];
  return engineJson({ on: true, id: device.id, reached: statement.turned_on }, 200);
}

/** Answer `fetch` as the engine does, for a suite that asks it of nothing else. */
export function servePush(engine: PushEngine): void {
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const { pathname } = new URL(String(input), location.href);
      const body: unknown = init?.body ? JSON.parse(String(init.body)) : undefined;
      const answer = engine.answer(init?.method ?? "GET", pathname, body);
      return answer
        ? Promise.resolve(answer)
        : Promise.reject(new Error(`nothing answers ${pathname} here`));
    }),
  );
}
