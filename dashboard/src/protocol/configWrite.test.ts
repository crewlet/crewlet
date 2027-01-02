/**
 * The one /config write path keeps its contracts: a transport that resolves
 * with every answer and rejects only on an abort; every write conditional on
 * the revision it edited; and every refusal read one way, whichever screen
 * made the write.
 */

import { afterEach, describe, expect, test, vi } from "vitest";
import {
  classifyConfigRefusal,
  introducedWarnings,
  isUnsealedRefusal,
  notServingSentence,
  unsettledSentence,
  warningWords,
  type ConfigUnsettled,
} from "./configAnswer.ts";
import {
  answerOf,
  configTransport,
  createEntity,
  dryRunCreate,
  dryRunEntity,
  dryRunPatch,
  getConfig,
  dryRunDocument,
  readConfigText,
  getEntity,
  outcomeOf,
  putEntity,
  readConfig,
  readEntity,
  reloadConfig,
  revertRevision,
  saveDocument,
  savePatch,
} from "./configWrite.ts";
import type { ConfigWarning } from "./types.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";

afterEach(() => {
  vi.unstubAllGlobals();
});

function stub(respond: (url: string, init: RequestInit) => Promise<Response>) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string, init: RequestInit) => {
      calls.push({ url, init });
      return respond(url, init);
    }),
  );
  return calls;
}

const json = (payload: unknown, status: number, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(payload), {
    status,
    headers: { ...ENGINE_HEADERS, "Content-Type": "application/json", ...headers },
  });

// A REFUSAL IS AN ANSWER. The scheduler and the save classify the status and
// the body; a transport that threw on a 409 would report a conflict as an
// engine that could not be reached.
test("a refusal resolves with the engine's status and body", async () => {
  stub(async () => json({ error: "revision_advanced", current_revision_id: "r2" }, 409));
  const answer = await configTransport.send(
    {
      method: "PATCH",
      path: "/config",
      query: { dry_run: "true" },
      contentType: "application/merge-patch+json",
      headers: { "If-Match": '"r1"' },
      body: { name: "Acme" },
    },
    new AbortController().signal,
  );
  expect(answer.status).toBe(409);
  expect(answer.body).toEqual({ error: "revision_advanced", current_revision_id: "r2" });
});

// NOTHING CAME BACK, which status 0 says: the answer names no code, which is
// the engine's to write, whether the request or the call itself failed.
// Mutation: name it `unreachable` again, and the answer carries a code.
test("a request that never reached the engine resolves as status 0, naming no code", async () => {
  stub(() => Promise.reject(new TypeError("Failed to fetch")));
  const answer = await configTransport.current(new AbortController().signal);
  expect([answer.status, answer.body]).toEqual([0, { detail: "Failed to fetch" }]);
  expect(await answerOf(Promise.reject(new TypeError("boom")))).toEqual({
    status: 0,
    body: { detail: "boom" },
    etag: null,
    fromEngine: false,
  });
});

// A SUPERSEDED CHECK IS NOT AN UNREACHABLE ENGINE. The check runner drops an
// aborted request; counting it as a failure would back off for nothing.
test("an aborted request rejects rather than resolving as unreachable", async () => {
  stub(
    (_url, init) =>
      new Promise((_resolve, reject) =>
        init.signal?.addEventListener("abort", () =>
          reject(new DOMException("aborted", "AbortError")),
        ),
      ),
  );
  const controller = new AbortController();
  const pending = configTransport.current(controller.signal);
  controller.abort();
  await expect(pending).rejects.toMatchObject({ name: "AbortError" });
});

test("a success carries the entity tag that names the revision", async () => {
  stub(async () => json({ name: "Acme" }, 200, { ETag: '"r1"' }));
  const answer = await configTransport.current(new AbortController().signal);
  expect(answer).toEqual({ status: 200, body: { name: "Acme" }, etag: '"r1"', fromEngine: true });
});

test("a revision is read by its id, encoded into the path", async () => {
  const calls = stub(async () => json({ revision_id: "a/b" }, 200));
  await configTransport.revision("a/b", new AbortController().signal);
  expect(new URL(calls[0]!.url).pathname).toBe("/config/revisions/a%2Fb");
});

test("the dry run and the save carry exactly the request the model built", async () => {
  const calls = stub(async () => json({ valid: true }, 200));
  await configTransport.send(
    {
      method: "PUT",
      path: "/config",
      query: { dry_run: "true" },
      contentType: "application/json",
      headers: { "If-None-Match": "*" },
      body: { name: "Acme" },
    },
    new AbortController().signal,
  );
  const { url, init } = calls[0]!;
  expect(init.method).toBe("PUT");
  expect(new URL(url).search).toBe("?dry_run=true");
  expect((init.headers as Record<string, string>)["If-None-Match"]).toBe("*");
  expect(init.body).toBe(JSON.stringify({ name: "Acme" }));
});

const never = () => new AbortController().signal;

