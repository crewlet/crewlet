/**
 * The company's data kept on three servers in place of one: which server has it alone, which could
 * keep it too, and how far it is on its way (`GET /fleet`'s `growth`), as a person reads that.
 */

import type { FLEET_GROWTH_STEPS, FleetGrowth } from "~/contract/fleet.ts";
import { openSentence } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import type { FleetAnswer, FleetNode } from "~/protocol/index.ts";

type Step = (typeof FLEET_GROWTH_STEPS)[number];

/** How many servers join the one: of three, one can be away. */
export const GROWS_BY = 2;

type Stepped = Pick<FleetGrowth, "step">;

const is =
  (...steps: Step[]) =>
  (g: Stepped): boolean =>
    steps.some((step) => step === g.step);

/** Whether it is on its way. */
export const isGrowing = is("preparing", "moving");

/** Whether nothing came of it. */
export const hasFailed = is("failed");

const keepsData = (node: FleetNode) => node.roles.includes("data");

/**
 * The server that has the company's data alone, null where several do or it is on a broker of the
 * company's own, which keeps it on as many servers as that has.
 */
export function keptAloneBy(answer: FleetAnswer): FleetNode | null {
  const [one, ...others] = answer.nodes.filter(keepsData);
  return one && others.length === 0 && one.broker === "member" ? one : null;
}

/** The servers that could keep it too: those that only run agents, and aren't on their way out. */
export function couldKeepIt(answer: FleetAnswer): string[] {
  return answer.nodes
    .filter((n) => !keepsData(n) && n.broker === "leaf")
    .map((n) => n.id)
    .filter((id) => !answer.removals.some((r) => r.node === id && r.step !== "returning"));
}

/** The nodes of `g` but the one that had the data. */
export const othersOf = (g: Pick<FleetGrowth, "keeper" | "servers">): string[] =>
  g.servers.map((s) => s.node).filter((node) => node !== g.keeper);

/** How far it is, in a sentence or two; "" for a step only a newer node knows. */
export function growthSentence(g: FleetGrowth): string {
  const waits = g.waits ? ` ${openSentence(g.waits)}.` : "";
  switch (g.step as Step) {
    case "preparing":
      return `${andList(othersOf(g))} get ready first, and the company works on.${waits}`;
    case "moving":
      return `${g.keeper} goes down for the data to move, and the company stands still until all three have it.${waits}`;
    case "done":
      return `The company’s data is on ${andList(g.servers.map((s) => s.node))}.`;
    case "failed":
      return `The company’s data stayed on ${g.keeper} alone: ${g.why}.`;
  }
  return "";
}
