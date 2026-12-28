/**
 * The one step-up ceremony, as a person meets it: a save refused for a
 * fresher proof asks for the password, and then the save goes through — the
 * same request, with nothing retyped.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { LayerHost } from "@crewlethq/ui";
import { StepUpHost } from "./StepUp.tsx";
import { Router } from "./router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import {
  LiveSocket,
  RestError,
  Store,
  confirmStepUp,
  currentSessionNeed,
  rest,
  sessionRestored,
} from "~/protocol/index.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

class InertWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 3;
  readyState = InertWebSocket.CONNECTING;
  send(): void {}
  close(): void {}
}

/** The engine's answer, under its mark, unless `unmarked`: something in front of it. */
type Answer = { status: number; body: unknown; unmarked?: boolean };

interface Sent {
  path: string;
  body: unknown;
}

function engine(routes: Record<string, Answer[]>): Sent[] {
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://engine.test");
      sent.push({
        path: url.pathname,
        body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      });
      const queue = routes[url.pathname] ?? [];
      const answer = queue.length > 1 ? queue.shift()! : queue[0];
      return new Response(JSON.stringify(answer?.body ?? { error: "no_route" }), {
        status: answer?.status ?? 404,
        headers: answer?.unmarked
          ? { "Content-Type": "application/json" }
          : { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  return sent;
}

const refusedFor = (window: string): Answer => ({
  status: 403,
  body: {
    error: "step_up_required",
    message: "Confirm it’s you to do this, then try again.",
    reason: "step_up",
    window,
    grants: [],
  },
});

const STEPPED_UP: Answer = {
  status: 200,
  body: {
    person: "p-1",
    login: "jane.doe",
    expires_at: "2026-10-05T00:00:00Z",
    position: "1:30",
    status: "signed_in",
  },
};

/** What the save the test presses came to: its answer, or its refusal. */
let outcome: unknown;

function Saver() {
  return (
    <button
      type="button"
      onClick={() => {
        rest.put("/secrets/GITHUB_TOKEN", { value: "typed into a form" }).then(
          (answer) => (outcome = answer),
          (err: unknown) => (outcome = err),
        );
      }}
    >
      Save
    </button>
  );
}

function mount() {
  const store = new Store();
  const socket = new LiveSocket(store);
  const reconnect = vi.spyOn(socket, "reconnect");
  render(
    <ClientContext.Provider value={{ store, socket }}>
      <Router>
        <LayerHost>
          <StepUpHost />
          <Saver />
        </LayerHost>
      </Router>
    </ClientContext.Provider>,
  );
  return { reconnect };
}

function alerts(): string[] {
  return screen
    .queryAllByRole("alert")
    .map((el) => el.textContent ?? "")
    .filter((text) => text !== "");
}

async function refuseAndConfirm(password: string) {
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
  fireEvent.change(screen.getByLabelText("Password"), { target: { value: password } });
  fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
  return dialog;
}

beforeEach(() => {
  Object.defineProperty(globalThis, "WebSocket", { writable: true, value: InertWebSocket });
  outcome = undefined;
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sessionRestored();
});

describe("a gesture that needs a fresher proof", () => {
  // THE CONFIRMATION NAMES ITS ACCOUNT for a password manager. A password
  // form with no username field reads to one as a new login it offers to
  // save, and Bitwarden's offer, drawn blank over the top right of the page,
  // took every press on the assistant's drawer beneath it. Mutation: drop the
  // field, or leave it empty.
  test("names the signed-in login in a username field", async () => {
    engine({
      "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
      "/auth/session": [
        { status: 200, body: { person: "p-1", login: "jane.doe", kind: "person" } },
      ],
    });
    mount();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    await waitFor(() => {
      const username = dialog.querySelector<HTMLInputElement>('input[autocomplete="username"]');
      expect(username?.value).toBe("jane.doe");
    });
  });

  // WHO ASKED IS SAID IN THE ONE DIALOG: a confirmation a plan Ask Crewlet
  // works asks for (a key saved for an agent) says so in one line, and one
  // the person's own press asks for says nothing more; Cancel answers no.
  // Mutation: drop the line, and the dialog reads as the person's own press.
  test("says who asked for a confirmation that names it, in one line", async () => {
    engine({});
    mount();
    let asked: Promise<boolean> = Promise.resolve(true);
    act(() => {
      asked = confirmStepUp(
        "Requested by Ask Crewlet to check Growth's own account at Meta Ads Manager",
      );
    });
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    expect(
      within(dialog).getByText(
        "Requested by Ask Crewlet to check Growth's own account at Meta Ads Manager",
      ),
    ).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(await asked).toBe(false);
    act(() => {
      asked = confirmStepUp();
    });
    const own = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    expect(within(own).queryByText(/Requested by/)).toBeNull();
    fireEvent.click(within(own).getByRole("button", { name: "Cancel" }));
    expect(await asked).toBe(false);
  });

  test("asks for the password, and then the same request goes through", async () => {
    const sent = engine({
      "/secrets/GITHUB_TOKEN": [refusedFor("step_up"), { status: 200, body: { stored: true } }],
      "/auth/step-up": [STEPPED_UP],
    });
    const { reconnect } = mount();
    await refuseAndConfirm("correct horse battery staple");

    await waitFor(() => expect(outcome).toEqual({ stored: true }));
    // The dialog goes in a render after the replay's answer is handed back.
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // AND THE DIALOG'S OWN READS, of whether a code is held and of who is
    // signed in, beside them.
    const asked = sent.filter((s) => s.path !== "/iam/credentials" && s.path !== "/auth/session");
    expect(asked.map((s) => s.path)).toEqual([
      "/secrets/GITHUB_TOKEN",
      "/auth/step-up",
      "/secrets/GITHUB_TOKEN",
    ]);
    expect(asked[1]?.body).toEqual({ password: "correct horse battery staple" });
    // THE REPLAY IS THE REQUEST THAT WAS REFUSED, which is what keeps a form.
    expect(asked[2]?.body).toEqual(asked[0]?.body);
    // THE SESSION WAS REPLACED, and NOTHING HERE RE-DIALS the socket opened on
    // the old one: the engine closes it `4401`, and the socket dials again
    // itself once this tab's requests have settled, with the new cookie.
    expect(reconnect).not.toHaveBeenCalled();
  });

  // A PERSON WHO HOLDS AN AUTHENTICATOR IS ASKED FOR ITS CODE, not offered it:
  // the field read "Code (optional)" and a password-only Confirm was refused
  // for the code. Confirm waits for one. A person holding recovery codes alone
  // is offered the field, optional; one holding no second factor is not shown
  // it at all. Mutation: leave the field optional whatever the person holds,
  // or draw it for somebody who can never fill it.
  test.each([
    ["holds an authenticator", [{ method: "totp", revoked: false }], true, true],
    ["holds recovery codes alone", [{ method: "recovery", revoked: false }], false, true],
    ["holds none (the control)", [{ method: "password", revoked: false }], false, false],
  ])(
    "a person who %s is asked for the code accordingly",
    async (_, credentials, required, field) => {
      engine({
        "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
        "/iam/credentials": [{ status: 200, body: { credentials } }],
      });
      mount();
      fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await screen.findByRole("dialog", { name: "Confirm it’s you" });
      fireEvent.change(screen.getByLabelText("Password"), { target: { value: "a password" } });
      const confirm = screen.getByRole("button", { name: "Confirm" });
      await waitFor(() => expect(confirm).toHaveProperty("disabled", required));
      await waitFor(() => expect(screen.queryByLabelText(/^Code/) !== null).toBe(field));
      expect(screen.queryByText(/optional/i) !== null).toBe(field && !required);
    },
  );

  /** A session single sign-on opened, whose person holds `credentials`. */
  const byIssuer = (credentials: unknown[]): Record<string, Answer[]> => ({
    "/auth/session": [
      {
        status: 200,
        body: { person: "p-1", login: "jane.doe", kind: "person", opened_by_issuer: true },
      },
    ],
    "/iam/credentials": [{ status: 200, body: { credentials } }],
  });

  // THE ENGINE TAKES A CODE AND NO PASSWORD from a session single sign-on
  // opened, whether its person holds a password or not. Mutations: ask for the
  // password; send one; call a wrong code a wrong password.
  test.each([["totp"], ["recovery"]])(
    "a session single sign-on opened is confirmed with a %s code alone",
    async (method) => {
      const sent = engine({
        "/secrets/GITHUB_TOKEN": [refusedFor("step_up"), { status: 200, body: { stored: true } }],
        "/auth/step-up": [
          { status: 401, body: { error: "sign_in_refused", message: "Not accepted." } },
          STEPPED_UP,
        ],
        ...byIssuer([
          { method: "password", revoked: false },
          { method, revoked: false },
        ]),
      });
      mount();
      fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await screen.findByRole("dialog", { name: "Confirm it’s you" });
      const field = await waitFor(() => {
        expect(screen.queryByLabelText("Password")).toBeNull();
        return screen.getByLabelText(/^Code/);
      });
      fireEvent.change(field, { target: { value: "111111" } });
      fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
      await waitFor(() => expect(alerts()).toEqual(["Wrong code. Try again."]));
      fireEvent.change(field, { target: { value: "222222" } });
      fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
      await waitFor(() => expect(outcome).toEqual({ stored: true }));
      expect(sent.filter((s) => s.path === "/auth/step-up").map((s) => s.body)).toEqual([
        { code: "111111" },
        { code: "222222" },
      ]);
    },
  );

  // NOTHING TO CONFIRM WITH IS SAID BEFORE ANYBODY TYPES. Mutation: draw the
  // field for somebody who can never fill it.
  test("one whose person holds no second factor is told so, with no field", async () => {
    engine({ "/secrets/GITHUB_TOKEN": [refusedFor("step_up")], ...byIssuer([]) });
    mount();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    const dialog = await screen.findByRole("dialog", { name: "Confirm it’s you" });
    await within(dialog).findByText(/Ask an admin for a sign-in link/);
    expect(dialog.querySelector("input")).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Confirm" })).toBeNull();
    fireEvent.click(within(dialog).getAllByRole("button", { name: "Close" }).at(-1)!);
    await waitFor(() => expect(outcome).toBeInstanceOf(RestError));
  });

  // ONE WINDOW, so the dialog names none: every sensitive gesture is held to
  // the same `step_up`, and a second sentence for a second window would be a
  // claim about a window the engine no longer has.
  test("names the one confirmation every sensitive change asks for", async () => {
    engine({ "/secrets/GITHUB_TOKEN": [refusedFor("step_up")] });
    mount();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("dialog", { name: "Confirm it’s you" });
    expect(screen.getByText("Enter your password to continue.")).toBeDefined();
  });

  // A WRONG PASSWORD OR CODE IS A CONFIRMATION REFUSED, not a sign-in: the
  // engine's one refusal reads "Those sign-in details were not accepted", which
  // the dialog showed verbatim, and its text asked for the password alone of
  // somebody it also asked a code of. The CONTROL is a person holding no
  // authenticator, asked for the password and told the password was wrong.
  // Mutation: show the engine's sentence, or ask for the password alone.
  test.each([
    [
      "holds an authenticator",
      [{ method: "totp", revoked: false }],
      "000000",
      /password and a code from your app/,
      "Wrong password or code. Try again.",
    ],
    [
      "holds none (the control)",
      [{ method: "password", revoked: false }],
      "",
      /Enter your password to continue/,
      "Wrong password. Try again.",
    ],
  ])(
    "a person who %s is asked for, and refused, in a confirmation's words",
    async (_, credentials, code, asks, refused) => {
      engine({
        "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
        "/iam/credentials": [{ status: 200, body: { credentials } }],
        "/auth/step-up": [
          {
            status: 401,
            body: {
              error: "sign_in_refused",
              message: "Those sign-in details were not accepted. Check them and try again.",
            },
          },
        ],
      });
      mount();
      fireEvent.click(screen.getByRole("button", { name: "Save" }));
      await screen.findByRole("dialog", { name: "Confirm it’s you" });
      await waitFor(() => expect(screen.getByText(asks)).toBeDefined());
      fireEvent.change(screen.getByLabelText("Password"), { target: { value: "a password" } });
      if (code) fireEvent.change(screen.getByLabelText(/^Code/), { target: { value: code } });
      fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
      await waitFor(() => expect(alerts()).toContain(refused));
      expect(alerts().join(" ")).not.toMatch(/sign-in details/);
    },
  );

  // ONLY THE ENGINE ANSWERS ABOUT A PASSWORD: a gateway's JSON naming the
  // sign-in's refusal is no wrong password (`RestError.unanswered`), so the
  // dialog says who answered. (A 401 is the session's whoever wrote it, and
  // closes the dialog for a sign-in, as above.)
  // Mutation: read the code whoever wrote the answer, and the gateway's answer
  // says the password was wrong.
  test("a confirmation a gateway refused naming the sign-in's refusal is no wrong password", async () => {
    engine({
      "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
      "/iam/credentials": [{ status: 200, body: { credentials: [] } }],
      "/auth/step-up": [{ status: 403, body: { error: "sign_in_refused" }, unmarked: true }],
    });
    mount();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("dialog", { name: "Confirm it’s you" });
    fireEvent.change(screen.getByLabelText("Password"), { target: { value: "a password" } });
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() =>
      expect(alerts()).toContain("Something in front of the engine answered 403."),
    );
    expect(alerts()).not.toContain("Wrong password. Try again.");
  });

  test("a wrong password stays for another try, and sends nothing again", async () => {
    const sent = engine({
      "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
      "/auth/step-up": [
        {
          status: 401,
          body: {
            error: "sign_in_refused",
            message: "Those sign-in details were not accepted. Check them and try again.",
          },
        },
      ],
    });
    mount();
    await refuseAndConfirm("wrong horse battery staple");

    await waitFor(() => expect(alerts()).toContain("Wrong password. Try again."));
    expect(screen.getByRole("dialog", { name: "Confirm it’s you" })).toBeDefined();
    // NOTHING WAS SENT AGAIN, and the need to sign in was not raised: a
    // mistyped password is not a lost session.
    expect(sent.filter((s) => s.path === "/secrets/GITHUB_TOKEN")).toHaveLength(1);
    expect(currentSessionNeed()).toBeNull();

    // DECLINING IS THE REFUSAL IT WAS, handed back to the screen that asked.
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(outcome).toBeInstanceOf(RestError));
    expect((outcome as RestError).code).toBe("step_up_required");
  });

  test("a session the engine no longer accepts closes the dialog and goes to sign in", async () => {
    engine({
      "/secrets/GITHUB_TOKEN": [refusedFor("step_up")],
      "/auth/step-up": [{ status: 401, body: { error: "invalid_token" } }],
    });
    mount();
    await refuseAndConfirm("correct horse battery staple");

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(currentSessionNeed()).toBe("sign_in");
    await waitFor(() => expect((outcome as RestError).code).toBe("step_up_required"));
  });

  test("the host going away answers the request rather than stranding it", async () => {
    engine({ "/secrets/GITHUB_TOKEN": [refusedFor("step_up")] });
    mount();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await screen.findByRole("dialog", { name: "Confirm it’s you" });
    act(() => cleanup());
    await waitFor(() => expect((outcome as RestError).code).toBe("step_up_required"));
  });
});
