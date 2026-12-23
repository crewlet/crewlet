/**
 * The tags of an executor's activity transcript (`activityline.Tags`), held to
 * the engine's by `internal/activityline.TestTheDashboardReadsEveryTag`.
 */
export const ACTIVITY_TAGS = [
  "tool",
  "input",
  "ok",
  "failed",
  "steer",
  "heard",
  "error",
  "note",
] as const;
