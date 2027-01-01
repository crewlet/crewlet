/**
 * Asking the engine something, as a hook.
 *
 * The dashboard this replaces hand-wrote this ten times — a `data` variable, a
 * `loadError`, a `disposed` flag, an `async load()` and a `destroy()` — and one
 * of the ten forgot the flag, so its in-flight answer landed after the screen
 * had gone and re-rendered whatever had replaced it. It also hand-rolled four
 * pollers on four different intervals, one of them a bare literal with its
 * rationale in a comment and its interval repeated as a string elsewhere.
 *
 * One implementation. The cancellation is structural rather than remembered,
 * every poll interval is named and justified at the call site, and a query
 * re-runs when the socket comes back because an answer taken before a
 * reconnect is an answer about a company that has since moved.
 *
 * A REFUSAL BELONGS TO ITS QUESTION, `what` with its parameters, as a REST
 * read's answer belongs to its key (`useRest`): a read whose parameters
 * changed reports no `error`, `refusal` or `detail` until the new question
 * answers. Kept, a screen whose question names another object drew the first
 * object's refusal under the second's name, and Try again re-sent a question
 * still in flight. The data is the last answer until the new one lands, as a
 * poll keeps it.
 */

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useClient, useConnection } from "./store-hooks.ts";
import {
  QueryError,
  queryErrorCode,
  unavailableRetryMs,
  type LogRefusal,
  type QueryMap,
  type QueryName,
  type QueryRefusal,
  type WithheldRefusal,
} from "~/protocol/index.ts";
import type { QueryErrorCode } from "~/contract/errors.ts";
import { APPLIED_REVISION, session, SessionFloors } from "~/protocol/session.ts";
import { useAskedAgainOnFailure } from "./failedReads.ts";

export interface QueryResult<T> {
  data: T | null;
  /**
   * Whether [data] answers the question before the one asked now, which it does until that is
   * answered, and also where that is refused: for a screen that must not draw one person's rows
   * under another's name.
   */
  ofLastQuestion?: true;
  /** True only before the FIRST answer. A poll keeps the last answer on
   *  screen — replacing a rendered table with a skeleton every 30 seconds is
   *  how a polled screen becomes unreadable. True too, from its first render,
   *  for a question just ENABLED, or changed with no answer on hand: see the
   *  hook's return. */
  loading: boolean;
  /** The engine's machine-readable code (`unauthorized`, `unavailable`,
   *  `timeout`, …) for the question asked now, or null. Typed as the
   *  contract's own union, so a screen comparing it against a code the engine
   *  does not send fails the typecheck. */
  error: QueryErrorCode | null;
  /**
   * What the engine said beyond the code, or null: on a refusal on AUTHORITY,
   * the rule and the access any one of which would have admitted the reader;
   * on `unavailable`, the state log's refusal behind it and whether asking
   * this node again can change the answer. What `QueryState` renders a
   * refusal FROM, so a screen says "this needs Admin access" rather than "not
   * allowed".
   */
  refusal: QueryRefusal | LogRefusal | null;
  /**
   * The engine's own sentence on a `bad_params` refusal — which parameter to
   * change, and what it accepts — and absent on every other answer. The one
   * refusal written for the reader: a window past the spend history is the
   * READER's choice to change, and "the engine refused this request" with no
   * word of why left them nothing to change it to.
   */
  detail?: string;
  /**
   * On `feature_withheld`, the feature whatever runs the engine withholds and
   * the plan page to ask for it on (ADR-0209), which `QueryState` draws as
   * the notice; absent on every other answer.
   */
  featureWithheld?: WithheldRefusal;
  /**
   * Ask again now.
   *
   * For the moment a screen KNOWS the answer has changed, which no poll
   * interval can be short enough to cover: a write this screen just made
   * lands at the engine before the next tick, so the row it changed sat
   * showing the state it had before the button was pressed.
   *
   * It does not blank what is on screen. See `loading`.
   */
  refetch: () => void;
}

/**
 * A socket question's reading: its [QueryResult], and [moved] for a push its
 * caller follows. Apart from [QueryResult], which a code read over REST
 * (`useCodeQuery`) answers too, and which follows no push.
 */
export interface QueryReading<T> extends QueryResult<T> {
  /**
   * A push the caller follows says the record this question reads moved (a
   * chat frame, an artifact room's hint, a turn's events): ask again ONCE, at
   * once when no ask is out and otherwise once after the ask out ends, however
   * many come meanwhile, as [QueryOptions.refetchOnMove]'s moves are. Never
   * [QueryResult.refetch] for a push: it gives up the ask out, so while pushes
   * came faster than a read's round trip no answer landed at all.
   */
  moved: () => void;
}

