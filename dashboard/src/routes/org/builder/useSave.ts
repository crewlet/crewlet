/**
 * Saving the draft, and settling a save whose answer never arrived.
 *
 * ONE REQUEST, THE ONE THE CHECK VALIDATED. A save is `model/transport.ts`'s
 * save request of the draft as it stands: in edit mode a JSON merge patch of
 * what changed, conditional on the base revision with `If-Match`; in create
 * mode the whole document with `If-None-Match: *`. The audit summary rides in
 * the body, signed with a write id.
 *
 * THE WRITE ID BELONGS TO THE DRAFT, NOT TO THE CLICK. It is minted when the
 * review opens (an event handler) and kept for as long as the draft does not
 * change. So a second press after an answer that never arrived sends the
 * SAME id, and settling (`writes.settleUnknownWrite`) recognizes the first
 * attempt if it landed. A fresh id per press would let a landed first
 * attempt read as somebody else's save, and the conflict that follows would
 * replay every operation onto the operator's own revision. While an outcome
 * is unknown the Builder records nothing, for the same reason.
 *
 * A WRITE IN FLIGHT IS NEVER ABORTED. Leaving the builder mid-save unmounts the
 * Builder, but aborting the request would only turn a write that may land
 * into one nobody hears about. The answer is still handled, and a save that
 * landed after the Builder went away is still recorded and clears the kept
 * draft, so a later visit does not offer to replay it.
 *
 * AND ONE WHOSE ANSWER IS LOST IS SETTLED LATER. Before a save is sent the
 * Builder marks the kept log with its write id (`onSending`), and the mark is
 * cleared only once the save is known not to have landed (`onNotLanded`). A
 * save whose outcome is still unknown when the builder is left, or the tab
 * reloaded, leaves the mark behind, and the next visit hands that attempt to
 * [Save.resume], which settles it exactly as a lost answer is settled here.
 * A save this page still has OUT is waited for first (see [outstanding]).
 * No press of that visit asked for its settling, so its reads wait out a wait
 * the engine names, as a screen's own read does ([throughWaits]), for as long
 * as the Builder stays and no press settles it first.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type MutableRefObject } from "react";
import type { Derived } from "~/protocol/index.ts";
import { managedSentence } from "~/protocol/configAnswer.ts";
import { toDocument, type IndexedDocument } from "./model/document.ts";
import type { KeySource } from "./model/keys.ts";
import type { BuilderState } from "./model/reducer.ts";
import type { CheckOutcome, ConflictReason, SettledCheck } from "./model/scheduler.ts";
import {
  saveRequest,
  type BuilderMode,
  type Clock,
  type ConfigTransport,
} from "./model/transport.ts";
import { throughWaits } from "./runtime.ts";
import { configGuardedReason } from "~/lib/useWriteAccess.ts";
import {
  classifySave,
  newWriteId,
  settleUnknownWrite,
  signedSummary,
  type SaveAttempt,
} from "./model/writes.ts";

export type SavePhase =
  | { readonly kind: "idle" }
  | { readonly kind: "saving" }
  | { readonly kind: "settling" }
  /** Whether the save landed could not be established. */
  | { readonly kind: "unknown"; readonly detail: string }
  /** The engine refused the save; the Builder has been told why. */
  | { readonly kind: "refused"; readonly message: string }
  /** The save did not land and nothing else did either: it can simply be sent again. */
  | { readonly kind: "retry"; readonly message: string };

export interface Landed {
  /** The revision it stored; `null` for a lead's save found by settling, which reads no revision. */
  readonly revisionId: string | null;
  /** What the draft's next write is conditioned on ([SaveOutcome]'s `base`). */
  readonly base: string;
  /** The revision the save was built on: the landed revision's parent. `null` in create mode. */
  readonly parentRevisionId: string | null;
  /** From the write's answer; `null` for a write found by settling. */
  readonly epoch: number | null;
  readonly derived: Derived | null;
  readonly mode: BuilderMode;
  /** The revision active now: the write, or a later one built on it; `null` with `revisionId`. */
  readonly activeRevisionId: string | null;
  /** Whether it was found by settling a save a previous visit sent and never heard back from. */
  readonly resumed: boolean;
}

export interface SaveEvents {
  /** A save is about to be sent: its write id is marked on the kept log first. */
  onSending(attempt: SaveAttempt): void;
  /** The attempt is known not to have landed: nothing a lost answer could replay. */
  onNotLanded(attempt: SaveAttempt): void;
  onLanded(landed: Landed): void;
  onConflict(conflict: { reason: ConflictReason; currentRevisionId: string | null }): void;
  /** A refusal about the document or the request, for the Builder to place and re-check. */
  onRefused(settled: SettledCheck): void;
}

