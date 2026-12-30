import { expect, test } from "vitest";
import type { SetupRequirement } from "~/contract/setup.ts";
import { alongTo, movedFrom } from "./moved.ts";

const URL_ROW = {
  field: "url",
  label: "Address",
  kind: "url",
  present: false,
  default: "https://desk.example.com",
} as SetupRequirement;
const KEY = {
  field: "key",
  label: "Access token",
  kind: "secret",
  present: true,
  value: "${DESK_KEY}",
  sent_to: ["url"],
} as SetupRequirement;
const AGAIN =
  "Enter the access token again: the stored one was given for https://desk.example.com.";

// THE FORM SAYS IT IN THE ENGINE'S WORDS (`setup.Moved`), before Test or Save does.
// Mutation: compare the text, or take the reference the box shows as an answer.
test.each([
  ["another host", { url: "https://other.example.com" }, {}, AGAIN],
  ["what the box shows", { url: "https://other.example.com", key: "${DESK_KEY}" }, {}, AGAIN],
  ["another port", { url: "https://desk.example.com:8443" }, {}, AGAIN],
  ["the default, emptied", { url: "" }, {}, ""],
  ["another path", { url: "https://desk.example.com/a" }, {}, ""],
  ["an address half typed", { url: "https:" }, {}, ""],
  ["a reference, which the engine reads", { url: "${DESK_URL}" }, {}, ""],
  ["the key typed", { url: "https://other.example.com", key: "sk-1" }, {}, ""],
  ["no key stored", { url: "https://other.example.com" }, { present: false }, ""],
  ["a key that goes elsewhere", { url: "https://other.example.com" }, { sent_to: undefined }, ""],
])("%s", (_what, typed: Record<string, string>, over, want) => {
  const key = { ...KEY, ...over };
  expect(movedFrom(key, [URL_ROW, key], (field) => typed[field] ?? "")).toBe(want);
});

test("a stored reference is compared by what it reads as", () => {
  const url = { ...URL_ROW, value: "${DESK_URL}", resolved_value: "https://old.example.com" };
  const said = (typed: string) =>
    movedFrom(KEY, [url, KEY], (field) => (field === "url" ? typed : ""));
  expect(said("${DESK_URL}")).toBe("");
  expect(said("https://old.example.com/")).toBe("");
  expect(said("https://desk.example.com")).toContain("given for https://old.example.com.");
});

// WHO GOES ALONG is said while the address leads elsewhere, and of agents with a key alone.
// Mutation: say it of every change.
test.each([
  ["one", ["Engineer"], "https://other.example.com", "Engineer then signs in there too."],
  [
    "two",
    ["Engineer", "Reviewer"],
    "https://other.example.com",
    "Engineer and Reviewer then sign in there too.",
  ],
  ["many", ["A", "B", "C", "D"], "https://other.example.com", "4 agents then sign in there too."],
  ["another path", ["Engineer"], "https://desk.example.com/eu", ""],
  ["the default, emptied", ["Engineer"], "", ""],
  ["nobody", undefined, "https://other.example.com", ""],
])("%s of the agents' keys", (_what, keys_of, typed, want) => {
  expect(alongTo({ ...URL_ROW, keys_of }, typed)).toBe(want);
});
