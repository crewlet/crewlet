/**
 * Where an integration's documentation is published, for every link the
 * integrations screens draw to it: a tile's Learn more and a section a step
 * points at.
 *
 * Each page is `docs/integrations/<doc>.md` in the engine's tree, and each
 * anchor a heading on it, which `app/links.test.ts` holds to the file.
 */

import { docsHref } from "~/lib/docsSite.ts";

/** A section of an integration's page: the page's slug and a heading's anchor. */
export interface DocSection {
  doc: string;
  anchor: string;
}

/**
 * The published address of an integration's page, or of one section of it.
 *
 * WITH THE PAGE'S TRAILING SLASH, because every page on the site is a
 * directory: the slashless spelling answers a redirect to this one, a round
 * trip on every click before the page loads.
 */
export function integrationDocHref(doc: string, anchor?: string): string {
  return docsHref(`docs/integrations/${doc}.md${anchor ? `#${anchor}` : ""}`);
}
