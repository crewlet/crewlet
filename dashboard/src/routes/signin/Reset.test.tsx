/**
 * `#/reset/<id>.<secret>`: the link `POST /iam/people/{id}/password-reset` and
 * `crewlet iam reset-password` print lands on a screen that sets a password
 * once, keeps the secret out of every URL, and signs nobody in.
 *
 * Before this screen existed the link landed on Not Found, so a reset link
 * could not be spent from a browser at all.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from "vitest";
import { CHUNKS, loadChunk } from "~/app/lazyScreen.ts";
import { App } from "~/app/App.tsx";
import { Router } from "~/app/router.tsx";
import { RESET_SECRET_HEADER } from "~/contract/identity.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, needSession, Store, sessionRestored } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

interface Sent {
  method: string;
  url: string;
  headers: Record<string, string>;
  body: unknown;
}

/** One route's answer; `gateway` for one something in front of the engine wrote, without its mark. */
type Answer = {
  status: number;
  body: unknown;
  gateway?: boolean;
  headers?: Record<string, string>;
};

/**
 * A message that OPENS a card's description: the card's own title and
 * description say a link's outcome, so the sentence is the start of a longer
 * line rather than a block of its own.
 */
function opening(text: string): RegExp {
  return new RegExp(`^${text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`);
}

/** The engine answering each route, a list's answers in turn and its last for good. */
function engine(routes: Record<string, Answer | Answer[]>): Sent[] {
  const sent: Sent[] = [];
  const queues = new Map(
    Object.entries(routes).map(([k, v]) => [k, Array.isArray(v) ? [...v] : [v]] as const),
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://engine.test");
      const method = (init?.method ?? "GET").toUpperCase();
      sent.push({
        method,
        url: String(input),
        headers: (init?.headers ?? {}) as Record<string, string>,
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      });
      const queue = queues.get(`${method} ${url.pathname}`);
      const answer = queue && (queue.length > 1 ? queue.shift()! : queue[0]!);
      if (!answer) return engineJson({ error: "no_route" }, 404);
      return answer.gateway
        ? new Response(JSON.stringify(answer.body), {
            status: answer.status,
            headers: { "Content-Type": "application/json" },
          })
        : engineJson(answer.body, answer.status, answer.headers);
    }),
  );
  return sent;
}

const ID = "0192e7a0-1c2b-7d3e-8f40-5a6b7c8d9e0f";
const SECRET = "58e715a2e34b2898e76ec9b37a5b1b9a66449119434420927595e02c51c705fa";
const PATH = `/auth/reset/${ID}`;

const VIEW: Answer = {
  status: 200,
  body: { login: "jane.doe", expires_at: "2026-10-06T09:00:00Z", min_password_length: 12 },
};

const SPENT: Answer = {
  status: 410,
  body: {
    error: "reset_spent",
    message: "This password reset link is no longer valid. Ask an admin for a new one.",
  },
};

async function mount(link = `${ID}.${SECRET}`) {
  location.hash = `#/reset/${link}`;
  const store = new Store();
  const socket = new LiveSocket(store);
  // RENDERED UNDER AN AWAITED ACT: a screen reads its chunk through `use`
  // (`app/lazyScreen.ts`), and a synchronous act stops flushing at the first
  // render that used a promise, settled or not — so the screen's first effects,
  // and every answer the stubbed engine gives them, would be left unflushed.
  await act(async () => {
    render(
      <ClientContext.Provider value={{ store, socket }}>
        <Router>
          <App />
        </Router>
      </ClientContext.Provider>,
    );
  });
}

function type(label: RegExp | string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

beforeAll(async () => {
  await Promise.all([...CHUNKS, "signin" as const].map((chunk) => loadChunk(chunk)));
});

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  Element.prototype.scrollIntoView = () => {};
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionRestored();
  location.hash = "#/";
});

/** The engine's refusal of a read, naming two seconds to wait. */
const CATCHING_UP: Answer = {
  status: 503,
  body: { error: "unavailable", detail: "catching up" },
  headers: { "Retry-After": "2" },
};

