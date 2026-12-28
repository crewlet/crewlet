/**
 * How agents' email stands, read once for every place that draws it: its line in the list, its
 * card, its tile in the store and its own page.
 */

import { useCallback, useMemo, useState } from "react";
import type { EmailStatusAnswer, EmailStop } from "~/contract/email.ts";
import { useQuery, type QueryResult } from "~/lib/useQuery.ts";
import { standingOf, type Standing } from "./state.ts";

/** On its own page: as often as each mail server writes how it stands. */
const PAGE_POLL_MS = 15_000;
/** Elsewhere, as every other integration is read again (`useIntegrations`). */
const LIST_POLL_MS = 60_000;

export interface EmailReading extends Pick<
  QueryResult<EmailStatusAnswer>,
  "loading" | "error" | "refusal"
> {
  /** Null until the engine has answered, and where it can't. */
  status: EmailStatusAnswer | null;
  standing: Standing | null;
  /** Asks again now. */
  reload: () => void;
  /** Takes what a press of this page did to the stop for what stands, and asks again. */
  tell: (stop: EmailStop | null) => void;
}

/** `page` is whether email's own page is open. */
export function useEmail(page: boolean): EmailReading {
  const { data, loading, error, refusal, refetch } = useQuery("email_status", undefined, {
    pollMs: page ? PAGE_POLL_MS : LIST_POLL_MS,
    refetchOnFocus: true,
  });
  // A STOP IS SAID AT ONCE: the next answer may take the engine some seconds, and until then
  // the page would offer to stop what is stopped.
  const [told, setTold] = useState<{ over: EmailStatusAnswer; stop: EmailStop | null } | null>(
    null,
  );
  const status = useMemo(
    () =>
      data && told?.over === data
        ? { ...data, stop: told.stop, on: data.on && told.stop === null }
        : data,
    [data, told],
  );
  const standing = useMemo(() => status && standingOf(status), [status]);
  const tell = useCallback(
    (stop: EmailStop | null) => {
      if (data) setTold({ over: data, stop });
      refetch();
    },
    [data, refetch],
  );
  return { status, standing, loading, error, refusal, reload: refetch, tell };
}
