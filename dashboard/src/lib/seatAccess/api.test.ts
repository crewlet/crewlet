/**
 * The access routes as the tab calls them: a save is conditional on the
 * revision it edited, sent as the entity tag the read's ETag carries, and each
 * refusal the routes answer reads in the reader's words.
 */

import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { RestError } from "~/protocol/rest.ts";
import { accessApi, isStale, placedRefusal, refusalWords, useAccess } from "./api.ts";
import { PAGER, pagerAnswer } from "~/routes/settings/integrations/access/fixtures.ts";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function stub(status: number, payload: unknown) {
  const calls: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      calls.push({ url, init });
      return new Response(JSON.stringify(payload), {
        status,
        headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
      });
    }),
  );
  return calls;
}

test("a save sends the draft alone, conditional on the revision as an entity tag", async () => {
  const calls = stub(200, pagerAnswer());
  await accessApi.save("pager", { qa: { [PAGER]: { enabled: true } } }, "rev-7");
  const call = calls.at(-1)!;
  expect(call.url).toContain("/setup/integrations/pager/access");
  expect(call.init.method).toBe("PUT");
  expect(new Headers(call.init.headers).get("If-Match")).toBe('"rev-7"');
  expect(JSON.parse(String(call.init.body))).toEqual({
    seats: { qa: { pager: { enabled: true } } },
  });
});

test("a trip is begun by its name, and answers the page to leave from", async () => {
  const calls = stub(200, { url: "https://crewlet.example.com/trips/desk/go?state=one-use" });
  const page = await accessApi.trip("desk", "pm", "desk", "create");
  const call = calls.at(-1)!;
  expect(call.url).toContain("/setup/integrations/desk/access/seats/pm/desk/trip");
  expect(call.init.method).toBe("POST");
  expect(JSON.parse(String(call.init.body))).toEqual({ trip: "create" });
  expect(page.url).toBe("https://crewlet.example.com/trips/desk/go?state=one-use");
});

test("each refusal the access routes answer reads in the reader's words", async () => {
  for (const [code, words] of [
    ["revision_advanced", /Somebody changed these agents/],
    ["pass_in_flight", /A sync is running/],
    ["seat_still_on", /Turn this agent off and save/],
    ["config_managed", /managed by the operator through each agent's Seat object/],
  ] as const) {
    stub(409, { error: code, message: "refused" });
    const err = await accessApi.act("pager", "sre", "pager", "remove").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RestError);
    expect(refusalWords(err)).toMatch(words);
  }
});

// THE REASON FOR THIS ONE REFUSAL, not the sentence its code always has, which says that
// something is wrong and never what. Mutation: read `err.sentence` first.
test("a refusal says its own reason, then its remedy", async () => {
  const save = () => accessApi.save("pager", {}, "rev-7").catch((e: unknown) => e);
  stub(400, {
    error: "validation_error",
    message: "This change is not valid. The detail names what to fix.",
    detail: '"shop" is no project at Pager: it has to be a whole path.',
  });
  expect(refusalWords(await save())).toBe(
    '"shop" is no project at Pager: it has to be a whole path.',
  );
  stub(409, {
    error: "vendor_refused",
    message: "The app refused this.",
    detail: "Pager refused the page",
    hint: "allow Crewlet in Pager's admin settings",
  });
  expect(refusalWords(await save())).toBe(
    "Pager refused the page. Allow Crewlet in Pager's admin settings.",
  );
  stub(503, { error: "unavailable", message: "This could not be answered right now" });
  expect(refusalWords(await save())).toBe("This could not be answered right now.");
});

test("Keep states the revision it read, and the other seat actions state none", async () => {
  const calls = stub(200, pagerAnswer());
  await accessApi.act("pager", "sre", "pager", "keep", "rev-7");
  expect(new Headers(calls.at(-1)!.init.headers).get("If-Match")).toBe('"rev-7"');
  await accessApi.act("pager", "sre", "pager", "retry");
  expect(new Headers(calls.at(-1)!.init.headers).get("If-Match")).toBeNull();
});