describe("the helpers every /config writer uses", () => {
  test("a read names the revision it is of, so a write can be conditional on it", async () => {
    stub(async () => json({ name: "Acme" }, 200, { ETag: '"r7"' }));
    expect(await getConfig(never())).toEqual({
      kind: "document",
      document: { name: "Acme" },
      etag: '"r7"',
    });
  });

  test("no company yet is its own answer, not a refusal", async () => {
    stub(async () => json({ error: "no_active_revision" }, 404));
    expect(await getConfig(never())).toEqual({ kind: "none" });
  });

  // A 404 SOMETHING IN FRONT OF THE ENGINE WROTE IS NO COMPANY MISSING, nor an
  // entity: it says nothing of the document ([RestError.unanswered]), so each
  // read is the unsettled answer it is, holding none of the gateway's words
  // or its code as a detail.
  // Mutation: read any 404 as none, and the gateway's says no company yet.
  test("a gateway's 404 to a read is no document and no entity missing", async () => {
    stub(async () => new Response(JSON.stringify({ error: "not_found" }), { status: 404 }));
    const unsettled = { kind: "unsettled", answered: false, status: 404, detail: "" };
    expect(await getConfig(never())).toEqual(unsettled);
    expect(await readConfigText(never())).toEqual(unsettled);
    expect(await getEntity("roles", "ghost", never())).toEqual(unsettled);
  });

  // A DOCUMENT NO WRITE CAN BE CONDITIONAL ON is refused rather than handed
  // over: every write after it would be an overwrite of whatever landed.
  test("a read with no entity tag is not a document", async () => {
    stub(async () => json({ name: "Acme" }, 200));
    expect((await getConfig(never())).kind).toBe("problems");
  });

  test("a dry run is a conditional merge patch that carries no summary", async () => {
    const calls = stub(async () =>
      json({ valid: true, base_revision_id: "r7", warnings: null, derived: {} }, 200),
    );
    const outcome = await dryRunPatch({ token_budget: { day: 5 } }, '"r7"', never());
    expect(outcome).toMatchObject({ kind: "valid", baseRevisionId: "r7", warnings: [] });
    const { url, init } = calls[0]!;
    expect(init.method).toBe("PATCH");
    expect(new URL(url).search).toBe("?dry_run=true");
    const headers = init.headers as Record<string, string>;
    expect(headers["If-Match"]).toBe('"r7"');
    expect(headers["Content-Type"]).toBe("application/merge-patch+json");
    expect(JSON.parse(init.body as string)).toEqual({ token_budget: { day: 5 } });
  });

  test("a save carries its audit summary and answers the revision it stored", async () => {
    const calls = stub(async () =>
      json({ revision_id: "r8", epoch: 9, warnings: null, derived: {} }, 201),
    );
    const outcome = await savePatch({ name: "Acme" }, '"r7"', "Rename", never());
    expect(outcome).toMatchObject({ kind: "saved", revisionId: "r8", epoch: 9 });
    expect(new URL(calls[0]!.url).search).toBe("");
    expect(JSON.parse(calls[0]!.init.body as string)).toEqual({
      name: "Acme",
      _summary: "Rename",
    });
  });

  // A WRITE OF PART OF THE DOCUMENT THAT CHANGED NOTHING is answered `200
  // changed: false` with the revision that already says it: already so, and
  // never "the engine checked the change but stored nothing", which is what a
  // 200 to a write meant before. A check's 200 stays a check, and a whole
  // document's write is never answered so. Mutation: read every 200 to a
  // write as a check and the first two are "valid".
  test("a save that changes nothing is already so, never a check", async () => {
    const unchanged = { changed: false, revision_id: "r7", warnings: null, derived: {} };
    stub(async () => json(unchanged, 200));
    expect(await savePatch({ name: "Acme" }, '"r7"', "Rename", never())).toMatchObject({
      kind: "unchanged",
      revisionId: "r7",
    });
    expect(
      await putEntity("mcp-servers", "linear", { name: "linear" }, '"t1"', "Edit", never()),
    ).toMatchObject({ kind: "unchanged", revisionId: "r7" });
    expect(outcomeOf({ status: 200, body: unchanged, fromEngine: true }).kind).toBe("valid");
    expect(
      outcomeOf(
        {
          status: 200,
          body: { valid: true, changed: false, base_revision_id: "r7" },
          fromEngine: true,
        },
        "partial",
      ).kind,
    ).toBe("valid");
  });

  test("an entity write addresses the entity and is conditional too", async () => {
    const calls = stub(async () =>
      json({ revision_id: "r8", epoch: 9, warnings: null, derived: {} }, 201),
    );
    await putEntity("mcp-servers", "git hub", { name: "git hub" }, '"r7"', "Edit", never());
    const { url, init } = calls[0]!;
    expect(init.method).toBe("PUT");
    expect(new URL(url).pathname).toBe("/config/mcp-servers/git%20hub");
    expect((init.headers as Record<string, string>)["If-Match"]).toBe('"r7"');
    expect(JSON.parse(init.body as string)).toMatchObject({ _summary: "Edit" });
  });

  // AN ADD SAYS IT IS ONE. A plain PUT to an id nothing carries is a 404 —
  // the engine reads it as a typo — so an add is the create-only condition
  // at the new entity's address, and never an If-Match beside it, which the
  // engine refuses as two conditions about two different resources.
  test("an add is the create-only PUT, checked first without a summary", async () => {
    const calls = stub(() => Promise.resolve(json({ base_revision_id: "r7" }, 200)));
    await dryRunCreate("mcp-servers", "linear", { name: "linear" }, never());
    await createEntity("mcp-servers", "linear", { name: "linear" }, "Add linear", never());
    const [check, save] = calls;
    for (const { url, init } of [check!, save!]) {
      const headers = init.headers as Record<string, string>;
      expect(init.method).toBe("PUT");
      expect(new URL(url).pathname).toBe("/config/mcp-servers/linear");
      expect(headers["If-None-Match"]).toBe("*");
      expect(headers["If-Match"]).toBeUndefined();
    }
    expect(new URL(check!.url).searchParams.get("dry_run")).toBe("true");
    expect(JSON.parse(check!.init.body as string)._summary).toBeUndefined();
    expect(JSON.parse(save!.init.body as string)).toMatchObject({ _summary: "Add linear" });
  });
});

