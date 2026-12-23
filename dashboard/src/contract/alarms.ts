/**
 * The two spans an engine alarm is judged over, as the dashboard says them, in minutes.
 *
 * HELD AGAINST `internal/statelog` by `TestTheDashboardSaysTheAlarmsOwnSpans`.
 */

/** How long an alarm stands before it reaches Needs you: the engine's deferral grace. */
export const NOTICE_AFTER_MINUTES = 30;

/** How long an alarm stays clear before its finding closes: the engine's relapse window. */
export const CLOSES_AFTER_MINUTES = 30;
