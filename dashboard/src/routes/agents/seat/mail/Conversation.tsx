/**
 * One conversation of an agent's email, its emails in the order they came: who wrote each and what
 * proves it, what became of it, and what it says.
 *
 * A STRANGER'S WORDS ARE TEXT AND NOTHING ELSE. They are the plain text that the checks read, put
 * into the page as text: a `<script>` in them is eight letters, and an address in them is no link.
 * They stand behind a bar, under a line of Crewlet's that says whose they are, and so does what a
 * writer calls themselves: in a sentence of the page's own, whoever writes the name writes the rest
 * of the sentence too.
 *
 * WHAT CAME IS NEVER OPENED HERE. The original is a download, which the engine answers as a file.
 *
 * An email that was refused belongs to no conversation, and stands here by its own id.
 */

import { Button, Card, EmptyState, Skeleton, Tag } from "@crewlethq/ui";
import { AtSignGlyph, TrashGlyph } from "@crewlethq/icons/glyphs";
import { useState } from "react";
import { peekHref } from "~/app/frame/peekAddress.ts";
import { href } from "~/app/router.tsx";
import { PageFailed, QueryState } from "~/components/common.tsx";
import type { EmailRow } from "~/contract/email.ts";
import { clipUtf8 } from "~/lib/clip.ts";
import { fmtAt, fmtDateTime, plural } from "~/lib/format.ts";
import type { Seat } from "~/lib/seats.ts";
import { pathSegment } from "~/lib/segment.ts";
import { useQuery } from "~/lib/useQuery.ts";
import type { Erasure } from "./EraseDialog.tsx";
import { useEmails } from "./useEmails.ts";
import {
  cameTo,
  conversationOf,
  conversationsOf,
  hasWords,
  headlineOf,
  leftOf,
  mayHaveTurn,
  noteOf,
  proofOf,
  sideOf,
  turnOrigin,
  whyOf,
  wordless,
  type Side,
  type Talk,
} from "./words.ts";

/** The heading a chosen conversation is scrolled to and read from. */
export const CONVERSATION_ID = "mail-conversation";

/**
 * How many of a conversation's newest emails say what they say at once: a question, its answer and
 * what came after. Each asks two questions of its own, and a page has room for four at a time.
 */
const SHOWN_AT_ONCE = 3;

/** How much of one text is drawn before "Show all": some sixty lines, more than an email mostly has. */
const DRAWN_BYTES = 4 << 10;

/**
 * What ⟦ ⟧ in a text means, as a model is told it too (`mailread.Marks`). A REMARK QUOTES ITS WRITER:
 * hidden letters, what a picture is said to show, where a link leads. So the whole of one is not
 * Crewlet's word.
 */
const REMARKS =
  "Crewlet's remarks stand in ⟦\u00a0⟧. What follows a colon in one is the writer's own words.";

