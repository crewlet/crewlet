/** The rule every create page holds a title to before the press. */

import { expect, test } from "vitest";
import { ARTIFACT_TITLE_MAX_BYTES } from "~/contract/artifactsworkspace.ts";
import { titleHold, titleProblem } from "./create.ts";

// A TITLE IS MEASURED AS IT IS SENT, on one line: white space that folds away never holds the
// press, and a title of nothing else is none.
// Mutation: measure the title as it was typed.
test("a title is held to its bound as the line it is sent as", () => {
  const full = "x".repeat(ARTIFACT_TITLE_MAX_BYTES - 2);
  expect(titleProblem(`${full}\t \ty`)).toBeUndefined();
  expect(titleProblem(`${full}\tyz`)).toBe("That title is 1 character too long.");
  expect(titleHold("\t\u0000")).toBe("Give it a title.");
  expect(titleHold("Q3\tplan")).toBeUndefined();
});
