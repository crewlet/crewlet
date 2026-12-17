/**
 * How a copy of a held browser's selection went, in the panel's words. Every
 * figure is the contract's.
 */

import { BROWSER_TEXT_MAX_CHARS } from "~/contract/browser.ts";
import { plural } from "~/lib/format.ts";

/** The most characters one text holds, or a copy hands back, as a bound is said. */
const MOST = plural(BROWSER_TEXT_MAX_CHARS, "character");

/**
 * How a copy went: written whole; written as far as the box read it; refused
 * as nothing was selected, said as the box's refusal; or not made at all, said
 * only where nothing beside it says why.
 */
export const COPY_WORDS = {
  whole: "Copied.",
  cut: `Only the first ${MOST} were copied.`,
  unselected: "Nothing is selected on the page, so nothing was copied. Select something first.",
  none: "Nothing was copied. Try again.",
} as const;

/** A copy the person's own web browser would not write, shown for them to copy by hand. */
export const BY_HAND = {
  label: "Text to copy",
  words: "Your web browser did not let Crewlet write this to your clipboard. Copy it from here.",
  cut: `It is only the first ${MOST} of what you selected.`,
  done: "Done",
} as const;