export function Conversation({
  id,
  agent,
  talk,
  nameOf,
  now,
  onErase,
}: {
  /** The conversation, or an email that belongs to none. */
  id: string;
  agent: Pick<Seat, "handle" | "name">;
  /** What the list holds of it, where it holds any. */
  talk: Talk | undefined;
  nameOf: (handle: string) => string;
  now: number;
  /** Absent for a reader who erases nothing. */
  onErase: ((what: Erasure) => void) | undefined;
}) {
  // ONE THAT WAS REFUSED IS WHOLE IN ITS ROW: there is no thread of it to ask for.
  const lone = talk !== undefined && !talk.newest.thread;
  const mails = useEmails({ agent: agent.handle, thread: id }, !lone);
  // AN ADDRESS THAT SOMEBODY PASTED may name a refused email, which no conversation answers to.
  const none = mails.answers.length > 0 && mails.items.length === 0;
  const single = useQuery("email_message", { id }, { enabled: !lone && none });
  const found = none ? single.data?.email : undefined;
  const elsewhere = found && (found.thread || found.agent !== agent.handle);
  const rows: EmailRow[] = lone ? [talk.newest] : found ? [found] : mails.items;
  const letter = (conversationsOf(rows)[0] ?? talk)?.letter;
  const loading = none ? single.loading : mails.loading && !lone;

  if (elsewhere) return <Elsewhere email={found} agent={agent} nameOf={nameOf} />;
  // A LEAD HEARS THE SAME of an email that they may not read, so what is said is true of that one too.
  if (none && single.error === "not_found") {
    return (
      <EmptyState
        size="compact"
        icon={<AtSignGlyph size={32} />}
        title="It is not there any more"
        description={`Somebody erased it, its time was over, or it is none of ${agent.name}'s.`}
      />
    );
  }
  return (
    <>
      <Card.Header
        icon={<AtSignGlyph size="sm" />}
        actions={
          onErase &&
          letter && (
            <Button
              size="small"
              variant="ghost"
              leadingIcon={<TrashGlyph size="sm" />}
              onClick={() =>
                onErase({
                  what: "conversation",
                  body: letter.thread ? { thread: letter.thread } : { id: letter.id },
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
            {letter ? noteOf(letter) || letter.subject || "No subject" : "Conversation"}
          </bdi>
        </Card.Title>
      </Card.Header>
      <div className="mail-conversation">
        {letter && !noteOf(letter) && <OtherSide side={sideOf(letter, nameOf)} />}
        {loading && rows.length === 0 && (
          <Skeleton variant="text" rows={5} label="Loading the conversation" />
        )}
        <QueryState
          error={none ? single.error : mails.error}
          refusal={none ? single.refusal : mails.refusal}
          detail={none ? single.detail : mails.detail}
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
                  side={sideOf(email, nameOf)}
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

/** An email that a link names by its id and that stands on another page, or in a conversation. */
function Elsewhere({
  email,
  agent,
  nameOf,
}: {
  email: EmailRow;
  agent: Pick<Seat, "handle">;
  nameOf: (handle: string) => string;
}) {
  const own = email.agent === agent.handle;
  return (
    <EmptyState
      size="compact"
      icon={<AtSignGlyph size={32} />}
      title={own ? "It is part of a conversation" : `It is an email of ${nameOf(email.agent)}'s`}
      description={own ? "The link names one email of it." : "It stands on that agent's own page."}
      action={
        <a
          className="t-link"
          href={href(["company", "org", "seats", email.agent], {
            tab: "mail",
            email: conversationOf(email),
          })}
        >
          Open it there →
        </a>
      }
    />
  );
}

/** Who is on the other side, whom Crewlet takes them for, and what they call themselves. */
function OtherSide({ side }: { side: Side }) {
  return (
    <>
      <p className="mail-side">
        <bdi>{side.name}</bdi>
        {side.address && side.address !== side.name && (
          <bdi className="t-caption">{side.address}</bdi>
        )}
        <Tag size="xs" appearance="outline">
          {side.taken}
        </Tag>
      </p>
      {side.ownName && (
        <figure className="mail-said theirs">
          <figcaption className="t-caption">
            What they call themselves, which nothing proves:
          </figcaption>
          <div className="mail-words">{side.ownName}</div>
        </figure>
      )}
    </>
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
  const left = leftOf(row);
  const instead = wordless(row);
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
      {(proof || left || row.ref) && (
        <p className="t-caption">
          {proof || left} {row.ref && `Its sender was given the reference ${row.ref}.`}
        </p>
      )}
      {!hasWords(row) ? (
        instead && <p className="t-caption">{instead}</p>
      ) : opened ? (
        // ASKED AGAIN WHERE THE AGENT WROTE OTHER WORDS, which gives an email another time. Its text is
        // asked for once.
        <Said key={row.at} row={row} agent={agent} side={side} />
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

/**
 * What an email says, who asked for it, what was taken out of it, and the ways on: its turns, and the
 * email as it came.
 */
function Said({
  row,
  agent,
  side,
}: {
  row: EmailRow;
  agent: Pick<Seat, "handle" | "name">;
  side: Side;
}) {
  const one = useQuery("email_message", { id: row.id });
  const text = one.data?.text ?? "";
  const unseen = one.data?.unseen ?? 0;
  const unseenText = one.data?.unseen_text ?? "";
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
            {text === "" ? (
              // A SYSTEM'S EMAIL THAT IS BROKEN is held whole, for somebody to look at by hand.
              <p className="t-caption">Nobody could read what it says.</p>
            ) : (
              <figure className={`mail-said${row.out ? "" : " theirs"}`}>
                {!row.out && (
                  <figcaption className="t-caption">
                    {side.stranger
                      ? "A stranger's words, as text."
                      : `${side.name}'s words, as text.`}{" "}
                    {text.includes("⟦") && REMARKS}
                  </figcaption>
                )}
                <Words text={text} />
              </figure>
            )}
            {unseen > 0 && (
              <figure className="mail-said">
                <figcaption className="t-caption">
                  {plural(unseen, "sign that nobody sees was", "signs that nobody sees were")} taken
                  out of it.{unseenText && " They say:"}
                </figcaption>
                {unseenText && <Words text={unseenText} />}
              </figure>
            )}
          </>
        )}
      </QueryState>
      <div className="mail-ways">
        {one.data?.turn && (
          <a className="t-link" href={peekHref({ kind: "turn", id: one.data.turn })}>
            The turn it was written in →
          </a>
        )}
        {mayHaveTurn(row) && <ItsTurn row={row} agent={agent.handle} />}
        {one.data?.original && (
          <span className="row gap-1 wrap">
            <a className="t-link" href={`/email/messages/${pathSegment(row.id)}/original`} download>
              Download the original
            </a>
            {!row.out && <span className="t-caption">A file that came by email can do harm.</span>}
          </span>
        )}
      </div>
    </>
  );
}

/** What somebody wrote, cut until a press where it is long. */
function Words({ text }: { text: string }) {
  const [whole, setWhole] = useState(false);
  const drawn = whole ? text : clipUtf8(text, DRAWN_BYTES);
  return (
    <>
      <div className="mail-words">{drawn}</div>
      {drawn !== text && (
        <Button size="small" variant="ghost" onClick={() => setWhole(true)}>
          Show all
        </Button>
      )}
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
