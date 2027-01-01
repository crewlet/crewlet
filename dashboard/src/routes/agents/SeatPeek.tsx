/**
 * One seat, beside the chart or the list it was opened from.
 *
 * # What a peek answers
 *
 * "Who is this, and what is it doing right now?" — the state card first (the
 * engine's state line, how long the turn has run, which turn on its task and
 * which round of how many), then the handful of facts a reader asks next:
 * who it reports to, which model it runs on and which one is serving the call
 * in flight, each capped budget window, which node holds it, how much work it
 * holds, where its tools come from, and what it is for — and for a HUMAN
 * seat, who holds it. Everything else is the profile's, one press away.
 *
 * # A human seat says who holds it, and is filled from here
 *
 * The identity directory binds a person to a human seat, and every person
 * comes from one, so a human seat's peek says what holds it — its holder and
 * their stage, the open invitation that names it (an admin's to see), or that
 * it is vacant — and, for an admin, offers what the seat's card menu and
 * its page offer: Invite and Create on a vacant seat, Cancel invitation on an
 * invited one. On a phone, whose chart is rows with no card menu, this is
 * where those gestures are.
 *
 * # At most three questions, one directory read, and none a reader will be refused
 *
 * The seat, its state, its model chain and tool sources, and its budget
 * windows all arrive with the org projection and the `agents` push, so they
 * cost nothing. What does cost a read:
 *
 *   * `work_workload`: the seat's open work and its load, the items in
 *     progress that want it now (ADR-0162), for a reader holding Worklet;
 *   * `fleet`: which node holds the seat and since when, on Admin, so it
 *     is asked only of an admin; every
 *     other reader is told what the health push says (`heldBy`: this node, by
 *     name, or another),
 *     exactly as the profile's Setup card tells them, rather than being sent
 *     a refusal to draw or told a fact already on their screen is withheld;
 *   * `work_item_turns`: which turn this is on its task ("Turn 2"), asked
 *     only while the seat is working on one, of a Worklet holder.
 *
 * And for a HUMAN seat, one REST read of the directory (`GET /iam/seats`),
 * which every signed-in reader is answered (masked per reader), and never for
 * an agent's seat, whose holder is the engine.
 *
 * The company document is NOT read: the model chain a turn resolves is on the
 * org projection for an admin — the one who could read the document — and
 * everybody else is told which access shows it
 * ([resolvedAbsence]), so a per-peek read of the whole guarded configuration
 * (on every `[`/`]` step through a list) would buy nothing.
 *
 * # Watch live, from the chart in two presses
 *
 * While the seat is working the state card ends with "Watch live" — the turn's
 * watch link, its Transcript with the phase it is on open. In the card, not on
 * the chart: a chart card is a tree item, and a link inside a tree item is a
 * control nested in a control, which neither a keyboard nor a screen reader
 * can reach as itself. So it is the chart's card, then this link.
 *
 * # Message writes to the seat, as on its page
 *
 * Where the company runs the engine's own chat and the reader holds it,
 * Message opens a direct conversation with the seat, in the room the two of
 * them share, and the footer's More offers "Ask as a task" for a question the
 * seat owes an answer on. Elsewhere Message is that ask: the one New task
 * sheet with the seat as assignee and `ask` set, whose answer lands in the
 * asker's Inbox (`lib/seatMessage.ts`). On the reader's own seat each is
 * held, by the control itself, exactly as on the seat's page.
 *
 * # Your own seat points at your Account
 *
 * The chart is where a person finds themselves first, so the peek of their own
 * seat carries the profile's **Your account** card (`seat/shared.tsx`): the
 * seat is the company's page about a place, and how the person in it signs in
 * is theirs, at `#/account`. No other seat draws it.
 */

