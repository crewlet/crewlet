/**
 * The files this node offers dictation from, and which of them this browser has.
 * The list is kept beside the files, so a language that was loaded once works
 * while the node can't be reached.
 */
import { DICTATION_LANGUAGES_PATH, type DictationOffer } from "~/contract/dictation.ts";
import { readDictationOffer } from "~/protocol/dictation.ts";

/** The browser's store of the list and the files, which the worker fills (`recognizer.js`). */
export const DICTATION_CACHE = "crewlet-dictation";

/** The store, or null where the browser gives none, as some private windows don't. */
async function store(): Promise<Cache | null> {
  try {
    return await caches.open(DICTATION_CACHE);
  } catch {
    return null;
  }
}

const files = (offer: DictationOffer): string[] =>
  [offer.module, offer.relaxed_module, offer.voice_detector, ...offer.packs].map((f) => f.path);

/** Keeps the new list, and drops every file of an older one. */
async function keep(offer: DictationOffer): Promise<void> {
  const kept = await store();
  if (!kept) return;
  try {
    const current = new Set([DICTATION_LANGUAGES_PATH, ...files(offer)]);
    for (const request of await kept.keys()) {
      if (!current.has(new URL(request.url).pathname)) await kept.delete(request);
    }
    await kept.put(DICTATION_LANGUAGES_PATH, new Response(JSON.stringify(offer)));
  } catch {
    // A full disk keeps nothing: the next press asks the node again.
  }
}

let asked: Promise<DictationOffer> | null = null;

async function ask(): Promise<DictationOffer> {
  try {
    const offer = await readDictationOffer();
    await keep(offer);
    return offer;
  } catch (error) {
    asked = null;
    const kept = await (await store())?.match(DICTATION_LANGUAGES_PATH);
    if (kept) return (await kept.json()) as DictationOffer;
    throw error;
  }
}

/** The list, asked of the node once a page, and again after it couldn't be had. */
export function dictationOffer(): Promise<DictationOffer> {
  return (asked ??= ask());
}

/** The paths of the files this browser has already. */
export async function loadedFiles(): Promise<ReadonlySet<string>> {
  const kept = await store();
  const requests = (await kept?.keys()) ?? [];
  return new Set(requests.map((request) => new URL(request.url).pathname));
}
