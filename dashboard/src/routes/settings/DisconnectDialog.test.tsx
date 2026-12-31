/**
 * The one destructive dialog in the product, and what it must not infer.
 *
 * Removing what the engine registered for itself is never in question.
 * Removing the ACCOUNTS it created is a separate decision, because each is a
 * colleague at that third-party app with history attached, so the checkbox is
 * off until somebody ticks it, and the request says so explicitly rather than
 * omitting the field and letting a default on the far side decide.
 */

import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { DisconnectDialog } from "./DisconnectDialog.tsx";
import { RETRY_AFTER_MAX_MS } from "~/contract/retry.ts";
import { engineJson } from "~/test/engineAnswer.ts";
import { eventually, settled } from "~/test/settle.ts";

/** How long the dialog sits a refusal out in all: three reconcile intervals. */
const WAIT_WINDOW_MS = 45_000;

type Sent = { method: string; path: string; body: unknown };

function stubFetch(sent: Sent[], status = 202) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      sent.push({
        method: init?.method ?? "GET",
        path: new URL(String(input), "http://engine.test").pathname,
        body: init?.body ? JSON.parse(String(init.body)) : null,
      });
      return new Response(JSON.stringify({ key: "acme_crm", disconnecting: true }), { status });
    }),
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  // RESTORED HERE rather than at the end of the test that installs them: a
  // fake clock left running by a FAILING test makes every later test in the
  // file fail too, which hides the one real failure behind a page of noise.
  vi.useRealTimers();
  localStorage.clear();
});

test("the accounts are kept unless the box is ticked", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      module={{ address: false, agents: "made" }}
      accounts={{ made: true }}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(sent.length).toBe(1));

  expect(sent[0]!.method).toBe("DELETE");
  expect(sent[0]!.path).toBe("/setup/integrations/acme_crm");
  expect(sent[0]!.body).toEqual({ remove_seats: false, force: false });
});

test("ticking the box asks for the accounts too", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      module={{ address: false, agents: "made" }}
      accounts={{ made: true }}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.body).toEqual({ remove_seats: true, force: false });
});

// WHAT DISCONNECTING DOES is one group: the one destructive choice, and what
// stays whichever way it is answered.
test("the accounts choice and what stays are said under When you disconnect", () => {
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      module={{ address: false, agents: "made" }}
      accounts={{ made: true }}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const group = screen.getByRole("group", { name: "When you disconnect" });
  const box = screen.getByRole("checkbox", { name: "Also remove the accounts Crewlet created" });
  expect(group.contains(box)).toBe(true);
  expect((box as HTMLInputElement).checked).toBe(false);
  expect(group.textContent).toContain("What agents wrote there stays.");
  expect(group.textContent).toContain("turned off or deleted.");
});

// FORCE IS NOT OFFERED UP FRONT. It leaves the third-party app holding things
// nobody will remove, so it appears only once a teardown has actually failed —
// otherwise it is just the easier button beside the correct one.
test("forcing is offered only after a failure", async () => {
  const sent: Sent[] = [];
  stubFetch(sent, 503);
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );

  expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();

  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  const force = await screen.findByRole("button", { name: /anyway/i });

  fireEvent.click(force);
  await waitFor(() => expect(sent.length).toBe(2));
  expect(sent[1]!.body).toEqual({ remove_seats: false, force: true });
});

// A TEARDOWN FAILS IN THE LOOP, NOT IN THE REQUEST.
//
// Forcing used to appear only after the request itself failed — but the
// request answers 202 and the teardown runs minutes later, so an app that
// refuses permanently (a revoked token, an instance that is gone) left the
// card reading Disconnecting for ever with no way out of it from the screen.
// A stuck surface opens the dialog already showing why, with the way out.
test("a disconnect stuck at the app offers the way out immediately", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      stuck="Acme CRM’s webhook is still there: Acme CRM refused the key. Enter a new one, then disconnect again."
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  expect(screen.getByRole("alertdialog", { name: "Disconnect Acme CRM anyway" })).toBeTruthy();
  expect(screen.getByText("Disconnecting Acme CRM hasn’t finished yet")).toBeTruthy();
  expect(
    screen.getByText(/refused the key\. Enter a new one, then disconnect again\.$/),
  ).toBeTruthy();

  const force = screen.getByRole("button", { name: /anyway/i });
  fireEvent.click(force);
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.body).toEqual({ remove_seats: false, force: true });
});

// A DISCONNECT THE COMPANY'S SETTINGS HOLD IS NOT THE VENDOR'S. The loop says
// which (`teardown_held_by: settings`), and the dialog names the setting, says
// where it is changed and offers no force: forcing writes the same revision,
// and the settings refuse it again. Mutation: ignore stuckOn
// and the vendor's title and its force come back.
test("a disconnect the settings hold names the setting and offers no force", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      stuck="engine: remove the acme_crm block: roles[0].integrations.acme_crm.project_role: conflicting settings"
      stuckOn="settings"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  expect(screen.getByText("The company’s settings refused it")).toBeTruthy();
  expect(screen.getByText("roles[0].integrations.acme_crm.project_role")).toBeTruthy();
  expect(screen.getByRole("link", { name: "Open Configuration" }).getAttribute("href")).toBe(
    "#/settings/config",
  );
  expect(screen.queryByText(/hasn’t finished yet/)).toBeNull();
  expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();
  // DISCONNECT AGAIN is the ordinary ask, never a force.
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.body).toEqual({ remove_seats: false, force: false });
});

// AND A DISCONNECT THAT IS MERELY RUNNING DOES NOT. Offering the way out of a
// teardown that is working invites somebody to abandon it a second after
// asking for it.
test("a disconnect in flight does not offer forcing", () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();
});

