/**
 * The places an app's words leave for the form's answers, in one pattern: a
 * field's help, a step's words and every link in either.
 */

import type { SetupRequirement } from "~/protocol/index.ts";
import { isWholeReference } from "~/lib/references.ts";
import { linkSegment } from "~/lib/segment.ts";

/**
 * A place in an app's words that an answer fills: `{region}` is what was
 * answered, and `{region.files}` what else the choice made there settles.
 */
const PLACE = /\{([a-z][a-z0-9_]*)(?:\.([a-z][a-z0-9_]*))?\}/g;

/** What fills a place, "" where nothing does yet. */
export type Resolve = (field: string, settled?: string) => string;

/**
 * A vendor link with its places filled in, or empty when one of them has no
 * answer yet.
 *
 * EMPTY MEANS NO LINK. A vendor's keys may live at an address per account,
 * so until somebody has typed the account's id there is no page
 * to open — and a link to the console's front door sends them somewhere they
 * then have to navigate out of, which is worse than no link at all.
 */
export function vendorLink(url: string, resolve: Resolve): string {
  let whole = true;
  const filled = url.replace(PLACE, (_, field: string, settled?: string) => {
    // A VALUE THAT CANNOT BE ONE SEGMENT (dots alone) links nowhere, as an empty one does.
    const segment = linkSegment(resolve(field, settled).trim());
    whole &&= segment !== null;
    return segment ?? "";
  });
  return whole ? filled : "";
}

/**
 * A field's own sentence, with its places filled in from the form.
 *
 * A description that quotes a value is only true while that value is what
 * the form holds. A tag key is the case: its help gives the example
 * `"crewlet:<seat handle>"`, and somebody who changes the key to `owner` was
 * left reading an example for the key they had just replaced.
 *
 * AN UNANSWERED PLACE IS STILL SAID, unlike a link's ([vendorLink]): a
 * sentence is worth reading before the field is filled in. So `resolve` falls
 * back to the field's DEFAULT, which is what the engine uses for a blank
 * optional field, and `fieldOf` names the field for [unanswered]. Only a place
 * that names no field of the form stays as it is written, which is an authoring
 * mistake and should look like one.
 */
export function fillTemplate(text: string, resolve: Resolve, fieldOf: FieldOf): string {
  return text.replace(
    PLACE,
    (whole, field: string, settled?: string) =>
      resolve(field, settled).trim() || unanswered(fieldOf(field)) || whole,
  );
}

/** The form's field of a name, where it has one. */
export type FieldOf = (field: string) => SetupRequirement | undefined;

/**
 * What a sentence says for a field nobody has answered and that has no
 * default: the example its empty box shows, or else what the field is called.
 */
function unanswered(r: SetupRequirement | undefined): string {
  if (!r) return "";
  return r.example || `the ${midSentence(r.label)}`;
}

/** A field's label inside a sentence. An acronym keeps its capitals ("API key"), as in the engine's. */
export function midSentence(label: string): string {
  const said = label.trim();
  return /^.[A-Z]/.test(said) ? said : said.charAt(0).toLowerCase() + said.slice(1);
}

/** The fields `text` leaves places for, in order. */
export function placesIn(text: string): string[] {
  return [...text.matchAll(PLACE)].map((m) => m[1]!);
}

/** What else choosing `chosen` at a field settles, by the name the app gives it. */
export function settledBy(r: SetupRequirement | undefined, chosen: string, name: string): string {
  return r?.choices?.find((c) => c.value === (chosen || r.default))?.with?.[name] ?? "";
}

/**
 * The places as the company's saved answers fill them, for words drawn outside
 * the form. A `${VAR}` reads as what it holds, where the engine says, and never
 * as its own name.
 */
export function savedPlaces(reqs: readonly SetupRequirement[]): Resolve {
  return (field, settled) => {
    const r = reqs.find((x) => x.field === field);
    const held = r?.value ?? "";
    const said = isWholeReference(held) ? (r?.resolved_value ?? "") : held;
    return settled !== undefined ? settledBy(r, said, settled) : said || (r?.default ?? "");
  };
}
