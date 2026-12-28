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

/** What `email_messages` answers to `asked`, and nothing asked at all while not `enabled`. */
export function useEmails(
  asked: Record<string, unknown>,
  enabled = true,
): Paged<EmailRow, EmailsAnswer> {
  const { socket } = useClient();
  return usePaged(
    useQuery("email_messages", asked, { enabled, pollMs: POLL_MS, refetchOnFocus: true }),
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
}
