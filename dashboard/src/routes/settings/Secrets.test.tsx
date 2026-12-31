/**
 * The Secrets screen reads the routes that answer, writes without ever reading
 * a value back, and says what a credential is holding up before it goes.
 *
 * It asked the socket for `config_entities {kind: "secrets"}`. That kind does
 * not exist — the entity kinds are roles, units, llm-providers and
 * mcp-servers — so the engine answered an unknown-kind error every time and
 * the table could never hold a row. The screen looked like a company with no
 * credentials, which is exactly what an operator would conclude.
 *
 * The invariants worth breaking a build over, in order of how much they cost
 * when they go: no value ever reaches the page; a value is written as the
 * request BODY rather than wrapped in JSON; and a removal says which config
 * fields point at the name — with "the check did not answer" never rendered
 * as "nothing points at it".
 */

import {
  act,
  cleanup,
  fireEvent,
  render as rtlRender,
  screen,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { CredentialPeek, provenance, Secrets, sourceWords } from "./Secrets.tsx";
import { FLEET_POLL_MS, UNDER_WAY_POLL_MS } from "./useFleet.ts";
import type { ReactElement } from "react";
import { Router } from "~/app/router.tsx";
import { ClientContext } from "~/lib/store-hooks.ts";
import { LiveSocket, Store } from "~/protocol/index.ts";
import { fmtDateCompact } from "~/lib/format.ts";
import { afterMicrotasks, eventually } from "~/test/settle.ts";
import { engineJson } from "~/test/engineAnswer.ts";

/**
 * A screen renders inside the Router.
 *
 * The grid every list is drawn with keeps its sort and its visible columns in
 * the URL — see `app/frame/DataGrid.tsx` — so it reads the route, and a bare
 * `render()` throws "useRoute outside a Router". Wrapping here rather than in
 * every case keeps each assertion about the screen.
 */
function render(ui: ReactElement) {
  return rtlRender(<Router>{ui}</Router>);
}

// The shape internal/api/secretsapi writes: names, provenance, key id. There
// is deliberately no `value` field on this route at all.
const body = {
  secrets: [
    {
      name: "PAGER_WEBHOOK_TOKEN",
      key_id: "k1",
      updated_at: "2026-08-23T15:00:00Z",
      updated_by: "founder",
      source: "setup",
      write_only: false,
    },
    {
      name: "GITHUB_TOKEN",
      key_id: "k1",
      updated_at: "2026-08-22T15:00:00Z",
      updated_by: "ops",
      source: "api",
      write_only: false,
    },
  ],
};

/**
 * What `GET /config/references` answers: which fields of the active company
 * document name a ${VAR}. GITHUB_TOKEN has two readers on purpose — one
 * credential with several pointers is the shape the removal confirmation
 * exists for — and PAGER_WEBHOOK_TOKEN has none.
 */
const references = {
  revision: "rev-1",
  references: [
    { path: "integrations.desk.token", name: "GITHUB_TOKEN" },
    { path: "roles[0].mcp_env.github.GITHUB_TOKEN", name: "GITHUB_TOKEN" },
  ],
};

function stubFetch(handler: (path: string, init?: RequestInit) => Response) {
  const spy = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input), "http://engine.test").pathname;
    return Promise.resolve(handler(path, init));
  });
  Object.defineProperty(globalThis, "fetch", { writable: true, value: spy });
  return spy;
}

/** The two reads the screen makes on load, both answering. */
function stubLoaded(extra: (path: string, init?: RequestInit) => Response | null = () => null) {
  return stubFetch((path, init) => {
    const answer = extra(path, init);
    if (answer) return answer;
    if (path === "/secrets") return ok(body);
    if (path === "/config/references") return ok(references);
    return ok({});
  });
}

/** Opens the removal confirmation for one row of the table. */
async function openRemove(name: string) {
  fireEvent.click(await screen.findByRole("button", { name: `Remove ${name}` }));
  return screen.findByRole("alertdialog", { name: `Remove ${name}` });
}

