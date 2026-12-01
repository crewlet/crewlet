/**
 * What the desktop app hands the frame about a plan step this tab started in
 * its browser (`app/desktop.ts`, ADR-0186): a file the step downloaded, after
 * the person said yes in the app, goes onto the setup form's field the step
 * names, as a person choosing it would, and only its name is kept for the
 * step's report; a file for a step this tab did not start is not taken.
 */

import { spotlight } from "./assistant/spotlight.ts";
import { MAX_HANDOFF_BYTES, type EventPayloads } from "~/lib/desktop/bridge.ts";
import { invokeDesktop } from "~/lib/desktop/desktop.ts";
import { fileText, handFile } from "~/lib/desktop/handoff.ts";
import { noteFile, releaseScope, scopeOf } from "~/lib/desktop/scopes.ts";

/**
 * Hand a file the app sent to its step's field. Once the form takes it, the
 * app is told (`file.taken`) and drops its own copy, and the file's name is
 * kept for the step's report. One this tab cannot place (a step it did not
 * start or that takes no file, too large, not text), or one the form has not
 * taken within the app's `FILE_TAKE_MS`, is left with the app, which saves it
 * to the person's Downloads, and a step of this tab reports that by the
 * file's name. Answers whether it was handed on.
 */
export function receiveFile(
  file: EventPayloads["file.received"],
  open: (path: string[], query: Record<string, string>) => void,
): boolean {
  const scope = scopeOf(file.scopeId);
  const text = scope?.upload && file.size <= MAX_HANDOFF_BYTES ? fileText(file.data) : null;
  if (!scope?.upload || text === null) {
    if (scope) noteFile(file.scopeId, "downloaded", file.name);
    return false;
  }
  const { field, path, query } = scope.upload;
  handFile({
    kind: scope.kind,
    field,
    name: file.name,
    text,
    taken: () => {
      noteFile(file.scopeId, "attached", file.name);
      void invokeDesktop("file.taken", { fileId: file.fileId }).catch(() => {});
    },
    missed: () => noteFile(file.scopeId, "downloaded", file.name),
  });
  open(path, query);
  spotlight({
    kind: scope.kind,
    field,
    label: "Downloaded in your browser: check it, then save",
    tone: "accent",
    pulse: true,
    focus: true,
  });
  return true;
}

/** The person stopped the step or closed the browser: its scope is over. */
export function stepStopped(scopeId: string): void {
  releaseScope(scopeId);
}
