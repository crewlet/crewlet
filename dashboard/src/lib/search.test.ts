/**
 * The bound a phrase is held to, and what a search that ran did not cover:
 *
 *  - A PARTIAL ANSWER IS SAID, naming only the nodes that did not answer.
 *  - A BACKEND THAT DID NOT ANSWER is no partial answer: nothing was searched,
 *    so an empty list proves nothing.
 *  - A COMPLETE ONE SAYS NOTHING.
 *
 * And a task picker with nothing to list says that no task matches only of a
 * search that ran.
 */

import { expect, test } from "vitest";

import { SEARCH_QUERY_MAX } from "~/contract/wire.ts";
import type { SearchCoverage } from "~/protocol/index.ts";
import { noTaskWords, searchCoverageNote, searchTooLong } from "./search.ts";

// THE SEARCH BOUND IS THE ENGINE'S, MEASURED AS THE ENGINE MEASURES IT: UTF-8
// bytes of the trimmed phrase. At it a phrase is searched; past it the
// sentence names its size and the limit, which is what the person changes.
test("a phrase is too long to search exactly past the engine's bound, in bytes", () => {
  expect(searchTooLong("x".repeat(SEARCH_QUERY_MAX))).toBeNull();
  expect(searchTooLong(`  ${"x".repeat(SEARCH_QUERY_MAX)}\n`)).toBeNull();
  expect(searchTooLong("x".repeat(SEARCH_QUERY_MAX + 1))).toBe(
    `This is 1 character too long for a search. Search on a few keywords or a phrase, not a pasted passage.`,
  );
  // 134 three-byte runes are 402 bytes in a string JavaScript calls 134 long.
  expect(searchTooLong("語".repeat(134))).toMatch(/^This is about 1 character too long/);
});

/** What `searchCoverageNote` says of an answer covering this. */
const note = (coverage: SearchCoverage) => searchCoverageNote({ coverage });
const ANSWERED = { id: "node-a", answered: true, error: "" };
const SILENT = { id: "node-b", answered: false, error: "no answer within 3s" };

test("a complete search, and one with no answer yet, say nothing", () => {
  expect(note({ nodes: [ANSWERED], complete: true, buckets_missing: 0 })).toBeNull();
  // A wiki is one service: a call that succeeded names no node and is complete.
  expect(note({ nodes: [], complete: true, buckets_missing: 0 })).toBeNull();
  expect(searchCoverageNote(null)).toBeNull();
});

test("a partial search says how much was not searched, and names only who did not answer", () => {
  expect(note({ nodes: [ANSWERED, SILENT], complete: false, buckets_missing: 1200 })).toEqual({
    sentence: `This search is partial: ${(1200).toLocaleString()} of the corpus's buckets went unsearched, so matches there are not listed.`,
    nodes: [{ id: "node-b", error: "no answer within 3s" }],
  });
  // INCOMPLETE WITH NO BUCKET COUNTED MISSING is still said.
  expect(note({ nodes: [ANSWERED, SILENT], complete: false, buckets_missing: 0 })?.sentence).toBe(
    "This search is partial: part of the fleet did not answer, so matches there are not listed.",
  );
});

test("a backend that did not answer is a search that did not complete, never a partial one", () => {
  expect(note({ nodes: [], complete: false, buckets_missing: 0 })).toEqual({
    sentence:
      "The search did not complete because the backend did not answer, so an empty list here is not proof that nothing matches.",
    nodes: [],
  });
});

const ASKED = { tooLong: null, withheld: null, error: null, data: null };
const RAN = {
  hits: [],
  available: true,
  coverage: { nodes: [ANSWERED], complete: true, buckets_missing: 0 },
};

test.each([
  ["a search that ran", { data: RAN }, "No task matches."],
  ["one not answered yet", {}, "Searching…"],
  [
    "one whose index is still building",
    { data: { ...RAN, available: false, reason: "building" } },
    "Still indexing. Try again shortly.",
  ],
  // THE ANSWER ON HAND IS AN EARLIER TERM'S beside a failure.
  [
    "one that failed",
    { error: "timeout" as const, data: RAN },
    "Task search did not run. Try again.",
  ],
  [
    "one the engine refused",
    { error: "bad_params" as const, detail: "q is 401 bytes" },
    "q is 401 bytes",
  ],
  ["one never sent", { tooLong: "This is 1 character too long." }, "This is 1 character too long."],
  ["one the reader may not ask", { withheld: "Search needs Worklet." }, "Search needs Worklet."],
])("a picker with no hit says why: %s", (_, search, said) => {
  expect(noTaskWords({ ...ASKED, ...search })).toBe(said);
});