/**
 * Names a response carries, so a test can drive the list this dialog was
 * throwing away.
 *
 * `queued` is which of the route's two answers to give, because they are not
 * the same event: 202 with `disconnecting: true` records the intent and leaves
 * the teardown to the reconcile loop, while 200 with `removed: true` is the
 * forced path, where the block is already gone and nothing else will run.
 */
function stubFetchWithOrphans(sent: Sent[], byKind: Record<string, string[]>, queued = true) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      sent.push({
        method: init?.method ?? "GET",
        path,
        body: init?.body ? JSON.parse(String(init.body)) : null,
      });
      const kind = path.split("/").pop() ?? "";
      return new Response(
        JSON.stringify(
          queued
            ? { key: kind, disconnecting: true, orphaned_secrets: byKind[kind] ?? [] }
            : { key: kind, removed: true, orphaned_secrets: byKind[kind] ?? [] },
        ),
        { status: queued ? 202 : 200 },
      );
    }),
  );
}

// THE CREDENTIALS LEFT BEHIND ARE SHOWN, which is the whole point of naming
// them rather than deleting them.
//
// The engine does not remove a company's sealed values on a disconnect — one
// an operator shares with another deployment is not something a button decides
// about — and it has always returned the list saying which survived. This
// dialog discarded every response and closed, so nobody ever saw one. Seven
// credentials survived a real disconnect and not one was named on screen.
test("the credentials left in the store are named on screen", async () => {
  const sent: Sent[] = [];
  stubFetchWithOrphans(sent, {
    acme_crm: ["SRE_KEY"],
    acme: ["ORG_KEY", "SRE_EMAIL", "SRE_KEY"],
  });
  const closed = vi.fn();
  render(
    <DisconnectDialog
      module={{ address: false }}
      name="Acme"
      kinds={["acme_crm", "acme"]}
      onClose={closed}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));

  // UNIONED ACROSS THE SURFACES, and deduplicated: one card is several
  // requests, and a seat's token is named by every product that reads it.
  await waitFor(() => expect(screen.getByText("ORG_KEY")).toBeTruthy());
  expect(screen.getAllByText("SRE_KEY")).toHaveLength(1);
  expect(screen.getByText("SRE_EMAIL")).toBeTruthy();
  // AND EACH LEADS TO WHERE IT IS REMOVED, because a list nobody can act on is
  // not better than no list.
  expect(screen.getByRole("link", { name: "ORG_KEY" }).getAttribute("href")).toBe(
    "#/settings/secrets/ORG_KEY",
  );
  // HELD OPEN. Closing is what lost this in the first place.
  expect(closed).not.toHaveBeenCalled();
});

/*
 * A QUEUED DISCONNECT DOES NOT TELL ANYBODY TO REVOKE ANYTHING YET.
 *
 * The ordinary path answers 202: the intent is recorded and the reconcile loop
 * performs the teardown afterwards, authenticating with the very credentials
 * this dialog lists. Read as completion, it put those names under the word
 * "disconnected" and said to revoke each one — and an operator who does leaves
 * the teardown unable to sign in. It retries, so the card sits in
 * Disconnecting for ever over accounts that are still live and hooks that
 * still deliver.
 */
test("a queued disconnect says to wait before revoking anything", async () => {
  const sent: Sent[] = [];
  stubFetchWithOrphans(sent, { acme: ["ORG_KEY"] });
  render(
    <DisconnectDialog
      module={{ address: false }}
      name="Acme"
      kinds={["acme"]}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));

  await waitFor(() => expect(screen.getByText("ORG_KEY")).toBeTruthy());
  // NOT "disconnected", because it is not: the teardown has not run.
  expect(screen.queryByText("Acme disconnected")).toBeNull();
  expect(screen.getByText("Disconnecting Acme")).toBeTruthy();
  // AND THE ORDER IS STATED, which is the part that keeps the teardown able
  // to authenticate.
  expect(
    screen.getByText(/Wait until Acme no longer shows Disconnecting/).closest("p")?.textContent,
  ).toBe(
    "Wait until Acme no longer shows Disconnecting: until then Crewlet signs in with it to clean up there. Then revoke it at Acme, and remove it under Secrets.",
  );
});

/*
 * AND A FORCED ONE SAYS TO GET ON WITH IT.
 *
 * Forcing drops the block there and then and answers `removed: true`. Nothing
 * else is going to run, so whatever the app still holds is the operator's now
 * and there is nothing left to wait for — telling them to wait would be
 * telling them to wait for something that will never happen.
 */
test("a forced disconnect says to revoke now", async () => {
  const sent: Sent[] = [];
  stubFetchWithOrphans(sent, { acme: ["ORG_KEY"] }, false);
  render(
    <DisconnectDialog
      module={{ address: false }}
      name="Acme"
      kinds={["acme"]}
      stuck="the teardown keeps failing"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("button", { name: "Disconnect anyway" }));

  await waitFor(() => expect(screen.getByText("ORG_KEY")).toBeTruthy());
  expect(screen.getByText("Acme disconnected")).toBeTruthy();
  expect(screen.queryByText(/Wait until/)).toBeNull();
  expect(screen.getByText("Revoke it at Acme, then remove it under Secrets.")).toBeTruthy();
});

// AND A DISCONNECT THAT LEAVES NOTHING JUST CLOSES, rather than showing an
// empty list over a company with nothing left to do.
test("a disconnect that leaves nothing behind closes", async () => {
  const sent: Sent[] = [];
  stubFetchWithOrphans(sent, {});
  const closed = vi.fn();
  render(
    <DisconnectDialog
      module={{ address: false }}
      name="Acme CRM"
      kinds={["acme_crm"]}
      onClose={closed}
      onDone={() => {}}
    />,
  );

  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));

  await waitFor(() => expect(closed).toHaveBeenCalled());
});

