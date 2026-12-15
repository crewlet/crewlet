/**
 * What a seat's harnesses keep in its home between launches: Claude Code's
 * memory index and its notes, the skills a harness wrote, its instruction
 * files. The engine carries them from one launch to the next, so they are what
 * the seat's next run starts knowing (docs/concepts/code-sandbox.md, "Where a
 * seat's harness files are kept").
 *
 * # Read part by part, deleted by a person
 *
 * One panel per harness, its files in path order with no contents; a file
 * opens into its text, asked for then (`seat_harness_file`), a part at a time
 * as its format splits it. Each part names the turn that wrote it, as a link to
 * that turn's session below, and what that turn had read: who wrote it, how
 * many more, whether any came from outside the company and whether it read
 * the web. Those marks are why a part is worth reading: a note a turn wrote
 * after reading an outsider's words is one a reader checks before trusting.
 * What a harness's newest apply left out (a file its launch delivered, one
 * past a bound, one the harness was still writing) heads its panel, read off
 * the log, so it outlives the run whose take it was.
 * The seat's lead deletes a file, or one keyed entry of it, from here, asked
 * first (`HarnessMemoryDelete.tsx`).
 *
 * # Plain text, never markup
 *
 * Every text is the harness's or a model's words, redacted by the engine: it
 * is drawn as the file holds it, so a link or an image in it is text, not a
 * request the page makes. A file past what one read shows says so, with its
 * whole size.
 *
 * The seat's TRAIL (`audit.seat.read`), as its sessions are, so it lives in
 * the same tab and asks nothing more of its reader.
 */

import { useId, useState } from "react";
import { Button, Callout, Card, CodeBlock, EmptyState, Skeleton, Tag } from "@crewlethq/ui";
import { BrainGlyph } from "@crewlethq/icons/glyphs";
import { href, useRoute } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { fmtBytes, fmtDateTime, plural, relTime } from "~/lib/format.ts";
import { useClient } from "~/lib/store-hooks.ts";
import { leftOutWords } from "~/lib/memoryLeftOut.ts";
import { usePaged } from "~/lib/usePaged.ts";
import { useQuery, withFloor } from "~/lib/useQuery.ts";
import type { Seat } from "~/lib/seats.ts";
import { DeleteMemoryButton } from "./HarnessMemoryDelete.tsx";
import type {
  HarnessAuthorKind,
  HarnessFileAnswer,
  HarnessFileKind,
  HarnessFilePart,
  HarnessMemoryAnswer,
  HarnessMemoryFile,
  HarnessMemoryLeftOut,
  HarnessMemorySet,
  HarnessTurnRead,
} from "~/contract/harnessMemory.ts";

/** What a file is to its harness, in a reader's words. */
export const FILE_KIND_LABELS: Record<HarnessFileKind, string> = {
  memory: "Memory",
  skill: "Skill",
  instructions: "Instructions",
};

/** Who wrote what a turn read, in a reader's words. */
export const AUTHOR_KIND_LABELS: Record<HarnessAuthorKind, string> = {
  agent: "an agent",
  human: "a person",
  operator: "an operator",
  system: "the engine",
};

const pickSets = (a: HarnessMemoryAnswer) => a.harnesses;
const setId = (s: HarnessMemorySet) => s.harness;
const nextOf = (a: HarnessMemoryAnswer) => a.next_cursor ?? "";

export function HarnessMemory({ seat, now }: { seat: Seat; now: number }) {
  const { socket } = useClient();
  const handle = seat.handle;
  const asked = { id: handle };
  const sets = usePaged(
    useQuery("seat_harness_memory", asked, { enabled: handle !== "" }),
    asked,
    (cursor) =>
      socket.query(
        "seat_harness_memory",
        withFloor("seat_harness_memory", JSON.stringify({ ...asked, cursor })),
      ),
    pickSets,
    setId,
    nextOf,
  );
  const first = sets.answers[0];
  return (
    <Card padding="none">
      <Card.Header
        icon={<BrainGlyph size="sm" />}
        subtitle="What its harnesses keep between launches"
      >
        <Card.Title as="h3">Harness memory</Card.Title>
      </Card.Header>
      {sets.loading && !first && (
        <Skeleton variant="text" rows={3} label="Loading this seat's harness memory" />
      )}
      <QueryState error={sets.error} refusal={sets.refusal} loading={sets.loading && !first}>
        {first && <HarnessSets handle={handle} sets={sets.items} now={now} />}
        {(sets.more || sets.paging || sets.pageError) && (
          <footer className="panel-foot">
            {sets.pageError ? (
              <QueryState error={sets.pageError} refusal={null} loading={false} />
            ) : (
              <Button size="small" variant="secondary" onClick={sets.next} disabled={sets.paging}>
                {sets.paging ? "Loading…" : "Load more harnesses"}
              </Button>
            )}
          </footer>
        )}
      </QueryState>
    </Card>
  );
}

