// @vitest-environment node
/**
 * What a screen says when the engine refused it.
 *
 * The sentence a refusal ON AUTHORITY is drawn with — the access it names —
 * is `lib/access.ts`'s (`needsWords`, held by `access.test.ts`); what is held
 * here is the rest: the engine's own words for a code, and the grants read
 * off the envelope.
 */

import { expect, test, vi } from "vitest";

import { authorityWords, engineWords, refusalText } from "./refusal.ts";
import { readFault, readRefusal, RestError, refusedGrants } from "~/protocol/rest.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

/** A refusal the engine wrote: its envelope under its mark ([RestError.marked]). */
function engine(status: number, body: Record<string, unknown>, retryAfter: number | null = null) {
  return new RestError(status, body, retryAfter, true);
}

// THE SIGN-IN SURFACE'S WORDS ARE THE ENGINE'S. A failed sign-in is one
// refusal on purpose, so the only sentence a person may be shown for it is
// the one the engine wrote for its code.
test("a refusal with no detail is the engine's own sentence, and nothing else", () => {
  const err = engine(401, {
    error: "sign_in_refused",
    message: "Those sign-in details were not accepted. Check them and try again.",
  });
  expect(refusalText(err)).toBe(
    "Those sign-in details were not accepted. Check them and try again.",
  );
});

test("a refusal that names what to change says it, with its hint, as sentences", () => {
  const err = engine(400, {
    error: "invalid_body",
    message:
      "The request body is not one this endpoint accepts — its shape, or a value in it — and nothing was changed.",
    detail: "That code doesn’t match.",
    hint: "Check that your authenticator app shows the right account and your device’s clock is correct.",
  });
  expect(refusalText(err)).toBe(
    "That code doesn’t match. Check that your authenticator app shows the right account and your device’s clock is correct.",
  );
});

// AN ADDRESS LEADING THE ENGINE'S DETAIL IS A VALUE (`internal/api/auth`'s
// cross-site refusal names the origin first), so it is not capitalised.
test("a refusal whose detail opens with an address keeps the address as written", () => {
  const err = engine(403, {
    error: "csrf_origin",
    message: "This request came from a page this deployment does not serve.",
    detail: "http://localhost:5199 isn't an address for this deployment.",
    hint: "Set this deployment's address in `api.external_url`, and any other hostname in `api.auth.allowed_origins`.",
  });
  expect(refusalText(err)).toBe(
    "http://localhost:5199 isn't an address for this deployment. Set this deployment's address in `api.external_url`, and any other hostname in `api.auth.allowed_origins`.",
  );
});

test("a throttled attempt says how long, from its Retry-After", () => {
  const err = engine(429, { error: "throttled", message: "Too many failed attempts." }, 1);
  expect(refusalText(err)).toBe("Too many failed attempts. Try again in 1s.");
  // A LONG WAIT IS A TIME TO PLAN BY, never a count of seconds to divide.
  const long = engine(429, { error: "throttled", message: "Too many failed attempts." }, 81155);
  expect(refusalText(long)).toBe("Too many failed attempts. Try again in 22h 33m.");
});

// THE WAIT A SCREEN HOLDS IS THE ONE SAID: the sign-in button counts its
// header down bounded at thirty seconds, so its refusal names that wait, and a
// screen holding none names the header's. Mutation: say the header whatever
// the screen holds, and the button and its refusal name two waits.
test("a throttled attempt a screen holds says the wait it holds", () => {
  const month = engine(
    429,
    { error: "throttled", message: "Too many failed attempts." },
    30 * 24 * 60 * 60,
  );
  expect(refusalText(month, 30)).toBe("Too many failed attempts. Try again in 30s.");
  expect(refusalText(month)).toBe("Too many failed attempts. Try again in 30d.");
});

// NOBODY ANSWERED, so nothing here may say anything was refused.
test("a request the engine never answered is not called a refusal", () => {
  const err = new RestError(0, { detail: "Failed to fetch" });
  expect(refusalText(err)).toBe("No answer came back from the engine. Failed to fetch.");
  expect(refusalText(err)).not.toMatch(/refused|not accepted/);
});

// AN ANSWER IS THE ENGINE'S BY ITS MARK, NEVER BY ITS BODY ([RestError.unanswered]):
// a gateway answers JSON with an `error`, a `message`, a `detail` and a `hint`
// of its own, and the same body reads as the engine's refusal only under the
// engine's mark. Mutation: decide by the body's code, as refusalText did, and
// the gateway's answer reads "The engine refused this (forbidden)." or its own
// sentence in the engine's place.
test("a gateway's JSON is something in front of the engine; the engine's is its refusal", () => {
  const body = {
    error: "forbidden",
    message: "Request blocked.",
    detail: "the request matched a rule",
    hint: "ask whoever runs the gateway",
  };
  expect(refusalText(new RestError(403, body))).toBe(
    "Something in front of the engine answered 403.",
  );
  expect(refusalText(engine(403, body))).toBe(
    "The request matched a rule. Ask whoever runs the gateway.",
  );
  // AND NO CODE AT ALL is no refusal of the engine's either.
  expect(refusalText(new RestError(404, { message: "Not here." }))).toBe(
    "Something in front of the engine answered 404.",
  );
});

