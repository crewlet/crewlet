/**
 * The Inbox: the place a person acts on what reached them, built around the
 * decisions waiting on them.
 *
 * # A list, and each item read in full beside it
 *
 * The left column is ONE list in a fixed order (`InboxColumn.tsx`): Needs
 * you first (the asks put to this person and the executors parked on a
 * question to them, from the engine's `decisions`; the seats stopped on a
 * spent budget; and the engine conditions a person decides,
 * `lib/attention.ts` with `where: seat`), then Updates, what reached them and
 * is not read yet, as a closed, counted group ("Updates 12") that the reader
 * opens. Decisions come first because they are what only this person can
 * unblock; they are never interleaved with the updates by time, which would
 * eventually rank "a task you watch moved" above the CEO asking whether to
 * hold a release, and the updates are closed on every visit because they
 * are many. Opened, Updates' rows step with `j` and `k` like any other; a
 * link that names one of them opens the group. Mark all read, Snoozed, the
 * frame's badge and Home's Updates count them whether the group is open or
 * not. What was snoozed and what was read already are two quiet links at the
 * end, read when they are opened.
 *
 * The right column is the open row read in full, top to bottom, with the
 * answer to it (`InboxPane.tsx`), and every row opens at its head: the pane
 * is told which row it reads (`ReadingPane`'s `contentKey`), and whatever
 * scrolls it goes back to the row's top, however the row was opened. A task
 * named on a row or in a byline opens beside the inbox, in the frame's side
 * panel.
 *
 * # Every item has its own address
 *
 * `#/inbox/<kind>/<id>` (`inboxItemPath`), and every row links to it. Opening one pushes, so Back
 * steps between items; the screen's own moves replace, the row `#/inbox` opens beside the list
 * among them. A notice no loaded page holds is read by
 * its id (`inbox{record}`), and an address nobody holds says so rather than opening another.
 *
 * # Whatever runs the tracker
 *
 * Updates, Snoozed and Earlier are the native domains' notices, composed by the engine (`inbox`):
 * Worklet's, Gitlet's and the comments on artifacts every company keeps, so every reader with a
 * record is asked whatever runs the tracker; Mark all read marks them. Needs you stays, because
 * what fills it without Worklet still arrives: the seats stopped on a
 * spent budget and the engine's conditions (the agents and budget pushes) and
 * the executors parked on a question (`decisions`, which answers them
 * whatever runs the tracker). So does Answered, for the executors' questions
 * the person answered (`answered_decisions`, which lists those on every company).
 *
 * # What is answered moves to Answered, and the next item opens
 *
 * An answered question or run leaves Needs you at once for the Answered
 * group, at its head, marked Answered with the answer under the question, and
 * the next thing to deal with opens in the pane in the same moment; one polite
 * announcement says both ("Answered. Next: …"). Held in place until the reader
 * left, a done row stood among the open ones, and the next item waited on a
 * timer. An answer the engine has accepted and not yet settled is the one
 * kept where it stands ([PaneProps.onSettled]'s `hold`), shown as sent. A
 * read or snoozed update shows its new state, and a moment later
 * (`ADVANCE_MS`) the next item opens, unless the reader has already moved
 * on. The next item is never a row in a closed group: with Needs you empty
 * and Updates closed, the pane says All clear rather than opening an update.
 *
 * # What was answered before stays to be looked back at
 *
 * The asks put to the reader and closed in the last week
 * (`answered_decisions`, by them or by somebody else), and the executors'
 * questions they answered in it, are a closed, counted Answered group after
 * Updates. Opened, its rows step with `j` and `k` like any other; a question
 * answered on this visit is in Needs you instead, never twice, and one the
 * engine already lists as answered is not in Needs you as well. An answered
 * question opens in the same pane whichever asked it, with who answered it;
 * an ask's adds what the asker has done with it since, and a run's the
 * options it offered with the chosen one marked.
 *
 * # Every mark is a gesture, made as you
 *
 * Mark as read, Snooze and "Mark all read" each name exactly what they mark
 * (`mark_inbox{read}`, `{snooze}`, `{read_through}` at the newest update
 * loaded) as the person signed in (ADR-0024), on the record they are kept
 * under (`ViewerState.owner`, `iam.RecordOwner`). The engine changes that and
 * nothing else, and the list is re-read at the position the write answered
 * with, so a row moves only once the engine says it has.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Callout, InlineCode, Link, announce, useMediaMatch, useScreenBelow } from "@crewlethq/ui";
import { CheckGlyph } from "@crewlethq/icons/glyphs";
import { href, useNavigator, useRoute } from "~/app/router.tsx";
import { inboxItemPath, resolve } from "~/app/routes.ts";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { usePageCoverage } from "~/app/Shell.tsx";
import { useFillScreen } from "~/app/fill.tsx";
import { useKeymap } from "~/app/keymap.ts";
import { PHONE_BREAKPOINT } from "~/app/layout.ts";
import { RefusalNote, WriteButton } from "~/components/WriteButton.tsx";
import { decisionSubjects, seatConditionsOf } from "~/lib/decisions.ts";
import { QueryState } from "~/components/common.tsx";
import { UnboundRemedy } from "~/components/UnboundRemedy.tsx";
import { useQuery } from "~/lib/useQuery.ts";
import { useAct } from "~/lib/useAct.ts";
import { useViewer } from "~/lib/viewer.ts";
import { useServicesRun } from "~/lib/services.ts";
import { useNow } from "~/lib/clock.ts";
import { useAgents, useOrg } from "~/lib/store-hooks.ts";
import { indexOrg } from "~/lib/seats.ts";
import { conditionKey, conditionsToDecide, watchedIn } from "~/lib/attention.ts";
import { useAttentionSplit, useUnwatched } from "~/lib/useAttention.ts";
import { INBOX_PAGE } from "~/lib/useInboxCounts.ts";
import { useAssistantContext } from "~/app/assistant/useAssistantContext.ts";
import { useStableList } from "~/lib/useStableList.ts";
import {
  InboxColumn,
  rowSpoken,
  taskTitleOf,
  titleOf,
  type Settled as Given,
} from "./InboxColumn.tsx";
import { NotifyLine } from "./NotifyLine.tsx";
import type { AskAnswer } from "~/components/answers.tsx";
import { InboxPane } from "./InboxPane.tsx";
import { usePagedInbox } from "./pages.ts";
import {
  answeredRows,
  earlierOf,
  holdingLead,
  inboxQuiet,
  inboxResources,
  inboxSelection,
  inboxRows,
  isNoticeRow,
  legacyRowKey,
  nextAfter,
  noticeKeyRecord,
  noticeRows,
  pairAnswered,
  questionOf,
  readThrough,
  rowItem,
  rowKey,
  rowNamed,
  type InboxRow,
  type ReadThrough,
} from "./model.ts";

/**
 * The beat the Inbox's reads poll on, each of them asked on the push for the
 * reader's record as well (`refetchOnInboxOf`). For the notices the beat is
 * the backstop for a push lost to a reconnect. For the decisions it is also
 * the beat for what moves them with no notice to the reader: an ask put to
 * them comes on the push, a parked executor's question does not
 * (`lib/decisions.ts`).
 */
