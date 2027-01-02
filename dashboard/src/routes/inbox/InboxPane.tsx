/**
 * The Inbox's pane: the open row, read in full in one column, and the answer
 * to it.
 *
 * TOP TO BOTTOM, NOTHING TO OPEN AND NOTHING SAID TWICE. One sentence says who
 * is asking, what is asked of the reader and on which task; the question
 * follows in large type, then its context, then the asker's reasoning with the
 * evidence it cites, then the answer, and last the conversation with the reply
 * box at its end. The time is on the row in the list, so it is not repeated
 * here.
 *
 * AN ASK IS ANSWERED THROUGH `AnswerAsk`, the one write every surface answers
 * an ask with, in its `buttons` layout: each option sends that choice with one
 * press (`comment_on_work_item{item, answers, choice}`), the recommended one
 * first and filled, and "Something else" answers in words instead. Answering
 * also marks the notices that asked it read, so an answered question does not
 * come back as an update.
 *
 * WHAT WAS DONE STAYS ON SCREEN FOR A MOMENT: an answer, an executor's answer, a read
 * or a snooze tells the screen (`onSettled`), which shows the outcome here and
 * then opens the next row.
 *
 * EACH KIND OF ROW IS DRAWN BY A FILE OF ITS OWN (`kinds/`): here is what every
 * kind shares, the way back, the line over the item and the empty states.
 */

import { emailWords } from "~/app/assistant/fields.ts";
import { Button, EmptyState, ReadingPane, ReadingPaneByline, Text } from "@crewlethq/ui";
import { ChevronLeftGlyph, CircleCheckGlyph, InboxGlyph } from "@crewlethq/icons/glyphs";
import { accessNote } from "~/lib/decisions.ts";
import { itemAddress } from "~/lib/work.ts";
import {
  type InboxRow,
  rowEmails,
  rowItem,
  rowKey,
  rowName,
  rowWho,
  titleBeside,
} from "./model.ts";
import { Badge } from "./Badge.tsx";
import { TaskLink } from "./TaskLink.tsx";
import { paneOf } from "./kinds/index.ts";
import type { Frame, KindProps } from "./kinds/pane.ts";

interface PaneProps extends Omit<KindProps<InboxRow>, "row" | "frame"> {
  row: InboxRow | null;
  /** The address names an item that every read has answered without: gone, or not the reader's. */
  missing?: boolean | undefined;
  /**
   * The list beside the pane is empty and says so in its own empty state. The
   * pane then says no second "All clear": it holds one quiet line, the place a
   * reader's next update will open.
   */
  listEmpty?: boolean | undefined;
  /** The reads the list stands on have not all answered, so the pane claims nothing yet. */
  loading?: boolean | undefined;
  /** The title of the task the row is on, where the list resolved one. */
  title: string | undefined;
  /** Back to the list, where the list and the pane are one column. */
  onBack?: (() => void) | undefined;
}

export function InboxPane(props: PaneProps) {
  // AN ITEM THE ADDRESS NAMES AND NOBODY HOLDS is said calmly, never drawn as another item.
  if (!props.row && props.missing) {
    return (
      <div className={`inbox-pane ${props.onBack ? "inbox-pane-missing" : "inbox-pane-empty"}`}>
        {props.onBack && <BackToInbox onBack={props.onBack} />}
        <EmptyState
          icon={<InboxGlyph size={28} />}
          title="This item is not in your inbox"
          description="It was answered, cleared or removed, or the link is to someone else's inbox."
        />
      </div>
    );
  }
  // NO "ALL CLEAR" OVER A LIST STILL LOADING: the pane waits with the list.
  if (!props.row && props.loading) {
    return <div className="inbox-pane inbox-pane-empty" aria-busy="true" />;
  }
  if (!props.row && props.listEmpty) {
    return (
      <div className="inbox-pane inbox-pane-empty">
        <Text variant="caption">New updates open here.</Text>
      </div>
    );
  }
  if (!props.row) {
    return (
      <div className="inbox-pane inbox-pane-empty">
        <EmptyState
          icon={<CircleCheckGlyph size={28} />}
          title="All clear"
          description="New updates open here."
        />
      </div>
    );
  }
  // ONE READING PANE FOR EVERY ROW, told which row it reads (`contentKey`):
  // a new row plays in where the last one stood and takes focus to its title,
  // so after an answer the reader's focus lands on the next item rather than
  // on the page. What it holds is REMOUNTED PER ROW, so a draft, a pressed
  // option or an outcome drawn for one row never shows under the next.
  return (
    // THE WHOLE PANE where its question can repeat an email: its title, what the
    // question says beside it and the options it offers.
    <div className="inbox-pane" {...emailWords(rowEmails(props.row))}>
      <ReadingPane contentKey={props.row.key}>
        <OpenPane key={props.row.key} {...props} row={props.row} />
      </ReadingPane>
    </div>
  );
}

/** The way back to the list, where the list and the pane are one column. */
function BackToInbox({ onBack }: { onBack: () => void }) {
  return (
    <Button
      size="small"
      variant="ghost"
      className="inbox-pane-back"
      leadingIcon={<ChevronLeftGlyph size="sm" />}
      onClick={onBack}
    >
      Back to the inbox
    </Button>
  );
}

function OpenPane({
  row,
  index,
  now,
  zone,
  maxSnoozeAhead,
  title,
  onBack,
  answered,
  onSettled,
}: PaneProps & { row: InboxRow }) {
  const who = rowWho(row, index);
  const item = rowItem(row);
  // A QUESTION ASKED BEFORE THE AGENT'S ACCESS CHANGED says so under who asked
  // it, so the person answers knowing the agent may not be able to act on it.
  const accessed = row.kind === "decision" ? accessNote(row.subject) : undefined;
  // THE WAY BACK IS ITS OWN ROW at the pane's top, worded: an icon in the
  // byline's start slot floated beside a wrapped byline's middle line.
  const back = onBack ? <BackToInbox onBack={onBack} /> : undefined;
  const frame: Frame = {
    who,
    name: rowName(row, who),
    // THE TITLE ONLY BESIDE A QUESTION THAT IS NOT IT ([titleBeside]).
    task:
      item || rowKey(row) ? (
        <TaskLink item={item} label={rowKey(row)} title={titleBeside(row, title)} />
      ) : null,
    address: item ? itemAddress(item) : "",
    itemKey: rowKey(row),
    byline: (sentence, note) => (
      <>
        {back}
        <ReadingPaneByline
          leading={<Badge row={row} who={who} size={20} />}
          note={[note, accessed].filter(Boolean).join(" ") || undefined}
        >
          {sentence}
        </ReadingPaneByline>
      </>
    ),
  };

  const Kind = paneOf(row);
  return (
    <Kind
      row={row}
      frame={frame}
      index={index}
      now={now}
      zone={zone}
      maxSnoozeAhead={maxSnoozeAhead}
      answered={answered}
      onSettled={onSettled}
    />
  );
}
