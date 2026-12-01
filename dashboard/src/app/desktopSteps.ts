/**
 * What the desktop app hands the frame about a plan step this tab started in
 * its browser (`app/desktop.ts`, ADR-0186): a file the step downloaded, after
 * the person said yes in the app, is held for the plan's step whose page takes
 * it, and only its name is kept for the step's report; a file for a step this
 * tab did not start is not taken.
 */

import { MAX_HANDOFF_BYTES, type EventPayloads } from "~/lib/desktop/bridge.ts";
import { invokeDesktop } from "~/lib/desktop/desktop.ts";
import { fileText, handFile } from "~/lib/desktop/handoff.ts";
import { noteFile, releaseScope, scopeOf } from "~/lib/desktop/scopes.ts";

/**
 * Hold a file the app sent for its step's upload page, which the plan's next
 * step opens with it in place. Once that page's own save succeeds the app is
 * told (`file.taken`) and drops its copy; a `stale` answer says it saved the
 * copy to Downloads already, and changes nothing here. One this tab cannot
 * place (a step it did not start or that takes no file, too large, not text)
 * is left with the app, and a step of this tab reports it went to Downloads.
 * Answers whether it was held.
 */
export function receiveFile(file: EventPayloads["file.received"]): boolean {
  const scope = scopeOf(file.scopeId);
  const text = scope?.upload && file.size <= MAX_HANDOFF_BYTES ? fileText(file.data) : null;
  if (!scope?.upload || text === null) {
    if (scope) noteFile(file.scopeId, "downloaded", file.name);
    return false;
  }
  handFile({
    kind: scope.kind,
    field: scope.upload.field,
    name: file.name,
    text,
    filled: () => noteFile(file.scopeId, "attached", file.name),
    saved: () => void invokeDesktop("file.taken", { fileId: file.fileId }).catch(() => {}),
  });
  noteFile(file.scopeId, "ready", file.name);
  return true;
}

/** The person stopped the step or closed the browser: its scope is over. */
export function stepStopped(scopeId: string): void {
  releaseScope(scopeId);
}
