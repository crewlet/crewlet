/**
 * The parts of one change the page reads, each its own `code_change`
 * question, at the tab's floor on the code log.
 *
 * A PART IS READ A PAGE AT A TIME, its page the engine's largest (`code.
 * ReadQuery.Limit`: two hundred comments, reviews or findings), and EVERY
 * PART A TAB DRAWS FOLLOWS ITS CURSOR AS THE READER ASKS — Load more — each
 * later page its first page's question asked after the cursor the page before
 * ended at ({@link usePagedChangePart}, through [changePartParams]). The
 * engine pages a conversation OLDEST FIRST, so what one page leaves out is
 * the newest: on a long-running change with several reviewers, the latest
 * review, the latest replies and the newest findings. A revision's FILES and a
 * file's PATCH page the same way (`Files.tsx`).
 * The one set read to its end is the reader's own standing findings, which a
 * review DECIDES (`useStandingFindings`).
 *
 * # A part is read again when the detail says it moved, never on a clock
 *
 * The page's detail read (`ChangePage`) is the one read on a clock
 * ({@link CHANGE_POLL_MS}), and it carries what every part is a function of:
 * the change's `version`, which every record that changes its row counts — a
 * pushed revision, a retarget, its life — and its conversation's, which every
 * record on its conversation counts (`gitlet.ConversationRow.Version`), and when
 * somebody last wrote on it (`spoken_at`), which the reviews and comments are
 * keyed on ({@link partMovedBy}), and beside them its newest revisions, each
 * with the facts its home recorded. A part is asked again, quietly, when what
 * it reads moves, and not otherwise.
 * The `files` and `diff` parts above all: each is a git read on the
 * repository's home Gitlet node, holding a share of its read lane that pushes and
 * clones need too, and its answer is a function of the revision's head and the
 * base its facts record ({@link revisionInputs}) — facts its home records
 * again in a record of its own (`gitlet/revise.go`: a retarget's new facts of
 * the same revision replace the row, after the record that moved the change's
 * version) — so it is asked again when either moves. Polled,
 * every open Files tab redid that diff each minute for an answer that could not
 * change. A revision whose base its home has not recorded yet is refused
 * `unavailable` with the engine's wait, which `useRest` honours, so a part that
 * waits on the home's facts is read again without a clock of its own.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { CHANGE_PART_PAGE } from "~/contract/code.ts";
import { latestAttempts } from "~/lib/checks.ts";
import { changeLive } from "~/lib/code.ts";
import { codeRest, useCodeQuery } from "~/lib/useCodeQuery.ts";
import { CHECKS_POLL_MS } from "../checks/CheckList.tsx";
import { usePaged, type Paged } from "~/lib/usePaged.ts";
import {
  isAbort,
  QueryError,
  questionWaitMs,
  readThroughWaits,
  type CodeChangeAnswer,
  type CodeCheckRow,
  type CodeChangeDetail,
  type CodeCommentRow,
  type CodeExcerpt,
  type CodeFindingPathRow,
  type CodeFindingRow,
  type CodeReviewRow,
  type CodeReviewerRow,
  type CodeChangeMoveRow,
  type CodeChangeQueueEntryRow,
  type CodeRevisionRow,
  type CodeViewedRow,
  type LogRefusal,
  type QueryRefusal,
} from "~/protocol/index.ts";

/**
 * How often an open change's detail is read again: a MINUTE, the workspace's
 * cadence on the code log, which has no push to the dashboard — a seat's
 * review reaches the open page by this read or by the reader's own press,
 * which asks again at once. Every part follows the detail (the file's doc).
 */
export const CHANGE_POLL_MS = 60_000;
/** A part of a change, as the page asks for it. */
export type ChangePartName =
  | "moves"
  | "queue"
  | "reviewers"
  | "comments"
  | "reviews"
  | "findings"
  | "excerpts"
  | "standing"
  | "files"
  | "diff"
  | "finding_paths"
  | "viewed";

/** What a part's question is asked with: the change, the part, its page's bound where it lists, and `extra`. */
export function changePartParams(
  change: Pick<CodeChangeDetail, "repo" | "number">,
  part: ChangePartName,
  extra: Readonly<Record<string, string | number | undefined>> = {},
) {
  const listed = part !== "files" && part !== "diff";
  return {
    name: change.repo,
    change: change.number,
    part,
    ...(listed ? { limit: CHANGE_PART_PAGE } : {}),
    ...extra,
  };
}

