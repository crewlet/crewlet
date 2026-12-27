/**
 * Meets — seats talking live, each in its own session, and what they settled.
 *
 * A meet is a RECORD every seat in it agrees on (who was called, who joined and
 * why one did not, the message count, who is done with the outcome), and its
 * words are the event log's: each message is a `meet_message_sent` row,
 * redacted as it was published. `meets` lists the record; `meet{id}` answers
 * one meet's record and its rows, the messages in the meet's own order (`seq`),
 * which no node's clock decides.
 *
 * # Read again on its own rows, never on a timer
 *
 * Every write of the record publishes exactly one row, so a row naming the
 * meet is the signal that it moved: the page asks `meet{id}` again on each,
 * one ask at a time (`refetchOnMove`), and on a reconnect. A poll on top would
 * read a record that the push already says has not moved.
 */

import { Fragment, useCallback, useMemo, type ReactNode } from "react";
import { QueryState } from "~/components/common.tsx";
import { CoverageNote } from "~/components/CoverageNote.tsx";
import { NamedRef } from "~/components/NamedRef.tsx";
import {
  Callout,
  Card,
  EmptyState,
  Skeleton,
  StatCard,
  StatGroup,
  Tag,
  TableDateCell,
  TableEntityCell,
  type DataGridActivationEvent,
  peekClickHandler,
} from "@crewlethq/ui";
import { DataGrid } from "~/app/frame/DataGrid.tsx";
import { plainSeat } from "~/app/frame/cells.tsx";
import { usePageLabels } from "~/app/Shell.tsx";
import { ObjectHeader, type Fact } from "~/app/frame/ObjectHeader.tsx";
import { peekHref, usePeekControls } from "~/app/frame/peekAddress.ts";
import { usePeekNeighbours } from "~/app/frame/PeekHost.tsx";
import { href } from "~/app/router.tsx";
import { MessageSquareGlyph, MessagesSquareGlyph, UsersGlyph } from "@crewlethq/icons/glyphs";
import { MEET_CLOSE_REASONS, MEET_MESSAGE_KINDS, MEET_REASONS } from "~/contract/meet.ts";
import { useEvents, useOrg } from "~/lib/store-hooks.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { eventLogOf } from "~/lib/eventLog.ts";
import { watchHref } from "~/lib/turns.ts";
import { indexOrg, useSeatBadgeOf } from "~/lib/seats.ts";
import { fmtCount, plural, relTime, tsKey } from "~/lib/format.ts";
import { useNow } from "~/lib/clock.ts";
import { SayInMeet } from "./SayInMeet.tsx";
import type {
  FeedRow,
  MeetAnswer,
  MeetMessage,
  MeetParticipant,
  MeetRow,
} from "~/protocol/index.ts";

/** Every meet the record holds, open and closed: a closed one is what most links name. */
const WHOLE_RECORD = { state: "all" };

/** A handle resolved to its seat's name, or the handle itself. */
function useSeatName(): (handle: string) => string {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  return useCallback((handle: string) => index.byHandle.get(handle)?.name || handle, [index]);
}

/**
 * A participant named by its key: its seat's name, and for one of the caller's
 * own runs (`<seat>/<turn id>`; a handle never holds "/") a link to that run's
 * transcript, since the seat alone would read as its own place in the meet.
 */
function KeyName({ k, seatName }: { k: string; seatName: (handle: string) => string }) {
  const at = k.indexOf("/");
  if (at < 0) return <>{seatName(k)}</>;
  const run = k.slice(at + 1);
  return (
    <>
      {seatName(k.slice(0, at))} (
      <a className="t-link" href={watchHref(run)}>
        its run
      </a>
      )
    </>
  );
}

/** Several participants in one sentence, each named by its key. */
function KeyNames({ keys, seatName }: { keys: string[]; seatName: (handle: string) => string }) {
  return (
    <>
      {keys.map((k, i) => (
        <Fragment key={k}>
          {i > 0 && (i === keys.length - 1 ? " and " : ", ")}
          <KeyName k={k} seatName={seatName} />
        </Fragment>
      ))}
    </>
  );
}

