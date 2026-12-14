/**
 * The bar Doclet's lists sit under (the landing, a space and the results) and
 * an address that names no page: the search with its ranking mode beside it,
 * New page, and the row of spaces under the page bar. A module apart from the
 * parts every Doclet screen draws (`parts.tsx`), so a reader that draws a
 * page's words, Home among them, fetches no bar.
 */

import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button, Input, KeyChip, Menu, Tabs } from "@crewlethq/ui";
import { ChevronDownGlyph, FolderGlyph, PlusGlyph, SearchGlyph } from "@crewlethq/icons/glyphs";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { href, useNavigator, useRoute } from "~/app/router.tsx";
import { useSearchTarget } from "~/app/searchTarget.ts";
import { plural } from "~/lib/format.ts";
import { useSearchQuery } from "~/lib/useSearchQuery.ts";
import {
  SEARCH_MODES,
  asSearchMode,
  defaultSearchMode,
  modeLabel,
  modeUnavailable,
} from "~/lib/search.ts";
import { useWriteAccess } from "~/lib/useWriteAccess.ts";
import type { SearchMode } from "~/protocol/index.ts";
import { SPACES_POLL_MS, newPagePath, useSpaces } from "./parts.tsx";

/**
 * Every space in one row, labelled Spaces and drawn with the folder and the key
 * a space carries everywhere else: the landing's way in, and kept on a space's
 * own page with that space marked.
 *
 * LINKS IN A NAVIGATION LANDMARK, never tabs: each one goes to a place, and a
 * screen reader told it was a tab would look for a panel that never arrives.
 * The one the reader is on carries `aria-current="page"`.
 */
export function SpacesRow({ current }: { current?: string | undefined }) {
  const { spaces } = useSpaces();
  if (spaces.length === 0) return null;
  return (
    <div className="knowledge-spaces">
      {/* The landmark is named by its own label; the drawn word is the same
          name, so it is not read twice. */}
      <span className="knowledge-spaces-label" aria-hidden="true">
        Spaces
      </span>
      <Tabs
        variant="chip"
        size="sm"
        ariaLabel="Spaces"
        value={current ?? ""}
        items={spaces.map((space) => ({
          value: space.key,
          label: space.name || space.key,
          icon: <FolderGlyph size="sm" />,
          purpose: space.purpose ?? "",
          pages: space.pages,
        }))}
        renderItem={({ item, className, isActive, children }) => (
          <a
            className={className}
            href={href(["doclet", item.value])}
            aria-current={isActive ? "page" : undefined}
            title={[
              `${String(item.label)}: ${plural(Number(item.pages), "page")}`,
              String(item.purpose ?? ""),
            ]
              .filter(Boolean)
              .join(". ")}
          >
            {children}
            <KeyChip aria-hidden="true">{item.value}</KeyChip>
          </a>
        )}
      />
    </div>
  );
}

/**
 * The search, in the page bar of Doclet's landing, a space and the results: a
 * field, and the ranking mode in a menu BESIDE it. A control inside a text box is one a
 * pointer reaches by missing the box, so the menu sits next to the field
 * rather than in it.
 *
 * It navigates to the results with the phrase and the mode in the address, so
 * a search is a place a reader can come back to.
 */
