/**
 * `#/enrol`: the second factor a deployment requires before anything else,
 * enrolled in the engine's two legs, with the first recovery codes shown the
 * once the engine answers them.
 *
 * Without this screen every password or invitation session on such a
 * deployment is refused every route but three, and the only way on was a
 * terminal.
 */

import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from "vitest";
import { CHUNKS, loadChunk } from "~/app/lazyScreen.ts";
import { App } from "~/app/App.tsx";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import {
  LiveSocket,
  Store,
  currentSessionNeed,
  needSession,
  sessionRestored,
} from "~/protocol/index.ts";
import { scan } from "~/test/qr.ts";
import { groupedKey } from "./SecondFactor.tsx";
import { engineJson } from "~/test/engineAnswer.ts";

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
  path: string;
  body: unknown;
}

type Answer = { status: number; body: unknown };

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
        path: url.pathname,
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      });
      const queue = queues.get(`${method} ${url.pathname}`);
      const answer = queue && (queue.length > 1 ? queue.shift()! : queue[0]!);
      // EVERY ANSWER THE ENGINE'S, under its mark (`test/engineAnswer.ts`).
      if (!answer) return engineJson({ error: "no_route" }, 404);
      return engineJson(answer.body, answer.status);
    }),
  );
  return sent;
}

const SEED: Answer = {
  status: 200,
  body: {
    secret: "JBSWY3DPEHPK3PXPJBSWY3DP",
    uri: "otpauth://totp/crewlet.example.com:jane.doe?secret=JBSWY3DPEHPK3PXPJBSWY3DP",
  },
};
const ENROLLED: Answer = {
  status: 200,
  body: {
    status: "enrolled",
    session: {
      person: "p-1",
      login: "jane.doe",
      expires_at: "2026-10-05T00:00:00Z",
      position: "1:12",
      status: "signed_in",
    },
  },
};
const CODES = ["a1b2-c3d4", "e5f6-g7h8", "i9j0-k1l2"];
const NEXT = "#/admin/config";

async function mount() {
  location.hash = `#/enrol?next=${encodeURIComponent(NEXT)}`;
  const store = new Store();
  const socket = new LiveSocket(store);
  // THE FRAME'S DIAL (`start`), for the whole session it reads once the
  // enrolment lands; `reconnect` is nothing an enrolment may call.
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

function alerts(): string[] {
  return screen
    .queryAllByRole("alert")
    .map((el) => el.textContent ?? "")
    .filter((text) => text !== "");
}

async function confirmCode(code: string) {
  fireEvent.change(await screen.findByLabelText(/^code from the app/i), {
    target: { value: code },
  });
  fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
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

describe("enrolling", () => {
  test("the seed is drawn to scan, with the key to type and the link to open, and the code goes back with it", async () => {
    const sent = engine({
      "POST /auth/totp": [SEED, ENROLLED],
      "POST /auth/totp/recovery": {
        status: 200,
        body: { codes: CODES },
      },
    });
    await mount();

    expect(await screen.findByText(groupedKey("JBSWY3DPEHPK3PXPJBSWY3DP"))).toBeDefined();
    expect(screen.getByRole("link", { name: "Open it in your app" }).getAttribute("href")).toBe(
      (SEED.body as { uri: string }).uri,
    );
    // THE SAME URI, drawn to scan and read back by a decoder.
    expect(scan(screen.getByRole("img", { name: "QR code for your authenticator app" }))).toBe(
      (SEED.body as { uri: string }).uri,
    );
    // THE FIRST LEG STORES NOTHING and sends nothing but the ask.
    expect(sent[0]).toEqual({ method: "POST", path: "/auth/totp", body: {} });

    await confirmCode("123456");
    await screen.findByText(CODES[0]!);
    expect(sent[1]).toEqual({
      method: "POST",
      path: "/auth/totp",
      body: { secret: "JBSWY3DPEHPK3PXPJBSWY3DP", code: "123456" },
    });
  });

  test("the first recovery codes are issued unasked, shown once, and then the reader goes on", async () => {
    const sent = engine({
      "POST /auth/totp": [SEED, ENROLLED],
      "POST /auth/totp/recovery": { status: 200, body: { codes: CODES } },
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
    needSession("second_factor");
    await confirmCode("123456");

    for (const code of CODES) expect(await screen.findByText(code)).toBeDefined();
    expect(sent.filter((s) => s.path === "/auth/totp/recovery")).toHaveLength(1);

    fireEvent.click(screen.getByRole("button", { name: "I’ve saved them" }));
    await waitFor(() => expect(location.hash).toBe(NEXT));
    // THE SOCKET WAS REFUSED under the restricted session, and the frame
    // the reader lands in dials it under the whole one; and the need that
    // sent the reader here is answered.
    await waitFor(() => expect(dial).toHaveBeenCalled());
    expect(reconnect).not.toHaveBeenCalled();
    expect(currentSessionNeed()).toBeNull();
  });

  test("a code that does not match says what to check, and asks for another", async () => {
    engine({
      "POST /auth/totp": [
        SEED,
        {
          status: 400,
          body: {
            error: "invalid_body",
            detail: "That code doesn’t match.",
            hint: "Check that your authenticator app shows the right account and your device’s clock is correct.",
          },
        },
      ],
    });
    await mount();
    await confirmCode("000000");

    await waitFor(() =>
      expect(alerts()).toContain(
        "That code doesn’t match. Check that your authenticator app shows the right account and your device’s clock is correct.",
      ),
    );
    expect((screen.getByLabelText(/^code from the app/i) as HTMLInputElement).value).toBe("");
  });

  // A PASSWORD NEVER REPLACES A FACTOR: a session that could only enrol,
  // whose person has come to hold one since, is sent to sign in with it.
  test("a factor held since the session opened sends the reader to sign in with it", async () => {
    engine({
      "POST /auth/totp": [
        SEED,
        {
          status: 403,
          body: {
            error: "second_factor_required",
            detail: "this account holds a second factor now",
          },
        },
      ],
    });
    await mount();
    await confirmCode("123456");
    fireEvent.click(await screen.findByRole("button", { name: "Sign in again" }));
    await waitFor(() => expect(location.hash).toBe(`#/login?next=${encodeURIComponent(NEXT)}`));
  });

  // SAVED, AND THE NODE HAS NOT APPLIED IT: the session is still the one that
  // may only enrol, so no codes are asked for on it.
  test("a factor saved with no session sends the reader to sign in with it", async () => {
    const sent = engine({
      "POST /auth/totp": [
        SEED,
        {
          status: 202,
          body: {
            status: "enrolled",
            detail: "Sign in again with a code from your authenticator app.",
          },
        },
      ],
    });
    await mount();
    await confirmCode("123456");
    expect(
      await screen.findByText("Sign in again with a code from your authenticator app."),
    ).toBeDefined();
    expect(sent.filter((s) => s.path === "/auth/totp/recovery")).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Sign in again" }));
    await waitFor(() => expect(location.hash).toBe(`#/login?next=${encodeURIComponent(NEXT)}`));
  });

  test("codes that cannot be issued are said, and the reader may go on without them", async () => {
    engine({
      "POST /auth/totp": [SEED, ENROLLED],
      "POST /auth/totp/recovery": {
        status: 503,
        body: { error: "unavailable", message: "This node cannot answer that right now." },
      },
    });
    await mount();
    await confirmCode("123456");
    fireEvent.click(await screen.findByRole("button", { name: "Skip for now" }));
    await waitFor(() => expect(location.hash).toBe(NEXT));
  });
});