/**
 * What a part's answer is a function of, as the detail read says it, where its
 * reader names nothing finer: the change's version for `files` and `diff`,
 * which no conversation record moves; for `reviews` and `comments`, when
 * somebody last wrote on the change (`spoken_at`) beside how many rows the
 * part holds, and `said` for the conversation's findings, whose placements it
 * draws none of; and the change's and its conversation's versions for every other
 * part.
 *
 * A REVIEW OR A COMMENT ROW IS WRITTEN ONLY BY A RECORD SOMEBODY WROTE — a
 * review, a comment, a thread resolved — and every such record moves
 * `spoken_at` (`gitlet.ConversationRow.SpokenAt`), where the conversation's
 * version moves with every record on its subject, the home's facts among them:
 * a revision's, and the mergeability it records again for every live change
 * into a target branch each time that branch moves. Keyed on the versions, a
 * reader holding k pages of reviews and comments asked all of them again on
 * every push to a busy target. The count beside the instant tells two such
 * records apart that the broker stamped in one microsecond (the resolution an
 * instant is kept at) where one of them added a row.
 */
export function partMovedBy(change: CodeChangeDetail, part: ChangePartName | "said"): string {
  // A MOVE IS A LIFECYCLE RECORD'S, and every one moves the change's version.
  if (part === "files" || part === "diff" || part === "moves") return String(change.version);
  // A QUEUE ENTRY is added, tested and ended by the queue's records, which write no change row
  // but its landing: its live entry, as the readiness's queue condition names it, says when.
  if (part === "queue") {
    const queued = change.readiness?.preconditions.find((p) => p.kind === "queue")?.queue;
    return `${change.version}/${queued?.entry_id ?? ""}/${queued?.state ?? ""}`;
  }
  // THE READER'S OWN MARKS move with the change's state alone: an ended change keeps none.
  if (part === "viewed") return change.state;
  const conversation = change.conversation;
  // A FINDING ROW is raised or superseded by a review and moved by an answer: each
  // speaks, and the findings counted by path move with them.
  if (part === "said" || part === "finding_paths") {
    const { spoken_at = "", reviews = 0, open_findings = 0 } = conversation ?? {};
    return `${spoken_at}/${reviews}/${open_findings}`;
  }
  // AN EXCERPT IS A FUNCTION OF A FINDING'S OWN REVISION AND LINES, and findings are raised by reviews.
  if (part === "reviews" || part === "excerpts")
    return `${conversation?.spoken_at ?? ""}/${conversation?.reviews ?? 0}`;
  if (part === "comments") return `${conversation?.spoken_at ?? ""}/${conversation?.comments ?? 0}`;
  return `${change.version}/${conversation?.version ?? 0}`;
}

/**
 * What revision `n`'s files are read from, as the detail's revisions say it:
 * its head and the base its facts record — `pending` before its home has
 * recorded them, "" for a revision older than the detail's page, which the
 * change's version alone then answers for.
 */
export function revisionInputs(revisions: readonly CodeRevisionRow[], n: number): string {
  const r = revisions.find((one) => one.n === n);
  if (!r) return "";
  return `${r.head}:${r.facts ? (r.facts.base_oid ?? "unrelated") : "pending"}`;
}

/**
 * Ask a read again, quietly, when what it is read from — `moved` — changes,
 * and not on its first render, which asked it already. `again` is the read's
 * own way to ask: a part's `refetch`, or a paged read's `refresh`, which asks
 * every page the reader holds again, since a diff whose inputs moved is a
 * different diff on every page.
 */
export function useAskAgainWhenMoved(
  moved: string | undefined,
  enabled: boolean,
  again: () => void,
) {
  // UNDEFINED UNTIL ITS SUBJECT IS READ: the first value met is the one asked.
  const askedAt = useRef(moved);
  useEffect(() => {
    if (moved === undefined || askedAt.current === moved) return;
    const first = askedAt.current === undefined;
    askedAt.current = moved;
    if (enabled && !first) again();
  }, [moved, enabled, again]);
}

