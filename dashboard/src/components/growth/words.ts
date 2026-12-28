/**
 * The growth products' shared words: what a product's vendor does with a daily
 * budget that the spending caps cannot promise, and which products spend. They
 * live outside `routes/` so the decision card and the caps reach them without a
 * screen's module.
 */

import type { VendorTextPart } from "~/contract/vendortext.ts";

/**
 * What caps cannot promise about a vendor's spending, said wherever a cap is:
 * they bound the budgets agents may set, and a vendor may spend past a daily
 * budget on a single day.
 */
const OVERDELIVERY: Readonly<Record<string, string>> = {
  google_ads:
    "Google may spend up to twice a daily budget on a single day, and bills no more than 30.4 times it in a month.",
  meta_ads: "Meta may spend more than a daily budget on a given day.",
  apple_ads: "Apple bills by the UTC day.",
};

/** What a product's vendor may still spend, empty for one not named here. */
export function overdelivery(kind: string): string {
  return OVERDELIVERY[kind] ?? "";
}

/** The caps' sentence: what they limit, and what the vendor may still spend. */
export function spendCapsNote(vendor: string): string {
  return `Caps limit the budgets agents may set. ${vendor}`.trim();
}

/** The words an app's caps are drawn in. */
export interface CapWords {
  /** The app's name. */
  product: string;
  /** What the vendor may still spend past a cap, empty for nothing to know. */
  note: string;
  /** What the vendor calls an account, where a person finds one, and one nobody has. */
  account: { label: string; hint?: VendorTextPart[]; example?: string };
}

/** A growth product's. */
export function capWords(kind: string, product: string): CapWords {
  return { product, note: overdelivery(kind), account: { label: "Account ID" } };
}

/** The products whose agents may ask to spend, each held to its own caps. */
export const SPEND_PRODUCTS: ReadonlySet<string> = new Set(["google_ads", "apple_ads", "meta_ads"]);

/** The marketing, growth and app store products, each drawn with its connections, roles and figures. */
export const GROWTH_PRODUCTS: ReadonlySet<string> = new Set([
  "google_analytics",
  "search_console",
  "google_ads",
  "apple_ads",
  "meta_ads",
  "adsense",
  "admob",
  "google_play",
]);
