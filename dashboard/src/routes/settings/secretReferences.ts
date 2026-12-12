/**
 * `GET /config/references`, the reference index: which fields of the active
 * company name each credential. Settings › Secrets reads it beside `/secrets`
 * for the check beside each row, and Settings' Home widget for its "Not used"
 * count, each as one pair through the REST loader, so they read it one way.
 *
 * THREE-VALUED: the references, none, or the index refused. A refusal the
 * loader acts on is thrown to it instead: the pair's own abort, and a refusal
 * naming a wait, which it reads the pair again after ([useRest]); caught
 * here, it would be said as an index nobody could read, and never asked
 * again.
 */

import { engineWaitMs, isAbort, rest, RestError } from "~/protocol/index.ts";
import type { ConfigReference } from "~/protocol/index.ts";

/** What the index answered: the fields naming each credential, or the refusal that said why not. */
export type ReferenceIndex =
  { readonly references: readonly ConfigReference[] } | { readonly refused: unknown };

/** Read the reference index, for a pair read through the REST loader. */
export async function readReferenceIndex(signal: AbortSignal): Promise<ReferenceIndex> {
  try {
    const body = (await rest.get("/config/references", signal)) as {
      references?: ConfigReference[];
    } | null;
    return { references: body?.references ?? [] };
  } catch (err) {
    if (isAbort(err) || engineWaitMs(err) !== null) throw err;
    // A DEPLOYMENT WITH NO DOCUMENT YET has nothing pointing at anything:
    // the engine's `no_active_revision` 404 ALONE. One something in front of
    // it wrote says nothing of a document ([RestError.unanswered]), nor does
    // the engine's `no_route` for a node that does not serve the index.
    if (err instanceof RestError && !err.unanswered && err.code === "no_active_revision") {
      return { references: [] };
    }
    return { refused: err };
  }
}
