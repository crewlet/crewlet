/**
 * The message the person sent while an answer was at work, drawn after the
 * thread: their bubble with the page and images it goes with, what becomes of
 * it ([QUEUED_WORDS]), and the ways to change that: Stop and send now (Send
 * now while the answer waits on them), Edit and Cancel (`session.ts` holds it).
 *
 * EDITED WHERE IT STANDS, in the kit's `InlineEditor`, and held while it is
 * open (`editingQueued`), so an answer that ends mid-edit never sends the
 * words the person was still changing.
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
  cancelQueued,
  editQueued,
  editingQueued,
  sendQueuedNow,
  type QueuedMessage,
} from "./session.ts";
import { SentWith } from "./Thread.tsx";
import { stoppable, type TurnView } from "./turn.ts";

/** What a waiting message says of itself while the answer it waits on is open. */
export const QUEUED_WORDS = "Sends when the current answer ends";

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
  const [editing, setEditing] = useState(false);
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
        onClose={() => {
          closed.current = true;
          setEditing(false);
        }}
      />
    );
  }

  // A STOP ONLY WHILE THE ANSWER IS AT WORK: one waiting on the person would
  // decline what it waits on, so the message goes past it instead.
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
            {stops ? "Stop and send now" : "Send now"}
          </Button>
          <Button ref={editButton} size="small" variant="ghost" onClick={() => setEditing(true)}>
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

/** The waiting message's words, edited in place; it waits while this is open. */
function QueuedEditor({
  conversation,
  text,
  onClose,
}: {
  conversation: string | null;
  text: string;
  onClose: () => void;
}) {
  const [draft, setDraft] = useState(text);
  useEffect(() => {
    editingQueued(conversation, true);
    return () => editingQueued(conversation, false);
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
        if (editQueued(conversation, draft)) onClose();
      }}
      onCancel={onClose}
    >
      <Textarea
        aria-label="Your waiting message"
        value={draft}
        onChange={(event) => setDraft(event.target.value)}
        error={problem !== null}
        autoResize
        rows={2}
      />
    </InlineEditor>
  );
}
