/**
 * Agent skills (`#/doclet/skills`): what the engine teaches its agents.
 *
 * The TOOL SKILLS are pages in the knowledge base the engine offers a phase,
 * one line each in its catalogue, and whose body a seat loads when it wants
 * the whole procedure. Each row says who they reached over thirty company
 * days, from BOTH ways a skill does (`skill_loaded_by`: loaded by the seat,
 * offered in a phase's catalogue), answered with the listing in one read
 * rather than per row.
 *
 * # Counts are totals
 *
 * Every number here is the engine's total, never the length of what one window
 * carried: a catalogue of six hundred skills says six hundred with the first
 * five hundred drawn and "Load more".
 *
 * # The tool skills' order is the engine's
 *
 * The listing is read a window at a time, so the ENGINE orders it: by name
 * (`order: "title"`), or newest first (`order: "newest"`, from the skill rows'
 * own index), asked by the Skill and Updated heads and kept in `sort=`:
 * `title` or `-updated`, the grid's own key, so the column the engine ordered
 * by draws the arrow. A head asks and never sorts. Sorted here, it would order
 * the rows one window held: past five hundred skills "Updated" put the newest
 * of the alphabetically first ones at the top, which reads exactly like the
 * newest skill. "Loaded by" is the usage domain's and no listing is ordered by
 * it, so it is not sortable.
 */

import { useMemo, type ReactNode } from "react";
import { NamedGlyph } from "@crewlethq/icons/glyphs/registry";
import {
  AvatarStack,
  Button,
  ButtonLink,
  Card,
  Skeleton,
  EmptyValue,
  TableDateCell,
  TableNumberCell,
  TableTextCell,
} from "@crewlethq/ui";
import { FolderGlyph, PlusGlyph, WandSparklesGlyph } from "@crewlethq/icons/glyphs";
import { href, useNavigator, useParam } from "~/app/router.tsx";
import { DataGrid } from "~/app/frame/DataGrid.tsx";

import { QueryState } from "~/components/common.tsx";
import { useViewer } from "~/lib/viewer.ts";
import { ADMIN, holds } from "~/lib/access.ts";
import { useOrg } from "~/lib/store-hooks.ts";
import { indexOrg } from "~/lib/seats.ts";
import { useNow } from "~/lib/clock.ts";
import { fmtCount } from "~/lib/format.ts";
import { engineOrder } from "~/lib/gridOrder.ts";
import { loadedBy } from "~/lib/pageReads.ts";
import { seatBadge } from "~/ui/SeatAvatar.tsx";
import { PAGE_LIST_ORDERS, type SkillLoad } from "~/contract/pages.ts";
import type { PageSummary } from "~/protocol/index.ts";
import { usePagedPages } from "./usePagedPages.ts";
import { newPagePath, useSpaces } from "./parts.tsx";

/** The tool-skill pages: published, and only skills. */
const SKILL_PAGES = { skills: true, status: "published" } as const;

type ListOrder = (typeof PAGE_LIST_ORDERS)[number];

/**
 * Each order's `sort=`: the grid's own key for the column the engine orders
 * by, so the head draws the arrow the rows were read in.
 */
const ORDER_SORT: Record<ListOrder, string> = { title: "title", newest: "-updated" };

/** The order a `sort=` asks for, the knowledge base's own for any other value. */
export function skillOrderOf(sort: string): ListOrder {
  return PAGE_LIST_ORDERS.find((order) => ORDER_SORT[order] === sort) ?? "title";
}

export function Skills() {
  const [sort, setSort] = useParam("sort", "");
  return <ToolSkills order={skillOrderOf(sort)} onSort={setSort} />;
}

/**
 * What an empty catalogue says, and the two ways to fill it: the space tool
 * skills are written in, and a new page filed there.
 *
 * NAMED AND LINKED, from the space the engine names (`containers.skills`). It
 * said "Add a page to the skills space that names a tool." with no way to that
 * space and no page to start. The new page is an admin's to write (the engine
 * holds the space closed to everybody else), so it is held for anybody else
 * with that reason, and a company with tool skills off is told so.
 */
function useNoToolSkills(): { title: string; hint: string; action?: ReactNode } {
  const { spaces, skills } = useSpaces();
  const viewer = useViewer();
  const nav = useNavigator();
  if (!skills) {
    return {
      title: "No tool skills",
      hint: "This company turned tool skills off: no space is set aside for them.",
    };
  }
  const name = spaces.find((s) => s.key === skills)?.name || skills;
  const to = newPagePath(skills);
  const admin = holds(viewer.grants, ADMIN);
  return {
    title: "No tool skills yet",
    hint: `A tool skill is a page in the ${name} space that teaches agents one tool.`,
    action: (
      <span className="row gap-2 wrap">
        <ButtonLink
          size="small"
          variant="secondary"
          leadingIcon={<FolderGlyph size="sm" />}
          href={href(["doclet", skills])}
        >
          {`Open ${name}`}
        </ButtonLink>
        <Button
          size="small"
          variant="primary"
          leadingIcon={<PlusGlyph size="sm" />}
          disabledReason={admin ? undefined : "Only an admin adds a tool skill."}
          title={admin ? undefined : "Only an admin adds a tool skill."}
          onClick={() => nav.to(to.path, to.query)}
        >
          New page
        </Button>
      </span>
    ),
  };
}

