/**
 * What a node that takes no work is doing, how far it has got, and what it can still be
 * told: the engine's words for it (`GET /fleet`'s `away`) as a person reads them.
 */

import type { AWAY_REASONS, AWAY_STATES, AwayNode, NODE_OPS } from "~/contract/fleet.ts";

/** One of [NODE_OPS]. */
export type NodeOp = (typeof NODE_OPS)[number];

const DOING: Record<(typeof AWAY_REASONS)[number], string> = {
  restart: "restarting",
  drain: "draining",
  stop: "stopping",
};

/** Of the engine's states, the one a drain ends in. */
const DRAINED: (typeof AWAY_STATES)[number] = "drained";

/** Whether its drain has ended: it is up, and stays as it is until it is restarted. */
export function drainEnded(a: Pick<AwayNode, "reason" | "state">): boolean {
  return a.reason === "drain" && a.state === DRAINED;
}

/** What a node that takes no work is doing, in a word: a newer node's reason as it came. */
export function awayWord(a: Pick<AwayNode, "reason" | "state">): string {
  if (drainEnded(a)) return "drained";
  return (DOING as Record<string, string>)[a.reason] ?? a.reason;
}

/** Whether it moves on by itself soon, so how far it has got is worth asking often. */
export function underWay(a: AwayNode): boolean {
  return !a.overdue && !drainEnded(a);
}

/** How far it has got, in a sentence; "" for a state only a newer node is in. */
export function awaySentence(a: AwayNode): string {
  if (a.overdue) return "It should be back by now. Look at its machine and at its log.";
  switch (a.state as (typeof AWAY_STATES)[number]) {
    case "draining":
      return a.in_flight > 0
        ? `It finishes what it runs: ${a.in_flight.toLocaleString()} to go.`
        : "It finishes what it runs.";
    case "drained":
      return drainEnded(a)
        ? "It takes no work until it’s restarted."
        : "Its work is done, and it goes down now.";
    case "waiting":
      return `Its work is done, and it waits before it goes down: ${a.waits ?? ""}`;
    case "gone":
      return a.reason === "restart" ? "It’s down, and starts again." : "It’s down.";
    case "starting":
      return "It’s starting.";
  }
  return "";
}

/** Why a node can't be told `op` now, or "" where it can: what the engine would refuse. */
export function notNow(op: NodeOp, a: AwayNode | undefined): string {
  if (!a || a.overdue) return "";
  if (a.reason === "stop") return "What runs it is stopping it.";
  if (a.state === "gone" || a.state === "starting") return awaySentence(a);
  if (op !== "drain") return "";
  if (drainEnded(a)) return awaySentence(a);
  return a.reason === "restart" ? "It’s restarting." : "";
}
