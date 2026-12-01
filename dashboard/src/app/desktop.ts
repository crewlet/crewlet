/**
 * The frame's half of the Crewlet desktop app (`lib/desktop`): what the app
 * tells this dashboard while it runs inside it, heard for as long as the
 * frame is drawn. In a plain browser nothing here is heard.
 *
 * - `layout.changed`: the app's browser opened or closed beside the
 *   dashboard. The rail folds while it is open, for a while only
 *   (`sidebar/railShape.ts`).
 * - `ask.open`: the app's shortcut or menu asked for Ask Crewlet.
 * - `file.received`: a file a plan step downloaded, after the person said
 *   yes in the app, which goes onto the step's setup form field
 *   (`desktopSteps.ts`, ADR-0185).
 * - `browser.stopped`: the step's scope is over.
 */

import { receiveFile, stepStopped } from "./desktopSteps.ts";
import { onDesktop } from "~/lib/desktop/desktop.ts";

/**
 * What the frame does for the app. Handed in rather than imported, so this
 * module shares no chunk with the frame's own.
 */
export interface DesktopFrame {
  /** Open Ask Crewlet. */
  openAssistant: () => void;
  /** Go to one of this dashboard's pages. */
  openPage: (path: string[], query: Record<string, string>) => void;
  /** Fold the rail while the app's browser is open (`sidebar/railShape.ts`). */
  fold: (browserOpen: boolean) => void;
}

/**
 * Hear the desktop app for `frame`. Returns the function that stops listening
 * and gives the reader's rail back.
 *
 * LOADED ONLY INSIDE THE APP (`Shell.tsx` imports this module once it sees
 * the bridge): most readers never run the app, and every one of them
 * downloads the frame.
 */
export function listenToDesktop(frame: DesktopFrame): () => void {
  const { openAssistant, openPage, fold } = frame;
  const offs = [
    onDesktop("layout.changed", ({ browserOpen }) => fold(browserOpen)),
    onDesktop("ask.open", () => openAssistant()),
    onDesktop("browser.stopped", ({ scopeId }) => stepStopped(scopeId)),
    onDesktop("file.received", (file) => void receiveFile(file, openPage)),
  ];
  return () => {
    for (const off of offs) off();
    fold(false);
  };
}
