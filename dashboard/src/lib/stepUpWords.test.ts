import { expect, test } from "vitest";
import { stepUpAhead } from "./stepUpWords.ts";

// A sign-in of the last minutes counts, so a line that promises the question is untrue then.
test("what is said before a step-up doesn't promise that it comes", () => {
  expect(stepUpAhead("Saving")).toBe("Saving asks you to confirm it’s you unless you did recently");
});
