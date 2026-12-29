/**
 * An item of an app that keeps work, or a page of one that keeps pages, which a
 * module connects: what its address says it is, and the address a link to it
 * opens.
 *
 * ON THE COMPANY'S OWN SITE OR WORKSPACE ALONE: the module's file has to write
 * that into the address (`jobs.tracker.items`, `jobs.knowledge.pages`), so a
 * link that fits is one of the company's, and no other is drawn as one.
 */

import { safeHref } from "@crewlethq/ui";
import type { LinkHost } from "~/contract/integrations.ts";
import { addressOf, segments } from "./addressPath.ts";
import { beginning, standsBelow, type LinkedApp } from "./codeHosts.ts";

/**
 * What stands in an address in place of each of these, a whole part of its path:
 * an item's key (`ENG-42`, a number, or an id of a vendor's no longer than a
 * UUID), a page's id by the same rule, and its space's key, which may be a
 * person's (`~5b10ac8d`). A label and an address are built from them alone, so
 * any other part makes the address its host and path.
 */
const PLACES: ReadonlyMap<string, RegExp> = new Map([
  ["{key}", /^[A-Za-z0-9][A-Za-z0-9_-]{0,35}$/u],
  ["{id}", /^[A-Za-z0-9][A-Za-z0-9_-]{0,35}$/u],
  ["{space}", /^~?[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/u],
]);

/** One item or page, as it is drawn. */
export interface AppRecord {
  app: LinkedApp;
  label: string;
  /** Whether it is named by a key, which is drawn as code. */
  code: boolean;
  /** Its address with nothing else that the written one carried. */
  href: string | null;
}

/** Which item or page of the company's `url` is, or an address below it, or null for none. */
export function appRecord(url: URL, hosts: readonly LinkHost[]): AppRecord | null {
  for (const host of hosts) {
    const { app } = host;
    if (app === undefined) continue;
    const others = hosts.filter((other) => other !== host);
    for (const { address, shown } of app.forms) {
      const at = addressOf(address);
      if (at === null || at.host !== url.host) continue;
      const found = partsAt(segments(at.pathname), segments(url.pathname));
      if (found === null || standsBelow(url, beginning(address), others) !== null) continue;
      const filled = (text: string) =>
        [...found].reduce((out, [place, part]) => out.replace(place, part), text);
      return {
        app: { name: app.title, vendor: null, logo: app.logo },
        label: filled(shown),
        code: found.has("{key}"),
        href: safeHref(filled(address)),
      };
    }
  }
  return null;
}

/** What stands in `got` where `want` has a place, or null where they are not one address. */
function partsAt(want: readonly string[], got: readonly string[]): Map<string, string> | null {
  const found = new Map<string, string>();
  for (const [i, part] of want.entries()) {
    const said = got[i];
    const may = PLACES.get(part);
    if (said === undefined || (may ? !may.test(said) : said !== part)) return null;
    if (may) found.set(part, said);
  }
  return found.has("{key}") || found.has("{id}") ? found : null;
}