/** A change's latest checks: `rows` null until answered, `refused` the engine's sentence ("" for none). */
export interface LatestChecks {
  rows: CodeCheckRow[] | null;
  refused: string | null;
  loading: boolean;
}

/** Each check's latest attempt, the required ones first, then by name. */
function byRequiredThenName(rows: readonly CodeCheckRow[]): CodeCheckRow[] {
  return latestAttempts(rows).sort(
    (a, b) =>
      Number(b.required ?? false) - Number(a.required ?? false) || a.name.localeCompare(b.name),
  );
}

/**
 * The head's latest attempt of each check for its target, one page, read once
 * a page: polled while the change is live, asked again when its head moves.
 */
export function useLatestChecks(change: CodeChangeDetail | undefined): LatestChecks {
  const repo = change?.repo ?? "";
  const number = change?.number ?? 0;
  const params = useMemo(() => ({ repo, change: number, latest: "true" }), [repo, number]);
  const live = change !== undefined && changeLive(change.state);
  const read = useCodeQuery("code_checks", params, {
    enabled: change !== undefined,
    ...(live ? { pollMs: CHECKS_POLL_MS } : {}),
  });
  useAskAgainWhenMoved(change?.head, true, read.refetch);
  // AN ANSWER WITHOUT `checks` IS NO CHECK: the engine leaves an empty list
  // out, so only a read not answered yet is "still reading".
  const answer = read.data;
  const answered = answer?.checks;
  const said = partRefusal({ error: read.error, refusal: read.refusal, items: answered ?? [] });
  const refused = said === "" ? (read.detail ?? "") : said;
  const rows = useMemo(
    () => (answer === undefined ? null : byRequiredThenName(answered ?? [])),
    [answer, answered],
  );
  return { rows, refused, loading: read.loading && rows === null };
}

/**
 * Why a part's first page drew nothing once it is refused: the engine's sentence,
 * "" where it wrote none; null while it reads, holds rows, or waits on a node catching up.
 */
export function partRefusal(
  part: Pick<Paged<unknown, unknown>, "error" | "refusal" | "items">,
): string | null {
  if (!part.error || part.items.length > 0) return null;
  const refusal = part.refusal as { retryAfter?: number | null; detail?: string | null } | null;
  if (part.error === "unavailable" && (refusal?.retryAfter ?? 0) > 0) return null;
  return refusal?.detail ?? "";
}

/** A refusal said after `lead`, with the engine's sentence where it wrote one. */
export function refusedWords(lead: string, sentence: string): string {
  return sentence ? `${lead}: ${sentence.replace(/\.$/, "")}.` : `${lead}.`;
}

/** The rows a page of a conversation's part carries, and each row's id. */
const reviewsOf = (a: CodeChangeAnswer) => a.reviews ?? [];
const commentsOf = (a: CodeChangeAnswer) => a.comments ?? [];
const findingsOf = (a: CodeChangeAnswer) => a.findings ?? [];
const reviewersOf = (a: CodeChangeAnswer) => a.reviewers ?? [];
const movesOf = (a: CodeChangeAnswer) => a.moves ?? [];
const queueOf = (a: CodeChangeAnswer) => a.queue_entries ?? [];
const queueId = (row: CodeChangeQueueEntryRow) => row.entry_id;
// A MOVE IS ITS RECORD'S AND ITS KIND'S: one edit may set a title and a description at once.
const moveId = (row: CodeChangeMoveRow) =>
  `${row.position.generation}:${row.position.seq}:${row.kind}`;
const excerptsOf = (a: CodeChangeAnswer) => Object.values(a.excerpts ?? {});
const findingPathsOf = (a: CodeChangeAnswer) => a.finding_paths ?? [];
const findingPathId = (row: CodeFindingPathRow) => `${row.path}\n${row.state}\n${row.revision}`;
const rowId = (row: { id: string }) => row.id;
// A REVIEWER IS ASKED ONCE A CHANGE: the engine keys its row by the handle.
const reviewerId = (row: CodeReviewerRow) => `${row.kind}:${row.reviewer}`;
const partNext = (a: CodeChangeAnswer) => a.next ?? "";

/**
 * Every page of a conversation's part the reader has asked for, joined first
 * page first (`lib/usePaged.ts`): the first through the part's own question,
 * each later one that question after the cursor the page before ended at —
 * and every page held asked again when what the part reads moves (`moved`,
 * {@link partMovedBy} where the tab names nothing finer), since a page the
 * reader loaded is as stale as the first. `extra` narrows the part, as a
 * revision narrows the findings.
 */
