/**
 * One conversation of an agent's email, its emails in the order they came: who wrote each and what
 * proves it, what became of it, and what it says.
 *
 * A STRANGER'S WORDS ARE TEXT AND NOTHING ELSE. They are the plain text that the checks read, put
 * into the page as text: a `<script>` in them is eight letters, and an address in them is no link.
 * They stand behind a bar, under a line of Crewlet's that says whose they are.
 *
 * WHAT CAME IS NEVER OPENED HERE. The original is a download, which the engine answers as a file.
 *
 * An email that was refused belongs to no conversation, and stands here by its own id.
 */

import { Button, Card, EmptyState, Skeleton, Tag } from "@crewlethq/ui";
import { ArrowDownToLineGlyph, AtSignGlyph, TrashGlyph } from "@crewlethq/icons/glyphs";
import { useState } from "react";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { PageFailed, QueryState } from "~/components/common.tsx";
import type { EmailRow } from "~/contract/email.ts";
import { clipUtf8 } from "~/lib/clip.ts";
import { fmtAt, fmtDateTime } from "~/lib/format.ts";
import type { Seat } from "~/lib/seats.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { Erasure } from "./EraseDialog.tsx";
import { useEmails } from "./useEmails.ts";
import {
  cameTo,
  hasWords,
  headlineOf,
  mayHaveTurn,
  proofOf,
  sideOf,
  turnOrigin,
  whyOf,
  type Side,
} from "./words.ts";

/** The heading a chosen conversation is scrolled to and read from. */
export const CONVERSATION_ID = "mail-conversation";

/**
 * How many of a conversation's newest emails say what they say at once: a question, its answer and
 * what came after. Each asks two questions of its own, and a page has room for four at a time.
 */
export const SHOWN_AT_ONCE = 3;

/** How much of one text is drawn before "Show all": some sixty lines, more than an email mostly has. */
const DRAWN_BYTES = 4 << 10;

/** The brackets that stand around a remark of Crewlet's in a text. A stranger's never holds one. */
const REMARK = "⟦";

export function Conversation({
  id,
  agent,
  row,
  nameOf,
  now,
  onErase,
}: {
  /** The conversation, or an email that belongs to none. */
  id: string;
  agent: Pick<Seat, "handle" | "name">;
  /** Its newest email, where the list holds one. */
  row: EmailRow | undefined;
  nameOf: (handle: string) => string;
  now: number;
  /** Absent for a reader who erases nothing. */
  onErase: ((what: Erasure) => void) | undefined;
}) {
  // ONE THAT WAS REFUSED IS WHOLE IN ITS ROW: there is no thread of it to ask for.
  const lone = row !== undefined && !row.thread;
  const mails = useEmails({ agent: agent.handle, thread: id }, !lone);
  // AN ADDRESS THAT SOMEBODY PASTED may name a refused email, which no conversation answers to.
  const none = mails.answers.length > 0 && mails.items.length === 0;
  const single = useQuery("email_message", { id }, { enabled: !lone && none });
  const found = single.data?.email;
  const rows: EmailRow[] = lone
    ? [row]
    : none
      ? found && !found.thread && found.agent === agent.handle
        ? [found]
        : []
      : mails.items;
  const newest = rows[0] ?? row;
  const loading = none ? single.loading : mails.loading && !lone;
  const gone = none && !loading && rows.length === 0 && (!single.error || isGone(single.error));

  if (gone) {
    return (
      <EmptyState
        size="compact"
        icon={<AtSignGlyph size={32} />}
        title="It is not there any more"
        description="Somebody erased it, or its time was over."
      />
    );
  }
  const side = newest && sideOf(newest.party, nameOf);
  return (
    <>
      <Card.Header
        icon={<AtSignGlyph size="sm" />}
        actions={
          onErase &&
          newest && (
            <Button
              size="small"
              variant="ghost"
              leadingIcon={<TrashGlyph size="sm" />}
              onClick={() =>
                onErase({
                  what: "conversation",
                  body: newest.thread ? { thread: newest.thread } : { id: newest.id },
                })
              }
            >
              Erase
            </Button>
          )
        }
      >
        <Card.Title as="h4" id={CONVERSATION_ID} tabIndex={-1}>
          <bdi className="clamp mail-subject">
            {newest ? newest.subject || "No subject" : "Conversation"}
          </bdi>
        </Card.Title>
      </Card.Header>
      <div className="mail-conversation">
        {side && <OtherSide side={side} />}
        {loading && rows.length === 0 && (
          <Skeleton variant="text" rows={5} label="Loading the conversation" />
        )}
        <QueryState
          error={none ? single.error : mails.error}
          refusal={none ? single.refusal : mails.refusal}
          loading={loading && rows.length === 0}
          held={rows.length > 0}
        >
          {!lone && (mails.more || mails.paging || mails.pageError) && (
            <div className="row gap-2 wrap">
              <Button size="small" variant="secondary" onClick={mails.next} disabled={mails.paging}>
                {mails.paging ? "Loading…" : "Load earlier emails"}
              </Button>
              {mails.pageError && <PageFailed error={mails.pageError} />}
            </div>
          )}
          <ol className="mail-emails">
            {rows
              .map((email, at) => (
                <Email
                  key={email.id}
                  row={email}
                  agent={agent}
                  side={sideOf(email.party, nameOf)}
                  now={now}
                  shown={at < SHOWN_AT_ONCE}
                />
              ))
              .reverse()}
          </ol>
        </QueryState>
      </div>
    </>
  );
}