// A REFUSAL ABOUT ONE SEAT'S CONTROL says where it belongs, so the tab draws it
// beside that control; any other refusal, or one naming no control the tab
// knows, stays a sentence for the banner.
test("a refusal about one seat's control says which, in the reader's words", () => {
  const refusal = (body: Record<string, unknown>) =>
    new RestError(
      400,
      { error: "access_not_offered", detail: "Choose a project", ...body },
      null,
      true,
    );
  expect(placedRefusal(refusal({ seat: "qa", lane: "robots", field: "scope" }))).toEqual({
    seat: "qa",
    lane: "robots",
    field: "scope",
    words: "Choose a project.",
  });
  // THE DOCUMENT'S OWN REFUSAL of what somebody typed is said there too.
  expect(
    placedRefusal(
      refusal({ error: "validation_error", seat: "qa", lane: "robots", field: "scope" }),
    ),
  ).toMatchObject({ seat: "qa", lane: "robots", field: "scope" });
  expect(placedRefusal(refusal({ error: "validation_error" }))).toBeNull();
  expect(placedRefusal(refusal({ seat: "qa", lane: "robots" }))).toBeNull();
  expect(placedRefusal(refusal({ seat: "qa", lane: "robots", field: "colour" }))).toBeNull();
  expect(placedRefusal(new RestError(409, { error: "revision_advanced" }, null, true))).toBeNull();
  expect(placedRefusal(new Error("offline"))).toBeNull();
});

// AN ANSWER THE ENGINE DID NOT WRITE IS PLACED NOWHERE and says who answered
// ([RestError.unanswered]): a gateway's body names no seat's control, and its
// words and hint are none of the engine's. Mutation: read the code or the
// words off the body whoever wrote it, and the gateway's answer is placed
// under the seat in its own words.
test("a refusal something in front of the engine wrote is placed nowhere, and says who answered", () => {
  const gateway = new RestError(400, {
    error: "access_not_offered",
    detail: "Choose a project",
    hint: "ask the gateway's owner",
    seat: "qa",
    lane: "robots",
    field: "scope",
  });
  expect(placedRefusal(gateway)).toBeNull();
  expect(refusalWords(gateway)).toBe("Something in front of the engine answered 400.");
});

// A REFUSAL THE ENGINE WROTE NO WORDS FOR is the dashboard's words for its
// code, never the bare code `message` falls back to. Mutation: fall back to
// `message`, and the line reads "Agent_busy."
test("an engine refusal naming no words says the dashboard's words for its code", () => {
  expect(refusalWords(new RestError(409, { error: "agent_busy" }, null, true))).toBe(
    "The engine refused this (agent_busy).",
  );
});

// A SAVE IS READ AGAIN ONLY WHERE THE ENGINE SAID SOMEBODY SAVED IN BETWEEN:
// a gateway's JSON naming the code says nothing of who saved. Mutation: read
// the code whoever wrote it, and the gateway's 409 reads as a lost race.
test("only the engine's revision_advanced is a save somebody else made in between", () => {
  expect(isStale(new RestError(409, { error: "revision_advanced" }, null, true))).toBe(true);
  expect(isStale(new RestError(409, { error: "revision_advanced" }))).toBe(false);
});

// WHAT A SAVE ANSWERED STANDS OVER EVERY READ BEGUN BEFORE IT, landed or on its way, though the
// dialog took hold of `adopt` before either: such a read says what the save has changed.
// Mutation: adopt over the answer that `adopt` was made with, or read nothing again.
test("a save's answer stands until a read made after it lands", async () => {
  const waiting: ((revision: string) => Promise<void>)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(
      () =>
        new Promise<Response>((resolve) => {
          waiting.push((revision) =>
            act(async () => {
              resolve(
                new Response(JSON.stringify({ ...pagerAnswer(), revision }), {
                  status: 200,
                  headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
                }),
              );
            }),
          );
        }),
    ),
  );
  const { result } = renderHook(() => useAccess("pager", undefined));
  const shown = () => result.current.data?.revision;
  await waiting[0]!("rev-7");
  await waitFor(() => expect(shown()).toBe("rev-7"));

  const { adopt } = result.current;
  await act(async () => void result.current.reload({ quiet: true }));
  await waiting[1]!("rev-7, read again");
  await waitFor(() => expect(shown()).toBe("rev-7, read again"));
  await act(async () => void result.current.reload({ quiet: true }));
  act(() => adopt({ ...pagerAnswer(), revision: "rev-8" }));
  expect(shown()).toBe("rev-8");
  await waiting[2]!("rev-7, late");
  expect(shown()).toBe("rev-8");
  expect(waiting).toHaveLength(4);
  await waiting[3]!("rev-9");
  await waitFor(() => expect(shown()).toBe("rev-9"));
});

