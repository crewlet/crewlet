/**
 * What every Doclet screen draws the same way: who a handle is, a page's
 * glyph and the words beside its title, a place written as a path, and an
 * address that names nothing. The bar the lists sit under, the row of spaces
 * and the search, is `bar.tsx`'s, so a reader that draws a page's words, Home
 * among them, fetches no bar.
 *
 * # Who a handle is
 *
 * Every author, last saver, commenter, revision author and change actor is ONE
 * NAME, the one the record carries (`iam.ActorFor`): a person writes AS their
 * seat, so the name is the seat's handle, and a credential the directory binds
 * to no seat writes under its own login. A handle the chart holds is drawn as
 * that seat, with the face the chart gives it ([usePeople]), and anything else
 * is a login, drawn as its own words. There is no second name beside the
 * author to prefer over it, so a page's author, its last save and its activity
 * can never name one person three ways; a change the engine itself made names
 * nobody and is drawn as the engine ([changedBy]). The page reader rebuilt every badge
 * from a name and a kind, which dropped each agent's own character and drew a
 * seat the chart no longer holds as an agent.
 *
 * # Colour is a state, never a kind
 *
 * A draft is a state and wears the warning tone; a tool skill and the
 * onboarding page are KINDS and are drawn neutral, as words ([PageTags]). The
 * reader drew both kinds in state tones, so the onboarding page read as a page
 * with something wrong with it.
 */

import { Children, type ReactNode } from "react";
import { ButtonLink, EmptyState, Tag } from "@crewlethq/ui";
import { FileTextGlyph, FolderGlyph } from "@crewlethq/icons/glyphs";
import { href } from "~/app/router.tsx";
import { authorWords } from "~/lib/attribution.ts";
import { plainText } from "~/lib/markdownText.ts";
import { useQuery } from "~/lib/useQuery.ts";
import { useSeatBadgeOf, type SeatBadge } from "~/lib/seats.ts";
import { SeatAvatar } from "~/ui/SeatAvatar.tsx";
import type { QueryErrorCode } from "~/contract/errors.ts";
import { PAGE_CHANGES } from "~/contract/pages.ts";
import type {
  LogRefusal,
  PageChange,
  PageContainer,
  PageStatus,
  PageSummary,
  QueryRefusal,
} from "~/protocol/index.ts";
import { repeatsTitle } from "./page/body.ts";

/** How often the spaces are read again: a space is created by a config apply. */
export const SPACES_POLL_MS = 60_000;

/** The address of one page: its id, which a rename does not move. */
export const pagePath = (id: string): string[] => ["doclet", "pages", id];

/** The composer's address, filed in a space and under a page where one is named. */
export function newPagePath(
  space?: string,
  parent?: string,
): { path: string[]; query: Record<string, string> } {
  const query: Record<string, string> = {};
  if (space) query.space = space;
  if (parent) query.parent = parent;
  return { path: ["doclet", "new"], query };
}

/** Who a handle is, with the face the chart gives them. */
export type Who = (handle: string) => SeatBadge;

/**
 * Every seat by handle or name, with its face. A handle the chart does not
 * hold keeps its own words and no kind, which is a third answer rather than
 * "an agent" ([SeatBadge]).
 */
export function usePeople(): Who {
  return useSeatBadgeOf();
}

const CHANGE_WORDS = new Map<string, { verb: string; phrase: string }>(
  PAGE_CHANGES.map((c) => [c.kind, { verb: c.verb, phrase: c.phrase }]),
);

/**
 * What a change to a page reads as: `verb` before the page's title, `phrase`
 * where the page goes without saying. A kind this build has no words for (a
 * newer engine's) reads as itself rather than as nothing.
 */
export function changeWords(kind: string): { verb: string; phrase: string } {
  return CHANGE_WORDS.get(kind) ?? { verb: kind, phrase: kind };
}

/**
 * The note a change carries under who made it, as the prose it renders to, or
 * "" when it has none worth drawing: what a save's writer said it changed, a
 * comment's words, a new page's first line.
 *
 * NEVER THE TITLE AGAIN. A new page's excerpt is the body's first line, and a
 * seat opens a page with `# {title}` more often than not, so a row named the
 * page and then named it again as its note. Such a note is dropped rather than
 * replaced: the line under it is in the page, and a feed carries no body to
 * read it from.
 */
export function changeNote(change: Pick<PageChange, "excerpt" | "title">): string {
  const note = plainText(change.excerpt ?? "");
  return repeatsTitle(note, change.title ?? "") ? "" : note;
}

/**
 * Who made a change, as the one name a row draws: the name the record carries
 * (`iam.ActorFor`), a seat's handle or a credential's login, and "" for the
 * engine's own change, which a row draws as the engine rather than as the name
 * it writes under.
 */
export function changedBy(change: Pick<PageChange, "actor" | "actor_kind">): string {
  return change.actor_kind === "system" ? "" : (change.actor ?? "");
}

/**
 * Who made a change, as its line names them: the writer's name, "with the
 * assistant" where the write came through the Dashboard Assistant
 * (`authorWords`, off the server-set `operator_id`), or "The engine". The
 * grant id is never printed.
 */
