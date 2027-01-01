/**
 * What somebody who approves a text by reading it would not see in it, or would take for something else: the
 * engine's rule for a command (`internal/unseen`, `ConcealsInCode`), and a part of its own for each such sign.
 */

import { OTHER_BLANKS } from "~/contract/unseen.ts";

/** What nobody sees: a control, a sign without a width, a turn of the direction, a filler, a line break of Unicode's. */
const UNSEEN = String.raw`\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}`;
/** And each blank but the space, for which a reader takes it, and a shell for a letter. */
const HIDDEN = String.raw`${UNSEEN}\p{Zs}${OTHER_BLANKS}`;

const PIECES = new RegExp(
  `(?<blanks> +)|(?<tab>\t)|(?<sign>[${HIDDEN}])|(?<ascii>[!-~]+)|(?<other>[^ -~${HIDDEN}]+)`,
  "gu",
);

/** A part of a line, by what a reader has to be told of it: nothing of what is ASCII. */
export interface Piece {
  kind: "ascii" | "other" | "blanks" | "tab" | "sign";
  text: string;
}

/** A line of a text in parts, each of its signs in one of them. */
export function piecesOf(line: string): Piece[] {
  return [...line.matchAll(PIECES)].map(({ 0: text, groups }) => ({
    kind: Object.keys(groups!).find((kind) => groups![kind] !== undefined) as Piece["kind"],
    text,
  }));
}

/** A sign by its code, as JSON writes a control character, one outside the BMP by both its halves. */
export function codeOf(sign: string): string {
  return sign
    .split("")
    .map((unit) => `\\u${unit.charCodeAt(0).toString(16).padStart(4, "0")}`)
    .join("");
}

const CONCEALS = new RegExp(`(?![\t\n])[${UNSEEN}]`, "u");
/** A picture is seen, whichever signs it is made of. */
const PICTURES = new RegExp(String.raw`\p{RGI_Emoji}`, "gv");

/** Whether `words` that people read hold a sign that none of them sees. There another blank is one, as in French. */
export const conceals = (words: string): boolean => CONCEALS.test(words.replace(PICTURES, ""));
