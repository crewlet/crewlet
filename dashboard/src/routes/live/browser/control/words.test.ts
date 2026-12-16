import { describe, expect, test } from "vitest";
import { BROWSER_CONTROL_ENDS, BROWSER_NOTE_DELIVERIES } from "~/contract/browser.ts";
import type { BrowserControlTaken } from "~/protocol/types.ts";
import { END_WORDS, endedWords, idleWords, NOTE_WORDS } from "./words.ts";

const TAKEN: BrowserControlTaken = {
  epoch: 7,
  phase: "taking",
  ttl_ms: 30_000,
  renew_every_ms: 10_000,
  arm_limit_ms: 90_000,
  idle_limit_ms: 300_000,
  idle_warn_ms: 240_000,
};

describe("a person's control, in words", () => {
  // Mutation: word two ends alike, or leave one unsaid.
  test("every end and every note's fate is said, each its own way", () => {
    const ends = [...BROWSER_CONTROL_ENDS, "unheld", "unknown", "signed_out", "missed"] as const;
    for (const end of ends) expect(END_WORDS[end], end).toMatch(/\.$/);
    expect(new Set(ends.map((end) => END_WORDS[end])).size).toBe(ends.length);
    const fates = [...BROWSER_NOTE_DELIVERIES, "not_delivered", "shown_to_nobody"] as const;
    for (const fate of fates)
      expect(NOTE_WORDS[fate], fate).toMatch(fate === "none" ? /^$/ : /\.$/);
    expect(new Set(fates.map((fate) => NOTE_WORDS[fate])).size).toBe(fates.length);
  });

  // Mutation: word a lapse as this page going quiet, where the engine may have heard every renewal.
  test("a lapse names no cause", () => {
    expect(END_WORDS.lapsed).not.toMatch(/page|hear/i);
  });

  // Mutation: word a take whose 202 this page never heard as control the person had.
  test("an end a take meets before this page hears its 202 never says the person had control", () => {
    for (const end of ["missed", "signed_out"] as const) {
      expect(END_WORDS[end], end).not.toMatch(/no longer|control ended|renewed/i);
    }
  });

  // Mutation: say a figure the answer did not give, or one of a unit as a count.
  test("the idle warning says the take's own figures, as the panel's words have them", () => {
    expect(idleWords(TAKEN)).toBe(
      "You have not used the browser for 4 minutes. Control ends in a minute unless you do.",
    );
    expect(idleWords({ ...TAKEN, idle_warn_ms: 90_000, idle_limit_ms: 210_000 })).toBe(
      "You have not used the browser for 1m 30s. Control ends in 2 minutes unless you do.",
    );
  });

  // Mutation: word an idle end without the limit its take gave, or a note's fate before its end.
  test("an end says how control ended, then what became of the note, idle with its limit", () => {
    expect(endedWords("idle", null, TAKEN)).toBe(
      "Control ended: you had not used the browser for 5 minutes.",
    );
    expect(endedWords("idle", null, null)).toBe(END_WORDS.idle);
    expect(endedWords("revoked", "shown_to_nobody", TAKEN)).toBe(
      `${END_WORDS.revoked} ${NOTE_WORDS.shown_to_nobody}`,
    );
    expect(endedWords("handed_back", "none", TAKEN)).toBe(END_WORDS.handed_back);
  });
});
