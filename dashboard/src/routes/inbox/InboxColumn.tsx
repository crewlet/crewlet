/**
 * The Inbox's list: Needs you, then the closed, counted Updates and Answered
 * groups, then the two quiet links to what was snoozed and what was read
 * already. Updates is closed on every visit, so what waits on the reader is
 * what they see first.
 *
 * AN ANSWER IS SAID, NEVER STRUCK. A row answered here leaves Needs you, its
 * height closing so the rows under it slide up (the kit's group draws it on
 * its way out), and lands at the head of the closed, counted Answered group,
 * whose heading takes a brief wash as it arrives. There it is marked Answered
 * in its head, with what was chosen or written under the question, every word
 * legible. Needs you's count is what is still open, and the group goes with
 * its last row once that row has closed, so the empty state shows in its place
 * rather than a heading over nothing. Answers from before this visit (the
 * last week's, from `answered_decisions`) wait in the same Answered group,
 * each saying who answered and how.
 *
 * EVERY ROW SAYS THE SAME THREE THINGS, whatever it is: WHO (whoever the
 * record names, `iam.ActorFor`: the seat a person or a bound credential writes
 * as, or the login of a credential bound to none), WHAT, in up to three lines
 * and never cut at the edge, and the TASK it is about, as a quiet link of its
 * own under the row that opens the task beside the inbox. A row that drew its
 * kind in a different shape would make a reader learn four lists to read one.
 */

import { memo, useCallback, useState, type ReactNode } from "react";
import {
  ArtifactRef,
  Button,
  EmptyState,
  Tag,
  InboxGroup,
  InboxList,
  InboxMore,
  InboxRow as Row,
  InboxToggle,
  Skeleton,
  Text,
  peekClickHandler,
} from "@crewlethq/ui";
import { CheckGlyph, MessageSquareGlyph } from "@crewlethq/icons/glyphs";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import { KIND_WORDS } from "~/lib/artifacts/words.ts";
import type { AskAnswer } from "~/components/writes.tsx";
import { NamedGlyph } from "@crewlethq/icons/glyphs/registry";
import { accessNote } from "~/lib/decisions.ts";
import { TokenScope } from "~/components/InlineToken.tsx";
import { renderQuoted, renderTokens, type RenderOptions } from "~/lib/markdown.ts";
import { Said } from "~/components/Said.tsx";
import type { OrgIndex } from "~/lib/seats.ts";
import type { ItemRef } from "~/lib/work.ts";
import {
  answerWords,
  answeredPreview,
  answeredTexts,
  artifactHeadline,
  artifactWords,
  askPreview,
  askTexts,
  budgetLine,
  changeWords,
  isNoticeRow,
  moment,
  noticeText,
  noticeTitle,
  rowItem,
  rowKey,
  rowName,
  rowWho,
  shortWhen,
  type AnswerWords,
  type InboxRow,
  type Who,
  titleBeside,
} from "./model.ts";
import { TaskLink } from "./TaskLink.tsx";
import { href } from "~/app/router.tsx";
import { inboxItemPath } from "~/app/routes.ts";
import { INBOX_PAGE } from "~/lib/useInboxCounts.ts";
import { QUESTION_WITHHELD, questionWithheld } from "~/lib/access.ts";
import { heldRunTitle } from "~/lib/heldCall.ts";
import { runAskTexts } from "~/lib/runs.ts";
import { fmtCivilDay } from "~/lib/format.ts";

/** A row dealt with here: how ("Answered"), and the answer that was given. */
export interface Settled {
  label: string;
  answer?: AskAnswer;
  /**
   * Settled for good and moved into Answered: on its way out of Needs you,
   * or gone from it. Absent for an answer held where it stands.
   */
  moved?: boolean;
}

