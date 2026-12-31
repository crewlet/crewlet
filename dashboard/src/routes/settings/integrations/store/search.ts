import { headingOf, wordsOf as lookedForBy } from "./categories.ts";

/** What a search reads of an integration and of each product in it, or of a tool server. */
export interface Searched {
  title: string;
  summary: string;
  category?: string | undefined;
  publisher?: string | undefined;
  /**
   * It does not do what its category's apps do, so its own words alone find it: SSH, among
   * the clouds.
   */
  apart?: boolean | undefined;
  products?: readonly Pick<Searched, "title" | "summary" | "category">[] | undefined;
}

/** One a search found, by a product of its where that says it better than its own title. */
export interface Hit<T> {
  it: T;
  by?: string | undefined;
}

const wordsOf = (text: string) =>
  text
    .toLowerCase()
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);

/** Whether each word of `asked` begins a word of `said`: "ads" is not in "threads". */
export function says(said: string, asked: string): boolean {
  const words = wordsOf(said);
  return wordsOf(asked).every((a) => words.some((w) => w.startsWith(a)));
}

/** What a thing is found by, the nearest first, each with all that is nearer. */
function saidOf(p: Omit<Searched, "products">): string[] {
  const heading = p.category ? headingOf(p.category) : "";
  const told = `${p.title} ${p.summary} ${heading} ${p.publisher ?? ""}`;
  return [p.title, told, `${told} ${p.category && !p.apart ? lookedForBy(p.category) : ""}`];
}

/**
 * How well a thing fits what was asked, and 0 where it doesn't: its name before what it
 * says of itself, and that before what its category is looked for by. In each, being just
 * what was asked is best, then its whole words, then the beginnings of some: "ads" is
 * "Ads" before it is "AdSpace".
 */
function fits(p: Omit<Searched, "products">, asked: string): number {
  const said = saidOf(p);
  const at = said.findIndex((text) => says(text, asked));
  if (at < 0) return 0;
  const [words, wanted] = [wordsOf(said[at]!), wordsOf(asked)];
  const closely = words.join(" ") === wanted.join(" ") ? 2 : 1;
  return 3 * (said.length - at) + (wanted.every((w) => words.includes(w)) ? closely : 0);
}

/** The fit of one that says what was asked only together with its products: the least there is. */
const TOGETHER = 1;

/**
 * THE ONE SEARCH OF WHAT CAN BE ADDED, in the store and in the tool servers'
 * catalogue: the best fit first, by itself or by the product of its that fits
 * best. The order given is kept among equals, and an empty search finds
 * everything.
 */
export function searched<T extends Searched>(all: readonly T[], asked: string): Hit<T>[] {
  const hits: (Hit<T> & { fit: number })[] = [];
  for (const it of all) {
    let best: Hit<T> & { fit: number } = { it, fit: fits(it, asked) };
    for (const p of it.products ?? []) {
      const fit = fits(p, asked);
      if (fit > best.fit) best = { it, by: p.title, fit };
    }
    const everything = [it, ...(it.products ?? [])].map((p) => saidOf(p).at(-1)).join(" ");
    if (best.fit === 0 && says(everything, asked)) best.fit = TOGETHER;
    if (best.fit > 0) hits.push(best);
  }
  return hits.sort((a, b) => b.fit - a.fit).map(({ it, by }) => ({ it, by }));
}