describe("the warnings a change introduces", () => {
  const w = (path: string, message: string) => ({ path, message }) as ConfigWarning;

  // ONLY WHAT THIS CHANGE INTRODUCES: a warning the company already had would
  // otherwise stop every change on an unrelated sentence.
  test("are the check's less the company's own", () => {
    const old = w("roles[3].manages[0]", "old");
    const idle = w("roles[0].token_budget.day", "idle");
    expect(introducedWarnings([old], [old, idle])).toEqual([idle]);
    expect(introducedWarnings([old], [old])).toEqual([]);
  });

  /*
   * A WARNING IS READ IN ITS OWNER'S WORDS where the engine wrote them, on
   * every screen that draws one: the operator's sentence named
   * `providers.llm.default` and a Tier A keyring to somebody who never sees
   * the document. A warning the engine wrote no such words for keeps its own.
   * Mutation: read `message` alone, and the first expectation goes red.
   */
  test("are read in the words the engine wrote for a person, and in its own where it wrote none", () => {
    const advisory = {
      ...w("providers.sandbox.default_run_in", "a `direct` box runs as the engine's own user"),
      person: "Agents run their work directly on the engine's own server.",
    };
    expect(warningWords(advisory)).toBe(
      "Agents run their work directly on the engine's own server.",
    );
    expect(warningWords(w("roles[3].manages[0]", "ceo manages ghost"))).toBe("ceo manages ghost");
  });
});

