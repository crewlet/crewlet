/**
 * One thing waiting on a person's decision, as a row they can answer in place.
 *
 * THREE SHAPES, ONE ROW, because they are one question to the reader — "what
 * does somebody need from me" — and a screen that drew them three ways would
 * make a person learn three rows to act on one list:
 *
 *  - an ASK on a work item: who asked, the question, what they recommend,
 *    and — for a structured ask — each option as a button that sends the
 *    choice as the answer (`comment_on_work_item{answers, choice}`), or for
 *    a free-text ask a Reply that sends words (`{answers, body}`), with the
 *    line saying what the answer sets off: the asker is woken with it, and
 *    posts it to the channel it promised where the ask carries an `inform`;
 *  - an EXECUTOR parked on a question: whose, the question's title quoted,
 *    and how long its box is still held; answered by its turn (`answer_executor`),
 *    with one of its options where it asked to choose;
 *  - a SEAT the engine STOPPED for its token budget: which window is spent,
 *    the item it was on, and the two ways out — raise the ceiling, or hand
 *    the item to somebody else;
 *  - an executor parked on a CALL it made to a tool at Needs approval: the
 *    tool, its server and what it would send, answered Allow once, Always
 *    allow or Deny through the approvals route ([HeldCallRow]), never through
 *    the run's own answer, which the engine refuses for a held call. The MCP
 *    page draws the same row for a server's held calls.
 *
 * Shared by Home and My work's Asked of me, which is why it lives here: two
 * copies of the rule for which button is primary would disagree the first
 * time it moved.
 *
 * # Whose decision it is
 *
 * Usually the reader's, and the row speaks to them: "you are the approver",
 * "reports to you", "woken with your answer". My work is also read on
 * somebody ELSE's day, and there the same row is about THAT person — so the
 * caller names whose decisions these are ([Decider]), and a decider who is not
 * the reader turns every line into the third person. The controls are the
 * caller's to hold (`lib/useWriteAccess.ts`' `HoldWrites`): an ask put to Rui
 * is Rui's to answer, which the engine enforces, and the row says so rather
 * than offering a button the engine would refuse.
 */

import { firstLine } from "~/lib/format.ts";
import { useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { CodeBlock, Disclosure, Stack, Text, useFitRows } from "@crewlethq/ui";
import { HeldCallButtons } from "./HeldCallButtons.tsx";
import { FoldInButtons } from "./FoldInButtons.tsx";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import type { AgentAvatar } from "~/lib/avatar.ts";
import { href } from "~/app/router.tsx";
import { inboxRowKey, type InboxRowKey } from "~/app/routes.ts";
import { RaiseBudgetButton } from "./budgetWrite.tsx";
import { CheckGlyph } from "@crewlethq/icons/glyphs";
import { AnswerAsk, AnswerRunButton, AssignButton, type AskAnswer } from "./answers.tsx";
import { Recommendation } from "./Recommendation.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { runStanding, YOU_CAN_ANSWER, type RunStanding } from "~/lib/runStanding.ts";
import type { DecisionSubject, SeatCondition } from "~/lib/decisions.ts";
import { useViewer } from "~/lib/viewer.ts";
import { indexOrg, stateWord, type OrgIndex } from "~/lib/seats.ts";
import { PERIOD_ADJECTIVE } from "~/lib/budget.ts";
import { fmtCivilDay, possessive, relTime } from "~/lib/format.ts";
import type { ExecutorRow, FoldInItem, WorkAskRow } from "~/protocol/index.ts";
import { itemAddress, itemPath, type ItemRef } from "~/lib/work.ts";
import { QUESTION_WITHHELD, questionWithheld } from "~/lib/access.ts";
import { RunQuestionLine } from "./RunQuestion.tsx";
import { InPlace, Said } from "./Said.tsx";
import { CHECKED_WORDS, renderQuoted } from "~/lib/markdown.ts";
import { EscalationNote, ReleaseRequestFacts } from "./Delegation.tsx";
import { delegationEscalated, releaseRequestOf } from "~/lib/delegation.ts";
import { heldCallNamed, heldCallTitle, type HeldCallSubject } from "~/lib/heldCall.ts";
import type { DelegatedAct, HeldDelegation } from "~/contract/delegated.ts";
import { callOf, turnOf } from "~/lib/seatturn.ts";

/**
 * Where Home's "Review" and "Open inbox" take a reader: the Inbox, whose list
 * opens with Needs you, every decision this one counted. There is no narrower
 * view to land on: the Inbox has no filter bar, and a decision is never
 * listed below an update.
 */
export function decisionsHref(): string {
  return href(["inbox"]);
}

/** A stable key for one subject, whichever list draws it. */
export function subjectKey(s: DecisionSubject): InboxRowKey {
  return inboxRowKey(s.kind, subjectId(s));
}

function subjectId(s: DecisionSubject): string {
  switch (s.kind) {
    case "ask":
      return s.ask.comment;
    case "run":
      return s.run.turn_id;
    case "fold_in":
      return s.foldIn.id;
    case "seat":
      return s.seat.row.id;
  }
}

/**
 * Whose decisions a row is about.
 *
 * `name` is set exactly when they are NOT the reader: the row is then written
 * in the third person under that name. Absent, the decider is the reader and
 * the row says "you".
 */
export interface Decider {
  handle: string;
  name?: string;
}

/** A decision that is not an ask: a parked run or a stopped seat, one row each. */
export type RowSubject = Exclude<DecisionSubject, { kind: "ask" }>;

/**
 * One parked run or one stopped seat, as a row with the buttons that settle
 * it. An ask is drawn by [DecisionList] instead, under the person who asked.
 */
export function DecisionRow({ subject, now }: { subject: RowSubject; now: number }) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  switch (subject.kind) {
    case "run":
      return <RunRow run={subject.run} index={index} now={now} />;
    case "fold_in":
      return <FoldInRow item={subject.foldIn} others={subject.others} index={index} now={now} />;
    case "seat":
      return <SeatRow seat={subject.seat} index={index} now={now} />;
  }
}

