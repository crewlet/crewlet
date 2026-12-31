/**
 * A turn's Timeline tab: the waterfall, and the one span a reader opened.
 *
 * THE MODEL IS `lib/waterfall.ts` — every placement is decided there, over
 * values, and this file only draws it. A row is a button: pressing it opens
 * the span's detail beside the waterfall and puts it in the URL (`span=`), so
 * a colleague can be sent to the exact call that was slow.
 *
 * # One tab stop, and Escape closes
 *
 * The rows are ONE tab stop — the open span's row, else the last one a reader
 * moved to — and Up, Down, Home and End move between them, as a list of
 * choices does everywhere else. Each row a tab stop of its own made a turn of
 * sixteen spans sixteen presses to walk past on the way to the tabs below.
 * Escape closes the open span from anywhere in the timeline, and closing puts
 * focus back on the row it was opened from, so a keyboard reader never lands
 * on the page's top after reading a call.
 *
 * # The detail is brought to the reader when it cannot sit beside the rows
 *
 * Beside the waterfall from a laptop's page width; UNDER it on a phone or a
 * laptop with the peek open, where it lands below every row — out of view on
 * a turn of any length. So a span a reader OPENS (not one a link arrived
 * with) is scrolled into view and focused when it stacks, which is the
 * difference between a click that visibly did something and one that seemed
 * to do nothing.
 *
 * # What a span's detail says
 *
 * Its offsets on the turn's own clock, and what only that kind of span has: a
 * model call's words and tokens, a tool call's input and output with "Why
 * {agent} called it" — the narration of the ROUND that asked for it, labelled
 * as that round's and saying how many calls the round asked for, because a
 * round that asked for four explains all four at once and a sentence quoted
 * under one of them would read as its alone — and a launch's box facts.
 *
 * # An executor running in its box is watched, not replayed
 *
 * While a launch's span is open AND a reader has it open, its live output is
 * asked of the node that reads its box every [EXECUTOR_TAIL_POLL_MS]
 * (`executor_tail`), and the view holds what it is sent — up to what the
 * launch's record will hold — following the end unless the reader scrolled up.
 * Nothing else asks: closing the span, or the executor stopping, stops the
 * poll; a launch still being set up is not a stopped one. The answer is honest
 * about the ways it can be empty — an executor that has not written anything
 * yet, a launch not started yet, and a node that did not answer — and names
 * that node in the last, because
 * "nothing to show" and "the node that could show it is silent" send a reader
 * to opposite places.
 */

import {
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
} from "react";
import { Button, Callout, Card, CodeBlock, Tag, cx, InlineCode } from "@crewlethq/ui";
import { ClockGlyph, CircleAlertGlyph, SquareTerminalGlyph, XGlyph } from "@crewlethq/icons/glyphs";
import { emailWords } from "~/app/assistant/fields.ts";
import { QueryState } from "~/components/common.tsx";
import { NowLine } from "~/components/time/NowLine.tsx";
import { SpanBar } from "~/components/time/SpanBar.tsx";
import { TimeAxis } from "~/components/time/TimeAxis.tsx";
import {
  fmtBytes,
  fmtCount,
  fmtDuration,
  fmtElapsed,
  fmtTime,
  listed,
  utf8Bytes,
} from "~/lib/format.ts";
import { deliveredLine, outcomeWords, rounds, type PhaseRecord } from "~/lib/phases.ts";
import { useSeatBadgeOf } from "~/lib/seats.ts";
import { argumentsInPlace, SEALED_RESULT } from "~/lib/withheld.ts";
import { useLiveTail, type LiveView } from "~/lib/useLiveTail.ts";
import { ActivityLog } from "~/components/ActivityLog.tsx";
import { EXECUTOR_TAIL_POLL_MS } from "~/contract/executor.ts";
import { BrowserPanel } from "../browser/BrowserPanel.tsx";
import { useBrowserWatch } from "../browser/watch.ts";
import { STEER_BOUNDARIES, STEER_OUTCOMES } from "~/contract/steer.ts";
import {
  fraction,
  phaseLabel,
  type Span,
  type SpanKind,
  type Waterfall as Model,
} from "~/lib/waterfall.ts";
import type { EventRecord, ExecutorTailAnswer } from "~/protocol/index.ts";
import { ago } from "~/lib/ago.ts";
import { BrowserHolds } from "./BrowserHolds.tsx";
import { Facts } from "./Facts.tsx";
import type { TurnHolds } from "./holds.ts";

/** What each kind of span is called in its detail's eyebrow. */
const KIND_LABEL: Record<SpanKind, string> = {
  turn: "Turn",
  context: "Context",
  phase: "Phase",
  invocation: "Harness run",
  model: "Model call",
  tool: "Tool call",
  run: "Launch",
  pending: "Waiting",
};

/** A kind of step a note is read at (`types.SteerBoundary`). */
type SteerBoundary = (typeof STEER_BOUNDARIES)[number];

/** What became of a note (`types.SteerOutcome`). */
type SteerOutcome = (typeof STEER_OUTCOMES)[number];

/**
 * The outcome a record names, or "unknown" for one this build cannot name: a
 * NEWER build's, which it was given no words for. Drawn as expired, it said the
 * turn finished before reading a note a newer step may have read.
 */
function outcomeOf(raw: unknown): SteerOutcome | "unknown" {
  return typeof raw === "string" && (STEER_OUTCOMES as readonly string[]).includes(raw)
    ? (raw as SteerOutcome)
    : "unknown";
}

