/**
 * The artifact an artifact's link names (ADR-0200), read back as the engine's
 * `artifacts.LinkedAt` reads it: `/artifact/` and then the artifact's label or
 * its id, under the deployment's own address. The dashboard never WRITES a
 * link (Copy link copies the one the engine answered); it reads one a person
 * pasted into a message, so the message draws the artifact it opens.
 *
 * EXACTLY ONE SPELLING PER ARTIFACT, as the engine's: a label is case-blind,
 * as a DNS label is, and nothing else is forgiven. A character outside the
 * alphabet or a label whose two padding bits are set names nothing.
 */

import {
  ARTIFACT_LABEL_ALPHABET,
  ARTIFACT_LABEL_LENGTH,
  ARTIFACT_LINK_PREFIX,
} from "~/contract/links.ts";

const ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
/** ASCII alone, before any case is folded: `K` (the kelvin sign) folds to `k`. */
const LABEL = /^[0-9a-z]+$/i;

/**
 * The id of the artifact `path` links to, where `root` is the deployment's
 * own path (`""` at a host's root) and `path` is exactly an artifact's link
 * under it; null for any other path.
 */
export function linkedArtifact(path: string, root: string): string | null {
  if (!path.startsWith(root + ARTIFACT_LINK_PREFIX)) return null;
  const ref = path.slice(root.length + ARTIFACT_LINK_PREFIX.length).toLowerCase();
  return ref.length === ARTIFACT_LABEL_LENGTH ? labelID(ref) : ID.test(ref) ? ref : null;
}

/** The id a label encodes (base32 of its 16 bytes), or null where it is not one. */
function labelID(label: string): string | null {
  if (!LABEL.test(label)) return null;
  const bytes: number[] = [];
  let held = 0;
  let bits = 0;
  for (const char of label) {
    const value = ARTIFACT_LABEL_ALPHABET.indexOf(char);
    if (value < 0) return null;
    held = (held << 5) | value;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      bytes.push(held >> bits);
      held &= (1 << bits) - 1;
    }
  }
  // 26 characters carry 130 bits: the id's 128, then two that must be zero.
  if (bytes.length !== 16 || held !== 0) return null;
  const hex = bytes.map((b) => b.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}
