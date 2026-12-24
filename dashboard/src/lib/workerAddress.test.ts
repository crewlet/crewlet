// @vitest-environment node
/**
 * The worker's address, through the page's one Trusted Types policy.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { PUSH_WORKER_POLICY, PUSH_WORKER_URL } from "~/contract/push.ts";

type Rules = { createScriptURL: (url: string) => string };

/** A browser that makes each policy once, as the engine's policy tells it to. */
function trustedTypes() {
  const made = new Map<string, Rules>();
  return {
    made,
    createPolicy: vi.fn((name: string, rules: Rules) => {
      if (made.has(name)) throw new TypeError(`the policy ${name} is made already`);
      made.set(name, rules);
      return { createScriptURL: (url: string) => ({ trusted: rules.createScriptURL(url) }) };
    }),
  };
}

// EACH CASE A PAGE OF ITS OWN: the module keeps the policy it made.
let workerAddress: () => string;
beforeEach(async () => {
  vi.resetModules();
  ({ workerAddress } = await import("./workerAddress.ts"));
});
afterEach(() => vi.unstubAllGlobals());

test("the address is the browser's own trusted one, from one policy however often it is asked", () => {
  const types = trustedTypes();
  vi.stubGlobal("trustedTypes", types);
  expect(workerAddress()).toEqual({ trusted: PUSH_WORKER_URL });
  expect(workerAddress()).toEqual({ trusted: PUSH_WORKER_URL });
  expect(types.createPolicy).toHaveBeenCalledTimes(1);
});

// WHAT THE POLICY IS WORTH: script put into the page finds one that blesses
// nothing but the worker there is. Mutation: hand back what it is asked for.
test("the policy answers the one address whatever it is asked for", () => {
  const types = trustedTypes();
  vi.stubGlobal("trustedTypes", types);
  workerAddress();
  const rules = types.made.get(PUSH_WORKER_POLICY);
  expect(rules?.createScriptURL("https://elsewhere.example.net/sw.js")).toBe(PUSH_WORKER_URL);
  expect(Object.keys(rules ?? {})).toEqual(["createScriptURL"]);
});

test("a browser without Trusted Types is handed the address itself", () => {
  expect(workerAddress()).toBe(PUSH_WORKER_URL);
});
