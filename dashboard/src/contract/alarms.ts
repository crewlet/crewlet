/**
 * The two spans an engine alarm is judged over, as the dashboard says them, in minutes.
 *
 * HELD AGAINST `internal/statelog` by `TestTheDashboardSaysTheAlarmsOwnSpans`.
 */

/** How long an alarm stands before it reaches Needs you: the engine's deferral grace. */
export const NOTICE_AFTER_MINUTES = 30;

/** How long an alarm stays clear before its finding closes: the engine's relapse window. */
export const CLOSES_AFTER_MINUTES = 30;

/**
 * The kind of the alarm over a node that nothing comes from, which may never come back.
 *
 * HELD AGAINST `internal/statelog` by `TestTheDashboardKnowsTheAlarmsItActsOn`.
 */
export const NODE_GONE_ALARM = "node_gone";

/**
 * The kind of the alarm over a node's file that gives what the whole fleet has one value of.
 *
 * HELD AGAINST `internal/statelog` by `TestTheDashboardKnowsTheAlarmsItActsOn`.
 */
export const FLEET_SETTING_NOT_SET_ALARM = "fleet_setting_not_set";