/**
 * The asks put to one person, answerable where they stand.
 *
 * THE LIST MY WORK'S "ASKED OF ME" AND A SEAT'S PAGE BOTH DRAW, newest first
 * as the engine answers them (`work_my_work.asked_of_me`). Nothing when there
 * are none: what an empty one says is the caller's.
 */
export function AskList({
  rows,
  decider,
  now,
}: {
  rows: readonly WorkAskRow[];
  decider: Decider;
  now: number;
}) {
  const subjects = useMemo(
    () => rows.map((ask): DecisionSubject => ({ kind: "ask", at: ask.asked_at, ask })),
    [rows],
  );
  if (rows.length === 0) return null;
  return <DecisionList subjects={subjects} decider={decider} now={now} />;
}

/** One block of a decision list: the asks one person put, or a single row. */
type Block =
  | { kind: "asks"; key: string; asker: string; asks: WorkAskRow[] }
  | { kind: "row"; key: string; subject: RowSubject };

/**
 * Asks grouped under the person who put them, in the order the first of each
 * person's asks came; a parked run or a stopped seat stays a row of its own.
 */
export function blocksOf(subjects: readonly DecisionSubject[]): Block[] {
  const blocks: Block[] = [];
  const byAsker = new Map<string, Block & { kind: "asks" }>();
  for (const subject of subjects) {
    if (subject.kind !== "ask") {
      blocks.push({ kind: "row", key: subjectKey(subject), subject });
      continue;
    }
    // THE AUTHOR IS THE SEAT: a person the identity directory binds to a seat
    // writes AS it, so the asker is that seat, and a principal bound to none
    // draws as its own login.
    const asker = subject.ask.asked_by;
    const group = byAsker.get(asker);
    if (group) {
      group.asks.push(subject.ask);
      continue;
    }
    const created = { kind: "asks" as const, key: `asker:${asker}`, asker, asks: [subject.ask] };
    byAsker.set(asker, created);
    blocks.push(created);
  }
  return blocks;
}

/**
 * The decisions a card or a section lists, each answerable in place.
 *
 * GROUPED BY WHO IS ASKING: who asked, the item and the role they are asked in
 * are said once over that person's questions, rather than once on every row.
 *
 * ONE ASK OPEN AT A TIME: opening one ask's options closes whichever was open,
 * so a card never holds two half-made answers.
 *
 * AN ANSWERED ASK STAYS, as the line saying what was answered. The engine
 * closes it and the next read drops it, so the list keeps the answered ask
 * itself until the list is drawn afresh; `limit` counts only what still
 * waits, so answering one does not pull the next into its place mid-read.
 */
