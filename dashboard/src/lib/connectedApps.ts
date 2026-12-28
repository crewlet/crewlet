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

/** A connection, and what it is to: an installed module, or one of its products. */
export interface ModuleConnection {
  readonly name: string;
  readonly module: string;
  /** Empty for the module itself. */
  readonly product: string;
}

function record(value: unknown): Readonly<Record<string, unknown>> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

/**
 * The connections to installed modules and their products, each naming what it is to or
 * bearing its name. A product's names the connection it rests on, which says the module.
 */
export function moduleConnections(company: CompanyDocument | null | undefined): ModuleConnection[] {
  const modules = record(company?.modules);
  const blocks = record(company?.integrations);
  return Object.keys(blocks).flatMap((name) => {
    const block = record(blocks[name]);
    const base = text(block.base);
    const own = base || name;
    const module = text(record(blocks[own]).module) || own;
    const product = base ? text(block.product) || name : "";
    return Object.hasOwn(modules, module) ? [{ name, module, product }] : [];
  });
}

/** What a person calls something of a connection's: a second connection says which it is. */
export function connectionTitle(
  { name, module, product }: ModuleConnection,
  title: string,
): string {
  return name === (product || module) ? title : `${title} (${name})`;
}

/** What a connection is to, as `module` has it: the product of that name, else the module. */
export function connectedPart<M extends Pick<ModuleRow, "title" | "asks">>(
  module: M | undefined,
  product: string,
) {
  return product ? module?.asks.products.find((p) => p.name === product) : module;
}

/** A connection as a person names it, with its app's logo: by its own name where its module was not read. */
export function connectionNamed(
  company: CompanyDocument | null | undefined,
  installed: readonly Pick<ModuleRow, "name" | "title" | "logo" | "asks">[] | undefined,
  name: string,
): { readonly title: string; readonly logo: string } {
  const c = moduleConnections(company).find((held) => held.name === name);
  const row = c && installed?.find((m) => m.name === c.module);
  const part = c && connectedPart(row, c.product);
  return { title: part ? connectionTitle(c, part.title) : name, logo: row?.logo ?? "" };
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
    const part = connectedPart(row, c.product);
    const people = part?.asks.people ?? null;
    if (people === null && !left.has(c.name)) return [];
    left.delete(c.name);
    const app = part ? connectionTitle(c, part.title) : c.name;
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