/** The key a participant is named by: its seat's handle, or its run's. */
const keyOf = (p: MeetParticipant) => (p.run ? `${p.seat}/${p.run}` : p.seat);

/** Whether a participant is in the meet, or on its way into it. */
const isIn = (p: MeetParticipant) => p.state === "joined" || p.state === "called";

/**
 * The transcript of the turn somebody was in the meet with, one press from their
 * name: a meet holds only what its seats said to each other, and what each one's
 * model wrote and did is its own turn's. Nothing where no turn is known.
 */
function TranscriptLink({ turn, label }: { turn: string; label: string }) {
  return turn ? (
    <a className="t-link nowrap" href={watchHref(turn)} aria-label={label}>
      Transcript
    </a>
  ) : null;
}

/**
 * The newest live row that names a meet (`meet` given) or any meet: what moves
 * the reads below. Its id changes once per row, so a redraw asks nothing.
 */
function useMeetMoves(meet?: string): string {
  const events = useEvents();
  return useMemo(() => {
    const row = events.find((e: FeedRow) => (meet ? e.meet_id === meet : !!e.meet_id));
    return row?.id ?? "";
  }, [events, meet]);
}

/** What a meet is called: its summary, or who called it where it gave none. */
export function meetTitle(meet: MeetRow, seatName: (handle: string) => string): string {
  return meet.summary.trim() || `${seatName(meet.caller.seat)}’s meet`;
}

/** A reason the record names, as a sentence, or its own word where this build has none. */
export function reasonSentence(reason: string): string {
  return (MEET_REASONS as Record<string, string>)[reason] ?? reason;
}

/** Why a meet closed, as a sentence, or its own word where this build has none. */
function closeSentence(reason: string): string {
  return (MEET_CLOSE_REASONS as Record<string, string>)[reason] ?? reason;
}

/** What a message does toward the meet's end, or its own word where this build has none. */
function kindLabel(kind: string): string {
  return (MEET_MESSAGE_KINDS as Record<string, string>)[kind] ?? kind;
}

function MeetState({ meet }: { meet: MeetRow }) {
  return meet.status === "open" ? (
    <Tag variant="info" dot>
      open
    </Tag>
  ) : (
    <Tag variant="neutral" dot>
      closed
    </Tag>
  );
}

/** Who is in it out of who was called, the count a row and a header share. */
function joinedOf(meet: MeetRow): string {
  const joined = meet.participants.filter((p) => p.state === "joined").length;
  return `${joined} of ${meet.participants.length} joined`;
}

/** The facts a meet is recognised by, ONE list for the page and the peek. */
function meetFacts(meet: MeetRow, seatName: (handle: string) => string, now: number): Fact[] {
  const facts: Fact[] = [
    {
      label: "Called by",
      value: seatName(meet.caller.seat),
      path: ["company", "org", "seats", meet.caller.seat],
    },
    { label: "Seats", value: joinedOf(meet) },
    { label: "Messages", value: `${fmtCount(meet.used)} of ${fmtCount(meet.budget)}` },
    { label: "Opened", value: <TableDateCell value={meet.opened_at} now={now} /> },
    { label: "Last message", value: <TableDateCell value={meet.last_at} now={now} /> },
  ];
  if (meet.work) facts.splice(1, 0, { label: "About", value: <NamedRef named={meet.work} /> });
  return facts;
}

/** A seat's state, with how it came to the meet and how it waits on it. */
function ParticipantState({ p }: { p: MeetParticipant }) {
  const variant =
    p.state === "joined"
      ? "success"
      : p.state === "called"
        ? "info"
        : p.state === "declined"
          ? "warning"
          : "neutral";
  return (
    <span className="row gap-1">
      <Tag variant={variant}>{p.state}</Tag>
      {p.run && <Tag appearance="outline">another run</Tag>}
      {p.how === "started" && <Tag appearance="outline">started for it</Tag>}
      {p.waiting === "held" && <Tag appearance="outline">listening</Tag>}
      {p.waiting === "parked" && <Tag appearance="outline">parked on it</Tag>}
    </span>
  );
}

