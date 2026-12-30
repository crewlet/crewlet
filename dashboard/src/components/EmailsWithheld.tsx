/**
 * WHY AN ANSWER LEAVES OUT THE WORDS OF A TURN, in the engine's own sentence
 * (`emails_withheld`): the turn held emails of its agent, and this reader may
 * not read those, or nobody can tell right now. Said once where the answer is
 * drawn, so a turn without a prompt or a report is never taken for one that
 * was told nothing. A screen only administrators open has none: they read
 * every agent's emails.
 */

import { Callout } from "@crewlethq/ui";

export function EmailsWithheld({
  said,
}: {
  /** `emails_withheld` of every answer the screen drew from. */
  said: readonly (string | undefined)[];
}) {
  const why = said.find(Boolean);
  return why ? <Callout variant="neutral">{why}</Callout> : null;
}
