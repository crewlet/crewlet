/**
 * A question read whole before the choice that approves one exact thing
 * (ADR-0125), as a held call is before Allow once (`HeldCallButtons.tsx`).
 *
 * A LIST NAMES A QUESTION BY ITS HEADLINE and a thread folds a long comment, so
 * from there that choice is sent here, under every word of the question. A list
 * may leave those words out (`body_not_included`): then nothing is sent here
 * either, and the Inbox, whose pane shows them all, is one press away.
 */

import { Button, ButtonLink, Prose, Stack, Text } from "@crewlethq/ui";
import { href } from "~/app/router.tsx";
import { inboxItemPath, inboxRowKey } from "~/app/routes.ts";
import { CHECKED_WORDS, renderMarkdown } from "~/lib/markdown.ts";
import type { Act } from "~/lib/useAct.ts";
import { exactFence } from "./ExactText.tsx";
import { Modal } from "./Modal.tsx";
import { RefusalNote, WriteButton } from "./WriteButton.tsx";

export function AskReview({
  comment,
  question,
  body,
  option,
  write,
  onClose,
  onSend,
}: {
  /** The ask's comment id, which its pane in the Inbox is addressed by. */
  comment: string;
  /** The question in one sentence, the dialog's title. */
  question: string;
  /** All that the question says; empty where the list left it out. */
  body: string;
  /** The option whose choice approves it. */
  option: { label: string; detail?: string };
  /** The write the choice goes through; its refusal stays in view here. */
  write: Act<"comment_on_work_item">;
  onClose: () => void;
  onSend: () => void;
}) {
  return (
    <Modal
      open
      size="lg"
      title={question}
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose} disabled={write.busy}>
            Cancel
          </Button>
          {body ? (
            <WriteButton write={write} variant="primary" showRefusal={false} onPress={onSend}>
              {option.label}
            </WriteButton>
          ) : (
            <ButtonLink variant="primary" href={href(inboxItemPath(inboxRowKey("ask", comment)))}>
              Open it in the Inbox
            </ButtonLink>
          )}
        </>
      }
      outcome={<RefusalNote write={write} />}
    >
      {body ? (
        <Stack gap={3}>
          <Prose as="div" measure="none" className="prose md">
            {renderMarkdown(body, { ...CHECKED_WORDS, fence: exactFence })}
          </Prose>
          {option.detail && (
            <Text as="p" variant="caption">
              {option.detail}
            </Text>
          )}
        </Stack>
      ) : (
        <Text as="p" variant="body">
          This list leaves out what the question says. The Inbox shows all of it.
        </Text>
      )}
    </Modal>
  );
}
