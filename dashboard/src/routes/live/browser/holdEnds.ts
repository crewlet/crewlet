/**
 * The holds of seats' browsers that a panel in this tab saw end, told to who
 * reads their turn once each hold's record is due there.
 *
 * WHY A TRACE HAS TO BE TOLD: the engine records a hold on its turn's trace
 * (`agent_turn_browser_held`) once the agent's box has reported it, at most
 * `BROWSER_HOLD_REPORT_WAIT_MS` past its end, and no phase of the turn lands
 * with it. An open trace asks for its turn again only as the turn moves, which
 * while a launch runs is at its collection, so one left open would say nothing
 * of the hold until the agent's job was over.
 *
 * THE TAB'S, BY TURN, since the panel that sees a hold end and the trace it is
 * recorded on need not be on one page: a person hands the browser back on the
 * run's page and opens its turn while the record is on its way. The wait runs
 * here, from the end, and whoever reads the turn as it passes is told.
 */

import { BROWSER_HOLD_REPORT_WAIT_MS } from "~/contract/browser.ts";

/**
 * How long past that wait a record takes to be in an answer: a read of the
 * run's record, the event's publication, up to a second's wait for companions
 * on a node without the data role (`internal/observe`'s custody flush) and a
 * data node's write of it, which two seconds cover on a healthy fleet. A
 * slower one shows as the turn next moves.
 */
const RECORDED_WITHIN_MS = 2_000;

/** A person's hold of a seat's browser: its launch, and its epoch there. */
export interface HoldKey {
  launchId: string;
  epoch: number;
}

/** The wait for each hold seen to end, and who is told of each turn's. */
const waits = new Map<string, ReturnType<typeof setTimeout>>();
const readers = new Set<{ turnId: string; tell: (hold: HoldKey) => void }>();

/**
 * Counts a hold of turnId's as ended now. Counted again, its wait starts over:
 * a seat that moves to another node shows its browser free until that node has
 * read the hold, so the end seen last is the one a record follows.
 */
export function holdSeenToEnd(turnId: string, hold: HoldKey): void {
  const key = JSON.stringify([turnId, hold.launchId, hold.epoch]);
  clearTimeout(waits.get(key));
  const due = () => {
    waits.delete(key);
    for (const reader of readers) if (reader.turnId === turnId) reader.tell(hold);
  };
  waits.set(key, setTimeout(due, BROWSER_HOLD_REPORT_WAIT_MS + RECORDED_WITHIN_MS));
}

/** Tells of each hold of turnId's whose record is due from now on, until what it returns is called. */
export function onHoldRecordDue(turnId: string, tell: (hold: HoldKey) => void): () => void {
  const reader = { turnId, tell };
  readers.add(reader);
  return () => void readers.delete(reader);
}
