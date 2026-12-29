import { headingOf } from "./categories.ts";

/** What a search reads of an integration and of each product in it, or of a tool server. */
export interface Searched {
  title: string;
  summary: string;
  category?: string | undefined;
  publisher?: string | undefined;
  products?: readonly Pick<Searched, "title" | "summary" | "category">[] | undefined;
}

/** One a search found, by a product of its where its own title doesn't say why. */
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

/**
 * THE ONE SEARCH OF WHAT CAN BE ADDED, in the store and in the tool servers'
 * catalogue: what is called that first, itself or a product of its, then what
 * only says it. The order given is kept in each, and an empty search finds
 * everything.
 */
export function searched<T extends Searched>(all: readonly T[], asked: string): Hit<T>[] {
  const named: Hit<T>[] = [];
  const told: Hit<T>[] = [];
  const whole = (p: Pick<Searched, "title" | "summary" | "category">) =>
    `${p.title} ${p.summary} ${p.category ? headingOf(p.category) : ""}`;
  for (const it of all) {
    const products = it.products ?? [];
    const product = products.find((p) => says(p.title, asked));
    if (says(it.title, asked)) named.push({ it });
    else if (product) named.push({ it, by: product.title });
    else if (says([whole(it), ...products.map(whole), it.publisher ?? ""].join(" "), asked)) {
      const only = says(whole(it), asked) ? undefined : products.find((p) => says(whole(p), asked));
      told.push({ it, by: only?.title });
    }
  }
  return [...named, ...told];
}
