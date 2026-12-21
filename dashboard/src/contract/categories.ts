/**
 * The categories the engine assigns, as a CLOSED set.
 *
 * Mirrors `events.CategoryNames()`, and `internal/events`' category gate
 * holds this list against it in both directions, so every chip names a
 * category some event is registered under. A chip that matches no row then
 * says the category is quiet, never that it does not exist.
 */
export const CATEGORIES = [
  "auth",
  "decision",
  "lifecycle",
  "meet",
  "notification",
  "system",
  "task",
  "turn",
  "webhook",
] as const;