export interface Save {
  readonly phase: SavePhase;
  /** The write id the review shows, once one is prepared. */
  readonly writeId: string | null;
  /** True while the last attempt's outcome is not known. */
  readonly unsettled: boolean;
  /** Prepares the write id for the draft as it stands. Call it where the review opens. */
  prepare(): string;
  save(summary: string): Promise<void>;
  /** Asks the engine again whether an unanswered save landed. */
  checkAgain(): Promise<void>;
  /**
   * Takes over a save a previous visit sent and never heard back from, found
   * marked on the kept log, and settles it. Once it is known not to have
   * landed the kept log is the operator's to decide again (`onNotLanded`),
   * rather than a draft to save again or update: this visit never had it on
   * screen.
   */
  resume(attempt: SaveAttempt): void;
  /** Forgets a finished outcome's message. */
  acknowledge(): void;
}

/**
 * The saves this page has sent and not yet finished handling, by write id.
 *
 * MODULE STATE, because a save outlives the Builder that sent it: leaving the
 * builder never aborts a write, and coming back while the write is still out
 * mounts a new Builder that finds the kept log marked with its id. Settled
 * from the revision history at that moment, the write may simply not be
 * stored YET: it reads as not landed, the log is given back, and it is saved
 * or updated a second time once the first attempt lands. So the page waits
 * for its own save to be answered and handled, and only then settles it.
 */
const outstanding = new Map<string, Promise<void>>();

/** What the review says about a refusal the check would also have given. */
function refusalMessage(outcome: CheckOutcome): string {
  switch (outcome.status) {
    case "problems":
      return "Save refused. Fix the problems marked on the chart.";
    case "guarded":
      return configGuardedReason(outcome.code);
    case "managed":
      return managedSentence(outcome.managedBy);
    default:
      return "The engine refused the save.";
  }
}

