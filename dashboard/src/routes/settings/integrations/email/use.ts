/**
 * How agents' email stands, read once for every place that draws it: its line in the list, its
 * card, its tile in the store and its own page.
 */

import { useCallback, useMemo, useState } from "react";
import type { EmailStatusAnswer, EmailStop } from "~/contract/email.ts";
import { useQuery, type QueryResult } from "~/lib/useQuery.ts";
import { sentenceOf, standingOf, type Standing } from "./state.ts";

/** On its own page: as often as each mail server writes how it stands. */
const PAGE_POLL_MS = 15_000;
/** Elsewhere, as every other integration is read again (`useIntegrations`). */
const LIST_POLL_MS = 60_000;

export interface EmailReading extends Pick<
  QueryResult<EmailStatusAnswer>,
  "loading" | "error" | "refusal"
> {
  /** The newest answer, null until there is one. A later question that fails takes it from nobody. */
  status: EmailStatusAnswer | null;
  standing: Standing | null;
  /** When that answer was read. */
  readAt: string;
  /** Whether the engine was asked and gave no answer at all: nobody knows here whether there is email. */
  unread: boolean;
  /** The stop that stands: the answer's, or without one what a press of this page did to it. */
  stop: EmailStop | null;
  /** Asks again now. */
  reload: () => void;
  /** Takes what a press of this page did to the stop for what stands, and asks again. */
  tell: (stop: EmailStop | null) => void;
}

/**
 * Whether the company has a line for email, on or off: once its settings name a domain, and as
 * long as nobody can say whether they do, since the way to the stop is behind it.
 */
export function emailListed({ standing, unread }: EmailReading): boolean {
  return unread || (standing !== null && standing.state !== "unset");
}

/** Whether email is in use: the settings have it on, or nobody can say. */
export function emailInUse({ status, unread }: EmailReading): boolean {
  return unread || status?.enabled === true;
}

/** Why email needs a look, in a sentence, and "" where it needs none. Off is nobody's trouble. */
export function emailOwes(reading: EmailReading): string {
  const { standing, error } = reading;
  if (!emailInUse(reading)) return "";
  if (standing?.state === "stopped" || (standing?.state === "waiting" && standing.open.length > 0))
    return sentenceOf(standing);
  return error === null ? "" : "How agents’ email stands can’t be read now";
}

/** `page` is whether email's own page is open. */
export function useEmail(page: boolean): EmailReading {
  const { data, loading, error, refusal, refetch } = useQuery("email_status", undefined, {
    pollMs: page ? PAGE_POLL_MS : LIST_POLL_MS,
    refetchOnFocus: true,
  });
  // A STOP IS SAID AT ONCE: the next answer may take the engine some seconds, and until then
  // the page would offer to stop what is stopped.
  const [told, setTold] = useState<{
    over: EmailStatusAnswer | null;
    stop: EmailStop | null;
  } | null>(null);
  const status = useMemo(
    () =>
      data && told?.over === data
        ? { ...data, stop: told.stop, on: data.on && told.stop === null }
        : data,
    [data, told],
  );
  const stop = status ? status.stop : (told?.stop ?? null);
  const standing = useMemo(() => status && standingOf(status), [status]);
  const readAt = useMemo(() => (data ? new Date().toISOString() : ""), [data]);
  const tell = useCallback(
    (stop: EmailStop | null) => {
      setTold({ over: data, stop });
      refetch();
    },
    [data, refetch],
  );
  return {
    status,
    standing,
    readAt,
    unread: data === null && error !== null,
    stop,
    loading,
    error,
    refusal,
    reload: refetch,
    tell,
  };
}
