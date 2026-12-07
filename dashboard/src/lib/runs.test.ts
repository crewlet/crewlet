/**
 * ONE READ OF THE BOARD PER TAB, AND IT FOLLOWS THE PUSH.
 *
 * Every screen that drew a run read `executors` for itself, two or three reads
 * of one record on most screens, on polls that drifted apart, and only an
 * executor's page asked again when the live push moved its run, so the rest
 * drew a park, a resume or an end up to a poll after the record held it. The
 * frame reads it once (`RunsBoardProvider`), on each move of the push and on
 * `RUNS_POLL_MS` between them, and this reads the tree to hold it: a
 * `useQuery("executors")` anywhere else is a screen reading it for itself.
 *
 * Mutation: put `useQuery("executors", undefined, { pollMs: RUNS_POLL_MS })`
 * back in `lib/useAttention.ts`, and this names the line.
 */

import { expect, test } from "vitest";

import { lineOf, modules, parse, stringValue, walk, type Node } from "../test/source.ts";
import { RUNS_POLL_MS, runAskTexts } from "./runs.ts";

test("the board is read in one place, which follows the push and polls on RUNS_POLL_MS", () => {
  const sites: string[] = [];
  const options: string[] = [];
  for (const mod of modules()) {
    if (mod.lang === "dts") continue;
    const line = lineOf(mod.text);
    walk(parse(mod.text, mod.lang), (n) => {
      if (n.type !== "CallExpression") return;
      const callee = n.callee as Node;
      if (callee.type !== "Identifier" || callee.name !== "useQuery") return;
      const [what, , given] = n.arguments as Node[];
      if (stringValue(what) !== "executors") return;
      sites.push(`${mod.path}:${line(n.start)}`);
      for (const p of given?.type === "ObjectExpression" ? (given.properties as Node[]) : []) {
        const key = p.key as Node;
        const value = p.value as Node;
        if (p.type !== "Property" || key.type !== "Identifier") continue;
        options.push(
          `${String(key.name)}: ${value.type === "Identifier" ? String(value.name) : value.type}`,
        );
      }
    });
  }
  const own = sites.filter((site) => site.startsWith("lib/runs.ts:"));
  expect(
    sites.filter((site) => !own.includes(site)),
    "these read the board for themselves",
  ).toEqual([]);
  // NOT VACUOUS: the frame's one read, following the push between its polls.
  expect(own).toHaveLength(1);
  expect(options).toEqual(["pollMs: RUNS_POLL_MS", "refetchOnMove: moves"]);
  expect(RUNS_POLL_MS).toBe(20_000);
});

// A RUN'S QUESTION IS ITS TITLE, WHOLE, AND ITS CONTEXT IS ITS OWN: one
// message of the question, the context and the decision's texts, with nothing
// split out of the question. It was split at its first sentence where a row
// carried no context, and a question with a full stop of its own lost the
// rest of itself to the context.
//
// Mutation: split the question at its first sentence again, or leave the
// context out, and this fails.
test("a run's question is one message of its title and its context, never split", () => {
  expect(
    runAskTexts({
      question: "Should I drop the legacy flag (e.g. --old)? Nothing reads it.",
      question_context: "",
    }),
  ).toEqual(["Should I drop the legacy flag (e.g. --old)? Nothing reads it."]);
  expect(
    runAskTexts({
      question: "Keep the cache?",
      question_context: "**Cold** start costs 4s.",
      decision: {
        question: "Keep the cache?",
        options: [{ id: "keep", label: "Keep it" }],
        role: "approver",
      },
    }),
  ).toEqual(["Keep the cache?", "**Cold** start costs 4s.", "Keep it"]);
  expect(runAskTexts({ question_context: "" })).toEqual([]);
});