const INBOX_POLL_MS = 30_000;

/**
 * How long a settled item stays open, showing what happened, before the next
 * one opens: long enough to see the outcome land, short enough that a reader
 * working down the list never waits on it.
 */
export const ADVANCE_MS = 700;

/**
 * A row answered here: how and with what, and where the lists place it
 * ([SettledRow]). HELD where it stood in Needs you until the engine settles
 * it, at its place among the rows there; or MOVED into the Answered group,
 * settled for good, in the order it moved on this visit.
 */
type Settled = Given &
  ({ row: InboxRow; moved?: false; at: number } | { row: InboxRow; moved: true; order: number });

/**
 * Needs you with the rows answered here put back where they stood. The engine
 * drops an answered ask from `decisions` at the next read, and a row that
 * vanished the moment it was answered left the reader no sign the answer had
 * landed.
 */
/** A row's key, for [useStableList]. */
const rowKeyOf = (row: InboxRow) => row.key;

function keepSettled(
  needs: readonly InboxRow[],
  settled: ReadonlyMap<string, Settled>,
): InboxRow[] {
  const out = [...needs];
  const present = new Set(out.map((r) => r.key));
  // ONLY WHAT IS HELD stays where it stood: a settled answer has moved to
  // Answered ([pairAnswered]).
  const held = [...settled.values()]
    .flatMap((s) => (!s.moved && !present.has(s.row.key) ? [s] : []))
    .sort((a, b) => a.at - b.at);
  for (const s of held) out.splice(Math.min(s.at, out.length), 0, s.row);
  return out;
}

