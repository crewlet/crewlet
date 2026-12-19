/**
 * A page's address as the panel shows its tab's, and its origin as the turn's
 * trace lists it, after Chromium's own rules for showing one: the host first,
 * the part of a web address a page cannot fake.
 *
 * THE HOST IS THE PARSER'S, never the text the page sent: an internationalised
 * host is shown in its ASCII form (`xn--…`), so a lookalike of a known name
 * reads as the different name it is, and a name and password in an address
 * are never shown. Every other scheme is named in words, since what follows it
 * is the page's to choose and can be made to read as anything. Nothing here
 * is a link.
 */

/** An address as shown: a web host and what follows it, or words standing for it. */
export type ShownAddress =
  /** A web address: its host, elided from its start, then the rest, elided from its end. */
  | { kind: "web"; host: string; rest: string; cut: boolean }
  /** An address that is not a web page's, named in words. */
  | { kind: "words"; words: string };

/** What the box sends where it shortened an address to its origin (`url_cut`). */
export const SHORTENED = "address shortened by the box";

const OWN_PAGE = "a page of the browser's own";

/** The schemes named in words, each by what it is. */
const SCHEMES: Readonly<Record<string, string>> = {
  "about:": "a blank page",
  "data:": "an address that is its own content",
  "file:": "a file in the box",
  "blob:": "a page the browser made",
  "chrome:": OWN_PAGE,
  "chrome-error:": OWN_PAGE,
  "chrome-extension:": OWN_PAGE,
  "devtools:": OWN_PAGE,
};

/** A scheme and its colon alone, as the box names a page that has no origin. */
const SCHEME_ALONE = /^[a-z][a-z0-9+.-]*:$/i;

/**
 * url as a web address, or the words standing for one that is none. A SCHEME
 * ALONE is read by hand: Chromium's parser refuses its own (`chrome-error:`)
 * with nothing after the colon.
 */
function webAddress(url: string): URL | string {
  const named = (scheme: string) => SCHEMES[scheme] ?? scheme;
  if (SCHEME_ALONE.test(url)) return named(url.toLowerCase());
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return "an address the dashboard cannot read";
  }
  if (parsed.protocol === "http:" || parsed.protocol === "https:") return parsed;
  return parsed.href === "about:blank" ? "about:blank" : named(parsed.protocol);
}

/**
 * url, as its box reported it, as the panel shows it: cut where the box
 * shortened it to its origin, which leaves the host alone.
 */
export function displayAddress(url: string, cut: boolean): ShownAddress {
  const read = webAddress(url);
  if (typeof read === "string") return { kind: "words", words: read };
  if (cut) return { kind: "web", host: read.hostname, rest: "", cut: true };
  const port = read.port ? `:${read.port}` : "";
  return {
    kind: "web",
    host: read.hostname,
    rest: `${port}${read.pathname}${read.search}${read.hash}`,
    cut: false,
  };
}

/**
 * origin, a page's as its box reported it, in a line: a web page's host and
 * the port that is not its scheme's own, nothing past them whatever the box
 * sent, or the words standing for a page that has none.
 */
export function displayOrigin(origin: string): string {
  const read = webAddress(origin);
  return typeof read === "string" ? read : read.host;
}