// A 429'S WAIT IS SAID WHOEVER WROTE IT, the header's as named where no wait is
// held (the sign-in button holds its own, `throttledWaitMs`): the words say the
// wait, never the gateway's own sentence beside it.
test("a gateway's 429 says who answered and the wait its header names", () => {
  const err = new RestError(429, { error: "rate_limited", message: "Slow down." }, 45);
  expect(refusalText(err)).toBe("Something in front of the engine answered 429. Try again in 45s.");
});

// A BODY THE READER COULD NOT READ is said in the reader's own sentence
// (`readRefusal`'s), which says nothing of what the engine did, and claims who
// answered only where that is known. Under the engine's mark, which only the
// engine sets, it came back but could not be read (a refusal of the engine's
// cut short on the way, a body naming no code), so nothing here knows what it
// said; without the mark, something in front of the engine answered.
// Mutation: say the unmarked sentence whatever the mark, as `readRefusal` did,
// or read a JSON body under the mark that names no code as something in front
// of the engine's, and a marked row claims something in front answered.
test("an unreadable answer under the engine's mark says it could not be read, claiming no one answered", async () => {
  const cut = "A 502 came back but could not be read, so nothing here knows what it said.";
  const rows: [string, Response, string][] = [
    [
      "the engine's refusal cut short",
      new Response('{"error":"evic', {
        status: 502,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      }),
      cut,
    ],
    [
      "a page under the mark",
      new Response("<html>bad gateway</html>", { status: 502, headers: ENGINE_HEADERS }),
      cut,
    ],
    ["nothing under the mark", new Response(null, { status: 502, headers: ENGINE_HEADERS }), cut],
    [
      "JSON naming no code under the mark",
      new Response(JSON.stringify({ message: "Not here." }), {
        status: 404,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      }),
      "A 404 came back but could not be read, so nothing here knows what it said.",
    ],
    [
      "a page without the mark",
      new Response("<html>bad gateway</html>", { status: 502 }),
      "A 502 came back without the engine's JSON, so something in front of it answered.",
    ],
  ];
  for (const [what, response, said] of rows) {
    const err = await readRefusal(response);
    expect([err.unread, err.unanswered, err.code], what).toEqual([true, true, ""]);
    expect(refusalText(err), what).toBe(said);
    if (err.marked) expect(refusalText(err), what).not.toMatch(/in front|did not answer/);
  }
});

// A PROGRAM'S EXCEPTION IS NEVER SAID AS THE DASHBOARD'S WORDS: anything but a
// RestError is a fault of the page's own (a draft or a merge that threw on
// what it was handed), said in one sentence that holds whatever threw, and
// the fault still reaches the console, as every uncaught error does.
// Mutations: say the exception's message, as refusalText did, and "Rows is not
// iterable." is drawn; drop the rethrow, and the fault is lost.
test("a fault of the page's own is said as one, never in its exception's words", () => {
  vi.useFakeTimers();
  try {
    const fault = new TypeError("rows is not iterable");
    expect(refusalText(fault)).toBe("This could not be done.");
    expect(() => vi.runOnlyPendingTimers()).toThrow(fault);
  } finally {
    vi.useRealTimers();
  }
});

// A READ WHOSE OWN CODE THREW reaches a screen as the RestError `useRest` made
// of it ([RestError.fault]), its exception already said there. It is said as
// the fault it is, never as who answered or as what came back, of which it
// knows nothing, and never thrown a second time. Mutations: read it by its
// status, and it says something in front of the engine answered 502; throw
// it again where it is said, and the fault is said twice.
test("a read whose own code threw is said as a fault, and not thrown again", () => {
  vi.useFakeTimers();
  try {
    const err = readFault();
    expect(refusalText(err)).toBe("This could not be done.");
    expect(authorityWords("Reading this", err)).toBe("This could not be done.");
    expect(() => vi.runOnlyPendingTimers()).not.toThrow();
  } finally {
    vi.useRealTimers();
  }
});

// EVERY CODE IS THE ENGINE'S TO WRITE ([answeredByEngine]): its `400
// unreadable_body` is a request body that did not reach it whole, refused with
// nothing done, said in its own sentence and never as an answer something in
// front of it wrote. Mutation: read the code as the reader's own state, and
// it says "Something in front of the engine answered 400."
test("the engine's own unreadable_body is its refusal, in its sentence", () => {
  const err = engine(400, {
    error: "unreadable_body",
    message: "The request body did not arrive in full. Send it again.",
  });
  expect(err.unanswered).toBe(false);
  expect(refusalText(err)).toBe("The request body did not arrive in full. Send it again.");
});

// NO BODY CLAIMS THE READER'S OWN STATE ([RestError.unread]): a gateway's JSON
// naming `unreadable_body` is a gateway's answer, and its words are never said
// as the reader's sentence. Mutation: take the reader's state from the body's
// code, and the gateway's words are said.
test("a gateway's JSON naming unreadable_body says who answered, never its words", () => {
  const err = new RestError(400, {
    error: "unreadable_body",
    detail: "your session ended, so sign in again at the address below",
  });
  expect(refusalText(err)).toBe("Something in front of the engine answered 400.");
});

