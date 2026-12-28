/**
 * What a node that takes no work is doing, how far it has got, and what it can still be
 * told: the engine's words for it (`GET /fleet`'s `away`) as a person reads them.
 */

import type {
  AWAY_REASONS,
  AWAY_STATES,
  AwayFailure,
  AwayNode,
  NODE_OPS,
} from "~/contract/fleet.ts";
import { fmtTime } from "~/lib/format.ts";

/** One of [NODE_OPS]. */
export type NodeOp = (typeof NODE_OPS)[number];

/** What a node that works can be told. A start is for one whose engine is down ([startsNow]). */
export type WorkingNodeOp = Exclude<NodeOp, "start">;

const DOING: Record<(typeof AWAY_REASONS)[number], string> = {
  restart: "restarting",
  drain: "draining",
  stop: "stopping",
  start: "starting",
};

/** Of the engine's states, the one a drain ends in. */
const DRAINED: (typeof AWAY_STATES)[number] = "drained";

/** Whether its drain has ended: it is up, and stays as it is until it is restarted. */
export function drainEnded(a: Pick<AwayNode, "reason" | "state">): boolean {
  return a.reason === "drain" && a.state === DRAINED;
}

/** Of the engine's states, the one in which the last failure says nothing of the start it is in. */
const STARTING: (typeof AWAY_STATES)[number] = "starting";

/** What a node is known to do, which a row of the retention report says of it too. */
export type NodeDoing = Pick<AwayNode, "reason" | "state"> & { failed?: object };

/** What keeps its engine from running, as far as anybody knows. */
export function engineFailure<F extends object>(a: { state: string; failed?: F }): F | undefined {
  return a.state === STARTING ? undefined : a.failed;
}

/** The one in which its engine runs again, and does what it is told as one at work would. */
const JOINING: (typeof AWAY_STATES)[number] = "joining";

/** And the two in which something answers for the node until its next engine is started. */
const FAILED: (typeof AWAY_STATES)[number] = "failed";
const STOPPED: (typeof AWAY_STATES)[number] = "stopped";

/** Whether somebody stopped it: it is down, and stays so until somebody starts it. */
export function isStopped(a: Pick<AwayNode, "state">): boolean {
  return a.state === STOPPED;
}

/** Whether something answers for a node whose engine is down, and does what it is told. */
export function startsNow(a: Pick<AwayNode, "state" | "overdue">): boolean {
  return (a.state === FAILED || isStopped(a)) && !a.overdue;
}

/** What a node that takes no work is doing, in a word: a newer node's reason as it came. */
export function awayWord(a: NodeDoing): string {
  if (a.state === STARTING) return DOING.start;
  if (a.state === JOINING) return JOINING;
  if (isStopped(a)) return STOPPED;
  if (engineFailure(a)) return "engine failed";
  if (drainEnded(a)) return "drained";
  return (DOING as Record<string, string>)[a.reason] ?? a.reason;
}

/** Whether it moves on by itself soon, so how far it has got is worth asking often. */
export function underWay(a: AwayNode): boolean {
  return !a.overdue && !drainEnded(a) && !isStopped(a) && !engineFailure(a);
}

/** An engine that can't run, and when it is started again. */
function failedWords(f: AwayFailure): string {
  const times = f.tries === 1 ? "once" : `${f.tries.toLocaleString()} times`;
  const again = f.next_try
    ? `is started again at ${fmtTime(f.next_try)}`
    : "what runs the node starts it again";
  return `Its engine can’t run. It has failed ${times}, and ${again}.`;
}

/** How far it has got, in a sentence; "" for a state only a newer node is in. */
export function awaySentence(a: AwayNode): string {
  if (isStopped(a)) {
    return a.overdue
      ? "It’s down, and nothing there answers any longer. Start its service, or its machine."
      : "It’s down until somebody starts it.";
  }
  if (a.overdue) return "It should be back by now. Look at its machine and at its log.";
  const failed = engineFailure(a);
  if (failed) return failedWords(failed);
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
      return `Its turns are over, and it waits before it goes down: ${a.waits ?? ""}`;
    case "gone":
      return a.reason === "restart" ? "It’s down, and starts again." : "It’s down.";
    case "starting":
      return "It’s starting.";
    case "joining":
      return "It’s back, and takes work again shortly.";
    case "failed":
      return "Its engine can’t run.";
  }
  return "";
}

/** What its next start can cost, as a sentence, and "" where nothing is known to. */
export function awayWarning(a: Pick<AwayNode, "warning">): string {
  return a.warning ? `${a.warning.charAt(0).toUpperCase()}${a.warning.slice(1)}.` : "";
}

/** Why a node can't be told `op` now, or "" where it can: what the engine would refuse. */
export function notNow(op: WorkingNodeOp, a: AwayNode | undefined): string {
  if (!a || a.overdue || a.state === JOINING) return "";
  if (a.reason === "stop" && !a.by) return "What runs it is stopping it.";
  if (op !== "drain" && startsNow(a)) return "";
  if (["gone", "starting", "failed", "stopped"].includes(a.state)) return awaySentence(a);
  if (op !== "drain") return "";
  if (drainEnded(a)) return awaySentence(a);
  return a.reason === "drain" ? "" : `It’s ${awayWord(a)}.`;
}
