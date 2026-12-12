/**
 * Text trimmed exactly as the engine trims it before it judges or records it
 * (`strings.TrimSpace`, which is Go's `unicode.IsSpace`).
 *
 * NOT `String.prototype.trim`: that keeps U+0085 (NEL), which the engine
 * trims, and trims U+FEFF (BOM), which the engine keeps, so text with either
 * at an end would be read one way here and the other way there.
 *
 * ITS OWN MODULE, as two chunks need it and neither imports the other: the
 * charter editor counts a draft as the engine will judge it, and Ask Crewlet
 * tells a question's words in a transcript as the engine recorded them.
 */

/** The white space the engine trims, written as escapes. */
const LEADING_SPACE =
  /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+/;
const TRAILING_SPACE =
  /[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/;

/** `text` trimmed exactly as the engine trims it. */
export function trimLikeEngine(text: string): string {
  return text.replace(LEADING_SPACE, "").replace(TRAILING_SPACE, "");
}