function ok(payload: unknown): Response {
  return new Response(JSON.stringify(payload), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

// THE BROWSER'S OWN SESSION and nothing else: the cookie rides a same-origin
// request, and no bearer is ever set by a page — a credential a page held
// was one any script on it could read.
test("the list comes from GET /secrets, on the browser's own session", async () => {
  const spy = stubFetch((path) => (path === "/secrets" ? ok(body) : ok({})));
  render(<Secrets />);

  expect(await screen.findByText("PAGER_WEBHOOK_TOKEN")).toBeDefined();
  expect(screen.getByText("GITHUB_TOKEN")).toBeDefined();

  const init = spy.mock.calls[0]?.[1];
  const headers = (init?.headers ?? {}) as Record<string, string>;
  expect(init?.credentials).toBe("same-origin");
  expect(headers.Authorization).toBeUndefined();
});

// SET BY IS THE AUTHOR, AND THE CREDENTIAL A LINE UNDER IT: one line read
// "jane.doe (through s…" in the narrow column. Mutation: draw `authorLabel`
// in a one-line cell again and the credential is no element of its own.
test("a secret set through a token names its author, the credential under them", async () => {
  stubFetch((path) =>
    path === "/secrets"
      ? ok({
          secrets: [
            {
              ...body.secrets[0]!,
              updated_by: "jane.doe",
              operator_id: "pat:01a1dc39-0000-4000-8000-000000000000",
            },
          ],
        })
      : ok({}),
  );
  render(<Secrets />);
  const through = await screen.findByText("through a personal access token");
  const row = through.closest<HTMLElement>('[role="row"]')!;
  expect(row.textContent).toContain("jane.doe");
  expect(row.textContent).not.toContain("jane.doe (through");
});

// NO VALUE, EVER. The one route that returns one needs an explicit flag and
// logs the access; a dashboard that anyone holding the token can open is not
// where that trade gets made. This asserts the screen never asks.
test("the screen never asks for a value", async () => {
  const spy = stubFetch((path) => (path === "/secrets" ? ok(body) : ok({})));
  render(<Secrets />);
  await screen.findByText("PAGER_WEBHOOK_TOKEN");

  const paths = spy.mock.calls.map(([input]) => String(input));
  for (const path of paths) {
    expect(path).not.toContain("reveal");
    // And never a single-secret read, which is the only route that can
    // return one at all.
    expect(path).not.toMatch(/\/secrets\/.+/);
  }
});

// A refused read keeps the last good list rather than claiming the company
// holds nothing. On the first load there is no last good list, so what it
// must not do is render an empty table as if that were an answer.
//
// AND IT REPORTS THE CODE, NOT A SENTENCE. `QueryState` is a table over
// `QueryErrorCode`; handing it prose missed the table on every refusal and
// rendered the "code this build does not know" banner — with no way to sign
// in that the same banner exists to offer. This screen is guarded reads
// included, so a refusal on authority is what a reader actually arrives at,
// and it names the grant that would have admitted them.
test("a refusal on authority names the grant, with the button that fixes it", async () => {
  stubFetch(() =>
    engineJson({ error: "unauthorized", reason: "no_grant", grants: ["admin"] }, 403),
  );
  render(<Secrets />);

  expect(
    await screen.findByText(/This answer needs Admin access\. An admin can give it to you\./),
  ).toBeDefined();
  expect(screen.getByRole("button", { name: "Sign in" })).toBeDefined();
  expect(screen.queryByText(/code this build does not know/)).toBeNull();
});

// AND EVERY OTHER REFUSAL TOO, which is the half a single 401 case would let
// rot: an engine fault is the node's, not the reader's, and it is a different
// sentence from a missing token.
test("a failed read is reported as a fault on the node, not as an unknown code", async () => {
  stubFetch((path) =>
    path === "/secrets"
      ? new Response(JSON.stringify({ error: "internal_error" }), { status: 500 })
      : ok({}),
  );
  render(<Secrets />);

  expect(await screen.findByText(/the engine failed to answer\./)).toBeDefined();
  expect(screen.queryByText(/code this build does not know/)).toBeNull();
});

// THE VALUE IS THE BODY, not a field of a document. `PUT /secrets/{name}`
// takes the credential as raw bytes because a credential is arbitrary text,
// and sending it through the JSON writer would seal the quotes into it — a
// 401 from the vendor with nothing to explain it.
test("a stored value goes as the request body rather than wrapped in JSON", async () => {
  const spy = stubLoaded((path, init) =>
    path === "/secrets/NEW_TOKEN" && init?.method === "PUT" ? ok({ name: "NEW_TOKEN" }) : null,
  );
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "NEW_TOKEN" } });
  fireEvent.change(screen.getByLabelText("Value"), { target: { value: 'glpat-"quoted"' } });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));

  await eventually(() => {
    const write = spy.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(write).toBeDefined();
    expect(String(write?.[0])).toContain("/secrets/NEW_TOKEN");
    expect(write?.[1]?.body).toBe('glpat-"quoted"');
  });
});

// A SECRET IS MASKED AND NO SAVED LOGIN IS OFFERED INTO IT, and it is the
// one property of this form that is a security property rather than a
// nicety. It is a box that keeps line breaks: a stored value may be a PEM key,
// and a one-line password box stripped its lines from a paste.
test("the value is a masked box no password manager fills", async () => {
  stubLoaded();
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  const value = screen.getByLabelText("Value");
  expect(value.tagName).toBe("TEXTAREA");
  expect(value.classList.contains("crewlet-value-field__key-box--masked")).toBe(true);
  expect(value.getAttribute("autocomplete")).toBe("off");
  expect(value.hasAttribute("data-1p-ignore")).toBe(true);
});

// A KEY STORED HERE KEEPS ITS LINE BREAKS, to the byte: the body is what was
// pasted. Mutation: draw the value as the one-line `secret` kind, and the
// browser drops every line break before the write.
test("a pasted PEM key is stored with its line breaks", async () => {
  const spy = stubLoaded((path, init) =>
    path === "/secrets/SIGNING_KEY" && init?.method === "PUT" ? ok({ name: "SIGNING_KEY" }) : null,
  );
  const pem = "-----BEGIN PRIVATE KEY-----\nMIGTAgEAMBMGByqGSM49\n-----END PRIVATE KEY-----\n";
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "SIGNING_KEY" } });
  fireEvent.change(screen.getByLabelText("Value"), { target: { value: pem } });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));

  await eventually(() => {
    const write = spy.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(write?.[1]?.body).toBe(pem);
  });
});

// THE ENGINE JUDGES THE NAME, not a regex written here. A second copy of the
// ${VAR} grammar in the client is the bug this project has already paid for
// twice, so a bad name reaches the engine and its refusal is what the
// operator reads.
test("a name the engine refuses is reported in the engine's own words", async () => {
  stubLoaded((path, init) =>
    init?.method === "PUT"
      ? engineJson(
          {
            error: "invalid_name",
            detail: 'secrets: "CREWLET_RESERVED" is a name the engine keeps for itself',
          },
          400,
        )
      : null,
  );
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "CREWLET_RESERVED" } });
  fireEvent.change(screen.getByLabelText("Value"), { target: { value: "glpat-x" } });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));

  expect(await screen.findByText(/a name the engine keeps for itself/)).toBeDefined();
});

// A NAME THE HELP ALREADY FORBIDS IS SAID UNDER THE FIELD AS IT IS TYPED, and
// Store waits: it was posted and refused in the engine's sentence about
// `${VAR}` at the foot of the form.
test("a name a reference cannot name is refused under the field before anything is sent", async () => {
  const spy = stubLoaded(() => null);
  render(<Secrets />);
  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  fireEvent.change(screen.getByLabelText("Value"), { target: { value: "x" } });
  const store = () => screen.getByRole("button", { name: "Add" }) as HTMLButtonElement;
  for (const [typed, said] of [
    ["1bad", "A name can’t start with a digit."],
    ["bad name", "A name has no spaces: use underscores."],
    ["gitlab-token", "“-” can’t be in a name: use letters, digits and underscores."],
  ] as const) {
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: typed } });
    expect(screen.getByText(said)).toBeDefined();
    expect(store().disabled).toBe(true);
  }
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "GITLAB_TOKEN" } });
  expect(store().disabled).toBe(false);
  expect(
    spy.mock.calls.some(([, init]) => (init as RequestInit | undefined)?.method === "PUT"),
  ).toBe(false);
});