/** Whether a participant is done with the outcome put to the meet, empty before one is. */
function Done({ meet, p }: { meet: MeetRow; p: MeetParticipant }) {
  if (p.done) return <Tag variant="success">done</Tag>;
  if (!meet.outcome || !isIn(p)) return null;
  return <Tag appearance="outline">{meet.status === "open" ? "not done yet" : "not done"}</Tag>;
}

/** Who was called and where each stands: one grid, on the page and in the peek. */
function Participants({ meet, now }: { meet: MeetRow; now: number }) {
  const seatBadge = useSeatBadgeOf();
  const seatName = useSeatName();
  return (
    <DataGrid<MeetParticipant>
      name="seats"
      aria-label="Who was called"
      rows={meet.participants}
      rowKey={keyOf}
      // THE CALL'S OWN ORDER, the caller's list: no head re-sorts it.
      serverSorted
      columns={[
        {
          key: "seat",
          header: "Seat",
          floor: "12rem",
          phoneLead: true,
          // BESIDE THE NAME, never in a column of its own: that column stood past
          // every other on a wide window and out of sight in the peek. A run of the
          // caller's seat is in the meet as that run, whatever its state. Where both
          // do not fit, the link goes under the name rather than cut it.
          cell: (p) => (
            <span className="row wrap gap-2">
              <TableEntityCell {...plainSeat({ ...seatBadge(p.seat) })} />
              <TranscriptLink
                turn={p.run || p.turn_id}
                label={`${seatName(p.seat)}’s transcript${p.run ? ", another of its runs" : ""}`}
              />
            </span>
          ),
        },
        {
          key: "needed",
          header: "Needed",
          shrink: true,
          // THE CALLER IS IN THE LIST, first, and nobody asked for it: its row
          // says it called, never that it was optional.
          cell: (p) =>
            p.seat === meet.caller.seat && !p.run ? "called it" : p.needed ? "needed" : "optional",
        },
        { key: "state", header: "State", shrink: true, cell: (p) => <ParticipantState p={p} /> },
        {
          key: "why",
          header: "Why",
          // A SENTENCE ONLY WHERE THERE IS A REASON: a joined seat's row says
          // nothing here rather than a dash that reads as a missing answer.
          cell: (p) => (p.reason ? reasonSentence(p.reason) : null),
        },
        { key: "done", header: "Outcome", shrink: true, cell: (p) => <Done meet={meet} p={p} /> },
        {
          key: "at",
          header: "Since",
          align: "right",
          shrink: true,
          cell: (p) => <TableDateCell value={p.at} now={now} />,
        },
      ]}
    />
  );
}

/**
 * The messages, in the meet's own order, each gap said where it is.
 *
 * A MISSING SEQ IS NOT SILENCE: a node that did not answer, a row past the
 * log's window or a read that was cut all leave one, and a transcript drawn
 * straight over it reads as an exchange that never had that turn in it.
 */
function Transcript({
  messages,
  seatName,
  now,
}: {
  messages: MeetMessage[];
  seatName: (handle: string) => string;
  now: number;
}) {
  const lines: ReactNode[] = [];
  let expected = 1;
  for (const m of messages) {
    if (m.seq > expected) {
      const missing = m.seq - expected;
      lines.push(
        <li key={`gap-${m.seq}`} className="t-caption">
          {missing === 1
            ? `Message ${expected} is not here.`
            : `Messages ${expected} to ${m.seq - 1} are not here.`}{" "}
          A node may not have answered, or the log no longer holds it.
        </li>,
      );
    }
    expected = m.seq + 1;
    const who = m.from ? <KeyName k={m.from} seatName={seatName} /> : "Crewlet";
    const to =
      m.to.length > 0 ? (
        <>
          {" → "}
          <KeyNames keys={m.to} seatName={seatName} />
        </>
      ) : null;
    lines.push(
      <li key={m.seq} className="col gap-1" data-seq={m.seq}>
        <div className="row wrap gap-2">
          <span className="t-label">
            {who}
            {to}
          </span>
          <TranscriptLink
            turn={m.turn_id}
            label={`${seatName(m.from.split("/")[0]!)}’s transcript, message ${m.seq}`}
          />
          {m.from_kind && <Tag appearance="outline">person</Tag>}
          {m.asks_answer && <Tag appearance="outline">asks an answer</Tag>}
          {m.kind && <Tag appearance="outline">{kindLabel(m.kind)}</Tag>}
          <span className="spacer" />
          <span className="t-caption nowrap">{relTime(m.at, now)}</span>
        </div>
        <p className="prose">{m.words}</p>
      </li>,
    );
  }
  return <ol className="meet-words">{lines}</ol>;
}

