/**
 * What the ranked-search screens share: the bound a phrase is held to, what an
 * answer did not cover, and what a task picker says where it has no hit.
 */

import { SEARCH_QUERY_MAX } from "~/contract/wire.ts";
import type { SearchCoverage, WorkSearchAnswer } from "~/protocol/index.ts";
import { overWords, utf8Bytes } from "./format.ts";
import type { SearchQueryResult } from "./useSearchQuery.ts";

/**
 * Why a phrase is too long to search, or null when it is not: the engine's own
 * bound (`SEARCH_QUERY_MAX`), measured as the engine measures it — UTF-8 bytes
 * of the phrase with the whitespace at its ends trimmed.
 *
 * A SCREEN SENDS NOTHING PAST IT AND SAYS THIS, for every one of the engine's
 * ranked questions (`work_search`, `knowledge`, `chat_search`). Sent, it
 * is refused as `bad_params`, and a search that quietly lost its results to a
 * refusal reads as a company with nothing written down. Cut to fit, it is a
 * search on wherever the cut fell — and a `maxLength` on the box is that same
 * cut, made by the browser on a paste.
 */
export function searchTooLong(phrase: string): string | null {
  const text = phrase.trim();
  if (utf8Bytes(text) <= SEARCH_QUERY_MAX) return null;
  return `This is ${overWords(text, SEARCH_QUERY_MAX)} for a search. Search on a few keywords or a phrase, not a pasted passage.`;
}

/**
 * What a ranked search that RAN did not cover, in a sentence, or null when it
 * covered everything. An answer that says `available: false` says why in its
 * own words instead (`components/SearchCoverageNote.tsx`).
 *
 * A SEARCH SLICE IS NOT A NODE'S EVENTS. Every data node holds the whole corpus
 * and scans a range of its buckets; a node that did not answer is a range
 * nobody scanned, so the sentence is about MATCHES THAT ARE NOT LISTED, never
 * "what that node published", which is the history answers' shape.
 */
export function searchCoverageNote(
  answer: { coverage: SearchCoverage } | null | undefined,
): { sentence: string; nodes: { id: string; error: string }[] } | null {
  if (!answer || answer.coverage.complete) return null;
  const { nodes, buckets_missing: missing } = answer.coverage;
  if (nodes.length === 0) {
    // NO NODE SEARCHED: the backend was asked and did not answer, as a vendor
    // site that failed does not.
    return {
      sentence:
        "The search did not complete because the backend did not answer, so an empty list here is not proof that nothing matches.",
      nodes: [],
    };
  }
  const part =
    missing > 0
      ? `${missing.toLocaleString()} of the corpus's buckets went unsearched`
      : "part of the fleet did not answer";
  return {
    sentence: `This search is partial: ${part}, so matches there are not listed.`,
    nodes: nodes.filter((n) => !n.answered).map((n) => ({ id: n.id, error: n.error })),
  };
}

/**
 * What a task picker says in place of hits: why its search has none to show,
 * and that no task matches only of a search that ran. A reader told that of an
 * index still building files the duplicate.
 */
export function noTaskWords(
  search: Pick<
    SearchQueryResult<WorkSearchAnswer>,
    "tooLong" | "withheld" | "error" | "detail" | "data"
  >,
): string {
  if (search.tooLong) return search.tooLong;
  if (search.withheld) return search.withheld;
  if (search.error) return search.detail ?? "Task search did not run. Try again.";
  if (!search.data) return "Searching…";
  return search.data.available ? "No task matches." : "Still indexing. Try again shortly.";
}
