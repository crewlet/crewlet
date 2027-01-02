/**
 * What a seat's harnesses keep in its home between launches: Claude Code's
 * memory index and its notes, the skills a harness wrote, its instruction
 * files and its configuration (subagents, commands, hooks' scripts). The engine
 * carries them from one launch to the next, so they are what the seat's next
 * run starts knowing, and runs with (docs/concepts/code-sandbox.md, "Where a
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
 * What a harness's takes left out (a file the launch delivered, one past a
 * bound, one the harness was still writing) heads its panel, a line a file and
 * reason, read off the log, so each outlives the run whose take it was. It is a
 * warning only while the newest take left something out.
 * A text a run left that another change stands in the place of is listed under
 * that, to read beside the file and to delete once it is merged or not wanted.
 * Memory that waits for a node to apply it is in no panel yet, so it is said
 * above them all.
 * The seat's lead deletes a file, or one keyed entry of it, from here, asked
 * first (`HarnessMemoryDelete.tsx`). A skill is one entry: its files are
 * listed under its directory, which carries the one delete, and neither a file
 * of it nor an entry of one offers its own, which the engine would refuse.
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
 *
 * # A memory its vendor keeps is not here
 *
 * What GitHub Copilot CLI saves with its memory tool is on GitHub, never in the
 * box, so nothing of it is listed beside the files its runs keep. The answer
 * says where, in the engine's words, for each harness of the seat's chain whose
 * run is offered one (`vendor_kept`), so the panel is not read as all there is:
 * judged by the engine on the env the seat's runs get, and sent to whoever may
 * read the panel.
 */

import { useEffect, useId, useState } from "react";
import { Button, Callout, Card, CodeBlock, EmptyState, Skeleton, Tag } from "@crewlethq/ui";
import { BrainGlyph } from "@crewlethq/icons/glyphs";
import { href, useRoute } from "~/app/router.tsx";
import { QueryState } from "~/components/common.tsx";
import { useShown } from "~/components/useShown.tsx";
import { fmtBytes, fmtDateTime, plural, relTime } from "~/lib/format.ts";
import { ago } from "~/lib/ago.ts";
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
  HarnessMemoryUnmerged,
  HarnessMemoryWaiting,
  HarnessTurnRead,
} from "~/contract/harnessMemory.ts";