export function DecisionList({
  subjects,
  decider,
  now,
  limit,
  clampTitles = false,
  onFit,
}: {
  subjects: readonly DecisionSubject[];
  decider: Decider;
  now: number;
  /** How many waiting decisions to draw; every one when absent. */
  limit?: number;
  /**
   * Fit the list to its box (a Home card of a set height): the blocks that
   * fit whole show, and this hears how many waiting decisions they hold.
   */
  onFit?: (waiting: number) => void;
  /**
   * Hold each question to two lines, for a card that lists a few of them
   * (Home); the Inbox and the task carry it whole, and a reader hears all of
   * it either way.
   */
  clampTitles?: boolean;
}) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const [openAsk, setOpenAsk] = useState<string | null>(null);
  const [answered, setAnswered] = useState<
    ReadonlyMap<string, { subject: DecisionSubject; answer: AskAnswer }>
  >(new Map());
  const shown = useMemo(() => {
    const waiting = subjects.filter((s) => !answered.has(subjectKey(s))).slice(0, limit);
    const kept = [...answered.values()].map((a) => a.subject);
    return [...waiting, ...kept].sort(
      (a, b) => (Date.parse(b.at ?? "") || 0) - (Date.parse(a.at ?? "") || 0),
    );
  }, [subjects, answered, limit]);
  const answer = (subject: DecisionSubject, given: AskAnswer) =>
    setAnswered((prev) => new Map(prev).set(subjectKey(subject), { subject, answer: given }));
  const all = blocksOf(shown);
  // ANSWERING IN A FITTED LIST, the ask being answered is the list: its open
  // options grow it, and fitted they could push it out of sight mid-answer.
  const answering =
    onFit && openAsk
      ? all.find((b) => b.kind === "asks" && b.asks.some((a) => a.comment === openAsk))
      : undefined;
  const blocks = answering ? [answering] : all;
  const list = useRef<HTMLUListElement>(null);
  const [fitBlocks, setFitBlocks] = useState<number | null>(null);
  useFitRows(list, { enabled: onFit !== undefined && !answering, onFit: setFitBlocks });
  // The waiting decisions in the blocks that show: an answer kept in place is not one.
  const waitingShown = blocks
    .slice(0, answering ? 1 : (fitBlocks ?? blocks.length))
    .reduce(
      (n, b) =>
        n +
        (b.kind === "row"
          ? Number(!answered.has(b.key))
          : b.asks.filter((a) => !answered.has(`ask:${a.comment}`)).length),
      0,
    );
  const heard = useRef(onFit);
  useLayoutEffect(() => {
    heard.current = onFit;
  });
  useLayoutEffect(() => {
    heard.current?.(waitingShown);
  }, [waitingShown]);
  return (
    <ul ref={list} className={onFit ? "decision-list decision-list--fit" : "decision-list"}>
      {blocks.map((block) =>
        block.kind === "row" ? (
          <DecisionRow key={block.key} subject={block.subject} now={now} />
        ) : (
          <AskGroup
            key={block.key}
            asks={block.asks}
            asker={block.asker}
            index={index}
            decider={decider}
            now={now}
            openAsk={openAsk}
            onOpenAsk={setOpenAsk}
            clampTitles={clampTitles}
            answeredOf={(ask) => answered.get(`ask:${ask.comment}`)?.answer}
            onAnswered={(ask, given) => {
              setOpenAsk(null);
              answer({ kind: "ask", at: ask.asked_at, ask }, given);
            }}
          />
        ),
      )}
    </ul>
  );
}

type Who = { name: string; kind: "agent" | "human"; avatar?: AgentAvatar | null };

/**
 * WHO A BLOCK IS ABOUT, on a band over its rows: the seat's face at the small
 * step, its name, and what every row under it shares. One head for an asker's
 * questions and for a parked run or a stopped seat, so every block in a list
 * reads the same way.
 */
function DecisionHead({
  who,
  status,
  meta,
}: {
  who: Who;
  status: "needs" | "stopped";
  meta: ReactNode[];
}) {
  return (
    <div className="decision-group-head">
      <SeatAvatar name={who.name} kind={who.kind} avatar={who.avatar} status={status} size="xs" />
      <span className="decision-group-who">{who.name}</span>
      {meta.length > 0 && <span className="decision-sub">{meta}</span>}
    </div>
  );
}

