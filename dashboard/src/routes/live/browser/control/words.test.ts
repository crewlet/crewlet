import { describe, expect, test } from "vitest";
import { BROWSER_CONTROL_ENDS, BROWSER_NOTE_DELIVERIES } from "~/contract/browser.ts";
import type { BrowserControlTaken } from "~/protocol/types.ts";
import {
  END_WORDS,
  HELD_WORDS,
  NOTE_WORDS,
  SUSPENDED_WORDS,
  TAKE_WARNING,
  agentHasWords,
  controllingWords,
  controlsLabel,
  endedTitle,
  endedWords,
  handBackTitle,
  holderWords,
  idleWords,
  interruptedWords,
  plain,
  returningWords,
  takeTitle,
  takingWords,
  unseenWords,
  waitLimitWords,
  watchersWords,
  type Sentence,
} from "./words.ts";

const TAKEN: BrowserControlTaken = {
  epoch: 7,
  phase: "taking",
  ttl_ms: 30_000,
  renew_every_ms: 10_000,
  arm_limit_ms: 90_000,
  idle_limit_ms: 300_000,
  idle_warn_ms: 240_000,
};

/** The names a sentence marks, each drawn isolated. */
const namesIn = (sentence: Sentence | null) =>
  (sentence ?? []).flatMap((part) => (typeof part === "string" ? [] : [part.name]));

describe("who has the browser, in words", () => {
  // Mutation: write a name into a sentence unmarked, or a possessive by hand.
  test("a sentence says whose browser it is by the seat's name, marked, or as the agent's where there is none", () => {
    const told: [(agent: string) => Sentence, string, string][] = [
      [agentHasWords, "Iris has control of its browser.", "The agent has control of its browser."],
      [
        returningWords,
        "Iris gets its browser back in a moment.",
        "The agent gets its browser back in a moment.",
      ],
      [
        takingWords,
        "You are taking control of Iris' browser.",
        "You are taking control of the agent's browser.",
      ],
      [
        controllingWords,
        "You are controlling Iris' browser.",
        "You are controlling the agent's browser.",
      ],
      [
        interruptedWords,
        "Your control of Iris' browser is interrupted.",
        "Your control of the agent's browser is interrupted.",
      ],
      [takeTitle, "Take control of Iris' browser?", "Take control of the agent's browser?"],
      [handBackTitle, "Hand Iris' browser back", "Hand the agent's browser back"],
    ];
    for (const [words, named, unnamed] of told) {
      expect(plain(words("Iris"))).toBe(named);
      expect(namesIn(words("Iris"))).toEqual(["Iris"]);
      expect(plain(words(""))).toBe(unnamed);
      expect(namesIn(words(""))).toEqual([]);
    }
    expect(controlsLabel("Iris")).toBe("Control of Iris' browser");
    expect(controlsLabel("")).toBe("Control of the agent's browser");
  });

  // Mutation: say a hold asked for as one held.
  test("somebody's hold says whether they have it yet", () => {
    expect(plain(holderWords("Sam Lee", "held"))).toBe("Sam Lee is controlling this browser.");
    expect(plain(holderWords("Sam Lee", "taking"))).toBe(
      "Sam Lee is taking control of this browser.",
    );
    expect(namesIn(holderWords("Sam Lee", "held"))).toEqual(["Sam Lee"]);
  });

  // Mutation: name everybody, or lose those the engine counted rather than named.
  test("who else watches: three by name, the rest counted, and nothing for nobody", () => {
    const told: [string[], number, string | null][] = [
      [[], 0, null],
      [[], 1, "1 person"],
      [[], 70, "70 people"],
      [["Ana"], 0, "Ana"],
      [["Ana"], 2, "Ana and 2 more"],
      [["Ana", "Sam"], 0, "Ana and Sam"],
      [["Ana", "Sam", "Priya"], 0, "Ana, Sam, and Priya"],
      [["Ana", "Sam", "Priya", "Tom"], 0, "Ana, Sam, Priya, and 1 more"],
      [["Ana", "Sam", "Priya", "Tom", "Lou"], 9, "Ana, Sam, Priya, and 11 more"],
    ];
    for (const [names, more, words] of told) {
      const said = watchersWords(names, more);
      expect(said && plain(said)).toBe(words && `Also watching: ${words}`);
      expect(namesIn(said)).toEqual(names.slice(0, 3));
    }
  });
});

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

  // Mutation: say a figure the answer did not give, one of a unit as a count,
  // or more time left than is.
  test("the idle warning says the take's own figure, and what is left short of the minute", () => {
    expect(idleWords(TAKEN, 60_000, false)).toBe(
      "You have not used the browser for 4 minutes. Control ends in a minute unless you do.",
    );
    expect(idleWords(TAKEN, 59_999, false)).toBe(
      "You have not used the browser for 4 minutes. Control ends in less than a minute unless you do.",
    );
    expect(idleWords({ ...TAKEN, idle_warn_ms: 90_000 }, 179_999, false)).toBe(
      "You have not used the browser for 1m 30s. Control ends in 2 minutes unless you do.",
    );
    // Handing it back, the person is told to finish rather than to use it.
    expect(idleWords(TAKEN, 60_000, true)).toBe(
      "You have not used the browser for 4 minutes. Control ends in a minute: hand it back before then.",
    );
  });

  // Mutation: say the agent cannot touch the browser, which its shell still
  // reaches, or that it waits, which it may not.
  test("a hold is said to refuse the agent's browser calls, no more", () => {
    for (const words of [TAKE_WARNING.waits, TAKE_WARNING.unconnected, HELD_WORDS]) {
      expect(words).toMatch(/browser calls are refused/);
      expect(words).not.toMatch(/cannot use|waits/);
    }
  });

  // Mutation: say the person still controls a browser the view may show
  // somebody else holding, or name Let go where the open form offers none.
  test("an interruption and a picture not shown claim no more than the view says", () => {
    expect(SUSPENDED_WORDS).not.toMatch(/you still|you control/i);
    for (const press of [null, "Watch here"]) {
      expect(unseenWords(press)).not.toMatch(/let go|still control/i);
    }
    expect(unseenWords("Watch here")).toBe("Press Watch here to see it again, or hand it back.");
  });

  // Mutation: word the wait by the contract's figure rather than the take's.
  test("what ends a wait is said with the take's own limit", () => {
    expect(waitLimitWords(TAKEN)).toBe("An action still running after 1m 30s is stopped.");
    expect(waitLimitWords({ ...TAKEN, arm_limit_ms: 60_000 })).toBe(
      "An action still running after a minute is stopped.",
    );
  });

  // Mutation: head a note that arrived as one that did not, or leave a lost one unheaded.
  test("an end is headed by a note the agent did not get, or may not have", () => {
    const fates = [...BROWSER_NOTE_DELIVERIES, "not_delivered", "shown_to_nobody"] as const;
    for (const fate of fates) {
      const arrived = fate === "delivered" || fate === "none";
      expect(endedTitle("handed_back", fate) === undefined, fate).toBe(arrived);
    }
    for (const end of [...BROWSER_CONTROL_ENDS, "unheld", "unknown", "signed_out"] as const) {
      expect(endedTitle(end, null), end).toBeUndefined();
    }
    expect(endedTitle("missed", null)).toBe("You did not get control");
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
