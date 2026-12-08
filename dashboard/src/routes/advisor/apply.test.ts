// @vitest-environment node
/**
 * What an Apply that failed says: the engine's sentence where the engine
 * wrote the refusal, and never its words for an answer it did not write.
 */

import { expect, test } from "vitest";

import { RestError } from "~/protocol/rest.ts";
import { failureWords } from "./apply.ts";

// AN ANSWER IS THE ENGINE'S BY ITS MARK, NEVER BY ITS STATUS OR ITS BODY
// ([RestError.unanswered]): a gateway's 409 is no finding that moved, and its
// JSON no sentence of the engine's. Mutation: read the status or the body
// before asking whose answer it is, and the gateway's answers read as a
// finding moving and as the engine refusing the change.
test("an answer the engine did not write says who answered, never the engine's refusal", () => {
  const moved = { error: "conflict", message: "This changed since you read it.", detail: "moved" };
  expect(failureWords(new RestError(409, moved))).toBe(
    "Something in front of the engine answered 409.",
  );
  expect(failureWords(new RestError(504, { message: "Endpoint request timed out" }))).toBe(
    "Something in front of the engine answered 504.",
  );
  expect(failureWords(new RestError(409, moved, null, true))).toBe(
    "The finding moved while it was being checked. Close this and press Apply again.",
  );
  expect(
    failureWords(
      new RestError(
        400,
        { error: "invalid", message: "Refused.", detail: "a seat is gone" },
        null,
        true,
      ),
    ),
  ).toBe("a seat is gone");
});