/**
 * How the meet ended or what it waits for, and the outcome put to it: whose it is, who
 * is not done with it, and where it was posted. Its words are its message's, which the
 * log may not hold here, so a missing one is said rather than read as no outcome.
 */
function Outcome({
  meet,
  answer,
  seatName,
}: {
  meet: MeetRow;
  answer: MeetAnswer;
  seatName: (handle: string) => string;
}) {
  const put = meet.outcome;
  const open = meet.status === "open";
  if (open && !put) {
    return <p className="t-body secondary">Still open: nobody has put an outcome to it yet.</p>;
  }
  const left = put ? meet.participants.filter((p) => isIn(p) && !p.done).map(keyOf) : [];
  const waits = left.length > 0 && <KeyNames keys={left} seatName={seatName} />;
  const words = put && answer.messages.find((m) => m.seq === put.seq)?.words;
  return (
    <div className="col gap-2">
      <p className="t-body">
        {open ? (
          <>It closes once everyone in it is done with the outcome.</>
        ) : meet.closed_by ? (
          <>
            <KeyName k={meet.closed_by} seatName={seatName} /> closed it before everyone was done
            with the outcome.
          </>
        ) : (
          <>Crewlet closed it. {closeSentence(meet.close_reason)}</>
        )}
        {waits && (
          <>
            {" "}
            {open ? "Not done yet" : "Not done"}: {waits}.
          </>
        )}
      </p>
      {put && (
        <>
          <p className="t-caption">
            <KeyName k={put.by} seatName={seatName} /> put it in message {put.seq}
            {words
              ? ":"
              : ", which is not here. A node may not have answered, or the log no longer holds it."}
          </p>
          {words && <p className="prose">{words}</p>}
        </>
      )}
      {meet.outcome_posted && (
        <p className="t-body">
          Posted on <NamedRef named={meet.outcome_posted} />.
        </p>
      )}
    </div>
  );
}

/** The event log narrowed to one meet. */
export function meetEventsHref(id: string): string {
  const { path, query } = eventLogOf({ meet: id });
  return href(path, query);
}

/** Why a meet the reader was sent to is not in the record, as far as the answer can say. */
const MISSING = "It may have been purged after a week, or the id is wrong.";

/** One meet's record and messages, read again on every row naming it. */
function useMeet(id: string) {
  const moves = useMeetMoves(id);
  return useQuery("meet", { id }, { enabled: id !== "", refetchOnMove: moves });
}

/**
 * One meet, beside the list it was found in: its header, who was called and
 * the outcome. The messages are its page's, which the header opens.
 */
export function MeetPeek({ id }: { id: string }) {
  const now = useNow();
  const seatName = useSeatName();
  const { data, loading, error, refusal } = useMeet(id);
  const meet = data?.meet ?? null;
  return (
    <>
      {loading && !data && <Skeleton variant="text" rows={5} label="Loading the meet" />}
      <QueryState error={error} refusal={refusal} loading={loading}>
        {data?.available === false && (
          <Callout variant="neutral">Can’t read meets from this node right now.</Callout>
        )}
        {data?.available !== false && data && !meet && (
          <EmptyState
            size="compact"
            icon={<MessagesSquareGlyph size={32} />}
            title="No such meet in the record"
            description={MISSING}
          />
        )}
        {meet && data && (
          <>
            <ObjectHeader
              size="peek"
              kind="Meet"
              icon="messages-square"
              identifier={meet.id}
              title={meetTitle(meet, seatName)}
              status={<MeetState meet={meet} />}
              facts={meetFacts(meet, seatName, now)}
            />
            <div className="col gap-3">
              <section className="col gap-2">
                <div className="t-label">Who was called</div>
                <Participants meet={meet} now={now} />
              </section>
              <section className="col gap-2">
                <div className="t-label">Outcome</div>
                <Outcome meet={meet} answer={data} seatName={seatName} />
              </section>
              <span className="t-caption">
                {plural(data.messages.length, "message")} on its page.
              </span>
            </div>
          </>
        )}
      </QueryState>
    </>
  );
}

