/**
 * A seat's browser's state as the engine answers it (`executor_browser`): the
 * one read a page holds of it, which the box card's Browser row and the panel
 * that watches the browser share (`watch.ts`).
 */

import { RUNS_POLL_MS } from "~/lib/runs.ts";
import { useQuery } from "~/lib/useQuery.ts";

/**
 * The state of launchId, a job of turnId's run, while enabled.
 *
 * ON THE BOARD'S POLL WHILE THE JOB STARTS OR RUNS (`running`), and once
 * otherwise: the outcome moves with the run, which the board reads on that
 * same cadence, and a node asks a launch's holder at most once each 10 s
 * whatever its readers do. The caller turns it off while a stream of the job
 * is open, whose views carry the same answer (`watch.ts` says why).
 */
export function useBrowserStatus(
  turnId: string,
  launchId: string,
  opts: { enabled: boolean; running: boolean },
) {
  return useQuery(
    "executor_browser",
    { turn_id: turnId, launch_id: launchId },
    { enabled: opts.enabled, pollMs: opts.running ? RUNS_POLL_MS : undefined },
  );
}