describe("one reading of a /config refusal", () => {
  test.each([
    [401, { error: "invalid_token" }, { kind: "guarded", code: "invalid_token" }],
    // NO CODE, SO NOT THE ENGINE'S: something in front of it answered.
    [403, {}, { kind: "unsettled", answered: false, status: 403, detail: "" }],
    [403, { error: "step_up_required" }, { kind: "guarded", code: "step_up_required" }],
    // A MANAGED DOCUMENT ACCEPTED THE CREDENTIAL, so it is not `guarded`:
    // the remedy is where the company is written, not a grant to ask for.
    [
      403,
      { error: "config_managed", managed_by: ["gitops"], detail: "managed", hint: "there" },
      { kind: "managed", managedBy: ["gitops"] },
    ],
    [
      409,
      { error: "revision_advanced", current_revision_id: "r9" },
      { kind: "conflict", reason: "revision_advanced", currentRevisionId: "r9" },
    ],
    [
      412,
      { error: "already_configured" },
      { kind: "conflict", reason: "already_configured", currentRevisionId: null },
    ],
    [
      412,
      { error: "entity_exists" },
      { kind: "conflict", reason: "entity_exists", currentRevisionId: null },
    ],
    [
      409,
      { error: "no_active_revision" },
      { kind: "conflict", reason: "no_active_revision", currentRevisionId: null },
    ],
    [
      503,
      { error: "draining", detail: "shutting down" },
      { kind: "draining", detail: "shutting down" },
    ],
    [503, { error: "starting", detail: "recovering" }, { kind: "starting", detail: "recovering" }],
    [
      503,
      { error: "engine_failed", detail: "in the log" },
      { kind: "engine_failed", detail: "in the log" },
    ],
    [
      503,
      { error: "engine_stopped", detail: "stopped at 12:00" },
      { kind: "engine_stopped", detail: "stopped at 12:00" },
    ],
    // NOT THE ENGINE'S ANSWER: no engine code, or nothing came back.
    [502, {}, { kind: "unsettled", answered: false, status: 502, detail: "" }],
    [
      0,
      { detail: "offline" },
      { kind: "unsettled", answered: false, status: 0, detail: "offline" },
    ],
    // THE ENGINE'S OWN 5xx: it answered, and failed.
    [
      500,
      { error: "internal", detail: "the store could not commit" },
      { kind: "unsettled", answered: true, status: 500, detail: "the store could not commit" },
    ],
  ])("status %i %j reads as %j", (status, body, want) => {
    expect(classifyConfigRefusal({ status, body, fromEngine: true })).toEqual(want);
  });

  // A WITHHELD FEATURE IS NO RACE (ADR-0209): a re-read meets the same
  // refusal, so it is a problem at the setting the draft took it up in, in the
  // engine's words, carrying the plan page. Mutation: let it fall to the
  // 409s, and the screen offers a reload that is refused for ever.
  test("a withheld feature is a problem carrying its plan page, never a conflict", () => {
    const refusal = classifyConfigRefusal({
      status: 409,
      body: {
        error: "feature_withheld",
        message: "This feature is not part of this company's plan, so nothing was done.",
        feature: "approvals",
        path: "delegated_decisions",
        plan_page: "https://console.example.com/plan?want=approvals",
      },
      fromEngine: true,
    });
    expect(refusal).toMatchObject({
      kind: "problems",
      code: "feature_withheld",
      planPage: "https://console.example.com/plan?want=approvals",
      problems: [{ path: "delegated_decisions", kind: "feature_withheld" }],
    });
  });

  // THE 5xx OF A NODE THAT SERVES NO WRITE ARE THE CERTAIN ONES: each refused
  // before the handler ran, so it stored nothing. Every other 5xx may have been
  // raised after the revision was stored, and reading it as a refusal is how
  // a save that landed gets replayed on top of itself. Nor is one certain that
  // a proxy wrote under the same code.
  test("only a node that serves nothing refuses with a 503 that stored nothing", () => {
    const kindOf = (error: string, fromEngine = true) =>
      classifyConfigRefusal({ status: 503, body: { error }, fromEngine }).kind;
    for (const code of ["draining", "starting", "engine_failed", "engine_stopped"] as const) {
      expect(kindOf(code)).toBe(code);
      expect(kindOf(code, false)).toBe("unsettled");
      expect(notServingSentence({ kind: code, detail: "" })).toMatch(/stored/);
    }
    expect(kindOf("unavailable")).toBe("unsettled");
  });

  // THE NODE'S OWN WORDS, but for one whose engine is down: its detail says how whoever built
  // the request reads the reason, or has the engine started, which no session can.
  test("a node that serves nothing says why, in a sentence", () => {
    expect(notServingSentence({ kind: "draining", detail: "shutting down" })).toBe(
      "This node is draining and stored nothing: shutting down",
    );
    expect(notServingSentence({ kind: "starting", detail: "" })).toBe(
      "This node is still starting and stored nothing.",
    );
    expect(notServingSentence({ kind: "engine_failed", detail: "a token (api.auth.tokens)" })).toBe(
      "This node’s engine can’t run, so nothing was stored. It is started again by itself.",
    );
    expect(notServingSentence({ kind: "engine_stopped", detail: "crewlet fleet start" })).toBe(
      "This node was stopped, so nothing was stored. It stays so until somebody starts it.",
    );
  });

  // A PROXY'S REFUSAL IS NO REFUSAL OF THE ENGINE'S, however it is spelled: a
  // 403 or a 413 in the engine's own envelope, without the engine's mark, is an
  // answer that says nothing about what the engine did, and its words are
  // none of the engine's. Read as the engine's, its 403 asked a person for a
  // grant and its 413 for a smaller document. Mutation: keep the body's detail
  // as the refusal's, and the proxy's words ride as the engine's.
  test.each([403, 413])("a proxy's %i in the engine's shape, unmarked, is unsettled", (status) => {
    const body = { error: "unauthorized", detail: "blocked by policy" };
    expect(classifyConfigRefusal({ status, body, fromEngine: false })).toEqual({
      kind: "unsettled",
      answered: false,
      status,
      detail: "",
    });
    // The same answer, marked, is the engine's own refusal.
    expect(classifyConfigRefusal({ status, body, fromEngine: true }).kind).not.toBe("unsettled");
  });

  // EVERY CODE IS THE ENGINE'S TO WRITE: its `400 unreadable_body` is a write
  // whose body did not reach it whole, which stored nothing, so it is a
  // refusal in its own sentence, never a write that may have landed. A body
  // the reader could not read is unsettled in the reader's own words, under
  // the engine's mark or not ([ConfigAnswer.unread]), and a gateway's JSON
  // naming that code is a gateway's, whose words are none of the reader's.
  // Mutations: read the code as the reader's own state, and the engine's
  // refusal is unsettled; take the reader's words from the code, and the
  // gateway's are said.
  test("the engine's unreadable_body is a refusal; a body nobody could read is unsettled", () => {
    const again = "The request body did not arrive in full. Send it again.";
    expect(
      classifyConfigRefusal({
        status: 400,
        body: { error: "unreadable_body", message: again },
        fromEngine: true,
      }),
    ).toEqual({
      kind: "problems",
      problems: [{ path: "", segments: null, kind: "invalid", message: again }],
      derived: null,
      code: "unreadable_body",
      hint: "",
    });
    const cut = "a 400 came back but could not be read, so nothing here knows what it said";
    expect(
      classifyConfigRefusal({ status: 400, body: { detail: cut }, fromEngine: true, unread: true }),
    ).toEqual({
      kind: "unsettled",
      answered: false,
      status: 400,
      detail: cut,
      unreadUnderMark: true,
    });
    expect(
      classifyConfigRefusal({
        status: 400,
        body: { error: "unreadable_body", detail: "sign in again at the address below" },
        fromEngine: false,
      }),
    ).toEqual({ kind: "unsettled", answered: false, status: 400, detail: "" });
  });

  // AND THE TRANSPORT CARRIES WHICH IT IS: an answer cut short under the
  // engine's mark reaches the classifier as one the reader could not read,
  // never as the engine's refusal, and is said as what came back, claiming no
  // engine that did not answer. Mutations: name the reader's state with the
  // engine's code, or drop `unread` from the answer, and it is a refusal or
  // loses the reader's words; drop `unreadUnderMark`, and every screen says
  // "The engine did not answer." of an answer under its mark.
  test("an answer cut short under the engine's mark reaches the classifier unread", async () => {
    stub(
      async () =>
        new Response('{"error":"unreadable_bo', {
          status: 400,
          headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
        }),
    );
    const answer = await configTransport.current(new AbortController().signal);
    const refusal = classifyConfigRefusal(answer);
    expect(refusal).toEqual({
      kind: "unsettled",
      answered: false,
      status: 400,
      detail: "a 400 came back but could not be read, so nothing here knows what it said",
      unreadUnderMark: true,
    });
    expect(unsettledSentence(refusal as ConfigUnsettled)).toBe(
      "A 400 came back but could not be read, so nothing here knows what it said.",
    );
  });

  // "DID NOT ANSWER" ONLY WHERE THE ENGINE'S ANSWER NEVER ARRIVED. The owner
  // removing a model saw "the engine did not answer" while the engine's log
  // showed it answering; every screen opens with this one sentence.
  test.each([
    [
      { status: 0, body: { detail: "Failed to fetch" }, fromEngine: false },
      "The engine did not answer.",
    ],
    [
      {
        status: 0,
        body: { detail: "the engine did not answer within 30 seconds" },
        fromEngine: false,
      },
      "The engine did not answer.",
    ],
    [
      {
        status: 504,
        body: {
          detail: "a 504 came back without the engine's JSON, so something in front of it answered",
        },
        fromEngine: false,
        unread: true,
      },
      "The engine did not answer.",
    ],
    // WHAT CAME BACK UNDER THE ENGINE'S MARK AND COULD NOT BE READ reached it:
    // the reader's sentence says so, and nothing here knows what it said.
    [
      {
        status: 504,
        body: {
          detail: "a 504 came back but could not be read, so nothing here knows what it said",
        },
        fromEngine: true,
        unread: true,
      },
      "A 504 came back but could not be read, so nothing here knows what it said.",
    ],
    [
      {
        status: 500,
        body: { error: "internal", detail: "the store could not commit" },
        fromEngine: true,
      },
      "The engine failed: the store could not commit.",
    ],
    [
      {
        status: 503,
        body: { error: "unavailable", detail: "The fleet pointer is unreadable." },
        fromEngine: true,
      },
      "The engine failed: The fleet pointer is unreadable.",
    ],
    // THE ENGINE'S SENTENCE FOR ITS CODE where it named no detail, a 503's
    // reason where it said why there, and words where it said neither: never
    // the bare code. Mutation: fall back to the code, and the last reads
    // "The engine failed: internal_error."
    [
      {
        status: 500,
        body: {
          error: "internal_error",
          message: "Something went wrong inside the engine. The reason is in this node's log.",
        },
        fromEngine: true,
      },
      "The engine failed: Something went wrong inside the engine. The reason is in this node's log.",
    ],
    [
      {
        status: 503,
        body: {
          error: "unavailable",
          reason: "the fleet's activation could not be read from the coordination store",
          message: "Can't answer right now.",
        },
        fromEngine: true,
      },
      "The engine failed: the fleet's activation could not be read from the coordination store.",
    ],
    [
      { status: 500, body: { error: "internal_error" }, fromEngine: true },
      "The engine failed with status 500.",
    ],
  ])("%j is said as %j", (answer, sentence) => {
    const refusal = classifyConfigRefusal(answer);
    if (refusal.kind !== "unsettled") throw new Error(`classified as ${refusal.kind}`);
    expect(unsettledSentence(refusal)).toBe(sentence);
  });

  // A 409 THAT NO NEWER REVISION CLEARS. A write taking a human seat out of
  // the company while something holds it is refused `seat_held`; read as a
  // revision race it offered to update the draft onto the revision it was
  // built on, for ever. It is a problem per seat, and the engine names the
  // ONE thing holding each — whose remedy turns on what it is: a person is
  // moved or removed (never unbound, which the engine refuses for a person),
  // a service account unbound, an open invitation cancelled.
  test("a held seat is a problem on that seat naming what holds it and how to free it", () => {
    const refusal = classifyConfigRefusal({
      status: 409,
      body: {
        error: "seat_held",
        detail: "configapi: this write removes a human seat something holds",
        held: {
          sre: { person: "p-2", kind: "person", login: "sam.ito", stage: "active" },
          dev: { person: "p-1", kind: "person", stage: "suspended" },
          ops: { person: "m-1", kind: "machine", login: "ci:release" },
          qa: { invitation: "inv-9", expires_at: "2026-10-14T09:00:00Z" },
        },
        hint: "free each seat first",
      },
      fromEngine: true,
    });
    expect(refusal).toMatchObject({ kind: "problems", code: "seat_held", derived: null });
    if (refusal.kind !== "problems") throw new Error(refusal.kind);
    const tail = ", then save again. The seat's page in the org chart says what holds it.";
    expect(refusal.problems.map((p) => [p.kind, p.seat, p.message])).toEqual([
      [
        "seat_held",
        "dev",
        // No login: the person is said as one, never by their id.
        `@dev is held by a person who has not signed in yet: move them to another human seat or remove them in Settings › People first${tail}`,
      ],
      [
        "seat_held",
        "ops",
        `@ops is held by the service account ci:release: unbind it in Settings › People first${tail}`,
      ],
      [
        "seat_held",
        "qa",
        `@qa is held by an invitation nobody has accepted yet: cancel it under Invitations in Settings › People first${tail}`,
      ],
      [
        "seat_held",
        "sre",
        `@sre is held by sam.ito: move them to another human seat or remove them in Settings › People first${tail}`,
      ],
    ]);
    // EVERY REMEDY IS THE DASHBOARD'S: the screen that does it, never a
    // command line or an id the person has no use for.
    for (const p of refusal.problems) {
      expect(p.message).not.toMatch(/crewlet |inv-9|p-1|p-2|m-1/);
    }
    // A PERSON IS NEVER TOLD TO UNBIND: the one remedy the engine refuses.
    expect(refusal.problems.filter((p) => p.seat !== "ops").map((p) => p.message)).not.toEqual(
      expect.arrayContaining([expect.stringContaining("unbind")]),
    );
    // A body naming no seat still refuses, in the engine's own sentence.
    const bare = classifyConfigRefusal({
      status: 409,
      body: { error: "seat_held", detail: "held" },
      fromEngine: true,
    });
    expect(bare).toMatchObject({
      kind: "problems",
      problems: [{ kind: "seat_held", message: "held" }],
    });
  });

  // A 503 THAT STORED NOTHING. A write removing a human seat on a node that
  // couldn't read who holds it is refused `seat_holders_unavailable`; read as
  // unreachable, the builder settled it as a save that might have landed and
  // showed the bare code. Where no wait clears it (it carried no Retry-After)
  // it is a problem on each seat the write removes, in the engine's own
  // sentence, which says what does.
  test("an unreadable seat-holder read no wait clears is a problem on each seat the write removes", () => {
    const said =
      "This node can't apply the identity log's records, so it can't read who holds the seats. Ask an administrator to look at it.";
    const refusal = classifyConfigRefusal({
      status: 503,
      body: { error: "seat_holders_unavailable", detail: said, seats: ["sre", "qa"] },
      fromEngine: true,
    });
    expect(refusal).toMatchObject({
      kind: "problems",
      code: "seat_holders_unavailable",
      derived: null,
    });
    if (refusal.kind !== "problems") throw new Error(refusal.kind);
    expect(refusal.problems.map((p) => [p.seat, p.message])).toEqual([
      ["sre", said],
      ["qa", said],
    ]);
    // A body naming no seat still refuses, in the engine's own sentence.
    const bare = classifyConfigRefusal({
      status: 503,
      body: { error: "seat_holders_unavailable", detail: said },
      fromEngine: true,
    });
    expect(bare).toMatchObject({ kind: "problems", problems: [{ message: said }] });
  });

  // AND ONE WAITING CLEARS IS A CONDITION TO ASK AGAIN ABOUT, never a problem
  // with the draft: told as one, the builder's check stopped and kept Save
  // off until the person changed something, for a node that would answer a
  // moment later. The check asks again; a save that met it stored nothing.
  test("an unreadable seat-holder read waiting clears is the node's condition, not the draft's", () => {
    const said =
      "This node couldn't read who holds the human seats this change removes, so nothing was written. Try again in a moment.";
    expect(
      classifyConfigRefusal({
        status: 503,
        body: { error: "seat_holders_unavailable", detail: said, seats: ["sre"] },
        retryHint: 2,
        fromEngine: true,
      }),
    ).toEqual({ kind: "unavailable", detail: said });
  });

  // A LEAD'S WRITE IS REFUSED PART BY PART. The engine names each part that
  // reaches outside what the caller leads (`refused`), and the caller holds
  // what they need for the rest: a problem per part, on the seat or unit it
  // is, not a refusal of the person.
  test("a write refused part by part is a problem on each seat and unit it names", () => {
    const refusal = classifyConfigRefusal({
      status: 403,
      body: {
        error: "unauthorized",
        refused: [
          {
            kind: "seat",
            id: "qa",
            side: "after",
            place: "sales",
            why: "manages",
            value: "seller",
          },
          { kind: "unit", id: "platform", side: "after", place: "platform", why: "self" },
          { kind: "unit", id: "platform", place: "ops", why: "limit", value: "token_budget" },
          { kind: "unit", id: "sales", why: "limit", value: "token_budget" },
          { kind: "unit", id: "tooling", why: "key", value: "project" },
          { kind: "seat", id: "sre", why: "grant", value: "health_tools" },
          { kind: "seat", id: "sre", why: "grant", value: "email_budget" },
          { kind: "seat", id: "sre", why: "widens", value: "mcp_limits.linear.tools.delete_issue" },
          {
            kind: "seat",
            id: "sre",
            why: "raises",
            value: "integrations.ssh.level",
            detail: "its SSH level would be Operate, was Read",
          },
          { kind: "setting", id: "mission" },
          {
            kind: "seat",
            id: "ghost",
            op: "added",
            side: "before",
            place: "sales",
            why: "named",
            value: "ghost",
          },
          { kind: "unit", id: "ops", side: "after", why: "duplicate", value: "ops" },
          { kind: "unit", id: "tooling", side: "after", why: "lead", value: "nobody" },
          { kind: "seat", id: "qa", side: "after", why: "manages", value: "ceo" },
        ],
      },
      fromEngine: true,
    });
    expect(refusal).toMatchObject({ kind: "problems", code: "unauthorized", derived: null });
    if (refusal.kind !== "problems") throw new Error(refusal.kind);
    expect(refusal.problems.map((p) => [p.kind, p.seat, p.unit, p.message])).toEqual([
      [
        "refused",
        "qa",
        undefined,
        "@qa would manage seller, in sales, outside the units you lead.",
      ],
      [
        "refused",
        undefined,
        "platform",
        "Unit platform's own lead and place decide who may change it, so changing them takes Admin access.",
      ],
      [
        "refused",
        undefined,
        "platform",
        "Unit platform: token_budget is set by whoever leads ops, the team it is in, or with Admin access.",
      ],
      [
        "refused",
        undefined,
        "sales",
        "Unit sales: what a team at the top of the chart may use takes Admin access.",
      ],
      [
        "refused",
        undefined,
        "tooling",
        "Unit tooling: project is how another system finds it, and changing it takes Admin access.",
      ],
      [
        "refused",
        "sre",
        undefined,
        "@sre: health_tools gives the seat what only Admin access reads, so setting or clearing it takes Admin access.",
      ],
      [
        "refused",
        "sre",
        undefined,
        "@sre: how many emails an agent may receive and send counts for the whole company, so changing it takes Admin access.",
      ],
      [
        "refused",
        "sre",
        undefined,
        "@sre: mcp_limits.linear.tools.delete_issue would lift or loosen a limit on an MCP server, which a lead may only narrow, so changing it takes Admin access.",
      ],
      [
        "refused",
        "sre",
        undefined,
        "@sre: its SSH level would be Operate, was Read. Turning an integration on for an agent, or raising what it may do there, takes Admin access, on the integration's Agents tab.",
      ],
      ["refused", undefined, undefined, "The company's mission setting takes Admin access."],
      [
        "refused",
        "ghost",
        undefined,
        "@ghost: a lead or manages entry in sales already names ghost, outside the units you lead, so adding it takes Admin access.",
      ],
      [
        "refused",
        undefined,
        "ops",
        "ops answers to two seats or units, and only Admin access can change them.",
      ],
      [
        "refused",
        undefined,
        "tooling",
        "Unit tooling's lead would be nobody, which names no seat inside the units you lead.",
      ],
      [
        "refused",
        "qa",
        undefined,
        "@qa would manage ceo, which names nothing inside the units you lead.",
      ],
    ]);
    // A 403 naming no part is a refusal of the person, as before.
    expect(
      classifyConfigRefusal({
        status: 403,
        body: { error: "unauthorized", refused: [] },
        fromEngine: true,
      }),
    ).toEqual({ kind: "guarded", code: "unauthorized" });
  });

  test("a refusal with no problems of its own gets one from its detail", () => {
    const refusal = classifyConfigRefusal({
      status: 400,
      body: { error: "invalid_patch", detail: "not a merge patch", hint: "send an object" },
      fromEngine: true,
    });
    expect(refusal).toMatchObject({
      kind: "problems",
      code: "invalid_patch",
      hint: "send an object",
      problems: [{ path: "", kind: "invalid", message: "not a merge patch" }],
    });
  });

  test("a write's success and refusal are read by the same function", () => {
    expect(
      outcomeOf({ status: 201, body: { revision_id: "r2", epoch: 3 }, fromEngine: true }),
    ).toMatchObject({
      kind: "saved",
      revisionId: "r2",
      epoch: 3,
    });
    expect(
      outcomeOf({ status: 409, body: { error: "revision_advanced" }, fromEngine: true }).kind,
    ).toBe("conflict");
  });
});

