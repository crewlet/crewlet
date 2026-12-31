/**
 * What the Integrations home says, built here and nowhere else so every case
 * it can say is a row of one table test.
 *
 * # A description, not a status
 *
 * The heading's sentence says what the page is for and never changes. It was
 * a count of the third-party apps, which read "No apps connected yet." over a
 * page whose cards showed Worklet and Doclet in use: a count of one kind of
 * thing, in the place a reader takes for the whole page.
 *
 * # One count, of everything in use
 *
 * The count stands beside the In use heading and counts what is under it:
 * every Crewlet service in use, email among them, and every connected app. What
 * is wrong with an app is said under Needs a look, never folded into this number.
 */

import { ago } from "~/lib/ago.ts";
import { plural } from "~/lib/format.ts";
import { andList } from "~/lib/words.ts";
import type { Tone } from "@crewlethq/ui";
import { takesEvents } from "./catalogue.tsx";
import type { Model, Tool } from "./model.ts";

/** The hint an Admin reads under the cards while no app is connected. */
export const CONNECT_HINT = "Apps you add and connect will show here too.";

/** One item in use, as the home counts it. */
export type InUse = "service" | "app";

export interface HomeFacts {
  /** How many items are in use: the count beside the heading, and the cards under it. */
  inUse: number;
  /** The line under the cards, or null where none is said. */
  hint: string | null;
  /** True when nothing is in use, and the home says so instead of drawing cards. */
  empty: boolean;
}

/**
 * The home's facts over what is in use. `admin` is whether the reader may
 * connect an app: a reader without Admin is told who does by their own note,
 * so they are offered no hint to do it themselves.
 */
export function homeFacts(items: readonly InUse[], admin: boolean): HomeFacts {
  const inUse = items.length;
  const anyApp = items.some((i) => i !== "service");
  return {
    inUse,
    hint: admin && inUse > 0 && !anyApp ? CONNECT_HINT : null,
    empty: inUse === 0,
  };
}

/** The agents of an app that are on: one that is off is the company's choice, and waits for nothing. */
const onAt = (tool: Tool) => tool.seats.filter((s) => s.seat?.enrolled);

/** Whether the app gives each agent an account and none has one: connected, and used by nobody. */
const unused = (tool: Tool) =>
  tool.bucket === "unused" ||
  (tool.bucket === "ready" && tool.seats.length > 0 && onAt(tool).length === 0);

/**
 * An app's agents in a card's words, or nothing for an app that gives them no account.
 * NOR FOR ONE OUT OF REACH, TRIED AGAIN OR LEAVING: what each agent has there was read before, and
 * none of them is ready to work there now. One that is unused says so as its state.
 */
export function agentsFigure(tool: Tool): string {
  const silent = ["away", "retrying", "leaving", "unused"].includes(tool.bucket);
  if (silent || tool.seats.length === 0) return "";
  const on = onAt(tool);
  if (on.length === 0) return "No agent on it";
  const ready = on.filter((s) => s.status === "ready").length;
  return `${ready} of ${plural(on.length, "agent")} ready`;
}

/** The newest instant one app's rows carry for its deliveries. */
function lastDelivery(tool: Tool, rows: Model["rows"]): string | null {
  let best: string | null = null;
  for (const s of tool.entry.surfaces) {
    const at = rows.get(s.key)?.last_at;
    if (typeof at === "string" && at !== "" && (best === null || at > best)) best = at;
  }
  return best;
}

/**
 * The figure an app's card is read by: its agents, or its newest delivery where it gives them no
 * account. ONE THAT SENDS NOTHING HAS NONE: that nothing was delivered yet would promise that
 * something will be.
 */
export function cardFigure(
  tool: Tool,
  { rows, trafficKnown }: Pick<Model, "rows" | "trafficKnown">,
  now: number,
): string {
  if (tool.seats.length > 0) return agentsFigure(tool);
  if (!trafficKnown || !tool.entry.surfaces.some((s) => takesEvents(rows.get(s.key)))) return "";
  const last = lastDelivery(tool, rows);
  return last ? `Last delivery ${ago(last, now)}` : "Nothing delivered yet";
}

/** One line of how the connected apps stand. */
export interface Standing {
  tone: Tone;
  words: string;
}

/**
 * How the connected apps stand once nothing is left for a person to fix. THAT ALL
 * OF THEM WORK IS SAID OF ALL OF THEM: not over one being set up, taken away or out of
 * reach, nor over one that no agent is on, which is connected and does nothing yet.
 */
export function standing(tools: readonly Tool[]): Standing[] {
  const connected = tools.filter((t) => t.configured);
  if (connected.length === 0) return [];
  const names = (of: readonly Tool[]) => andList(of.map((t) => t.entry.name));
  const attention = connected.filter((t) => t.bucket === "attention");
  const working = connected.filter((t) => t.bucket === "working");
  const leaving = connected.filter((t) => t.bucket === "leaving");
  const away = connected.filter((t) => t.bucket === "away");
  const retrying = connected.filter((t) => t.bucket === "retrying");
  const idle = connected.filter(unused);
  const lines: Standing[] = [];
  if (attention.length > 0)
    lines.push({
      tone: "warning",
      words: `${names(attention)} ${attention.length === 1 ? "needs" : "need"} attention.`,
    });
  if (leaving.length > 0)
    lines.push({ tone: "info", words: `Crewlet is disconnecting ${names(leaving)}.` });
  if (away.length > 0)
    lines.push({
      tone: "info",
      words: `Crewlet can't reach ${names(away)} right now and tries again by itself.`,
    });
  if (retrying.length > 0)
    lines.push({
      tone: "info",
      words: `Something went wrong with ${names(retrying)}, and Crewlet tries again by itself.`,
    });
  if (working.length > 0)
    lines.push({ tone: "info", words: `Crewlet is still setting up ${names(working)}.` });
  if (idle.length > 0)
    lines.push({
      tone: "neutral",
      words: `No agent is on ${names(idle)} yet. Turn one on under Agents on its page.`,
    });
  return lines.length > 0
    ? lines
    : [
        {
          tone: "success",
          words: "All good. Every connected app is working, and nothing is waiting on you.",
        },
      ];
}
