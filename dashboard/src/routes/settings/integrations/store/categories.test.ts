import { expect, test } from "vitest";
import { DIRECTORY } from "../categories.ts";
import { MODULE_CATEGORIES } from "./categories.ts";

// ONE LIST UNDER ONE SET OF HEADINGS, whoever made what is under them.
// Mutation: rename a heading here, or swap two categories, and this is red.
test("the store has every group of the list, under its heading and in its order", () => {
  const groups = DIRECTORY.map((g) => g.key);
  expect(
    MODULE_CATEGORIES.filter((c) => groups.includes(c.key)).map((c) => [c.key, c.heading]),
  ).toEqual(DIRECTORY.map((g) => [g.key, g.label]));
});
