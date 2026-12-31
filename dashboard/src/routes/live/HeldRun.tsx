/**
 * What a held run waits for: a run whose agent ended its turn with sub-agents
 * or shells still running, held open for them (the row's `hold`, ADR-0213).
 *
 * THE ENGINE'S CLOCK, NEVER THE BROWSER'S. `held_since` and `next_check_at`
 * are stamped by the coordination store's clock (ADR-0210), so they are shown
 * as the instants they are; nothing here reads one as overdue against the
 * browser's own time, which may be minutes off the engine's.
 *
 * THE ROWS ARE KEYED BY POSITION. A piece's id is the harness's own, empty
 * for a reader not shown the run's body, and two readers' lists can repeat
 * one, so it names nothing the list could be keyed by, and is never a label.
 * A name is the agent's own words, a command line or a sub-agent's
 * description, already bounded by the engine as a stopped shell's is: it is
 * drawn as text in code, never as markup or a link.
 */

import { InlineCode } from "@crewlethq/ui";
import { emailWords } from "~/app/assistant/fields.ts";
import { fmtDateTime } from "~/lib/format.ts";
import type { ExecutorRow, HeldWork, RunHold } from "~/protocol/index.ts";
import { heldOpen } from "./runStatus.tsx";

/** Each kind of held work in words. `unknown` is a newer runner's kind,
 *  waited for as the others are, so it reads as plainly as they do. */
const KIND_WORDS: Record<HeldWork["kind"], string> = {
  subagent: "Sub-agent",
  shell: "Shell command",
  unknown: "Other work",
};

/** A piece of held work's kind in words; a kind newer than this dashboard
 *  reads as `unknown` does. */
export function heldWorkKind(kind: string): string {
  return KIND_WORDS[kind as HeldWork["kind"]] ?? KIND_WORDS.unknown;
}

/** Whose choice the hold is, in plain words. */
export function heldByWords(by: RunHold["hold_by"]): string {
  return by === "agent"
    ? "Its agent chose to keep the run open for this work."
    : "Its agent has not said what becomes of this work, so the engine's default rules keep the run open.";
}

/** The run's hold, under what it is doing; nothing for a run that is not held
 *  open ([heldOpen]): a held run parked on a question waits on that, and its
 *  status says so, though its row still carries the hold. */
export function HeldRunSummary({ run }: { run: ExecutorRow }) {
  const hold = run.hold;
  if (!hold || !heldOpen(run)) return null;
  return (
    <section className="col gap-2">
      <div className="t-label">Held open for</div>
      {hold.held_for.map((work, i) => (
        // BY POSITION: see the module's doc.
        <span key={i} className="t-caption">
          {heldWorkKind(work.kind)}
          {work.name ? (
            <>
              {" "}
              <span {...emailWords(run.emails)}>
                <InlineCode>{work.name}</InlineCode>
              </span>
            </>
          ) : null}
        </span>
      ))}
      {hold.held_for_more > 0 && <span className="t-caption">+{hold.held_for_more} more</span>}
      <p className="t-body">
        {heldByWords(hold.hold_by)} Held since {fmtDateTime(hold.held_since)}; its agent is next
        asked at {fmtDateTime(hold.next_check_at)}.
      </p>
    </section>
  );
}