// THE SHARP EDGE. The config holds ${VAR} pointers, so removing a row nothing
// checked leaves each pointer resolving to nothing and the surfaces holding
// one refusing every delivery. Both readers of one name have to be on screen
// before the operator can go through with it.
test("a removal names every config field that points at the secret", async () => {
  const spy = stubLoaded();
  render(<Secrets />);
  const dialog = await openRemove("GITHUB_TOKEN");

  const group = screen.getByRole("group", { name: "2 fields use it" });
  expect(group.textContent).toContain("integrations.desk.token stops working");
  expect(group.textContent).toContain("roles[0].mcp_env.github.GITHUB_TOKEN stops working");
  expect(screen.getByText("Repoint them first to keep them working.")).toBeDefined();
  // AND IT IS GATED. A referenced credential does not go on one click, nor on Enter.
  const remove = within(dialog).getByRole("button", { name: "Remove" });
  expect(remove.getAttribute("aria-disabled")).toBe("true");
  fireEvent.submit(remove.closest("form")!);
  expect(spy.mock.calls.some(([, init]) => init?.method === "DELETE")).toBe(false);
  fireEvent.click(screen.getByRole("checkbox", { name: /Remove it anyway/ }));
  expect(remove.getAttribute("aria-disabled")).not.toBe("true");
});

// A row nothing points at is an ordinary delete: no acknowledgement, and the
// engine is asked exactly once.
test("a secret nothing reads is removed without a second gesture", async () => {
  const spy = stubLoaded((path, init) =>
    init?.method === "DELETE" ? ok({ name: "PAGER_WEBHOOK_TOKEN", removed: true }) : null,
  );
  render(<Secrets />);
  await openRemove("PAGER_WEBHOOK_TOKEN");

  expect(screen.queryByRole("checkbox")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));

  await eventually(() => {
    const gone = spy.mock.calls.find(([, init]) => init?.method === "DELETE");
    expect(gone).toBeDefined();
    expect(String(gone?.[0])).toContain("/secrets/PAGER_WEBHOOK_TOKEN");
  });
});

// THE ONE THAT MUST NEVER REGRESS. "The check did not answer" and "nothing
// points at it" are different facts, and rendering the first as the second
// would be a reassurance nobody could have earned — the operator would
// believe it, because it looks exactly like the safe case.
test("a reference check that failed is never shown as nothing pointing at it", async () => {
  stubFetch((path) => {
    if (path === "/secrets") return ok(body);
    if (path === "/config/references") {
      return new Response(JSON.stringify({ error: "internal_error" }), { status: 500 });
    }
    return ok({});
  });
  render(<Secrets />);
  const dialog = await openRemove("GITHUB_TOKEN");

  expect(screen.getByText("Couldn’t check whether anything uses it.")).toBeDefined();
  expect(screen.queryByText("Nothing uses it.")).toBeNull();
  // And it is gated exactly as a referenced row is: an unknown answer is not
  // a safe one.
  expect(
    screen.getByRole("checkbox", { name: "Remove it without knowing what points at it" }),
  ).toBeDefined();
  expect(within(dialog).getByRole("button", { name: "Remove" }).getAttribute("aria-disabled")).toBe(
    "true",
  );
});

// WHY THE CHECK FAILED IS SAID BY WHOEVER ANSWERED IT: the engine's words
// where it wrote the answer, and who answered where it did not
// ([RestError.unanswered]). Mutation: word it from the body alone, as the
// caption did, and a gateway's detail is drawn as the engine's.
test.each([
  [
    "a gateway's",
    () =>
      new Response(JSON.stringify({ error: "bad_gateway", detail: "upstream connect error" }), {
        status: 502,
      }),
    "Something in front of the engine answered 502.",
  ],
  [
    "the engine's",
    () =>
      engineJson({ error: "unavailable", detail: "the coordination store did not answer" }, 503),
    "The coordination store did not answer.",
  ],
])("a reference check %s answer refused says who answered", async (_whose, answer, said) => {
  stubFetch((path) => {
    if (path === "/secrets") return ok(body);
    if (path === "/config/references") return answer();
    return ok({});
  });
  render(<Secrets />);
  await openRemove("GITHUB_TOKEN");
  expect(screen.getByText(said)).toBeDefined();
  expect(screen.queryByText(/upstream connect error/)).toBeNull();
});

// A WAIT THE ENGINE NAMED IS THE PAIR'S TO WAIT OUT: the loader reads the pair
// again once it ends, and the check is never said to have failed for a node
// that only asked to be asked again. Mutation: catch that refusal as the
// index's answer and "Couldn’t check" is drawn and nothing asks again.
test("a reference check the engine refused naming a wait is read again after it", async () => {
  vi.useFakeTimers();
  let refuse = true;
  const spy = stubFetch((path) => {
    if (path === "/secrets") return ok(body);
    if (path !== "/config/references") return ok({});
    if (!refuse) return ok(references);
    refuse = false;
    return engineJson({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "3" });
  });
  const asked = () =>
    spy.mock.calls.filter(([url]) => String(url).endsWith("/config/references")).length;
  try {
    render(<Secrets />);
    await afterMicrotasks();
    expect(asked()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(3_000 - 1));
    expect(asked()).toBe(1);
    await act(() => vi.advanceTimersByTimeAsync(1));
    await afterMicrotasks();
    expect(asked()).toBe(2);
  } finally {
    vi.useRealTimers();
  }
  await openRemove("GITHUB_TOKEN");
  expect(screen.getByRole("group", { name: "2 fields use it" })).toBeDefined();
  expect(screen.queryByText("Couldn’t check whether anything uses it.")).toBeNull();
});

// A DEPLOYMENT BEFORE ITS FIRST IMPORT has no active document, so nothing can
// be pointing at anything. That is an answer, not a failed check, and
// treating it as one would put a warning in front of every removal on a new
// install.
test("no active configuration reads as nothing pointing at it, not as a failure", async () => {
  stubFetch((path) => {
    if (path === "/secrets") return ok(body);
    if (path === "/config/references") return engineJson({ error: "no_active_revision" }, 404);
    return ok({});
  });
  render(<Secrets />);
  await openRemove("GITHUB_TOKEN");

  expect(screen.getByText("Nothing uses it.")).toBeDefined();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.getByRole("button", { name: "Remove" }).getAttribute("aria-disabled")).not.toBe(
    "true",
  );
});

