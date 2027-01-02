/**
 * A server that joins the fleet with a code: what it is called, what it says of itself and how far
 * it is, the engine's words (`GET /fleet`'s `joins`) as a person reads them.
 */

import type { JOIN_STEPS, JoinMachine, NodeJoin } from "~/contract/fleet.ts";
import { ago } from "~/lib/ago.ts";
import { fmtAt, fmtBytes, plural } from "~/lib/format.ts";

type Step = (typeof JOIN_STEPS)[number];

type Stepped = Pick<NodeJoin, "step">;

const is =
  (...steps: Step[]) =>
  (join: Stepped): boolean =>
    steps.some((step) => step === join.step);

/** Whether no server has asked with its code yet. */
export const isUnused = is("open");

/** Whether it is for somebody to let it in, or not. */
export const waitsForSomebody = is("asked");

/** Whether it has its settings, and the company's keys in them. */
export const hasSettings = is("given");

/** Whether it was turned away, and is only still told so. */
export const isTurnedAway = is("refused");

/** Whether the next step is its machine's, which asks every few seconds. */
export const comesSoon = is("open", "approved");

/** How the systems are written that an engine runs on, by Go's names for them. */
const SYSTEMS: Record<string, string> = { linux: "Linux", darwin: "macOS", windows: "Windows" };

/** What a machine says it is, without what it couldn't tell: "Linux arm64, 8 cores, 32 GiB". */
export function machineWords({ system, arch, cores, memory, version }: JoinMachine): string {
  return [
    [SYSTEMS[system] ?? system, arch].filter(Boolean).join(" "),
    cores > 0 && plural(cores, "core"),
    memory > 0 && fmtBytes(memory),
    version && `Crewlet ${version}`,
  ]
    .filter(Boolean)
    .join(", ");
}

/** What it is called: as it was let in, else as it calls itself. */
export function joinName(join: NodeJoin): string {
  const own = join.machine?.name || "a server with no name";
  return waitsForSomebody(join) ? own : join.node || (isUnused(join) ? "A new server" : own);
}

/** How far it is, in a sentence or two; "" for a step only a newer node knows. */
export function joinSentence(join: NodeJoin, now: number): string {
  switch (join.step as Step) {
    case "open":
      return `No server has asked with its line yet, which works until ${fmtAt(join.until, now)}.`;
    case "asked":
      return `It asked to join ${ago(join.asked_at, now)}, from ${join.from}. Its own screen shows ${join.characters}.`;
    case "approved":
      return "It was let in, and gets its settings as soon as it asks again.";
    case "given":
      return "It has its settings, and is listed under Nodes once it runs.";
    case "refused":
      return "It was turned away.";
  }
  return "";
}
