/**
 * What a setup plan's Do it filled on a form while its one approval is asked:
 * kept by the drawer, not the card, because on a phone the card unmounts as
 * the panel steps aside. The fill stays only once the step's proposal is
 * applied; any other outcome (declined, expired, stale, failed, or no
 * proposal at all) puts the form's draft back and takes the ring off, so the
 * form's own Save can never write a value nobody approved.
 */

import type { AssistantNarrowFrame } from "~/protocol/assistantWire.ts";
import type { AssistantProposalCard } from "~/contract/assistant.ts";
import { clearSpotlight } from "../spotlight.ts";

/** The catalogue's tool a plan's form step is proposed with. */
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
}

let pending: Pending | null = null;
const listeners = new Set<() => void>();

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
  if (!applied) {
    was.undo?.();
    clearSpotlight(was.kind, was.field);
  }
  for (const l of listeners) l();
}

/** A step's proposal reached `state`. */
export function proposalMoved(proposal: AssistantProposalCard, state: string): void {
  if (pending === null || proposal.tool !== STEP_TOOL) return;
  pending.proposed = true;
  if (SETTLED.has(state)) settle(state === "applied");
}

/** A frame of a turn: a step's proposal moving, or the asking turn ending with none. */
export function planFrame(frame: AssistantNarrowFrame): void {
  if (pending === null) return;
  if (frame.kind === "card" && frame.card.card.type === "proposal" && frame.card.card.proposal) {
    proposalMoved(frame.card.card.proposal, frame.card.card.proposal.state);
    return;
  }
  if (
    (frame.kind === "done" || frame.kind === "error") &&
    frame.turn_id === pending.turn &&
    !pending.proposed
  ) {
    settle(false);
  }
}