// A 404 SOMETHING IN FRONT OF THE ENGINE WROTE IS NO DOCUMENT MISSING: it says
// nothing of what points at the secret ([RestError.unanswered]), so the check
// is said to have failed, by who answered, and the removal is gated as for an
// unknown answer. Nor is the engine's 404 for a route it does not serve
// (`no_route`): only `no_active_revision` says there is no document.
// Mutation: read any 404, or any 404 the engine wrote, as no active document,
// and the gateway's or the route's reads as nothing using it.
test("a 404 other than no company to the reference check is no document missing", async () => {
  for (const [what, answer, said] of [
    [
      "a gateway's",
      () => new Response(JSON.stringify({ error: "not_found" }), { status: 404 }),
      "Something in front of the engine answered 404.",
    ],
    [
      "the engine's, for a route it does not serve,",
      () =>
        engineJson(
          { error: "no_route", message: "Nothing here serves GET /config/references." },
          404,
        ),
      "Nothing here serves GET /config/references.",
    ],
  ] as const) {
    stubFetch((path) => {
      if (path === "/secrets") return ok(body);
      if (path === "/config/references") return answer();
      return ok({});
    });
    render(<Secrets />);
    await openRemove("GITHUB_TOKEN");

    expect(screen.getByText("Couldn’t check whether anything uses it."), what).toBeDefined();
    expect(screen.getByText(said), what).toBeDefined();
    expect(screen.queryByText("Nothing uses it."), what).toBeNull();
    cleanup();
  }
});

// A STORE OR A REMOVAL IS SAID IN A PERSON'S WORDS: who answered where the
// engine did not, and the engine's sentence for its code where its refusal
// named nothing more, never a gateway's words or the engine's bare code
// (`refusalText`).
// Mutation: say the refusal's `message`, and the gateway's detail and the bare
// code come back.
test.each([
  [
    "a gateway's JSON",
    () =>
      new Response(JSON.stringify({ error: "unavailable", detail: "Upstream overloaded" }), {
        status: 503,
      }),
    "Something in front of the engine answered 503.",
  ],
  [
    "the engine's refusal naming nothing more",
    () => engineJson({ error: "conflict", message: "Somebody changed it first." }, 409),
    "Somebody changed it first.",
  ],
])("a store and a removal answered with %s say who answered", async (_what, answer, said) => {
  stubLoaded((_path, init) =>
    init?.method === "PUT" || init?.method === "DELETE" ? answer() : null,
  );
  render(<Secrets />);
  fireEvent.click(await screen.findByRole("button", { name: "Add secret" }));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "NEW_TOKEN" } });
  fireEvent.change(screen.getByLabelText("Value"), { target: { value: "glpat-x" } });
  fireEvent.click(screen.getByRole("button", { name: "Add" }));
  expect(await screen.findByText(said)).toBeDefined();
  expect(screen.queryByText(/Upstream overloaded|^conflict$/)).toBeNull();
  cleanup();
  render(<Secrets />);
  await openRemove("PAGER_WEBHOOK_TOKEN");
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));
  expect(await screen.findByText(said)).toBeDefined();
  expect(screen.queryByText(/Upstream overloaded|^conflict$/)).toBeNull();
});

// Editing a secret does not read the old value back (the field opens empty)
// and the write still goes to the name the row already has.
test("editing a secret asks for a new value and never receives the old one", async () => {
  const spy = stubLoaded((path, init) =>
    init?.method === "PUT" ? ok({ name: "GITHUB_TOKEN" }) : null,
  );
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Edit GITHUB_TOKEN" }));
  expect((screen.getByLabelText("New value") as HTMLInputElement).value).toBe("");
  fireEvent.change(screen.getByLabelText("New value"), { target: { value: "ghp-rotated" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));

  await eventually(() => {
    const write = spy.mock.calls.find(([, init]) => init?.method === "PUT");
    expect(String(write?.[0])).toContain("/secrets/GITHUB_TOKEN");
  });
  // NOTHING WAS REVEALED to fill that field in.
  for (const [input] of spy.mock.calls) {
    expect(String(input)).not.toContain("reveal");
  }
});

/**
 * AN ANSWER NOBODY IS WAITING FOR ANY MORE WRITES NOTHING.
 *
 * Three things start a read here — mount, the socket coming back, and a store
 * or a removal finishing — and nothing polls, so two are routinely in flight
 * at once. Every answer was written into state unconditionally, which makes the
 * screen hold whichever LANDED last rather than whichever was ASKED last: a
 * refresh started after a slow read finishes second and is overwritten by the
 * list it was meant to replace.
 *
 * The other half of the same guard is what was actually failing, and it is
 * not observable from here. A read that outlives its SCREEN set state against
 * a torn-down document — in a test run, an unhandled `ReferenceError: window
 * is not defined` out of React's own dispatch, every case passing and the run
 * still exiting non-zero. It cannot be asserted in jsdom, where React simply
 * drops an update to an unmounted component and `window` is still there; the
 * failure needs the environment itself to be gone. So this case exercises the
 * generation guard through the half that IS observable, and the unmount half
 * rides the identical `generation.current !== mine` check.
 */
test("a read that answers after a newer one began does not overwrite it", async () => {
  const stale = {
    secrets: [{ ...body.secrets[0], name: "STALE_ANSWER", key_id: "k0" }],
  };
  // THE FIRST READ IS HELD until the second has answered, which is the
  // ordering the guard exists for and the one a slow route produces.
  let releaseFirst: (() => void) | undefined;
  let reads = 0;
  const held = new Promise<void>((resolve) => {
    releaseFirst = resolve;
  });
  Object.defineProperty(globalThis, "fetch", {
    writable: true,
    value: vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      if (path === "/config/references") return ok(references);
      if (path !== "/secrets") return ok({});
      reads += 1;
      if (reads === 1) {
        await held;
        return ok(stale);
      }
      return ok(body);
    }),
  });

  const store = new Store();
  store.setConnected(true);
  render(
    <ClientContext.Provider value={{ store, socket: new LiveSocket(store) }}>
      <Secrets />
    </ClientContext.Provider>,
  );
  // THE SOCKET COMING BACK starts the second read, which is one of the three
  // real triggers rather than a lever invented for this case.
  act(() => store.setConnected(false));
  act(() => store.setConnected(true));
  expect(await screen.findByText("GITHUB_TOKEN")).toBeTruthy();

  // NOW the first read answers, and the screen must ignore it.
  //
  // FLUSHED INSIDE `act`, because the assertion below is an ABSENCE and an
  // absence asserted too early passes for the wrong reason. Waiting on the
  // fetch COUNT is exactly that mistake — it counts requests STARTED, so it
  // was already 2 before the held answer had been handled at all, and this
  // case passed with every guard deleted. Releasing and then letting React
  // process the resolution is what makes the absence mean something: the held
  // answer, its body read and the screen's handling of it are all microtasks,
  // so the task boundary after the release is reached only once all of them
  // have run, however long a loaded machine takes over them.
  releaseFirst?.();
  await afterMicrotasks();
  expect(reads).toBe(2);
  expect(screen.queryByText("STALE_ANSWER")).toBeNull();
  expect(screen.getByText("GITHUB_TOKEN")).toBeTruthy();
});