/** Every harness's files, or why there are none. */
export function HarnessSets({
  handle,
  sets,
  now,
}: {
  handle: string;
  sets: readonly HarnessMemorySet[];
  now: number;
}) {
  if (!sets.length) {
    return (
      <EmptyState
        size="compact"
        icon={<BrainGlyph size={32} />}
        title="No harness has kept memory yet"
        description="A harness's memory, skills and instructions appear here once a run of this seat writes them."
      />
    );
  }
  return (
    <div className="col gap-2">
      {sets.map((set) => (
        <section key={set.harness} className="prof-section" aria-label={`${set.harness}'s files`}>
          <div className="row gap-1">
            <h4 className="mono">{set.harness}</h4>
            <span className="t-caption">{plural(set.files.length, "file")}</span>
          </div>
          {set.left_out && <SetLeftOut left={set.left_out} now={now} />}
          <div className="list">
            {set.files.map((file) => (
              <HarnessFileRow
                key={file.path}
                handle={handle}
                harness={set.harness}
                file={file}
                now={now}
              />
            ))}
          </div>
        </section>
      ))}
    </div>
  );
}

/**
 * What a set's newest apply left out, file by file, and the turn whose take it
 * was: kept on the log beside the set, so it reads the same after the run is
 * gone.
 */
export function SetLeftOut({ left, now }: { left: HarnessMemoryLeftOut; now: number }) {
  return (
    <Callout variant="warning" title="Left out of the last apply">
      <div className="col gap-1">
        {left.files.map((f) => (
          <span key={f.path} className="t-caption">
            <span className="mono">{f.path}</span>: {leftOutWords(f.why)}
          </span>
        ))}
        {left.more > 0 && <span className="t-caption">and {plural(left.more, "file")} more</span>}
        <TurnLink turn={left.turn_id} words="Taken from turn" />
        <span className="t-caption">{relTime(left.at, now)}</span>
      </div>
    </Callout>
  );
}

/** One file as the listing shows it, opening into its text at a press. */
export function HarnessFileRow({
  handle,
  harness,
  file,
  now,
}: {
  handle: string;
  harness: string;
  file: HarnessMemoryFile;
  now: number;
}) {
  const [open, setOpen] = useState(false);
  const textId = useId();
  return (
    <div className="thread-entry">
      <div className="row gap-1">
        <button
          type="button"
          className="as-row row gap-1 wrap spacer"
          aria-expanded={open}
          aria-controls={textId}
          onClick={() => setOpen(!open)}
        >
          <span className="mono t-cell">{file.path}</span>
          <Tag size="xs" appearance="outline">
            {FILE_KIND_LABELS[file.kind]}
          </Tag>
          <span className="t-caption">{fmtBytes(file.size)}</span>
          {file.entries.length > 1 && (
            <span className="t-caption">{plural(file.entries.length, "entry", "entries")}</span>
          )}
          <span className="spacer" />
          <span className="t-caption" title={fmtDateTime(file.written_at)}>
            {file.written_by} · {relTime(file.written_at, now)}
          </span>
        </button>
        <DeleteMemoryButton target={{ handle, harness, path: file.path }} />
      </div>
      <div id={textId}>
        {open && <HarnessFileText handle={handle} harness={harness} path={file.path} />}
      </div>
    </div>
  );
}