function ToolSkills({ order, onSort }: { order: ListOrder; onSort: (sort: string) => void }) {
  const org = useOrg();
  const index = useMemo(() => indexOrg(org), [org]);
  const now = useNow();
  const asked = useMemo(() => ({ ...SKILL_PAGES, order }), [order]);
  const listing = usePagedPages(asked, { pollMs: 60_000 });
  // IN THE ENGINE'S ORDER, as answered: see the module doc.
  const rows = listing.rows;
  const name = (handle: string) => index.byHandle.get(handle)?.name ?? handle;
  const kindOf = (handle: string) => index.byHandle.get(handle)?.kind;
  const avatarOf = (handle: string) => index.byHandle.get(handle)?.avatar;
  const loads = (row: PageSummary): SkillLoad[] | null =>
    listing.loadedBy ? (listing.loadedBy[row.id] ?? []) : null;
  const noSkills = useNoToolSkills();

  // THE FIRST PAGE IN FLIGHT IS A SKELETON: `QueryState` draws nothing while
  // it waits, and the screen was its two tabs over an empty page.
  if (listing.loading && rows.length === 0 && !listing.error) {
    return <Skeleton variant="text" rows={6} label="Loading tool skills" />;
  }
  return (
    <QueryState
      error={listing.error}
      refusal={listing.refusal}
      loading={listing.loading}
      empty={rows.length ? undefined : noSkills}
    >
      <Card padding="none">
        <Card.Header icon={<WandSparklesGlyph size="sm" />} count={listing.total ?? rows.length}>
          <Card.Title>Tool skills</Card.Title>
        </Card.Header>
        <DataGrid<PageSummary>
          rows={rows}
          rowKey={(r) => r.id}
          {...engineOrder(ORDER_SORT[order], Object.values(ORDER_SORT), ORDER_SORT.title, onSort)}
          rowHref={(r) => href(["doclet", "pages", r.id])}
          phoneRows="compact"
          columns={[
            {
              key: "title",
              header: "Skill",
              floor: "14rem",
              sortable: true,
              phoneLead: true,
              cell: (r) => (
                <TableTextCell icon={<NamedGlyph name={"wand-sparkles"} size="xs" />}>
                  {r.title}
                </TableTextCell>
              ),
            },
            {
              key: "loaded",
              header: "Loaded by, 30 days",
              drop: 2,
              cell: (r) => {
                const l = loads(r);
                if (l === null) return <span className="muted">Not recorded on this node</span>;
                const said = loadedBy(l, name);
                if (!said) return <span className="muted">Nobody</span>;
                const who = l.filter((x) => (said.verb === "Loaded" ? x.loaded : x.offered) > 0);
                return (
                  <span className="row gap-2" title={who.map((x) => name(x.handle)).join(", ")}>
                    <AvatarStack
                      size="xs"
                      max={3}
                      decorative
                      members={who.map((x) => ({
                        id: x.handle,
                        ...seatBadge(name(x.handle), kindOf(x.handle), avatarOf(x.handle)),
                      }))}
                    />
                    <span className="truncate">
                      {said.verb === "Loaded" ? "" : "offered to "}
                      {said.names}
                      {said.more ? ` +${said.more}` : ""}
                    </span>
                  </span>
                );
              },
            },
            {
              key: "loads",
              header: "Loads",
              shrink: true,
              align: "right",
              drop: 1,
              phoneOmit: true,
              cell: (r) => {
                const l = loads(r);
                return l === null ? (
                  <EmptyValue label="Not recorded on this node" />
                ) : (
                  <TableNumberCell value={l.reduce((n, x) => n + x.loaded, 0)} format={fmtCount} />
                );
              },
            },
            {
              key: "updated",
              header: "Updated",
              shrink: true,
              align: "right",
              sortable: true,
              cell: (r) => <TableDateCell value={r.updated_at} now={now} />,
            },
          ]}
        />
        {listing.more && (
          <Card.Footer variant="meta">
            <span className="row wrap gap-2">
              <span>
                {rows.length.toLocaleString()} of {(listing.total ?? 0).toLocaleString()} skills
                loaded.
              </span>
              <Button
                size="small"
                variant="secondary"
                onClick={listing.loadMore}
                loading={listing.paging}
              >
                Load more
              </Button>
            </span>
          </Card.Footer>
        )}
      </Card>
    </QueryState>
  );
}