/** One meet, on its own page: the record, the conversation and the outcome. */
export function MeetScreen({ id }: { id: string }) {
  const now = useNow();
  const seatName = useSeatName();
  const { data, loading, error, refusal } = useMeet(id);
  const meet = data?.meet ?? null;
  const name = meet ? meetTitle(meet, seatName) : "";
  usePageLabels(name ? { [id]: name } : {});
  // A RECORD READ AND NOT HOLDING IT: the rows may outlive it (a week against
  // the log's thirty days), and a purged meet's words are what an old link wants.
  const missing = data?.available === true && !meet;
  const messages = data?.messages ?? [];
  return (
    <>
      <ObjectHeader
        kind="Meet"
        icon="messages-square"
        identifier={id}
        title={name || (missing ? "No such meet" : "Meet")}
        status={meet ? <MeetState meet={meet} /> : undefined}
        facts={meet ? meetFacts(meet, seatName, now) : []}
      />
      {loading && !data && <Skeleton variant="text" rows={5} label="Loading the meet" />}
      <QueryState error={error} refusal={refusal} loading={loading}>
        {data?.available === false && (
          <Callout variant="neutral">Can’t read meets from this node right now.</Callout>
        )}
        {missing && messages.length === 0 && (
          <EmptyState
            icon={<MessagesSquareGlyph size={32} />}
            title="No such meet in the record"
            description={MISSING}
            action={
              <a className="t-link" href={meetEventsHref(id)}>
                Open in the event log
              </a>
            }
          />
        )}
        {missing && messages.length > 0 && (
          <Callout variant="neutral">
            The meet is gone, but its messages are still in the log.
          </Callout>
        )}
        {meet && (
          <Card>
            <Card.Header icon={<UsersGlyph size="sm" />}>
              <Card.Title>Who was called</Card.Title>
            </Card.Header>
            <Participants meet={meet} now={now} />
          </Card>
        )}
        {data && (messages.length > 0 || meet) && (
          <Card>
            <Card.Header
              icon={<MessageSquareGlyph size="sm" />}
              className="card-head-stacked"
              count={messages.length}
              subtitle="in the order they were sent"
              actions={
                <a className="t-link" href={meetEventsHref(id)}>
                  Open in the event log
                </a>
              }
            >
              <Card.Title>The conversation</Card.Title>
            </Card.Header>
            <CoverageNote coverage={[data.coverage]} what="this meet’s messages" />
            {messages.length === 0 ? (
              <p className="t-body secondary">Nothing has been said in it yet.</p>
            ) : (
              <Transcript messages={messages} seatName={seatName} now={now} />
            )}
            {data.cut && (
              <footer className="panel-foot">
                <span>
                  The log holds more of this meet than one read carries. The rest are in{" "}
                  <a className="t-link prose-link" href={meetEventsHref(id)}>
                    the event log
                  </a>
                  .
                </span>
              </footer>
            )}
            {meet && <SayInMeet meet={meet} />}
          </Card>
        )}
        {meet && data && (
          <Card>
            <Card.Header>
              <Card.Title>Outcome</Card.Title>
            </Card.Header>
            <Outcome meet={meet} answer={data} seatName={seatName} />
          </Card>
        )}
      </QueryState>
    </>
  );
}