/**
 * The engine's `surface_busy`: its mark, and the `Retry-After` it names in
 * whole seconds, or none.
 */
function busy(retryAfter: number | null): Response {
  return engineJson(
    { error: "surface_busy", detail: "try again in a moment" },
    503,
    retryAfter === null ? {} : { "Retry-After": String(retryAfter) },
  );
}

/**
 * Answers each DELETE by the surface it names: `script(kind, nth)` for the
 * nth ask of that surface (0 for the first), or a queued disconnect.
 */
function stubSurfaces(sent: Sent[], script: (kind: string, nth: number) => Response | null) {
  const asks = new Map<string, number>();
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input), "http://engine.test").pathname;
      sent.push({
        method: init?.method ?? "GET",
        path,
        body: init?.body ? JSON.parse(String(init.body)) : null,
      });
      const kind = path.split("/").pop() ?? "";
      const nth = asks.get(kind) ?? 0;
      asks.set(kind, nth + 1);
      return script(kind, nth) ?? engineJson({ key: kind, disconnecting: true }, 202);
    }),
  );
}

/** The DELETEs sent so far, by the surface each named. */
const deletes = (sent: Sent[]) =>
  sent.filter((s) => s.method === "DELETE").map((s) => s.path.split("/").pop());

/**
 * A BUSY SURFACE IS WAITED OUT, AND THE REST OF THE CARD STILL GOES.
 *
 * A reconcile tick or an operator's own pass holds a surface while it runs,
 * and the engine answers `surface_busy`, naming when it clears. This dialog
 * stopped at the first refusal of any kind, so a
 * collision on the second of Acme's three surfaces left the tool half
 * disconnected with nothing retrying: measured on a live disconnect, where
 * the same gesture minutes later completed cleanly.
 *
 * RETRIED RATHER THAN SKIPPED, because the order is load-bearing: the
 * organization's credential is what removes the accounts, so carrying on past
 * a busy product would take it away from one that still needs it.
 */
test("a surface that is busy is retried rather than abandoning the rest", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (kind, nth) => (kind === "acme_crm" && nth < 2 ? busy(3) : null));

  const done = vi.fn();
  render(
    <DisconnectDialog
      name="Acme"
      kinds={["acme_crm", "acme_wiki", "acme"]}
      onClose={() => {}}
      onDone={done}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));

  // THE WAIT IS SAID, and not as an error: the disconnect has not failed, it
  // has not started.
  await eventually(() =>
    expect(screen.getByText("Waiting for Acme to finish provisioning.")).toBeTruthy(),
  );
  await vi.advanceTimersByTimeAsync(10_000);

  await eventually(() => expect(done).toHaveBeenCalled());
  const asked = deletes(sent);
  for (const kind of ["acme_crm", "acme_wiki", "acme"]) expect(asked).toContain(kind);
  // AND THE ORDER HELD: the organization is last, after the product that had
  // to wait.
  expect(asked[asked.length - 1]).toBe("acme");
});

/**
 * THE WAIT IS THE ENGINE'S. `surface_busy` names when the surface is worth
 * asking again (`setupapi.RetryBusy`, read off its `Retry-After` by
 * `retryAfterMs`); the dialog kept a copy of three seconds and ignored the
 * header. Mutation: a constant in place of the header turns the seven
 * seconds' ask early.
 */
test("a busy surface is asked again when the engine says, and not before", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (_kind, nth) => (nth === 0 ? busy(7) : null));
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);

  await act(() => vi.advanceTimersByTimeAsync(6_999));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm", "acme_crm"]);
});

// BOUNDED BY `retryAfterMs`: a minute named is asked again at thirty seconds
// (`RETRY_AFTER_MAX_MS`). Mutation: drop the bound and it waits the minute.
test("a busy surface naming a minute is asked again at thirty seconds", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (_kind, nth) => (nth === 0 ? busy(60) : null));
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);

  await act(() => vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS - 1));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm", "acme_crm"]);
});

// NO WAIT NAMED IS NO WAIT TO SIT OUT: a `surface_busy` the engine sent with
// no `Retry-After`, or one something in front of it wrote, is said at once and
// asked again only when the operator presses, the proxy's as who answered.
// Mutation: give a missing header a wait of its own, or read a proxy's, and
// these send a second DELETE.
test.each([
  ["the engine naming no wait", busy(null), "Try again in a moment."],
  [
    "a proxy's answer",
    new Response(JSON.stringify({ error: "surface_busy", detail: "try again in a moment" }), {
      status: 503,
      headers: { "Retry-After": "3" },
    }),
    "Something in front of the engine answered 503.",
  ],
])("a busy surface from %s is not waited out", async (_what, answer, said) => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (_kind, nth) => (nth === 0 ? answer : null));
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);
  expect(screen.getByRole("alert").textContent).toContain(said);

  await act(() => vi.advanceTimersByTimeAsync(WAIT_WINDOW_MS));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);
  expect(screen.queryByText(/to finish provisioning/)).toBeNull();
});

