/**
 * An item of an app that keeps work, which a module connects: what its address
 * says it is, and the address a link to it opens.
 *
 * ON THE COMPANY'S OWN SITE OR WORKSPACE ALONE: the module's file has to write
 * that into the address (`jobs.tracker.items`), so a link that fits is one of
 * the company's, and no other is drawn as one.
 */

import { safeHref } from "@crewlethq/ui";
import type { LinkHost } from "~/contract/integrations.ts";
import { addressOf, segments } from "./addressPath.ts";
import type { LinkedApp } from "./codeHosts.ts";

/** The place of an item's key in its address and in how its people write it. */
const KEY = "{key}";

/**
 * What a key may be: `ENG-42`, a number, or an id of a vendor's, no longer than
 * a UUID. A label and an address are built from it alone, so any other segment
 * makes the address its host and path.
 */
const ITEM_KEY = /^[A-Za-z0-9][A-Za-z0-9_-]{0,35}$/u;

/** One item, as it is drawn. */
export interface TrackerItem {
  app: LinkedApp;
  key: string;
  /** Its address with nothing else that the written one carried. */
  href: string | null;
}

/** Which item of the company's `url` is, or a page below it, or null for none. */
export function trackerItem(url: URL, hosts: readonly LinkHost[]): TrackerItem | null {
  for (const { kind, app } of hosts) {
    if (kind !== "module" || app === undefined) continue;
    for (const { address } of app.forms) {
      const at = addressOf(address);
      if (at === null || at.host !== url.host) continue;
      const want = segments(at.pathname);
      const place = want.indexOf(KEY);
      if (place < 0) continue;
      const got = segments(url.pathname);
      const key = got[place];
      if (key === undefined || !ITEM_KEY.test(key)) continue;
      if (!want.every((part, i) => i === place || part === got[i])) continue;
      return {
        app: { name: app.title, vendor: null, logo: app.logo },
        key,
        href: safeHref(address.replace(KEY, key)),
      };
    }
  }
  return null;
}
