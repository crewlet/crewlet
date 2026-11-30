/**
 * One turn, end to end — read as the story it is rather than as a log of it.
 *
 * A long self-iterating turn pushes its own earlier phases out of any per-seat
 * window, so "show me everything that happened in THIS turn" needs to be a
 * question of its own, which is what the `turn` query answers. It carries more
 * than the phases: the fallbacks, the guard breaches, the prefetch and the
 * learning the turn left behind all name the same turn id and render as
 * anonymous rows in the log otherwise.
 *
 * That last sentence used to describe a single panel called "Everything else
 * this turn published", and it was wrong three ways at once.
 *
 *  1. **Most of it was not "else".** On the three-iteration turn this was
 *     rebuilt against, six of its twelve rows read "started execute (iter 2)"
 *     — one per phase card sitting directly above, which already says EXECUTE,
 *     iter 2, its model, its rounds, its tokens and what it decided. A seventh
 *     was `agent_turn_completed`, which the same screen ALSO rendered as the
 *     stat strip and as a raw JSON dump. The reader who called it "kinda a
 *     duplicate of the phases" was reading it correctly.
 *
 *     Those rows are not dropped — they are REDUNDANT. A phase start says
 *     which phase opened, and its own completed record says that and
 *     everything else, its duration included: `agent_phase_completed` carries
 *     `duration_ms`, measured where the clock is. The pairing this screen
 *     used to do instead — fold the start onto the finish, subtract — needed
 *     both events in one reader's hands, which is exactly what a turn
 *     deep-linked WHILE IT RUNS does not have, and it is the screen this
 *     panel exists for. See `phaseDuration` in ./lib/phases.ts.
 *
 *  2. **Everything left had the same weight.** `reflection_completed` is a
 *     sentinel whose own payload doc says it deliberately carries no outcome.
 *     A guard breach is a turn the engine stopped. As two identical feed rows,
 *     an operator scanning for the second reads past it. So what went wrong is
 *     a banner ABOVE the phases now, and the bookkeeping is grouped under the
 *     question it answers.
 *
 *  3. **A healthy turn could not say so.** The panel was never empty, so
 *     "nothing went wrong here" was not a state this screen could reach.
 *
 * And the header lied. `duration_ms` and `review_outcome` were read off
 * `agent_turn_completed`, which has neither field — they are on `turn_completed`,
 * the learning subsystem's record of the same turn, published in the same
 * breath and sitting in the same query answer. So "Took" silently fell back to
 * the event span on every turn that ever ran, and "Review outcome" showed an
 * em dash while asserting underneath it that the value came from the turn's
 * own record. Both records are read now, and named for what each one is.
 */

import { useCallback, useEffect, useId, useMemo, useRef, type ReactNode } from "react";
import { useScrollEdges } from "~/lib/useScrollEdges.ts";
import { href, useNavigator, useParam } from "~/app/router.tsx";
import { avatarLabel, seatAvatarKey, turnHandleKey, turnSeatKey } from "~/app/crumbs.ts";
import { useTab } from "~/app/frame/tabs.ts";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { NotContinuedCallout } from "~/components/NotContinued.tsx";
import { turnVerdicts } from "~/lib/sessionLoss.ts";
import { SteerTurnButton } from "~/components/writes.tsx";
import { SeatControlButtons, useSeatControls } from "~/components/seatControls.tsx";
import { useLiveOrg } from "~/lib/seatLive.ts";
import { useNow } from "~/lib/clock.ts";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { failureWords, roundOf, useSeatBadgeOf } from "~/lib/seats.ts";
import { buildWaterfall, phaseLabel, type Span } from "~/lib/waterfall.ts";
import { screenScroller } from "~/lib/scroller.ts";
import { pathOf } from "~/app/frame/objects.ts";
import { auxiliaryRecords, auxiliaryTokens } from "~/lib/auxiliary.ts";
import type { Coverage } from "~/contract/coverage.ts";
import { ToolsTab } from "./trace/Tools.tsx";
import { useTurnOrdinal } from "./trace/useTurnOrdinal.ts";
import { LiveOutput, NoJobCaption, steerMarks, Waterfall } from "./trace/Waterfall.tsx";
import { BrowserPanel } from "./browser/BrowserPanel.tsx";
import { useBrowserWatch } from "./browser/watch.ts";
import { QueryState, SeatChip } from "~/components/common.tsx";
import { withoutActor } from "~/lib/words.ts";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { PhaseCard } from "~/components/PhaseCard.tsx";
import { conversationLabel, conversationRole } from "~/lib/conversationKey.ts";
import {
  Button,
  Callout,
  Card,
  CodeBlock,
  Disclosure,
  EmptyState,
  EmptyValue,
  Skeleton,
  Tag,
  Tabs,
  Menu,
  tabId,
  useToast,
  writeClipboard,
  type MenuItem,
  CopyButton,
  downloadText,
  InlineCode,
} from "@crewlethq/ui";
import {
  BookOpenGlyph,
  ZapGlyph,
  CheckGlyph,
  DatabaseGlyph,
  FileTextGlyph,
  CircleAlertGlyph,
  SplitGlyph,
  LayersGlyph,
  BrainGlyph,
  SquareKanbanGlyph,
  EllipsisGlyph,
  ChartNoAxesGanttGlyph,
  TriangleAlertGlyph,
  CopyGlyph,
  PauseGlyph,
  SaveGlyph,
  SquareTerminalGlyph,
} from "@crewlethq/icons/glyphs";
// `PhaseTag` has a real peer (`Tag` carries the three phase variants), but it
// is a primitive in `~/ui`, so porting it is that file's half rather than a
// copy inlined into a route. See the report.
import { PhaseTag, uiletTone, type Tone } from "~/ui/primitives.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import {
  fmtBytes,
  fmtCount,
  fmtDateTime,
  fmtDuration,
  fmtElapsed,
  fmtPct,
  fmtTime,
  oldestFirst,
  plural,
  tsKey,
} from "~/lib/format.ts";
import {
  decisionLabel,
  decisionMeaning,
  decisionWord,
  triggerKind,
  decisionTone,
  fromLiveCall,
  fromPhaseEvent,
  groupTurns,
  mergePhases,
  phaseDuration,
  roundTokens,
  streamedPhases,
  turnSpan,
  type PhaseRecord,
} from "~/lib/phases.ts";
import {
  absorbedGroups,
  prefetchBlocks,
  promptWeights,
  collapseRuns,
  isFailed,
  tellStory,
  type AbsorbedGroup,
  type PrefetchBlock,
  type PromptWeight,
  type Run,
  type Story,
} from "~/lib/turnstory.ts";
import { DelegatedMark } from "~/components/Delegation.tsx";
import { delegatedRuleOf } from "~/lib/delegation.ts";
import { TURN_STOP } from "~/contract/turnbands.ts";
import { useAgents, useConnection, useEvents, usePhaseEvents } from "~/lib/store-hooks.ts";
import { callOfTurn, turnById } from "~/lib/seatturn.ts";
import { seatOnTurn, UNSETTLED, WATCH_TAB } from "~/lib/turns.ts";
import { itemAddress, turnItem } from "~/lib/work.ts";
import type {
  EventEnvelope,
  EventRecord,
  FeedRow,
  LiveCall,
  LogRefusal,
  QueryRefusal,
  TurnRow,
  TurnStage,
  WorkItemRef,
} from "~/protocol/index.ts";
import { PHASE_RECORD_TYPES } from "~/protocol/index.ts";
import { usePageLabels, usePageMenu } from "~/app/Shell.tsx";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { menuHold, useWriteAccess } from "~/lib/useWriteAccess.ts";
import { PropertiesRail } from "~/app/frame/PropertiesRail.tsx";
import { ObjectHeader, type Fact } from "~/app/frame/ObjectHeader.tsx";
import { EngineLine } from "~/components/InlineToken.tsx";

/** The two records the engine closes every turn with, the newest of each, read as one answer. */
interface TurnRecord {
  /** `agent_turn_completed` — the dashboard's summary: tokens, models, trigger. */
  summary: EventRecord | undefined;
  /** `turn_completed` — the learning record: the clock, the outcome, the words. */
  learning: EventRecord | undefined;
}

/** The turn's length: its ending record's whole tally, else each segment's `duration_ms` summed. */
function turnDuration(events: EventRecord[], last: EventRecord | undefined): number | null {
  const whole = (field(last, "turn") as { duration_ms?: unknown } | undefined)?.duration_ms;
  if (typeof whole === "number") return whole;
  let sum: number | null = null;
  for (const e of events) {
    const ms = e.type === "turn_completed" ? field(e, "duration_ms") : undefined;
    if (typeof ms === "number") sum = (sum ?? 0) + ms;
  }
  return sum;
}

function field(event: EventRecord | undefined, key: string): unknown {
  return (event?.payload as Record<string, unknown> | undefined)?.[key];
}

function str(event: EventRecord | undefined, key: string): string {
  const v = field(event, key);
  return typeof v === "string" ? v : "";
}

/**
 * The id of the newest `reflection_completed` for this turn the feed holds, or
 * "" for none — the push that says the turn's reflection pass is over.
 *
 * OFF THE PUSHED ENVELOPE'S PAYLOAD: a feed row the snapshot seeded carries
 * none, and that is the right answer for it — a sentinel that landed before
 * this page asked is already in the answer it got.
 */
export function reflectionSentinel(feed: readonly FeedRow[], turnId: string): string {
  if (turnId === "") return "";
  for (const row of feed) {
    if (row.type !== "reflection_completed") continue;
    if ((row as EventEnvelope).payload?.turn_id === turnId) return row.id;
  }
  return "";
}

/**
 * How a turn ended, in the two words that mean different things.
 *
 * `outcome` is the EXECUTOR's own last word — delivered / no_action / blocked,
 * or the engine-written `incomplete` when it never submitted at all.
 * `review_outcome` is the REVIEWER's decision — done / self_iterate / failed —
 * except where a guard ended the turn first, which is exactly when the two
 * disagree. Showing only the second made a turn that delivered nothing and a
 * turn that delivered look identical whenever the reviewer accepted both.
 */
export function outcomeOf(rec: TurnRecord): {
  word: string;
  tone: Tone | undefined;
  sub: string;
} {
  const failed = field(rec.summary, "failed") === true;
  const review = str(rec.learning, "review_outcome") || str(rec.summary, "decision");
  const executor = str(rec.learning, "outcome");
  // THE FLAG IS AN ANSWER, so it is read BEFORE an absence of words is taken
  // for an absence of record. A turn the engine stopped before any phase
  // decided anything carries `failed: true` and no word at all — `decision`
  // and `review_outcome` are both the zero `phase.Decision` — and this used
  // to fall through the em-dash return three lines below, which the caller
  // then captioned "no turn record", printed directly above the panel
  // rendering that very record.
  if (failed || review === "failed") {
    const kind = str(rec.summary, "error_kind");
    return {
      word: "failed",
      tone: "critical",
      sub: kind ? `the engine stopped it: ${kind}` : "the turn will not retry",
    };
  }
  // NO OUTCOME IS THE EMPTY STRING, not the mark an absence is DRAWN as. This
  // returned "—" and two call sites below tested `word === "—"` — so the
  // sentinel was a glyph, and changing how this product draws an absence
  // (which it just did: one `EmptyValue` en dash everywhere, never an em
  // dash) would have turned the sentinel into a value that renders, with
  // both comparisons silently going false and a running turn sprouting an
  // Outcome fact reading "—". A caller that has a tile to fill draws the mark
  // itself; this says only that there is nothing to draw.
  if (!review && !executor) return { word: "", tone: undefined, sub: "" };
  // ONE TABLE, in lib/phases.ts. This held a private copy of the executor's
  // label map and the copies had already drifted: `incomplete` read "never said
  // what it did" here and "never said what it did — the engine marked it
  // incomplete" on every phase card, so one fact printed as two sentences
  // depending on which screen a reader was on. That is the failure `textcut`,
  // `whsec` and `jsprovision` each exist to end on the engine side of this
  // repository.
  //
  // The TONE comes off the same row, which is what makes this tile and the
  // phase chip agree about which outcomes need a reader — `no_action` is no
  // longer a caution here and a neutral there.
  const spoken = review ? "review" : "execute";
  const executorSaid = decisionMeaning("execute", executor);
  return {
    // THE TABLE'S SHORT WORD, never the engine's enum (`self_iterate`).
    word: decisionWord(spoken, review || executor),
    tone: decisionTone(spoken, review || executor),
    // A WORD THIS BUILD CANNOT GLOSS IS STILL ATTRIBUTED. `decisionLabel` falls
    // through verbatim, which would print the bare word twice — once as the
    // value and once as its own caption — so the row is read directly and the
    // attribution is written where there is no row.
    sub:
      executorSaid?.label ??
      (executor ? `the executor said ${executor}` : "the reviewer's decision"),
  };
}