/** One file's text, asked for once it is opened. */
function HarnessFileText({
  handle,
  harness,
  path,
}: {
  handle: string;
  harness: string;
  path: string;
}) {
  const text = useQuery("seat_harness_file", { id: handle, harness, path });
  return (
    <>
      {text.loading && !text.data && <Skeleton variant="text" rows={3} label={`Loading ${path}`} />}
      <QueryState error={text.error} refusal={text.refusal} loading={text.loading && !text.data}>
        {text.data && <HarnessFileView answer={text.data} />}
      </QueryState>
    </>
  );
}

/** What a file's read answered: its parts, or why it shows none or shows it whole. */
export function HarnessFileView({ answer }: { answer: HarnessFileAnswer }) {
  if (answer.unreadable) {
    return (
      <Callout variant="warning">
        <strong>Its content could not be read.</strong> {answer.unreadable}
      </Callout>
    );
  }
  const shown = answer.parts.reduce((n, p) => n + new TextEncoder().encode(p.text).length, 0);
  return (
    <div className="col gap-1">
      {answer.whole && <p className="t-caption">Shown whole: {answer.whole}</p>}
      {answer.parts.map((part, i) => (
        <HarnessPartView
          key={`${part.key}#${i}`}
          handle={answer.handle}
          harness={answer.harness}
          path={answer.file.path}
          part={part}
        />
      ))}
      {answer.cut && (
        <p className="t-caption">{cutWords(shown, answer.file.size, answer.parts_omitted)}</p>
      )}
    </div>
  );
}

/** What a cut file says of itself: how much is shown of how much, and how
 *  many of its entries are left out. */
export function cutWords(shown: number, size: number, omitted: number): string {
  const left = omitted > 0 ? `, and ${plural(omitted, "more entry", "more entries")} with it` : "";
  return `Shown up to ${fmtBytes(shown)} of its ${fmtBytes(size)}: the rest is past what one read shows${left}.`;
}

/** One part of a file: its key, its text as the file holds it, and its turn's
 *  marks; a keyed one with its own delete. */
export function HarnessPartView({
  handle,
  harness,
  path,
  part,
}: {
  handle: string;
  harness: string;
  path: string;
  part: HarnessFilePart;
}) {
  return (
    <div className="thread-entry">
      {(part.key || part.turn_id) && (
        <div className="row gap-1 wrap">
          {part.key && <span className="mono t-caption">{part.key}</span>}
          <span className="spacer" />
          {part.turn_id && <TurnLink turn={part.turn_id} />}
          {part.key && <DeleteMemoryButton target={{ handle, harness, path, entry: part.key }} />}
        </div>
      )}
      {part.read && <TurnReadMarks read={part.read} />}
      <CodeBlock
        plain
        focusWhenScrollable
        label={part.key ? `${path}: ${part.key}` : path}
        code={part.text}
      />
    </div>
  );
}

/** A turn, as a link to its session in the Sessions section below, after words. */
function TurnLink({ turn, words = "Written by turn" }: { turn: string; words?: string }) {
  const route = useRoute();
  const opens = href(route.path, { ...Object.fromEntries(route.query), session: turn });
  return (
    <span className="t-caption">
      {words}{" "}
      <a className="t-link mono prose-link" href={opens}>
        {turn}
      </a>
    </span>
  );
}

/** What the turn that wrote a part had read: its authors, and the two marks. */
export function TurnReadMarks({ read }: { read: HarnessTurnRead }) {
  const who = read.authors.map((a) => (a.seat ? a.seat : AUTHOR_KIND_LABELS[a.kind]));
  if (read.more_authors_past) who.push(`over ${read.more_authors} more`);
  else if (read.more_authors > 0) who.push(`+${read.more_authors} more`);
  return (
    <div className="row gap-1 wrap">
      {who.length > 0 ? (
        <span className="t-caption">Read words by {who.join(", ")}</span>
      ) : (
        <span className="t-caption">Read nobody else's words</span>
      )}
      {read.outside && (
        <Tag
          size="xs"
          variant="warning"
          title="Something this turn read came from outside the company"
        >
          outside the company
        </Tag>
      )}
      {read.web && (
        <Tag size="xs" variant="warning" title="This turn read web content nothing attributes">
          read the web
        </Tag>
      )}
    </div>
  );
}
