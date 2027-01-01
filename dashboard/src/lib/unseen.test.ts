/** Somebody who approves a text by reading it is told of each sign in it that they would not see, or take for another. */

import { expect, test } from "vitest";
import { codeOf, conceals, piecesOf } from "./unseen.ts";

// Mutation: leave a category out of the rule, or a blank off its list, and the sign it holds is drawn as nothing.
test.each([
  ["a zero-width space", "\u{200b}", "\\u200b"],
  ["a turn of the direction", "\u{202e}", "\\u202e"],
  ["a line break that only Unicode knows", "\u{2028}", "\\u2028"],
  ["a carriage return", "\r", "\\u000d"],
  ["an escape of a terminal", "\u{9b}", "\\u009b"],
  ["a delete", "\u{7f}", "\\u007f"],
  ["a filler", "\u{3164}", "\\u3164"],
  ["a sign that chooses between two drawings", "\u{fe0f}", "\\ufe0f"],
  ["a tag letter, outside the BMP", "\u{e0061}", "\\udb40\\udc61"],
  ["a blank that is no space", "\u{a0}", "\\u00a0"],
  ["a blank among the signs", "\u{2800}", "\\u2800"],
  ["one outside the BMP", "\u{1d159}", "\\ud834\\udd59"],
])("%s is told by its code", (_, sign, code) => {
  expect(piecesOf(`rm${sign} -rf`)).toEqual([
    { kind: "ascii", text: "rm" },
    { kind: "sign", text: sign },
    { kind: "blanks", text: " " },
    { kind: "ascii", text: "-rf" },
  ]);
  expect(codeOf(sign)).toBe(code);
});

// Mutation: leave a sign out of every part, and a line is drawn without it.
test("no sign of a line is left out, and none beyond ASCII passes for one of it", () => {
  const signs = Array.from({ length: 0x110000 }, (_, c) => c).filter(
    (c) => c < 0xd800 || c > 0xdfff,
  );
  const line =
    String.fromCodePoint(0x20, 0x20) + signs.map((c) => String.fromCodePoint(c)).join("");
  const pieces = piecesOf(line);
  expect(pieces.map((p) => p.text).join("") === line).toBe(true);
  const plain = pieces.filter((p) => p.kind === "ascii").map((p) => p.text);
  expect(plain.join("")).toMatch(/^[!-~]{94}$/);
  expect(piecesOf("\t  a\u{430}")).toEqual([
    { kind: "tab", text: "\t" },
    { kind: "blanks", text: "  " },
    { kind: "ascii", text: "a" },
    { kind: "other", text: "\u{430}" },
  ]);
});

// WORDS THAT PEOPLE READ have blanks and pictures that a command has no use for. Mutation: count either, and every
// French reply and every heart is drawn twice; or let a joiner pass outside a picture, and one that hides is missed.
test.each([
  ["lines and columns", "Sorry,\n\tit is fixed.", false],
  ["a blank ahead of a mark, as in French", "Merci\u{a0}!", false],
  ["pictures of several signs", "❤\u{fe0f} 1\u{fe0f}\u{20e3} 👩\u{200d}💻", false],
  ["a joiner between letters", "fix\u{200d}ed", true],
  ["a second sign behind a picture", "❤\u{fe0f}\u{fe0f}", true],
  ["a turn of the direction", "refund \u{202e}01 EUR", true],
])("whether words conceal something: %s", (_, words, concealed) => {
  expect(conceals(words)).toBe(concealed);
});
