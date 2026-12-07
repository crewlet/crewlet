/**
 * Setting up an authenticator, and the two dialogs a person manages their
 * proof in from their Account page.
 *
 * THE SEED IS DRAWN TO SCAN: the QR code is the seed's own `otpauth://` URI,
 * read back off the drawing by a real decoder, with the key to type and the
 * link to open beside it — and nothing is drawn before the engine has
 * answered a seed, or after the enrolment it was for.
 *
 * A NEW SET OF RECOVERY CODES RETIRES THE OLD ONE, so the dialog issues one
 * only when asked — never on opening — and an answer nobody can confirm is
 * not called harmless: it may have stored a set this page will never see.
 */

import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { LayerHost, ToastProvider } from "@crewlethq/ui";
import {
  AuthenticatorDialog,
  RecoveryCodesDialog,
  SecondFactorSetup,
  groupedKey,
} from "./SecondFactor.tsx";
import { sessionRestored } from "~/protocol/index.ts";
import { scan } from "~/test/qr.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

/** The engine's answer, under its mark; a `Response` is something else's, as it stands. */
type Answer = { status: number; body: unknown } | Response;

/**
 * A stub engine. A route answers its one answer, or each of a list in turn —
 * the last again once the list is spent — and an answer may be a promise, so
 * a case can hold the engine's reply back and look at the screen meanwhile.
 */
function engine(
  routes: Record<string, Answer | Promise<Answer> | (Answer | Promise<Answer>)[]>,
): { method: string; path: string }[] {
  const sent: { method: string; path: string }[] = [];
  const queues = new Map(
    Object.entries(routes).map(([k, v]) => [k, Array.isArray(v) ? [...v] : [v]] as const),
  );
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), "http://engine.test");
      const method = (init?.method ?? "GET").toUpperCase();
      sent.push({ method, path: url.pathname });
      const queue = queues.get(`${method} ${url.pathname}`);
      const answer = queue && (await (queue.length > 1 ? queue.shift()! : queue[0]!));
      if (answer instanceof Response) return answer;
      return new Response(JSON.stringify(answer?.body ?? { error: "no_route" }), {
        status: answer?.status ?? 404,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  return sent;
}

function dialog(held = true) {
  render(
    <ToastProvider>
      <LayerHost>
        <RecoveryCodesDialog held={held} onClose={() => {}} />
      </LayerHost>
    </ToastProvider>,
  );
}

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {};
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  sessionRestored();
});

describe("recovery codes", () => {
  test("are issued only when asked, and shown the once", async () => {
    const sent = engine({
      "POST /auth/totp/recovery": { status: 200, body: { codes: ["a1b2-c3d4", "e5f6-g7h8"] } },
    });
    dialog();
    await screen.findByRole("dialog", { name: "Recovery codes" });
    expect(sent.filter((s) => s.path === "/auth/totp/recovery")).toEqual([]);

    fireEvent.click(screen.getByRole("button", { name: "Create new codes" }));
    expect(await screen.findByText("a1b2-c3d4")).toBeDefined();
    expect(screen.getByText("e5f6-g7h8")).toBeDefined();
    expect(sent.filter((s) => s.path === "/auth/totp/recovery")).toHaveLength(1);
  });

  // A FIRST SET RETIRES NOTHING, and says nothing about one. The CONTROL is a
  // person who held a set. Mutation: say "earlier codes" whatever was held and
  // the first set speaks of codes its person never had.
  test.each([
    { held: false, earlier: false },
    { held: true, earlier: true },
  ])(
    "a set issued with held=$held speaks of earlier codes: $earlier",
    async ({ held, earlier }) => {
      engine({ "POST /auth/totp/recovery": { status: 200, body: { codes: ["a1b2-c3d4"] } } });
      dialog(held);
      await screen.findByRole("dialog", { name: "Recovery codes" });
      expect(screen.queryByText(/A new set replaces the old one/) !== null).toBe(earlier);
      fireEvent.click(screen.getByRole("button", { name: "Create new codes" }));
      await screen.findByText("a1b2-c3d4");
      expect(screen.queryByText(/Old codes stopped working/) !== null).toBe(earlier);
    },
  );

  test("a set nobody can confirm was stored is not called harmless", async () => {
    engine({
      "POST /auth/totp/recovery": {
        status: 503,
        body: { error: "unavailable", message: "This node cannot answer that right now." },
      },
    });
    dialog();
    fireEvent.click(await screen.findByRole("button", { name: "Create new codes" }));
    expect(
      await screen.findByText(/Couldn’t confirm new codes were saved\. Create a new set\./),
    ).toBeDefined();
    expect(screen.queryByText(/still works/)).toBeNull();
  });

  // NOR IS ONE SOMETHING IN FRONT OF THE ENGINE ANSWERED: a gateway's 502 may
  // hide a set the engine stored (`RestError.unanswered`), so it is said
  // unconfirmed, by who answered, never as codes that still work.
  // Mutation: count only the engine's 503 and nothing answering as unknown,
  // and the gateway's 502 says the current codes still work.
  test("a set a gateway answered is not called harmless", async () => {
    engine({
      "POST /auth/totp/recovery": new Response(
        JSON.stringify({ error: "bad_gateway", detail: "Upstream failed" }),
        { status: 502 },
      ),
    });
    dialog();
    fireEvent.click(await screen.findByRole("button", { name: "Create new codes" }));
    expect(
      await screen.findByText(
        "Something in front of the engine answered 502. Couldn’t confirm new codes were saved. Create a new set.",
      ),
    ).toBeDefined();
    expect(screen.queryByText(/still work/)).toBeNull();
  });
});