/**
 * How many problems this turn had, counted as the page can show them.
 *
 * ONE STOP IS ONE PROBLEM, however many records the engine wrote about it.
 * `agent_turn_completed.failed` and the dedicated record behind it — a guard
 * breach, an exhausted chain, an unavailable provider — are published in the
 * same breath about the SAME stop (`internal/engine/telemetry.go` closes a
 * failed turn with `publishEvent` and then `publishFailure`), so adding the
 * flag to the rows counted that one event twice: the header badge said
 * "2 problems" over a panel holding one row, and the reader went looking for
 * a second that is nowhere on the page.
 *
 * The flag is deduped against THAT RECORD, never against the row count. A
 * turn the reviewer decided against carries the flag with no dedicated record
 * behind it — `publishFailure` writes nothing when no guard fired and no
 * error was returned — and it can carry an unrelated `provider_fallback` in
 * the same breath. Against the count, the flag would have been swallowed by
 * that fallback and a genuinely failed turn reported as one problem rather
 * than two; against the count and with no rows at all, `clean` would have
 * gone on to claim "nothing went wrong" about it.
 */
export function problemCount(wentWrong: readonly EventRecord[], failed: boolean): number {
  const stopped = wentWrong.some((e) => TURN_STOP.has(e.type));
  return wentWrong.length + (failed && !stopped ? 1 : 0);
}

// ---------------------------------------------------------------------------
// One turn, as both frames read it
// ---------------------------------------------------------------------------

/**
 * Everything the page and the rail know about one turn.
 *
 * THE PAGE AND THE PEEK ARE ONE DEFINITION of what a turn shows — the rule
 * `routes/worklet/WorkItem.tsx` states for a task, and the same drift is
 * available here. Written twice, the rail is the one somebody reads forty
 * times a day, so it would be the one that kept its fields while the page
 * quietly fell behind, and a reader who clicked through from the rail to
 * "see the whole thing" would find less than they started with.
 *
 * EVERY FIELD COMES FROM THE SAME THREE SOURCES: the `turn` query, the phases
 * that have landed on the stream since it answered, and whichever phase is
 * running now. The query is answered ONCE, at mount, so a turn deep-linked
 * while it runs answers with nothing — and that is precisely the turn both
 * frames exist for.
 */
export interface TurnView {
  turnId: string;
  loading: boolean;
  error: string | null;
  /** What the refusal said beyond its code — see `useQuery`. */
  refusal: QueryRefusal | LogRefusal | null;
  /** Oldest first: a turn is read forwards. */
  events: EventRecord[];
  /** The store stopped at its per-turn cap, so what is missing is the MIDDLE. */
  cut: boolean;
  /** Every phase record in hand, the workers a delegate spawned and the
   *  launches of the executor's run included. */
  phases: PhaseRecord[];
  /** The turn's OWN phases, without those workers or launches. */
  own: PhaseRecord[];
  /** The workers, filed under the phase that spawned each. */
  nested: Map<string, PhaseRecord[]>;
  /** The launches of each executor round's run, filed under that round's
   *  `execute` record — see `groupTurns`. */
  launches: Map<string, PhaseRecord[]>;
  rec: TurnRecord;
  role: string;
  trigger: PhaseRecord["trigger"] | null;
  outcome: ReturnType<typeof outcomeOf>;
  running: boolean;
  /** The engine's own wall clock, or null where no record carries one. */
  durationMs: number | null;
  /**
   * The window the turn is drawn over: the waterfall's own (`timed`), so the
   * header's derived wall clock and the Turn row beneath it are one length;
   * the span of the events in hand (see [turnSpan]) only where nothing the
   * frame holds was timed.
   */
  span: { from: number; to: number; timed: boolean; bar?: number };
  /** The turn's own token bill, its executor's launches included and its
   *  workers not — see [turnFacts]. */
  tokens: number;
  workerTokens: number;
  workerCount: number;
  /**
   * What the seat's auxiliary model spent INSIDE the turn, for its work — its
   * turn-start context, its ledgers' rewrites, its card (`lib/auxiliary.ts`).
   * Part of the turn's cost, as the turn list counts it, and outside its
   * phases; the reflection after it is not in it.
   */
  auxTokens: number;
  /** The highest self-iterate round its own phases reached. */
  iterations: number;
  /**
   * The turn's own events, sorted into the bands both frames read them in.
   *
   * ON THE VIEW rather than on the screen, because the header's state marks
   * are made from it and the header is one component in two frames. Computed
   * twice — once here and once beside the page's bands — it would be two
   * `tellStory` passes over one array on every streamed frame of a running
   * turn, and the page's own copy is the one that would quietly stop matching
   * the badge above it.
   */
  story: Story;
  /** How many things went wrong, counted the way [problemCount] counts. */
  trouble: number;
  /**
   * Nothing went wrong, AND this turn is in a position to claim it.
   *
   * Only on a FINISHED turn with a record to claim it from, and over the
   * WHOLE turn: a running turn has not been asked since it started, a turn
   * whose events fell out of the store's window has nothing to say either
   * way, and a turn read to the store's cap has rows neither frame saw, any
   * of which could be the failure. "Nothing went wrong", "nothing was read"
   * and "not everything was read" must not render alike.
   */
  clean: boolean;
  /** Every trace this turn touched, store's list first — see [useTurnView]. */
  traceIds: string[];
  /**
   * Which attempt at its trigger this run was, when there was more than one,
   * and the runs it shares that trigger with — oldest first.
   *
   * Null for the ordinary turn that ran once. The SERVER counts it: a count
   * taken here would count only what this page happened to load.
   */
  attempt: { index: number; total: number; rows: TurnRow[] } | null;
  /** Which nodes the answer was assembled from — the coverage callout. */
  coverage: Coverage | null;
  /**
   * Which nodes RAN the turn: the answer's own list (the nodes whose store
   * holds part of it), or the live call's node while none has answered.
   */
  nodes: string[];
  /** The one work item the turn is charged to, when it is on one. */
  workItem: WorkItemRef | null;
  /**
   * Where in the turn the seat is, off the seat's own live overlay — ""
   * where the seat is not on this turn. `parked` is the turn waiting on its
   * executor in its box: running, and in nobody's loop but the executor's.
   */
  stage: TurnStage | "";
  parked: boolean;
  /**
   * Whether the live overlay is connected, so "no seat is on this turn" is an
   * ANSWER rather than a view that cannot see the seats. Only then may a turn
   * with no closing record be called not settled — see [UNSETTLED].
   */
  overlay: boolean;
  /** When the turn began, as the engine stamped it; 0 where nothing says. */
  startedAt: number;
  /** The seat's handle — what a pause names — and whether it is paused now. */
  handle: string;
  paused: boolean;
  /** The phase running now, as the seat's overlay carries it. */
  liveCall: LiveCall | null;
}