/**
 * What the bar's badge says of each outcome that names a step: the note was
 * read there, taken there and never reached its reader (a review's take whose
 * answer was lost, or a hook's serves all lost, a serve's session proving it
 * absent), or handed over there and never confirmed (a note whose every lost
 * serve its harness gave up among them). An expired note names no step, so no
 * bar carries it.
 */
const MARKED_AT: Record<Exclude<SteerOutcome, "expired">, string> = {
  delivered: "Your note was read here",
  missed: "Your note was taken here and never reached its reader",
  unconfirmed: "Your note was handed over here and never confirmed",
};

/**
 * How the trace says each kind of step that read a note. A read INSIDE A LAUNCH
 * is the executor's — its brief, a batch of its tool calls, its finish, its
 * next step — and is drawn on the launch's bar, said as the step of the
 * phase's executor (*read by the executor in Execute, as it was finishing*); a
 * round is the engine's own loop's (*read at round 2 of Review*). The compiler holds every
 * boundary of the contract to its words.
 */
const READ_AT: Record<SteerBoundary, { inRun: boolean; words: string }> = {
  round: { inRun: false, words: "read at round" },
  brief: { inRun: true, words: "in its brief" },
  tool_batch: { inRun: true, words: "after a tool batch" },
  finish: { inRun: true, words: "as it was finishing" },
  step: { inRun: true, words: "at its next step" },
};

/**
 * The kind of step a delivered record names. A delivered record this build
 * cannot name — one naming a boundary it does not know, which a NEWER build
 * added, or one naming none, which no build writes — is said as nothing more
 * than the turn having read it, and never as a round.
 */
function boundaryOf(raw: unknown): SteerBoundary | "unknown" {
  return typeof raw === "string" && (STEER_BOUNDARIES as readonly string[]).includes(raw)
    ? (raw as SteerBoundary)
    : "unknown";
}

/** A person's note, as the turn's own record says what became of it. */
export interface SteerMark {
  noteId: string;
  /** What became of it; "unknown" for an outcome this build cannot name. */
  outcome: SteerOutcome | "unknown";
  note: string;
  /** Who sent it, as the record names its author (`steered_by`, from
   *  `iam.ActorFor`): a seat's HANDLE where the sender is bound to one — which
   *  a reader sees as the seat's name — else the credential's own login. */
  by: string;
  /** Whether `by` is a seat's handle: the author kind the engine recorded
   *  beside it (`steered_by_kind`) is `human` or `agent`, never `operator`. */
  bySeat: boolean;
  /** The span of the step it came to (a round's model call, or the launch's
   *  bar for a step inside the launch), or "" for an expired one, which no
   *  step read, and one whose outcome this build cannot name. */
  spanId: string;
  round: number;
  phase: string;
  iteration: number;
  /** The kind of step it came to; "unknown" for one this build cannot
   *  name, and "" for an expired note, which nothing read, and a note whose
   *  outcome this build cannot name. */
  boundary: SteerBoundary | "unknown" | "";
  /** The launch that read it, for a read inside a launch. */
  launchId: string;
  /** Whether a delivered note was read in a launch's brief that told it
   *  again, after a step that took it never handed it over (`retold`). */
  retold: boolean;
  at: string;
}

/** Every `agent_turn_steered` the turn recorded, placed at the step it came to. */
export function steerMarks(events: readonly EventRecord[], turnId: string): SteerMark[] {
  return events
    .filter((e) => e.type === "agent_turn_steered")
    .map((e) => {
      const p = (e.payload ?? {}) as Record<string, unknown>;
      const outcome = outcomeOf(p.outcome);
      // EVERY OUTCOME BUT AN EXPIRY NAMES A STEP: where a delivered note was
      // read, where a missed one was taken, the job an unconfirmed one was
      // handed to. One this build cannot name is placed nowhere.
      const atStep = outcome === "delivered" || outcome === "missed" || outcome === "unconfirmed";
      const phase = typeof p.phase === "string" ? p.phase : "";
      const iteration = typeof p.iteration === "number" ? p.iteration : 0;
      const round = typeof p.round === "number" ? p.round : 0;
      // THE AUTHOR AND ITS KIND, the two halves `iam.ActorFor` records: a bound
      // person's note is written AS THEIR SEAT (kind `human`), so its author is
      // a handle to name; an unbound credential's is its own login.
      const by = typeof p.steered_by === "string" ? p.steered_by : "";
      const kind = typeof p.steered_by_kind === "string" ? p.steered_by_kind : "";
      const launchId = typeof p.launch_id === "string" ? p.launch_id : "";
      const boundary = atStep ? boundaryOf(p.boundary) : "";
      // A READ INSIDE A LAUNCH is drawn on that launch's bar (`run:<launch>`,
      // the span the trace gives a launch), not on a round of the engine's
      // loop, which was parked while the executor worked. A step this build
      // does not know is placed on the launch its record names, and nowhere
      // without one: drawn on a round, it would claim the engine's loop read
      // a note it never saw.
      const inRun =
        boundary === "unknown" ? launchId !== "" : boundary !== "" && READ_AT[boundary].inRun;
      return {
        noteId: String(p.note_id ?? e.id),
        outcome,
        note: String(p.note ?? ""),
        by,
        bySeat: by !== "" && (kind === "human" || kind === "agent"),
        spanId: !atStep
          ? ""
          : inRun
            ? launchId
              ? `run:${launchId}`
              : ""
            : boundary !== "unknown" && phase && round
              ? `${turnId}|${phase}|${iteration}.r${round}`
              : "",
        round,
        phase,
        iteration,
        boundary,
        launchId,
        retold: outcome === "delivered" && p.retold === true,
        at: e.timestamp,
      } satisfies SteerMark;
    });
}

