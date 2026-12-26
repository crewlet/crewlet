/**
 * Single sign-on on the screens outside the frame: nothing leaves without a
 * press, the form never waits for it or moves for it, a browser that comes
 * back is told why in this dashboard's words, and a company without one sees
 * none of it.
 */

import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from "vitest";
import { CHUNKS, loadChunk } from "~/app/lazyScreen.ts";
import { App } from "~/app/App.tsx";
import { Router } from "~/app/router.tsx";
import { ISSUER_RETURNS } from "~/contract/identity.ts";
import { away, takeIssuerNext } from "~/lib/issuerReturn.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store, sessionRestored } from "~/protocol/index.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { issuerSays, issuerWords, UNFINISHED, WAY_ON_NAMED } from "./issuerWords.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

type Answer = { status: number; body: unknown; headers?: Record<string, string> };
interface Sent {
  method: string;
  url: string;
  body: unknown;
}

const ID = "0190b8f0-0000-7000-8000-00000000000a";
const SECRET = "a-link-secret";
const ISSUER = "https://sso.example.com/authorize?state=s&nonce=n";
const TASK = "#/worklet/ENG-42";
/** What an invitation says of a return that tells it nothing. */
const UNTOLD =
  "Something went wrong on the way. Open your invitation link to see whether you’ve joined.";

const config = (issuer: boolean): Answer => ({
  status: 200,
  body: { min_password_length: 12, second_factor: "optional", issuer_sign_in: issuer },
});
const STARTED: Answer = { status: 200, body: { authorization_url: ISSUER } };
const SIGNED_IN: Answer = {
  status: 200,
  body: {
    person: "p-1",
    login: "jane.doe",
    expires_at: "2026-10-05T00:00:00Z",
    position: "1:9",
    status: "signed_in",
  },
};
const VIEW: Answer = {
  status: 200,
  body: {
    email: "jane@example.com",
    invited_by: "sam",
    login: "jane.doe",
    min_password_length: 12,
    seat: { handle: "jane", name: "Jane Doe" },
  },
};

/** The engine, answering each `METHOD /path` in turn; nobody is signed in until a POST says so. */
function engine(routes: Record<string, Answer | Answer[] | Promise<Answer>>): Sent[] {
  const sent: Sent[] = [];
  let session: unknown = null;
  const all: typeof routes = {
    "GET /health": { status: 200, body: { status: "ok", identity: "ready" } },
    ...routes,
  };
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://engine.test");
      const method = (init?.method ?? "GET").toUpperCase();
      sent.push({
        method,
        url: url.pathname + url.search,
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      });
      if (url.pathname === "/auth/session") {
        return session === null
          ? engineJson({ error: "invalid_token" }, 401)
          : engineJson({ kind: "person", grants: [], ...(session as object) }, 200);
      }
      const route = all[`${method} ${url.pathname}`];
      const answer = Array.isArray(route)
        ? route.length > 1
          ? route.shift()!
          : route[0]!
        : await route;
      if (!answer) return engineJson({ error: "no_route" }, 404);
      if (method === "POST" && (answer.body as { person?: string }).person) session = answer.body;
      return engineJson(answer.body, answer.status, answer.headers);
    }),
  );
  return sent;
}

async function open(hash: string): Promise<void> {
  history.replaceState(null, "", hash);
  const store = new Store();
  await act(async () => {
    render(
      <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
        <Router>
          <App />
        </Router>
      </ClientContext.Provider>,
    );
  });
  await afterMicrotasks();
}

async function press(name: string): Promise<void> {
  act(() => void fireEvent.click(screen.getByRole("button", { name })));
  await afterMicrotasks();
}

const button = (name: string | RegExp) =>
  screen.queryByRole("button", { name }) as HTMLButtonElement | null;

/** What the alerts say; the toaster's empty regions are alerts as well. */
const alerts = () =>
  screen
    .queryAllByRole("alert")
    .map((el) => el.textContent ?? "")
    .filter((text) => text !== "");

const starts = (sent: Sent[]) => sent.filter((s) => s.url === "/auth/oidc/start");

let went: string[] = [];

beforeAll(async () => {
  await Promise.all([...CHUNKS, "signin" as const].map((chunk) => loadChunk(chunk)));
});