function usePagedPart<T>(
  change: CodeChangeDetail,
  part:
    | "reviews"
    | "comments"
    | "findings"
    | "excerpts"
    | "reviewers"
    | "finding_paths"
    | "viewed"
    | "moves"
    | "queue",
  pick: (a: CodeChangeAnswer) => readonly T[],
  idOf: (row: T) => string,
  extra: Readonly<Record<string, string | number | undefined>>,
  moved: string,
): Paged<T, CodeChangeAnswer> {
  const { repo, number } = change;
  const extraKey = JSON.stringify(extra);
  const params = useMemo(
    () => changePartParams({ repo, number }, part, JSON.parse(extraKey)),
    [repo, number, part, extraKey],
  );
  const first = useCodeQuery("code_change", params);
  const paged = usePaged(
    first,
    params,
    (cursor) => codeRest.query("code_change", { ...params, cursor }),
    pick,
    idOf,
    partNext,
  );
  useAskAgainWhenMoved(moved, true, paged.refresh);
  return paged;
}

/** A change's reviews, every page the reader asked for, oldest first. */
export function usePagedReviews(change: CodeChangeDetail): Paged<CodeReviewRow, CodeChangeAnswer> {
  return usePagedPart(change, "reviews", reviewsOf, rowId, {}, partMovedBy(change, "reviews"));
}

/**
 * Whom the change has asked for a review, every page the reader asked for, as
 * the conversation's rail lists them: each with who asked and why, a
 * withdrawn ask among them.
 */
export function usePagedReviewers(
  change: CodeChangeDetail,
): Paged<CodeReviewerRow, CodeChangeAnswer> {
  return usePagedPart(
    change,
    "reviewers",
    reviewersOf,
    reviewerId,
    {},
    partMovedBy(change, "reviewers"),
  );
}

/** The moves of a change's lifecycle, every page the reader asked for, oldest first. */
export function usePagedMoves(
  change: CodeChangeDetail,
): Paged<CodeChangeMoveRow, CodeChangeAnswer> {
  return usePagedPart(change, "moves", movesOf, moveId, {}, partMovedBy(change, "moves"));
}

/** A change's queue entries, every page the reader asked for, in queue order. */
export function usePagedQueue(
  change: CodeChangeDetail,
): Paged<CodeChangeQueueEntryRow, CodeChangeAnswer> {
  return usePagedPart(change, "queue", queueOf, queueId, {}, partMovedBy(change, "queue"));
}

/** A change's comments, every page the reader asked for, in thread order. */
export function usePagedComments(
  change: CodeChangeDetail,
): Paged<CodeCommentRow, CodeChangeAnswer> {
  return usePagedPart(change, "comments", commentsOf, rowId, {}, partMovedBy(change, "comments"));
}

/**
 * A change's findings as revision `revision` reads them, every page the
 * reader asked for, asked again when `moved` does.
 */
export function usePagedFindings(
  change: CodeChangeDetail,
  revision: number,
  moved: string,
): Paged<CodeFindingRow, CodeChangeAnswer> {
  return usePagedPart(change, "findings", findingsOf, rowId, { revision }, moved);
}

/** A change's findings counted by path, state and revision, followed to its last page as it
 *  arrives: its rows are few, and a badge from a partial read would undercount without saying
 *  so. */
export function usePagedFindingPaths(
  change: CodeChangeDetail,
): Paged<CodeFindingPathRow, CodeChangeAnswer> {
  const paged = usePagedPart(
    change,
    "finding_paths",
    findingPathsOf,
    findingPathId,
    {},
    partMovedBy(change, "finding_paths"),
  );
  const { more, paging, pageError, follow } = paged;
  useEffect(() => {
    if (more && !paging && pageError === null) follow();
  }, [more, paging, pageError, follow]);
  return paged;
}

/** The engine's own page of viewed marks (`gitlet.defaultViewedLimit`). */
const VIEWED_PAGE = 500;
const viewedOf = (a: CodeChangeAnswer) => a.viewed ?? [];
const viewedId = (row: CodeViewedRow) => row.path_digest;

