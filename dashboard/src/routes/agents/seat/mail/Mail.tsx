/**
 * An agent's Mail tab: what it got and sent by email, and what was refused, for whoever leads it
 * and for administrators.
 *
 * THE LIST IS OF CONVERSATIONS, each where its newest email puts it, made here of the engine's
 * pages of emails. A filter asks for emails in some states, so a conversation stands there by those
 * of its emails alone.
 *
 * AN ADDRESS THAT SOMEBODY LOOKS FOR STANDS IN NO URL: it is kept on this screen and goes to the
 * engine in the question. The open conversation is in the page's address by its id, which says
 * nothing of whose it is.
 *
 * NOTHING HERE REACHES ASK CREWLET (`data-assistant-private`): an email can carry a link that
 * signs somebody in, and what the checks refused must reach no model.
 */

import { useId, useLayoutEffect, useRef, useState } from "react";
import {
  Button,
  Card,
  CopyButton,
  EmptyState,
  Input,
  SegmentedControl,
  Skeleton,
  Tag,
} from "@crewlethq/ui";
import { AtSignGlyph, SearchGlyph, TrashGlyph } from "@crewlethq/icons/glyphs";
import { PRIVATE_ATTRIBUTE } from "~/app/assistant/fields.ts";
import { useParam } from "~/app/router.tsx";
import { PageFailed, QueryState } from "~/components/common.tsx";
import { fmtDateTime, relTime } from "~/lib/format.ts";
import { holdScroll, placeOf, reveal, scrollerOf } from "~/lib/scroller.ts";
import type { Seat } from "~/lib/seats.ts";
import { useQuiet } from "~/lib/useQuiet.ts";
import { keepInView } from "../keepInView.ts";
import { Conversation, CONVERSATION_ID } from "./Conversation.tsx";
import { EraseDialog, type Erasure } from "./EraseDialog.tsx";
import { useEmails } from "./useEmails.ts";
import {
  conversationCameTo,
  conversationsOf,
  filterOf,
  isAddress,
  MAIL_FILTERS,
  noteOf,
  sideOf,
  whyOf,
  type MailFilter,
  type Talk,
} from "./words.ts";
import "~/styles/mail.css";

/** How many emails one page asks for: several of one conversation make one row. */
export const MAIL_PAGE = 100;

export function Mail({
  seat,
  address,
  admin,
  nameOf,
  now,
}: {
  seat: Seat;
  /** The agent's address, "" while the settings have email off. */
  address: string;
  /** Whether the reader is an administrator, who alone erases. */
  admin: boolean;
  nameOf: (handle: string) => string;
  now: number;
}) {
  const [, setOpen] = useParam("email", "", "filter");
  const [show, setShow] = useParam("emails", "all", "filter");
  const [looked, setLooked] = useState("");
  const [erasing, setErasing] = useState<Erasure | null>(null);
  const [erases, setErases] = useState(0);
  const note = useId();
  const filter = filterOf(show);
  const typed = looked.trim();
  const settled = useQuiet(typed);
  // A FIELD THAT WAS EMPTIED looks for nobody at once, and asks no more for whom it held.
  const from = typed && isAddress(settled) ? settled : "";

  return (
    <section
      className="mail-tab"
      aria-label={`${seat.name}'s email`}
      {...{ [PRIVATE_ATTRIBUTE]: "" }}
    >
      <div className="mail-head">
        {address ? (
          <div className="row gap-2 wrap">
            <AtSignGlyph size="sm" />
            <span className="mail-address">{address}</span>
            <CopyButton text={address} label="Copy" title="Copy the address" size="small" />
          </div>
        ) : (
          <p className="t-body">
            Email is off, so {seat.name} has no address. What {seat.name} got and sent before is
            still kept.
          </p>
        )}
        {admin && (
          <Button
            size="small"
            variant="ghost"
            leadingIcon={<TrashGlyph size="sm" />}
            onClick={() => setErasing({ what: "ask" })}
          >
            Erase emails
          </Button>
        )}
      </div>

      <div className="mail-tools">
        <SegmentedControl
          label="Which emails"
          semantics="radio"
          options={MAIL_FILTERS.map(({ value, label }) => ({ value, label }))}
          value={filter.value}
          onValueChange={setShow}
        />
        <div className="mail-look">
          <Input
            inputSize="sm"
            type="search"
            value={looked}
            onChange={(e) => setLooked(e.target.value)}
            onClear={() => setLooked("")}
            clearLabel="Clear the address"
            leading={<SearchGlyph size="sm" />}
            placeholder="Find an address"
            aria-label="Find the emails to and from an address"
            aria-describedby={note}
            autoComplete="off"
            spellCheck={false}
          />
          <span id={note} className="t-caption">
            {typed && settled === typed && !from && "Write the whole address: tom@example.com"}
          </span>
        </div>
      </div>

      <Talks
        // NOTHING STAYS THAT WAS ON THE SCREEN BEFORE AN ERASE, older pages included: any of it may
        // be of an email that is gone, and is asked for anew.
        key={erases}
        seat={seat}
        address={address}
        filter={filter}
        from={from}
        nameOf={nameOf}
        now={now}
        onErase={admin ? setErasing : undefined}
      />

      {erasing && (
        <EraseDialog
          erasure={erasing}
          nameOf={nameOf}
          onClose={() => setErasing(null)}
          onErased={() => {
            setErases((n) => n + 1);
            setOpen("");
          }}
        />
      )}
    </section>
  );
}