const isGone = (error: string) => error === "not_found";

/** Who is on the other side, whom Crewlet takes them for, and what they call themselves. */
function OtherSide({ side }: { side: Side }) {
  return (
    <p className="mail-side">
      <bdi>{side.name}</bdi>
      {side.address && side.address !== side.name && (
        <bdi className="t-caption">{side.address}</bdi>
      )}
      <Tag size="xs" appearance="outline">
        {side.taken}
      </Tag>
      {side.calls && (
        <span className="t-caption">
          Calls themselves “<bdi>{side.calls}</bdi>”, which nothing proves.
        </span>
      )}
    </p>
  );
}

/** One email: a line on who wrote it and how far it got, then what it says. */
function Email({
  row,
  agent,
  side,
  now,
  shown,
}: {
  row: EmailRow;
  agent: Pick<Seat, "handle" | "name">;
  side: Side;
  now: number;
  /** Whether it says at once what it says, or at a press. */
  shown: boolean;
}) {
  // WHAT WAS SHOWN STAYS SHOWN, also once newer emails have come.
  const [opened, setOpened] = useState(shown);
  const came = cameTo(row, now);
  const why = whyOf(row);
  const proof = proofOf(row);
  return (
    <li className="mail-email">
      <div className="mail-email-head">
        <strong className="mail-email-who">
          <bdi>{headlineOf(row, agent.name, side)}</bdi>
        </strong>
        <Tag size="xs" variant={came.tone}>
          {came.word}
        </Tag>
        <time className="t-caption" dateTime={row.at} title={fmtDateTime(row.at)}>
          {fmtAt(row.at, now)}
        </time>
      </div>
      {why && <p className="t-body measure">{why}</p>}
      {(proof || row.ref) && (
        <p className="t-caption">
          {proof} {row.ref && `Its sender was given the reference ${row.ref}.`}
        </p>
      )}
      {!hasWords(row) ? (
        <p className="t-caption">Nothing is kept of what it says.</p>
      ) : opened ? (
        // ASKED AGAIN WHERE THE AGENT WROTE OTHER WORDS: the text of an email is asked for once.
        <Said key={`${row.rewrites} ${row.size}`} row={row} agent={agent} side={side} />
      ) : (
        <div>
          <Button size="small" variant="ghost" onClick={() => setOpened(true)}>
            Show what it says
          </Button>
        </div>
      )}
    </li>
  );
}

/** What an email says, who asked for it, and the ways on: its turn, and the email as it came. */
function Said({
  row,
  agent,
  side,
}: {
  row: EmailRow;
  agent: Pick<Seat, "handle" | "name">;
  side: Side;
}) {
  const [whole, setWhole] = useState(false);
  const one = useQuery("email_message", { id: row.id });
  const text = one.data?.text ?? "";
  const drawn = whole ? text : clipUtf8(text, DRAWN_BYTES);
  return (
    <>
      {one.loading && !one.data && <Skeleton variant="text" rows={3} label="Loading its words" />}
      <QueryState error={one.error} refusal={one.refusal} loading={one.loading && !one.data}>
        {one.data && (
          <>
            {one.data.order && (
              <div className="mail-order">
                <span className="t-label">Who asked for it, and for what</span>
                <p className="mail-words">{one.data.order}</p>
              </div>
            )}
            <figure className={`mail-said${row.out ? "" : " theirs"}`}>
              {!row.out && (
                <figcaption className="t-caption">
                  {side.stranger
                    ? "A stranger's words, as text."
                    : `${side.name}'s words, as text.`}
                  {text.includes(REMARK) && " What stands in ⟦ ⟧ is a remark of Crewlet's."}
                </figcaption>
              )}
              <div className="mail-words">{drawn || "It says nothing."}</div>
              {drawn !== text && (
                <Button size="small" variant="ghost" onClick={() => setWhole(true)}>
                  Show all
                </Button>
              )}
            </figure>
          </>
        )}
      </QueryState>
      <div className="mail-ways">
        {mayHaveTurn(row) && <ItsTurn row={row} agent={agent.handle} />}
        {one.data?.original && (
          <span className="row gap-1 wrap">
            <a className="t-link" href={`/email/messages/${row.id}/original`} download>
              <ArrowDownToLineGlyph size="xs" /> Download the original
            </a>
            {!row.out && <span className="t-caption">A file that came by email can do harm.</span>}
          </span>
        )}
      </div>
    </>
  );
}

/** The agent's turn that this email started, where there was one. */
function ItsTurn({ row, agent }: { row: EmailRow; agent: string }) {
  const turns = useQuery("turns", {
    origin: turnOrigin(row),
    seat: agent,
    since: row.at,
    limit: 1,
  });
  const turn = turns.data?.turns?.[0]?.turn_id;
  if (!turn) return null;
  return (
    <a className="t-link" href={peekHref({ kind: "turn", id: turn })}>
      The turn it started →
    </a>
  );
}