// ONE SEAT, READ WITH ITS REVISION'S TAG AND CHECKED AS THE WRITE WOULD SEND IT:
// the Budgets screen raises a seat's ceiling by sending the seat back, so the
// read has to carry the tag the write is conditional on, and the check has to
// be the same PUT carrying `dry_run=true` and no summary.
// A SCREEN'S READ WAITS OUT A WAIT THE ENGINE NAMED and reads again, so no
// screen draws that refusal as its answer; a press's is made once, its
// refusal the press's to say. Mutation: make a screen's read once, or a
// press's through the wait, and the counts move.
describe("a read the engine refused naming a wait", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  /** The engine refusing every read once, naming two seconds, then answering. */
  function refusingOnce() {
    let refused = false;
    return stub(async (url) => {
      if (!refused) {
        refused = true;
        return json({ error: "unavailable", detail: "catching up" }, 503, { "Retry-After": "2" });
      }
      return url.includes("format=yaml")
        ? new Response("name: Acme\n", {
            status: 200,
            headers: { ...ENGINE_HEADERS, "Content-Type": "application/yaml", ETag: '"r7"' },
          })
        : json({ name: "Acme" }, 200, { ETag: '"r7"' });
    });
  }

  test.each([
    ["the document", (signal: AbortSignal) => readConfig(signal), "document"],
    ["one entity", (signal: AbortSignal) => readEntity("roles", "pm", signal), "entity"],
    ["the document's text", (signal: AbortSignal) => readConfigText(signal), "text"],
  ])("is read again for a screen drawing %s, once the wait is out", async (_what, read, kind) => {
    vi.useFakeTimers();
    const calls = refusingOnce();
    const answer = read(new AbortController().signal);
    await vi.advanceTimersByTimeAsync(2_000 - 1);
    expect(calls).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(calls).toHaveLength(2);
    expect((await answer).kind).toBe(kind);
  });

  test("is a press's refusal to say, read once", async () => {
    vi.useFakeTimers();
    const calls = refusingOnce();
    const signal = new AbortController().signal;
    expect((await getConfig(signal)).kind).toBe("unsettled");
    expect((await getEntity("roles", "pm", signal)).kind).toBe("entity");
    await vi.advanceTimersByTimeAsync(2_000);
    expect(calls).toHaveLength(2);
  });

  test("ends with the screen that asked, mid-wait", async () => {
    vi.useFakeTimers();
    const calls = refusingOnce();
    const screen = new AbortController();
    const answer = readConfig(screen.signal);
    await vi.advanceTimersByTimeAsync(1_000);
    screen.abort();
    await expect(answer).rejects.toMatchObject({ name: "AbortError" });
    await vi.advanceTimersByTimeAsync(2_000);
    expect(calls).toHaveLength(1);
  });
});