/** The conversations of a filter and of an address, and the one that is open. */
function Talks({
  seat,
  address,
  filter,
  from,
  nameOf,
  now,
  onErase,
}: {
  seat: Seat;
  address: string;
  filter: MailFilter;
  /** The address that is looked for, "" for everybody's. */
  from: string;
  nameOf: (handle: string) => string;
  now: number;
  onErase: ((what: Erasure) => void) | undefined;
}) {
  const [open, setOpen] = useParam("email", "", "filter");
  // SET BY A PRESS, read once the chosen conversation has rendered, as a session's is.
  const chose = useRef(false);
  const list = useRef<HTMLDivElement>(null);
  const mails = useEmails({
    agent: seat.handle,
    limit: MAIL_PAGE,
    ...(filter.states.length > 0 ? { state: filter.states.join(",") } : {}),
    ...(from ? { address: from } : {}),
  });
  const talks = conversationsOf(mails.items);
  const first = mails.answers[0];
  const chosen = open ? talks.find((talk) => talk.id === open) : undefined;
  const drawn = chosen !== undefined;
  // NOTHING TO CHOOSE FROM: what is said of that has the whole width.
  const bare = !open && talks.length === 0 && !(mails.loading && !first);
  // THE CHOSEN ROW STAYS IN ITS LIST'S VIEW, once for each choice (`Sessions`).
  const keptFor = useRef("");
  useLayoutEffect(() => {
    if (!open) keptFor.current = "";
    if (!open || !drawn || keptFor.current === open) return;
    keptFor.current = open;
    const row = list.current?.querySelector<HTMLElement>('[aria-pressed="true"]');
    if (list.current && row) keepInView(list.current, row);
  }, [open, drawn]);
  useLayoutEffect(() => {
    if (!open || !chose.current) return;
    chose.current = false;
    const heading = document.getElementById(CONVERSATION_ID);
    reveal(heading, { focus: true });
    // UNDER THE LIST, on a phone, it is short until its emails are there: scrolled to once, it
    // landed half-way down the screen. So the page is held at it while it fills.
    const scroller = scrollerOf(heading);
    if (!heading || !scroller || document.activeElement !== heading) return;
    return holdScroll(scroller, () => placeOf(heading, scroller));
  }, [open]);

  return (
    <div className={bare ? undefined : "split thread-split"}>
      <Card padding="none">
        {mails.loading && !first && (
          // HELD, so that a filter whose answer is there at once draws no grey lines before it.
          <Skeleton variant="text" rows={4} label={`Loading ${seat.name}'s email`} held />
        )}
        <QueryState
          error={mails.error}
          refusal={mails.refusal}
          detail={mails.detail}
          loading={mails.loading && !first}
          held={talks.length > 0}
        >
          {talks.length > 0 ? (
            <div className="list thread-list" ref={list}>
              {talks.map((talk) => (
                <button
                  key={talk.id}
                  type="button"
                  className={`thread-entry as-row${talk.id === open ? " selected" : ""}`}
                  aria-pressed={talk.id === open}
                  onClick={() => {
                    chose.current = talk.id !== open;
                    setOpen(talk.id === open ? "" : talk.id);
                  }}
                >
                  <ConversationRow talk={talk} nameOf={nameOf} now={now} />
                </button>
              ))}
            </div>
          ) : (
            <Nothing seat={seat} address={address} filtered={filter.value !== "all" || !!from}>
              {from ? "No email to or from this address" : filter.none}
            </Nothing>
          )}
          {(mails.more || mails.paging || mails.pageError) && (
            <footer className="panel-foot">
              <Button size="small" variant="secondary" onClick={mails.next} disabled={mails.paging}>
                {mails.paging ? "Loading…" : "Load older emails"}
              </Button>
              {mails.pageError && <PageFailed error={mails.pageError} />}
            </footer>
          )}
        </QueryState>
      </Card>

      {!bare && (
        <Card padding="none" className="thread-detail-card">
          {open ? (
            <Conversation
              // ONE FOR EACH CHOICE: never the last one's emails under this one's subject.
              key={open}
              id={open}
              agent={seat}
              talk={chosen}
              nameOf={nameOf}
              now={now}
              onErase={onErase}
            />
          ) : (
            <EmptyState
              size="compact"
              icon={<AtSignGlyph size={32} />}
              title="Nothing selected"
              description="Choose a conversation."
            />
          )}
        </Card>
      )}
    </div>
  );
}