// THE WINDOW: three of the reconcile loop's intervals. A surface still held
// past it is a long pass, said with the engine's words, and nothing after it
// in the card's order is taken. Mutation: drop the window and the dialog asks
// for as long as the surface stays busy.
test("a surface still busy past the window is said, and the rest are not taken", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (kind) => (kind === "acme_crm" ? busy(3) : null));
  render(
    <DisconnectDialog
      name="Acme"
      kinds={["acme_crm", "acme"]}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);
  await act(() => vi.advanceTimersByTimeAsync(WAIT_WINDOW_MS + 3_000));
  await settled(() => sent.length);

  expect(screen.getByRole("alert").textContent).toContain("Try again in a moment.");
  const asked = deletes(sent);
  expect(asked.every((kind) => kind === "acme_crm")).toBe(true);
  // Every ask the engine's three seconds apart, and none after the window.
  expect(asked).toHaveLength(WAIT_WINDOW_MS / 3_000 + 1);
});

/**
 * A condition of the node, as the engine answers one it could not record the
 * disconnect for: its mark, its sentence, and the `Retry-After` it names where
 * a wait clears the condition, or none where nothing but somebody acting does.
 */
function condition(retryAfter: number | null, sentence: string): Response {
  return engineJson(
    { error: "unavailable", detail: sentence },
    503,
    retryAfter === null ? {} : { "Retry-After": String(retryAfter) },
  );
}

const BLINK = "This node couldn’t reach the rest of the fleet. Try again in a moment.";
const BUILDS =
  "This node and the company’s other nodes run different versions of Crewlet, so this " +
  "couldn’t be done. An administrator needs to finish upgrading them.";

/**
 * A CONDITION A WAIT CLEARS IS SAT OUT LIKE A BUSY SURFACE, NOT FORCED PAST.
 *
 * The engine answers a disconnect it could not record for a condition of its
 * own (`setupapi.refuseDisconnect`) with a 503 in the condition's words, under
 * a `Retry-After` where waiting clears it: nothing was recorded, and the same
 * request then works. The dialog sat out `surface_busy` alone, so a fleet that
 * blinked stopped the card and offered Disconnect anyway, which drops the
 * block and leaves the app holding what the teardown would have removed.
 * Mutation: retry `surface_busy` alone and the condition is said at once,
 * forced past, and never asked again.
 */
test("a condition a wait clears is asked again on its wait, in the engine's words", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (kind, nth) =>
    kind === "acme_crm" && nth === 0 ? condition(4, BLINK) : null,
  );
  const done = vi.fn();
  render(
    <DisconnectDialog name="Acme" kinds={["acme_crm", "acme"]} onClose={() => {}} onDone={done} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);

  // THE ENGINE'S WORDS FOR WHAT HOLDS IT, as a wait rather than a failure:
  // nothing provisioning is claimed, and no force is offered.
  expect(screen.getByText(BLINK)).toBeTruthy();
  expect(screen.queryByText(/to finish provisioning/)).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();

  await act(() => vi.advanceTimersByTimeAsync(3_999));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);
  await act(() => vi.advanceTimersByTimeAsync(1));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm", "acme_crm", "acme"]);
  expect(done).toHaveBeenCalled();
});

// A CONDITION NO WAIT CLEARS CARRIES NO `Retry-After`, and its sentence says
// who acts: it is said at once with the way out, and nothing asks it again.
// Mutation: give a 503 naming no wait a wait of its own and a second DELETE
// goes.
test("a condition no wait clears is said at once and not asked again", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, (_kind, nth) => (nth === 0 ? condition(null, BUILDS) : null));
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);
  expect(screen.getByRole("alert").textContent).toContain(BUILDS);
  expect(screen.getByRole("button", { name: /anyway/i })).toBeTruthy();

  await act(() => vi.advanceTimersByTimeAsync(WAIT_WINDOW_MS));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm"]);
});

// THE WINDOW IS THE WHOLE WAIT, a hint's included: a wait that would end past
// it is not begun, so a condition naming thirty seconds is asked again once
// and said at thirty, not held to sixty. Mutation: test the window only after
// each refusal and the dialog sleeps past it and asks a third time.
test("a wait that would end past the window is not begun", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubSurfaces(sent, () => condition(30, BLINK));
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);

  await act(() => vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm", "acme_crm"]);
  expect(screen.getByRole("alert").textContent).toContain(BLINK);

  await act(() => vi.advanceTimersByTimeAsync(RETRY_AFTER_MAX_MS));
  await settled(() => sent.length);
  expect(deletes(sent)).toEqual(["acme_crm", "acme_crm"]);
});

/**
 * The engine's answer to a forced disconnect whose revision it stored and
 * whose activation the coordination store did not answer
 * (`configapi.RefuseActivationUnknown`): its code's own sentence, which asks
 * for a wait, a hint written for a client, the revision and its node, and the
 * undecided write's `Retry-After`.
 */
const STORED_UNANSWERED = () =>
  engineJson(
    {
      error: "unavailable",
      message: "Can't answer right now. Try again in a moment, or ask another node.",
      outcome: "unknown",
      stored_revision_id: "r-9",
      node: "n-2",
      hint: "revision r-9 was stored on node n-2 … send GET /config/revisions/r-9/diff",
    },
    503,
    { "Retry-After": "2" },
  );

