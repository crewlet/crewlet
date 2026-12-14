/**
 * The models' cadence, kept by every reader of them: Models & Fleets' own
 * reads (`data.ts`), the just-added mark that clears after two of them
 * (`Models.tsx`), and Home's models widget. A module of its own, so a reader
 * that paces a read by it fetches none of the page's data.
 */

/**
 * How often an open page asks again. A sit-out lifts and a test passes on
 * another node without any event this page hears; 15 seconds keeps a lifted
 * limit from reading as current for longer than a person glances away, and is
 * one small query per open page.
 */
export const MODELS_POLL_MS = 15_000;