/** Every meet the record holds, most recently active first. */
export function Meets() {
  const seatBadge = useSeatBadgeOf();
  const now = useNow();
  const seatName = useSeatName();
  const moves = useMeetMoves();
  const listing = useQuery("meets", WHOLE_RECORD, { refetchOnMove: moves });
  const rows = useMemo(() => listing.data?.meets ?? [], [listing.data]);
  const cut = listing.data?.truncated === true;

  usePeekNeighbours(useMemo(() => rows.map((m) => ({ kind: "meet" as const, id: m.id })), [rows]));
  const { open: openPeek } = usePeekControls();
  const openMeet = useCallback(
    (m: MeetRow, e: DataGridActivationEvent) => {
      const go = () => openPeek({ kind: "meet", id: m.id });
      if (!("button" in e)) {
        go();
        return;
      }
      peekClickHandler(go)?.(e);
    },
    [openPeek],
  );

  const open = rows.filter((m) => m.status === "open");
  return (
    <>
      <StatGroup columns={3}>
        {/* WHAT THE COUNTS COVER, said on each: a cut listing is the most
            recently active meets, not the record. */}
        <StatCard
          icon={<MessagesSquareGlyph size="xs" />}
          label="Open meets"
          value={open.length}
          sub={cut ? "of the most recent" : "seats talking now"}
        />
        <StatCard
          icon={<UsersGlyph size="xs" />}
          label="Seats in a meet"
          value={
            new Set(
              open.flatMap((m) =>
                m.participants.filter((p) => p.state === "joined").map((p) => p.seat),
              ),
            ).size
          }
          sub={cut ? "in the most recent meets only" : "joined an open meet"}
        />
        <StatCard
          icon={<MessageSquareGlyph size="xs" />}
          label="Messages"
          value={rows.reduce((n, m) => n + m.used, 0)}
          sub={cut ? "across the most recent meets only" : "across every meet in the record"}
        />
      </StatGroup>

      {listing.loading && !listing.data && (
        <Skeleton variant="text" rows={4} label="Loading meets" />
      )}
      {listing.data?.available === false ? (
        <Callout variant="neutral">Can’t read meets from this node right now.</Callout>
      ) : (
        <QueryState
          error={listing.error}
          refusal={listing.refusal}
          loading={listing.loading}
          empty={
            rows.length > 0
              ? undefined
              : {
                  title: "No meets have been called",
                  hint: "Seats call one to settle a question live with colleagues who have room.",
                }
          }
        >
          <Card padding="none">
            <DataGrid<MeetRow>
              rows={rows}
              rowKey={(m) => m.id}
              onRowActivate={openMeet}
              rowHref={(m) => peekHref({ kind: "meet", id: m.id })}
              defaultSort="-last"
              columns={[
                {
                  key: "state",
                  header: "State",
                  shrink: true,
                  sortValue: (m) => m.status,
                  cell: (m) => <MeetState meet={m} />,
                },
                {
                  key: "about",
                  header: "About",
                  floor: "12rem",
                  phoneLead: true,
                  sortValue: (m) => meetTitle(m, seatName),
                  cell: (m) => <span className="truncate">{meetTitle(m, seatName)}</span>,
                },
                {
                  key: "caller",
                  header: "Called by",
                  floor: "8rem",
                  sortValue: (m) => seatName(m.caller.seat),
                  cell: (m) => <TableEntityCell {...plainSeat({ ...seatBadge(m.caller.seat) })} />,
                },
                {
                  key: "seats",
                  header: "Seats",
                  shrink: true,
                  drop: 2,
                  sortValue: (m) => m.participants.length,
                  cell: (m) => joinedOf(m),
                },
                {
                  key: "messages",
                  header: "Messages",
                  align: "right",
                  shrink: true,
                  drop: 1,
                  sortValue: (m) => m.used,
                  cell: (m) => `${fmtCount(m.used)} of ${fmtCount(m.budget)}`,
                },
                {
                  key: "last",
                  header: "Last message",
                  align: "right",
                  shrink: true,
                  sortValue: (m) => tsKey(m.last_at),
                  cell: (m) => <TableDateCell value={m.last_at} now={now} />,
                },
              ]}
            />
          </Card>
        </QueryState>
      )}
    </>
  );
}