/** A stuck Acme CRM's dialog, forced once and waited out past the window. */
async function forceOnce(sent: Sent[], answer: () => Response) {
  vi.useFakeTimers();
  stubSurfaces(sent, (_kind, nth) => (nth === 0 ? answer() : null));
  render(
    <DisconnectDialog
      name="Acme CRM"
      kinds={["acme_crm"]}
      stuck="the teardown keeps failing"
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect anyway" }));
  await settled(() => sent.length);
  await act(() => vi.advanceTimersByTimeAsync(WAIT_WINDOW_MS));
  await settled(() => sent.length);
}

/**
 * A FORCED DISCONNECT WHOSE OUTCOME IS UNKNOWN IS NOT SENT AGAIN, though its
 * 503 names a wait: the revision that drops the block was stored and the
 * coordination store did not answer its activation, so it may already be the
 * company, and sending it again makes another. Mutation: sit out every 503
 * naming a wait, an unknown outcome included, and a second forced DELETE goes.
 */
test("a forced disconnect whose outcome is unknown is not sent again", async () => {
  const sent: Sent[] = [];
  await forceOnce(sent, STORED_UNANSWERED);
  expect(sent.map((s) => s.body)).toEqual([{ remove_seats: false, force: true }]);
  expect(screen.queryByText(/to finish provisioning/)).toBeNull();
});

/**
 * AND IT IS SAID UNCONFIRMED, never failed: in the words every config write
 * says a stored, unconfirmed revision in, naming it, its node and the active
 * revision as where to look, with Configuration a link away. Never its code,
 * its sentence (which asks for a wait) or its client's hint, and no second
 * force, which stores another revision. Mutation: say it as `err.message`
 * beside Disconnect anyway, as the dialog did, and every line goes red.
 */
test("a forced disconnect whose outcome is unknown says how to look and offers no force", async () => {
  await forceOnce([], STORED_UNANSWERED);
  const said = screen.getByRole("alert");
  expect(within(said).getByText("Couldn’t confirm the disconnect")).toBeTruthy();
  expect(said.textContent).toContain(
    "The change was stored as revision r-9 on node n-2, and the fleet did not confirm it, so it " +
      "may or may not be running. Don't send it again. Open Configuration: if the active " +
      "revision is not r-9, revert to r-9 from the history, on node n-2.",
  );
  expect(said.textContent).not.toMatch(/unavailable|Try again in a moment|GET \/config/);
  expect(within(said).getByRole("link", { name: "Open Configuration" }).getAttribute("href")).toBe(
    "#/settings/config",
  );
  expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();
  // THE ORDINARY ASK STAYS: it stores no revision, and every step is idempotent.
  expect(screen.getByRole("button", { name: "Disconnect" })).toBeTruthy();
});

/**
 * A FORCE SOMETHING IN FRONT OF THE ENGINE ANSWERED is unknown too: a gateway
 * that gave up says nothing of a revision the engine may have stored, so it
 * is said as who answered and how to look, and not forced again, whether the
 * gateway answered a page or JSON of its own, whose words are not the
 * engine's. Mutations: read only the engine's `outcome: unknown` and the force
 * comes back over the gateway's page; say a gateway's JSON as `refusalText`
 * reads a refusal and its message is said as the answer.
 */
test.each([
  [
    "a page",
    () => new Response("<html>504 Gateway Time-out</html>", { status: 504 }),
    "A 504 came back without the engine's JSON, so something in front of it answered.",
  ],
  [
    "JSON of its own",
    () =>
      new Response(JSON.stringify({ error: "bad_gateway", message: "Upstream failed." }), {
        status: 502,
        headers: { "Content-Type": "application/json" },
      }),
    "Something in front of the engine answered 502.",
  ],
])(
  "a forced disconnect a gateway answered with %s is said unconfirmed and offers no force",
  async (_what, answer, who) => {
    const sent: Sent[] = [];
    await forceOnce(sent, answer);
    expect(screen.getByRole("alert").textContent).toContain(
      `${who} The change may or may not have landed. Open Configuration before trying again.`,
    );
    expect(screen.queryByText(/Upstream failed/)).toBeNull();
    expect(screen.queryByRole("button", { name: /anyway/i })).toBeNull();
    expect(sent).toHaveLength(1);
  },
);

/**
 * THE BANNER IS IN A PERSON'S WORDS, never a code: the engine's sentence where
 * its refusal named nothing more (a lost race answers no detail), and who
 * answered where the engine did not, whose `validation_error` is no refusal
 * of the company's settings. Mutation: say `err.message` as the banner did,
 * or read the settings' refusal by its code alone, and the code, the
 * gateway's words or its settings banner come back.
 */
test.each([
  [
    "the engine's sentence for a refusal naming nothing more",
    () =>
      engineJson(
        { error: "revision_advanced", message: "Somebody changed the configuration first." },
        409,
      ),
    "Somebody changed the configuration first.",
  ],
  [
    "who answered, for a gateway's settings refusal",
    () =>
      new Response(
        JSON.stringify({ error: "validation_error", detail: "roles[0].enabled: blocked" }),
        { status: 400 },
      ),
    "Something in front of the engine answered 400.",
  ],
])("a refused disconnect says %s", async (_what, answer, said) => {
  const sent: Sent[] = [];
  stubSurfaces(sent, () => answer());
  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await settled(() => sent.length);
  expect(screen.getByRole("alert").textContent).toContain(said);
  expect(screen.queryByText(/revision_advanced|roles\[0\]|settings refused it/)).toBeNull();
});

/**
 * AND A REFUSAL THAT IS NOT A RACE IS STILL TERMINAL.
 *
 * Retrying a status row the node could not write is a loop the fault does not
 * end, and the operator needs the banner and the way out rather than a spinner.
 */
test("a refusal that is not a race stops and offers the force", async () => {
  const sent: Sent[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      sent.push({
        method: init?.method ?? "GET",
        path: new URL(String(input), "http://engine.test").pathname,
        body: init?.body ? JSON.parse(String(init.body)) : null,
      });
      return engineJson(
        { error: "internal_error", detail: "the fleet status row could not be written" },
        503,
      );
    }),
  );

  render(
    <DisconnectDialog name="Acme CRM" kinds={["acme_crm"]} onClose={() => {}} onDone={() => {}} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));

  await waitFor(() => expect(screen.getByText(/status row could not be written/)).toBeTruthy());
  expect(screen.queryByText(/to finish provisioning/)).toBeNull();
  expect(sent.filter((s) => s.method === "DELETE")).toHaveLength(1);
});