// A COMMAND IS CODE. The empty state once wrote `crewlet secrets set` as three
// words of its sentence, and it is the one a reader is being told to type.
test("an empty store names the command that fills it as code", async () => {
  stubFetch((path) => (path === "/secrets" ? ok({ secrets: [] }) : ok({})));
  render(<Secrets />);
  expect(await screen.findByText("No secrets yet")).toBeDefined();
  const command = screen.getByText("crewlet secrets set");
  expect(command.tagName).toBe("CODE");
  // IN ITS CARD, as MCP & tools and Service accounts draw theirs: drawn by
  // the page's query it floated on the page's ground. Mutation: hand the
  // empty state back to the query and it has no card around it.
  expect(screen.getByText("No secrets yet").closest(".crewlet-card")).not.toBeNull();
});

// AN EMPTY STORE LEADS WITH ITS EMPTY STATE, not three zero tiles whose
// sublines read as all-clear; a store with secrets keeps its strip.
test("an empty store draws no strip of zeros above its empty state", async () => {
  stubFetch((path) => (path === "/secrets" ? ok({ secrets: [] }) : ok({})));
  const { container } = render(<Secrets />);
  expect(await screen.findByText("No secrets yet")).toBeDefined();
  expect(container.querySelector(".crewlet-statcard")).toBeNull();
  expect(screen.queryByText("names the fleet holds")).toBeNull();
  cleanup();
  stubFetch((path) => (path === "/secrets" ? ok(body) : ok({})));
  const full = render(<Secrets />);
  expect(await screen.findByText("GITHUB_TOKEN")).toBeDefined();
  expect(full.container.querySelector(".crewlet-statcard")).not.toBeNull();
});

