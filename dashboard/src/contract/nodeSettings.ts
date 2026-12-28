/**
 * A node's settings, as the engine sends them: the ones there are, what a node
 * runs with and what gives it, what would keep Crewlet from changing them, and
 * what became of the last change.
 *
 * Each is a COPY of something the engine owns, held to the engine's in both
 * directions by `internal/api`'s `nodesettings_client_test.go`.
 */

import type { AwayNode } from "./fleet.ts";

/**
 * Who changes a setting of a node through Crewlet, `config.SettingClasses`: whoever may operate
 * the node, a person who is there, nobody, since it takes a procedure of its own, or whoever may
 * operate the fleet, which has one value of it.
 */
export const SETTING_CLASSES = ["open", "person", "procedure", "fleet"] as const;

/** What the value of a setting is, or that of each entry of one, `config.SettingTypes`. */
export const SETTING_TYPES = ["string", "integer", "number", "boolean", "array", "object"] as const;

/** What gives a node a setting, `config.SettingSources`: `fleet` is one set for the whole fleet. */
export const SETTING_SOURCES = ["file", "flag", "environment", "fleet", "default"] as const;

/** How far the last change of a node's settings has got, `settingsfile.ChangeStates`. */
export const SETTINGS_CHANGE_STATES = [
  "untried",
  "trying",
  "kept",
  "put_back",
  "overwritten",
] as const;

/** What has a node try a change of its settings, `engine.SettingsTriers`. */
export const SETTINGS_TRIERS = ["restart", "start", "next_start"] as const;

/**
 * How long a node has to be at work with its changed settings, and somebody then to have it keep
 * them where that takes somebody, before it goes back to the ones it had: `engine.NodeReturnWait`.
 */
export const SETTINGS_TRIAL_MS = 600_000;

/** One setting that a node's file can hold, `config.Setting`: a list or a map is one. */
export interface NodeSetting {
  path: string;
  /** One of [SETTING_CLASSES]. */
  class: string;
  /** The page that says how one is changed that no node's file is changed for, and its heading. */
  how?: string;
  /** One of [SETTING_TYPES], and `items` the same of each entry of a list or a map. */
  type: string;
  items?: string;
  /** All that it takes, or that each of its entries does. */
  enum?: string[];
  minimum: number | null;
  maximum: number | null;
  /** It is a credential, or its entries hold one. */
  secret: boolean;
  /** Every node should have it alike. */
  fleet_wide: boolean;
  description: string;
}

/** A setting that a node runs with, `config.SettingInForce`. */
export interface NodeSettingInForce {
  path: string;
  /** What it comes to, a `${VAR}` by what it stands for, a credential masked. */
  value: unknown;
  /** One of [SETTING_SOURCES]. */
  from: string;
  /** The flag or the variable that gives it. */
  by?: string;
}

/** What keeps Crewlet from changing a node's settings file, in the engine's words. */
export interface NodeSettingsRefusal {
  error: string;
  message: string;
  detail: string;
  hint: string;
  /** A change asked for is answered with what to put in the file ([NodeSettingsByHand]). */
  by_hand: boolean;
}

/** The last change that Crewlet made in a node's settings file, `settingsfile.Change`. */
export interface NodeSettingsChange {
  by: string;
  by_kind: string;
  operator_id?: string;
  at: string;
  /** The settings it moved, by path. */
  settings: string[];
  /** The node goes back unless somebody who gets in has it keep the change. */
  needs_keeping: boolean;
  /** One of [SETTINGS_CHANGE_STATES]. */
  state?: string;
  /** What kept the node from staying with one that was put back. */
  why?: string;
  /** When nothing was to become of it any more. */
  settled_at?: string;
  /** When the node, which is at work with it, goes back. */
  keep_by?: string;
}

/** `GET /fleet/settings/{node}`. */
export interface NodeSettings {
  node: string;
  /** What a change made from this answer names in `If-Match`. */
  tag: string;
  /** Where the file is, on the node's machine. */
  file: string;
  /** What the file says, as it is written, credentials masked; null where it can't be read. */
  settings: Record<string, unknown> | null;
  effective: NodeSettingInForce[];
  change?: NodeSettingsChange;
  refusal: NodeSettingsRefusal | null;
}

/** One setting as a change moves it, `config.SettingMove`. */
export interface NodeSettingMove {
  path: string;
  /** One of [SETTING_CLASSES]. */
  class: string;
  how?: string;
  /** What the file gives before and after, absent where it gives nothing. */
  before?: unknown;
  after?: unknown;
}

/** What a change does, or a check says that it would: `PATCH /fleet/settings/{node}`. */
export interface NodeSettingsChanged {
  node: string;
  /** Whether the file comes to hold anything else. */
  changed: boolean;
  moves: NodeSettingMove[];
  /** What is worth knowing about the changed file: each a `ConfigWarning`, `introduced` where the change brings it. */
  warnings: unknown[];
  needs_keeping: boolean;
  /** One of [SETTINGS_TRIERS], absent where nothing changes. */
  tried_by?: string;
  /** What the node says of itself, null where nothing was done. */
  away: AwayNode | null;
}

/** A change for a person to make in the file, `config.HandChange`. */
export interface NodeSettingsByHand {
  /** The YAML of what the file is to hold. */
  give?: string;
  /** The path of each setting that it is to lose. */
  remove?: string[];
}