/** What a file is to its harness, in a reader's words. */
export const FILE_KIND_LABELS: Record<HarnessFileKind, string> = {
  memory: "Memory",
  skill: "Skill",
  instructions: "Instructions",
  config: "Configuration",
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

/**
 * How often the listing is read again while memory of the seat waits: a node
 * applying it pushes nothing, and tries what waits as a run starts or ends and
 * every quarter of an hour, so a minute is as soon as a reader is served. While
 * whether any waits is not known too: one unanswered read must not end it.
 */
const WAITING_POLL_MS = 60_000;

export function HarnessMemory({ seat, now }: { seat: Seat; now: number }) {
  const { socket } = useClient();
  const handle = seat.handle;
  const asked = { id: handle };
  const [waits, setWaits] = useState(false);
  const listing = useQuery("seat_harness_memory", asked, {
    enabled: handle !== "",
    pollMs: waits ? WAITING_POLL_MS : undefined,
  });
  const waiting =
    listing.data != null && (listing.data.waiting === null || listing.data.waiting.runs > 0);
  useEffect(() => setWaits(waiting), [waiting]);
  const sets = usePaged(
    listing,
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
        {first && (
          <>
            <MemoryWaiting waiting={first.waiting} now={now} />
            <HarnessSets
              handle={handle}
              sets={sets.items}
              now={now}
              vendorKept={first.vendor_kept}
            />
          </>
        )}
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

/**
 * What waits of the seat's memory for a node that can apply it: none of it is in
 * the panels, so a reader is told before taking them for all there is. Null is
 * not known, which is said, never drawn as none.
 */
export function MemoryWaiting({
  waiting,
  now,
}: {
  waiting: HarnessMemoryWaiting | null;
  now: number;
}) {
  if (!waiting) {
    return (
      <p className="t-caption">
        Whether any of its memory waits to be applied is not known: the coordination store did not
        answer.
      </p>
    );
  }
  const { runs, since, unread } = waiting;
  if (!runs && !unread) return null;
  return (
    <Callout variant="warning" title="Memory not applied yet">
      <div className="col gap-1">
        {runs > 0 && (
          <span className="t-caption">
            {`What ${plural(runs, "run")} saved waits for a data node that can apply it, and is not listed here.`}
            {since && ` The oldest was taken ${ago(since, now)}.`}
          </span>
        )}
        {unread > 0 && (
          <span className="t-caption">
            {`${plural(unread, "waiting record")} cannot be read, and will never be applied.`}
          </span>
        )}
      </div>
    </Callout>
  );
}

/** Every harness's files, or why there are none, and where a vendor keeps its own. */
export function HarnessSets({
  handle,
  sets,
  now,
  vendorKept,
}: {
  handle: string;
  sets: readonly HarnessMemorySet[];
  now: number;
  /** Where a vendor keeps a memory of the seat's this panel never lists, in the engine's words
   *  (`vendor_kept`). */
  vendorKept: readonly string[];
}) {
  if (!sets.length) {
    const files =
      "A harness's memory, skills, instructions and configuration appear here once a run of this seat writes them.";
    return (
      <EmptyState
        size="compact"
        icon={<BrainGlyph size={32} />}
        title="No harness has kept memory yet"
        description={[files, ...vendorKept].join(" ")}
      />
    );
  }
  return (
    <div className="col gap-2">
      {vendorKept.map((said) => (
        <p key={said} className="t-caption">
          {said}
        </p>
      ))}
      {sets.map((set) => (
        <section key={set.harness} className="prof-section" aria-label={`${set.harness}'s files`}>
          <div className="row gap-1">
            <h4 className="mono">{set.harness}</h4>
            <span className="t-caption">{plural(set.files.length, "file")}</span>
          </div>
          <SetLeftOuts lines={set.left_outs} now={now} />
          <SetUnmerged handle={handle} harness={set.harness} texts={set.unmerged} now={now} />
          <div className="list">
            {bySkill(set.files).map((item) =>
              "skill" in item ? (
                <HarnessSkillRow
                  key={`${item.skill}/`}
                  handle={handle}
                  harness={set.harness}
                  skill={item.skill}
                  files={item.files}
                  now={now}
                />
              ) : (
                <HarnessFileRow
                  key={item.file.path}
                  handle={handle}
                  harness={set.harness}
                  file={item.file}
                  now={now}
                />
              ),
            )}
          </div>
        </section>
      ))}
    </div>
  );
}

/** How many past left-outs a set shows before the rest take a press. */
const PAST_SHOWN = 3;

/**
 * What a set's takes left out, a line a file and reason, kept on the log beside
 * the set, so each reads the same after its run is gone. THE WARNING IS THE
 * NEWEST TAKE'S: what only earlier ones left out is listed under it as past.
 * Null is not known, which is said, never drawn as none.
 */
export function SetLeftOuts({
  lines,
  now,
}: {
  lines: readonly HarnessMemoryLeftOut[] | null;
  now: number;
}) {
  const past = lines?.filter((l) => !l.newest) ?? [];
  const { rows, more, listID } = useShown(past, PAST_SHOWN);
  if (!lines) {
    return (
      <p className="t-caption">
        What its runs left out is not known: the data node that answered runs an older build.
      </p>
    );
  }
  const newest = lines.filter((l) => l.newest);
  return (
    <>
      {newest.length > 0 && (
        <Callout variant="warning" title="Left out of its memory">
          <div className="col gap-2">
            {newest.map((l) => (
              <LeftOutLine key={`${l.why} ${l.path} ${l.entry ?? ""}`} line={l} now={now} />
            ))}
          </div>
        </Callout>
      )}
      {past.length > 0 && (
        <div className="col gap-2">
          <div className="t-label">Left out by earlier runs</div>
          <div id={listID} className="col gap-2">
            {rows.map((l) => (
              <LeftOutLine key={`${l.why} ${l.path} ${l.entry ?? ""}`} line={l} now={now} />
            ))}
          </div>
          {more}
        </div>
      )}
    </>
  );
}

/**
 * The texts of a set no run has merged yet: what a run wrote where another run or a
 * person had changed or deleted the file first. Each is read beside the file below,
 * where there is one still. Not known is said once, by {@link SetLeftOuts}.
 */
export function SetUnmerged({
  handle,
  harness,
  texts,
  now,
}: {
  handle: string;
  harness: string;
  texts: readonly HarnessMemoryUnmerged[] | null;
  now: number;
}) {
  if (!texts?.length) return null;
  return (
    <Callout variant="warning" title="Not merged yet">
      <div className="col gap-2">
        <span className="t-caption">
          Another run or a person changed or deleted these files first, so what these runs wrote is
          kept here instead of in the file.
        </span>
        <div className="list">
          {texts.map((text) => (
            <UnmergedRow
              key={`${text.digest} ${text.path}`}
              handle={handle}
              harness={harness}
              text={text}
              now={now}
            />
          ))}
        </div>
      </div>
    </Callout>
  );
}

/** One text not merged yet, opening into itself at a press, with its own delete. */
function UnmergedRow({
  handle,
  harness,
  text,
  now,
}: {
  handle: string;
  harness: string;
  text: HarnessMemoryUnmerged;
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
          <span className="mono t-cell">{text.path}</span>
          <span className="t-caption">{fmtBytes(text.size)}</span>
          <span className="spacer" />
          <span className="t-caption" title={fmtDateTime(text.at)}>
            left out {ago(text.at, now)}
          </span>
        </button>
        <DeleteMemoryButton
          target={{ handle, harness, path: text.path, unmerged: text.digest, turn: text.turn_id }}
        />
      </div>
      <div id={textId}>
        {open && (
          <HarnessFileText
            handle={handle}
            harness={harness}
            path={text.path}
            unmerged={text.digest}
          />
        )}
      </div>
    </div>
  );
}

/** One file left out, or one entry of it, and why, the last turn whose take left it
 *  out, when the log recorded that take, and how many did where more than one. */
function LeftOutLine({ line, now }: { line: HarnessMemoryLeftOut; now: number }) {
  return (
    <div className="col gap-1">
      <span className="t-caption">
        {line.path ? (
          <>
            {line.entry && (
              <>
                <span className="mono">{line.entry}</span> in{" "}
              </>
            )}
            <span className="mono">{line.path}</span>: {leftOutWords(line)}
          </>
        ) : (
          `${plural(line.files, "file")}, not named`
        )}
      </span>
      <TurnLink
        turn={line.turn_id}
        words={line.takes > 1 ? "Last taken from turn" : "Taken from turn"}
      />
      <span className="t-caption">
        recorded {ago(line.at, now)}
        {line.takes > 1 && `, ${line.takes} times in all`}
      </span>
    </div>
  );
}

/** One line of a set's listing: a file of no skill, or a skill with its files. */
type Listed = { file: HarnessMemoryFile } | { skill: string; files: HarnessMemoryFile[] };

/** A set's files in path order, each skill's gathered where its first falls. */
export function bySkill(files: readonly HarnessMemoryFile[]): Listed[] {
  const out: Listed[] = [];
  const skills = new Map<string, HarnessMemoryFile[]>();
  for (const file of files) {
    if (!file.skill) {
      out.push({ file });
      continue;
    }
    const held = skills.get(file.skill);
    if (held) {
      held.push(file);
      continue;
    }
    const group = [file];
    skills.set(file.skill, group);
    out.push({ skill: file.skill, files: group });
  }
  return out;
}

/** One skill: its directory, with the one delete that takes every file in it,
 *  over its files, which offer none of their own. */
export function HarnessSkillRow({
  handle,
  harness,
  skill,
  files,
  now,
}: {
  handle: string;
  harness: string;
  skill: string;
  files: readonly HarnessMemoryFile[];
  now: number;
}) {
  const size = files.reduce((n, f) => n + f.size, 0);
  return (
    <div className="thread-entry" role="group" aria-label={`The skill ${skill}`}>
      <div className="row gap-1">
        <span className="row gap-1 wrap spacer">
          <span className="mono t-cell">{skill}/</span>
          <Tag size="xs" appearance="outline">
            {FILE_KIND_LABELS.skill}
          </Tag>
          <span className="t-caption">{plural(files.length, "file")}</span>
          <span className="t-caption">{fmtBytes(size)}</span>
        </span>
        <DeleteMemoryButton
          target={{ handle, harness, path: skill, skill: true, records: files[0]?.skill_records }}
        />
      </div>
      <div className="list">
        {files.map((file) => (
          <HarnessFileRow key={file.path} handle={handle} harness={harness} file={file} now={now} />
        ))}
      </div>
    </div>
  );
}

/** One file as the listing shows it, opening into its text at a press; a
 *  file of a skill has no delete of its own. */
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
          {file.binary && <span className="t-caption">database</span>}
          {file.entries.length > 1 && (
            <span className="t-caption">{plural(file.entries.length, "entry", "entries")}</span>
          )}
          <span className="spacer" />
          <span className="t-caption" title={fmtDateTime(file.written_at)}>
            {file.written_by} · {relTime(file.written_at, now)}
          </span>
        </button>
        {!file.skill && <DeleteMemoryButton target={{ handle, harness, path: file.path }} />}
      </div>
      <div id={textId}>
        {open && (
          <HarnessFileText handle={handle} harness={harness} path={file.path} skill={file.skill} />
        )}
      </div>
    </div>
  );
}

/** One file's text, or one text of it not merged yet, asked for once it is
 *  opened. */
function HarnessFileText({
  handle,
  harness,
  path,
  skill,
  unmerged,
}: {
  handle: string;
  harness: string;
  path: string;
  skill?: string;
  unmerged?: string;
}) {
  const asked = { id: handle, harness, path };
  const text = useQuery("seat_harness_file", unmerged ? { ...asked, unmerged } : asked);
  return (
    <>
      {text.loading && !text.data && <Skeleton variant="text" rows={3} label={`Loading ${path}`} />}
      <QueryState error={text.error} refusal={text.refusal} loading={text.loading && !text.data}>
        {text.data && <HarnessFileView answer={text.data} skill={skill} />}
      </QueryState>
    </>
  );
}

/** What a file's read answered: its parts, or why it shows none or shows it
 *  whole. `skill` is the skill the file belongs to, whose parts offer no
 *  delete of their own. */
export function HarnessFileView({ answer, skill }: { answer: HarnessFileAnswer; skill?: string }) {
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
      {answer.file.binary && (
        <p className="t-caption">
          A database its harness keeps, carried whole: it has no text to show.
        </p>
      )}
      {answer.parts.map((part, i) => (
        <HarnessPartView
          key={`${part.key}#${i}`}
          handle={answer.handle}
          harness={answer.harness}
          path={answer.file.path}
          part={part}
          deletable={!skill}
          text={!answer.file.binary}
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
 *  marks; a keyed one with its own delete where `deletable`, false in a skill.
 *  A store's part has no `text`: its turn and marks alone. */
export function HarnessPartView({
  handle,
  harness,
  path,
  part,
  deletable,
  text,
}: {
  handle: string;
  harness: string;
  path: string;
  part: HarnessFilePart;
  deletable: boolean;
  text: boolean;
}) {
  return (
    <div className="thread-entry">
      {(part.key || part.turn_id) && (
        <div className="row gap-1 wrap">
          {part.key && <span className="mono t-caption">{part.key}</span>}
          <span className="spacer" />
          {part.turn_id && <TurnLink turn={part.turn_id} />}
          {part.key && deletable && (
            <DeleteMemoryButton target={{ handle, harness, path, entry: part.key }} />
          )}
        </div>
      )}
      {part.read && <TurnReadMarks read={part.read} />}
      {text && (
        <CodeBlock
          plain
          focusWhenScrollable
          label={part.key ? `${path}: ${part.key}` : path}
          code={part.text}
        />
      )}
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