/** The closed group of what was answered, here and before this visit. */
export interface AnsweredGroup {
  rows: readonly InboxRow[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /**
   * The key of the row that has just arrived here, which washes the group's
   * heading (and the row, when the group is open). Absent on a first draw,
   * and once the arrival has been seen.
   */
  arrived?: string | undefined;
}

/** The closed group of what reached the reader and is not read yet. */
export interface UpdatesGroup {
  rows: readonly InboxRow[];
  open: boolean;
  onOpenChange: (open: boolean) => void;
}

/** What the list holds beyond its groups, read only when opened. */
export interface Later {
  /** The rows, or null until the read answers. */
  rows: InboxRow[] | null;
  /** The read stopped at its page with more behind it. */
  more: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}

/** The heading of what the reader may answer that waits on somebody else. */
export const OTHERS_LABEL = "Waiting on others, you can answer";

/** The heading of the platform notices this reader put off on this browser. */
export const PUT_OFF_LABEL = "Put off on this browser";

export function InboxColumn({
  needs,
  others = [],
  putOff,
  updates,
  snoozed,
  snoozedCount,
  earlier,
  onEarlierMore,
  settled,
  answered,
  reader,
  selected,
  onOpen,
  titles,
  index,
  now,
  loading,
  quiet,
  more,
  bound,
  refusal,
}: {
  needs: readonly InboxRow[];
  /**
   * The runs the reader may answer that wait on somebody else, in an open
   * group of their own after Needs you: answered the same way, and never
   * counted as waiting on the reader (`lib/decisions.ts`).
   */
  others?: readonly InboxRow[];
  /**
   * The platform notices this reader put off on this browser, in a closed,
   * counted group: still listed, each with the way back (`lib/putOff.ts`).
   */
  putOff?: UpdatesGroup;
  /** What reached the reader and is not read yet, in its closed group. */
  updates: UpdatesGroup;
  snoozed: Later;
  /** How many notices are snoozed, as a count and whether it is a floor; null until read. */
  snoozedCount: { count: number; floor: boolean } | null;
  earlier: Later;
  /** Read the page of earlier updates after the ones shown. */
  onEarlierMore: () => void;
  /**
   * The rows dealt with here: an answer held where it stands until the engine
   * settles it, and a settled one, now under Answered.
   */
  settled: ReadonlyMap<string, Settled>;
  /** What was answered before this visit, in its closed group. */
  answered: AnsweredGroup;
  /** The reader's own record name, so their answers read "You". */
  reader: string;
  selected: string;
  onOpen: (key: string) => void;
  /** Task titles by id and by unclaimed key ([titleOf]), for a row that carries none. */
  titles: ReadonlyMap<string, string>;
  index: OrgIndex;
  now: number;
  /** Nothing has answered yet. */
  loading: boolean;
  /** What to say instead of rows, or null where rows (or a refusal) are drawn. */
  quiet: { title: string; hint: string } | null;
  /** More unread updates lie past the page. */
  more: boolean;
  /** The reader has a record of their own (`ViewerState.owner`), so there are notices. */
  bound: boolean;
  /** A read's refusal, drawn where its rows would be. */
  refusal?: ReactNode;
}) {
  const [closing, closed] = useClosing(settled);
  // AN ARRIVAL IS WASHED WHERE IT IS SEEN TO LAND. One the list is first
  // drawn with landed before it was there (in one pane, while the open row
  // stood in its place), and is in Answered's count rather than washed again
  // on every way back to the list.
  const [landedBefore] = useState(answered.arrived);
  const arrived = answered.arrived === landedBefore ? undefined : answered.arrived;
  const item = (
    row: InboxRow,
    how: { arrived?: boolean; onClosed?: (key: string) => void } = {},
  ) => (
    <InboxItem
      key={row.key}
      row={row}
      index={index}
      now={now}
      title={titleOf(titles, rowItem(row))}
      settled={settled.get(row.key)}
      reader={reader}
      selected={row.key === selected}
      onOpen={onOpen}
      {...how}
    />
  );
  const snoozedLabel = snoozedCount
    ? `${snoozedCount.count}${snoozedCount.floor ? "+" : ""} snoozed`
    : "";
  return (
    <InboxList label="Inbox" className="inbox-list">
      {refusal}
      {(needs.length > 0 || closing) && (
        // THE COUNT IS WHAT IS STILL OPEN: an answer held where it stands
        // until the engine settles it is not waiting on the reader. THE GROUP
        // OUTLIVES ITS LAST ROW only while that row closes, then goes.
        <InboxGroup label="Needs you" count={needs.filter((r) => !settled.has(r.key)).length}>
          {needs.map((row) => item(row, { onClosed: closed }))}
        </InboxGroup>
      )}
      {others.length > 0 && (
        <InboxGroup label={OTHERS_LABEL} count={others.filter((r) => !settled.has(r.key)).length}>
          {others.map((row) => item(row))}
        </InboxGroup>
      )}
      {updates.rows.length > 0 && (
        // CLOSED UNTIL OPENED, and counted, on every visit: notices are many,
        // and what still waits on the reader comes before them.
        <InboxGroup
          label="Updates"
          count={updates.rows.length}
          collapsible
          open={updates.open}
          onOpenChange={updates.onOpenChange}
        >
          {updates.rows.map((row) => item(row))}
        </InboxGroup>
      )}
      {putOff && putOff.rows.length > 0 && (
        // CLOSED UNTIL OPENED, and counted: accepted for now, never gone.
        <InboxGroup
          label={PUT_OFF_LABEL}
          count={putOff.rows.length}
          collapsible
          open={putOff.open}
          onOpenChange={putOff.onOpenChange}
        >
          {putOff.rows.map((row) => item(row))}
        </InboxGroup>
      )}
      {answered.rows.length > 0 && (
        // CLOSED UNTIL OPENED, and counted: what a reader decided is there to
        // look back at, never in the way of what still waits on them.
        <InboxGroup
          label="Answered"
          count={answered.rows.length}
          collapsible
          open={answered.open}
          onOpenChange={answered.onOpenChange}
          arrived={arrived}
        >
          {answered.rows.map((row) => item(row, { arrived: row.key === arrived }))}
        </InboxGroup>
      )}
      {loading && <Skeleton variant="text" rows={5} label="Loading the inbox" />}
      {quiet && !closing && (
        // AFTER THE LAST ROW HAS CLOSED, never under it as it closes.
        <EmptyState size="compact" title={quiet.title} description={quiet.hint} />
      )}
      {more && updates.open && (
        <Text as="p" variant="caption" className="inbox-note">
          {`These are the newest ${INBOX_PAGE} unread updates. Mark them read to see older ones.`}
        </Text>
      )}
      {bound && (
        // SNOOZED AND EARLIER ARE TWO WORDS AT THE END, never a filter at the
        // top: a filter bar is read every time, and these are opened rarely.
        <InboxMore>
          {snoozedLabel && snoozedCount && snoozedCount.count > 0 && (
            <InboxToggle
              expanded={snoozed.open}
              onClick={() => snoozed.onOpenChange(!snoozed.open)}
            >
              {snoozedLabel}
            </InboxToggle>
          )}
          <InboxToggle expanded={earlier.open} onClick={() => earlier.onOpenChange(!earlier.open)}>
            Earlier updates
          </InboxToggle>
        </InboxMore>
      )}
      {snoozed.open && (
        <LaterRows label="Snoozed" later={snoozed} empty="Nothing is snoozed." item={item} />
      )}
      {earlier.open && (
        <LaterRows
          label="Earlier updates"
          later={earlier}
          empty="Nothing here is read yet."
          item={item}
          onMore={onEarlierMore}
        />
      )}
    </InboxList>
  );
}

/**
 * Whether a row an answer moved out of Needs you is still closing in it, and
 * what to call as each one closes. A moved row ([Settled.moved]) leaves Needs
 * you in the commit that settles it; the kit's group keeps drawing it on its
 * way out until its height has closed, then says so through the row's
 * `onLeft`. What moved is the screen's own record, and what has closed is
 * all this keeps, so nothing is worked out again from the rows' comings and
 * goings, and nothing is set while drawing.
 *
 * NEVER LEFT OPEN. A row moved before the list was drawn has gone already (in
 * one pane, while the open row stood in the list's place), so it counts as
 * closed from the start. The kit lets a row it holds go without its `onLeft`
 * only when the row comes back, which a moved row never does, and its wait
 * for the motion is bounded by the motion's own length, so every row it
 * holds is told closed.
 */
function useClosing(settled: ReadonlyMap<string, Settled>): [boolean, (key: string) => void] {
  const moved = [...settled].flatMap(([key, s]) => (s.moved ? [key] : []));
  const [closed, setClosed] = useState<ReadonlySet<string>>(() => new Set(moved));
  const close = useCallback(
    (key: string) => setClosed((was) => (was.has(key) ? was : new Set(was).add(key))),
    [],
  );
  return [moved.some((key) => !closed.has(key)), close];
}

/** The rows a quiet link opened, named for a screen reader by the link's own words. */
function LaterRows({
  label,
  later,
  empty,
  item,
  onMore,
}: {
  label: string;
  later: Later;
  empty: string;
  item: (row: InboxRow) => ReactNode;
  onMore?: () => void;
}) {
  if (later.rows === null) return <Skeleton variant="text" rows={2} label={`Loading ${label}`} />;
  return (
    <>
      {later.rows.length > 0 ? (
        <InboxGroup label={label} hideLabel>
          {later.rows.map((row) => item(row))}
        </InboxGroup>
      ) : (
        !later.more && (
          <Text as="p" variant="caption" className="inbox-note">
            {empty}
          </Text>
        )
      )}
      {later.more && onMore && (
        <InboxMore>
          {/* A READ OF THE NEXT PAGE, not a disclosure: it opens nothing that
              closes again, so it is a plain button rather than a toggle. */}
          <Button size="small" variant="ghost" onClick={onMore}>
            Show more
          </Button>
        </InboxMore>
      )}
    </>
  );
}

/**
 * A row as a sentence says it, from the words it is drawn with: who, then
 * what ("Rui Santos: Ship the release on Friday?"), for an announcement that
 * names the row opening.
 */
export function rowSpoken(row: InboxRow, index: OrgIndex): string {
  const name = rowName(row, rowWho(row, index));
  // A NAME AND WHAT THEY DID are one run of words, as the row draws them.
  if (row.kind === "artifact") return `${name} ${artifactWords(row.notice).did}`;
  // THE LABEL'S COLON is for the eye, before the excerpt; spoken alone it ends the sentence.
  return `${name}: ${rowWords(row, index).text.replace(/:$/, "")}`;
}

/** What a row says under the name, and the quieter words after it. */
function rowWords(row: InboxRow, index: OrgIndex): { text: string; excerpt?: string } {
  switch (row.kind) {
    case "decision":
      switch (row.subject.kind) {
        case "ask":
          return { text: askPreview(row.subject.ask) };
        case "run":
          return {
            // A HELD CALL BY ITS TITLE, as the pane and Home word it; else
            // THE QUESTION WHOLE: the row's own clamp cuts a long one.
            text:
              heldRunTitle(row.subject.run) ||
              (row.subject.run.question ?? "").trim() ||
              (questionWithheld(row.subject.run) ? QUESTION_WITHHELD : "Parked on a question"),
          };
        case "fold_in":
          return {
            // WHAT THEY ASK, as their words: the pane says which work it would join.
            text: "Asked to add this to running work:",
            excerpt: row.subject.foldIn.words,
          };
        case "seat":
          return { text: budgetLine(row.subject.seat.window?.period) };
      }
      break;
    case "condition":
      return { text: row.item.title };
    case "answered":
      return { text: answeredPreview(row.answered) };
    case "notice": {
      // THE REASON IS A LABEL AND WHAT WAS SAID FOLLOWS IT, so a colon ends
      // the label: the kit joins the two with a space, and "You reported it
      // Mobile PR #22 is merged" read as one run-on sentence.
      const said = noticeText(row.notice, index);
      return said
        ? { text: `${noticeTitle(row.notice)}:`, excerpt: said }
        : { text: noticeTitle(row.notice) };
    }
    case "change":
      return changeWords(row.notice);
    case "artifact": {
      // WHAT THEY DID IS THE QUALIFIER after their name ([qualifierOf]), so the
      // row's words are the remark alone, quiet as every notice's excerpt.
      const said = artifactWords(row.notice).excerpt;
      return said ? { text: "", excerpt: said } : { text: "" };
    }
  }
  return { text: "" };
}

/** The word after the name, where the row is not a plain question or update. */
function qualifierOf(row: InboxRow): { word: ReactNode; danger: boolean } | null {
  // "commented on Q3 plan": the kit reads a name and its qualifier as one run,
  // the artifact drawn as a task's key is in the row's words.
  if (row.kind === "artifact") {
    const words = artifactWords(row.notice);
    const headline = artifactHeadline(row.notice);
    return {
      word: headline ? (
        <>
          {words.on}{" "}
          <ArtifactRef
            kind={headline.kind}
            kindLabel={KIND_WORDS[headline.kind]}
            title={headline.title}
          />
        </>
      ) : (
        words.did
      ),
      danger: false,
    };
  }
  if (row.kind !== "decision") return null;
  if (row.subject.kind === "run") return { word: "executor", danger: false };
  if (row.subject.kind === "fold_in") return { word: "asks to join", danger: false };
  if (row.subject.kind === "seat") return { word: "stopped", danger: true };
  return null;
}

/** When, as the row's end says it: back at a snooze's end, since a condition began. */
function whenOf(row: InboxRow, now: number): string {
  if (isNoticeRow(row) && row.notice.snoozed && row.notice.snoozed_until) {
    return `back ${moment(row.notice.snoozed_until, now)}`;
  }
  // ONE FORMAT DOWN THE LIST: a condition's start in the row's own short
  // form ("11m") like every other row's moment, not "since 22:56" beside
  // them; the pane says since when in full.
  if (row.kind === "condition") return row.at ? shortWhen(row.at, now) : "";
  return shortWhen(row.at, now);
}

/**
 * One row, drawn again only when what it shows can have changed: its row, its
 * selection, its settlement, the clock its age is read on. MEMOISED because the
 * list around it is redrawn for every live push the Inbox reads, and a row
 * whose props are the ones it was drawn with has nothing new to say
 * ([useStableList] keeps them so).
 */
const InboxItem = memo(function InboxItem({
  row,
  index,
  now,
  title,
  settled,
  reader,
  selected,
  onOpen,
  arrived = false,
  leaving,
  onLeft,
  onClosed,
}: {
  row: InboxRow;
  index: OrgIndex;
  now: number;
  title: string | undefined;
  /** How the row was settled here, and with what, or undefined. */
  settled: Settled | undefined;
  /** The reader's own record name, so their answers read "You". */
  reader: string;
  selected: boolean;
  /** Opens a row by its key on a plain press: one function for every row, so
   *  a row's props are the same from one draw to the next. */
  onOpen: (key: string) => void;
  /** Just arrived in its group: the kit's brief wash. */
  arrived?: boolean;
  /**
   * On its way out of its group, and what to run once it has closed: the
   * kit's group sets both on the row it keeps drawing, and they reach the
   * row through this one.
   */
  leaving?: boolean | undefined;
  onLeft?: (() => void) | undefined;
  /**
   * Told the row's key once it has closed on its way out: one function for
   * every row, like `onOpen`, so a row's props hold from one draw to the next.
   */
  onClosed?: ((key: string) => void) | undefined;
}) {
  const who = rowWho(row, index);
  const item = rowItem(row);
  const words = rowWords(row, index);
  const answered = row.kind === "answered" ? answerWords(row.answered, reader, index) : null;
  const done = settled !== undefined || answered !== null;
  const qualifier = done ? null : qualifierOf(row);
  const unread = isNoticeRow(row) && !row.notice.read && !row.notice.snoozed;
  // WHAT WAS SAID: the answer this visit gave, or the one the engine recorded.
  const said = answered ?? (settled?.answer ? givenWords(settled.answer) : null);
  const texts = rowTexts(row);
  const drawn = (
    <Row
      title={rowName(row, who)}
      qualifier={qualifier?.word}
      qualifierTone={qualifier?.danger ? "danger" : "default"}
      // ANSWERED HERE, the head says so in place of the time; an answer
      // from before this visit keeps the time it was given.
      meta={settled ? undefined : whenOf(row, now) || undefined}
      status={
        settled ? (
          <Tag size="xs" variant="success" appearance="soft" leadingIcon={<CheckGlyph size="sm" />}>
            {settled.label}
          </Tag>
        ) : undefined
      }
      leading={<Badge row={row} who={who} />}
      // ASKED BEFORE THE AGENT'S ACCESS CHANGED, said on its own quiet line.
      context={row.kind === "decision" ? accessNote(row.subject) : undefined}
      // A ROW IS A LINK ALREADY, so what it says is drawn with its marks and
      // swatches and never a link of its own (`renderTokens`).
      excerpt={words.excerpt === undefined ? undefined : renderTokens(words.excerpt, "excerpt")}
      outcome={said ? <AnswerLine words={said} /> : undefined}
      outcomeIcon={said ? <AnswerMark words={said} /> : undefined}
      outcomeTone="success"
      unread={unread}
      actionable={!isNoticeRow(row) && !done}
      done={done}
      doneLabel={settled?.label ?? (answered?.kind === "withdrawn" ? "Withdrawn" : "Answered")}
      selected={selected}
      arrived={arrived}
      leaving={leaving}
      onLeft={() => {
        onLeft?.();
        onClosed?.(row.key);
      }}
      // A REAL LINK TO THE ITEM'S ADDRESS: a plain press opens it here, any
      // other (a modifier, the middle button) opens a tab, and its link copies.
      href={href(inboxItemPath(row.key))}
      onClick={peekClickHandler(() => onOpen(row.key))}
      aside={
        item ? (
          <TaskLink
            item={item}
            label={rowKey(row)}
            title={titleBeside(row, title ?? taskTitleOf(row))}
            glyph
          />
        ) : undefined
      }
    >
      {renderTokens(words.text, "words", "text", true)}
    </Row>
  );
  // A ROW'S WORDS ARE ITS QUESTION'S: a bare `#11` in it is placed by what
  // the question's context names, as in the reading pane.
  return texts ? <TokenScope texts={texts}>{drawn}</TokenScope> : drawn;
});

/**
 * Every text of the question a row is about, open or answered, an ask's or a
 * executor's, or undefined for a row that is not a question.
 */
function rowTexts(row: InboxRow): string[] | undefined {
  if (row.kind === "answered") return answeredTexts(row.answered);
  if (row.kind !== "decision") return undefined;
  if (row.subject.kind === "ask") return askTexts(row.subject.ask);
  return row.subject.kind === "run" ? runAskTexts(row.subject.run) : undefined;
}

/** The answer this visit gave, in the words an answered row says it with. */
function givenWords(answer: AskAnswer): AnswerWords {
  if (answer.kind === "later") {
    return {
      who: "You",
      verb: `put it off until ${fmtCivilDay(answer.until)}`,
      said: answer.reason,
      note: "",
      kind: "reply",
      recommended: false,
    };
  }
  return answer.kind === "choice"
    ? {
        who: "You",
        verb: "chose",
        said: answer.label,
        note: "",
        kind: "choice",
        recommended: answer.recommended,
      }
    : {
        who: "You",
        verb: "replied",
        said: answer.text,
        note: "",
        kind: "reply",
        recommended: false,
      };
}

/**
 * What was written in an answer, as a row draws it: the row is a link, so no
 * link of its own and no stop inside it, a picture is its alt text, and a
 * heading is a line of the words, never a heading in the page's outline.
 */
const ROW_WORDS: RenderOptions = { links: "text", image: () => null, headings: "text" };

/**
 * "You chose **Hold release**", "Maya Ops replied “Hold it a week.”",
 * "You chose **Hold release** and wrote “Tell support first.”",
 * "Release manager withdrew it: “Covered by the pull request.”".
 *
 * WHAT WAS WRITTEN IS MARKDOWN (`Said`), and the line stops at three lines
 * with an ellipsis, cut where it is drawn: a cut in the source landed inside
 * a mark and left it showing. The pane and the thread carry the words whole.
 */
function AnswerLine({ words }: { words: AnswerWords }) {
  const written = words.kind === "choice" ? words.note : words.said;
  const quoted = written ? renderQuoted(written, ROW_WORDS) : null;
  return (
    <Text variant="inherit" clamp={3} titleWhenCut={false}>
      {words.kind === "choice" ? (
        <>
          {`${words.who} ${words.verb} `}
          <strong>{words.said}</strong>
          {quoted && " and wrote"}
        </>
      ) : (
        `${words.who} ${words.verb}${words.kind === "withdrawn" && quoted ? ":" : ""}`
      )}
      {quoted && <Said quoted={quoted} />}
    </Text>
  );
}

/** The mark before an answer: a check for a choice or a resolution, a speech mark for words. */
function AnswerMark({ words }: { words: AnswerWords }) {
  return words.kind === "reply" ? <MessageSquareGlyph size="sm" /> : <CheckGlyph size="sm" />;
}

/**
 * A task's title from the one `work_items` read the screen makes for every
 * row's task, BY ID FIRST: that read is by key, and a key two tasks hold
 * answers both, so only the id says which title is this row's. The key is the
 * fallback for a vendor item, which a turn names by key alone, and is listed
 * only for the task that claimed it.
 */
export function titleOf(
  titles: ReadonlyMap<string, string>,
  item: ItemRef | null,
): string | undefined {
  if (!item) return undefined;
  return (
    (item.id ? titles.get(item.id) : undefined) ?? (item.key ? titles.get(item.key) : undefined)
  );
}

/** The title a row carries for its own task, where it carries one. */
export function taskTitleOf(row: InboxRow): string | undefined {
  // A RUN'S QUESTION CARRIES NO TITLE for its task, which the screen reads.
  if (row.kind === "answered") return "run" in row.answered ? undefined : row.answered.ask.title;
  return row.kind === "decision" && row.subject.kind === "ask" ? row.subject.ask.title : undefined;
}

/** The badge a row leads with: its seat, the engine's mark for a condition, or nobody. */
export function Badge({ row, who, size = 24 }: { row: InboxRow; who: Who | null; size?: number }) {
  if (who) {
    return (
      <SeatAvatar name={who.name} kind={who.kind} avatar={who.avatar} size={size} decorative />
    );
  }
  if (row.kind === "condition") {
    return (
      <span className="attention-icon inbox-badge" data-severity={row.item.severity}>
        <NamedGlyph name={row.item.icon} size="sm" />
      </span>
    );
  }
  // A CODE NOTICE is about a change, which Gitlet's own mark draws.
  if (row.kind === "change") {
    return (
      <span className="attention-icon inbox-badge" aria-hidden="true">
        <NamedGlyph name="code" size="sm" />
      </span>
    );
  }
  // A CHANGE THE ENGINE MADE ITSELF names nobody: every person and every
  // credential bound to no seat is named by the record ([rowWho]), so what is
  // left is the engine's own mark.
  return (
    <span className="attention-icon inbox-badge" aria-hidden="true">
      <NamedGlyph name="cpu" size="sm" />
    </span>
  );
}
