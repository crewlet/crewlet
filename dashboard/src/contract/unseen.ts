/**
 * The blanks that Unicode has among its signs rather than in its category of
 * them, such as an empty pattern of Braille: a shell takes one for a letter, and
 * a reader for a space. A COPY of `internal/unseen`'s list, by which the engine
 * refuses a command, held to it by its `TestTheDashboardKnowsEveryOtherBlank`.
 */
export const OTHER_BLANKS = "\u2800\ufffc\u{1d159}\u{13441}\u{13442}\u{16fe4}";
