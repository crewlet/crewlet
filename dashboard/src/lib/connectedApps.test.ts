/**
 * What people are asked for at the company's connected apps.
 *
 * What these protect: an account can be named at every connection whose app asks
 * people for one, in that app's words and told apart where it is connected twice;
 * and one that is stored is listed whatever became of its connection or its module,
 * since nobody could otherwise see it or take it away.
 */

import { expect, test } from "vitest";
import type { HumanContact } from "~/protocol/index.ts";
import {
  DESK,
  PEOPLED_DESK,
  SUITE,
  withDesks,
  withSuites,
} from "~/routes/settings/integrations/moduleFixtures.ts";
import { accountsOf, appAccounts, heldAccounts } from "./connectedApps.ts";

const company = withDesks({ name: "Acme" });
const installed = [PEOPLED_DESK, { ...DESK, name: "meter", title: "Meter" }];

const labels = (accounts: { label: string }[]) => accounts.map((a) => a.label);

test("every connection of an app that knows its people asks for an account, in its words", () => {
  expect(appAccounts(company, installed, {})).toEqual([
    {
      connection: "desk",
      app: "Acme Desk",
      logo: "<svg/>",
      label: "Desk member ID",
      people: PEOPLED_DESK.asks.people,
    },
    {
      connection: "desk_eu",
      app: "Acme Desk (desk_eu)",
      logo: "<svg/>",
      label: "Desk member ID (desk_eu)",
      people: PEOPLED_DESK.asks.people,
    },
  ]);
});

// A PRODUCT ASKS IN ITS OWN WORDS, under its own name, and its module for nothing.
test("a connection to a module's product asks for an account at the product", () => {
  const suites = withSuites({ name: "Acme" });
  expect(appAccounts(suites, [SUITE], {}).map((a) => [a.connection, a.app, a.label])).toEqual([
    ["suite_mail", "Acme Mail", "Desk member ID"],
    ["mail_eu", "Acme Mail (mail_eu)", "Desk member ID (mail_eu)"],
  ]);
  expect(labels(appAccounts(suites, undefined, { mail_eu: "d-3" }))).toEqual([
    "Account at mail_eu",
  ]);
});

test("a stored account is listed where its app asks for none, is gone or was not read", () => {
  const held = { desk: "d-1", meter: "m-1", old: "o-1" };
  expect(labels(appAccounts(company, installed, held))).toEqual([
    "Desk member ID",
    "Desk member ID (desk_eu)",
    "Account at Meter",
    "Account at old",
  ]);
  expect(labels(appAccounts(company, undefined, held))).toEqual([
    "Account at desk",
    "Account at meter",
    "Account at old",
  ]);
  expect(labels(appAccounts(null, undefined, held))).toHaveLength(3);
});

test("a person's own accounts are those they hold, each with its value", () => {
  const contact: HumanContact = {
    slack_user_id: "U0JANE",
    accounts: { desk_eu: "d-2", old: "o-1" },
  };
  expect(heldAccounts(company, installed, contact).map((a) => [a.app, a.value])).toEqual([
    ["Acme Desk (desk_eu)", "d-2"],
    ["old", "o-1"],
  ]);
  expect(heldAccounts(company, installed, undefined)).toEqual([]);
});

// A DOCUMENT IS WHAT SOMEBODY WROTE: what is no text is no account to show.
test("only text is an account", () => {
  expect(accountsOf({ accounts: { desk: 7, desk_eu: "", old: "o-1" } } as never)).toEqual({
    old: "o-1",
  });
  expect(accountsOf({ accounts: "d-1" } as never)).toEqual({});
});