export function useSave({
  stateRef,
  transport,
  clock,
  keys,
  events,
}: {
  stateRef: MutableRefObject<BuilderState>;
  transport: ConfigTransport;
  /** The clock a settle no press asked for waits the engine's wait out on. */
  clock: Clock;
  keys: KeySource;
  events: MutableRefObject<SaveEvents>;
}): Save {
  const [phase, setPhase] = useState<SavePhase>({ kind: "idle" });
  const write = useRef<{ id: string; generation: number } | null>(null);
  const [writeId, setWriteId] = useState<string | null>(null);
  const [unsettled, setUnsettled] = useState(false);
  const unsettledRef = useRef(false);
  const lastAttempt = useRef<SaveAttempt | null>(null);
  // Whether the last attempt is one a previous visit sent (see `resume`).
  const resumed = useRef(false);
  // A SETTLE NO PRESS ASKED FOR is this visit's: it ends when a later settle
  // begins or the Builder goes, and the next visit settles what is still
  // marked. Any other settle runs to its end, as the write it follows does.
  const waiting = useMemo(() => throughWaits(transport, clock), [transport, clock]);
  const unasked = useRef<AbortController | null>(null);
  useEffect(() => () => unasked.current?.abort(), []);

  const markUnsettled = (value: boolean) => {
    unsettledRef.current = value;
    setUnsettled(value);
  };

  const prepare = useCallback((): string => {
    const generation = stateRef.current.generation;
    // The same draft, or an attempt whose outcome is still unknown, keeps its id.
    if (!write.current || (write.current.generation !== generation && !unsettledRef.current)) {
      write.current = { id: newWriteId(keys), generation };
    }
    setWriteId(write.current.id);
    return write.current.id;
  }, [keys, stateRef]);

  const landed = useCallback(
    (result: Landed) => {
      write.current = null;
      setWriteId(null);
      markUnsettled(false);
      setPhase({ kind: "idle" });
      events.current.onLanded(result);
      // `events` is a ref the Builder keeps current; its identity never changes.
    },
    [events],
  );

  const settle = useCallback(
    async (attempt: SaveAttempt, currentRevisionId: string | null, asked = true) => {
      setPhase({ kind: "settling" });
      unasked.current?.abort();
      unasked.current = asked ? null : new AbortController();
      const signal = unasked.current?.signal ?? new AbortController().signal;
      // A lead's save is found by the unit it sent, which is the draft as it
      // stands: nothing is recorded while an outcome is unknown. A save a
      // previous visit sent has no draft on screen yet (its log waits in
      // storage), so there is nothing to compare.
      const sent = resumed.current ? null : toDocument(stateRef.current.draft).document;
      let result: Awaited<ReturnType<typeof settleUnknownWrite>>;
      try {
        const through = asked ? transport : waiting;
        result = await settleUnknownWrite(through, attempt, currentRevisionId, signal, sent);
      } catch (err) {
        // Ended unasked: a later settle took it over, or the Builder went.
        if (signal.aborted) return;
        throw err;
      }
      switch (result.kind) {
        case "landed":
          landed({
            revisionId: result.revisionId,
            base: result.base,
            // Settling finds the write by this very parent, so it is known.
            parentRevisionId: attempt.baseRevision,
            epoch: null,
            derived: null,
            mode: attempt.mode,
            activeRevisionId: result.activeRevisionId,
            resumed: resumed.current,
          });
          return;
        case "not_landed": {
          markUnsettled(false);
          events.current.onNotLanded(attempt);
          if (resumed.current) {
            // This visit never had the draft on screen: it goes back to being
            // decided like any kept draft, not saved again or updated here.
            setPhase({ kind: "idle" });
            return;
          }
          const nothingMoved =
            attempt.mode === "edit"
              ? result.currentRevisionId === attempt.baseRevision
              : result.currentRevisionId === null;
          if (nothingMoved) {
            setPhase({
              kind: "retry",
              message: "The save didn’t reach the engine. Try again.",
            });
            return;
          }
          setPhase({ kind: "idle" });
          events.current.onConflict({
            reason: attempt.mode === "create" ? "already_configured" : "revision_advanced",
            currentRevisionId: result.currentRevisionId,
          });
          return;
        }
        case "unknown":
          setPhase({ kind: "unknown", detail: result.detail });
          return;
      }
    },
    [transport, waiting, landed, events, stateRef],
  );

  const save = useCallback(
    async (summary: string) => {
      const state = stateRef.current;
      const id = prepare();
      const attempt: SaveAttempt = {
        writeId: id,
        mode: state.mode,
        baseRevision: state.base.revision,
        scope: state.scope,
      };
      const sent: IndexedDocument = toDocument(state.draft);
      const request = saveRequest(
        {
          mode: state.mode,
          baseRevision: state.base.revision,
          base: state.base.document,
          sent,
          scope: state.scope,
        },
        signedSummary(summary, id),
      );
      lastAttempt.current = attempt;
      resumed.current = false;
      setPhase({ kind: "saving" });
      // Marked before it goes: a tab that reloads while the request is out
      // must still find the save to settle.
      events.current.onSending(attempt);
      const handled = (async () => {
        const answer = await transport.send(request, new AbortController().signal);
        const outcome = classifySave(answer, attempt, unsettledRef.current);
        switch (outcome.kind) {
          case "saved":
            landed({
              revisionId: outcome.revisionId,
              base: outcome.base,
              // The write was conditional on this base, so the engine stored it
              // as the new revision's parent.
              parentRevisionId: attempt.baseRevision,
              epoch: outcome.epoch,
              derived: outcome.derived,
              mode: attempt.mode,
              activeRevisionId: outcome.revisionId,
              resumed: false,
            });
            return;
          case "unknown":
            markUnsettled(true);
            await settle(attempt, outcome.currentRevisionId);
            return;
          case "refused": {
            const refused = outcome.outcome;
            if (refused.status === "clean" || refused.status === "unchecked") {
              // A success that is not a 201 stored nothing this client can name,
              // and a failure the classifier could not place is not a refusal:
              // both are settled as an unknown outcome rather than believed.
              markUnsettled(true);
              await settle(attempt, null);
              return;
            }
            // This attempt stored nothing. A refusal says nothing about an
            // EARLIER attempt whose answer was lost, though, so an unsettled
            // outcome, and the mark on the kept log, stay through it.
            if (!unsettledRef.current) events.current.onNotLanded(attempt);
            if (refused.status === "conflict") {
              setPhase({ kind: "idle" });
              events.current.onConflict({
                reason: refused.reason,
                currentRevisionId: refused.currentRevisionId,
              });
              return;
            }
            setPhase({ kind: "refused", message: refusalMessage(refused) });
            events.current.onRefused({
              generation: state.generation,
              sent,
              baseRevision: attempt.baseRevision,
              outcome: refused,
            });
            return;
          }
        }
      })();
      outstanding.set(id, handled);
      try {
        await handled;
      } finally {
        if (outstanding.get(id) === handled) outstanding.delete(id);
      }
    },
    [stateRef, prepare, transport, landed, settle, events],
  );

  const checkAgain = useCallback(async () => {
    const attempt = lastAttempt.current;
    if (!attempt) return;
    await settle(attempt, null);
  }, [settle]);

  const resume = useCallback(
    (attempt: SaveAttempt) => {
      // Once per attempt: the effect that hands it over may run again.
      if (resumed.current && lastAttempt.current?.writeId === attempt.writeId) return;
      lastAttempt.current = attempt;
      resumed.current = true;
      write.current = { id: attempt.writeId, generation: stateRef.current.generation };
      setWriteId(attempt.writeId);
      markUnsettled(true);
      void (async () => {
        // Its own answer first, when this page still has the save out: the
        // write may not be stored yet, and settling beside it would say so.
        await outstanding.get(attempt.writeId)?.catch(() => undefined);
        await settle(attempt, null, false);
      })();
    },
    [settle, stateRef],
  );

  const acknowledge = useCallback(() => {
    setPhase((current) =>
      current.kind === "refused" || current.kind === "retry" ? { kind: "idle" } : current,
    );
  }, []);

  return { phase, writeId, unsettled, prepare, save, checkAgain, resume, acknowledge };
}