export function Inbox() {
  const viewer = useViewer();
  const now = useNow();
  const org = useOrg();
  const agents = useAgents();
  const nav = useNavigator();
  const index = useMemo(() => indexOrg(org), [org]);
  const zone = org?.timezone;
  const phone = useMediaMatch(`(width < ${PHONE_BREAKPOINT}px)`);
  // ONE PANE WHERE THE SCREEN IS NARROW, the list or the open row with Back:
  // on a phone, and beside an assistant the reader opened, which can leave a
  // desktop window's screen a phone's width. The SCREEN'S width, as the
  // stylesheet's `@container page` rule reads it, never the window's.
  const single = useScreenBelow(PHONE_BREAKPOINT);
  // THE LIST AND THE PANE EACH SCROLL ON THEIR OWN, so the screen takes the
  // window's height rather than growing the page, above a phone, where the
  // page scrolls as any other.
  useFillScreen(!phone);

  // THE OPEN ITEM IS THE ADDRESS'S; what the quiet links opened is this visit's.
  const route = useRoute();
  const where = resolve(route.path);
  const open = where.resolved && where.screen === "inbox" ? (where.item ?? "") : "";
  // A `?row=` ADDRESS names an item the earlier way, and is replaced by the item's own.
  const legacy = route.query.get("row");
  useEffect(() => {
    if (legacy !== null) nav.replace(inboxItemPath(legacyRowKey(legacy)));
  }, [legacy, nav]);
  const [snoozedOpen, setSnoozedOpen] = useState(false);
  const [earlierOpen, setEarlierOpen] = useState(false);

  // A RECORD OF THEIR OWN: anybody signed in, bound to a seat or not, is
  // asked by the name their record is kept under (`ViewerState.owner`). Asked
  // by `handle`, an unbound reader had no inbox here at all while their
  // assistant wrote notices to their login. PUSHED AS WELL AS POLLED: the
  // engine sends `inbox_changed` when a committed batch moves that record
  // (`refetchOnInboxOf`), and the poll stays, because a frame lost to a
  // reconnect is never sent again.
  const owner = viewer.owner;
  const bound = owner !== "";
  // THE NOTICES ARE EVERY NATIVE DOMAIN'S, composed by the engine (`inbox`), each under its own
  // permission: Worklet's, Gitlet's and the comments on artifacts every company keeps, so they are
  // asked for every reader with a record, whatever the company runs.
  const runs = useServicesRun();
  // EVERY LIST A ROW OPENS FROM ASKS FOR `cards`: what an opened code notice
  // draws beyond the notice — the change's description, its open findings and
  // where its merge stands — which the engine judges after it composes the
  // page, for the notices the page keeps. A read that opens nothing (the
  // Snoozed link's count below, the frame's badge, Home's Updates) asks for
  // none, so it judges nothing.
  const updatesRead = useQuery(
    "inbox",
    bound
      ? { handle: owner, limit: INBOX_PAGE, unread: true, snoozed: "exclude", cards: true }
      : undefined,
    { enabled: bound, pollMs: INBOX_POLL_MS, refetchOnInboxOf: owner },
  );
  usePageCoverage(updatesRead.data);
  // THE SNOOZED COUNT IS READ WHETHER OR NOT THE LIST IS OPEN, because the link
  // says it; `only` IS WHAT WAS PUT OFF, and nothing else. It draws no row, so
  // it is read bare.
  const snoozedCount = useQuery(
    "inbox",
    bound ? { handle: owner, limit: INBOX_PAGE, snoozed: "only" } : undefined,
    { enabled: bound, pollMs: INBOX_POLL_MS, refetchOnInboxOf: owner },
  );
  // THE SNOOZED LIST IS READ ONLY ONCE IT IS OPENED, with the cards its rows
  // open onto.
  const snoozed = usePagedInbox(
    bound && snoozedOpen
      ? { handle: owner, limit: INBOX_PAGE, snoozed: "only", cards: true }
      : undefined,
    INBOX_POLL_MS,
    owner,
  );
  // EARLIER IS READ ONLY ONCE IT IS OPENED: every notice not snoozed, of which
  // the read ones are listed (`earlierOf`).
  const earlier = usePagedInbox(
    bound && earlierOpen
      ? { handle: owner, limit: INBOX_PAGE, unread: false, snoozed: "exclude", cards: true }
      : undefined,
    INBOX_POLL_MS,
    owner,
  );
  // ON THE PUSH, as the frame's count is (`lib/decisions.ts`): on its poll
  // alone, Needs you would draw an ask put to the reader up to a beat after
  // the sidebar's badge counts it.
  const decisions = useQuery("decisions", undefined, {
    enabled: bound,
    pollMs: INBOX_POLL_MS,
    refetchOnInboxOf: owner,
  });
  // WHAT WAS ANSWERED LATELY, asked whatever runs the tracker: the asks are
  // Worklet's, but an executor's question is answered here on every company,
  // and the engine lists those it took beside the asks. ON THE SAME PUSH:
  // they are the asks `decisions` stopped listing, paired with its
  // ([pairAnswered]), so one the push takes out of Needs you lands here then.
  const answeredRead = useQuery("answered_decisions", undefined, {
    enabled: bound,
    pollMs: INBOX_POLL_MS,
    refetchOnInboxOf: owner,
  });
  const [answeredOpen, setAnsweredOpen] = useState(false);
  // UPDATES ARE CLOSED ON EVERY VISIT, and only the reader opens them (or a
  // link naming one of their rows): an answer's advance never does.
  const [updatesOpen, setUpdatesOpen] = useState(false);
  // A TOGGLE OF ANSWERED IS THE ARRIVAL SEEN: opened, the group draws the row
  // that landed in it without a wash of its own, and closed, it has nothing
  // new left to show.
  const toggleAnswered = useCallback((open: boolean) => {
    setAnsweredOpen(open);
    setArrived(undefined);
  }, []);
  // THE SNOOZE BOUND, so a preset the engine would refuse is never offered:
  // Worklet's person record states it, and Gitlet and the artifacts keep the
  // same rule (internal/inbox's MaxSnoozeAhead).
  const person = useQuery("work_person", bound && runs.tracker ? { handle: owner } : undefined, {
    enabled: bound && runs.tracker,
  });
  // THE PLATFORM NOTICES THIS READER PUT OFF are not in Needs you and count
  // nowhere, and are listed under Put off with the way back (`lib/putOff.ts`).
  const { shown: attention, putOff: putOffItems } = useAttentionSplit();
  const [putOffOpen, setPutOffOpen] = useState(false);
  const unwatched = useUnwatched();
  // WHAT AGENT WORK WAITS ON THE READER, My work's own count, so the Inbox
  // leads with it when an item they hold or a question put to them holds any:
  // on the push, as My work asks it, since a question an agent puts to them
  // holds its item on them and lands as a notice (`asked`).
  const mine = useQuery("work_my_work", bound && runs.tracker ? { handle: owner } : undefined, {
    enabled: bound && runs.tracker,
    pollMs: INBOX_POLL_MS,
    refetchOnInboxOf: owner,
  });
  const holding = holdingLead(mine.data?.holding_agents);

  const rows = useMemo(
    () =>
      inboxRows({
        // EVERY SEAT STOPPED ON ITS BUDGET, not only the ones this reader can
        // raise or hand on: Home counts the rest as conditions that need a
        // look and sends the reader here, and a list that dropped them would
        // be the one place that count is not drawn. The row's own controls
        // say why a reader who cannot act cannot.
        subjects: bound ? decisionSubjects(decisions.data, seatConditionsOf(agents)) : [],
        conditions: conditionsToDecide(attention),
        notices: bound ? (updatesRead.data?.notices ?? []) : [],
      }),
    [bound, decisions.data, agents, attention, updatesRead.data],
  );

  // THE ROWS DRAWN LAST, WHERE NOTHING IN THEM CHANGED. They are derived
  // from the seats' live state, which the engine pushes many times a second
  // while a seat works: rows rebuilt on each push, alike in every field, made
  // every row draw again, and a condition that came and went with each push
  // moved the rows below it (useStableList).
  const needsNow = useStableList(rows.needs, rowKeyOf);
  const othersNow = useStableList(rows.others, rowKeyOf);
  const updates = useStableList(rows.updates, rowKeyOf);
  const [settled, setSettled] = useState<ReadonlyMap<string, Settled>>(new Map());
  // THE ROW THAT HAS JUST LANDED IN ANSWERED, which washes the group's
  // heading (and the row, where the group is open): set by an answer, never
  // on a first draw, and spent once the reader opens or closes the group.
  const [arrived, setArrived] = useState<string | undefined>(undefined);
  // ANSWERED BEFORE THIS VISIT: a question answered here is in Needs you,
  // and one answered before it is under Answered, never in both places.
  // BOTH OPEN GROUPS ARE ANSWERED THE SAME WAY, so they are paired together
  // and split back by where each row was listed.
  const { needs, others, answered } = useMemo(() => {
    const otherKeys = new Set(othersNow.map(rowKeyOf));
    const paired = pairAnswered(
      keepSettled([...needsNow, ...othersNow], settled),
      answeredRows(answeredRead.data),
      settled,
    );
    return {
      needs: paired.needs.filter((r) => !otherKeys.has(r.key)),
      others: paired.needs.filter((r) => otherKeys.has(r.key)),
      answered: paired.answered,
    };
  }, [needsNow, othersNow, settled, answeredRead.data]);
  const snoozedRows = snoozedOpen && snoozed.notices ? noticeRows(snoozed.notices) : null;
  const putOffRows: InboxRow[] = putOffItems
    .filter((item) => conditionsToDecide([item]).length > 0)
    .map((item) => ({ kind: "condition", key: conditionKey(item.id), at: item.at, item }));
  const earlierRows =
    earlierOpen && earlier.notices ? noticeRows(earlierOf(earlier.notices)) : null;
  const order: InboxRow[] = [
    ...needs,
    ...others,
    ...(updatesOpen ? updates : []),
    ...(answeredOpen ? answered : []),
    ...(putOffOpen ? putOffRows : []),
    ...(snoozedRows ?? []),
    ...(earlierRows ?? []),
  ];
  // AN ANSWERED ROW THE ADDRESS NAMES OPENS ITS GROUP, so the open row is
  // never one the list is hiding: a link to an answer, or a return to one.
  // NOT ONE ANSWERED HERE: the next item opens with it, and the row it left
  // lands in the closed group's count rather than opening the group. Where
  // nothing is left to open, the move opens the group itself ([settle]).
  useEffect(() => {
    if (open && !answeredOpen && !settled.get(open)?.moved && rowNamed(answered, open)) {
      setAnsweredOpen(true);
    }
  }, [open, answeredOpen, answered, settled]);
  // AN UPDATE THE ADDRESS NAMES OPENS ITS GROUP, for the same reason.
  useEffect(() => {
    if (open && !updatesOpen && updates.some((r) => r.key === open)) setUpdatesOpen(true);
  }, [open, updatesOpen, updates]);
  // AND SO DOES A NOTICE PUT OFF, which a link may name as well.
  useEffect(() => {
    if (open && !putOffOpen && putOffRows.some((r) => r.key === open)) setPutOffOpen(true);
  }, [open, putOffOpen, putOffRows]);

  // THE OPEN ROW: the one the URL names, or, beside the list (never in one
  // pane, where the pane replaces it), the first one not yet dealt with, so the pane
  // is never an empty box beside a list with something in it. A row the URL
  // names that has just LEFT the list (an update read a moment ago) stays open
  // until the next one opens: what happened to it is what the pane shows. A
  // row ANSWERED HERE that the engine has since listed as answered is its
  // row, found by the question the two share ([pairAnswered]): a run's
  // answered row is keyed by the launch that asked as well as its turn.
  const held = useRef<InboxRow | null>(null);
  const movedHere = settled.get(open);
  const listed =
    rowNamed(order, open) ??
    rowNamed(updates, open) ??
    rowNamed(answered, open) ??
    (movedHere?.moved
      ? answered.find((r) => questionOf(r) === questionOf(movedHere.row))
      : undefined) ??
    (open && held.current?.key === open ? held.current : undefined);
  // A NOTICE NO LOADED PAGE HOLDS is read by its id, read, unread or snoozed.
  const sought = !listed ? noticeKeyRecord(open) : null;
  const lone = useQuery(
    "inbox",
    bound && sought
      ? { handle: owner, record: sought, snoozed: "include", cards: true }
      : undefined,
    { enabled: bound && sought !== null, refetchOnInboxOf: owner },
  );
  const loneRow = sought && lone.data ? rowNamed(noticeRows(lone.data.notices), open) : undefined;
  const named = listed ?? loneRow ?? null;
  // A NOTICE READ BY ITS ID OPENS THE GROUP IT IS IN, as a listed one does.
  const loneState =
    loneRow && isNoticeRow(loneRow)
      ? loneRow.notice.snoozed
        ? "snoozed"
        : loneRow.notice.read
          ? "read"
          : ""
      : "";
  useEffect(() => {
    if (loneState === "snoozed") setSnoozedOpen(true);
    else if (loneState === "read") setEarlierOpen(true);
  }, [sought, loneState]);
  // EVERY READ THAT COULD HOLD IT HAS ANSWERED, and nothing does: the item is gone or not
  // this reader's, which the pane says rather than opening another.
  const everyRead =
    org !== null &&
    !(bound && (decisions.loading || updatesRead.loading || answeredRead.loading)) &&
    !(sought !== null && lone.loading);
  const missing = open !== "" && named === null && everyRead && !(sought !== null && lone.error);
  const seeking = open !== "" && named === null && !missing;
  const selected =
    named ??
    (single || open
      ? null
      : (order.find((r) => r.kind !== "answered" && !settled.has(r.key)) ?? order[0] ?? null));
  useEffect(() => {
    if (selected) held.current = selected;
  }, [selected]);
  // THE ROW OPENED FOR THE READER TAKES ITS ADDRESS in place of `#/inbox`, once every read has
  // answered, so it has a link and Back still leaves the inbox in one step.
  const chosen = !open && legacy === null && everyRead ? (selected?.key ?? "") : "";
  useEffect(() => {
    if (chosen) nav.replace(inboxItemPath(chosen));
  }, [chosen, nav]);
  // THE OPEN ROW IS IN VIEW in the list, however it opened: a link, Back, or `j` and `k`.
  useEffect(() => {
    document
      .querySelector(".inbox-list .crewlet-inbox-row__control[aria-current='true']")
      ?.scrollIntoView?.({ block: "nearest" });
  }, [selected?.key]);
  // WHAT NEEDS YOU IS ABOUT, named for the assistant: the screen's list is
  // built here and no route answers it, so a question asked on this screen
  // reads these records rather than the task notices alone. The row the
  // reader opened is its selection, so a brief asked now is of that row.
  useAssistantContext({ resources: inboxResources(needs), selection: inboxSelection(named) });

  // THE NEXT ROW, once the open one is settled. Read from refs when the timer
  // fires rather than from this render: by then the list has been re-read.
  const live = useRef({ open, order, settled, index });
  live.current = { open, order, settled, index };
  // OPENING AN ITEM PUSHES, so Back returns to the one before; the pane's Back on a narrow
  // screen steps back to the list it came from.
  const fromList = useRef(false);
  const openRow = useCallback(
    (key: string) => {
      if (key === live.current.open) return;
      fromList.current = live.current.open === "";
      nav.to(inboxItemPath(key));
    },
    [nav],
  );
  const backToList = useCallback(() => {
    if (fromList.current) nav.back();
    else nav.to(["inbox"]);
    fromList.current = false;
  }, [nav]);

  // THE MOVES ON THIS VISIT, counted, so Answered's head is in the order the
  // rows moved ([pairAnswered]): a run's answer is held as sent before it
  // moves, and its entry was made before rows answered in the meantime.
  const moves = useRef(0);
  // WHAT HAS MOVED, written as each answer moves rather than read off the
  // last draw: two answers told in one tick both met a draw that had moved
  // neither, so each moved the row, announced it and opened the next.
  const moved = useRef(new Set<string>());
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  const settle = useCallback(
    (row: InboxRow, label: string | null, answer?: AskAnswer, hold?: boolean) => {
      if (hold) {
        // KEPT OPEN: marked with the label where it stands, or the label
        // taken back, and no move to the next row. See [PaneProps.onSettled].
        setSettled((was) => {
          const next = new Map(was);
          if (!label) {
            next.delete(row.key);
            return next;
          }
          const at = live.current.order
            .filter((r) => !isNoticeRow(r) && r.kind !== "answered")
            .findIndex((r) => r.key === row.key);
          const given: Settled = { label, row, at: Math.max(0, at) };
          if (answer) given.answer = answer;
          return next.set(row.key, given);
        });
        return;
      }
      const before = live.current.order.map((r) => r.key);
      if (label) {
        // ONCE: a second word on a row already moved (a press repeated before
        // the list drew again) answers nothing and moves nobody on twice.
        if (moved.current.has(row.key)) return;
        moved.current.add(row.key);
        const given: Settled = { label, row, moved: true, order: ++moves.current };
        if (answer) given.answer = answer;
        setSettled((was) => new Map(was).set(row.key, given));
        setArrived(row.key);
        // THE NEXT THING TO DEAL WITH OPENS NOW, never one answered before
        // (the Answered group's rows), and the move is said once.
        const order = live.current.order;
        const next = nextAfter(
          row.key,
          before,
          before,
          new Set([
            ...live.current.settled.keys(),
            ...moved.current,
            ...order.filter((r) => r.kind === "answered").map((r) => r.key),
          ]),
        );
        const coming = next ? order.find((r) => r.key === next) : undefined;
        announce(
          coming
            ? `Answered. Next: ${rowSpoken(coming, live.current.index)}`
            : "Answered. Nothing else is waiting on you.",
        );
        window.clearTimeout(timer.current);
        // NOTHING LEFT TO OPEN: the row stays open on its outcome, and the
        // group it moved to opens on it, so the list never hides the open row.
        if (next) nav.replace(inboxItemPath(next));
        else setAnsweredOpen(true);
        return;
      }
      // NAMED FIRST, so the row stays open while it leaves the list.
      if (live.current.open !== row.key) nav.replace(inboxItemPath(row.key));
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => {
        const { open: now, order: after, settled: done } = live.current;
        // THE READER MOVED ON: the advance is theirs now, not this one's.
        if (now !== row.key) return;
        // NEVER INTO WHAT WAS ANSWERED BEFORE: the next item is the next
        // thing to deal with.
        const next = nextAfter(
          row.key,
          before,
          after.map((r) => r.key),
          new Set([
            ...done.keys(),
            ...after.filter((r) => r.kind === "answered").map((r) => r.key),
          ]),
        );
        if (next) nav.replace(inboxItemPath(next));
      }, ADVANCE_MS);
    },
    [nav],
  );

  // j AND k STEP THROUGH THE LIST, opening each row in the pane.
  const at = selected ? order.findIndex((r) => r.key === selected.key) : -1;
  useKeymap({
    "list.next": {
      run: () => {
        const next = order[Math.min(order.length - 1, at + 1)];
        if (next) openRow(next.key);
      },
      when: order.length > 0,
    },
    "list.previous": {
      run: () => {
        const prev = order[Math.max(0, at - 1)];
        if (prev) openRow(prev.key);
      },
      when: order.length > 0,
    },
  });

  // THE TASKS' TITLES, in one read for every row that does not carry its own:
  // a notice names its task by key and id alone. The read is by key, and a key
  // two tasks hold answers both, so a title is filed under its task's ID and
  // under its key only for the task that claimed it ([titleOf]).
  const keys = useMemo(() => {
    const wanted = new Set<string>();
    for (const r of [...order, ...(selected ? [selected] : [])]) {
      const key = rowKey(r);
      if (key && !taskTitleOf(r)) wanted.add(key);
    }
    return [...wanted].sort();
  }, [order, selected]);
  const tasks = useQuery(
    "work_items",
    keys.length > 0 ? { key: keys.join(","), show_closed: true, limit: keys.length } : undefined,
    { enabled: keys.length > 0 },
  );
  const titles = useMemo(() => {
    const out = new Map<string, string>();
    for (const t of tasks.data?.items ?? []) {
      out.set(t.id, t.title);
      if (!t.key_collision) out.set(t.key, t.title);
    }
    return out;
  }, [tasks.data]);

  const loaded = updatesRead.data?.notices ?? [];
  // EVERY READ THE LIST STANDS ON HAS ANSWERED: the live state the conditions
  // are measured over (the org's snapshot), and the reader's own decisions
  // and updates. Until then the list is loading, never quiet.
  const allAnswered = org !== null && !(bound && (decisions.loading || updatesRead.loading));
  const quiet = inboxQuiet({
    answered: allAnswered,
    answer: updatesRead.data,
    bound,
    // A FAILED VIEWER READ ASKED NOTHING, so nothing was checked and clear.
    error: Boolean(updatesRead.error || decisions.error || viewer.failed),
    shown: needs.length + others.length + updates.length,
    watched: watchedIn("seat", unwatched),
  });
  const showList = !single || !open;
  const showPane = !single || open !== "";
  // THE ANSWER GIVEN TO THE OPEN ROW, where it moved to Answered and the
  // engine has not listed it yet: the pane draws it in place of the controls
  // that gave it, which would answer the question again.
  const selectedHere = selected ? settled.get(selected.key) : undefined;
  const answeredHere =
    selected?.kind === "decision" && selectedHere?.moved ? selectedHere.answer : undefined;
  const given = useMemo(
    () =>
      new Map(
        [...settled].map(([key, s]) => {
          const told: Given = { label: s.label };
          if (s.answer) told.answer = s.answer;
          if (s.moved) told.moved = true;
          return [key, told] as const;
        }),
      ),
    [settled],
  );

  return (
    <div className="inbox-frame" data-phone-pane={single && open ? "true" : undefined}>
      {/* MARK ALL READ IS EVERY SOURCE'S, drawn for every reader since every
          company keeps artifacts, and held with its reason where there is
          nothing of theirs to mark. */}
      <PageActions>
        <MarkAllRead through={bound ? readThrough(loaded) : NOTHING_TO_READ} />
      </PageActions>

      {/* THREE VIEWER STATES, three sentences, and an unbound reader's says
          what binding would add (`UnboundRemedy`): it is a service account or
          a token's session, ordinary, never a person, since every person holds
          a human seat. The conditions a person decides are listed for all
          three, which is why the screen is not simply locked. */}
      {viewer.failed !== null ? (
        // WHO THE READER IS COULD NOT BE READ, so neither could their updates
        // or decisions: said, with its Try again, rather than a list with its
        // groups silently missing.
        <QueryState error={viewer.failed} refusal={viewer.failedRefusal} loading={false} />
      ) : viewer.anonymous ? (
        <Callout variant="warning" className="inbox-callout">
          Nobody is signed in. Sign in to see your updates and decisions.
        </Callout>
      ) : viewer.unbound ? (
        <Callout variant="info" className="inbox-callout">
          You are <InlineCode>{viewer.login}</InlineCode> and not bound to a seat, so these are the
          updates kept under that login. <UnboundRemedy />
        </Callout>
      ) : null}
      {holding && (
        <Callout
          variant="info"
          className="inbox-callout"
          action={<Link href={href(["me", "holding-up"])}>See what they wait on</Link>}
        >
          {holding}
        </Callout>
      )}

      <div className="inbox-panes">
        {showList && (
          <InboxColumn
            needs={needs}
            others={others}
            putOff={{ rows: putOffRows, open: putOffOpen, onOpenChange: setPutOffOpen }}
            updates={{ rows: updates, open: updatesOpen, onOpenChange: setUpdatesOpen }}
            snoozed={{
              rows: snoozedRows,
              more: snoozed.more,
              open: snoozedOpen,
              onOpenChange: setSnoozedOpen,
            }}
            snoozedCount={
              snoozedCount.data
                ? {
                    count: snoozedCount.data.notices.length,
                    floor: Boolean(snoozedCount.data.next_cursor),
                  }
                : null
            }
            earlier={{
              rows: earlierRows,
              more: earlier.more,
              open: earlierOpen,
              onOpenChange: setEarlierOpen,
            }}
            onEarlierMore={earlier.next}
            settled={given}
            answered={{
              rows: answered,
              open: answeredOpen,
              onOpenChange: toggleAnswered,
              arrived,
            }}
            reader={owner}
            selected={selected?.key ?? ""}
            onOpen={openRow}
            titles={titles}
            index={index}
            now={now}
            loading={!allAnswered}
            quiet={quiet}
            more={Boolean(updatesRead.data?.next_cursor)}
            bound={bound}
            notify={<NotifyLine />}
            refusal={
              // A READ THAT FAILED IS SAID, never drawn as a quiet list: each
              // read's own refusal, where the rows it would have given go.
              (updatesRead.error ||
                decisions.error ||
                answeredRead.error ||
                snoozedCount.error ||
                snoozed.error ||
                earlier.error ||
                lone.error) && (
                <>
                  <QueryState
                    error={updatesRead.error}
                    refusal={updatesRead.refusal}
                    detail={updatesRead.detail}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                  <QueryState
                    error={decisions.error}
                    refusal={decisions.refusal}
                    detail={decisions.detail}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                  <QueryState
                    error={answeredRead.error}
                    refusal={answeredRead.refusal}
                    detail={answeredRead.detail}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                  <QueryState
                    error={snoozedCount.error}
                    refusal={snoozedCount.refusal}
                    detail={snoozedCount.detail}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                  <QueryState
                    error={snoozed.error ?? earlier.error}
                    refusal={snoozed.error ? snoozed.refusal : earlier.refusal}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                  <QueryState
                    error={lone.error}
                    refusal={lone.refusal}
                    detail={lone.detail}
                    loading={false}
                  >
                    {null}
                  </QueryState>
                </>
              )
            }
          />
        )}
        {showPane && (
          <InboxPane
            row={selected}
            missing={missing}
            listEmpty={Boolean(quiet)}
            loading={!allAnswered || seeking}
            index={index}
            now={now}
            zone={zone}
            maxSnoozeAhead={person.data?.max_snooze_ahead}
            title={
              selected ? (titleOf(titles, rowItem(selected)) ?? taskTitleOf(selected)) : undefined
            }
            onBack={single ? backToList : undefined}
            answered={answeredHere}
            onSettled={(label, answer, hold) => selected && settle(selected, label, answer, hold)}
          />
        )}
      </div>
    </div>
  );
}