export function useTurnView(turnId: string): TurnView {
  // GUARDED ON THE ID. A rail is opened from a pasted `peek=turn:` as often as
  // from a row, and an empty one would ask the engine for a turn with no id
  // and be refused on the way in.
  const {
    data,
    loading,
    error,
    refusal,
    moved: turnMoved,
  } = useQuery("turn", { turn_id: turnId }, { enabled: turnId !== "" });

  const agents = useAgents();
  const { connected } = useConnection();
  const phaseEvents = usePhaseEvents();

  // THE SEAT THIS TURN IS ON, off its live overlay: where in the turn it is,
  // its node, and the call running now. `turns` is the overlay's own record of
  // the turns a seat is on — a parked turn has no live call and still has it —
  // and the seat may run others beside this one, so each is read by this id.
  const seatRow = useMemo(() => seatOnTurn(agents, turnId), [agents, turnId]);
  const liveTurn = turnById(seatRow, turnId);
  const stage: TurnStage | "" = liveTurn?.stage ?? "";
  const liveCall = callOfTurn(seatRow, turnId);

  // THE ANSWER IS ASKED AGAIN when this turn moves on the stream: a phase of
  // it lands, its seat's stage changes, or its reflection pass's sentinel
  // lands. The `turn` query is answered once, and what the phases do not
  // carry — a launch's announcement, a note's `agent_turn_steered`, what
  // the auxiliary model spent, the reflection pass — arrives only in its
  // answer. The engine publishes a turn's in-turn spend before its end and a
  // pass's spend before its sentinel, so those two moments read them whole.
  // Each is a MOVE of the question (`moved`): the moves while a read is out
  // are answered by one read after it, never by giving it up, which left a
  // turn whose phases land faster than its read's round trip unread.
  const landed = useMemo(
    () => phaseEvents.filter((ev) => fromPhaseEvent(ev)?.turnId === turnId).length,
    [phaseEvents, turnId],
  );
  const feed = useEvents();
  const reflected = useMemo(() => reflectionSentinel(feed, turnId), [feed, turnId]);
  const moved = useRef({ landed, stage, reflected });
  useEffect(() => {
    const was = moved.current;
    moved.current = { landed, stage, reflected };
    // A sentinel that LEFT the feed's ring is no news about this turn.
    const sentinel = reflected !== "" && reflected !== was.reflected;
    if (was.landed === landed && was.stage === stage && !sentinel) return;
    turnMoved();
  }, [landed, stage, reflected, turnMoved]);

  const events = useMemo(() => [...(data?.events ?? [])].sort(oldestFirst), [data]);

  // EVERY TRACE THIS TURN TOUCHED, not the first one to arrive.
  //
  // `events[0].trace_id` is the trace of whichever event happened to sort
  // first, and the store's own doc says a turn resumed on another node after a
  // restart spans more than one — which is exactly the turn somebody opens
  // this page to understand. One button labelled "trace" then led to half the
  // story with nothing saying a second half existed.
  //
  // THE STORE'S OWN LIST COMES FIRST, because a derived one can only ever name
  // the traces of rows this frame HOLDS: a cut view is missing its middle and
  // a turn past the retention window is missing most of itself, so a trace
  // that lived only in the gap is one no derivation can reach.
  // `internal/api/queries/insight.go` seeks them separately and DEGRADES to an
  // empty list rather than failing the read — which is why an empty answer
  // falls through to the derivation instead of being taken for "this turn
  // touched none".
  //
  // AND THE STREAMED HALF IS THIS TURN'S ONLY. `usePhaseEvents` is the tab's
  // GLOBAL phase slice — every seat's, every turn's, 200 deep — so folded
  // whole it offered "Trace 3 of 4" buttons leading to other turns' traces.
  // It is derived HERE rather than on the screen so the rail gets the same
  // list: a peek holds no phase slice of its own and could not compute one.
  const traceIds = useMemo(() => {
    const seen: string[] = [];
    const add = (id: string) => {
      if (id && !seen.includes(id)) seen.push(id);
    };
    for (const id of data?.trace_ids ?? []) add(id);
    for (const ev of events) add(ev.trace_id);
    // `fromPhaseEvent` is the one reader of a phase payload's shape, so the
    // turn is matched through it rather than by reaching into `payload` here.
    for (const ev of phaseEvents) {
      if (fromPhaseEvent(ev)?.turnId === turnId) add(ev.trace_id);
    }
    return seen;
  }, [data, events, phaseEvents, turnId]);
  // THE STORE STOPPED AT ITS CAP, not at the end of the turn. The answer
  // recovers the turn's ENDING beside its opening — that is where the two
  // records the header reads its outcome, its clock and its plan summary off
  // live, and without them a cut turn was indistinguishable from one that
  // died — so what is missing is the MIDDLE. Every claim made over the whole
  // turn rather than over a record has to be weakened anyway: a guard breach
  // in the gap is one neither frame can see.
  const cut = Boolean(data?.truncated);

  // WHICH ATTEMPT AT ITS TRIGGER THIS IS, and where the others are.
  //
  // A turn id names one RUN (`adr/0017`), so a trigger that failed without
  // reaching outside the engine and was redelivered is several turns — and
  // this screen is where every deep link in the product lands. Arriving on
  // the failed one with nothing saying a later one succeeded is how a reader
  // concludes the work never happened; arriving on the second with nothing
  // saying it is a retry is how they conclude the company did it twice.
  //
  // The server answers this: it holds the work key and the index, and
  // counting from the page would count only what the page loaded.
  const attempts = useMemo(() => data?.attempts ?? [], [data]);
  const attempt = useMemo(() => {
    if (attempts.length < 2) return null;
    const index = attempts.findIndex((a) => a.turn_id === turnId);
    return index < 0 ? null : { index: index + 1, total: attempts.length, rows: attempts };
  }, [attempts, turnId]);

  // The phases the `turn` query knew about, plus the ones that have landed on
  // the stream since it was answered, plus whichever phase is running now.
  //
  // The query is answered ONCE, at mount, so on a turn opened WHILE IT RUNS —
  // the deep link out of a running turn card — it used to be the whole page:
  // the phases that finished afterwards never arrived, the phase in flight was
  // never on the page at all, and a turn deep-linked the moment it started
  // answered with nothing and stayed that way.
  const phases = useMemo<PhaseRecord[]>(() => {
    const answered = events
      .filter((e) => PHASE_RECORD_TYPES.has(e.type))
      .map((e) => fromPhaseEvent(e))
      .filter((r): r is PhaseRecord => r !== null);
    const streamed = streamedPhases(phaseEvents, (r) => r.turnId === turnId);
    const live = agents.flatMap((a) => {
      const call = callOfTurn(a, turnId);
      return call ? [fromLiveCall(call, a.role, turnById(a, turnId))] : [];
    });
    // Within a turn, oldest first: a turn is read forwards. `mergePhases`
    // orders newest first, which is right for a feed and wrong here.
    return mergePhases([...streamed, ...answered], live).sort((a, b) => tsKey(a.at) - tsKey(b.at));
  }, [events, phaseEvents, agents, turnId]);

  // A NESTED call belongs UNDER the phase that made it. `host_phase` and
  // `host_iteration` have always been on the wire, `groupTurns` has always
  // done the split and `PhaseCard` has always had the prop — and this screen
  // used none of it, so a delegate fan-out of eight rendered as eight
  // siblings of the turn's own two phases and the reader had to work out
  // which round each belonged to. It also made the "N phases" badge and the
  // token total disagree with the feed's card for the same turn.
  const group = useMemo(
    () => groupTurns(phases).find((g) => g.turnId === turnId),
    [phases, turnId],
  );
  const own = group?.phases ?? phases;
  const nested = group?.nested ?? new Map<string, PhaseRecord[]>();
  const launches = group?.launches ?? new Map<string, PhaseRecord[]>();
  const workerTokens = phases.reduce((n, p) => n + (p.hostPhase ? p.totalTokens : 0), 0);
  const workerCount = phases.filter((p) => p.hostPhase).length;
  const auxTokens = useMemo(() => auxiliaryTokens(auxiliaryRecords(events), "turn"), [events]);

  // RUNNING while a phase is live OR the seat's overlay says it is on this
  // turn: a turn gathering its context has no phase yet, and a parked one
  // has none in flight while its executor works in its box.
  const running = phases.some((p) => p.live) || stage !== "";
  // THE TURN'S OPENING RECORD, which the engine publishes BEFORE the turn
  // gathers its context — so on a turn deep-linked while it does, or one
  // that died doing it, this is the only row the answer holds. The header
  // read its seat and what woke it off the phases alone, and with none
  // landed it headed that turn "Turn", run by "the engine": the one turn a
  // reader opens this page to find out about, described as nobody's.
  //
  // THE DISPATCH'S, where the answer holds it. A turn parked on its executor
  // publishes one start per resumed segment under the same id, and a segment's trigger
  // is the box's completion rather than what asked for the work; one is read
  // only where the store's window dropped the first.
  const opened = useMemo(() => {
    const starts = events.filter((e) => e.type === "agent_turn_started");
    return starts.find((e) => field(e, "resumed") !== true) ?? starts[0];
  }, [events]);
  // THE NEWEST OF EACH: a parked turn completes once per segment, and only the
  // last says how it ended.
  const rec: TurnRecord = useMemo(
    () => ({
      summary: events.findLast((e) => e.type === "agent_turn_completed"),
      learning: events.findLast((e) => e.type === "turn_completed"),
    }),
    [events],
  );

  // THE ENGINE'S OWN WALL CLOCK, off `turn_completed`, which carries it.
  const measured = useMemo(() => turnDuration(events, rec.learning), [events, rec.learning]);

  // WHAT WENT WRONG, and whether this turn may say nothing did. Both are read
  // by the header, which is one component in two frames, so they are derived
  // once here rather than on each screen — see the fields' own notes above.
  const story = useMemo(() => tellStory(events), [events]);
  const trouble = problemCount(story.wentWrong, field(rec.summary, "failed") === true);

  const workItem = liveTurn?.work_item
    ? liveTurn.work_item
    : ((field(rec.summary, "work_item") ??
        field(opened, "work_item") ??
        liveCall?.work_item ??
        null) as WorkItemRef | null);
  // WHOSE TURN, by the AGENT ID its phases (or its own records) name, paired
  // with the roster by that id. Never by the role NAME, which namesakes share:
  // a second "Engineer" was drawn as the first one's turn.
  const agentId =
    phases.find((p) => p.agentId)?.agentId ||
    str(rec.summary, "agent_id") ||
    str(opened, "agent_id");
  const seat = seatRow ?? (agentId ? agents.find((a) => a.agent_id === agentId) : undefined);
  const role = seat?.role || phases[0]?.role || rec.summary?.actor || str(opened, "role");
  const startedAt = tsKey(str(opened, "started_at")) || (liveTurn ? tsKey(liveTurn.started_at) : 0);
  // No stored event naming where the turn ran yet (or the answer not read
  // yet) leaves the node the live call reports running it.
  const nodes = data?.nodes.length ? data.nodes : liveCall?.node ? [liveCall.node] : [];

  // ONE WINDOW FOR THE HEADER AND THE WATERFALL. A turn with no closing
  // record has no measured length, and the header used to derive one from
  // its first and last EVENT while the Turn row under it spanned its timed
  // work — "1m 2s" over a 416 ms bar on the same turn. The waterfall's window
  // is the one both read now; the event span answers only where nothing is
  // timed. `now` matters only while it runs, when the header counts from the
  // start against the live clock instead.
  const turnWindow = useMemo(() => {
    const drawn = buildWaterfall({
      events,
      phases,
      now: Date.now(),
      running,
      parked: stage === "parked",
    });
    const bar = drawn.spans.find((sp) => sp.kind === "turn");
    return drawn.to > drawn.from
      ? { from: drawn.from, to: drawn.to, timed: true, bar: bar ? bar.end - bar.start : 0 }
      : { ...turnSpan(events, phases), timed: false };
  }, [events, phases, running, stage]);

  return {
    turnId,
    loading,
    error,
    refusal,
    events,
    cut,
    attempt,
    coverage: data?.coverage ?? null,
    nodes,
    workItem:
      workItem && typeof workItem === "object" && workItem.key !== undefined ? workItem : null,
    stage,
    parked: stage === "parked",
    overlay: connected,
    startedAt,
    handle: seat?.handle ?? str(opened, "agent_handle"),
    paused: !!seat?.paused,
    liveCall,
    phases,
    own,
    nested,
    launches,
    rec,
    // THE PHASES FIRST, the opening record where none has landed — see
    // `opened` above. The two name the same seat and the same wake, so which
    // one answers changes nothing on a turn that has both.
    role,
    trigger:
      phases.find((p) => p.trigger)?.trigger ??
      (field(opened, "trigger") as PhaseRecord["trigger"] | undefined) ??
      null,
    outcome: outcomeOf(rec),
    running,
    durationMs: measured,
    span: turnWindow,
    tokens: ownWork({ own, launches }).reduce((n, p) => n + p.totalTokens, 0),
    workerTokens,
    workerCount,
    auxTokens,
    traceIds,
    // THE HIGHEST ITERATION ITS OWN PHASES REACHED, which is what a reader
    // means by "how many rounds did this take" and what the turns list counts
    // (`MAX(iteration)`, in `store.Turns`) — a self-iterate round, not a tool
    // round. Over the turn's own phases only: a worker's iteration belongs to
    // the delegate call that spawned it rather than to this turn.
    //
    // THE WORD IS "ITERATIONS" EVERYWHERE NOW. "Rounds" is this product's word
    // for a phase's TOOL rounds — Recent phases' column, every phase card's `3r`
    // — and one word over two quantities put "Rounds 1" directly above "3r" for
    // the same turn on the same screen.
    iterations: own.reduce((n, p) => Math.max(n, p.iteration), 0),
    story,
    trouble,
    clean: trouble === 0 && !running && !cut && Boolean(rec.summary || rec.learning),
  };
}

/**
 * The sentence that says what woke this turn, in the order the engine can
 * supply one: the trigger's own summary, the prompt the turn record kept, and
 * the bare trigger type for a wake nothing wrote a sentence about.
 */
function wokeBy(view: TurnView): string {
  return view.trigger?.summary || str(view.rec.summary, "prompt") || view.trigger?.type || "";
}

/**
 * The LEAD SENTENCE of a piece of prose, which is the most a title may take.
 *
 * A heading is a name, and a name is one clause long. What arrives here is not
 * a name: `plan_summary` is the reviewer's own account of the turn, written by
 * a model against the engine's call ledger, and a model asked to account for
 * four tool calls routinely writes four sentences. Measured on a real turn,
 * the header read "Founder posted a test message in Mattermost. Since the task
 * was delivered directly, I need to reply in the thread rather than staying
 * silent. Activating mattermost_post_message to reply to founder's test
 * message Replying to founder's test message to confirm Mattermost
 * integration works" — 280 characters set at `--font-size-xl` semibold, three lines
 * deep, pushing the facts under it off a laptop's first screen. The turns
 * list, the peek rail and the feed card head with the same string.
 *
 * THE REST IS NOT DROPPED. [TurnBrief] prints the whole summary whenever this
 * took less than all of it, so the lead is an entry point rather than a cut.
 *
 * A BOUNDARY IS A STOP FOLLOWED BY A SPACE, which is what keeps `1m 52s`,
 * `v1.2` and `mattermost_post_message` whole — a bare `.` split every one of
 * them. Prose with no boundary at all is returned as it stands: a summary that
 * is one long sentence is still one sentence, and the two-line clamp on
 * `.crewlet-object-header__title` is what bounds that case, because a cut mid-clause reads as
 * a broken string rather than as a short title.
 */
export function lead(prose: string): string {
  const at = /[.?!]\s/.exec(prose);
  return at ? prose.slice(0, at.index + 1) : prose;
}

/**
 * What this turn is called — or the empty string, where nothing has named it.
 *
 * A TURN HAS NO NAME, so this is the nearest thing it has to one: the LEAD of
 * the plan summary the executor or the reviewer wrote about what this turn was
 * for. That is also what the turns list puts in its "What it did" column —
 * `Turn.Summary` at the store IS `plan_summary` — so a reader who opened a
 * rail from a row is headed by the sentence they clicked on.
 *
 * It falls back to what WOKE the turn, because a turn that has not finished
 * has no plan summary yet. That fallback is led too: a vendor summariser's
 * sentence is no more bounded than a model's. The panel below drops whichever
 * sentence the title took, and prints what the lead left behind — see
 * [TurnBrief].
 *
 * EMPTY RATHER THAN A PLACEHOLDER, because the two readers of this want
 * different things from the unnamed case. A header needs a word in the slot,
 * and [turnTitle] supplies it. The BREADCRUMB needs to know there is no name,
 * so that it can go on showing the id: "Turn" in the trail names no particular
 * turn, and two of them in the palette's recents are two identical rows
 * pointing at different places — strictly worse than the two uuids they
 * replaced, which at least told them apart.
 */
export function turnName(view: TurnView): string {
  return lead(str(view.rec.learning, "plan_summary") || wokeBy(view));
}

