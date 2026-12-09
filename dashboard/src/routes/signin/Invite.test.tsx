/**
 * `#/invite/<id>.<secret>`: the link the engine mints lands on a screen that
 * joins the person, and the secret never reaches a URL on the way.
 *
 * Every link `crewlet iam invite` and `POST /iam/invitations` print points
 * here; before this screen existed it landed on Not Found, and nobody could
 * join from a browser at all.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from "vitest";
import { CHUNKS, loadChunk } from "~/app/lazyScreen.ts";
import { App } from "~/app/App.tsx";
import { Router } from "~/app/router.tsx";
import { INVITE_SECRET_HEADER } from "~/contract/identity.ts";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, needSession, Store, sessionRestored } from "~/protocol/index.ts";
import { parseLink } from "./link.ts";
import { afterMicrotasks } from "~/test/settle.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { goToIssuer } from "~/lib/issuer.ts";

// LEAVING FOR THE ISSUER IS A NAVIGATION no test document performs: watched.
vi.mock("~/lib/issuer.ts", async (original) => ({
  ...(await original<typeof import("~/lib/issuer.ts")>()),
  goToIssuer: vi.fn(),
}));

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
type Answer = { status: number; body: unknown; gateway?: boolean };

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
        : engineJson(answer.body, answer.status);
    }),
  );
  return sent;
}

const ID = "0192e7a0-1c2b-7d3e-8f40-5a6b7c8d9e0f";
const SECRET = "c2VjcmV0LXRoYXQtaXMtdGhlLWxpbmtz";
const PATH = `/auth/invite/${ID}`;

const VIEW: Answer = {
  status: 200,
  body: {
    email: "jane.doe@example.com",
    invited_by: "ana.founder",
    login: "jane.doe",
    min_password_length: 12,
    password: true,
    issuer_sign_in: false,
    seat: { handle: "jane", name: "Jane Doe" },
  },
};

const SPENT: Answer = {
  status: 410,
  body: {
    error: "invite_spent",
    message: "This invitation is no longer valid. Ask whoever sent it for a new one.",
  },
};

async function mount(link = `${ID}.${SECRET}`) {
  location.hash = `#/invite/${link}`;
  const store = new Store();
  const socket = new LiveSocket(store);
  // THE FRAME'S DIAL (`start`), for the session it reads once the redemption
  // lands; `reconnect` is nothing a redemption may call.
  const dial = vi.spyOn(socket, "start");
  const reconnect = vi.spyOn(socket, "reconnect");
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
  return { dial, reconnect };
}

function type(label: RegExp | string, value: string) {
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
}

function alerts(): string[] {
  return screen
    .queryAllByRole("alert")
    .map((el) => el.textContent ?? "")
    .filter((text) => text !== "");
}

// THE SIGN-IN SCREENS ARE A CHUNK OF THEIR OWN (`app/lazyScreen.ts`), and so is
// every workspace a finished sign-in lands on. This suite asserts what is drawn
// and where a reader is sent, not how long a cold `import()` takes under a
// test transformer — so every chunk is in before a case starts.
beforeAll(async () => {
  await Promise.all([...CHUNKS, "signin" as const].map((chunk) => loadChunk(chunk)));
});

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  Element.prototype.scrollIntoView = () => {};
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sessionRestored();
  location.hash = "#/";
});

describe("reading the link", () => {
  test("the two halves are split at the dot that joins them", () => {
    expect(parseLink(`${ID}.${SECRET}`)).toEqual({ id: ID, secret: SECRET });
    // THE CONTROL: a link a mail client cut short is not a link.
    expect(parseLink(ID)).toBeNull();
    expect(parseLink(`${ID}.`)).toBeNull();
    expect(parseLink(`.${SECRET}`)).toBeNull();
  });

  test("the view is asked with the secret beside the id, and never in a URL", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");

    const view = sent.find((s) => s.url.includes("/auth/invite/"));
    expect(view?.method).toBe("GET");
    expect(view?.headers[INVITE_SECRET_HEADER]).toBe(SECRET);
    for (const request of sent) expect(request.url).not.toContain(SECRET);
  });

  test("a link cut short says so, and asks the engine nothing", async () => {
    const sent = engine({});
    await mount(ID);
    expect(screen.getByText("Copy the whole link.")).toBeDefined();
    // NOT A DEAD END: the page offers the sign-in.
    expect(screen.getByRole("button", { name: "Go to sign in" })).toBeDefined();
    expect(sent.filter((s) => s.url.includes("/auth/invite/"))).toEqual([]);
  });
});

describe("what the screen shows before anything is spent", () => {
  test("who it is for, who sent it, the seat it binds, and the login it proposes", async () => {
    engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    expect((await screen.findByLabelText("Login")) as HTMLInputElement).toHaveProperty(
      "value",
      "jane.doe",
    );
    expect(screen.getByText("jane.doe@example.com")).toBeDefined();
    expect(screen.getByText("ana.founder")).toBeDefined();
    expect(screen.getByText("Jane Doe")).toBeDefined();
    expect(screen.getByText(/At least 12 characters/)).toBeDefined();
    // THE SEAT ALREADY NAMES THE PERSON, so their name starts filled in.
    expect((screen.getByLabelText(/^Your name/) as HTMLInputElement).value).toBe("Jane Doe");
  });

  // REDEEMING ENDS THE SESSION THIS BROWSER HOLDS, so the form says whose it
  // is before Join is pressed. The CONTROL is the view above, which names no
  // session and draws no notice.
  test("a browser already signed in as somebody else is told joining signs them out", async () => {
    engine({
      [`GET ${PATH}`]: {
        status: 200,
        body: { ...(VIEW.body as object), signed_in_as: "dave.lee" },
      },
    });
    await mount();
    await screen.findByLabelText("Login");
    expect(screen.getByText("dave.lee")).toBeDefined();
    expect(screen.getByText(/Joining signs you out first/)).toBeDefined();
  });

  // EVERY INVITATION NAMES A SEAT, and a redemption is refused when the chart
  // no longer holds it as a human seat, which the view says with a seat that
  // has no handle. So no form is offered: filling it in could only end in the
  // refusal, and the one next step is the sign-in. A view with no seat at all is not one the engine sends
  // (a link naming none is the dead link's 410), and it is warned the same
  // rather than offered as a seat. The CONTROL is the view above, which names
  // a seat and draws no warning. Mutation: draw the warning only for a seat
  // with no handle, and a view carrying none promises nothing and warns
  // nothing.
  test.each([
    ["names a seat the chart no longer holds", { seat: {} }],
    ["names no seat at all", { seat: undefined }],
  ])("a link that %s says so and offers no form", async (_, seat) => {
    engine({ [`GET ${PATH}`]: { status: 200, body: { ...(VIEW.body as object), ...seat } } });
    await mount();
    await screen.findByText("This invitation’s seat was removed. Ask for a new one.");
    expect(screen.queryByLabelText("Login")).toBeNull();
    expect(screen.queryByLabelText("Password")).toBeNull();
    expect(screen.getByRole("button", { name: "Sign in" })).toBeDefined();
    expect(screen.queryByText(/You’ll join as/)).toBeNull();
  });

  test("a link naming a seat says the person will hold it, and warns nothing", async () => {
    engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");
    expect(screen.getByText(/You’ll join as/)).toBeDefined();
    expect(screen.queryByText(/seat was removed/)).toBeNull();
  });

  test("a browser signed in as nobody is told nothing about a session", async () => {
    engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");
    expect(screen.queryByText(/Joining signs you out first/)).toBeNull();
  });

  // ONE ANSWER for redeemed, withdrawn, expired and a wrong secret — in the
  // engine's own words, and with no form to fill in for nothing.
  test("a link that no longer works is one answer, with nothing to fill in", async () => {
    engine({ [`GET ${PATH}`]: SPENT });
    await mount();
    expect(
      await screen.findByText(
        "This invitation is no longer valid. Ask whoever sent it for a new one.",
      ),
    ).toBeDefined();
    expect(screen.queryByLabelText("Password")).toBeNull();
  });

  // SPENT ON THE ENGINE'S WORD ALONE ([RestError.unanswered]): a 410 something
  // in front of it wrote says nothing of the invitation, and its sentence is
  // not the engine's. Mutation: read the status alone, as the screen did, and
  // the gateway's 410 says the invitation is spent, in the gateway's words.
  test("a 410 something in front of the engine wrote is no spent invitation", async () => {
    engine({ [`GET ${PATH}`]: { ...SPENT, gateway: true } });
    await mount();
    expect(
      await screen.findByText(/^Something in front of the engine answered 410\./),
    ).toBeDefined();
    expect(screen.queryByText(/no longer valid/)).toBeNull();
    // NOTHING WAS DECIDED ABOUT THE INVITATION, so it may be read again.
    expect(screen.getByRole("button", { name: "Try again" })).toBeDefined();
  });

  // NOTHING WAS DECIDED about a link the engine could not read, so the screen
  // must not tell somebody to go and ask for a new one.
  test("an engine that could not read it says so, and offers to ask again", async () => {
    engine({
      [`GET ${PATH}`]: [
        {
          status: 503,
          body: { error: "identity_unavailable", message: "This node cannot tell who you are." },
        },
        VIEW,
      ],
    });
    await mount();
    const again = await screen.findByRole("button", { name: "Try again" });
    expect(alerts().join(" ")).toContain("Not used. Try again.");
    fireEvent.click(again);
    expect(await screen.findByLabelText("Login")).toBeDefined();
  });
});

describe("redeeming it", () => {
  test("a password under the floor is refused here, and nothing is posted", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");
    type("Password", "too-short");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    expect(await screen.findByText("Use at least 12 characters (this has 9).")).toBeDefined();
    expect(sent.filter((s) => s.method === "POST")).toEqual([]);
  });

  // THE ENGINE'S GRAMMAR, said under the field before anything is posted:
  // somebody who types their own name used to get the domain's refusal at the
  // foot of the form. The CONTROL is the redemption below, whose proposed
  // login fits and is posted.
  test("a login outside the grammar is refused under the field, and nothing is posted", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");
    type("Login", "Frank");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    expect(await screen.findByText("Use lowercase letters only.")).toBeDefined();
    expect(sent.filter((s) => s.method === "POST")).toEqual([]);
  });

  // TYPED TWICE, because a slip in the only copy is an account its owner
  // cannot sign in to. The CONTROL is the next case, the same password typed
  // the same way twice, which is posted.
  test("a password typed differently the second time is refused here, and nothing is posted", async () => {
    const sent = engine({ [`GET ${PATH}`]: VIEW });
    await mount();
    await screen.findByLabelText("Login");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery stable");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    expect(await screen.findByText("The passwords don’t match.")).toBeDefined();
    expect(sent.filter((s) => s.method === "POST")).toEqual([]);
  });

  test("it posts the secret in the body and lands on the Inbox, signed in", async () => {
    const sent = engine({
      [`GET ${PATH}`]: VIEW,
      [`POST ${PATH}`]: {
        status: 200,
        body: {
          person: "p-1",
          login: "jane.doe",
          seat: "jane",
          expires_at: "2026-10-05T00:00:00Z",
          position: "1:9",
          status: "signed_in",
        },
      },
      "GET /auth/session": {
        status: 200,
        body: {
          person: "p-1",
          login: "jane.doe",
          kind: "person",
          grants: [],
          status: "signed_in",
        },
      },
    });
    const { dial, reconnect } = await mount();
    await screen.findByLabelText("Login");
    type(/your name/i, "Jane Doe");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    await waitFor(() => expect(location.hash).toBe("#/"));
    // THE FRAME DIALS, for the session it read; the redemption dials nothing.
    await waitFor(() => expect(dial).toHaveBeenCalled());
    expect(reconnect).not.toHaveBeenCalled();
    const redeem = sent.find((s) => s.method === "POST");
    expect(redeem?.body).toEqual({
      secret: SECRET,
      login: "jane.doe",
      name: "Jane Doe",
      password: "correct horse battery staple",
    });
    expect(redeem?.url).not.toContain(SECRET);
  });

  test("a login somebody holds is said in the engine's words, and the form is kept", async () => {
    engine({
      [`GET ${PATH}`]: VIEW,
      [`POST ${PATH}`]: {
        status: 409,
        body: { error: "bad_params", detail: "That login is already taken. Choose another." },
      },
    });
    await mount();
    await screen.findByLabelText("Login");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    await waitFor(() => expect(alerts()).toContain("That login is already taken. Choose another."));
    expect((screen.getByLabelText("Password") as HTMLInputElement).value).toBe(
      "correct horse battery staple",
    );
  });

  test("a link spent between the view and the post becomes the one answer", async () => {
    engine({ [`GET ${PATH}`]: VIEW, [`POST ${PATH}`]: SPENT });
    await mount();
    await screen.findByLabelText("Login");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));
    expect(
      await screen.findByText(
        "This invitation is no longer valid. Ask whoever sent it for a new one.",
      ),
    ).toBeDefined();
  });

  test("a deployment that requires a second factor goes on to enrol it", async () => {
    engine({
      [`GET ${PATH}`]: VIEW,
      [`POST ${PATH}`]: {
        status: 200,
        body: {
          person: "p-1",
          login: "jane.doe",
          expires_at: "2026-10-05T00:00:00Z",
          position: "1:9",
          status: "second_factor_enrolment_required",
        },
      },
      "POST /auth/totp": { status: 200, body: { secret: "JBSWY3DPEHPK3PXP", uri: "otpauth://x" } },
    });
    const { dial, reconnect } = await mount();
    await screen.findByLabelText("Login");
    // THE REAL BROWSER'S STATE: the socket's refusal probe records that
    // nobody is signed in on every load of this screen. This suite's socket
    // never dials, so the need is set as the probe would set it — and with it
    // in place the enrolment was sent straight back to the sign-in form.
    needSession("sign_in");
    type("Password", "correct horse battery staple");
    type("Confirm password", "correct horse battery staple");
    fireEvent.click(screen.getByRole("button", { name: "Join" }));

    const enrol = `#/enrol?next=${encodeURIComponent("#/")}`;
    await waitFor(() => expect(location.hash).toBe(enrol));
    // AND IT STAYS THERE once the frame has followed the need.
    await screen.findByText("Set up two-step verification");
    await afterMicrotasks();
    expect(location.hash).toBe(enrol);
    expect(dial).not.toHaveBeenCalled();
    expect(reconnect).not.toHaveBeenCalled();
  });
});

describe("joining through single sign-on", () => {
  const ISSUER_ONLY: Answer = {
    status: 200,
    body: { ...(VIEW.body as object), password: false, issuer_sign_in: true },
  };
  const AUTHORIZE = "https://id.example.com/authorize?state=s";

  // AN INVITATION THE COMPANY JOINS THROUGH ITS ISSUER asks no password: the
  // login and name are chosen, the page says where the person is going, and
  // the press sends the engine the link's two halves beside them before it
  // leaves for the address the engine answered. Mutation: draw the password
  // fields whatever the view says and the first assertion fails.
  test("issuer-only: no password, and the press leaves with the form's choices", async () => {
    const sent = engine({
      [`GET ${PATH}`]: ISSUER_ONLY,
      "POST /auth/oidc/start": { status: 200, body: { authorization_url: AUTHORIZE } },
    });
    await mount();
    await screen.findByLabelText("Login");

    expect(screen.queryByLabelText(/^Password/)).toBeNull();
    expect(screen.getByText(/single sign-on page as/)).toBeDefined();
    type("Login", "jane.d");
    fireEvent.click(screen.getByRole("button", { name: "Join with single sign-on" }));
    await afterMicrotasks();

    const start = sent.find((s) => s.url.endsWith("/auth/oidc/start"));
    expect(start?.body).toEqual({
      invitation: { id: ID, secret: SECRET, login: "jane.d", name: "Jane Doe" },
    });
    expect(goToIssuer).toHaveBeenCalledWith(AUTHORIZE);
    for (const request of sent) expect(request.url).not.toContain(SECRET);
  });

  // A LOGIN SOMEBODY HOLDS is said before the person leaves, in the
  // engine's words, and nothing leaves.
  test("a taken login is said before anybody leaves for single sign-on", async () => {
    engine({
      [`GET ${PATH}`]: ISSUER_ONLY,
      "POST /auth/oidc/start": {
        status: 409,
        body: { error: "bad_params", detail: "That login is already taken. Choose another." },
      },
    });
    await mount();
    await screen.findByLabelText("Login");
    fireEvent.click(screen.getByRole("button", { name: "Join with single sign-on" }));
    await afterMicrotasks();

    expect(alerts().join(" ")).toContain("already taken");
    expect(goToIssuer).not.toHaveBeenCalled();
  });

  // BOTH WAYS where the company lets this person set a password: single
  // sign-on first, the password behind its own disclosure.
  test("both ways: single sign-on first, the password folded beside it", async () => {
    engine({
      [`GET ${PATH}`]: {
        status: 200,
        body: { ...(VIEW.body as object), password: true, issuer_sign_in: true },
      },
    });
    await mount();
    await screen.findByLabelText("Login");

    const sso = screen.getByRole("button", { name: "Join with single sign-on" });
    const fold = screen.getByRole("button", { name: /Join with a password instead/ });
    expect(sso.getAttribute("type")).toBe("submit");
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    // OPENED, the password joins: the form's submit is the password's Join.
    fireEvent.click(fold);
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    expect(sso.getAttribute("type")).toBe("button");
    expect(screen.getByRole("button", { name: "Join" }).getAttribute("type")).toBe("submit");
  });
});