/**
 * What [useQuery] hands the screen that asked: its reading, and [saved] for a
 * write of its own. Apart from [QueryReading], which a frame hands on to every
 * screen that draws its answer (`lib/runs.ts`), and which none of them writes.
 */
export interface OwnReading<T> extends QueryReading<T> {
  /**
   * A write of this screen's has landed and left `data` stored, by the
   * engine's own receipt and never a guess: it is drawn until the engine
   * answers an ask sent after this, WHATEVER THAT ANSWER HOLDS. The ask out
   * was sent before it and is given up, and one is sent now.
   */
  saved: (data: T) => void;
}

export interface QueryOptions {
  /** Skip the query entirely — for a screen whose parameter is not chosen yet. */
  enabled?: boolean;
  /**
   * Re-ask every N ms. Only for answers with NO push behind them; anything the
   * projection pushes must not be polled on top of it. An `unavailable`
   * answer's wait replaces the next tick ([retryDelayMs]).
   */
  pollMs?: number;
  /** Ask again when the socket reconnects, and when this node applies a revision. Default true. */
  refetchOnReconnect?: boolean;
  /**
   * How long each ask waits for its answer once sent, where the question's
   * read may take longer than an ordinary query's (`QUERY_TIMEOUT_MS`): a
   * transcript's (`TRANSCRIPT_QUERY_TIMEOUT_MS`).
   */
  waitMs?: number;
  /**
   * Ask again when the tab becomes visible after being hidden.
   *
   * FOR THE ANSWERS A PERSON CHANGES SOMEWHERE ELSE. Setting an integration
   * up means leaving for the third-party app, doing something there, and
   * coming back — and coming back is the strongest signal in the system that
   * the answer may have moved, stronger than any interval. Without it the
   * screen holds whatever it read before they left until its poll comes
   * round: at a minute's cadence an operator who finished making a
   * token in eight seconds returned to a card still asking them to
   * make it, and reloaded the page to find out why.
   *
   * Default off, because most answers are not changed from outside this
   * screen and a tab switch is not a reason to re-ask them.
   */
  refetchOnFocus?: boolean;
  /**
   * Ask again whenever the engine pushes `inbox_changed` for this seat — the
   * seat this tab WATCHES (`app/Shell.tsx`), so a person's inbox and queue
   * move the moment a commit moves them rather than at the next poll. Each
   * frame for this seat is a move of the record, asked again as
   * [refetchOnMove]'s are; a frame for another seat is none. The poll stays:
   * the push is only sent to a socket whose watch the engine allowed, and a
   * refused or dropped one must not leave a screen frozen.
   */
  refetchOnInboxOf?: string;
  /**
   * Ask again once for each change of this value: what a push says has moved
   * in the record the question reads, where the push does not carry the record
   * itself (every run's launch and status, `lib/runs.ts`). Counted as it
   * changes, never per render, so a redraw and a push that moved nothing ask
   * nothing.
   *
   * A MOVE WHILE AN ASK IS OUT IS ANSWERED BY ONE ASK AFTER IT, however many
   * come, this value's, [refetchOnInboxOf]'s frames and a caller's
   * [QueryReading.moved] alike: the ask out was sent before them, and
   * cancelling it for a new one on each would leave a record that keeps moving
   * unread for as long as it moves. A WRITE FROM THIS TAB DOES CANCEL IT and
   * asks at the floor it raised ([withFloor]): an ask sent below that floor is
   * stale by construction, and a press is no burst.
   */
  refetchOnMove?: string;
}

/**
 * How soon a refused question is asked again, in ms — or null for "not on
 * its own".
 *
 * ONLY `unavailable` IS ASKED AGAIN, AND WHEN THE ENGINE SAID: its error
 * frame carries `retry_after`, read through `unavailableRetryMs` — exactly,
 * bounded, and ZERO meaning waiting will not change the answer (a full log, a
 * record this node cannot decode). The wait replaces the poll's next tick,
 * sooner or later, and a zero holds it: nothing re-asks on a timer until
 * something else asks, which asks at once and starts the poll again — a
 * reconnect, a write, a move a push announces ([QueryOptions.refetchOnInboxOf],
 * [QueryOptions.refetchOnMove], [QueryReading.moved]), the tab coming back
 * ([QueryOptions.refetchOnFocus]) or the reader. Every other refusal is a fact
 * about the request or the reader that names no wait: the poll asks again, as
 * does any of those.
 */
export function retryDelayMs(code: QueryErrorCode, err: unknown): number | null {
  if (code !== "unavailable") return null;
  return unavailableRetryMs(err instanceof QueryError ? err.refusal : null);
}