/**
 * What to call one turn in a header, which always needs a word in the slot.
 *
 * "Turn" over a turn is the eyebrow twice, and that is what makes it a last
 * resort rather than a fallback anything should reach for: it is what a turn
 * nothing has said a word about yet is headed with, and nothing else.
 */
export function turnTitle(view: TurnView): string {
  return turnName(view) || "Turn";
}

/**
 * The turn's own records with the launches of its executor rounds' runs —
 * what the turn itself spent, its executor's run included, which the Tokens
 * fact sums and the turn list counts as the turn's. The executor's record
 * states its round with no tokens, so its launches are where its spend is.
 */
function ownWork(view: Pick<TurnView, "own" | "launches">): PhaseRecord[] {
  return [...view.own, ...[...view.launches.values()].flat()];
}

/**
 * What the Tokens fact's figure leaves out, said beside it: the workers' and
 * the judge's calls, nested under a phase, and the auxiliary spend inside the
 * turn. The figure and its note together are what the turn list counts for the
 * same turn.
 */
function tokenNote(view: TurnView): string | undefined {
  const parts: string[] = [];
  if (view.workerTokens > 0) {
    parts.push(`+${fmtCount(view.workerTokens)} in ${plural(view.workerCount, "worker")}`);
  }
  if (view.auxTokens > 0) parts.push(`+${fmtCount(view.auxTokens)} auxiliary`);
  return parts.length ? parts.join(" · ") : undefined;
}

/**
 * The facts a turn wears, in the one order — the strip under its title.
 *
 * ONE BUILDER FOR THE PAGE AND THE RAIL, which is `ObjectHeader`'s own rule
 * and the reason it exists: a reader who scans "tokens, cache, took" in the
 * rail must find them in that order on the page behind it.
 *
 * THE SEAT AND THE OUTCOME ARE NOT HERE any more: the seat is the trail's
 * middle crumb (Live › {agent} › Turn n) and the outcome is the status beside
 * the title, each said once.
 *
 * THE COUNTS ARE ABSENT RATHER THAN ZERO until a phase record is in hand.
 * `FactLine` drops an empty value, and "0 tokens · 0 tool calls" is a claim
 * that this turn did nothing — which is exactly what a turn still loading, or
 * one whose events fell out of the store's window, has NOT been shown to have
 * done. THE CACHE IS ABSENT, NOT 0%, when no phase reported a cache read: a
 * provider that reports none and a cache that served nothing are one value on
 * the wire, and "0%" would be a claim about the second made from the first.
 *
 * THE NOTES ARE ON WHAT A READER CAN REASONABLY DOUBT: whether a wall clock
 * was measured or derived, and what a token figure covers.
 */
export function turnFacts(
  view: TurnView,
  now: number = Date.now(),
  {
    seat = false,
    avatar,
  }: {
    seat?: boolean;
    /** How the seat's agent is drawn, where the chart holds it. */
    avatar?: AgentAvatar | null;
  } = {},
): Fact[] {
  const counted = view.own.length > 0;
  const { from, to, timed } = view.span;
  const spanned = view.durationMs == null && to > from;
  // ONE LENGTH FOR THE HEADER AND THE TURN ROW. The engine measures a SEGMENT, so
  // a resumed turn's figure is its last segment's, well short of the row drawn.
  const bar = view.span.bar ?? 0;
  const segment = !view.running && view.durationMs != null && bar - view.durationMs > 1_000;
  // THE TURN'S OWN WORK, ITS EXECUTOR'S RUN INCLUDED: the executor's record
  // states its round with no tokens, and what its run spent is on each
  // launch's own record, filed inside the round.
  const work = ownWork(view);
  const input = work.reduce((n, p) => n + p.inputTokens, 0);
  const output = work.reduce((n, p) => n + p.outputTokens, 0);
  const cached = work.reduce((n, p) => n + p.cacheReadTokens, 0);
  // EVERY CALL THE TURN'S PHASES MADE: the ones their records list, and the
  // ones their records count without listing — a long phase's or a long run's
  // dropped middle — which a collected run's round count, on the Timeline,
  // includes.
  const dropped = view.own.reduce((n, p) => n + p.callsElided, 0);
  const calls = view.own.reduce((n, p) => n + p.tools.length, 0) + dropped;
  const trigger = view.trigger;
  const began = view.startedAt || from;
  return [
    // THE SEAT, ON THE RAIL ONLY: the page's trail already names it as its
    // middle crumb, and a rail has no trail. A turn is what the engine RUNS,
    // and it never runs a human seat, so the chip is an agent's.
    ...(seat
      ? [
          {
            label: "Seat",
            value: view.role ? (
              <SeatChip
                name={view.role}
                handle={view.handle || view.role}
                kind="agent"
                avatar={avatar}
              />
            ) : (
              "the engine"
            ),
          },
        ]
      : []),
    {
      label: "Trigger",
      // THE KIND, SHORT, and no note: the prose is the Context tab's brief
      // (and, on a turn with no plan summary yet, the title), and a sentence
      // in a fact cell is the thing that wraps the strip to three lines.
      value: triggerKind(trigger),
    },
    { label: "Phase", ...phaseFact(view) },
    {
      label: "Tokens",
      value: counted ? `${fmtCount(input)} in · ${fmtCount(output)} out` : "",
      // THE TURN'S OWN PHASES, and the note is what says so. A worker's
      // tokens are already charged through the shared meter, which is why the
      // engine keeps them out of `total_tokens` and reports them as
      // `subagent_tokens`. The AUXILIARY spend inside the turn — its context,
      // its ledgers' rewrites, its card — is noted the same way, and for the
      // same reason: it is the turn's cost and no phase's. In and out, with the
      // notes beside them, add up to the turn list's tokens for the same turn.
      note: counted ? tokenNote(view) : undefined,
    },
    {
      label: "Cache",
      value: counted && cached > 0 && input > 0 ? fmtPct(cached, input) : "",
      note:
        counted && cached > 0 && input > 0
          ? `${fmtCount(cached)} of ${fmtCount(input)} input read from cache`
          : undefined,
    },
    {
      label: "Tool calls",
      value: counted ? calls : "",
      note:
        counted && dropped > 0
          ? `${fmtCount(dropped)} not listed: the executor’s record didn’t keep them`
          : undefined,
    },
    { label: "Workers", value: view.workerCount > 0 ? view.workerCount : "" },
    { label: "Node", value: view.nodes.join(", ") },
    {
      label: "Wall clock",
      value: view.running
        ? began > 0
          ? fmtElapsed(now - began)
          : ""
        : segment
          ? fmtDuration(bar)
          : view.durationMs != null
            ? fmtDuration(view.durationMs)
            : spanned
              ? fmtDuration(to - from)
              : "",
      // WHICH OF THE TWO THIS NUMBER IS. Only on the derived branch: a fact
      // that says "measured" under every duration teaches a reader to stop
      // reading the line. SHORT, because a fact's track is 7.5rem: the long
      // forms wrapped mid-clause ("its timed spans — it / has no closing
      // record") and pushed the strip's next line down.
      note: segment
        ? `${fmtDuration(view.durationMs!)} in its last segment`
        : !view.running && spanned
          ? view.cut
            ? "from its ends; record not shown"
            : timed
              ? "from its spans; no closing record"
              : "first to last event"
          : undefined,
    },
  ];
}

/**
 * Where the turn is: the phase as the value — "Execute" while it runs,
 * "Execute → Review" once it is over — and where in it as the note: "round 3
 * of 25", "executor running in its box", "2 iterations".
 *
 * THE QUALIFIER IS THE NOTE, not a clause of the value: "Execute · round 3 of
 * 24" and "Execute → Review · 2 iterations" each wrapped to two lines in their
 * track, and a fact that wraps pushes the whole strip's next line down with it.
 */
function phaseFact(view: TurnView): { value: string; note?: string } {
  const call = view.liveCall;
  if (view.stage === "context") return { value: "Gathering its context" };
  if (view.parked) {
    const at = view.own[view.own.length - 1];
    return { value: at ? phaseLabel(at) : "Execute", note: "executor running in its box" };
  }
  if (call) {
    const round = roundOf(call);
    const name = phaseLabel({ phase: call.phase, iteration: call.iteration });
    return {
      value: name,
      note: call.max_rounds ? `round ${round} of ${call.max_rounds}` : `round ${round}`,
    };
  }
  if (!view.own.length) return { value: "" };
  const names = [...new Set(view.own.map((p) => phaseLabel({ phase: p.phase, iteration: 1 })))];
  return {
    value: names.join(" → "),
    ...(view.iterations > 1 ? { note: plural(view.iterations, "iteration") } : {}),
  };
}

/**
 * What state this turn is in, beside its own title: "Running · 6m 12s", or
 * how it ended — and the attempt it is and what went wrong.
 *
 * THESE CARRY THE ONLY TONES IN THIS HEADER, because each is a STATE where a
 * seat, an id and a token count are identity. ON THE VIEW, so the peek gets
 * them too: a rail opened from a turns row over a failed turn shows its
 * problem badge.
 */
function turnStatus(view: TurnView, now: number): ReactNode {
  const { attempt } = view;
  const began = view.startedAt || view.span.from;
  const elapsed = began > 0 ? ` · ${fmtElapsed(now - began)}` : "";
  const outcome = view.outcome;
  return (
    <>
      {view.running &&
        (view.parked ? (
          <Tag variant="warning" dot>
            Parked while its executor runs{elapsed}
          </Tag>
        ) : (
          <Tag variant="info" dot>
            Running{elapsed}
          </Tag>
        ))}
      {!view.running && outcome.word && (
        <Tag variant={uiletTone(outcome.tone ?? "neutral")} title={outcome.sub || undefined}>
          {outcome.word}
        </Tag>
      )}
      {/* NEITHER RUNNING NOR ENDED. No seat is on the turn and it published
          no closing record — its node stopped, or it was abandoned, before
          it ended — and that is a state of its own, worded as the turns list
          words it ([UNSETTLED]). Only once the answer is in, and only while
          the overlay is connected: a turn still loading has no record
          because nothing has been read yet, and a disconnected view cannot
          see the seat that may be running it. */}
      {!view.running &&
        !outcome.word &&
        !view.loading &&
        view.overlay &&
        view.events.length > 0 && (
          <Tag variant="warning" title={UNSETTLED.title}>
            {UNSETTLED.word}
          </Tag>
        )}
      {/* A RE-RUN SAYS SO. Neutral, because being a second attempt is a fact
          about the trigger rather than a fault. */}
      {attempt && (
        <Tag
          appearance="outline"
          title={`Attempt ${attempt.index} of ${attempt.total} for this trigger`}
        >
          attempt {attempt.index}/{attempt.total}
        </Tag>
      )}
      {/* FROM WHAT ACTUALLY WENT WRONG, not from the phase records alone —
          see [problemCount]. */}
      {view.trouble > 0 && (
        <Tag variant="danger" leadingIcon={<CircleAlertGlyph size="xs" />}>
          {view.trouble === 1 ? "1 problem" : `${view.trouble} problems`}
        </Tag>
      )}
      {view.clean && (
        <Tag variant="success" leadingIcon={<CheckGlyph size="xs" />}>
          nothing went wrong
        </Tag>
      )}
      {view.cut && (
        <Tag
          variant="warning"
          leadingIcon={<TriangleAlertGlyph size="xs" />}
          title="The turn was too long to show in full"
        >
          middle not shown
        </Tag>
      )}
    </>
  );
}

