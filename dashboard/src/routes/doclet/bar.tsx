/**
 * The bar Doclet's lists sit under (the landing, a space and the results) and
 * an address that names no page: the search, New page, and the row of spaces
 * under the page bar. A module apart from the parts every Doclet screen draws
 * (`parts.tsx`), so a reader that draws a page's words, Home among them,
 * fetches no bar.
 */

import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button, Input, KeyChip, Tabs } from "@crewlethq/ui";
import { FolderGlyph, PlusGlyph, SearchGlyph } from "@crewlethq/icons/glyphs";
import { PageActions } from "~/app/frame/PageActions.tsx";
import { href, useNavigator, useRoute } from "~/app/router.tsx";
import { useSearchTarget } from "~/app/searchTarget.ts";
import { plural } from "~/lib/format.ts";
import { useWriteAccess } from "~/lib/useWriteAccess.ts";
import { newPagePath, useSpaces } from "./parts.tsx";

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
 * The search, in the page bar of Doclet's landing, a space and the results. It
 * navigates to the results with the phrase in the address, so a search is a
 * place a reader can come back to.
 */
export function DocletSearchBar() {
  const route = useRoute();
  const nav = useNavigator();
  const box = useRef<HTMLInputElement>(null);
  useSearchTarget(box);
  const onResults = route.path.length === 1 && route.path[0] === "doclet";
  const urlQ = onResults ? (route.query.get("q") ?? "") : "";
  const [draft, setDraft] = useState(urlQ);
  // THE ADDRESS WINS WHEN IT MOVES: Back to an earlier search, or a pasted
  // link, puts that search's phrase in the box.
  useEffect(() => {
    if (onResults) setDraft(urlQ);
  }, [onResults, urlQ]);

  // THE PHRASE ALREADY ON SCREEN pushes nothing: a second press is not a step
  // Back has to undo.
  const go = (phrase: string) => {
    if (!onResults || phrase !== urlQ) nav.to(["doclet"], { q: phrase });
  };

  return (
    // THE BAR'S FIND FIELD (`page-find`, as a gallery's search is): on a phone
    // it keeps a floor and the actions take the next line, so every control
    // stays in view at its own width.
    <form
      role="search"
      aria-label="Search the knowledge base"
      className="knowledge-search page-find"
      onSubmit={(event) => {
        event.preventDefault();
        go(draft.trim());
      }}
    >
      <Input
        type="search"
        inputSize="sm"
        width="full"
        ref={box}
        aria-label="Search pages"
        placeholder="Search pages"
        leading={<SearchGlyph size="sm" />}
        value={draft}
        onChange={(event) => setDraft(event.target.value)}
        clearLabel="Clear the search"
        onClear={() => {
          setDraft("");
          if (onResults) go("");
        }}
      />
    </form>
  );
}

/**
 * The page bar of Doclet's LISTS (the landing, a space, the results): the
 * search, then the screen's own actions.
 *
 * NOT A PAGE'S BAR, nor the composer's. A screen that is one page, read or
 * being written, fills its bar with that page's own actions (the watch,
 * History, Edit and More; Discard, Save as draft and Publish), and the trail
 * is the one thing on a bar that gives way, so a search field beside them
 * would take its width from the page's ancestors. There, `/` opens the palette,
 * which searches pages as well.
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
