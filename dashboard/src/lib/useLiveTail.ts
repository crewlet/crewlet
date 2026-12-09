/**
 * An executor's live output from its box, as a hook: what the view holds,
 * grown by what the box's host says it lacks.
 *
 * # Why not `useQuery`
 *
 * The question's parameters are the view's own CURSOR — the reading it holds
 * (`epoch`), how far (`after`) and the host's digest there — and they move
 * with every answer. `useQuery` keys its effect on its parameters, so a cursor
 * in them re-runs the effect the moment an answer lands: the poll becomes a
 * tight loop asking again before the three seconds are up. The cursor lives in
 * a ref here, read by the one chained poll this hook runs.
 *
 * # What the view holds
 *
 * At most what the run's record will hold (`LIVE_OUTPUT_MAX_BYTES`, the
 * engine's `sandbox.MaxRunTextBytes`): every answer is appended to it — or, on
 * a reset, replaces it — and once it is past that, its FRONT is dropped on a
 * line and counted, so the screen says how much earlier output it no longer
 * holds.
 *
 * # When it stops
 *
 * On `not_running`: the job finished, parked, or a later one replaced it, and
 * its output is on its record from here on. And on a refusal the engine says
 * waiting can't clear (`unavailable` whose `retry_after` is zero: a sandbox
 * setup somebody has to fix), which is the engine saying nothing should ask
 * again on a timer: asked every three seconds, it was answered the same each
 * time and logged at warn on the box's host each time. A reconnect asks
 * again, and so does opening the view again.
 * `launching` (a box still being made), `box_paused`, `box_gone` (the record
 * has yet to move on: its job is recorded lost, and its round carried on in a
 * fresh one), a silent host and every other failed read go on asking, and
 * keep what the view holds on screen. An `unavailable` read is asked again on
 * the wait its frame named, in place of the poll's next tick, sooner or later.
 */

import { useEffect, useRef, useState } from "react";
import { useClient, useConnection } from "./store-hooks.ts";
import { retryDelayMs } from "./useQuery.ts";
import { utf8Bytes } from "./format.ts";
import { LIVE_OUTPUT_MAX_BYTES, EXECUTOR_TAIL_POLL_MS } from "~/contract/executor.ts";
import type { QueryErrorCode } from "~/contract/errors.ts";
import {
  isLogRefusal,
  QueryError,
  queryErrorCode,
  type LogRefusal,
  type QueryRefusal,
  type ExecutorOutput,
  type ExecutorTailAnswer,
} from "~/protocol/index.ts";

/** What a live view holds, and how it asks for the rest. */
export interface LiveView {
  /** The last answer, its text left out (the view holds that), or null. */
  answer: ExecutorTailAnswer | null;
  /** What the view shows, and which of the job's accounts it is. */
  text: string;
  source: ExecutorOutput["source"];
  /** The cursor: the reading the view holds, how far, and the host's digest
   *  there. An empty epoch asks for a reset. */
  epoch: string;
  end: number;
  digest: string;
  /** Bytes of the reading before `text` the view does not hold: never sent
   *  (a reset began after them) or dropped from its front. */
  dropped: number;
  /** Bytes of the job's stream the host's reading has not read yet. */
  behind: number;
  /** Bytes written but not shown yet, until their redaction is settled. */
  held: number;
  /** The job is not running: the view has stopped asking. */
  final: boolean;
}

export const EMPTY_VIEW: LiveView = {
  answer: null,
  text: "",
  source: "none",
  epoch: "",
  end: 0,
  digest: "",
  dropped: 0,
  behind: 0,
  held: 0,
  final: false,
};

/** What a view asks with: its cursor, or none — a cursor at nothing, which is
 *  answered with a reset. */
export function cursorParams(view: LiveView): Record<string, unknown> {
  if (!view.epoch) return {};
  return { epoch: view.epoch, after: view.end, digest: view.digest };
}

/**
 * One answer folded into what a view holds.
 *
 * A DELTA THAT DOES NOT FOLLOW WHAT THE VIEW HOLDS IS NOT SPLICED: the box's
 * host only sends one that starts where the view holds through, so one that
 * does not is a view out of step with that host, and the honest move is to
 * keep what is on screen and ask for a reset next time — never to show a
 * fragment as though it continued the text above it.
 *
 * A RESET FROM A READING STILL CATCHING UP DOES NOT REPLACE WHAT THE VIEW
 * HOLDS (a host that let its reading go reads the stream again from its
 * start): the view keeps its text and its cursor, so the host answers a delta
 * once its reading passes what the view holds, and takes the first reset that
 * has caught up or reaches as far on the same reading.
 */