describe("opening the link", () => {
  test("files the password under its login, asking with the secret beside the id", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("New password");
    // FOR A PASSWORD MANAGER: the login rides beside the new password.
    expect(
      (document.querySelector('input[name="username"]') as HTMLInputElement | null)?.value,
    ).toBe("jane.doe");
    const view = sent.find((s) => s.url.includes("/auth/reset/"));
    expect(view?.method).toBe("GET");
    expect(view?.headers[RESET_SECRET_HEADER]).toBe(SECRET);
    for (const request of sent) expect(request.url).not.toContain(SECRET);
  });

  // A BROWSER HOLDING NO SESSION is the ordinary one here, and the socket's
  // refusal probe raises the sign-in need on every load: the screen stays.
  test("stays put when the transports say nobody is signed in", async () => {
    engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("New password");
    needSession("sign_in");
    await screen.findByLabelText("New password");
    expect(location.hash).toBe(`#/reset/${ID}.${SECRET}`);
  });

  // A VIEW THE ENGINE REFUSED NAMING A WAIT is read again once that ends
  // ([readThroughWaits]), the page still opening meanwhile, never the refusal
  // said in its place. Mutation: read the view once, and the page says it.
  test("a view the engine refused naming a wait is read again after it", async () => {
    const sent = engine({ [`GET ${PATH}`]: [CATCHING_UP, VIEW] });
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    await mount();
    await afterMicrotasks();
    expect(screen.queryByLabelText("New password")).toBeNull();
    expect(screen.queryByText(/catching up/i)).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    await afterMicrotasks();
    expect(screen.getByLabelText("New password")).toBeDefined();
    expect(sent.filter((s) => s.url.includes("/auth/reset/"))).toHaveLength(2);
  });

  test("a link cut short says so, and asks the engine nothing", async () => {
    const sent = engine({});
    await mount(ID);
    expect(screen.getByText("Copy the whole link.")).toBeDefined();
    expect(sent.filter((s) => s.url.includes("/auth/reset/"))).toEqual([]);
  });

  test("a link that no longer works is the engine's one answer, with no form", async () => {
    engine({ [`GET ${PATH}`]: SPENT });
    await mount();
    expect(
      await screen.findByText(
        opening("This password reset link is no longer valid. Ask an admin for a new one."),
      ),
    ).toBeDefined();
    expect(screen.queryByLabelText("New password")).toBeNull();
  });

  // SPENT ON THE ENGINE'S WORD ALONE ([RestError.unanswered]): a 410 something
  // in front of it wrote says nothing of the link, and its sentence is not the
  // engine's. Mutation: read the status alone, as the screen did, and the
  // gateway's 410 says the link is spent, in the gateway's words.
  test("a 410 something in front of the engine wrote is no spent link", async () => {
    engine({ [`GET ${PATH}`]: { ...SPENT, gateway: true } });
    await mount();
    expect(
      await screen.findByText(opening("Something in front of the engine answered 410.")),
    ).toBeDefined();
    expect(screen.queryByText(/no longer valid/)).toBeNull();
    // NOTHING WAS DECIDED ABOUT THE LINK, so it may be read again.
    expect(screen.getByText("Your password link could not be read")).toBeDefined();
    expect(screen.getByRole("button", { name: "Try again" })).toBeDefined();
  });
});

