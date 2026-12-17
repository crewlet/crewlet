/**
 * A seat's browser as one place on a page watches it: the state the engine
 * answers (`status.ts`), the screen a stream shows while the panel is seen
 * (`lib/useBrowserStream.ts`), and the one answer the panel and the box
 * card's row both say. Each place that draws the panel composes it once.
 *
 * ONE ANSWER, THE NEWEST BY ARRIVAL, IN EVERY RENDER THAT COMMITS: of the
 * status answers, the stream's views and the outcome a stop named. Each source
 * is folded in the render that first sees it, never in an effect after it,
 * which drew every newer source one render beside the older answer. Arrival
 * is a sound order only because NO STATUS IS ASKED WHILE A STREAM IS OPEN: the
 * read is off the moment one opens, which drops what it had asked, and on
 * again as it closes, asking at once, so every status answer that lands was
 * asked after every view it replaces. Kept on beside a stream, a reply asked
 * before the box was kept and landing after the view saying so would put
 * `ready` back for as long as the box stays kept. A status answer decides
 * only whether a stream opens, and never closes one. An answer about the job
 * (it is gone, or no longer this reader's to read) empties it, as it empties
 * the read's own data (`replacesData`); an answer naming another job, by the
 * ids every answer echoes, is never this one's.
 *
 * A LATER LAUNCH TAKES THE PANEL WITH ITS FIRST ANSWER. Until then the panel
 * keeps the last picture of the launch the place followed, its stream closed,
 * dimmed and said to be replaced, so a place moving to the run's next launch
 * holds that picture through the gap rather than drawing nothing until the
 * next launch's record and first answer exist. A failure to answer leaves it,
 * as it leaves a read's last good answer.
 *
 * A HOLD THE ANSWERS SHOWED LIVE THAT THEY NOW SHOW OVER is told to who reads
 * the turn (`holdEnds.ts`), where its record lands later: its browser free, or
 * held at another epoch, or its job parked or over, which ends any hold of it.
 * Any other answer with no word of control (a silent node's) ends nothing, so
 * what was shown stands until one has it.
 *
 * ONLY WHILE SEEN: the panel's root is in the viewport, the tab is in front and
 * nothing stands over the page (`usePageInView`). A page with no box card
 * (`row` false) asks the state only while its panel is seen, the one place it
 * shows it, so its answer ages for as long as the panel is away: none held
 * across that gap opens a stream, only the one asked as the panel comes back.
 * A device asking for less motion opens the panel stopped, one press from
 * watching: a picture that changes on its own is motion the person did not
 * start.
 */

import { useEffect, useRef, useState } from "react";

import { usePageInView } from "~/app/Shell.tsx";
import { REDUCED_MOTION } from "~/components/time/SpanBar.tsx";
import type { QueryErrorCode } from "~/contract/errors.ts";
import { useBrowserStream, type BrowserScreen } from "~/lib/useBrowserStream.ts";
import { useOnScreen } from "~/lib/useOnScreen.ts";
import { replacesData } from "~/lib/useQuery.ts";
import { readableAnswer } from "~/protocol/browserAnswer.ts";
import type { BrowserStreamStop } from "~/protocol/browserStream.ts";
import type {
  BrowserUnwatchable,
  BrowserView,
  ExecutorBrowserAnswer,
  LogRefusal,
  QueryRefusal,
} from "~/protocol/index.ts";
import { holdSeenToEnd } from "./holdEnds.ts";
import { useBrowserStatus } from "./status.ts";
import type { BrowserOutcome } from "./words.ts";

/** The outcomes a stream can serve: the only ones a panel opens one for. */
const SERVED: readonly BrowserOutcome[] = ["ready", "launching", "helper_silent", "owner_silent"];

/**
 * The outcomes of a job whose browser is nobody's to hold: parked or collected,
 * its box kept, or over. Each ends a person's hold, and says nothing of one.
 */
const NOBODYS: readonly BrowserOutcome[] = ["box_paused", "not_running"];

/**
 * What the panel says of a job's browser: a status answer or a view this build
 * reads, or the outcome a `409` or an end named in a stream's place.
 */
export type BrowserAnswer =
  | { kind: "answer"; answer: ExecutorBrowserAnswer }
  | { kind: "outcome"; outcome: BrowserUnwatchable };

