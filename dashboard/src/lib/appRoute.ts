/**
 * Whether an address is one of this dashboard's own pages, and which.
 *
 * ONE RULE FOR EVERY PLACE A WRITTEN ADDRESS MAY OPEN IN PLACE: a link in a
 * chat message or an answer (`components/InlineToken.tsx`), an Open in app
 * card (`app/assistant/chunk/openInApp.ts`) and a link preview a read built
 * (`routes/chatlet/MessageLinks.tsx`). Under the `checked` link rule only
 * what the dashboard can vouch for is live, and a page of its own frame is
 * that: it opens in this tab, on this origin, through the router, and can go
 * nowhere the reader could not reach from the sidebar.
 *
 * THREE SPELLINGS, ONE PAGE: the route itself (`#/doclet/pages/…`, what a page
 * link inserts), the whole address a Copy link writes out
 * (`https://<this dashboard>/#/chatlet/…`), which is that route on this
 * page's own origin and path, and an artifact's link on this origin (what an
 * artifact's Copy link writes, ADR-0200), which is its page. Any other origin,
 * a query, a backslash or a control character (what a browser rewrites), `#//`
 * (the shape of a protocol-relative address) and a path the router resolves
 * to no framed page (a sign-in screen, Not Found) are not one.
 *
 * WRITTEN BY SOMEBODY ELSE, IT OPENS REBUILT FROM ITS PATH ALONE
 * ([AppTarget.canonical]): the page, with no query the writer chose, as an
 * address on a configured host is rebuilt with none (`checked` in
 * `lib/inlineTokens.ts`). A record's page is its path; a query is a filter, a
 * pane or a prefilled field, which is what an injected instruction would
 * reach for. The exceptions are a page's tab where [SHAREABLE_TABS] lists
 * it: a read view, held to the page's own tab names, never a form; and the
 * Google page's tab and `product=`, held to its own names.
 */

import { href, parseHash } from "~/app/router.tsx";
import {
  GOOGLE_PRODUCTS,
  GOOGLE_TABS,
  INTEGRATION_TABS,
  artifactPath,
  resolve,
  type ScreenName,
} from "~/app/routes.ts";
import { linkedArtifact } from "./artifacts/link.ts";

/**
 * The `tab=` values a written link may keep, by the screen it opens: tabs
 * that only show (never one holding a form, as an artifact's old `tab=` is
 * a panel with settings to edit). Any other key or value is dropped.
 */
export const SHAREABLE_TABS: Partial<Record<ScreenName, readonly string[]>> = {
  integrations: INTEGRATION_TABS,
};

/** The longest address followed: an engine-built route is a few segments and filters. */
export const MAX_APP_ADDRESS = 2048;

/** Where an address goes, as the router moves to it. */
export interface AppTarget {
  /** The route as written, query included: for an address the engine built. */
  hash: string;
  /** The page rebuilt from its path alone: what a written link opens. */
  canonical: string;
  path: string[];
  query: Record<string, string>;
}

/** The page of this dashboard `address` names, or null where it is not one. */
export function appRoute(address: string): AppTarget | null {
  if (address.length > MAX_APP_ADDRESS) return null;
  if (/[\\\u0000-\u001f\u007f]/.test(address)) return null;
  const hash = address.startsWith("#") ? address : ownFragment(address);
  if (hash === null || !hash.startsWith("#/") || hash.startsWith("#//")) return null;
  const route = parseHash(hash);
  const where = resolve(route.path);
  if (route.path.length === 0 || !where.resolved || where.workspace === "") return null;
  const tab = route.query.get("tab") ?? "";
  const google = where.screen === "integrations" && route.path[2] === "google";
  const tabs: readonly string[] = google ? GOOGLE_TABS : (SHAREABLE_TABS[where.screen] ?? []);
  const kept: Record<string, string> = tabs.includes(tab) ? { tab } : {};
  // THE GOOGLE PAGE'S PRODUCT, the row it opens, held to the Google products.
  const product = route.query.get("product") ?? "";
  if (google && (GOOGLE_PRODUCTS as readonly string[]).includes(product)) kept.product = product;
  return {
    hash,
    canonical: href(route.path, Object.keys(kept).length > 0 ? kept : undefined),
    path: route.path,
    query: Object.fromEntries(route.query),
  };
}

/**
 * The fragment of an address on this page's own origin and path, or the
 * artifact page an artifact's link on this origin opens; null for any other.
 */
function ownFragment(address: string): string | null {
  if (typeof location === "undefined") return null;
  let url: URL;
  try {
    url = new URL(address);
  } catch {
    return null;
  }
  if (url.origin !== location.origin || url.search) return null;
  if (url.pathname === location.pathname) return url.hash || null;
  // THE DEPLOYMENT'S OWN PATH is the shell's parent: the engine serves the shell
  // at `<api.external_url>/dashboard` and an artifact's link beside it.
  const root = new URL(".", location.href).pathname.replace(/\/$/, "");
  const id = url.hash ? null : linkedArtifact(url.pathname, root);
  return id === null ? null : href(artifactPath(id));
}