/**
 * One decision that is not an ask: the seat it is about on the head, then
 * what it is and the buttons that make it on one row, and under them, across
 * the row's whole width, whatever the decision is read from (`detail`).
 *
 * THE DETAIL IS A ROW OF ITS OWN, never a third line of the words: held to
 * the words' column it left the column under the buttons empty for as long
 * as it ran, and moved the buttons as it opened.
 *
 * THE ROW'S STATE TWICE, in two forms: the glyph on the seat's badge, and the
 * same state as the first words of the line under the title. An ask and a
 * parked run wait on a person (`needs`); a seat refused by its budget has
 * stopped. The glyph is what a reader scanning the column of badges sees, and
 * the word is what one reading the row, or one who cannot tell the fills
 * apart, is told.
 */
function Row({
  who,
  status,
  waiting,
  title,
  sub,
  subText,
  line,
  detail,
  item,
  at,
  now,
  actions,
}: {
  who: Who;
  status: "needs" | "stopped";
  /**
   * Who a parked run waits on where it does not wait on the reader: said in
   * place of "Needs you", in the row's quiet ink ([runStanding]).
   */
  waiting?: string;
  title: ReactNode;
  sub: ReactNode[];
  /** The words `sub` quotes, whole, for the hover of a line cut to two. */
  subText?: string;
  /** One more line of words under the title: how long a box is held. */
  line?: ReactNode;
  /** Blocks under the row, across its whole width: an escalation, the arguments. */
  detail?: ReactNode;
  /** The item it is on, said on the head as an asker's questions say theirs. */
  item: ItemRef | null;
  /** Since when, said on the head after the item. */
  at: string | undefined;
  now: number;
  actions: ReactNode;
}) {
  const meta = joined([
    item ? (
      <span key="k">
        on <Key item={item} />
      </span>
    ) : (
      ""
    ),
    at ? relTime(at, now) : "",
  ]);
  return (
    <li className="decision-group">
      <DecisionHead who={who} status={status} meta={meta} />
      <div className="decision-item">
        <div className="decision-text">
          <span className="decision-title">{title}</span>
          {/* Two lines at most; the whole of it on hover, and in the pane it opens. */}
          <span className="decision-sub clamp" title={subText}>
            <span className="decision-state" data-state={waiting ? "waiting" : status}>
              {waiting ?? stateWord(status)}
            </span>
            {sub.length > 0 && " · "}
            {sub}
          </span>
          {line && <span className="decision-line">{line}</span>}
        </div>
        {actions ? <div className="decision-actions">{actions}</div> : null}
        {detail ? <div className="decision-detail">{detail}</div> : null}
      </div>
    </li>
  );
}

function seatOf(index: OrgIndex, handle: string): Who & { avatar: AgentAvatar | null } {
  const seat = index.byHandle.get(handle);
  return { name: seat?.name ?? handle, kind: seat?.kind ?? "agent", avatar: seat?.avatar ?? null };
}

/**
 * A key, in the mono face every key is drawn in, linking to its item by its
 * ADDRESS (`itemAddress`): a key another task claimed first opens that task.
 */
function Key({ item }: { item: ItemRef }) {
  return (
    <a className="decision-key mono" href={href(itemPath(item))}>
      {item.key || item.id}
    </a>
  );
}

function joined(parts: ReactNode[]): ReactNode[] {
  const shown = parts.filter((p) => p !== null && p !== undefined && p !== "" && p !== false);
  return shown.map((part, i) => (
    <span key={i}>
      {i > 0 && " · "}
      {part}
    </span>
  ));
}

/**
 * The asks one person put, under one head: who asked, and the item and role
 * every one of them shares; what differs between them is said on the ask.
 */
