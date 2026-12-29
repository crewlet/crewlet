/**
 * Attaching a task, a page or an artifact to a message: a search for it, and
 * a link to it written into the box.
 *
 * A MESSAGE CARRIES NO OBJECT, ONLY WORDS (`internal/chatlet`'s note on why
 * there are no attachments): what this writes is a Markdown link to the
 * record's page in this dashboard, `[ENG-12 Rotate the tokens](#/worklet/ENG-12)`,
 * which every reader of the message opens in place (`links: "own"`) and which
 * the room's preview read resolves into its title, status and owner as each
 * reader may see it (`chat_unfurls`). The address is the dashboard's own,
 * built from the record's id by the route table, never typed.
 *
 * THE MESSAGE'S LINKS ARE WHAT ITS WORDS LINK TO THAT A ROOM PREVIEWS
 * ([previewLinks]): this dashboard's records, as whole addresses on it, and
 * changes at the company's code hosts, read from the body when it is sent, so a link
 * the person deleted before sending is not sent, and one they wrote or pasted
 * by hand is.
 *
 * NOTHING IS CHECKED AGAINST THE SENDER WHEN IT IS SENT, and nothing needs to
 * be: a preview is read AS ITS READER (`chat_unfurls` asks each record's own
 * question as the person looking at the message, and reads a pull request
 * only under an owner the company's code hosts name), so a link to
 * something a reader may not open previews nothing for them, whoever sent
 * it. A check of the sender would vouch for nobody who reads it.
 *
 * Each kind is searched by the read its own screen searches with: a task by
 * the work search, a page by its title, an artifact by the gallery's listing.
 */

import { useEffect, useId, useRef, useState, type ReactNode } from "react";

import { Input, List, ListItem, FormField } from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { FileTextGlyph, LayersGlyph, SquareKanbanGlyph } from "@crewlethq/icons/glyphs";
import { artifactPath, resolve } from "~/app/routes.ts";
import { href } from "~/app/router.tsx";
import { MAX_MESSAGE_LINKS } from "~/contract/chat.ts";
import type { LinkHost } from "~/contract/integrations.ts";
import { PAGE_ADDRESS_PREFIX } from "~/contract/links.ts";
import { addressOf } from "~/lib/addressPath.ts";
import { appRoute } from "~/lib/appRoute.ts";
import { changeAt } from "~/lib/codeHosts.ts";
import { linkTargets } from "~/lib/markdown.ts";
import { taskKeyHint, useProjectKeys } from "~/lib/projectKeys.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { noTaskWords } from "~/lib/search.ts";
import { useSearchQuery } from "~/lib/useSearchQuery.ts";
import { itemPath } from "~/lib/work.ts";

/** What can be attached. */
export type AttachKind = "task" | "page" | "artifact";

/** How many records a search lists: enough to recognise one, short enough to scan. */
const PICKER_HITS = 8;

/** Characters typed before a search is asked: one is every record. */
const MIN_QUERY = 2;

/** One record found, as the picker lists it and the link names it. */
export interface AttachHit {
  id: string;
  /** What the link says: the record's code and title. */
  label: string;
  /** The record's page in this dashboard, built by the route table. */
  address: string;
}

/** Each kind's words; a task's example key is the company's own ([taskKeyHint]). */
const KINDS: Record<
  AttachKind,
  { title: string; field: string; helper: (keys: ReadonlySet<string>) => string; icon: ReactNode }
> = {
  task: {
    title: "Attach a Worklet task",
    field: "Find a task",
    helper: taskKeyHint,
    icon: <SquareKanbanGlyph size="md" />,
  },
  page: {
    title: "Attach a Doclet page",
    field: "Find a page",
    helper: () => "Words from its title.",
    icon: <FileTextGlyph size="md" />,
  },
  artifact: {
    title: "Attach an artifact",
    field: "Find an artifact",
    helper: () => "Words from its title.",
    icon: <LayersGlyph size="md" />,
  },
};

/**
 * A Markdown link to a record, its label escaped so a bracket in a title
 * cannot end the label early and turn the rest of it into an address.
 */
export function recordLink(hit: AttachHit): string {
  const label = hit.label.replace(/[\\[\]]/g, (c) => `\\${c}`);
  return `[${label}](${hit.address})`;
}

/** The screens whose page is one record the room previews: a task, a page, an artifact. */
const RECORD_SCREENS: ReadonlySet<string> = new Set(["item", "page", "artifact"]);

/**
 * The links `body` names that a room previews, as the message's links: each of
 * this dashboard's records as a whole address of its page, rebuilt from its
 * path, and each change at a code host of the company's as written (`hosts`);
 * once each, in the order written, and no more than a message carries
 * ([MAX_MESSAGE_LINKS]).
 */
