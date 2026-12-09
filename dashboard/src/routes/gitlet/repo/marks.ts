/**
 * Each loaded history page's checks and changes, asked once per page; asked
 * again each minute only while a check on screen is still running. An ask the
 * node could not answer yet, a page's first or a re-ask, is asked again on
 * the wait it named, quietly: a first leaves its page unanswered meanwhile,
 * and a re-ask keeps the marks drawn. A re-ask it said no wait answers is
 * said beside the marks drawn and leaves the minute's asks until Try again.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { TabsMarker } from "@crewlethq/ui";
import { notPassedWords } from "~/lib/checks.ts";
import { codeRest } from "~/lib/useCodeQuery.ts";
import type { QueryResult } from "~/lib/useQuery.ts";
import {
  QueryError,
  unavailableRetryMs,
  type CodeCommitMark,
  type CodeRepoDetail,
} from "~/protocol/index.ts";

/** How often a page holding a running or pending rollup is asked again: the code log's minute. */
export const MARKS_POLL_MS = 60_000;

/** What a page of marks answered: each commit's marks, or why none came. */
interface PageMarks {
  marks?: CodeCommitMark[];
  failed?: MarksFailure;
}

/** The codes that refuse a read for good (an older fleet, a key it lacks): said, never retried. */
export const REFUSED_CODES: ReadonlySet<string> = new Set([
  "unavailable",
  "bad_params",
  "not_found",
  "unauthorized",
]);

/** The engine's sentence for a refused read, where it wrote one. */
export function refusalSentence(
  r: Pick<QueryResult<unknown>, "detail" | "refusal">,
): string | null {
  const refusal = r.refusal as { detail?: string | null } | null;
  return r.detail ?? refusal?.detail ?? null;
}

/** Why the marks were not read: the refusal's code and the engine's sentence, where it wrote one. */
export interface MarksFailure {
  code: string;
  sentence: string | null;
}

export interface CommitMarks {
  /** A commit's marks: undefined until its page answers, null where the answer holds none. */
  of: (oid: string) => CodeCommitMark | null | undefined;
  /** The first failure among the pages asked, until they are asked again. */
  failed: MarksFailure | null;
  retry: () => void;
}

/** A page's key: the repository and the whole ids it names. */
const keyOf = (repo: string, oids: readonly string[]) => `${repo}\n${oids.join(",")}`;

const unsettled = (marks: readonly CodeCommitMark[] | undefined) =>
  (marks ?? []).some((m) =>
    (m.checks ?? []).some((c) => c.state === "running" || c.state === "pending"),
  );

export function failureOf(err: unknown): MarksFailure {
  if (!(err instanceof QueryError)) return { code: "query_failed", sentence: null };
  const refusal = err.refusal as { detail?: string | null } | null;
  return { code: err.message, sentence: err.detail ?? refusal?.detail ?? null };
}

/**
 * When a failed ask is asked again: after the wait an `unavailable` named, ms;
 * not on a timer (null) where it named a zero; on the minute (undefined) for
 * any other failure, which names no wait.
 */
function againAfter(err: unknown): number | null | undefined {
  if (!(err instanceof QueryError) || err.message !== "unavailable") return undefined;
  return unavailableRetryMs(err.refusal);
}