function AskGroup({
  asks,
  asker: askerHandle,
  index,
  decider,
  now,
  openAsk,
  onOpenAsk,
  clampTitles,
  answeredOf,
  onAnswered,
}: {
  asks: readonly WorkAskRow[];
  asker: string;
  index: OrgIndex;
  decider: Decider;
  now: number;
  openAsk: string | null;
  onOpenAsk: (comment: string | null) => void;
  clampTitles: boolean;
  answeredOf: (ask: WorkAskRow) => AskAnswer | undefined;
  onAnswered: (ask: WorkAskRow, answer: AskAnswer) => void;
}) {
  const asker = seatOf(index, askerHandle);
  // WHO THE LINES ARE ABOUT: "you" on the reader's own decisions, the
  // decider's name on anybody else's — see [Decider].
  const them = decider.name;
  const roleOf = (ask: WorkAskRow) =>
    ask.decision
      ? `${them ? `${them} is` : "you are"} the ${ask.decision.role}`
      : `asked ${them ?? "you"}`;
  // WHAT EVERY ASK SHARES IS SAID ONCE, on the head; what differs, on the ask.
  // ONE ITEM IS ONE ID: two tasks may show one key (`itemAddress`), and asks
  // on both are two items, not one.
  const sharedItem = asks.every((a) => a.id === asks[0]!.id) ? asks[0]! : null;
  const sharedRole = asks.every((a) => roleOf(a) === roleOf(asks[0]!)) ? roleOf(asks[0]!) : "";
  const newest = asks.reduce(
    (at, a) => (Date.parse(a.asked_at) > Date.parse(at) ? a.asked_at : at),
    asks[0]!.asked_at,
  );
  const head = joined([
    sharedItem ? (
      <span key="k">
        on <Key item={sharedItem} />
      </span>
    ) : (
      ""
    ),
    sharedRole,
    relTime(newest, now),
  ]);
  return (
    <li className="decision-group">
      <DecisionHead who={asker} status="needs" meta={head} />
      <ul className="decision-questions">
        {asks.map((ask) => {
          const decision = ask.decision;
          const question = decision?.question || firstLine(ask.body) || ask.title;
          const given = answeredOf(ask);
          const open = openAsk === ask.comment;
          // ONE LINE UNDER THE QUESTION: its key, and what it recommends
          // while the answer is at rest. Open, the options say the
          // recommendation on the option itself; answered, the answer does.
          const own = joined([
            sharedItem ? "" : <Key key="k" item={ask} />,
            sharedRole ? "" : roleOf(ask),
            decision?.inform ? `answer posted to #${decision.inform.channel}` : "",
            given || open ? (
              ""
            ) : (
              <Recommendation
                key="r"
                options={decision?.options ?? []}
                recommended={decision?.recommended}
              />
            ),
          ]);
          return (
            <li key={ask.comment} className="decision-item">
              <div className="decision-text">
                <span className={clampTitles ? "decision-title clamp" : "decision-title"}>
                  {question}
                </span>
                {own.length > 0 && <span className="decision-sub">{own}</span>}
              </div>
              {given ? (
                <AnsweredLine answer={given} />
              ) : (
                <AnswerAsk
                  layout="row"
                  item={itemAddress(ask)}
                  label={ask.key}
                  comment={ask.comment}
                  asker={asker.name}
                  askedBy={ask.asked_by}
                  question={decision?.question}
                  options={decision?.options ?? []}
                  recommended={decision?.recommended}
                  open={open}
                  onOpenChange={(open) => onOpenAsk(open ? ask.comment : null)}
                  onAnswered={(answer) => onAnswered(ask, answer)}
                />
              )}
            </li>
          );
        })}
      </ul>
    </li>
  );
}

/**
 * What an ask was answered with, where its controls were. Words are drawn as
 * the conversation draws them (`Said`), whole: they are the reader's own,
 * written a moment ago.
 */
function AnsweredLine({ answer }: { answer: AskAnswer }) {
  return (
    <span className="decision-answered" role="status">
      <CheckGlyph size="sm" aria-hidden="true" />
      <span>
        {answer.kind === "later" ? "Put off" : "Answered"}
        {answer.kind === "later" ? (
          <>
            {" until "}
            <strong>{fmtCivilDay(answer.until)}</strong>
          </>
        ) : answer.kind === "reply" ? (
          <Said quoted={renderQuoted(answer.text, CHECKED_WORDS)} />
        ) : (
          <>
            {" "}
            <strong>{answer.label}</strong>
            {answer.recommended && <span className="decision-answered-rec"> (Recommended)</span>}
          </>
        )}
      </span>
    </span>
  );
}

