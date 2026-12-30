/**
 * What the store calls each category, on its chip and over its lines in the
 * list beside it. A category the list had before modules keeps the list's
 * heading (`categories.test.ts`).
 */

import type { ModuleCategory } from "~/contract/modules.ts";

export interface Category {
  key: ModuleCategory;
  chip: string;
  heading: string;
  /**
   * What people look for it by, in the search alone and drawn nowhere: what
   * several apps of the category do, never an app's name. What only one app
   * has is for its module's own title and summary to say.
   */
  words: string;
}

/** Every category, in the order the page shows them. */
export const MODULE_CATEGORIES: readonly Category[] = [
  {
    key: "chat",
    chip: "Chat",
    heading: "Chat",
    words: "messages messaging messenger conversations",
  },
  {
    key: "work",
    chip: "Work",
    heading: "Work tracking",
    words: "tickets issues tasks projects planning tracker boards kanban backlog",
  },
  {
    key: "docs",
    chip: "Docs",
    heading: "Docs and knowledge",
    words: "documents documentation wiki pages notes",
  },
  {
    key: "code",
    chip: "Code",
    heading: "Code",
    words: "git repository repositories pull requests merge requests reviews ci pipelines issues",
  },
  {
    key: "alerts",
    chip: "Monitoring",
    heading: "Monitoring and alerts",
    words: "incidents metrics logs dashboards observability uptime",
  },
  {
    key: "cloud",
    chip: "Cloud",
    heading: "Cloud and Infrastructure",
    words:
      "servers hosting websites domains dns cdn firewall databases storage networks kubernetes",
  },
  {
    key: "mobile",
    chip: "Mobile",
    heading: "Mobile apps",
    words: "phones tablets builds releases",
  },
  {
    key: "design",
    chip: "Design",
    heading: "Design",
    words: "mockups prototypes graphics",
  },
  {
    key: "support",
    chip: "Support",
    heading: "Support",
    words: "customers tickets helpdesk",
  },
  {
    key: "sales",
    chip: "Sales",
    heading: "Sales",
    words: "customers leads deals crm",
  },
  {
    key: "payments",
    chip: "Payments",
    heading: "Payments",
    words: "billing invoices subscriptions checkout",
  },
  {
    key: "advertising",
    chip: "Advertising",
    heading: "Advertising",
    words: "ads campaigns marketing",
  },
  {
    key: "analytics",
    chip: "Analytics",
    heading: "Analytics",
    words: "statistics traffic visitors websites",
  },
  {
    key: "ad_revenue",
    chip: "Ad revenue",
    heading: "Ad revenue",
    words: "earnings publishers monetisation monetization",
  },
  {
    key: "other",
    chip: "Other",
    heading: "Other",
    words: "",
  },
];

/** Where a category stands in the page's order; one this build doesn't know is last. */
export function orderOf(key: string): number {
  const at = MODULE_CATEGORIES.findIndex((c) => c.key === key);
  return at < 0 ? MODULE_CATEGORIES.length : at;
}

export function headingOf(key: string): string {
  return MODULE_CATEGORIES[orderOf(key)]?.heading ?? "Other";
}

/** What a category is looked for by, beside its heading. */
export function wordsOf(key: string): string {
  return MODULE_CATEGORIES[orderOf(key)]?.words ?? "";
}
