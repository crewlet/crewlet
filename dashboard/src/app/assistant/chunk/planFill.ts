/**
 * What a setup plan's Do it filled on a form while its one approval is asked:
 * kept by the drawer, not the card, because on a phone the card unmounts as
 * the panel steps aside. The fill stays only once the step's proposal is
 * applied; any other outcome (declined, expired, stale, failed, or no
 * proposal at all) puts the form's draft back and takes the ring off, so the
 * form's own Save can never write a value nobody approved.
 *
 * A goal plan's change approved from its step is kept the same way, and once
 * it is applied the fields its preview's rows name are ringed on its screen.
 */

import type { AssistantNarrowFrame } from "~/protocol/assistantWire.ts";
import type { AssistantCardEvent, AssistantProposalCard } from "~/contract/assistant.ts";
import { fieldsNamed, sectionsNamed } from "../fields.ts";
import { clearSpotlight, spotlight } from "../spotlight.ts";

/** The catalogue's tool a setup plan's change step is proposed with. */
export const STEP_TOOL = "do_setup_step";

/** A proposal state past which nothing more happens to it. */
const SETTLED = new Set(["applied", "failed", "unknown", "declined", "expired", "stale"]);

interface Pending {
  kind: string;
  field: string;
  /** The turn the step was asked in, once its stream names it. */
  turn?: string;
  /** Whether that turn drew the step's proposal. */
  proposed: boolean;
  undo?: () => boolean;
  /** The step's own proposal, once a frame of the asking turn or a decision names it. */
  proposal?: string;
  /** Settles the fill once its proposal's expiry passes. */
  expiry?: ReturnType<typeof setTimeout>;
}

let pending: Pending | null = null;
const listeners = new Set<() => void>();

/** A goal plan's change approved from its step: its proposal, and the screen and fields to ring. */
let approved: { proposal: string; path: readonly string[]; names: string[] } | null = null;

/**
 * A goal plan step's change was approved with its screen at `path` open:
 * once it is applied, ring the fields its preview's changed rows name there.
 */
export function ringWhenApplied(proposal: AssistantProposalCard, path: readonly string[]): void {
  const names = proposal.changes.filter((c) => c.kind !== "fact").map((c) => c.label);
  approved = names.length > 0 ? { proposal: proposal.proposal_id, path, names } : null;
}

/**
 * What a change's labels ring: the fields `screen` draws under them, else the
 * sections that show the change.
 */
function ringed(screen: Element, names: readonly string[]): Element[] {
  const fields = fieldsNamed(screen, names);
  return fields.length > 0 ? fields : sectionsNamed(screen, names);
}

/** Forget a change waiting to be ringed: its plan stopped. */
export function stopRing(): void {
  approved = null;
}

/** Hear every fill settle, applied or put back. */
export function onFillSettled(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** A Do it began on `kind`'s `field`, replacing any fill still waiting. */
export function beginFill(kind: string, field: string): void {
  if (pending !== null) settle(false);
  pending = { kind, field, proposed: false };
}

/** The form took the fill; `undo` puts it back. */
export function filled(undo: () => boolean): void {
  if (pending !== null) pending.undo = undo;
}

/** The step was asked in `turn`. */
export function askedIn(turn: string): void {
  if (pending !== null && pending.turn === undefined) pending.turn = turn;
}

/** The waiting fill, if any: whose field it is. */
export function pendingFill(): { kind: string; field: string } | null {
  return pending === null ? null : { kind: pending.kind, field: pending.field };
}

function settle(applied: boolean): void {
  const was = pending;
  pending = null;
  if (was === null) return;
  if (was.expiry !== undefined) clearTimeout(was.expiry);
  if (!applied) {
    was.undo?.();
    clearSpotlight(was.kind, was.field);
  }
  for (const l of listeners) l();
}

/**
 * A step's proposal reached `state`: from a frame of turn `turn`, a decision
 * on its card (`turn` left out), or cards read again (`bound` only, never an
 * older proposal of the same field).
 */
export function proposalMoved(
  proposal: AssistantProposalCard,
  state: string,
  turn?: string,
  boundOnly = false,
): void {
  if (approved?.proposal === proposal.proposal_id && SETTLED.has(state)) {
    const { path, names } = approved;
    approved = null;
    if (state === "applied") {
      spotlight({
        names,
        path,
        find: ringed,
        label: "Changed by Ask Crewlet",
        tone: "success",
        pulse: false,
        focus: false,
      });
    }
  }
  if (pending === null || proposal.tool !== STEP_TOOL) return;
  if (pending.proposal === undefined) {
    const ours =
      !boundOnly &&
      (turn !== undefined
        ? turn === pending.turn
        : proposal.changes.some((c) => c.field === pending?.field));
    if (!ours) return;
    pending.proposal = proposal.proposal_id;
  } else if (pending.proposal !== proposal.proposal_id) {
    return;
  }
  pending.proposed = true;
  if (SETTLED.has(state)) {
    settle(state === "applied");
    return;
  }
  // AN EXPIRY THE ENGINE MAY SEND NO FRAME FOR (its reaper), so the drawer
  // keeps its own: a proposal still pending at its expiry was not applied.
  const left = Date.parse(proposal.expires_at) - Date.now();
  if (state === "proposed" && Number.isFinite(left) && pending.expiry === undefined) {
    pending.expiry = setTimeout(() => settle(false), Math.max(left, 0));
  }
}

/** Stop the waiting fill of `kind`'s plan: nothing it filled was approved. */
export function stopFill(kind: string): void {
  if (pending?.kind === kind) settle(false);
}

/** Cards read again (a transcript, a snapshot): a step's proposal at its state there. */
export function planCards(cards: readonly AssistantCardEvent[]): void {
  for (const c of cards) {
    if (c.card.type === "proposal" && c.card.proposal) {
      proposalMoved(c.card.proposal, c.card.proposal.state, undefined, true);
    }
  }
}

/** A frame of a turn: a step's proposal moving, or the asking turn ending with none. */
export function planFrame(frame: AssistantNarrowFrame): void {
  if (pending === null && approved === null) return;
  if (frame.kind === "card" && frame.card.card.type === "proposal" && frame.card.card.proposal) {
    proposalMoved(frame.card.card.proposal, frame.card.card.proposal.state, frame.turn_id);
    return;
  }
  if (frame.kind === "snapshot") {
    planCards(frame.snapshot.cards);
    return;
  }
  if (
    pending !== null &&
    (frame.kind === "done" || frame.kind === "error") &&
    frame.turn_id === pending.turn &&
    !pending.proposed
  ) {
    settle(false);
  }
}