/**
 * What woke this turn.
 *
 * It was not on this screen at all. The trigger rides on EVERY phase event and
 * on the summary, and the feed's own turn card leads with it — here the only
 * way to learn it was to read the raw `trigger` object out of the JSON dump at
 * the bottom of the page.
 *
 * WHAT IT SET OUT TO DO IS THE TITLE'S LEAD, AND THE REST IS HERE.
 * `plan_summary` used to be the second half of this panel, under "It set out
 * to"; it is the nearest thing a turn has to a name, so it heads the page, the
 * rail and the row in the turns list, and repeating it whole directly under
 * that header was one sentence twice in the space of two lines. That is still
 * true of the sentence the title TOOK — and not of the ones it did not, which
 * had nowhere else on this screen to be. So the summary comes back the moment
 * `lead` left something behind, and stays away when it did not.
 *
 * THE TRIGGER FOLLOWS THE SAME RULE, and that is a change from what this
 * comment used to claim. It said the prose here is "dropped rather than
 * printed again" where the title took this sentence, which was true while the
 * title was the WHOLE string: `woke === omit` matched exactly, and the
 * paragraph went. Now that the title is a LEAD, that comparison only matches a
 * trigger which is one sentence long — so a multi-sentence trigger prints its
 * prose here, with the title's own sentence at the front of it.
 *
 * That is the answer, not an oversight, and it is the same one the summary
 * gets four lines up: the panel prints the whole prose under its own label,
 * and the title is an entry point into it rather than a replacement for it.
 * Dropping the paragraph instead would lose everything the lead did not take,
 * and on a turn with no plan summary the trigger's prose is the only account
 * of it this screen has. What is still dropped is the case the original rule
 * was written for — a trigger the title says ALL of — where printing it would
 * be one sentence twice in the space of two lines and nothing more.
 */
function TurnBrief({ view, omit }: { view: TurnView; omit?: string }) {
  const trigger = view.trigger;
  const woke = wokeBy(view);
  const triggerId = typeof trigger?.id === "string" ? trigger.id : "";
  // Only when the title says ALL of it. See the note above for why a title
  // that says only its lead does not count as having said it.
  const repeated = woke !== "" && woke === omit;
  // What the title could not take. Compared against the WHOLE summary rather
  // than recomputing the lead, so the two can never disagree about where the
  // sentence ended.
  const summary = str(view.rec.learning, "plan_summary");
  const rest = summary !== "" && summary !== omit ? summary : "";
  if (!woke && !rest) return null;
  if (!rest && repeated && !trigger?.integration && !triggerId) return null;
  return (
    <Card>
      <div className="col gap-1">
        <div className="row gap-2">
          <span className="t-label">Woken by</span>
          {/* The SOURCE, and not the sender. The trigger's summary is built
              by the vendor's own summariser and already opens with who wrote
              it — "Message from founder: …" — so a `founder` chip beside that
              sentence was the same fact twice, and two chips plus a link
              after one line of prose is a hedge, not a header. The
              integration is the one thing the sentence does not reliably
              carry. */}
          {trigger?.integration && (
            <Tag appearance="outline" monospace title="where this turn's trigger came from">
              {trigger.integration}
            </Tag>
          )}
          <span className="spacer" />
          {triggerId && (
            <a className="t-link" href={href(["live", "events", triggerId])}>
              the trigger →
            </a>
          )}
        </div>
        {/* LABEL ABOVE, PROSE BELOW, full width. As a KeyValue this was a
            two-track grid sized to the longest label, so one short line of
            prose sat in a narrow band with the rest of the panel empty
            beside it — the shape for a metadata list, and these are
            sentences. */}
        {!repeated && woke !== "" && (
          <p className="t-body measure">
            <EngineLine text={woke} refs={trigger?.refs} />
          </p>
        )}
        {rest !== "" && (
          <>
            <span className="t-label">It set out to</span>
            {/* AN AGENT'S OWN WORDS, which the engine cannot structure: the
                prose fallback reads what they name (`lib/inlineTokens.ts`). */}
            <p className="t-body measure">
              <EngineLine text={rest} refs={undefined} />
            </p>
          </>
        )}
      </div>
    </Card>
  );
}

/**
 * What went INTO the prompt, from both directions: the six context blocks the
 * executor's prompt was assembled from, and what each phase's prompt then came
 * to. Two halves of one question — whether a heavy prompt is heavy because of
 * what was prefetched or in spite of it — and either alone leaves it open.
 *
 * Either half can be absent. A turn whose prefetch record fell out of the
 * store still has its `prompt.size` rows, and the reverse holds too, so the
 * panel renders whichever it has rather than gating both on the first.
 *
 * A BLOCK THAT FOUND NOTHING DID NOT FAIL, and the first version of this panel
 * said it did: a ✓/✗ column, four crosses down the left, reading as four
 * things that went wrong on a turn where nothing had. ✗ is a pass/fail
 * vocabulary and this is not a pass/fail question — a seat with no prior
 * episodes on this topic, no synthesized skills yet and a turn that is not its
 * first has four empty blocks and a perfectly healthy prompt.
 *
 * So it leads with what the prompt actually GOT, sized, and the rest is one
 * quiet line naming them. Absence is rendered as absence.
 *
 * The one genuinely diagnostic state stays called out: a GATED block is not
 * empty, it was never searched — the trigger was a bare pointer, so the
 * aux-LLM call was skipped and the executor searches later with
 * `search_knowledge` instead. That distinction is a configuration problem
 * versus a quiet turn, and it is the whole reason the engine puts
 * `trigger_requires_recon` on the wire.
 */
function Given({ blocks, weights }: { blocks: PrefetchBlock[]; weights: PromptWeight[] }) {
  const got = blocks.filter((b) => b.hit);
  const gated = blocks.filter((b) => !b.hit && b.gated);
  const empty = blocks.filter((b) => !b.hit && !b.gated);
  return (
    <Card padding="sm">
      <Card.Header icon={<BookOpenGlyph size="sm" />} subtitle="What each prompt was built from">
        <Card.Title>What the turn was given</Card.Title>
      </Card.Header>
      <div className="col gap-2">
        {blocks.length === 0 && (
          <span className="t-caption">No context breakdown for this turn.</span>
        )}
        {blocks.length > 0 && got.length > 0 ? (
          <NumBlock>
            {/* ROWS WITH THE FIGURE AT THE FAR END, not a KeyValue. The
                grid's second track starts at 120px, so a byte count sat
                stranded mid-panel with the whole right half empty — and a
                bare "134 B" beside a label says nothing about what was
                measured. The heading says it once, and the rows carry the
                numbers where numbers go.

                The far end of the LEDGER, which is not the card's: see
                `.num-block` for why a figure column that tracks a 1500px
                panel is a figure nobody reads — and why the ledger's own
                width is now its rows and the container alone, with the clamp
                moved onto the prose beside them. The size takes `.num-col`
                rather than trailing the spacer bare, so the heading and the
                value under it are one column of the same width — which is
                what the block is then sized to. */}
            <div className="col gap-1 num-rows">
              <div className="row gap-2">
                <span className="t-label spacer">Reached the prompt</span>
                <span className="t-label num-col">Rendered size</span>
              </div>
              {got.map((b) => (
                <div key={b.label} className="row gap-2">
                  {/* A TITLE ON A CELL THAT CAN NOW BE CUT. `.truncate` never
                      fired inside a `max-content` box — every item was drawn
                      at its full width and the BLOCK grew instead, which is
                      how one 455px thread note came to push a figure column
                      off a 1570px screen. `.num-rows .truncate` bounds it at
                      20rem, so the cut is real and this is the only remaining
                      copy of the tail.

                      UNCONDITIONAL, because whether a given row is cut is a
                      layout fact the render cannot see: a title on a cell that
                      fits costs a redundant tooltip, and a missing one on a
                      cell that does not costs the sentence. */}
                  <span className="t-cell truncate" title={b.label}>
                    {b.label}
                  </span>
                  {b.note && (
                    <span className="t-caption truncate" title={b.note}>
                      {b.note}
                    </span>
                  )}
                  <span className="spacer" />
                  <span className="mono t-num t-caption num-col">{fmtBytes(b.bytes)}</span>
                </div>
              ))}
            </div>
          </NumBlock>
        ) : (
          blocks.length > 0 && (
            <span className="t-caption measure">
              Built from the seat&rsquo;s identity and the trigger only.
            </span>
          )
        )}
        {gated.length > 0 && (
          <Callout variant="neutral">
            Not searched: {list(gated.map((b) => b.label))}. The agent searches later when it needs
            to.
          </Callout>
        )}
        {empty.length > 0 && (
          <span className="t-caption measure">
            Nothing to add from {list(empty.map((b) => b.label))}.
          </span>
        )}
        {weights.length > 0 && <PromptWeights rows={weights} />}
      </div>
    </Card>
  );
}

/**
 * What each phase's prompt came to, off the engine's own measurement.
 *
 * `prompt.size` exists so prompt-slimming progress is measurable rather than
 * argued about, and a whole row of integers per phase had been reaching this
 * browser and rendering nowhere: the screen read one event out of the `given`
 * band and dropped the rest, so the only route to the number was the raw
 * payload of a row in the residual list. It belongs here, beside the blocks
 * the prompt was assembled FROM — the two halves of one question, and the
 * pair is what says whether a heavy prompt is heavy because of what was
 * prefetched or in spite of it.
 *
 * EVERY TERM OF THE APPROXIMATION GETS A COLUMN — System, User and Tools, the
 * three `PromptSize` measures — so the total is a figure the row can be
 * checked against rather than one to be taken on trust. Tools is usually the
 * largest of them and was the one the engine did not measure at all: a turn
 * reporting ~6,900 tokens here had been billed 205,000. Every row is a phase
 * opening a conversation of its own: an executor's is the system prompt and
 * the brief it is launched with, and the launch's collection, which opens
 * none, measures nothing.
 *
 * The tool COUNT is the hover rather than a column of its own: forty
 * definitions and four at the same byte count are different problems, but the
 * number is only ever read after the bytes have raised the question.
 *
 * PER PHASE AND PER ROUND, never summed. A prompt is re-sent on every round of
 * the tool loop, so a total here would be neither the turn's input bill (which
 * is what the token tiles above already report) nor any single thing that was
 * ever sent. What the number answers is "how big is the frame this phase
 * reasons in", and that is a per-phase question. It is also ROUND ONE's tool
 * array: a phase that promotes an MCP tool mid-way sends more than its row says.
 *
 * AND ONE ROW PER MEASUREMENT, never one per phase key. This panel used to
 * collapse a repeated `phase|iteration` into a single row with an `×N` chip,
 * on the reading that a repeat meant the turn's dispatch had been re-delivered
 * and re-run. It cannot mean that — a re-delivery mints a new run id
 * (`adr/0017`) and lands on a different Turn screen, which is what the attempt
 * banner above is for — so every measurement here is a prompt this turn sent,
 * and two of them are two rows. See [promptWeights].
 */
/** A ledger that scrolls sideways when it must, and fades the edge that has more. */
function NumBlock({ children }: { children: ReactNode }) {
  const block = useRef<HTMLDivElement>(null);
  const edges = useScrollEdges(block);
  return (
    <div className="num-block" ref={block} {...edges}>
      {children}
    </div>
  );
}

function PromptWeights({ rows }: { rows: PromptWeight[] }) {
  return (
    /* THE RULE SPANS THE CARD; THE LEDGER IS SIZED TO ITS ROWS. Two boxes
       because they are deliberately two different widths: `.num-block` is
       `fit-content`, so a border on it is drawn at this table's own content
       edge and reads as this table's top border rather than as a line between
       two ledgers — see `.ledger-follows`. */
    <div className="ledger-follows">
      <NumBlock>
        <div className="col gap-1 num-rows">
          <div className="row gap-2">
            <span className="t-label spacer">Prompt sent</span>
            <span className="t-label num-col">System</span>
            <span className="t-label num-col">User</span>
            <span className="t-label num-col">Tools</span>
            <span className="t-label num-col">Approx. tokens</span>
          </div>
          {rows.map((w) => (
            /* KEYED ON THE EVENT, not on the phase key: two measurements
               under one `phase|iteration` would be a duplicate React key that
               reconciles one prompt's figures onto the other's row. */
            <div key={w.id} className="row gap-2">
              <PhaseTag phase={w.phase} />
              {w.iteration > 1 && (
                <span className="t-caption" title="self-iterate round">
                  iter {w.iteration}
                </span>
              )}
              <span className="spacer" />
              <span className="mono t-num t-caption num-col" title="bytes in the system prompt">
                {fmtBytes(w.systemBytes)}
              </span>
              <span className="mono t-num t-caption num-col" title="bytes in the user message">
                {fmtBytes(w.userBytes)}
              </span>
              <span
                className="mono t-num t-caption num-col"
                title={`${fmtCount(w.toolCount)} tool definitions, as compact JSON`}
              >
                {fmtBytes(w.toolBytes)}
              </span>
              <span className="mono t-num t-caption num-col" title="the engine's own approximation">
                {fmtCount(w.approximateTokens)}
              </span>
            </div>
          ))}
        </div>
      </NumBlock>
    </div>
  );
}