/** The reader's viewed marks on a change, followed to their last page: a partial read would
 *  call a viewed file unviewed without saying so. */
export function usePagedViewed(change: CodeChangeDetail): Paged<CodeViewedRow, CodeChangeAnswer> {
  const paged = usePagedPart(
    change,
    "viewed",
    viewedOf,
    viewedId,
    { limit: VIEWED_PAGE },
    partMovedBy(change, "viewed"),
  );
  const { more, paging, pageError, follow } = paged;
  useEffect(() => {
    if (more && !paging && pageError === null) follow();
  }, [more, paging, pageError, follow]);
  return paged;
}

/**
 * The lines around each finding, a page beside each page of findings (the same
 * bound and order), asked again only when somebody reviews.
 */
export function usePagedExcerpts(change: CodeChangeDetail): Paged<CodeExcerpt, CodeChangeAnswer> {
  return usePagedPart(change, "excerpts", excerptsOf, rowId, {}, partMovedBy(change, "excerpts"));
}

/**
 * The reader's standing findings as the review dialog holds them: every one,
 * once the read has reached its last page (`findings`), or why it has not —
 * still reading (`findings` null, no `error`), or refused.
 */
export interface StandingRead {
  findings: CodeFindingRow[] | null;
  error: string | null;
  refusal: QueryRefusal | LogRefusal | null;
  detail?: string;
  /** Read the set again from its first page, after a refusal. */
  retry: () => void;
}

/**
 * The reader's own STANDING findings on the change — open, or answered by an
 * author — which a review of theirs may carry (`gitlet.Review.Carries`): the
 * findings a review of a later revision supersedes by leaving them out. READ
 * WHOLE, the engine's `standing` part paged to its last cursor, because a set
 * the dialog does not hold is a set the press would supersede unseen: the
 * findings part pages the change's whole history oldest first, so a
 * reviewer's NEWEST standing findings were past its first page. The engine
 * keeps at most 1 024 of them a reviewer (`gitlet.MaxStandingFindings`), six
 * pages of {@link CHANGE_PART_PAGE}. None for a reader bound to no seat, who
 * raised none.
 */
export function useStandingFindings(change: CodeChangeDetail, handle: string): StandingRead {
  const [attempt, setAttempt] = useState(0);
  const [read, setRead] = useState<Omit<StandingRead, "retry">>({
    findings: null,
    error: null,
    refusal: null,
  });
  const { repo, number } = change;
  useEffect(() => {
    if (handle === "") {
      setRead({ findings: [], error: null, refusal: null });
      return;
    }
    setRead({ findings: null, error: null, refusal: null });
    const abort = new AbortController();
    void (async () => {
      const findings: CodeFindingRow[] = [];
      let cursor: string | undefined;
      try {
        for (;;) {
          // A PAGE THE ENGINE NAMED A WAIT FOR is read again once it is out,
          // the dialog still reading meanwhile ([questionWaitMs]).
          const asked = cursor;
          const read = (signal: AbortSignal) =>
            codeRest.query(
              "code_change",
              {
                name: repo,
                change: number,
                part: "standing",
                limit: CHANGE_PART_PAGE,
                ...(asked ? { cursor: asked } : {}),
              },
              signal,
            );
          const page = await readThroughWaits(read, abort.signal, questionWaitMs);
          findings.push(...(page.findings ?? []));
          if (!page.next) break;
          // A CURSOR THAT DOES NOT MOVE is no engine's of this build: said,
          // rather than asked again for ever.
          if (page.next === cursor) throw new QueryError("query_failed");
          cursor = page.next;
        }
        setRead({ findings, error: null, refusal: null });
      } catch (err) {
        if (abort.signal.aborted || isAbort(err)) return;
        const refused = err instanceof QueryError ? err : new QueryError("query_failed");
        setRead({
          findings: null,
          error: refused.message,
          refusal: refused.refusal,
          ...(refused.detail ? { detail: refused.detail } : {}),
        });
      }
    })();
    return () => abort.abort();
  }, [repo, number, handle, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { ...read, retry };
}

/** Whether one position on the code log is before another: by generation, then sequence. */
export function positionBefore(
  a: { generation: number; seq: number },
  b: { generation: number; seq: number },
): boolean {
  return a.generation === b.generation ? a.seq < b.seq : a.generation < b.generation;
}