/** A page with nothing unread on it, from any source. */
const NOTHING_TO_READ: ReadThrough = { tracker: null, code: null, artifacts: null };

/**
 * "Mark all read", which reads EACH SOURCE through the NEWEST UPDATE LOADED of
 * its and nothing past it: an update that arrived after this page was drawn
 * is one the person has not seen. Each domain keeps its own marks on its own
 * log, so the gesture is one write to each source with anything unread here: `mark_inbox` for
 * Worklet's notices, `code_mark_inbox` for Gitlet's and `artifact_mark_inbox` for the artifacts'
 * comments. The list is re-read past every one.
 */
function MarkAllRead({ through }: { through: ReadThrough }) {
  const tracker = useAct("mark_inbox");
  const code = useAct("code_mark_inbox");
  const artifacts = useAct("artifact_mark_inbox");
  // EACH SOURCE WITH ANYTHING UNREAD, in one order, with where it reads through.
  const sent = [
    { write: tracker, at: through.tracker },
    { write: code, at: through.code },
    { write: artifacts, at: through.artifacts },
  ].flatMap(({ write, at }) => (at ? [{ write, at }] : []));
  const nothing = sent.length === 0;
  // THE BUTTON STANDS FOR WHICHEVER WRITE IT SENDS FIRST, so its access and
  // its busy state are that write's; the others' refusals are shown beside it.
  const lead = sent[0]?.write ?? tracker;
  return (
    <>
      <WriteButton
        write={lead}
        size="small"
        variant="ghost"
        leadingIcon={<CheckGlyph size="sm" />}
        showRefusal={false}
        // WHY THE COUNT STAYS, where nothing is left to read: the figure
        // counts the asks waiting on the reader, which an answer clears and a
        // read never does, so "nothing is unread" beside a figure that did
        // not move left the reader guessing.
        blocked={
          nothing
            ? "Nothing on this page is unread. Asks stay in Needs you until they are answered."
            : undefined
        }
        onPress={() => {
          // EACH WRITE WAITS FOR WHAT IT READS THROUGH: the newest notice
          // loaded from a domain is how far this page read that domain's
          // log, so the node that decides the mark is held to having
          // applied it.
          //
          // ONE GESTURE, ONE TOAST: the write the button stands for says
          // "Marked all read", and every other source's runs quiet, its
          // refusal still drawn beside the button. Each raised its own,
          // identical toasts for one press.
          for (const { write, at } of sent) {
            void write.run(
              { read_through: at, seen: at },
              { done: "Marked all read", quiet: write !== lead },
            );
          }
        }}
      >
        Mark all read
      </WriteButton>
      <RefusalNote write={tracker} />
      <RefusalNote write={code} />
      <RefusalNote write={artifacts} />
    </>
  );
}