import { useServicesRun, useServicesAsk } from "~/lib/services.ts";
import { useMemo } from "react";
import {
  Button,
  Callout,
  EmptyState,
  EmptyValue,
  InlineCode,
  ListOverflow,
  Menu,
  Meter,
  shownBeforeOverflow,
  Skeleton,
  StatusDot,
  Tag,
} from "@crewlethq/ui";
import { EllipsisGlyph, UserGlyph } from "@crewlethq/icons/glyphs";
import { pathOf } from "~/app/frame/objects.ts";
import { href } from "~/app/router.tsx";
import { AnswerRunButton } from "~/components/answers.tsx";
import { AssignToSeatButton, MessageSeatButton } from "~/components/writes.tsx";
import { useSeatMessage } from "~/lib/seatMessage.ts";
import { SeatControlButtons, SeatRemedy, useSeatControls } from "~/components/seatControls.tsx";
import { PAUSE_NOTE_WORDS, useLiveOrg, withWord } from "~/lib/seatLive.ts";
import { useAskTaskEntry } from "./AskTask.tsx";
import { useNow } from "~/lib/clock.ts";
import { fmtCount, fmtElapsed, fmtMinute, fmtTime, plural, readerDay } from "~/lib/format.ts";
import { workloadWords } from "~/lib/flow.ts";
import { useAgents, useEngineHealth, useOrg } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useViewer } from "~/lib/viewer.ts";
import { WORKLET, accessNames } from "~/lib/access.ts";
import { RunQuestionNotice } from "~/components/RunQuestion.tsx";
import { useHumanSeats } from "~/lib/directory.ts";
import {
  canManagePeople,
  SEAT_GESTURE_WORDS,
  useSeatGesture,
  seatGestures,
} from "~/components/people.tsx";
import type { HumanSeat } from "~/contract/identity.ts";
import {
  activityOf,
  failureWords,
  handleLabel,
  heldBy,
  indexOrg,
  liveRowFor,
  nameOfIn,
  NO_MANAGER,
  questionWaits,
  resolvedAbsence,
  resolvedWithheld,
  roundOf,
  seatPath,
  stateLine,
  statusOf,
  toneOf,
  type Seat,
} from "~/lib/seats.ts";
import { unitPath } from "~/lib/orgchart.ts";
import { answersAddress, turnAddress } from "~/lib/work.ts";
import type { AgentRow, BudgetWindow, LiveCall, LiveTurn } from "~/protocol/types.ts";
import { useRuns } from "~/lib/runs.ts";
import { runStanding } from "~/lib/runStanding.ts";
import { callOf, stuckTurnOf, turnOf } from "~/lib/seatturn.ts";
import { turnIdOf, watchHref } from "~/lib/turns.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { PERIOD_WORDS } from "~/lib/budget.ts";
import { renderInline } from "~/lib/markdown.ts";
import { companyCeilings, seatRun } from "./seat/profile.ts";
import { YourAccount } from "./seat/shared.tsx";
import { TOOL_NOUN } from "~/lib/listNouns.ts";

/** How many tool sources the peek names before "+n". */
const TOOL_CHIPS = 3;

/** A tool source as the peek's chips draw it. */
const toolTag = (t: string) => (
  <Tag key={t} size="xs" appearance="outline">
    {toolSourceLabel(t)}
  </Tag>
);

/** A tool source in the words a reader uses: `mcp:sentry` is "sentry". */
export function toolSourceLabel(source: string): string {
  if (source === "builtin") return "Built-in";
  return source.startsWith("mcp:") ? source.slice(4) : source;
}

/**
 * The label and figure of one capped window: "Budget this week" and
 * "630k of 1M · resets Mon 00:00".
 */
export function budgetLine(w: BudgetWindow): { label: string; figure: string } {
  return {
    label: `Budget ${PERIOD_WORDS[w.period]}`,
    figure: `${fmtCount(w.used)} of ${fmtCount(w.limit ?? 0)} · resets ${fmtMinute(w.resets_at)}`,
  };
}

/**
 * Which turn this is on the task it is charged to, from the task's own turn
 * list (newest first): the running turn's own ordinal once a segment of it is
 * recorded (its executor parks the turn and resumes it), else the one after
 * the newest recorded — the running turn is written when it ends. Null when
 * the list is not in hand.
 */
export function turnOrdinal(
  turnId: string,
  newest: { turn_id: string; ordinal: number } | undefined,
  answered: boolean,
): number | null {
  if (!answered) return null;
  if (!newest) return 1;
  if (newest.turn_id === turnId) return newest.ordinal || null;
  return newest.ordinal + 1;
}

/** "Turn 2 · round 2 of 4". The phase is the state line's: said here too, it was said twice. */
function turnFacts(
  turn: LiveTurn | null | undefined,
  call: LiveCall | null | undefined,
  ordinal: number | null,
): string {
  const parts: string[] = [];
  if (ordinal) parts.push(`Turn ${ordinal}`);
  // ONE-BASED, through the one reading every running-turn row shares
  // (`lib/turnsteps.ts`): `round_num` is the ZERO-based round in flight, and
  // read raw it named a round one lower than the stepper on the profile the
  // peek opens.
  const round = roundOf(call);
  if (round > 0) {
    parts.push(call?.max_rounds ? `round ${round} of ${call.max_rounds}` : `round ${round}`);
  }
  return parts.join(" · ");
}

