import type { SetupRequirement } from "~/contract/setup.ts";
import { isWholeReference } from "~/lib/references.ts";

/**
 * Why a typed value is not in the form its field asks for, or "" where it is
 * or the page can't tell. The engine sends the form as a pattern the browser
 * reads as it does (`Shape.InBrowser`), and judges every value again at the
 * save, so a pattern this browser refuses is no fault of the value, and a mark
 * holds nothing back.
 *
 * A REGEXP MADE FROM DATA, and safe as one: the pattern is the engine's
 * writing of an installed module's, never what somebody typed, and the engine
 * sends none whose ways to try a value double with each character of it.
 */
export function wrongForm(
  r: Pick<SetupRequirement, "label" | "format" | "pattern">,
  typed: string,
): string {
  const value = typed.trim();
  if (!r.pattern || !r.format || value === "" || isWholeReference(value)) return "";
  try {
    return new RegExp(`^(?:${r.pattern})$`, "u").test(value)
      ? ""
      : `${r.label} has to be ${r.format}.`;
  } catch {
    return "";
  }
}