/** "a", "a and b", "a, b and c" — a list a sentence can contain. */
function list(items: string[]): string {
  const lower = items.map((s) => s.toLowerCase());
  if (lower.length <= 1) return lower[0] ?? "";
  return `${lower.slice(0, -1).join(", ")} and ${lower[lower.length - 1]}`;
}

/**
 * One band of a turn's rows, as a table: when, what happened, how many times
 * and the event's type.
 *
 * WITHOUT THE COLUMNS THAT SAY NOTHING ON A PAGE ABOUT ONE TURN: the actor is
 * the same seat on every row, so it comes off the sentence too (the engine
 * opens each line with it), and the date is the header's, so a row says a
 * clock. The type GIVES WAY FIRST and the sentence keeps a floor: on a phone
 * the reason a turn failed was cut to a stub while the wire type kept its
 * whole width.
 *
 * COLLAPSED HERE rather than in the panel that noticed the problem, so every
 * band answers the same way: a repeat is a repeat wherever it lands.
 */
function EventList({ events, actor }: { events: EventRecord[]; actor: string }) {
  const runs = useMemo(() => collapseRuns(events), [events]);
  return (
    <DataGrid<Run>
      flush
      rows={runs}
      rowKey={(r) => r.event.id}
      serverSorted
      rowHref={(r) => href(["live", "events", r.event.id])}
      // `isFailed`, NOT `event.failed`: the band was chosen by it, and a live
      // event carries the payload's flag where history carries the column.
      isFailed={(r) => isFailed(r.event)}
      phoneRows="compact"
      columns={[
        {
          key: "time",
          header: "Time",
          align: "right",
          shrink: true,
          // THE SPAN, WHERE THERE IS ONE: a run's clock is two instants.
          title: (r) =>
            r.count > 1
              ? `${fmtDateTime(r.event.timestamp)} to ${fmtDateTime(r.last.timestamp)}`
              : fmtDateTime(r.event.timestamp),
          cell: (r) => {
            const from = fmtTime(r.event.timestamp);
            const to = fmtTime(r.last.timestamp);
            return (
              <time className="t-num" dateTime={r.event.timestamp}>
                {r.count > 1 && to !== from ? `${from}–${to}` : from}
              </time>
            );
          },
        },
        {
          key: "what",
          header: "What happened",
          floor: "10rem",
          overflow: "wrap",
          phoneLead: true,
          cell: (r) => (
            <span>
              {isFailed(r.event) && (
                <CircleAlertGlyph
                  size="xs"
                  aria-label="failed"
                  style={{
                    display: "inline",
                    color: "var(--color-feedback-danger-ink)",
                    marginRight: 4,
                  }}
                />
              )}
              <EngineLine
                text={withoutActor(r.event.summary, actor) || r.event.type}
                refs={r.event.refs}
              />
              {/* AN ANSWER A DELEGATE GAVE says so, with its rule (ADR-0125). */}
              {delegatedRuleOf(r.event) !== null && (
                <>
                  {" "}
                  <DelegatedMark rule={delegatedRuleOf(r.event)!} />
                </>
              )}
            </span>
          ),
        },
        // HOW MANY ROWS EACH STANDS FOR (`collapseRuns`), as a column only where
        // a row stands for more than one: a column of "once" says nothing.
        ...(runs.some((r) => r.count > 1)
          ? [
              {
                key: "count",
                header: "Times",
                align: "right" as const,
                shrink: true,
                title: (r: Run) =>
                  r.count > 1 ? `${r.count} identical events. Opens the first.` : undefined,
                cell: (r: Run) =>
                  r.count > 1 ? (
                    <span className="t-num run-count">×{r.count}</span>
                  ) : (
                    <EmptyValue label="Once" />
                  ),
              },
            ]
          : []),
        {
          key: "type",
          header: "Type",
          shrink: true,
          drop: 1,
          overflow: "truncate",
          phoneOmit: true,
          title: (r) => r.event.type,
          cell: (r) => <span className="mono t-caption">{r.event.type}</span>,
        },
      ]}
    />
  );
}

/**
 * THE ROWS THAT ARE NOT LISTED, and where each kind of them went instead.
 *
 * Every panel above this one draws a SUBSET of the turn's answer, and on an
 * ordinary turn the rows left over are most of it: a phase start and a phase
 * record per phase, plus both halves of the turn's own record. `ABSORBED` in
 * ./lib/turnstory.ts has named a destination per type all along — "the phase
 * card it opens", "the turn's header and record" — and `Story.absorbed` said
 * in as many words that it was counted "so the screen can say where they
 * went". No screen said. The rows simply stopped at the band, which is the
 * one shape this page was rebuilt to stop repeating: a row the query returned
 * and the page silently dropped is indistinguishable from a row the store
 * never held, and it is the reader counting a `cut` turn's stated event total
 * against the panels who finds out.
 *
 * FOLDED, because it is bookkeeping about rows already drawn rather than news
 * — the trigger alone answers "is that everything?" and the panel answers
 * "where did it go?", which is a question a reader asks once.
 *
 * NOT INSIDE "Also published". That card is for rows this build has no place
 * for, and these have a very particular one; it is also absent on the many
 * turns whose residual band is empty, which is exactly when this statement
 * still has something to say.
 */
function Absorbed({ groups }: { groups: AbsorbedGroup[] }) {
  if (groups.length === 0) return null;
  // THE SUM OF THE ROWS, never a second count beside them. `story.absorbed`
  // holds the same number and handing both in was two ways to say one thing,
  // which is the shape a heading that disagrees with its own list comes from.
  const total = groups.reduce((n, g) => n + g.count, 0);
  return (
    <Disclosure title="Already on this page" count={total} headingLevel="none">
      <div className="col gap-1">
        {groups.map((g) => (
          /* THE CAPTION REGISTER, ON THE ROW. Measured at the default it
             inherits, the wire type rendered at 14px — larger than the 12px
             trigger that introduces this block and than the 13px sentences in
             every band above it, so the quietest thing on the page was set in
             its loudest type. `.run-count` keeps its own colour, which is what
             leaves the ×N as the one bright mark in the row. */
          <div key={g.type} className="row gap-2 t-caption">
            {/* THE WIRE TYPE IS THE CHECKABLE HALF of this line, so a cut one
                keeps its whole text in a `title` — the same rule the ledger
                cells above take, and for the same reason. The destination
                beside it is prose a reader can follow without it; the type is
                what they match against a payload, a grep or the count they
                came here to reconcile, and `agent_turn_completed` cut to
                `agent_turn_comp…` is not a name anything answers to. */}
            <span className="mono truncate" title={g.type}>
              {g.type}
            </span>
            {/* ABSENT AT ONE, for the reason [TurnEventRow]'s own count is:
                "×1" on every line is a column that says nothing. */}
            {g.count > 1 && (
              <span className="t-num run-count" title={`${g.count} of these in this turn`}>
                &times;{g.count}
              </span>
            )}
            <span className="spacer" />
            <span className="truncate" title={g.destination}>
              {g.destination}
            </span>
          </div>
        ))}
      </div>
    </Disclosure>
  );
}

/** The tabs a turn's page has, in order; the first is where it opens. */
export const TURN_TABS = ["timeline", "transcript", "context", "tools"] as const;
export type TurnTab = (typeof TURN_TABS)[number];

const TURN_TAB_LABELS: Record<TurnTab, string> = {
  timeline: "Timeline",
  transcript: "Transcript",
  context: "Context",
  tools: "Tools",
};

/**
 * What the trail, the browser tab and the palette's recents call this turn.
 *
 * ON A TASK IT IS THE TASK'S OWN COUNT: "Turn 3 · ENG-42", the ordinal off
 * the task's turn list (`work_item_turns`) — the name the task page gives the
 * same turn, so a reader who came from there finds it. Before the ordinal is
 * known it is "Turn · ENG-42", which still says which task and never guesses a
 * number. Off a task it is the lead of what the turn did, as it always was —
 * or the empty string where nothing has named it, so the trail keeps the id.
 */
export function turnCrumbLabel(view: TurnView, ordinal: number | null): string {
  const key = view.workItem?.key;
  if (key) return ordinal ? `Turn ${ordinal} · ${key}` : `Turn · ${key}`;
  return turnName(view);
}

/**
 * The executor a PARKED turn is waiting on, live in its box, at the head of
 * its Transcript.
 *
 * A parked turn is the engine's "working" with no phase in flight: its
 * executor launched in its box and the turn suspended, and the executor is the
 * work — for most of the turn, and for hours on a long one. Every watch link
 * lands on this tab, and without this card a parked turn's Transcript held
 * nothing live and no way to the thing that was: the executor's output was a
 * Timeline span and a click away. It is the SAME poll that span opens
 * (`LiveOutput`, `executor_tail`), and the executor's own page is one link
 * away for its history. A launch with a browser draws it after its output,
 * watched while the card is seen; the turn is an administrator's page.
 */
function ParkedRun({
  turnId,
  run,
  agent,
  now,
}: {
  turnId: string;
  run: Span | null;
  agent: string;
  now: number;
}) {
  const browser = useBrowserWatch(turnId, run?.launchId ?? "", {
    enabled: Boolean(run?.launchId && run.browser !== null),
    running: true,
    row: false,
  });
  return (
    <Card padding="sm">
      <Card.Header
        icon={<SquareTerminalGlyph size="sm" />}
        subtitle={run?.sub || undefined}
        actions={
          <a className="t-link" href={href(pathOf({ kind: "run", id: turnId }))}>
            Open the executor
          </a>
        }
      >
        <Card.Title>Executor</Card.Title>
      </Card.Header>
      {run?.launchId ? (
        <div className="col gap-3">
          <LiveOutput turnId={turnId} launchId={run.launchId} now={now} />
          {run.browser !== null && <BrowserPanel watch={browser} agent={agent} />}
        </div>
      ) : run ? (
        <NoJobCaption />
      ) : (
        // THE PARK IS PUSHED BEFORE THE ANNOUNCEMENT IS READ: the stage moves
        // on the agents push and the page asks for the turn again on it, so
        // for a moment the executor is known to be out and not yet which
        // launch it is on.
        <span className="t-caption">Finding its launch…</span>
      )}
    </Card>
  );
}

/**
 * Move the shell's scroller until the live phase's tailing ledger — inside
 * `panel` — has its bottom in view, never past its top, and only while the
 * reader has not scrolled: see the arrival effect in [TurnScreen]. Through
 * `screenScroller`, never `scrollIntoView`, which also scrolls every ancestor
 * that can, the tailing box's own position included.
 */
function revealLiveLedger(panel: HTMLElement | null): void {
  const scroller = screenScroller();
  const box = panel?.querySelector<HTMLElement>(".phase-card.live .tail-scroll.tailing");
  if (!scroller || !box || scroller.scrollTop !== 0) return;
  const view = scroller.getBoundingClientRect();
  const at = box.getBoundingClientRect();
  const below = at.bottom - view.bottom;
  if (below <= 0) return;
  scroller.scrollTop += Math.max(0, Math.min(below, at.top - view.top));
}

