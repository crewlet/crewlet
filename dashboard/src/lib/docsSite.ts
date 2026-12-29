/**
 * Where the engine's documentation is published. One base, so a move of the
 * site is one edit.
 */

/**
 * The newest release's copy of the docs (`/engine/latest/`; main is
 * `/engine/next/`, an older line `/engine/vX.Y/`). See `docs/index.md`.
 */
export const DOCS_BASE = "https://docs.crewlet.com/engine/latest/";

/** How a sentence of the engine's names a page: by its file, with its heading where it names one. */
export const DOCS_PAGE = String.raw`\bdocs\/[\w/-]+\.md(?:#[\w-]+)?`;

/**
 * The published address of a page the engine names by its file ([DOCS_PAGE]):
 * `docs/guides/retention.md#changing-a-logs-ceiling`.
 */
export function docsHref(page: string): string {
  const [file = "", anchor] = page.split("#");
  const slug = file.replace(/^docs\//, "").replace(/\.md$/, "");
  return `${DOCS_BASE}${slug}/${anchor ? `#${anchor}` : ""}`;
}
