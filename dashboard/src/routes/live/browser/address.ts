/**
 * A tab's address as the panel shows it, after Chromium's own rules for
 * showing one: the host first, the part of a web address a page cannot fake.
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
  "data:": "an address that is its own content",
  "file:": "a file in the box",
  "blob:": "a page the browser made",
  "chrome:": OWN_PAGE,
  "chrome-error:": OWN_PAGE,
  "chrome-extension:": OWN_PAGE,
  "devtools:": OWN_PAGE,
};

/**
 * url, as its box reported it, as the panel shows it: cut where the box
 * shortened it to its origin, which leaves the host alone.
 */
export function displayAddress(url: string, cut: boolean): ShownAddress {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return { kind: "words", words: "an address the dashboard cannot read" };
  }
  const scheme = parsed.protocol;
  if (scheme === "http:" || scheme === "https:") {
    if (cut) return { kind: "web", host: parsed.hostname, rest: "", cut: true };
    const port = parsed.port ? `:${parsed.port}` : "";
    return {
      kind: "web",
      host: parsed.hostname,
      rest: `${port}${parsed.pathname}${parsed.search}${parsed.hash}`,
      cut: false,
    };
  }
  if (parsed.href === "about:blank") return { kind: "words", words: "about:blank" };
  return { kind: "words", words: SCHEMES[scheme] ?? scheme };
}
