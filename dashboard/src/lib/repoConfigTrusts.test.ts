/**
 * What the trusted repository configs say, and which refusals of a revoke are
 * about the trust rather than the request.
 */

import { expect, test } from "vitest";

import { readAtWords, revokeWords, rootWords, settledRefusal } from "./repoConfigTrusts.ts";
import { RestError } from "~/protocol/rest.ts";

const engine = (status: number, code: string) =>
  new RestError(status, { error: code, detail: "said" }, null, true);

// A REFUSAL ABOUT THE TRUST SETTLES THE PRESS: the engine's own 412
// `version_moved` or 404 `not_found` would be refused the same however often
// it is sent. A store that did not answer, or a proxy's page carrying the same
// code, says nothing of the trust. Mutation: settle on the status alone, or on
// an answer the engine did not write, and this is red.
test("only the engine's moved or gone settles a revoke", () => {
  expect(settledRefusal(engine(412, "version_moved"))).toBe(true);
  expect(settledRefusal(engine(404, "not_found"))).toBe(true);
  expect(settledRefusal(engine(503, "unavailable"))).toBe(false);
  expect(settledRefusal(engine(428, "bad_if_match"))).toBe(false);
  expect(settledRefusal(new RestError(412, { error: "version_moved" }, null, false))).toBe(false);
});

// THE REVOKE SAYS WHAT CHANGES AND WHAT DOES NOT: the seat's next start of
// that harness treats the config as untrusted, a run going now keeps what it
// loaded, and the seat can trust it again. Mutation: drop the running run's
// sentence, and this is red.
test("a revoke says the next start loses it and a running run keeps it", () => {
  const words = revokeWords(
    { repo: "web", harness: "antigravity-cli", digest: "3f2a9c1b7d04".padEnd(64, "0") },
    "CTO",
  );
  expect(words).toContain("CTO's next antigravity-cli start treats web's config at 3f2a9c1b7d04");
  expect(words).toContain("A run going now keeps what its harness loaded at its start.");
  expect(words).toContain("CTO can trust it again from a run.");
});

// WHERE THE CONFIG WAS READ IS AS MUCH AS THE SEAT SAID: a branch and a short
// commit, either alone, or nothing.
test("where a config was read is the branch and commit the seat named", () => {
  expect(readAtWords({ branch: "main", commit: "abcdef1234" })).toBe("main at abcdef1");
  expect(readAtWords({ branch: "main" })).toBe("main");
  expect(readAtWords({ commit: "abcdef1234" })).toBe("abcdef1");
  expect(readAtWords({})).toBe("");
  expect(rootWords({ path: ".agents", files: 1, bytes: 40 })).toBe(".agents: 1 file, 40 B");
});