function RunRow({ run, index, now }: { run: ExecutorRow; index: OrgIndex; now: number }) {
  const held = heldCallOf(run, (h) => seatOf(index, h).name);
  if (held) return <HeldCallRow call={held} now={now} />;
  const who = seatOf(index, run.agent_handle);
  const item = run.work_item ?? null;
  const since = run.paused_at || run.updated_at;
  const question = (run.question ?? "").trim();
  const standing = runStanding(run, (h) => seatOf(index, h).name);
  const sub = joined([
    // WHO ASKS BEFORE WHAT, so a long question that takes a line of its own
    // ends the sentence rather than splitting it. A run waiting on somebody
    // else already says whom, and says instead whether the reader may answer.
    standing.needs ? audienceOf(run, index) : standing.answers ? YOU_CAN_ANSWER : "",
    // THE QUESTION, never its context: the pane and the answer dialog read
    // that.
    question ? (
      <RunQuestionLine question={question} quoted />
    ) : questionWithheld(run) ? (
      QUESTION_WITHHELD
    ) : (
      ""
    ),
  ]);
  return (
    <Row
      who={who}
      status="needs"
      waiting={standing.needs ? undefined : standing.word}
      title="Executor parked on a question"
      sub={sub}
      subText={question || undefined}
      item={item}
      at={since}
      now={now}
      line={holdLine(run, now)}
      actions={
        standing.answers ? (
          <AnswerRunButton
            run={run}
            seat={who.name}
            variant={standing.needs ? "primary" : "secondary"}
          />
        ) : null
      }
    />
  );
}

/**
 * Another person's request asking to join an agent's running work, as its row
 * draws it: who asked, the agent and whom its work is for, their words quoted,
 * and the two answers ([FoldInButtons]). Approving is primary only where it is
 * put to the reader; one they may answer though put to somebody else draws
 * both quietly.
 */
function FoldInRow({
  item,
  others,
  index,
  now,
}: {
  item: FoldInItem;
  others: boolean | undefined;
  index: OrgIndex;
  now: number;
}) {
  const asker = seatOf(index, item.asker);
  const seat = seatOf(index, item.seat).name;
  const requester = seatOf(index, item.requester).name;
  const words = item.words.trim();
  return (
    <Row
      who={asker}
      status="needs"
      waiting={others ? YOU_CAN_ANSWER : undefined}
      title={`Asks to add this to ${possessive(seat)} running work for ${requester}`}
      sub={joined([words ? <InPlace key="w">{firstLine(words)}</InPlace> : ""])}
      subText={words || undefined}
      item={item.work_item ?? null}
      at={item.asked_at}
      now={now}
      actions={<FoldInButtons item={item} seat={seat} primary={!others} />}
    />
  );
}

/**
 * A call an agent's run holds for a person's approval, as its row draws it:
 * off a parked run's row (the Inbox, Home, a seat's work) or off the MCP
 * answer's `approvals` (a server's page).
 */
export interface HeldCall {
  /** What the approval is answered by. */
  id: string;
  /** The agent whose run made the call, by handle. */
  seat: string;
  /** The server the tool is on, as a person knows it: its title where the caller has it, else its name. */
  server: string;
  /** The tool as the run called it, its prefix applied. */
  tool: string;
  /** When the call was held. */
  at: string;
  /** The work item the run was on, or null. */
  item: ItemRef | null;
  /**
   * What the call would send. Undefined where this reader is not shown it
   * (it is the seat's trail: an administrator's and the seat's lead's); null
   * where its seal did not open on the node that answered.
   */
  args: Record<string, unknown> | null | undefined;
  /** Drawn before the arguments: the tool's risk, where the caller has the tool's row. */
  extra?: ReactNode;
  /** What it was answered, said, where somebody answered it already; absent while it waits. */
  answered?: string;
  /** A call its tool asks about every time: Allow once or Deny alone, read whole first. */
  fixed?: boolean;
  /** Who answers it where not the seat's lead. */
  approvers?: string;
  /** The decision the call carries out, where a person's answer woke its turn. */
  acting?: HeldCallActing | null;
  /** Its delegates and why it reached people, for a call they escalated (ADR-0125). */
  delegation?: HeldDelegation | null;
  /** What approving it does: a merge's or a deploy's arguments are drawn as its request. */
  act?: DelegatedAct;
  /** The engine's own question for it, where the caller has the run's (`heldCallTitle`). */
  question?: string | undefined;
  /**
   * Where it stands for the reader, off its run's row ([runStanding]):
   * absent on a call read off a server's approvals, which are the reader's
   * to answer by the page that lists them.
   */
  standing?: RunStanding;
}

/** The decision a held call carries out: the question asked, and the answer given. */
export interface HeldCallActing {
  /** The work item's key, where the decision is on one. */
  key?: string;
  question: string;
  /** The chosen option's label; absent for an answer in words. */
  choice?: string;
  answered_by: string;
}

