import { describe, expect, test } from "vitest";

import { answeredCount, answersIn, answersLine, draftsHeld, leftOutWords } from "./runQuestions.ts";
import type { RunAskedQuestion } from "~/protocol/index.ts";

const DATABASE: RunAskedQuestion = {
  id: "1",
  header: "Database",
  question: "Which database should the service use?",
  options: [
    { id: "1", label: "Postgres", detail: "What the other services use" },
    { id: "2", label: "SQLite" },
  ],
  multiple: false,
  recommended: ["1"],
};
const CHECKS: RunAskedQuestion = {
  id: "2",
  question: "Which checks should run on each push?",
  options: [
    { id: "1", label: "Lint" },
    { id: "2", label: "Tests" },
    { id: "3", label: "Scan" },
  ],
  multiple: true,
};
const REGION: RunAskedQuestion = { ...DATABASE, id: "3", question: "Which region?" };
const ASKED = [DATABASE, CHECKS, REGION];

const chose = (...options: string[]) => ({ options, other: false, words: "" });
const said = (words: string, ...options: string[]) => ({ options, other: true, words });

// AN ANSWER IS WHAT A PERSON GAVE A QUESTION, and a question they gave nothing is
// left out: the engine tells the run which were not answered.
//
// Mutation: send a question nobody answered, the words of a "Something else" taken
// back, or the options as they were pressed, and a case fails.
describe("the answers a form sends", () => {
  test("are one to each question given any, its options as they were offered", () => {
    expect(answersIn(ASKED, { "2": chose("3", "1"), "3": said("  Frankfurt \n") })).toEqual([
      { question: "2", options: ["1", "3"] },
      { question: "3", words: "Frankfurt" },
    ]);
    expect(answersIn(ASKED, { "2": said("and weekly the scan", "1") })).toEqual([
      { question: "2", options: ["1"], words: "and weekly the scan" },
    ]);
  });

  test("leave out the words of a Something else taken back", () => {
    expect(answersIn(ASKED, { "1": { options: ["2"], other: false, words: "MySQL" } })).toEqual([
      { question: "1", options: ["2"] },
    ]);
    expect(answersIn(ASKED, { "1": { options: [], other: false, words: "MySQL" } })).toEqual([]);
  });
});

// A SEND WAITS FOR AN ANSWER AND FOR WORDS MEANT TO BE WRITTEN, never for a question
// a person has no answer to, which the form names by its number instead.
//
// Mutation: hold the send until every question is answered, or send a "Something
// else" left blank, and a case fails.
test("a send waits for an answer, and for the words Something else was chosen for", () => {
  expect(draftsHeld(ASKED, {})).toBe("Answer a question first.");
  expect(draftsHeld([CHECKS], {})).toBe("Choose an answer first.");
  expect(draftsHeld(ASKED, { "1": chose("1"), "2": said(" ", "1") })).toBe(
    "Write your answer to question 2 first.",
  );
  expect(draftsHeld([CHECKS], { "2": said("") })).toBe("Write the answer first.");
  expect(draftsHeld(ASKED, { "1": chose("1") })).toBeUndefined();
});

test("the questions left out are named by number, once one is answered", () => {
  const answers = (...ids: string[]) => ids.map((question) => ({ question, options: ["1"] }));
  expect(leftOutWords(ASKED, [])).toBeUndefined();
  expect(leftOutWords(ASKED, answers("1", "2", "3"))).toBeUndefined();
  expect(leftOutWords(ASKED, answers("1", "3"))).toBe(
    "Question 2 has no answer. You can send without it.",
  );
  expect(leftOutWords(ASKED, answers("2"))).toBe(
    "Questions 1 and 3 have no answer. You can send without them.",
  );
  expect(answeredCount(ASKED, answers("2"))).toBe("1 of 3 questions");
  expect(answeredCount(ASKED, answers("1", "2", "3"))).toBe("all 3 questions");
  expect(answeredCount([DATABASE, CHECKS], answers("1", "2"))).toBe("both questions");
});

// ONE LINE FOR SEVERAL ANSWERS, the engine's own (`decision.Gist`): the labels chosen,
// then what was said, in the order the questions were asked.
//
// Mutation: name an option by its id, or follow the order the answers came in.
test("several answers read as one line, by their labels", () => {
  expect(
    answersLine(ASKED, [
      { question: "3", words: "**Frankfurt**" },
      { question: "2", options: ["1", "2"], words: "the scan weekly" },
      { question: "1", options: ["1"] },
    ]),
  ).toBe("Postgres; Lint, Tests: the scan weekly; Frankfurt");
});