describe("one entity", () => {
  test("is read with the revision's tag, and a missing one is missing", async () => {
    stub(async (url) =>
      url.endsWith("/config/roles/pm")
        ? json({ name: "PM", handle: "pm" }, 200, { ETag: '"r7"' })
        : json({ error: "no_such_entity" }, 404),
    );
    const signal = new AbortController().signal;
    expect(await getEntity("roles", "pm", signal)).toEqual({
      kind: "entity",
      entity: { name: "PM", handle: "pm" },
      etag: '"r7"',
    });
    expect(await getEntity("roles", "ghost", signal)).toEqual({ kind: "missing" });
  });

  test("a check is the write's own PUT, conditional, with dry_run and no summary", async () => {
    const calls = stub(async () =>
      json({ valid: true, base_revision_id: "r7", warnings: [] }, 200),
    );
    const outcome = await dryRunEntity(
      "roles",
      "pm",
      { name: "PM", token_budget: { day: 5 } },
      '"r7"',
      new AbortController().signal,
    );
    expect(outcome).toMatchObject({ kind: "valid", baseRevisionId: "r7" });
    const call = calls[0]!;
    expect(call.init.method).toBe("PUT");
    expect(call.url).toContain("/config/roles/pm?dry_run=true");
    expect(new Headers(call.init.headers).get("If-Match")).toBe('"r7"');
    expect(JSON.parse(call.init.body as string)).toEqual({ name: "PM", token_budget: { day: 5 } });
  });
});

