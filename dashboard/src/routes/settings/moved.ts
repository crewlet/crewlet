import type { SetupRequirement } from "~/contract/setup.ts";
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
    const now = typed(field).trim() || at?.default || "";
    const was = at?.resolved_value || at?.value || at?.default || "";
    if (!at || now === at.value || isWholeReference(now)) continue;
    const [from, to] = [originOf(was), originOf(now)];
    if (from !== "" && to !== "" && from !== to)
      return `Enter the ${nounOf(r.label)} again: the stored one was given for ${from}.`;
  }
  return "";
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
