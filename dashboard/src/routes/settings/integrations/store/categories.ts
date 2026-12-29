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
}

/** Every category, in the order the page shows them. */
export const MODULE_CATEGORIES: readonly Category[] = [
  { key: "chat", chip: "Chat", heading: "Chat" },
  { key: "work", chip: "Work", heading: "Work tracking" },
  { key: "docs", chip: "Docs", heading: "Docs and knowledge" },
  { key: "code", chip: "Code", heading: "Code" },
  { key: "alerts", chip: "Monitoring", heading: "Monitoring and alerts" },
  { key: "cloud", chip: "Cloud", heading: "Cloud and Infrastructure" },
  { key: "mobile", chip: "Mobile", heading: "Mobile apps" },
  { key: "design", chip: "Design", heading: "Design" },
  { key: "support", chip: "Support", heading: "Support" },
  { key: "sales", chip: "Sales", heading: "Sales" },
  { key: "payments", chip: "Payments", heading: "Payments" },
  { key: "advertising", chip: "Advertising", heading: "Advertising" },
  { key: "analytics", chip: "Analytics", heading: "Analytics" },
  { key: "ad_revenue", chip: "Ad revenue", heading: "Ad revenue" },
  { key: "other", chip: "Other", heading: "Other" },
];

/** Where a category stands in the page's order; one this build doesn't know is last. */
export function orderOf(key: string): number {
  const at = MODULE_CATEGORIES.findIndex((c) => c.key === key);
  return at < 0 ? MODULE_CATEGORIES.length : at;
}

export function headingOf(key: string): string {
  return MODULE_CATEGORIES[orderOf(key)]?.heading ?? "Other";
}