export function foldTail(view: LiveView, answer: ExecutorTailAnswer): LiveView {
  const out = answer.output;
  const kept: ExecutorTailAnswer = out ? { ...answer, output: { ...out, text: "" } } : answer;
  const next: LiveView = { ...view, answer: kept, final: answer.outcome === "not_running" };
  if (answer.outcome !== "tail" || !out) return next;
  next.behind = out.behind;
  next.held = out.held ?? 0;
  // `start` IS ALWAYS A NUMBER on an answer, 0 included: compared with an
  // offset left out at 0, a delta from the start of a reading that had
  // settled nothing read as one that did not follow.
  const follows =
    !out.reset && view.epoch !== "" && out.epoch === view.epoch && out.start === view.end;
  if (!out.reset && !follows) {
    return { ...next, epoch: "", end: 0, digest: "" };
  }
  const sameAndAsFar = out.epoch === view.epoch && out.end >= view.end;
  if (out.reset && out.behind > 0 && view.text !== "" && !sameAndAsFar) return next;
  const trimmed = trimFront(follows ? view.text + out.text : out.text, LIVE_OUTPUT_MAX_BYTES);
  return {
    ...next,
    text: trimmed.text,
    source: out.source,
    epoch: out.epoch,
    end: out.end,
    digest: out.digest,
    dropped: (follows ? view.dropped : out.start) + trimmed.dropped,
  };
}

/**
 * A text held to `max` UTF-8 bytes by dropping its FRONT on a line, and how
 * many bytes that dropped. A single line longer than `max` keeps its own end,
 * on a character, marked — the engine's rule for a stream's end.
 */
export function trimFront(text: string, max: number): { text: string; dropped: number } {
  if (text.startsWith("…")) {
    // A line already kept in part: its mark is not content, and is not
    // counted against the bound or as text dropped.
    const inner = trimFront(text.slice(1), max);
    return inner.dropped === 0 ? { text, dropped: 0 } : inner;
  }
  const total = utf8Bytes(text);
  if (total <= max) return { text, dropped: 0 };
  const over = total - max;
  // The first index past `over` bytes, on a character.
  let i = 0;
  let bytes = 0;
  while (i < text.length && bytes < over) {
    const c = text.charCodeAt(i);
    if (c < 0x80) bytes += 1;
    else if (c < 0x800) bytes += 2;
    else if (c >= 0xd800 && c <= 0xdbff) {
      bytes += 4;
      i++;
    } else bytes += 3;
    i++;
  }
  if (i > 0 && text[i - 1] === "\n") return { text: text.slice(i), dropped: bytes };
  const line = text.indexOf("\n", i);
  if (line >= 0 && line + 1 < text.length) {
    return { text: text.slice(line + 1), dropped: bytes + utf8Bytes(text.slice(i, line + 1)) };
  }
  return { text: "…" + text.slice(i), dropped: bytes };
}

export interface LiveTail extends LiveView {
  /** The last failure's code, cleared by the next answer. */
  error: QueryErrorCode | null;
  /**
   * What the engine said about that failure beyond its code, cleared with it:
   * on `unavailable`, its sentence for what happened and whether waiting
   * changes it, which is what a screen shows in place of the code. A code is
   * not a sentence a person reads.
   */
  refusal: QueryRefusal | LogRefusal | null;
}

/**
 * Asks `executor_tail` for one job every `pollMs`, chained after each answer, for
 * as long as it is mounted and the job has not stopped — keyed on the job, so
 * a new launch starts a view of its own.
 */
export function useLiveTail(
  turnId: string,
  launchId: string,
  pollMs: number = EXECUTOR_TAIL_POLL_MS,
): LiveTail {
  const { socket } = useClient();
  const { connected } = useConnection();
  const [state, setState] = useState<LiveTail>({ ...EMPTY_VIEW, error: null, refusal: null });
  // The view the poll asks from: the latest fold, read by the next tick.
  const view = useRef<LiveView>(EMPTY_VIEW);

  // A NEW JOB IS A NEW VIEW, never the last job's text with the new one's
  // output appended to it.
  useEffect(() => {
    view.current = EMPTY_VIEW;
    setState({ ...EMPTY_VIEW, error: null, refusal: null });
  }, [turnId, launchId]);

  useEffect(() => {
    if (view.current.final) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout> | 0 = 0;
    const run = async (): Promise<void> => {
      // The engine's own wait for a refusal it named one for (`retryDelayMs`),
      // or null. A refusal that named no wait keeps the ordinary poll; a named
      // wait replaces the poll's next tick, shorter or longer.
      let retryMs: number | null = null;
      // A refusal waiting can't clear (`retry_after` zero) STOPS the poll
      // until a reconnect or the view is opened again: see "When it stops".
      let noWait = false;
      try {
        const answer = await socket.query("executor_tail", {
          turn_id: turnId,
          launch_id: launchId,
          ...cursorParams(view.current),
        });
        if (!live) return;
        view.current = foldTail(view.current, answer);
        setState({ ...view.current, error: null, refusal: null });
      } catch (err) {
        if (!live) return;
        const code = queryErrorCode(err instanceof Error ? err.message : null) ?? "query_failed";
        retryMs = retryDelayMs(code, err);
        const refusal = err instanceof QueryError ? err.refusal : null;
        noWait =
          code === "unavailable" &&
          refusal !== null &&
          isLogRefusal(refusal) &&
          refusal.retryAfter === 0;
        // KEEP what the view holds: one failed read is not a run that said
        // nothing.
        setState((prev) => ({ ...prev, error: code, refusal }));
      } finally {
        if (live && !view.current.final && !noWait) {
          const next = retryMs ?? pollMs;
          timer = setTimeout(() => void run(), next);
        }
      }
    };
    void run();
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [socket, turnId, launchId, pollMs, connected]);

  return state;
}