// THE NAME IS THE TABLE'S ONE FLEXIBLE TRACK. Name and Set by were both `1fr`,
// so they split the spare width: at a 1280 window "PAGER_WEBHOOK_TOK…" sat
// cut beside "founder" in ~120px of air, and beside a peek at 1440 every name
// fell to "DAT…". The name is what a reader matches against the `${VAR}` in
// their configuration, so it takes the spare width and never gives up a
// character; every fact beside it sizes to its content.
// THE TILES CLAIM NOTHING ABOUT WHERE A VALUE LIVES. One counted rows whose
// source read "store", a word no writer stamps — `source` is which path wrote
// a row, and every row listed is sealed in the store — so six sealed
// credentials read "0, the rest resolve from this process's environment".
// The tile is what a name's readers say: the names no field points at.
test("the tiles count what the answers say, never where a value lives", async () => {
  stubLoaded();
  render(<Secrets />);
  await screen.findByText("PAGER_WEBHOOK_TOKEN");
  expect(screen.queryByText(/resolve from this process's environment/)).toBeNull();
  expect(screen.queryByText("In the secret store")).toBeNull();
  const tile = screen.getByText("Read by nothing").closest(".crewlet-statcard")!;
  // PAGER_WEBHOOK_TOKEN has no reader in the fixture; GITHUB_TOKEN has two.
  expect(tile.textContent).toContain("1");
  expect(tile.textContent).toContain("no config field names them");
});

/** A key made as the setup of AWS was opened, which nobody finished. */
const waiting = {
  ...body.secrets[0]!,
  name: "MODULE_AWS__AUTHORITY",
  made_for: { connection: "aws", title: "AWS", name: "AWS" },
};

/** The screen over that key and the two others, `read` by those fields of the company. */
const withWaiting = (read: { path: string; name: string }[] = []) =>
  stubLoaded((path) => {
    if (path === "/secrets") return ok({ secrets: [waiting, ...body.secrets] });
    if (path !== "/config/references") return null;
    return ok({ ...references, references: [...references.references, ...read] });
  });

// A KEY MADE FOR A SETUP NOBODY FINISHED IS NOT ONE NOBODY NEEDS: no field reads it yet, so it
// stood among the forgotten ones, to be cleared out. Mutation: count it as read by nothing, or
// leave out of the removal what was run at the app with it.
test("a key made for an unfinished setup says which, and what removing it does", async () => {
  withWaiting();
  render(<Secrets />);
  expect(await screen.findByText("Setup of AWS")).toBeTruthy();
  const tile = screen.getByText("Read by nothing").closest(".crewlet-statcard")!;
  expect(tile.querySelector(".crewlet-statcard__number")?.textContent).toBe("1");

  const dialog = await openRemove("MODULE_AWS__AUTHORITY");
  for (const said of [
    "Crewlet made this key for the setup of AWS, which isn’t finished.",
    "You can remove it while AWS isn’t connected: Crewlet makes a new one when the setup is opened again.",
    "If you already used what the setup gave you for AWS, use the new one there afterwards: the old one carries this key.",
  ]) {
    expect(dialog.textContent).toContain(said);
  }
  expect(within(dialog).queryByRole("checkbox")).toBeNull();
  expect(dialog.textContent).not.toContain("Nothing uses it.");
});

// ONCE A FIELD READS IT THE FIELD SAYS WHAT IT IS FOR, and removing it breaks that field.
test("a key a field reads is that field's, whatever it was made for", async () => {
  withWaiting([{ path: "integrations.aws", name: "MODULE_AWS__AUTHORITY" }]);
  render(<Secrets />);
  await screen.findByText("MODULE_AWS__AUTHORITY");
  expect(screen.queryByText("Setup of AWS")).toBeNull();
  const dialog = await openRemove("MODULE_AWS__AUTHORITY");
  expect(dialog.textContent).toContain("integrations.aws stops working");
  expect(dialog.textContent).not.toContain("You can remove it");
});

test("the key's own answer says what it waits for", async () => {
  withWaiting();
  render(<Secrets name="MODULE_AWS__AUTHORITY" />);
  expect(
    await screen.findByText(/^Nothing yet\. Crewlet made this key for the setup of AWS/),
  ).toBeTruthy();
  expect(screen.getByText(/^You can remove it while AWS isn’t connected/)).toBeTruthy();
});

// AND AN UNANSWERED CHECK IS NOT A COUNT: every name would read as unread.
test("a reference check that failed counts nothing as unread", async () => {
  stubFetch((path) => {
    if (path === "/secrets") return ok(body);
    if (path === "/config/references") {
      return new Response(JSON.stringify({ error: "internal_error" }), { status: 500 });
    }
    return ok({});
  });
  render(<Secrets />);
  await screen.findByText("PAGER_WEBHOOK_TOKEN");
  const tile = screen.getByText("Read by nothing").closest(".crewlet-statcard")!;
  expect(tile.textContent).not.toMatch(/\d/);
  expect(tile.textContent).toContain("the reference check did not answer");
});

// WHICH PATH WROTE A CREDENTIAL, in words: `source` is provenance, and each
// word the fleet's listing can carry is said as what it means — the words of a
// `crewlet` command run with its engine stopped (`cli`, `llm-login`) among
// them, since it writes the store directly. No request names its own word any
// more, so one outside the table is a newer engine's, said as a word this
// build does not know rather than guessed at — and the words no path stamps
// (`migrated`, which the boot move onto the fleet stamped before commands
// wrote the store themselves, and `rekey`) have no entry.
test("a credential's provenance is said as the path that wrote it", async () => {
  stubLoaded();
  render(<CredentialPeek name="PAGER_WEBHOOK_TOKEN" />);
  expect(await screen.findByText("written by an integration's setup")).toBeDefined();
  expect(provenance("api")).toBe("stored through the API: this console, the CLI or another client");
  expect(provenance("provision")).toBe("minted by an integration's provisioning pass");
  expect(provenance("cli")).toBe(
    "set with crewlet secrets set while its node's engine was stopped",
  );
  for (const word of ["api", "setup", "provision", "cli", "llm-login", "models", "mcp"]) {
    expect(provenance(word)).not.toMatch(/does not know/);
  }
  for (const word of ["migrated", "rekey", "gitlab-provision"]) {
    expect(provenance(word)).toBe(`a source this build does not know (“${word}”)`);
  }
  // THE SAME PATH IN WORDS, never a pill on every row: the list's Source
  // column and the peek both name it the one way.
  expect(sourceWords("api")).toBe("API");
  expect(sourceWords("setup")).toBe("Integration setup");
  expect(sourceWords("mcp")).toBe("MCP & tools");
  expect(sourceWords("gitlab-provision")).toBe("gitlab-provision");
  expect(screen.getByText("Integration setup")).toBeDefined();
});

// EACH PROPERTY ONCE. The peek's header carried Key id, Set by and Updated as
// facts and the provenance group said all three again a hundred pixels down;
// stacked in one column they are one reading, so the group states them.
test("the credential's peek says each property once", async () => {
  stubLoaded();
  render(<CredentialPeek name="GITHUB_TOKEN" />);
  expect(await screen.findByText("Where it came from")).toBeDefined();
  const said = (label: string) =>
    [...document.querySelectorAll(".crewlet-fact-line__label, dt")].filter(
      (el) => el.textContent === label,
    );
  for (const label of ["Source", "Key id", "Set by", "Updated"]) {
    expect(said(label), label).toHaveLength(1);
  }
  // The key id is a VALUE in the mono face; its label is a word.
  const key = screen.getByText("k1");
  expect(key.classList.contains("mono")).toBe(true);
  expect(said("Key id")[0]!.classList.contains("mono")).toBe(false);
});

describe("the credentials table", () => {
  /** The table's track list, one entry per column. */
  const tracks = (grid: HTMLElement) =>
    grid.style.gridTemplateColumns.match(/minmax\([^)]*\)|fit-content\([^)]*\)|\S+/g) ?? [];

  test("the name is the one flexible track, and it is never narrower than itself", async () => {
    stubLoaded();
    const { container } = render(<Secrets />);
    expect(await screen.findByText("PAGER_WEBHOOK_TOKEN")).toBeDefined();
    const all = tracks(container.querySelector<HTMLElement>(".crewlet-data-grid")!);
    expect(all).toHaveLength(7);
    expect(all[0]).toBe("minmax(max-content, 1fr)");
    for (const track of all.slice(1)) expect(track).toMatch(/^fit-content\(/);
    expect(all.filter((t) => t.includes("1fr"))).toHaveLength(1);
  });

  // THE ROW THE RAIL IS OPEN ON IS MARKED, as the work list marks its peeked
  // item: six look-alike names, and nothing said which one the rail was about.
  test("the credential the peek is open on is the marked row", async () => {
    stubLoaded();
    location.hash = "#/settings/secrets?peek=credential:GITHUB_TOKEN";
    try {
      render(<Secrets />);
      const name = await screen.findByText("GITHUB_TOKEN");
      expect(
        name
          .closest(".crewlet-data-grid__row")
          ?.classList.contains("crewlet-data-grid__row--selected"),
      ).toBe(true);
      const other = screen.getByText("PAGER_WEBHOOK_TOKEN");
      expect(
        other
          .closest(".crewlet-data-grid__row")
          ?.classList.contains("crewlet-data-grid__row--selected"),
      ).toBe(false);
    } finally {
      location.hash = "#/";
    }
  });

  // LAID OUT, as the browser measured each column at its content in the
  // harness: the longest name (a 22-character token's) with its padding, every
  // other column at its head or its value. A peek at 1440 leaves the table
  // 486px, a 1280 window 746px.
  describe("laid out", () => {
    const NATURAL: Record<string, number> = {
      Name: 196,
      "Read by": 77,
      Source: 76,
      "Key id": 63,
      "Set by": 70,
      Updated: 76,
      // The edit and remove buttons' head: it draws no word, and the kit names
      // it "Actions" for a screen reader.
      Actions: 80,
    };
    let box = 486;
    const real = globalThis.ResizeObserver;
    beforeEach(() => {
      globalThis.ResizeObserver = class {
        observe(): void {}
        unobserve(): void {}
        disconnect(): void {}
      } as unknown as typeof ResizeObserver;
      vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(function (
        this: HTMLElement,
      ) {
        return this.classList.contains("crewlet-data-grid") ? box : 0;
      });
      // Each head is its column's natural width, laid end to end.
      vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
        this: HTMLElement,
      ) {
        const width = (el: Element) => NATURAL[el.textContent?.trim() ?? ""] ?? 60;
        if (this.classList.contains("crewlet-data-grid__th")) {
          const siblings = [...this.parentElement!.children];
          const left = siblings.slice(0, siblings.indexOf(this)).reduce((n, h) => n + width(h), 0);
          return {
            left,
            right: left + width(this),
            width: width(this),
            top: 0,
            bottom: 0,
            height: 0,
          } as DOMRect;
        }
        const right = this.classList.contains("crewlet-data-grid") ? box : 0;
        return { left: 0, right, width: right, top: 0, bottom: 0, height: 0 } as DOMRect;
      });
    });
    afterEach(() => {
      globalThis.ResizeObserver = real;
      box = 486;
    });

    async function drawn(width: number) {
      box = width;
      stubLoaded();
      const { container } = render(<Secrets />);
      expect(await screen.findByText("PAGER_WEBHOOK_TOKEN")).toBeDefined();
      const grid = container.querySelector<HTMLElement>(".crewlet-data-grid")!;
      return {
        heads: [...grid.querySelectorAll(".crewlet-data-grid__head > .crewlet-data-grid__th")].map(
          (h) => h.textContent?.trim(),
        ),
        hidden: grid.parentElement?.querySelector(".crewlet-data-grid__foot")?.textContent ?? "",
        stacked: grid.hasAttribute("data-stacked"),
      };
    }

    // The narrowest the grid still draws as columns. Squeezed past it, the
    // kit's DataGrid stacks its rows into cards, which hide nothing, so the
    // full give-way set is read one step before the grid stacks.
    async function squeezedToColumns() {
      let last = await drawn(486);
      for (let width = 476; width > 0; width -= 10) {
        cleanup();
        const at = await drawn(width);
        if (at.stacked) break;
        last = at;
      }
      cleanup();
      return last;
    }

    test("beside a peek it gives way whole facts, and never cuts the name", async () => {
      const at = await drawn(486);
      expect(at.heads).toEqual(["Name", "Read by", "Updated", "Actions"]);
      expect(at.hidden).toContain("Hidden to fit: Key id, Set by and Source");
    });

    test("at a 1280 window it draws every column", async () => {
      const at = await drawn(746);
      expect(at.heads).toEqual(Object.keys(NATURAL));
      expect(at.hidden).not.toContain("Hidden to fit");
    });

    test("squeezed past its columns it stacks into card rows and hides nothing", async () => {
      const at = await drawn(160);
      expect(at.stacked).toBe(true);
      expect(at.hidden).not.toContain("Hidden to fit");
    });

    // A COLUMN HIDDEN IN FAVOUR OF THE PEEK HAS TO BE IN IT. Squeezed as far
    // as it still draws columns, every column that can give way does, and
    // each is a fact the credential's own peek draws. What reads it never
    // gives way.
    test("every column it can give way is one the credential's peek carries", async () => {
      const at = await squeezedToColumns();
      const hidden = at.hidden.replace(/^.*Hidden to fit:\s*/, "").split(/,\s*|\s+and\s+/);
      expect(hidden.sort()).toEqual(["Key id", "Set by", "Source", "Updated"]);
      expect(at.heads).toContain("Read by");
      cleanup();
      stubLoaded();
      render(<CredentialPeek name="PAGER_WEBHOOK_TOKEN" />);
      expect(await screen.findByText("Where it came from")).toBeDefined();
      for (const column of hidden) {
        expect(screen.getAllByText(column).length, column).toBeGreaterThan(0);
      }
    });
  });
});

