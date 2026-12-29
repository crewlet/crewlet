/** A typed value is held to the form the engine sends, and to nothing the page can't judge. */

import { expect, test } from "vitest";
import PUBLISHED from "../../../../internal/module/testdata/browserpatterns.json";
import { wrongForm } from "./wrongForm.ts";

const ID = {
  label: "Organization ID",
  format: "an ID in small letters",
  // As the engine writes `[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`.
  pattern:
    "(?:(?:[0-9a-f]){8,8}(?:(?:(?:\\u{2d}(?:[0-9a-f]){4,4}))){3,3}\\u{2d}(?:[0-9a-f]){12,12})",
};

// THE PUBLISHED MODULES' OWN, which the engine's suite writes from the same file
// (TestAPatternForTheBrowserIsTheOneItsSuiteRuns): a browser takes and refuses alike.
test.each(PUBLISHED)("a browser reads $pattern as the engine does", ({ browser, fits, wrong }) => {
  const r = { label: "It", format: "right", pattern: browser };
  expect(browser).not.toBe("");
  expect(wrongForm(r, fits)).toBe("");
  expect(wrongForm(r, wrong)).toBe("It has to be right.");
});

// Mutation: search the value for the pattern in place of holding the whole of
// it to it, and the ID with a letter too many is taken.
test("a value is held whole to the form its field asks for", () => {
  const good = "11111111-2222-4333-8444-555555555555";
  expect(wrongForm(ID, good)).toBe("");
  expect(wrongForm(ID, `  ${good}\n`)).toBe("");
  for (const bad of ["my-org", `${good}5`, good.replace("1", "A")])
    expect(wrongForm(ID, bad)).toBe("Organization ID has to be an ID in small letters.");
});

test("an empty box, a stored secret's name and a rule the page has not are not judged", () => {
  expect(wrongForm(ID, "")).toBe("");
  expect(wrongForm(ID, "${ORG_ID}")).toBe("");
  expect(wrongForm({ label: "Token", format: "a token" }, "x")).toBe("");
  // A PATTERN THIS BROWSER CAN'T READ says nothing of the value.
  expect(wrongForm({ ...ID, pattern: "(?P<x>a)" }, "b")).toBe("");
});
