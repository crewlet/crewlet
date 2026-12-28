/**
 * Where the settings that the whole fleet has one value of are shown and
 * changed: Settings › Nodes, in a view of its own.
 *
 * A MODULE OF ITS OWN, since an alarm in the shell's own list leads there and
 * `fleetSettings.ts` brings every setting's words, which the first screen
 * would wait for.
 */

/** The view of Settings › Nodes that they are on, as its address names it. */
export const FLEET_SETTINGS_VIEW = "settings";

/** The address key that brings one of them into view, by its path. */
export const FLEET_SETTING_AT = "at";

/** Their address, at the one at `path` where that is given. */
export function fleetSettingsLink(path?: string): {
  path: string[];
  query: Record<string, string>;
} {
  return {
    path: ["settings", "nodes"],
    query: { view: FLEET_SETTINGS_VIEW, ...(path ? { [FLEET_SETTING_AT]: path } : {}) },
  };
}
