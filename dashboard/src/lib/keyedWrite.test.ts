/**
 * A keyed write's refusal: the access to ask an admin for where that access is
 * the way past the rule, and the engine's own words everywhere else.
 */

import { afterEach, expect, test, vi } from "vitest";
import { keyedWrite } from "./keyedWrite.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

function answer(status: number, body: unknown) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => new Response(JSON.stringify(body), { status, headers: ENGINE_HEADERS })),
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
});

test("a refusal some access clears names that access, once", async () => {
  answer(403, {
    error: "unauthorized",
    message: "You don't have the access this needs (Worklet). Ask an admin for it.",
    reason: "no_grant",
    grants: ["worklet"],
  });
  const got = await keyedWrite({ method: "PATCH", path: "/artifacts/a", key: "k" });
  expect(got.kind === "refused" && got.text).toBe(
    "You need Worklet access for this. Ask an admin.",
  );
});

// AN ARTIFACT'S ROLE NAMES THE ADMIN OVERRIDE beside the share its owner
// makes, and that override is no remedy to send a reader to. Mutation: decide
// by the grants alone and this tells them they need Admin access.
test("a role on an artifact names no access, and is the engine's own sentence", async () => {
  const said =
    "Your role on this doesn't allow that. Whoever owns it can share it with you at a higher one.";
  answer(403, {
    error: "unauthorized",
    message: said,
    reason: "role",
    role: "editor",
    grants: ["admin"],
  });
  const got = await keyedWrite({ method: "PATCH", path: "/artifacts/a", key: "k" });
  expect(got.kind === "refused" && got.text).toBe(said);
});

// AN UNDECIDED WRITE CARRIES THE ENGINE'S WAIT, read by `retryAfterMs`: its
// 503's Retry-After, bounded at thirty seconds; a zero, an unvouched outcome
// (which carries no header) and no answer at all carry none, so nothing sends
// the write again on a timer of its own. So does a write that landed and
// whose answer the node could not read back yet: the same request under its
// key hands back what it made once the engine's wait has passed.
// Mutation: carry a wait of the client's own where the engine named none, or
// drop the engine's from either answer, and a caller sends it again early or
// never.
test("an unknown answer carries the wait the engine named, and none where it named none", async () => {
  const RETRY_AFTER = (after: number) => ({ "Retry-After": String(after) });
  const unread = (outcome: string) => ({ outcome, detail: "It was made; ask again for it." });
  for (const [what, respond, wait] of [
    ["two seconds", () => undecided({}, RETRY_AFTER(2)), 2_000],
    ["an hour, bounded", () => undecided({}, RETRY_AFTER(3600)), 30_000],
    ["zero", () => undecided({}, RETRY_AFTER(0)), undefined],
    ["unvouched", () => undecided({ unvouched: true }, {}), undefined],
    ["no answer", () => Promise.reject(new TypeError("Failed to fetch")), undefined],
    ["landed, unread", () => undecided(unread("applied"), RETRY_AFTER(2)), 2_000],
    ["landed, unread, zero", () => undecided(unread("pending"), RETRY_AFTER(0)), undefined],
  ] as const) {
    vi.stubGlobal("fetch", vi.fn(respond));
    const got = await keyedWrite({ method: "POST", path: "/artifacts/a/data/writes", key: "k" });
    expect(got.kind, what).toBe("unknown");
    expect(got.kind === "unknown" ? got.retryAfterMs : got.kind, what).toBe(wait);
  }
});

// A WRITE SENT WITH NO KEY CARRIES NO WAIT, whatever its 503 named: on a route
// that reads no key the same request sent again is a new write, which no timer
// may make; its retry is the person's, and its words say it makes a new one.
// Mutation: carry the engine's wait on a keyless answer, and a caller that
// sends an undecided write again on it makes a second one.
test("an unknown answer to a write sent with no key carries no wait, since sent again it makes a new one", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(() => undecided({ op_id: undefined }, { "Retry-After": "2" })),
  );
  const got = await keyedWrite({ method: "POST", path: "/a/route/reading/no/key" });
  expect(got).toEqual({
    kind: "unknown",
    key: "",
    text: "The engine could not confirm whether this landed. Try again: this makes a new one.",
  });
});

// A GATEWAY'S JSON NAMES NOTHING OF THE ENGINE'S: no step that landed, no
// outcome, no operation key and no sentence (`RestError.unanswered`), so a
// write it answered is said unconfirmed in the reader's words and, keyed, sent
// again under the key the press made.
// Mutation: read the body whoever wrote it, and the gateway's detail replaces
// the next step, its steps are said changed, its outcome reads as a landed
// write and its key replaces the press's.
test("a write a gateway answered names no step, outcome, key or sentence of the engine's", async () => {
  const gateway = (body: Record<string, unknown>) =>
    vi.fn(async () => new Response(JSON.stringify(body), { status: 503 }));
  vi.stubGlobal(
    "fetch",
    gateway({ error: "unavailable", detail: "Upstream overloaded", landed: ["move"] }),
  );
  expect(await keyedWrite({ method: "POST", path: "/a/route/reading/no/key" })).toEqual({
    kind: "unknown",
    key: "",
    text: "No answer came back, so nothing here knows whether this landed. Try again: this makes a new one.",
  });
  vi.stubGlobal(
    "fetch",
    gateway({ error: "unavailable", outcome: "applied", op_id: "theirs", detail: "Made it" }),
  );
  expect(await keyedWrite({ method: "POST", path: "/artifacts/a/data/writes", key: "k" })).toEqual({
    kind: "unknown",
    key: "k",
    text: "Try again. It won’t happen twice.",
  });
});

// THE ENGINE'S `unreadable_body` REFUSED THE WRITE: its body did not reach the
// engine whole, so nothing was stored, and the person is told so in the
// engine's words, never left with a write nobody could confirm. A body the
// reader could not read stays one, under the engine's mark or not
// ([RestError.unread]).
// Mutations: read that code as the reader's own state, and the engine's
// refusal is a write sent again under its key; name the reader's state with
// it, and an answer cut short is a refusal.
test("the engine's unreadable_body refused the write; a body nobody could read is unknown", async () => {
  answer(400, {
    error: "unreadable_body",
    message: "The request body did not arrive in full. Send it again.",
    detail: "The upload didn't arrive in full, so nothing was stored. Send it again.",
  });
  const write = { method: "PUT", path: "/worklet/files/ENG/report.md", key: "k" } as const;
  expect(await keyedWrite(write)).toMatchObject({
    kind: "refused",
    text: "The upload didn't arrive in full, so nothing was stored. Send it again.",
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () => new Response('{"error":"unreadable_bo', { status: 400, headers: ENGINE_HEADERS }),
    ),
  );
  expect(await keyedWrite(write)).toEqual({
    kind: "unknown",
    key: "k",
    text: "Try again. It won’t happen twice.",
  });
});

/** The engine's 503 for a write it could not decide, with what extra says and these headers. */
async function undecided(extra: Record<string, unknown>, headers: Record<string, string>) {
  return new Response(
    JSON.stringify({ error: "unavailable", outcome: "unknown", op_id: "k", ...extra }),
    {
      status: 503,
      headers: { ...ENGINE_HEADERS, ...headers },
    },
  );
}
