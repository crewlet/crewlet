/**
 * The access routes as the tab calls them: a save is conditional on the
 * revision it edited, sent as the entity tag the read's ETag carries, and each
 * refusal the routes answer reads in the reader's words.
 */

import { afterEach, expect, test, vi } from "vitest";
import { ENGINE_HEADERS } from "~/test/engineAnswer.ts";
import { RestError } from "~/protocol/rest.ts";
import { accessApi, isStale, placedRefusal, refusalWords } from "./api.ts";
import { PAGER, pagerAnswer } from "~/routes/settings/integrations/access/fixtures.ts";

afterEach(() => {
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

test("an install asks for a fresh link and answers it", async () => {
  const calls = stub(200, { url: "https://slack.com/oauth/v2/authorize?state=one-use" });
  const link = await accessApi.install("slack", "pm", "slack");
  expect(calls.at(-1)!.url).toContain("/setup/integrations/slack/access/seats/pm/slack/install");
  expect(link.url).toBe("https://slack.com/oauth/v2/authorize?state=one-use");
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
    ["credential_external", /Rotate it where it was issued/],
    ["config_managed", /managed by the operator through each agent's Seat object/],
  ] as const) {
    stub(409, { error: code, message: "refused" });
    const err = await accessApi.act("pager", "sre", "pager", "remove").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(RestError);
    expect(refusalWords(err)).toMatch(words);
  }
});

test("a refusal says the vendor's reason, then its remedy", async () => {
  stub(409, {
    error: "install_refused",
    message: "Slack refused the install",
    detail: "Slack refused the install",
    hint: "approve the app in Slack's admin settings",
  });
  const err = await accessApi.install("slack", "pm", "slack").catch((e: unknown) => e);
  expect(refusalWords(err)).toMatch(/\. Approve the app in Slack's admin settings\.$/);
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
  expect(placedRefusal(refusal({ seat: "qa", lane: "jira", field: "scope" }))).toEqual({
    seat: "qa",
    lane: "jira",
    field: "scope",
    words: "Choose a project.",
  });
  expect(placedRefusal(refusal({ seat: "qa", lane: "jira" }))).toBeNull();
  expect(placedRefusal(refusal({ seat: "qa", lane: "jira", field: "colour" }))).toBeNull();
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
    lane: "jira",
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

test("an identity is handed in to its own route, and given up with a DELETE there", async () => {
  const calls = stub(200, {
    verdict: { outcome: "works", summary: "Works." },
    access: pagerAnswer(),
  });
  await accessApi.identity("app_store_connect", "growth", "app_store_connect", {
    way: "handed_in",
    value: "-----BEGIN PRIVATE KEY-----",
    file_name: "AuthKey_TESTKEY001.p8",
    id: "TESTKEY001",
    detail: "85012345",
  });
  const keep = calls.at(-1)!;
  expect(keep.url).toContain(
    "/setup/integrations/app_store_connect/access/seats/growth/app_store_connect/identity",
  );
  expect(keep.init.method).toBe("POST");
  expect(JSON.parse(String(keep.init.body))).toEqual({
    way: "handed_in",
    value: "-----BEGIN PRIVATE KEY-----",
    file_name: "AuthKey_TESTKEY001.p8",
    id: "TESTKEY001",
    detail: "85012345",
  });
  // GIVEN UP WHERE THE VENDOR KEEPS A COMPANY IDENTITY: App Store Connect keeps none.
  await accessApi.useCompany("meta_ads", "growth", "meta_ads");
  const drop = calls.at(-1)!;
  expect(drop.url).toContain("/setup/integrations/meta_ads/access/seats/growth/meta_ads/identity");
  expect(drop.init.method).toBe("DELETE");
});

test("a save never sends an agent's identity, which only its own route changes", async () => {
  const calls = stub(200, pagerAnswer());
  await accessApi.save(
    "meta_ads",
    { growth: { meta_ads: { enabled: true, level: "read", identity: "own" } } },
    "rev-7",
  );
  expect(JSON.parse(String(calls.at(-1)!.init.body))).toEqual({
    seats: { growth: { meta_ads: { enabled: true, level: "read" } } },
  });
});
