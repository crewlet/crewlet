/** A sentence of the controls' words, drawn with each name in it isolated. */

import type { Sentence } from "./words.ts";

/**
 * sentence, each name in a `bdi`: somebody chose it, so its direction marks
 * may not reorder the words around it.
 */
export function Said({ sentence }: { sentence: Sentence }) {
  return sentence.map((part, i) =>
    typeof part === "string" ? part : <bdi key={i}>{part.name}</bdi>,
  );
}
