/**
 * The words an app's spending caps are drawn in. They live outside `routes/` so
 * the decision card and the caps reach them without a screen's module.
 */

import type { VendorTextPart } from "~/contract/vendortext.ts";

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