export function TurnScreen({ turnId }: { turnId: string }) {
  const nav = useNavigator();
  const now = useNow();
  // ONE DERIVATION FOR THE PAGE AND THE RAIL — see [useTurnView]. What stays
  // here is what only a page has room for: the waterfall, the story bands,
  // the prompt weights, every trace the turn touched, and the JSON somebody
  // attaches to a bug report.
  const view = useTurnView(turnId);
  const badgeOf = useSeatBadgeOf();
  const {
    loading,
    error,
    refusal,
    events,
    cut,
    attempt,
    phases,
    own,
    nested,
    launches,
    rec,
    role,
  } = view;
  const { running, durationMs, story } = view;
  const [tab, setTab] = useTab<TurnTab>("tab", TURN_TABS);
  const [span, setSpan] = useParam("span", "", "filter");
  const panelId = useId();

  const prefetch = useMemo(
    () => prefetchBlocks(story.given.find((e) => e.type === "prefetch_summary")),
    [story],
  );
  const weights = useMemo(() => promptWeights(story.given), [story]);
  const absorbed = useMemo(() => absorbedGroups(story.absorbed), [story]);

  // THE CLOCK MOVES THE WATERFALL ONLY WHILE THE TURN RUNS. A settled turn's
  // spans all have ends, so ticking it every second would rebuild the same
  // model sixty times a minute for a screen that cannot change.
  const clock = running ? now : 0;
  const model = useMemo(
    () =>
      buildWaterfall({ events, phases, now: clock || Date.now(), running, parked: view.parked }),
    [events, phases, clock, running, view.parked],
  );
  const marks = useMemo(() => steerMarks(events, turnId), [events, turnId]);
  // WHAT THE TURN'S LAUNCHES DID NOT CONTINUE, each launch's newest word: its
  // collection's, else what it decided as it started.
  const lostSessions = useMemo(() => turnVerdicts(events).map((v) => v.verdict), [events]);
  // EVERY CALL, the dropped middle of a collected executor's run included, as
  // the header counts it; the Tools tab lists the ones the records kept and
  // says how many more there were.
  const calls = phases.reduce((n, p) => n + p.tools.length + p.callsElided, 0);

  // A PARKED TURN'S LIVE WORK IS ITS EXECUTOR, and the Transcript draws it.
  // Its launch is the waterfall's own OPEN launch span — the one derivation
  // of "which launch is still out", read off the announcement and the
  // records rather than a second guess here — and the phase it parked in is
  // the executor's newest record: only an executor launches. Never a launch
  // that stands among the turn's own for want of its round's record, which is
  // the launch's work and not the phase that waits on it.
  const parkedRun = view.parked
    ? (model.spans.find((s) => s.kind === "run" && s.open) ?? null)
    : null;
  const parkedPhase = view.parked
    ? ([...own].reverse().find((p) => p.phase === "execute" && !p.launch)?.key ?? "")
    : "";

  // WHERE A WATCH LINK LANDS, BROUGHT INTO VIEW ONCE. The live phase's card
  // is open, but its ledger tails its newest round at the BOTTOM of a box as
  // tall as the view, which sat below the fold under the header and the cards
  // above it — so the round a reader came to watch was the one thing on the
  // page they could not see. On arrival, and only then, the shell's scroller
  // is moved until that box's bottom is in view (never past its top). Never
  // on a later push, and never once the reader has scrolled: the page moves
  // only when the reader is not reading. Decided as the answer lands, because
  // the stored phases it carries are drawn ABOVE the live one and move it.
  const panelRef = useRef<HTMLDivElement>(null);
  const arrival = useRef(tab === WATCH_TAB);
  useEffect(() => {
    if (!arrival.current) return;
    if (tab !== WATCH_TAB) {
      arrival.current = false;
      return;
    }
    if (loading) return;
    arrival.current = false;
    // A FRAME LATER, after the router's own effect — a parent's, so it runs
    // after this one — has put a new entry's scroller at the top.
    requestAnimationFrame(() => revealLiveLedger(panelRef.current));
  }, [loading, tab]);

  // THE TRAIL: Live › {agent} › Turn n · KEY — see [turnCrumbLabel], and
  // `app/crumbs.ts` for the seat crumb, which leads back to what is running
  // for that seat.
  // ASKED FOR AND OPENED BY ITS ADDRESS ([turnItem]): a key another task
  // claimed first would number and open the claimant.
  const taskAddress = view.workItem?.key ? itemAddress(turnItem(view.workItem)) : "";
  const ordinal = useTurnOrdinal(taskAddress, turnId, running, view.startedAt || view.span.from);
  const crumb = turnCrumbLabel(view, ordinal);
  const seatAvatar = view.handle ? badgeOf(view.handle).avatar : null;
  usePageLabels({
    ...(crumb ? { [turnId]: crumb } : {}),
    ...(role ? { [turnSeatKey(turnId)]: role } : {}),
    ...(view.handle ? { [turnHandleKey(turnId)]: view.handle } : {}),
    ...(view.handle && seatAvatar ? { [seatAvatarKey(view.handle)]: avatarLabel(seatAvatar) } : {}),
  });

  const title = turnTitle(view);
  const traceIds = view.traceIds;
  const traceId = traceIds[0] ?? "";
  const conversation = str(rec.summary, "conversation_key") || phases[0]?.conversationKey || "";

  // THE WHOLE SCREEN AS DATA — a THUNK, not a memo: `phases` takes a new
  // identity on every streamed frame, and serializing a running turn twice a
  // round for a button nobody has clicked is waste. It carries the truncation
  // flag, so a file attached to a bug report says what the page says.
  const turnJSON = useCallback(
    () =>
      JSON.stringify(
        {
          turn_id: turnId,
          role,
          trace_id: traceId || null,
          running,
          duration_ms: durationMs,
          truncated: cut,
          work_item: view.workItem,
          nodes: view.nodes,
          record: {
            agent_turn_completed: rec.summary?.payload ?? null,
            turn_completed: rec.learning?.payload ?? null,
          },
          phases,
          events,
        },
        null,
        2,
      ),
    [
      turnId,
      role,
      traceId,
      running,
      durationMs,
      cut,
      rec,
      phases,
      events,
      view.workItem,
      view.nodes,
    ],
  );
  // THE MENU'S ENTRIES, built once for the inline "···" and the phone's
  // "More": one list, so an action cannot be offered in one and missing from
  // the other. A menu item closes on its press and has no face left to say
  // "Copied" on, so what happened is said in a toast.
  const toast = useToast();
  // THE SEAT'S OWN CONTROLS, as it is controlled wherever it is met.
  const seat = useLiveOrg().live.get(view.handle);
  const controls = useSeatControls();
  const openTask = useCallback(() => nav.to(["worklet", taskAddress]), [nav, taskAddress]);
  const moreItems = useMemo<MenuItem[]>(
    () => [
      ...(attempt?.rows ?? [])
        .map((row, i) => ({ row, i }))
        .filter(({ row }) => row.turn_id !== turnId)
        .map(({ row, i }) => ({
          key: `attempt-${row.turn_id}`,
          label: `Attempt ${i + 1}${row.failed ? " (failed)" : ""}`,
          description: `attempt ${i + 1} of ${attempt!.total} at the same trigger`,
          icon: <LayersGlyph size="sm" />,
          onSelect: () => nav.to(["live", "turns", row.turn_id]),
        })),
      ...traceIds.map((id, i) => ({
        key: `trace-${id}`,
        label: traceIds.length > 1 ? `Trace ${i + 1} of ${traceIds.length}` : "Trace",
        description: `every span of trace ${id.slice(0, 12)}…`,
        icon: <SplitGlyph size="sm" />,
        onSelect: () => nav.to(["live", "traces", id]),
      })),
      {
        key: "copy-json",
        label: "Copy turn as JSON",
        description: "its record, its phases and everything else it published",
        icon: <CopyGlyph size="sm" />,
        onSelect: () => {
          void writeClipboard(turnJSON()).then((ok) =>
            ok
              ? toast.ok("Copied the turn as JSON")
              : toast.show({
                  variant: "warning",
                  title: "The browser refused the clipboard",
                  message: "Download the turn as JSON instead.",
                }),
          );
        },
      },
      {
        key: "download-json",
        label: "Download turn as JSON",
        description: "the same JSON, saved as a file",
        icon: <SaveGlyph size="sm" />,
        onSelect: () => {
          const { started, name } = downloadText(
            turnJSON(),
            `turn-${turnId}.json`,
            "application/json;charset=utf-8",
          );
          if (started) toast.ok(`Download started: ${name}`);
          else toast.show({ variant: "warning", title: "The browser refused the download" });
        },
      },
    ],
    [attempt, traceIds, turnId, nav, turnJSON, toast],
  );
  const pauseAccess = useWriteAccess("pause_seat");
  usePageMenu([
    ...(seat && !view.paused
      ? [
          {
            key: "pause",
            label: "Pause",
            icon: <PauseGlyph size="sm" />,
            onSelect: () => controls.open("pause", [seat]),
            ...menuHold(pauseAccess),
          },
        ]
      : []),
    ...(taskAddress
      ? [
          {
            key: "task",
            label: "Open task",
            icon: <SquareKanbanGlyph size="sm" />,
            onSelect: openTask,
          },
        ]
      : []),
    ...moreItems.map((item) => ({
      key: item.key,
      label: item.label,
      icon: item.icon,
      onSelect: item.onSelect,
      ...(typeof item.description === "string" ? { description: item.description } : {}),
    })),
  ]);

  const summaryJSON = useMemo(
    () => JSON.stringify(rec.summary?.payload ?? {}, null, 2),
    [rec.summary],
  );
  const learningJSON = useMemo(
    () => JSON.stringify(rec.learning?.payload ?? {}, null, 2),
    [rec.learning],
  );

  return (
    <>
      {/* WHAT A READER CAN DO ABOUT THIS TURN, in the order they reach for
          it: talk to it while it runs, hold its seat, go to its task — and
          everything else in one menu. On a phone Steer stays in view and the
          rest fold into the frame's "More" (published above), where a bar of
          seven controls was a line scrolled half off the screen. */}
      <PageActions>
        <>
          <SteerTurnButton turnId={turnId} seat={role || "the seat"} running={running} />
          {seat && (
            <span className="page-action-folds">
              <SeatControlButtons s={seat} controls={controls} labelled compact />
            </span>
          )}
          {view.workItem?.key && (
            <span className="page-action-folds">
              <Button
                size="small"
                variant="secondary"
                leadingIcon={<SquareKanbanGlyph size="xs" />}
                onClick={openTask}
                title={`the task this turn is charged to, ${view.workItem.key}`}
              >
                Open task
              </Button>
            </span>
          )}
          {/* THE WAYS OUT AND THE WAYS TO TAKE IT WITH YOU, in one menu: the
              other attempts at this trigger, every trace the turn touched,
              and the whole turn as JSON to paste or to attach. "Copy" sat
              beside the frame's "Copy link" as a second copy meaning
              something else, and with Download the bar held eight controls
              where the page bars this product draws hold two or three. Each
              attempt says whether it failed, so the pair reads as the story
              it is; two traces are named, not collapsed, because which one a
              reader wants depends on which half they are chasing. */}
          <span className="page-action-folds">
            <Menu
              label="More on this turn"
              icon={<EllipsisGlyph size="sm" />}
              triggerVariant="ghost"
              align="end"
              items={moreItems}
            />
          </span>
        </>
      </PageActions>
      {controls.dialog}
      {/* THE TAB BAR AND WHAT IS UNDER IT, one step apart (`.tab-detail`). */}
      <div className="tab-detail">
        <header className="trace-head">
          <ObjectHeader
            kind="Turn"
            icon="layers"
            identifier={turnId}
            title={<EngineLine text={title} refs={view.trigger?.refs} />}
            status={turnStatus(view, now)}
            facts={turnFacts(view, now)}
          />
          <Tabs
            overflow="menu"
            variant="underline"
            ariaLabel="The turn's sections"
            className="trace-tabs"
            value={tab}
            onValueChange={(next) => setTab(next as TurnTab)}
            panelId={panelId}
            items={TURN_TABS.map((value) => ({
              value,
              label: TURN_TAB_LABELS[value],
              ...(value === "tools" && calls > 0 ? { count: calls } : {}),
            }))}
          />
        </header>
        {/* THE SKELETON STANDS WHERE THE BODY WILL BE, under a header drawn
          from the id that needs no answer to exist. */}
        {loading && <Skeleton variant="text" rows={6} label="Loading the turn" />}
        <QueryState
          error={error}
          refusal={refusal}
          loading={loading}
          // GATED ON WHAT THE PAGE HOLDS, not on the query's answer alone: a
          // turn deep-linked the moment it started answers with nothing while
          // phase after phase streams in.
          empty={
            events.length || phases.length || running
              ? undefined
              : {
                  title: "No events for this turn",
                  hint: "Turns older than 30 days aren’t kept.",
                }
          }
        >
          <div className="trace-body">
            {/* WHICH NODES DID NOT ANSWER. The turn is assembled from every
            node's own store, and a silent node may hold the part of it this
            page is missing. */}
            <CoverageNote coverage={[view.coverage]} what="this turn" />
            {cut && (
              <Callout variant="warning">
                Too long to show in full; the middle phases are missing.
                {traceId ? " The trace has the same work." : ""}
              </Callout>
            )}
            {/* ABOVE THE TABS, as what went wrong is: a run that started fresh,
            or on an older session, works without what the lost one held. */}
            <NotContinuedCallout verdicts={lostSessions} />

            {/* ABOVE THE TABS, because a turn that fell over is not something a
            reader should have to find a tab to discover. Absent entirely on a
            healthy turn. */}
            {story.wentWrong.length > 0 && (
              <Card padding="none">
                <Card.Header
                  icon={<CircleAlertGlyph size="sm" />}
                  count={story.wentWrong.length}
                  subtitle="guard breaches, exhausted chains, refused calls"
                >
                  <Card.Title>What went wrong</Card.Title>
                </Card.Header>
                <EventList events={story.wentWrong} actor={role} />
              </Card>
            )}

            <div
              ref={panelRef}
              className="tabpanel trace-panel"
              role="tabpanel"
              id={panelId}
              aria-labelledby={tabId(panelId, tab)}
              tabIndex={0}
            >
              {tab === "timeline" && (
                <Waterfall
                  model={model}
                  phases={phases}
                  marks={marks}
                  agent={role}
                  selected={span}
                  onSelect={setSpan}
                  now={clock || model.to}
                  turnId={turnId}
                />
              )}

              {tab === "transcript" && (
                <div className="col gap-4">
                  {view.parked && running && (
                    <ParkedRun
                      turnId={turnId}
                      run={parkedRun}
                      agent={role}
                      now={clock || Date.now()}
                    />
                  )}
                  <Card padding="sm">
                    <Card.Header icon={<BrainGlyph size="sm" />} count={own.length}>
                      <Card.Title>Phases</Card.Title>
                    </Card.Header>
                    <div className="col gap-2">
                      {own.map((p, i) => (
                        <PhaseCard
                          key={p.key}
                          record={p}
                          nested={nested.get(p.key)}
                          launches={launches.get(p.key)}
                          // THE FIRST PHASE, THE ONE THAT IS RUNNING, AND THE ONE
                          // A PARKED TURN PARKED IN. A watch link lands here
                          // (`lib/turns.ts`' `watchLink`) to see what the turn is
                          // doing now, and with only the first open that was a
                          // phase that finished minutes ago, the one it is on a
                          // closed row under it. A phase that goes live while the
                          // page is open is a new key, so it mounts (and opens)
                          // then; one that completes keeps its key and its card,
                          // and the card latches, so finishing never closes it
                          // under a reader. A parked turn has no live phase: its
                          // executor's card is opened instead, under its live output.
                          defaultOpen={i === 0 || p.live || p.key === parkedPhase}
                        />
                      ))}
                      {!own.length && <span className="t-caption">No phase completed.</span>}
                    </div>
                  </Card>

                  {story.did.length > 0 && (
                    <Card padding="none">
                      <Card.Header
                        icon={<ZapGlyph size="sm" />}
                        count={story.did.length}
                        // "COLLEAGUES" IS A PROMISE the wire keeps: the A2A records
                        // carry the publishing turn (internal/a2a/service.go), and
                        // internal/events/types/turnbands_client_test.go holds it.
                        subtitle="executor launches, delegations, colleagues, skills"
                      >
                        <Card.Title>What else it did</Card.Title>
                      </Card.Header>
                      <EventList events={story.did} actor={role} />
                    </Card>
                  )}

                  {story.leftBehind.length > 0 && (
                    <Card padding="none">
                      <Card.Header
                        icon={<DatabaseGlyph size="sm" />}
                        count={story.leftBehind.length}
                        subtitle="the reflection pass, once the phases were done"
                      >
                        <Card.Title>What the seat learned</Card.Title>
                      </Card.Header>
                      <EventList events={story.leftBehind} actor={role} />
                    </Card>
                  )}

                  {story.rest.length > 0 && (
                    <Card padding="none">
                      <Card.Header
                        icon={<ChartNoAxesGanttGlyph size="sm" />}
                        count={story.rest.length}
                        subtitle="other events"
                      >
                        <Card.Title>Also published</Card.Title>
                      </Card.Header>
                      <EventList events={story.rest} actor={role} />
                    </Card>
                  )}

                  <Absorbed groups={absorbed} />

                  {(rec.summary || rec.learning) && (
                    <Card padding="sm">
                      <Card.Header icon={<FileTextGlyph size="sm" />} subtitle="closing events">
                        <Card.Title>The turn&rsquo;s own record</Card.Title>
                      </Card.Header>
                      <div className="col gap-2">
                        {conversation && (
                          <PropertiesRail
                            groups={[
                              {
                                properties: [
                                  {
                                    // The turn's CONVERSATION IDENTITY, not an
                                    // address: "{source}:{local}", the
                                    // surface's own answer to "which ongoing
                                    // conversation is this", or a fire's
                                    // schedule's own key, which no surface
                                    // holds. Printed as every row prints a
                                    // key, a schedule's decoded, the key as
                                    // sent on its title.
                                    label: "Conversation",
                                    value: (
                                      <span className="row gap-2 baseline">
                                        <span title={conversation}>
                                          <InlineCode>{conversationLabel(conversation)}</InlineCode>
                                        </span>
                                        <span className="t-caption">
                                          {conversationRole(conversation)}
                                        </span>
                                      </span>
                                    ),
                                  },
                                ],
                              },
                            ]}
                          />
                        )}
                        {rec.summary && (
                          <Disclosure
                            title="Turn summary event"
                            actions={<CopyButton text={summaryJSON} title="copy this record" />}
                          >
                            <CodeBlock
                              plain
                              copyable={false}
                              selectable
                              language="json"
                              label="agent_turn_completed, as JSON"
                              code={summaryJSON}
                            />
                          </Disclosure>
                        )}
                        {rec.learning && (
                          <Disclosure
                            title="Learning record"
                            actions={<CopyButton text={learningJSON} title="copy this record" />}
                          >
                            <CodeBlock
                              plain
                              copyable={false}
                              selectable
                              language="json"
                              label="turn_completed, as JSON"
                              code={learningJSON}
                            />
                          </Disclosure>
                        )}
                      </div>
                    </Card>
                  )}
                </div>
              )}

              {tab === "context" && (
                <div className="col gap-4">
                  <TurnBrief view={view} omit={title} />
                  {prefetch.length > 0 || weights.length > 0 ? (
                    <Given blocks={prefetch} weights={weights} />
                  ) : (
                    <p className="t-caption">No prompt breakdown yet.</p>
                  )}
                </div>
              )}

              {tab === "tools" && (
                <ToolsTab
                  phases={phases}
                  model={model}
                  onOpen={(id) => nav.to(["live", "turns", turnId], id ? { span: id } : {})}
                />
              )}
            </div>
          </div>
        </QueryState>
      </div>
    </>
  );
}

