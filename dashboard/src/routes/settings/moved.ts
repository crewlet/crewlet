import type { SetupRequirement } from "~/contract/setup.ts";
import { listed } from "~/lib/format.ts";
import { isWholeReference } from "~/lib/references.ts";

/**
 * Why a stored credential has to be entered again, or "" where it doesn't: it would go to
 * another address than the one it was given for. The engine decides it at Test and at save
 * (`setup.Moved`), in these words; the form says it as soon as the address differs. What
 * only the engine can read, a reference typed for the address, is left to it.
 */
export function movedFrom(
  r: SetupRequirement,
  reqs: readonly SetupRequirement[],
  typed: (field: string) => string,
): string {
  const box = typed(r.field).trim();
  if (r.kind !== "secret" || !r.present || (box !== "" && box !== r.value)) return "";
  for (const field of r.sent_to ?? []) {
    const at = reqs.find((other) => other.field === field);
    const from = at ? leaves(at, typed(field)) : "";
    if (from !== "")
      return `Enter the ${nounOf(r.label)} again: the stored one was given for ${from}.`;
  }
  return "";
}

/**
 * Who goes along to another address than the stored one with a key of their own, in words, or
 * "" while it leads to the same place or nobody has one there.
 */
export function alongTo(at: SetupRequirement, typed: string): string {
  const who = at.keys_of ?? [];
  if (who.length === 0 || leaves(at, typed) === "") return "";
  if (who.length === 1) return `${who[0]} then signs in there too.`;
  return `${who.length > 3 ? `${who.length} agents` : listed(who)} then sign in there too.`;
}

/** Where a field's stored address leads, if what is typed for it leads elsewhere, or "". */
function leaves(at: SetupRequirement, typed: string): string {
  const now = typed.trim() || at.default || "";
  if (now === at.value || isWholeReference(now)) return "";
  const [from, to] = [originOf(at.resolved_value || at.value || at.default || ""), originOf(now)];
  return to !== "" && from !== to ? from : "";
}

/** A label inside a sentence, as the engine writes it (`setup.Requirement.Noun`). */
function nounOf(label: string): string {
  return /^.[A-Z]|^.$/.test(label) ? label : label.charAt(0).toLowerCase() + label.slice(1);
}

/** Where an address leads, "" for one that isn't one yet, as while it is typed. */
function originOf(address: string): string {
  try {
    const url = new URL(address);
    return url.host === "" ? "" : `${url.protocol}//${url.host}`;
  } catch {
    return "";
  }
}
