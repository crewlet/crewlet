import type { AccessIdentityMode, AccessOptions } from "~/contract/access.ts";
import type { DocSection } from "../docs.ts";

/**
 * What the Agents tab says about each lane that the engine's answer does not
 * carry: the product's name, the label the details give the access a seat
 * holds, the sentence a seat that is off reads as, what turning a seat off
 * does there (said in the review, where it is needed), and what a seat's
 * scope is called. Display words only: what a vendor can do (whether a
 * credential rotates) is the engine's catalog, sent on `options`.
 *
 * KEYED BY LANE, the integration's own product key, so a vendor's list of
 * levels and names stays the engine's (read live where the vendor has one)
 * and only the sentences live here. A lane this table does not know draws
 * with the generic words, never with nothing.
 */

export interface LaneWords {
  /** The product, as the vendor names it; "" where the access answer says it. */
  name: string;
  /** What the details call the access a seat holds there, in the vendor's word. */
  access: string;
  /** What a seat that is off and has no account reads as, after "Off.". */
  turnOn: string;
  /** What turning a seat off does there, said in the review. */
  off: string;
  /** What removing a seat's account does there, said in the remove dialog. */
  remove: string;
  /** What rotating a seat's credential does there, said before it runs. */
  rotate: string;
  /**
   * What a seat's scope is: its column heading, a single item, an empty list,
   * and where the vendor has none to offer, what the picker says instead and
   * the docs section that says how to make one there.
   */
  scope?: {
    noun: string;
    singular: string;
    empty: string;
    none?: string;
    noneLink?: DocSection & { label: string };
  };
  /** The tool a seat uses its credential through, in a few words. */
  tool: string;
  /**
   * How long a credential Crewlet issues at use lasts there, in a few words
   * ("an hour"), where the lane's credential is issued rather than sealed.
   */
  issued?: string;
}

/** What a credential the account still holds besides the sealed one is called: one of them, and several. */
export const RETIRED = { one: "An old credential", many: "old credentials" };

const GENERIC: LaneWords = {
  name: "",
  access: "Access",
  turnOn: "Turning it on lets it act here, once its own setup is filled in.",
  off: "Crewlet forgets what the agent signs in with. Its account there stays as it is.",
  remove: "Crewlet forgets what the agent signs in with. Its account there stays as it is.",
  rotate: "Paste a new credential in the agent's setup, and Crewlet uses it from then on.",
  tool: "Called by Crewlet itself",
};

export const LANE_WORDS: Record<string, LaneWords> = {
  ssh: {
    name: "SSH",
    access: "Level on its servers",
    turnOn:
      "Turning it on lets the agent reach the chosen servers at the chosen level. Crewlet signs a certificate for each session; nothing is created on a server.",
    off: "Crewlet stops signing the agent's certificates at once, and any it already holds expire within 15 minutes.",
    remove: "There is nothing to remove: the agent's certificates expire on their own.",
    rotate:
      "Crewlet signs the agent's certificates for minutes at a time, so there is nothing to rotate.",
    scope: {
      noun: "Servers",
      singular: "server",
      empty: "No server",
      none: "No servers are added yet",
      noneLink: { label: "Add a server", doc: "ssh", anchor: "add-a-server" },
    },
    tool: "ssh_read, ssh_operate and ask_to_operate, built in",
    issued: "15 minutes",
  },
};

/** What is said where an installed module's own program makes the agent's account. */
const MADE: LaneWords = {
  ...GENERIC,
  turnOn: "Turning it on has Crewlet make its account here.",
  off: "Crewlet takes away what the agent signs in with. The steps say what becomes of its account.",
  remove: "Crewlet removes what it made for the agent there and stops tracking it.",
  rotate:
    "Crewlet gives the agent a new credential and ends the old one. Anything still using the old one stops working.",
};

/** Whether a lane is a connection to an installed module, of which this table has no words. */
export const ofModule = (key: string): boolean => LANE_WORDS[key] === undefined;

/** The words of a lane, which an installed module's come with the engine's answer for. */
export function laneWords(
  lane: { key: string } & Pick<AccessOptions, "scope_words" | "signed_in">,
): LaneWords {
  const own = LANE_WORDS[lane.key];
  if (own) return own;
  const words = lane.signed_in ? GENERIC : MADE;
  const said = lane.scope_words;
  if (!said) return words;
  const lower = said.label.toLowerCase();
  return {
    ...words,
    scope: {
      noun: said.label,
      singular: said.one,
      empty: said.empty ?? `No ${said.one}`,
      none: `No ${lower} to choose from`,
    },
  };
}

/**
 * What the details call the access the last sync found: the lane's own word,
 * else the product's name beside it, since the choice above it is the Access.
 */
export const accessThere = (lane: { key: string; name: string }): string =>
  LANE_WORDS[lane.key]?.access ?? `Access at ${lane.name}`;

/** Whose account an agent works with, as the choice names each. */
export const IDENTITY_NAMES: Record<AccessIdentityMode, string> = {
  own: "Its own account",
  company: "The company's account",
};

/** What each level of a permission is called. */
export const PERMISSION_LEVEL_NAMES = {
  none: "No access",
  read: "Read-only",
  write: "Read and write",
} as const;
