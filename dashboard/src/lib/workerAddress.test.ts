// @vitest-environment node
/**
 * The two workers' addresses, through the page's one Trusted Types policy.
 */

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { RECOGNIZER_URL } from "~/contract/dictation.ts";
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
let startRecognizer: () => Worker;
beforeEach(async () => {
  vi.resetModules();
  ({ workerAddress, startRecognizer } = await import("./workerAddress.ts"));
});
afterEach(() => vi.unstubAllGlobals());

test("the address is the browser's own trusted one, from one policy however often it is asked", () => {
  const types = trustedTypes();
  vi.stubGlobal("trustedTypes", types);
  expect(workerAddress()).toEqual({ trusted: PUSH_WORKER_URL });
  expect(workerAddress()).toEqual({ trusted: PUSH_WORKER_URL });
  expect(types.createPolicy).toHaveBeenCalledTimes(1);
});

/** A browser whose `Worker` keeps what it was started at. */
function workers() {
  const started: unknown[] = [];
  vi.stubGlobal(
    "Worker",
    class {
      constructor(at: unknown) {
        started.push(at);
      }
    },
  );
  return started;
}

test("the recognizer starts at its own trusted address, from the same policy", () => {
  const types = trustedTypes();
  vi.stubGlobal("trustedTypes", types);
  const started = workers();
  workerAddress();
  startRecognizer();
  expect(started).toEqual([{ trusted: RECOGNIZER_URL }]);
  expect(types.createPolicy).toHaveBeenCalledTimes(1);
});

// WHAT THE POLICY IS WORTH: script put into the page finds one that blesses
// nothing but the workers there are. Mutation: hand back what it is asked for.
test("the policy answers one of the two addresses whatever it is asked for", () => {
  const types = trustedTypes();
  vi.stubGlobal("trustedTypes", types);
  workerAddress();
  const rules = types.made.get(PUSH_WORKER_POLICY);
  for (const url of [
    "https://elsewhere.example.net/sw.js",
    `${RECOGNIZER_URL}?x`,
    `//x${RECOGNIZER_URL}`,
  ]) {
    expect(rules?.createScriptURL(url), url).toBe(PUSH_WORKER_URL);
  }
  expect(Object.keys(rules ?? {})).toEqual(["createScriptURL"]);
});

test("a browser without Trusted Types is handed the address itself", () => {
  const started = workers();
  startRecognizer();
  expect(workerAddress()).toBe(PUSH_WORKER_URL);
  expect(started).toEqual([RECOGNIZER_URL]);
});