/** answer's outcome, as the engine's list names it. */
export function outcomeOf(answer: BrowserAnswer): BrowserOutcome {
  if (answer.kind === "answer") return answer.answer.outcome;
  return answer.outcome.error === "not_running" ? "not_running" : answer.outcome.outcome;
}

/** The record's status a `not_running` answer names, "" for any other. */
export function statusOf(answer: BrowserAnswer): string {
  if (answer.kind === "answer") return answer.answer.status;
  return answer.outcome.error === "not_running" ? answer.outcome.status : "";
}

export interface BrowserWatch {
  /** The panel's root, which takes it: what is watched only while seen. */
  ref: (el: HTMLElement | null) => void;
  /** The newest readable answer, by arrival, or null before any. */
  answer: BrowserAnswer | null;
  /** The newest status answer or view as it came, readable or not: the box
   *  card's row words one it cannot read itself. */
  latest: ExecutorBrowserAnswer | null;
  /** The newest status answer or view, by arrival, is one this build cannot
   *  read: a value or version off its lists, or a view record carrying none. */
  unreadable: boolean;
  /** The screen is the last picture of a launch a later one replaced, kept
   *  until the later one answers. */
  replaced: boolean;
  /** A stream can serve the newest answer: the only time Watch opens one. */
  mayOpen: boolean;
  /** The status read's own refusal, as `QueryState` takes it. */
  error: QueryErrorCode | null;
  refusal: QueryRefusal | LogRefusal | null;
  detail?: string;
  screen: BrowserScreen;
}

/** Each source of the answer, as a render sees it. */
interface Sources {
  /** The status read's answer, and whether its refusal is about the job. */
  data: ExecutorBrowserAnswer | null;
  gone: boolean;
  /** The screen's newest view read, its newest as it came, and its stop. */
  view: BrowserView | null;
  received: BrowserView | null;
  viewRefused: boolean;
  stop: BrowserStreamStop | null;
}

const NO_SOURCES: Sources = {
  data: null,
  gone: false,
  view: null,
  received: null,
  viewRefused: false,
  stop: null,
};

/** What the watch holds from one render to the next. */
interface Held {
  turnId: string;
  /** The launch followed: the place's. */
  launchId: string;
  /** The launch whose screen is shown: the one followed, or one it replaced. */
  shown: string;
  answer: BrowserAnswer | null;
  latest: { said: ExecutorBrowserAnswer | null; readable: boolean } | null;
  /** The answer aged while neither a stream nor the read followed the job. */
  aged: boolean;
  /** Each source as last folded, so a render tells an arrival from a redraw. */
  seen: Sources;
}

/**
 * held with what arrived since it was last folded, the newest by arrival:
 * `pictured` says the screen shown holds a picture, `followed` that a stream
 * or the read follows the job. held itself where nothing moved.
 */
function fold(
  held: Held,
  turnId: string,
  launchId: string,
  s: Sources,
  pictured: boolean,
  followed: boolean,
): Held {
  // A NEW JOB IS A NEW ANSWER: nothing the last job's reads said is its. A
  // later launch of the same run keeps the picture shown until it answers.
  if (held.turnId !== turnId || held.launchId !== launchId) {
    const keep = held.turnId === turnId && launchId !== "" && pictured;
    const shown = keep ? held.shown : launchId;
    return { turnId, launchId, shown, answer: null, latest: null, aged: false, seen: s };
  }
  const seen = held.seen;
  const following = held.shown === launchId;
  let { shown, answer, latest, aged } = held;
  const about = s.data !== null && s.data.turn_id === turnId && s.data.launch_id === launchId;
  if (s.data !== seen.data && about) {
    const readable = readableAnswer(s.data!);
    latest = { said: s.data, readable };
    if (readable) answer = { kind: "answer", answer: s.data! };
    aged = false;
    shown = launchId;
  }
  if (s.gone && !seen.gone) {
    answer = null;
    latest = null;
    shown = launchId;
  }
  // THE SCREEN'S, ONLY WHILE IT SHOWS THE JOB FOLLOWED: a replaced launch's
  // stream speaks for no answer. A view and an end that land in one render
  // are read in that order, as the stream sent them; the panel the newest
  // view read, the row the newest as it came, a refused one included.
  if (following) {
    if (s.view !== seen.view && s.view !== null) answer = { kind: "answer", answer: s.view };
    if (s.received !== seen.received || s.viewRefused !== seen.viewRefused) {
      if (s.received) latest = { said: s.received, readable: !s.viewRefused };
      else if (s.viewRefused) latest = { said: latest?.said ?? null, readable: false };
    }
    if (s.stop !== seen.stop && s.stop?.code === "ended") {
      answer = { kind: "outcome", outcome: s.stop.outcome };
    }
  }
  if (!followed) aged = true;
  const moved =
    shown !== held.shown ||
    answer !== held.answer ||
    latest !== held.latest ||
    aged !== held.aged ||
    (Object.keys(s) as (keyof Sources)[]).some((k) => s[k] !== seen[k]);
  return moved ? { turnId, launchId, shown, answer, latest, aged, seen: s } : held;
}