export function previewLinks(body: string, hosts: readonly LinkHost[]): string[] {
  // By what each is of: two pages of one change are one preview.
  const out = new Map<string, string>();
  for (const target of linkTargets(body)) {
    if (out.size === MAX_MESSAGE_LINKS) break;
    const url = addressOf(target);
    const change = url && changeAt(url, hosts);
    if (change) {
      if (!out.has(change)) out.set(change, target);
      continue;
    }
    const page = appRoute(target);
    if (page === null) continue;
    const where = resolve(page.path);
    if (!where.resolved || !RECORD_SCREENS.has(where.screen)) continue;
    const record = new URL(page.canonical, location.href).href;
    out.set(record, record);
  }
  return [...out.values()];
}

export function AttachDialog({
  kind,
  onPick,
  onClose,
}: {
  kind: AttachKind;
  onPick: (hit: AttachHit) => void;
  onClose: () => void;
}) {
  const [q, setQ] = useState("");
  const words = q.trim();
  const id = useId();
  const field = useRef<HTMLInputElement | null>(null);
  useEffect(() => field.current?.focus(), []);
  const said = KINDS[kind];
  const keys = useProjectKeys();
  return (
    <Modal open size="sm" title={said.title} icon={said.icon} onClose={onClose}>
      <div className="col gap-3">
        <FormField label={said.field} htmlFor={id} helper={said.helper(keys)}>
          <Input id={id} ref={field} value={q} onChange={(event) => setQ(event.target.value)} />
        </FormField>
        {words.length < MIN_QUERY ? (
          <p className="t-caption muted">Type two characters to search.</p>
        ) : kind === "task" ? (
          <TaskHits q={words} onPick={onPick} />
        ) : kind === "page" ? (
          <PageHits q={words} onPick={onPick} />
        ) : (
          <ArtifactHits q={words} onPick={onPick} />
        )}
      </div>
    </Modal>
  );
}

function TaskHits({ q, onPick }: { q: string; onPick: (hit: AttachHit) => void }) {
  const search = useSearchQuery("work_search", { q, limit: PICKER_HITS });
  // A REFUSED SEARCH LISTS NOTHING: a kept answer would be another term's hits.
  const hits = search.error ? [] : (search.data?.hits ?? []);
  return (
    <Hits
      loading={search.loading && !search.data}
      hits={hits.map((h) => ({
        id: h.id,
        label: `${h.key} ${h.title}`,
        address: href(itemPath({ id: h.id, key: h.key })),
      }))}
      none={noTaskWords(search)}
      onPick={onPick}
    />
  );
}

function PageHits({ q, onPick }: { q: string; onPick: (hit: AttachHit) => void }) {
  const found = useQuery("pages", { title: q, limit: PICKER_HITS });
  const hits = found.error ? [] : (found.data?.pages ?? []);
  return (
    <Hits
      loading={found.loading && !found.data}
      hits={hits.map((p) => ({
        id: p.id,
        label: p.title,
        address: `${PAGE_ADDRESS_PREFIX}${p.id}`,
      }))}
      none="No page has that in its title."
      onPick={onPick}
    />
  );
}

function ArtifactHits({ q, onPick }: { q: string; onPick: (hit: AttachHit) => void }) {
  const found = useQuery("artifacts", {
    scope: "all",
    sort: "updated",
    "max-keys": PICKER_HITS,
    q,
  });
  const hits = found.error ? [] : (found.data?.contents ?? []);
  return (
    <Hits
      loading={found.loading && !found.data}
      hits={hits.map((a) => ({ id: a.id, label: a.title, address: href(artifactPath(a.id)) }))}
      none="No artifact has that in its title."
      onPick={onPick}
    />
  );
}

function Hits({
  loading,
  hits,
  none,
  onPick,
}: {
  loading: boolean;
  hits: readonly AttachHit[];
  none: string;
  onPick: (hit: AttachHit) => void;
}) {
  if (loading) return <p className="t-caption muted">Searching…</p>;
  if (hits.length === 0) return <p className="t-caption muted">{none}</p>;
  // A TITLE IS CUT AT A LINE, NOT A PIXEL: two lines keep the key that leads
  // it whole and the opening words that tell like titles apart, and the row's
  // tooltip holds the rest.
  return (
    <List variant="divided">
      {hits.map((hit) => (
        <ListItem key={hit.id} title={hit.label} onClick={() => onPick(hit)}>
          <span className="clamp">{hit.label}</span>
        </ListItem>
      ))}
    </List>
  );
}