export function SeatPeek({ handle }: { handle: string }) {
  const org = useOrg();
  const agents = useAgents();
  const index = useMemo(() => indexOrg(org), [org]);
  const seat = index.byHandle.get(handle) ?? index.byName.get(handle);
  // BEFORE THE ORG HAS ARRIVED nothing can be said about the seat, least of all that it is not there.
  if (!seat && org === null) return <Skeleton variant="text" rows={6} label="Loading the seat" />;
  if (!seat) {
    // NOT AN EMPTY RAIL. A `peek=seat:` reaches this from a pasted or
    // hand-edited URL as often as from a card, so the honest answer names the
    // handle that resolved to nothing rather than a header over no seat.
    return (
      <EmptyState
        size="compact"
        icon={<UserGlyph size={32} />}
        title={`No seat called “${handle}”`}
        description="It may have been renamed or removed."
      />
    );
  }
  return <SeatPeekBody seat={seat} agent={liveRowFor(agents, seat)} nameOf={nameOfIn(index)} />;
}

function SeatPeekBody({
  seat,
  agent,
  nameOf,
}: {
  seat: Seat;
  agent: AgentRow | undefined;
  nameOf: (key: string) => string;
}) {
  const now = useNow();
  const viewer = useViewer();
  const org = useOrg();
  const health = useEngineHealth();
  // THE SEAT'S RUN AS EVERY SCREEN FOLDS IT (`lib/runs.ts`): the durable row
  // first, which says whether the question waits on this reader and whether
  // they may answer it, and wins over a push that has not caught up.
  const shared = seatRun(useRuns().runs, seat);
  const human = seat.kind === "human";
  const state = human ? undefined : activityOf(agent);
  const status = human ? undefined : statusOf(state);
  const turn = turnOf(agent);
  const call = callOf(agent);
  const unclosed = human ? "" : stuckTurnOf(agent);
  const ref = call?.work_item?.key ? call.work_item : (turn?.work_item ?? null);
  // ASKED FOR BY ITS ADDRESS ([turnAddress]): a key another task claimed first
  // would number this turn on the claimant's list.
  const item = ref?.key ? turnAddress(ref) : "";

  // THE THREE READS — see the file's doc.
  // WORKLET'S TWO, asked only of a company running Worklet.
  const runs = useServicesRun();
  const ask = useServicesAsk();
  const workload = useQuery("work_workload", undefined, {
    enabled: viewer.worklet && runs.tracker,
    pollMs: 60_000,
  });
  // THE FLEET'S LEASES ARE THE DEPLOYMENT'S, read on Admin: asked only of an
  // admin, and everybody else is told what the health push says.
  const fleet = useQuery("fleet", undefined, { enabled: viewer.admin, pollMs: 60_000 });
  const turns = useQuery(
    "work_item_turns",
    { id: item, limit: 1 },
    { enabled: viewer.worklet && ask.tracker && state === "working" && item !== "" },
  );

  const ordinal =
    turn && item
      ? turnOrdinal(
          turn.turn_id,
          turns.data?.turns?.[0],
          !!turns.data && answersAddress(item, turns.data.item, turns.data.key),
        )
      : null;
  const started = turn?.started_at ?? call?.started_at;
  const elapsed = started ? now - Date.parse(started) : null;
  const facts = turnFacts(turn, call, ordinal);
  const load = workload.data?.rows?.find((r) => r.handle === seat.handle);
  const lease = fleet.data?.seats?.find((s) => s.handle === seat.handle);
  const windows = agent?.budget?.windows ?? [];
  const chain = seat.raw.llm?.["execute"] ?? [];
  const tools = seat.raw.tool_sources ?? [];
  const sandbox = shared;
  const standing = sandbox ? runStanding(sandbox, nameOf) : null;
  const absent = resolvedAbsence(viewer);
  const place = unitPath(seat.unit);
  // WHO HOLDS A HUMAN SEAT — the directory read, see the file's doc.
  const readsDirectory = human && !viewer.asking && !viewer.anonymous;
  const directory = useHumanSeats(readsDirectory);
  const holding = directory.data?.find((row) => row.handle === seat.handle);
  const gestures = canManagePeople(viewer.grants) ? seatGestures(holding) : [];
  // ABOUT THE SEAT AS IT WAS WHEN THE GESTURE STARTED, and held by the peek
  // itself so the dialog outlives what the write does to the listing.
  const seatGesture = useSeatGesture(viewer.grants);
  // ITS CONTROLS, as on its row and its page: the engine's own, for whoever it admits.
  const live = useLiveOrg().live.get(seat.handle);
  const controls = useSeatControls();
  const askEntry = useAskTaskEntry(seat.handle);
  const message = useSeatMessage(seat.handle);

  return (
    <div className="seat-peek">
      <header className="seat-peek-head">
        <SeatAvatar
          name={seat.name}
          size="lg"
          kind={human ? "human" : "agent"}
          avatar={seat.avatar}
          status={status}
          decorative
        />
        <div className="seat-peek-who">
          <h2 className="seat-peek-name">{seat.name}</h2>
          <span className="seat-peek-sub">
            {[seat.title, handleLabel(seat.handle), place || "Above every unit"]
              .filter(Boolean)
              .join(" · ")}
          </span>
        </div>
      </header>

      {/* THE STATE CARD: the engine's line, how long, and which turn and
          round. Tinted by the state, which is the one hue a seat carries. */}
      <section className="seat-peek-state" data-state={state ?? "human"} aria-label="Doing now">
        <span className="seat-peek-line">
          <StatusDot tone={human ? "neutral" : toneOf(state)} pulse={state === "working"} />
          <span>
            {/* THE ROW'S WORD FIRST: a working row reads "Working", and its
                panel read only "Executing", two words for one state. Said
                once where the line already starts with it ([withWord]). */}
            {state === "working" && live
              ? withWord(live.word, stateLine(agent, { now, seat, nameOf }))
              : stateLine(agent, { now, seat, nameOf })}
            {state === "working" && elapsed !== null && ` · ${fmtElapsed(elapsed)}`}
          </span>
        </span>
        {state === "working" && facts && <span className="seat-peek-facts">{facts}</span>}
        {state === "working" && turnIdOf(agent) && (
          <a className="t-link seat-peek-watch" href={watchHref(turnIdOf(agent))}>
            Watch live
          </a>
        )}
        {unclosed && (
          <a className="t-link seat-peek-watch" href={href(pathOf({ kind: "run", id: unclosed }))}>
            Open the run that isn't closed
          </a>
        )}
      </section>

      {/* YOUR OWN SEAT POINTS AT YOUR OWN ACCOUNT, as its page does: the
          chart is where a person finds themselves first, and the peek is
          what it opens. Nothing on anybody else's seat. */}
      <YourAccount handle={seat.handle} />

      {/* WHAT IS WRONG, AND WHAT THE READER MAY DO ABOUT IT: its problems,
          a pause it has not reached yet, the remedy a spent budget asks for,
          and Pause or Resume, Pause and stop and Steer. */}
      {live && !human && (
        <div className="seat-peek-controls" role="group" aria-label={`Control ${seat.name}`}>
          {(live.problems.length > 0 || live.pauseNote) && (
            <span className="seat-peek-problems">
              {live.pauseNote && (
                <Tag size="sm" title={PAUSE_NOTE_WORDS[live.pauseNote].sentence}>
                  {PAUSE_NOTE_WORDS[live.pauseNote].tag}
                </Tag>
              )}
              {live.problems.map((p) => (
                <Tag key={p.key} variant={p.tone} size="sm" title={p.sentence}>
                  {p.tag}
                </Tag>
              ))}
            </span>
          )}
          <span className="seat-peek-control-row">
            {!live.ask && <SeatRemedy s={live} />}
            <SeatControlButtons s={live} controls={controls} labelled />
          </span>
        </div>
      )}
      {agent?.last_error && (
        <Callout variant="danger">{failureWords(agent.last_error.kind).sentence}</Callout>
      )}
      {sandbox && standing && questionWaits(sandbox) && (
        // THE ONE THING A READER CAN ACT ON from here: an executor parked on
        // a question holds the seat until somebody answers it, so the answer
        // is beside the question (a held call's Allow and Deny included) for
        // a reader the engine says may give it, and whom it waits on is said
        // where that is somebody else.
        <Callout
          variant="warning"
          action={standing.answers ? <AnswerRunButton run={sandbox} seat={seat.name} /> : undefined}
        >
          {!standing.needs && <strong>{standing.word}. </strong>}
          {sandbox.held_call ? (
            <>
              This seat's executor asks to call <code>{sandbox.held_call.tool}</code> on{" "}
              {sandbox.held_call.server}.
            </>
          ) : (
            <>
              This seat's executor is waiting on a question:{" "}
              <RunQuestionNotice
                question={sandbox.question}
                empty="(no question recorded)"
                emails={sandbox.emails}
              />
            </>
          )}
        </Callout>
      )}

      <dl className="seat-peek-facts-grid">
        <dt>Reports to</dt>
        <dd>
          {seat.manager ? (
            <a className="seat-peek-person" href={href(seatPath(seat.manager))}>
              <SeatAvatar
                name={seat.manager.name}
                size="xs"
                kind={seat.manager.kind === "human" ? "human" : "agent"}
                avatar={seat.manager.avatar}
                decorative
              />
              {seat.manager.name}
            </a>
          ) : (
            // THE TABLE'S WORDS for the same fact, so the row and its panel agree.
            NO_MANAGER
          )}
        </dd>

        {!human && (
          <>
            <dt>Model</dt>
            <dd>
              {chain.length ? (
                <span>
                  <span className="mono">{chain[0]}</span>
                  {chain.length > 1 && (
                    <span className="muted"> +{plural(chain.length - 1, "fallback")}</span>
                  )}
                  {call?.model && (
                    <span className="seat-peek-serving">serving now: {call.model}</span>
                  )}
                </span>
              ) : absent === "none" ? (
                <EmptyValue label="No provider configured" />
              ) : absent === "withheld" ? (
                <span className="muted">{resolvedWithheld()}</span>
              ) : (
                <EmptyValue label="Not reported yet" />
              )}
            </dd>

            {windows.length ? (
              windows.map((w) => {
                const line = budgetLine(w);
                return (
                  <BudgetFact key={w.period} window={w} label={line.label} figure={line.figure} />
                );
              })
            ) : (
              <>
                <dt>Budget</dt>
                <dd>
                  {/* THE COMPANY'S CEILINGS BIND EVERY SEAT, so a seat with
                      none of its own is capped by those where there are any. */}
                  {companyCeilings(org?.token_budget)
                    ? `No seat budget; ${companyCeilings(org?.token_budget)}`
                    : "No budget"}
                </dd>
              </>
            )}

            <dt>Running on</dt>
            <dd>
              {!viewer.admin ? (
                // WHAT THE PUBLIC PUSH SAYS, as the profile says it: this
                // node by name, or another — never which peer, which is the
                // operator's fleet read.
                <span className="muted">{heldBy(seat.handle, agent, health)}</span>
              ) : lease ? (
                <span className="seat-peek-node">
                  <StatusDot tone="success" />
                  {lease.node}
                  {` · since ${sinceWords(lease.acquired_at, now)}`}
                </span>
              ) : fleet.data ? (
                "No node holds it"
              ) : (
                <EmptyValue label="Reading the fleet" />
              )}
            </dd>
          </>
        )}

        {readsDirectory && (
          <>
            <dt>Held by</dt>
            <dd>
              {holding ? (
                <HeldBy row={holding} />
              ) : directory.error ? (
                <EmptyValue label="The identity directory did not answer" />
              ) : directory.data ? (
                <EmptyValue label="Not in this node's directory yet" />
              ) : (
                <EmptyValue label="Reading the directory" />
              )}
            </dd>
          </>
        )}

        {/* WORKLET'S OPEN TASKS, drawn only where the company runs it. */}
        {runs.tracker && (
          <>
            <dt>Open work</dt>
            <dd>
              {viewer.loading ? (
                <EmptyValue label="Checking your access" />
              ) : !viewer.worklet ? (
                // NOT ASKED: the open work is Worklet's, and a reader without
                // it is told what would show it rather than a refusal.
                <EmptyValue label={`Needs ${accessNames([WORKLET])} access`} />
              ) : workload.error ? (
                <EmptyValue label="The tracker did not answer" />
              ) : !workload.data ? (
                <EmptyValue label="Reading the tracker" />
              ) : load && load.open > 0 ? (
                <a className="t-link" href={href(["worklet", "tasks"], { assignee: seat.handle })}>
                  {[
                    plural(load.open, "task"),
                    ...workloadWords(load),
                    ...(load.blocked > 0 ? [`${load.blocked} blocked`] : []),
                    ...(load.overdue > 0 ? [`${load.overdue} overdue`] : []),
                  ].join(" · ")}
                </a>
              ) : (
                "Nothing open"
              )}
            </dd>
          </>
        )}

        {!human && tools.length > 0 && (
          <>
            <dt>Tools</dt>
            <dd className="seat-peek-tools">
              {tools.slice(0, shownBeforeOverflow(tools.length, TOOL_CHIPS)).map(toolTag)}
              {tools.length > shownBeforeOverflow(tools.length, TOOL_CHIPS) && (
                <ListOverflow
                  size="xs"
                  noun={TOOL_NOUN}
                  items={tools.slice(TOOL_CHIPS).map(toolTag)}
                />
              )}
            </dd>
          </>
        )}
      </dl>

      {seat.goal && (
        <section className="seat-peek-goal" aria-label="Goal">
          <h3>Goal</h3>
          {/* PROMPT TEXT, which is markdown: a ``code`` span is one. */}
          <p>{renderInline(seat.goal, "goal")}</p>
        </section>
      )}

      {/* NO EMPTY FOOT: Message is not drawn where there is neither a
          conversation to open nor Worklet to file an ask in, nor Assign task
          without Worklet, and a seat with nothing else to offer has none. */}
      {(runs.tracker || message !== null || (holding && gestures.length > 0)) && (
        <footer className="seat-peek-foot">
          {/* THE SEAT'S OWN ACTIONS, Message first. The rail's bar above
              the panel already opens the profile (its Open, to the same
              page) at every width, so the footer offers no second way to
              it: its primary was a navigation the panel already had. */}
          <MessageSeatButton handle={seat.handle} variant="primary" />
          <AssignToSeatButton handle={seat.handle} name={seat.name} />
          {holding &&
            gestures.map((gesture) => (
              <Button
                key={gesture}
                size="small"
                variant="secondary"
                leadingIcon={SEAT_GESTURE_WORDS[gesture].icon}
                onClick={() => seatGesture.open(gesture, holding)}
              >
                {SEAT_GESTURE_WORDS[gesture].button}
              </Button>
            ))}
          {/* ASK AS A TASK IN ITS "MORE", where Message is the direct
              conversation, as on the seat page: a third button pushed
              Assign task onto a row of its own. */}
          {askEntry.length > 0 && (
            <span className="seat-peek-more">
              <Menu
                label={`More on ${seat.name}`}
                icon={<EllipsisGlyph size="sm" />}
                triggerVariant="ghost"
                align="end"
                items={askEntry}
              />
            </span>
          )}
        </footer>
      )}
      {controls.dialog}
      {seatGesture.dialog}
    </div>
  );
}