/**
 * The browser of launchId, a job of turnId's run, while enabled: running says
 * the job starts or runs, row that the page draws the box card's row from the
 * same answer, and onReplaced is told once of a launch a later one replaced.
 */
export function useBrowserWatch(
  turnId: string,
  launchId: string,
  opts: { enabled: boolean; running: boolean; row: boolean; onReplaced?: () => void },
): BrowserWatch {
  const { enabled, running, row, onReplaced } = opts;
  const [el, ref] = useState<HTMLElement | null>(null);
  const inView = usePageInView();
  const visible = useOnScreen(el) && inView;
  const [startHalted] = useState(() => window.matchMedia?.(REDUCED_MOTION).matches ?? false);
  const [held, setHeld] = useState<Held>(() => ({
    turnId,
    launchId,
    shown: launchId,
    answer: null,
    latest: null,
    aged: false,
    seen: NO_SOURCES,
  }));
  const replacing = held.shown !== launchId;
  const mayOpen =
    enabled &&
    !held.aged &&
    !replacing &&
    held.answer?.kind === "answer" &&
    SERVED.includes(held.answer.answer.outcome);
  const screen = useBrowserStream(turnId, held.shown, {
    visible: visible && !replacing,
    mayOpen,
    startHalted,
  });
  const asking = enabled && screen.state === "closed" && (row || visible);
  const status = useBrowserStatus(turnId, launchId, { enabled: asking, running });
  const followed = asking || screen.state !== "closed";

  // FOLDED AS THIS RENDER RUNS: React draws again with what it sets before
  // anything commits, so no committed render pairs a newer source with an
  // older answer.
  const now = fold(
    held,
    turnId,
    launchId,
    {
      data: status.data,
      gone: status.error !== null && replacesData(status.error),
      view: screen.view,
      received: screen.received,
      viewRefused: screen.viewRefused,
      stop: screen.stop,
    },
    screen.frame !== null,
    followed,
  );
  if (now !== held) setHeld(now);

  const { answer, latest } = now;
  const toldReplaced =
    answer !== null && outcomeOf(answer) === "not_running" && statusOf(answer) === "replaced";
  useEffect(() => {
    if (toldReplaced) onReplaced?.();
  }, [toldReplaced, onReplaced]);

  // THE HOLD THE NEWEST ANSWER SHOWS LIVE, by its epoch: 0 for none, and null
  // where the answer does not say.
  const control = answer?.kind === "answer" ? answer.answer.control : null;
  const live = answer && NOBODYS.includes(outcomeOf(answer)) ? 0 : (control?.epoch ?? null);
  const shownLive = useRef({ launchId, epoch: 0 });
  useEffect(() => {
    if (live === null) return;
    const was = shownLive.current;
    shownLive.current = { launchId, epoch: live };
    if (was.launchId === launchId && was.epoch > 0 && was.epoch !== live) {
      holdSeenToEnd(turnId, was);
    }
  }, [turnId, launchId, live]);

  return {
    ref,
    answer,
    latest: latest?.said ?? null,
    unreadable: latest !== null && !latest.readable,
    replaced: now.shown !== launchId,
    mayOpen,
    error: status.error,
    refusal: status.refusal,
    ...(status.detail ? { detail: status.detail } : {}),
    screen,
  };
}
