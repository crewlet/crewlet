/**
 * The directory files each integration by what a company does with it, and
 * names only apps that this build serves.
 */

import { expect, test } from "vitest";
import type { IntegrationRow } from "~/contract/integrations.ts";
import { moduleEntries } from "./entries.ts";
import { DIRECTORY, entryOf } from "./categories.ts";
import { SUITE } from "./moduleFixtures.ts";

test("every line's app is one this build serves", () => {
  for (const group of DIRECTORY) {
    expect(group.lines.length, group.label).toBeGreaterThan(0);
    for (const line of group.lines)
      if (line.kind !== "service" && line.kind !== "email")
        expect(entryOf(line), line.key).toBeTruthy();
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