/**
 * What holds a human seat, as the VALUE of the peek's **Held by** fact: the
 * holder's login — a service account said to be one — with their stage short
 * of active; the open invitation that names the seat; or nobody.
 *
 * NOT THE CARD'S LINE (`holdingLine` in `components/people.tsx`), which begins
 * "Held by" itself because a card has no term beside it: under this term it
 * read "Held by / Held by jane.doe (suspended)", and "Held by / Vacant".
 */
function HeldBy({ row }: { row: HumanSeat }) {
  const { holder, invitation } = row;
  if (holder) {
    const stage = holder.stage && holder.stage !== "active" ? ` (${holder.stage})` : "";
    return (
      <span>
        {holder.kind === "machine" && "The service account "}
        <InlineCode>{holder.login || holder.person}</InlineCode>
        {stage}
      </span>
    );
  }
  if (invitation) {
    return (
      <span>
        {invitation.email && !invitation.sealed
          ? `An open invitation · ${invitation.email}`
          : "An open invitation"}
      </span>
    );
  }
  return <span>Nobody yet</span>;
}

/** One capped window: its label, its figure and a meter in the engine's state. */
function BudgetFact({
  window: w,
  label,
  figure,
}: {
  window: BudgetWindow;
  label: string;
  figure: string;
}) {
  return (
    <>
      <dt>{label}</dt>
      <dd className="seat-peek-budget">
        <span className="t-num">{figure}</span>
        {/* THE ENGINE'S STATE, never a threshold of ours (`lib/budget.ts`). */}
        <Meter
          hideLabel
          label={`${label}, ${w.window}`}
          value={w.used}
          max={w.limit ?? 0}
          state={w.state}
          valueText={`${w.used.toLocaleString()} of ${(w.limit ?? 0).toLocaleString()} tokens`}
        />
      </dd>
    </>
  );
}

/** "08:02" for an instant today, the date and minute for an older one. */
function sinceWords(at: string, now: number): string {
  const t = Date.parse(at);
  if (!Number.isFinite(t)) return "";
  return readerDay(t) === readerDay(now) ? fmtTime(at).slice(0, 5) : fmtMinute(at);
}
