/**
 * The message the person sent while an answer was at work, drawn after the
 * thread: their bubble with the page and images it goes with, what becomes of
 * it ([QUEUED_WORDS]), and the ways to change that: send it now ([sendNowLabel]
 * says what that ends), Edit and Cancel (`session.ts` holds it).
 *
 * EDITED WHERE IT STANDS, in the kit's `InlineEditor`, and held from Edit until
 * Save or Cancel (`openEdit`), so an answer that ends mid-edit never sends the
 * words the person was still changing. An editor that closes otherwise (the
 * panel closed, another conversation opened) keeps the edit open with its
 * words (`leaveEdit`), and the bubble opens on it again.
 */

import { useEffect, useRef, useState } from "react";
import {
  Button,
  Inline,
  InlineEditor,
  MessageBubble,
  Text,
  Textarea,
  announce,
} from "@crewlethq/ui";
import { ClockGlyph } from "@crewlethq/icons/glyphs";
import { questionFits } from "~/protocol/assistantWire.ts";
import { usePageSnapshot } from "../context.ts";
import { ASSISTANT_COMPOSER_ID } from "../control.ts";
import { SentAttachments } from "./files.tsx";
import {
  cancelEdit,
  cancelQueued,
  leaveEdit,
  openEdit,
  saveEdit,
  sendQueuedNow,
  type QueuedMessage,
} from "./session.ts";
import { SentWith } from "./Thread.tsx";
import { isBrowserRun, stoppable, type TurnView } from "./turn.ts";

/** What a waiting message says of itself while the answer it waits on is open. */
export const QUEUED_WORDS = "Sends when the current answer ends";

/**
 * What sending the waiting message now does to the answer it waits on, as its
 * button says. An answer at work is stopped first. One waiting on the person
 * is never stopped, which would decline what it waits on: the message goes
 * past it, as a new question does, and the engine ends that turn. For a change
 * to approve that ends nothing the person needs (the change stays approvable),
 * but a browser run waiting on them ends with it, so the button says so.
 */
export function sendNowLabel(turn: TurnView | null): string {
  if (stoppable(turn)) return "Stop and send now";
  if (turn !== null && isBrowserRun(turn)) {
    return turn.browser ? "End the step and send" : "End the browser run and send";
  }
  return "Send now";
}

/** The queued message, or its editor while the person changes it. */
export function QueuedBubble({
  conversation,
  message,
  turn,
}: {
  /** The conversation it waits in. */
  conversation: string | null;
  message: QueuedMessage;
  /** The answer it waits on, or null where none is in view. */
  turn: TurnView | null;
}) {
  // AN EDIT LEFT OPEN is drawn open again, on the words it was left with.
  const [editing, setEditing] = useState(message.editing);
  // THE PAGE GOES WITH IT only while it is still the page on screen (`session.pageNow`).
  const screen = usePageSnapshot();
  const page = message.page !== null && screen?.key === message.page.key ? message.page : null;
  // FOCUS GOES BACK TO EDIT once the editor closes, as the kit's editor asks.
  const editButton = useRef<HTMLButtonElement>(null);
  const closed = useRef(false);
  useEffect(() => {
    if (editing || !closed.current) return;
    closed.current = false;
    editButton.current?.focus();
  }, [editing]);

  if (editing) {
    return (
      <QueuedEditor
        conversation={conversation}
        text={message.text}
        draft={message.draft ?? message.text}
        onClose={() => {
          closed.current = true;
          setEditing(false);
        }}
      />
    );
  }

  const stops = stoppable(turn);
  const nowReason = !stops
    ? undefined
    : turn?.id === ""
      ? "The answer is starting"
      : turn?.stopping
        ? "Stopping"
        : undefined;
  return (
    <MessageBubble
      from="self"
      label="Your waiting message"
      attachment={
        page || message.attachments.length > 0 ? (
          <Inline gap={1} wrap>
            {page ? <SentWith title={page.title} /> : null}
            <SentAttachments files={message.attachments} />
          </Inline>
        ) : undefined
      }
      footer={
        <Inline gap={1} align="center" wrap>
          <Text as="span" variant="caption" tone="secondary">
            <Inline as="span" gap={1} align="center">
              <ClockGlyph size="xs" />
              {turn === null ? "Not sent yet" : QUEUED_WORDS}
            </Inline>
          </Text>
          <Button
            size="small"
            variant="ghost"
            disabledReason={nowReason}
            onClick={() => void sendQueuedNow()}
          >
            {sendNowLabel(turn)}
          </Button>
          <Button
            ref={editButton}
            size="small"
            variant="ghost"
            onClick={() => {
              openEdit(conversation);
              setEditing(true);
            }}
          >
            Edit
          </Button>
          <Button
            size="small"
            variant="ghost"
            aria-label="Cancel the waiting message"
            onClick={() => {
              cancelQueued(conversation);
              announce("The waiting message was removed. It will not be sent.");
              document.getElementById(ASSISTANT_COMPOSER_ID)?.focus();
            }}
          >
            Cancel
          </Button>
        </Inline>
      }
    >
      {message.text}
    </MessageBubble>
  );
}

/** The waiting message's words, edited in place; it waits from Edit until Save or Cancel. */
function QueuedEditor({
  conversation,
  text,
  draft: left,
  onClose,
}: {
  conversation: string | null;
  /** The words the message holds. */
  text: string;
  /** The words the editor opens on: an edit left open keeps its own. */
  draft: string;
  onClose: () => void;
}) {
  const [draft, setDraft] = useState(left);
  // THE WORDS AS LAST TYPED, for an editor that closes before Save or Cancel.
  const latest = useRef(left);
  useEffect(() => {
    openEdit(conversation);
    return () => leaveEdit(conversation, latest.current);
  }, [conversation]);
  const words = draft.trim();
  const problem =
    words === "" ? "Write the message first" : questionFits(words) ? null : "Too long to send";
  return (
    <InlineEditor
      label="Edit your waiting message"
      dirty={words !== text}
      invalid={problem !== null}
      labels={problem === null ? undefined : { invalid: problem }}
      onSave={() => {
        if (saveEdit(conversation, draft)) onClose();
      }}
      onCancel={() => {
        cancelEdit(conversation);
        onClose();
      }}
    >
      <Textarea
        aria-label="Your waiting message"
        value={draft}
        onChange={(event) => {
          latest.current = event.target.value;
          setDraft(event.target.value);
        }}
        error={problem !== null}
        autoResize
        rows={2}
      />
    </InlineEditor>
  );
}