test("the grants are read off the envelope, and nothing else is taken for one", () => {
  expect(refusedGrants({ error: "unauthorized", grants: ["admin", 3, null] })).toEqual(["admin"]);
  expect(refusedGrants({ error: "unauthorized" })).toEqual([]);
  expect(refusedGrants(null)).toEqual([]);
  expect(refusedGrants("not a body")).toEqual([]);
});

// A REFUSAL ON AUTHORITY IS TOLD BY WHAT REFUSED, never by whether it named
// access: only the engine's 401 asks for a sign-in. A 403 naming no access went to the
// sign-in sentence too, so on Audit, Secrets, the backups dialog and
// Integrations a signed-in person a rule refused was told to sign in, while
// every screen drawing the same refusal through QueryState said no access.
//
// Mutation: answer a 403 naming no access with the sign-in sentence, or tell
// a socket refusal apart from the same refusal over REST, and a row goes red.
test("only a 401 asks for a sign-in; a rule's refusal is the rule's own words", () => {
  const signIn = "Sign in to see this.";
  const rows: [string, RestError | Parameters<typeof authorityWords>[1], string][] = [
    ["a 401", engine(401, { error: "invalid_token" }), signIn],
    [
      "a rule naming access",
      engine(403, { error: "unauthorized", reason: "no_grant", grants: ["admin"] }),
      "Taking a backup needs Admin access. An admin can give it to you.",
    ],
    [
      "the same rule on the socket",
      { reason: "no_grant", grants: ["admin"] },
      "Taking a backup needs Admin access. An admin can give it to you.",
    ],
    [
      "a rule naming none",
      engine(403, { error: "unauthorized", reason: "token_refused", grants: [] }),
      "Access tokens can’t do this. Sign in as yourself.",
    ],
    [
      "a refusal saying nothing more",
      engine(403, { error: "unauthorized" }),
      "You don’t have access to this.",
    ],
    ["a socket refusal saying nothing more", null, "You don’t have access to this."],
  ];
  for (const [what, refused, said] of rows) {
    expect(authorityWords("Taking a backup", refused), what).toBe(said);
  }
  for (const [what, refused] of rows.slice(1)) {
    expect(authorityWords("Taking a backup", refused), what).not.toBe(signIn);
  }
});

// A PROOF GONE STALE NAMES THE ACCESS THAT ADMITTED THE READER, so a step-up
// they did not confirm is the engine's sentence for it, never "needs Admin
// access" to an admin. Mutation: name the access any 403 carries and this
// fails.
test("a 403 whose rule access does not clear is the engine's sentence, whatever it names", () => {
  const stale = engine(403, {
    error: "step_up_required",
    message: "Confirm it's you to do this, then try again.",
    reason: "step_up",
    window: "step_up",
    grants: ["admin"],
  });
  expect(authorityWords("Taking a backup", stale)).toBe(
    "Confirm it's you to do this, then try again.",
  );
});

// A 401 OR 403 THE ENGINE DID NOT WRITE IS NO REFUSAL ON AUTHORITY
// ([RestError.unauthorized]): no access is lacking that any grant gives, no
// session the engine refused that a sign-in repairs, and the gateway's
// sentence is not the engine's for its code. Mutation: read either by its
// status alone, as the getter did, or word it here from its body, and the
// gateway's answer reads as a grant to ask for, a sign-in or its own sentence.
test("a gateway's 401 or 403 is said as who answered, never as access, a sign-in or its sentence", () => {
  const gateway = new RestError(403, {
    error: "unauthorized",
    reason: "no_grant",
    grants: ["admin"],
    message: "Forbidden.",
  });
  expect(gateway.unauthorized).toBe(false);
  expect(authorityWords("Taking a backup", gateway)).toBe(
    "Something in front of the engine answered 403.",
  );
  const proxy = new RestError(401, { error: "invalid_token", message: "Sign in at the proxy." });
  expect([proxy.unauthorized, proxy.needsSignIn]).toEqual([false, false]);
  expect(authorityWords("Taking a backup", proxy)).toBe(
    "Something in front of the engine answered 401.",
  );
  expect(authorityWords("Taking a backup", engine(401, { error: "invalid_token" }))).toBe(
    "Sign in to see this.",
  );
});

// THE ENGINE'S WORDS, NEVER ITS BARE CODE: its detail, else its sentence for
// the code, else the dashboard's words for a code it wrote none for, which
// every screen saying an engine refusal without its hint draws. Mutation: fall
// back to the code, as `RestError.message` does, and the last row reads it.
test("an engine refusal's words are its detail, its sentence, or the dashboard's for its code", () => {
  const rows: [Record<string, unknown>, string][] = [
    [{ error: "conflict", message: "It moved.", detail: "The group moved." }, "The group moved."],
    [{ error: "conflict", message: "It moved." }, "It moved."],
    [{ error: "conflict" }, "The engine refused this (conflict)."],
  ];
  for (const [body, said] of rows) expect(engineWords(engine(409, body))).toBe(said);
});
