import type { SetupRequirement } from "~/contract/setup.ts";
import { isWholeReference } from "~/lib/references.ts";

/**
 * Whether the whole of `value` has the form of `pattern`, or undefined where the
 * page can't tell. The engine sends a form as a pattern the browser reads as it
 * does (`Shape.InBrowser`), and judges every value again at the save, so a
 * pattern this browser refuses is no fault of the value.
 *
 * A REGEXP MADE FROM DATA, and safe as one: the pattern is the engine's
 * writing of an installed module's, never what somebody typed, and the engine
 * sends none whose ways to try a value double with each character of it.
 */
export function inForm(pattern: string | undefined, value: string): boolean | undefined {
  if (!pattern) return undefined;
  try {
    return new RegExp(`^(?:${pattern})$`, "u").test(value);
  } catch {
    return undefined;
  }
}

/**
 * Why a typed value is not in the form its field asks for, or "" where it is
 * or the page can't tell. A mark holds nothing back.
 */
export function wrongForm(
  r: Pick<SetupRequirement, "label" | "format" | "pattern">,
  typed: string,
): string {
  const value = typed.trim();
  if (!r.format || value === "" || isWholeReference(value)) return "";
  return inForm(r.pattern, value) === false ? `${r.label} has to be ${r.format}.` : "";
}