// THE KEY THAT STAYS IS SAID BEFORE THE YES, where one was entered: the list
// after it came as a surprise beside "what Crewlet made is deleted". Mutation:
// say it whatever the form holds, or never.
test("the question says that a key that was entered stays", () => {
  const ask = (keys: boolean) => (
    <DisconnectDialog
      name="Acme"
      kinds={["acme"]}
      keys={keys}
      module={{ address: false }}
      onClose={() => {}}
      onDone={() => {}}
    />
  );
  const kept = "The key you entered stays under Secrets until you remove it there.";
  const { rerender } = render(ask(true));
  expect(screen.getByText(kept)).toBeTruthy();
  rerender(ask(false));
  expect(screen.queryByText(kept)).toBeNull();
});

// THE ENGINE REFUSES TO DISCONNECT WHAT THE COMPANY RUNS ON, so there is no yes
// to press: the dialog says which job to move first, and where. Mutation: ask
// the question all the same, and it is answered with a refusal.
test("an app that is the company's chat says what to move first, and asks nothing", () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(
    <DisconnectDialog
      name="Acme Chat"
      kinds={["acme_chat"]}
      keys
      jobs={[{ as: "chat", hint: "Conversations stay where they are." }]}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const dialog = screen.getByRole("dialog", { name: "Disconnect Acme Chat" });
  expect(dialog.textContent).toContain(
    "Acme Chat is your company’s chat, so it can’t be disconnected yet.",
  );
  expect(dialog.textContent).toContain("Conversations stay where they are.");
  expect(within(dialog).queryByRole("button", { name: "Disconnect" })).toBeNull();
  expect(within(dialog).getByRole("link", { name: "Choose another" }).getAttribute("href")).toBe(
    "#/company/integrations/acme_chat?tab=settings",
  );
  expect(sent).toEqual([]);
});

// THE ACCOUNTS CREWLET MADE DO NOT STAY: a module's program turns each off, and
// at an app that keeps none that is off deletes it, so the question may not
// promise that they stay. Mutation: say the one sentence of both.
test("the question says what becomes of the agents' accounts, whoever made them", () => {
  const ask = (agents: "gave" | "made") => (
    <DisconnectDialog
      name="Acme"
      kinds={["acme"]}
      module={{ address: false, agents }}
      onClose={() => {}}
      onDone={() => {}}
    />
  );
  const { rerender } = render(ask("made"));
  expect(screen.getByRole("alertdialog").textContent).toContain(
    "the account Crewlet made for it there is turned off or deleted.",
  );
  expect(screen.queryByText(/Its account there stays/)).toBeNull();
  expect(screen.queryByRole("checkbox")).toBeNull();
  rerender(ask("gave"));
  expect(screen.getByText(/Its account there stays/)).toBeTruthy();
});

// WHAT IS SENT IS WHAT WAS TICKED, at a module as at an app of the engine's own.
// Mutation: offer the choice and send remove_seats false whatever it says.
test("the accounts a module's program made can be removed with the connection", async () => {
  const bodies: unknown[] = [];
  vi.stubGlobal("fetch", (_: unknown, init?: RequestInit) => {
    bodies.push(JSON.parse(String(init?.body)));
    return Promise.resolve(engineJson({ disconnecting: true }, 202));
  });
  render(
    <DisconnectDialog
      name="Acme"
      kinds={["acme"]}
      module={{ address: false, agents: "made" }}
      accounts={{
        made: true,
        off: [
          { who: ["CEO"], steps: "Suspend its app." },
          { who: ["A", "B", "C", "D"], steps: "Block its account." },
        ],
      }}
      onClose={() => {}}
      onDone={() => {}}
    />,
  );
  const asked = screen.getByRole("alertdialog");
  expect(asked.textContent).toContain("For CEO: Suspend its app.");
  expect(asked.textContent).toContain("For each of A, B and 2 more: Block its account.");
  fireEvent.click(screen.getByRole("checkbox", { name: /Also remove the accounts/ }));
  expect(asked.textContent).not.toContain("Suspend its app.");
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(bodies).toEqual([{ remove_seats: true, force: false }]));
});

/** The question about a module's connection, with what is known of it so far. */
const asking = (known: Partial<Parameters<typeof DisconnectDialog>[0]>) => (
  <DisconnectDialog
    name="Acme"
    kinds={["acme"]}
    module={{ address: false, agents: "made" }}
    onClose={() => {}}
    onDone={() => {}}
    {...known}
  />
);
const yes = () => screen.getByRole("button", { name: /^Disconnect$/ });

/** What the question says, and what may be pressed in it. */
const asked = () => {
  const dialog = screen.getByRole("alertdialog");
  const buttons = within(dialog)
    .getAllByRole("button")
    .map((b) => b.textContent)
    .filter(Boolean);
  return { text: dialog.textContent, buttons };
};

// A DISCONNECT WAITS FOR THE APP, and an agent's tools go on until it has answered, so the
// question doesn't say that they stop at once. Mutation: say it without the "once".
test("disconnecting says that agents work there until it has finished", () => {
  render(asking({ module: { address: false, events: false, agents: "made" } }));
  expect(asked().text).toContain("Agents stop working in Acme once the disconnect has finished.");
});