/** What a held call carries out, in one sentence: who answered what, and how. */
export function actingWords(acting: HeldCallActing, name: (handle: string) => string): string {
  const on = acting.key ? ` on ${acting.key}` : "";
  const how = acting.choice ? ` with \u201c${acting.choice}\u201d` : "";
  return `It carries out a decision${on}: ${name(acting.answered_by)} answered \u201c${acting.question}\u201d${how}.`;
}

/** The call a parked run holds for approval, or null for a run parked on a question. */
export function heldCallOf(run: ExecutorRow, nameOf: (handle: string) => string): HeldCall | null {
  const held = run.held_call;
  if (!held) return null;
  return {
    standing: runStanding(run, nameOf),
    id: held.id,
    seat: run.agent_handle,
    server: held.server,
    tool: held.tool,
    at: held.held_at || run.paused_at || run.updated_at,
    item: run.work_item ?? null,
    args: run.held_arguments,
    fixed: held.fixed,
    approvers: held.approvers,
    delegation: held.delegation,
    act: held.act,
    question: run.question,
  };
}

/**
 * A held call's title as a heading draws it ([heldCallTitle]): its product
 * words, or, for a call only its tool names, the tool in the mono face.
 */
export function HeldCallTitle({ call }: { call: HeldCallSubject }) {
  const title = heldCallTitle(call);
  if (title !== heldCallNamed(call)) return <>{title}</>;
  return (
    <>
      Call <span className="mono">{call.tool}</span> on {call.server}?
    </>
  );
}

/**
 * One held call, answerable in place: who made it, the tool and its server,
 * the item, and what it would send, with Allow once, Always allow and Deny.
 *
 * THE RUN IS PARKED, not failed: its seat is free, and the answer carries it
 * on with the call made, or hands the agent a refusal it can work around.
 * Always allow also sets the tool's level, so the next call runs without
 * asking; it is a configuration write, so the engine asks for a fresh
 * step-up first, which the transport asks for and replays.
 *
 * AN ANSWERED CALL STAYS as the line saying what was answered, until the
 * list is drawn afresh without it (an ask's rule). An answer whose delivery
 * the engine could not confirm says so and keeps its buttons: answering
 * again is safe, since the seat records one answer.
 */
export function HeldCallRow({
  call,
  now,
  onAnswered,
}: {
  call: HeldCall;
  now: number;
  onAnswered?: () => void;
}) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const who = seatOf(index, call.seat);
  const [said, setSaid] = useState<{ words: string; settled: boolean } | null>(
    call.answered ? { words: call.answered, settled: true } : null,
  );
  const settled = said?.settled ?? false;
  // AN ESCALATION READS ITS DELEGATES BEFORE THE CALL: see components/Delegation.tsx.
  const escalated = delegationEscalated(call);
  // A MERGE OR A DEPLOY READ WHOLE is drawn as its request, each value as text.
  const request = releaseRequestOf(call.act, call.args);
  const title = heldCallTitle(call);
  // THE CALL AS IT WAS MADE stays a press away where the title says it in
  // product words, with what it would send where this reader is shown that.
  const named = heldCallNamed(call);
  const raw = title === named ? null : named.replace(/\?$/, "");
  const args =
    call.args === undefined && raw === null ? null : (
      <Disclosure title="Arguments" size="compact" headingLevel="none" flush>
        <Stack gap={2}>
          {raw ? (
            <Text as="p" variant="caption" mono>
              {raw}
            </Text>
          ) : null}
          {call.args === undefined ? null : call.args === null ? (
            <Text as="p" variant="caption">
              What it would send could not be opened on this node.
            </Text>
          ) : request ? (
            <ReleaseRequestFacts request={request} />
          ) : (
            <CodeBlock language="json" code={JSON.stringify(call.args, null, 2)} />
          )}
        </Stack>
      </Disclosure>
    );
  // WHERE IT STANDS FOR THE READER: a call waiting on somebody else says
  // whom, and offers the answer only to a reader who may give it.
  const standing = call.standing;
  const answers = standing?.answers ?? true;
  return (
    <Row
      who={who}
      status="needs"
      waiting={standing && !standing.needs ? standing.word : undefined}
      title={<HeldCallTitle call={call} />}
      sub={joined([
        settled ? "" : "its run is parked",
        standing && !standing.needs && answers && !settled ? YOU_CAN_ANSWER : "",
      ])}
      item={call.item}
      at={call.at}
      now={now}
      detail={
        said || call.extra || args || call.acting || escalated ? (
          <>
            {escalated ? (
              <EscalationNote delegation={escalated} name={(h) => seatOf(index, h).name} />
            ) : null}
            {call.acting ? (
              <Text as="p" variant="caption">
                {actingWords(call.acting, (h) => seatOf(index, h).name)}
              </Text>
            ) : null}
            {call.extra}
            {args}
            {said ? (
              <span className="decision-answered" role="status">
                <CheckGlyph size="sm" aria-hidden="true" />
                <span>{said.words}</span>
              </span>
            ) : null}
          </>
        ) : undefined
      }
      actions={
        settled || !answers ? null : (
          <HeldCallButtons
            id={call.id}
            seat={call.seat}
            fixed={call.fixed}
            approvers={call.approvers}
            act={call.act}
            onAnswered={(words, done) => {
              setSaid({ words, settled: done });
              onAnswered?.();
            }}
          />
        )
      }
    />
  );
}

