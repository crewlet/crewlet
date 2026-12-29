/**
 * A node that somebody removed from the fleet, or has back: what it is, how far that has come
 * and what it comes to, the engine's words (`GET /fleet`'s `removals`, `POST
 * /fleet/remove/{node}`) as a person reads them.
 */

import type { NodeRemoval, NodeRemovalSaid, REMOVAL_STEPS } from "~/contract/fleet.ts";
import { fmtBytes, plural } from "~/lib/format.ts";

type Step = (typeof REMOVAL_STEPS)[number];

/** Of the engine's steps, the one that a removal ends in. */
const OUT: Step = "out";
/** The one of a node that somebody has back. */
const RETURNS: Step = "returning";
/** And the one of a node that is told to go down. */
const STOPS: Step = "stopping";

type Stepped = Pick<NodeRemoval, "step">;

/** The removal of `node` on record: under way, over, or taken back and not over yet. */
export function removalOf(
  answer: { removals: readonly NodeRemoval[] },
  node: string,
): NodeRemoval | undefined {
  return answer.removals.find((r) => r.node === node);
}

/** Whether the node is out of the fleet. */
export const isRemoved = (r: Stepped): boolean => r.step === OUT;

/** Whether somebody has it back, so that it may run, and be removed once more. */
export const comesBack = (r: Stepped): boolean => r.step === RETURNS;

/** Whether its removal is still to be finished. */
export const isGoing = (r: Stepped): boolean => !isRemoved(r) && !comesBack(r);

/** Whether that goes on by itself now: it waits neither for somebody nor for another one's. */
export const goesOn = (r: Pick<NodeRemoval, "step" | "waits" | "behind">): boolean =>
  isGoing(r) && !r.waits && !r.behind;

/** Whether nobody can start it: it went, or is told to go now. */
export const staysDown = (r: Pick<NodeRemoval, "step" | "stays_out"> | undefined): boolean =>
  r !== undefined && (r.stays_out || r.step === STOPS);

/** What became of the node, in a word. */
export function removalWord(r: Stepped): string {
  if (comesBack(r)) return "coming back";
  return isRemoved(r) ? "removed" : "being removed";
}

const copies = (n: number) => `${plural(n, "copy", "copies")} of what it keeps`;

/** How far it has come; "" for a step only a newer node knows. */
function howFar(r: NodeRemoval): string {
  switch (r.step as Step) {
    case "moving":
      return r.copies > 0
        ? `Other nodes are given ${copies(r.copies)} first.`
        : "It goes down next.";
    case "stopping":
      return r.now ? "It ends its work and goes down." : "It finishes its work and goes down.";
    case "leaving":
      return "It went down, and the others are told to count on it no more.";
    case "out":
      return "It’s down, and nobody can start it until somebody has it back.";
    case "returning":
      return "It may run again, and counts again once it has caught up with the others.";
  }
  return "";
}

/** That in sentences, with what it waits for. Nothing is done about one that another comes before. */
export function removalSentence(r: NodeRemoval): string {
  if (r.behind) return `The removal of ${r.behind} comes first.`;
  return [howFar(r), r.waits && `It waits: ${r.waits}.`].filter(Boolean).join(" ");
}

/** What removing a node comes to, by the engine's check of it; `now` is not to wait for its work. */
export function comesTo({ removal, runs, bytes }: NodeRemovalSaid, now: boolean): string {
  const stays = "nobody can start it until somebody has it back.";
  if (!runs) return `It’s down already, and ${stays}`;
  const goes = `${now ? "ends the work it runs" : "finishes its work"} and goes down, and ${stays}`;
  if (removal.copies === 0) return `It ${goes}`;
  return `Other nodes are given ${copies(removal.copies)} first, ${fmtBytes(bytes)} in all. Then it ${goes}`;
}