/** The marks of every list of whole commit ids given (a history's pages, a page of branch heads). */
export function useCommitMarks(repo: string, pages: readonly (readonly string[])[]): CommitMarks {
  const [held, setHeld] = useState<Readonly<Record<string, PageMarks>>>({});
  const heldNow = useRef(held);
  heldNow.current = held;
  const asking = useRef(new Map<string, AbortController>());
  // A PAGE THE ENGINE NAMED A WAIT FOR, asked again when it ends.
  const waiting = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  const keys = useMemo(
    () =>
      pages
        .filter((oids) => oids.length > 0)
        .map((oids) => ({ key: keyOf(repo, oids), oids: oids.join(",") })),
    [repo, pages],
  );

  const ask = useCallback(
    function ask(key: string, oids: string) {
      // INSIDE A WAIT THE ENGINE NAMED the page is asked only by its timer.
      if (asking.current.has(key) || waiting.current.has(key)) return;
      const abort = new AbortController();
      asking.current.set(key, abort);
      codeRest
        .query("code_commit_marks", { name: repo, commits: oids }, abort.signal)
        .then(
          (answer) => ({
            page: { marks: answer.commit_marks ?? [] } as PageMarks,
            again: undefined,
          }),
          (err: unknown) => ({
            page: { failed: failureOf(err) } as PageMarks,
            again: againAfter(err),
          }),
        )
        .then(({ page, again }) => {
          if (abort.signal.aborted) return;
          asking.current.delete(key);
          // A WAIT NAMED is asked again when it ends, said nowhere: a first
          // ask's page stays unanswered, and a re-ask's keeps its marks.
          if (typeof again === "number") {
            const timer = setTimeout(() => {
              waiting.current.delete(key);
              ask(key, oids);
            }, again);
            waiting.current.set(key, timer);
            return;
          }
          const kept = heldNow.current[key]?.marks;
          if (!page.failed || !kept) {
            setHeld((h) => ({ ...h, [key]: page }));
            return;
          }
          // A FAILED RE-ASK KEEPS THE MARKS DRAWN. A zero is said beside them
          // and leaves the minute's asks; anything else, the next minute asks again.
          if (again === null) {
            setHeld((h) => ({ ...h, [key]: { marks: kept, failed: page.failed } }));
          }
        });
    },
    [repo],
  );

  // EACH PAGE ONCE: a page already answered, or on its way, is not asked again here.
  useEffect(() => {
    for (const { key, oids } of keys) if (!(key in held)) ask(key, oids);
  }, [keys, held, ask]);

  // A PAGE LEFT (another repository, a new history) is let go of.
  useEffect(() => {
    const live = new Set(keys.map((k) => k.key));
    for (const [key, abort] of asking.current) {
      if (!live.has(key)) {
        abort.abort();
        asking.current.delete(key);
      }
    }
    for (const [key, timer] of waiting.current) {
      if (!live.has(key)) {
        clearTimeout(timer);
        waiting.current.delete(key);
      }
    }
  }, [keys]);
  useEffect(() => {
    const running = asking.current;
    const timers = waiting.current;
    return () => {
      for (const abort of running.values()) abort.abort();
      running.clear();
      for (const timer of timers.values()) clearTimeout(timer);
      timers.clear();
    };
  }, []);

  // ASKED AGAIN EACH MINUTE only while a page holds a check still running or
  // pending and no refusal is said for it (Try again asks that one), and never
  // inside a wait the engine named, which its own ask ends.
  const polling = keys.filter(({ key }) => unsettled(held[key]?.marks) && !held[key]?.failed);
  const pollingNow = useRef(polling);
  pollingNow.current = polling;
  const pollKey = polling.map((p) => p.key).join("\n\n");
  useEffect(() => {
    if (pollKey === "") return undefined;
    const tick = setInterval(() => {
      for (const { key, oids } of pollingNow.current) if (!waiting.current.has(key)) ask(key, oids);
    }, MARKS_POLL_MS);
    return () => clearInterval(tick);
  }, [pollKey, ask]);

  const byOid = useMemo(() => {
    const out = new Map<string, CodeCommitMark | null>();
    for (const { key, oids } of keys) {
      const page = held[key];
      if (!page?.marks) continue;
      for (const oid of oids.split(",")) out.set(oid, null);
      for (const m of page.marks) out.set(m.commit, m);
    }
    return out;
  }, [keys, held]);

  const failed = keys.map(({ key }) => held[key]?.failed).find((f) => f !== undefined) ?? null;

  const retry = useCallback(() => {
    setHeld((h) => {
      const next: Record<string, PageMarks> = {};
      for (const [key, page] of Object.entries(h)) if (!page.failed) next[key] = page;
      return next;
    });
  }, []);

  return { of: (oid) => byOid.get(oid), failed, retry };
}

/**
 * The Checks tab's marker, from the default branch's head: a dot where its
 * rollup passed, a count where it is failing, none while it runs or is unknown.
 */
export function useDefaultChecks(repo: CodeRepoDetail): TabsMarker | undefined {
  const head = repo.head ?? "";
  const pages = useMemo(() => (head ? [[head]] : []), [head]);
  const marks = useCommitMarks(repo.name, pages);
  if (!head || marks.failed) return undefined;
  const branch = repo.default_branch;
  const rollup = marks.of(head)?.checks?.find((c) => c.target === `refs/heads/${branch}`);
  if (rollup?.state === "passed") {
    return { tone: "success", label: `Every check on ${branch} passed` };
  }
  if (rollup?.state === "failing") {
    const failed = rollup.counts.failed ?? 0;
    const errored = rollup.counts.errored ?? 0;
    // A FAILING ROLLUP counts one at least: its failing list names it.
    const said = failed + errored > 0 ? notPassedWords(failed, errored) : notPassedWords(1, 0);
    return {
      tone: "danger",
      count: Math.max(1, failed + errored),
      label: `${said} on ${branch}`,
    };
  }
  return undefined;
}
