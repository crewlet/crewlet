/**
 * A place that runs on a model, in words: a seat by its name and a job by the
 * words its category uses.
 *
 * NEVER A SEAT KEY OR A FIELD IN PROSE (design QA M8). The engine addresses a
 * place by a seat's handle and a job (`executor`, `llm_review`); a person
 * reads "Backend Engineer, coding". The handle is kept for the title a long
 * name's ellipsis reveals, and no config path is printed.
 */

import type { ModelJob } from "~/contract/models.ts";
import type { Seat } from "~/lib/seats.ts";

/**
 * Each job as a sentence names it, in the words its category's label uses
 * (`CATEGORY_WORDS`), so "Backend Engineer, reviewing" reads as part of the
 * category the page offers it under, whichever category that is.
 */
export const JOB_WORDS: Record<ModelJob, string> = {
  executor: "coding",
  review: "reviewing",
  intake: "deciding what to take on",
  assistant: "Ask Crewlet's chat",
  advisor: "the Advisor's findings",
  email_check: "the check of every email",
  email_second_check: "the second check of an email",
};

/** A seat's display name, or its handle where the chart does not hold it. */
export function seatName(seats: readonly Seat[], handle: string): string {
  return seats.find((s) => s.handle === handle)?.name || handle;
}