/**
 * WHO THE QUESTION IS PUT TO, as the chart names them: the handles the engine
 * resolved when the run parked — the seat's lead chain, where the audience
 * the run wrote named nobody the chart has. Where that resolved to nobody
 * either (a seat with no lead chain, a park on a node holding no company), or
 * the row reached this screen before its durable record was read, the
 * audience as the run wrote it. Nothing where it named no audience at all.
 */
export function audienceOf(run: ExecutorRow, index: OrgIndex): string {
  const handles = run.audience_handles ?? [];
  if (handles.length > 0) {
    return `asks ${handles.map((h) => index.byHandle.get(h)?.name ?? h).join(", ")}`;
  }
  return run.audience ? `asks ${run.audience}` : "";
}

/**
 * How long the run's box is still held — the cost of leaving the question: a
 * box past its pause window is reclaimed and the run restarts from the
 * question. Nothing where the run is held on no timer.
 */
export function holdLine(run: ExecutorRow, now: number): string | undefined {
  if (run.status === "reseed") return "Answering restarts the work";
  const ttl = run.pause_ttl_seconds;
  const parked = Date.parse(run.paused_at);
  if (!(ttl > 0) || !Number.isFinite(parked)) return undefined;
  const left = parked + ttl * 1_000 - now;
  if (left <= 0) return "Answer soon or the work restarts";
  const minutes = Math.round(left / 60_000);
  const hours = Math.floor(minutes / 60);
  return `Its box is held for ${hours > 0 ? `${hours}h ${minutes % 60}m` : `${minutes}m`} more`;
}

function SeatRow({ seat, index, now }: { seat: SeatCondition; index: OrgIndex; now: number }) {
  const handle = seat.row.handle ?? seat.row.role;
  const who = seatOf(index, handle);
  const item = turnOf(seat.row)?.work_item ?? callOf(seat.row)?.work_item ?? null;
  const period = seat.window ? PERIOD_ADJECTIVE[seat.window.period] : "";
  const sub = joined([item ? "stopped mid-turn" : ""]);
  return (
    <Row
      who={who}
      status="stopped"
      title={`Stopped: ${period ? `${period} ` : ""}token budget exhausted`}
      sub={sub}
      item={item}
      at={seat.at}
      now={now}
      actions={
        <>
          {/* RAISED WHERE IT IS REPORTED: the dialog opens on the scope
              that is refusing this seat, the stopped window focused. */}
          <RaiseBudgetButton
            handle={handle}
            name={who.name}
            window={seat.window}
            variant="primary"
          />
          {item && <ReassignItem item={itemAddress(item)} />}
        </>
      }
    />
  );
}

/**
 * Hand the item a stopped seat was on to somebody else — conditional on the
 * version this reader saw, like every assignment (`AssignButton`).
 */
export function ReassignItem({ item }: { item: string }) {
  // A HAND-OFF IS A WORKLET WRITE, so the version it is conditional on is
  // read only for a reader holding Worklet; without it there is no button.
  const { worklet } = useViewer();
  const read = useQuery("work_item", { id: item }, { enabled: worklet });
  const task = read.data?.task;
  if (!task) return null;
  return (
    <AssignButton
      item={item}
      label={task.key}
      version={task.version}
      assignee={task.assignee ?? ""}
    />
  );
}