export function Waterfall({
  model,
  phases,
  marks,
  holds,
  agent,
  selected,
  onSelect,
  now,
  turnId,
}: {
  model: Model;
  phases: readonly PhaseRecord[];
  marks: readonly SteerMark[];
  /** Who held the seat's browser, hold by hold (`holds.ts`). */
  holds: TurnHolds;
  /** Whose turn — "Why {agent} called it". */
  agent: string;
  selected: string;
  onSelect: (id: string) => void;
  now: number;
  turnId: string;
}) {
  const { from, to, spans, untimed } = model;
  const open = spans.find((s) => s.id === selected) ?? null;
  // EACH BAR'S BADGE SAYS WHAT BECAME OF THE NOTES AT ITS STEP: read there,
  // taken there and never reaching its reader, handed over there and never confirmed,
  // every one said, where notes with different ends share a step.
  const marked = useMemo(() => {
    const at = new Map<string, string[]>();
    for (const m of marks) {
      if (!m.spanId || m.outcome === "expired" || m.outcome === "unknown") continue;
      const said = at.get(m.spanId) ?? [];
      if (!said.includes(MARKED_AT[m.outcome])) said.push(MARKED_AT[m.outcome]);
      at.set(m.spanId, said);
    }
    return new Map([...at].map(([span, said]) => [span, said.join("; ")]));
  }, [marks]);
  // AND A LAUNCH'S SAYS WHO TOOK THE AGENT'S BROWSER IN IT, each person once.
  const badgeOf = useSeatBadgeOf();
  const held = new Map<string, Set<string>>();
  for (const h of holds.read) {
    const span = `run:${h.launchId}`;
    held.set(span, (held.get(span) ?? new Set<string>()).add(badgeOf(h.person).name));
  }
  // EACH LAUNCH BY ITS PLACE among the turn's, top to bottom, where it has more
  // than one: every lane reads "Launch", so a hold below names its one by count.
  const lanes = [...spans, ...untimed].filter((s) => s.kind === "run");
  const launches = new Map(
    lanes.length > 1
      ? lanes.map((s, i) => [s.id.slice("run:".length), `launch ${i + 1} of ${lanes.length}`])
      : [],
  );
  const headId = useId();
  const rowsRef = useRef<HTMLOListElement>(null);
  const railRef = useRef<HTMLDivElement>(null);
  const detailRef = useRef<HTMLDivElement>(null);

  // THE ONE TAB STOP: the open span's row, else the last row a reader moved
  // to, else the first. A cursor naming a span that is gone (a running turn's
  // placeholder round replaced by its record) falls back the same way.
  const [cursor, setCursor] = useState("");
  const stop = spans.some((s) => s.id === selected)
    ? selected
    : spans.some((s) => s.id === cursor)
      ? cursor
      : (spans[0]?.id ?? "");
  const rowOf = (id: string) =>
    rowsRef.current?.querySelector<HTMLButtonElement>(`[data-span="${CSS.escape(id)}"]`) ?? null;

  // A SPAN A READER OPENED is brought to them when it stacks under the rows —
  // see the file's doc. Only on an OPEN by this page's own rows: a span a
  // link arrived with is where the reader was sent, and scrolling the page
  // away from its header on load would be the page choosing for them.
  const revealing = useRef(false);
  useLayoutEffect(() => {
    if (!open || !revealing.current) return;
    revealing.current = false;
    const detail = detailRef.current;
    const rail = railRef.current;
    if (!detail || !rail) return;
    const stacked = detail.getBoundingClientRect().top >= rail.getBoundingClientRect().bottom - 1;
    if (!stacked) return;
    detail.scrollIntoView({ block: "nearest" });
    detail.focus({ preventScroll: true });
  }, [open]);

  const choose = (id: string) => {
    revealing.current = id !== "";
    onSelect(id);
  };
  // CLOSING RETURNS FOCUS to the row the span was opened from — by Escape or
  // by the detail's own close button, which unmounts under the reader's focus.
  const close = () => {
    const id = selected;
    choose("");
    setCursor(id);
    requestAnimationFrame(() => rowOf(id)?.focus());
  };

  const move = (event: KeyboardEvent<HTMLOListElement>) => {
    const at = spans.findIndex((s) => s.id === stop);
    let next = -1;
    if (event.key === "ArrowDown") next = Math.min(spans.length - 1, at + 1);
    else if (event.key === "ArrowUp") next = Math.max(0, at - 1);
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = spans.length - 1;
    if (next < 0) return;
    event.preventDefault();
    const id = spans[next]!.id;
    setCursor(id);
    rowOf(id)?.focus();
  };

  if (!spans.length && !untimed.length && !marks.length && !holds.read.length && !holds.unread) {
    return <p className="t-caption waterfall-empty">Nothing recorded yet.</p>;
  }

  return (
    <div
      className={cx("trace-timeline", open && "has-detail")}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || !open || event.defaultPrevented) return;
        event.preventDefault();
        event.stopPropagation();
        close();
      }}
    >
      <div
        ref={railRef}
        className="waterfall"
        role="group"
        aria-label="The turn's spans on one clock"
      >
        {spans.length > 0 && (
          <div className="waterfall-body">
            <div className="waterfall-head">
              <span className="waterfall-head-label">Span</span>
              <div className="waterfall-head-axis">
                <TimeAxis from={from} to={to} />
              </div>
            </div>
            <ol
              ref={rowsRef}
              className="waterfall-rows"
              aria-label="Spans. Up and Down move between them, Enter opens one."
              onKeyDown={move}
            >
              {spans.map((s) => (
                <li key={s.id}>
                  <button
                    type="button"
                    className={cx("wf-row", s.id === selected && "selected")}
                    data-kind={s.kind}
                    data-span={s.id}
                    tabIndex={s.id === stop ? 0 : -1}
                    aria-pressed={s.id === selected}
                    title={`${s.label}${s.sub ? ` · ${s.sub}` : ""}: ${
                      s.open
                        ? `running for ${fmtDuration(now - s.start)}`
                        : fmtDuration(s.end - s.start)
                    }`}
                    onFocus={() => setCursor(s.id)}
                    onClick={() => (s.id === selected ? close() : choose(s.id))}
                  >
                    <span
                      className="wf-label"
                      style={{ paddingInlineStart: `calc(${s.depth} * var(--wf-indent))` }}
                    >
                      <span className="wf-name truncate">{s.label}</span>
                      {s.sub && <span className="wf-sub truncate">{s.sub}</span>}
                      {marked.has(s.id) && (
                        <Tag variant="info" size="xs" title={marked.get(s.id)}>
                          note
                        </Tag>
                      )}
                      {held.has(s.id) && (
                        <Tag
                          variant="info"
                          size="xs"
                          className="browser-taken"
                          title={`${listed([...held.get(s.id)!])} took the agent's browser here`}
                        >
                          browser taken
                        </Tag>
                      )}
                    </span>
                    <span className="wf-track">
                      <SpanBar
                        kind={s.kind}
                        left={fraction(s.start, from, to)}
                        width={fraction(s.end, from, to) - fraction(s.start, from, to)}
                        open={s.open}
                        failed={s.failed}
                        selected={s.id === selected}
                      />
                    </span>
                    <span className="wf-dur">
                      {s.open ? fmtElapsed(now - s.start) : fmtDuration(s.end - s.start)}
                    </span>
                  </button>
                </li>
              ))}
            </ol>
            {model.open && (
              <div className="waterfall-now" aria-hidden>
                <span className="waterfall-now-track">
                  <NowLine now={now} from={from} to={to} />
                </span>
              </div>
            )}
          </div>
        )}
        {untimed.length > 0 && (
          <section className="waterfall-untimed" aria-labelledby={`${headId}-untimed`}>
            <h2 className="t-label waterfall-subhead" id={`${headId}-untimed`}>
              Not placed on this clock
            </h2>
            <ul>
              {untimed.map((u) => (
                <li key={u.id} className="t-caption">
                  {KIND_LABEL[u.kind]}: {u.label}
                  {u.sub ? ` · ${u.sub}` : ""}
                </li>
              ))}
            </ul>
          </section>
        )}
        {marks.length > 0 && <Notes marks={marks} />}
        {(holds.read.length > 0 || holds.unread > 0) && (
          <BrowserHolds holds={holds} launches={launches} />
        )}
      </div>
      {open && (
        <SpanDetail
          key={open.id}
          ref={detailRef}
          span={open}
          from={from}
          now={now}
          phases={phases}
          agent={agent}
          turnId={turnId}
          onClose={close}
        />
      )}
    </div>
  );
}

