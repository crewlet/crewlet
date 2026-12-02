/**
 * What the desktop app hands the frame about a plan step this tab started in
 * its browser (`app/desktop.ts`, ADR-0186): a file the step downloaded, after
 * the person said yes in the app, is held for the plan's step whose page takes
 * it, and only its name is kept for the step's report; a file for a step this
 * tab did not start is not taken. The person's turn there (`waiting`) is kept
 * for the step's run to say.
 */

import { MAX_HANDOFF_BYTES, type EventPayloads } from "~/lib/desktop/bridge.ts";
import { hasDesktop, invokeDesktop } from "~/lib/desktop/desktop.ts";
import { fileText, handFile, letGo, waitingFile } from "~/lib/desktop/handoff.ts";
import { noteFile, releaseScope, scopeOf } from "~/lib/desktop/scopes.ts";
import { noteWaiting } from "~/lib/desktop/waiting.ts";

/**
 * Hold a file the app sent for its step's upload page, which the plan's step
 * opens with it in place, and ask the app to keep its own copy meanwhile
 * (`file.hold`). Once that page's own save succeeds the app is told
 * (`file.taken`) and drops its copy. One this tab cannot place (a step it did
 * not start or that takes no file, too large, not text, or an app that cannot
 * hold it past its own wait) is left with the app, and a step of this tab
 * reports it went to Downloads, as it does a held file let go unsaved.
 * Answers whether it was held.
 */
export function receiveFile(file: EventPayloads["file.received"]): boolean {
  const scope = scopeOf(file.scopeId);
  const text = scope?.upload && file.size <= MAX_HANDOFF_BYTES ? fileText(file.data) : null;
  if (!scope?.upload || text === null || !hasDesktop("file.hold")) {
    if (scope) noteFile(file.scopeId, "downloaded", file.name);
    return false;
  }
  const { field, plan, step } = scope.upload;
  // READY BEFORE HELD: a form already open fills it at once, which names it attached.
  noteFile(file.scopeId, "ready", file.name);
  handFile({
    kind: scope.kind,
    field,
    name: file.name,
    text,
    conversation: scope.conversation,
    plan,
    step,
    filled: () => noteFile(file.scopeId, "attached", file.name),
    saved: () => void invokeDesktop("file.taken", { fileId: file.fileId }).catch(() => {}),
    dropped: () => noteFile(file.scopeId, "downloaded", file.name),
  });
  const held = waitingFile(scope.kind, field, plan, step);
  // A HOLD THE APP REFUSES (`stale`: it saved its copy to Downloads already) lets go.
  invokeDesktop("file.hold", { fileId: file.fileId }).catch(() => {
    if (held) letGo(held);
  });
  return true;
}

/** The person stopped the step or closed the browser: its scope is over. */
export function stepStopped(scopeId: string): void {
  noteWaiting(scopeId, null);
  releaseScope(scopeId);
}