// A WRITE WHOSE RE-ACTIVATION FAILED IS STORED AND NOT IN USE. The engine
// answers 200 with `reload.error`, and a dialog that closed on the 200 told
// the operator the rotation took; it stays, and says what did not happen.
test("a rotation the company did not switch to says so, and the dialog stays", async () => {
  stubLoaded((path, init) =>
    init?.method === "PUT"
      ? ok({
          name: "GITHUB_TOKEN",
          reload: {
            error: "revision_advanced",
            detail: "Another write moved the configuration first.",
          },
        })
      : null,
  );
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Edit GITHUB_TOKEN" }));
  fireEvent.change(screen.getByLabelText("New value"), { target: { value: "ghp-rotated" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));

  expect(
    await screen.findByText("Saved, but the company is still using the old value."),
  ).toBeDefined();
  expect(screen.getByText("Another write moved the configuration first.")).toBeDefined();
  expect(screen.getByRole("dialog", { name: "Edit GITHUB_TOKEN" })).toBeDefined();
  // THE FOOTER'S, beside the modal's own close control, which reads the same.
  const close = screen.getAllByRole("button", { name: "Close" });
  fireEvent.click(close[close.length - 1]!);
  expect(screen.queryByRole("dialog", { name: "Edit GITHUB_TOKEN" })).toBeNull();
});

test("a rotation that switched the company closes the dialog", async () => {
  stubLoaded((path, init) =>
    init?.method === "PUT"
      ? ok({ name: "GITHUB_TOKEN", reload: { revision_id: "r-2", epoch: 42 } })
      : null,
  );
  render(<Secrets />);

  fireEvent.click(await screen.findByRole("button", { name: "Edit GITHUB_TOKEN" }));
  fireEvent.change(screen.getByLabelText("New value"), { target: { value: "ghp-rotated" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));

  await eventually(() => {
    expect(screen.queryByRole("dialog", { name: "Edit GITHUB_TOKEN" })).toBeNull();
  });
});

// A RE-ACTIVATION REFUSED WITH NO DETAIL is said in the dashboard's words for
// its code, never the bare code, which the dialog drew as a person's words.
// Mutation: fall back to the code, and "internal_error" is drawn alone.
test("a removal the company did not stop reading says so, and the dialog stays", async () => {
  stubLoaded((path, init) =>
    init?.method === "DELETE"
      ? ok({ name: "GITHUB_TOKEN", removed: true, reload: { error: "internal_error", detail: "" } })
      : null,
  );
  render(<Secrets />);
  await openRemove("GITHUB_TOKEN");
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));

  expect(
    await screen.findByText("Removed, but the company is still using the old value."),
  ).toBeDefined();
  expect(screen.getByText("The engine refused this (internal_error).")).toBeDefined();
  expect(screen.queryByText("internal_error")).toBeNull();
  expect(screen.getByRole("dialog", { name: "Remove GITHUB_TOKEN" })).toBeDefined();
});