describe("a revision this node cannot open", () => {
  // NOT A RACE: no re-read changes the answer, and reading one as
  // `revision_advanced` offered a reload that met the same refusal for ever.
  test.each([
    "unsealed_revision",
    "unsealed_fleet_revision",
    "unreadable_revision",
    "unreadable_fleet_revision",
    "unknown_seal_revision",
  ])("%s is a problem in the engine's words, naming the revision", (code) => {
    const body = { error: code, revision_id: "r3", detail: "can't be read", hint: "replace it" };
    const refusal = classifyConfigRefusal({ status: 409, body, fromEngine: true });
    expect(refusal).toEqual({
      kind: "problems",
      problems: [{ path: "", segments: null, kind: code, message: "can't be read" }],
      derived: null,
      code,
      hint: "replace it",
      revisionId: "r3",
    });
    // Only an unsealed revision is one a whole document replaces.
    expect(isUnsealedRefusal(refusal)).toBe(code.startsWith("unsealed_"));
  });
});

describe("a write whose activation went unanswered", () => {
  // IT STORED A REVISION, and says which and where: the one way to learn
  // whether it landed without making a second revision over it.
  test("names the revision it stored and the node holding it", () => {
    const body = {
      error: "unavailable",
      outcome: "unknown",
      stored_revision_id: "r9",
      node: "node-a",
      your_base: "r8",
      detail: "the coordination store did not answer",
    };
    expect(classifyConfigRefusal({ status: 503, body, fromEngine: true })).toEqual({
      kind: "unsettled",
      answered: true,
      status: 503,
      detail: "the coordination store did not answer",
      storedRevisionId: "r9",
      node: "node-a",
    });
    // An unanswered write with no outcome names nothing it stored.
    expect(
      classifyConfigRefusal({ status: 503, body: { error: "unavailable" }, fromEngine: true }),
    ).not.toHaveProperty("storedRevisionId");
  });
});