// ---------------------------------------------------------------------------
// The peek
// ---------------------------------------------------------------------------

/**
 * Which phases ran, one line each.
 *
 * NOT `PhaseCard`. That is the page's, and it is a transcript — a model's
 * words, its arguments and its results — which in a rail 420 px wide is a
 * page in a narrow column, and the reason the rail exists is that the list
 * behind it stays on screen. What a reader wants HERE is the shape of the
 * turn: which phases it ran, what each decided, and what each cost. The
 * reading happens through `Open ↗`.
 *
 * THE WORKERS ARE NOT IN IT, for the reason the Tokens tile gives: a delegate
 * fan-out of eight would be eight lines of somebody else's phases under a
 * heading that counts two.
 */
function PhaseStrip({
  phases,
  launches,
}: {
  phases: PhaseRecord[];
  /** Each executor round's launches, keyed as `groupTurns` files them. */
  launches: Map<string, PhaseRecord[]>;
}) {
  return (
    <Card padding="sm">
      <Card.Header icon={<BrainGlyph size="sm" />} count={phases.length}>
        <Card.Title>Phases</Card.Title>
      </Card.Header>
      <div className="col gap-2">
        {phases.map((p) => {
          const ms = phaseDuration(p);
          // THE RECORD'S OWN `rescue_fired`, as the phase card reads it: a
          // reviewer the engine decided for wrote `self_iterate` too, and the
          // strip must not say the reviewer judged a round nothing judged.
          const decided = decisionLabel(p.phase, p.decision, p.rescueFired);
          return (
            <div key={p.key} className="col gap-1">
              <div className="row gap-2">
                <PhaseTag phase={p.phase} />
                {p.iteration > 1 && (
                  <span className="t-caption" title="self-iterate round">
                    iter {p.iteration}
                  </span>
                )}
                {p.live && (
                  <Tag variant="info" dot>
                    running
                  </Tag>
                )}
                {p.failed && <Tag variant="danger">{failureWords(p.errorKind).tag}</Tag>}
                <span className="spacer" />
                <span className="phase-meta" title="tokens this phase spent, its launches included">
                  {fmtCount(roundTokens(p, launches.get(p.key)))}
                </span>
                {/* WHAT THE ENGINE MEASURED, and nothing where it measured
                    nothing: a live phase has no duration yet, and rendering
                    its zero would make the phase still running look like the
                    cheapest one in the turn. */}
                {ms != null && (
                  <span className="phase-meta" title="what the engine measured">
                    {fmtDuration(ms)}
                  </span>
                )}
              </div>
              {/* WHAT IT DECIDED, under the row rather than beside it. A
                  decision is a sentence — "nothing to do — ended silently" —
                  and a sentence in the metadata cluster of a 420 px rail is
                  the thing that wraps. */}
              {decided && <span className="t-caption truncate">{decided}</span>}
            </div>
          );
        })}
        {phases.length === 0 && <span className="t-caption">No phase completed.</span>}
      </div>
    </Card>
  );
}

/**
 * One turn, beside the list it was found in.
 *
 * WHAT A ROW CANNOT SAY. A turns row carries a seat, a sentence and four
 * numbers; the question a reader has in front of a list of them is "which turn
 * is this, and what did it do" — which is the phases it ran and the thing that
 * woke it, and neither fits in a column.
 *
 * IT ASKS THE SAME QUESTION THE PAGE ASKS, through [useTurnView], rather than
 * rendering the row it was opened from: a peek is opened from a pasted URL as
 * often as from a grid, and a peek built out of a row would show a different
 * set of facts depending on which list it came from.
 */
export function TurnPeek({ turnId }: { turnId: string }) {
  const view = useTurnView(turnId);
  const now = useNow();
  const badgeOf = useSeatBadgeOf();
  // NOTHING HAS BEEN READ, which is three states and only one of them is an
  // empty rail: an answer that has not landed is a skeleton, a refusal is the
  // engine's own words, and a turn no event names is said plainly. A header
  // over six absent facts would be none of the three.
  const nothing = view.events.length === 0 && view.phases.length === 0;
  if (nothing) {
    if (view.loading) return <Skeleton variant="text" rows={6} label="Loading the turn" />;
    if (view.error) {
      return <QueryState error={view.error} refusal={view.refusal} loading={false} />;
    }
    return (
      <EmptyState
        size="compact"
        icon={<LayersGlyph size={32} />}
        title="No events carry this turn id"
        description="Turns older than 30 days aren’t kept."
      />
    );
  }

  const title = turnTitle(view);
  return (
    <>
      <ObjectHeader
        size="peek"
        kind="Turn"
        icon="layers"
        identifier={turnId}
        title={<EngineLine text={title} refs={view.trigger?.refs} />}
        status={turnStatus(view, now)}
        facts={turnFacts(view, now, {
          seat: true,
          avatar: badgeOf(view.handle || view.role).avatar,
        })}
      />
      <div className="col gap-3">
        {/* LOADING IS SETTLED ABOVE. The rail draws only once it holds
            something — a query answer, or a phase off the stream — so passing
            the in-flight flag here would blank a running turn's rail every
            time the query it does not need re-ran on a reconnect. */}
        <QueryState error={view.error} refusal={view.refusal} loading={false}>
          {/* THE SAME WARNING THE PAGE CARRIES, because every count in the
              header above is made from these rows: a cut turn holds its
              opening and its ending and not its middle, and a rail that said
              nothing would report a long turn as a short one. */}
          {view.cut && (
            <Callout variant="warning">
              Too long to show in full; the middle phases are missing.
            </Callout>
          )}
          <PhaseStrip phases={view.own} launches={view.launches} />
          <TurnBrief view={view} omit={title} />
        </QueryState>
      </div>
    </>
  );
}
