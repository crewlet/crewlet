import type { AWAY_REASONS, AWAY_STATES, AwayNode } from "~/contract/fleet.ts";

const DOING: Record<(typeof AWAY_REASONS)[number], string> = {
  restart: "restarting",
  drain: "draining",
  stop: "stopping",
};

/** Of the engine's states, the one a drain ends in. */
const DRAINED: (typeof AWAY_STATES)[number] = "drained";

/** What a node that takes no work is doing, in a word: a newer node's reason as it came. */
export function awayWord(a: Pick<AwayNode, "reason" | "state">): string {
  if (a.reason === "drain" && a.state === DRAINED) return "drained";
  return (DOING as Record<string, string>)[a.reason] ?? a.reason;
}
