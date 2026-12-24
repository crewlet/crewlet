/**
 * What an MCP route's refusal says: the engine's sentence where the engine
 * wrote the answer, and who answered where it did not.
 */

import { afterEach, expect, test, vi } from "vitest";

import { engineJson } from "~/test/engineAnswer.ts";
import { rest } from "~/protocol/rest.ts";
import { restartServer, retryServer } from "./api.ts";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// A REFUSAL'S SENTENCE IS THE ENGINE'S ONLY WHERE THE ENGINE WROTE IT
// ([RestError.unanswered]): something in front of it is said as who answered,
// never in its own message or detail. Mutation: settle the sentence off the
// body whoever wrote it, and the gateway's detail reads as the engine's.
test.each([
  [
    "a gateway's",
    () =>
      new Response(JSON.stringify({ error: "not_found", detail: "no such route here" }), {
        status: 404,
      }),
    "Something in front of the engine answered 404.",
  ],
  [
    "the engine's",
    () => engineJson({ error: "not_found", message: "No server is named that." }, 404),
    "No server is named that.",
  ],
])("a restart %s answer refused is said as whoever wrote it", async (_whose, answer, sentence) => {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => answer()),
  );
  expect(await restartServer("linear")).toMatchObject({ kind: "refused", sentence });
});

// A RETRY IS NOT A RESTART: each is asked at its own address, so what one ends is never asked
// for by the other's button. A name is one segment of either.
// Mutation: send either to the other's address, and this is red.
test("a restart and a retry are asked at their own addresses", async () => {
  const sent: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init: RequestInit) => {
      sent.push(`${init.method} ${new URL(url, "http://engine.example").pathname}`);
      return engineJson({ server: "a/b", seat: "", at: "", node: "node-a" }, 202);
    }),
  );
  await restartServer("a/b");
  await retryServer("a/b");
  expect(sent).toEqual(["POST /mcp-servers/a%2Fb/restart", "POST /mcp-servers/a%2Fb/retry"]);
});

// NOR ITS CODE OR ITS FIELDS: a flow reads the refusal's code and body (a
// failed test, a sealed value, a stale version), so a gateway's JSON naming
// them settles with none, and no flow reads a gateway's answer as the engine's
// refusal.
// Mutation: settle the code and the body whoever wrote the answer, and the
// gateway's code and fields come through.
test("a gateway's answer settles with no code or field of the engine's", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response(JSON.stringify({ error: "value_test_failed", stored: true }), {
          status: 400,
        }),
    ),
  );
  expect(await restartServer("linear")).toMatchObject({ kind: "refused", code: "", body: {} });
});

// A FAILURE THAT IS NO ANSWER AT ALL NAMES NO CODE: codes are the engine's to
// write, so a flow branching on one never takes this for it.
// Mutation: name it `unreachable` again, and it carries a code.
test("a failure that is no answer settles with no code", async () => {
  vi.spyOn(rest, "request").mockRejectedValueOnce(new TypeError("boom"));
  expect(await restartServer("linear")).toEqual({
    kind: "refused",
    status: 0,
    code: "",
    sentence: "The engine could not be reached.",
    body: {},
  });
});