describe("the writes of the whole document", () => {
  // NO BODY AND NO If-Match: each changes nothing a person edited, so there
  // is no edit to lose a race with; the summary travels in its header.
  test("a reload and a revert carry their summary in X-Summary and nothing else", async () => {
    const calls = stub(async () => json({ revision_id: "r9", epoch: 4, warnings: [] }, 201));
    expect(await reloadConfig("rotate  the\ntoken", never())).toMatchObject({
      kind: "saved",
      revisionId: "r9",
    });
    await revertRevision("r 7", "back to r7", never());
    const [reload, revert] = calls;
    expect(reload!.init.method).toBe("POST");
    expect(new URL(reload!.url).pathname).toBe("/config/reload");
    expect(new Headers(reload!.init.headers).get("X-Summary")).toBe("rotate the token");
    expect(reload!.init.body).toBeUndefined();
    expect(new URL(revert!.url).pathname).toBe("/config/revisions/r%207/revert");
    expect(new Headers(revert!.init.headers).get("X-Summary")).toBe("back to r7");
    expect(new Headers(revert!.init.headers).get("If-Match")).toBeNull();
  });

  // A HEADER IS BYTES: the summary is sent as its UTF-8 bytes, which the
  // engine reads back as the text written, whatever its script.
  test("a summary in any script travels as its UTF-8 bytes", async () => {
    const calls = stub(async () => json({ revision_id: "r9", epoch: 4, warnings: [] }, 201));
    await reloadConfig("zurück zum Import \u{1F600}", never());
    const sent = new Headers(calls[0]!.init.headers).get("X-Summary")!;
    const bytes = Uint8Array.from(sent, (c) => c.charCodeAt(0));
    expect(new TextDecoder().decode(bytes)).toBe("zurück zum Import \u{1F600}");
  });

  test("the document is read as text with its tag, and written back as YAML under it", async () => {
    const calls = stub(async (_url, init) =>
      init.method === "GET"
        ? new Response("name: Acme\n", {
            status: 200,
            headers: { ...ENGINE_HEADERS, "Content-Type": "application/yaml", ETag: '"r7"' },
          })
        : json({ valid: true, base_revision_id: "r7", warnings: [] }, 200),
    );
    expect(await readConfigText(never())).toEqual({
      kind: "text",
      text: "name: Acme\n",
      etag: '"r7"',
    });
    expect(new URL(calls[0]!.url).search).toBe("?format=yaml");
    await dryRunDocument("name: Acme2\n", '"r7"', never());
    await saveDocument("name: Acme2\n", '"r7"', "Rename", never());
    const [, check, save] = calls;
    for (const call of [check!, save!]) {
      const headers = new Headers(call.init.headers);
      expect(call.init.method).toBe("PUT");
      expect(headers.get("If-Match")).toBe('"r7"');
      expect(headers.get("Content-Type")).toBe("application/yaml");
      expect(call.init.body).toBe("name: Acme2\n");
    }
    expect(new URL(check!.url).search).toBe("?dry_run=true");
    expect(new Headers(check!.init.headers).get("X-Summary")).toBeNull();
    expect(new Headers(save!.init.headers).get("X-Summary")).toBe("Rename");
  });
});