// THE KEY THAT EVERYTHING IS SEALED UNDER: how old it is, when the next one comes, and one now for whoever asks.
describe("the encryption key", () => {
  const at = (days: number) => new Date(Date.now() + days * 86_400_000).toISOString();
  const stands = (over: object = {}) => ({
    in_use_since: at(-12.5),
    due_at: at(77.5),
    next: null,
    ...over,
  });
  /** The page over an engine whose key stands like that, and what a press on Renew is answered. */
  function open(key: { is: object }, renews: () => Response = () => ok(key.is)) {
    const asked: string[] = [];
    stubLoaded((path, init) => {
      if (path === "/secrets") return ok({ ...body, renewal: key.is });
      if (path !== "/secrets/rekey") return null;
      asked.push(init?.method ?? "GET");
      return renews();
    });
    render(<Secrets />);
    return asked;
  }
  const tile = async () =>
    (await screen.findByText("Encryption key")).closest<HTMLElement>(".crewlet-statcard")!;
  async function renew() {
    fireEvent.click(within(await tile()).getByRole("button", { name: "Renew" }));
    const dialog = await screen.findByRole("dialog", { name: "Renew the encryption key?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Renew" }));
    return dialog;
  }

  // Mutations: say when the key came into use for when the next one comes; go on naming a day that is past.
  test("it says how old it is and when the next one comes by itself", async () => {
    const is = stands();
    open({ is });
    const said = (await tile()).textContent;
    expect(said).toContain("12days old");
    expect(said).toContain(`renews itself on ${fmtDateCompact(is.due_at, Date.now())}`);
    cleanup();
    open({ is: stands({ due_at: at(-0.001) }) });
    expect((await tile()).textContent).toContain("a new one is due");
  });

  // WHOEVER FEARS THAT SOMEBODY HAS A KEY presses this first, so the dialog says that it isn't enough, and where it
  // is said what is. Mutations: renew on the first press; keep the page as it was read before.
  test("one is made for whoever asks, once they know what it does and what it doesn't", async () => {
    const key = { is: stands() as object };
    const asked = open(key, () => {
      key.is = stands({ in_use_since: at(0), due_at: at(90) });
      return ok(key.is);
    });
    fireEvent.click(within(await tile()).getByRole("button", { name: "Renew" }));
    const dialog = await screen.findByRole("dialog", { name: "Renew the encryption key?" });
    expect(asked).toEqual([]);
    expect(dialog.textContent).toContain("nobody is signed out");
    expect(
      within(dialog)
        .getByRole("link", { name: /What to do then/ })
        .getAttribute("href"),
    ).toMatch(/concepts\/secret-store\/#where-somebody-else-may-have-a-key$/);
    fireEvent.click(within(dialog).getByRole("button", { name: "Renew" }));
    await eventually(async () => expect((await tile()).textContent).toContain("<1day old"));
    expect(asked).toEqual(["POST"]);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  const saysNothing = { node: "node-b", needs: [] };
  const lacksOne = { node: "node-c", needs: ["k2"] };

  // Mutation: name the nodes without what they need.
  test("one that waits says for whom, and what each of them needs", async () => {
    open({ is: stands({ next: { waits_for: [saysNothing, lacksOne] } }) });
    const note = await screen.findByText("A new encryption key waits for 2 nodes");
    const said = note.closest<HTMLElement>('[role="status"]')!.textContent;
    expect(said).toContain("node-b hasn’t said yet that it has the new key.");
    expect(said).toContain("node-c needs the key “k2” in the secrets.keys of its file");
    expect((await tile()).textContent).toContain("a new one is on its way");
  });

  // ONE IS IN USE WITHIN SECONDS, but where somebody has to change a file first it may wait for days.
  //
  // Mutations: read as often whatever it waits for; read it once only.
  test("one that is on its way is read again until it is in use", async () => {
    vi.useFakeTimers();
    const says = () => document.body.textContent.includes("A new encryption key waits");
    const inUseAfter = async (waits_for: object[], ms: number) => {
      const key = { is: stands({ next: { waits_for } }) as object };
      open(key);
      await afterMicrotasks();
      expect(says()).toBe(true);
      key.is = stands({ in_use_since: at(0) });
      await act(() => vi.advanceTimersByTimeAsync(ms - 1));
      expect(says()).toBe(true);
      await act(() => vi.advanceTimersByTimeAsync(1));
      await afterMicrotasks();
      expect(says()).toBe(false);
      cleanup();
    };
    await inUseAfter([saysNothing], UNDER_WAY_POLL_MS);
    await inUseAfter([saysNothing, lacksOne], FLEET_POLL_MS);
  });

  // Mutation: close the dialog whatever was answered.
  test("a refusal is said in the engine's words, beside the button", async () => {
    const message = "No key in this node's file opens the one in use.";
    open({ is: stands() }, () => engineJson({ error: "fleet_key_shut", message }, 409));
    const dialog = await renew();
    expect(await within(dialog).findByText(message)).toBeDefined();
  });
});