// ONE SCREEN, TWO LINKS. A reset replaces a password and ends every session
// its person held; a FIRST password link — handed to a person an
// administrator created on a seat — ends nothing, because there was nothing
// to end, and told that it would, a person just created read their first
// sign-in as a lock-out. The view says which (`first`). The CONTROL is the
// reset, which keeps its own words. Mutation: word every link as a reset and
// the first link's lines go red.
describe("a first password link", () => {
  const FIRST: Answer = {
    status: 200,
    body: { ...(VIEW.body as object), first: true, expires_at: "2026-10-12T09:00:00Z" },
  };

  test("is worded as a first password, before and after it is set", async () => {
    engine({
      [`GET ${PATH}`]: FIRST,
      [`POST ${PATH}`]: { status: 200, body: { status: "password_set", login: "jane.doe" } },
    });
    await mount();
    await screen.findByLabelText("New password");
    expect(screen.getByText("Choose your password")).toBeDefined();
    expect(screen.getByText(/You’ll sign in as/)).toBeDefined();
    expect(screen.queryByText(/signs you out everywhere/)).toBeNull();
    type("New password", "correct horse battery staple");
    type("Confirm new password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));
    expect(await screen.findByText("Sign in as jane.doe.")).toBeDefined();
    expect(screen.getByText("You’re all set")).toBeDefined();
    expect(screen.queryByText(/Password changed/)).toBeNull();
  });

  test("a reset keeps its own words: a new password, and every session ended", async () => {
    engine({
      [`GET ${PATH}`]: VIEW,
      [`POST ${PATH}`]: { status: 200, body: { status: "password_set", login: "jane.doe" } },
    });
    await mount();
    await screen.findByLabelText("New password");
    expect(screen.getByText("Choose a new password")).toBeDefined();
    expect(screen.getByText("This signs you out everywhere.")).toBeDefined();
    type("New password", "correct horse battery staple");
    type("Confirm new password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));
    expect(
      await screen.findByText("Password changed. Sign in as jane.doe with your new password."),
    ).toBeDefined();
  });

  // A LINK THAT NO LONGER OPENS DOES NOT SAY WHICH IT WAS, so the screen names
  // no lifetime: a reset lasts a day and a first link a week, and "works once,
  // and for a day" was wrong for every first link.
  test("a link that no longer opens names no lifetime", async () => {
    engine({ [`GET ${PATH}`]: SPENT });
    await mount();
    await screen.findByText(
      opening("This password reset link is no longer valid. Ask an admin for a new one."),
    );
    expect(screen.getByText(/Already set your password\? Sign in\.$/)).toBeDefined();
    expect(screen.queryByText(/for a day/)).toBeNull();
  });
});

describe("spending it", () => {
  test("a password under the floor is refused here, and nothing is posted", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("New password");
    type("New password", "too-short");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));
    expect(await screen.findByText("Use at least 12 characters (this has 9).")).toBeDefined();
    expect(sent.filter((s) => s.method === "POST")).toEqual([]);
  });

  // TYPED TWICE, for the invitation's reason. The CONTROL is the next case,
  // which types it the same way twice and is posted.
  test("a password typed differently the second time is refused here, and nothing is posted", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("New password");
    type("New password", "correct horse battery staple");
    type("Confirm new password", "correct horse battery stable");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));
    expect(await screen.findByText("The passwords don’t match.")).toBeDefined();
    expect(sent.filter((s) => s.method === "POST")).toEqual([]);
  });

  // THE CONTROL for the sign-in it does not do: the answer carries no session,
  // so the screen sends the person to the sign-in form rather than in — with
  // the login it named filled in, under a sentence about the password just
  // set: it was a blank form under one about an invitation. Mutation: send
  // the person to a bare `#/login` and the form is blank.
  test("it posts the secret in the body and sends the person to sign in", async () => {
    const sent = engine({
      [`GET ${PATH}`]: VIEW,
      [`POST ${PATH}`]: { status: 200, body: { status: "password_set", login: "jane.doe" } },
    });
    await mount();
    await screen.findByLabelText("New password");
    type("New password", "correct horse battery staple");
    type("Confirm new password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));

    expect(await screen.findByText("Your password is set")).toBeDefined();
    const spend = sent.find((s) => s.method === "POST");
    expect(spend?.body).toEqual({ secret: SECRET, password: "correct horse battery staple" });
    expect(spend?.url).not.toContain(SECRET);
    fireEvent.click(screen.getByRole("button", { name: "Sign in" }));
    await waitFor(() => expect(location.hash).toBe("#/login?login=jane.doe&after=reset"));
    expect(await screen.findByText("Your password is set. Sign in below.")).toBeDefined();
    expect(screen.getByLabelText("Login or email address")).toHaveProperty("value", "jane.doe");
    expect(screen.queryByText(/your invitation was for/)).toBeNull();
  });

  test("a link spent between the view and the post becomes the one answer", async () => {
    engine({ [`GET ${PATH}`]: VIEW, [`POST ${PATH}`]: SPENT });
    await mount();
    await screen.findByLabelText("New password");
    type("New password", "correct horse battery staple");
    type("Confirm new password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Set password" }));
    expect(
      await screen.findByText(
        opening("This password reset link is no longer valid. Ask an admin for a new one."),
      ),
    ).toBeDefined();
  });
});
