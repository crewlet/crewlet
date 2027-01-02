/**
 * An executor's status and its title, in the words every place that draws
 * one shares: its page and peek (`Executors.tsx`), Live now, and Live's Home
 * widgets.
 *
 * A MODULE OF ITS OWN, never exported from the executor page: Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so a
 * helper a widget took from `Executors.tsx` fetched that page, the browser
 * panel and the trace's waterfall on every visit to Home.
 */

import { Tag } from "@crewlethq/ui";
import { WITHHELD_WORDS } from "~/lib/access.ts";
import { firstBlockText } from "~/lib/markdownText.ts";
import type { ExecutorEnding, ExecutorRow, ExecutorStatus, RunHold } from "~/protocol/index.ts";

/**
 * THE ENGINE'S OWN SEVEN WORDS, and only those: `sandbox.Active`, in
 * `internal/sandbox/pending.go`, is the list. A word the engine cannot write
 * would match nothing, and the two states the executor page exists to show,
 * `awaiting_clarification` and `reseed`, must never fall through to the
 * neutral default and read as unremarkable.
 */
const STATUS_TONE: Record<ExecutorStatus, "success" | "warning" | "danger" | "info" | "neutral"> = {
  launching: "info",
  running: "info",
  resumed: "info",
  // A person is being waited on. `reseed` is the same fact one step worse:
  // the box was reaped past its pause TTL, so the work is gone and only the
  // question survives.
  awaiting_clarification: "warning",
  reseed: "warning",
  // A person's reply is recorded as the answer and the engine is launching
  // the executor again with it: nobody is waited on any more.
  answered: "info",
  // The turn is over and its harness still runs its own passes after it in
  // the box (ADR-2865): engine work, nobody waited on.
  finishing: "info",
};

/**
 * What to call one executor in a header, which always needs a word in the
 * slot — the page's, the peek's and Live now's alike, so they cannot drift. A
 * task the engine withheld from this reader says so: "no task was recorded"
 * about an executor whose task the reader may not read is a claim about it.
 *
 * The placeholder is deliberately NOT what the executor page publishes as the
 * executor's label: see its `usePageLabels` call in `Executors.tsx`.
 */
export function runTitle(run: ExecutorRow): string {
  const task = taskTitle(run.task_description);
  if (task) return task;
  return run.body_withheld ? `Task ${WITHHELD_WORDS.toLowerCase()}` : "No task was recorded";
}

/**
 * An executor's task in ONE LINE: the first thing its text says, in plain
 * words ([firstBlockText]). The task is the trigger that woke the seat, a line
 * naming the work and then the work's body in markdown, and every one-line
 * place that drew it whole (the Task column, In a box, a header, the
 * breadcrumb) ran the line, its headings' hashes, its bold marks and its list
 * together. The whole text is the turn's to show ("Woken by"), and the Task
 * column's hover says it in plain words.
 */
export function taskTitle(task: string | undefined): string {
  return task ? firstBlockText(task) : "";
}

/**
 * Whether a run is held open for work its agent left running: a running run
 * whose row carries a hold. ONLY WHILE RUNNING: a held agent asked at a check,
 * or woken by a note, can put a question to a person and park, and the hold
 * stays on its row through the park, which is what the run then waits on.
 */
export function heldOpen(run: Pick<ExecutorRow, "status" | "ending" | "hold">): boolean {
  return run.status === "running" && !run.ending && Boolean(run.hold);
}

/**
 * The engine's own status word, toned.
 *
 * Shared for the same reason `lib/runs.ts`' [useRuns] is: Live now and Home
 * draw these executors too, and a second spelling of one status is how one
 * screen comes to call a `reseed` unremarkable while another calls it a caution.
 */
export function RunStatus({
  status,
  ending,
  hold,
}: {
  status: ExecutorStatus;
  /**
   * The run's decided ending. REQUIRED, null where there is none, so no screen
   * draws an ended run as the status it was ended in by forgetting to say.
   */
  ending: ExecutorEnding | null | undefined;
  /**
   * What the run is held open for. REQUIRED for the same reason: a held run
   * drawn as plain `running` reads as its agent still at work ([heldOpen]).
   */
  hold: RunHold | null | undefined;
}) {
  if (status === "finishing" && !ending?.recording_end) {
    // ITS TURN IS OVER, its ending waiting on the harness's own passes after
    // it (ADR-2865): still at work in its box, so not drawn as ending.
    return (
      <Tag variant={STATUS_TONE.finishing} dot>
        finishing
      </Tag>
    );
  }
  if (ending) {
    // OVER, whatever status it was ended in: the engine's own word for it
    // (the row's `ending`), and nothing to act on.
    return (
      <Tag variant="neutral" dot>
        ending
      </Tag>
    );
  }
  if (heldOpen({ status, ending, hold })) {
    // WAITING ON ITS OWN WORK, never a person's: the tone a run at work has.
    return (
      <Tag variant="info" dot>
        held open
      </Tag>
    );
  }
  return (
    <Tag variant={STATUS_TONE[status] ?? "neutral"} dot>
      {status.replace(/_/g, " ")}
    </Tag>
  );
}
