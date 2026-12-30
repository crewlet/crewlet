/**
 * A node's settings, as the engine sends them: the ones there are, what a node
 * runs with and what gives it, what would keep Crewlet from changing them, and
 * what became of the last change. And those that the whole fleet has one value
 * of: what is set, and how far the fleet has come to it.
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
  /** Only a person who signed in as themselves changes it, never Ask Crewlet. */
  person: boolean;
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
  person: boolean;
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

/** `GET /fleet/settings`: the settings there are. */
export interface FleetSettings {
  settings: FleetSetting[];
  /** The last change of those that the whole fleet has one value of, null where that can't be read now. */
  fleet: FleetSettingsSet | null;
  /** Where the company's files are, which several of them say together, null where that can't be read now. */
  files: FilesSaid | null;
  /** Why it can't. */
  fleet_error?: string;
}

/** One of them, and how it stands where the whole fleet has one value of it. */
export interface FleetSetting extends NodeSetting {
  fleet?: FleetSettingSaid;
}

/** How a setting of the whole fleet stands, `engine.FleetSettingSaid`. */
export interface FleetSettingSaid {
  /** What every stream it is about is to have, null where nobody set it: each stays as it is. */
  value: unknown;
  /** Whether a node has looked at the streams yet: until one has, nothing below is known. */
  looked: boolean;
  /** What the stream furthest from `value` has, or where nobody set it, the least that one has; null for nothing. */
  is: unknown;
  /** How many streams it is about, and how many of them have `value`, or else what `is` says. */
  streams: number;
  done: number;
  /** Every stream has what is set. */
  met: boolean;
  /** When one more of them last came to have it, null where no node has begun, or nothing is left to come. */
  since: string | null;
  /** What the others wait for, "" while they are on their way. */
  waits: string;
  /** They wait to hold less than they do, which needs nobody. */
  holds_more: boolean;
}

/** The last change of what the whole fleet has one value of. */
export interface FleetSettingsSet {
  /** What a change made from this answer names in `If-Match`. */
  tag: string;
  /** Who made it and when, "" and null where nobody ever has. */
  by: string;
  at: string | null;
}

/**
 * Where the company's files are, and how far they have come to where the fleet is told to keep
 * them, `engine.FilesSaid`. A store is named as the fleet's record of it names it.
 */
export interface FilesSaid {
  /** The store that new files go into, and the others that may still hold some. */
  in: string;
  also: string[];
  /** The one that they are to go into once every node that runs has it open, "" for none. */
  next: string;
  /** Those of the others that somebody said are gone for good: what they don't give back is lost. */
  given_up: string[];
  /** How many there are, as a node last counted them, null before the first time. */
  count: FilesCounted | null;
  /** Each of them is where it is to be. */
  met: boolean;
  /** When they last came any nearer, null where nothing is left to come. */
  since: string | null;
  /** What they don't go on without, "" while they do, and whether that is over by itself. */
  waits: string;
  goes_by: boolean;
  /** What whoever copies them has found, or found last, null before the first time. */
  pass: FilesPassSaid | null;
  /** What they left behind in the fleet's own store, null for nothing. */
  emptying: FilesEmptyingSaid | null;
}

interface FilesAmount {
  files: number;
  bytes: number;
}

interface FilesCounted extends FilesAmount {
  at: string;
}

/** One walk through all that the stores hold, `engine.FilesPassSaid`. */
interface FilesPassSaid {
  held: FilesAmount;
  copied: FilesAmount;
  /** What no store gives back whole, what couldn't be copied, and what no store had any more. */
  damaged: FilesFoundSaid;
  failed: FilesFoundSaid;
  lost: FilesFoundSaid;
  ended: string | null;
}

/** What is deleted a day after the files left it, `engine.FilesEmptyingSaid`. */
interface FilesEmptyingSaid {
  bytes: number;
  /** From when on, and what keeps it there for longer, "" for nothing. */
  from: string;
  waits: string;
}

/** How many files there are of a kind, and the first of them. */
interface FilesFoundSaid {
  count: number;
  first: string[];
}

/** What a change of them does, or a check says that it would: `PATCH /fleet/settings`. */
export interface FleetSettingsChanged {
  changed: boolean;
  moves: NodeSettingMove[];
  /** What becomes of the company's files by it, "" where it says nothing of them. */
  files: string;
  /** What is deleted for good by it, in a sentence, "" for nothing. */
  deletes: string;
  /** What else is worth knowing about it, each a `ConfigWarning`. */
  warnings: unknown[];
  tag: string;
}
