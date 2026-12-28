/**
 * The directory files each integration by what a company does with it, and
 * draws only what this build serves: the growth products are filed ahead of
 * their catalogue entries, so a line whose app is not served is drawn nowhere
 * and a group left empty is not drawn at all.
 */

import { expect, test } from "vitest";
import { GROWTH_PRODUCTS } from "~/components/growth/words.ts";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { CATALOG, moduleEntries, type Entry } from "./entries.ts";
import { DIRECTORY, SHOWN, shownDirectory } from "./categories.ts";
import { SUITE } from "./moduleFixtures.ts";

/** A catalogue that also serves `keys`, each as a copy of a served entry under its own key. */
function serving(...keys: string[]): Entry[] {
  const base = CATALOG.find((e) => e.key === "google_ads")!;
  return [
    ...CATALOG,
    ...keys.filter((key) => !CATALOG.some((e) => e.key === key)).map((key) => ({ ...base, key })),
  ];
}

const keysOf = (groups: ReturnType<typeof shownDirectory>) =>
  groups.map((g) => [g.label, g.lines.map((l) => l.key)] as const);

test("with every growth product served, each sits in the group of what it does", () => {
  const shown = keysOf(shownDirectory(serving(...GROWTH_PRODUCTS)));
  expect(shown.slice(-4)).toEqual([
    ["Mobile apps", ["google_play"]],
    ["Advertising", ["google_ads", "meta_ads"]],
    ["Analytics", ["google_analytics", "search_console"]],
    ["Ad revenue", ["adsense", "admob"]],
  ]);
});

test("a line whose app is not served is drawn nowhere, and a group left empty is not drawn", () => {
  const unserved = ["google_ads", "google_play"];
  const shown = keysOf(shownDirectory(CATALOG.filter((e) => !unserved.includes(e.key))));
  expect(shown.map(([label]) => label)).not.toContain("Mobile apps");
  expect(shown.slice(-3)).toEqual([
    ["Advertising", ["meta_ads"]],
    ["Analytics", ["google_analytics", "search_console"]],
    ["Ad revenue", ["adsense", "admob"]],
  ]);
});

test("this build draws the table over its own catalogue, every drawn app line served", () => {
  expect(SHOWN).toEqual(shownDirectory(CATALOG));
  for (const group of SHOWN) {
    expect(group.lines.length, group.label).toBeGreaterThan(0);
    for (const line of group.lines) {
      if (line.kind === "service" || line.kind === "email") continue;
      const app =
        line.kind === "product" ? line.app : line.kind === "google" ? "google_cloud" : line.key;
      expect(
        CATALOG.some((e) => e.key === app),
        line.key,
      ).toBe(true);
    }
  }
});

test("only a growth product is filed ahead of its catalogue entry: any other unserved line is a typo", () => {
  for (const group of DIRECTORY) {
    for (const line of group.lines) {
      if (line.kind === "service" || line.kind === "email") continue;
      const app =
        line.kind === "product" ? line.app : line.kind === "google" ? "google_cloud" : line.key;
      if (CATALOG.some((e) => e.key === app)) continue;
      expect(GROWTH_PRODUCTS.has(app), `${group.label}: ${app}`).toBe(true);
    }
  }
});

// WHAT A CONNECTION IS TO SAYS WHAT IT IS CALLED: a module, or one of its products.
test("a connection to a module's product is entered as the product, under its module", () => {
  const connected = (key: string, more: object): [string, IntegrationRow] => [
    key,
    { key, configured: true, module: "suite", ...more } as IntegrationRow,
  ];
  const mail = { product: "suite_mail", title: "Acme Mail" };
  const rows = new Map([
    connected("suite", { title: "Acme Suite" }),
    connected("suite_mail", mail),
    connected("mail_eu", mail),
    connected("unread", { product: "suite_mail" }),
  ]);
  const said = moduleEntries(rows, undefined, [SUITE]).map((e) => [
    e.key,
    e.name,
    e.description,
    e.module,
  ]);
  const at = { name: "suite", base: "", logo: SUITE.logo, spend: null };
  const product = { ...at, product: "suite_mail", category: "support", asks: true };
  expect(said).toEqual([
    ["mail_eu", "Acme Mail (mail_eu)", "Mail nobody sends.", product],
    ["suite", "Acme Suite", SUITE.summary, { ...at, product: "", category: "cloud", asks: false }],
    ["suite_mail", "Acme Mail", "Mail nobody sends.", product],
    ["unread", "Acme Mail (unread)", "Mail nobody sends.", product],
  ]);
  expect(moduleEntries(rows).map((e) => e.name)).toEqual([
    "Acme Mail (mail_eu)",
    "Acme Suite",
    "Acme Mail",
    "suite_mail (unread)",
  ]);
});
