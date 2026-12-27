/** The published address of a page of the docs that the engine names by its file. */

import { existsSync } from "node:fs";
import { join } from "node:path";
import { expect, test } from "vitest";
import { headingAnchors, repoRoot } from "~/test/engineFiles.ts";
import { DOCS_BASE, docsHref } from "./docsSite.ts";

// Mutations: leave the folder or the extension on the address, or drop the heading.
test("a page is at its path on the docs site, with its heading", () => {
  expect(docsHref("docs/guides/retention.md#changing-a-logs-ceiling")).toBe(
    `${DOCS_BASE}guides/retention/#changing-a-logs-ceiling`,
  );
  expect(docsHref("docs/guides/fleet.md")).toBe(`${DOCS_BASE}guides/fleet/`);
  const page = join(repoRoot(), "docs/guides/retention.md");
  expect(existsSync(page) && headingAnchors(page).has("changing-a-logs-ceiling")).toBe(true);
});
