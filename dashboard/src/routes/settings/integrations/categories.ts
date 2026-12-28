/**
 * The categories Company › Integrations lists everything under, in the order
 * a company reaches for them, Crewlet's own service first in each. The list
 * beside the page and its home read the one table, so the two never disagree
 * about what is where.
 */

import type { BuiltInService } from "./model.ts";
import { CATALOG, type Entry } from "./entries.ts";

/**
 * One line of the directory: a built-in service, agents' email, an app, one
 * product of an app, or a connection to an installed module.
 */
export type Line =
  | { kind: "service"; key: BuiltInService["key"] }
  | { kind: "email"; key: "email" }
  | { kind: "app"; key: string }
  | { kind: "product"; key: string; name: string; app: string }
  | { kind: "module"; key: string; entry: Entry };

/** One group of the directory: what a company does with the apps under it. */
export interface Group {
  key: string;
  label: string;
  lines: Line[];
}

/** The directory's groups, in the order a company reaches for them. */
export const DIRECTORY: Group[] = [
  {
    key: "chat",
    label: "Chat",
    lines: [
      { kind: "service", key: "chat" },
      { kind: "email", key: "email" },
    ],
  },
  {
    key: "work",
    label: "Work tracking",
    lines: [
      { kind: "service", key: "worklet" },
      { kind: "product", key: "jira", name: "Jira", app: "atlassian" },
    ],
  },
  {
    key: "docs",
    label: "Docs and knowledge",
    lines: [
      { kind: "service", key: "doclet" },
      { kind: "product", key: "confluence", name: "Confluence", app: "atlassian" },
    ],
  },
  {
    key: "code",
    label: "Code",
    lines: [{ kind: "service", key: "gitlet" }],
  },
  {
    key: "cloud",
    label: "Cloud and Infrastructure",
    lines: [
      { kind: "app", key: "google_cloud" },
      { kind: "app", key: "ssh" },
    ],
  },
  {
    key: "advertising",
    label: "Advertising",
    lines: [{ kind: "app", key: "meta_ads" }],
  },
];

/** The lines of the entries that are connections to installed modules, which no table here names. */
export function moduleLines(entries: readonly Entry[]): Line[] {
  return entries
    .filter((e) => e.module)
    .map((entry) => ({ kind: "module", key: entry.key, entry }));
}

/** The catalogue entry an app line or a product line stands for. */
export function entryOf(line: Line): Entry | undefined {
  if (line.kind === "service" || line.kind === "email") return undefined;
  if (line.kind === "module") return line.entry;
  return CATALOG.find((e) => e.key === (line.kind === "product" ? line.app : line.key));
}