// NOTHING IS TAKEN AWAY AT THE APP ANY MORE, so the question to disconnect anyway says what stays
// there and what a person does with it, and nothing of what the first one would have deleted.
// Mutation: keep the first question's steps or its choice, or its button beside the other.
test("disconnecting anyway says what stays, and takes one yes", () => {
  render(
    asking({
      stuck: "Acme could not be reached: the connection failed.",
      stuckOn: "vendor",
      keys: true,
      module: { address: false, events: true, agents: "made" },
      accounts: {
        made: true,
        who: ["Ada (crewlet-ada)", "Ben"],
        off: [{ who: ["Ada"], steps: "Delete its app." }],
      },
    }),
  );
  const { text, buttons } = asked();
  expect(text).toContain(
    "Agents stop working in Acme at once, and Crewlet takes nothing more away",
  );
  expect(text).toContain(
    "The accounts Crewlet made for Ada (crewlet-ada) and Ben stay at Acme and may still be on. Delete each there.",
  );
  expect(text).toContain("The key you entered stays under Secrets and still works at Acme.");
  expect(text).toContain("Acme may keep sending events until you remove Crewlet’s address there.");
  expect(text).toContain("What agents wrote there stays.");
  expect(text).not.toMatch(/Delete its app|is deleted|are deleted|turned off or deleted/);
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(buttons).toEqual(["Try again", "Cancel", "Disconnect anyway"]);
});

// WHAT IS NOT THERE IS NOT SAID TO STAY, and accounts that could not be read are not said to be
// gone. Mutation: say the one sentence of all of them.
test.each<[string, Parameters<typeof asking>[0], RegExp, RegExp | null]>([
  ["one account", { accounts: { made: true, who: ["Ada"] } }, /for Ada stays at Acme/, /for an/],
  [
    "accounts not read",
    { accounts: { made: true } },
    /for an agent stays at Acme and may still be on\. Delete it there if nothing else uses it\./,
    null,
  ],
  [
    "an account that another app uses",
    { accounts: { made: true, who: [], shared: [{ who: ["Ada"], at: ["Wiki"], unread: false }] } },
    /for Ada is also used for Wiki\. Keep it, and take away only its access to Acme/,
    /Delete/,
  ],
  [
    "several that other apps use",
    {
      accounts: {
        made: true,
        who: [],
        shared: [{ who: ["Ada", "Ben"], at: ["Mail", "Wiki"], unread: false }],
      },
    },
    /for Ada and Ben are also used for Mail and Wiki\. Keep them, and take away only their access to Acme/,
    /Delete/,
  ],
  [
    "an account that another app may use",
    { accounts: { made: true, who: [], shared: [{ who: ["Ada"], at: ["Wiki"], unread: true }] } },
    /for Ada may also be used for Wiki, which Crewlet could not check\. Delete it only if it isn’t\./,
    /Delete it there|is also used/,
  ],
  ["no account left", { accounts: { made: false, who: [] } }, /wrote there stays/, /Delete/],
  [
    "accounts that people gave",
    { module: { address: false, agents: "gave" } },
    /What each agent signs in with stays under Secrets .* Revoke it there: the account stays/,
    /Crewlet made/,
  ],
])("disconnecting anyway with %s", (_what, known, said, not) => {
  render(asking({ stuck: "It could not be reached.", stuckOn: "vendor", ...known }));
  expect(asked().text).toMatch(said);
  if (not) expect(asked().text).not.toMatch(not);
  expect(asked().text).not.toMatch(/sending events|The key you entered/);
});

// ONLY AN ACCOUNT THAT IS THIS APP'S ALONE IS TO BE DELETED, and each other one is named with what
// else uses it. Mutation: name them all in the first sentence.
test("disconnecting anyway tells an account to delete from one to keep", () => {
  const accounts = {
    made: true,
    who: ["Ada"],
    shared: [{ who: ["Ben"], at: ["Wiki"], unread: false }],
  };
  render(asking({ stuck: "It could not be reached.", stuckOn: "vendor", accounts }));
  const { text } = asked();
  expect(text).toContain("made for Ada stays at Acme and may still be on. Delete it there.");
  expect(text).toContain("made for Ben is also used for Wiki. Keep it");
});

// ASKING THE FIRST WAY AGAIN KEEPS WHAT WAS CHOSEN: the engine takes the last ask for the whole of
// it. Mutation: send the box as a new question has it, and the accounts are left there.
test("trying again asks for the accounts to go where they were asked to", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  render(asking({ stuck: "It could not be reached.", stuckOn: "vendor", removing: true }));
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  await waitFor(() => expect(sent.length).toBe(1));
  expect(sent[0]!.body).toEqual({ remove_seats: true, force: false });
});

// A FIRST TRY THAT FAILED IS THE SAME QUESTION, in the same dialog, and trying again is the first
// one once more. Mutation: leave the first question standing beside its failure.
test("a request that fails turns into the question to disconnect anyway", async () => {
  const sent: Sent[] = [];
  let fails = true;
  vi.stubGlobal("fetch", (_: unknown, init?: RequestInit) => {
    sent.push({ method: "DELETE", path: "", body: JSON.parse(String(init?.body)) });
    return Promise.resolve(
      fails
        ? engineJson({ error: "internal_error", detail: "It could not be written." }, 500)
        : engineJson({ disconnecting: true, orphaned_secrets: ["ACME_KEY"] }, 202),
    );
  });
  render(asking({ accounts: { made: true, who: ["Ada"], off: [] } }));
  fireEvent.click(screen.getByRole("checkbox", { name: /Also remove the accounts/ }));
  fireEvent.click(yes());
  expect(await screen.findByRole("alertdialog", { name: "Disconnect Acme anyway" })).toBeTruthy();
  expect(asked().text).toContain("It could not be written.");
  expect(asked().text).toContain("The account Crewlet made for Ada stays at Acme");
  fails = false;
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(await screen.findByRole("dialog", { name: "Disconnecting Acme" })).toBeTruthy();
  expect(sent.map((s) => s.body)).toEqual([
    { remove_seats: true, force: false },
    { remove_seats: true, force: false },
  ]);
});