// A PASS THAT ENDED HAS THE ACCESS READ AGAIN, whoever ran it: a tab left open would say "Next
// sync" for as long as nobody comes back to it, though the sync has been. The row's own first
// arrival is no pass, and the first pass of a new connection is one.
// Mutations: read it again only while a sync runs, or only where a pass had been before.
test("a pass that ended has the access read again", async () => {
  const calls = stub(200, pagerAnswer());
  const row = (at?: string): IntegrationRow => ({
    key: "pager",
    configured: true,
    reconcile: { phase: "ready", last_attempt_at: at },
  });
  const { result, rerender } = renderHook(({ at }) => useAccess("pager", at), {
    initialProps: { at: undefined as IntegrationRow | undefined },
  });
  await waitFor(() => expect(result.current.data).not.toBeNull());
  const read = calls.length;
  rerender({ at: row() });
  rerender({ at: row() });
  expect(calls).toHaveLength(read);
  await act(async () => rerender({ at: row("2026-03-01T12:00:00Z") }));
  expect(calls).toHaveLength(read + 1);
  await act(async () => rerender({ at: row("2026-03-01T12:00:00Z") }));
  expect(calls).toHaveLength(read + 1);
  await act(async () => rerender({ at: row("2026-03-01T12:01:30Z") }));
  expect(calls).toHaveLength(read + 2);
});

// THE ROW'S WORD HOLDS UNTIL THE ANSWER IS READ AGAIN, both ways: a disconnect locks at once
// though the app is slow to answer, and a connection made after it is free at once.
// Mutation: take the row's word for good, and an answer read later no longer counts; read
// nothing again, and the agents' own rows stay as they were.
test("a change of the row's disconnect holds at once and has the access read again", async () => {
  const waiting: ((disconnecting: boolean) => Promise<void>)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(
      () =>
        new Promise<Response>((resolve) => {
          waiting.push(async (disconnecting) => {
            await act(async () => {
              resolve(
                new Response(JSON.stringify({ ...pagerAnswer(), disconnecting }), {
                  status: 200,
                  headers: { ...ENGINE_HEADERS, "Content-Type": "application/json" },
                }),
              );
            });
          });
        }),
    ),
  );
  const row = (disconnecting?: boolean): IntegrationRow => ({
    key: "pager",
    configured: true,
    reconcile: disconnecting === undefined ? null : { phase: "ready", disconnecting },
  });
  const { result, rerender } = renderHook(({ at }) => useAccess("pager", at), {
    initialProps: { at: row(false) },
  });
  const held = () => result.current.data?.disconnecting;
  await waiting[0]!(false);
  await waitFor(() => expect(held()).toBe(false));
  expect(waiting).toHaveLength(1);

  rerender({ at: row(true) });
  expect(held()).toBe(true);
  expect(waiting).toHaveLength(2);
  await waiting[1]!(true);
  expect(held()).toBe(true);

  rerender({ at: row(false) });
  expect(held()).toBe(false);
  expect(waiting).toHaveLength(3);
  // SOMEBODY DISCONNECTED IT AGAIN before the row said so: the newer answer counts.
  await waiting[2]!(false);
  await act(async () => void result.current.reload({ quiet: true }));
  await waiting[3]!(true);
  expect(held()).toBe(true);

  // A ROW THAT CANNOT SAY decides nothing, and has it asked.
  rerender({ at: row() });
  expect(held()).toBe(true);
  expect(waiting).toHaveLength(5);
  await waiting[4]!(false);
  expect(held()).toBe(false);
});
