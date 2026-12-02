/**
 * The frame's half of the Crewlet desktop app (`lib/desktop`): what the app
 * tells this dashboard while it runs inside it, heard for as long as the
 * frame is drawn. In a plain browser nothing here is heard.
 *
 * - `layout.changed`: the window's layout, sent on every resize. The rail
 *   folds when the app's browser opens beside the dashboard and is the
 *   reader's again when it closes (`sidebar/railShape.ts`).
 * - `ask.open`: the app's shortcut or menu asked for Ask Crewlet.
 * - `file.received`: a file a plan step downloaded, after the person said
 *   yes in the app, held for the plan's step whose page takes it
 *   (`desktopSteps.ts`, ADR-0186).
 * - `browser.changed`: the person's turn in the browser (`waiting`), which
 *   the step's run says (`lib/desktop/waiting.ts`).
 * - `browser.stopped`: the step's scope is over.
 */

import { receiveFile, stepStopped } from "./desktopSteps.ts";
import { onDesktop } from "~/lib/desktop/desktop.ts";
import { noteWaiting } from "~/lib/desktop/waiting.ts";

/**
 * What the frame does for the app. Handed in rather than imported, so this
 * module shares no chunk with the frame's own.
 */
export interface DesktopFrame {
  /** Open Ask Crewlet. */
  openAssistant: () => void;
  /** Fold the rail when the app's browser opens, and unfold it when it closes (`sidebar/railShape.ts`). */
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
  const { openAssistant, fold } = frame;
  const offs = [
    onDesktop("layout.changed", ({ browserOpen }) => fold(browserOpen)),
    onDesktop("ask.open", () => openAssistant()),
    onDesktop("browser.changed", ({ scopeId, waiting }) => noteWaiting(scopeId, waiting)),
    onDesktop("browser.stopped", ({ scopeId }) => stepStopped(scopeId)),
    onDesktop("file.received", (file) => void receiveFile(file)),
  ];
  return () => {
    for (const off of offs) off();
    fold(false);
  };
}