export function DocletSearchBar() {
  const route = useRoute();
  const nav = useNavigator();
  const box = useRef<HTMLInputElement>(null);
  useSearchTarget(box);
  const onResults = route.path.length === 1 && route.path[0] === "doclet";
  const urlQ = onResults ? (route.query.get("q") ?? "") : "";
  const urlMode = onResults ? route.query.get("mode") : null;
  const [draft, setDraft] = useState(urlQ);
  // WHAT THE READER CHOSE, or null for the default, which is the probe's to
  // decide, so it is resolved at render rather than copied into state first.
  const [picked, setPicked] = useState<SearchMode | null>(urlMode ? asSearchMode(urlMode) : null);
  // THE ADDRESS WINS WHEN IT MOVES: Back to an earlier search, or a pasted
  // link, puts that search's phrase and mode in the box.
  useEffect(() => {
    if (onResults) setDraft(urlQ);
  }, [onResults, urlQ]);
  useEffect(() => {
    if (onResults) setPicked(urlMode ? asSearchMode(urlMode) : null);
  }, [onResults, urlMode]);

  const probe = useSearchQuery(
    "knowledge",
    { q: "", mode: "semantic" },
    { pollMs: SPACES_POLL_MS },
  );
  // THE CHOSEN MODE IS NEVER ONE THE MENU SAYS IT CANNOT RUN unless the reader
  // asked for it by name: with no embeddings provider the default is Keyword.
  const mode = picked ?? defaultSearchMode(probe.data);
  const reasonID = useId();

  const go = (phrase: string, how: SearchMode) => {
    const query: Record<string, string> = {};
    if (phrase) query.q = phrase;
    if (how !== "hybrid") query.mode = how;
    nav.to(["doclet"], query);
  };

  return (
    // THE BAR'S FIND FIELD (`page-find`, as a gallery's search is): on a phone
    // it keeps a floor and the actions take the next line, so every control
    // stays in view at its own width.
    <div className="knowledge-search page-find">
      <form
        role="search"
        aria-label="Search the knowledge base"
        onSubmit={(event) => {
          event.preventDefault();
          go(draft.trim(), mode);
        }}
      >
        <Input
          type="search"
          inputSize="sm"
          width="full"
          ref={box}
          aria-label="Search pages"
          aria-describedby={reasonID}
          placeholder="Search pages"
          leading={<SearchGlyph size="sm" />}
          value={draft}
          onChange={(event) => setDraft(event.target.value)}
          clearLabel="Clear the search"
          onClear={() => {
            setDraft("");
            if (onResults && urlQ) go("", mode);
          }}
        />
      </form>
      <Menu
        label={`Rank by: ${modeLabel(mode)}`}
        trigger={modeLabel(mode)}
        trailingIcon={<ChevronDownGlyph size="sm" />}
        triggerVariant="ghost"
        align="end"
        items={SEARCH_MODES.map((m) => {
          const why = modeUnavailable(probe.data, m.value);
          return {
            key: m.value,
            label: m.label,
            // WRITTEN, NOT ONLY HOVERED: why a mode cannot run is its second
            // line, which a keyboard and a phone reach as readily as a pointer.
            description: why ?? m.hint,
            disabled: why !== null,
            checked: m.value === mode,
            onSelect: () => {
              setPicked(m.value);
              // ON THE RESULTS A MODE CHANGES WHAT IS SHOWN, so it runs again
              // there; anywhere else it is the mode the next search runs in.
              if (onResults && urlQ) go(urlQ, m.value);
            },
          };
        })}
      />
      <span id={reasonID} hidden>
        {`Ranked by ${modeLabel(mode)}.`}
      </span>
    </div>
  );
}

/**
 * The page bar of Doclet's LISTS (the landing, a space, the results): the
 * search, then the screen's own actions.
 *
 * NOT A PAGE'S BAR, nor the composer's. A screen that is one page, read or
 * being written, fills its bar with that page's own actions (the watch,
 * History, Edit and More; Discard, Save as draft and Publish), and the trail
 * is the one thing on a bar that gives way: a search field and its ranking
 * menu beside them took some 360px from it, so at 1440 a page's ancestors fell
 * to stubs ("D…", "Product Man…"), at 768 the composer's controls wrapped under
 * the trail, and at 390 a page's bar took three rows with Edit alone on the
 * last. There, `/` opens the palette, which searches pages as well.
 */
export function DocletBar({ children }: { children?: ReactNode }) {
  return (
    <PageActions>
      <DocletSearchBar />
      {children}
    </PageActions>
  );
}

/**
 * "New page": the composer, filed in the space the screen is about where it
 * is about one. Drawn for every reader, and disabled with the reason for one
 * who cannot write.
 */
export function NewPageButton({ space }: { space?: string | undefined }) {
  const nav = useNavigator();
  const can = useWriteAccess("write_page");
  const to = newPagePath(space);
  return (
    <Button
      size="small"
      variant="secondary"
      leadingIcon={<PlusGlyph size="sm" />}
      disabledReason={can.can ? undefined : can.reason}
      title={can.can ? "Files the page in a space you choose" : can.reason}
      onClick={() => nav.to(to.path, to.query)}
    >
      New page
    </Button>
  );
}