// PRESSED WHILE IT IS STILL BEING READ, the question was never asked whole: nobody
// was offered to remove the accounts, and afterwards Crewlet can't. Mutation: leave
// the button pressable, or say nothing of what it waits for.
test("the question waits until what the agents have there is known", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  const { rerender } = render(asking({ accounts: "reading" }));
  expect(screen.getByText("Looking at what your agents have at Acme…")).toBeTruthy();
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(screen.queryByText(/turned off or deleted/)).toBeNull();
  fireEvent.click(yes());
  await settled();
  expect(sent).toEqual([]);

  rerender(asking({ accounts: { made: true, off: [{ who: ["CEO"], steps: "Suspend it." }] } }));
  expect(screen.queryByText(/Looking at/)).toBeNull();
  expect(screen.getByText("For CEO: Suspend it.")).toBeTruthy();
  expect(screen.getByRole("checkbox", { name: /Also remove the accounts/ })).toBeTruthy();
  fireEvent.click(yes());
  await waitFor(() => expect(sent.length).toBe(1));
});

test("the question waits until what the company uses the app for is known", async () => {
  const sent: Sent[] = [];
  stubFetch(sent);
  const { rerender } = render(asking({ module: undefined, jobs: "reading" }));
  expect(screen.getByText("Looking at what your company uses Acme for…")).toBeTruthy();
  fireEvent.click(yes());
  await settled();
  expect(sent).toEqual([]);
  rerender(asking({ module: undefined, jobs: [] }));
  fireEvent.click(yes());
  await waitFor(() => expect(sent.length).toBe(1));
});

// NOT KNOWING IS NO REASON TO HIDE A CHOICE that only this disconnect has, nor to
// hold somebody who disconnects an app because it is down. Mutation: offer nothing
// where the steps are missing, or wait for an answer that never comes.
test("a question whose answer can't be read offers the removal and can be answered", async () => {
  vi.useFakeTimers();
  const sent: Sent[] = [];
  stubFetch(sent);
  render(asking({ accounts: "reading" }));
  await act(() => vi.advanceTimersByTimeAsync(10_000));
  expect(screen.queryByText(/Looking at/)).toBeNull();
  expect(screen.getByText(/turned off or deleted/)).toBeTruthy();
  fireEvent.click(screen.getByRole("checkbox", { name: /Also remove the accounts/ }));
  fireEvent.click(yes());
  await act(() => vi.advanceTimersByTimeAsync(0));
  expect(sent[0]?.body).toEqual({ remove_seats: true, force: false });
});

// FORCING IS REFUSED BY THE SAME RULE: the engine asks for something else to be done
// first. Mutation: offer the force after every refusal.
test("a disconnect that something else has to come before offers no force", async () => {
  const says = "Acme is the company's chat, so it can't be disconnected.";
  vi.stubGlobal("fetch", () =>
    Promise.resolve(engineJson({ error: "conflict", detail: says }, 409)),
  );
  render(asking({ module: undefined }));
  fireEvent.click(yes());
  expect(await screen.findByText(says)).toBeTruthy();
  expect(screen.queryByRole("button", { name: /anyway/ })).toBeNull();
  expect(screen.queryByText(/Disconnecting anyway/)).toBeNull();
});

// WHAT SSH'S DISCONNECT TAKES AND LEAVES, and nothing of an app that makes
// accounts or registers webhooks. Mutation: say a module's question of it.
test("SSH's question says what goes, what stays and how to end a server's trust", () => {
  const ask = (servers?: number) => (
    <DisconnectDialog
      name="SSH"
      kinds={["ssh"]}
      keys
      servers={servers}
      onClose={() => {}}
      onDone={() => {}}
    />
  );
  const { rerender } = render(ask(3));
  const said = () => screen.getByRole("alertdialog").textContent;
  expect(said()).toContain("Agents stop reaching your servers.");
  expect(said()).toContain("The list of 3 servers and what each allows is removed.");
  expect(said()).toContain("The certificate authority stays under Secrets");
  expect(said()).toContain("needs no new setup when you add it again under the same ID.");
  expect(said()).not.toMatch(/webhook|account|key you entered|revoke/i);
  expect(screen.queryByRole("checkbox")).toBeNull();
  expect(
    screen.getByRole("link", { name: /take Crewlet’s line off the server/ }).getAttribute("href"),
  ).toContain("/integrations/ssh/#disconnecting-ssh");
  rerender(ask(1));
  expect(said()).toContain("The list of 1 server and what it allows is removed.");
  rerender(ask());
  expect(said()).toContain("The list of servers and what each allows is removed.");
  rerender(ask(0));
  expect(said()).not.toContain("The list of");
});

// NOTHING IS LEFT TO REVOKE once SSH is gone: the question said the authority
// stays, so the dialog closes. Mutation: list what is left sealed, as of a
// module.
test("SSH's disconnect asks nothing more once it is asked for", async () => {
  const sent: Sent[] = [];
  stubFetchWithOrphans(sent, { ssh: ["SSH_CERTIFICATE_AUTHORITY"] });
  const closed = vi.fn();
  render(<DisconnectDialog name="SSH" kinds={["ssh"]} onClose={closed} onDone={() => {}} />);
  fireEvent.click(screen.getByRole("button", { name: "Disconnect" }));
  await waitFor(() => expect(closed).toHaveBeenCalled());
  expect(screen.queryByText("SSH_CERTIFICATE_AUTHORITY")).toBeNull();
});