/**
 * Whether a refusal REPLACES the answer on screen rather than standing beside
 * it.
 *
 * Two kinds of refusal, and the last reading means different things beside
 * each. A failure to answer (`unavailable`, `timeout`, `closed`,
 * `query_failed`) says nothing about the subject, so the last reading is still
 * the best picture there is. An answer ABOUT the subject is the engine
 * speaking for it: `not_found` (it is gone: deleted for good, or never
 * disclosed), `unauthorized` (it is no longer this reader's to read: a grant
 * taken away mid-session) and `artifact_trashed` (its content is in the
 * trash). Kept beside one of those, the last reading drew what the engine had
 * just said is not there. `useRest` draws the same line between a request
 * that never arrived and a refusal.
 */
export function replacesData(code: QueryErrorCode): boolean {
  return code === "not_found" || code === "unauthorized" || code === "artifact_trashed";
}

/** What a hook holds before its first ask, and while its question is off. */
const NOTHING_ASKED = {
  data: null,
  loading: false,
  error: null,
  refusal: null,
  question: null,
  answered: null,
} as const;

export function useQuery<K extends QueryName>(
  what: K,
  params?: Record<string, unknown>,
  options: QueryOptions = {},
): OwnReading<QueryMap[K]> {
  const { socket, store } = useClient();
  const { connected } = useConnection();
  const {
    enabled = true,
    pollMs,
    refetchOnReconnect = true,
    refetchOnFocus = false,
    refetchOnInboxOf = "",
    refetchOnMove,
    waitMs,
  } = options;

  // The params object is a fresh literal on every render, so it cannot be a
  // dependency. Its serialisation can.
  const key = JSON.stringify(params ?? {});
  // What a refusal belongs to: the kind and its parameters.
  const question = `${what} ${key}`;

  const [state, setState] = useState<{
    data: QueryMap[K] | null;
    loading: boolean;
    error: QueryErrorCode | null;
    refusal: QueryRefusal | LogRefusal | null;
    detail?: string;
    featureWithheld?: WithheldRefusal;
    /**
     * The question this state's answer or refusal is for, written as an ask
     * settles: null before one has, and while the question is off. Never
     * "data is null": an engine may answer null (the company document, where
     * none is active), and that answer is not a question still unanswered.
     */
    question: string | null;
    /** The question [data] is the answer to, which a refusal of the next one leaves as it is. */
    answered: string | null;
  }>(NOTHING_ASKED);

  // Which generation of the effect is allowed to write state. A ref rather
  // than a captured boolean so a poll tick started by an earlier generation
  // cannot resurrect itself.
  const generation = useRef(0);

  // A COUNTER RATHER THAN A CALLBACK holding the query, so an explicit ask
  // goes through exactly the same path as a poll tick: one implementation of
  // "what does the engine say", and a refetch that cannot drift from it.
  const [asked, setAsked] = useState(0);
  const refetch = useCallback(() => setAsked((n) => n + 1), []);

  // THE MOVES THE PUSHES HAVE ANNOUNCED in the record this question reads
  // ([QueryOptions.refetchOnMove], [QueryOptions.refetchOnInboxOf],
  // [QueryReading.moved]), COUNTED whichever push brought them: one comparison answers every push, and a
  // value that moves and moves back while an ask is out has still moved.
  // Beside them, the count each ask was sent after, and whether one is out. A
  // value's change is counted in a LAYOUT effect, which runs before every
  // passive effect of its commit whatever their order, so an ask sent in the
  // commit that brings a move (the question enabled with it) counts as sent
  // after it rather than earning one more ask.
  const moves = useRef(0);
  const sentAfter = useRef(0);
  const out = useRef(false);
  const lastMove = useRef(refetchOnMove);
  useLayoutEffect(() => {
    if (lastMove.current === refetchOnMove) return;
    lastMove.current = refetchOnMove;
    moves.current++;
  }, [refetchOnMove]);
  // A MOVE ASKS AGAIN, ONCE: at once when no ask is out, and otherwise when the
  // ask out ends, which compares the count it was sent after with the newest.
  const askAfterMoves = useCallback(() => {
    if (!out.current && sentAfter.current !== moves.current) refetch();
  }, [refetch]);
  // A MOVE A PUSH ANNOUNCES, a frame's or a caller's ([QueryReading.moved]).
  const moved = useCallback(() => {
    moves.current++;
    askAfterMoves();
  }, [askAfterMoves]);

  // WHAT THIS SCREEN SAVED ([OwnReading.saved]). The ask out is given up HERE,
  // not when the effect re-runs: its answer can land in between, and would be
  // drawn over the save as if it had been asked for after it.
  const saved = useCallback(
    (data: QueryMap[K]) => {
      generation.current++;
      setState({
        data,
        loading: false,
        error: null,
        refusal: null,
        question,
        answered: question,
      });
      refetch();
    },
    [question, refetch],
  );

  // A RECONNECT ASKS AGAIN, COUNTED: the ask's effect re-runs on the count,
  // which only a socket coming back moves. It re-ran on the flag
  // `refetchOnReconnect && connected`, so a socket going AWAY asked too: a
  // read that could only wait for the reconnect that asked again over it.
  const [reconnects, setReconnects] = useState(0);
  const wasConnected = useRef(connected);
  useEffect(() => {
    const was = wasConnected.current;
    wasConnected.current = connected;
    if (connected && !was && refetchOnReconnect) {
      setReconnects((n) => n + 1);
    }
  }, [connected, refetchOnReconnect]);

  useEffect(() => {
    if (!enabled) {
      setState(NOTHING_ASKED);
      return;
    }
    const mine = ++generation.current;
    let timer: ReturnType<typeof setTimeout> | 0 = 0;
    // A QUESTION THIS EFFECT STOPS WAITING FOR IS GIVEN UP ON at the engine
    // too, which stops reading for it: a screen left behind a transcript page
    // held the socket's slot and the node's for minutes, for nobody.
    const asking = new AbortController();

    const run = async (): Promise<void> => {
      // When this question is asked again: the screen's poll, unless the
      // engine said when ([retryDelayMs]).
      let next: number | null | undefined = pollMs;
      sentAfter.current = moves.current;
      out.current = true;
      try {
        // A WAIT OF ITS OWN ONLY WHERE THE SCREEN NAMED ONE: every other
        // question waits the socket's (`waitMs` undefined).
        const data = await socket.query(what, withFloor(what, key), waitMs, asking.signal);
        if (generation.current !== mine) return;
        setState({
          data,
          loading: false,
          error: null,
          refusal: null,
          question,
          answered: question,
        });
      } catch (err) {
        if (generation.current !== mine) return;
        // A socket rejection always carries a code; anything else that
        // threw is a failure nobody explained, which is `query_failed`.
        const code = queryErrorCode(err instanceof Error ? err.message : null) ?? "query_failed";
        if (code === "unavailable") next = retryDelayMs(code, err);
        const detail = err instanceof QueryError && err.detail ? err.detail : undefined;
        const refusal = err instanceof QueryError ? err.refusal : null;
        const withheld = err instanceof QueryError ? err.withheld : null;
        setState((prev) => ({
          // KEEP the last good answer through a FAILURE TO ANSWER. A screen
          // that blanks on one failed poll tells the reader less than one
          // that shows the last reading and says when it was taken.
          //
          // AN ANSWER ABOUT THE SUBJECT REPLACES IT ([replacesData]): the
          // engine said the thing is gone or no longer this reader's, and the
          // last reading is then a picture of something that is not there. A
          // task deleted permanently was drawn whole, with Restore, under its
          // own "No task called" state.
          data: replacesData(code) ? null : prev.data,
          loading: false,
          error: code,
          refusal,
          ...(detail ? { detail } : {}),
          ...(withheld ? { featureWithheld: withheld } : {}),
          question,
          answered: prev.answered,
        }));
      } finally {
        if (generation.current === mine) {
          out.current = false;
          // A MOVE CAME WHILE THIS ASK WAS OUT: one more now answers it, and
          // every other move that came meanwhile.
          if (sentAfter.current !== moves.current) {
            void run();
          } else if (next) {
            // THE ENGINE'S WAIT REPLACES THE POLL'S TICK, sooner or later: a
            // minute-long poll leaves a recovered node looking broken for
            // most of that minute, and a five-second one asks a node that
            // said thirty before anything could have changed. A zero stops it.
            timer = setTimeout(() => void run(), next);
          }
        }
      }
    };

    setState((prev) => ({ ...prev, loading: prev.data === null }));
    void run();

    return () => {
      generation.current++;
      out.current = false;
      clearTimeout(timer);
      asking.abort();
    };
  }, [socket, what, key, question, enabled, pollMs, asked, reconnects, waitMs]);

  // A VALUE'S MOVE ASKS ([askAfterMoves]) once the asking effect of its commit
  // has sent whatever it sends.
  useEffect(() => {
    if (enabled) askAfterMoves();
  }, [enabled, refetchOnMove, askAfterMoves]);

  // A FRAME FOR THE SEAT'S INBOX IS A MOVE ([askAfterMoves]). Subscribed to the
  // store directly rather than through `useSlice`, because nothing here renders
  // the counter; it is compared against the count this effect started from, so
  // a frame for ANOTHER seat — which moves the same slice — asks nothing.
  useEffect(() => {
    if (!enabled || refetchOnInboxOf === "") return;
    let seen = store.state.inboxMoves[refetchOnInboxOf] ?? 0;
    return store.subscribe(["inboxMoves"], () => {
      const now = store.state.inboxMoves[refetchOnInboxOf] ?? 0;
      if (now === seen) return;
      seen = now;
      moved();
    });
  }, [store, enabled, refetchOnInboxOf, moved]);

  // A WRITE FROM THIS TAB ASKS AGAIN — at the floor it raised, which
  // `withFloor` reads on the very next ask. The screen that pressed a button
  // is redrawn from an answer that includes the press, never from the one it
  // held before it, and never from a guess about what the press did. Through
  // [refetch], which cancels the ask out, never as a move: see
  // [QueryOptions.refetchOnMove].
  useEffect(() => {
    if (!enabled) return;
    return session.onWritten((domain, refreshes) => {
      const applied = refetchOnReconnect && refreshes.includes(APPLIED_REVISION);
      if (applied || SessionFloors.moves(what, domain, refreshes)) refetch();
    });
  }, [enabled, what, refetch, refetchOnReconnect]);

  // A REFUSAL IS REPORTED ONLY FOR THE QUESTION IT ANSWERED (the module doc
  // says why), read in every render: the one that changes the question is
  // committed, and drawn, before any effect could clear what it holds.
  const current = state.question === question;
  const error = current ? state.error : null;

  // A FAILED READ IS ASKED AGAIN BY "Try again" ([retryFailedReads]), and by
  // nothing else new: its poll and its reconnect still ask as they did. Only
  // while ITS question failed: the next one, still in flight, is not re-sent.
  useAskedAgainOnFailure(enabled && error !== null, refetch);

  // A TAB COMING BACK ASKS AGAIN.
  //
  // `visibilitychange` rather than window focus: focus fires for a click
  // back into a window that was never hidden, which is several re-asks a
  // minute for somebody switching between this screen and their editor,
  // while this fires only for a tab that was actually away — which is
  // exactly the round trip to a third-party app that this is for.
  //
  // Its own effect, so it does not join the dependency list above and
  // re-run the query on every toggle of the flag.
  useEffect(() => {
    if (!enabled || !refetchOnFocus) return;
    const wake = () => {
      if (document.visibilityState === "visible") refetch();
    };
    document.addEventListener("visibilitychange", wake);
    return () => document.removeEventListener("visibilitychange", wake);
  }, [enabled, refetchOnFocus, refetch]);

  // A QUESTION NOT YET ANSWERED IS LOADING where no answer is on hand,
  // whatever the effect has had the chance to write: a read gated on the
  // viewer's answer turns `enabled` on in a render whose state was written
  // while it was off (loading false, no data), and for that one render the
  // screen drew the question as answered with nothing — a run's page mounted
  // its live output and asked for it, then went back to its skeleton when the
  // effect caught up, and asked again. Whether it is answered is read off the
  // question, never off "no data", because null is an answer.
  return {
    data: state.data,
    ...(state.data !== null && state.answered !== question ? { ofLastQuestion: true } : {}),
    loading: enabled && !current ? state.data === null : state.loading,
    error,
    refusal: current ? state.refusal : null,
    ...(current && state.detail ? { detail: state.detail } : {}),
    ...(current && state.featureWithheld ? { featureWithheld: state.featureWithheld } : {}),
    refetch,
    moved,
    saved,
  };
}

/** The keys that already say how fresh an answer must be. */
const FRESHNESS_KEYS = ["read_level", "min_position", "max_lag_seq", "max_lag_seconds"];

/**
 * A question's parameters, with this tab's read floor named for each domain it
 * reads where the tab has one (`protocol/session.ts`).
 *
 * EVERY ASK, NOT ONLY THE REFETCH A WRITE FIRES: a poll that came round a
 * second after the write, on a node that had not applied it yet, would
 * otherwise redraw the row as it was before the press. A caller that named
 * its own freshness keeps it — it asked for something specific, and a
 * staleness bound beside `session` is a request the engine refuses.
 */
export function withFloor(what: string, key: string): Record<string, unknown> {
  const params = JSON.parse(key) as Record<string, unknown>;
  const floor = session.freshness(what);
  if (floor === null || FRESHNESS_KEYS.some((k) => k in params)) return params;
  return { ...params, ...floor };
}
