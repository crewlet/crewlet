/**
 * What this node has of dictation's recognizer. The files themselves are the
 * worker's to fetch (`lib/dictation/recognizer.js`).
 */
import { DICTATION_LANGUAGES_PATH, type DictationOffer } from "../contract/dictation.ts";
import { rest } from "./rest.ts";

export async function readDictationOffer(): Promise<DictationOffer> {
  return (await rest.get(DICTATION_LANGUAGES_PATH)) as DictationOffer;
}