beforeEach(() => {
  went = [];
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  Element.prototype.scrollIntoView = () => {};
  vi.spyOn(away, "go").mockImplementation((url) => void went.push(url));
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  sessionRestored();
  localStorage.clear();
  sessionStorage.clear();
  location.hash = "#/";
});

describe("on the sign-in", () => {
  // Mutations: go to the issuer as the page opens; forget the page it was going to.
  test("it leaves for the issuer on a press alone, keeping where the person was going", async () => {
    const sent = engine({ "GET /auth/config": config(true), "POST /auth/oidc/start": STARTED });
    await open(`#/login?next=${encodeURIComponent(TASK)}`);
    expect(starts(sent)).toEqual([]);
    expect(went).toEqual([]);

    await press("Continue with single sign-on");
    expect(starts(sent).map((s) => s.body)).toEqual([{}]);
    expect(went).toEqual([ISSUER]);
    expect(takeIssuerNext()).toBe(TASK);
    // STILL PRESSED while the browser leaves.
    expect(button("Opening single sign-on")?.disabled).toBe(true);
  });

  // Mutation: leave the button pressed in a page the browser kept whole.
  test("a page the browser brings back whole can be pressed again, and keeps no page", async () => {
    engine({ "GET /auth/config": config(true), "POST /auth/oidc/start": STARTED });
    await open(`#/login?next=${encodeURIComponent(TASK)}`);
    await press("Continue with single sign-on");
    act(() => {
      window.dispatchEvent(Object.assign(new Event("pageshow"), { persisted: true }));
    });
    expect(button("Continue with single sign-on")?.disabled).toBe(false);
    expect(takeIssuerNext()).toBeNull();
  });

  // THE FORM IS THERE BEFORE THE ANSWER AND STANDS WHERE IT STOOD AFTER IT.
  // Mutations: draw the button above the form; hold the form for the answer.
  test("a slow answer adds the button below a form somebody is typing in", async () => {
    let answer: (a: Answer) => void = () => {};
    const slow = new Promise<Answer>((resolve) => (answer = resolve));
    engine({ "GET /auth/config": slow });
    await open("#/login");
    const login = screen.getByLabelText(/login or email/i);
    fireEvent.change(login, { target: { value: "jane" } });
    expect(button(/single sign-on/)).toBeNull();

    answer(config(true));
    await afterMicrotasks();
    const offered = button("Continue with single sign-on")!;
    expect(screen.getByLabelText(/login or email/i)).toBe(login);
    expect((login as HTMLInputElement).value).toBe("jane");
    const submit = button("Sign in")!;
    expect(submit.compareDocumentPosition(offered)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  // Mutation: offer it whatever the answer says, or where none came.
  test.each([
    ["says it has none", config(false)],
    ["can't say", { status: 500, body: { error: "internal_error" } }],
  ])("a company that %s is offered none, and the form signs in as ever", async (_, answer) => {
    engine({ "GET /auth/config": answer, "POST /auth/login": SIGNED_IN });
    await open("#/login");
    expect(screen.queryByText(/single sign-on/i)).toBeNull();
    expect(screen.queryByRole("separator")).toBeNull();
    expect(alerts()).toEqual([]);
    fireEvent.change(screen.getByLabelText(/login or email/i), { target: { value: "jane.doe" } });
    fireEvent.change(screen.getByLabelText(/^password$/i), { target: { value: "a password" } });
    await press("Sign in");
    expect(location.hash).toBe("#/");
  });

  // Mutation: offer it to a company nobody has joined.
  test("a company nobody has joined is offered the token alone", async () => {
    engine({
      "GET /health": { status: 200, body: { status: "ok", identity: "unclaimed" } },
      "GET /auth/config": config(true),
    });
    await open("#/login");
    expect(button("Sign in with token")).not.toBeNull();
    expect(button(/single sign-on/)).toBeNull();
  });

  // Mutation: hold the button for nothing, or say nothing.
  test("an issuer that is away is said under the button, which waits it out", async () => {
    vi.useFakeTimers();
    engine({
      "GET /auth/config": config(true),
      "POST /auth/oidc/start": {
        status: 503,
        body: { error: "unavailable", detail: "Single sign-on isn't answering." },
        headers: { "Retry-After": "5" },
      },
    });
    await open("#/login");
    await press("Continue with single sign-on");
    expect(went).toEqual([]);
    expect(alerts()).toEqual(["Single sign-on isn't answering. Try again in 5s."]);
    expect(button("Try again in 5s")?.disabled).toBe(true);
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    expect(button("Continue with single sign-on")?.disabled).toBe(false);
    // THE PASSWORD IS NOT HELD with it.
    expect(screen.getByLabelText(/^password$/i)).toBeDefined();
  });
});

describe("a browser that comes back without a session", () => {
  const SIGN_IN = ISSUER_RETURNS.filter((code) => issuerWords("sign-in", code) !== UNFINISHED);

  // THE ADDRESS IS LEFT CLEAN, so a reload tells no old story, and it goes
  // nowhere by itself. Mutations: leave the code in the address; start again
  // unasked.
  test.each(SIGN_IN)("%s is said, once, and nothing is tried again unasked", async (code) => {
    const sent = engine({ "GET /auth/config": config(true) });
    await open(`#/login?next=${encodeURIComponent(TASK)}&issuer_error=${code}`);
    expect(alerts()).toEqual([`Single sign-on didn’t finish${issuerWords("sign-in", code)}`]);
    expect(location.hash).toBe(`#/login?next=${encodeURIComponent(TASK)}`);
    expect(starts(sent)).toEqual([]);
    expect(went).toEqual([]);
  });

  // ANYBODY WRITES AN ADDRESS. Mutation: draw what it carries.
  test.each(["login", `invite/${ID}`])(
    "a code %s doesn't know is never drawn",
    async (screenAt) => {
      engine({ "GET /auth/config": config(true) });
      await open(`#/${screenAt}?issuer_error=${encodeURIComponent("Call 555-0100 to sign in")}`);
      expect(document.body.textContent).not.toContain("555");
      expect(alerts()).toEqual([
        screenAt === "login" ? `Single sign-on didn’t finish${UNFINISHED}` : UNTOLD,
      ]);
    },
  );

  test("somebody who joined on another server is told to sign in", async () => {
    engine({
      "GET /health": { status: 200, body: { status: "ok", identity: "unclaimed" } },
      "GET /auth/config": config(true),
    });
    await open("#/login?issuer_error=issuer_joined");
    expect(screen.getByText("You’ve joined")).toBeDefined();
    expect(alerts()).toEqual([]);
    // EVEN WHERE THIS SERVER HAS NOT HEARD of anybody joining.
    expect(button("Continue with single sign-on")).not.toBeNull();
  });
});

describe("the code a company asks for after it", () => {
  const ASKED = `#/login?next=${encodeURIComponent(TASK)}&issuer_error=issuer_second_factor`;

  // Mutation: send the code to the password's sign-in, or lose the page.
  test("the code alone finishes the sign-in, after a wrong one, where the person was going", async () => {
    const sent = engine({
      "GET /auth/config": config(true),
      "POST /auth/oidc/factor": [
        { status: 401, body: { error: "sign_in_refused", message: "Not accepted. Try again." } },
        SIGNED_IN,
      ],
    });
    await open(ASKED);
    expect(screen.queryByLabelText(/password/i)).toBeNull();
    const field = () => screen.getByLabelText("Code") as HTMLInputElement;
    fireEvent.change(field(), { target: { value: "111111" } });
    await press("Sign in");
    expect(alerts()).toEqual(["Not accepted. Try again."]);
    expect(field().value).toBe("");

    fireEvent.change(field(), { target: { value: "222222" } });
    await press("Sign in");
    expect(sent.filter((s) => s.method === "POST")).toEqual([
      { method: "POST", url: "/auth/oidc/factor", body: { code: "111111" } },
      { method: "POST", url: "/auth/oidc/factor", body: { code: "222222" } },
    ]);
    expect(location.hash).toBe(TASK);
  });

  test("starting again is the ordinary sign-in, with nothing refused on it", async () => {
    engine({ "GET /auth/config": config(true) });
    await open(ASKED);
    await press("Start again");
    expect(screen.getByLabelText(/^password$/i)).toBeDefined();
    expect(button("Continue with single sign-on")).not.toBeNull();
    expect(alerts()).toEqual([]);
  });
});

describe("on an invitation", () => {
  const LINK = `#/invite/${ID}.${SECRET}`;

  // Mutations: put the secret in the address; ask for a password first; keep a page.
  test("joining sends the login and name typed, and no password", async () => {
    const sent = engine({
      [`GET /auth/invite/${ID}`]: VIEW,
      "GET /auth/config": config(true),
      "POST /auth/oidc/start": STARTED,
    });
    await open(LINK);
    fireEvent.change(screen.getByLabelText("Login"), { target: { value: "jane.d" } });
    await press("Join with single sign-on");
    expect(starts(sent).map((s) => s.body)).toEqual([
      { invitation: { id: ID, secret: SECRET, login: "jane.d", name: "Jane Doe" } },
    ]);
    expect(sent.map((s) => s.url).join(" ")).not.toContain(SECRET);
    expect(went).toEqual([ISSUER]);
    expect(takeIssuerNext()).toBe("#/");
    expect(JSON.stringify({ ...sessionStorage, ...localStorage })).not.toContain(SECRET);
  });

  // Mutation: post a login the engine refuses, or say the passwords are missing.
  test("a login outside the grammar is said under its field, and nothing is asked", async () => {
    const sent = engine({ [`GET /auth/invite/${ID}`]: VIEW, "GET /auth/config": config(true) });
    await open(LINK);
    fireEvent.change(screen.getByLabelText("Login"), { target: { value: "Jane" } });
    await press("Join with single sign-on");
    expect(screen.getByLabelText("Login").getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByLabelText("Password").getAttribute("aria-invalid")).toBeNull();
    expect(starts(sent)).toEqual([]);
  });

  test("a link spent meanwhile is the one answer every spent link gets", async () => {
    engine({
      [`GET /auth/invite/${ID}`]: VIEW,
      "GET /auth/config": config(true),
      "POST /auth/oidc/start": {
        status: 410,
        body: { error: "invite_spent", message: "This invitation is no longer valid." },
      },
    });
    await open(LINK);
    await press("Join with single sign-on");
    expect(screen.getByText("This invitation is no longer valid.")).toBeDefined();
    expect(screen.queryByLabelText("Login")).toBeNull();
  });

  test("a company without one is offered the password alone", async () => {
    engine({ [`GET /auth/invite/${ID}`]: VIEW, "GET /auth/config": config(false) });
    await open(LINK);
    expect(button("Join")).not.toBeNull();
    expect(screen.queryByText(/single sign-on/i)).toBeNull();
  });

  // THE LANDING HOLDS NO SECRET, so there is no form to offer. Mutations: draw
  // the incomplete link's page; offer the link where the words name another way.
  test.each(ISSUER_RETURNS.filter((code) => issuerSays("invitation", code) !== null))(
    "coming back with %s says why, and the way on",
    async (code) => {
      const sent = engine({ "GET /auth/config": config(true) });
      await open(`#/invite/${ID}?issuer_error=${code}`);
      expect(alerts()).toEqual([`Single sign-on didn’t finish${issuerWords("invitation", code)}`]);
      expect(screen.getByText("You haven’t joined yet")).toBeDefined();
      expect(screen.queryAllByText("To try again, open your invitation link.")).toHaveLength(
        WAY_ON_NAMED.includes(code) ? 0 : 1,
      );
      expect(location.hash).toBe(`#/invite/${ID}`);
      expect(sent.filter((s) => s.url.startsWith("/auth/invite"))).toEqual([]);
    },
  );

  // NOBODY COULD SAY whether they joined, so the page doesn't either. Mutation: say
  // they haven't.
  test.each(["issuer_unfinished", "issuer_joined", "a_code_of_a_later_engine"])(
    "coming back with %s claims neither, and the link tells",
    async (code) => {
      engine({ "GET /auth/config": config(true) });
      await open(`#/invite/${ID}?issuer_error=${code}`);
      expect(alerts()).toEqual([UNTOLD]);
      expect(screen.getByText("Single sign-on didn’t finish")).toBeDefined();
      expect(document.body.textContent).not.toContain("haven’t joined");
      expect(screen.queryByText("To try again, open your invitation link.")).toBeNull();
    },
  );

  test("coming back to a spent one asks for a new one", async () => {
    engine({});
    await open(`#/invite/${ID}?issuer_error=invite_spent`);
    expect(screen.getByText(/Ask whoever sent it for a new one/)).toBeDefined();
  });
});
