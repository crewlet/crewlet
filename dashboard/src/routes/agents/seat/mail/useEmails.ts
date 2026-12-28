/** One list of an agent's emails, the newest first: a page at a time, by the engine's cursor. */

import type { EmailRow, EmailsAnswer } from "~/contract/email.ts";
import { useClient } from "~/lib/store-hooks.ts";
import { usePaged, type Paged } from "~/lib/usePaged.ts";
import { useQuery, withFloor } from "~/lib/useQuery.ts";

/**
 * How often a list is asked again. An email is taken once its checks have read it, which is half a
 * minute, and nothing pushes it: whoever tries the address sees it come within the next.
 */
const POLL_MS = 30_000;

const pick = (a: EmailsAnswer) => a.emails;
const idOf = (row: EmailRow) => row.id;
const nextOf = (a: EmailsAnswer) => a.next ?? "";

/** A list of emails, and the engine's sentence on a question that it refused. */
export interface Emails extends Paged<EmailRow, EmailsAnswer> {
  detail: string | undefined;
}

/**
 * What `email_messages` answers to `asked`, and nothing asked at all while not `enabled`.
 *
 * ROWS STAND UNDER THEIR OWN QUESTION ALONE. Where a new one is refused or finds no engine, the last
 * one's rows are gone: under one person's address they would be everybody's.
 */
export function useEmails(asked: Record<string, unknown>, enabled = true): Emails {
  const { socket } = useClient();
  const first = useQuery("email_messages", asked, {
    enabled,
    pollMs: POLL_MS,
    refetchOnFocus: true,
  });
  const paged = usePaged(
    first,
    asked,
    (before) =>
      socket.query(
        "email_messages",
        withFloor("email_messages", JSON.stringify({ ...asked, before })),
      ),
    pick,
    idOf,
    nextOf,
  );
  const others = first.error !== null && first.ofLastQuestion;
  return {
    ...paged,
    detail: first.detail,
    ...(others ? { items: [], answers: [], more: false } : {}),
  };
}
