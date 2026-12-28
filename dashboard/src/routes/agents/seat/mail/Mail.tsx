/**
 * An agent's Mail tab: what it got and sent by email, and what was refused, for whoever leads it
 * and for administrators.
 *
 * THE LIST IS OF CONVERSATIONS, each by its newest email, made here of the engine's pages of
 * emails. A filter asks for emails in some states, so a conversation stands there by the newest
 * of those.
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
import type { EmailRow } from "~/contract/email.ts";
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
  conversationOf,
  conversationsOf,
  filterOf,
  isAddress,
  MAIL_FILTERS,
  sideOf,
  whyOf,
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
  const [open, setOpen] = useParam("email", "", "filter");
  const [show, setShow] = useParam("emails", "all", "filter");
  const [looked, setLooked] = useState("");
  const [erasing, setErasing] = useState<Erasure | null>(null);
  // SET BY A PRESS, read once the chosen conversation has rendered, as a session's is.
  const chose = useRef(false);
  const list = useRef<HTMLDivElement>(null);
  const note = useId();
  const filter = filterOf(show);
  const typed = looked.trim();
  const settled = useQuiet(typed);
  // A FIELD THAT WAS EMPTIED looks for nobody at once, and asks no more for whom it held.
  const from = typed && isAddress(settled) ? settled : "";
  const mails = useEmails({
    agent: seat.handle,
    limit: MAIL_PAGE,
    ...(filter.states.length > 0 ? { state: filter.states.join(",") } : {}),
    ...(from ? { address: from } : {}),
  });
  const rows = conversationsOf(mails.items);
  const first = mails.answers[0];
  const chosen = open ? mails.items.find((row) => conversationOf(row) === open) : undefined;
  const drawn = chosen !== undefined;
  // NOTHING TO CHOOSE FROM: what is said of that has the whole width.
  const bare = !open && rows.length === 0 && !(mails.loading && !first);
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

      <div className={bare ? undefined : "split thread-split"}>
        <Card padding="none">
          {mails.loading && !first && (
            <Skeleton variant="text" rows={4} label={`Loading ${seat.name}'s email`} />
          )}
          <QueryState
            error={mails.error}
            refusal={mails.refusal}
            loading={mails.loading && !first}
            held={rows.length > 0}
          >
            {rows.length > 0 ? (
              <div className="list thread-list" ref={list}>
                {rows.map((row) => {
                  const key = conversationOf(row);
                  return (
                    <button
                      key={key}
                      type="button"
                      className={`thread-entry as-row${key === open ? " selected" : ""}`}
                      aria-pressed={key === open}
                      onClick={() => {
                        chose.current = key !== open;
                        setOpen(key === open ? "" : key);
                      }}
                    >
                      <ConversationRow row={row} nameOf={nameOf} now={now} />
                    </button>
                  );
                })}
              </div>
            ) : (
              <Nothing seat={seat} address={address} filtered={filter.value !== "all" || !!from}>
                {from ? "No email to or from this address" : filter.none}
              </Nothing>
            )}
            {(mails.more || mails.paging || mails.pageError) && (
              <footer className="panel-foot">
                <Button
                  size="small"
                  variant="secondary"
                  onClick={mails.next}
                  disabled={mails.paging}
                >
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
                row={chosen}
                nameOf={nameOf}
                now={now}
                onErase={admin ? setErasing : undefined}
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

      {erasing && (
        <EraseDialog
          erasure={erasing}
          nameOf={nameOf}
          onClose={() => setErasing(null)}
          onErased={() => {
            mails.refresh();
            // WHAT IS OPEN MAY BE OF WHAT WENT, also where an address or a day was named.
            setOpen("");
          }}
        />
      )}
    </section>
  );
}

/** One conversation as its row draws it: who, about what, and what its newest email came to. */
export function ConversationRow({
  row,
  nameOf,
  now,
}: {
  row: EmailRow;
  nameOf: (handle: string) => string;
  now: number;
}) {
  const side = sideOf(row.party, nameOf);
  const came = conversationCameTo(row, now);
  const why = whyOf(row);
  return (
    <>
      <span className="mail-row-top">
        <bdi className="mail-row-who">{side.name}</bdi>
        <span className="t-caption" title={fmtDateTime(row.at)}>
          {relTime(row.at, now)}
        </span>
      </span>
      <span className="t-body clamp">
        <bdi>{row.subject || "No subject"}</bdi>
      </span>
      <span className="row gap-1 wrap t-caption">
        <Tag size="xs" variant={came.tone}>
          {came.word}
        </Tag>
        <span>{side.taken}</span>
        {side.address !== side.name && <bdi className="truncate">{side.address}</bdi>}
      </span>
      {why && <span className="t-caption clamp">{why}</span>}
    </>
  );
}

/** The list with nothing in it: under a filter, or before anybody has written at all. */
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
      title={`Nobody has written to ${seat.name} yet`}
      description={`Write to ${address} to try it.`}
    />
  );
}
