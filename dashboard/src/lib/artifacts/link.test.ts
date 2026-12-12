/**
 * An artifact's link is read back to the artifact it names exactly as the
 * engine reads it (`artifacts.LinkedAt`). The labels here are the engine's
 * own (`artifacts.ID.Label`), so a decoder that drifted from its encoding fails.
 */

import { expect, test } from "vitest";
import { linkedArtifact } from "./link.ts";

const ID = "0b9d2a52-6d1c-4f0e-9a51-2a7f3c1d9e32";
const LABEL = "1eejmmkd3h7gx6jh59zkr7cy68";

test.each([
  ["a label", `/artifact/${LABEL}`, "", ID],
  ["a label in any case", `/artifact/${LABEL.toUpperCase()}`, "", ID],
  [
    "every bit set",
    "/artifact/zzzzzzzzzzzzzzzzzzzzzzzzzw",
    "",
    "ffffffff-ffff-ffff-ffff-ffffffffffff",
  ],
  ["the id itself", `/artifact/${ID}`, "", ID],
  ["a label under the deployment's own path", `/crewlet/artifact/${LABEL}`, "/crewlet", ID],
])("%s names its artifact", (_what, path, root, want) => {
  expect(linkedArtifact(path, root)).toBe(want);
});

// NOTHING ELSE IS FORGIVEN: one spelling, up to case, names each artifact.
// Mutation: drop the padding check and the label one past the last names the
// same artifact; drop the ASCII check and the kelvin sign folds to a `k`.
test.each([
  ["its padding bits set", `/artifact/${LABEL.slice(0, -1)}9`, ""],
  ["a letter the alphabet leaves out", `/artifact/${LABEL.slice(0, -1)}u`, ""],
  ["a character that folds to one in the alphabet", `/artifact/${LABEL.slice(0, -1)}K`, ""],
  ["a label a character short", `/artifact/${LABEL.slice(1)}`, ""],
  ["more after the label", `/artifact/${LABEL}/standalone`, ""],
  ["the API's plural path", `/artifacts/${ID}`, ""],
  ["another deployment path", `/other/artifact/${LABEL}`, "/crewlet"],
  ["no path above the deployment's", `/artifact/${LABEL}`, "/crewlet"],
])("%s names nothing", (_what, path, root) => {
  expect(linkedArtifact(path, root)).toBeNull();
});
