/**
 * The store: every integration a company can add, the engine's own beside the
 * modules other people publish, in tiles to pick one from.
 */

import { useState, type ReactNode } from "react";
import {
  Button,
  Callout,
  CatalogTile,
  FilterChip,
  FilterChipGroup,
  Input,
  TileGrid,
  type CatalogTileStatus,
} from "@crewlethq/ui";
import { SearchGlyph } from "@crewlethq/icons/glyphs";
import { MODULE_CATEGORIES, headingOf, orderOf } from "./categories.ts";
import { searched } from "./search.ts";

/** One thing to pick. */
export interface Offer {
  key: string;
  category: string;
  href: string;
  mark: ReactNode;
  title: string;
  summary: string;
  /** Who made it, for a module: the engine's own say nothing. */
  publisher?: string;
  /** What comes with it, which people look for by its own name. */
  products?: readonly { title: string; summary: string; category: string }[];
  /** Found by its own words alone ([searched]). */
  apart?: boolean;
  status?: CatalogTileStatus | undefined;
}

/** An offer as a search shows it. */
export interface Found extends Offer {
  /** The product it was found by, where its own title doesn't say why it is here. */
  by?: string | undefined;
}

/** What the store shows for a search and a category, the page's order kept ([searched]). */
export function found(offers: readonly Offer[], words: string, category: string): Found[] {
  const within = offers
    .filter((o) => !category || [o, ...(o.products ?? [])].some((p) => p.category === category))
    .sort((a, b) => orderOf(a.category) - orderOf(b.category));
  return searched(within, words).map(({ it, by }) => ({ ...it, by }));
}

export function StorePage({
  offers,
  problem,
  off,
  readAt,
  onAgain,
  onAdd,
  held,
}: {
  offers: readonly Offer[];
  /** Why the store's list is missing or not the newest, or empty. */
  problem: string;
  /** Whether this node reads no list at all, so that it offers only Crewlet's own. */
  off: boolean;
  /** When the list shown was read, or null where there is none. */
  readAt: string | null;
  onAgain: () => void;
  onAdd: () => void;
  /** Why this reader can't look a package up, or null. */
  held: string | null;
}) {
  const [words, setWords] = useState("");
  const [category, setCategory] = useState("");
  const matching = found(offers, words, category);
  // A SEARCH THAT FINDS NOTHING STILL SHOWS WHAT THERE IS: the list is short
  // enough to look through, and an empty page says only that a word was wrong.
  const shown = matching.length > 0 ? matching : found(offers, "", category);
  const add = (label: string) => (
    <Button
      variant="ghost"
      size="small"
      {...(held ? { disabled: true, disabledReason: held } : {})}
      onClick={onAdd}
    >
      {label}
    </Button>
  );
  return (
    <>
      <h2 className="int-store-title">Store</h2>
      {problem !== "" && (
        <Callout
          variant="neutral"
          title="The store can't be reached"
          action={
            <Button size="small" onClick={onAgain}>
              Try again
            </Button>
          }
        >
          {readAt
            ? "This is its list as it was last read."
            : "Only what comes with Crewlet is shown. Everything you have installed keeps working."}{" "}
          <span className="t-caption">{problem}</span>
        </Callout>
      )}
      <Input
        type="search"
        value={words}
        onChange={(e) => setWords(e.target.value)}
        onClear={() => setWords("")}
        clearLabel="Clear the search"
        leading={<SearchGlyph size="sm" />}
        placeholder="Search"
        aria-label="Search the store"
      />
      <FilterChipGroup
        label="Category"
        hideLabel
        semantics="radio"
        value={category}
        onValueChange={(next) => setCategory(next ?? "")}
      >
        <FilterChip value="">All</FilterChip>
        {MODULE_CATEGORIES.filter((c) => offers.some((o) => o.category === c.key)).map((c) => (
          <FilterChip key={c.key} value={c.key}>
            {c.chip}
          </FilterChip>
        ))}
      </FilterChipGroup>
      {matching.length === 0 && (
        <p role="status">
          Nothing matches “{words.trim()}”. Here is everything
          {category ? ` under ${headingOf(category)}` : " there is"}.
        </p>
      )}
      <TileGrid as="ul">
        {shown.map((o) => (
          <CatalogTile
            key={o.key}
            as="li"
            mark={o.mark}
            title={
              <>
                <a className="int-tile-link" href={o.href}>
                  {o.title}
                </a>
                {o.publisher && <span className="int-tile-by"> by {o.publisher}</span>}
              </>
            }
            description={o.summary}
            status={o.status}
            meta={o.by && `With ${o.by}`}
          />
        ))}
      </TileGrid>
      <p className="int-store-foot">
        {off ? "Only what comes with Crewlet is offered here." : "Not here?"}{" "}
        {add("Add one from an address or a file")}
      </p>
    </>
  );
}
