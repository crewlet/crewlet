/**
 * The company's connections to installed modules, and the account each person has
 * at one: what the screens list beside the accounts the engine has fields of its
 * own for, in the words of the app that asks for it.
 *
 * WHAT IS STORED IS ALWAYS LISTED. An account at a connection that was removed, or
 * whose module this reader was not told about, goes by the connection's name: left
 * out, nobody could see it or take it away.
 */

import type { ModulePeople, ModuleRow } from "~/contract/modules.ts";
import type { CompanyDocument, HumanContact } from "~/protocol/index.ts";

/** A connection, and the installed module it is to. */
export interface ModuleConnection {
  readonly name: string;
  readonly module: string;
}

function record(value: unknown): Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

/** The connections to installed modules, each naming its module or bearing its name. */
export function moduleConnections(company: CompanyDocument | null | undefined): ModuleConnection[] {
  const modules = record(company?.modules);
  return Object.entries(record(company?.integrations)).flatMap(([name, block]) => {
    const named = record(block).module;
    const module = typeof named === "string" && named !== "" ? named : name;
    return Object.hasOwn(modules, module) ? [{ name, module }] : [];
  });
}

/** What a person calls something of a connection's: a second connection says which it is. */
export function connectionTitle({ name, module }: ModuleConnection, title: string): string {
  return name === module ? title : `${title} (${name})`;
}

/** An account a person has, or can name, at a connection. */
export interface AppAccount {
  /** The connection: the account's key in `contact.accounts`. */
  readonly connection: string;
  /** The app, as a person names it. */
  readonly app: string;
  /** The app's logo, empty where it brings none or was not read. */
  readonly logo: string;
  /** What the account is called. */
  readonly label: string;
  /** What the app says of the accounts of people, null where nothing was read. */
  readonly people: ModulePeople | null;
}

/** Every account that an app of the company's asks people for, and every one in `held`. */
export function appAccounts(
  company: CompanyDocument | null | undefined,
  installed: readonly Pick<ModuleRow, "name" | "title" | "logo" | "asks">[] | undefined,
  held: Readonly<Record<string, string>>,
): AppAccount[] {
  const left = new Set(Object.keys(held));
  const listed = moduleConnections(company).flatMap((c): AppAccount[] => {
    const row = installed?.find((m) => m.name === c.module);
    const people = row?.asks.people ?? null;
    if (people === null && !left.has(c.name)) return [];
    left.delete(c.name);
    const app = row ? connectionTitle(c, row.title) : c.name;
    const label = people ? connectionTitle(c, people.label) : `Account at ${app}`;
    return [{ connection: c.name, app, logo: row?.logo ?? "", label, people }];
  });
  const gone = [...left].sort().map((name) => ({
    connection: name,
    app: name,
    logo: "",
    label: `Account at ${name}`,
    people: null,
  }));
  return [...listed, ...gone];
}

/** What a contact holds at connections, each account as the screens name it. */
export function heldAccounts(
  company: CompanyDocument | null | undefined,
  installed: Parameters<typeof appAccounts>[1],
  contact: HumanContact | undefined,
): (AppAccount & { readonly value: string })[] {
  const held = accountsOf(contact);
  return appAccounts(company, installed, held).flatMap((account) => {
    const value = held[account.connection];
    return value === undefined ? [] : [{ ...account, value }];
  });
}

/** The accounts a contact holds at connections, by the connection. */
export function accountsOf(contact: HumanContact | undefined): Record<string, string> {
  return Object.fromEntries(
    Object.entries(record(contact?.accounts)).filter(
      (entry): entry is [string, string] => typeof entry[1] === "string" && entry[1] !== "",
    ),
  );
}
