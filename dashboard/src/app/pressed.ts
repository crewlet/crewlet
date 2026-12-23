/**
 * A pressed notification, opened in the tab that already holds the dashboard:
 * the worker (`app/sw.js`) brings the tab forward and says which page.
 *
 * MOVED AS A LINK MOVES IT, through the browser's own hash change, so a page
 * holding unsaved work asks first, and only ever to a page of this dashboard
 * (`safeNext`).
 */

import { safeNext } from "~/lib/session.ts";

export function openWhatIsPressed(
  worker: Pick<ServiceWorkerContainer, "addEventListener"> | undefined = navigator.serviceWorker,
): void {
  // ABSENT outside https, where no notification was ever turned on.
  worker?.addEventListener("message", ({ data }: MessageEvent<{ open?: string } | null>) => {
    if (data?.open) location.hash = safeNext(data.open);
  });
}