/**
 * One conversation as its row draws it: whom it is with and about what, when something happened
 * last, and how it stands.
 */
export function ConversationRow({
  talk,
  nameOf,
  now,
}: {
  talk: Talk;
  nameOf: (handle: string) => string;
  now: number;
}) {
  const { newest, letter, stands } = talk;
  const note = noteOf(letter);
  const side = sideOf(letter, nameOf);
  const came = conversationCameTo(talk, now);
  const why = whyOf(stands);
  return (
    <>
      <span className="mail-row-top">
        <bdi className="mail-row-who">{note || side.name}</bdi>
        <span className="t-caption" title={fmtDateTime(newest.at)}>
          {relTime(newest.at, now)}
        </span>
      </span>
      {!note && (
        <span className="t-body clamp">
          <bdi>{letter.subject || "No subject"}</bdi>
        </span>
      )}
      <span className="row gap-1 wrap t-caption">
        <Tag size="xs" variant={came.tone}>
          {came.word}
        </Tag>
        {!note && <span>{side.taken}</span>}
        {side.address && side.address !== side.name && (
          <bdi className="truncate">{side.address}</bdi>
        )}
      </span>
      {why && <span className="t-caption clamp">{why}</span>}
    </>
  );
}

/**
 * The list with nothing in it: under a filter, or because no email of the agent's is kept. Whether
 * nobody ever wrote is known to nobody, since an erase and the time leave nothing behind.
 */
function Nothing({
  seat,
  address,
  filtered,
  children,
}: {
  seat: Seat;
  address: string;
  filtered: boolean;
  children: string;
}) {
  const icon = <AtSignGlyph size={32} />;
  if (filtered) {
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title={children}
        description="All shows every email that is kept."
      />
    );
  }
  if (!address) {
    return (
      <EmptyState
        size="compact"
        icon={icon}
        title="Nothing is kept"
        description={`No email of ${seat.name}'s is left.`}
      />
    );
  }
  return (
    <EmptyState
      size="compact"
      icon={icon}
      title={`No email of ${seat.name}'s is here`}
      description={`Write to ${address} to try it.`}
    />
  );
}