describe("setting up an authenticator", () => {
  const SECRET = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP";
  const URI = `otpauth://totp/crewlet.example.com:jane.doe?algorithm=SHA1&digits=6&issuer=crewlet.example.com&period=30&secret=${SECRET}`;
  const SEED: Answer = { status: 200, body: { secret: SECRET, uri: URI } };
  const QR = { name: "QR code for your authenticator app" };

  function setup() {
    render(
      <ToastProvider>
        <LayerHost>
          <SecondFactorSetup onEnrolled={() => {}} />
        </LayerHost>
      </ToastProvider>,
    );
  }

  test("draws nothing before the engine answers a seed, then the seed's own URI to scan", async () => {
    let answer!: (a: Answer) => void;
    const sent = engine({ "POST /auth/totp": new Promise<Answer>((r) => (answer = r)) });
    setup();
    await waitFor(() => expect(sent.map((s) => s.path)).toEqual(["/auth/totp"]));
    // ASKED AND NOT ANSWERED: no code, no key and no link stand in for a seed.
    expect(screen.queryByRole("img", QR)).toBeNull();
    expect(screen.queryByText(groupedKey(SECRET))).toBeNull();
    expect(screen.queryByRole("link", { name: "Open it in your app" })).toBeNull();

    answer(SEED);
    // EXACTLY THE URI THE ENGINE ANSWERED, read back off the drawing by a
    // decoder: not the key (which a code of the secret alone would carry),
    // not a URI composed here.
    expect(scan(await screen.findByRole("img", QR))).toBe(URI);
  });

  test("keeps the key to type and the link to open beside the code, for whoever cannot scan", async () => {
    engine({ "POST /auth/totp": SEED });
    setup();
    await screen.findByRole("img", QR);
    expect(screen.getByText(groupedKey(SECRET))).toBeDefined();
    expect(screen.getByRole("link", { name: "Open it in your app" }).getAttribute("href")).toBe(
      URI,
    );
    expect(screen.getByRole("button", { name: "Copy key" })).toBeDefined();
  });

  // A GATEWAY'S 401 NAMING THE CODE IS NO FACTOR HELD: its JSON is not the
  // engine's (`RestError.unanswered`), so the refusal says who answered and
  // offers no sign-in for a factor nobody said was held.
  // Mutation: read the code whoever wrote the answer, and the gateway's 401
  // offers Sign in again.
  test("an enrolment a gateway refused naming a held factor offers no sign-in", async () => {
    engine({
      "POST /auth/totp": [
        SEED,
        new Response(JSON.stringify({ error: "second_factor_required" }), { status: 401 }),
      ],
    });
    render(
      <ToastProvider>
        <LayerHost>
          <AuthenticatorDialog codes onClose={() => {}} />
        </LayerHost>
      </ToastProvider>,
    );
    await screen.findByRole("img", QR);
    fireEvent.change(screen.getByLabelText(/^code from the app/i), { target: { value: "123456" } });
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    expect(await screen.findByText("Something in front of the engine answered 401.")).toBeDefined();
    expect(screen.queryByRole("button", { name: "Sign in again" })).toBeNull();
  });

  test("takes the code off the screen once the enrolment it was for has landed", async () => {
    const sent = engine({
      "POST /auth/totp": [SEED, { status: 200, body: { status: "enrolled" } }],
    });
    // THE LAYER HOST FIRST, as the app mounts it long before a dialog opens:
    // mounted in the same render, its node arrives a render late and the
    // dialog's body moves into it, mounting the setup — and asking a seed —
    // twice.
    const tree = (open: boolean) => (
      <ToastProvider>
        <LayerHost>{open && <AuthenticatorDialog codes onClose={() => {}} />}</LayerHost>
      </ToastProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
    expect(scan(await screen.findByRole("img", QR))).toBe(URI);
    expect(sent.filter((s) => s.path === "/auth/totp")).toHaveLength(1);
    fireEvent.change(screen.getByLabelText(/^code from the app/i), { target: { value: "123456" } });
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await screen.findByText(/Authenticator set up\./);
    expect(screen.queryByRole("img", QR)).toBeNull();
    expect(screen.queryByText(groupedKey(SECRET))).toBeNull();
  });
});

/**
 * THE DIALOG'S GESTURES ARE IN ITS FOOTER, beside one another, as every other
 * dialog's are. The setup drew its own Confirm into the body, left-aligned,
 * while Cancel stood alone in the footer; and the first recovery codes put
 * their way on in the body over an empty footer. The page's own form (the
 * required enrolment) keeps Confirm under its steps.
 *
 * Mutation: draw Confirm inside the steps again and the first case goes red.
 */
describe("the authenticator dialog's footer", () => {
  const SECRET = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP";
  const SEED: Answer = {
    status: 200,
    body: { secret: SECRET, uri: `otpauth://totp/x?secret=${SECRET}` },
  };
  const footOf = (name: string) =>
    screen.getByRole("button", { name }).closest(".crewlet-modal__footer");

  function open(codes: boolean) {
    const tree = (shown: boolean) => (
      <ToastProvider>
        <LayerHost>{shown && <AuthenticatorDialog codes={codes} onClose={() => {}} />}</LayerHost>
      </ToastProvider>
    );
    const { rerender } = render(tree(false));
    rerender(tree(true));
  }

  test("holds Confirm beside Cancel, and the body holds no button of the setup's", async () => {
    engine({ "POST /auth/totp": SEED });
    open(true);
    const dialog = await screen.findByRole("dialog", { name: "Two-step verification" });
    await within(dialog).findByLabelText(/^code from the app/i);
    const confirm = within(dialog).getByRole("button", { name: "Confirm" });
    expect(footOf("Confirm")).not.toBeNull();
    expect(footOf("Cancel")).toBe(footOf("Confirm"));
    // NOT READY BEFORE A CODE IS TYPED, as the page's Confirm is not.
    expect((confirm as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText(/^code from the app/i), {
      target: { value: "123456" },
    });
    expect((confirm as HTMLButtonElement).disabled).toBe(false);
  });

  test("Enter in the code field confirms through the footer's form", async () => {
    const sent = engine({
      "POST /auth/totp": [SEED, { status: 200, body: { status: "enrolled" } }],
    });
    open(true);
    const dialog = await screen.findByRole("dialog", { name: "Two-step verification" });
    const field = await within(dialog).findByLabelText(/^code from the app/i);
    fireEvent.change(field, { target: { value: "123456" } });
    fireEvent.submit(field.closest("form")!);
    await within(dialog).findByText(/Authenticator set up\./);
    expect(sent.filter((s) => s.path === "/auth/totp")).toHaveLength(2);
    expect(footOf("Done")).not.toBeNull();
  });

  test("a first authenticator's codes are saved from the footer", async () => {
    engine({
      "POST /auth/totp": [SEED, { status: 200, body: { status: "enrolled" } }],
      "POST /auth/totp/recovery": { status: 200, body: { codes: ["a1b2-c3d4"] } },
    });
    open(false);
    const dialog = await screen.findByRole("dialog", { name: "Two-step verification" });
    const field = await within(dialog).findByLabelText(/^code from the app/i);
    fireEvent.change(field, { target: { value: "123456" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await within(dialog).findByText("a1b2-c3d4");
    expect(footOf("I’ve saved them")).not.toBeNull();
  });
});

// THE REQUIRED ENROLMENT'S PAGE IS ITS OWN FORM, its Confirm under the steps.
test("the page's setup keeps its own Confirm under its steps", async () => {
  engine({
    "POST /auth/totp": {
      status: 200,
      body: { secret: "JBSWY3DPEHPK3PXP", uri: "otpauth://totp/x?secret=JBSWY3DPEHPK3PXP" },
    },
  });
  render(
    <ToastProvider>
      <LayerHost>
        <SecondFactorSetup onEnrolled={() => {}} />
      </LayerHost>
    </ToastProvider>,
  );
  const field = await screen.findByLabelText(/^code from the app/i);
  const confirm = screen.getByRole("button", { name: "Confirm" });
  expect(confirm.closest("form")).toBe(field.closest("form"));
  expect(confirm.closest(".crewlet-modal__footer")).toBeNull();
});