/** The notes people sent this turn, and what became of each. */
function Notes({ marks }: { marks: readonly SteerMark[] }) {
  // A SECTION NAMED BY ITS OWN VISIBLE HEADING. It was a `div` with an
  // `aria-label`, which a screen reader ignores on a generic element — the
  // name announced nothing, and the list had no landmark to be found by.
  const headId = useId();
  // A SEAT BY ITS NAME, as every other attribution here is drawn: the record
  // carries the sender's handle, and "from jane-founder" beside "Jane Founder"
  // everywhere else read as two people.
  const badgeOf = useSeatBadgeOf();
  return (
    <section className="waterfall-notes" aria-labelledby={headId}>
      <h2 className="t-label waterfall-subhead" id={headId}>
        Notes sent to this turn
      </h2>
      <ul>
        {marks.map((m) => (
          <li key={m.noteId} className="steer-mark">
            <Tag variant={m.outcome === "delivered" ? "info" : "warning"} size="sm">
              {m.outcome}
            </Tag>
            <span className="steer-mark-text">
              {endOf(m)}
              {m.by ? ` · from ${m.bySeat ? badgeOf(m.by).name : m.by}` : ""}
              {m.note && <q className="steer-mark-note">{m.note}</q>}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

/**
 * What became of a note, in words, as its record says: where it was read, and
 * that it was told again where a launch's brief told it after a step that never
 * handed it over; that the turn finished first; where it was taken for a
 * reader that never had it; the job it was handed to, which never confirmed
 * it. For an outcome this build cannot name, that this version cannot say,
 * never that the turn finished before reading it.
 */
function endOf(m: SteerMark): string {
  switch (m.outcome) {
    case "delivered":
      return m.retold
        ? `${readAt(m)}, told again after a step that never handed it over`
        : readAt(m);
    case "expired":
      return "the turn finished before it read the note";
    case "missed":
      return takenAt(m);
    case "unconfirmed":
      return `${handedTo(m)}, which never confirmed reading it (its session may hold it)`;
    default:
      return "this version of the dashboard cannot say what became of it";
  }
}

/** The phase a step was in, as the trace labels it, or "" for none. */
function phaseOf(m: SteerMark): string {
  return m.phase ? phaseLabel({ phase: m.phase, iteration: m.iteration }) : "";
}

/**
 * Where a delivered note was read, in words: the round of a phase, the step of
 * the executor in its phase, or — for a step this build cannot name — the turn
 * in that phase, never a round.
 */
function readAt(m: SteerMark): string {
  const phase = phaseOf(m);
  if (m.boundary === "unknown" || m.boundary === "")
    return `read by the turn${phase ? ` in ${phase}` : ""}`;
  const of = phase ? ` of ${phase}` : "";
  if (m.boundary === "round") return `read at round ${m.round}${of}`;
  return `read by the executor${phase ? ` in ${phase},` : ""} ${READ_AT[m.boundary].words}`;
}

/**
 * Where a missed note was taken, in words: at a round of a phase, for the
 * executor at a step of its own, or, for a step this build cannot name, by the
 * turn in that phase; and that its reader never had it. The executor's is said
 * as never reaching it: its hook's serves were answered and all lost, a serve's
 * session proving it absent; a note a serve's session was not shown to hold,
 * or whose every lost serve its harness gave up, is unconfirmed ([handedTo]).
 * A round's, a review's take whose answer was lost, keeps "never handed over".
 * An unknown step's says only what `missed` records, as the badge does: a
 * newer build's step may be one that handed the note over.
 */
function takenAt(m: SteerMark): string {
  const phase = phaseOf(m);
  if (m.boundary === "unknown" || m.boundary === "")
    return `taken by the turn${phase ? ` in ${phase}` : ""}, but it never reached its reader`;
  if (m.boundary === "round")
    return `taken at round ${m.round}${phase ? ` of ${phase}` : ""} but never handed over`;
  return `taken for the executor${phase ? ` in ${phase},` : ""} ${READ_AT[m.boundary].words}, but it never reached it`;
}

/** The job an unconfirmed note was handed to, in words: the executor, at its step. */
function handedTo(m: SteerMark): string {
  const phase = phaseOf(m);
  const step =
    m.boundary === "unknown" || m.boundary === "" ? "" : `, ${READ_AT[m.boundary].words}`;
  return `handed to the executor${phase ? ` in ${phase}` : ""}${step}`;
}

function SpanDetail({
  ref,
  span,
  from,
  now,
  phases,
  agent,
  turnId,
  onClose,
}: {
  /** The box `Waterfall` brings into view and focuses when it stacks. */
  ref: RefObject<HTMLDivElement | null>;
  span: Span;
  from: number;
  now: number;
  phases: readonly PhaseRecord[];
  agent: string;
  turnId: string;
  onClose: () => void;
}) {
  const record = phases.find((p) => p.key === span.phaseKey) ?? null;
  const length = span.open ? Math.max(0, now - span.start) : span.end - span.start;
  const offsets: [string, ReactNode][] = [
    [
      "Starts",
      `+${fmtDuration(Math.max(0, span.start - from))} · ${fmtTime(new Date(span.start).toISOString())}`,
    ],
    [span.open ? "Running for" : "Took", fmtDuration(length)],
  ];
  // THE KIND IS THE EYEBROW ONLY WHERE IT SAYS SOMETHING the title does not:
  // the context span's name IS its kind, and "Context" over "Context" read as
  // a stutter rather than as two facts.
  const kind = KIND_LABEL[span.kind];
  const eyebrow = kind.toLowerCase() === span.label.toLowerCase() ? undefined : kind;
  return (
    <div
      ref={ref}
      className="span-detail"
      tabIndex={-1}
      role="region"
      aria-label={eyebrow ? `${kind}: ${span.label}` : span.label}
    >
      <Card padding="sm">
        <Card.Header
          icon={span.failed ? <CircleAlertGlyph size="sm" /> : <ClockGlyph size="sm" />}
          {...(eyebrow ? { subtitle: eyebrow } : {})}
          actions={
            <Button
              size="small"
              variant="ghost"
              aria-label="Close the span"
              title="Close the span (Escape)"
              leadingIcon={<XGlyph size="sm" />}
              onClick={onClose}
            />
          }
        >
          <Card.Title>{span.label}</Card.Title>
        </Card.Header>
        {/* WHAT IT SAID, ASKED ITS TOOLS AND WAS ANSWERED can repeat an email
            the turn held. */}
        <div className="col gap-3" {...emailWords(record?.emails)}>
          <div className="row gap-2 wrap">
            {span.open && (
              <Tag variant="info" dot>
                running
              </Tag>
            )}
            {span.failed && <Tag variant="danger">failed</Tag>}
            {span.placed && (
              <Tag appearance="outline" title="Start time unknown">
                placed after the model&rsquo;s answer
              </Tag>
            )}
          </div>
          <Facts rows={offsets} />
          {span.kind === "invocation" && record && <InvocationDetail span={span} record={record} />}
          {span.kind === "model" && record && <ModelDetail span={span} record={record} />}
          {span.kind === "tool" && record && (
            <ToolDetail span={span} record={record} agent={agent} />
          )}
          {span.kind === "phase" && record && <PhaseDetail record={record} />}
          {span.kind === "run" && (
            <RunDetail span={span} record={record} turnId={turnId} agent={agent} now={now} />
          )}
        </div>
      </Card>
    </div>
  );
}

/**
 * One harness run: which entry served it, the rounds it made, whether its harness
 * showed them, how it ended and what it spent. The run in flight is on no
 * record yet, and says so.
 */
function InvocationDetail({ span, record }: { span: Span; record: PhaseRecord }) {
  const run = record.invocations.find((r) => r.run === span.invocation);
  if (!run) {
    return (
      <span className="t-caption">
        Still running: what it made and spent lands when its harness exits.
      </span>
    );
  }
  const made = run.firstRound > 0 ? run.lastRound - run.firstRound + 1 : 0;
  return (
    <Facts
      rows={[
        ["Entry", run.providerKey],
        ["Model", run.model],
        ["Ended", outcomeWords(run.outcome).label],
        [
          "Rounds",
          made === 0
            ? "none (it made no model request)"
            : made === 1
              ? `round ${run.firstRound}`
              : `rounds ${run.firstRound}–${run.lastRound}`,
        ],
        [
          "Requests",
          run.requestsObserved ? "" : "not shown by its harness, so the whole run is one round",
        ],
        [
          "Tokens",
          run.inputTokens + run.outputTokens > 0
            ? `${fmtCount(run.inputTokens)} in · ${fmtCount(run.outputTokens)} out`
            : "",
        ],
        ["Tool calls", String(run.toolCalls)],
      ]}
    />
  );
}

function ModelDetail({ span, record }: { span: Span; record: PhaseRecord }) {
  const timed = record.timedRounds.find((r) => r.round === span.round);
  const said = rounds(record.tools, record.narration).find((r) => r.round === span.round);
  const words = said?.content.trim() ?? "";
  const run = record.invocations.find((r) => r.run === span.invocation);
  return (
    <>
      <Facts
        rows={[
          ["Harness run", span.invocation > 0 ? String(span.invocation) : ""],
          [
            "Timed",
            run && !run.requestsObserved
              ? "its harness showed no requests, so this round is the whole run"
              : "",
          ],
          [
            "Ended",
            timed?.stopReason === "cap"
              ? "the harness’s own turn cap ended its run here, with the model still working"
              : "",
          ],
          ["Model", timed?.model || record.model],
          [
            "Tokens",
            timed ? `${fmtCount(timed.inputTokens)} in · ${fmtCount(timed.outputTokens)} out` : "",
          ],
          [
            "Cache",
            timed && timed.cacheReadTokens > 0
              ? `${fmtCount(timed.cacheReadTokens)} read from cache`
              : "",
          ],
          ["Tool calls", timed ? String(timed.toolCalls) : ""],
        ]}
      />
      {words && (
        <div className="col gap-1">
          <span className="t-label">What it said</span>
          <p className="span-words">{words}</p>
        </div>
      )}
    </>
  );
}

function ToolDetail({ span, record, agent }: { span: Span; record: PhaseRecord; agent: string }) {
  const call = span.toolIndex >= 0 ? record.tools[span.toolIndex] : undefined;
  const round = rounds(record.tools, record.narration, null, record.runningCalls).find(
    (r) => r.round === span.round,
  );
  // Asked for: the calls that answered and the ones still running alike — and
  // the calls a collected executor's record counts without listing, which are
  // its one round's too, as its Model detail counts them. A host phase's
  // record counts the calls it drops by tool alone, across its rounds, so no
  // one round's figure can claim them: the card says them.
  const asked =
    (round?.tools.length ?? 0) +
    (round?.running.length ?? 0) +
    (record.harness ? record.callsElided : 0);
  const why = round?.content.trim() ?? "";
  // THE CALL THIS SPAN IS, by its own index: a round runs its calls side by
  // side, so its round alone no longer says which one is running.
  const running = !call && span.runningIndex >= 0 ? record.runningCalls[span.runningIndex] : null;
  // A SEALED CALL'S `{}` IS NOT WHAT IT SENT: a call held for a person's
  // approval, and the one they approved, keep their arguments sealed on the
  // run's row and on no record, and the approved one's result went to the run
  // sealed. Said as the execute card and the executors board say it, never
  // drawn as a call made with nothing that returned nothing. And a call whose
  // arguments are not known says so, and why, in their place, by the same rule.
  const input = call ? argumentsInPlace(call) || call.args : running?.arguments || "";
  const output = call?.result || (call?.approved ? SEALED_RESULT : "");
  return (
    <>
      <Facts
        rows={[
          [
            "Origin",
            call?.origin === "builtin"
              ? "built in"
              : call?.server
                ? `MCP · ${call.server}`
                : (call?.origin ?? ""),
          ],
          ["Round", String(span.round)],
        ]}
      />
      <div className="col gap-1">
        <span className="t-label">Why {agent || "the agent"} called it</span>
        {why ? (
          <>
            <p className="span-words">{why}</p>
            <span className="t-caption">
              from round {span.round}
              {asked > 1 ? ` · this round asked for ${asked} calls` : ""}
            </span>
          </>
        ) : (
          <span className="t-caption">Round {span.round} said nothing before this call.</span>
        )}
      </div>
      {input && <span className="t-label">Input</span>}
      {/* HALF THE RECORD CEILING EACH, derived from the one the shell declares
          (`--record-ceiling`, frame.css) rather than restated: Input and
          Output are read as a pair, so both fit on one screen together. */}
      {input && (
        <CodeBlock
          plain
          selectable
          copyable={false}
          maxHeight="calc(var(--record-ceiling) / 2)"
          label="Input"
          code={input}
        />
      )}
      {call ? (
        output ? (
          <>
            <span className="t-label">Output</span>
            <CodeBlock
              plain
              selectable
              copyable={false}
              maxHeight="calc(var(--record-ceiling) / 2)"
              label="Output"
              code={output}
            />
          </>
        ) : (
          <span className="t-caption">The call returned nothing.</span>
        )
      ) : (
        <span className="t-caption">Still running.</span>
      )}
    </>
  );
}

function PhaseDetail({ record }: { record: PhaseRecord }) {
  return (
    <Facts
      rows={[
        ["Model", record.model],
        ["Rounds", record.roundsUsed > 0 ? String(record.roundsUsed) : ""],
        [
          "Tokens",
          record.totalTokens > 0
            ? `${fmtCount(record.inputTokens)} in · ${fmtCount(record.outputTokens)} out`
            : "",
        ],
        ["Decided", record.decision],
        ["Error", record.error],
      ]}
    />
  );
}

/**
 * A launch: its box's facts, and while it is out its live output, then its
 * browser where it has one, watched while the span is open and seen; once
 * collected, its record's transcript.
 */
function RunDetail({
  span,
  record,
  turnId,
  agent,
  now,
}: {
  span: Span;
  record: PhaseRecord | null;
  turnId: string;
  agent: string;
  now: number;
}) {
  const browser = useBrowserWatch(turnId, span.launchId, {
    enabled: span.open && span.launchId !== "" && span.browser !== null,
    running: span.open,
    row: false,
  });
  return (
    <>
      <Facts
        rows={[
          ["Harness", span.sub],
          ["Box", record?.sandboxId ? <InlineCode>{record.sandboxId}</InlineCode> : ""],
          ["Launch", span.launchId ? <InlineCode>{span.launchId}</InlineCode> : ""],
          ["Delivered", record ? deliveredLine(record) : ""],
          ["Tokens", record && record.totalTokens > 0 ? fmtCount(record.totalTokens) : ""],
        ]}
      />
      {span.open && span.launchId ? (
        <>
          <LiveOutput turnId={turnId} launchId={span.launchId} now={now} />
          {span.browser !== null && <BrowserPanel watch={browser} agent={agent} />}
        </>
      ) : span.open ? (
        <NoJobCaption />
      ) : record?.transcript ? (
        <ActivityLog label="What the executor did" text={record.transcript} />
      ) : (
        <span className="t-caption">The launch&rsquo;s record carries no transcript.</span>
      )}
    </>
  );
}

/**
 * What stands where an executor's live output would, when its announcement
 * names no launch to ask for: the Timeline's span detail and a parked turn's
 * Transcript say it in the same words.
 */
export function NoJobCaption() {
  return (
    <span className="t-caption">
      No live output. It appears on the launch&rsquo;s record when collected.
    </span>
  );
}

/**
 * An executor's live output from its box, asked of the node that owns it every
 * [EXECUTOR_TAIL_POLL_MS] for as long as this is mounted — which is as long as
 * a reader has the span (or the executor's page) open and the launch has not
 * stopped.
 *
 * It HOLDS what it has been sent, up to what the launch's record will hold, and
 * is sent only what it lacks (`lib/useLiveTail.ts`). It FOLLOWS THE END — the
 * newest line is the one that answers "what is it doing now" — unless the
 * reader has scrolled up, in which case the text they are reading stays where
 * it is. And it says what it does not hold, from the answer and from what it
 * dropped, rather than spelling a bound of its own. The transcript reads as
 * calls and words ([ActivityLog]); an error stream stays the text it is.
 *
 * A `replaced` answer is reported through `onReplaced`, for a screen that names
 * the launch by the executor's current one: the executor's page reads the board
 * again and follows the new launch.
 */
export function LiveOutput({
  turnId,
  launchId,
  now,
  onReplaced,
}: {
  turnId: string;
  launchId: string;
  now: number;
  onReplaced?: () => void;
}) {
  const tail = useLiveTail(turnId, launchId);
  const answer = tail.answer;
  const replaced = answer?.outcome === "not_running" && answer.status === "replaced";
  useEffect(() => {
    if (replaced) onReplaced?.();
  }, [replaced, onReplaced]);

  const frame = useRef<HTMLDivElement>(null);
  const following = useRef(true);
  // The block is drawn once there is text; its scroll is listened to from then.
  const showing = tail.text !== "";
  const out = answer?.output;
  const stderr = tail.source === "stderr";
  // THE READER'S SCROLL DECIDES. At the bottom (within a line of it), the
  // block follows the end; anywhere else, it stays where they put it.
  useEffect(() => {
    const pre = frame.current?.querySelector("pre");
    if (!pre) return;
    const onScroll = () => {
      following.current = pre.scrollHeight - pre.scrollTop - pre.clientHeight < FOLLOW_SLACK_PX;
    };
    pre.addEventListener("scroll", onScroll);
    return () => pre.removeEventListener("scroll", onScroll);
  }, [showing, stderr]);
  useLayoutEffect(() => {
    const pre = frame.current?.querySelector("pre");
    if (pre && following.current) pre.scrollTop = pre.scrollHeight;
  }, [tail.text]);

  let notice: ReactNode = null;
  // A FAILED READ IS TOLD IN THE ENGINE'S WORDS (`QueryState`, every screen's
  // one reading of a failure): its sentence for what happened and whether
  // waiting changes it. It printed the code, so a person read "unavailable"
  // or "query_failed" and nothing they could act on. What the view holds stays
  // under it, stamped with when it was read.
  if (tail.error) {
    notice = <QueryState error={tail.error} refusal={tail.refusal} loading={false} />;
  } else if (!answer) {
    notice = <span className="t-caption">Asking the node that runs it…</span>;
  } else if (answer.outcome === "host_silent") {
    notice = <Callout variant="warning">{`${answer.node} didn’t answer. Retrying.`}</Callout>;
  } else if (answer.outcome === "launching") {
    notice = <span className="t-caption">Setting up. Output appears when the agent starts.</span>;
  } else if (answer.outcome === "box_paused") {
    notice = (
      <span className="t-caption">Finished. Output appears on the launch&rsquo;s record.</span>
    );
  } else if (answer.outcome === "box_gone") {
    notice = (
      <span className="t-caption">
        The executor&rsquo;s box is gone, so no more output will come from this launch. Its record
        will say what happens next.
      </span>
    );
  } else if (answer.outcome === "not_running") {
    notice = (
      <span className="t-caption">
        {answer.status === "awaiting_clarification" || answer.status === "reseed"
          ? "Waiting for an answer."
          : replaced
            ? "A later launch of the executor replaced this one."
            : "Stopped. Output appears on its record."}
      </span>
    );
  } else if (tail.text === "") {
    notice = <span className="t-caption">No output yet.</span>;
  }
  // WHAT IS ANNOUNCED IS THE OUTCOME, never the output. The whole block was a
  // polite live region, re-rendered every poll: the "read 4s ago" caption,
  // each new line of output and the busy flag changed every three seconds, so
  // a screen reader read the clock and the transcript aloud for as long as
  // the span stayed open. Only a change of STATE — the host went silent, the
  // executor stopped, it is showing output again — is news; the output itself is
  // there to be read at the reader's own pace.
  const state = liveState(answer, !!tail.error);
  const holding = holdingLine(tail);
  const caption = out && (
    <>
      {holding ? `${holding} · ` : ""}read {ago(out.as_of, now)}
      {answer?.node ? ` on ${answer.node}` : ""}
      {out.finished ? " · finished, waiting to be collected" : ""}
    </>
  );
  return (
    // ALWAYS KEPT FROM ASK CREWLET'S OUTLINE: the answer says nothing of what
    // its run holds, and a run can take in an email between two reads. The
    // assistant reads a run's output by its own question, which decides that.
    <div className="col gap-2 live-output" {...emailWords(true)}>
      {showing && !stderr ? (
        <ActivityLog
          label="Live output"
          text={tail.text}
          live={!tail.final && !out?.finished}
          base={tail.dropped}
          caption={caption}
        />
      ) : (
        <span className="row gap-2 baseline">
          <SquareTerminalGlyph size="sm" />
          <span className="t-label">Live output</span>
          {caption && <span className="t-caption">{caption}</span>}
        </span>
      )}
      <span className="sr-only" role="status">
        {state}
      </span>
      {notice}
      {showing && stderr && (
        <div ref={frame}>
          <CodeBlock
            plain
            selectable
            copyable
            label="Live output (its error stream)"
            code={tail.text}
          />
        </div>
      )}
      {tail.held > 0 && !tail.final && (
        <span className="t-caption">{fmtBytes(tail.held)} more held until it can be redacted.</span>
      )}
      {!tail.final && (
        <span className="t-caption">Refreshes every {fmtDuration(EXECUTOR_TAIL_POLL_MS)}.</span>
      )}
    </div>
  );
}

/** How near the bottom a reader's scroll counts as following the end, in px —
 *  about a line, so a block that grew by one line under a reader at the bottom
 *  still reads as one they were following. */
const FOLLOW_SLACK_PX = 24;

/**
 * What the view holds, said when it is not the whole of what the executor wrote —
 * from the answer's own bound and the view's own count, never a figure spelled
 * here — and that the host's reading is catching up, while it is.
 */
export function holdingLine(view: LiveView): string {
  const parts: string[] = [];
  if (view.behind > 0) parts.push(`catching up, ${fmtBytes(view.behind)} not read yet`);
  if (view.dropped > 0) {
    parts.push(
      `the last ${fmtBytes(utf8Bytes(view.text))} held; ${fmtBytes(view.dropped)} earlier not held here`,
    );
  }
  return parts.join("; ");
}

/**
 * The one sentence a screen reader is told about a live tail: which STATE it
 * is in. It changes only when the state does, so a live region holding it
 * speaks once per change rather than once per poll.
 */
export function liveState(answer: ExecutorTailAnswer | null | undefined, failed: boolean): string {
  if (!answer)
    return failed ? "The executor's output could not be read." : "Asking the node that runs it.";
  switch (answer.outcome) {
    case "host_silent":
      return "The node that runs it did not answer.";
    case "launching":
      return "The launch is being set up.";
    case "box_paused":
      return "The executor's box is paused; its launch has finished.";
    case "box_gone":
      return "The executor's box is gone.";
    case "not_running":
      return "The executor is no longer running.";
    default:
      return !answer.output || answer.output.source === "none"
        ? "The executor has not written anything yet."
        : answer.output.finished
          ? "The launch finished; its output is shown."
          : "Showing the executor's live output.";
  }
}