export function changeAuthor(
  change: Pick<PageChange, "actor" | "actor_kind" | "operator_id">,
  who: Who,
): string {
  const by = changedBy(change);
  return by ? authorWords(who(by).name, change.operator_id) : "The engine";
}

/** A seat's face, sized for a line of text, and named by the words beside it. */
export function Face({
  handle,
  who,
  size = "xs",
}: {
  handle: string;
  who: Who;
  size?: "xs" | "sm";
}) {
  const seat = who(handle);
  return (
    <SeatAvatar
      name={seat.name}
      // A KIND THE CHART DOES NOT KNOW is drawn with the kit's default
      // outline, the agent's; the name beside it is the handle as written.
      kind={seat.kind ?? "agent"}
      avatar={seat.avatar}
      size={size}
      decorative
    />
  );
}

/** A page's glyph: a folder for a page with nothing written in it, else a document. */
export function PageGlyph({ folder }: { folder?: boolean | undefined }) {
  return folder ? <FolderGlyph size="sm" /> : <FileTextGlyph size="sm" />;
}

/**
 * The words a page wears beside its title: Draft and Trashed, states, Draft in
 * its tone; and Tool skill and Onboarding, kinds, as neutral outlined words.
 */
export function PageTags({
  status,
  skill,
  onboarding,
}: {
  status?: PageStatus | undefined;
  skill?: boolean | undefined;
  onboarding?: boolean | undefined;
}) {
  return (
    <>
      {status === "draft" && (
        <Tag
          size="xs"
          variant="warning"
          title="Unfinished: search leaves it out until it is published"
        >
          Draft
        </Tag>
      )}
      {status === "trashed" && (
        <Tag size="xs" variant="neutral" title="In the trash, hidden from search">
          Trashed
        </Tag>
      )}
      {skill && (
        <Tag size="xs" appearance="outline" title="Instructions for agents">
          Tool skill
        </Tag>
      )}
      {onboarding && (
        <Tag size="xs" appearance="outline" title="Where a new seat's reading starts">
          Onboarding
        </Tag>
      )}
    </>
  );
}

/** The company's spaces, polled with the rest of Doclet. */
export function useSpaces(): {
  spaces: PageContainer[];
  /** The spaces have answered at least once. */
  read: boolean;
  loading: boolean;
  error: QueryErrorCode | null;
  /** Why the read was refused, beside `error`: what `QueryState` names. */
  refusal: QueryRefusal | LogRefusal | null;
  /** The space tool skills are written in, "" where the company has none. */
  skills: string;
} {
  const containers = useQuery("containers", undefined, { pollMs: SPACES_POLL_MS });
  return {
    spaces: containers.data?.containers ?? [],
    skills: containers.data?.skills ?? "",
    read: containers.data !== null,
    loading: containers.loading,
    error: containers.error,
    refusal: containers.refusal,
  };
}

/** An address in Doclet that names nothing: what it was, and the way back. */
export function NotInDoclet({
  icon,
  title,
  description,
}: {
  icon: ReactNode;
  title: string;
  description: string;
}) {
  return (
    <EmptyState
      icon={icon}
      title={title}
      description={description}
      action={
        <ButtonLink variant="secondary" href={href(["doclet"])}>
          Back to Doclet
        </ButtonLink>
      }
    />
  );
}

/**
 * A place written as a path ("Core / ADR 1 / Meeting notes"): its first
 * segment, then each next one behind a "/".
 *
 * A SEPARATOR TRAVELS WITH THE SEGMENT IT INTRODUCES. Each "/" and the segment
 * after it are one unit that never breaks inside (`.knowledge-step`), so a path
 * too long for its line breaks BEFORE a "/", never after it, and a long
 * segment wraps its own words beside its "/". Drawn as loose items of one
 * wrapping row, a page's "Space: Core / ADR 1: …" left the "/" alone on a line
 * at every width, and the composer's "File it in [space] /" left it dangling
 * at the end of a phone's line with the select it introduces under it.
 */
export function PathSteps({ children }: { children: ReactNode }) {
  const [head, ...rest] = Children.toArray(children);
  return (
    <span className="knowledge-path">
      {head}
      {rest.map((step, i) => (
        <span key={i} className="knowledge-step">
          <span aria-hidden="true">/</span>
          {step}
        </span>
      ))}
    </span>
  );
}

/** The pages of a space as places to file under, each with the path above it. */
export function placesIn(pages: readonly PageSummary[]): { page: PageSummary; path: string }[] {
  const byID = new Map(pages.map((p) => [p.id, p]));
  const pathOf = (page: PageSummary): string => {
    const steps: string[] = [];
    const seen = new Set<string>();
    let at = page.parent_id ? byID.get(page.parent_id) : undefined;
    while (at && !seen.has(at.id)) {
      seen.add(at.id);
      steps.unshift(at.title);
      at = at.parent_id ? byID.get(at.parent_id) : undefined;
    }
    return steps.join(" / ");
  };
  return pages.map((page) => ({ page, path: pathOf(page) }));
}
