/**
 * The directory report's findings in words, as Settings › Access and the People
 * widget on Home both draw them.
 *
 * A MODULE OF ITS OWN, never exported from `Access.tsx`: Home's board
 * (`routes/home/board/registry.tsx`) loads every widget module with Home, so
 * the People widget that took these words from `Access.tsx` fetched the three
 * Access pages on every visit to Home.
 */

import type { Tone } from "@crewlethq/ui";
import { FINDING_KINDS } from "~/contract/identity.ts";

/**
 * The directory report's kinds in words — KEYED ON THE ENGINE'S OWN LIST
 * (`FINDING_KINDS`, held against `iamapi.FindingKinds`), so a kind the engine
 * grew is a compile error here rather than a raw code on the screen. The
 * report arrives sorted in that list's order.
 */
const FINDING_WORDS: Record<(typeof FINDING_KINDS)[number], { label: string; tone: Tone }> = {
  no_admin_holder: { label: "No admin", tone: "danger" },
  person_without_credential: { label: "Can’t sign in", tone: "warning" },
  sign_in_key_missing: { label: "Sign-in can’t be checked", tone: "warning" },
  binding_dangling: { label: "Seat removed", tone: "warning" },
  admin_clamped_by_node: { label: "Admin off on this node", tone: "neutral" },
};

/** A finding's words, or none for a kind this build does not know. */
export function findingWords(kind: string): { label: string; tone: Tone } | undefined {
  return (FINDING_KINDS as readonly string[]).includes(kind)
    ? FINDING_WORDS[kind as (typeof FINDING_KINDS)[number]]
    : undefined;
}
